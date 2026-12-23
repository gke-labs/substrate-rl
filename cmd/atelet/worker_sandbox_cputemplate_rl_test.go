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
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"

	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"go.ate.dev/substrate/internal/hardware"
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
	fetcher := &fakeAssetFetcher{
		fn: func(_ context.Context, rec *sandboxAssetsRecord) (map[string]string, error) {
			fetchCalls.Add(1)
			paths := make(map[string]string, len(rec.Assets))
			for name := range rec.Assets {
				if name == hardware.AssetCPUTemplateMap {
					paths[name] = mapFile
				} else {
					paths[name] = "/cache/" + name
				}
			}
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
			s := makeSyncer("GenuineIntel", model)
			attrs, err := s.versionAttrs(context.Background(), "uid-1", atev1.SandboxClassMicroVM, fcWithMap)
			if err != nil {
				t.Fatalf("model %s: versionAttrs: %v", model, err)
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
			// Default version still calls stageDefault once, but NOT stageScratch again.
			if fetchCalls.Load() != callsAfterFirst+1 {
				t.Fatalf("model %s: expected memoized lookup (calls %d -> %d)", model, callsAfterFirst, fetchCalls.Load())
			}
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

	t.Run("non-firecracker bundle with map fails permanently", func(t *testing.T) {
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
	})

	t.Run("invalid JSON fails permanently", func(t *testing.T) {
		badFile := filepath.Join(t.TempDir(), "bad.json")
		if err := os.WriteFile(badFile, []byte(`{"GenuineIntel": {"profile": ""}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		badFetcher := &fakeAssetFetcher{
			fn: func(_ context.Context, rec *sandboxAssetsRecord) (map[string]string, error) {
				return map[string]string{
					firecrackerAssetName:         "/cache/firecracker",
					hardware.AssetCPUTemplateMap: badFile,
				}, nil
			},
		}
		s := newWorkerSandboxSyncer(nil, nil, badFetcher, t.TempDir(), nil, nil)
		s.scratchDir = t.TempDir()
		s.probeCPUIdentity = func() (string, string, error) { return "GenuineIntel", "6:143", nil }
		_, err := s.versionAttrs(context.Background(), "uid-bad", atev1.SandboxClassMicroVM, fcWithMap)
		if !errors.Is(err, errPermanent) {
			t.Fatalf("err = %v, want errPermanent", err)
		}
	})
}
