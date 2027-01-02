// Copyright 2026 The Agent Substrate Authors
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
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	providerclient "github.com/ai-on-gke/image-provider-plugin/client"
	providermock "github.com/ai-on-gke/image-provider-plugin/client/mock"
	"github.com/google/go-containerregistry/pkg/authn"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"go.ate.dev/substrate/cmd/atelet/internal/ateletpath"
	"go.ate.dev/substrate/internal/ateattr"
	"go.ate.dev/substrate/internal/imagecache"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/proto/ateletpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const testStreamedDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

// streamedLayerDir makes a lowerdir as a plugin returns it.
func streamedLayerDir(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

func streamedResult(layerDir string) *providerclient.PrepareResult {
	return &providerclient.PrepareResult{
		ImageDigest:  testStreamedDigest,
		Config:       &v1.Config{Entrypoint: []string{"/bin/streamed"}},
		LayerDirs:    []string{layerDir},
		ProviderName: "nydus",
	}
}

// providerOutcome returns the outcome ate.imageprovider.requests recorded, or
// "" if it recorded nothing.
func providerOutcome(t *testing.T, reader *sdkmetric.ManualReader) string {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != imageProviderRequestsMetric {
				continue
			}
			sum := m.Data.(metricdata.Sum[int64])
			if len(sum.DataPoints) != 1 {
				t.Fatalf("%s has %d datapoints, want 1", m.Name, len(sum.DataPoints))
			}
			v, _ := sum.DataPoints[0].Attributes.Value(ateattr.ImageProviderOutcomeKey)
			return v.AsString()
		}
	}
	return ""
}

func TestImageSourceEnsure(t *testing.T) {
	host := imageVolumeTestRegistry(t)
	ref := pushTestImage(t, host+"/app:v1", singleFileLayer(t, "app-bin", "hello"))
	keychain := authn.NewMultiKeychain()

	for _, tc := range []struct {
		name string
		// noProvider leaves imageSource.provider nil.
		noProvider bool
		// gateOff leaves the ImageProviderPlugin preview gate off.
		gateOff bool
		// cached pulls ref into the cache first.
		cached     bool
		canProvide func(context.Context, *providerclient.PrepareRequest) (bool, error)
		prepare    func(context.Context, *providerclient.PrepareRequest) (*providerclient.PrepareResult, error)
		// result is what prepare returns when it is nil.
		result       func(layerDir string) *providerclient.PrepareResult
		wantStreamed bool
		wantOutcome  string
		wantPrepares int
		wantReleases int
	}{{
		name:       "no provider",
		noProvider: true,
	}, {
		name:    "gate off",
		gateOff: true,
		result:  streamedResult,
	}, {
		name:         "provider serves the image",
		result:       streamedResult,
		wantStreamed: true,
		wantOutcome:  ateattr.ImageProviderOutcomeSuccess,
		wantPrepares: 1,
	}, {
		name:   "digest ref already cached",
		cached: true,
		result: streamedResult,
	}, {
		name:        "provider declines",
		canProvide:  func(context.Context, *providerclient.PrepareRequest) (bool, error) { return false, nil },
		wantOutcome: ateattr.ImageProviderOutcomeFallback,
	}, {
		name: "CanProvide fails",
		canProvide: func(context.Context, *providerclient.PrepareRequest) (bool, error) {
			return false, errors.New("unavailable")
		},
		wantOutcome: ateattr.ImageProviderOutcomeFallback,
	}, {
		name: "PrepareImage not supported",
		prepare: func(context.Context, *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
			return nil, providerclient.ErrNotSupported
		},
		wantOutcome:  ateattr.ImageProviderOutcomeFallback,
		wantPrepares: 1,
		wantReleases: 1,
	}, {
		name: "PrepareImage fails",
		prepare: func(context.Context, *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
			return nil, errors.New("boom")
		},
		wantOutcome:  ateattr.ImageProviderOutcomeFallback,
		wantPrepares: 1,
		wantReleases: 1,
	}, {
		name: "result without config is released",
		result: func(layerDir string) *providerclient.PrepareResult {
			res := streamedResult(layerDir)
			res.Config = nil
			return res
		},
		wantOutcome:  ateattr.ImageProviderOutcomeFallback,
		wantPrepares: 1,
		wantReleases: 1,
	}} {
		t.Run(tc.name, func(t *testing.T) {
			var gates *preview.Gates
			if tc.gateOff {
				gates = preview.NewForTest(t)
			} else {
				gates = preview.NewForTest(t, string(preview.GateImageProviderPlugin))
			}
			ctx := t.Context()
			inst, reader := newTestInstruments(t)
			images := imageSource{cache: newImageVolumeStore(t), keychain: keychain, authModes: &providerAuthModes{}, instruments: inst, gates: gates}
			if tc.cached {
				if _, err := images.cache.EnsureImage(ctx, ref); err != nil {
					t.Fatal(err)
				}
			}
			provider := providermock.New("nydus")
			provider.CanProvideFunc = tc.canProvide
			layerDir := streamedLayerDir(t)
			provider.PrepareImageFunc = tc.prepare
			if tc.prepare == nil && tc.result != nil {
				provider.PrepareImageFunc = func(ctx context.Context, _ *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
					if providerclient.KeychainFromContext(ctx) == nil {
						t.Error("PrepareImage got no keychain in its context")
					}
					return tc.result(layerDir), nil
				}
			}
			if !tc.noProvider {
				images.provider = provider
			}

			const leaseID = "actor-1/app"
			img, err := images.ensure(ctx, ref, leaseID)
			if err != nil {
				t.Fatalf("ensure: %v", err)
			}
			wantLease := ""
			if tc.wantStreamed {
				wantLease = leaseID
			}
			if img.LeaseID != wantLease {
				t.Errorf("LeaseID = %q, want %q", img.LeaseID, wantLease)
			}
			for _, r := range provider.PrepareCalls {
				if r.LeaseID != leaseID {
					t.Errorf("PrepareImage lease = %q, want %q", r.LeaseID, leaseID)
				}
			}
			// A failed PrepareImage returns no digest to release with.
			wantDigest := testStreamedDigest
			if tc.prepare != nil {
				wantDigest = ""
			}
			for _, r := range provider.ReleaseCalls {
				if r.LeaseID != leaseID || r.ImageDigest != wantDigest {
					t.Errorf("released %+v, want lease %q on %q", r, leaseID, wantDigest)
				}
			}
			if tc.wantStreamed {
				if !slices.Equal(img.ProviderDirs, []string{layerDir}) || len(img.LayerDirs) != 0 || img.Digest.String() != testStreamedDigest {
					t.Errorf("image = %+v, want the provider's layers and digest", img)
				}
			} else if _, err := os.Stat(filepath.Join(img.LayerDirs[0], "fs", "app-bin")); err != nil {
				t.Errorf("image is not from the cache: %v", err)
			}
			if got := len(provider.PrepareCalls); got != tc.wantPrepares {
				t.Errorf("PrepareImage calls = %d, want %d", got, tc.wantPrepares)
			}
			if got := len(provider.ReleaseCalls); got != tc.wantReleases {
				t.Errorf("ReleaseImage calls = %d, want %d", got, tc.wantReleases)
			}
			if got := providerOutcome(t, reader); got != tc.wantOutcome {
				t.Errorf("recorded outcome = %q, want %q", got, tc.wantOutcome)
			}
		})
	}
}

func TestIsSameRegistryTransportFailure(t *testing.T) {
	const digestRef = "192.0.2.1:443/repo/image@" + testStreamedDigest

	for _, tc := range []struct {
		name string
		ref  string
		err  error
		want bool
	}{{
		name: "exact same-authority GET /v2/ dial tcp timeout",
		ref:  digestRef,
		err:  &prepareImageError{err: status.Error(codes.Unknown, `Get "https://192.0.2.1:443/v2/repo/image/manifests/`+testStreamedDigest+`": dial tcp 192.0.2.1:443: i/o timeout`)},
		want: true,
	}, {
		name: "same-registry DNS error",
		ref:  "unreachable-reg.invalid/app@" + testStreamedDigest,
		err:  &prepareImageError{err: &net.DNSError{Err: "no such host", Name: "unreachable-reg.invalid"}},
		want: true,
	}, {
		name: "same-registry gRPC-serialized DNS lookup with resolver address",
		ref:  "unreachable-reg.invalid/app@" + testStreamedDigest,
		err:  &prepareImageError{err: status.Error(codes.Unknown, "lookup unreachable-reg.invalid on 10.96.0.10:53: no such host")},
		want: true,
	}, {
		name: "RFC1918 implicit http port 80 matches dial tcp :80",
		ref:  "10.0.0.5/app@" + testStreamedDigest,
		err:  &prepareImageError{err: errors.New(`dial tcp 10.0.0.5:80: i/o timeout`)},
		want: true,
	}, {
		name: "RFC1918 implicit http port 80 rejects mismatched dial tcp :443",
		ref:  "10.0.0.5/app@" + testStreamedDigest,
		err:  &prepareImageError{err: errors.New(`dial tcp 10.0.0.5:443: i/o timeout`)},
		want: false,
	}, {
		name: "RFC1918 explicit port 443 honors explicit port",
		ref:  "10.0.0.5:443/app@" + testStreamedDigest,
		err:  &prepareImageError{err: errors.New(`dial tcp 10.0.0.5:443: i/o timeout`)},
		want: true,
	}, {
		name: "conflicting proxyconnect endpoint preserves fallback",
		ref:  "target.example/app:v1",
		err:  &prepareImageError{err: errors.New(`Get "https://target.example/v2/": proxyconnect tcp: dial tcp 10.0.0.5:4010: i/o timeout`)},
		want: false,
	}, {
		name: "conflicting mirror dial endpoint preserves fallback",
		ref:  "target.example/app:v1",
		err:  &prepareImageError{err: errors.New(`Get "https://target.example/v2/": dial tcp 10.0.0.5:4010: i/o timeout`)},
		want: false,
	}, {
		name: "localhost ref preserves fallback for localhost-registry-replacement",
		ref:  "localhost:5000/app:v1",
		err:  &prepareImageError{err: errors.New(`dial tcp localhost:5000: i/o timeout`)},
		want: false,
	}, {
		name: "loopback IP ref preserves fallback for localhost-registry-replacement",
		ref:  "127.0.0.1:5000/app:v1",
		err:  &prepareImageError{err: errors.New(`dial tcp 127.0.0.1:5000: i/o timeout`)},
		want: false,
	}, {
		name: "generic gRPC DeadlineExceeded preserves fallback",
		ref:  digestRef,
		err:  &prepareImageError{err: status.Error(codes.DeadlineExceeded, "rpc deadline exceeded")},
		want: false,
	}, {
		name: "typed Unix socket timeout preserves fallback",
		ref:  digestRef,
		err:  &prepareImageError{err: &net.OpError{Op: "dial", Net: "unix", Err: os.ErrDeadlineExceeded}},
		want: false,
	}, {
		name: "unrelated DNS error preserves fallback",
		ref:  "target.example/app:v1",
		err:  &prepareImageError{err: &net.DNSError{Err: "no such host", Name: "mirror.invalid"}},
		want: false,
	}, {
		name: "unwrapped CanProvide error preserves fallback",
		ref:  digestRef,
		err:  errors.New(`dial tcp 192.0.2.1:443: i/o timeout`),
		want: false,
	}, {
		name: "errProviderDeclined preserves fallback",
		ref:  digestRef,
		err:  fmt.Errorf("%w: dial tcp 192.0.2.1:443: i/o timeout", errProviderDeclined),
		want: false,
	}} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isSameRegistryTransportFailure(tc.ref, tc.err); got != tc.want {
				t.Errorf("isSameRegistryTransportFailure(%q, %v) = %v, want %v", tc.ref, tc.err, got, tc.want)
			}
		})
	}
}

func TestImageSourceEnsureSameRegistryFallbackPolicy(t *testing.T) {
	host := imageVolumeTestRegistry(t)
	ref := pushTestImage(t, host+"/app:v1", singleFileLayer(t, "app-bin", "hello"))
	keychain := authn.NewMultiKeychain()

	sameRegErr := errors.New(`Get "https://192.0.2.1:443/v2/repo/manifests/` + testStreamedDigest + `": dial tcp 192.0.2.1:443: i/o timeout`)
	sameDNSErr := &net.DNSError{Err: "no such host", Name: "unreachable-reg.invalid"}

	for _, tc := range []struct {
		name         string
		refOverride  string
		cancelCtx    bool
		canProvide   func(context.Context, *providerclient.PrepareRequest) (bool, error)
		prepareErr   error
		wantFallback bool
		wantErr      error
		wantOutcome  string
		wantReleases int
	}{{
		name:         "same-registry GET /v2/ dial timeout skips fallback and preserves provider error",
		refOverride:  "192.0.2.1:443/repo@" + testStreamedDigest,
		prepareErr:   sameRegErr,
		wantFallback: false,
		wantErr:      sameRegErr,
		wantOutcome:  ateattr.ImageProviderOutcomeError,
		wantReleases: 1,
	}, {
		name:         "same-registry DNS error skips fallback and preserves provider error",
		refOverride:  "unreachable-reg.invalid/app@" + testStreamedDigest,
		prepareErr:   sameDNSErr,
		wantFallback: false,
		wantErr:      sameDNSErr,
		wantOutcome:  ateattr.ImageProviderOutcomeError,
		wantReleases: 1,
	}, {
		name:         "parent ctx canceled during declined PrepareImage returns ctx.Err",
		cancelCtx:    true,
		prepareErr:   providerclient.ErrNotSupported,
		wantFallback: false,
		wantErr:      context.Canceled,
		wantOutcome:  ateattr.ImageProviderOutcomeError,
		wantReleases: 1,
	}, {
		name:         "localhost test registry error preserves fallback",
		prepareErr:   fmt.Errorf(`Get "http://%s/v2/app/manifests/v1": dial tcp %s: i/o timeout`, host, host),
		wantFallback: true,
		wantOutcome:  ateattr.ImageProviderOutcomeFallback,
		wantReleases: 1,
	}, {
		name:         "conflicting proxy timeout preserves fallback to healthy registry",
		prepareErr:   errors.New(`Get "https://target.example/v2/": proxyconnect tcp: dial tcp 10.0.0.5:4010: i/o timeout`),
		wantFallback: true,
		wantOutcome:  ateattr.ImageProviderOutcomeFallback,
		wantReleases: 1,
	}, {
		name:         "different registry timeout preserves fallback to healthy registry",
		prepareErr:   sameRegErr,
		wantFallback: true,
		wantOutcome:  ateattr.ImageProviderOutcomeFallback,
		wantReleases: 1,
	}, {
		name:         "generic PrepareImage DeadlineExceeded preserves fallback",
		prepareErr:   status.Error(codes.DeadlineExceeded, "rpc deadline exceeded"),
		wantFallback: true,
		wantOutcome:  ateattr.ImageProviderOutcomeFallback,
		wantReleases: 1,
	}, {
		name:         "typed Unix socket timeout preserves fallback",
		prepareErr:   &net.OpError{Op: "dial", Net: "unix", Err: os.ErrDeadlineExceeded},
		wantFallback: true,
		wantOutcome:  ateattr.ImageProviderOutcomeFallback,
		wantReleases: 1,
	}, {
		name: "CanProvide timeout preserves fallback",
		canProvide: func(context.Context, *providerclient.PrepareRequest) (bool, error) {
			return false, sameRegErr
		},
		wantFallback: true,
		wantOutcome:  ateattr.ImageProviderOutcomeFallback,
		wantReleases: 0,
	}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			gates := preview.NewForTest(t, string(preview.GateImageProviderPlugin))
			inst, reader := newTestInstruments(t)
			provider := providermock.New("nydus")
			provider.CanProvideFunc = tc.canProvide
			provider.PrepareImageFunc = func(_ context.Context, _ *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
				if tc.cancelCtx {
					cancel()
				}
				return nil, tc.prepareErr
			}
			images := imageSource{
				cache:       newImageVolumeStore(t),
				provider:    provider,
				keychain:    keychain,
				authModes:   &providerAuthModes{},
				instruments: inst,
				gates:       gates,
			}

			targetRef := ref
			if tc.refOverride != "" {
				targetRef = tc.refOverride
			}
			img, err := images.ensure(ctx, targetRef, "actor-1/app")
			if tc.wantFallback {
				if err != nil {
					t.Fatalf("ensure returned err = %v, want cache fallback success", err)
				}
				if img == nil || img.LeaseID != "" {
					t.Fatalf("ensure returned img = %+v, want non-nil cached image with empty LeaseID", img)
				}
			} else {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ensure returned err = %v, want errors.Is(_, %v)", err, tc.wantErr)
				}
				if img != nil {
					t.Fatalf("ensure returned img = %+v, want nil", img)
				}
			}
			if got := len(provider.ReleaseCalls); got != tc.wantReleases {
				t.Errorf("ReleaseImage calls = %d, want %d", got, tc.wantReleases)
			}
			if got := providerOutcome(t, reader); got != tc.wantOutcome {
				t.Errorf("recorded outcome = %q, want %q", got, tc.wantOutcome)
			}
		})
	}
}

// prepareOCIDirectory records the provider's leases in the overlay spec, and
// returns them when it fails.
func TestPrepareOCIDirectoryProviderLeases(t *testing.T) {
	gates := preview.NewForTest(t, string(preview.GateImageProviderPlugin))
	useTempNodeDirs(t)
	host := imageVolumeTestRegistry(t)
	ref := pushTestImage(t, host+"/app:v1", singleFileLayer(t, "app-bin", "hello"))
	volRef := pushTestImage(t, host+"/models:v1", singleFileLayer(t, "weights", "w"))
	volumes := []*ateletpb.Volume{{Name: "models", Image: &ateletpb.ImageVolumeSource{Reference: volRef}}}
	mounts := []*ateletpb.VolumeMount{{Name: "models", MountPath: "/models"}}

	layerDir := streamedLayerDir(t)
	provider := providermock.New("nydus")
	provider.PrepareImageFunc = func(context.Context, *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
		return streamedResult(layerDir), nil
	}
	images := imageSource{cache: newImageVolumeStore(t), provider: provider, authModes: &providerAuthModes{}, gates: gates}

	// Two containers of one actor take a lease each on the same images.
	for _, ctr := range []string{"app", "sidecar"} {
		if _, _, err := prepareOCIDirectory(t.Context(), images, nil, "actor-1", ctr, ref, volumes, mounts, false); err != nil {
			t.Fatalf("prepareOCIDirectory(%s): %v", ctr, err)
		}
		spec, err := imagecache.ReadSpec(ateletpath.OCIBundlePath("actor-1", ctr))
		if err != nil {
			t.Fatal(err)
		}
		if want := "actor-1/" + ctr; spec.ImageRef != ref || spec.LeaseID != want {
			t.Errorf("spec image = %q lease %q, want %q lease %q", spec.ImageRef, spec.LeaseID, ref, want)
		}
		if want := "actor-1/" + ctr + "/models"; len(spec.ImageVolumes) != 1 || spec.ImageVolumes[0].ImageRef != volRef || spec.ImageVolumes[0].LeaseID != want {
			t.Errorf("spec image volumes = %+v, want %q lease %q", spec.ImageVolumes, volRef, want)
		}
	}
	if len(provider.ReleaseCalls) != 0 {
		t.Errorf("ReleaseImage calls = %d after success, want 0", len(provider.ReleaseCalls))
	}

	// A WORKDIR that is not absolute fails the container after both images
	// were prepared, so both leases go back.
	badRef := pushTestImageWithConfig(t, host+"/bad:v1", v1.Config{WorkingDir: "relative"}, singleFileLayer(t, "x", "x"))
	provider.PrepareImageFunc = func(_ context.Context, req *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
		res := streamedResult(layerDir)
		if req.ImageRef == badRef {
			res.Config = &v1.Config{WorkingDir: "relative"}
		}
		return res, nil
	}
	if _, _, err := prepareOCIDirectory(t.Context(), images, nil, "actor-2", "app", badRef, volumes, mounts, false); err == nil {
		t.Fatal("prepareOCIDirectory with a relative WORKDIR succeeded, want an error")
	}
	var released []string
	for _, r := range provider.ReleaseCalls {
		released = append(released, r.LeaseID+"@"+r.ImageDigest)
	}
	slices.Sort(released)
	if want := []string{"actor-2/app/models@" + testStreamedDigest, "actor-2/app@" + testStreamedDigest}; !slices.Equal(released, want) {
		t.Errorf("released %v, want %v", released, want)
	}
}

// releaseProviderLeases returns the leases the actor's overlay specs record,
// once. It does so with the ImageProviderPlugin preview gate off, so turning
// the gate off does not strand the plugin's leases.
func TestReleaseProviderLeases(t *testing.T) {
	gates := preview.NewForTest(t)
	useTempNodeDirs(t)
	const actorUID = "actor-1"
	for name, spec := range map[string]*imagecache.OverlaySpec{
		"app": {
			ImageRef:    "registry.example/app:1",
			ImageDigest: "sha256:aaa",
			LeaseID:     "actor-1/app",
			LowerDirs:   []string{"/plugin/layer-0"},
			ImageVolumes: []imagecache.ImageVolumeOverlay{
				{Name: "models", ImageRef: "registry.example/models:1", ImageDigest: "sha256:bbb", LeaseID: "actor-1/app/models", LowerDirs: []string{"/plugin/layer-1"}},
				{Name: "tools", ImageRef: "registry.example/tools:1", StoreLayers: []string{"/cache/layer-2"}},
			},
		},
		"sidecar": {ImageRef: "registry.example/sidecar:1", StoreLayers: []string{"/cache/layer-3"}},
	} {
		bundle := ateletpath.OCIBundlePath(actorUID, name)
		if err := os.MkdirAll(bundle, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := imagecache.WriteSpec(bundle, spec); err != nil {
			t.Fatal(err)
		}
	}
	provider := providermock.New("nydus")
	s := &Atelet{imageProvider: provider, previewGates: gates}

	s.releaseProviderLeases(t.Context(), actorUID)
	var released []string
	for _, r := range provider.ReleaseCalls {
		released = append(released, r.LeaseID+"@"+r.ImageDigest)
	}
	slices.Sort(released)
	if want := []string{"actor-1/app/models@sha256:bbb", "actor-1/app@sha256:aaa"}; !slices.Equal(released, want) {
		t.Errorf("released %v, want %v", released, want)
	}

	s.releaseProviderLeases(t.Context(), actorUID)
	if got := len(provider.ReleaseCalls); got != 2 {
		t.Errorf("ReleaseImage calls = %d after a second release, want 2", got)
	}
}

func TestPrepareOCIDirectoryBuildVMDKWithImageProvider(t *testing.T) {
	gates := preview.NewForTest(t, string(preview.GateImageProviderPlugin))
	useTempNodeDirs(t)
	host := imageVolumeTestRegistry(t)
	ref := pushTestImage(t, host+"/app:v1", singleFileLayer(t, "app-bin", "hello"))
	volRef := pushTestImage(t, host+"/models:v1", singleFileLayer(t, "weights", "w"))
	volumes := []*ateletpb.Volume{{Name: "models", Image: &ateletpb.ImageVolumeSource{Reference: volRef}}}
	mounts := []*ateletpb.VolumeMount{{Name: "models", MountPath: "/models"}}

	// 1. A dirs-only provider declines LAYER_FORM_EROFS and falls back to StoreLayers + VMDK.
	layerDir := streamedLayerDir(t)
	provider := providermock.New("riptide")
	provider.CanProvideFunc = func(_ context.Context, req *providerclient.PrepareRequest) (bool, error) {
		return req.Form != imageprovider.LayerForm_LAYER_FORM_EROFS, nil
	}
	provider.PrepareImageFunc = func(context.Context, *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
		return streamedResult(layerDir), nil
	}
	store := newImageVolumeStore(t)
	images := imageSource{cache: store, provider: provider, authModes: &providerAuthModes{}, gates: gates}

	if _, _, err := prepareOCIDirectory(t.Context(), images, store, "actor-vmdk", "app", ref, volumes, mounts, true); err != nil {
		t.Fatalf("prepareOCIDirectory(buildVMDK=true, fallback): %v", err)
	}
	if len(provider.PrepareCalls) != 0 {
		t.Errorf("dirs-only provider PrepareImage called %d times with buildVMDK=true, want 0", len(provider.PrepareCalls))
	}
	spec, err := imagecache.ReadSpec(ateletpath.OCIBundlePath("actor-vmdk", "app"))
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.StoreLayers) == 0 || spec.VMDK == nil || spec.VMDK.Path == "" {
		t.Fatalf("expected StoreLayers and VMDK populated, got StoreLayers=%v VMDK=%+v", spec.StoreLayers, spec.VMDK)
	}
	if len(spec.ImageVolumes) != 1 || len(spec.ImageVolumes[0].StoreLayers) == 0 || spec.ImageVolumes[0].VMDK == nil {
		t.Fatalf("expected image volume StoreLayers and VMDK populated, got %+v", spec.ImageVolumes)
	}

	// 2. An EROFS provider serves LAYER_FORM_EROFS directly without pulling into imageCache.
	erofsFile := filepath.Join(t.TempDir(), "test.erofs")
	if err := imagecache.WriteSingleDirEROFS(erofsFile, map[string]imagecache.EROFSFile{
		"etc/passwd": {Data: []byte("root:x:0:0:root:/root:/bin/sh\nappuser:x:1000:1001::/home/appuser:/bin/sh\n"), Mode: 0o644},
		"etc/group":  {Data: []byte("root:x:0:\nappgrp:x:1001:\nstaff:x:2000:appuser\n"), Mode: 0o644},
	}); err != nil {
		t.Fatalf("WriteSingleDirEROFS: %v", err)
	}
	erofsProvider := providermock.New("nydus-erofs")
	erofsProvider.CanProvideFunc = func(_ context.Context, req *providerclient.PrepareRequest) (bool, error) {
		return req.Form == imageprovider.LayerForm_LAYER_FORM_EROFS, nil
	}
	erofsProvider.PrepareImageFunc = func(_ context.Context, req *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
		return &providerclient.PrepareResult{
			ImageDigest:  testStreamedDigest,
			Config:       &v1.Config{User: "appuser", Cmd: []string{"/bin/sh"}},
			Form:         imageprovider.LayerForm_LAYER_FORM_EROFS,
			EROFSLayers:  []providerclient.EROFSLayer{{Path: erofsFile, Digest: testStreamedDigest}},
			ProviderName: "nydus-erofs",
		}, nil
	}
	emptyStore := newImageVolumeStore(t)
	erofsImages := imageSource{cache: emptyStore, provider: erofsProvider, authModes: &providerAuthModes{}, gates: gates}
	img, _, err := prepareOCIDirectory(t.Context(), erofsImages, emptyStore, "actor-erofs", "app", ref, nil, nil, true)
	if err != nil {
		t.Fatalf("prepareOCIDirectory(buildVMDK=true, erofs): %v", err)
	}
	erofsSpec, err := imagecache.ReadSpec(ateletpath.OCIBundlePath("actor-erofs", "app"))
	if err != nil {
		t.Fatal(err)
	}
	if erofsSpec.VMDK == nil || erofsSpec.VMDK.Path != erofsFile || erofsSpec.LeaseID != "actor-erofs/app" {
		t.Fatalf("expected provider EROFS spec, got %+v", erofsSpec)
	}
	// Verify resolveImageUser resolves named non-root, root, bare numeric UID
	// (with login GID + supplementary groups), and explicit numeric UID:GID
	// directly from the EROFS image's /etc/passwd and /etc/group.
	for _, tc := range []struct {
		user       string
		wantUID    uint32
		wantGID    uint32
		wantGroups []uint32
		wantErr    bool
	}{
		{user: "root", wantUID: 0, wantGID: 0},
		{user: "appuser", wantUID: 1000, wantGID: 1001, wantGroups: []uint32{2000}},
		{user: "appuser:staff", wantUID: 1000, wantGID: 2000},
		{user: "1000", wantUID: 1000, wantGID: 1001, wantGroups: []uint32{2000}},
		{user: "2000:2001", wantUID: 2000, wantGID: 2001},
		{user: "nosuchuser", wantErr: true},
	} {
		imgCopy := *img
		imgCopy.Config.User = tc.user
		got, err := resolveImageUser(&imgCopy, nil)
		if tc.wantErr {
			if err == nil {
				t.Errorf("resolveImageUser(%q) succeeded, want error", tc.user)
			}
			continue
		}
		if err != nil {
			t.Errorf("resolveImageUser(%q) err = %v", tc.user, err)
			continue
		}
		if got.GetUid() != tc.wantUID || got.GetGid() != tc.wantGID || !slices.Equal(got.GetAdditionalGids(), tc.wantGroups) {
			t.Errorf("resolveImageUser(%q) = uid=%d gid=%d groups=%v, want uid=%d gid=%d groups=%v",
				tc.user, got.GetUid(), got.GetGid(), got.GetAdditionalGids(), tc.wantUID, tc.wantGID, tc.wantGroups)
		}
	}

	// populateContainerVMDKs must reject specs that have LowerDirs without StoreLayers.
	badSpec := &imagecache.OverlaySpec{LowerDirs: []string{layerDir}}
	if err := populateContainerVMDKs(t.Context(), store, "app", badSpec); err == nil {
		t.Fatal("populateContainerVMDKs accepted LowerDirs without StoreLayers")
	}
	badVolSpec := &imagecache.OverlaySpec{
		StoreLayers:  spec.StoreLayers,
		LowerDirs:    spec.LowerDirs,
		ImageVolumes: []imagecache.ImageVolumeOverlay{{Name: "models", LowerDirs: []string{layerDir}}},
	}
	if err := populateContainerVMDKs(t.Context(), store, "app", badVolSpec); err == nil {
		t.Fatal("populateContainerVMDKs accepted image volume LowerDirs without StoreLayers")
	}

	// streamedImage must reject non-absolute or non-.erofs paths for LAYER_FORM_EROFS.
	for _, badPath := range []string{"relative.erofs", "/var/lib/ate/nydus-erofs/image.img", "/var/lib/ate/nydus-erofs/dir"} {
		badRes := &providerclient.PrepareResult{
			ImageDigest: testStreamedDigest,
			Config:      &v1.Config{Cmd: []string{"/bin/sh"}},
			Form:        imageprovider.LayerForm_LAYER_FORM_EROFS,
			EROFSLayers: []providerclient.EROFSLayer{{Path: badPath, Digest: testStreamedDigest}},
		}
		if _, err := streamedImage(badRes, "actor-bad/app", imageprovider.LayerForm_LAYER_FORM_EROFS); err == nil {
			t.Errorf("streamedImage accepted invalid EROFS path %q, want error", badPath)
		}
	}
}
