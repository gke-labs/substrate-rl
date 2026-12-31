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

// FORK-ONLY(substrate-rl): fuzz targets for internal/tarutil.

package tarutil

import (
	"archive/tar"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"go.ate.dev/substrate/internal/leakcheck"
)

func buildSeedTar(f *testing.F, entries []struct {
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

// makeTreeWritable restores owner rwx on directories under dir so t.TempDir
// cleanup can remove trees containing 0000 directories extracted from archives.
func makeTreeWritable(dir string) {
	_ = os.Chmod(dir, 0o700)
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
}

func assertNoNonWhiteoutDevices(t *testing.T, dst string) {
	t.Helper()
	err := filepath.WalkDir(dst, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeDevice == 0 {
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || info.Mode()&os.ModeCharDevice == 0 || st.Rdev != 0 {
			t.Fatalf("extracted non-whiteout device node at %q (mode=%v)", p, info.Mode())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking extracted tree: %v", err)
	}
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

func FuzzTarutilExtract(f *testing.F) {
	type entry = struct {
		hdr  tar.Header
		body string
	}
	f.Add([]byte{})
	f.Add(buildSeedTar(f, []entry{
		{hdr: tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755}},
		{hdr: tar.Header{Name: "dir/", Typeflag: tar.TypeDir, Mode: 0o700}},
		{hdr: tar.Header{Name: "dir/file", Typeflag: tar.TypeReg, Mode: 0o644}, body: "hello"},
		{hdr: tar.Header{Name: "dir/hard", Typeflag: tar.TypeLink, Linkname: "dir/file"}},
		{hdr: tar.Header{Name: "dir/sym", Typeflag: tar.TypeSymlink, Linkname: "file"}},
		{hdr: tar.Header{Name: "dir/pipe", Typeflag: tar.TypeFifo, Mode: 0o600}},
		{hdr: tar.Header{Name: "dir/wh", Typeflag: tar.TypeChar, Mode: 0o644, Devmajor: 0, Devminor: 0}},
	}))
	f.Add(buildSeedTar(f, []entry{
		{hdr: tar.Header{Name: "../escape", Typeflag: tar.TypeReg, Mode: 0o644}, body: "bad"},
	}))
	f.Add(buildSeedTar(f, []entry{
		{hdr: tar.Header{Name: "up", Typeflag: tar.TypeSymlink, Linkname: ".."}},
		{hdr: tar.Header{Name: "up/escape", Typeflag: tar.TypeReg, Mode: 0o644}, body: "bad"},
	}))
	f.Add(buildSeedTar(f, []entry{
		{hdr: tar.Header{Name: "up", Typeflag: tar.TypeSymlink, Linkname: ".."}},
		{hdr: tar.Header{Name: "up/pipe", Typeflag: tar.TypeFifo, Mode: 0o600}},
	}))
	f.Add(buildSeedTar(f, []entry{
		{hdr: tar.Header{Name: "hl", Typeflag: tar.TypeLink, Linkname: "../canary"}},
	}))
	f.Add(buildSeedTar(f, []entry{
		{hdr: tar.Header{Name: "devnull", Typeflag: tar.TypeChar, Mode: 0o666, Devmajor: 1, Devminor: 3}},
	}))
	f.Add(buildSeedTar(f, []entry{
		{hdr: tar.Header{Name: "blk", Typeflag: tar.TypeBlock, Mode: 0o660, Devmajor: 8, Devminor: 0}},
	}))
	f.Add(buildSeedTar(f, []entry{
		{hdr: tar.Header{
			Name:     "xattr",
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			PAXRecords: map[string]string{
				"SCHILY.xattr.user.k":              "v",
				"SCHILY.xattr.security.capability": "ignored",
				"SCHILY.xattr.trusted.overlay.foo": "ignored",
			},
		}, body: "x"},
	}))
	f.Add(buildSeedTar(f, []entry{
		{hdr: tar.Header{Name: "ro/", Typeflag: tar.TypeDir, Mode: 0o000}},
		{hdr: tar.Header{Name: "ro/f", Typeflag: tar.TypeReg, Mode: 0o000}, body: "r"},
	}))
	f.Add(buildSeedTar(f, []entry{
		{hdr: tar.Header{Name: "pipe", Typeflag: tar.TypeFifo, Mode: 0o600}},
	}))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 256<<10 {
			return
		}
		// Reject PAX and legacy GNU sparse tar headers that synthesize huge zero-filled expansions.
		if hasSparseTarHeader(data) {
			return
		}

		parent := t.TempDir()
		dst := filepath.Join(parent, "dst")
		if err := os.Mkdir(dst, 0o700); err != nil {
			t.Fatal(err)
		}
		canary := filepath.Join(parent, "canary")
		const canaryBody = "untouched-canary"
		if err := os.WriteFile(canary, []byte(canaryBody), 0o600); err != nil {
			t.Fatal(err)
		}
		tarPath := filepath.Join(parent, "input.tar")
		if err := os.WriteFile(tarPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { makeTreeWritable(dst) })

		check := leakcheck.Check(t, leakcheck.WithFDsOnly(), leakcheck.WithWatchDirs(parent))
		_ = Extract(tarPath, dst)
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

		makeTreeWritable(dst)
		assertNoNonWhiteoutDevices(t, dst)
	})
}

func FuzzTarutilPathAndFifo(f *testing.F) {
	for _, seed := range []string{
		"", ".", "..", "/", "./a", "/a/b", "../escape", "a/../../escape",
		"up/escape", "sub/pipe", "sub/../pipe", "a\x00b", "sub/", "a//b",
	} {
		f.Add(seed, uint32(0o644))
	}

	f.Fuzz(func(t *testing.T, raw string, rawMode uint32) {
		if len(raw) > 512 {
			return
		}
		cleaned, skip, err := cleanTarName(raw)
		if err == nil && !skip {
			if cleaned == "" || cleaned == "." || filepath.IsAbs(cleaned) || !filepath.IsLocal(cleaned) {
				t.Fatalf("cleanTarName(%q) returned non-local %q", raw, cleaned)
			}
			if strings.HasPrefix(cleaned, "../") || cleaned == ".." {
				t.Fatalf("cleanTarName(%q) returned escaping %q", raw, cleaned)
			}
		}

		if keepXattr(raw) && !strings.HasPrefix(raw, "user.") && !overlayXattrs[raw] {
			t.Fatalf("keepXattr(%q) allowed unexpected attribute", raw)
		}

		parent := t.TempDir()
		dst := filepath.Join(parent, "dst")
		if err := os.MkdirAll(filepath.Join(dst, "sub"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("..", filepath.Join(dst, "up")); err != nil {
			t.Fatal(err)
		}

		check := leakcheck.Check(t, leakcheck.WithFDsOnly(), leakcheck.WithWatchDirs(parent))
		root, err := os.OpenRoot(dst)
		if err != nil {
			t.Fatal(err)
		}
		_ = CreateFifo(root, raw, os.FileMode(rawMode))
		_ = root.Close()
		check()
	})
}
