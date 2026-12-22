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

// Package localstorage computes per-actor local storage budgets and manages
// host-side Linux project quotas for local actor directories.
package localstorage

import (
	"fmt"
	"math"
	"slices"

	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

const (
	// MinVolumeBytes is the smallest per-disk or per-volume local storage limit.
	// It leaves headroom above the minimum ext4 filesystem geometry.
	MinVolumeBytes int64 = 4 << 20

	// MaxVolumeBytes is the largest ext4 image size the Firecracker pure-Go
	// formatter supports (4 KiB blocks, rounded down to whole block groups).
	MaxVolumeBytes int64 = (0xFFFFFFFF &^ (32768 - 1)) * 4096

	blockAlignBytes int64 = 4096
)

// DurableVolume describes one durable-dir volume and its optional size limit.
type DurableVolume struct {
	Name           string
	SizeLimitBytes int64
}

// DiskPlan holds the resolved byte budgets for an actor's writable rootfs upper
// and durable-dir volumes. A zero value means the worker's default applies.
type DiskPlan struct {
	TotalBytes   int64
	UpperBytes   int64
	DurableBytes map[string]int64
}

// DurableVolumesFromContainers returns the sorted, deduplicated durable-dir
// volumes mounted across containers. It errors if two mounts for the same
// volume disagree on size_limit_bytes.
func DurableVolumesFromContainers(containers []*ateworkerpb.Container) ([]DurableVolume, error) {
	byName := make(map[string]int64)
	for _, c := range containers {
		for _, m := range c.GetDurableDirVolumeMounts() {
			name := m.GetName()
			sz := m.GetSizeLimitBytes()
			if prev, ok := byName[name]; ok {
				if prev != sz {
					return nil, fmt.Errorf("durable-dir volume %q has conflicting size limits (%d vs %d)", name, prev, sz)
				}
				continue
			}
			byName[name] = sz
		}
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	slices.Sort(names)
	out := make([]DurableVolume, len(names))
	for i, name := range names {
		out[i] = DurableVolume{Name: name, SizeLimitBytes: byName[name]}
	}
	return out, nil
}

// HasExplicitDurableLimits reports whether any durable-dir volume declares a
// positive size_limit_bytes.
func HasExplicitDurableLimits(durables []DurableVolume) bool {
	return slices.ContainsFunc(durables, func(d DurableVolume) bool {
		return d.SizeLimitBytes > 0
	})
}

// PlanDisks resolves per-disk byte budgets from an actor's total
// ephemeral_storage_bytes limit and its durable-dir volumes.
//
// When totalBytes is 0, UpperBytes is 0 and each durable volume keeps its own
// SizeLimitBytes (0 means worker default).
//
// When totalBytes is positive, explicit durable-dir limits are reserved first,
// and the remaining budget splits equally across the rootfs upper and every
// unsized durable-dir volume (totalBytes / (1 + N) when none declare a limit).
// Each planned size is aligned down to 4 KiB and verified within
// [MinVolumeBytes, MaxVolumeBytes].
func PlanDisks(totalBytes int64, durables []DurableVolume) (DiskPlan, error) {
	if totalBytes < 0 {
		return DiskPlan{}, fmt.Errorf("ephemeral_storage_bytes must not be negative, got %d", totalBytes)
	}
	if totalBytes > 0 && (totalBytes < MinVolumeBytes || totalBytes > MaxVolumeBytes) {
		return DiskPlan{}, fmt.Errorf("ephemeral_storage_bytes %d must be between %d and %d bytes", totalBytes, MinVolumeBytes, MaxVolumeBytes)
	}

	seen := make(map[string]int64, len(durables))
	dedup := make([]DurableVolume, 0, len(durables))
	for _, d := range durables {
		if d.SizeLimitBytes < 0 {
			return DiskPlan{}, fmt.Errorf("durable-dir volume %q size_limit_bytes must not be negative, got %d", d.Name, d.SizeLimitBytes)
		}
		if d.SizeLimitBytes > 0 && (d.SizeLimitBytes < MinVolumeBytes || d.SizeLimitBytes > MaxVolumeBytes) {
			return DiskPlan{}, fmt.Errorf("durable-dir volume %q size_limit_bytes %d must be between %d and %d bytes", d.Name, d.SizeLimitBytes, MinVolumeBytes, MaxVolumeBytes)
		}
		if prev, ok := seen[d.Name]; ok {
			if prev != d.SizeLimitBytes {
				return DiskPlan{}, fmt.Errorf("durable-dir volume %q has conflicting size limits (%d vs %d)", d.Name, prev, d.SizeLimitBytes)
			}
			continue
		}
		seen[d.Name] = d.SizeLimitBytes
		dedup = append(dedup, d)
	}

	plan := DiskPlan{
		TotalBytes:   totalBytes,
		DurableBytes: make(map[string]int64, len(dedup)),
	}
	if totalBytes == 0 {
		for _, d := range dedup {
			plan.DurableBytes[d.Name] = alignDown(d.SizeLimitBytes)
		}
		return plan, nil
	}

	var explicitSum int64
	var unsized []string
	for _, d := range dedup {
		if d.SizeLimitBytes > 0 {
			aligned := alignDown(d.SizeLimitBytes)
			if aligned > math.MaxInt64-explicitSum {
				return DiskPlan{}, fmt.Errorf("durable-dir size_limit_bytes sum overflows int64")
			}
			explicitSum += aligned
			plan.DurableBytes[d.Name] = aligned
		} else {
			unsized = append(unsized, d.Name)
		}
	}

	slots := int64(1 + len(unsized))
	rem := totalBytes - explicitSum
	if rem < slots*MinVolumeBytes {
		return DiskPlan{}, fmt.Errorf(
			"ephemeral_storage_bytes (%d) must leave at least %d bytes for rootfs upper and %d unsized durable-dir volume(s) after %d bytes of explicit durable-dir limits",
			totalBytes, slots*MinVolumeBytes, len(unsized), explicitSum,
		)
	}

	share := alignDown(rem / slots)
	if share < MinVolumeBytes {
		return DiskPlan{}, fmt.Errorf("per-volume storage split %d is below minimum %d bytes", share, MinVolumeBytes)
	}
	for _, name := range unsized {
		plan.DurableBytes[name] = share
	}
	plan.UpperBytes = alignDown(rem - int64(len(unsized))*share)
	if plan.UpperBytes < MinVolumeBytes {
		return DiskPlan{}, fmt.Errorf("rootfs upper storage budget %d is below minimum %d bytes", plan.UpperBytes, MinVolumeBytes)
	}
	return plan, nil
}

func alignDown(n int64) int64 {
	if n <= 0 {
		return 0
	}
	return n &^ (blockAlignBytes - 1)
}
