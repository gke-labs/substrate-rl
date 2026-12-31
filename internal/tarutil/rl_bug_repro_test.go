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

// FORK-ONLY(substrate-rl): failing reproducers for confirmed bugs in internal/tarutil.

package tarutil

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestBugReproExtractDirReplacedBySymlinkChmodsTarget reproduces Extract
// keeping stale entries in dirs after replaceExisting removes a directory
// (tarutil.go:454, 538-572). Replacing a directory with a symlink to an
// in-root file causes restoreDirMeta to chmod the symlink target; replacing a
// directory tree with a regular file causes restoreDirMeta to fail.
func TestBugReproExtractDirReplacedBySymlinkChmodsTarget(t *testing.T) {
	writeTar := func(t *testing.T, hdrs []tar.Header) string {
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
		p := filepath.Join(t.TempDir(), "in.tar")
		if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("symlink_replacement_chmods_target", func(t *testing.T) {
		tarPath := writeTar(t, []tar.Header{
			{Name: "target", Typeflag: tar.TypeReg, Mode: 0o600},
			{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o777},
			{Name: "d", Typeflag: tar.TypeSymlink, Linkname: "target"},
		})
		dst := t.TempDir()
		if err := Extract(tarPath, dst); err != nil {
			t.Fatalf("Extract: %v", err)
		}
		fi, err := os.Lstat(filepath.Join(dst, "target"))
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != 0o600 {
			t.Fatalf("target mode = %04o, want 0600 (restoreDirMeta applied replaced dir mode through symlink)", got)
		}
	})

	t.Run("file_replacement_fails_on_removed_subdir", func(t *testing.T) {
		tarPath := writeTar(t, []tar.Header{
			{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o755},
			{Name: "d/sub/", Typeflag: tar.TypeDir, Mode: 0o755},
			{Name: "d", Typeflag: tar.TypeReg, Mode: 0o644},
		})
		dst := t.TempDir()
		if err := Extract(tarPath, dst); err != nil {
			t.Fatalf("Extract failed on later-entry-wins directory replacement: %v", err)
		}
	})
}
