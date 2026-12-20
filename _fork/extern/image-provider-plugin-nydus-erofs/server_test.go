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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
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

	// 1. Corrupt cached bootPath must be deleted and re-downloaded cleanly.
	bootsDir := filepath.Join(cacheDir, "boots")
	if err := os.MkdirAll(bootsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bootPath := filepath.Join(bootsDir, imgData.manifestHex+".boot")
	cfgPath := filepath.Join(bootsDir, imgData.manifestHex+".config.json")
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
	registered, ok := root.Get(imgData.manifestHex + ".erofs")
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
	if got := store.auth.AuthHeaderForDigest(context.Background(), imgData.manifestHex, imgData.host, false); got != "Bearer tok-refreshed" {
		t.Fatalf("refreshed auth = %q, want Bearer tok-refreshed", got)
	}

	// 6. Releasing 1 of 2 leases keeps image registered; releasing the last evicts image, closes BootFile, and removes disk files.
	if _, err := srv.ReleaseImage(context.Background(), &imageprovider.ReleaseImageRequest{LeaseId: "lease-1"}); err != nil {
		t.Fatalf("ReleaseImage(lease-1): %v", err)
	}
	if _, ok := root.Get(imgData.manifestHex + ".erofs"); !ok {
		t.Fatal("image evicted while lease-2 is still active")
	}
	if _, err := srv.ReleaseImage(context.Background(), &imageprovider.ReleaseImageRequest{LeaseId: "lease-2"}); err != nil {
		t.Fatalf("ReleaseImage(lease-2): %v", err)
	}
	if _, ok := root.Get(imgData.manifestHex + ".erofs"); ok {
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
	if _, ok := root.Get(imgData.manifestHex + ".erofs"); ok {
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
