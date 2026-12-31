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

// FORK-ONLY(substrate-rl): tests for DRAINING-worker sync suspend bridge.

package workerservice

import (
	"context"
	"testing"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/testing/protocmp"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/cmd/ateapi/internal/ateletauth/ateletauthtest"
	"go.ate.dev/substrate/cmd/ateapi/internal/store/storetest"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/preview"
)

func TestRequestActorSuspendDrainingBridge(t *testing.T) {
	for _, tc := range []struct {
		name        string
		flagEnabled bool
		workerState ateapi.WorkerState
		seedTmpl    bool
		fidelity    ateapi.SnapshotFidelity
		wantCode    codes.Code
		wantMode    ateapi.DurabilityMode
	}{
		{
			name:        "flag off on draining stays unspecified",
			flagEnabled: false,
			workerState: ateapi.WorkerState_WORKER_STATE_DRAINING,
			seedTmpl:    true,
			fidelity:    ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS,
			wantCode:    codes.OK,
			wantMode:    ateapi.DurabilityMode_DURABILITY_MODE_UNSPECIFIED,
		},
		{
			name:        "flag on while active stays unspecified",
			flagEnabled: true,
			workerState: ateapi.WorkerState_WORKER_STATE_ACTIVE,
			seedTmpl:    true,
			fidelity:    ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS,
			wantCode:    codes.OK,
			wantMode:    ateapi.DurabilityMode_DURABILITY_MODE_UNSPECIFIED,
		},
		{
			name:        "flag on while draining with MEMORY upgrades to sync",
			flagEnabled: true,
			workerState: ateapi.WorkerState_WORKER_STATE_DRAINING,
			seedTmpl:    true,
			fidelity:    ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
			wantCode:    codes.OK,
			wantMode:    ateapi.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS,
		},
		{
			name:        "flag on while draining rejects ROOTFS",
			flagEnabled: true,
			workerState: ateapi.WorkerState_WORKER_STATE_DRAINING,
			seedTmpl:    true,
			fidelity:    ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS,
			wantCode:    codes.FailedPrecondition,
		},
		{
			name:        "flag on while draining rejects VOLUMES",
			flagEnabled: true,
			workerState: ateapi.WorkerState_WORKER_STATE_DRAINING,
			seedTmpl:    true,
			fidelity:    ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES,
			wantCode:    codes.FailedPrecondition,
		},
		{
			name:        "flag on while draining rejects missing template",
			flagEnabled: true,
			workerState: ateapi.WorkerState_WORKER_STATE_DRAINING,
			seedTmpl:    false,
			wantCode:    codes.FailedPrecondition,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st, cleanup := storetest.SetupTestStore(t)
			defer cleanup()
			seedWorker(t, st, testWorkerName, testNode, &ateapi.WorkerStatus{
				State:           tc.workerState,
				IssuedEpoch:     testEpoch,
				RegisteredEpoch: testEpoch,
				Ips:             testIPs,
				Capacity:        &ateapi.WorkerResources{Actors: 1},
				SandboxClasses:  testSandboxClasses,
			})
			var tmplRef *ateapi.ObjectRef
			if tc.seedTmpl {
				storetest.MustCreateAtespace(t, ctx, st, suspendAtespace)
				if _, err := st.CreateActorTemplate(ctx, &ateapi.ActorTemplate{
					Metadata:       &ateapi.ResourceMetadata{Atespace: suspendAtespace, Name: "tmpl-1"},
					SnapshotConfig: &ateapi.SnapshotConfig{PreferredFidelity: tc.fidelity},
				}); err != nil {
					t.Fatalf("CreateActorTemplate: %v", err)
				}
				tmplRef = &ateapi.ObjectRef{Atespace: suspendAtespace, Name: "tmpl-1"}
			}
			actor := storetest.MustCreateActor(t, ctx, st, &ateapi.Actor{
				Metadata:      &ateapi.ResourceMetadata{Atespace: suspendAtespace, Name: suspendActor},
				ActorTemplate: tmplRef,
				Status: &ateapi.ActorStatus{
					State: ateapi.ActorState_ACTOR_STATE_RUNNING,
					WorkerAssignment: &ateapi.WorkerAssignment{
						Worker:          &ateapi.ObjectRef{Name: testWorkerName},
						WorkerNamespace: "ate-system",
						WorkerPool:      "pool-1",
						WorkerPod:       "worker-pod-1",
						WorkerPodUid:    testWorkerName,
					},
				},
			})
			control := &fakeControl{resp: &ateapi.SuspendActorResponse{Actor: actor}}
			s := New(st, control, testAteletSPIFFEID, nil, "", nil, preview.NewForTest(t))
			s.SetSyncSuspendOnDrainingWorker(tc.flagEnabled)

			_, err := s.RequestActorSuspend(
				ateletauthtest.ContextWith(ateletauthtest.CertOn(t, testNode)),
				suspendRequest(actor.GetMetadata().GetUid()))
			if got := apierror.Code(err); got != tc.wantCode {
				t.Fatalf("code = %v (err=%v), want %v", got, err, tc.wantCode)
			}
			if tc.wantCode != codes.OK {
				if len(control.calls) != 0 {
					t.Fatalf("expected no SuspendActor call on rejection, got %d", len(control.calls))
				}
				return
			}
			want := []*ateapi.SuspendActorRequest{{
				Actor: &ateapi.ObjectRef{Atespace: suspendAtespace, Name: suspendActor},
				Options: &ateapi.SuspendOptions{
					Mode:    tc.wantMode,
					Uid:     actor.GetMetadata().GetUid(),
					Version: actor.GetMetadata().GetVersion(),
				},
			}}
			if diff := cmp.Diff(want, control.calls, protocmp.Transform()); diff != "" {
				t.Errorf("suspend calls mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
