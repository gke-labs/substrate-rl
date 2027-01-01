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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync/atomic"
	"syscall"
	"time"

	specs "github.com/opencontainers/runtime-spec/specs-go"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/child"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/fc"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/ateworker/cgroup"
	"go.ate.dev/substrate/internal/netns"
	"golang.org/x/sys/unix"
)

const (
	vmStateFile                = "fc-vmstate"
	memoryRangesFile           = "memory-ranges"
	memoryRangesCompressedFile = "memory-ranges.cmem"
	fcLayoutFile               = "fc-layout.json"

	serialRateSizeBytes  = 65536
	serialRateRefillMS   = 1000
	serialRateBurstBytes = 65536
)

type actorContainer struct {
	name   string
	id     string
	bundle string
	spec   *specs.Spec
}

type fcLayout struct {
	DriveIDs []string `json:"drive_ids"`
	PmemIDs  []string `json:"pmem_ids"`
}

type runningActor struct {
	executionUID          string
	fcProc                *child.Process
	apiSocket             string
	disks                 *actorDisks
	layout                fcLayout
	stopping              atomic.Bool
	memoryBytes           int64
	memory                cgroup.MemoryGuard
	restoreSourceDir      string
	restoreMemPath        string
	preserveRestoreSource bool
	snapshotted           bool
	coldFlushed           bool
	guestAgent            *kata.AgentClient
	workloadIDs           []string
	stopSysInfo           func()
	// snapshotStage and jailUID are set when the VMM is jailed: it writes
	// snapshots into snapshotStage, owned by jailUID.
	snapshotStage string
	jailUID       int
}

func (ra *runningActor) stopSystemInfo() {
	if ra != nil && ra.stopSysInfo != nil {
		ra.stopSysInfo()
	}
}

func bootArgs(kernelParams string, debug bool) string {
	var args string
	if debug {
		args = "console=ttyS0 "
	} else {
		args = "8250.nr_uarts=0 quiet loglevel=0 "
	}
	args += "reboot=k panic=1 pci=off iommu=off nomodules swiotlb=noforce " +
		"i8042.noaux i8042.nomux i8042.nopnp i8042.dumbkbd no_timer_check " +
		"clocksource=kvm-clock " +
		"root=/dev/pmem0p1 rootflags=dax,data=ordered,errors=remount-ro ro rootfstype=ext4 " +
		"init=/usr/bin/kata-agent"
	if kernelParams != "" {
		args += " " + kernelParams
	}
	if !debug {
		args += " agent.log=warn"
	}
	return args
}

func defaultSerialConfig(actorUID string) *fc.SerialConfig {
	return &fc.SerialConfig{
		SerialOutPath: kata.ConsoleLogPath(actorUID),
		RateLimiter: &fc.TokenBucket{
			Size:         serialRateSizeBytes,
			RefillTime:   serialRateRefillMS,
			OneTimeBurst: serialRateBurstBytes,
		},
	}
}

func defaultBalloonConfig() *fc.BalloonConfig {
	return &fc.BalloonConfig{
		AmountMiB:         0,
		DeflateOnOOM:      true,
		FreePageReporting: true,
	}
}

func writeFCLayout(dir string, l fcLayout) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, fcLayoutFile), b, 0o600)
}

func verifyFCLayout(snapshotDir string, want fcLayout) error {
	b, err := os.ReadFile(filepath.Join(snapshotDir, fcLayoutFile))
	if err != nil {
		return apierror.FailedPrecondition("firecracker snapshot has no %s: %v", fcLayoutFile, err)
	}
	var got fcLayout
	if err := json.Unmarshal(b, &got); err != nil {
		return fmt.Errorf("parsing %s: %w", fcLayoutFile, err)
	}
	if !slices.Equal(got.DriveIDs, want.DriveIDs) || !slices.Equal(got.PmemIDs, want.PmemIDs) {
		return apierror.FailedPrecondition("firecracker snapshot layout %+v does not match actor layout %+v", got, want)
	}
	return nil
}

func launchFirecracker(
	ctx context.Context,
	selfExe, fcBinary, actorUID string,
	actorNetNS netns.Handle,
	procAttr *syscall.SysProcAttr,
	jail *jailLaunch,
) (*child.Process, *fc.Client, string, error) {
	vmDir := kata.VMDir(actorUID)
	if err := os.MkdirAll(vmDir, 0o700); err != nil {
		return nil, nil, "", fmt.Errorf("creating VM dir: %w", err)
	}
	apiSocket := filepath.Join(vmDir, "fc-api.sock")
	// Firecracker leaves API and vsock sockets behind on exit; clear any stale ones before launch.
	for _, p := range []string{apiSocket, kata.VsockSocketPath(actorUID)} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, nil, "", err
		}
	}
	// Keep actorUID in argv (--id and --api-sock) so sandboxkill tests match the VMM process.
	args := []string{"--api-sock", apiSocket, "--id", actorUID, "--level", "Warning"}
	var cmd *exec.Cmd
	var cleanup func()
	var err error
	if jail != nil {
		if err := prepareJail(fcBinary, actorUID, jail.uid, jail.spec); err != nil {
			return nil, nil, "", fmt.Errorf("preparing jail: %w", err)
		}
		cmd, cleanup, err = commandInJail(jail.jailer, fcBinary, actorUID, jail.uid, args, actorNetNS, procAttr)
	} else {
		cmd, cleanup, err = fc.CommandInNetNS(selfExe, fcBinary, args, actorNetNS, procAttr)
	}
	if err != nil {
		return nil, nil, "", err
	}
	defer cleanup()

	cmd.Stdout = slogWriter{ctx}
	cmd.Stderr = slogWriter{ctx}
	proc, err := child.Start(cmd)
	if err != nil {
		return nil, nil, "", fmt.Errorf("starting firecracker: %w", err)
	}
	if err := waitFCAPISocket(ctx, proc, apiSocket, kata.ConsoleLogPath(actorUID)); err != nil {
		return nil, nil, "", err
	}
	return proc, fc.NewClient(apiSocket), apiSocket, nil
}

func waitFCAPISocket(ctx context.Context, proc *child.Process, apiSocket, consoleLog string) error {
	readyCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-proc.Done():
			cancel()
		case <-readyCtx.Done():
		}
	}()
	if err := fc.WaitReady(readyCtx, apiSocket, 30*time.Second); err != nil {
		select {
		case <-proc.Done():
			return fmt.Errorf("firecracker exited before serving its API socket: %s (see %s)", proc.Exit(), consoleLog)
		default:
		}
		proc.Stop()
		return err
	}
	return nil
}

// snapshotFirecrackerVM writes a Diff snapshot on the first attempt and switches to Full on retries
// because Firecracker clears its dirty-page bitmap on every /snapshot/create call.
func snapshotFirecrackerVM(ctx context.Context, client *fc.Client, ra *runningActor, checkpointDir, stagingDir string, compressCodec fc.CompressCodec) error {
	if ra != nil && ra.snapshotStage != "" {
		stagingDir = ra.snapshotStage
	}
	stage, cleanup, err := resolveSnapshotStage(checkpointDir, stagingDir)
	if err != nil {
		return err
	}
	defer cleanup()
	if ra != nil && ra.snapshotStage != "" {
		if err := os.Chown(stage, ra.jailUID, jailGID); err != nil {
			return fmt.Errorf("giving the snapshot stage to the jail: %w", err)
		}
	}

	full, take := chooseSnapshotFn(client, ra)
	if err := take(ctx, filepath.Join(stage, vmStateFile), filepath.Join(stage, memoryRangesFile)); err != nil {
		return fmt.Errorf("while snapshotting guest: %w", err)
	}

	merge := ra != nil && ra.restoreSourceDir != "" && !full
	if err := finalizeSnapshotFiles(ctx, stage, checkpointDir, full, merge, compressCodec != fc.CodecNone); err != nil {
		return err
	}
	if err := finishSnapshotMetadata(ctx, ra, checkpointDir, merge); err != nil {
		return err
	}
	if compressCodec != fc.CodecNone {
		if err := compressSnapshotMemory(ctx, checkpointDir, compressCodec, !full && !merge); err != nil {
			return err
		}
	}
	return nil
}

func compressSnapshotMemory(ctx context.Context, checkpointDir string, codec fc.CompressCodec, sparsifyOnFallback bool) error {
	rawPath := filepath.Join(checkpointDir, memoryRangesFile)
	cmemPath := filepath.Join(checkpointDir, memoryRangesCompressedFile)
	if _, err := fc.CompressSparseMemory(ctx, rawPath, cmemPath, codec); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Source read and invalid-extent errors indicate a damaged or unreadable
		// memory-ranges file; surface them instead of silently falling back.
		if errors.Is(err, fc.ErrSourceRead) {
			return fmt.Errorf("compressing %s: %w", memoryRangesFile, err)
		}
		// Never report success if the raw memory-ranges file is absent or non-regular.
		if fi, serr := os.Lstat(rawPath); serr != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("compressing %s: %w", memoryRangesFile, err)
		}
		// Remove any stale .cmem so only the complete uncompressed memory-ranges remains.
		if rerr := os.Remove(cmemPath); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			return fmt.Errorf("compressing %s (%w); also failed to remove stale %s: %w", memoryRangesFile, err, memoryRangesCompressedFile, rerr)
		}
		if sparsifyOnFallback {
			if serr := sparsifyInPlace(ctx, rawPath); serr != nil {
				return fmt.Errorf("sparsifying uncompressed %s after compression fallback: %w", memoryRangesFile, serr)
			}
		}
		slog.WarnContext(ctx, "Snapshot memory compression failed; keeping uncompressed memory-ranges",
			slog.String("path", rawPath), slog.String("codec", codec.String()), slog.Any("err", err))
		return nil
	}
	if err := os.Remove(rawPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("removing uncompressed %s: %w", memoryRangesFile, err)
	}
	return nil
}

func finishSnapshotMetadata(ctx context.Context, ra *runningActor, checkpointDir string, merge bool) error {
	if ra == nil {
		return nil
	}
	if merge {
		if err := mergeSnapshotDelta(ctx, ra.restoreSourceDir, ra.restoreMemPath, checkpointDir, ra.preserveRestoreSource); err != nil {
			return err
		}
	}
	return writeFCLayout(checkpointDir, ra.layout)
}

func resolveSnapshotStage(checkpointDir, stagingDir string) (string, func(), error) {
	if stagingDir == "" {
		return checkpointDir, func() {}, nil
	}
	stage, err := os.MkdirTemp(stagingDir, "fc-snapshot-")
	if err != nil {
		return "", nil, fmt.Errorf("creating snapshot staging dir: %w", err)
	}
	return stage, func() { _ = os.RemoveAll(stage) }, nil
}

func chooseSnapshotFn(client *fc.Client, ra *runningActor) (bool, func(context.Context, string, string) error) {
	full := false
	if ra != nil {
		full = ra.snapshotted
		ra.snapshotted = true
	}
	if full {
		return true, client.SnapshotFull
	}
	return false, client.SnapshotDiff
}

func finalizeSnapshotFiles(ctx context.Context, stage, checkpointDir string, full, merge, willCompress bool) error {
	if stage != checkpointDir {
		moved, err := tryMoveSnapshotFiles(stage, checkpointDir)
		if err != nil {
			return err
		}
		if !moved {
			copyMem := fc.CopySparseFile
			if merge {
				// CopyExtents preserves explicit zeroed pages in a Diff delta so they overwrite non-zero base pages.
				copyMem = fc.CopyExtents
			}
			if err := fc.CopySparseFile(ctx, filepath.Join(stage, vmStateFile), filepath.Join(checkpointDir, vmStateFile)); err != nil {
				return fmt.Errorf("copying staged %s: %w", vmStateFile, err)
			}
			if err := copyMem(ctx, filepath.Join(stage, memoryRangesFile), filepath.Join(checkpointDir, memoryRangesFile)); err != nil {
				return fmt.Errorf("copying staged %s: %w", memoryRangesFile, err)
			}
			return nil
		}
	}
	// Keep sparsifyInPlace on full snapshots (SnapshotFull retries) to release
	// all-zero tmpfs pages before compression; for non-full non-merge snapshots
	// that will be compressed, CompressSparseMemory skips all-zero pages on the fly.
	if full || (!willCompress && !merge) {
		return sparsifyInPlace(ctx, filepath.Join(checkpointDir, memoryRangesFile))
	}
	return nil
}

func checkRegularSnapshotFile(path, name string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("stat staged %s: %w", name, err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("staged %s is not a regular file (mode %s)", name, fi.Mode())
	}
	return nil
}

// tryMoveSnapshotFiles renames staged snapshot files into checkpointDir when both
// live on the same filesystem, avoiding a full-file copy on tmpfs. Because stage
// is jail-writable, each entry is verified to be a regular file via os.Lstat
// after moving into root-owned checkpointDir (or before returning on EXDEV for
// the copy fallback) so a compromised VMM cannot smuggle symlinks or FIFOs.
// Returns (false, nil) on EXDEV so callers fall back to sparse/extent copying.
func tryMoveSnapshotFiles(stage, checkpointDir string) (bool, error) {
	srcState, dstState := filepath.Join(stage, vmStateFile), filepath.Join(checkpointDir, vmStateFile)
	srcMem, dstMem := filepath.Join(stage, memoryRangesFile), filepath.Join(checkpointDir, memoryRangesFile)
	rollbackState := func() {
		if err := os.Rename(dstState, srcState); err != nil {
			_ = os.RemoveAll(dstState)
		}
	}
	if err := os.Rename(srcState, dstState); err != nil {
		if errors.Is(err, unix.EXDEV) {
			if err := checkRegularSnapshotFile(srcState, vmStateFile); err != nil {
				return false, err
			}
			if err := checkRegularSnapshotFile(srcMem, memoryRangesFile); err != nil {
				return false, err
			}
			return false, nil
		}
		return false, fmt.Errorf("moving staged %s: %w", vmStateFile, err)
	}
	if err := checkRegularSnapshotFile(dstState, vmStateFile); err != nil {
		_ = os.RemoveAll(dstState)
		return false, err
	}
	if err := os.Rename(srcMem, dstMem); err != nil {
		if errors.Is(err, unix.EXDEV) {
			rollbackState()
			if err := checkRegularSnapshotFile(srcState, vmStateFile); err != nil {
				return false, err
			}
			if err := checkRegularSnapshotFile(srcMem, memoryRangesFile); err != nil {
				return false, err
			}
			return false, nil
		}
		rollbackState()
		return false, fmt.Errorf("moving staged %s: %w", memoryRangesFile, err)
	}
	if err := checkRegularSnapshotFile(dstMem, memoryRangesFile); err != nil {
		_ = os.RemoveAll(dstMem)
		rollbackState()
		return false, err
	}
	return true, nil
}

func sparsifyInPlace(ctx context.Context, path string) error {
	err := fc.PunchZeroPages(ctx, path)
	if err == nil {
		return nil
	}
	if !errors.Is(err, unix.EOPNOTSUPP) && !errors.Is(err, unix.ENOSYS) {
		return err
	}
	tmp := path + ".sparse.tmp"
	_ = os.Remove(tmp)
	if err := fc.CopySparseFile(ctx, path, tmp); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func mergeSnapshotDelta(ctx context.Context, restoreSourceDir, restoreMemPath, checkpointDir string, preserveSource bool) error {
	delta := filepath.Join(checkpointDir, memoryRangesFile)
	if restoreMemPath != "" {
		// restoreMemPath is always a per-actor private decompressed copy (never shared
		// with restoreSourceDir), so merge directly in place without doubling tmpfs.
		return fc.MergeDeltaIntoBase(ctx, restoreMemPath, delta)
	}
	base := filepath.Join(restoreSourceDir, memoryRangesFile)
	if preserveSource {
		return fc.MergeSparseOverlay(ctx, base, delta, delta)
	}
	return fc.MergeDeltaIntoBase(ctx, base, delta)
}

type slogWriter struct{ ctx context.Context }

func (w slogWriter) Write(p []byte) (int, error) {
	slog.InfoContext(w.ctx, "firecracker", slog.String("out", string(p)))
	return len(p), nil
}
