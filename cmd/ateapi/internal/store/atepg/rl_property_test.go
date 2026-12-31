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

// FORK-ONLY(substrate-rl): property-based, differential, and leak tests for atepg.

package atepg

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/cmd/ateapi/internal/authz"
	"go.ate.dev/substrate/cmd/ateapi/internal/store"
	"go.ate.dev/substrate/internal/resources"
	"go.uber.org/goleak"
	"google.golang.org/protobuf/proto"
	"pgregory.net/rapid"
)

func assertNoLeakedLocksOrConns(tb rapid.TB, ctx context.Context, pool *pgxpool.Pool) {
	tb.Helper()
	var advisory int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_locks
		WHERE locktype = 'advisory'
		  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&advisory); err != nil {
		tb.Fatalf("querying pg_locks: %v", err)
	}
	if advisory != 0 {
		tb.Fatalf("leaked %d advisory lock(s) in pg_locks", advisory)
	}
	if got := pool.Stat().AcquiredConns(); got != 0 {
		tb.Fatalf("pool.Stat().AcquiredConns() = %d, want 0", got)
	}
}

func stopMaintenance(p *Persistence) {
	p.stopMaintenance()
	<-p.maintenanceDone
}

func isDeadlock(err error) bool {
	return pgErrCode(err) == "40P01"
}

// newRLPersistenceInSchema creates an isolated-schema Persistence with
// background maintenance stopped. When dropAtespaceFKs is true it delegates to
// setupPersistenceWithoutAtespaceFKs, which also installs a test PolicyManager.
func newRLPersistenceInSchema(t *testing.T, schema string, dropAtespaceFKs bool) *Persistence {
	t.Helper()
	var p *Persistence
	if dropAtespaceFKs {
		p = setupPersistenceWithoutAtespaceFKs(t, schema)
	} else {
		pool := migratedPool(t, schema)
		var err error
		p, err = NewPersistence(t.Context(), pool)
		if err != nil {
			t.Fatalf("NewPersistence(%q): %v", schema, err)
		}
		t.Cleanup(p.Close)
	}
	stopMaintenance(p)
	return p
}

func TestRLAtepg_BindReleaseDifferentialAndConcurrent(t *testing.T) {
	p := newRLPersistenceInSchema(t, "rl-bind-release", false)
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	ctx := t.Context()
	createTestAtespace(t, p, "ns")

	errAdmitFull := errors.New("admit: worker full")
	errMutateFail := errors.New("mutate: rejected")

	var reach struct {
		runs            int
		seqBound        int
		seqReleased     int
		seqAlreadyBound int
		seqAdmitReject  int
		seqConflict     int
		seqWorkerGone   int
		seqUIDMismatch  int
		seqBindMutFail  int
		concBound       int
		concReleased    int
		concConflict    int
		concAdmitFull   int
		concWorkerDel   int
	}

	// Sequential differential check against an in-memory model, followed by
	// concurrent overlapping bind/release/delete-worker waves on the same DB.
	rapid.Check(t, func(rt *rapid.T) {
		reach.runs++
		if _, err := p.pool.Exec(ctx, `DELETE FROM worker_assignments; DELETE FROM actors; DELETE FROM workers; DELETE FROM worker_outbox`); err != nil {
			rt.Fatalf("resetting tables: %v", err)
		}

		type modelWorker struct {
			capActors int32
			capCPU    int64
			capMem    int64
			version   int64
			alive     bool
		}
		type modelActor struct {
			uid     string
			version int64
			worker  string
			cpu     int64
			mem     int64
		}
		type wantOutboxEv struct {
			evType  store.WorkerEventType
			worker  string
			version int64
			actors  int32
			cpu     int64
			mem     int64
		}

		workerNames := []string{"w0", "w1"}
		actorNames := []string{"a0", "a1", "a2"}
		mw := make(map[string]*modelWorker, len(workerNames))
		ma := make(map[string]*modelActor, len(actorNames))
		var wantOutbox []wantOutboxEv

		for _, wn := range workerNames {
			capA := rapid.Int32Range(1, 3).Draw(rt, "capA_"+wn)
			capC := rapid.SampledFrom([]int64{1000, 2000, 4000}).Draw(rt, "capC_"+wn)
			capM := rapid.SampledFrom([]int64{1 << 20, 4 << 20}).Draw(rt, "capM_"+wn)
			if _, err := p.CreateWorker(ctx, &ateapi.Worker{
				Metadata:        &ateapi.ResourceMetadata{Name: wn},
				WorkerNamespace: "ns",
				WorkerPool:      "pool",
				WorkerPod:       wn,
				Status: &ateapi.WorkerStatus{
					Capacity: &ateapi.WorkerResources{Actors: capA, CpuMillicores: capC, MemoryBytes: capM},
				},
			}); err != nil {
				rt.Fatalf("CreateWorker(%s): %v", wn, err)
			}
			mw[wn] = &modelWorker{capActors: capA, capCPU: capC, capMem: capM, version: 1, alive: true}
			wantOutbox = append(wantOutbox, wantOutboxEv{
				evType: store.WorkerEventCreated, worker: wn, version: 1,
			})
		}
		for _, an := range actorNames {
			a, err := p.CreateActor(ctx, &ateapi.Actor{
				Metadata: &ateapi.ResourceMetadata{Atespace: "ns", Name: an},
				Status:   &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_SUSPENDED},
			})
			if err != nil {
				rt.Fatalf("CreateActor(%s): %v", an, err)
			}
			ma[an] = &modelActor{uid: a.GetMetadata().GetUid(), version: a.GetMetadata().GetVersion()}
		}

		modelAlloc := func(wn string) (int32, int64, int64) {
			var cnt int32
			var cpu, mem int64
			for _, a := range ma {
				if a.worker == wn {
					cnt++
					cpu += a.cpu
					mem += a.mem
				}
			}
			return cnt, cpu, mem
		}

		admitCap := func(cpu, mem int64) func(*ateapi.Worker) error {
			return func(w *ateapi.Worker) error {
				c := w.GetStatus().GetCapacity()
				u := w.GetStatus().GetAllocated()
				if u.GetActors() >= c.GetActors() ||
					c.GetCpuMillicores()-u.GetCpuMillicores() < cpu ||
					c.GetMemoryBytes()-u.GetMemoryBytes() < mem {
					return errAdmitFull
				}
				return nil
			}
		}

		// Part A: sequential differential steps.
		seqSteps := rapid.IntRange(1, 6).Draw(rt, "seqSteps")
		for range seqSteps {
			an := rapid.SampledFrom([]string{"a0", "a0", "a1", "a2"}).Draw(rt, "an")
			wn := rapid.SampledFrom([]string{"w0", "w0", "w1", "w1", "missing"}).Draw(rt, "wn")
			ref := resources.ActorRef{Atespace: "ns", Name: an}
			cur := ma[an]
			stale := rapid.IntRange(0, 5).Draw(rt, "stale") == 5
			pre := store.Precondition{UID: cur.uid, Version: cur.version}
			if stale {
				pre.Version++
			}
			if rapid.IntRange(0, 2).Draw(rt, "isBind") != 2 {
				cpu := rapid.SampledFrom([]int64{0, 500, 500, 1000, 3000}).Draw(rt, "cpu")
				mem := rapid.SampledFrom([]int64{0, 512 << 10, 512 << 10, 2 << 20}).Draw(rt, "mem")
				badAsgnUID := rapid.IntRange(0, 6).Draw(rt, "badAsgnUID") == 3
				failBindMut := rapid.IntRange(0, 6).Draw(rt, "failBindMut") == 3
				asgnUID := cur.uid
				if badAsgnUID {
					asgnUID = "other-uid"
				}
				asgn := &ateapi.ActorAssignment{
					Actor:     &ateapi.ObjectRef{Atespace: "ns", Name: an},
					ActorUid:  asgnUID,
					Resources: resources.CPUMemory(cpu, mem),
				}
				got, err := p.BindActorToWorker(ctx, wn, asgn, admitCap(cpu, mem), ref, pre, func(a *ateapi.Actor) error {
					if failBindMut {
						return errMutateFail
					}
					a.Status.State = ateapi.ActorState_ACTOR_STATE_RUNNING
					a.Status.WorkerAssignment = &ateapi.WorkerAssignment{Worker: &ateapi.ObjectRef{Name: wn}}
					return nil
				})
				w := mw[wn]
				cnt, uCPU, uMem := modelAlloc(wn)
				switch {
				case badAsgnUID:
					if err == nil || errors.Is(err, store.ErrWorkerNotFound) || errors.Is(err, errAdmitFull) || errors.Is(err, store.ErrVersionConflict) || errors.Is(err, errMutateFail) {
						rt.Fatalf("bind mismatched assignment UID err = %v, want UID-mismatch error", err)
					}
					reach.seqUIDMismatch++
				case w == nil || !w.alive:
					if !errors.Is(err, store.ErrWorkerNotFound) {
						rt.Fatalf("bind missing worker err = %v, want ErrWorkerNotFound", err)
					}
					reach.seqWorkerGone++
				case cnt >= w.capActors || w.capCPU-uCPU < cpu || w.capMem-uMem < mem:
					if !errors.Is(err, errAdmitFull) {
						rt.Fatalf("bind full worker err = %v, want errAdmitFull", err)
					}
					reach.seqAdmitReject++
				case stale:
					if !errors.Is(err, store.ErrVersionConflict) {
						rt.Fatalf("bind stale err = %v, want ErrVersionConflict", err)
					}
					reach.seqConflict++
				case failBindMut:
					if !errors.Is(err, errMutateFail) {
						rt.Fatalf("bind failMut err = %v, want errMutateFail", err)
					}
					reach.seqBindMutFail++
				case cur.worker != "":
					if err == nil {
						rt.Fatalf("bind already-bound actor %s succeeded", an)
					}
					reach.seqAlreadyBound++
				default:
					if err != nil {
						rt.Fatalf("bind(%s, %s) failed: %v", wn, an, err)
					}
					cur.version++
					cur.worker, cur.cpu, cur.mem = wn, cpu, mem
					w.version++
					nCnt, nCPU, nMem := modelAlloc(wn)
					wantOutbox = append(wantOutbox, wantOutboxEv{
						evType: store.WorkerEventUpdated, worker: wn, version: w.version,
						actors: nCnt, cpu: nCPU, mem: nMem,
					})
					if got.GetMetadata().GetVersion() != cur.version {
						rt.Fatalf("bound version = %d, want %d", got.GetMetadata().GetVersion(), cur.version)
					}
					reach.seqBound++
				}
			} else {
				failMut := rapid.IntRange(0, 4).Draw(rt, "failMut") == 0
				got, err := p.UpdateActorAndRelease(ctx, ref, pre, func(a *ateapi.Actor) error {
					if failMut {
						return errMutateFail
					}
					a.Status.State = ateapi.ActorState_ACTOR_STATE_SUSPENDED
					a.Status.WorkerAssignment = nil
					return nil
				})
				switch {
				case stale:
					if !errors.Is(err, store.ErrVersionConflict) {
						rt.Fatalf("release stale err = %v, want ErrVersionConflict", err)
					}
					reach.seqConflict++
				case failMut:
					if !errors.Is(err, errMutateFail) {
						rt.Fatalf("release failMut err = %v, want errMutateFail", err)
					}
				default:
					if err != nil {
						rt.Fatalf("release(%s) failed: %v", an, err)
					}
					prevW := cur.worker
					cur.version++
					cur.worker, cur.cpu, cur.mem = "", 0, 0
					if prevW != "" {
						mw[prevW].version++
						nCnt, nCPU, nMem := modelAlloc(prevW)
						wantOutbox = append(wantOutbox, wantOutboxEv{
							evType: store.WorkerEventUpdated, worker: prevW, version: mw[prevW].version,
							actors: nCnt, cpu: nCPU, mem: nMem,
						})
						reach.seqReleased++
					}
					if got.GetMetadata().GetVersion() != cur.version {
						rt.Fatalf("released version = %d, want %d", got.GetMetadata().GetVersion(), cur.version)
					}
				}
			}
		}

		var gotOutbox []wantOutboxEv
		func() {
			rows, err := p.pool.Query(ctx, `SELECT payload FROM worker_outbox ORDER BY xid ASC`)
			if err != nil {
				rt.Fatalf("querying outbox: %v", err)
			}
			defer rows.Close()
			for rows.Next() {
				var payload []byte
				if err := rows.Scan(&payload); err != nil {
					rt.Fatalf("scanning outbox: %v", err)
				}
				ev, err := unmarshalWorkerEvent(payload)
				if err != nil {
					rt.Fatalf("unmarshal outbox: %v", err)
				}
				alloc := ev.Worker.GetStatus().GetAllocated()
				gotOutbox = append(gotOutbox, wantOutboxEv{
					evType:  ev.Type,
					worker:  ev.Worker.GetMetadata().GetName(),
					version: ev.Worker.GetMetadata().GetVersion(),
					actors:  alloc.GetActors(),
					cpu:     alloc.GetCpuMillicores(),
					mem:     alloc.GetMemoryBytes(),
				})
			}
			if err := rows.Err(); err != nil {
				rt.Fatalf("iterating outbox: %v", err)
			}
		}()
		if len(gotOutbox) != len(wantOutbox) {
			rt.Fatalf("outbox events after sequential steps = %+v, want %+v", gotOutbox, wantOutbox)
		}
		for i := range wantOutbox {
			if gotOutbox[i] != wantOutbox[i] {
				rt.Fatalf("outbox event[%d] = %+v, want %+v", i, gotOutbox[i], wantOutbox[i])
			}
		}

		// Part B: concurrent wave of binds (on actors observed unassigned,
		// matching workflow_resume), releases, and worker deletes.
		type concOp struct {
			kind string
			an   string
			wn   string
			cpu  int64
			mem  int64
		}
		nOps := rapid.IntRange(1, 6).Draw(rt, "nConc")
		ops := make([]concOp, nOps)
		for i := range nOps {
			ops[i] = concOp{
				kind: rapid.SampledFrom([]string{"bind", "bind", "release", "release", "del_worker"}).Draw(rt, "cKind"),
				an:   rapid.SampledFrom(actorNames).Draw(rt, "cAn"),
				wn:   rapid.SampledFrom(workerNames).Draw(rt, "cWn"),
				cpu:  rapid.SampledFrom([]int64{0, 500, 1000}).Draw(rt, "cCPU"),
				mem:  rapid.SampledFrom([]int64{0, 512 << 10, 1 << 20}).Draw(rt, "cMem"),
			}
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		var bad atomic.Pointer[string]
		var cBound, cRel, cConf, cFull, cWDel atomic.Int64
		fail := func(msg string) { bad.CompareAndSwap(nil, &msg) }

		for _, op := range ops {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				ref := resources.ActorRef{Atespace: "ns", Name: op.an}
				switch op.kind {
				case "bind":
					a, err := p.GetActor(ctx, ref)
					if err != nil {
						fail(fmt.Sprintf("GetActor(%s): %v", op.an, err))
						return
					}
					if a.GetStatus().GetWorkerAssignment() != nil {
						return
					}
					asgn := &ateapi.ActorAssignment{
						Actor:     &ateapi.ObjectRef{Atespace: "ns", Name: op.an},
						ActorUid:  a.GetMetadata().GetUid(),
						Resources: resources.CPUMemory(op.cpu, op.mem),
					}
					_, err = p.BindActorToWorker(ctx, op.wn, asgn, admitCap(op.cpu, op.mem), ref, store.PreconditionFrom(a), func(to *ateapi.Actor) error {
						to.Status.State = ateapi.ActorState_ACTOR_STATE_RUNNING
						to.Status.WorkerAssignment = &ateapi.WorkerAssignment{Worker: &ateapi.ObjectRef{Name: op.wn}}
						return nil
					})
					switch {
					case err == nil:
						cBound.Add(1)
					case errors.Is(err, store.ErrVersionConflict):
						cConf.Add(1)
					case errors.Is(err, errAdmitFull):
						cFull.Add(1)
					case errors.Is(err, store.ErrWorkerNotFound):
					case isDeadlock(err):
						fail(fmt.Sprintf("deadlock in BindActorToWorker: %v", err))
					default:
						fail(fmt.Sprintf("unexpected BindActorToWorker err: %v", err))
					}
				case "release":
					a, err := p.GetActor(ctx, ref)
					if err != nil {
						fail(fmt.Sprintf("GetActor(%s): %v", op.an, err))
						return
					}
					_, err = p.UpdateActorAndRelease(ctx, ref, store.PreconditionFrom(a), func(to *ateapi.Actor) error {
						to.Status.State = ateapi.ActorState_ACTOR_STATE_SUSPENDED
						to.Status.WorkerAssignment = nil
						return nil
					})
					switch {
					case err == nil:
						cRel.Add(1)
					case errors.Is(err, store.ErrVersionConflict):
						cConf.Add(1)
					case isDeadlock(err):
						fail(fmt.Sprintf("deadlock in UpdateActorAndRelease: %v", err))
					default:
						fail(fmt.Sprintf("unexpected UpdateActorAndRelease err: %v", err))
					}
				case "del_worker":
					_, err := p.DeleteWorker(ctx, op.wn, store.Precondition{})
					switch {
					case err == nil:
						cWDel.Add(1)
					case errors.Is(err, store.ErrFailedPrecondition), errors.Is(err, store.ErrNotFound):
					case isDeadlock(err):
						fail(fmt.Sprintf("deadlock in DeleteWorker: %v", err))
					default:
						fail(fmt.Sprintf("unexpected DeleteWorker err: %v", err))
					}
				}
			}()
		}
		close(start)
		wg.Wait()

		if msg := bad.Load(); msg != nil {
			rt.Fatal(*msg)
		}
		reach.concBound += int(cBound.Load())
		reach.concReleased += int(cRel.Load())
		reach.concConflict += int(cConf.Load())
		reach.concAdmitFull += int(cFull.Load())
		reach.concWorkerDel += int(cWDel.Load())

		// Verify 1:1 consistency between actors, worker_assignments, and worker.Status.Allocated.
		assignedByUID := make(map[string]string)
		for _, wn := range workerNames {
			page, err := p.ListWorkerAssignments(ctx, wn, store.ListOptions{})
			if err != nil {
				rt.Fatalf("ListWorkerAssignments(%s): %v", wn, err)
			}
			w, err := p.GetWorker(ctx, wn)
			if errors.Is(err, store.ErrNotFound) {
				if len(page.Items) != 0 {
					rt.Fatalf("deleted worker %s still has %d assignment(s)", wn, len(page.Items))
				}
				continue
			}
			if err != nil {
				rt.Fatalf("GetWorker(%s): %v", wn, err)
			}
			wantAlloc := resources.SumAllocated(page.Items)
			if !proto.Equal(w.GetStatus().GetAllocated(), wantAlloc) {
				rt.Fatalf("worker %s allocated = %v, want %v", wn, w.GetStatus().GetAllocated(), wantAlloc)
			}
			c := w.GetStatus().GetCapacity()
			if wantAlloc.GetActors() > c.GetActors() ||
				wantAlloc.GetCpuMillicores() > c.GetCpuMillicores() ||
				wantAlloc.GetMemoryBytes() > c.GetMemoryBytes() {
				rt.Fatalf("worker %s exceeded capacity: alloc=%v cap=%v", wn, wantAlloc, c)
			}
			for _, item := range page.Items {
				if prev, dup := assignedByUID[item.GetActorUid()]; dup {
					rt.Fatalf("actor %s double-bound to %s and %s", item.GetActorUid(), prev, wn)
				}
				assignedByUID[item.GetActorUid()] = wn
			}
		}
		for _, an := range actorNames {
			a, err := p.GetActor(ctx, resources.ActorRef{Atespace: "ns", Name: an})
			if err != nil {
				rt.Fatalf("GetActor(%s): %v", an, err)
			}
			gotW := a.GetStatus().GetWorkerAssignment().GetWorker().GetName()
			wantW := assignedByUID[a.GetMetadata().GetUid()]
			if gotW != wantW {
				rt.Fatalf("actor %s claims worker %q, assignment table has %q", an, gotW, wantW)
			}
		}
		assertNoLeakedLocksOrConns(rt, ctx, p.pool)
	})

	t.Logf("reach: %+v", reach)
}

func TestRLAtepg_LeaseCleanupConcurrent(t *testing.T) {
	p := newRLPersistenceInSchema(t, "rl-lease-cleanup", false)
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	ctx := t.Context()

	var reach struct {
		runs       int
		acquired   int
		renewed    int
		released   int
		cleaned    int
		multiBatch int
		wrongToken int
	}

	rapid.Check(t, func(rt *rapid.T) {
		reach.runs++
		if _, err := p.pool.Exec(ctx, `DELETE FROM leases`); err != nil {
			rt.Fatalf("clearing leases: %v", err)
		}

		// Seed 4 contested keys: 0=absent, 1=expired(-1m), 2=expired(-1us), 3=live(+1h).
		keys := []string{"k0", "k1", "k2", "k3"}
		initialLive := make(map[string]bool)
		allowRelease := make(map[string]bool)
		for _, k := range keys {
			state := rapid.IntRange(0, 3).Draw(rt, "seed_"+k)
			switch state {
			case 1:
				if _, err := p.pool.Exec(ctx, `INSERT INTO leases (key, token, expires_at) VALUES ($1, 'old', clock_timestamp() - interval '1 minute')`, k); err != nil {
					rt.Fatalf("seed expired %s: %v", k, err)
				}
			case 2:
				if _, err := p.pool.Exec(ctx, `INSERT INTO leases (key, token, expires_at) VALUES ($1, 'old', clock_timestamp() - interval '1 microsecond')`, k); err != nil {
					rt.Fatalf("seed boundary %s: %v", k, err)
				}
			case 3:
				if _, err := p.pool.Exec(ctx, `INSERT INTO leases (key, token, expires_at) VALUES ($1, 'live', clock_timestamp() + interval '1 hour')`, k); err != nil {
					rt.Fatalf("seed live %s: %v", k, err)
				}
				initialLive[k] = true
				allowRelease[k] = rapid.Bool().Draw(rt, "rel_"+k)
			}
		}

		// Occasionally seed past 3*leaseCleanupBatch so the 2 concurrent plus 1
		// final cleanup calls cannot clear all rows in a single batch each.
		if rapid.IntRange(0, 14).Draw(rt, "bulk") == 0 {
			extra := 3*leaseCleanupBatch + rapid.IntRange(5, 25).Draw(rt, "extra")
			if _, err := p.pool.Exec(ctx, `
				INSERT INTO leases (key, token, expires_at)
				SELECT 'bulk-' || i, 'old', clock_timestamp() - interval '1 second'
				FROM generate_series(1, $1) AS i`, extra); err != nil {
				rt.Fatalf("seed bulk: %v", err)
			}
			reach.multiBatch++
		}

		// Matching-token renew on an already-expired (or absent) key must fail.
		for _, k := range keys {
			if !initialLive[k] {
				if ok, err := p.renewLease(ctx, k, "old", time.Hour); err != nil || ok {
					rt.Fatalf("renew expired/absent(%s, old) = (%v, %v), want (false, nil)", k, ok, err)
				}
			}
		}

		var (
			mu       sync.Mutex
			winners  = make(map[string][]string)
			released = make(map[string]bool)
			bad      atomic.Pointer[string]
			nAcq     atomic.Int64
			nRen     atomic.Int64
			nRel     atomic.Int64
			nClean   atomic.Int64
			nWrong   atomic.Int64
		)
		fail := func(msg string) { bad.CompareAndSwap(nil, &msg) }

		start := make(chan struct{})
		var wg sync.WaitGroup

		// Two concurrent cleanup passes.
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				d, err := p.cleanupExpiredLeases(ctx)
				if err != nil {
					fail(fmt.Sprintf("cleanupExpiredLeases: %v", err))
					return
				}
				nClean.Add(d)
			}()
		}

		// Concurrent acquire, renew, and release workers on the contested keys.
		for i, k := range keys {
			for g := range 2 {
				tok := fmt.Sprintf("tok-%d-%d", i, g)
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					ok, err := p.acquireLease(ctx, k, tok, time.Hour)
					if err != nil {
						fail(fmt.Sprintf("acquireLease(%s): %v", k, err))
						return
					}
					if ok {
						nAcq.Add(1)
						mu.Lock()
						winners[k] = append(winners[k], tok)
						mu.Unlock()
					}
				}()
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				// Wrong-token renew and release must never disturb a live lease.
				if ok, err := p.renewLease(ctx, k, "wrong", time.Hour); err != nil || ok {
					fail(fmt.Sprintf("wrong-token renew(%s) = (%v, %v)", k, ok, err))
					return
				}
				if err := p.releaseLease(ctx, k, "wrong"); err != nil {
					fail(fmt.Sprintf("wrong-token release(%s): %v", k, err))
					return
				}
				nWrong.Add(1)
				if !initialLive[k] {
					if ok, err := p.renewLease(ctx, k, "old", time.Hour); err != nil || ok {
						fail(fmt.Sprintf("concurrent renew expired(%s, old) = (%v, %v)", k, ok, err))
						return
					}
				}
				if initialLive[k] {
					if allowRelease[k] {
						if err := p.releaseLease(ctx, k, "live"); err != nil {
							fail(fmt.Sprintf("release(%s): %v", k, err))
							return
						}
						mu.Lock()
						released[k] = true
						mu.Unlock()
						nRel.Add(1)
					} else {
						ok, err := p.renewLease(ctx, k, "live", 2*time.Hour)
						if err != nil || !ok {
							fail(fmt.Sprintf("renew live(%s) = (%v, %v), want (true, nil)", k, ok, err))
							return
						}
						nRen.Add(1)
					}
				}
			}()
		}
		close(start)
		wg.Wait()

		if msg := bad.Load(); msg != nil {
			rt.Fatal(*msg)
		}

		// Final cleanup must remove any remaining expired rows and keep every live one.
		d, err := p.cleanupExpiredLeases(ctx)
		if err != nil {
			rt.Fatalf("final cleanupExpiredLeases: %v", err)
		}
		nClean.Add(d)

		var expiredLeft int
		if err := p.pool.QueryRow(ctx, `SELECT count(*) FROM leases WHERE expires_at <= clock_timestamp()`).Scan(&expiredLeft); err != nil {
			rt.Fatalf("counting expired leases: %v", err)
		}
		if expiredLeft != 0 {
			rt.Fatalf("%d expired lease(s) remained after cleanup", expiredLeft)
		}

		for _, k := range keys {
			ws := winners[k]
			if len(ws) > 1 {
				rt.Fatalf("key %s acquired by multiple callers: %v", k, ws)
			}
			var wantTok string
			switch {
			case initialLive[k] && !released[k]:
				if len(ws) != 0 {
					rt.Fatalf("live key %s stolen by %v", k, ws)
				}
				wantTok = "live"
			case len(ws) == 1:
				wantTok = ws[0]
			case !initialLive[k]:
				rt.Fatalf("free/expired key %s had 0 winners among 2 acquirers", k)
			}
			if wantTok == "" {
				var cnt int
				if err := p.pool.QueryRow(ctx, `SELECT count(*) FROM leases WHERE key = $1`, k).Scan(&cnt); err != nil {
					rt.Fatalf("counting %s: %v", k, err)
				}
				if cnt != 0 {
					rt.Fatalf("released key %s still has %d row(s)", k, cnt)
				}
				continue
			}
			var gotTok string
			if err := p.pool.QueryRow(ctx, `SELECT token FROM leases WHERE key = $1`, k).Scan(&gotTok); err != nil {
				rt.Fatalf("live key %s (want %q) missing after cleanup: %v", k, wantTok, err)
			}
			if gotTok != wantTok {
				rt.Fatalf("key %s token = %q, want %q", k, gotTok, wantTok)
			}
		}

		reach.acquired += int(nAcq.Load())
		reach.renewed += int(nRen.Load())
		reach.released += int(nRel.Load())
		reach.cleaned += int(nClean.Load())
		reach.wrongToken += int(nWrong.Load())
		assertNoLeakedLocksOrConns(rt, ctx, p.pool)
	})

	t.Logf("reach: %+v", reach)
}

func TestRLAtepg_AtespaceAdvisoryLocksConcurrent(t *testing.T) {
	// Drop actors_atespace_fkey and tags_atespace_fk in an isolated schema so
	// the striped advisory locks and emptiness checks are tested on their own.
	p := newRLPersistenceInSchema(t, "rl-atespace-no-fk", true)
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	ctx := t.Context()

	var reach struct {
		runs       int
		nsCreated  int
		nsDeleted  int
		nsNonEmpty int
		actorOK    int
		actorNoNS  int
		tagOK      int
		policyOK   int
		policyUpd  int
		policyDel  int
	}

	rapid.Check(t, func(rt *rapid.T) {
		reach.runs++
		if _, err := p.pool.Exec(ctx, `DELETE FROM actors; DELETE FROM tags; DELETE FROM atespace_access_policies; DELETE FROM atespaces; DELETE FROM tuple; DELETE FROM changelog`); err != nil {
			rt.Fatalf("resetting tables: %v", err)
		}

		namespaces := []string{"ns-a", "ns-b"}
		for _, ns := range namespaces {
			if rapid.Bool().Draw(rt, "seed_"+ns) {
				if _, err := p.CreateAtespace(ctx, newTestAtespace(ns)); err != nil {
					rt.Fatalf("seed CreateAtespace(%s): %v", ns, err)
				}
				if rapid.Bool().Draw(rt, "seedPol_"+ns) {
					_, err := p.CreateAtespaceAccessPolicy(ctx, ns, &ateapi.AccessPolicy{
						Metadata: &ateapi.ResourceMetadata{Atespace: ns, Name: resources.SingletonName},
						Bindings: []*ateapi.Binding{{Role: authz.RoleViewer, Members: []string{"user:alice"}}},
					})
					if err != nil {
						rt.Fatalf("seed policy(%s): %v", ns, err)
					}
				}
			}
		}

		type op struct {
			kind string
			ns   string
			name string
			user string
		}
		nOps := rapid.IntRange(1, 8).Draw(rt, "nOps")
		ops := make([]op, nOps)
		for i := range nOps {
			ops[i] = op{
				kind: rapid.SampledFrom([]string{
					"create_ns", "delete_ns", "delete_ns",
					"create_actor", "delete_actor",
					"create_tag",
					"create_policy", "update_policy", "update_policy", "delete_policy", "delete_policy",
				}).Draw(rt, "kind"),
				ns:   rapid.SampledFrom(namespaces).Draw(rt, "ns"),
				name: rapid.SampledFrom([]string{"r0", "r1"}).Draw(rt, "name"),
				user: rapid.SampledFrom([]string{"user:alice", "user:bob"}).Draw(rt, "user"),
			}
		}

		var (
			bad                                              atomic.Pointer[string]
			cNS, dNS, neNS, aOK, aNoNS, tOK, pOK, pUpd, pDel atomic.Int64
			wg                                               sync.WaitGroup
			start                                            = make(chan struct{})
		)
		fail := func(msg string) { bad.CompareAndSwap(nil, &msg) }

		for _, o := range ops {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				switch o.kind {
				case "create_ns":
					_, err := p.CreateAtespace(ctx, newTestAtespace(o.ns))
					if err == nil {
						cNS.Add(1)
					} else if !errors.Is(err, store.ErrAlreadyExists) {
						fail(fmt.Sprintf("CreateAtespace(%s): %v", o.ns, err))
					}
				case "delete_ns":
					_, err := p.DeleteAtespace(ctx, o.ns, store.Precondition{})
					switch {
					case err == nil:
						dNS.Add(1)
					case errors.Is(err, store.ErrFailedPrecondition):
						neNS.Add(1)
					case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrVersionConflict):
					default:
						fail(fmt.Sprintf("DeleteAtespace(%s): %v", o.ns, err))
					}
				case "create_actor":
					_, err := p.CreateActor(ctx, &ateapi.Actor{
						Metadata: &ateapi.ResourceMetadata{Atespace: o.ns, Name: o.name},
						Status:   &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_SUSPENDED},
					})
					switch {
					case err == nil:
						aOK.Add(1)
					case errors.Is(err, store.ErrFailedPrecondition):
						aNoNS.Add(1)
					case errors.Is(err, store.ErrAlreadyExists):
					default:
						fail(fmt.Sprintf("CreateActor(%s/%s): %v", o.ns, o.name, err))
					}
				case "delete_actor":
					_, err := p.DeleteActor(ctx, resources.ActorRef{Atespace: o.ns, Name: o.name}, store.Precondition{})
					if err != nil && !errors.Is(err, store.ErrNotFound) {
						fail(fmt.Sprintf("DeleteActor(%s/%s): %v", o.ns, o.name, err))
					}
				case "create_tag":
					_, err := p.CreateTag(ctx, &ateapi.Tag{
						Metadata: &ateapi.ResourceMetadata{Atespace: o.ns, Name: o.name},
					})
					switch {
					case err == nil:
						tOK.Add(1)
					case errors.Is(err, store.ErrFailedPrecondition), errors.Is(err, store.ErrAlreadyExists):
					default:
						fail(fmt.Sprintf("CreateTag(%s/%s): %v", o.ns, o.name, err))
					}
				case "create_policy":
					_, err := p.CreateAtespaceAccessPolicy(ctx, o.ns, &ateapi.AccessPolicy{
						Metadata: &ateapi.ResourceMetadata{Atespace: o.ns, Name: resources.SingletonName},
						Bindings: []*ateapi.Binding{{Role: authz.RoleEditor, Members: []string{o.user}}},
					})
					switch {
					case err == nil:
						pOK.Add(1)
					case errors.Is(err, store.ErrAlreadyExists), errors.Is(err, store.ErrFailedPrecondition):
					default:
						fail(fmt.Sprintf("CreateAtespaceAccessPolicy(%s): %v", o.ns, err))
					}
				case "update_policy":
					cur, err := p.GetAtespaceAccessPolicy(ctx, o.ns)
					if errors.Is(err, store.ErrNotFound) {
						return
					}
					if err != nil {
						fail(fmt.Sprintf("GetAtespaceAccessPolicy(%s): %v", o.ns, err))
						return
					}
					_, err = p.UpdateAtespaceAccessPolicy(ctx, o.ns, store.PreconditionFrom(cur), func(pol *ateapi.AccessPolicy) error {
						pol.Bindings = []*ateapi.Binding{{Role: authz.RoleOwner, Members: []string{o.user}}}
						return nil
					})
					switch {
					case err == nil:
						pUpd.Add(1)
					case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrVersionConflict), errors.Is(err, store.ErrUIDConflict):
					default:
						fail(fmt.Sprintf("UpdateAtespaceAccessPolicy(%s): %v", o.ns, err))
					}
				case "delete_policy":
					_, err := p.DeleteAtespaceAccessPolicy(ctx, o.ns, store.Precondition{})
					switch {
					case err == nil:
						pDel.Add(1)
					case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrVersionConflict):
					default:
						fail(fmt.Sprintf("DeleteAtespaceAccessPolicy(%s): %v", o.ns, err))
					}
				}
			}()
		}
		close(start)
		wg.Wait()

		if msg := bad.Load(); msg != nil {
			rt.Fatal(*msg)
		}

		var orphanActors, orphanTags, orphanPolicies, orphanTuples int
		if err := p.pool.QueryRow(ctx, `
			SELECT
				(SELECT count(*) FROM actors a WHERE NOT EXISTS (SELECT 1 FROM atespaces s WHERE s.name = a.atespace)),
				(SELECT count(*) FROM tags t WHERE NOT EXISTS (SELECT 1 FROM atespaces s WHERE s.name = t.atespace)),
				(SELECT count(*) FROM atespace_access_policies ap WHERE NOT EXISTS (SELECT 1 FROM atespaces s WHERE s.name = ap.atespace_name)),
				(SELECT count(*) FROM tuple tu WHERE tu.object_type = 'atespace' AND NOT EXISTS (SELECT 1 FROM atespaces s WHERE s.name = tu.object_id))`).
			Scan(&orphanActors, &orphanTags, &orphanPolicies, &orphanTuples); err != nil {
			rt.Fatalf("checking orphans: %v", err)
		}
		if orphanActors != 0 || orphanTags != 0 || orphanPolicies != 0 || orphanTuples != 0 {
			rt.Fatalf("orphans found: actors=%d tags=%d policies=%d tuples=%d",
				orphanActors, orphanTags, orphanPolicies, orphanTuples)
		}

		// Every live atespace's OpenFGA tuples must match its stored AccessPolicy.
		for _, ns := range namespaces {
			want := make(map[string]struct{})
			pol, err := p.GetAtespaceAccessPolicy(ctx, ns)
			if err == nil {
				for _, b := range pol.GetBindings() {
					for _, m := range b.GetMembers() {
						want[b.GetRole()+"|"+m] = struct{}{}
					}
				}
			} else if !errors.Is(err, store.ErrNotFound) {
				rt.Fatalf("GetAtespaceAccessPolicy(%s): %v", ns, err)
			}
			rows, err := p.pool.Query(ctx, `SELECT relation, _user FROM tuple WHERE object_type = 'atespace' AND object_id = $1`, ns)
			if err != nil {
				rt.Fatalf("querying tuples for %s: %v", ns, err)
			}
			got := make(map[string]struct{})
			for rows.Next() {
				var rel, user string
				if err := rows.Scan(&rel, &user); err != nil {
					rows.Close()
					rt.Fatalf("scanning tuple: %v", err)
				}
				got[rel+"|"+user] = struct{}{}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				rt.Fatalf("iterating tuples: %v", err)
			}
			if !maps.Equal(got, want) {
				rt.Fatalf("atespace %s tuples = %v, want %v", ns, got, want)
			}
		}

		reach.nsCreated += int(cNS.Load())
		reach.nsDeleted += int(dNS.Load())
		reach.nsNonEmpty += int(neNS.Load())
		reach.actorOK += int(aOK.Load())
		reach.actorNoNS += int(aNoNS.Load())
		reach.tagOK += int(tOK.Load())
		reach.policyOK += int(pOK.Load())
		reach.policyUpd += int(pUpd.Load())
		reach.policyDel += int(pDel.Load())
		// Synchronized stripe check: hold a shared advisory lock on one drawn
		// stripe (0..63) and verify DeleteAtespace blocks until it finishes,
		// so an uncommitted child insert cannot slip past the emptiness check.
		if rapid.IntRange(0, 3).Draw(rt, "stripeProbe") == 0 {
			stripe := rapid.Int32Range(0, atespaceLockStripes-1).Draw(rt, "stripe")
			insertChild := rapid.Bool().Draw(rt, "insertChild")
			func() {
				const lockNS = "ns-lock"
				if _, err := p.CreateAtespace(ctx, newTestAtespace(lockNS)); err != nil {
					rt.Fatalf("CreateAtespace(%s): %v", lockNS, err)
				}
				probeCtx, cancelProbe := context.WithTimeout(ctx, 10*time.Second)
				defer cancelProbe()

				tx, err := p.pool.Begin(probeCtx)
				if err != nil {
					rt.Fatalf("Begin stripe probe: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()

				if _, err := tx.Exec(probeCtx, atespaceSharedLockSQL, atespaceLockNamespacePrefix, lockNS, stripe); err != nil {
					rt.Fatalf("acquiring shared lock on stripe %d: %v", stripe, err)
				}
				if insertChild {
					actorBytes, err := proto.Marshal(&ateapi.Actor{
						Metadata: &ateapi.ResourceMetadata{Atespace: lockNS, Name: "child", Uid: "uid-child", Version: 1},
					})
					if err != nil {
						rt.Fatalf("marshal child actor: %v", err)
					}
					if _, err := tx.Exec(probeCtx,
						`INSERT INTO actors (atespace, name, uid, version, proto) VALUES ($1, $2, $3, $4, $5)`,
						lockNS, "child", "uid-child", 1, actorBytes); err != nil {
						rt.Fatalf("insert uncommitted child: %v", err)
					}
				}

				delDone := make(chan error, 1)
				delReaped := false
				go func() {
					_, derr := p.DeleteAtespace(probeCtx, lockNS, store.Precondition{})
					delDone <- derr
				}()
				defer func() {
					if !delReaped {
						cancelProbe()
						_ = tx.Rollback(ctx)
						<-delDone
					}
				}()

				ticker := time.NewTicker(2 * time.Millisecond)
				defer ticker.Stop()
				for {
					var waiting bool
					if err := p.pool.QueryRow(probeCtx, `
						SELECT EXISTS (
							SELECT 1 FROM pg_locks
							WHERE locktype = 'advisory'
							  AND NOT granted
							  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
							  AND objid = $1::oid
						)`, stripe).Scan(&waiting); err != nil {
						rt.Fatalf("polling pg_locks for stripe %d: %v", stripe, err)
					}
					if waiting {
						break
					}
					select {
					case derr := <-delDone:
						delReaped = true
						rt.Fatalf("DeleteAtespace returned (%v) without waiting for shared advisory lock on stripe %d", derr, stripe)
					case <-probeCtx.Done():
						rt.Fatalf("timed out waiting for DeleteAtespace to block on stripe %d: %v", stripe, probeCtx.Err())
					case <-ticker.C:
					}
				}

				if insertChild {
					if err := tx.Commit(probeCtx); err != nil {
						rt.Fatalf("commit child on stripe %d: %v", stripe, err)
					}
					derr := <-delDone
					delReaped = true
					if !errors.Is(derr, store.ErrFailedPrecondition) {
						rt.Fatalf("DeleteAtespace after child commit on stripe %d = %v, want ErrFailedPrecondition", stripe, derr)
					}
				} else {
					if err := tx.Rollback(probeCtx); err != nil {
						rt.Fatalf("rollback stripe %d: %v", stripe, err)
					}
					derr := <-delDone
					delReaped = true
					if derr != nil {
						rt.Fatalf("DeleteAtespace after stripe %d release = %v, want nil", stripe, derr)
					}
				}
			}()
		}

		assertNoLeakedLocksOrConns(rt, ctx, p.pool)
	})

	t.Logf("reach: %+v", reach)
}

func TestRLAtepg_OutboxPartitionsAndPoll(t *testing.T) {
	p := newRLPersistenceInSchema(t, "rl-outbox-pbt", false)
	ctx := t.Context()

	// Use a dedicated MaxConns=1 watchPool so a failed poll must roll back and
	// reuse the same backend connection instead of relying on pgxpool to drop it.
	watchCfg := p.pool.Config().Copy()
	watchCfg.MaxConns = 1
	watchPool, err := pgxpool.NewWithConfig(ctx, watchCfg)
	if err != nil {
		t.Fatalf("NewWithConfig(watchPool): %v", err)
	}
	t.Cleanup(watchPool.Close)
	p.watchPool = watchPool
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	var reach struct {
		runs        int
		writes      int
		partCreated int
		partDropped int
		fellBehind  int
		badPoll     int
	}

	var seq atomic.Int64
	rapid.Check(t, func(rt *rapid.T) {
		reach.runs++
		if _, err := p.pool.Exec(ctx, `DELETE FROM workers; DELETE FROM worker_outbox; DELETE FROM worker_outbox_trim`); err != nil {
			rt.Fatalf("resetting outbox tables: %v", err)
		}

		var cursorXid string
		if err := p.pool.QueryRow(ctx, `SELECT (pg_snapshot_xmin(pg_current_snapshot())::text::numeric - 1)::text`).Scan(&cursorXid); err != nil {
			rt.Fatalf("reading initial cursor: %v", err)
		}
		baselineXid := "0"

		now, err := p.outboxNow(ctx)
		if err != nil {
			rt.Fatalf("outboxNow: %v", err)
		}

		// Optionally create and seed an already-expired partition, then drop it
		// either after or before consuming to verify fellBehind detection.
		seedOld := rapid.IntRange(0, 4).Draw(rt, "seedOld") == 0
		dropAfterConsume := seedOld && rapid.Bool().Draw(rt, "dropAfterConsume")
		oldAt := now.Add(-2 * time.Hour)
		if seedOld {
			if err := p.createWorkerOutboxPartitions(ctx, 0, oldAt); err != nil {
				rt.Fatalf("create old partition: %v", err)
			}
			payload, err := marshalWorkerEvent(store.WorkerEventCreated, &ateapi.Worker{
				Metadata: &ateapi.ResourceMetadata{Name: "old-w", Version: 1},
			})
			if err != nil {
				rt.Fatalf("marshal old event: %v", err)
			}
			if _, err := p.pool.Exec(ctx, `INSERT INTO worker_outbox (created_at, payload) VALUES ($1, $2)`, oldAt, payload); err != nil {
				rt.Fatalf("insert old event: %v", err)
			}
		}

		nWriters := rapid.IntRange(1, 4).Draw(rt, "nWriters")
		leadOffset := rapid.IntRange(0, 4).Draw(rt, "leadOffset")
		futureAt := now.Add(time.Duration(outboxPartitionLead+leadOffset) * outboxPartitionInterval)
		doBadPoll := rapid.IntRange(0, 2).Draw(rt, "badPoll") == 0

		partsBefore, err := listWorkerOutboxPartitions(ctx, p.pool)
		if err != nil {
			rt.Fatalf("listWorkerOutboxPartitions before: %v", err)
		}
		var watchPIDBefore int32
		if doBadPoll {
			if err := watchPool.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&watchPIDBefore); err != nil {
				rt.Fatalf("reading watchPool pid before: %v", err)
			}
		}

		var (
			mu        sync.Mutex
			committed = make(map[string]int) // "type:name:ver" -> count
			bad       atomic.Pointer[string]
			wg        sync.WaitGroup
			start     = make(chan struct{})
		)
		if dropAfterConsume {
			committed[fmt.Sprintf("%d:old-w:1", store.WorkerEventCreated)]++
		}
		fail := func(msg string) { bad.CompareAndSwap(nil, &msg) }

		for range nWriters {
			name := fmt.Sprintf("w-%d", seq.Add(1))
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				w, err := p.CreateWorker(ctx, &ateapi.Worker{
					Metadata:        &ateapi.ResourceMetadata{Name: name},
					WorkerNamespace: "ns",
					WorkerPool:      "pool",
					WorkerPod:       name,
				})
				if err != nil {
					fail(fmt.Sprintf("CreateWorker(%s): %v", name, err))
					return
				}
				mu.Lock()
				committed[fmt.Sprintf("%d:%s:%d", store.WorkerEventCreated, name, w.GetMetadata().GetVersion())]++
				mu.Unlock()
			}()
		}

		// Two concurrent partition-creation calls with overlapping/duplicate instants.
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if err := p.createWorkerOutboxPartitions(ctx, time.Second, now, futureAt, futureAt.Add(time.Minute)); err != nil && !isLockNotAvailable(err) {
					fail(fmt.Sprintf("createWorkerOutboxPartitions: %v", err))
				}
			}()
		}

		if doBadPoll {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, _, _, err := p.pollWorkerOutbox(ctx, "not-an-xid", "0"); err == nil {
					fail("pollWorkerOutbox accepted invalid xid")
				}
			}()
		}

		close(start)
		wg.Wait()
		if msg := bad.Load(); msg != nil {
			rt.Fatal(*msg)
		}
		reach.writes += len(committed)
		partsAfter, err := listWorkerOutboxPartitions(ctx, p.pool)
		if err != nil {
			rt.Fatalf("listWorkerOutboxPartitions after: %v", err)
		}
		if len(partsAfter) > len(partsBefore) {
			reach.partCreated += len(partsAfter) - len(partsBefore)
		}
		if doBadPoll {
			var watchPIDAfter int32
			if err := watchPool.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&watchPIDAfter); err != nil {
				rt.Fatalf("reading watchPool pid after: %v", err)
			}
			if watchPIDAfter != watchPIDBefore {
				rt.Fatalf("watchPool replaced backend pid %d -> %d after recoverable bad poll (cleanupPollConn did not roll back)", watchPIDBefore, watchPIDAfter)
			}
			reach.badPoll++
		}

		if seedOld && !dropAfterConsume {
			if err := p.dropExpiredOutboxRetention(ctx, now); err != nil {
				rt.Fatalf("dropExpiredOutboxRetention: %v", err)
			}
			reach.partDropped++
			_, fellBehind, _, err := p.pollWorkerOutbox(ctx, cursorXid, baselineXid)
			if err != nil {
				rt.Fatalf("pollWorkerOutbox after drop: %v", err)
			}
			if !fellBehind {
				rt.Fatal("pollWorkerOutbox did not report fellBehind after dropping unconsumed expired partition")
			}
			reach.fellBehind++
		}

		// Drain all remaining committed events and verify exact, duplicate-free,
		// strictly ascending xid delivery.
		seenXid := make(map[uint64]bool)
		var prevXid uint64
		gotEvents := make(map[string]int)
		cur := cursorXid
		for {
			batch, fb, _, err := p.pollWorkerOutbox(ctx, cur, baselineXid)
			if err != nil {
				rt.Fatalf("pollWorkerOutbox(%s): %v", cur, err)
			}
			if (!seedOld || dropAfterConsume) && fb {
				rt.Fatalf("pollWorkerOutbox(%s) reported unexpected fellBehind=true with no dropped unconsumed partition", cur)
			}
			for _, r := range batch {
				xid, err := strconv.ParseUint(r.xid, 10, 64)
				if err != nil {
					rt.Fatalf("parse xid %q: %v", r.xid, err)
				}
				if seenXid[xid] || xid <= prevXid {
					rt.Fatalf("outbox xid not strictly increasing: prev=%d got=%d", prevXid, xid)
				}
				seenXid[xid] = true
				prevXid = xid
				ev, err := unmarshalWorkerEvent(r.payload)
				if err != nil {
					rt.Fatalf("unmarshalWorkerEvent: %v", err)
				}
				key := fmt.Sprintf("%d:%s:%d", ev.Type, ev.Worker.GetMetadata().GetName(), ev.Worker.GetMetadata().GetVersion())
				gotEvents[key]++
				cur = r.xid
			}
			if len(batch) < outboxBatch {
				break
			}
		}
		if !maps.Equal(gotEvents, committed) {
			rt.Fatalf("polled events = %v, want %v", gotEvents, committed)
		}

		if dropAfterConsume {
			if err := p.dropExpiredOutboxRetention(ctx, now); err != nil {
				rt.Fatalf("dropExpiredOutboxRetention after consume: %v", err)
			}
			reach.partDropped++
			_, fb, _, err := p.pollWorkerOutbox(ctx, cur, baselineXid)
			if err != nil {
				rt.Fatalf("pollWorkerOutbox after drop-after-consume: %v", err)
			}
			if fb {
				rt.Fatalf("pollWorkerOutbox(%s) reported fellBehind=true after dropping already-consumed partition", cur)
			}
		}

		// SET LOCAL planner settings must not leak out of pollWorkerOutbox on
		// any idle connection in either pool.
		for _, pl := range []*pgxpool.Pool{p.pool, watchPool} {
			func() {
				conns := pl.AcquireAllIdle(ctx)
				defer func() {
					for _, c := range conns {
						c.Release()
					}
				}()
				for _, c := range conns {
					var seqscan, bitmapscan string
					if err := c.QueryRow(ctx, `SELECT current_setting('enable_seqscan'), current_setting('enable_bitmapscan')`).Scan(&seqscan, &bitmapscan); err != nil {
						rt.Fatalf("checking planner settings: %v", err)
					}
					if seqscan != "on" || bitmapscan != "on" {
						rt.Fatalf("planner settings leaked: enable_seqscan=%s enable_bitmapscan=%s", seqscan, bitmapscan)
					}
				}
			}()
		}

		assertNoLeakedLocksOrConns(rt, ctx, p.pool)
		if got := watchPool.Stat().AcquiredConns(); got != 0 {
			rt.Fatalf("watchPool.Stat().AcquiredConns() = %d, want 0", got)
		}
	})

	t.Logf("reach: %+v", reach)
}
