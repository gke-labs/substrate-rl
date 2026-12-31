# Control API Lifecycle Modeling Guidance

## Required

### Goal

- Verify that `ateapi` template reconciliation, template deletion, and actor
  resume, crash, and delete workflows preserve deletion finality, avoid
  orphaned golden resources and stranded worker assignments, and handle
  distributed lease contention and lease expiry safely.

### Scope

- In scope: `ActorTemplateReconciler` (including fork-only retry backoff and
  failure counting), `DeleteActorTemplate` (including fork-only lease waiting
  and precondition handling), `ResumeActor`, `DeleteActor`, `crashActor`,
  `CreateActor` template resolution, and PostgreSQL lease acquisition and
  renewal in `cmd/ateapi/internal/store/atepg/lease.go`.
- Boundaries/exclusions: exclude scheduler scoring, CSI plugin internals,
  object store copy internals, and gRPC request validation, except where their
  errors or latency affect workflow transitions and lease lifetimes.

### Priority Questions

1. When `DeleteActorTemplate` runs concurrently with `ActorTemplateReconciler`,
   including when a template lease expires while the reconciler is still active,
   can a golden actor or golden tag be created or left behind after the
   template row is deleted?
   Expected behavior: once `DeleteActorTemplate` removes a template, no golden
   actor or golden tag for that template UID remains.
2. When a template is deleted and recreated under the same name, can an
   in-flight or retried `DeleteActorTemplate` delete the new template, or can
   the reconciler's `resumeFailures` and backoff state leak across UIDs or get
   cleared by a concurrent `resync` or `ErrLeaseConflict`?
   Expected behavior: deletion affects only the targeted UID, and retry backoff
   and failure counts track each template UID accurately.
3. When `ActorTemplateReconciler` marks a golden snapshot failed (for example
   after repeated `ResumeActor` failures or a crash), can the golden actor stay
   behind holding a worker assignment or node state?
   Expected behavior: a terminal golden snapshot failure does not strand a
   worker assignment indefinitely.
4. When a tag or actor named after a template's UID belongs to another source
   (such as `GoldenTagConflict`), can `DeleteActorTemplate` delete it?
   Expected behavior: `DeleteActorTemplate` deletes only resources created for
   that template.
5. When `DeleteActor` arrives while `ResumeActor` holds the actor lease, can
   `DeleteActor` fail without recording deletion intent, or stall behind a
   long-running `atelet` call?
   Expected behavior: callers can delete a resuming actor without losing
   deletion intent or leaving the actor stuck after resume ends.
6. When an actor lease expires in PostgreSQL while a `ResumeActor` or
   `crashActor` call still executes, can `finalizeRunning` or `crashActor`
   overwrite `ACTOR_STATE_DELETING` (or affect a recreated actor with a new
   UID) and prevent subsequent `DeleteActor` retries from completing?
   Expected behavior: `ACTOR_STATE_DELETING` is final once `delete_time` is
   set, writes stay scoped to the original actor UID, and `DeleteActor` remains
   idempotent and completable.
7. When `acquireLease` or `tryRenewLease` experiences a delayed PostgreSQL
   response, can the lease expire in PostgreSQL before `renewLeaseLoop` cancels
   `leaseCtx`?
   Expected behavior: `leaseCtx` is canceled before `expires_at`, or callers
   fence every state mutation against lease loss.

### Must-cover Interactions

- `ActorTemplateReconciler.reconcileOne` and `resync` ↔ `templatesInFlight`,
  `goldenResumeFailures`, `skipInResync`, and the rate-limiting workqueue:
  `q.Get` vs `inFlight.begin`, `ErrLeaseConflict` return value, and template
  recreation under the same name.
- `ActorTemplateReconciler` ↔ `ActorWorkflow.DeleteActorTemplate` and
  `waitForTemplateDeleteLease`:
  marking `delete_time` without the lease, `templateDeletePrecondition`,
  `templateDeleteLeaseWait`, `CreateActor` template lookup, and tag/actor
  deletion order.
- `ActorWorkflow.ResumeActor` (`finalizeRunning`) and `crashActor` ↔
  `ActorWorkflow.DeleteActor` (`ensureMarkedDeleting`, `ensureWorkerReleased`,
  `ensureVolumesDeleted`, `finalizeDeleted`):
  `delete_time` vs `Status.State`, UID preconditions, and worker assignment
  release.
- `atepg.Persistence.AcquireLease` and `renewLeaseLoop` ↔ workflow operations:
  `lastRenewed` timing, `renewDeadlineFraction`, and absence of fencing tokens
  on actor and template writes.
- Consider: `MaxFaults = 0` and `MaxFaults = 1`, template recreation,
  non-crashing `ResumeActor` errors (`DeadlineExceeded`, `Canceled`,
  `Unavailable`), and delayed PostgreSQL responses.

### Assumptions

- Conditional updates in `atepg` check `(uid, version)` atomically in
  PostgreSQL when supplied in `store.Precondition`.
- `ateapi` may run multiple replicas sharing one PostgreSQL database.
- Treat the checked-out Go code as ground truth for current behavior.

## Optional

### Suggested Starting Points

- `cmd/ateapi/internal/controlapi/template_reconciler.go` and
  `template_reconciler_rl.go`.
- `cmd/ateapi/internal/controlapi/workflow_template_delete.go` and
  `workflow_template_delete_rl.go`.
- `cmd/ateapi/internal/controlapi/workflow_delete.go`, `workflow_resume.go`,
  `workflow.go`, `crash.go`, `workflow_worker_delete.go`,
  `workflow_worker_crash.go`.
- `cmd/ateapi/internal/controlapi/actor.go` (`CreateActor`) and
  `actor_template.go` (`resolveActorTemplate`).
- `cmd/ateapi/internal/store/atepg/lease.go` and `actor_template.go`.
