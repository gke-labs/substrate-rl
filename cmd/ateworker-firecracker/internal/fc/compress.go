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
	"hash/crc32"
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

// CompressCodec selects userspace sparse compression for Firecracker MEMORY
// checkpoint memory-ranges files.
type CompressCodec uint8

const (
	CodecNone    CompressCodec = 0
	CodecZstd    CompressCodec = 1 // zstd SpeedFastest (~4x ratio)
	CodecZstdRaw CompressCodec = 2 // zstd SpeedFastest + NoEntropy (~3.2-3.6x ratio, 3x faster CPU/latency)
)

const (
	sparseMemMagic = "ATEFCMEM"
	// sparseMemVersionV2 is the initial in-repo parallel-chunked format version
	// (numbered v2 to match ATESPRSE v2; there is no v1 in this repo).
	sparseMemVersionV2 = uint32(2)
	// 8 magic + 4 ver + 1 codec + 3 reserved + 8 totalSize + 4 numChunks + 4 headerCRC32C + 4 tableCRC32C.
	sparseMemHeaderBytesV2   = 36
	sparseMemHeaderBodyBytes = 28
	sparseMemEndSentinel     = ^uint64(0)
	maxCompressedLogicalSize = int64(1) << 40 // 1 TiB upper bound on restored logical file size
	compressChunkBytes       = 8 << 20        // 8 MiB uncompressed input per chunk (matches parZstdChunk)
	maxCompressedChunks      = 1 << 17        // 131,072 chunks (covers 1 TiB at 8 MiB/chunk)
	maxCompressedExtents     = 1 << 18        // 262,144 SEEK_DATA extents before coalescing adjacent extents
	compressReadChunkBytes   = 1 << 20        // 1 MiB read buffer per worker
	compressIOBufBytes       = 256 << 10      // 256 KiB stream buffer
	parallelWorkers          = 2              // 2-way parallel frame encode/decode
	maxInFlightChunks        = 3              // 2 encoding + 1 awaiting flush (fixed reusable buffer set)
	maxConcurrentOps         = 4              // per-pod decompression concurrency cap
	decoderMaxWindowBytes    = 8 << 20        // 8 MiB max decoder window (encoder uses 512 KiB)
)

var (
	crc32cTable     = crc32.MakeTable(crc32.Castagnoli)
	decompressOpSem = make(chan struct{}, maxConcurrentOps)
)

func acquireOpSlot(ctx context.Context, sem chan struct{}) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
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
)

// newChunkEncoder creates a fresh single-threaded zstd encoder. Encoders are
// intentionally not stored in a global sync.Pool because klauspost's Encoder
// allocates an internal channel on first use that would bind it to the first
// synctest bubble (see pkg/objectstorage/parzstd.go).
func newChunkEncoder(codec CompressCodec) (*zstd.Encoder, error) {
	switch codec {
	case CodecZstd:
		return zstd.NewWriter(nil,
			zstd.WithEncoderLevel(zstd.SpeedFastest),
			zstd.WithEncoderConcurrency(1),
			zstd.WithWindowSize(512<<10),
		)
	case CodecZstdRaw:
		return zstd.NewWriter(nil,
			zstd.WithEncoderLevel(zstd.SpeedFastest),
			zstd.WithNoEntropyCompression(true),
			zstd.WithEncoderConcurrency(1),
			zstd.WithWindowSize(512<<10),
		)
	default:
		return nil, fmt.Errorf("unsupported codec %d", codec)
	}
}

// newChunkDecoder creates a fresh single-threaded zstd decoder with a bounded
// window so idle decoders are not retained indefinitely in a global sync.Pool.
func newChunkDecoder() (*zstd.Decoder, error) {
	return zstd.NewReader(nil,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxWindow(decoderMaxWindowBytes),
	)
}

// ErrSourceRead marks errors reading or validating the source memory file
// (open, stat, non-regular, size bounds, SEEK_DATA/SEEK_HOLE, invalid extents,
// or ReadAt) so callers do not silently fall back to keeping a damaged source.
var ErrSourceRead = errors.New("sparse memory source error")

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
		return CodecNone, fmt.Errorf("unsupported snapshot compression codec %q (want off, none, zstd, or zstd-raw)", s)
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

// appendExtentCoalesced appends [ds, de) to exts, or extends the last extent
// once len(exts) reaches maxExtents so extent metadata stays bounded even on
// highly fragmented guests. emitNonZeroRuns still skips any zero 4 KiB pages
// inside the coalesced span.
func appendExtentCoalesced(exts []dataExtent, ds, de int64, maxExtents int) []dataExtent {
	if maxExtents > 0 && len(exts) >= maxExtents {
		exts[len(exts)-1].end = de
		return exts
	}
	return append(exts, dataExtent{start: ds, end: de})
}

// partitionExtentsFixed splits sorted SEEK_DATA extents into fixed-size chunks
// (each at most chunkSize bytes, aligned to sparseBlock) so per-chunk heap
// buffering stays bounded regardless of guest RAM size or compressibility.
func partitionExtentsFixed(exts []dataExtent, chunkSize int64) [][]dataExtent {
	if len(exts) == 0 {
		return nil
	}
	if chunkSize < sparseBlock {
		chunkSize = sparseBlock
	}
	chunkSize = ((chunkSize + sparseBlock - 1) / sparseBlock) * sparseBlock

	var chunks [][]dataExtent
	var cur []dataExtent
	var curBytes int64
	for _, e := range exts {
		pos := e.start
		for pos < e.end {
			if curBytes >= chunkSize {
				chunks = append(chunks, cur)
				cur = nil
				curBytes = 0
			}
			rem := e.end - pos
			if curBytes+rem > chunkSize {
				take := chunkSize - curBytes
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
// streaming fixed-size chunks through a bounded set of reusable buffers and
// patching the chunk offset table and table checksum via WriteAt.
func CompressSparseMemory(ctx context.Context, srcPath, dstPath string, codec CompressCodec) (CompressStats, error) {
	return compressSparseMemoryWithExtentCap(ctx, srcPath, dstPath, codec, maxCompressedExtents)
}

func compressSparseMemoryWithExtentCap(ctx context.Context, srcPath, dstPath string, codec CompressCodec, maxExtents int) (CompressStats, error) {
	var stats CompressStats
	if err := ctx.Err(); err != nil {
		return stats, err
	}
	if codec != CodecZstd && codec != CodecZstdRaw {
		return stats, fmt.Errorf("CompressSparseMemory called with unsupported codec %v", codec)
	}
	src, err := os.OpenFile(srcPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return stats, fmt.Errorf("%w: opening sparse memory source %q: %w", ErrSourceRead, srcPath, err)
	}
	defer func() { _ = src.Close() }()

	si, err := src.Stat()
	if err != nil {
		return stats, fmt.Errorf("%w: stat sparse memory source %q: %w", ErrSourceRead, srcPath, err)
	}
	if !si.Mode().IsRegular() {
		return stats, fmt.Errorf("%w: sparse memory source %q is not a regular file", ErrSourceRead, srcPath)
	}
	totalSize := si.Size()
	if totalSize < 0 || totalSize > maxCompressedLogicalSize {
		return stats, fmt.Errorf("%w: sparse memory source %q size %d exceeds maximum %d", ErrSourceRead, srcPath, totalSize, maxCompressedLogicalSize)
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
	tableBytes, stats, err := writeCompressedSparseMemory(ctx, src, bw, totalSize, codec, maxExtents)
	if err != nil {
		return stats, err
	}
	if err := bw.Flush(); err != nil {
		return stats, fmt.Errorf("flushing compressed snapshot: %w", err)
	}
	if len(tableBytes) > 0 {
		var tableCRC [4]byte
		binary.LittleEndian.PutUint32(tableCRC[:], crc32.Checksum(tableBytes, crc32cTable))
		if _, err := dst.WriteAt(tableCRC[:], sparseMemHeaderBodyBytes+4); err != nil {
			return stats, fmt.Errorf("patching chunk table checksum: %w", err)
		}
		if _, err := dst.WriteAt(tableBytes, sparseMemHeaderBytesV2); err != nil {
			return stats, fmt.Errorf("patching chunk table: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return stats, err
	}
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

// writeCompressedSparseMemory streams the ATEFCMEM v2 header, reserved chunk
// table, and compressed chunks from src into out, returning the populated chunk
// table bytes for the caller to patch via WriteAt.
func writeCompressedSparseMemory(ctx context.Context, src *os.File, out io.Writer, totalSize int64, codec CompressCodec, maxExtents int) ([]byte, CompressStats, error) {
	stats := CompressStats{LogicalBytes: totalSize}
	sfd := int(src.Fd())
	var exts []dataExtent
	for off := int64(0); off < totalSize; {
		if err := ctx.Err(); err != nil {
			return nil, stats, err
		}
		ds, de, done, err := nextDataExtent(sfd, off)
		if err != nil {
			return nil, stats, fmt.Errorf("%w: seeking data extent @%d: %w", ErrSourceRead, off, err)
		}
		if done {
			break
		}
		if ds < off || de <= ds || de > totalSize {
			return nil, stats, fmt.Errorf("%w: invalid or concurrently modified data extent [%d, %d) at offset %d (size %d)", ErrSourceRead, ds, de, off, totalSize)
		}
		exts = appendExtentCoalesced(exts, ds, de, maxExtents)
		off = de
	}

	partitions := partitionExtentsFixed(exts, compressChunkBytes)
	numChunks := len(partitions)
	if numChunks > maxCompressedChunks {
		return nil, stats, fmt.Errorf("compressed chunk count %d exceeds maximum %d", numChunks, maxCompressedChunks)
	}

	var hdr [sparseMemHeaderBytesV2]byte
	copy(hdr[0:8], sparseMemMagic)
	binary.LittleEndian.PutUint32(hdr[8:12], sparseMemVersionV2)
	hdr[12] = uint8(codec)
	binary.LittleEndian.PutUint64(hdr[16:24], uint64(totalSize))
	binary.LittleEndian.PutUint32(hdr[24:28], uint32(numChunks))
	binary.LittleEndian.PutUint32(hdr[28:32], crc32.Checksum(hdr[0:sparseMemHeaderBodyBytes], crc32cTable))
	// hdr[32:36] holds tableCRC32C; zero for numChunks == 0, patched via WriteAt by caller when numChunks > 0.
	if _, err := out.Write(hdr[:]); err != nil {
		return nil, stats, fmt.Errorf("writing header: %w", err)
	}

	tableBytes := make([]byte, numChunks*16)
	if len(tableBytes) > 0 {
		if _, err := out.Write(tableBytes); err != nil {
			return nil, stats, fmt.Errorf("reserving chunk table: %w", err)
		}
	}

	curOff := int64(sparseMemHeaderBytesV2) + int64(len(tableBytes))
	if numChunks > 0 {
		type chunkJob struct {
			idx  int
			part []dataExtent
			buf  *bytes.Buffer
		}
		type chunkResult struct {
			idx int
			buf *bytes.Buffer
			pop int64
		}

		workers := min(parallelWorkers, numChunks)
		jobs := make(chan chunkJob)
		results := make(chan chunkResult, maxInFlightChunks)
		// Fixed reusable buffer set: doubles as the in-flight concurrency bound
		// and avoids per-chunk bytes.Buffer heap churn on large snapshots.
		bufPool := make(chan *bytes.Buffer, maxInFlightChunks)
		for range maxInFlightChunks {
			bufPool <- new(bytes.Buffer)
		}

		wctx, writeCancel := context.WithCancel(ctx)
		defer writeCancel()
		g, gctx := errgroup.WithContext(wctx)

		// Producer: acquires a reusable buffer before dispatching each chunk.
		g.Go(func() error {
			defer close(jobs)
			for i, part := range partitions {
				var buf *bytes.Buffer
				select {
				case buf = <-bufPool:
				case <-gctx.Done():
					return gctx.Err()
				}
				select {
				case jobs <- chunkJob{idx: i, part: part, buf: buf}:
				case <-gctx.Done():
					bufPool <- buf
					return gctx.Err()
				}
			}
			return nil
		})

		// Fixed worker pool: each worker owns one zstd.Encoder for its lifetime.
		var workerWG sync.WaitGroup
		for range workers {
			workerWG.Add(1)
			g.Go(func() error {
				defer workerWG.Done()
				zw, err := newChunkEncoder(codec)
				if err != nil {
					return err
				}
				defer func() { _ = zw.Close() }()
				for job := range jobs {
					pop, err := encodeChunkWith(gctx, src, job.part, zw, job.buf)
					if err != nil {
						bufPool <- job.buf
						return err
					}
					select {
					case results <- chunkResult{idx: job.idx, buf: job.buf, pop: pop}:
					case <-gctx.Done():
						bufPool <- job.buf
						return gctx.Err()
					}
				}
				return nil
			})
		}

		go func() {
			workerWG.Wait()
			close(results)
		}()

		// Ordered writer: flushes each chunk in order and returns its buffer
		// immediately for reuse.
		pending := make(map[int]chunkResult, maxInFlightChunks)
		nextIdx := 0
		var writeErr error
		for res := range results {
			if writeErr != nil {
				bufPool <- res.buf
				continue
			}
			pending[res.idx] = res
			for {
				cur, ready := pending[nextIdx]
				if !ready {
					break
				}
				delete(pending, nextIdx)
				data := cur.buf.Bytes()
				binary.LittleEndian.PutUint64(tableBytes[nextIdx*16:nextIdx*16+8], uint64(curOff))
				binary.LittleEndian.PutUint64(tableBytes[nextIdx*16+8:nextIdx*16+16], uint64(len(data)))
				if _, err := out.Write(data); err != nil {
					writeErr = fmt.Errorf("writing compressed chunk %d: %w", nextIdx, err)
					writeCancel()
					bufPool <- cur.buf
					break
				}
				curOff += int64(len(data))
				stats.PopulatedBytes += cur.pop
				nextIdx++
				bufPool <- cur.buf
			}
		}
		waitErr := g.Wait()
		if writeErr != nil {
			if waitErr != nil && errors.Is(waitErr, ErrSourceRead) {
				return nil, stats, errors.Join(writeErr, waitErr)
			}
			return nil, stats, writeErr
		}
		if waitErr != nil {
			return nil, stats, waitErr
		}
		if err := ctx.Err(); err != nil {
			return nil, stats, err
		}
		if nextIdx != numChunks {
			return nil, stats, fmt.Errorf("compressed chunk write incomplete: wrote %d of %d chunks", nextIdx, numChunks)
		}
	}
	stats.CompressedBytes = curOff
	return tableBytes, stats, nil
}

func encodeChunkWith(ctx context.Context, src *os.File, part []dataExtent, zw *zstd.Encoder, out *bytes.Buffer) (int64, error) {
	out.Reset()
	var est int64
	for _, e := range part {
		est += e.end - e.start
	}
	if est > 0 && out.Cap() == 0 {
		prealloc := min(est/3+4096, int64(compressChunkBytes))
		out.Grow(int(prealloc))
	}
	zw.Reset(out)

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
				zw.Reset(nil)
				return 0, err
			}
			n := min(int64(len(buf)), e.end-pos)
			if _, err := src.ReadAt(buf[:n], pos); err != nil {
				zw.Reset(nil)
				return 0, fmt.Errorf("%w: reading extent @%d+%d: %w", ErrSourceRead, pos, n, err)
			}
			if err := emitNonZeroRuns(pos, buf[:n], writeRun); err != nil {
				zw.Reset(nil)
				return 0, fmt.Errorf("compressing extent @%d+%d: %w", pos, n, err)
			}
			pos += n
		}
	}

	binary.LittleEndian.PutUint64(extHdr[0:8], sparseMemEndSentinel)
	if _, err := zw.Write(extHdr[0:8]); err != nil {
		zw.Reset(nil)
		return 0, fmt.Errorf("writing sentinel: %w", err)
	}
	if err := zw.Close(); err != nil {
		zw.Reset(nil)
		return 0, fmt.Errorf("closing compressed chunk: %w", err)
	}
	zw.Reset(nil)
	return pop, nil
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

func parseCompressedHeaderV2(r io.Reader) (codec CompressCodec, totalSize int64, numChunks uint32, tableCRC uint32, err error) {
	var hdr [sparseMemHeaderBytesV2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return CodecNone, 0, 0, 0, fmt.Errorf("reading compressed snapshot header: %w", err)
	}
	if string(hdr[0:8]) != sparseMemMagic {
		return CodecNone, 0, 0, 0, fmt.Errorf("invalid compressed snapshot magic %q", hdr[0:8])
	}
	wantCRC := binary.LittleEndian.Uint32(hdr[28:32])
	gotCRC := crc32.Checksum(hdr[0:sparseMemHeaderBodyBytes], crc32cTable)
	if gotCRC != wantCRC {
		return CodecNone, 0, 0, 0, fmt.Errorf("compressed snapshot header checksum mismatch (got %08x, want %08x)", gotCRC, wantCRC)
	}
	ver := binary.LittleEndian.Uint32(hdr[8:12])
	if ver != sparseMemVersionV2 {
		return CodecNone, 0, 0, 0, fmt.Errorf("unsupported compressed snapshot version %d", ver)
	}
	codec = CompressCodec(hdr[12])
	if codec != CodecZstd && codec != CodecZstdRaw {
		return CodecNone, 0, 0, 0, fmt.Errorf("unsupported compressed snapshot codec %d", codec)
	}
	if hdr[13] != 0 || hdr[14] != 0 || hdr[15] != 0 {
		return CodecNone, 0, 0, 0, fmt.Errorf("non-zero reserved header bytes %x", hdr[13:16])
	}
	rawTotalSize := binary.LittleEndian.Uint64(hdr[16:24])
	if rawTotalSize > uint64(maxCompressedLogicalSize) {
		return CodecNone, 0, 0, 0, fmt.Errorf("logical size %d exceeds maximum %d", rawTotalSize, maxCompressedLogicalSize)
	}
	totalSize = int64(rawTotalSize)
	numChunks = binary.LittleEndian.Uint32(hdr[24:28])
	if numChunks > maxCompressedChunks {
		return CodecNone, 0, 0, 0, fmt.Errorf("excessive compressed chunk count %d", numChunks)
	}
	if numChunks > 0 && totalSize == 0 {
		return CodecNone, 0, 0, 0, fmt.Errorf("compressed snapshot has %d chunks with zero logical size", numChunks)
	}
	tableCRC = binary.LittleEndian.Uint32(hdr[32:36])
	if numChunks == 0 && tableCRC != 0 {
		return CodecNone, 0, 0, 0, fmt.Errorf("non-zero chunk table checksum %08x for zero-chunk snapshot", tableCRC)
	}
	return codec, totalSize, numChunks, tableCRC, nil
}

type chunkEntry struct {
	idx int
	off int64
	len int64
}

func parseHeaderAndChunkTableV2(r io.Reader, fileSize int64) (totalSize int64, entries []chunkEntry, err error) {
	_, totalSize, numChunks, wantTableCRC, err := parseCompressedHeaderV2(r)
	if err != nil {
		return 0, nil, err
	}
	dataStart := int64(sparseMemHeaderBytesV2) + int64(numChunks)*16
	if dataStart > fileSize {
		return 0, nil, fmt.Errorf("compressed snapshot truncated before chunk table end (need %d bytes, file size %d)", dataStart, fileSize)
	}
	entries = make([]chunkEntry, numChunks)
	prevEnd := dataStart
	if numChunks > 0 {
		tableBuf := make([]byte, int(numChunks)*16)
		if _, err := io.ReadFull(r, tableBuf); err != nil {
			return 0, nil, fmt.Errorf("reading chunk table: %w", err)
		}
		if gotTableCRC := crc32.Checksum(tableBuf, crc32cTable); gotTableCRC != wantTableCRC {
			return 0, nil, fmt.Errorf("compressed snapshot chunk table checksum mismatch (got %08x, want %08x)", gotTableCRC, wantTableCRC)
		}
		for i := uint32(0); i < numChunks; i++ {
			off := int(i) * 16
			co := int64(binary.LittleEndian.Uint64(tableBuf[off : off+8]))
			cl := int64(binary.LittleEndian.Uint64(tableBuf[off+8 : off+16]))
			if co != prevEnd || cl <= 0 || co > fileSize || cl > fileSize-co {
				return 0, nil, fmt.Errorf("invalid, gapped, or overlapping chunk %d range [%d, +%d) in file size %d (want offset %d)", i, co, cl, fileSize, prevEnd)
			}
			entries[i] = chunkEntry{idx: int(i), off: co, len: cl}
			prevEnd = co + cl
		}
	}
	if prevEnd != fileSize {
		return 0, nil, fmt.Errorf("compressed snapshot has %d trailing bytes after last chunk (expected size %d, got %d)", fileSize-prevEnd, prevEnd, fileSize)
	}
	return totalSize, entries, nil
}

// ReadCompressedLogicalSize reads and validates the 36-byte header and chunk
// table of a compressed memory snapshot (verifying both CRC-32C checksums) and
// returns its uncompressed logical size in bytes.
func ReadCompressedLogicalSize(srcPath string) (int64, error) {
	f, err := os.OpenFile(srcPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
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
	totalSize, _, err := parseHeaderAndChunkTableV2(f, fi.Size())
	return totalSize, err
}

// DecompressSparseMemory restores a v2 parallel-chunked compressed sparse memory
// file into a true sparse file at dstPath (atomically via temp + rename) using
// bounded parallel workers and lock-free concurrent pwrite (WriteAt). When
// maxLogicalBytes > 0, snapshots whose declared logical size exceeds
// maxLogicalBytes are rejected before writing output.
func DecompressSparseMemory(ctx context.Context, srcPath, dstPath string, maxLogicalBytes int64) (int64, error) {
	release, err := acquireOpSlot(ctx, decompressOpSem)
	if err != nil {
		return 0, fmt.Errorf("waiting for decompression slot: %w", err)
	}
	defer release()
	src, err := os.OpenFile(srcPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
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

	totalSize, entries, err := parseHeaderAndChunkTableV2(src, si.Size())
	if err != nil {
		return 0, err
	}
	if maxLogicalBytes > 0 && totalSize > maxLogicalBytes {
		return 0, fmt.Errorf("compressed snapshot logical size %d exceeds actor limit %d", totalSize, maxLogicalBytes)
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

	if len(entries) > 0 {
		type chunkLogicalRange struct {
			minOff     int64
			maxEnd     int64
			hasExtents bool
		}
		bounds := make([]chunkLogicalRange, len(entries))
		var totalWritten atomic.Int64
		jobs := make(chan chunkEntry)
		workers := min(parallelWorkers, len(entries))
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(workers + 1)
		g.Go(func() error {
			defer close(jobs)
			for _, ce := range entries {
				select {
				case jobs <- ce:
				case <-gctx.Done():
					return gctx.Err()
				}
			}
			return nil
		})
		for range workers {
			g.Go(func() error {
				zr, err := newChunkDecoder()
				if err != nil {
					return err
				}
				defer zr.Close()
				for ce := range jobs {
					minOff, maxEnd, hasExt, err := decodeChunkWith(gctx, src, dst, ce.off, ce.len, totalSize, &totalWritten, zr)
					if err != nil {
						return err
					}
					bounds[ce.idx] = chunkLogicalRange{minOff: minOff, maxEnd: maxEnd, hasExtents: hasExt}
				}
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			return 0, err
		}
		var prevMaxEnd int64
		hasPrev := false
		for i, b := range bounds {
			if !b.hasExtents {
				continue
			}
			if hasPrev && b.minOff < prevMaxEnd {
				return 0, fmt.Errorf("overlapping or out-of-order logical ranges across chunks: chunk %d starts at %d after %d", i, b.minOff, prevMaxEnd)
			}
			prevMaxEnd = b.maxEnd
			hasPrev = true
		}
	}

	if err := ctx.Err(); err != nil {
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

func decodeChunkWith(ctx context.Context, src, dst *os.File, chunkOff, chunkLen, totalSize int64, totalWritten *atomic.Int64, zr *zstd.Decoder) (minOff, maxEnd int64, hasExtent bool, err error) {
	sr := io.NewSectionReader(src, chunkOff, chunkLen)
	br := bufio.NewReaderSize(sr, compressIOBufBytes)
	if err := zr.Reset(br); err != nil {
		return 0, 0, false, fmt.Errorf("resetting zstd decoder: %w", err)
	}
	defer func() { _ = zr.Reset(nil) }()

	copyBufPtr := copyBufPool.Get().(*[]byte)
	copyBuf := *copyBufPtr
	defer copyBufPool.Put(copyBufPtr)

	var offBuf [8]byte
	var lenBuf [8]byte
	for {
		if err := ctx.Err(); err != nil {
			return 0, 0, false, err
		}
		if _, err := io.ReadFull(zr, offBuf[:]); err != nil {
			return 0, 0, false, fmt.Errorf("reading extent offset: %w", err)
		}
		rawOff := binary.LittleEndian.Uint64(offBuf[:])
		if rawOff == sparseMemEndSentinel {
			break
		}
		off := int64(rawOff)
		if _, err := io.ReadFull(zr, lenBuf[:]); err != nil {
			return 0, 0, false, fmt.Errorf("reading extent length: %w", err)
		}
		length := int64(binary.LittleEndian.Uint64(lenBuf[:]))
		if off < 0 || length <= 0 || off > totalSize || length > totalSize-off {
			return 0, 0, false, fmt.Errorf("invalid extent [%d, +%d) for logical size %d", off, length, totalSize)
		}
		if hasExtent && off < maxEnd {
			return 0, 0, false, fmt.Errorf("overlapping or out-of-order extent [%d, +%d) after %d", off, length, maxEnd)
		}
		if !hasExtent {
			minOff = off
		}
		maxEnd = off + length
		hasExtent = true
		if totalWritten.Add(length) > totalSize {
			return 0, 0, false, fmt.Errorf("decompressed bytes exceed logical size %d", totalSize)
		}
		rem := length
		pos := off
		for rem > 0 {
			if err := ctx.Err(); err != nil {
				return 0, 0, false, err
			}
			n := min(int64(len(copyBuf)), rem)
			if _, err := io.ReadFull(zr, copyBuf[:n]); err != nil {
				return 0, 0, false, fmt.Errorf("decompressing extent @%d+%d: %w", pos, n, err)
			}
			if _, err := dst.WriteAt(copyBuf[:n], pos); err != nil {
				return 0, 0, false, fmt.Errorf("writing extent @%d+%d: %w", pos, n, err)
			}
			pos += n
			rem -= n
		}
	}
	// Drain to EOF so zstd verifies the trailing frame checksum and rejects trailing data.
	var trailing [1]byte
	if n, err := zr.Read(trailing[:]); n != 0 || !errors.Is(err, io.EOF) {
		return 0, 0, false, fmt.Errorf("verifying compressed chunk EOF/CRC: n=%d err=%w", n, err)
	}
	return minOff, maxEnd, hasExtent, nil
}
