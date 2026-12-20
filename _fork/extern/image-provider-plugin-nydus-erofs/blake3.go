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
	"encoding/binary"
	"math/bits"
)

const (
	blake3BlockLen = 64
	blake3ChunkLen = 1024

	blake3FlagChunkStart uint32 = 1 << 0
	blake3FlagChunkEnd   uint32 = 1 << 1
	blake3FlagParent     uint32 = 1 << 2
	blake3FlagRoot       uint32 = 1 << 3
)

var blake3IV = [8]uint32{
	0x6A09E667, 0xBB67AE85, 0x3C6EF372, 0xA54FF53A,
	0x510E527F, 0x9B05688C, 0x1F83D9AB, 0x5BE0CD19,
}

var blake3MsgPerm = [16]int{2, 6, 3, 10, 7, 0, 4, 13, 1, 11, 12, 5, 9, 14, 15, 8}

func blake3G(s *[16]uint32, a, b, c, d int, mx, my uint32) {
	s[a] = s[a] + s[b] + mx
	s[d] = bits.RotateLeft32(s[d]^s[a], -16)
	s[c] = s[c] + s[d]
	s[b] = bits.RotateLeft32(s[b]^s[c], -12)
	s[a] = s[a] + s[b] + my
	s[d] = bits.RotateLeft32(s[d]^s[a], -8)
	s[c] = s[c] + s[d]
	s[b] = bits.RotateLeft32(s[b]^s[c], -7)
}

func blake3Round(s *[16]uint32, m *[16]uint32) {
	// Mix columns.
	blake3G(s, 0, 4, 8, 12, m[0], m[1])
	blake3G(s, 1, 5, 9, 13, m[2], m[3])
	blake3G(s, 2, 6, 10, 14, m[4], m[5])
	blake3G(s, 3, 7, 11, 15, m[6], m[7])
	// Mix diagonals.
	blake3G(s, 0, 5, 10, 15, m[8], m[9])
	blake3G(s, 1, 6, 11, 12, m[10], m[11])
	blake3G(s, 2, 7, 8, 13, m[12], m[13])
	blake3G(s, 3, 4, 9, 14, m[14], m[15])
}

func blake3Compress(cv [8]uint32, block [16]uint32, counter uint64, blockLen, flags uint32) [16]uint32 {
	state := [16]uint32{
		cv[0], cv[1], cv[2], cv[3],
		cv[4], cv[5], cv[6], cv[7],
		blake3IV[0], blake3IV[1], blake3IV[2], blake3IV[3],
		uint32(counter), uint32(counter >> 32), blockLen, flags,
	}
	m := block
	for r := 0; r < 7; r++ {
		blake3Round(&state, &m)
		if r < 6 {
			var next [16]uint32
			for i := 0; i < 16; i++ {
				next[i] = m[blake3MsgPerm[i]]
			}
			m = next
		}
	}
	for i := 0; i < 8; i++ {
		state[i] ^= state[i+8]
		state[i+8] ^= cv[i]
	}
	return state
}

type blake3Output struct {
	inputCV    [8]uint32
	blockWords [16]uint32
	counter    uint64
	blockLen   uint32
	flags      uint32
}

func (o blake3Output) chainingValue() [8]uint32 {
	out := blake3Compress(o.inputCV, o.blockWords, o.counter, o.blockLen, o.flags)
	var cv [8]uint32
	copy(cv[:], out[:8])
	return cv
}

func (o blake3Output) rootHash() [32]byte {
	out := blake3Compress(o.inputCV, o.blockWords, 0, o.blockLen, o.flags|blake3FlagRoot)
	var sum [32]byte
	for i := 0; i < 8; i++ {
		binary.LittleEndian.PutUint32(sum[i*4:], out[i])
	}
	return sum
}

func blake3WordsFromBytes(b []byte) [16]uint32 {
	var buf [blake3BlockLen]byte
	copy(buf[:], b)
	var words [16]uint32
	for i := 0; i < 16; i++ {
		words[i] = binary.LittleEndian.Uint32(buf[i*4:])
	}
	return words
}

func blake3ChunkOutput(chunk []byte, chunkCounter uint64) blake3Output {
	cv := blake3IV
	var blockIdx int
	for len(chunk) > blake3BlockLen {
		flags := uint32(0)
		if blockIdx == 0 {
			flags |= blake3FlagChunkStart
		}
		out := blake3Compress(cv, blake3WordsFromBytes(chunk[:blake3BlockLen]), chunkCounter, blake3BlockLen, flags)
		copy(cv[:], out[:8])
		chunk = chunk[blake3BlockLen:]
		blockIdx++
	}
	flags := blake3FlagChunkEnd
	if blockIdx == 0 {
		flags |= blake3FlagChunkStart
	}
	return blake3Output{
		inputCV:    cv,
		blockWords: blake3WordsFromBytes(chunk),
		counter:    chunkCounter,
		blockLen:   uint32(len(chunk)),
		flags:      flags,
	}
}

func blake3ParentOutput(left, right [8]uint32) blake3Output {
	var blockWords [16]uint32
	copy(blockWords[:8], left[:])
	copy(blockWords[8:], right[:])
	return blake3Output{
		inputCV:    blake3IV,
		blockWords: blockWords,
		counter:    0,
		blockLen:   blake3BlockLen,
		flags:      blake3FlagParent,
	}
}

// blake3Sum256 returns the standard 32-byte BLAKE3 hash of data.
func blake3Sum256(data []byte) [32]byte {
	if len(data) <= blake3ChunkLen {
		return blake3ChunkOutput(data, 0).rootHash()
	}
	var stack [54][8]uint32
	stackLen := 0
	var chunkCounter uint64
	for len(data) > blake3ChunkLen {
		cv := blake3ChunkOutput(data[:blake3ChunkLen], chunkCounter).chainingValue()
		data = data[blake3ChunkLen:]
		chunkCounter++
		total := chunkCounter
		for total&1 == 0 {
			stackLen--
			cv = blake3ParentOutput(stack[stackLen], cv).chainingValue()
			total >>= 1
		}
		stack[stackLen] = cv
		stackLen++
	}
	out := blake3ChunkOutput(data, chunkCounter)
	for stackLen > 0 {
		stackLen--
		out = blake3ParentOutput(stack[stackLen], out.chainingValue())
	}
	return out.rootHash()
}
