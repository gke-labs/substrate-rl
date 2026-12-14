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
	"bufio"
	"slices"
	"strings"
	"testing"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
)

func TestJailUIDIsStableAndInRange(t *testing.T) {
	a, b := jailUID("actor-a"), jailUID("actor-b")
	if a != jailUID("actor-a") {
		t.Error("jailUID is not deterministic")
	}
	for _, u := range []uint32{a, b} {
		if u < jailUIDBase || u >= jailUIDBase+jailUIDRange {
			t.Errorf("jailUID = %d, want in [%d, %d)", u, jailUIDBase, jailUIDBase+jailUIDRange)
		}
	}
	if a == b {
		t.Errorf("jailUID(actor-a) == jailUID(actor-b) == %d", a)
	}
}

func TestJailerArgs(t *testing.T) {
	got := jailerArgs("/a/sandbox-assets/firecracker", "uid-1", "/proc/7/fd/9", []string{"--api-sock", "/run/vc/vm/uid-1/fc-api.sock", "--id", "uid-1", "--level", "Warning"})
	sep := slices.Index(got, "--")
	if sep < 0 || !slices.Equal(got[sep+1:], []string{"--api-sock", "/run/vc/vm/uid-1/fc-api.sock", "--level", "Warning"}) {
		t.Fatalf("jailerArgs = %v, want the Firecracker args after --, without --id", got)
	}
	flags := strings.Join(got[:sep], " ")
	for _, want := range []string{"--id uid-1", "--exec-file /a/sandbox-assets/firecracker", "--gid 990000", "--chroot-base-dir " + jailBaseDir, "--netns /proc/7/fd/9"} {
		if !strings.Contains(flags, want) {
			t.Errorf("jailer flags %q lack %q", flags, want)
		}
	}
	if got := jailRoot("/a/sandbox-assets/firecracker", "uid-1"); got != jailBaseDir+"/firecracker/uid-1/root" {
		t.Errorf("jailRoot = %q", got)
	}
}

func TestDedupePaths(t *testing.T) {
	got := dedupePaths([]string{"/a/b", "", "/a", "/a/b/c", "/ab", "/a/"})
	if want := []string{"/a", "/ab"}; !slices.Equal(got, want) {
		t.Errorf("dedupePaths = %v, want %v", got, want)
	}
}

func TestParseMountsUnder(t *testing.T) {
	info := strings.Join([]string{
		"36 35 98:0 / / rw - ext4 /dev/root rw",
		"40 36 0:1 /x /var/lib/ate/jailer/firecracker/u/root/var/lib/ate/actors/u rw - ext4 /dev/root rw",
		"41 36 0:1 /y /var/lib/ate/jailer/firecracker/u/root/var/lib/ate/actors/u/rootfs-upper rw - ext4 /dev/root rw",
		"42 36 0:1 /z /var/lib/ate/jailer/firecracker/u/root/with\\040space rw - ext4 /dev/root rw",
		"43 36 0:1 /w /var/lib/ate/jailer/firecracker/other/root/x rw - ext4 /dev/root rw",
	}, "\n")
	got, err := parseMountsUnder(bufio.NewScanner(strings.NewReader(info)), "/var/lib/ate/jailer/firecracker/u")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/var/lib/ate/jailer/firecracker/u/root/var/lib/ate/actors/u/rootfs-upper",
		"/var/lib/ate/jailer/firecracker/u/root/var/lib/ate/actors/u",
		"/var/lib/ate/jailer/firecracker/u/root/with space",
	}
	if !slices.Equal(got, want) {
		t.Errorf("parseMountsUnder = %v, want %v (deepest first)", got, want)
	}
}

func TestNewJailLaunch(t *testing.T) {
	if newJailLaunch("", "u", "/actors/u", "/actors/u/rootfs-upper", "k", "i", "", nil) != nil {
		t.Error("newJailLaunch without a jailer is not nil")
	}
	j := newJailLaunch("/actors/u/sandbox-assets/jailer", "u", "/actors/u", "/actors/u/rootfs-upper",
		"/actors/u/sandbox-assets/kata-kernel", "/actors/u/sandbox-assets/kata-image", "/actors/u/restore",
		[]string{"/actors/u/rootfs-upper/upper.ext4", "/cache/vmdk/abc/image.vmdk"})
	for _, want := range []string{kata.VMDir("u"), "/actors/u/rootfs-upper", snapshotStageDir("/actors/u")} {
		if !slices.Contains(j.spec.rw, want) {
			t.Errorf("rw = %v, want %s", j.spec.rw, want)
		}
	}
	for _, want := range []string{"/actors/u/sandbox-assets/kata-kernel", "/actors/u/sandbox-assets/kata-image", "/actors/u/restore", "/cache/vmdk/abc"} {
		if !slices.Contains(j.spec.ro, want) {
			t.Errorf("ro = %v, want %s", j.spec.ro, want)
		}
	}
	if slices.Contains(j.spec.ro, "/actors/u/rootfs-upper") {
		t.Errorf("ro = %v binds a drive already under rw", j.spec.ro)
	}
	if uid, gid := j.owner("u"); uid != int(jailUID("u")) || gid != jailGID {
		t.Errorf("owner = %d:%d, want the jail's", uid, gid)
	}
}
