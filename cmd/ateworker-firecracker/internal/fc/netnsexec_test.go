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

package fc

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	"golang.org/x/sys/unix"

	"go.ate.dev/substrate/internal/netns"
)

func TestRunNetNSExecOrder(t *testing.T) {
	spec := NetNSExecSpec{
		NetNSFD: inheritedNetNSFD,
		Binary:  "/usr/bin/firecracker",
		Args:    []string{"--api-sock", "/run/vc/vm/actor-1/fc-api.sock", "--id", "actor-1"},
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	var gotArgv0 string
	var gotArgv []string
	err = runNetNSExecWith([]string{string(raw)}, netNSExecDeps{
		setns: func(fd, nstype int) error {
			if fd != inheritedNetNSFD || nstype != unix.CLONE_NEWNET {
				t.Fatalf("unexpected setns(%d, %d)", fd, nstype)
			}
			order = append(order, "setns")
			return nil
		},
		closeFD: func(fd int) error {
			if fd != inheritedNetNSFD {
				t.Fatalf("unexpected closeFD(%d)", fd)
			}
			order = append(order, "close")
			return nil
		},
		dropCaps: func() error {
			order = append(order, "dropCaps")
			return nil
		},
		execve: func(argv0 string, argv []string, _ []string) error {
			order = append(order, "exec")
			gotArgv0 = argv0
			gotArgv = argv
			return nil
		},
	})
	if err != nil {
		t.Fatalf("runNetNSExecWith: %v", err)
	}
	wantOrder := []string{"setns", "close", "dropCaps", "exec"}
	if !reflect.DeepEqual(order, wantOrder) {
		t.Errorf("order = %v, want %v", order, wantOrder)
	}
	if gotArgv0 != spec.Binary {
		t.Errorf("argv0 = %q, want %q", gotArgv0, spec.Binary)
	}
	wantArgv := append([]string{spec.Binary}, spec.Args...)
	if !reflect.DeepEqual(gotArgv, wantArgv) {
		t.Errorf("argv = %v, want %v", gotArgv, wantArgv)
	}
}

func TestRunNetNSExecValidationAndErrors(t *testing.T) {
	if err := runNetNSExecWith(nil, netNSExecDeps{}); err == nil {
		t.Fatal("expected error for missing args")
	}
	if err := runNetNSExecWith([]string{`{"netns_fd":2,"binary":"/bin/fc"}`}, netNSExecDeps{}); err == nil {
		t.Fatal("expected error for netns_fd < 3")
	}
	raw, _ := json.Marshal(NetNSExecSpec{NetNSFD: 3, Binary: "/bin/fc"})
	if err := runNetNSExecWith([]string{string(raw)}, netNSExecDeps{
		setns: func(int, int) error { return errors.New("boom") },
	}); err == nil {
		t.Fatal("expected setns error")
	}
}

func TestCommandInNetNS(t *testing.T) {
	f, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cmd, cleanup, err := CommandInNetNS("/self/worker", "/bin/firecracker", []string{"--id", "uid-1"}, netns.Handle(f.Fd()), nil)
	if err != nil {
		t.Fatalf("CommandInNetNS: %v", err)
	}
	defer cleanup()
	if len(cmd.Args) != 3 || cmd.Args[1] != NetNSExecFlag {
		t.Fatalf("unexpected cmd.Args: %v", cmd.Args)
	}
	if len(cmd.ExtraFiles) != 1 {
		t.Fatalf("expected 1 extra file, got %d", len(cmd.ExtraFiles))
	}
	spec, err := parseNetNSExecArgs(cmd.Args[2:])
	if err != nil {
		t.Fatalf("parseNetNSExecArgs: %v", err)
	}
	if spec.Binary != "/bin/firecracker" || spec.NetNSFD != inheritedNetNSFD {
		t.Errorf("unexpected spec: %+v", spec)
	}
}
