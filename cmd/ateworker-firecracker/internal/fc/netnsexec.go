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
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"go.ate.dev/substrate/internal/netns"
)

const (
	NetNSExecFlag = "--fc-netns-exec"
	// ExtraFiles[0] is always inherited as fd 3 by the exec'd child.
	inheritedNetNSFD = 3
)

type NetNSExecSpec struct {
	NetNSFD int      `json:"netns_fd"`
	Binary  string   `json:"binary"`
	Args    []string `json:"args"`
}

type netNSExecDeps struct {
	setns    func(fd, nstype int) error
	closeFD  func(fd int) error
	dropCaps func() error
	execve   func(argv0 string, argv []string, envv []string) error
}

func RunNetNSExec(args []string) error {
	// setns, prctl (capbset/ambient/no_new_privs), capset, and execve are all
	// per-OS-thread in Linux. Pin this goroutine to one OS thread so the Go
	// scheduler cannot migrate us onto another M (which would still be in the
	// worker pod's netns with full capabilities!) between setns/dropCaps and execve.
	runtime.LockOSThread()
	return runNetNSExecWith(args, netNSExecDeps{
		setns:    unix.Setns,
		closeFD:  unix.Close,
		dropCaps: dropAllCapabilities,
		execve:   syscall.Exec,
	})
}

// minimalFirecrackerEnv is the stripped environment passed to Firecracker via
// execve so worker pod credentials and unrelated env vars are not leaked.
var minimalFirecrackerEnv = []string{
	"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
}

func runNetNSExecWith(args []string, deps netNSExecDeps) error {
	spec, err := parseNetNSExecArgs(args)
	if err != nil {
		return err
	}
	binaryPath := spec.Binary
	if !filepath.IsAbs(binaryPath) {
		resolved, lookErr := exec.LookPath(binaryPath)
		if lookErr != nil {
			return fmt.Errorf("resolving binary %q: %w", binaryPath, lookErr)
		}
		binaryPath = resolved
	}
	if err := deps.setns(spec.NetNSFD, unix.CLONE_NEWNET); err != nil {
		return fmt.Errorf("entering actor netns fd %d: %w", spec.NetNSFD, err)
	}
	_ = deps.closeFD(spec.NetNSFD)
	if err := deps.dropCaps(); err != nil {
		return fmt.Errorf("dropping capabilities before exec: %w", err)
	}
	return deps.execve(binaryPath, append([]string{binaryPath}, spec.Args...), minimalFirecrackerEnv)
}

func parseNetNSExecArgs(args []string) (NetNSExecSpec, error) {
	if len(args) != 1 {
		return NetNSExecSpec{}, fmt.Errorf("expected 1 spec argument, got %d", len(args))
	}
	var spec NetNSExecSpec
	if err := json.Unmarshal([]byte(args[0]), &spec); err != nil {
		return NetNSExecSpec{}, fmt.Errorf("invalid netns-exec spec: %w", err)
	}
	if err := validateNetNSExecSpec(spec); err != nil {
		return NetNSExecSpec{}, err
	}
	return spec, nil
}

func validateNetNSExecSpec(spec NetNSExecSpec) error {
	if spec.Binary == "" {
		return errors.New("netns-exec spec requires binary")
	}
	if spec.NetNSFD < inheritedNetNSFD {
		return fmt.Errorf("netns-exec spec requires netns_fd >= %d, got %d", inheritedNetNSFD, spec.NetNSFD)
	}
	return nil
}

// CommandInNetNS prepares a re-exec command that joins actorNetNS, drops
// capabilities, and execs binary. The caller must invoke cleanup after Start.
func CommandInNetNS(
	selfExe, binary string,
	args []string,
	actorNetNS netns.Handle,
	baseAttr *syscall.SysProcAttr,
) (*exec.Cmd, func(), error) {
	if binary == "" {
		return nil, nil, errors.New("binary is required")
	}
	if !filepath.IsAbs(binary) {
		resolved, err := exec.LookPath(binary)
		if err != nil {
			return nil, nil, fmt.Errorf("resolving firecracker binary %q: %w", binary, err)
		}
		binary = resolved
	}
	if actorNetNS < 0 {
		return nil, nil, errors.New("invalid actor netns handle")
	}
	dupFD, err := unix.FcntlInt(uintptr(actorNetNS), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("duplicating actor netns fd: %w", err)
	}
	nsFile := os.NewFile(uintptr(dupFD), "actor-netns")
	spec := NetNSExecSpec{
		NetNSFD: inheritedNetNSFD,
		Binary:  binary,
		Args:    args,
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		_ = nsFile.Close()
		return nil, nil, err
	}
	cmd := exec.Command(selfExe, NetNSExecFlag, string(raw))
	cmd.Env = []string{"GOMAXPROCS=1", "GOGC=off"}
	cmd.ExtraFiles = []*os.File{nsFile}
	if baseAttr != nil {
		attr := *baseAttr
		cmd.SysProcAttr = &attr
	}
	return cmd, func() { _ = nsFile.Close() }, nil
}

func dropAllCapabilities() error {
	lastCap := readCapLastCap()
	for capNum := 0; capNum <= lastCap; capNum++ {
		if err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(capNum), 0, 0, 0); err != nil {
			if errors.Is(err, unix.EINVAL) {
				break
			}
			if errors.Is(err, unix.EPERM) {
				fmt.Fprintf(os.Stderr, "netns-exec: PR_CAPBSET_DROP(%d) returned EPERM; stopping bounding-set drop\n", capNum)
				break
			}
			return fmt.Errorf("PR_CAPBSET_DROP(%d): %w", capNum, err)
		}
	}
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil && !errors.Is(err, unix.EINVAL) {
		return fmt.Errorf("PR_CAP_AMBIENT_CLEAR_ALL: %w", err)
	}
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capset(&hdr, &data[0]); err != nil {
		return fmt.Errorf("capset zero: %w", err)
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("PR_SET_NO_NEW_PRIVS: %w", err)
	}
	return nil
}

func readCapLastCap() int {
	b, err := os.ReadFile("/proc/sys/kernel/cap_last_cap")
	if err != nil {
		return 63
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n < 0 {
		return 63
	}
	return n
}
