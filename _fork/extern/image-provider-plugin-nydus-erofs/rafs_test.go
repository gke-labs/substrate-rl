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
	"context"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	"github.com/klauspost/compress/zstd"
)

func buildTestBootBytes(t *testing.T, blobID string, digestAlgo uint32, comp0, comp1, plain0, plain1 []byte) ([]byte, []byte) {
	t.Helper()
	blobBytes := append(append([]byte{}, comp0...), comp1...)
	boot := make([]byte, 12*1024)
	binary.LittleEndian.PutUint32(boot[1024:], erofsSuperMagic)
	boot[1024+12] = 12                                // 4096-byte blocks
	binary.LittleEndian.PutUint16(boot[1024+86:], 1)  // extra_devices = 1
	binary.LittleEndian.PutUint16(boot[1024+88:], 11) // devt_slotoff = 11 (1408)

	// SBExt at 0x480
	binary.LittleEndian.PutUint64(boot[0x480+8:], 0x1000)  // blob_table_offset
	binary.LittleEndian.PutUint32(boot[0x480+16:], 256)    // blob_table_size
	binary.LittleEndian.PutUint64(boot[0x480+24:], 0x2000) // chunk_table_offset
	binary.LittleEndian.PutUint64(boot[0x480+32:], 160)    // chunk_table_size (2 * 80)

	// Device table at 1408 (0x580)
	copy(boot[1408:1408+64], blobID)
	binary.LittleEndian.PutUint32(boot[1408+64:], 2) // 2 blocks = 8 KiB
	binary.LittleEndian.PutUint32(boot[1408+68:], 4) // mapped_blkaddr = 4 (offset 16 KiB)

	// Blob table at 0x1000
	copy(boot[0x1000:0x1000+64], blobID)
	binary.LittleEndian.PutUint32(boot[0x1000+0x4c:], compAlgoZstd)
	binary.LittleEndian.PutUint32(boot[0x1000+0x50:], digestAlgo)
	binary.LittleEndian.PutUint64(boot[0x1000+0x58:], uint64(len(blobBytes)))
	binary.LittleEndian.PutUint64(boot[0x1000+0x60:], 8192)

	var h0, h1 [32]byte
	if digestAlgo == digestAlgoSha256 {
		h0 = sha256.Sum256(plain0)
		h1 = sha256.Sum256(plain1)
	} else {
		h0 = blake3Sum256(plain0)
		h1 = blake3Sum256(plain1)
	}

	// Chunk 0 at 0x2000 (uoff=0, coff=0)
	copy(boot[0x2000:0x2000+32], h0[:])
	binary.LittleEndian.PutUint32(boot[0x2000+32:], 0)
	binary.LittleEndian.PutUint32(boot[0x2000+36:], chunkFlagCompressed)
	binary.LittleEndian.PutUint32(boot[0x2000+40:], uint32(len(comp0)))
	binary.LittleEndian.PutUint32(boot[0x2000+44:], uint32(len(plain0)))
	binary.LittleEndian.PutUint64(boot[0x2000+48:], 0)
	binary.LittleEndian.PutUint64(boot[0x2000+56:], 0)

	// Chunk 1 at 0x2050 (uoff=4096, coff=len(comp0))
	copy(boot[0x2050:0x2050+32], h1[:])
	binary.LittleEndian.PutUint32(boot[0x2050+32:], 0)
	binary.LittleEndian.PutUint32(boot[0x2050+36:], chunkFlagCompressed)
	binary.LittleEndian.PutUint32(boot[0x2050+40:], uint32(len(comp1)))
	binary.LittleEndian.PutUint32(boot[0x2050+44:], uint32(len(plain1)))
	binary.LittleEndian.PutUint64(boot[0x2050+48:], uint64(len(comp0)))
	binary.LittleEndian.PutUint64(boot[0x2050+56:], 4096)

	return boot, blobBytes
}

func TestRAFSv6ParseAndLazyRead(t *testing.T) {
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	plain0 := []byte("hello from lazy erofs chunk zero")
	plain1 := []byte("second chunk at 4KiB boundary!!")
	comp0 := enc.EncodeAll(plain0, nil)
	comp1 := enc.EncodeAll(plain1, nil)
	blobID := strings.Repeat("a", 64)

	for _, tc := range []struct {
		name string
		algo uint32
	}{
		{"sha256", digestAlgoSha256},
		{"blake3", digestAlgoBlake3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			boot, blobBytes := buildTestBootBytes(t, blobID, tc.algo, comp0, comp1, plain0, plain1)
			bootPath := filepath.Join(t.TempDir(), "test.boot")
			if err := os.WriteFile(bootPath, boot, 0o644); err != nil {
				t.Fatal(err)
			}

			ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.ServeContent(w, r, "blob", testZeroTime, strings.NewReader(string(blobBytes)))
			}))
			defer ts.Close()
			host := strings.TrimPrefix(ts.URL, "https://")

			img, err := ParseRAFSv6Boot(bootPath, strings.Repeat("b", 64), host+"/repo@sha256:"+strings.Repeat("b", 64), host, "repo")
			if err != nil {
				t.Fatalf("ParseRAFSv6Boot: %v", err)
			}
			defer img.Close()

			if img.TotalSize != 6*4096 {
				t.Fatalf("TotalSize = %d, want %d", img.TotalSize, 6*4096)
			}

			store := newBlobStore(4<<20, 4<<20)
			store.httpClient = ts.Client()

			// 1. Read superblock metadata directly from boot file.
			sbBuf := make([]byte, 4)
			n, err := store.ReadAt(context.Background(), img, sbBuf, 1024)
			if err != nil || n != 4 || binary.LittleEndian.Uint32(sbBuf) != erofsSuperMagic {
				t.Fatalf("metadata ReadAt: n=%d err=%v got=0x%x", n, err, binary.LittleEndian.Uint32(sbBuf))
			}

			// 2. Read spanning both device chunks (virtual offset 4*4096 .. 6*4096).
			buf := make([]byte, 8192)
			n, err = store.ReadAt(context.Background(), img, buf, 4*4096)
			if err != nil || n != 8192 {
				t.Fatalf("device ReadAt: n=%d err=%v", n, err)
			}
			if string(buf[:len(plain0)]) != string(plain0) {
				t.Fatalf("chunk0 mismatch: got %q want %q", string(buf[:len(plain0)]), string(plain0))
			}
			if string(buf[4096:4096+len(plain1)]) != string(plain1) {
				t.Fatalf("chunk1 mismatch: got %q want %q", string(buf[4096:4096+len(plain1)]), string(plain1))
			}
			for i := len(plain0); i < 4096; i++ {
				if buf[i] != 0 {
					t.Fatalf("non-zero pad at %d: %d", i, buf[i])
				}
			}

			// 3. Second read hits L1 chunk cache with 0 new misses.
			missesBefore := store.chunkMisses.Load()
			_, err = store.ReadAt(context.Background(), img, buf, 4*4096)
			if err != nil {
				t.Fatalf("cached ReadAt: %v", err)
			}
			if store.chunkMisses.Load() != missesBefore {
				t.Fatalf("expected L1 chunk cache hit, misses increased from %d to %d", missesBefore, store.chunkMisses.Load())
			}

			// 4. Verify CanProvide accepts LAYER_FORM_EROFS and declines LAYER_FORM_DIRS.
			srv := newNydusEROFSServer(store, newEROFSRoot(store), t.TempDir(), t.TempDir())
			resErofs, err := srv.CanProvide(context.Background(), &imageprovider.CanProvideRequest{Form: imageprovider.LayerForm_LAYER_FORM_EROFS})
			if err != nil || !resErofs.GetCanProvide() {
				t.Fatalf("CanProvide(EROFS) = %v, %v; want true", resErofs, err)
			}
			resDirs, err := srv.CanProvide(context.Background(), &imageprovider.CanProvideRequest{Form: imageprovider.LayerForm_LAYER_FORM_DIRS})
			if err != nil || resDirs.GetCanProvide() {
				t.Fatalf("CanProvide(DIRS) = %v, %v; want false", resDirs, err)
			}
		})
	}
}

func TestRAFSv6RejectsTamperedChunkAndMalformedHeaders(t *testing.T) {
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	plain0 := []byte("victim chunk contents 0123456789")
	evil0 := []byte("poison chunk contents 0123456789") // same length, different bytes
	plain1 := []byte("second chunk at 4KiB boundary!!")
	compEvil := enc.EncodeAll(evil0, nil)
	comp1 := enc.EncodeAll(plain1, nil)
	blobID := strings.Repeat("a", 64)
	digestHex := strings.Repeat("b", 64)

	// Poisoned chunk: boot declares ChunkID of plain0, blob serves evil0.
	boot, blobBytes := buildTestBootBytes(t, blobID, digestAlgoSha256, compEvil, comp1, plain0, plain1)
	bootPath := filepath.Join(t.TempDir(), "poison.boot")
	if err := os.WriteFile(bootPath, boot, 0o644); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "blob", testZeroTime, strings.NewReader(string(blobBytes)))
	}))
	defer ts.Close()
	host := strings.TrimPrefix(ts.URL, "https://")

	img, err := ParseRAFSv6Boot(bootPath, digestHex, host+"/repo@sha256:"+digestHex, host, "repo")
	if err != nil {
		t.Fatalf("ParseRAFSv6Boot: %v", err)
	}
	defer img.Close()

	store := newBlobStore(4<<20, 4<<20)
	store.httpClient = ts.Client()
	buf := make([]byte, 4096)
	if _, err := store.ReadAt(context.Background(), img, buf, 4*4096); err == nil {
		t.Fatal("ReadAt succeeded on tampered chunk, want digest mismatch error")
	}
	// Poisoned chunk must NOT be inserted into chunkCache.
	if _, cached := store.chunkCache.Get(chunkCacheKey(digestAlgoSha256, img.Devices[0].Chunks[0].ChunkID)); cached {
		t.Fatal("tampered chunk was inserted into chunkCache")
	}

	// Malformed boot header cases.
	baseBoot, _ := buildTestBootBytes(t, blobID, digestAlgoSha256, compEvil, comp1, evil0, plain1)
	malformed := []struct {
		name   string
		mutate func([]byte)
	}{
		{
			name: "blobTableOff uint64 overflow",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint64(b[0x480+8:], math.MaxUint64-127)
				binary.LittleEndian.PutUint32(b[0x480+16:], 256)
			},
		},
		{
			name: "chunkTableOff uint64 overflow",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint64(b[0x480+24:], math.MaxUint64-39)
				binary.LittleEndian.PutUint64(b[0x480+32:], 80)
			},
		},
		{
			name: "blobTableSize not multiple of 256",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint32(b[0x480+16:], 200)
			},
		},
		{
			name: "invalid BlobID",
			mutate: func(b []byte) {
				copy(b[0x1000:0x1000+64], "../../etc/passwd"+strings.Repeat("\x00", 48))
			},
		},
		{
			name: "unsupported digest algorithm",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint32(b[0x1000+0x50:], 99)
			},
		},
		{
			name: "chunk UncompSize exceeds cap",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint32(b[0x2000+44:], maxChunkUncompSize+1)
			},
		},
		{
			name: "chunk CompOff overflow past CompSize",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint64(b[0x2000+48:], math.MaxUint64-5)
			},
		},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			b := append([]byte(nil), baseBoot...)
			tc.mutate(b)
			p := filepath.Join(t.TempDir(), "bad.boot")
			if err := os.WriteFile(p, b, 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := ParseRAFSv6Boot(p, digestHex, "h/r@sha256:"+digestHex, "h", "r"); err == nil {
				t.Errorf("ParseRAFSv6Boot accepted malformed boot (%s)", tc.name)
			}
		})
	}
}

var testZeroTime = time.Time{}
