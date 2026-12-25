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

package localstorage

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"unsafe"
)

func TestQuotaABIStructSizes(t *testing.T) {
	if got := unsafe.Sizeof(fsxattr{}); got != 28 {
		t.Fatalf("sizeof(fsxattr) = %d, want 28", got)
	}
	if got := unsafe.Sizeof(fsDiskQuota{}); got != 112 {
		t.Fatalf("sizeof(fsDiskQuota) = %d, want 112", got)
	}
	if got := unsafe.Offsetof(fsDiskQuota{}.BlkHardlimit); got != 8 {
		t.Fatalf("offsetof(fsDiskQuota.BlkHardlimit) = %d, want 8", got)
	}
	if got := unsafe.Offsetof(fsDiskQuota{}.Bcount); got != 40 {
		t.Fatalf("offsetof(fsDiskQuota.Bcount) = %d, want 40", got)
	}
	if got := unsafe.Offsetof(fsDiskQuota{}.Icount); got != 48 {
		t.Fatalf("offsetof(fsDiskQuota.Icount) = %d, want 48", got)
	}
	if got := unsafe.Offsetof(fsDiskQuota{}.RTBHardlimit); got != 72 {
		t.Fatalf("offsetof(fsDiskQuota.RTBHardlimit) = %d, want 72", got)
	}
	if got := unsafe.Offsetof(fsDiskQuota{}.RTBcount); got != 88 {
		t.Fatalf("offsetof(fsDiskQuota.RTBcount) = %d, want 88", got)
	}
	if got := unsafe.Sizeof(fsQuotaStat{}); got != 80 {
		t.Fatalf("sizeof(fsQuotaStat) = %d, want 80", got)
	}
	if got := unsafe.Offsetof(fsQuotaStat{}.Flags); got != 2 {
		t.Fatalf("offsetof(fsQuotaStat.Flags) = %d, want 2", got)
	}
	if got := unsafe.Sizeof(ifDqblk{}); got != 72 {
		t.Fatalf("sizeof(ifDqblk) = %d, want 72", got)
	}
	if got := unsafe.Offsetof(ifDqblk{}.Curspace); got != 16 {
		t.Fatalf("offsetof(ifDqblk.Curspace) = %d, want 16", got)
	}
	if got := unsafe.Offsetof(ifDqblk{}.Curinodes); got != 40 {
		t.Fatalf("offsetof(ifDqblk.Curinodes) = %d, want 40", got)
	}
	if got := unsafe.Offsetof(ifDqblk{}.Valid); got != 64 {
		t.Fatalf("offsetof(ifDqblk.Valid) = %d, want 64", got)
	}
}

type fakeQuotaOps struct {
	probeErr error
	usageErr error
	tagErr   error
	limitErr error
	devs     map[string]uint64
	inUse    map[uint32]bool
	tagged   map[string]uint32
	limits   map[uint32]int64
	limitDir map[uint32]string
}

func newFakeQuotaOps() *fakeQuotaOps {
	return &fakeQuotaOps{
		devs:     map[string]uint64{},
		inUse:    map[uint32]bool{},
		tagged:   map[string]uint32{},
		limits:   map[uint32]int64{},
		limitDir: map[uint32]string{},
	}
}

func (f *fakeQuotaOps) deviceID(dir string) (uint64, error) {
	if dev, ok := f.devs[dir]; ok {
		return dev, nil
	}
	return 1, nil
}

func (f *fakeQuotaOps) probe(string) error { return f.probeErr }

func (f *fakeQuotaOps) projectHasUsage(_ string, projID uint32) (bool, error) {
	if f.usageErr != nil {
		return false, f.usageErr
	}
	return f.inUse[projID], nil
}

func (f *fakeQuotaOps) setDirTreeProjectID(dir string, projID uint32) error {
	if f.tagErr != nil {
		return f.tagErr
	}
	f.tagged[dir] = projID
	return nil
}

func (f *fakeQuotaOps) setProjectLimit(dir string, projID uint32, limitBytes int64) error {
	if f.limitErr != nil {
		return f.limitErr
	}
	f.limits[projID] = limitBytes
	f.limitDir[projID] = dir
	return nil
}

func TestQuotaManagerApplyAndRelease(t *testing.T) {
	stateDir := t.TempDir()
	actorDir := t.TempDir()
	upper := filepath.Join(actorDir, "rootfs-upper")
	durable := filepath.Join(actorDir, "durable-dir")

	ops := newFakeQuotaOps()
	mgr := newQuotaManager(stateDir, ops)

	if err := mgr.ApplyDirectoryQuota("actor-1", "all", []string{upper, durable}, 64<<20); err != nil {
		t.Fatalf("ApplyDirectoryQuota: %v", err)
	}
	pidUpper := ops.tagged[upper]
	pidDurable := ops.tagged[durable]
	if pidUpper == 0 || pidUpper != pidDurable {
		t.Fatalf("expected shared non-zero project ID, got upper=%d durable=%d", pidUpper, pidDurable)
	}
	if got := ops.limits[pidUpper]; got != 64<<20 {
		t.Fatalf("limit for %d = %d, want %d", pidUpper, got, int64(64<<20))
	}

	// Re-applying for the same actor and slot reuses the project ID and updates the limit.
	if err := mgr.ApplyDirectoryQuota("actor-1", "all", []string{upper, durable}, 128<<20); err != nil {
		t.Fatalf("second ApplyDirectoryQuota: %v", err)
	}
	if ops.tagged[upper] != pidUpper {
		t.Fatalf("expected reused project ID %d, got %d", pidUpper, ops.tagged[upper])
	}
	if got := ops.limits[pidUpper]; got != 128<<20 {
		t.Fatalf("updated limit = %d, want %d", got, int64(128<<20))
	}

	// Second actor gets a distinct project ID.
	other := filepath.Join(t.TempDir(), "rootfs-upper")
	if err := mgr.ApplyDirectoryQuota("actor-2", "all", []string{other}, 32<<20); err != nil {
		t.Fatalf("ApplyDirectoryQuota actor-2: %v", err)
	}
	if ops.tagged[other] == pidUpper {
		t.Fatalf("actor-2 collided with actor-1 project ID %d", pidUpper)
	}

	// Release actor-2 even after its target directory has already been removed.
	pidOther := ops.tagged[other]
	if err := os.RemoveAll(other); err != nil {
		t.Fatal(err)
	}
	if err := mgr.ReleaseActor("actor-2"); err != nil {
		t.Fatalf("ReleaseActor actor-2 after dir removal: %v", err)
	}
	if got := ops.limits[pidOther]; got != 0 {
		t.Fatalf("actor-2 limit after release = %d, want 0", got)
	}

	// Release actor-1 after removing upper prefers the surviving durable dir,
	// zeroes its quota, and leaves no claim or temp files behind.
	if err := os.RemoveAll(upper); err != nil {
		t.Fatal(err)
	}
	if err := mgr.ReleaseActor("actor-1"); err != nil {
		t.Fatalf("ReleaseActor: %v", err)
	}
	if got := ops.limits[pidUpper]; got != 0 {
		t.Fatalf("limit after release = %d, want 0", got)
	}
	if got := ops.limitDir[pidUpper]; got != durable {
		t.Fatalf("clear dir = %q, want surviving sibling %q", got, durable)
	}
	for _, sub := range []string{"keys", "ids"} {
		entries, err := os.ReadDir(filepath.Join(stateDir, sub))
		if err != nil {
			t.Fatalf("ReadDir(%s): %v", sub, err)
		}
		if len(entries) != 0 {
			t.Fatalf("expected empty %s dir after release, got %d entries", sub, len(entries))
		}
	}
}

func TestQuotaManagerRejectsCrossDevicePool(t *testing.T) {
	stateDir := t.TempDir()
	actorDir := t.TempDir()
	upper := filepath.Join(actorDir, "rootfs-upper")
	durable := filepath.Join(actorDir, "durable-dir")

	ops := newFakeQuotaOps()
	ops.devs[upper] = 1
	ops.devs[durable] = 2
	mgr := newQuotaManager(stateDir, ops)

	err := mgr.ApplyDirectoryQuota("actor-1", "all", []string{upper, durable}, 64<<20)
	if !errors.Is(err, ErrProjectQuotaUnsupported) {
		t.Fatalf("got err %v, want ErrProjectQuotaUnsupported", err)
	}
	if _, statErr := os.Stat(filepath.Join(stateDir, "keys")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected no claim files created, stat err=%v", statErr)
	}
}

func TestQuotaManagerSkipsProjectIDWithRemainingUsage(t *testing.T) {
	stateDir := t.TempDir()
	ops := newFakeQuotaOps()
	mgr := newQuotaManager(stateDir, ops)

	dir1 := filepath.Join(t.TempDir(), "upper-1")
	if err := mgr.ApplyDirectoryQuota("actor-1", "all", []string{dir1}, 16<<20); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	pid1 := ops.tagged[dir1]
	ops.inUse[pid1] = true

	// Re-applying while still claimed keeps the actor's own project ID.
	if err := mgr.ApplyDirectoryQuota("actor-1", "all", []string{dir1}, 32<<20); err != nil {
		t.Fatalf("re-apply while claimed: %v", err)
	}
	if ops.tagged[dir1] != pid1 {
		t.Fatalf("re-apply changed projID from %d to %d", pid1, ops.tagged[dir1])
	}

	// Release while tagged files remain charged; a fresh claim with the same
	// hash must skip pid1 without leaving an ids/<pid1> file behind.
	if err := mgr.ReleaseActor("actor-1"); err != nil {
		t.Fatalf("release actor-1: %v", err)
	}
	dir2 := filepath.Join(t.TempDir(), "upper-2")
	if err := mgr.ApplyDirectoryQuota("actor-1", "all", []string{dir2}, 16<<20); err != nil {
		t.Fatalf("apply while pid1 busy: %v", err)
	}
	pid2 := ops.tagged[dir2]
	if pid2 == pid1 {
		t.Fatalf("reused project ID %d while usage remained non-zero", pid1)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "ids", strconv.FormatUint(uint64(pid1), 10))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected skipped id %d not to stay claimed, stat err=%v", pid1, err)
	}

	// Once usage drains to zero, pid1 is eligible for reuse again.
	if err := mgr.ReleaseActor("actor-1"); err != nil {
		t.Fatalf("release pid2: %v", err)
	}
	ops.inUse[pid1] = false
	dir3 := filepath.Join(t.TempDir(), "upper-3")
	if err := mgr.ApplyDirectoryQuota("actor-1", "all", []string{dir3}, 16<<20); err != nil {
		t.Fatalf("apply after drain: %v", err)
	}
	if ops.tagged[dir3] != pid1 {
		t.Fatalf("got projID %d after drain, want %d", ops.tagged[dir3], pid1)
	}

	// A usage probe error fails closed and leaves no claim behind.
	if err := mgr.ReleaseActor("actor-1"); err != nil {
		t.Fatalf("release pid1: %v", err)
	}
	ops.usageErr = errors.New("quotactl failed")
	if err := mgr.ApplyDirectoryQuota("actor-1", "all", []string{dir3}, 16<<20); !errors.Is(err, ops.usageErr) {
		t.Fatalf("got err %v, want %v", err, ops.usageErr)
	}
	for _, sub := range []string{"keys", "ids"} {
		entries, err := os.ReadDir(filepath.Join(stateDir, sub))
		if err != nil {
			t.Fatalf("ReadDir(%s): %v", sub, err)
		}
		if len(entries) != 0 {
			t.Fatalf("expected 0 leaked claim files in %s, got %d", sub, len(entries))
		}
	}
}

func TestQuotaManagerUnsupportedProbe(t *testing.T) {
	ops := newFakeQuotaOps()
	ops.probeErr = ErrProjectQuotaUnsupported
	mgr := newQuotaManager(t.TempDir(), ops)

	err := mgr.ApplyDirectoryQuota("actor-1", "all", []string{filepath.Join(t.TempDir(), "upper")}, 16<<20)
	if !errors.Is(err, ErrProjectQuotaUnsupported) {
		t.Fatalf("got err %v, want ErrProjectQuotaUnsupported", err)
	}
}

func TestQuotaManagerCleansUpFreshClaimOnApplyError(t *testing.T) {
	stateDir := t.TempDir()
	ops := newFakeQuotaOps()
	ops.tagErr = ErrProjectQuotaUnsupported
	mgr := newQuotaManager(stateDir, ops)

	err := mgr.ApplyDirectoryQuota("actor-1", "all", []string{filepath.Join(t.TempDir(), "upper")}, 16<<20)
	if !errors.Is(err, ErrProjectQuotaUnsupported) {
		t.Fatalf("got err %v, want ErrProjectQuotaUnsupported", err)
	}
	for _, sub := range []string{"keys", "ids"} {
		entries, err := os.ReadDir(filepath.Join(stateDir, sub))
		if err != nil {
			t.Fatalf("ReadDir(%s): %v", sub, err)
		}
		if len(entries) != 0 {
			t.Fatalf("expected 0 leaked claim files in %s, got %d", sub, len(entries))
		}
	}
}

func TestQuotaManagerRejectsUnsafeTokens(t *testing.T) {
	mgr := newQuotaManager(t.TempDir(), newFakeQuotaOps())
	dir := filepath.Join(t.TempDir(), "upper")
	for _, bad := range []string{"", ".", "..", "../x", "a/b", "a+b"} {
		if err := mgr.ApplyDirectoryQuota(bad, "all", []string{dir}, 16<<20); err == nil {
			t.Errorf("expected error for actorUID %q", bad)
		}
		if err := mgr.ApplyDirectoryQuota("actor-1", bad, []string{dir}, 16<<20); err == nil {
			t.Errorf("expected error for slot %q", bad)
		}
	}
}

func TestParseMountInfo(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "mountinfo-*")
	if err != nil {
		t.Fatal(err)
	}
	content := "" +
		"25 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n" +
		"99 25 259:0 / /var/lib/ate rw,relatime shared:2 - xfs /dev/nvme0n1 rw,attr2,inode64,prjquota\n"
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	opts, src, ok := parseMountInfo(f, "259:0", "/var/lib/ate/actors/abc/rootfs-upper")
	if !ok || src != "/dev/nvme0n1" || !hasMountOpt(opts, "prjquota") {
		t.Fatalf("parseMountInfo = (%q, %q, %v), want prjquota on /dev/nvme0n1", opts, src, ok)
	}
}
