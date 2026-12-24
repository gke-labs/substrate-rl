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
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
)

func TestBlobStoreMirrorHitAndHostFilter(t *testing.T) {
	payload := bytes.Repeat([]byte("A"), 4096)
	var mirrorReqs, upstreamReqs atomic.Int64
	var gotUpstreamHdr, gotMirrorAuth string

	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorReqs.Add(1)
		gotUpstreamHdr = r.Header.Get("X-Upstream-Host")
		gotMirrorAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload)
	}))
	defer mirror.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamReqs.Add(1)
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload)
	}))
	defer upstream.Close()

	upHost := strings.TrimPrefix(upstream.URL, "http://")
	digestHex := strings.Repeat("1", 64)
	bs := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		WindowSizeBytes:  4096,
		BlobMirrorURLs:   []string{mirror.URL},
		BlobMirrorHosts:  []string{upHost},
		UpstreamScheme:   "http",
	})
	bs.auth.SetLeaseAuth("lease-1", digestHex, upHost, &imageprovider.RegistryAuth{RegistryToken: "secret-tok"})

	data, err := bs.fetchWindow(context.Background(), digestHex, upHost, "proj/repo", strings.Repeat("a", 64), uint64(len(payload)), 0)
	if err != nil {
		t.Fatalf("fetchWindow failed: %v", err)
	}
	if !bytes.Equal(data, payload) {
		t.Fatalf("unexpected payload length=%d", len(data))
	}
	if mirrorReqs.Load() != 1 || upstreamReqs.Load() != 0 {
		t.Fatalf("expected mirror=1 upstream=0, got mirror=%d upstream=%d", mirrorReqs.Load(), upstreamReqs.Load())
	}
	if bs.mirrorHits.Load() != 1 || bs.mirrorFallbacks.Load() != 0 {
		t.Fatalf("expected mirrorHits=1 fallbacks=0, got hits=%d fallbacks=%d", bs.mirrorHits.Load(), bs.mirrorFallbacks.Load())
	}
	if gotUpstreamHdr != upHost {
		t.Fatalf("X-Upstream-Host = %q, want %q", gotUpstreamHdr, upHost)
	}
	// Plaintext http:// mirror must NEVER receive Authorization headers.
	if gotMirrorAuth != "" {
		t.Fatalf("plaintext HTTP mirror received Authorization header %q", gotMirrorAuth)
	}

	// HTTPS mirror DOES receive Authorization header.
	var gotTLSAuth string
	tlsMirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTLSAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload)
	}))
	defer tlsMirror.Close()
	bsTLS := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		WindowSizeBytes:  4096,
		BlobMirrorURLs:   []string{tlsMirror.URL},
		BlobMirrorHosts:  []string{upHost},
		UpstreamScheme:   "http",
	})
	bsTLS.mirrorClient = tlsMirror.Client()
	bsTLS.auth.SetLeaseAuth("lease-1", digestHex, upHost, &imageprovider.RegistryAuth{RegistryToken: "secret-tok"})
	if _, err := bsTLS.fetchWindow(context.Background(), digestHex, upHost, "proj/repo", strings.Repeat("e", 64), uint64(len(payload)), 0); err != nil {
		t.Fatalf("TLS mirror fetchWindow failed: %v", err)
	}
	if gotTLSAuth != "Bearer secret-tok" {
		t.Fatalf("HTTPS mirror Authorization = %q, want %q", gotTLSAuth, "Bearer secret-tok")
	}

	// Without BlobMirrorHosts, pickMirrorURL must refuse to route to the mirror.
	bsNoHosts := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		WindowSizeBytes:  4096,
		BlobMirrorURLs:   []string{mirror.URL},
		UpstreamScheme:   "http",
	})
	if got := bsNoHosts.pickMirrorURL(upHost, strings.Repeat("a", 64), 0); got != "" {
		t.Fatalf("pickMirrorURL with empty BlobMirrorHosts = %q, want empty", got)
	}
}

func TestBlobStoreMirrorFallbackToUpstream(t *testing.T) {
	payload := bytes.Repeat([]byte("B"), 2048)
	var mirrorReqs, upstreamReqs atomic.Int64

	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorReqs.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer mirror.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamReqs.Add(1)
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload)
	}))
	defer upstream.Close()

	upHost := strings.TrimPrefix(upstream.URL, "http://")
	bs := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		WindowSizeBytes:  4096,
		BlobMirrorURLs:   []string{mirror.URL},
		BlobMirrorHosts:  []string{upHost},
		UpstreamScheme:   "http",
	})

	data, err := bs.fetchWindow(context.Background(), strings.Repeat("2", 64), upHost, "proj/repo", strings.Repeat("b", 64), uint64(len(payload)), 0)
	if err != nil {
		t.Fatalf("fetchWindow fallback failed: %v", err)
	}
	if !bytes.Equal(data, payload) {
		t.Fatalf("unexpected fallback payload len=%d", len(data))
	}
	if mirrorReqs.Load() != 1 || upstreamReqs.Load() != 1 {
		t.Fatalf("expected mirror=1 upstream=1, got mirror=%d upstream=%d", mirrorReqs.Load(), upstreamReqs.Load())
	}
	if bs.mirrorFallbacks.Load() != 1 || bs.mirrorHits.Load() != 0 {
		t.Fatalf("expected fallbacks=1 hits=0, got fallbacks=%d hits=%d", bs.mirrorFallbacks.Load(), bs.mirrorHits.Load())
	}
}

func TestRangeCacheProxyCoalescesAndCaches(t *testing.T) {
	payload := bytes.Repeat([]byte("C"), 4096)
	var upstreamReqs atomic.Int64

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamReqs.Add(1)
		time.Sleep(40 * time.Millisecond)
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload)
	}))
	defer upstream.Close()
	upHost := strings.TrimPrefix(upstream.URL, "http://")

	proxyStore := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	proxy := newRangeCacheProxy(proxyStore, rangeProxyOptions{
		CacheBytes:        64 << 20,
		AllowedHosts:      []string{upHost},
		AllowHTTPUpstream: true,
	})
	proxySrv := httptest.NewServer(proxy)
	defer proxySrv.Close()

	// 8 concurrent cold nodes requesting the exact same blob range must coalesce to 1 upstream fetch.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cli := newBlobStoreWithOptions(BlobStoreOptions{
				ChunkCacheBytes:  1 << 20,
				WindowCacheBytes: 1 << 20,
				WindowSizeBytes:  4096,
				BlobMirrorURLs:   []string{proxySrv.URL},
				BlobMirrorHosts:  []string{upHost},
				UpstreamScheme:   "http",
			})
			got, err := cli.fetchWindow(context.Background(), strings.Repeat("3", 64), upHost, "proj/repo", strings.Repeat("c", 64), uint64(len(payload)), 0)
			if err != nil {
				errs <- err
				return
			}
			if !bytes.Equal(got, payload) {
				errs <- context.DeadlineExceeded
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent fetch failed: %v", err)
	}
	if upstreamReqs.Load() != 1 {
		t.Fatalf("expected 1 coalesced upstream request, got %d", upstreamReqs.Load())
	}

	// Next cold node must get a pure RAM cache HIT (0 additional upstream requests).
	cli2 := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		WindowSizeBytes:  4096,
		BlobMirrorURLs:   []string{proxySrv.URL},
		BlobMirrorHosts:  []string{upHost},
		UpstreamScheme:   "http",
	})
	if _, err := cli2.fetchWindow(context.Background(), strings.Repeat("3", 64), upHost, "proj/repo", strings.Repeat("c", 64), uint64(len(payload)), 0); err != nil {
		t.Fatalf("cached fetch failed: %v", err)
	}
	if upstreamReqs.Load() != 1 || proxy.hits.Load() != 1 {
		t.Fatalf("expected upstream=1 hits=1, got upstream=%d hits=%d", upstreamReqs.Load(), proxy.hits.Load())
	}
}

func TestFetchWindowSingleflightSurvivesFirstCallerCancelAndReturnsPromptly(t *testing.T) {
	payload := bytes.Repeat([]byte("D"), 4096)
	started := make(chan struct{})
	release := make(chan struct{})

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload)
	}))
	defer upSrv.Close()
	upHost := strings.TrimPrefix(upSrv.URL, "http://")

	bs := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		WindowSizeBytes:  4096,
		UpstreamScheme:   "http",
	})
	blobID := strings.Repeat("d", 64)
	digestHex := strings.Repeat("4", 64)

	ctx1, cancel1 := context.WithCancel(context.Background())
	caller1Done := make(chan error, 1)
	caller2Done := make(chan error, 1)
	go func() {
		_, err := bs.fetchWindow(ctx1, digestHex, upHost, "proj/repo", blobID, uint64(len(payload)), 0)
		caller1Done <- err
	}()
	<-started
	go func() {
		_, err := bs.fetchWindow(context.Background(), digestHex, upHost, "proj/repo", blobID, uint64(len(payload)), 0)
		caller2Done <- err
	}()
	time.Sleep(30 * time.Millisecond)
	// Cancel caller 1: DoChan must return context.Canceled immediately BEFORE upstream completes.
	cancel1()
	select {
	case err := <-caller1Done:
		if err != context.Canceled {
			t.Fatalf("caller 1 err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("caller 1 blocked on singleflight after context cancel")
	}
	close(release)
	if err := <-caller2Done; err != nil {
		t.Fatalf("second waiter poisoned by first caller cancel: %v", err)
	}
}

func TestFetchWindowRejects200OnNonZeroRangeOversizedAndTruncatedMultiWindow(t *testing.T) {
	t.Run("200 OK on non-zero range rejected", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Repeat([]byte("X"), 4096))
		}))
		defer up.Close()
		upHost := strings.TrimPrefix(up.URL, "http://")
		bs := newBlobStoreWithOptions(BlobStoreOptions{
			ChunkCacheBytes:  1 << 20,
			WindowCacheBytes: 1 << 20,
			WindowSizeBytes:  4096,
			UpstreamScheme:   "http",
		})
		if _, err := bs.fetchWindow(context.Background(), strings.Repeat("5", 64), upHost, "p/r", strings.Repeat("a", 64), 8192, 1); err == nil {
			t.Fatal("expected error when upstream returns 200 OK for winIdx=1")
		}
	})

	t.Run("start >= compSize rejected", func(t *testing.T) {
		bs := newBlobStoreWithOptions(BlobStoreOptions{
			ChunkCacheBytes:  1 << 20,
			WindowCacheBytes: 1 << 20,
			WindowSizeBytes:  4096,
			UpstreamScheme:   "http",
		})
		if _, err := bs.fetchWindow(context.Background(), strings.Repeat("5", 64), "example.com", "p/r", strings.Repeat("a", 64), 4096, 1); err == nil {
			t.Fatal("expected error when start >= compSize")
		}
	})

	t.Run("oversized body rejected", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(bytes.Repeat([]byte("Y"), 5000))
		}))
		defer up.Close()
		upHost := strings.TrimPrefix(up.URL, "http://")
		bs := newBlobStoreWithOptions(BlobStoreOptions{
			ChunkCacheBytes:  1 << 20,
			WindowCacheBytes: 1 << 20,
			WindowSizeBytes:  4096,
			UpstreamScheme:   "http",
		})
		if _, err := bs.fetchWindow(context.Background(), strings.Repeat("5", 64), upHost, "p/r", strings.Repeat("a", 64), 8192, 0); err == nil {
			t.Fatal("expected error for oversized window response")
		}
	})

	t.Run("truncated multi-window does not underflow or panic", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusPartialContent)
			// Return only 10 bytes even though compOff starts at 3000 inside window 0.
			_, _ = w.Write([]byte("short-body"))
		}))
		defer up.Close()
		upHost := strings.TrimPrefix(up.URL, "http://")
		bs := newBlobStoreWithOptions(BlobStoreOptions{
			ChunkCacheBytes:  1 << 20,
			WindowCacheBytes: 1 << 20,
			WindowSizeBytes:  4096,
			UpstreamScheme:   "http",
		})
		dev := &RAFSDevice{BlobID: strings.Repeat("a", 64), CompSize: 8192}
		if _, err := bs.readCompressedBytes(context.Background(), strings.Repeat("5", 64), upHost, "p/r", dev, 3000, 2000); err == nil {
			t.Fatal("expected error for truncated multi-window response")
		}
	})

	t.Run("gzip bomb rejected by LimitReader", func(t *testing.T) {
		var gzBuf bytes.Buffer
		gw := gzip.NewWriter(&gzBuf)
		_, _ = gw.Write(bytes.Repeat([]byte("Z"), 64*1024))
		_ = gw.Close()
		comp := gzBuf.Bytes()

		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(comp)
		}))
		defer up.Close()
		upHost := strings.TrimPrefix(up.URL, "http://")
		bs := newBlobStoreWithOptions(BlobStoreOptions{
			ChunkCacheBytes:  1 << 20,
			WindowCacheBytes: 1 << 20,
			WindowSizeBytes:  4096,
			UpstreamScheme:   "http",
		})
		img := &RAFSImage{DigestHex: strings.Repeat("6", 64), RepoHost: upHost, RepoPath: "p/r"}
		dev := &RAFSDevice{
			BlobID:     strings.Repeat("b", 64),
			CompAlgo:   compAlgoGzip,
			DigestAlgo: digestAlgoSha256,
			CompSize:   uint64(len(comp)),
		}
		ch := RAFSChunk{
			ChunkID:    sha256.Sum256([]byte("small")),
			Flags:      chunkFlagCompressed,
			CompSize:   uint32(len(comp)),
			UncompSize: 5, // maliciously smaller than 64 KiB decompressed gzip stream
			CompOff:    0,
		}
		if _, err := bs.getChunk(context.Background(), img, dev, ch); err == nil {
			t.Fatal("expected error for oversized gzip decompression")
		}
	})
}

func TestAuthManagerLeaseIsolationAndExplicitPrecedence(t *testing.T) {
	am := newAuthManager(http.DefaultClient, false)
	d1 := strings.Repeat("1", 64)
	d2 := strings.Repeat("2", 64)
	d3 := strings.Repeat("3", 64)
	host := "us-central1-docker.pkg.dev"

	am.SetLeaseAuth("lease-a", d1, host, &imageprovider.RegistryAuth{RegistryToken: "tok-a"})
	am.SetLeaseAuth("lease-b", d2, host, &imageprovider.RegistryAuth{RegistryToken: "tok-b"})

	// Each digest gets only its own lease's token; unauthenticated digest d3 gets nothing.
	if got := am.AuthHeaderForDigest(context.Background(), d1, host, false); got != "Bearer tok-a" {
		t.Fatalf("d1 auth = %q, want Bearer tok-a", got)
	}
	if got := am.AuthHeaderForDigest(context.Background(), d2, host, false); got != "Bearer tok-b" {
		t.Fatalf("d2 auth = %q, want Bearer tok-b", got)
	}
	if got := am.AuthHeaderForDigest(context.Background(), d3, host, false); got != "" {
		t.Fatalf("unauthenticated d3 auth = %q, want empty", got)
	}

	// Even when ambient GCE auth is enabled and cached, explicit RegistryAuth wins.
	amOptIn := newAuthManager(http.DefaultClient, true)
	amOptIn.gceToken = "ambient-gce-tok"
	amOptIn.gceExpiry = time.Now().Add(time.Hour)
	amOptIn.SetLeaseAuth("lease-a", d1, host, &imageprovider.RegistryAuth{RegistryToken: "explicit-cross-project"})
	if got := amOptIn.AuthHeaderForDigest(context.Background(), d1, host, false); got != "Bearer explicit-cross-project" {
		t.Fatalf("explicit auth precedence broken: got %q, want Bearer explicit-cross-project", got)
	}
	if got := amOptIn.ResolveAuth(context.Background(), host, "Bearer explicit-req", false); got != "Bearer explicit-req" {
		t.Fatalf("ResolveAuth explicit precedence broken: got %q", got)
	}
	if got := amOptIn.ResolveAuth(context.Background(), host, "", false); got != "Bearer ambient-gce-tok" {
		t.Fatalf("ResolveAuth opt-in ambient fallback = %q, want Bearer ambient-gce-tok", got)
	}

	// Deleting lease-a clears its credential without affecting lease-b.
	am.DeleteLeaseAuth("lease-a")
	if got := am.AuthHeaderForDigest(context.Background(), d1, host, false); got != "" {
		t.Fatalf("deleted lease-a still returned %q", got)
	}
	if got := am.AuthHeaderForDigest(context.Background(), d2, host, false); got != "Bearer tok-b" {
		t.Fatalf("lease-b affected by lease-a delete: got %q", got)
	}
}

func TestFetchWindowEndOverflowClamped(t *testing.T) {
	var gotRange string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange = r.Header.Get("Range")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("ok"))
	}))
	defer up.Close()
	upHost := strings.TrimPrefix(up.URL, "http://")

	const winSize = uint64(4097)
	bs := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		WindowSizeBytes:  winSize,
		UpstreamScheme:   "http",
	})
	// With non-power-of-two winSize=4097, start=(MaxUint64/winSize)*winSize=MaxUint64-230,
	// so winSize-1 (4096) > MaxUint64-start (230) and the overflow clamp branch is exercised.
	winIdx := uint64(math.MaxUint64) / winSize
	start := winIdx * winSize
	if _, err := bs.fetchWindow(context.Background(), strings.Repeat("7", 64), upHost, "p/r", strings.Repeat("a", 64), 0, winIdx); err != nil {
		t.Fatalf("fetchWindow near MaxUint64 failed: %v", err)
	}
	wantRange := fmt.Sprintf("bytes=%d-%d", start, uint64(math.MaxUint64))
	if gotRange != wantRange {
		t.Fatalf("Range header = %q, want %q", gotRange, wantRange)
	}
}

func TestShardedLRUStrictCapAndExactCapacity(t *testing.T) {
	const budget = int64(256 * 1024)
	lru := newShardedLRU(budget)
	for i := 0; i < 500; i++ {
		// Deliberately pass a slice with 2x spare capacity (like io.ReadAll produces).
		raw := make([]byte, 1024, 2048)
		raw[0] = byte(i)
		key := fmt.Sprintf("k-%04d", i)
		lru.Put(key, raw)
		if got, ok := lru.Get(key); ok && cap(got) != len(got) {
			t.Fatalf("cached slice retained excess capacity: len=%d cap=%d", len(got), cap(got))
		}
	}
	if got := lru.Bytes(); got > budget {
		t.Fatalf("shardedLRU.Bytes() = %d, exceeded budget %d", got, budget)
	}

	exact, err := readBoundedExact(bytes.NewReader(bytes.Repeat([]byte("Z"), 512*1024)), 512*1024)
	if err != nil {
		t.Fatalf("readBoundedExact: %v", err)
	}
	if len(exact) != 512*1024 || cap(exact) != len(exact) {
		t.Fatalf("readBoundedExact len=%d cap=%d, want exact %d", len(exact), cap(exact), 512*1024)
	}
	if _, err := readBoundedExact(bytes.NewReader(bytes.Repeat([]byte("Z"), 512*1024+1)), 512*1024); err == nil {
		t.Fatal("readBoundedExact accepted oversized stream")
	}
	if _, err := readBoundedExact(bytes.NewReader([]byte("x")), math.MaxInt64); err == nil {
		t.Fatal("readBoundedExact accepted math.MaxInt64")
	}
}

func TestScaleCacheBudgetsLargeInputsNoOverflow(t *testing.T) {
	const (
		fourGiB  = int64(4) << 30
		eightGiB = int64(8) << 30
	)
	wantCap := mulDivInt64(eightGiB, 40, 100)
	cBytes, wBytes, memLim := computeMemoryBudget(eightGiB, fourGiB, fourGiB, 0)
	if cBytes <= 0 || wBytes <= 0 {
		t.Fatalf("computeMemoryBudget(8GiB, 4GiB, 4GiB) returned non-positive outputs: chunk=%d win=%d", cBytes, wBytes)
	}
	if cBytes+wBytes != wantCap {
		t.Fatalf("computeMemoryBudget(8GiB, 4GiB, 4GiB) sum=%d, want %d (chunk=%d win=%d)", cBytes+wBytes, wantCap, cBytes, wBytes)
	}
	if memLim != mulDivInt64(eightGiB, 65, 100) {
		t.Fatalf("goMemLimit = %d, want %d", memLim, mulDivInt64(eightGiB, 65, 100))
	}

	// Verify newBlobStoreWithOptions shares overflow-safe scaling and clamps negative inputs.
	bs := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  fourGiB,
		WindowCacheBytes: fourGiB,
		MaxCacheBytes:    wantCap,
	})
	if bs.chunkCache == nil || bs.windowCache == nil {
		t.Fatal("expected initialized caches")
	}
	sc, sw := scaleCacheBudgets(-100, fourGiB, wantCap)
	if sc != 0 || sw != wantCap {
		t.Fatalf("scaleCacheBudgets(-100, 4GiB, %d) = (%d, %d), want (0, %d)", wantCap, sc, sw, wantCap)
	}
}
