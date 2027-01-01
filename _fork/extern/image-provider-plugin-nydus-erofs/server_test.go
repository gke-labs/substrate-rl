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
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	"github.com/hanwen/go-fuse/v2/fuse"
	"github.com/klauspost/compress/zstd"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func makeBootstrapTarGz(t *testing.T, bootBytes []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{
		Name:     "image/image.boot",
		Mode:     0o644,
		Size:     int64(len(bootBytes)),
		Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(bootBytes); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type testOCIImage struct {
	host        string
	repo        string
	manifestRaw []byte
	manifestHex string
	configRaw   []byte
	configHex   string
	bootTarGz   []byte
	bootTarHex  string
}

func newTestOCIImage(t *testing.T) testOCIImage {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	plain0 := []byte("hello from server test chunk 0!!")
	plain1 := []byte("hello from server test chunk 1!!")
	bootBytes, _ := buildTestBootBytes(t, strings.Repeat("a", 64), digestAlgoSha256, enc.EncodeAll(plain0, nil), enc.EncodeAll(plain1, nil), plain0, plain1)
	bootTarGz := makeBootstrapTarGz(t, bootBytes)
	bootSum := sha256.Sum256(bootTarGz)
	bootHex := hex.EncodeToString(bootSum[:])

	configRaw := []byte(`{"config":{"Cmd":["/bin/sh"],"WorkingDir":"/app"}}`)
	cfgSum := sha256.Sum256(configRaw)
	cfgHex := hex.EncodeToString(cfgSum[:])

	mf := map[string]any{
		"config": map[string]any{"digest": "sha256:" + cfgHex},
		"layers": []map[string]any{
			{
				"mediaType":   "application/vnd.oci.image.layer.v1.tar+gzip",
				"digest":      "sha256:" + bootHex,
				"size":        len(bootTarGz),
				"annotations": map[string]string{"containerd.io/snapshot/nydus-bootstrap": "true"},
			},
		},
	}
	manifestRaw, err := json.Marshal(mf)
	if err != nil {
		t.Fatal(err)
	}
	mSum := sha256.Sum256(manifestRaw)
	return testOCIImage{
		repo:        "proj/app",
		manifestRaw: manifestRaw,
		manifestHex: hex.EncodeToString(mSum[:]),
		configRaw:   configRaw,
		configHex:   cfgHex,
		bootTarGz:   bootTarGz,
		bootTarHex:  bootHex,
	}
}

func TestParseImageRefRejectsTraversalAndBadDigests(t *testing.T) {
	bad := []string{
		"registry.example/repo@sha256:../../../../etc/passwd",
		"registry.example/repo@sha256:deadbeef",
		"registry.example/repo@sha256:" + strings.Repeat("A", 64),
		"registry.example/repo@md5:" + strings.Repeat("a", 32),
		"registry.example/../../etc:latest",
		"user@registry.example/repo:latest",
	}
	for _, ref := range bad {
		if _, _, _, _, err := parseImageRef(ref); err == nil {
			t.Errorf("parseImageRef(%q) succeeded, want error", ref)
		}
	}
}

func TestServerPrepareReleaseReconcileRefreshAndCorruptCacheRecovery(t *testing.T) {
	imgData := newTestOCIImage(t)
	var tamperBootstrap atomic.Bool
	var bootDownloads atomic.Int64

	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/" + imgData.repo + "/manifests/sha256:" + imgData.manifestHex,
			"/v2/" + imgData.repo + "/manifests/v1",
			"/v2/" + imgData.repo + "/manifests/v2":
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.manifestRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.configRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
			bootDownloads.Add(1)
			w.WriteHeader(http.StatusOK)
			if tamperBootstrap.Load() {
				_, _ = w.Write([]byte("corrupt-not-gzip"))
				return
			}
			_, _ = w.Write(imgData.bootTarGz)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	imgData.host = strings.TrimPrefix(reg.URL, "http://")

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	cacheDir := t.TempDir()
	mountDir := t.TempDir()
	srv := newNydusEROFSServer(store, root, mountDir, cacheDir)

	ref := imgData.host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex
	scopeKey := imageScopeKey(imgData.host, imgData.repo, imgData.manifestHex)

	// 1. Corrupt cached bootPath must be deleted and re-downloaded cleanly.
	bootsDir := filepath.Join(cacheDir, "boots")
	if err := os.MkdirAll(bootsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bootPath := filepath.Join(bootsDir, scopeKey+".boot")
	cfgPath := filepath.Join(bootsDir, scopeKey+".config.json")
	if err := os.WriteFile(bootPath, []byte("corrupt-boot"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Tampered bootstrap blob download must fail SHA-256 verification.
	tamperBootstrap.Store(true)
	if _, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "lease-bad",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err == nil {
		t.Fatal("PrepareImage succeeded on tampered bootstrap blob")
	}
	tamperBootstrap.Store(false)

	// Valid PrepareImage with explicit auth recovers from corrupt cache and returns AUTH_REFRESH_REQUIRED.
	resp, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "lease-1",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
		Auth:     &imageprovider.RegistryAuth{RegistryToken: "tok-1"},
	})
	if err != nil {
		t.Fatalf("PrepareImage failed: %v", err)
	}
	if resp.GetAuthRefresh() != imageprovider.AuthRefresh_AUTH_REFRESH_REQUIRED {
		t.Fatalf("AuthRefresh = %v, want AUTH_REFRESH_REQUIRED", resp.GetAuthRefresh())
	}
	if resp.GetImageDigest() != "sha256:"+imgData.manifestHex {
		t.Fatalf("ImageDigest = %q, want sha256:%s", resp.GetImageDigest(), imgData.manifestHex)
	}

	// 2. Concurrent/second tag resolving to same digest must NOT overwrite live FUSE entry with closed BootFile.
	tagRef := imgData.host + "/" + imgData.repo + ":v1"
	if _, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
		ImageRef: tagRef,
		LeaseId:  "lease-2",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatalf("PrepareImage(tagRef): %v", err)
	}
	registered, ok := root.Get(scopeKey + ".erofs")
	if !ok {
		t.Fatal("image missing from FUSE root")
	}
	sbBuf := make([]byte, 4)
	if _, err := registered.BootFile.ReadAt(sbBuf, 1024); err != nil {
		t.Fatalf("registered BootFile is unusable/closed: %v", err)
	}

	// 3. Reusing lease_id for a different image_ref returns AlreadyExists.
	_, err = srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
		ImageRef: imgData.host + "/" + imgData.repo + ":v2",
		LeaseId:  "lease-1",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
	})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("lease mismatch err = %v, want AlreadyExists", err)
	}

	// 4. required_erofs_digests mismatch returns FailedPrecondition.
	_, err = srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
		ImageRef:             ref,
		LeaseId:              "lease-3",
		Form:                 imageprovider.LayerForm_LAYER_FORM_EROFS,
		RequiredErofsDigests: []string{"sha256:" + strings.Repeat("f", 64)},
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("required_erofs_digests mismatch err = %v, want FailedPrecondition", err)
	}

	// 5. RefreshAuth returns NotFound for unknown lease and updates known lease.
	_, err = srv.RefreshAuth(context.Background(), &imageprovider.RefreshAuthRequest{
		LeaseId: "unknown-lease",
		Auth:    &imageprovider.RegistryAuth{RegistryToken: "tok-x"},
	})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("RefreshAuth(unknown) err = %v, want NotFound", err)
	}
	refResp, err := srv.RefreshAuth(context.Background(), &imageprovider.RefreshAuthRequest{
		LeaseId: "lease-1",
		Auth:    &imageprovider.RegistryAuth{RegistryToken: "tok-refreshed"},
	})
	if err != nil || refResp.GetAuthRefresh() != imageprovider.AuthRefresh_AUTH_REFRESH_REQUIRED {
		t.Fatalf("RefreshAuth(lease-1) = %v, %v", refResp, err)
	}
	if got := store.auth.AuthHeaderForDigest(context.Background(), scopeKey, imgData.host, false); got != "Bearer tok-refreshed" {
		t.Fatalf("refreshed auth = %q, want Bearer tok-refreshed", got)
	}

	// 6. Releasing 1 of 2 leases keeps image registered; releasing the last evicts image, closes BootFile, and removes disk files.
	if _, err := srv.ReleaseImage(context.Background(), &imageprovider.ReleaseImageRequest{LeaseId: "lease-1"}); err != nil {
		t.Fatalf("ReleaseImage(lease-1): %v", err)
	}
	if _, ok := root.Get(scopeKey + ".erofs"); !ok {
		t.Fatal("image evicted while lease-2 is still active")
	}
	if _, err := srv.ReleaseImage(context.Background(), &imageprovider.ReleaseImageRequest{LeaseId: "lease-2"}); err != nil {
		t.Fatalf("ReleaseImage(lease-2): %v", err)
	}
	if _, ok := root.Get(scopeKey + ".erofs"); ok {
		t.Fatal("image still registered in FUSE root after last lease released")
	}
	if _, err := registered.BootFile.ReadAt(sbBuf, 1024); err == nil {
		t.Fatal("BootFile was not closed after last lease released")
	}
	if _, err := os.Stat(bootPath); !os.IsNotExist(err) {
		t.Fatalf("bootPath %s still exists after eviction", bootPath)
	}

	// 7. ReconcileImages evicts unleased images and disk files.
	if _, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "lease-reconcile",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatalf("PrepareImage before reconcile: %v", err)
	}
	if _, err := srv.ReconcileImages(context.Background(), &imageprovider.ReconcileImagesRequest{}); err != nil {
		t.Fatalf("ReconcileImages(empty): %v", err)
	}
	if _, ok := root.Get(scopeKey + ".erofs"); ok {
		t.Fatal("image still registered after ReconcileImages(empty)")
	}
	if _, err := os.Stat(bootPath); !os.IsNotExist(err) {
		t.Fatalf("bootPath %s still exists after ReconcileImages(empty)", bootPath)
	}
}

type fakeGracefulStopper struct {
	stopped atomic.Bool
	onStop  func()
}

func (f *fakeGracefulStopper) GracefulStop() {
	f.stopped.Store(true)
	if f.onStop != nil {
		f.onStop()
	}
}

func TestShutdownPluginDrainsLeasesBeforeStopAndUnmount(t *testing.T) {
	store := newBlobStore(1<<20, 1<<20)
	srv := newNydusEROFSServer(store, newEROFSRoot(store), t.TempDir(), t.TempDir())
	digestHex := strings.Repeat("c", 64)
	srv.mu.Lock()
	srv.leases["active-1"] = leaseRecord{digestHex: digestHex, form: imageprovider.LayerForm_LAYER_FORM_EROFS}
	srv.digestRefCount[digestHex] = 1
	srv.mu.Unlock()

	var order []string
	stopper := &fakeGracefulStopper{
		onStop: func() { order = append(order, "grpc-stop") },
	}
	drainFile := filepath.Join(t.TempDir(), "drain-complete")
	done := make(chan error, 1)
	go func() {
		done <- shutdownPlugin(context.Background(), srv, stopper, func() error {
			order = append(order, "unmount")
			return nil
		}, "", drainFile)
	}()

	// Wait until draining is advertised; GracefulStop must NOT have been called yet.
	deadline := time.Now().Add(2 * time.Second)
	for !srv.draining.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	res, err := srv.CanProvide(context.Background(), &imageprovider.CanProvideRequest{Form: imageprovider.LayerForm_LAYER_FORM_EROFS})
	if err != nil || res.GetState() != imageprovider.PluginState_PLUGIN_STATE_DRAINING || res.GetCanProvide() {
		t.Fatalf("CanProvide while draining = %v, %v", res, err)
	}
	if stopper.stopped.Load() {
		t.Fatal("GracefulStop called before active leases drained")
	}

	// Releasing the last lease unblocks shutdownPlugin.
	if _, err := srv.ReleaseImage(context.Background(), &imageprovider.ReleaseImageRequest{LeaseId: "active-1"}); err != nil {
		t.Fatalf("ReleaseImage during drain: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("shutdownPlugin: %v", err)
	}
	if len(order) != 2 || order[0] != "grpc-stop" || order[1] != "unmount" {
		t.Fatalf("shutdown order = %v, want [grpc-stop unmount]", order)
	}
	if _, err := os.Stat(drainFile); err != nil {
		t.Fatalf("drainCompleteFile not written after successful unmount: %v", err)
	}

	// Failed unmount must NOT write drainCompleteFile.
	failFile := filepath.Join(t.TempDir(), "drain-fail")
	err = shutdownPlugin(context.Background(), srv, &fakeGracefulStopper{}, func() error {
		return errors.New("EBUSY")
	}, "", failFile)
	if err == nil {
		t.Fatal("expected error when unmount fails")
	}
	if _, statErr := os.Stat(failFile); !os.IsNotExist(statErr) {
		t.Fatal("drainCompleteFile was written despite unmount failure")
	}
}

func TestServerCacheHitsEnforceCallerManifestAuth(t *testing.T) {
	imgData := newTestOCIImage(t)
	var headCalls atomic.Int64

	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tenant-a-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v2/" + imgData.repo + "/manifests/sha256:" + imgData.manifestHex:
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
			if r.Method == http.MethodHead {
				headCalls.Add(1)
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.manifestRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.configRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.bootTarGz)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	imgData.host = strings.TrimPrefix(reg.URL, "http://")
	ref := imgData.host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex

	cacheDir := t.TempDir()
	mountDir := t.TempDir()
	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	srv := newNydusEROFSServer(store, newEROFSRoot(store), mountDir, cacheDir)

	// 1. Tenant A prepares private image successfully.
	if _, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "lease-a",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
		Auth:     &imageprovider.RegistryAuth{RegistryToken: "tenant-a-secret"},
	}); err != nil {
		t.Fatalf("tenant A PrepareImage failed: %v", err)
	}

	// 2. Unauthorized Tenant B must be rejected on in-memory s.byKey cache hit.
	_, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "lease-b-unauth",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
	})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unauthenticated Tenant B on s.byKey hit = %v, want Unauthenticated", err)
	}
	_, err = srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "lease-b-wrong",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
		Auth:     &imageprovider.RegistryAuth{RegistryToken: "wrong-token"},
	})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("wrong-token Tenant B on s.byKey hit = %v, want Unauthenticated", err)
	}

	// Authorized Tenant A2 succeeds from s.byKey after HEAD verification.
	if _, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "lease-a2",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
		Auth:     &imageprovider.RegistryAuth{RegistryToken: "tenant-a-secret"},
	}); err != nil {
		t.Fatalf("authorized Tenant A2 on s.byKey hit failed: %v", err)
	}
	if headCalls.Load() == 0 {
		t.Fatal("expected upstream HEAD check on s.byKey cache hit")
	}

	// 3. Disk cache hit (fresh server sharing cacheDir) must ALSO enforce caller auth.
	srv2 := newNydusEROFSServer(store, newEROFSRoot(store), mountDir, cacheDir)
	_, err = srv2.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "lease-disk-unauth",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
	})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unauthenticated caller on disk cache hit = %v, want Unauthenticated", err)
	}
	if _, err := srv2.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "lease-disk-auth",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
		Auth:     &imageprovider.RegistryAuth{RegistryToken: "tenant-a-secret"},
	}); err != nil {
		t.Fatalf("authorized caller on disk cache hit failed: %v", err)
	}
	if srv2.bootCacheHits.Load() != 1 {
		t.Fatalf("expected bootCacheHits=1 on disk cache hit, got %d", srv2.bootCacheHits.Load())
	}
}

func TestEROFSFileNodeDynamicLookupSurvivesEvictAndReprepare(t *testing.T) {
	store := newBlobStore(1<<20, 1<<20)
	root := newEROFSRoot(store)
	dir := t.TempDir()
	digestHex := strings.Repeat("d", 64)
	blobID := strings.Repeat("e", 64)
	bootBytes, _ := buildTestBootBytes(t, blobID, digestAlgoSha256, []byte("aaaa"), []byte("bbbb"), []byte("aaaa"), []byte("bbbb"))

	boot1 := filepath.Join(dir, "boot1.boot")
	if err := os.WriteFile(boot1, bootBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	img1, err := ParseRAFSv6Boot(boot1, digestHex, "ref", "h", "r")
	if err != nil {
		t.Fatal(err)
	}
	name := root.Register(img1)
	node := &erofsFileNode{root: root, store: store, name: name, ino: stableIno(name)}

	// 1. Initial read & getattr succeed.
	var attr fuse.AttrOut
	if errno := node.Getattr(context.Background(), nil, &attr); errno != 0 || attr.Size != img1.TotalSize {
		t.Fatalf("Getattr(live) = errno=%v size=%d", errno, attr.Size)
	}
	buf := make([]byte, 4)
	if _, errno := node.Read(context.Background(), nil, buf, 1024); errno != 0 {
		t.Fatalf("Read(live) errno = %v, want 0", errno)
	}

	// 2. Evict & close img1: the persistent FUSE node must report ENOENT (not EIO).
	root.Unregister(name)
	_ = img1.Close()
	if errno := node.Getattr(context.Background(), nil, &attr); errno != syscall.ENOENT {
		t.Fatalf("Getattr(evicted) = %v, want ENOENT", errno)
	}
	if _, _, errno := node.Open(context.Background(), 0); errno != syscall.ENOENT {
		t.Fatalf("Open(evicted) = %v, want ENOENT", errno)
	}
	if _, errno := node.Read(context.Background(), nil, buf, 1024); errno != syscall.ENOENT {
		t.Fatalf("Read(evicted) = %v, want ENOENT", errno)
	}

	// 3. Re-prepare the same digest with a new RAFSImage: the SAME persistent
	// erofsFileNode must read from img2 cleanly without touching closed img1.
	boot2 := filepath.Join(dir, "boot2.boot")
	if err := os.WriteFile(boot2, bootBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	img2, err := ParseRAFSv6Boot(boot2, digestHex, "ref", "h", "r")
	if err != nil {
		t.Fatal(err)
	}
	defer img2.Close()
	root.Register(img2)

	if errno := node.Getattr(context.Background(), nil, &attr); errno != 0 || attr.Size != img2.TotalSize {
		t.Fatalf("Getattr(re-registered) = errno=%v size=%d", errno, attr.Size)
	}
	if _, errno := node.Read(context.Background(), nil, buf, 1024); errno != 0 {
		t.Fatalf("Read(re-registered) errno = %v, want 0", errno)
	}

	// 4. Concurrent ReadBootAt + Close must be race-free.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var b [4]byte
			for j := 0; j < 20; j++ {
				_, _ = img2.ReadBootAt(b[:], 1024)
			}
		}()
	}
	_ = img2.Close()
	wg.Wait()
}

func TestInFlightPreparePinnedAgainstReconcile(t *testing.T) {
	imgData := newTestOCIImage(t)
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/" + imgData.repo + "/manifests/sha256:" + imgData.manifestHex:
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(imgData.manifestRaw)
			}
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.configRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.bootTarGz)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	imgData.host = strings.TrimPrefix(reg.URL, "http://")
	ref := imgData.host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), t.TempDir())

	prep, _, _, _, unpin, err := srv.ensurePrepared(context.Background(), ref, "")
	if err != nil {
		t.Fatalf("ensurePrepared: %v", err)
	}
	// Concurrent ReconcileImages(empty) must NOT evict the pinned in-flight prepare.
	if _, err := srv.ReconcileImages(context.Background(), &imageprovider.ReconcileImagesRequest{}); err != nil {
		t.Fatalf("ReconcileImages: %v", err)
	}
	srv.mu.RLock()
	stillPresent := srv.byKey[prep.cacheKey] == prep
	srv.mu.RUnlock()
	if !stillPresent {
		t.Fatal("ReconcileImages evicted an in-flight pinned prepare before lease registration")
	}
	var sb [4]byte
	if _, err := prep.rafs.ReadBootAt(sb[:], 1024); err != nil {
		t.Fatalf("pinned RAFSImage BootFile closed prematurely: %v", err)
	}
	// Once unpinned with 0 leases, the entry is cleaned up immediately so failed prepares do not leak.
	unpin()
	srv.mu.RLock()
	_, exists := srv.byKey[prep.cacheKey]
	srv.mu.RUnlock()
	if exists {
		t.Fatal("unpinned prepare with 0 leases was not cleaned up")
	}
}

func TestMultiImageChurnBoundedMemory(t *testing.T) {
	// Regression test for C9 4 GiB OOMKill under multi-image SWE-RL churn:
	// Churn 64 unique images with distinct compressed blobs through a tightly
	// bounded 1 MiB combined L1+L2 cache (8 KiB per shard so 4 KiB chunks are
	// cached and evicted), verifying strict cache byte caps, zero cap>len slice
	// slack, and bounded in-memory image metadata.
	const (
		maxCacheBytes   = 1 << 20 // 1 MiB combined across chunk + window caches
		numImages       = 64
		chunkPlainBytes = 4096
	)

	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	type syntheticImg struct {
		manifestRaw []byte
		manifestHex string
		configRaw   []byte
		configHex   string
		bootTarGz   []byte
		bootTarHex  string
		blobID      string
		blobBytes   []byte
		plain0      []byte
		plain1      []byte
	}
	images := make([]syntheticImg, numImages)
	manifestsByHex := make(map[string]syntheticImg, numImages)
	blobsByHex := make(map[string][]byte, numImages*3)

	for i := 0; i < numImages; i++ {
		// Deterministic pseudo-random incompressible-ish chunks so compressed sizes stay realistic.
		plain0 := make([]byte, chunkPlainBytes)
		plain1 := make([]byte, chunkPlainBytes)
		for j := range plain0 {
			plain0[j] = byte((i*31 + j*17 + (j >> 8)) & 0xff)
			plain1[j] = byte((i*53 + j*29 + (j >> 7)) & 0xff)
		}
		comp0 := enc.EncodeAll(plain0, nil)
		comp1 := enc.EncodeAll(plain1, nil)
		blobBytes := append(append([]byte(nil), comp0...), comp1...)
		blobSum := sha256.Sum256(blobBytes)
		blobID := hex.EncodeToString(blobSum[:])

		bootBytes, _ := buildTestBootBytes(t, blobID, digestAlgoSha256, comp0, comp1, plain0, plain1)
		bootTarGz := makeBootstrapTarGz(t, bootBytes)
		bootSum := sha256.Sum256(bootTarGz)
		bootHex := hex.EncodeToString(bootSum[:])

		configRaw := []byte(fmt.Sprintf(`{"config":{"Cmd":["/bin/sh","-c","echo %d"]}}`, i))
		cfgSum := sha256.Sum256(configRaw)
		cfgHex := hex.EncodeToString(cfgSum[:])

		mf := map[string]any{
			"config": map[string]any{"digest": "sha256:" + cfgHex},
			"layers": []map[string]any{{
				"mediaType":   "application/vnd.oci.image.layer.v1.tar+gzip",
				"digest":      "sha256:" + bootHex,
				"size":        len(bootTarGz),
				"annotations": map[string]string{"containerd.io/snapshot/nydus-bootstrap": "true"},
			}},
		}
		manifestRaw, _ := json.Marshal(mf)
		mSum := sha256.Sum256(manifestRaw)
		mHex := hex.EncodeToString(mSum[:])

		img := syntheticImg{
			manifestRaw: manifestRaw,
			manifestHex: mHex,
			configRaw:   configRaw,
			configHex:   cfgHex,
			bootTarGz:   bootTarGz,
			bootTarHex:  bootHex,
			blobID:      blobID,
			blobBytes:   blobBytes,
			plain0:      plain0,
			plain1:      plain1,
		}
		images[i] = img
		manifestsByHex[mHex] = img
		blobsByHex[cfgHex] = configRaw
		blobsByHex[bootHex] = bootTarGz
		blobsByHex[blobID] = blobBytes
	}

	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if idx := strings.Index(r.URL.Path, "/manifests/sha256:"); idx >= 0 {
			h := r.URL.Path[idx+len("/manifests/sha256:"):]
			if img, ok := manifestsByHex[h]; ok {
				w.Header().Set("Docker-Content-Digest", "sha256:"+h)
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write(img.manifestRaw)
				}
				return
			}
		}
		if idx := strings.Index(r.URL.Path, "/blobs/sha256:"); idx >= 0 {
			h := r.URL.Path[idx+len("/blobs/sha256:"):]
			if raw, ok := blobsByHex[h]; ok {
				if rng := r.Header.Get("Range"); rng != "" {
					start, end, _, err := parseByteRange(rng, 16<<20)
					if err != nil {
						w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
						return
					}
					if end >= uint64(len(raw)) {
						end = uint64(len(raw)) - 1
					}
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write(raw[start : end+1])
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(raw)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer reg.Close()
	host := strings.TrimPrefix(reg.URL, "http://")

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  4 << 20, // intentionally larger than MaxCacheBytes to test clamping
		WindowCacheBytes: 4 << 20,
		MaxCacheBytes:    maxCacheBytes,
		WindowSizeBytes:  16 * 1024,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), t.TempDir())

	// Keep a rolling window of 4 active leases while churning through all 64 images.
	const activeWindow = 4
	var activeLeases []string
	buf := make([]byte, chunkPlainBytes*2)
	for i, img := range images {
		leaseID := fmt.Sprintf("lease-%02d", i)
		ref := fmt.Sprintf("%s/swe/repo@sha256:%s", host, img.manifestHex)
		if _, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
			ImageRef: ref,
			LeaseId:  leaseID,
			Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
		}); err != nil {
			t.Fatalf("PrepareImage(%d): %v", i, err)
		}
		activeLeases = append(activeLeases, leaseID)

		rafs, ok := root.Get(imageScopeKey(host, "swe/repo", img.manifestHex) + ".erofs")
		if !ok {
			t.Fatalf("image %d missing from FUSE root", i)
		}
		// Read both chunks via BlobStore.ReadAt (simulating Firecracker guest page faults).
		n, err := store.ReadAt(context.Background(), rafs, buf, int64(rafs.Devices[0].VirtualStart))
		want := append(append([]byte(nil), img.plain0...), img.plain1...)
		if err != nil || n != len(want) || !bytes.Equal(buf[:n], want) {
			t.Fatalf("ReadAt(%d): n=%d err=%v match=%v", i, n, err, bytes.Equal(buf[:n], want))
		}
		if len(activeLeases) > activeWindow {
			oldLease := activeLeases[0]
			activeLeases = activeLeases[1:]
			if _, err := srv.ReleaseImage(context.Background(), &imageprovider.ReleaseImageRequest{LeaseId: oldLease}); err != nil {
				t.Fatalf("ReleaseImage(%s): %v", oldLease, err)
			}
		}

		if got := store.chunkCache.Bytes() + store.windowCache.Bytes(); got > maxCacheBytes {
			t.Fatalf("iter %d: combined cache bytes %d exceeded MaxCacheBytes %d", i, got, maxCacheBytes)
		}
	}
	if store.chunkCache.Len() == 0 {
		t.Fatal("expected chunkCache to store and evict chunks (Len() == 0)")
	}

	// Verify active images stayed bounded to activeWindow and cache stays strictly capped.
	srv.mu.RLock()
	liveImgs := len(srv.byKey)
	liveLeases := len(srv.leases)
	srv.mu.RUnlock()
	if liveImgs != activeWindow || liveLeases != activeWindow {
		t.Fatalf("live images=%d leases=%d, want %d", liveImgs, liveLeases, activeWindow)
	}
	if got := store.chunkCache.Bytes() + store.windowCache.Bytes(); got > maxCacheBytes {
		t.Fatalf("final combined cache bytes %d exceeded MaxCacheBytes %d", got, maxCacheBytes)
	}

	// Release remaining leases and confirm everything is reclaimed.
	for _, l := range activeLeases {
		if _, err := srv.ReleaseImage(context.Background(), &imageprovider.ReleaseImageRequest{LeaseId: l}); err != nil {
			t.Fatalf("ReleaseImage(%s): %v", l, err)
		}
	}
	if srv.TotalMetaBytes() != 0 {
		t.Fatalf("TotalMetaBytes after releasing all leases = %d, want 0", srv.TotalMetaBytes())
	}
	runtime.GC()

	// Verify computeMemoryBudget clamps a 4 GiB pod safely below OOM.
	const fourGiB = int64(4) << 30
	cBytes, wBytes, memLim := computeMemoryBudget(fourGiB, 2<<30, 2<<30, 0)
	if memLim != (fourGiB*65)/100 {
		t.Errorf("goMemLimit = %d, want %d", memLim, (fourGiB*65)/100)
	}
	if cBytes+wBytes > (fourGiB*40)/100 {
		t.Errorf("combined cache %d exceeds 40%% of 4 GiB (%d)", cBytes+wBytes, (fourGiB*40)/100)
	}
	// Verify cgroup memory limit parsing, including privileged host-root /proc/self/cgroup resolution.
	cgDir := t.TempDir()
	v2 := filepath.Join(cgDir, "memory.max")
	if err := os.WriteFile(v2, []byte("4294967296\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := parseCgroupMemoryLimitFiles(v2, filepath.Join(cgDir, "missing")); got != fourGiB {
		t.Errorf("parseCgroupMemoryLimitFiles(v2) = %d, want %d", got, fourGiB)
	}
	if err := os.WriteFile(v2, []byte("max\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := parseCgroupMemoryLimitFiles(v2, filepath.Join(cgDir, "missing")); got != 0 {
		t.Errorf("parseCgroupMemoryLimitFiles(max) = %d, want 0", got)
	}

	// Privileged pod scenario: /sys/fs/cgroup/memory.max does not exist,
	// /kubepods.slice has node-wide 184 GiB limit, and container scope has 4 GiB limit.
	hostCG := t.TempDir()
	scopeRel := "kubepods.slice/kubepods-burstable.slice/pod123.slice/cri-containerd-abc.scope"
	scopeDir := filepath.Join(hostCG, scopeRel)
	if err := os.MkdirAll(scopeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hostCG, "kubepods.slice", "memory.max"), []byte("184236105728\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scopeDir, "memory.max"), []byte("4294967296\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	procCG := filepath.Join(t.TempDir(), "cgroup")
	if err := os.WriteFile(procCG, []byte("0::/"+scopeRel+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := detectCgroupMemoryLimitFrom(procCG, hostCG); got != fourGiB {
		t.Errorf("detectCgroupMemoryLimitFrom(privileged leaf 4GiB) = %d, want %d", got, fourGiB)
	}
	// Pod-level limit fallback when leaf scope is "max".
	if err := os.WriteFile(filepath.Join(scopeDir, "memory.max"), []byte("max\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(scopeDir), "memory.max"), []byte("2147483648\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := detectCgroupMemoryLimitFrom(procCG, hostCG); got != 2<<30 {
		t.Errorf("detectCgroupMemoryLimitFrom(pod slice 2GiB) = %d, want %d", got, int64(2<<30))
	}
}

func TestPrepareImageScopedByHostAndRepo(t *testing.T) {
	imgA := newTestOCIImage(t)
	regA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-a" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v2/tenant-a/app/manifests/sha256:" + imgA.manifestHex:
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgA.manifestHex)
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(imgA.manifestRaw)
			}
		case "/v2/tenant-a/app/blobs/sha256:" + imgA.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgA.configRaw)
		case "/v2/tenant-a/app/blobs/sha256:" + imgA.bootTarHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgA.bootTarGz)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer regA.Close()

	// Registry B returns 200 OK to HEAD for the same manifest digest, but fails GET (simulating a spoofed registry).
	regB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer regB.Close()

	hostA := strings.TrimPrefix(regA.URL, "http://")
	hostB := strings.TrimPrefix(regB.URL, "http://")

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), t.TempDir())

	refA := hostA + "/tenant-a/app@sha256:" + imgA.manifestHex
	respA, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
		ImageRef: refA,
		LeaseId:  "lease-a",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
		Auth:     &imageprovider.RegistryAuth{RegistryToken: "tok-a"},
	})
	if err != nil {
		t.Fatalf("PrepareImage(regA): %v", err)
	}
	wantKeyA := imageScopeKey(hostA, "tenant-a/app", imgA.manifestHex)
	if !strings.HasSuffix(respA.GetErofsLayers().GetLayers()[0].GetPath(), "/"+wantKeyA+".erofs") {
		t.Fatalf("unexpected EROFS path %q, want suffix /%s.erofs", respA.GetErofsLayers().GetLayers()[0].GetPath(), wantKeyA)
	}

	// Same digest on regB must NOT hit regA's s.byKey or disk cache entry.
	refB := hostB + "/tenant-b/app@sha256:" + imgA.manifestHex
	if _, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
		ImageRef: refB,
		LeaseId:  "lease-b",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
		Auth:     &imageprovider.RegistryAuth{RegistryToken: "tok-b"},
	}); err == nil {
		t.Fatal("PrepareImage(regB) unexpectedly reused regA's cached image for the same digest")
	}

	// Lease credentials for regA must not be returned for regB's scope key.
	keyB := imageScopeKey(hostB, "tenant-b/app", imgA.manifestHex)
	if got := store.auth.AuthHeaderForDigest(context.Background(), keyB, hostA, false); got != "" {
		t.Fatalf("regB scopeKey received regA credentials %q", got)
	}
}

func TestReconcileImagesConcurrentPrepareNoRace(t *testing.T) {
	imgData := newTestOCIImage(t)
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/" + imgData.repo + "/manifests/sha256:" + imgData.manifestHex:
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(imgData.manifestRaw)
			}
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.configRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.bootTarGz)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	imgData.host = strings.TrimPrefix(reg.URL, "http://")
	ref := imgData.host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), t.TempDir())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			lid := fmt.Sprintf("lease-%d", i%4)
			_, _ = srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
				ImageRef: ref,
				LeaseId:  lid,
				Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
			})
			_, _ = srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: lid})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			_, _ = srv.ReconcileImages(ctx, &imageprovider.ReconcileImagesRequest{
				ActiveLeases: []*imageprovider.ActiveLease{
					{
						LeaseId:     "lease-0",
						ImageRef:    ref,
						ImageDigest: "sha256:" + imgData.manifestHex,
						Form:        imageprovider.LayerForm_LAYER_FORM_EROFS,
					},
				},
			})
		}
	}()
	wg.Wait()
}

func TestBootDiskCacheLRUHitOnRePrepare(t *testing.T) {
	imgData := newTestOCIImage(t)
	var bootTarGets atomic.Int64
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/" + imgData.repo + "/manifests/sha256:" + imgData.manifestHex:
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(imgData.manifestRaw)
			}
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.configRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
			bootTarGets.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.bootTarGz)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	imgData.host = strings.TrimPrefix(reg.URL, "http://")
	ref := imgData.host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	cacheDir := t.TempDir()
	srv := newNydusEROFSServer(store, root, t.TempDir(), cacheDir)
	srv.maxBootDiskBytes = 10 << 20

	ctx := context.Background()
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "lease-1",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatalf("PrepareImage(1): %v", err)
	}
	if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: "lease-1"}); err != nil {
		t.Fatalf("ReleaseImage(1): %v", err)
	}
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "lease-2",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatalf("PrepareImage(2): %v", err)
	}

	if got := bootTarGets.Load(); got != 1 {
		t.Fatalf("boot tar fetched %d times, want 1 (second prepare should hit disk LRU)", got)
	}
	if got := srv.bootCacheHits.Load(); got != 1 {
		t.Fatalf("bootCacheHits = %d, want 1", got)
	}
}

func TestBootDiskCacheZeroImmediateDelete(t *testing.T) {
	imgData := newTestOCIImage(t)
	var bootTarGets atomic.Int64
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/" + imgData.repo + "/manifests/sha256:" + imgData.manifestHex:
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(imgData.manifestRaw)
			}
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.configRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
			bootTarGets.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.bootTarGz)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	imgData.host = strings.TrimPrefix(reg.URL, "http://")
	ref := imgData.host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), t.TempDir())

	ctx := context.Background()
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "lease-1",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatalf("PrepareImage(1): %v", err)
	}
	if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: "lease-1"}); err != nil {
		t.Fatalf("ReleaseImage(1): %v", err)
	}
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "lease-2",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatalf("PrepareImage(2): %v", err)
	}

	if got := bootTarGets.Load(); got != 2 {
		t.Fatalf("boot tar fetched %d times with maxBootDiskBytes=0, want 2", got)
	}
	if got := srv.bootCacheHits.Load(); got != 0 {
		t.Fatalf("bootCacheHits = %d with maxBootDiskBytes=0, want 0", got)
	}
}

func TestBootDiskCacheLRUEvictionByMtime(t *testing.T) {
	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	cacheDir := t.TempDir()
	srv := newNydusEROFSServer(store, root, t.TempDir(), cacheDir)
	bootsDir := filepath.Join(cacheDir, "boots")
	if err := os.MkdirAll(bootsDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	kActive := strings.Repeat("a", 64)
	kOld := strings.Repeat("b", 64)
	kNew := strings.Repeat("c", 64)
	kOrphan := strings.Repeat("d", 64)
	now := time.Now()
	writePair := func(k string, payloadSize int, ts time.Time) {
		bp := filepath.Join(bootsDir, k+".boot")
		cp := filepath.Join(bootsDir, k+".config.json")
		if err := os.WriteFile(bp, bytes.Repeat([]byte("x"), payloadSize), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cp, []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(bp, ts, ts)
		_ = os.Chtimes(cp, ts, ts)
	}

	// kActive is larger than maxBytes (1500), verifying maxBytes caps ONLY unleased bytes.
	writePair(kActive, 5000, now.Add(-4*time.Minute))
	writePair(kOld, 1000, now.Add(-2*time.Minute))
	writePair(kNew, 1000, now.Add(-1*time.Minute))
	// Incomplete orphan single file (no .config.json) should be removed before valid pairs.
	orphanBoot := filepath.Join(bootsDir, kOrphan+".boot")
	if err := os.WriteFile(orphanBoot, bytes.Repeat([]byte("z"), 400), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(orphanBoot, now, now)

	srv.mu.Lock()
	srv.digestRefCount[kActive] = 1
	srv.mu.Unlock()
	srv.pruneBootCacheDiskWithIntent(1500, nil)

	if _, err := os.Stat(filepath.Join(bootsDir, kActive+".boot")); err != nil {
		t.Fatalf("active key was unexpectedly evicted: %v", err)
	}
	if _, err := os.Stat(orphanBoot); !os.IsNotExist(err) {
		t.Fatalf("orphan single file should be evicted, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(bootsDir, kOld+".boot")); !os.IsNotExist(err) {
		t.Fatalf("oldest unleased key should be evicted, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(bootsDir, kNew+".boot")); err != nil {
		t.Fatalf("newest unleased key was unexpectedly evicted: %v", err)
	}
}

func TestAccessVerifyTTLCacheAndTenantIsolation(t *testing.T) {
	imgData := newTestOCIImage(t)
	var manifestHeads atomic.Int64
	var manifestGets atomic.Int64
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/"+imgData.repo+"/manifests/sha256:"+imgData.manifestHex {
			if r.Method == http.MethodHead {
				manifestHeads.Add(1)
			} else if r.Method == http.MethodGet {
				manifestGets.Add(1)
			}
		}
		auth := r.Header.Get("Authorization")
		if auth != "Bearer tenant-a-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/v2/" + imgData.repo + "/manifests/sha256:" + imgData.manifestHex:
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(imgData.manifestRaw)
			}
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.configRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.bootTarGz)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	imgData.host = strings.TrimPrefix(reg.URL, "http://")
	ref := imgData.host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), t.TempDir())
	srv.maxBootDiskBytes = 10 << 20
	srv.accessVerifyTTL = 5 * time.Minute

	ctx := context.Background()
	authA := &imageprovider.RegistryAuth{RegistryToken: "tenant-a-token"}
	authB := &imageprovider.RegistryAuth{RegistryToken: "tenant-b-token"}

	// Tenant A prepares, releases, and re-prepares 3x: manifest GET records access, subsequent prepares hit disk + TTL cache with 0 HEADs.
	for i := 0; i < 3; i++ {
		lid := fmt.Sprintf("lease-a-%d", i)
		if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
			ImageRef: ref, LeaseId: lid, Form: imageprovider.LayerForm_LAYER_FORM_EROFS, Auth: authA,
		}); err != nil {
			t.Fatalf("PrepareImage(tenant A #%d): %v", i, err)
		}
		if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: lid}); err != nil {
			t.Fatalf("ReleaseImage(tenant A #%d): %v", i, err)
		}
	}
	if got := manifestGets.Load(); got != 1 {
		t.Fatalf("manifestGets for repeated tenant A = %d, want 1", got)
	}
	if got := srv.bootCacheHits.Load(); got != 2 {
		t.Fatalf("bootCacheHits for repeated tenant A = %d, want 2", got)
	}
	if got := manifestHeads.Load(); got != 0 {
		t.Fatalf("manifestHeads for repeated tenant A = %d, want 0 (should hit accessVerifyCache)", got)
	}

	// Tenant B with a different token MUST NOT inherit tenant A's cached verification.
	_, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref, LeaseId: "lease-b", Form: imageprovider.LayerForm_LAYER_FORM_EROFS, Auth: authB,
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("PrepareImage(tenant B) err = %v, want PermissionDenied", err)
	}
	if got := manifestHeads.Load(); got != 1 {
		t.Fatalf("manifestHeads after tenant B = %d, want 1", got)
	}

	// Missing auth must also be rejected with a fresh HEAD check.
	_, err = srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref, LeaseId: "lease-anon", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("PrepareImage(anonymous) err = %v, want PermissionDenied", err)
	}
	if got := manifestHeads.Load(); got != 2 {
		t.Fatalf("manifestHeads after anonymous = %d, want 2", got)
	}
}

func TestAccessVerifyTTLExpiryAndRevocation(t *testing.T) {
	imgData := newTestOCIImage(t)
	var tokenRevoked atomic.Bool
	var manifestHeads atomic.Int64
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/"+imgData.repo+"/manifests/sha256:"+imgData.manifestHex && r.Method == http.MethodHead {
			manifestHeads.Add(1)
		}
		if r.Header.Get("Authorization") != "Bearer tok-a" || tokenRevoked.Load() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/v2/" + imgData.repo + "/manifests/sha256:" + imgData.manifestHex:
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(imgData.manifestRaw)
			}
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.configRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.bootTarGz)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	imgData.host = strings.TrimPrefix(reg.URL, "http://")
	ref := imgData.host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), t.TempDir())
	var clockMu sync.Mutex
	now := time.Unix(1_700_000_000, 0)
	srv.accessVerifyCache = newTTLSetCacheWithClock(maxAccessVerifyEntries, func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})
	srv.maxBootDiskBytes = 10 << 20
	srv.accessVerifyTTL = 40 * time.Millisecond

	ctx := context.Background()
	authA := &imageprovider.RegistryAuth{RegistryToken: "tok-a"}
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref, LeaseId: "lease-1", Form: imageprovider.LayerForm_LAYER_FORM_EROFS, Auth: authA,
	}); err != nil {
		t.Fatalf("PrepareImage(1): %v", err)
	}
	if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: "lease-1"}); err != nil {
		t.Fatalf("ReleaseImage(1): %v", err)
	}

	// Revoke token and advance fake clock past accessVerifyTTL without sleeping.
	tokenRevoked.Store(true)
	clockMu.Lock()
	now = now.Add(60 * time.Millisecond)
	clockMu.Unlock()

	_, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref, LeaseId: "lease-2", Form: imageprovider.LayerForm_LAYER_FORM_EROFS, Auth: authA,
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("PrepareImage after TTL expiry + revocation: err = %v, want PermissionDenied", err)
	}
	if got := manifestHeads.Load(); got != 1 {
		t.Fatalf("manifestHeads after TTL expiry = %d, want 1", got)
	}
}

func TestAccessVerifyTTLCachedLeaseDoesNotPoisonColdWindowReads(t *testing.T) {
	imgData := newTestOCIImage(t)
	blobID := strings.Repeat("d", 64)
	blobPayload := bytes.Repeat([]byte("A"), 4096)

	var tokARevoked atomic.Bool
	var tokBRevoked atomic.Bool
	var manifestHeads atomic.Int64
	var blobReqsMu sync.Mutex
	var blobAuths []string

	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		allowed := (auth == "Bearer tok-a" && !tokARevoked.Load()) || (auth == "Bearer tok-b" && !tokBRevoked.Load())
		if r.URL.Path == "/v2/"+imgData.repo+"/manifests/sha256:"+imgData.manifestHex {
			if r.Method == http.MethodHead {
				manifestHeads.Add(1)
			}
			if !allowed {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(imgData.manifestRaw)
			}
			return
		}
		switch r.URL.Path {
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
			if !allowed {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.configRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
			if !allowed {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.bootTarGz)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + blobID:
			blobReqsMu.Lock()
			blobAuths = append(blobAuths, auth)
			blobReqsMu.Unlock()
			if !allowed {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(blobPayload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	imgData.host = strings.TrimPrefix(reg.URL, "http://")
	ref := imgData.host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex
	scopeKey := imageScopeKey(imgData.host, imgData.repo, imgData.manifestHex)

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		WindowSizeBytes:  4096,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), t.TempDir())
	srv.maxBootDiskBytes = 10 << 20
	srv.accessVerifyTTL = 5 * time.Minute

	ctx := context.Background()
	authA := &imageprovider.RegistryAuth{RegistryToken: "tok-a"}
	authB := &imageprovider.RegistryAuth{RegistryToken: "tok-b"}

	// 1. Seed accessVerifyCache for tok-a, then release lease-a1.
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref, LeaseId: "lease-a1", Form: imageprovider.LayerForm_LAYER_FORM_EROFS, Auth: authA,
	}); err != nil {
		t.Fatalf("PrepareImage(lease-a1): %v", err)
	}
	if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: "lease-a1"}); err != nil {
		t.Fatalf("ReleaseImage(lease-a1): %v", err)
	}

	// 2. Healthy actor B prepares with upstream-verified tok-b.
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref, LeaseId: "lease-b1", Form: imageprovider.LayerForm_LAYER_FORM_EROFS, Auth: authB,
	}); err != nil {
		t.Fatalf("PrepareImage(lease-b1): %v", err)
	}

	// 3. Revoke tok-a while still inside accessVerifyTTL; lease-a2 hits TTL cache.
	tokARevoked.Store(true)
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref, LeaseId: "lease-a2", Form: imageprovider.LayerForm_LAYER_FORM_EROFS, Auth: authA,
	}); err != nil {
		t.Fatalf("PrepareImage(lease-a2 via TTL cache): %v", err)
	}

	// Subcase (i): TTL-cached lease-a2 MUST NOT outrank upstream-verified lease-b1.
	if got := store.auth.AuthHeaderForDigest(ctx, scopeKey, imgData.host, false); got != "Bearer tok-b" {
		t.Fatalf("AuthHeaderForDigest = %q, want %q (TTL-cached lease must not outrank verified lease)", got, "Bearer tok-b")
	}
	win, err := store.fetchWindow(ctx, scopeKey, imgData.host, imgData.repo, blobID, uint64(len(blobPayload)), 0)
	if err != nil {
		t.Fatalf("fetchWindow(subcase i) failed: %v", err)
	}
	if !bytes.Equal(win, blobPayload) {
		t.Fatalf("fetchWindow(subcase i) payload mismatch")
	}
	blobReqsMu.Lock()
	gotAuths := append([]string(nil), blobAuths...)
	blobAuths = nil
	blobReqsMu.Unlock()
	if len(gotAuths) != 1 || gotAuths[0] != "Bearer tok-b" {
		t.Fatalf("blob auths (subcase i) = %v, want [Bearer tok-b]", gotAuths)
	}

	// Subcase (ii): Suppose tok-a WAS upstream-verified more recently than tok-b (so it is tried first)
	// and then gets revoked before a cold window read. fetchWindow MUST fall back to lease-b1's tok-b,
	// succeed, AND evict tok-a's entry from accessVerifyCache so future PrepareImage re-verifies upstream.
	store.windowCache = newShardedLRU(1 << 20)
	store.auth.SetLeaseAuthVerified("lease-a2", scopeKey, imgData.host, authA, true, srv.accessVerifyKey(imgData.host, imgData.repo, "sha256:"+imgData.manifestHex, "Bearer tok-a"))

	win, err = store.fetchWindow(ctx, scopeKey, imgData.host, imgData.repo, blobID, uint64(len(blobPayload)), 0)
	if err != nil {
		t.Fatalf("fetchWindow(subcase ii fallback) failed: %v", err)
	}
	if !bytes.Equal(win, blobPayload) {
		t.Fatalf("fetchWindow(subcase ii) payload mismatch")
	}
	blobReqsMu.Lock()
	gotAuths = append([]string(nil), blobAuths...)
	blobAuths = nil
	blobReqsMu.Unlock()
	if len(gotAuths) != 2 || gotAuths[0] != "Bearer tok-a" || gotAuths[1] != "Bearer tok-b" {
		t.Fatalf("blob auths (subcase ii) = %v, want [Bearer tok-a Bearer tok-b]", gotAuths)
	}
	// Verify tok-a was demoted below tok-b AND evicted from accessVerifyCache.
	if got := store.auth.AuthHeaderForDigest(ctx, scopeKey, imgData.host, false); got != "Bearer tok-b" {
		t.Fatalf("AuthHeaderForDigest after 401 demotion = %q, want %q", got, "Bearer tok-b")
	}
	headsBefore := manifestHeads.Load()
	_, err = srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref, LeaseId: "lease-a3", Form: imageprovider.LayerForm_LAYER_FORM_EROFS, Auth: authA,
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("PrepareImage(lease-a3 after eviction) err = %v, want PermissionDenied", err)
	}
	if manifestHeads.Load() != headsBefore+1 {
		t.Fatalf("expected fresh upstream HEAD after TTL cache eviction, heads=%d want %d", manifestHeads.Load(), headsBefore+1)
	}

	// Subcase (iii): If ALL active leases for this digest have revoked credentials, fetchWindow tries
	// each distinct credential once and returns the auth error cleanly without spinning or leaking
	// credentials from other digests/hosts.
	tokBRevoked.Store(true)
	otherScopeKey := imageScopeKey(imgData.host, imgData.repo, strings.Repeat("e", 64))
	store.auth.SetLeaseAuth("lease-other-digest", otherScopeKey, imgData.host, &imageprovider.RegistryAuth{RegistryToken: "tok-other"})
	store.auth.SetLeaseAuth("lease-other-host", scopeKey, "other-registry.example.com", &imageprovider.RegistryAuth{RegistryToken: "tok-other-host"})
	store.windowCache = newShardedLRU(1 << 20)
	_, err = store.fetchWindow(ctx, scopeKey, imgData.host, imgData.repo, blobID, uint64(len(blobPayload)), 0)
	if err == nil || !strings.Contains(err.Error(), "status 401") {
		t.Fatalf("fetchWindow(subcase iii all revoked) err = %v, want status 401 error", err)
	}
	blobReqsMu.Lock()
	gotAuths = append([]string(nil), blobAuths...)
	blobReqsMu.Unlock()
	if len(gotAuths) != 2 || gotAuths[0] != "Bearer tok-b" || gotAuths[1] != "Bearer tok-a" {
		t.Fatalf("blob auths (subcase iii) = %v, want [Bearer tok-b Bearer tok-a] (bounded once per distinct cred, no cross-digest/host leak)", gotAuths)
	}
}

func TestRefreshLeaseAuthUnchangedPreservesState(t *testing.T) {
	am := newAuthManager(http.DefaultClient, false)
	d := strings.Repeat("a", 64)
	host := "us-central1-docker.pkg.dev"
	authA := &imageprovider.RegistryAuth{RegistryToken: "tok-a", ServerAddress: host}

	am.SetLeaseAuthVerified("lease-1", d, host, authA, false, "vk-a")
	am.mu.RLock()
	before := am.leaseHeaders["lease-1"]
	am.mu.RUnlock()

	// Unchanged RefreshLeaseAuth must preserve updatedAt, verified, rejected, and verifyKey.
	if !am.RefreshLeaseAuth("lease-1", authA, "vk-a") {
		t.Fatalf("RefreshLeaseAuth(unchanged) = false, want true")
	}
	am.mu.RLock()
	after := am.leaseHeaders["lease-1"]
	am.mu.RUnlock()
	if after != before {
		t.Fatalf("unchanged RefreshLeaseAuth mutated leaseAuth: got %+v, want %+v", after, before)
	}

	// Mark rejected, then run unchanged RefreshLeaseAuth again: rejected & verifyKey must stay intact.
	am.MarkAuthRejected(d, host, "Bearer tok-a")
	am.mu.RLock()
	rejBefore := am.leaseHeaders["lease-1"]
	am.mu.RUnlock()
	if !rejBefore.rejected || rejBefore.verified || rejBefore.verifyKey != "vk-a" {
		t.Fatalf("unexpected state after MarkAuthRejected: %+v", rejBefore)
	}
	if !am.RefreshLeaseAuth("lease-1", authA, "vk-a") {
		t.Fatalf("RefreshLeaseAuth(unchanged rejected) = false, want true")
	}
	am.mu.RLock()
	rejAfter := am.leaseHeaders["lease-1"]
	am.mu.RUnlock()
	if rejAfter != rejBefore {
		t.Fatalf("unchanged RefreshLeaseAuth cleared rejected/verifyKey: got %+v, want %+v", rejAfter, rejBefore)
	}

	// Actual token rotation must reset verified=true, rejected=false, store new verifyKey, and bump updatedAt.
	authRotated := &imageprovider.RegistryAuth{RegistryToken: "tok-rotated", ServerAddress: host}
	if !am.RefreshLeaseAuth("lease-1", authRotated, "vk-rotated") {
		t.Fatalf("RefreshLeaseAuth(rotated) = false, want true")
	}
	am.mu.RLock()
	rot := am.leaseHeaders["lease-1"]
	am.mu.RUnlock()
	if rot.header != "Bearer tok-rotated" || !rot.verified || rot.rejected || rot.verifyKey != "vk-rotated" || rot.updatedAt <= rejAfter.updatedAt {
		t.Fatalf("rotated RefreshLeaseAuth state = %+v, want verified=true rejected=false verifyKey=\"vk-rotated\" updatedAt>%d", rot, rejAfter.updatedAt)
	}
}

func TestExplicitAuthOrderingThreeTiers(t *testing.T) {
	am := newAuthManager(http.DefaultClient, false)
	d := strings.Repeat("b", 64)
	host := "us-central1-docker.pkg.dev"

	// Oldest: upstream-verified.
	am.SetLeaseAuthVerified("lease-ver", d, host, &imageprovider.RegistryAuth{RegistryToken: "tok-verified"}, true, "")
	// Middle: TTL-cached (older than rejected).
	am.SetLeaseAuthVerified("lease-cached", d, host, &imageprovider.RegistryAuth{RegistryToken: "tok-cached"}, false, "vk-cached")
	// Newest: initially verified, then rejected on 401/403.
	am.SetLeaseAuthVerified("lease-rej", d, host, &imageprovider.RegistryAuth{RegistryToken: "tok-rejected"}, true, "vk-rej")
	am.MarkAuthRejected(d, host, "Bearer tok-rejected")

	got := am.ExplicitAuthHeadersForDigest(d, host)
	want := []string{"Bearer tok-verified", "Bearer tok-cached", "Bearer tok-rejected"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("ExplicitAuthHeadersForDigest = %v, want %v (verified > TTL-cached > rejected)", got, want)
	}
}

func TestAmbientLeaseRejectionAndFallbackIsolation(t *testing.T) {
	imgData := newTestOCIImage(t)
	blobID := strings.Repeat("c", 64)
	blobPayload := bytes.Repeat([]byte("B"), 4096)

	var anonAllowed atomic.Bool
	var manifestHeads atomic.Int64
	var blobReqsMu sync.Mutex
	var blobAuths []string

	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if r.URL.Path == "/v2/"+imgData.repo+"/manifests/sha256:"+imgData.manifestHex {
			if r.Method == http.MethodHead {
				manifestHeads.Add(1)
			}
			if auth == "" && !anonAllowed.Load() {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(imgData.manifestRaw)
			}
			return
		}
		switch r.URL.Path {
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.configRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.bootTarGz)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + blobID:
			blobReqsMu.Lock()
			blobAuths = append(blobAuths, auth)
			blobReqsMu.Unlock()
			if auth == "" && anonAllowed.Load() {
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(blobPayload)
				return
			}
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	imgData.host = strings.TrimPrefix(reg.URL, "http://")
	ref := imgData.host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex
	scopeKey := imageScopeKey(imgData.host, imgData.repo, imgData.manifestHex)

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		WindowSizeBytes:  4096,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), t.TempDir())
	srv.maxBootDiskBytes = 10 << 20
	srv.accessVerifyTTL = 5 * time.Minute

	ctx := context.Background()
	anonAllowed.Store(true)

	// (a) Anonymous lease (header == "") seeds accessVerifyCache; on 403 blob read, MarkAuthRejected("", ...)
	// must evict its TTL cache entry so subsequent PrepareImage re-verifies upstream and fails.
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref, LeaseId: "lease-anon", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatalf("PrepareImage(lease-anon): %v", err)
	}
	anonAllowed.Store(false)
	_, err := store.fetchWindow(ctx, scopeKey, imgData.host, imgData.repo, blobID, uint64(len(blobPayload)), 0)
	if err == nil || !strings.Contains(err.Error(), "status 403") {
		t.Fatalf("fetchWindow(anon 403) err = %v, want status 403", err)
	}
	headsBefore := manifestHeads.Load()
	_, err = srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref, LeaseId: "lease-anon-2", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("PrepareImage(lease-anon-2 after eviction) err = %v, want PermissionDenied", err)
	}
	if manifestHeads.Load() != headsBefore+1 {
		t.Fatalf("expected fresh upstream HEAD after anon TTL eviction, heads=%d want %d", manifestHeads.Load(), headsBefore+1)
	}

	// (b) Revoked explicit lease + valid anonymous lease on the same (digest, host):
	// fetchWindow tries explicit first (403), then falls back to anonymous because HasAmbientLeaseForDigest is true.
	anonAllowed.Store(true)
	store.auth.SetLeaseAuthVerified("lease-explicit-bad", scopeKey, imgData.host, &imageprovider.RegistryAuth{RegistryToken: "revoked-tok"}, true, "")
	blobReqsMu.Lock()
	blobAuths = nil
	blobReqsMu.Unlock()
	win, err := store.fetchWindow(ctx, scopeKey, imgData.host, imgData.repo, blobID, uint64(len(blobPayload)), 0)
	if err != nil {
		t.Fatalf("fetchWindow(revoked explicit + valid anon fallback) err = %v, want nil", err)
	}
	if !bytes.Equal(win, blobPayload) {
		t.Fatalf("fetchWindow payload mismatch")
	}
	blobReqsMu.Lock()
	gotAuths := append([]string(nil), blobAuths...)
	blobAuths = nil
	blobReqsMu.Unlock()
	if len(gotAuths) != 2 || gotAuths[0] != "Bearer revoked-tok" || gotAuths[1] != "" {
		t.Fatalf("blob auths (explicit->anon fallback) = %q, want [Bearer revoked-tok \"\"]", gotAuths)
	}

	// (c) Explicit-only digest (delete lease-anon): even though anonAllowed=true (or ambient GCE enabled),
	// fetchWindow MUST NOT fall back to anonymous/ambient when no active lease has header == "".
	store.auth.DeleteLeaseAuth("lease-anon")
	store.windowCache = newShardedLRU(1 << 20)
	_, err = store.fetchWindow(ctx, scopeKey, imgData.host, imgData.repo, blobID, uint64(len(blobPayload)), 0)
	if err == nil || !strings.Contains(err.Error(), "status 403") {
		t.Fatalf("fetchWindow(explicit-only must not fallback) err = %v, want status 403", err)
	}
	blobReqsMu.Lock()
	gotAuths = append([]string(nil), blobAuths...)
	blobReqsMu.Unlock()
	if len(gotAuths) != 1 || gotAuths[0] != "Bearer revoked-tok" {
		t.Fatalf("blob auths (explicit-only) = %q, want [Bearer revoked-tok] (must not attempt ambient fallback)", gotAuths)
	}
}

func TestFetchWindowPicksUpRotatedCredentialMidRetry(t *testing.T) {
	blobID := strings.Repeat("f", 64)
	blobPayload := bytes.Repeat([]byte("R"), 4096)
	scopeKey := strings.Repeat("1", 64)

	var store *BlobStore
	var reqMu sync.Mutex
	var seenAuths []string
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		reqMu.Lock()
		seenAuths = append(seenAuths, auth)
		reqMu.Unlock()
		if auth == "Bearer tok-old" {
			// Simulate RefreshAuth rotating the lease token mid-flight while 401 is returned.
			store.auth.RefreshLeaseAuth("lease-rot", &imageprovider.RegistryAuth{RegistryToken: "tok-rotated"}, "")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if auth == "Bearer tok-rotated" {
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(blobPayload)
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer reg.Close()
	host := strings.TrimPrefix(reg.URL, "http://")

	store = newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		WindowSizeBytes:  4096,
		UpstreamScheme:   "http",
	})
	store.auth.SetLeaseAuth("lease-rot", scopeKey, host, &imageprovider.RegistryAuth{RegistryToken: "tok-old"})

	win, err := store.fetchWindow(context.Background(), scopeKey, host, "org/repo", blobID, uint64(len(blobPayload)), 0)
	if err != nil {
		t.Fatalf("fetchWindow(rotated mid-retry) failed: %v", err)
	}
	if !bytes.Equal(win, blobPayload) {
		t.Fatalf("payload mismatch")
	}
	reqMu.Lock()
	got := append([]string(nil), seenAuths...)
	reqMu.Unlock()
	if len(got) != 2 || got[0] != "Bearer tok-old" || got[1] != "Bearer tok-rotated" {
		t.Fatalf("seenAuths = %v, want [Bearer tok-old Bearer tok-rotated]", got)
	}
}

func TestTagRefRejectEvictsDigestAccessVerifyCacheAnd403Fallback(t *testing.T) {
	imgData := newTestOCIImage(t)
	blobID := strings.Repeat("e", 64)
	blobPayload := bytes.Repeat([]byte("T"), 4096)

	var tokARevoked atomic.Bool
	var manifestHeads atomic.Int64
	var blobMu sync.Mutex
	var blobAuths []string

	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		allowed := (auth == "Bearer tok-a" && !tokARevoked.Load()) || auth == "Bearer tok-b"
		if r.URL.Path == "/v2/"+imgData.repo+"/manifests/sha256:"+imgData.manifestHex || r.URL.Path == "/v2/"+imgData.repo+"/manifests/v1" {
			if r.Method == http.MethodHead {
				manifestHeads.Add(1)
			}
			if !allowed {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(imgData.manifestRaw)
			}
			return
		}
		switch r.URL.Path {
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.configRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.bootTarGz)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + blobID:
			blobMu.Lock()
			blobAuths = append(blobAuths, auth)
			blobMu.Unlock()
			if !allowed {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(blobPayload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	imgData.host = strings.TrimPrefix(reg.URL, "http://")
	digestRef := imgData.host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex
	tagRef := imgData.host + "/" + imgData.repo + ":v1"
	scopeKey := imageScopeKey(imgData.host, imgData.repo, imgData.manifestHex)

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		WindowSizeBytes:  4096,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), t.TempDir())
	srv.maxBootDiskBytes = 10 << 20
	srv.accessVerifyTTL = 5 * time.Minute

	ctx := context.Background()
	authA := &imageprovider.RegistryAuth{RegistryToken: "tok-a"}
	authB := &imageprovider.RegistryAuth{RegistryToken: "tok-b"}

	// 1. Seed accessVerifyCache for digestRef with tok-a, then release.
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: digestRef, LeaseId: "lease-digest-a", Form: imageprovider.LayerForm_LAYER_FORM_EROFS, Auth: authA,
	}); err != nil {
		t.Fatalf("PrepareImage(digestRef): %v", err)
	}
	if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: "lease-digest-a"}); err != nil {
		t.Fatalf("ReleaseImage(lease-digest-a): %v", err)
	}

	// 2. Prepare healthy tok-b lease, then prepare tag-ref lease with tok-a (newest verified).
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: digestRef, LeaseId: "lease-b", Form: imageprovider.LayerForm_LAYER_FORM_EROFS, Auth: authB,
	}); err != nil {
		t.Fatalf("PrepareImage(lease-b): %v", err)
	}
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: tagRef, LeaseId: "lease-tag-a", Form: imageprovider.LayerForm_LAYER_FORM_EROFS, Auth: authA,
	}); err != nil {
		t.Fatalf("PrepareImage(tagRef): %v", err)
	}

	// 3. Revoke tok-a: cold window read tries tok-a first -> 403 Forbidden -> falls back to tok-b,
	// succeeds, AND evicts the digestRef entry from accessVerifyCache via tag-ref lease's verifyKey.
	tokARevoked.Store(true)
	win, err := store.fetchWindow(ctx, scopeKey, imgData.host, imgData.repo, blobID, uint64(len(blobPayload)), 0)
	if err != nil {
		t.Fatalf("fetchWindow(403 fallback) failed: %v", err)
	}
	if !bytes.Equal(win, blobPayload) {
		t.Fatalf("payload mismatch")
	}
	blobMu.Lock()
	gotAuths := append([]string(nil), blobAuths...)
	blobMu.Unlock()
	if len(gotAuths) != 2 || gotAuths[0] != "Bearer tok-a" || gotAuths[1] != "Bearer tok-b" {
		t.Fatalf("blobAuths (403 fallback) = %v, want [Bearer tok-a Bearer tok-b]", gotAuths)
	}

	// 4. Subsequent digestRef PrepareImage with tok-a MUST miss accessVerifyCache, send upstream HEAD, and fail.
	headsBefore := manifestHeads.Load()
	_, err = srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: digestRef, LeaseId: "lease-digest-a2", Form: imageprovider.LayerForm_LAYER_FORM_EROFS, Auth: authA,
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("PrepareImage(digestRef after tag-ref 403 eviction) err = %v, want PermissionDenied", err)
	}
	if manifestHeads.Load() != headsBefore+1 {
		t.Fatalf("expected fresh upstream HEAD after tag-ref eviction of digest key, heads=%d want %d", manifestHeads.Load(), headsBefore+1)
	}
}

func TestBootDiskCacheHitForTagRef(t *testing.T) {
	imgData := newTestOCIImage(t)
	var bootTarGets atomic.Int64
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/" + imgData.repo + "/manifests/v1":
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.manifestRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.configRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
			bootTarGets.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.bootTarGz)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	imgData.host = strings.TrimPrefix(reg.URL, "http://")
	tagRef := imgData.host + "/" + imgData.repo + ":v1"

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), t.TempDir())
	srv.maxBootDiskBytes = 10 << 20

	ctx := context.Background()
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: tagRef, LeaseId: "lease-1", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatalf("PrepareImage(1): %v", err)
	}
	if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: "lease-1"}); err != nil {
		t.Fatalf("ReleaseImage(1): %v", err)
	}
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: tagRef, LeaseId: "lease-2", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatalf("PrepareImage(2): %v", err)
	}
	if got := bootTarGets.Load(); got != 1 {
		t.Fatalf("bootTarGets = %d, want 1", got)
	}
	if got := srv.bootCacheHits.Load(); got != 1 {
		t.Fatalf("bootCacheHits = %d, want 1", got)
	}
	if got := srv.bootFetches.Load(); got != 1 {
		t.Fatalf("bootFetches = %d, want 1 (tag-ref disk-cache hit must not increment bootFetches)", got)
	}
}

func TestReconcileImagesRetainsBootDiskCache(t *testing.T) {
	imgData := newTestOCIImage(t)
	var bootTarGets atomic.Int64
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/" + imgData.repo + "/manifests/sha256:" + imgData.manifestHex:
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(imgData.manifestRaw)
			}
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.configRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
			bootTarGets.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.bootTarGz)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	imgData.host = strings.TrimPrefix(reg.URL, "http://")
	ref := imgData.host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), t.TempDir())
	srv.maxBootDiskBytes = 10 << 20

	ctx := context.Background()
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref, LeaseId: "lease-1", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatalf("PrepareImage(1): %v", err)
	}
	if _, err := srv.ReconcileImages(ctx, &imageprovider.ReconcileImagesRequest{}); err != nil {
		t.Fatalf("ReconcileImages: %v", err)
	}
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref, LeaseId: "lease-2", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatalf("PrepareImage(2): %v", err)
	}
	if got := bootTarGets.Load(); got != 1 {
		t.Fatalf("bootTarGets = %d, want 1 (ReconcileImages should retain disk cache when maxBootDiskBytes > 0)", got)
	}
	if got := srv.bootCacheHits.Load(); got != 1 {
		t.Fatalf("bootCacheHits = %d, want 1", got)
	}
}

func TestConcurrentReleaseDuringInFlightTagRefPrepare(t *testing.T) {
	for _, maxDisk := range []int64{0, 1} {
		t.Run(fmt.Sprintf("maxDisk=%d", maxDisk), func(t *testing.T) {
			imgA := newTestOCIImage(t)
			imgA.repo = "ns/img-a"
			imgB := newTestOCIImage(t)
			imgB.repo = "ns/img-b"

			bootBDone := make(chan struct{})
			unblockCfgB := make(chan struct{})
			var bootBDoneOnce sync.Once
			var unblockCfgBOnce sync.Once
			closeUnblockCfgB := func() { unblockCfgBOnce.Do(func() { close(unblockCfgB) }) }

			reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v2/" + imgA.repo + "/manifests/sha256:" + imgA.manifestHex:
					w.Header().Set("Docker-Content-Digest", "sha256:"+imgA.manifestHex)
					w.WriteHeader(http.StatusOK)
					if r.Method != http.MethodHead {
						_, _ = w.Write(imgA.manifestRaw)
					}
				case "/v2/" + imgA.repo + "/blobs/sha256:" + imgA.configHex:
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(imgA.configRaw)
				case "/v2/" + imgA.repo + "/blobs/sha256:" + imgA.bootTarHex:
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(imgA.bootTarGz)
				case "/v2/" + imgB.repo + "/manifests/latest":
					w.Header().Set("Docker-Content-Digest", "sha256:"+imgB.manifestHex)
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(imgB.manifestRaw)
				case "/v2/" + imgB.repo + "/blobs/sha256:" + imgB.bootTarHex:
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(imgB.bootTarGz)
					bootBDoneOnce.Do(func() { close(bootBDone) })
				case "/v2/" + imgB.repo + "/blobs/sha256:" + imgB.configHex:
					<-unblockCfgB
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(imgB.configRaw)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer reg.Close()
			defer closeUnblockCfgB()

			host := strings.TrimPrefix(reg.URL, "http://")
			refA := host + "/" + imgA.repo + "@sha256:" + imgA.manifestHex
			refB := host + "/" + imgB.repo + ":latest"

			store := newBlobStoreWithOptions(BlobStoreOptions{
				ChunkCacheBytes:  1 << 20,
				WindowCacheBytes: 1 << 20,
				UpstreamScheme:   "http",
			})
			root := newEROFSRoot(store)
			cacheDir := t.TempDir()
			srv := newNydusEROFSServer(store, root, t.TempDir(), cacheDir)
			srv.maxBootDiskBytes = maxDisk

			ctx := context.Background()
			if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
				ImageRef: refA, LeaseId: "lease-a", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
			}); err != nil {
				t.Fatalf("PrepareImage(A): %v", err)
			}

			prepBErrCh := make(chan error, 1)
			go func() {
				_, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
					ImageRef: refB, LeaseId: "lease-b", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
				})
				prepBErrCh <- err
			}()

			// Wait until imgB's boot blob has been served and written to disk while config.json is still blocked.
			<-bootBDone
			keyB := imageScopeKey(host, imgB.repo, imgB.manifestHex)
			bootPathB := filepath.Join(cacheDir, "boots", keyB+".boot")
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(bootPathB); err == nil {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}

			// Concurrent ReleaseImage(A) and ReconcileImages must NOT delete imgB's in-flight .boot file.
			if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: "lease-a"}); err != nil {
				t.Fatalf("ReleaseImage(A): %v", err)
			}
			if _, err := srv.ReconcileImages(ctx, &imageprovider.ReconcileImagesRequest{}); err != nil {
				t.Fatalf("ReconcileImages: %v", err)
			}
			closeUnblockCfgB()

			if err := <-prepBErrCh; err != nil {
				t.Fatalf("in-flight tag-ref PrepareImage(B) failed after concurrent release/reconcile: %v", err)
			}
		})
	}
}

func TestPinDigestUnpinRespectsBootDiskCache(t *testing.T) {
	imgData := newTestOCIImage(t)
	var bootTarGets atomic.Int64
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/" + imgData.repo + "/manifests/sha256:" + imgData.manifestHex:
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(imgData.manifestRaw)
			}
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.configRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
			bootTarGets.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.bootTarGz)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	imgData.host = strings.TrimPrefix(reg.URL, "http://")
	ref := imgData.host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), t.TempDir())
	srv.maxBootDiskBytes = 10 << 20

	ctx := context.Background()
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref, LeaseId: "lease-1", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatalf("PrepareImage(1): %v", err)
	}

	// Hold an in-flight pin while releasing the last lease, then drop the pin.
	cacheKey := imageScopeKey(imgData.host, imgData.repo, imgData.manifestHex)
	unpin := srv.pinDigest(cacheKey)
	if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: "lease-1"}); err != nil {
		t.Fatalf("ReleaseImage(1): %v", err)
	}
	unpin()

	// Cached files must still be on disk when maxBootDiskBytes > 0.
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref, LeaseId: "lease-2", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatalf("PrepareImage(2): %v", err)
	}
	if got := bootTarGets.Load(); got != 1 {
		t.Fatalf("bootTarGets = %d, want 1 (pinDigest unpin must respect maxBootDiskBytes)", got)
	}
	if got := srv.bootCacheHits.Load(); got != 1 {
		t.Fatalf("bootCacheHits = %d, want 1", got)
	}
}

func TestReleaseRefreshesMtimeForHotImage(t *testing.T) {
	imgA := newTestOCIImage(t)
	imgA.repo = "ns/hot-a"
	imgB := newTestOCIImage(t)
	imgB.repo = "ns/idle-b"

	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, img := range []*testOCIImage{&imgA, &imgB} {
			switch r.URL.Path {
			case "/v2/" + img.repo + "/manifests/sha256:" + img.manifestHex:
				w.Header().Set("Docker-Content-Digest", "sha256:"+img.manifestHex)
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write(img.manifestRaw)
				}
				return
			case "/v2/" + img.repo + "/blobs/sha256:" + img.configHex:
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(img.configRaw)
				return
			case "/v2/" + img.repo + "/blobs/sha256:" + img.bootTarHex:
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(img.bootTarGz)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer reg.Close()
	host := strings.TrimPrefix(reg.URL, "http://")
	refA := host + "/" + imgA.repo + "@sha256:" + imgA.manifestHex
	refB := host + "/" + imgB.repo + "@sha256:" + imgB.manifestHex

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	cacheDir := t.TempDir()
	srv := newNydusEROFSServer(store, root, t.TempDir(), cacheDir)
	srv.maxBootDiskBytes = 10 << 20

	ctx := context.Background()
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: refA, LeaseId: "lease-a", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatalf("PrepareImage(A): %v", err)
	}
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: refB, LeaseId: "lease-b", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatalf("PrepareImage(B): %v", err)
	}
	// Backdate both pairs so A looks older on disk while leased, then release B first.
	bootsDir := filepath.Join(cacheDir, "boots")
	keyA := imageScopeKey(host, imgA.repo, imgA.manifestHex)
	keyB := imageScopeKey(host, imgB.repo, imgB.manifestHex)
	oldA := time.Now().Add(-10 * time.Minute)
	oldB := time.Now().Add(-5 * time.Minute)
	_ = os.Chtimes(filepath.Join(bootsDir, keyA+".boot"), oldA, oldA)
	_ = os.Chtimes(filepath.Join(bootsDir, keyA+".config.json"), oldA, oldA)
	_ = os.Chtimes(filepath.Join(bootsDir, keyA+".sha256"), oldA, oldA)
	if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: "lease-b"}); err != nil {
		t.Fatalf("ReleaseImage(B): %v", err)
	}
	_ = os.Chtimes(filepath.Join(bootsDir, keyB+".boot"), oldB, oldB)
	_ = os.Chtimes(filepath.Join(bootsDir, keyB+".config.json"), oldB, oldB)
	_ = os.Chtimes(filepath.Join(bootsDir, keyB+".sha256"), oldB, oldB)

	// Measure one entry's disk size and set budget to hold only 1 entry.
	stBoot, err := os.Stat(filepath.Join(bootsDir, keyA+".boot"))
	if err != nil {
		t.Fatal(err)
	}
	stCfg, err := os.Stat(filepath.Join(bootsDir, keyA+".config.json"))
	if err != nil {
		t.Fatal(err)
	}
	stSum, err := os.Stat(filepath.Join(bootsDir, keyA+".sha256"))
	if err != nil {
		t.Fatal(err)
	}
	srv.maxBootDiskBytes = stBoot.Size() + stCfg.Size() + stSum.Size() + 16

	// Now release A: its mtime should be refreshed to now, so idle B is evicted and A is kept.
	if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: "lease-a"}); err != nil {
		t.Fatalf("ReleaseImage(A): %v", err)
	}
	if _, err := os.Stat(filepath.Join(bootsDir, keyA+".boot")); err != nil {
		t.Fatalf("recently released hot image A should be retained, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(bootsDir, keyB+".boot")); !os.IsNotExist(err) {
		t.Fatalf("older idle image B should be evicted, stat err=%v", err)
	}
}

func TestValidateBootCacheFlags(t *testing.T) {
	if b, ttl, err := validateBootCacheFlags(0, 0); err != nil || b != 0 || ttl != 0 {
		t.Fatalf("validateBootCacheFlags(0, 0) = (%d, %v, %v), want (0, 0, nil)", b, ttl, err)
	}
	if b, ttl, err := validateBootCacheFlags(64, 30*time.Second); err != nil || b != 64<<20 || ttl != 30*time.Second {
		t.Fatalf("validateBootCacheFlags(64, 30s) = (%d, %v, %v)", b, ttl, err)
	}
	if _, _, err := validateBootCacheFlags(-1, 0); err == nil {
		t.Fatal("negative --boot-disk-cache-mib should be rejected")
	}
	if _, _, err := validateBootCacheFlags((math.MaxInt64>>20)+1, 0); err == nil {
		t.Fatal("overflowing --boot-disk-cache-mib should be rejected")
	}
	if _, _, err := validateBootCacheFlags(0, -time.Second); err == nil {
		t.Fatal("negative --access-verify-ttl should be rejected")
	}
}

func TestConcurrentTagDigestOverlapDeferredCleanup(t *testing.T) {
	cases := []struct {
		name         string
		maxDiskBytes int64
		wantRetained bool
	}{
		{name: "cache_off_0", maxDiskBytes: 0, wantRetained: false},
		{name: "cap_1_byte", maxDiskBytes: 1, wantRetained: false},
		{name: "cap_1_mib", maxDiskBytes: 1 << 20, wantRetained: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			imgData := newTestOCIImage(t)
			var cfgCalls atomic.Int64
			tagBootServed := make(chan struct{})
			tagCfgStarted := make(chan struct{})
			unblockTagCfg := make(chan struct{})
			var tagBootOnce sync.Once
			var tagCfgOnce sync.Once
			var unblockTagCfgOnce sync.Once
			closeUnblockTagCfg := func() { unblockTagCfgOnce.Do(func() { close(unblockTagCfg) }) }

			reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v2/" + imgData.repo + "/manifests/v1":
					w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(imgData.manifestRaw)
				case "/v2/" + imgData.repo + "/manifests/sha256:" + imgData.manifestHex:
					w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
					w.WriteHeader(http.StatusOK)
					if r.Method != http.MethodHead {
						_, _ = w.Write(imgData.manifestRaw)
					}
				case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(imgData.bootTarGz)
					tagBootOnce.Do(func() { close(tagBootServed) })
				case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
					if cfgCalls.Add(1) == 1 {
						// First config fetch belongs to the tag PrepareImage: stall until digest lease releases, then 404.
						tagCfgOnce.Do(func() { close(tagCfgStarted) })
						<-unblockTagCfg
						w.WriteHeader(http.StatusNotFound)
						return
					}
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(imgData.configRaw)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer reg.Close()
			defer closeUnblockTagCfg()

			host := strings.TrimPrefix(reg.URL, "http://")
			tagRef := host + "/" + imgData.repo + ":v1"
			digestRef := host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex

			store := newBlobStoreWithOptions(BlobStoreOptions{
				ChunkCacheBytes:  1 << 20,
				WindowCacheBytes: 1 << 20,
				UpstreamScheme:   "http",
			})
			root := newEROFSRoot(store)
			cacheDir := t.TempDir()
			srv := newNydusEROFSServer(store, root, t.TempDir(), cacheDir)
			srv.maxBootDiskBytes = tc.maxDiskBytes

			ctx := context.Background()
			tagErrCh := make(chan error, 1)
			go func() {
				_, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
					ImageRef: tagRef, LeaseId: "lease-tag", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
				})
				tagErrCh <- err
			}()

			// Wait until the tag prepare has written .boot, started its config GET, and holds inFlightDisk[cacheKey].
			<-tagBootServed
			<-tagCfgStarted
			cacheKey := imageScopeKey(host, imgData.repo, imgData.manifestHex)
			bootPath := filepath.Join(cacheDir, "boots", cacheKey+".boot")
			cfgPath := filepath.Join(cacheDir, "boots", cacheKey+".config.json")
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(bootPath); err == nil {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}

			// Concurrent digest PrepareImage for the same key succeeds and releases its last lease
			// while the tag prepare still pins inFlightDisk[cacheKey].
			if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
				ImageRef: digestRef, LeaseId: "lease-digest", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
			}); err != nil {
				t.Fatalf("PrepareImage(digest): %v", err)
			}
			if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: "lease-digest"}); err != nil {
				t.Fatalf("ReleaseImage(digest): %v", err)
			}

			// Now let the stalled tag config fetch fail with 404; its final pinDiskWrite unpin
			// must retry deferred eviction/pruning.
			closeUnblockTagCfg()
			if err := <-tagErrCh; err == nil {
				t.Fatal("PrepareImage(tag) unexpectedly succeeded on 404 config")
			}

			_, bootErr := os.Stat(bootPath)
			_, cfgErr := os.Stat(cfgPath)
			if tc.wantRetained {
				if bootErr != nil || cfgErr != nil {
					t.Fatalf("expected files retained for cap=%d, got bootErr=%v cfgErr=%v", tc.maxDiskBytes, bootErr, cfgErr)
				}
			} else {
				if !os.IsNotExist(bootErr) || !os.IsNotExist(cfgErr) {
					t.Fatalf("expected files removed for cap=%d after deferred unpin, got bootErr=%v cfgErr=%v", tc.maxDiskBytes, bootErr, cfgErr)
				}
				// Next digest prepare must NOT hit disk cache.
				beforeHits := srv.bootCacheHits.Load()
				if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
					ImageRef: digestRef, LeaseId: "lease-after", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
				}); err != nil {
					t.Fatalf("PrepareImage(after): %v", err)
				}
				if got := srv.bootCacheHits.Load(); got != beforeHits {
					t.Fatalf("bootCacheHits increased from %d to %d despite cap=%d", beforeHits, got, tc.maxDiskBytes)
				}
			}
		})
	}
}

func TestConcurrentReconcileOverlapDeferredCleanup(t *testing.T) {
	cases := []struct {
		name         string
		maxDiskBytes int64
		wantRetained bool
	}{
		{name: "cache_off_0", maxDiskBytes: 0, wantRetained: false},
		{name: "cap_1_byte", maxDiskBytes: 1, wantRetained: false},
		{name: "cap_1_mib", maxDiskBytes: 1 << 20, wantRetained: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			imgData := newTestOCIImage(t)
			var cfgCalls atomic.Int64
			tagBootServed := make(chan struct{})
			tagCfgStarted := make(chan struct{})
			unblockTagCfg := make(chan struct{})
			var tagBootOnce sync.Once
			var tagCfgOnce sync.Once
			var unblockTagCfgOnce sync.Once
			closeUnblockTagCfg := func() { unblockTagCfgOnce.Do(func() { close(unblockTagCfg) }) }

			reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v2/" + imgData.repo + "/manifests/v1":
					w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(imgData.manifestRaw)
				case "/v2/" + imgData.repo + "/manifests/sha256:" + imgData.manifestHex:
					w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
					w.WriteHeader(http.StatusOK)
					if r.Method != http.MethodHead {
						_, _ = w.Write(imgData.manifestRaw)
					}
				case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(imgData.bootTarGz)
					tagBootOnce.Do(func() { close(tagBootServed) })
				case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
					if cfgCalls.Add(1) == 1 {
						tagCfgOnce.Do(func() { close(tagCfgStarted) })
						<-unblockTagCfg
						w.WriteHeader(http.StatusNotFound)
						return
					}
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(imgData.configRaw)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer reg.Close()
			defer closeUnblockTagCfg()

			host := strings.TrimPrefix(reg.URL, "http://")
			tagRef := host + "/" + imgData.repo + ":v1"
			digestRef := host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex

			store := newBlobStoreWithOptions(BlobStoreOptions{
				ChunkCacheBytes:  1 << 20,
				WindowCacheBytes: 1 << 20,
				UpstreamScheme:   "http",
			})
			root := newEROFSRoot(store)
			cacheDir := t.TempDir()
			srv := newNydusEROFSServer(store, root, t.TempDir(), cacheDir)
			srv.maxBootDiskBytes = tc.maxDiskBytes

			ctx := context.Background()
			tagErrCh := make(chan error, 1)
			go func() {
				_, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
					ImageRef: tagRef, LeaseId: "lease-tag", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
				})
				tagErrCh <- err
			}()

			<-tagBootServed
			<-tagCfgStarted
			cacheKey := imageScopeKey(host, imgData.repo, imgData.manifestHex)
			bootPath := filepath.Join(cacheDir, "boots", cacheKey+".boot")
			cfgPath := filepath.Join(cacheDir, "boots", cacheKey+".config.json")
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(bootPath); err == nil {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}

			if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
				ImageRef: digestRef, LeaseId: "lease-digest", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
			}); err != nil {
				t.Fatalf("PrepareImage(digest): %v", err)
			}
			// ReconcileImages(empty) evicts digest lease while tag still holds inFlightDisk.
			if _, err := srv.ReconcileImages(ctx, &imageprovider.ReconcileImagesRequest{}); err != nil {
				t.Fatalf("ReconcileImages: %v", err)
			}

			closeUnblockTagCfg()
			if err := <-tagErrCh; err == nil {
				t.Fatal("PrepareImage(tag) unexpectedly succeeded on 404 config")
			}

			_, bootErr := os.Stat(bootPath)
			_, cfgErr := os.Stat(cfgPath)
			if tc.wantRetained {
				if bootErr != nil || cfgErr != nil {
					t.Fatalf("expected files retained for cap=%d, got bootErr=%v cfgErr=%v", tc.maxDiskBytes, bootErr, cfgErr)
				}
			} else {
				if !os.IsNotExist(bootErr) || !os.IsNotExist(cfgErr) {
					t.Fatalf("expected files removed for cap=%d after reconcile+deferred unpin, got bootErr=%v cfgErr=%v", tc.maxDiskBytes, bootErr, cfgErr)
				}
			}
		})
	}
}

func TestLateRePinAfterDeferredCleanup(t *testing.T) {
	cases := []struct {
		name         string
		maxDiskBytes int64
		wantRetained bool
	}{
		{name: "cache_off_0", maxDiskBytes: 0, wantRetained: false},
		{name: "cap_1_byte", maxDiskBytes: 1, wantRetained: false},
		{name: "cap_1_mib", maxDiskBytes: 1 << 20, wantRetained: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newBlobStoreWithOptions(BlobStoreOptions{
				ChunkCacheBytes:  1 << 20,
				WindowCacheBytes: 1 << 20,
				UpstreamScheme:   "http",
			})
			root := newEROFSRoot(store)
			cacheDir := t.TempDir()
			srv := newNydusEROFSServer(store, root, t.TempDir(), cacheDir)
			srv.maxBootDiskBytes = tc.maxDiskBytes

			bootsDir := filepath.Join(cacheDir, "boots")
			if err := os.MkdirAll(bootsDir, 0o755); err != nil {
				t.Fatal(err)
			}
			k := strings.Repeat("e", 64)
			bootPath := filepath.Join(bootsDir, k+".boot")
			cfgPath := filepath.Join(bootsDir, k+".config.json")
			if err := os.WriteFile(bootPath, bytes.Repeat([]byte("x"), 64), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfgPath, []byte(`{}`), 0o644); err != nil {
				t.Fatal(err)
			}

			// First disk pin active while eviction runs -> deferredEvict[k] armed.
			unpin1 := srv.pinDiskWrite(k)
			srv.onBootKeyEvicted(k)

			// Hold pruneMu so unpin1 clears deferredEvict and blocks waiting for pruneMu.
			srv.pruneMu.Lock()
			unpin1Done := make(chan struct{})
			go func() {
				unpin1()
				close(unpin1Done)
			}()
			// Wait until unpin1 has decremented inFlightDisk[k] to 0 and cleared deferredEvict.
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				srv.mu.RLock()
				n := srv.inFlightDisk[k]
				srv.mu.RUnlock()
				if n == 0 {
					break
				}
				time.Sleep(time.Millisecond)
			}

			// Late second pin arrives BEFORE unpin1 acquires pruneMu.
			unpin2 := srv.pinDiskWrite(k)
			srv.pruneMu.Unlock()
			<-unpin1Done

			// Files must still exist while unpin2 holds the pin.
			if _, err := os.Stat(bootPath); err != nil {
				t.Fatalf("boot file deleted while second pin active: %v", err)
			}

			// Dropping second pin must retry cleanup because unpin1 re-armed deferredEvict.
			unpin2()

			_, bootErr := os.Stat(bootPath)
			_, cfgErr := os.Stat(cfgPath)
			if tc.wantRetained {
				if bootErr != nil || cfgErr != nil {
					t.Fatalf("expected files retained for cap=%d, got bootErr=%v cfgErr=%v", tc.maxDiskBytes, bootErr, cfgErr)
				}
			} else {
				if !os.IsNotExist(bootErr) || !os.IsNotExist(cfgErr) {
					t.Fatalf("expected files removed for cap=%d after late re-pin unpin2, got bootErr=%v cfgErr=%v", tc.maxDiskBytes, bootErr, cfgErr)
				}
			}
		})
	}
}

func TestRestartRecoveredLeaseReleaseDuringFailedPrepare(t *testing.T) {
	cases := []struct {
		name         string
		maxDiskBytes int64
		wantRetained bool
	}{
		{name: "cache_off_0", maxDiskBytes: 0, wantRetained: false},
		{name: "cap_1_byte", maxDiskBytes: 1, wantRetained: false},
		{name: "cap_1_mib", maxDiskBytes: 1 << 20, wantRetained: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			imgData := newTestOCIImage(t)
			headStarted := make(chan struct{})
			unblockHead := make(chan struct{})
			var headOnce sync.Once
			var unblockHeadOnce sync.Once
			closeUnblockHead := func() { unblockHeadOnce.Do(func() { close(unblockHead) }) }

			reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead && r.URL.Path == "/v2/"+imgData.repo+"/manifests/sha256:"+imgData.manifestHex {
					headOnce.Do(func() { close(headStarted) })
					<-unblockHead
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer reg.Close()
			defer closeUnblockHead()

			host := strings.TrimPrefix(reg.URL, "http://")
			digestRef := host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex
			cacheKey := imageScopeKey(host, imgData.repo, imgData.manifestHex)

			store := newBlobStoreWithOptions(BlobStoreOptions{
				ChunkCacheBytes:  1 << 20,
				WindowCacheBytes: 1 << 20,
				UpstreamScheme:   "http",
			})
			root := newEROFSRoot(store)
			cacheDir := t.TempDir()
			srv := newNydusEROFSServer(store, root, t.TempDir(), cacheDir)
			srv.maxBootDiskBytes = tc.maxDiskBytes

			// Simulate post-restart state: disk files exist, no s.byKey entry,
			// and ReconcileImages recovers an active lease.
			bootsDir := filepath.Join(cacheDir, "boots")
			if err := os.MkdirAll(bootsDir, 0o755); err != nil {
				t.Fatal(err)
			}
			bootPath := filepath.Join(bootsDir, cacheKey+".boot")
			cfgPath := filepath.Join(bootsDir, cacheKey+".config.json")
			if err := os.WriteFile(bootPath, bytes.Repeat([]byte("x"), 64), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfgPath, []byte(`{}`), 0o644); err != nil {
				t.Fatal(err)
			}

			ctx := context.Background()
			if _, err := srv.ReconcileImages(ctx, &imageprovider.ReconcileImagesRequest{
				ActiveLeases: []*imageprovider.ActiveLease{
					{
						LeaseId:     "recovered-lease",
						ImageRef:    digestRef,
						ImageDigest: "sha256:" + imgData.manifestHex,
						Form:        imageprovider.LayerForm_LAYER_FORM_EROFS,
					},
				},
			}); err != nil {
				t.Fatalf("ReconcileImages: %v", err)
			}

			// Start a digest PrepareImage that pins inFlightPrep + inFlightDisk and stalls on HEAD.
			prepErrCh := make(chan error, 1)
			go func() {
				_, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
					ImageRef: digestRef, LeaseId: "new-lease", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
				})
				prepErrCh <- err
			}()
			<-headStarted

			// Assert both inFlightPrep and inFlightDisk pins are active while digest HEAD is in flight.
			srv.mu.RLock()
			gotPrep := srv.inFlightPrep[cacheKey]
			gotDisk := srv.inFlightDisk[cacheKey]
			srv.mu.RUnlock()
			if gotPrep <= 0 || gotDisk <= 0 {
				t.Fatalf("expected active pins during digest HEAD, got inFlightPrep=%d inFlightDisk=%d", gotPrep, gotDisk)
			}

			// Release the recovered last lease while inFlightPrep > 0 (and s.byKey has no entry).
			if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: "recovered-lease"}); err != nil {
				t.Fatalf("ReleaseImage(recovered-lease): %v", err)
			}

			// Let HEAD fail with 404; final unpin must retry deferred cleanup.
			closeUnblockHead()
			if err := <-prepErrCh; err == nil {
				t.Fatal("PrepareImage unexpectedly succeeded on 404 HEAD")
			}

			_, bootErr := os.Stat(bootPath)
			_, cfgErr := os.Stat(cfgPath)
			if tc.wantRetained {
				if bootErr != nil || cfgErr != nil {
					t.Fatalf("expected files retained for cap=%d, got bootErr=%v cfgErr=%v", tc.maxDiskBytes, bootErr, cfgErr)
				}
			} else {
				if !os.IsNotExist(bootErr) || !os.IsNotExist(cfgErr) {
					t.Fatalf("expected files removed for cap=%d after recovered lease release + failed prepare, got bootErr=%v cfgErr=%v", tc.maxDiskBytes, bootErr, cfgErr)
				}
			}
		})
	}
}

func TestRejectedExplicitPrefersAmbientOverRejected(t *testing.T) {
	blobPayload := bytes.Repeat([]byte("A"), 4096)
	scopeKey := strings.Repeat("7", 64)

	var reqMu sync.Mutex
	var seenAuths []string
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		reqMu.Lock()
		seenAuths = append(seenAuths, auth)
		reqMu.Unlock()
		if auth == "" {
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(blobPayload)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer reg.Close()
	host := strings.TrimPrefix(reg.URL, "http://")

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		WindowSizeBytes:  4096,
		UpstreamScheme:   "http",
	})

	// Register an already-rejected explicit lease AND an ambient/anonymous lease on the same digest.
	store.auth.SetLeaseAuthVerified("lease-bad", scopeKey, host, &imageprovider.RegistryAuth{RegistryToken: "tok-bad"}, true, "vk-bad")
	store.auth.MarkAuthRejected(scopeKey, host, "Bearer tok-bad")
	store.auth.SetLeaseAuthVerified("lease-anon", scopeKey, host, nil, true, "vk-anon")

	// AuthHeaderForDigest must prefer ambient/anonymous over rejected explicit creds.
	if got := store.auth.AuthHeaderForDigest(context.Background(), scopeKey, host, false); got != "" {
		t.Fatalf("AuthHeaderForDigest = %q, want \"\" (ambient/anonymous preferred over rejected explicit)", got)
	}

	// Cold read must go straight to ambient/anonymous on the first request without retrying rejected explicit creds.
	resp, err := store.doAuthRequestForDigest(context.Background(), scopeKey, host, reg.URL+"/v2/ns/repo/blobs/sha256:"+scopeKey, nil)
	if err != nil {
		t.Fatalf("doAuthRequestForDigest: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206", resp.StatusCode)
	}
	reqMu.Lock()
	gotAuths := append([]string(nil), seenAuths...)
	reqMu.Unlock()
	if len(gotAuths) != 1 || gotAuths[0] != "" {
		t.Fatalf("seen Authorization headers = %q, want single ambient/anonymous request [\"\"]", gotAuths)
	}

	// Explicit-only digest (no ambient lease) with rejected cred must still NOT fall back to ambient.
	explicitOnlyKey := strings.Repeat("8", 64)
	store.auth.SetLeaseAuthVerified("lease-only-bad", explicitOnlyKey, host, &imageprovider.RegistryAuth{RegistryToken: "tok-only-bad"}, true, "vk-only")
	store.auth.MarkAuthRejected(explicitOnlyKey, host, "Bearer tok-only-bad")
	if got := store.auth.AuthHeaderForDigest(context.Background(), explicitOnlyKey, host, false); got != "Bearer tok-only-bad" {
		t.Fatalf("AuthHeaderForDigest(explicit-only) = %q, want %q", got, "Bearer tok-only-bad")
	}
	reqMu.Lock()
	seenAuths = nil
	reqMu.Unlock()
	resp2, err := store.doAuthRequestForDigest(context.Background(), explicitOnlyKey, host, reg.URL+"/v2/ns/repo/blobs/sha256:"+explicitOnlyKey, nil)
	if err != nil {
		t.Fatalf("doAuthRequestForDigest(explicit-only): %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("explicit-only status = %d, want 401 (must never fall back to ambient)", resp2.StatusCode)
	}
	reqMu.Lock()
	gotExplicitOnly := append([]string(nil), seenAuths...)
	reqMu.Unlock()
	if len(gotExplicitOnly) != 1 || gotExplicitOnly[0] != "Bearer tok-only-bad" {
		t.Fatalf("explicit-only seen Authorization headers = %q, want [\"Bearer tok-only-bad\"]", gotExplicitOnly)
	}
}

func TestMarkAuthAcceptedClearsRejectedOnReadSuccess(t *testing.T) {
	scopeKey := strings.Repeat("9", 64)
	var rejectOnce atomic.Bool
	rejectOnce.Store(true)

	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer tok-flaky" {
			if rejectOnce.Swap(false) {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("ok"))
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer reg.Close()
	host := strings.TrimPrefix(reg.URL, "http://")

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	store.auth.SetLeaseAuthVerified("lease-flaky", scopeKey, host, &imageprovider.RegistryAuth{RegistryToken: "tok-flaky"}, true, "vk-flaky")
	store.auth.SetLeaseAuthVerified("lease-cached", scopeKey, host, &imageprovider.RegistryAuth{RegistryToken: "tok-cached"}, false, "vk-cached")

	// First read fails transiently (401 -> tok-flaky marked rejected).
	resp1, err := store.doAuthRequestForDigest(context.Background(), scopeKey, host, reg.URL+"/v2/ns/repo/blobs/sha256:"+scopeKey, nil)
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	_ = resp1.Body.Close()

	// Next read succeeds with tok-flaky (after tok-cached gets 403) and must clear rejected=false, verified=true.
	resp2, err := store.doAuthRequestForDigest(context.Background(), scopeKey, host, reg.URL+"/v2/ns/repo/blobs/sha256:"+scopeKey, nil)
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusPartialContent {
		t.Fatalf("second read status = %d, want 206", resp2.StatusCode)
	}

	store.auth.mu.RLock()
	rec := store.auth.leaseHeaders["lease-flaky"]
	store.auth.mu.RUnlock()
	if rec.rejected || !rec.verified {
		t.Fatalf("lease-flaky state after successful read = %+v, want rejected=false verified=true", rec)
	}
	if got := store.auth.AuthHeaderForDigest(context.Background(), scopeKey, host, false); got != "Bearer tok-flaky" {
		t.Fatalf("AuthHeaderForDigest = %q, want %q", got, "Bearer tok-flaky")
	}
}

func TestRefreshAuthChangedCredEvictsTTLOnColdReject(t *testing.T) {
	imgData := newTestOCIImage(t)
	var headCallsTokB atomic.Int64

	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/v2/" + imgData.repo + "/manifests/sha256:" + imgData.manifestHex:
			if r.Method == http.MethodHead && auth == "Bearer tok-b" {
				headCallsTokB.Add(1)
			}
			w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(imgData.manifestRaw)
			}
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.configRaw)
		case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(imgData.bootTarGz)
		default:
			// Cold data blob read rejects tok-b with 403.
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer reg.Close()

	host := strings.TrimPrefix(reg.URL, "http://")
	digestRef := host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), t.TempDir())
	srv.accessVerifyTTL = 5 * time.Minute

	ctx := context.Background()
	authA := &imageprovider.RegistryAuth{RegistryToken: "tok-a", ServerAddress: host}
	authB := &imageprovider.RegistryAuth{RegistryToken: "tok-b", ServerAddress: host}

	// Prepare lease-a with tok-a and seed accessVerifyCache for tok-b.
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: digestRef, LeaseId: "lease-a", Form: imageprovider.LayerForm_LAYER_FORM_EROFS, Auth: authA,
	}); err != nil {
		t.Fatalf("PrepareImage(lease-a): %v", err)
	}
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: digestRef, LeaseId: "lease-b-seed", Form: imageprovider.LayerForm_LAYER_FORM_EROFS, Auth: authB,
	}); err != nil {
		t.Fatalf("PrepareImage(lease-b-seed): %v", err)
	}
	if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: "lease-b-seed"}); err != nil {
		t.Fatalf("ReleaseImage(lease-b-seed): %v", err)
	}
	if got := headCallsTokB.Load(); got != 1 {
		t.Fatalf("headCallsTokB after seed = %d, want 1", got)
	}

	// Rotate lease-a from tok-a to tok-b via RefreshAuth.
	if _, err := srv.RefreshAuth(ctx, &imageprovider.RefreshAuthRequest{
		LeaseId: "lease-a", Auth: authB,
	}); err != nil {
		t.Fatalf("RefreshAuth: %v", err)
	}

	// Trigger a cold blob read that fails with 403 for tok-b; this must evict tok-b's TTL cache entry.
	cacheKey := imageScopeKey(host, imgData.repo, imgData.manifestHex)
	resp, err := store.doAuthRequestForDigest(ctx, cacheKey, host, reg.URL+"/v2/"+imgData.repo+"/blobs/sha256:"+strings.Repeat("f", 64), nil)
	if err != nil {
		t.Fatalf("cold blob read: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cold blob read status = %d, want 403", resp.StatusCode)
	}

	// Next PrepareImage with tok-b must miss TTL cache and perform an upstream HEAD.
	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: digestRef, LeaseId: "lease-b-after", Form: imageprovider.LayerForm_LAYER_FORM_EROFS, Auth: authB,
	}); err != nil {
		t.Fatalf("PrepareImage(lease-b-after): %v", err)
	}
	if got := headCallsTokB.Load(); got != 2 {
		t.Fatalf("headCallsTokB after cold 403 = %d, want 2 (RefreshAuth must set verifyKey so MarkAuthRejected evicts TTL cache)", got)
	}
}

func TestBootDiskCacheDetectsEmptyConfigAndCorruptBoot(t *testing.T) {
	for _, tc := range []struct {
		name    string
		corrupt func(t *testing.T, bootPath, cfgPath string)
	}{
		{
			name: "empty_config_json",
			corrupt: func(t *testing.T, _, cfgPath string) {
				if err := os.WriteFile(cfgPath, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "one_byte_corrupt_boot",
			corrupt: func(t *testing.T, bootPath, _ string) {
				b, err := os.ReadFile(bootPath)
				if err != nil {
					t.Fatal(err)
				}
				if len(b) == 0 {
					t.Fatal("boot file unexpectedly empty")
				}
				// Flip the last byte (beyond the EROFS superblock header) to ensure SHA-256 catches it.
				b[len(b)-1] ^= 0x01
				if err := os.WriteFile(bootPath, b, 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			imgData := newTestOCIImage(t)
			var bootTarGets atomic.Int64
			reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v2/" + imgData.repo + "/manifests/sha256:" + imgData.manifestHex:
					w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
					w.WriteHeader(http.StatusOK)
					if r.Method != http.MethodHead {
						_, _ = w.Write(imgData.manifestRaw)
					}
				case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(imgData.configRaw)
				case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
					bootTarGets.Add(1)
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(imgData.bootTarGz)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer reg.Close()

			host := strings.TrimPrefix(reg.URL, "http://")
			digestRef := host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex
			cacheKey := imageScopeKey(host, imgData.repo, imgData.manifestHex)

			store := newBlobStoreWithOptions(BlobStoreOptions{
				ChunkCacheBytes:  1 << 20,
				WindowCacheBytes: 1 << 20,
				UpstreamScheme:   "http",
			})
			root := newEROFSRoot(store)
			cacheDir := t.TempDir()
			srv := newNydusEROFSServer(store, root, t.TempDir(), cacheDir)
			srv.maxBootDiskBytes = 10 << 20

			ctx := context.Background()
			resp1, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
				ImageRef: digestRef, LeaseId: "lease-1", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
			})
			if err != nil {
				t.Fatalf("PrepareImage(1): %v", err)
			}
			if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: "lease-1"}); err != nil {
				t.Fatalf("ReleaseImage(1): %v", err)
			}

			bootPath := filepath.Join(cacheDir, "boots", cacheKey+".boot")
			cfgPath := filepath.Join(cacheDir, "boots", cacheKey+".config.json")
			tc.corrupt(t, bootPath, cfgPath)

			// Re-prepare must reject the damaged disk entry, delete it, and re-download cleanly.
			resp2, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
				ImageRef: digestRef, LeaseId: "lease-2", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
			})
			if err != nil {
				t.Fatalf("PrepareImage(2) after corruption: %v", err)
			}
			if !bytes.Equal(resp2.GetConfigJson(), resp1.GetConfigJson()) || len(resp2.GetConfigJson()) == 0 {
				t.Fatalf("ConfigJson after re-download = %q, want %q", resp2.GetConfigJson(), resp1.GetConfigJson())
			}
			if got := bootTarGets.Load(); got != 2 {
				t.Fatalf("bootTarGets = %d, want 2 (damaged disk pair must be re-downloaded)", got)
			}
			if got := srv.bootCacheHits.Load(); got != 0 {
				t.Fatalf("bootCacheHits = %d, want 0 after damaged disk pair", got)
			}

			// Subsequent warm cycle must now hit the repaired disk cache.
			if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: "lease-2"}); err != nil {
				t.Fatalf("ReleaseImage(2): %v", err)
			}
			if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
				ImageRef: digestRef, LeaseId: "lease-3", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
			}); err != nil {
				t.Fatalf("PrepareImage(3): %v", err)
			}
			if got := srv.bootCacheHits.Load(); got != 1 {
				t.Fatalf("bootCacheHits after repair = %d, want 1", got)
			}
		})
	}
}

func TestConcurrentPrepareReleaseReconcileSmallCapStress(t *testing.T) {
	const numImages = 4
	imgs := make([]testOCIImage, numImages)
	for i := range imgs {
		imgs[i] = newTestOCIImage(t)
		imgs[i].repo = fmt.Sprintf("ns/stress-%d", i)
	}

	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := range imgs {
			img := &imgs[i]
			switch r.URL.Path {
			case "/v2/" + img.repo + "/manifests/sha256:" + img.manifestHex,
				"/v2/" + img.repo + "/manifests/latest":
				w.Header().Set("Docker-Content-Digest", "sha256:"+img.manifestHex)
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write(img.manifestRaw)
				}
				return
			case "/v2/" + img.repo + "/blobs/sha256:" + img.configHex:
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(img.configRaw)
				return
			case "/v2/" + img.repo + "/blobs/sha256:" + img.bootTarHex:
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(img.bootTarGz)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer reg.Close()

	host := strings.TrimPrefix(reg.URL, "http://")
	digestRefs := make([]string, numImages)
	tagRefs := make([]string, numImages)
	cacheKeys := make([]string, numImages)
	for i := range imgs {
		digestRefs[i] = host + "/" + imgs[i].repo + "@sha256:" + imgs[i].manifestHex
		tagRefs[i] = host + "/" + imgs[i].repo + ":latest"
		cacheKeys[i] = imageScopeKey(host, imgs[i].repo, imgs[i].manifestHex)
	}

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  1 << 20,
		WindowCacheBytes: 1 << 20,
		UpstreamScheme:   "http",
	})
	root := newEROFSRoot(store)
	cacheDir := t.TempDir()
	srv := newNydusEROFSServer(store, root, t.TempDir(), cacheDir)
	// Tiny positive cap forces constant LRU pruning on every release/reconcile.
	srv.maxBootDiskBytes = 1

	ctx := context.Background()

	// Track all active leases so ReconcileImages preserves held leases while
	// still triggering concurrent pruneBootCacheDiskLocked passes.
	var leaseMu sync.Mutex
	activeLeases := make(map[string]*imageprovider.ActiveLease)

	var (
		wg         sync.WaitGroup
		abortedErr atomic.Int64
		otherErr   atomic.Value
		missingErr atomic.Value
		stopRec    = make(chan struct{})
	)

	recordOtherErr := func(err error) {
		if err == nil {
			return
		}
		if status.Code(err) == codes.Aborted {
			abortedErr.Add(1)
			return
		}
		otherErr.CompareAndSwap(nil, err.Error())
	}

	// Reconciler goroutine continuously triggers prune passes alongside workers.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stopRec:
				return
			default:
			}
			leaseMu.Lock()
			list := make([]*imageprovider.ActiveLease, 0, len(activeLeases))
			for _, l := range activeLeases {
				list = append(list, l)
			}
			_, err := srv.ReconcileImages(ctx, &imageprovider.ReconcileImagesRequest{ActiveLeases: list})
			leaseMu.Unlock()
			if err != nil {
				recordOtherErr(err)
			}
			runtime.Gosched()
		}
	}()

	const workers = 8
	const iters = 25
	var workerWG sync.WaitGroup
	for w := 0; w < workers; w++ {
		workerWG.Add(1)
		go func(wid int) {
			defer workerWG.Done()
			for i := 0; i < iters; i++ {
				idx := (wid + i) % numImages
				ref := digestRefs[idx]
				if (wid+i/numImages)%2 == 1 {
					ref = tagRefs[idx]
				}
				leaseID := fmt.Sprintf("stress-w%d-i%d", wid, i)
				// Register lease in activeLeases BEFORE PrepareImage so a concurrent
				// ReconcileImages never drops it during registration.
				leaseMu.Lock()
				activeLeases[leaseID] = &imageprovider.ActiveLease{
					LeaseId:     leaseID,
					ImageRef:    ref,
					ImageDigest: "sha256:" + imgs[idx].manifestHex,
					Form:        imageprovider.LayerForm_LAYER_FORM_EROFS,
				}
				leaseMu.Unlock()

				if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
					ImageRef: ref, LeaseId: leaseID, Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
				}); err != nil {
					recordOtherErr(err)
					leaseMu.Lock()
					delete(activeLeases, leaseID)
					leaseMu.Unlock()
					continue
				}

				// While lease is held, its .boot file MUST exist on disk.
				bootPath := filepath.Join(cacheDir, "boots", cacheKeys[idx]+".boot")
				if _, err := os.Stat(bootPath); err != nil {
					missingErr.CompareAndSwap(nil, fmt.Sprintf("held lease %s missing boot file %s: %v", leaseID, bootPath, err))
				}

				leaseMu.Lock()
				delete(activeLeases, leaseID)
				leaseMu.Unlock()
				if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{LeaseId: leaseID}); err != nil {
					recordOtherErr(err)
				}
			}
		}(w)
	}
	workerWG.Wait()
	close(stopRec)
	wg.Wait()

	if got := abortedErr.Load(); got != 0 {
		t.Fatalf("observed %d codes.Aborted errors during concurrent prepare/release/reconcile stress", got)
	}
	if v := otherErr.Load(); v != nil {
		t.Fatalf("unexpected RPC error during stress test: %v", v)
	}
	if v := missingErr.Load(); v != nil {
		t.Fatalf("held lease boot file evicted during stress test: %v", v)
	}
}

func TestStartupCleansTempBootFiles(t *testing.T) {
	cacheDir := t.TempDir()
	bootsDir := filepath.Join(cacheDir, "boots")
	if err := os.MkdirAll(bootsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tmps := []string{".boot-abc123.tmp", ".cfg-def456.tmp", ".sha256-ghi789.tmp"}
	for _, name := range tmps {
		if err := os.WriteFile(filepath.Join(bootsDir, name), []byte("partial"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	keep := filepath.Join(bootsDir, strings.Repeat("a", 64)+".boot")
	if err := os.WriteFile(keep, []byte("valid"), 0o644); err != nil {
		t.Fatal(err)
	}

	store := newBlobStoreWithOptions(BlobStoreOptions{ChunkCacheBytes: 1 << 20, WindowCacheBytes: 1 << 20, UpstreamScheme: "http"})
	_ = newNydusEROFSServer(store, newEROFSRoot(store), t.TempDir(), cacheDir)

	for _, name := range tmps {
		if _, err := os.Stat(filepath.Join(bootsDir, name)); !os.IsNotExist(err) {
			t.Fatalf("expected temp file %s removed at startup, got err=%v", name, err)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("expected non-temp boot file preserved, got err=%v", err)
	}
}

func TestLoadOrFetchFailureCleansLeakedBootFile(t *testing.T) {
	for _, maxDisk := range []int64{0, 10 << 20} {
		t.Run(fmt.Sprintf("maxDisk=%d", maxDisk), func(t *testing.T) {
			imgData := newTestOCIImage(t)
			reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v2/" + imgData.repo + "/manifests/sha256:" + imgData.manifestHex:
					w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(imgData.manifestRaw)
				case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.bootTarHex:
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(imgData.bootTarGz)
				case "/v2/" + imgData.repo + "/blobs/sha256:" + imgData.configHex:
					w.WriteHeader(http.StatusNotFound)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer reg.Close()

			host := strings.TrimPrefix(reg.URL, "http://")
			digestRef := host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex
			cacheKey := imageScopeKey(host, imgData.repo, imgData.manifestHex)

			store := newBlobStoreWithOptions(BlobStoreOptions{ChunkCacheBytes: 1 << 20, WindowCacheBytes: 1 << 20, UpstreamScheme: "http"})
			cacheDir := t.TempDir()
			srv := newNydusEROFSServer(store, newEROFSRoot(store), t.TempDir(), cacheDir)
			srv.maxBootDiskBytes = maxDisk

			if _, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
				ImageRef: digestRef, LeaseId: "lease-fail", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
			}); err == nil {
				t.Fatal("PrepareImage unexpectedly succeeded when config blob returned 404")
			}

			bootPath := filepath.Join(cacheDir, "boots", cacheKey+".boot")
			if _, err := os.Stat(bootPath); !os.IsNotExist(err) {
				t.Fatalf("leaked boot file %s after config download failure: stat err=%v", bootPath, err)
			}
		})
	}
}

func TestPruneVictimRecheckSkipsNewlyActiveKey(t *testing.T) {
	for _, pinMode := range []string{"inFlightDisk", "inFlightPrep"} {
		t.Run(pinMode, func(t *testing.T) {
			store := newBlobStoreWithOptions(BlobStoreOptions{ChunkCacheBytes: 1 << 20, WindowCacheBytes: 1 << 20, UpstreamScheme: "http"})
			cacheDir := t.TempDir()
			srv := newNydusEROFSServer(store, newEROFSRoot(store), t.TempDir(), cacheDir)
			srv.maxBootDiskBytes = 1

			bootsDir := filepath.Join(cacheDir, "boots")
			if err := os.MkdirAll(bootsDir, 0o755); err != nil {
				t.Fatal(err)
			}
			k := strings.Repeat("d", 64)
			bootPath := filepath.Join(bootsDir, k+".boot")
			cfgPath := filepath.Join(bootsDir, k+".config.json")
			if err := os.WriteFile(bootPath, bytes.Repeat([]byte("b"), 64), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfgPath, []byte(`{}`), 0o644); err != nil {
				t.Fatal(err)
			}

			// Key was inactive during directory scan, then becomes active before victim removal.
			var unpin func()
			if pinMode == "inFlightDisk" {
				unpin = srv.pinDiskWrite(k)
			} else {
				unpin = srv.pinDigest(k)
			}

			if evicted := srv.evictVictimIfInactive(k); evicted {
				t.Fatalf("evictVictimIfInactive(%s) = true while %s pin is active, want false", k, pinMode)
			}
			if _, err := os.Stat(bootPath); err != nil {
				t.Fatalf("boot file deleted while %s pin active: %v", pinMode, err)
			}
			if _, err := os.Stat(cfgPath); err != nil {
				t.Fatalf("config file deleted while %s pin active: %v", pinMode, err)
			}
			srv.mu.RLock()
			_, armed := srv.deferredEvict[k]
			srv.mu.RUnlock()
			if !armed {
				t.Fatalf("deferredEvict[%s] not armed after skipping newly active victim", k)
			}

			// Dropping the pin must trigger deferred cleanup and remove the files under cap=1.
			unpin()
			if _, err := os.Stat(bootPath); !os.IsNotExist(err) {
				t.Fatalf("expected boot file removed after unpin, stat err=%v", err)
			}
			if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
				t.Fatalf("expected config file removed after unpin, stat err=%v", err)
			}
		})
	}
}

func TestBootDiskCachePublicationGapDoesNotDeleteInFlightFiles(t *testing.T) {
	for _, maxDisk := range []int64{0, 1, 1 << 20} {
		t.Run(fmt.Sprintf("maxDisk=%d", maxDisk), func(t *testing.T) {
			imgData := newTestOCIImage(t)
			reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead && r.URL.Path == "/v2/"+imgData.repo+"/manifests/sha256:"+imgData.manifestHex {
					w.Header().Set("Docker-Content-Digest", "sha256:"+imgData.manifestHex)
					w.WriteHeader(http.StatusOK)
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer reg.Close()

			host := strings.TrimPrefix(reg.URL, "http://")
			digestRef := host + "/" + imgData.repo + "@sha256:" + imgData.manifestHex
			cacheKey := imageScopeKey(host, imgData.repo, imgData.manifestHex)

			store := newBlobStoreWithOptions(BlobStoreOptions{ChunkCacheBytes: 1 << 20, WindowCacheBytes: 1 << 20, UpstreamScheme: "http"})
			cacheDir := t.TempDir()
			srv := newNydusEROFSServer(store, newEROFSRoot(store), t.TempDir(), cacheDir)
			srv.maxBootDiskBytes = maxDisk

			// Stage .boot and .config.json without .sha256 yet while a writer holds inFlightDisk.
			bootsDir := filepath.Join(cacheDir, "boots")
			if err := os.MkdirAll(bootsDir, 0o755); err != nil {
				t.Fatal(err)
			}
			bootPath := filepath.Join(bootsDir, cacheKey+".boot")
			cfgPath := filepath.Join(bootsDir, cacheKey+".config.json")
			if err := os.WriteFile(bootPath, bytes.Repeat([]byte("b"), 64), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfgPath, []byte(`{}`), 0o644); err != nil {
				t.Fatal(err)
			}
			unpinWriter := srv.pinDiskWrite(cacheKey)
			defer unpinWriter()

			// Concurrent digest PrepareImage gets HEAD 200, misses .sha256, falls back to manifest GET 404.
			if _, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
				ImageRef: digestRef, LeaseId: "lease-reader", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
			}); err == nil {
				t.Fatal("PrepareImage unexpectedly succeeded on manifest GET 404")
			}

			// First writer's staged files must remain intact while unpinWriter is held.
			if _, err := os.Stat(bootPath); err != nil {
				t.Fatalf("staged .boot deleted out from under active writer: %v", err)
			}
			if _, err := os.Stat(cfgPath); err != nil {
				t.Fatalf("staged .config.json deleted out from under active writer: %v", err)
			}
		})
	}
}
