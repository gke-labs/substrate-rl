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

// FORK-ONLY(substrate-rl): property-based and leak tests for snapshottracker lifecycle and space-pressure eviction.

package snapshottracker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.uber.org/goleak"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"k8s.io/utils/clock"
	"pgregory.net/rapid"

	"go.ate.dev/substrate/cmd/atelet/internal/actordirs"
	"go.ate.dev/substrate/cmd/atelet/internal/ateletpath"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/proto/ateletpb"
	"go.ate.dev/substrate/internal/resources"
	"go.ate.dev/substrate/internal/synctestrapid"
)

var errInjectedUpload = errors.New("injected upload failure")

const propReportGiveUpAfter = 3 * time.Minute

func silenceTrackerSlog(t *testing.T) {
	t.Helper()
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(prev) })
}

type uploadGate struct {
	actorUID string
	uuid     string
	ch       chan error
	once     sync.Once
	done     atomic.Bool
}

func (g *uploadGate) finish(err error) {
	g.once.Do(func() {
		g.ch <- err
		close(g.ch)
	})
}

type propStore struct {
	mu           sync.Mutex
	autoSucceed  bool
	durable      map[string]bool // snapshot UUID -> uploaded
	activeByUID  map[string]int
	activeTotal  int
	maxActive    int
	gates        []*uploadGate
	startedOrder []string
	violations   []string
	failSeqByUID map[string]uint64
}

func newPropStore() *propStore {
	return &propStore{
		durable:      make(map[string]bool),
		activeByUID:  make(map[string]int),
		failSeqByUID: make(map[string]uint64),
	}
}

func (s *propStore) UploadLocalSnapshot(ctx context.Context, actorUID string, ref SnapshotRef) (bool, error) {
	uuid := ref.uuid()
	s.mu.Lock()
	s.activeByUID[actorUID]++
	if s.activeByUID[actorUID] > 1 {
		s.violations = append(s.violations, fmt.Sprintf("concurrent UploadLocalSnapshot for %s (%d)", actorUID, s.activeByUID[actorUID]))
	}
	s.activeTotal++
	if s.activeTotal > s.maxActive {
		s.maxActive = s.activeTotal
	}
	s.startedOrder = append(s.startedOrder, actorUID)
	already := s.durable[uuid]
	auto := s.autoSucceed
	if !already && !localSnapExists(actorUID, uuid) {
		s.violations = append(s.violations, fmt.Sprintf("UploadLocalSnapshot(%s, %s): local snapshot missing and not durable", actorUID, uuid))
	}
	var g *uploadGate
	if !auto {
		g = &uploadGate{actorUID: actorUID, uuid: uuid, ch: make(chan error, 1)}
		s.gates = append(s.gates, g)
	}
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		s.activeByUID[actorUID]--
		s.activeTotal--
		s.mu.Unlock()
	}()

	if g != nil {
		defer g.done.Store(true)
		select {
		case err := <-g.ch:
			if err != nil {
				s.recordFail(actorUID)
				return false, err
			}
		case <-ctx.Done():
			s.recordFail(actorUID)
			return false, ctx.Err()
		}
	} else if err := ctx.Err(); err != nil {
		s.recordFail(actorUID)
		return false, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.durable[uuid] {
		return false, nil
	}
	s.durable[uuid] = true
	return true, nil
}

func (s *propStore) recordFail(actorUID string) {
	s.mu.Lock()
	s.failSeqByUID[actorUID]++
	s.mu.Unlock()
}

func (s *propStore) failSeq(actorUID string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failSeqByUID[actorUID]
}

func (s *propStore) markDurable(uuid string) {
	s.mu.Lock()
	s.durable[uuid] = true
	s.mu.Unlock()
}

func (s *propStore) isDurable(uuid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.durable[uuid]
}

func (s *propStore) pruneGates() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gates = slices.DeleteFunc(s.gates, func(g *uploadGate) bool { return g.done.Load() })
}

type reportRecord struct {
	seq      uint64
	actorUID string
	actor    resources.ActorRef
	state    *ateletpb.ActorSnapshotState
}

type reportGate struct {
	seq      uint64
	actorUID string
	ch       chan error
	once     sync.Once
	done     atomic.Bool
}

func (g *reportGate) finish(err error) {
	g.once.Do(func() {
		g.ch <- err
		close(g.ch)
	})
}

type propReporter struct {
	mu          sync.Mutex
	autoSucceed bool
	nextSeq     uint64
	gates       []*reportGate
	records     []reportRecord
	lastSeq     map[string]uint64
	lastAcked   map[string]reportRecord
}

func newPropReporter() *propReporter {
	return &propReporter{
		lastSeq:   make(map[string]uint64),
		lastAcked: make(map[string]reportRecord),
	}
}

func (r *propReporter) ReportActorSnapshotState(ctx context.Context, actorUID string, actor resources.ActorRef, st *ateletpb.ActorSnapshotState) error {
	r.mu.Lock()
	r.nextSeq++
	rec := reportRecord{
		seq:      r.nextSeq,
		actorUID: actorUID,
		actor:    actor,
		state:    proto.CloneOf(st),
	}
	r.records = append(r.records, rec)
	r.lastSeq[actorUID] = rec.seq
	if r.autoSucceed {
		err := ctx.Err()
		if err == nil {
			r.lastAcked[actorUID] = rec
		}
		r.mu.Unlock()
		return err
	}
	g := &reportGate{seq: rec.seq, actorUID: actorUID, ch: make(chan error, 1)}
	r.gates = append(r.gates, g)
	r.mu.Unlock()

	defer g.done.Store(true)
	select {
	case err := <-g.ch:
		if err == nil {
			r.mu.Lock()
			r.lastAcked[actorUID] = rec
			r.mu.Unlock()
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *propReporter) latestSeq(actorUID string) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastSeq[actorUID]
}

func (r *propReporter) pruneGates() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gates = slices.DeleteFunc(r.gates, func(g *reportGate) bool { return g.done.Load() })
}

func localSnapFile(actorUID, uuid string) string {
	return filepath.Join(ateletpath.LocalSnapshotDir(actorUID, uuid), "state.img")
}

func localSnapExists(actorUID, uuid string) bool {
	_, err := os.Stat(localSnapFile(actorUID, uuid))
	return err == nil
}

func writeLocalSnap(rt *rapid.T, actorUID, uuid string) {
	if err := os.MkdirAll(ateletpath.ActorPath(actorUID), 0o700); err != nil {
		rt.Fatalf("MkdirAll actor: %v", err)
	}
	dir := ateletpath.LocalSnapshotDir(actorUID, uuid)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		rt.Fatalf("MkdirAll snap: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.img"), []byte("snap-"+uuid), 0o600); err != nil {
		rt.Fatalf("WriteFile snap: %v", err)
	}
}

func makePropRef(actorUID string, gen int32, seq uint64, withURI bool, now time.Time) SnapshotRef {
	uuid := fmt.Sprintf("%s-g%d-%d", actorUID, gen, seq)
	var obj *ateletpb.ObjectStorage
	if withURI {
		obj = &ateletpb.ObjectStorage{SnapshotUri: "gs://test-bucket/actors/" + actorUID + "/snapshots/" + uuid}
	}
	return SnapshotRef{
		Snapshot: &ateletpb.Snapshot{
			SnapshotUuid: uuid,
			Generation:   gen,
			Fidelity:     ateletpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
			Object:       obj,
		},
		CommitTime: now,
		Actor:      resources.ActorRef{Atespace: "ns", Name: actorUID},
	}
}

type pendingRPC struct {
	kind         string // "start" or "detach"
	cancel       context.CancelFunc
	canceled     bool
	startFailSeq uint64
	done         chan struct{}
	end          func()
	err          error
}

type actorModel struct {
	exists         bool
	nextGen        int32
	latestUUID     string
	latestGen      int32
	latestHasURI   bool
	latestRef      SnapshotRef
	started        bool
	pinnedLocal    string // LatestLocal observed when BeginStart returned
	holdKind       holdKind
	endHold        func()
	pending        *pendingRPC
	populatedVol   bool
	lastDurable    int32
	lastLocal      int32
	awaitingRetry  bool
	retryAfterSeq  uint64
	reportNotFound bool
}

type trackerMachine struct {
	bt            *testing.T
	reach         map[string]int
	uids          []string
	watermark     float64
	uploadWorkers int
	detachWorkers int
	uploadDelay   time.Duration
	detachDelay   time.Duration
	withReporter  bool

	store          *propStore
	reporter       *propReporter
	checkedReports int
	tr             *Tracker
	cancelTr       context.CancelFunc
	seq            uint64

	usageMu    sync.Mutex
	usageRatio float64
	usageErr   error

	models map[string]*actorModel
}

func newTrackerMachine(bt *testing.T, rt *rapid.T, reach map[string]int) *trackerMachine {
	useTempNodeDirs(bt)
	wm := rapid.SampledFrom([]float64{0.5, 0.8, 0.99, 0, -0.5, 1.5}).Draw(rt, "watermark")
	uw := rapid.IntRange(1, 2).Draw(rt, "uploadWorkers")
	dw := rapid.SampledFrom([]int{1, 1, 2}).Draw(rt, "detachWorkers")
	withRep := rapid.SampledFrom([]bool{true, true, true, false}).Draw(rt, "withReporter")

	uids := []string{"actor-0", "actor-1", "actor-2", "actor-3", "actor-4", "actor-5"}
	models := make(map[string]*actorModel, len(uids))
	for _, u := range uids {
		models[u] = &actorModel{nextGen: 1}
	}
	m := &trackerMachine{
		bt:            bt,
		reach:         reach,
		uids:          uids,
		watermark:     wm,
		uploadWorkers: uw,
		detachWorkers: dw,
		uploadDelay:   20 * time.Second,
		detachDelay:   2 * time.Minute,
		withReporter:  withRep,
		store:         newPropStore(),
		models:        models,
	}
	if withRep {
		m.reporter = newPropReporter()
	}
	m.startTracker()
	bt.Cleanup(m.cleanup)
	return m
}

func (m *trackerMachine) startTracker() {
	ctx, cancel := context.WithCancel(context.Background())
	opts := []Option{
		WithBootCheck(localSnapExists),
		WithUploadDelay(m.uploadDelay),
		WithDetachDelay(m.detachDelay),
		WithUploadTimeout(30 * time.Second),
		WithUploadWorkers(m.uploadWorkers),
		WithDetachWorkers(m.detachWorkers),
		WithDetachHighWatermark(m.watermark),
		WithSpacePressureInterval(30 * time.Second),
		WithReportGiveUpAfter(propReportGiveUpAfter),
		withSpaceUsageFunc(func() (float64, error) {
			m.usageMu.Lock()
			defer m.usageMu.Unlock()
			return m.usageRatio, m.usageErr
		}),
	}
	if m.reporter != nil {
		opts = append(opts, WithReporter(m.reporter), WithReportWorkers(1))
	}
	tr := New(ctx, m.store, clock.RealClock{}, opts...)
	tr.reporting.startupJitter = 0
	tr.Start()
	m.tr = tr
	m.cancelTr = cancel
}

func (m *trackerMachine) stopTracker() {
	for _, am := range m.models {
		if am.pending != nil {
			am.pending.cancel()
		}
	}
	if m.cancelTr != nil {
		m.cancelTr()
		_ = m.tr.Wait(context.Background())
		m.cancelTr = nil
	}
	synctest.Wait()
	for _, am := range m.models {
		if am.pending != nil {
			<-am.pending.done
			if am.pending.kind == "start" && am.pending.err == nil && am.pending.end != nil {
				am.started = true
				am.pinnedLocal = uuidOf(m.tr.State(m.uidOf(am)).GetLatestLocal())
				am.pending.end()
			}
			am.pending = nil
		}
		if am.endHold != nil {
			am.endHold()
			am.endHold = nil
			am.holdKind = holdNone
		}
	}
	m.store.pruneGates()
	if m.reporter != nil {
		m.reporter.pruneGates()
	}
}

func (m *trackerMachine) uidOf(target *actorModel) string {
	for u, am := range m.models {
		if am == target {
			return u
		}
	}
	return ""
}

func (m *trackerMachine) cleanup() {
	m.stopTracker()
}

func (m *trackerMachine) setPopulatedVol(rt *rapid.T, uid string, on bool) {
	volDir := filepath.Join(ateletpath.ExternalVolumeMountsDir(uid), "ext")
	if on {
		if err := os.MkdirAll(volDir, 0o700); err != nil {
			rt.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(volDir, "busy"), []byte("1"), 0o600); err != nil {
			rt.Fatal(err)
		}
	} else {
		_ = os.RemoveAll(volDir)
		_ = os.Remove(ateletpath.ExternalVolumeMountsDir(uid))
	}
	m.models[uid].populatedVol = on
}

func (m *trackerMachine) reap(rt *rapid.T) {
	synctest.Wait()
	m.store.pruneGates()
	if m.reporter != nil {
		m.reporter.pruneGates()
	}
	for _, uid := range m.uids {
		am := m.models[uid]
		if am.awaitingRetry && m.reporter != nil && m.reporter.latestSeq(uid) > am.retryAfterSeq {
			am.awaitingRetry = false
		}
		if am.pending == nil {
			continue
		}
		select {
		case <-am.pending.done:
			p := am.pending
			am.pending = nil
			switch p.kind {
			case "start":
				if p.err == nil {
					am.started = true
					am.pinnedLocal = uuidOf(m.tr.State(uid).GetLatestLocal())
					am.holdKind = holdStart
					am.endHold = p.end
				} else if !errors.Is(p.err, context.Canceled) {
					rt.Fatalf("BeginStart(%s) unexpected error: %v", uid, p.err)
				}
			case "detach":
				st := m.tr.State(uid)
				switch {
				case p.canceled:
					if !errors.Is(p.err, context.Canceled) {
						rt.Fatalf("canceled Detach(%s) = %v, want context.Canceled", uid, p.err)
					}
				case p.err == nil:
					if st.GetLatestLocal() != nil {
						rt.Fatalf("Detach(%s) returned nil with LatestLocal=%s", uid, uuidOf(st.GetLatestLocal()))
					}
					if am.populatedVol {
						rt.Fatalf("Detach(%s) returned nil while external volume is populated", uid)
					}
					if am.latestHasURI && !m.store.isDurable(am.latestUUID) {
						rt.Fatalf("Detach(%s) returned nil before %s was durable", uid, am.latestUUID)
					}
				case am.started && st.GetLatestLocal() != nil:
					if apierror.Code(p.err) != codes.Aborted {
						rt.Fatalf("Detach(%s) on started actor = %v, want Aborted", uid, p.err)
					}
				case !am.latestHasURI:
					if apierror.Code(p.err) != codes.FailedPrecondition {
						rt.Fatalf("Detach(%s) without URI = %v, want FailedPrecondition", uid, p.err)
					}
				case am.populatedVol && m.store.isDurable(am.latestUUID) && strings.Contains(p.err.Error(), "while removing volume dir"):
				case m.store.failSeq(uid) > p.startFailSeq && (errors.Is(p.err, errInjectedUpload) || errors.Is(p.err, context.DeadlineExceeded) || status.Code(p.err) == codes.DeadlineExceeded || apierror.Code(p.err) == codes.DeadlineExceeded):
				default:
					rt.Fatalf("Detach(%s) unexpected error: %v (started=%v hasURI=%v popVol=%v)", uid, p.err, am.started, am.latestHasURI, am.populatedVol)
				}
			}
		default:
		}
	}
}

func (m *trackerMachine) isDetaching(uid string) bool {
	m.tr.lock(uid)
	defer m.tr.unlock(uid)
	a := m.tr.findLocked(uid)
	return a != nil && a.runningDetach() != nil
}

func (m *trackerMachine) hasOp(uid string) bool {
	m.tr.lock(uid)
	defer m.tr.unlock(uid)
	a := m.tr.findLocked(uid)
	return a != nil && a.op != nil
}

func (m *trackerMachine) stepCheckpoint(rt *rapid.T) {
	var uid string
	if rapid.Bool().Draw(rt, "reuseActor") {
		uid = m.pickIdleExisting(rt, func(u string) bool { return !m.isDetaching(u) })
	}
	if uid == "" {
		uid = rapid.SampledFrom(m.uids).Draw(rt, "uid")
	}
	am := m.models[uid]
	if am.pending != nil || am.holdKind != holdNone || m.isDetaching(uid) {
		return
	}
	immediate := rapid.IntRange(0, 3).Draw(rt, "immediate") == 0
	keepLocal := !immediate || rapid.IntRange(0, 2).Draw(rt, "keepLocal") != 0
	withURI := immediate || rapid.IntRange(0, 7).Draw(rt, "withURI") != 0
	keepHold := rapid.IntRange(0, 3).Draw(rt, "keepHold") == 0

	m.seq++
	gen := am.nextGen
	am.nextGen++
	ref := makePropRef(uid, gen, m.seq, withURI, time.Now())
	mode := ateletpb.UploadMode_UPLOAD_MODE_DEFERRED
	if immediate {
		mode = ateletpb.UploadMode_UPLOAD_MODE_IMMEDIATE
	}
	committed, end, err := m.tr.BeginCheckpoint(context.Background(), uid, ref.Snapshot, mode)
	if err != nil || committed {
		if end != nil {
			end()
		}
		rt.Fatalf("BeginCheckpoint(%s, gen=%d) = (committed=%v, err=%v)", uid, gen, committed, err)
	}
	holdTransferred := false
	endOnce := sync.OnceFunc(end)
	defer func() {
		if !holdTransferred {
			endOnce()
		}
	}()
	if err := os.MkdirAll(ateletpath.ActorPath(uid), 0o700); err != nil {
		rt.Fatal(err)
	}

	if immediate {
		m.reach["ckptImmediate"]++
		m.store.markDurable(ref.uuid())
		dur := ref
		dur.UploadTime = time.Now()
		m.tr.CommitDurable(uid, dur)
		if keepLocal {
			writeLocalSnap(rt, uid, ref.uuid())
			m.tr.CommitLocal(uid, ref)
		} else {
			m.setPopulatedVol(rt, uid, false)
			if err := actordirs.RemoveActorFilesExceptState(uid); err != nil {
				rt.Fatalf("RemoveActorFilesExceptState: %v", err)
			}
		}
	} else {
		m.reach["ckptDeferred"]++
		if !withURI {
			m.reach["ckptNoURI"]++
		}
		writeLocalSnap(rt, uid, ref.uuid())
		m.tr.CommitLocal(uid, ref)
	}
	if err := PruneLocalCheckpoints(context.Background(), uid, m.tr.LocalSnapshotsToKeep(uid)...); err != nil {
		rt.Fatalf("PruneLocalCheckpoints: %v", err)
	}

	am.exists = true
	am.latestUUID = ref.uuid()
	am.latestGen = gen
	am.latestHasURI = withURI
	am.latestRef = ref
	am.started = false
	am.pinnedLocal = ""
	am.lastLocal = gen
	am.awaitingRetry = false
	am.reportNotFound = false
	if immediate {
		am.lastDurable = gen
	}
	if keepHold {
		holdTransferred = true
		am.endHold = endOnce
		if immediate {
			am.holdKind = holdDurable
		} else {
			am.holdKind = holdCheckpoint
		}
	} else {
		endOnce()
	}
	m.reap(rt)
}

func (m *trackerMachine) pickIdleExisting(rt *rapid.T, prefer func(string) bool) string {
	var pref, all []string
	for _, u := range m.uids {
		am := m.models[u]
		if !am.exists || am.pending != nil || am.holdKind != holdNone {
			continue
		}
		all = append(all, u)
		if prefer != nil && prefer(u) {
			pref = append(pref, u)
		}
	}
	if len(pref) > 0 && rapid.SampledFrom([]bool{true, true, true, false}).Draw(rt, "pickPref") {
		return rapid.SampledFrom(pref).Draw(rt, "uid")
	}
	if len(all) == 0 {
		return ""
	}
	return rapid.SampledFrom(all).Draw(rt, "uid")
}

func (m *trackerMachine) stepCheckpointRetryOrStale(rt *rapid.T) {
	uid := m.pickIdleExisting(rt, func(u string) bool { return m.models[u].latestGen > 1 && !m.isDetaching(u) })
	if uid == "" || m.isDetaching(uid) {
		return
	}
	am := m.models[uid]
	st := m.tr.State(uid)
	if st.GetLatestLocal() == nil && st.GetLatestDurable() == nil {
		return
	}
	mode := rapid.SampledFrom([]ateletpb.UploadMode{
		ateletpb.UploadMode_UPLOAD_MODE_DEFERRED,
		ateletpb.UploadMode_UPLOAD_MODE_IMMEDIATE,
	}).Draw(rt, "retryMode")
	if rapid.Bool().Draw(rt, "stale") {
		staleGen := am.latestGen
		if am.latestGen > 1 && rapid.Bool().Draw(rt, "olderGen") {
			staleGen = am.latestGen - 1
		}
		m.seq++
		stale := makePropRef(uid, staleGen, m.seq, true, time.Now())
		_, end, err := m.tr.BeginCheckpoint(context.Background(), uid, stale.Snapshot, mode)
		if end != nil {
			end()
		}
		if s, ok := apierror.FromError(err); !ok || s.Code() != codes.Aborted {
			rt.Fatalf("stale BeginCheckpoint(%s, gen=%d, latest=%d) = %v, want Aborted", uid, staleGen, am.latestGen, err)
		}
		m.reach["ckptStale"]++
		return
	}
	committed, end, err := m.tr.BeginCheckpoint(context.Background(), uid, am.latestRef.Snapshot, mode)
	if err != nil || !committed {
		if end != nil {
			end()
		}
		rt.Fatalf("retry BeginCheckpoint(%s, mode=%v) = (committed=%v, err=%v), want committed=true", uid, mode, committed, err)
	}
	got := m.tr.CommittedCheckpointState(uid)
	end()
	if uuidOf(got.GetLatestLocal()) != uuidOf(st.GetLatestLocal()) || uuidOf(got.GetLatestDurable()) != uuidOf(st.GetLatestDurable()) {
		rt.Fatalf("CommittedCheckpointState(%s) = (local=%q durable=%q), want (local=%q durable=%q)",
			uid, uuidOf(got.GetLatestLocal()), uuidOf(got.GetLatestDurable()),
			uuidOf(st.GetLatestLocal()), uuidOf(st.GetLatestDurable()))
	}
	if uuidOf(got.GetLatestLocal()) != am.latestUUID && uuidOf(got.GetLatestDurable()) != am.latestUUID {
		rt.Fatalf("CommittedCheckpointState(%s) missing latest %s (local=%q durable=%q)",
			uid, am.latestUUID, uuidOf(got.GetLatestLocal()), uuidOf(got.GetLatestDurable()))
	}
	if got.GetLatestLocal() != nil {
		am.awaitingRetry = false
	}
	m.reach["ckptRetry"]++
	m.reap(rt)
}

func (m *trackerMachine) stepBeginStart(rt *rapid.T) {
	uid := m.pickIdleExisting(rt, m.isDetaching)
	if uid == "" {
		return
	}
	am := m.models[uid]
	if m.isDetaching(uid) {
		m.reach["startVsDetach"]++
	}
	m.reach["beginStart"]++
	ctx, cancel := context.WithCancel(context.Background())
	p := &pendingRPC{kind: "start", cancel: cancel, done: make(chan struct{})}
	am.pending = p
	go func() {
		defer close(p.done)
		p.end, p.err = m.tr.BeginStart(ctx, uid)
	}()
	m.reap(rt)
}

func (m *trackerMachine) stepEndHold(rt *rapid.T) {
	var held []string
	for _, u := range m.uids {
		if m.models[u].endHold != nil {
			held = append(held, u)
		}
	}
	if len(held) == 0 {
		return
	}
	uid := rapid.SampledFrom(held).Draw(rt, "uid")
	am := m.models[uid]
	end := am.endHold
	am.endHold = nil
	am.holdKind = holdNone
	end()
	m.reap(rt)
}

func (m *trackerMachine) stepPromote(rt *rapid.T) {
	uid := m.pickIdleExisting(rt, func(u string) bool { return m.models[u].latestHasURI && !m.hasOp(u) })
	if uid == "" {
		return
	}
	am := m.models[uid]
	if !am.exists || !am.latestHasURI || am.pending != nil || am.holdKind != holdNone || m.hasOp(uid) {
		return
	}
	st := m.tr.State(uid)
	tracked := st.GetLatestLocal() != nil || st.GetLatestDurable() != nil
	wantAlready := tracked && m.store.isDurable(am.latestUUID)
	already, end, err := m.tr.BeginPromote(context.Background(), uid, am.latestRef)
	if err != nil {
		rt.Fatalf("BeginPromote(%s): %v", uid, err)
	}
	if already != wantAlready {
		end()
		rt.Fatalf("BeginPromote(%s, %s) alreadyDurable = %v, want %v (tracked=%v storeDurable=%v)",
			uid, am.latestUUID, already, wantAlready, tracked, m.store.isDurable(am.latestUUID))
	}
	if !already {
		m.store.markDurable(am.latestUUID)
		ref := am.latestRef
		ref.UploadTime = time.Now()
		m.tr.CommitPromoted(uid, ref)
		am.lastDurable = am.latestGen
		if st.GetLatestLocal() != nil {
			am.awaitingRetry = false
		}
	}
	end()
	m.reach["promote"]++
	m.reap(rt)
}

func (m *trackerMachine) stepDetachRPC(rt *rapid.T) {
	uid := m.pickIdleExisting(rt, func(u string) bool { return !m.models[u].started && m.models[u].latestHasURI })
	if uid == "" {
		return
	}
	am := m.models[uid]
	m.reach["detachRPC"]++
	ctx, cancel := context.WithCancel(context.Background())
	p := &pendingRPC{kind: "detach", cancel: cancel, startFailSeq: m.store.failSeq(uid), done: make(chan struct{})}
	am.pending = p
	go func() {
		defer close(p.done)
		_, p.err = m.tr.Detach(ctx, uid)
	}()
	m.reap(rt)
	if am.pending != nil && rapid.SampledFrom([]bool{true, true, true, false}).Draw(rt, "cancelDetach") {
		m.reach["detachCancel"]++
		am.pending.canceled = true
		am.pending.cancel()
		m.reap(rt)
	}
}

func (m *trackerMachine) stepTerminate(rt *rapid.T) {
	uid := m.pickIdleExisting(rt, m.hasOp)
	if uid == "" {
		return
	}
	am := m.models[uid]
	if m.hasOp(uid) {
		m.reach["terminateVsOp"]++
	}
	abort := rapid.IntRange(0, 3).Draw(rt, "abortTerm") == 0
	endOnce := sync.OnceFunc(m.tr.BeginTerminate(uid))
	defer endOnce()
	if abort {
		endOnce()
		m.reap(rt)
		return
	}
	m.setPopulatedVol(rt, uid, false)
	if err := m.tr.Forget(uid); err != nil {
		rt.Fatalf("Forget(%s): %v", uid, err)
	}
	if err := PruneLocalCheckpoints(context.Background(), uid); err != nil {
		rt.Fatalf("PruneLocalCheckpoints(%s): %v", uid, err)
	}
	if err := actordirs.RemoveActorDirs(uid); err != nil {
		rt.Fatalf("RemoveActorDirs(%s): %v", uid, err)
	}
	endOnce()
	m.models[uid] = &actorModel{nextGen: am.nextGen}
	m.reach["terminate"]++
	m.reap(rt)
}

func (m *trackerMachine) stepFinishUpload(rt *rapid.T) {
	m.store.mu.Lock()
	n := len(m.store.gates)
	m.store.mu.Unlock()
	if n == 0 {
		return
	}
	idx := rapid.IntRange(0, n-1).Draw(rt, "upIdx")
	outcome := rapid.SampledFrom([]int{0, 1, 0, 2, 3}).Draw(rt, "upOutcome")
	m.store.mu.Lock()
	g := m.store.gates[idx]
	m.store.gates = slices.Delete(m.store.gates, idx, idx+1)
	m.store.mu.Unlock()

	switch outcome {
	case 0, 1:
		m.reach["uploadOK"]++
		g.finish(nil)
	case 2:
		m.reach["uploadFail"]++
		g.finish(errInjectedUpload)
	case 3:
		m.reach["uploadFail"]++
		g.finish(status.Error(codes.DeadlineExceeded, "injected upload timeout"))
	}
	m.reap(rt)
}

func (m *trackerMachine) stepFinishReport(rt *rapid.T) {
	if m.reporter == nil {
		return
	}
	m.reporter.mu.Lock()
	n := len(m.reporter.gates)
	m.reporter.mu.Unlock()
	if n == 0 {
		return
	}
	idx := rapid.IntRange(0, n-1).Draw(rt, "repIdx")
	outcome := rapid.SampledFrom([]int{0, 2, 1, 3, 4}).Draw(rt, "repOutcome")
	notFound := outcome == 4 && rapid.Bool().Draw(rt, "notFound")
	m.reporter.mu.Lock()
	g := m.reporter.gates[idx]
	m.reporter.gates = slices.Delete(m.reporter.gates, idx, idx+1)
	m.reporter.mu.Unlock()

	m.tr.lock(g.actorUID)
	var dueSince time.Time
	if a := m.tr.findLocked(g.actorUID); a != nil {
		dueSince = a.ReportDueSince
	}
	m.tr.unlock(g.actorUID)
	now := time.Now()
	retryable := false
	switch outcome {
	case 0, 1:
		m.reach["reportOK"]++
		g.finish(nil)
	case 2:
		m.reach["reportRetry"]++
		retryable = true
		g.finish(status.Error(codes.Unavailable, "ateapi down"))
	case 3:
		m.reach["reportRetry"]++
		retryable = true
		g.finish(status.Error(codes.Aborted, "conflict"))
	case 4:
		if notFound {
			m.models[g.actorUID].reportNotFound = true
			g.finish(status.Error(codes.NotFound, "gone"))
		} else {
			g.finish(status.Error(codes.FailedPrecondition, "refused"))
		}
	}
	m.reap(rt)
	if retryable && !dueSince.IsZero() && now.Before(dueSince.Add(propReportGiveUpAfter)) {
		m.tr.lock(g.actorUID)
		a := m.tr.findLocked(g.actorUID)
		stillDue := a != nil && !a.ReportDueSince.IsZero()
		m.tr.unlock(g.actorUID)
		if !stillDue {
			rt.Fatalf("retryable report failure dropped pending report for %s (dueSince=%v now=%v)", g.actorUID, dueSince, now)
		}
		if m.reporter.latestSeq(g.actorUID) == g.seq {
			am := m.models[g.actorUID]
			am.awaitingRetry = true
			am.retryAfterSeq = g.seq
		}
	}
}

func (m *trackerMachine) stepSpacePressure(rt *rapid.T) {
	// NaN is excluded here and reproduced in rl_bug_repro_test.go because
	// checkSpacePressure triggers eviction on NaN.
	var ratio float64
	var uerr error
	switch rapid.SampledFrom([]int{3, 4, 5, 6, 0, 1, 2, 4}).Draw(rt, "usageKind") {
	case 0:
		ratio = -0.1
	case 1:
		ratio = 0.0
	case 2:
		ratio = m.watermark - 0.01
	case 3:
		ratio = m.watermark
	case 4:
		ratio = 1.0
	case 5:
		ratio = 1.5
	case 6:
		if rapid.Bool().Draw(rt, "enoent") {
			uerr = os.ErrNotExist
		} else {
			uerr = errors.New("statfs failed")
		}
		m.reach["pressureErr"]++
	}
	m.usageMu.Lock()
	m.usageRatio = ratio
	m.usageErr = uerr
	m.usageMu.Unlock()

	type actorSnap struct {
		tracked    bool
		hasLocal   bool
		detachAt   time.Time
		retryAt    time.Time
		hasOp      bool
		runningDet bool
	}
	snapshot := func(uid string) actorSnap {
		m.tr.lock(uid)
		defer m.tr.unlock(uid)
		a := m.tr.findLocked(uid)
		if a == nil {
			return actorSnap{}
		}
		return actorSnap{
			tracked:    true,
			hasLocal:   a.LatestLocal != nil,
			detachAt:   a.DetachAt,
			retryAt:    a.retryAt,
			hasOp:      a.op != nil,
			runningDet: a.op != nil && a.op.kind == opDetach,
		}
	}

	now := time.Now()
	inFlight := 0
	var cands []detachCandidate
	before := make(map[string]actorSnap, len(m.uids))
	for _, uid := range m.uids {
		s := snapshot(uid)
		before[uid] = s
		am := m.models[uid]
		if s.runningDet {
			inFlight++
			continue
		}
		// Derive eligibility from the model without calling detachScheduled or detachDueLocked.
		parkedEligible := am.exists && !am.started && am.latestHasURI && am.holdKind == holdNone && s.hasLocal && !s.hasOp
		if !parkedEligible {
			continue
		}
		if s.detachAt.IsZero() {
			rt.Fatalf("parked eligible actor %s has zero DetachAt", uid)
		}
		if s.retryAt.After(now) {
			continue
		}
		if !s.detachAt.After(now) {
			inFlight++
		} else {
			cands = append(cands, detachCandidate{uid: uid, due: s.detachAt})
		}
	}
	slices.SortFunc(cands, func(a, b detachCandidate) int {
		if c := a.due.Compare(b.due); c != 0 {
			return c
		}
		return cmp.Compare(a.uid, b.uid)
	})
	wantExpedite := make(map[string]bool)
	if m.watermark > 0 && uerr == nil && ratio >= m.watermark {
		limit := max(1, 4*m.detachWorkers) - inFlight
		for i := 0; i < len(cands) && i < limit; i++ {
			wantExpedite[cands[i].uid] = true
		}
	}

	m.tr.checkSpacePressure()
	m.reap(rt)

	for _, uid := range m.uids {
		b := before[uid]
		a := snapshot(uid)
		moved := a.tracked != b.tracked || a.hasLocal != b.hasLocal || a.runningDet != b.runningDet || !a.detachAt.Equal(b.detachAt)
		if wantExpedite[uid] && !moved {
			rt.Fatalf("space pressure (wm=%v ratio=%v) did not expedite oldest eligible %s", m.watermark, ratio, uid)
		}
		if !wantExpedite[uid] && moved {
			rt.Fatalf("space pressure (wm=%v ratio=%v err=%v) unexpectedly moved %s (before=%+v after=%+v)",
				m.watermark, ratio, uerr, uid, b, a)
		}
	}
	if len(wantExpedite) > 0 {
		m.reach["pressureExpedite"]++
	}
}

func (m *trackerMachine) stepToggleVolume(rt *rapid.T) {
	uid := m.pickIdleExisting(rt, func(u string) bool {
		return m.models[u].populatedVol || m.tr.State(u).GetLatestLocal() != nil
	})
	if uid == "" {
		return
	}
	am := m.models[uid]
	if _, err := os.Stat(ateletpath.ActorPath(uid)); err != nil {
		return
	}
	if !am.populatedVol && m.tr.State(uid).GetLatestLocal() == nil {
		return
	}
	m.setPopulatedVol(rt, uid, !am.populatedVol)
	if am.populatedVol {
		m.reach["populatedVol"]++
	}
}

func (m *trackerMachine) stepAdvanceClock(rt *rapid.T) {
	delta := rapid.SampledFrom([]time.Duration{
		time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute,
	}).Draw(rt, "delta")
	time.Sleep(delta)
	m.reap(rt)
}

func (m *trackerMachine) stepRestart(rt *rapid.T) {
	m.stopTracker()
	m.startTracker()
	m.reach["restart"]++
	m.reap(rt)
}

func (m *trackerMachine) checkInvariants(rt *rapid.T) {
	m.store.mu.Lock()
	violations := slices.Clone(m.store.violations)
	m.store.mu.Unlock()
	if len(violations) > 0 {
		rt.Fatalf("store violations: %v", violations)
	}
	if m.reporter != nil {
		m.reporter.mu.Lock()
		newRecs := slices.Clone(m.reporter.records[m.checkedReports:])
		m.checkedReports = len(m.reporter.records)
		m.reporter.mu.Unlock()
		for _, rec := range newRecs {
			wantActor := resources.ActorRef{Atespace: "ns", Name: rec.actorUID}
			if rec.actor != wantActor {
				rt.Fatalf("report for %s sent actor %+v, want %+v", rec.actorUID, rec.actor, wantActor)
			}
			d := rec.state.GetLatestDurable().GetSnapshot()
			if d == nil || d.GetSnapshotUuid() == "" {
				rt.Fatalf("report for %s sent empty LatestDurable: %v", rec.actorUID, rec.state)
			}
			if !strings.HasPrefix(d.GetSnapshotUuid(), rec.actorUID+"-") || !m.store.isDurable(d.GetSnapshotUuid()) {
				rt.Fatalf("report for %s sent unexpected LatestDurable %q", rec.actorUID, d.GetSnapshotUuid())
			}
			am := m.models[rec.actorUID]
			if am.exists && (d.GetGeneration() < 1 || d.GetGeneration() > am.latestGen) {
				rt.Fatalf("report for %s sent LatestDurable gen %d outside [1, %d]", rec.actorUID, d.GetGeneration(), am.latestGen)
			}
			if l := rec.state.GetLatestLocal().GetSnapshot(); l != nil {
				if !strings.HasPrefix(l.GetSnapshotUuid(), rec.actorUID+"-") {
					rt.Fatalf("report for %s sent unexpected LatestLocal %q", rec.actorUID, l.GetSnapshotUuid())
				}
				if am.exists && (l.GetGeneration() < 1 || l.GetGeneration() > am.latestGen) {
					rt.Fatalf("report for %s sent LatestLocal gen %d outside [1, %d]", rec.actorUID, l.GetGeneration(), am.latestGen)
				}
			}
		}
	}

	// Bounded queues.
	for k, q := range m.tr.queues {
		if q.Len() > len(m.uids) {
			rt.Fatalf("queue %d len = %d > %d actors", k, q.Len(), len(m.uids))
		}
	}
	if m.tr.reporting.queue.Len() > len(m.uids) {
		rt.Fatalf("report queue len = %d > %d actors", m.tr.reporting.queue.Len(), len(m.uids))
	}

	now := time.Now()
	for _, uid := range m.uids {
		am := m.models[uid]
		m.tr.lock(uid)
		a := m.tr.findLocked(uid)
		var st *ateletpb.ActorSnapshotState
		var retryAt, detachAt time.Time
		var runningDet bool
		if a != nil {
			st = m.tr.stateLocked(a)
			retryAt = a.retryAt
			detachAt = a.DetachAt
			runningDet = a.runningDetach() != nil
		}
		m.tr.unlock(uid)

		if !am.exists {
			if a != nil {
				rt.Fatalf("forgotten actor %s still tracked", uid)
			}
			if _, err := os.Stat(ateletpath.ActorPath(uid)); !errors.Is(err, os.ErrNotExist) {
				rt.Fatalf("forgotten actor %s still has ActorPath", uid)
			}
			if _, err := os.Stat(ateletpath.ActorSnapshotPath(uid)); !errors.Is(err, os.ErrNotExist) {
				rt.Fatalf("forgotten actor %s still has ActorSnapshotPath", uid)
			}
			if m.tr.retries.NumRequeues(uid) != 0 || m.tr.reporting.retries.NumRequeues(uid) != 0 {
				rt.Fatalf("forgotten actor %s kept retry state", uid)
			}
			continue
		}

		if retryAt.After(now) && retryAt.Sub(now) > maxSnapshotRetryDelay {
			rt.Fatalf("actor %s retry backoff %v exceeds max %v", uid, retryAt.Sub(now), maxSnapshotRetryDelay)
		}

		// No data loss: an un-uploaded latest snapshot must remain tracked and on disk.
		if !m.store.isDurable(am.latestUUID) {
			if st == nil || uuidOf(st.GetLatestLocal()) != am.latestUUID {
				rt.Fatalf("DATA LOSS: actor %s un-uploaded latest %s missing from LatestLocal (%q)",
					uid, am.latestUUID, uuidOf(st.GetLatestLocal()))
			}
			if !localSnapExists(uid, am.latestUUID) {
				rt.Fatalf("DATA LOSS: actor %s un-uploaded latest %s deleted from disk", uid, am.latestUUID)
			}
		}

		// No detach of a started/pinned actor.
		if am.started {
			if !detachAt.IsZero() || runningDet {
				rt.Fatalf("started actor %s has detachAt=%v runningDetach=%v", uid, detachAt, runningDet)
			}
			if am.pinnedLocal != "" {
				if st == nil || uuidOf(st.GetLatestLocal()) != am.pinnedLocal {
					rt.Fatalf("pinned snapshot %s of started actor %s was cleared (got %q)",
						am.pinnedLocal, uid, uuidOf(st.GetLatestLocal()))
				}
				if !localSnapExists(uid, am.pinnedLocal) {
					rt.Fatalf("pinned snapshot %s of started actor %s was deleted from disk", am.pinnedLocal, uid)
				}
			}
		}

		// No detach while any hold is active (except Terminate, which runs synchronously here).
		if am.holdKind != holdNone && runningDet {
			rt.Fatalf("actor %s is detaching while held (%v)", uid, am.holdKind)
		}

		// A populated external volume mount must never be deleted through, and
		// detach must keep LatestLocal until cleanup succeeds.
		if am.populatedVol {
			busy := filepath.Join(ateletpath.ExternalVolumeMountsDir(uid), "ext", "busy")
			if _, err := os.Stat(busy); err != nil {
				rt.Fatalf("actor %s populated external volume was removed: %v", uid, err)
			}
			if st == nil || st.GetLatestLocal() == nil {
				rt.Fatalf("actor %s cleared LatestLocal while external volume is populated", uid)
			}
		}

		// Monotonic generations while tracked.
		if st != nil {
			if d := st.GetLatestDurable(); d != nil {
				g := d.GetSnapshot().GetGeneration()
				if !m.store.isDurable(d.GetSnapshot().GetSnapshotUuid()) {
					rt.Fatalf("actor %s reports LatestDurable %s not in store", uid, d.GetSnapshot().GetSnapshotUuid())
				}
				if g < am.lastDurable {
					rt.Fatalf("actor %s LatestDurable generation decreased %d -> %d", uid, am.lastDurable, g)
				}
				am.lastDurable = g
			}
			if l := st.GetLatestLocal(); l != nil {
				g := l.GetSnapshot().GetGeneration()
				if g < am.lastLocal {
					rt.Fatalf("actor %s LatestLocal generation decreased %d -> %d", uid, am.lastLocal, g)
				}
				am.lastLocal = g
			}
		}
	}
}

func (m *trackerMachine) quiesce(rt *rapid.T) {
	for _, uid := range m.uids {
		if m.models[uid].populatedVol {
			m.setPopulatedVol(rt, uid, false)
		}
	}
	m.store.mu.Lock()
	m.store.autoSucceed = true
	ugs := m.store.gates
	m.store.gates = nil
	m.store.mu.Unlock()
	for _, g := range ugs {
		g.finish(nil)
	}
	if m.reporter != nil {
		m.reporter.mu.Lock()
		m.reporter.autoSucceed = true
		rgs := m.reporter.gates
		m.reporter.gates = nil
		m.reporter.mu.Unlock()
		for _, g := range rgs {
			g.finish(nil)
		}
	}
	m.reap(rt)
	for _, uid := range m.uids {
		am := m.models[uid]
		if am.endHold != nil {
			end := am.endHold
			am.endHold = nil
			am.holdKind = holdNone
			end()
		}
	}
	// Advance past detachDelay, maxSnapshotRetryDelay, and report retry backoff
	// (including queue-wide backoff) before calling Detach, so dropped retries
	// are caught rather than masked by Detach re-marking a report due.
	time.Sleep(m.detachDelay + maxSnapshotRetryDelay + maxReportRetryDelay + maxReportQueueRetryDelay + time.Minute)
	m.reap(rt)
	m.checkInvariants(rt)

	if m.reporter != nil {
		for _, uid := range m.uids {
			am := m.models[uid]
			if am.exists && am.awaitingRetry {
				rt.Fatalf("quiesce: actor %s never retried report after retryable failure (after seq %d, latest %d)",
					uid, am.retryAfterSeq, m.reporter.latestSeq(uid))
			}
		}
	}

	for _, uid := range m.uids {
		am := m.models[uid]
		if !am.exists {
			continue
		}
		st := m.tr.State(uid)
		if am.started {
			if am.pinnedLocal != "" && !localSnapExists(uid, am.pinnedLocal) {
				rt.Fatalf("quiesce: started actor %s lost pinned snapshot %s", uid, am.pinnedLocal)
			}
			if am.latestHasURI && !m.store.isDurable(am.latestUUID) {
				rt.Fatalf("quiesce: started actor %s did not upload %s", uid, am.latestUUID)
			}
			continue
		}
		if !am.latestHasURI {
			if !localSnapExists(uid, am.latestUUID) {
				rt.Fatalf("quiesce: URI-less snapshot %s of %s was deleted", am.latestUUID, uid)
			}
			continue
		}
		if !m.store.isDurable(am.latestUUID) {
			rt.Fatalf("quiesce: parked actor %s latest %s not durable", uid, am.latestUUID)
		}
		if st.GetLatestLocal() != nil {
			rt.Fatalf("quiesce: parked actor %s still has LatestLocal %s", uid, uuidOf(st.GetLatestLocal()))
		}
		if _, err := os.Stat(ateletpath.ActorSnapshotPath(uid)); !errors.Is(err, os.ErrNotExist) {
			rt.Fatalf("quiesce: detached actor %s left orphaned ActorSnapshotPath", uid)
		}
		// Re-trigger Detach when a report may have given up or been refused,
		// verifying snapshot-state.json is reclaimed once acknowledged.
		if m.reporter != nil {
			if _, err := m.tr.Detach(context.Background(), uid); err != nil {
				rt.Fatalf("quiesce Detach(%s): %v", uid, err)
			}
		}
	}
	if m.reporter != nil {
		synctest.Wait()
		m.checkInvariants(rt)
		for _, uid := range m.uids {
			am := m.models[uid]
			if am.exists && !am.started && am.latestHasURI {
				if _, err := os.Stat(ateletpath.ActorPath(uid)); !errors.Is(err, os.ErrNotExist) {
					rt.Fatalf("quiesce: detached reported actor %s left orphaned ActorPath", uid)
				}
				if !am.reportNotFound {
					m.reporter.mu.Lock()
					ack, ok := m.reporter.lastAcked[uid]
					m.reporter.mu.Unlock()
					if !ok || uuidOf(ack.state.GetLatestDurable()) != am.latestUUID || ack.state.GetLatestLocal() != nil {
						rt.Fatalf("quiesce: actor %s lastAcked=(ok=%v local=%q durable=%q), want (true, \"\", %q)",
							uid, ok, uuidOf(ack.state.GetLatestLocal()), uuidOf(ack.state.GetLatestDurable()), am.latestUUID)
					}
				}
			}
		}
	}

	m.tr.mu.Lock()
	inMem := len(m.tr.actors)
	m.tr.mu.Unlock()
	if inMem != 0 {
		rt.Fatalf("quiesce: %d actors left in Tracker.actors, want 0", inMem)
	}

	m.stopTracker()
}

func TestSnapshotTrackerLifecycleProperty(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, ignore) })
	silenceTrackerSlog(t)

	reach := map[string]int{
		"ckptDeferred":     0,
		"ckptImmediate":    0,
		"ckptNoURI":        0,
		"ckptRetry":        0,
		"ckptStale":        0,
		"beginStart":       0,
		"startVsDetach":    0,
		"promote":          0,
		"detachRPC":        0,
		"detachCancel":     0,
		"terminate":        0,
		"terminateVsOp":    0,
		"uploadOK":         0,
		"uploadFail":       0,
		"reportOK":         0,
		"reportRetry":      0,
		"pressureExpedite": 0,
		"pressureErr":      0,
		"populatedVol":     0,
		"restart":          0,
	}
	trials := 0

	synctestrapid.Check(t, func(bt *testing.T, rt *rapid.T) {
		trials++
		m := newTrackerMachine(bt, rt, reach)
		steps := rapid.IntRange(1, 55).Draw(rt, "steps")
		actions := []int{
			0, 7, 11, 4, 9, 11, 12, 3, 6, 11, 0, 9, 11, 14, 8, 5, 13, 11, 7, 4, 9, 11, 12, 3, 0, 14, 15, 8, 11, 4,
		}
		for i := range steps {
			switch rapid.SampledFrom(actions).Draw(rt, fmt.Sprintf("act_%d", i)) {
			case 0:
				m.stepCheckpoint(rt)
			case 3:
				m.stepCheckpointRetryOrStale(rt)
			case 4:
				m.stepBeginStart(rt)
			case 5:
				m.stepEndHold(rt)
			case 6:
				m.stepPromote(rt)
			case 7:
				m.stepDetachRPC(rt)
			case 8:
				m.stepTerminate(rt)
			case 9:
				m.stepFinishUpload(rt)
			case 11:
				m.stepFinishReport(rt)
			case 12:
				m.stepSpacePressure(rt)
			case 13:
				m.stepToggleVolume(rt)
			case 14:
				m.stepAdvanceClock(rt)
			case 15:
				if rapid.IntRange(0, 2).Draw(rt, "doRestart") == 0 {
					m.stepRestart(rt)
				} else {
					m.stepAdvanceClock(rt)
				}
			}
			m.checkInvariants(rt)
		}
		m.quiesce(rt)
	})

	t.Logf("trials=%d reach=%v", trials, reach)
	for k, v := range reach {
		if v == 0 {
			t.Logf("note: generator did not reach branch %q in %d trials", k, trials)
		}
	}
}

func TestSpacePressureOrderingAndWatermarkProperty(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, ignore) })
	silenceTrackerSlog(t)

	reach := map[string]int{
		"disabled":     0,
		"below":        0,
		"atOrAbove":    0,
		"capped":       0,
		"inFlightCap":  0,
		"retryBackoff": 0,
		"usageError":   0,
		"tieBreak":     0,
	}
	trials := 0

	synctestrapid.Check(t, func(bt *testing.T, rt *rapid.T) {
		trials++
		useTempNodeDirs(bt)
		wm := rapid.SampledFrom([]float64{0.5, 0.8, 0.99, 0, -1.0, 1.5}).Draw(rt, "wm")
		var ratio float64
		var uerr error
		switch rapid.SampledFrom([]int{3, 4, 6, 2, 0, 1, 5, 6}).Draw(rt, "ratioKind") {
		case 0:
			ratio = -0.5
		case 1:
			ratio = 0
		case 2:
			ratio = wm - 1e-9
		case 3:
			ratio = wm
		case 4:
			ratio = wm + 1e-9
		case 5:
			ratio = 2.0
		case 6:
			uerr = errors.New("statfs error")
		}

		store := newPropStore()
		ctx, cancel := context.WithCancel(context.Background())
		tr := New(ctx, store, clock.RealClock{},
			WithUploadDelay(30*time.Minute),
			WithDetachDelay(30*time.Minute),
			WithDetachWorkers(1), // batch limit = 4, deterministic single-worker order
			WithDetachHighWatermark(wm),
			WithSpacePressureInterval(time.Hour),
			withSpaceUsageFunc(func() (float64, error) { return ratio, uerr }),
		)
		tr.Start()
		bt.Cleanup(func() {
			cancel()
			_ = tr.Wait(context.Background())
		})

		n := rapid.SampledFrom([]int{1, 6, 8, 10, 12, 14, 3}).Draw(rt, "nActors")
		var eligible []detachCandidate
		var backoffUIDs []string
		var inFlightUIDs []string
		var ends []func()
		defer func() {
			for _, end := range ends {
				end()
			}
		}()
		seenDue := make(map[time.Time]bool)
		for i := range n {
			// Insert in reverse UID order so ties verify UID tie-breaking.
			uid := fmt.Sprintf("actor-%02d", n-1-i)
			if rapid.Bool().Draw(rt, fmt.Sprintf("advance_%d", i)) {
				time.Sleep(time.Second)
			}
			role := rapid.SampledFrom([]int{0, 0, 0, 0, 6, 7, 3, 4, 5, 0, 7}).Draw(rt, fmt.Sprintf("role_%d", i))
			withURI := role != 4
			ref := makePropRef(uid, 1, uint64(i+1), withURI, time.Now())
			writeLocalSnap(rt, uid, ref.uuid())
			tr.CommitLocal(uid, ref)
			due := time.Now().Add(30 * time.Minute)
			switch role {
			case 0: // eligible parked
				if seenDue[due] {
					reach["tieBreak"]++
				}
				seenDue[due] = true
				eligible = append(eligible, detachCandidate{uid: uid, due: due})
			case 3: // started (pinned)
				end, err := tr.BeginStart(ctx, uid)
				if err != nil {
					rt.Fatal(err)
				}
				end()
			case 4: // no URI (cannot be made durable)
			case 5: // held by an active checkpoint
				next := makePropRef(uid, 2, uint64(100+i), true, time.Now())
				_, end, err := tr.BeginCheckpoint(ctx, uid, next.Snapshot, ateletpb.UploadMode_UPLOAD_MODE_DEFERRED)
				if err != nil {
					rt.Fatal(err)
				}
				ends = append(ends, end)
			case 6: // parked in retry backoff (triggered below so retryAt stays > now)
				backoffUIDs = append(backoffUIDs, uid)
			case 7: // already-in-flight gated detach (cap at 3 to keep mixed batches)
				if len(inFlightUIDs) < 3 {
					inFlightUIDs = append(inFlightUIDs, uid)
				} else {
					if seenDue[due] {
						reach["tieBreak"]++
					}
					seenDue[due] = true
					eligible = append(eligible, detachCandidate{uid: uid, due: due})
				}
			}
		}

		// Fail one foreground Detach per backoff actor so retryAt > now while
		// DetachAt stays ~30m in the future.
		backoffDue := make(map[string]time.Time, len(backoffUIDs))
		for _, uid := range backoffUIDs {
			done := make(chan error, 1)
			go func() {
				_, err := tr.Detach(ctx, uid)
				done <- err
			}()
			synctest.Wait()
			store.mu.Lock()
			gs := store.gates
			store.gates = nil
			store.mu.Unlock()
			for _, g := range gs {
				g.finish(errInjectedUpload)
			}
			if err := <-done; err == nil {
				rt.Fatalf("expected failed Detach for backoff actor %s", uid)
			}
			synctest.Wait()
			tr.lock(uid)
			a := tr.findLocked(uid)
			if a == nil || !a.retryAt.After(time.Now()) {
				tr.unlock(uid)
				rt.Fatalf("backoff actor %s did not enter retry backoff", uid)
			}
			backoffDue[uid] = a.DetachAt
			tr.unlock(uid)
		}

		// Start gated foreground detaches; they count toward inFlight without
		// occupying the single background detach worker.
		for _, uid := range inFlightUIDs {
			go func() { _, _ = tr.Detach(ctx, uid) }()
		}
		synctest.Wait()
		store.mu.Lock()
		inFlightGates := slices.Clone(store.gates)
		store.gates = nil
		store.startedOrder = nil
		store.autoSucceed = true
		store.mu.Unlock()
		defer func() {
			for _, g := range inFlightGates {
				g.finish(nil)
			}
		}()

		slices.SortFunc(eligible, func(a, b detachCandidate) int {
			if c := a.due.Compare(b.due); c != 0 {
				return c
			}
			return cmp.Compare(a.uid, b.uid)
		})

		var want []string
		switch {
		case wm <= 0:
			reach["disabled"]++
		case uerr != nil:
			reach["usageError"]++
		case ratio < wm:
			reach["below"]++
		default:
			reach["atOrAbove"]++
			if len(backoffUIDs) > 0 {
				reach["retryBackoff"]++
			}
			limit := max(0, 4-len(inFlightUIDs))
			if len(eligible) > limit {
				reach["capped"]++
				if len(inFlightUIDs) > 0 {
					reach["inFlightCap"]++
				}
			}
			for i := 0; i < len(eligible) && i < limit; i++ {
				want = append(want, eligible[i].uid)
			}
		}

		tr.checkSpacePressure()
		synctest.Wait()

		store.mu.Lock()
		got := slices.Clone(store.startedOrder)
		store.mu.Unlock()
		if !slices.Equal(got, want) {
			rt.Fatalf("wm=%v ratio=%v err=%v inFlight=%d: detach order = %v, want %v", wm, ratio, uerr, len(inFlightUIDs), got, want)
		}
		for _, uid := range backoffUIDs {
			tr.lock(uid)
			a := tr.findLocked(uid)
			var gotDue time.Time
			if a != nil {
				gotDue = a.DetachAt
			}
			tr.unlock(uid)
			if !gotDue.Equal(backoffDue[uid]) {
				rt.Fatalf("space pressure moved backoff actor %s DetachAt from %v to %v", uid, backoffDue[uid], gotDue)
			}
		}
	})

	t.Logf("trials=%d reach=%v", trials, reach)
	for k, v := range reach {
		if v == 0 {
			t.Logf("note: generator did not reach branch %q in %d trials", k, trials)
		}
	}
}
