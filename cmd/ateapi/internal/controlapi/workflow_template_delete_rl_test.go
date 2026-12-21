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

// FORK-ONLY(substrate-rl): DeleteActorTemplate against a held template lease.

package controlapi

import (
	"errors"
	"strings"
	"testing"
	"time"

	"go.ate.dev/substrate/cmd/ateapi/internal/store"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/resources"
	"google.golang.org/grpc/codes"
)

func setTemplateDeleteLeaseTiming(t *testing.T, wait, poll time.Duration) {
	t.Helper()
	oldWait, oldPoll := templateDeleteLeaseWait, templateDeleteLeasePoll
	templateDeleteLeaseWait, templateDeleteLeasePoll = wait, poll
	t.Cleanup(func() { templateDeleteLeaseWait, templateDeleteLeasePoll = oldWait, oldPoll })
}

func TestDeleteActorTemplate_WaitsForReconcilerLease(t *testing.T) {
	setTemplateDeleteLeaseTiming(t, 10*time.Second, 10*time.Millisecond)
	ctx := t.Context()
	persistence := newTestPersistence(t)
	tmpl := seedSubstrateTemplate(t, ctx, persistence, "tmpl")
	templateRef := resources.ActorTemplateRefFromActorTemplate(tmpl)
	workflow, _ := newFinalizeWorkflow(persistence)

	// The reconciler is mid-attempt and holds the template's lease.
	held, err := persistence.AcquireLease(ctx, "lease:actortemplate:"+templateRef.Atespace+":"+templateRef.Name)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := workflow.DeleteActorTemplate(ctx, templateRef, store.Precondition{})
		done <- err
	}()

	// The delete marks the template while it waits, so the reconciler's
	// next pass skips it.
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := persistence.GetActorTemplate(ctx, templateRef)
		if err != nil {
			t.Fatal(err)
		}
		if got.GetMetadata().GetDeleteTime() != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("template not marked for deletion while the delete waits for the lease")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("DeleteActorTemplate returned %v while the lease was held, want it to wait", err)
	default:
	}

	// The attempt ends and releases the lease; the delete finishes.
	held.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("DeleteActorTemplate = %v, want success once the lease is free", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("DeleteActorTemplate did not finish after the lease was released")
	}
	if _, err := persistence.GetActorTemplate(ctx, templateRef); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetActorTemplate after delete = %v, want ErrNotFound", err)
	}
}

func TestDeleteActorTemplate_LeaseNeverFreed(t *testing.T) {
	setTemplateDeleteLeaseTiming(t, 100*time.Millisecond, 10*time.Millisecond)
	ctx := t.Context()
	persistence := newTestPersistence(t)
	tmpl := seedSubstrateTemplate(t, ctx, persistence, "tmpl")
	templateRef := resources.ActorTemplateRefFromActorTemplate(tmpl)
	workflow, _ := newFinalizeWorkflow(persistence)

	held, err := persistence.AcquireLease(ctx, "lease:actortemplate:"+templateRef.Atespace+":"+templateRef.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	_, err = workflow.DeleteActorTemplate(ctx, templateRef, store.Precondition{})
	if apierror.Code(err) != codes.Aborted || !strings.Contains(err.Error(), "marked for deletion") {
		t.Fatalf("DeleteActorTemplate = %v, want Aborted saying the template is marked for deletion", err)
	}
	got, err := persistence.GetActorTemplate(ctx, templateRef)
	if err != nil {
		t.Fatal(err)
	}
	if got.GetMetadata().GetDeleteTime() == nil {
		t.Fatal("template not marked for deletion after the delete gave up waiting")
	}
}

func TestDeleteActorTemplate_StalePreconditionWhileLeaseHeld(t *testing.T) {
	setTemplateDeleteLeaseTiming(t, time.Second, 10*time.Millisecond)
	ctx := t.Context()
	persistence := newTestPersistence(t)
	tmpl := seedSubstrateTemplate(t, ctx, persistence, "tmpl")
	templateRef := resources.ActorTemplateRefFromActorTemplate(tmpl)
	workflow, _ := newFinalizeWorkflow(persistence)

	held, err := persistence.AcquireLease(ctx, "lease:actortemplate:"+templateRef.Atespace+":"+templateRef.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	// The precondition still guards the mark made without the lease.
	stale := store.Precondition{UID: tmpl.GetMetadata().GetUid(), Version: tmpl.GetMetadata().GetVersion() + 1}
	if _, err := workflow.DeleteActorTemplate(ctx, templateRef, stale); apierror.Code(err) != codes.Aborted {
		t.Fatalf("DeleteActorTemplate with a stale version = %v, want Aborted", err)
	}
	got, err := persistence.GetActorTemplate(ctx, templateRef)
	if err != nil {
		t.Fatal(err)
	}
	if got.GetMetadata().GetDeleteTime() != nil {
		t.Fatal("template marked for deletion despite a stale precondition")
	}
}

// A delete with the template's current uid and version waits out a held lease
// and succeeds: the mark bumps the version, so the delete must not check the
// request's version a second time.
func TestDeleteActorTemplate_VersionPreconditionWhileLeaseHeld(t *testing.T) {
	setTemplateDeleteLeaseTiming(t, 10*time.Second, 10*time.Millisecond)
	ctx := t.Context()
	persistence := newTestPersistence(t)
	tmpl := seedSubstrateTemplate(t, ctx, persistence, "tmpl")
	templateRef := resources.ActorTemplateRefFromActorTemplate(tmpl)
	workflow, _ := newFinalizeWorkflow(persistence)

	held, err := persistence.AcquireLease(ctx, "lease:actortemplate:"+templateRef.Atespace+":"+templateRef.Name)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := workflow.DeleteActorTemplate(ctx, templateRef, store.PreconditionFrom(tmpl))
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := persistence.GetActorTemplate(ctx, templateRef)
		if err != nil {
			t.Fatal(err)
		}
		if got.GetMetadata().GetDeleteTime() != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("template not marked for deletion while the delete waits for the lease")
		}
		time.Sleep(10 * time.Millisecond)
	}
	held.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("DeleteActorTemplate with the current uid and version = %v, want success", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("DeleteActorTemplate did not finish after the lease was released")
	}
	if _, err := persistence.GetActorTemplate(ctx, templateRef); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetActorTemplate after delete = %v, want ErrNotFound", err)
	}
}

// A delete that gave up waiting has marked the template, which bumped its
// version. A retry with the same uid and version must finish the delete.
func TestDeleteActorTemplate_RetryWithSameVersionAfterGivingUp(t *testing.T) {
	setTemplateDeleteLeaseTiming(t, time.Nanosecond, time.Nanosecond)
	ctx := t.Context()
	persistence := newTestPersistence(t)
	tmpl := seedSubstrateTemplate(t, ctx, persistence, "tmpl")
	templateRef := resources.ActorTemplateRefFromActorTemplate(tmpl)
	workflow, _ := newFinalizeWorkflow(persistence)
	precondition := store.PreconditionFrom(tmpl)

	held, err := persistence.AcquireLease(ctx, "lease:actortemplate:"+templateRef.Atespace+":"+templateRef.Name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workflow.DeleteActorTemplate(ctx, templateRef, precondition); apierror.Code(err) != codes.Aborted {
		t.Fatalf("DeleteActorTemplate with the lease held = %v, want Aborted", err)
	}
	held.Close()

	if _, err := workflow.DeleteActorTemplate(ctx, templateRef, precondition); err != nil {
		t.Fatalf("retried DeleteActorTemplate with the same version = %v, want success", err)
	}
	if _, err := persistence.GetActorTemplate(ctx, templateRef); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetActorTemplate after the retried delete = %v, want ErrNotFound", err)
	}
}
