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
	if got := unsafe.Offsetof(fsDiskQuota{}.RTBHardlimit); got != 72 {
		t.Fatalf("offsetof(fsDiskQuota.RTBHardlimit) = %d, want 72", got)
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
	if got := unsafe.Offsetof(ifDqblk{}.Valid); got != 64 {
		t.Fatalf("offsetof(ifDqblk.Valid) = %d, want 64", got)
	}
}

type fakeQuotaOps struct {
	probeErr error
	tagErr   error
	limitErr error
	tagged   map[string]uint32
	limits   map[uint32]int64
}

func newFakeQuotaOps() *fakeQuotaOps {
	return &fakeQuotaOps{
		tagged: map[string]uint32{},
		limits: map[uint32]int64{},
	}
}

func (f *fakeQuotaOps) probe(string) error { return f.probeErr }

func (f *fakeQuotaOps) setDirTreeProjectID(dir string, projID uint32) error {
	if f.tagErr != nil {
		return f.tagErr
	}
	f.tagged[dir] = projID
	return nil
}

func (f *fakeQuotaOps) setProjectLimit(_ string, projID uint32, limitBytes int64) error {
	if f.limitErr != nil {
		return f.limitErr
	}
	f.limits[projID] = limitBytes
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

	// Release actor-1 zeroes its quota and frees its claim files.
	if err := mgr.ReleaseActor("actor-1"); err != nil {
		t.Fatalf("ReleaseActor: %v", err)
	}
	if got := ops.limits[pidUpper]; got != 0 {
		t.Fatalf("limit after release = %d, want 0", got)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "keys", "actor-1+all")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected key claim removed, stat err=%v", err)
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
