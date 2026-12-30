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
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/klauspost/compress/zstd"
)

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

			decSize, err := DecompressSparseMemory(context.Background(), cmem, dst)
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
		if _, err := DecompressSparseMemory(context.Background(), cmemLink, filepath.Join(dir, "out.raw")); err == nil {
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
			{name: "excessive_chunks", mutate: func(h *[sparseMemHeaderBytesV2]byte) { binary.LittleEndian.PutUint32(h[24:28], 65) }},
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
				if _, _, _, err := parseCompressedHeaderV2(bytes.NewReader(hdr[:])); err == nil {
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
		file.Write(hdr[:])

		var tbl [16]byte
		binary.LittleEndian.PutUint64(tbl[0:8], sparseMemHeaderBytesV2+16)
		binary.LittleEndian.PutUint64(tbl[8:16], uint64(chunkBuf.Len()))
		file.Write(tbl[:])
		file.Write(chunkBuf.Bytes())

		if err := os.WriteFile(cmem, file.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := DecompressSparseMemory(context.Background(), cmem, dst); err == nil {
			t.Fatal("expected decompression bomb error when total written bytes exceed logical size")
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
		overlap.Write(hdr[:])
		var tbl [16]byte
		dataStart := uint64(sparseMemHeaderBytesV2 + 2*16)
		for range 2 {
			binary.LittleEndian.PutUint64(tbl[0:8], dataStart)
			binary.LittleEndian.PutUint64(tbl[8:16], uint64(len(c1)))
			overlap.Write(tbl[:])
		}
		overlap.Write(c1)
		overlapPath := filepath.Join(dir, "overlap.cmem")
		if err := os.WriteFile(overlapPath, overlap.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := DecompressSparseMemory(context.Background(), overlapPath, filepath.Join(dir, "overlap.out")); err == nil {
			t.Fatal("expected error on overlapping chunk offsets")
		}

		// 2. Non-overlapping chunks whose combined written bytes exceed totalSize (4096+4096 > 6144).
		c2 := buildChunk(0, 4096, nil)
		var crossBomb bytes.Buffer
		binary.LittleEndian.PutUint64(hdr[16:24], 6144)
		binary.LittleEndian.PutUint32(hdr[24:28], 2)
		crossBomb.Write(hdr[:])
		binary.LittleEndian.PutUint64(tbl[0:8], dataStart)
		binary.LittleEndian.PutUint64(tbl[8:16], uint64(len(c1)))
		crossBomb.Write(tbl[:])
		binary.LittleEndian.PutUint64(tbl[0:8], dataStart+uint64(len(c1)))
		binary.LittleEndian.PutUint64(tbl[8:16], uint64(len(c2)))
		crossBomb.Write(tbl[:])
		crossBomb.Write(c1)
		crossBomb.Write(c2)
		crossPath := filepath.Join(dir, "cross.cmem")
		if err := os.WriteFile(crossPath, crossBomb.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := DecompressSparseMemory(context.Background(), crossPath, filepath.Join(dir, "cross.out")); err == nil {
			t.Fatal("expected error on cross-chunk decompression bomb")
		}

		// 3. Trailing payload after end sentinel.
		cTrail := buildChunk(0, 4096, []byte("extra"))
		var trailFile bytes.Buffer
		binary.LittleEndian.PutUint64(hdr[16:24], 8192)
		binary.LittleEndian.PutUint32(hdr[24:28], 1)
		trailFile.Write(hdr[:])
		binary.LittleEndian.PutUint64(tbl[0:8], uint64(sparseMemHeaderBytesV2+16))
		binary.LittleEndian.PutUint64(tbl[8:16], uint64(len(cTrail)))
		trailFile.Write(tbl[:])
		trailFile.Write(cTrail)
		trailPath := filepath.Join(dir, "trail.cmem")
		if err := os.WriteFile(trailPath, trailFile.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := DecompressSparseMemory(context.Background(), trailPath, filepath.Join(dir, "trail.out")); err == nil {
			t.Fatal("expected error on trailing data after sentinel")
		}
	})

	t.Run("honors_cancelled_context", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "src")
		if err := os.WriteFile(src, bytes.Repeat([]byte{1}, 8192), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := CompressSparseMemory(ctx, src, filepath.Join(dir, "out.cmem"), CodecZstdRaw); err == nil {
			t.Fatal("expected context cancellation error")
		}
	})
}
