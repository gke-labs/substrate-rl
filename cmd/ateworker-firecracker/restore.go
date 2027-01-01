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
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/fc"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/ateworker/actornet"
	"go.ate.dev/substrate/internal/ateworker/cgroup"
	"go.ate.dev/substrate/internal/ateworker/phaselog"
	"go.ate.dev/substrate/internal/ateworkervalidation"
	"go.ate.dev/substrate/internal/atunnel"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/resources"
	"go.ate.dev/substrate/internal/wakeupprobe"
)

const reseedTimeout = 60 * time.Second

// Firecracker resets active vsock connections on restore, so early dials can complete CONNECT yet stall on RPC.
// Keep early attempt timeouts short so racing with the async vsock reset does not add 300-1000ms tail stalls.
var vsockResetReseedAttempts = []time.Duration{
	40 * time.Millisecond,
	60 * time.Millisecond,
	100 * time.Millisecond,
	150 * time.Millisecond,
	250 * time.Millisecond,
	500 * time.Millisecond,
	time.Second,
	reseedTimeout,
}

var restoreDialAttemptTimeouts = []time.Duration{
	50 * time.Millisecond,
	80 * time.Millisecond,
	120 * time.Millisecond,
	200 * time.Millisecond,
	agentDialAttemptTimeout,
}

type randomDevReseeder interface {
	ReseedRandomDev(ctx context.Context, data []byte) error
}

type guestClockSetter interface {
	SetGuestDateTime(ctx context.Context, t time.Time) error
}

func reseedGuestCRNG(ctx context.Context, ac randomDevReseeder, timeout time.Duration) error {
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return fmt.Errorf("generating reseed nonce: %w", err)
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return ac.ReseedRandomDev(rctx, nonce)
}

func dialAgentAfterRestore(
	ctx context.Context,
	vsockPath string,
	stopped <-chan struct{},
	attempts []time.Duration,
) (*kata.AgentClient, error) {
	return dialAgentAfterRestoreWith(ctx, stopped, attempts, func(c context.Context) (*kata.AgentClient, error) {
		return dialAgentRetrySchedule(c, vsockPath, 15*time.Second, stopped, restoreDialAttemptTimeouts, 10*time.Millisecond)
	})
}

func dialAgentAfterRestoreWith(
	ctx context.Context,
	stopped <-chan struct{},
	attempts []time.Duration,
	dial func(context.Context) (*kata.AgentClient, error),
) (*kata.AgentClient, error) {
	var lastErr error
	for i, timeout := range attempts {
		ac, err := dial(ctx)
		if err != nil {
			return nil, restoreGuestReadyError(ctx, "dialing kata-agent after resume", err)
		}
		if lastErr = reseedGuestCRNG(ctx, ac, timeout); lastErr == nil {
			if i > 0 {
				slog.InfoContext(ctx, "kata-agent answered reseed on a fresh connection", slog.Int("attempts", i+1))
			}
			return ac, nil
		}
		_ = ac.Close()
		select {
		case <-stopped:
			return nil, restoreGuestReadyError(ctx, "reseeding guest CRNG", fmt.Errorf("%w: %w", errGuestStopped, lastErr))
		default:
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, restoreGuestReadyError(ctx, "reseeding guest CRNG", lastErr)
}

func setGuestClock(ctx context.Context, ac guestClockSetter) error {
	cctx, cancel := context.WithTimeout(ctx, reseedTimeout)
	defer cancel()
	return ac.SetGuestDateTime(cctx, time.Now())
}

func checkFirecrackerSnapshot(restoreDir string) error {
	info, err := os.Lstat(filepath.Join(restoreDir, vmStateFile))
	if err != nil || !info.Mode().IsRegular() {
		return apierror.FailedPrecondition("snapshot in %q is not a Firecracker snapshot (missing %s): %v", restoreDir, vmStateFile, err)
	}
	for _, memName := range []string{memoryRangesFile, memoryRangesCompressedFile} {
		if mi, merr := os.Lstat(filepath.Join(restoreDir, memName)); merr == nil && mi.Mode().IsRegular() {
			return nil
		}
	}
	return apierror.FailedPrecondition("snapshot in %q is not a Firecracker snapshot (missing %s or %s)", restoreDir, memoryRangesFile, memoryRangesCompressedFile)
}

func prepareRestoreMemory(ctx context.Context, actorDirs *ateworkerpb.ActorDirs, restoreDir string, maxLogicalBytes int64) (memBackendPath, decompressedDir string, err error) {
	memDir := restoreMemDir(actorDirs.GetRootDir(), actorDirs.GetCheckpointDir())
	rawPath := filepath.Join(restoreDir, memoryRangesFile)
	if info, serr := os.Lstat(rawPath); serr == nil && info.Mode().IsRegular() {
		if memDir != "" {
			_ = os.RemoveAll(memDir)
		}
		return rawPath, "", nil
	}
	cmemPath := filepath.Join(restoreDir, memoryRangesCompressedFile)
	cinfo, cerr := os.Lstat(cmemPath)
	if cerr != nil {
		return "", "", fmt.Errorf("stat %s: %w", memoryRangesCompressedFile, cerr)
	}
	if !cinfo.Mode().IsRegular() {
		return "", "", fmt.Errorf("%s is not a regular file", memoryRangesCompressedFile)
	}
	if maxLogicalBytes <= 0 {
		return "", "", fmt.Errorf("cannot decompress %s without a positive actor memory limit (got %d)", memoryRangesCompressedFile, maxLogicalBytes)
	}
	if memDir == "" {
		return "", "", fmt.Errorf("cannot resolve restore memory staging dir for compressed snapshot %q", cmemPath)
	}
	if err := os.RemoveAll(memDir); err != nil {
		return "", "", fmt.Errorf("resetting restore memory dir %q: %w", memDir, err)
	}
	if err := os.MkdirAll(memDir, 0o700); err != nil {
		return "", "", fmt.Errorf("creating restore memory dir %q: %w", memDir, err)
	}
	dstPath := filepath.Join(memDir, memoryRangesFile)
	if _, err := fc.DecompressSparseMemory(ctx, cmemPath, dstPath, maxLogicalBytes); err != nil {
		_ = os.RemoveAll(memDir)
		return "", "", fmt.Errorf("decompressing %s: %w", memoryRangesCompressedFile, err)
	}
	return dstPath, memDir, nil
}

func (s *AteWorkerService) RestoreWorkload(
	ctx context.Context,
	req *ateworkerpb.RestoreWorkloadRequest,
) (*ateworkerpb.RestoreWorkloadResponse, error) {
	if err := ateworkervalidation.ValidateRestoreWorkloadRequest(ctx, req); err != nil {
		return nil, err
	}
	epoch, err := s.epoch.Require()
	if err != nil {
		return nil, err
	}
	if err := validateFidelity(req.GetFidelity()); err != nil {
		return nil, err
	}
	if err := validateRuntimeAssetPaths(req.GetActorUid(), req.GetActorDirs(), req.GetRuntimeAssetPaths()); err != nil {
		return nil, err
	}
	if includesMemory(req.GetFidelity()) {
		if err := checkFirecrackerSnapshot(req.GetActorDirs().GetRestoreDir()); err != nil {
			return nil, err
		}
	}
	if !s.locks.Lock(ctx, req.GetActorUid()) {
		return nil, fmt.Errorf("gave up waiting for the actor's lock: %w", ctx.Err())
	}
	defer s.locks.Unlock(req.GetActorUid())

	p := bootParamsFromRequest(req)
	scope := req.GetFidelity()
	tStart := time.Now()
	if err := s.runUnderActivation(ctx, rpcRestoreWorkload, p, includesMemory(scope), "Actor restoring", func(rctx context.Context) error {
		restoreDir := p.actorDirs.GetRestoreDir()
		if scope == ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY {
			return s.restoreMemoryFidelity(rctx, p, scope, restoreDir, req.GetPreserveRestoreDir(), tStart)
		}
		p.from = &restoreSource{dir: restoreDir, fidelity: scope, preserve: req.GetPreserveRestoreDir()}
		if err := s.coldBootActorRetrying(rctx, p); err != nil {
			return err
		}
		phaselog.LogSnapshotPhases(rctx, "Restore timing breakdown", p.attribution(), scope,
			phaselog.RestoreDurationKey, nil, []phaselog.Phase{{Name: phaseTotal, D: time.Since(tStart)}})
		return nil
	}); err != nil {
		return nil, err
	}
	s.actorLogger.EmitLifecycleLog(ctx, "Actor restored", p.attribution())
	return &ateworkerpb.RestoreWorkloadResponse{WorkerEpoch: epoch}, nil
}

func (s *AteWorkerService) restoreMemoryFidelity(
	ctx context.Context,
	p actorBootParams,
	scope ateworkerpb.SnapshotFidelity,
	restoreDir string,
	preserveRestoreDir bool,
	tStart time.Time,
) (retErr error) {
	fcBin, _, image, err := s.resolveAssets(p.assetPaths)
	if err != nil {
		return err
	}
	egress, err := s.prepareEgress(ctx, p.attribution(), p.egressGateway)
	if err != nil {
		return err
	}
	defer func() {
		if retErr != nil {
			s.cleanupFailedActivation(ctx, p.attribution(), p.actorDirs)
		}
	}()

	s.cleanupSandboxState(ctx, p.actorUID)
	if err := os.MkdirAll(kata.VMDir(p.actorUID), 0o700); err != nil {
		return fmt.Errorf("while creating VM dir: %w", err)
	}
	tPrep := time.Now()

	ctrs, err := buildActorContainers(p.actorUID, p.actorDirs, p.containers)
	if err != nil {
		return err
	}
	tBundles := time.Now()

	// FORK-ONLY(substrate-rl): enforce actor ephemeral_storage_bytes on restored disks (substrate#3602).
	disks, err := s.disks.prepareActorDisksWithLimit(ctx, p.actorDirs, p.containers, p.size.EphemeralStorageBytes, &restoreSource{
		dir:      restoreDir,
		fidelity: ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
		preserve: preserveRestoreDir,
	})
	if err != nil {
		return err
	}
	tDisks := time.Now()

	layout := fcLayout{DriveIDs: disks.driveIDs(), PmemIDs: []string{fc.GuestImagePmemID}}
	if err := verifyFCLayout(restoreDir, layout); err != nil {
		return err
	}

	leaf, err := s.openRestoreActorLeaf(ctx, p, restoreDir)
	if err != nil {
		return err
	}
	defer leaf.Close()

	tMemStart := time.Now()
	memBackendPath, restoreMemDirPath, err := prepareRestoreMemory(ctx, p.actorDirs, restoreDir, p.size.MemoryBytes)
	if err != nil {
		return err
	}
	tMem := time.Now()
	var decompressedMemPath string
	if restoreMemDirPath != "" {
		decompressedMemPath = memBackendPath
	}
	jail, err := newJailLaunch(p.assetPaths[assetJailer], p.actorUID, p.actorDirs.GetRootDir(), p.actorDirs.GetCheckpointDir(), rootfsUpperDir(p.actorDirs), p.assetPaths[assetKernel], image, restoreDir, restoreMemDirPath, disks.drivePaths())
	if err != nil {
		return err
	}
	tapUID, tapGID := jail.owner(p.actorUID)
	if err := setupActorTap(ctx, s.sandboxNetNS(p.actorUID), tapUID, tapGID); err != nil {
		return fmt.Errorf("while building restore tap: %w", err)
	}
	tTap := time.Now()

	fcProc, client, apiSocket, err := launchFirecracker(ctx, s.selfExe, fcBin, p.actorUID, s.sandboxNetNS(p.actorUID), leaf.SysProcAttr(), jail)
	if err != nil {
		return fmt.Errorf("while launching firecracker for restore: %w", err)
	}
	defer func() {
		if retErr != nil {
			fcProc.Stop()
		}
	}()
	tLaunch := time.Now()

	vsockPath := kata.VsockSocketPath(p.actorUID)
	tVMRestore, tResume, err := loadAndResumeSnapshot(ctx, client, restoreDir, memBackendPath, vsockPath, image, disks)
	if err != nil {
		return err
	}

	guestAC, syncer, err := s.reconnectAndSyncRestoredGuest(ctx, p, vsockPath, fcProc.Done(), egress)
	if err != nil {
		return err
	}

	tEnd := time.Now()
	dWakeup := tEnd.Sub(tResume)
	dTotal := tEnd.Sub(tStart)
	var dDecompress, dTap time.Duration
	if restoreMemDirPath != "" {
		dDecompress = tMem.Sub(tMemStart)
		dTap = tMemStart.Sub(tDisks) + tTap.Sub(tMem)
	} else {
		dTap = tTap.Sub(tDisks)
	}
	phaselog.LogSnapshotPhases(ctx, "Restore timing breakdown", p.attribution(), scope,
		phaselog.RestoreDurationKey, nil, []phaselog.Phase{
			{Name: phasePrep, D: tPrep.Sub(tStart)},
			{Name: phaseBundles, D: tBundles.Sub(tPrep)},
			{Name: phaseUpperJoin, D: tDisks.Sub(tBundles)},
			{Name: phaseDecompress, D: dDecompress},
			{Name: phaseTap, D: dTap},
			{Name: phaseVMMLaunch, D: tLaunch.Sub(tTap)},
			{Name: phaseVMRestore, D: tVMRestore.Sub(tLaunch)},
			{Name: phaseResume, D: tResume.Sub(tVMRestore)},
			{Name: phaseWakeupProbe, D: dWakeup},
			{Name: phaseTotal, D: dTotal},
		})

	ra := &runningActor{
		snapshotStage:         p.jailSnapshotStage(),
		jailUID:               jailUIDInt(p.actorUID),
		executionUID:          p.executionUID,
		fcProc:                fcProc,
		apiSocket:             apiSocket,
		disks:                 disks,
		layout:                layout,
		memoryBytes:           p.bookedMemoryBytes,
		restoreSourceDir:      restoreDir,
		restoreMemPath:        decompressedMemPath,
		preserveRestoreSource: preserveRestoreDir,
		guestAgent:            guestAC,
		workloadIDs:           workloadIDs(ctrs),
	}
	if err := s.publishRunningActor(ctx, p, ra, ctrs, syncer); err != nil {
		_ = guestAC.Close()
		return err
	}
	return nil
}

func (s *AteWorkerService) openRestoreActorLeaf(ctx context.Context, p actorBootParams, restoreDir string) (*cgroup.ActorLeaf, error) {
	return s.openRestoreActorLeafWith(ctx, p, restoreDir, cgroup.OpenActorLeaf)
}

func (s *AteWorkerService) openRestoreActorLeafWith(
	ctx context.Context,
	p actorBootParams,
	restoreDir string,
	openLeaf func(actorUID string, milliCPU, cpuWeight, memoryHigh int64) (*cgroup.ActorLeaf, error),
) (*cgroup.ActorLeaf, error) {
	memHigh, shmemBytes := s.restoreMemoryAllowance(ctx, restoreDir, p.size.MemoryBytes)
	if shmemBytes > 0 {
		// Book tmpfs shmem before waiting on borrow so concurrent snapshot
		// writeback flushes dirty page cache before Firecracker faults pages in.
		s.setRestoreShmemBytes(p.actorUID, shmemBytes)
		if s.borrow != nil {
			if err := s.borrow.Wait(ctx); err != nil {
				s.setRestoreShmemBytes(p.actorUID, 0)
				return nil, err
			}
		}
	}
	leaf, err := openLeaf(p.actorUID, p.size.MilliCPU, p.size.CPUWeight(), memHigh)
	if err != nil {
		if shmemBytes > 0 {
			s.setRestoreShmemBytes(p.actorUID, 0)
		}
		return nil, err
	}
	return leaf, nil
}

func loadAndResumeSnapshot(
	ctx context.Context,
	client *fc.Client,
	restoreDir, memBackendPath, vsockPath, image string,
	disks *actorDisks,
) (tVMRestore, tResume time.Time, err error) {
	if memBackendPath == "" {
		memBackendPath = filepath.Join(restoreDir, memoryRangesFile)
	}
	// Load memory-ranges via MAP_PRIVATE; do not unlink or FADV_DONTNEED it while the VM runs.
	if err := client.LoadSnapshot(ctx, fc.LoadSnapshotRequest{
		SnapshotPath:     filepath.Join(restoreDir, vmStateFile),
		MemBackend:       fc.MemBackend{BackendType: "File", BackendPath: memBackendPath},
		TrackDirtyPages:  true,
		ResumeVM:         false,
		ClockRealtime:    runtime.GOARCH == "amd64",
		VsockOverride:    &fc.VsockOverride{UdsPath: vsockPath},
		NetworkOverrides: []fc.NetworkOverride{{IfaceID: fc.DefaultIfaceID, HostDevName: actorTapName}},
		DriveOverrides:   disks.driveOverrides(),
		PmemOverrides:    []fc.PmemOverride{{ID: fc.GuestImagePmemID, PathOnHost: image}},
	}); err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("while loading firecracker snapshot: %w", err)
	}
	tVMRestore = time.Now()
	if err := client.Resume(ctx); err != nil {
		return time.Time{}, time.Time{}, restoreGuestReadyError(ctx, "resuming restored guest", err)
	}
	return tVMRestore, time.Now(), nil
}

func (s *AteWorkerService) reconnectAndSyncRestoredGuest(
	ctx context.Context,
	p actorBootParams,
	vsockPath string,
	stopped <-chan struct{},
	egress *atunnel.ActorEgress,
) (*kata.AgentClient, *systemInfoSyncer, error) {
	return s.reconnectAndSyncRestoredGuestWith(
		ctx, p, vsockPath, stopped, egress, s.activateEgress,
		func(pctx context.Context, bp actorBootParams) error {
			return wakeupprobe.WaitAll(pctx, bp.containers, actornet.ActorVethIP, wakeupprobe.DialFunc(s.sandboxDialer(bp.actorUID)))
		},
	)
}

func (s *AteWorkerService) reconnectAndSyncRestoredGuestWith(
	ctx context.Context,
	p actorBootParams,
	vsockPath string,
	stopped <-chan struct{},
	egress *atunnel.ActorEgress,
	activateEgress func(resources.ActorAttribution, *atunnel.ActorEgress) error,
	waitProbe func(context.Context, actorBootParams) error,
) (_ *kata.AgentClient, _ *systemInfoSyncer, retErr error) {
	// Keep strict ordering: CRNG reseed, guest clock step (needed on arm64
	// where ClockRealtime is false), and in-place SystemInfo sync must finish
	// before opening egress or running wakeup probes.
	guestAC, err := dialAgentAfterRestore(ctx, vsockPath, stopped, vsockResetReseedAttempts)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if retErr != nil {
			_ = guestAC.Close()
		}
	}()

	if err := setGuestClock(ctx, guestAC); err != nil {
		return nil, nil, restoreGuestReadyError(ctx, "stepping restored guest clock", err)
	}
	// Restore uses in-place SystemInfo overwrite so pre-snapshot held FDs observe updated files.
	syncer := newOptionalSystemInfoSyncer(p.actorDirs, p.containers, true)
	if syncer != nil {
		if err := syncer.Sync(ctx, guestAC); err != nil {
			return nil, nil, restoreGuestReadyError(ctx, "syncing system-info after restore", err)
		}
	}
	if err := activateEgress(p.attribution(), egress); err != nil {
		return nil, nil, err
	}
	if err := waitProbe(ctx, p); err != nil {
		return nil, nil, fmt.Errorf("while waiting for container wakeup probe: %w", err)
	}
	return guestAC, syncer, nil
}

func restoreGuestReadyError(ctx context.Context, step string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("while %s: %v: %w", step, err, ctx.Err())
	}
	if errors.Is(err, errGuestStopped) {
		return fmt.Errorf("while %s: %w", step, err)
	}
	return apierror.Unavailable("while %s: %w", step, err)
}
