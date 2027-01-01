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
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/containerd/ttrpc"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/child"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/fc"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/third_party/kata/agentpb"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/ateworker"
	"go.ate.dev/substrate/internal/atunnel"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/resources"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/emptypb"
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
	if err := snapshotFirecrackerVM(context.Background(), client, ra, ckpt1, staging, fc.CodecNone); err != nil {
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
	if err := snapshotFirecrackerVM(context.Background(), client, ra, ckpt2, "", fc.CodecNone); err != nil {
		t.Fatalf("second snapshotFirecrackerVM: %v", err)
	}
	got2, err := os.ReadFile(filepath.Join(ckpt2, memoryRangesFile))
	if err != nil || !bytes.Equal(got2[0:page], bytes.Repeat([]byte("F"), page)) {
		t.Fatalf("full snapshot memory mismatch")
	}
	if len(snapTypes) != 2 || snapTypes[0] != "Diff" || snapTypes[1] != "Full" {
		t.Fatalf("snapshot types = %v, want [Diff Full]", snapTypes)
	}

	// Attempt 3 with CodecZstd exercises Full snapshot compression end-to-end.
	ckpt3 := t.TempDir()
	if err := snapshotFirecrackerVM(context.Background(), client, ra, ckpt3, "", fc.CodecZstd); err != nil {
		t.Fatalf("third snapshotFirecrackerVM(CodecZstd): %v", err)
	}
	if _, err := os.Stat(filepath.Join(ckpt3, memoryRangesFile)); !os.IsNotExist(err) {
		t.Fatalf("expected uncompressed %s to be removed after compression, stat err=%v", memoryRangesFile, err)
	}
	out3 := filepath.Join(t.TempDir(), "out3.raw")
	if _, err := fc.DecompressSparseMemory(context.Background(), filepath.Join(ckpt3, memoryRangesCompressedFile), out3, 0); err != nil {
		t.Fatalf("DecompressSparseMemory(ckpt3): %v", err)
	}
	got3, err := os.ReadFile(out3)
	if err != nil || !bytes.Equal(got3[0:page], bytes.Repeat([]byte("F"), page)) {
		t.Fatalf("compressed full snapshot memory mismatch: err=%v", err)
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

func TestConfigureAndDialColdVMStopsProcOnError(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "fc.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"fault_message":"bad config"}`, http.StatusBadRequest)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })

	proc, err := child.Start(exec.Command("sleep", "60"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(proc.Stop)

	svc := NewService("pod-1", "firecracker", false, 10, nil, nil, "b1", nil)
	disks := &actorDisks{etc: "/tmp/etc", upper: "/tmp/upper"}
	if _, err := svc.configureAndDialColdVM(context.Background(), "actor-1", proc, fc.NewClient(sock), "/k", "/img", 1, 128, nil, disks); err == nil {
		t.Fatal("expected ConfigureAndStart error")
	}
	if !proc.Stopped() {
		t.Error("expected fcProc.Stop() on ConfigureAndStart error")
	}
	select {
	case <-proc.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("child process was not reaped after Stop")
	}
}

type testVsockListener struct {
	addr      net.Addr
	conns     chan net.Conn
	closed    chan struct{}
	closeOnce sync.Once
}

func (l *testVsockListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *testVsockListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}

func (l *testVsockListener) Addr() net.Addr { return l.addr }

func TestReconnectAndSyncRestoredGuestClosesAgentOnError(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "clh.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := ttrpc.NewServer()
	if err != nil {
		t.Fatal(err)
	}
	srv.Register("grpc.AgentService", map[string]ttrpc.Method{
		"ReseedRandomDev": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.ReseedRandomDevRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			return &emptypb.Empty{}, nil
		},
		"SetGuestDateTime": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.SetGuestDateTimeRequest
			_ = unmarshal(&req)
			return nil, errors.New("clock rejected")
		},
	})
	tln := &testVsockListener{addr: ln.Addr(), conns: make(chan net.Conn, 4), closed: make(chan struct{})}
	go func() { _ = srv.Serve(context.Background(), tln) }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				br := bufio.NewReader(conn)
				if _, err := br.ReadString('\n'); err != nil {
					_ = conn.Close()
					return
				}
				_, _ = fmt.Fprintf(conn, "OK 10000\n")
				tln.conns <- conn
			}(c)
		}
	}()
	t.Cleanup(func() { _ = ln.Close(); _ = srv.Close(); _ = tln.Close() })

	svc := NewService("pod-1", "firecracker", false, 10, nil, nil, "b1", nil)
	_, _, err = svc.reconnectAndSyncRestoredGuest(context.Background(), actorBootParams{actorUID: "actor-1"}, sock, nil, nil)
	if apierror.Code(err) != codes.Unavailable || !strings.Contains(err.Error(), "clock rejected") {
		t.Fatalf("expected Unavailable wrapping clock error (no nil deref), got %v", err)
	}
}

func startFakeRestoreAgentServer(t *testing.T, methods map[string]ttrpc.Method) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "fc-vsock.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := ttrpc.NewServer()
	if err != nil {
		t.Fatal(err)
	}
	srv.Register("grpc.AgentService", methods)
	tln := &testVsockListener{addr: ln.Addr(), conns: make(chan net.Conn, 8), closed: make(chan struct{})}
	go func() { _ = srv.Serve(context.Background(), tln) }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				br := bufio.NewReader(conn)
				if _, err := br.ReadString('\n'); err != nil {
					_ = conn.Close()
					return
				}
				_, _ = fmt.Fprintf(conn, "OK 10000\n")
				tln.conns <- conn
			}(c)
		}
	}()
	t.Cleanup(func() { _ = ln.Close(); _ = srv.Close(); _ = tln.Close() })
	return sock
}

func TestReconnectAndSyncRestoredGuestOrdering(t *testing.T) {
	var (
		reseedCalls atomic.Int32
		reseedDone  atomic.Bool
		clockDone   atomic.Bool
		egressDone  atomic.Bool
		probeRan    atomic.Bool
		mu          sync.Mutex
		order       []string
	)
	record := func(ev string) {
		mu.Lock()
		order = append(order, ev)
		mu.Unlock()
	}

	sock := startFakeRestoreAgentServer(t, map[string]ttrpc.Method{
		"ReseedRandomDev": func(rctx context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.ReseedRandomDevRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			if reseedCalls.Add(1) <= 2 {
				<-rctx.Done()
				return nil, rctx.Err()
			}
			if reseedDone.CompareAndSwap(false, true) {
				record("reseed")
			}
			return &emptypb.Empty{}, nil
		},
		"SetGuestDateTime": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.SetGuestDateTimeRequest
			_ = unmarshal(&req)
			clockDone.Store(true)
			record("clock")
			return &emptypb.Empty{}, nil
		},
	})

	svc := NewService("pod-1", "firecracker", false, 10, nil, nil, "b1", nil)
	activateEgress := func(_ resources.ActorAttribution, _ *atunnel.ActorEgress) error {
		if !reseedDone.Load() {
			t.Errorf("activateEgress ran before ReseedRandomDev returned")
		}
		if !clockDone.Load() {
			t.Errorf("activateEgress ran before SetGuestDateTime returned")
		}
		egressDone.Store(true)
		record("egress")
		return nil
	}
	waitProbe := func(_ context.Context, _ actorBootParams) error {
		if !reseedDone.Load() || !clockDone.Load() || !egressDone.Load() {
			t.Errorf("waitProbe ran before reseed/clock/egress finished")
		}
		probeRan.Store(true)
		record("probe")
		return nil
	}

	ac, _, err := svc.reconnectAndSyncRestoredGuestWith(context.Background(), actorBootParams{actorUID: "actor-1"}, sock, nil, nil, activateEgress, waitProbe)
	if err != nil {
		t.Fatalf("reconnectAndSyncRestoredGuestWith: %v", err)
	}
	defer func() { _ = ac.Close() }()

	if !probeRan.Load() {
		t.Fatal("expected waitProbe to run")
	}
	wantOrder := []string{"reseed", "clock", "egress", "probe"}
	mu.Lock()
	gotOrder := slices.Clone(order)
	mu.Unlock()
	if !slices.Equal(gotOrder, wantOrder) {
		t.Fatalf("event order = %v, want %v", gotOrder, wantOrder)
	}
}

func TestReconnectAndSyncRestoredGuestErrors(t *testing.T) {
	noopEgress := func(_ resources.ActorAttribution, _ *atunnel.ActorEgress) error { return nil }

	t.Run("probe_error", func(t *testing.T) {
		sock := startFakeRestoreAgentServer(t, map[string]ttrpc.Method{
			"ReseedRandomDev": func(_ context.Context, unmarshal func(any) error) (any, error) {
				var req agentpb.ReseedRandomDevRequest
				_ = unmarshal(&req)
				return &emptypb.Empty{}, nil
			},
			"SetGuestDateTime": func(_ context.Context, unmarshal func(any) error) (any, error) {
				var req agentpb.SetGuestDateTimeRequest
				_ = unmarshal(&req)
				return &emptypb.Empty{}, nil
			},
		})
		svc := NewService("pod-1", "firecracker", false, 10, nil, nil, "b1", nil)
		waitProbe := func(_ context.Context, _ actorBootParams) error {
			return errors.New("probe refused")
		}
		_, _, err := svc.reconnectAndSyncRestoredGuestWith(context.Background(), actorBootParams{actorUID: "actor-1"}, sock, nil, nil, noopEgress, waitProbe)
		if err == nil || !strings.Contains(err.Error(), "while waiting for container wakeup probe") || !strings.Contains(err.Error(), "probe refused") {
			t.Fatalf("expected wrapped wakeup probe error, got %v", err)
		}
	})

	t.Run("clock_error_skips_egress_and_probe", func(t *testing.T) {
		sock := startFakeRestoreAgentServer(t, map[string]ttrpc.Method{
			"ReseedRandomDev": func(_ context.Context, unmarshal func(any) error) (any, error) {
				var req agentpb.ReseedRandomDevRequest
				_ = unmarshal(&req)
				return &emptypb.Empty{}, nil
			},
			"SetGuestDateTime": func(_ context.Context, unmarshal func(any) error) (any, error) {
				var req agentpb.SetGuestDateTimeRequest
				_ = unmarshal(&req)
				return nil, errors.New("clock rejected")
			},
		})
		var egressCalled, probeCalled atomic.Bool
		svc := NewService("pod-1", "firecracker", false, 10, nil, nil, "b1", nil)
		_, _, err := svc.reconnectAndSyncRestoredGuestWith(
			context.Background(), actorBootParams{actorUID: "actor-1"}, sock, nil, nil,
			func(_ resources.ActorAttribution, _ *atunnel.ActorEgress) error { egressCalled.Store(true); return nil },
			func(_ context.Context, _ actorBootParams) error { probeCalled.Store(true); return nil },
		)
		if apierror.Code(err) != codes.Unavailable || !strings.Contains(err.Error(), "clock rejected") {
			t.Fatalf("expected Unavailable wrapping clock rejected, got %v", err)
		}
		if egressCalled.Load() {
			t.Error("activateEgress must not run when SetGuestDateTime fails")
		}
		if probeCalled.Load() {
			t.Error("waitProbe must not run when SetGuestDateTime fails")
		}
	})

	t.Run("reseed_error_skips_egress_and_probe", func(t *testing.T) {
		sock := startFakeRestoreAgentServer(t, map[string]ttrpc.Method{
			"ReseedRandomDev": func(_ context.Context, _ func(any) error) (any, error) {
				return nil, errors.New("reseed broken")
			},
		})
		var egressCalled, probeCalled atomic.Bool
		svc := NewService("pod-1", "firecracker", false, 10, nil, nil, "b1", nil)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, _, err := svc.reconnectAndSyncRestoredGuestWith(
			ctx, actorBootParams{actorUID: "actor-1"}, sock, nil, nil,
			func(_ resources.ActorAttribution, _ *atunnel.ActorEgress) error { egressCalled.Store(true); return nil },
			func(_ context.Context, _ actorBootParams) error { probeCalled.Store(true); return nil },
		)
		if err == nil {
			t.Fatal("expected error when ReseedRandomDev fails")
		}
		if egressCalled.Load() {
			t.Error("activateEgress must not run when ReseedRandomDev fails")
		}
		if probeCalled.Load() {
			t.Error("waitProbe must not run when ReseedRandomDev fails")
		}
	})
}

func TestDialAgentRetryScheduleAttemptTimeouts(t *testing.T) {
	if len(restoreDialAttemptTimeouts) < 2 {
		t.Fatalf("expected multi-step restoreDialAttemptTimeouts, got %v", restoreDialAttemptTimeouts)
	}
	for i := 1; i < len(restoreDialAttemptTimeouts); i++ {
		if restoreDialAttemptTimeouts[i] < restoreDialAttemptTimeouts[i-1] {
			t.Errorf("restoreDialAttemptTimeouts not monotonic at %d: %v", i, restoreDialAttemptTimeouts)
		}
	}

	// Second-scale budgets keep the test immune to CI scheduling jitter while
	// still completing in milliseconds because the fake dial returns immediately.
	schedule := []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second}
	var gotBudgets []time.Duration
	wantClient := &kata.AgentClient{}
	ac, err := dialAgentRetryScheduleWith(
		context.Background(),
		"/tmp/fake.sock",
		30*time.Second,
		nil,
		schedule,
		2*time.Millisecond,
		func(dctx context.Context) (*kata.AgentClient, error) {
			dl, ok := dctx.Deadline()
			if !ok {
				t.Fatal("expected per-attempt deadline on dial context")
			}
			gotBudgets = append(gotBudgets, time.Until(dl))
			if len(gotBudgets) < 5 {
				return nil, errors.New("transient dial error")
			}
			return wantClient, nil
		},
	)
	if err != nil {
		t.Fatalf("dialAgentRetryScheduleWith: %v", err)
	}
	if ac != wantClient {
		t.Fatalf("unexpected client returned")
	}
	if len(gotBudgets) != 5 {
		t.Fatalf("attempts = %d, want 5", len(gotBudgets))
	}
	// Each attempt's budget should match its scheduled duration (clamped at the last entry).
	wantSchedule := []time.Duration{schedule[0], schedule[1], schedule[2], schedule[2], schedule[2]}
	for i, want := range wantSchedule {
		if gotBudgets[i] <= want/2 || gotBudgets[i] > want+200*time.Millisecond {
			t.Errorf("attempt %d budget = %v, want ~%v", i, gotBudgets[i], want)
		}
	}

	// Stopped channel fails fast without retrying.
	stopped := make(chan struct{})
	close(stopped)
	calls := 0
	_, err = dialAgentRetryScheduleWith(context.Background(), "/tmp/fake.sock", time.Second, stopped, schedule, time.Millisecond,
		func(context.Context) (*kata.AgentClient, error) {
			calls++
			return nil, nil
		})
	if !errors.Is(err, errGuestStopped) || calls != 0 {
		t.Fatalf("expected immediate errGuestStopped with 0 calls, got err=%v calls=%d", err, calls)
	}
}

type fakeColdCheckpointAgent struct {
	mu         sync.Mutex
	calls      []string
	lastHelper *agentpb.CreateContainerRequest
	syncStatus int32
	syncStderr []byte
	destroyed  bool
}

func (f *fakeColdCheckpointAgent) SignalProcess(_ context.Context, cid, _ string, sig uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("Signal:%s:%d", cid, sig))
	return nil
}

func (f *fakeColdCheckpointAgent) WaitProcess(_ context.Context, cid, _ string) (int32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "Wait:"+cid)
	if strings.HasPrefix(cid, "checkpoint-sync-") {
		return f.syncStatus, nil
	}
	return 0, nil
}

func (f *fakeColdCheckpointAgent) RemoveContainer(_ context.Context, cid string, _ uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "Remove:"+cid)
	return nil
}

func (f *fakeColdCheckpointAgent) CreateContainer(_ context.Context, req *agentpb.CreateContainerRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "Create:"+req.ContainerId)
	f.lastHelper = req
	return nil
}

func (f *fakeColdCheckpointAgent) CloseStdin(_ context.Context, cid, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "CloseStdin:"+cid)
	return nil
}

func (f *fakeColdCheckpointAgent) StartContainer(_ context.Context, cid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "Start:"+cid)
	return nil
}

func (f *fakeColdCheckpointAgent) ReadStderr(_ context.Context, _, _ string, _ uint32) ([]byte, error) {
	return f.syncStderr, nil
}

func (f *fakeColdCheckpointAgent) DestroySandbox(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "DestroySandbox")
	f.destroyed = true
	return nil
}

func TestFlushGuestBeforeColdCheckpoint(t *testing.T) {
	ac := &fakeColdCheckpointAgent{}
	if err := flushGuestBeforeColdCheckpoint(context.Background(), ac, []string{"ctr-app", "ctr-sidecar"}); err != nil {
		t.Fatalf("flushGuestBeforeColdCheckpoint: %v", err)
	}
	if ac.lastHelper == nil {
		t.Fatal("expected sync helper container to run")
	}
	cid := ac.lastHelper.ContainerId
	if !strings.HasPrefix(cid, "checkpoint-sync-") {
		t.Errorf("unexpected sync helper cid %q", cid)
	}
	if ac.lastHelper.OCI.Process.Capabilities == nil {
		t.Error("sync helper Capabilities must be non-nil")
	}
	if !slices.Equal(ac.lastHelper.OCI.Process.Args, []string{"/bin/sh", "-euc", "sync"}) {
		t.Errorf("sync helper args = %v", ac.lastHelper.OCI.Process.Args)
	}
	if slices.Contains(ac.lastHelper.Storages[0].Options, "volatile") {
		t.Errorf("sync helper overlayfs must not use volatile: %v", ac.lastHelper.Storages[0].Options)
	}
	for _, m := range ac.lastHelper.OCI.Mounts {
		if m.Destination == "/mnt" {
			t.Errorf("sync helper should not bind-mount /mnt")
		}
	}
	wantCalls := []string{
		fmt.Sprintf("Signal:ctr-app:%d", syscall.SIGKILL),
		fmt.Sprintf("Signal:ctr-sidecar:%d", syscall.SIGKILL),
		"Wait:ctr-app", "Remove:ctr-app",
		"Wait:ctr-sidecar", "Remove:ctr-sidecar",
		"Create:" + cid, "CloseStdin:" + cid, "Start:" + cid, "Wait:" + cid, "Remove:" + cid,
		"DestroySandbox",
	}
	if !slices.Equal(ac.calls, wantCalls) {
		t.Errorf("calls = %v, want %v", ac.calls, wantCalls)
	}

	// Sync helper failure must fail the checkpoint rather than silently emit unflushed ext4.
	failAC := &fakeColdCheckpointAgent{syncStatus: 1, syncStderr: []byte("io error")}
	err := flushGuestBeforeColdCheckpoint(context.Background(), failAC, []string{"ctr-app"})
	if err == nil || !strings.Contains(err.Error(), "io error") {
		t.Fatalf("expected sync failure error, got %v", err)
	}
	if failAC.destroyed {
		t.Error("expected DestroySandbox not to run after sync helper failure")
	}
}

func TestFinalizeSnapshotFilesSparsifiesFirstDiffInPlace(t *testing.T) {
	dir := t.TempDir()
	memPath := filepath.Join(dir, memoryRangesFile)
	buf := make([]byte, 64*4096)
	copy(buf[:4096], bytes.Repeat([]byte("A"), 4096))
	if err := os.WriteFile(memPath, buf, 0o600); err != nil {
		t.Fatal(err)
	}
	before := mustStatBlocks(t, memPath)

	// When merge=true, finalizeSnapshotFiles must leave explicit zero pages intact
	// so mergeSnapshotDelta overwrites non-zero base pages before punching holes.
	if err := finalizeSnapshotFiles(context.Background(), dir, dir, false, true, false); err != nil {
		t.Fatalf("finalizeSnapshotFiles(merge=true): %v", err)
	}
	if got := mustStatBlocks(t, memPath); got != before {
		t.Errorf("merge=true modified blocks prematurely: before=%d after=%d", before, got)
	}

	// When merge=false (first Diff snapshot with no base), zero pages must be punched.
	if err := finalizeSnapshotFiles(context.Background(), dir, dir, false, false, false); err != nil {
		t.Fatalf("finalizeSnapshotFiles(merge=false): %v", err)
	}
	if after := mustStatBlocks(t, memPath); after >= before {
		t.Errorf("merge=false did not reclaim zero-page blocks: before=%d after=%d", before, after)
	}
	got, err := os.ReadFile(memPath)
	if err != nil || !bytes.Equal(got, buf) {
		t.Fatalf("memory-ranges content mismatch after sparsify: err=%v len=%d", err, len(got))
	}
}

func TestCompressedSnapshotRoundTripAndDeltaMerge(t *testing.T) {
	baseRoot := t.TempDir()
	ckpt1 := filepath.Join(baseRoot, "snap1", "checkpoint-state")
	ckpt2 := filepath.Join(baseRoot, "snap2", "checkpoint-state")
	if err := os.MkdirAll(ckpt1, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ckpt2, 0o700); err != nil {
		t.Fatal(err)
	}

	// Simulate first snapshot (base memory-ranges + fc-vmstate) then compress it.
	baseMem := make([]byte, 32*4096)
	copy(baseMem[0:4096], bytes.Repeat([]byte("A"), 4096))
	copy(baseMem[8*4096:9*4096], bytes.Repeat([]byte("B"), 4096))
	if err := os.WriteFile(filepath.Join(ckpt1, vmStateFile), []byte("vmstate1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ckpt1, memoryRangesFile), baseMem, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := compressSnapshotMemory(context.Background(), ckpt1, fc.CodecZstd, false); err != nil {
		t.Fatalf("compressSnapshotMemory(1): %v", err)
	}
	if _, err := os.Stat(filepath.Join(ckpt1, memoryRangesFile)); !os.IsNotExist(err) {
		t.Fatalf("uncompressed memory-ranges should be removed after compression")
	}
	if err := checkFirecrackerSnapshot(ckpt1); err != nil {
		t.Fatalf("checkFirecrackerSnapshot(compressed): %v", err)
	}
	if got := restoreMemoryRangesSize(context.Background(), ckpt1, 1<<30); got != int64(len(baseMem)) {
		t.Fatalf("restoreMemoryRangesSize(compressed) = %d, want %d", got, len(baseMem))
	}

	// Simulate RestoreWorkload decompressing ckpt1 into actor's private restoreMemDir.
	actorDirs := &ateworkerpb.ActorDirs{
		RootDir:       filepath.Join(baseRoot, "actor"),
		CheckpointDir: ckpt2,
		RestoreDir:    ckpt1,
	}
	memBackend, memDir, err := prepareRestoreMemory(context.Background(), actorDirs, ckpt1, int64(len(baseMem)))
	if err != nil {
		t.Fatalf("prepareRestoreMemory: %v", err)
	}
	if memDir == "" || memBackend == "" {
		t.Fatalf("expected non-empty decompressed restoreMemDir and memBackend")
	}

	// Simulate second Diff snapshot modifying page 8 to zeros and page 16 to 'C',
	// merging onto decompressed base, then re-compressing.
	// Make delta sparse except for page 8 (explicit zeros) and page 16 ('C').
	df, err := os.Create(filepath.Join(ckpt2, memoryRangesFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := df.Truncate(int64(len(baseMem))); err != nil {
		t.Fatal(err)
	}
	if _, err := df.WriteAt(make([]byte, 4096), 8*4096); err != nil {
		t.Fatal(err)
	}
	if _, err := df.WriteAt(bytes.Repeat([]byte("C"), 4096), 16*4096); err != nil {
		t.Fatal(err)
	}
	if err := df.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ckpt2, vmStateFile), []byte("vmstate2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := mergeSnapshotDelta(context.Background(), ckpt1, memBackend, ckpt2, true); err != nil {
		t.Fatalf("mergeSnapshotDelta: %v", err)
	}
	if err := compressSnapshotMemory(context.Background(), ckpt2, fc.CodecZstd, false); err != nil {
		t.Fatalf("compressSnapshotMemory(2): %v", err)
	}

	// Decompress ckpt2 and verify page 0='A', page 8=zeros (overwritten!), page 16='C'!
	outPath := filepath.Join(baseRoot, "final.mem")
	if _, err := fc.DecompressSparseMemory(context.Background(), filepath.Join(ckpt2, memoryRangesCompressedFile), outPath, int64(len(baseMem))); err != nil {
		t.Fatalf("DecompressSparseMemory(2): %v", err)
	}
	got2, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	want2 := make([]byte, len(baseMem))
	copy(want2[0:4096], bytes.Repeat([]byte("A"), 4096))
	copy(want2[16*4096:17*4096], bytes.Repeat([]byte("C"), 4096))
	if !bytes.Equal(got2, want2) {
		t.Fatalf("merged compressed round-trip bytes mismatch")
	}
}

func mustStatBlocks(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Sys().(*syscall.Stat_t).Blocks
}
