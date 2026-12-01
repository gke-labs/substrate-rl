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

package kata

import (
	"path/filepath"
	"slices"
	"testing"

	"go.ate.dev/substrate/internal/nodepath"
)

func TestParseSandboxMounts(t *testing.T) {
	mountinfo := "" +
		"10 1 0:1 / / rw - ext4 /dev/sda1 rw\n" +
		"11 10 0:2 / /run/vc/vm/actor-1 rw - tmpfs tmpfs rw\n" +
		"12 11 0:3 / /run/vc/vm/actor-1/sub/mount rw - tmpfs tmpfs rw\n" +
		"13 10 0:4 / /run/vc/vm/actor-10/sub rw - tmpfs tmpfs rw\n"

	got := parseSandboxMounts(mountinfo, []string{"/run/vc/vm/actor-1"})
	var mps []string
	for _, m := range got {
		mps = append(mps, m.mp)
	}
	want := []string{"/run/vc/vm/actor-1/sub/mount", "/run/vc/vm/actor-1"}
	if !slices.Equal(mps, want) {
		t.Fatalf("mounts = %v, want %v", mps, want)
	}
}

func TestIsSandboxProcess(t *testing.T) {
	id := "actor-123"
	assetExe := filepath.Join(nodepath.ActorSandboxAssetsDir(id), "firecracker")
	otherAssetExe := filepath.Join(nodepath.ActorSandboxAssetsDir("other-id"), "firecracker")

	cases := []struct {
		name    string
		cmdline string
		exe     string
		want    bool
	}{
		{"firecracker by argv0", "/usr/local/bin/firecracker\x00--id\x00actor-123\x00--api-sock\x00/run/vc/vm/actor-123/fc.sock", "/usr/local/bin/firecracker", true},
		{"actor asset exe", "/bin/vmm\x00--id\x00actor-123", assetExe, true},
		{"other actor asset exe", "/bin/vmm\x00--id\x00actor-123", otherAssetExe, false},
		{"unrelated process mentioning id", "/bin/grep\x00actor-123", "/bin/grep", false},
		{"firecracker for another actor", "/usr/local/bin/firecracker\x00--id\x00actor-999", "/usr/local/bin/firecracker", false},
	}
	for _, tc := range cases {
		if got := isSandboxProcess(id, tc.cmdline, tc.exe); got != tc.want {
			t.Errorf("%s: isSandboxProcess = %v, want %v", tc.name, got, tc.want)
		}
	}
}
