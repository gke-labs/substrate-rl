# Authorization Cache Modeling Guidance

## Required

### Goal

- Verify that `ateapi`'s in-memory authorization caching enforces immediate
  revocation on the replica that handles a policy or atespace mutation, and
  bounds cross-replica staleness to the configured `--authz-cache-ttl`.

### Scope

- In scope: `CheckCache` and `checkCache`, `Authorizer` (`scopeLRU`,
  `scopeCanonicalObject`, `checkScopeSingleflight`, `Check`, `checkRaw`),
  `splitCacheTTL` and `NewOpenFGAServerWithCache`, `PolicyManager`,
  `transactionalDatastore`, `ContextWithTx`, all `AccessPolicy` and `Atespace`
  mutation paths in `cmd/ateapi/internal/store/atepg/`, and the pinned OpenFGA
  iterator cache and PostgreSQL iterator behavior used by `Check`.
- Boundaries/exclusions: exclude mTLS certificate verification, OIDC JWT
  validation, and PostgreSQL storage internals beyond `READ COMMITTED` MVCC
  snapshot visibility and ambiguous `COMMIT` outcomes.

### Priority Questions

1. When a local `AccessPolicy` update, `AccessPolicy` delete, or `Atespace`
   delete commits and returns, can a `Check` that starts afterward on the same
   replica return allow for a revoked permission?
   Expected behavior: every `Check` started after a completed local revocation
   observes the revocation immediately.
2. When `tx.Commit` succeeds in PostgreSQL and returns an error to `ateapi`
   (for example on caller cancellation or a dropped connection), can a
   pre-commit cached allow remain readable on the local replica?
   Expected behavior: local cache invalidation still runs after an ambiguous
   commit outcome so the replica does not serve a stale allow.
3. When an OpenFGA cached iterator flushes asynchronously on `Stop()` across a
   concurrent `Invalidate()`, can a pre-revoke entry survive under the new
   generation, including through timestamp ordering or an entry type outside
   `isStaleIteratorEntry`?
   Expected behavior: no pre-revoke cache entry is readable after `Invalidate()`
   completes.
4. When a peer replica commits a revocation, can a `Check` that starts on
   another replica at least `--authz-cache-ttl` later still return allow via
   delayed iterator cache flushing, layered iterator and scope TTLs, or joining
   an in-flight `scopeFlight`?
   Expected behavior: cross-replica staleness stays within the documented
   `--authz-cache-ttl` budget.
5. Does every `AccessPolicy` and `Atespace` mutation path in `cmd/ateapi/` call
   `PolicyManager.InvalidateCache()` after `tx.Commit`, and can a concurrent
   `Check` between `transactionalDatastore.Write` and `tx.Commit` poison the
   cache across commit?
   Expected behavior: no mutation path relies solely on pre-commit invalidation.
6. Can `scopeCanonicalObject`, `scopeCheckKey`, or `nonScopeCacheableRelations`
   mix decisions across principal kinds (mTLS vs JWT), scopes, per-object
   relations, or a deleted and recreated atespace with the same name?
   Expected behavior: cached decisions apply only to the matching principal
   kind, user, relation, and scope, and never elevate a denied caller.
7. Can concurrent `checkCache.Get`, `checkCache.Set`, `scopeLRU.get`,
   `putScopeDecision`, or `scopeFlight` cancellation delete or overwrite a
   newer-generation entry, leak a flight, or wedge waiters?
   Expected behavior: no waiter hangs, no stale entry overwrites a fresh one,
   and any evicted fresh entry causes at most a cache miss.

### Must-cover Interactions

- `atepg` `AccessPolicy` and `Atespace` transactions ↔
  `PolicyManager.reconcileBindings`, `transactionalDatastore.writeOnTx`, and
  `PolicyManager.InvalidateCache`:
  ordering of pre-commit `Invalidate()`, `tx.Commit`, commit errors, and
  post-commit `Invalidate()`.
- `checkCache` (`generation`, `invalidatedAt`, `Get`, `Set`, `Invalidate`,
  `isStaleIteratorEntry`) ↔ OpenFGA's `CachedDatastore`, `CachedTupleReader`,
  `SQLTupleIterator`, and `Check` query planner:
  when `LastModified` is captured relative to the database snapshot, when the
  iterator TTL begins relative to `Stop()`, and which entry types are written.
- `Authorizer.Check` ↔ `scopeLRU` and `checkScopeSingleflight`:
  generation load before lookup, `scopeFlightKey`, `probeStart`,
  `defaultScopeProbeTimeout`, last-waiter cancellation, and `putScopeDecision`.
- Consider: `MaxFaults = 0` and `MaxFaults = 1`, local and peer-replica
  revocations, `cacheTTL` smaller than `defaultScopeProbeTimeout`, and
  `model.fga` relations that traverse `parent_global` and `parent_atespace`.

### Assumptions

- PostgreSQL runs at `READ COMMITTED` and exposes a committed transaction to
  every query snapshot started after commit.
- `time.Now()` carries a monotonic clock reading within one `ateapi` process.
- Verify OpenFGA cache and iterator behavior against the exact version pinned in
  `go.mod`. Check whether a counterexample is masked by lazy SQL iteration or
  disabled OpenFGA options before reporting it as confirmed.

## Optional

### Known Incidents and References

- `docs/guides/authorization.md`: documents the `--authz-cache-ttl` contract
  for local and cross-replica policy updates.

### Suggested Starting Points

- `cmd/ateapi/internal/authz/check_cache.go`: `checkCache`, `Get`, `Set`,
  `Invalidate`, `isStaleIteratorEntry`.
- `cmd/ateapi/internal/authz/authorizer.go`: `Authorizer`, `scopeLRU`,
  `scopeCanonicalObject`, `Check`, `checkRaw`, `checkScopeSingleflight`.
- `cmd/ateapi/internal/authz/authz_util.go`: `splitCacheTTL`,
  `NewOpenFGAServerWithCache`, `New`.
- `cmd/ateapi/internal/authz/policy_manager.go`, `datastore.go`,
  `tx_context.go`, `model.fga`, `interceptor.go`.
- `cmd/ateapi/internal/store/atepg/access_policy.go` and `atespace.go`.
