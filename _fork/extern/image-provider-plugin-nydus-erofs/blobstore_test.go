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
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBlobStoreMirrorHitAndHostFilter(t *testing.T) {
	payload := bytes.Repeat([]byte("A"), 4096)
	var mirrorReqs, upstreamReqs atomic.Int64
	var gotUpstreamHdr string

	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorReqs.Add(1)
		gotUpstreamHdr = r.Header.Get("X-Upstream-Host")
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
	bs := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		WindowSizeBytes:  4096,
		BlobMirrorURLs:   []string{mirror.URL},
		BlobMirrorHosts:  []string{upHost},
		UpstreamScheme:   "http",
	})

	data, err := bs.fetchWindow(context.Background(), upHost, "proj/repo", strings.Repeat("a", 64), uint64(len(payload)), 0)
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
		UpstreamScheme:   "http",
	})

	data, err := bs.fetchWindow(context.Background(), upHost, "proj/repo", strings.Repeat("b", 64), uint64(len(payload)), 0)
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
	proxy := newRangeCacheProxy(proxyStore, 64<<20)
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
				UpstreamScheme:   "http",
			})
			got, err := cli.fetchWindow(context.Background(), upHost, "proj/repo", strings.Repeat("c", 64), uint64(len(payload)), 0)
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
		UpstreamScheme:   "http",
	})
	if _, err := cli2.fetchWindow(context.Background(), upHost, "proj/repo", strings.Repeat("c", 64), uint64(len(payload)), 0); err != nil {
		t.Fatalf("cached fetch failed: %v", err)
	}
	if upstreamReqs.Load() != 1 || proxy.hits.Load() != 1 {
		t.Fatalf("expected upstream=1 hits=1, got upstream=%d hits=%d", upstreamReqs.Load(), proxy.hits.Load())
	}
}

func TestFetchWindowSingleflightSurvivesFirstCallerCancel(t *testing.T) {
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

	ctx1, cancel1 := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errs[0] = bs.fetchWindow(ctx1, upHost, "proj/repo", blobID, uint64(len(payload)), 0)
	}()
	<-started
	go func() {
		defer wg.Done()
		_, errs[1] = bs.fetchWindow(context.Background(), upHost, "proj/repo", blobID, uint64(len(payload)), 0)
	}()
	time.Sleep(30 * time.Millisecond)
	// Cancel the first caller while the shared upstream fetch is still in flight.
	cancel1()
	time.Sleep(30 * time.Millisecond)
	close(release)
	wg.Wait()

	if errs[1] != nil {
		t.Fatalf("second waiter poisoned by first caller cancel: %v", errs[1])
	}
}
