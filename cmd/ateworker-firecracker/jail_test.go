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
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"golang.org/x/sys/unix"
)

// useTempJailState points the jail uid registry at a temp dir and makes the
// worker look like it holds the jailer capabilities.
func useTempJailState(t *testing.T, capEff string) {
	t.Helper()
	oldDir, oldRead := jailUIDDir, readProcStatus
	jailUIDDir = t.TempDir()
	readProcStatus = func() ([]byte, error) { return []byte("Name:\tw\nCapEff:\t" + capEff + "\n"), nil }
	t.Cleanup(func() { jailUIDDir, readProcStatus = oldDir, oldRead })
}

func TestClaimJailUIDIsUniqueStableAndInRange(t *testing.T) {
	useTempJailState(t, "000001ffffffffff")
	a, err := claimJailUID("actor-a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := claimJailUID("actor-b")
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := claimJailUID("actor-a"); again != a {
		t.Errorf("claimJailUID(actor-a) = %d then %d, want the same uid", a, again)
	}
	for _, u := range []uint32{a, b} {
		if u < jailUIDBase || u >= jailUIDBase+jailUIDRange {
			t.Errorf("jail uid = %d, want in [%d, %d)", u, jailUIDBase, jailUIDBase+jailUIDRange)
		}
	}
	if a == b {
		t.Errorf("actor-a and actor-b both hold jail uid %d", a)
	}
	// A uid another actor holds is skipped, even when the hash lands on it.
	if err := releaseJailUID("actor-b"); err != nil {
		t.Fatal(err)
	}
	if _, ok := jailUID("actor-b"); ok {
		t.Error("actor-b still holds a uid after release")
	}
	if err := os.WriteFile(filepath.Join(jailUIDDir, "uids", strconv.FormatUint(uint64(b), 10)), []byte("someone-else"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := claimJailUID("actor-b"); err != nil || c == b || c == a {
		t.Errorf("claimJailUID(actor-b) = %d, %v, want a free uid other than %d and %d", c, err, a, b)
	}
}

func TestCheckJailerCapabilities(t *testing.T) {
	status := func(eff string) []byte { return []byte("Name:\tw\nCapEff:\t" + eff + "\n") }
	if err := checkJailerCapabilities(status("000001ffffffffff")); err != nil {
		t.Errorf("full set: %v", err)
	}
	// The micro-VM worker's capabilities without MKNOD, SYS_CHROOT and KILL.
	err := checkJailerCapabilities(status("00000000002000db"))
	if err == nil || !strings.Contains(err.Error(), "CAP_MKNOD") || !strings.Contains(err.Error(), "CAP_SYS_CHROOT") {
		t.Errorf("missing jailer capabilities: %v, want an error naming them", err)
	}
	if err := checkJailerCapabilities([]byte("Name:\tw\n")); err == nil {
		t.Error("no CapEff: want an error")
	}
}

func TestJailerArgs(t *testing.T) {
	got := jailerArgs("/a/sandbox-assets/firecracker", "uid-1", 1073741830, "/proc/7/fd/9", []string{"--api-sock", "/run/vc/vm/uid-1/fc-api.sock", "--id", "uid-1", "--level", "Warning"})
	sep := slices.Index(got, "--")
	if sep < 0 || !slices.Equal(got[sep+1:], []string{"--api-sock", "/run/vc/vm/uid-1/fc-api.sock", "--level", "Warning"}) {
		t.Fatalf("jailerArgs = %v, want the Firecracker args after --, without --id", got)
	}
	flags := strings.Join(got[:sep], " ")
	for _, want := range []string{"--id uid-1", "--exec-file /a/sandbox-assets/firecracker", "--uid 1073741830", "--gid 990000", "--chroot-base-dir " + jailBaseDir, "--netns /proc/7/fd/9"} {
		if !strings.Contains(flags, want) {
			t.Errorf("jailer flags %q lack %q", flags, want)
		}
	}
	if got := jailRoot("/a/sandbox-assets/firecracker", "uid-1"); got != jailBaseDir+"/firecracker/uid-1/root" {
		t.Errorf("jailRoot = %q", got)
	}
}

func TestDedupePaths(t *testing.T) {
	got := dedupePaths([]string{"/a/b", "", "/a", "/a/b/c", "/ab", "/a/"})
	if want := []string{"/a", "/ab"}; !slices.Equal(got, want) {
		t.Errorf("dedupePaths = %v, want %v", got, want)
	}
}

func TestParseMountsUnder(t *testing.T) {
	info := strings.Join([]string{
		"36 35 98:0 / / rw - ext4 /dev/root rw",
		"40 36 0:1 /x /var/lib/ate/jailer/firecracker/u/root/var/lib/ate/actors/u rw - ext4 /dev/root rw",
		"41 36 0:1 /y /var/lib/ate/jailer/firecracker/u/root/var/lib/ate/actors/u/rootfs-upper rw - ext4 /dev/root rw",
		"42 36 0:1 /z /var/lib/ate/jailer/firecracker/u/root/with\\040space rw - ext4 /dev/root rw",
		"43 36 0:1 /w /var/lib/ate/jailer/firecracker/other/root/x rw - ext4 /dev/root rw",
	}, "\n")
	got, err := parseMountsUnder(bufio.NewScanner(strings.NewReader(info)), "/var/lib/ate/jailer/firecracker/u")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/var/lib/ate/jailer/firecracker/u/root/var/lib/ate/actors/u/rootfs-upper",
		"/var/lib/ate/jailer/firecracker/u/root/var/lib/ate/actors/u",
		"/var/lib/ate/jailer/firecracker/u/root/with space",
	}
	if !slices.Equal(got, want) {
		t.Errorf("parseMountsUnder = %v, want %v (deepest first)", got, want)
	}
}

func TestNewJailLaunch(t *testing.T) {
	useTempJailState(t, "000001ffffffffff")
	if j, err := newJailLaunch("", "u", "/actors/u", "/snapshots/u/checkpoint-state", "/actors/u/rootfs-upper", "k", "i", "", "", nil); j != nil || err != nil {
		t.Errorf("newJailLaunch without a jailer = %v, %v, want nil, nil", j, err)
	}
	j, err := newJailLaunch("/actors/u/sandbox-assets/jailer", "u", "/actors/u", "/snapshots/u/checkpoint-state", "/actors/u/rootfs-upper",
		"/actors/u/sandbox-assets/kata-kernel", "/actors/u/sandbox-assets/kata-image", "/actors/u/restore", "/snapshots/u/fc-restore-mem",
		[]string{"/actors/u/rootfs-upper/upper.ext4", "/cache/vmdk/abc/image.vmdk", "/var/lib/ate/nydus-erofs/deadbeef.erofs"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{kata.VMDir("u"), "/actors/u/rootfs-upper", "/snapshots/u/fc-snapshot-stage"} {
		if !slices.Contains(j.spec.rw, want) {
			t.Errorf("rw = %v, want %s", j.spec.rw, want)
		}
	}
	if j.spec.snapshotStage != "/snapshots/u/fc-snapshot-stage" {
		t.Errorf("snapshotStage = %q, want /snapshots/u/fc-snapshot-stage", j.spec.snapshotStage)
	}
	for _, tc := range []struct {
		root, ckpt, want string
	}{
		{"/actors/u", "/snapshots/u/checkpoint-state", "/snapshots/u/fc-snapshot-stage"},
		{"/actors/u", "/snapshots/u/checkpoint-state/", "/snapshots/u/fc-snapshot-stage"},
		{"/actors/u", "", "/actors/u/fc-snapshot-stage"},
		{"/actors/u", "/", "/actors/u/fc-snapshot-stage"},
		{"/actors/u", "/checkpoint-state", "/actors/u/fc-snapshot-stage"},
		{"/actors/u", "checkpoint-state", "/actors/u/fc-snapshot-stage"},
		{"/actors/u", ".", "/actors/u/fc-snapshot-stage"},
		{"", "", ""},
	} {
		if got := snapshotStageDir(tc.root, tc.ckpt); got != tc.want {
			t.Errorf("snapshotStageDir(%q, %q) = %q, want %q", tc.root, tc.ckpt, got, tc.want)
		}
	}
	for _, want := range []string{"/actors/u/sandbox-assets/kata-kernel", "/actors/u/sandbox-assets/kata-image", "/actors/u/restore", "/snapshots/u/fc-restore-mem", "/cache/vmdk/abc", "/var/lib/ate/nydus-erofs/deadbeef.erofs"} {
		if !slices.Contains(j.spec.ro, want) {
			t.Errorf("ro = %v, want %s", j.spec.ro, want)
		}
	}
	if slices.Contains(j.spec.rw, "/snapshots/u/fc-restore-mem") {
		t.Errorf("rw = %v must not contain read-only restore memory dir", j.spec.rw)
	}
	if slices.Contains(j.spec.ro, "/var/lib/ate/nydus-erofs") {
		t.Errorf("ro = %v binds the entire EROFS FUSE mount dir instead of the single image file", j.spec.ro)
	}
	if slices.Contains(j.spec.ro, "/actors/u/rootfs-upper") {
		t.Errorf("ro = %v binds a drive already under rw", j.spec.ro)
	}
	if uid, gid := j.owner("u"); uid != jailUIDInt("u") || uid == 0 || gid != jailGID {
		t.Errorf("owner = %d:%d, want the jail's", uid, gid)
	}
	readProcStatus = func() ([]byte, error) { return []byte("CapEff:\t00000000002000db\n"), nil }
	if _, err := newJailLaunch("/actors/v/sandbox-assets/jailer", "v", "/actors/v", "/snapshots/v/checkpoint-state", "/actors/v/rootfs-upper", "k", "i", "", "", nil); err == nil {
		t.Error("newJailLaunch without the jailer capabilities: want an error")
	}
}

func TestFinalizeSnapshotFilesSameFSRename(t *testing.T) {
	setupDirs := func(t *testing.T) (stage, ckpt string) {
		t.Helper()
		root := t.TempDir()
		stage = filepath.Join(root, snapshotStageDirName, "run1")
		ckpt = filepath.Join(root, "checkpoint-state")
		for _, d := range []string{stage, ckpt} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		return stage, ckpt
	}
	mustIno := func(t *testing.T, path string) uint64 {
		t.Helper()
		var st syscall.Stat_t
		if err := syscall.Lstat(path, &st); err != nil {
			t.Fatalf("lstat %s: %v", path, err)
		}
		return st.Ino
	}

	t.Run("non_merge_full_reclaims_zero_pages", func(t *testing.T) {
		stage, ckpt := setupDirs(t)
		srcState := filepath.Join(stage, vmStateFile)
		srcMem := filepath.Join(stage, memoryRangesFile)
		if err := os.WriteFile(srcState, []byte("vmstate"), 0o600); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 64*4096)
		copy(buf[:4096], bytes.Repeat([]byte("A"), 4096))
		if err := os.WriteFile(srcMem, buf, 0o600); err != nil {
			t.Fatal(err)
		}
		srcStateIno := mustIno(t, srcState)
		srcMemIno := mustIno(t, srcMem)
		beforeBlocks := mustStatBlocks(t, srcMem)

		if err := finalizeSnapshotFiles(t.Context(), stage, ckpt, true, false, false); err != nil {
			t.Fatalf("finalizeSnapshotFiles: %v", err)
		}
		dstState := filepath.Join(ckpt, vmStateFile)
		dstMem := filepath.Join(ckpt, memoryRangesFile)
		if got := mustIno(t, dstState); got != srcStateIno {
			t.Errorf("%s inode = %d, want %d", vmStateFile, got, srcStateIno)
		}
		if got := mustIno(t, dstMem); got != srcMemIno {
			t.Errorf("%s inode = %d, want %d", memoryRangesFile, got, srcMemIno)
		}
		if _, err := os.Lstat(srcState); !os.IsNotExist(err) {
			t.Errorf("expected staged %s moved away, err = %v", vmStateFile, err)
		}
		if _, err := os.Lstat(srcMem); !os.IsNotExist(err) {
			t.Errorf("expected staged %s moved away, err = %v", memoryRangesFile, err)
		}
		if afterBlocks := mustStatBlocks(t, dstMem); afterBlocks >= beforeBlocks {
			t.Errorf("non-merge rename did not reclaim zero-page blocks: before=%d after=%d", beforeBlocks, afterBlocks)
		}
		got, err := os.ReadFile(dstMem)
		if err != nil || !bytes.Equal(got, buf) {
			t.Fatalf("memory-ranges content mismatch: err=%v len=%d", err, len(got))
		}
	})

	t.Run("merge_diff_preserves_zero_pages", func(t *testing.T) {
		stage, ckpt := setupDirs(t)
		srcState := filepath.Join(stage, vmStateFile)
		srcMem := filepath.Join(stage, memoryRangesFile)
		if err := os.WriteFile(srcState, []byte("vmstate-diff"), 0o600); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 64*4096)
		copy(buf[:4096], bytes.Repeat([]byte("B"), 4096))
		if err := os.WriteFile(srcMem, buf, 0o600); err != nil {
			t.Fatal(err)
		}
		srcStateIno := mustIno(t, srcState)
		srcMemIno := mustIno(t, srcMem)
		beforeBlocks := mustStatBlocks(t, srcMem)

		if err := finalizeSnapshotFiles(t.Context(), stage, ckpt, false, true, false); err != nil {
			t.Fatalf("finalizeSnapshotFiles(merge=true): %v", err)
		}
		dstState := filepath.Join(ckpt, vmStateFile)
		dstMem := filepath.Join(ckpt, memoryRangesFile)
		if got := mustIno(t, dstState); got != srcStateIno {
			t.Errorf("%s inode = %d, want %d", vmStateFile, got, srcStateIno)
		}
		if got := mustIno(t, dstMem); got != srcMemIno {
			t.Errorf("%s inode = %d, want %d", memoryRangesFile, got, srcMemIno)
		}
		if afterBlocks := mustStatBlocks(t, dstMem); afterBlocks != beforeBlocks {
			t.Errorf("merge=true modified allocated zero-page blocks: before=%d after=%d", beforeBlocks, afterBlocks)
		}
	})

	t.Run("rejects_symlink_in_stage", func(t *testing.T) {
		for _, badFile := range []string{vmStateFile, memoryRangesFile} {
			t.Run(badFile, func(t *testing.T) {
				stage, ckpt := setupDirs(t)
				hostTarget := filepath.Join(t.TempDir(), "host-secret")
				origData := bytes.Repeat([]byte("S"), 8192)
				if err := os.WriteFile(hostTarget, origData, 0o600); err != nil {
					t.Fatal(err)
				}
				if badFile == vmStateFile {
					if err := os.Symlink(hostTarget, filepath.Join(stage, vmStateFile)); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(stage, memoryRangesFile), make([]byte, 4096), 0o600); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.WriteFile(filepath.Join(stage, vmStateFile), []byte("ok"), 0o600); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(hostTarget, filepath.Join(stage, memoryRangesFile)); err != nil {
						t.Fatal(err)
					}
				}
				err := finalizeSnapshotFiles(t.Context(), stage, ckpt, true, false, false)
				if err == nil || !strings.Contains(err.Error(), "not a regular file") {
					t.Fatalf("finalizeSnapshotFiles with symlink %s = %v, want non-regular error", badFile, err)
				}
				for _, name := range []string{vmStateFile, memoryRangesFile} {
					if _, lerr := os.Lstat(filepath.Join(ckpt, name)); !os.IsNotExist(lerr) {
						t.Errorf("expected %s absent from ckpt after rejection, lstat err = %v", name, lerr)
					}
				}
				got, err := os.ReadFile(hostTarget)
				if err != nil || !bytes.Equal(got, origData) {
					t.Errorf("host target modified: err=%v equal=%v", err, bytes.Equal(got, origData))
				}
			})
		}
	})

	t.Run("rejects_fifo_in_stage", func(t *testing.T) {
		stage, ckpt := setupDirs(t)
		if err := os.WriteFile(filepath.Join(stage, vmStateFile), []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(filepath.Join(stage, memoryRangesFile), 0o600); err != nil {
			t.Fatal(err)
		}
		err := finalizeSnapshotFiles(t.Context(), stage, ckpt, true, false, false)
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("finalizeSnapshotFiles with FIFO = %v, want non-regular error", err)
		}
		for _, name := range []string{vmStateFile, memoryRangesFile} {
			if _, lerr := os.Lstat(filepath.Join(ckpt, name)); !os.IsNotExist(lerr) {
				t.Errorf("expected %s absent from ckpt after FIFO rejection, lstat err = %v", name, lerr)
			}
		}
	})

	t.Run("rolls_back_vmstate_on_mem_rename_error", func(t *testing.T) {
		stage, ckpt := setupDirs(t)
		srcState := filepath.Join(stage, vmStateFile)
		if err := os.WriteFile(srcState, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := finalizeSnapshotFiles(t.Context(), stage, ckpt, true, false, false); err == nil {
			t.Fatal("expected error when memory-ranges is missing")
		}
		if _, err := os.Lstat(filepath.Join(ckpt, vmStateFile)); !os.IsNotExist(err) {
			t.Errorf("expected %s rolled back out of ckpt, lstat err = %v", vmStateFile, err)
		}
	})
}

func TestTeardownActorRemovesSnapshotStageDir(t *testing.T) {
	useTempJailState(t, "000001ffffffffff")

	root := t.TempDir()
	actorRoot := filepath.Join(root, "actors", "u1")
	ckptDir := filepath.Join(root, "snapshots", "u1", "checkpoint-state")
	stageDir := snapshotStageDir(actorRoot, ckptDir)
	staleFile := filepath.Join(stageDir, "fc-snapshot-stale", memoryRangesFile)
	if err := os.MkdirAll(filepath.Dir(staleFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleFile, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	svc := &AteWorkerService{cgroupKillAvailable: true}
	actorDirs := &ateworkerpb.ActorDirs{
		RootDir:       actorRoot,
		CheckpointDir: ckptDir,
		OciBundleDir:  filepath.Join(actorRoot, "bundles"),
	}
	if err := svc.teardownActor(t.Context(), "u1", actorDirs, nil); err != nil {
		t.Fatalf("teardownActor: %v", err)
	}
	if _, err := os.Lstat(stageDir); !os.IsNotExist(err) {
		t.Errorf("expected %s removed by teardownActor, lstat err = %v", stageDir, err)
	}
}

func TestReclaimFromJail(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to chown")
	}
	dir := t.TempDir()
	disk := filepath.Join(dir, "rootfs-upper.ext4")
	shared := filepath.Join(dir, "rootfs-etc.erofs")
	for _, p := range []string{disk, shared} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chown(disk, jailUIDBase+1, jailGID); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(shared, 0, jailGID); err != nil {
		t.Fatal(err)
	}
	if err := reclaimFromJail(dir); err != nil {
		t.Fatal(err)
	}
	for p, wantGID := range map[string]uint32{disk: jailGID, shared: jailGID} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		st := info.Sys().(*syscall.Stat_t)
		if st.Uid != 0 || st.Gid != wantGID {
			t.Errorf("%s owned by %d:%d, want 0:%d", p, st.Uid, st.Gid, wantGID)
		}
	}
}

func TestCanSkipGrantGroupRead(t *testing.T) {
	tests := []struct {
		name string
		st   unix.Stat_t
		need uint32
		want bool
	}{
		{
			name: "world-readable file outside jail uid/gid",
			st:   unix.Stat_t{Uid: 0, Gid: 0, Mode: unix.S_IFREG | 0o444},
			need: 0o004,
			want: true,
		},
		{
			name: "world-readable dir outside jail uid/gid",
			st:   unix.Stat_t{Uid: 0, Gid: 0, Mode: unix.S_IFDIR | 0o555},
			need: 0o005,
			want: true,
		},
		{
			name: "jailGID missing group read denies access despite other read",
			st:   unix.Stat_t{Uid: 0, Gid: jailGID, Mode: unix.S_IFREG | 0o604},
			need: 0o004,
			want: false,
		},
		{
			name: "jailGID with group read can skip",
			st:   unix.Stat_t{Uid: 0, Gid: jailGID, Mode: unix.S_IFREG | 0o644},
			need: 0o004,
			want: true,
		},
		{
			name: "jailGID dir missing group exec denies access despite other rx",
			st:   unix.Stat_t{Uid: 0, Gid: jailGID, Mode: unix.S_IFDIR | 0o745},
			need: 0o005,
			want: false,
		},
		{
			name: "uid in jail range cannot skip",
			st:   unix.Stat_t{Uid: jailUIDBase + 1, Gid: 0, Mode: unix.S_IFREG | 0o044},
			need: 0o004,
			want: false,
		},
		{
			name: "not world-readable cannot skip",
			st:   unix.Stat_t{Uid: 0, Gid: 0, Mode: unix.S_IFREG | 0o640},
			need: 0o004,
			want: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := canSkipGrantGroupRead(&tc.st, tc.need); got != tc.want {
				t.Errorf("canSkipGrantGroupRead(%+v, 0%o) = %v, want %v", tc.st, tc.need, got, tc.want)
			}
		})
	}
}
