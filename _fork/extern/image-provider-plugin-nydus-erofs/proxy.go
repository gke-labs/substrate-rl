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
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
)

// rangeCacheProxy is a stateless, empty-at-startup in-memory HTTP Range caching
// proxy with singleflight coalescing for content-addressed OCI data blobs.
// Multiple replicas behind a headless Kubernetes Service can be addressed via
// --blob-mirror-headless using rendezvous hashing by blob digest so every node
// in a large cluster shares one cold pull per shared base-OS blob window.
type rangeCacheProxy struct {
	store     *BlobStore
	cache     *shardedLRU
	sf        singleflight.Group
	maxObjLen int64

	hits        atomic.Int64
	misses      atomic.Int64
	coalesced   atomic.Int64
	upstreamErr atomic.Int64
	servedBytes atomic.Int64
}

func newRangeCacheProxy(store *BlobStore, cacheBytes int64) *rangeCacheProxy {
	if cacheBytes < 64<<20 {
		cacheBytes = 64 << 20
	}
	return &rangeCacheProxy{
		store:     store,
		cache:     newShardedLRU(cacheBytes),
		maxObjLen: 16 << 20, // cap per-range entry at 16 MiB
	}
}

func extractBlobDigestFromPath(path string) (string, bool) {
	idx := strings.Index(path, "/blobs/sha256:")
	if idx < 0 {
		return "", false
	}
	digest := path[idx+len("/blobs/"):]
	if strings.ContainsRune(digest, '/') || len(digest) < 16 {
		return "", false
	}
	return digest, true
}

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
	digest, ok := extractBlobDigestFromPath(r.URL.Path)
	if !ok {
		http.Error(w, "only /v2/<repo>/blobs/sha256:<hex> is supported", http.StatusBadRequest)
		return
	}
	rng := strings.TrimSpace(r.Header.Get("Range"))
	if rng == "" {
		http.Error(w, "Range header is required", http.StatusBadRequest)
		return
	}

	upstreamHost := strings.TrimSpace(r.Header.Get("X-Upstream-Host"))
	upstreamScheme := p.store.upstreamScheme
	if upstreamHost == "" {
		if reg := strings.TrimSpace(r.Header.Get("X-Dragonfly-Registry")); reg != "" {
			if strings.HasPrefix(reg, "https://") {
				upstreamScheme = "https"
				upstreamHost = strings.TrimPrefix(reg, "https://")
			} else if strings.HasPrefix(reg, "http://") {
				upstreamScheme = "http"
				upstreamHost = strings.TrimPrefix(reg, "http://")
			} else {
				upstreamHost = reg
			}
			upstreamHost = strings.TrimRight(upstreamHost, "/")
		}
	}
	if upstreamHost == "" {
		http.Error(w, "missing X-Upstream-Host or X-Dragonfly-Registry header", http.StatusBadRequest)
		return
	}

	cacheKey := digest + "|" + rng
	if data, hit := p.cache.Get(cacheKey); hit {
		p.hits.Add(1)
		p.servedBytes.Add(int64(len(data)))
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Cache", "HIT")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data)
		return
	}

	// Singleflight coalesce all concurrent misses for the same (blob, Range).
	// Use a detached context bounded by 45s so one caller cancelling does not
	// abort a shared upstream fetch for other waiting nodes.
	v, err, shared := p.sf.Do(cacheKey, func() (any, error) {
		if data, hit := p.cache.Get(cacheKey); hit {
			return data, nil
		}
		p.misses.Add(1)
		fctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()

		upURL := fmt.Sprintf("%s://%s%s", upstreamScheme, upstreamHost, r.URL.Path)
		extra := map[string]string{"Range": rng}
		if auth := r.Header.Get("Authorization"); auth != "" {
			extra["Authorization"] = auth
		}
		resp, err := p.store.doAuthRequest(fctx, upstreamHost, upURL, extra)
		if err != nil {
			p.upstreamErr.Add(1)
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
			p.upstreamErr.Add(1)
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return nil, fmt.Errorf("upstream status %d: %s", resp.StatusCode, string(body))
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, p.maxObjLen+1))
		if err != nil {
			p.upstreamErr.Add(1)
			return nil, err
		}
		if int64(len(data)) > p.maxObjLen {
			p.upstreamErr.Add(1)
			return nil, fmt.Errorf("upstream range response exceeded %d bytes", p.maxObjLen)
		}
		p.store.httpBytes.Add(int64(len(data)))
		p.cache.Put(cacheKey, data)
		return data, nil
	})
	if err != nil {
		slog.Warn("range-proxy upstream fetch failed", slog.String("digest", digest[:19]), slog.String("range", rng), slog.Any("err", err))
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if shared {
		p.coalesced.Add(1)
	}
	data := v.([]byte)
	p.servedBytes.Add(int64(len(data)))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Cache", "MISS")
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(data)
}
