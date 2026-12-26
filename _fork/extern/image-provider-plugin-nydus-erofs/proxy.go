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
	"container/list"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	proxyAuthCacheTTL        = 60 * time.Second
	proxyAuthCacheMaxEntries = 8192
)

type proxyAuthEntry struct {
	key string
	exp time.Time
}

// rangeProxyOptions configures rangeCacheProxy security and cache behavior.
type rangeProxyOptions struct {
	CacheBytes        int64
	AllowedHosts      []string // required allowlist of upstream registry hosts
	ProxyAuthToken    string   // optional shared secret required in X-Proxy-Auth for trusted callers
	AllowHTTPUpstream bool     // test-only escape hatch; production always requires https
}

// rangeCacheProxy is a stateless, empty-at-startup in-memory HTTP Range caching
// proxy with singleflight coalescing for content-addressed OCI data blobs.
// Multiple replicas behind a headless Kubernetes Service can be addressed via
// --blob-mirror-headless using rendezvous hashing by blob digest so every node
// in a large cluster shares one cold pull per shared base-OS blob window.
type rangeCacheProxy struct {
	store             *BlobStore
	cache             *shardedLRU
	sf                singleflight.Group
	maxObjLen         int64
	allowedHosts      map[string]struct{}
	proxyAuthToken    string
	allowHTTPUpstream bool

	authMu    sync.RWMutex
	authCache map[string]*list.Element // host|repo|digest|authHash -> *proxyAuthEntry
	authOrder *list.List               // front=newest, back=oldest (fixed TTL => expiry-ordered)

	hits        atomic.Int64
	misses      atomic.Int64
	coalesced   atomic.Int64
	upstreamErr atomic.Int64
	servedBytes atomic.Int64
}

func newRangeCacheProxy(store *BlobStore, opts rangeProxyOptions) *rangeCacheProxy {
	cacheBytes := opts.CacheBytes
	if cacheBytes < 64<<20 {
		cacheBytes = 64 << 20
	}
	allowed := make(map[string]struct{}, len(opts.AllowedHosts))
	for _, h := range opts.AllowedHosts {
		if valid, err := parseStrictUpstreamHost(h); err == nil {
			allowed[valid] = struct{}{}
		}
	}
	return &rangeCacheProxy{
		store:             store,
		cache:             newShardedLRU(cacheBytes),
		maxObjLen:         16 << 20, // cap per-range entry at 16 MiB
		allowedHosts:      allowed,
		proxyAuthToken:    strings.TrimSpace(opts.ProxyAuthToken),
		allowHTTPUpstream: opts.AllowHTTPUpstream,
		authCache:         make(map[string]*list.Element),
		authOrder:         list.New(),
	}
}

// extractBlobPathAndDigest validates "/v2/<repo>/blobs/sha256:<64-lowercase-hex>"
// and returns (repo, "sha256:<hex>", true).
func extractBlobPathAndDigest(urlPath string) (string, string, bool) {
	if !strings.HasPrefix(urlPath, "/v2/") {
		return "", "", false
	}
	if strings.ContainsAny(urlPath, "?#\\ \t\r\n") {
		return "", "", false
	}
	idx := strings.Index(urlPath, "/blobs/sha256:")
	if idx <= len("/v2/") {
		return "", "", false
	}
	repo := urlPath[len("/v2/"):idx]
	if !isValidRepoPath(repo) {
		return "", "", false
	}
	digest := urlPath[idx+len("/blobs/"):]
	if _, ok := parseSHA256Digest(digest); !ok {
		return "", "", false
	}
	return repo, digest, true
}

func isValidRepoPath(repo string) bool {
	if repo == "" || strings.HasPrefix(repo, "/") || strings.HasSuffix(repo, "/") || strings.ContainsAny(repo, "?#\\@ \t\r\n") {
		return false
	}
	for _, seg := range strings.Split(repo, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// parseByteRange parses a single bounded "bytes=<start>-<end>" Range header.
// Multi-range and open-ended ranges are rejected.
func parseByteRange(rng string, maxLen uint64) (uint64, uint64, string, error) {
	rng = strings.TrimSpace(rng)
	if !strings.HasPrefix(rng, "bytes=") {
		return 0, 0, "", errors.New("Range must start with bytes=")
	}
	spec := strings.TrimPrefix(rng, "bytes=")
	if strings.ContainsRune(spec, ',') {
		return 0, 0, "", errors.New("multi-range requests are not supported")
	}
	parts := strings.Split(spec, "-")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return 0, 0, "", errors.New("Range must specify closed bytes=start-end")
	}
	start, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil {
		return 0, 0, "", fmt.Errorf("invalid range start: %w", err)
	}
	end, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil {
		return 0, 0, "", fmt.Errorf("invalid range end: %w", err)
	}
	if end < start {
		return 0, 0, "", errors.New("range end < start")
	}
	if maxLen == 0 || end-start >= maxLen {
		return 0, 0, "", fmt.Errorf("range span %d exceeds max %d", end-start, maxLen)
	}
	return start, end, fmt.Sprintf("bytes=%d-%d", start, end), nil
}

func (p *rangeCacheProxy) parseUpstream(r *http.Request) (scheme, host string, statusCode int, err error) {
	scheme = "https"
	if p.allowHTTPUpstream && p.store.upstreamScheme == "http" {
		scheme = "http"
	}

	rawHost := strings.TrimSpace(r.Header.Get("X-Upstream-Host"))
	if rawHost == "" {
		reg := strings.TrimSpace(r.Header.Get("X-Dragonfly-Registry"))
		if reg == "" {
			return "", "", http.StatusBadRequest, errors.New("missing X-Upstream-Host or X-Dragonfly-Registry header")
		}
		switch {
		case strings.HasPrefix(reg, "https://"):
			scheme = "https"
			rawHost = strings.TrimSuffix(strings.TrimPrefix(reg, "https://"), "/")
		case strings.HasPrefix(reg, "http://"):
			if !p.allowHTTPUpstream {
				return "", "", http.StatusBadRequest, errors.New("plaintext http upstream is not allowed")
			}
			scheme = "http"
			rawHost = strings.TrimSuffix(strings.TrimPrefix(reg, "http://"), "/")
		case strings.Contains(reg, "://"):
			return "", "", http.StatusBadRequest, errors.New("unsupported upstream scheme")
		default:
			rawHost = strings.TrimSuffix(reg, "/")
		}
	}
	validHost, perr := parseStrictUpstreamHost(rawHost)
	if perr != nil {
		return "", "", http.StatusBadRequest, perr
	}
	if len(p.allowedHosts) == 0 {
		return "", "", http.StatusForbidden, errors.New("upstream host allowlist is empty")
	}
	if _, ok := p.allowedHosts[validHost]; !ok {
		return "", "", http.StatusForbidden, fmt.Errorf("upstream host %q is not allowlisted", validHost)
	}
	return scheme, validHost, http.StatusOK, nil
}

func (p *rangeCacheProxy) isAuthCached(key string) bool {
	now := time.Now()
	p.authMu.RLock()
	el, ok := p.authCache[key]
	var exp time.Time
	if ok {
		exp = el.Value.(*proxyAuthEntry).exp
	}
	p.authMu.RUnlock()
	return ok && now.Before(exp)
}

func (p *rangeCacheProxy) recordAuthOK(key string) {
	now := time.Now()
	exp := now.Add(proxyAuthCacheTTL)
	p.authMu.Lock()
	if el, ok := p.authCache[key]; ok {
		el.Value.(*proxyAuthEntry).exp = exp
		p.authOrder.MoveToFront(el)
		p.authMu.Unlock()
		return
	}
	// Evict expired entries from the oldest tail in O(1) amortized.
	for back := p.authOrder.Back(); back != nil; {
		prev := back.Prev()
		ent := back.Value.(*proxyAuthEntry)
		if now.Before(ent.exp) {
			break
		}
		delete(p.authCache, ent.key)
		p.authOrder.Remove(back)
		back = prev
	}
	// Hard-cap active entries at proxyAuthCacheMaxEntries via LRU eviction.
	for len(p.authCache) >= proxyAuthCacheMaxEntries {
		back := p.authOrder.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*proxyAuthEntry)
		delete(p.authCache, ent.key)
		p.authOrder.Remove(back)
	}
	el := p.authOrder.PushFront(&proxyAuthEntry{key: key, exp: exp})
	p.authCache[key] = el
	p.authMu.Unlock()
}

// verifyCallerAccess checks caller authorization against upstream using HEAD
// with the same credential mode as the miss path (the caller's own Authorization
// header, or ambient GCE auth only for trusted cluster callers with empty
// callerAuth when --allow-ambient-gce-auth is explicitly enabled).
func (p *rangeCacheProxy) verifyCallerAccess(ctx context.Context, authKey, upstreamHost, upURL, callerAuth string) (int, error) {
	if p.isAuthCached(authKey) {
		return http.StatusOK, nil
	}
	var (
		resp *http.Response
		err  error
	)
	if callerAuth != "" || p.proxyAuthToken == "" {
		req, rerr := http.NewRequestWithContext(ctx, http.MethodHead, upURL, nil)
		if rerr != nil {
			return http.StatusBadGateway, rerr
		}
		if callerAuth != "" {
			req.Header.Set("Authorization", callerAuth)
		}
		resp, err = p.store.httpClient.Do(req)
	} else {
		resp, err = p.store.doAuthHeadRequestWithAuth(ctx, upstreamHost, upURL, "", nil)
	}
	if err != nil {
		return http.StatusBadGateway, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
		p.recordAuthOK(authKey)
		return http.StatusOK, nil
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return resp.StatusCode, fmt.Errorf("upstream rejected caller authorization: HTTP %d", resp.StatusCode)
	}
	return http.StatusBadGateway, fmt.Errorf("upstream HEAD status %d", resp.StatusCode)
}

type proxyUpstreamError struct {
	statusCode int
	err        error
}

func (e *proxyUpstreamError) Error() string { return e.err.Error() }

func (p *rangeCacheProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if p.proxyAuthToken != "" {
		got := r.Header.Get("X-Proxy-Auth")
		if subtle.ConstantTimeCompare([]byte(got), []byte(p.proxyAuthToken)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}
	repo, digest, ok := extractBlobPathAndDigest(r.URL.Path)
	if !ok {
		http.Error(w, "only /v2/<repo>/blobs/sha256:<64-hex> is supported", http.StatusBadRequest)
		return
	}
	start, end, canonicalRng, err := parseByteRange(r.Header.Get("Range"), uint64(p.maxObjLen))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	upstreamScheme, upstreamHost, statusCode, err := p.parseUpstream(r)
	if err != nil {
		http.Error(w, err.Error(), statusCode)
		return
	}

	callerAuth := r.Header.Get("Authorization")
	authHash := hashAuthHeader(callerAuth)
	upURL := fmt.Sprintf("%s://%s/v2/%s/blobs/%s", upstreamScheme, upstreamHost, repo, digest)
	authKey := upstreamHost + "|" + repo + "|" + digest + "|" + authHash
	cacheKey := upstreamHost + "|" + repo + "|" + digest + "|" + canonicalRng

	// Always verify caller authorization on cache hits before serving cached bytes,
	// even when proxyAuthToken is set and callerAuth is empty, so tenants sharing
	// the cluster proxy token cannot read another tenant's private cached blobs.
	if data, hit := p.cache.Get(cacheKey); hit {
		code, verr := p.verifyCallerAccess(r.Context(), authKey, upstreamHost, upURL, callerAuth)
		if verr != nil {
			http.Error(w, verr.Error(), code)
			return
		}
		p.hits.Add(1)
		p.servedBytes.Add(int64(len(data)))
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Cache", "HIT")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data)
		return
	}

	// Singleflight coalesce concurrent misses for the same (host, repo, blob, range, auth).
	// Including authHash prevents an unauthorized caller from piggybacking on an
	// authorized caller's in-flight upstream fetch.
	sfKey := cacheKey + "|" + authHash
	ch := p.sf.DoChan(sfKey, func() (any, error) {
		if data, hit := p.cache.Get(cacheKey); hit {
			fctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			code, verr := p.verifyCallerAccess(fctx, authKey, upstreamHost, upURL, callerAuth)
			cancel()
			if verr != nil {
				return nil, &proxyUpstreamError{statusCode: code, err: verr}
			}
			return data, nil
		}
		p.misses.Add(1)
		fctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()

		extra := map[string]string{"Range": canonicalRng}
		var resp *http.Response
		var ferr error
		if callerAuth != "" || p.proxyAuthToken == "" {
			// Use only the caller's own Authorization header (or unauthenticated)
			// when callers are not authenticated as trusted cluster peers.
			req, rerr := http.NewRequestWithContext(fctx, http.MethodGet, upURL, nil)
			if rerr != nil {
				p.upstreamErr.Add(1)
				return nil, &proxyUpstreamError{statusCode: http.StatusBadGateway, err: rerr}
			}
			req.Header.Set("Range", canonicalRng)
			if callerAuth != "" {
				req.Header.Set("Authorization", callerAuth)
			}
			resp, ferr = p.store.httpClient.Do(req)
		} else {
			// Trusted cluster caller with no per-tenant header: allow store auth
			// (ambient GCE only when explicitly enabled on store).
			resp, ferr = p.store.doAuthRequestWithAuth(fctx, upstreamHost, upURL, "", extra)
		}
		if ferr != nil {
			p.upstreamErr.Add(1)
			return nil, &proxyUpstreamError{statusCode: http.StatusBadGateway, err: ferr}
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return nil, &proxyUpstreamError{
				statusCode: resp.StatusCode,
				err:        fmt.Errorf("upstream status %d: %s", resp.StatusCode, string(body)),
			}
		}
		if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
			p.upstreamErr.Add(1)
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return nil, &proxyUpstreamError{
				statusCode: http.StatusBadGateway,
				err:        fmt.Errorf("upstream status %d: %s", resp.StatusCode, string(body)),
			}
		}
		if resp.StatusCode == http.StatusOK && start > 0 {
			p.upstreamErr.Add(1)
			return nil, &proxyUpstreamError{
				statusCode: http.StatusBadGateway,
				err:        fmt.Errorf("upstream returned 200 OK for non-zero range start=%d", start),
			}
		}
		wantMax := int64(end - start + 1)
		if wantMax > p.maxObjLen {
			wantMax = p.maxObjLen
		}
		data, rerr := readBoundedExact(resp.Body, wantMax)
		if rerr != nil {
			p.upstreamErr.Add(1)
			return nil, &proxyUpstreamError{statusCode: http.StatusBadGateway, err: rerr}
		}
		p.store.httpBytes.Add(int64(len(data)))
		p.recordAuthOK(authKey)
		p.cache.Put(cacheKey, data)
		return data, nil
	})

	var res singleflight.Result
	select {
	case res = <-ch:
	case <-r.Context().Done():
		return
	}
	if res.Err != nil {
		code := http.StatusBadGateway
		var perr *proxyUpstreamError
		if errors.As(res.Err, &perr) {
			code = perr.statusCode
		}
		slog.Warn("range-proxy upstream fetch failed", slog.String("digest", digest[:19]), slog.String("range", canonicalRng), slog.Any("err", res.Err))
		http.Error(w, res.Err.Error(), code)
		return
	}
	if res.Shared {
		p.coalesced.Add(1)
	}
	data := res.Val.([]byte)
	p.servedBytes.Add(int64(len(data)))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Cache", "MISS")
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(data)
}
