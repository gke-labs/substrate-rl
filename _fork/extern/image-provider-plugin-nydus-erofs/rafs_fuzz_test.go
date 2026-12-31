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
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/pierrec/lz4/v4"
)

func buildFuzzBootSeed(compAlgo, digestAlgo uint32, numDevs int, comp0, comp1, plain0, plain1 []byte) []byte {
	blobLen := uint64(len(comp0) + len(comp1))
	boot := make([]byte, 12*1024)
	binary.LittleEndian.PutUint32(boot[erofsSuperOffset:], erofsSuperMagic)
	boot[erofsSuperOffset+12] = 12
	binary.LittleEndian.PutUint16(boot[erofsSuperOffset+86:], uint16(numDevs))
	binary.LittleEndian.PutUint16(boot[erofsSuperOffset+88:], 11) // 1408

	binary.LittleEndian.PutUint64(boot[rafsV6SBExtOffset+8:], 0x1000)
	binary.LittleEndian.PutUint32(boot[rafsV6SBExtOffset+16:], uint32(numDevs*rafsV6BlobEntSize))
	binary.LittleEndian.PutUint64(boot[rafsV6SBExtOffset+24:], 0x2000)
	binary.LittleEndian.PutUint64(boot[rafsV6SBExtOffset+32:], uint64(2*rafsV6ChunkSize))

	for i := 0; i < numDevs; i++ {
		blobID := strings.Repeat(string(rune('a'+i)), 64)
		doff := 1408 + i*erofsDevSlotSize
		copy(boot[doff:doff+64], blobID)
		binary.LittleEndian.PutUint32(boot[doff+64:], 2)
		binary.LittleEndian.PutUint32(boot[doff+68:], uint32(4+i*2))

		boff := 0x1000 + i*rafsV6BlobEntSize
		copy(boot[boff:boff+64], blobID)
		binary.LittleEndian.PutUint32(boot[boff+0x4c:], compAlgo)
		binary.LittleEndian.PutUint32(boot[boff+0x50:], digestAlgo)
		binary.LittleEndian.PutUint64(boot[boff+0x58:], blobLen)
		binary.LittleEndian.PutUint64(boot[boff+0x60:], 8192)
	}

	hash := func(p []byte) [32]byte {
		if digestAlgo == digestAlgoSha256 {
			return sha256.Sum256(p)
		}
		return blake3Sum256(p)
	}
	h0, h1 := hash(plain0), hash(plain1)
	copy(boot[0x2000:0x2020], h0[:])
	binary.LittleEndian.PutUint32(boot[0x2000+32:], 0)
	binary.LittleEndian.PutUint32(boot[0x2000+36:], chunkFlagCompressed)
	binary.LittleEndian.PutUint32(boot[0x2000+40:], uint32(len(comp0)))
	binary.LittleEndian.PutUint32(boot[0x2000+44:], uint32(len(plain0)))
	binary.LittleEndian.PutUint64(boot[0x2000+48:], 0)
	binary.LittleEndian.PutUint64(boot[0x2000+56:], 0)

	copy(boot[0x2050:0x2070], h1[:])
	binary.LittleEndian.PutUint32(boot[0x2050+32:], uint32(numDevs-1))
	binary.LittleEndian.PutUint32(boot[0x2050+36:], chunkFlagCompressed)
	binary.LittleEndian.PutUint32(boot[0x2050+40:], uint32(len(comp1)))
	binary.LittleEndian.PutUint32(boot[0x2050+44:], uint32(len(plain1)))
	binary.LittleEndian.PutUint64(boot[0x2050+48:], uint64(len(comp0)))
	binary.LittleEndian.PutUint64(boot[0x2050+56:], 4096)
	return boot
}

func FuzzParseRAFS(f *testing.F) {
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		f.Fatal(err)
	}
	defer enc.Close()

	p0 := []byte("hello from lazy erofs chunk zero")
	p1 := []byte("second chunk at 4KiB boundary!!")
	c0 := enc.EncodeAll(p0, nil)
	c1 := enc.EncodeAll(p1, nil)

	f.Add(buildFuzzBootSeed(compAlgoZstd, digestAlgoSha256, 1, c0, c1, p0, p1))
	f.Add(buildFuzzBootSeed(compAlgoZstd, digestAlgoBlake3, 1, c0, c1, p0, p1))
	f.Add(buildFuzzBootSeed(compAlgoNone, digestAlgoSha256, 2, p0, p1, p0, p1))
	f.Add(buildFuzzBootSeed(compAlgoLZ4Block, digestAlgoBlake3, 1, p0, p1, p0, p1))
	f.Add(buildFuzzBootSeed(compAlgoGzip, digestAlgoSha256, 2, p0, p1, p0, p1))

	// Zero-chunk and zero-UncompSize seeds.
	zeroChunks := buildFuzzBootSeed(compAlgoZstd, digestAlgoSha256, 1, c0, c1, p0, p1)
	binary.LittleEndian.PutUint64(zeroChunks[rafsV6SBExtOffset+32:], 0)
	f.Add(zeroChunks)

	zeroUncomp := buildFuzzBootSeed(compAlgoZstd, digestAlgoSha256, 1, c0, c1, p0, p1)
	binary.LittleEndian.PutUint32(zeroUncomp[0x2000+44:], 0)
	f.Add(zeroUncomp)

	// Overflowing table offset and unaligned file size seeds.
	overflow := buildFuzzBootSeed(compAlgoZstd, digestAlgoSha256, 1, c0, c1, p0, p1)
	binary.LittleEndian.PutUint64(overflow[rafsV6SBExtOffset+8:], math.MaxUint64-127)
	f.Add(overflow)
	f.Add(append(buildFuzzBootSeed(compAlgoNone, digestAlgoSha256, 1, p0, p1, p0, p1), 0x01, 0x02))
	f.Add([]byte{})
	f.Add(make([]byte, erofsSuperOffset+256))

	digestHex := strings.Repeat("b", 64)
	dir := f.TempDir()
	bootPath := filepath.Join(dir, "fuzz.boot")

	f.Fuzz(func(t *testing.T, data []byte) {
		if err := os.WriteFile(bootPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		img, err := ParseRAFSv6Boot(bootPath, digestHex, "reg.example/repo@sha256:"+digestHex, "reg.example", "repo")
		if err != nil {
			return
		}
		defer func() {
			if cerr := img.Close(); cerr != nil {
				t.Errorf("img.Close: %v", cerr)
			}
		}()

		if img.BootSize != uint64(len(data)) {
			t.Fatalf("BootSize = %d, want %d", img.BootSize, len(data))
		}
		if img.TotalSize < img.BootSize || img.TotalSize%erofsBlockSize != 0 {
			t.Fatalf("invalid TotalSize=%d for BootSize=%d", img.TotalSize, img.BootSize)
		}
		if !isHex64(img.CacheKey) {
			t.Fatalf("invalid CacheKey %q", img.CacheKey)
		}
		if len(img.Devices) == 0 {
			t.Fatal("parsed image has 0 devices")
		}
		for i := range img.Devices {
			dev := &img.Devices[i]
			if i > 0 && dev.VirtualStart < img.Devices[i-1].VirtualStart {
				t.Fatalf("devices not sorted at %d", i)
			}
			if !isHex64(dev.BlobID) {
				t.Fatalf("invalid device BlobID %q", dev.BlobID)
			}
			if dev.DigestAlgo != digestAlgoBlake3 && dev.DigestAlgo != digestAlgoSha256 {
				t.Fatalf("invalid DigestAlgo %d", dev.DigestAlgo)
			}
			if dev.VirtualEnd < dev.VirtualStart || dev.VirtualEnd > img.TotalSize {
				t.Fatalf("device range [%d, %d) outside TotalSize %d", dev.VirtualStart, dev.VirtualEnd, img.TotalSize)
			}
			nonOverlapping := true
			for j, ch := range dev.Chunks {
				if ch.UncompSize == 0 || ch.UncompSize > maxChunkUncompSize {
					t.Fatalf("chunk UncompSize %d out of bounds", ch.UncompSize)
				}
				if ch.CompSize == 0 || ch.CompSize > maxChunkCompSize {
					t.Fatalf("chunk CompSize %d out of bounds", ch.CompSize)
				}
				if ch.UncompOff > math.MaxUint64-uint64(ch.UncompSize) {
					t.Fatalf("chunk UncompOff overflow: %d+%d", ch.UncompOff, ch.UncompSize)
				}
				if dev.CompSize == 0 || ch.CompOff > dev.CompSize || uint64(ch.CompSize) > dev.CompSize-ch.CompOff {
					t.Fatalf("chunk CompOff out of bounds: [%d+%d) vs %d", ch.CompOff, ch.CompSize, dev.CompSize)
				}
				if j > 0 {
					prev := dev.Chunks[j-1]
					if ch.UncompOff < prev.UncompOff {
						t.Fatalf("chunks not sorted at %d", j)
					}
					if prev.UncompOff+uint64(prev.UncompSize) > ch.UncompOff {
						nonOverlapping = false
					}
				}
			}

			// Check FindOverlappingChunks on boundary ranges. Overlapping chunks
			// are accepted by ParseRAFSv6Boot and tracked separately in bug_repro_test.go.
			queries := [][2]uint64{{0, 0}, {0, 1}, {0, 8192}, {4095, 4097}, {math.MaxUint64 - 10, math.MaxUint64}, {10, 5}}
			for _, q := range queries {
				got := dev.FindOverlappingChunks(q[0], q[1])
				if !nonOverlapping || len(dev.Chunks) > 256 {
					continue
				}
				var want []RAFSChunk
				if q[1] > q[0] {
					for _, ch := range dev.Chunks {
						if ch.UncompOff < q[1] && ch.UncompOff+uint64(ch.UncompSize) > q[0] {
							want = append(want, ch)
						}
					}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("FindOverlappingChunks(%d, %d) got %d chunks, want %d", q[0], q[1], len(got), len(want))
				}
			}
		}
	})
}

func FuzzDecompressChunk(f *testing.F) {
	plain := bytes.Repeat([]byte("nydus-erofs-fuzz-payload-0123456789!"), 64)
	f.Add(compAlgoNone, uint32(0), uint32(len(plain)), plain)
	f.Add(compAlgoNone, chunkFlagCompressed, uint32(len(plain)), plain)

	lz4Buf := make([]byte, lz4.CompressBlockBound(len(plain)))
	if n, err := lz4.CompressBlock(plain, lz4Buf, nil); err == nil && n > 0 {
		f.Add(compAlgoLZ4Block, chunkFlagCompressed, uint32(len(plain)), lz4Buf[:n])
		f.Add(compAlgoLZ4Block, chunkFlagCompressed, uint32(4), lz4Buf[:n])
	}

	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write(plain)
	_ = gw.Close()
	f.Add(compAlgoGzip, chunkFlagCompressed, uint32(len(plain)), gzBuf.Bytes())
	f.Add(compAlgoGzip, chunkFlagCompressed, uint32(4), gzBuf.Bytes())

	enc, err := zstd.NewWriter(nil)
	if err != nil {
		f.Fatal(err)
	}
	defer enc.Close()
	zSingle := enc.EncodeAll(plain, nil)
	f.Add(compAlgoZstd, chunkFlagCompressed, uint32(len(plain)), zSingle)
	// Two-block zstd frame (> 128 KiB input forces at least two zstd blocks).
	twoBlockPlain := fillPattern(200*1024, 0, 7)
	zTwoBlock := enc.EncodeAll(twoBlockPlain, nil)
	f.Add(compAlgoZstd, chunkFlagCompressed, uint32(len(twoBlockPlain)), zTwoBlock)
	// Concatenated two-frame zstd input.
	f.Add(compAlgoZstd, chunkFlagCompressed, uint32(2*len(plain)), append(bytes.Clone(zSingle), zSingle...))
	// Highly compressible zstd payload (512 KiB of zeros) with small declared uncompSize.
	zZeros := enc.EncodeAll(make([]byte, 512*1024), nil)
	f.Add(compAlgoZstd, chunkFlagCompressed, uint32(1), zZeros)
	// Unsupported algorithm and empty input.
	f.Add(uint32(4), chunkFlagCompressed, uint32(16), plain[:16])
	f.Add(compAlgoZstd, chunkFlagCompressed, uint32(16), []byte{})

	store := newBlobStore(0, 0)
	blobID := strings.Repeat("c", 64)
	const fuzzMaxUncomp = 1 << 20

	f.Fuzz(func(t *testing.T, algo, flags, uncompSize uint32, raw []byte) {
		if uncompSize == 0 || uncompSize > fuzzMaxUncomp {
			uncompSize = (uncompSize % fuzzMaxUncomp) + 1
		}
		dev := &RAFSDevice{
			BlobID:     blobID,
			CompAlgo:   algo,
			DigestAlgo: digestAlgoSha256,
		}
		ch := RAFSChunk{
			Flags:      flags,
			CompSize:   uint32(len(raw)),
			UncompSize: uncompSize,
		}
		out, err := store.decompressChunk(dev, ch, raw)
		if flags&chunkFlagCompressed == 0 || algo == compAlgoNone {
			if err != nil {
				t.Fatalf("uncompressed decompressChunk failed: %v", err)
			}
			if !bytes.Equal(out, raw) {
				t.Fatalf("uncompressed output mismatch: len=%d want=%d", len(out), len(raw))
			}
			return
		}
		if algo > compAlgoZstd {
			if err == nil {
				t.Fatalf("unsupported algo %d succeeded", algo)
			}
			return
		}
		if err != nil {
			return
		}
		switch algo {
		case compAlgoLZ4Block, compAlgoGzip:
			if uint32(len(out)) > uncompSize {
				t.Fatalf("algo %d output len %d exceeded uncompSize %d", algo, len(out), uncompSize)
			}
		case compAlgoZstd:
			// Check against the decoder's configured memory ceiling.
			if uint64(len(out)) > uint64(maxChunkUncompSize)*2 {
				t.Fatalf("zstd output len %d exceeded max decoder memory %d", len(out), uint64(maxChunkUncompSize)*2)
			}
			if cap(out) != len(out) {
				t.Fatalf("zstd output retained excess capacity: len=%d cap=%d", len(out), cap(out))
			}
		}
		if len(out) <= 64*1024 {
			sum := sha256.Sum256(out)
			if err := verifyChunkDigest(digestAlgoSha256, sum, out); err != nil {
				t.Fatalf("verifyChunkDigest rejected matching digest: %v", err)
			}
			sum[0] ^= 0x01
			if err := verifyChunkDigest(digestAlgoSha256, sum, out); err == nil {
				t.Fatal("verifyChunkDigest accepted mismatched digest")
			}
		}
	})
}

func FuzzParseImageRef(f *testing.F) {
	hex64 := strings.Repeat("a", 64)
	seeds := []string{
		"",
		"alpine",
		"gcr.io/proj/app",
		"gcr.io/proj/app:latest",
		"us-central1-docker.pkg.dev/proj/repo/app@sha256:" + hex64,
		"us-central1-docker.pkg.dev:443/proj/app:v1@sha256:" + hex64,
		"[::1]:5000/repo:tag",
		"user@gcr.io/proj/app:latest",
		"gcr.io?x=1/proj/app:latest",
		"gcr.io#frag/proj/app:latest",
		"gcr.io/../../etc:latest",
		"gcr.io/proj/app:tag?a=b",
		"gcr.io/proj/app:tag#frag",
		"gcr.io/proj/app:tag\r\nX-Evil: 1",
		"gcr.io/proj/app@sha256:../../../../etc/passwd",
		"gcr.io/proj/app@sha256:" + strings.ToUpper(hex64),
		"gcr.io/proj/sub/app:v1.2.3",
		"gcr.io/proj/../other:latest",
		"gcr.io/proj/app:",
		"a|b/c:latest",
		"evil.example.pkg.dev/a:b",
		"gcr.io:abc/a:b",
		"gcr.io:99999/a:b",
		"gcr.io:0/a:b",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, ref string) {
		host, repoPath, reference, digestHex, err := parseImageRef(ref)
		if err != nil {
			return
		}
		if host == "" || repoPath == "" || reference == "" {
			t.Fatalf("parseImageRef(%q) returned empty field: (%q, %q, %q)", ref, host, repoPath, reference)
		}
		if strings.ContainsAny(host, "/\\?#@| \t\r\n") {
			t.Fatalf("parseImageRef(%q) host %q contains forbidden char", ref, host)
		}
		hu, err := url.Parse("https://" + host)
		if err != nil || hu.Scheme != "https" || hu.User != nil || hu.Host != host ||
			hu.Path != "" || hu.RawQuery != "" || hu.Fragment != "" || hu.Hostname() == "" {
			t.Fatalf("parseImageRef(%q) invalid parsed host %q (err=%v)", ref, host, err)
		}
		if strings.ContainsAny(repoPath, "?#\\@ \t\r\n") {
			t.Fatalf("parseImageRef(%q) repoPath %q contains forbidden char", ref, repoPath)
		}
		for _, seg := range strings.Split(repoPath, "/") {
			if seg == "" || seg == "." || seg == ".." {
				t.Fatalf("parseImageRef(%q) repoPath %q has invalid segment %q", ref, repoPath, seg)
			}
		}
		if strings.ContainsAny(reference, "/?#@\\ \t\r\n") {
			t.Fatalf("parseImageRef(%q) reference %q contains forbidden char", ref, reference)
		}
		if digestHex != "" {
			if !isHex64(digestHex) || reference != "sha256:"+digestHex {
				t.Fatalf("parseImageRef(%q) inconsistent digest (%q, %q)", ref, reference, digestHex)
			}
		}
		// If the manifest URL parses, it must not alter scheme, host, userinfo, query, or fragment.
		mURL := fmt.Sprintf("https://%s/v2/%s/manifests/%s", host, repoPath, reference)
		if mu, err := url.Parse(mURL); err == nil {
			if mu.Scheme != "https" || mu.Host != host || mu.User != nil || mu.RawQuery != "" || mu.Fragment != "" {
				t.Fatalf("parseImageRef(%q) injected URL components in %q: %+v", ref, mURL, mu)
			}
		}
		if isGoogleRegistry(host) {
			hn := strings.ToLower(hu.Hostname())
			if hn != "gcr.io" && !strings.HasSuffix(hn, ".gcr.io") && !strings.HasSuffix(hn, ".pkg.dev") {
				t.Fatalf("isGoogleRegistry(%q) = true for hostname %q", host, hn)
			}
		}
	})
}

func FuzzRangeProxy(f *testing.F) {
	digest := "sha256:" + strings.Repeat("a", 64)
	f.Add("/v2/proj/repo/blobs/"+digest, "bytes=0-15", "us-central1-docker.pkg.dev", "", "Bearer tok", "secret", uint64(16))
	f.Add("/v2/proj/repo/blobs/"+digest, "bytes=0-18446744073709551615", "us-central1-docker.pkg.dev", "", "", "secret", uint64(16<<20))
	f.Add("/v2/proj/repo/blobs/"+digest, "bytes=10-5", "evil.example", "", "", "secret", uint64(1024))
	f.Add("/v2/proj/repo/blobs/"+digest, "bytes=0-1,2-3", "", "http://us-central1-docker.pkg.dev", "", "secret", uint64(1024))
	f.Add("/v2/proj/repo/blobs/"+digest, "bytes=0-", "", "https://us-central1-docker.pkg.dev/", "", "wrong", uint64(0))
	f.Add("/v2/../etc/blobs/"+digest, "bytes=0-0", "169.254.169.254", "", "", "", uint64(1))
	f.Add("/v2/a/blobs/sha256:short", "bytes=0-0", "user@us-central1-docker.pkg.dev", "", "", "secret", uint64(1))
	f.Add("/healthz", "", "", "", "", "", uint64(0))
	f.Add("/v2/proj/sub/repo/blobs/"+digest, "bytes=0-10", "us-central1-docker.pkg.dev", "", "Bearer t", "secret", uint64(64))
	f.Add("/v2/proj/../other/blobs/"+digest, "bytes=0-10", "us-central1-docker.pkg.dev", "", "Bearer t", "secret", uint64(64))

	const allowedHost = "us-central1-docker.pkg.dev"
	const proxyToken = "secret"
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	f.Cleanup(func() { slog.SetDefault(prevLogger) })

	f.Fuzz(func(t *testing.T, rawPath, rng, upHost, dfReg, callerAuth, gotToken string, maxLen uint64) {
		// 1. parseByteRange invariants.
		start, end, canon, err := parseByteRange(rng, maxLen)
		if err == nil {
			if maxLen == 0 || end < start || end-start >= maxLen {
				t.Fatalf("parseByteRange(%q, %d) = (%d, %d), violates bounds", rng, maxLen, start, end)
			}
			wantCanon := fmt.Sprintf("bytes=%d-%d", start, end)
			if canon != wantCanon {
				t.Fatalf("parseByteRange(%q, %d) canon = %q, want %q", rng, maxLen, canon, wantCanon)
			}
			s2, e2, c2, err2 := parseByteRange(canon, maxLen)
			if err2 != nil || s2 != start || e2 != end || c2 != canon {
				t.Fatalf("parseByteRange round-trip failed for %q: (%d, %d, %q, %v)", canon, s2, e2, c2, err2)
			}
		}

		// 2. extractBlobPathAndDigest invariants.
		if repo, dig, ok := extractBlobPathAndDigest(rawPath); ok {
			if !isValidRepoPath(repo) {
				t.Fatalf("extractBlobPathAndDigest(%q) returned invalid repo %q", rawPath, repo)
			}
			if _, valid := parseSHA256Digest(dig); !valid {
				t.Fatalf("extractBlobPathAndDigest(%q) returned invalid digest %q", rawPath, dig)
			}
		}

		// 3. rangeCacheProxy.ServeHTTP invariants with AllowHTTPUpstream=false.
		var seen []*http.Request
		store := newBlobStoreWithOptions(BlobStoreOptions{
			ChunkCacheBytes:     0,
			WindowCacheBytes:    0,
			AllowAmbientGCEAuth: true,
		})
		store.auth.gceToken = "ambient-secret"
		store.auth.gceExpiry = time.Now().Add(time.Hour)
		store.httpClient = &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				seen = append(seen, r.Clone(r.Context()))
				return &http.Response{
					StatusCode: http.StatusPartialContent,
					Header:     make(http.Header),
					Body:       io.NopCloser(bytes.NewReader([]byte("x"))),
					Request:    r,
				}, nil
			}),
		}
		proxy := newRangeCacheProxy(store, rangeProxyOptions{
			CacheBytes:     64 << 20,
			AllowedHosts:   []string{allowedHost},
			ProxyAuthToken: proxyToken,
		})

		req := &http.Request{
			Method: http.MethodGet,
			URL:    &url.URL{Path: rawPath},
			Header: make(http.Header),
		}
		req.Header.Set("Range", rng)
		req.Header.Set("X-Upstream-Host", upHost)
		req.Header.Set("X-Dragonfly-Registry", dfReg)
		req.Header.Set("Authorization", callerAuth)
		req.Header.Set("X-Proxy-Auth", gotToken)

		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)

		for _, ur := range seen {
			if gotToken != proxyToken {
				t.Fatalf("upstream called with invalid X-Proxy-Auth %q", gotToken)
			}
			if ur.URL.Scheme != "https" || ur.URL.Host != allowedHost || ur.URL.User != nil {
				t.Fatalf("upstream URL escaped allowlist: %s", ur.URL.String())
			}
			if callerAuth != "" && ur.Header.Get("Authorization") != callerAuth {
				t.Fatalf("upstream auth = %q, want callerAuth %q", ur.Header.Get("Authorization"), callerAuth)
			}
			if ur.Method == http.MethodGet {
				if _, _, _, rerr := parseByteRange(ur.Header.Get("Range"), uint64(proxy.maxObjLen)); rerr != nil {
					t.Fatalf("upstream received invalid Range %q: %v", ur.Header.Get("Range"), rerr)
				}
			}
		}
	})
}

func FuzzExtractVerifiedBoot(f *testing.F) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	payload := []byte("boot-data")
	_ = tw.WriteHeader(&tar.Header{Name: "image/image.boot", Mode: 0o644, Size: int64(len(payload)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(payload)
	_ = tw.Close()
	_ = gw.Close()
	f.Add(buf.Bytes(), true)
	f.Add(buf.Bytes(), false)
	f.Add([]byte("not-gzip"), true)
	f.Add([]byte{}, true)

	dir := f.TempDir()
	dst := filepath.Join(dir, "out.boot")

	f.Fuzz(func(t *testing.T, data []byte, matchDigest bool) {
		_ = os.Remove(dst)
		sum := sha256.Sum256(data)
		if !matchDigest {
			sum[0] ^= 0xff
		}
		err := extractVerifiedBootToFile(bytes.NewReader(data), hex.EncodeToString(sum[:]), dst)
		if !matchDigest && err == nil {
			t.Fatal("extractVerifiedBootToFile succeeded with mismatched digest")
		}
		entries, rerr := os.ReadDir(dir)
		if rerr != nil {
			t.Fatal(rerr)
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".tmp") {
				t.Fatalf("leftover temp file %q after extractVerifiedBootToFile (err=%v)", e.Name(), err)
			}
			if err != nil && e.Name() == "out.boot" {
				t.Fatalf("dst written despite error %v", err)
			}
		}
	})
}
