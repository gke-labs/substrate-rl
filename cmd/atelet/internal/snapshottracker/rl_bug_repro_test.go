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

//go:build bug_repro

// FORK-ONLY(substrate-rl): deterministic reproductions of snapshottracker bugs.

package snapshottracker

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"k8s.io/utils/clock"

	"go.ate.dev/substrate/cmd/atelet/internal/ateletpath"
	"go.ate.dev/substrate/internal/proto/ateletpb"
	"go.ate.dev/substrate/internal/resources"
)

// TestBugRepro_CheckSpacePressureEvictsOnNaN shows that checkSpacePressure uses
// `detachHighWatermark <= 0` and `ratio < detachHighWatermark` (pressure.go:79,
// 93), both of which evaluate to false for NaN and trigger early eviction.
// Note: cmd/atelet/main.go:685 rejects NaN flags and fsUsedRatio guards zero
// blocks, so this is currently reachable only via the package options/hooks.
func TestBugRepro_CheckSpacePressureEvictsOnNaN(t *testing.T) {
	for _, tc := range []struct {
		name  string
		wm    float64
		ratio float64
	}{
		{name: "nan_usage_ratio", wm: 0.8, ratio: math.NaN()},
		{name: "nan_watermark", wm: math.NaN(), ratio: 0.1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				useTempNodeDirs(t)
				store := &recordingStore{}
				ctx, cancel := context.WithCancel(context.Background())
				tr := New(ctx, store, clock.RealClock{},
					WithUploadDelay(30*time.Minute),
					WithDetachDelay(30*time.Minute),
					WithDetachWorkers(1),
					WithDetachHighWatermark(tc.wm),
					WithSpacePressureInterval(time.Hour),
					withSpaceUsageFunc(func() (float64, error) { return tc.ratio, nil }),
				)
				tr.Start()
				t.Cleanup(func() {
					cancel()
					_ = tr.Wait(context.Background())
				})

				const uid = "actor-0"
				if err := os.MkdirAll(ateletpath.ActorPath(uid), 0o700); err != nil {
					t.Fatal(err)
				}
				tr.CommitLocal(uid, testRefFor(uid, "snap-0", time.Now()))

				tr.checkSpacePressure()
				synctest.Wait()

				if got := store.count(); got != 0 {
					t.Fatalf("checkSpacePressure(wm=%v, ratio=%v) evicted %d actors, want 0", tc.wm, tc.ratio, got)
				}
			})
		})
	}
}

// TestBugRepro_ExpediteOldestDetachesEvictsRecheckpointedActor shows that pass
// 2 of expediteOldestDetaches does not check a.DetachAt.Equal(c.due)
// (pressure.go:180-187). An actor that resumes and checkpoints again between
// pass 1 and pass 2 is still expedited even though it is now the newest actor.
func TestBugRepro_ExpediteOldestDetachesEvictsRecheckpointedActor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		useTempNodeDirs(t)
		store := &recordingStore{}
		ctx, cancel := context.WithCancel(context.Background())
		tr := New(ctx, store, clock.RealClock{},
			WithUploadDelay(30*time.Minute),
			WithDetachDelay(30*time.Minute),
			WithDetachWorkers(1),
		)
		t.Cleanup(func() {
			cancel()
			_ = tr.Wait(context.Background())
		})

		for _, uid := range []string{"actor-0", "actor-1"} {
			if err := os.MkdirAll(ateletpath.ActorPath(uid), 0o700); err != nil {
				t.Fatal(err)
			}
			tr.CommitLocal(uid, testRefFor(uid, "s1-"+uid, time.Now()))
			time.Sleep(10 * time.Second)
		}

		// Hold actor-1's lock so pass 1 scans actor-0 (oldest) and pauses on actor-1.
		tr.lock("actor-1")
		done := make(chan int, 1)
		go func() {
			done <- tr.expediteOldestDetaches(1)
		}()
		synctest.Wait()

		// While pass 1 is paused, actor-0 resumes and checkpoints a newer snapshot.
		time.Sleep(time.Minute)
		endStart, err := tr.BeginStart(ctx, "actor-0")
		if err != nil {
			tr.unlock("actor-1")
			t.Fatal(err)
		}
		endStart()
		s2 := makePropRef("actor-0", 2, 2, true, time.Now())
		tr.CommitLocal("actor-0", s2)
		wantDue := time.Now().Add(30 * time.Minute)

		tr.unlock("actor-1")
		<-done

		tr.lock("actor-0")
		gotDue := tr.findLocked("actor-0").DetachAt
		tr.unlock("actor-0")
		if !gotDue.Equal(wantDue) {
			t.Fatalf("newest re-checkpointed actor-0 was expedited: DetachAt=%v, want %v", gotDue, wantDue)
		}
	})
}

type countingReporter struct {
	calls atomic.Int32
}

func (r *countingReporter) ReportActorSnapshotState(context.Context, string, resources.ActorRef, *ateletpb.ActorSnapshotState) error {
	r.calls.Add(1)
	return nil
}

// TestBugRepro_DetachSaveFailureLosesOrResurrectsState shows two consequences
// of ignoring snapshot-state.json write/remove errors during detach:
//  1. finishReportDueLocked sets a.unsaved = false and drops the entry even
//     when removeDetachedActorState fails (report.go:339-346, state.go:91-99),
//     resurrecting stale LatestLocal/nil LatestDurable from disk without a
//     restart.
//  2. finishDetach deletes the local snapshot even when updateOp failed to save
//     LatestDurable (detach.go:146-170); on restart with WithBootCheck,
//     prunePreRebootLocalLocked drops LatestLocal without recording
//     LatestDurable or sending a report (background.go:228-233).
func TestBugRepro_DetachSaveFailureLosesOrResurrectsState(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-only directory permissions are bypassed when running as root")
	}

	t.Run("report_ack_remove_failure_resurrects_stale_state", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			useTempNodeDirs(t)
			const uid = "actor-0"
			actorDir := ateletpath.ActorPath(uid)
			if err := os.MkdirAll(actorDir, 0o700); err != nil {
				t.Fatal(err)
			}
			snapDir := ateletpath.LocalSnapshotDir(uid, "snap-1")
			if err := os.MkdirAll(snapDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(snapDir, "state.img"), []byte("data"), 0o600); err != nil {
				t.Fatal(err)
			}

			rep := &countingReporter{}
			ctx, cancel := context.WithCancel(context.Background())
			tr := New(ctx, &recordingStore{}, clock.RealClock{},
				WithUploadDelay(30*time.Minute),
				WithDetachDelay(30*time.Minute),
				WithReporter(rep),
			)
			tr.Start()
			t.Cleanup(func() {
				cancel()
				_ = tr.Wait(context.Background())
			})

			tr.CommitLocal(uid, testRefFor(uid, "snap-1", time.Now()))
			if err := os.Chmod(actorDir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(actorDir, 0o700) })

			if _, err := tr.Detach(ctx, uid); err != nil {
				t.Fatalf("Detach: %v", err)
			}
			synctest.Wait()

			st := tr.State(uid)
			if st.GetLatestLocal() != nil || localSnapExists(uid, "snap-1") {
				t.Fatalf("detached actor resurrected stale state after report ack: latestLocal=%q latestDurable=%q localExists=%v reports=%d",
					uuidOf(st.GetLatestLocal()), uuidOf(st.GetLatestDurable()), localSnapExists(uid, "snap-1"), rep.calls.Load())
			}
		})
	})

	t.Run("restart_with_boot_check_loses_durable_and_report", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			useTempNodeDirs(t)
			const uid = "actor-0"
			actorDir := ateletpath.ActorPath(uid)
			if err := os.MkdirAll(actorDir, 0o700); err != nil {
				t.Fatal(err)
			}
			snapDir := ateletpath.LocalSnapshotDir(uid, "snap-1")
			if err := os.MkdirAll(snapDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(snapDir, "state.img"), []byte("data"), 0o600); err != nil {
				t.Fatal(err)
			}

			store := &recordingStore{}
			ctx1, cancel1 := context.WithCancel(context.Background())
			tr1 := New(ctx1, store, clock.RealClock{},
				WithBootCheck(localSnapExists),
				WithUploadDelay(30*time.Minute),
				WithDetachDelay(30*time.Minute),
			)
			tr1.Start()
			t.Cleanup(func() {
				cancel1()
				_ = tr1.Wait(context.Background())
			})
			tr1.CommitLocal(uid, testRefFor(uid, "snap-1", time.Now()))

			if err := os.Chmod(actorDir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(actorDir, 0o700) })
			_, _ = tr1.Detach(ctx1, uid)
			cancel1()
			_ = tr1.Wait(context.Background())

			// Filesystem recovers and atelet restarts with WithBootCheck.
			if err := os.Chmod(actorDir, 0o700); err != nil {
				t.Fatal(err)
			}
			rep := &countingReporter{}
			ctx2, cancel2 := context.WithCancel(context.Background())
			tr2 := New(ctx2, store, clock.RealClock{},
				WithBootCheck(localSnapExists),
				WithUploadDelay(30*time.Minute),
				WithDetachDelay(30*time.Minute),
				WithReporter(rep),
			)
			tr2.reporting.startupJitter = 0
			tr2.Start()
			t.Cleanup(func() {
				cancel2()
				_ = tr2.Wait(context.Background())
			})
			synctest.Wait()

			if !localSnapExists(uid, "snap-1") && rep.calls.Load() == 0 && tr2.State(uid).GetLatestDurable() == nil {
				t.Fatalf("local snapshot deleted after upload (uploads=%d), yet restart lost LatestDurable and sent %d reports",
					store.count(), rep.calls.Load())
			}
		})
	})
}

// TestBugRepro_UploadTimeoutAdditionOverflow shows that uploadTimeoutFor
// saturates the doubling shift (upload.go:120) but not the addition of
// uploadAllowance (upload.go:116), wrapping a near-MaxInt64 timeout negative.
func TestBugRepro_UploadTimeoutAdditionOverflow(t *testing.T) {
	useTempNodeDirs(t)
	const uid = "actor-0"
	snapDir := ateletpath.LocalSnapshotDir(uid, "snap-1")
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapDir, "state.img"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tr := New(ctx, &recordingStore{}, clock.RealClock{},
		WithUploadTimeout(time.Duration(math.MaxInt64)),
		WithUploadEstThroughput(1<<20),
	)
	got := tr.uploadTimeoutFor(ctx, uid, testRefFor(uid, "snap-1", time.Now()))
	if got <= 0 {
		t.Fatalf("uploadTimeoutFor overflowed to %v, want positive saturated duration", got)
	}
}
