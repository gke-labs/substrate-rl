// Copyright 2026 Google LLC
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
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
)

const (
	erofsSuperOffset  = 1024
	erofsSuperMagic   = 0xe0f5e1e2
	erofsBlockSize    = 4096
	rafsV6SBExtOffset = 1152 // 0x480
	rafsV6ChunkSize   = 80
	rafsV6BlobEntSize = 256
	erofsDevSlotSize  = 128

	// Nydus RAFS compression algorithms (nydus-storage compress::Algorithm).
	compAlgoNone     uint32 = 0
	compAlgoLZ4Block uint32 = 1
	compAlgoGzip     uint32 = 2
	compAlgoZstd     uint32 = 3

	// Nydus RAFS digest algorithms (nydus-utils digest::Algorithm).
	digestAlgoBlake3 uint32 = 0
	digestAlgoSha256 uint32 = 1

	chunkFlagCompressed uint32 = 1

	// maxChunkUncompSize caps the uncompressed size of a single RAFS chunk
	// (standard Nydus chunks are 1 MiB; 16 MiB prevents OOM from untrusted
	// uint32 chunk headers).
	maxChunkUncompSize uint32 = 16 << 20
	// maxChunkCompSize caps the compressed size of a single RAFS chunk.
	maxChunkCompSize uint32 = 32 << 20
)

// isHex64 reports whether s consists of exactly 64 lowercase hexadecimal ASCII characters.
func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// parseSHA256Digest validates "sha256:<64-lowercase-hex>" and returns the 64-char hex part.
func parseSHA256Digest(digest string) (string, bool) {
	if !strings.HasPrefix(digest, "sha256:") {
		return "", false
	}
	hexPart := strings.TrimPrefix(digest, "sha256:")
	if !isHex64(hexPart) {
		return "", false
	}
	return hexPart, true
}

func shortDigest(s string) string {
	if len(s) <= 12 {
		return s
	}
	return s[:12]
}

// verifyChunkDigest verifies plain against expected using the RAFS digest algorithm.
// Unsupported algorithms are rejected.
func verifyChunkDigest(digestAlgo uint32, expected [32]byte, plain []byte) error {
	var got [32]byte
	switch digestAlgo {
	case digestAlgoBlake3:
		got = blake3Sum256(plain)
	case digestAlgoSha256:
		got = sha256.Sum256(plain)
	default:
		return fmt.Errorf("unsupported RAFS digest algorithm %d", digestAlgo)
	}
	if got != expected {
		return fmt.Errorf("chunk digest mismatch (algo=%d)", digestAlgo)
	}
	return nil
}

// RAFSDevice maps one EROFS extra device to its byte range in the flat virtual EROFS image.
type RAFSDevice struct {
	BlobID        string
	BlobIndex     uint32
	CompAlgo      uint32
	DigestAlgo    uint32
	CompSize      uint64
	UncompSize    uint64
	MappedBlkAddr uint32
	Blocks        uint32
	VirtualStart  uint64 // MappedBlkAddr * 4096
	VirtualEnd    uint64 // (MappedBlkAddr + Blocks) * 4096
	Chunks        []RAFSChunk
}

// RAFSChunk describes one 4 KiB-aligned chunk in a RAFS v6 blob.
type RAFSChunk struct {
	ChunkID    [32]byte
	BlobIndex  uint32
	Flags      uint32
	CompSize   uint32
	UncompSize uint32
	CompOff    uint64
	UncompOff  uint64
}

// imageScopeKey returns a deterministic 64-hex key scoping cached image state,
// FUSE filenames, disk boot files, and lease credentials to (host, repoPath, digestHex).
func imageScopeKey(host, repoPath, digestHex string) string {
	if host == "" && repoPath == "" {
		return digestHex
	}
	sum := sha256.Sum256([]byte(host + "\x00" + repoPath + "\x00" + digestHex))
	return hex.EncodeToString(sum[:])
}

// RAFSImage holds the parsed metadata of one Nydus RAFS v6 image.boot file.
type RAFSImage struct {
	CacheKey  string
	DigestHex string
	ImageRef  string
	RepoHost  string
	RepoPath  string
	BootPath  string
	BootFile  *os.File
	BootSize  uint64
	TotalSize uint64
	MetaBytes int64
	Devices   []RAFSDevice

	bootMu sync.RWMutex
	closed bool
}

func (img *RAFSImage) scopeKey() string {
	if img != nil && img.CacheKey != "" {
		return img.CacheKey
	}
	if img != nil {
		return img.DigestHex
	}
	return ""
}

func (img *RAFSImage) fName() string {
	return img.scopeKey() + ".erofs"
}

// ReadBootAt reads metadata bytes from image.boot while synchronized against Close.
func (img *RAFSImage) ReadBootAt(p []byte, off int64) (int, error) {
	if img == nil {
		return 0, os.ErrClosed
	}
	img.bootMu.RLock()
	defer img.bootMu.RUnlock()
	if img.closed || img.BootFile == nil {
		return 0, os.ErrClosed
	}
	return img.BootFile.ReadAt(p, off)
}

// Close releases the underlying image.boot file descriptor safely while
// synchronizing with concurrent FUSE metadata reads.
func (img *RAFSImage) Close() error {
	if img == nil {
		return nil
	}
	img.bootMu.Lock()
	defer img.bootMu.Unlock()
	if img.closed || img.BootFile == nil {
		return nil
	}
	img.closed = true
	return img.BootFile.Close()
}

// ParseRAFSv6Boot parses a Nydus RAFS v6 EROFS image.boot file on disk.
// It reads only the superblock, device table, blob table, and chunk table via
// ReadAt rather than loading the entire image.boot file (which can be 10-60 MiB
// of EROFS inode/dirent metadata) onto the Go heap.
func ParseRAFSv6Boot(bootPath, digestHex, imageRef, repoHost, repoPath string) (*RAFSImage, error) {
	if !isHex64(digestHex) {
		return nil, fmt.Errorf("invalid image digest hex %q", digestHex)
	}
	f, err := os.Open(bootPath)
	if err != nil {
		return nil, fmt.Errorf("opening boot file %q: %w", bootPath, err)
	}
	keepFile := false
	defer func() {
		if !keepFile {
			_ = f.Close()
		}
	}()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat boot file %q: %w", bootPath, err)
	}
	if fi.Size() < 0 {
		return nil, fmt.Errorf("boot file %q has negative size %d", bootPath, fi.Size())
	}
	fileLen := uint64(fi.Size())
	if fileLen < erofsSuperOffset+256 {
		return nil, fmt.Errorf("boot file %q too small (%d bytes)", bootPath, fileLen)
	}

	var sbBuf [256]byte
	if _, err := f.ReadAt(sbBuf[:], erofsSuperOffset); err != nil {
		return nil, fmt.Errorf("reading superblock from %q: %w", bootPath, err)
	}
	magic := binary.LittleEndian.Uint32(sbBuf[0:])
	if magic != erofsSuperMagic {
		return nil, fmt.Errorf("boot file %q: unexpected EROFS magic 0x%08x", bootPath, magic)
	}
	blkszbits := sbBuf[12]
	if blkszbits != 12 {
		return nil, fmt.Errorf("boot file %q: unsupported EROFS blkszbits %d (want 12)", bootPath, blkszbits)
	}
	extraDevices := int(binary.LittleEndian.Uint16(sbBuf[86:]))
	devtSlotOff := int(binary.LittleEndian.Uint16(sbBuf[88:]))
	if extraDevices <= 0 {
		return nil, fmt.Errorf("boot file %q: no extra_devices in EROFS superblock", bootPath)
	}

	// RAFS v6 extended superblock at 0x480 (offset 128 relative to erofsSuperOffset).
	const extRel = rafsV6SBExtOffset - erofsSuperOffset
	blobTableOff := binary.LittleEndian.Uint64(sbBuf[extRel+8:])
	blobTableSize := uint64(binary.LittleEndian.Uint32(sbBuf[extRel+16:]))
	chunkTableOff := binary.LittleEndian.Uint64(sbBuf[extRel+24:])
	chunkTableSize := binary.LittleEndian.Uint64(sbBuf[extRel+32:])

	if blobTableOff > fileLen || blobTableSize > fileLen-blobTableOff || blobTableSize%rafsV6BlobEntSize != 0 {
		return nil, fmt.Errorf("boot file %q: invalid blob table off=%d size=%d len=%d", bootPath, blobTableOff, blobTableSize, fileLen)
	}
	if chunkTableOff > fileLen || chunkTableSize > fileLen-chunkTableOff || chunkTableSize%rafsV6ChunkSize != 0 {
		return nil, fmt.Errorf("boot file %q: invalid chunk table off=%d size=%d len=%d", bootPath, chunkTableOff, chunkTableSize, fileLen)
	}

	// Parse RAFS v6 blob table entries (256 bytes each).
	numBlobs := int(blobTableSize / rafsV6BlobEntSize)
	type blobMeta struct {
		blobID     string
		compAlgo   uint32
		digestAlgo uint32
		compSize   uint64
		uncompSize uint64
	}
	blobTableRaw := make([]byte, blobTableSize)
	if blobTableSize > 0 {
		if _, err := f.ReadAt(blobTableRaw, int64(blobTableOff)); err != nil {
			return nil, fmt.Errorf("reading blob table from %q: %w", bootPath, err)
		}
	}
	blobs := make([]blobMeta, numBlobs)
	blobsByID := make(map[string]int, numBlobs)
	for i := 0; i < numBlobs; i++ {
		off := i * rafsV6BlobEntSize
		bid := strings.TrimRight(string(blobTableRaw[off:off+64]), "\x00")
		if !isHex64(bid) {
			return nil, fmt.Errorf("boot file %q: blob %d has invalid BlobID %q", bootPath, i, bid)
		}
		compAlgo := binary.LittleEndian.Uint32(blobTableRaw[off+0x4c:])
		digestAlgo := binary.LittleEndian.Uint32(blobTableRaw[off+0x50:])
		if digestAlgo != digestAlgoBlake3 && digestAlgo != digestAlgoSha256 {
			return nil, fmt.Errorf("boot file %q: blob %d has unsupported digest algo %d", bootPath, i, digestAlgo)
		}
		compSize := binary.LittleEndian.Uint64(blobTableRaw[off+0x58:])
		uncompSize := binary.LittleEndian.Uint64(blobTableRaw[off+0x60:])
		blobs[i] = blobMeta{
			blobID:     bid,
			compAlgo:   compAlgo,
			digestAlgo: digestAlgo,
			compSize:   compSize,
			uncompSize: uncompSize,
		}
		blobsByID[bid] = i
	}
	blobTableRaw = nil

	// Parse EROFS device table at devtSlotOff * 128.
	devBase := uint64(devtSlotOff) * erofsDevSlotSize
	devTableSize := uint64(extraDevices) * erofsDevSlotSize
	if devBase > fileLen || devTableSize > fileLen-devBase {
		return nil, fmt.Errorf("boot file %q: device table out of range", bootPath)
	}
	devTableRaw := make([]byte, devTableSize)
	if _, err := f.ReadAt(devTableRaw, int64(devBase)); err != nil {
		return nil, fmt.Errorf("reading device table from %q: %w", bootPath, err)
	}
	devices := make([]RAFSDevice, extraDevices)
	totalSize := fileLen
	if rem := totalSize % erofsBlockSize; rem != 0 {
		totalSize += erofsBlockSize - rem
	}
	devByBlobIdx := make(map[uint32]int, extraDevices)
	for i := 0; i < extraDevices; i++ {
		off := i * erofsDevSlotSize
		tag := strings.TrimRight(string(devTableRaw[off:off+64]), "\x00")
		if !isHex64(tag) {
			return nil, fmt.Errorf("boot file %q: device %d has invalid BlobID %q", bootPath, i, tag)
		}
		blocks := binary.LittleEndian.Uint32(devTableRaw[off+64:])
		mappedBlk := binary.LittleEndian.Uint32(devTableRaw[off+68:])
		vStart := uint64(mappedBlk) * erofsBlockSize
		vLen := uint64(blocks) * erofsBlockSize
		if vStart > math.MaxUint64-vLen {
			return nil, fmt.Errorf("boot file %q: device %d virtual range overflow", bootPath, i)
		}
		vEnd := vStart + vLen
		if vEnd > totalSize {
			totalSize = vEnd
		}
		bidx, ok := blobsByID[tag]
		if !ok {
			if i < len(blobs) {
				bidx = i
			} else {
				return nil, fmt.Errorf("boot file %q: device %d blob %q missing from blob table", bootPath, i, tag)
			}
		}
		bm := blobs[bidx]
		devices[i] = RAFSDevice{
			BlobID:        tag,
			BlobIndex:     uint32(bidx),
			CompAlgo:      bm.compAlgo,
			DigestAlgo:    bm.digestAlgo,
			CompSize:      bm.compSize,
			UncompSize:    bm.uncompSize,
			MappedBlkAddr: mappedBlk,
			Blocks:        blocks,
			VirtualStart:  vStart,
			VirtualEnd:    vEnd,
		}
		devByBlobIdx[uint32(bidx)] = i
	}
	devTableRaw = nil

	// Stream 80-byte RAFS v6 chunk table entries in fixed-size batches to avoid
	// allocating the full file or full raw chunk table on the heap.
	numChunks := int(chunkTableSize / rafsV6ChunkSize)
	const chunkBatchEntries = 1024
	chunkBuf := make([]byte, chunkBatchEntries*rafsV6ChunkSize)
	for base := 0; base < numChunks; base += chunkBatchEntries {
		batch := min(chunkBatchEntries, numChunks-base)
		nBytes := batch * rafsV6ChunkSize
		if _, err := io.ReadFull(io.NewSectionReader(f, int64(chunkTableOff)+int64(base)*rafsV6ChunkSize, int64(nBytes)), chunkBuf[:nBytes]); err != nil {
			return nil, fmt.Errorf("reading chunk table from %q: %w", bootPath, err)
		}
		for j := 0; j < batch; j++ {
			i := base + j
			off := j * rafsV6ChunkSize
			var c RAFSChunk
			copy(c.ChunkID[:], chunkBuf[off:off+32])
			c.BlobIndex = binary.LittleEndian.Uint32(chunkBuf[off+32:])
			c.Flags = binary.LittleEndian.Uint32(chunkBuf[off+36:])
			c.CompSize = binary.LittleEndian.Uint32(chunkBuf[off+40:])
			c.UncompSize = binary.LittleEndian.Uint32(chunkBuf[off+44:])
			c.CompOff = binary.LittleEndian.Uint64(chunkBuf[off+48:])
			c.UncompOff = binary.LittleEndian.Uint64(chunkBuf[off+56:])
			if c.UncompSize == 0 {
				continue
			}
			if c.UncompSize > maxChunkUncompSize {
				return nil, fmt.Errorf("boot file %q: chunk %d uncomp size %d exceeds max %d", bootPath, i, c.UncompSize, maxChunkUncompSize)
			}
			if c.CompSize == 0 || c.CompSize > maxChunkCompSize {
				return nil, fmt.Errorf("boot file %q: chunk %d comp size %d out of bounds", bootPath, i, c.CompSize)
			}
			if c.UncompOff > math.MaxUint64-uint64(c.UncompSize) {
				return nil, fmt.Errorf("boot file %q: chunk %d uncomp offset overflow", bootPath, i)
			}
			devIdx, ok := devByBlobIdx[c.BlobIndex]
			if !ok {
				if int(c.BlobIndex) < len(devices) {
					devIdx = int(c.BlobIndex)
				} else {
					return nil, fmt.Errorf("boot file %q: chunk %d references unknown blob index %d", bootPath, i, c.BlobIndex)
				}
			}
			dev := &devices[devIdx]
			if dev.CompSize == 0 || c.CompOff > dev.CompSize || uint64(c.CompSize) > dev.CompSize-c.CompOff {
				return nil, fmt.Errorf("boot file %q: chunk %d compressed range [%d+%d) out of blob %s size %d",
					bootPath, i, c.CompOff, c.CompSize, shortDigest(dev.BlobID), dev.CompSize)
			}
			dev.Chunks = append(dev.Chunks, c)
		}
	}

	// Sort and copy chunks per device when cap exceeds len so append over-allocation
	// backing arrays can be reclaimed by GC.
	var metaBytes int64
	for i := range devices {
		if cap(devices[i].Chunks) > len(devices[i].Chunks) {
			devices[i].Chunks = slices.Clone(devices[i].Chunks)
		}
		sort.Slice(devices[i].Chunks, func(a, b int) bool {
			return devices[i].Chunks[a].UncompOff < devices[i].Chunks[b].UncompOff
		})
		metaBytes += int64(len(devices[i].Chunks))*64 + 128
	}
	// Sort devices by VirtualStart ascending.
	sort.Slice(devices, func(a, b int) bool {
		return devices[a].VirtualStart < devices[b].VirtualStart
	})

	keepFile = true
	return &RAFSImage{
		CacheKey:  imageScopeKey(repoHost, repoPath, digestHex),
		DigestHex: digestHex,
		ImageRef:  imageRef,
		RepoHost:  repoHost,
		RepoPath:  repoPath,
		BootPath:  bootPath,
		BootFile:  f,
		BootSize:  fileLen,
		TotalSize: totalSize,
		MetaBytes: metaBytes,
		Devices:   devices,
	}, nil
}

// FindOverlappingChunks returns the slice of chunks in d whose uncompressed range
// [UncompOff, UncompOff+UncompSize) overlaps [reqStart, reqEnd).
func (d *RAFSDevice) FindOverlappingChunks(reqStart, reqEnd uint64) []RAFSChunk {
	chunks := d.Chunks
	if len(chunks) == 0 || reqEnd <= reqStart {
		return nil
	}
	// Find first chunk with UncompOff + UncompSize > reqStart.
	// Since chunks are non-overlapping and sorted by UncompOff, binary search for
	// the first chunk with UncompOff >= reqStart, then step back by 1 if needed.
	idx := sort.Search(len(chunks), func(i int) bool {
		return chunks[i].UncompOff >= reqStart
	})
	if idx > 0 && chunks[idx-1].UncompOff+uint64(chunks[idx-1].UncompSize) > reqStart {
		idx--
	}
	end := idx
	for end < len(chunks) && chunks[end].UncompOff < reqEnd {
		end++
	}
	return chunks[idx:end]
}
