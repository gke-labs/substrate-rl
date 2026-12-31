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

// FORK-ONLY(substrate-rl): reproduction for ReportActorSnapshotState skipping
// UUID and URI checks when the reported generation is already COMPLETED.

package workerservice

import (
	"testing"

	"go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
)

// TestRLBugRepro_ReportSnapshotStateCompletedGenIgnoresUUIDAndURIMismatch
// reproduces ReportActorSnapshotState treating a reported durable generation
// at or below the latest completed generation as a no-op before checking the
// recorded UUID or snapshot URI.
//
// When generation 2 is already COMPLETED with locality on node-1, a detach
// report from node-1 naming generation 2 with a mismatched UUID and URI
// succeeds and clears both the snapshot's locality and the actor's
// assigned_node instead of failing and leaving state unchanged.
func TestRLBugRepro_ReportSnapshotStateCompletedGenIgnoresUUIDAndURIMismatch(t *testing.T) {
	h := newRLHarness(t)
	st := newRLMemStore()
	rec := rlActorRecord{UID: "uid-1", State: "ACTOR_STATE_SUSPENDED", AssignedNode: "node-1"}
	rlSeedActorLookup(t, st, rlLookup[rlActorRecord]{Kind: "found", Value: &rec}, func(a *ateapi.Actor) {
		a.Status.LastAssignedGeneration = 2
		a.Status.Snapshots = []*ateapi.Snapshot{
			rlBuildSnapshot(rlSnapshotEntry{
				Gen:       2,
				UUID:      "snap-2",
				URI:       "gs://bucket/actors/a1/snap-2",
				Locality:  "node-1",
				Completed: true,
			}),
		}
	})

	ctx := h.buildCallerCtx(t, rlValidAteletCaller(testAteletSPIFFEID, "node-1"), true)
	srv := h.newServer(st, testAteletSPIFFEID, nil, true, true)
	req := &ateapi.ReportActorSnapshotStateRequest{
		Actor:    rlActorObjRef(),
		ActorUid: rlUID1,
		State: &ateapi.ActorSnapshotState{
			LatestDurable: rlBuildSnapshotReport(2, "snap-wrong", "gs://bucket/actors/a1/snap-wrong"),
		},
	}

	_, gst := rlInvoke(h, ctx, ateapi.WorkerService_ReportActorSnapshotState_FullMethodName, req, srv.ReportActorSnapshotState)
	after := st.actors[rlActorRef()]
	if gst.Code() != codes.FailedPrecondition && gst.Code() != codes.InvalidArgument {
		t.Errorf("ReportActorSnapshotState code = %s, want FailedPrecondition or InvalidArgument (msg=%q)",
			gst.Code(), gst.Message())
	}
	if got := after.GetStatus().GetAssignedNode(); got != "node-1" {
		t.Errorf("assigned_node = %q, want %q", got, "node-1")
	}
	if snaps := after.GetStatus().GetSnapshots(); len(snaps) != 1 || snaps[0].GetLocality() != "node-1" {
		t.Errorf("snapshots = %v, want 1 snapshot with locality %q", snaps, "node-1")
	}
}
