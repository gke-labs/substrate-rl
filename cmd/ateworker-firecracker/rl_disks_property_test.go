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

// FORK-ONLY(substrate-rl): property tests for Firecracker disk sizing, ext4 layout, and template cache.

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/leakcheck"
	"google.golang.org/grpc/codes"
	"pgregory.net/rapid"
)

// refExt4GroupMetaBlocks independently computes per-group metadata blocks for
// SPARSE_SUPER2 with s_backup_bgs={0, 0}: only group 0 holds a superblock and
// GDT; every group holds block bitmap, inode bitmap, and inode table.
func refExt4GroupMetaBlocks(g, gdtBlocks, inodeTableBlocks uint32) uint32 {
	if g == 0 {
		return 1 + gdtBlocks + 2 + inodeTableBlocks
	}
	return 2 + inodeTableBlocks
}

var refCRC16ARCTable = func() [256]uint16 {
	// Standard CRC-16/ARC (IBM) polynomial 0x8005, reflected.
	poly := bits.Reverse16(0x8005)
	var tbl [256]uint16
	for i := range tbl {
		c := uint16(i)
		for range 8 {
			if c&1 != 0 {
				c = (c >> 1) ^ poly
			} else {
				c >>= 1
			}
		}
		tbl[i] = c
	}
	return tbl
}()

// refCRC16ARC is an independent table-driven CRC-16/ARC (refin=true,
// refout=true, xorout=0) used to check ext4 GDT_CSUM (init 0xFFFF).
func refCRC16ARC(crc uint16, chunks ...[]byte) uint16 {
	for _, data := range chunks {
		for _, b := range data {
			crc = (crc >> 8) ^ refCRC16ARCTable[byte(crc)^b]
		}
	}
	return crc
}

func countZeroBits(bmap []byte) uint32 {
	ones := 0
	for _, b := range bmap {
		ones += bits.OnesCount8(b)
	}
	return uint32(len(bmap)*8 - ones)
}

func TestPropertyClampAndExt4LayoutBounds(t *testing.T) {
	const (
		bpg           = int64(32768)
		blk           = int64(4096)
		minValidBytes = 512 * blk
		// computeExt4Layout divides by ext4BlockSize before comparing to maxTotalBlocks.
		maxAcceptedBytes = int64(maxBlockDiskBytes) + blk - 1
	)

	checkOne := func(tb rapid.TB, n int64) {
		tb.Helper()

		// clampBlockDiskBytes rounds down to whole MiB within [minNodeDiskBytes, maxBlockDiskBytes].
		clamped := clampBlockDiskBytes(n)
		if clamped < minNodeDiskBytes || clamped > maxBlockDiskBytes || clamped%(1<<20) != 0 {
			tb.Fatalf("clampBlockDiskBytes(%d) = %d out of bounds or unaligned", n, clamped)
		}
		switch {
		case n < minNodeDiskBytes:
			if clamped != minNodeDiskBytes {
				tb.Fatalf("clampBlockDiskBytes(%d) = %d, want %d", n, clamped, minNodeDiskBytes)
			}
		case n >= maxBlockDiskBytes:
			if clamped != maxBlockDiskBytes {
				tb.Fatalf("clampBlockDiskBytes(%d) = %d, want %d", n, clamped, int64(maxBlockDiskBytes))
			}
		default:
			if clamped > n || n-clamped >= 1<<20 {
				tb.Fatalf("clampBlockDiskBytes(%d) = %d, did not round down to nearest MiB", n, clamped)
			}
		}
		if err := validateBlockDiskBytes(clamped); err != nil {
			tb.Fatalf("clampBlockDiskBytes(%d) = %d failed validateBlockDiskBytes: %v", n, clamped, err)
		}

		// validateBlockDiskBytes accepts 0 and matches computeExt4Layout otherwise.
		verr := validateBlockDiskBytes(n)
		if n == 0 {
			if verr != nil {
				tb.Fatalf("validateBlockDiskBytes(0) = %v", verr)
			}
			return
		}
		if n < 0 {
			if verr == nil {
				tb.Fatalf("validateBlockDiskBytes(%d) accepted negative size", n)
			}
			return
		}

		layout, err := computeExt4Layout(n)
		if (err == nil) != (verr == nil) {
			tb.Fatalf("n=%d: computeExt4Layout err=%v vs validateBlockDiskBytes err=%v", n, err, verr)
		}
		wantOK := n >= minValidBytes && n <= maxAcceptedBytes
		if (err == nil) != wantOK {
			tb.Fatalf("n=%d: computeExt4Layout err=%v, wantOK=%v", n, err, wantOK)
		}
		if err != nil {
			return
		}

		if layout.numGroups == 0 || layout.gdtBlocks == 0 {
			tb.Fatalf("n=%d: zero groups or GDT: %+v", n, layout)
		}
		if int64(layout.totalBlocks)*blk > n {
			tb.Fatalf("n=%d: layout totalBlocks %d exceeds input", n, layout.totalBlocks)
		}
		wantGroups := uint32((uint64(layout.totalBlocks) + 32768 - 1) / 32768)
		if layout.numGroups != wantGroups {
			tb.Fatalf("n=%d: numGroups = %d, want %d", n, layout.numGroups, wantGroups)
		}
		wantGDT := uint32((uint64(layout.numGroups)*32 + 4096 - 1) / 4096)
		if layout.gdtBlocks != wantGDT {
			tb.Fatalf("n=%d: gdtBlocks = %d, want %d (numGroups=%d)", n, layout.gdtBlocks, wantGDT, layout.numGroups)
		}

		// Verify every uint16 and uint32 field written by writeExt4Group and buildExt4Superblock fits.
		if layout.inodesPerGroup < 128 || layout.inodesPerGroup > math.MaxUint16 || layout.inodesPerGroup%8 != 0 {
			tb.Fatalf("n=%d: invalid inodesPerGroup %d", n, layout.inodesPerGroup)
		}
		wantITB := uint32((uint64(layout.inodesPerGroup)*256 + 4096 - 1) / 4096)
		if layout.inodeTableBlocks != wantITB || uint64(layout.inodeTableBlocks)*4096 < uint64(layout.inodesPerGroup)*256 {
			tb.Fatalf("n=%d: inodeTableBlocks = %d, want %d (inodesPerGroup=%d)", n, layout.inodeTableBlocks, wantITB, layout.inodesPerGroup)
		}
		if uint64(layout.numGroups)*uint64(layout.inodesPerGroup) > math.MaxUint32 {
			tb.Fatalf("n=%d: totalInodes overflows uint32", n)
		}

		rawBlocks := uint32(n / blk)
		rawGroups := uint32((uint64(rawBlocks) + 32768 - 1) / 32768)
		if rawGroups == 1 {
			if layout.totalBlocks != rawBlocks {
				tb.Fatalf("n=%d: single-group totalBlocks = %d, want %d", n, layout.totalBlocks, rawBlocks)
			}
		} else {
			rawGDT := uint32((uint64(rawGroups)*32 + 4096 - 1) / 4096)
			lastMeta := refExt4GroupMetaBlocks(rawGroups-1, rawGDT, layout.inodeTableBlocks)
			lastRaw := rawBlocks - (rawGroups-1)*32768
			if lastRaw > lastMeta+16 {
				if layout.totalBlocks != rawBlocks {
					tb.Fatalf("n=%d: dropped non-runt tail: totalBlocks=%d want=%d", n, layout.totalBlocks, rawBlocks)
				}
			} else if layout.totalBlocks != (rawGroups-1)*32768 {
				tb.Fatalf("n=%d: kept runt tail (lastRaw=%d meta=%d): totalBlocks=%d want=%d",
					n, lastRaw, lastMeta, layout.totalBlocks, (rawGroups-1)*32768)
			}
		}

		for _, g := range []uint32{0, layout.numGroups - 1} {
			gBlocks := layout.blocksPerGroup
			if g == layout.numGroups-1 {
				gBlocks = layout.totalBlocks - g*layout.blocksPerGroup
			}
			used := refExt4GroupMetaBlocks(g, layout.gdtBlocks, layout.inodeTableBlocks)
			if g == 0 {
				used += 2
			}
			if used >= gBlocks {
				tb.Fatalf("n=%d group %d: used=%d >= groupBlocks=%d", n, g, used, gBlocks)
			}
			if g > 0 && gBlocks-used <= 16 {
				tb.Fatalf("n=%d group %d: trailing margin %d <= 16 (gBlocks=%d used=%d)", n, g, gBlocks-used, gBlocks, used)
			}
			if gBlocks-used > math.MaxUint16 {
				tb.Fatalf("n=%d group %d: freeBlocks=%d overflows uint16", n, g, gBlocks-used)
			}
		}
	}

	boundaries := []int64{
		math.MinInt64, -1, 0,
		minValidBytes - 1, minValidBytes, minValidBytes + 1,
		minNodeDiskBytes - 1, minNodeDiskBytes, minNodeDiskBytes + 1, minNodeDiskBytes + (1 << 20) - 1,
		(bpg + 515) * blk, (bpg + 530) * blk, (bpg + 531) * blk,
		(128*bpg + 1) * blk, (128*bpg + 530) * blk, (128*bpg + 531) * blk,
		int64(maxBlockDiskBytes) - 1, int64(maxBlockDiskBytes),
		maxAcceptedBytes, maxAcceptedBytes + 1, math.MaxInt64,
	}
	for _, n := range boundaries {
		checkOne(t, n)
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.OneOf(
			rapid.SampledFrom(boundaries),
			rapid.Int64(),
			rapid.Int64Range(0, 4*minValidBytes),
			rapid.Int64Range(minNodeDiskBytes, int64(maxBlockDiskBytes)),
			rapid.Int64Range((bpg+510)*blk, (bpg+540)*blk),
			rapid.Int64Range(bpg*blk-8192, (bpg+600)*blk),
			rapid.Int64Range(128*bpg*blk, (128*bpg+600)*blk),
			rapid.Int64Range(int64(maxBlockDiskBytes)-8192, int64(maxBlockDiskBytes)+8192),
		).Draw(rt, "n")
		checkOne(rt, n)
	})
}

func TestPropertyFormatSparseExt4SuperblockAndGDT(t *testing.T) {
	// Anchor the independent CRC-16/ARC oracle to published check vectors
	// (CRC-16/ARC init=0 -> 0xBB3D, CRC-16/MODBUS init=0xFFFF -> 0x4B37).
	if got := refCRC16ARC(0, []byte("123456789")); got != 0xBB3D {
		t.Fatalf("refCRC16ARC(0) = %#x, want 0xBB3D", got)
	}
	if got := refCRC16ARC(0xFFFF, []byte("123456789")); got != 0x4B37 {
		t.Fatalf("refCRC16ARC(0xFFFF) = %#x, want 0x4B37", got)
	}

	checkFDs := leakcheck.Check(t, leakcheck.WithFDsOnly())
	defer checkFDs()

	dir := t.TempDir()
	img := filepath.Join(dir, "disk.ext4")
	bmap := make([]byte, ext4BlockSize)
	rootIno := make([]byte, ext4InodeSize)

	rapid.Check(t, func(rt *rapid.T) {
		size := rapid.OneOf(
			rapid.Int64Range(512*ext4BlockSize, 16<<20),
			rapid.Int64Range(int64(ext4BlocksPerGroup)*ext4BlockSize, int64(ext4BlocksPerGroup+600)*ext4BlockSize),
			rapid.Int64Range(128<<20, 4<<30),
			rapid.Int64Range(16<<30+16<<20, 32<<30),
		).Draw(rt, "size")

		layout, err := computeExt4Layout(size)
		if err != nil {
			rt.Fatalf("computeExt4Layout(%d): %v", size, err)
		}
		if err := formatSparseExt4(img, size); err != nil {
			rt.Fatalf("formatSparseExt4(%d): %v", size, err)
		}
		f, err := os.Open(img)
		if err != nil {
			rt.Fatal(err)
		}
		defer f.Close()

		fi, err := f.Stat()
		if err != nil {
			rt.Fatal(err)
		}
		if fi.Size() != int64(layout.totalBlocks)*ext4BlockSize || fi.Size() > size {
			rt.Fatalf("size=%d: file size=%d, want %d", size, fi.Size(), int64(layout.totalBlocks)*ext4BlockSize)
		}

		sb := make([]byte, 1024)
		if _, err := f.ReadAt(sb, 1024); err != nil {
			rt.Fatal(err)
		}
		if magic := binary.LittleEndian.Uint16(sb[56:58]); magic != 0xEF53 {
			rt.Fatalf("superblock magic = %#x, want 0xEF53", magic)
		}
		wantTotalInodes := layout.numGroups * layout.inodesPerGroup
		if got := binary.LittleEndian.Uint32(sb[0:4]); got != wantTotalInodes {
			rt.Fatalf("sb s_inodes_count = %d, want %d", got, wantTotalInodes)
		}
		if got := binary.LittleEndian.Uint32(sb[4:8]); got != layout.totalBlocks {
			rt.Fatalf("sb s_blocks_count_lo = %d, want %d", got, layout.totalBlocks)
		}
		if !bytes.Equal(sb[104:120], ext4FixedUUIDBytes[:]) {
			rt.Fatalf("sb UUID = %x, want %x", sb[104:120], ext4FixedUUIDBytes)
		}
		sbFreeBlocks := binary.LittleEndian.Uint32(sb[12:16])
		sbFreeInodes := binary.LittleEndian.Uint32(sb[16:20])

		gdt := make([]byte, int(layout.numGroups)*32)
		if _, err := f.ReadAt(gdt, ext4BlockSize); err != nil {
			rt.Fatal(err)
		}
		var wantTotalFreeBlocks, wantTotalFreeInodes uint32
		var gbuf [4]byte
		for g := range layout.numGroups {
			desc := gdt[g*32 : (g+1)*32]
			groupStart := g * 32768
			gBlocks := uint32(32768)
			if g == layout.numGroups-1 {
				gBlocks = layout.totalBlocks - groupStart
			}
			metaStart := groupStart
			if g == 0 {
				metaStart += 1 + layout.gdtBlocks
			}

			bb := binary.LittleEndian.Uint32(desc[0:4])
			ib := binary.LittleEndian.Uint32(desc[4:8])
			it := binary.LittleEndian.Uint32(desc[8:12])
			if bb != metaStart || ib != metaStart+1 || it != metaStart+2 || it+layout.inodeTableBlocks > groupStart+gBlocks {
				rt.Fatalf("group %d descriptor blocks overlap or out of range: bb=%d ib=%d it=%d metaStart=%d end=%d",
					g, bb, ib, it, metaStart, groupStart+gBlocks)
			}

			wantUsed := refExt4GroupMetaBlocks(g, layout.gdtBlocks, layout.inodeTableBlocks)
			wantFreeInodes := layout.inodesPerGroup
			if g == 0 {
				wantUsed += 2
				wantFreeInodes -= 11
			}
			wantFreeBlocks := gBlocks - wantUsed
			wantTotalFreeBlocks += wantFreeBlocks
			wantTotalFreeInodes += wantFreeInodes

			gotFreeBlocks := uint32(binary.LittleEndian.Uint16(desc[12:14]))
			gotFreeInodes := uint32(binary.LittleEndian.Uint16(desc[14:16]))
			if gotFreeBlocks != wantFreeBlocks {
				rt.Fatalf("group %d freeBlocks = %d, want %d", g, gotFreeBlocks, wantFreeBlocks)
			}
			if gotFreeInodes != wantFreeInodes {
				rt.Fatalf("group %d freeInodes = %d, want %d", g, gotFreeInodes, wantFreeInodes)
			}

			bgFlags := binary.LittleEndian.Uint16(desc[18:20])
			if g == 0 || g == layout.numGroups-1 {
				if bgFlags&ext4BGBlockUninit != 0 {
					rt.Fatalf("group %d has BLOCK_UNINIT set (flags=%#x)", g, bgFlags)
				}
				if _, err := f.ReadAt(bmap, int64(bb)*ext4BlockSize); err != nil {
					rt.Fatal(err)
				}
				if zeros := countZeroBits(bmap); zeros != wantFreeBlocks {
					rt.Fatalf("group %d block bitmap zero bits = %d, want %d", g, zeros, wantFreeBlocks)
				}
			} else if bgFlags&ext4BGBlockUninit == 0 {
				rt.Fatalf("intermediate group %d missing BLOCK_UNINIT (flags=%#x)", g, bgFlags)
			}

			if g == 0 {
				if bgFlags&ext4BGInodeUninit != 0 {
					rt.Fatalf("group 0 has INODE_UNINIT set (flags=%#x)", bgFlags)
				}
				if _, err := f.ReadAt(bmap, int64(ib)*ext4BlockSize); err != nil {
					rt.Fatal(err)
				}
				if zeros := countZeroBits(bmap); zeros != wantFreeInodes {
					rt.Fatalf("group 0 inode bitmap zero bits = %d, want %d", zeros, wantFreeInodes)
				}
				rootOff := int64(it)*ext4BlockSize + int64(ext4RootIno-1)*ext4InodeSize
				if _, err := f.ReadAt(rootIno, rootOff); err != nil {
					rt.Fatal(err)
				}
				if mode := binary.LittleEndian.Uint16(rootIno[0:2]); mode != 0o41777 {
					rt.Fatalf("root inode mode = %#o, want 041777", mode)
				}
			} else if bgFlags&ext4BGInodeUninit == 0 {
				rt.Fatalf("group %d missing INODE_UNINIT (flags=%#x)", g, bgFlags)
			}

			binary.LittleEndian.PutUint32(gbuf[:], g)
			gotCsum := binary.LittleEndian.Uint16(desc[30:32])
			wantCsum := refCRC16ARC(0xFFFF, sb[104:120], gbuf[:], desc[:30])
			if gotCsum != wantCsum {
				rt.Fatalf("group %d checksum = %#x, want %#x", g, gotCsum, wantCsum)
			}
		}
		if sbFreeBlocks != wantTotalFreeBlocks {
			rt.Fatalf("superblock free blocks = %d, want %d", sbFreeBlocks, wantTotalFreeBlocks)
		}
		if sbFreeInodes != wantTotalFreeInodes {
			rt.Fatalf("superblock free inodes = %d, want %d", sbFreeInodes, wantTotalFreeInodes)
		}
	})
}

func TestPropertyCheckRestoredDiskSize(t *testing.T) {
	dir := t.TempDir()
	disk := filepath.Join(dir, "restored.ext4")
	missingDisk := filepath.Join(dir, "missing.ext4")
	if err := os.WriteFile(disk, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	st := newDiskStore(dir, nil, 8<<20)

	rapid.Check(t, func(rt *rapid.T) {
		actual := rapid.Int64Range(0, 64<<30).Draw(rt, "actual")
		target := rapid.OneOf(
			rapid.Just(actual),
			rapid.Just(max(actual-1, 0)),
			rapid.Just(actual+1),
			rapid.Int64Range(0, 64<<30),
			rapid.Int64Range(-1024, -1),
		).Draw(rt, "target")
		limited := rapid.Bool().Draw(rt, "limited")
		missing := rapid.IntRange(0, 3).Draw(rt, "missing") == 0

		if missing {
			err := st.checkRestoredDiskSize(missingDisk, target, limited, "rootfs upper")
			if limited {
				if !errors.Is(err, os.ErrNotExist) {
					rt.Fatalf("missing disk limited=true: err=%v, want ErrNotExist", err)
				}
			} else if err != nil {
				rt.Fatalf("missing disk limited=false: unexpected err=%v", err)
			}
			return
		}

		if err := os.Truncate(disk, actual); err != nil {
			rt.Fatal(err)
		}
		err := st.checkRestoredDiskSize(disk, target, limited, "rootfs upper")
		if limited && actual > target {
			if apierror.Code(err) != codes.FailedPrecondition {
				rt.Fatalf("actual=%d target=%d limited=true: err=%v, want FailedPrecondition", actual, target, err)
			}
		} else if err != nil {
			rt.Fatalf("actual=%d target=%d limited=%v: unexpected err=%v", actual, target, limited, err)
		}
	})
}

func seedIgnoredCacheFiles(tb rapid.TB, dir string, ts time.Time) []string {
	tb.Helper()
	names := []string{
		upperTemplateName(999<<20) + ".tmp-123",
		"upper-template-v3-4194304.ext4",
		"other.ext4",
	}
	for _, name := range names {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			tb.Fatal(err)
		}
		if err := os.Chtimes(p, ts, ts); err != nil {
			tb.Fatal(err)
		}
	}
	return names
}

func TestPropertyEvictExcessUpperTemplatesLRU(t *testing.T) {
	const defaultSize = int64(4) << 20
	base := time.Unix(1700000000, 0)

	t.Run("distinct_mtimes", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			dir := t.TempDir()
			st := newDiskStore(dir, nil, defaultSize)

			count := rapid.OneOf(
				rapid.IntRange(0, maxCachedUpperTemplates-1),
				rapid.Just(maxCachedUpperTemplates),
				rapid.IntRange(maxCachedUpperTemplates+1, maxCachedUpperTemplates+16),
				rapid.IntRange(maxCachedUpperTemplates+1, maxCachedUpperTemplates+16),
			).Draw(rt, "count")
			hasDefault := count > 0 && rapid.Bool().Draw(rt, "hasDefault")
			sizes := make([]int64, 0, count)
			if hasDefault {
				sizes = append(sizes, defaultSize)
			}
			for i := 0; len(sizes) < count; i++ {
				sizes = append(sizes, int64(5+i)<<20)
			}
			// Assign strictly distinct mtimes, biasing defaultSize into the oldest slots.
			order := rapid.Permutation(sizes).Draw(rt, "ageOrder")
			if hasDefault && rapid.Bool().Draw(rt, "defaultOldest") {
				idx := slices.Index(order, defaultSize)
				slot := rapid.IntRange(0, min(1, len(order)-1)).Draw(rt, "defaultSlot")
				order[idx], order[slot] = order[slot], order[idx]
			}
			for rank, sz := range order {
				p := filepath.Join(dir, upperTemplateName(sz))
				if err := os.WriteFile(p, nil, 0o600); err != nil {
					rt.Fatal(err)
				}
				ts := base.Add(time.Duration(rank) * time.Second)
				if err := os.Chtimes(p, ts, ts); err != nil {
					rt.Fatal(err)
				}
			}
			// Temp, older-version, and unrelated files older than every template must stay untouched.
			ignored := seedIgnoredCacheFiles(rt, dir, base.Add(-time.Second))

			activeSize := int64(888) << 20
			if len(sizes) > 0 {
				activeSize = rapid.OneOf(
					rapid.Just(int64(888)<<20),
					rapid.Just(order[0]),
					rapid.Just(order[min(1, len(order)-1)]),
					rapid.SampledFrom(sizes),
				).Draw(rt, "activeSize")
			}
			st.evictExcessUpperTemplates(activeSize)

			// Independent oracle: drop the oldest entries other than default and active.
			want := make(map[string]bool, len(sizes)+len(ignored))
			for _, sz := range sizes {
				want[upperTemplateName(sz)] = true
			}
			toDrop := max(len(sizes)-maxCachedUpperTemplates, 0)
			for _, sz := range order {
				if toDrop == 0 {
					break
				}
				if sz == defaultSize || sz == activeSize {
					continue
				}
				delete(want, upperTemplateName(sz))
				toDrop--
			}
			for _, name := range ignored {
				want[name] = true
			}

			entries, err := os.ReadDir(dir)
			if err != nil {
				rt.Fatal(err)
			}
			got := make(map[string]bool, len(entries))
			var missing, unexpected []string
			for _, e := range entries {
				got[e.Name()] = true
				if !want[e.Name()] {
					unexpected = append(unexpected, e.Name())
				}
			}
			for name := range want {
				if !got[name] {
					missing = append(missing, name)
				}
			}
			if len(missing) > 0 || len(unexpected) > 0 {
				slices.Sort(missing)
				slices.Sort(unexpected)
				rt.Fatalf("eviction mismatch (active=%d, got=%d, want=%d): missing=%v unexpected=%v",
					activeSize, len(got), len(want), missing, unexpected)
			}
		})
	})

	t.Run("tied_mtimes", func(t *testing.T) {
		dir := t.TempDir()
		st := newDiskStore(dir, nil, defaultSize)
		const activeSize = int64(5) << 20
		for i := range maxCachedUpperTemplates + 4 {
			sz := int64(4+i) << 20
			p := filepath.Join(dir, upperTemplateName(sz))
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(p, base, base); err != nil {
				t.Fatal(err)
			}
		}
		ignored := seedIgnoredCacheFiles(t, dir, base.Add(-time.Second))
		st.evictExcessUpperTemplates(activeSize)

		for _, mustKeep := range append([]string{upperTemplateName(defaultSize), upperTemplateName(activeSize)}, ignored...) {
			if _, err := os.Lstat(filepath.Join(dir, mustKeep)); err != nil {
				t.Fatalf("evicted protected or ignored file %q: %v", mustKeep, err)
			}
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if want := maxCachedUpperTemplates + len(ignored); len(entries) != want {
			t.Fatalf("remaining entries = %d, want %d", len(entries), want)
		}
	})
}

func TestUpperTemplateBuildNoTempOrFDLeaksUnderConcurrency(t *testing.T) {
	checkFDs := leakcheck.Check(t, leakcheck.WithFDsOnly())
	defer checkFDs()

	cacheDir := t.TempDir()
	dstDir := t.TempDir()
	st := newDiskStore(cacheDir, nil, 4<<20)
	st.prewarmUpperTemplate()

	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sz := int64(5+(i%36)) << 20
			dst := filepath.Join(dstDir, fmt.Sprintf("d-%d.ext4", i))
			if err := st.newSparseExt4Sized(context.Background(), dst, sz); err != nil {
				t.Errorf("newSparseExt4Sized(%d): %v", sz, err)
			}
		}(i)
	}
	wg.Wait()

	// Invalid size fails formatSparseExt4 and must not leave a .tmp-* file.
	if err := st.newSparseExt4Sized(context.Background(), filepath.Join(dstDir, "bad.ext4"), 4096); err == nil {
		t.Fatal("expected error for 4 KiB ext4 size")
	}

	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("leftover temp file in cacheDir: %s", e.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(cacheDir, upperTemplateName(st.upperBytes))); err != nil {
		t.Errorf("default template missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "bad.ext4")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("failed build created dst: err=%v", err)
	}
}
