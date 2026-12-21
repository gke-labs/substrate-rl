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

// FORK-ONLY(substrate-rl): file capabilities survive the unpack.

package imagecache

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

// newuidmapCaps is the security.capability value docker:dind-rootless gives
// /usr/bin/newuidmap: cap_setuid=ep, VFS_CAP_REVISION_2.
var newuidmapCaps = string([]byte{0x01, 0x00, 0x00, 0x02, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})

// A regular file keeps the file capabilities its tar header carries, after the
// owner and mode are applied (chown clears them).
func TestUnpackLayer_KeepsFileCapabilities(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("file capabilities are Linux-only")
	}
	if os.Geteuid() != 0 {
		t.Skip("setting security.capability needs CAP_SETFCAP; run as root (hack/run-root-tests.sh)")
	}
	runAsRootAndAtelet(t, testUnpackLayerKeepsFileCapabilities)
}

func testUnpackLayerKeepsFileCapabilities(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, hdr := range []*tar.Header{
		{Name: "usr/bin/newuidmap", Typeflag: tar.TypeReg, Mode: 0o755, Uid: 0, Gid: 0, Size: 1,
			PAXRecords: map[string]string{"SCHILY.xattr.security.capability": newuidmapCaps}},
		{Name: "usr/bin/plain", Typeflag: tar.TypeReg, Mode: 0o755, Size: 1},
	} {
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, _, err := unpackLayer(t.Context(), &buf, root); err != nil {
		t.Fatalf("unpackLayer: %v", err)
	}
	got := make([]byte, 64)
	n, err := unix.Lgetxattr(filepath.Join(dir, "usr/bin/newuidmap"), fileCapabilityXattr, got)
	if err != nil {
		t.Fatalf("newuidmap %s: %v, want the header's file capabilities", fileCapabilityXattr, err)
	}
	if string(got[:n]) != newuidmapCaps {
		t.Errorf("newuidmap %s = %x, want %x", fileCapabilityXattr, got[:n], newuidmapCaps)
	}
	if _, err := unix.Lgetxattr(filepath.Join(dir, "usr/bin/plain"), fileCapabilityXattr, got); err != unix.ENODATA {
		t.Errorf("plain %s: err = %v, want ENODATA", fileCapabilityXattr, err)
	}
}
