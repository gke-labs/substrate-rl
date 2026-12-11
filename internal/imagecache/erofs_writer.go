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
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

const maxExtraDirSymlinkDepth = 40

// EROFSFile describes one file, directory, or symlink for WriteSingleDirEROFS.
type EROFSFile struct {
	Data    []byte
	Mode    os.FileMode // defaults to 0o644 when 0 for regular files
	UID     uint32
	GID     uint32
	Symlink string // non-empty writes a symlink instead of a regular file
}

type erofsChunkRef struct {
	DeviceID uint16
	StartBlk uint32
}

type erofsDevice struct {
	Tag    string
	Blocks uint32
}

type erofsWriteOptions struct {
	noInlineRegData bool
	devices         []erofsDevice
	uuid            [16]byte
}

type erofsNode struct {
	name            string
	mode            uint16
	uid             uint32
	gid             uint32
	mtime           uint64
	mtimeNs         uint32
	size            uint64
	rdev            uint32
	symlink         string
	xattrs          map[string][]byte
	dataBytes       []byte
	hostPath        string
	chunkRef        *erofsChunkRef
	hardLinkPrimary *erofsNode
	children        []*erofsNode
	childMap        map[string]*erofsNode
	parent          *erofsNode

	nid          uint64
	nlink        uint32
	compact      bool
	layout       uint8
	chunkBits    uint8
	xattrSize    int
	chunkPad     int
	trailingSize int
	dataBlkAddr  uint32
}

func newEROFSDir(name string, mode uint16, uid, gid uint32) *erofsNode {
	if mode&erofsStatTypeMask == 0 {
		mode |= erofsStatTypeDir
	}
	return &erofsNode{
		name:     name,
		mode:     mode,
		uid:      uid,
		gid:      gid,
		childMap: make(map[string]*erofsNode),
	}
}

func (d *erofsNode) isDir() bool {
	return d.mode&erofsStatTypeMask == erofsStatTypeDir
}

func (d *erofsNode) isSymlink() bool {
	return d.mode&erofsStatTypeMask == erofsStatTypeLnk
}

func (d *erofsNode) setChild(c *erofsNode) {
	if d.childMap == nil {
		d.childMap = make(map[string]*erofsNode)
	}
	c.parent = d
	if old, ok := d.childMap[c.name]; ok {
		for i, existing := range d.children {
			if existing == old {
				d.children[i] = c
				break
			}
		}
	} else {
		d.children = append(d.children, c)
	}
	d.childMap[c.name] = c
}

func (d *erofsNode) removeChild(name string) {
	old, ok := d.childMap[name]
	if !ok {
		return
	}
	delete(d.childMap, name)
	for i, c := range d.children {
		if c == old {
			d.children = append(d.children[:i], d.children[i+1:]...)
			break
		}
	}
}

func (d *erofsNode) clearChildren() {
	d.children = nil
	clear(d.childMap)
}

func (d *erofsNode) ensureDirPath(rel string) *erofsNode {
	if rel == "" || rel == "." || rel == "/" {
		return d
	}
	cur := d
	for part := range strings.SplitSeq(strings.Trim(rel, "/"), "/") {
		if part == "" || part == "." {
			continue
		}
		if next, ok := cur.childMap[part]; ok && next.isDir() {
			cur = next
			continue
		}
		next := newEROFSDir(part, erofsStatTypeDir|0o755, 0, 0)
		cur.setChild(next)
		cur = next
	}
	return cur
}

// ensureExtraDir creates rel inside root while following in-tree symlinks
// (e.g. /var/run -> /run) without clobbering symlinks or existing non-dirs.
func (d *erofsNode) ensureExtraDir(rel string) error {
	trimmed := strings.Trim(rel, "/")
	if trimmed == "" || trimmed == "." {
		return nil
	}
	stack := []*erofsNode{d}
	pending := strings.Split(trimmed, "/")
	symlinks := 0
	for len(pending) > 0 {
		comp := pending[0]
		pending = pending[1:]
		if comp == "" || comp == "." {
			continue
		}
		if comp == ".." {
			if len(stack) == 1 {
				return fmt.Errorf("extra dir %q escapes rootfs", rel)
			}
			stack = stack[:len(stack)-1]
			continue
		}
		var err error
		stack, pending, symlinks, err = d.stepExtraDirComponent(rel, stack, comp, pending, symlinks)
		if err != nil {
			return err
		}
	}
	return nil
}

func (d *erofsNode) stepExtraDirComponent(rel string, stack []*erofsNode, comp string, pending []string, symlinks int) ([]*erofsNode, []string, int, error) {
	cur := stack[len(stack)-1]
	child, ok := cur.childMap[comp]
	if !ok {
		dir := newEROFSDir(comp, erofsStatTypeDir|0o755, 0, 0)
		cur.setChild(dir)
		return append(stack, dir), pending, symlinks, nil
	}
	if child.isDir() {
		return append(stack, child), pending, symlinks, nil
	}
	if !child.isSymlink() {
		return nil, nil, 0, fmt.Errorf("extra dir %q: %q is not a directory", rel, comp)
	}
	symlinks++
	if symlinks > maxExtraDirSymlinkDepth {
		return nil, nil, 0, fmt.Errorf("extra dir %q: too many levels of symbolic links", rel)
	}
	tgt := child.symlink
	if strings.HasPrefix(tgt, "/") {
		stack = []*erofsNode{d}
		tgt = strings.TrimPrefix(tgt, "/")
	}
	nextPending := make([]string, 0, len(pending)+4)
	if tgt != "" {
		nextPending = append(nextPending, strings.Split(tgt, "/")...)
	}
	nextPending = append(nextPending, pending...)
	return stack, nextPending, symlinks, nil
}

func (d *erofsNode) lookup(rel string) (*erofsNode, *erofsNode, string) {
	rel = strings.Trim(rel, "/")
	if rel == "" || rel == "." {
		return d, nil, ""
	}
	parts := strings.Split(rel, "/")
	cur := d
	for i := 0; i < len(parts)-1; i++ {
		next, ok := cur.childMap[parts[i]]
		if !ok || !next.isDir() {
			return nil, nil, ""
		}
		cur = next
	}
	base := parts[len(parts)-1]
	return cur.childMap[base], cur, base
}

type erofsWriter struct {
	opts        erofsWriteOptions
	entries     []*erofsNode
	totalInodes uint64
	metaBlkAddr uint32
	totalBlocks uint32
	zeroBuf     [erofsBlockSize]byte
	copyBuf     []byte
}

// writeEROFS serializes root into an uncompressed deterministic 4 KiB-block EROFS image
// and returns the total 4 KiB block count written.
func writeEROFS(out io.WriteSeeker, root *erofsNode, opts erofsWriteOptions) (uint32, error) {
	w := &erofsWriter{
		opts:    opts,
		copyBuf: make([]byte, 256*1024),
	}
	if err := w.plan(root); err != nil {
		return 0, err
	}
	if err := w.writeBody(out); err != nil {
		return 0, err
	}
	if _, err := out.Seek(0, io.SeekStart); err != nil {
		return 0, fmt.Errorf("seeking to erofs superblock: %w", err)
	}
	if err := w.writeBlock0(out); err != nil {
		return 0, err
	}
	return w.totalBlocks, nil
}

func (w *erofsWriter) writeBody(out io.Writer) error {
	if _, err := out.Write(make([]byte, w.sbAreaSize())); err != nil {
		return fmt.Errorf("writing erofs superblock placeholder: %w", err)
	}
	if err := w.writeDataBlocks(out); err != nil {
		return err
	}
	metaBuf := bytes.NewBuffer(make([]byte, 0, w.metaBytes()+erofsBlockSize))
	if err := w.writeMetadata(metaBuf); err != nil {
		return err
	}
	if _, err := metaBuf.WriteTo(out); err != nil {
		return fmt.Errorf("writing erofs metadata: %w", err)
	}
	return nil
}

func (w *erofsWriter) sbAreaSize() int {
	n := erofsSuperOffset + erofsSuperSize + len(w.opts.devices)*erofsDevtSlotSize
	return alignUp(n, erofsBlockSize)
}

func (w *erofsWriter) sbAreaBlocks() uint32 {
	return uint32(w.sbAreaSize() / erofsBlockSize)
}

func (w *erofsWriter) plan(root *erofsNode) error {
	w.collectEntries(root)
	w.totalInodes = computeNlinks(w.entries)
	if err := w.assignNodeLayouts(); err != nil {
		return err
	}
	return w.assignDataBlocks()
}

func (w *erofsWriter) collectEntries(root *erofsNode) {
	root.parent = root
	w.entries = nil
	var walk func(n *erofsNode)
	walk = func(n *erofsNode) {
		w.entries = append(w.entries, n)
		if !n.isDir() {
			return
		}
		sort.Slice(n.children, func(i, j int) bool {
			return n.children[i].name < n.children[j].name
		})
		for _, c := range n.children {
			c.parent = n
			walk(c)
		}
	}
	walk(root)
}

func computeNlinks(entries []*erofsNode) uint64 {
	var inodes uint64
	for _, e := range entries {
		if e.hardLinkPrimary != nil {
			continue
		}
		inodes++
		e.nlink = baseNlink(e)
	}
	for _, e := range entries {
		if e.hardLinkPrimary != nil {
			e.hardLinkPrimary.nlink++
		}
	}
	return inodes
}

func baseNlink(e *erofsNode) uint32 {
	if !e.isDir() {
		return 1
	}
	var subdirs uint32
	for _, c := range e.children {
		if c.isDir() {
			subdirs++
		}
	}
	return 2 + subdirs
}

func nodeIsCompact(e *erofsNode) bool {
	return e.uid <= math.MaxUint16 &&
		e.gid <= math.MaxUint16 &&
		e.nlink <= math.MaxUint16 &&
		e.size <= math.MaxUint32 &&
		e.mtime == 0 && e.mtimeNs == 0
}

func (w *erofsWriter) assignNodeLayouts() error {
	currentOff := 0
	for _, e := range w.entries {
		if e.hardLinkPrimary != nil {
			continue
		}
		var err error
		currentOff, err = w.planPrimaryNode(e, currentOff)
		if err != nil {
			return err
		}
	}
	for _, e := range w.entries {
		if e.hardLinkPrimary != nil {
			e.nid = e.hardLinkPrimary.nid
		}
	}
	return nil
}

func (w *erofsWriter) planPrimaryNode(e *erofsNode, currentOff int) (int, error) {
	xattrSize, err := erofsValidateAndCalcXattrSize(e.xattrs)
	if err != nil {
		return 0, fmt.Errorf("planning node %q: %w", e.name, err)
	}
	e.xattrSize = xattrSize
	e.compact = nodeIsCompact(e)
	inodeSize := erofsNodeCoreSize(e)
	headerSize := inodeSize + e.xattrSize

	blockOff := currentOff % erofsBlockSize
	if blockOff+inodeSize > erofsBlockSize || (headerSize <= erofsBlockSize && blockOff+headerSize > erofsBlockSize) {
		currentOff = alignUp(currentOff, erofsBlockSize)
	}
	e.nid = uint64(currentOff / erofsInodeCompactSize)
	inBlockOff := currentOff % erofsBlockSize

	e.layout, e.chunkBits = w.chooseNodeLayout(e, inBlockOff, headerSize)
	e.trailingSize = erofsTrailingSize(e)
	e.chunkPad = erofsChunkPad(e, inodeSize)
	return currentOff + alignUp(headerSize+e.chunkPad+e.trailingSize, erofsInodeCompactSize), nil
}

func (w *erofsWriter) chooseNodeLayout(e *erofsNode, inBlockOff, headerSize int) (uint8, uint8) {
	inlineAvail := erofsBlockSize - inBlockOff - headerSize
	switch e.mode & erofsStatTypeMask {
	case erofsStatTypeReg:
		return w.chooseRegLayout(e, inlineAvail)
	case erofsStatTypeDir:
		if erofsDirentDataSize(e) <= inlineAvail {
			return erofsLayoutFlatInline, 0
		}
		return erofsLayoutFlatPlain, 0
	case erofsStatTypeLnk:
		if len(e.symlink) > 0 && len(e.symlink) <= inlineAvail {
			return erofsLayoutFlatInline, 0
		}
		return erofsLayoutFlatPlain, 0
	default:
		return erofsLayoutFlatPlain, 0
	}
}

func (w *erofsWriter) chooseRegLayout(e *erofsNode, inlineAvail int) (uint8, uint8) {
	if e.size == 0 {
		return erofsLayoutFlatPlain, 0
	}
	if e.chunkRef != nil {
		return erofsLayoutChunkBased, minChunkBits(e.size)
	}
	if !w.opts.noInlineRegData && inlineAvail > 0 && e.size <= uint64(inlineAvail) {
		return erofsLayoutFlatInline, 0
	}
	return erofsLayoutFlatPlain, 0
}

func (w *erofsWriter) assignDataBlocks() error {
	addr := w.sbAreaBlocks()
	for _, e := range w.entries {
		if e.hardLinkPrimary != nil {
			continue
		}
		ds := flatPlainDataSize(e)
		if ds == 0 {
			continue
		}
		e.dataBlkAddr = addr
		blks := blocksForBytes(ds)
		if uint64(addr)+uint64(blks) > math.MaxUint32 {
			return fmt.Errorf("erofs image exceeds 32-bit block limit")
		}
		addr += blks
	}
	w.metaBlkAddr = addr
	metaBlks := blocksForBytes(uint64(w.metaBytes()))
	if uint64(addr)+uint64(metaBlks) > math.MaxUint32 {
		return fmt.Errorf("erofs image exceeds 32-bit block limit")
	}
	w.totalBlocks = addr + metaBlks
	return nil
}

func erofsNodeCoreSize(e *erofsNode) int {
	if e.compact {
		return erofsInodeCompactSize
	}
	return erofsInodeExtendedSize
}

func (w *erofsWriter) metaBytes() int {
	cur := 0
	for _, e := range w.entries {
		if e.hardLinkPrimary != nil {
			continue
		}
		if expected := int(e.nid) * erofsInodeCompactSize; cur < expected {
			cur = expected
		}
		cur += alignUp(erofsNodeCoreSize(e)+e.xattrSize+e.chunkPad+e.trailingSize, erofsInodeCompactSize)
	}
	return cur
}

func (w *erofsWriter) hasChunkedEntries() bool {
	for _, e := range w.entries {
		if e.hardLinkPrimary == nil && e.layout == erofsLayoutChunkBased {
			return true
		}
	}
	return false
}

func (w *erofsWriter) writeBlock0(out io.Writer) error {
	sbArea := make([]byte, w.sbAreaSize())

	var incompat uint32
	var extraDevices uint16
	var devtSlotOff uint16
	if len(w.opts.devices) > 0 {
		incompat |= erofsFeatureIncompatDeviceTable
		extraDevices = uint16(len(w.opts.devices))
		devtSlotOff = erofsDevtSlotOff
	}
	if w.hasChunkedEntries() {
		incompat |= erofsFeatureIncompatChunkedFile
	}

	sb := erofsSuperBlock{
		Magic:           erofsMagic,
		BlkSizeBits:     erofsBlkSizeBits,
		RootNid:         0,
		Inos:            w.totalInodes,
		Blocks:          w.totalBlocks,
		MetaBlkAddr:     w.metaBlkAddr,
		UUID:            w.opts.uuid,
		FeatureIncompat: incompat,
		ExtraDevices:    extraDevices,
		DevtSlotOff:     devtSlotOff,
	}
	var sbBuf bytes.Buffer
	if err := binary.Write(&sbBuf, binary.LittleEndian, &sb); err != nil {
		return fmt.Errorf("encoding erofs superblock: %w", err)
	}
	copy(sbArea[erofsSuperOffset:], sbBuf.Bytes())

	if err := w.encodeDeviceTable(sbArea); err != nil {
		return err
	}
	_, err := out.Write(sbArea)
	return err
}

func (w *erofsWriter) encodeDeviceTable(sbArea []byte) error {
	// Flatdev layout maps extra devices immediately after fsmeta.erofs blocks.
	uniAddr := uint64(w.totalBlocks)
	for i, dev := range w.opts.devices {
		if uniAddr > math.MaxUint32 {
			return fmt.Errorf("erofs flatdev uniaddr exceeds 32-bit limit")
		}
		var slot erofsDeviceSlot
		copy(slot.Tag[:], dev.Tag)
		slot.BlocksLo = dev.Blocks
		slot.UniAddrLo = uint32(uniAddr)
		var slotBuf bytes.Buffer
		if err := binary.Write(&slotBuf, binary.LittleEndian, &slot); err != nil {
			return fmt.Errorf("encoding erofs device slot %d: %w", i, err)
		}
		off := erofsSuperOffset + erofsSuperSize + i*erofsDevtSlotSize
		copy(sbArea[off:], slotBuf.Bytes())
		uniAddr += uint64(dev.Blocks)
	}
	return nil
}

func (w *erofsWriter) writeDataBlocks(out io.Writer) error {
	for _, e := range w.entries {
		if e.hardLinkPrimary != nil || flatPlainDataSize(e) == 0 {
			continue
		}
		written, err := w.writeNodeDataBlock(out, e)
		if err != nil {
			return err
		}
		if rem := int(written % erofsBlockSize); rem != 0 {
			if _, err := out.Write(w.zeroBuf[:erofsBlockSize-rem]); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *erofsWriter) writeNodeDataBlock(out io.Writer, e *erofsNode) (uint64, error) {
	switch e.mode & erofsStatTypeMask {
	case erofsStatTypeReg:
		return w.writeRegData(out, e)
	case erofsStatTypeDir:
		n, err := w.writeDirents(out, e)
		return uint64(n), err
	case erofsStatTypeLnk:
		n, err := io.WriteString(out, e.symlink)
		return uint64(n), err
	default:
		return 0, nil
	}
}

func (w *erofsWriter) writeRegData(out io.Writer, e *erofsNode) (uint64, error) {
	if e.dataBytes != nil {
		if uint64(len(e.dataBytes)) != e.size {
			return 0, fmt.Errorf("file %q data length %d != size %d", e.name, len(e.dataBytes), e.size)
		}
		n, err := out.Write(e.dataBytes)
		return uint64(n), err
	}
	f, err := os.Open(e.hostPath)
	if err != nil {
		return 0, fmt.Errorf("opening %q for erofs data: %w", e.hostPath, err)
	}
	defer f.Close()
	n, err := io.CopyBuffer(out, io.LimitReader(f, int64(e.size)), w.copyBuf)
	if err != nil {
		return 0, fmt.Errorf("copying %q into erofs: %w", e.hostPath, err)
	}
	if uint64(n) != e.size {
		return 0, fmt.Errorf("short read on %q: got %d bytes, want %d", e.hostPath, n, e.size)
	}
	return uint64(n), nil
}

func (w *erofsWriter) writeZeroPad(buf *bytes.Buffer, n int) {
	for n > 0 {
		step := min(n, erofsBlockSize)
		buf.Write(w.zeroBuf[:step])
		n -= step
	}
}

func (w *erofsWriter) writeMetadata(buf *bytes.Buffer) error {
	cur := 0
	for _, e := range w.entries {
		if e.hardLinkPrimary != nil {
			continue
		}
		if expected := int(e.nid) * erofsInodeCompactSize; cur < expected {
			w.writeZeroPad(buf, expected-cur)
			cur = expected
		}
		w.writeInode(buf, e)
		cur += erofsNodeCoreSize(e)
		if e.xattrSize > 0 {
			w.writeXattrs(buf, e)
			cur += e.xattrSize
		}
		n, err := w.writeNodeTrailing(buf, e)
		if err != nil {
			return err
		}
		cur += n
		if rem := cur % erofsInodeCompactSize; rem != 0 {
			w.writeZeroPad(buf, erofsInodeCompactSize-rem)
			cur += erofsInodeCompactSize - rem
		}
	}
	if rem := cur % erofsBlockSize; rem != 0 {
		w.writeZeroPad(buf, erofsBlockSize-rem)
	}
	return nil
}

func (w *erofsWriter) writeNodeTrailing(buf *bytes.Buffer, e *erofsNode) (int, error) {
	switch e.mode & erofsStatTypeMask {
	case erofsStatTypeReg:
		if e.layout == erofsLayoutChunkBased {
			w.writeZeroPad(buf, e.chunkPad)
			w.writeChunkIndexes(buf, e)
			return e.chunkPad + e.trailingSize, nil
		}
		if e.layout == erofsLayoutFlatInline && e.size > 0 {
			n, err := w.writeRegData(buf, e)
			return int(n), err
		}
	case erofsStatTypeDir:
		if e.layout == erofsLayoutFlatInline {
			return w.writeDirents(buf, e)
		}
	case erofsStatTypeLnk:
		if e.layout == erofsLayoutFlatInline {
			buf.WriteString(e.symlink)
			return len(e.symlink), nil
		}
	}
	return 0, nil
}

func inodeDataField(e *erofsNode) uint32 {
	switch e.mode & erofsStatTypeMask {
	case erofsStatTypeReg:
		if e.layout == erofsLayoutChunkBased {
			return erofsChunkFormatIndexes | uint32(e.chunkBits)
		}
		if e.layout == erofsLayoutFlatPlain && e.size > 0 {
			return e.dataBlkAddr
		}
	case erofsStatTypeDir, erofsStatTypeLnk:
		if e.layout == erofsLayoutFlatPlain {
			return e.dataBlkAddr
		}
	case erofsStatTypeChr, erofsStatTypeBlk:
		return e.rdev
	}
	return 0
}

func inodeSizeField(e *erofsNode) uint64 {
	switch e.mode & erofsStatTypeMask {
	case erofsStatTypeDir:
		return uint64(erofsDirentDataSize(e))
	case erofsStatTypeLnk:
		return uint64(len(e.symlink))
	default:
		return e.size
	}
}

func (w *erofsWriter) writeInode(buf *bytes.Buffer, e *erofsNode) {
	inodeData := inodeDataField(e)
	size := inodeSizeField(e)
	ino := uint32(e.nid) + 1
	if e.compact {
		var b [erofsInodeCompactSize]byte
		binary.LittleEndian.PutUint16(b[0:2], erofsInodeFormat(e.layout, true))
		binary.LittleEndian.PutUint16(b[2:4], erofsXattrICount(e.xattrSize))
		binary.LittleEndian.PutUint16(b[4:6], e.mode)
		binary.LittleEndian.PutUint16(b[6:8], uint16(e.nlink))
		binary.LittleEndian.PutUint32(b[8:12], uint32(size))
		binary.LittleEndian.PutUint32(b[16:20], inodeData)
		binary.LittleEndian.PutUint32(b[20:24], ino)
		binary.LittleEndian.PutUint16(b[24:26], uint16(e.uid))
		binary.LittleEndian.PutUint16(b[26:28], uint16(e.gid))
		buf.Write(b[:])
		return
	}

	var b [erofsInodeExtendedSize]byte
	binary.LittleEndian.PutUint16(b[0:2], erofsInodeFormat(e.layout, false))
	binary.LittleEndian.PutUint16(b[2:4], erofsXattrICount(e.xattrSize))
	binary.LittleEndian.PutUint16(b[4:6], e.mode)
	binary.LittleEndian.PutUint64(b[8:16], size)
	binary.LittleEndian.PutUint32(b[16:20], inodeData)
	binary.LittleEndian.PutUint32(b[20:24], ino)
	binary.LittleEndian.PutUint32(b[24:28], e.uid)
	binary.LittleEndian.PutUint32(b[28:32], e.gid)
	binary.LittleEndian.PutUint64(b[32:40], e.mtime)
	binary.LittleEndian.PutUint32(b[40:44], e.mtimeNs)
	binary.LittleEndian.PutUint32(b[44:48], e.nlink)
	buf.Write(b[:])
}

func (w *erofsWriter) writeXattrs(buf *bytes.Buffer, e *erofsNode) {
	var hdr [erofsXattrHeaderSize]byte
	buf.Write(hdr[:])
	for _, name := range slices.Sorted(maps.Keys(e.xattrs)) {
		val := e.xattrs[name]
		idx, suffix := erofsXattrSplit(name)
		var ent [erofsXattrEntrySize]byte
		ent[0] = uint8(len(suffix))
		ent[1] = idx
		binary.LittleEndian.PutUint16(ent[2:4], uint16(len(val)))
		buf.Write(ent[:])
		buf.WriteString(suffix)
		buf.Write(val)
		if rem := (erofsXattrEntrySize + len(suffix) + len(val)) % 4; rem != 0 {
			buf.Write(w.zeroBuf[:4-rem])
		}
	}
}

func (w *erofsWriter) writeChunkIndexes(buf *bytes.Buffer, e *erofsNode) {
	chunkBytes := uint64(erofsBlockSize) << e.chunkBits
	blocksPerChunk := uint32(1) << e.chunkBits
	nchunks := int((e.size + chunkBytes - 1) / chunkBytes)
	var idx [erofsChunkIndexSize]byte
	for i := 0; i < nchunks; i++ {
		binary.LittleEndian.PutUint16(idx[0:2], 0)
		binary.LittleEndian.PutUint16(idx[2:4], e.chunkRef.DeviceID)
		binary.LittleEndian.PutUint32(idx[4:8], e.chunkRef.StartBlk+uint32(i)*blocksPerChunk)
		buf.Write(idx[:])
	}
}

type erofsDirentItem struct {
	name string
	nid  uint64
	ft   uint8
}

func erofsSortedDirents(e *erofsNode) []erofsDirentItem {
	parentNid := e.nid
	if e.parent != nil {
		parentNid = e.parent.nid
	}
	items := make([]erofsDirentItem, 0, len(e.children)+2)
	items = append(items,
		erofsDirentItem{name: ".", nid: e.nid, ft: erofsFTDir},
		erofsDirentItem{name: "..", nid: parentNid, ft: erofsFTDir},
	)
	for _, c := range e.children {
		items = append(items, erofsDirentItem{
			name: c.name,
			nid:  c.nid,
			ft:   erofsModeToFT(c.mode),
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].name < items[j].name })
	return items
}

func nextDirentBlockEnd(items []erofsDirentItem, start int) (end, used int) {
	nameBytes := 0
	end = start
	for j := start; j < len(items); j++ {
		needed := (j-start+1)*erofsDirentSize + nameBytes + len(items[j].name)
		if needed > erofsBlockSize {
			break
		}
		nameBytes += len(items[j].name)
		used = needed
		end = j + 1
	}
	if end == start {
		return start + 1, erofsDirentSize + len(items[start].name)
	}
	return end, used
}

func erofsDirentDataSize(e *erofsNode) int {
	items := erofsSortedDirents(e)
	total := 0
	for i := 0; i < len(items); {
		end, used := nextDirentBlockEnd(items, i)
		i = end
		if i < len(items) {
			used = alignUp(used, erofsBlockSize)
		}
		total += used
	}
	return total
}

func (w *erofsWriter) writeDirents(out io.Writer, e *erofsNode) (int, error) {
	items := erofsSortedDirents(e)
	total := 0
	for i := 0; i < len(items); {
		end, used := nextDirentBlockEnd(items, i)
		n, err := writeDirentBlock(out, items[i:end])
		total += n
		if err != nil {
			return total, err
		}
		i = end
		if i < len(items) && used%erofsBlockSize != 0 {
			pad := erofsBlockSize - (used % erofsBlockSize)
			if _, err := out.Write(w.zeroBuf[:pad]); err != nil {
				return total, err
			}
			total += pad
		}
	}
	return total, nil
}

func writeDirentBlock(out io.Writer, blkItems []erofsDirentItem) (int, error) {
	var ent [erofsDirentSize]byte
	total := 0
	nameOff := uint16(len(blkItems) * erofsDirentSize)
	for j, item := range blkItems {
		if j > 0 {
			nameOff += uint16(len(blkItems[j-1].name))
		}
		binary.LittleEndian.PutUint64(ent[0:8], item.nid)
		binary.LittleEndian.PutUint16(ent[8:10], nameOff)
		ent[10] = item.ft
		ent[11] = 0
		if _, err := out.Write(ent[:]); err != nil {
			return total, err
		}
		total += erofsDirentSize
	}
	for _, item := range blkItems {
		n, err := io.WriteString(out, item.name)
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func flatPlainDataSize(e *erofsNode) uint64 {
	if e.layout != erofsLayoutFlatPlain {
		return 0
	}
	switch e.mode & erofsStatTypeMask {
	case erofsStatTypeReg:
		return e.size
	case erofsStatTypeDir:
		return uint64(erofsDirentDataSize(e))
	case erofsStatTypeLnk:
		return uint64(len(e.symlink))
	default:
		return 0
	}
}

func erofsTrailingSize(e *erofsNode) int {
	switch e.mode & erofsStatTypeMask {
	case erofsStatTypeReg:
		if e.layout == erofsLayoutChunkBased {
			chunkBytes := uint64(erofsBlockSize) << e.chunkBits
			nchunks := int((e.size + chunkBytes - 1) / chunkBytes)
			return nchunks * erofsChunkIndexSize
		}
		if e.layout == erofsLayoutFlatInline {
			return int(e.size)
		}
	case erofsStatTypeDir:
		if e.layout == erofsLayoutFlatInline {
			return erofsDirentDataSize(e)
		}
	case erofsStatTypeLnk:
		if e.layout == erofsLayoutFlatInline {
			return len(e.symlink)
		}
	}
	return 0
}

func erofsChunkPad(e *erofsNode, inodeSize int) int {
	if e.layout != erofsLayoutChunkBased || e.trailingSize == 0 {
		return 0
	}
	if rem := (inodeSize + e.xattrSize) % erofsChunkIndexSize; rem != 0 {
		return erofsChunkIndexSize - rem
	}
	return 0
}

func minChunkBits(size uint64) uint8 {
	var bits uint8
	for uint64(erofsBlockSize)<<bits < size && bits < erofsMaxChunkBits {
		bits++
	}
	return bits
}

func deterministicUUID(seed string) [16]byte {
	sum := sha256.Sum256([]byte(seed))
	var u [16]byte
	copy(u[:], sum[:16])
	return u
}

// WriteSingleDirEROFS writes a deterministic uncompressed EROFS image at dstPath
// containing files (keyed by slash-separated relative paths).
func WriteSingleDirEROFS(dstPath string, files map[string]EROFSFile) error {
	root := newEROFSDir("", erofsStatTypeDir|0o755, 0, 0)
	h := sha256.New()
	for _, raw := range slices.Sorted(maps.Keys(files)) {
		rel := strings.TrimPrefix(path.Clean("/"+raw), "/")
		if rel == "" || rel == "." {
			return fmt.Errorf("invalid EROFS file path %q", raw)
		}
		f := files[raw]
		addSingleEROFSFile(root, rel, f)
		fmt.Fprintf(h, "%s\x00%d\x00%s\x00", rel, f.Mode, f.Symlink)
		h.Write(f.Data)
	}
	var uuid [16]byte
	copy(uuid[:], h.Sum(nil)[:16])
	return writeEROFSAtomic(dstPath, root, erofsWriteOptions{uuid: uuid})
}

func addSingleEROFSFile(root *erofsNode, rel string, f EROFSFile) {
	parentDir, base := path.Dir(rel), path.Base(rel)
	parent := root
	if parentDir != "." && parentDir != "/" {
		parent = root.ensureDirPath(parentDir)
	}
	switch {
	case f.Symlink != "":
		parent.setChild(&erofsNode{
			name:    base,
			mode:    erofsStatTypeLnk | 0o777,
			uid:     f.UID,
			gid:     f.GID,
			size:    uint64(len(f.Symlink)),
			symlink: f.Symlink,
		})
	case f.Mode.IsDir():
		addSingleEROFSDir(parent, base, f)
	default:
		mode := f.Mode
		if mode == 0 {
			mode = 0o644
		}
		data := slices.Clone(f.Data)
		parent.setChild(&erofsNode{
			name:      base,
			mode:      goModeToEROFSMode(mode & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky)),
			uid:       f.UID,
			gid:       f.GID,
			size:      uint64(len(data)),
			dataBytes: data,
		})
	}
}

func addSingleEROFSDir(parent *erofsNode, base string, f EROFSFile) {
	mode := f.Mode
	if mode == os.ModeDir {
		mode = os.ModeDir | 0o755
	}
	erofsMode := goModeToEROFSMode(mode & (os.ModeDir | os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky))
	if existing, ok := parent.childMap[base]; ok && existing.isDir() {
		existing.mode, existing.uid, existing.gid = erofsMode, f.UID, f.GID
		return
	}
	parent.setChild(newEROFSDir(base, erofsMode, f.UID, f.GID))
}

func writeEROFSAtomic(dstPath string, root *erofsNode, opts erofsWriteOptions) error {
	dir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating dir for %q: %w", dstPath, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dstPath)+".tmp-*")
	if err != nil {
		return fmt.Errorf("creating temp EROFS file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := writeEROFS(tmp, root, opts); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, dstPath)
}
