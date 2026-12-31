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

// FORK-ONLY(substrate-rl): reproductions for silent worker_outbox event loss bugs.

package atepg

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/cmd/ateapi/internal/store"
)

func rlMustMarshalWorker(t *testing.T, name string, version int64) []byte {
	t.Helper()
	b, err := marshalWorkerEvent(store.WorkerEventUpdated, &ateapi.Worker{
		Metadata: &ateapi.ResourceMetadata{Name: name, Version: version},
	})
	if err != nil {
		t.Fatalf("marshalWorkerEvent(%s): %v", name, err)
	}
	return b
}

// TestRLBugRepro_OutboxDropPartitionLosesUncommittedInsert reproduces
// dropWorkerOutboxPartition (outbox.go:584-598) reading the partition's max
// xid into worker_outbox_trim BEFORE taking ACCESS EXCLUSIVE on the partition
// (unlike truncateWorkerOutboxDefault at outbox.go:603-607).
//
// An uncommitted transaction that inserted into the expired partition and
// commits while DROP TABLE waits on its lock has its event dropped without
// advancing worker_outbox_trim. pollWorkerOutbox then returns zero rows and
// fellBehind=false (silent event loss until the next periodic relist).
func TestRLBugRepro_OutboxDropPartitionLosesUncommittedInsert(t *testing.T) {
	p := newRLPersistenceInSchema(t, "rl-bug-outbox-drop", false)
	// Disable lock_timeout so the drop waits cleanly for the lock-wait check.
	p.outboxLockTimeout = 0
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	var dbNow time.Time
	if err := p.pool.QueryRow(ctx, `SELECT now()`).Scan(&dbNow); err != nil {
		t.Fatalf("reading db now: %v", err)
	}
	oldTime := dbNow.UTC().Add(-2 * outboxRetentionAge).Truncate(outboxPartitionInterval)
	if err := p.createWorkerOutboxPartitions(ctx, 0, oldTime); err != nil {
		t.Fatalf("createWorkerOutboxPartitions: %v", err)
	}
	partName := workerOutboxPartitionName(oldTime)
	partIdent := pgx.Identifier{partName}.Sanitize()

	var cursorXid, baselineXid string
	if err := p.pool.QueryRow(ctx, `
		SELECT (pg_snapshot_xmin(pg_current_snapshot())::text::numeric - 1)::text,
		       GREATEST(
		           COALESCE((SELECT max(xid) FROM worker_outbox
		                     WHERE xid < pg_snapshot_xmin(pg_current_snapshot())), '0'::xid8),
		           COALESCE((SELECT xid FROM worker_outbox_trim), '0'::xid8))::text`).Scan(&cursorXid, &baselineXid); err != nil {
		t.Fatalf("reading initial cursor: %v", err)
	}

	// tx1 inserts into the expired partition and stays uncommitted.
	tx1, err := p.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin tx1: %v", err)
	}
	defer tx1.Rollback(ctx) //nolint:errcheck // committed below on happy path
	var tx1Xid string
	if err := tx1.QueryRow(ctx,
		`INSERT INTO worker_outbox (created_at, payload) VALUES ($1, $2) RETURNING xid::text`,
		oldTime.Add(time.Second), rlMustMarshalWorker(t, "w-lost", 1),
	).Scan(&tx1Xid); err != nil {
		t.Fatalf("insert tx1: %v", err)
	}

	// Start dropExpiredOutboxRetention; it reads max(xid) (missing tx1) and
	// then blocks in DROP TABLE waiting for AccessExclusiveLock.
	dropDone := make(chan error, 1)
	go func() {
		dropDone <- p.dropExpiredOutboxRetention(ctx, dbNow)
	}()

	// Poll pg_locks until DROP TABLE is blocked on AccessExclusiveLock.
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		if err := p.pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_locks
				WHERE NOT granted
				  AND mode = 'AccessExclusiveLock'
				  AND relation IN ('worker_outbox'::regclass, $1::regclass)
			)`, partIdent).Scan(&waiting); err != nil {
			t.Fatalf("querying pg_locks: %v", err)
		}
		if waiting {
			break
		}
		select {
		case err := <-dropDone:
			t.Fatalf("dropExpiredOutboxRetention returned early before tx1 committed: %v", err)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for DROP TABLE to block on tx1: %v", ctx.Err())
		case <-ticker.C:
		}
	}

	// tx1 commits while DROP TABLE is waiting; DROP TABLE immediately proceeds.
	if err := tx1.Commit(ctx); err != nil {
		t.Fatalf("Commit tx1: %v", err)
	}
	if err := <-dropDone; err != nil {
		t.Fatalf("dropExpiredOutboxRetention: %v", err)
	}

	parts, err := listWorkerOutboxPartitions(ctx, p.pool)
	if err != nil {
		t.Fatalf("listWorkerOutboxPartitions: %v", err)
	}
	if slices.Contains(parts, partName) {
		t.Fatalf("expected partition %s to be dropped", partName)
	}

	var trimXid string
	if err := p.pool.QueryRow(ctx, `SELECT COALESCE((SELECT xid::text FROM worker_outbox_trim), '0')`).Scan(&trimXid); err != nil {
		t.Fatalf("reading worker_outbox_trim: %v", err)
	}
	rows, fellBehind, _, err := p.pollWorkerOutbox(ctx, cursorXid, baselineXid)
	if err != nil {
		t.Fatalf("pollWorkerOutbox: %v", err)
	}
	if len(rows) == 0 && !fellBehind {
		t.Fatalf("committed event xid=%s in dropped partition %s was silently lost: trim=%s cursor=%s baseline=%s rows=%d fellBehind=%v",
			tx1Xid, partName, trimXid, cursorXid, baselineXid, len(rows), fellBehind)
	}
}

// TestRLBugRepro_OutboxBaselineTrimMasksInFlightStrayLoss reproduces
// WatchWorkers (outbox.go:751-757) inflating baselineXid with
// worker_outbox_trim.xid even when trim.xid > pg_snapshot_xmin, which masks
// the later truncation of a slow in-flight transaction with xid < trim.xid.
//
// Contract: outbox.go:747-749 states that baseline records pre-subscribe
// history (xid < xmin) to avoid "artificially inflated baselines from masking
// the future drop of slow, in-flight txs". Here WatchWorkers stays open,
// silently skips tx1's committed event, and delivers a newer event tx3.
func TestRLBugRepro_OutboxBaselineTrimMasksInFlightStrayLoss(t *testing.T) {
	p := newRLPersistenceInSchema(t, "rl-bug-outbox-baseline", false)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	// tx0 holds xmin below tx1 until after the second truncation so the
	// background WatchWorkers poll cannot observe tx1 before it is truncated.
	tx0, err := p.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin tx0: %v", err)
	}
	defer tx0.Rollback(ctx) //nolint:errcheck // committed below
	var xid0 string
	if err := tx0.QueryRow(ctx, `SELECT pg_current_xact_id()::text`).Scan(&xid0); err != nil {
		t.Fatalf("tx0 xid: %v", err)
	}

	// tx1 starts and gets an xid (like a worker write that updated actors or
	// workers before appending to worker_outbox).
	tx1, err := p.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin tx1: %v", err)
	}
	defer tx1.Rollback(ctx) //nolint:errcheck // committed below
	var xid1 string
	if err := tx1.QueryRow(ctx, `SELECT pg_current_xact_id()::text`).Scan(&xid1); err != nil {
		t.Fatalf("tx1 xid: %v", err)
	}

	// tx2 (xid2 > xid1) spills into worker_outbox_default and commits.
	var xid2 string
	if err := p.pool.QueryRow(ctx,
		`INSERT INTO worker_outbox (created_at, payload) VALUES (now() - interval '1 day', $1) RETURNING xid::text`,
		rlMustMarshalWorker(t, "w-stray-2", 1),
	).Scan(&xid2); err != nil {
		t.Fatalf("insert tx2: %v", err)
	}

	// First stray retirement truncates DEFAULT and sets trim.xid = xid2 (> xid1).
	if err := p.retireStrayedOutboxDefault(ctx); err != nil {
		t.Fatalf("first retireStrayedOutboxDefault: %v", err)
	}

	// Subscribe while tx1 is still in flight: cursor = xid0-1, baseline = xid2.
	watch, err := p.WatchWorkers(ctx)
	if err != nil {
		t.Fatalf("WatchWorkers: %v", err)
	}
	defer watch.Close()

	// tx1 appends its stray event to worker_outbox_default and commits.
	if _, err := tx1.Exec(ctx,
		`INSERT INTO worker_outbox (created_at, payload) VALUES (now() - interval '1 day', $1)`,
		rlMustMarshalWorker(t, "w-lost-1", 1),
	); err != nil {
		t.Fatalf("insert tx1: %v", err)
	}
	if err := tx1.Commit(ctx); err != nil {
		t.Fatalf("Commit tx1: %v", err)
	}

	// Second stray retirement drops tx1; trim.xid stays xid2 because xid1 < xid2.
	if err := p.retireStrayedOutboxDefault(ctx); err != nil {
		t.Fatalf("second retireStrayedOutboxDefault: %v", err)
	}

	// Release xmin and write a subsequent event tx3 (as a peer replica would,
	// directly to worker_outbox so it bypasses in-process publish).
	if err := tx0.Commit(ctx); err != nil {
		t.Fatalf("Commit tx0: %v", err)
	}
	var xid3 string
	if err := p.pool.QueryRow(ctx,
		`INSERT INTO worker_outbox (payload) VALUES ($1) RETURNING xid::text`,
		rlMustMarshalWorker(t, "w-after-3", 1),
	).Scan(&xid3); err != nil {
		t.Fatalf("insert tx3: %v", err)
	}

	select {
	case ev, ok := <-watch.Events:
		if !ok {
			return // watcher closed to force resync (expected safe behavior)
		}
		if ev.Worker.GetMetadata().GetName() != "w-lost-1" {
			t.Fatalf("WatchWorkers silently dropped w-lost-1 (xid1=%s) and delivered %q (xid3=%s) without closing (xid0=%s, trim/xid2=%s)",
				xid1, ev.Worker.GetMetadata().GetName(), xid3, xid0, xid2)
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for WatchWorkers event or close: %v", ctx.Err())
	}
}
