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
	"path/filepath"
	"syscall"
	"testing"
)

func TestClampBlockDiskBytes(t *testing.T) {
	for _, tc := range []struct{ in, want int64 }{
		{0, fallbackBlockDiskBytes},
		{1 << 30, fallbackBlockDiskBytes},
		{200<<30 + 12345, 200 << 30},
		{1 << 50, maxBlockDiskBytes},
	} {
		if got := clampBlockDiskBytes(tc.in); got != tc.want {
			t.Errorf("clampBlockDiskBytes(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
	if _, err := computeExt4Layout(maxBlockDiskBytes); err != nil {
		t.Errorf("computeExt4Layout(maxBlockDiskBytes): %v", err)
	}
}

func TestNodeDiskBytes(t *testing.T) {
	if got := nodeDiskBytes(t.TempDir()); got < fallbackBlockDiskBytes || got%(1<<20) != 0 {
		t.Errorf("nodeDiskBytes = %d, want a whole number of MiB >= %d", got, fallbackBlockDiskBytes)
	}
	if got := nodeDiskBytes(filepath.Join(t.TempDir(), "missing")); got != fallbackBlockDiskBytes {
		t.Errorf("nodeDiskBytes(missing) = %d, want %d", got, fallbackBlockDiskBytes)
	}
}

// A node-sized disk must stay cheap: only metadata is allocated.
func TestLargeSparseExt4AllocatesLittle(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big.ext4")
	if err := formatSparseExt4(p, 200<<30); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() < 199<<30 {
		t.Errorf("apparent size %d, want about 200 GiB", info.Size())
	}
	if alloc := info.Sys().(*syscall.Stat_t).Blocks * 512; alloc > 64<<20 {
		t.Errorf("allocated %d bytes, want under 64 MiB", alloc)
	}
}
