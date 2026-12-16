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
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.ate.dev/substrate/internal/nodepath"
	"go.ate.dev/substrate/internal/proto/ateletpb"
	clocktesting "k8s.io/utils/clock/testing"
)

type recordingStore struct {
	mu       sync.Mutex
	uploaded []string
}

func (s *recordingStore) UploadLocalSnapshot(_ context.Context, actorUID string, _ SnapshotRef) (bool, error) {
	s.mu.Lock()
	s.uploaded = append(s.uploaded, actorUID)
	s.mu.Unlock()
	return true, nil
}

func (s *recordingStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.uploaded)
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

func TestSpacePressureEvictsOldestParkedActors(t *testing.T) {
	useTempNodeDirs(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	clk := clocktesting.NewFakeClock(time.Unix(1_700_000_000, 0))
	store := &recordingStore{}
	var usedPct atomic.Int64
	usedPct.Store(50) // Below 75% watermark initially.

	tr := New(ctx, store, clk,
		WithUploadDelay(30*time.Minute),
		WithDetachDelay(30*time.Minute),
		WithDetachWorkers(1),
		WithDetachHighWatermark(0.75),
		WithSpacePressureInterval(time.Second),
		withSpaceUsageFunc(func() (float64, error) {
			return float64(usedPct.Load()) / 100.0, nil
		}),
	)
	tr.Start()
	defer func() {
		cancel()
		_ = tr.Wait(context.Background())
	}()

	// Park 3 actors at t=0, t=10s, t=20s and keep 1 actor active (Started).
	for i, uid := range []string{"actor-old", "actor-mid", "actor-new", "actor-live"} {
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

	// Below watermark: polling should not detach any actor early.
	tr.checkSpacePressure()
	if got := store.count(); got != 0 {
		t.Fatalf("below watermark uploaded %d actors, want 0", got)
	}

	// Cross watermark: parked actors should detach immediately (well before 30m),
	// while the live actor stays untouched.
	usedPct.Store(85)
	tr.checkSpacePressure()

	eventually(t, "3 parked actors detached under space pressure", func() bool {
		for _, uid := range []string{"actor-old", "actor-mid", "actor-new"} {
			if st := tr.State(uid); st.GetLatestLocal() != nil || st.GetLatestDurable() == nil {
				return false
			}
		}
		return true
	})

	if st := tr.State("actor-live"); st.GetLatestLocal() == nil {
		t.Errorf("active actor-live was detached under space pressure")
	}
}
