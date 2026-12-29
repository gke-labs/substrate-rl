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
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"go.ate.dev/substrate/internal/hardware"
	"go.ate.dev/substrate/internal/proto/ateletpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestMicroVMCPUTemplateModel(t *testing.T) {
	const mapJSON = `{
		"GenuineIntel": {
			"profile": "intel-t2",
			"models": {
				"6:85": {"cpuid_modifiers": []},
				"6:143": {"cpuid_modifiers": []}
			}
		}
	}`
	mapFile := filepath.Join(t.TempDir(), "cpu-template-map.json")
	if err := os.WriteFile(mapFile, []byte(mapJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	var fetchCalls atomic.Int32
	var fetchedAssetsMu sync.Mutex
	var fetchedAssetSets [][]string
	fetcher := &fakeAssetFetcher{
		fn: func(_ context.Context, rec *sandboxAssetsRecord) (map[string]string, error) {
			fetchCalls.Add(1)
			names := make([]string, 0, len(rec.Assets))
			paths := make(map[string]string, len(rec.Assets))
			for name := range rec.Assets {
				names = append(names, name)
				if name == hardware.AssetCPUTemplateMap {
					paths[name] = mapFile
				} else {
					paths[name] = "/cache/" + name
				}
			}
			fetchedAssetsMu.Lock()
			fetchedAssetSets = append(fetchedAssetSets, names)
			fetchedAssetsMu.Unlock()
			return paths, nil
		},
	}

	makeSyncer := func(vendor, model string) *workerSandboxSyncer {
		s := newWorkerSandboxSyncer(nil, nil, fetcher, t.TempDir(), nil, nil)
		s.scratchDir = t.TempDir()
		s.probeCPUIdentity = func() (string, string, error) { return vendor, model, nil }
		return s
	}

	fcWithMap := hashedVersion{
		versionPlan: versionPlan{
			name:      "v2",
			isDefault: true,
			rec: &sandboxAssetsRecord{
				SandboxClass: string(atev1.SandboxClassMicroVM),
				Assets: map[string]assetEntry{
					firecrackerAssetName:         {SHA256: "sha-fc"},
					hardware.AssetCPUTemplateMap: {SHA256: "sha-map-1"},
				},
			},
		},
		hash: "sha256:bundle-v2",
	}

	t.Run("matched Intel hosts advertise identical template profile", func(t *testing.T) {
		for _, model := range []string{"6:85", "6:143"} {
			fetchCalls.Store(0)
			fetchedAssetsMu.Lock()
			fetchedAssetSets = nil
			fetchedAssetsMu.Unlock()
			s := makeSyncer("GenuineIntel", model)
			attrs, err := s.versionAttrs(context.Background(), "uid-1", atev1.SandboxClassMicroVM, fcWithMap)
			if err != nil {
				t.Fatalf("model %s: versionAttrs: %v", model, err)
			}
			fetchedAssetsMu.Lock()
			var firstFetch []string
			if len(fetchedAssetSets) > 0 {
				firstFetch = slices.Clone(fetchedAssetSets[0])
			}
			fetchedAssetsMu.Unlock()
			if !slices.Equal(firstFetch, []string{hardware.AssetCPUTemplateMap}) {
				t.Fatalf("model %s: first fetch staged %v, want [%s]", model, firstFetch, hardware.AssetCPUTemplateMap)
			}
			if got := attrs[hardware.AttrCPUModel]; got != "template:intel-t2" {
				t.Fatalf("model %s: cpu_model = %q, want template:intel-t2", model, got)
			}
			if got := attrs[hardware.AttrCPUVendor]; got != "GenuineIntel" {
				t.Fatalf("model %s: cpu_vendor = %q, want GenuineIntel", model, got)
			}
			if got := attrs[hardware.AttrArchitecture]; got != runtime.GOARCH {
				t.Fatalf("model %s: architecture = %q, want %q", model, got, runtime.GOARCH)
			}
			// Second call with the same map digest uses memoized result without extra scratch staging.
			callsAfterFirst := fetchCalls.Load()
			attrs2, err := s.versionAttrs(context.Background(), "uid-1", atev1.SandboxClassMicroVM, fcWithMap)
			if err != nil {
				t.Fatalf("model %s second call: %v", model, err)
			}
			if attrs2[hardware.AttrCPUModel] != "template:intel-t2" {
				t.Fatalf("model %s second call cpu_model = %q", model, attrs2[hardware.AttrCPUModel])
			}
			if fetchCalls.Load() != callsAfterFirst+1 {
				t.Fatalf("model %s: expected memoized lookup (calls %d -> %d)", model, callsAfterFirst, fetchCalls.Load())
			}
		}
	})

	t.Run("restorable version stages once and caches verification", func(t *testing.T) {
		fetchCalls.Store(0)
		s := makeSyncer("GenuineIntel", "6:143")
		restorable := fcWithMap
		restorable.isDefault = false
		attrs, err := s.versionAttrs(context.Background(), "uid-restorable", atev1.SandboxClassMicroVM, restorable)
		if err != nil {
			t.Fatalf("restorable versionAttrs: %v", err)
		}
		if got := attrs[hardware.AttrCPUModel]; got != "template:intel-t2" {
			t.Fatalf("cpu_model = %q, want template:intel-t2", got)
		}
		// Second sync of an already verified + memoized restorable version does zero fetches.
		callsAfterFirst := fetchCalls.Load()
		if _, err := s.versionAttrs(context.Background(), "uid-restorable", atev1.SandboxClassMicroVM, restorable); err != nil {
			t.Fatalf("second restorable versionAttrs: %v", err)
		}
		if fetchCalls.Load() != callsAfterFirst {
			t.Fatalf("expected 0 fetches on cached restorable version, got %d -> %d", callsAfterFirst, fetchCalls.Load())
		}
	})

	t.Run("unmapped vendor falls back to raw host model", func(t *testing.T) {
		s := makeSyncer("AuthenticAMD", "26:2")
		attrs, err := s.versionAttrs(context.Background(), "uid-amd", atev1.SandboxClassMicroVM, fcWithMap)
		if err != nil {
			t.Fatalf("versionAttrs: %v", err)
		}
		if got := attrs[hardware.AttrCPUModel]; got != "26:2" {
			t.Fatalf("cpu_model = %q, want 26:2", got)
		}
	})

	t.Run("absent map preserves raw host model", func(t *testing.T) {
		s := makeSyncer("GenuineIntel", "6:143")
		noMap := hashedVersion{
			versionPlan: versionPlan{
				name:      "v1",
				isDefault: true,
				rec: &sandboxAssetsRecord{
					SandboxClass: string(atev1.SandboxClassMicroVM),
					Assets:       map[string]assetEntry{firecrackerAssetName: {SHA256: "sha-fc"}},
				},
			},
			hash: "sha256:bundle-v1",
		}
		attrs, err := s.versionAttrs(context.Background(), "uid-nomap", atev1.SandboxClassMicroVM, noMap)
		if err != nil {
			t.Fatalf("versionAttrs: %v", err)
		}
		if got := attrs[hardware.AttrCPUModel]; got != "6:143" {
			t.Fatalf("cpu_model = %q, want 6:143", got)
		}
	})

	t.Run("non-firecracker bundle with map fails permanently before downloading", func(t *testing.T) {
		fetchCalls.Store(0)
		s := makeSyncer("GenuineIntel", "6:143")
		chvWithMap := hashedVersion{
			versionPlan: versionPlan{
				name:      "v1",
				isDefault: true,
				rec: &sandboxAssetsRecord{
					SandboxClass: string(atev1.SandboxClassMicroVM),
					Assets: map[string]assetEntry{
						"cloud-hypervisor":           {SHA256: "sha-chv"},
						hardware.AssetCPUTemplateMap: {SHA256: "sha-map-1"},
					},
				},
			},
			hash: "sha256:bundle-chv",
		}
		_, err := s.versionAttrs(context.Background(), "uid-chv", atev1.SandboxClassMicroVM, chvWithMap)
		if !errors.Is(err, errPermanent) {
			t.Fatalf("err = %v, want errPermanent", err)
		}
		if fetchCalls.Load() != 0 {
			t.Fatalf("expected 0 fetches on invalid non-firecracker config, got %d", fetchCalls.Load())
		}
		if s.verifiedBundles[chvWithMap.hash] {
			t.Fatalf("invalid bundle should not be marked verified")
		}
	})

	t.Run("missing sha256 fails permanently before downloading", func(t *testing.T) {
		fetchCalls.Store(0)
		s := makeSyncer("GenuineIntel", "6:143")
		noSHA := hashedVersion{
			versionPlan: versionPlan{
				name:      "v1",
				isDefault: true,
				rec: &sandboxAssetsRecord{
					SandboxClass: string(atev1.SandboxClassMicroVM),
					Assets: map[string]assetEntry{
						firecrackerAssetName:         {SHA256: "sha-fc"},
						hardware.AssetCPUTemplateMap: {SHA256: ""},
					},
				},
			},
			hash: "sha256:bundle-nosha",
		}
		_, err := s.versionAttrs(context.Background(), "uid-nosha", atev1.SandboxClassMicroVM, noSHA)
		if !errors.Is(err, errPermanent) {
			t.Fatalf("err = %v, want errPermanent", err)
		}
		if fetchCalls.Load() != 0 {
			t.Fatalf("expected 0 fetches on missing sha256, got %d", fetchCalls.Load())
		}
	})

	t.Run("invalid JSON fails permanently without fetching full bundle", func(t *testing.T) {
		badFile := filepath.Join(t.TempDir(), "bad.json")
		if err := os.WriteFile(badFile, []byte(`{"GenuineIntel": {"profile": ""}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		var fullBundleFetched bool
		badFetcher := &fakeAssetFetcher{
			fn: func(_ context.Context, rec *sandboxAssetsRecord) (map[string]string, error) {
				if _, ok := rec.Assets[firecrackerAssetName]; ok {
					fullBundleFetched = true
				}
				return map[string]string{hardware.AssetCPUTemplateMap: badFile}, nil
			},
		}
		s := newWorkerSandboxSyncer(nil, nil, badFetcher, t.TempDir(), nil, nil)
		s.scratchDir = t.TempDir()
		s.probeCPUIdentity = func() (string, string, error) { return "GenuineIntel", "6:143", nil }
		_, err := s.versionAttrs(context.Background(), "uid-bad", atev1.SandboxClassMicroVM, fcWithMap)
		if !errors.Is(err, errPermanent) {
			t.Fatalf("err = %v, want errPermanent", err)
		}
		if fullBundleFetched {
			t.Fatalf("invalid cpu-template-map should fail before fetching full bundle")
		}
		if s.verifiedBundles[fcWithMap.hash] {
			t.Fatalf("invalid bundle should not be marked verified")
		}
	})

	t.Run("oversized map fails permanently", func(t *testing.T) {
		bigFile := filepath.Join(t.TempDir(), "big.json")
		if err := os.WriteFile(bigFile, bytes.Repeat([]byte(" "), (1<<20)+1), 0o600); err != nil {
			t.Fatal(err)
		}
		bigFetcher := &fakeAssetFetcher{
			fn: func(_ context.Context, _ *sandboxAssetsRecord) (map[string]string, error) {
				return map[string]string{hardware.AssetCPUTemplateMap: bigFile}, nil
			},
		}
		s := newWorkerSandboxSyncer(nil, nil, bigFetcher, t.TempDir(), nil, nil)
		s.scratchDir = t.TempDir()
		s.probeCPUIdentity = func() (string, string, error) { return "GenuineIntel", "6:143", nil }
		_, err := s.versionAttrs(context.Background(), "uid-big", atev1.SandboxClassMicroVM, fcWithMap)
		if !errors.Is(err, errPermanent) {
			t.Fatalf("err = %v, want errPermanent", err)
		}
	})

	t.Run("transient read error is not permanent", func(t *testing.T) {
		missingPath := filepath.Join(t.TempDir(), "does-not-exist.json")
		transientFetcher := &fakeAssetFetcher{
			fn: func(_ context.Context, _ *sandboxAssetsRecord) (map[string]string, error) {
				return map[string]string{hardware.AssetCPUTemplateMap: missingPath}, nil
			},
		}
		s := newWorkerSandboxSyncer(nil, nil, transientFetcher, t.TempDir(), nil, nil)
		s.scratchDir = t.TempDir()
		s.probeCPUIdentity = func() (string, string, error) { return "GenuineIntel", "6:143", nil }
		_, err := s.versionAttrs(context.Background(), "uid-transient", atev1.SandboxClassMicroVM, fcWithMap)
		if err == nil || errors.Is(err, errPermanent) {
			t.Fatalf("err = %v, want non-permanent error", err)
		}
	})
}

func TestValidateCPUTemplateWorkerCapabilities(t *testing.T) {
	rtWithModel := func(hash, model string) *ateletpb.WorkerSandboxRuntime {
		return &ateletpb.WorkerSandboxRuntime{
			Version: &ateletpb.VersionedSandboxCompat{
				SchemaVersion: hardware.SchemaVersionV1,
				Attributes: []*ateletpb.AttributeEntry{
					{Key: hardware.AttrArchitecture, Value: "amd64"},
					{Key: hardware.AttrSandboxBundleHash, Value: hash},
					{Key: hardware.AttrCPUModel, Value: model},
					{Key: hardware.AttrKVMTSC, Value: "2300000khz"},
				},
			},
		}
	}

	cases := []struct {
		name     string
		req      *ateletpb.SetWorkerSandboxRuntimesRequest
		wantCode codes.Code
	}{
		{
			name: "raw cpu_model allowed without capability",
			req: &ateletpb.SetWorkerSandboxRuntimesRequest{
				Epoch: 3,
				SandboxClasses: []*ateletpb.WorkerSandboxClass{{
					SandboxClass:   "microvm",
					DefaultRuntime: rtWithModel("9988", "6:143"),
				}},
			},
			wantCode: codes.OK,
		},
		{
			name: "template default runtime rejected without capability",
			req: &ateletpb.SetWorkerSandboxRuntimesRequest{
				Epoch: 3,
				SandboxClasses: []*ateletpb.WorkerSandboxClass{{
					SandboxClass:   "microvm",
					DefaultRuntime: rtWithModel("9988", "template:intel-t2"),
				}},
			},
			wantCode: codes.InvalidArgument,
		},
		{
			name: "template restorable runtime rejected without capability",
			req: &ateletpb.SetWorkerSandboxRuntimesRequest{
				Epoch: 3,
				SandboxClasses: []*ateletpb.WorkerSandboxClass{{
					SandboxClass:       "microvm",
					DefaultRuntime:     rtWithModel("9988", "6:143"),
					RestorableRuntimes: []*ateletpb.WorkerSandboxRuntime{rtWithModel("d547", "template:intel-t2")},
				}},
			},
			wantCode: codes.InvalidArgument,
		},
		{
			name: "template runtime accepted with capability",
			req: &ateletpb.SetWorkerSandboxRuntimesRequest{
				Epoch: 3,
				SandboxClasses: []*ateletpb.WorkerSandboxClass{{
					SandboxClass:         "microvm",
					DefaultRuntime:       rtWithModel("9988", "template:intel-t2"),
					DeclaredCapabilities: &ateletpb.WorkerCapabilities{Supported: []string{hardware.CapFirecrackerCPUTemplate}},
				}},
			},
			wantCode: codes.OK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workers := &fakeWorkerService{}
			svc := &workerSupportServer{workers: workers}
			_, err := svc.SetWorkerSandboxRuntimes(workerContext(t, "pod-a"), tc.req)
			if got := status.Code(err); got != tc.wantCode {
				t.Fatalf("SetWorkerSandboxRuntimes() code = %v (%v), want %v", got, err, tc.wantCode)
			}
			wantForwarded := 0
			if tc.wantCode == codes.OK {
				wantForwarded = 1
			}
			if len(workers.runtimesGot) != wantForwarded {
				t.Fatalf("forwarded %d requests, want %d", len(workers.runtimesGot), wantForwarded)
			}
		})
	}
}
