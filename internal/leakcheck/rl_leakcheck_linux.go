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

// FORK-ONLY(substrate-rl): Linux implementation of OS resource leak snapshots.

package leakcheck

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

var warmNetpollOnce sync.Once

// warmNetpoll initializes the Go runtime's epoll and eventfd descriptors once
// before the first baseline snapshot, so the first pipe, socket, or subprocess
// in a test is not flagged as a leak while later leaked eventfds still are.
func warmNetpoll() {
	warmNetpollOnce.Do(func() {
		r, w, err := os.Pipe()
		if err == nil {
			_ = r.Close()
			_ = w.Close()
		}
	})
}

func capture(cfg config) (*State, error) {
	warmNetpoll()
	st := &State{cfg: cfg}

	var err error
	if st.fds, err = readOpenFDs(); err != nil {
		return nil, err
	}
	if st.dirEntries, err = readWatchDirs(cfg.watchDirs); err != nil {
		return nil, err
	}
	if cfg.fdsOnly {
		return st, nil
	}
	if st.mounts, err = readMounts(cfg.mountPrefixes); err != nil {
		return nil, err
	}
	if st.cgroups, err = readCgroupSubdirs(cfg.cgroupRoots); err != nil {
		return nil, err
	}
	if st.netIfaces, err = readOptionalDirNames("/sys/class/net", cfg.filterNetIfaces, cfg.netIfacePrefixes); err != nil {
		return nil, err
	}
	if st.netns, err = readOptionalDirNames("/run/netns", cfg.filterNetNS, cfg.netNSPrefixes); err != nil {
		return nil, err
	}
	if st.children, err = readChildPIDs("/proc", os.Getpid()); err != nil {
		return nil, err
	}
	return st, nil
}

func readOpenFDs() (map[int]string, error) {
	const fdDir = "/proc/self/fd"
	d, err := os.Open(fdDir)
	if err != nil {
		return nil, fmt.Errorf("opening %q: %w", fdDir, err)
	}
	defer d.Close()

	selfFD := int(d.Fd())
	names, err := d.Readdirnames(-1)
	if err != nil {
		return nil, fmt.Errorf("reading %q: %w", fdDir, err)
	}
	out := make(map[int]string, len(names))
	for _, name := range names {
		fd, err := strconv.Atoi(name)
		if err != nil || fd == selfFD {
			continue
		}
		target, err := os.Readlink(filepath.Join(fdDir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("readlink fd %d: %w", fd, err)
		}
		out[fd] = target
	}
	return out, nil
}

func readMounts(prefixes []string) (map[Mount]int, error) {
	const path = "/proc/self/mountinfo"
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("opening %q: %w", path, err)
	}
	defer f.Close()
	return parseMountInfo(f, prefixes)
}

func parseMountInfo(r io.Reader, prefixes []string) (map[Mount]int, error) {
	br := bufio.NewReader(r)
	out := make(map[Mount]int)
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			if m, ok := parseMountInfoLine(strings.TrimSuffix(line, "\n")); ok && matchesMountPrefix(m.MountPoint, prefixes) {
				out[m]++
			}
		}
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("reading mountinfo: %w", err)
		}
	}
}

func parseMountInfoLine(line string) (Mount, bool) {
	preStr, postStr, ok := strings.Cut(line, " - ")
	if !ok {
		return Mount{}, false
	}
	pre := strings.Fields(preStr)
	post := strings.Fields(postStr)
	if len(pre) < 5 || len(post) < 2 {
		return Mount{}, false
	}
	return Mount{
		MountPoint: unescapeMountField(pre[4]),
		FSType:     post[0],
		Source:     unescapeMountField(post[1]),
	}, true
}

func matchesMountPrefix(mp string, prefixes []string) bool {
	if len(prefixes) == 0 {
		return true
	}
	for _, p := range prefixes {
		if p == "/" || mp == p || strings.HasPrefix(mp, p+"/") {
			return true
		}
	}
	return false
}

func unescapeMountField(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func readCgroupSubdirs(roots []string) (map[string]struct{}, error) {
	if len(roots) == 0 {
		return nil, nil
	}
	out := make(map[string]struct{})
	for _, root := range roots {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				if errors.Is(walkErr, fs.ErrNotExist) {
					return nil
				}
				return walkErr
			}
			if p != root && d.IsDir() {
				out[p] = struct{}{}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("walking cgroup root %q: %w", root, err)
		}
	}
	return out, nil
}

func readOptionalDirNames(dir string, filter bool, prefixes []string) (map[string]struct{}, error) {
	if filter && len(prefixes) == 0 {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %q: %w", dir, err)
	}
	out := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		name := e.Name()
		if filter && !hasAnyPrefix(name, prefixes) {
			continue
		}
		out[name] = struct{}{}
	}
	return out, nil
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// readChildPIDs reads /proc/self/task/*/children when the kernel enables
// CONFIG_PROC_CHILDREN, and falls back to scanning /proc/<pid>/stat for
// ppid == selfPID when that file is absent.
func readChildPIDs(procRoot string, selfPID int) (map[int]struct{}, error) {
	root, err := os.OpenRoot(procRoot)
	if err != nil {
		return nil, fmt.Errorf("opening %q: %w", procRoot, err)
	}
	defer root.Close()

	taskDir := filepath.Join(procRoot, "self", "task")
	tasks, err := os.ReadDir(taskDir)
	if err != nil {
		return nil, fmt.Errorf("reading %q: %w", taskDir, err)
	}
	out := make(map[int]struct{})
	sawChildrenFile := false
	for _, t := range tasks {
		data, err := root.ReadFile(filepath.Join("self", "task", t.Name(), "children"))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading children of task %s: %w", t.Name(), err)
		}
		sawChildrenFile = true
		for _, tok := range strings.Fields(string(data)) {
			if pid, err := strconv.Atoi(tok); err == nil {
				out[pid] = struct{}{}
			}
		}
	}
	if sawChildrenFile {
		return out, nil
	}
	return readChildPIDsFromStat(root, procRoot, selfPID)
}

func readChildPIDsFromStat(root *os.Root, procRoot string, selfPID int) (map[int]struct{}, error) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, fmt.Errorf("reading %q: %w", procRoot, err)
	}
	out := make(map[int]struct{})
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == selfPID {
			continue
		}
		data, err := root.ReadFile(filepath.Join(e.Name(), "stat"))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading stat of pid %d: %w", pid, err)
		}
		if ppid, ok := parseStatPPID(string(data)); ok && ppid == selfPID {
			out[pid] = struct{}{}
		}
	}
	return out, nil
}

// parseStatPPID extracts field 4 (ppid) from a /proc/<pid>/stat line, scanning
// past the last ')' because comm may contain spaces and parentheses.
func parseStatPPID(line string) (int, bool) {
	end := strings.LastIndexByte(line, ')')
	if end < 0 || end+1 >= len(line) {
		return 0, false
	}
	fields := strings.Fields(line[end+1:])
	if len(fields) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, false
	}
	return ppid, true
}
