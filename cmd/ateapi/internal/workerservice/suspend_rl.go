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

// FORK-ONLY(substrate-rl): temporary DRAINING-worker sync suspend bridge until upstream PR #4164 merges.

package workerservice

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/cmd/ateapi/internal/store"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/resources"
)

// SetSyncSuspendOnDrainingWorker configures whether RequestActorSuspend upgrades
// requests from WORKER_STATE_DRAINING workers to DURABILITY_MODE_SYNCHRONOUS
// (rejecting actors whose template preferred fidelity is not MEMORY).
// Must be called before the server starts serving RPCs.
func (s *Server) SetSyncSuspendOnDrainingWorker(enabled bool) {
	s.syncSuspendOnDrainingWorker = enabled
}

func (s *Server) resolveDrainingSuspendMode(ctx context.Context, worker *ateapi.Worker, actor *ateapi.Actor) (ateapi.DurabilityMode, error) {
	if !s.syncSuspendOnDrainingWorker || worker.GetStatus().GetState() != ateapi.WorkerState_WORKER_STATE_DRAINING {
		return ateapi.DurabilityMode_DURABILITY_MODE_UNSPECIFIED, nil
	}
	actorRef := resources.ActorRefFromActor(actor)
	tmplObj := actor.GetActorTemplate()
	if tmplObj.GetAtespace() == "" || tmplObj.GetName() == "" {
		return ateapi.DurabilityMode_DURABILITY_MODE_UNSPECIFIED, apierror.FailedPrecondition("Actor %s has no ActorTemplate", actorRef)
	}
	tmplRef := resources.ActorTemplateRefFromObjectRef(tmplObj)
	tmpl, err := s.store.GetActorTemplate(ctx, tmplRef)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ateapi.DurabilityMode_DURABILITY_MODE_UNSPECIFIED, apierror.FailedPrecondition("ActorTemplate %s not found", tmplRef)
		}
		return ateapi.DurabilityMode_DURABILITY_MODE_UNSPECIFIED, fmt.Errorf("while fetching actor template %s: %w", tmplRef, err)
	}
	if fidelity := tmpl.GetSnapshotConfig().GetPreferredFidelity(); fidelity != ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY {
		slog.InfoContext(ctx, "Refusing draining-worker suspend for non-MEMORY actor",
			slog.String("worker", worker.GetMetadata().GetName()),
			slog.String("actor", actorRef.String()),
			slog.String("preferred_fidelity", fidelity.String()))
		return ateapi.DurabilityMode_DURABILITY_MODE_UNSPECIFIED, apierror.FailedPrecondition("Actor %s has preferred fidelity %s; draining auto-suspend requires SNAPSHOT_FIDELITY_MEMORY", actorRef, fidelity)
	}
	return ateapi.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS, nil
}
