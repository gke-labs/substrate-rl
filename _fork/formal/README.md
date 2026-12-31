<!-- FORK-ONLY(substrate-rl): Lean 4 formal verification workspace documentation. -->
# Formal Verification (Lean 4)

This directory holds zero-dependency Lean 4 models, proofs, and conformance
tools for `gke-labs/substrate-rl`. The toolchain is pinned in
[`lean/lean-toolchain`](lean/lean-toolchain) (`leanprover/lean4:v4.37.0`), with
no external Lean packages and no Mathlib.

## Layout

- `lean/SubstrateFormal/Authz/`: models `cmd/ateapi/internal/authz`
  (`model.fga`, `scopeCanonicalObject`, `Authorizer.Check` contextual grants and
  scope-probe fallback, `splitCacheTTL`, `checkCache` generation and
  `invalidatedAt` invalidation, and `AteletAuthorizer` node-scoped checks).
- `lean/SubstrateFormal/Leases/`: models the `atelet` and
  `image-provider-plugin` lease protocol (`currentConfig` and `fixedConfig`),
  plus a proposed bounded unleased-mount LRU eviction policy
  (`evictUnleasedLRU`, not yet implemented in `image-provider-plugin`).
- `lean/AxiomAudit.lean`, `lean/AxiomAuditModelTables.lean`, and
  `lean/AxiomAuditTraceCheck.lean`: inspect constants by module index
  (`env.getModuleIdxFor?`) across `SubstrateFormal`, `SubstrateFormal.*`,
  `ModelTables`, and `TraceCheck` (the two executables are audited separately
  because both define `main`). They fail elaboration on axioms outside
  `propext`, `Classical.choice`, and `Quot.sound`, `opaque` or `extern`
  declarations, `csimp` entries, user `unsafe`/`partial`/`implemented_by`
  (allowing only Lean-generated `*.ctorIdx._impl` and `*._unsafe_rec` with safe
  bases), or missing/under-count modules.
- `lean/ModelTables.lean`: emits the deterministic golden table at
  `cmd/ateapi/internal/authz/testdata/rl_authz_model.golden.json`.
- `lean/TraceCheck.lean`: native CLI (`trace_check`) that checks NDJSON lease
  traces against `LeaseModel` and answers NDJSON authz queries against
  `AuthzModel`.
- `modeled-code.json`: SHA-256 token fingerprints of the modeled Go
  declarations, `model.fga`, and "watched assumption" symbols whose changes
  require reviewing model assumptions even though their full behavior is not
  modeled in Lean (such as `Authorizer.checkScopeSingleflight`,
  `transactionalDatastore.Write`, `transactionalDatastore.writeOnTx`,
  `Driver.Drain`, `Driver.dropImagelessLeasesLocked`,
  `Driver.prepareImageCold`, `Driver.beginLeaseTeardownLocked`,
  `Driver.finishLeaseTeardown`, and `Driver.sweepOrphanWorkDirs`).
- `tools/check_lean_hygiene.py`: scans all of `lean/` (excluding `.lake/`),
  including `SubstrateFormal.lean`, `ModelTables.lean`, and `TraceCheck.lean`.
  Rejects proof/compiler escapes (`sorry`, `admit`, `axiom`, `native_decide`,
  `decide +native`, `implemented_by`, `extern`, `csimp`, `unsafe`, `partial`,
  `opaque`, `sorryAx`, `ofReduceBool`, `trustCompiler`, `noncomputable`,
  `bv_decide`), `set_option` and option overrides, syntax/instance shadowing
  (`notation`, `macro`, `elab`, `syntax`, `instance`, `attribute`, `infix*`,
  `prefix`, `postfix`), and `import Lean` outside the top-level
  `AxiomAudit*.lean` files (except `import Lean.Data.Json` in the two CLIs).
  Also verifies that `SubstrateFormal.lean` imports every
  `SubstrateFormal/**/*.lean` module.
- `tools/model_drift.py` and `tools/godecls/main.go`: fail when a modeled Go
  symbol or `model.fga` changes without updating `modeled-code.json`, or when a
  `*Model.lean` file is unreferenced.
- `tools/model_drift_test.py`: unit tests for `model_drift.py` and
  `check_lean_hygiene.py`.
- `tools/verify_formal.sh`: runs hygiene, tool tests, drift, `AxiomAudit`,
  golden table freshness, `atelet` lease trace checks, and `authz` conformance
  tests.

## Review contract

Each model splits into three files:

| File | Reviewer responsibility |
| --- | --- |
| `*Spec.lean` | Read carefully. Check that every theorem statement and hypothesis matches the intended Go contract, and that non-vacuity witnesses cover both sides. Every body is a one-line delegation to `*Proofs.lean`. |
| `*Model.lean` | Read any part not covered by golden tables or trace checks, especially transition guards, ghost state, and `fixedConfig` assumptions. |
| `*Proofs.lean` | Skip routine proof tactics. The Lean kernel, `AxiomAudit.lean`, `check_lean_hygiene.py`, and `lake check` verify them. |
| Go tests and golden diffs | Read `rl_lean_conformance_test.go`, `rl_lease_trace_test.go`, and diffs in `rl_authz_model.golden.json` to confirm the tests call real production code and do not weaken assertions. |

`lean/lakefile.toml` keeps `defaultTargets = ["SubstrateFormal"]` so
`lake check` exports only the verified models, specs, and proofs. `AxiomAudit`,
`model_tables`, and `trace_check` import `Lean.*` modules and are built by
`tools/verify_formal.sh`.

## Known modeled gaps and limits

- `checkCache.Set` stamps non-iterator entries with `Set`-time generation, and
  `isStaleIteratorEntry` returns `false` for them
  (`Authz.Spec.checkCache_other_set_after_invalidate_stale`). Today
  `NewOpenFGAServerWithCache` disables `CheckQueryCache` and `CacheController`,
  so only iterator entries and immutable model graphs share `checkCache`.
  `CacheAction.finishSetReadGen` is a hypothetical read-generation-guarded
  alternative and is not implemented in `check_cache.go`.
- `checkCache_guarded_sound` assumes atomic post-commit `InvalidateCache()` on
  every committed policy mutation (including ambiguous commit outcomes); the
  window between commit and `InvalidateCache()` is not modeled. It also assumes
  iterator `LastModified` timestamps precede the underlying query (true for
  PostgreSQL's lazy `sqlcommon.NewSQLTupleIterator`). `CachedEntry` omits LRU
  TTL, `CheckCacheState` leaves `scopeCheckKey` abstract (`AuthKind` separation
  is checked in Go), and `Authorizer.checkScopeSingleflight` is not modeled.
- `splitCacheTTL_peer_bound` is a standalone `Nat` bound covering `scopeGet`
  hits only. It assumes the iterator TTL starts at read start and does not
  model coalesced `Authorizer.checkScopeSingleflight` waiters or flush-time
  iterator TTL anchoring when OpenFGA's `cachedIterator.Stop()` writes to the
  cache.
- `Authz.Spec.can_mint_worker_actor_credential_iff` characterizes the
  `model.fga` relation. In `registry.go`, `WorkerService` RPCs (including
  `MintWorkerActorCertificate` and `MintWorkerActorJwt`) are
  `authorizedInHandler` via `ateletauth` and are not checked through OpenFGA.
- `scopeCanonicalObject` omits `csi_driver`, `external_volume_class`, and
  `external_volume`. Those types safely bypass the scope cache.
- `releaseProviderLeases` removes the overlay spec even when `ReleaseImage`
  fails, and `monitorImageProvider` only reconciles on `newProviderSocket`
  (`Leases.Spec.current_drops_spec_leaks_lease`). The failing repro lives in
  `cmd/atelet/rl_lease_bug_repro_test.go` under `//go:build bug_repro`.
- `LeaseModel` guards `releaseOk`, `releaseFail`, and `removeSpec` against live
  actors, matching `releaseProviderLeases`'s documented precondition. In
  `cmd/atelet/main.go`, `Run` and `Restore` call `releaseProviderLeases` on
  error even after `workerCalled` becomes true.
- In `fixedConfig`, retaining `OverlaySpecFileName` in `s.specs` keeps a failed
  release tracked and retryable, but is not sufficient on its own in real
  `atelet`. Callers (`Run`, `Restore`, `cleanUpAfterCheckpoint`, `Terminate`)
  wipe the bundle directory via `ResetActorDirs*`, `RemoveActorDirs`,
  `RemoveActorFilesExceptState`, or `initBundleDirs` (on a later prepare), one
  overlay spec file can hold multiple leases (rootfs plus image volumes), and
  if a retained spec stays in place without a pending-release marker,
  `activeProviderLeases` reports it as live during `reconcileProviderLeases`,
  keeping the lease held and preventing `Driver.Drain` from returning `true`.
  `abortPrepareFail` also assumes writing a tracking record succeeds even if
  `WriteSpec` itself failed. A real fix must either retry or tombstone pending
  releases outside the live spec set, or pair spec removal with periodic
  reconcile.
- `LeaseModel`'s `reconcile` assumes readable `lease.json` metadata, matching
  image digests, and no concurrent teardown (in Go, `ReconcileImages` and
  `dropImagelessLeasesLocked` can drop leases on those paths while returning
  `nil`). It also permits `reconcile` between `releaseOk` and `removeSpec`,
  whereas Go's `releaseProviderLeases` holds `providerLeaseMu.RLock()`.
- `canDrain` models whether `Driver.Drain` can return `true` (all leases
  released); in Go, `Drain` still returns `false` after `DefaultDrainTimeout`
  (30m) or context cancellation. The plugin `draining` flag, plugin restart
  (`Drain` returning `true` before `ReconcileImages`, and pre-reconcile
  `PrepareImage` overwriting `lease.json` or wiping `workDir` on rollback), and
  `image-provider-plugin-nydus-erofs` are out of scope.
- `cmd/atelet/rl_lease_trace_test.go` calls real `Atelet` methods against
  `providermock` and an in-memory lease map (the `plugin` package is not in
  root `vendor/`). It hand-emits `start_worker`, `stop_worker`, `idle_timer`,
  and `prepare_late_abort`, and records `write_spec`/`remove_spec` from
  post-call spec diffs.
- `evictUnleasedLRU` models a proposed mount cap and is not yet wired into
  `image-provider-plugin`.

## Running locally

Install Lean 4 via `elan` (it reads `lean/lean-toolchain` automatically) and
ensure `bubblewrap` (`bwrap`) is installed on Linux for `lake check`.

```bash
# Build models, audit, and CLIs.
(cd _fork/formal/lean && lake build SubstrateFormal AxiomAudit model_tables trace_check)

# Replay SubstrateFormal through Lean's kernel inside the bwrap sandbox.
(cd _fork/formal/lean && lake check)

# Also run the bundled external checkers (leanchecker-paranoid, lean4lean,
# nanoda, con-leche, con-ron).
(cd _fork/formal/lean && lake check --paranoid)

# Run hygiene, unit tests, drift, golden freshness, trace checks, and authz
# conformance (authz OpenFGA conformance uses Docker via startPostgres).
_fork/formal/tools/verify_formal.sh

# Run the lease trace tests without Lean installed.
go test -race ./cmd/atelet -run '^TestRLLeaseTrace'

# Run the failing lease bug repro.
go test -race -tags=bug_repro -v ./cmd/atelet -run '^TestRepro_ReleaseProviderLeasesDropsSpecOnError$'
```

## Updating golden tables and `modeled-code.json`

When a modeled Go declaration or `model.fga` changes (including after an
upstream checkpoint rebase):

1. Run `python3 _fork/formal/tools/model_drift.py` to list the changed symbols
   and the Lean models that reference them.
2. Update the matching `*Model.lean`, `*Spec.lean`, and `*Proofs.lean` files if
   behavior changed.
3. Regenerate the authz golden table if `AuthzModel.lean` or `ModelTables.lean`
   changed:

   ```bash
   (cd _fork/formal/lean && lake exe model_tables ../../../cmd/ateapi/internal/authz/testdata/rl_authz_model.golden.json)
   ```

4. Refresh the fingerprints in `modeled-code.json`:

   ```bash
   python3 _fork/formal/tools/model_drift.py --update
   ```

5. Run `(cd _fork/formal/lean && lake check)` and
   `_fork/formal/tools/verify_formal.sh`.

CI runs these checks in [`.github/workflows/fork-formal.yml`](../../.github/workflows/fork-formal.yml),
using `lake-check: "true"` on pull requests and pushes and
`lake-check: "paranoid"` on the weekly schedule.
