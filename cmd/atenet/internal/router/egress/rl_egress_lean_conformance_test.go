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

// FORK-ONLY(substrate-rl): conformance and differential rapid tests comparing
// Go egress policy compilation, SNI rule sorting, hostname normalization, and
// CONNECT policy_json encoding against the Lean 4 model in
// _fork/formal/lean/SubstrateFormal/Egress/EgressModel.lean.

package egress

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"google.golang.org/protobuf/types/known/structpb"
	"pgregory.net/rapid"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/cmd/atenet/internal/router/extproc"
	"go.ate.dev/substrate/internal/egresspolicy"
)

const rlLeanTraceCheckEnv = "ATE_LEAN_TRACE_CHECK_BIN"

type rlGoldenTable struct {
	SchemaVersion     int                        `json:"schema_version"`
	Constants         rlGoldenConstants          `json:"constants"`
	PatternParseCases []rlGoldenPatternParseCase `json:"pattern_parse_cases"`
	PatternMatchCases []rlGoldenPatternMatchCase `json:"pattern_match_cases"`
	NormalizeCases    []rlGoldenNormalizeCase    `json:"normalize_cases"`
	TransportCases    []rlGoldenTransportCase    `json:"transport_cases"`
	TLSVerdictCases   []rlGoldenTLSVerdictCase   `json:"tls_verdict_cases"`
	PolicyCases       []rlGoldenPolicyCase       `json:"policy_cases"`
	StoreCases        []rlGoldenStoreCase        `json:"store_cases"`
}

type rlGoldenConstants struct {
	MetadataNamespace           string `json:"metadata_namespace"`
	PolicyJSONKey               string `json:"policy_json_key"`
	SNIRulesKey                 string `json:"sni_rules_key"`
	SNIRulePatternKey           string `json:"sni_rule_pattern_key"`
	SNIRuleModeKey              string `json:"sni_rule_mode_key"`
	HashFilterStateKey          string `json:"hash_filter_state_key"`
	HashNotSharedFilterStateKey string `json:"hash_not_shared_filter_state_key"`
	FilterChainFilterStateKey   string `json:"filter_chain_filter_state_key"`
	ModeMITM                    string `json:"mode_mitm"`
	ModePassthrough             string `json:"mode_passthrough"`
	VerdictMITM                 string `json:"verdict_mitm"`
	VerdictPassthrough          string `json:"verdict_passthrough"`
	VerdictCleartext            string `json:"verdict_cleartext"`
	VerdictDenied               string `json:"verdict_denied"`
	DefaultHTTPPort             uint16 `json:"default_http_port"`
	DefaultHTTPSPort            uint16 `json:"default_https_port"`
}

type rlGoldenPatternParseCase struct {
	Pattern string `json:"pattern"`
	Valid   bool   `json:"valid"`
	Rank    string `json:"rank"`
}

type rlGoldenPatternMatchCase struct {
	Pattern      string `json:"pattern"`
	ValidPattern bool   `json:"valid_pattern"`
	Hostname     string `json:"hostname"`
	Matches      bool   `json:"matches"`
}

type rlGoldenNormalizeCase struct {
	Raw        string `json:"raw"`
	OK         bool   `json:"ok"`
	Normalized string `json:"normalized"`
}

type rlGoldenTransportCase struct {
	HasTransport bool   `json:"has_transport"`
	Transport    string `json:"transport"`
	Verdict      string `json:"verdict"`
}

type rlGoldenSNIRule struct {
	Pattern string `json:"pattern"`
	Mode    string `json:"mode"`
}

type rlGoldenTLSVerdictCase struct {
	Name      string            `json:"name"`
	HasPolicy bool              `json:"has_policy"`
	Rules     []rlGoldenSNIRule `json:"rules"`
	HasSNI    bool              `json:"has_sni"`
	SNI       string            `json:"sni"`
	Verdict   string            `json:"verdict"`
}

type rlGoldenPortSpec struct {
	Kind    string  `json:"kind"`
	Numbers []int32 `json:"numbers,omitempty"`
}

// MarshalJSON keeps an explicit empty array for kind=="numbers" and omits
// numbers for all other kinds, matching the strict Lean oracle parser.
func (p rlGoldenPortSpec) MarshalJSON() ([]byte, error) {
	if p.Kind != "numbers" {
		return json.Marshal(struct {
			Kind string `json:"kind"`
		}{Kind: p.Kind})
	}
	nums := p.Numbers
	if nums == nil {
		nums = []int32{}
	}
	return json.Marshal(struct {
		Kind    string  `json:"kind"`
		Numbers []int32 `json:"numbers"`
	}{Kind: p.Kind, Numbers: nums})
}

type rlGoldenPolicyRule struct {
	Protocol  string           `json:"protocol"`
	Hostnames []string         `json:"hostnames"`
	Ports     rlGoldenPortSpec `json:"ports"`
}

type rlGoldenProbe struct {
	SNI     string `json:"sni"`
	Verdict string `json:"verdict"`
}

type rlGoldenPolicyCase struct {
	Name           string               `json:"name"`
	Port           uint16               `json:"port"`
	Rules          []rlGoldenPolicyRule `json:"rules"`
	NoAdmissionTie bool                 `json:"no_admission_tie"`
	SNIRules       []rlGoldenSNIRule    `json:"sni_rules"`
	Probes         []rlGoldenProbe      `json:"probes"`
}

type rlGoldenStoreAction struct {
	Action string            `json:"action"`
	SID    uint64            `json:"sid"`
	Key    *uint64           `json:"key,omitempty"`
	Rules  []rlGoldenSNIRule `json:"rules,omitempty"`
}

type rlGoldenStoreStep struct {
	Step        rlGoldenStoreAction `json:"step"`
	Outcome     string              `json:"outcome"`
	EntryCount  int                 `json:"entry_count"`
	Gauge       int                 `json:"gauge"`
	StreamCount int                 `json:"stream_count"`
}

type rlGoldenStoreCase struct {
	Name  string              `json:"name"`
	Trace []rlGoldenStoreStep `json:"trace"`
}

type rlWirePolicy struct {
	Rules []rlGoldenSNIRule `json:"rules"`
}

func rlDecodeStrict(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("unexpected trailing JSON (err=%v)", err)
	}
	return nil
}

func rlLoadGoldenTable(t *testing.T) rlGoldenTable {
	t.Helper()
	path := filepath.Join("..", "..", "..", "..", "dataplane", "envoy", "dynamic-modules", "egress-policy", "testdata", "rl_egress_model.golden.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden table %s: %v", path, err)
	}
	var table rlGoldenTable
	if err := rlDecodeStrict(raw, &table); err != nil {
		t.Fatalf("decode golden table %s: %v", path, err)
	}
	if table.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", table.SchemaVersion)
	}
	if len(table.PatternParseCases) == 0 ||
		len(table.PatternMatchCases) == 0 ||
		len(table.NormalizeCases) == 0 ||
		len(table.TransportCases) == 0 ||
		len(table.TLSVerdictCases) == 0 ||
		len(table.PolicyCases) == 0 ||
		len(table.StoreCases) == 0 {
		t.Fatal("golden table has an empty section")
	}
	return table
}

func rlPatternRank(pat string) (int, string) {
	if pat == "*" {
		return 2, "any"
	}
	if strings.HasPrefix(pat, "*.") {
		return 1, "wildcard"
	}
	return 0, "exact"
}

type rlTB interface {
	Helper()
	Fatalf(format string, args ...any)
}

func rlBuildProtoPorts(tb rlTB, spec rlGoldenPortSpec) *ateapi.Ports {
	tb.Helper()
	switch spec.Kind {
	case "unset":
		return nil
	case "empty":
		return &ateapi.Ports{}
	case "all":
		return &ateapi.Ports{All: &ateapi.AllPorts{}}
	case "numbers":
		return &ateapi.Ports{Numbers: slices.Clone(spec.Numbers)}
	default:
		tb.Fatalf("unknown ports kind %q", spec.Kind)
		return nil
	}
}

func rlBuildProtoPolicy(tb rlTB, rules []rlGoldenPolicyRule) *ateapi.EgressPolicy {
	tb.Helper()
	out := make([]*ateapi.EgressRule, len(rules))
	for i, r := range rules {
		p := rlBuildProtoPorts(tb, r.Ports)
		hosts := slices.Clone(r.Hostnames)
		switch r.Protocol {
		case "http":
			out[i] = &ateapi.EgressRule{Http: &ateapi.HttpRule{Hostnames: hosts, Ports: p}}
		case "https":
			out[i] = &ateapi.EgressRule{Https: &ateapi.HttpsRule{Hostnames: hosts, Ports: p}}
		case "tls_passthrough":
			out[i] = &ateapi.EgressRule{TlsPassthrough: &ateapi.TlsPassthroughRule{Hostnames: hosts, Ports: p}}
		default:
			tb.Fatalf("unknown protocol %q", r.Protocol)
		}
	}
	return &ateapi.EgressPolicy{Rules: out}
}

func rlToGoldenRules(rules []egresspolicy.SNIRule) []rlGoldenSNIRule {
	out := make([]rlGoldenSNIRule, len(rules))
	for i, r := range rules {
		out[i] = rlGoldenSNIRule{Pattern: r.Pattern, Mode: string(r.Mode)}
	}
	return out
}

func rlDecodeConnectMetadata(tb rlTB, md *structpb.Struct, wantPort uint16, wantUID string) []rlGoldenSNIRule {
	tb.Helper()
	egressNS := md.GetFields()[extproc.EgressMetadataNamespace].GetStructValue()
	if egressNS == nil {
		tb.Fatalf("missing metadata namespace %q", extproc.EgressMetadataNamespace)
	}
	if got, want := egressNS.GetFields()[extproc.EgressDialedPortKey].GetStringValue(), strconv.Itoa(int(wantPort)); got != want {
		tb.Fatalf("dialed_port = %q, want %q", got, want)
	}
	if wantUID != "" {
		if got := egressNS.GetFields()[extproc.EgressActorUIDKey].GetStringValue(); got != wantUID {
			tb.Fatalf("actor_uid = %q, want %q", got, wantUID)
		}
	}
	policyNS := md.GetFields()[extproc.EgressPolicyMetadataNamespace].GetStructValue()
	if policyNS == nil {
		tb.Fatalf("missing metadata namespace %q", extproc.EgressPolicyMetadataNamespace)
	}
	rawVal, ok := policyNS.GetFields()[extproc.EgressPolicyJSONKey]
	if !ok {
		tb.Fatalf("missing metadata key %q", extproc.EgressPolicyJSONKey)
	}
	rawJSON := rawVal.GetStringValue()
	var wire rlWirePolicy
	if err := rlDecodeStrict([]byte(rawJSON), &wire); err != nil {
		tb.Fatalf("decode policy_json %q: %v", rawJSON, err)
	}
	if wire.Rules == nil {
		tb.Fatalf("policy_json %q has missing or null rules", rawJSON)
	}
	return wire.Rules
}

func rlGoTLSVerdict(tb rlTB, hasPolicy bool, rules []rlGoldenSNIRule, hasSNI bool, rawSNI string) (string, string) {
	tb.Helper()
	if !hasPolicy || !hasSNI {
		return extproc.EgressFilterChainDenied, ""
	}
	host, ok := egresspolicy.NormalizeHostname(rawSNI)
	if !ok {
		return extproc.EgressFilterChainDenied, ""
	}
	for _, r := range rules {
		pat, err := egresspolicy.ParseHostnamePattern(r.Pattern)
		if err != nil {
			tb.Fatalf("parse rule pattern %q: %v", r.Pattern, err)
		}
		if !pat.Matches(host) {
			continue
		}
		switch egresspolicy.SNIMode(r.Mode) {
		case egresspolicy.SNIModeMITM:
			return extproc.EgressFilterChainMITM, r.Pattern
		case egresspolicy.SNIModePassthrough:
			return extproc.EgressFilterChainPassthrough, r.Pattern
		default:
			return extproc.EgressFilterChainDenied, r.Pattern
		}
	}
	return extproc.EgressFilterChainDenied, ""
}

func rlHTTPSRuleMatchesPort(spec rlGoldenPortSpec, port uint16) (matched, named bool) {
	switch spec.Kind {
	case "unset":
		return port == 443, true
	case "all":
		return true, false
	case "numbers":
		for _, n := range spec.Numbers {
			if n >= 1 && n <= 65535 && uint16(n) == port {
				return true, true
			}
		}
	}
	return false, false
}

// rlWinningHTTPSRuleIndex returns the index of the first https rule carrying
// the winning SNI pattern on port, preferring a named port over all ports.
func rlWinningHTTPSRuleIndex(rules []rlGoldenPolicyRule, winPat string, port uint16) int {
	for _, wantNamed := range []bool{true, false} {
		for i, r := range rules {
			if r.Protocol != "https" || !slices.Contains(r.Hostnames, winPat) {
				continue
			}
			if matched, named := rlHTTPSRuleMatchesPort(r.Ports, port); matched && named == wantNamed {
				return i
			}
		}
	}
	return -1
}

func rlExpectedCompileErrCount(rules []rlGoldenPolicyRule) int {
	errs := 0
	for _, r := range rules {
		for _, h := range r.Hostnames {
			if _, err := egresspolicy.ParseHostnamePattern(h); err != nil {
				errs++
			}
		}
		if r.Protocol == "tls_passthrough" && r.Ports.Kind == "unset" {
			errs++
		}
		if r.Ports.Kind == "numbers" {
			for _, n := range r.Ports.Numbers {
				if n < 1 || n > 65535 {
					errs++
				}
			}
		}
	}
	return errs
}

func rlConnectRequest(xfcc string, port uint16) *extproc.RequestMetadata {
	headers := []*corev3.HeaderValue{
		{Key: ":method", RawValue: []byte("CONNECT")},
		{Key: ":authority", RawValue: []byte(fmt.Sprintf("192.0.2.10:%d", port))},
		{Key: forwardedClientCertHeader, RawValue: []byte(xfcc)},
	}
	return extproc.NewRequestMetadata(headers, map[string]*structpb.Struct{
		"envoy.filters.http.ext_proc": {
			Fields: map[string]*structpb.Value{
				extproc.FilterChainNameAttribute: structpb.NewStringValue(extproc.EgressFilterChainName),
			},
		},
	})
}

func TestRLLeanEgressGoldenConformance(t *testing.T) {
	table := rlLoadGoldenTable(t)

	t.Run("constants", func(t *testing.T) {
		c := table.Constants
		checks := []struct {
			name, got, want string
		}{
			{"metadata_namespace", extproc.EgressPolicyMetadataNamespace, c.MetadataNamespace},
			{"policy_json_key", extproc.EgressPolicyJSONKey, c.PolicyJSONKey},
			{"sni_rules_key", extproc.EgressSNIRulesKey, c.SNIRulesKey},
			{"sni_rule_pattern_key", extproc.EgressSNIRulePatternKey, c.SNIRulePatternKey},
			{"sni_rule_mode_key", extproc.EgressSNIRuleModeKey, c.SNIRuleModeKey},
			{"hash_filter_state_key", extproc.EgressPolicyHashFilterStateKey, c.HashFilterStateKey},
			{"hash_not_shared_filter_state_key", extproc.EgressPolicyHashFilterStateKey + ".not_shared", c.HashNotSharedFilterStateKey},
			{"filter_chain_filter_state_key", extproc.EgressFilterChainFilterStateKey, c.FilterChainFilterStateKey},
			{"mode_mitm", string(egresspolicy.SNIModeMITM), c.ModeMITM},
			{"mode_passthrough", string(egresspolicy.SNIModePassthrough), c.ModePassthrough},
			{"verdict_mitm", extproc.EgressFilterChainMITM, c.VerdictMITM},
			{"verdict_passthrough", extproc.EgressFilterChainPassthrough, c.VerdictPassthrough},
			{"verdict_cleartext", extproc.EgressFilterChainCleartext, c.VerdictCleartext},
			{"verdict_denied", extproc.EgressFilterChainDenied, c.VerdictDenied},
		}
		for _, ch := range checks {
			if ch.got != ch.want {
				t.Errorf("%s = %q, want %q", ch.name, ch.got, ch.want)
			}
		}

		httpPol, errs := egresspolicy.Compile(httpPolicy("api.example.com"))
		if len(errs) != 0 {
			t.Fatalf("compile default http policy: %v", errs)
		}
		if !httpPol.EvaluateRequest(egresspolicy.Destination{Hostname: "api.example.com", Port: c.DefaultHTTPPort}, false).Allowed {
			t.Errorf("default http policy did not allow port %d", c.DefaultHTTPPort)
		}
		if httpPol.EvaluateRequest(egresspolicy.Destination{Hostname: "api.example.com", Port: c.DefaultHTTPPort + 1}, false).Allowed {
			t.Errorf("default http policy unexpectedly allowed port %d", c.DefaultHTTPPort+1)
		}

		httpsPol, errs := egresspolicy.Compile(httpsPolicy("api.example.com"))
		if len(errs) != 0 {
			t.Fatalf("compile default https policy: %v", errs)
		}
		if got := httpsPol.SNIRules(c.DefaultHTTPSPort); len(got) != 1 {
			t.Errorf("default https policy SNIRules(%d) = %v, want 1 rule", c.DefaultHTTPSPort, got)
		}
		if got := httpsPol.SNIRules(c.DefaultHTTPSPort + 1); len(got) != 0 {
			t.Errorf("default https policy SNIRules(%d) = %v, want empty", c.DefaultHTTPSPort+1, got)
		}
	})

	t.Run("pattern_parse_and_match", func(t *testing.T) {
		for _, tc := range table.PatternParseCases {
			_, gotRank := rlPatternRank(tc.Pattern)
			if gotRank != tc.Rank {
				t.Errorf("rank(%q) = %q, want %q", tc.Pattern, gotRank, tc.Rank)
			}
			pat, err := egresspolicy.ParseHostnamePattern(tc.Pattern)
			if (err == nil) != tc.Valid {
				t.Errorf("ParseHostnamePattern(%q) valid=%v (err=%v), want %v", tc.Pattern, err == nil, err, tc.Valid)
				continue
			}
			if tc.Valid && pat.String() != tc.Pattern {
				t.Errorf("ParseHostnamePattern(%q).String() = %q", tc.Pattern, pat.String())
			}
		}

		for _, tc := range table.PatternMatchCases {
			pat, err := egresspolicy.ParseHostnamePattern(tc.Pattern)
			if !tc.ValidPattern {
				if err == nil {
					t.Errorf("ParseHostnamePattern(%q) succeeded, want error", tc.Pattern)
				}
				continue
			}
			if err != nil {
				t.Errorf("ParseHostnamePattern(%q): %v", tc.Pattern, err)
				continue
			}
			if got := pat.Matches(tc.Hostname); got != tc.Matches {
				t.Errorf("Matches(%q, %q) = %v, want %v", tc.Pattern, tc.Hostname, got, tc.Matches)
			}
		}
	})

	t.Run("normalize", func(t *testing.T) {
		for _, tc := range table.NormalizeCases {
			got, ok := egresspolicy.NormalizeHostname(tc.Raw)
			if ok != tc.OK || got != tc.Normalized {
				t.Errorf("NormalizeHostname(%q) = (%q, %v), want (%q, %v)", tc.Raw, got, ok, tc.Normalized, tc.OK)
			}
			if tc.OK {
				want := egresspolicy.Destination{Hostname: tc.Normalized, Port: 443}
				if dest := connectionDestination(tc.Raw, 443); dest != want {
					t.Errorf("connectionDestination(%q, 443) = %+v, want %+v", tc.Raw, dest, want)
				}
			}
		}
	})

	t.Run("tls_verdicts", func(t *testing.T) {
		for _, tc := range table.TLSVerdictCases {
			got, _ := rlGoTLSVerdict(t, tc.HasPolicy, tc.Rules, tc.HasSNI, tc.SNI)
			if got != tc.Verdict {
				t.Errorf("case %s: verdict = %q, want %q", tc.Name, got, tc.Verdict)
			}
		}
	})

	t.Run("policy_cases", func(t *testing.T) {
		ca := newTestCA(t, "rl-lean-egress-ca")
		leaf := ca.issueActorCert(t, testActorSPIFFEID,
			withWorkerForActorIdentity(t, testEgressAtespace, testEgressActor, testEgressActorUID))
		xfcc := xfccHeader(leaf)
		dialIP := netip.MustParseAddr("192.0.2.10")
		wantCompileErrs := map[string]int{
			"passthrough_unset_ports_dropped":        1,
			"passthrough_unset_ports_dropped_port_0": 1,
			"invalid_entries_dropped":                8,
			"invalid_port_wrap_443":                  2,
			"invalid_port_wrap_4464":                 1,
			"invalid_port_wrap_0":                    2,
			"invalid_port_wrap_65535":                1,
		}

		for _, pc := range table.PolicyCases {
			protoPol := rlBuildProtoPolicy(t, pc.Rules)
			compiled, errs := egresspolicy.Compile(protoPol)
			if want := wantCompileErrs[pc.Name]; len(errs) != want {
				t.Errorf("case %s: Compile returned %d errors (%v), want %d", pc.Name, len(errs), errs, want)
			}
			if compiled.RuleCount() != len(pc.Rules) {
				t.Fatalf("case %s: RuleCount = %d, want %d", pc.Name, compiled.RuleCount(), len(pc.Rules))
			}

			gotSNI := compiled.SNIRules(pc.Port)
			got := rlToGoldenRules(gotSNI)
			if !slices.Equal(got, pc.SNIRules) {
				t.Errorf("case %s: SNIRules(%d) = %+v, want %+v", pc.Name, pc.Port, got, pc.SNIRules)
			}

			md, err := connectMetadata(egresspolicy.Destination{IP: dialIP, Port: pc.Port}, testEgressActorUID, gotSNI)
			if err != nil {
				t.Fatalf("case %s: connectMetadata: %v", pc.Name, err)
			}
			if decoded := rlDecodeConnectMetadata(t, md, pc.Port, testEgressActorUID); !slices.Equal(decoded, pc.SNIRules) {
				t.Errorf("case %s: connectMetadata policy_json = %+v, want %+v", pc.Name, decoded, pc.SNIRules)
			}

			if pc.Port > 0 {
				h := New(&egressMockClient{actor: runningActor(), policy: protoPol}, ca.loadRoots, 0, nil, nil, nil, nil)
				res, err := h.HandleRequestHeaders(context.Background(), rlConnectRequest(xfcc, pc.Port))
				if len(pc.Rules) == 0 {
					if err == nil {
						t.Errorf("case %s: expected empty policy CONNECT to be rejected", pc.Name)
					}
				} else {
					if err != nil {
						t.Fatalf("case %s: HandleRequestHeaders: %v", pc.Name, err)
					}
					if decoded := rlDecodeConnectMetadata(t, res.DynamicMetadata, pc.Port, testEgressActorUID); !slices.Equal(decoded, pc.SNIRules) {
						t.Errorf("case %s: CONNECT policy_json = %+v, want %+v", pc.Name, decoded, pc.SNIRules)
					}
				}
			}

			for _, probe := range pc.Probes {
				v, _ := rlGoTLSVerdict(t, true, got, true, probe.SNI)
				if v != probe.Verdict {
					t.Errorf("case %s probe %q: verdict = %q, want %q", pc.Name, probe.SNI, v, probe.Verdict)
				}
				if pc.Port > 0 && probe.Verdict == extproc.EgressFilterChainMITM {
					norm, ok := egresspolicy.NormalizeHostname(probe.SNI)
					if !ok {
						t.Errorf("case %s probe %q: NormalizeHostname rejected MITM probe", pc.Name, probe.SNI)
						continue
					}
					_, winPat := rlGoTLSVerdict(t, true, pc.SNIRules, true, probe.SNI)
					wantIdx := rlWinningHTTPSRuleIndex(pc.Rules, winPat, pc.Port)
					dec := compiled.EvaluateRequest(egresspolicy.Destination{Hostname: norm, Port: pc.Port}, true)
					if !dec.Allowed || dec.RuleIndex != wantIdx {
						t.Errorf("case %s probe %q: EvaluateRequest = (allowed=%v, rule=%d), want (true, %d)",
							pc.Name, probe.SNI, dec.Allowed, dec.RuleIndex, wantIdx)
					}
				}
			}
		}
	})

	t.Run("rust_only_sections_well_formed", func(t *testing.T) {
		for _, tc := range table.TransportCases {
			switch tc.Verdict {
			case "tls_inspect", extproc.EgressFilterChainCleartext, extproc.EgressFilterChainDenied:
			default:
				t.Errorf("transport case (%v, %q): unexpected verdict %q", tc.HasTransport, tc.Transport, tc.Verdict)
			}
		}
		for _, sc := range table.StoreCases {
			if len(sc.Trace) == 0 {
				t.Errorf("store case %s: empty trace", sc.Name)
			}
			for i, step := range sc.Trace {
				if step.Gauge != step.EntryCount {
					t.Errorf("store case %s step %d: gauge=%d entry_count=%d", sc.Name, i, step.Gauge, step.EntryCount)
				}
				if step.StreamCount == 0 && step.EntryCount != 0 {
					t.Errorf("store case %s step %d: stream_count=0 entry_count=%d", sc.Name, i, step.EntryCount)
				}
			}
		}
	})
}

var rlCuratedPatterns = []string{
	"*",
	"*.example.com",
	"*.a.b.com",
	"*.b.com",
	"*.com",
	"example.com",
	"api.example.com",
	"x.a.b.com",
	"k.example.com",
	"az.example.com",
	"localhost",
	"1.example.com",
	"a-b.example.com",
	"xn--bcher-kva.example",
	"",
	"*.",
	"**",
	"*.*.example.com",
	"**.example.com",
	"*example.com",
	"api.*.example.com",
	"API.example.com",
	"example.com.",
	"192.0.2.1",
	"01.2.3.4",
	"example.123",
	"example.0",
	"example.9",
	"2001:db8::1",
	"-a.example.com",
	"a-.example.com",
	"foo..example.com",
	"\u212a.example.com",
	"b\u00fccher.example",
	strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61), // 253 bytes
	strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 62), // 254 bytes
}

var rlCuratedHostnames = []string{
	"",
	".",
	"..",
	"a",
	"1",
	"localhost",
	"LOCALHOST.",
	"example.com",
	"api.example.com",
	"API.Example.COM.",
	"AZ.Example.COM.",
	"api.example.com..",
	".example.com",
	"evil-example.com",
	"xexample.com",
	"a.b.example.com",
	"a.b.com",
	"x.a.b.com",
	"y.a.b.com",
	"z.y.a.b.com",
	"b.com",
	"K.example.com",
	"\u212a.example.com",
	"b\u00fccher.example.",
	"192.0.2.1",
	"01.2.3.4.",
	"example.123",
	"example.0",
	"example.9",
	"2001:db8::1",
	"_dmarc.example.com.",
	"-a.example.com",
	"a-.example.com",
	"a-b.example.com",
	"1.example.com",
	"a.",
	"exa mple.com",
	"example.com:443",
	"XN--BCHER-KVA.EXAMPLE.",
	strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61) + ".", // 253 bytes after dot
	strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 62),       // 254 bytes
}

var rlHotPatterns = []string{
	"*",
	"*.example.com",
	"*.a.b.com",
	"*.b.com",
	"*.com",
	"api.example.com",
	"k.example.com",
	"az.example.com",
	"example.com",
	"x.a.b.com",
}

var rlHotHostnames = []string{
	"api.example.com",
	"API.Example.COM.",
	"AZ.Example.COM.",
	"www.example.com",
	"example.com",
	"a.b.example.com",
	"x.a.b.com",
	"y.a.b.com",
	"a.b.com",
	"K.example.com",
	"other.test",
}

var rlEdgeHostnames = []string{
	"\u212a.example.com",
	"\u212a.example.com.",
	"\u212a.test",
	"b\u00fccher.example.",
	"AZ.Example.COM.",
	"Z.example.com",
	"example.0",
	"example.9",
	"0",
	"9",
	"api.example.com..",
}

var rlLabelAlphabet = []rune("abcxyz019-")
var rlMixedLabelAlphabet = []rune("abczABCZ019-_")

func rlGenLabel(rt *rapid.T, name string, alphabet []rune) string {
	return rapid.StringOfN(rapid.SampledFrom(alphabet), 1, 12, -1).Draw(rt, name)
}

func rlGenPattern(rt *rapid.T, name string) string {
	switch rapid.IntRange(0, 3).Draw(rt, name+"_bucket") {
	case 0, 1:
		return rapid.SampledFrom(rlHotPatterns).Draw(rt, name+"_hot")
	case 2:
		return rapid.SampledFrom(rlCuratedPatterns).Draw(rt, name+"_pick")
	}
	n := rapid.IntRange(1, 4).Draw(rt, name+"_labels")
	labels := make([]string, n)
	for i := range n {
		labels[i] = rlGenLabel(rt, fmt.Sprintf("%s_l%d", name, i), rlLabelAlphabet)
	}
	base := strings.Join(labels, ".")
	if rapid.Bool().Draw(rt, name+"_wild") {
		return "*." + base
	}
	return base
}

func rlGenHostname(rt *rapid.T, name string) string {
	switch rapid.IntRange(0, 9).Draw(rt, name+"_bucket") {
	case 0, 1, 2, 3:
		return rapid.SampledFrom(rlEdgeHostnames).Draw(rt, name+"_edge")
	case 4, 5:
		return rapid.SampledFrom(rlHotHostnames).Draw(rt, name+"_hot")
	case 6, 7:
		return rapid.SampledFrom(rlCuratedHostnames).Draw(rt, name+"_pick")
	}
	n := rapid.IntRange(1, 4).Draw(rt, name+"_labels")
	labels := make([]string, n)
	for i := range n {
		labels[i] = rlGenLabel(rt, fmt.Sprintf("%s_l%d", name, i), rlMixedLabelAlphabet)
	}
	suffix := rapid.SampledFrom([]string{"", ".", ".."}).Draw(rt, name+"_dot")
	return strings.Join(labels, ".") + suffix
}

func rlDeriveHostFromPattern(rt *rapid.T, name, pat string) string {
	if suf, ok := strings.CutPrefix(pat, "*."); ok {
		lbl := rapid.SampledFrom([]string{"api", "z", "a-0"}).Draw(rt, name+"_lbl")
		return rapid.SampledFrom([]string{
			lbl + "." + suf,
			"." + suf,
			suf,
			"x" + suf,
			"a.b." + suf,
		}).Draw(rt, name+"_wild")
	}
	if pat == "*" {
		return rapid.SampledFrom(rlHotHostnames).Draw(rt, name+"_star")
	}
	return rapid.SampledFrom([]string{
		pat,
		strings.ToUpper(pat) + ".",
		"sub." + pat,
		pat + "..",
	}).Draw(rt, name+"_exact")
}

func rlGenHostForPattern(rt *rapid.T, name, pat string) string {
	if rapid.IntRange(0, 9).Draw(rt, name+"_mode") < 7 {
		return rlDeriveHostFromPattern(rt, name+"_d", pat)
	}
	return rlGenHostname(rt, name+"_g")
}

func rlGenMatchingSNI(rt *rapid.T, name, pat string) string {
	if suf, ok := strings.CutPrefix(pat, "*."); ok {
		lbl := rapid.SampledFrom([]string{"api", "az", "www"}).Draw(rt, name+"_lbl")
		return rapid.SampledFrom([]string{
			lbl + "." + suf,
			strings.ToUpper(lbl+"."+suf) + ".",
			"." + suf,
			suf,
			"a.b." + suf,
		}).Draw(rt, name+"_wild")
	}
	if pat == "*" {
		return rapid.SampledFrom(rlHotHostnames).Draw(rt, name+"_star")
	}
	return rapid.SampledFrom([]string{
		pat,
		strings.ToUpper(pat) + ".",
		"sub." + pat,
	}).Draw(rt, name+"_exact")
}

var rlBoundaryPorts = []int32{-65093, -1, 0, 1, 80, 443, 4464, 8080, 8443, 65535, 65536, 65979, 70000}

func rlGenPortSpec(rt *rapid.T, name string) rlGoldenPortSpec {
	kind := rapid.SampledFrom([]string{"unset", "all", "all", "numbers", "numbers", "numbers", "empty"}).Draw(rt, name+"_kind")
	if kind != "numbers" {
		return rlGoldenPortSpec{Kind: kind}
	}
	n := rapid.IntRange(0, 4).Draw(rt, name+"_len")
	nums := make([]int32, n)
	for i := range n {
		switch rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("%s_c%d", name, i)) {
		case 0:
			nums[i] = rapid.SampledFrom([]int32{1, 80, 443, 4464, 8443, 65535}).Draw(rt, fmt.Sprintf("%s_h%d", name, i))
		case 1, 2:
			nums[i] = rapid.SampledFrom(rlBoundaryPorts).Draw(rt, fmt.Sprintf("%s_p%d", name, i))
		default:
			nums[i] = rapid.Int32Range(1, 65535).Draw(rt, fmt.Sprintf("%s_r%d", name, i))
		}
	}
	return rlGoldenPortSpec{Kind: "numbers", Numbers: nums}
}

func rlCollectRulePorts(rules []rlGoldenPolicyRule) []uint16 {
	var out []uint16
	for _, r := range rules {
		switch r.Ports.Kind {
		case "unset":
			switch r.Protocol {
			case "http":
				out = append(out, 80)
			case "https":
				out = append(out, 443)
			case "tls_passthrough":
				out = append(out, 0, 443)
			}
		case "all":
			out = append(out, 443, 1, 65535)
		case "numbers":
			for _, n := range r.Ports.Numbers {
				out = append(out, uint16(uint32(n)&0xffff))
			}
		}
	}
	return out
}

type rlOracleExpect struct {
	op           string
	desc         string
	query        string
	validPattern bool
	rank         string
	matches      bool
	normOK       bool
	norm         string
	sniRules     []rlGoldenSNIRule
	verdict      string
	revVerdict   string
}

func TestRLLeanEgressRapidOracle(t *testing.T) {
	bin := os.Getenv(rlLeanTraceCheckEnv)
	binSet := bin != ""
	if binSet {
		info, err := os.Stat(bin)
		if err != nil {
			t.Fatalf("%s=%q: %v", rlLeanTraceCheckEnv, bin, err)
		}
		if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
			t.Fatalf("%s=%q is not an executable regular file (mode %v)", rlLeanTraceCheckEnv, bin, info.Mode())
		}
	} else {
		t.Logf("%s unset; running Go-side rapid checks without live Lean oracle", rlLeanTraceCheckEnv)
	}

	dialIP := netip.MustParseAddr("192.0.2.10")
	var (
		ndjson    bytes.Buffer
		expects   []rlOracleExpect
		mitmHits  int
		ptHits    int
		denyHits  int
		noTieHits int
	)
	addQuery := func(rt *rapid.T, req any, exp rlOracleExpect) {
		if !binSet {
			return
		}
		line, err := json.Marshal(req)
		if err != nil {
			rt.Fatalf("marshal oracle query: %v", err)
		}
		exp.query = string(line)
		ndjson.Write(line)
		ndjson.WriteByte('\n')
		expects = append(expects, exp)
	}

	rapid.Check(t, func(rt *rapid.T) {
		pat := rlGenPattern(rt, "pat")
		patHost := rlGenHostForPattern(rt, "pat_host", pat)

		parsed, parseErr := egresspolicy.ParseHostnamePattern(pat)
		validPat := parseErr == nil
		_, rankName := rlPatternRank(pat)
		matched := false
		if validPat {
			if parsed.String() != pat {
				rt.Fatalf("ParseHostnamePattern(%q).String() = %q", pat, parsed.String())
			}
			if parsed.Matches("") {
				rt.Fatalf("ParseHostnamePattern(%q).Matches(\"\") = true", pat)
			}
			matched = parsed.Matches(patHost)
		}
		addQuery(rt, struct {
			Op       string `json:"op"`
			Pattern  string `json:"pattern"`
			Hostname string `json:"hostname"`
		}{Op: "pattern_match", Pattern: pat, Hostname: patHost}, rlOracleExpect{
			op:           "pattern_match",
			desc:         fmt.Sprintf("pat=%q host=%q", pat, patHost),
			validPattern: validPat,
			rank:         rankName,
			matches:      matched,
		})

		normHost := rlGenHostname(rt, "norm_host")
		norm, normOK := egresspolicy.NormalizeHostname(normHost)
		if normOK {
			if again, ok2 := egresspolicy.NormalizeHostname(norm); !ok2 || again != norm {
				rt.Fatalf("NormalizeHostname not idempotent on %q -> %q -> (%q, %v)", normHost, norm, again, ok2)
			}
		}
		addQuery(rt, struct {
			Op  string `json:"op"`
			Raw string `json:"raw"`
		}{Op: "normalize_hostname", Raw: normHost}, rlOracleExpect{
			op:     "normalize_hostname",
			desc:   fmt.Sprintf("raw=%q", normHost),
			normOK: normOK,
			norm:   norm,
		})

		nRules := rapid.IntRange(0, 6).Draw(rt, "n_rules")
		rules := make([]rlGoldenPolicyRule, nRules)
		nonHTTP := make([]rlGoldenPolicyRule, 0, nRules)
		var rulePats []string
		for i := range nRules {
			proto := rapid.SampledFrom([]string{"http", "https", "https", "tls_passthrough", "tls_passthrough"}).Draw(rt, fmt.Sprintf("r%d_proto", i))
			nh := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("r%d_nh", i))
			hosts := make([]string, nh)
			for j := range nh {
				hosts[j] = rlGenPattern(rt, fmt.Sprintf("r%d_h%d", i, j))
				if proto != "http" {
					rulePats = append(rulePats, hosts[j])
				}
			}
			r := rlGoldenPolicyRule{
				Protocol:  proto,
				Hostnames: hosts,
				Ports:     rlGenPortSpec(rt, fmt.Sprintf("r%d_ports", i)),
			}
			rules[i] = r
			if proto != "http" {
				nonHTTP = append(nonHTTP, r)
			}
		}

		candPorts := rlCollectRulePorts(rules)
		var port uint16
		switch rapid.IntRange(0, 9).Draw(rt, "port_bucket") {
		case 0, 1, 2, 3, 4, 5:
			if len(candPorts) > 0 {
				port = rapid.SampledFrom(candPorts).Draw(rt, "port_rule")
			} else {
				port = rapid.SampledFrom([]uint16{0, 1, 80, 443, 4464, 8443, 65535}).Draw(rt, "port_fallback")
			}
		case 6, 7, 8:
			port = rapid.SampledFrom([]uint16{0, 1, 80, 443, 443, 4464, 8443, 65535}).Draw(rt, "port_pick")
		default:
			port = rapid.Uint16().Draw(rt, "port_rand")
		}

		var sni string
		if len(rulePats) > 0 && rapid.IntRange(0, 9).Draw(rt, "sni_mode") < 7 {
			rp := rapid.SampledFrom(rulePats).Draw(rt, "sni_pat")
			sni = rlGenMatchingSNI(rt, "sni_d", rp)
		} else {
			sni = rlGenHostname(rt, "sni_g")
		}

		compiled, errs := egresspolicy.Compile(rlBuildProtoPolicy(rt, rules))
		if wantErrs := rlExpectedCompileErrCount(rules); len(errs) != wantErrs {
			rt.Fatalf("Compile returned %d errors (%v), want %d", len(errs), errs, wantErrs)
		}
		if compiled.RuleCount() != len(rules) {
			rt.Fatalf("RuleCount = %d, want %d", compiled.RuleCount(), len(rules))
		}
		gotSNI := compiled.SNIRules(port)
		got := rlToGoldenRules(gotSNI)

		// Verify monotonic name-rank order and allowed SNI modes.
		prevRank := -1
		for _, r := range gotSNI {
			if r.Mode != egresspolicy.SNIModeMITM && r.Mode != egresspolicy.SNIModePassthrough {
				rt.Fatalf("unexpected SNI mode %q in %+v", r.Mode, gotSNI)
			}
			rk, _ := rlPatternRank(r.Pattern)
			if rk < prevRank {
				rt.Fatalf("SNIRules not sorted by name rank: %+v", gotSNI)
			}
			prevRank = rk
		}

		// Verify connectMetadata round-trip.
		md, err := connectMetadata(egresspolicy.Destination{IP: dialIP, Port: port}, testEgressActorUID, gotSNI)
		if err != nil {
			rt.Fatalf("connectMetadata: %v", err)
		}
		if decoded := rlDecodeConnectMetadata(rt, md, port, testEgressActorUID); !slices.Equal(decoded, got) {
			rt.Fatalf("connectMetadata round-trip = %+v, want %+v", decoded, got)
		}

		// Verify http rules do not affect SNIRules.
		compiledNonHTTP, nonHTTPErrs := egresspolicy.Compile(rlBuildProtoPolicy(rt, nonHTTP))
		if wantErrs := rlExpectedCompileErrCount(nonHTTP); len(nonHTTPErrs) != wantErrs {
			rt.Fatalf("non-http Compile returned %d errors (%v), want %d", len(nonHTTPErrs), nonHTTPErrs, wantErrs)
		}
		if gotNonHTTP := rlToGoldenRules(compiledNonHTTP.SNIRules(port)); !slices.Equal(gotNonHTTP, got) {
			rt.Fatalf("http rules changed SNIRules: with=%+v without=%+v", got, gotNonHTTP)
		}
		if len(nonHTTP) == 0 && len(got) != 0 {
			rt.Fatalf("http-only policy emitted SNIRules: %+v", got)
		}

		verdict, winPat := rlGoTLSVerdict(rt, true, got, true, sni)
		switch verdict {
		case extproc.EgressFilterChainMITM:
			mitmHits++
		case extproc.EgressFilterChainPassthrough:
			ptHits++
		default:
			denyHits++
		}
		if port > 0 && verdict == extproc.EgressFilterChainMITM {
			sniNorm, sniOK := egresspolicy.NormalizeHostname(sni)
			if !sniOK {
				rt.Fatalf("MITM verdict for invalid hostname %q", sni)
			}
			wantIdx := rlWinningHTTPSRuleIndex(rules, winPat, port)
			dec := compiled.EvaluateRequest(egresspolicy.Destination{Hostname: sniNorm, Port: port}, true)
			if !dec.Allowed || dec.RuleIndex != wantIdx {
				rt.Fatalf("MITM EvaluateRequest(%q, %d) = (allowed=%v, rule=%d), want (true, %d)",
					sniNorm, port, dec.Allowed, dec.RuleIndex, wantIdx)
			}
		}

		revRules := slices.Clone(rules)
		slices.Reverse(revRules)
		revCompiled, revErrs := egresspolicy.Compile(rlBuildProtoPolicy(rt, revRules))
		if len(revErrs) != len(errs) {
			rt.Fatalf("reversed Compile returned %d errors, want %d", len(revErrs), len(errs))
		}
		revVerdict, _ := rlGoTLSVerdict(rt, true, rlToGoldenRules(revCompiled.SNIRules(port)), true, sni)

		addQuery(rt, struct {
			Op    string               `json:"op"`
			Port  uint16               `json:"port"`
			Rules []rlGoldenPolicyRule `json:"rules"`
		}{Op: "sni_rules", Port: port, Rules: rules}, rlOracleExpect{
			op:       "sni_rules",
			desc:     fmt.Sprintf("port=%d rules=%+v", port, rules),
			sniRules: got,
		})
		addQuery(rt, struct {
			Op        string               `json:"op"`
			Port      uint16               `json:"port"`
			Rules     []rlGoldenPolicyRule `json:"rules"`
			Transport string               `json:"transport"`
			SNI       string               `json:"sni"`
		}{Op: "eval_policy", Port: port, Rules: rules, Transport: "tls", SNI: sni}, rlOracleExpect{
			op:         "eval_policy",
			desc:       fmt.Sprintf("port=%d sni=%q rules=%+v", port, sni, rules),
			sniRules:   got,
			verdict:    verdict,
			revVerdict: revVerdict,
		})
	})

	if t.Failed() || !binSet || len(expects) == 0 {
		t.Logf("rapid verdicts: mitm=%d passthrough=%d denied=%d", mitmHits, ptHits, denyHits)
		return
	}

	// Run trace_check once over the full batch to avoid per-trial process startup.
	// Mismatches print the 1-based line index and exact NDJSON query for replay.
	queryPath := filepath.Join(t.TempDir(), "egress_queries.ndjson")
	if err := os.WriteFile(queryPath, ndjson.Bytes(), 0o600); err != nil {
		t.Fatalf("write oracle queries: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "egress", queryPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("trace_check egress failed: %v\nstderr: %s", err, stderr.String())
	}

	scanner := bufio.NewScanner(&stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	idx := 0
	for scanner.Scan() {
		if idx >= len(expects) {
			t.Fatalf("trace_check returned more than %d lines", len(expects))
		}
		exp := expects[idx]
		line := scanner.Bytes()
		idx++
		switch exp.op {
		case "pattern_match":
			var resp struct {
				Matches      bool   `json:"matches"`
				Rank         string `json:"rank"`
				ValidPattern bool   `json:"valid_pattern"`
			}
			if err := rlDecodeStrict(line, &resp); err != nil {
				t.Fatalf("line %d (%s): decode %q: %v\nquery: %s", idx, exp.desc, string(line), err, exp.query)
			}
			if resp.ValidPattern != exp.validPattern || resp.Rank != exp.rank {
				t.Fatalf("line %d (%s): valid/rank go=(%v,%q) lean=(%v,%q)\nquery: %s", idx, exp.desc, exp.validPattern, exp.rank, resp.ValidPattern, resp.Rank, exp.query)
			}
			if exp.validPattern && resp.Matches != exp.matches {
				t.Fatalf("line %d (%s): matches go=%v lean=%v\nquery: %s", idx, exp.desc, exp.matches, resp.Matches, exp.query)
			}
		case "normalize_hostname":
			var resp struct {
				Normalized string `json:"normalized"`
				OK         bool   `json:"ok"`
			}
			if err := rlDecodeStrict(line, &resp); err != nil {
				t.Fatalf("line %d (%s): decode %q: %v\nquery: %s", idx, exp.desc, string(line), err, exp.query)
			}
			if resp.OK != exp.normOK || resp.Normalized != exp.norm {
				t.Fatalf("line %d (%s): normalize go=(%q,%v) lean=(%q,%v)\nquery: %s", idx, exp.desc, exp.norm, exp.normOK, resp.Normalized, resp.OK, exp.query)
			}
		case "sni_rules":
			var resp struct {
				NoAdmissionTie bool              `json:"no_admission_tie"`
				SNIRules       []rlGoldenSNIRule `json:"sni_rules"`
			}
			if err := rlDecodeStrict(line, &resp); err != nil {
				t.Fatalf("line %d (%s): decode %q: %v\nquery: %s", idx, exp.desc, string(line), err, exp.query)
			}
			if !slices.Equal(resp.SNIRules, exp.sniRules) {
				t.Fatalf("line %d (%s): sni_rules go=%+v lean=%+v\nquery: %s", idx, exp.desc, exp.sniRules, resp.SNIRules, exp.query)
			}
		case "eval_policy":
			var resp struct {
				NoAdmissionTie bool              `json:"no_admission_tie"`
				SNIRules       []rlGoldenSNIRule `json:"sni_rules"`
				Verdict        string            `json:"verdict"`
			}
			if err := rlDecodeStrict(line, &resp); err != nil {
				t.Fatalf("line %d (%s): decode %q: %v\nquery: %s", idx, exp.desc, string(line), err, exp.query)
			}
			if !slices.Equal(resp.SNIRules, exp.sniRules) || resp.Verdict != exp.verdict {
				t.Fatalf("line %d (%s): go=(%q,%+v) lean=(%q,%+v)\nquery: %s", idx, exp.desc, exp.verdict, exp.sniRules, resp.Verdict, resp.SNIRules, exp.query)
			}
			if resp.NoAdmissionTie {
				noTieHits++
				if exp.revVerdict != resp.Verdict {
					t.Fatalf("line %d (%s): reversed verdict=%q != lean=%q without admission tie\nquery: %s", idx, exp.desc, exp.revVerdict, resp.Verdict, exp.query)
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan oracle stdout: %v", err)
	}
	if idx != len(expects) {
		t.Fatalf("trace_check returned %d lines, want %d", idx, len(expects))
	}
	t.Logf("lean oracle matched %d queries (mitm=%d passthrough=%d denied=%d no_tie=%d)", idx, mitmHits, ptHits, denyHits, noTieHits)
}
