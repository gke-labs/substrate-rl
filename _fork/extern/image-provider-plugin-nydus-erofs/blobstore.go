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
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"math/bits"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"runtime"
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
	lruEntryOverheadBytes  = 128 // approximate map bucket + list.Element + struct overhead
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
	key  string
	val  []byte
	size int64
}

func lruEntrySize(key string, val []byte) int64 {
	return int64(cap(val)) + int64(len(key)) + lruEntryOverheadBytes
}

func newShardedLRU(totalBytes int64) *shardedLRU {
	var perShard int64
	if totalBytes > 0 {
		perShard = totalBytes / lruShards
		if perShard < 1 {
			perShard = 1
		}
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

func (c *shardedLRU) Bytes() int64 {
	var total int64
	for _, s := range c.shards {
		s.mu.Lock()
		total += s.curSize
		s.mu.Unlock()
	}
	return total
}

func (c *shardedLRU) Len() int {
	var total int
	for _, s := range c.shards {
		s.mu.Lock()
		total += len(s.items)
		s.mu.Unlock()
	}
	return total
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
	if len(val) == 0 {
		return
	}
	// Strip excess slice capacity so cached entries never pin 1.35x-2x backing arrays.
	if cap(val) > len(val) {
		exact := make([]byte, len(val))
		copy(exact, val)
		val = exact
	}
	entrySize := lruEntrySize(key, val)
	s := c.shardFor(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.maxSize <= 0 || entrySize > s.maxSize {
		if el, ok := s.items[key]; ok {
			ent := el.Value.(*lruEntry)
			delete(s.items, key)
			s.ll.Remove(el)
			s.curSize -= ent.size
		}
		return
	}
	if el, ok := s.items[key]; ok {
		ent := el.Value.(*lruEntry)
		s.curSize += entrySize - ent.size
		ent.val = val
		ent.size = entrySize
		s.ll.MoveToFront(el)
	} else {
		el := s.ll.PushFront(&lruEntry{key: key, val: val, size: entrySize})
		s.items[key] = el
		s.curSize += entrySize
	}
	for s.curSize > s.maxSize && s.ll.Len() > 0 {
		back := s.ll.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*lruEntry)
		delete(s.items, ent.key)
		s.ll.Remove(back)
		s.curSize -= ent.size
	}
}

// mulDivInt64 computes floor((val * num) / den) for non-negative val and
// 0 <= num < den without int64 multiplication overflow.
func mulDivInt64(val, num, den int64) int64 {
	if val <= 0 || num <= 0 || den <= 0 {
		return 0
	}
	hi, lo := bits.Mul64(uint64(val), uint64(num))
	q, _ := bits.Div64(hi, lo, uint64(den))
	return int64(q)
}

// scaleCacheBudgets clamps negative cache budgets to 0 and, when maxCap > 0 and
// chunkCap+winCap exceeds maxCap, scales them proportionally without int64 overflow.
func scaleCacheBudgets(chunkCap, winCap, maxCap int64) (int64, int64) {
	if chunkCap < 0 {
		chunkCap = 0
	}
	if winCap < 0 {
		winCap = 0
	}
	if maxCap <= 0 {
		return chunkCap, winCap
	}
	uChunk := uint64(chunkCap)
	uWin := uint64(winCap)
	uMax := uint64(maxCap)
	total := uChunk + uWin
	if total <= uMax || total == 0 {
		return chunkCap, winCap
	}
	hi, lo := bits.Mul64(uChunk, uMax)
	scaledChunk, _ := bits.Div64(hi, lo, total)
	scaledWin := uMax - scaledChunk
	return int64(scaledChunk), int64(scaledWin)
}

// readBoundedExact reads up to maxLen bytes from r, returning an error if r
// yields more than maxLen bytes. The returned slice has exact capacity
// (cap(out) == len(out)) to avoid io.ReadAll's slice-growth capacity slack.
func readBoundedExact(r io.Reader, maxLen int64) ([]byte, error) {
	if maxLen < 0 || maxLen == math.MaxInt64 {
		return nil, fmt.Errorf("invalid max length %d", maxLen)
	}
	var buf bytes.Buffer
	if maxLen > 0 && maxLen <= 1<<20 {
		buf.Grow(int(maxLen))
	}
	n, err := io.Copy(&buf, io.LimitReader(r, maxLen+1))
	if err != nil {
		return nil, err
	}
	if n > maxLen {
		return nil, fmt.Errorf("response exceeded %d bytes", maxLen)
	}
	b := buf.Bytes()
	if cap(b) == len(b) {
		return b, nil
	}
	exact := make([]byte, len(b))
	copy(exact, b)
	return exact, nil
}

// parseStrictUpstreamHost validates a bare "host" or "host:port" registry
// authority with no scheme, userinfo, path, query, fragment, or whitespace.
func parseStrictUpstreamHost(raw string) (string, error) {
	h := strings.TrimSpace(raw)
	if h == "" {
		return "", errors.New("empty upstream host")
	}
	if strings.ContainsAny(h, "/\\?#@ \t\r\n") {
		return "", fmt.Errorf("invalid upstream host %q", raw)
	}
	u, err := url.Parse("https://" + h)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Host != h {
		return "", fmt.Errorf("invalid upstream host %q", raw)
	}
	hostname := u.Hostname()
	if hostname == "" {
		return "", fmt.Errorf("empty hostname in %q", raw)
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("invalid port in %q", raw)
		}
	}
	return u.Host, nil
}

func isGoogleRegistry(host string) bool {
	valid, err := parseStrictUpstreamHost(host)
	if err != nil {
		return false
	}
	hostname := valid
	if h, _, err := net.SplitHostPort(valid); err == nil {
		hostname = h
	}
	hostname = strings.ToLower(hostname)
	if hostname == "gcr.io" {
		return true
	}
	if strings.HasSuffix(hostname, ".gcr.io") && len(hostname) > len(".gcr.io") {
		return true
	}
	if strings.HasSuffix(hostname, ".pkg.dev") && len(hostname) > len(".pkg.dev") {
		return true
	}
	return false
}

func authHeaderFromProto(auth *imageprovider.RegistryAuth) string {
	if auth == nil {
		return ""
	}
	switch {
	case auth.GetRegistryToken() != "":
		return "Bearer " + auth.GetRegistryToken()
	case auth.GetIdentityToken() != "":
		return "Bearer " + auth.GetIdentityToken()
	case auth.GetAuth() != "":
		return "Basic " + auth.GetAuth()
	case auth.GetUsername() != "" || auth.GetPassword() != "":
		raw := base64.StdEncoding.EncodeToString([]byte(auth.GetUsername() + ":" + auth.GetPassword()))
		return "Basic " + raw
	default:
		return ""
	}
}

func hashAuthHeader(hdr string) string {
	if hdr == "" {
		return "anon"
	}
	sum := sha256.Sum256([]byte(hdr))
	return hex.EncodeToString(sum[:16])
}

type leaseAuth struct {
	digestHex string
	host      string
	header    string
	updatedAt int64
	verified  bool   // true when verified upstream (not solely via TTL cache)
	rejected  bool   // true after upstream 401/403 rejected this credential
	verifyKey string // optional accessVerifyCache key to evict on 401/403
}

// authManager manages lease-scoped explicit registry credentials and optional
// ambient GCE metadata OAuth tokens. Explicit request/lease credentials always
// take precedence over ambient GCE metadata tokens, and ambient metadata is
// only used when allowAmbientGCE is explicitly enabled.
type authManager struct {
	mu              sync.RWMutex
	httpClient      *http.Client
	allowAmbientGCE bool
	gceToken        string
	gceExpiry       time.Time
	seq             atomic.Int64
	leaseHeaders    map[string]leaseAuth           // leaseID -> leaseAuth
	digestLeases    map[string]map[string]struct{} // digestHex -> set of leaseID
	onAuthRejected  func(verifyKey string)
}

func newAuthManager(httpClient *http.Client, allowAmbientGCE bool) *authManager {
	return &authManager{
		httpClient:      httpClient,
		allowAmbientGCE: allowAmbientGCE,
		leaseHeaders:    make(map[string]leaseAuth),
		digestLeases:    make(map[string]map[string]struct{}),
	}
}

func (a *authManager) SetOnAuthRejected(fn func(verifyKey string)) {
	a.mu.Lock()
	a.onAuthRejected = fn
	a.mu.Unlock()
}

func (a *authManager) SetLeaseAuth(leaseID, digestHex, host string, auth *imageprovider.RegistryAuth) {
	a.SetLeaseAuthVerified(leaseID, digestHex, host, auth, true, "")
}

func (a *authManager) SetLeaseAuthVerified(leaseID, digestHex, host string, auth *imageprovider.RegistryAuth, verified bool, verifyKey string) {
	if leaseID == "" || digestHex == "" {
		return
	}
	hdr := authHeaderFromProto(auth)
	if auth != nil && auth.GetServerAddress() != "" {
		if valid, err := parseStrictUpstreamHost(auth.GetServerAddress()); err == nil {
			host = valid
		}
	}
	seq := a.seq.Add(1)
	a.mu.Lock()
	defer a.mu.Unlock()
	if prev, ok := a.leaseHeaders[leaseID]; ok && prev.digestHex != digestHex {
		if set := a.digestLeases[prev.digestHex]; set != nil {
			delete(set, leaseID)
			if len(set) == 0 {
				delete(a.digestLeases, prev.digestHex)
			}
		}
	}
	a.leaseHeaders[leaseID] = leaseAuth{
		digestHex: digestHex,
		host:      host,
		header:    hdr,
		updatedAt: seq,
		verified:  verified,
		rejected:  false,
		verifyKey: verifyKey,
	}
	set := a.digestLeases[digestHex]
	if set == nil {
		set = make(map[string]struct{})
		a.digestLeases[digestHex] = set
	}
	set[leaseID] = struct{}{}
}

func (a *authManager) RefreshLeaseAuth(leaseID string, auth *imageprovider.RegistryAuth, verifyKey string) bool {
	if leaseID == "" {
		return false
	}
	hdr := authHeaderFromProto(auth)
	a.mu.Lock()
	defer a.mu.Unlock()
	rec, ok := a.leaseHeaders[leaseID]
	if !ok {
		return false
	}
	newHost := rec.host
	if auth != nil && auth.GetServerAddress() != "" {
		if valid, err := parseStrictUpstreamHost(auth.GetServerAddress()); err == nil {
			newHost = valid
		}
	}
	// Preserve updatedAt, verified/rejected state, and verifyKey when neither
	// credential nor host changed (e.g., periodic no-op RefreshAuth ticks).
	if hdr == rec.header && newHost == rec.host {
		if rec.verifyKey == "" && verifyKey != "" {
			rec.verifyKey = verifyKey
			a.leaseHeaders[leaseID] = rec
		}
		return true
	}
	rec.host = newHost
	rec.header = hdr
	rec.updatedAt = a.seq.Add(1)
	rec.verified = true
	rec.rejected = false
	rec.verifyKey = verifyKey
	a.leaseHeaders[leaseID] = rec
	return true
}

func (a *authManager) DeleteLeaseAuth(leaseID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	prev, ok := a.leaseHeaders[leaseID]
	if !ok {
		return
	}
	delete(a.leaseHeaders, leaseID)
	if set := a.digestLeases[prev.digestHex]; set != nil {
		delete(set, leaseID)
		if len(set) == 0 {
			delete(a.digestLeases, prev.digestHex)
		}
	}
}

func (a *authManager) RetainLeases(active map[string]struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for leaseID, prev := range a.leaseHeaders {
		if _, keep := active[leaseID]; keep {
			continue
		}
		delete(a.leaseHeaders, leaseID)
		if set := a.digestLeases[prev.digestHex]; set != nil {
			delete(set, leaseID)
			if len(set) == 0 {
				delete(a.digestLeases, prev.digestHex)
			}
		}
	}
}

func (a *authManager) getGCEToken(ctx context.Context, forceRefresh bool) (string, error) {
	if !a.allowAmbientGCE {
		return "", errors.New("ambient GCE auth disabled")
	}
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
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tokResp); err != nil {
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

// ResolveAuth returns explicitHdr when non-empty; otherwise it falls back to
// ambient GCE metadata OAuth tokens only when allowAmbientGCE is enabled and
// host is a Google registry.
func (a *authManager) ResolveAuth(ctx context.Context, host, explicitHdr string, forceRefresh bool) string {
	if explicitHdr != "" {
		return explicitHdr
	}
	if a.allowAmbientGCE && isGoogleRegistry(host) {
		if tok, err := a.getGCEToken(ctx, forceRefresh); err == nil && tok != "" {
			return "Bearer " + tok
		}
	}
	return ""
}

func leaseAuthRank(verified, rejected bool) int {
	if rejected {
		return 2
	}
	if verified {
		return 0
	}
	return 1
}

// explicitAuthHeadersPartitioned returns distinct explicit credentials bound to
// active leases for digestHex on host, split into non-rejected (upstream-verified
// newest-first, then TTL-cached newest-first) and rejected (newest-first).
func (a *authManager) explicitAuthHeadersPartitioned(digestHex, host string) (nonRejected, rejected []string) {
	if digestHex == "" {
		return nil, nil
	}
	type authCandidate struct {
		header    string
		rank      int
		updatedAt int64
	}
	a.mu.RLock()
	leaseSet := a.digestLeases[digestHex]
	if len(leaseSet) == 0 {
		a.mu.RUnlock()
		return nil, nil
	}
	cands := make([]authCandidate, 0, len(leaseSet))
	for leaseID := range leaseSet {
		rec, ok := a.leaseHeaders[leaseID]
		if !ok || rec.header == "" {
			continue
		}
		if rec.host != "" && rec.host != host {
			continue
		}
		cands = append(cands, authCandidate{
			header:    rec.header,
			rank:      leaseAuthRank(rec.verified, rec.rejected),
			updatedAt: rec.updatedAt,
		})
	}
	a.mu.RUnlock()
	if len(cands) == 0 {
		return nil, nil
	}
	slices.SortFunc(cands, func(a, b authCandidate) int {
		if a.rank != b.rank {
			if a.rank < b.rank {
				return -1
			}
			return 1
		}
		if a.updatedAt > b.updatedAt {
			return -1
		}
		if a.updatedAt < b.updatedAt {
			return 1
		}
		return 0
	})
	seen := make(map[string]struct{}, len(cands))
	for _, c := range cands {
		if _, dup := seen[c.header]; dup {
			continue
		}
		seen[c.header] = struct{}{}
		if c.rank == 2 {
			rejected = append(rejected, c.header)
		} else {
			nonRejected = append(nonRejected, c.header)
		}
	}
	return nonRejected, rejected
}

// ExplicitAuthHeadersForDigest returns distinct explicit credentials bound to
// active leases for digestHex on host, ordered strictly across three tiers:
// upstream-verified (newest first) -> TTL-cached (newest first) -> rejected (newest first).
func (a *authManager) ExplicitAuthHeadersForDigest(digestHex, host string) []string {
	nonRejected, rejected := a.explicitAuthHeadersPartitioned(digestHex, host)
	if len(nonRejected) == 0 && len(rejected) == 0 {
		return nil
	}
	out := make([]string, 0, len(nonRejected)+len(rejected))
	out = append(out, nonRejected...)
	out = append(out, rejected...)
	return out
}

// HasAmbientLeaseForDigest reports whether at least one active lease for
// digestHex on host carries no explicit credential (header == ""), permitting
// anonymous or ambient GCE fallback.
func (a *authManager) HasAmbientLeaseForDigest(digestHex, host string) bool {
	if digestHex == "" {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	for leaseID := range a.digestLeases[digestHex] {
		rec, ok := a.leaseHeaders[leaseID]
		if !ok || rec.header != "" {
			continue
		}
		if rec.host != "" && rec.host != host {
			continue
		}
		return true
	}
	return false
}

// MarkAuthRejected demotes active leases for digestHex on host carrying header
// (including header == "" for anonymous/ambient leases) into the rejected tier
// and invokes any registered callback (outside a.mu) to evict associated
// access-verify cache entries.
func (a *authManager) MarkAuthRejected(digestHex, host, header string) {
	if digestHex == "" {
		return
	}
	var keysToEvict []string
	seenKeys := make(map[string]struct{})
	a.mu.Lock()
	cb := a.onAuthRejected
	for leaseID := range a.digestLeases[digestHex] {
		rec, ok := a.leaseHeaders[leaseID]
		if !ok || rec.header != header {
			continue
		}
		if rec.host != "" && rec.host != host {
			continue
		}
		if rec.verified || !rec.rejected {
			rec.verified = false
			rec.rejected = true
			a.leaseHeaders[leaseID] = rec
		}
		if rec.verifyKey != "" {
			if _, dup := seenKeys[rec.verifyKey]; !dup {
				seenKeys[rec.verifyKey] = struct{}{}
				keysToEvict = append(keysToEvict, rec.verifyKey)
			}
		}
	}
	a.mu.Unlock()
	if cb != nil {
		for _, k := range keysToEvict {
			cb(k)
		}
	}
}

// MarkAuthAccepted promotes active leases for digestHex on host carrying header
// out of the rejected tier after a successful read so transient 401/403 errors
// do not permanently demote a valid credential.
func (a *authManager) MarkAuthAccepted(digestHex, host, header string) {
	if digestHex == "" {
		return
	}
	a.mu.Lock()
	for leaseID := range a.digestLeases[digestHex] {
		rec, ok := a.leaseHeaders[leaseID]
		if !ok || rec.header != header {
			continue
		}
		if rec.host != "" && rec.host != host {
			continue
		}
		if rec.rejected || !rec.verified {
			rec.rejected = false
			rec.verified = true
			a.leaseHeaders[leaseID] = rec
		}
	}
	a.mu.Unlock()
}

// AuthHeaderForDigest returns the highest-priority explicit credential bound to
// an active lease for digestHex on host (upstream-verified leases outrank
// TTL-cached leases). When every explicit credential has been rejected and an
// ambient/anonymous lease exists for (digestHex, host), it prefers the ambient
// or anonymous credential instead of returning a rejected explicit credential.
// Explicit-only digests never fall back to ambient GCE.
func (a *authManager) AuthHeaderForDigest(ctx context.Context, digestHex, host string, forceRefresh bool) string {
	nonRejected, rejected := a.explicitAuthHeadersPartitioned(digestHex, host)
	if len(nonRejected) > 0 {
		return nonRejected[0]
	}
	if a.HasAmbientLeaseForDigest(digestHex, host) {
		return a.ResolveAuth(ctx, host, "", forceRefresh)
	}
	if len(rejected) > 0 {
		return rejected[0]
	}
	return a.ResolveAuth(ctx, host, "", forceRefresh)
}

// BlobStoreOptions configures BlobStore caches, windowing, and optional mirror proxy.
type BlobStoreOptions struct {
	ChunkCacheBytes     int64
	WindowCacheBytes    int64
	MaxCacheBytes       int64 // optional combined cap across chunkCache + windowCache
	WindowSizeBytes     uint64
	BlobMirrorURLs      []string // static mirror base URLs (e.g. https://127.0.0.1:4001)
	BlobMirrorHeadless  string   // optional headless Service host:port resolved via DNS for rendezvous hashing
	BlobMirrorScheme    string   // defaults to "https"
	BlobMirrorHosts     []string // required allowlist of registry hosts routed through mirror
	BlobMirrorAuthToken string   // optional shared secret sent as X-Proxy-Auth over HTTPS mirrors
	UpstreamScheme      string   // defaults to "https"
	AllowAmbientGCEAuth bool     // explicit opt-in to use GCE metadata token when no explicit auth is provided
}

// BlobStore fetches and caches RAFS v6 chunks via HTTP Range requests with 2-tier LRU caching.
type BlobStore struct {
	httpClient          *http.Client
	mirrorClient        *http.Client
	auth                *authManager
	windowSize          uint64
	upstreamScheme      string
	blobMirrorHeadless  string
	blobMirrorScheme    string
	blobMirrorAuthToken string
	mirrorMu            sync.RWMutex
	blobMirrorURLs      []string
	blobMirrorHosts     map[string]struct{}
	chunkCache          *shardedLRU
	windowCache         *shardedLRU
	windowSF            singleflight.Group
	chunkSF             singleflight.Group
	decompSem           chan struct{}
	zstdDecPool         sync.Pool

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
	mirrorScheme := opts.BlobMirrorScheme
	if mirrorScheme == "" {
		mirrorScheme = "https"
	}
	var hostSet map[string]struct{}
	if len(opts.BlobMirrorHosts) > 0 {
		hostSet = make(map[string]struct{}, len(opts.BlobMirrorHosts))
		for _, h := range opts.BlobMirrorHosts {
			if valid, err := parseStrictUpstreamHost(h); err == nil {
				hostSet[valid] = struct{}{}
			}
		}
	}
	var urls []string
	for _, u := range opts.BlobMirrorURLs {
		if u = strings.TrimRight(strings.TrimSpace(u), "/"); u != "" {
			urls = append(urls, u)
		}
	}
	slices.Sort(urls)
	chunkCap, winCap := scaleCacheBudgets(opts.ChunkCacheBytes, opts.WindowCacheBytes, opts.MaxCacheBytes)
	decompConcurrency := runtime.GOMAXPROCS(0) * 2
	if decompConcurrency < 4 {
		decompConcurrency = 4
	}
	if decompConcurrency > 16 {
		decompConcurrency = 16
	}
	bs := &BlobStore{
		httpClient:          hc,
		mirrorClient:        mc,
		auth:                newAuthManager(hc, opts.AllowAmbientGCEAuth),
		windowSize:          winSize,
		upstreamScheme:      scheme,
		blobMirrorHeadless:  strings.TrimSpace(opts.BlobMirrorHeadless),
		blobMirrorScheme:    mirrorScheme,
		blobMirrorAuthToken: strings.TrimSpace(opts.BlobMirrorAuthToken),
		blobMirrorURLs:      urls,
		blobMirrorHosts:     hostSet,
		chunkCache:          newShardedLRU(chunkCap),
		windowCache:         newShardedLRU(winCap),
		decompSem:           make(chan struct{}, decompConcurrency),
	}
	if bs.blobMirrorHeadless != "" && len(bs.blobMirrorHosts) > 0 {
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
			dec, err := zstd.NewReader(
				nil,
				zstd.WithDecoderConcurrency(1),
				zstd.WithDecoderMaxWindow(uint64(maxChunkUncompSize)),
				zstd.WithDecoderMaxMemory(uint64(maxChunkUncompSize)*2),
			)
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
		port = "8443"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil || len(addrs) == 0 {
		return
	}
	urls := make([]string, 0, len(addrs))
	for _, ip := range addrs {
		urls = append(urls, fmt.Sprintf("%s://%s", s.blobMirrorScheme, net.JoinHostPort(ip, port)))
	}
	slices.Sort(urls)
	s.mirrorMu.Lock()
	s.blobMirrorURLs = urls
	s.mirrorMu.Unlock()
}

// pickMirrorURL selects the mirror replica for (blobID, winIdx) via rendezvous
// hashing so all nodes in a cluster route the same blob window to the same pod.
// Mirror routing requires an explicit non-empty blobMirrorHosts allowlist.
func (s *BlobStore) pickMirrorURL(host, blobID string, winIdx uint64) string {
	if len(s.blobMirrorHosts) == 0 {
		return ""
	}
	if _, ok := s.blobMirrorHosts[host]; !ok {
		return ""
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

// Warmup pre-fetches the registry auth token (if ambient GCE auth is enabled)
// and opens a warm HTTP/2 connection so the first cold PrepareImage on a fresh
// node pays no cold-start handshake.
func (s *BlobStore) Warmup(ctx context.Context, host string) {
	validHost, err := parseStrictUpstreamHost(host)
	if err != nil {
		return
	}
	u := fmt.Sprintf("%s://%s/v2/", s.upstreamScheme, validHost)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return
	}
	if hdr := s.auth.ResolveAuth(ctx, validHost, "", false); hdr != "" {
		req.Header.Set("Authorization", hdr)
	}
	if resp, err := s.httpClient.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
}

func (s *BlobStore) doAuthRequestWithAuth(ctx context.Context, host, targetURL, explicitAuth string, extraHeaders map[string]string) (*http.Response, error) {
	return s.doRequestWithResolver(ctx, http.MethodGet, targetURL, extraHeaders, explicitAuth != "", func(forceRefresh bool) string {
		return s.auth.ResolveAuth(ctx, host, explicitAuth, forceRefresh)
	})
}

func (s *BlobStore) doAuthHeadRequestWithAuth(ctx context.Context, host, targetURL, explicitAuth string, extraHeaders map[string]string) (*http.Response, error) {
	return s.doRequestWithResolver(ctx, http.MethodHead, targetURL, extraHeaders, explicitAuth != "", func(forceRefresh bool) string {
		return s.auth.ResolveAuth(ctx, host, explicitAuth, forceRefresh)
	})
}

func (s *BlobStore) doAuthRequestForDigest(ctx context.Context, digestHex, host, targetURL string, extraHeaders map[string]string) (*http.Response, error) {
	const maxExplicitAuthAttempts = 32
	tried := make(map[string]struct{})
	var lastAuthResp *http.Response

	closeLastAuthResp := func() {
		if lastAuthResp != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(lastAuthResp.Body, 512))
			_ = lastAuthResp.Body.Close()
			lastAuthResp = nil
		}
	}

	tryExplicit := func(pick func() []string) (*http.Response, error) {
		for len(tried) < maxExplicitAuthAttempts {
			candidates := pick()
			nextHdr := ""
			for _, hdr := range candidates {
				if _, seen := tried[hdr]; !seen {
					nextHdr = hdr
					break
				}
			}
			if nextHdr == "" {
				return nil, nil
			}
			closeLastAuthResp()
			tried[nextHdr] = struct{}{}
			resp, err := s.doRequestWithResolver(ctx, http.MethodGet, targetURL, extraHeaders, true, func(bool) string {
				return nextHdr
			})
			if err != nil {
				return nil, err
			}
			if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
				if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
					s.auth.MarkAuthAccepted(digestHex, host, nextHdr)
				}
				return resp, nil
			}
			s.auth.MarkAuthRejected(digestHex, host, nextHdr)
			lastAuthResp = resp
		}
		return nil, nil
	}

	// 1. Try non-rejected explicit credentials first (verified -> TTL-cached).
	if resp, err := tryExplicit(func() []string {
		nonRejected, _ := s.auth.explicitAuthHeadersPartitioned(digestHex, host)
		return nonRejected
	}); err != nil || resp != nil {
		return resp, err
	}

	// 2. When no non-rejected explicit credential remains and an ambient/anonymous
	// lease exists for (digestHex, host), try ambient/anonymous BEFORE retrying
	// already-rejected explicit credentials.
	triedAmbient := false
	if s.auth.HasAmbientLeaseForDigest(digestHex, host) {
		triedAmbient = true
		resp, err := s.doRequestWithResolver(ctx, http.MethodGet, targetURL, extraHeaders, false, func(forceRefresh bool) string {
			return s.auth.ResolveAuth(ctx, host, "", forceRefresh)
		})
		if err != nil {
			closeLastAuthResp()
			return nil, err
		}
		if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
			closeLastAuthResp()
			if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
				s.auth.MarkAuthAccepted(digestHex, host, "")
			}
			return resp, nil
		}
		s.auth.MarkAuthRejected(digestHex, host, "")
		closeLastAuthResp()
		lastAuthResp = resp
	}

	// 3. Fall back to previously rejected explicit credentials (in case a transient
	// upstream 401/403 recovered), still capped by maxExplicitAuthAttempts.
	if resp, err := tryExplicit(func() []string {
		_, rejected := s.auth.explicitAuthHeadersPartitioned(digestHex, host)
		return rejected
	}); err != nil || resp != nil {
		return resp, err
	}

	if lastAuthResp != nil {
		return lastAuthResp, nil
	}
	if triedAmbient {
		return nil, errors.New("ambient auth request failed without response")
	}

	// 4. Unleased digest (no explicit or ambient lease recorded): use ambient/anonymous resolver.
	resp, err := s.doRequestWithResolver(ctx, http.MethodGet, targetURL, extraHeaders, false, func(forceRefresh bool) string {
		return s.auth.ResolveAuth(ctx, host, "", forceRefresh)
	})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		s.auth.MarkAuthRejected(digestHex, host, "")
	} else if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		s.auth.MarkAuthAccepted(digestHex, host, "")
	}
	return resp, nil
}

func (s *BlobStore) doRequestWithResolver(ctx context.Context, method, targetURL string, extraHeaders map[string]string, hasExplicitAuth bool, resolveAuth func(forceRefresh bool) string) (*http.Response, error) {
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
		req, err := http.NewRequestWithContext(ctx, method, targetURL, nil)
		if err != nil {
			return nil, err
		}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		if req.Header.Get("Authorization") == "" || forceRefresh {
			if hdr := resolveAuth(forceRefresh); hdr != "" {
				req.Header.Set("Authorization", hdr)
			}
		}
		forceRefresh = false
		resp, err := s.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 && !hasExplicitAuth && s.auth.allowAmbientGCE {
			_ = resp.Body.Close()
			// Retry once with forced ambient token refresh when no explicit auth was given.
			forceRefresh = true
			lastErr = fmt.Errorf("HTTP 401 for %s", targetURL)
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
			lastErr = fmt.Errorf("HTTP %d for %s", resp.StatusCode, targetURL)
			continue
		}
		return resp, nil
	}
	return nil, lastErr
}

func (s *BlobStore) fetchWindowFromMirror(ctx context.Context, mirrorBase, digestHex, host, repoPath, blobID string, start, end uint64) ([]byte, error) {
	if end < start {
		return nil, fmt.Errorf("invalid range [%d-%d]", start, end)
	}
	u := fmt.Sprintf("%s/v2/%s/blobs/sha256:%s", mirrorBase, repoPath, blobID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	req.Header.Set("X-Upstream-Host", host)
	req.Header.Set("X-Dragonfly-Registry", fmt.Sprintf("%s://%s", s.upstreamScheme, host))
	// Never forward Authorization or proxy auth tokens over plaintext HTTP mirrors.
	if strings.HasPrefix(mirrorBase, "https://") {
		if hdr := s.auth.AuthHeaderForDigest(ctx, digestHex, host, false); hdr != "" {
			req.Header.Set("Authorization", hdr)
		}
		if s.blobMirrorAuthToken != "" {
			req.Header.Set("X-Proxy-Auth", s.blobMirrorAuthToken)
		}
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
	if resp.StatusCode == http.StatusOK && start > 0 {
		return nil, fmt.Errorf("mirror returned 200 OK for non-zero range start=%d", start)
	}
	wantLen := int64(end - start + 1)
	if resp.ContentLength > wantLen {
		return nil, fmt.Errorf("mirror response too large: %d > %d", resp.ContentLength, wantLen)
	}
	data, err := readBoundedExact(resp.Body, wantLen)
	if err != nil {
		return nil, fmt.Errorf("reading mirror response: %w", err)
	}
	return data, nil
}

func (s *BlobStore) fetchWindow(ctx context.Context, digestHex, host, repoPath, blobID string, compSize uint64, winIdx uint64) ([]byte, error) {
	if s.windowSize == 0 || winIdx > math.MaxUint64/s.windowSize {
		return nil, fmt.Errorf("window index %d overflow", winIdx)
	}
	start := winIdx * s.windowSize
	if compSize > 0 && start >= compSize {
		return nil, fmt.Errorf("blob %s window %d start %d >= compSize %d", shortDigest(blobID), winIdx, start, compSize)
	}
	var end uint64
	if s.windowSize-1 > math.MaxUint64-start {
		end = math.MaxUint64
	} else {
		end = start + s.windowSize - 1
	}
	if compSize > 0 && end >= compSize {
		end = compSize - 1
	}
	if end-start >= math.MaxInt64 {
		return nil, fmt.Errorf("blob %s window %d range [%d-%d] exceeds max length", shortDigest(blobID), winIdx, start, end)
	}

	cacheKey := fmt.Sprintf("%s|%s|%s/%d", host, repoPath, blobID, winIdx)
	if data, ok := s.windowCache.Get(cacheKey); ok {
		s.winHits.Add(1)
		return data, nil
	}
	s.winMisses.Add(1)

	sfKey := fmt.Sprintf("%s|%s", digestHex, cacheKey)
	ch := s.windowSF.DoChan(sfKey, func() (any, error) {
		if data, ok := s.windowCache.Get(cacheKey); ok {
			return data, nil
		}
		// Detach from the first caller's FUSE/RPC cancellation so concurrent
		// waiters on the same blob window are not poisoned if one aborts.
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer cancel()
		if mirrorBase := s.pickMirrorURL(host, blobID, winIdx); mirrorBase != "" {
			if data, merr := s.fetchWindowFromMirror(fetchCtx, mirrorBase, digestHex, host, repoPath, blobID, start, end); merr == nil {
				s.mirrorHits.Add(1)
				s.httpBytes.Add(int64(len(data)))
				s.windowCache.Put(cacheKey, data)
				return data, nil
			}
			s.mirrorFallbacks.Add(1)
		}
		u := fmt.Sprintf("%s://%s/v2/%s/blobs/sha256:%s", s.upstreamScheme, host, repoPath, blobID)
		resp, err := s.doAuthRequestForDigest(fetchCtx, digestHex, host, u, map[string]string{
			"Range": fmt.Sprintf("bytes=%d-%d", start, end),
		})
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return nil, fmt.Errorf("blob range GET %s [%d-%d]: status %d: %s", shortDigest(blobID), start, end, resp.StatusCode, string(body))
		}
		if resp.StatusCode == http.StatusOK && start > 0 {
			return nil, fmt.Errorf("blob range GET %s [%d-%d]: upstream returned 200 OK for non-zero range", shortDigest(blobID), start, end)
		}
		wantLen := int64(end - start + 1)
		data, err := readBoundedExact(resp.Body, wantLen)
		if err != nil {
			return nil, fmt.Errorf("blob range GET %s [%d-%d]: %w", shortDigest(blobID), start, end, err)
		}
		s.httpBytes.Add(int64(len(data)))
		s.windowCache.Put(cacheKey, data)
		return data, nil
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.([]byte), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *BlobStore) readCompressedBytes(ctx context.Context, digestHex, host, repoPath string, dev *RAFSDevice, compOff uint64, compLen uint32) ([]byte, error) {
	if compLen == 0 {
		return nil, nil
	}
	if compOff > math.MaxUint64-uint64(compLen) {
		return nil, fmt.Errorf("blob %s offset overflow: off=%d len=%d", shortDigest(dev.BlobID), compOff, compLen)
	}
	firstWin := compOff / s.windowSize
	lastWin := (compOff + uint64(compLen) - 1) / s.windowSize
	if firstWin == lastWin {
		win, err := s.fetchWindow(ctx, digestHex, host, repoPath, dev.BlobID, dev.CompSize, firstWin)
		if err != nil {
			return nil, err
		}
		rel := compOff - firstWin*s.windowSize
		if rel > uint64(len(win)) || uint64(compLen) > uint64(len(win))-rel {
			return nil, fmt.Errorf("blob %s window %d truncated: want [%d..%d) have %d", shortDigest(dev.BlobID), firstWin, rel, rel+uint64(compLen), len(win))
		}
		return win[rel : rel+uint64(compLen)], nil
	}
	// Chunk spans multiple windows.
	out := make([]byte, compLen)
	written := uint64(0)
	for w := firstWin; w <= lastWin; w++ {
		win, err := s.fetchWindow(ctx, digestHex, host, repoPath, dev.BlobID, dev.CompSize, w)
		if err != nil {
			return nil, err
		}
		wStart := w * s.windowSize
		lo := uint64(0)
		if compOff > wStart {
			lo = compOff - wStart
		}
		if lo >= uint64(len(win)) {
			return nil, fmt.Errorf("blob %s window %d truncated: offset %d >= len %d", shortDigest(dev.BlobID), w, lo, len(win))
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
		return nil, fmt.Errorf("blob %s multi-window read short: got %d want %d", shortDigest(dev.BlobID), written, compLen)
	}
	return out, nil
}

func chunkCacheKey(digestAlgo uint32, chunkID [32]byte) string {
	var buf [33]byte
	buf[0] = byte(digestAlgo)
	copy(buf[1:], chunkID[:])
	return string(buf[:])
}

func (s *BlobStore) getChunk(ctx context.Context, img *RAFSImage, dev *RAFSDevice, ch RAFSChunk) ([]byte, error) {
	if ch.UncompSize == 0 || ch.UncompSize > maxChunkUncompSize {
		return nil, fmt.Errorf("chunk uncomp size %d out of bounds (max %d)", ch.UncompSize, maxChunkUncompSize)
	}
	if dev.DigestAlgo != digestAlgoBlake3 && dev.DigestAlgo != digestAlgoSha256 {
		return nil, fmt.Errorf("unsupported RAFS digest algorithm %d", dev.DigestAlgo)
	}
	ckey := chunkCacheKey(dev.DigestAlgo, ch.ChunkID)
	if data, ok := s.chunkCache.Get(ckey); ok && uint32(len(data)) == ch.UncompSize {
		s.chunkHits.Add(1)
		return data, nil
	}
	s.chunkMisses.Add(1)

	imgKey := img.scopeKey()
	sfKey := fmt.Sprintf("%s|%s|%s|%d|%d", imgKey, dev.BlobID, ckey, ch.CompOff, ch.CompSize)
	resCh := s.chunkSF.DoChan(sfKey, func() (any, error) {
		if data, ok := s.chunkCache.Get(ckey); ok && uint32(len(data)) == ch.UncompSize {
			return data, nil
		}
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer cancel()

		raw, err := s.readCompressedBytes(fetchCtx, imgKey, img.RepoHost, img.RepoPath, dev, ch.CompOff, ch.CompSize)
		if err != nil {
			return nil, err
		}

		// Bound concurrent chunk decompressions to prevent zstd decoder memory spikes.
		select {
		case s.decompSem <- struct{}{}:
		case <-fetchCtx.Done():
			return nil, fetchCtx.Err()
		}
		plain, err := s.decompressChunk(dev, ch, raw)
		<-s.decompSem
		if err != nil {
			return nil, err
		}
		if uint32(len(plain)) != ch.UncompSize {
			return nil, fmt.Errorf("chunk size mismatch in %s: got %d want %d", shortDigest(dev.BlobID), len(plain), ch.UncompSize)
		}
		if err := verifyChunkDigest(dev.DigestAlgo, ch.ChunkID, plain); err != nil {
			return nil, fmt.Errorf("verifying chunk in %s: %w", shortDigest(dev.BlobID), err)
		}
		s.chunkCache.Put(ckey, plain)
		return plain, nil
	})
	select {
	case res := <-resCh:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.([]byte), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *BlobStore) decompressChunk(dev *RAFSDevice, ch RAFSChunk, raw []byte) ([]byte, error) {
	if ch.Flags&chunkFlagCompressed == 0 || dev.CompAlgo == compAlgoNone {
		plain := make([]byte, len(raw))
		copy(plain, raw)
		return plain, nil
	}
	switch dev.CompAlgo {
	case compAlgoZstd:
		dec := s.zstdDecPool.Get().(*zstd.Decoder)
		plain, err := dec.DecodeAll(raw, make([]byte, 0, ch.UncompSize))
		s.zstdDecPool.Put(dec)
		if err != nil {
			return nil, fmt.Errorf("zstd decode chunk in %s: %w", shortDigest(dev.BlobID), err)
		}
		if cap(plain) > len(plain) {
			exact := make([]byte, len(plain))
			copy(exact, plain)
			plain = exact
		}
		return plain, nil
	case compAlgoLZ4Block:
		plain := make([]byte, ch.UncompSize)
		n, err := lz4.UncompressBlock(raw, plain)
		if err != nil {
			return nil, fmt.Errorf("lz4 decode chunk in %s: %w", shortDigest(dev.BlobID), err)
		}
		return plain[:n], nil
	case compAlgoGzip:
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		plain, err := readBoundedExact(gr, int64(ch.UncompSize))
		_ = gr.Close()
		if err != nil {
			return nil, fmt.Errorf("gzip chunk in %s: %w", shortDigest(dev.BlobID), err)
		}
		return plain, nil
	default:
		return nil, fmt.Errorf("unsupported RAFS compression algo %d", dev.CompAlgo)
	}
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
		if _, err := img.ReadBootAt(out[:n], int64(reqStart)); err != nil && !errors.Is(err, io.EOF) {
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
