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

package hardware

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

const (
	// AssetCPUTemplateMap is the optional SandboxConfig asset name carrying a
	// JSON map from host CPU vendor/model to a normalized CPU profile and
	// Firecracker PUT /cpu-config payload.
	AssetCPUTemplateMap = "cpu-template-map"

	// CPUModelTemplatePrefix prefixes normalized AttrCPUModel values reported
	// when a host matches an entry in AssetCPUTemplateMap, keeping them
	// disjoint from raw host family:model strings on mainline Substrate.
	CPUModelTemplatePrefix = "template:"

	// CapFirecrackerCPUTemplate is the WorkerCapabilities token declared by
	// ateworker-firecracker builds that apply cpu-template-map via Firecracker
	// PUT /cpu-config. atelet refuses template:<profile> runtimes from workers
	// that do not declare this token.
	CapFirecrackerCPUTemplate = "firecracker-cpu-template"

	maxCPUTemplateMapBytes   = 1 << 20 // 1 MiB
	maxCPUTemplateProfileLen = 64

	// maxFirecrackerCPUConfigBytes matches Firecracker's default
	// HTTP_MAX_PAYLOAD_SIZE (50 KiB) for PUT /cpu-config requests.
	maxFirecrackerCPUConfigBytes = 51200
)

// ErrInvalidCPUTemplateMap indicates that a cpu-template-map asset is not
// valid JSON or violates the expected schema.
var ErrInvalidCPUTemplateMap = errors.New("invalid cpu-template-map")

// CPUTemplateVendorEntry defines a normalized CPU profile name and the
// per-host-model Firecracker /cpu-config payloads that mask each host model
// down to that common profile.
type CPUTemplateVendorEntry struct {
	Profile string                     `json:"profile"`
	Models  map[string]json.RawMessage `json:"models"`
}

// CPUTemplateMap maps host CPU vendor strings (e.g. "GenuineIntel") to a
// normalized profile and per-model Firecracker /cpu-config templates.
type CPUTemplateMap map[string]CPUTemplateVendorEntry

// TemplateCPUModel returns the AttrCPUModel compatibility value advertised for
// a host masked to profile.
func TemplateCPUModel(profile string) string {
	return CPUModelTemplatePrefix + profile
}

// ParseCPUTemplateMap decodes and validates a cpu-template-map JSON document.
func ParseCPUTemplateMap(data []byte) (CPUTemplateMap, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: empty document", ErrInvalidCPUTemplateMap)
	}
	if len(data) > maxCPUTemplateMapBytes {
		return nil, fmt.Errorf("%w: size %d exceeds %d bytes", ErrInvalidCPUTemplateMap, len(data), maxCPUTemplateMapBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var m CPUTemplateMap
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidCPUTemplateMap, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("%w: trailing content after JSON object", ErrInvalidCPUTemplateMap)
	}
	if m == nil {
		return nil, fmt.Errorf("%w: expected JSON object", ErrInvalidCPUTemplateMap)
	}
	if len(m) == 0 {
		return nil, fmt.Errorf("%w: empty map", ErrInvalidCPUTemplateMap)
	}
	for vendor, entry := range m {
		if vendor == "" {
			return nil, fmt.Errorf("%w: empty vendor key", ErrInvalidCPUTemplateMap)
		}
		if err := validateCPUTemplateProfile(entry.Profile); err != nil {
			return nil, fmt.Errorf("%w: vendor %q: %w", ErrInvalidCPUTemplateMap, vendor, err)
		}
		if len(entry.Models) == 0 {
			return nil, fmt.Errorf("%w: vendor %q has no model entries", ErrInvalidCPUTemplateMap, vendor)
		}
		for model, raw := range entry.Models {
			if model == "" {
				return nil, fmt.Errorf("%w: vendor %q has empty model key", ErrInvalidCPUTemplateMap, vendor)
			}
			var obj map[string]any
			if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
				return nil, fmt.Errorf("%w: vendor %q model %q must be a JSON object", ErrInvalidCPUTemplateMap, vendor, model)
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, raw); err != nil {
				return nil, fmt.Errorf("%w: vendor %q model %q: %w", ErrInvalidCPUTemplateMap, vendor, model, err)
			}
			if compact.Len() > maxFirecrackerCPUConfigBytes {
				return nil, fmt.Errorf("%w: vendor %q model %q compacted payload size %d exceeds %d bytes", ErrInvalidCPUTemplateMap, vendor, model, compact.Len(), maxFirecrackerCPUConfigBytes)
			}
			entry.Models[model] = json.RawMessage(compact.Bytes())
		}
	}
	return m, nil
}

func validateCPUTemplateProfile(profile string) error {
	if profile == "" || len(profile) > maxCPUTemplateProfileLen {
		return fmt.Errorf("profile %q must be 1..%d bytes", profile, maxCPUTemplateProfileLen)
	}
	for i := 0; i < len(profile); i++ {
		c := profile[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			continue
		}
		return fmt.Errorf("profile %q contains disallowed character %q", profile, c)
	}
	return nil
}

// LookupCPUTemplate reads the cpu-template-map JSON file at path and returns
// the matching profile name and Firecracker /cpu-config JSON payload for
// (vendor, model). When the host vendor or model is not listed, it returns
// matched=false and err=nil so callers fail closed to raw host CPU identity.
func LookupCPUTemplate(path, vendor, model string) (profile string, cpuConfig json.RawMessage, matched bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil, false, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxCPUTemplateMapBytes+1))
	if err != nil {
		return "", nil, false, err
	}
	if len(data) > maxCPUTemplateMapBytes {
		return "", nil, false, fmt.Errorf("%w: size exceeds %d bytes", ErrInvalidCPUTemplateMap, maxCPUTemplateMapBytes)
	}
	m, err := ParseCPUTemplateMap(data)
	if err != nil {
		return "", nil, false, err
	}
	entry, ok := m[vendor]
	if !ok {
		return "", nil, false, nil
	}
	cfg, ok := entry.Models[model]
	if !ok {
		return "", nil, false, nil
	}
	return entry.Profile, cfg, true, nil
}
