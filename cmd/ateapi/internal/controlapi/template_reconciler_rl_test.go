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

// FORK-ONLY(substrate-rl): tests for golden retry backoff and the resume
// failure limit.

package controlapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/internal/apierror"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestResync_SkipsTemplatesInBackoff(t *testing.T) {
	r := newTestTemplateReconciler(t, newFakeTemplateStore(testTemplate()), &fakeGoldenControl{})
	q := newTemplateQueue()
	defer q.ShutDown()

	// A failed pass leaves the template waiting for its rate-limited retry.
	q.AddRateLimited(testTemplateRef)
	r.resync(t.Context(), q)
	if got := q.Len(); got != 0 {
		t.Fatalf("queue length after resync of a template in backoff = %d, want 0 (resync must not bypass the backoff)", got)
	}

	// Once a pass succeeds, resync queues it again.
	q.Forget(testTemplateRef)
	r.resync(t.Context(), q)
	if got := q.Len(); got != 1 {
		t.Fatalf("queue length after resync of a template out of backoff = %d, want 1", got)
	}
}

func TestNewTemplateQueue_BacksOffExponentially(t *testing.T) {
	q := newTemplateQueue()
	defer q.ShutDown()
	// The first retry waits the base delay; the old controller default
	// waited 5ms, so a resync-driven loop never backed off.
	if got := q.NumRequeues(testTemplateRef); got != 0 {
		t.Fatalf("NumRequeues = %d, want 0", got)
	}
	q.AddRateLimited(testTemplateRef)
	if got := q.Len(); got != 0 {
		t.Fatalf("queue length right after AddRateLimited = %d, want 0 (delayed by %v)", got, goldenRetryBaseDelay)
	}
	if got := q.NumRequeues(testTemplateRef); got != 1 {
		t.Fatalf("NumRequeues = %d, want 1", got)
	}
}

func TestReconcileOne_ResumeFailureLimit(t *testing.T) {
	imageErr := errors.New(`while resolving image "docker.io/library/python@sha256:abc": dial tcp: i/o timeout`)
	tests := []struct {
		name       string
		resumeErr  error
		wantFailAt int // 0: never fails within the attempts below
	}{
		{name: "unpullable image fails after the limit", resumeErr: imageErr, wantFailAt: maxGoldenResumeFailures},
		{name: "deadline exceeded counts", resumeErr: fmt.Errorf("CallAteletRestore: %w", context.DeadlineExceeded), wantFailAt: maxGoldenResumeFailures},
		{name: "no worker room never fails", resumeErr: apierror.ResourceExhausted("no worker room")},
		{name: "unavailable worker never fails", resumeErr: apierror.Unavailable("worker restarting")},
		{name: "lease contention never fails", resumeErr: apierror.Aborted("another operation is in progress")},
		// atelet errors arrive as wrapped gRPC status errors.
		{name: "atelet deadline counts", resumeErr: fmt.Errorf("workflow failed at step CallAteletRestore: while calling atelet Run: %w", status.Error(codes.DeadlineExceeded, "while resolving image: i/o timeout")), wantFailAt: maxGoldenResumeFailures},
		{name: "atelet unavailable never fails", resumeErr: fmt.Errorf("while calling atelet Run: %w", status.Error(codes.Unavailable, "connection refused"))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := newFakeTemplateStore(testTemplate())
			control := &fakeGoldenControl{exists: true, goldenState: ateapi.ActorState_ACTOR_STATE_SUSPENDED, resumeErr: tt.resumeErr}
			r := newTestTemplateReconciler(t, st, control)
			for attempt := 1; attempt <= maxGoldenResumeFailures+2; attempt++ {
				_, err := r.reconcileOne(t.Context(), testTemplateRef)
				msg := st.storedStatus(t, testTemplateRef).GetGoldenSnapshotStatus().GetErrorMessage()
				if tt.wantFailAt != 0 && attempt >= tt.wantFailAt {
					if err != nil {
						t.Fatalf("attempt %d: reconcileOne error = %v, want nil after recording the failure", attempt, err)
					}
					if !strings.HasPrefix(msg, reasonGoldenActorResumeFailed+": ") || !strings.Contains(msg, tt.resumeErr.Error()) {
						t.Fatalf("attempt %d: error message = %q, want %s with the resume error", attempt, msg, reasonGoldenActorResumeFailed)
					}
					break
				}
				if err == nil {
					t.Fatalf("attempt %d: reconcileOne error = nil, want the resume error for a retry", attempt)
				}
				if msg != "" {
					t.Fatalf("attempt %d: error message = %q, want empty before the limit", attempt, msg)
				}
			}
		})
	}
}

func TestGoldenResumeFailures_ResetClearsCount(t *testing.T) {
	var f goldenResumeFailures
	err := errors.New("pull failed")
	for range maxGoldenResumeFailures - 1 {
		f.record(testTemplateRef, err)
	}
	f.reset(testTemplateRef)
	if got := f.record(testTemplateRef, err); got != 1 {
		t.Fatalf("count after reset = %d, want 1", got)
	}
	if got := f.record(testTemplateRef, apierror.ResourceExhausted("full")); got != 0 {
		t.Fatalf("count for a capacity error = %d, want 0 (not counted)", got)
	}
}

// slowResumeControl fails every ResumeActor after d, as a golden actor whose
// image the node can't pull does, and records when each attempt started.
type slowResumeControl struct {
	*fakeGoldenControl
	d      time.Duration
	mu     sync.Mutex
	starts []time.Time
}

func (c *slowResumeControl) ResumeActor(ctx context.Context, req *ateapi.ResumeActorRequest) (*ateapi.ResumeActorResponse, error) {
	c.mu.Lock()
	c.starts = append(c.starts, time.Now())
	c.mu.Unlock()
	time.Sleep(c.d)
	return c.fakeGoldenControl.ResumeActor(ctx, req)
}

func (c *slowResumeControl) startTimes() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.starts)
}

// A failing attempt that lasts as long as the early backoff delays must still
// back off while resync runs: the template must never be retried back to back.
func TestWorker_FailedAttemptsBackOffUnderResync(t *testing.T) {
	oldBase, oldMax := goldenRetryBaseDelay, goldenRetryMaxDelay
	goldenRetryBaseDelay, goldenRetryMaxDelay = 200*time.Millisecond, 2*time.Second
	t.Cleanup(func() { goldenRetryBaseDelay, goldenRetryMaxDelay = oldBase, oldMax })

	attempt := 300 * time.Millisecond
	control := &slowResumeControl{
		// Unavailable doesn't count toward the failure limit, so the
		// template keeps retrying for the whole test.
		fakeGoldenControl: &fakeGoldenControl{exists: true, goldenState: ateapi.ActorState_ACTOR_STATE_SUSPENDED, resumeErr: apierror.Unavailable("worker restarting")},
		d:                 attempt,
	}
	r := newTestTemplateReconciler(t, newFakeTemplateStore(testTemplate()), control)
	q := newTemplateQueue()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for r.processNextWorkItem(ctx, q) {
		}
	}()
	// Resync far more often than an attempt lasts, as a 20s resync does
	// against a 30s attempt.
	for tick := time.NewTicker(20 * time.Millisecond); ctx.Err() == nil; <-tick.C {
		r.resync(ctx, q)
	}
	q.ShutDown()
	<-done

	starts := control.startTimes()
	if len(starts) < 3 {
		t.Fatalf("attempts = %d, want at least 3", len(starts))
	}
	backoff := goldenRetryBaseDelay
	for i := 1; i < len(starts); i++ {
		gap := starts[i].Sub(starts[i-1])
		if want := attempt + backoff*3/4; gap < want {
			t.Errorf("attempt %d started %v after attempt %d, want at least %v (the attempt plus its backoff)", i+1, gap, i, want)
		}
		backoff = min(backoff*2, goldenRetryMaxDelay)
	}
}

func TestResync_SkipsTemplatesInFlight(t *testing.T) {
	r := newTestTemplateReconciler(t, newFakeTemplateStore(testTemplate()), &fakeGoldenControl{})
	q := newTemplateQueue()
	defer q.ShutDown()
	r.inFlight.begin(testTemplateRef)
	r.resync(t.Context(), q)
	if got := q.Len(); got != 0 {
		t.Fatalf("queue length after resync of a template in flight = %d, want 0", got)
	}
	r.inFlight.end(testTemplateRef)
	r.resync(t.Context(), q)
	if got := q.Len(); got != 1 {
		t.Fatalf("queue length after the pass ended = %d, want 1", got)
	}
}
