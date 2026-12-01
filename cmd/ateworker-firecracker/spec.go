//go:build linux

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
	"math"
	"slices"

	specs "github.com/opencontainers/runtime-spec/specs-go"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
	"go.ate.dev/substrate/internal/apierror"
)

type guestEnvelope struct {
	memMiB int
	vcpus  int
}

// stripMissingFirecrackerMasks removes /proc/acpi mounts and masked paths added
// by ocispec.ShapeMicroVM because x86 Firecracker guests boot without ACPI.
func stripMissingFirecrackerMasks(spec *specs.Spec) {
	if spec == nil {
		return
	}
	spec.Mounts = slices.DeleteFunc(spec.Mounts, func(m specs.Mount) bool {
		return m.Destination == "/proc/acpi"
	})
	if spec.Linux != nil {
		spec.Linux.MaskedPaths = slices.DeleteFunc(spec.Linux.MaskedPaths, func(p string) bool {
			return p == "/proc/acpi"
		})
	}
}

func checkResourceEnvelope(ctrs []actorContainer, env guestEnvelope) error {
	guestBytes := int64(env.memMiB) * 1024 * 1024
	guestMillis := int64(env.vcpus) * 1000
	var totalBytes, totalMillis int64

	for _, c := range ctrs {
		mem, millis, err := containerResourceLimits(c, env, guestBytes, guestMillis)
		if err != nil {
			return err
		}
		totalBytes += mem
		totalMillis += millis
	}
	if totalBytes > guestBytes {
		return apierror.InvalidArgument(
			"the actor's containers ask for %d bytes of memory in total but the guest has %d MiB; raise spec.resources.limits.memory or lower the container limits",
			totalBytes, env.memMiB)
	}
	if totalMillis > guestMillis {
		return apierror.InvalidArgument(
			"the actor's containers ask for %dm CPU in total but the guest has %d vCPU; raise spec.resources.limits.cpu or lower the container limits",
			totalMillis, env.vcpus)
	}
	return nil
}

func containerResourceLimits(c actorContainer, env guestEnvelope, guestBytes, guestMillis int64) (int64, int64, error) {
	if c.spec == nil || c.spec.Linux == nil || c.spec.Linux.Resources == nil {
		return 0, 0, nil
	}
	r := c.spec.Linux.Resources
	mem, err := containerMemoryLimit(c.name, r.Memory, env.memMiB, guestBytes)
	if err != nil {
		return 0, 0, err
	}
	millis, err := cpuLimitMillis(c.name, r.CPU)
	if err != nil {
		return 0, 0, err
	}
	if millis > guestMillis {
		return 0, 0, apierror.InvalidArgument(
			"container %q asks for %dm CPU but the guest has %d vCPU; raise spec.resources.limits.cpu or lower the container limits",
			c.name, millis, env.vcpus)
	}
	return mem, millis, nil
}

func containerMemoryLimit(name string, mem *specs.LinuxMemory, guestMiB int, guestBytes int64) (int64, error) {
	if mem == nil || mem.Limit == nil || *mem.Limit <= 0 {
		return 0, nil
	}
	if *mem.Limit > guestBytes {
		return 0, apierror.InvalidArgument(
			"container %q asks for %d bytes of memory but the guest has %d MiB; raise spec.resources.limits.memory or lower the container limits",
			name, *mem.Limit, guestMiB)
	}
	return *mem.Limit, nil
}

func cpuLimitMillis(name string, cpu *specs.LinuxCPU) (int64, error) {
	if cpu == nil || cpu.Quota == nil || *cpu.Quota <= 0 {
		return 0, nil
	}
	period := int64(kata.DefaultCPUPeriodUS)
	if cpu.Period != nil && *cpu.Period > 0 {
		if *cpu.Period > math.MaxInt64 {
			return 0, apierror.InvalidArgument("container %q has a cpu period of %d, which is out of range", name, *cpu.Period)
		}
		period = int64(*cpu.Period)
	}
	quota := *cpu.Quota
	if quota > math.MaxInt64/1000 {
		return 0, apierror.InvalidArgument("container %q has a cpu quota of %d, which is out of range", name, quota)
	}
	return quota * 1000 / period, nil
}
