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

// FORK-ONLY(substrate-rl): DeleteActorTemplate waits out an in-flight golden
// attempt instead of failing with Aborted.

package controlapi

import (
	"context"
	"errors"
	"time"

	"go.ate.dev/substrate/cmd/ateapi/internal/store"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/resources"
	"google.golang.org/grpc/codes"
)

var (
	// templateDeleteLeaseWait bounds how long DeleteActorTemplate waits for
	// the reconciler to release the template's lease. One golden attempt
	// (create, egress policy, resume) holds it for up to about a minute.
	templateDeleteLeaseWait = 90 * time.Second
	// templateDeleteLeasePoll is the wait between two tries of the lease.
	templateDeleteLeasePoll = 500 * time.Millisecond
)

// waitForTemplateDeleteLease handles a DeleteActorTemplate whose first try of
// the template's lease failed with leaseErr. When another operation holds the
// lease (Aborted), it marks the template for deletion without the lease, so
// the reconciler starts no new golden attempt (reconcileOne skips a template
// with a delete_time, and the mark bumps the version its next status write is
// guarded by). Then it waits for the lease, which the in-flight attempt
// releases when it ends. Other errors are returned as they are.
//
// Marking without the lease is safe: MarkActorTemplateForDeletion is a single
// conditional write, and the rest of the delete still runs under the lease.
func (w *ActorWorkflow) waitForTemplateDeleteLease(ctx context.Context, templateRef resources.ActorTemplateRef, precondition store.Precondition, leaseErr error) (context.Context, *store.Lease, error) {
	if apierror.Code(leaseErr) != codes.Aborted {
		return nil, nil, leaseErr
	}
	if _, err := w.ensureTemplateMarkedForDeletion(ctx, templateRef, precondition); err != nil {
		return nil, nil, err
	}
	key := "lease:actortemplate:" + templateRef.Atespace + ":" + templateRef.Name
	deadline := time.Now().Add(templateDeleteLeaseWait)
	for {
		lease, err := w.store.AcquireLease(ctx, key)
		if err == nil {
			return lease.Context(), lease, nil
		}
		if !errors.Is(err, store.ErrLeaseConflict) {
			return nil, nil, err
		}
		if time.Now().After(deadline) {
			return nil, nil, apierror.Aborted("ActorTemplate %s is marked for deletion, but a golden snapshot attempt still holds it; retry shortly", templateRef).WithCause(err)
		}
		select {
		case <-ctx.Done():
			return nil, nil, apierror.Aborted("ActorTemplate %s is marked for deletion; retry to finish deleting it", templateRef).WithCause(ctx.Err())
		case <-time.After(templateDeleteLeasePoll):
		}
	}
}
