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

// FORK-ONLY(substrate-rl): property-based and differential tests for scheduling, overcommit, and GPU opt-in.

package scheduling

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"math/big"
	"slices"
	"testing"
	"time"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/cmd/ateapi/internal/workercache"
	"go.ate.dev/substrate/internal/hardware"
	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"pgregory.net/rapid"
)

var (
	rlBigGiB      = big.NewInt(1 << 30)
	rlBigMaxInt64 = big.NewInt(math.MaxInt64)
)

// oracleBooking computes bookingFor independently using arbitrary-precision
// integer arithmetic.
func oracleBooking(req, lim *ateapi.Resources, ovh *ateapi.RuntimeOverhead) (*ateapi.Resources, bool) {
	cpu := req.GetCpuMillicores()
	if cpu == 0 {
		cpu = lim.GetCpuMillicores()
	}
	mem := req.GetMemoryBytes()
	if mem == 0 {
		mem = lim.GetMemoryBytes()
	}
	if ovh != nil {
		scaleBase := lim.GetMemoryBytes()
		if scaleBase == 0 {
			scaleBase = mem
		}
		rate := ovh.GetMemoryBytesPerGib()
		fixed := ovh.GetMemoryBytes()
		if scaleBase < 0 || rate < 0 || mem < 0 || fixed < 0 {
			return nil, false
		}
		scaled := new(big.Int).Mul(big.NewInt(scaleBase), big.NewInt(rate))
		scaled.Quo(scaled, rlBigGiB)
		if scaled.Cmp(rlBigMaxInt64) > 0 {
			return nil, false
		}
		total := new(big.Int).Add(big.NewInt(mem), big.NewInt(fixed))
		total.Add(total, scaled)
		if total.Cmp(rlBigMaxInt64) > 0 {
			return nil, false
		}
		mem = total.Int64()
	}
	if cpu == 0 && mem == 0 {
		return nil, true
	}
	return &ateapi.Resources{CpuMillicores: cpu, MemoryBytes: mem}, true
}

func oracleBookings(req, lim *ateapi.Resources, ovh *ateapi.RuntimeOverhead) (booking, limitBooking *ateapi.Resources, ok bool) {
	booking, ok = oracleBooking(req, lim, ovh)
	if !ok {
		return nil, nil, false
	}
	limitBooking, ok = oracleBooking(nil, lim, ovh)
	if !ok {
		return nil, nil, false
	}
	return booking, limitBooking, true
}

func oracleFits(capCPU, capMem, usedCPU, usedMem int64, want *ateapi.Resources) bool {
	freeCPU := new(big.Int).Sub(big.NewInt(capCPU), big.NewInt(usedCPU))
	freeMem := new(big.Int).Sub(big.NewInt(capMem), big.NewInt(usedMem))
	return freeCPU.Cmp(big.NewInt(want.GetCpuMillicores())) >= 0 &&
		freeMem.Cmp(big.NewInt(want.GetMemoryBytes())) >= 0
}

func oracleHasRoom(w *ateapi.Worker, c Constraints) bool {
	rt, _ := c.SnapshotRuntime.BestRuntime(w.GetStatus())
	booking, limitBooking, ok := oracleBookings(c.Requests, c.Limits, rt.GetActorOverhead())
	if !ok {
		return false
	}
	capRes := w.GetStatus().GetCapacity()
	usedRes := w.GetStatus().GetAllocated()
	if !oracleFits(capRes.GetCpuMillicores(), capRes.GetMemoryBytes(), 0, 0, limitBooking) {
		return false
	}
	if usedRes.GetActors() >= capRes.GetActors() {
		return false
	}
	if booking.GetCpuMillicores() == 0 && booking.GetMemoryBytes() == 0 {
		return true
	}
	return oracleFits(capRes.GetCpuMillicores(), capRes.GetMemoryBytes(), usedRes.GetCpuMillicores(), usedRes.GetMemoryBytes(), booking)
}

func oracleFitsEmpty(w *ateapi.Worker, c Constraints) bool {
	rt, _ := c.SnapshotRuntime.BestRuntime(w.GetStatus())
	booking, limitBooking, ok := oracleBookings(c.Requests, c.Limits, rt.GetActorOverhead())
	if !ok {
		return false
	}
	capRes := w.GetStatus().GetCapacity()
	return oracleFits(capRes.GetCpuMillicores(), capRes.GetMemoryBytes(), 0, 0, limitBooking) &&
		oracleFits(capRes.GetCpuMillicores(), capRes.GetMemoryBytes(), 0, 0, booking)
}

type rlGPUCountCase struct {
	present bool
	val     string
	isGPU   bool
}

// rlGPUCountCases pins the GPU-2a classification for absent, non-negative, and
// non-numeric nvidia_gpu_count values at draw time instead of mirroring
// isGPUWorker. Negative in-range numeric strings and mismatched
// RestorableRuntimes are tracked separately in rl_bug_repro_test.go.
var rlGPUCountCases = []rlGPUCountCase{
	{false, "", false},
	{true, "1", true},
	{true, "2", true},
	{true, "0", false},
	{true, "00", false},
	{true, "+0", false},
	{true, " 1", true},
	{true, "", true},
	{true, "abc", true},
	{true, "999999999999999999999", true},
	{true, "-999999999999999999999", true},
}

func oracleStaticAnyState(w *ateapi.Worker, isGPU bool, c Constraints, optedInGPU bool, reqCaps []string) bool {
	st := w.GetStatus()
	if st.GetRegisteredEpoch() == 0 || len(st.GetSandboxClasses()) == 0 {
		return false
	}
	cls := st.GetSandboxClasses()[0].GetSandboxClass()
	if cls == "" {
		return false
	}
	if c.SandboxClass != "" && c.SandboxClass != cls {
		return false
	}
	if len(c.RequiredNodes) > 0 && !slices.Contains(c.RequiredNodes, w.GetNodeName()) {
		return false
	}
	if len(reqCaps) > 0 {
		supported := st.GetSandboxClasses()[0].GetDeclaredCapabilities().GetSupported()
		for _, capTok := range reqCaps {
			if !slices.Contains(supported, capTok) {
				return false
			}
		}
	}
	if isGPU && !optedInGPU {
		return false
	}
	ls := labels.Set(w.GetLabels())
	if c.TemplateSelector != nil && !c.TemplateSelector.Matches(ls) {
		return false
	}
	if c.ActorSelector != nil && !c.ActorSelector.Matches(ls) {
		return false
	}
	return true
}

func drawRLMem(rt *rapid.T, label string) int64 {
	return rapid.SampledFrom([]int64{
		0, 1, 512 << 20, 1 << 30, 2 << 30, 4 << 30, math.MaxInt64 - (1 << 20), math.MaxInt64,
	}).Draw(rt, label)
}

func drawRLCPU(rt *rapid.T, label string) int64 {
	return rapid.SampledFrom([]int64{
		0, 100, 500, 1000, 2000, 4000, math.MaxInt64,
	}).Draw(rt, label)
}

func drawRLOverhead(rt *rapid.T, label string) *ateapi.RuntimeOverhead {
	switch rapid.IntRange(0, 9).Draw(rt, label+"_kind") {
	case 0, 1, 2, 3:
		return nil
	case 4, 5:
		return &ateapi.RuntimeOverhead{MemoryBytes: 0, MemoryBytesPerGib: 0}
	case 6, 7, 8:
		return &ateapi.RuntimeOverhead{
			MemoryBytes:       rapid.SampledFrom([]int64{0, 4 << 20, 64 << 20, 512 << 20}).Draw(rt, label+"_fixed"),
			MemoryBytesPerGib: rapid.SampledFrom([]int64{0, 8 << 20, 64 << 20, 1 << 30}).Draw(rt, label+"_rate"),
		}
	default:
		return &ateapi.RuntimeOverhead{
			MemoryBytes:       rapid.SampledFrom([]int64{0, 1 << 20, math.MaxInt64}).Draw(rt, label+"_fixed"),
			MemoryBytesPerGib: rapid.SampledFrom([]int64{0, 1, math.MaxInt64}).Draw(rt, label+"_rate"),
		}
	}
}

// drawRLSelector returns a selector together with its spec-derived GPU opt-in
// flag and expected single-value exact-label set. Note: Gt and Lt require key
// presence in Kubernetes label selectors, while gpu_rl.go conservatively treats
// only =, ==, In, and Exists as GPU opt-in (ateapi.Selector only exposes
// match_labels).
func drawRLSelector(rt *rapid.T, label string, includeGPUKey bool) (labels.Selector, bool, map[[2]string]struct{}) {
	switch rapid.IntRange(0, 7).Draw(rt, label+"_mode") {
	case 0, 1, 2:
		return nil, false, nil
	case 3:
		return labels.Everything(), false, nil
	case 4:
		if rapid.IntRange(0, 4).Draw(rt, label+"_nothing") == 0 {
			return labels.Nothing(), false, nil
		}
		return nil, false, nil
	}
	sel := labels.NewSelector()
	keys := []string{"pool", "tier", "empty"}
	if includeGPUKey {
		keys = append(keys, NvidiaGPULabelKey)
	}
	optsInGPU := false
	exact := make(map[[2]string]struct{})
	n := rapid.IntRange(1, 2).Draw(rt, label+"_n")
	for i := range n {
		k := rapid.SampledFrom(keys).Draw(rt, fmt.Sprintf("%s_k%d", label, i))
		ops := []selection.Operator{
			selection.Equals, selection.DoubleEquals, selection.NotEquals,
			selection.In, selection.NotIn, selection.Exists, selection.DoesNotExist,
			selection.GreaterThan, selection.LessThan,
		}
		op := rapid.SampledFrom(ops).Draw(rt, fmt.Sprintf("%s_op%d", label, i))
		var vals []string
		switch op {
		case selection.Exists, selection.DoesNotExist:
			vals = nil
		case selection.GreaterThan, selection.LessThan:
			vals = []string{rapid.SampledFrom([]string{"0", "1", "2", "5"}).Draw(rt, fmt.Sprintf("%s_nv%d", label, i))}
		case selection.Equals, selection.DoubleEquals, selection.NotEquals:
			v := rapid.SampledFrom([]string{"", "a", "b", "true", "false", "1"}).Draw(rt, fmt.Sprintf("%s_v%d", label, i))
			vals = []string{v}
			if op != selection.NotEquals {
				exact[[2]string{k, v}] = struct{}{}
			}
		case selection.In, selection.NotIn:
			v1 := rapid.SampledFrom([]string{"", "a", "b", "true", "false", "1"}).Draw(rt, fmt.Sprintf("%s_v1_%d", label, i))
			switch rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("%s_in_%d", label, i)) {
			case 0:
				vals = []string{v1}
				if op == selection.In {
					exact[[2]string{k, v1}] = struct{}{}
				}
			case 1:
				vals = []string{v1, v1} // duplicate single value
				if op == selection.In {
					exact[[2]string{k, v1}] = struct{}{}
				}
			case 2:
				// Absent first value paired with a present-style second value.
				vals = []string{"absent", v1}
			default:
				v2 := rapid.SampledFrom([]string{"", "a", "b", "true", "false", "1"}).Draw(rt, fmt.Sprintf("%s_v2_%d", label, i))
				if v2 == v1 {
					v2 = "absent"
				}
				vals = []string{v1, v2}
			}
		}
		if k == NvidiaGPULabelKey && (op == selection.Equals || op == selection.DoubleEquals || op == selection.In || op == selection.Exists) {
			optsInGPU = true
		}
		req, err := labels.NewRequirement(k, op, vals)
		if err != nil {
			rt.Fatalf("NewRequirement(%q, %v, %v): %v", k, op, vals, err)
		}
		sel = sel.Add(*req)
	}
	return sel, optsInGPU, exact
}

func makeRLCompat(arch, hash string, hasGPU bool, gpuVal string) *ateapi.VersionedSandboxCompat {
	attrs := []*ateapi.AttributeEntry{
		{Key: hardware.AttrArchitecture, Value: arch},
		{Key: hardware.AttrSandboxBundleHash, Value: hash},
	}
	if hasGPU {
		attrs = append(attrs, &ateapi.AttributeEntry{Key: hardware.AttrNvidiaGPUCount, Value: gpuVal})
	}
	return &ateapi.VersionedSandboxCompat{SchemaVersion: hardware.SchemaVersionV1, Attributes: attrs}
}

func drawRLSchedWorker(rt *rapid.T, idx int) (*ateapi.Worker, bool) {
	name := fmt.Sprintf("w-%d", idx)
	state := rapid.SampledFrom([]ateapi.WorkerState{
		ateapi.WorkerState_WORKER_STATE_ACTIVE,
		ateapi.WorkerState_WORKER_STATE_ACTIVE,
		ateapi.WorkerState_WORKER_STATE_ACTIVE,
		ateapi.WorkerState_WORKER_STATE_ACTIVE,
		ateapi.WorkerState_WORKER_STATE_ACTIVE,
		ateapi.WorkerState_WORKER_STATE_UNAVAILABLE,
		ateapi.WorkerState_WORKER_STATE_DRAINING,
		ateapi.WorkerState_WORKER_STATE_UNSPECIFIED,
	}).Draw(rt, "state")
	epoch := rapid.SampledFrom([]int64{1, 1, 1, 1, 0, 2}).Draw(rt, "epoch")
	node := rapid.SampledFrom([]string{"", "n0", "n1", "n2"}).Draw(rt, "node")

	lbls := map[string]string{}
	if rapid.Bool().Draw(rt, "hasPool") {
		lbls["pool"] = rapid.SampledFrom([]string{"a", "b", ""}).Draw(rt, "pool")
	}
	if rapid.Bool().Draw(rt, "hasTier") {
		lbls["tier"] = rapid.SampledFrom([]string{"0", "1", "2", "5", "a"}).Draw(rt, "tier")
	}
	if rapid.Bool().Draw(rt, "hasEmpty") {
		lbls["empty"] = ""
	}
	if rapid.IntRange(0, 4).Draw(rt, "hasGPULbl") == 2 {
		lbls[NvidiaGPULabelKey] = rapid.SampledFrom([]string{"true", "true", "false", "1", ""}).Draw(rt, "gpuLbl")
	}

	var classes []*ateapi.WorkerSandboxClass
	isGPU := false
	if rapid.IntRange(0, 9).Draw(rt, "hasClass") != 5 {
		clsName := rapid.SampledFrom([]string{"gvisor", "gvisor", "gvisor", "microvm"}).Draw(rt, "cls")
		cc := rlGPUCountCase{}
		if rapid.IntRange(0, 3).Draw(rt, "hasGPUAttr") == 1 {
			cc = rapid.SampledFrom(rlGPUCountCases[1:]).Draw(rt, "gpuVal")
			isGPU = cc.isGPU
			if rapid.IntRange(0, 3).Draw(rt, "matchGPULbl") != 3 {
				lbls[NvidiaGPULabelKey] = "true"
			}
		}
		defArch := rapid.SampledFrom([]string{"amd64", "amd64", "amd64", "arm64"}).Draw(rt, "arch")
		defHash := rapid.SampledFrom([]string{"h1", "h2"}).Draw(rt, "hash")
		def := &ateapi.WorkerSandboxRuntime{
			Version:       makeRLCompat(defArch, defHash, cc.present, cc.val),
			ActorOverhead: drawRLOverhead(rt, "defOvh"),
		}
		var restorable []*ateapi.WorkerSandboxRuntime
		if rapid.Bool().Draw(rt, "hasRestorable") {
			// Match register.go: worker-level GPU attribute is stamped on both runtimes.
			restorable = append(restorable, &ateapi.WorkerSandboxRuntime{
				Version:       makeRLCompat("amd64", "h0", cc.present, cc.val),
				ActorOverhead: drawRLOverhead(rt, "resOvh"),
			})
		}
		var caps *ateapi.WorkerCapabilities
		if rapid.Bool().Draw(rt, "hasCaps") {
			supported := rapid.SampledFrom([][]string{
				{"cap-a"}, {"cap-b"}, {"cap-a", "cap-b"}, {"cap-a", "cap-a"},
			}).Draw(rt, "caps")
			caps = &ateapi.WorkerCapabilities{Supported: supported}
		}
		classes = []*ateapi.WorkerSandboxClass{{
			SandboxClass:         clsName,
			DefaultRuntime:       def,
			RestorableRuntimes:   restorable,
			DeclaredCapabilities: caps,
		}}
		if rapid.IntRange(0, 5).Draw(rt, "twoClasses") == 3 {
			otherCls := "microvm"
			if clsName == "microvm" {
				otherCls = "gvisor"
			}
			cc2 := rapid.SampledFrom(rlGPUCountCases).Draw(rt, "gpuVal2")
			isGPU = isGPU || cc2.isGPU
			classes = append(classes, &ateapi.WorkerSandboxClass{
				SandboxClass: otherCls,
				DefaultRuntime: &ateapi.WorkerSandboxRuntime{
					Version:       makeRLCompat(defArch, "h2", cc2.present, cc2.val),
					ActorOverhead: drawRLOverhead(rt, "defOvh2"),
				},
			})
		}
	}

	var capActors, allocActors int32
	var capCPU, allocCPU, capMem, allocMem int64
	if rapid.IntRange(0, 5).Draw(rt, "extremeRes") == 3 {
		capActors = rapid.SampledFrom([]int32{0, 1, 2, 4, 8, math.MaxInt32}).Draw(rt, "capActors")
		allocActors = rapid.SampledFrom([]int32{0, 0, 1, 2, 4, math.MaxInt32}).Draw(rt, "allocActors")
		capCPU = drawRLCPU(rt, "capCPU")
		allocCPU = drawRLCPU(rt, "allocCPU")
		capMem = drawRLMem(rt, "capMem")
		allocMem = drawRLMem(rt, "allocMem")
	} else {
		capActors = rapid.SampledFrom([]int32{2, 4, 8}).Draw(rt, "capActors")
		allocActors = rapid.Int32Range(0, capActors).Draw(rt, "allocActors")
		if allocActors == capActors && rapid.Bool().Draw(rt, "leaveSlot") {
			allocActors--
		}
		capCPU = rapid.SampledFrom([]int64{2000, 4000, 1000}).Draw(rt, "capCPU")
		allocCPU = rapid.SampledFrom([]int64{0, capCPU / 2, capCPU * 3 / 4, capCPU / 2, capCPU}).Draw(rt, "allocCPU")
		capMem = rapid.SampledFrom([]int64{2 << 30, 4 << 30, 1 << 30}).Draw(rt, "capMem")
		allocMem = rapid.SampledFrom([]int64{0, capMem / 2, capMem * 3 / 4, capMem / 2, capMem}).Draw(rt, "allocMem")
	}
	return &ateapi.Worker{
		Metadata:  &ateapi.ResourceMetadata{Name: name, Version: 1},
		WorkerPod: name,
		NodeName:  node,
		Labels:    lbls,
		Status: &ateapi.WorkerStatus{
			State:           state,
			RegisteredEpoch: epoch,
			SandboxClasses:  classes,
			Capacity: &ateapi.WorkerResources{
				Actors:        capActors,
				CpuMillicores: capCPU,
				MemoryBytes:   capMem,
			},
			Allocated: &ateapi.WorkerResources{
				Actors:        allocActors,
				CpuMillicores: allocCPU,
				MemoryBytes:   allocMem,
			},
		},
	}, isGPU
}

func TestRLScheduling_IndexedMatchesBruteForce(t *testing.T) {
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(prevLog) })

	var reach struct {
		runs           int
		placed         int
		placedMulti    int
		placedRootfs   int
		noCapacity     int
		doesNotFit     int
		overflow       int
		overcommitFit  int
		reqGtLim       int
		gpuBlocked     int
		gpuPlaced      int
		labelNarrow    int
		nodeNarrow     int
		restorableUsed int
		unavailSaved   int
		gtLtUsed       int
	}

	rapid.Check(t, func(rt *rapid.T) {
		reach.runs++
		nWorkers := rapid.IntRange(0, 16).Draw(rt, "nWorkers")
		if rapid.Bool().Draw(rt, "biggerFleet") && nWorkers < 8 {
			nWorkers += 8
		}
		workers := make([]*ateapi.Worker, nWorkers)
		workerIsGPU := make(map[string]bool, nWorkers)
		for i := range nWorkers {
			w, isGPU := drawRLSchedWorker(rt, i)
			workers[i] = w
			workerIsGPU[w.GetMetadata().GetName()] = isGPU
		}

		// Compare indexed schedulePass and Schedule over a real workercache.Cache,
		// reusing one cache across several randomized constraint queries per fleet.
		cache := workercache.New(&staticCacheStore{workers: workers}, time.Hour)
		cacheCtx, cancelCache := context.WithCancel(context.Background())
		defer cancelCache()
		if err := cache.Start(cacheCtx); err != nil {
			rt.Fatalf("workercache.Start: %v", err)
		}

		for range 8 {
			var snapReq hardware.Requirement
			if rapid.Bool().Draw(rt, "hasSnap") {
				cls := rapid.SampledFrom([]string{"gvisor", "gvisor", "gvisor", "microvm"}).Draw(rt, "snapCls")
				hash := rapid.SampledFrom([]string{"h0", "h9", "h0", "h1", "h2", "h9"}).Draw(rt, "snapHash")
				arch := rapid.SampledFrom([]string{"amd64", "amd64", "amd64", "arm64"}).Draw(rt, "snapArch")
				snapGPU := rapid.IntRange(0, 5).Draw(rt, "snapGPU") == 3
				snapReq = hardware.NewRequirement(&ateapi.ActorSandboxRuntime{
					SandboxClass: cls,
					Version:      makeRLCompat(arch, hash, snapGPU, "1"),
				})
			}
			var rawCaps []string
			if rapid.IntRange(0, 5).Draw(rt, "hasReqCaps") == 3 {
				rawCaps = rapid.SampledFrom([][]string{{"cap-a"}, {"cap-a", "cap-a"}, {"cap-a", "cap-b"}}).Draw(rt, "reqCaps")
			}
			var reqNodes []string
			if rapid.IntRange(0, 4).Draw(rt, "hasNodes") == 2 {
				k := rapid.IntRange(1, 3).Draw(rt, "nNodes")
				for range k {
					reqNodes = append(reqNodes, rapid.SampledFrom([]string{"n0", "n1", "n2", "", "missing"}).Draw(rt, "rn"))
				}
			}
			var lim, req *ateapi.Resources
			if rapid.IntRange(0, 5).Draw(rt, "extremeWant") == 3 {
				if rapid.IntRange(0, 3).Draw(rt, "hasLim") != 2 {
					lim = &ateapi.Resources{CpuMillicores: drawRLCPU(rt, "limCPU"), MemoryBytes: drawRLMem(rt, "limMem")}
				}
				if rapid.Bool().Draw(rt, "hasReq") {
					req = &ateapi.Resources{CpuMillicores: drawRLCPU(rt, "reqCPU"), MemoryBytes: drawRLMem(rt, "reqMem")}
				}
			} else {
				lim = &ateapi.Resources{
					CpuMillicores: rapid.SampledFrom([]int64{1000, 2000, 500, 0, 4000}).Draw(rt, "limCPU"),
					MemoryBytes:   rapid.SampledFrom([]int64{1 << 30, 2 << 30, 512 << 20, 0, 4 << 30}).Draw(rt, "limMem"),
				}
				if rapid.IntRange(0, 3).Draw(rt, "hasReq") != 2 {
					req = &ateapi.Resources{
						CpuMillicores: rapid.SampledFrom([]int64{100, 250, 500, 0, 1000}).Draw(rt, "reqCPU"),
						MemoryBytes:   rapid.SampledFrom([]int64{128 << 20, 256 << 20, 512 << 20, 0, 1 << 30}).Draw(rt, "reqMem"),
					}
				}
			}
			if req != nil && lim != nil && ((lim.CpuMillicores > 0 && req.CpuMillicores > lim.CpuMillicores) || (lim.MemoryBytes > 0 && req.MemoryBytes > lim.MemoryBytes)) {
				reach.reqGtLim++
			}

			tmplSel, tmplOptIn, tmplExact := drawRLSelector(rt, "tmplSel", true)
			actorSel, actorOptIn, actorExact := drawRLSelector(rt, "actorSel", true)
			sbCls := rapid.SampledFrom([]string{"", "", "", "gvisor", "microvm"}).Draw(rt, "sbCls")
			minFidDraw := rapid.SampledFrom([]ateapi.SnapshotFidelity{ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_UNSPECIFIED, ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES, ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS, ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY}).Draw(rt, "minFid")
			switch rapid.IntRange(0, 5).Draw(rt, "queryBias") {
			case 1:
				tmplSel = labels.SelectorFromSet(labels.Set{NvidiaGPULabelKey: "true"})
				tmplOptIn = true
				tmplExact = map[[2]string]struct{}{{NvidiaGPULabelKey, "true"}: {}}
				actorSel, actorOptIn, actorExact = nil, false, nil
				snapReq = hardware.Requirement{}
				rawCaps = nil
				reqNodes = nil
				sbCls = ""
			case 2:
				// Exercise restorable-runtime and ROOTFS-fidelity placements.
				hash := rapid.SampledFrom([]string{"h0", "h9"}).Draw(rt, "biasHash")
				snapReq = hardware.NewRequirement(&ateapi.ActorSandboxRuntime{
					SandboxClass: "gvisor",
					Version:      makeRLCompat("amd64", hash, false, ""),
				})
				if hash == "h9" {
					minFidDraw = ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS
				}
				tmplSel, tmplOptIn, tmplExact = nil, false, nil
				actorSel, actorOptIn, actorExact = nil, false, nil
				rawCaps = nil
				reqNodes = nil
				sbCls = ""
			}
			optedInGPU := tmplOptIn || actorOptIn
			wantExact := make(map[[2]string]struct{}, len(tmplExact)+len(actorExact))
			maps.Copy(wantExact, tmplExact)
			maps.Copy(wantExact, actorExact)

			c := Constraints{
				SandboxClass:         sbCls,
				SnapshotRuntime:      snapReq,
				MinFidelity:          minFidDraw,
				RequiredCapabilities: NewCapabilityRequirement(rawCaps),
				TemplateSelector:     tmplSel,
				ActorSelector:        actorSel,
				RequiredNodes:        reqNodes,
				Limits:               lim,
				Requests:             req,
			}
			for _, sel := range []labels.Selector{c.TemplateSelector, c.ActorSelector} {
				if sel == nil {
					continue
				}
				reqs, ok := sel.Requirements()
				if !ok {
					continue
				}
				for _, r := range reqs {
					if r.Operator() == selection.GreaterThan || r.Operator() == selection.LessThan {
						reach.gtLtUsed++
					}
				}
			}

			minFid := c.MinFidelity
			if minFid == ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_UNSPECIFIED {
				minFid = ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY
			}

			// Independent brute-force oracle.
			wantCands := make(map[string]struct{})
			var wantBestFid ateapi.SnapshotFidelity
			wantEligible := false
			wantFitsEmpty := false
			unavailFit := false
			activeTooSmall := false

			fullSched := New(fleet(workers), WithIntn(func(n int) int { return 0 }))
			for _, w := range workers {
				rtMatch, fid := c.SnapshotRuntime.BestRuntime(w.GetStatus())
				wantBooking, wantBookOK := oracleBooking(c.Requests, c.Limits, rtMatch.GetActorOverhead())
				gotBooking, gotBookOK := Booking(w, c)
				if gotBookOK != wantBookOK || !proto.Equal(gotBooking, wantBooking) {
					rt.Fatalf("Booking(%s) = (%v, %v), want (%v, %v)", w.WorkerPod, gotBooking, gotBookOK, wantBooking, wantBookOK)
				}
				if !wantBookOK {
					reach.overflow++
				}

				wantRoom := oracleHasRoom(w, c)
				if gotRoom := fullSched.HasRoom(w, c); gotRoom != wantRoom {
					rt.Fatalf("HasRoom(%s) = %v, want %v", w.WorkerPod, gotRoom, wantRoom)
				}

				isGPU := workerIsGPU[w.GetMetadata().GetName()]
				staticOK := oracleStaticAnyState(w, isGPU, c, optedInGPU, rawCaps)
				isActive := w.GetStatus().GetState() == ateapi.WorkerState_WORKER_STATE_ACTIVE
				wantApplies := isActive && staticOK && fid >= minFid
				if gotApplies := fullSched.Applies(w, c); gotApplies != wantApplies {
					rt.Fatalf("Applies(%s) = %v, want %v", w.WorkerPod, gotApplies, wantApplies)
				}
				if isActive && isGPU && !optedInGPU {
					reach.gpuBlocked++
				}

				if staticOK && fid >= minFid && w.GetStatus().GetState() != ateapi.WorkerState_WORKER_STATE_DRAINING {
					wantEligible = true
					fe := oracleFitsEmpty(w, c)
					if fe {
						wantFitsEmpty = true
						if !isActive {
							unavailFit = true
						}
					} else if isActive {
						activeTooSmall = true
					}
				}

				if wantApplies && wantRoom {
					if fid > wantBestFid {
						wantBestFid = fid
						clear(wantCands)
					}
					if fid == wantBestFid {
						wantCands[w.GetMetadata().GetName()] = struct{}{}
					}
					if b, lb, ok := oracleBookings(c.Requests, c.Limits, rtMatch.GetActorOverhead()); ok {
						capRes := w.GetStatus().GetCapacity()
						usedRes := w.GetStatus().GetAllocated()
						if !oracleFits(capRes.GetCpuMillicores(), capRes.GetMemoryBytes(), usedRes.GetCpuMillicores(), usedRes.GetMemoryBytes(), lb) &&
							oracleFits(capRes.GetCpuMillicores(), capRes.GetMemoryBytes(), usedRes.GetCpuMillicores(), usedRes.GetMemoryBytes(), b) {
							reach.overcommitFit++
						}
					}
					for _, cls := range w.GetStatus().GetSandboxClasses() {
						if slices.Contains(cls.GetRestorableRuntimes(), rtMatch) {
							reach.restorableUsed++
							break
						}
					}
				}
			}

			// Compare full-scan schedulePass in forward and reversed order.
			collectPass := func(list []*ateapi.Worker) (map[string]struct{}, ateapi.SnapshotFidelity, bool, bool) {
				p := schedulePass{constraints: c, minFidelity: minFid}
				for _, w := range list {
					p.consider(w)
				}
				got := make(map[string]struct{}, len(p.candidates))
				for _, cand := range p.candidates {
					got[cand.worker.GetMetadata().GetName()] = struct{}{}
				}
				return got, p.bestFidelity, p.eligible, p.fitsAnyEmpty
			}
			fwdCands, fwdFid, fwdElig, fwdFits := collectPass(workers)
			if !maps.Equal(fwdCands, wantCands) || fwdFid != wantBestFid {
				rt.Fatalf("forward schedulePass = (%v, %v), want (%v, %v)", fwdCands, fwdFid, wantCands, wantBestFid)
			}
			if len(wantCands) == 0 && (fwdElig && !fwdFits) != (wantEligible && !wantFitsEmpty) {
				rt.Fatalf("forward doesNotFit = %v, want %v", fwdElig && !fwdFits, wantEligible && !wantFitsEmpty)
			}
			rev := slices.Clone(workers)
			slices.Reverse(rev)
			revCands, revFid, revElig, revFits := collectPass(rev)
			if !maps.Equal(revCands, wantCands) || revFid != wantBestFid {
				rt.Fatalf("reversed schedulePass = (%v, %v), want (%v, %v)", revCands, revFid, wantCands, wantBestFid)
			}
			if len(wantCands) == 0 && (revElig && !revFits) != (wantEligible && !wantFitsEmpty) {
				rt.Fatalf("reversed doesNotFit = %v, want %v", revElig && !revFits, wantEligible && !wantFitsEmpty)
			}

			exact := extractExactLabels(c.TemplateSelector, c.ActorSelector)
			gotExact := make(map[[2]string]struct{}, len(exact))
			for _, kv := range exact {
				if _, dup := gotExact[kv]; dup {
					rt.Fatalf("extractExactLabels returned duplicate %v in %v", kv, exact)
				}
				gotExact[kv] = struct{}{}
			}
			if !maps.Equal(gotExact, wantExact) {
				rt.Fatalf("extractExactLabels(%v, %v) = %v, want %v", c.TemplateSelector, c.ActorSelector, exact, wantExact)
			}
			if len(exact) > 0 {
				reach.labelNarrow++
			}
			if len(c.RequiredNodes) > 0 {
				reach.nodeNarrow++
			}
			idxPass := schedulePass{constraints: c, minFidelity: minFid}
			if err := cache.ForEachMatching(c.RequiredNodes, exact, idxPass.consider); err != nil {
				rt.Fatalf("ForEachMatching: %v", err)
			}
			idxCands := make(map[string]struct{}, len(idxPass.candidates))
			for _, cand := range idxPass.candidates {
				idxCands[cand.worker.GetMetadata().GetName()] = struct{}{}
			}
			if !maps.Equal(idxCands, wantCands) || idxPass.bestFidelity != wantBestFid {
				rt.Fatalf("indexed schedulePass = (%v, %v), want (%v, %v) (exact=%v)", idxCands, idxPass.bestFidelity, wantCands, wantBestFid, exact)
			}

			pickSeed := rapid.IntRange(0, 100).Draw(rt, "pickSeed")
			intn := func(n int) int { return pickSeed % n }
			spy := &spyIndexedSource{cache: cache}
			gotIdx, errIdx := New(spy, WithIntn(intn)).Schedule(context.Background(), c)
			gotFull, errFull := New(fleet(workers), WithIntn(intn)).Schedule(context.Background(), c)
			if spy.matchingCalls != 1 || spy.fullCalls != 0 {
				rt.Fatalf("spy calls = (matching=%d, full=%d), want (1, 0)", spy.matchingCalls, spy.fullCalls)
			}

			if len(wantCands) == 0 {
				wantDNF := wantEligible && !wantFitsEmpty
				for name, err := range map[string]error{"indexed": errIdx, "full": errFull} {
					if !errors.Is(err, ErrNoCapacity) {
						rt.Fatalf("%s Schedule err = %v, want ErrNoCapacity", name, err)
					}
					if errors.Is(err, ErrDoesNotFit) != wantDNF {
						rt.Fatalf("%s Schedule ErrDoesNotFit = %v (err=%v), want %v", name, errors.Is(err, ErrDoesNotFit), err, wantDNF)
					}
				}
				if wantDNF {
					reach.doesNotFit++
				} else {
					reach.noCapacity++
					if unavailFit && activeTooSmall {
						reach.unavailSaved++
					}
				}
				continue
			}

			for name, res := range map[string]struct {
				p   Placement
				err error
			}{"indexed": {gotIdx, errIdx}, "full": {gotFull, errFull}} {
				if res.err != nil {
					rt.Fatalf("%s Schedule err = %v, want placement in %v", name, res.err, wantCands)
				}
				if _, ok := wantCands[res.p.Worker.GetMetadata().GetName()]; !ok {
					rt.Fatalf("%s Schedule picked %q, not in %v", name, res.p.Worker.GetMetadata().GetName(), wantCands)
				}
				if res.p.Fidelity != wantBestFid {
					rt.Fatalf("%s Schedule fidelity = %v, want %v", name, res.p.Fidelity, wantBestFid)
				}
				rtMatch, _ := c.SnapshotRuntime.BestRuntime(res.p.Worker.GetStatus())
				wantB, _ := oracleBooking(c.Requests, c.Limits, rtMatch.GetActorOverhead())
				if !proto.Equal(res.p.Booking, wantB) {
					rt.Fatalf("%s Schedule booking = %v, want %v", name, res.p.Booking, wantB)
				}
			}
			reach.placed++
			if len(wantCands) >= 2 {
				reach.placedMulti++
			}
			if wantBestFid == ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS {
				reach.placedRootfs++
			}
			if len(idxPass.candidates) == 2 {
				c0, c1 := idxPass.candidates[0], idxPass.candidates[1]
				var wantBest string
				if lessLoaded(&c0, &c1) {
					wantBest = c0.worker.GetMetadata().GetName()
				} else if lessLoaded(&c1, &c0) {
					wantBest = c1.worker.GetMetadata().GetName()
				}
				if wantBest != "" {
					if gotIdx.Worker.GetMetadata().GetName() != wantBest || gotFull.Worker.GetMetadata().GetName() != wantBest {
						rt.Fatalf("P2C on 2 candidates picked idx=%q full=%q, want less-loaded %q",
							gotIdx.Worker.GetMetadata().GetName(), gotFull.Worker.GetMetadata().GetName(), wantBest)
					}
				}
			}
			if workerIsGPU[gotIdx.Worker.GetMetadata().GetName()] {
				reach.gpuPlaced++
			}
		}
	})

	t.Logf("reach: %+v", reach)
}

func TestRLScheduling_BookingMathAndLessLoaded(t *testing.T) {
	vals := []int64{
		math.MinInt64, -1, 0, 1, (1 << 30) - 1, 1 << 30, (1 << 30) + 1,
		math.MaxInt64 / 2, math.MaxInt64 - 1, math.MaxInt64,
	}
	var reach struct {
		runs       int
		perGiBOK   int
		perGiBOver int
		overcommit int
		lessTrue   int
	}

	drawVal := func(rt *rapid.T, label string) int64 {
		if rapid.IntRange(0, 3).Draw(rt, label+"_arb") == 2 {
			return rapid.Int64().Draw(rt, label+"_i64")
		}
		return rapid.SampledFrom(vals).Draw(rt, label)
	}
	drawResVal := func(rt *rapid.T, label string) int64 {
		switch rapid.IntRange(0, 4).Draw(rt, label+"_kind") {
		case 3:
			return rapid.Int64().Draw(rt, label+"_i64")
		case 4:
			return rapid.SampledFrom(vals[:2]).Draw(rt, label+"_neg")
		default:
			return rapid.SampledFrom(vals[2:]).Draw(rt, label)
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		reach.runs++
		for range 6 {
			n := drawVal(rt, "n")
			rate := drawVal(rt, "rate")
			got, ok := perGiB(n, rate)
			if n < 0 || rate < 0 {
				if ok {
					rt.Fatalf("perGiB(%d, %d) = (%d, true), want false", n, rate, got)
				}
			} else {
				want := new(big.Int).Quo(new(big.Int).Mul(big.NewInt(n), big.NewInt(rate)), rlBigGiB)
				wantOK := want.Cmp(rlBigMaxInt64) <= 0
				if ok != wantOK || (ok && got != want.Int64()) {
					rt.Fatalf("perGiB(%d, %d) = (%d, %v), want (%s, %v)", n, rate, got, ok, want, wantOK)
				}
				if ok {
					reach.perGiBOK++
				} else {
					reach.perGiBOver++
				}
			}

			req := &ateapi.Resources{
				CpuMillicores: drawResVal(rt, "reqCPU"),
				MemoryBytes:   drawResVal(rt, "reqMem"),
			}
			lim := &ateapi.Resources{
				CpuMillicores: drawResVal(rt, "limCPU"),
				MemoryBytes:   drawResVal(rt, "limMem"),
			}
			var ovh *ateapi.RuntimeOverhead
			if rapid.IntRange(0, 3).Draw(rt, "hasOvh") != 0 {
				ovh = &ateapi.RuntimeOverhead{
					MemoryBytes:       drawVal(rt, "fixed"),
					MemoryBytesPerGib: drawVal(rt, "ovhRate"),
				}
			}
			gb, glb, gok := bookingsFor(req, lim, ovh)
			wb, wlb, wok := oracleBookings(req, lim, ovh)
			if gok != wok || !proto.Equal(gb, wb) || !proto.Equal(glb, wlb) {
				rt.Fatalf("bookingsFor mismatch: got (%v, %v, %v), want (%v, %v, %v)", gb, glb, gok, wb, wlb, wok)
			}
			if gok && gb.GetMemoryBytes() < glb.GetMemoryBytes() {
				reach.overcommit++
			}
		}

		// Verify lessLoaded is a strict weak ordering on valid candidates.
		drawCand := func(tag string) candidate {
			capA := rapid.SampledFrom([]int32{1, 2, 3, 4, 8, math.MaxInt32}).Draw(rt, tag+"_capA")
			allocA := rapid.Int32Range(0, capA-1).Draw(rt, tag+"_allocA")
			return candidate{
				resUtil: -1,
				worker: &ateapi.Worker{
					Status: &ateapi.WorkerStatus{
						Capacity: &ateapi.WorkerResources{
							Actors:        capA,
							CpuMillicores: rapid.SampledFrom([]int64{0, 1000, 4000, math.MaxInt64}).Draw(rt, tag+"_capC"),
							MemoryBytes:   rapid.SampledFrom([]int64{0, 1 << 30, 4 << 30, math.MaxInt64}).Draw(rt, tag+"_capM"),
						},
						Allocated: &ateapi.WorkerResources{
							Actors:        allocA,
							CpuMillicores: rapid.SampledFrom([]int64{0, 500, 2000, math.MaxInt64}).Draw(rt, tag+"_uC"),
							MemoryBytes:   rapid.SampledFrom([]int64{0, 512 << 20, 2 << 30, math.MaxInt64}).Draw(rt, tag+"_uM"),
						},
					},
				},
			}
		}
		equiv := func(x, y *candidate) bool {
			return !lessLoaded(x, y) && !lessLoaded(y, x)
		}
		for range 4 {
			a, b, c := drawCand("a"), drawCand("b"), drawCand("c")
			if lessLoaded(&a, &a) {
				rt.Fatal("lessLoaded is not irreflexive")
			}
			ab, ba := lessLoaded(&a, &b), lessLoaded(&b, &a)
			if ab && ba {
				rt.Fatal("lessLoaded is not asymmetric")
			}
			if ab {
				reach.lessTrue++
			}
			if ab && lessLoaded(&b, &c) && !lessLoaded(&a, &c) {
				rt.Fatal("lessLoaded is not transitive")
			}
			if equiv(&a, &b) && equiv(&b, &c) && !equiv(&a, &c) {
				rt.Fatal("lessLoaded incomparability is not transitive")
			}
			// Monotonicity: adding a slot or CPU load never makes a worker less loaded.
			if a.worker.Status.Allocated.Actors+1 < a.worker.Status.Capacity.Actors {
				heavier := candidate{resUtil: -1, worker: proto.CloneOf(a.worker)}
				heavier.worker.Status.Allocated.Actors++
				if !lessLoaded(&a, &heavier) || lessLoaded(&heavier, &a) {
					rt.Fatalf("adding an actor did not make worker strictly more loaded: %v vs %v", a.worker.Status, heavier.worker.Status)
				}
			}
			if a.worker.Status.Capacity.CpuMillicores > 0 && a.worker.Status.Allocated.CpuMillicores < math.MaxInt64 {
				heavierCPU := candidate{resUtil: -1, worker: proto.CloneOf(a.worker)}
				heavierCPU.worker.Status.Allocated.CpuMillicores++
				if lessLoaded(&heavierCPU, &a) {
					rt.Fatalf("adding CPU load made worker less loaded: %v vs %v", a.worker.Status, heavierCPU.worker.Status)
				}
			}
		}

		// Equal utilization and slot ratio prefers more free actor slots.
		k := rapid.Int32Range(1, 100).Draw(rt, "tieK")
		small := candidate{resUtil: -1, worker: &ateapi.Worker{Status: &ateapi.WorkerStatus{
			Capacity:  &ateapi.WorkerResources{Actors: 2 * k, CpuMillicores: 1000, MemoryBytes: 1 << 30},
			Allocated: &ateapi.WorkerResources{Actors: k},
		}}}
		large := candidate{resUtil: -1, worker: &ateapi.Worker{Status: &ateapi.WorkerStatus{
			Capacity:  &ateapi.WorkerResources{Actors: 4 * k, CpuMillicores: 1000, MemoryBytes: 1 << 30},
			Allocated: &ateapi.WorkerResources{Actors: 2 * k},
		}}}
		if !lessLoaded(&large, &small) {
			rt.Fatalf("equal load did not prefer larger free slots (k=%d)", k)
		}

		// P2C with 2 strictly ordered workers must always pick the lighter one
		// regardless of slice order or intn choice.
		wLight := worker("light", "gvisor", "n0", nil, withCapacity(4000, 4<<30))
		wLight.Status.Capacity.Actors = 4
		wLight.Status.Allocated = &ateapi.WorkerResources{Actors: 0, CpuMillicores: 0}
		wHeavy := worker("heavy", "gvisor", "n0", nil, withCapacity(4000, 4<<30))
		wHeavy.Status.Capacity.Actors = 4
		wHeavy.Status.Allocated = &ateapi.WorkerResources{Actors: 3, CpuMillicores: 3000}
		for _, order := range [][]*ateapi.Worker{{wHeavy, wLight}, {wLight, wHeavy}} {
			for _, pick := range []int{0, 1} {
				p, err := New(fleet(order), WithIntn(func(n int) int { return pick % n })).Schedule(context.Background(), Constraints{})
				if err != nil || p.Worker.GetWorkerPod() != "light" {
					rt.Fatalf("P2C(pick=%d, first=%s) = (%q, %v), want light",
						pick, order[0].GetWorkerPod(), p.Worker.GetWorkerPod(), err)
				}
			}
		}
	})

	t.Logf("reach: %+v", reach)
}

func TestRLScheduling_GPUOptIn(t *testing.T) {
	// Negative numeric counts ("-1") and GPU-only RestorableRuntimes are
	// covered by rl_bug_repro_test.go; this test pins the rest of GPU-2a.
	type countCase struct {
		present bool
		val     string
		isGPU   bool
	}
	counts := []countCase{
		{false, "", false},
		{true, "0", false},
		{true, "00", false},
		{true, "+0", false},
		{true, "1", true},
		{true, "2", true},
		{true, " 1", true},
		{true, "", true},
		{true, "abc", true},
		{true, "999999999999999999999", true},
		{true, "-999999999999999999999", true},
	}

	var reach struct {
		runs            int
		gpuOptInAllowed int
		gpuNegRejected  int
		gpuUnlabeled    int
		cpuAllowed      int
		cpuNoLabelDeny  int
		actorOnlyOptIn  int
		tmplOnlyOptIn   int
	}

	rapid.Check(t, func(rt *rapid.T) {
		reach.runs++
		cc := rapid.SampledFrom(counts).Draw(rt, "count")
		hasLabel := rapid.IntRange(0, 2).Draw(rt, "hasLabel") != 2
		lbls := map[string]string{"region": "us"}
		if hasLabel {
			lbls[NvidiaGPULabelKey] = rapid.SampledFrom([]string{"true", "true", "1", "1", "2", "false", ""}).Draw(rt, "lblVal")
		}
		var opts []func(*ateapi.Worker)
		opts = append(opts, withCapacity(4000, 4<<30))
		cls := "gvisor"
		if cc.present {
			cls = ""
			opts = append(opts, withGPUs(cc.val))
		}
		w := worker("w", cls, "n0", lbls, opts...)

		drawGPUSel := func(tag string) (labels.Selector, bool, bool) {
			switch rapid.IntRange(0, 11).Draw(rt, tag+"_kind") {
			case 0:
				return nil, false, false
			case 1:
				return labels.SelectorFromSet(labels.Set{"region": "us"}), false, false
			case 2:
				v := rapid.SampledFrom([]string{"true", "1", "false", ""}).Draw(rt, tag+"_v")
				r, _ := labels.NewRequirement(NvidiaGPULabelKey, selection.Equals, []string{v})
				return labels.NewSelector().Add(*r), true, false
			case 3:
				v := rapid.SampledFrom([]string{"true", "1", "false", ""}).Draw(rt, tag+"_v")
				r, _ := labels.NewRequirement(NvidiaGPULabelKey, selection.DoubleEquals, []string{v})
				return labels.NewSelector().Add(*r), true, false
			case 4:
				r, _ := labels.NewRequirement(NvidiaGPULabelKey, selection.In, []string{"true", "1"})
				return labels.NewSelector().Add(*r), true, false
			case 5:
				r, _ := labels.NewRequirement(NvidiaGPULabelKey, selection.Exists, nil)
				return labels.NewSelector().Add(*r), true, false
			case 6:
				r, _ := labels.NewRequirement(NvidiaGPULabelKey, selection.NotEquals, []string{"nope"})
				return labels.NewSelector().Add(*r), false, true
			case 7:
				r, _ := labels.NewRequirement(NvidiaGPULabelKey, selection.NotIn, []string{"nope", "false"})
				return labels.NewSelector().Add(*r), false, true
			case 8:
				r, _ := labels.NewRequirement(NvidiaGPULabelKey, selection.DoesNotExist, nil)
				return labels.NewSelector().Add(*r), false, true
			case 9:
				// Gt/Lt require key presence in k8s selectors, but gpu_rl.go
				// only treats =, ==, In, and Exists as opt-in.
				r, _ := labels.NewRequirement(NvidiaGPULabelKey, selection.GreaterThan, []string{"0"})
				return labels.NewSelector().Add(*r), false, true
			case 10:
				r, _ := labels.NewRequirement(NvidiaGPULabelKey, selection.LessThan, []string{"5"})
				return labels.NewSelector().Add(*r), false, true
			default:
				return labels.Nothing(), false, false
			}
		}

		for range 8 {
			tSel, tOpt, tNeg := drawGPUSel("tmpl")
			aSel, aOpt, aNeg := drawGPUSel("actor")
			c := Constraints{TemplateSelector: tSel, ActorSelector: aSel}
			swapped := Constraints{TemplateSelector: aSel, ActorSelector: tSel}

			sched := New(fleet{w})
			got := sched.Applies(w, c)
			if sched.Applies(w, swapped) != got {
				rt.Fatalf("TemplateSelector/ActorSelector asymmetry: %v vs %v", c, swapped)
			}

			optedIn := tOpt || aOpt
			ls := labels.Set(lbls)
			selMatch := (tSel == nil || tSel.Matches(ls)) && (aSel == nil || aSel.Matches(ls))
			want := selMatch && (!cc.isGPU || optedIn)
			if got != want {
				rt.Fatalf("Applies(count=%+v, lbls=%v, t=%v, a=%v) = %v, want %v", cc, lbls, tSel, aSel, got, want)
			}

			// GPU-2a.4: an unlabeled GPU worker never gets any actor.
			if cc.isGPU && !hasLabel {
				if got {
					rt.Fatalf("unlabeled GPU worker accepted actor (t=%v, a=%v)", tSel, aSel)
				}
				reach.gpuUnlabeled++
			}
			// GPU-2a.2: an opted-in actor is never placed on an unlabeled worker.
			if optedIn && !hasLabel {
				if got {
					rt.Fatalf("opted-in actor placed on unlabeled worker (t=%v, a=%v)", tSel, aSel)
				}
				if !cc.isGPU {
					reach.cpuNoLabelDeny++
				}
			}
			// GPU-2a.3: Schedule returns ErrNoCapacity (not ErrDoesNotFit) when
			// rejected, even with oversized Limits/Requests that exceed capacity.
			_, err := sched.Schedule(context.Background(), c)
			if want {
				if err != nil {
					rt.Fatalf("Schedule unexpected err: %v", err)
				}
			} else if !errors.Is(err, ErrNoCapacity) || errors.Is(err, ErrDoesNotFit) {
				rt.Fatalf("Schedule err = %v, want ErrNoCapacity (not ErrDoesNotFit)", err)
			}
			oversized := c
			oversized.Limits = &ateapi.Resources{CpuMillicores: 8000, MemoryBytes: 8 << 30}
			oversized.Requests = &ateapi.Resources{CpuMillicores: 8000, MemoryBytes: 8 << 30}
			_, overErr := sched.Schedule(context.Background(), oversized)
			if want {
				if !errors.Is(overErr, ErrDoesNotFit) {
					rt.Fatalf("oversized eligible Schedule err = %v, want ErrDoesNotFit", overErr)
				}
			} else if !errors.Is(overErr, ErrNoCapacity) || errors.Is(overErr, ErrDoesNotFit) {
				rt.Fatalf("oversized rejected Schedule err = %v, want ErrNoCapacity (not ErrDoesNotFit)", overErr)
			}

			if cc.isGPU && got {
				reach.gpuOptInAllowed++
				if tOpt && !aOpt {
					reach.tmplOnlyOptIn++
				}
				if aOpt && !tOpt {
					reach.actorOnlyOptIn++
				}
			}
			if cc.isGPU && !optedIn && (tNeg || aNeg) && !got {
				reach.gpuNegRejected++
			}
			if !cc.isGPU && got {
				reach.cpuAllowed++
			}
		}
	})

	t.Logf("reach: %+v", reach)
}
