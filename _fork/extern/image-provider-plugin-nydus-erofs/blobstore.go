// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"bytes"
	"compress/gzip"
	"container/list"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	"github.com/klauspost/compress/zstd"
	"github.com/pierrec/lz4/v4"
	"golang.org/x/sync/singleflight"
)

const (
	defaultRangeWindowSize = 512 * 1024 // 512 KiB HTTP Range window
	lruShards              = 64
)

// shardedLRU is a 64-way sharded byte-budgeted LRU cache.
type shardedLRU struct {
	shards [lruShards]*lruShard
}

type lruShard struct {
	mu      sync.Mutex
	maxSize int64
	curSize int64
	ll      *list.List
	items   map[string]*list.Element
}

type lruEntry struct {
	key string
	val []byte
}

func newShardedLRU(totalBytes int64) *shardedLRU {
	perShard := totalBytes / lruShards
	if perShard < 1<<20 {
		perShard = 1 << 20
	}
	c := &shardedLRU{}
	for i := range c.shards {
		c.shards[i] = &lruShard{
			maxSize: perShard,
			ll:      list.New(),
			items:   make(map[string]*list.Element),
		}
	}
	return c
}

func (c *shardedLRU) shardFor(key string) *lruShard {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return c.shards[h.Sum32()%lruShards]
}

func (c *shardedLRU) Get(key string) ([]byte, bool) {
	s := c.shardFor(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.items[key]; ok {
		s.ll.MoveToFront(el)
		return el.Value.(*lruEntry).val, true
	}
	return nil, false
}

func (c *shardedLRU) Put(key string, val []byte) {
	if int64(len(val)) == 0 {
		return
	}
	s := c.shardFor(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.items[key]; ok {
		ent := el.Value.(*lruEntry)
		s.curSize += int64(len(val) - len(ent.val))
		ent.val = val
		s.ll.MoveToFront(el)
	} else {
		el := s.ll.PushFront(&lruEntry{key: key, val: val})
		s.items[key] = el
		s.curSize += int64(len(val))
	}
	for s.curSize > s.maxSize && s.ll.Len() > 1 {
		back := s.ll.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*lruEntry)
		delete(s.items, ent.key)
		s.ll.Remove(back)
		s.curSize -= int64(len(ent.val))
	}
}

// authManager caches GCE metadata OAuth tokens and explicit per-host registry credentials.
type authManager struct {
	mu           sync.RWMutex
	httpClient   *http.Client
	gceToken     string
	gceExpiry    time.Time
	hostHeaders  map[string]string
	bearerTokens map[string]cachedBearer
}

type cachedBearer struct {
	token  string
	expiry time.Time
}

func newAuthManager(httpClient *http.Client) *authManager {
	return &authManager{
		httpClient:   httpClient,
		hostHeaders:  make(map[string]string),
		bearerTokens: make(map[string]cachedBearer),
	}
}

func (a *authManager) RecordAuth(host string, auth *imageprovider.RegistryAuth) {
	if auth == nil || host == "" {
		return
	}
	var hdr string
	switch {
	case auth.GetRegistryToken() != "":
		hdr = "Bearer " + auth.GetRegistryToken()
	case auth.GetIdentityToken() != "":
		hdr = "Bearer " + auth.GetIdentityToken()
	case auth.GetAuth() != "":
		hdr = "Basic " + auth.GetAuth()
	case auth.GetUsername() != "" || auth.GetPassword() != "":
		raw := base64.StdEncoding.EncodeToString([]byte(auth.GetUsername() + ":" + auth.GetPassword()))
		hdr = "Basic " + raw
	}
	if hdr != "" {
		a.mu.Lock()
		a.hostHeaders[host] = hdr
		a.mu.Unlock()
	}
}

func (a *authManager) getGCEToken(ctx context.Context, forceRefresh bool) (string, error) {
	a.mu.RLock()
	if !forceRefresh && a.gceToken != "" && time.Now().Before(a.gceExpiry) {
		tok := a.gceToken
		a.mu.RUnlock()
		return tok, nil
	}
	a.mu.RUnlock()

	a.mu.Lock()
	defer a.mu.Unlock()
	if !forceRefresh && a.gceToken != "" && time.Now().Before(a.gceExpiry) {
		return a.gceToken, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("metadata token status %d", resp.StatusCode)
	}
	var tokResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tokResp); err != nil {
		return "", err
	}
	if tokResp.AccessToken == "" {
		return "", errors.New("empty access_token from metadata server")
	}
	ttl := time.Duration(tokResp.ExpiresIn)*time.Second - 3*time.Minute
	if ttl < time.Minute {
		ttl = time.Minute
	}
	a.gceToken = tokResp.AccessToken
	a.gceExpiry = time.Now().Add(ttl)
	return a.gceToken, nil
}

func isGoogleRegistry(host string) bool {
	return strings.HasSuffix(host, ".pkg.dev") || host == "gcr.io" || strings.HasSuffix(host, ".gcr.io")
}

func (a *authManager) AuthHeader(ctx context.Context, host string, forceRefresh bool) string {
	// Prefer GCE metadata OAuth token for Google Artifact Registry / GCR when available.
	if isGoogleRegistry(host) {
		if tok, err := a.getGCEToken(ctx, forceRefresh); err == nil && tok != "" {
			return "Bearer " + tok
		}
	}
	a.mu.RLock()
	hdr := a.hostHeaders[host]
	a.mu.RUnlock()
	return hdr
}

// BlobStoreOptions configures BlobStore caches, windowing, and optional mirror proxy.
type BlobStoreOptions struct {
	ChunkCacheBytes    int64
	WindowCacheBytes   int64
	WindowSizeBytes    uint64
	BlobMirrorURLs     []string // static mirror base URLs (e.g. http://127.0.0.1:4001)
	BlobMirrorHeadless string   // optional headless Service host:port resolved via DNS for rendezvous hashing
	BlobMirrorHosts    []string
	UpstreamScheme     string // defaults to "https"
}

// BlobStore fetches and caches RAFS v6 chunks via HTTP Range requests with 2-tier LRU caching.
type BlobStore struct {
	httpClient         *http.Client
	mirrorClient       *http.Client
	auth               *authManager
	windowSize         uint64
	upstreamScheme     string
	blobMirrorHeadless string
	mirrorMu           sync.RWMutex
	blobMirrorURLs     []string
	blobMirrorHosts    map[string]struct{}
	chunkCache         *shardedLRU
	windowCache        *shardedLRU
	windowSF           singleflight.Group
	zstdDecPool        sync.Pool

	// Metrics (atomic counters)
	chunkHits       atomic.Int64
	chunkMisses     atomic.Int64
	winHits         atomic.Int64
	winMisses       atomic.Int64
	mirrorHits      atomic.Int64
	mirrorFallbacks atomic.Int64
	ar429s          atomic.Int64
	httpBytes       atomic.Int64
}

func newBlobStore(chunkCacheBytes, windowCacheBytes int64) *BlobStore {
	return newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  chunkCacheBytes,
		WindowCacheBytes: windowCacheBytes,
	})
}

func newBlobStoreWithOptions(opts BlobStoreOptions) *BlobStore {
	tr := &http.Transport{
		MaxIdleConns:        512,
		MaxIdleConnsPerHost: 256,
		MaxConnsPerHost:     512,
		IdleConnTimeout:     90 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	hc := &http.Client{
		Transport: tr,
		Timeout:   60 * time.Second,
	}
	mtr := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   500 * time.Millisecond,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          1024,
		MaxIdleConnsPerHost:   256,
		MaxConnsPerHost:       512,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second,
	}
	mc := &http.Client{
		Transport: mtr,
		Timeout:   10 * time.Second,
	}
	winSize := opts.WindowSizeBytes
	if winSize == 0 {
		winSize = defaultRangeWindowSize
	}
	scheme := opts.UpstreamScheme
	if scheme == "" {
		scheme = "https"
	}
	var hostSet map[string]struct{}
	if len(opts.BlobMirrorHosts) > 0 {
		hostSet = make(map[string]struct{}, len(opts.BlobMirrorHosts))
		for _, h := range opts.BlobMirrorHosts {
			hostSet[h] = struct{}{}
		}
	}
	var urls []string
	for _, u := range opts.BlobMirrorURLs {
		if u = strings.TrimRight(strings.TrimSpace(u), "/"); u != "" {
			urls = append(urls, u)
		}
	}
	slices.Sort(urls)
	bs := &BlobStore{
		httpClient:         hc,
		mirrorClient:       mc,
		auth:               newAuthManager(hc),
		windowSize:         winSize,
		upstreamScheme:     scheme,
		blobMirrorHeadless: strings.TrimSpace(opts.BlobMirrorHeadless),
		blobMirrorURLs:     urls,
		blobMirrorHosts:    hostSet,
		chunkCache:         newShardedLRU(opts.ChunkCacheBytes),
		windowCache:        newShardedLRU(opts.WindowCacheBytes),
	}
	if bs.blobMirrorHeadless != "" {
		bs.refreshHeadlessMirrors()
		go func() {
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for range ticker.C {
				bs.refreshHeadlessMirrors()
			}
		}()
	}
	bs.zstdDecPool = sync.Pool{
		New: func() any {
			dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
			if err != nil {
				panic(err)
			}
			return dec
		},
	}
	return bs
}

func (s *BlobStore) refreshHeadlessMirrors() {
	host, port, err := net.SplitHostPort(s.blobMirrorHeadless)
	if err != nil {
		host = s.blobMirrorHeadless
		port = "8080"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil || len(addrs) == 0 {
		return
	}
	urls := make([]string, 0, len(addrs))
	for _, ip := range addrs {
		urls = append(urls, fmt.Sprintf("http://%s", net.JoinHostPort(ip, port)))
	}
	slices.Sort(urls)
	s.mirrorMu.Lock()
	s.blobMirrorURLs = urls
	s.mirrorMu.Unlock()
}

// pickMirrorURL selects the mirror replica for (blobID, winIdx) via rendezvous
// hashing so all nodes in a cluster route the same blob window to the same pod.
func (s *BlobStore) pickMirrorURL(host, blobID string, winIdx uint64) string {
	if len(s.blobMirrorHosts) > 0 {
		if _, ok := s.blobMirrorHosts[host]; !ok {
			return ""
		}
	}
	s.mirrorMu.RLock()
	urls := s.blobMirrorURLs
	s.mirrorMu.RUnlock()
	if len(urls) == 0 {
		return ""
	}
	if len(urls) == 1 {
		return urls[0]
	}
	var bestURL string
	var bestScore uint64
	key := fmt.Sprintf("%s:%d|", blobID, winIdx)
	for i, u := range urls {
		h := fnv.New64a()
		_, _ = h.Write([]byte(key))
		_, _ = h.Write([]byte(u))
		sc := h.Sum64()
		if i == 0 || sc > bestScore {
			bestScore = sc
			bestURL = u
		}
	}
	return bestURL
}

// Warmup pre-fetches the registry auth token and opens a warm HTTP/2 connection
// so the first cold PrepareImage on a fresh node pays no cold-start handshake.
func (s *BlobStore) Warmup(ctx context.Context, host string) {
	if host == "" {
		return
	}
	url := fmt.Sprintf("%s://%s/v2/", s.upstreamScheme, host)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return
	}
	if hdr := s.auth.AuthHeader(ctx, host, false); hdr != "" {
		req.Header.Set("Authorization", hdr)
	}
	if resp, err := s.httpClient.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
}

func (s *BlobStore) doAuthRequest(ctx context.Context, host, url string, extraHeaders map[string]string) (*http.Response, error) {
	var lastErr error
	var nextDelay time.Duration
	forceRefresh := false
	for attempt := 0; attempt < 10; attempt++ {
		if attempt > 0 {
			wait := nextDelay
			if wait <= 0 {
				// Jittered exponential backoff: ~250ms, 400ms, 640ms, ..., capped at 5s.
				base := time.Duration(250) * time.Millisecond
				for i := 1; i < attempt; i++ {
					base = (base * 16) / 10
					if base > 5*time.Second {
						base = 5 * time.Second
						break
					}
				}
				jitter := time.Duration(rand.Int64N(int64(base/2) + 1))
				wait = base/2 + jitter
			}
			nextDelay = 0
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		if req.Header.Get("Authorization") == "" || forceRefresh {
			if hdr := s.auth.AuthHeader(ctx, host, forceRefresh); hdr != "" {
				req.Header.Set("Authorization", hdr)
			}
		}
		forceRefresh = false
		resp, err := s.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			_ = resp.Body.Close()
			// Retry once with forced token refresh.
			forceRefresh = true
			lastErr = fmt.Errorf("HTTP 401 for %s", url)
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			if resp.StatusCode == http.StatusTooManyRequests {
				s.ar429s.Add(1)
			}
			if ra := resp.Header.Get("Retry-After"); ra != "" {
				if secs, err := strconv.Atoi(strings.TrimSpace(ra)); err == nil && secs > 0 && secs <= 30 {
					nextDelay = time.Duration(secs)*time.Second + time.Duration(rand.Int64N(int64(500*time.Millisecond)))
				}
			}
			_ = resp.Body.Close()
			lastErr = fmt.Errorf("HTTP %d for %s", resp.StatusCode, url)
			continue
		}
		return resp, nil
	}
	return nil, lastErr
}

func (s *BlobStore) fetchWindowFromMirror(ctx context.Context, mirrorBase, host, repoPath, blobID string, start, end uint64) ([]byte, error) {
	url := fmt.Sprintf("%s/v2/%s/blobs/sha256:%s", mirrorBase, repoPath, blobID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	req.Header.Set("X-Upstream-Host", host)
	req.Header.Set("X-Dragonfly-Registry", fmt.Sprintf("%s://%s", s.upstreamScheme, host))
	if hdr := s.auth.AuthHeader(ctx, host, false); hdr != "" {
		req.Header.Set("Authorization", hdr)
	}
	resp, err := s.mirrorClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("mirror status %d", resp.StatusCode)
	}
	wantMax := int64(end-start+1) + 4096
	if resp.StatusCode == http.StatusOK && start > 0 {
		// Mirror ignored Range header on a non-zero offset; avoid buffering full blob.
		return nil, fmt.Errorf("mirror returned 200 OK for non-zero range start=%d", start)
	}
	if resp.ContentLength > wantMax {
		return nil, fmt.Errorf("mirror response too large: %d > %d", resp.ContentLength, wantMax)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, wantMax))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) >= wantMax {
		return nil, fmt.Errorf("mirror response exceeded window size %d", end-start+1)
	}
	return data, nil
}

func (s *BlobStore) fetchWindow(ctx context.Context, host, repoPath, blobID string, compSize uint64, winIdx uint64) ([]byte, error) {
	key := fmt.Sprintf("%s/%d", blobID, winIdx)
	if data, ok := s.windowCache.Get(key); ok {
		s.winHits.Add(1)
		return data, nil
	}
	s.winMisses.Add(1)

	v, err, _ := s.windowSF.Do(key, func() (any, error) {
		if data, ok := s.windowCache.Get(key); ok {
			return data, nil
		}
		// Detach from the first caller's FUSE/RPC cancellation so concurrent
		// waiters on the same 1 MiB blob window are not poisoned if one aborts.
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer cancel()
		start := winIdx * s.windowSize
		end := start + s.windowSize - 1
		if compSize > 0 && end >= compSize {
			end = compSize - 1
		}
		if mirrorBase := s.pickMirrorURL(host, blobID, winIdx); mirrorBase != "" {
			if data, merr := s.fetchWindowFromMirror(fetchCtx, mirrorBase, host, repoPath, blobID, start, end); merr == nil {
				s.mirrorHits.Add(1)
				s.httpBytes.Add(int64(len(data)))
				s.windowCache.Put(key, data)
				return data, nil
			}
			s.mirrorFallbacks.Add(1)
		}
		url := fmt.Sprintf("%s://%s/v2/%s/blobs/sha256:%s", s.upstreamScheme, host, repoPath, blobID)
		resp, err := s.doAuthRequest(fetchCtx, host, url, map[string]string{
			"Range": fmt.Sprintf("bytes=%d-%d", start, end),
		})
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return nil, fmt.Errorf("blob range GET %s [%d-%d]: status %d: %s", blobID[:12], start, end, resp.StatusCode, string(body))
		}
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		s.httpBytes.Add(int64(len(data)))
		s.windowCache.Put(key, data)
		return data, nil
	})
	if err != nil {
		return nil, err
	}
	return v.([]byte), nil
}

func (s *BlobStore) readCompressedBytes(ctx context.Context, host, repoPath string, dev *RAFSDevice, compOff uint64, compLen uint32) ([]byte, error) {
	if compLen == 0 {
		return nil, nil
	}
	firstWin := compOff / s.windowSize
	lastWin := (compOff + uint64(compLen) - 1) / s.windowSize
	if firstWin == lastWin {
		win, err := s.fetchWindow(ctx, host, repoPath, dev.BlobID, dev.CompSize, firstWin)
		if err != nil {
			return nil, err
		}
		rel := compOff - firstWin*s.windowSize
		if rel+uint64(compLen) > uint64(len(win)) {
			return nil, fmt.Errorf("blob %s window %d truncated: want [%d..%d) have %d", dev.BlobID[:12], firstWin, rel, rel+uint64(compLen), len(win))
		}
		return win[rel : rel+uint64(compLen)], nil
	}
	// Chunk spans multiple windows.
	out := make([]byte, compLen)
	written := uint64(0)
	for w := firstWin; w <= lastWin; w++ {
		win, err := s.fetchWindow(ctx, host, repoPath, dev.BlobID, dev.CompSize, w)
		if err != nil {
			return nil, err
		}
		wStart := w * s.windowSize
		lo := uint64(0)
		if compOff > wStart {
			lo = compOff - wStart
		}
		need := uint64(compLen) - written
		avail := uint64(len(win)) - lo
		if need > avail {
			need = avail
		}
		copy(out[written:written+need], win[lo:lo+need])
		written += need
	}
	if written != uint64(compLen) {
		return nil, fmt.Errorf("blob %s multi-window read short: got %d want %d", dev.BlobID[:12], written, compLen)
	}
	return out, nil
}

func (s *BlobStore) getChunk(ctx context.Context, img *RAFSImage, dev *RAFSDevice, ch RAFSChunk) ([]byte, error) {
	ckey := string(ch.ChunkID[:])
	if data, ok := s.chunkCache.Get(ckey); ok && uint32(len(data)) == ch.UncompSize {
		s.chunkHits.Add(1)
		return data, nil
	}
	s.chunkMisses.Add(1)

	raw, err := s.readCompressedBytes(ctx, img.RepoHost, img.RepoPath, dev, ch.CompOff, ch.CompSize)
	if err != nil {
		return nil, err
	}

	var plain []byte
	if ch.Flags&chunkFlagCompressed == 0 || dev.CompAlgo == compAlgoNone {
		plain = make([]byte, len(raw))
		copy(plain, raw)
	} else {
		switch dev.CompAlgo {
		case compAlgoZstd:
			dec := s.zstdDecPool.Get().(*zstd.Decoder)
			plain, err = dec.DecodeAll(raw, make([]byte, 0, ch.UncompSize))
			s.zstdDecPool.Put(dec)
			if err != nil {
				return nil, fmt.Errorf("zstd decode chunk in %s: %w", dev.BlobID[:12], err)
			}
		case compAlgoLZ4Block:
			plain = make([]byte, ch.UncompSize)
			n, err := lz4.UncompressBlock(raw, plain)
			if err != nil {
				return nil, fmt.Errorf("lz4 decode chunk in %s: %w", dev.BlobID[:12], err)
			}
			plain = plain[:n]
		case compAlgoGzip:
			gr, err := gzip.NewReader(bytes.NewReader(raw))
			if err != nil {
				return nil, err
			}
			plain, err = io.ReadAll(gr)
			_ = gr.Close()
			if err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unsupported RAFS compression algo %d", dev.CompAlgo)
		}
	}
	if uint32(len(plain)) != ch.UncompSize {
		return nil, fmt.Errorf("chunk size mismatch in %s: got %d want %d", dev.BlobID[:12], len(plain), ch.UncompSize)
	}
	s.chunkCache.Put(ckey, plain)
	return plain, nil
}

// ReadAt fills dest with bytes starting at virtual EROFS offset off.
func (s *BlobStore) ReadAt(ctx context.Context, img *RAFSImage, dest []byte, off int64) (int, error) {
	if off < 0 || uint64(off) >= img.TotalSize {
		return 0, io.EOF
	}
	reqStart := uint64(off)
	reqLen := uint64(len(dest))
	if reqStart+reqLen > img.TotalSize {
		reqLen = img.TotalSize - reqStart
	}
	out := dest[:reqLen]
	clear(out)
	reqEnd := reqStart + reqLen

	// 1. Metadata region [0 .. img.BootSize) served from image.boot via OS page cache.
	if reqStart < img.BootSize {
		mEnd := reqEnd
		if mEnd > img.BootSize {
			mEnd = img.BootSize
		}
		n := mEnd - reqStart
		if _, err := img.BootFile.ReadAt(out[:n], int64(reqStart)); err != nil && !errors.Is(err, io.EOF) {
			return 0, fmt.Errorf("reading boot metadata [%d..%d): %w", reqStart, mEnd, err)
		}
	}

	// 2. Device blob regions [dev.VirtualStart .. dev.VirtualEnd).
	for i := range img.Devices {
		dev := &img.Devices[i]
		if reqEnd <= dev.VirtualStart || reqStart >= dev.VirtualEnd {
			continue
		}
		ovStart := max(reqStart, dev.VirtualStart)
		ovEnd := min(reqEnd, dev.VirtualEnd)
		uStart := ovStart - dev.VirtualStart
		uEnd := ovEnd - dev.VirtualStart
		chunks := dev.FindOverlappingChunks(uStart, uEnd)
		for _, ch := range chunks {
			plain, err := s.getChunk(ctx, img, dev, ch)
			if err != nil {
				return 0, err
			}
			chStart := ch.UncompOff
			chEnd := chStart + uint64(ch.UncompSize)
			cLo := max(uStart, chStart)
			cHi := min(uEnd, chEnd)
			if cHi <= cLo {
				continue
			}
			dstOff := (dev.VirtualStart + cLo) - reqStart
			srcOff := cLo - chStart
			copy(out[dstOff:dstOff+(cHi-cLo)], plain[srcOff:srcOff+(cHi-cLo)])
		}
	}
	return int(reqLen), nil
}
