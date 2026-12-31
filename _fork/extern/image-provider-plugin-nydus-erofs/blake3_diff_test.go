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
	"crypto/sha256"
	"encoding/binary"
	"math/rand/v2"
	"testing"

	refblake3 "github.com/zeebo/blake3"
	"pgregory.net/rapid"
)

func fillPattern(n int, mode int, seed uint64) []byte {
	out := make([]byte, n)
	switch mode {
	case 0:
		for i := range out {
			out[i] = byte(i % 251)
		}
	case 1:
		// All zeros.
	case 2:
		for i := range out {
			out[i] = 0xff
		}
	default:
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		i := 0
		for ; i+8 <= n; i += 8 {
			binary.LittleEndian.PutUint64(out[i:], rng.Uint64())
		}
		if i < n {
			var tail [8]byte
			binary.LittleEndian.PutUint64(tail[:], rng.Uint64())
			copy(out[i:], tail[:])
		}
	}
	return out
}

func TestBlake3Sum256Boundaries(t *testing.T) {
	if got, want := blake3Sum256(nil), refblake3.Sum256(nil); got != want {
		t.Fatalf("blake3Sum256(nil) = %x, want %x", got, want)
	}
	if got, want := blake3Sum256([]byte{}), blake3Sum256(nil); got != want {
		t.Fatalf("blake3Sum256(empty) = %x, want %x", got, want)
	}

	lengths := []int{
		0, 1, 2,
		63, 64, 65,
		127, 128, 129,
		1023, 1024, 1025,
		2047, 2048, 2049,
		3071, 3072, 3073,
		4095, 4096, 4097,
		8191, 8192, 8193,
		16383, 16384, 16385,
		32768,
		65535, 65536, 65537,
		131071, 131072, 131073,
		196608,
	}
	for _, n := range lengths {
		for mode := 0; mode < 4; mode++ {
			in := fillPattern(n, mode, uint64(n)*31+uint64(mode))
			snapshot := bytes.Clone(in)
			got := blake3Sum256(in)
			want := refblake3.Sum256(in)
			if got != want {
				t.Fatalf("blake3Sum256(len=%d, mode=%d) = %x, want %x", n, mode, got, want)
			}
			if !bytes.Equal(in, snapshot) {
				t.Fatalf("blake3Sum256 mutated input (len=%d, mode=%d)", n, mode)
			}
		}
	}
}

func TestBlake3Sum256Property(t *testing.T) {
	var (
		hitEmpty       int
		hitSingleBlock int
		hitExactBlock  int
		hitSingleChunk int
		hitExactChunk  int
		hitMultiChunk  int
		hitDeepTree    int
	)

	rapid.Check(t, func(rt *rapid.T) {
		drawPattern := func(n int) []byte {
			// Put all-zeros first so counterexamples shrink away from random seeds.
			mode := rapid.SampledFrom([]int{1, 0, 2, 3}).Draw(rt, "mode")
			var seed uint64
			if mode == 3 {
				seed = rapid.Uint64().Draw(rt, "seed")
			}
			return fillPattern(n, mode, seed)
		}

		bucket := rapid.IntRange(0, 6).Draw(rt, "bucket")
		var data []byte
		switch bucket {
		case 0:
			hitEmpty++
			data = nil
		case 1:
			hitSingleBlock++
			data = rapid.SliceOfN(rapid.Byte(), 1, 63).Draw(rt, "singleBlock")
		case 2:
			hitExactBlock++
			blocks := rapid.IntRange(1, 16).Draw(rt, "blocks")
			data = drawPattern(blocks * blake3BlockLen)
		case 3:
			hitSingleChunk++
			n := rapid.IntRange(65, 1023).Draw(rt, "singleChunkLen")
			data = drawPattern(n)
		case 4:
			hitExactChunk++
			chunks := rapid.IntRange(1, 16).Draw(rt, "chunks")
			data = drawPattern(chunks * blake3ChunkLen)
		case 5:
			base := rapid.SampledFrom([]int{1024, 2048, 3072, 4096, 7168, 8192, 16384}).Draw(rt, "base")
			delta := rapid.IntRange(-65, 1025).Draw(rt, "delta")
			data = drawPattern(base + delta)
			switch {
			case len(data) > blake3ChunkLen:
				hitMultiChunk++
			case len(data) == blake3ChunkLen:
				hitExactChunk++
			default:
				hitSingleChunk++
			}
		case 6:
			hitDeepTree++
			n := rapid.IntRange(65536, 131072+2048).Draw(rt, "deepLen")
			data = drawPattern(n)
		}

		var (
			backing []byte
			in      []byte
		)
		if bucket == 0 && rapid.Bool().Draw(rt, "useNil") {
			in = nil
		} else {
			// Place data inside a slice with non-zero trailing capacity to ensure
			// blake3Sum256 never reads or writes past len(data).
			backing = make([]byte, len(data)+64)
			copy(backing, data)
			for i := len(data); i < len(backing); i++ {
				backing[i] = 0xaa
			}
			in = backing[:len(data)]
		}

		want := refblake3.Sum256(in)
		got := blake3Sum256(in)
		if got != want {
			rt.Fatalf("blake3Sum256(len=%d) = %x, want %x", len(in), got, want)
		}
		if !bytes.Equal(in, data) {
			rt.Fatalf("blake3Sum256 mutated input (len=%d)", len(in))
		}
		if backing != nil {
			for i := len(data); i < len(backing); i++ {
				if backing[i] != 0xaa {
					rt.Fatalf("blake3Sum256 mutated trailing capacity at index %d: got 0x%02x", i, backing[i])
				}
			}
		}

		if err := verifyChunkDigest(digestAlgoBlake3, want, in); err != nil {
			rt.Fatalf("verifyChunkDigest(blake3) failed on valid digest: %v", err)
		}
		flipped := want
		bitIdx := rapid.IntRange(0, 255).Draw(rt, "bitIdx")
		flipped[bitIdx/8] ^= 1 << (bitIdx % 8)
		if err := verifyChunkDigest(digestAlgoBlake3, flipped, in); err == nil {
			rt.Fatalf("verifyChunkDigest(blake3) accepted flipped bit %d", bitIdx)
		}

		shaWant := sha256.Sum256(in)
		if err := verifyChunkDigest(digestAlgoSha256, shaWant, in); err != nil {
			rt.Fatalf("verifyChunkDigest(sha256) failed on valid digest: %v", err)
		}
		shaFlipped := shaWant
		shaFlipped[bitIdx/8] ^= 1 << (bitIdx % 8)
		if err := verifyChunkDigest(digestAlgoSha256, shaFlipped, in); err == nil {
			rt.Fatalf("verifyChunkDigest(sha256) accepted flipped bit %d", bitIdx)
		}

		badAlgo := rapid.Uint32Min(2).Draw(rt, "badAlgo")
		for _, tc := range []struct {
			name   string
			digest [32]byte
		}{
			{"blake3", want},
			{"sha256", shaWant},
			{"zero", [32]byte{}},
		} {
			if err := verifyChunkDigest(badAlgo, tc.digest, in); err == nil {
				rt.Fatalf("verifyChunkDigest accepted unsupported algo %d with %s digest", badAlgo, tc.name)
			}
		}
	})

	t.Logf("reach: empty=%d singleBlock=%d exactBlock=%d singleChunk=%d exactChunk=%d multiChunk=%d deepTree=%d",
		hitEmpty, hitSingleBlock, hitExactBlock, hitSingleChunk, hitExactChunk, hitMultiChunk, hitDeepTree)
}

func FuzzBlake3Sum256(f *testing.F) {
	for _, n := range []int{0, 1, 63, 64, 65, 1023, 1024, 1025, 2048, 2049, 4096, 8192, 65536, 131072, 131073} {
		f.Add(fillPattern(n, 0, 0))
	}
	f.Add(fillPattern(1024, 1, 0))
	f.Add(fillPattern(2049, 2, 0))

	f.Fuzz(func(t *testing.T, data []byte) {
		got := blake3Sum256(data)
		want := refblake3.Sum256(data)
		if got != want {
			t.Fatalf("blake3Sum256(len=%d) = %x, want %x", len(data), got, want)
		}
	})
}
