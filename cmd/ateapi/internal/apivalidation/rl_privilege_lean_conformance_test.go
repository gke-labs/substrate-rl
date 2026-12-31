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

// FORK-ONLY(substrate-rl): checks ValidateCreateActorTemplateRequest against
// the Lean 4 PrivilegeModel golden table and live trace_check oracle.

package apivalidation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/internal/preview"
	"pgregory.net/rapid"
)

const (
	leanPrivilegeGoldenPath = "../../../../internal/ocispec/testdata/rl_privilege_model.golden.json"
	leanOracleTimeout       = 60 * time.Second
)

type leanGateSet struct {
	PrivilegedContainers bool `json:"privileged_containers"`
	UnmaskedProcMount    bool `json:"unmasked_proc_mount"`
	ActorGPUs            bool `json:"actor_gpus"`
}

type leanCapAdjust struct {
	Add  []string `json:"add"`
	Drop []string `json:"drop"`
}

type leanContainerSecurity struct {
	Privileged   bool           `json:"privileged"`
	ProcMount    int32          `json:"proc_mount"`
	Capabilities *leanCapAdjust `json:"capabilities,omitempty"`
	RunAsUser    *int32         `json:"run_as_user,omitempty"`
	RunAsGroup   *int32         `json:"run_as_group,omitempty"`
}

type leanTemplateAdmissionCase struct {
	Label          string                  `json:"label"`
	Gates          leanGateSet             `json:"gates"`
	ClientOptedOut bool                    `json:"client_opted_out"`
	Containers     []leanContainerSecurity `json:"containers"`
	Allowed        bool                    `json:"allowed"`
}

type leanTemplateAdmissionQuery struct {
	Op             string                  `json:"op"`
	Gates          leanGateSet             `json:"gates"`
	ClientOptedOut bool                    `json:"client_opted_out"`
	Containers     []leanContainerSecurity `json:"containers"`
}

type leanTemplateAdmissionReply struct {
	Allowed bool `json:"allowed"`
}

func decodeStrictAdmission[T any](tb testing.TB, raw []byte, label string) T {
	tb.Helper()
	var out T
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		tb.Fatalf("decode %s: %v", label, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		tb.Fatalf("decode %s: unexpected trailing JSON (err=%v)", label, err)
	}
	return out
}

func loadLeanTemplateAdmissionCases(t *testing.T) []leanTemplateAdmissionCase {
	t.Helper()
	raw, err := os.ReadFile(leanPrivilegeGoldenPath)
	if err != nil {
		t.Fatalf("read golden table %s: %v", leanPrivilegeGoldenPath, err)
	}
	var envelope struct {
		SchemaVersion int               `json:"schema_version"`
		Cases         []json.RawMessage `json:"template_admission_cases"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode golden envelope: %v", err)
	}
	if envelope.SchemaVersion != 1 {
		t.Fatalf("golden schema_version = %d, want 1", envelope.SchemaVersion)
	}
	if len(envelope.Cases) == 0 {
		t.Fatal("golden template_admission_cases is empty")
	}
	out := make([]leanTemplateAdmissionCase, 0, len(envelope.Cases))
	for i, item := range envelope.Cases {
		out = append(out, decodeStrictAdmission[leanTemplateAdmissionCase](t, item, fmt.Sprintf("template_admission_cases[%d]", i)))
	}
	return out
}

func gatesFromLean(tb testing.TB, g leanGateSet) *preview.Gates {
	tb.Helper()
	var names []string
	if g.PrivilegedContainers {
		names = append(names, string(preview.GatePrivilegedContainers))
	}
	if g.UnmaskedProcMount {
		names = append(names, string(preview.GateUnmaskedProcMount))
	}
	if g.ActorGPUs {
		names = append(names, string(preview.GateActorGPUs))
	}
	return preview.NewForTest(tb, names...)
}

func buildLeanCreateTemplateReq(cs []leanContainerSecurity, omitEmptySC bool) *ateapi.CreateActorTemplateRequest {
	const image = "example.com/app:v1@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	ctrs := make([]*ateapi.Container, len(cs))
	for i, c := range cs {
		var sc *ateapi.SecurityContext
		isZero := !c.Privileged && c.ProcMount == 0 && c.Capabilities == nil && c.RunAsUser == nil && c.RunAsGroup == nil
		if !omitEmptySC || !isZero {
			sc = &ateapi.SecurityContext{
				Privileged: c.Privileged,
				ProcMount:  ateapi.ProcMountType(c.ProcMount),
				RunAsUser:  c.RunAsUser,
				RunAsGroup: c.RunAsGroup,
			}
			if c.Capabilities != nil {
				sc.Capabilities = &ateapi.Capabilities{
					Add:  append([]string(nil), c.Capabilities.Add...),
					Drop: append([]string(nil), c.Capabilities.Drop...),
				}
			}
		}
		ctrs[i] = &ateapi.Container{
			Name:            fmt.Sprintf("c%d", i),
			Image:           image,
			SecurityContext: sc,
		}
	}
	return &ateapi.CreateActorTemplateRequest{
		ActorTemplate: validActorTemplate(func(tmpl *ateapi.ActorTemplate) {
			tmpl.Containers = ctrs
		}),
	}
}

func requireLeanTraceCheckBin(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("ATE_LEAN_TRACE_CHECK_BIN")
	if bin == "" {
		t.Logf("ATE_LEAN_TRACE_CHECK_BIN is unset; skipping live Lean oracle run")
		return ""
	}
	info, err := os.Stat(bin)
	if err != nil {
		t.Fatalf("ATE_LEAN_TRACE_CHECK_BIN=%q is missing or unreadable: %v", bin, err)
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		t.Fatalf("ATE_LEAN_TRACE_CHECK_BIN=%q is not an executable file", bin)
	}
	return bin
}

func runLeanPrivilegeBatch(t *testing.T, bin, dir string, rawQueries []json.RawMessage) []leanTemplateAdmissionReply {
	t.Helper()
	var buf bytes.Buffer
	for _, q := range rawQueries {
		buf.Write(q)
		buf.WriteByte('\n')
	}
	path := filepath.Join(dir, "queries.ndjson")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), leanOracleTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "privilege", path)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("trace_check privilege failed: %v\nstderr: %s", err, stderr.String())
	}
	rawOut := stdout.String()
	if !strings.HasSuffix(rawOut, "\n") {
		t.Fatalf("trace_check output missing trailing newline (len=%d, want %d lines)", len(rawOut), len(rawQueries))
	}
	lines := strings.Split(strings.TrimSuffix(rawOut, "\n"), "\n")
	if len(lines) != len(rawQueries) {
		t.Fatalf("trace_check returned %d lines, want %d", len(lines), len(rawQueries))
	}
	replies := make([]leanTemplateAdmissionReply, len(lines))
	for i, line := range lines {
		replies[i] = decodeStrictAdmission[leanTemplateAdmissionReply](t, []byte(line), fmt.Sprintf("reply line %d (%q)", i+1, line))
	}
	return replies
}

var leanAllowedCapPool = []string{
	"AUDIT_WRITE", "CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID", "KILL",
	"NET_BIND_SERVICE", "SETFCAP", "SETGID", "SETPCAP", "SETUID", "SYS_CHROOT",
}

func drawLeanContainerSecurity(rt *rapid.T) leanContainerSecurity {
	capPool := slices.Concat(leanAllowedCapPool, []string{
		"NET_ADMIN", "NET_RAW", "MKNOD", "SYS_ADMIN", "CHECKPOINT_RESTORE",
		"ALL", "CAP_KILL", "kill", "", "BOGUS", strings.Repeat("A", 64),
	})
	c := leanContainerSecurity{
		// Bias toward valid baselines so single-rule and multi-container
		// rejections are hit frequently instead of being masked by unrelated errors.
		Privileged: rapid.IntRange(0, 3).Draw(rt, "priv") == 0,
		ProcMount:  rapid.SampledFrom([]int32{-1, 0, 0, 0, 0, 1, 2, 2, 3}).Draw(rt, "proc_mount"),
	}
	switch rapid.IntRange(0, 7).Draw(rt, "caps_mode") {
	case 0:
		c.Capabilities = &leanCapAdjust{Add: []string{}, Drop: []string{}}
	case 1, 2:
		add := rapid.SliceOfN(rapid.SampledFrom(capPool), 0, 4).Draw(rt, "add")
		drop := rapid.SliceOfN(rapid.SampledFrom(capPool), 0, 4).Draw(rt, "drop")
		if add == nil {
			add = []string{}
		}
		if drop == nil {
			drop = []string{}
		}
		c.Capabilities = &leanCapAdjust{Add: add, Drop: drop}
	}
	idPool := []int32{math.MinInt32, -1, 0, 1000, math.MaxInt32}
	switch rapid.IntRange(0, 9).Draw(rt, "run_as_mode") {
	case 7:
		u := rapid.SampledFrom(idPool).Draw(rt, "uid")
		g := rapid.SampledFrom(idPool).Draw(rt, "gid")
		c.RunAsUser, c.RunAsGroup = &u, &g
	case 8:
		u := rapid.SampledFrom(idPool).Draw(rt, "uid_only")
		c.RunAsUser = &u
	case 9:
		g := rapid.SampledFrom(idPool).Draw(rt, "gid_only")
		c.RunAsGroup = &g
	}
	return c
}

// drawLeanSingleMutationQuery starts from a valid template and applies one
// targeted mutation so single-rule violations and rare allowed combinations are
// exercised without being masked by unrelated errors.
func drawLeanSingleMutationQuery(rt *rapid.T) (leanTemplateAdmissionQuery, string) {
	q := leanTemplateAdmissionQuery{
		Op: "template_admission",
		Gates: leanGateSet{
			PrivilegedContainers: true,
			UnmaskedProcMount:    true,
			ActorGPUs:            rapid.Bool().Draw(rt, "sm_gate_gpu"),
		},
	}
	pickSlot := func(n int) int {
		return rapid.IntRange(0, n-1).Draw(rt, "sm_slot")
	}
	switch rapid.IntRange(0, 13).Draw(rt, "sm_kind") {
	case 0:
		n := rapid.SampledFrom([]int{1, 2, 10, 10}).Draw(rt, "sm_n")
		q.Containers = make([]leanContainerSecurity, n)
		return q, "plain"
	case 1:
		q.Containers = []leanContainerSecurity{{Privileged: true}}
		q.Gates.PrivilegedContainers = rapid.Bool().Draw(rt, "sm_gp")
		q.ClientOptedOut = rapid.Bool().Draw(rt, "sm_out")
		return q, "priv"
	case 2:
		q.Containers = []leanContainerSecurity{{ProcMount: 2}}
		q.Gates.UnmaskedProcMount = rapid.Bool().Draw(rt, "sm_gu")
		q.ClientOptedOut = rapid.Bool().Draw(rt, "sm_out")
		return q, "unm"
	case 3:
		q.Containers = []leanContainerSecurity{{Privileged: true, ProcMount: 2}}
		return q, "priv_unm"
	case 4:
		caps := &leanCapAdjust{Add: []string{}, Drop: []string{}}
		if rapid.Bool().Draw(rt, "sm_priv_nonempty_caps") {
			caps.Add = []string{rapid.SampledFrom(leanAllowedCapPool).Draw(rt, "sm_cap")}
		}
		q.Containers = []leanContainerSecurity{{Privileged: true, Capabilities: caps}}
		return q, "priv_caps"
	case 5:
		n := rapid.SampledFrom([]int{2, 4, 10}).Draw(rt, "sm_n")
		q.Containers = make([]leanContainerSecurity, n)
		q.Containers[pickSlot(n)].Privileged = true
		return q, "multi_priv_sole"
	case 6:
		n := rapid.SampledFrom([]int{2, 4, 10}).Draw(rt, "sm_n")
		q.Containers = make([]leanContainerSecurity, n)
		q.Containers[pickSlot(n)].ProcMount = 2
		return q, "multi_unm_sole"
	case 7:
		n := rapid.SampledFrom([]int{1, 2, 10}).Draw(rt, "sm_n")
		q.Containers = make([]leanContainerSecurity, n)
		c := rapid.SampledFrom(leanAllowedCapPool).Draw(rt, "sm_dup_add")
		q.Containers[pickSlot(n)].Capabilities = &leanCapAdjust{Add: []string{c, c}, Drop: []string{}}
		return q, "dup_add_sole"
	case 8:
		n := rapid.SampledFrom([]int{1, 2, 10}).Draw(rt, "sm_n")
		q.Containers = make([]leanContainerSecurity, n)
		c := rapid.SampledFrom(append(slices.Clone(leanAllowedCapPool), "ALL")).Draw(rt, "sm_dup_drop")
		q.Containers[pickSlot(n)].Capabilities = &leanCapAdjust{Add: []string{}, Drop: []string{c, c}}
		return q, "dup_drop_sole"
	case 9:
		n := rapid.SampledFrom([]int{1, 2, 10}).Draw(rt, "sm_n")
		q.Containers = make([]leanContainerSecurity, n)
		c := rapid.SampledFrom(leanAllowedCapPool).Draw(rt, "sm_add_one")
		q.Containers[pickSlot(n)].Capabilities = &leanCapAdjust{Add: []string{c}, Drop: []string{}}
		return q, "add_one"
	case 10:
		n := rapid.SampledFrom([]int{1, 2, 10}).Draw(rt, "sm_n")
		q.Containers = make([]leanContainerSecurity, n)
		q.Containers[pickSlot(n)].ProcMount = 1
		q.Gates.UnmaskedProcMount = rapid.Bool().Draw(rt, "sm_gu")
		return q, "pm1"
	case 11:
		n := rapid.SampledFrom([]int{1, 2, 10}).Draw(rt, "sm_n")
		q.Containers = make([]leanContainerSecurity, n)
		slot := pickSlot(n)
		u := rapid.SampledFrom([]int32{0, 1000, math.MaxInt32}).Draw(rt, "sm_uid")
		g := rapid.SampledFrom([]int32{0, 1000, math.MaxInt32}).Draw(rt, "sm_gid")
		switch rapid.IntRange(0, 2).Draw(rt, "sm_ra") {
		case 0:
			q.Containers[slot].RunAsUser, q.Containers[slot].RunAsGroup = &u, &g
		case 1:
			q.Containers[slot].RunAsUser = &u
		case 2:
			q.Containers[slot].RunAsGroup = &g
		}
		return q, "run_as"
	case 12:
		n := rapid.SampledFrom([]int{0, 11}).Draw(rt, "sm_bound_n")
		q.Containers = make([]leanContainerSecurity, n)
		return q, "count_bound"
	default:
		n := rapid.SampledFrom([]int{1, 2}).Draw(rt, "sm_n")
		q.Containers = make([]leanContainerSecurity, n)
		q.Containers[pickSlot(n)].ProcMount = rapid.SampledFrom([]int32{-1, 3}).Draw(rt, "sm_bad_pm")
		return q, "bad_pm"
	}
}

func TestRLLeanPrivilegeValidateCreateActorTemplateRequest(t *testing.T) {
	t.Run("golden", func(t *testing.T) {
		cases := loadLeanTemplateAdmissionCases(t)
		gateCache := make(map[leanGateSet]*preview.Gates)
		var allowed, rejected int
		for _, tc := range cases {
			gates, ok := gateCache[tc.Gates]
			if !ok {
				gates = gatesFromLean(t, tc.Gates)
				gateCache[tc.Gates] = gates
			}
			ctx := context.Background()
			if tc.ClientOptedOut {
				ctx = preview.ContextWithOptOut(ctx)
			}
			for _, omitEmptySC := range []bool{false, true} {
				req := buildLeanCreateTemplateReq(tc.Containers, omitEmptySC)
				errs := ValidateCreateActorTemplateRequest(ctx, gates, req)
				got := len(errs) == 0
				if got != tc.Allowed {
					t.Errorf("%s (omitEmptySC=%t): allowed = %t (errs=%v), want %t",
						tc.Label, omitEmptySC, got, errs, tc.Allowed)
				}
			}
			if tc.Allowed {
				allowed++
			} else {
				rejected++
			}
		}
		t.Logf("checked %d golden template admission rows (allowed=%d rejected=%d)",
			len(cases), allowed, rejected)
	})

	t.Run("oracle", func(t *testing.T) {
		bin := requireLeanTraceCheckBin(t)
		if bin == "" {
			return
		}
		tmpDir := t.TempDir()
		gateCache := make(map[leanGateSet]*preview.Gates)
		for _, p := range []bool{false, true} {
			for _, u := range []bool{false, true} {
				for _, g := range []bool{false, true} {
					gs := leanGateSet{PrivilegedContainers: p, UnmaskedProcMount: u, ActorGPUs: g}
					gateCache[gs] = gatesFromLean(t, gs)
				}
			}
		}
		batchSize := 16
		if testing.Short() {
			batchSize = 4
		}
		type pendingQuery struct {
			q         leanTemplateAdmissionQuery
			omitEmpty bool
			tag       string
		}
		var (
			pending    []pendingQuery
			rawQueries []json.RawMessage
			iters      int
		)
		rapid.Check(t, func(rt *rapid.T) {
			iters++
			for range batchSize {
				var q leanTemplateAdmissionQuery
				var tag string
				if rapid.Bool().Draw(rt, "single_mutation") {
					q, tag = drawLeanSingleMutationQuery(rt)
				} else {
					n := rapid.SampledFrom([]int{0, 1, 1, 1, 2, 2, 3, 5, 10, 11}).Draw(rt, "count")
					cs := make([]leanContainerSecurity, n)
					if n > 0 {
						extraSlot := rapid.IntRange(0, n-1).Draw(rt, "extra_slot")
						for j := range n {
							if j < 2 || j == n-1 || j == extraSlot {
								cs[j] = drawLeanContainerSecurity(rt)
							}
						}
					}
					q = leanTemplateAdmissionQuery{
						Op: "template_admission",
						Gates: leanGateSet{
							PrivilegedContainers: rapid.Bool().Draw(rt, "gate_priv"),
							UnmaskedProcMount:    rapid.Bool().Draw(rt, "gate_unm"),
							ActorGPUs:            rapid.Bool().Draw(rt, "gate_gpu"),
						},
						ClientOptedOut: rapid.Bool().Draw(rt, "opt_out"),
						Containers:     cs,
					}
				}
				raw, err := json.Marshal(q)
				if err != nil {
					rt.Fatalf("marshal query: %v", err)
				}
				pending = append(pending, pendingQuery{
					q:         q,
					omitEmpty: rapid.Bool().Draw(rt, "omit_empty_sc"),
					tag:       tag,
				})
				rawQueries = append(rawQueries, raw)
			}
		})
		if t.Failed() {
			return
		}
		if iters == 0 || len(rawQueries) == 0 {
			t.Logf("rapid ran 0 iterations; skipping live Lean oracle invocation")
			return
		}
		// Batch all trials into one trace_check invocation to avoid per-trial
		// process startup and shrink-loop stalls; mismatches print the exact query.
		replies := runLeanPrivilegeBatch(t, bin, tmpDir, rawQueries)
		var total, hitAllow, hitReject, hitPrivAllow, hitUnmAllow int
		var hitPrivUnmAllow, hitN10Allow, hitIdx3NonZero, hitDupAddSole, hitMultiPrivSole int
		for i, pq := range pending {
			q := pq.q
			ctx := context.Background()
			if q.ClientOptedOut {
				ctx = preview.ContextWithOptOut(ctx)
			}
			req := buildLeanCreateTemplateReq(q.Containers, pq.omitEmpty)
			errs := ValidateCreateActorTemplateRequest(ctx, gateCache[q.Gates], req)
			got := len(errs) == 0
			if got != replies[i].Allowed {
				t.Fatalf("line %d (omitEmptySC=%t) query=%s: Go allowed=%t (errs=%v), Lean allowed=%t",
					i+1, pq.omitEmpty, rawQueries[i], got, errs, replies[i].Allowed)
			}
			total++
			for j := 3; j < len(q.Containers); j++ {
				c := q.Containers[j]
				if c.Privileged || c.ProcMount != 0 || c.Capabilities != nil || c.RunAsUser != nil || c.RunAsGroup != nil {
					hitIdx3NonZero++
					break
				}
			}
			if pq.tag == "dup_add_sole" {
				hitDupAddSole++
			}
			if pq.tag == "multi_priv_sole" {
				hitMultiPrivSole++
			}
			if got {
				hitAllow++
				if len(q.Containers) == 10 {
					hitN10Allow++
				}
				if len(q.Containers) == 1 && q.Containers[0].Privileged {
					hitPrivAllow++
				}
				if len(q.Containers) == 1 && q.Containers[0].ProcMount == 2 {
					hitUnmAllow++
				}
				if len(q.Containers) == 1 && q.Containers[0].Privileged && q.Containers[0].ProcMount == 2 {
					hitPrivUnmAllow++
				}
			} else {
				hitReject++
			}
		}
		t.Logf("oracle checked %d queries (allow=%d reject=%d priv_allow=%d unmasked_allow=%d priv_unm_allow=%d n10_allow=%d idx3_nonzero=%d dup_add_sole=%d multi_priv_sole=%d)",
			total, hitAllow, hitReject, hitPrivAllow, hitUnmAllow, hitPrivUnmAllow, hitN10Allow, hitIdx3NonZero, hitDupAddSole, hitMultiPrivSole)
	})
}
