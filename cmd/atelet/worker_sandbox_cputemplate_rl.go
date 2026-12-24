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
	"slices"
	"strings"

	"go.ate.dev/substrate/internal/hardware"
	"go.ate.dev/substrate/internal/proto/ateletpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// microVMCPUModel validates and returns the AttrCPUModel value for a microVM
// runtime version before full-bundle asset staging. When the version omits the
// optional cpu-template-map asset, or the host CPU is not listed in the map,
// it returns the raw host model unchanged. When the host matches a Firecracker
// template entry, it returns "template:<profile>", memoized by the
// cpu-template-map asset's SHA256 digest.
func (s *workerSandboxSyncer) microVMCPUModel(ctx context.Context, v hashedVersion, vendor, model string) (string, error) {
	entry, ok := v.rec.Assets[hardware.AssetCPUTemplateMap]
	if !ok {
		return model, nil
	}
	if _, hasFC := v.rec.Assets[firecrackerAssetName]; !hasFC {
		return "", fmt.Errorf("%w: %q asset is only supported for Firecracker microVM bundles", errPermanent, hardware.AssetCPUTemplateMap)
	}
	digest := entry.SHA256
	if digest == "" {
		return "", fmt.Errorf("%w: microvm version has %q asset without sha256", errPermanent, hardware.AssetCPUTemplateMap)
	}

	s.mu.Lock()
	if cached, found := s.cpuTemplateModels[digest]; found {
		s.mu.Unlock()
		return cached, nil
	}
	s.mu.Unlock()

	// Stage only the small cpu-template-map asset so invalid configs fail
	// permanently without downloading or double-staging the full microVM bundle.
	mapRec := &sandboxAssetsRecord{
		SandboxClass: v.rec.SandboxClass,
		Assets:       map[string]assetEntry{hardware.AssetCPUTemplateMap: entry},
	}
	paths, done, err := s.stageScratch(ctx, mapRec)
	if err != nil {
		return "", err
	}
	defer done()

	mapPath := paths[hardware.AssetCPUTemplateMap]
	if mapPath == "" {
		return "", fmt.Errorf("%w: staged assets missing %q", errPermanent, hardware.AssetCPUTemplateMap)
	}
	profile, _, matched, err := hardware.LookupCPUTemplate(mapPath, vendor, model)
	if err != nil {
		if errors.Is(err, hardware.ErrInvalidCPUTemplateMap) {
			return "", fmt.Errorf("%w: while reading %q: %w", errPermanent, hardware.AssetCPUTemplateMap, err)
		}
		return "", fmt.Errorf("while reading %q: %w", hardware.AssetCPUTemplateMap, err)
	}

	resolved := model
	if matched {
		resolved = hardware.TemplateCPUModel(profile)
	}

	s.mu.Lock()
	if s.cpuTemplateModels == nil {
		s.cpuTemplateModels = make(map[string]string)
	}
	s.cpuTemplateModels[digest] = resolved
	s.mu.Unlock()
	return resolved, nil
}

// validateCPUTemplateWorkerCapabilities rejects SetWorkerSandboxRuntimes when
// any runtime advertises a template:<profile> cpu_model without the worker
// declaring hardware.CapFirecrackerCPUTemplate. This keeps older workers that
// ignore cpu-template-map from registering raw host CPUs as templated.
func validateCPUTemplateWorkerCapabilities(req *ateletpb.SetWorkerSandboxRuntimesRequest) error {
	for _, c := range req.GetSandboxClasses() {
		if !classUsesCPUTemplate(c) {
			continue
		}
		if slices.Contains(c.GetDeclaredCapabilities().GetSupported(), hardware.CapFirecrackerCPUTemplate) {
			continue
		}
		return status.Errorf(codes.InvalidArgument,
			"sandbox class %q advertises a %q %s without declaring capability %q",
			c.GetSandboxClass(), hardware.CPUModelTemplatePrefix, hardware.AttrCPUModel, hardware.CapFirecrackerCPUTemplate)
	}
	return nil
}

func classUsesCPUTemplate(c *ateletpb.WorkerSandboxClass) bool {
	if runtimeUsesCPUTemplate(c.GetDefaultRuntime()) {
		return true
	}
	for _, rt := range c.GetRestorableRuntimes() {
		if runtimeUsesCPUTemplate(rt) {
			return true
		}
	}
	return false
}

func runtimeUsesCPUTemplate(rt *ateletpb.WorkerSandboxRuntime) bool {
	for _, attr := range rt.GetVersion().GetAttributes() {
		if attr.GetKey() == hardware.AttrCPUModel && strings.HasPrefix(attr.GetValue(), hardware.CPUModelTemplatePrefix) {
			return true
		}
	}
	return false
}
