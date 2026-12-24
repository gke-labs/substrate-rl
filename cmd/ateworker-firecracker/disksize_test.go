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

package main

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
	"path/filepath"
	"syscall"
	"testing"
)

func TestClampBlockDiskBytes(t *testing.T) {
	for _, tc := range []struct{ in, want int64 }{
		{-5, minNodeDiskBytes},
		{0, minNodeDiskBytes},
		{1 << 30, minNodeDiskBytes},
		{8 << 30, 8 << 30},
		{200<<30 + 12345, 200 << 30},
		{maxBlockDiskBytes, maxBlockDiskBytes},
		{maxBlockDiskBytes + 1<<20, maxBlockDiskBytes},
		{1 << 50, maxBlockDiskBytes},
	} {
		if got := clampBlockDiskBytes(tc.in); got != tc.want {
			t.Errorf("clampBlockDiskBytes(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
	if _, err := computeExt4Layout(maxBlockDiskBytes); err != nil {
		t.Errorf("computeExt4Layout(maxBlockDiskBytes): %v", err)
	}
}

// nodeDiskBytes reports the real filesystem size, not the fallback.
func TestNodeDiskBytes(t *testing.T) {
	dir := t.TempDir()
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		t.Fatal(err)
	}
	want := clampBlockDiskBytes(int64(st.Blocks) * int64(st.Bsize))
	if got, ok := nodeDiskBytes(dir); !ok || got != want {
		t.Errorf("nodeDiskBytes = %d, %v, want %d from Statfs", got, ok, want)
	}
	if _, ok := nodeDiskBytes(filepath.Join(dir, "missing")); ok {
		t.Error("nodeDiskBytes(missing) succeeded, want the fallback")
	}
}

func TestValidateBlockDiskBytes(t *testing.T) {
	for _, tc := range []struct {
		n    int64
		want bool
	}{
		{0, true},
		{8 << 30, true},
		{200 << 30, true},
		{maxBlockDiskBytes, true},
		{-5, false},
		{1000, false},
		{1 << 20, false},
		{32 << 40, false},
	} {
		if err := validateBlockDiskBytes(tc.n); (err == nil) != tc.want {
			t.Errorf("validateBlockDiskBytes(%d) = %v, want ok=%v", tc.n, err, tc.want)
		}
	}
}

func TestResolveBlockDiskBytes(t *testing.T) {
	dir := t.TempDir()
	if got, src := resolveBlockDiskBytes(16<<30, dir); got != 16<<30 || src != "flag" {
		t.Errorf("resolveBlockDiskBytes(16 GiB) = %d, %s, want the flag value", got, src)
	}
	want, _ := nodeDiskBytes(dir)
	if got, src := resolveBlockDiskBytes(0, dir); got != want || src != "node filesystem" {
		t.Errorf("resolveBlockDiskBytes(0) = %d, %s, want %d from the node filesystem", got, src, want)
	}
	if got, src := resolveBlockDiskBytes(0, filepath.Join(dir, "missing")); got != fallbackBlockDiskBytes || src != "fallback" {
		t.Errorf("resolveBlockDiskBytes(0, missing) = %d, %s, want the fallback", got, src)
	}
}

func TestNewDefaultDiskStoreUsesFixedSize(t *testing.T) {
	if got := newDefaultDiskStore(16 << 30).upperBytes; got != 16<<30 {
		t.Errorf("newDefaultDiskStore(16 GiB).upperBytes = %d", got)
	}
}

func TestPrewarmUpperTemplateCreatesTemplate(t *testing.T) {
	dir := t.TempDir()
	st := newDiskStore(dir, nil, 8<<30)
	st.prewarmUpperTemplate()
	tmpl := filepath.Join(dir, upperTemplateName(8<<30))
	info, err := os.Stat(tmpl)
	if err != nil {
		t.Fatalf("expected prewarmed template at %s: %v", tmpl, err)
	}
	if info.Size() != 8<<30 {
		t.Fatalf("template size = %d, want %d", info.Size(), int64(8<<30))
	}
}

func TestRemoveStaleUpperTemplates(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	files := map[string]time.Time{
		"upper-template-8589934592.ext4":       now,
		"upper-template-214748364800.ext4":     now, // v1 format: should be removed on upgrade
		"upper-template-v2-214748364800.ext4":  now, // v2 format: root mode 0755
		"upper-template-v3-214748364800.ext4":  now, // v3 test builds: root mode 0777
		"upper-template-v4-214748364800.ext4":  now,
		"upper-template-8589934592.ext4.tmp-1": now.Add(-2 * staleTempAge),
		"upper-template-8589934592.ext4.tmp-2": now,
		"etc-template.erofs":                   now,
	}
	for name, mtime := range files {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	removeStaleUpperTemplates(dir, 200<<30, now)
	for name, want := range map[string]bool{
		"upper-template-v4-214748364800.ext4":  true,  // current format and size
		"upper-template-v3-214748364800.ext4":  false, // v3 test builds
		"upper-template-v2-214748364800.ext4":  false, // older v2 template
		"upper-template-214748364800.ext4":     false, // legacy v1 template
		"upper-template-8589934592.ext4":       false, // other size
		"upper-template-8589934592.ext4.tmp-1": false, // old temp file
		"upper-template-8589934592.ext4.tmp-2": true,  // a format may be running
		"etc-template.erofs":                   true,  // not an upper template
	} {
		_, err := os.Stat(filepath.Join(dir, name))
		if got := err == nil; got != want {
			t.Errorf("%s kept = %v, want %v", name, got, want)
		}
	}
}

// A node-sized disk must stay cheap: only metadata is allocated.
func TestLargeSparseExt4AllocatesLittle(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big.ext4")
	if err := formatSparseExt4(p, 200<<30); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() < 199<<30 {
		t.Errorf("apparent size %d, want about 200 GiB", info.Size())
	}
	if alloc := info.Sys().(*syscall.Stat_t).Blocks * 512; alloc > 64<<20 {
		t.Errorf("allocated %d bytes, want under 64 MiB", alloc)
	}
}
