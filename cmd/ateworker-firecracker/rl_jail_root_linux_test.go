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

// FORK-ONLY(substrate-rl): root-gated Firecracker jail, reclaim, and tap leak tests.

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"go.ate.dev/substrate/internal/leakcheck"
	"go.ate.dev/substrate/internal/netns"
	"go.ate.dev/substrate/internal/roottest"
	"golang.org/x/sys/unix"
)

func TestRootPrepareAndTeardownJailNoLeaks(t *testing.T) {
	roottest.Require(t, "bind-mount and chown Firecracker jail chroot")
	useTempJailState(t, "000001ffffffffff")

	work := t.TempDir()
	rwDir := filepath.Join(work, "upper")
	stageDir := filepath.Join(work, "fc-snapshot-stage")
	roDir := filepath.Join(work, "vmdk")
	roFile := filepath.Join(work, "vmlinux")
	for _, d := range []string{rwDir, stageDir, roDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	diskFile := filepath.Join(rwDir, "upper.ext4")
	if err := os.WriteFile(diskFile, []byte("disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	staleStage := filepath.Join(stageDir, "stale")
	if err := os.WriteFile(staleStage, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	roEntry := filepath.Join(roDir, "image.vmdk")
	if err := os.WriteFile(roEntry, []byte("vmdk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(roFile, []byte("kernel"), 0o600); err != nil {
		t.Fatal(err)
	}

	execName := fmt.Sprintf("rl-fc-test-%d", os.Getpid())
	fcBin := filepath.Join("/opt/test", execName)
	actorUID := fmt.Sprintf("rl-actor-%d", os.Getpid())
	execDir := filepath.Join(jailBaseDir, execName)

	// Record whether jailBaseDir existed so we only prune empty dirs we created.
	_, baseExistedErr := os.Stat(jailBaseDir)
	_, parentExistedErr := os.Stat(filepath.Dir(jailBaseDir))
	t.Cleanup(func() {
		_ = teardownJail(fcBin, actorUID)
		_ = os.Remove(execDir)
		if errors.Is(baseExistedErr, os.ErrNotExist) {
			_ = os.Remove(jailBaseDir)
		}
		if errors.Is(parentExistedErr, os.ErrNotExist) {
			_ = os.Remove(filepath.Dir(jailBaseDir))
		}
	})

	check := leakcheck.Check(t,
		leakcheck.WithMountPrefix(jailBaseDir),
		leakcheck.WithNetNSPrefixes(),
		leakcheck.WithNetIfacePrefixes(),
		leakcheck.WithWatchDirs(
			execDir,
			filepath.Join(jailUIDDir, "uids"),
			filepath.Join(jailUIDDir, "actors"),
		),
	)

	uid, err := claimJailUID(actorUID)
	if err != nil {
		t.Fatalf("claimJailUID: %v", err)
	}
	spec := jailSpec{
		rw:            []string{rwDir, stageDir},
		ro:            []string{roDir, roFile},
		snapshotStage: stageDir,
	}
	if err := prepareJail(fcBin, actorUID, uid, spec); err != nil {
		t.Fatalf("prepareJail: %v", err)
	}

	// Stale snapshot staging entry must be cleared on prepareJail.
	if _, err := os.Lstat(staleStage); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale stage file survived prepareJail: err=%v", err)
	}

	// RW file gets jail uid:jailGID; RO bind mount rejects writes with EROFS.
	var st unix.Stat_t
	if err := unix.Lstat(diskFile, &st); err != nil {
		t.Fatal(err)
	}
	if st.Uid != uid || st.Gid != jailGID {
		t.Errorf("diskFile owner = %d:%d, want %d:%d", st.Uid, st.Gid, uid, jailGID)
	}
	root := jailRoot(fcBin, actorUID)
	if err := os.WriteFile(filepath.Join(root, roDir, "blocked"), []byte("x"), 0o600); !errors.Is(err, syscall.EROFS) {
		t.Errorf("write into RO jail bind = %v, want EROFS", err)
	}
	if err := unix.Lstat(roEntry, &st); err != nil {
		t.Fatal(err)
	}
	if st.Gid != jailGID || st.Mode&0o040 == 0 || st.Mode&0o020 != 0 {
		t.Errorf("roEntry gid=%d mode=%04o, want gid=%d group-read without group-write", st.Gid, st.Mode&0o777, jailGID)
	}

	// Teardown must detach all binds, preserve source files, and release the UID.
	if err := teardownActorJails(actorUID); err != nil {
		t.Fatalf("teardownActorJails: %v", err)
	}
	if got, err := os.ReadFile(diskFile); err != nil || string(got) != "disk" {
		t.Errorf("teardown removed or altered source diskFile: err=%v got=%q", err, got)
	}
	if got, err := os.ReadFile(roEntry); err != nil || string(got) != "vmdk" {
		t.Errorf("teardown removed or altered source roEntry: err=%v got=%q", err, got)
	}
	if _, ok := jailUID(actorUID); ok {
		t.Errorf("jail UID still claimed after teardownActorJails")
	}

	check()
}

func TestRootReclaimFromJailSpecialEntries(t *testing.T) {
	roottest.Require(t, "chown and mknod for reclaimFromJail")

	const (
		actorUID   = jailUIDBase + 42
		outsideUID = 65534
	)
	outside := t.TempDir()
	outsideTarget := filepath.Join(outside, "target")
	if err := os.WriteFile(outsideTarget, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(outsideTarget, outsideUID, outsideUID); err != nil {
		t.Fatal(err)
	}
	outsideDir := filepath.Join(outside, "dir")
	if err := os.Mkdir(outsideDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outsideChild := filepath.Join(outsideDir, "child")
	if err := os.WriteFile(outsideChild, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(outsideChild, outsideUID, outsideUID); err != nil {
		t.Fatal(err)
	}

	// Hard-linked root-owned shared file (stays 0:jailGID) and jail-owned disk.
	sharedSrc := filepath.Join(outside, "shared-root")
	if err := os.WriteFile(sharedSrc, []byte("shared"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(sharedSrc, 0, jailGID); err != nil {
		t.Fatal(err)
	}
	diskSrc := filepath.Join(outside, "actor-disk")
	if err := os.WriteFile(diskSrc, []byte("disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(diskSrc, actorUID, jailGID); err != nil {
		t.Fatal(err)
	}

	ckpt := t.TempDir()
	sub := filepath.Join(ckpt, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	reg := filepath.Join(sub, "file")
	if err := os.WriteFile(reg, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	symFile := filepath.Join(ckpt, "sym-file")
	if err := os.Symlink(outsideTarget, symFile); err != nil {
		t.Fatal(err)
	}
	symDir := filepath.Join(ckpt, "sym-dir")
	if err := os.Symlink(outsideDir, symDir); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(ckpt, "pipe")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	dev := filepath.Join(ckpt, "whiteout")
	if err := unix.Mknod(dev, unix.S_IFCHR|0o600, 0); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{sub, reg, symFile, symDir, fifo, dev} {
		if err := os.Lchown(p, actorUID, jailGID); err != nil {
			t.Fatalf("lchown %s: %v", p, err)
		}
	}
	if err := os.Link(sharedSrc, filepath.Join(ckpt, "shared-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(diskSrc, filepath.Join(ckpt, "disk-link")); err != nil {
		t.Fatal(err)
	}

	check := leakcheck.Check(t, leakcheck.WithFDsOnly())
	if err := reclaimFromJail(ckpt); err != nil {
		t.Fatalf("reclaimFromJail: %v", err)
	}
	check()

	// Every entry inside ckpt becomes uid 0 while keeping jailGID.
	for _, p := range []string{sub, reg, symFile, symDir, fifo, dev, diskSrc, sharedSrc} {
		var st unix.Stat_t
		if err := unix.Lstat(p, &st); err != nil {
			t.Fatal(err)
		}
		if st.Uid != 0 || st.Gid != jailGID {
			t.Errorf("%s owner = %d:%d, want 0:%d", p, st.Uid, st.Gid, jailGID)
		}
	}
	// Static symlink targets outside ckpt must not be followed or chowned.
	for _, p := range []string{outsideTarget, outsideChild} {
		var st unix.Stat_t
		if err := unix.Lstat(p, &st); err != nil {
			t.Fatal(err)
		}
		if st.Uid != outsideUID || st.Gid != outsideUID {
			t.Errorf("outside target %s changed owner to %d:%d, want %d:%d", p, st.Uid, st.Gid, outsideUID, outsideUID)
		}
	}
}

func TestRootSetupActorTapNoLeaks(t *testing.T) {
	roottest.Require(t, "create named netns and configure /dev/net/tun tap")

	nsName := fmt.Sprintf("rl-fc-tap-%d", os.Getpid())
	check := leakcheck.Check(t,
		leakcheck.WithMountPrefix(filepath.Join("/run/netns", nsName)),
		leakcheck.WithNetNSPrefixes(nsName),
		leakcheck.WithNetIfacePrefixes(actorTapName),
	)
	defer check()
	ns, err := netns.CreateNamed(nsName)
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	defer func() {
		_ = ns.Close()
		if rerr := netns.RemoveNamed(nsName); rerr != nil {
			t.Errorf("RemoveNamed: %v", rerr)
		}
	}()

	ctx := context.Background()
	if err := setupActorTap(ctx, ns, jailUIDBase+7, jailGID); err != nil {
		t.Fatalf("setupActorTap: %v", err)
	}
	if mtu := actorTapMTUOf(ctx, ns, actorTapName); mtu != actorTapMTU {
		t.Errorf("actorTapMTUOf = %d, want %d", mtu, actorTapMTU)
	}
	// Re-running replaces the existing tap without leaking FDs.
	if err := setupActorTap(ctx, ns, jailUIDBase+7, jailGID); err != nil {
		t.Fatalf("second setupActorTap: %v", err)
	}
}
