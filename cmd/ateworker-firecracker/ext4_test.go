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
	sizes := []int64{4 << 20, 129 << 20, 130 << 20, 131 << 20, 256 << 20, 257 << 20, 8 << 30}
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
			if allocated := st.Blocks * 512; allocated > 4<<20 {
				t.Errorf("expected sparse ext4 image, allocated=%d bytes for size=%d", allocated, size)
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
