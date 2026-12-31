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

// FORK-ONLY(substrate-rl): unit tests for internal/leakcheck.

package leakcheck

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const leakcheckChildFlag = "--leakcheck-wait-stdin"

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == leakcheckChildFlag {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func hasLeakContaining(leaks []string, sub string) bool {
	return slices.ContainsFunc(leaks, func(s string) bool { return strings.Contains(s, sub) })
}

func TestCheckCleanAndIgnoresSelfFD(t *testing.T) {
	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	missingCgroup := filepath.Join(t.TempDir(), "no-cgroup")
	before, err := Snapshot(
		WithWatchDirs(missingDir),
		WithCgroupRoots(missingCgroup),
		WithMountPrefix(missingDir),
	)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	selfFDPath := fmt.Sprintf("/proc/%d/fd", os.Getpid())
	for fd, target := range before.fds {
		if target == selfFDPath {
			t.Errorf("snapshot recorded its own /proc/self/fd descriptor %d -> %s", fd, target)
		}
	}
	before.AssertNoLeaks(t)

	done := Check(t, WithFDsOnly(), WithWatchDirs(missingDir))
	done()
}

func TestDetectsLeakedFDAndClearsAfterClose(t *testing.T) {
	p := filepath.Join(t.TempDir(), "held.txt")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := Snapshot(WithFDsOnly())
	if err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	fd := int(f.Fd())
	during, err := Snapshot(WithFDsOnly())
	if err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	leaks := before.Diff(during)
	if !hasLeakContaining(leaks, fmt.Sprintf("fd %d -> %s", fd, p)) {
		_ = f.Close()
		t.Fatalf("expected leaked fd %d -> %s in %v", fd, p, leaks)
	}

	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	before.AssertNoLeaks(t)
}

func TestDetectsLeakedWatchDirEntryAndCgroupSubdir(t *testing.T) {
	watchDir := t.TempDir()
	cgRoot := t.TempDir()
	opts := []Option{WithWatchDirs(watchDir), WithCgroupRoots(cgRoot)}
	before, err := Snapshot(opts...)
	if err != nil {
		t.Fatal(err)
	}

	tmpFile := filepath.Join(watchDir, "leftover.tmp")
	if err := os.WriteFile(tmpFile, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	cgLeaf := filepath.Join(cgRoot, "actor-1", "leaf")
	if err := os.MkdirAll(cgLeaf, 0o755); err != nil {
		t.Fatal(err)
	}

	during, err := Snapshot(opts...)
	if err != nil {
		t.Fatal(err)
	}
	leaks := before.Diff(during)
	if !hasLeakContaining(leaks, "dir entry "+tmpFile) {
		t.Errorf("expected leaked dir entry %s in %v", tmpFile, leaks)
	}
	if !hasLeakContaining(leaks, "cgroup "+cgLeaf) {
		t.Errorf("expected leaked cgroup %s in %v", cgLeaf, leaks)
	}

	if err := os.Remove(tmpFile); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(cgRoot, "actor-1")); err != nil {
		t.Fatal(err)
	}
	before.AssertNoLeaks(t)
}

func TestDetectsLeakedChildProcessAndClearsAfterWait(t *testing.T) {
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	before, err := Snapshot()
	if err != nil {
		t.Fatal(err)
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(selfExe, leakcheckChildFlag)
	cmd.Stdin = r
	if err := cmd.Start(); err != nil {
		_ = r.Close()
		_ = w.Close()
		t.Fatal(err)
	}
	_ = r.Close()
	pid := cmd.Process.Pid

	during, err := Snapshot()
	if err != nil {
		_ = w.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	leaks := before.Diff(during)
	if !hasLeakContaining(leaks, fmt.Sprintf("child pid %d", pid)) {
		t.Errorf("expected leaked child pid %d in %v", pid, leaks)
	}

	if err := w.Close(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child wait: %v", err)
	}
	before.AssertNoLeaks(t)
}

func TestParseMountInfoAndDiff(t *testing.T) {
	longOpt := strings.Repeat("a", 80*1024)
	baseRaw := strings.Join([]string{
		"10 1 8:1 / / rw - ext4 /dev/sda1 rw",
		"11 10 0:2 / /var/lib/ate/jailer/a rw - tmpfs tmpfs rw",
	}, "\n") + "\n"
	afterRaw := strings.Join([]string{
		"10 1 8:1 / / rw - ext4 /dev/sda1 rw",
		"11 10 0:2 / /var/lib/ate/jailer/a rw - tmpfs tmpfs rw",
		"12 11 0:2 / /var/lib/ate/jailer/a rw - tmpfs tmpfs rw",
		"13 10 0:3 / /var/lib/ate/jailer/with\\040space ro - overlay overlay rw,lowerdir=" + longOpt,
		"14 10 0:4 / /var/lib/ate/jailer-other/x rw - tmpfs tmpfs rw",
	}, "\n")

	prefixes := []string{"/var/lib/ate/jailer"}
	baseMounts, err := parseMountInfo(strings.NewReader(baseRaw), prefixes)
	if err != nil {
		t.Fatal(err)
	}
	afterMounts, err := parseMountInfo(strings.NewReader(afterRaw), prefixes)
	if err != nil {
		t.Fatal(err)
	}

	before := &State{
		fds:       map[int]string{7: "/a"},
		mounts:    baseMounts,
		netIfaces: map[string]struct{}{"lo": {}},
		netns:     map[string]struct{}{},
	}
	after := &State{
		fds:       map[int]string{7: "/b"},
		mounts:    afterMounts,
		netIfaces: map[string]struct{}{"lo": {}, "tap0_kata": {}},
		netns:     map[string]struct{}{"actor-1": {}},
	}
	leaks := before.Diff(after)
	for _, want := range []string{
		"fd 7 -> /b (was /a)",
		"mount (+1) /var/lib/ate/jailer/a (fstype=tmpfs source=tmpfs)",
		"mount (+1) /var/lib/ate/jailer/with space (fstype=overlay source=overlay)",
		"netif tap0_kata",
		"netns actor-1",
	} {
		if !slices.Contains(leaks, want) {
			t.Errorf("missing expected leak %q in %v", want, leaks)
		}
	}
	if hasLeakContaining(leaks, "jailer-other") {
		t.Errorf("prefix filter matched sibling directory: %v", leaks)
	}
}

func TestReadChildPIDsBothPaths(t *testing.T) {
	t.Run("task_children_file", func(t *testing.T) {
		proc := t.TempDir()
		task1 := filepath.Join(proc, "self", "task", "100")
		task2 := filepath.Join(proc, "self", "task", "101")
		for _, d := range []string{task1, task2} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(task1, "children"), []byte("201 202\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(task2, "children"), []byte("203"), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := readChildPIDs(proc, 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 3 {
			t.Fatalf("got %v, want {201, 202, 203}", got)
		}
	})

	t.Run("stat_fallback_with_parens_in_comm", func(t *testing.T) {
		proc := t.TempDir()
		if err := os.MkdirAll(filepath.Join(proc, "self", "task", "100"), 0o755); err != nil {
			t.Fatal(err)
		}
		for pid, stat := range map[string]string{
			"100": "100 (self) S 1 100\n",
			"301": "301 (weird ) name (2)) S 100 100\n",
			"302": "302 (other) S 999 999\n",
		} {
			d := filepath.Join(proc, pid)
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(d, "stat"), []byte(stat), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := readChildPIDs(proc, 100)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := got[301]; !ok || len(got) != 1 {
			t.Fatalf("got %v, want {301}", got)
		}
	})
}

func TestReadOptionalDirNamesFilter(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"rl-a-1", "rl-b-2", "other-pkg"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	all, err := readOptionalDirNames(dir, false, nil)
	if err != nil || len(all) != 3 {
		t.Fatalf("unfiltered = (%v, %v), want 3 entries", all, err)
	}

	var cfg config
	WithNetNSPrefixes("rl-a-", "", "rl-b-")(&cfg)
	WithNetIfacePrefixes()(&cfg)

	filtered, err := readOptionalDirNames(dir, cfg.filterNetNS, cfg.netNSPrefixes)
	if err != nil {
		t.Fatalf("filtered: %v", err)
	}
	if _, ok := filtered["other-pkg"]; ok || len(filtered) != 2 {
		t.Fatalf("filtered = %v, want {rl-a-1, rl-b-2}", filtered)
	}

	disabled, err := readOptionalDirNames(dir, cfg.filterNetIfaces, cfg.netIfacePrefixes)
	if err != nil || len(disabled) != 0 {
		t.Fatalf("disabled = (%v, %v), want empty", disabled, err)
	}
}
