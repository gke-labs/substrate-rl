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

// FORK-ONLY(substrate-rl): failing reproducers for confirmed resource-leak and
// correctness bugs in internal/ch.

package ch

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestBugReproMergeSparseOverlayLeaksTmp reproduces MergeSparseOverlay leaving
// outFile + ".merge.tmp" behind when copySparseFile fails, when deltaFile has
// a different size from baseFile, or when os.Remove(outFile) fails.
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

	t.Run("size_mismatch", func(t *testing.T) {
		dir := t.TempDir()
		base := filepath.Join(dir, "base")
		delta := filepath.Join(dir, "delta")
		out := filepath.Join(dir, "out")
		if err := os.WriteFile(base, bytes.Repeat([]byte("A"), 2*sparseBlock), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(delta, bytes.Repeat([]byte("B"), sparseBlock), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := MergeSparseOverlay(context.Background(), base, delta, out); err == nil {
			t.Fatal("expected error on base/delta size mismatch")
		}
		if fi, err := os.Lstat(out + ".merge.tmp"); err == nil {
			t.Fatalf("leaked %s (size=%d) after size mismatch", out+".merge.tmp", fi.Size())
		}
	})

	t.Run("remove_out_fails", func(t *testing.T) {
		dir := t.TempDir()
		base := filepath.Join(dir, "base")
		delta := filepath.Join(dir, "delta")
		out := filepath.Join(dir, "out")
		data := bytes.Repeat([]byte("C"), sparseBlock)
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
// MergeDeltaIntoBase not checking whether baseFile and deltaFile name the same
// inode, so passing the same single-linked file unlinks its only link and then
// fails os.Link with ENOENT.
func TestBugReproMergeDeltaIntoBaseSameFileDeletesFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mem")
	want := bytes.Repeat([]byte("M"), sparseBlock)
	if err := os.WriteFile(p, want, 0o600); err != nil {
		t.Fatal(err)
	}
	err := MergeDeltaIntoBase(context.Background(), p, p)
	got, readErr := os.ReadFile(p)
	if errors.Is(readErr, os.ErrNotExist) {
		t.Fatalf("MergeDeltaIntoBase(p, p) deleted %s (err=%v)", p, err)
	}
	if readErr != nil {
		t.Fatalf("read %s after MergeDeltaIntoBase(p, p) (err=%v): %v", p, err, readErr)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("MergeDeltaIntoBase(p, p) modified %s (len got=%d want=%d, err=%v)", p, len(got), len(want), err)
	}
	// A fix may either return nil (no-op) or reject same-file inputs cleanly.
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrExist) {
		t.Fatalf("MergeDeltaIntoBase(p, p) returned unexpected link error: %v", err)
	}
}
