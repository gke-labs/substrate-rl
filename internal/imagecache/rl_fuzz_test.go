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

// FORK-ONLY(substrate-rl): fuzz targets for internal/imagecache.

package imagecache

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"go.ate.dev/substrate/internal/leakcheck"
)

type memWriteSeeker struct {
	buf []byte
	pos int
}

func (m *memWriteSeeker) Write(p []byte) (int, error) {
	end := m.pos + len(p)
	if end > len(m.buf) {
		grown := make([]byte, end)
		copy(grown, m.buf)
		m.buf = grown
	}
	copy(m.buf[m.pos:end], p)
	m.pos = end
	return len(p), nil
}

func (m *memWriteSeeker) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = int64(m.pos) + offset
	case io.SeekEnd:
		next = int64(len(m.buf)) + offset
	default:
		return 0, errors.New("invalid whence")
	}
	if next < 0 {
		return 0, errors.New("negative seek")
	}
	m.pos = int(next)
	return next, nil
}

func buildSeedEROFSImage(tb testing.TB) []byte {
	tb.Helper()
	root := newEROFSDir("", erofsStatTypeDir|0o755, 0, 0)
	etc := newEROFSDir("etc", erofsStatTypeDir|0o755, 0, 0)
	etc.xattrs = map[string][]byte{"user.tag": []byte("seed")}
	passwd := []byte("root:x:0:0:root:/root:/bin/sh\n")
	etc.setChild(&erofsNode{
		name:      "passwd",
		mode:      erofsStatTypeReg | 0o644,
		size:      uint64(len(passwd)),
		dataBytes: passwd,
		xattrs:    map[string][]byte{"user.a": []byte("1234")},
	})
	big := bytes.Repeat([]byte("A"), erofsBlockSize+37)
	etc.setChild(&erofsNode{
		name:      "big",
		mode:      erofsStatTypeReg | 0o644,
		uid:       70000, // forces extended inode
		mtime:     1700000000,
		size:      uint64(len(big)),
		dataBytes: big,
	})
	etc.setChild(&erofsNode{
		name:    "link",
		mode:    erofsStatTypeLnk | 0o777,
		size:    uint64(len("/etc/passwd")),
		symlink: "/etc/passwd",
	})
	etc.setChild(&erofsNode{
		name: "pipe",
		mode: erofsStatTypeFifo | 0o600,
	})
	root.setChild(etc)

	var ws memWriteSeeker
	if _, err := writeEROFS(&ws, root, erofsWriteOptions{uuid: deterministicUUID("fuzz-seed")}); err != nil {
		tb.Fatalf("writeEROFS seed: %v", err)
	}
	return ws.buf
}

func buildSeedChunkedEROFSImage(tb testing.TB) []byte {
	tb.Helper()
	root := newEROFSDir("", erofsStatTypeDir|0o755, 0, 0)
	root.setChild(&erofsNode{
		name:     "chunked",
		mode:     erofsStatTypeReg | 0o644,
		size:     erofsBlockSize + 16,
		chunkRef: &erofsChunkRef{DeviceID: 1, StartBlk: 0},
	})
	var ws memWriteSeeker
	if _, err := writeEROFS(&ws, root, erofsWriteOptions{
		devices: []erofsDevice{{Tag: "layer0", Blocks: 2}},
		uuid:    deterministicUUID("fuzz-chunked"),
	}); err != nil {
		tb.Fatalf("writeEROFS chunked seed: %v", err)
	}
	return append(ws.buf, bytes.Repeat([]byte("C"), 2*erofsBlockSize)...)
}

func FuzzEROFSReader(f *testing.F) {
	seed := buildSeedEROFSImage(f)
	chunked := buildSeedChunkedEROFSImage(f)
	f.Add(seed, "etc/passwd")
	f.Add(seed, "etc/link")
	f.Add(seed, "etc/big")
	f.Add(seed, "etc/../../etc/passwd")
	f.Add(seed, "etc/pipe")
	f.Add(chunked, "chunked")
	f.Add([]byte{}, "etc/passwd")

	const maxFuzzReadBytes = 1 << 20
	const maxFuzzNodes = 64

	f.Fuzz(func(t *testing.T, data []byte, rel string) {
		if len(data) > 512<<10 || len(rel) > 1024 {
			return
		}
		img, err := openEROFS(bytes.NewReader(data))
		if err != nil {
			return
		}
		// readFile is the production entry point for untrusted LAYER_FORM_EROFS
		// images and enforces its own size, hop, and step bounds.
		if got, err := img.readFile(rel, maxFuzzReadBytes); err == nil {
			if uint64(len(got)) > maxFuzzReadBytes {
				t.Fatalf("readFile returned %d bytes, exceeding maxBytes %d", len(got), maxFuzzReadBytes)
			}
		}

		// Exercise readInode (including xattrs), readDir, and readInodeBytes
		// with a caller-side size and visited-nid cap. Unbounded readInodeBytes
		// and cyclic walkAll are tracked separately in rl_bug_repro_test.go.
		seen := map[uint64]bool{}
		queue := []uint64{uint64(img.sb.RootNid)}
		for len(queue) > 0 && len(seen) < maxFuzzNodes {
			nid := queue[0]
			queue = queue[1:]
			if seen[nid] {
				continue
			}
			seen[nid] = true
			in, err := img.readInode(nid)
			if err != nil || in.size > maxFuzzReadBytes {
				continue
			}
			if in.mode&erofsStatTypeMask == erofsStatTypeDir {
				items, err := img.readDir(in)
				if err != nil {
					continue
				}
				for _, it := range items {
					if it.name != "." && it.name != ".." && len(queue) < maxFuzzNodes {
						queue = append(queue, it.nid)
					}
				}
			} else {
				_, _ = img.readInodeBytes(in)
			}
		}
	})
}

func FuzzEROFSWriterAndVMDK(f *testing.F) {
	f.Add("etc/hosts", []byte("127.0.0.1 localhost\n"), "", "/var/run/app", uint32(10), uint32(0), uint32(0))
	f.Add("bin/link", []byte{}, "/etc/hosts", "/../escape", uint32(600000), uint32(70000), uint32(70001))
	f.Add("a/b/c", bytes.Repeat([]byte("Z"), erofsBlockSize+1), "", "/a/./b", uint32(0), uint32(65535), uint32(1))

	f.Fuzz(func(t *testing.T, name string, payload []byte, symlink, extraDir string, blocks, uid, gid uint32) {
		if len(name) > 512 || len(payload) > 32<<10 || len(symlink) > 4096 || len(extraDir) > 512 {
			return
		}

		// Keep each component within Linux NAME_MAX, NUL-free, and within
		// readFile's path-step cap; oversized dirent names are tracked in
		// rl_bug_repro_test.go.
		cleanName := strings.TrimPrefix(path.Clean("/"+name), "/")
		validName := cleanName != "" && cleanName != "." && !strings.ContainsRune(cleanName, '\x00') && strings.Count(cleanName, "/") < 200
		if validName {
			for part := range strings.SplitSeq(cleanName, "/") {
				if len(part) == 0 || len(part) > 255 {
					validName = false
					break
				}
			}
		}
		if validName {
			dir := t.TempDir()
			dst := filepath.Join(dir, "out.erofs")
			check := leakcheck.Check(t, leakcheck.WithFDsOnly())
			err := WriteSingleDirEROFS(dst, map[string]EROFSFile{
				name: {Data: payload, Mode: 0o640, UID: uid, GID: gid, Symlink: symlink},
			})
			check()
			if err != nil {
				t.Fatalf("WriteSingleDirEROFS(%q): %v", name, err)
			}
			raw, err := os.ReadFile(dst)
			if err != nil {
				t.Fatal(err)
			}
			img, err := openEROFS(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("openEROFS round-trip: %v", err)
			}
			entries, err := img.walkAll()
			if err != nil {
				t.Fatalf("walkAll round-trip: %v", err)
			}
			found := false
			for _, e := range entries {
				if e.path == cleanName {
					found = true
					if e.inode.uid != uid || e.inode.gid != gid {
						t.Fatalf("uid/gid = %d/%d, want %d/%d", e.inode.uid, e.inode.gid, uid, gid)
					}
					if symlink != "" && e.symlink != symlink {
						t.Fatalf("symlink = %q, want %q", e.symlink, symlink)
					}
				}
			}
			if !found {
				t.Fatalf("round-trip missing entry %q", cleanName)
			}
			if symlink == "" {
				got, err := img.readFile(cleanName, uint64(len(payload))+1)
				if err != nil {
					t.Fatalf("readFile(%q): %v", cleanName, err)
				}
				if !bytes.Equal(got, payload) {
					t.Fatalf("readFile(%q) payload mismatch: len %d want %d", cleanName, len(got), len(payload))
				}
			}
		}

		// normalizeExtraDirs must only return local relative paths.
		if norm, err := normalizeExtraDirs([]string{extraDir}); err == nil {
			for _, p := range norm {
				if p == "" || filepath.IsAbs(p) || !filepath.IsLocal(p) {
					t.Fatalf("normalizeExtraDirs(%q) returned non-local %q", extraDir, p)
				}
			}
		}

		// Bound blocks so formatFlatVMDK emits at most a few hundred lines.
		boundedBlocks := blocks % (16 * (1 << 19)) // up to 32 GiB (16 extents)
		var uuid [16]byte
		binary.LittleEndian.PutUint32(uuid[0:4], blocks)
		binary.LittleEndian.PutUint32(uuid[4:8], uid)
		binary.LittleEndian.PutUint32(uuid[8:12], gid)
		extSectors := uint64(boundedBlocks) * erofsSectorsPerBlock
		desc, total := formatFlatVMDK(uuid, []vmdkExtent{
			{filename: vmdkFSMetaName, sectors: erofsSectorsPerBlock},
			{filename: "layer-deadbeef.erofs", sectors: extSectors},
		})
		if total != erofsSectorsPerBlock+extSectors {
			t.Fatalf("formatFlatVMDK total = %d, want %d", total, erofsSectorsPerBlock+extSectors)
		}
		if !bytes.Contains(desc, []byte("createType=\"twoGbMaxExtentFlat\"")) {
			t.Fatalf("formatFlatVMDK missing createType")
		}
	})
}

func buildUnpackSeedTar(f *testing.F, entries []struct {
	hdr  tar.Header
	body string
}) []byte {
	f.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := e.hdr
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(&h); err != nil {
			f.Fatalf("WriteHeader(%q): %v", h.Name, err)
		}
		if h.Typeflag == tar.TypeReg && len(e.body) > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				f.Fatalf("Write(%q): %v", h.Name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		f.Fatalf("Close tar: %v", err)
	}
	return buf.Bytes()
}

func hasSparseTarHeader(data []byte) bool {
	if bytes.Contains(data, []byte("GNU.sparse")) {
		return true
	}
	for off := 0; off+512 <= len(data); off += 512 {
		if data[off+156] == tar.TypeGNUSparse {
			return true
		}
	}
	return false
}

func FuzzUnpackLayer(f *testing.F) {
	type entry = struct {
		hdr  tar.Header
		body string
	}
	f.Add([]byte{})
	f.Add(buildUnpackSeedTar(f, []entry{
		{hdr: tar.Header{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0o755}},
		{hdr: tar.Header{Name: "etc/hosts", Typeflag: tar.TypeReg, Mode: 0o644}, body: "127.0.0.1\n"},
		{hdr: tar.Header{Name: "etc/hl", Typeflag: tar.TypeLink, Linkname: "etc/hosts"}},
		{hdr: tar.Header{Name: "etc/sym", Typeflag: tar.TypeSymlink, Linkname: "hosts"}},
		{hdr: tar.Header{Name: "etc/pipe", Typeflag: tar.TypeFifo, Mode: 0o600}},
		{hdr: tar.Header{Name: "etc/.wh.old", Typeflag: tar.TypeReg, Mode: 0o644}},
		{hdr: tar.Header{Name: "var/.wh..wh..opq", Typeflag: tar.TypeReg, Mode: 0o644}},
		{hdr: tar.Header{Name: "var/.wh..wh.plnk", Typeflag: tar.TypeDir, Mode: 0o755}},
		{hdr: tar.Header{Name: "dev/null", Typeflag: tar.TypeChar, Mode: 0o666, Devmajor: 1, Devminor: 3}},
	}))
	f.Add(buildUnpackSeedTar(f, []entry{
		{hdr: tar.Header{Name: "../escape", Typeflag: tar.TypeReg, Mode: 0o644}, body: "bad"},
	}))
	f.Add(buildUnpackSeedTar(f, []entry{
		{hdr: tar.Header{Name: "up", Typeflag: tar.TypeSymlink, Linkname: ".."}},
		{hdr: tar.Header{Name: "up/escape", Typeflag: tar.TypeReg, Mode: 0o644}, body: "bad"},
	}))
	f.Add(buildUnpackSeedTar(f, []entry{
		{hdr: tar.Header{Name: "up", Typeflag: tar.TypeSymlink, Linkname: ".."}},
		{hdr: tar.Header{Name: "up/pipe", Typeflag: tar.TypeFifo, Mode: 0o600}},
	}))
	f.Add(buildUnpackSeedTar(f, []entry{
		{hdr: tar.Header{Name: "hl", Typeflag: tar.TypeLink, Linkname: "../canary"}},
	}))
	f.Add(buildUnpackSeedTar(f, []entry{
		{hdr: tar.Header{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o000}},
		{hdr: tar.Header{Name: "d/f", Typeflag: tar.TypeReg, Mode: 0o600}, body: "x"},
		{hdr: tar.Header{Name: "d", Typeflag: tar.TypeSymlink, Linkname: "other"}},
	}))
	f.Add(buildUnpackSeedTar(f, []entry{
		{hdr: tar.Header{Name: "pipe", Typeflag: tar.TypeFifo, Mode: 0o600}},
	}))
	// Truncated header claiming a huge file size must fail without OOM.
	var huge bytes.Buffer
	tw := tar.NewWriter(&huge)
	if err := tw.WriteHeader(&tar.Header{Name: "huge", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1 << 40}); err != nil {
		f.Fatal(err)
	}
	f.Add(huge.Bytes())

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 256<<10 {
			return
		}
		// Skip PAX and legacy GNU sparse tar headers that synthesize huge zero-filled streams.
		if hasSparseTarHeader(data) {
			return
		}

		parent := t.TempDir()
		dst := filepath.Join(parent, "fs")
		if err := os.Mkdir(dst, 0o700); err != nil {
			t.Fatal(err)
		}
		canary := filepath.Join(parent, "canary")
		const canaryBody = "untouched-canary"
		if err := os.WriteFile(canary, []byte(canaryBody), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = RemoveAllWritable(dst) })

		check := leakcheck.Check(t, leakcheck.WithFDsOnly(), leakcheck.WithWatchDirs(parent))
		root, err := os.OpenRoot(dst)
		if err != nil {
			t.Fatal(err)
		}
		_, _, _ = unpackLayer(context.Background(), bytes.NewReader(data), root)
		_ = root.Close()
		check()

		got, err := os.ReadFile(canary)
		if err != nil || string(got) != canaryBody {
			t.Fatalf("canary outside dst changed: err=%v body=%q", err, got)
		}
		ci, err := os.Lstat(canary)
		if err != nil {
			t.Fatal(err)
		}
		if ci.Mode().Perm() != 0o600 {
			t.Fatalf("canary mode changed to %v", ci.Mode())
		}
		if st, ok := ci.Sys().(*syscall.Stat_t); ok && st.Nlink != 1 {
			t.Fatalf("canary hardlink count changed to %d", st.Nlink)
		}

		// Restore dir permissions to inspect and verify no device nodes were created.
		_ = filepath.WalkDir(dst, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.IsDir() {
				_ = os.Chmod(p, 0o700)
			}
			if d.Type()&os.ModeDevice != 0 {
				t.Fatalf("unpackLayer created device node at %q", p)
			}
			return nil
		})
	})
}
