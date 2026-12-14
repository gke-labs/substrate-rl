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
	"strings"
	"testing"
)

func TestWithAgentDebug(t *testing.T) {
	got := WithAgentDebug(BaseKernelParams)
	for _, want := range []string{
		BaseKernelParams,
		"agent.log=debug",
		"agent.debug_console",
		"agent.debug_console_vport=1026",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("WithAgentDebug missing %q in %q", want, got)
		}
	}
	if again := WithAgentDebug(got); again != got {
		t.Errorf("WithAgentDebug not idempotent: got %q, want %q", again, got)
	}
	if empty := WithAgentDebug(""); !strings.HasPrefix(empty, "agent.log=debug") {
		t.Errorf("WithAgentDebug(\"\") = %q", empty)
	}
}

func TestPaths(t *testing.T) {
	if got := VMDir("actor-1"); got != "/run/vc/vm/actor-1" {
		t.Errorf("VMDir = %q", got)
	}
	if got := VsockSocketPath("actor-1"); got != "/run/vc/vm/actor-1/clh.sock" {
		t.Errorf("VsockSocketPath = %q", got)
	}
	if got := ConsoleLogPath("actor-1"); got != "/run/vc/vm/actor-1/console.log" {
		t.Errorf("ConsoleLogPath = %q", got)
	}
	if got := GuestSharedRootfs("ctr-app"); got != "/run/kata-containers/shared/containers/ctr-app/rootfs" {
		t.Errorf("GuestSharedRootfs = %q", got)
	}
	if got := GuestSharedVolumeDir("ctr-app", "models"); got != "/run/kata-containers/shared/containers/ctr-app/volumes/models" {
		t.Errorf("GuestSharedVolumeDir = %q", got)
	}
}
