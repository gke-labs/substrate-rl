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
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"github.com/klauspost/compress/zstd"
	"go.uber.org/goleak"
	"pgregory.net/rapid"
)

type fakeServerCallbacks struct {
	mu           sync.Mutex
	entryNotices []string
}

func (c *fakeServerCallbacks) DeleteNotify(uint64, uint64, string) fuse.Status { return fuse.OK }

func (c *fakeServerCallbacks) EntryNotify(_ uint64, name string) fuse.Status {
	c.mu.Lock()
	c.entryNotices = append(c.entryNotices, name)
	c.mu.Unlock()
	return fuse.OK
}

func (c *fakeServerCallbacks) InodeNotify(uint64, int64, int64) fuse.Status { return fuse.OK }

func (c *fakeServerCallbacks) InodeRetrieveCache(uint64, int64, []byte) (int, fuse.Status) {
	return 0, fuse.OK
}

func (c *fakeServerCallbacks) InodeNotifyStoreCache(uint64, int64, []byte) fuse.Status {
	return fuse.OK
}

func (c *fakeServerCallbacks) notices() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.entryNotices)
}

func newTestNodeFS(store *BlobStore) (*erofsRoot, fuse.RawFileSystem, *fakeServerCallbacks) {
	root := newEROFSRoot(store)
	cb := &fakeServerCallbacks{}
	entryTimeout := time.Hour
	attrTimeout := time.Hour
	raw := fs.NewNodeFS(root, &fs.Options{
		ServerCallbacks: cb,
		EntryTimeout:    &entryTimeout,
		AttrTimeout:     &attrTimeout,
	})
	root.mounted.Store(true)
	return root, raw, cb
}

var netpollWarmOnce sync.Once

// snapshotOpenFDs returns a map of open fd number to readlink target from /proc/self/fd,
// excluding the directory fd used to read /proc/self/fd itself.
func snapshotOpenFDs(t *testing.T) map[string]string {
	t.Helper()
	netpollWarmOnce.Do(func() {
		if r, w, err := os.Pipe(); err == nil {
			_ = r.Close()
			_ = w.Close()
		}
	})
	d, err := os.Open("/proc/self/fd")
	if err != nil {
		t.Fatalf("open /proc/self/fd: %v", err)
	}
	defer d.Close()
	selfFD := strconv.Itoa(int(d.Fd()))
	names, err := d.Readdirnames(-1)
	if err != nil {
		t.Fatalf("readdir /proc/self/fd: %v", err)
	}
	out := make(map[string]string, len(names))
	for _, name := range names {
		if name == selfFD {
			continue
		}
		target, err := os.Readlink(filepath.Join("/proc/self/fd", name))
		if err != nil {
			continue
		}
		out[name] = target
	}
	return out
}

func assertNoLeakedFDs(t *testing.T, before map[string]string) {
	t.Helper()
	after := snapshotOpenFDs(t)
	var leaked []string
	for fd, target := range after {
		if prev, ok := before[fd]; !ok || prev != target {
			leaked = append(leaked, fmt.Sprintf("fd %s -> %s", fd, target))
		}
	}
	slices.Sort(leaked)
	if len(leaked) > 0 {
		t.Errorf("leaked %d file descriptor(s) (before=%d after=%d): %s",
			len(leaked), len(before), len(after), strings.Join(leaked, ", "))
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

type fuseFixture struct {
	bootBytes []byte
	blobID    string
	blobBytes []byte
	blobs     map[string][]byte
	oracle    []byte
	chunk0Len int64
	chunk0End int64
}

func newFUSEFixture(t *testing.T) fuseFixture {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	plain0 := fillPattern(1500, 0, 1)
	plain1 := fillPattern(2300, 3, 2)
	comp0 := enc.EncodeAll(plain0, nil)
	comp1 := enc.EncodeAll(plain1, nil)
	blobID := strings.Repeat("a", 64)
	bootBytes, blobBytes := buildTestBootBytes(t, blobID, digestAlgoBlake3, comp0, comp1, plain0, plain1)

	// buildTestBootBytes places a 12 KiB boot file and a 2-block device at block 4 (16 KiB).
	oracle := make([]byte, 6*erofsBlockSize)
	copy(oracle[0:], bootBytes)
	copy(oracle[4*erofsBlockSize:], plain0)
	copy(oracle[5*erofsBlockSize:], plain1)

	return fuseFixture{
		bootBytes: bootBytes,
		blobID:    blobID,
		blobBytes: blobBytes,
		blobs:     map[string][]byte{blobID: blobBytes},
		oracle:    oracle,
		chunk0Len: int64(len(plain0)),
		chunk0End: 5 * erofsBlockSize,
	}
}

func newDistinctFUSEFixture(t *testing.T, id int) fuseFixture {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	plain0 := fillPattern(erofsBlockSize, 3, uint64(id)*100+1)
	plain1 := fillPattern(erofsBlockSize, 3, uint64(id)*100+2)
	comp0 := enc.EncodeAll(plain0, nil)
	comp1 := enc.EncodeAll(plain1, nil)
	blobID := strings.Repeat(fmt.Sprintf("%x", id+1), 64)
	bootBytes, blobBytes := buildTestBootBytes(t, blobID, digestAlgoBlake3, comp0, comp1, plain0, plain1)
	// Stamp unused boot padding so metadata reads distinguish entries.
	tag := byte(0x10 + id)
	for i := range erofsSuperOffset {
		bootBytes[i] = tag
	}
	for i := 0x2100; i < len(bootBytes); i++ {
		bootBytes[i] = tag
	}

	oracle := make([]byte, 6*erofsBlockSize)
	copy(oracle[0:], bootBytes)
	copy(oracle[4*erofsBlockSize:], plain0)
	copy(oracle[5*erofsBlockSize:], plain1)

	return fuseFixture{
		bootBytes: bootBytes,
		blobID:    blobID,
		blobBytes: blobBytes,
		blobs:     map[string][]byte{blobID: blobBytes},
		oracle:    oracle,
		chunk0Len: int64(len(plain0)),
		chunk0End: 5 * erofsBlockSize,
	}
}

func gzipBytes(t *testing.T, plain []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newTwoDeviceFUSEFixture(t *testing.T) fuseFixture {
	t.Helper()
	// Multi-block chunk 0 spans blocks 4-5; chunk 1 sits at block 8 (dev 1, offset 4096).
	plain0 := fillPattern(5000, 3, 71)
	plain1 := fillPattern(1900, 0, 72)
	comp0 := gzipBytes(t, plain0)
	comp1 := gzipBytes(t, plain1)

	boot := buildFuzzBootSeed(compAlgoGzip, digestAlgoSha256, 2, comp0, comp1, plain0, plain1)
	// Leave a 1-block inter-device gap at block 6 by placing device 1 at block 7.
	binary.LittleEndian.PutUint32(boot[1408+erofsDevSlotSize+68:], 7)
	// Point each device at its own compressed blob.
	binary.LittleEndian.PutUint64(boot[0x1000+0x58:], uint64(len(comp0)))
	binary.LittleEndian.PutUint64(boot[0x1000+rafsV6BlobEntSize+0x58:], uint64(len(comp1)))
	binary.LittleEndian.PutUint64(boot[0x2050+48:], 0)
	// Make BootSize unaligned while staying below block 4 (16 KiB).
	boot = append(boot, bytes.Repeat([]byte{0x77}, 37)...)

	blob0 := strings.Repeat("a", 64)
	blob1 := strings.Repeat("b", 64)
	oracle := make([]byte, 9*erofsBlockSize)
	copy(oracle[0:], boot)
	copy(oracle[4*erofsBlockSize:], plain0)
	copy(oracle[8*erofsBlockSize:], plain1)

	return fuseFixture{
		bootBytes: boot,
		blobID:    blob0,
		blobBytes: comp0,
		blobs:     map[string][]byte{blob0: comp0, blob1: comp1},
		oracle:    oracle,
		chunk0Len: int64(len(plain0)),
		chunk0End: 6 * erofsBlockSize,
	}
}

func newMultiBlobStore(blobs map[string][]byte, failBlob *atomic.Bool) *BlobStore {
	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  4 << 20,
		WindowCacheBytes: 4 << 20,
		WindowSizeBytes:  1024,
		UpstreamScheme:   "https",
	})
	store.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if failBlob != nil && failBlob.Load() {
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("missing")),
					Request:    r,
				}, nil
			}
			_, dig, ok := extractBlobPathAndDigest(r.URL.Path)
			blobBytes, found := blobs[strings.TrimPrefix(dig, "sha256:")]
			if !ok || !found {
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("unknown blob")),
					Request:    r,
				}, nil
			}
			start, end, _, err := parseByteRange(r.Header.Get("Range"), 16<<20)
			if err != nil || start >= uint64(len(blobBytes)) {
				return &http.Response{
					StatusCode: http.StatusRequestedRangeNotSatisfiable,
					Header:     make(http.Header),
					Body:       io.NopCloser(bytes.NewReader(nil)),
					Request:    r,
				}, nil
			}
			if end >= uint64(len(blobBytes)) {
				end = uint64(len(blobBytes)) - 1
			}
			chunk := blobBytes[start : end+1]
			return &http.Response{
				StatusCode:    http.StatusPartialContent,
				ContentLength: int64(len(chunk)),
				Header:        make(http.Header),
				Body:          io.NopCloser(bytes.NewReader(chunk)),
				Request:       r,
			}, nil
		}),
	}
	return store
}

func (fx fuseFixture) newStore(failBlob *atomic.Bool) *BlobStore {
	if fx.blobs != nil {
		return newMultiBlobStore(fx.blobs, failBlob)
	}
	return newMultiBlobStore(map[string][]byte{fx.blobID: fx.blobBytes}, failBlob)
}

func (fx fuseFixture) openImage(t rapid.TB, dir, digestHex, host, repo string) *RAFSImage {
	t.Helper()
	p := filepath.Join(dir, imageScopeKey(host, repo, digestHex)+".boot")
	if err := os.WriteFile(p, fx.bootBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	img, err := ParseRAFSv6Boot(p, digestHex, host+"/"+repo+"@sha256:"+digestHex, host, repo)
	if err != nil {
		t.Fatalf("ParseRAFSv6Boot: %v", err)
	}
	return img
}

func readAllDirEntries(t rapid.TB, root *erofsRoot) []fuse.DirEntry {
	t.Helper()
	ds, errno := root.Readdir(context.Background())
	if errno != 0 {
		t.Fatalf("Readdir errno = %v, want 0", errno)
	}
	defer ds.Close()
	var out []fuse.DirEntry
	for ds.HasNext() {
		e, errno := ds.Next()
		if errno != 0 {
			t.Fatalf("DirStream.Next errno = %v, want 0", errno)
		}
		out = append(out, e)
	}
	return out
}

func TestFUSELookupTraversalGetattrReaddirAndErrors(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	defer goleak.VerifyNone(t, ignore)
	fdBefore := snapshotOpenFDs(t)

	fx := newFUSEFixture(t)
	var failBlob atomic.Bool
	store := fx.newStore(&failBlob)
	root, raw, cb := newTestNodeFS(store)
	dir := t.TempDir()

	// Empty root checks.
	var rootAttr fuse.AttrOut
	if errno := root.Getattr(context.Background(), nil, &rootAttr); errno != 0 {
		t.Fatalf("root.Getattr errno = %v", errno)
	}
	if rootAttr.Mode != 0o755 || rootAttr.Ino != 1 {
		t.Fatalf("root.Getattr = mode=%o ino=%d, want 0755 1", rootAttr.Mode, rootAttr.Ino)
	}
	if got := readAllDirEntries(t, root); len(got) != 0 {
		t.Fatalf("empty Readdir returned %v", got)
	}

	digestHex := strings.Repeat("b", 64)
	img := fx.openImage(t, dir, digestHex, "reg.example", "proj/app")
	name := root.Register(img)

	// Path traversal, dotdot, and malformed names must return ENOENT.
	badNames := []string{
		"",
		".",
		"..",
		"../etc/passwd",
		"../../" + name,
		"./" + name,
		name + "/",
		name + "/..",
		"sub/" + name,
		name + "\x00",
		"\x00" + name,
		".erofs",
		strings.TrimSuffix(name, ".erofs"),
		strings.ToUpper(name),
		strings.Repeat("c", 64) + ".erofs",
		"../" + filepath.Base(img.BootPath),
		"%2e%2e",
	}
	for _, bad := range badNames {
		var out fuse.EntryOut
		st := raw.Lookup(nil, &fuse.InHeader{NodeId: 1}, bad, &out)
		if st != fuse.ENOENT {
			t.Errorf("Lookup(%q) = %v, want ENOENT", bad, st)
		}
	}

	// Valid lookup and getattr through rawBridge.
	var entry fuse.EntryOut
	if st := raw.Lookup(nil, &fuse.InHeader{NodeId: 1}, name, &entry); st != fuse.OK {
		t.Fatalf("Lookup(%q) = %v, want OK", name, st)
	}
	wantIno := stableIno(name)
	if entry.Attr.Mode != (fuse.S_IFREG|0o444) || entry.Attr.Size != img.TotalSize ||
		entry.Attr.Ino != wantIno || entry.Attr.Nlink != 1 {
		t.Fatalf("Lookup attr = %+v, want mode=%o size=%d ino=%d nlink=1",
			entry.Attr, fuse.S_IFREG|0o444, img.TotalSize, wantIno)
	}
	if entry.EntryTimeout() != time.Hour || entry.AttrTimeout() != time.Hour {
		t.Fatalf("Lookup timeouts = (%v, %v), want (1h, 1h)", entry.EntryTimeout(), entry.AttrTimeout())
	}

	var attr fuse.AttrOut
	if st := raw.GetAttr(nil, &fuse.GetAttrIn{InHeader: fuse.InHeader{NodeId: entry.NodeId}}, &attr); st != fuse.OK {
		t.Fatalf("GetAttr = %v, want OK", st)
	}
	if attr.Size != img.TotalSize || attr.Blksize != erofsBlockSize || attr.Blocks != (img.TotalSize+511)/512 ||
		attr.Mode != (fuse.S_IFREG|0o444) || attr.Nlink != 1 || attr.Ino != wantIno {
		t.Fatalf("GetAttr = %+v, unexpected fields", attr.Attr)
	}

	var openOut fuse.OpenOut
	if st := raw.Open(nil, &fuse.OpenIn{InHeader: fuse.InHeader{NodeId: entry.NodeId}, Flags: syscall.O_RDONLY}, &openOut); st != fuse.OK {
		t.Fatalf("Open = %v, want OK", st)
	}
	if openOut.OpenFlags&fuse.FOPEN_KEEP_CACHE == 0 {
		t.Fatalf("OpenFlags = 0x%x, missing FOPEN_KEEP_CACHE", openOut.OpenFlags)
	}

	entries := readAllDirEntries(t, root)
	if len(entries) != 1 || entries[0].Name != name || entries[0].Mode != fuse.S_IFREG || entries[0].Ino != wantIno {
		t.Fatalf("Readdir = %+v, want single entry %q ino=%d", entries, name, wantIno)
	}

	// Upstream failure on an uncached blob read maps to EIO.
	failBlob.Store(true)
	buf := make([]byte, 64)
	if _, st := raw.Read(nil, &fuse.ReadIn{
		InHeader: fuse.InHeader{NodeId: entry.NodeId},
		Offset:   4 * erofsBlockSize,
		Size:     uint32(len(buf)),
	}, buf); st != fuse.EIO {
		t.Fatalf("Read on failing upstream = %v, want EIO", st)
	}
	failBlob.Store(false)

	// Closed BootFile while still registered maps to EIO on metadata read.
	if err := img.Close(); err != nil {
		t.Fatalf("img.Close: %v", err)
	}
	if _, st := raw.Read(nil, &fuse.ReadIn{
		InHeader: fuse.InHeader{NodeId: entry.NodeId},
		Offset:   0,
		Size:     uint32(len(buf)),
	}, buf); st != fuse.EIO {
		t.Fatalf("Read on closed BootFile = %v, want EIO", st)
	}

	// Unregister removes the child, emits EntryNotify, and makes operations return ENOENT.
	root.Unregister(name)
	if root.GetChild(name) != nil {
		t.Fatalf("child %q still present after Unregister", name)
	}
	if notices := cb.notices(); !slices.Contains(notices, name) {
		t.Fatalf("EntryNotify notices = %v, missing %q", notices, name)
	}
	if st := raw.GetAttr(nil, &fuse.GetAttrIn{InHeader: fuse.InHeader{NodeId: entry.NodeId}}, &attr); st != fuse.ENOENT {
		t.Fatalf("GetAttr after Unregister = %v, want ENOENT", st)
	}
	if st := raw.Open(nil, &fuse.OpenIn{InHeader: fuse.InHeader{NodeId: entry.NodeId}}, &openOut); st != fuse.ENOENT {
		t.Fatalf("Open after Unregister = %v, want ENOENT", st)
	}
	if _, st := raw.Read(nil, &fuse.ReadIn{InHeader: fuse.InHeader{NodeId: entry.NodeId}, Size: 16}, buf[:16]); st != fuse.ENOENT {
		t.Fatalf("Read after Unregister = %v, want ENOENT", st)
	}
	raw.Forget(entry.NodeId, 1)

	assertNoLeakedFDs(t, fdBefore)
}

func TestFUSEReadBoundsProperty(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	defer goleak.VerifyNone(t, ignore)
	fdBefore := snapshotOpenFDs(t)

	dir := t.TempDir()
	fixtures := []fuseFixture{
		newFUSEFixture(t),
		newTwoDeviceFUSEFixture(t),
	}
	imgs := []*RAFSImage{
		fixtures[0].openImage(t, dir, strings.Repeat("2", 64), "reg.example", "proj/read"),
		fixtures[1].openImage(t, dir, strings.Repeat("3", 64), "reg.example", "proj/read2"),
	}

	var (
		hitNeg           int
		hitZeroLen       int
		hitBoot          int
		hitSpan          int
		hitPartial       int
		hitPastEOF       int
		hitFullRange     int
		hitGapOnly       int
		hitChunk0Only    int
		hitChunk0PadOnly int
		hitTwoDev        int
	)

	rapid.Check(t, func(rt *rapid.T) {
		fxIdx := rapid.IntRange(0, len(fixtures)-1).Draw(rt, "fixture")
		if fxIdx == 1 {
			hitTwoDev++
		}
		fx := fixtures[fxIdx]
		img := imgs[fxIdx]
		total := int64(len(fx.oracle))

		// Use a fresh store per trial so shrinking is stateless; node.Read
		// exercises a cold cache and raw.Read exercises the warm cache.
		store := fx.newStore(nil)
		root, raw, _ := newTestNodeFS(store)
		name := root.Register(img)
		node := &erofsFileNode{root: root, store: store, name: name, ino: stableIno(name)}
		var entry fuse.EntryOut
		if st := raw.Lookup(nil, &fuse.InHeader{NodeId: 1}, name, &entry); st != fuse.OK {
			rt.Fatalf("Lookup: %v", st)
		}
		defer func() {
			root.Unregister(name)
			raw.Forget(entry.NodeId, 1)
		}()

		kind := rapid.IntRange(0, 7).Draw(rt, "kind")
		var off int64
		var size int
		switch kind {
		case 0:
			hitNeg++
			off = rapid.SampledFrom([]int64{-1, -4096, math.MinInt64, math.MinInt64 + 1}).Draw(rt, "negOff")
			size = rapid.IntRange(0, 8192).Draw(rt, "size")
		case 1:
			hitZeroLen++
			off = rapid.Int64Range(0, total).Draw(rt, "off")
			size = 0
		case 2:
			hitBoot++
			off = rapid.Int64Range(0, int64(len(fx.bootBytes))-1).Draw(rt, "off")
			size = rapid.IntRange(1, 4096).Draw(rt, "size")
		case 3:
			hitSpan++
			off = rapid.Int64Range(0, total-1).Draw(rt, "off")
			size = rapid.IntRange(4097, int(total)+4096).Draw(rt, "size")
		case 4:
			hitPartial++
			off = rapid.Int64Range(total-4096, total-1).Draw(rt, "off")
			size = rapid.IntRange(int(total-off)+1, int(total-off)+8192).Draw(rt, "size")
		case 5:
			hitPastEOF++
			off = rapid.SampledFrom([]int64{total, total + 1, total + 4096, math.MaxInt64 - 1, math.MaxInt64}).Draw(rt, "eofOff")
			size = rapid.IntRange(0, 4096).Draw(rt, "size")
		case 6, 7:
			hitFullRange++
			off = rapid.Int64Range(0, total-1).Draw(rt, "off")
			size = rapid.IntRange(1, 4096).Draw(rt, "size")
		}

		// Pre-fill dest with a sentinel byte so uncleared padding or gaps fail.
		dest := bytes.Repeat([]byte{0x5a}, size)
		res, errno := node.Read(context.Background(), nil, dest, off)
		if errno != 0 {
			rt.Fatalf("node.Read(off=%d, size=%d) errno = %v", off, size, errno)
		}
		got, st := res.Bytes(nil)
		if st != fuse.OK {
			rt.Fatalf("ReadResult.Bytes status = %v", st)
		}

		var want []byte
		if off >= 0 && off < total {
			end := min(off+int64(size), total)
			want = fx.oracle[off:end]
			if end > off {
				const dev0Start = 4 * erofsBlockSize
				switch {
				case off >= int64(len(fx.bootBytes)) && end <= dev0Start:
					hitGapOnly++
				case off >= dev0Start && end <= dev0Start+fx.chunk0Len:
					hitChunk0Only++
				case off >= dev0Start+fx.chunk0Len && end <= fx.chunk0End:
					hitChunk0PadOnly++
				}
			}
		}
		if !bytes.Equal(got, want) {
			rt.Fatalf("node.Read(off=%d, size=%d) len=%d want=%d mismatch", off, size, len(got), len(want))
		}

		// Also verify rawBridge.Read for non-negative and high-bit uint64 offsets.
		rawDest := bytes.Repeat([]byte{0x3c}, size)
		rawRes, rawSt := raw.Read(nil, &fuse.ReadIn{
			InHeader: fuse.InHeader{NodeId: entry.NodeId},
			Offset:   uint64(off),
			Size:     uint32(size),
		}, rawDest)
		if rawSt != fuse.OK {
			rt.Fatalf("raw.Read(off=%d, size=%d) = %v", uint64(off), size, rawSt)
		}
		rawGot, st := rawRes.Bytes(nil)
		if st != fuse.OK || !bytes.Equal(rawGot, want) {
			rt.Fatalf("raw.Read(off=%d, size=%d) st=%v len=%d want=%d mismatch", uint64(off), size, st, len(rawGot), len(want))
		}
	})

	t.Logf("reach: neg=%d zeroLen=%d boot=%d span=%d partial=%d pastEOF=%d full=%d gapOnly=%d chunk0Only=%d chunk0PadOnly=%d twoDev=%d",
		hitNeg, hitZeroLen, hitBoot, hitSpan, hitPartial, hitPastEOF, hitFullRange, hitGapOnly, hitChunk0Only, hitChunk0PadOnly, hitTwoDev)

	for _, img := range imgs {
		if err := img.Close(); err != nil {
			t.Fatalf("img.Close: %v", err)
		}
	}
	assertNoLeakedFDs(t, fdBefore)
}

func TestFUSEStableInoProperty(t *testing.T) {
	specialGen := rapid.SampledFrom([]string{
		"0000000000000000.erofs",
		"0100000000000000.erofs",
		"0200000000000000.erofs",
		"0000000000000000",
		"0100000000000000",
		"0200000000000000",
		"",
		".erofs",
		"abc.erofs",
		"01020304050607.erofs",
		"010203040506070.erofs",
		"0000000000000001.erofs",
	})
	hexGen := rapid.Custom(func(rt *rapid.T) string {
		raw := rapid.SliceOfN(rapid.Byte(), 8, 32).Draw(rt, "raw")
		s := hex.EncodeToString(raw)
		if rapid.Bool().Draw(rt, "suffix") {
			s += ".erofs"
		}
		return s
	})
	nameGen := rapid.OneOf(rapid.String(), specialGen, hexGen)
	encodePrefix := func(v uint64, tail []byte, suffix bool) string {
		buf := make([]byte, 8+len(tail))
		binary.LittleEndian.PutUint64(buf[:8], v)
		copy(buf[8:], tail)
		s := hex.EncodeToString(buf)
		if suffix {
			s += ".erofs"
		}
		return s
	}

	var hitSuffix, hitHex8, hitInoGt2, hitHex8Ino2, hitDistinct int
	rapid.Check(t, func(rt *rapid.T) {
		name := nameGen.Draw(rt, "name")
		ino := stableIno(name)
		if ino < 2 {
			rt.Fatalf("stableIno(%q) = %d, want >= 2", name, ino)
		}
		if got := stableIno(name); got != ino {
			rt.Fatalf("stableIno(%q) not deterministic: %d vs %d", name, ino, got)
		}
		if strings.HasSuffix(name, ".erofs") {
			hitSuffix++
		}
		if b, err := hex.DecodeString(strings.TrimSuffix(name, ".erofs")); err == nil && len(b) >= 8 {
			hitHex8++
			if ino == 2 {
				hitHex8Ino2++
			}
		}
		if ino > 2 {
			hitInoGt2++
		}

		v1 := rapid.Uint64Min(2).Draw(rt, "v1")
		v2 := rapid.Uint64Min(2).Draw(rt, "v2")
		tail1 := rapid.SliceOfN(rapid.Byte(), 0, 24).Draw(rt, "tail1")
		tail2 := rapid.SliceOfN(rapid.Byte(), 0, 24).Draw(rt, "tail2")
		n1 := encodePrefix(v1, tail1, rapid.Bool().Draw(rt, "suf1"))
		n2 := encodePrefix(v2, tail2, rapid.Bool().Draw(rt, "suf2"))
		i1, i2 := stableIno(n1), stableIno(n2)
		if i1 < 2 || i2 < 2 {
			rt.Fatalf("stableIno(%q)=%d stableIno(%q)=%d, want >= 2", n1, i1, n2, i2)
		}
		if v1 != v2 {
			hitDistinct++
			if i1 == i2 {
				rt.Fatalf("distinct prefixes %#x and %#x produced same inode %d", v1, v2, i1)
			}
		}
	})
	t.Logf("reach: suffix=%d hex8=%d inoGt2=%d hex8Ino2=%d distinct=%d",
		hitSuffix, hitHex8, hitInoGt2, hitHex8Ino2, hitDistinct)
}

func TestFUSERegistryStateMachineProperty(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	defer goleak.VerifyNone(t, ignore)
	fdBefore := snapshotOpenFDs(t)

	type smEntry struct {
		host   string
		repo   string
		digest string
		fx     fuseFixture
	}
	entries := []smEntry{
		{"reg-a.example", "proj/one", strings.Repeat("1", 64), newDistinctFUSEFixture(t, 0)},
		{"reg-a.example", "proj/two", strings.Repeat("1", 64), newDistinctFUSEFixture(t, 1)},
		{"reg-b.example", "proj/one", strings.Repeat("1", 64), newDistinctFUSEFixture(t, 2)},
		{"reg-a.example", "proj/one", strings.Repeat("2", 64), newDistinctFUSEFixture(t, 3)},
	}
	blobs := make(map[string][]byte, len(entries))
	for _, e := range entries {
		blobs[e.fx.blobID] = e.fx.blobBytes
	}
	dir := t.TempDir()
	var hitReg, hitUnreg, hitLookupHit, hitLookupMiss, hitRead, hitRawRead, hitForget int

	rapid.Check(t, func(rt *rapid.T) {
		store := newMultiBlobStore(blobs, nil)
		root, raw, cb := newTestNodeFS(store)
		live := make(map[string]*RAFSImage)
		lookups := make(map[uint64]uint64)
		nodeByName := make(map[string]uint64)
		nameByNode := make(map[uint64]string)
		defer func() {
			for _, img := range live {
				_ = img.Close()
			}
		}()

		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for range steps {
			ent := entries[rapid.IntRange(0, len(entries)-1).Draw(rt, "entry")]
			name := imageScopeKey(ent.host, ent.repo, ent.digest) + ".erofs"
			op := rapid.IntRange(0, 5).Draw(rt, "op")
			switch op {
			case 0: // register
				hitReg++
				if old, ok := live[name]; ok {
					_ = old.Close()
					delete(live, name)
				}
				img := ent.fx.openImage(rt, dir, ent.digest, ent.host, ent.repo)
				if got := root.Register(img); got != name {
					_ = img.Close()
					rt.Fatalf("Register returned %q, want %q", got, name)
				}
				live[name] = img
			case 1: // unregister
				hitUnreg++
				beforeNotices := len(cb.notices())
				root.Unregister(name)
				afterNotices := cb.notices()
				if len(afterNotices) != beforeNotices+1 || afterNotices[len(afterNotices)-1] != name {
					rt.Fatalf("Unregister(%q) notices = %v (before len %d)", name, afterNotices, beforeNotices)
				}
				if old, ok := live[name]; ok {
					_ = old.Close()
					delete(live, name)
				}
			case 2: // lookup
				var out fuse.EntryOut
				st := raw.Lookup(nil, &fuse.InHeader{NodeId: 1}, name, &out)
				if img, ok := live[name]; ok {
					hitLookupHit++
					if st != fuse.OK {
						rt.Fatalf("Lookup(live %q) = %v, want OK", name, st)
					}
					if out.Attr.Size != img.TotalSize || out.Attr.Ino != stableIno(name) {
						rt.Fatalf("Lookup(%q) attr size=%d ino=%d, want size=%d ino=%d",
							name, out.Attr.Size, out.Attr.Ino, img.TotalSize, stableIno(name))
					}
					lookups[out.NodeId]++
					nodeByName[name] = out.NodeId
					nameByNode[out.NodeId] = name
				} else {
					hitLookupMiss++
					if st != fuse.ENOENT {
						rt.Fatalf("Lookup(absent %q) = %v, want ENOENT", name, st)
					}
				}
			case 3: // read
				hitRead++
				node := &erofsFileNode{root: root, store: store, name: name, ino: stableIno(name)}
				off := rapid.Int64Range(0, int64(len(ent.fx.oracle))-1).Draw(rt, "off")
				buf := bytes.Repeat([]byte{0x5a}, 128)
				res, errno := node.Read(context.Background(), nil, buf, off)
				_, isLive := live[name]
				end := min(int(off)+128, len(ent.fx.oracle))
				want := ent.fx.oracle[off:end]
				if !isLive {
					if errno != syscall.ENOENT {
						rt.Fatalf("Read(absent) = %v, want ENOENT", errno)
					}
				} else {
					if errno != 0 {
						rt.Fatalf("Read(live) = %v, want 0", errno)
					}
					got, st := res.Bytes(nil)
					if st != fuse.OK || !bytes.Equal(got, want) {
						rt.Fatalf("Read(live, off=%d) st=%v mismatch", off, st)
					}
				}
				if nid, ok := nodeByName[name]; ok {
					hitRawRead++
					rawBuf := bytes.Repeat([]byte{0x3c}, 128)
					rawRes, rawSt := raw.Read(nil, &fuse.ReadIn{
						InHeader: fuse.InHeader{NodeId: nid},
						Offset:   uint64(off),
						Size:     uint32(len(rawBuf)),
					}, rawBuf)
					if !isLive {
						if rawSt != fuse.ENOENT {
							rt.Fatalf("raw.Read(absent) = %v, want ENOENT", rawSt)
						}
					} else {
						if rawSt != fuse.OK {
							rt.Fatalf("raw.Read(live) = %v, want OK", rawSt)
						}
						rawGot, st := rawRes.Bytes(nil)
						if st != fuse.OK || !bytes.Equal(rawGot, want) {
							rt.Fatalf("raw.Read(live, off=%d) st=%v mismatch", off, st)
						}
					}
				}
			case 4: // forget a tracked node
				if len(lookups) > 0 {
					ids := make([]uint64, 0, len(lookups))
					for id := range lookups {
						ids = append(ids, id)
					}
					slices.Sort(ids)
					id := rapid.SampledFrom(ids).Draw(rt, "forgetID")
					n := rapid.Uint64Range(1, lookups[id]).Draw(rt, "nlookup")
					raw.Forget(id, n)
					lookups[id] -= n
					if lookups[id] == 0 {
						delete(lookups, id)
						if nm, ok := nameByNode[id]; ok {
							if nodeByName[nm] == id {
								delete(nodeByName, nm)
							}
							delete(nameByNode, id)
						}
					}
					hitForget++
				}
			case 5: // lookup random non-registered traversal string
				bad := rapid.SampledFrom([]string{"", ".", "..", "../" + name, name + "/x"}).Draw(rt, "bad")
				var out fuse.EntryOut
				if st := raw.Lookup(nil, &fuse.InHeader{NodeId: 1}, bad, &out); st != fuse.ENOENT {
					rt.Fatalf("Lookup(%q) = %v, want ENOENT", bad, st)
				}
			}

			// Invariants: Readdir matches live set with no duplicates; no unregistered entry stays in root.Children().
			gotEntries := readAllDirEntries(rt, root)
			seen := make(map[string]bool, len(gotEntries))
			for _, e := range gotEntries {
				if seen[e.Name] {
					rt.Fatalf("Readdir returned duplicate %q", e.Name)
				}
				seen[e.Name] = true
				if _, ok := live[e.Name]; !ok {
					rt.Fatalf("Readdir returned unregistered %q", e.Name)
				}
				if e.Mode != fuse.S_IFREG || e.Ino != stableIno(e.Name) {
					rt.Fatalf("Readdir entry %q mode=%o ino=%d, want mode=%o ino=%d",
						e.Name, e.Mode, e.Ino, fuse.S_IFREG, stableIno(e.Name))
				}
			}
			if len(seen) != len(live) {
				rt.Fatalf("Readdir unique len = %d, want %d", len(seen), len(live))
			}
			for childName := range root.Children() {
				if _, ok := live[childName]; !ok {
					rt.Fatalf("root.Children retained unregistered %q", childName)
				}
			}
		}
	})

	t.Logf("reach: reg=%d unreg=%d lookupHit=%d lookupMiss=%d read=%d rawRead=%d forget=%d",
		hitReg, hitUnreg, hitLookupHit, hitLookupMiss, hitRead, hitRawRead, hitForget)
	assertNoLeakedFDs(t, fdBefore)
}

func TestFUSEConcurrentRegisterUnregisterAndRead(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	defer goleak.VerifyNone(t, ignore)
	fdBefore := snapshotOpenFDs(t)

	fx := newFUSEFixture(t)
	store := fx.newStore(nil)
	root, raw, _ := newTestNodeFS(store)
	dir := t.TempDir()
	digestHex := strings.Repeat("9", 64)
	bootPath := filepath.Join(dir, "shared.boot")
	if err := os.WriteFile(bootPath, fx.bootBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	name := imageScopeKey("reg.example", "proj/conc", digestHex) + ".erofs"
	node := &erofsFileNode{root: root, store: store, name: name, ino: stableIno(name)}

	stop := make(chan struct{})
	errCh := make(chan error, 16)
	var wg sync.WaitGroup

	// Readers exercise metadata and blob reads, getattr, open, lookup, and readdir.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			buf := make([]byte, 512)
			offsets := []int64{0, 1024, 4 * erofsBlockSize, 5 * erofsBlockSize}
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				off := offsets[(i+id)%len(offsets)]
				res, errno := node.Read(context.Background(), nil, buf, off)
				switch errno {
				case 0:
					got, st := res.Bytes(nil)
					if st != fuse.OK || !bytes.Equal(got, fx.oracle[off:off+512]) {
						errCh <- fmt.Errorf("corrupt read at off=%d st=%v", off, st)
						return
					}
				case syscall.ENOENT, syscall.EIO:
				default:
					errCh <- fmt.Errorf("unexpected Read errno: %v", errno)
					return
				}

				var attr fuse.AttrOut
				if e := node.Getattr(context.Background(), nil, &attr); e != 0 && e != syscall.ENOENT {
					errCh <- fmt.Errorf("unexpected Getattr errno: %v", e)
					return
				}
				if _, _, e := node.Open(context.Background(), syscall.O_RDONLY); e != 0 && e != syscall.ENOENT {
					errCh <- fmt.Errorf("unexpected Open errno: %v", e)
					return
				}
				var out fuse.EntryOut
				if st := raw.Lookup(nil, &fuse.InHeader{NodeId: 1}, name, &out); st != fuse.OK && st != fuse.ENOENT {
					errCh <- fmt.Errorf("unexpected Lookup status: %v", st)
					return
				}
				ds, e := root.Readdir(context.Background())
				if e != 0 {
					errCh <- fmt.Errorf("unexpected Readdir errno: %v", e)
					return
				}
				for ds.HasNext() {
					_, _ = ds.Next()
				}
				ds.Close()
			}
		}(r)
	}

	for i := 0; i < 60; i++ {
		img, err := ParseRAFSv6Boot(bootPath, digestHex, "reg.example/proj/conc@sha256:"+digestHex, "reg.example", "proj/conc")
		if err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("ParseRAFSv6Boot iter %d: %v", i, err)
		}
		root.Register(img)
		root.Unregister(name)
		if err := img.Close(); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("img.Close iter %d: %v", i, err)
		}
	}
	close(stop)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}

	// Deterministically overlap an in-flight blob read with Unregister and Close.
	bStore := fx.newStore(nil)
	baseRT := bStore.httpClient.Transport
	readStarted := make(chan struct{})
	releaseRead := make(chan struct{})
	var gateOnce sync.Once
	bStore.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gateOnce.Do(func() {
			close(readStarted)
			<-releaseRead
		})
		return baseRT.RoundTrip(r)
	})
	bRoot, _, _ := newTestNodeFS(bStore)
	bImg, err := ParseRAFSv6Boot(bootPath, digestHex, "reg.example/proj/conc@sha256:"+digestHex, "reg.example", "proj/conc")
	if err != nil {
		t.Fatalf("ParseRAFSv6Boot barrier: %v", err)
	}
	bRoot.Register(bImg)
	bNode := &erofsFileNode{root: bRoot, store: bStore, name: name, ino: stableIno(name)}
	type readOutcome struct {
		data  []byte
		st    fuse.Status
		errno syscall.Errno
	}
	const barrierOff = 4 * erofsBlockSize
	readDone := make(chan readOutcome, 1)
	go func() {
		buf := bytes.Repeat([]byte{0x5a}, 512)
		res, errno := bNode.Read(context.Background(), nil, buf, barrierOff)
		if errno != 0 {
			readDone <- readOutcome{errno: errno}
			return
		}
		got, st := res.Bytes(nil)
		readDone <- readOutcome{data: bytes.Clone(got), st: st}
	}()
	<-readStarted
	bRoot.Unregister(name)
	closeErr := bImg.Close()
	close(releaseRead)
	outcome := <-readDone
	if closeErr != nil {
		t.Fatalf("bImg.Close: %v", closeErr)
	}
	switch outcome.errno {
	case 0:
		if outcome.st != fuse.OK || !bytes.Equal(outcome.data, fx.oracle[barrierOff:barrierOff+512]) {
			t.Fatalf("in-flight blob read returned corrupt data (st=%v, len=%d)", outcome.st, len(outcome.data))
		}
	case syscall.EIO:
	default:
		t.Fatalf("in-flight blob read errno = %v, want 0 or EIO", outcome.errno)
	}

	assertNoLeakedFDs(t, fdBefore)
}
