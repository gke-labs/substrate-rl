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

package imagecache

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"io/fs"
	"strings"
)

type erofsImage struct {
	r       io.ReaderAt
	sb      erofsSuperBlock
	devices []erofsDeviceSlot
}

type erofsReadInode struct {
	nid         uint64
	mode        uint16
	uid         uint32
	gid         uint32
	nlink       uint32
	size        uint64
	mtime       uint64
	mtimeNs     uint32
	rdev        uint32
	layout      uint8
	startBlk    uint32
	chunkFormat uint16
	chunkBits   uint8
	xattrs      map[string][]byte
	inlineOff   int64
	chunkOff    int64
}

type erofsReadEntry struct {
	path    string
	inode   erofsReadInode
	symlink string
}

func openEROFS(r io.ReaderAt) (*erofsImage, error) {
	var raw [erofsSuperSize]byte
	if _, err := r.ReadAt(raw[:], erofsSuperOffset); err != nil {
		return nil, fmt.Errorf("reading erofs superblock: %w", err)
	}
	var sb erofsSuperBlock
	if err := binary.Read(bytes.NewReader(raw[:]), binary.LittleEndian, &sb); err != nil {
		return nil, fmt.Errorf("decoding erofs superblock: %w", err)
	}
	if sb.Magic != erofsMagic {
		return nil, fmt.Errorf("invalid erofs magic: %#x", sb.Magic)
	}
	if sb.BlkSizeBits != erofsBlkSizeBits {
		return nil, fmt.Errorf("unsupported erofs blkszbits %d", sb.BlkSizeBits)
	}
	devices, err := readEROFSDevices(r, sb)
	if err != nil {
		return nil, err
	}
	return &erofsImage{r: r, sb: sb, devices: devices}, nil
}

func readEROFSDevices(r io.ReaderAt, sb erofsSuperBlock) ([]erofsDeviceSlot, error) {
	if sb.FeatureIncompat&erofsFeatureIncompatDeviceTable == 0 || sb.ExtraDevices == 0 {
		return nil, nil
	}
	devices := make([]erofsDeviceSlot, sb.ExtraDevices)
	off := int64(sb.DevtSlotOff) * erofsDevtSlotSize
	var slotRaw [erofsDevtSlotSize]byte
	for i := range devices {
		if _, err := r.ReadAt(slotRaw[:], off+int64(i)*erofsDevtSlotSize); err != nil {
			return nil, fmt.Errorf("reading erofs device slot %d: %w", i, err)
		}
		if err := binary.Read(bytes.NewReader(slotRaw[:]), binary.LittleEndian, &devices[i]); err != nil {
			return nil, fmt.Errorf("decoding erofs device slot %d: %w", i, err)
		}
	}
	return devices, nil
}

func (img *erofsImage) iloc(nid uint64) int64 {
	return int64(img.sb.MetaBlkAddr)*erofsBlockSize + int64(nid)*erofsInodeCompactSize
}

func (img *erofsImage) readInode(nid uint64) (erofsReadInode, error) {
	pos := img.iloc(nid)
	var hdr [erofsInodeExtendedSize]byte
	if _, err := img.r.ReadAt(hdr[:erofsInodeCompactSize], pos); err != nil {
		return erofsReadInode{}, fmt.Errorf("reading inode %d: %w", nid, err)
	}
	ifmt := binary.LittleEndian.Uint16(hdr[0:2])
	extended := ifmt&1 != 0
	layout := uint8((ifmt >> 1) & 0x7)

	in, inodeSize, xattrICount, inodeData, err := img.decodeInodeCore(pos, nid, layout, extended, &hdr)
	if err != nil {
		return erofsReadInode{}, err
	}
	assignInodeData(&in, layout, inodeData)

	xattrSize := int64(erofsXattrIbodySize(xattrICount))
	if xattrSize > 0 {
		xattrs, err := img.readXattrs(pos+inodeSize, int(xattrSize))
		if err != nil {
			return erofsReadInode{}, err
		}
		in.xattrs = xattrs
	}
	in.inlineOff = pos + inodeSize + xattrSize
	if layout == erofsLayoutChunkBased {
		in.chunkOff = int64(alignUp(int(in.inlineOff), erofsChunkIndexSize))
	}
	return in, nil
}

func (img *erofsImage) decodeInodeCore(pos int64, nid uint64, layout uint8, extended bool, hdr *[erofsInodeExtendedSize]byte) (erofsReadInode, int64, uint16, uint32, error) {
	in := erofsReadInode{nid: nid, layout: layout}
	if !extended {
		xattrICount := binary.LittleEndian.Uint16(hdr[2:4])
		in.mode = binary.LittleEndian.Uint16(hdr[4:6])
		in.nlink = uint32(binary.LittleEndian.Uint16(hdr[6:8]))
		in.size = uint64(binary.LittleEndian.Uint32(hdr[8:12]))
		in.mtime = img.sb.Epoch + uint64(binary.LittleEndian.Uint32(hdr[12:16]))
		in.mtimeNs = img.sb.FixedNsec
		inodeData := binary.LittleEndian.Uint32(hdr[16:20])
		in.uid = uint32(binary.LittleEndian.Uint16(hdr[24:26]))
		in.gid = uint32(binary.LittleEndian.Uint16(hdr[26:28]))
		return in, erofsInodeCompactSize, xattrICount, inodeData, nil
	}
	if _, err := img.r.ReadAt(hdr[:erofsInodeExtendedSize], pos); err != nil {
		return erofsReadInode{}, 0, 0, 0, fmt.Errorf("reading extended inode %d: %w", nid, err)
	}
	xattrICount := binary.LittleEndian.Uint16(hdr[2:4])
	in.mode = binary.LittleEndian.Uint16(hdr[4:6])
	in.size = binary.LittleEndian.Uint64(hdr[8:16])
	inodeData := binary.LittleEndian.Uint32(hdr[16:20])
	in.uid = binary.LittleEndian.Uint32(hdr[24:28])
	in.gid = binary.LittleEndian.Uint32(hdr[28:32])
	in.mtime = binary.LittleEndian.Uint64(hdr[32:40])
	in.mtimeNs = binary.LittleEndian.Uint32(hdr[40:44])
	in.nlink = binary.LittleEndian.Uint32(hdr[44:48])
	return in, erofsInodeExtendedSize, xattrICount, inodeData, nil
}

func assignInodeData(in *erofsReadInode, layout uint8, inodeData uint32) {
	switch in.mode & erofsStatTypeMask {
	case erofsStatTypeChr, erofsStatTypeBlk:
		in.rdev = inodeData
	case erofsStatTypeReg:
		if layout == erofsLayoutChunkBased {
			in.chunkFormat = uint16(inodeData & 0xFFFF)
			in.chunkBits = uint8(inodeData & erofsChunkFormatBitsMask)
		} else {
			in.startBlk = inodeData
		}
	default:
		in.startBlk = inodeData
	}
}

func (img *erofsImage) readXattrs(off int64, size int) (map[string][]byte, error) {
	if size <= erofsXattrHeaderSize {
		return nil, fmt.Errorf("invalid xattr ibody size %d", size)
	}
	buf := make([]byte, size)
	if _, err := img.r.ReadAt(buf, off); err != nil {
		return nil, fmt.Errorf("reading xattrs: %w", err)
	}
	pos := erofsXattrHeaderSize + int(buf[4])*4
	out := make(map[string][]byte)
	for pos+erofsXattrEntrySize <= size {
		nameLen := int(buf[pos])
		nameIdx := buf[pos+1]
		valLen := int(binary.LittleEndian.Uint16(buf[pos+2 : pos+4]))
		pos += erofsXattrEntrySize
		if pos+nameLen+valLen > size {
			return nil, fmt.Errorf("truncated xattr entry")
		}
		suffix := string(buf[pos : pos+nameLen])
		pos += nameLen
		val := make([]byte, valLen)
		copy(val, buf[pos:pos+valLen])
		pos = alignUp(pos+valLen, 4)
		out[erofsXattrJoin(nameIdx, suffix)] = val
	}
	return out, nil
}

func (img *erofsImage) readInodeBytes(in erofsReadInode) ([]byte, error) {
	if in.size == 0 {
		return nil, nil
	}
	switch in.layout {
	case erofsLayoutFlatPlain:
		out := make([]byte, in.size)
		if _, err := img.r.ReadAt(out, int64(in.startBlk)*erofsBlockSize); err != nil {
			return nil, fmt.Errorf("reading flat-plain inode %d: %w", in.nid, err)
		}
		return out, nil
	case erofsLayoutFlatInline:
		return img.readFlatInlineBytes(in)
	case erofsLayoutChunkBased:
		return img.readChunkBasedBytes(in)
	default:
		return nil, fmt.Errorf("unsupported erofs layout %d on inode %d", in.layout, in.nid)
	}
}

func (img *erofsImage) readFlatInlineBytes(in erofsReadInode) ([]byte, error) {
	out := make([]byte, in.size)
	fullBytes := (in.size / erofsBlockSize) * erofsBlockSize
	if fullBytes > 0 {
		if _, err := img.r.ReadAt(out[:fullBytes], int64(in.startBlk)*erofsBlockSize); err != nil {
			return nil, fmt.Errorf("reading flat-inline blocks inode %d: %w", in.nid, err)
		}
	}
	if fullBytes < in.size {
		if _, err := img.r.ReadAt(out[fullBytes:], in.inlineOff); err != nil {
			return nil, fmt.Errorf("reading flat-inline tail inode %d: %w", in.nid, err)
		}
	}
	return out, nil
}

func (img *erofsImage) readChunkBasedBytes(in erofsReadInode) ([]byte, error) {
	if in.chunkFormat&uint16(erofsChunkFormatIndexes) == 0 {
		return nil, fmt.Errorf("unsupported block-map chunk format on inode %d", in.nid)
	}
	if in.chunkBits > erofsMaxChunkBits {
		return nil, fmt.Errorf("chunkBits %d exceeds max %d on inode %d", in.chunkBits, erofsMaxChunkBits, in.nid)
	}
	chunkBytes := uint64(erofsBlockSize) << in.chunkBits
	nchunks := int((in.size + chunkBytes - 1) / chunkBytes)
	idxBuf := make([]byte, nchunks*erofsChunkIndexSize)
	if _, err := img.r.ReadAt(idxBuf, in.chunkOff); err != nil {
		return nil, fmt.Errorf("reading chunk indexes inode %d: %w", in.nid, err)
	}
	out := make([]byte, in.size)
	for i := 0; i < nchunks; i++ {
		if err := img.readOneChunk(in, idxBuf[i*erofsChunkIndexSize:], uint64(i)*chunkBytes, chunkBytes, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (img *erofsImage) readOneChunk(in erofsReadInode, idx []byte, dstOff, chunkBytes uint64, out []byte) error {
	devID := binary.LittleEndian.Uint16(idx[2:4])
	startBlk := binary.LittleEndian.Uint32(idx[4:8])
	if startBlk == erofsNullAddr {
		return nil
	}
	physBlk, err := img.resolveFlatdevBlock(devID, startBlk)
	if err != nil {
		return err
	}
	n := min(chunkBytes, in.size-dstOff)
	if _, err := img.r.ReadAt(out[dstOff:dstOff+n], int64(physBlk)*erofsBlockSize); err != nil {
		return fmt.Errorf("reading chunk (dev=%d blk=%d) inode %d: %w", devID, physBlk, in.nid, err)
	}
	return nil
}

func (img *erofsImage) resolveFlatdevBlock(devID uint16, startBlk uint32) (uint64, error) {
	physBlk := uint64(startBlk)
	if devID == 0 {
		return physBlk, nil
	}
	if int(devID) > len(img.devices) {
		return 0, fmt.Errorf("chunk device_id %d exceeds extra_devices %d", devID, len(img.devices))
	}
	return physBlk + uint64(img.devices[devID-1].UniAddrLo), nil
}

func (img *erofsImage) readDir(in erofsReadInode) ([]erofsDirentItem, error) {
	raw, err := img.readInodeBytes(in)
	if err != nil {
		return nil, err
	}
	var items []erofsDirentItem
	for blkOff := 0; blkOff < len(raw); blkOff += erofsBlockSize {
		blk := raw[blkOff:min(blkOff+erofsBlockSize, len(raw))]
		blkItems, err := decodeDirentBlock(blk, in.nid)
		if err != nil {
			return nil, err
		}
		items = append(items, blkItems...)
	}
	return items, nil
}

func decodeDirentBlock(blk []byte, dirNid uint64) ([]erofsDirentItem, error) {
	if len(blk) < erofsDirentSize {
		return nil, fmt.Errorf("truncated dirent block on inode %d", dirNid)
	}
	firstNameOff := int(binary.LittleEndian.Uint16(blk[8:10]))
	if firstNameOff < erofsDirentSize || firstNameOff > len(blk) || firstNameOff%erofsDirentSize != 0 {
		return nil, fmt.Errorf("invalid dirent nameoff %d on inode %d", firstNameOff, dirNid)
	}
	count := firstNameOff / erofsDirentSize
	items := make([]erofsDirentItem, 0, count)
	for i := 0; i < count; i++ {
		item, err := decodeDirentEntry(blk, i, count, dirNid)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func decodeDirentEntry(blk []byte, i, count int, dirNid uint64) (erofsDirentItem, error) {
	eOff := i * erofsDirentSize
	nid := binary.LittleEndian.Uint64(blk[eOff : eOff+8])
	nameOff := int(binary.LittleEndian.Uint16(blk[eOff+8 : eOff+10]))
	nameEnd := len(blk)
	if i+1 < count {
		nameEnd = int(binary.LittleEndian.Uint16(blk[(i+1)*erofsDirentSize+8 : (i+1)*erofsDirentSize+10]))
	}
	if nameOff > nameEnd || nameEnd > len(blk) {
		return erofsDirentItem{}, fmt.Errorf("corrupt dirent bounds [%d:%d] on inode %d", nameOff, nameEnd, dirNid)
	}
	nameBytes := blk[nameOff:nameEnd]
	if i == count-1 {
		nameBytes = bytes.TrimRight(nameBytes, "\x00")
	}
	return erofsDirentItem{name: string(nameBytes), nid: nid, ft: blk[eOff+10]}, nil
}

// walkAll returns every entry in the EROFS tree in DFS pre-order (root first as "").
func (img *erofsImage) walkAll() ([]erofsReadEntry, error) {
	rootInode, err := img.readInode(uint64(img.sb.RootNid))
	if err != nil {
		return nil, err
	}
	var out []erofsReadEntry
	if err := img.walkEntry("", rootInode, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (img *erofsImage) walkEntry(rel string, in erofsReadInode, out *[]erofsReadEntry) error {
	ent := erofsReadEntry{path: rel, inode: in}
	if in.mode&erofsStatTypeMask == erofsStatTypeLnk {
		b, err := img.readInodeBytes(in)
		if err != nil {
			return err
		}
		ent.symlink = string(b)
	}
	*out = append(*out, ent)
	if in.mode&erofsStatTypeMask != erofsStatTypeDir {
		return nil
	}
	dirents, err := img.readDir(in)
	if err != nil {
		return err
	}
	return img.walkChildren(rel, dirents, out)
}

func (img *erofsImage) walkChildren(rel string, dirents []erofsDirentItem, out *[]erofsReadEntry) error {
	for _, de := range dirents {
		if de.name == "." || de.name == ".." {
			continue
		}
		childPath := de.name
		if rel != "" {
			childPath = rel + "/" + de.name
		}
		childInode, err := img.readInode(de.nid)
		if err != nil {
			return err
		}
		if err := img.walkEntry(childPath, childInode, out); err != nil {
			return err
		}
	}
	return nil
}

// FORK-ONLY(substrate-rl): readFile resolves rel inside an EROFS image (following
// symlinks confined to the image root, up to 40 hops and 256 total path lookup
// steps) and returns the regular file's contents bounded by maxBytes.
func (img *erofsImage) readFile(rel string, maxBytes uint64) ([]byte, error) {
	const (
		maxSymlinkHops = 40
		maxPathSteps   = 256
		maxSymlinkSize = 4096
		maxDirSize     = 4 << 20
	)
	rootInode, err := img.readInodeNoXattrs(uint64(img.sb.RootNid))
	if err != nil {
		return nil, err
	}
	parts := strings.Split(rel, "/")
	stack := []erofsReadInode{rootInode}
	hops := 0
	steps := 0

	for len(parts) > 0 {
		steps++
		if steps > maxPathSteps {
			return nil, fmt.Errorf("too many path lookup steps resolving %q", rel)
		}
		comp := parts[0]
		parts = parts[1:]
		if comp == "" || comp == "." {
			continue
		}
		if comp == ".." {
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
			continue
		}
		cur := stack[len(stack)-1]
		if cur.mode&erofsStatTypeMask != erofsStatTypeDir {
			return nil, fs.ErrNotExist
		}
		if cur.size > maxDirSize {
			return nil, fmt.Errorf("erofs directory inode %d exceeds %d bytes", cur.nid, maxDirSize)
		}
		dirents, err := img.readDir(cur)
		if err != nil {
			return nil, err
		}
		var found *erofsDirentItem
		for i := range dirents {
			if dirents[i].name == comp {
				found = &dirents[i]
				break
			}
		}
		if found == nil {
			return nil, fs.ErrNotExist
		}
		nextInode, err := img.readInodeNoXattrs(found.nid)
		if err != nil {
			return nil, err
		}
		if nextInode.mode&erofsStatTypeMask == erofsStatTypeLnk {
			hops++
			if hops > maxSymlinkHops {
				return nil, fmt.Errorf("too many symlinks resolving %q", rel)
			}
			if nextInode.size > maxSymlinkSize {
				return nil, fmt.Errorf("symlink target too large (%d bytes)", nextInode.size)
			}
			targetBytes, err := img.readInodeBytes(nextInode)
			if err != nil {
				return nil, err
			}
			target := string(targetBytes)
			if target == "" {
				return nil, fs.ErrNotExist
			}
			if strings.HasPrefix(target, "/") {
				stack = stack[:1]
				target = strings.TrimLeft(target, "/")
			}
			var nextParts []string
			if target != "" {
				nextParts = append(nextParts, strings.Split(target, "/")...)
			}
			parts = append(nextParts, parts...)
			continue
		}
		stack = append(stack, nextInode)
	}

	target := stack[len(stack)-1]
	if target.mode&erofsStatTypeMask != erofsStatTypeReg {
		return nil, fs.ErrNotExist
	}
	if target.size > maxBytes {
		return nil, fmt.Errorf("larger than %d bytes", maxBytes)
	}
	return img.readInodeBytes(target)
}

func (img *erofsImage) readInodeNoXattrs(nid uint64) (erofsReadInode, error) {
	pos := img.iloc(nid)
	var hdr [erofsInodeExtendedSize]byte
	if _, err := img.r.ReadAt(hdr[:erofsInodeCompactSize], pos); err != nil {
		return erofsReadInode{}, fmt.Errorf("reading inode %d: %w", nid, err)
	}
	ifmt := binary.LittleEndian.Uint16(hdr[0:2])
	extended := ifmt&1 != 0
	layout := uint8((ifmt >> 1) & 0x7)

	in, inodeSize, xattrICount, inodeData, err := img.decodeInodeCore(pos, nid, layout, extended, &hdr)
	if err != nil {
		return erofsReadInode{}, err
	}
	assignInodeData(&in, layout, inodeData)
	xattrSize := int64(erofsXattrIbodySize(xattrICount))
	in.inlineOff = pos + inodeSize + xattrSize
	if layout == erofsLayoutChunkBased {
		in.chunkOff = int64(alignUp(int(in.inlineOff), erofsChunkIndexSize))
	}
	return in, nil
}
