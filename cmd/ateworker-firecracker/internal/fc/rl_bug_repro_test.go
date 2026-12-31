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

// FORK-ONLY(substrate-rl): failing reproducers for confirmed bugs in internal/fc.

package fc

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestBugReproMergeSparseOverlayLeaksTmp reproduces MergeSparseOverlay leaving
// outFile + ".merge.tmp" behind when CopySparseFile fails (merge.go:42-44) or
// when os.Remove(outFile) fails (merge.go:50-52).
func TestBugReproMergeSparseOverlayLeaksTmp(t *testing.T) {
	t.Run("canceled_ctx_during_copy", func(t *testing.T) {
		dir := t.TempDir()
		base := filepath.Join(dir, "base")
		delta := filepath.Join(dir, "delta")
		out := filepath.Join(dir, "out")
		data := bytes.Repeat([]byte("A"), 4*sparseBlock)
		if err := os.WriteFile(base, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(delta, data, 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := MergeSparseOverlay(ctx, base, delta, out); !errors.Is(err, context.Canceled) {
			t.Fatalf("MergeSparseOverlay = %v, want context.Canceled", err)
		}
		if fi, err := os.Lstat(out + ".merge.tmp"); err == nil {
			t.Fatalf("leaked %s (size=%d) after canceled MergeSparseOverlay", out+".merge.tmp", fi.Size())
		}
	})

	t.Run("remove_out_fails", func(t *testing.T) {
		dir := t.TempDir()
		base := filepath.Join(dir, "base")
		delta := filepath.Join(dir, "delta")
		out := filepath.Join(dir, "out")
		data := bytes.Repeat([]byte("B"), sparseBlock)
		if err := os.WriteFile(base, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(delta, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(out, "keep"), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := MergeSparseOverlay(context.Background(), base, delta, out); err == nil {
			t.Fatal("expected error when outFile is a non-empty directory")
		}
		if fi, err := os.Lstat(out + ".merge.tmp"); err == nil {
			t.Fatalf("leaked %s (size=%d) after failed os.Remove(outFile)", out+".merge.tmp", fi.Size())
		}
	})
}

// TestBugReproMergeDeltaIntoBaseSameFileDeletesFile reproduces
// canMergeInPlace (merge.go:96-103) not checking bst.Ino != dst.Ino, so
// passing the same single-linked file as base and delta unlinks its only link
// and then fails os.Link with ENOENT.
func TestBugReproMergeDeltaIntoBaseSameFileDeletesFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mem")
	if err := os.WriteFile(p, bytes.Repeat([]byte("M"), sparseBlock), 0o600); err != nil {
		t.Fatal(err)
	}
	err := MergeDeltaIntoBase(context.Background(), p, p)
	if _, statErr := os.Lstat(p); errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("MergeDeltaIntoBase(p, p) deleted %s (err=%v)", p, err)
	}
}
