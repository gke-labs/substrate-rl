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
	"fmt"
	"io/fs"
	"math"
	"strings"
)

const (
	erofsMagic           uint32 = 0xe0f5e1e2
	erofsSuperOffset            = 1024
	erofsSuperSize              = 128
	erofsDevtSlotSize           = 128
	erofsDevtSlotOff     uint16 = (erofsSuperOffset + erofsSuperSize) / erofsDevtSlotSize // 9 * 128 = 1152
	erofsBlockSize              = 4096
	erofsBlkSizeBits     uint8  = 12
	erofsSectorSize             = 512
	erofsSectorsPerBlock        = erofsBlockSize / erofsSectorSize

	erofsInodeCompactSize  = 32
	erofsInodeExtendedSize = 64
	erofsDirentSize        = 12
	erofsXattrHeaderSize   = 12
	erofsXattrEntrySize    = 4
	erofsChunkIndexSize    = 8

	erofsFeatureIncompatChunkedFile uint32 = 0x4
	erofsFeatureIncompatDeviceTable uint32 = 0x8

	erofsLayoutFlatPlain  uint8 = 0
	erofsLayoutFlatInline uint8 = 2
	erofsLayoutChunkBased uint8 = 4

	erofsChunkFormatBitsMask uint32 = 0x001F
	erofsChunkFormatIndexes  uint32 = 0x0020
	erofsMaxChunkBits        uint8  = 18 // 1 GiB chunks (4 KiB << 18)

	erofsNullAddr uint32 = 0xFFFFFFFF

	erofsFTReg     uint8 = 1
	erofsFTDir     uint8 = 2
	erofsFTChrdev  uint8 = 3
	erofsFTBlkdev  uint8 = 4
	erofsFTFifo    uint8 = 5
	erofsFTSock    uint8 = 6
	erofsFTSymlink uint8 = 7

	erofsStatTypeMask uint16 = 0o170000
	erofsStatTypeReg  uint16 = 0o100000
	erofsStatTypeDir  uint16 = 0o040000
	erofsStatTypeChr  uint16 = 0o020000
	erofsStatTypeBlk  uint16 = 0o060000
	erofsStatTypeFifo uint16 = 0o010000
	erofsStatTypeSock uint16 = 0o140000
	erofsStatTypeLnk  uint16 = 0o120000
	erofsStatISUID    uint16 = 0o004000
	erofsStatISGID    uint16 = 0o002000
	erofsStatISVTX    uint16 = 0o001000
)

type erofsSuperBlock struct {
	Magic            uint32
	Checksum         uint32
	FeatureCompat    uint32
	BlkSizeBits      uint8
	ExtSlots         uint8
	RootNid          uint16
	Inos             uint64
	Epoch            uint64
	FixedNsec        uint32
	Blocks           uint32
	MetaBlkAddr      uint32
	XattrBlkAddr     uint32
	UUID             [16]byte
	VolumeName       [16]byte
	FeatureIncompat  uint32
	ComprAlgs        uint16
	ExtraDevices     uint16
	DevtSlotOff      uint16
	DirBlkBits       uint8
	XattrPrefixCount uint8
	XattrPrefixStart uint32
	PackedNid        uint64
	XattrFilterRes   uint8
	Reserved         [23]byte
}

type erofsDeviceSlot struct {
	Tag       [64]byte
	BlocksLo  uint32
	UniAddrLo uint32
	BlocksHi  uint32
	UniAddrHi uint16
	Reserved  [50]byte
}

var erofsXattrPrefixes = [...]struct {
	index  uint8
	prefix string
}{
	{1, "user."},
	{2, "system.posix_acl_access"},
	{3, "system.posix_acl_default"},
	{4, "trusted."},
	{5, "lustre."},
	{6, "security."},
}

func erofsXattrSplit(name string) (uint8, string) {
	for _, p := range erofsXattrPrefixes {
		if strings.HasPrefix(name, p.prefix) {
			return p.index, name[len(p.prefix):]
		}
	}
	return 0, name
}

func erofsXattrJoin(index uint8, suffix string) string {
	for _, p := range erofsXattrPrefixes {
		if p.index == index {
			return p.prefix + suffix
		}
	}
	return suffix
}

func erofsValidateAndCalcXattrSize(xattrs map[string][]byte) (int, error) {
	if len(xattrs) == 0 {
		return 0, nil
	}
	total := erofsXattrHeaderSize
	for name, val := range xattrs {
		_, suffix := erofsXattrSplit(name)
		if len(suffix) > math.MaxUint8 {
			return 0, fmt.Errorf("erofs xattr %q suffix length %d exceeds uint8 max (%d)", name, len(suffix), math.MaxUint8)
		}
		if len(val) > math.MaxUint16 {
			return 0, fmt.Errorf("erofs xattr %q value length %d exceeds uint16 max (%d)", name, len(val), math.MaxUint16)
		}
		total += alignUp(erofsXattrEntrySize+len(suffix)+len(val), 4)
	}
	icount := (total-erofsXattrHeaderSize)/erofsXattrEntrySize + 1
	if icount > math.MaxUint16 {
		return 0, fmt.Errorf("erofs inline xattrs size %d (icount %d) exceeds uint16 max (%d)", total, icount, math.MaxUint16)
	}
	return total, nil
}

func erofsXattrICount(xattrSize int) uint16 {
	if xattrSize == 0 {
		return 0
	}
	return uint16((xattrSize-erofsXattrHeaderSize)/erofsXattrEntrySize) + 1
}

func erofsXattrIbodySize(icount uint16) int {
	if icount == 0 {
		return 0
	}
	return erofsXattrHeaderSize + int(icount-1)*erofsXattrEntrySize
}

func erofsInodeFormat(layout uint8, compact bool) uint16 {
	f := uint16(layout) << 1
	if !compact {
		f |= 1
	}
	return f
}

var erofsTypeToFT = map[uint16]uint8{
	erofsStatTypeReg:  erofsFTReg,
	erofsStatTypeDir:  erofsFTDir,
	erofsStatTypeChr:  erofsFTChrdev,
	erofsStatTypeBlk:  erofsFTBlkdev,
	erofsStatTypeFifo: erofsFTFifo,
	erofsStatTypeSock: erofsFTSock,
	erofsStatTypeLnk:  erofsFTSymlink,
}

var goTypeToEROFSStat = map[fs.FileMode]uint16{
	0:                                 erofsStatTypeReg,
	fs.ModeDir:                        erofsStatTypeDir,
	fs.ModeSymlink:                    erofsStatTypeLnk,
	fs.ModeDevice | fs.ModeCharDevice: erofsStatTypeChr,
	fs.ModeDevice:                     erofsStatTypeBlk,
	fs.ModeNamedPipe:                  erofsStatTypeFifo,
	fs.ModeSocket:                     erofsStatTypeSock,
}

var erofsStatToGoType = map[uint16]fs.FileMode{
	erofsStatTypeReg:  0,
	erofsStatTypeDir:  fs.ModeDir,
	erofsStatTypeLnk:  fs.ModeSymlink,
	erofsStatTypeChr:  fs.ModeDevice | fs.ModeCharDevice,
	erofsStatTypeBlk:  fs.ModeDevice,
	erofsStatTypeFifo: fs.ModeNamedPipe,
	erofsStatTypeSock: fs.ModeSocket,
}

func erofsModeToFT(mode uint16) uint8 {
	return erofsTypeToFT[mode&erofsStatTypeMask]
}

func goModeToEROFSMode(m fs.FileMode) uint16 {
	mode := uint16(m.Perm()) | goTypeToEROFSStat[m.Type()]
	if m&fs.ModeSetuid != 0 {
		mode |= erofsStatISUID
	}
	if m&fs.ModeSetgid != 0 {
		mode |= erofsStatISGID
	}
	if m&fs.ModeSticky != 0 {
		mode |= erofsStatISVTX
	}
	return mode
}

func erofsModeToGoMode(mode uint16) fs.FileMode {
	m := fs.FileMode(mode & 0o777)
	if ft, ok := erofsStatToGoType[mode&erofsStatTypeMask]; ok {
		m |= ft
	} else {
		m |= fs.ModeIrregular
	}
	if mode&erofsStatISUID != 0 {
		m |= fs.ModeSetuid
	}
	if mode&erofsStatISGID != 0 {
		m |= fs.ModeSetgid
	}
	if mode&erofsStatISVTX != 0 {
		m |= fs.ModeSticky
	}
	return m
}

func alignUp(n, align int) int {
	if rem := n % align; rem != 0 {
		return n + (align - rem)
	}
	return n
}

func blocksForBytes(size uint64) uint32 {
	if size == 0 {
		return 0
	}
	return uint32((size + erofsBlockSize - 1) / erofsBlockSize)
}
