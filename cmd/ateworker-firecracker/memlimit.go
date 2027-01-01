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
	"os"
	"path/filepath"
	"time"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/fc"
	"go.ate.dev/substrate/internal/ateattr"
	"go.ate.dev/substrate/internal/ateworker/cgroup"
	"go.ate.dev/substrate/internal/proto/ateletpb"
	"golang.org/x/sys/unix"
)

const (
	snapshotWriteHeadroom = 16 << 20
	snapshotWriteSlots    = 8
	// When compression is enabled, cap concurrent compressed writes to 2 and
	// budget 96 MiB/op for compressed writes (78-90 MiB/op HeapInuse was measured
	// on 1 GiB incompressible data before switching to the 3-buffer reusable pool;
	// 2x128 MiB incompressible writes + 4 restores measured ~140 MiB HeapInuse delta)
	// plus 96 MiB for up to 4 concurrent decompressions on top of the 64 MiB worker
	// base (352 MiB budgeted reserve, not a hard RSS guarantee).
	compressedSnapshotWriteSlots    = 2
	compressedSnapshotWriteHeadroom = 96 << 20
	compressedDecompressHeadroom    = 96 << 20
	// Baseline Go worker memory reserve plus concurrent snapshot write headroom;
	// per-actor Go/netns/VMM overhead scales via actorOverhead (4 MiB/actor).
	workerBaseReserveBytes        = 64 << 20
	memoryReservedBytes           = workerBaseReserveBytes + snapshotWriteSlots*snapshotWriteHeadroom
	compressedMemoryReservedBytes = workerBaseReserveBytes + compressedSnapshotWriteSlots*compressedSnapshotWriteHeadroom + compressedDecompressHeadroom
)

func workerMemoryReservedBytes(codec fc.CompressCodec) int64 {
	if codec != fc.CodecNone {
		return compressedMemoryReservedBytes
	}
	return memoryReservedBytes
}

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
	unbooked := podLimit - workerMemoryReservedBytes(s.compressSnapshots)
	s.actorsMu.RLock()
	defer s.actorsMu.RUnlock()
	for _, h := range s.actors {
		unbooked -= actorBooking(h.memoryBytes, h.limitMemoryBytes) + h.restoreShmemBytes
	}
	return unbooked
}

func (s *AteWorkerService) leafMemoryHigh(memoryBytes int64) int64 {
	if !s.throttleMemory || memoryBytes <= 0 {
		return 0
	}
	return actorBooking(memoryBytes, memoryBytes)
}

func isInMemoryFS(fsType int64) bool {
	return fsType == unix.TMPFS_MAGIC || fsType == unix.RAMFS_MAGIC
}

// restoreMemoryAllowance returns the finite cgroup v2 memory.high limit and
// the upper bound on non-reclaimable tmpfs/ramfs shmem charge for a restored
// microVM.
//
// When restoreDir lives on an in-memory filesystem (tmpfs/ramfs), MAP_PRIVATE
// read+COW faults into sparse memory-ranges charge both shmem (bounded by the
// memory-ranges file size) and anon (bounded by guest RAM) into the actor's
// leaf cgroup. On swap-less hosts neither is reclaimable, so a 1x memory.high
// permanently livelocks Firecracker inside mem_cgroup_handle_over_high.
// MemoryGuard (anon + file_mapped + kernel + sock) and KVM's guest RAM size
// bound anon + file_mapped but do not bound the shmem charge, so we keep a
// finite memory.high of actorBooking + shmemUpperBound and book
// shmemUpperBound in unbookedMemory.
func (s *AteWorkerService) restoreMemoryAllowance(ctx context.Context, restoreDir string, memoryBytes int64) (memHigh, shmemBytes int64) {
	var st unix.Statfs_t
	if err := unix.Statfs(restoreDir, &st); err != nil {
		slog.WarnContext(ctx, "Failed to statfs restore directory; falling back to 1x leaf memory.high",
			slog.String("restoreDir", restoreDir), slog.Any("err", err))
		return s.leafMemoryHigh(memoryBytes), 0
	}
	return s.restoreMemoryAllowanceForFS(ctx, int64(st.Type), restoreDir, memoryBytes)
}

func (s *AteWorkerService) restoreMemoryAllowanceForFS(ctx context.Context, fsType int64, restoreDir string, memoryBytes int64) (memHigh, shmemBytes int64) {
	base := s.leafMemoryHigh(memoryBytes)
	if !isInMemoryFS(fsType) {
		return base, 0
	}
	shmemBytes = restoreMemoryRangesSize(ctx, restoreDir, memoryBytes)
	if base == 0 {
		return 0, shmemBytes
	}
	return base + shmemBytes, shmemBytes
}

func restoreMemoryRangesSize(ctx context.Context, restoreDir string, fallbackBytes int64) int64 {
	if fallbackBytes <= 0 {
		return 0
	}
	if restoreDir != "" {
		memPath := filepath.Join(restoreDir, memoryRangesFile)
		fi, err := os.Lstat(memPath)
		if err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			return min(fi.Size(), fallbackBytes)
		}
		cmemPath := filepath.Join(restoreDir, memoryRangesCompressedFile)
		logicalSize, cerr := fc.ReadCompressedLogicalSize(cmemPath)
		if cerr == nil && logicalSize > 0 {
			return min(logicalSize, fallbackBytes)
		}
		if err == nil {
			slog.WarnContext(ctx, "Restore memory-ranges is non-regular or empty; using guest RAM size for shmem allowance",
				slog.String("path", memPath), slog.String("mode", fi.Mode().String()), slog.Int64("size", fi.Size()))
		} else {
			slog.WarnContext(ctx, "Failed to read restore memory-ranges or compressed snapshot header; using guest RAM size for shmem allowance",
				slog.String("memPath", memPath), slog.Any("memErr", err),
				slog.String("cmemPath", cmemPath), slog.Any("cmemErr", cerr))
		}
	}
	return fallbackBytes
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
