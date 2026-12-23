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

	"go.ate.dev/substrate/internal/hardware"
)

// microVMCPUModel returns the AttrCPUModel value for a microVM runtime version.
// When the version omits the optional cpu-template-map asset, or the host CPU
// is not listed in the map, it returns the raw host model unchanged. When the
// host matches a Firecracker template entry, it returns "template:<profile>",
// memoized by the cpu-template-map asset's SHA256 digest.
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

	paths, done, err := s.stageScratch(ctx, v.rec)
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
