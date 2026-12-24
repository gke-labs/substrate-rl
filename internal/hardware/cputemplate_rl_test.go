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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLookupCPUTemplate(t *testing.T) {
	const validMap = `{
		"GenuineIntel": {
			"profile": "intel-t2",
			"models": {
				"6:85": {"cpuid_modifiers": [{"leaf": "0x1", "subleaf": "0x0", "flags": 0, "modifiers": []}]},
				"6:143": {"cpuid_modifiers": [{"leaf": "0x7", "subleaf": "0x0", "flags": 1, "modifiers": []}], "msr_modifiers": []}
			}
		}
	}`
	p := filepath.Join(t.TempDir(), "cpu-template-map.json")
	if err := os.WriteFile(p, []byte(validMap), 0o600); err != nil {
		t.Fatal(err)
	}

	profile, cfg, matched, err := LookupCPUTemplate(p, "GenuineIntel", "6:143")
	if err != nil {
		t.Fatalf("LookupCPUTemplate(6:143): %v", err)
	}
	if !matched || profile != "intel-t2" {
		t.Fatalf("got matched=%v profile=%q, want true intel-t2", matched, profile)
	}
	if got := TemplateCPUModel(profile); got != "template:intel-t2" {
		t.Fatalf("TemplateCPUModel = %q, want template:intel-t2", got)
	}
	if len(cfg) == 0 || cfg[0] != '{' {
		t.Fatalf("unexpected cpuConfig: %s", string(cfg))
	}

	// Same profile on Cascade Lake.
	profile2, cfg2, matched2, err := LookupCPUTemplate(p, "GenuineIntel", "6:85")
	if err != nil || !matched2 || profile2 != "intel-t2" || string(cfg2) == string(cfg) {
		t.Fatalf("Cascade Lake lookup got matched=%v profile=%q cfg=%s err=%v", matched2, profile2, string(cfg2), err)
	}

	// Unmapped vendor fails closed (no match, no error).
	if profile, cfg, matched, err := LookupCPUTemplate(p, "AuthenticAMD", "26:2"); err != nil || matched || profile != "" || cfg != nil {
		t.Fatalf("unmapped vendor got (%q, %s, %v, %v), want empty/false/nil", profile, string(cfg), matched, err)
	}

	// Unmapped Intel model fails closed.
	if profile, cfg, matched, err := LookupCPUTemplate(p, "GenuineIntel", "6:173"); err != nil || matched || profile != "" || cfg != nil {
		t.Fatalf("unmapped model got (%q, %s, %v, %v), want empty/false/nil", profile, string(cfg), matched, err)
	}

	// Oversized file fails with ErrInvalidCPUTemplateMap.
	bigPath := filepath.Join(t.TempDir(), "big.json")
	if err := os.WriteFile(bigPath, bytes.Repeat([]byte(" "), maxCPUTemplateMapBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := LookupCPUTemplate(bigPath, "GenuineIntel", "6:143"); !errors.Is(err, ErrInvalidCPUTemplateMap) {
		t.Fatalf("oversized file err = %v, want ErrInvalidCPUTemplateMap", err)
	}

	// Missing file returns an OS error, not ErrInvalidCPUTemplateMap.
	if _, _, _, err := LookupCPUTemplate(filepath.Join(t.TempDir(), "missing.json"), "GenuineIntel", "6:143"); err == nil || errors.Is(err, ErrInvalidCPUTemplateMap) {
		t.Fatalf("missing file err = %v, want non-schema OS error", err)
	}
}

func TestParseCPUTemplateMapErrors(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"empty", ""},
		{"empty object", "{}"},
		{"null", "null"},
		{"bad json", "{"},
		{"trailing garbage", `{}{}`},
		{"unknown field", `{"GenuineIntel": {"profile": "p", "extra": 1, "models": {"6:85": {}}}}`},
		{"empty vendor", `{"": {"profile": "p", "models": {"6:85": {}}}}`},
		{"empty profile", `{"GenuineIntel": {"profile": "", "models": {"6:85": {}}}}`},
		{"bad profile chars", `{"GenuineIntel": {"profile": "intel t2", "models": {"6:85": {}}}}`},
		{"empty models", `{"GenuineIntel": {"profile": "p", "models": {}}}`},
		{"empty model key", `{"GenuineIntel": {"profile": "p", "models": {"": {}}}}`},
		{"null model payload", `{"GenuineIntel": {"profile": "p", "models": {"6:85": null}}}`},
		{"array model payload", `{"GenuineIntel": {"profile": "p", "models": {"6:85": []}}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseCPUTemplateMap([]byte(tc.body))
			if !errors.Is(err, ErrInvalidCPUTemplateMap) {
				t.Fatalf("ParseCPUTemplateMap(%s) err = %v, want ErrInvalidCPUTemplateMap", tc.name, err)
			}
		})
	}
}

func TestParseCPUTemplateMapModelPayloadBounds(t *testing.T) {
	// Empty object (baseline host) and arbitrary top-level keys remain valid;
	// Firecracker owns /cpu-config schema key enforcement.
	valid, err := ParseCPUTemplateMap([]byte(`{
		"GenuineIntel": {
			"profile": "intel-t2",
			"models": {
				"6:63": {},
				"6:207": {"future_firecracker_field": []}
			}
		}
	}`))
	if err != nil {
		t.Fatalf("ParseCPUTemplateMap(empty/arbitrary keys): %v", err)
	}
	if string(valid["GenuineIntel"].Models["6:63"]) != "{}" {
		t.Fatalf("baseline model payload = %q, want {}", string(valid["GenuineIntel"].Models["6:63"]))
	}

	// Compacted payload at exactly maxFirecrackerCPUConfigBytes (with extra
	// pretty-printing whitespace in the input) is accepted.
	const prefix = `{"k":"`
	const suffix = `"}`
	exactValueLen := maxFirecrackerCPUConfigBytes - len(prefix) - len(suffix)
	exactPayload := fmt.Sprintf("  %s%s%s  ", prefix, strings.Repeat("a", exactValueLen), suffix)
	exactDoc := fmt.Sprintf(`{"GenuineIntel":{"profile":"intel-t2","models":{"6:207":%s}}}`, exactPayload)
	m, err := ParseCPUTemplateMap([]byte(exactDoc))
	if err != nil {
		t.Fatalf("ParseCPUTemplateMap(exact 50 KiB compacted): %v", err)
	}
	if got := len(m["GenuineIntel"].Models["6:207"]); got != maxFirecrackerCPUConfigBytes {
		t.Fatalf("compacted payload len = %d, want %d", got, maxFirecrackerCPUConfigBytes)
	}

	// One byte over maxFirecrackerCPUConfigBytes fails with ErrInvalidCPUTemplateMap.
	overPayload := fmt.Sprintf(`%s%s%s`, prefix, strings.Repeat("a", exactValueLen+1), suffix)
	overDoc := fmt.Sprintf(`{"GenuineIntel":{"profile":"intel-t2","models":{"6:207":%s}}}`, overPayload)
	if _, err := ParseCPUTemplateMap([]byte(overDoc)); !errors.Is(err, ErrInvalidCPUTemplateMap) {
		t.Fatalf("ParseCPUTemplateMap(50 KiB + 1) err = %v, want ErrInvalidCPUTemplateMap", err)
	}
}
