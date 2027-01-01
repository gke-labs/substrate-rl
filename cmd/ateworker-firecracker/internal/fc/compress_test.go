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
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func stampHeaderV2(hdr *[sparseMemHeaderBytesV2]byte, table []byte) {
	binary.LittleEndian.PutUint32(hdr[28:32], crc32.Checksum(hdr[0:sparseMemHeaderBodyBytes], crc32cTable))
	if len(table) > 0 {
		binary.LittleEndian.PutUint32(hdr[32:36], crc32.Checksum(table, crc32cTable))
	} else {
		binary.LittleEndian.PutUint32(hdr[32:36], 0)
	}
}

func TestParseCompressCodec(t *testing.T) {
	tests := []struct {
		in      string
		want    CompressCodec
		wantErr bool
	}{
		{in: "", want: CodecNone},
		{in: "off", want: CodecNone},
		{in: "none", want: CodecNone},
		{in: "  OFF  ", want: CodecNone},
		{in: "zstd", want: CodecZstd},
		{in: " zstd-raw ", want: CodecZstdRaw},
		{in: "ZSTD-RAW", want: CodecZstdRaw},
		{in: "lz4", wantErr: true},
	}
	for _, tc := range tests {
		got, err := ParseCompressCodec(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("ParseCompressCodec(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseCompressCodec(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestCompressDecompressSparseMemory(t *testing.T) {
	for _, codec := range []CompressCodec{CodecZstd, CodecZstdRaw} {
		t.Run(codec.String(), func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "memory-ranges")
			cmem := filepath.Join(dir, "memory-ranges.cmem")
			dst := filepath.Join(dir, "memory-ranges.out")

			const totalSize = 64 << 20 // 64 MiB logical sparse file
			f, err := os.Create(src)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Truncate(totalSize); err != nil {
				t.Fatal(err)
			}
			// Populate regions across 64 MiB to exercise multi-chunk parallel encode/decode.
			r1 := bytes.Repeat([]byte("linux-kernel-slab-page-header-0123456789abcdef\n"), 256*1024)
			if _, err := f.WriteAt(r1, 0); err != nil {
				t.Fatal(err)
			}
			// Embedded zero pages inside a written extent must be skipped on the fly.
			zeros := make([]byte, 16*sparseBlock)
			if _, err := f.WriteAt(zeros, 20<<20); err != nil {
				t.Fatal(err)
			}
			r2 := bytes.Repeat([]byte{0x42, 0x00, 0x13, 0x37, 0xde, 0xad, 0xbe, 0xef}, 1024*1024)
			if _, err := f.WriteAt(r2, 20<<20+int64(len(zeros))); err != nil {
				t.Fatal(err)
			}
			r3 := []byte("unaligned-tail-bytes")
			if _, err := f.WriteAt(r3, totalSize-int64(len(r3))); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}

			stats, err := CompressSparseMemory(context.Background(), src, cmem, codec)
			if err != nil {
				t.Fatalf("CompressSparseMemory: %v", err)
			}
			if stats.LogicalBytes != totalSize {
				t.Fatalf("logical = %d, want %d", stats.LogicalBytes, totalSize)
			}
			if stats.CompressedBytes >= stats.PopulatedBytes {
				t.Fatalf("expected compression: compressed=%d >= populated=%d", stats.CompressedBytes, stats.PopulatedBytes)
			}

			gotLogical, err := ReadCompressedLogicalSize(cmem)
			if err != nil || gotLogical != totalSize {
				t.Fatalf("ReadCompressedLogicalSize = %d, %v; want %d", gotLogical, err, totalSize)
			}

			decSize, err := DecompressSparseMemory(context.Background(), cmem, dst, totalSize)
			if err != nil {
				t.Fatalf("DecompressSparseMemory: %v", err)
			}
			if decSize != totalSize {
				t.Fatalf("decompressed size = %d, want %d", decSize, totalSize)
			}

			origBytes, err := os.ReadFile(src)
			if err != nil {
				t.Fatal(err)
			}
			decBytes, err := os.ReadFile(dst)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(origBytes, decBytes) {
				t.Fatalf("decompressed bytes differ from original")
			}

			fi, err := os.Stat(dst)
			if err != nil {
				t.Fatal(err)
			}
			if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Blocks*512 >= totalSize/2 {
				t.Fatalf("decompressed file not sparse: allocated=%d logical=%d", st.Blocks*512, totalSize)
			}
		})
	}
}

func TestCompressDecompressValidationAndBounds(t *testing.T) {
	t.Run("rejects_symlink_inputs", func(t *testing.T) {
		dir := t.TempDir()
		realRaw := filepath.Join(dir, "real.raw")
		if err := os.WriteFile(realRaw, bytes.Repeat([]byte{0x11}, 8192), 0o600); err != nil {
			t.Fatal(err)
		}
		realCmem := filepath.Join(dir, "real.cmem")
		if _, err := CompressSparseMemory(context.Background(), realRaw, realCmem, CodecZstdRaw); err != nil {
			t.Fatal(err)
		}
		rawLink := filepath.Join(dir, "raw.link")
		if err := os.Symlink(realRaw, rawLink); err != nil {
			t.Fatal(err)
		}
		cmemLink := filepath.Join(dir, "cmem.link")
		if err := os.Symlink(realCmem, cmemLink); err != nil {
			t.Fatal(err)
		}
		if _, err := CompressSparseMemory(context.Background(), rawLink, filepath.Join(dir, "out.cmem"), CodecZstdRaw); err == nil {
			t.Fatal("expected symlink error from CompressSparseMemory")
		}
		if _, err := ReadCompressedLogicalSize(cmemLink); err == nil {
			t.Fatal("expected symlink error from ReadCompressedLogicalSize")
		}
		if _, err := DecompressSparseMemory(context.Background(), cmemLink, filepath.Join(dir, "out.raw"), 0); err == nil {
			t.Fatal("expected symlink error from DecompressSparseMemory")
		}
	})

	t.Run("rejects_corrupt_headers", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(h *[sparseMemHeaderBytesV2]byte)
		}{
			{name: "bad_magic", mutate: func(h *[sparseMemHeaderBytesV2]byte) { copy(h[0:8], "BADMAGIC") }},
			{name: "bad_version", mutate: func(h *[sparseMemHeaderBytesV2]byte) { binary.LittleEndian.PutUint32(h[8:12], 99) }},
			{name: "bad_codec", mutate: func(h *[sparseMemHeaderBytesV2]byte) { h[12] = 0 }},
			{name: "nonzero_reserved", mutate: func(h *[sparseMemHeaderBytesV2]byte) { h[13] = 1 }},
			{name: "excessive_logical_size", mutate: func(h *[sparseMemHeaderBytesV2]byte) {
				binary.LittleEndian.PutUint64(h[16:24], uint64(maxCompressedLogicalSize)+1)
			}},
			{name: "excessive_chunks", mutate: func(h *[sparseMemHeaderBytesV2]byte) { binary.LittleEndian.PutUint32(h[24:28], maxCompressedChunks+1) }},
			{name: "chunks_with_zero_size", mutate: func(h *[sparseMemHeaderBytesV2]byte) {
				binary.LittleEndian.PutUint64(h[16:24], 0)
				binary.LittleEndian.PutUint32(h[24:28], 1)
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var hdr [sparseMemHeaderBytesV2]byte
				copy(hdr[0:8], sparseMemMagic)
				binary.LittleEndian.PutUint32(hdr[8:12], sparseMemVersionV2)
				hdr[12] = uint8(CodecZstdRaw)
				binary.LittleEndian.PutUint64(hdr[16:24], 4096)
				binary.LittleEndian.PutUint32(hdr[24:28], 0)
				tc.mutate(&hdr)
				stampHeaderV2(&hdr, nil)
				if _, _, _, _, err := parseCompressedHeaderV2(bytes.NewReader(hdr[:])); err == nil {
					t.Fatalf("expected error for %s", tc.name)
				}
			})
		}
	})

	t.Run("rejects_decompression_bomb_overwriting_same_offset", func(t *testing.T) {
		dir := t.TempDir()
		cmem := filepath.Join(dir, "bomb.cmem")
		dst := filepath.Join(dir, "bomb.out")

		// Logical size is 8 KiB, but chunk writes three 4 KiB extents (12 KiB > 8 KiB) at offset 0.
		const totalSize = 8192
		var chunkBuf bytes.Buffer
		zw, err := zstd.NewWriter(&chunkBuf)
		if err != nil {
			t.Fatal(err)
		}
		var extHdr [16]byte
		payload := bytes.Repeat([]byte{0xaa}, 4096)
		for range 3 {
			binary.LittleEndian.PutUint64(extHdr[0:8], 0)
			binary.LittleEndian.PutUint64(extHdr[8:16], uint64(len(payload)))
			_, _ = zw.Write(extHdr[:])
			_, _ = zw.Write(payload)
		}
		binary.LittleEndian.PutUint64(extHdr[0:8], sparseMemEndSentinel)
		_, _ = zw.Write(extHdr[0:8])
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}

		var file bytes.Buffer
		var hdr [sparseMemHeaderBytesV2]byte
		copy(hdr[0:8], sparseMemMagic)
		binary.LittleEndian.PutUint32(hdr[8:12], sparseMemVersionV2)
		hdr[12] = uint8(CodecZstd)
		binary.LittleEndian.PutUint64(hdr[16:24], totalSize)
		binary.LittleEndian.PutUint32(hdr[24:28], 1)

		var tbl [16]byte
		binary.LittleEndian.PutUint64(tbl[0:8], sparseMemHeaderBytesV2+16)
		binary.LittleEndian.PutUint64(tbl[8:16], uint64(chunkBuf.Len()))
		stampHeaderV2(&hdr, tbl[:])
		file.Write(hdr[:])
		file.Write(tbl[:])
		file.Write(chunkBuf.Bytes())

		if err := os.WriteFile(cmem, file.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := DecompressSparseMemory(context.Background(), cmem, dst, 0); err == nil || strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("expected decompression bomb error (not checksum), got %v", err)
		}
		if _, err := os.Stat(dst); !os.IsNotExist(err) {
			t.Fatalf("expected no output file after failed decompression, stat err=%v", err)
		}
	})

	t.Run("rejects_overlapping_chunks_and_cross_chunk_bomb_and_trailing_data", func(t *testing.T) {
		buildChunk := func(off, size int64, trailing []byte) []byte {
			var chunkBuf bytes.Buffer
			zw, err := zstd.NewWriter(&chunkBuf)
			if err != nil {
				t.Fatal(err)
			}
			var extHdr [16]byte
			binary.LittleEndian.PutUint64(extHdr[0:8], uint64(off))
			binary.LittleEndian.PutUint64(extHdr[8:16], uint64(size))
			_, _ = zw.Write(extHdr[:])
			_, _ = zw.Write(bytes.Repeat([]byte{0xbb}, int(size)))
			binary.LittleEndian.PutUint64(extHdr[0:8], sparseMemEndSentinel)
			_, _ = zw.Write(extHdr[0:8])
			if len(trailing) > 0 {
				_, _ = zw.Write(trailing)
			}
			if err := zw.Close(); err != nil {
				t.Fatal(err)
			}
			return chunkBuf.Bytes()
		}

		// 1. Overlapping / duplicate chunk table offsets.
		dir := t.TempDir()
		c1 := buildChunk(0, 4096, nil)
		var overlap bytes.Buffer
		var hdr [sparseMemHeaderBytesV2]byte
		copy(hdr[0:8], sparseMemMagic)
		binary.LittleEndian.PutUint32(hdr[8:12], sparseMemVersionV2)
		hdr[12] = uint8(CodecZstd)
		binary.LittleEndian.PutUint64(hdr[16:24], 8192)
		binary.LittleEndian.PutUint32(hdr[24:28], 2)
		var tbl [16]byte
		var tblAll bytes.Buffer
		dataStart := uint64(sparseMemHeaderBytesV2 + 2*16)
		for range 2 {
			binary.LittleEndian.PutUint64(tbl[0:8], dataStart)
			binary.LittleEndian.PutUint64(tbl[8:16], uint64(len(c1)))
			tblAll.Write(tbl[:])
		}
		stampHeaderV2(&hdr, tblAll.Bytes())
		overlap.Write(hdr[:])
		overlap.Write(tblAll.Bytes())
		overlap.Write(c1)
		overlapPath := filepath.Join(dir, "overlap.cmem")
		if err := os.WriteFile(overlapPath, overlap.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := DecompressSparseMemory(context.Background(), overlapPath, filepath.Join(dir, "overlap.out"), 0); err == nil || strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("expected overlapping chunk offset error, got %v", err)
		}

		// 2. Non-overlapping chunks whose combined written bytes exceed totalSize (4096+4096 > 6144).
		c2 := buildChunk(0, 4096, nil)
		var crossBomb bytes.Buffer
		binary.LittleEndian.PutUint64(hdr[16:24], 6144)
		binary.LittleEndian.PutUint32(hdr[24:28], 2)
		tblAll.Reset()
		binary.LittleEndian.PutUint64(tbl[0:8], dataStart)
		binary.LittleEndian.PutUint64(tbl[8:16], uint64(len(c1)))
		tblAll.Write(tbl[:])
		binary.LittleEndian.PutUint64(tbl[0:8], dataStart+uint64(len(c1)))
		binary.LittleEndian.PutUint64(tbl[8:16], uint64(len(c2)))
		tblAll.Write(tbl[:])
		stampHeaderV2(&hdr, tblAll.Bytes())
		crossBomb.Write(hdr[:])
		crossBomb.Write(tblAll.Bytes())
		crossBomb.Write(c1)
		crossBomb.Write(c2)
		crossPath := filepath.Join(dir, "cross.cmem")
		if err := os.WriteFile(crossPath, crossBomb.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := DecompressSparseMemory(context.Background(), crossPath, filepath.Join(dir, "cross.out"), 0); err == nil || strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("expected cross-chunk decompression bomb error, got %v", err)
		}

		// 3. Trailing payload after end sentinel.
		cTrail := buildChunk(0, 4096, []byte("extra"))
		var trailFile bytes.Buffer
		binary.LittleEndian.PutUint64(hdr[16:24], 8192)
		binary.LittleEndian.PutUint32(hdr[24:28], 1)
		binary.LittleEndian.PutUint64(tbl[0:8], uint64(sparseMemHeaderBytesV2+16))
		binary.LittleEndian.PutUint64(tbl[8:16], uint64(len(cTrail)))
		stampHeaderV2(&hdr, tbl[:])
		trailFile.Write(hdr[:])
		trailFile.Write(tbl[:])
		trailFile.Write(cTrail)
		trailPath := filepath.Join(dir, "trail.cmem")
		if err := os.WriteFile(trailPath, trailFile.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := DecompressSparseMemory(context.Background(), trailPath, filepath.Join(dir, "trail.out"), 0); err == nil || strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("expected trailing data after sentinel error, got %v", err)
		}

		// 4. Flipped zstd CRC byte at end of valid compressed chunk.
		cCRC := append([]byte(nil), c1...)
		cCRC[len(cCRC)-1] ^= 0xff
		var crcFile bytes.Buffer
		binary.LittleEndian.PutUint64(hdr[16:24], 8192)
		binary.LittleEndian.PutUint32(hdr[24:28], 1)
		binary.LittleEndian.PutUint64(tbl[0:8], uint64(sparseMemHeaderBytesV2+16))
		binary.LittleEndian.PutUint64(tbl[8:16], uint64(len(cCRC)))
		stampHeaderV2(&hdr, tbl[:])
		crcFile.Write(hdr[:])
		crcFile.Write(tbl[:])
		crcFile.Write(cCRC)
		crcPath := filepath.Join(dir, "badcrc.cmem")
		if err := os.WriteFile(crcPath, crcFile.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := DecompressSparseMemory(context.Background(), crcPath, filepath.Join(dir, "badcrc.out"), 0); err == nil || strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("expected flipped zstd CRC byte error, got %v", err)
		}

		// 5. Gap between chunks and trailing bytes after last chunk.
		var gapFile bytes.Buffer
		binary.LittleEndian.PutUint64(hdr[16:24], 8192)
		binary.LittleEndian.PutUint32(hdr[24:28], 1)
		binary.LittleEndian.PutUint64(tbl[0:8], uint64(sparseMemHeaderBytesV2+16+4))
		binary.LittleEndian.PutUint64(tbl[8:16], uint64(len(c1)))
		stampHeaderV2(&hdr, tbl[:])
		gapFile.Write(hdr[:])
		gapFile.Write(tbl[:])
		gapFile.Write([]byte{0, 0, 0, 0})
		gapFile.Write(c1)
		gapPath := filepath.Join(dir, "gap.cmem")
		if err := os.WriteFile(gapPath, gapFile.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := DecompressSparseMemory(context.Background(), gapPath, filepath.Join(dir, "gap.out"), 0); err == nil || strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("expected gap before first chunk error, got %v", err)
		}

		var tailFile bytes.Buffer
		binary.LittleEndian.PutUint64(tbl[0:8], uint64(sparseMemHeaderBytesV2+16))
		binary.LittleEndian.PutUint64(tbl[8:16], uint64(len(c1)))
		stampHeaderV2(&hdr, tbl[:])
		tailFile.Write(hdr[:])
		tailFile.Write(tbl[:])
		tailFile.Write(c1)
		tailFile.Write([]byte("junk"))
		tailPath := filepath.Join(dir, "tail.cmem")
		if err := os.WriteFile(tailPath, tailFile.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := DecompressSparseMemory(context.Background(), tailPath, filepath.Join(dir, "tail.out"), 0); err == nil || strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("expected trailing bytes after last chunk error, got %v", err)
		}

		// 6. Overlapping decoded extents within a single chunk.
		var ovChunkBuf bytes.Buffer
		zwOv, err := zstd.NewWriter(&ovChunkBuf)
		if err != nil {
			t.Fatal(err)
		}
		var eh [16]byte
		for _, off := range []uint64{0, 2048} {
			binary.LittleEndian.PutUint64(eh[0:8], off)
			binary.LittleEndian.PutUint64(eh[8:16], 4096)
			_, _ = zwOv.Write(eh[:])
			_, _ = zwOv.Write(bytes.Repeat([]byte{0xcc}, 4096))
		}
		binary.LittleEndian.PutUint64(eh[0:8], sparseMemEndSentinel)
		_, _ = zwOv.Write(eh[0:8])
		if err := zwOv.Close(); err != nil {
			t.Fatal(err)
		}
		var ovFile bytes.Buffer
		binary.LittleEndian.PutUint64(hdr[16:24], 16384)
		binary.LittleEndian.PutUint32(hdr[24:28], 1)
		binary.LittleEndian.PutUint64(tbl[0:8], uint64(sparseMemHeaderBytesV2+16))
		binary.LittleEndian.PutUint64(tbl[8:16], uint64(ovChunkBuf.Len()))
		stampHeaderV2(&hdr, tbl[:])
		ovFile.Write(hdr[:])
		ovFile.Write(tbl[:])
		ovFile.Write(ovChunkBuf.Bytes())
		ovPath := filepath.Join(dir, "ovext.cmem")
		if err := os.WriteFile(ovPath, ovFile.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := DecompressSparseMemory(context.Background(), ovPath, filepath.Join(dir, "ovext.out"), 0); err == nil || strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("expected overlapping decoded extents error, got %v", err)
		}

		// 7. Cross-chunk overlapping logical ranges where combined bytes <= totalSize.
		var crossOvFile bytes.Buffer
		binary.LittleEndian.PutUint64(hdr[16:24], 16384)
		binary.LittleEndian.PutUint32(hdr[24:28], 2)
		tblAll.Reset()
		cStart := uint64(sparseMemHeaderBytesV2 + 2*16)
		binary.LittleEndian.PutUint64(tbl[0:8], cStart)
		binary.LittleEndian.PutUint64(tbl[8:16], uint64(len(c1)))
		tblAll.Write(tbl[:])
		binary.LittleEndian.PutUint64(tbl[0:8], cStart+uint64(len(c1)))
		binary.LittleEndian.PutUint64(tbl[8:16], uint64(len(c2)))
		tblAll.Write(tbl[:])
		stampHeaderV2(&hdr, tblAll.Bytes())
		crossOvFile.Write(hdr[:])
		crossOvFile.Write(tblAll.Bytes())
		crossOvFile.Write(c1)
		crossOvFile.Write(c2)
		crossOvPath := filepath.Join(dir, "cross_ov.cmem")
		if err := os.WriteFile(crossOvPath, crossOvFile.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		crossOvOut := filepath.Join(dir, "cross_ov.out")
		if _, err := DecompressSparseMemory(context.Background(), crossOvPath, crossOvOut, 0); err == nil || !strings.Contains(err.Error(), "overlapping or out-of-order logical ranges") {
			t.Fatalf("expected cross-chunk overlap error, got %v", err)
		}
		if _, err := os.Stat(crossOvOut); !os.IsNotExist(err) {
			t.Fatalf("expected no output file after cross-chunk overlap error, stat err=%v", err)
		}

		// 8. partitionExtentsFixed never exceeds chunkSize when curBytes == chunkSize.
		parts := partitionExtentsFixed([]dataExtent{
			{start: 0, end: 8192},
			{start: 16384, end: 24576},
		}, 8192)
		if len(parts) != 2 {
			t.Fatalf("partitionExtentsFixed = %d chunks, want 2", len(parts))
		}
		for i, p := range parts {
			var sum int64
			for _, e := range p {
				sum += e.end - e.start
			}
			if sum > 8192 {
				t.Fatalf("chunk %d size = %d, exceeds chunkSize 8192", i, sum)
			}
		}
	})

	t.Run("zero_chunk_empty_and_all_zero_roundtrip", func(t *testing.T) {
		for _, sz := range []int64{0, 64 * 1024} {
			dir := t.TempDir()
			src := filepath.Join(dir, "zero.raw")
			f, err := os.Create(src)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Truncate(sz); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			cmem := filepath.Join(dir, "zero.cmem")
			stats, err := CompressSparseMemory(context.Background(), src, cmem, CodecZstd)
			if err != nil {
				t.Fatalf("CompressSparseMemory(size=%d): %v", sz, err)
			}
			if stats.LogicalBytes != sz || stats.PopulatedBytes != 0 {
				t.Fatalf("stats(size=%d) = %+v", sz, stats)
			}
			dst := filepath.Join(dir, "zero.out")
			gotSize, err := DecompressSparseMemory(context.Background(), cmem, dst, sz)
			if err != nil || gotSize != sz {
				t.Fatalf("DecompressSparseMemory(size=%d) = (%d, %v)", sz, gotSize, err)
			}
		}
	})

	t.Run("multi_chunk_streaming_exceeds_8MiB_and_respects_maxLogicalBytes", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "multi.raw")
		const total = int64(20 << 20) // 20 MiB -> 3 fixed 8 MiB chunks
		data := make([]byte, total)
		for i := range data {
			data[i] = byte((i*31 + i/4096) & 0xff)
		}
		if err := os.WriteFile(src, data, 0o600); err != nil {
			t.Fatal(err)
		}
		cmem := filepath.Join(dir, "multi.cmem")
		stats, err := CompressSparseMemory(context.Background(), src, cmem, CodecZstdRaw)
		if err != nil {
			t.Fatalf("CompressSparseMemory(20MiB): %v", err)
		}
		if stats.LogicalBytes != total {
			t.Fatalf("LogicalBytes = %d, want %d", stats.LogicalBytes, total)
		}
		if _, err := DecompressSparseMemory(context.Background(), cmem, filepath.Join(dir, "small.out"), 1<<20); err == nil {
			t.Fatal("expected maxLogicalBytes rejection")
		}
		dst := filepath.Join(dir, "multi.out")
		if _, err := DecompressSparseMemory(context.Background(), cmem, dst, total); err != nil {
			t.Fatalf("DecompressSparseMemory(20MiB): %v", err)
		}
		got, err := os.ReadFile(dst)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, data) {
			t.Fatal("20 MiB multi-chunk round-trip mismatch")
		}
	})

	t.Run("rejects_unknown_codec_and_fifo", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "src.raw")
		if err := os.WriteFile(src, bytes.Repeat([]byte{1}, 4096), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := CompressSparseMemory(context.Background(), src, filepath.Join(dir, "u.cmem"), CompressCodec(99)); err == nil {
			t.Fatal("expected error for unknown codec")
		}
		fifo := filepath.Join(dir, "pipe")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Skipf("mkfifo unavailable: %v", err)
		}
		if _, err := ReadCompressedLogicalSize(fifo); err == nil {
			t.Fatal("expected FIFO error from ReadCompressedLogicalSize")
		}
		if _, err := CompressSparseMemory(context.Background(), fifo, filepath.Join(dir, "f.cmem"), CodecZstd); err == nil {
			t.Fatal("expected FIFO error from CompressSparseMemory")
		}
		if _, err := DecompressSparseMemory(context.Background(), fifo, filepath.Join(dir, "f.out"), 0); err == nil {
			t.Fatal("expected FIFO error from DecompressSparseMemory")
		}
	})

	t.Run("honors_cancelled_context", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "src")
		if err := os.WriteFile(src, bytes.Repeat([]byte{1}, 8192), 0o600); err != nil {
			t.Fatal(err)
		}
		cmem := filepath.Join(dir, "valid.cmem")
		if _, err := CompressSparseMemory(context.Background(), src, cmem, CodecZstdRaw); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := CompressSparseMemory(ctx, src, filepath.Join(dir, "out.cmem"), CodecZstdRaw); err == nil {
			t.Fatal("expected compress context cancellation error")
		}
		if _, err := DecompressSparseMemory(ctx, cmem, filepath.Join(dir, "out.raw"), 0); err == nil {
			t.Fatal("expected decompress context cancellation error")
		}
	})

	t.Run("header_and_table_crc32c_rejects_bit_flips", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "src.raw")
		if err := os.WriteFile(src, bytes.Repeat([]byte{0x42}, 16*1024), 0o600); err != nil {
			t.Fatal(err)
		}
		cmem := filepath.Join(dir, "valid.cmem")
		if _, err := CompressSparseMemory(context.Background(), src, cmem, CodecZstd); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(cmem)
		if err != nil {
			t.Fatal(err)
		}
		flipCases := []struct {
			name   string
			offset int
		}{
			{name: "codec", offset: 12},
			{name: "totalSize_lsb", offset: 16},
			{name: "totalSize_msb", offset: 23},
			{name: "numChunks", offset: 24},
			{name: "headerCRC", offset: 28},
			{name: "tableCRC", offset: 32},
			{name: "chunkTable_offset", offset: sparseMemHeaderBytesV2},
			{name: "chunkTable_length", offset: sparseMemHeaderBytesV2 + 8},
		}
		for _, tc := range flipCases {
			t.Run(tc.name, func(t *testing.T) {
				mut := append([]byte(nil), raw...)
				mut[tc.offset] ^= 0x01
				p := filepath.Join(dir, tc.name+".cmem")
				if err := os.WriteFile(p, mut, 0o600); err != nil {
					t.Fatal(err)
				}
				if _, err := ReadCompressedLogicalSize(p); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
					t.Fatalf("ReadCompressedLogicalSize(%s) = %v, want checksum mismatch", tc.name, err)
				}
				if _, err := DecompressSparseMemory(context.Background(), p, filepath.Join(dir, tc.name+".out"), 0); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
					t.Fatalf("DecompressSparseMemory(%s) = %v, want checksum mismatch", tc.name, err)
				}
			})
		}
	})

	t.Run("coalesces_extents_past_cap_and_preserves_exact_bytes", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "frag.raw")
		const pages = 32 // 16 non-zero pages alternating with 16 hole pages
		f, err := os.Create(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(pages * sparseBlock); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < pages; i += 2 {
			page := bytes.Repeat([]byte{byte(i + 1)}, sparseBlock)
			if _, err := f.WriteAt(page, int64(i*sparseBlock)); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		cmem := filepath.Join(dir, "frag.cmem")
		stats, err := compressSparseMemoryWithExtentCap(context.Background(), src, cmem, CodecZstd, 4)
		if err != nil {
			t.Fatalf("compressSparseMemoryWithExtentCap(maxExtents=4): %v", err)
		}
		if stats.PopulatedBytes != (pages/2)*sparseBlock {
			t.Fatalf("PopulatedBytes = %d, want %d", stats.PopulatedBytes, (pages/2)*sparseBlock)
		}
		dst := filepath.Join(dir, "frag.out")
		if _, err := DecompressSparseMemory(context.Background(), cmem, dst, pages*sparseBlock); err != nil {
			t.Fatalf("DecompressSparseMemory: %v", err)
		}
		want, err := os.ReadFile(src)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", src, err)
		}
		got, err := os.ReadFile(dst)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", dst, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatal("coalesced extent round-trip mismatch")
		}
	})

	t.Run("write_error_not_masked_by_context_canceled_and_single_chunk_cancel", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "big.raw")
		// 40 MiB -> 5 chunks (> maxInFlightChunks=3) so producer blocks on bufPool
		// and g.Wait() deterministically sees context.Canceled when write fails on chunk 0.
		const total = int64(40 << 20)
		data := make([]byte, total)
		for i := range data {
			data[i] = byte((i*17 + i/4096) & 0xff)
		}
		if err := os.WriteFile(src, data, 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(src)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()

		// Fake io.Writer that fails with ENOSPC once header + table + first chunk starts writing.
		failW := &errAfterNWriter{limit: sparseMemHeaderBytesV2 + 5*16 + 1, err: syscall.ENOSPC}
		_, _, err = writeCompressedSparseMemory(context.Background(), f, failW, total, CodecZstdRaw, maxCompressedExtents)
		if err == nil || !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("expected ENOSPC write error (not context.Canceled), got %v", err)
		}

		// Single-chunk cancellation during final write returns context.Canceled (never nil).
		oneSrc := filepath.Join(dir, "one.raw")
		if err := os.WriteFile(oneSrc, bytes.Repeat([]byte{0x77}, 8192), 0o600); err != nil {
			t.Fatal(err)
		}
		of, err := os.Open(oneSrc)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = of.Close() }()
		mctx, mcancel := context.WithCancel(context.Background())
		cancelW := &cancelOnChunkWriter{cancelAfter: sparseMemHeaderBytesV2 + 16, cancel: mcancel}
		_, _, err = writeCompressedSparseMemory(mctx, of, cancelW, 8192, CodecZstdRaw, maxCompressedExtents)
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled on single-chunk final write cancel, got %v", err)
		}
	})
}

type errAfterNWriter struct {
	written int
	limit   int
	err     error
}

func (w *errAfterNWriter) Write(p []byte) (int, error) {
	if w.written >= w.limit {
		return 0, w.err
	}
	w.written += len(p)
	if w.written >= w.limit {
		return 0, w.err
	}
	return len(p), nil
}

type cancelOnChunkWriter struct {
	written     int
	cancelAfter int
	cancel      context.CancelFunc
}

func (w *cancelOnChunkWriter) Write(p []byte) (int, error) {
	w.written += len(p)
	if w.written > w.cancelAfter {
		w.cancel()
	}
	return len(p), nil
}

func TestTruncatedHeaderMaxChunksRejectsBeforeAlloc(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "truncated-max-chunks.cmem")

	// Craft a 36-byte file with valid header CRC claiming maxCompressedChunks.
	var hdr [sparseMemHeaderBytesV2]byte
	copy(hdr[0:8], sparseMemMagic)
	binary.LittleEndian.PutUint32(hdr[8:12], sparseMemVersionV2)
	hdr[12] = uint8(CodecZstd)
	binary.LittleEndian.PutUint64(hdr[16:24], uint64(sparseBlock))
	binary.LittleEndian.PutUint32(hdr[24:28], maxCompressedChunks)
	stampHeaderV2(&hdr, nil)
	if err := os.WriteFile(path, hdr[:], 0o600); err != nil {
		t.Fatal(err)
	}

	// Both ReadCompressedLogicalSize and DecompressSparseMemory must fail
	// immediately on dataStart > fileSize without allocating the ~5 MiB table.
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := ReadCompressedLogicalSize(path)
	runtime.ReadMemStats(&after)
	if err == nil || !strings.Contains(err.Error(), "truncated before chunk table end") {
		t.Fatalf("ReadCompressedLogicalSize = %v, want truncated before chunk table end", err)
	}
	// entries (131072 * 24B = 3 MiB) + tableBuf (131072 * 16B = 2 MiB) would allocate >5 MiB.
	if delta := after.TotalAlloc - before.TotalAlloc; delta >= 1<<20 {
		t.Fatalf("ReadCompressedLogicalSize allocated %d bytes on 36-byte truncated header, want < 1 MiB", delta)
	}

	dst := filepath.Join(dir, "out.raw")
	runtime.ReadMemStats(&before)
	_, err = DecompressSparseMemory(context.Background(), path, dst, sparseBlock)
	runtime.ReadMemStats(&after)
	if err == nil || !strings.Contains(err.Error(), "truncated before chunk table end") {
		t.Fatalf("DecompressSparseMemory = %v, want truncated before chunk table end", err)
	}
	if delta := after.TotalAlloc - before.TotalAlloc; delta >= 1<<20 {
		t.Fatalf("DecompressSparseMemory allocated %d bytes on 36-byte truncated header, want < 1 MiB", delta)
	}
}
