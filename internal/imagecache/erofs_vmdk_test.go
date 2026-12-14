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
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

type testTarEntry struct {
	name     string
	typeflag byte
	body     []byte
	mode     int64
	linkname string
	modTime  time.Time
}

func makeLayerInPool(t *testing.T, store *Store, entries []testTarEntry) (string, v1.Hash) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			if e.typeflag == tar.TypeDir {
				mode = 0o755
			} else {
				mode = 0o644
			}
		}
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: e.typeflag,
			Size:     int64(len(e.body)),
			Mode:     mode,
			Linkname: e.linkname,
			ModTime:  e.modTime,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if len(e.body) > 0 {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	diffID := v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(sum[:])}
	layerDir := store.layerDir(diffID)
	fsDir := filepath.Join(layerDir, layerFSDirName)
	if err := os.MkdirAll(fsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(fsDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	wh, _, err := unpackLayer(context.Background(), bytes.NewReader(buf.Bytes()), root)
	if err != nil {
		t.Fatalf("unpackLayer: %v", err)
	}
	whBytes, err := json.Marshal(wh)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(layerDir, layerWhiteoutsFileName), whBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(layerDir, layerSizeFileName), []byte(strconv.Itoa(buf.Len())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return layerDir, diffID
}

// parsedVMDKExtent mirrors Firecracker's VmdkImplicitOpenGate constraints.
type parsedVMDKExtent struct {
	access        string
	sectors       uint64
	filename      string
	offsetSectors uint64
	file          *os.File
}

type vmdkVirtualDisk struct {
	extents      []parsedVMDKExtent
	totalSectors uint64
}

func (d *vmdkVirtualDisk) Close() {
	for _, e := range d.extents {
		_ = e.file.Close()
	}
}

func (d *vmdkVirtualDisk) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("negative offset %d", off)
	}
	totalBytes := int64(d.totalSectors) * erofsSectorSize
	if off >= totalBytes {
		return 0, io.EOF
	}
	var readTotal int
	for len(p) > 0 && off < totalBytes {
		var cur int64
		matched := false
		for _, ext := range d.extents {
			extBytes := int64(ext.sectors) * erofsSectorSize
			if off >= cur && off < cur+extBytes {
				within := off - cur
				avail := extBytes - within
				n := min(int64(len(p)), avail)
				got, err := ext.file.ReadAt(p[:n], int64(ext.offsetSectors)*erofsSectorSize+within)
				readTotal += got
				if err != nil && err != io.EOF {
					return readTotal, err
				}
				p = p[got:]
				off += int64(got)
				matched = true
				break
			}
			cur += extBytes
		}
		if !matched {
			return readTotal, io.EOF
		}
	}
	return readTotal, nil
}

// openAndValidateFlatVMDK parses a VMDK descriptor enforcing Firecracker's
// VmdkImplicitOpenGate rules (bare regular-file direct children, RDONLY FLAT).
func openAndValidateFlatVMDK(t *testing.T, vmdkPath string) *vmdkVirtualDisk {
	t.Helper()
	raw, err := os.ReadFile(vmdkPath)
	if err != nil {
		t.Fatalf("reading vmdk %q: %v", vmdkPath, err)
	}
	dir := filepath.Dir(vmdkPath)
	disk := &vmdkVirtualDisk{}
	foundCreateType := false
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if line == `createType="twoGbMaxExtentFlat"` {
			foundCreateType = true
			continue
		}
		if strings.HasPrefix(line, "RDONLY ") {
			parts := strings.Fields(line)
			if len(parts) != 5 || parts[2] != "FLAT" {
				t.Fatalf("unexpected extent line: %q", line)
			}
			sectors, err := strconv.ParseUint(parts[1], 10, 64)
			if err != nil {
				t.Fatalf("invalid sectors in %q: %v", line, err)
			}
			fname := strings.Trim(parts[3], `"`)
			if fname == "" || strings.Contains(fname, "/") || strings.Contains(fname, "..") || filepath.Base(fname) != fname {
				t.Fatalf("extent %q violates VmdkImplicitOpenGate direct-child rule", fname)
			}
			offSec, err := strconv.ParseUint(parts[4], 10, 64)
			if err != nil {
				t.Fatalf("invalid offset in %q: %v", line, err)
			}
			extPath := filepath.Join(dir, fname)
			fi, err := os.Lstat(extPath)
			if err != nil {
				t.Fatalf("lstat extent %q: %v", extPath, err)
			}
			if !fi.Mode().IsRegular() {
				t.Fatalf("extent %q is not a regular file (mode=%v)", extPath, fi.Mode())
			}
			if fi.Size()%erofsBlockSize != 0 {
				t.Fatalf("extent %q size %d is not 4KiB block-aligned", extPath, fi.Size())
			}
			if uint64(fi.Size()) < (offSec+sectors)*erofsSectorSize {
				t.Fatalf("extent %q size %d smaller than mapped sectors %d+%d", extPath, fi.Size(), offSec, sectors)
			}
			f, err := os.Open(extPath)
			if err != nil {
				t.Fatalf("open extent %q: %v", extPath, err)
			}
			disk.extents = append(disk.extents, parsedVMDKExtent{
				access:        parts[0],
				sectors:       sectors,
				filename:      fname,
				offsetSectors: offSec,
				file:          f,
			})
			disk.totalSectors += sectors
		}
	}
	if !foundCreateType {
		t.Fatalf("vmdk descriptor missing createType=\"twoGbMaxExtentFlat\":\n%s", raw)
	}
	if len(disk.extents) == 0 {
		t.Fatalf("vmdk descriptor has no extents:\n%s", raw)
	}
	return disk
}

func TestEnsureVMDKMultiLayerMergeAndBinaryLayout(t *testing.T) {
	ctx := context.Background()
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	ts := time.Unix(1700000000, 0)
	bigPayload := bytes.Repeat([]byte("0123456789abcdef"), 600) // 9600 bytes (> 2 blocks)

	// Base layer: files, /tmp 1777, symlink, hardlinks, multi-block dir (>200 entries), dash name (< '.').
	baseEntries := []testTarEntry{
		{name: "tmp/", typeflag: tar.TypeDir, mode: 0o1777, modTime: ts},
		{name: "etc/", typeflag: tar.TypeDir, mode: 0o755, modTime: ts},
		{name: "etc/keep.conf", typeflag: tar.TypeReg, body: []byte("keep=1\n"), mode: 0o644, modTime: ts},
		{name: "etc/drop.conf", typeflag: tar.TypeReg, body: []byte("drop=1\n"), mode: 0o644, modTime: ts},
		{name: "etc/big.bin", typeflag: tar.TypeReg, body: bigPayload, mode: 0o644, modTime: ts},
		{name: "etc/empty", typeflag: tar.TypeReg, body: nil, mode: 0o644, modTime: ts},
		{name: "opq/", typeflag: tar.TypeDir, mode: 0o755, modTime: ts},
		{name: "opq/old.txt", typeflag: tar.TypeReg, body: []byte("old"), mode: 0o644, modTime: ts},
		{name: "links/", typeflag: tar.TypeDir, mode: 0o755, modTime: ts},
		{name: "links/a", typeflag: tar.TypeReg, body: []byte("shared-ab"), mode: 0o644, modTime: ts},
		{name: "links/b", typeflag: tar.TypeLink, linkname: "links/a"},
		{name: "links/c", typeflag: tar.TypeReg, body: []byte("shared-cd"), mode: 0o644, modTime: ts},
		{name: "links/d", typeflag: tar.TypeLink, linkname: "links/c"},
		{name: "sym", typeflag: tar.TypeSymlink, linkname: "/etc/keep.conf"},
		{name: "-leading-dash", typeflag: tar.TypeReg, body: []byte("sorts-before-dot"), mode: 0o644, modTime: ts},
		{name: "many/", typeflag: tar.TypeDir, mode: 0o755, modTime: ts},
	}
	for i := range 220 {
		baseEntries = append(baseEntries, testTarEntry{
			name:     fmt.Sprintf("many/entry-%03d-with-longer-name-for-multiblock", i),
			typeflag: tar.TypeReg,
			body:     []byte(fmt.Sprintf("v%d", i)),
			mode:     0o644,
			modTime:  ts,
		})
	}
	baseDir, baseHash := makeLayerInPool(t, store, baseEntries)

	// Upper layer: whiteout etc/drop.conf, opaque opq/, implicit /tmp child (must preserve 01777!),
	// overwrite links/c (must promote links/d to primary!), add new file.
	upperEntries := []testTarEntry{
		{name: "etc/.wh.drop.conf", typeflag: tar.TypeReg},
		{name: "opq/", typeflag: tar.TypeDir, mode: 0o750, modTime: ts},
		{name: "opq/.wh..wh..opq", typeflag: tar.TypeReg},
		{name: "opq/new.txt", typeflag: tar.TypeReg, body: []byte("fresh"), mode: 0o644, modTime: ts},
		{name: "tmp/marker", typeflag: tar.TypeReg, body: []byte("in-tmp"), mode: 0o644, modTime: ts},
		{name: "links/c", typeflag: tar.TypeReg, body: []byte("replaced-c"), mode: 0o644, modTime: ts},
	}
	upperDir, upperHash := makeLayerInPool(t, store, upperEntries)

	// Metadata-only top layer: only removes a file (contributes 0 data blocks -> omitted from device table).
	metaOnlyDir, _ := makeLayerInPool(t, store, []testTarEntry{
		{name: "many/.wh.entry-000-with-longer-name-for-multiblock", typeflag: tar.TypeReg},
	})

	spec, err := store.EnsureVMDK(ctx, []string{baseDir, upperDir, metaOnlyDir}, []string{"/run/ate", "/workspace/app", "/tmp"})
	if err != nil {
		t.Fatalf("EnsureVMDK: %v", err)
	}
	if spec.Key == "" || spec.ManifestDigest == "" || spec.FSMetaDigest == "" {
		t.Fatalf("incomplete VMDKSpec: %+v", spec)
	}
	if len(spec.LayerDigests) != 2 {
		t.Fatalf("LayerDigests count = %d, want 2 (empty top layer compacted out)", len(spec.LayerDigests))
	}

	// Validate VMDK descriptor against Firecracker's VmdkImplicitOpenGate rules.
	disk := openAndValidateFlatVMDK(t, spec.Path)
	defer disk.Close()
	if disk.totalSectors != spec.TotalSectors {
		t.Fatalf("VMDK total sectors = %d, spec says %d", disk.totalSectors, spec.TotalSectors)
	}
	if len(disk.extents) != 3 {
		t.Fatalf("VMDK extents = %d, want 3 (fsmeta + 2 data layers)", len(disk.extents))
	}

	// Verify exact Linux 6.18 EROFS superblock & device-table flatdev layout.
	img, err := openEROFS(disk)
	if err != nil {
		t.Fatalf("openEROFS on flattened VMDK: %v", err)
	}
	if img.sb.FeatureIncompat != (erofsFeatureIncompatChunkedFile | erofsFeatureIncompatDeviceTable) {
		t.Fatalf("FeatureIncompat = %#x, want %#x", img.sb.FeatureIncompat, erofsFeatureIncompatChunkedFile|erofsFeatureIncompatDeviceTable)
	}
	if img.sb.ExtraDevices != 2 {
		t.Fatalf("ExtraDevices = %d, want 2", img.sb.ExtraDevices)
	}
	if img.sb.DevtSlotOff != erofsDevtSlotOff || int(img.sb.DevtSlotOff)*erofsDevtSlotSize != 1152 {
		t.Fatalf("DevtSlotOff = %d (byte off %d), want 9 (byte off 1152)", img.sb.DevtSlotOff, int(img.sb.DevtSlotOff)*erofsDevtSlotSize)
	}
	wantUni0 := img.sb.Blocks
	if img.devices[0].UniAddrLo != wantUni0 {
		t.Fatalf("device[0].UniAddrLo = %d, want %d", img.devices[0].UniAddrLo, wantUni0)
	}
	if string(img.devices[0].Tag[:]) != baseHash.Hex {
		t.Fatalf("device[0].Tag = %q, want %q", string(img.devices[0].Tag[:]), baseHash.Hex)
	}
	wantUni1 := wantUni0 + img.devices[0].BlocksLo
	if img.devices[1].UniAddrLo != wantUni1 {
		t.Fatalf("device[1].UniAddrLo = %d, want %d", img.devices[1].UniAddrLo, wantUni1)
	}
	if string(img.devices[1].Tag[:]) != upperHash.Hex {
		t.Fatalf("device[1].Tag = %q, want %q", string(img.devices[1].Tag[:]), upperHash.Hex)
	}

	// Walk the entire merged filesystem via the flattened VMDK virtual disk!
	entries, err := img.walkAll()
	if err != nil {
		t.Fatalf("walkAll on flattened VMDK: %v", err)
	}
	byPath := make(map[string]erofsReadEntry, len(entries))
	for _, e := range entries {
		byPath[e.path] = e
	}

	readFile := func(p string) []byte {
		t.Helper()
		ent, ok := byPath[p]
		if !ok {
			t.Fatalf("missing expected path %q", p)
		}
		b, err := img.readInodeBytes(ent.inode)
		if err != nil {
			t.Fatalf("reading %q: %v", p, err)
		}
		return b
	}

	// Verify file contents across both layers.
	if got := string(readFile("etc/keep.conf")); got != "keep=1\n" {
		t.Errorf("etc/keep.conf = %q, want keep=1\\n", got)
	}
	if !bytes.Equal(readFile("etc/big.bin"), bigPayload) {
		t.Errorf("etc/big.bin content mismatch")
	}
	if got := readFile("etc/empty"); len(got) != 0 {
		t.Errorf("etc/empty len = %d, want 0", len(got))
	}
	if got := string(readFile("-leading-dash")); got != "sorts-before-dot" {
		t.Errorf("-leading-dash = %q", got)
	}
	if got := string(readFile("opq/new.txt")); got != "fresh" {
		t.Errorf("opq/new.txt = %q, want fresh", got)
	}
	if got := string(readFile("tmp/marker")); got != "in-tmp" {
		t.Errorf("tmp/marker = %q", got)
	}

	// Verify whiteouts and opaque directory cleared lower entries.
	for _, gone := range []string{"etc/drop.conf", "opq/old.txt", "many/entry-000-with-longer-name-for-multiblock"} {
		if _, exists := byPath[gone]; exists {
			t.Errorf("whited-out path %q still exists in fsmeta.erofs", gone)
		}
	}

	// Verify implicit dir repair: /tmp must keep sticky 01777 despite upper layer's implicit parent and ExtraDirs.
	tmpMode := erofsModeToGoMode(byPath["tmp"].inode.mode)
	if tmpMode.Perm() != 0o777 || tmpMode&os.ModeSticky == 0 {
		t.Errorf("/tmp mode = %v, want sticky 01777", tmpMode)
	}
	// Verify opaque dir took upper layer's declared 0750 mode.
	if opqPerm := erofsModeToGoMode(byPath["opq"].inode.mode).Perm(); opqPerm != 0o750 {
		t.Errorf("/opq perm = %o, want 0750", opqPerm)
	}

	// Verify symlink.
	if byPath["sym"].symlink != "/etc/keep.conf" {
		t.Errorf("sym target = %q, want /etc/keep.conf", byPath["sym"].symlink)
	}

	// Verify surviving hardlink pair (links/a & links/b share nid and nlink=2).
	la, lb := byPath["links/a"], byPath["links/b"]
	if la.inode.nid != lb.inode.nid || la.inode.nlink != 2 {
		t.Errorf("links/a (nid=%d nlink=%d) vs links/b (nid=%d nlink=%d): want shared nid and nlink=2",
			la.inode.nid, la.inode.nlink, lb.inode.nid, lb.inode.nlink)
	}
	if got := string(readFile("links/b")); got != "shared-ab" {
		t.Errorf("links/b = %q, want shared-ab", got)
	}

	// Verify promoted hardlink (links/c overwritten by upper, links/d survives with base data and nlink=1).
	if got := string(readFile("links/c")); got != "replaced-c" {
		t.Errorf("links/c = %q, want replaced-c", got)
	}
	if got := string(readFile("links/d")); got != "shared-cd" {
		t.Errorf("links/d = %q, want shared-cd", got)
	}
	if byPath["links/d"].inode.nlink != 1 {
		t.Errorf("links/d nlink = %d, want 1", byPath["links/d"].inode.nlink)
	}

	// Verify multi-block directory (>200 entries) surviving entries.
	if got := string(readFile("many/entry-219-with-longer-name-for-multiblock")); got != "v219" {
		t.Errorf("many/entry-219 = %q, want v219", got)
	}

	// Verify ExtraDirs created.
	for _, ed := range []string{"run", "run/ate", "workspace", "workspace/app"} {
		ent, ok := byPath[ed]
		if !ok || ent.inode.mode&erofsStatTypeMask != erofsStatTypeDir {
			t.Errorf("extra dir %q missing or not a dir", ed)
		}
	}
}

func TestEnsureVMDKCrossNodeDeterminism(t *testing.T) {
	ctx := context.Background()
	ts := time.Unix(1700001234, 0)
	entries1 := []testTarEntry{
		{name: "dir/", typeflag: tar.TypeDir, mode: 0o755, modTime: ts},
		{name: "dir/file.txt", typeflag: tar.TypeReg, body: []byte("hello world"), mode: 0o644, modTime: ts},
		{name: "link", typeflag: tar.TypeSymlink, linkname: "dir/file.txt"},
	}
	entries2 := []testTarEntry{
		{name: "dir/.wh.missing", typeflag: tar.TypeReg},
		{name: "sub/added.txt", typeflag: tar.TypeReg, body: []byte("added"), mode: 0o640, modTime: ts},
	}

	storeA, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l1A, _ := makeLayerInPool(t, storeA, entries1)
	l2A, _ := makeLayerInPool(t, storeA, entries2)
	// Simulate differing host clock mtimes on root & implicit dirs between Node A and Node B.
	oldTime := time.Unix(1600000000, 0)
	_ = os.Chtimes(filepath.Join(l2A, layerFSDirName, "sub"), oldTime, oldTime)
	// Simulate an empty implicit dir created by FinalizeLayer on Node A only.
	_ = os.MkdirAll(filepath.Join(l2A, layerFSDirName, "dir"), 0o755)
	specA, err := storeA.EnsureVMDK(ctx, []string{l1A, l2A}, []string{"/b", "/a"})
	if err != nil {
		t.Fatalf("EnsureVMDK A: %v", err)
	}

	storeB, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l1B, _ := makeLayerInPool(t, storeB, entries1)
	l2B, _ := makeLayerInPool(t, storeB, entries2)
	// ExtraDirs passed in different order with duplicate must canonicalize identically.
	specB, err := storeB.EnsureVMDK(ctx, []string{l1B, l2B}, []string{"/a/", "/b", "/a"})
	if err != nil {
		t.Fatalf("EnsureVMDK B: %v", err)
	}

	if specA.Key != specB.Key || specA.ManifestDigest != specB.ManifestDigest || specA.FSMetaDigest != specB.FSMetaDigest || !slices.Equal(specA.LayerDigests, specB.LayerDigests) {
		t.Fatalf("cross-node VMDK specs diverged:\nA=%+v\nB=%+v", specA, specB)
	}
	fsA, err := os.ReadFile(filepath.Join(filepath.Dir(specA.Path), vmdkFSMetaName))
	if err != nil {
		t.Fatal(err)
	}
	fsB, err := os.ReadFile(filepath.Join(filepath.Dir(specB.Path), vmdkFSMetaName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(fsA, fsB) {
		t.Fatalf("fsmeta.erofs bytes differ across nodes (%d vs %d bytes)", len(fsA), len(fsB))
	}
}

func TestWriteSingleDirEROFS(t *testing.T) {
	dir := t.TempDir()
	outA := filepath.Join(dir, "etcA.erofs")
	outB := filepath.Join(dir, "etcB.erofs")
	files := map[string]EROFSFile{
		"proc":            {Mode: os.ModeDir | 0o755},
		"sys":             {Mode: os.ModeDir},
		"dev":             {Mode: os.ModeDir | 0o755},
		"tmp":             {Mode: os.ModeDir | os.ModeSticky | 0o777, UID: 0, GID: 0},
		"run/ate":         {Mode: os.ModeDir | 0o750, UID: 1000, GID: 1000},
		"etc/resolv.conf": {Data: []byte("nameserver 169.254.17.1\n"), Mode: 0o644},
		"etc/hosts":       {Data: []byte("127.0.0.1 localhost\n169.254.17.2 actor\n")},
		"bin/sh":          {Symlink: "/usr/bin/dash"},
	}
	if err := WriteSingleDirEROFS(outA, files); err != nil {
		t.Fatalf("WriteSingleDirEROFS A: %v", err)
	}
	if err := WriteSingleDirEROFS(outB, files); err != nil {
		t.Fatalf("WriteSingleDirEROFS B: %v", err)
	}
	rawA, _ := os.ReadFile(outA)
	rawB, _ := os.ReadFile(outB)
	if !bytes.Equal(rawA, rawB) {
		t.Fatal("WriteSingleDirEROFS is not deterministic")
	}

	f, err := os.Open(outA)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := openEROFS(f)
	if err != nil {
		t.Fatalf("openEROFS: %v", err)
	}
	entries, err := img.walkAll()
	if err != nil {
		t.Fatalf("walkAll: %v", err)
	}
	byPath := make(map[string]erofsReadEntry, len(entries))
	for _, e := range entries {
		byPath[e.path] = e
	}
	for _, d := range []string{"proc", "sys", "dev", "tmp", "run", "run/ate", "etc", "bin"} {
		ent, ok := byPath[d]
		if !ok || ent.inode.mode&erofsStatTypeMask != erofsStatTypeDir {
			t.Errorf("dir %q missing or not a directory (got %+v)", d, ent)
		}
	}
	if perm := erofsModeToGoMode(byPath["sys"].inode.mode).Perm(); perm != 0o755 {
		t.Errorf("bare ModeDir sys perm = %o, want 0755", perm)
	}
	if m := erofsModeToGoMode(byPath["tmp"].inode.mode); m.Perm() != 0o777 || m&os.ModeSticky == 0 {
		t.Errorf("tmp mode = %v, want sticky 01777", m)
	}
	if ent := byPath["run/ate"]; ent.inode.uid != 1000 || ent.inode.gid != 1000 || erofsModeToGoMode(ent.inode.mode).Perm() != 0o750 {
		t.Errorf("run/ate attrs mismatch: uid=%d gid=%d mode=%v", ent.inode.uid, ent.inode.gid, erofsModeToGoMode(ent.inode.mode))
	}
	resolv, err := img.readInodeBytes(byPath["etc/resolv.conf"].inode)
	if err != nil || string(resolv) != "nameserver 169.254.17.1\n" {
		t.Errorf("etc/resolv.conf = %q, %v", resolv, err)
	}
	if byPath["bin/sh"].symlink != "/usr/bin/dash" {
		t.Errorf("bin/sh symlink = %q, want /usr/bin/dash", byPath["bin/sh"].symlink)
	}
}

func TestEROFSXattrsRoundTrip(t *testing.T) {
	root := newEROFSDir("", erofsStatTypeDir|0o755, 0, 0)
	file := &erofsNode{
		name:      "ping",
		mode:      erofsStatTypeReg | 0o755,
		size:      4,
		dataBytes: []byte("elf!"),
		xattrs: map[string][]byte{
			"security.capability": {0x01, 0x00, 0x00, 0x02},
			"user.hello":          []byte("world"),
		},
	}
	root.setChild(file)

	var tmpPath = filepath.Join(t.TempDir(), "xattr.erofs")
	f, err := os.Create(tmpPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writeEROFS(f, root, erofsWriteOptions{noInlineRegData: true}); err != nil {
		f.Close()
		t.Fatalf("writeEROFS: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close xattr.erofs: %v", err)
	}
	f2, err := os.Open(tmpPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()
	img, err := openEROFS(f2)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := img.walkAll()
	if err != nil {
		t.Fatal(err)
	}
	var got erofsReadEntry
	for _, e := range entries {
		if e.path == "ping" {
			got = e
		}
	}
	if string(got.inode.xattrs["user.hello"]) != "world" {
		t.Errorf("user.hello = %q, want world", got.inode.xattrs["user.hello"])
	}
	if !bytes.Equal(got.inode.xattrs["security.capability"], []byte{0x01, 0x00, 0x00, 0x02}) {
		t.Errorf("security.capability = %x", got.inode.xattrs["security.capability"])
	}
	b, err := img.readInodeBytes(got.inode)
	if err != nil || string(b) != "elf!" {
		t.Errorf("ping data = %q, %v", b, err)
	}
}

func TestFormatFlatVMDKSplitsOverTwoGiB(t *testing.T) {
	extents := []vmdkExtent{
		{filename: "fsmeta.erofs", sectors: 16},
		{filename: "layer-big.erofs", sectors: twoGbMaxExtentSectors + 64},
	}
	desc, total := formatFlatVMDK(deterministicUUID("big"), extents)
	if total != 16+twoGbMaxExtentSectors+64 {
		t.Fatalf("totalSectors = %d, want %d", total, 16+twoGbMaxExtentSectors+64)
	}
	s := string(desc)
	for _, want := range []string{
		`RDONLY 16 FLAT "fsmeta.erofs" 0`,
		fmt.Sprintf(`RDONLY %d FLAT "layer-big.erofs" 0`, twoGbMaxExtentSectors),
		fmt.Sprintf(`RDONLY 64 FLAT "layer-big.erofs" %d`, twoGbMaxExtentSectors),
	} {
		if !strings.Contains(s, want) {
			t.Errorf("descriptor missing %q:\n%s", want, s)
		}
	}
}

func TestEnsureBundleVMDKAndGCIntegration(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	cacheDir := filepath.Join(base, "cache")
	actorsDir := filepath.Join(base, "actors")
	store, err := New(cacheDir, WithActorsDir(actorsDir), WithMinAge(time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	layerDir, layerHash := makeLayerInPool(t, store, []testTarEntry{
		{name: "app.txt", typeflag: tar.TypeReg, body: []byte("payload"), mode: 0o644},
	})
	imgDigest := v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("a", 64)}
	if err := store.writeRecord(imgDigest, imageRecord{Version: 1, DiffIDs: []string{layerHash.String()}}); err != nil {
		t.Fatal(err)
	}

	bundleDir := filepath.Join(actorsDir, "actor-1", "bundles", "app")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteSpec(bundleDir, &OverlaySpec{
		ImageDigest: imgDigest.String(),
		StoreLayers: []string{layerDir},
		ExtraDirs:   []string{"/run/ate"},
		ImageVolumes: []ImageVolumeOverlay{
			{Name: "data", ImageDigest: imgDigest.String(), StoreLayers: []string{layerDir}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	spec, err := store.EnsureBundleVMDK(ctx, bundleDir)
	if err != nil {
		t.Fatalf("EnsureBundleVMDK: %v", err)
	}
	if spec.VMDK == nil || len(spec.ImageVolumes) != 1 || spec.ImageVolumes[0].VMDK == nil {
		t.Fatalf("VMDK fields not populated: %+v", spec)
	}
	reloaded, err := ReadSpec(bundleDir)
	if err != nil || reloaded.VMDK == nil || reloaded.VMDK.ManifestDigest != spec.VMDK.ManifestDigest {
		t.Fatalf("ReadSpec round-trip mismatch: %+v, %v", reloaded, err)
	}

	// Age everything past minAge; active bundle must protect both VMDKs and the layer.
	old := time.Now().Add(-2 * time.Hour)
	for _, p := range []string{
		store.recordPath(imgDigest),
		layerDir,
		store.vmdkEntryDir(spec.VMDK.Key),
		store.vmdkEntryDir(spec.ImageVolumes[0].VMDK.Key),
	} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := store.EvictUnused(ctx, math.MaxInt64, false); err != nil {
		t.Fatalf("EvictUnused while rooted: %v", err)
	}
	if _, err := os.Stat(spec.VMDK.Path); err != nil {
		t.Fatalf("rooted rootfs VMDK was evicted: %v", err)
	}
	if _, err := os.Stat(spec.ImageVolumes[0].VMDK.Path); err != nil {
		t.Fatalf("rooted volume VMDK was evicted: %v", err)
	}

	// Unroot by removing actor bundles; EvictUnused must now reclaim image, layer, and both VMDKs.
	if err := os.RemoveAll(actorsDir); err != nil {
		t.Fatal(err)
	}
	stats, err := store.EvictUnused(ctx, math.MaxInt64, false)
	if err != nil {
		t.Fatalf("EvictUnused unrooted: %v", err)
	}
	if stats.EvictedImages != 1 || stats.EvictedLayers != 1 || stats.FreedBytes == 0 {
		t.Fatalf("unexpected EvictStats: %+v", stats)
	}
	if _, err := os.Stat(store.vmdkEntryDir(spec.VMDK.Key)); !os.IsNotExist(err) {
		t.Errorf("unrooted rootfs VMDK survived eviction: %v", err)
	}
	if _, err := os.Stat(store.vmdkEntryDir(spec.ImageVolumes[0].VMDK.Key)); !os.IsNotExist(err) {
		t.Errorf("unrooted volume VMDK survived eviction: %v", err)
	}

	// Startup sweep must clean .tmp-* / .rm-* debris and orphaned VMDK entries.
	orphanDir := store.vmdkEntryDir(strings.Repeat("b", 64))
	tmpDebris := filepath.Join(store.vmdkRootDir(), ".tmp-crash-123")
	for _, d := range []string{orphanDir, tmpDebris} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(orphanDir, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := New(cacheDir, WithActorsDir(actorsDir), WithMinAge(time.Hour)); err != nil {
		t.Fatalf("reopening store: %v", err)
	}
	if _, err := os.Stat(tmpDebris); !os.IsNotExist(err) {
		t.Errorf("vmdk .tmp debris survived startup sweep: %v", err)
	}
	if _, err := os.Stat(orphanDir); !os.IsNotExist(err) {
		t.Errorf("orphan vmdk dir survived startup RecoverOrphans: %v", err)
	}
}

func TestEnsureVMDKZeroLayers(t *testing.T) {
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	spec, err := store.EnsureVMDK(context.Background(), nil, []string{"/app"})
	if err != nil {
		t.Fatalf("EnsureVMDK(zero layers): %v", err)
	}
	disk := openAndValidateFlatVMDK(t, spec.Path)
	defer disk.Close()
	if len(disk.extents) != 1 || disk.extents[0].filename != vmdkFSMetaName {
		t.Fatalf("expected single fsmeta.erofs extent, got %+v", disk.extents)
	}
	img, err := openEROFS(disk)
	if err != nil {
		t.Fatal(err)
	}
	if img.sb.ExtraDevices != 0 || img.sb.FeatureIncompat != 0 {
		t.Errorf("zero-layer image has extra_devices=%d feature_incompat=%#x", img.sb.ExtraDevices, img.sb.FeatureIncompat)
	}
	// Verify superblock magic directly at byte offset 1024.
	var magicBuf [4]byte
	if _, err := disk.ReadAt(magicBuf[:], erofsSuperOffset); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(magicBuf[:]); got != erofsMagic {
		t.Errorf("superblock magic = %#x, want %#x", got, erofsMagic)
	}
}

func TestEnsureVMDKExtraDirsSymlinksAndSafety(t *testing.T) {
	ctx := context.Background()
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Base layer mimics Debian/Ubuntu/Alpine symlinks plus edge cases.
	layerDir, _ := makeLayerInPool(t, store, []testTarEntry{
		{name: "var/", typeflag: tar.TypeDir, mode: 0o755},
		{name: "var/run", typeflag: tar.TypeSymlink, linkname: "/run"},
		{name: "lib", typeflag: tar.TypeSymlink, linkname: "usr/lib"},
		{name: "sub/", typeflag: tar.TypeDir, mode: 0o755},
		{name: "sub/rel", typeflag: tar.TypeSymlink, linkname: "../run"},
		{name: "var/esc", typeflag: tar.TypeSymlink, linkname: "../../outside"},
		{name: "loop1", typeflag: tar.TypeSymlink, linkname: "/loop2"},
		{name: "loop2", typeflag: tar.TypeSymlink, linkname: "/loop1"},
		{name: "app/", typeflag: tar.TypeDir, mode: 0o755},
		{name: "app/file", typeflag: tar.TypeReg, body: []byte("regular"), mode: 0o644},
	})

	// Valid in-tree symlinks must be preserved and targets created inside root.
	spec, err := store.EnsureVMDK(ctx, []string{layerDir}, []string{"/var/run/ate/identity", "/lib/custom", "/sub/rel/ok"})
	if err != nil {
		t.Fatalf("EnsureVMDK with in-tree symlinks: %v", err)
	}
	disk := openAndValidateFlatVMDK(t, spec.Path)
	defer disk.Close()
	img, err := openEROFS(disk)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := img.walkAll()
	if err != nil {
		t.Fatal(err)
	}
	byPath := make(map[string]erofsReadEntry, len(entries))
	for _, e := range entries {
		byPath[e.path] = e
	}
	if byPath["var/run"].inode.mode&erofsStatTypeMask != erofsStatTypeLnk || byPath["var/run"].symlink != "/run" {
		t.Errorf("var/run symlink was clobbered: %+v", byPath["var/run"])
	}
	if byPath["lib"].inode.mode&erofsStatTypeMask != erofsStatTypeLnk || byPath["lib"].symlink != "usr/lib" {
		t.Errorf("lib symlink was clobbered: %+v", byPath["lib"])
	}
	if byPath["sub/rel"].inode.mode&erofsStatTypeMask != erofsStatTypeLnk || byPath["sub/rel"].symlink != "../run" {
		t.Errorf("sub/rel symlink was clobbered: %+v", byPath["sub/rel"])
	}
	for _, wantDir := range []string{"run", "run/ate", "run/ate/identity", "run/ok", "usr", "usr/lib", "usr/lib/custom"} {
		ent, ok := byPath[wantDir]
		if !ok || ent.inode.mode&erofsStatTypeMask != erofsStatTypeDir {
			t.Errorf("resolved extra dir %q missing or not a directory", wantDir)
		}
	}

	// Reject escaping symlinks, parent traversals, loops, and regular-file collisions.
	for _, bad := range []string{
		"/var/esc/ate",
		"/../escape",
		"/loop1/x",
		"/app/file",
		"/app/file/sub",
	} {
		if _, err := store.EnsureVMDK(ctx, []string{layerDir}, []string{bad}); err == nil {
			t.Errorf("EnsureVMDK(%q) succeeded, want error", bad)
		}
	}
}

func TestLayerEROFSMetaBackfillAndDryRunGC(t *testing.T) {
	ctx := context.Background()
	store, err := New(t.TempDir(), WithMinAge(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	layerDir, layerHash := makeLayerInPool(t, store, []testTarEntry{
		{name: "hello.txt", typeflag: tar.TypeReg, body: []byte("backfill"), mode: 0o644},
	})
	spec1, err := store.EnsureVMDK(ctx, []string{layerDir}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Removing layer.erofs.meta must backfill cleanly from layer.erofs.
	if err := os.Remove(filepath.Join(layerDir, layerEROFSMetaFileName)); err != nil {
		t.Fatal(err)
	}
	ens, ok := readCachedLayerEROFS(layerDir, layerHash.Hex)
	if !ok || ens.sha256Hex == "" || ens.blocks == 0 {
		t.Fatalf("readCachedLayerEROFS backfill failed: ok=%v ens=%+v", ok, ens)
	}

	// Verify CacheSize accounts for both layer.erofs and vmdk fsmeta.erofs.
	sz, err := store.CacheSize()
	if err != nil || sz <= 0 {
		t.Fatalf("CacheSize() = %d, %v", sz, err)
	}

	// Age unreferenced VMDK + add a corrupt VMDK dir; verify dry-run reports bytes without deleting.
	old := time.Now().Add(-2 * time.Hour)
	vmdkDir := store.vmdkEntryDir(spec1.Key)
	corruptDir := store.vmdkEntryDir(strings.Repeat("c", 64))
	if err := os.MkdirAll(corruptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, vmdkMetaFileName), []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{vmdkDir, corruptDir} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	dryStats, err := store.EvictUnused(ctx, math.MaxInt64, true)
	if err != nil {
		t.Fatalf("dry-run EvictUnused: %v", err)
	}
	if dryStats.FreedBytes == 0 {
		t.Error("dry-run EvictUnused reported 0 freed bytes for aged VMDKs")
	}
	if _, err := os.Stat(vmdkDir); err != nil {
		t.Errorf("dry-run deleted vmdkDir: %v", err)
	}

	// Second EnsureVMDK on same inputs exercises cachedVMDKHit fast path.
	hit, err := store.EnsureVMDK(ctx, []string{layerDir}, nil)
	if err != nil || hit.ManifestDigest != spec1.ManifestDigest {
		t.Fatalf("cached EnsureVMDK hit = %+v, %v", hit, err)
	}
}

func TestEROFSModeConversions(t *testing.T) {
	modes := []os.FileMode{
		0o644,
		os.ModeDir | 0o755,
		os.ModeSymlink | 0o777,
		os.ModeDevice | os.ModeCharDevice | 0o600,
		os.ModeDevice | 0o660,
		os.ModeNamedPipe | 0o644,
		os.ModeSocket | 0o755,
		os.ModeSetuid | os.ModeSetgid | os.ModeSticky | 0o755,
	}
	for _, m := range modes {
		raw := goModeToEROFSMode(m)
		if got := erofsModeToGoMode(raw); got != m {
			t.Errorf("mode round-trip %v -> %#o -> %v", m, raw, got)
		}
		if ft := erofsModeToFT(raw); ft == 0 {
			t.Errorf("erofsModeToFT(%#o) = 0 for %v", raw, m)
		}
	}
	if got := erofsModeToGoMode(0); got&os.ModeIrregular == 0 {
		t.Errorf("unknown mode 0 -> %v, want ModeIrregular", got)
	}
}

func TestEROFSXattrOverflowRejected(t *testing.T) {
	writeWithXattrs := func(xattrs map[string][]byte) error {
		root := newEROFSDir("", erofsStatTypeDir|0o755, 0, 0)
		root.setChild(&erofsNode{
			name:   "f",
			mode:   erofsStatTypeReg | 0o644,
			xattrs: xattrs,
		})
		f, err := os.CreateTemp(t.TempDir(), "xattr-*.erofs")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		_, err = writeEROFS(f, root, erofsWriteOptions{})
		return err
	}

	// Suffix length boundary: 255 allowed, 256 rejected.
	okSuffix := "user." + strings.Repeat("a", math.MaxUint8)
	if err := writeWithXattrs(map[string][]byte{okSuffix: []byte("v")}); err != nil {
		t.Fatalf("suffix len %d rejected: %v", math.MaxUint8, err)
	}
	badSuffix := "user." + strings.Repeat("a", math.MaxUint8+1)
	if err := writeWithXattrs(map[string][]byte{badSuffix: []byte("v")}); err == nil {
		t.Fatalf("suffix len %d succeeded, want error", math.MaxUint8+1)
	}

	// Value length boundary: 65535 allowed, 65536 rejected.
	if err := writeWithXattrs(map[string][]byte{"user.k": make([]byte, math.MaxUint16)}); err != nil {
		t.Fatalf("value len %d rejected: %v", math.MaxUint16, err)
	}
	if err := writeWithXattrs(map[string][]byte{"user.k": make([]byte, math.MaxUint16+1)}); err == nil {
		t.Fatalf("value len %d succeeded, want error", math.MaxUint16+1)
	}

	// Total inline xattrs > 262,148 bytes (icount > 65535) must fail rather than wrap uint16.
	many := make(map[string][]byte, 5)
	for i := range 5 {
		many[fmt.Sprintf("user.k%d", i)] = make([]byte, 60000)
	}
	if err := writeWithXattrs(many); err == nil {
		t.Fatalf("inline xattrs > 262148 bytes succeeded, want uint16 icount overflow error")
	}
}

func TestPopulateOverlayVMDKRejectsProviderOnlySpec(t *testing.T) {
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Rootfs with LowerDirs (e.g. ImageProviderPlugin) and no StoreLayers must fail.
	spec := &OverlaySpec{
		LowerDirs: []string{"/provider/layer-0"},
		ExtraDirs: []string{"/app"},
	}
	if _, err := store.populateOverlayVMDK(ctx, spec); err == nil {
		t.Fatal("populateOverlayVMDK accepted rootfs LowerDirs without StoreLayers")
	}

	// Image volume with LowerDirs and no StoreLayers must fail.
	layerDir, _ := makeLayerInPool(t, store, []testTarEntry{
		{name: "ok.txt", typeflag: tar.TypeReg, body: []byte("ok"), mode: 0o644},
	})
	volSpec := &OverlaySpec{
		StoreLayers: []string{layerDir},
		LowerDirs:   []string{filepath.Join(layerDir, layerFSDirName)},
		ImageVolumes: []ImageVolumeOverlay{{
			Name:      "models",
			LowerDirs: []string{"/provider/vol-0"},
		}},
	}
	if _, err := store.populateOverlayVMDK(ctx, volSpec); err == nil {
		t.Fatal("populateOverlayVMDK accepted image volume LowerDirs without StoreLayers")
	}
}

func TestRetireVMDKConcurrentWithCachedHit(t *testing.T) {
	ctx := context.Background()
	store, err := New(t.TempDir(), WithMinAge(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	layerDir, _ := makeLayerInPool(t, store, []testTarEntry{
		{name: "race.txt", typeflag: tar.TypeReg, body: []byte("race"), mode: 0o644},
	})
	spec, err := store.EnsureVMDK(ctx, []string{layerDir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(store.vmdkEntryDir(spec.Key), old, old); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 50 {
			store.cachedVMDKHit(spec.Key)
		}
	}()
	go func() {
		defer wg.Done()
		var stats EvictStats
		_, _ = store.retireVMDKIfUnused(store.vmdkRootDir(), spec.Key, map[string]int{}, time.Now().Add(-time.Minute), false, &stats)
	}()
	wg.Wait()
}

func TestLayerSizeReadOnlyIncludesEROFS(t *testing.T) {
	ctx := context.Background()
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	layerDir, hash := makeLayerInPool(t, store, []testTarEntry{
		{name: "data.bin", typeflag: tar.TypeReg, body: bytes.Repeat([]byte("x"), 16384), mode: 0o644},
	})
	if _, err := store.EnsureVMDK(ctx, []string{layerDir}, nil); err != nil {
		t.Fatal(err)
	}
	erofsSize := layerEROFSSize(layerDir)
	if erofsSize == 0 {
		t.Fatal("expected non-zero layer.erofs size")
	}

	// Path 1: recorded allocated file.
	allocFile := filepath.Join(layerDir, layerAllocatedFileName)
	if err := os.WriteFile(allocFile, []byte("8192\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gotRecorded, err := store.layerSizeReadOnly(hash.Hex, layerDir)
	if err != nil {
		t.Fatal(err)
	}
	wantRecorded, err := store.layerSize(layerDir)
	if err != nil {
		t.Fatal(err)
	}
	if gotRecorded != wantRecorded || gotRecorded != 8192+erofsSize {
		t.Fatalf("recorded layerSizeReadOnly = %d, want %d (matching layerSize=%d)", gotRecorded, 8192+erofsSize, wantRecorded)
	}

	// Path 2: remembered size (without allocated file).
	if err := os.Remove(allocFile); err != nil {
		t.Fatal(err)
	}
	store.measuredMu.Lock()
	store.measured = map[string]int64{layerDir: 4096}
	store.measuredMu.Unlock()
	gotRemembered, err := store.layerSizeReadOnly(hash.Hex, layerDir)
	if err != nil {
		t.Fatal(err)
	}
	if gotRemembered != 4096+erofsSize {
		t.Fatalf("remembered layerSizeReadOnly = %d, want %d", gotRemembered, 4096+erofsSize)
	}

	// Path 3: walked size (neither allocated file nor remembered).
	store.measuredMu.Lock()
	store.measured = nil
	store.measuredMu.Unlock()
	walkedFS, err := walkLayerSize(layerDir)
	if err != nil {
		t.Fatal(err)
	}
	gotWalked, err := store.layerSizeReadOnly(hash.Hex, layerDir)
	if err != nil {
		t.Fatal(err)
	}
	if gotWalked != walkedFS+erofsSize {
		t.Fatalf("walked layerSizeReadOnly = %d, want %d", gotWalked, walkedFS+erofsSize)
	}
}

func TestSweepLayerEROFSTempFiles(t *testing.T) {
	ctx := context.Background()
	cacheDir := t.TempDir()
	store, err := New(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	layerDir, _ := makeLayerInPool(t, store, []testTarEntry{
		{name: "a.txt", typeflag: tar.TypeReg, body: []byte("hello"), mode: 0o644},
	})
	if _, err := store.EnsureVMDK(ctx, []string{layerDir}, nil); err != nil {
		t.Fatal(err)
	}
	tmpEROFS := filepath.Join(layerDir, ".tmp-layer.erofs-crash123")
	tmpMeta := filepath.Join(layerDir, ".tmp-layer.erofs.meta-crash123")
	for _, p := range []string{tmpEROFS, tmpMeta} {
		if err := os.WriteFile(p, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := New(cacheDir); err != nil {
		t.Fatalf("reopening store: %v", err)
	}
	for _, p := range []string{tmpEROFS, tmpMeta} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("leftover temp file %q survived startup sweep: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(layerDir, layerEROFSFileName)); err != nil {
		t.Errorf("finalized layer.erofs was removed by startup sweep: %v", err)
	}
}

func TestVMDKCacheKeyLengthPrefixed(t *testing.T) {
	k1 := vmdkCacheKey([]string{"aaaa"}, []string{"dir1\ndir2"})
	k2 := vmdkCacheKey([]string{"aaaa"}, []string{"dir1", "dir2"})
	if k1 == k2 {
		t.Fatalf("newline-containing extra dir collided with two separate extra dirs: %s", k1)
	}
	k3 := vmdkCacheKey([]string{"aaaa", "--"}, []string{"b"})
	k4 := vmdkCacheKey([]string{"aaaa"}, []string{"--", "b"})
	if k3 == k4 {
		t.Fatalf("layer/extra boundary collided on '--': %s", k3)
	}
}

func TestDirTimeSnapshotRestorePreservesMtime(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "declared")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	wantTime := time.Date(2024, 5, 6, 7, 8, 9, 123456789, time.UTC)
	if err := os.Chtimes(sub, wantTime, wantTime); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	savedDir, savedTS, ok := snapshotDeepestExistingDirTime(root, "declared/new-implicit")
	if !ok || savedDir != "declared" {
		t.Fatalf("snapshotDeepestExistingDirTime = (%q, %v), want (declared, true)", savedDir, ok)
	}
	if err := root.MkdirAll("declared/new-implicit", 0o755); err != nil {
		t.Fatal(err)
	}
	restoreDirTime(root, savedDir, savedTS)

	fi, err := os.Stat(sub)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(wantTime) {
		t.Errorf("restored mtime = %v, want %v", fi.ModTime(), wantTime)
	}
}

func TestEROFSValidatesWithFsckErofs(t *testing.T) {
	fsckBin, err := exec.LookPath("fsck.erofs")
	if err != nil {
		for _, cand := range []string{"/sbin/fsck.erofs", "/usr/sbin/fsck.erofs"} {
			if _, statErr := os.Stat(cand); statErr == nil {
				fsckBin = cand
				break
			}
		}
	}
	if fsckBin == "" {
		t.Skip("fsck.erofs not installed on test host")
	}

	ctx := context.Background()
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	layerDir, _ := makeLayerInPool(t, store, []testTarEntry{
		{name: "dir/", typeflag: tar.TypeDir, mode: 0o755},
		{name: "dir/hello.txt", typeflag: tar.TypeReg, body: []byte("hello erofs"), mode: 0o644},
		{name: "dir/link.txt", typeflag: tar.TypeSymlink, linkname: "hello.txt"},
	})
	if _, err := store.EnsureVMDK(ctx, []string{layerDir}, nil); err != nil {
		t.Fatal(err)
	}
	erofsImg := filepath.Join(layerDir, layerEROFSFileName)
	if out, err := exec.Command(fsckBin, erofsImg).CombinedOutput(); err != nil {
		t.Fatalf("fsck.erofs %s failed: %v\n%s", erofsImg, err, out)
	}
}
