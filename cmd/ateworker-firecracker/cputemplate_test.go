//go:build linux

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
	"sync/atomic"
	"testing"

	"go.ate.dev/substrate/internal/hardware"
)

func TestResolveCPUConfig(t *testing.T) {
	const mapJSON = `{
		"GenuineIntel": {
			"profile": "intel-t2",
			"models": {
				"6:85": {"cpuid_modifiers": [{"leaf": "0x1", "subleaf": "0x0", "flags": 0, "modifiers": []}]},
				"6:143": {"cpuid_modifiers": [{"leaf": "0x7", "subleaf": "0x0", "flags": 1, "modifiers": []}]}
			}
		}
	}`
	mapPath := filepath.Join(t.TempDir(), "cpu-template-map.json")
	if err := os.WriteFile(mapPath, []byte(mapJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	var probeCalls atomic.Int32
	svc := NewService("", "", false, 1, nil, nil, "", nil, WithCPUIdentityProbe(func() (string, string, error) {
		probeCalls.Add(1)
		return "GenuineIntel", "6:143", nil
	}))
	if cfg, err := svc.resolveCPUConfig(context.Background(), map[string]string{}); err != nil || cfg != nil {
		t.Fatalf("empty assetPaths got (%s, %v), want (nil, nil)", string(cfg), err)
	}
	if probeCalls.Load() != 0 {
		t.Fatalf("expected 0 CPU probes when asset absent, got %d", probeCalls.Load())
	}

	cfg, err := svc.resolveCPUConfig(context.Background(), map[string]string{hardware.AssetCPUTemplateMap: mapPath})
	if err != nil {
		t.Fatalf("resolveCPUConfig(6:143): %v", err)
	}
	if want := `{"cpuid_modifiers":[{"leaf":"0x7","subleaf":"0x0","flags":1,"modifiers":[]}]}`; string(cfg) != want {
		t.Fatalf("cpuConfig = %s, want %s", string(cfg), want)
	}
	// Second lookup reuses memoized host CPU identity.
	if _, err := svc.resolveCPUConfig(context.Background(), map[string]string{hardware.AssetCPUTemplateMap: mapPath}); err != nil {
		t.Fatalf("second resolveCPUConfig(6:143): %v", err)
	}
	if probeCalls.Load() != 1 {
		t.Fatalf("expected hostCPUIdentity to be memoized (1 probe), got %d", probeCalls.Load())
	}

	amdSvc := NewService("", "", false, 1, nil, nil, "", nil, WithCPUIdentityProbe(func() (string, string, error) {
		return "AuthenticAMD", "26:2", nil
	}))
	if cfg, err := amdSvc.resolveCPUConfig(context.Background(), map[string]string{hardware.AssetCPUTemplateMap: mapPath}); err != nil || cfg != nil {
		t.Fatalf("unmapped AMD got (%s, %v), want (nil, nil)", string(cfg), err)
	}

	// Propagates CPU identity probe errors.
	probeErr := errors.New("cpuinfo unreadable")
	errSvc := NewService("", "", false, 1, nil, nil, "", nil, WithCPUIdentityProbe(func() (string, string, error) {
		return "", "", probeErr
	}))
	if _, err := errSvc.resolveCPUConfig(context.Background(), map[string]string{hardware.AssetCPUTemplateMap: mapPath}); !errors.Is(err, probeErr) {
		t.Fatalf("probe error = %v, want %v", err, probeErr)
	}

	// Propagates invalid map / missing file errors.
	if _, err := svc.resolveCPUConfig(context.Background(), map[string]string{hardware.AssetCPUTemplateMap: filepath.Join(t.TempDir(), "missing.json")}); err == nil {
		t.Fatalf("expected error for missing cpu-template-map")
	}
}

func TestProbeKVMTSCRuntimeAttrs(t *testing.T) {
	attrs, err := probeKVMTSCRuntimeAttrs(context.Background(), func() (hardware.KVMTSCInfo, error) {
		return hardware.KVMTSCInfo{ScalingSupported: false, TSCKHz: 2699998}, nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := attrs[hardware.AttrKVMTSC]; got != "2699998khz" {
		t.Fatalf("kvm_tsc = %q, want 2699998khz", got)
	}

	scalable, err := probeKVMTSCRuntimeAttrs(context.Background(), func() (hardware.KVMTSCInfo, error) {
		return hardware.KVMTSCInfo{ScalingSupported: true}, nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := scalable[hardware.AttrKVMTSC]; got != hardware.KVMTSCScalable {
		t.Fatalf("kvm_tsc = %q, want %q", got, hardware.KVMTSCScalable)
	}

	omitted, err := probeKVMTSCRuntimeAttrs(context.Background(), func() (hardware.KVMTSCInfo, error) {
		return hardware.KVMTSCInfo{}, nil
	})
	if err != nil || omitted != nil {
		t.Fatalf("zero info got (%+v, %v), want (nil, nil)", omitted, err)
	}

	if _, err := probeKVMTSCRuntimeAttrs(context.Background(), func() (hardware.KVMTSCInfo, error) {
		return hardware.KVMTSCInfo{}, os.ErrNotExist
	}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("probe error = %v, want %v", err, os.ErrNotExist)
	}
}
