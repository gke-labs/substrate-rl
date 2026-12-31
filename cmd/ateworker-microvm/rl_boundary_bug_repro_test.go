//go:build linux && bug_repro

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

// FORK-ONLY(substrate-rl): failing reproducer for a confirmed resource-leak bug
// in cmd/ateworker-microvm.

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"testing"

	"go.ate.dev/substrate/cmd/ateworker-microvm/internal/kata"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/roottest"
)

// TestBugReproStageMergedRootfsLeaksVirtiofsdLogFD reproduces stageMergedRootfs
// opening virtiofsd.log without ever closing it, both when StartVirtiofsd fails
// and while the started child.Process remains referenced (even after Stop and
// GC).
func TestBugReproStageMergedRootfsLeaksVirtiofsdLogFD(t *testing.T) {
	roottest.Require(t, "creating /run/vc/vm/<id> requires root")

	t.Run("start_error", func(t *testing.T) {
		id := fmt.Sprintf("repro-vfsd-err-%d", os.Getpid())
		vmDir := kata.VMDir(id)
		if err := os.MkdirAll(vmDir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(vmDir) })

		prevGC := debug.SetGCPercent(-1)
		defer debug.SetGCPercent(prevGC)

		s := &AteWorkerService{}
		rr := resolvedRuntime{virtiofsd: filepath.Join(t.TempDir(), "does-not-exist")}
		dirs := &ateworkerpb.ActorDirs{RootDir: t.TempDir()}
		if _, err := s.stageMergedRootfs(context.Background(), rr, id, dirs, nil, nil, nil); err == nil {
			t.Fatal("expected error from missing virtiofsd binary")
		}
		logPath := virtiofsdLogPath(id)
		if _, err := os.Stat(logPath); err != nil {
			t.Fatalf("expected %s to exist before counting fds: %v", logPath, err)
		}
		if n := countOpenFDsForTarget(t, logPath); n > 0 {
			t.Fatalf("stageMergedRootfs leaked %d open fd(s) to %s on error", n, logPath)
		}
	})

	t.Run("after_stop_and_gc", func(t *testing.T) {
		id := fmt.Sprintf("repro-vfsd-ok-%d", os.Getpid())
		vmDir := kata.VMDir(id)
		if err := os.MkdirAll(vmDir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(vmDir) })

		// Re-exec this test binary in helper mode so no shell script is embedded.
		t.Setenv("ATE_TEST_FAKE_VIRTIOFSD_SOCK", kata.VirtiofsdSocketPath(id))
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}

		s := &AteWorkerService{}
		rr := resolvedRuntime{virtiofsd: exe}
		dirs := &ateworkerpb.ActorDirs{RootDir: t.TempDir()}
		proc, err := s.stageMergedRootfs(context.Background(), rr, id, dirs, nil, nil, nil)
		if err != nil {
			t.Fatalf("stageMergedRootfs: %v", err)
		}
		proc.Stop()
		runtime.GC()
		runtime.GC()

		logPath := virtiofsdLogPath(id)
		if _, err := os.Stat(logPath); err != nil {
			t.Fatalf("expected %s to exist before counting fds: %v", logPath, err)
		}
		n := countOpenFDsForTarget(t, logPath)
		runtime.KeepAlive(proc)
		if n > 0 {
			t.Fatalf("stageMergedRootfs retained %d open fd(s) to %s after Stop and GC", n, logPath)
		}
	})
}

func init() {
	sock := os.Getenv("ATE_TEST_FAKE_VIRTIOFSD_SOCK")
	if sock == "" {
		return
	}
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func countOpenFDsForTarget(t *testing.T, want string) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", e.Name()))
		if err == nil && target == want {
			count++
		}
	}
	return count
}
