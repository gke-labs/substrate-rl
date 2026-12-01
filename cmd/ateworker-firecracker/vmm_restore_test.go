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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/child"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/fc"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/ateworker"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"google.golang.org/grpc/codes"
)

func TestBootArgs(t *testing.T) {
	prod := bootArgs(kata.BaseKernelParams, false)
	for _, want := range []string{
		"8250.nr_uarts=0",
		"quiet loglevel=0",
		"pci=off",
		"iommu=off",
		"root=/dev/pmem0p1",
		"rootflags=dax,data=ordered,errors=remount-ro",
		"init=/usr/bin/kata-agent",
		"agent.log=warn",
		kata.BaseKernelParams,
	} {
		if !strings.Contains(prod, want) {
			t.Errorf("prod bootArgs missing %q in %q", want, prod)
		}
	}
	if strings.Contains(prod, "console=ttyS0") {
		t.Errorf("prod bootArgs should not enable console=ttyS0: %q", prod)
	}

	dbg := bootArgs(kata.WithAgentDebug(kata.BaseKernelParams), true)
	if !strings.Contains(dbg, "console=ttyS0") || strings.Contains(dbg, "8250.nr_uarts=0") || strings.Contains(dbg, "agent.log=warn") {
		t.Errorf("unexpected debug bootArgs: %q", dbg)
	}
}

func TestDefaultSerialAndBalloonConfigs(t *testing.T) {
	sc := defaultSerialConfig("actor-1")
	if sc.SerialOutPath != kata.ConsoleLogPath("actor-1") || sc.RateLimiter == nil || sc.RateLimiter.Size != serialRateSizeBytes {
		t.Fatalf("unexpected serial config: %+v", sc)
	}
	bc := defaultBalloonConfig()
	if bc.AmountMiB != 0 || !bc.DeflateOnOOM || !bc.FreePageReporting {
		t.Fatalf("unexpected balloon config: %+v", bc)
	}
}

func TestWriteAndVerifyFCLayout(t *testing.T) {
	dir := t.TempDir()
	want := fcLayout{DriveIDs: []string{"etc", "lower0", "upper"}, PmemIDs: []string{fc.GuestImagePmemID}}
	if err := verifyFCLayout(dir, want); apierror.Code(err) != codes.FailedPrecondition {
		t.Fatalf("missing layout expected FailedPrecondition, got %v", err)
	}
	if err := writeFCLayout(dir, want); err != nil {
		t.Fatal(err)
	}
	if err := verifyFCLayout(dir, want); err != nil {
		t.Fatalf("verifyFCLayout exact match failed: %v", err)
	}
	badDrives := fcLayout{DriveIDs: []string{"etc", "upper"}, PmemIDs: []string{fc.GuestImagePmemID}}
	if err := verifyFCLayout(dir, badDrives); apierror.Code(err) != codes.FailedPrecondition {
		t.Fatalf("mismatched drives expected FailedPrecondition, got %v", err)
	}
	badPmem := fcLayout{DriveIDs: want.DriveIDs, PmemIDs: []string{"other"}}
	if err := verifyFCLayout(dir, badPmem); apierror.Code(err) != codes.FailedPrecondition {
		t.Fatalf("mismatched pmem expected FailedPrecondition, got %v", err)
	}
}

func TestCheckFirecrackerSnapshot(t *testing.T) {
	dir := t.TempDir()
	if err := checkFirecrackerSnapshot(dir); apierror.Code(err) != codes.FailedPrecondition {
		t.Fatalf("empty dir expected FailedPrecondition, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, vmStateFile), []byte("state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkFirecrackerSnapshot(dir); apierror.Code(err) != codes.FailedPrecondition {
		t.Fatalf("missing memory-ranges expected FailedPrecondition, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, memoryRangesFile), []byte("mem"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkFirecrackerSnapshot(dir); err != nil {
		t.Fatalf("valid snapshot failed check: %v", err)
	}
}

func TestSnapshotFirecrackerVMDiffThenFullAndMerge(t *testing.T) {
	const page = 4096
	baseDir := t.TempDir()
	baseMem := make([]byte, 3*page)
	copy(baseMem[0:page], bytes.Repeat([]byte("A"), page))
	copy(baseMem[page:2*page], bytes.Repeat([]byte("B"), page))
	if err := os.WriteFile(filepath.Join(baseDir, memoryRangesFile), baseMem, 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		mu        sync.Mutex
		snapTypes []string
		sockPath  = filepath.Join(t.TempDir(), "fc.sock")
	)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			SnapshotType string `json:"snapshot_type"`
			SnapshotPath string `json:"snapshot_path"`
			MemFilePath  string `json:"mem_file_path"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		snapTypes = append(snapTypes, req.SnapshotType)
		mu.Unlock()
		_ = os.WriteFile(req.SnapshotPath, []byte("vmstate-"+req.SnapshotType), 0o600)
		if req.SnapshotType == "Diff" {
			// Write sparse delta: hole at page 0, explicit zero page at page 1, "C" at page 2.
			f, _ := os.OpenFile(req.MemFilePath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			_ = f.Truncate(3 * page)
			_, _ = f.WriteAt(make([]byte, page), page)
			_, _ = f.WriteAt(bytes.Repeat([]byte("C"), page), 2*page)
			_ = f.Close()
		} else {
			full := make([]byte, 3*page)
			copy(full[0:page], bytes.Repeat([]byte("F"), page))
			_ = os.WriteFile(req.MemFilePath, full, 0o600)
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })

	ra := &runningActor{
		restoreSourceDir:      baseDir,
		preserveRestoreSource: true,
		layout:                fcLayout{DriveIDs: []string{"etc", "upper"}, PmemIDs: []string{fc.GuestImagePmemID}},
	}
	client := fc.NewClient(sockPath)
	ckpt1 := t.TempDir()
	staging := t.TempDir()

	// Attempt 1: Diff + staged CopyExtents + merge preserving base.
	if err := snapshotFirecrackerVM(context.Background(), client, ra, ckpt1, staging); err != nil {
		t.Fatalf("first snapshotFirecrackerVM: %v", err)
	}
	got1, err := os.ReadFile(filepath.Join(ckpt1, memoryRangesFile))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got1[0:page], bytes.Repeat([]byte("A"), page)) ||
		!bytes.Equal(got1[page:2*page], make([]byte, page)) ||
		!bytes.Equal(got1[2*page:3*page], bytes.Repeat([]byte("C"), page)) {
		t.Fatalf("merged diff memory mismatch")
	}
	// Base must remain untouched because preserveRestoreSource=true.
	gotBase, err := os.ReadFile(filepath.Join(baseDir, memoryRangesFile))
	if err != nil || !bytes.Equal(gotBase, baseMem) {
		t.Fatalf("preserveRestoreSource=true mutated base memory")
	}
	if err := verifyFCLayout(ckpt1, ra.layout); err != nil {
		t.Fatalf("layout verification failed: %v", err)
	}

	// Attempt 2 on the same runningActor must switch to Full (dirty bitmap cleared).
	ckpt2 := t.TempDir()
	if err := snapshotFirecrackerVM(context.Background(), client, ra, ckpt2, ""); err != nil {
		t.Fatalf("second snapshotFirecrackerVM: %v", err)
	}
	got2, err := os.ReadFile(filepath.Join(ckpt2, memoryRangesFile))
	if err != nil || !bytes.Equal(got2[0:page], bytes.Repeat([]byte("F"), page)) {
		t.Fatalf("full snapshot memory mismatch")
	}
	if len(snapTypes) != 2 || snapTypes[0] != "Diff" || snapTypes[1] != "Full" {
		t.Fatalf("snapshot types = %v, want [Diff Full]", snapTypes)
	}
}

func TestDialAgentRetryFailsFastOnStopped(t *testing.T) {
	stopped := make(chan struct{})
	close(stopped)
	start := time.Now()
	_, err := dialAgentRetry(context.Background(), filepath.Join(t.TempDir(), "missing.sock"), 5*time.Second, stopped)
	if !errors.Is(err, errGuestStopped) {
		t.Fatalf("expected errGuestStopped, got %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("dialAgentRetry took too long on stopped VM: %v", time.Since(start))
	}
}

type fakeClock struct {
	got time.Time
}

func (f *fakeClock) SetGuestDateTime(_ context.Context, t time.Time) error {
	f.got = t
	return nil
}

func TestSetGuestClock(t *testing.T) {
	before := time.Now()
	fc := &fakeClock{}
	if err := setGuestClock(context.Background(), fc); err != nil {
		t.Fatalf("setGuestClock: %v", err)
	}
	after := time.Now()
	if fc.got.Before(before) || fc.got.After(after) {
		t.Errorf("SetGuestDateTime got %v, want between %v and %v", fc.got, before, after)
	}
}

func TestCheckpointReuseCompleted(t *testing.T) {
	dirs := makeTestActorDirs(t)
	for _, f := range []string{vmStateFile, memoryRangesFile, "durable-dir-data.ext4"} {
		if err := os.WriteFile(filepath.Join(dirs.CheckpointDir, f), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	wantResp := &ateworkerpb.CheckpointWorkloadResponse{
		SnapshotFiles:     []string{vmStateFile, memoryRangesFile, "durable-dir-data.ext4"},
		DataSnapshotFiles: []string{"durable-dir-data.ext4"},
	}
	if err := ateworker.RecordCheckpoint(dirs.CheckpointDir, "boot-1", ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY, wantResp); err != nil {
		t.Fatal(err)
	}
	svc := NewService("pod-1", "firecracker", false, 10, nil, nil, "boot-1", newTestDiskStore(t))
	resp, err := svc.CheckpointWorkload(context.Background(), &ateworkerpb.CheckpointWorkloadRequest{
		Atespace:  "ns",
		ActorName: "a1",
		ActorUid:  "00000000-0000-4000-8000-000000000001",
		ActorDirs: dirs,
		Fidelity:  ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
		Spec:      &ateworkerpb.WorkloadSpec{Containers: []*ateworkerpb.Container{{Name: "main"}}},
	})
	if err != nil {
		t.Fatalf("CheckpointWorkload reuse: %v", err)
	}
	if len(resp.SnapshotFiles) != 3 || len(resp.DataSnapshotFiles) != 1 {
		t.Fatalf("unexpected reused response: %+v", resp)
	}
}

func TestRestoreGuestReadyErrorAndWaitHelpers(t *testing.T) {
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := restoreGuestReadyError(cctx, "step", errors.New("boom")); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled ctx expected context.Canceled, got %v", err)
	}
	if err := restoreGuestReadyError(context.Background(), "step", errGuestStopped); !errors.Is(err, errGuestStopped) {
		t.Errorf("errGuestStopped expected wrap, got %v", err)
	}
	if err := restoreGuestReadyError(context.Background(), "step", errors.New("net err")); apierror.Code(err) != codes.Unavailable {
		t.Errorf("generic error expected Unavailable, got %v", err)
	}

	// waitForVsock succeeds when file exists and fails fast when stopped.
	existing := filepath.Join(t.TempDir(), "vsock.sock")
	if err := os.WriteFile(existing, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := waitForVsock(context.Background(), existing, time.Second, nil); err != nil {
		t.Errorf("waitForVsock existing failed: %v", err)
	}
	stopped := make(chan struct{})
	close(stopped)
	if err := waitForVsock(context.Background(), filepath.Join(t.TempDir(), "missing"), time.Second, stopped); !errors.Is(err, errGuestStopped) {
		t.Errorf("waitForVsock stopped expected errGuestStopped, got %v", err)
	}

	// waitFCAPISocket fails fast when process exits before creating API socket.
	proc, err := child.Start(exec.Command("/bin/sh", "-c", "exit 3"))
	if err != nil {
		t.Fatal(err)
	}
	if err := waitFCAPISocket(context.Background(), proc, filepath.Join(t.TempDir(), "api.sock"), "/tmp/console.log"); err == nil || !strings.Contains(err.Error(), "exited before serving") {
		t.Errorf("waitFCAPISocket exited process: got %v", err)
	}

	// dialAgentAfterRestoreWith surfaces dial error as Unavailable.
	if _, err := dialAgentAfterRestoreWith(context.Background(), nil, []time.Duration{time.Millisecond}, func(context.Context) (*kata.AgentClient, error) {
		return nil, errors.New("dial failed")
	}); apierror.Code(err) != codes.Unavailable {
		t.Errorf("dialAgentAfterRestoreWith dial error expected Unavailable, got %v", err)
	}

	// listFiles returns only regular files.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.bin"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "subdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	files, err := listFiles(dir)
	if err != nil || len(files) != 1 || files[0] != "a.bin" {
		t.Errorf("listFiles = (%v, %v), want [a.bin]", files, err)
	}
}
