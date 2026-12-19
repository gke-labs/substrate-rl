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
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestFormatSparseExt4PassesE2fsck(t *testing.T) {
	e2fsck, _ := exec.LookPath("e2fsck")
	if e2fsck == "" {
		if _, err := os.Stat("/usr/sbin/e2fsck"); err == nil {
			e2fsck = "/usr/sbin/e2fsck"
		}
	}
	if e2fsck == "" {
		t.Log("e2fsck not found in PATH or /usr/sbin/e2fsck; skipping e2fsck verification")
	}
	// 200 GiB has more than 128 groups, so its group descriptor table spans
	// more than one block, the layout node-sized disks use.
	sizes := []int64{4 << 20, 129 << 20, 130 << 20, 131 << 20, 256 << 20, 257 << 20, 8 << 30, 200 << 30, 500 << 30}
	for _, size := range sizes {
		img := filepath.Join(t.TempDir(), "test.ext4")
		if err := formatSparseExt4(img, size); err != nil {
			t.Fatalf("formatSparseExt4(%d): %v", size, err)
		}
		info, err := os.Stat(img)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() <= 0 || info.Size() > size || info.Size()%ext4BlockSize != 0 {
			t.Fatalf("unexpected formatted size %d for requested %d", info.Size(), size)
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && size >= 256<<20 {
			// With SPARSE_SUPER2 (no backup superblocks) and UNINIT groups
			// (GDT_CSUM), only group 0 and the single GDT occupy blocks: even a
			// 500 GiB disk stays well under 1 MiB allocated on disk.
			const limit = int64(1 << 20)
			if allocated := st.Blocks * 512; allocated > limit {
				t.Errorf("expected compact sparse ext4 image, allocated=%d bytes for size=%d (limit=%d)", allocated, size, limit)
			}
		}
		if e2fsck != "" {
			if out, err := exec.Command(e2fsck, "-f", "-n", img).CombinedOutput(); err != nil {
				t.Fatalf("e2fsck -fn failed for size=%d: %v\n%s", size, err, out)
			}
		}
	}
}

func TestFormatSparseExt4Errors(t *testing.T) {
	for _, bad := range []int64{
		0,
		1 << 20,
		int64(0xFFFFFFFF) * ext4BlockSize,
		int64(0x100000000) * ext4BlockSize,
	} {
		if _, err := computeExt4Layout(bad); err == nil {
			t.Errorf("computeExt4Layout(%d) unexpectedly succeeded", bad)
		}
	}
	maxValid := int64(0xFFFFFFFF-(ext4BlocksPerGroup-1)) * ext4BlockSize
	layout, err := computeExt4Layout(maxValid)
	if err != nil {
		t.Fatalf("computeExt4Layout(maxValid) failed: %v", err)
	}
	if layout.numGroups == 0 || layout.gdtBlocks == 0 {
		t.Fatalf("computeExt4Layout(maxValid) overflowed: %+v", layout)
	}
	if err := formatSparseExt4(filepath.Join(t.TempDir(), "no-such-dir", "a.ext4"), 4<<20); err == nil {
		t.Error("expected error opening file in missing directory")
	}
	if err := formatSparseExt4(filepath.Join(t.TempDir(), "tiny.ext4"), 1<<20); err == nil {
		t.Error("expected error for tiny ext4")
	}
}
