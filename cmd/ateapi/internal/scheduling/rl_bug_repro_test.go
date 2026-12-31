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

//go:build bug_repro

// FORK-ONLY(substrate-rl): reproductions for isGPUWorker fail-open edge cases in gpu_rl.go.

package scheduling

import (
	"context"
	"testing"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/cmd/ateapi/internal/apivalidation"
	"go.ate.dev/substrate/internal/hardware"
	"go.ate.dev/substrate/internal/preview"
)

func rlBugGPUWorker(name string, cls *ateapi.WorkerSandboxClass) *ateapi.Worker {
	return &ateapi.Worker{
		Metadata:  &ateapi.ResourceMetadata{Name: name, Version: 1},
		WorkerPod: name,
		NodeName:  "n0",
		Status: &ateapi.WorkerStatus{
			State:           ateapi.WorkerState_WORKER_STATE_ACTIVE,
			RegisteredEpoch: 1,
			SandboxClasses:  []*ateapi.WorkerSandboxClass{cls},
			Capacity:        &ateapi.WorkerResources{Actors: 4, CpuMillicores: 4000, MemoryBytes: 4 << 30},
		},
	}
}

// TestRLBugRepro_GPUNegativeCountFailsOpen reproduces isGPUWorker
// (gpu_rl.go:49-65) treating a negative integer nvidia_gpu_count ("-1") as a
// non-GPU worker (fail-open), while rejecting malformed strings like "abc" and
// even overflowing negative integers like "-999999999999999999999".
//
// Contract: isGPUWorker's doc comment (gpu_rl.go:49-52) says a count "other
// than 0" and malformed reports keep actors that did not opt in away, and
// GPU-2a.6 only exempts "no nvidia_gpu_count, or a count of 0".
// ValidateSetWorkerSandboxRuntimesRequest accepts "-1". (Note: honest
// ateworker-gvisor emits strconv.Itoa(len(g.gpuDevices)), which is >= 0.)
func TestRLBugRepro_GPUNegativeCountFailsOpen(t *testing.T) {
	ctx := context.Background()
	gates := preview.NewForTest(t)

	cls := &ateapi.WorkerSandboxClass{
		SandboxClass: "gvisor",
		DefaultRuntime: &ateapi.WorkerSandboxRuntime{
			Version: makeRLCompat("amd64", "h1", true, "-1"),
		},
	}
	req := &ateapi.SetWorkerSandboxRuntimesRequest{
		Worker:         &ateapi.ObjectRef{Name: "w-neg"},
		Epoch:          1,
		SandboxClasses: []*ateapi.WorkerSandboxClass{cls},
	}
	if errs := apivalidation.ValidateSetWorkerSandboxRuntimesRequest(ctx, gates, req); len(errs) != 0 {
		t.Fatalf("expected API validation to accept nvidia_gpu_count=-1, got: %v", errs)
	}

	// Sanity check: an overflowing negative string fails closed via ErrRange.
	overflowW := rlBugGPUWorker("w-overflow", &ateapi.WorkerSandboxClass{
		SandboxClass: "gvisor",
		DefaultRuntime: &ateapi.WorkerSandboxRuntime{
			Version: makeRLCompat("amd64", "h1", true, "-999999999999999999999"),
		},
	})
	if New(fleet{overflowW}).Applies(overflowW, Constraints{}) {
		t.Fatal("expected overflowing negative nvidia_gpu_count to fail closed")
	}

	w := rlBugGPUWorker("w-neg", cls)
	sched := New(fleet{w})
	applies := sched.Applies(w, Constraints{})
	p, err := sched.Schedule(ctx, Constraints{})
	if applies || err == nil {
		t.Fatalf("non-opted-in actor accepted on worker with nvidia_gpu_count=-1: Applies=%v Schedule=(%q, %v), want rejected (ErrNoCapacity)",
			applies, p.Worker.GetMetadata().GetName(), err)
	}
}

// TestRLBugRepro_GPURestorableRuntimeIgnored reproduces isGPUWorker
// (gpu_rl.go:53-65) inspecting only DefaultRuntime and ignoring
// RestorableRuntimes. A worker whose DefaultRuntime reports
// nvidia_gpu_count="0" and whose RestorableRuntime reports
// nvidia_gpu_count="1" passes ValidateSetWorkerSandboxRuntimesRequest and
// accepts a non-opted-in actor restoring a GPU snapshot at MEMORY fidelity.
// (Note: internal/ateworker/register/register.go:178-185 copies worker-level
// attributes onto both runtimes for honest workers, so this is a
// defense-in-depth / API-level gap.)
func TestRLBugRepro_GPURestorableRuntimeIgnored(t *testing.T) {
	ctx := context.Background()
	gates := preview.NewForTest(t)

	cls := &ateapi.WorkerSandboxClass{
		SandboxClass: "gvisor",
		DefaultRuntime: &ateapi.WorkerSandboxRuntime{
			Version: makeRLCompat("amd64", "h1", true, "0"),
		},
		RestorableRuntimes: []*ateapi.WorkerSandboxRuntime{{
			Version: makeRLCompat("amd64", "h0", true, "1"),
		}},
	}
	req := &ateapi.SetWorkerSandboxRuntimesRequest{
		Worker:         &ateapi.ObjectRef{Name: "w-restorable-gpu"},
		Epoch:          1,
		SandboxClasses: []*ateapi.WorkerSandboxClass{cls},
	}
	if errs := apivalidation.ValidateSetWorkerSandboxRuntimesRequest(ctx, gates, req); len(errs) != 0 {
		t.Fatalf("expected API validation to accept mismatched RestorableRuntimes, got: %v", errs)
	}

	w := rlBugGPUWorker("w-restorable-gpu", cls)
	c := Constraints{
		SnapshotRuntime: hardware.NewRequirement(&ateapi.ActorSandboxRuntime{
			SandboxClass: "gvisor",
			Version:      makeRLCompat("amd64", "h0", true, "1"),
		}),
		MinFidelity: ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
	}
	sched := New(fleet{w})
	applies := sched.Applies(w, c)
	p, err := sched.Schedule(ctx, c)
	if applies || err == nil {
		t.Fatalf("non-opted-in actor restored onto GPU RestorableRuntime: Applies=%v Schedule=(%q, fidelity=%v, err=%v), want rejected (ErrNoCapacity)",
			applies, p.Worker.GetMetadata().GetName(), p.Fidelity, err)
	}
}
