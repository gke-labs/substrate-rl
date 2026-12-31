# Image Provider Leases Modeling Guidance

## Required

### Goal

- Verify that `atelet` and the image provider plugins neither leak image leases
  nor release or unmount a lease while a gVisor or microVM workload still uses
  its rootfs, across cancellations, RPC failures, plugin restarts, and drains.

### Scope

- In scope: `atelet` OCI bundle preparation, overlay spec writes and removals,
  lease release, `providerLeaseMu` locking, socket-based reconciliation, auth
  refresh, and drain suspension; `Driver` and `Server` in
  `_fork/extern/image-provider-plugin/plugin/`; `GRPCClient` in
  `_fork/extern/image-provider-plugin/client/`; and lease tracking in
  `_fork/extern/image-provider-plugin-nydus-erofs/server.go`.
- Boundaries/exclusions: exclude OCI registry wire protocols, containerd
  snapshotter internals, FUSE and RAFS v6 decoding, and image cache layer
  unpacking, except where their latency, errors, or directory removal affect
  lease state.

### Priority Questions

1. When `ReleaseImage` fails or times out during `Run`, `Restore`, `Checkpoint`,
   or `Terminate`, can a lease stay held in the plugin after the actor is gone
   without a plugin restart?
   Expected behavior: after transient faults stop and the actor no longer uses
   the image, the lease is eventually released and the idle mount is reclaimed
   without restarting the plugin.
2. When a client cancels or times out `PrepareImage` while the server RPC is
   queued, waiting on an in-flight preparation, or mounting layers, can the
   compensating `ReleaseImage` return before the server records the lease or
   time out before the server finishes?
   Expected behavior: a canceled or failed `PrepareImage` leaves no orphaned
   lease or unreferenced mount once in-flight work settles.
3. When `RunWorkload` or `RestoreWorkload` returns an error or is canceled after
   `atelet` invokes the worker, can `atelet` release the actor's provider lease
   or remove its overlay spec while the worker may still use the rootfs?
   Expected behavior: no lease is released or unmounted until the worker has
   stopped using the rootfs.
4. When `Checkpoint` fails after `CheckpointWorkload` has deleted the workload,
   or when `atelet` crashes between committing a snapshot and cleaning up actor
   directories, can a lease remain held and block plugin drain?
   Expected behavior: leases for stopped workloads are released or reclaimed,
   and `Drain` makes progress without waiting for the full drain timeout.
5. When `reconcileProviderLeases` times out, retries, or overlaps with a new
   `Run` or `Restore`, can a stale `ReconcileImages` call drop a live lease or
   sweep a work directory that a newer preparation or reconcile uses?
   Expected behavior: reconciliation never drops a lease or unmounts a rootfs
   for a starting or running actor.
6. When the plugin restarts and serves a new Unix socket before `atelet`
   reconciles, can `Drain` report success while live actors still hold leases,
   or can a new `PrepareImage` and `ReleaseImage` overwrite `lease.json`, leak
   prior snapshot views, or remove a live actor's work directory?
   Expected behavior: surviving leases and their persisted metadata stay intact
   across restart until reconciliation completes, and `Drain` waits for them.
7. When `prepareOCIBundlesForRuntime` holds `providerLeaseMu` for reading during
   a slow pull and `reconcileProviderLeases` waits for the write lock, can
   concurrent `releaseProviderLeases` calls, auth refreshes, or drain
   suspensions stall or deadlock?
   Expected behavior: no deadlock occurs, and drain and cleanup remain bounded.

### Must-cover Interactions

- `Atelet.Run`, `Atelet.Restore`, `Atelet.Checkpoint`, `Atelet.Terminate`, and
  `Atelet.DetachActor` ↔ `releaseProviderLeases`, `prepareOCIBundlesForRuntime`,
  and `actordirs` (`ResetActorDirsKeepingVolumes`, `ResetActorDirs`,
  `RemoveActorFilesExceptState`, `RemoveActorDirs`):
  ordering between lease release, `OverlaySpecFileName` removal, directory
  wipes, and `workerCalled`.
- `imageSource.prepare` and `prepareOCIDirectory` ↔ `Driver.PrepareImage`,
  `Driver.ReleaseImage`, and `nydusEROFSServer.PrepareImage` / `ReleaseImage`:
  client timeout, empty-digest compensating release, `LayerForm` matching
  (`LAYER_FORM_DIRS` and `LAYER_FORM_EROFS`), coalesced waiters on `inflight`
  and `prepSF`, and `ctx.Err()` checks.
- `monitorImageProvider` and `reconcileProviderLeases` ↔
  `Driver.ReconcileImages`, `sweepOrphanWorkDirs`, and `GRPCClient`:
  `newProviderSocket` detection, socket replacement while an old connection is
  still open, `providerReconcileTimeout`, and `inflight` preservation.
- `suspendStreamedActors` (`drainSuspending`, `drainSuspended`) ↔
  `Driver.StartDrain`, `Driver.Drain`, and `nydusEROFSServer.WaitForNoLeases`:
  actors missing from `GetActiveWorkloadStats`, `idleTimer` eviction, and
  `drained` channel closure.
- Consider: `MaxFaults = 0` and `MaxFaults = 1`, `leaseIdleTTL = 0` and
  `leaseIdleTTL > 0`, and two actors sharing one image reference.

### Assumptions

- `actorLocks` serializes `atelet` lifecycle RPCs for the same actor UID.
- Treat the checked-out Go code as ground truth for current behavior.
- The plugin and `atelet` communicate over a local Unix domain socket via gRPC,
  where a client RPC can return on context cancellation before the server
  handler exits.
- `Driver` has no independent active-lease expiry TTL; `leaseIdleTTL` starts
  only after the last lease on an image is released.

## Optional

### Suggested Starting Points

- `cmd/atelet/main.go`: `Run`, `Checkpoint`, `cleanUpAfterCheckpoint`,
  `Restore`, `DetachActor`, `Terminate`, `prepareOCIBundlesForRuntime`,
  `releaseProviderLeases`, `providerLeaseMu`.
- `cmd/atelet/oci.go`: `imageSource.ensure`, `imageSource.prepare`,
  `imageSource.release`, `providerLeaseID`, `prepareOCIDirectory`.
- `cmd/atelet/imageprovider_reconcile.go`: `activeProviderLeases`,
  `reconcileProviderLeases`, `suspendStreamedActors`, `monitorImageProvider`,
  `newProviderSocket`.
- `cmd/atelet/imageprovider_authrefresh.go`: `refreshProviderAuth`.
- `cmd/atelet/internal/actordirs/actordirs.go`: `ResetActorDirsKeepingVolumes`,
  `RemoveActorFilesExceptState`, `RemoveActorDirs`.
- `cmd/atelet/internal/snapshottracker/detach.go`: `finishDetach`.
- `_fork/extern/image-provider-plugin/plugin/driver.go`, `lease.go`,
  `reconcile.go`, `drain.go`, `renewal.go`, `server.go`, `mount.go`.
- `_fork/extern/image-provider-plugin/client/client.go`.
- `_fork/extern/image-provider-plugin-nydus-erofs/server.go`.

### Additional Exploration

- Compare candidate fixes in the model, including periodic reconciliation
  (noting its effect on warm idle mounts), retaining `OverlaySpecFileName` on
  failed release, and one-shot reconciliation triggered on release failure.
