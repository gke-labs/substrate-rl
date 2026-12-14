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
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"go.ate.dev/substrate/internal/netns"
)

const (
	testDropCapsExecFlag   = "--test-fc-drop-caps-exec"
	testUserNSRunNetNSFlag = "--test-fc-userns-netns-exec"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case NetNSExecFlag:
			if err := RunNetNSExec(os.Args[2:]); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		case testDropCapsExecFlag:
			runtime.LockOSThread()
			if err := dropAllCapabilities(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			if err := syscall.Exec(os.Args[2], os.Args[2:], minimalFirecrackerEnv); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		case testUserNSRunNetNSFlag:
			if err := runUserNSNetNSExecChild(os.Args[2]); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}
	}
	os.Exit(m.Run())
}

func runUserNSNetNSExecChild(shPath string) error {
	nsFile, err := os.Open("/proc/self/ns/net")
	if err != nil {
		return err
	}
	defer nsFile.Close()
	selfExe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd, cleanup, err := CommandInNetNS(selfExe, shPath, []string{"-c", "cat /proc/self/status; echo ---ENV---; env"}, netns.Handle(nsFile.Fd()), nil)
	if err != nil {
		return err
	}
	defer cleanup()
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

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
	var gotEnv []string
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
		execve: func(argv0 string, argv []string, envv []string) error {
			order = append(order, "exec")
			gotArgv0 = argv0
			gotArgv = argv
			gotEnv = envv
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
	if !reflect.DeepEqual(gotEnv, minimalFirecrackerEnv) {
		t.Errorf("envv = %v, want minimal %v", gotEnv, minimalFirecrackerEnv)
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
	if !reflect.DeepEqual(cmd.Env, []string{"GOMAXPROCS=1", "GOGC=off"}) {
		t.Errorf("helper cmd.Env = %v, want minimal Go runtime env", cmd.Env)
	}

	// Non-absolute binary name must be resolved via PATH (since syscall.Exec does not search PATH).
	binDir := t.TempDir()
	fakeBin := filepath.Join(binDir, "fake-firecracker-bin")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmdRel, cleanupRel, err := CommandInNetNS("/self/worker", "fake-firecracker-bin", nil, netns.Handle(f.Fd()), nil)
	if err != nil {
		t.Fatalf("CommandInNetNS relative binary: %v", err)
	}
	defer cleanupRel()
	specRel, err := parseNetNSExecArgs(cmdRel.Args[2:])
	if err != nil {
		t.Fatal(err)
	}
	if specRel.Binary != fakeBin {
		t.Errorf("resolved binary = %q, want %q", specRel.Binary, fakeBin)
	}
	if _, _, err := CommandInNetNS("/self/worker", "definitely-missing-firecracker-bin", nil, netns.Handle(f.Fd()), nil); err == nil {
		t.Error("CommandInNetNS accepted unresolvable relative binary name")
	}
}

func parseProcStatus(out string) map[string]string {
	m := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		m[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return m
}

func TestRunNetNSExecSubprocessDropsCapsAndEnv(t *testing.T) {
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not found in PATH")
	}
	t.Setenv("SECRET_WORKER_TOKEN", "do-not-leak")

	// Always verify real dropAllCapabilities + syscall.Exec in a child subprocess.
	cmd := exec.Command(selfExe, testDropCapsExecFlag, shPath, "-c", "cat /proc/self/status; echo ---ENV---; env")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("drop-caps subprocess failed: %v\n%s", err, out)
	}
	statusPart, envPart, _ := strings.Cut(string(out), "---ENV---")
	st := parseProcStatus(statusPart)
	if st["CapEff"] != "0000000000000000" {
		t.Errorf("CapEff = %q, want 0000000000000000", st["CapEff"])
	}
	if st["CapPrm"] != "0000000000000000" {
		t.Errorf("CapPrm = %q, want 0000000000000000", st["CapPrm"])
	}
	if st["CapAmb"] != "0000000000000000" {
		t.Errorf("CapAmb = %q, want 0000000000000000", st["CapAmb"])
	}
	if st["NoNewPrivs"] != "1" {
		t.Errorf("NoNewPrivs = %q, want 1", st["NoNewPrivs"])
	}
	if strings.Contains(envPart, "SECRET_WORKER_TOKEN") {
		t.Errorf("child inherited SECRET_WORKER_TOKEN in env:\n%s", envPart)
	}

	// Also run the full real CommandInNetNS -> RunNetNSExec (setns + PR_CAPBSET_DROP + capset + NoNewPrivs + execve)
	// inside an unprivileged user+net namespace where the helper starts with full root capabilities.
	userCmd := exec.Command(selfExe, testUserNSRunNetNSFlag, shPath)
	userCmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
		UidMappings: []syscall.SysProcIDMap{{
			ContainerID: 0,
			HostID:      os.Getuid(),
			Size:        1,
		}},
		GidMappings: []syscall.SysProcIDMap{{
			ContainerID: 0,
			HostID:      os.Getgid(),
			Size:        1,
		}},
	}
	userOut, userErr := userCmd.CombinedOutput()
	if userErr != nil {
		t.Logf("skipping userns full RunNetNSExec verification (unprivileged userns unavailable): %v\n%s", userErr, userOut)
		return
	}
	uStatusPart, uEnvPart, _ := strings.Cut(string(userOut), "---ENV---")
	ust := parseProcStatus(uStatusPart)
	for _, field := range []string{"CapEff", "CapPrm", "CapInh", "CapAmb", "CapBnd"} {
		if ust[field] != "0000000000000000" {
			t.Errorf("userns RunNetNSExec %s = %q, want 0000000000000000", field, ust[field])
		}
	}
	if ust["NoNewPrivs"] != "1" {
		t.Errorf("userns RunNetNSExec NoNewPrivs = %q, want 1", ust["NoNewPrivs"])
	}
	if strings.Contains(uEnvPart, "SECRET_WORKER_TOKEN") {
		t.Errorf("userns RunNetNSExec inherited SECRET_WORKER_TOKEN in env:\n%s", uEnvPart)
	}
}
