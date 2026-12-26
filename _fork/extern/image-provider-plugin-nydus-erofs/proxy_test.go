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
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIsGoogleRegistryStrictHostParsing(t *testing.T) {
	valid := []string{"gcr.io", "us.gcr.io", "us-central1-docker.pkg.dev", "us-central1-docker.pkg.dev:443"}
	for _, h := range valid {
		if !isGoogleRegistry(h) {
			t.Errorf("isGoogleRegistry(%q) = false, want true", h)
		}
	}
	invalid := []string{
		"attacker.example?x=.pkg.dev",
		"attacker.example#.pkg.dev",
		"attacker.example/.pkg.dev",
		"user@us-central1-docker.pkg.dev",
		"https://us-central1-docker.pkg.dev",
		".pkg.dev",
		".gcr.io",
		"notgcr.io",
	}
	for _, h := range invalid {
		if isGoogleRegistry(h) {
			t.Errorf("isGoogleRegistry(%q) = true, want false", h)
		}
	}
}

func TestRangeCacheProxySecurityAndIntegrity(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	payloadA := bytes.Repeat([]byte("A"), 2048)
	payloadB := bytes.Repeat([]byte("B"), 2048)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v2/private/repo/blobs/"):
			if r.Header.Get("Authorization") != "Bearer good-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payloadA)
		case strings.HasPrefix(r.URL.Path, "/v2/other/repo/blobs/"):
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payloadB)
		case strings.HasPrefix(r.URL.Path, "/v2/bad200/repo/blobs/"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payloadA)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	upHost := strings.TrimPrefix(upstream.URL, "http://")

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	proxy := newRangeCacheProxy(store, rangeProxyOptions{
		CacheBytes:        64 << 20,
		AllowedHosts:      []string{upHost},
		AllowHTTPUpstream: true,
	})

	// 1. Reject SSRF / non-allowlisted / malformed host headers and short digests.
	badCases := []struct {
		name     string
		path     string
		rng      string
		upHeader string
		dfHeader string
		wantCode int
	}{
		{"host with query injection", "/v2/other/repo/blobs/" + digest, "bytes=0-10", "attacker.example?x=.pkg.dev", "", http.StatusBadRequest},
		{"host with userinfo", "/v2/other/repo/blobs/" + digest, "bytes=0-10", "user@" + upHost, "", http.StatusBadRequest},
		{"host not in allowlist", "/v2/other/repo/blobs/" + digest, "bytes=0-10", "evil.example.com", "", http.StatusForbidden},
		{"non-/v2/ path", "/other/repo/blobs/" + digest, "bytes=0-10", upHost, "", http.StatusBadRequest},
		{"short digest must not panic", "/v2/other/repo/blobs/sha256:0123456789", "bytes=0-10", upHost, "", http.StatusBadRequest},
		{"multi-range rejected", "/v2/other/repo/blobs/" + digest, "bytes=0-10,20-30", upHost, "", http.StatusBadRequest},
		{"200 OK on non-zero range rejected", "/v2/bad200/repo/blobs/" + digest, "bytes=100-200", upHost, "", http.StatusBadGateway},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("Range", tc.rng)
			if tc.upHeader != "" {
				req.Header.Set("X-Upstream-Host", tc.upHeader)
			}
			if tc.dfHeader != "" {
				req.Header.Set("X-Dragonfly-Registry", tc.dfHeader)
			}
			rec := httptest.NewRecorder()
			proxy.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body=%q)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}

	// 2. Production proxy (AllowHTTPUpstream=false) rejects plaintext http:// X-Dragonfly-Registry.
	prodProxy := newRangeCacheProxy(store, rangeProxyOptions{
		CacheBytes:   64 << 20,
		AllowedHosts: []string{upHost},
	})
	reqHTTP := httptest.NewRequest(http.MethodGet, "/v2/other/repo/blobs/"+digest, nil)
	reqHTTP.Header.Set("Range", "bytes=0-10")
	reqHTTP.Header.Set("X-Dragonfly-Registry", "http://"+upHost)
	recHTTP := httptest.NewRecorder()
	prodProxy.ServeHTTP(recHTTP, reqHTTP)
	if recHTTP.Code != http.StatusBadRequest {
		t.Fatalf("plaintext http upstream status = %d, want 400", recHTTP.Code)
	}

	// 3. Authorized caller populates private repo cache; unauthenticated/wrong-token callers are rejected on hit.
	reqAuth := httptest.NewRequest(http.MethodGet, "/v2/private/repo/blobs/"+digest, nil)
	reqAuth.Header.Set("Range", "bytes=0-2047")
	reqAuth.Header.Set("X-Upstream-Host", upHost)
	reqAuth.Header.Set("Authorization", "Bearer good-token")
	recAuth := httptest.NewRecorder()
	proxy.ServeHTTP(recAuth, reqAuth)
	if recAuth.Code != http.StatusPartialContent || !bytes.Equal(recAuth.Body.Bytes(), payloadA) {
		t.Fatalf("authorized private fetch: status=%d len=%d", recAuth.Code, recAuth.Body.Len())
	}

	// Unauthenticated caller must NOT read cached private blob.
	reqAnon := httptest.NewRequest(http.MethodGet, "/v2/private/repo/blobs/"+digest, nil)
	reqAnon.Header.Set("Range", "bytes=0-2047")
	reqAnon.Header.Set("X-Upstream-Host", upHost)
	recAnon := httptest.NewRecorder()
	proxy.ServeHTTP(recAnon, reqAnon)
	if recAnon.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated read of cached private blob: status=%d, want 401", recAnon.Code)
	}

	// Same authorized caller hits cache.
	recHit := httptest.NewRecorder()
	proxy.ServeHTTP(recHit, reqAuth)
	if recHit.Code != http.StatusPartialContent || recHit.Header().Get("X-Cache") != "HIT" {
		t.Fatalf("authorized cache hit: status=%d x-cache=%q", recHit.Code, recHit.Header().Get("X-Cache"))
	}

	// 4. Different repo with same digest must NOT share cache entry.
	reqOther := httptest.NewRequest(http.MethodGet, "/v2/other/repo/blobs/"+digest, nil)
	reqOther.Header.Set("Range", "bytes=0-2047")
	reqOther.Header.Set("X-Upstream-Host", upHost)
	recOther := httptest.NewRecorder()
	proxy.ServeHTTP(recOther, reqOther)
	if recOther.Code != http.StatusPartialContent || !bytes.Equal(recOther.Body.Bytes(), payloadB) {
		t.Fatalf("other repo cross-polluted: status=%d got=%q", recOther.Code, recOther.Body.Bytes()[:4])
	}

	// 5. ProxyAuthToken rejects callers without matching X-Proxy-Auth.
	tokenProxy := newRangeCacheProxy(store, rangeProxyOptions{
		CacheBytes:        64 << 20,
		AllowedHosts:      []string{upHost},
		ProxyAuthToken:    "cluster-secret",
		AllowHTTPUpstream: true,
	})
	recNoTok := httptest.NewRecorder()
	tokenProxy.ServeHTTP(recNoTok, reqOther)
	if recNoTok.Code != http.StatusUnauthorized {
		t.Fatalf("missing X-Proxy-Auth status = %d, want 401", recNoTok.Code)
	}
	reqWithTok := reqOther.Clone(reqOther.Context())
	reqWithTok.Header.Set("X-Proxy-Auth", "cluster-secret")
	recWithTok := httptest.NewRecorder()
	tokenProxy.ServeHTTP(recWithTok, reqWithTok)
	if recWithTok.Code != http.StatusPartialContent {
		t.Fatalf("valid X-Proxy-Auth status = %d, want 206", recWithTok.Code)
	}

	// 6. Blocking #1: Even when proxyAuthToken is set and callerAuth is empty,
	// cache hits MUST still verify caller access against upstream. Tenant A
	// caches a private blob with explicit Authorization; Tenant B sending
	// X-Proxy-Auth without Authorization must receive 401.
	reqTenantA := httptest.NewRequest(http.MethodGet, "/v2/private/repo/blobs/"+digest, nil)
	reqTenantA.Header.Set("Range", "bytes=0-2047")
	reqTenantA.Header.Set("X-Upstream-Host", upHost)
	reqTenantA.Header.Set("X-Proxy-Auth", "cluster-secret")
	reqTenantA.Header.Set("Authorization", "Bearer good-token")
	recTenantA := httptest.NewRecorder()
	tokenProxy.ServeHTTP(recTenantA, reqTenantA)
	if recTenantA.Code != http.StatusPartialContent || !bytes.Equal(recTenantA.Body.Bytes(), payloadA) {
		t.Fatalf("tenant A private fetch via tokenProxy: status=%d len=%d", recTenantA.Code, recTenantA.Body.Len())
	}

	reqTenantB := httptest.NewRequest(http.MethodGet, "/v2/private/repo/blobs/"+digest, nil)
	reqTenantB.Header.Set("Range", "bytes=0-2047")
	reqTenantB.Header.Set("X-Upstream-Host", upHost)
	reqTenantB.Header.Set("X-Proxy-Auth", "cluster-secret")
	recTenantB := httptest.NewRecorder()
	tokenProxy.ServeHTTP(recTenantB, reqTenantB)
	if recTenantB.Code != http.StatusUnauthorized {
		t.Fatalf("tenant B with X-Proxy-Auth and empty Authorization read cached private blob: status=%d, want 401", recTenantB.Code)
	}
}

func TestParseByteRangeMaxUint64NoWraparound(t *testing.T) {
	rng := fmt.Sprintf("bytes=0-%d", uint64(math.MaxUint64))
	if _, _, _, err := parseByteRange(rng, 16<<20); err == nil {
		t.Fatalf("parseByteRange(%q) succeeded, want max length error", rng)
	}
	if _, _, _, err := parseByteRange("bytes=0-15", 16); err != nil {
		t.Fatalf("parseByteRange exact maxLen failed: %v", err)
	}
	if _, _, _, err := parseByteRange("bytes=0-16", 16); err == nil {
		t.Fatal("parseByteRange maxLen+1 succeeded, want error")
	}
}

func TestProxyAuthCacheActiveCap(t *testing.T) {
	store := newBlobStore(1<<20, 1<<20)
	proxy := newRangeCacheProxy(store, rangeProxyOptions{CacheBytes: 64 << 20})
	for i := 0; i < proxyAuthCacheMaxEntries+500; i++ {
		proxy.recordAuthOK(fmt.Sprintf("host|repo|digest|user-%d", i))
	}
	proxy.authMu.RLock()
	gotMap := len(proxy.authCache)
	gotList := proxy.authOrder.Len()
	proxy.authMu.RUnlock()
	if gotMap != proxyAuthCacheMaxEntries || gotList != proxyAuthCacheMaxEntries {
		t.Fatalf("authCache size = (%d, %d), want (%d, %d)", gotMap, gotList, proxyAuthCacheMaxEntries, proxyAuthCacheMaxEntries)
	}
}

func TestValidateRangeProxyTLS(t *testing.T) {
	if err := validateRangeProxyTLS("", ""); err != nil {
		t.Errorf("both empty should be valid: %v", err)
	}
	if err := validateRangeProxyTLS("/cert.pem", "/key.pem"); err != nil {
		t.Errorf("both set should be valid: %v", err)
	}
	if err := validateRangeProxyTLS("/cert.pem", ""); err == nil {
		t.Error("cert without key should fail")
	}
	if err := validateRangeProxyTLS("", "/key.pem"); err == nil {
		t.Error("key without cert should fail")
	}
}
