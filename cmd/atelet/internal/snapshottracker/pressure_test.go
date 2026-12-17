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

package snapshottracker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.ate.dev/substrate/cmd/atelet/internal/ateletpath"
	"go.ate.dev/substrate/internal/nodepath"
	"go.ate.dev/substrate/internal/proto/ateletpb"
	clocktesting "k8s.io/utils/clock/testing"
)

type recordingStore struct {
	mu       sync.Mutex
	uploaded []string
	failUIDs map[string]bool
	blockCh  chan struct{}
	started  chan string
}

func (s *recordingStore) UploadLocalSnapshot(ctx context.Context, actorUID string, _ SnapshotRef) (bool, error) {
	if s.started != nil {
		select {
		case s.started <- actorUID:
		default:
		}
	}
	if s.blockCh != nil {
		select {
		case <-s.blockCh:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failUIDs[actorUID] {
		return false, errors.New("injected upload failure")
	}
	s.uploaded = append(s.uploaded, actorUID)
	return true, nil
}

func (s *recordingStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.uploaded)
}

func (s *recordingStore) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.uploaded)
}

func testRefFor(actorUID, uuid string, commitTime time.Time) SnapshotRef {
	return SnapshotRef{
		Snapshot: &ateletpb.Snapshot{
			SnapshotUuid: uuid,
			Generation:   1,
			Fidelity:     ateletpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
			Object:       &ateletpb.ObjectStorage{SnapshotUri: "gs://test-bucket/actors/" + actorUID + "/snapshots/" + uuid},
		},
		CommitTime: commitTime,
	}
}

func TestSpacePressureEvictsOldestParkedActorsWithLimit(t *testing.T) {
	useTempNodeDirs(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	clk := clocktesting.NewFakeClock(time.Unix(1_700_000_000, 0))
	block := make(chan struct{})
	started := make(chan string, 8)
	store := &recordingStore{blockCh: block, started: started}
	var usedPct atomic.Int64
	usedPct.Store(50) // Below 75% watermark initially.

	tr := New(ctx, store, clk,
		WithUploadDelay(30*time.Minute),
		WithDetachDelay(30*time.Minute),
		WithDetachWorkers(1), // limit = 4*1 = 4
		WithDetachHighWatermark(0.75),
		WithSpacePressureInterval(time.Hour),
		withSpaceUsageFunc(func() (float64, error) {
			return float64(usedPct.Load()) / 100.0, nil
		}),
	)
	tr.Start()
	defer func() {
		select {
		case <-block:
		default:
			close(block)
		}
		cancel()
		_ = tr.Wait(context.Background())
	}()

	// Park 5 actors at t=0, 10s, 20s, 30s, 40s and keep 1 actor active (Started).
	parked := []string{"actor-0", "actor-1", "actor-2", "actor-3", "actor-4"}
	for i, uid := range append(slices.Clone(parked), "actor-live") {
		if i > 0 {
			clk.Step(10 * time.Second)
		}
		if err := os.MkdirAll(filepath.Join(nodepath.ActorsDir, uid), 0o700); err != nil {
			t.Fatal(err)
		}
		tr.CommitLocal(uid, testRefFor(uid, "snap-"+uid, clk.Now()))
	}
	releaseLive, err := tr.BeginStart(ctx, "actor-live")
	if err != nil {
		t.Fatalf("BeginStart: %v", err)
	}
	releaseLive()

	// Below watermark: polling must not detach any actor early.
	tr.checkSpacePressure()
	if got := store.count(); got != 0 {
		t.Fatalf("below watermark uploaded %d actors, want 0", got)
	}

	// Cross watermark: should expedite at most limit=4 oldest actors (actor-0..3).
	usedPct.Store(85)
	tr.checkSpacePressure()

	// Wait until the single detach worker picks up the oldest actor (actor-0).
	select {
	case first := <-started:
		if first != "actor-0" {
			t.Fatalf("first detach started = %q, want oldest actor-0", first)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first detach to start")
	}

	// While actor-0 is in-flight and actor-1..3 are already due (4 == limit),
	// another poll must NOT expedite actor-4.
	if extra := tr.expediteOldestDetaches(4); extra != 0 {
		t.Fatalf("second expedite with 4 active/due detaches = %d, want 0", extra)
	}

	// Unblock uploads and wait for the 4 oldest actors to finish detaching.
	close(block)
	eventually(t, "4 oldest parked actors detached under space pressure", func() bool {
		for _, uid := range parked[:4] {
			if st := tr.State(uid); st.GetLatestLocal() != nil || st.GetLatestDurable() == nil {
				return false
			}
		}
		return true
	})

	wantOrder := []string{"actor-0", "actor-1", "actor-2", "actor-3"}
	if got := store.snapshot(); !slices.Equal(got, wantOrder) {
		t.Errorf("detach order = %v, want %v", got, wantOrder)
	}
	if st := tr.State("actor-4"); st.GetLatestLocal() == nil {
		t.Errorf("5th (newest) actor-4 was detached beyond batch limit=4")
	}
	if st := tr.State("actor-live"); st.GetLatestLocal() == nil {
		t.Errorf("active actor-live was detached under space pressure")
	}
}

func TestSpacePressureSkipsRetryBackoffActors(t *testing.T) {
	useTempNodeDirs(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	clk := clocktesting.NewFakeClock(time.Unix(1_700_000_000, 0))
	store := &recordingStore{
		failUIDs: map[string]bool{
			"backoff-0": true,
			"backoff-1": true,
			"backoff-2": true,
			"backoff-3": true,
		},
	}

	tr := New(ctx, store, clk,
		WithUploadDelay(30*time.Minute),
		WithDetachDelay(30*time.Minute),
		WithDetachWorkers(1), // limit = 4
		WithDetachHighWatermark(0.75),
		WithSpacePressureInterval(time.Hour),
		withSpaceUsageFunc(func() (float64, error) { return 0.90, nil }),
	)
	tr.Start()
	defer func() {
		cancel()
		_ = tr.Wait(context.Background())
	}()

	backoffUIDs := []string{"backoff-0", "backoff-1", "backoff-2", "backoff-3"}
	for i, uid := range append(slices.Clone(backoffUIDs), "healthy-4") {
		if i > 0 {
			clk.Step(10 * time.Second)
		}
		if err := os.MkdirAll(filepath.Join(nodepath.ActorsDir, uid), 0o700); err != nil {
			t.Fatal(err)
		}
		tr.CommitLocal(uid, testRefFor(uid, "snap-"+uid, clk.Now()))
	}

	// Put all 4 backoff actors into retry backoff (retryAt > now, well before
	// healthy-4's 30m DetachAt) by expediting them once while their uploads fail.
	if got := tr.expediteOldestDetaches(4); got != 4 {
		t.Fatalf("initial expedite = %d, want 4", got)
	}
	eventually(t, "4 backoff actors entered retry backoff", func() bool {
		now := clk.Now()
		for _, uid := range backoffUIDs {
			if !tr.locks.Lock(ctx, uid) {
				return false
			}
			a := tr.findLocked(uid)
			inBackoff := a != nil && a.op == nil && a.retryAt.After(now)
			tr.unlock(uid)
			if !inBackoff {
				return false
			}
		}
		return true
	})

	// Under space pressure, the 4 actors in retry backoff must be skipped rather
	// than starving healthy-4.
	if got := tr.expediteOldestDetaches(4); got != 1 {
		t.Fatalf("expedite while 4 actors in backoff = %d, want 1 (healthy-4)", got)
	}
	eventually(t, "healthy-4 detached despite 4 backoff actors", func() bool {
		st := tr.State("healthy-4")
		return st.GetLatestLocal() == nil && st.GetLatestDurable() != nil
	})
}

func TestSpacePressureSaveLockedFailureStillDetaches(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-only directory permissions are bypassed when running as root")
	}
	useTempNodeDirs(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	clk := clocktesting.NewFakeClock(time.Unix(1_700_000_000, 0))
	store := &recordingStore{}

	tr := New(ctx, store, clk,
		WithUploadDelay(30*time.Minute),
		WithDetachDelay(30*time.Minute),
		WithDetachWorkers(1),
		WithDetachHighWatermark(0.75),
		WithSpacePressureInterval(time.Hour),
		withSpaceUsageFunc(func() (float64, error) { return 0.95, nil }),
	)
	tr.Start()
	defer func() {
		cancel()
		_ = tr.Wait(context.Background())
	}()

	const uid = "actor-enospc"
	actorDir := ateletpath.ActorPath(uid)
	if err := os.MkdirAll(actorDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tr.CommitLocal(uid, testRefFor(uid, "snap-"+uid, clk.Now()))

	// Confirm the idle actor was dropped from t.actors to disk.
	tr.mu.Lock()
	_, inMem := tr.actors[uid]
	tr.mu.Unlock()
	if inMem {
		t.Fatalf("expected idle actor %q to be dropped from t.actors before space pressure", uid)
	}

	// Make actorDir read-only so saveLocked fails (as with ENOSPC on a full fs).
	if err := os.Chmod(actorDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(actorDir, 0o700) })

	// Space-pressure eviction must keep the modified actor in t.actors via
	// addLocked so the detach worker picks up DetachAt=now instead of reloading
	// the stale DetachAt from disk.
	tr.checkSpacePressure()

	eventually(t, "actor detached even when saveLocked failed", func() bool {
		st := tr.State(uid)
		return st.GetLatestLocal() == nil && st.GetLatestDurable() != nil
	})
}

func TestSpacePressureIgnoresMissingSnapshotsDir(t *testing.T) {
	useTempNodeDirs(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// Remove SnapshotsDir to simulate startup before the first actor runs.
	if err := os.RemoveAll(nodepath.SnapshotsDir); err != nil {
		t.Fatal(err)
	}
	clk := clocktesting.NewFakeClock(time.Unix(1_700_000_000, 0))
	store := &recordingStore{}
	tr := New(ctx, store, clk, WithDetachHighWatermark(0.75))

	// Should silently return without error or panic when SnapshotsDir does not exist.
	tr.checkSpacePressure()
	if got := store.count(); got != 0 {
		t.Fatalf("unexpected uploads = %d, want 0", got)
	}
}
