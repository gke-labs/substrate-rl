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

// FORK-ONLY(substrate-rl): property tests for CPU template and KVM TSC gating.

package hardware

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"go.ate.dev/substrate/api/ateapi/v1"
	"pgregory.net/rapid"
)

func tscCompat(val string, present bool) *ateapi.VersionedSandboxCompat {
	c := &ateapi.VersionedSandboxCompat{SchemaVersion: SchemaVersionV1}
	if present {
		c.Attributes = []*ateapi.AttributeEntry{{Key: AttrKVMTSC, Value: val}}
	}
	return c
}

// exactTSCSatisfied is an independent rational-arithmetic oracle for
// kvmTSCSatisfied on valid non-zero uint32 frequencies.
func exactTSCSatisfied(workerKHz, snapKHz uint32) bool {
	if snapKHz >= workerKHz {
		return true
	}
	diff := new(big.Rat).SetFrac64(int64(workerKHz)-int64(snapKHz), int64(workerKHz))
	tol := new(big.Rat).SetFrac64(200, 1_000_000)
	return diff.Cmp(tol) <= 0
}

func TestPropertyKVMTSCCompatibility(t *testing.T) {
	if got := FormatKVMTSCAttr(KVMTSCInfo{TSCKHz: 0}); got != "" {
		t.Fatalf("FormatKVMTSCAttr(TSCKHz=0) = %q, want empty", got)
	}
	if got := FormatKVMTSCAttr(KVMTSCInfo{ScalingSupported: true, TSCKHz: 0}); got != KVMTSCScalable {
		t.Fatalf("FormatKVMTSCAttr(scaling=true, TSCKHz=0) = %q, want %q", got, KVMTSCScalable)
	}

	rapid.Check(t, func(rt *rapid.T) {
		// Include multiples of 5000 so 200 ppm (1/5000) hits exact integer equality.
		wKHz := rapid.OneOf(
			rapid.Uint32Range(1, math.MaxUint32),
			rapid.Map(rapid.Uint32Range(1, math.MaxUint32/5000), func(k uint32) uint32 {
				return k * 5000
			}),
		).Draw(rt, "workerKHz")
		// Mix arbitrary frequencies with values right around the 200 ppm boundary.
		sKHz := rapid.OneOf(
			rapid.Uint32Range(1, math.MaxUint32),
			rapid.Custom(func(rt *rapid.T) uint32 {
				maxDrop := uint64(wKHz) * 200 / 1_000_000
				delta := rapid.OneOf(
					rapid.Just(int64(0)),
					rapid.Int64Range(-4, 4),
				).Draw(rt, "delta")
				cand := int64(wKHz) - int64(maxDrop) + delta
				if cand < 1 {
					return 1
				}
				if cand > math.MaxUint32 {
					return math.MaxUint32
				}
				return uint32(cand)
			}),
		).Draw(rt, "snapKHz")

		wAttr := FormatKVMTSCAttr(KVMTSCInfo{ScalingSupported: false, TSCKHz: wKHz})
		sAttr := FormatKVMTSCAttr(KVMTSCInfo{ScalingSupported: false, TSCKHz: sKHz})
		scalable := FormatKVMTSCAttr(KVMTSCInfo{ScalingSupported: true, TSCKHz: wKHz})
		if scalable != KVMTSCScalable {
			rt.Fatalf("FormatKVMTSCAttr(scaling=true) = %q, want %q", scalable, KVMTSCScalable)
		}

		// Reflexivity for every valid attribute (KVM_CAP_TSC_CONTROL=0 and 1).
		if !MatchesCompat(tscCompat(wAttr, true), tscCompat(wAttr, true)) {
			rt.Fatalf("not reflexive for %q", wAttr)
		}
		if !MatchesCompat(tscCompat(scalable, true), tscCompat(scalable, true)) {
			rt.Fatalf("not reflexive for scalable")
		}

		// KVM_CAP_TSC_CONTROL=1 restores any valid snapshot; =0 never restores scalable.
		if !MatchesCompat(tscCompat(scalable, true), tscCompat(sAttr, true)) {
			rt.Fatalf("scalable worker rejected valid snapshot %q", sAttr)
		}
		if MatchesCompat(tscCompat(wAttr, true), tscCompat(scalable, true)) {
			rt.Fatalf("non-scalable worker %q accepted scalable snapshot", wAttr)
		}

		// Missing attribute on worker fails closed; missing on snapshot passes.
		if MatchesCompat(tscCompat("", false), tscCompat(sAttr, true)) {
			rt.Fatalf("worker without kvm_tsc accepted snapshot %q", sAttr)
		}
		if MatchesCompat(tscCompat("", false), tscCompat(scalable, true)) {
			rt.Fatal("worker without kvm_tsc accepted scalable snapshot")
		}
		if !MatchesCompat(tscCompat(wAttr, true), tscCompat("", false)) {
			rt.Fatalf("worker %q rejected snapshot without kvm_tsc", wAttr)
		}

		// Exact rational oracle and directional monotonicity.
		got := MatchesCompat(tscCompat(wAttr, true), tscCompat(sAttr, true))
		want := exactTSCSatisfied(wKHz, sKHz)
		if got != want {
			rt.Fatalf("MatchesCompat(worker=%q, snap=%q) = %v, want %v", wAttr, sAttr, got, want)
		}

		// Sibling attributes and schema version remain enforced alongside kvm_tsc.
		wModel := rapid.SampledFrom([]string{"6:85", "6:143", "template:v1"}).Draw(rt, "wModel")
		sModel := rapid.SampledFrom([]string{"6:85", "6:143", "template:v1"}).Draw(rt, "sModel")
		wMulti := tscCompat(wAttr, true)
		wMulti.Attributes = append(wMulti.Attributes,
			&ateapi.AttributeEntry{Key: AttrCPUVendor, Value: "GenuineIntel"},
			&ateapi.AttributeEntry{Key: AttrCPUModel, Value: wModel},
		)
		sMulti := tscCompat(sAttr, true)
		sMulti.Attributes = append(sMulti.Attributes,
			&ateapi.AttributeEntry{Key: AttrCPUModel, Value: sModel},
		)
		if gotMulti := MatchesCompat(wMulti, sMulti); gotMulti != (want && wModel == sModel) {
			rt.Fatalf("multi-attr MatchesCompat(w=%q/%q, s=%q/%q) = %v, want %v", wAttr, wModel, sAttr, sModel, gotMulti, want && wModel == sModel)
		}
		sOtherSchema := tscCompat(sAttr, true)
		sOtherSchema.SchemaVersion = "v2"
		if MatchesCompat(tscCompat(wAttr, true), sOtherSchema) {
			rt.Fatal("MatchesCompat accepted mismatched schema version v2")
		}
		if got && sKHz < math.MaxUint32 {
			higher := FormatKVMTSCAttr(KVMTSCInfo{TSCKHz: sKHz + 1})
			if !MatchesCompat(tscCompat(wAttr, true), tscCompat(higher, true)) {
				rt.Fatalf("not monotone in snapKHz: worker=%q accepted %q, rejected %q", wAttr, sAttr, higher)
			}
		}
		// Directional asymmetry: strictly beyond 200 ppm, faster->slower passes
		// while slower->faster fails.
		if !want && !MatchesCompat(tscCompat(sAttr, true), tscCompat(wAttr, true)) {
			rt.Fatalf("expected faster snapshot %q to match slower worker %q", wAttr, sAttr)
		}
	})
}

func isCanonicalKVMTSC(s string) bool {
	if s == "scalable" {
		return true
	}
	num, ok := strings.CutSuffix(s, "khz")
	if !ok || len(num) == 0 || num[0] < '1' || num[0] > '9' {
		return false
	}
	for i := 1; i < len(num); i++ {
		if num[i] < '0' || num[i] > '9' {
			return false
		}
	}
	_, err := strconv.ParseUint(num, 10, 32)
	return err == nil
}

func TestPropertyKVMTSCMalformedFailsClosed(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		bad := rapid.OneOf(
			rapid.SampledFrom([]string{
				"", "0khz", "khz", "SCALABLE", " scalable", "scalable ",
				" 1000khz", "0x100khz", "1234567890123456789012345khz", "١٢٣khz",
			}),
			rapid.String().Filter(func(s string) bool { return !isCanonicalKVMTSC(s) }),
			rapid.Map(rapid.String(), func(s string) string { return s + "khz" }).Filter(func(s string) bool {
				return !isCanonicalKVMTSC(s)
			}),
			rapid.Custom(func(rt *rapid.T) string {
				return fmt.Sprintf("0%dkhz", rapid.Uint32().Draw(rt, "lead0"))
			}),
			rapid.Custom(func(rt *rapid.T) string {
				return fmt.Sprintf("%dkhz", rapid.Int64Range(math.MinInt64, -1).Draw(rt, "neg"))
			}),
			rapid.Custom(func(rt *rapid.T) string {
				return fmt.Sprintf("+%dkhz", rapid.Uint32Range(1, math.MaxUint32).Draw(rt, "plus"))
			}),
			rapid.Custom(func(rt *rapid.T) string {
				return fmt.Sprintf("%dkhz", rapid.Uint64Range(math.MaxUint32+1, math.MaxUint64).Draw(rt, "overflow"))
			}),
			rapid.Custom(func(rt *rapid.T) string {
				return fmt.Sprintf("%d_%dkhz", rapid.Uint16Range(1, 999).Draw(rt, "hi"), rapid.Uint16Range(0, 999).Draw(rt, "lo"))
			}),
			rapid.Custom(func(rt *rapid.T) string {
				return fmt.Sprintf("%d%s", rapid.Uint32Range(1, math.MaxUint32).Draw(rt, "n"),
					rapid.SampledFrom([]string{"", "kHz", "KHZ", "mhz", "hz", "khz ", "khz\x00"}).Draw(rt, "unit"))
			}),
		).Draw(rt, "bad")

		valid := FormatKVMTSCAttr(KVMTSCInfo{TSCKHz: rapid.Uint32Range(1, math.MaxUint32).Draw(rt, "valid")})
		if !MatchesCompat(tscCompat(valid, true), tscCompat(valid, true)) {
			rt.Fatalf("valid kvm_tsc %q rejected itself", valid)
		}
		if !MatchesCompat(tscCompat(KVMTSCScalable, true), tscCompat(valid, true)) {
			rt.Fatalf("scalable worker rejected valid kvm_tsc %q", valid)
		}
		for _, pair := range [][2]string{
			{bad, bad},
			{KVMTSCScalable, bad},
			{bad, KVMTSCScalable},
			{valid, bad},
			{bad, valid},
		} {
			if MatchesCompat(tscCompat(pair[0], true), tscCompat(pair[1], true)) {
				rt.Fatalf("malformed kvm_tsc accepted: worker=%q snap=%q", pair[0], pair[1])
			}
		}
	})
}

func TestPropertyCPUTemplateMapRoundTripAndBounds(t *testing.T) {
	dir := t.TempDir()
	mapPath := filepath.Join(dir, "map.json")

	// Pin the exact 1 MiB document-size boundary for both ParseCPUTemplateMap and LookupCPUTemplate.
	baseDoc := `{"GenuineIntel":{"profile":"` + strings.Repeat("a", maxCPUTemplateProfileLen) + `","models":{"6:85":{"k":"v"}}}}`
	for _, tc := range []struct {
		size   int
		wantOK bool
	}{
		{size: maxCPUTemplateMapBytes, wantOK: true},
		{size: maxCPUTemplateMapBytes + 1, wantOK: false},
	} {
		padded := baseDoc + strings.Repeat(" ", tc.size-len(baseDoc))
		_, perr := ParseCPUTemplateMap([]byte(padded))
		if tc.wantOK && perr != nil {
			t.Fatalf("ParseCPUTemplateMap(len=%d): unexpected err=%v", tc.size, perr)
		}
		if !tc.wantOK && !errors.Is(perr, ErrInvalidCPUTemplateMap) {
			t.Fatalf("ParseCPUTemplateMap(len=%d): err=%v, want ErrInvalidCPUTemplateMap", tc.size, perr)
		}
		if err := os.WriteFile(mapPath, []byte(padded), 0o600); err != nil {
			t.Fatal(err)
		}
		_, cfg, matched, lerr := LookupCPUTemplate(mapPath, "GenuineIntel", "6:85")
		if tc.wantOK {
			if lerr != nil || !matched || string(cfg) != `{"k":"v"}` {
				t.Fatalf("LookupCPUTemplate(len=%d) = (%s, %v, %v)", tc.size, cfg, matched, lerr)
			}
		} else if !errors.Is(lerr, ErrInvalidCPUTemplateMap) || matched {
			t.Fatalf("LookupCPUTemplate(len=%d) = (matched=%v, err=%v), want ErrInvalidCPUTemplateMap", tc.size, matched, lerr)
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		vendor := rapid.StringMatching(`[A-Za-z0-9_]{1,24}`).Draw(rt, "vendor")
		otherVendor := vendor + "_other"
		profile := rapid.OneOf(
			rapid.StringMatching(`[A-Za-z0-9._-]{1,64}`),
			rapid.StringMatching(`[A-Za-z0-9._-]{64}`),
		).Draw(rt, "profile")
		model := rapid.StringMatching(`[0-9]{1,3}:[0-9]{1,4}`).Draw(rt, "model")
		otherModel := model + "9"
		pad := rapid.StringMatching("[ \t\r\n]{0,8}").Draw(rt, "pad")
		nested := rapid.Bool().Draw(rt, "nested")
		extraEntry := rapid.Bool().Draw(rt, "extraEntry")

		overhead := len(`{"k":""}`)
		if nested {
			overhead = len(`{"k":"","n":{"a":[1,2]}}`)
		}
		valLen := rapid.OneOf(
			rapid.IntRange(0, 128),
			rapid.IntRange(maxFirecrackerCPUConfigBytes-overhead-2, maxFirecrackerCPUConfigBytes-overhead+2),
		).Draw(rt, "valLen")

		val := strings.Repeat("x", valLen)
		var payload, wantCompact string
		if nested {
			payload = fmt.Sprintf(`%s{%s"k"%s:%s"%s"%s,%s"n"%s:%s{%s"a"%s:%s[1,%s2]%s}%s}%s`,
				pad, pad, pad, pad, val, pad, pad, pad, pad, pad, pad, pad, pad, pad, pad, pad)
			wantCompact = `{"k":"` + val + `","n":{"a":[1,2]}}`
		} else {
			payload = fmt.Sprintf(`%s{%s"k"%s:%s"%s"%s}%s`, pad, pad, pad, pad, val, pad, pad)
			wantCompact = `{"k":"` + val + `"}`
		}

		modelsJSON := fmt.Sprintf(`%q:%s`, model, payload)
		secondVendor := vendor + "_2"
		secondModel := model + "0"
		if extraEntry {
			modelsJSON += fmt.Sprintf(`,%q:{"m":2}`, secondModel)
		}
		doc := fmt.Sprintf(`{%q:{"profile":%q,"models":{%s}}`, vendor, profile, modelsJSON)
		if extraEntry {
			doc += fmt.Sprintf(`,%q:{"profile":"alt","models":{%q:{"v":2}}}`, secondVendor, model)
		}
		doc += "}"

		switch rapid.IntRange(0, 9).Draw(rt, "docPad") {
		case 0:
			if len(doc) < maxCPUTemplateMapBytes {
				doc += strings.Repeat(" ", maxCPUTemplateMapBytes-len(doc))
			}
		case 1:
			if len(doc) <= maxCPUTemplateMapBytes {
				doc += strings.Repeat(" ", maxCPUTemplateMapBytes+1-len(doc))
			}
		}

		parsed, err := ParseCPUTemplateMap([]byte(doc))
		if len(doc) > maxCPUTemplateMapBytes || len(wantCompact) > maxFirecrackerCPUConfigBytes {
			if !errors.Is(err, ErrInvalidCPUTemplateMap) {
				rt.Fatalf("docLen=%d compactLen=%d: err=%v, want ErrInvalidCPUTemplateMap", len(doc), len(wantCompact), err)
			}
			return
		}
		if err != nil {
			rt.Fatalf("ParseCPUTemplateMap failed: %v", err)
		}
		gotCfg := parsed[vendor].Models[model]
		if string(gotCfg) != wantCompact {
			rt.Fatalf("compacted payload mismatch: got len=%d want len=%d", len(gotCfg), len(wantCompact))
		}
		// Re-marshaling and re-parsing is idempotent.
		remarshaled, err := json.Marshal(parsed)
		if err != nil {
			rt.Fatal(err)
		}
		reparsed, err := ParseCPUTemplateMap(remarshaled)
		if err != nil {
			rt.Fatalf("reparse: %v", err)
		}
		if !bytes.Equal(reparsed[vendor].Models[model], gotCfg) {
			rt.Fatalf("reparse changed compacted payload")
		}

		// TemplateCPUModel preserves the exact profile suffix and stays disjoint from raw family:model strings.
		gotModel := TemplateCPUModel(profile)
		if gotModel != CPUModelTemplatePrefix+profile || gotModel == model {
			rt.Fatalf("TemplateCPUModel(%q) = %q, want %q (raw=%q)", profile, gotModel, CPUModelTemplatePrefix+profile, model)
		}

		if err := os.WriteFile(mapPath, []byte(doc), 0o600); err != nil {
			rt.Fatal(err)
		}
		p, cfg, matched, err := LookupCPUTemplate(mapPath, vendor, model)
		if err != nil || !matched || p != profile || string(cfg) != wantCompact {
			rt.Fatalf("LookupCPUTemplate hit = (%q, len=%d, %v, %v)", p, len(cfg), matched, err)
		}
		if p, cfg, matched, err := LookupCPUTemplate(mapPath, vendor, otherModel); err != nil || matched || p != "" || cfg != nil {
			rt.Fatalf("LookupCPUTemplate model miss = (%q, %s, %v, %v)", p, cfg, matched, err)
		}
		if p, cfg, matched, err := LookupCPUTemplate(mapPath, otherVendor, model); err != nil || matched || p != "" || cfg != nil {
			rt.Fatalf("LookupCPUTemplate vendor miss = (%q, %s, %v, %v)", p, cfg, matched, err)
		}
		if extraEntry {
			if p, cfg, matched, err := LookupCPUTemplate(mapPath, secondVendor, model); err != nil || !matched || p != "alt" || string(cfg) != `{"v":2}` {
				rt.Fatalf("LookupCPUTemplate second vendor = (%q, %s, %v, %v)", p, cfg, matched, err)
			}
		}
	})
}

func isAllowedProfileByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
}

func TestPropertyCPUTemplateMapRejectsInvalidProfilesAndTrailing(t *testing.T) {
	assertProfileRejected := func(tb rapid.TB, profile string) {
		tb.Helper()
		raw, err := json.Marshal(CPUTemplateMap{
			"GenuineIntel": {Profile: profile, Models: map[string]json.RawMessage{"6:85": json.RawMessage(`{}`)}},
		})
		if err != nil {
			tb.Fatal(err)
		}
		if _, err := ParseCPUTemplateMap(raw); !errors.Is(err, ErrInvalidCPUTemplateMap) {
			tb.Fatalf("profile %q: err=%v, want ErrInvalidCPUTemplateMap", profile, err)
		}
	}

	t.Run("property", func(t *testing.T) {
		const validBase = `{"GenuineIntel":{"profile":"ok","models":{"6:85":{}}}}`
		rapid.Check(t, func(rt *rapid.T) {
			profile := rapid.OneOf(
				rapid.Just(""),
				rapid.Just(strings.Repeat("a", maxCPUTemplateProfileLen+1)),
				rapid.StringMatching(`[a-z]{65,96}`),
				rapid.Custom(func(rt *rapid.T) string {
					base := rapid.StringMatching(`[A-Za-z0-9._-]{0,16}`).Draw(rt, "base")
					ch := rapid.OneOf(
						rapid.SampledFrom([]byte{'@', '[', '`', '{', '/', ':', ',', '+', '\x00', '\x7f'}),
						rapid.Byte().Filter(func(b byte) bool { return !isAllowedProfileByte(b) }),
					).Draw(rt, "ch")
					pos := rapid.OneOf(
						rapid.Just(0),
						rapid.Just(len(base)),
						rapid.IntRange(0, len(base)),
					).Draw(rt, "pos")
					return base[:pos] + string(ch) + base[pos:]
				}),
			).Draw(rt, "badProfile")
			assertProfileRejected(rt, profile)

			ws := rapid.StringMatching("[ \t\r\n]{0,16}").Draw(rt, "ws")
			if _, err := ParseCPUTemplateMap([]byte(validBase + ws)); err != nil {
				rt.Fatalf("trailing whitespace %q rejected: %v", ws, err)
			}

			trailing := rapid.SampledFrom([]string{"{}", "null", "1", "[]", `"x"`, "junk"}).Draw(rt, "trailing")
			if _, err := ParseCPUTemplateMap([]byte(validBase + ws + trailing)); !errors.Is(err, ErrInvalidCPUTemplateMap) {
				rt.Fatalf("trailing %q: err=%v, want ErrInvalidCPUTemplateMap", trailing, err)
			}
		})
	})

	t.Run("ascii_boundaries_and_schema", func(t *testing.T) {
		for b := range 128 {
			c := byte(b)
			if isAllowedProfileByte(c) {
				continue
			}
			for _, p := range []string{string(c) + "ok", "o" + string(c) + "k", "ok" + string(c)} {
				assertProfileRejected(t, p)
			}
		}
		for _, badDoc := range []string{
			"",
			"null",
			"{}",
			`{"":{"profile":"ok","models":{"6:85":{}}}}`,
			`{"GenuineIntel":{"profile":"ok","models":{}}}`,
			`{"GenuineIntel":{"profile":"ok","models":{"":{}}}}`,
			`{"GenuineIntel":{"profile":"ok","extra":1,"models":{"6:85":{}}}}`,
			`{"GenuineIntel":{"profile":"ok","models":{"6:85":null}}}`,
			`{"GenuineIntel":{"profile":"ok","models":{"6:85":[]}}}`,
			`{"GenuineIntel":{"profile":"ok","models":{"6:85":1}}}`,
			`{"GenuineIntel":{"profile":"ok","models":{"6:85":"x"}}}`,
			`{"GenuineIntel":{"profile":"ok","models":{"6:85":true}}}`,
		} {
			if _, err := ParseCPUTemplateMap([]byte(badDoc)); !errors.Is(err, ErrInvalidCPUTemplateMap) {
				t.Fatalf("doc %q: err=%v, want ErrInvalidCPUTemplateMap", badDoc, err)
			}
		}
	})
}
