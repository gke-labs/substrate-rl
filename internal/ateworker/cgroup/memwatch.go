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

package cgroup

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// memoryStallWindow is how far back a cgroup's memory stalls are counted,
	// and memoryStallKill the share of it it may spend stalled before it is
	// stuck. Throttling at memory.high counts as a stall. Short, because a
	// throttled cgroup still creeps up, by ~128KiB/s per allocating thread.
	memoryStallWindow = 2 * time.Second
	memoryStallKill   = 0.25
	// memoryStallMinWindow is the least it is watched before it is stuck.
	memoryStallMinWindow = time.Second
	// memoryOvershootMax is the most a cgroup may go over its limit at all, so
	// a few of them can't use up what their parent keeps in reserve.
	memoryOvershootMax = 16 << 20
)

// MemoryWatchConfig configures a MemoryWatch.
type MemoryWatchConfig struct {
	// IncludeMappedFilePages counts memory.stat "file_mapped" (mapped guest RAM,
	// pmem, and mapped shmem) instead of "shmem" so MAP_PRIVATE file-backed guest
	// RAM is accounted while unmapped buffered host page cache from virtio-blk I/O
	// is excluded.
	IncludeMappedFilePages bool
	// ExcludeReclaimableSlab leaves memory.stat "slab_reclaimable" out of
	// "kernel". Buffered virtio-blk I/O grows it alongside the host page cache
	// (page cache tree nodes, buffer heads), and reclaim frees it the same way,
	// so counting it can kill a guest whose RAM is full while it writes to disk.
	ExcludeReclaimableSlab bool
	// SkipStallKill kills only for going over the limit, never for stalling
	// near it. For VMMs whose guest RAM is fixed: a guest that has filled its
	// RAM sits at the limit, and its disk writes stall on reclaiming the
	// VMM's own host page cache, which is not memory the guest can grow.
	SkipStallKill bool
}

// MemoryWatch decides when a cgroup with memory.high at its limit is stuck
// there and should be killed, from how much of the recent past it spent
// stalled on memory. Check it on a timer, one MemoryWatch per cgroup.
type MemoryWatch struct {
	cfg     MemoryWatchConfig
	samples []stallSample
}

// NewMemoryWatch returns a MemoryWatch configured with cfg.
func NewMemoryWatch(cfg MemoryWatchConfig) MemoryWatch {
	return MemoryWatch{cfg: cfg}
}

// Reset clears collected stall samples while preserving configuration.
func (w *MemoryWatch) Reset() {
	w.samples = w.samples[:0]
}

type stallSample struct {
	at    time.Time
	stall uint64 // memory.pressure some total, in microseconds
	high  uint64 // memory.events.local high
}

// Check reports whether the cgroup in dir is stuck at limit, along with its
// memory.current. Page cache aside, it is stuck when within 1/16 of the limit
// while stalled on memory for at least memoryStallKill of the last
// memoryStallWindow and hitting its own memory.high, or when over the limit by
// more than 1/16 of it or memoryOvershootMax at all.
//
// Stalls rather than memory.current over the limit, because reclaim keeps
// pulling a throttled cgroup back under memory.high between allocations, and
// at only a little over it a cgroup stalls about half the time. "some" rather
// than "full", because busy threads alongside a throttled one hide a full
// stall. Its own memory.high events, so stalls from node-wide reclaim don't
// count.
func (w *MemoryWatch) Check(dir string, limit uint64, now time.Time) (bool, uint64, error) {
	current, err := memoryCurrent(dir)
	if err != nil {
		return false, 0, err
	}
	// used is part of current, so it's under the limit too, and the rest of
	// the cgroup's files needn't be read
	if current < limit-limit/16 {
		w.samples = w.samples[:0]
		return false, current, nil
	}
	// page cache aside, e.g. a snapshot write's dirty pages, which reclaim
	// can't drop until they're written back
	used, err := memoryUsedFor(dir, w.cfg)
	if err != nil {
		return false, current, err
	}
	if used > limit+min(limit/16, memoryOvershootMax) {
		return true, current, nil
	}
	if used < limit-limit/16 || w.cfg.SkipStallKill {
		w.samples = w.samples[:0]
		return false, current, nil
	}
	stuck, err := w.recordStallAndEvaluate(dir, now)
	return stuck, current, err
}

func (w *MemoryWatch) recordStallAndEvaluate(dir string, now time.Time) (bool, error) {
	stall, err := memoryStall(dir)
	if err != nil {
		return false, err
	}
	high, err := memoryHighEvents(dir)
	if err != nil {
		return false, err
	}
	w.samples = append(w.samples, stallSample{at: now, stall: stall, high: high})
	// drop what fell out of the window, keeping one sample at or before its start
	for len(w.samples) > 1 && now.Sub(w.samples[1].at) >= memoryStallWindow {
		w.samples = w.samples[1:]
	}
	first := w.samples[0]
	span := now.Sub(first.at)
	if span < memoryStallMinWindow {
		return false, nil
	}
	stalled := time.Duration(stall-first.stall) * time.Microsecond
	return high > first.high && float64(stalled) >= memoryStallKill*float64(span), nil
}

// memoryCurrent reads memory.current. A missing file is an error wrapping
// fs.ErrNotExist.
func memoryCurrent(dir string) (uint64, error) {
	b, err := os.ReadFile(filepath.Join(dir, "memory.current"))
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
}

// memoryUsed is what the cgroup holds besides page cache, from one
// memory.stat read. memory.stat splits charged memory into anon, file, kernel
// and sock, where file is page cache plus shmem (memfd-backed memory such as a
// gVisor sentry's or a microVM guest's), so this is anon + shmem + kernel +
// sock. The kernel only flushes memory.stat past a threshold of updates, so it
// can trail memory.current, and mixing the two could count fresh page cache as
// used.
// https://github.com/torvalds/linux/blob/v7.0/mm/memcontrol.c#L561-L564
func memoryUsed(dir string) (uint64, error) {
	return sumMemoryStat(dir, memoryUsedStats...)
}

func memoryUsedFor(dir string, cfg MemoryWatchConfig) (uint64, error) {
	keys := memoryUsedStats
	if cfg.IncludeMappedFilePages {
		keys = memoryUsedWithMappedFileStats
	}
	if !cfg.ExcludeReclaimableSlab {
		return sumMemoryStat(dir, keys...)
	}
	stats, err := readMemoryStat(dir, append(slices.Clone(keys), "slab_reclaimable")...)
	if err != nil {
		return 0, err
	}
	var sum uint64
	for _, k := range keys {
		sum += stats[k]
	}
	// slab_reclaimable is part of kernel, which memory.stat may report
	// slightly stale, so don't let the difference go below zero
	return sum - min(stats["slab_reclaimable"], stats["kernel"]), nil
}

// memoryUsedStats are the memory.stat keys memoryUsed sums
var memoryUsedStats = []string{"anon", "shmem", "kernel", "sock"}

// memoryUsedWithMappedFileStats includes "file_mapped" (which covers MAP_PRIVATE
// file-backed guest RAM, pmem, and mapped shmem without counting unmapped
// buffered host page cache from virtio-blk Sync I/O).
var memoryUsedWithMappedFileStats = []string{"anon", "file_mapped", "kernel", "sock"}

// sumMemoryStat sums keys from one read of dir's memory.stat, which must have
// anon.
func sumMemoryStat(dir string, keys ...string) (uint64, error) {
	stats, err := readMemoryStat(dir, keys...)
	if err != nil {
		return 0, err
	}
	var sum uint64
	for _, v := range stats {
		sum += v
	}
	return sum, nil
}

// readMemoryStat returns keys from one read of dir's memory.stat, which must
// have anon. Keys the file lacks are left out.
func readMemoryStat(dir string, keys ...string) (map[string]uint64, error) {
	path := filepath.Join(dir, "memory.stat")
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	stats := make(map[string]uint64, len(keys))
	for line := range bytes.Lines(b) {
		f := bytes.Fields(line)
		if len(f) != 2 || !slices.Contains(keys, string(f[0])) {
			continue
		}
		v, err := strconv.ParseUint(string(f[1]), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parsing %s in %q: %w", f[0], path, err)
		}
		stats[string(f[0])] = v
	}
	if _, ok := stats["anon"]; !ok {
		return nil, fmt.Errorf("no anon in %q", path)
	}
	return stats, nil
}

// memoryStall is memory.pressure's some total: microseconds during which at
// least one task in the cgroup was stalled on memory.
func memoryStall(dir string) (uint64, error) {
	path := filepath.Join(dir, "memory.pressure")
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	for line := range bytes.Lines(b) {
		f := bytes.Fields(line)
		if len(f) == 0 || string(f[0]) != "some" {
			continue
		}
		for _, kv := range f[1:] {
			if v, ok := bytes.CutPrefix(kv, []byte("total=")); ok {
				return strconv.ParseUint(string(v), 10, 64)
			}
		}
	}
	return 0, fmt.Errorf("no some line with a total in %q", path)
}

// memoryHighEvents is memory.events.local's high: how many times the cgroup
// itself, not a descendant, was over memory.high and reclaimed.
func memoryHighEvents(dir string) (uint64, error) {
	return keyed(filepath.Join(dir, "memory.events.local"), "high")
}

// keyed reads one key from a flat keyed cgroup file. A key the file lacks is
// an error wrapping fs.ErrNotExist.
func keyed(path, key string) (uint64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	for line := range bytes.Lines(b) {
		f := bytes.Fields(line)
		if len(f) == 2 && string(f[0]) == key {
			return strconv.ParseUint(string(f[1]), 10, 64)
		}
	}
	return 0, fmt.Errorf("no %s in %q: %w", key, path, fs.ErrNotExist)
}
