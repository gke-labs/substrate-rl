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
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	specs "github.com/opencontainers/runtime-spec/specs-go"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/child"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/third_party/kata/agentpb"
	"go.ate.dev/substrate/internal/actorlog"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/ateworker/cgroup"
	"go.ate.dev/substrate/internal/ateworker/memborrow"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/resources"
	"go.ate.dev/substrate/internal/sizing"
	"go.ate.dev/substrate/internal/workerstats"
	"golang.org/x/sys/unix"
	"google.golang.org/grpc/codes"
)

func TestStripMissingFirecrackerMasks(t *testing.T) {
	spec := &specs.Spec{
		Mounts: []specs.Mount{
			{Destination: "/proc", Type: "proc"},
			{Destination: "/proc/acpi", Type: "tmpfs"},
			{Destination: "/dev", Type: "tmpfs"},
		},
		Linux: &specs.Linux{
			MaskedPaths: []string{"/proc/kcore", "/proc/acpi", "/proc/timer_list"},
		},
	}
	stripMissingFirecrackerMasks(spec)
	if len(spec.Mounts) != 2 || spec.Mounts[0].Destination != "/proc" || spec.Mounts[1].Destination != "/dev" {
		t.Errorf("mounts = %+v", spec.Mounts)
	}
	if !slices.Equal(spec.Linux.MaskedPaths, []string{"/proc/kcore", "/proc/timer_list"}) {
		t.Errorf("masked paths = %v", spec.Linux.MaskedPaths)
	}
}

func TestCheckResourceEnvelope(t *testing.T) {
	mem256 := int64(256 << 20)
	mem600 := int64(600 << 20)
	cpu1000 := int64(100000)
	cpu1500 := int64(150000)
	env := guestEnvelope{memMiB: 512, vcpus: 2}

	mkCtr := func(name string, mem, quota *int64) actorContainer {
		return actorContainer{
			name: name,
			spec: &specs.Spec{
				Linux: &specs.Linux{
					Resources: &specs.LinuxResources{
						Memory: &specs.LinuxMemory{Limit: mem},
						CPU:    &specs.LinuxCPU{Quota: quota},
					},
				},
			},
		}
	}

	if err := checkResourceEnvelope([]actorContainer{mkCtr("a", &mem256, &cpu1000), mkCtr("b", &mem256, &cpu1000)}, env); err != nil {
		t.Fatalf("valid envelope rejected: %v", err)
	}
	if err := checkResourceEnvelope([]actorContainer{{name: "nil"}}, env); err != nil {
		t.Fatalf("nil resources rejected: %v", err)
	}
	if err := checkResourceEnvelope([]actorContainer{mkCtr("a", &mem600, nil)}, env); apierror.Code(err) != codes.InvalidArgument {
		t.Fatalf("single mem overflow expected InvalidArgument, got %v", err)
	}
	mem300 := int64(300 << 20)
	if err := checkResourceEnvelope([]actorContainer{mkCtr("a", &mem300, nil), mkCtr("b", &mem300, nil)}, env); apierror.Code(err) != codes.InvalidArgument {
		t.Fatalf("sum mem overflow expected InvalidArgument, got %v", err)
	}
	cpu2500 := int64(250000)
	if err := checkResourceEnvelope([]actorContainer{mkCtr("a", nil, &cpu2500)}, env); apierror.Code(err) != codes.InvalidArgument {
		t.Fatalf("single cpu overflow expected InvalidArgument, got %v", err)
	}
	if err := checkResourceEnvelope([]actorContainer{mkCtr("a", &mem256, &cpu1500), mkCtr("b", &mem256, &cpu1500)}, env); apierror.Code(err) != codes.InvalidArgument {
		t.Fatalf("sum cpu overflow expected InvalidArgument, got %v", err)
	}

	// cpuLimitMillis custom period and overflow guards.
	period := uint64(50000)
	quota := int64(25000)
	if m, err := cpuLimitMillis("a", &specs.LinuxCPU{Period: &period, Quota: &quota}); err != nil || m != 500 {
		t.Errorf("custom period cpuLimitMillis = (%d, %v), want (500, nil)", m, err)
	}
	hugePeriod := uint64(math.MaxUint64)
	if _, err := cpuLimitMillis("a", &specs.LinuxCPU{Period: &hugePeriod, Quota: &quota}); apierror.Code(err) != codes.InvalidArgument {
		t.Errorf("overflow period expected InvalidArgument, got %v", err)
	}
	hugeQuota := int64(math.MaxInt64)
	if _, err := cpuLimitMillis("a", &specs.LinuxCPU{Quota: &hugeQuota}); apierror.Code(err) != codes.InvalidArgument {
		t.Errorf("overflow quota expected InvalidArgument, got %v", err)
	}
}

func TestSizeGuestVM(t *testing.T) {
	if _, _, err := sizeGuestVM(sizing.SandboxSize{MilliCPU: 0, MemoryBytes: 256 << 20}); err == nil {
		t.Error("expected error for 0 CPU")
	}
	if _, _, err := sizeGuestVM(sizing.SandboxSize{MilliCPU: 1000, MemoryBytes: 64 << 20}); err == nil {
		t.Error("expected error for <128MiB RAM")
	}
	vcpus, memMiB, err := sizeGuestVM(sizing.SandboxSize{MilliCPU: 1500, MemoryBytes: 512 << 20})
	if err != nil || vcpus != 2 || memMiB != 512 {
		t.Fatalf("sizeGuestVM = (%d, %d, %v), want (2, 512, nil)", vcpus, memMiB, err)
	}
}

func TestBuildTapWithOrderAndAddSingleQueueTapValidation(t *testing.T) {
	var order []string
	err := buildTapWith(context.Background(), actorTapName, tapOps{
		inNS: func(ctx context.Context, fn func(context.Context) error) error {
			order = append(order, "inNS")
			return fn(ctx)
		},
		delExisting: func(name string) { order = append(order, "del:"+name) },
		addTap: func(name string, mtu int) error {
			order = append(order, "add:"+name)
			return nil
		},
		configure: func(name string) error {
			order = append(order, "cfg:"+name)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("buildTapWith: %v", err)
	}
	want := []string{"inNS", "del:" + actorTapName, "add:" + actorTapName, "cfg:" + actorTapName}
	if !slices.Equal(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
	if err := addSingleQueueTap(strings.Repeat("a", 16), actorTapMTU); err == nil {
		t.Errorf("addSingleQueueTap accepted name >= IFNAMSIZ")
	}
}

func TestMemoryWatchConfigAndBooking(t *testing.T) {
	if !fcMemoryWatchConfig.IncludeMappedFilePages {
		t.Fatal("fcMemoryWatchConfig must set IncludeMappedFilePages=true for MAP_PRIVATE snapshot restores")
	}
	if got := actorBooking(1<<30, 1<<30); got != (1<<30)+4<<20+8<<20 {
		t.Errorf("actorBooking(1GiB, 1GiB) = %d", got)
	}
	// Overcommit case: request < limit books requested RAM plus fixed overhead and per-GiB overhead of limit.
	if got, want := actorBooking(256<<20, 1<<30), int64(256<<20+4<<20+8<<20); got != want {
		t.Errorf("actorBooking(256MiB, 1GiB) = %d, want %d", got, want)
	}

	// bootParamsFromRequest must preserve both requests (for booking & CPUWeight) and limits (for VM RAM & quota).
	req := &ateworkerpb.RunWorkloadRequest{
		ActorUid:  "00000000-0000-4000-8000-000000000001",
		Atespace:  "ns",
		ActorName: "a1",
		Resources: &ateworkerpb.ResourceRequirements{
			Requests: &ateworkerpb.Resources{CpuMillicores: 500, MemoryBytes: 256 << 20},
			Limits:   &ateworkerpb.Resources{CpuMillicores: 2000, MemoryBytes: 1 << 30},
		},
	}
	p := bootParamsFromRequest(req)
	if p.bookedMemoryBytes != 256<<20 {
		t.Errorf("bookedMemoryBytes = %d, want %d", p.bookedMemoryBytes, int64(256<<20))
	}
	if p.size.MemoryBytes != 1<<30 {
		t.Errorf("size.MemoryBytes = %d, want %d", p.size.MemoryBytes, int64(1<<30))
	}
	if p.size.RequestMilliCPU != 500 || p.size.CPUWeight() <= 0 {
		t.Errorf("size RequestMilliCPU=%d CPUWeight=%d, want RequestMilliCPU=500 and positive CPUWeight", p.size.RequestMilliCPU, p.size.CPUWeight())
	}

	svc := NewService("pod-1", "firecracker", false, 10, nil, nil, "b1", nil)
	svc.throttleMemory = true
	ctx := context.Background()
	wantBase := actorBooking(512<<20, 512<<20)
	if got := svc.leafMemoryHigh(512 << 20); got != wantBase {
		t.Errorf("leafMemoryHigh = %d, want %d", got, wantBase)
	}
	// Tmpfs restore with an explicit memory-ranges file sizes the finite
	// memory.high and shmem booking to actorBooking + file size.
	snapDir := t.TempDir()
	const memRangesSize = int64(256 << 20)
	memRangesFile, err := os.Create(filepath.Join(snapDir, memoryRangesFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := memRangesFile.Truncate(memRangesSize); err != nil {
		t.Fatal(err)
	}
	_ = memRangesFile.Close()

	if gotHigh, gotShmem := svc.restoreMemoryAllowanceForFS(ctx, unix.TMPFS_MAGIC, snapDir, 512<<20); gotHigh != wantBase+memRangesSize || gotShmem != memRangesSize {
		t.Errorf("restoreMemoryAllowanceForFS(tmpfs, with file) = (%d, %d), want (%d, %d)", gotHigh, gotShmem, wantBase+memRangesSize, memRangesSize)
	}
	// Oversized sparse memory-ranges file must be capped at guest RAM size so
	// malformed files cannot starve memborrow or overflow memory.high.
	hugeSnapDir := t.TempDir()
	hugeMemFile, err := os.Create(filepath.Join(hugeSnapDir, memoryRangesFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := hugeMemFile.Truncate(1 << 40); err != nil {
		t.Fatal(err)
	}
	_ = hugeMemFile.Close()
	if gotHigh, gotShmem := svc.restoreMemoryAllowanceForFS(ctx, unix.TMPFS_MAGIC, hugeSnapDir, 512<<20); gotHigh != wantBase+(512<<20) || gotShmem != 512<<20 {
		t.Errorf("restoreMemoryAllowanceForFS(tmpfs, huge sparse file) = (%d, %d), want (%d, %d)", gotHigh, gotShmem, wantBase+(512<<20), int64(512<<20))
	}
	// Missing memory-ranges file falls back to guest RAM size as the shmem upper bound.
	emptyDir := t.TempDir()
	if gotHigh, gotShmem := svc.restoreMemoryAllowanceForFS(ctx, unix.RAMFS_MAGIC, emptyDir, 512<<20); gotHigh != wantBase+(512<<20) || gotShmem != 512<<20 {
		t.Errorf("restoreMemoryAllowanceForFS(ramfs, missing file) = (%d, %d), want (%d, %d)", gotHigh, gotShmem, wantBase+(512<<20), int64(512<<20))
	}
	if gotHigh, gotShmem := svc.restoreMemoryAllowanceForFS(ctx, unix.EXT4_SUPER_MAGIC, snapDir, 512<<20); gotHigh != wantBase || gotShmem != 0 {
		t.Errorf("restoreMemoryAllowanceForFS(ext4) = (%d, %d), want (%d, 0)", gotHigh, gotShmem, wantBase)
	}
	// Nonexistent restoreDir falls back to 1x memory.high with 0 shmem booking.
	if gotHigh, gotShmem := svc.restoreMemoryAllowance(ctx, filepath.Join(snapDir, "missing"), 512<<20); gotHigh != wantBase || gotShmem != 0 {
		t.Errorf("restoreMemoryAllowance(missing dir) = (%d, %d), want (%d, 0)", gotHigh, gotShmem, wantBase)
	}
	// Verify openRestoreActorLeaf wires the restore allowance into cgroup leaf
	// opening and books the tmpfs shmem charge in unbookedMemory.
	var shmStat unix.Statfs_t
	if err := unix.Statfs("/dev/shm", &shmStat); err == nil && int64(shmStat.Type) == unix.TMPFS_MAGIC {
		tmpfsSnap, err := os.MkdirTemp("/dev/shm", "fc-restore-memlimit-*")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(tmpfsSnap)
		f, err := os.Create(filepath.Join(tmpfsSnap, memoryRangesFile))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(memRangesSize); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()

		var gotLeafHigh int64
		const restorePodLimit = int64(2 << 30)
		restoreAttr := resources.ActorAttribution{UID: "00000000-0000-4000-8000-000000000002"}
		if _, _, err := svc.admitActor(restoreAttr, true, 512<<20, 512<<20); err != nil {
			t.Fatal(err)
		}
		restoreParams := bootParamsFromRequest(&ateworkerpb.RunWorkloadRequest{
			ActorUid:  restoreAttr.UID,
			Atespace:  "ns",
			ActorName: "a2",
			Resources: &ateworkerpb.ResourceRequirements{
				Requests: &ateworkerpb.Resources{CpuMillicores: 1000, MemoryBytes: 512 << 20},
				Limits:   &ateworkerpb.Resources{CpuMillicores: 1000, MemoryBytes: 512 << 20},
			},
		})
		// Borrow an amount that fits in unbookedMemory before shmem booking
		// (1,336 MiB) but exceeds it once restoreShmemBytes (256 MiB) is booked
		// (1,080 MiB). borrow.Wait must therefore block until Return runs.
		svc.borrow.PodMemory = func() (int64, int64, error) { return restorePodLimit, 0, nil }
		const loan = int64(1200 << 20)
		if got := svc.borrow.Take(loan); got != loan {
			t.Fatalf("borrow.Take(%d) = %d", loan, got)
		}
		waitCtx, cancelWait := context.WithTimeout(ctx, 20*time.Millisecond)
		_, err = svc.openRestoreActorLeafWith(waitCtx, restoreParams, tmpfsSnap, func(_ string, _, _, _ int64) (*cgroup.ActorLeaf, error) {
			t.Error("openLeaf must not run while borrow.Wait is blocked by tmpfs shmem booking")
			return nil, nil
		})
		cancelWait()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("openRestoreActorLeafWith with tight borrow err = %v, want DeadlineExceeded", err)
		}
		// Canceled Wait must clear restoreShmemBytes.
		if got := svc.unbookedMemory(restorePodLimit); got != restorePodLimit-memoryReservedBytes-wantBase {
			t.Errorf("unbookedMemory after canceled Wait = %d, want %d", got, restorePodLimit-memoryReservedBytes-wantBase)
		}
		// Returning the borrowed balance unblocks openRestoreActorLeafWith.
		go func() {
			time.Sleep(15 * time.Millisecond)
			svc.borrow.Return(loan)
		}()
		_, err = svc.openRestoreActorLeafWith(ctx, restoreParams, tmpfsSnap, func(_ string, _, _, memoryHigh int64) (*cgroup.ActorLeaf, error) {
			gotLeafHigh = memoryHigh
			return nil, nil
		})
		if err != nil {
			t.Fatalf("openRestoreActorLeafWith(tmpfs) err = %v", err)
		}
		if gotLeafHigh != wantBase+memRangesSize {
			t.Errorf("openRestoreActorLeafWith(tmpfs) memoryHigh = %d, want %d", gotLeafHigh, wantBase+memRangesSize)
		}
		wantUnbookedRestore := restorePodLimit - memoryReservedBytes - (wantBase + memRangesSize)
		if got := svc.unbookedMemory(restorePodLimit); got != wantUnbookedRestore {
			t.Errorf("unbookedMemory with tmpfs restore = %d, want %d", got, wantUnbookedRestore)
		}
		// Failed openLeaf must clear restoreShmemBytes.
		if _, err := svc.openRestoreActorLeafWith(ctx, restoreParams, tmpfsSnap, func(_ string, _, _, _ int64) (*cgroup.ActorLeaf, error) {
			return nil, errors.New("cgroup open failed")
		}); err == nil {
			t.Fatal("expected error from failing openLeaf")
		}
		if got := svc.unbookedMemory(restorePodLimit); got != restorePodLimit-memoryReservedBytes-wantBase {
			t.Errorf("unbookedMemory after failed openLeaf = %d, want %d", got, restorePodLimit-memoryReservedBytes-wantBase)
		}
		svc.borrow.PodMemory = nil
		svc.actorsMu.Lock()
		delete(svc.actors, restoreAttr.UID)
		svc.actorsMu.Unlock()
	} else {
		t.Logf("skipping /dev/shm tmpfs openRestoreActorLeafWith assertion: statfs err=%v type=0x%x", err, shmStat.Type)
	}
	var diskStat unix.Statfs_t
	if err := unix.Statfs(snapDir, &diskStat); err == nil && !isInMemoryFS(int64(diskStat.Type)) {
		var gotLeafHigh int64
		restoreAttr := resources.ActorAttribution{UID: "00000000-0000-4000-8000-000000000003"}
		if _, _, err := svc.admitActor(restoreAttr, true, 512<<20, 512<<20); err != nil {
			t.Fatal(err)
		}
		restoreParams := bootParamsFromRequest(&ateworkerpb.RunWorkloadRequest{
			ActorUid:  restoreAttr.UID,
			Atespace:  "ns",
			ActorName: "a3",
			Resources: &ateworkerpb.ResourceRequirements{
				Requests: &ateworkerpb.Resources{CpuMillicores: 1000, MemoryBytes: 512 << 20},
				Limits:   &ateworkerpb.Resources{CpuMillicores: 1000, MemoryBytes: 512 << 20},
			},
		})
		if _, err := svc.openRestoreActorLeafWith(ctx, restoreParams, snapDir, func(_ string, _, _, memoryHigh int64) (*cgroup.ActorLeaf, error) {
			gotLeafHigh = memoryHigh
			return nil, nil
		}); err != nil {
			t.Fatalf("openRestoreActorLeafWith(disk) err = %v", err)
		}
		if gotLeafHigh != wantBase {
			t.Errorf("openRestoreActorLeafWith(disk) memoryHigh = %d, want %d", gotLeafHigh, wantBase)
		}
		const restorePodLimit = int64(2 << 30)
		wantUnbookedDisk := restorePodLimit - memoryReservedBytes - wantBase
		if got := svc.unbookedMemory(restorePodLimit); got != wantUnbookedDisk {
			t.Errorf("unbookedMemory with disk restore = %d, want %d", got, wantUnbookedDisk)
		}
		svc.actorsMu.Lock()
		delete(svc.actors, restoreAttr.UID)
		svc.actorsMu.Unlock()
	} else {
		t.Logf("skipping non-tmpfs openRestoreActorLeafWith assertion: statfs err=%v type=0x%x", err, diskStat.Type)
	}
	svc.throttleMemory = false
	if got := svc.leafMemoryHigh(512 << 20); got != 0 {
		t.Errorf("leafMemoryHigh with throttleMemory=false = %d, want 0", got)
	}
	if gotHigh, gotShmem := svc.restoreMemoryAllowanceForFS(ctx, unix.TMPFS_MAGIC, snapDir, 512<<20); gotHigh != 0 || gotShmem != memRangesSize {
		t.Errorf("restoreMemoryAllowanceForFS(tmpfs, throttleMemory=false) = (%d, %d), want (0, %d)", gotHigh, gotShmem, memRangesSize)
	}
	if gotHigh, gotShmem := svc.restoreMemoryAllowanceForFS(ctx, unix.EXT4_SUPER_MAGIC, snapDir, 512<<20); gotHigh != 0 || gotShmem != 0 {
		t.Errorf("restoreMemoryAllowanceForFS(ext4, throttleMemory=false) = (%d, %d), want (0, 0)", gotHigh, gotShmem)
	}

	// unbookedMemory and CacheBudget must account for request < limit accurately.
	attr := resources.ActorAttribution{UID: req.ActorUid}
	if _, _, err := svc.admitActor(attr, false, p.bookedMemoryBytes, p.size.MemoryBytes); err != nil {
		t.Fatal(err)
	}
	const podLimit = int64(2 << 30)
	wantUnbooked := podLimit - memoryReservedBytes - actorBooking(256<<20, 1<<30)
	if got := svc.unbookedMemory(podLimit); got != wantUnbooked {
		t.Errorf("unbookedMemory = %d, want %d", got, wantUnbooked)
	}
	svc.borrow = &memborrow.Ledger{
		Unbooked: svc.unbookedMemory,
		PodMemory: func() (int64, int64, error) {
			return podLimit, 1500 << 20, nil
		},
	}
	budget, _, gotPodLimit, done := svc.borrow.CacheBudget(600<<20, p.bookedMemoryBytes, snapshotWriteHeadroom)
	defer done()
	if gotPodLimit != podLimit {
		t.Errorf("CacheBudget podLimit = %d, want %d", gotPodLimit, podLimit)
	}
	if budget <= 0 || budget > podLimit-(1500<<20) {
		t.Errorf("CacheBudget budget = %d, expected bounded positive growth within remaining pod memory", budget)
	}
}

func TestValidatePreviewGatesRejectsActorIPv6(t *testing.T) {
	if err := validatePreviewGates(preview.NewForTest(t)); err != nil {
		t.Errorf("default gates rejected: %v", err)
	}
	if err := validatePreviewGates(preview.NewForTest(t, string(preview.GateActorIPv6))); err == nil {
		t.Errorf("GateActorIPv6 accepted, want error")
	}
}

func TestCheckpointPreconditionsBeforeTeardownAndColdFlushed(t *testing.T) {
	svc := NewService("pod-1", "firecracker", false, 10, nil, actorlog.NewActorLogger(io.Discard, false), "b1", nil)
	const actorUID = "00000000-0000-4000-8000-000000000009"
	attr := resources.ActorAttribution{UID: actorUID, Ref: resources.ActorRef{Atespace: "ns", Name: "a1"}}

	stopCalls := 0
	ra := &runningActor{
		apiSocket:   filepath.Join(t.TempDir(), "missing-fc.sock"),
		stopSysInfo: func() { stopCalls++ },
	}
	svc.actorsMu.Lock()
	svc.actors[actorUID] = &hostedActor{
		attribution: attr,
		usage:       workerstats.NewActivation(time.Now(), false),
		vm:          ra,
	}
	svc.actorsMu.Unlock()

	var dPrep, dPause time.Duration
	// 1. VOLUMES precondition failure must not call stopSystemInfo.
	_, _, _, err := svc.preparePausedGuest(context.Background(), &ateworkerpb.CheckpointWorkloadRequest{
		ActorUid: actorUID,
		Fidelity: ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES,
		Spec:     &ateworkerpb.WorkloadSpec{Containers: []*ateworkerpb.Container{{Name: "app"}}},
	}, attr, &dPrep, &dPause, time.Now())
	if apierror.Code(err) != codes.FailedPrecondition {
		t.Fatalf("VOLUMES without volumes err = %v, want FailedPrecondition", err)
	}
	if stopCalls != 0 {
		t.Errorf("stopSystemInfo called %d times on precondition failure, want 0", stopCalls)
	}

	// 2. WaitReady failure must not call stopSystemInfo.
	shortCtx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	_, _, _, err = svc.preparePausedGuest(shortCtx, &ateworkerpb.CheckpointWorkloadRequest{
		ActorUid: actorUID,
		Fidelity: ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
		Spec:     &ateworkerpb.WorkloadSpec{Containers: []*ateworkerpb.Container{{Name: "app"}}},
	}, attr, &dPrep, &dPause, time.Now())
	if err == nil {
		t.Fatal("expected WaitReady error for missing api socket")
	}
	if stopCalls != 0 {
		t.Errorf("stopSystemInfo called %d times on WaitReady failure, want 0", stopCalls)
	}

	// 3. When coldFlushed is already true, cold checkpoint retry must skip flushGuestBeforeColdCheckpoint
	// (succeeding even with guestAgent == nil) and pause cleanly against the Firecracker API socket.
	sockPath := filepath.Join(t.TempDir(), "fc-api.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	paused := false
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && r.URL.Path == "/vm" {
			paused = true
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	ra.apiSocket = sockPath
	ra.coldFlushed = true
	ra.guestAgent = nil
	_, _, _, err = svc.preparePausedGuest(context.Background(), &ateworkerpb.CheckpointWorkloadRequest{
		ActorUid: actorUID,
		Fidelity: ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS,
		Spec:     &ateworkerpb.WorkloadSpec{Containers: []*ateworkerpb.Container{{Name: "app"}}},
	}, attr, &dPrep, &dPause, time.Now())
	if err != nil {
		t.Fatalf("preparePausedGuest retry with coldFlushed=true failed: %v", err)
	}
	if !paused {
		t.Error("expected Pause to be sent on coldFlushed retry")
	}
	if stopCalls != 1 {
		t.Errorf("stopSystemInfo called %d times, want 1", stopCalls)
	}
}

func TestGracefulShutdownDrainsInFlightWithoutCancel(t *testing.T) {
	svc := NewService("pod-1", "firecracker", false, 10, nil, nil, "b1", nil)
	release, err := svc.beginRPC("actor-1", rpcRunWorkload)
	if err != nil {
		t.Fatalf("beginRPC: %v", err)
	}

	done := make(chan struct{})
	go func() {
		svc.gracefulShutdown(context.Background())
		close(done)
	}()

	// Wait until shuttingDown flips, verify new RPCs are rejected while in-flight is still running.
	deadline := time.Now().Add(2 * time.Second)
	for !svc.shuttingDown.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !svc.shuttingDown.Load() {
		t.Fatal("shuttingDown did not become true")
	}
	if _, err := svc.beginRPC("actor-2", rpcRestoreWorkload); apierror.Code(err) != codes.Unavailable {
		t.Fatalf("expected Unavailable while draining, got %v", err)
	}
	select {
	case <-done:
		t.Fatal("gracefulShutdown returned before in-flight RPC finished")
	case <-time.After(30 * time.Millisecond):
	}

	release()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("gracefulShutdown did not finish after in-flight RPC released")
	}
}

type fakeSignaler struct {
	mu      sync.Mutex
	signals []uint32
	waitCh  chan error
}

func (f *fakeSignaler) SignalProcess(_ context.Context, _, _ string, sig uint32) error {
	f.mu.Lock()
	f.signals = append(f.signals, sig)
	f.mu.Unlock()
	if sig == uint32(syscall.SIGKILL) {
		select {
		case f.waitCh <- nil:
		default:
		}
	}
	return nil
}

func (f *fakeSignaler) WaitProcess(ctx context.Context, _, _ string) (int32, error) {
	select {
	case err := <-f.waitCh:
		return 0, err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func TestStopGuestWorkloadEscalatesToSIGKILL(t *testing.T) {
	prev := workloadKillTimeout
	workloadKillTimeout = 500 * time.Millisecond
	t.Cleanup(func() { workloadKillTimeout = prev })

	sig := &fakeSignaler{waitCh: make(chan error, 1)}
	if err := stopGuestWorkload(context.Background(), sig, "actor-1", "ctr-main", time.Now().Add(20*time.Millisecond)); err != nil {
		t.Fatalf("stopGuestWorkload: %v", err)
	}
	want := []uint32{uint32(syscall.SIGTERM), uint32(syscall.SIGKILL)}
	if !slices.Equal(sig.signals, want) {
		t.Errorf("signals = %v, want %v", sig.signals, want)
	}

	// Clean SIGTERM exit does not send SIGKILL.
	cleanSig := &fakeSignaler{waitCh: make(chan error, 1)}
	cleanSig.waitCh <- nil
	if err := stopGuestWorkload(context.Background(), cleanSig, "actor-1", "ctr-main", time.Now().Add(time.Second)); err != nil {
		t.Fatalf("clean stopGuestWorkload: %v", err)
	}
	if !slices.Equal(cleanSig.signals, []uint32{uint32(syscall.SIGTERM)}) {
		t.Errorf("clean signals = %v, want [SIGTERM]", cleanSig.signals)
	}

	// Non-deadline WaitProcess error is returned without SIGKILL.
	errSig := &fakeSignaler{waitCh: make(chan error, 1)}
	errSig.waitCh <- errors.New("rpc broken")
	if err := stopGuestWorkload(context.Background(), errSig, "actor-1", "ctr-main", time.Now().Add(time.Second)); err == nil {
		t.Error("expected WaitProcess error")
	}
}

func TestAdmitActorAndAssetResolution(t *testing.T) {
	svc := NewService("pod-1", "/default/firecracker", false, 1, nil, nil, "b1", nil)
	a1 := resources.ActorAttribution{UID: "00000000-0000-4000-8000-000000000001"}
	a2 := resources.ActorAttribution{UID: "00000000-0000-4000-8000-000000000002"}

	if _, _, err := svc.admitActor(a1, false, 128<<20, 128<<20); err != nil {
		t.Fatalf("admitActor a1: %v", err)
	}
	if _, _, err := svc.admitActor(a2, false, 128<<20, 128<<20); apierror.Code(err) != codes.ResourceExhausted {
		t.Fatalf("admitActor over capacity expected ResourceExhausted, got %v", err)
	}
	if _, _, _, err := svc.resolveAssets(map[string]string{}); err == nil {
		t.Error("resolveAssets missing kernel/image expected error")
	}
	fcBin, k, img, err := svc.resolveAssets(map[string]string{assetKernel: "/k", assetImage: "/i"})
	if err != nil || fcBin != "/default/firecracker" || k != "/k" || img != "/i" {
		t.Errorf("resolveAssets fallback = (%q, %q, %q, %v)", fcBin, k, img, err)
	}
	if got := firstNonEmpty("", "a", "b"); got != "a" {
		t.Errorf("firstNonEmpty = %q", got)
	}
	if got := firstNonEmpty("", ""); got != "" {
		t.Errorf("firstNonEmpty all empty = %q", got)
	}
}

type fakeCrashReporter struct {
	mu      sync.Mutex
	reports []string
	done    chan struct{}
}

func (f *fakeCrashReporter) ReportCrashed(_ context.Context, _ resources.ActorAttribution, msg string) error {
	f.mu.Lock()
	f.reports = append(f.reports, msg)
	f.mu.Unlock()
	select {
	case f.done <- struct{}{}:
	default:
	}
	return nil
}

func TestWatchVMReportsCrash(t *testing.T) {
	svc := NewService("pod-1", "firecracker", false, 10, nil, nil, "b1", nil)
	cr := &fakeCrashReporter{done: make(chan struct{}, 1)}
	svc.crashReporter = cr

	proc, err := child.Start(exec.Command("/bin/sh", "-c", "exit 7"))
	if err != nil {
		t.Fatal(err)
	}
	attr := resources.ActorAttribution{UID: "actor-crash", Ref: resources.ActorRef{Atespace: "ns", Name: "a1"}}
	ra := &runningActor{fcProc: proc}
	svc.actorsMu.Lock()
	svc.actors[attr.UID] = &hostedActor{
		attribution: attr,
		usage:       workerstats.NewActivation(time.Now(), false),
		vm:          ra,
	}
	svc.actorsMu.Unlock()

	dirs := makeTestActorDirs(t)
	go svc.watchVM(attr, dirs, ra)

	select {
	case <-cr.done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for crash report")
	}
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if len(cr.reports) != 1 || !strings.Contains(cr.reports[0], "firecracker exited:") {
		t.Errorf("unexpected crash reports: %v", cr.reports)
	}
}

type fakeStatsReader struct {
	stats map[string]*agentpb.CgroupStats
	err   error
}

func (f *fakeStatsReader) StatsContainer(_ context.Context, cid string) (*agentpb.CgroupStats, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.stats[cid], nil
}

func TestWorkloadStatsSamplingAndErrors(t *testing.T) {
	svc := NewService("pod-1", "firecracker", false, 10, nil, nil, "b1", nil)
	const (
		missingUID = "00000000-0000-4000-8000-000000000099"
		actorUID   = "00000000-0000-4000-8000-000000000001"
		wrongUID   = "00000000-0000-4000-8000-000000000002"
	)

	// Missing actor -> NotFound.
	_, err := svc.GetWorkloadStats(context.Background(), &ateworkerpb.GetWorkloadStatsRequest{ActorUid: missingUID})
	if apierror.Code(err) != codes.NotFound {
		t.Fatalf("expected NotFound, got %v", err)
	}

	attr := resources.ActorAttribution{UID: actorUID, Ref: resources.ActorRef{Atespace: "ns", Name: "a1"}}
	svc.actorsMu.Lock()
	svc.actors[attr.UID] = &hostedActor{
		attribution: attr,
		usage:       workerstats.NewActivation(time.Now(), false),
		guest: &guestStatsTarget{
			actorUID:    attr.UID,
			workloadIDs: []string{"ctr-1", "ctr-2"},
			agent: &fakeStatsReader{stats: map[string]*agentpb.CgroupStats{
				"ctr-1": {
					CpuStats:    &agentpb.CpuStats{CpuUsage: &agentpb.CpuUsage{TotalUsage: 2000}},
					MemoryStats: &agentpb.MemoryStats{Usage: &agentpb.MemoryData{Usage: 1000, MaxUsage: 2000}},
				},
				"ctr-2": {
					CpuStats:    &agentpb.CpuStats{CpuUsage: &agentpb.CpuUsage{TotalUsage: 3000}},
					MemoryStats: &agentpb.MemoryStats{Usage: &agentpb.MemoryData{Usage: 4000, MaxUsage: 5000}},
				},
			}},
		},
	}
	svc.actorsMu.Unlock()

	resp, err := svc.GetWorkloadStats(context.Background(), &ateworkerpb.GetWorkloadStatsRequest{ActorUid: attr.UID})
	if err != nil {
		t.Fatalf("GetWorkloadStats: %v", err)
	}
	if resp.Sample.CpuUsageUsec != 5 || resp.Sample.MemoryCurrentBytes != 5000 || resp.Sample.Source != ateworkerpb.StatsSource_STATS_SOURCE_GUEST_AGENT {
		t.Errorf("unexpected sample: %+v", resp.Sample)
	}

	active, err := svc.GetActiveWorkloadStats(context.Background(), &ateworkerpb.GetActiveWorkloadStatsRequest{})
	if err != nil || len(active.Samples) != 1 || active.Samples[0].ActorUid != attr.UID {
		t.Fatalf("GetActiveWorkloadStats = (%+v, %v)", active, err)
	}

	// Stale guest target returns Internal.
	svc.setGuestStats(attr.UID, &guestStatsTarget{actorUID: wrongUID, workloadIDs: []string{"ctr-1"}, agent: &fakeStatsReader{err: errors.New("unused")}})
	_, err = svc.GetWorkloadStats(context.Background(), &ateworkerpb.GetWorkloadStatsRequest{ActorUid: attr.UID})
	if apierror.Code(err) != codes.Internal {
		t.Fatalf("expected Internal for stale guest target, got %v", err)
	}
}
