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
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sync/errgroup"
)

// CompressCodec selects userspace sparse compression for parked Firecracker
// memory snapshots stored on local tmpfs.
type CompressCodec uint8

const (
	CodecNone    CompressCodec = 0
	CodecZstd    CompressCodec = 1 // zstd SpeedFastest (~4x ratio)
	CodecZstdRaw CompressCodec = 2 // zstd SpeedFastest + NoEntropy (~3.2-3.6x ratio, 3x faster CPU/latency)
)

const (
	sparseMemMagic           = "ATEFCMEM"
	sparseMemVersionV2       = uint32(2) // v2: parallel chunked frames with offset table
	sparseMemHeaderBytesV2   = 28        // 8 magic + 4 ver + 1 codec + 3 reserved + 8 totalSize + 4 numChunks
	sparseMemEndSentinel     = ^uint64(0)
	maxCompressedLogicalSize = int64(1) << 40 // 1 TiB upper bound on restored logical file size
	maxEncodePreallocBytes   = 64 << 20       // cap per-chunk buffer Grow heuristic
	compressReadChunkBytes   = 1 << 20        // 1 MiB read buffer per worker
	compressIOBufBytes       = 256 << 10      // 256 KiB stream buffer
	parallelWorkers          = 2              // 2-way parallel frame encode/decode
	maxConcurrentOps         = 4              // per-pod decompression concurrency cap
	minBytesPerChunk         = 4 << 20        // avoid spawning goroutines for tiny snapshots
	decoderMaxWindowBytes    = 8 << 20        // 8 MiB max decoder window (encoder uses 512 KiB)
)

var (
	decompressOpSem = make(chan struct{}, maxConcurrentOps)
)

func acquireOpSlot(ctx context.Context, sem chan struct{}) (func(), error) {
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type dataExtent struct {
	start int64
	end   int64
}

var (
	readBufPool = sync.Pool{New: func() any { b := make([]byte, compressReadChunkBytes); return &b }}
	copyBufPool = sync.Pool{New: func() any { b := make([]byte, compressIOBufBytes); return &b }}

	zstdWriterPool = sync.Pool{New: func() any {
		w, err := zstd.NewWriter(nil,
			zstd.WithEncoderLevel(zstd.SpeedFastest),
			zstd.WithEncoderConcurrency(1),
			zstd.WithWindowSize(512<<10),
		)
		if err != nil {
			panic(err)
		}
		return w
	}}
	zstdRawWriterPool = sync.Pool{New: func() any {
		w, err := zstd.NewWriter(nil,
			zstd.WithEncoderLevel(zstd.SpeedFastest),
			zstd.WithNoEntropyCompression(true),
			zstd.WithEncoderConcurrency(1),
			zstd.WithWindowSize(512<<10),
		)
		if err != nil {
			panic(err)
		}
		return w
	}}
	zstdReaderPool = sync.Pool{New: func() any {
		r, err := zstd.NewReader(nil,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxWindow(decoderMaxWindowBytes),
		)
		if err != nil {
			panic(err)
		}
		return r
	}}
)

// ParseCompressCodec parses a flag/env string ("off", "none", "zstd", "zstd-raw").
func ParseCompressCodec(s string) (CompressCodec, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "off", "none":
		return CodecNone, nil
	case "zstd":
		return CodecZstd, nil
	case "zstd-raw":
		return CodecZstdRaw, nil
	default:
		return CodecNone, fmt.Errorf("unsupported snapshot compression codec %q (want off, zstd, or zstd-raw)", s)
	}
}

func (c CompressCodec) String() string {
	switch c {
	case CodecNone:
		return "off"
	case CodecZstd:
		return "zstd"
	case CodecZstdRaw:
		return "zstd-raw"
	default:
		return fmt.Sprintf("unknown(%d)", uint8(c))
	}
}

// CompressStats summarizes a sparse memory compression run.
type CompressStats struct {
	LogicalBytes    int64
	PopulatedBytes  int64
	CompressedBytes int64
}

// partitionExtents splits SEEK_DATA extents into up to maxChunks roughly equal
// byte-budget slices so multiple goroutines can encode/decode concurrently.
func partitionExtents(exts []dataExtent, totalExtBytes int64, maxChunks int) [][]dataExtent {
	if len(exts) == 0 {
		return nil
	}
	nChunks := maxChunks
	if totalExtBytes < int64(minBytesPerChunk)*2 {
		nChunks = 1
	} else if c := int((totalExtBytes + minBytesPerChunk - 1) / minBytesPerChunk); c < nChunks {
		nChunks = c
	}
	if nChunks <= 1 {
		return [][]dataExtent{exts}
	}

	target := (totalExtBytes + int64(nChunks) - 1) / int64(nChunks)
	// Align split points to sparseBlock (4 KiB) boundaries.
	target = ((target + sparseBlock - 1) / sparseBlock) * sparseBlock

	chunks := make([][]dataExtent, 0, nChunks)
	var cur []dataExtent
	var curBytes int64
	for _, e := range exts {
		pos := e.start
		for pos < e.end {
			rem := e.end - pos
			if len(chunks) < nChunks-1 && curBytes+rem > target {
				take := target - curBytes
				// Round take up to sparseBlock so we don't split a 4 KiB page.
				if take < sparseBlock {
					take = sparseBlock
				}
				take = ((take + sparseBlock - 1) / sparseBlock) * sparseBlock
				if take > rem {
					take = rem
				}
				cur = append(cur, dataExtent{start: pos, end: pos + take})
				chunks = append(chunks, cur)
				cur = nil
				curBytes = 0
				pos += take
				continue
			}
			cur = append(cur, dataExtent{start: pos, end: e.end})
			curBytes += rem
			pos = e.end
		}
	}
	if len(cur) > 0 {
		chunks = append(chunks, cur)
	}
	return chunks
}

// CompressSparseMemory encodes only the non-zero 4 KiB-aligned runs inside
// SEEK_DATA extents of srcPath into dstPath atomically (via temp file + rename),
// using parallel independent compressed frames.
func CompressSparseMemory(ctx context.Context, srcPath, dstPath string, codec CompressCodec) (CompressStats, error) {
	var stats CompressStats
	if codec == CodecNone {
		return stats, fmt.Errorf("CompressSparseMemory called with CodecNone")
	}
	src, err := os.OpenFile(srcPath, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return stats, fmt.Errorf("opening sparse memory source %q: %w", srcPath, err)
	}
	defer func() { _ = src.Close() }()

	si, err := src.Stat()
	if err != nil {
		return stats, fmt.Errorf("stat sparse memory source %q: %w", srcPath, err)
	}
	if !si.Mode().IsRegular() {
		return stats, fmt.Errorf("sparse memory source %q is not a regular file", srcPath)
	}
	totalSize := si.Size()
	stats.LogicalBytes = totalSize

	sfd := int(src.Fd())
	var exts []dataExtent
	var totalExtBytes int64
	for off := int64(0); off < totalSize; {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		ds, de, done, err := nextDataExtent(sfd, off)
		if err != nil {
			return stats, fmt.Errorf("seeking data extent @%d: %w", off, err)
		}
		if done {
			break
		}
		exts = append(exts, dataExtent{start: ds, end: de})
		totalExtBytes += de - ds
		off = de
	}

	partitions := partitionExtents(exts, totalExtBytes, parallelWorkers)
	numChunks := len(partitions)
	encodedChunks := make([][]byte, numChunks)
	popCounts := make([]int64, numChunks)

	g, gctx := errgroup.WithContext(ctx)
	for i := 0; i < numChunks; i++ {
		idx := i
		part := partitions[i]
		g.Go(func() error {
			data, pop, err := encodeChunk(gctx, src, part, codec)
			if err != nil {
				return err
			}
			encodedChunks[idx] = data
			popCounts[idx] = pop
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return stats, err
	}
	for _, p := range popCounts {
		stats.PopulatedBytes += p
	}

	dst, err := os.CreateTemp(filepath.Dir(dstPath), filepath.Base(dstPath)+".*.tmp")
	if err != nil {
		return stats, fmt.Errorf("creating compressed snapshot temp beside %q: %w", dstPath, err)
	}
	tmpPath := dst.Name()
	ok := false
	defer func() {
		if !ok {
			_ = dst.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	if err := dst.Chmod(0o640); err != nil {
		return stats, fmt.Errorf("chmod compressed snapshot temp %q: %w", tmpPath, err)
	}

	bw := bufio.NewWriterSize(dst, compressIOBufBytes)
	var hdr [sparseMemHeaderBytesV2]byte
	copy(hdr[0:8], sparseMemMagic)
	binary.LittleEndian.PutUint32(hdr[8:12], sparseMemVersionV2)
	hdr[12] = uint8(codec)
	binary.LittleEndian.PutUint64(hdr[16:24], uint64(totalSize))
	binary.LittleEndian.PutUint32(hdr[24:28], uint32(numChunks))
	if _, err := bw.Write(hdr[:]); err != nil {
		return stats, fmt.Errorf("writing header: %w", err)
	}

	// Write chunk table: numChunks pairs of (offset:uint64, length:uint64).
	dataStart := int64(sparseMemHeaderBytesV2) + int64(numChunks)*16
	curOff := dataStart
	var tblEntry [16]byte
	for _, c := range encodedChunks {
		binary.LittleEndian.PutUint64(tblEntry[0:8], uint64(curOff))
		binary.LittleEndian.PutUint64(tblEntry[8:16], uint64(len(c)))
		if _, err := bw.Write(tblEntry[:]); err != nil {
			return stats, fmt.Errorf("writing chunk table: %w", err)
		}
		curOff += int64(len(c))
	}
	for _, c := range encodedChunks {
		if _, err := bw.Write(c); err != nil {
			return stats, fmt.Errorf("writing compressed chunk: %w", err)
		}
	}
	if err := bw.Flush(); err != nil {
		return stats, fmt.Errorf("flushing compressed snapshot: %w", err)
	}
	stats.CompressedBytes = curOff
	if err := dst.Close(); err != nil {
		return stats, fmt.Errorf("closing compressed temp file: %w", err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return stats, fmt.Errorf("renaming compressed snapshot: %w", err)
	}
	ok = true
	return stats, nil
}

func encodeChunk(ctx context.Context, src *os.File, part []dataExtent, codec CompressCodec) ([]byte, int64, error) {
	var out bytes.Buffer
	// Pre-size heuristic (~30% of uncompressed).
	var est int64
	for _, e := range part {
		est += e.end - e.start
	}
	if est > 0 {
		prealloc := min(est/3+4096, int64(maxEncodePreallocBytes))
		out.Grow(int(prealloc))
	}

	var zw *zstd.Encoder
	switch codec {
	case CodecZstd:
		zw = zstdWriterPool.Get().(*zstd.Encoder)
		defer func() {
			zw.Reset(nil)
			zstdWriterPool.Put(zw)
		}()
	case CodecZstdRaw:
		zw = zstdRawWriterPool.Get().(*zstd.Encoder)
		defer func() {
			zw.Reset(nil)
			zstdRawWriterPool.Put(zw)
		}()
	default:
		return nil, 0, fmt.Errorf("unsupported codec %d", codec)
	}
	zw.Reset(&out)

	bufPtr := readBufPool.Get().(*[]byte)
	buf := *bufPtr
	defer readBufPool.Put(bufPtr)

	var pop int64
	var extHdr [16]byte
	writeRun := func(off int64, p []byte) error {
		binary.LittleEndian.PutUint64(extHdr[0:8], uint64(off))
		binary.LittleEndian.PutUint64(extHdr[8:16], uint64(len(p)))
		if _, err := zw.Write(extHdr[:]); err != nil {
			return err
		}
		if _, err := zw.Write(p); err != nil {
			return err
		}
		pop += int64(len(p))
		return nil
	}

	for _, e := range part {
		for pos := e.start; pos < e.end; {
			if err := ctx.Err(); err != nil {
				_ = zw.Close()
				return nil, 0, err
			}
			n := min(int64(len(buf)), e.end-pos)
			if _, err := src.ReadAt(buf[:n], pos); err != nil {
				_ = zw.Close()
				return nil, 0, fmt.Errorf("reading extent @%d+%d: %w", pos, n, err)
			}
			if err := emitNonZeroRuns(pos, buf[:n], writeRun); err != nil {
				_ = zw.Close()
				return nil, 0, fmt.Errorf("compressing extent @%d+%d: %w", pos, n, err)
			}
			pos += n
		}
	}

	binary.LittleEndian.PutUint64(extHdr[0:8], sparseMemEndSentinel)
	if _, err := zw.Write(extHdr[0:8]); err != nil {
		_ = zw.Close()
		return nil, 0, fmt.Errorf("writing sentinel: %w", err)
	}
	if err := zw.Close(); err != nil {
		return nil, 0, fmt.Errorf("closing compressed chunk: %w", err)
	}
	return out.Bytes(), pop, nil
}

// emitNonZeroRuns splits p (located at baseOff) into maximal non-zero runs by
// skipping full sparseBlock (4 KiB) all-zero pages, then invokes emit on each run.
func emitNonZeroRuns(baseOff int64, p []byte, emit func(off int64, data []byte) error) error {
	for i := 0; i < len(p); {
		if (baseOff+int64(i))%sparseBlock == 0 && i+sparseBlock <= len(p) && allZero(p[i:i+sparseBlock]) {
			i += sparseBlock
			continue
		}
		start := i
		step := sparseBlock
		if rem := (baseOff + int64(i)) % sparseBlock; rem != 0 {
			step = int(sparseBlock - rem)
		}
		i = min(i+step, len(p))
		for i < len(p) {
			if (baseOff+int64(i))%sparseBlock == 0 && i+sparseBlock <= len(p) && allZero(p[i:i+sparseBlock]) {
				break
			}
			i = min(i+sparseBlock, len(p))
		}
		if err := emit(baseOff+int64(start), p[start:i]); err != nil {
			return err
		}
	}
	return nil
}

func parseCompressedHeaderV2(r io.Reader) (codec CompressCodec, totalSize int64, numChunks uint32, err error) {
	var hdr [sparseMemHeaderBytesV2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return CodecNone, 0, 0, fmt.Errorf("reading compressed snapshot header: %w", err)
	}
	if string(hdr[0:8]) != sparseMemMagic {
		return CodecNone, 0, 0, fmt.Errorf("invalid compressed snapshot magic %q", hdr[0:8])
	}
	ver := binary.LittleEndian.Uint32(hdr[8:12])
	if ver != sparseMemVersionV2 {
		return CodecNone, 0, 0, fmt.Errorf("unsupported compressed snapshot version %d", ver)
	}
	codec = CompressCodec(hdr[12])
	if codec != CodecZstd && codec != CodecZstdRaw {
		return CodecNone, 0, 0, fmt.Errorf("unsupported compressed snapshot codec %d", codec)
	}
	if hdr[13] != 0 || hdr[14] != 0 || hdr[15] != 0 {
		return CodecNone, 0, 0, fmt.Errorf("non-zero reserved header bytes %x", hdr[13:16])
	}
	rawTotalSize := binary.LittleEndian.Uint64(hdr[16:24])
	if rawTotalSize > uint64(maxCompressedLogicalSize) {
		return CodecNone, 0, 0, fmt.Errorf("logical size %d exceeds maximum %d", rawTotalSize, maxCompressedLogicalSize)
	}
	totalSize = int64(rawTotalSize)
	numChunks = binary.LittleEndian.Uint32(hdr[24:28])
	if numChunks > 64 {
		return CodecNone, 0, 0, fmt.Errorf("excessive compressed chunk count %d", numChunks)
	}
	if numChunks > 0 && totalSize == 0 {
		return CodecNone, 0, 0, fmt.Errorf("compressed snapshot has %d chunks with zero logical size", numChunks)
	}
	return codec, totalSize, numChunks, nil
}

// ReadCompressedLogicalSize reads only the 28-byte header of a compressed
// memory snapshot and returns its uncompressed logical size in bytes.
func ReadCompressedLogicalSize(srcPath string) (int64, error) {
	f, err := os.OpenFile(srcPath, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if !fi.Mode().IsRegular() {
		return 0, fmt.Errorf("compressed snapshot %q is not a regular file", srcPath)
	}
	_, totalSize, _, err := parseCompressedHeaderV2(f)
	return totalSize, err
}

// DecompressSparseMemory restores a v2 parallel-chunked compressed sparse memory
// file into a true sparse file at dstPath (atomically via temp + rename) using
// lock-free concurrent pwrite (WriteAt) across all compressed chunks.
func DecompressSparseMemory(ctx context.Context, srcPath, dstPath string) (int64, error) {
	release, err := acquireOpSlot(ctx, decompressOpSem)
	if err != nil {
		return 0, fmt.Errorf("waiting for decompression slot: %w", err)
	}
	defer release()
	src, err := os.OpenFile(srcPath, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return 0, fmt.Errorf("opening compressed snapshot %q: %w", srcPath, err)
	}
	defer func() { _ = src.Close() }()

	si, err := src.Stat()
	if err != nil {
		return 0, fmt.Errorf("stat compressed snapshot %q: %w", srcPath, err)
	}
	if !si.Mode().IsRegular() {
		return 0, fmt.Errorf("compressed snapshot %q is not a regular file", srcPath)
	}
	fileSize := si.Size()

	_, totalSize, numChunks, err := parseCompressedHeaderV2(src)
	if err != nil {
		return 0, err
	}

	type chunkEntry struct {
		off int64
		len int64
	}
	entries := make([]chunkEntry, numChunks)
	dataStart := int64(sparseMemHeaderBytesV2) + int64(numChunks)*16
	prevEnd := dataStart
	var tblBuf [16]byte
	for i := uint32(0); i < numChunks; i++ {
		if _, err := io.ReadFull(src, tblBuf[:]); err != nil {
			return 0, fmt.Errorf("reading chunk table entry %d: %w", i, err)
		}
		co := int64(binary.LittleEndian.Uint64(tblBuf[0:8]))
		cl := int64(binary.LittleEndian.Uint64(tblBuf[8:16]))
		if co < prevEnd || cl <= 0 || co > fileSize || cl > fileSize-co {
			return 0, fmt.Errorf("invalid or overlapping chunk %d range [%d, +%d) in file size %d (min offset %d)", i, co, cl, fileSize, prevEnd)
		}
		entries[i] = chunkEntry{off: co, len: cl}
		prevEnd = co + cl
	}

	dst, err := os.CreateTemp(filepath.Dir(dstPath), filepath.Base(dstPath)+".*.tmp")
	if err != nil {
		return 0, fmt.Errorf("creating decompressed snapshot temp beside %q: %w", dstPath, err)
	}
	tmpPath := dst.Name()
	ok := false
	defer func() {
		if !ok {
			_ = dst.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	if err := dst.Chmod(0o640); err != nil {
		return 0, fmt.Errorf("chmod decompressed snapshot temp %q: %w", tmpPath, err)
	}

	if err := dst.Truncate(totalSize); err != nil {
		return 0, fmt.Errorf("truncating decompressed snapshot to %d: %w", totalSize, err)
	}

	var totalWritten atomic.Int64
	g, gctx := errgroup.WithContext(ctx)
	for _, ce := range entries {
		entry := ce
		g.Go(func() error {
			return decodeChunk(gctx, src, dst, entry.off, entry.len, totalSize, &totalWritten)
		})
	}
	if err := g.Wait(); err != nil {
		return 0, err
	}

	if err := dst.Close(); err != nil {
		return 0, fmt.Errorf("closing decompressed snapshot: %w", err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("renaming decompressed snapshot: %w", err)
	}
	ok = true
	return totalSize, nil
}

func decodeChunk(ctx context.Context, src, dst *os.File, chunkOff, chunkLen, totalSize int64, totalWritten *atomic.Int64) error {
	sr := io.NewSectionReader(src, chunkOff, chunkLen)
	br := bufio.NewReaderSize(sr, compressIOBufBytes)
	zr := zstdReaderPool.Get().(*zstd.Decoder)
	if err := zr.Reset(br); err != nil {
		_ = zr.Reset(nil)
		zstdReaderPool.Put(zr)
		return fmt.Errorf("resetting zstd decoder: %w", err)
	}
	defer func() {
		_ = zr.Reset(nil)
		zstdReaderPool.Put(zr)
	}()

	copyBufPtr := copyBufPool.Get().(*[]byte)
	copyBuf := *copyBufPtr
	defer copyBufPool.Put(copyBufPtr)

	var offBuf [8]byte
	var lenBuf [8]byte
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := io.ReadFull(zr, offBuf[:]); err != nil {
			return fmt.Errorf("reading extent offset: %w", err)
		}
		rawOff := binary.LittleEndian.Uint64(offBuf[:])
		if rawOff == sparseMemEndSentinel {
			break
		}
		off := int64(rawOff)
		if _, err := io.ReadFull(zr, lenBuf[:]); err != nil {
			return fmt.Errorf("reading extent length: %w", err)
		}
		length := int64(binary.LittleEndian.Uint64(lenBuf[:]))
		if off < 0 || length <= 0 || off > totalSize || length > totalSize-off {
			return fmt.Errorf("invalid extent [%d, +%d) for logical size %d", off, length, totalSize)
		}
		if totalWritten.Add(length) > totalSize {
			return fmt.Errorf("decompressed bytes exceed logical size %d", totalSize)
		}
		rem := length
		pos := off
		for rem > 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			n := min(int64(len(copyBuf)), rem)
			if _, err := io.ReadFull(zr, copyBuf[:n]); err != nil {
				return fmt.Errorf("decompressing extent @%d+%d: %w", pos, n, err)
			}
			if _, err := dst.WriteAt(copyBuf[:n], pos); err != nil {
				return fmt.Errorf("writing extent @%d+%d: %w", pos, n, err)
			}
			pos += n
			rem -= n
		}
	}
	// Drain to EOF so zstd verifies the trailing frame checksum and rejects trailing data.
	var trailing [1]byte
	if n, err := zr.Read(trailing[:]); n != 0 || !errors.Is(err, io.EOF) {
		return fmt.Errorf("verifying compressed chunk EOF/CRC: n=%d err=%w", n, err)
	}
	return nil
}
