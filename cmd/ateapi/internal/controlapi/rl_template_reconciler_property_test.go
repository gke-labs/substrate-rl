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

// FORK-ONLY(substrate-rl): stateful property and leak tests for ActorTemplateReconciler and DeleteActorTemplate.

package controlapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/cmd/ateapi/internal/store"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/resources"
	"go.ate.dev/substrate/internal/synctestrapid"
	"go.uber.org/goleak"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	"pgregory.net/rapid"
)

// rlTemplateStore extends fakeTemplateStore with exclusive per-key leases and
// the subset of actorWorkflowStore that DeleteActorTemplate invokes.
type rlTemplateStore struct {
	actorWorkflowStore
	base *fakeTemplateStore

	mu               sync.Mutex
	leases           map[string]context.CancelFunc
	getErr           map[resources.ActorTemplateRef]error
	updateErr        map[resources.ActorTemplateRef]error
	deleteActorErr   map[string]error // keyed by golden actor name (template UID)
	deleteTagErr     map[string]error
	deleteTmplErr    map[resources.ActorTemplateRef]error
	markedUIDs       map[string]bool
	deletedUIDs      map[string]bool
	actorDeleteCalls map[string]int
	tagDeleteCalls   map[string]int
	// activeUnmarked maps a UID to its template lease key when GetActorTemplate
	// returned unmarked while that lease was held, so we can detect a fresh pass
	// starting a golden resume after DeleteTime was already set.
	activeUnmarked map[string]string
}

func newRLTemplateStore() *rlTemplateStore {
	return &rlTemplateStore{
		base:             newFakeTemplateStore(),
		leases:           make(map[string]context.CancelFunc),
		getErr:           make(map[resources.ActorTemplateRef]error),
		updateErr:        make(map[resources.ActorTemplateRef]error),
		deleteActorErr:   make(map[string]error),
		deleteTagErr:     make(map[string]error),
		deleteTmplErr:    make(map[resources.ActorTemplateRef]error),
		markedUIDs:       make(map[string]bool),
		deletedUIDs:      make(map[string]bool),
		actorDeleteCalls: make(map[string]int),
		tagDeleteCalls:   make(map[string]int),
		activeUnmarked:   make(map[string]string),
	}
}

func (s *rlTemplateStore) GetActorTemplate(ctx context.Context, ref resources.ActorTemplateRef) (*ateapi.ActorTemplate, error) {
	s.mu.Lock()
	if err := s.getErr[ref]; err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.mu.Unlock()
	tmpl, err := s.base.GetActorTemplate(ctx, ref)
	if err == nil && tmpl.GetMetadata().GetDeleteTime() == nil {
		s.mu.Lock()
		leaseKey := "lease:actortemplate:" + ref.Atespace + ":" + ref.Name
		if _, held := s.leases[leaseKey]; held {
			s.activeUnmarked[tmpl.GetMetadata().GetUid()] = leaseKey
		}
		s.mu.Unlock()
	}
	return tmpl, err
}

func (s *rlTemplateStore) ListActorTemplates(ctx context.Context, atespace string, opts store.ListOptions) (store.ListResponse[*ateapi.ActorTemplate], error) {
	return s.base.ListActorTemplates(ctx, atespace, opts)
}

func (s *rlTemplateStore) UpdateActorTemplate(ctx context.Context, ref resources.ActorTemplateRef, pre store.Precondition, mutate func(*ateapi.ActorTemplate) error) (*ateapi.ActorTemplate, error) {
	s.mu.Lock()
	if err := s.updateErr[ref]; err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.mu.Unlock()
	return s.base.UpdateActorTemplate(ctx, ref, pre, mutate)
}

func (s *rlTemplateStore) MarkActorTemplateForDeletion(_ context.Context, ref resources.ActorTemplateRef, pre store.Precondition, mutate func(*ateapi.ActorTemplate) error) (*ateapi.ActorTemplate, error) {
	s.base.mu.Lock()
	tmpl, ok := s.base.templates[ref]
	if !ok {
		s.base.mu.Unlock()
		return nil, store.ErrNotFound
	}
	if err := pre.Check(tmpl.GetMetadata()); err != nil {
		s.base.mu.Unlock()
		return nil, err
	}
	updated := proto.CloneOf(tmpl)
	if mutate != nil {
		if err := mutate(updated); err != nil {
			s.base.mu.Unlock()
			return nil, err
		}
	}
	updated.Metadata.Version++
	now := timestamppb.Now()
	updated.Metadata.UpdateTime = now
	if updated.Metadata.DeleteTime == nil {
		updated.Metadata.DeleteTime = now
	}
	s.base.templates[ref] = updated
	uid := updated.GetMetadata().GetUid()
	s.base.mu.Unlock()

	s.mu.Lock()
	s.markedUIDs[uid] = true
	s.mu.Unlock()
	return proto.CloneOf(updated), nil
}

func (s *rlTemplateStore) DeleteActorTemplate(_ context.Context, ref resources.ActorTemplateRef, pre store.Precondition) (*ateapi.ActorTemplate, error) {
	s.mu.Lock()
	if err := s.deleteTmplErr[ref]; err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.mu.Unlock()

	s.base.mu.Lock()
	tmpl, ok := s.base.templates[ref]
	if !ok {
		s.base.mu.Unlock()
		return nil, store.ErrNotFound
	}
	if err := pre.Check(tmpl.GetMetadata()); err != nil {
		s.base.mu.Unlock()
		return nil, err
	}
	delete(s.base.templates, ref)
	uid := tmpl.GetMetadata().GetUid()
	s.base.mu.Unlock()

	s.mu.Lock()
	s.deletedUIDs[uid] = true
	s.mu.Unlock()
	return proto.CloneOf(tmpl), nil
}

func (s *rlTemplateStore) MarkActorForDeletion(_ context.Context, ref resources.ActorRef, _ store.Precondition, _ func(*ateapi.Actor) error) (*ateapi.Actor, error) {
	s.mu.Lock()
	s.actorDeleteCalls[ref.Name]++
	err := s.deleteActorErr[ref.Name]
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return nil, store.ErrNotFound
}

func (s *rlTemplateStore) MarkTagForDeletion(_ context.Context, ref resources.TagRef, _ store.Precondition, _ func(*ateapi.Tag) error) (*ateapi.Tag, error) {
	s.mu.Lock()
	s.tagDeleteCalls[ref.Name]++
	err := s.deleteTagErr[ref.Name]
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return nil, store.ErrNotFound
}

func (s *rlTemplateStore) AcquireLease(ctx context.Context, key string) (*store.Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, held := s.leases[key]; held {
		return nil, store.ErrLeaseConflict
	}
	leaseCtx, cancel := context.WithCancel(ctx)
	s.leases[key] = cancel
	var once sync.Once
	return store.NewLease(leaseCtx, func() {
		once.Do(func() {
			cancel()
			s.mu.Lock()
			delete(s.leases, key)
			if strings.HasPrefix(key, "lease:actortemplate:") {
				// Clear unmarked tokens tied to this template lease once it drops.
				for uid, lk := range s.activeUnmarked {
					if lk == key {
						delete(s.activeUnmarked, uid)
					}
				}
			}
			s.mu.Unlock()
		})
	}), nil
}

func (s *rlTemplateStore) revokeLeaderLease() bool {
	s.mu.Lock()
	cancel, ok := s.leases[templateReconcilerLeaderLeaseKey]
	s.mu.Unlock()
	if ok {
		cancel()
	}
	return ok
}

func (s *rlTemplateStore) putTemplate(tmpl *ateapi.ActorTemplate) {
	s.base.mu.Lock()
	defer s.base.mu.Unlock()
	s.base.templates[resources.ActorTemplateRefFromActorTemplate(tmpl)] = proto.CloneOf(tmpl)
}

func (s *rlTemplateStore) peekTemplate(ref resources.ActorTemplateRef) *ateapi.ActorTemplate {
	s.base.mu.Lock()
	defer s.base.mu.Unlock()
	tmpl := s.base.templates[ref]
	if tmpl == nil {
		return nil
	}
	return proto.CloneOf(tmpl)
}

func (s *rlTemplateStore) clearErrors() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.getErr)
	clear(s.updateErr)
	clear(s.deleteActorErr)
	clear(s.deleteTagErr)
	clear(s.deleteTmplErr)
}

type rlResumeMode int

const (
	rlResumeSucceed rlResumeMode = iota
	rlResumeCountFail
	rlResumeTransient
	rlResumeCrash
)

type rlBlockedResume struct {
	uid     string
	release chan struct{}
	done    bool
}

type rlMultiGoldenControl struct {
	store *rlTemplateStore

	mu                sync.Mutex
	actors            map[string]ateapi.ActorState
	snapshots         map[string]string
	tags              map[string]*ateapi.Tag
	mode              map[string]rlResumeMode
	transientErr      map[string]error
	blockNext         map[string]bool
	blocked           []*rlBlockedResume
	countingFails     map[string]int
	termCountingFails map[string]int
	termFailCount     map[string]int
	lastFailEnd       map[string]time.Time
	recreatedInTerm   map[string]bool
	transientCount    int
	resumeAttempts    map[string]int
	resumeAfterDel    []string
	backoffViolations []string
}

func newRLMultiGoldenControl(st *rlTemplateStore) *rlMultiGoldenControl {
	return &rlMultiGoldenControl{
		store:             st,
		actors:            make(map[string]ateapi.ActorState),
		snapshots:         make(map[string]string),
		tags:              make(map[string]*ateapi.Tag),
		mode:              make(map[string]rlResumeMode),
		transientErr:      make(map[string]error),
		blockNext:         make(map[string]bool),
		countingFails:     make(map[string]int),
		termCountingFails: make(map[string]int),
		termFailCount:     make(map[string]int),
		lastFailEnd:       make(map[string]time.Time),
		recreatedInTerm:   make(map[string]bool),
		resumeAttempts:    make(map[string]int),
	}
}

func (c *rlMultiGoldenControl) actorStatusLocked(uid string) *ateapi.ActorStatus {
	st := &ateapi.ActorStatus{State: c.actors[uid]}
	if uri := c.snapshots[uid]; uri != "" {
		st.LastAssignedGeneration = 1
		st.Snapshots = []*ateapi.Snapshot{
			newDurableSnapshot(1, ateapi.SnapshotOwner_SNAPSHOT_OWNER_ACTOR, ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY, uid, "snap", uri, ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED),
		}
	}
	return st
}

func (c *rlMultiGoldenControl) GetTag(_ context.Context, req *ateapi.GetTagRequest) (*ateapi.Tag, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tag := c.tags[req.GetTag().GetName()]
	if tag == nil {
		return nil, apierror.NotFound("no tag")
	}
	return proto.CloneOf(tag), nil
}

func (c *rlMultiGoldenControl) CreateTag(_ context.Context, req *ateapi.CreateTagRequest) (*ateapi.Tag, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	uid := req.GetTag().GetMetadata().GetName()
	tag := proto.CloneOf(req.GetTag())
	tag.Status = &ateapi.TagStatus{
		ActorTemplateUid: uid,
		Snapshot:         newDurableSnapshot(1, ateapi.SnapshotOwner_SNAPSHOT_OWNER_TAG, ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY, uid, "snap", "gs://bucket/"+uid, ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED),
	}
	c.tags[uid] = tag
	return proto.CloneOf(tag), nil
}

func (c *rlMultiGoldenControl) DeleteTag(_ context.Context, req *ateapi.DeleteTagRequest) (*ateapi.Tag, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	uid := req.GetTag().GetName()
	tag := c.tags[uid]
	delete(c.tags, uid)
	if tag == nil {
		return nil, apierror.NotFound("no tag")
	}
	return tag, nil
}

func (c *rlMultiGoldenControl) GetActor(_ context.Context, req *ateapi.GetActorRequest) (*ateapi.Actor, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	uid := req.GetActor().GetName()
	if _, ok := c.actors[uid]; !ok {
		return nil, apierror.NotFound("no actor")
	}
	return &ateapi.Actor{
		Metadata: &ateapi.ResourceMetadata{Atespace: req.GetActor().GetAtespace(), Name: uid},
		Status:   c.actorStatusLocked(uid),
	}, nil
}

func (c *rlMultiGoldenControl) CreateActor(_ context.Context, req *ateapi.CreateActorRequest) (*ateapi.Actor, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	uid := req.GetActor().GetMetadata().GetName()
	c.actors[uid] = ateapi.ActorState_ACTOR_STATE_SUSPENDED
	return &ateapi.Actor{
		Metadata: proto.CloneOf(req.GetActor().GetMetadata()),
		Status:   c.actorStatusLocked(uid),
	}, nil
}

func (c *rlMultiGoldenControl) DeleteActor(_ context.Context, req *ateapi.DeleteActorRequest) (*ateapi.Actor, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	uid := req.GetActor().GetName()
	if _, ok := c.actors[uid]; !ok {
		return nil, apierror.NotFound("no actor")
	}
	delete(c.actors, uid)
	return &ateapi.Actor{}, nil
}

func (c *rlMultiGoldenControl) CreateActorEgressPolicy(context.Context, *ateapi.CreateActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	return nil, errors.New("unexpected egress policy create")
}

func (c *rlMultiGoldenControl) GetActorEgressPolicy(context.Context, *ateapi.GetActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	return nil, errors.New("unexpected egress policy get")
}

func (c *rlMultiGoldenControl) ResumeActor(ctx context.Context, req *ateapi.ResumeActorRequest) (*ateapi.ResumeActorResponse, error) {
	uid := req.GetActor().GetName()

	c.store.mu.Lock()
	marked := c.store.markedUIDs[uid]
	_, wasUnmarked := c.store.activeUnmarked[uid]
	c.store.mu.Unlock()

	c.mu.Lock()
	c.resumeAttempts[uid]++
	if marked && !wasUnmarked {
		c.resumeAfterDel = append(c.resumeAfterDel, uid)
	}
	// Check exponential backoff spacing for the first UID on a ref in the
	// current leadership term. Recreated UIDs in the same term can receive a
	// stale delayed timer from the deleted UID (see rl_template_reconciler_bug_repro_test.go).
	if !c.recreatedInTerm[uid] {
		if lastEnd, ok := c.lastFailEnd[uid]; ok {
			wantDelay := goldenRetryBaseDelay
			for i := 1; i < c.termFailCount[uid] && wantDelay < goldenRetryMaxDelay; i++ {
				wantDelay *= 2
			}
			if wantDelay > goldenRetryMaxDelay {
				wantDelay = goldenRetryMaxDelay
			}
			if elapsed := time.Since(lastEnd); elapsed < wantDelay {
				c.backoffViolations = append(c.backoffViolations,
					fmt.Sprintf("%s retried after %v, want >= %v (fails=%d)", uid, elapsed, wantDelay, c.termFailCount[uid]))
			}
		}
	}
	var br *rlBlockedResume
	if c.blockNext[uid] {
		c.blockNext[uid] = false
		br = &rlBlockedResume{uid: uid, release: make(chan struct{})}
		c.blocked = append(c.blocked, br)
	}
	c.mu.Unlock()

	if br != nil {
		select {
		case <-br.release:
		case <-ctx.Done():
			c.mu.Lock()
			if !br.done {
				br.done = true
				close(br.release)
			}
			c.mu.Unlock()
			return nil, ctx.Err()
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	switch c.mode[uid] {
	case rlResumeCountFail:
		c.countingFails[uid]++
		c.termCountingFails[uid]++
		c.termFailCount[uid]++
		c.lastFailEnd[uid] = time.Now()
		return nil, errors.New("while resolving image: i/o timeout")
	case rlResumeTransient:
		c.transientCount++
		c.termFailCount[uid]++
		c.lastFailEnd[uid] = time.Now()
		err := c.transientErr[uid]
		if err == nil {
			err = apierror.Unavailable("worker restarting")
		}
		return nil, err
	case rlResumeCrash:
		c.actors[uid] = ateapi.ActorState_ACTOR_STATE_CRASHED
		c.countingFails[uid]++
		c.termCountingFails[uid]++
		c.termFailCount[uid]++
		c.lastFailEnd[uid] = time.Now()
		return nil, errors.New("sandbox exited during start")
	default:
		delete(c.lastFailEnd, uid)
		delete(c.termFailCount, uid)
		c.actors[uid] = ateapi.ActorState_ACTOR_STATE_RUNNING
		return &ateapi.ResumeActorResponse{}, nil
	}
}

func (c *rlMultiGoldenControl) SuspendActor(_ context.Context, req *ateapi.SuspendActorRequest) (*ateapi.SuspendActorResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	uid := req.GetActor().GetName()
	c.actors[uid] = ateapi.ActorState_ACTOR_STATE_SUSPENDED
	c.snapshots[uid] = "gs://bucket/" + uid
	return &ateapi.SuspendActorResponse{
		Actor: &ateapi.Actor{Status: c.actorStatusLocked(uid)},
	}, nil
}

func (c *rlMultiGoldenControl) releaseAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.blockNext)
	for _, br := range c.blocked {
		if !br.done {
			br.done = true
			close(br.release)
		}
	}
}

func (c *rlMultiGoldenControl) releaseOne(uid string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, br := range c.blocked {
		if !br.done && (uid == "" || br.uid == uid) {
			br.done = true
			close(br.release)
			return true
		}
	}
	return false
}

func (c *rlMultiGoldenControl) hasBlocked(uid string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, br := range c.blocked {
		if !br.done && br.uid == uid {
			return true
		}
	}
	return false
}

func TestRLTemplateReconciler_StatefulLifecycle(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(prevLog) })

	// Keep resyncInterval + 1s strictly below goldenRetryBaseDelay (5s) so even
	// a single failed attempt exposes a skipped recreate or a bypassed backoff.
	const resyncInterval = 2 * time.Second
	transientErrs := []error{
		apierror.ResourceExhausted("no worker room"),
		apierror.Unavailable("worker restarting"),
		apierror.Aborted("lease held"),
		fmt.Errorf("while calling atelet Run: %w", status.Error(codes.Unavailable, "connection refused")),
		context.Canceled,
	}

	var reach struct {
		runs              int
		goldenSucceeded   int
		goldenFailedLimit int
		goldenCrashed     int
		transientRetry    int
		deleteInBackoff   int
		deleteWhileHeld   int
		deleteRetryOK     int
		staleDeleteBlock  int
		staleOnMarked     int
		recreateInBackoff int
		leaderFailover    int
		drainedToZero     int
	}

	synctestrapid.Check(t, func(bt *testing.T, rt *rapid.T) {
		reach.runs++
		st := newRLTemplateStore()
		ctrl := newRLMultiGoldenControl(st)
		workers := rapid.IntRange(1, 3).Draw(rt, "workers")
		r, err := NewActorTemplateReconciler(st, ctrl, resyncInterval, workers)
		if err != nil {
			rt.Fatalf("NewActorTemplateReconciler: %v", err)
		}
		wf := &ActorWorkflow{gates: testGates, store: st}

		ctx, cancel := context.WithCancel(bt.Context())
		type pendingDelete struct {
			ref       resources.ActorTemplateRef
			targetUID string
			pre       store.Precondition
			done      chan error
			finished  bool
			err       error
		}
		var pendingDeletes []*pendingDelete
		var failedDeletes []pendingDelete

		bt.Cleanup(func() {
			ctrl.releaseAll()
			cancel()
			synctest.Wait()
		})

		r.Start(ctx)
		synctest.Wait()

		refs := []resources.ActorTemplateRef{
			{Atespace: "ns-a", Name: "t0"},
			{Atespace: "ns-a", Name: "t1"},
			{Atespace: "ns-b", Name: "t0"},
		}
		uidSeq := 0
		oldUIDs := make(map[resources.ActorTemplateRef][]string)
		recreatedAt := make(map[string]time.Time)
		recreatedRef := make(map[string]resources.ActorTemplateRef)
		recreatedEnabled := make(map[string]bool)
		allUIDs := make(map[string]bool)
		disabledUIDs := make(map[string]bool)
		seenGolden := make(map[string]bool)
		termHadUID := make(map[resources.ActorTemplateRef]bool)
		intendedDelete := make(map[string]bool)

		newTmpl := func(ref resources.ActorTemplateRef, enabled, hasProbe bool) *ateapi.ActorTemplate {
			uidSeq++
			uid := fmt.Sprintf("uid-%d", uidSeq)
			allUIDs[uid] = true
			if termHadUID[ref] {
				ctrl.mu.Lock()
				ctrl.recreatedInTerm[uid] = true
				ctrl.mu.Unlock()
			}
			termHadUID[ref] = true
			mode := ateapi.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_ENABLED
			if !enabled {
				mode = ateapi.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_DISABLED
				disabledUIDs[uid] = true
			}
			container := &ateapi.Container{Name: "main", Image: "img"}
			if hasProbe {
				container.WakeupProbe = &ateapi.WakeupProbe{}
			}
			return &ateapi.ActorTemplate{
				Metadata:   &ateapi.ResourceMetadata{Atespace: ref.Atespace, Name: ref.Name, Uid: uid, Version: 1},
				Containers: []*ateapi.Container{container},
				SnapshotConfig: &ateapi.SnapshotConfig{
					GoldenSnapshotConfig: &ateapi.GoldenSnapshotConfig{Mode: mode},
				},
			}
		}

		collectDeletes := func() {
			for _, pd := range pendingDeletes {
				if pd.finished {
					continue
				}
				select {
				case err := <-pd.done:
					pd.finished = true
					pd.err = err
					if err != nil && pd.targetUID != "" && pd.pre.Version > 0 {
						failedDeletes = append(failedDeletes, *pd)
					}
				default:
				}
			}
		}

		deletedBeforeTerm := make(map[string]bool)
		checkInvariants := func() {
			r.resumeFailures.mu.Lock()
			failSnap := make(map[resources.ActorTemplateRef]goldenResumeEntry, len(r.resumeFailures.m))
			for ref, e := range r.resumeFailures.m {
				failSnap[ref] = e
			}
			r.resumeFailures.mu.Unlock()

			ctrl.mu.Lock()
			badAfterDel := append([]string(nil), ctrl.resumeAfterDel...)
			badBackoff := append([]string(nil), ctrl.backoffViolations...)
			var badDisabled, badOver, badFailEntry string
			for uid := range disabledUIDs {
				if ctrl.resumeAttempts[uid] != 0 {
					badDisabled = fmt.Sprintf("%s (attempts=%d)", uid, ctrl.resumeAttempts[uid])
					break
				}
				if _, created := ctrl.actors[uid]; created {
					badDisabled = fmt.Sprintf("%s (golden actor created)", uid)
					break
				}
			}
			for uid, tcf := range ctrl.termCountingFails {
				if tcf > maxGoldenResumeFailures {
					badOver = fmt.Sprintf("%s had %d counting failures in one term (max %d)", uid, tcf, maxGoldenResumeFailures)
					break
				}
			}
			for ref, e := range failSnap {
				if deletedBeforeTerm[e.uid] {
					badFailEntry = fmt.Sprintf("%s retained deleted UID %s across leader failover", ref, e.uid)
					break
				}
				if tcf := ctrl.termCountingFails[e.uid]; e.n > tcf {
					badFailEntry = fmt.Sprintf("%s (uid=%s) recorded %d counting failures, want <= %d in current term", ref, e.uid, e.n, tcf)
					break
				}
			}
			ctrl.mu.Unlock()
			if len(badAfterDel) > 0 {
				rt.Fatalf("reconciler started golden resume after template was marked for deletion: %v", badAfterDel)
			}
			if len(badBackoff) > 0 {
				rt.Fatalf("reconciler violated retry backoff: %v", badBackoff)
			}
			if badDisabled != "" {
				rt.Fatalf("reconciler touched DISABLED template %s", badDisabled)
			}
			if badOver != "" {
				rt.Fatalf("reconciler exceeded maxGoldenResumeFailures: %s", badOver)
			}
			if badFailEntry != "" {
				rt.Fatalf("resumeFailures mismatch: %s", badFailEntry)
			}

			for _, ref := range refs {
				tmpl := st.peekTemplate(ref)
				if tmpl == nil {
					continue
				}
				uid := tmpl.GetMetadata().GetUid()
				if tmpl.GetMetadata().GetDeleteTime() != nil && !intendedDelete[uid] {
					rt.Fatalf("template %s (%s) was marked for deletion by a stale delete", ref, uid)
				}
				gs := tmpl.GetStatus().GetGoldenSnapshotStatus()
				if strings.HasPrefix(gs.GetErrorMessage(), reasonGoldenActorResumeFailed+": ") {
					if !seenGolden[uid] {
						seenGolden[uid] = true
						ctrl.mu.Lock()
						tcf := ctrl.termCountingFails[uid]
						ctrl.mu.Unlock()
						if tcf != maxGoldenResumeFailures {
							rt.Fatalf("template %s (%s) failed with %s after %d counting failures in term, want %d",
								ref, uid, reasonGoldenActorResumeFailed, tcf, maxGoldenResumeFailures)
						}
						reach.goldenFailedLimit++
					}
				} else if strings.HasPrefix(gs.GetErrorMessage(), reasonGoldenActorCrashed+": ") {
					if !seenGolden[uid] {
						seenGolden[uid] = true
						reach.goldenCrashed++
					}
				} else if gs.GetGoldenTag() != nil {
					if gs.GetGoldenTag().GetName() != uid {
						rt.Fatalf("template %s (%s) got golden tag %q", ref, uid, gs.GetGoldenTag().GetName())
					}
					if !seenGolden[uid] {
						seenGolden[uid] = true
						reach.goldenSucceeded++
					}
				}
			}

			st.mu.Lock()
			for uid := range st.deletedUIDs {
				if !intendedDelete[uid] {
					st.mu.Unlock()
					rt.Fatalf("template UID %s was deleted without an intended delete", uid)
				}
				if st.actorDeleteCalls[uid] == 0 || st.tagDeleteCalls[uid] == 0 {
					ac, tc := st.actorDeleteCalls[uid], st.tagDeleteCalls[uid]
					st.mu.Unlock()
					rt.Fatalf("template UID %s deleted without cleaning golden resources (actor=%d tag=%d)", uid, ac, tc)
				}
			}
			st.mu.Unlock()
		}

		checkRecreated := func() {
			// A recreated enabled template must be picked up by the next
			// resync without waiting for the old UID's backoff, provided
			// at least one worker is free.
			if ctrl.blockedCount() >= workers {
				now := time.Now()
				for uid := range recreatedAt {
					recreatedAt[uid] = now
				}
				return
			}
			for uid, created := range recreatedAt {
				if !recreatedEnabled[uid] || time.Since(created) < resyncInterval+time.Second {
					continue
				}
				ref := recreatedRef[uid]
				cur := st.peekTemplate(ref)
				if cur == nil || cur.GetMetadata().GetUid() != uid || cur.GetMetadata().GetDeleteTime() != nil {
					delete(recreatedAt, uid)
					continue
				}
				ctrl.mu.Lock()
				attempts := ctrl.resumeAttempts[uid]
				ctrl.mu.Unlock()
				if attempts == 0 {
					rt.Fatalf("recreated template %s (%s) not reconciled within %v", ref, uid, time.Since(created))
				}
				delete(recreatedAt, uid)
			}
		}

		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for range steps {
			op := rapid.SampledFrom([]string{
				"create", "create", "create",
				"set_mode",
				"release_resume",
				"delete", "delete",
				"recreate_in_backoff",
				"retry_delete", "retry_delete",
				"stale_delete", "stale_delete",
				"advance", "advance", "advance",
				"failover",
			}).Draw(rt, "op")

			switch op {
			case "create":
				ref := rapid.SampledFrom(refs).Draw(rt, "ref")
				if st.peekTemplate(ref) != nil {
					continue
				}
				enabled := rapid.IntRange(0, 4).Draw(rt, "enabled") != 0
				hasProbe := rapid.Bool().Draw(rt, "probe")
				tmpl := newTmpl(ref, enabled, hasProbe)
				uid := tmpl.GetMetadata().GetUid()

				mode := rapid.SampledFrom([]rlResumeMode{
					rlResumeCountFail, rlResumeCountFail, rlResumeSucceed, rlResumeTransient, rlResumeCrash,
				}).Draw(rt, "mode")
				var tErr error
				if mode == rlResumeTransient {
					tErr = rapid.SampledFrom(transientErrs).Draw(rt, "tErr")
				}
				blockNext := rapid.IntRange(0, 3).Draw(rt, "block") == 2
				ctrl.mu.Lock()
				ctrl.mode[uid] = mode
				if mode == rlResumeTransient {
					ctrl.transientErr[uid] = tErr
				}
				ctrl.blockNext[uid] = blockNext
				ctrl.mu.Unlock()

				r.resumeFailures.mu.Lock()
				_, hadOldFailure := r.resumeFailures.m[ref]
				r.resumeFailures.mu.Unlock()
				if hadOldFailure && len(oldUIDs[ref]) > 0 && enabled {
					reach.recreateInBackoff++
					recreatedAt[uid] = time.Now()
					recreatedRef[uid] = ref
					recreatedEnabled[uid] = true
				}
				st.putTemplate(tmpl)

			case "set_mode":
				ref := rapid.SampledFrom(refs).Draw(rt, "ref")
				tmpl := st.peekTemplate(ref)
				if tmpl == nil {
					continue
				}
				uid := tmpl.GetMetadata().GetUid()
				mode := rlResumeMode(rapid.IntRange(0, 3).Draw(rt, "mode"))
				var tErr error
				if mode == rlResumeTransient {
					tErr = rapid.SampledFrom(transientErrs).Draw(rt, "tErr")
				}
				setBlock := rapid.IntRange(0, 3).Draw(rt, "block") == 0
				ctrl.mu.Lock()
				ctrl.mode[uid] = mode
				if mode == rlResumeTransient {
					ctrl.transientErr[uid] = tErr
				}
				if setBlock {
					ctrl.blockNext[uid] = true
				}
				ctrl.mu.Unlock()

			case "release_resume":
				ctrl.releaseOne("")
				synctest.Wait()

			case "delete":
				ref := rapid.SampledFrom(refs).Draw(rt, "ref")
				tmpl := st.peekTemplate(ref)
				if tmpl == nil {
					continue
				}
				uid := tmpl.GetMetadata().GetUid()
				intendedDelete[uid] = true
				oldUIDs[ref] = append(oldUIDs[ref], uid)

				var pre store.Precondition
				if rapid.IntRange(0, 2).Draw(rt, "withPre") != 2 {
					pre = store.PreconditionFrom(tmpl)
				}
				failKind := rapid.IntRange(0, 5).Draw(rt, "failDel")
				st.mu.Lock()
				delete(st.deleteActorErr, uid)
				delete(st.deleteTagErr, uid)
				delete(st.deleteTmplErr, ref)
				switch failKind {
				case 0:
					st.deleteActorErr[uid] = errors.New("transient golden actor delete error")
				case 1:
					st.deleteTagErr[uid] = errors.New("transient golden tag delete error")
				case 2:
					st.deleteTmplErr[ref] = errors.New("transient template delete error")
				}
				st.mu.Unlock()

				r.resumeFailures.mu.Lock()
				_, inBackoff := r.resumeFailures.m[ref]
				r.resumeFailures.mu.Unlock()
				wasHeld := ctrl.hasBlocked(uid)
				if inBackoff {
					reach.deleteInBackoff++
				}
				if wasHeld {
					reach.deleteWhileHeld++
				}

				pd := &pendingDelete{ref: ref, targetUID: uid, pre: pre, done: make(chan error, 1)}
				pendingDeletes = append(pendingDeletes, pd)
				go func() {
					_, derr := wf.DeleteActorTemplate(ctx, ref, pre)
					pd.done <- derr
				}()
				synctest.Wait()
				collectDeletes()
				// If no resume is holding the lease, delete must finish immediately
				// without waiting for golden backoff.
				if !wasHeld && !pd.finished {
					rt.Fatalf("DeleteActorTemplate(%s) blocked while no resume held the lease", ref)
				}
				if pd.finished && pd.err == nil && inBackoff && st.peekTemplate(ref) == nil && rapid.Bool().Draw(rt, "recreateNow") {
					next := newTmpl(ref, true, rapid.Bool().Draw(rt, "recreateProbe"))
					nextUID := next.GetMetadata().GetUid()
					nextMode := rlResumeMode(rapid.IntRange(0, 2).Draw(rt, "recreateMode"))
					ctrl.mu.Lock()
					ctrl.mode[nextUID] = nextMode
					ctrl.mu.Unlock()
					reach.recreateInBackoff++
					recreatedAt[nextUID] = time.Now()
					recreatedRef[nextUID] = ref
					recreatedEnabled[nextUID] = true
					st.putTemplate(next)
				}

			case "recreate_in_backoff":
				var cands []resources.ActorTemplateRef
				for _, ref := range refs {
					cur := st.peekTemplate(ref)
					if cur == nil || ctrl.hasBlocked(cur.GetMetadata().GetUid()) {
						continue
					}
					r.resumeFailures.mu.Lock()
					_, inBO := r.resumeFailures.m[ref]
					r.resumeFailures.mu.Unlock()
					if inBO {
						cands = append(cands, ref)
					}
				}
				if len(cands) == 0 {
					continue
				}
				ref := rapid.SampledFrom(cands).Draw(rt, "rbRef")
				nextProbe := rapid.Bool().Draw(rt, "rbProbe")
				nextMode := rlResumeMode(rapid.IntRange(0, 2).Draw(rt, "rbMode"))
				cur := st.peekTemplate(ref)
				oldUID := cur.GetMetadata().GetUid()
				intendedDelete[oldUID] = true
				oldUIDs[ref] = append(oldUIDs[ref], oldUID)
				st.mu.Lock()
				delete(st.deleteActorErr, oldUID)
				delete(st.deleteTagErr, oldUID)
				delete(st.deleteTmplErr, ref)
				st.mu.Unlock()
				if _, derr := wf.DeleteActorTemplate(ctx, ref, store.Precondition{UID: oldUID}); derr != nil {
					rt.Fatalf("recreate_in_backoff DeleteActorTemplate(%s): %v", ref, derr)
				}
				next := newTmpl(ref, true, nextProbe)
				nextUID := next.GetMetadata().GetUid()
				ctrl.mu.Lock()
				ctrl.mode[nextUID] = nextMode
				ctrl.mu.Unlock()
				reach.recreateInBackoff++
				recreatedAt[nextUID] = time.Now()
				recreatedRef[nextUID] = ref
				recreatedEnabled[nextUID] = true
				st.putTemplate(next)
				if ctrl.blockedCount() < workers {
					time.Sleep(resyncInterval + time.Second)
					synctest.Wait()
					collectDeletes()
					checkRecreated()
				}

			case "retry_delete":
				if len(failedDeletes) == 0 {
					continue
				}
				fd := failedDeletes[len(failedDeletes)-1]
				failedDeletes = failedDeletes[:len(failedDeletes)-1]
				st.mu.Lock()
				delete(st.deleteActorErr, fd.targetUID)
				delete(st.deleteTagErr, fd.targetUID)
				delete(st.deleteTmplErr, fd.ref)
				st.mu.Unlock()
				if ctrl.hasBlocked(fd.targetUID) {
					ctrl.releaseOne(fd.targetUID)
					synctest.Wait()
				}
				cur := st.peekTemplate(fd.ref)
				_, derr := wf.DeleteActorTemplate(ctx, fd.ref, fd.pre)
				if cur != nil && cur.GetMetadata().GetUid() == fd.targetUID && cur.GetMetadata().GetDeleteTime() != nil {
					if derr != nil {
						rt.Fatalf("retry DeleteActorTemplate(%s, %+v) failed: %v", fd.ref, fd.pre, derr)
					}
					reach.deleteRetryOK++
				} else if cur != nil && cur.GetMetadata().GetUid() != fd.targetUID {
					if derr == nil {
						rt.Fatalf("stale retry deleted recreated template %s", cur.GetMetadata().GetUid())
					}
					reach.staleDeleteBlock++
				}

			case "stale_delete":
				ref := rapid.SampledFrom(refs).Draw(rt, "ref")
				// Bias toward an already-marked, unblocked template to exercise
				// the UID guard in templateDeletePrecondition.
				for _, cand := range refs {
					if t := st.peekTemplate(cand); t != nil && t.GetMetadata().GetDeleteTime() != nil && !ctrl.hasBlocked(t.GetMetadata().GetUid()) {
						ref = cand
						break
					}
				}
				cur := st.peekTemplate(ref)
				if cur == nil {
					continue
				}
				staleUID := "uid-stale-0"
				for _, u := range oldUIDs[ref] {
					if u != cur.GetMetadata().GetUid() {
						staleUID = u
						break
					}
				}
				pre := store.Precondition{UID: staleUID, Version: 1}
				if _, derr := wf.DeleteActorTemplate(ctx, ref, pre); apierror.Code(derr) != codes.Aborted {
					rt.Fatalf("stale DeleteActorTemplate(%s, %+v) = %v, want Aborted", ref, pre, derr)
				}
				reach.staleDeleteBlock++
				if cur.GetMetadata().GetDeleteTime() != nil {
					reach.staleOnMarked++
				}

			case "advance":
				d := rapid.SampledFrom([]time.Duration{
					2 * time.Second, 5 * time.Second, 10 * time.Second,
					30 * time.Second, 95 * time.Second, 6 * time.Minute,
				}).Draw(rt, "d")
				// Step past one resync first so a long jump cannot mask a
				// recreated template waiting on the old UID's backoff timer.
				if len(recreatedAt) > 0 && d > resyncInterval+time.Second {
					step := resyncInterval + time.Second
					time.Sleep(step)
					synctest.Wait()
					collectDeletes()
					checkRecreated()
					d -= step
				}
				time.Sleep(d)
				synctest.Wait()
				collectDeletes()
				checkRecreated()

			case "failover":
				if rapid.IntRange(0, 2).Draw(rt, "doFailover") != 1 {
					continue
				}
				if st.revokeLeaderLease() {
					synctest.Wait()
					ctrl.mu.Lock()
					clear(ctrl.termCountingFails)
					clear(ctrl.termFailCount)
					clear(ctrl.lastFailEnd)
					clear(ctrl.recreatedInTerm)
					ctrl.mu.Unlock()
					st.mu.Lock()
					for uid := range st.deletedUIDs {
						deletedBeforeTerm[uid] = true
					}
					st.mu.Unlock()
					clear(termHadUID)
					for _, ref := range refs {
						if st.peekTemplate(ref) != nil {
							termHadUID[ref] = true
						}
					}
					// Advance past jittered leader retry interval (10s * 1.2).
					time.Sleep(15 * time.Second)
					synctest.Wait()
					now := time.Now()
					for uid := range recreatedAt {
						recreatedAt[uid] = now
					}
					reach.leaderFailover++
				}
			}

			checkInvariants()
		}

		// Quiesce: unblock all resumes, clear errors, finish pending deletes,
		// delete every remaining template, and advance past max backoff.
		st.clearErrors()
		ctrl.releaseAll()
		synctest.Wait()
		collectDeletes()
		unfinished := 0
		for _, pd := range pendingDeletes {
			if !pd.finished {
				unfinished++
			}
		}
		// Concurrent deletes waiting on the same key share an unjittered poll
		// interval, so each poll tick lets at least one waiter acquire the lease.
		for range unfinished + 2 {
			time.Sleep(templateDeleteLeasePoll)
			synctest.Wait()
			collectDeletes()
		}
		for _, pd := range pendingDeletes {
			if !pd.finished {
				rt.Fatalf("pending DeleteActorTemplate(%s) did not finish after releasing lease", pd.ref)
			}
		}

		for _, ref := range refs {
			if cur := st.peekTemplate(ref); cur != nil {
				intendedDelete[cur.GetMetadata().GetUid()] = true
				if _, derr := wf.DeleteActorTemplate(ctx, ref, store.Precondition{UID: cur.GetMetadata().GetUid()}); derr != nil {
					rt.Fatalf("cleanup DeleteActorTemplate(%s) failed: %v", ref, derr)
				}
			}
		}

		// Advance past the longest possible queued backoff timer so delayed
		// retries observe ErrNotFound and drop their tracking entries.
		time.Sleep(goldenRetryMaxDelay + 2*resyncInterval)
		synctest.Wait()

		r.resumeFailures.mu.Lock()
		failLeft := len(r.resumeFailures.m)
		r.resumeFailures.mu.Unlock()
		r.inFlight.mu.Lock()
		flightLeft := len(r.inFlight.m)
		r.inFlight.mu.Unlock()
		if failLeft != 0 || flightLeft != 0 {
			rt.Fatalf("leaked tracking entries at quiescence: resumeFailures=%d inFlight=%d", failLeft, flightLeft)
		}
		checkInvariants()
		if len(allUIDs) > 0 {
			reach.drainedToZero++
		}
		ctrl.mu.Lock()
		reach.transientRetry += ctrl.transientCount
		ctrl.mu.Unlock()

		cancel()
		synctest.Wait()
		st.mu.Lock()
		leasesLeft := len(st.leases)
		st.mu.Unlock()
		if leasesLeft != 0 {
			rt.Fatalf("leaked %d lease(s) after cancel", leasesLeft)
		}
	})

	t.Logf("reach: %+v", reach)
}

func (c *rlMultiGoldenControl) blockedCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, br := range c.blocked {
		if !br.done {
			n++
		}
	}
	return n
}
