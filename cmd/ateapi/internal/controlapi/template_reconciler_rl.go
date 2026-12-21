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

// FORK-ONLY(substrate-rl): golden snapshot retry backoff and a limit on
// golden resume failures.

package controlapi

import (
	"context"
	"errors"
	"sync"
	"time"

	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/resources"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/client-go/util/workqueue"
)

var (
	// goldenRetryBaseDelay and goldenRetryMaxDelay bound the per-template
	// exponential backoff after a failed reconcile pass. Variables for tests.
	goldenRetryBaseDelay = 5 * time.Second
	goldenRetryMaxDelay  = 5 * time.Minute
)

const (
	// maxGoldenResumeFailures is how many golden resume attempts in a row may
	// fail, for reasons other than capacity or contention, before the
	// template's golden snapshot fails. With the backoff above, the sixth
	// failure comes about 2.5 minutes of backoff after the first, plus the
	// attempts themselves.
	maxGoldenResumeFailures = 6

	reasonGoldenActorResumeFailed = "GoldenActorResumeFailed"
)

// newTemplateQueue returns the reconciler's work queue. Its failure backoff
// starts at seconds, not milliseconds: a failed pass usually means a golden
// actor that didn't come up, and retrying it at once only repeats the
// failure.
func newTemplateQueue() workqueue.TypedRateLimitingInterface[resources.ActorTemplateRef] {
	return workqueue.NewTypedRateLimitingQueue(newTemplateRateLimiter())
}

// newTemplateRateLimiter doubles each template's retry delay from
// goldenRetryBaseDelay up to goldenRetryMaxDelay.
func newTemplateRateLimiter() workqueue.TypedRateLimiter[resources.ActorTemplateRef] {
	return workqueue.NewTypedItemExponentialFailureRateLimiter[resources.ActorTemplateRef](goldenRetryBaseDelay, goldenRetryMaxDelay)
}

// backingOff reports whether ref failed its last pass and waits for its
// rate-limited retry. resync must not add it again: q.Add would bypass the
// backoff and retry the template every resync interval.
func backingOff(q workqueue.TypedRateLimitingInterface[resources.ActorTemplateRef], ref resources.ActorTemplateRef) bool {
	return q.NumRequeues(ref) > 0
}

// templatesInFlight is the set of templates a worker is reconciling. resync
// must not add one: an Add during a pass marks the item dirty, and the queue
// runs it again the moment the pass ends, besides the retry the failed pass
// schedules. A golden attempt takes about as long as the early backoff
// delays, so each extra run would also leave a retry timer that fires during
// the next pass, and the template would retry back to back.
type templatesInFlight struct {
	mu sync.Mutex
	m  map[resources.ActorTemplateRef]struct{}
}

func (s *templatesInFlight) begin(ref resources.ActorTemplateRef) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = make(map[resources.ActorTemplateRef]struct{})
	}
	s.m[ref] = struct{}{}
}

func (s *templatesInFlight) end(ref resources.ActorTemplateRef) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, ref)
}

func (s *templatesInFlight) has(ref resources.ActorTemplateRef) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.m[ref]
	return ok
}

// goldenResumeFailures counts, per template, the golden resume attempts that
// failed in a row. The queue and this state are keyed by the template's name,
// so each entry also records the uid of the template it counts: a template
// deleted and created again under the same name starts from zero. The state
// lives in the leader's memory and is cleared at the start of each
// leadership term, as the queue is.
type goldenResumeFailures struct {
	mu sync.Mutex
	m  map[resources.ActorTemplateRef]goldenResumeEntry
}

type goldenResumeEntry struct {
	uid string
	n   int
	// recreated is set when a pass finds another uid than the last pass.
	recreated bool
}

// observe records that a pass is reconciling the template with uid under
// ref. A different uid than the recorded one restarts the count.
func (f *goldenResumeFailures) observe(ref resources.ActorTemplateRef, uid string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.m == nil {
		f.m = make(map[resources.ActorTemplateRef]goldenResumeEntry)
	}
	e, ok := f.m[ref]
	if !ok || e.uid != uid {
		f.m[ref] = goldenResumeEntry{uid: uid, recreated: ok}
	}
}

// takeRecreated reports whether the last observe under ref found a new uid,
// and clears the flag.
func (f *goldenResumeFailures) takeRecreated(ref resources.ActorTemplateRef) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.m[ref]
	if !ok || !e.recreated {
		return false
	}
	e.recreated = false
	f.m[ref] = e
	return true
}

// recreated reports whether the last pass under ref reconciled a template
// other than the one with uid: it was deleted and created again.
func (f *goldenResumeFailures) recreated(ref resources.ActorTemplateRef, uid string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.m[ref]
	return ok && e.uid != uid
}

// record counts a failed ResumeActor for ref and returns the count, or 0 when
// err doesn't count: capacity, contention and cancellation clear up without
// any change to the template.
func (f *goldenResumeFailures) record(ref resources.ActorTemplateRef, err error) int {
	if !countsAsGoldenResumeFailure(err) {
		return 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.m == nil {
		f.m = make(map[resources.ActorTemplateRef]goldenResumeEntry)
	}
	e := f.m[ref]
	e.n++
	f.m[ref] = e
	return e.n
}

// reset forgets ref's failures, after a pass that didn't fail.
func (f *goldenResumeFailures) reset(ref resources.ActorTemplateRef) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.m, ref)
}

// clear forgets every template's failures, at the start of a leadership term.
func (f *goldenResumeFailures) clear() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m = nil
}

// skipInResync reports whether resync must not add ref, the template with
// uid: its pass is running, or it waits for its rate-limited retry. A
// template deleted and created again under the same name is not the one in
// backoff: its backoff and failure count are dropped and it is added.
func (r *ActorTemplateReconciler) skipInResync(q workqueue.TypedRateLimitingInterface[resources.ActorTemplateRef], ref resources.ActorTemplateRef, uid string) bool {
	if r.inFlight.has(ref) {
		return true
	}
	if !backingOff(q, ref) {
		return false
	}
	if !r.resumeFailures.recreated(ref, uid) {
		return true
	}
	q.Forget(ref)
	r.resumeFailures.reset(ref)
	return false
}

// countsAsGoldenResumeFailure reports whether a ResumeActor error counts
// toward maxGoldenResumeFailures. An image that can't be resolved or pulled
// counts (it surfaces as DeadlineExceeded or a registry error); no worker
// room (ResourceExhausted), an unavailable worker, a held lease (Aborted)
// and cancellation don't. Errors from atelet arrive as gRPC status errors
// wrapped in workflow context, not as apierrors, so both are checked.
func countsAsGoldenResumeFailure(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if transientResumeCode(apierror.Code(err)) {
		return false
	}
	if s, ok := status.FromError(err); ok && transientResumeCode(s.Code()) {
		return false
	}
	return true
}

func transientResumeCode(c codes.Code) bool {
	switch c {
	case codes.ResourceExhausted, codes.Unavailable, codes.Aborted, codes.Canceled:
		return true
	}
	return false
}
