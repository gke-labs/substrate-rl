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
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"go.ate.dev/substrate/internal/nodepath"
)

type sandboxMount struct {
	mp  string
	dir string
}

// CleanupSandboxDirs detaches leftover mounts and removes the per-actor VM dir.
func CleanupSandboxDirs(ctx context.Context, id string) {
	dirs := []string{filepath.Join(vcVMDir, id)}
	cleanupSandboxDirs(ctx, dirs)
}

// KillOrphanedSandboxProcesses sweeps /proc for Firecracker processes belonging
// to actor id. Used only as a fallback when cgroup.kill is unavailable or fails.
func KillOrphanedSandboxProcesses(ctx context.Context, id string) {
	killOrphanedSandboxProcesses(ctx, id)
}

// CleanupOrphanedSandboxes runs once at worker startup to kill any Firecracker
// processes and clean up leftover VM directories from a previous crashed worker.
func CleanupOrphanedSandboxes(ctx context.Context) {
	entries, err := os.ReadDir(vcVMDir)
	if err != nil {
		return
	}
	var ids []string
	var dirs []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		ids = append(ids, e.Name())
		dirs = append(dirs, filepath.Join(vcVMDir, e.Name()))
	}
	if len(ids) == 0 {
		return
	}
	killOrphanedSandboxProcessesBatch(ctx, ids)
	cleanupSandboxDirs(ctx, dirs)
}

func cleanupSandboxDirs(ctx context.Context, dirs []string) {
	var existing []string
	for _, d := range dirs {
		if _, err := os.Stat(d); err == nil {
			existing = append(existing, d)
		}
	}
	if len(existing) == 0 {
		return
	}
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		slog.WarnContext(ctx, "Cannot read mountinfo; leaving sandbox dirs in place", slog.Any("err", err))
		return
	}
	removable := detachSandboxMounts(ctx, existing, parseSandboxMounts(string(b), existing))
	for _, d := range existing {
		if !removable[d] {
			slog.WarnContext(ctx, "Leaving sandbox dir in place: mounts under it were not all detached", slog.String("dir", d))
			continue
		}
		if err := os.RemoveAll(d); err != nil {
			slog.WarnContext(ctx, "Failed to remove leftover sandbox dir", slog.String("dir", d), slog.Any("err", err))
		}
	}
}

func parseSandboxMounts(mountinfo string, dirs []string) []sandboxMount {
	var mounts []sandboxMount
	for _, line := range strings.Split(mountinfo, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		mp := fields[4]
		if dir, ok := matchingSandboxDir(mp, dirs); ok {
			mounts = append(mounts, sandboxMount{mp: mp, dir: dir})
		}
	}
	sort.Slice(mounts, func(i, j int) bool { return len(mounts[i].mp) > len(mounts[j].mp) })
	return mounts
}

func matchingSandboxDir(mp string, dirs []string) (string, bool) {
	for _, d := range dirs {
		if mp == d || strings.HasPrefix(mp, d+"/") {
			return d, true
		}
	}
	return "", false
}

func detachSandboxMounts(ctx context.Context, dirs []string, mounts []sandboxMount) map[string]bool {
	removable := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		removable[d] = true
	}
	for _, m := range mounts {
		if err := unix.Unmount(m.mp, unix.MNT_DETACH); err != nil {
			slog.WarnContext(ctx, "Failed to unmount leftover sandbox mount", slog.String("mount", m.mp), slog.Any("err", err))
			removable[m.dir] = false
		}
	}
	return removable
}

func killOrphanedSandboxProcesses(ctx context.Context, id string) {
	killOrphanedSandboxProcessesBatch(ctx, []string{id})
}

func killOrphanedSandboxProcessesBatch(ctx context.Context, ids []string) {
	if len(ids) == 0 {
		return
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	self := os.Getpid()
	for _, e := range entries {
		pid, perr := strconv.Atoi(e.Name())
		if perr != nil || pid == self {
			continue
		}
		killIfAnySandboxProcess(ctx, ids, pid, e.Name())
	}
}

func killIfAnySandboxProcess(ctx context.Context, ids []string, pid int, procEntry string) {
	cmdline, err := os.ReadFile(filepath.Join("/proc", procEntry, "cmdline"))
	if err != nil {
		return
	}
	cmdStr := string(cmdline)
	var matchedIDs []string
	for _, id := range ids {
		if strings.Contains(cmdStr, id) {
			matchedIDs = append(matchedIDs, id)
		}
	}
	if len(matchedIDs) == 0 {
		return
	}
	exe, _ := os.Readlink(filepath.Join("/proc", procEntry, "exe"))
	matched := false
	for _, id := range matchedIDs {
		if isSandboxProcess(id, cmdStr, exe) {
			matched = true
			break
		}
	}
	if !matched {
		return
	}
	if err := unix.Kill(pid, unix.SIGKILL); err != nil {
		slog.WarnContext(ctx, "Failed to kill orphaned sandbox process",
			slog.Int("pid", pid), slog.String("exe", exe), slog.Any("err", err))
	}
}

func isSandboxProcess(id, cmdline, exe string) bool {
	if !strings.Contains(cmdline, id) {
		return false
	}
	if strings.HasPrefix(exe, nodepath.ActorsDir+"/") {
		return strings.HasPrefix(exe, nodepath.ActorSandboxAssetsDir(id)+"/")
	}
	argv0 := strings.SplitN(cmdline, "\x00", 2)[0]
	return strings.Contains(argv0, "firecracker")
}
