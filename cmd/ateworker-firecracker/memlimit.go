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
	"context"
	"log/slog"
	"time"

	"go.ate.dev/substrate/internal/ateattr"
	"go.ate.dev/substrate/internal/ateworker/cgroup"
	"go.ate.dev/substrate/internal/proto/ateletpb"
	"golang.org/x/sys/unix"
)

const (
	snapshotWriteHeadroom = 16 << 20
	snapshotWriteSlots    = 8
	// Baseline Go worker memory reserve plus concurrent snapshot write headroom;
	// per-actor Go/netns/VMM overhead scales via actorOverhead (4 MiB/actor).
	workerBaseReserveBytes = 64 << 20
	memoryReservedBytes    = workerBaseReserveBytes + snapshotWriteSlots*snapshotWriteHeadroom
)

var (
	actorOverhead = &ateletpb.RuntimeOverhead{MemoryBytes: 4 << 20, MemoryBytesPerGib: 8 << 20}
	// Firecracker restores guest RAM via MAP_PRIVATE file mappings, which Linux charges to file_mapped.
	// Using file_mapped rather than full file excludes unmapped buffered page cache from virtio-blk Sync I/O.
	fcMemoryWatchConfig = cgroup.MemoryWatchConfig{IncludeMappedFilePages: true, ExcludeReclaimableSlab: true, SkipStallKill: true}
)

func actorBooking(memoryBytes, limitMemoryBytes int64) int64 {
	const gib = 1 << 30
	if limitMemoryBytes <= 0 {
		limitMemoryBytes = memoryBytes
	}
	perGiB := actorOverhead.GetMemoryBytesPerGib()
	return memoryBytes + actorOverhead.GetMemoryBytes() + limitMemoryBytes/gib*perGiB + limitMemoryBytes%gib*perGiB/gib
}

func (s *AteWorkerService) unbookedMemory(podLimit int64) int64 {
	unbooked := podLimit - memoryReservedBytes
	s.actorsMu.RLock()
	defer s.actorsMu.RUnlock()
	for _, h := range s.actors {
		unbooked -= actorBooking(h.memoryBytes, h.limitMemoryBytes)
	}
	return unbooked
}

func (s *AteWorkerService) leafMemoryHigh(memoryBytes int64) int64 {
	if !s.throttleMemory || memoryBytes <= 0 {
		return 0
	}
	return actorBooking(memoryBytes, memoryBytes)
}

// restoreLeafMemoryHigh returns the cgroup v2 memory.high limit for a restored
// microVM. When restoreDir lives on an in-memory filesystem (tmpfs/ramfs),
// MAP_PRIVATE read+COW faults into sparse memory-ranges double-charge both
// shmem and anon into the actor's leaf cgroup. On swap-less hosts neither is
// reclaimable, so a 1x memory.high permanently livelocks Firecracker inside
// mem_cgroup_handle_over_high; leaving memory.high at max (0) avoids the stall
// while MemoryGuard (anon + file_mapped) and KVM's guest RAM size still enforce
// the limit without double-charging.
func (s *AteWorkerService) restoreLeafMemoryHigh(restoreDir string, memoryBytes int64) int64 {
	if !s.throttleMemory || memoryBytes <= 0 {
		return 0
	}
	var st unix.Statfs_t
	if err := unix.Statfs(restoreDir, &st); err == nil {
		return s.restoreLeafMemoryHighForFS(int64(st.Type), memoryBytes)
	}
	return s.leafMemoryHigh(memoryBytes)
}

func (s *AteWorkerService) restoreLeafMemoryHighForFS(fsType int64, memoryBytes int64) int64 {
	if !s.throttleMemory || memoryBytes <= 0 {
		return 0
	}
	if fsType == unix.TMPFS_MAGIC || fsType == unix.RAMFS_MAGIC {
		return 0
	}
	return s.leafMemoryHigh(memoryBytes)
}

func (s *AteWorkerService) armMemoryGuard(ra *runningActor, memoryBytes int64) {
	ra.memory.SetWatchConfig(fcMemoryWatchConfig)
	ra.memory.Resume(uint64(s.leafMemoryHigh(memoryBytes)))
}

func (s *AteWorkerService) watchMemory(ctx context.Context) {
	ticker := time.NewTicker(cgroup.MemoryGuardInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, h := range s.hostedActors() {
				s.checkMemory(ctx, h)
			}
		}
	}
}

func (s *AteWorkerService) checkMemory(ctx context.Context, h *hostedActor) {
	s.actorsMu.RLock()
	ra := h.vm
	s.actorsMu.RUnlock()
	if ra == nil || ra.stopping.Load() {
		return
	}
	kill, ok := ra.memory.Check(ctx, cgroup.Root, h.attribution.UID)
	if !ok {
		return
	}
	attrs := append(ateattr.ActorLogAttrs(h.attribution),
		slog.Uint64("memoryLimitBytes", kill.Limit),
		slog.Uint64(string(ateattr.StatsMemoryUsageKey), kill.Current))
	slog.LogAttrs(ctx, slog.LevelWarn, "Killing a microVM over its memory limit", attrs...)
	go func() {
		if err := <-kill.Done; err != nil {
			slog.LogAttrs(ctx, slog.LevelError, "Failed to kill a microVM over its memory limit", append(attrs, slog.Any("err", err))...)
		}
	}()
}
