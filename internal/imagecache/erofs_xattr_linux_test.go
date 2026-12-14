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

package imagecache

import (
	"archive/tar"
	"context"
	"errors"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestEnsureVMDKPreservesUserXattrs(t *testing.T) {
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	layerDir, _ := makeLayerInPool(t, store, []testTarEntry{
		{name: "xfile", typeflag: tar.TypeReg, body: []byte("with-xattr"), mode: 0o644},
	})
	target := filepath.Join(layerDir, layerFSDirName, "xfile")
	if err := unix.Lsetxattr(target, "user.substrate_test", []byte("val42"), 0); err != nil {
		if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) {
			t.Skipf("filesystem does not support user.* xattrs: %v", err)
		}
		t.Fatalf("Lsetxattr: %v", err)
	}
	if err := unix.Lsetxattr(target, "user.empty", nil, 0); err != nil {
		t.Fatalf("Lsetxattr empty: %v", err)
	}

	spec, err := store.EnsureVMDK(context.Background(), []string{layerDir}, nil)
	if err != nil {
		t.Fatalf("EnsureVMDK: %v", err)
	}
	disk := openAndValidateFlatVMDK(t, spec.Path)
	defer disk.Close()
	img, err := openEROFS(disk)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := img.walkAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.path != "xfile" {
			continue
		}
		if got := string(e.inode.xattrs["user.substrate_test"]); got != "val42" {
			t.Errorf("user.substrate_test = %q, want val42", got)
		}
		if v, ok := e.inode.xattrs["user.empty"]; !ok || len(v) != 0 {
			t.Errorf("user.empty = %q (ok=%v), want empty present", v, ok)
		}
		return
	}
	t.Fatal("xfile missing from VMDK")
}

func TestKeepLayerXattrFilter(t *testing.T) {
	cases := map[string]bool{
		"user.foo":               true,
		"security.capability":    true,
		"security.selinux":       false,
		"trusted.overlay.opaque": false,
		"trusted.other":          true,
		"unknown.prefix":         false,
	}
	for name, want := range cases {
		if got := keepLayerXattr(name); got != want {
			t.Errorf("keepLayerXattr(%q) = %v, want %v", name, got, want)
		}
	}
	for _, err := range []error{unix.ENOTSUP, unix.EOPNOTSUPP, unix.ENODATA} {
		if !isXattrAbsentOrUnsupported(err) {
			t.Errorf("isXattrAbsentOrUnsupported(%v) = false", err)
		}
	}
	if isXattrAbsentOrUnsupported(unix.EACCES) {
		t.Error("isXattrAbsentOrUnsupported(EACCES) = true")
	}
}
