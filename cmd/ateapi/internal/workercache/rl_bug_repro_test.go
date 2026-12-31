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

// FORK-ONLY(substrate-rl): reproduction for data race between Cache.relist and Cache.Forget.

package workercache

import (
	"context"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/cmd/ateapi/internal/store"
)

type rlRaceStore struct {
	worker  *ateapi.Worker
	watches chan chan store.WorkerEvent
	listed  chan struct{}
}

func (s *rlRaceStore) ListWorkers(context.Context, store.ListOptions) (store.ListResponse[*ateapi.Worker], error) {
	select {
	case s.listed <- struct{}{}:
	default:
	}
	return store.ListResponse[*ateapi.Worker]{Items: []*ateapi.Worker{s.worker}}, nil
}

func (s *rlRaceStore) WatchWorkers(context.Context) (*store.WorkerWatch, error) {
	ch := make(chan store.WorkerEvent)
	s.watches <- ch
	return store.NewWorkerWatch(ch, func() {}), nil
}

// TestRLBugRepro_WorkerCacheRelistForgetDataRace reproduces a data race in
// Cache.relist (workercache.go:409-415) against Cache.Forget
// (workercache.go:355-362) using only the exported Cache API.
//
// relist publishes c.workers = newMap, unlocks c.mu, and then reads
// len(newMap) to build the slog.Int("count", ...) argument. A concurrent
// Cache.Forget (called from controlapi/workflow_resume.go:536 when
// BindActorToWorker returns ErrWorkerNotFound) locks c.mu and executes
// delete(c.workers, name) on the same map. Requires -race to fail; without
// -race this test passes because Go's len(map) does not panic on concurrent
// deletion.
func TestRLBugRepro_WorkerCacheRelistForgetDataRace(t *testing.T) {
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(prev) })

	w := &ateapi.Worker{
		Metadata: &ateapi.ResourceMetadata{Name: "w0", Version: 1},
		NodeName: "n0",
	}
	st := &rlRaceStore{
		worker:  w,
		watches: make(chan chan store.WorkerEvent, 4),
		listed:  make(chan struct{}, 1),
	}

	ctx, cancel := context.WithCancel(t.Context())
	c := New(st, time.Hour)
	if err := c.Start(ctx); err != nil {
		cancel()
		t.Fatalf("Start: %v", err)
	}
	curWatch := <-st.watches
	<-st.listed

	var stop atomic.Bool
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				c.Forget("w0")
				runtime.Gosched()
			}
		}()
	}

	// Each closed watch channel triggers watchEvents -> resync -> sync -> relist
	// immediately on the first backoff step, with no unexported calls.
	for range 2000 {
		close(curWatch)
		curWatch = <-st.watches
		<-st.listed
	}

	stop.Store(true)
	cancel()
	wg.Wait()
}
