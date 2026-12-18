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
	"encoding/binary"
	"fmt"
	"os"
	"sort"
	"strings"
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

	chunkFlagCompressed uint32 = 1
)

// RAFSDevice maps one EROFS extra device to its byte range in the flat virtual EROFS image.
type RAFSDevice struct {
	BlobID        string
	BlobIndex     uint32
	CompAlgo      uint32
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

// RAFSImage holds the parsed metadata of one Nydus RAFS v6 image.boot file.
type RAFSImage struct {
	DigestHex string
	ImageRef  string
	RepoHost  string
	RepoPath  string
	BootPath  string
	BootFile  *os.File
	BootSize  uint64
	TotalSize uint64
	Devices   []RAFSDevice
}

// Close releases the underlying image.boot file descriptor.
func (img *RAFSImage) Close() error {
	if img != nil && img.BootFile != nil {
		return img.BootFile.Close()
	}
	return nil
}

// ParseRAFSv6Boot parses a Nydus RAFS v6 EROFS image.boot file on disk.
func ParseRAFSv6Boot(bootPath, digestHex, imageRef, repoHost, repoPath string) (*RAFSImage, error) {
	data, err := os.ReadFile(bootPath)
	if err != nil {
		return nil, fmt.Errorf("reading boot file %q: %w", bootPath, err)
	}
	if len(data) < erofsSuperOffset+256 {
		return nil, fmt.Errorf("boot file %q too small (%d bytes)", bootPath, len(data))
	}

	magic := binary.LittleEndian.Uint32(data[erofsSuperOffset:])
	if magic != erofsSuperMagic {
		return nil, fmt.Errorf("boot file %q: unexpected EROFS magic 0x%08x", bootPath, magic)
	}
	blkszbits := data[erofsSuperOffset+12]
	if blkszbits != 12 {
		return nil, fmt.Errorf("boot file %q: unsupported EROFS blkszbits %d (want 12)", bootPath, blkszbits)
	}
	extraDevices := int(binary.LittleEndian.Uint16(data[erofsSuperOffset+86:]))
	devtSlotOff := int(binary.LittleEndian.Uint16(data[erofsSuperOffset+88:]))
	if extraDevices <= 0 {
		return nil, fmt.Errorf("boot file %q: no extra_devices in EROFS superblock", bootPath)
	}

	// RAFS v6 extended superblock at 0x480.
	blobTableOff := binary.LittleEndian.Uint64(data[rafsV6SBExtOffset+8:])
	blobTableSize := uint64(binary.LittleEndian.Uint32(data[rafsV6SBExtOffset+16:]))
	chunkTableOff := binary.LittleEndian.Uint64(data[rafsV6SBExtOffset+24:])
	chunkTableSize := binary.LittleEndian.Uint64(data[rafsV6SBExtOffset+32:])

	if blobTableOff+blobTableSize > uint64(len(data)) {
		return nil, fmt.Errorf("boot file %q: blob table [%d..%d) out of range %d", bootPath, blobTableOff, blobTableOff+blobTableSize, len(data))
	}
	if chunkTableOff+chunkTableSize > uint64(len(data)) || chunkTableSize%rafsV6ChunkSize != 0 {
		return nil, fmt.Errorf("boot file %q: invalid chunk table off=%d size=%d len=%d", bootPath, chunkTableOff, chunkTableSize, len(data))
	}

	// Parse RAFS v6 blob table entries (256 bytes each).
	numBlobs := int(blobTableSize / rafsV6BlobEntSize)
	type blobMeta struct {
		blobID     string
		compAlgo   uint32
		compSize   uint64
		uncompSize uint64
	}
	blobs := make([]blobMeta, numBlobs)
	blobsByID := make(map[string]int, numBlobs)
	for i := 0; i < numBlobs; i++ {
		off := int(blobTableOff) + i*rafsV6BlobEntSize
		bid := strings.TrimRight(string(data[off:off+64]), "\x00")
		compAlgo := binary.LittleEndian.Uint32(data[off+0x4c:])
		compSize := binary.LittleEndian.Uint64(data[off+0x58:])
		uncompSize := binary.LittleEndian.Uint64(data[off+0x60:])
		blobs[i] = blobMeta{
			blobID:     bid,
			compAlgo:   compAlgo,
			compSize:   compSize,
			uncompSize: uncompSize,
		}
		blobsByID[bid] = i
	}

	// Parse EROFS device table at devtSlotOff * 128.
	devBase := devtSlotOff * erofsDevSlotSize
	if devBase+extraDevices*erofsDevSlotSize > len(data) {
		return nil, fmt.Errorf("boot file %q: device table out of range", bootPath)
	}
	devices := make([]RAFSDevice, extraDevices)
	totalSize := uint64(len(data))
	if rem := totalSize % erofsBlockSize; rem != 0 {
		totalSize += erofsBlockSize - rem
	}
	devByBlobIdx := make(map[uint32]int, extraDevices)
	for i := 0; i < extraDevices; i++ {
		off := devBase + i*erofsDevSlotSize
		tag := strings.TrimRight(string(data[off:off+64]), "\x00")
		blocks := binary.LittleEndian.Uint32(data[off+64:])
		mappedBlk := binary.LittleEndian.Uint32(data[off+68:])
		vStart := uint64(mappedBlk) * erofsBlockSize
		vEnd := vStart + uint64(blocks)*erofsBlockSize
		if vEnd > totalSize {
			totalSize = vEnd
		}
		bidx := i
		if found, ok := blobsByID[tag]; ok {
			bidx = found
		}
		var bm blobMeta
		if bidx < len(blobs) {
			bm = blobs[bidx]
		}
		devices[i] = RAFSDevice{
			BlobID:        tag,
			BlobIndex:     uint32(bidx),
			CompAlgo:      bm.compAlgo,
			CompSize:      bm.compSize,
			UncompSize:    bm.uncompSize,
			MappedBlkAddr: mappedBlk,
			Blocks:        blocks,
			VirtualStart:  vStart,
			VirtualEnd:    vEnd,
		}
		devByBlobIdx[uint32(bidx)] = i
	}

	// Parse 80-byte RAFS v6 chunk table entries.
	numChunks := int(chunkTableSize / rafsV6ChunkSize)
	for i := 0; i < numChunks; i++ {
		off := int(chunkTableOff) + i*rafsV6ChunkSize
		var c RAFSChunk
		copy(c.ChunkID[:], data[off:off+32])
		c.BlobIndex = binary.LittleEndian.Uint32(data[off+32:])
		c.Flags = binary.LittleEndian.Uint32(data[off+36:])
		c.CompSize = binary.LittleEndian.Uint32(data[off+40:])
		c.UncompSize = binary.LittleEndian.Uint32(data[off+44:])
		c.CompOff = binary.LittleEndian.Uint64(data[off+48:])
		c.UncompOff = binary.LittleEndian.Uint64(data[off+56:])
		if c.UncompSize == 0 {
			continue
		}
		devIdx, ok := devByBlobIdx[c.BlobIndex]
		if !ok {
			if int(c.BlobIndex) < len(devices) {
				devIdx = int(c.BlobIndex)
			} else {
				continue
			}
		}
		devices[devIdx].Chunks = append(devices[devIdx].Chunks, c)
	}

	// Sort chunks per device by UncompOff ascending for O(log N) binary search.
	for i := range devices {
		sort.Slice(devices[i].Chunks, func(a, b int) bool {
			return devices[i].Chunks[a].UncompOff < devices[i].Chunks[b].UncompOff
		})
	}
	// Sort devices by VirtualStart ascending.
	sort.Slice(devices, func(a, b int) bool {
		return devices[a].VirtualStart < devices[b].VirtualStart
	})

	f, err := os.Open(bootPath)
	if err != nil {
		return nil, fmt.Errorf("opening boot file %q: %w", bootPath, err)
	}

	return &RAFSImage{
		DigestHex: digestHex,
		ImageRef:  imageRef,
		RepoHost:  repoHost,
		RepoPath:  repoPath,
		BootPath:  bootPath,
		BootFile:  f,
		BootSize:  uint64(len(data)),
		TotalSize: totalSize,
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
