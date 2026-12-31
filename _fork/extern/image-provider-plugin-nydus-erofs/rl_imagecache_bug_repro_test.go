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
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func newImageCacheReproServer(t *testing.T, im leaseTestImage) (*nydusEROFSServer, string) {
	t.Helper()
	store := newBlobStoreWithOptions(BlobStoreOptions{UpstreamScheme: "https"})
	store.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if err := r.Context().Err(); err != nil {
				return nil, err
			}
			switch {
			case strings.HasSuffix(r.URL.Path, "/manifests/sha256:"+im.manifestHex):
				body := im.manifestRaw
				if r.Method == http.MethodHead {
					body = nil
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
			case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+im.configHex):
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(im.configRaw)), Request: r}, nil
			case strings.HasSuffix(r.URL.Path, "/blobs/sha256:"+im.bootTarHex):
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(im.bootTarGz)), Request: r}, nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
			}
		}),
	}
	root := newEROFSRoot(store)
	srv := newNydusEROFSServer(store, root, t.TempDir(), t.TempDir())
	t.Cleanup(func() {
		_, _ = srv.ReconcileImages(context.Background(), &imageprovider.ReconcileImagesRequest{})
	})
	return srv, im.host + "/" + im.repo + "@sha256:" + im.manifestHex
}

// PrepareImage does not update existing.explicit when preparing an already
// reconciled (unprepared) lease with explicit credentials, so the first call
// returns AUTH_REFRESH_REQUIRED and an identical retry returns
// AUTH_REFRESH_NOT_NEEDED.
func TestBugRepro_PrepareImageReconciledLeaseDropsExplicitFlag(t *testing.T) {
	im := newLeaseTestImage(t, 31)
	srv, ref := newImageCacheReproServer(t, im)
	ctx := t.Context()

	if _, err := srv.ReconcileImages(ctx, &imageprovider.ReconcileImagesRequest{
		ActiveLeases: []*imageprovider.ActiveLease{{
			LeaseId:     "l1",
			ImageRef:    ref,
			ImageDigest: "sha256:" + im.manifestHex,
			Form:        imageprovider.LayerForm_LAYER_FORM_EROFS,
		}},
	}); err != nil {
		t.Fatal(err)
	}

	req := &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "l1",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
		Auth: &imageprovider.RegistryAuth{
			ServerAddress: im.host,
			RegistryToken: "tok-1",
		},
	}
	first, err := srv.PrepareImage(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if first.GetAuthRefresh() != imageprovider.AuthRefresh_AUTH_REFRESH_REQUIRED {
		t.Fatalf("first PrepareImage AuthRefresh = %v, want AUTH_REFRESH_REQUIRED", first.GetAuthRefresh())
	}

	retry, err := srv.PrepareImage(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if retry.GetAuthRefresh() != imageprovider.AuthRefresh_AUTH_REFRESH_REQUIRED {
		t.Fatalf("retry PrepareImage AuthRefresh = %v, want AUTH_REFRESH_REQUIRED (first was %v)",
			retry.GetAuthRefresh(), first.GetAuthRefresh())
	}
}

// PrepareImage rejects unsupported forms before checking whether lease_id is
// already held, returning Unimplemented instead of AlreadyExists when reusing
// a held lease_id with LAYER_FORM_DIRS.
func TestBugRepro_PrepareImageWrongFormOnHeldLeaseReturnsUnimplemented(t *testing.T) {
	im := newLeaseTestImage(t, 32)
	srv, ref := newImageCacheReproServer(t, im)
	ctx := t.Context()

	if _, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "l1",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatal(err)
	}

	_, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "l1",
		Form:     imageprovider.LayerForm_LAYER_FORM_DIRS,
	})
	if got := status.Code(err); got != codes.AlreadyExists {
		t.Fatalf("PrepareImage with conflicting form on held lease: code = %v (err=%v), want AlreadyExists", got, err)
	}
}

// getGCEToken clamps ttl up to one minute even when expires_in is shorter than
// 60 seconds, returning an expired token past its advertised lifetime.
func TestBugRepro_GetGCETokenCachesPastShortExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		hc := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				n := calls.Add(1)
				payload := fmt.Sprintf(`{"access_token":"tok-%d","expires_in":10}`, n)
				if n > 1 {
					payload = fmt.Sprintf(`{"access_token":"tok-%d","expires_in":3600}`, n)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(payload)),
					Request:    r,
				}, nil
			}),
		}
		am := newAuthManager(hc, true)

		tok1, err := am.getGCEToken(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		if tok1 != "tok-1" {
			t.Fatalf("first token = %q, want tok-1", tok1)
		}

		time.Sleep(15 * time.Second)

		tok2, err := am.getGCEToken(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		if tok2 == tok1 {
			t.Fatalf("getGCEToken returned expired %q 15s after expires_in=10 (calls=%d), want fresh token",
				tok2, calls.Load())
		}
	})
}

// verifyManifestAccess wraps context cancellation as a plain error, so
// PrepareImage on a cached image returns Internal instead of Canceled.
func TestBugRepro_VerifyManifestAccessCancelReturnsInternal(t *testing.T) {
	im := newLeaseTestImage(t, 33)
	srv, ref := newImageCacheReproServer(t, im)

	if _, err := srv.PrepareImage(t.Context(), &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "l1",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{
		ImageRef: ref,
		LeaseId:  "l2",
		Form:     imageprovider.LayerForm_LAYER_FORM_EROFS,
	})
	if got := status.Code(err); got != codes.Canceled {
		t.Fatalf("canceled PrepareImage on cached image: code = %v (err=%v), want Canceled", got, err)
	}
}
