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
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	"github.com/klauspost/compress/zstd"
	"go.uber.org/goleak"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"pgregory.net/rapid"
)

// runRapidBubble runs one rapid trial inside a fresh synctest bubble and
// forwards rapid's sentinel panics outside the bubble so shrinking still works.
// Assert through rt inside fn; use bt only for TempDir and Cleanup.
func runRapidBubble(t *testing.T, rt *rapid.T, fn func(bt *testing.T)) {
	t.Helper()
	const (
		kindNone = iota
		kindInvalid
		kindStop
		kindUnexpected
	)
	kind := kindNone
	var caught any
	synctest.Test(t, func(bt *testing.T) {
		defer func() {
			if r := recover(); r != nil {
				kind = kindUnexpected
				if typ := reflect.TypeOf(r); typ != nil && typ.PkgPath() == "pgregory.net/rapid" {
					switch typ.Name() {
					case "invalidData":
						kind = kindInvalid
					case "stopTest":
						kind = kindStop
					}
				}
				if kind == kindUnexpected {
					rt.Logf("panic inside synctest bubble: %v\n%s", r, debug.Stack())
				}
				caught = r
			}
		}()
		fn(bt)
	})
	switch kind {
	case kindInvalid:
		repanicRapidInvalid(caught)
	case kindStop:
		repanicRapidStop(caught)
	case kindUnexpected:
		repanicRapidUnexpected(caught)
	}
}

//go:noinline
func repanicRapidInvalid(v any) { panic(v) }

//go:noinline
func repanicRapidStop(v any) { panic(v) }

//go:noinline
func repanicRapidUnexpected(v any) { panic(v) }

type bodyTracker struct {
	opened atomic.Int64
	closed atomic.Int64
}

type trackedBody struct {
	r       io.Reader
	tracker *bodyTracker
	once    sync.Once
}

func (b *trackedBody) Read(p []byte) (int, error) { return b.r.Read(p) }

func (b *trackedBody) Close() error {
	b.once.Do(func() { b.tracker.closed.Add(1) })
	return nil
}

func (bt *bodyTracker) response(r *http.Request, code int, body []byte, hdrs map[string]string) *http.Response {
	bt.opened.Add(1)
	h := make(http.Header)
	for k, v := range hdrs {
		h.Set(k, v)
	}
	return &http.Response{
		StatusCode:    code,
		ContentLength: int64(len(body)),
		Header:        h,
		Body:          &trackedBody{r: bytes.NewReader(body), tracker: bt},
		Request:       r,
	}
}

func (bt *bodyTracker) assertAllClosed(t rapid.TB) {
	t.Helper()
	o, c := bt.opened.Load(), bt.closed.Load()
	if o != c {
		t.Fatalf("HTTP response body leak: opened=%d closed=%d", o, c)
	}
}

type leaseTestImage struct {
	testOCIImage
	blobID    string
	blobBytes []byte
	plain0    []byte
	plain1    []byte
}

func newLeaseTestImage(t *testing.T, id int) leaseTestImage {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	plain0 := fillPattern(256, 3, uint64(id)*10+1)
	plain1 := fillPattern(256, 3, uint64(id)*10+2)
	comp0 := enc.EncodeAll(plain0, nil)
	comp1 := enc.EncodeAll(plain1, nil)
	blobID := strings.Repeat(fmt.Sprintf("%x", id+1), 64)
	bootBytes, blobBytes := buildTestBootBytes(t, blobID, digestAlgoSha256, comp0, comp1, plain0, plain1)
	bootTar := makeBootstrapTarGz(t, bootBytes)
	bootSum := sha256.Sum256(bootTar)
	bootHex := hex.EncodeToString(bootSum[:])

	cfgRaw := []byte(fmt.Sprintf(`{"config":{"Cmd":["/bin/app","%d"]}}`, id))
	cfgSum := sha256.Sum256(cfgRaw)
	cfgHex := hex.EncodeToString(cfgSum[:])

	mf, err := json.Marshal(map[string]any{
		"config": map[string]any{"digest": "sha256:" + cfgHex},
		"layers": []map[string]any{{
			"mediaType":   "application/vnd.oci.image.layer.v1.tar+gzip",
			"digest":      "sha256:" + bootHex,
			"size":        len(bootTar),
			"annotations": map[string]string{"containerd.io/snapshot/nydus-bootstrap": "true"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	mSum := sha256.Sum256(mf)
	return leaseTestImage{
		testOCIImage: testOCIImage{
			host:        "reg.example",
			repo:        "proj/app",
			manifestRaw: mf,
			manifestHex: hex.EncodeToString(mSum[:]),
			configRaw:   cfgRaw,
			configHex:   cfgHex,
			bootTarGz:   bootTar,
			bootTarHex:  bootHex,
		},
		blobID:    blobID,
		blobBytes: blobBytes,
		plain0:    plain0,
		plain1:    plain1,
	}
}

func TestLeaseLifecycleProperty(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	defer goleak.VerifyNone(t, ignore)
	fdBefore := snapshotOpenFDs(t)

	imgs := []leaseTestImage{
		newLeaseTestImage(t, 0),
		newLeaseTestImage(t, 1),
		newLeaseTestImage(t, 2),
	}
	nonNydusRaw, nonNydusHex := newNonNydusManifest(t)
	const (
		host          = "reg.example"
		repo          = "proj/app"
		maxCacheBytes = 512 * 1024
	)

	var (
		hitPrepare     int
		hitIdempotent  int
		hitConflict    int
		hitTag         int
		hitEvict       int
		hitCancel      int
		hitCancelWon   int
		hitDupRelease  int
		hitFailRelease int
		hitReconcile   int
		hitOrphan      int
		hitRefresh     int
		hitPinSole     int
		hitError       int
		hitTamper      int
		hitNonNydus    int
		hitRead        int
		hitReqDigest   int
	)
	wantAuthRefresh := func(explicit bool) imageprovider.AuthRefresh {
		if explicit {
			return imageprovider.AuthRefresh_AUTH_REFRESH_REQUIRED
		}
		return imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED
	}

	rapid.Check(t, func(rt *rapid.T) {
		runRapidBubble(t, rt, func(st *testing.T) {
			bt := &bodyTracker{}
			var failManifest atomic.Int32
			var tamperManifest atomic.Bool

			store := newBlobStoreWithOptions(BlobStoreOptions{
				ChunkCacheBytes:  1 << 20,
				WindowCacheBytes: 1 << 20,
				MaxCacheBytes:    maxCacheBytes,
				WindowSizeBytes:  512,
				UpstreamScheme:   "https",
			})
			store.httpClient = &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if err := r.Context().Err(); err != nil {
						return nil, err
					}
					if strings.Contains(r.URL.Path, "/manifests/") {
						if code := failManifest.Load(); code != 0 {
							return bt.response(r, int(code), []byte("fail"), nil), nil
						}
						if strings.HasSuffix(r.URL.Path, "/sha256:"+nonNydusHex) {
							body := nonNydusRaw
							if r.Method == http.MethodHead {
								body = nil
							}
							return bt.response(r, http.StatusOK, body, map[string]string{"Docker-Content-Digest": "sha256:" + nonNydusHex}), nil
						}
						for i, im := range imgs {
							if strings.HasSuffix(r.URL.Path, "/sha256:"+im.manifestHex) ||
								strings.HasSuffix(r.URL.Path, fmt.Sprintf("/t%d-a", i)) ||
								strings.HasSuffix(r.URL.Path, fmt.Sprintf("/t%d-b", i)) {
								body := im.manifestRaw
								if tamperManifest.Load() {
									body = imgs[(i+1)%len(imgs)].manifestRaw
								}
								if r.Method == http.MethodHead {
									body = nil
								}
								return bt.response(r, http.StatusOK, body, map[string]string{"Docker-Content-Digest": "sha256:" + im.manifestHex}), nil
							}
						}
						return bt.response(r, http.StatusNotFound, nil, nil), nil
					}
					for _, im := range imgs {
						switch {
						case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+im.configHex):
							return bt.response(r, http.StatusOK, im.configRaw, nil), nil
						case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+im.bootTarHex):
							return bt.response(r, http.StatusOK, im.bootTarGz, nil), nil
						case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+im.blobID):
							start, end, _, err := parseByteRange(r.Header.Get("Range"), 16<<20)
							if err != nil || start >= uint64(len(im.blobBytes)) {
								return bt.response(r, http.StatusRequestedRangeNotSatisfiable, nil, nil), nil
							}
							if end >= uint64(len(im.blobBytes)) {
								end = uint64(len(im.blobBytes)) - 1
							}
							return bt.response(r, http.StatusPartialContent, im.blobBytes[start:end+1], nil), nil
						}
					}
					return bt.response(r, http.StatusNotFound, nil, nil), nil
				}),
			}

			cacheDir := st.TempDir()
			mountDir := st.TempDir()
			root := newEROFSRoot(store)
			srv := newNydusEROFSServer(store, root, mountDir, cacheDir)

			type modelLease struct {
				ref       string
				key       string
				digestHex string
				authHdr   string
			}
			model := make(map[string]modelLease)
			pins := make(map[string][]func())
			seenRAFS := make(map[*RAFSImage]string)

			releaseAllPins := func() {
				for k, fns := range pins {
					for _, fn := range fns {
						fn()
					}
					delete(pins, k)
				}
			}
			defer func() {
				releaseAllPins()
				_, _ = srv.ReconcileImages(context.Background(), &imageprovider.ReconcileImagesRequest{})
				synctest.Wait()
			}()

			leaseIDs := []string{"l0", "l1", "l2", "l3", "l4"}
			steps := rapid.IntRange(1, 35).Draw(rt, "steps")
			for range steps {
				op := rapid.IntRange(0, 10).Draw(rt, "op")
				lid := rapid.SampledFrom(leaseIDs).Draw(rt, "lid")
				imgIdx := rapid.IntRange(0, len(imgs)-1).Draw(rt, "imgIdx")
				im := imgs[imgIdx]
				key := imageScopeKey(host, repo, im.manifestHex)
				digestRef := host + "/" + repo + "@sha256:" + im.manifestHex

				switch op {
				case 0, 1: // PrepareImage by digest or tag
					ref := digestRef
					if op == 1 {
						suffix := rapid.SampledFrom([]string{"a", "b"}).Draw(rt, "tagSuffix")
						ref = fmt.Sprintf("%s/%s:t%d-%s", host, repo, imgIdx, suffix)
						hitTag++
					}
					tok := rapid.SampledFrom([]string{"", "tok-1", "tok-2"}).Draw(rt, "tok")
					var auth *imageprovider.RegistryAuth
					hdr := ""
					if tok != "" {
						auth = &imageprovider.RegistryAuth{RegistryToken: tok}
						hdr = "Bearer " + tok
					}
					if prev, ok := model[lid]; ok && prev.ref == ref {
						// Retry with the lease's current credential.
						hdr = prev.authHdr
						auth = nil
						if hdr != "" {
							auth = &imageprovider.RegistryAuth{RegistryToken: strings.TrimPrefix(hdr, "Bearer ")}
						}
					}
					var reqDigests []string
					if rapid.Bool().Draw(rt, "withReqDigest") {
						reqDigests = []string{"sha256:" + im.manifestHex}
						hitReqDigest++
					}
					resp, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
						ImageRef:             ref,
						LeaseId:              lid,
						Form:                 imageprovider.LayerForm_LAYER_FORM_EROFS,
						Auth:                 auth,
						RequiredErofsDigests: reqDigests,
					})
					if prev, ok := model[lid]; ok {
						if prev.ref != ref {
							hitConflict++
							if status.Code(err) != codes.AlreadyExists {
								rt.Fatalf("conflicting PrepareImage(%s) = %v, want AlreadyExists", lid, err)
							}
						} else {
							hitIdempotent++
							if err != nil {
								rt.Fatalf("idempotent PrepareImage(%s) failed: %v", lid, err)
							}
							if resp.GetImageDigest() != "sha256:"+prev.digestHex {
								rt.Fatalf("idempotent digest = %q, want sha256:%s", resp.GetImageDigest(), prev.digestHex)
							}
							if want := wantAuthRefresh(prev.authHdr != ""); resp.GetAuthRefresh() != want {
								rt.Fatalf("idempotent PrepareImage AuthRefresh = %v, want %v", resp.GetAuthRefresh(), want)
							}
						}
					} else {
						if err != nil {
							rt.Fatalf("PrepareImage(%s, %s) failed: %v", lid, ref, err)
						}
						if resp.GetImageDigest() != "sha256:"+im.manifestHex {
							rt.Fatalf("PrepareImage digest = %q, want sha256:%s", resp.GetImageDigest(), im.manifestHex)
						}
						if want := wantAuthRefresh(hdr != ""); resp.GetAuthRefresh() != want {
							rt.Fatalf("PrepareImage AuthRefresh = %v, want %v", resp.GetAuthRefresh(), want)
						}
						hitPrepare++
						model[lid] = modelLease{ref: ref, key: key, digestHex: im.manifestHex, authHdr: hdr}
						if p := srv.byKey[key]; p != nil {
							seenRAFS[p.rafs] = key
						}
					}

				case 2: // PrepareImage with rejected input or non-Nydus or manifest error
					kind := rapid.IntRange(0, 4).Draw(rt, "errKind")
					freshLID := "err-lease"
					switch kind {
					case 0:
						_, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
							ImageRef: digestRef, LeaseId: freshLID, Form: imageprovider.LayerForm_LAYER_FORM_DIRS,
						})
						if status.Code(err) != codes.Unimplemented {
							rt.Fatalf("wrong form = %v, want Unimplemented", err)
						}
						hitError++
					case 1:
						badReq := []string{"sha256:" + strings.Repeat("f", 64)}
						if rapid.Bool().Draw(rt, "twoReqDigests") {
							badReq = []string{"sha256:" + im.manifestHex, "sha256:" + im.manifestHex}
						}
						_, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
							ImageRef: digestRef, LeaseId: freshLID, Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
							RequiredErofsDigests: badReq,
						})
						if status.Code(err) != codes.FailedPrecondition {
							rt.Fatalf("bad required digest = %v, want FailedPrecondition", err)
						}
						hitError++
					case 2:
						_, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
							ImageRef: host + "/" + repo + "@sha256:" + nonNydusHex,
							LeaseId:  freshLID, Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
						})
						if status.Code(err) != codes.FailedPrecondition {
							rt.Fatalf("non-nydus = %v, want FailedPrecondition", err)
						}
						hitNonNydus++
					case 3:
						code := rapid.SampledFrom([]int32{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound}).Draw(rt, "httpErr")
						failManifest.Store(code)
						_, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
							ImageRef: digestRef, LeaseId: freshLID, Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
						})
						failManifest.Store(0)
						if err == nil {
							rt.Fatalf("PrepareImage succeeded on HTTP %d", code)
						}
						hitError++
					case 4:
						if _, cached := srv.byKey[key]; !cached {
							tamperManifest.Store(true)
							_, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
								ImageRef: digestRef, LeaseId: freshLID, Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
							})
							tamperManifest.Store(false)
							if status.Code(err) != codes.Internal {
								rt.Fatalf("tampered manifest PrepareImage = %v, want Internal", err)
							}
							hitTamper++
							hitError++
						}
					}

				case 3: // Canceled PrepareImage
					cancelRef := digestRef
					if rapid.Bool().Draw(rt, "cancelTag") {
						cancelRef = fmt.Sprintf("%s/%s:t%d-a", host, repo, imgIdx)
					}
					ctx, cancel := context.WithCancel(context.Background())
					cancel()
					_, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
						ImageRef: cancelRef, LeaseId: "cancel-lease", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
					})
					if err == nil {
						// In case DoChan won the select before ctx.Done(), release it cleanly.
						hitCancelWon++
						_, _ = srv.ReleaseImage(context.Background(), &imageprovider.ReleaseImageRequest{LeaseId: "cancel-lease"})
					} else {
						hitCancel++
					}
					synctest.Wait()

				case 4, 5: // ReleaseImage (valid or duplicate/unknown)
					prev, existed := model[lid]
					_, wasLive := srv.byKey[prev.key]
					relForm := rapid.SampledFrom([]imageprovider.LayerForm{
						imageprovider.LayerForm_LAYER_FORM_EROFS,
						imageprovider.LayerForm_LAYER_FORM_UNSPECIFIED,
					}).Draw(rt, "relForm")
					relDigest := ""
					if existed && rapid.Bool().Draw(rt, "withRelDigest") {
						relDigest = "sha256:" + prev.digestHex
					}
					if _, err := srv.ReleaseImage(context.Background(), &imageprovider.ReleaseImageRequest{
						LeaseId:     lid,
						Form:        relForm,
						ImageDigest: relDigest,
					}); err != nil {
						rt.Fatalf("ReleaseImage(%s): %v", lid, err)
					}
					if existed {
						delete(model, lid)
						_, stillLive := srv.byKey[prev.key]
						if wasLive && !stillLive {
							hitEvict++
						} else if wasLive && stillLive && len(pins[prev.key]) > 0 {
							otherHolder := false
							for _, ml := range model {
								if ml.key == prev.key {
									otherHolder = true
									break
								}
							}
							if !otherHolder {
								hitPinSole++
							}
						}
					} else {
						hitDupRelease++
					}

				case 6: // Failed ReleaseImage (empty ID, wrong digest, or wrong form)
					if _, existed := model[lid]; existed {
						req := &imageprovider.ReleaseImageRequest{LeaseId: lid}
						if rapid.Bool().Draw(rt, "badDigest") {
							req.ImageDigest = "sha256:" + strings.Repeat("e", 64)
						} else {
							req.Form = imageprovider.LayerForm_LAYER_FORM_DIRS
						}
						if _, err := srv.ReleaseImage(context.Background(), req); status.Code(err) != codes.InvalidArgument {
							rt.Fatalf("mismatched ReleaseImage = %v, want InvalidArgument", err)
						}
						hitFailRelease++
					} else {
						if _, err := srv.ReleaseImage(context.Background(), &imageprovider.ReleaseImageRequest{}); status.Code(err) != codes.InvalidArgument {
							rt.Fatalf("empty ReleaseImage = %v, want InvalidArgument", err)
						}
						hitFailRelease++
					}

				case 7: // ReconcileImages with unique lease IDs plus ignored junk entries
					// Duplicate lease_id handling is tracked in bug_repro_test.go.
					var active []*imageprovider.ActiveLease
					nextModel := make(map[string]modelLease)
					for _, id := range leaseIDs {
						ml, ok := model[id]
						if !ok {
							continue
						}
						if rapid.Bool().Draw(rt, "keep") {
							active = append(active, &imageprovider.ActiveLease{
								LeaseId:     id,
								ImageRef:    ml.ref,
								ImageDigest: "sha256:" + ml.digestHex,
								Form:        imageprovider.LayerForm_LAYER_FORM_EROFS,
							})
							nextModel[id] = ml
						}
					}
					// Ignored entries: non-EROFS, empty lease ID, invalid digest.
					active = append(active,
						&imageprovider.ActiveLease{LeaseId: "dirs-1", ImageRef: digestRef, ImageDigest: "sha256:" + im.manifestHex, Form: imageprovider.LayerForm_LAYER_FORM_DIRS},
						&imageprovider.ActiveLease{LeaseId: "", ImageRef: digestRef, ImageDigest: "sha256:" + im.manifestHex, Form: imageprovider.LayerForm_LAYER_FORM_EROFS},
						&imageprovider.ActiveLease{LeaseId: "bad-dig", ImageRef: digestRef, ImageDigest: "sha256:bad", Form: imageprovider.LayerForm_LAYER_FORM_EROFS},
					)
					if rapid.Bool().Draw(rt, "plantOrphan") {
						orphanKey := strings.Repeat("d", 64)
						if _, inUse := srv.byKey[orphanKey]; !inUse {
							bootsDir := filepath.Join(cacheDir, "boots")
							if err := os.MkdirAll(bootsDir, 0o755); err != nil {
								rt.Fatalf("MkdirAll boots: %v", err)
							}
							for _, suffix := range []string{".boot", ".config.json"} {
								if err := os.WriteFile(filepath.Join(bootsDir, orphanKey+suffix), []byte("orphan"), 0o600); err != nil {
									rt.Fatalf("write orphan %s: %v", suffix, err)
								}
							}
							hitOrphan++
						}
					}
					if _, err := srv.ReconcileImages(context.Background(), &imageprovider.ReconcileImagesRequest{ActiveLeases: active}); err != nil {
						rt.Fatalf("ReconcileImages: %v", err)
					}
					model = nextModel
					hitReconcile++

				case 8: // RefreshAuth
					tok := rapid.SampledFrom([]string{"", "tok-new-1", "tok-new-2"}).Draw(rt, "newTok")
					var auth *imageprovider.RegistryAuth
					hdr := ""
					if tok != "" {
						auth = &imageprovider.RegistryAuth{RegistryToken: tok}
						hdr = "Bearer " + tok
					}
					resp, err := srv.RefreshAuth(context.Background(), &imageprovider.RefreshAuthRequest{LeaseId: lid, Auth: auth})
					if ml, ok := model[lid]; ok {
						if err != nil {
							rt.Fatalf("RefreshAuth(%s): %v", lid, err)
						}
						if want := wantAuthRefresh(hdr != ""); resp.GetAuthRefresh() != want {
							rt.Fatalf("RefreshAuth mode = %v, want %v", resp.GetAuthRefresh(), want)
						}
						ml.authHdr = hdr
						model[lid] = ml
						hitRefresh++
					} else if status.Code(err) != codes.NotFound {
						rt.Fatalf("RefreshAuth(unknown %s) = %v, want NotFound", lid, err)
					}

				case 9: // Pin or unpin a prepared digest
					if len(pins[key]) > 0 && rapid.Bool().Draw(rt, "unpin") {
						fn := pins[key][0]
						pins[key] = pins[key][1:]
						if len(pins[key]) == 0 {
							delete(pins, key)
						}
						fn()
						fn() // unpin must be idempotent
					} else if _, ok := srv.byKey[key]; ok {
						pins[key] = append(pins[key], srv.pinDigest(key))
					}

				case 10: // Read a live image through FUSE
					if _, ok := srv.byKey[key]; ok {
						name := key + ".erofs"
						node := &erofsFileNode{root: root, store: store, name: name, ino: stableIno(name)}
						buf := make([]byte, 256)
						res, errno := node.Read(context.Background(), nil, buf, 4*erofsBlockSize)
						if errno != 0 {
							rt.Fatalf("FUSE Read(live) errno = %v", errno)
						}
						got, _ := res.Bytes(nil)
						if !bytes.Equal(got, im.plain0) {
							rt.Fatal("FUSE Read(live) content mismatch")
						}
						hitRead++
					}
				}

				// Wait for any detached singleflight goroutines before checking invariants.
				synctest.Wait()

				// Check invariants against independent model.
				wantCounts := make(map[string]int)
				for _, ml := range model {
					wantCounts[ml.key]++
				}
				wantLive := make(map[string]bool)
				for k := range wantCounts {
					wantLive[k] = true
				}
				for k, fns := range pins {
					if len(fns) > 0 {
						wantLive[k] = true
					}
				}

				var (
					liveRAFS  map[*RAFSImage]bool
					byKeyRAFS map[string]*RAFSImage
				)
				func() {
					srv.mu.RLock()
					defer srv.mu.RUnlock()
					if len(srv.leases) != len(model) {
						rt.Fatalf("leases len = %d, want %d", len(srv.leases), len(model))
					}
					for id, ml := range model {
						rec, ok := srv.leases[id]
						if !ok || rec.imageRef != ml.ref || rec.cacheKey != ml.key ||
							rec.digestHex != ml.digestHex || rec.form != imageprovider.LayerForm_LAYER_FORM_EROFS ||
							rec.explicit != (ml.authHdr != "") {
							rt.Fatalf("leases[%s] = %+v (ok=%v), want ref=%q key=%s digest=%s explicit=%v",
								id, rec, ok, ml.ref, ml.key, ml.digestHex, ml.authHdr != "")
						}
					}
					for k, n := range srv.digestRefCount {
						if n < 0 {
							rt.Fatalf("negative digestRefCount[%s] = %d", k, n)
						}
						if n != wantCounts[k] {
							rt.Fatalf("digestRefCount[%s] = %d, want %d", k, n, wantCounts[k])
						}
						if n == 0 && len(pins[k]) == 0 {
							rt.Fatalf("stale zero digestRefCount[%s]", k)
						}
					}
					for k, want := range wantCounts {
						if got := srv.digestRefCount[k]; got != want {
							rt.Fatalf("digestRefCount[%s] = %d, want %d", k, got, want)
						}
					}
					if len(srv.inFlightPrep) != len(pins) {
						rt.Fatalf("inFlightPrep len = %d, want %d", len(srv.inFlightPrep), len(pins))
					}
					for k, fns := range pins {
						if got := srv.inFlightPrep[k]; got != len(fns) {
							rt.Fatalf("inFlightPrep[%s] = %d, want %d", k, got, len(fns))
						}
					}
					if len(srv.byKey) != len(wantLive) {
						rt.Fatalf("byKey len = %d, want %d", len(srv.byKey), len(wantLive))
					}
					liveRAFS = make(map[*RAFSImage]bool, len(srv.byKey))
					byKeyRAFS = make(map[string]*RAFSImage, len(srv.byKey))
					for k, p := range srv.byKey {
						if !wantLive[k] {
							rt.Fatalf("unexpected live key %s in byKey", k)
						}
						liveRAFS[p.rafs] = true
						byKeyRAFS[k] = p.rafs
						seenRAFS[p.rafs] = k
					}
					if len(srv.notNydus) > maxNotNydusEntries {
						rt.Fatalf("notNydus len = %d > %d", len(srv.notNydus), maxNotNydusEntries)
					}
				}()

				// FUSE root keys and pointers match byKey.
				func() {
					root.mu.RLock()
					defer root.mu.RUnlock()
					if len(root.images) != len(byKeyRAFS) {
						rt.Fatalf("root.images len = %d, want %d", len(root.images), len(byKeyRAFS))
					}
					for k, rafs := range byKeyRAFS {
						if got := root.images[k+".erofs"]; got != rafs {
							rt.Fatalf("root.images[%s.erofs] = %p, want %p", k, got, rafs)
						}
					}
				}()

				// Live RAFSImages are readable; evicted RAFSImages are closed.
				var sb [4]byte
				for r := range seenRAFS {
					_, rerr := r.ReadBootAt(sb[:], 1024)
					if liveRAFS[r] && rerr != nil {
						rt.Fatalf("live RAFSImage ReadBootAt failed: %v", rerr)
					}
					if !liveRAFS[r] && !errors.Is(rerr, os.ErrClosed) {
						rt.Fatalf("evicted RAFSImage not closed: err=%v", rerr)
					}
				}

				// Disk cache matches wantLive with no temp files or orphans.
				bootsDir := filepath.Join(cacheDir, "boots")
				onDisk := make(map[string]bool)
				entries, rerr := os.ReadDir(bootsDir)
				if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
					rt.Fatalf("ReadDir(%s): %v", bootsDir, rerr)
				}
				for _, e := range entries {
					name := e.Name()
					if strings.HasSuffix(name, ".tmp") {
						rt.Fatalf("leftover temp file %q", name)
					}
					var base string
					switch {
					case strings.HasSuffix(name, ".boot"):
						base = strings.TrimSuffix(name, ".boot")
					case strings.HasSuffix(name, ".config.json"):
						base = strings.TrimSuffix(name, ".config.json")
					default:
						rt.Fatalf("unexpected cache file %q", name)
					}
					if !wantLive[base] {
						rt.Fatalf("orphaned cache file %q", name)
					}
					onDisk[name] = true
				}
				for k := range wantLive {
					if !onDisk[k+".boot"] || !onDisk[k+".config.json"] {
						rt.Fatalf("missing disk cache file for live key %s (boot=%v cfg=%v)",
							k, onDisk[k+".boot"], onDisk[k+".config.json"])
					}
				}

				// authManager matches model in both directions with no empty inner sets.
				func() {
					store.auth.mu.RLock()
					defer store.auth.mu.RUnlock()
					if len(store.auth.leaseHeaders) != len(model) {
						rt.Fatalf("auth.leaseHeaders len = %d, want %d", len(store.auth.leaseHeaders), len(model))
					}
					for id, ml := range model {
						rec, ok := store.auth.leaseHeaders[id]
						if !ok || rec.header != ml.authHdr || rec.digestHex != ml.key || rec.host != host {
							rt.Fatalf("auth.leaseHeaders[%s] = %+v (ok=%v), want hdr=%q key=%s host=%s",
								id, rec, ok, ml.authHdr, ml.key, host)
						}
					}
					if len(store.auth.digestLeases) != len(wantCounts) {
						rt.Fatalf("auth.digestLeases len = %d, want %d", len(store.auth.digestLeases), len(wantCounts))
					}
					for k, set := range store.auth.digestLeases {
						if len(set) == 0 || len(set) != wantCounts[k] {
							rt.Fatalf("auth.digestLeases[%s] len = %d, want %d", k, len(set), wantCounts[k])
						}
					}
					for id, ml := range model {
						if _, ok := store.auth.digestLeases[ml.key][id]; !ok {
							rt.Fatalf("auth.digestLeases[%s] missing lease %s", ml.key, id)
						}
					}
				}()

				if len(wantLive) == 0 && srv.TotalMetaBytes() != 0 {
					rt.Fatalf("TotalMetaBytes = %d with no live images", srv.TotalMetaBytes())
				}
				if got := store.chunkCache.Bytes() + store.windowCache.Bytes(); got > maxCacheBytes {
					rt.Fatalf("cache bytes %d exceeded maxCacheBytes %d", got, maxCacheBytes)
				}
				bt.assertAllClosed(rt)
			}
		})
	})

	t.Logf("reach: prep=%d idem=%d conflict=%d tag=%d evict=%d cancel=%d cancelWon=%d dupRel=%d failRel=%d rec=%d orphan=%d ref=%d pinSole=%d err=%d tamper=%d nonNydus=%d read=%d reqDig=%d",
		hitPrepare, hitIdempotent, hitConflict, hitTag, hitEvict, hitCancel, hitCancelWon, hitDupRelease, hitFailRelease, hitReconcile, hitOrphan, hitRefresh, hitPinSole, hitError, hitTamper, hitNonNydus, hitRead, hitReqDigest)

	assertNoLeakedFDs(t, fdBefore)
}

func TestWaitForNoLeasesAndCanceledPrepareSynctest(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	defer goleak.VerifyNone(t, ignore)
	fdBefore := snapshotOpenFDs(t)

	im := newLeaseTestImage(t, 4)
	ref := im.host + "/" + im.repo + "@sha256:" + im.manifestHex

	synctest.Test(t, func(st *testing.T) {
		bt := &bodyTracker{}
		started := make(chan struct{})
		release := make(chan struct{})
		var gate atomic.Bool
		gate.Store(true)

		store := newBlobStoreWithOptions(BlobStoreOptions{UpstreamScheme: "https"})
		store.httpClient = &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/manifests/sha256:"+im.manifestHex):
					if gate.CompareAndSwap(true, false) {
						close(started)
						<-release
					}
					return bt.response(r, http.StatusOK, im.manifestRaw, nil), nil
				case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+im.configHex):
					return bt.response(r, http.StatusOK, im.configRaw, nil), nil
				case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+im.bootTarHex):
					return bt.response(r, http.StatusOK, im.bootTarGz, nil), nil
				default:
					return bt.response(r, http.StatusNotFound, nil, nil), nil
				}
			}),
		}

		cacheDir := st.TempDir()
		srv := newNydusEROFSServer(store, newEROFSRoot(store), st.TempDir(), cacheDir)

		// Empty WaitForNoLeases returns immediately.
		if err := srv.WaitForNoLeases(context.Background()); err != nil {
			st.Fatalf("WaitForNoLeases(empty): %v", err)
		}

		// Mid-flight cancel with no other waiter: detached fetch completes and evicts cleanly.
		ctx1, cancel1 := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			_, err := srv.PrepareImage(ctx1, &imageprovider.PrepareImageRequest{
				ImageRef: ref, LeaseId: "c1", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
			})
			errCh <- err
		}()
		<-started
		cancel1()
		if err := <-errCh; status.Code(err) != codes.Canceled {
			st.Fatalf("canceled PrepareImage = %v, want Canceled", err)
		}
		close(release)
		synctest.Wait()

		if len(srv.byKey) != 0 || len(srv.leases) != 0 || len(srv.inFlightPrep) != 0 {
			st.Fatalf("state leaked after canceled PrepareImage: byKey=%d leases=%d inFlight=%d",
				len(srv.byKey), len(srv.leases), len(srv.inFlightPrep))
		}
		if entries, err := os.ReadDir(filepath.Join(cacheDir, "boots")); err == nil && len(entries) != 0 {
			st.Fatalf("disk files leaked after canceled PrepareImage: %d entries", len(entries))
		}

		// WaitForNoLeases returns ctx.Err() on cancel and wakes on ReconcileImages(empty).
		if _, err := srv.PrepareImage(context.Background(), &imageprovider.PrepareImageRequest{
			ImageRef: ref, LeaseId: "w1", Form: imageprovider.LayerForm_LAYER_FORM_EROFS,
		}); err != nil {
			st.Fatalf("PrepareImage(w1): %v", err)
		}
		wctx, wcancel := context.WithCancel(context.Background())
		wErr := make(chan error, 1)
		go func() { wErr <- srv.WaitForNoLeases(wctx) }()
		synctest.Wait()
		wcancel()
		if err := <-wErr; !errors.Is(err, context.Canceled) {
			st.Fatalf("WaitForNoLeases(canceled) = %v, want context.Canceled", err)
		}

		go func() { wErr <- srv.WaitForNoLeases(context.Background()) }()
		synctest.Wait()
		if _, err := srv.ReconcileImages(context.Background(), &imageprovider.ReconcileImagesRequest{}); err != nil {
			st.Fatalf("ReconcileImages: %v", err)
		}
		if err := <-wErr; err != nil {
			st.Fatalf("WaitForNoLeases after ReconcileImages = %v", err)
		}

		// recordNotNydusLocked stays bounded at maxNotNydusEntries.
		srv.mu.Lock()
		for i := 0; i < maxNotNydusEntries+10; i++ {
			srv.recordNotNydusLocked(fmt.Sprintf("%064x", i))
			if len(srv.notNydus) > maxNotNydusEntries {
				srv.mu.Unlock()
				st.Fatalf("notNydus exceeded cap: %d", len(srv.notNydus))
			}
		}
		srv.mu.Unlock()

		synctest.Wait()
		bt.assertAllClosed(st)
	})

	assertNoLeakedFDs(t, fdBefore)
}

type refLRUItem struct {
	key  string
	val  []byte
	size int64
}

// refLRU is a slice-backed reference LRU with the most recent item at index 0.
type refLRU struct {
	maxSize int64
	curSize int64
	items   []refLRUItem
}

func refEntrySize(key string, val []byte) int64 {
	return int64(len(val)) + int64(len(key)) + 128
}

func refPerShard(budget int64) int64 {
	if budget <= 0 {
		return 0
	}
	return max(int64(1), budget/64)
}

func (r *refLRU) remove(key string) bool {
	for i, it := range r.items {
		if it.key == key {
			r.curSize -= it.size
			r.items = slices.Delete(r.items, i, i+1)
			return true
		}
	}
	return false
}

func (r *refLRU) get(key string) ([]byte, bool) {
	for i, it := range r.items {
		if it.key == key {
			copy(r.items[1:i+1], r.items[0:i])
			r.items[0] = it
			return it.val, true
		}
	}
	return nil, false
}

func (r *refLRU) put(key string, val []byte) (had, oversize, evicted bool) {
	if len(val) == 0 {
		return false, false, false
	}
	sz := refEntrySize(key, val)
	if r.maxSize <= 0 || sz > r.maxSize {
		had = r.remove(key)
		return had, true, false
	}
	had = r.remove(key)
	r.items = slices.Insert(r.items, 0, refLRUItem{key: key, val: slices.Clone(val), size: sz})
	r.curSize += sz
	for r.curSize > r.maxSize && len(r.items) > 0 {
		last := r.items[len(r.items)-1]
		r.items = r.items[:len(r.items)-1]
		r.curSize -= last.size
		evicted = true
	}
	return had, false, evicted
}

func checkLRUShard(rt *rapid.T, sh *lruShard, ref *refLRU, wantMax int64) {
	rt.Helper()
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.maxSize != wantMax {
		rt.Fatalf("shard maxSize = %d, want %d", sh.maxSize, wantMax)
	}
	if sh.curSize > sh.maxSize {
		rt.Fatalf("shard curSize = %d > maxSize %d", sh.curSize, sh.maxSize)
	}
	if sh.curSize != ref.curSize {
		rt.Fatalf("shard curSize = %d, want ref %d", sh.curSize, ref.curSize)
	}
	if sh.ll.Len() != len(sh.items) || sh.ll.Len() != len(ref.items) {
		rt.Fatalf("shard len list=%d map=%d, want ref %d", sh.ll.Len(), len(sh.items), len(ref.items))
	}
	var sum int64
	for el := sh.ll.Front(); el != nil; el = el.Next() {
		ent := el.Value.(*lruEntry)
		sum += refEntrySize(ent.key, ent.val)
	}
	if sum != sh.curSize {
		rt.Fatalf("shard curSize = %d, want computed sum %d", sh.curSize, sum)
	}
}

func TestShardedLRUAndBudgetProperty(t *testing.T) {
	t.Run("lru", func(t *testing.T) {
		var hitEvict, hitOversize, hitOverwrite, hitGetHit, hitGetMiss int
		rapid.Check(t, func(rt *rapid.T) {
			budget := rapid.SampledFrom([]int64{64 * 512, 64 * 512, 64 * 1024, 64 * 2048, -10, 0, 1, 63}).Draw(rt, "budget")
			wantMax := refPerShard(budget)
			lru := newShardedLRU(budget)
			ref := &refLRU{maxSize: wantMax}

			// Reuse a small set of keys in shards[0] to force eviction, promotion, and overwrite.
			var keys []string
			for i := 0; len(keys) < 6; i++ {
				k := fmt.Sprintf("k-%d", i)
				if lru.shardFor(k) == lru.shards[0] {
					keys = append(keys, k)
				}
			}
			lenGen := rapid.OneOf(rapid.IntRange(0, 300), rapid.IntRange(0, 600), rapid.IntRange(601, 2500))
			steps := rapid.IntRange(1, 40).Draw(rt, "steps")
			for range steps {
				k := rapid.SampledFrom(keys).Draw(rt, "key")
				if rapid.Bool().Draw(rt, "isPut") {
					n := lenGen.Draw(rt, "len")
					extra := rapid.IntRange(0, 512).Draw(rt, "extra")
					val := make([]byte, n, n+extra)
					if n > 0 {
						b0 := rapid.Byte().Draw(rt, "b0")
						val[0] = b0
						val[n-1] = b0 ^ 0x55
					}
					lru.Put(k, val)
					had, oversize, evicted := ref.put(k, val)
					if had {
						hitOverwrite++
					}
					if oversize {
						hitOversize++
					}
					if evicted {
						hitEvict++
					}
				} else {
					got, ok := lru.Get(k)
					want, wantOK := ref.get(k)
					if ok != wantOK {
						rt.Fatalf("Get(%q) ok=%v, want %v", k, ok, wantOK)
					}
					if ok {
						hitGetHit++
						if cap(got) != len(got) {
							rt.Fatalf("cached slice cap=%d != len=%d", cap(got), len(got))
						}
						if !bytes.Equal(got, want) {
							rt.Fatalf("stale cached value for %q", k)
						}
					} else {
						hitGetMiss++
					}
				}

				checkLRUShard(rt, lru.shards[0], ref, wantMax)
				if got, maxAllowed := lru.Bytes(), max(int64(0), budget); got > maxAllowed {
					rt.Fatalf("Bytes() = %d > budget %d", got, maxAllowed)
				}
			}
		})
		t.Logf("reach: evict=%d oversize=%d overwrite=%d getHit=%d getMiss=%d",
			hitEvict, hitOversize, hitOverwrite, hitGetHit, hitGetMiss)
	})

	t.Run("lru_multishard", func(t *testing.T) {
		var hitEvict, hitGetHit, maxShardsUsed int
		rapid.Check(t, func(rt *rapid.T) {
			budget := rapid.SampledFrom([]int64{64 * 512, 64 * 1024, 64 * 2048, 0, 1, 63}).Draw(rt, "budget")
			wantMax := refPerShard(budget)
			lru := newShardedLRU(budget)
			refs := make(map[*lruShard]*refLRU, len(lru.shards))
			for _, sh := range lru.shards {
				refs[sh] = &refLRU{maxSize: wantMax}
			}
			lenGen := rapid.OneOf(rapid.IntRange(0, 400), rapid.IntRange(401, 2200))
			steps := rapid.IntRange(1, 60).Draw(rt, "steps")
			for range steps {
				k := fmt.Sprintf("k-%d", rapid.IntRange(0, 127).Draw(rt, "keyIdx"))
				ref := refs[lru.shardFor(k)]
				if rapid.Bool().Draw(rt, "isPut") {
					n := lenGen.Draw(rt, "len")
					extra := rapid.IntRange(0, 128).Draw(rt, "extra")
					val := make([]byte, n, n+extra)
					if n > 0 {
						val[0] = rapid.Byte().Draw(rt, "b0")
					}
					lru.Put(k, val)
					if _, _, evicted := ref.put(k, val); evicted {
						hitEvict++
					}
				} else {
					got, ok := lru.Get(k)
					want, wantOK := ref.get(k)
					if ok != wantOK {
						rt.Fatalf("Get(%q) ok=%v, want %v", k, ok, wantOK)
					}
					if ok {
						hitGetHit++
						if cap(got) != len(got) || !bytes.Equal(got, want) {
							rt.Fatalf("Get(%q) mismatch (len=%d cap=%d)", k, len(got), cap(got))
						}
					}
				}

				var wantLen, shardsUsed int
				var wantBytes int64
				for _, sh := range lru.shards {
					sr := refs[sh]
					checkLRUShard(rt, sh, sr, wantMax)
					wantLen += len(sr.items)
					wantBytes += sr.curSize
					if len(sr.items) > 0 {
						shardsUsed++
					}
				}
				if shardsUsed > maxShardsUsed {
					maxShardsUsed = shardsUsed
				}
				if got := lru.Len(); got != wantLen {
					rt.Fatalf("Len() = %d, want %d", got, wantLen)
				}
				if got := lru.Bytes(); got != wantBytes || got > max(int64(0), budget) {
					rt.Fatalf("Bytes() = %d, want %d (budget %d)", got, wantBytes, budget)
				}
			}
		})
		t.Logf("reach: evict=%d getHit=%d maxShardsUsed=%d", hitEvict, hitGetHit, maxShardsUsed)
	})

	// Verify scaleCacheBudgets and computeMemoryBudget against math/big (no overflow).
	// containerLimitBytes in {1, 2} rounds safeCacheCap to 0 and is tracked in bug_repro_test.go.
	t.Run("budget", func(t *testing.T) {
		refScale := func(c, w, m int64) (int64, int64, bool) {
			cc := max(int64(0), c)
			cw := max(int64(0), w)
			if m <= 0 {
				return cc, cw, false
			}
			bc, bw, bm := big.NewInt(cc), big.NewInt(cw), big.NewInt(m)
			total := new(big.Int).Add(bc, bw)
			if total.Cmp(bm) <= 0 {
				return cc, cw, false
			}
			sc := new(big.Int).Quo(new(big.Int).Mul(bc, bm), total)
			sw := new(big.Int).Sub(bm, sc)
			return sc.Int64(), sw.Int64(), true
		}
		valGen := rapid.OneOf(
			rapid.SampledFrom([]int64{math.MinInt64, math.MinInt64 + 1, -1, 0, 1, 1024, math.MaxInt64 - 1, math.MaxInt64}),
			rapid.Int64Range(0, 1<<34),
			rapid.Int64Range(math.MaxInt64/2, math.MaxInt64),
		)
		limGen := rapid.OneOf(
			rapid.SampledFrom([]int64{math.MinInt64, -1, 0, 3, 4, 100, math.MaxInt64 - 1, math.MaxInt64}),
			rapid.Int64Range(3, 1<<36),
			rapid.Int64Range(math.MaxInt64/2, math.MaxInt64),
		)

		var hitSumOv, hitLimOv, hitScaled, hitUnscaled, hitLimNonPos int
		rapid.Check(t, func(rt *rapid.T) {
			c := valGen.Draw(rt, "chunk")
			w := valGen.Draw(rt, "win")
			m := valGen.Draw(rt, "max")
			if c > 0 && w > 0 && c > math.MaxInt64-w {
				hitSumOv++
			}
			wantSC, wantSW, scaled := refScale(c, w, m)
			if scaled {
				hitScaled++
			} else {
				hitUnscaled++
			}
			sc, sw := scaleCacheBudgets(c, w, m)
			if sc < 0 || sw < 0 || sc != wantSC || sw != wantSW {
				rt.Fatalf("scaleCacheBudgets(%d, %d, %d) = (%d, %d), want (%d, %d)",
					c, w, m, sc, sw, wantSC, wantSW)
			}

			lim := limGen.Draw(rt, "lim")
			var wantML int64
			eff := m
			if lim > 0 {
				if lim > math.MaxInt64/65 {
					hitLimOv++
				}
				wantML = new(big.Int).Quo(new(big.Int).Mul(big.NewInt(lim), big.NewInt(65)), big.NewInt(100)).Int64()
				wantSafe := new(big.Int).Quo(new(big.Int).Mul(big.NewInt(lim), big.NewInt(40)), big.NewInt(100)).Int64()
				if eff <= 0 || wantSafe < eff {
					eff = wantSafe
				}
			} else {
				hitLimNonPos++
			}
			wantCC, wantCW, _ := refScale(c, w, eff)
			cc, cw, ml := computeMemoryBudget(lim, c, w, m)
			if cc < 0 || cw < 0 || cc != wantCC || cw != wantCW || ml != wantML {
				rt.Fatalf("computeMemoryBudget(%d, %d, %d, %d) = (%d, %d, %d), want (%d, %d, %d)",
					lim, c, w, m, cc, cw, ml, wantCC, wantCW, wantML)
			}
		})
		t.Logf("reach: sumOv=%d limOv=%d scaled=%d unscaled=%d limNonPos=%d",
			hitSumOv, hitLimOv, hitScaled, hitUnscaled, hitLimNonPos)
	})
}

func TestBlobStoreHTTPBodyCloseAndRetrySynctest(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	defer goleak.VerifyNone(t, ignore)

	synctest.Test(t, func(st *testing.T) {
		bt := &bodyTracker{}
		var upSeq []struct {
			code int
			body []byte
			hdrs map[string]string
		}
		var upIdx atomic.Int64
		var mirrorCode atomic.Int32
		var mirrorBody []byte

		const host = "us-central1-docker.pkg.dev"
		store := newBlobStoreWithOptions(BlobStoreOptions{
			ChunkCacheBytes:     0,
			WindowCacheBytes:    0,
			WindowSizeBytes:     16,
			BlobMirrorURLs:      []string{"https://mirror.example"},
			BlobMirrorHosts:     []string{host},
			AllowAmbientGCEAuth: true,
		})
		store.httpClient = &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "metadata.google.internal" {
					return bt.response(r, http.StatusOK, []byte(`{"access_token":"tok","expires_in":3600}`), nil), nil
				}
				i := int(upIdx.Add(1) - 1)
				if i >= len(upSeq) {
					return bt.response(r, http.StatusNotFound, []byte("end"), nil), nil
				}
				item := upSeq[i]
				return bt.response(r, item.code, item.body, item.hdrs), nil
			}),
		}
		store.auth.httpClient = store.httpClient
		store.mirrorClient = &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return bt.response(r, int(mirrorCode.Load()), mirrorBody, nil), nil
			}),
		}

		dHex := strings.Repeat("1", 64)
		blobID := strings.Repeat("a", 64)

		// 1. Warmup closes body.
		upSeq = []struct {
			code int
			body []byte
			hdrs map[string]string
		}{{http.StatusOK, []byte("{}"), nil}}
		upIdx.Store(0)
		store.Warmup(context.Background(), host)
		bt.assertAllClosed(st)

		// 2. Mirror hit, mirror 502 fallback, mirror oversized, mirror 200 on non-zero range.
		mirrorCode.Store(http.StatusPartialContent)
		mirrorBody = bytes.Repeat([]byte("M"), 16)
		if _, err := store.fetchWindow(context.Background(), dHex, host, "p/r", blobID, 32, 0); err != nil {
			st.Fatalf("mirror hit: %v", err)
		}

		mirrorCode.Store(http.StatusBadGateway)
		mirrorBody = []byte("bad")
		upSeq = []struct {
			code int
			body []byte
			hdrs map[string]string
		}{
			{http.StatusUnauthorized, []byte("unauth"), nil},
			{http.StatusTooManyRequests, []byte("slow"), map[string]string{"Retry-After": "1"}},
			{http.StatusInternalServerError, []byte("err"), nil},
			{http.StatusServiceUnavailable, []byte("busy"), nil},
			{http.StatusPartialContent, bytes.Repeat([]byte("U"), 16), nil},
		}
		upIdx.Store(0)
		if _, err := store.fetchWindow(context.Background(), dHex, host, "p/r", blobID, 32, 0); err != nil {
			st.Fatalf("retry fetchWindow: %v", err)
		}

		mirrorCode.Store(http.StatusPartialContent)
		mirrorBody = bytes.Repeat([]byte("X"), 32) // oversized
		upSeq = []struct {
			code int
			body []byte
			hdrs map[string]string
		}{{http.StatusPartialContent, bytes.Repeat([]byte("Y"), 32), nil}}
		upIdx.Store(0)
		if _, err := store.fetchWindow(context.Background(), dHex, host, "p/r", blobID, 32, 0); err == nil {
			st.Fatal("expected error for oversized window")
		}

		mirrorCode.Store(http.StatusOK)
		mirrorBody = bytes.Repeat([]byte("Z"), 16)
		upSeq = []struct {
			code int
			body []byte
			hdrs map[string]string
		}{{http.StatusOK, bytes.Repeat([]byte("Z"), 16), nil}}
		upIdx.Store(0)
		if _, err := store.fetchWindow(context.Background(), dHex, host, "p/r", blobID, 32, 1); err == nil {
			st.Fatal("expected error for 200 OK on non-zero range")
		}

		for _, code := range []int{http.StatusForbidden, http.StatusNotFound} {
			mirrorCode.Store(http.StatusNotFound)
			mirrorBody = nil
			upSeq = []struct {
				code int
				body []byte
				hdrs map[string]string
			}{{code, []byte("nope"), nil}}
			upIdx.Store(0)
			if _, err := store.fetchWindow(context.Background(), dHex, host, "p/r", blobID, 32, 0); err == nil {
				st.Fatalf("expected error for HTTP %d", code)
			}
		}

		synctest.Wait()
		bt.assertAllClosed(st)
	})
}
