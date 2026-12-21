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
	"encoding/binary"
	"fmt"
	"os"
)

const (
	ext4BlockSize          = 4096
	ext4BlocksPerGroup     = 32768
	ext4InodeSize          = 256
	ext4ExtraIsize         = 32
	ext4FirstNonResIno     = 11
	ext4RootIno            = 2
	ext4LostFoundIno       = 11
	ext4SuperMagic         = 0xEF53
	ext4ExtentMagic        = 0xF30A
	ext4ExtentsFlag        = 0x80000
	ext4CompatExtAttr      = 0x0008
	ext4CompatSparseSuper2 = 0x0200
	ext4IncompatFiletyp    = 0x0002
	ext4IncompatExtents    = 0x0040
	ext4ROCompatSparse     = 0x0001
	ext4ROCompatLarge      = 0x0002
	ext4ROCompatGdtCsum    = 0x0010
	ext4ROCompatDirNlnk    = 0x0020
	ext4ROCompatExIsize    = 0x0040
	ext4BGInodeUninit      = 0x0001
	ext4BGBlockUninit      = 0x0002
	ext4BGInodeZeroed      = 0x0004
)

var ext4FixedUUIDBytes = [16]byte{
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x40, 0x00,
	0x80, 0x00, 0x00, 0x00, 0x00, 0x00, 0xab, 0xcd,
}

type ext4Layout struct {
	totalBlocks      uint32
	blocksPerGroup   uint32
	inodesPerGroup   uint32
	inodeTableBlocks uint32
	numGroups        uint32
	gdtBlocks        uint32
	freeBlocks       uint32
	freeInodes       uint32
	rootDataBlock    uint32
	lostDataBlock    uint32
}

// formatSparseExt4 creates an empty journal-less ext4 filesystem image in pure Go
// without shelling out to mkfs.ext4, keeping untouched blocks as sparse holes.
func formatSparseExt4(path string, sizeBytes int64) error {
	layout, err := computeExt4Layout(sizeBytes)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Truncate(int64(layout.totalBlocks) * ext4BlockSize); err != nil {
		return err
	}

	gdt := make([]byte, int(layout.gdtBlocks)*ext4BlockSize)
	freeBlocks, err := writeExt4Groups(f, &layout, gdt)
	if err != nil {
		return err
	}
	layout.freeBlocks = freeBlocks
	layout.freeInodes = layout.numGroups*layout.inodesPerGroup - ext4LostFoundIno

	if err := writeExt4RootAndLostFound(f, &layout); err != nil {
		return err
	}
	if err := writeExt4Superblocks(f, &layout, gdt); err != nil {
		return err
	}
	return f.Close()
}

func writeExt4Groups(f *os.File, layout *ext4Layout, gdt []byte) (uint32, error) {
	var freeBlocks uint32
	for g := uint32(0); g < layout.numGroups; g++ {
		fb, err := writeExt4Group(f, layout, gdt, g)
		if err != nil {
			return 0, err
		}
		freeBlocks += fb
	}
	return freeBlocks, nil
}

func writeExt4Superblocks(f *os.File, layout *ext4Layout, gdt []byte) error {
	sb := buildExt4Superblock(layout)
	for g := uint32(0); g < layout.numGroups; g++ {
		if !ext4GroupHasSuper(g) {
			continue
		}
		sbOff := int64(g*layout.blocksPerGroup) * ext4BlockSize
		if g == 0 {
			sbOff = 1024
		}
		if _, err := f.WriteAt(sb, sbOff); err != nil {
			return err
		}
		gdtOff := int64(g*layout.blocksPerGroup+1) * ext4BlockSize
		if _, err := f.WriteAt(gdt, gdtOff); err != nil {
			return err
		}
	}
	return nil
}

func computeExt4Layout(sizeBytes int64) (ext4Layout, error) {
	totalBlocks64 := sizeBytes / ext4BlockSize
	const maxTotalBlocks = 0xFFFFFFFF - (ext4BlocksPerGroup - 1)
	if totalBlocks64 < 512 || totalBlocks64 > maxTotalBlocks {
		return ext4Layout{}, fmt.Errorf("ext4 size %d out of supported range", sizeBytes)
	}
	totalBlocks := uint32(totalBlocks64)
	bpg := uint32(ext4BlocksPerGroup)
	numGroups := uint32((totalBlocks64 + ext4BlocksPerGroup - 1) / ext4BlocksPerGroup)
	gdtBlocks := ext4GDTBlocks(numGroups)
	inodesPerGroup, inodeTableBlocks := ext4InodesPerGroup(min(totalBlocks, bpg))

	// Drop a trailing runt group that cannot hold its metadata plus a small data margin.
	if numGroups > 1 {
		last := numGroups - 1
		lastBlocks := totalBlocks - last*bpg
		if lastBlocks <= ext4GroupMetaBlocks(last, gdtBlocks, inodeTableBlocks)+16 {
			numGroups--
			totalBlocks = numGroups * bpg
			gdtBlocks = ext4GDTBlocks(numGroups)
		}
	}

	if ext4GroupMetaBlocks(0, gdtBlocks, inodeTableBlocks)+2 >= min(totalBlocks, bpg) {
		return ext4Layout{}, fmt.Errorf("ext4 size %d too small for metadata", sizeBytes)
	}
	return ext4Layout{
		totalBlocks:      totalBlocks,
		blocksPerGroup:   bpg,
		inodesPerGroup:   inodesPerGroup,
		inodeTableBlocks: inodeTableBlocks,
		numGroups:        numGroups,
		gdtBlocks:        gdtBlocks,
	}, nil
}

func ext4GDTBlocks(numGroups uint32) uint32 {
	return (numGroups*32 + ext4BlockSize - 1) / ext4BlockSize
}

func ext4InodesPerGroup(groupBlocks uint32) (inodesPerGroup, inodeTableBlocks uint32) {
	inodesPerGroup = 8192
	maxInodeBlocks := max(groupBlocks/4, 8)
	if maxInodes := maxInodeBlocks * (ext4BlockSize / ext4InodeSize); maxInodes < inodesPerGroup {
		inodesPerGroup = maxInodes &^ 7
	}
	inodesPerGroup = max(inodesPerGroup, 128)
	inodeTableBlocks = (inodesPerGroup*ext4InodeSize + ext4BlockSize - 1) / ext4BlockSize
	return inodesPerGroup, inodeTableBlocks
}

func ext4GroupMetaBlocks(g, gdtBlocks, inodeTableBlocks uint32) uint32 {
	meta := uint32(2) + inodeTableBlocks
	if ext4GroupHasSuper(g) {
		meta += 1 + gdtBlocks
	}
	return meta
}

func writeExt4Group(f *os.File, layout *ext4Layout, gdt []byte, g uint32) (uint32, error) {
	groupStart := g * layout.blocksPerGroup
	groupBlocks := layout.blocksPerGroup
	if g == layout.numGroups-1 {
		groupBlocks = layout.totalBlocks - groupStart
	}

	cur := groupStart
	if ext4GroupHasSuper(g) {
		cur += 1 + layout.gdtBlocks
	}
	blockBitmapBlk := cur
	inodeBitmapBlk := cur + 1
	inodeTableBlk := cur + 2
	firstFreeBlk := inodeTableBlk + layout.inodeTableBlocks

	usedData := uint32(0)
	if g == 0 {
		layout.rootDataBlock = firstFreeBlk
		layout.lostDataBlock = firstFreeBlk + 1
		usedData = 2
	}
	usedBlocks := (firstFreeBlk - groupStart) + usedData
	freeBlocks := groupBlocks - usedBlocks

	freeInodes := layout.inodesPerGroup
	usedDirs := uint16(0)
	bgFlags := uint16(ext4BGInodeUninit | ext4BGBlockUninit | ext4BGInodeZeroed)
	itableUnused := layout.inodesPerGroup

	// Only group 0 holds initialized metadata (root and lost+found), and
	// ext4/e2fsck requires the final group's block bitmap to be initialized
	// (so tail padding beyond totalBlocks is materialized). All intermediate
	// groups stay UNINIT via GDT_CSUM so large node-sized sparse disks avoid
	// scattering thousands of 4 KiB bitmap extents across the file.
	initBlockBitmap := g == 0 || g == layout.numGroups-1
	if initBlockBitmap {
		bmap := make([]byte, ext4BlockSize)
		setBitmapRange(bmap, 0, usedBlocks)
		setBitmapRange(bmap, groupBlocks, ext4BlockSize*8)
		if _, err := f.WriteAt(bmap, int64(blockBitmapBlk)*ext4BlockSize); err != nil {
			return 0, err
		}
		bgFlags &^= ext4BGBlockUninit
	}
	if g == 0 {
		imap := make([]byte, ext4BlockSize)
		setBitmapRange(imap, 0, ext4LostFoundIno)
		freeInodes -= ext4LostFoundIno
		usedDirs = 2
		setBitmapRange(imap, layout.inodesPerGroup, ext4BlockSize*8)
		if _, err := f.WriteAt(imap, int64(inodeBitmapBlk)*ext4BlockSize); err != nil {
			return 0, err
		}
		bgFlags &^= ext4BGInodeUninit
		itableUnused = layout.inodesPerGroup - ext4LostFoundIno
	}

	desc := gdt[g*32 : (g+1)*32]
	binary.LittleEndian.PutUint32(desc[0:4], blockBitmapBlk)
	binary.LittleEndian.PutUint32(desc[4:8], inodeBitmapBlk)
	binary.LittleEndian.PutUint32(desc[8:12], inodeTableBlk)
	binary.LittleEndian.PutUint16(desc[12:14], uint16(freeBlocks))
	binary.LittleEndian.PutUint16(desc[14:16], uint16(freeInodes))
	binary.LittleEndian.PutUint16(desc[16:18], usedDirs)
	binary.LittleEndian.PutUint16(desc[18:20], bgFlags)
	binary.LittleEndian.PutUint16(desc[28:30], uint16(itableUnused))
	binary.LittleEndian.PutUint16(desc[30:32], ext4GroupDescChecksum(ext4FixedUUIDBytes[:], g, desc[:30]))
	return freeBlocks, nil
}

func writeExt4RootAndLostFound(f *os.File, layout *ext4Layout) error {
	inodeTableBlk := uint32(1) + layout.gdtBlocks + 2
	inodeTableOff := int64(inodeTableBlk) * ext4BlockSize

	// FORK-ONLY(substrate-rl): mode 1777, so a container that runs as
	// non-root can write a durable-dir volume, and can't remove files of
	// another uid.
	rootInode := buildExt4DirInode(0o1777, 3, layout.rootDataBlock)
	if _, err := f.WriteAt(rootInode, inodeTableOff+int64(ext4RootIno-1)*ext4InodeSize); err != nil {
		return err
	}
	lostInode := buildExt4DirInode(0o700, 2, layout.lostDataBlock)
	if _, err := f.WriteAt(lostInode, inodeTableOff+int64(ext4LostFoundIno-1)*ext4InodeSize); err != nil {
		return err
	}

	rootDir := make([]byte, ext4BlockSize)
	off := putDirEntry(rootDir, 0, ext4RootIno, ".", 2, false)
	off += putDirEntry(rootDir, off, ext4RootIno, "..", 2, false)
	putDirEntry(rootDir, off, ext4LostFoundIno, "lost+found", 2, true)
	if _, err := f.WriteAt(rootDir, int64(layout.rootDataBlock)*ext4BlockSize); err != nil {
		return err
	}

	lostDir := make([]byte, ext4BlockSize)
	off = putDirEntry(lostDir, 0, ext4LostFoundIno, ".", 2, false)
	putDirEntry(lostDir, off, ext4RootIno, "..", 2, true)
	_, err := f.WriteAt(lostDir, int64(layout.lostDataBlock)*ext4BlockSize)
	return err
}

func buildExt4DirInode(perm uint16, links uint16, dataBlock uint32) []byte {
	ino := make([]byte, ext4InodeSize)
	binary.LittleEndian.PutUint16(ino[0:2], 0x4000|perm)
	binary.LittleEndian.PutUint32(ino[4:8], ext4BlockSize)
	binary.LittleEndian.PutUint16(ino[26:28], links)
	binary.LittleEndian.PutUint32(ino[28:32], ext4BlockSize/512)
	binary.LittleEndian.PutUint32(ino[32:36], ext4ExtentsFlag)
	// Extent tree header + single leaf extent at i_block (offset 40).
	binary.LittleEndian.PutUint16(ino[40:42], ext4ExtentMagic)
	binary.LittleEndian.PutUint16(ino[42:44], 1)
	binary.LittleEndian.PutUint16(ino[44:46], 4)
	binary.LittleEndian.PutUint16(ino[46:48], 0)
	binary.LittleEndian.PutUint32(ino[52:56], 0)
	binary.LittleEndian.PutUint16(ino[56:58], 1)
	binary.LittleEndian.PutUint16(ino[58:60], 0)
	binary.LittleEndian.PutUint32(ino[60:64], dataBlock)
	binary.LittleEndian.PutUint16(ino[128:130], ext4ExtraIsize)
	return ino
}

func putDirEntry(blk []byte, off int, ino uint32, name string, fileType byte, last bool) int {
	recLen := (8 + len(name) + 3) &^ 3
	if last {
		recLen = len(blk) - off
	}
	binary.LittleEndian.PutUint32(blk[off:off+4], ino)
	binary.LittleEndian.PutUint16(blk[off+4:off+6], uint16(recLen))
	blk[off+6] = byte(len(name))
	blk[off+7] = fileType
	copy(blk[off+8:], name)
	return recLen
}

func buildExt4Superblock(layout *ext4Layout) []byte {
	sb := make([]byte, 1024)
	totalInodes := layout.numGroups * layout.inodesPerGroup
	binary.LittleEndian.PutUint32(sb[0:4], totalInodes)
	binary.LittleEndian.PutUint32(sb[4:8], layout.totalBlocks)
	binary.LittleEndian.PutUint32(sb[12:16], layout.freeBlocks)
	binary.LittleEndian.PutUint32(sb[16:20], layout.freeInodes)
	binary.LittleEndian.PutUint32(sb[20:24], 0) // s_first_data_block = 0 for 4 KiB blocks
	binary.LittleEndian.PutUint32(sb[24:28], 2) // s_log_block_size (1024 << 2 = 4096)
	binary.LittleEndian.PutUint32(sb[28:32], 2) // s_log_cluster_size
	binary.LittleEndian.PutUint32(sb[32:36], layout.blocksPerGroup)
	binary.LittleEndian.PutUint32(sb[36:40], layout.blocksPerGroup)
	binary.LittleEndian.PutUint32(sb[40:44], layout.inodesPerGroup)
	binary.LittleEndian.PutUint16(sb[54:56], 0xFFFF) // s_max_mnt_count
	binary.LittleEndian.PutUint16(sb[56:58], ext4SuperMagic)
	binary.LittleEndian.PutUint16(sb[58:60], 1) // EXT2_VALID_FS
	binary.LittleEndian.PutUint16(sb[60:62], 1) // EXT2_ERRORS_CONTINUE
	binary.LittleEndian.PutUint32(sb[76:80], 1) // EXT2_DYNAMIC_REV
	binary.LittleEndian.PutUint32(sb[84:88], ext4FirstNonResIno)
	binary.LittleEndian.PutUint16(sb[88:90], ext4InodeSize)
	binary.LittleEndian.PutUint32(sb[92:96], ext4CompatExtAttr|ext4CompatSparseSuper2)
	binary.LittleEndian.PutUint32(sb[96:100], ext4IncompatFiletyp|ext4IncompatExtents)
	binary.LittleEndian.PutUint32(sb[100:104], ext4ROCompatSparse|ext4ROCompatLarge|ext4ROCompatGdtCsum|ext4ROCompatDirNlnk|ext4ROCompatExIsize)
	copy(sb[104:120], ext4FixedUUIDBytes[:])
	binary.LittleEndian.PutUint16(sb[348:350], ext4ExtraIsize) // s_min_extra_isize
	binary.LittleEndian.PutUint16(sb[350:352], ext4ExtraIsize) // s_want_extra_isize
	return sb
}

func ext4GroupHasSuper(g uint32) bool {
	// With SPARSE_SUPER2 and s_backup_bgs={0, 0}, only group 0 carries a
	// superblock and group descriptor table.
	return g == 0
}

func ext4GroupDescChecksum(uuid []byte, group uint32, descPrefix []byte) uint16 {
	var gbuf [4]byte
	binary.LittleEndian.PutUint32(gbuf[:], group)
	crc := ext4CRC16(0xFFFF, uuid)
	crc = ext4CRC16(crc, gbuf[:])
	return ext4CRC16(crc, descPrefix)
}

func ext4CRC16(crc uint16, data []byte) uint16 {
	for _, b := range data {
		crc ^= uint16(b)
		for range 8 {
			if crc&1 != 0 {
				crc = (crc >> 1) ^ 0xA001
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}

func setBitmapRange(bmap []byte, start, end uint32) {
	for i := start; i < end; i++ {
		bmap[i/8] |= 1 << (i % 8)
	}
}
