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

//go:build bug_repro

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	"go.uber.org/goleak"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ReconcileImages increments newCounts[cacheKey] without deduplicating
// lease_id, permanently leaking byKey, the open BootFile FD, the FUSE entry,
// and disk files after ReleaseImage (server.go:949-977).
func TestBugRepro_ReconcileDuplicateLeaseIDLeaksImageAndFD(t *testing.T) {
	im := newLeaseTestImage(t, 6)
	store := newBlobStoreWithOptions(BlobStoreOptions{UpstreamScheme: "https"})
	store.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/manifests/sha256:"+im.manifestHex):
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(im.manifestRaw)), Request: r}, nil
			case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+im.configHex):
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(im.configRaw)), Request: r}, nil
			case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+im.bootTarHex):
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(im.bootTarGz)), Request: r}, nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
			}
		}),
	}
	cacheDir := t.TempDir()
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), cacheDir)
	defer srv.ReconcileImages(context.Background(), &imageprovider.ReconcileImagesRequest{})

	ref := im.host + "/" + im.repo + "@sha256:" + im.manifestHex
	key := imageScopeKey(im.host, im.repo, im.manifestHex)
	if _, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
		ImageRef: ref, LeaseId: "l1", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatal(err)
	}
	entry := &imageprovider.ActiveLease{
		LeaseId:     "l1",
		ImageRef:    ref,
		ImageDigest: "sha256:" + im.manifestHex,
		Form:        imageprovider.LayerForm_LAYER_FORM_EROFS,
	}
	if _, err := srv.ReconcileImages(context.Background(), &imageprovider.ReconcileImagesRequest{
		ActiveLeases: []*imageprovider.ActiveLease{entry, entry},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.ReleaseImage(context.Background(), &imageprovider.ReleaseImageRequest{LeaseId: "l1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.ReleaseImage(context.Background(), &imageprovider.ReleaseImageRequest{LeaseId: "l1"}); err != nil {
		t.Fatal(err)
	}

	rafs, inRoot := root.Get(key + ".erofs")
	var sb [4]byte
	fdOpen := false
	if rafs != nil {
		_, rerr := rafs.ReadBootAt(sb[:], 1024)
		fdOpen = rerr == nil
	}
	_, bootStatErr := os.Stat(filepath.Join(cacheDir, "boots", key+".boot"))
	if len(srv.byKey) != 0 || inRoot || fdOpen || bootStatErr == nil {
		t.Fatalf("after releasing all leases (len=%d): refCount=%d byKey=%d inRoot=%v fdOpen=%v bootOnDisk=%v",
			len(srv.leases), srv.digestRefCount[key], len(srv.byKey), inRoot, fdOpen, bootStatErr == nil)
	}
}

// loadOrFetch leaves .boot or .config.json orphaned on disk on partial
// fetch failure or ParseRAFSv6Boot failure, and writeFileAtomic leaves .cfg-*.tmp
// when os.Rename fails (server.go:578, 594, 598-609, 746, 1024-1031).
func TestBugRepro_LoadOrFetchPartialFailureLeaksDiskFiles(t *testing.T) {
	im := newLeaseTestImage(t, 7)
	badBootTar := makeBootstrapTarGz(t, []byte("not-an-erofs-image"))
	badBootSum := sha256.Sum256(badBootTar)
	badBootHex := hex.EncodeToString(badBootSum[:])
	badMf, _ := json.Marshal(map[string]any{
		"config": map[string]any{"digest": "sha256:" + im.configHex},
		"layers": []map[string]any{{
			"digest":      "sha256:" + badBootHex,
			"annotations": map[string]string{"containerd.io/snapshot/nydus-bootstrap": "true"},
		}},
	})
	badMfSum := sha256.Sum256(badMf)
	badMfHex := hex.EncodeToString(badMfSum[:])

	for _, mode := range []string{"config-404", "boot-404", "parse-fail"} {
		t.Run(mode, func(t *testing.T) {
			store := newBlobStoreWithOptions(BlobStoreOptions{UpstreamScheme: "https"})
			store.httpClient = &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					switch {
					case strings.HasSuffix(r.URL.Path, "/manifests/sha256:"+im.manifestHex):
						return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(im.manifestRaw)), Request: r}, nil
					case strings.HasSuffix(r.URL.Path, "/manifests/sha256:"+badMfHex):
						return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(badMf)), Request: r}, nil
					case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+im.configHex):
						if mode == "config-404" {
							return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
						}
						return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(im.configRaw)), Request: r}, nil
					case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+im.bootTarHex):
						if mode == "boot-404" {
							return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
						}
						return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(im.bootTarGz)), Request: r}, nil
					case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+badBootHex):
						return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(badBootTar)), Request: r}, nil
					default:
						return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
					}
				}),
			}
			cacheDir := t.TempDir()
			srv := newNydusEROFSServer(store, newEROFSRoot(store), t.TempDir(), cacheDir)
			dHex := im.manifestHex
			if mode == "parse-fail" {
				dHex = badMfHex
			}
			if _, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
				ImageRef: im.host + "/" + im.repo + "@sha256:" + dHex,
				LeaseId:  "l1",
				Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
			}); err == nil {
				t.Fatal("expected PrepareImage failure")
			}
			entries, _ := os.ReadDir(filepath.Join(cacheDir, "boots"))
			if len(entries) > 0 {
				var names []string
				for _, e := range entries {
					names = append(names, e.Name())
				}
				t.Fatalf("failed PrepareImage left orphaned files in boots/: %v", names)
			}
		})
	}

	t.Run("writeFileAtomic rename failure leaves tmp and Reconcile skips it", func(t *testing.T) {
		cacheDir := t.TempDir()
		bootsDir := filepath.Join(cacheDir, "boots")
		dstDir := filepath.Join(bootsDir, "is-a-dir")
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeFileAtomic(dstDir, []byte("{}")); err == nil {
			t.Fatal("expected rename error")
		}
		srv := newNydusEROFSServer(newBlobStore(0, 0), newEROFSRoot(nil), t.TempDir(), cacheDir)
		_, _ = srv.ReconcileImages(context.Background(), &imageprovider.ReconcileImagesRequest{})
		entries, _ := os.ReadDir(bootsDir)
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".tmp") {
				t.Fatalf("leftover temp file %q after failed rename and ReconcileImages", e.Name())
			}
		}
	})
}

// PrepareImage checks s.draining only before ensurePrepared, so an
// in-flight PrepareImage registers a new lease after shutdownPlugin's
// WaitForNoLeases returns and right before FUSE unmount (server.go:773, 832-858;
// main.go:189-199).
func TestBugRepro_PrepareImageDuringDrainRegistersLease(t *testing.T) {
	im := newLeaseTestImage(t, 8)
	started := make(chan struct{})
	release := make(chan struct{})
	store := newBlobStoreWithOptions(BlobStoreOptions{UpstreamScheme: "https"})
	store.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/manifests/sha256:"+im.manifestHex):
				close(started)
				<-release
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(im.manifestRaw)), Request: r}, nil
			case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+im.configHex):
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(im.configRaw)), Request: r}, nil
			case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+im.bootTarHex):
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(im.bootTarGz)), Request: r}, nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
			}
		}),
	}
	srv := newNydusEROFSServer(store, newEROFSRoot(store), t.TempDir(), t.TempDir())
	defer srv.ReconcileImages(context.Background(), &imageprovider.ReconcileImagesRequest{})

	prepDone := make(chan error, 1)
	go func() {
		_, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
			ImageRef: im.host + "/" + im.repo + "@sha256:" + im.manifestHex,
			LeaseId:  "late-lease",
			Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
		})
		prepDone <- err
	}()
	<-started

	var prepErr error
	stopper := &fakeGracefulStopper{
		onStop: func() {
			// GracefulStop waits for the in-flight PrepareImage RPC to complete.
			close(release)
			prepErr = <-prepDone
		},
	}
	drainFile := filepath.Join(t.TempDir(), "drain-complete")
	if err := shutdownPlugin(context.Background(), srv, stopper, func() error { return nil }, "", drainFile); err != nil {
		t.Fatalf("shutdownPlugin: %v", err)
	}
	if prepErr == nil || len(srv.leases) != 0 {
		t.Fatalf("PrepareImage succeeded during drain (err=%v, active leases=%d after unmount)", prepErr, len(srv.leases))
	}
}

// Tag-based PrepareImage is not pinned in inFlightPrep during loadOrFetch,
// so ReconcileImages deletes its freshly written .boot file before ParseRAFSv6Boot
// (server.go:316, 411-413, 1019-1036).
func TestBugRepro_ReconcileDeletesInFlightTagPrepareBootFile(t *testing.T) {
	im := newLeaseTestImage(t, 9)
	synctest.Test(t, func(st *testing.T) {
		cfgStarted := make(chan struct{})
		releaseCfg := make(chan struct{})
		store := newBlobStoreWithOptions(BlobStoreOptions{UpstreamScheme: "https"})
		store.httpClient = &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/manifests/latest"):
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(im.manifestRaw)), Request: r}, nil
				case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+im.configHex):
					close(cfgStarted)
					<-releaseCfg
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(im.configRaw)), Request: r}, nil
				case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+im.bootTarHex):
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(im.bootTarGz)), Request: r}, nil
				default:
					return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
				}
			}),
		}
		srv := newNydusEROFSServer(store, newEROFSRoot(store), st.TempDir(), st.TempDir())
		errCh := make(chan error, 1)
		go func() {
			_, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
				ImageRef: im.host + "/" + im.repo + ":latest",
				LeaseId:  "tag-1",
				Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
			})
			errCh <- err
		}()
		<-cfgStarted
		// Wait until the bootstrap goroutine finishes writing <cacheKey>.boot.
		synctest.Wait()
		if _, err := srv.ReconcileImages(context.Background(), &imageprovider.ReconcileImagesRequest{}); err != nil {
			st.Fatal(err)
		}
		close(releaseCfg)
		if err := <-errCh; err != nil {
			st.Fatalf("in-flight tag PrepareImage failed after ReconcileImages: %v", err)
		}
	})
}

// ParseRAFSv6Boot does not reject overlapping chunks, violating
// FindOverlappingChunks's invariant and silently dropping overlapping chunks
// (rafs.go:426-428, 454-473).
func TestBugRepro_RAFSOverlappingChunksBreakFindOverlapping(t *testing.T) {
	blobID := strings.Repeat("a", 64)
	dHex := strings.Repeat("b", 64)
	boot, _ := buildTestBootBytes(t, blobID, digestAlgoSha256, []byte("aaaa"), []byte("bbbb"), []byte("aaaa"), []byte("bbbb"))
	// Chunk 0: [0, 8192); Chunk 1: [100, 200).
	binary.LittleEndian.PutUint32(boot[0x2000+44:], 8192)
	binary.LittleEndian.PutUint64(boot[0x2000+56:], 0)
	binary.LittleEndian.PutUint32(boot[0x2050+44:], 100)
	binary.LittleEndian.PutUint64(boot[0x2050+56:], 100)

	p := filepath.Join(t.TempDir(), "overlap.boot")
	if err := os.WriteFile(p, boot, 0o600); err != nil {
		t.Fatal(err)
	}
	img, err := ParseRAFSv6Boot(p, dHex, "reg.example/r@sha256:"+dHex, "reg.example", "r")
	if err != nil {
		return
	}
	defer img.Close()
	got := img.Devices[0].FindOverlappingChunks(500, 600)
	if len(got) != 1 {
		t.Fatalf("ParseRAFSv6Boot accepted overlapping chunks and FindOverlappingChunks(500, 600) returned %d chunks, want 1", len(got))
	}
}

// getGCEToken holds authManager.mu.Lock across the metadata HTTP call,
// blocking AuthHeaderForDigest for unrelated explicit-auth leases (blobstore.go:454-465).
func TestBugRepro_GetGCETokenHoldsAuthMutexAcrossHTTP(t *testing.T) {
	var am *authManager
	var heldDuringHTTP bool
	hc := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if am.mu.TryRLock() {
				am.mu.RUnlock()
			} else {
				heldDuringHTTP = true
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"access_token":"g","expires_in":3600}`)),
				Request:    r,
			}, nil
		}),
	}
	am = newAuthManager(hc, true)
	if _, err := am.getGCEToken(context.Background(), true); err != nil {
		t.Fatalf("getGCEToken: %v", err)
	}
	if heldDuringHTTP {
		t.Fatal("authManager.mu write lock was held during getGCEToken HTTP call, blocking RLock readers")
	}
}

// ReleaseImage while inFlightPrep > 0 on an unprepared reconciled key
// leaves a zero entry in digestRefCount after the prepare fails (server.go:132-137, 921-925).
func TestBugRepro_DigestRefCountZeroEntryLeak(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	store := newBlobStoreWithOptions(BlobStoreOptions{UpstreamScheme: "https"})
	store.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			close(started)
			<-release
			return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
		}),
	}
	srv := newNydusEROFSServer(store, newEROFSRoot(store), t.TempDir(), t.TempDir())
	dHex := strings.Repeat("c", 64)
	ref := "reg.example/p/r@sha256:" + dHex
	key := imageScopeKey("reg.example", "p/r", dHex)

	_, _ = srv.ReconcileImages(context.Background(), &imageprovider.ReconcileImagesRequest{
		ActiveLeases: []*imageprovider.ActiveLease{{
			LeaseId: "l1", ImageRef: ref, ImageDigest: "sha256:" + dHex, Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
		}},
	})
	done := make(chan error, 1)
	go func() {
		_, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
			ImageRef: ref, LeaseId: "l2", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
		})
		done <- err
	}()
	<-started
	_, _ = srv.ReleaseImage(context.Background(), &imageprovider.ReleaseImageRequest{LeaseId: "l1"})
	close(release)
	if err := <-done; status.Code(err) == codes.OK {
		t.Fatal("expected PrepareImage failure")
	}
	if n, exists := srv.digestRefCount[key]; exists {
		t.Fatalf("digestRefCount retained stale entry %s=%d with 0 leases and 0 in-flight prepares", key, n)
	}
}

// computeMemoryBudget sets effectiveCacheCap = 0 when containerLimitBytes
// is 1 or 2, which scaleCacheBudgets treats as unbounded (main.go:141-152).
func TestBugRepro_ComputeMemoryBudgetTinyLimitUnclamped(t *testing.T) {
	c, w, _ := computeMemoryBudget(2, 512<<20, 512<<20, 1024)
	if c+w > 2 {
		t.Fatalf("computeMemoryBudget(limit=2, 512MiB, 512MiB, max=1024) = (%d, %d), want <= 2", c, w)
	}
}

// newBlobStoreWithOptions starts a 15s DNS refresh goroutine when
// BlobMirrorHeadless is set and provides no Close method to stop it (blobstore.go:673-682).
func TestBugRepro_BlobStoreHeadlessMirrorGoroutineLeak(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	defer goleak.VerifyNone(t, ignore)

	_ = newBlobStoreWithOptions(BlobStoreOptions{
		BlobMirrorHeadless: "127.0.0.1:8443",
		BlobMirrorHosts:    []string{"reg.example"},
	})
}
