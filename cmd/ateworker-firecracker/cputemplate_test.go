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
	"os"
	"path/filepath"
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

	svc := &AteWorkerService{
		probeCPUIdentity: func() (string, string, error) { return "GenuineIntel", "6:143", nil },
	}
	if cfg, err := svc.resolveCPUConfig(context.Background(), map[string]string{}); err != nil || cfg != nil {
		t.Fatalf("empty assetPaths got (%s, %v), want (nil, nil)", string(cfg), err)
	}
	cfg, err := svc.resolveCPUConfig(context.Background(), map[string]string{hardware.AssetCPUTemplateMap: mapPath})
	if err != nil {
		t.Fatalf("resolveCPUConfig(6:143): %v", err)
	}
	if want := `{"cpuid_modifiers":[{"leaf":"0x7","subleaf":"0x0","flags":1,"modifiers":[]}]}`; string(cfg) != want {
		t.Fatalf("cpuConfig = %s, want %s", string(cfg), want)
	}

	amdSvc := &AteWorkerService{
		probeCPUIdentity: func() (string, string, error) { return "AuthenticAMD", "26:2", nil },
	}
	if cfg, err := amdSvc.resolveCPUConfig(context.Background(), map[string]string{hardware.AssetCPUTemplateMap: mapPath}); err != nil || cfg != nil {
		t.Fatalf("unmapped AMD got (%s, %v), want (nil, nil)", string(cfg), err)
	}
}

func TestProbeKVMTSCRuntimeAttrs(t *testing.T) {
	attrs := probeKVMTSCRuntimeAttrs(context.Background(), func() (hardware.KVMTSCInfo, error) {
		return hardware.KVMTSCInfo{ScalingSupported: false, TSCKHz: 2699998}, nil
	})
	if got := attrs[hardware.AttrKVMTSC]; got != "2700mhz" {
		t.Fatalf("kvm_tsc = %q, want 2700mhz", got)
	}

	scalable := probeKVMTSCRuntimeAttrs(context.Background(), func() (hardware.KVMTSCInfo, error) {
		return hardware.KVMTSCInfo{ScalingSupported: true}, nil
	})
	if got := scalable[hardware.AttrKVMTSC]; got != hardware.KVMTSCScalable {
		t.Fatalf("kvm_tsc = %q, want %q", got, hardware.KVMTSCScalable)
	}

	onErr := probeKVMTSCRuntimeAttrs(context.Background(), func() (hardware.KVMTSCInfo, error) {
		return hardware.KVMTSCInfo{}, os.ErrNotExist
	})
	if onErr != nil {
		t.Fatalf("expected nil on probe error, got %+v", onErr)
	}
}
