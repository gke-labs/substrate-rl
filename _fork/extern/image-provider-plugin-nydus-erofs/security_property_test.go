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
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	"go.uber.org/goleak"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"pgregory.net/rapid"
)

func newNonNydusManifest(t *testing.T) ([]byte, string) {
	t.Helper()
	mf := map[string]any{
		"config": map[string]any{"digest": "sha256:" + strings.Repeat("1", 64)},
		"layers": []map[string]any{{
			"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip",
			"digest":    "sha256:" + strings.Repeat("2", 64),
			"size":      123,
		}},
	}
	raw, err := json.Marshal(mf)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestServerTenantIsolationProperty(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	defer goleak.VerifyNone(t, ignore)

	img := newTestOCIImage(t)
	nonNydusRaw, nonNydusHex := newNonNydusManifest(t)

	type testCred struct {
		auth *imageprovider.RegistryAuth
		hdr  string
	}
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	credsByTenant := map[string][]testCred{
		"a": {
			{&imageprovider.RegistryAuth{RegistryToken: "tok-a1"}, "Bearer tok-a1"},
			{&imageprovider.RegistryAuth{RegistryToken: "tok-a2"}, "Bearer tok-a2"},
			{&imageprovider.RegistryAuth{IdentityToken: "id-a"}, "Bearer id-a"},
			{&imageprovider.RegistryAuth{Auth: b64("ua:pa")}, "Basic " + b64("ua:pa")},
			{&imageprovider.RegistryAuth{Username: "user-a", Password: "pw-a"}, "Basic " + b64("user-a:pw-a")},
		},
		"b": {
			{&imageprovider.RegistryAuth{RegistryToken: "tok-b1"}, "Bearer tok-b1"},
			{&imageprovider.RegistryAuth{RegistryToken: "tok-b2"}, "Bearer tok-b2"},
			{&imageprovider.RegistryAuth{IdentityToken: "id-b"}, "Bearer id-b"},
			{&imageprovider.RegistryAuth{Auth: b64("ub:pb")}, "Basic " + b64("ub:pb")},
			{&imageprovider.RegistryAuth{Username: "user-b", Password: "pw-b"}, "Basic " + b64("user-b:pw-b")},
		},
	}
	tenantOf := make(map[string]string)
	for tenant, creds := range credsByTenant {
		for _, c := range creds {
			tenantOf[c.hdr] = tenant
		}
	}

	// ACL maps (regIdx, repo, tenant) -> status code (200, 401, or 403).
	type aclKey struct {
		reg    int
		repo   string
		tenant string
	}
	acl := map[aclKey]int{
		{0, "tenant-a/app", "a"}: http.StatusOK,
		{0, "tenant-a/app", "b"}: http.StatusForbidden,
		{0, "tenant-b/app", "b"}: http.StatusOK,
		{0, "tenant-b/app", "a"}: http.StatusForbidden,
		{1, "tenant-a/app", "b"}: http.StatusOK,
		{1, "tenant-a/app", "a"}: http.StatusForbidden,
		{1, "tenant-b/app", "a"}: http.StatusOK,
		{1, "tenant-b/app", "b"}: http.StatusForbidden,
	}

	var (
		authMu       sync.Mutex
		expectedAuth string
		authMismatch string
	)
	makeReg := func(regIdx int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth := r.Header.Get("Authorization")
			authMu.Lock()
			if gotAuth != expectedAuth && authMismatch == "" {
				authMismatch = fmt.Sprintf("reg %d %s %s saw auth %q, want %q",
					regIdx, r.Method, r.URL.Path, gotAuth, expectedAuth)
			}
			authMu.Unlock()

			rest := strings.TrimPrefix(r.URL.Path, "/v2/")
			var repo, tail string
			if idx := strings.Index(rest, "/manifests/"); idx > 0 {
				repo, tail = rest[:idx], rest[idx:]
			} else if idx := strings.Index(rest, "/blobs/"); idx > 0 {
				repo, tail = rest[:idx], rest[idx:]
			} else {
				w.WriteHeader(http.StatusNotFound)
				return
			}

			code, ok := acl[aclKey{regIdx, repo, tenantOf[gotAuth]}]
			if !ok {
				code = http.StatusUnauthorized
			}
			if code != http.StatusOK {
				w.WriteHeader(code)
				return
			}

			switch tail {
			case "/manifests/sha256:" + img.manifestHex, "/manifests/v1":
				w.Header().Set("Docker-Content-Digest", "sha256:"+img.manifestHex)
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write(img.manifestRaw)
				}
			case "/manifests/sha256:" + nonNydusHex:
				w.Header().Set("Docker-Content-Digest", "sha256:"+nonNydusHex)
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write(nonNydusRaw)
				}
			case "/blobs/sha256:" + img.configHex:
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(img.configRaw)
			case "/blobs/sha256:" + img.bootTarHex:
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(img.bootTarGz)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
	}

	reg0 := makeReg(0)
	reg1 := makeReg(1)
	defer reg0.Close()
	defer reg1.Close()
	hosts := []string{
		strings.TrimPrefix(reg0.URL, "http://"),
		strings.TrimPrefix(reg1.URL, "http://"),
	}
	repos := []string{"tenant-a/app", "tenant-b/app"}
	tenants := []string{"", "a", "b"}

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	defer store.httpClient.CloseIdleConnections()

	var (
		hitAllow          int
		hitCacheAllow     int
		hitCacheDeny      int
		hitNotNydusDeny   int
		hitDiskCacheCheck int
		hitCrossScope     int
		hitRelease        int
		hitRefresh        int
		hitReconcile      int
	)

	rapid.Check(t, func(rt *rapid.T) {
		cacheDir := t.TempDir()
		mountDir := t.TempDir()
		srv := newNydusEROFSServer(store, newEROFSRoot(store), mountDir, cacheDir)
		type scope struct {
			reg       int
			repo      string
			digestHex string
		}
		type held struct {
			sc     scope
			ref    string
			tenant string
			hdr    string
			seq    int64
		}
		leases := make(map[string]held)
		var leaseOrder []string
		pathByScope := make(map[scope]string)
		scopeByPath := make(map[string]scope)
		notNydusScopes := make(map[scope]bool)
		var nextSeq int64
		defer func() {
			_, _ = srv.ReconcileImages(context.Background(), &imageprovider.ReconcileImagesRequest{})
		}()

		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 6).Draw(rt, "op")
			switch op {
			case 0, 1, 2, 3: // PrepareImage with a fresh lease ID
				regIdx := rapid.IntRange(0, 1).Draw(rt, "reg")
				repo := rapid.SampledFrom(repos).Draw(rt, "repo")
				tenant := rapid.SampledFrom(tenants).Draw(rt, "tenant")
				isNonNydus := rapid.IntRange(0, 3).Draw(rt, "nonNydus") == 3
				useTag := !isNonNydus && rapid.Bool().Draw(rt, "useTag")
				useFreshSrv := !isNonNydus && !useTag && rapid.Bool().Draw(rt, "freshSrv")

				host := hosts[regIdx]
				dHex := img.manifestHex
				if isNonNydus {
					dHex = nonNydusHex
				}
				sc := scope{reg: regIdx, repo: repo, digestHex: dHex}
				ref := host + "/" + repo + "@sha256:" + dHex
				if useTag {
					ref = host + "/" + repo + ":v1"
				}

				var auth *imageprovider.RegistryAuth
				wantHdr := ""
				if tenant != "" {
					creds := credsByTenant[tenant]
					c := creds[rapid.IntRange(0, len(creds)-1).Draw(rt, "credIdx")]
					auth = c.auth
					wantHdr = c.hdr
				}
				authMu.Lock()
				expectedAuth = wantHdr
				authMismatch = ""
				authMu.Unlock()

				wasCached := false
				for _, h := range leases {
					if h.sc == sc {
						wasCached = true
						break
					}
				}
				wasNotNydus := notNydusScopes[sc]

				target := srv
				if useFreshSrv && wasCached {
					hitDiskCacheCheck++
					target = newNydusEROFSServer(store, newEROFSRoot(store), mountDir, cacheDir)
				}

				lid := fmt.Sprintf("l-%d", step)
				resp, err := target.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
					ImageRef: ref,
					LeaseId:  lid,
					Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
					Auth:     auth,
				})
				if target != srv {
					// Close the fresh server's images before any assertion without removing srv's disk files.
					target.mu.Lock()
					for _, p := range target.byKey {
						if p != nil && p.rafs != nil {
							_ = p.rafs.Close()
						}
					}
					target.mu.Unlock()
					store.auth.DeleteLeaseAuth(lid)
				}

				authMu.Lock()
				mm := authMismatch
				authMu.Unlock()
				if mm != "" {
					rt.Fatalf("PrepareImage leaked credential: %s", mm)
				}

				wantHTTP, ok := acl[aclKey{regIdx, repo, tenant}]
				if !ok {
					wantHTTP = http.StatusUnauthorized
				}
				switch wantHTTP {
				case http.StatusUnauthorized:
					if status.Code(err) != codes.Unauthenticated {
						rt.Fatalf("unauth PrepareImage(%s) = %v, want Unauthenticated", ref, err)
					}
					if wasCached {
						hitCacheDeny++
					}
					if wasNotNydus {
						hitNotNydusDeny++
					}
				case http.StatusForbidden:
					if status.Code(err) != codes.PermissionDenied {
						rt.Fatalf("forbidden PrepareImage(%s) = %v, want PermissionDenied", ref, err)
					}
					if wasCached {
						hitCacheDeny++
					}
					if wasNotNydus {
						hitNotNydusDeny++
					}
				case http.StatusOK:
					if isNonNydus {
						if status.Code(err) != codes.FailedPrecondition {
							rt.Fatalf("non-nydus PrepareImage(%s) = %v, want FailedPrecondition", ref, err)
						}
						notNydusScopes[sc] = true
					} else {
						if err != nil {
							rt.Fatalf("authorized PrepareImage(%s) failed: %v", ref, err)
						}
						hitAllow++
						if wasCached {
							hitCacheAllow++
						}
						gotPath := resp.GetErofsLayers().GetLayers()[0].GetPath()
						if !strings.HasPrefix(gotPath, mountDir+"/") || !strings.HasSuffix(gotPath, ".erofs") {
							rt.Fatalf("unexpected layer path %q for mountDir %q", gotPath, mountDir)
						}
						if prev, ok := pathByScope[sc]; ok && prev != gotPath {
							rt.Fatalf("scope %+v changed path from %q to %q", sc, prev, gotPath)
						}
						if prevSc, ok := scopeByPath[gotPath]; ok && prevSc != sc {
							rt.Fatalf("distinct scopes %+v and %+v shared path %q", prevSc, sc, gotPath)
						}
						pathByScope[sc] = gotPath
						scopeByPath[gotPath] = sc
						if target == srv {
							nextSeq++
							leases[lid] = held{sc: sc, ref: ref, tenant: tenant, hdr: wantHdr, seq: nextSeq}
							leaseOrder = append(leaseOrder, lid)
						}
					}
				}
			case 4: // ReleaseImage
				if len(leaseOrder) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(leaseOrder)-1).Draw(rt, "relIdx")
				lid := leaseOrder[idx]
				leaseOrder = append(leaseOrder[:idx], leaseOrder[idx+1:]...)
				delete(leases, lid)
				if _, err := srv.ReleaseImage(context.Background(), &imageprovider.ReleaseImageRequest{LeaseId: lid}); err != nil {
					rt.Fatalf("ReleaseImage(%s): %v", lid, err)
				}
				hitRelease++
			case 5: // RefreshAuth rotating across valid credentials for the same tenant
				if len(leaseOrder) == 0 {
					continue
				}
				lid := leaseOrder[rapid.IntRange(0, len(leaseOrder)-1).Draw(rt, "refIdx")]
				h := leases[lid]
				creds := credsByTenant[h.tenant]
				c := creds[rapid.IntRange(0, len(creds)-1).Draw(rt, "refCredIdx")]
				if _, err := srv.RefreshAuth(context.Background(), &imageprovider.RefreshAuthRequest{
					LeaseId: lid,
					Auth:    c.auth,
				}); err != nil {
					rt.Fatalf("RefreshAuth(%s): %v", lid, err)
				}
				nextSeq++
				h.hdr = c.hdr
				h.seq = nextSeq
				leases[lid] = h
				hitRefresh++
			case 6: // ReconcileImages with a unique subset of active leases
				var active []*imageprovider.ActiveLease
				nextLeases := make(map[string]held)
				var nextOrder []string
				for _, lid := range leaseOrder {
					if rapid.Bool().Draw(rt, "keep") {
						h := leases[lid]
						active = append(active, &imageprovider.ActiveLease{
							LeaseId:     lid,
							ImageRef:    h.ref,
							ImageDigest: "sha256:" + h.sc.digestHex,
							Form:        imageprovider.LayerForm_LAYER_FORM_EROFS,
						})
						nextLeases[lid] = h
						nextOrder = append(nextOrder, lid)
					}
				}
				if _, err := srv.ReconcileImages(context.Background(), &imageprovider.ReconcileImagesRequest{ActiveLeases: active}); err != nil {
					rt.Fatalf("ReconcileImages: %v", err)
				}
				leases = nextLeases
				leaseOrder = nextOrder
				clear(notNydusScopes)
				hitReconcile++
			}

			// Verify stored lease credentials return the freshest token for that exact
			// (host, repo, digest) scope and never cross scopes or hosts.
			freshest := make(map[scope]held)
			for _, h := range leases {
				if cur, ok := freshest[h.sc]; !ok || h.seq > cur.seq {
					freshest[h.sc] = h
				}
			}
			if len(freshest) >= 2 {
				hitCrossScope++
			}
			for rIdx, host := range hosts {
				for _, repo := range repos {
					sc := scope{reg: rIdx, repo: repo, digestHex: img.manifestHex}
					k := imageScopeKey(host, repo, img.manifestHex)
					got := store.auth.AuthHeaderForDigest(context.Background(), k, host, false)
					want := ""
					if best, ok := freshest[sc]; ok {
						want = best.hdr
					}
					if got != want {
						rt.Fatalf("scope (%d, %s) returned auth %q, want %q", rIdx, repo, got, want)
					}
					otherHost := hosts[1-rIdx]
					if got := store.auth.AuthHeaderForDigest(context.Background(), k, otherHost, false); got != "" {
						rt.Fatalf("scope (%d, %s) leaked auth %q to other host %s", rIdx, repo, got, otherHost)
					}
				}
			}
		}
	})

	t.Logf("reach: allow=%d cacheAllow=%d cacheDeny=%d notNydusDeny=%d diskCheck=%d crossScope=%d release=%d refresh=%d reconcile=%d",
		hitAllow, hitCacheAllow, hitCacheDeny, hitNotNydusDeny, hitDiskCacheCheck, hitCrossScope, hitRelease, hitRefresh, hitReconcile)
}

func TestServerSingleflightNoCrossTenantCoalescing(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	defer goleak.VerifyNone(t, ignore)

	img := newTestOCIImage(t)
	aStarted := make(chan struct{})
	releaseA := make(chan struct{})
	var startOnce sync.Once

	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-a" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v2/" + img.repo + "/manifests/sha256:" + img.manifestHex:
			startOnce.Do(func() { close(aStarted) })
			<-releaseA
			w.Header().Set("Docker-Content-Digest", "sha256:"+img.manifestHex)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(img.manifestRaw)
		case "/v2/" + img.repo + "/blobs/sha256:" + img.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(img.configRaw)
		case "/v2/" + img.repo + "/blobs/sha256:" + img.bootTarHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(img.bootTarGz)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	host := strings.TrimPrefix(reg.URL, "http://")
	ref := host + "/" + img.repo + "@sha256:" + img.manifestHex

	store := newBlobStoreWithOptions(BlobStoreOptions{UpstreamScheme: "http"})
	defer store.httpClient.CloseIdleConnections()
	srv := newNydusEROFSServer(store, newEROFSRoot(store), t.TempDir(), t.TempDir())

	aDone := make(chan error, 1)
	go func() {
		_, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
			ImageRef: ref,
			LeaseId:  "lease-a",
			Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
			Auth:     &imageprovider.RegistryAuth{RegistryToken: "tok-a"},
		})
		aDone <- err
	}()
	<-aStarted

	// While tenant A is blocked in flight, anonymous and wrong-token callers must fail immediately.
	for _, tc := range []struct {
		lid  string
		auth *imageprovider.RegistryAuth
	}{
		{"lease-anon", nil},
		{"lease-b", &imageprovider.RegistryAuth{RegistryToken: "tok-b"}},
	} {
		probeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := srv.PrepareImage(probeCtx, &imageprovider.PrepareImageRequest{
			ImageRef: ref,
			LeaseId:  tc.lid,
			Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
			Auth:     tc.auth,
		})
		cancel()
		if status.Code(err) != codes.Unauthenticated {
			close(releaseA)
			<-aDone
			t.Fatalf("%s got %v, want Unauthenticated", tc.lid, err)
		}
	}

	close(releaseA)
	if err := <-aDone; err != nil {
		t.Fatalf("tenant A PrepareImage failed: %v", err)
	}
	if _, err := srv.ReleaseImage(context.Background(), &imageprovider.ReleaseImageRequest{LeaseId: "lease-a"}); err != nil {
		t.Fatalf("ReleaseImage: %v", err)
	}
}

func TestProxyTenantIsolationAndAmbientAuthProperty(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	defer goleak.VerifyNone(t, ignore)

	const (
		googleHost = "us-central1-docker.pkg.dev"
		otherHost  = "pkg.dev.attacker.example"
		proxyTok   = "cluster-token"
		ambientHdr = "Bearer ambient-gce"
	)
	digA := "sha256:" + strings.Repeat("a", 64)
	digB := "sha256:" + strings.Repeat("b", 64)
	type blobKey struct {
		host   string
		repo   string
		digest string
	}
	payloads := make(map[blobKey][]byte)
	idx := 0
	for _, h := range []string{googleHost, otherHost} {
		for _, r := range []string{"priv-a", "priv-b", "ambient"} {
			for _, d := range []string{digA, digB} {
				p := make([]byte, 256)
				for j := range p {
					p[j] = byte(idx*19) ^ byte(j)
				}
				payloads[blobKey{h, r, d}] = p
				idx++
			}
		}
	}
	allowedAuth := func(host, repo, digest, auth string) int {
		switch repo {
		case "priv-a":
			// Invert access across hosts to catch missing host scoping in authKey.
			if host == googleHost {
				if auth == "Bearer tok-a" {
					return http.StatusOK
				}
				if auth == "Bearer tok-b" {
					return http.StatusForbidden
				}
			} else if host == otherHost {
				if auth == "Bearer tok-b" {
					return http.StatusOK
				}
				if auth == "Bearer tok-a" {
					return http.StatusForbidden
				}
			}
		case "priv-b":
			// Split access across digests to catch missing digest scoping in authKey.
			if digest == digA {
				if auth == "Bearer tok-a" {
					return http.StatusOK
				}
				if auth == "Bearer tok-b" {
					return http.StatusForbidden
				}
			} else if digest == digB {
				if auth == "Bearer tok-b" {
					return http.StatusOK
				}
				if auth == "Bearer tok-a" {
					return http.StatusForbidden
				}
			}
		case "ambient":
			// Allow tok-a as well so cached entries exist when proxyAuthToken is empty.
			if host == googleHost && (auth == ambientHdr || auth == "Bearer tok-a") {
				return http.StatusOK
			}
		}
		return http.StatusUnauthorized
	}

	var (
		hitCacheHit     int
		hitCacheDeny    int
		hitAmbientAllow int
		hitAmbientBlock int
		hitBadToken     int
		hitSSRFBlock    int
		hitHTTPBlock    int
		hitHTTPSDF      int
	)

	for _, requireTok := range []bool{false, true} {
		for _, allowAmbient := range []bool{false, true} {
			name := fmt.Sprintf("reqTok=%v/allowAmb=%v", requireTok, allowAmbient)
			t.Run(name, func(t *testing.T) {
				rapid.Check(t, func(rt *rapid.T) {
					var ambientLeak atomic.Bool

					store := newBlobStoreWithOptions(BlobStoreOptions{
						AllowAmbientGCEAuth: allowAmbient,
					})
					store.auth.gceToken = "ambient-gce"
					store.auth.gceExpiry = time.Now().Add(time.Hour)
					store.httpClient = &http.Client{
						Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
							if r.URL.Host == "metadata.google.internal" {
								return &http.Response{
									StatusCode: http.StatusOK,
									Header:     make(http.Header),
									Body:       io.NopCloser(strings.NewReader(`{"access_token":"ambient-gce","expires_in":3600}`)),
									Request:    r,
								}, nil
							}
							if r.Header.Get("Authorization") == ambientHdr && (r.URL.Host != googleHost || !allowAmbient || !requireTok) {
								ambientLeak.Store(true)
							}
							if r.URL.Scheme != "https" || (r.URL.Host != googleHost && r.URL.Host != otherHost) {
								return nil, fmt.Errorf("unexpected upstream URL %s", r.URL.String())
							}
							repo, dig, ok := extractBlobPathAndDigest(r.URL.Path)
							if !ok {
								return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
							}
							code := allowedAuth(r.URL.Host, repo, dig, r.Header.Get("Authorization"))
							if code != http.StatusOK {
								return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
							}
							if r.Method == http.MethodHead {
								return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
							}
							start, end, _, err := parseByteRange(r.Header.Get("Range"), 16<<20)
							if err != nil {
								return &http.Response{StatusCode: http.StatusBadRequest, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
							}
							full := payloads[blobKey{r.URL.Host, repo, dig}]
							if end >= uint64(len(full)) {
								end = uint64(len(full)) - 1
							}
							return &http.Response{
								StatusCode: http.StatusPartialContent,
								Header:     make(http.Header),
								Body:       io.NopCloser(bytes.NewReader(full[start : end+1])),
								Request:    r,
							}, nil
						}),
					}

					store.auth.httpClient = store.httpClient
					tokCfg := ""
					if requireTok {
						tokCfg = proxyTok
					}
					proxy := newRangeCacheProxy(store, rangeProxyOptions{
						CacheBytes:     64 << 20,
						AllowedHosts:   []string{googleHost, otherHost},
						ProxyAuthToken: tokCfg,
					})

					type cacheEntry struct {
						host   string
						repo   string
						digest string
						start  uint64
					}
					cached := make(map[cacheEntry]bool)
					var cachedList []cacheEntry

					// Run inside synctest so doRequestWithResolver's 401 retry backoff takes zero wall time.
					runRapidBubble(t, rt, func(_ *testing.T) {
						store.auth.gceExpiry = time.Now().Add(time.Hour)
						steps := rapid.IntRange(1, 24).Draw(rt, "steps")
						for range steps {
							var (
								host  string
								repo  string
								dig   string
								start uint64
							)
							if len(cachedList) > 0 && rapid.Bool().Draw(rt, "reuseCached") {
								base := cachedList[rapid.IntRange(0, len(cachedList)-1).Draw(rt, "cachedIdx")]
								repo = base.repo
								start = base.start
								host = rapid.SampledFrom([]string{base.host, googleHost, otherHost}).Draw(rt, "reuseHost")
								dig = rapid.SampledFrom([]string{base.digest, digA, digB}).Draw(rt, "reuseDig")
							} else {
								host = rapid.SampledFrom([]string{
									googleHost, googleHost, googleHost, googleHost,
									otherHost, otherHost, otherHost, otherHost,
									"169.254.169.254", "evil.example",
								}).Draw(rt, "host")
								repo = rapid.SampledFrom([]string{"priv-a", "priv-b", "ambient"}).Draw(rt, "repo")
								dig = rapid.SampledFrom([]string{digA, digB}).Draw(rt, "digest")
								start = rapid.SampledFrom([]uint64{0, 0, 0, 64}).Draw(rt, "start")
							}
							callerAuth := rapid.SampledFrom([]string{"", "Bearer tok-a", "Bearer tok-b"}).Draw(rt, "callerAuth")
							sendTok := rapid.SampledFrom([]string{
								proxyTok, proxyTok, proxyTok, proxyTok,
								proxyTok, proxyTok, proxyTok, proxyTok,
								"wrong", "",
							}).Draw(rt, "sendTok")
							hdrMode := rapid.IntRange(0, 11).Draw(rt, "hdrMode")
							end := start + 63

							req := httptest.NewRequest(http.MethodGet, "/v2/"+repo+"/blobs/"+dig, nil)
							req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
							badScheme := false
							switch hdrMode {
							case 9:
								req.Header.Set("X-Dragonfly-Registry", "https://"+host)
								hitHTTPSDF++
							case 10:
								req.Header.Set("X-Dragonfly-Registry", "http://"+host)
								badScheme = true
							case 11:
								req.Header.Set("X-Dragonfly-Registry", "HTTP://"+host)
								badScheme = true
							default:
								req.Header.Set("X-Upstream-Host", host)
							}
							if callerAuth != "" {
								req.Header.Set("Authorization", callerAuth)
							}
							if sendTok != "" {
								req.Header.Set("X-Proxy-Auth", sendTok)
							}
							ce := cacheEntry{host: host, repo: repo, digest: dig, start: start}
							wasCached := cached[ce]

							rec := httptest.NewRecorder()
							proxy.ServeHTTP(rec, req)

							if requireTok && sendTok != proxyTok {
								hitBadToken++
								if rec.Code != http.StatusUnauthorized {
									rt.Fatalf("bad X-Proxy-Auth got %d, want 401", rec.Code)
								}
								continue
							}
							if badScheme {
								hitHTTPBlock++
								if rec.Code != http.StatusBadRequest {
									rt.Fatalf("non-https X-Dragonfly-Registry got %d, want 400", rec.Code)
								}
								continue
							}
							if host != googleHost && host != otherHost {
								hitSSRFBlock++
								if rec.Code != http.StatusForbidden {
									rt.Fatalf("non-allowlisted host %q got %d, want 403", host, rec.Code)
								}
								continue
							}

							effAuth := callerAuth
							if effAuth == "" && requireTok && allowAmbient && host == googleHost {
								effAuth = ambientHdr
							}
							wantCode := allowedAuth(host, repo, dig, effAuth)
							if wantCode == http.StatusOK {
								if rec.Code != http.StatusPartialContent {
									rt.Fatalf("allowed (%s, %s, %s, %q) got %d, want 206", host, repo, shortDigest(dig), callerAuth, rec.Code)
								}
								wantBody := payloads[blobKey{host, repo, dig}][start : end+1]
								if !bytes.Equal(rec.Body.Bytes(), wantBody) {
									rt.Fatalf("wrong cached payload for (%s, %s, %s, start=%d)", host, repo, shortDigest(dig), start)
								}
								if !cached[ce] {
									cached[ce] = true
									cachedList = append(cachedList, ce)
								}
								if rec.Header().Get("X-Cache") == "HIT" {
									hitCacheHit++
								}
								if effAuth == ambientHdr {
									hitAmbientAllow++
								}
							} else {
								if rec.Code != wantCode {
									rt.Fatalf("denied (%s, %s, %s, caller=%q, reqTok=%v, amb=%v) got %d, want %d",
										host, repo, shortDigest(dig), callerAuth, requireTok, allowAmbient, rec.Code, wantCode)
								}
								if wasCached {
									hitCacheDeny++
								}
								if host == googleHost && repo == "ambient" && callerAuth == "" && !requireTok && allowAmbient {
									hitAmbientBlock++
								}
							}
						}
						synctest.Wait()
					})

					if ambientLeak.Load() {
						rt.Fatal("ambient GCE token was sent when disallowed")
					}
				})
			})
		}
	}

	t.Logf("reach: cacheHit=%d cacheDeny=%d ambAllow=%d ambBlockGoogle=%d badTok=%d ssrf=%d http=%d httpsDF=%d",
		hitCacheHit, hitCacheDeny, hitAmbientAllow, hitAmbientBlock, hitBadToken, hitSSRFBlock, hitHTTPBlock, hitHTTPSDF)
}

func TestProxySingleflightNoCrossTenantCoalescingAndAuthTTL(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	defer goleak.VerifyNone(t, ignore)

	digest := "sha256:" + strings.Repeat("d", 64)
	payload := bytes.Repeat([]byte("S"), 64)
	aStarted := make(chan struct{})
	releaseA := make(chan struct{})
	var startOnce sync.Once

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-a" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		startOnce.Do(func() { close(aStarted) })
		<-releaseA
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload)
	}))
	defer up.Close()
	upHost := strings.TrimPrefix(up.URL, "http://")

	store := newBlobStoreWithOptions(BlobStoreOptions{UpstreamScheme: "http"})
	defer store.httpClient.CloseIdleConnections()
	proxy := newRangeCacheProxy(store, rangeProxyOptions{
		CacheBytes:        64 << 20,
		AllowedHosts:      []string{upHost},
		ProxyAuthToken:    "shared",
		AllowHTTPUpstream: true,
	})

	aDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, "/v2/priv/app/blobs/"+digest, nil)
		req.Header.Set("Range", "bytes=0-63")
		req.Header.Set("X-Upstream-Host", upHost)
		req.Header.Set("X-Proxy-Auth", "shared")
		req.Header.Set("Authorization", "Bearer tok-a")
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		aDone <- rec
	}()
	<-aStarted

	for _, hdr := range []string{"", "Bearer tok-b"} {
		probeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		req := httptest.NewRequestWithContext(probeCtx, http.MethodGet, "/v2/priv/app/blobs/"+digest, nil)
		req.Header.Set("Range", "bytes=0-63")
		req.Header.Set("X-Upstream-Host", upHost)
		req.Header.Set("X-Proxy-Auth", "shared")
		if hdr != "" {
			req.Header.Set("Authorization", hdr)
		}
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		cancel()
		if rec.Code != http.StatusUnauthorized {
			close(releaseA)
			<-aDone
			t.Fatalf("caller %q got %d while tenant A in flight, want 401", hdr, rec.Code)
		}
	}

	close(releaseA)
	aRec := <-aDone
	if aRec.Code != http.StatusPartialContent || !bytes.Equal(aRec.Body.Bytes(), payload) {
		t.Fatalf("tenant A got %d len=%d", aRec.Code, aRec.Body.Len())
	}

	// Verify authCache TTL expires deterministically using synctest.
	synctest.Test(t, func(st *testing.T) {
		var revoked atomic.Bool
		var headCalls atomic.Int64
		s := newBlobStore(0, 0)
		s.httpClient = &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodHead {
					headCalls.Add(1)
				}
				if revoked.Load() {
					return &http.Response{StatusCode: http.StatusUnauthorized, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
				}
				return &http.Response{StatusCode: http.StatusPartialContent, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(payload)), Request: r}, nil
			}),
		}
		p := newRangeCacheProxy(s, rangeProxyOptions{
			CacheBytes:   64 << 20,
			AllowedHosts: []string{"reg.example"},
		})
		doReq := func() *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/v2/priv/app/blobs/"+digest, nil)
			req.Header.Set("Range", "bytes=0-63")
			req.Header.Set("X-Upstream-Host", "reg.example")
			req.Header.Set("Authorization", "Bearer tok-a")
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, req)
			return rec
		}
		if r := doReq(); r.Code != http.StatusPartialContent {
			st.Fatalf("initial fetch = %d", r.Code)
		}
		revoked.Store(true)
		time.Sleep(proxyAuthCacheTTL - time.Second)
		if r := doReq(); r.Code != http.StatusPartialContent || headCalls.Load() != 0 {
			st.Fatalf("before TTL expiry: code=%d headCalls=%d", r.Code, headCalls.Load())
		}
		time.Sleep(2 * time.Second)
		if r := doReq(); r.Code != http.StatusUnauthorized || headCalls.Load() != 1 {
			st.Fatalf("after TTL expiry: code=%d headCalls=%d, want 401 and 1", r.Code, headCalls.Load())
		}
	})
}

func TestCacheKeyNoCollisionForDNSHostsProperty(t *testing.T) {
	hostGen := rapid.SampledFrom([]string{"gcr.io", "gcr.io:443", "a.example", "b.example", "127.0.0.1:5000", "[::1]:5000"})
	repoGen := rapid.StringMatching(`[a-z0-9|:/_-]{1,16}`).Filter(isValidRepoPath)
	hexGen := rapid.SampledFrom([]string{strings.Repeat("a", 64), strings.Repeat("b", 64)})
	authGen := rapid.SampledFrom([]string{"", "Bearer a", "Bearer b", "Bearer a|b", "anon"})
	winGen := rapid.Uint64Range(0, 3)
	algoGen := rapid.SampledFrom([]uint32{digestAlgoBlake3, digestAlgoSha256})
	cidGen := rapid.Custom(func(rt *rapid.T) [32]byte {
		var out [32]byte
		copy(out[:], rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(rt, "bytes"))
		return out
	})

	var hitPipeRepo, hitSameRepo, hitOnlyHost, hitOnlyDig, hitOnlyWin, hitSameWin, hitAuthDiff, hitCidDiff int
	rapid.Check(t, func(rt *rapid.T) {
		h1 := hostGen.Draw(rt, "h1")
		h2 := rapid.OneOf(rapid.Just(h1), hostGen).Draw(rt, "h2")
		r1 := repoGen.Draw(rt, "r1")
		r2 := rapid.OneOf(rapid.Just(r1), repoGen).Draw(rt, "r2")
		d1 := hexGen.Draw(rt, "d1")
		d2 := rapid.OneOf(rapid.Just(d1), hexGen).Draw(rt, "d2")
		a1 := authGen.Draw(rt, "a1")
		a2 := rapid.OneOf(rapid.Just(a1), authGen).Draw(rt, "a2")
		w1 := winGen.Draw(rt, "w1")
		w2 := rapid.OneOf(rapid.Just(w1), winGen).Draw(rt, "w2")

		if strings.Contains(r1, "|") || strings.Contains(r2, "|") {
			hitPipeRepo++
		}
		if r1 == r2 {
			hitSameRepo++
		}
		if h1 != h2 && r1 == r2 && d1 == d2 && w1 == w2 {
			hitOnlyHost++
		}
		if h1 == h2 && r1 == r2 && d1 != d2 {
			hitOnlyDig++
		}
		if h1 == h2 && r1 == r2 && d1 == d2 && w1 != w2 {
			hitOnlyWin++
		}

		sameScope := h1 == h2 && r1 == r2 && d1 == d2
		if (imageScopeKey(h1, r1, d1) == imageScopeKey(h2, r2, d2)) != sameScope {
			rt.Fatalf("imageScopeKey mismatch: (%q,%q,%q) vs (%q,%q,%q)", h1, r1, d1, h2, r2, d2)
		}
		// Boundary-shifted pairs catch missing field delimiters in imageScopeKey.
		left := rapid.StringMatching(`[a-z0-9]{0,6}`).Draw(rt, "left")
		mid := rapid.StringMatching(`[a-z0-9:]{1,4}`).Draw(rt, "mid")
		right := rapid.StringMatching(`[a-z0-9]{0,6}`).Draw(rt, "right")
		if imageScopeKey(left, mid+right, d1) == imageScopeKey(left+mid, right, d1) {
			rt.Fatalf("imageScopeKey host/repo boundary collision: (%q,%q) vs (%q,%q)", left, mid+right, left+mid, right)
		}
		if imageScopeKey(h1, r1+d1[:1], d1[1:]) == imageScopeKey(h1, r1, d1) {
			rt.Fatalf("imageScopeKey repo/digest boundary collision for (%q,%q,%q)", h1, r1, d1)
		}
		if imageScopeKey("gcr.io", ":443a", d1) == imageScopeKey("gcr.io:443", "a", d1) {
			rt.Fatal("imageScopeKey collided on gcr.io port boundary")
		}
		if imageScopeKey("", "a", "") == imageScopeKey("a", "", "") {
			rt.Fatal("imageScopeKey collided on empty host vs empty repo")
		}
		if got := imageScopeKey("", "", d1); got != d1 {
			rt.Fatalf("imageScopeKey empty scope = %q, want %q", got, d1)
		}

		ha1, ha2 := hashAuthHeader(a1), hashAuthHeader(a2)
		if (a1 == "") != (ha1 == "anon") {
			rt.Fatalf("hashAuthHeader(%q) = %q, unexpected anon mapping", a1, ha1)
		}
		if a1 != a2 {
			hitAuthDiff++
		}
		if (ha1 == ha2) != (a1 == a2) {
			rt.Fatalf("hashAuthHeader mismatch for %q (%q) vs %q (%q)", a1, ha1, a2, ha2)
		}

		algo1 := algoGen.Draw(rt, "algo1")
		algo2 := rapid.OneOf(rapid.Just(algo1), algoGen).Draw(rt, "algo2")
		cid1 := cidGen.Draw(rt, "cid1")
		flippedGen := rapid.Custom(func(rt *rapid.T) [32]byte {
			out := cid1
			bit := rapid.IntRange(0, 255).Draw(rt, "bit")
			out[bit/8] ^= 1 << (bit % 8)
			return out
		})
		cid2 := rapid.OneOf(rapid.Just(cid1), flippedGen, cidGen).Draw(rt, "cid2")
		if algo1 == algo2 && cid1 != cid2 {
			hitCidDiff++
		}
		if (chunkCacheKey(algo1, cid1) == chunkCacheKey(algo2, cid2)) != (algo1 == algo2 && cid1 == cid2) {
			rt.Fatalf("chunkCacheKey mismatch for (algo=%d, %x) vs (algo=%d, %x)", algo1, cid1[:4], algo2, cid2[:4])
		}

		// Exercise BlobStore.fetchWindow end to end to verify windowCache key scoping.
		var calls atomic.Int32
		store := newBlobStoreWithOptions(BlobStoreOptions{
			WindowCacheBytes: 1 << 20,
			WindowSizeBytes:  16,
			UpstreamScheme:   "https",
		})
		store.httpClient = &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				n := calls.Add(1)
				body := bytes.Repeat([]byte{byte('0' + n)}, 16)
				return &http.Response{
					StatusCode:    http.StatusPartialContent,
					ContentLength: int64(len(body)),
					Header:        make(http.Header),
					Body:          io.NopCloser(bytes.NewReader(body)),
					Request:       r,
				}, nil
			}),
		}
		got1, err := store.fetchWindow(context.Background(), d1, h1, r1, d1, 64, w1)
		if err != nil {
			rt.Fatalf("fetchWindow 1 (%q,%q,%d): %v", h1, r1, w1, err)
		}
		got2, err := store.fetchWindow(context.Background(), d2, h2, r2, d2, 64, w2)
		if err != nil {
			rt.Fatalf("fetchWindow 2 (%q,%q,%d): %v", h2, r2, w2, err)
		}
		sameWin := sameScope && w1 == w2
		if sameWin {
			hitSameWin++
			if calls.Load() != 1 || !bytes.Equal(got1, got2) {
				rt.Fatalf("windowCache missed identical key (%q,%q,%s,%d): calls=%d", h1, r1, shortDigest(d1), w1, calls.Load())
			}
		} else if calls.Load() != 2 || bytes.Equal(got1, got2) {
			rt.Fatalf("windowCache collided: (%q,%q,%s,%d) vs (%q,%q,%s,%d), calls=%d",
				h1, r1, shortDigest(d1), w1, h2, r2, shortDigest(d2), w2, calls.Load())
		}
	})
	t.Logf("reach: pipeRepo=%d sameRepo=%d onlyHost=%d onlyDig=%d onlyWin=%d sameWin=%d authDiff=%d cidDiff=%d",
		hitPipeRepo, hitSameRepo, hitOnlyHost, hitOnlyDig, hitOnlyWin, hitSameWin, hitAuthDiff, hitCidDiff)
	if _, err := parseStrictUpstreamHost("a|b"); err == nil {
		t.Fatal("parseStrictUpstreamHost accepted '|' delimiter in host")
	}
}

func TestAuthHeaderNoCRLFInjectionAndCrossDomainRedirect(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	defer goleak.VerifyNone(t, ignore)

	var injected atomic.Value
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v := r.Header.Get("Metadata-Flavor"); v != "" {
			injected.Store(v)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	host := strings.TrimPrefix(ts.URL, "http://")

	store := newBlobStoreWithOptions(BlobStoreOptions{UpstreamScheme: "http"})
	defer store.httpClient.CloseIdleConnections()

	hdr := authHeaderFromProto(&imageprovider.RegistryAuth{
		RegistryToken: "tok\r\nMetadata-Flavor: Google",
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Cancel after the first attempt so a rejected CRLF header does not trigger retry backoff.
	baseRT := store.httpClient.Transport
	if tr, ok := baseRT.(*http.Transport); ok {
		defer tr.CloseIdleConnections()
	}
	store.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := baseRT.RoundTrip(r)
		if err != nil {
			cancel()
		}
		return resp, err
	})
	resp, err := store.doAuthHeadRequestWithAuth(ctx, host, ts.URL+"/v2/a/manifests/latest", hdr, nil)
	if err == nil {
		_ = resp.Body.Close()
	}
	if v := injected.Load(); v != nil {
		t.Fatalf("CRLF injected Metadata-Flavor header: %v", v)
	}

	// Plaintext HTTP mirror must never receive Authorization or X-Proxy-Auth.
	var mirrorHit atomic.Bool
	var gotMirrorAuth, gotMirrorProxyAuth string
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorHit.Store(true)
		gotMirrorAuth = r.Header.Get("Authorization")
		gotMirrorProxyAuth = r.Header.Get("X-Proxy-Auth")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("ok"))
	}))
	defer mirror.Close()

	mStore := newBlobStoreWithOptions(BlobStoreOptions{
		BlobMirrorURLs:      []string{mirror.URL},
		BlobMirrorHosts:     []string{host},
		BlobMirrorAuthToken: "proxy-secret",
		UpstreamScheme:      "http",
		WindowSizeBytes:     16,
	})
	defer mStore.mirrorClient.CloseIdleConnections()
	dHex := strings.Repeat("1", 64)
	mStore.auth.SetLeaseAuth("l1", dHex, host, &imageprovider.RegistryAuth{RegistryToken: "reg-secret"})
	if _, err := mStore.fetchWindow(context.Background(), dHex, host, "p/r", strings.Repeat("a", 64), 2, 0); err != nil {
		t.Fatalf("fetchWindow: %v", err)
	}
	if !mirrorHit.Load() {
		t.Fatal("expected fetchWindow to call plaintext mirror")
	}
	if gotMirrorAuth != "" || gotMirrorProxyAuth != "" {
		t.Fatalf("plaintext mirror received auth=%q proxyAuth=%q", gotMirrorAuth, gotMirrorProxyAuth)
	}

	// Cross-domain HTTPS redirect strips Authorization.
	var firstHopHit, redirectHit bool
	var redirectedAuth string
	rStore := newBlobStore(0, 0)
	rStore.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "reg-a.example" {
			firstHopHit = true
			h := make(http.Header)
			h.Set("Location", "https://cdn-b.example/blob")
			return &http.Response{StatusCode: http.StatusFound, Header: h, Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
		}
		redirectHit = true
		redirectedAuth = r.Header.Get("Authorization")
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader([]byte("ok"))), Request: r}, nil
	})
	resp, err = rStore.doAuthRequestWithAuth(context.Background(), "reg-a.example", "https://reg-a.example/v2/p/r/manifests/v1", "Bearer secret", nil)
	if err != nil {
		t.Fatalf("redirect request failed: %v", err)
	}
	_ = resp.Body.Close()
	if !firstHopHit || !redirectHit {
		t.Fatalf("expected both redirect hops to run: firstHop=%v redirect=%v", firstHopHit, redirectHit)
	}
	if redirectedAuth != "" {
		t.Fatalf("cross-domain redirect forwarded Authorization %q", redirectedAuth)
	}
}

func TestIsGoogleRegistryProperty(t *testing.T) {
	type prefixKind int
	const (
		prefixEmpty prefixKind = iota
		prefixSubdomain
		prefixInvalid
	)
	type baseKind int
	const (
		baseGCR baseKind = iota
		basePkgDev
		baseOther
	)
	type taggedPrefix struct {
		s    string
		kind prefixKind
	}
	type taggedBase struct {
		s    string
		kind baseKind
	}
	type taggedSuffix struct {
		s     string
		valid bool
	}

	validPrefixes := []taggedPrefix{
		{"", prefixEmpty},
		{"us.", prefixSubdomain},
		{"us-central1-docker.", prefixSubdomain},
		{"US.", prefixSubdomain},
	}
	allPrefixes := append(append([]taggedPrefix(nil), validPrefixes...),
		taggedPrefix{"evil", prefixInvalid},
		taggedPrefix{"user@", prefixInvalid},
		taggedPrefix{"https://", prefixInvalid},
		taggedPrefix{".", prefixInvalid},
		taggedPrefix{"a?x=.", prefixInvalid},
		taggedPrefix{"a#.", prefixInvalid},
		taggedPrefix{"a/.", prefixInvalid},
		taggedPrefix{"evil\\", prefixInvalid},
	)
	validBases := []taggedBase{
		{"gcr.io", baseGCR},
		{"GCR.IO", baseGCR},
		{"pkg.dev", basePkgDev},
		{"PKG.DEV", basePkgDev},
	}
	allBases := append(append([]taggedBase(nil), validBases...),
		taggedBase{"gcr.io.evil.com", baseOther},
		taggedBase{"pkg.dev.evil.com", baseOther},
		taggedBase{"169.254.169.254", baseOther},
		taggedBase{"[::1]", baseOther},
		taggedBase{"metadata.google.internal", baseOther},
	)
	validSuffixes := []taggedSuffix{
		{"", true},
		{":1", true},
		{":443", true},
		{":8443", true},
		{":65535", true},
	}
	badPortSuffixes := []taggedSuffix{
		{":0", false},
		{":65536", false},
		{":99999", false},
	}
	// Structured candidates omit outer whitespace because parseStrictUpstreamHost trims it.
	invalidSuffixes := append(append([]taggedSuffix(nil), badPortSuffixes...),
		taggedSuffix{":abc", false},
		taggedSuffix{":-1", false},
		taggedSuffix{".", false},
		taggedSuffix{"/v2", false},
		taggedSuffix{"?a=1", false},
		taggedSuffix{"#x", false},
		taggedSuffix{"\r\nx", false},
		taggedSuffix{" x", false},
	)
	allSuffixes := append(append([]taggedSuffix(nil), validSuffixes...), invalidSuffixes...)

	var hitTrue, hitFalse, hitPkgDev, hitBadPort, hitRaw int
	rapid.Check(t, func(rt *rapid.T) {
		bucket := rapid.IntRange(0, 9).Draw(rt, "bucket")
		if bucket == 9 {
			hitRaw++
			cand := rapid.String().Draw(rt, "raw")
			if isGoogleRegistry(cand) {
				u, err := url.Parse("https://" + strings.TrimSpace(cand))
				if err != nil || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
					rt.Fatalf("isGoogleRegistry(%q) = true for non-bare host", cand)
				}
				if port := u.Port(); port != "" {
					n, perr := strconv.Atoi(port)
					if perr != nil || n < 1 || n > 65535 {
						rt.Fatalf("isGoogleRegistry(%q) = true for invalid port %q", cand, port)
					}
				}
			}
			return
		}

		var (
			p taggedPrefix
			b taggedBase
			s taggedSuffix
		)
		switch bucket {
		case 0, 1, 2:
			p = rapid.SampledFrom(validPrefixes).Draw(rt, "vp")
			b = rapid.SampledFrom(validBases).Draw(rt, "vb")
			s = rapid.SampledFrom(validSuffixes).Draw(rt, "vs")
		case 3:
			p = rapid.SampledFrom(validPrefixes).Draw(rt, "vp")
			b = rapid.SampledFrom(validBases).Draw(rt, "vb")
			s = rapid.SampledFrom(badPortSuffixes).Draw(rt, "bp")
			hitBadPort++
		case 4, 5:
			p = rapid.SampledFrom(validPrefixes).Draw(rt, "vp")
			b = rapid.SampledFrom(validBases).Draw(rt, "vb")
			s = rapid.SampledFrom(invalidSuffixes).Draw(rt, "is")
		default:
			p = rapid.SampledFrom(allPrefixes).Draw(rt, "prefix")
			b = rapid.SampledFrom(allBases).Draw(rt, "base")
			s = rapid.SampledFrom(allSuffixes).Draw(rt, "suffix")
		}

		cand := p.s + b.s + s.s
		want := s.valid && ((b.kind == baseGCR && (p.kind == prefixEmpty || p.kind == prefixSubdomain)) ||
			(b.kind == basePkgDev && p.kind == prefixSubdomain))
		got := isGoogleRegistry(cand)
		if got != want {
			rt.Fatalf("isGoogleRegistry(%q) = %v, want %v", cand, got, want)
		}
		if want {
			hitTrue++
			if b.kind == basePkgDev {
				hitPkgDev++
			}
		} else {
			hitFalse++
		}
	})
	t.Logf("reach: true=%d false=%d pkgDev=%d badPort=%d raw=%d",
		hitTrue, hitFalse, hitPkgDev, hitBadPort, hitRaw)
}
