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

// FORK-ONLY(substrate-rl): regression tests reproducing unfixed Firecracker worker bugs.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/containerd/ttrpc"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
	"go.ate.dev/substrate/internal/actorlog"
	"go.ate.dev/substrate/internal/leakcheck"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/resources"
	"go.ate.dev/substrate/internal/roottest"
	"go.ate.dev/substrate/internal/workerstats"
)

// TestBugReproPrepareJailLeaksMountsOnPartialError reproduces prepareJail
// leaving earlier bind mounts attached when a later entry fails (jail.go:294-327).
func TestBugReproPrepareJailLeaksMountsOnPartialError(t *testing.T) {
	roottest.Require(t, "bind-mounting jail directories requires root")
	useTempJailState(t, "000001ffffffffff")

	const (
		fcBin    = "/usr/bin/firecracker-rl-repro"
		actorUID = "rl-repro-partial-mount"
	)
	t.Cleanup(func() {
		_ = teardownActorJails(actorUID)
		_ = os.Remove(filepath.Join(jailBaseDir, filepath.Base(fcBin)))
	})

	rwDir := filepath.Join(t.TempDir(), "rw")
	missingRO := filepath.Join(t.TempDir(), "does-not-exist")
	prefix := jailDir(fcBin, actorUID)

	before, err := leakcheck.Snapshot(leakcheck.WithMountPrefix(prefix))
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareJail(fcBin, actorUID, jailUIDBase+43, jailSpec{
		rw: []string{rwDir},
		ro: []string{missingRO},
	}); err == nil {
		t.Fatal("expected prepareJail to fail on missing ro path")
	}
	after, err := leakcheck.Snapshot(leakcheck.WithMountPrefix(prefix))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range before.Diff(after) {
		if strings.HasPrefix(leak, "mount ") {
			t.Errorf("prepareJail leaked mount on partial error: %s", leak)
		}
	}
}

// TestBugReproNewJailLaunchEmptyStageAndDedupePaths reproduces:
//   - newJailLaunch treating empty stageDir as "/" prefix and dropping all
//     absolute drive paths from spec.ro (jail.go:250).
//   - dedupePaths sorting before filepath.Clean (jail.go:331-346).
func TestBugReproNewJailLaunchEmptyStageAndDedupePaths(t *testing.T) {
	t.Run("empty_stage_drops_ro_drives", func(t *testing.T) {
		useTempJailState(t, "000001ffffffffff")
		jl, err := newJailLaunch(
			"/bin/jailer", "actor-1", "", "", "/var/upper",
			"/assets/vmlinux", "/assets/rootfs", "",
			[]string{"/cache/img.erofs", "/cache/vmdk/disk.vmdk"},
		)
		if err != nil {
			t.Fatalf("newJailLaunch: %v", err)
		}
		if !slices.Contains(jl.spec.ro, "/cache/img.erofs") || !slices.Contains(jl.spec.ro, "/cache/vmdk") {
			t.Errorf("spec.ro = %v, missing /cache/img.erofs and /cache/vmdk", jl.spec.ro)
		}
	})

	t.Run("dedupe_paths_sorts_before_clean", func(t *testing.T) {
		got := dedupePaths([]string{"/a/b", "/a/z/.."})
		if !slices.Equal(got, []string{"/a"}) {
			t.Errorf("dedupePaths = %v, want [/a]", got)
		}
	})
}

// TestBugReproPreparePausedGuestAndFailedCheckpoint reproduces:
//   - MEMORY checkpoint skipping guest filesystem sync before Pause (issue #67,
//     checkpoint.go:172).
//   - ROOTFS checkpoint with nil guestAgent stopping SystemInfo before failing
//     the precondition check (checkpoint.go:161-175).
//   - Failed CheckpointWorkload after Pause leaving the VM paused (no Resume)
//     and leaving partial disk artifacts in checkpointDir (checkpoint.go:90-105).
func TestBugReproPreparePausedGuestAndFailedCheckpoint(t *testing.T) {
	const actorUID = "00000000-0000-4000-8000-000000000067"
	attr := resources.ActorAttribution{UID: actorUID, Ref: resources.ActorRef{Atespace: "ns", Name: "a1"}}

	t.Run("mem_no_sync_67", func(t *testing.T) {
		var agentCalls atomic.Int32
		record := func(context.Context, func(any) error) (any, error) {
			agentCalls.Add(1)
			return nil, errors.New("recorded")
		}
		vsock := startFakeRestoreAgentServer(t, map[string]ttrpc.Method{
			"CreateContainer": record,
			"StartContainer":  record,
			"ExecProcess":     record,
			"SignalProcess":   record,
			"DestroySandbox":  record,
		})
		ac, err := kata.DialAgent(context.Background(), vsock)
		if err != nil {
			t.Fatalf("DialAgent: %v", err)
		}
		t.Cleanup(func() { _ = ac.Close() })

		fsrv := startRLFakeFCServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))

		svc := NewService("pod-1", "firecracker", false, 4, nil, actorlog.NewActorLogger(io.Discard, false), "b1", nil)
		ra := &runningActor{apiSocket: fsrv.sockPath, guestAgent: ac, workloadIDs: []string{"w1"}}
		svc.actors[actorUID] = &hostedActor{
			attribution: attr,
			usage:       workerstats.NewActivation(time.Now(), false),
			vm:          ra,
		}

		var dPrep, dPause time.Duration
		_, _, _, err = svc.preparePausedGuest(context.Background(), &ateworkerpb.CheckpointWorkloadRequest{
			ActorUid: actorUID,
			Fidelity: ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
			Spec:     &ateworkerpb.WorkloadSpec{Containers: []*ateworkerpb.Container{{Name: "main"}}},
		}, attr, &dPrep, &dPause, time.Now())
		if err != nil {
			t.Fatalf("preparePausedGuest: %v", err)
		}
		if agentCalls.Load() == 0 {
			t.Error("MEMORY preparePausedGuest paused the VM without calling guest agent to sync filesystems (issue #67)")
		}
	})

	t.Run("rootfs_nil_guest_agent_stops_sysinfo_before_failing", func(t *testing.T) {
		fsrv := startRLFakeFCServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		svc := NewService("pod-1", "firecracker", false, 4, nil, actorlog.NewActorLogger(io.Discard, false), "b1", nil)
		stopCalls := 0
		ra := &runningActor{
			apiSocket:   fsrv.sockPath,
			stopSysInfo: func() { stopCalls++ },
		}
		svc.actors[actorUID] = &hostedActor{
			attribution: attr,
			usage:       workerstats.NewActivation(time.Now(), false),
			vm:          ra,
		}

		var dPrep, dPause time.Duration
		_, _, _, err := svc.preparePausedGuest(context.Background(), &ateworkerpb.CheckpointWorkloadRequest{
			ActorUid: actorUID,
			Fidelity: ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS,
			Spec:     &ateworkerpb.WorkloadSpec{Containers: []*ateworkerpb.Container{{Name: "main"}}},
		}, attr, &dPrep, &dPause, time.Now())
		if err == nil {
			t.Fatal("expected error when guestAgent is nil for ROOTFS checkpoint")
		}
		if stopCalls != 0 {
			t.Errorf("stopSystemInfo called %d time(s) before rejecting nil guestAgent, want 0", stopCalls)
		}
	})

	t.Run("failed_checkpoint_leaves_vm_paused_and_partial_disks", func(t *testing.T) {
		var (
			mu       sync.Mutex
			vmStates []string
		)
		fsrv := startRLFakeFCServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPatch && r.URL.Path == "/vm" {
				var body struct {
					State string `json:"state"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				vmStates = append(vmStates, body.State)
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if r.Method == http.MethodPut && r.URL.Path == "/snapshot/create" {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))

		dirs := makeTestActorDirs(t)
		upperPath := filepath.Join(t.TempDir(), upperImageFile)
		etcPath := filepath.Join(t.TempDir(), etcImageFile)
		for _, p := range []string{upperPath, etcPath} {
			if err := os.WriteFile(p, []byte("disk"), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		svc := NewService("pod-1", "firecracker", false, 4, nil, actorlog.NewActorLogger(io.Discard, false), "b1", newTestDiskStore(t))
		svc.actors[actorUID] = &hostedActor{
			attribution: attr,
			usage:       workerstats.NewActivation(time.Now(), false),
			vm: &runningActor{
				apiSocket: fsrv.sockPath,
				disks:     &actorDisks{upper: upperPath, etc: etcPath},
			},
		}

		_, err := svc.CheckpointWorkload(context.Background(), &ateworkerpb.CheckpointWorkloadRequest{
			Atespace:  "ns",
			ActorName: "a1",
			ActorUid:  actorUID,
			ActorDirs: dirs,
			Fidelity:  ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
			Spec:      &ateworkerpb.WorkloadSpec{Containers: []*ateworkerpb.Container{{Name: "main"}}},
		})
		if err == nil {
			t.Fatal("expected CheckpointWorkload error")
		}
		mu.Lock()
		gotStates := slices.Clone(vmStates)
		mu.Unlock()
		if !slices.Contains(gotStates, "Resumed") {
			t.Errorf("VM left paused after failed CheckpointWorkload; PATCH /vm states=%v", gotStates)
		}
		entries, err := os.ReadDir(dirs.CheckpointDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Errorf("failed CheckpointWorkload left partial files in checkpointDir: %v", names)
		}
	})
}

func countCachedUpperTemplates(t *testing.T, cacheDir string) int {
	t.Helper()
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), upperTemplatePrefix) && !strings.Contains(e.Name(), ".tmp-") {
			n++
		}
	}
	return n
}

// TestBugReproNewSparseExt4SizedExceedsCacheCap reproduces newSparseExt4Sized
// skipping evictExcessUpperTemplates on copy failure and when building the
// default upperBytes template (disks_limit_rl.go:82-87).
func TestBugReproNewSparseExt4SizedExceedsCacheCap(t *testing.T) {
	t.Run("failed_copy_skips_eviction", func(t *testing.T) {
		st := &diskStore{cacheDir: t.TempDir(), upperBytes: 256 << 20}
		badDst := filepath.Join(t.TempDir(), "missing-parent", "out.ext4")
		for i := range maxCachedUpperTemplates + 3 {
			sz := (16 + int64(i)) << 20
			if err := st.newSparseExt4Sized(context.Background(), badDst, sz); err == nil {
				t.Fatalf("expected copy failure for size %d", sz)
			}
		}
		if got := countCachedUpperTemplates(t, st.cacheDir); got > maxCachedUpperTemplates {
			t.Errorf("cached templates = %d, exceeds maxCachedUpperTemplates=%d", got, maxCachedUpperTemplates)
		}
	})

	t.Run("building_default_after_cap_leaves_33", func(t *testing.T) {
		st := &diskStore{cacheDir: t.TempDir(), upperBytes: 256 << 20}
		dst := filepath.Join(t.TempDir(), "out.ext4")
		for i := range maxCachedUpperTemplates {
			sz := (16 + int64(i)) << 20
			if err := st.newSparseExt4Sized(context.Background(), dst, sz); err != nil {
				t.Fatalf("newSparseExt4Sized(%d): %v", sz, err)
			}
		}
		if err := st.newSparseExt4Sized(context.Background(), dst, st.upperBytes); err != nil {
			t.Fatalf("newSparseExt4Sized(default): %v", err)
		}
		if got := countCachedUpperTemplates(t, st.cacheDir); got > maxCachedUpperTemplates {
			t.Errorf("cached templates = %d, exceeds maxCachedUpperTemplates=%d", got, maxCachedUpperTemplates)
		}
	})
}
