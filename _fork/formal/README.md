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
  `FgaAst.lean`, `FgaGenerated.lean` (generated from `model.fga` by
  `tools/gen_fga_lean.py`), and `AuthzExt{Model,Proofs,Spec}.lean` add
  equivalence against the parsed `model.fga` AST, tuple/object encoder
  round-trip and injectivity, `ScopeCheckKey` separation, and a standalone
  target multi-replica cache and `singleflight` TTL contract (`StrictCacheState`).
- `lean/SubstrateFormal/WorkerService/`: target contract for the 8
  `authorizedInHandler` `WorkerService` RPCs (`ateletauth` mTLS identity,
  `HostingNode`, cross-node isolation and `NotFound` parity, worker epoch
  fencing, and snapshot promotion/detach).
- `lean/SubstrateFormal/ObjectStore/`: target contract for object-store
  credential downscoping (`actorscope`, `gcsboundary` CEL `startsWith`
  escaping and rule bounds, `actoridjwt`/`oidcjwt` claim checks, `actorlookup`,
  `actorauthz`, `pkg/objectstore/actorauthz`, and `capExpiry`).
- `lean/SubstrateFormal/ImageCache/`: target contract for multi-tenant image
  caching (key and encoding injectivity, chunk/window bounds, credential
  lifecycle, proxy auth TTL, non-interference, redirect and header-forwarding
  policy, and OCI reference/host/byte-range grammars).
- `lean/SubstrateFormal/Privilege/`: models capability resolution, preview
  gates, template admission and worker privilege checks, OCI spec shaping
  (`internal/ocispec`), and GPU worker opt-in (`GPUMode.current` and
  `GPUMode.strict`).
- `lean/SubstrateFormal/Egress/`: target contract for Envoy egress policy
  (RFC 1123 hostname normalization, `SniRule` matching, specificity ordering,
  fail-closed TLS/transport verdicts, and policy-store refcount lifecycle).
- `lean/SubstrateFormal/Jail/`: target contract for post-VMM-escape jail
  containment (exclusive ID allocator with kill-before-release for jail UIDs
  and project quota IDs, mount-table and path disjointness, POSIX DAC and
  shared-inode isolation, `jailer` invocation, and a pinned-FD protocol).
- `lean/SubstrateFormal/Leases/`: models the `atelet` and
  `image-provider-plugin` lease protocol (`currentConfig` and `fixedConfig`),
  plus a proposed bounded unleased-mount LRU eviction policy
  (`evictUnleasedLRU`, not yet implemented in `image-provider-plugin`).
- `lean/Cli/`: per-domain JSON table renderers and fail-closed NDJSON oracle
  handlers (`Authz`, `Egress`, `ImageCache`, `Jail`, `ObjectStore`,
  `Privilege`, `WorkerService`). Kept outside `defaultTargets` so `lake check`
  stays free of `Lean.Data.Json`.
- `lean/AxiomAudit.lean`, `lean/AxiomAuditModelTables.lean`, and
  `lean/AxiomAuditTraceCheck.lean`: inspect constants by module index
  (`env.getModuleIdxFor?`) across `SubstrateFormal`, `SubstrateFormal.*`,
  `Cli`, `Cli.*`, `ModelTables`, and `TraceCheck` (the two executables are
  audited separately because both define `main`). They fail elaboration on
  axioms outside `propext`, `Classical.choice`, and `Quot.sound`, `opaque` or
  `extern` declarations, `csimp` entries, user
  `unsafe`/`partial`/`implemented_by` (allowing only Lean-generated
  `*.ctorIdx._impl` and `*._unsafe_rec` with safe bases), or
  missing/under-count modules.
- `lean/ModelTables.lean`: emits the deterministic golden JSON tables for
  `authz` (default), `authz-ext`, `egress`, `imagecache`, `jail`,
  `objectstore`, `privilege`, and `workerservice`.
- `lean/TraceCheck.lean`: native CLI (`trace_check`) that checks NDJSON traces
  (`leases`, `jail`) and answers NDJSON oracle queries (`authz`, `authz-ext`,
  `egress`, `imagecache`, `objectstore`, `privilege`, `workerservice`).
- `modeled-code.json`: SHA-256 fingerprints of the modeled Go declarations,
  `model.fga`, modeled Rust files (whole-file `"*"` split on LF with `//`
  comment lines and blank lines stripped; `#[cfg(test)]` edits also trigger
  drift, and `//`-prefixed or blank lines inside multiline raw strings are
  stripped like comments), and "watched assumption" symbols whose changes
  require reviewing model assumptions even though their full behavior is not
  modeled in Lean (such as `Authorizer.checkScopeSingleflight`,
  `transactionalDatastore.Write`, `transactionalDatastore.writeOnTx`,
  `Driver.Drain`, `Driver.dropImagelessLeasesLocked`,
  `Driver.prepareImageCold`, `Driver.beginLeaseTeardownLocked`,
  `Driver.finishLeaseTeardown`, and `Driver.sweepOrphanWorkDirs`).
- `tools/check_lean_hygiene.py`: scans all of `lean/` (excluding `.lake/`),
  including `SubstrateFormal.lean`, `Cli/`, `ModelTables.lean`, and
  `TraceCheck.lean`.
  Rejects proof/compiler escapes (`sorry`, `admit`, `axiom`, `native_decide`,
  `decide +native`, `implemented_by`, `extern`, `csimp`, `unsafe`, `partial`,
  `opaque`, `sorryAx`, `ofReduceBool`, `trustCompiler`, `noncomputable`,
  `bv_decide`), `set_option` and option overrides, syntax/instance shadowing
  (`notation`, `macro`, `elab`, `syntax`, `instance`, `attribute`, `infix*`,
  `prefix`, `postfix`), and `import Lean` outside the top-level
  `AxiomAudit*.lean` files (except `import Lean.Data.Json` in
  `ModelTables.lean`, `TraceCheck.lean`, and `Cli/**/*.lean`). Also restricts
  `SubstrateFormal` imports to `Init`, `Std`, and `SubstrateFormal`, verifies
  that `SubstrateFormal.lean` imports every `SubstrateFormal/**/*.lean` module,
  and verifies that every `Cli/**/*.lean` module is imported by
  `ModelTables.lean` or `TraceCheck.lean`.
- `tools/gen_fga_lean.py` and `tools/gen_fga_lean_test.py`: fail-closed
  stdlib parser that generates `lean/SubstrateFormal/Authz/FgaGenerated.lean`
  from `cmd/ateapi/internal/authz/model.fga` (with `--check` for freshness).
- `tools/model_drift.py` and `tools/godecls/main.go`: fail when a modeled Go
  symbol, `model.fga`, or modeled Rust file changes without updating
  `modeled-code.json`, or when a `*Model.lean` file is unreferenced.
- `tools/model_drift_test.py`: unit tests for `model_drift.py` and
  `check_lean_hygiene.py`.
- `tools/verify_formal.sh`: runs hygiene, tool tests, `gen_fga_lean.py
  --check`, drift, `AxiomAudit`, golden table freshness for all 8 tables,
  `trace_check` CLI checks, `atelet` lease trace checks, and Go Lean
  conformance and live-oracle tests (with `ATE_LEAN_TRACE_CHECK_BIN` set).

## Review contract

Each model splits into three files:

| File | Reviewer responsibility |
| --- | --- |
| `*Spec.lean` | Read carefully. Check that every theorem statement and hypothesis matches the intended Go or Rust contract, and that non-vacuity witnesses cover both sides. Every body is a one-line delegation to `*Proofs.lean`. |
| `*Model.lean` | Read any part not covered by golden tables or trace checks, especially transition guards, ghost state, and `fixedConfig` assumptions. |
| `*Proofs.lean` | Skip routine proof tactics. The Lean kernel, `AxiomAudit.lean`, `check_lean_hygiene.py`, and `lake check` verify them. |
| Go/Rust tests and golden diffs | Read `rl_*conformance_test.{go,rs}`, `rl_lean_oracle_test.go`, `rl_lease_trace_test.go`, and diffs in `testdata/rl_*.golden.json` to confirm the tests call real production code and do not weaken assertions. |

`lean/lakefile.toml` keeps `defaultTargets = ["SubstrateFormal"]` so
`lake check` exports only the verified models, specs, and proofs. `Cli`,
`AxiomAudit`, `model_tables`, and `trace_check` import `Lean.*` modules and are
built by `tools/verify_formal.sh`.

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
  is checked in Go), and `Authorizer.checkScopeSingleflight` is not modeled in
  `AuthzModel` (see `AuthzExtModel` for `ScopeCheckKey` and the standalone
  target `StrictCacheState` contract).
- `splitCacheTTL_peer_bound` is a standalone `Nat` bound covering `scopeGet`
  hits only. It assumes the iterator TTL starts at read start and does not
  model coalesced `Authorizer.checkScopeSingleflight` waiters or flush-time
  iterator TTL anchoring when OpenFGA's `cachedIterator.Stop()` writes to the
  cache.
- `Authz.Spec.can_mint_worker_actor_credential_iff` characterizes the
  `model.fga` relation. In `registry.go`, `WorkerService` RPCs (including
  `MintWorkerActorCertificate` and `MintWorkerActorJwt`) are
  `authorizedInHandler` via `ateletauth` and are not checked through OpenFGA;
  their target contract lives in `lean/SubstrateFormal/WorkerService/`.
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
  `image-provider-plugin-nydus-erofs` are out of scope for `LeaseModel`.
- `cmd/atelet/rl_lease_trace_test.go` calls real `Atelet` methods against
  `providermock` and an in-memory lease map (the `plugin` package is not in
  root `vendor/`). It hand-emits `start_worker`, `stop_worker`, `idle_timer`,
  and `prepare_late_abort`, and records `write_spec`/`remove_spec` from
  post-call spec diffs.
- `evictUnleasedLRU` models a proposed mount cap and is not yet wired into
  `image-provider-plugin`.
- Modules described above as target contracts (`StrictCacheState`,
  `WorkerService`, `ObjectStore`, `ImageCache`, `Egress`, and `Jail`) specify
  the desired security properties in Lean; a passing Lean proof guarantees only
  the model, while the Go and Rust conformance tests and `ATE_LEAN_TRACE_CHECK_BIN`
  oracle tests verify the specific production paths and input subsets they
  exercise.
- Lean `String` models valid Unicode scalar sequences (UTF-8), not arbitrary
  non-UTF-8 Go byte slices. `ImageCache` models unbounded caches (excluding
  shared-capacity LRU eviction), ASCII DNS/IPv4 authorities (excluding
  bracketed IPv6 literals), and collision-free digests.
- `Privilege`'s `GPUMode.current` vs `GPUMode.strict` captures the two
  `isGPUWorker` edge cases reproduced in
  `cmd/ateapi/internal/scheduling/rl_bug_repro_test.go`. The golden sections
  `resolve_cap_cases.resolved`, `shape_microvm_cases.expected_firecracker`, and
  `gpu_policy_cases` are fingerprinted in `modeled-code.json` and not yet
  executed by Go tests in those separate packages.
- `Jail` treats the Linux kernel (DAC, VFS, namespaces, cgroups, `pivot_root`),
  the `jailer` binary, and hardware isolation as its trusted computing base.
  Root-gated `TestRootRLLeanJailDACConformance` and
  `TestRootRLJailAdversaryContainment` (no `/dev/kvm` required; optional
  `ATE_TEST_JAILER_BIN` runs against a real `jailer` binary) run via
  `hack/run-root-tests.sh` rather than `verify_formal.sh`.
- Rust conformance for `Egress`
  (`cmd/dataplane/envoy/dynamic-modules/egress-policy/src/rl_lean_conformance_test.rs`)
  runs via `hack/test-dynamic-modules.sh` in `pr-workflow.yaml`;
  `verify_formal.sh` checks `rl_egress_model.golden.json` freshness and runs
  the Go egress conformance and oracle tests.
- In Lean 4.37.0, `Lean.Json.parse` rejects duplicate keys within a JSON object
  and trailing tokens, while normalizing integral scientific notation (such as
  `1e2` and `1.5e1`) and `-0` to `exponent = 0`. Consequently, `trace_check`
  accepts those as integers when in range and rejects `1.0`, `1.5`, `1e-1`, and
  `10e-1`.

## Running locally

Install Lean 4 via `elan` (it reads `lean/lean-toolchain` automatically) and
ensure `bubblewrap` (`bwrap`) is installed on Linux for `lake check`.

```bash
# Build models, CLI modules, audit, and executables.
(cd _fork/formal/lean && lake build SubstrateFormal Cli AxiomAudit model_tables trace_check)

# Replay SubstrateFormal through Lean's kernel inside the bwrap sandbox.
(cd _fork/formal/lean && lake check)

# Also run the bundled external checkers (leanchecker-paranoid, lean4lean,
# nanoda, con-leche, con-ron).
(cd _fork/formal/lean && lake check --paranoid)

# Run hygiene, unit tests, FGA AST freshness, drift, golden freshness, trace
# checks, and Go conformance/oracle tests (authz OpenFGA conformance uses
# Docker via startPostgres).
_fork/formal/tools/verify_formal.sh

# Run the lease trace tests without Lean installed.
go test -race ./cmd/atelet -run '^TestRLLeaseTrace'

# Run the failing lease bug repro.
go test -race -tags=bug_repro -v ./cmd/atelet -run '^TestRepro_ReleaseProviderLeasesDropsSpecOnError$'
```

## Updating golden tables and `modeled-code.json`

When a modeled Go declaration, `model.fga`, or modeled Rust file changes
(including after an upstream checkpoint rebase):

1. Run `python3 _fork/formal/tools/model_drift.py` to list the changed symbols
   and the Lean models that reference them.
2. If `model.fga` changed, regenerate `FgaGenerated.lean`:

   ```bash
   python3 _fork/formal/tools/gen_fga_lean.py
   ```

3. Update the matching `*Model.lean`, `*Spec.lean`, and `*Proofs.lean` files if
   behavior changed.
4. Regenerate any affected golden table with
   `(cd _fork/formal/lean && lake exe model_tables <table> ../../../<output.json>)`:

   | Table | Output path |
   | --- | --- |
   | `authz` | `cmd/ateapi/internal/authz/testdata/rl_authz_model.golden.json` |
   | `authz-ext` | `cmd/ateapi/internal/authz/testdata/rl_authz_ext.golden.json` |
   | `egress` | `cmd/dataplane/envoy/dynamic-modules/egress-policy/testdata/rl_egress_model.golden.json` |
   | `imagecache` | `_fork/extern/image-provider-plugin-nydus-erofs/testdata/rl_imagecache_model.golden.json` |
   | `jail` | `cmd/ateworker-firecracker/testdata/rl_jail_model.golden.json` |
   | `objectstore` | `internal/objectstoreplugin/gcsboundary/testdata/rl_objectstore_model.golden.json` |
   | `privilege` | `internal/ocispec/testdata/rl_privilege_model.golden.json` |
   | `workerservice` | `cmd/ateapi/internal/workerservice/testdata/rl_workerservice_model.golden.json` |

5. Refresh the fingerprints in `modeled-code.json`:

   ```bash
   python3 _fork/formal/tools/model_drift.py --update
   ```

6. Run `(cd _fork/formal/lean && lake check)` and
   `_fork/formal/tools/verify_formal.sh`.

CI runs these checks in [`.github/workflows/fork-formal.yml`](../../.github/workflows/fork-formal.yml),
using `lake-check: "true"` on pull requests and pushes and
`lake-check: "paranoid"` on the weekly schedule.
