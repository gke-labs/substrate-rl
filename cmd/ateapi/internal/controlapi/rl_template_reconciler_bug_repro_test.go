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

// FORK-ONLY(substrate-rl): reproductions for ActorTemplateReconciler backoff and failure-count bugs.

package controlapi

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/cmd/ateapi/internal/store"
	"go.ate.dev/substrate/cmd/ateapi/internal/store/storetest"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/resources"
)

func rlBugTemplate(ref resources.ActorTemplateRef, uid string) *ateapi.ActorTemplate {
	return &ateapi.ActorTemplate{
		Metadata:   &ateapi.ResourceMetadata{Atespace: ref.Atespace, Name: ref.Name, Uid: uid, Version: 1},
		Containers: []*ateapi.Container{{Name: "main", Image: "img"}},
		SnapshotConfig: &ateapi.SnapshotConfig{
			GoldenSnapshotConfig: &ateapi.GoldenSnapshotConfig{
				Mode: ateapi.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_ENABLED,
			},
		},
	}
}

// TestRLBugRepro_TemplateRecreatedInheritsPreObserveBackoff reproduces a
// recreated template inheriting the deleted template's exponential backoff
// when the old template failed before resumeFailures.observe (for example on a
// transient GetActorTemplate or AcquireLease error at
// template_reconciler.go:271-290).
//
// Because resumeFailures.m has no entry for ref, skipInResync returns true
// (recreated returns false) and skips uid-2 on every resync until uid-1's
// backoff expires. When uid-2 finally runs, observe sets recreated=false, so
// uid-2's first failure keeps uid-1's requeue count instead of starting at 5s.
func TestRLBugRepro_TemplateRecreatedInheritsPreObserveBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const resyncInterval = 10 * time.Second
		ref := resources.ActorTemplateRef{Atespace: "ns-a", Name: "t0"}
		st := newRLTemplateStore()
		ctrl := newRLMultiGoldenControl(st)
		r, err := NewActorTemplateReconciler(st, ctrl, resyncInterval, 1)
		if err != nil {
			t.Fatalf("NewActorTemplateReconciler: %v", err)
		}
		wf := &ActorWorkflow{gates: testGates, store: st}

		st.putTemplate(rlBugTemplate(ref, "uid-1"))
		st.mu.Lock()
		st.getErr[ref] = errors.New("transient postgres error")
		st.mu.Unlock()

		ctx, cancel := context.WithCancel(t.Context())
		defer func() {
			cancel()
			synctest.Wait()
		}()
		r.Start(ctx)
		synctest.Wait()

		// Let uid-1 fail GetActorTemplate 4 times:
		// t=0 (+5s), t=5s (+10s), t=15s (+20s), t=35s (+40s -> next retry t=75s).
		time.Sleep(36 * time.Second)
		synctest.Wait()

		// Clear the DB error, delete uid-1, and recreate uid-2 under the same name.
		st.clearErrors()
		if _, err := wf.DeleteActorTemplate(ctx, ref, store.Precondition{UID: "uid-1"}); err != nil {
			t.Fatalf("DeleteActorTemplate(uid-1): %v", err)
		}
		ctrl.mu.Lock()
		ctrl.mode["uid-2"] = rlResumeCountFail
		ctrl.mu.Unlock()
		st.putTemplate(rlBugTemplate(ref, "uid-2"))

		// Advance to t=61s, crossing resync ticks at t=40s, t=50s, and t=60s.
		time.Sleep(25 * time.Second)
		synctest.Wait()
		ctrl.mu.Lock()
		at61 := ctrl.resumeAttempts["uid-2"]
		ctrl.mu.Unlock()

		// Advance to t=75s (uid-1's 40s timer fires, uid-2 fails once), then +10s
		// (past goldenRetryBaseDelay=5s) to check whether uid-2 got an 80s backoff.
		time.Sleep(14 * time.Second)
		synctest.Wait()
		ctrl.mu.Lock()
		at75 := ctrl.resumeAttempts["uid-2"]
		ctrl.mu.Unlock()

		time.Sleep(10 * time.Second)
		synctest.Wait()
		ctrl.mu.Lock()
		at85 := ctrl.resumeAttempts["uid-2"]
		ctrl.mu.Unlock()

		if at61 == 0 || at85 < 2 {
			t.Fatalf("uid-2 inherited uid-1 pre-observe backoff: attempts at t=61s (after 3 resyncs)=%d (want >=1), at t=75s=%d, at t=85s (10s after first fail, base=%v)=%d (want >=2)",
				at61, at75, goldenRetryBaseDelay, at85)
		}
	})
}

// TestRLBugRepro_TemplateResumeFailureCountSurvivesSuccess reproduces
// resumeFailures keeping its count after ResumeActor succeeds when the
// subsequent checkpoint write fails (template_reconciler.go:409-427).
//
// Because resumeFailures.reset runs only when reconcileOne returns nil
// (line 256), 5 failed resumes + 1 successful resume (with a failed
// checkpoint) + 1 failed resume marks the template permanently failed with
// "resuming golden actor failed 6 times in a row".
func TestRLBugRepro_TemplateResumeFailureCountSurvivesSuccess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ref := resources.ActorTemplateRef{Atespace: "ns-a", Name: "t0"}
		st := newRLTemplateStore()
		ctrl := newRLMultiGoldenControl(st)
		r, err := NewActorTemplateReconciler(st, ctrl, time.Hour, 1)
		if err != nil {
			t.Fatalf("NewActorTemplateReconciler: %v", err)
		}
		q := newTemplateQueue()
		defer q.ShutDown()

		st.putTemplate(rlBugTemplate(ref, "uid-1"))
		ctrl.mu.Lock()
		ctrl.mode["uid-1"] = rlResumeCountFail
		ctrl.mu.Unlock()

		// 5 consecutive ResumeActor failures (one below maxGoldenResumeFailures=6).
		for range maxGoldenResumeFailures - 1 {
			q.Add(ref)
			r.processNextWorkItem(t.Context(), q)
		}

		// Attempt 6: ResumeActor succeeds, but checkpoint (UpdateActorTemplate) fails.
		ctrl.mu.Lock()
		ctrl.mode["uid-1"] = rlResumeSucceed
		ctrl.mu.Unlock()
		st.mu.Lock()
		st.updateErr[ref] = errors.New("transient checkpoint error")
		st.mu.Unlock()
		q.Add(ref)
		r.processNextWorkItem(t.Context(), q)

		// Verify attempt 6 really reached RUNNING.
		ctrl.mu.Lock()
		if got := ctrl.actors["uid-1"]; got != ateapi.ActorState_ACTOR_STATE_RUNNING {
			ctrl.mu.Unlock()
			t.Fatalf("expected actor RUNNING after attempt 6, got %v", got)
		}
		// Golden actors live in the template's atespace as ordinary actors
		// (template_reconciler.go:302-304). If the actor is deleted before the
		// retry, ensureActorExists recreates it in SUSPENDED, and attempt 7
		// fails once.
		delete(ctrl.actors, "uid-1")
		ctrl.mode["uid-1"] = rlResumeCountFail
		ctrl.mu.Unlock()
		st.clearErrors()

		q.Add(ref)
		r.processNextWorkItem(t.Context(), q)

		msg := st.peekTemplate(ref).GetStatus().GetGoldenSnapshotStatus().GetErrorMessage()
		if strings.HasPrefix(msg, reasonGoldenActorResumeFailed+": ") {
			t.Fatalf("template marked permanently failed after only 1 failure since a successful ResumeActor: %q", msg)
		}
	})
}

// TestRLBugRepro_TemplateRecreatedGetsStaleDelayedRetry reproduces
// skipInResync (template_reconciler_rl.go:206) calling q.Forget(ref), which
// resets the rate limiter counter but does not cancel uid-1's pending timer in
// workqueue's delaying heap. A recreated uid-2 that fails once is retried when
// uid-1's old timer fires, much earlier than goldenRetryBaseDelay (5s).
func TestRLBugRepro_TemplateRecreatedGetsStaleDelayedRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const resyncInterval = 10 * time.Second
		ref := resources.ActorTemplateRef{Atespace: "ns-a", Name: "t0"}
		st := newRLTemplateStore()
		ctrl := newRLMultiGoldenControl(st)
		r, err := NewActorTemplateReconciler(st, ctrl, resyncInterval, 1)
		if err != nil {
			t.Fatalf("NewActorTemplateReconciler: %v", err)
		}
		wf := &ActorWorkflow{gates: testGates, store: st}

		ctrl.mu.Lock()
		ctrl.mode["uid-1"] = rlResumeCountFail
		ctrl.blockNext["uid-1"] = true
		ctrl.mu.Unlock()
		st.putTemplate(rlBugTemplate(ref, "uid-1"))

		ctx, cancel := context.WithCancel(t.Context())
		defer func() {
			ctrl.releaseAll()
			cancel()
			synctest.Wait()
		}()
		r.Start(ctx)
		synctest.Wait()

		// t=6s: uid-1's first resume fails and schedules a 5s retry timer at t=11s.
		time.Sleep(6 * time.Second)
		ctrl.releaseOne("uid-1")
		synctest.Wait()

		// t=9s: delete uid-1 and recreate uid-2 under the same name.
		time.Sleep(3 * time.Second)
		if _, err := wf.DeleteActorTemplate(ctx, ref, store.Precondition{UID: "uid-1"}); err != nil {
			t.Fatalf("DeleteActorTemplate(uid-1): %v", err)
		}
		ctrl.mu.Lock()
		ctrl.mode["uid-2"] = rlResumeCountFail
		ctrl.mu.Unlock()
		st.putTemplate(rlBugTemplate(ref, "uid-2"))

		// t=10s: resync drops uid-1's backoff and runs uid-2; uid-2 fails once
		// and should wait goldenRetryBaseDelay (5s, until t=15s).
		time.Sleep(1 * time.Second)
		synctest.Wait()
		ctrl.mu.Lock()
		at10 := ctrl.resumeAttempts["uid-2"]
		ctrl.mu.Unlock()
		if at10 != 1 {
			t.Fatalf("expected 1 attempt for uid-2 at t=10s, got %d", at10)
		}

		// t=11s: only 1s after uid-2's failure, uid-1's stale timer fires.
		time.Sleep(1 * time.Second)
		synctest.Wait()
		ctrl.mu.Lock()
		at11 := ctrl.resumeAttempts["uid-2"]
		ctrl.mu.Unlock()
		if at11 > 1 {
			t.Fatalf("uid-2 retried after 1s (attempts=%d, want 1) due to uid-1's stale delayed timer; goldenRetryBaseDelay=%v",
				at11, goldenRetryBaseDelay)
		}
	})
}

// TestRLBugRepro_FinalizeRunningAndCrashActorOverwriteDeleting reproduces
// finalizeRunning (workflow_resume.go:918-964) and crashActor
// (crash.go:123-155) overwriting ACTOR_STATE_DELETING after an actor lease
// loss. Both re-read the actor without checking State != ACTOR_STATE_DELETING
// and commit RUNNING or CRASHED while preserving Metadata.DeleteTime. Every
// subsequent DeleteActor hits ensureMarkedDeleting (which skips resetting State
// when DeleteTime != nil) and fails permanently in ensureVolumesDeleted
// (workflow_delete.go:320-323) with FailedPrecondition, leaving the actor row
// in the store.
func TestRLBugRepro_FinalizeRunningAndCrashActorOverwriteDeleting(t *testing.T) {
	cases := []struct {
		name      string
		overwrite func(ctx context.Context, w *ActorWorkflow, ref resources.ActorRef) error
	}{
		{
			name: "finalizeRunning",
			overwrite: func(ctx context.Context, w *ActorWorkflow, ref resources.ActorRef) error {
				_, err := w.finalizeRunning(ctx, ref, 1, "act-1")
				return err
			},
		},
		{
			name: "crashActor",
			overwrite: func(ctx context.Context, w *ActorWorkflow, ref resources.ActorRef) error {
				return crashActor(ctx, w.store, ref, "resume", "sandbox exited")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, cleanup := storetest.SetupTestStore(t)
			defer cleanup()
			w := newTestActorWorkflow(t, st, "ns", "tmpl1")

			if _, err := st.CreateWorker(ctx, &ateapi.Worker{
				Metadata:        &ateapi.ResourceMetadata{Name: "w1"},
				WorkerNamespace: "ns",
				WorkerPool:      "pool",
				WorkerPod:       "w1",
				Status:          &ateapi.WorkerStatus{RegisteredEpoch: 1},
			}); err != nil {
				t.Fatalf("CreateWorker: %v", err)
			}

			actorRef := resources.ActorRef{Atespace: "team-a", Name: "id1"}
			seedWorkflowActor(t, ctx, st, actorRef, "ns", "tmpl1", ateapi.ActorState_ACTOR_STATE_RESUMING, func(a *ateapi.Actor) {
				a.Status.WorkerAssignment = &ateapi.WorkerAssignment{
					Worker:      &ateapi.ObjectRef{Name: "w1"},
					WorkerEpoch: 1,
				}
			})

			marked, err := w.ensureMarkedDeleting(ctx, actorRef, store.Precondition{})
			if err != nil {
				t.Fatalf("ensureMarkedDeleting: %v", err)
			}
			if marked.GetStatus().GetState() != ateapi.ActorState_ACTOR_STATE_DELETING || marked.GetMetadata().GetDeleteTime() == nil {
				t.Fatalf("expected DELETING with delete_time set, got state=%v delete_time=%v",
					marked.GetStatus().GetState(), marked.GetMetadata().GetDeleteTime())
			}

			// Simulate a stale resume/crash writer committing after actor lease loss.
			overwriteErr := tc.overwrite(ctx, w, actorRef)

			_, delErr1 := w.DeleteActor(ctx, actorRef, store.Precondition{})
			_, delErr2 := w.DeleteActor(ctx, actorRef, store.Precondition{})
			persisted, getErr := st.GetActor(ctx, actorRef)
			if delErr1 != nil || getErr == nil {
				t.Fatalf("%s overwrote DELETING (overwriteErr=%v) and wedged DeleteActor: attempt1=%v (code=%v), attempt2=%v (code=%v), persistedState=%v deleteTimeSet=%v getErr=%v",
					tc.name, overwriteErr,
					delErr1, apierror.Code(delErr1),
					delErr2, apierror.Code(delErr2),
					persisted.GetStatus().GetState(), persisted.GetMetadata().GetDeleteTime() != nil, getErr)
			}
		})
	}
}
