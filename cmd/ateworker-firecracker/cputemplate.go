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
	"encoding/json"
	"fmt"
	"log/slog"

	"go.ate.dev/substrate/internal/hardware"
	"go.ate.dev/substrate/internal/sandboxruntimes"
)

// ServiceOption configures optional dependencies of AteWorkerService.
type ServiceOption func(*AteWorkerService)

// WithCPUIdentityProbe overrides the host CPU identity probe used to resolve
// Firecracker cpu-template-map entries.
func WithCPUIdentityProbe(probe func() (vendor, model string, err error)) ServiceOption {
	return func(s *AteWorkerService) {
		s.probeCPUIdentity = probe
	}
}

func probeKVMTSCRuntimeAttrs(ctx context.Context, probe func() (hardware.KVMTSCInfo, error)) (sandboxruntimes.Attributes, error) {
	info, err := probe()
	if err != nil {
		return nil, err
	}
	val := hardware.FormatKVMTSCAttr(info)
	if val == "" {
		return nil, nil
	}
	slog.InfoContext(ctx, "Probed KVM TSC capability",
		slog.String("kvm_tsc", val),
		slog.Bool("scaling_supported", info.ScalingSupported),
		slog.Uint64("tsc_khz", uint64(info.TSCKHz)))
	return sandboxruntimes.Attributes{hardware.AttrKVMTSC: val}, nil
}

func (s *AteWorkerService) hostCPUIdentity() (vendor, model string, err error) {
	s.hostCPUMu.Lock()
	defer s.hostCPUMu.Unlock()
	if s.hostCPUVendor != "" {
		return s.hostCPUVendor, s.hostCPUModel, nil
	}
	vendor, model, err = s.probeCPUIdentity()
	if err != nil {
		return "", "", err
	}
	s.hostCPUVendor, s.hostCPUModel = vendor, model
	return vendor, model, nil
}

// resolveCPUConfig looks up the Firecracker PUT /cpu-config payload for this
// host when the actor's SandboxConfig includes a cpu-template-map asset. It
// returns nil without error when no map is configured or the host CPU is
// unmapped (matching atelet's fail-closed raw host CPU identity).
func (s *AteWorkerService) resolveCPUConfig(ctx context.Context, assetPaths map[string]string) (json.RawMessage, error) {
	mapPath := assetPaths[hardware.AssetCPUTemplateMap]
	if mapPath == "" {
		return nil, nil
	}
	vendor, model, err := s.hostCPUIdentity()
	if err != nil {
		return nil, fmt.Errorf("while probing host CPU identity for %s: %w", hardware.AssetCPUTemplateMap, err)
	}
	profile, cpuConfig, matched, err := hardware.LookupCPUTemplate(mapPath, vendor, model)
	if err != nil {
		return nil, fmt.Errorf("while resolving %s: %w", hardware.AssetCPUTemplateMap, err)
	}
	if !matched {
		slog.DebugContext(ctx, "No Firecracker CPU template matched host CPU; booting with raw host CPU",
			slog.String("cpu_vendor", vendor),
			slog.String("cpu_model", model))
		return nil, nil
	}
	slog.InfoContext(ctx, "Applying Firecracker CPU template",
		slog.String("cpu_vendor", vendor),
		slog.String("cpu_model", model),
		slog.String("cpu_template_profile", profile))
	return cpuConfig, nil
}
