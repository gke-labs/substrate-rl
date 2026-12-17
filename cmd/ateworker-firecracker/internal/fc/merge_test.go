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

package fc

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func writeSparseTestFile(t *testing.T, path string, size int64, writes map[int64][]byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	for off, data := range writes {
		if _, err := f.WriteAt(data, off); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMergeDeltaIntoBaseAndZeroOverride(t *testing.T) {
	dir := t.TempDir()
	const size = 64 * 4096
	base := filepath.Join(dir, "base")
	delta := filepath.Join(dir, "delta")

	pageA := bytes.Repeat([]byte("A"), 4096)
	pageB := bytes.Repeat([]byte("B"), 4096)
	pageC := bytes.Repeat([]byte("C"), 4096)
	pageZero := make([]byte, 4096)

	writeSparseTestFile(t, base, size, map[int64][]byte{
		0:        pageA,
		4 * 4096: pageB,
	})
	// Delta explicitly zeroes page 0 and writes page 8.
	writeSparseTestFile(t, delta, size, map[int64][]byte{
		0:        pageZero,
		8 * 4096: pageC,
	})

	if err := MergeDeltaIntoBase(context.Background(), base, delta); err != nil {
		t.Fatalf("MergeDeltaIntoBase: %v", err)
	}
	got, err := os.ReadFile(delta)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got[:4096], pageZero) {
		t.Error("expected explicit zero page in delta to overwrite base page 0")
	}
	if !bytes.Equal(got[4*4096:5*4096], pageB) {
		t.Error("expected untouched base page 4 to survive merge")
	}
	if !bytes.Equal(got[8*4096:9*4096], pageC) {
		t.Error("expected delta page 8 in merged output")
	}
}

func TestMergeSparseOverlayPreservesBase(t *testing.T) {
	dir := t.TempDir()
	const size = 16 * 4096
	base := filepath.Join(dir, "base")
	delta := filepath.Join(dir, "delta")
	out := filepath.Join(dir, "out")

	pageA := bytes.Repeat([]byte("A"), 4096)
	pageB := bytes.Repeat([]byte("B"), 4096)
	writeSparseTestFile(t, base, size, map[int64][]byte{0: pageA})
	writeSparseTestFile(t, delta, size, map[int64][]byte{0: pageB})

	if err := MergeSparseOverlay(context.Background(), base, delta, out); err != nil {
		t.Fatalf("MergeSparseOverlay: %v", err)
	}
	baseAfter, _ := os.ReadFile(base)
	if !bytes.Equal(baseAfter[:4096], pageA) {
		t.Error("MergeSparseOverlay mutated base file")
	}
	outBytes, _ := os.ReadFile(out)
	if !bytes.Equal(outBytes[:4096], pageB) {
		t.Error("MergeSparseOverlay did not overlay delta")
	}
}

func TestCopyExtentsPreservesZeroDataPage(t *testing.T) {
	dir := t.TempDir()
	const size = 8 * 4096
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	base := filepath.Join(dir, "base")

	writeSparseTestFile(t, base, size, map[int64][]byte{0: bytes.Repeat([]byte("X"), 4096)})
	writeSparseTestFile(t, src, size, map[int64][]byte{0: make([]byte, 4096)})

	if err := CopyExtents(context.Background(), src, dst); err != nil {
		t.Fatalf("CopyExtents: %v", err)
	}
	if err := MergeDeltaIntoBase(context.Background(), base, dst); err != nil {
		t.Fatalf("MergeDeltaIntoBase: %v", err)
	}
	got, _ := os.ReadFile(dst)
	if !bytes.Equal(got[:4096], make([]byte, 4096)) {
		t.Error("CopyExtents dropped explicit zero page")
	}
}

func TestWriteNonZeroAndCopySparseErrors(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	other := filepath.Join(dir, "other")

	// Pattern: zero block, two non-zero blocks, zero block, non-zero unaligned tail.
	buf := make([]byte, 4*4096+123)
	copy(buf[4096:3*4096], bytes.Repeat([]byte("Z"), 2*4096))
	copy(buf[4*4096:], bytes.Repeat([]byte("T"), 123))
	if err := os.WriteFile(src, buf, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CopySparseFile(context.Background(), src, dst); err != nil {
		t.Fatalf("CopySparseFile: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, buf) {
		t.Fatalf("CopySparseFile content mismatch: err=%v len=%d want=%d", err, len(got), len(buf))
	}

	// Size mismatch fails cleanly.
	if err := os.WriteFile(other, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := MergeDeltaIntoBase(context.Background(), src, other); err == nil {
		t.Error("expected size mismatch error")
	}
	if err := MergeSparseOverlay(context.Background(), filepath.Join(dir, "missing"), other, dst); err == nil {
		t.Error("expected missing base error")
	}
}

func fileBlocks(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Sys().(*syscall.Stat_t).Blocks
}

func TestPunchZeroPagesReclaimsBlocks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mem")
	const pages = 64
	buf := make([]byte, pages*4096)
	// Keep pages 0 and 63 non-zero; pages 1..62 are explicitly written zeros.
	copy(buf[:4096], bytes.Repeat([]byte("A"), 4096))
	copy(buf[63*4096:], bytes.Repeat([]byte("Z"), 4096))
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		t.Fatal(err)
	}
	before := fileBlocks(t, path)
	if err := PunchZeroPages(context.Background(), path); err != nil {
		t.Fatalf("PunchZeroPages: %v", err)
	}
	after := fileBlocks(t, path)
	if after >= before {
		t.Errorf("expected allocated blocks to drop after punching zero pages: before=%d after=%d", before, after)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, buf) {
		t.Fatalf("content mismatch after PunchZeroPages: err=%v len=%d", err, len(got))
	}
}

func TestMergeDeltaIntoBasePunchesZeroOverrideBlocks(t *testing.T) {
	dir := t.TempDir()
	const pages = 64
	base := filepath.Join(dir, "base")
	delta := filepath.Join(dir, "delta")

	// Base has 64 non-zero pages.
	if err := os.WriteFile(base, bytes.Repeat([]byte("X"), pages*4096), 0o600); err != nil {
		t.Fatal(err)
	}
	before := fileBlocks(t, base)
	// Delta explicitly zeroes pages 1..62 while leaving pages 0 and 63 untouched.
	writeSparseTestFile(t, delta, pages*4096, map[int64][]byte{
		4096: make([]byte, 62*4096),
	})
	if err := MergeDeltaIntoBase(context.Background(), base, delta); err != nil {
		t.Fatalf("MergeDeltaIntoBase: %v", err)
	}
	after := fileBlocks(t, delta)
	if after >= before {
		t.Errorf("expected merged delta to reclaim blocks for zeroed pages: before=%d after=%d", before, after)
	}
	got, err := os.ReadFile(delta)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got[:4096], bytes.Repeat([]byte("X"), 4096)) {
		t.Error("page 0 did not preserve base data")
	}
	if !bytes.Equal(got[4096:63*4096], make([]byte, 62*4096)) {
		t.Error("pages 1..62 were not zeroed")
	}
	if !bytes.Equal(got[63*4096:], bytes.Repeat([]byte("X"), 4096)) {
		t.Error("page 63 did not preserve base data")
	}
}

func TestWriteOrPunchExtentUnalignedPrefixPunchesFollowingZeroBlocks(t *testing.T) {
	dir := t.TempDir()
	const pages = 64
	path := filepath.Join(dir, "dst")

	// Start with 64 non-zero pages so allocated blocks are measurable.
	initial := bytes.Repeat([]byte("X"), pages*4096)
	if err := os.WriteFile(path, initial, 0o600); err != nil {
		t.Fatal(err)
	}
	before := fileBlocks(t, path)

	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	// Write an extent starting at an unaligned offset (100):
	//   [100, 4096):     non-zero prefix ('Y')
	//   [4096, 63*4096): 62 aligned zero pages (must be hole-punched)
	//   [63*4096, 63*4096+500): non-zero tail ('Z')
	const startOff = 100
	prefixLen := 4096 - startOff
	zeroLen := 62 * 4096
	tailLen := 500
	p := make([]byte, prefixLen+zeroLen+tailLen)
	copy(p[:prefixLen], bytes.Repeat([]byte("Y"), prefixLen))
	copy(p[prefixLen+zeroLen:], bytes.Repeat([]byte("Z"), tailLen))

	canPunch := true
	if err := writeOrPunchExtent(f, int(f.Fd()), p, startOff, &canPunch); err != nil {
		t.Fatalf("writeOrPunchExtent: %v", err)
	}
	after := fileBlocks(t, path)
	if after >= before {
		t.Errorf("expected allocated blocks to drop after unaligned writeOrPunchExtent: before=%d after=%d", before, after)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := append([]byte(nil), initial...)
	copy(want[startOff:], p)
	if !bytes.Equal(got, want) {
		t.Fatal("content mismatch after unaligned writeOrPunchExtent")
	}
}
