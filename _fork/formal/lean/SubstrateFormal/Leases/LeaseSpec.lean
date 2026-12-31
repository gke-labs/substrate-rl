-- Copyright 2026 The Agent Substrate Authors
--
-- Licensed under the Apache License, Version 2.0 (the "License");
-- you may not use this file except in compliance with the License.
-- You may obtain a copy of the License at
--
--     http://www.apache.org/licenses/LICENSE-2.0
--
-- Unless required by applicable law or agreed to in writing, software
-- distributed under the License is distributed on an "AS IS" BASIS,
-- WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
-- See the License for the specific language governing permissions and
-- limitations under the License.

import SubstrateFormal.Leases.LeaseModel
import SubstrateFormal.Leases.LeaseProofs

/-!
# Image provider lease specification

Public theorem statements for the `atelet` and `image-provider-plugin` lease
protocol and the proposed bounded unleased-mount LRU eviction policy (not yet
implemented in `image-provider-plugin`). Every theorem has a one-line body
delegating to `LeaseProofs.lean`.
-/

namespace SubstrateFormal.Leases.Spec

open SubstrateFormal.Leases

/-! ## Counterexamples on `currentConfig` -/

/-- Counterexample: under `currentConfig` (`dropSpecOnReleaseFail = true`,
    `periodicReconcile = false`), one failed `ReleaseImage` followed by
    `releaseProviderLeases` removing the overlay spec leaves the lease held on
    the plugin with no overlay spec and no live actor. No subsequent sequence
    of non-restart actions (including `releaseOk`, `releaseFail`,
    `releaseNoSpec`, `idleTimer`, and `reconcile .periodic`) that does not
    reuse the lease ID ever releases the lease, unmounts its image, or lets
    `Driver.Drain` return `true` (in Go, `Drain` still returns `false` after
    `DefaultDrainTimeout` of 30m or context cancellation). The same trace leaks
    even with `fenceLatePrepare = true` and contains no prepare timeout, late
    completion, or failed abort. -/
theorem current_drops_spec_leaks_lease :
    ∃ (trace : List (Action Nat)) (s : State Nat) (lid img : Nat),
      runTrace currentConfig (initState Nat) trace = .ok s
        ∧ runTrace { currentConfig with fenceLatePrepare := true } (initState Nat) trace = .ok s
        ∧ .releaseFail lid ∈ trace
        ∧ .removeSpec lid ∈ trace
        ∧ (∀ l i, .prepareLateComplete l i ∉ trace)
        ∧ (∀ l i ah co, .prepareTimeout l i ah co ∉ trace)
        ∧ (∀ l, .abortPrepareFail l ∉ trace)
        ∧ lookupKey s.pluginLeases lid = some img
        ∧ hasKey s.specs lid = false
        ∧ hasKey s.liveActors lid = false
        ∧ (∀ (tail : List (Action Nat)) (s' : State Nat),
            (∀ a ∈ tail, a.isNonRestartWithoutReuse lid = true) →
            runTrace currentConfig s tail = .ok s' →
            lookupKey s'.pluginLeases lid = some img
              ∧ img ∈ s'.mounts
              ∧ canDrain s' = false) :=
  Proofs.current_drops_spec_leaks_lease

/-- Counterexample: under `currentConfig` (`fenceLatePrepare = false`,
    `periodicReconcile = false`), when `PrepareImage` times out, the
    compensating `ReleaseImage` returns before the plugin takes the lease, and
    the server-side `PrepareImage` finishes late, the lease is orphaned and
    cannot be reclaimed without a socket replacement or lease ID reuse (so
    `Driver.Drain` cannot return `true`; in Go it still returns `false` after
    `DefaultDrainTimeout` of 30m or context cancellation). The same trace leaks
    even with `dropSpecOnReleaseFail = false` and contains no failed release or
    failed abort. -/
theorem current_late_prepare_leaks_lease :
    ∃ (trace : List (Action Nat)) (s : State Nat) (lid img : Nat),
      runTrace currentConfig (initState Nat) trace = .ok s
        ∧ runTrace { currentConfig with dropSpecOnReleaseFail := false } (initState Nat) trace = .ok s
        ∧ .prepareTimeout lid img false true ∈ trace
        ∧ .prepareLateComplete lid img ∈ trace
        ∧ (∀ l, .releaseFail l ∉ trace)
        ∧ (∀ l, .abortPrepareFail l ∉ trace)
        ∧ lookupKey s.pluginLeases lid = some img
        ∧ hasKey s.specs lid = false
        ∧ hasKey s.liveActors lid = false
        ∧ (∀ (tail : List (Action Nat)) (s' : State Nat),
            (∀ a ∈ tail, a.isNonRestartWithoutReuse lid = true) →
            runTrace currentConfig s tail = .ok s' →
            lookupKey s'.pluginLeases lid = some img
              ∧ img ∈ s'.mounts
              ∧ canDrain s' = false) :=
  Proofs.current_late_prepare_leaks_lease

/-! ## Safety and accounting (unbounded leases and images) -/

/-- Under `fixedConfig`, across every valid trace from `initState`, every lease
    held in `Driver.leaseRefs` with no in-flight prepare is tracked by an
    overlay spec for the same image, so `orphanLeases` is always empty.
    In real `atelet`, retaining `OverlaySpecFileName` alone is not enough:
    callers must retry before `ResetActorDirs*`, `RemoveActorDirs`,
    `RemoveActorFilesExceptState`, or `initBundleDirs` wipes the bundle; one
    spec file can hold multiple leases (rootfs plus image volumes); and
    `activeProviderLeases` must distinguish pending-release specs from live ones
    (or rely on periodic reconcile after removing the spec) so
    `reconcileProviderLeases` does not keep a dead lease alive during `Drain`.
    This proof relies on `dropSpecOnReleaseFail = false` and
    `fenceLatePrepare = true` (not `periodicReconcile`), and assumes
    `abortPrepareFail` can write a tracking record even when `WriteSpec` itself
    failed. -/
theorem fixed_every_lease_tracked {Id : Type} [DecidableEq Id]
    (trace : List (Action Id)) (s : State Id)
    (hrun : runTrace fixedConfig (initState Id) trace = .ok s) :
    (∀ e ∈ s.pluginLeases,
        hasInFlightPrepare s e.leaseId = false →
        lookupKey s.specs e.leaseId = some e.image)
      ∧ orphanLeases s = [] :=
  Proofs.fixed_every_lease_tracked trace s hrun

/-- Under any `Config` (including `fixedConfig`), across every valid trace from
    `initState`, no live actor's lease is ever dropped from `specs`, released
    from `Driver.leaseRefs`, or unmounted from `Driver.leases`.
    Scope: `releaseOk`, `releaseFail`, and `removeSpec` assume callers never
    release a live actor's lease, matching `releaseProviderLeases`'s documented
    precondition; in `cmd/atelet/main.go`, `Run` and `Restore` omit a
    `!workerCalled` guard and call `releaseProviderLeases` on error even after
    `workerCalled = true`. Plugin restart and `lease.json` loss or mismatch are
    also not modeled. -/
theorem live_actor_lease_and_mount_safe {Id : Type} [DecidableEq Id]
    (cfg : Config) (trace : List (Action Id)) (s : State Id)
    (hrun : runTrace cfg (initState Id) trace = .ok s) :
    ∀ e ∈ s.liveActors,
      lookupKey s.specs e.leaseId = some e.image
        ∧ lookupKey s.pluginLeases e.leaseId = some e.image
        ∧ e.image ∈ s.mounts :=
  Proofs.live_actor_lease_and_mount_safe cfg trace s hrun

/-- When `reconcileProviderLeases` completes with no in-flight prepare, the
    plugin's held leases equal the overlay specs in `s.specs` and zero orphans
    remain. Any spec still retained in `s.specs` after a failed release stays
    held until `releaseOk` and `removeSpec` finish, unless tracked separately
    from live specs.
    Scope: assumes every active spec has readable `lease.json` metadata, a
    matching image digest, and no concurrent teardown (in Go,
    `ReconcileImages` and `dropImagelessLeasesLocked` can drop leases on those
    paths while returning `nil`). Plugin restart (`Drain` returning `true`
    before `ReconcileImages`, and pre-reconcile `PrepareImage` overwriting
    `lease.json` or wiping `workDir` on rollback), the `draining` flag, and
    `image-provider-plugin-nydus-erofs` are out of scope. -/
theorem reconcile_matches_specs {Id : Type} [DecidableEq Id]
    (cfg : Config) (s s' : State Id) (trigger : ReconcileTrigger)
    (hno : noInFlightPrepares s = true)
    (hstep : step cfg s (.reconcile trigger) = .ok s') :
    s'.pluginLeases = s'.specs ∧ s'.specs = s.specs ∧ orphanLeases s' = [] :=
  Proofs.reconcile_matches_specs cfg s s' trigger hno hstep

/-- The executable `checkLiveSafety` predicate used by `trace_check` equals the
    conclusion of `live_actor_lease_and_mount_safe`. -/
theorem checkLiveSafety_iff {Id : Type} [DecidableEq Id] (s : State Id) :
    checkLiveSafety s = true ↔
      ∀ e ∈ s.liveActors,
        lookupKey s.specs e.leaseId = some e.image
          ∧ lookupKey s.pluginLeases e.leaseId = some e.image
          ∧ e.image ∈ s.mounts :=
  Proofs.checkLiveSafety_iff s

/-- The executable `checkAllTracked` predicate used by `trace_check` equals the
    tracking invariant in `fixed_every_lease_tracked`. -/
theorem checkAllTracked_iff {Id : Type} [DecidableEq Id] (s : State Id) :
    checkAllTracked s = true ↔
      ∀ e ∈ s.pluginLeases,
        hasInFlightPrepare s e.leaseId = false →
        lookupKey s.specs e.leaseId = some e.image :=
  Proofs.checkAllTracked_iff s

/-! ## Proposed bounded unleased-mount LRU eviction (issue #73, not yet implemented)

`evictUnleasedLRU` specifies a proposed mount cap and is not yet wired into
`image-provider-plugin`. -/

/-- `evictUnleasedLRU` preserves the exact subsequence of leased mounts,
    including order and multiplicity. -/
theorem evictUnleasedLRU_keeps_all_leased {Id : Type}
    (cap : Nat) (mounts : List (MountEntry Id)) :
    (evictUnleasedLRU cap mounts).filter (fun m => m.leased) =
      mounts.filter (fun m => m.leased) :=
  Proofs.evictUnleasedLRU_keeps_all_leased cap mounts

/-- `evictUnleasedLRU` never evicts or adds a leased mount. -/
theorem evictUnleasedLRU_leased_mem_iff {Id : Type}
    (cap : Nat) (mounts : List (MountEntry Id))
    (m : MountEntry Id) (hl : m.leased = true) :
    m ∈ evictUnleasedLRU cap mounts ↔ m ∈ mounts :=
  Proofs.evictUnleasedLRU_leased_mem_iff cap mounts m hl

/-- `evictUnleasedLRU` leaves `min (unleasedCount mounts) cap` unleased mounts,
    so it meets `cap` without evicting more mounts than needed. -/
theorem evictUnleasedLRU_unleased_count {Id : Type}
    (cap : Nat) (mounts : List (MountEntry Id)) :
    unleasedCount (evictUnleasedLRU cap mounts) = min (unleasedCount mounts) cap :=
  Proofs.evictUnleasedLRU_unleased_count cap mounts

/-- `evictUnleasedLRU` leaves at most `cap` unleased mounts for every `cap` and
    every list of mounts. -/
theorem evictUnleasedLRU_unleased_le_cap {Id : Type}
    (cap : Nat) (mounts : List (MountEntry Id)) :
    unleasedCount (evictUnleasedLRU cap mounts) ≤ cap :=
  Proofs.evictUnleasedLRU_unleased_le_cap cap mounts

/-- Every mount returned by `evictUnleasedLRU` came from the input list. -/
theorem evictUnleasedLRU_subset {Id : Type}
    (cap : Nat) (mounts : List (MountEntry Id))
    (m : MountEntry Id) (hm : m ∈ evictUnleasedLRU cap mounts) :
    m ∈ mounts :=
  Proofs.evictUnleasedLRU_subset cap mounts m hm

/-- `evictUnleasedLRU` never duplicates mounts: a duplicate-free input yields a
    duplicate-free output. -/
theorem evictUnleasedLRU_nodup {Id : Type}
    (cap : Nat) (mounts : List (MountEntry Id))
    (h : mounts.Nodup) :
    (evictUnleasedLRU cap mounts).Nodup :=
  Proofs.evictUnleasedLRU_nodup cap mounts h

/-- Priority: if any unleased `deleted` mount is kept, then every unleased
    `suspended` mount from the input is also kept. Equivalently, no unleased
    `suspended` mount is evicted while an unleased `deleted` mount remains. -/
theorem evictUnleasedLRU_deleted_before_suspended {Id : Type}
    (cap : Nat) (mounts : List (MountEntry Id))
    (d s : MountEntry Id)
    (hd_kept : d ∈ evictUnleasedLRU cap mounts)
    (hd_unleased : d.leased = false)
    (hd_del : d.reason = .deleted)
    (hs_in : s ∈ mounts)
    (hs_unleased : s.leased = false)
    (hs_susp : s.reason = .suspended) :
    s ∈ evictUnleasedLRU cap mounts :=
  Proofs.evictUnleasedLRU_deleted_before_suspended cap mounts d s hd_kept hd_unleased hd_del hs_in hs_unleased hs_susp

/-- LRU order within a tier: if an unleased mount `m1` is kept and `m2` is an
    unleased mount with the same `ReleaseReason` and strictly larger `lastUsed`,
    then `m2` is also kept. -/
theorem evictUnleasedLRU_lru_within_tier {Id : Type}
    (cap : Nat) (mounts : List (MountEntry Id))
    (m1 m2 : MountEntry Id)
    (h1_kept : m1 ∈ evictUnleasedLRU cap mounts)
    (h2_in : m2 ∈ mounts)
    (h1_u : m1.leased = false)
    (h2_u : m2.leased = false)
    (hreason : m1.reason = m2.reason)
    (hlt : m1.lastUsed < m2.lastUsed) :
    m2 ∈ evictUnleasedLRU cap mounts :=
  Proofs.evictUnleasedLRU_lru_within_tier cap mounts m1 m2 h1_kept h2_in h1_u h2_u hreason hlt

/-! ## Non-vacuity witnesses -/

/-- Witness showing `fixedConfig` retains the spec and rejects `removeSpec` after
    a failed `ReleaseImage`, then succeeds on retry, unmounts on `idleTimer`,
    and lets `Drain` return `true`. -/
theorem witness_fixed_retry_after_failed_release :
    ∃ (beforeRetry : List (Action Nat)) (sMid s : State Nat),
      runTrace fixedConfig (initState Nat) beforeRetry = .ok sMid
        ∧ .releaseFail 1 ∈ beforeRetry
        ∧ lookupKey sMid.specs 1 = some 10
        ∧ lookupKey sMid.pluginLeases 1 = some 10
        ∧ (step fixedConfig sMid (.removeSpec 1)).isOk = false
        ∧ runTrace fixedConfig sMid [.releaseOk 1, .removeSpec 1, .idleTimer 10] = .ok s
        ∧ s.pluginLeases = []
        ∧ s.specs = []
        ∧ s.mounts = []
        ∧ canDrain s = true :=
  Proofs.witness_fixed_retry_after_failed_release

/-- Witness showing a live actor reaches a running state and keeps its lease and
    mount when `idleTimer` fires. -/
theorem witness_live_actor_survives_idle_timer :
    ∃ (trace : List (Action Nat)) (s s' : State Nat),
      runTrace fixedConfig (initState Nat) trace = .ok s
        ∧ (⟨1, 10⟩ : LeaseEntry Nat) ∈ s.liveActors
        ∧ step fixedConfig s (.idleTimer 10) = .ok s'
        ∧ (⟨1, 10⟩ : LeaseEntry Nat) ∈ s'.liveActors
        ∧ lookupKey s'.pluginLeases 1 = some 10
        ∧ 10 ∈ s'.mounts :=
  Proofs.witness_live_actor_survives_idle_timer

/-- Witness showing `reconcile .socketReplaced` clears a non-empty orphan set
    reachable from `initState` under `currentConfig` and restores
    `canDrain = true`. -/
theorem witness_reconcile_recovers_orphan :
    ∃ (trace : List (Action Nat)) (s s' : State Nat),
      runTrace currentConfig (initState Nat) trace = .ok s
        ∧ orphanLeases s ≠ []
        ∧ noInFlightPrepares s = true
        ∧ step currentConfig s (.reconcile .socketReplaced) = .ok s'
        ∧ orphanLeases s' = []
        ∧ canDrain s' = true :=
  Proofs.witness_reconcile_recovers_orphan

/-- Witness showing `evictUnleasedLRU` keeps a leased mount, evicts the oldest
    `deleted` mount (`lastUsed = 1`) before a newer `deleted` mount (`9`) at
    `cap = 2`, and keeps an older `suspended` mount (`2`) over the newer
    `deleted` mount (`9`) at `cap = 1`. -/
theorem witness_evictUnleasedLRU_priority_and_lru :
    let mLeased : MountEntry Nat := ⟨1, true, .deleted, 0⟩
    let mDelOld : MountEntry Nat := ⟨2, false, .deleted, 1⟩
    let mDelNew : MountEntry Nat := ⟨3, false, .deleted, 9⟩
    let mSuspOld : MountEntry Nat := ⟨4, false, .suspended, 2⟩
    let input := [mDelNew, mSuspOld, mLeased, mDelOld]
    let kept2 := evictUnleasedLRU 2 input
    let kept1 := evictUnleasedLRU 1 input
    mLeased ∈ kept2 ∧ mSuspOld ∈ kept2 ∧ mDelNew ∈ kept2 ∧ mDelOld ∉ kept2
      ∧ unleasedCount kept2 = 2
      ∧ mLeased ∈ kept1 ∧ mSuspOld ∈ kept1 ∧ mDelNew ∉ kept1 ∧ mDelOld ∉ kept1
      ∧ unleasedCount kept1 = 1 :=
  Proofs.witness_evictUnleasedLRU_priority_and_lru

end SubstrateFormal.Leases.Spec
