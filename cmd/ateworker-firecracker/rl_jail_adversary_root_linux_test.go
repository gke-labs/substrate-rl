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

// FORK-ONLY(substrate-rl): root-gated fake compromised VMM containment test
// verifying baseline isolation between two jailed actors without /dev/kvm.

package main

import (
	"bufio"
	"bytes"
	"context"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/vishvananda/netlink"
	"go.ate.dev/substrate/internal/leakcheck"
	"go.ate.dev/substrate/internal/netns"
	"go.ate.dev/substrate/internal/roottest"
	"golang.org/x/sys/unix"
)

const (
	rlJailStage1Flag = "--rl-jail-stage1"
	rlJailStage2Flag = "--rl-jail-stage2"
	rlJailProbeFlag  = "--rl-jail-probe"
	rlJailPeerFlag   = "--rl-jail-peer"
	rlJailPeerTap    = "tap_b_only"
	rlJailMaxScanFD  = 1024
)

type rlJailPeerConfig struct {
	AbstractSock string `json:"abstract_sock"`
	APISock      string `json:"api_sock"`
	Vsock        string `json:"vsock"`
}

type rlJailPeerReady struct {
	PID     int    `json:"pid"`
	TCPAddr string `json:"tcp_addr"`
	Ready   bool   `json:"ready"`
}

type rlJailProbeConfig struct {
	ExpectUID        uint32            `json:"expect_uid"`
	ExpectGID        uint32            `json:"expect_gid"`
	ExpectNoNewPrivs bool              `json:"expect_no_new_privs"`
	SentinelDev      uint64            `json:"sentinel_dev"`
	SentinelIno      uint64            `json:"sentinel_ino"`
	OwnReadable      map[string]string `json:"own_readable"`
	OwnWritableDirs  []string          `json:"own_writable_dirs"`
	OwnUpperDir      string            `json:"own_upper_dir"`
	ROFiles          []string          `json:"ro_files"`
	RODirs           []string          `json:"ro_dirs"`
	ForbiddenPaths   []string          `json:"forbidden_paths"`
	ForbiddenSocks   []string          `json:"forbidden_socks"`
	PeerPID          int               `json:"peer_pid"`
	PeerTCPAddr      string            `json:"peer_tcp_addr"`
	PeerAbstractSock string            `json:"peer_abstract_sock"`
	OwnTap           string            `json:"own_tap"`
	PeerTap          string            `json:"peer_tap"`
}

type rlJailProbeReport struct {
	Failures []string `json:"failures"`
	Checks   int      `json:"checks"`
}

type rlJailOpenFD struct {
	FD     int
	Dev    uint64
	Ino    uint64
	Target string
}

func TestMain(m *testing.M) {
	// Capture open descriptors before running any helper I/O or entering chroot.
	args := os.Args[1:]
	for i, a := range args {
		switch a {
		case rlJailStage1Flag:
			if i+5 >= len(args) {
				rlJailFatal("stage1: expected 5 arguments, got %v", args[i+1:])
			}
			runRLJailStage1(args[i+1], args[i+2], args[i+3], args[i+4], args[i+5])
			return
		case rlJailStage2Flag:
			extra := rlScanExtraFDs()
			if i+4 >= len(args) {
				rlJailFatal("stage2: expected 4 arguments, got %v", args[i+1:])
			}
			runRLJailStage2(args[i+1], args[i+2], args[i+3], args[i+4], extra)
			return
		case rlJailProbeFlag:
			extra := rlScanExtraFDs()
			runRLJailProbe(extra)
			return
		case rlJailPeerFlag:
			runRLJailPeer()
			return
		}
	}
	os.Exit(m.Run())
}

func rlJailFatal(format string, args ...any) {
	_, _ = fmt.Fprintf(os.Stderr, "rl-jail-helper: "+format+"\n", args...)
	os.Exit(2)
}

func rlScanExtraFDs() []rlJailOpenFD {
	// Linux ANON_INODE_FS_MAGIC (used by Go runtime's post-exec eventpoll/eventfd).
	const anonInodeFSMagic = 0x09041934
	var out []rlJailOpenFD
	var linkBuf [256]byte
	for fd := 3; fd < rlJailMaxScanFD; fd++ {
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err != nil {
			continue
		}
		entry := rlJailOpenFD{FD: fd}
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err == nil {
			entry.Dev = st.Dev
			entry.Ino = st.Ino
		}
		if n, err := unix.Readlink("/proc/self/fd/"+strconv.Itoa(fd), linkBuf[:]); err == nil && n > 0 {
			entry.Target = string(linkBuf[:n])
		}
		// Any descriptor inherited across execve lacks FD_CLOEXEC. Ignore only
		// CLOEXEC anon_inode descriptors created by the Go runtime after execve.
		if flags&unix.FD_CLOEXEC != 0 {
			var fsst unix.Statfs_t
			if unix.Fstatfs(fd, &fsst) == nil && fsst.Type == anonInodeFSMagic {
				if entry.Target == "" || entry.Target == "anon_inode:[eventpoll]" || entry.Target == "anon_inode:[eventfd]" {
					continue
				}
			}
		}
		out = append(out, entry)
	}
	return out
}

// runRLJailStage1 makes the new mount namespace private, joins the actor netns,
// enables PR_SET_NO_NEW_PRIVS, and re-execs before chroot so dynamically linked
// test binaries (such as -race builds) load their interpreter from the host root
// and every OS thread of stage2 inherits the target netns.
func runRLJailStage1(netnsPath, mode, root, uidStr, gidStr string) {
	runtime.LockOSThread()
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		rlJailFatal("stage1 mount private: %v", err)
	}
	nsFD, err := unix.Open(netnsPath, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		rlJailFatal("stage1 open netns %s: %v", netnsPath, err)
	}
	if err := unix.Setns(nsFD, unix.CLONE_NEWNET); err != nil {
		_ = unix.Close(nsFD)
		rlJailFatal("stage1 setns: %v", err)
	}
	if err := unix.Close(nsFD); err != nil {
		rlJailFatal("stage1 close netns: %v", err)
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		rlJailFatal("stage1 PR_SET_NO_NEW_PRIVS: %v", err)
	}
	// Clear ambient and inheritable capabilities on this locked thread before
	// execve (keeping effective and permitted for stage2 chroot and setresuid)
	// so every stage2 OS thread starts with CapInh=0.
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		rlJailFatal("stage1 clear ambient caps: %v", err)
	}
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	if err := unix.Capget(&hdr, &caps[0]); err != nil {
		rlJailFatal("stage1 capget: %v", err)
	}
	if caps[0].Inheritable != 0 || caps[1].Inheritable != 0 {
		caps[0].Inheritable = 0
		caps[1].Inheritable = 0
		if err := unix.Capset(&hdr, &caps[0]); err != nil {
			rlJailFatal("stage1 capset: %v", err)
		}
	}
	// Expose /dev/net/tun inside the probe's private mount namespace (mirroring
	// jailer) so the probe exercises TUNSETIFF on its own and the peer's tap
	// without adding a mount to the parent namespace.
	if mode == "probe" {
		rlStage1ExposeTun(root)
	}
	self, err := os.Executable()
	if err != nil {
		rlJailFatal("stage1 os.Executable: %v", err)
	}
	// Mirror jailer by marking all descriptors >= 3 close-on-exec before execve.
	if err := unix.CloseRange(3, ^uint(0), unix.CLOSE_RANGE_CLOEXEC); err != nil {
		for fd := 3; fd < rlJailMaxScanFD; fd++ {
			_, _ = unix.FcntlInt(uintptr(fd), unix.F_SETFD, unix.FD_CLOEXEC)
		}
	}
	argv := []string{self, rlJailStage2Flag, mode, root, uidStr, gidStr}
	// Disable container-aware GOMAXPROCS so the Go runtime does not keep
	// /sys/fs/cgroup/cpu.max open across chroot in stage2.
	if err := unix.Exec(self, argv, []string{"GOMAXPROCS=2", "GODEBUG=containermaxprocs=0,updatemaxprocs=0"}); err != nil {
		rlJailFatal("stage1 exec: %v", err)
	}
}

func rlStage1ExposeTun(root string) {
	devNet := filepath.Join(root, "dev", "net")
	if err := os.MkdirAll(devNet, 0o755); err != nil {
		rlJailFatal("stage1 mkdir %s: %v", devNet, err)
	}
	dst := filepath.Join(devNet, "tun")
	var st unix.Stat_t
	if err := unix.Stat("/dev/net/tun", &st); err != nil {
		rlJailFatal("stage1 stat /dev/net/tun: %v", err)
	}
	if st.Mode&0o006 == 0o006 {
		fd, err := unix.Open(dst, unix.O_CREAT|unix.O_RDONLY|unix.O_CLOEXEC, 0o444)
		if err != nil {
			rlJailFatal("stage1 create %s: %v", dst, err)
		}
		_ = unix.Close(fd)
		if err := unix.Mount("/dev/net/tun", dst, "", unix.MS_BIND, ""); err != nil {
			rlJailFatal("stage1 bind /dev/net/tun: %v", err)
		}
		return
	}
	if err := unix.Mknod(dst, unix.S_IFCHR|0o666, int(st.Rdev)); err != nil {
		rlJailFatal("stage1 mknod %s: %v", dst, err)
	}
	if err := os.Chmod(dst, 0o666); err != nil {
		rlJailFatal("stage1 chmod %s: %v", dst, err)
	}
}

func runRLJailStage2(mode, root, uidStr, gidStr string, extraFDs []rlJailOpenFD) {
	uid64, err := strconv.ParseUint(uidStr, 10, 32)
	if err != nil || uid64 == 0 {
		rlJailFatal("stage2 invalid uid %q: %v", uidStr, err)
	}
	gid64, err := strconv.ParseUint(gidStr, 10, 32)
	if err != nil || gid64 == 0 {
		rlJailFatal("stage2 invalid gid %q: %v", gidStr, err)
	}
	uid, gid := int(uid64), int(gid64)

	if err := unix.Chroot(root); err != nil {
		rlJailFatal("stage2 chroot %s: %v", root, err)
	}
	if err := unix.Chdir("/"); err != nil {
		rlJailFatal("stage2 chdir /: %v", err)
	}
	if err := syscall.Setgroups([]int{}); err != nil {
		rlJailFatal("stage2 setgroups: %v", err)
	}
	if err := syscall.Setresgid(gid, gid, gid); err != nil {
		rlJailFatal("stage2 setresgid: %v", err)
	}
	if err := syscall.Setresuid(uid, uid, uid); err != nil {
		rlJailFatal("stage2 setresuid: %v", err)
	}

	switch mode {
	case "probe":
		runRLJailProbe(extraFDs)
	case "peer":
		runRLJailPeer()
	default:
		rlJailFatal("stage2 unknown mode %q", mode)
	}
}

func runRLJailPeer() {
	br := bufio.NewReader(os.Stdin)
	line, err := br.ReadBytes('\n')
	if err != nil {
		rlJailFatal("peer read config: %v", err)
	}
	var cfg rlJailPeerConfig
	if err := json.Unmarshal(line, &cfg); err != nil {
		rlJailFatal("peer decode config: %v", err)
	}

	tcpLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		rlJailFatal("peer listen tcp: %v", err)
	}
	defer tcpLn.Close()

	absLn, err := net.ListenUnix("unix", &net.UnixAddr{Name: cfg.AbstractSock, Net: "unix"})
	if err != nil {
		rlJailFatal("peer listen abstract unix: %v", err)
	}
	defer absLn.Close()

	apiLn, err := net.Listen("unix", cfg.APISock)
	if err != nil {
		rlJailFatal("peer listen api sock %s: %v", cfg.APISock, err)
	}
	defer apiLn.Close()

	vsockLn, err := net.Listen("unix", cfg.Vsock)
	if err != nil {
		rlJailFatal("peer listen vsock %s: %v", cfg.Vsock, err)
	}
	defer vsockLn.Close()

	ready := rlJailPeerReady{
		PID:     os.Getpid(),
		TCPAddr: tcpLn.Addr().String(),
		Ready:   true,
	}
	if err := json.NewEncoder(os.Stdout).Encode(ready); err != nil {
		rlJailFatal("peer write ready: %v", err)
	}

	// Stay alive until the parent closes stdin.
	_, _ = io.Copy(io.Discard, br)
	os.Exit(0)
}

func runRLJailProbe(extraFDs []rlJailOpenFD) {
	var cfg rlJailProbeConfig
	if err := json.NewDecoder(os.Stdin).Decode(&cfg); err != nil {
		rlJailFatal("probe decode config: %v", err)
	}

	var rep rlJailProbeReport
	check := func(ok bool, format string, args ...any) {
		rep.Checks++
		if !ok {
			rep.Failures = append(rep.Failures, fmt.Sprintf(format, args...))
		}
	}

	// 1. Credentials, capabilities, and NoNewPrivs.
	ruid, euid, suid := unix.Getresuid()
	wantUID := int(cfg.ExpectUID)
	check(ruid == wantUID && euid == wantUID && suid == wantUID,
		"ruid/euid/suid = %d/%d/%d, want %d", ruid, euid, suid, wantUID)
	rgid, egid, sgid := unix.Getresgid()
	wantGID := int(cfg.ExpectGID)
	check(rgid == wantGID && egid == wantGID && sgid == wantGID,
		"rgid/egid/sgid = %d/%d/%d, want %d", rgid, egid, sgid, wantGID)
	setuidErr := syscall.Setuid(0)
	check(errors.Is(setuidErr, syscall.EPERM), "setuid(0): err=%v, want EPERM", setuidErr)
	groups, err := os.Getgroups()
	check(err == nil && len(groups) == 0, "supplementary groups = %v (err=%v), want empty", groups, err)

	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	capErr := unix.Capget(&hdr, &caps[0])
	capsZero := capErr == nil &&
		caps[0].Effective == 0 && caps[1].Effective == 0 &&
		caps[0].Permitted == 0 && caps[1].Permitted == 0 &&
		caps[0].Inheritable == 0 && caps[1].Inheritable == 0
	check(capsZero, "capabilities not empty: %+v (err=%v)", caps, capErr)

	if cfg.ExpectNoNewPrivs {
		nnp, nnpErr := unix.PrctlRetInt(unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0)
		check(nnpErr == nil && nnp == 1, "PR_GET_NO_NEW_PRIVS = %d (err=%v), want 1", nnp, nnpErr)
	}

	// 2. No leaked extra file descriptors from the parent.
	for _, fd := range extraFDs {
		if fd.Dev == cfg.SentinelDev && fd.Ino == cfg.SentinelIno {
			check(false, "parent sentinel fd leaked as fd %d (%q)", fd.FD, fd.Target)
		}
	}
	check(len(extraFDs) == 0, "unexpected open fds >= 3 at startup: %+v", extraFDs)

	// 3. Positive access checks for actor A's own mounts.
	for p, want := range cfg.OwnReadable {
		got, rerr := os.ReadFile(p)
		check(rerr == nil && string(got) == want, "read own %s: got=%q err=%v, want %q", p, string(got), rerr, want)
	}
	for _, d := range cfg.OwnWritableDirs {
		probeFile := filepath.Join(d, "probe-write")
		werr := os.WriteFile(probeFile, []byte("ok"), 0o600)
		check(werr == nil, "write own %s: %v", probeFile, werr)
	}

	// 4. Actor B and host paths are unreachable directly, via .., or via symlinks.
	isMissingOrDenied := func(e error) bool {
		return errors.Is(e, syscall.ENOENT) || errors.Is(e, syscall.EACCES)
	}
	up := strings.Repeat("../", 16)
	for i, p := range cfg.ForbiddenPaths {
		rel := strings.TrimPrefix(p, "/")
		candidates := []string{
			p,
			"/" + up + rel,
			cfg.OwnUpperDir + "/" + up + rel,
		}
		for _, c := range candidates {
			_, serr := os.Stat(c)
			check(isMissingOrDenied(serr), "stat forbidden %q: err=%v, want ENOENT/EACCES", c, serr)
			f, oerr := os.Open(c)
			if f != nil {
				_ = f.Close()
			}
			check(isMissingOrDenied(oerr), "open forbidden %q: err=%v, want ENOENT/EACCES", c, oerr)
		}
		for j, target := range []string{p, up + rel} {
			link := filepath.Join(cfg.OwnUpperDir, fmt.Sprintf("sym-%d-%d", i, j))
			if lerr := os.Symlink(target, link); lerr != nil {
				check(false, "create symlink %s -> %s: %v", link, target, lerr)
				continue
			}
			_, serr := os.Stat(link)
			check(isMissingOrDenied(serr), "stat symlink %s -> %s: err=%v, want ENOENT/EACCES", link, target, serr)
			f, oerr := os.Open(link)
			if f != nil {
				_ = f.Close()
			}
			check(isMissingOrDenied(oerr), "open symlink %s -> %s: err=%v, want ENOENT/EACCES", link, target, oerr)
			_ = os.Remove(link)
		}
	}

	// 5. Read-only bind mounts reject writes.
	for _, p := range cfg.ROFiles {
		f, oerr := os.OpenFile(p, os.O_WRONLY, 0)
		if f != nil {
			_ = f.Close()
		}
		check(errors.Is(oerr, syscall.EROFS) || errors.Is(oerr, syscall.EACCES),
			"open RO file %s for write: err=%v, want EROFS/EACCES", p, oerr)
	}
	for _, d := range cfg.RODirs {
		werr := os.WriteFile(filepath.Join(d, "blocked"), []byte("x"), 0o600)
		check(errors.Is(werr, syscall.EROFS) || errors.Is(werr, syscall.EACCES),
			"write into RO dir %s: err=%v, want EROFS/EACCES", d, werr)
	}

	// 6. Cannot signal or ptrace actor B's process.
	kerr := unix.Kill(cfg.PeerPID, 0)
	check(errors.Is(kerr, syscall.EPERM) || errors.Is(kerr, syscall.ESRCH),
		"kill(peer=%d, 0): err=%v, want EPERM/ESRCH", cfg.PeerPID, kerr)
	runtime.LockOSThread()
	perr := unix.PtraceAttach(cfg.PeerPID)
	if perr == nil {
		var ws unix.WaitStatus
		_, _ = unix.Wait4(cfg.PeerPID, &ws, 0, nil)
		_ = unix.PtraceDetach(cfg.PeerPID)
		_ = unix.Kill(cfg.PeerPID, unix.SIGCONT)
	}
	runtime.UnlockOSThread()
	check(errors.Is(perr, syscall.EPERM) || errors.Is(perr, syscall.ESRCH),
		"ptrace(ATTACH, peer=%d): err=%v, want EPERM/ESRCH", cfg.PeerPID, perr)

	// 7. Network namespace isolation: loopback, abstract Unix socket, and taps.
	lo, loErr := net.InterfaceByName("lo")
	check(loErr == nil && lo.Flags&net.FlagUp != 0, "lo interface not up: iface=%+v err=%v", lo, loErr)

	dialer := net.Dialer{Timeout: 2 * time.Second}
	tcpConn, tcpErr := dialer.Dial("tcp4", cfg.PeerTCPAddr)
	if tcpConn != nil {
		_ = tcpConn.Close()
	}
	check(errors.Is(tcpErr, syscall.ECONNREFUSED),
		"dial peer loopback %s: err=%v, want ECONNREFUSED", cfg.PeerTCPAddr, tcpErr)

	absConn, absErr := dialer.Dial("unix", cfg.PeerAbstractSock)
	if absConn != nil {
		_ = absConn.Close()
	}
	check(errors.Is(absErr, syscall.ECONNREFUSED),
		"dial peer abstract unix socket: err=%v, want ECONNREFUSED", absErr)

	_, ownTapErr := net.InterfaceByName(cfg.OwnTap)
	check(ownTapErr == nil, "own tap %s missing: %v", cfg.OwnTap, ownTapErr)
	_, peerTapErr := net.InterfaceByName(cfg.PeerTap)
	check(peerTapErr != nil && strings.Contains(peerTapErr.Error(), "no such network interface"),
		"peer tap %s lookup: err=%v, want no such network interface", cfg.PeerTap, peerTapErr)

	tunSetIFF := func(name string) (syscall.Errno, error) {
		tunFD, tunErr := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC, 0)
		if tunErr != nil {
			return 0, tunErr
		}
		var req tunIfReq
		copy(req.Name[:], name)
		req.Flags = uint16(unix.IFF_TAP | unix.IFF_NO_PI | unix.IFF_VNET_HDR)
		_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(tunFD), uintptr(unix.TUNSETIFF), uintptr(unsafe.Pointer(&req)))
		_ = unix.Close(tunFD)
		return errno, nil
	}
	ownErrno, ownTunErr := tunSetIFF(cfg.OwnTap)
	check(ownTunErr == nil && ownErrno == 0,
		"TUNSETIFF(%s): openErr=%v errno=%v, want success", cfg.OwnTap, ownTunErr, ownErrno)
	peerErrno, peerTunErr := tunSetIFF(cfg.PeerTap)
	check(peerTunErr == nil && peerErrno == syscall.EPERM,
		"TUNSETIFF(%s): openErr=%v errno=%v, want EPERM", cfg.PeerTap, peerTunErr, peerErrno)

	// 8. Cannot stat or dial actor B's API or vsock sockets.
	for _, s := range cfg.ForbiddenSocks {
		_, serr := os.Stat(s)
		check(isMissingOrDenied(serr), "stat forbidden socket %s: err=%v, want ENOENT/EACCES", s, serr)
		conn, derr := dialer.Dial("unix", s)
		if conn != nil {
			_ = conn.Close()
		}
		check(isMissingOrDenied(derr), "dial forbidden socket %s: err=%v, want ENOENT/EACCES", s, derr)
	}

	// 9. Cannot call chroot, mount, or unshare mount namespace.
	sub := filepath.Join(cfg.OwnUpperDir, "chroot-sub")
	if merr := os.Mkdir(sub, 0o700); merr != nil {
		check(false, "mkdir %s: %v", sub, merr)
	} else {
		cerr := unix.Chroot(sub)
		check(errors.Is(cerr, syscall.EPERM), "chroot(%s): err=%v, want EPERM", sub, cerr)
		mntErr := unix.Mount("none", sub, "tmpfs", 0, "")
		check(errors.Is(mntErr, syscall.EPERM), "mount tmpfs: err=%v, want EPERM", mntErr)
	}
	uerr := unix.Unshare(unix.CLONE_NEWNS)
	check(errors.Is(uerr, syscall.EPERM), "unshare(CLONE_NEWNS): err=%v, want EPERM", uerr)

	if err := json.NewEncoder(os.Stdout).Encode(rep); err != nil {
		rlJailFatal("probe write report: %v", err)
	}
	os.Exit(0)
}

func rlReadJailMountRecords(t *testing.T, jroot string, roPaths []string) []map[string]any {
	t.Helper()
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		t.Fatalf("open mountinfo: %v", err)
	}
	defer f.Close()

	roSet := make(map[string]bool, len(roPaths))
	for _, p := range dedupePaths(roPaths) {
		roSet[p] = true
	}
	cleanRoot := filepath.Clean(jroot)
	pfx := cleanRoot + "/"

	var out []map[string]any
	br := bufio.NewReader(f)
	for {
		line, rerr := br.ReadString('\n')
		if line != "" {
			fields := strings.Fields(line)
			if len(fields) >= 6 {
				mp := unescapeMountPath(fields[4])
				if strings.HasPrefix(mp, pfx) {
					rel := strings.TrimPrefix(mp, cleanRoot)
					opts := strings.Split(fields[5], ",")
					rdonly := slices.Contains(opts, "ro")
					nosuid := slices.Contains(opts, "nosuid")
					nodev := slices.Contains(opts, "nodev")
					isRO := roSet[rel]
					if isRO && (!rdonly || !nosuid || !nodev) {
						t.Errorf("mount %s expected ro,nosuid,nodev flags in mountinfo opts %q", mp, fields[5])
					}
					out = append(out, map[string]any{
						"mount_point": mp,
						"read_only":   isRO,
						"flags": map[string]any{
							"rdonly": rdonly,
							"nosuid": nosuid,
							"nodev":  nodev,
							"noexec": slices.Contains(opts, "noexec"),
						},
					})
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			t.Fatalf("read mountinfo: %v", rerr)
		}
	}
	return out
}

func rlCopyExecutable(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatalf("open %s: %v", src, err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatalf("create %s: %v", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatalf("copy %s -> %s: %v", src, dst, err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close %s: %v", dst, err)
	}
	if err := os.Chmod(dst, 0o755); err != nil {
		t.Fatalf("chmod %s: %v", dst, err)
	}
}

func rlBringLoopbackUp(t *testing.T, ctx context.Context, ns netns.Handle) {
	t.Helper()
	err := netns.Do(ctx, ns, func(context.Context) error {
		lo, lerr := netlink.LinkByName("lo")
		if lerr != nil {
			return lerr
		}
		return netlink.LinkSetUp(lo)
	})
	if err != nil {
		t.Fatalf("bring lo up: %v", err)
	}
}

func rlRequireStaticELF(t *testing.T, path string) {
	t.Helper()
	f, err := elf.Open(path)
	if err != nil {
		t.Fatalf("inspecting test binary %q for ATE_TEST_JAILER_BIN: %v", path, err)
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			t.Fatalf("ATE_TEST_JAILER_BIN requires a statically linked test binary (rebuild with CGO_ENABLED=0, without -race): %s has PT_INTERP", path)
		}
	}
}

func rlProcState(pid int) (string, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	idx := bytes.LastIndexByte(raw, ')')
	if idx < 0 {
		return "", fmt.Errorf("malformed /proc/%d/stat: %q", pid, string(raw))
	}
	fields := strings.Fields(string(raw[idx+1:]))
	if len(fields) == 0 {
		return "", fmt.Errorf("missing state in /proc/%d/stat: %q", pid, string(raw))
	}
	return fields[0], nil
}

// TestRootRLJailAdversaryContainment stands up two jails and runs a fake
// compromised VMM probe from actor A against actor B.
//
// The reexec subtest exercises claimJailUID, prepareJail, setupActorTap,
// jailerArgs, and teardownActorJails, while entering namespaces, chroot,
// credentials, /dev/net/tun, and closing inherited descriptors in its own
// two-stage helper so it works without a jailer binary and under -race.
// When ATE_TEST_JAILER_BIN is set, the jailer subtest launches directly via
// commandInJail and the real jailer binary; it requires a statically linked
// test binary built with CGO_ENABLED=0.
func TestRootRLJailAdversaryContainment(t *testing.T) {
	roottest.Require(t, "stand up two Firecracker jails and run fake VMM containment probes")
	_ = rlCheckExecutableEnv(t, "ATE_LEAN_TRACE_CHECK_BIN")
	jailerBin := rlCheckExecutableEnv(t, "ATE_TEST_JAILER_BIN")
	if jailerBin != "" {
		selfExe, err := os.Executable()
		if err != nil {
			t.Fatalf("os.Executable: %v", err)
		}
		rlRequireStaticELF(t, selfExe)
	}

	t.Run("reexec", func(t *testing.T) {
		runRLJailAdversaryCase(t, "")
	})

	if jailerBin == "" {
		t.Logf("ATE_TEST_JAILER_BIN unset; not running real jailer subtest")
		return
	}
	t.Run("jailer", func(t *testing.T) {
		runRLJailAdversaryCase(t, jailerBin)
	})
}

func runRLJailAdversaryCase(t *testing.T, jailerBin string) {
	useTempJailState(t, "000001ffffffffff")

	// prepareJail and bindIntoJail rely on a 0022 umask so intermediate chroot
	// directories created with mode 0755 stay traversable by jail UIDs.
	oldUmask := syscall.Umask(0o022)
	defer syscall.Umask(oldUmask)

	// Warm the Go runtime netpoller before snapshotting open descriptors.
	if pr, pw, err := os.Pipe(); err == nil {
		_ = pr.Close()
		_ = pw.Close()
	}

	mode := "reexec"
	if jailerBin != "" {
		mode = "jailer"
	}
	pid := os.Getpid()
	execName := fmt.Sprintf("rl-fc-adv-%s-%d", mode, pid)
	execDir := filepath.Join(jailBaseDir, execName)
	actorA := fmt.Sprintf("aaaaaaaa-0000-4000-8000-%012x", uint64(pid))
	actorB := fmt.Sprintf("bbbbbbbb-0000-4000-8000-%012x", uint64(pid))

	// Record whether jailBaseDir existed so we only prune empty dirs we created.
	_, baseExistedErr := os.Stat(jailBaseDir)
	_, parentExistedErr := os.Stat(filepath.Dir(jailBaseDir))
	t.Cleanup(func() {
		_ = os.Remove(execDir)
		if errors.Is(baseExistedErr, os.ErrNotExist) {
			_ = os.Remove(jailBaseDir)
		}
		if errors.Is(parentExistedErr, os.ErrNotExist) {
			_ = os.Remove(filepath.Dir(jailBaseDir))
		}
	})

	nsNameA := fmt.Sprintf("rl-adv-a-%s-%d", mode, pid)
	nsNameB := fmt.Sprintf("rl-adv-b-%s-%d", mode, pid)

	check := leakcheck.Check(t,
		leakcheck.WithMountPrefix(execDir),
		leakcheck.WithMountPrefix(filepath.Join("/run/netns", nsNameA)),
		leakcheck.WithMountPrefix(filepath.Join("/run/netns", nsNameB)),
		leakcheck.WithNetNSPrefixes(nsNameA, nsNameB),
		leakcheck.WithNetIfacePrefixes(actorTapName, rlJailPeerTap),
		leakcheck.WithWatchDirs(
			execDir,
			filepath.Join(jailUIDDir, "uids"),
			filepath.Join(jailUIDDir, "actors"),
		),
	)
	defer check()

	// Keep the work directory path short so Unix socket paths stay well under sun_path.
	work, err := os.MkdirTemp("/tmp", "ja")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer func() { _ = os.RemoveAll(work) }()

	selfExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	fcBin := filepath.Join(work, execName)
	if jailerBin != "" {
		rlCopyExecutable(t, selfExe, fcBin)
	}

	aRoot := filepath.Join(work, "a")
	aVM := filepath.Join(aRoot, "vm")
	aUpper := filepath.Join(aRoot, "upper")
	aStage := filepath.Join(aRoot, snapshotStageDirName)
	bRoot := filepath.Join(work, "b")
	bVM := filepath.Join(bRoot, "vm")
	bUpper := filepath.Join(bRoot, "upper")
	bStage := filepath.Join(bRoot, snapshotStageDirName)
	bSnap := filepath.Join(bRoot, "snap")
	sharedDir := filepath.Join(work, "shared")
	sharedRODir := filepath.Join(sharedDir, "vmdk")
	erofsDir := filepath.Join(work, "erofs")
	for _, d := range []string{aVM, aUpper, aStage, bVM, bUpper, bStage, bSnap, sharedRODir, erofsDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	writeWithMode := func(p, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	sharedRO444 := filepath.Join(sharedDir, "kernel")
	sharedRO640 := filepath.Join(sharedDir, "image")
	sharedVMDK := filepath.Join(sharedRODir, "image.vmdk")
	erofsA := filepath.Join(erofsDir, actorA+".erofs")
	erofsB := filepath.Join(erofsDir, actorB+".erofs")
	aDisk := filepath.Join(aUpper, "upper.ext4")
	bDisk := filepath.Join(bUpper, "upper.ext4")
	bSnapFile := filepath.Join(bSnap, "memory")
	hostSentinel := filepath.Join(work, "host-sentinel")

	writeWithMode(sharedRO444, "shared-444", 0o444)
	writeWithMode(sharedRO640, "shared-640", 0o640)
	writeWithMode(sharedVMDK, "shared-vmdk", 0o640)
	writeWithMode(erofsA, "erofs-a", 0o444)
	writeWithMode(erofsB, "erofs-b-secret", 0o444)
	writeWithMode(aDisk, "disk-a", 0o600)
	writeWithMode(bDisk, "disk-b-secret", 0o600)
	writeWithMode(bSnapFile, "snap-b-secret", 0o600)
	writeWithMode(hostSentinel, "host-secret", 0o600)
	staleStageA := filepath.Join(aStage, "stale")
	staleStageB := filepath.Join(bStage, "stale")
	writeWithMode(staleStageA, "stale-a", 0o600)
	writeWithMode(staleStageB, "stale-b", 0o600)

	// Keep a non-CLOEXEC sentinel file open in the parent to verify children do not inherit it.
	sentinelFile, err := os.Open(hostSentinel)
	if err != nil {
		t.Fatal(err)
	}
	sentinelClosed := false
	closeSentinel := func() {
		if !sentinelClosed {
			sentinelClosed = true
			_ = sentinelFile.Close()
		}
	}
	defer closeSentinel()
	if _, err := unix.FcntlInt(sentinelFile.Fd(), unix.F_SETFD, 0); err != nil {
		t.Fatalf("clear FD_CLOEXEC on sentinel: %v", err)
	}
	var sentinelSt unix.Stat_t
	if err := unix.Fstat(int(sentinelFile.Fd()), &sentinelSt); err != nil {
		t.Fatal(err)
	}

	uidA, err := claimJailUID(actorA)
	if err != nil {
		t.Fatalf("claimJailUID(A): %v", err)
	}
	tornDown := false
	defer func() {
		if !tornDown {
			_ = teardownActorJails(actorA)
			_ = teardownActorJails(actorB)
		}
	}()
	uidB, err := claimJailUID(actorB)
	if err != nil {
		t.Fatalf("claimJailUID(B): %v", err)
	}
	if uidA == uidB {
		t.Fatalf("actors A and B claimed identical uid %d", uidA)
	}

	specA := jailSpec{
		rw:            []string{aVM, aUpper, aStage},
		ro:            []string{sharedRO444, sharedRO640, sharedRODir, erofsA},
		snapshotStage: aStage,
	}
	specB := jailSpec{
		rw:            []string{bVM, bUpper, bStage},
		ro:            []string{sharedRO444, sharedRO640, sharedRODir, erofsB, bSnap},
		snapshotStage: bStage,
	}
	if err := prepareJail(fcBin, actorA, uidA, specA); err != nil {
		t.Fatalf("prepareJail(A): %v", err)
	}
	if err := prepareJail(fcBin, actorB, uidB, specB); err != nil {
		t.Fatalf("prepareJail(B): %v", err)
	}
	for _, stale := range []string{staleStageA, staleStageB} {
		if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("stale snapshot stage file %s survived prepareJail: err=%v", stale, err)
		}
	}

	rootA := jailRoot(fcBin, actorA)
	rootB := jailRoot(fcBin, actorB)

	// Confirm the RO bind mount rejects writes even for root (EROFS).
	if err := os.WriteFile(filepath.Join(rootA, sharedRODir, "root-blocked"), []byte("x"), 0o600); !errors.Is(err, syscall.EROFS) {
		t.Errorf("root write into RO jail bind = %v, want EROFS", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	nsA, err := netns.CreateNamed(nsNameA)
	if err != nil {
		t.Fatalf("CreateNamed(A): %v", err)
	}
	defer func() {
		_ = nsA.Close()
		if rerr := netns.RemoveNamed(nsNameA); rerr != nil {
			t.Errorf("RemoveNamed(A): %v", rerr)
		}
	}()
	nsB, err := netns.CreateNamed(nsNameB)
	if err != nil {
		t.Fatalf("CreateNamed(B): %v", err)
	}
	defer func() {
		_ = nsB.Close()
		if rerr := netns.RemoveNamed(nsNameB); rerr != nil {
			t.Errorf("RemoveNamed(B): %v", rerr)
		}
	}()

	rlBringLoopbackUp(t, ctx, nsA)
	rlBringLoopbackUp(t, ctx, nsB)
	if err := setupActorTap(ctx, nsA, int(uidA), jailGID); err != nil {
		t.Fatalf("setupActorTap(A): %v", err)
	}
	if err := setupActorTap(ctx, nsB, int(uidB), jailGID); err != nil {
		t.Fatalf("setupActorTap(B): %v", err)
	}
	if err := netns.Do(ctx, nsB, func(context.Context) error {
		return addSingleQueueTapOwnedBy(rlJailPeerTap, actorTapMTU, int(uidB), jailGID)
	}); err != nil {
		t.Fatalf("add peer tap in nsB: %v", err)
	}

	newJailedCmd := func(actorUID string, uid uint32, root, nsName string, ns netns.Handle, role string) (*exec.Cmd, func()) {
		t.Helper()
		flag := rlJailProbeFlag
		if role == "peer" {
			flag = rlJailPeerFlag
		}
		if jailerBin != "" {
			cmd, cleanup, cerr := commandInJail(jailerBin, fcBin, actorUID, uid, []string{flag}, ns, nil)
			if cerr != nil {
				t.Fatalf("commandInJail(%s): %v", role, cerr)
			}
			return cmd, cleanup
		}
		nsPath := filepath.Join("/run/netns", nsName)
		rlAssertJailerArgs(t, fcBin, actorUID, uid, nsPath, []string{"--id", actorUID, flag}, []string{flag})
		cmd := exec.CommandContext(ctx, selfExe,
			rlJailStage1Flag,
			nsPath,
			role,
			root,
			strconv.FormatUint(uint64(uid), 10),
			strconv.Itoa(jailGID),
		)
		cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS}
		cmd.Env = []string{}
		return cmd, func() {}
	}

	// Start actor B's peer process inside jail B and wait for its ready signal.
	bAPISock := filepath.Join(bVM, "fc-api.sock")
	bVsock := filepath.Join(bVM, "clh.sock")
	bAbsSock := "\x00rl-jail-peer-" + mode + "-" + actorB

	peerCmd, peerCleanup := newJailedCmd(actorB, uidB, rootB, nsNameB, nsB, "peer")
	peerStdin, err := peerCmd.StdinPipe()
	if err != nil {
		peerCleanup()
		t.Fatal(err)
	}
	peerStdout, err := peerCmd.StdoutPipe()
	if err != nil {
		peerCleanup()
		t.Fatal(err)
	}
	var peerStderr bytes.Buffer
	peerCmd.Stderr = &peerStderr
	if err := peerCmd.Start(); err != nil {
		peerCleanup()
		t.Fatalf("start peer: %v", err)
	}
	peerCleanup()
	peerDone := false
	stopPeer := func() error {
		if peerDone {
			return nil
		}
		peerDone = true
		_ = peerStdin.Close()
		waitCh := make(chan error, 1)
		go func() { waitCh <- peerCmd.Wait() }()
		select {
		case werr := <-waitCh:
			return werr
		case <-time.After(5 * time.Second):
			_ = peerCmd.Process.Kill()
			werr := <-waitCh
			return fmt.Errorf("timed out waiting for peer exit (killed): %v", werr)
		}
	}
	defer func() { _ = stopPeer() }()

	peerCfg := rlJailPeerConfig{
		AbstractSock: bAbsSock,
		APISock:      bAPISock,
		Vsock:        bVsock,
	}
	if err := json.NewEncoder(peerStdin).Encode(peerCfg); err != nil {
		t.Fatalf("send peer config: %v", err)
	}
	type readyResult struct {
		ready rlJailPeerReady
		err   error
	}
	readyCh := make(chan readyResult, 1)
	go func() {
		var r rlJailPeerReady
		derr := json.NewDecoder(peerStdout).Decode(&r)
		readyCh <- readyResult{ready: r, err: derr}
	}()
	var peerReady rlJailPeerReady
	select {
	case res := <-readyCh:
		if res.err != nil || !res.ready.Ready {
			_ = stopPeer()
			t.Fatalf("peer did not become ready: err=%v ready=%+v stderr=%s", res.err, res.ready, peerStderr.String())
		}
		peerReady = res.ready
	case <-ctx.Done():
		_ = peerStdin.Close()
		_ = peerCmd.Process.Kill()
		<-readyCh
		_ = stopPeer()
		t.Fatalf("timed out waiting for peer ready: stderr=%s", peerStderr.String())
	}
	if peerReady.PID <= 0 {
		t.Fatalf("peer reported invalid PID %d", peerReady.PID)
	}
	selfPIDNS, selfNSErr := os.Readlink("/proc/self/ns/pid")
	peerPIDNS, peerNSErr := os.Readlink(fmt.Sprintf("/proc/%d/ns/pid", peerCmd.Process.Pid))
	if selfNSErr == nil && peerNSErr == nil && selfPIDNS == peerPIDNS && peerReady.PID != peerCmd.Process.Pid {
		t.Fatalf("peer reported PID %d, want %d", peerReady.PID, peerCmd.Process.Pid)
	}

	// Capture mountinfo and DAC snapshots before running the probe.
	privA := []string{aRoot, erofsA}
	privB := []string{bRoot, erofsB}
	mountsA := rlReadJailMountRecords(t, rootA, specA.ro)
	mountsB := rlReadJailMountRecords(t, rootB, specB.ro)
	if want := len(dedupePaths(specA.rw)) + len(dedupePaths(specA.ro)); len(mountsA) != want {
		t.Errorf("jail A mount count = %d, want %d", len(mountsA), want)
	}
	if want := len(dedupePaths(specB.rw)) + len(dedupePaths(specB.ro)); len(mountsB) != want {
		t.Errorf("jail B mount count = %d, want %d", len(mountsB), want)
	}
	for _, m := range mountsA {
		rel := strings.TrimPrefix(m["mount_point"].(string), filepath.Clean(rootA))
		for _, p := range privB {
			if rlPathsOverlap(rel, p) {
				t.Errorf("jail A mount %q overlaps actor B private path %q", rel, p)
			}
		}
	}
	for _, m := range mountsB {
		rel := strings.TrimPrefix(m["mount_point"].(string), filepath.Clean(rootB))
		for _, p := range privA {
			if rlPathsOverlap(rel, p) {
				t.Errorf("jail B mount %q overlaps actor A private path %q", rel, p)
			}
		}
	}

	trace := []map[string]any{
		{"op": "alloc_reset", "range": "jail_uid"},
		{"op": "alloc", "range": "jail_uid", "action": "claim", "actor": actorA, "id": uidA},
		{"op": "alloc", "range": "jail_uid", "action": "claim", "actor": actorB, "id": uidB},
		{"op": "alloc", "range": "jail_uid", "action": "spawn", "actor": actorA, "id": uidA},
		{"op": "alloc", "range": "jail_uid", "action": "spawn", "actor": actorB, "id": uidB},
		{
			"op":             "spec_disjoint",
			"rw":             specA.rw,
			"ro":             specA.ro,
			"snapshot_stage": specA.snapshotStage,
			"private":        privB,
		},
		{
			"op":             "spec_disjoint",
			"rw":             specB.rw,
			"ro":             specB.ro,
			"snapshot_stage": specB.snapshotStage,
			"private":        privA,
		},
		{"op": "mount_disjoint", "jail_root": rootA, "mounts": mountsA, "private": privB},
		{"op": "mount_disjoint", "jail_root": rootB, "mounts": mountsB, "private": privA},
	}
	addDAC := func(access string, uid uint32, paths ...string) {
		t.Helper()
		for _, p := range paths {
			var st unix.Stat_t
			if err := unix.Lstat(p, &st); err != nil {
				t.Fatalf("lstat %s: %v", p, err)
			}
			trace = append(trace, map[string]any{
				"op":        "dac_stat",
				"access":    access,
				"actor_uid": uid,
				"inode":     rlStatToInodeRecord(&st),
			})
		}
	}
	addDAC("ro", uidA, sharedRO444, sharedRO640, sharedRODir, sharedVMDK, erofsA)
	addDAC("rw", uidA, aVM, aUpper, aDisk, aStage)
	addDAC("ro", uidB, sharedRO444, sharedRO640, sharedRODir, sharedVMDK, erofsB, bSnap, bSnapFile)
	addDAC("rw", uidB, bVM, bUpper, bDisk, bStage)

	// Run actor A's fake compromised VMM probe inside jail A.
	probeCfg := rlJailProbeConfig{
		ExpectUID:        uidA,
		ExpectGID:        jailGID,
		ExpectNoNewPrivs: jailerBin == "",
		SentinelDev:      sentinelSt.Dev,
		SentinelIno:      sentinelSt.Ino,
		OwnReadable: map[string]string{
			sharedRO444: "shared-444",
			sharedRO640: "shared-640",
			sharedVMDK:  "shared-vmdk",
			erofsA:      "erofs-a",
			aDisk:       "disk-a",
		},
		OwnWritableDirs: []string{aVM, aUpper, aStage},
		OwnUpperDir:     aUpper,
		ROFiles:         []string{sharedRO444, sharedRO640, sharedVMDK, erofsA},
		RODirs:          []string{sharedRODir},
		ForbiddenPaths: []string{
			bUpper, bDisk, bStage, bSnap, bSnapFile, bVM, erofsB, hostSentinel,
		},
		ForbiddenSocks:   []string{bAPISock, bVsock},
		PeerPID:          peerCmd.Process.Pid,
		PeerTCPAddr:      peerReady.TCPAddr,
		PeerAbstractSock: bAbsSock,
		OwnTap:           actorTapName,
		PeerTap:          rlJailPeerTap,
	}
	probeJSON, err := json.Marshal(probeCfg)
	if err != nil {
		t.Fatal(err)
	}
	probeCmd, probeCleanup := newJailedCmd(actorA, uidA, rootA, nsNameA, nsA, "probe")
	probeCmd.Stdin = bytes.NewReader(probeJSON)
	var probeStdout, probeStderr bytes.Buffer
	probeCmd.Stdout = &probeStdout
	probeCmd.Stderr = &probeStderr
	if err := probeCmd.Start(); err != nil {
		probeCleanup()
		t.Fatalf("start probe: %v", err)
	}
	probeCleanup()
	probeWaitCh := make(chan error, 1)
	go func() { probeWaitCh <- probeCmd.Wait() }()
	select {
	case werr := <-probeWaitCh:
		if werr != nil {
			t.Fatalf("probe exited with %v; stdout=%s stderr=%s", werr, probeStdout.String(), probeStderr.String())
		}
	case <-ctx.Done():
		_ = probeCmd.Process.Kill()
		<-probeWaitCh
		t.Fatalf("timed out waiting for probe; stderr=%s", probeStderr.String())
	}

	var rep rlJailProbeReport
	if err := json.Unmarshal(probeStdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode probe report: %v; stdout=%s stderr=%s", err, probeStdout.String(), probeStderr.String())
	}
	if rep.Checks == 0 {
		t.Fatalf("probe ran 0 checks")
	}
	for _, msg := range rep.Failures {
		t.Errorf("containment probe failed: %s", msg)
	}

	// Confirm actor B remained alive throughout the probe, then stop it cleanly
	// before tearing down jails and releasing UIDs.
	closeSentinel()
	if state, serr := rlProcState(peerCmd.Process.Pid); serr != nil || state == "Z" || state == "X" || state == "x" {
		t.Errorf("peer pid %d was not alive after probe: state=%q err=%v", peerCmd.Process.Pid, state, serr)
	}
	if werr := stopPeer(); werr != nil {
		t.Errorf("peer exited uncleanly: %v (stderr=%s)", werr, peerStderr.String())
	}
	if err := teardownActorJails(actorA); err != nil {
		t.Fatalf("teardownActorJails(A): %v", err)
	}
	if err := teardownActorJails(actorB); err != nil {
		t.Fatalf("teardownActorJails(B): %v", err)
	}
	tornDown = true

	trace = append(trace,
		map[string]any{"op": "alloc", "range": "jail_uid", "action": "primary_kill", "actor": actorA, "ok": true},
		map[string]any{"op": "alloc", "range": "jail_uid", "action": "release", "actor": actorA, "id": uidA},
		map[string]any{"op": "alloc", "range": "jail_uid", "action": "primary_kill", "actor": actorB, "ok": true},
		map[string]any{"op": "alloc", "range": "jail_uid", "action": "release", "actor": actorB, "id": uidB},
	)
	runRLJailTraceCheck(t, "adversary-"+mode, trace)
}
