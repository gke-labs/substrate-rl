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

// FORK-ONLY(substrate-rl): property-based and leak tests for workercache secondary indices.

package workercache

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/cmd/ateapi/internal/store"
	"go.ate.dev/substrate/internal/synctestrapid"
	"go.uber.org/goleak"
	"google.golang.org/protobuf/proto"
	"pgregory.net/rapid"
)

type rlPagedStore struct {
	mu            sync.Mutex
	snapshot      []*ateapi.Worker
	pageSize      int
	watchCh       chan store.WorkerEvent
	watchFails    int
	listFails     int
	listFailAll   bool
	listFailPage2 bool
	onListEvent   *store.WorkerEvent
	opens         int
	closes        int
	listSucceeded int
	listFailed    int
}

func newRLPagedStore(initial []*ateapi.Worker) *rlPagedStore {
	return &rlPagedStore{
		snapshot: initial,
		pageSize: 2,
		watchCh:  make(chan store.WorkerEvent, 64),
	}
}

func (s *rlPagedStore) WatchWorkers(context.Context) (*store.WorkerWatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.watchFails > 0 {
		s.watchFails--
		return nil, errors.New("injected watch error")
	}
	s.opens++
	ch := s.watchCh
	var once sync.Once
	return store.NewWorkerWatch(ch, func() {
		once.Do(func() {
			s.mu.Lock()
			s.closes++
			s.mu.Unlock()
		})
	}), nil
}

func (s *rlPagedStore) ListWorkers(_ context.Context, opts store.ListOptions) (store.ListResponse[*ateapi.Worker], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listFailAll && (!s.listFailPage2 || opts.PageToken != "") {
		s.listFailed++
		return store.ListResponse[*ateapi.Worker]{}, errors.New("injected list error")
	}
	if s.listFails > 0 {
		s.listFails--
		s.listFailed++
		return store.ListResponse[*ateapi.Worker]{}, errors.New("injected list error")
	}
	if s.onListEvent != nil {
		ev := *s.onListEvent
		s.onListEvent = nil
		s.watchCh <- ev
	}
	start := 0
	if opts.PageToken != "" {
		n, err := strconv.Atoi(opts.PageToken)
		if err != nil {
			return store.ListResponse[*ateapi.Worker]{}, err
		}
		start = n
	}
	if start > len(s.snapshot) {
		start = len(s.snapshot)
	}
	ps := s.pageSize
	if ps <= 0 {
		ps = len(s.snapshot) + 1
	}
	end := min(start+ps, len(s.snapshot))
	items := slices.Clone(s.snapshot[start:end])
	var next string
	if end < len(s.snapshot) {
		next = strconv.Itoa(end)
	} else {
		s.listSucceeded++
	}
	return store.ListResponse[*ateapi.Worker]{Items: items, NextPageToken: next}, nil
}

func (s *rlPagedStore) setSnapshot(workers []*ateapi.Worker, pageSize int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshot = workers
	s.pageSize = pageSize
}

func (s *rlPagedStore) setFailures(watchFails, listFails int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.watchFails = watchFails
	s.listFails = listFails
	s.listFailAll = false
	s.listFailPage2 = false
}

func (s *rlPagedStore) setListFailAll(fail, page2Only bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.watchFails = 0
	s.listFails = 0
	s.listFailAll = fail
	s.listFailPage2 = page2Only
}

func (s *rlPagedStore) send(ev store.WorkerEvent) {
	s.mu.Lock()
	ch := s.watchCh
	s.mu.Unlock()
	ch <- ev
}

func (s *rlPagedStore) disconnect() {
	s.mu.Lock()
	old := s.watchCh
	s.watchCh = make(chan store.WorkerEvent, 64)
	s.mu.Unlock()
	close(old)
}

func (s *rlPagedStore) watchCounts() (opens, closes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opens, s.closes
}

var (
	rlWorkerNames = []string{"w0", "w1", "w2", "w3", "w4", "w5", "w6", "w7", "w8", "w9", "w10", "w11"}
	rlNodeNames   = []string{"", "n0", "n1", "n2", "n3", "n4", "n5", "n6", "n7", "n8", "n9"}
	rlLabelKeys   = []string{"", "pool", "domain", "empty", "rl.ate.dev/nvidia-gpu"}
	rlLabelVals   = []string{"", "a", "b", "true", "x:y/z"}
	rlStates      = []ateapi.WorkerState{
		ateapi.WorkerState_WORKER_STATE_UNSPECIFIED,
		ateapi.WorkerState_WORKER_STATE_ACTIVE,
		ateapi.WorkerState_WORKER_STATE_DRAINING,
		ateapi.WorkerState_WORKER_STATE_UNAVAILABLE,
	}
)

func drawRLWorker(rt *rapid.T, name string, version int64) *ateapi.Worker {
	node := rapid.SampledFrom(rlNodeNames).Draw(rt, "node")
	nLabels := rapid.IntRange(0, 4).Draw(rt, "nLabels")
	var lbls map[string]string
	if nLabels > 0 {
		lbls = make(map[string]string, nLabels)
		for range nLabels {
			k := rapid.SampledFrom(rlLabelKeys).Draw(rt, "lk")
			v := rapid.SampledFrom(rlLabelVals).Draw(rt, "lv")
			lbls[k] = v
		}
	}
	state := rapid.SampledFrom(rlStates).Draw(rt, "state")
	capActors := rapid.Int32Range(0, 8).Draw(rt, "capActors")
	allocActors := rapid.Int32Range(0, 8).Draw(rt, "allocActors")
	epoch := rapid.Int64Range(0, 3).Draw(rt, "epoch")
	return &ateapi.Worker{
		Metadata: &ateapi.ResourceMetadata{
			Name:    name,
			Uid:     "uid-" + name,
			Version: version,
		},
		WorkerPod: name,
		NodeName:  node,
		Labels:    lbls,
		Status: &ateapi.WorkerStatus{
			State:           state,
			RegisteredEpoch: epoch,
			Capacity:        &ateapi.WorkerResources{Actors: capActors, CpuMillicores: int64(capActors) * 1000},
			Allocated:       &ateapi.WorkerResources{Actors: allocActors, CpuMillicores: int64(allocActors) * 500},
		},
	}
}

func drawRLSnapshot(rt *rapid.T) ([]*ateapi.Worker, bool) {
	if rapid.IntRange(0, 3).Draw(rt, "wideSnap") == 1 {
		// Spread 12 workers across 10 distinct non-empty nodes plus "" so
		// 9-node queries overflow nodeBucketsBuf [8] while staying narrower
		// than the full fleet, and seed overlapping/conflicting pool labels.
		nodes := []string{"n0", "n1", "n2", "n3", "n4", "n5", "n6", "n7", "n8", "n9", "", "n0"}
		out := make([]*ateapi.Worker, len(rlWorkerNames))
		for i, name := range rlWorkerNames {
			ver := rapid.Int64Range(1, 10).Draw(rt, "wideVer")
			w := drawRLWorker(rt, name, ver)
			w.NodeName = nodes[i]
			if w.Labels == nil {
				w.Labels = make(map[string]string)
			}
			switch i {
			case 0, 1, 4:
				w.Labels["pool"] = "a"
			case 2, 3:
				w.Labels["pool"] = "b"
			}
			out[i] = w
		}
		return out, false
	}
	n := rapid.IntRange(0, 12).Draw(rt, "snapLen")
	out := make([]*ateapi.Worker, 0, n)
	seen := make(map[string]bool, n)
	hasDup := false
	for range n {
		name := rapid.SampledFrom(rlWorkerNames).Draw(rt, "snapName")
		if seen[name] {
			hasDup = true
		}
		seen[name] = true
		ver := rapid.Int64Range(1, 10).Draw(rt, "snapVer")
		out = append(out, drawRLWorker(rt, name, ver))
	}
	return out, hasDup
}

func assertCacheMatchesModel(rt *rapid.T, c *Cache, model map[string]*ateapi.Worker) {
	rt.Helper()

	gotAll, err := c.Workers()
	if err != nil {
		rt.Fatalf("Workers() failed: %v", err)
	}
	if len(gotAll) != len(model) {
		rt.Fatalf("Workers() len = %d, want %d", len(gotAll), len(model))
	}
	seen := make(map[string]bool, len(gotAll))
	for _, w := range gotAll {
		if w == nil {
			rt.Fatal("Workers() returned nil worker")
		}
		name := w.GetMetadata().GetName()
		if seen[name] {
			rt.Fatalf("Workers() returned duplicate %q", name)
		}
		seen[name] = true
		want, ok := model[name]
		if !ok || !proto.Equal(w, want) {
			rt.Fatalf("Workers()[%q] = %v, want %v", name, w, want)
		}
	}

	for _, name := range rlWorkerNames {
		got, err := c.Worker(name)
		want, ok := model[name]
		if !ok {
			if !errors.Is(err, store.ErrNotFound) {
				rt.Fatalf("Worker(%q) err = %v, want ErrNotFound", name, err)
			}
			continue
		}
		if err != nil || !proto.Equal(got, want) {
			rt.Fatalf("Worker(%q) = (%v, %v), want %v", name, got, err, want)
		}
	}

	wantByNode := make(map[string]map[string]struct{})
	wantByLabel := make(map[labelKey]map[string]struct{})
	for name, w := range model {
		if node := w.GetNodeName(); node != "" {
			if wantByNode[node] == nil {
				wantByNode[node] = make(map[string]struct{})
			}
			wantByNode[node][name] = struct{}{}
		}
		for k, v := range w.GetLabels() {
			lk := labelKey{key: k, value: v}
			if wantByLabel[lk] == nil {
				wantByLabel[lk] = make(map[string]struct{})
			}
			wantByLabel[lk][name] = struct{}{}
		}
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	if len(model) == 0 {
		if len(c.workers) != 0 || len(c.byNode) != 0 || len(c.byLabel) != 0 {
			rt.Fatalf("empty cache leaked entries: workers=%d byNode=%d byLabel=%d",
				len(c.workers), len(c.byNode), len(c.byLabel))
		}
	}
	if snap := c.allSnapshot.Load(); snap != nil {
		assertSlotSliceMatches(rt, "allSnapshot", *snap, c.workers)
	}
	if len(c.byNode) != len(wantByNode) {
		rt.Fatalf("byNode len = %d, want %d", len(c.byNode), len(wantByNode))
	}
	for node, b := range c.byNode {
		if node == "" {
			rt.Fatal("byNode contains empty node key")
		}
		assertBucketMatches(rt, "byNode["+node+"]", b, wantByNode[node], c.workers)
	}
	if len(c.byLabel) != len(wantByLabel) {
		rt.Fatalf("byLabel len = %d, want %d", len(c.byLabel), len(wantByLabel))
	}
	for lk, b := range c.byLabel {
		assertBucketMatches(rt, fmt.Sprintf("byLabel[%q=%q]", lk.key, lk.value), b, wantByLabel[lk], c.workers)
	}
}

func assertBucketMatches(rt *rapid.T, label string, b *workerBucket, want map[string]struct{}, canonical map[string]*workerSlot) {
	rt.Helper()
	if b == nil || len(b.members) == 0 {
		rt.Fatalf("%s is nil or empty (leaked bucket)", label)
	}
	if len(b.members) != len(want) {
		rt.Fatalf("%s len = %d, want %d", label, len(b.members), len(want))
	}
	for name, slot := range b.members {
		if _, ok := want[name]; !ok {
			rt.Fatalf("%s holds unexpected worker %q", label, name)
		}
		if canonical[name] != slot {
			rt.Fatalf("%s holds stale slot pointer for %q", label, name)
		}
	}
	if snap := b.snapshot.Load(); snap != nil {
		assertSlotSliceMatches(rt, label+".snapshot", *snap, b.members)
	}
}

func assertSlotSliceMatches(rt *rapid.T, label string, snap []*workerSlot, members map[string]*workerSlot) {
	rt.Helper()
	if len(snap) != len(members) {
		rt.Fatalf("%s len = %d, want %d", label, len(snap), len(members))
	}
	seen := make(map[*workerSlot]bool, len(snap))
	for _, slot := range snap {
		if seen[slot] {
			rt.Fatalf("%s contains duplicate slot", label)
		}
		seen[slot] = true
		w := slot.worker.Load()
		if w == nil || members[w.GetMetadata().GetName()] != slot {
			rt.Fatalf("%s contains stale or nil slot", label)
		}
	}
}

func workerMatchesQuery(w *ateapi.Worker, nodes []string, lbls [][2]string) bool {
	if len(nodes) > 0 && !slices.Contains(nodes, w.GetNodeName()) {
		return false
	}
	wl := w.GetLabels()
	for _, kv := range lbls {
		v, ok := wl[kv[0]]
		if !ok || v != kv[1] {
			return false
		}
	}
	return true
}

func expectedVisitedCount(model map[string]*ateapi.Worker, nodes []string, lbls [][2]string) int {
	for i, kv := range lbls {
		for _, prev := range lbls[:i] {
			if prev[0] == kv[0] && prev[1] != kv[1] {
				return 0
			}
		}
	}
	best := len(model)
	if best == 0 {
		return 0
	}
	if len(nodes) > 0 && !slices.Contains(nodes, "") {
		nodeCount := 0
		for _, w := range model {
			if slices.Contains(nodes, w.GetNodeName()) {
				nodeCount++
			}
		}
		if nodeCount == 0 {
			return 0
		}
		best = min(best, nodeCount)
	}
	for _, kv := range lbls {
		cnt := 0
		for _, w := range model {
			if v, ok := w.GetLabels()[kv[0]]; ok && v == kv[1] {
				cnt++
			}
		}
		if cnt == 0 {
			return 0
		}
		best = min(best, cnt)
	}
	return best
}

func assertQueryMatchesModel(rt *rapid.T, c *Cache, model map[string]*ateapi.Worker, nodes []string, lbls [][2]string, stopAfter int) {
	rt.Helper()

	visited := make(map[string]*ateapi.Worker)
	if err := c.ForEachMatching(nodes, lbls, func(w *ateapi.Worker) bool {
		if w == nil {
			rt.Fatal("ForEachMatching visited nil worker")
		}
		name := w.GetMetadata().GetName()
		if _, dup := visited[name]; dup {
			rt.Fatalf("ForEachMatching(%v, %v) visited %q twice", nodes, lbls, name)
		}
		want, ok := model[name]
		if !ok || !proto.Equal(w, want) {
			rt.Fatalf("ForEachMatching visited stale %q: got %v, want %v", name, w, want)
		}
		visited[name] = w
		return true
	}); err != nil {
		rt.Fatalf("ForEachMatching(%v, %v) failed: %v", nodes, lbls, err)
	}

	if wantCount := expectedVisitedCount(model, nodes, lbls); len(visited) != wantCount {
		rt.Fatalf("ForEachMatching(%v, %v) visited %d workers, want narrowest %d", nodes, lbls, len(visited), wantCount)
	}

	for name, w := range model {
		if workerMatchesQuery(w, nodes, lbls) {
			if _, ok := visited[name]; !ok {
				rt.Fatalf("ForEachMatching(%v, %v) missed matching worker %q", nodes, lbls, name)
			}
		}
	}

	if stopAfter > 0 {
		calls := 0
		if err := c.ForEachMatching(nodes, lbls, func(*ateapi.Worker) bool {
			calls++
			return calls < stopAfter
		}); err != nil {
			rt.Fatalf("ForEachMatching early stop failed: %v", err)
		}
		if want := min(stopAfter, len(visited)); calls != want {
			rt.Fatalf("ForEachMatching early stop calls = %d, want %d", calls, want)
		}
	}
}

func TestRLWorkerCache_IndicesMatchBruteForce(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(prevLog) })

	const (
		relistInterval = 10 * time.Minute
		maxRelistWait  = 12 * time.Minute
	)

	var reach struct {
		runs           int
		staleIgnored   int
		dupVersion     int
		nodeMove       int
		emptyLabelVal  int
		statusOnly     int
		deleted        int
		forgotten      int
		relistDup      int
		relistFail     int
		relistFailPg2  int
		resyncLong     int
		multiNodeOver8 int
		nbOver8        int
		dupNodeHit     int
		conflictLabels int
		conflictBoth   int
		emptyNodeQuery int
		nonEmptyMatch  int
		drainedToZero  int
		earlyStop      int
	}

	synctestrapid.Check(t, func(bt *testing.T, rt *rapid.T) {
		reach.runs++
		initSnap, _ := drawRLSnapshot(rt)
		st := newRLPagedStore(initSnap)
		model := make(map[string]*ateapi.Worker)
		for _, w := range initSnap {
			model[w.GetMetadata().GetName()] = w
		}

		c := New(st, relistInterval)
		ctx, cancel := context.WithCancel(bt.Context())
		bt.Cleanup(func() {
			cancel()
			synctest.Wait()
		})

		if err := c.Start(ctx); err != nil {
			rt.Fatalf("Start failed: %v", err)
		}
		synctest.Wait()

		var (
			handlerMu   sync.Mutex
			handlerSeen int
			handlerNil  bool
			handlerLast = make(map[string]*ateapi.Worker)
			wantSeen    = len(model)
			wantLast    = make(map[string]*ateapi.Worker, len(model))
		)
		for name, w := range model {
			wantLast[name] = proto.CloneOf(w)
		}
		c.AddHandler(func(w *ateapi.Worker) {
			handlerMu.Lock()
			handlerSeen++
			if w == nil {
				handlerNil = true
			} else {
				handlerLast[w.GetMetadata().GetName()] = proto.CloneOf(w)
			}
			handlerMu.Unlock()
		})

		assertCacheMatchesModel(rt, c, model)

		steps := rapid.IntRange(1, 35).Draw(rt, "steps")
		for range steps {
			op := rapid.SampledFrom([]string{
				"upsert", "upsert", "upsert",
				"status_only",
				"delete",
				"forget",
				"relist", "relist",
				"disconnect",
				"query", "query", "query", "query",
				"drain_all",
			}).Draw(rt, "op")

			switch op {
			case "upsert":
				name := rapid.SampledFrom(rlWorkerNames).Draw(rt, "name")
				existing, existed := model[name]
				ver := rapid.Int64Range(1, 10).Draw(rt, "ver")
				if existed {
					switch rapid.IntRange(0, 3).Draw(rt, "verKind") {
					case 0:
						if existing.GetMetadata().GetVersion() > 1 {
							ver = existing.GetMetadata().GetVersion() - 1
						}
					case 1:
						ver = existing.GetMetadata().GetVersion()
					default:
						ver = existing.GetMetadata().GetVersion() + rapid.Int64Range(1, 3).Draw(rt, "verDelta")
					}
				}
				w := drawRLWorker(rt, name, ver)
				evType := store.WorkerEventUpdated
				if rapid.Bool().Draw(rt, "isCreate") {
					evType = store.WorkerEventCreated
				}
				st.send(store.WorkerEvent{Type: evType, Worker: w})
				synctest.Wait()
				if !existed || ver >= existing.GetMetadata().GetVersion() {
					if existed && ver == existing.GetMetadata().GetVersion() {
						reach.dupVersion++
					}
					if existed && existing.GetNodeName() != w.GetNodeName() {
						reach.nodeMove++
					}
					for _, v := range w.GetLabels() {
						if v == "" {
							reach.emptyLabelVal++
							break
						}
					}
					model[name] = w
					wantLast[name] = proto.CloneOf(w)
					wantSeen++
				} else {
					reach.staleIgnored++
				}

			case "status_only":
				if len(model) == 0 {
					continue
				}
				names := slices.Sorted(maps.Keys(model))
				name := rapid.SampledFrom(names).Draw(rt, "name")
				prev := model[name]
				// Warm allSnapshot so we verify status-only updates keep it.
				_, _ = c.Workers()
				c.mu.RLock()
				beforeSnap := c.allSnapshot.Load()
				c.mu.RUnlock()

				next := proto.CloneOf(prev)
				next.Metadata.Version++
				next.Status.State = rapid.SampledFrom(rlStates).Draw(rt, "state")
				next.Status.Allocated = &ateapi.WorkerResources{Actors: rapid.Int32Range(0, 8).Draw(rt, "alloc")}
				st.send(store.WorkerEvent{Type: store.WorkerEventUpdated, Worker: next})
				synctest.Wait()
				c.mu.RLock()
				afterSnap := c.allSnapshot.Load()
				c.mu.RUnlock()
				if beforeSnap != afterSnap {
					rt.Fatalf("status-only update of %q invalidated allSnapshot", name)
				}
				model[name] = next
				wantLast[name] = proto.CloneOf(next)
				wantSeen++
				reach.statusOnly++

			case "delete":
				name := rapid.SampledFrom(rlWorkerNames).Draw(rt, "name")
				evWorker := &ateapi.Worker{Metadata: &ateapi.ResourceMetadata{Name: name}}
				if existing, ok := model[name]; ok && rapid.Bool().Draw(rt, "fullDelete") {
					evWorker = existing
				}
				st.send(store.WorkerEvent{Type: store.WorkerEventDeleted, Worker: evWorker})
				synctest.Wait()
				if _, ok := model[name]; ok {
					delete(model, name)
					reach.deleted++
				}

			case "forget":
				name := rapid.SampledFrom(rlWorkerNames).Draw(rt, "name")
				c.Forget(name)
				if _, ok := model[name]; ok {
					delete(model, name)
					reach.forgotten++
				}

			case "relist":
				snap, hasDup := drawRLSnapshot(rt)
				ps := rapid.IntRange(1, 5).Draw(rt, "pageSize")
				st.setSnapshot(snap, ps)
				fail := rapid.IntRange(0, 3).Draw(rt, "failRelist") == 0
				failPage2 := fail && len(snap) > ps && rapid.Bool().Draw(rt, "failPage2")
				st.setListFailAll(fail, failPage2)
				st.mu.Lock()
				beforeOK := st.listSucceeded
				beforeFailed := st.listFailed
				st.mu.Unlock()
				time.Sleep(maxRelistWait)
				synctest.Wait()
				st.mu.Lock()
				afterOK := st.listSucceeded
				afterFailed := st.listFailed
				st.mu.Unlock()
				st.setListFailAll(false, false)
				if fail {
					if afterOK != beforeOK {
						rt.Fatalf("periodic relist succeeded despite injected failure: before=%d after=%d", beforeOK, afterOK)
					}
					if afterFailed <= beforeFailed {
						rt.Fatalf("periodic relist did not fire within %v (failures %d -> %d)", maxRelistWait, beforeFailed, afterFailed)
					}
					reach.relistFail++
					if failPage2 {
						reach.relistFailPg2++
					}
				} else {
					if afterOK <= beforeOK {
						rt.Fatalf("periodic relist did not fire within %v (ok %d -> %d)", maxRelistWait, beforeOK, afterOK)
					}
					if hasDup {
						reach.relistDup++
					}
					nextModel := make(map[string]*ateapi.Worker)
					for _, w := range snap {
						nextModel[w.GetMetadata().GetName()] = w
					}
					for name, w := range nextModel {
						old, ok := model[name]
						if !ok || old.GetMetadata().GetVersion() != w.GetMetadata().GetVersion() {
							wantSeen++
							wantLast[name] = proto.CloneOf(w)
						}
					}
					model = nextModel
				}

			case "disconnect":
				snap, _ := drawRLSnapshot(rt)
				st.setSnapshot(snap, rapid.IntRange(1, 4).Draw(rt, "pageSize"))
				watchFails := rapid.SampledFrom([]int{0, 1, 3, 6}).Draw(rt, "watchFails")
				listFails := rapid.SampledFrom([]int{0, 1, 2}).Draw(rt, "listFails")
				totalFails := watchFails + listFails
				var inFlightEv *store.WorkerEvent
				if totalFails == 0 && rapid.Bool().Draw(rt, "inFlightEv") {
					evName := rapid.SampledFrom(rlWorkerNames).Draw(rt, "ifName")
					evVer := rapid.Int64Range(1, 12).Draw(rt, "ifVer")
					ev := store.WorkerEvent{
						Type:   store.WorkerEventUpdated,
						Worker: drawRLWorker(rt, evName, evVer),
					}
					inFlightEv = &ev
				}
				st.setFailures(watchFails, listFails)
				st.mu.Lock()
				st.onListEvent = inFlightEv
				st.mu.Unlock()
				st.disconnect()
				synctest.Wait()
				if totalFails > 0 {
					if _, err := c.Workers(); err == nil {
						rt.Fatal("Workers() succeeded while cache was resyncing")
					}
					if err := c.ForEachMatching(nil, nil, func(*ateapi.Worker) bool { return true }); err == nil {
						rt.Fatal("ForEachMatching() succeeded while cache was resyncing")
					}
					if _, err := c.Worker("w0"); err == nil || errors.Is(err, store.ErrNotFound) {
						rt.Fatalf("Worker(w0) while resyncing = %v, want not-ready error", err)
					}
					for _, name := range slices.Sorted(maps.Keys(model)) {
						if _, err := c.Worker(name); err == nil || errors.Is(err, store.ErrNotFound) {
							rt.Fatalf("Worker(%q) while resyncing = %v, want not-ready error", name, err)
						}
						break
					}
					if totalFails > 5 {
						reach.resyncLong++
					}
					// Backoff caps at 30s per step; advance enough for all retries.
					time.Sleep(time.Duration(totalFails+1) * 30 * time.Second)
					synctest.Wait()
				}
				nextModel := make(map[string]*ateapi.Worker)
				for _, w := range snap {
					nextModel[w.GetMetadata().GetName()] = w
				}
				for name, w := range nextModel {
					old, ok := model[name]
					if !ok || old.GetMetadata().GetVersion() != w.GetMetadata().GetVersion() {
						wantSeen++
						wantLast[name] = proto.CloneOf(w)
					}
				}
				model = nextModel
				if inFlightEv != nil {
					w := inFlightEv.Worker
					name := w.GetMetadata().GetName()
					old, ok := model[name]
					if !ok || w.GetMetadata().GetVersion() >= old.GetMetadata().GetVersion() {
						model[name] = w
						wantLast[name] = proto.CloneOf(w)
						wantSeen++
					}
				}

			case "query":
				var nodes []string
				var lbls [][2]string
				qMode := rapid.IntRange(0, 4).Draw(rt, "qMode")
				switch qMode {
				case 2:
					// Duplicate a populated node to exercise both nodeTotal and
					// nodeBuf deduplication against the full fleet and labels.
					nodeCounts := make(map[string]int)
					for _, w := range model {
						if nd := w.GetNodeName(); nd != "" {
							nodeCounts[nd]++
						}
					}
					if len(nodeCounts) > 0 {
						popNodes := slices.Sorted(maps.Keys(nodeCounts))
						nd := rapid.SampledFrom(popNodes).Draw(rt, "dupNode")
						reps := rapid.IntRange(2, max(3, len(model)+1)).Draw(rt, "dupReps")
						nodes = make([]string, reps)
						for i := range reps {
							nodes[i] = nd
						}
						if rapid.Bool().Draw(rt, "dupWithLbl") {
							lblCounts := make(map[labelKey]int)
							for _, w := range model {
								for k, v := range w.GetLabels() {
									lblCounts[labelKey{key: k, value: v}]++
								}
							}
							var larger [][2]string
							for lk, cnt := range lblCounts {
								if cnt > nodeCounts[nd] {
									larger = append(larger, [2]string{lk.key, lk.value})
								}
							}
							slices.SortFunc(larger, func(a, b [2]string) int {
								if a[0] != b[0] {
									if a[0] < b[0] {
										return -1
									}
									return 1
								}
								if a[1] < b[1] {
									return -1
								}
								if a[1] > b[1] {
									return 1
								}
								return 0
							})
							if len(larger) > 0 {
								lbls = [][2]string{rapid.SampledFrom(larger).Draw(rt, "largerLbl")}
							}
						}
						reach.dupNodeHit++
					}
				case 3:
					// Pick a label key with at least two populated distinct values.
					byKey := make(map[string]map[string]struct{})
					for _, w := range model {
						for k, v := range w.GetLabels() {
							if byKey[k] == nil {
								byKey[k] = make(map[string]struct{})
							}
							byKey[k][v] = struct{}{}
						}
					}
					var conflictKeys []string
					for k, vs := range byKey {
						if len(vs) >= 2 {
							conflictKeys = append(conflictKeys, k)
						}
					}
					slices.Sort(conflictKeys)
					if len(conflictKeys) > 0 {
						k := rapid.SampledFrom(conflictKeys).Draw(rt, "ck")
						vs := slices.Sorted(maps.Keys(byKey[k]))
						lbls = [][2]string{{k, vs[0]}, {k, vs[1]}}
						reach.conflictBoth++
					}
				case 4:
					// Query 9 distinct nodes (n0..n8) to overflow nodeBucketsBuf [8].
					nodes = []string{"n0", "n1", "n2", "n3", "n4", "n5", "n6", "n7", "n8"}
					if rapid.Bool().Draw(rt, "wideDup") {
						nodes = append(nodes, "n0")
					}
					if rapid.IntRange(0, 3).Draw(rt, "wideEmpty") == 2 {
						nodes = append(nodes, "")
					}
				default:
					nNodes := rapid.SampledFrom([]int{0, 1, 2, 3, 10}).Draw(rt, "nNodes")
					if nNodes > 0 {
						nodes = make([]string, nNodes)
						for i := range nNodes {
							if nNodes == 10 {
								nodes[i] = fmt.Sprintf("n%d", i)
							} else {
								nodes[i] = rapid.SampledFrom(append(slices.Clone(rlNodeNames), "missing")).Draw(rt, "qn")
							}
						}
					}
					nLbls := rapid.IntRange(0, 3).Draw(rt, "nLbls")
					if nLbls > 0 {
						lbls = make([][2]string, nLbls)
						for i := range nLbls {
							k := rapid.SampledFrom(rlLabelKeys).Draw(rt, "qk")
							v := rapid.SampledFrom(append(slices.Clone(rlLabelVals), "missing")).Draw(rt, "qv")
							lbls[i] = [2]string{k, v}
						}
					}
				}
				if len(nodes) > 8 {
					reach.multiNodeOver8++
					if !slices.Contains(nodes, "") && len(lbls) == 0 {
						pop := make(map[string]bool)
						total := 0
						for _, w := range model {
							if nd := w.GetNodeName(); nd != "" && slices.Contains(nodes, nd) {
								pop[nd] = true
								total++
							}
						}
						if len(pop) > 8 && total < len(model) {
							reach.nbOver8++
						}
					}
				}
				if slices.Contains(nodes, "") {
					reach.emptyNodeQuery++
				}
				for i, kv := range lbls {
					for _, prev := range lbls[:i] {
						if prev[0] == kv[0] && prev[1] != kv[1] {
							reach.conflictLabels++
						}
					}
				}
				stopAfter := rapid.IntRange(0, 3).Draw(rt, "stopAfter")
				if stopAfter > 0 {
					reach.earlyStop++
				}
				for _, w := range model {
					if workerMatchesQuery(w, nodes, lbls) {
						reach.nonEmptyMatch++
						break
					}
				}
				assertQueryMatchesModel(rt, c, model, nodes, lbls, stopAfter)

			case "drain_all":
				if len(model) == 0 {
					continue
				}
				for _, name := range slices.Sorted(maps.Keys(model)) {
					if rapid.Bool().Draw(rt, "viaForget") {
						c.Forget(name)
					} else {
						st.send(store.WorkerEvent{
							Type:   store.WorkerEventDeleted,
							Worker: &ateapi.Worker{Metadata: &ateapi.ResourceMetadata{Name: name}},
						})
					}
					delete(model, name)
				}
				synctest.Wait()
				reach.drainedToZero++
			}

			assertCacheMatchesModel(rt, c, model)
			handlerMu.Lock()
			gotSeen := handlerSeen
			gotNil := handlerNil
			gotLast := maps.Clone(handlerLast)
			handlerMu.Unlock()
			if gotNil {
				rt.Fatal("handler received nil worker")
			}
			if gotSeen != wantSeen {
				rt.Fatalf("handler calls = %d, want %d", gotSeen, wantSeen)
			}
			for name, wantW := range wantLast {
				if !proto.Equal(gotLast[name], wantW) {
					rt.Fatalf("handler last worker %q = %v, want %v", name, gotLast[name], wantW)
				}
			}
		}

		// Always end by removing every remaining worker to confirm zero retained index buckets.
		for _, name := range slices.Sorted(maps.Keys(model)) {
			c.Forget(name)
			delete(model, name)
		}
		assertCacheMatchesModel(rt, c, model)

		cancel()
		synctest.Wait()
		if c.ready.Load() {
			rt.Fatal("cache remained ready after context cancellation")
		}
		if _, err := c.Worker("w0"); err == nil || errors.Is(err, store.ErrNotFound) {
			rt.Fatalf("Worker(w0) after cancel = %v, want not-ready error", err)
		}
		opens, closes := st.watchCounts()
		if opens != closes {
			rt.Fatalf("leaked watch: opens=%d closes=%d", opens, closes)
		}
	})

	t.Logf("reach: %+v", reach)
}

func TestRLWorkerCache_ConcurrentReadWriteAndStop(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(prevLog) })

	synctestrapid.Check(t, func(bt *testing.T, rt *rapid.T) {
		initSnap, _ := drawRLSnapshot(rt)
		st := newRLPagedStore(initSnap)
		c := New(st, time.Hour)
		ctx, cancel := context.WithCancel(bt.Context())
		bt.Cleanup(func() {
			cancel()
			synctest.Wait()
		})
		if err := c.Start(ctx); err != nil {
			rt.Fatalf("Start failed: %v", err)
		}

		nEvents := rapid.IntRange(1, 20).Draw(rt, "nEvents")
		events := make([]store.WorkerEvent, nEvents)
		for i := range nEvents {
			name := rapid.SampledFrom(rlWorkerNames[:5]).Draw(rt, "evName")
			if rapid.IntRange(0, 3).Draw(rt, "evKind") == 0 {
				events[i] = store.WorkerEvent{
					Type:   store.WorkerEventDeleted,
					Worker: &ateapi.Worker{Metadata: &ateapi.ResourceMetadata{Name: name}},
				}
			} else {
				events[i] = store.WorkerEvent{
					Type:   store.WorkerEventUpdated,
					Worker: drawRLWorker(rt, name, rapid.Int64Range(1, 8).Draw(rt, "evVer")),
				}
			}
		}
		relistSnap, _ := drawRLSnapshot(rt)
		st.setSnapshot(relistSnap, 2)

		var bad atomic.Pointer[string]
		recordErr := func(msg string) {
			bad.CompareAndSwap(nil, &msg)
		}

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, ev := range events {
				st.send(ev)
			}
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, name := range rlWorkerNames[:3] {
				c.Forget(name)
			}
			c.AddHandler(func(w *ateapi.Worker) {
				if w == nil {
					recordErr("handler received nil worker")
				}
			})
		}()
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				queries := []struct {
					nodes []string
					lbls  [][2]string
				}{
					{},
					{nodes: []string{"n0"}},
					{nodes: []string{"n0", "n1", "n2", "n0"}},
					{lbls: [][2]string{{"pool", "a"}}},
					{nodes: []string{"n0", "n1"}, lbls: [][2]string{{"empty", ""}}},
				}
				for range 6 {
					for _, q := range queries {
						seen := make(map[string]bool)
						err := c.ForEachMatching(q.nodes, q.lbls, func(w *ateapi.Worker) bool {
							if w == nil {
								recordErr("ForEachMatching returned nil worker")
								return false
							}
							name := w.GetMetadata().GetName()
							if seen[name] {
								recordErr(fmt.Sprintf("ForEachMatching duplicate %q", name))
								return false
							}
							seen[name] = true
							return true
						})
						if err != nil {
							recordErr(fmt.Sprintf("ForEachMatching err: %v", err))
						}
					}
					if ws, err := c.Workers(); err != nil {
						recordErr(fmt.Sprintf("Workers err: %v", err))
					} else {
						for _, w := range ws {
							if w == nil {
								recordErr("Workers returned nil worker")
							}
						}
					}
				}
			}()
		}
		wg.Wait()
		synctest.Wait()

		// Phase 2: race relist against concurrent readers and AddHandler.
		// Concurrent relist + Forget hits a real data race on len(newMap) at
		// workercache.go:415 and is reproduced in rl_bug_repro_test.go.
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := c.relist(ctx); err != nil {
				recordErr(fmt.Sprintf("relist failed: %v", err))
			}
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.AddHandler(func(w *ateapi.Worker) {
				if w == nil {
					recordErr("handler received nil worker during relist")
				}
			})
		}()
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 6 {
					seen := make(map[string]bool)
					if err := c.ForEachMatching([]string{"n0", "n1"}, nil, func(w *ateapi.Worker) bool {
						if w == nil {
							recordErr("ForEachMatching returned nil worker during relist")
							return false
						}
						name := w.GetMetadata().GetName()
						if seen[name] {
							recordErr(fmt.Sprintf("ForEachMatching duplicate %q during relist", name))
							return false
						}
						seen[name] = true
						return true
					}); err != nil {
						recordErr(fmt.Sprintf("ForEachMatching err during relist: %v", err))
					}
					if _, err := c.Workers(); err != nil {
						recordErr(fmt.Sprintf("Workers err during relist: %v", err))
					}
				}
			}()
		}
		wg.Wait()
		synctest.Wait()

		if msg := bad.Load(); msg != nil {
			rt.Fatal(*msg)
		}

		// Snapshot the settled canonical map and verify every secondary index matches it.
		final := make(map[string]*ateapi.Worker)
		ws, err := c.Workers()
		if err != nil {
			rt.Fatalf("final Workers() failed: %v", err)
		}
		for _, w := range ws {
			final[w.GetMetadata().GetName()] = w
		}
		assertCacheMatchesModel(rt, c, final)

		for _, name := range slices.Sorted(maps.Keys(final)) {
			c.Forget(name)
		}
		assertCacheMatchesModel(rt, c, map[string]*ateapi.Worker{})

		cancel()
		synctest.Wait()
		opens, closes := st.watchCounts()
		if opens != closes {
			rt.Fatalf("leaked watch: opens=%d closes=%d", opens, closes)
		}
	})
}
