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

// FORK-ONLY(substrate-rl): checks GPU worker opt-in (gpu_rl.go) and
// Scheduler.Applies / Scheduler.Schedule against the Lean 4 PrivilegeModel
// golden table and live trace_check oracle.

package scheduling

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/internal/hardware"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"pgregory.net/rapid"
)

const (
	leanPrivilegeGoldenPath = "../../../../internal/ocispec/testdata/rl_privilege_model.golden.json"
	leanOracleTimeout       = 60 * time.Second
)

type leanKV struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type leanSelOpInfo struct {
	Symbol      string `json:"symbol"`
	RequiresKey bool   `json:"requires_key"`
}

type leanGPUConstants struct {
	LabelKey  string          `json:"label_key"`
	AttrKey   string          `json:"attr_key"`
	AllSelOps []leanSelOpInfo `json:"all_sel_ops"`
}

type leanGPUCountCase struct {
	Value           string `json:"value"`
	ParsedOK        bool   `json:"parsed_ok"`
	ParsedValue     *int64 `json:"parsed_value,omitempty"`
	TriggersCurrent bool   `json:"triggers_current"`
	TriggersStrict  bool   `json:"triggers_strict"`
}

type leanClassRuntimes struct {
	DefaultAttrs    []leanKV   `json:"default_attrs"`
	RestorableAttrs [][]leanKV `json:"restorable_attrs"`
}

type leanGPUWorker struct {
	Classes []leanClassRuntimes `json:"classes"`
	Labels  []leanKV            `json:"labels"`
}

type leanRequirement struct {
	Key    string   `json:"key"`
	Op     string   `json:"op"`
	Values []string `json:"values"`
}

type leanSelector struct {
	Kind string             `json:"kind"`
	Reqs *[]leanRequirement `json:"reqs,omitempty"`
}

type leanGPUOptInResult struct {
	IsGPUCurrent        bool `json:"is_gpu_current"`
	IsGPUStrict         bool `json:"is_gpu_strict"`
	TemplateRequiresKey bool `json:"template_requires_key"`
	ActorRequiresKey    bool `json:"actor_requires_key"`
	TemplateMatches     bool `json:"template_matches"`
	ActorMatches        bool `json:"actor_matches"`
	MatchesOptInCurrent bool `json:"matches_opt_in_current"`
	MatchesOptInStrict  bool `json:"matches_opt_in_strict"`
	EligibleCurrent     bool `json:"eligible_current"`
	EligibleStrict      bool `json:"eligible_strict"`
}

type leanGPUOptInCase struct {
	Label            string        `json:"label"`
	Worker           leanGPUWorker `json:"worker"`
	TemplateSelector leanSelector  `json:"template_selector"`
	ActorSelector    leanSelector  `json:"actor_selector"`
	leanGPUOptInResult
}

type leanGPUOptInQuery struct {
	Op               string        `json:"op"`
	Worker           leanGPUWorker `json:"worker"`
	TemplateSelector leanSelector  `json:"template_selector"`
	ActorSelector    leanSelector  `json:"actor_selector"`
}

func decodeStrictGPU[T any](tb rapid.TB, raw []byte) T {
	tb.Helper()
	var out T
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		tb.Fatalf("decode %s: %v", string(raw), err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		tb.Fatalf("decode %s: unexpected trailing JSON (err=%v)", string(raw), err)
	}
	return out
}

func loadLeanGPUGolden(t *testing.T) (leanGPUConstants, []leanGPUCountCase, []leanGPUOptInCase) {
	t.Helper()
	raw, err := os.ReadFile(leanPrivilegeGoldenPath)
	if err != nil {
		t.Fatalf("read %s: %v", leanPrivilegeGoldenPath, err)
	}
	var env struct {
		SchemaVersion int             `json:"schema_version"`
		Constants     json.RawMessage `json:"gpu_constants"`
		Counts        json.RawMessage `json:"gpu_count_cases"`
		OptIn         json.RawMessage `json:"gpu_opt_in_cases"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode golden envelope: %v", err)
	}
	if env.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", env.SchemaVersion)
	}
	consts := decodeStrictGPU[leanGPUConstants](t, env.Constants)
	counts := decodeStrictGPU[[]leanGPUCountCase](t, env.Counts)
	optIn := decodeStrictGPU[[]leanGPUOptInCase](t, env.OptIn)
	if len(consts.AllSelOps) == 0 || len(counts) == 0 || len(optIn) == 0 {
		t.Fatalf("empty golden GPU tables: ops=%d counts=%d optIn=%d", len(consts.AllSelOps), len(counts), len(optIn))
	}
	return consts, counts, optIn
}

func runtimeFromLeanAttrs(className string, attrs []leanKV) *ateapi.WorkerSandboxRuntime {
	rt := sandboxRuntime(className, "amd64")
	for _, kv := range attrs {
		rt.Version.Attributes = append(rt.Version.Attributes, &ateapi.AttributeEntry{
			Key:   kv.Key,
			Value: kv.Value,
		})
	}
	return &ateapi.WorkerSandboxRuntime{Version: rt.Version}
}

func workerFromLean(lw leanGPUWorker) *ateapi.Worker {
	lbls := make(map[string]string, len(lw.Labels))
	for _, kv := range lw.Labels {
		lbls[kv.Key] = kv.Value
	}
	w := worker("w", "", "n1", lbls, withCapacity(64000, 1<<40))
	classes := make([]*ateapi.WorkerSandboxClass, len(lw.Classes))
	for i, cls := range lw.Classes {
		name := "gvisor"
		if i > 0 {
			name = fmt.Sprintf("microvm-%d", i)
		}
		rest := make([]*ateapi.WorkerSandboxRuntime, len(cls.RestorableAttrs))
		for j, ra := range cls.RestorableAttrs {
			rest[j] = runtimeFromLeanAttrs(name, ra)
		}
		classes[i] = &ateapi.WorkerSandboxClass{
			SandboxClass:       name,
			DefaultRuntime:     runtimeFromLeanAttrs(name, cls.DefaultAttrs),
			RestorableRuntimes: rest,
		}
	}
	w.Status.SandboxClasses = classes
	return w
}

func selectorFromLean(tb rapid.TB, ls leanSelector) labels.Selector {
	tb.Helper()
	switch ls.Kind {
	case "absent":
		return nil
	case "nothing":
		return labels.Nothing()
	case "reqs":
		if ls.Reqs == nil {
			tb.Fatal("selector kind reqs missing reqs slice")
		}
		sel := labels.NewSelector()
		for _, r := range *ls.Reqs {
			req, err := labels.NewRequirement(r.Key, selection.Operator(r.Op), r.Values)
			if err != nil {
				tb.Fatalf("labels.NewRequirement(%+v): %v", r, err)
			}
			sel = sel.Add(*req)
		}
		return sel
	default:
		tb.Fatalf("unknown selector kind %q", ls.Kind)
		return nil
	}
}

func hasNegativeOrRestorableGPU(lw leanGPUWorker) bool {
	for _, cls := range lw.Classes {
		for _, a := range cls.DefaultAttrs {
			if a.Key != hardware.AttrNvidiaGPUCount {
				continue
			}
			if n, err := strconv.ParseInt(a.Value, 10, 64); err == nil && n < 0 {
				return true
			}
		}
		for _, rt := range cls.RestorableAttrs {
			for _, a := range rt {
				if a.Key != hardware.AttrNvidiaGPUCount {
					continue
				}
				if n, err := strconv.ParseInt(a.Value, 10, 64); err != nil || n != 0 {
					return true
				}
			}
		}
	}
	return false
}

func checkGPUOptInRow(tb rapid.TB, label string, lw leanGPUWorker, tmpl, actor leanSelector, want leanGPUOptInResult) {
	tb.Helper()
	w := workerFromLean(lw)
	tSel := selectorFromLean(tb, tmpl)
	aSel := selectorFromLean(tb, actor)
	c := Constraints{TemplateSelector: tSel, ActorSelector: aSel}
	set := labels.Set(w.GetLabels())

	if got := isGPUWorker(w); got != want.IsGPUCurrent {
		tb.Fatalf("%s: isGPUWorker = %t, want %t", label, got, want.IsGPUCurrent)
	}
	if got := selectorRequiresKey(tSel, NvidiaGPULabelKey); got != want.TemplateRequiresKey {
		tb.Fatalf("%s: selectorRequiresKey(tmpl) = %t, want %t", label, got, want.TemplateRequiresKey)
	}
	if got := selectorRequiresKey(aSel, NvidiaGPULabelKey); got != want.ActorRequiresKey {
		tb.Fatalf("%s: selectorRequiresKey(actor) = %t, want %t", label, got, want.ActorRequiresKey)
	}
	gotTM := tSel == nil || tSel.Matches(set)
	if gotTM != want.TemplateMatches {
		tb.Fatalf("%s: tmpl.Matches = %t, want %t", label, gotTM, want.TemplateMatches)
	}
	gotAM := aSel == nil || aSel.Matches(set)
	if gotAM != want.ActorMatches {
		tb.Fatalf("%s: actor.Matches = %t, want %t", label, gotAM, want.ActorMatches)
	}
	gotOpt := matchesGPUOptIn(w, c)
	if gotOpt != want.MatchesOptInCurrent {
		tb.Fatalf("%s: matchesGPUOptIn = %t, want %t", label, gotOpt, want.MatchesOptInCurrent)
	}
	if gotElig := gotOpt && gotTM && gotAM; gotElig != want.EligibleCurrent {
		tb.Fatalf("%s: eligible = %t, want %t", label, gotElig, want.EligibleCurrent)
	}

	// Strict mode differs from current mode only on the known negative-count
	// and RestorableRuntimes cases tracked in rl_bug_repro_test.go.
	if !hasNegativeOrRestorableGPU(lw) {
		if want.IsGPUStrict != want.IsGPUCurrent || want.EligibleStrict != want.EligibleCurrent {
			tb.Fatalf("%s: strict and current diverged unexpectedly: %+v", label, want)
		}
	}

	// Exercise the full Scheduler when the worker is registered.
	if Registered(w) {
		sched := New(fleet{w})
		if got := sched.Applies(w, c); got != want.EligibleCurrent {
			tb.Fatalf("%s: Scheduler.Applies = %t, want %t", label, got, want.EligibleCurrent)
		}
		_, err := sched.Schedule(context.Background(), c)
		if want.EligibleCurrent {
			if err != nil {
				tb.Fatalf("%s: Scheduler.Schedule err = %v, want placement", label, err)
			}
		} else if !errors.Is(err, ErrNoCapacity) || errors.Is(err, ErrDoesNotFit) {
			tb.Fatalf("%s: Scheduler.Schedule err = %v, want ErrNoCapacity (not ErrDoesNotFit)", label, err)
		}
	}
}

func TestRLLeanGPUOptInConformance(t *testing.T) {
	consts, counts, optIn := loadLeanGPUGolden(t)

	t.Run("constants_and_operators", func(t *testing.T) {
		if NvidiaGPULabelKey != consts.LabelKey {
			t.Fatalf("NvidiaGPULabelKey = %q, want %q", NvidiaGPULabelKey, consts.LabelKey)
		}
		if hardware.AttrNvidiaGPUCount != consts.AttrKey {
			t.Fatalf("AttrNvidiaGPUCount = %q, want %q", hardware.AttrNvidiaGPUCount, consts.AttrKey)
		}
		allGoOps := []selection.Operator{
			selection.DoesNotExist, selection.Equals, selection.DoubleEquals,
			selection.In, selection.NotEquals, selection.NotIn,
			selection.Exists, selection.GreaterThan, selection.LessThan,
		}
		gotSyms := make([]string, len(allGoOps))
		for i, op := range allGoOps {
			gotSyms[i] = string(op)
		}
		wantSyms := make([]string, len(consts.AllSelOps))
		for i, info := range consts.AllSelOps {
			wantSyms[i] = info.Symbol
			op := selection.Operator(info.Symbol)
			var vals []string
			switch op {
			case selection.Exists, selection.DoesNotExist:
			case selection.GreaterThan, selection.LessThan:
				vals = []string{"0"}
			default:
				vals = []string{"true"}
			}
			req, err := labels.NewRequirement(NvidiaGPULabelKey, op, vals)
			if err != nil {
				t.Fatalf("NewRequirement(%q): %v", op, err)
			}
			sel := labels.NewSelector().Add(*req)
			if got := selectorRequiresKey(sel, NvidiaGPULabelKey); got != info.RequiresKey {
				t.Errorf("selectorRequiresKey(op=%q) = %t, want %t", op, got, info.RequiresKey)
			}
		}
		if !slices.Equal(gotSyms, wantSyms) {
			t.Fatalf("all_sel_ops = %v, want %v", wantSyms, gotSyms)
		}
		if selectorRequiresKey(nil, NvidiaGPULabelKey) || selectorRequiresKey(labels.Nothing(), NvidiaGPULabelKey) || selectorRequiresKey(labels.Everything(), NvidiaGPULabelKey) {
			t.Fatal("nil, Nothing, and Everything must not require the GPU label key")
		}
	})

	t.Run("count_parsing", func(t *testing.T) {
		for _, tc := range counts {
			n, err := strconv.ParseInt(tc.Value, 10, 64)
			if (err == nil) != tc.ParsedOK {
				t.Errorf("ParseInt(%q): err=%v, want ok=%t", tc.Value, err, tc.ParsedOK)
			} else if tc.ParsedOK && (tc.ParsedValue == nil || n != *tc.ParsedValue) {
				t.Errorf("ParseInt(%q) = %d, want %v", tc.Value, n, tc.ParsedValue)
			}
			w := worker("w", "", "n1", nil, withGPUs(tc.Value))
			if got := isGPUWorker(w); got != tc.TriggersCurrent {
				t.Errorf("isGPUWorker(%q) = %t, want %t", tc.Value, got, tc.TriggersCurrent)
			}
		}
	})

	t.Run("opt_in_matrix", func(t *testing.T) {
		var elig, denied, diverged, registered int
		for _, tc := range optIn {
			checkGPUOptInRow(t, tc.Label, tc.Worker, tc.TemplateSelector, tc.ActorSelector, tc.leanGPUOptInResult)
			if tc.EligibleCurrent {
				elig++
			} else {
				denied++
			}
			if tc.IsGPUCurrent != tc.IsGPUStrict {
				diverged++
			}
			if Registered(workerFromLean(tc.Worker)) {
				registered++
			}
		}
		if diverged == 0 || registered == 0 {
			t.Fatalf("unexpected golden coverage: diverged=%d registered=%d", diverged, registered)
		}
		t.Logf("checked %d golden GPU opt-in rows (eligible=%d denied=%d strict_diverged=%d registered=%d)",
			len(optIn), elig, denied, diverged, registered)
	})
}

func requireLeanGPUTraceCheckBin(t *testing.T) string {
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

func drawLeanSelector(rt *rapid.T) leanSelector {
	switch rapid.IntRange(0, 5).Draw(rt, "sel_kind") {
	case 0:
		return leanSelector{Kind: "absent"}
	case 1:
		return leanSelector{Kind: "nothing"}
	default:
		ops := []selection.Operator{
			selection.DoesNotExist, selection.Equals, selection.DoubleEquals,
			selection.In, selection.NotEquals, selection.NotIn,
			selection.Exists, selection.GreaterThan, selection.LessThan,
		}
		strVals := []string{"true", "false", "0", "1", "2", "us", ""}
		// Kubernetes label-value syntax requires an alphanumeric start, so
		// requirement operands are non-negative; negative values remain in
		// lblVals and countPool.
		intVals := []string{"0", "1", "2", "10", "9223372036854775807"}
		n := rapid.IntRange(0, 3).Draw(rt, "req_n")
		reqs := make([]leanRequirement, n)
		for i := range n {
			key := rapid.SampledFrom([]string{NvidiaGPULabelKey, NvidiaGPULabelKey, "region", "tier"}).Draw(rt, "req_key")
			op := rapid.SampledFrom(ops).Draw(rt, "req_op")
			var vals []string
			switch op {
			case selection.Exists, selection.DoesNotExist:
				vals = []string{}
			case selection.GreaterThan, selection.LessThan:
				vals = []string{rapid.SampledFrom(intVals).Draw(rt, "req_int")}
			case selection.Equals, selection.DoubleEquals, selection.NotEquals:
				vals = []string{rapid.SampledFrom(strVals).Draw(rt, "req_val")}
			case selection.In, selection.NotIn:
				vals = rapid.SliceOfN(rapid.SampledFrom(strVals), 1, 3).Draw(rt, "req_vals")
			}
			reqs[i] = leanRequirement{Key: key, Op: string(op), Values: vals}
		}
		return leanSelector{Kind: "reqs", Reqs: &reqs}
	}
}

func drawFocusedGPUOptInQuery(rt *rapid.T) leanGPUOptInQuery {
	val := rapid.SampledFrom([]string{"true", "1", "2", "false", ""}).Draw(rt, "fg_val")
	cnt := rapid.SampledFrom([]string{"1", "2", "+1", "abc", "9223372036854775807", "0", "-1"}).Draw(rt, "fg_cnt")
	classes := []leanClassRuntimes{{
		DefaultAttrs:    []leanKV{{Key: hardware.AttrNvidiaGPUCount, Value: cnt}},
		RestorableAttrs: [][]leanKV{},
	}}
	if rapid.Bool().Draw(rt, "fg_second_cls") {
		classes = slices.Insert(classes, 0, leanClassRuntimes{
			DefaultAttrs:    []leanKV{{Key: hardware.AttrNvidiaGPUCount, Value: "0"}},
			RestorableAttrs: [][]leanKV{},
		})
	}
	lbls := []leanKV{{Key: NvidiaGPULabelKey, Value: val}, {Key: "region", Value: "us"}}
	op := rapid.SampledFrom([]selection.Operator{
		selection.Equals, selection.DoubleEquals, selection.In, selection.Exists,
		selection.GreaterThan, selection.LessThan,
	}).Draw(rt, "fg_op")
	var reqVals []string
	switch op {
	case selection.Exists:
		reqVals = []string{}
	case selection.In:
		reqVals = []string{val, "other"}
	case selection.GreaterThan:
		reqVals = []string{"0"}
	case selection.LessThan:
		reqVals = []string{"10"}
	default:
		reqVals = []string{val}
	}
	optReqs := []leanRequirement{{Key: NvidiaGPULabelKey, Op: string(op), Values: reqVals}}
	optSel := leanSelector{Kind: "reqs", Reqs: &optReqs}
	var otherSel leanSelector
	switch rapid.IntRange(0, 2).Draw(rt, "fg_other") {
	case 0:
		otherSel = leanSelector{Kind: "absent"}
	case 1:
		empty := []leanRequirement{}
		otherSel = leanSelector{Kind: "reqs", Reqs: &empty}
	case 2:
		reg := []leanRequirement{{Key: "region", Op: string(selection.Equals), Values: []string{"us"}}}
		otherSel = leanSelector{Kind: "reqs", Reqs: &reg}
	}
	tmpl, actor := optSel, otherSel
	if rapid.Bool().Draw(rt, "fg_in_actor") {
		tmpl, actor = otherSel, optSel
	}
	return leanGPUOptInQuery{
		Op:               "gpu_opt_in",
		Worker:           leanGPUWorker{Classes: classes, Labels: lbls},
		TemplateSelector: tmpl,
		ActorSelector:    actor,
	}
}

func TestRLLeanGPUOptInOracle(t *testing.T) {
	bin := requireLeanGPUTraceCheckBin(t)
	if bin == "" {
		return
	}
	tmpDir := t.TempDir()
	countPool := []string{
		"", "0", "+0", "-0", "00", "1", "+1", "2", "-1", "-2",
		"abc", " 1", "1 ", "1_0", "0x1", "+", "-",
		"9223372036854775807", "-9223372036854775808",
		"9223372036854775808", "-9223372036854775809",
	}
	drawAttrs := func(rt *rapid.T) []leanKV {
		n := rapid.IntRange(0, 3).Draw(rt, "attr_n")
		out := make([]leanKV, n)
		for i := range n {
			k := rapid.SampledFrom([]string{hardware.AttrNvidiaGPUCount, hardware.AttrNvidiaGPUCount, "other_attr"}).Draw(rt, "attr_k")
			v := rapid.SampledFrom(countPool).Draw(rt, "attr_v")
			out[i] = leanKV{Key: k, Value: v}
		}
		return out
	}
	lblVals := []string{"true", "false", "0", "1", "2", "-1", "us", "abc", ""}
	batchSize := 16
	if testing.Short() {
		batchSize = 4
	}
	var (
		queries    []leanGPUOptInQuery
		rawQueries []json.RawMessage
		iters      int
	)
	rapid.Check(t, func(rt *rapid.T) {
		iters++
		for range batchSize {
			var q leanGPUOptInQuery
			if rapid.IntRange(0, 3).Draw(rt, "focused_gpu") == 0 {
				q = drawFocusedGPUOptInQuery(rt)
			} else {
				nCls := rapid.IntRange(0, 2).Draw(rt, "cls_n")
				classes := make([]leanClassRuntimes, nCls)
				for c := range nCls {
					nRest := rapid.IntRange(0, 2).Draw(rt, "rest_n")
					rest := make([][]leanKV, nRest)
					for r := range nRest {
						rest[r] = drawAttrs(rt)
					}
					classes[c] = leanClassRuntimes{
						DefaultAttrs:    drawAttrs(rt),
						RestorableAttrs: rest,
					}
				}
				lbls := []leanKV{}
				for _, k := range []string{NvidiaGPULabelKey, "region", "tier"} {
					if rapid.Bool().Draw(rt, "has_"+k) {
						lbls = append(lbls, leanKV{Key: k, Value: rapid.SampledFrom(lblVals).Draw(rt, "val_"+k)})
					}
				}
				q = leanGPUOptInQuery{
					Op:               "gpu_opt_in",
					Worker:           leanGPUWorker{Classes: classes, Labels: lbls},
					TemplateSelector: drawLeanSelector(rt),
					ActorSelector:    drawLeanSelector(rt),
				}
			}
			raw, err := json.Marshal(q)
			if err != nil {
				rt.Fatalf("marshal query: %v", err)
			}
			queries = append(queries, q)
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
	var buf bytes.Buffer
	for _, raw := range rawQueries {
		buf.Write(raw)
		buf.WriteByte('\n')
	}
	path := filepath.Join(tmpDir, "queries.ndjson")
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
		t.Fatalf("trace_check output missing trailing newline (len=%d, want %d lines)", len(rawOut), len(queries))
	}
	lines := strings.Split(strings.TrimSuffix(rawOut, "\n"), "\n")
	if len(lines) != len(queries) {
		t.Fatalf("trace_check returned %d lines, want %d", len(lines), len(queries))
	}
	var total, hitGPU, hitElig, hitGPUElig, hitDiverged int
	for i, line := range lines {
		rep := decodeStrictGPU[leanGPUOptInResult](t, []byte(line))
		checkGPUOptInRow(t, fmt.Sprintf("line %d query=%s", i+1, rawQueries[i]), queries[i].Worker, queries[i].TemplateSelector, queries[i].ActorSelector, rep)
		total++
		if rep.IsGPUCurrent {
			hitGPU++
			if rep.EligibleCurrent {
				hitGPUElig++
			}
		}
		if rep.EligibleCurrent {
			hitElig++
		}
		if rep.IsGPUCurrent != rep.IsGPUStrict {
			hitDiverged++
		}
	}
	t.Logf("oracle checked %d queries (gpu=%d eligible=%d gpu_eligible=%d strict_diverged=%d)",
		total, hitGPU, hitElig, hitGPUElig, hitDiverged)
}
