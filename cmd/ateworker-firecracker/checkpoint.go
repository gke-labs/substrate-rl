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
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/fc"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/ateworker"
	"go.ate.dev/substrate/internal/ateworker/cgroup"
	"go.ate.dev/substrate/internal/ateworker/phaselog"
	"go.ate.dev/substrate/internal/ateworkervalidation"
	"go.ate.dev/substrate/internal/imagecache"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/resources"
	"go.ate.dev/substrate/internal/snapshotcache"
	"go.ate.dev/substrate/internal/workerstats"
	"golang.org/x/sync/errgroup"
)

func (s *AteWorkerService) CheckpointWorkload(
	ctx context.Context,
	req *ateworkerpb.CheckpointWorkloadRequest,
) (_ *ateworkerpb.CheckpointWorkloadResponse, err error) {
	if err := ateworkervalidation.ValidateCheckpointWorkloadRequest(ctx, req); err != nil {
		return nil, err
	}
	if err := validateFidelity(req.GetFidelity()); err != nil {
		return nil, err
	}
	if !s.locks.Lock(ctx, req.GetActorUid()) {
		return nil, fmt.Errorf("gave up waiting for the actor's lock: %w", ctx.Err())
	}
	defer s.locks.Unlock(req.GetActorUid())

	if s.lookupActor(req.GetActorUid()) == nil {
		if resp := ateworker.ReuseCheckpoint(req.GetActorDirs().GetCheckpointDir(), s.bootID, req.GetFidelity()); resp != nil {
			slog.InfoContext(ctx, "Reusing completed checkpoint from previous attempt", slog.String("actorUID", req.GetActorUid()))
			return resp, nil
		}
	}

	ctx, cancel := ateworker.CheckpointContext(ctx)
	defer cancel()
	defer s.inFlight.Add(req.GetActorUid(), rpcCheckpointWorkload)()

	tStart := time.Now()
	var dPrep, dPause, dSnapshot, dDurable, dUpper, dTeardown time.Duration
	attr := workerstats.ActorAttributionFromRequest(req)
	scope := req.GetFidelity()
	defer func() {
		phaselog.LogSnapshotPhases(ctx, "Checkpoint timing breakdown", attr, scope,
			phaselog.CheckpointDurationKey, err, []phaselog.Phase{
				{Name: phasePrep, D: dPrep},
				{Name: phasePause, D: dPause},
				{Name: phaseSnapshot, D: dSnapshot},
				{Name: phaseDurableDir, D: dDurable},
				{Name: phaseRootfsUpper, D: dUpper},
				{Name: phaseTeardown, D: dTeardown},
				{Name: phaseTotal, D: time.Since(tStart)},
			})
	}()

	actorUID := req.GetActorUid()
	actorDirs := req.GetActorDirs()

	hosted, ra, client, err := s.preparePausedGuest(ctx, req, attr, &dPrep, &dPause, tStart)
	if err != nil {
		return nil, err
	}

	checkpointDir := actorDirs.GetCheckpointDir()
	if err := resetPrivateDir(checkpointDir, "checkpoint dir"); err != nil {
		return nil, err
	}

	durableFiles, snapshotRelease, err := s.captureCheckpointArtifacts(
		ctx, client, ra, actorUID, checkpointDir, scope, &dSnapshot, &dDurable, &dUpper,
	)
	if err != nil {
		return nil, err
	}
	defer func() {
		if snapshotRelease != nil {
			snapshotRelease()
		}
	}()

	snapshotFiles, err := listFiles(checkpointDir)
	if err != nil {
		return nil, fmt.Errorf("while listing snapshot files: %w", err)
	}

	// Keep memory.high lifted until teardown removes the leaf so the kernel does not evict the new snapshot.
	snapshotRelease = nil
	tTeardown := time.Now()
	if err := s.terminateWorkload(ctx, attr, actorDirs); err != nil {
		slog.WarnContext(ctx, "failed to terminate workload after checkpoint",
			slog.String("actorUID", actorUID), slog.Any("err", err))
	}
	dTeardown = time.Since(tTeardown)
	if ra.jailed() {
		// The upload runs in a sidecar without DAC_OVERRIDE, so it can't read
		// files the jailed VMM owned. The VMM is gone, so hand them back to root.
		if err := reclaimFromJail(checkpointDir); err != nil {
			return nil, fmt.Errorf("while reclaiming jailed snapshot files: %w", err)
		}
	}

	return s.recordCompletedCheckpoint(ctx, attr, hosted, checkpointDir, scope, snapshotFiles, durableFiles), nil
}

func (s *AteWorkerService) preparePausedGuest(
	ctx context.Context,
	req *ateworkerpb.CheckpointWorkloadRequest,
	attr resources.ActorAttribution,
	dPrep, dPause *time.Duration,
	tStart time.Time,
) (*hostedActor, *runningActor, *fc.Client, error) {
	scope := req.GetFidelity()
	ctrs := req.GetSpec().GetContainers()
	if scope == ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES && !hasDurableVolumes(ctrs) && !hasCsiVolumes(ctrs) {
		return nil, nil, nil, apierror.FailedPrecondition("no durable-dir or CSI volumes found for a VOLUMES snapshot")
	}

	actorUID := req.GetActorUid()
	hosted := s.lookupActor(actorUID)
	ra := s.runningVM(actorUID)
	if ra == nil {
		return nil, nil, nil, fmt.Errorf("no micro-VM is running for actor %s", actorUID)
	}
	if err := fc.WaitReady(ctx, ra.apiSocket, 10*time.Second); err != nil {
		return nil, nil, nil, fmt.Errorf("while waiting for Firecracker API socket: %w", err)
	}

	// Only tear down networking and stop live SystemInfo sync once preconditions and
	// API socket readiness succeed, so failed checks never break a live actor.
	if err := s.deactivateTunnel(ctx, attr); err != nil {
		return nil, nil, nil, err
	}
	s.actorLogger.EmitLifecycleLog(ctx, "Actor checkpointing", attr)
	ra.stopSystemInfo()

	if hosted != nil {
		s.readFinal(ctx, hosted)
	}
	// Non-MEMORY checkpoints discard guest RAM, so stop writers and sync ext4 before pausing.
	// Skip on retries once flushed so a retry after Pause does not hang against a paused VM.
	if !includesMemory(scope) && !ra.coldFlushed {
		if ra.guestAgent == nil {
			return nil, nil, nil, fmt.Errorf("no guest agent connection to flush filesystems for actor %s", actorUID)
		}
		if err := flushGuestBeforeColdCheckpoint(ctx, ra.guestAgent, ra.workloadIDs); err != nil {
			return nil, nil, nil, err
		}
		ra.coldFlushed = true
	}

	client := fc.NewClient(ra.apiSocket)
	tPause := time.Now()
	*dPrep = tPause.Sub(tStart)
	pauseErr := client.Pause(ctx)
	*dPause = time.Since(tPause)
	if pauseErr != nil {
		return nil, nil, nil, fmt.Errorf("while pausing guest: %w", pauseErr)
	}
	return hosted, ra, client, nil
}

const coldCheckpointFlushTimeout = 15 * time.Second

type coldCheckpointAgent interface {
	guestContainerRunner
	guestSignaler
	DestroySandbox(ctx context.Context) error
}

// DestroySandbox alone leaves recent ext4 writes in guest page cache, so stop
// workloads and invoke global sync(2) via a 1-shot helper before pausing.
func flushGuestBeforeColdCheckpoint(ctx context.Context, ac coldCheckpointAgent, workloadIDs []string) error {
	fctx, cancel := context.WithTimeout(ctx, coldCheckpointFlushTimeout)
	defer cancel()
	for _, wid := range workloadIDs {
		_ = ac.SignalProcess(fctx, wid, wid, uint32(syscall.SIGKILL))
	}
	for _, wid := range workloadIDs {
		_, _ = ac.WaitProcess(fctx, wid, wid)
		if err := ac.RemoveContainer(fctx, wid, 5); err != nil {
			slog.WarnContext(ctx, "RemoveContainer before cold-fidelity checkpoint failed",
				slog.String("workload", wid), slog.Any("err", err))
		}
	}
	if err := runGuestOverlayHelper(fctx, ac, guestOverlayHelperSpec{
		role:    "sync",
		cid:     nextGuestHelperCID("checkpoint-sync"),
		args:    []string{"/bin/sh", "-euc", "sync"},
		timeout: coldCheckpointFlushTimeout,
	}); err != nil {
		return fmt.Errorf("while flushing guest filesystems before checkpoint: %w", err)
	}
	if err := ac.DestroySandbox(fctx); err != nil {
		slog.WarnContext(ctx, "DestroySandbox before cold-fidelity checkpoint failed", slog.Any("err", err))
	}
	return nil
}

func (s *AteWorkerService) captureCheckpointArtifacts(
	ctx context.Context,
	client *fc.Client,
	ra *runningActor,
	actorUID, checkpointDir string,
	scope ateworkerpb.SnapshotFidelity,
	dSnapshot, dDurable, dUpper *time.Duration,
) ([]string, func(), error) {
	var (
		durableFiles    []string
		snapshotRelease func()
	)
	g, gctx := errgroup.WithContext(ctx)
	if includesMemory(scope) {
		g.Go(func() error {
			t := time.Now()
			release, err := s.snapshotVMState(gctx, client, ra, actorUID, checkpointDir)
			*dSnapshot = time.Since(t)
			snapshotRelease = release
			return err
		})
	}
	g.Go(func() error {
		t := time.Now()
		var err error
		durableFiles, err = ra.disks.capture(gctx, checkpointDir, scope)
		d := time.Since(t)
		if len(ra.disks.durables) > 0 {
			*dDurable = d
		}
		if includesRootfs(scope) {
			*dUpper = d
		}
		return err
	})
	if err := g.Wait(); err != nil {
		if snapshotRelease != nil {
			snapshotRelease()
		}
		return nil, nil, err
	}
	return durableFiles, snapshotRelease, nil
}

func (s *AteWorkerService) recordCompletedCheckpoint(
	ctx context.Context,
	attr resources.ActorAttribution,
	hosted *hostedActor,
	checkpointDir string,
	scope ateworkerpb.SnapshotFidelity,
	snapshotFiles, durableFiles []string,
) *ateworkerpb.CheckpointWorkloadResponse {
	s.actorLogger.EmitLifecycleLog(ctx, "Actor checkpointed", attr)
	s.recordFinalIfEnded(ctx, hosted)
	resp := &ateworkerpb.CheckpointWorkloadResponse{
		SnapshotFiles:     snapshotFiles,
		DataSnapshotFiles: durableFiles,
	}
	if slices.Contains(snapshotFiles, memoryRangesCompressedFile) {
		resp.Capabilities = &ateworkerpb.SnapshotCapabilities{
			Required: []string{capFirecrackerCompressedMemory},
		}
	}
	if err := ateworker.RecordCheckpoint(checkpointDir, s.bootID, scope, resp); err != nil {
		slog.WarnContext(ctx, "Failed to record checkpoint completion marker", slog.String("actorUID", attr.UID), slog.Any("err", err))
	}
	return resp
}

// snapshotVMState writes the paused VM state under borrowed page-cache headroom
// and returns a release func that restores memory.high if the caller keeps the VM alive.
func (s *AteWorkerService) snapshotVMState(
	ctx context.Context,
	client *fc.Client,
	ra *runningActor,
	actorUID, checkpointDir string,
) (func(), error) {
	releaseSlot, err := s.acquireSnapshotSlot(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseSlot()

	borrowed, doneWrite, releaseAll := s.acquireSnapshotMemoryAllowance(ctx, ra, actorUID)
	defer doneWrite()
	snapErr := snapshotFirecrackerVM(ctx, client, ra, checkpointDir, s.snapshotStagingDir, s.compressSnapshots)
	s.writeBackSnapshot(ctx, actorUID, checkpointDir, borrowed)
	if snapErr != nil {
		releaseAll()
		return nil, snapErr
	}
	return releaseAll, nil
}

func (s *AteWorkerService) acquireSnapshotSlot(ctx context.Context) (func(), error) {
	if s.snapshotWrites == nil {
		return func() {}, nil
	}
	select {
	case s.snapshotWrites <- struct{}{}:
		return func() { <-s.snapshotWrites }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("while waiting to snapshot: %w", ctx.Err())
	}
}

func (s *AteWorkerService) acquireSnapshotMemoryAllowance(ctx context.Context, ra *runningActor, actorUID string) (int64, func(), func()) {
	var releases []func()
	if ra != nil {
		limit := ra.memory.Pause()
		releases = append(releases, func() { ra.memory.Resume(limit) })
	}

	var (
		borrowed int64
		budget   int64
		podLimit int64
	)
	doneWrite := func() {}
	current, err := cgroup.ActorLeafMemory(actorUID)
	if err == nil {
		var booked int64
		if ra != nil {
			booked = ra.memoryBytes
		}
		budget, borrowed, podLimit, doneWrite = s.borrow.CacheBudget(current, booked, snapshotWriteHeadroom)
	}
	if r := s.relaxActorLeafMemory(ctx, actorUID, budget, podLimit, err == nil); r != nil {
		releases = append(releases, r)
	}
	return borrowed, doneWrite, func() {
		for _, r := range slices.Backward(releases) {
			r()
		}
	}
}

func (s *AteWorkerService) relaxActorLeafMemory(
	ctx context.Context,
	actorUID string,
	budget, podLimit int64,
	haveCurrent bool,
) func() {
	if haveCurrent && budget == 0 && s.throttleMemory {
		r, err := cgroup.LiftActorLeafMemory(actorUID)
		if err != nil {
			slog.WarnContext(ctx, "Snapshotting under actor memory limit", slog.String("id", actorUID), slog.Any("err", err))
		}
		return r
	}
	if !haveCurrent || budget > 0 {
		if !haveCurrent {
			budget = snapshotWriteHeadroom
		}
		r, err := cgroup.LimitActorLeafGrowth(actorUID, budget, podLimit)
		if err != nil {
			slog.WarnContext(ctx, "Snapshotting without page-cache limit", slog.String("id", actorUID), slog.Any("err", err))
		}
		return r
	}
	return nil
}

func (s *AteWorkerService) writeBackSnapshot(ctx context.Context, actorUID, checkpointDir string, borrowed int64) {
	if s.borrow == nil {
		return
	}
	var written []string
	for _, name := range []string{vmStateFile, memoryRangesFile, memoryRangesCompressedFile, fcLayoutFile} {
		p := filepath.Join(checkpointDir, name)
		if _, err := os.Stat(p); err == nil {
			written = append(written, p)
		}
	}
	if err := snapshotcache.StartWriteback(written, nil, func() { s.borrow.Return(borrowed) }); err != nil {
		s.borrow.Return(borrowed)
		slog.WarnContext(ctx, "Failed to start snapshot writeback", slog.String("id", actorUID), slog.Any("err", err))
	}
}

func listFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		if e.Type().IsRegular() {
			files = append(files, e.Name())
		}
	}
	return files, nil
}

func (s *AteWorkerService) teardownActor(
	ctx context.Context,
	id string,
	actorDirs *ateworkerpb.ActorDirs,
	ra *runningActor,
) error {
	s.setGuestStats(id, nil)
	if ra != nil {
		ra.stopping.Store(true)
		ra.stopSystemInfo()
		s.actorsMu.Lock()
		agent := ra.guestAgent
		ra.guestAgent = nil
		s.actorsMu.Unlock()
		if agent != nil {
			_ = agent.Close()
		}
		if ra.fcProc != nil {
			ra.fcProc.Stop()
		}
	}
	s.cleanupSandboxState(ctx, id)
	if err := os.RemoveAll(rootfsUpperDir(actorDirs)); err != nil {
		slog.WarnContext(ctx, "Failed to remove rootfs upper dir", slog.String("actorUID", id), slog.Any("err", err))
	}
	if stageDir := snapshotStageDir(actorDirs.GetRootDir(), actorDirs.GetCheckpointDir()); stageDir != "" {
		if err := os.RemoveAll(stageDir); err != nil {
			slog.WarnContext(ctx, "Failed to remove snapshot stage dir", slog.String("actorUID", id), slog.Any("err", err))
		}
	}
	if memDir := restoreMemDir(actorDirs.GetRootDir(), actorDirs.GetCheckpointDir()); memDir != "" {
		if err := os.RemoveAll(memDir); err != nil {
			slog.WarnContext(ctx, "Failed to remove restore memory dir", slog.String("actorUID", id), slog.Any("err", err))
		}
	}
	if err := imagecache.UnmountAllUnder(actorDirs.GetOciBundleDir()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("while unmounting bundle rootfs overlays: %w", err)
	}
	return nil
}

func (s *AteWorkerService) TerminateWorkload(
	ctx context.Context,
	req *ateworkerpb.TerminateWorkloadRequest,
) (*ateworkerpb.TerminateWorkloadResponse, error) {
	if err := ateworkervalidation.ValidateTerminateWorkloadRequest(ctx, req); err != nil {
		return nil, err
	}
	if !s.locks.Lock(ctx, req.GetActorUid()) {
		return nil, fmt.Errorf("gave up waiting for the actor's lock: %w", ctx.Err())
	}
	defer s.locks.Unlock(req.GetActorUid())

	attribution := workerstats.ActorAttributionFromRequest(req)
	hosted := s.lookupActor(attribution.UID)
	if hosted != nil {
		s.readFinal(ctx, hosted)
	}
	err := s.terminateWorkload(ctx, attribution, req.GetActorDirs())
	s.recordFinalIfEnded(ctx, hosted)
	if err != nil {
		return nil, fmt.Errorf("failed to terminate workload: %w", err)
	}
	s.actorLogger.EmitLifecycleLog(ctx, "Actor terminated", attribution)
	return &ateworkerpb.TerminateWorkloadResponse{}, nil
}

func (s *AteWorkerService) endPreviousActivation(
	ctx context.Context,
	actorUID string,
	actorDirs *ateworkerpb.ActorDirs,
) error {
	old := s.lookupActor(actorUID)
	if ra := s.runningVM(actorUID); ra != nil {
		if old != nil {
			s.readFinal(ctx, old)
		}
		if err := s.teardownActor(ctx, actorUID, actorDirs, ra); err != nil {
			return fmt.Errorf("while stopping the actor's previous micro-VM: %w", err)
		}
	}
	if old != nil {
		s.recordFinal(ctx, old)
	}
	return nil
}

func (s *AteWorkerService) terminateWorkload(
	ctx context.Context,
	actor resources.ActorAttribution,
	actorDirs *ateworkerpb.ActorDirs,
) error {
	var errs []error
	if err := s.deactivateTunnel(ctx, actor); err != nil {
		errs = append(errs, fmt.Errorf("while deactivating actor networking: %w", err))
	}
	actorUID := actor.UID
	if err := s.teardownActor(ctx, actorUID, actorDirs, s.runningVM(actorUID)); err != nil {
		errs = append(errs, fmt.Errorf("while tearing down actor: %w", err))
	}
	if err := s.unhostActor(ctx, actorUID); err != nil {
		errs = append(errs, fmt.Errorf("while cleaning up actor network: %w", err))
	}
	return errors.Join(errs...)
}
