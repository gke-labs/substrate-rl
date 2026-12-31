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

// FORK-ONLY(substrate-rl): differential property and fuzz tests for sparse file merging.

package fc

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"go.ate.dev/substrate/internal/leakcheck"
	"golang.org/x/sys/unix"
	"pgregory.net/rapid"
)

// Block kinds encoded by each spec byte (mod 4):
//
//	0: hole (unwritten)
//	1: explicit all-zero data extent (must overwrite non-zero base pages)
//	2: uniform non-zero byte
//	3: mostly-zero block with a single non-zero byte at the end
func materializeBlockSpec(tb rapid.TB, path string, spec []byte, tailLen int, tailTag byte) []byte {
	tb.Helper()
	total := len(spec)*sparseBlock + tailLen
	dense := make([]byte, total)

	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		tb.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(int64(total)); err != nil {
		tb.Fatal(err)
	}

	writeChunk := func(off, length int, tag byte) {
		if length == 0 || tag%4 == 0 {
			return
		}
		buf := make([]byte, length)
		fill := tag | 1
		switch tag % 4 {
		case 1:
			// Explicit all-zero data extent.
		case 2:
			for i := range buf {
				buf[i] = fill
			}
		case 3:
			buf[length-1] = fill
		}
		if _, err := f.WriteAt(buf, int64(off)); err != nil {
			tb.Fatal(err)
		}
		copy(dense[off:off+length], buf)
	}

	for i, tag := range spec {
		writeChunk(i*sparseBlock, sparseBlock, tag)
	}
	if tailLen > 0 {
		writeChunk(len(spec)*sparseBlock, tailLen, tailTag)
	}
	if err := f.Close(); err != nil {
		tb.Fatal(err)
	}
	return dense
}

// expectedOverlay computes the dense oracle using the kernel's actual
// SEEK_DATA/SEEK_HOLE extents on deltaPath, so filesystem block granularity
// (including filesystems with >4 KiB blocks or no sparse support) matches the
// real data extents, while also asserting every explicitly written block (and
// tail) in deltaSpec is treated as data.
func expectedOverlay(tb rapid.TB, baseDense, deltaDense []byte, deltaPath string, deltaSpec []byte, tailLen int, deltaTailTag byte) []byte {
	tb.Helper()
	want := bytes.Clone(baseDense)
	f, err := os.Open(deltaPath)
	if err != nil {
		tb.Fatal(err)
	}
	defer f.Close()

	fd := int(f.Fd())
	size := int64(len(deltaDense))
	for off := int64(0); off < size; {
		ds, err := unix.Seek(fd, off, unix.SEEK_DATA)
		if errors.Is(err, unix.ENXIO) {
			break
		}
		if err != nil {
			tb.Fatalf("oracle SEEK_DATA: %v", err)
		}
		de, err := unix.Seek(fd, ds, unix.SEEK_HOLE)
		if err != nil {
			tb.Fatalf("oracle SEEK_HOLE: %v", err)
		}
		copy(want[ds:de], deltaDense[ds:de])
		off = de
	}
	// Every explicitly written delta block (including all-zero) must overwrite base.
	for i, tag := range deltaSpec {
		if tag%4 != 0 {
			start := i * sparseBlock
			copy(want[start:start+sparseBlock], deltaDense[start:start+sparseBlock])
		}
	}
	if tailLen > 0 && deltaTailTag%4 != 0 {
		start := len(deltaSpec) * sparseBlock
		copy(want[start:start+tailLen], deltaDense[start:start+tailLen])
	}
	return want
}

func fsSupports4KHoles(tb rapid.TB, dir string) bool {
	tb.Helper()
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		tb.Fatalf("statfs(%q): %v", dir, err)
	}
	return st.Bsize > 0 && sparseBlock%int(st.Bsize) == 0
}

func assertAlignedZeroBlocksAreHoles(tb rapid.TB, path string, dense []byte, startOff, endOff int64) {
	tb.Helper()
	f, err := os.Open(path)
	if err != nil {
		tb.Fatal(err)
	}
	defer f.Close()

	first := startOff
	if rem := first % sparseBlock; rem != 0 {
		first += sparseBlock - rem
	}
	fd := int(f.Fd())
	for b := first; b+sparseBlock <= endOff; b += sparseBlock {
		if !bytes.Equal(dense[b:b+sparseBlock], zeroBlock) {
			continue
		}
		ds, err := unix.Seek(fd, b, unix.SEEK_DATA)
		if errors.Is(err, unix.ENXIO) {
			return
		}
		if err != nil {
			tb.Fatalf("SEEK_DATA(%s, %d): %v", filepath.Base(path), b, err)
		}
		if ds < b+sparseBlock {
			tb.Fatalf("%s: expected hole at [%d, %d), SEEK_DATA returned %d", filepath.Base(path), b, b+sparseBlock, ds)
		}
	}
}

func fileInode(tb rapid.TB, path string) uint64 {
	tb.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		tb.Fatal(err)
	}
	return fi.Sys().(*syscall.Stat_t).Ino
}

type mergeCaseOpts struct {
	baseTailTag  byte
	deltaTailTag byte
	hardlinkBase bool
	outIsDelta   bool
	checkHoles   bool
}

func runMergeDifferential(tb rapid.TB, dir string, baseSpec, deltaSpec []byte, tailLen int, opts mergeCaseOpts) {
	tb.Helper()
	basePath := filepath.Join(dir, "base")
	baseSibling := filepath.Join(dir, "base-sibling")
	deltaPath := filepath.Join(dir, "delta")
	deltaCopy := filepath.Join(dir, "delta-copy")
	sparseCopy := filepath.Join(dir, "base-sparse")
	densePath := filepath.Join(dir, "dense-want")
	outPath := filepath.Join(dir, "out")
	if opts.outIsDelta {
		outPath = deltaCopy
	}

	baseDense := materializeBlockSpec(tb, basePath, baseSpec, tailLen, opts.baseTailTag)
	deltaDense := materializeBlockSpec(tb, deltaPath, deltaSpec, tailLen, opts.deltaTailTag)
	want := expectedOverlay(tb, baseDense, deltaDense, deltaPath, deltaSpec, tailLen, opts.deltaTailTag)
	check4K := opts.checkHoles && fsSupports4KHoles(tb, dir)

	before, err := leakcheck.Snapshot(leakcheck.WithFDsOnly())
	if err != nil {
		tb.Fatalf("leakcheck baseline snapshot: %v", err)
	}
	defer func() {
		after, snapErr := leakcheck.Snapshot(leakcheck.WithFDsOnly())
		if snapErr != nil {
			tb.Fatalf("leakcheck post snapshot: %v", snapErr)
		}
		if leaks := before.Diff(after); len(leaks) > 0 {
			tb.Errorf("leaked OS resources:\n  %s", strings.Join(leaks, "\n  "))
		}
	}()

	ctx := context.Background()
	if err := CopySparseFile(ctx, basePath, sparseCopy); err != nil {
		tb.Fatalf("CopySparseFile: %v", err)
	}
	if got, err := os.ReadFile(sparseCopy); err != nil || !bytes.Equal(got, baseDense) {
		tb.Fatalf("CopySparseFile mismatch: err=%v len=%d want=%d", err, len(got), len(baseDense))
	}
	if check4K {
		assertAlignedZeroBlocksAreHoles(tb, sparseCopy, baseDense, 0, int64(len(baseDense)))
	}

	if err := CopyExtents(ctx, deltaPath, deltaCopy); err != nil {
		tb.Fatalf("CopyExtents: %v", err)
	}
	if err := MergeSparseOverlay(ctx, basePath, deltaCopy, outPath); err != nil {
		tb.Fatalf("MergeSparseOverlay: %v", err)
	}
	if _, err := os.Lstat(outPath + ".merge.tmp"); !errors.Is(err, os.ErrNotExist) {
		tb.Fatalf("leftover .merge.tmp after MergeSparseOverlay: err=%v", err)
	}
	if got, err := os.ReadFile(outPath); err != nil || !bytes.Equal(got, want) {
		tb.Fatalf("MergeSparseOverlay mismatch: err=%v len=%d want=%d", err, len(got), len(want))
	}
	if gotBase, err := os.ReadFile(basePath); err != nil || !bytes.Equal(gotBase, baseDense) {
		tb.Fatalf("MergeSparseOverlay mutated base: err=%v", err)
	}

	// Test PunchZeroPages on a freshly allocated dense copy so all-zero pages
	// start as real data extents rather than holes already left by merging.
	if err := os.WriteFile(densePath, want, 0o600); err != nil {
		tb.Fatal(err)
	}
	punchErr := PunchZeroPages(ctx, densePath)
	if punchErr != nil && !errors.Is(punchErr, unix.EOPNOTSUPP) && !errors.Is(punchErr, unix.ENOSYS) {
		tb.Fatalf("PunchZeroPages: %v", punchErr)
	}
	if got, err := os.ReadFile(densePath); err != nil || !bytes.Equal(got, want) {
		tb.Fatalf("PunchZeroPages changed bytes: err=%v", err)
	}
	if check4K && punchErr == nil {
		assertAlignedZeroBlocksAreHoles(tb, densePath, want, 0, int64(len(want)))
		assertAlignedZeroBlocksAreHoles(tb, outPath, want, 0, int64(len(want)))
	}

	if opts.hardlinkBase {
		if err := os.Link(basePath, baseSibling); err != nil {
			tb.Fatal(err)
		}
	}
	if err := MergeDeltaIntoBase(ctx, basePath, deltaPath); err != nil {
		tb.Fatalf("MergeDeltaIntoBase: %v", err)
	}
	if got, err := os.ReadFile(deltaPath); err != nil || !bytes.Equal(got, want) {
		tb.Fatalf("MergeDeltaIntoBase mismatch: err=%v len=%d want=%d", err, len(got), len(want))
	}
	if opts.hardlinkBase {
		if gotSib, err := os.ReadFile(baseSibling); err != nil || !bytes.Equal(gotSib, baseDense) {
			tb.Fatalf("MergeDeltaIntoBase mutated hard-linked base (Nlink > 1): err=%v", err)
		}
		if fileInode(tb, deltaPath) == fileInode(tb, baseSibling) {
			tb.Fatal("MergeDeltaIntoBase linked delta to shared base inode when Nlink > 1")
		}
	} else if fileInode(tb, deltaPath) != fileInode(tb, basePath) {
		tb.Fatal("MergeDeltaIntoBase did not merge in place when Nlink == 1")
	}
}

func FuzzMergeSparseOverlay(f *testing.F) {
	f.Add([]byte{}, []byte{}, uint16(0))
	f.Add([]byte{}, []byte{}, uint16(137))
	f.Add([]byte{2, 2, 0, 3}, []byte{1, 0, 2, 1}, uint16(0))
	f.Add([]byte{2, 6, 10, 14, 0, 3}, []byte{0, 1, 1, 3, 1, 0}, uint16(4095))
	f.Add([]byte{1, 1, 1}, []byte{0, 0, 0}, uint16(1))

	f.Fuzz(func(t *testing.T, baseSpec, deltaSpec []byte, rawTail uint16) {
		const maxBlocks = 16
		n := min(max(len(baseSpec), len(deltaSpec)), maxBlocks)
		b := make([]byte, n)
		d := make([]byte, n)
		copy(b, baseSpec)
		copy(d, deltaSpec)
		tailTag := func(spec []byte, salt byte) byte {
			if len(spec) > 0 {
				return spec[len(spec)-1] ^ salt
			}
			return byte(rawTail) ^ salt
		}
		runMergeDifferential(t, t.TempDir(), b, d, int(rawTail%sparseBlock), mergeCaseOpts{
			baseTailTag:  tailTag(b, 0x55),
			deltaTailTag: tailTag(d, 0x33),
			hardlinkBase: rawTail&0x8000 != 0,
			outIsDelta:   rawTail&0x4000 != 0,
		})
	})
}

func TestPropertyMergeSparseOverlayAndUnalignedPunch(t *testing.T) {
	t.Run("overlay_and_punch", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			n := rapid.IntRange(0, 20).Draw(rt, "blocks")
			baseSpec := rapid.SliceOfN(rapid.Byte(), n, n).Draw(rt, "baseSpec")
			deltaSpec := rapid.SliceOfN(rapid.Byte(), n, n).Draw(rt, "deltaSpec")
			tail := rapid.IntRange(0, sparseBlock-1).Draw(rt, "tail")
			opts := mergeCaseOpts{
				baseTailTag:  rapid.Byte().Draw(rt, "baseTailTag"),
				deltaTailTag: rapid.Byte().Draw(rt, "deltaTailTag"),
				hardlinkBase: rapid.Bool().Draw(rt, "hardlinkBase"),
				outIsDelta:   rapid.Bool().Draw(rt, "outIsDelta"),
				checkHoles:   true,
			}
			runMergeDifferential(rt, t.TempDir(), baseSpec, deltaSpec, tail, opts)
		})
	})

	t.Run("unaligned_write_or_punch", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "dst")
		check4K := fsSupports4KHoles(t, dir)
		rapid.Check(t, func(rt *rapid.T) {
			const fileSize = 8 * sparseBlock
			initial := bytes.Repeat([]byte{0xAB}, fileSize)
			if err := os.WriteFile(path, initial, 0o600); err != nil {
				rt.Fatal(err)
			}
			off := rapid.OneOf(
				rapid.Just(0),
				rapid.Map(rapid.IntRange(0, 7), func(k int) int { return k * sparseBlock }),
				rapid.IntRange(0, fileSize-1),
			).Draw(rt, "off")
			maxLen := fileSize - off
			lenGen := rapid.IntRange(0, maxLen)
			if maxLen >= 2*sparseBlock {
				lenGen = rapid.OneOf(lenGen, rapid.IntRange(2*sparseBlock, maxLen))
			}
			length := lenGen.Draw(rt, "len")
			p := make([]byte, length)
			nMarks := rapid.IntRange(0, 4).Draw(rt, "marks")
			for range nMarks {
				if length == 0 {
					break
				}
				idx := rapid.IntRange(0, length-1).Draw(rt, "idx")
				p[idx] = rapid.ByteMin(1).Draw(rt, "val")
			}

			f, err := os.OpenFile(path, os.O_RDWR, 0o600)
			if err != nil {
				rt.Fatal(err)
			}
			canPunch := rapid.Bool().Draw(rt, "canPunch")
			werr := writeOrPunchExtent(f, int(f.Fd()), p, int64(off), &canPunch)
			_ = f.Close()
			if werr != nil {
				rt.Fatalf("writeOrPunchExtent: %v", werr)
			}

			want := bytes.Clone(initial)
			copy(want[off:], p)
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, want) {
				rt.Fatalf("writeOrPunchExtent(off=%d, len=%d) mismatch: err=%v", off, length, err)
			}
			if check4K && canPunch {
				assertAlignedZeroBlocksAreHoles(rt, path, want, int64(off), int64(off+length))
			}
		})
	})

	t.Run("over_1mib_extent", func(t *testing.T) {
		dir := t.TempDir()
		check4K := fsSupports4KHoles(t, dir)
		basePath := filepath.Join(dir, "base")
		deltaPath := filepath.Join(dir, "delta")
		deltaCopy := filepath.Join(dir, "delta-copy")
		outPath := filepath.Join(dir, "out")
		ctx := context.Background()

		// Exercise a single contiguous data extent crossing the 1 MiB (256-block)
		// copy/overlay/punch buffer boundary, including both non-zero and zero pages
		// past 1 MiB.
		rapid.Check(t, func(rt *rapid.T) {
			extraBlocks := rapid.IntRange(1, 4).Draw(rt, "extraBlocks")
			tail := rapid.IntRange(0, sparseBlock-1).Draw(rt, "tail")
			zeroIdx := rapid.IntRange(0, extraBlocks-1).Draw(rt, "zeroIdx")
			fill := rapid.ByteRange(0x20, 0xFE).Draw(rt, "fill")

			const mibBlocks = (1 << 20) / sparseBlock
			total := (mibBlocks+extraBlocks)*sparseBlock + tail
			base := bytes.Repeat([]byte{0x11}, total)
			delta := bytes.Repeat([]byte{fill}, total)
			// Place an explicit all-zero block inside the second 1 MiB chunk.
			zOff := (mibBlocks + zeroIdx) * sparseBlock
			clear(delta[zOff : zOff+sparseBlock])

			if err := os.WriteFile(basePath, base, 0o600); err != nil {
				rt.Fatal(err)
			}
			if err := os.WriteFile(deltaPath, delta, 0o600); err != nil {
				rt.Fatal(err)
			}
			if err := CopyExtents(ctx, deltaPath, deltaCopy); err != nil {
				rt.Fatalf("CopyExtents: %v", err)
			}
			if err := MergeSparseOverlay(ctx, basePath, deltaCopy, outPath); err != nil {
				rt.Fatalf("MergeSparseOverlay: %v", err)
			}
			got, err := os.ReadFile(outPath)
			if err != nil || !bytes.Equal(got, delta) {
				rt.Fatalf("over-1MiB MergeSparseOverlay mismatch (total=%d): err=%v", total, err)
			}
			punchErr := PunchZeroPages(ctx, deltaPath)
			if punchErr != nil && !errors.Is(punchErr, unix.EOPNOTSUPP) && !errors.Is(punchErr, unix.ENOSYS) {
				rt.Fatalf("PunchZeroPages: %v", punchErr)
			}
			if check4K && punchErr == nil {
				assertAlignedZeroBlocksAreHoles(rt, deltaPath, delta, int64(zOff), int64(zOff+sparseBlock))
				assertAlignedZeroBlocksAreHoles(rt, outPath, delta, int64(zOff), int64(zOff+sparseBlock))
			}
		})
	})
}

func TestMergeSparseOverlayErrorPathsNoFDLeak(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base-hole")
	delta := filepath.Join(dir, "delta")
	shortDelta := filepath.Join(dir, "delta-short")
	out := filepath.Join(dir, "out")
	writeSparseTestFile(t, base, 4*sparseBlock, nil)
	writeSparseTestFile(t, delta, 4*sparseBlock, map[int64][]byte{0: bytes.Repeat([]byte("D"), sparseBlock)})
	writeSparseTestFile(t, shortDelta, 3*sparseBlock, nil)

	check := leakcheck.Check(t, leakcheck.WithFDsOnly())
	defer check()

	if err := MergeSparseOverlay(context.Background(), base, shortDelta, out); err == nil {
		t.Fatal("expected size-mismatch error from MergeSparseOverlay")
	}
	if _, err := os.Lstat(out + ".merge.tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("leftover .merge.tmp after size mismatch: err=%v", err)
	}
	if err := MergeDeltaIntoBase(context.Background(), base, shortDelta); err == nil {
		t.Fatal("expected size-mismatch error from MergeDeltaIntoBase")
	}

	// All-hole base reaches overlayDataExtents, which cleans up .merge.tmp on
	// cancellation. (Non-empty base cancellation leaks .merge.tmp in
	// CopySparseFile and is tracked in rl_bug_repro_test.go.)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := MergeSparseOverlay(ctx, base, delta, out); !errors.Is(err, context.Canceled) {
		t.Fatalf("MergeSparseOverlay(canceled) = %v, want context.Canceled", err)
	}
	if _, err := os.Lstat(out + ".merge.tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("leftover .merge.tmp after overlayDataExtents cancellation: err=%v", err)
	}
	if err := PunchZeroPages(ctx, delta); !errors.Is(err, context.Canceled) {
		t.Fatalf("PunchZeroPages(canceled) = %v, want context.Canceled", err)
	}
	if err := CopyExtents(ctx, delta, filepath.Join(dir, "ext")); !errors.Is(err, context.Canceled) {
		t.Fatalf("CopyExtents(canceled) = %v, want context.Canceled", err)
	}
}
