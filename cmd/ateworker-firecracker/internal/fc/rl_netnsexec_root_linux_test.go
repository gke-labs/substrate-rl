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

// FORK-ONLY(substrate-rl): root-gated netnsexec isolation and leak tests.

package fc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"go.ate.dev/substrate/internal/leakcheck"
	"go.ate.dev/substrate/internal/netns"
	"go.ate.dev/substrate/internal/roottest"
)

func runInActorNetNS(t *testing.T, selfExe, bin string, args []string, ns netns.Handle) (string, error) {
	t.Helper()
	cmd, cleanup, err := CommandInNetNS(selfExe, bin, args, ns, nil)
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		cleanup()
		return "", err
	}
	cleanup()
	return "", cmd.Wait()
}

func outputInActorNetNS(t *testing.T, selfExe, bin string, args []string, ns netns.Handle) (string, error) {
	t.Helper()
	cmd, cleanup, err := CommandInNetNS(selfExe, bin, args, ns, nil)
	if err != nil {
		return "", err
	}
	defer cleanup()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestRootNetNSExecIsolationAndNoLeaks(t *testing.T) {
	roottest.Require(t, "create named network namespace and run setns + capability drop")

	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	readlinkBin, err := exec.LookPath("readlink")
	if err != nil {
		t.Fatalf("readlink not found: %v", err)
	}
	catBin, err := exec.LookPath("cat")
	if err != nil {
		t.Fatalf("cat not found: %v", err)
	}
	envBin, err := exec.LookPath("env")
	if err != nil {
		t.Fatalf("env not found: %v", err)
	}

	parentNS, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SECRET_WORKER_TOKEN", "must-not-leak")

	nsName := fmt.Sprintf("rl-fc-netns-%d", os.Getpid())
	check := leakcheck.Check(t,
		leakcheck.WithMountPrefix("/run/netns/"+nsName),
		leakcheck.WithNetNSPrefixes(nsName),
		leakcheck.WithNetIfacePrefixes(),
	)
	defer check()
	ns, err := netns.CreateNamed(nsName)
	if err != nil {
		t.Fatalf("CreateNamed(%q): %v", nsName, err)
	}
	defer func() {
		_ = ns.Close()
		if rerr := netns.RemoveNamed(nsName); rerr != nil {
			t.Errorf("RemoveNamed(%q): %v", nsName, rerr)
		}
	}()

	var wantNS string
	if err := netns.Do(context.Background(), ns, func(context.Context) error {
		var rerr error
		wantNS, rerr = os.Readlink("/proc/thread-self/ns/net")
		return rerr
	}); err != nil {
		t.Fatalf("reading actor netns inode: %v", err)
	}
	if wantNS == parentNS {
		t.Fatalf("actor netns %q matches parent netns", wantNS)
	}

	// Child must enter the actor netns.
	gotNS, err := outputInActorNetNS(t, selfExe, readlinkBin, []string{"/proc/self/ns/net"}, ns)
	if err != nil {
		t.Fatalf("readlink netns in child: %v (%s)", err, gotNS)
	}
	if strings.TrimSpace(gotNS) != wantNS {
		t.Errorf("child netns = %q, want %q (parent %q)", strings.TrimSpace(gotNS), wantNS, parentNS)
	}

	// Inherited netns fd 3 must be closed before execve.
	if out, err := outputInActorNetNS(t, selfExe, readlinkBin, []string{"/proc/self/fd/3"}, ns); err == nil {
		t.Errorf("child still had fd 3 open: %q", strings.TrimSpace(out))
	}

	// All capability sets must be zero and NoNewPrivs must be 1.
	statusOut, err := outputInActorNetNS(t, selfExe, catBin, []string{"/proc/self/status"}, ns)
	if err != nil {
		t.Fatalf("cat /proc/self/status in child: %v (%s)", err, statusOut)
	}
	st := parseProcStatus(statusOut)
	for _, field := range []string{"CapEff", "CapPrm", "CapInh", "CapAmb", "CapBnd"} {
		if st[field] != "0000000000000000" {
			t.Errorf("%s = %q, want 0000000000000000", field, st[field])
		}
	}
	if st["NoNewPrivs"] != "1" {
		t.Errorf("NoNewPrivs = %q, want 1", st["NoNewPrivs"])
	}

	// Environment must be stripped to minimalFirecrackerEnv.
	envOut, err := outputInActorNetNS(t, selfExe, envBin, nil, ns)
	if err != nil {
		t.Fatalf("env in child: %v (%s)", err, envOut)
	}
	if strings.Contains(envOut, "SECRET_WORKER_TOKEN") {
		t.Errorf("child leaked SECRET_WORKER_TOKEN: %s", envOut)
	}
	if strings.TrimSpace(envOut) != strings.Join(minimalFirecrackerEnv, "\n") {
		t.Errorf("child env = %q, want %q", strings.TrimSpace(envOut), strings.Join(minimalFirecrackerEnv, "\n"))
	}

	// Failed exec and immediate post-Start cleanup must not leak FDs or children.
	if _, err := runInActorNetNS(t, selfExe, "/nonexistent-firecracker-binary", nil, ns); err == nil {
		t.Error("expected error executing missing binary")
	}
	if _, _, err := CommandInNetNS(selfExe, catBin, nil, -1, nil); err == nil {
		t.Error("expected error for negative netns handle")
	}

	// Parent netns must remain unchanged.
	afterNS, err := os.Readlink("/proc/self/ns/net")
	if err != nil || afterNS != parentNS {
		t.Fatalf("parent netns changed: %q -> %q (err=%v)", parentNS, afterNS, err)
	}
}
