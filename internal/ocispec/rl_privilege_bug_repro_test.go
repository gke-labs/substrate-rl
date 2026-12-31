//go:build bug_repro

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

// FORK-ONLY(substrate-rl): deterministic repro for ShapeGVisor omitting the
// 1ms (1000 us) CFS CPU quota floor on 1..9 millicore limits.

package ocispec

import (
	"testing"

	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/sizing"
)

// TestRLBugRepro_ShapeGVisorCPUQuotaBelowKernelMin checks that ShapeGVisor
// keeps the 1000 us CFS quota floor enforced by Build (ocispec.go) and
// internal/ateworker/cgroup/actor.go. sizing.SandboxSize.ApplyToOCISpec
// computes MilliCPU*100000/1000 without clamping, so 1..9 millicores (allowed
// by api/ateapi/v1 Resources.cpu_millicores) produce quotas below 1000 us and
// overwrite Build's clamped value.
func TestRLBugRepro_ShapeGVisorCPUQuotaBelowKernelMin(t *testing.T) {
	for _, milli := range []int64{1, 5, 9} {
		spec := Build(Options{
			ActorUID:  testActorUID,
			ActorDirs: parityActorDirs,
			Container: &ateworkerpb.Container{
				Name: "app",
				ContainerSpec: &ateworkerpb.ContainerSpec{
					Args: []string{"/app"},
					Resources: &ateworkerpb.ResourceRequirements{
						Limits: &ateworkerpb.Resources{CpuMillicores: milli},
					},
				},
			},
		})
		if got := *spec.Linux.Resources.CPU.Quota; got != cpuQuotaMinUS {
			t.Fatalf("MilliCPU=%d: Build quota = %d, want %d", milli, got, cpuQuotaMinUS)
		}
		ShapeGVisor(spec, GVisorOptions{
			ActorUID:      testActorUID,
			ActorDirs:     parityActorDirs,
			ContainerName: "app",
			Size:          sizing.SandboxSize{MilliCPU: milli, MemoryBytes: 64 << 20},
		})
		if got := *spec.Linux.Resources.CPU.Quota; got != cpuQuotaMinUS {
			t.Errorf("MilliCPU=%d: ShapeGVisor quota = %d us, want %d us (kernel CFS minimum)", milli, got, cpuQuotaMinUS)
		}
	}
}
