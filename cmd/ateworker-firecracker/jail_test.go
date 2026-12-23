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
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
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
	if j, err := newJailLaunch("", "u", "/actors/u", "/snapshots/u/checkpoint-state", "/actors/u/rootfs-upper", "k", "i", "", nil); j != nil || err != nil {
		t.Errorf("newJailLaunch without a jailer = %v, %v, want nil, nil", j, err)
	}
	j, err := newJailLaunch("/actors/u/sandbox-assets/jailer", "u", "/actors/u", "/snapshots/u/checkpoint-state", "/actors/u/rootfs-upper",
		"/actors/u/sandbox-assets/kata-kernel", "/actors/u/sandbox-assets/kata-image", "/actors/u/restore",
		[]string{"/actors/u/rootfs-upper/upper.ext4", "/cache/vmdk/abc/image.vmdk"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{kata.VMDir("u"), "/actors/u/rootfs-upper", "/snapshots/u/fc-snapshot-stage"} {
		if !slices.Contains(j.spec.rw, want) {
			t.Errorf("rw = %v, want %s", j.spec.rw, want)
		}
	}
	if got := snapshotStageDir("/actors/u", ""); got != "/actors/u/fc-snapshot-stage" {
		t.Errorf("snapshotStageDir fallback = %q, want /actors/u/fc-snapshot-stage", got)
	}
	for _, want := range []string{"/actors/u/sandbox-assets/kata-kernel", "/actors/u/sandbox-assets/kata-image", "/actors/u/restore", "/cache/vmdk/abc"} {
		if !slices.Contains(j.spec.ro, want) {
			t.Errorf("ro = %v, want %s", j.spec.ro, want)
		}
	}
	if slices.Contains(j.spec.ro, "/actors/u/rootfs-upper") {
		t.Errorf("ro = %v binds a drive already under rw", j.spec.ro)
	}
	if uid, gid := j.owner("u"); uid != jailUIDInt("u") || uid == 0 || gid != jailGID {
		t.Errorf("owner = %d:%d, want the jail's", uid, gid)
	}
	readProcStatus = func() ([]byte, error) { return []byte("CapEff:\t00000000002000db\n"), nil }
	if _, err := newJailLaunch("/actors/v/sandbox-assets/jailer", "v", "/actors/v", "/snapshots/v/checkpoint-state", "/actors/v/rootfs-upper", "k", "i", "", nil); err == nil {
		t.Error("newJailLaunch without the jailer capabilities: want an error")
	}
}

func TestFinalizeSnapshotFilesSameFSRename(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, "fc-snapshot-stage", "run1")
	ckpt := filepath.Join(root, "checkpoint-state")
	for _, d := range []string{stage, ckpt} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	srcState := filepath.Join(stage, vmStateFile)
	srcMem := filepath.Join(stage, memoryRangesFile)
	if err := os.WriteFile(srcState, []byte("vmstate"), 0o600); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16384)
	copy(buf[:4], []byte("HEAD"))
	if err := os.WriteFile(srcMem, buf, 0o600); err != nil {
		t.Fatal(err)
	}
	var srcSt syscall.Stat_t
	if err := syscall.Stat(srcMem, &srcSt); err != nil {
		t.Fatal(err)
	}
	if err := finalizeSnapshotFiles(t.Context(), stage, ckpt, true, false); err != nil {
		t.Fatalf("finalizeSnapshotFiles: %v", err)
	}
	var dstSt syscall.Stat_t
	if err := syscall.Stat(filepath.Join(ckpt, memoryRangesFile), &dstSt); err != nil {
		t.Fatal(err)
	}
	if dstSt.Ino != srcSt.Ino {
		t.Errorf("expected same-FS rename preserving inode %d, got %d", srcSt.Ino, dstSt.Ino)
	}
	if _, err := os.Stat(srcMem); !os.IsNotExist(err) {
		t.Errorf("expected staged %s to be moved away, stat err = %v", memoryRangesFile, err)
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
