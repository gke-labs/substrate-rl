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
	"fmt"
	"time"

	"go.ate.dev/substrate/api/ateapi/v1"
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
	// Each try logs one lease line, so keep it coarse.
	templateDeleteLeasePoll = 2 * time.Second
)

// waitForTemplateDeleteLease handles a DeleteActorTemplate whose first try of
// the template's lease failed with leaseErr. When another operation holds the
// lease (Aborted), it marks the template for deletion without the lease, so
// the reconciler starts no new golden attempt (reconcileOne skips a template
// with a delete_time, and the mark bumps the version its next status write is
// guarded by). Then it waits for the lease, which the in-flight attempt
// releases when it ends. It returns the marked template, whose version the
// mark bumped: the caller must not check the request's precondition again.
// Other errors are returned as they are.
//
// Marking without the lease is safe: MarkActorTemplateForDeletion is a single
// conditional write, and the rest of the delete still runs under the lease.
func (w *ActorWorkflow) waitForTemplateDeleteLease(ctx context.Context, templateRef resources.ActorTemplateRef, precondition store.Precondition, leaseErr error) (context.Context, *store.Lease, *ateapi.ActorTemplate, error) {
	if apierror.Code(leaseErr) != codes.Aborted {
		return nil, nil, nil, leaseErr
	}
	marked, err := w.ensureTemplateMarkedForDeletion(ctx, templateRef, precondition)
	if err != nil {
		return nil, nil, nil, err
	}
	key := "lease:actortemplate:" + templateRef.Atespace + ":" + templateRef.Name
	deadline := time.Now().Add(templateDeleteLeaseWait)
	timer := time.NewTimer(templateDeleteLeasePoll)
	defer timer.Stop()
	for {
		lease, err := w.store.AcquireLease(ctx, key)
		if err == nil {
			return lease.Context(), lease, marked, nil
		}
		if !errors.Is(err, store.ErrLeaseConflict) {
			return nil, nil, nil, err
		}
		if time.Now().After(deadline) {
			return nil, nil, nil, apierror.Aborted("ActorTemplate %s is marked for deletion, but a golden snapshot attempt still holds it; retry shortly", templateRef).WithCause(err)
		}
		timer.Reset(templateDeleteLeasePoll)
		select {
		case <-ctx.Done():
			return nil, nil, nil, apierror.Aborted("ActorTemplate %s is marked for deletion; retry to finish deleting it", templateRef).WithCause(ctx.Err())
		case <-timer.C:
		}
	}
}

// templateDeletePrecondition returns the precondition the delete checks. A
// template that an earlier delete already marked has a newer version than
// the caller read (the mark bumped it), so a retry that names its uid (or
// none) checks the uid only.
func (w *ActorWorkflow) templateDeletePrecondition(ctx context.Context, templateRef resources.ActorTemplateRef, precondition store.Precondition) (store.Precondition, error) {
	if precondition.Version == 0 {
		return precondition, nil
	}
	current, err := w.store.GetActorTemplate(ctx, templateRef)
	if errors.Is(err, store.ErrNotFound) {
		return precondition, nil
	}
	if err != nil {
		return precondition, fmt.Errorf("while getting actor template %s: %w", templateRef, err)
	}
	uid := current.GetMetadata().GetUid()
	if current.GetMetadata().GetDeleteTime() == nil || (precondition.UID != "" && precondition.UID != uid) {
		return precondition, nil
	}
	return store.Precondition{UID: uid}, nil
}
