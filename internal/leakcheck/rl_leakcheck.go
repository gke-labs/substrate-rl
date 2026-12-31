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

// FORK-ONLY(substrate-rl): OS resource leak-delta helper for tests.

// Package leakcheck captures before-and-after snapshots of process and OS
// resources to detect leaks in tests.
//
// On Linux, a snapshot records open file descriptors, mounts, cgroup
// subdirectories under configured roots, network interfaces, named network
// namespaces under /run/netns, entries in watched directories, and direct
// child PIDs. On other platforms, only watched directory entries are recorded.
//
// Because file descriptors, mounts, and child PIDs are process-wide or
// namespace-wide, callers should not use leakcheck inside parallel tests.
package leakcheck

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Option configures what [Snapshot] and [Check] record.
type Option func(*config)

type config struct {
	mountPrefixes    []string
	cgroupRoots      []string
	watchDirs        []string
	filterNetNS      bool
	netNSPrefixes    []string
	filterNetIfaces  bool
	netIfacePrefixes []string
	fdsOnly          bool
}

// WithMountPrefix restricts mount tracking to mount points at or below prefix.
// Calling it more than once includes mounts matching any given prefix.
func WithMountPrefix(prefix string) Option {
	return func(c *config) {
		if prefix != "" {
			c.mountPrefixes = append(c.mountPrefixes, filepath.Clean(prefix))
		}
	}
}

// WithNetNSPrefixes restricts /run/netns tracking to names starting with any
// given non-empty prefix, so root tests do not report namespaces created by
// concurrently running test packages. Calling it with no prefixes disables
// /run/netns tracking.
func WithNetNSPrefixes(prefixes ...string) Option {
	return func(c *config) {
		c.filterNetNS = true
		for _, p := range prefixes {
			if p != "" {
				c.netNSPrefixes = append(c.netNSPrefixes, p)
			}
		}
	}
}

// WithNetIfacePrefixes restricts /sys/class/net tracking to interface names
// starting with any given non-empty prefix, so root tests do not report
// interfaces created by concurrently running test packages. Calling it with no
// prefixes disables /sys/class/net tracking.
func WithNetIfacePrefixes(prefixes ...string) Option {
	return func(c *config) {
		c.filterNetIfaces = true
		for _, p := range prefixes {
			if p != "" {
				c.netIfacePrefixes = append(c.netIfacePrefixes, p)
			}
		}
	}
}

// WithCgroupRoots adds cgroup directory trees whose subdirectories are tracked.
// Missing roots are treated as empty.
func WithCgroupRoots(roots ...string) Option {
	return func(c *config) {
		for _, r := range roots {
			if r != "" {
				c.cgroupRoots = append(c.cgroupRoots, filepath.Clean(r))
			}
		}
	}
}

// WithWatchDirs adds staging or jailer directories whose direct entries are
// tracked. Missing directories are treated as empty.
func WithWatchDirs(dirs ...string) Option {
	return func(c *config) {
		for _, d := range dirs {
			if d != "" {
				c.watchDirs = append(c.watchDirs, filepath.Clean(d))
			}
		}
	}
}

// WithFDsOnly skips mount, cgroup, network, netns, and child PID collection so
// tight loops such as fuzz targets only track open file descriptors and any
// directories added with [WithWatchDirs].
func WithFDsOnly() Option {
	return func(c *config) {
		c.fdsOnly = true
	}
}

// Mount identifies one entry from /proc/self/mountinfo.
type Mount struct {
	MountPoint string
	FSType     string
	Source     string
}

func (m Mount) String() string {
	return fmt.Sprintf("%s (fstype=%s source=%s)", m.MountPoint, m.FSType, m.Source)
}

// State holds one point-in-time snapshot of tracked resources.
type State struct {
	cfg        config
	fds        map[int]string
	mounts     map[Mount]int
	cgroups    map[string]struct{}
	netIfaces  map[string]struct{}
	netns      map[string]struct{}
	dirEntries map[string]struct{}
	children   map[int]struct{}
}

// Snapshot captures the current state of the configured resources.
func Snapshot(opts ...Option) (*State, error) {
	var cfg config
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return capture(cfg)
}

// Check takes a baseline snapshot and returns a function that calls
// [State.AssertNoLeaks] against a fresh snapshot with the same options.
func Check(tb testing.TB, opts ...Option) func() {
	tb.Helper()
	before, err := Snapshot(opts...)
	if err != nil {
		tb.Fatalf("leakcheck baseline snapshot: %v", err)
	}
	return func() {
		tb.Helper()
		before.AssertNoLeaks(tb)
	}
}

// AssertNoLeaks captures a fresh snapshot with the same options as s and fails
// tb if any new resource remains open or present.
func (s *State) AssertNoLeaks(tb testing.TB) {
	tb.Helper()
	after, err := capture(s.cfg)
	if err != nil {
		tb.Fatalf("leakcheck post snapshot: %v", err)
	}
	if leaks := s.Diff(after); len(leaks) > 0 {
		tb.Errorf("leaked OS resources:\n  %s", strings.Join(leaks, "\n  "))
	}
}

// Diff returns sorted human-readable descriptions of resources present in
// after that were absent (or, for file descriptors, pointed to a different
// target) in s.
func (s *State) Diff(after *State) []string {
	var leaks []string

	for _, fd := range slices.Sorted(maps.Keys(after.fds)) {
		target := after.fds[fd]
		if prev, ok := s.fds[fd]; !ok {
			leaks = append(leaks, fmt.Sprintf("fd %d -> %s", fd, target))
		} else if prev != target {
			leaks = append(leaks, fmt.Sprintf("fd %d -> %s (was %s)", fd, target, prev))
		}
	}

	var mountLeaks []string
	for m, count := range after.mounts {
		if extra := count - s.mounts[m]; extra > 0 {
			mountLeaks = append(mountLeaks, fmt.Sprintf("mount (+%d) %s", extra, m))
		}
	}
	slices.Sort(mountLeaks)
	leaks = append(leaks, mountLeaks...)

	leaks = appendSetDiff(leaks, "cgroup", s.cgroups, after.cgroups)
	leaks = appendSetDiff(leaks, "netif", s.netIfaces, after.netIfaces)
	leaks = appendSetDiff(leaks, "netns", s.netns, after.netns)
	leaks = appendSetDiff(leaks, "dir entry", s.dirEntries, after.dirEntries)

	for _, pid := range slices.Sorted(maps.Keys(after.children)) {
		if _, ok := s.children[pid]; !ok {
			leaks = append(leaks, fmt.Sprintf("child pid %d", pid))
		}
	}

	return leaks
}

func appendSetDiff(dst []string, label string, before, after map[string]struct{}) []string {
	for _, k := range slices.Sorted(maps.Keys(after)) {
		if _, ok := before[k]; !ok {
			dst = append(dst, fmt.Sprintf("%s %s", label, k))
		}
	}
	return dst
}

func readWatchDirs(dirs []string) (map[string]struct{}, error) {
	if len(dirs) == 0 {
		return nil, nil
	}
	out := make(map[string]struct{})
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading watched dir %q: %w", dir, err)
		}
		for _, e := range entries {
			out[filepath.Join(dir, e.Name())] = struct{}{}
		}
	}
	return out, nil
}
