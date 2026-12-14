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
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/third_party/kata/agentpb"
	"go.ate.dev/substrate/internal/ocispec"
)

type fakeSysInfoAgent struct {
	mu           sync.Mutex
	calls        []string
	copied       map[string][]byte
	createdDirs  []string
	lastHelper   *agentpb.CreateContainerRequest
	waitStatus   int32
	stderrBytes  []byte
	removedCount int
}

func newFakeSysInfoAgent() *fakeSysInfoAgent {
	return &fakeSysInfoAgent{copied: map[string][]byte{}}
}

func (f *fakeSysInfoAgent) CopyFile(_ context.Context, req *agentpb.CopyFileRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if req.FileMode&syscall.S_IFMT == syscall.S_IFDIR {
		f.createdDirs = append(f.createdDirs, req.Path)
		return nil
	}
	f.calls = append(f.calls, "CopyFile:"+req.Path)
	if req.Offset == 0 {
		f.copied[req.Path] = slices.Clone(req.Data)
	} else {
		f.copied[req.Path] = append(f.copied[req.Path], req.Data...)
	}
	return nil
}

func (f *fakeSysInfoAgent) CreateContainer(_ context.Context, req *agentpb.CreateContainerRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "CreateContainer:"+req.ContainerId)
	f.lastHelper = req
	return nil
}

func (f *fakeSysInfoAgent) CloseStdin(_ context.Context, cid, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "CloseStdin:"+cid)
	return nil
}

func (f *fakeSysInfoAgent) StartContainer(_ context.Context, cid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "StartContainer:"+cid)
	return nil
}

func (f *fakeSysInfoAgent) WaitProcess(_ context.Context, cid, _ string) (int32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "WaitProcess:"+cid)
	return f.waitStatus, nil
}

func (f *fakeSysInfoAgent) RemoveContainer(_ context.Context, cid string, _ uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "RemoveContainer:"+cid)
	f.removedCount++
	return nil
}

func (f *fakeSysInfoAgent) ReadStderr(_ context.Context, _, _ string, _ uint32) ([]byte, error) {
	return f.stderrBytes, nil
}

func TestSystemInfoDirectColdBootSync(t *testing.T) {
	roots := t.TempDir()
	volDir := filepath.Join(roots, "identity")
	if err := os.MkdirAll(volDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(volDir, "token"), []byte("tok-v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(volDir, ".token.tmp"), []byte("ignore-me"), 0o600); err != nil {
		t.Fatal(err)
	}

	ac := newFakeSysInfoAgent()
	s := newSystemInfoSyncer(roots, []string{"identity"}, false)
	if err := s.Sync(context.Background(), ac); err != nil {
		t.Fatalf("Sync direct: %v", err)
	}

	guestTok := path.Join(ocispec.GuestSharedDir, ocispec.ShareSystemInfo, "identity", "token")
	if string(ac.copied[guestTok]) != "tok-v1" {
		t.Fatalf("copied[%s] = %q, want tok-v1", guestTok, ac.copied[guestTok])
	}
	if len(ac.copied) != 1 {
		t.Fatalf("expected atomic temp file to be skipped, got %v", ac.copied)
	}

	// Second sync with unchanged contents is a no-op.
	prevCalls := len(ac.calls)
	if err := s.Sync(context.Background(), ac); err != nil {
		t.Fatalf("second Sync: %v", err)
	}
	if len(ac.calls) != prevCalls {
		t.Errorf("unchanged Sync issued extra calls: %v", ac.calls[prevCalls:])
	}
}

func TestSystemInfoInPlaceHelperFlow(t *testing.T) {
	roots := t.TempDir()
	volDir := filepath.Join(roots, "identity")
	if err := os.MkdirAll(filepath.Join(volDir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(volDir, "token"), []byte("tok-v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(volDir, "sub", "ca.pem"), []byte("cert-v2"), 0o600); err != nil {
		t.Fatal(err)
	}

	ac := newFakeSysInfoAgent()
	s := newSystemInfoSyncer(roots, []string{"identity"}, true)
	if err := s.Sync(context.Background(), ac); err != nil {
		t.Fatalf("Sync inPlace: %v", err)
	}

	stageTok := path.Join(ocispec.GuestSharedDir, sysInfoStageDirName, "identity", "token")
	stageCA := path.Join(ocispec.GuestSharedDir, sysInfoStageDirName, "identity", "sub", "ca.pem")
	if string(ac.copied[stageTok]) != "tok-v2" || string(ac.copied[stageCA]) != "cert-v2" {
		t.Fatalf("unexpected staged files: %+v", ac.copied)
	}
	if ac.lastHelper == nil {
		t.Fatal("expected helper container to run")
	}
	firstCID := ac.lastHelper.ContainerId
	if !strings.HasPrefix(firstCID, "sysinfo-sync-") {
		t.Fatalf("unexpected helper cid %q", firstCID)
	}
	wantRoot := path.Join(ocispec.GuestSharedDir, sysInfoRootDirName, firstCID)
	if ac.lastHelper.OCI.Root.Path != wantRoot || ac.lastHelper.OCI.Root.Readonly {
		t.Errorf("unexpected helper root: %+v, want Path=%q Readonly=false", ac.lastHelper.OCI.Root, wantRoot)
	}
	if ac.lastHelper.OCI.Process.Capabilities == nil {
		t.Errorf("helper OCI Process.Capabilities must be non-nil for Kata 4.3.1")
	}
	if len(ac.lastHelper.Storages) != 1 {
		t.Fatalf("expected 1 overlayfs storage on helper container, got %d", len(ac.lastHelper.Storages))
	}
	st := ac.lastHelper.Storages[0]
	if st.Driver != "overlayfs" || st.Fstype != "overlay" || st.MountPoint != wantRoot {
		t.Errorf("unexpected helper storage: %+v", st)
	}
	wantOverlayDir := sysInfoOverlayBase + "/sysinfo"
	for _, wantOpt := range []string{"lowerdir=/", "upperdir=" + wantOverlayDir + "/upper", "workdir=" + wantOverlayDir + "/work", "index=off"} {
		if !slices.Contains(st.Options, wantOpt) {
			t.Errorf("helper storage options %v missing %q", st.Options, wantOpt)
		}
	}
	if slices.Contains(st.Options, "volatile") {
		t.Errorf("helper overlayfs options %v must not contain volatile", st.Options)
	}
	for _, wantDir := range []string{sysInfoOverlayBase, wantOverlayDir, wantOverlayDir + "/upper", wantOverlayDir + "/work"} {
		wantDriverOpt := "io.katacontainers.volume.overlayfs.create_directory=" + wantDir
		if !slices.Contains(st.DriverOptions, wantDriverOpt) {
			t.Errorf("helper storage driver options %v missing %q", st.DriverOptions, wantDriverOpt)
		}
	}
	args := ac.lastHelper.OCI.Process.Args
	if len(args) != 6 || args[0] != "/bin/sh" || args[1] != "-euc" || args[3] != "--" {
		t.Fatalf("unexpected helper args: %v", args)
	}
	if !slices.Contains(args[4:], "identity/token") || !slices.Contains(args[4:], "identity/sub/ca.pem") {
		t.Errorf("missing relative targets in helper args: %v", args[4:])
	}

	wantTail := []string{
		"CreateContainer:" + firstCID,
		"CloseStdin:" + firstCID,
		"StartContainer:" + firstCID,
		"WaitProcess:" + firstCID,
		"RemoveContainer:" + firstCID,
	}
	gotTail := ac.calls[len(ac.calls)-len(wantTail):]
	if !slices.Equal(gotTail, wantTail) {
		t.Errorf("helper lifecycle = %v, want %v", gotTail, wantTail)
	}

	// Fresh syncer (simulating a second snapshot generation) gets a distinct CID and reuses /sysinfo overlay dir.
	sGen2 := newSystemInfoSyncer(roots, []string{"identity"}, true)
	if err := sGen2.Sync(context.Background(), ac); err != nil {
		t.Fatalf("gen2 Sync inPlace: %v", err)
	}
	if ac.lastHelper.ContainerId == firstCID {
		t.Errorf("gen2 syncer reused helper cid %q", firstCID)
	}
	if !slices.Contains(ac.lastHelper.Storages[0].Options, "upperdir="+wantOverlayDir+"/upper") {
		t.Errorf("gen2 syncer did not reuse fixed overlay dir: %v", ac.lastHelper.Storages[0].Options)
	}

	// Unchanged sync must not launch another helper container.
	before := len(ac.calls)
	if err := s.Sync(context.Background(), ac); err != nil {
		t.Fatalf("second inPlace Sync: %v", err)
	}
	if len(ac.calls) != before {
		t.Errorf("unchanged inPlace sync made calls: %v", ac.calls[before:])
	}

	// Failed helper removes container and does not mark sentSums so retry succeeds.
	if err := os.WriteFile(filepath.Join(volDir, "token"), []byte("tok-v3"), 0o600); err != nil {
		t.Fatal(err)
	}
	ac.waitStatus = 1
	ac.stderrBytes = []byte("disk full")
	err := s.Sync(context.Background(), ac)
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("expected stderr error, got %v", err)
	}
	if ac.removedCount != 3 {
		t.Errorf("RemoveContainer count = %d, want 3", ac.removedCount)
	}
	ac.waitStatus = 0
	if err := s.Sync(context.Background(), ac); err != nil {
		t.Fatalf("retry after helper failure failed: %v", err)
	}
	if ac.removedCount != 4 {
		t.Errorf("expected retry to re-run helper, removedCount = %d", ac.removedCount)
	}
}

func TestInPlaceCopyScriptPreservesInodeForHeldFD(t *testing.T) {
	mnt := t.TempDir()
	dstDir := filepath.Join(mnt, "system-info", "identity")
	stageDir := filepath.Join(mnt, ".sysinfo-stage", "identity")
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		t.Fatal(err)
	}

	dstPath := filepath.Join(dstDir, "token")
	stagePath := filepath.Join(stageDir, "token")
	if err := os.WriteFile(dstPath, []byte("initial-very-long-identity-token-value"), 0o644); err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	beforeStat, err := held.Stat()
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(stagePath, []byte("short-v2"), 0o600); err != nil {
		t.Fatal(err)
	}

	script := strings.ReplaceAll(inPlaceCopyScript, "/mnt", mnt)
	cmd := exec.Command("/bin/sh", "-euc", script, "--", "identity/token")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("inPlaceCopyScript failed: %v\n%s", err, out)
	}

	afterStat, err := os.Stat(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	if beforeStat.Sys().(*syscall.Stat_t).Ino != afterStat.Sys().(*syscall.Stat_t).Ino {
		t.Fatalf("inode changed across in-place overwrite!")
	}
	buf := make([]byte, 64)
	n, err := held.ReadAt(buf, 0)
	if err != nil && err != io.EOF {
		t.Fatalf("held.ReadAt: %v", err)
	}
	if string(buf[:n]) != "short-v2" {
		t.Fatalf("held FD read %q, want %q", buf[:n], "short-v2")
	}
	if _, err := os.Stat(stagePath); !os.IsNotExist(err) {
		t.Errorf("expected staged file to be removed, stat err = %v", err)
	}
}

func TestIsSafeSysInfoRelAndErrors(t *testing.T) {
	cases := map[string]bool{
		"identity/token":       true,
		"identity/sub/ca.pem":  true,
		"":                     false,
		"/abs/path":            false,
		"identity/../secret":   false,
		"identity/./token":     false,
		"identity//token":      false,
		"identity/bad\x00name": false,
	}
	for rel, want := range cases {
		if got := isSafeSysInfoRel(rel); got != want {
			t.Errorf("isSafeSysInfoRel(%q) = %v, want %v", rel, got, want)
		}
	}

	// Missing host root dir is tolerated in both modes; unsafe volume name fails in-place.
	ac := newFakeSysInfoAgent()
	s := newSystemInfoSyncer(t.TempDir(), []string{"missing"}, false)
	if err := s.Sync(context.Background(), ac); err != nil {
		t.Fatalf("direct Sync missing dir: %v", err)
	}
	s.EnableInPlace()
	if err := s.Sync(context.Background(), ac); err != nil {
		t.Fatalf("inPlace Sync missing dir: %v", err)
	}
	bad := newSystemInfoSyncer(t.TempDir(), []string{"../escape"}, true)
	if err := bad.Sync(context.Background(), ac); err == nil {
		t.Error("expected error for unsafe volume name")
	}
}

func TestSystemInfoWatcherSyncsLiveRotation(t *testing.T) {
	roots := t.TempDir()
	volDir := filepath.Join(roots, "identity")
	if err := os.MkdirAll(volDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ac := newFakeSysInfoAgent()
	s := newSystemInfoSyncer(roots, []string{"identity"}, false)
	stop := s.StartWatcher(context.Background(), ac)
	defer stop()

	if err := os.WriteFile(filepath.Join(volDir, "token"), []byte("rotated"), 0o600); err != nil {
		t.Fatal(err)
	}
	stageTok := path.Join(ocispec.GuestSharedDir, sysInfoStageDirName, "identity", "token")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ac.mu.Lock()
		got := string(ac.copied[stageTok])
		ac.mu.Unlock()
		if got == "rotated" {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("watcher did not sync rotated system-info file in time")
}

func TestSystemInfoSharedWatcherScalesBeyondInotifyInstanceLimit(t *testing.T) {
	// Default Linux fs.inotify.max_user_instances is 128; 160 actors sharing one hub must all succeed.
	const numActors = 160
	var hub sysInfoWatchHub
	t.Cleanup(func() {
		hub.mu.Lock()
		if hub.watcher != nil {
			_ = hub.watcher.Close()
		}
		hub.mu.Unlock()
	})

	stops := make([]context.CancelFunc, 0, numActors)
	var lastVolDir string
	var lastAgent *fakeSysInfoAgent
	for range numActors {
		roots := t.TempDir()
		volDir := filepath.Join(roots, "identity")
		if err := os.MkdirAll(volDir, 0o700); err != nil {
			t.Fatal(err)
		}
		ac := newFakeSysInfoAgent()
		s := newSystemInfoSyncer(roots, []string{"identity"}, false)
		stops = append(stops, s.startWatcherWithHub(context.Background(), ac, &hub))
		lastVolDir = volDir
		lastAgent = ac
	}

	if err := os.WriteFile(filepath.Join(lastVolDir, "token"), []byte("actor-160"), 0o600); err != nil {
		t.Fatal(err)
	}
	stageTok := path.Join(ocispec.GuestSharedDir, sysInfoStageDirName, "identity", "token")
	deadline := time.Now().Add(3 * time.Second)
	synced := false
	for time.Now().Before(deadline) {
		lastAgent.mu.Lock()
		got := string(lastAgent.copied[stageTok])
		lastAgent.mu.Unlock()
		if got == "actor-160" {
			synced = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	for _, stop := range stops {
		stop()
	}
	if !synced {
		t.Fatal("160th shared watcher did not observe file rotation")
	}
	hub.mu.Lock()
	leftSubs, leftDirs := len(hub.chDirs), len(hub.subs)
	hub.mu.Unlock()
	if leftSubs != 0 || leftDirs != 0 {
		t.Errorf("shared hub leaked subscriptions after stop: subs=%d dirs=%d", leftSubs, leftDirs)
	}
}

type blockingSysInfoAgent struct {
	*fakeSysInfoAgent
	entered chan struct{}
	release chan struct{}
}

func (b *blockingSysInfoAgent) CopyFile(ctx context.Context, req *agentpb.CopyFileRequest) error {
	select {
	case <-b.entered:
	default:
		close(b.entered)
	}
	<-b.release
	return b.fakeSysInfoAgent.CopyFile(ctx, req)
}

func TestSystemInfoStopWatcherJoinsInFlightSync(t *testing.T) {
	roots := t.TempDir()
	volDir := filepath.Join(roots, "identity")
	if err := os.MkdirAll(volDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ac := &blockingSysInfoAgent{
		fakeSysInfoAgent: newFakeSysInfoAgent(),
		entered:          make(chan struct{}),
		release:          make(chan struct{}),
	}
	s := newSystemInfoSyncer(roots, []string{"identity"}, false)
	stop := s.StartWatcher(context.Background(), ac)

	if err := os.WriteFile(filepath.Join(volDir, "token"), []byte("in-flight"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ac.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher never started CopyFile sync")
	}

	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()

	// stop() must wait while CopyFile is still in flight.
	select {
	case <-stopped:
		t.Fatal("stopSystemInfo returned while in-flight Sync was still running")
	case <-time.After(50 * time.Millisecond):
	}

	close(ac.release)
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("stopSystemInfo did not finish after in-flight Sync completed")
	}
}
