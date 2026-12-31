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

// FORK-ONLY(substrate-rl): regression tests reproducing unfixed jail path and flag parsing bugs.

package main

import (
	"slices"
	"testing"
)

// TestBugReproJailPathAndFlagParsing reproduces:
//   - dedupePaths keeping paths beneath "/" because q+"/" produces "//".
//   - newJailLaunch adding a trailing-slash upperDir to spec.ro because d+"/"
//     produces a double slash.
//   - jailerArgs leaving "--id=<value>" in forwarded Firecracker arguments.
func TestBugReproJailPathAndFlagParsing(t *testing.T) {
	t.Run("dedupe_paths_root_ancestor", func(t *testing.T) {
		got := dedupePaths([]string{"/", "/a"})
		if !slices.Equal(got, []string{"/"}) {
			t.Errorf("dedupePaths([/, /a]) = %v, want [/]", got)
		}
	})

	t.Run("new_jail_launch_trailing_slash_upper", func(t *testing.T) {
		useTempJailState(t, "000001ffffffffff")
		const (
			actorUID = "11111111-1111-4111-8111-111111111111"
			rootDir  = "/var/lib/ate/actors/" + actorUID
			upperDir = rootDir + "/rootfs-upper"
		)
		jl, err := newJailLaunch(
			"/bin/jailer", actorUID, rootDir, rootDir+"/checkpoint-state", upperDir+"/",
			"/assets/vmlinux", "/assets/rootfs", "",
			[]string{upperDir + "/upper.ext4"},
		)
		if err != nil {
			t.Fatalf("newJailLaunch: %v", err)
		}
		if slices.Contains(jl.spec.ro, upperDir) {
			t.Errorf("spec.ro = %v, must not include writable upperDir %q", jl.spec.ro, upperDir)
		}
	})

	t.Run("jailer_args_strips_id_equals", func(t *testing.T) {
		const actorUID = "11111111-1111-4111-8111-111111111111"
		got := jailerArgs("/bin/firecracker", actorUID, jailUIDBase+1, "/run/netns/a", []string{
			"--id=" + actorUID,
			"--level", "Warning",
		})
		if slices.Contains(got, "--id="+actorUID) {
			t.Errorf("jailerArgs = %v, want --id=<value> stripped", got)
		}
		if !slices.Contains(got, "--level") || !slices.Contains(got, "Warning") {
			t.Errorf("jailerArgs = %v, want --level and Warning preserved", got)
		}
	})
}
