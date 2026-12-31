//go:build linux && bug_repro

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

// FORK-ONLY(substrate-rl): failing reproducers for confirmed bugs in internal/imagecache.

package imagecache

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func makeLayerTar(t *testing.T, hdrs []tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range hdrs {
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type budgetReaderAt struct {
	r     io.ReaderAt
	reads int
	limit int
}

var errReadBudget = errors.New("read budget exceeded")

func (b *budgetReaderAt) ReadAt(p []byte, off int64) (int, error) {
	b.reads++
	if b.reads > b.limit {
		return 0, errReadBudget
	}
	return b.r.ReadAt(p, off)
}

// TestBugReproEROFSReaderUnboundedSizeAndCycle reproduces missing size bounds
// in readInodeBytes/readChunkBasedBytes (erofs_reader.go:211, 226, 249-254)
// and missing cycle detection in walkAll (erofs_reader.go:347-397).
func TestBugReproEROFSReaderUnboundedSizeAndCycle(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   erofsReadInode
	}{
		{
			name: "flat_plain_max_uint64",
			in:   erofsReadInode{mode: erofsStatTypeReg | 0o644, layout: erofsLayoutFlatPlain, size: math.MaxUint64},
		},
		{
			name: "flat_inline_max_uint64",
			in:   erofsReadInode{mode: erofsStatTypeReg | 0o644, layout: erofsLayoutFlatInline, size: math.MaxUint64},
		},
		{
			name: "chunk_based_max_uint64_overflow",
			in: erofsReadInode{
				mode:        erofsStatTypeReg | 0o644,
				layout:      erofsLayoutChunkBased,
				chunkFormat: uint16(erofsChunkFormatIndexes),
				chunkBits:   0,
				size:        math.MaxUint64,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			img := &erofsImage{r: bytes.NewReader(make([]byte, erofsBlockSize))}
			var panicked any
			func() {
				defer func() { panicked = recover() }()
				_, _ = img.readInodeBytes(tc.in)
			}()
			if panicked != nil {
				t.Fatalf("readInodeBytes panicked instead of returning an error: %v", panicked)
			}
		})
	}

	t.Run("walkAll_directory_cycle", func(t *testing.T) {
		root := newEROFSDir("", erofsStatTypeDir|0o755, 0, 0)
		root.setChild(newEROFSDir("loop", erofsStatTypeDir|0o755, 0, 0))
		var ws memWriteSeeker
		if _, err := writeEROFS(&ws, root, erofsWriteOptions{uuid: deterministicUUID("cycle")}); err != nil {
			t.Fatal(err)
		}
		img0, err := openEROFS(bytes.NewReader(ws.buf))
		if err != nil {
			t.Fatal(err)
		}
		rootIn, err := img0.readInode(0)
		if err != nil {
			t.Fatal(err)
		}
		// Sorted dirents are ".", "..", "loop"; point "loop" (index 2) back to nid 0.
		loopNidOff := rootIn.inlineOff + 2*erofsDirentSize
		binary.LittleEndian.PutUint64(ws.buf[loopNidOff:loopNidOff+8], 0)

		br := &budgetReaderAt{r: bytes.NewReader(ws.buf), limit: 1000}
		img, err := openEROFS(br)
		if err != nil {
			t.Fatal(err)
		}
		_, err = img.walkAll()
		if errors.Is(err, errReadBudget) {
			t.Fatalf("walkAll did not detect directory cycle; exceeded %d reads on a 2-inode image", br.limit)
		}
		if err == nil {
			t.Fatal("walkAll succeeded on cyclic directory image")
		}
	})
}

// TestBugReproEROFSWriterAndVMDKBounds reproduces unchecked integer truncation
// in blocksForBytes/assignDataBlocks (erofs_format.go:264, erofs_writer.go:461),
// assignTempLayerIDs (vmdk.go:779), and oversized dirent names in
// WriteSingleDirEROFS (erofs_writer.go:824-826).
func TestBugReproEROFSWriterAndVMDKBounds(t *testing.T) {
	t.Run("assignDataBlocks_truncates_16TiB_file", func(t *testing.T) {
		root := newEROFSDir("", erofsStatTypeDir|0o755, 0, 0)
		root.setChild(&erofsNode{
			name: "huge",
			mode: erofsStatTypeReg | 0o644,
			size: uint64(1) << 44, // 2^32 * 4096 bytes -> blocksForBytes wraps to 0
		})
		w := &erofsWriter{}
		if err := w.plan(root); err == nil {
			t.Fatalf("plan accepted 16 TiB file with totalBlocks=%d (blocksForBytes wrapped to %d)", w.totalBlocks, blocksForBytes(uint64(1)<<44))
		}
	})

	t.Run("assignTempLayerIDs_wraps_uint16", func(t *testing.T) {
		const n = math.MaxUint16 + 1
		hexes := make([]string, n)
		ensured := make(map[string]ensuredLayerEROFS, n)
		for i := range n {
			h := fmt.Sprintf("%05x", i)
			hexes[i] = h
			ensured[h] = ensuredLayerEROFS{hex: h, blocks: 1}
		}
		ids, _ := assignTempLayerIDs(hexes, ensured)
		if got := ids[hexes[n-1]]; got == 0 {
			t.Fatalf("assignTempLayerIDs wrapped layer %d device ID to 0 (fsmeta)", n)
		}
	})

	t.Run("writeSingleDirEROFS_oversized_name_corrupts_dirent", func(t *testing.T) {
		longName := strings.Repeat("a", erofsBlockSize)
		dst := filepath.Join(t.TempDir(), "long.erofs")
		if err := WriteSingleDirEROFS(dst, map[string]EROFSFile{longName: {Data: []byte("x")}}); err != nil {
			return
		}
		raw, err := os.ReadFile(dst)
		if err != nil {
			t.Fatal(err)
		}
		img, err := openEROFS(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("openEROFS: %v", err)
		}
		if _, err := img.walkAll(); err != nil {
			t.Fatalf("WriteSingleDirEROFS succeeded on %d-byte name, producing unreadable image: %v", len(longName), err)
		}
	})
}

// TestBugReproUnpackLayerWhiteoutDotDot reproduces unpackLayer accepting
// ".wh..." whiteout entries whose stripped target is ".." (unpack.go:197-201).
func TestBugReproUnpackLayerWhiteoutDotDot(t *testing.T) {
	dst := t.TempDir()
	root, err := os.OpenRoot(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	data := makeLayerTar(t, []tar.Header{
		{Name: ".wh...", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "a/b/.wh...", Typeflag: tar.TypeReg, Mode: 0o644},
	})
	wh, _, err := unpackLayer(context.Background(), bytes.NewReader(data), root)
	if err != nil {
		return
	}
	if slices.Contains(wh.Whiteouts, "..") || slices.Contains(wh.Whiteouts, "a") {
		t.Fatalf("unpackLayer recorded traversal whiteouts: %v", wh.Whiteouts)
	}
}
