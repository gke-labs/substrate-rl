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

/-!
# Image provider lease model

Executable, total, unbounded Lean 4 model of the lease protocol between
`cmd/atelet` (`main.go`, `oci.go`, `imageprovider_reconcile.go`) and
`_fork/extern/image-provider-plugin/plugin` (`lease.go`, `reconcile.go`,
`drain.go`), plus a proposed bounded unleased-mount LRU eviction policy for
issue #73 (not yet implemented in `image-provider-plugin`).

Plugin restart (including `Drain` before `ReconcileImages` and pre-reconcile
`PrepareImage` interacting with `lease.json`), the plugin `draining` flag and
drain timeout, and `image-provider-plugin-nydus-erofs` are out of scope.

Lease IDs and image references are parameterized over an arbitrary `Id` type
with `DecidableEq`, and stored in unbounded `List`s.
-/

namespace SubstrateFormal.Leases

/-! ## Protocol configuration and state -/

/-- Policy switches separating current `atelet` behavior from the fixed
    contract. -/
structure Config where
  /-- When true, `releaseProviderLeases` may remove the overlay spec after a
      failed `ReleaseImage`, and a failed compensating release on abort or
      timeout writes no tracking spec. -/
  dropSpecOnReleaseFail : Bool
  /-- When true, `monitorImageProvider` may call `reconcileProviderLeases`
      periodically without waiting for `newProviderSocket`. -/
  periodicReconcile : Bool
  /-- When true, the plugin refuses to install a lease for a `PrepareImage`
      whose caller already timed out or canceled. -/
  fenceLatePrepare : Bool
  deriving DecidableEq, Repr

/-- Current repository behavior in `cmd/atelet` and `image-provider-plugin`. -/
def currentConfig : Config :=
  { dropSpecOnReleaseFail := true
  , periodicReconcile := false
  , fenceLatePrepare := false }

/-- Candidate fixed contract: retain tracking specs on failed release, run
    periodic reconcile, and fence late `PrepareImage` completions after
    cancellation. Retaining `OverlaySpecFileName` alone is not enough in real
    `atelet`: callers wipe bundle directories (`ResetActorDirs*`,
    `RemoveActorDirs`, `RemoveActorFilesExceptState`, `initBundleDirs`), one
    spec file can hold multiple leases, and an unmarked retained spec is
    reported as live by `activeProviderLeases` during `reconcileProviderLeases`
    (keeping the lease held during `Drain`). Also, `abortPrepareFail` assumes
    writing a tracking record succeeds even if `WriteSpec` failed. See
    `LeaseSpec.fixed_every_lease_tracked`. -/
def fixedConfig : Config :=
  { dropSpecOnReleaseFail := false
  , periodicReconcile := true
  , fenceLatePrepare := true }

/-- A lease binding a `leaseId` (from `providerLeaseID`) to an `image` ref. -/
structure LeaseEntry (Id : Type) where
  leaseId : Id
  image : Id
  deriving DecidableEq, Repr

/-- Why `reconcileProviderLeases` ran. -/
inductive ReconcileTrigger where
  /-- Startup or plugin restart detected by `newProviderSocket`. -/
  | socketReplaced
  /-- Periodic reconcile without a plugin socket replacement. -/
  | periodic
  deriving DecidableEq, Repr

/-- Joint state of `atelet` and the image provider plugin. -/
structure State (Id : Type) where
  /-- `PrepareImage` RPCs currently running on `atelet` (under
      `providerLeaseMu.RLock`). -/
  inFlight : List (LeaseEntry Id) := []
  /-- Leases returned by `PrepareImage` before `imagecache.WriteSpec` runs
      (still under `providerLeaseMu.RLock`). -/
  awaitingSpec : List (LeaseEntry Id) := []
  /-- `PrepareImage` RPCs that timed out on `atelet` whose server-side work
      may still finish or abort. -/
  timedOut : List (LeaseEntry Id) := []
  /-- Leases recorded in on-disk overlay specs under `actorsDir`. -/
  specs : List (LeaseEntry Id) := []
  /-- Leases whose most recent `ReleaseImage` returned an error. -/
  failedRelease : List Id := []
  /-- Leases actively used by a running worker workload. -/
  liveActors : List (LeaseEntry Id) := []
  /-- `Driver.leaseRefs` held on the plugin. -/
  pluginLeases : List (LeaseEntry Id) := []
  /-- Mounted image refs in `Driver.leases`. -/
  mounts : List Id := []
  deriving DecidableEq, Repr

def initState (Id : Type) : State Id := {}

/-! ## Association-list helpers -/

section Helpers

variable {Id : Type} [DecidableEq Id]

def lookupKey (xs : List (LeaseEntry Id)) (lid : Id) : Option Id :=
  match xs with
  | [] => none
  | e :: rest => if decide (e.leaseId = lid) then some e.image else lookupKey rest lid

def hasKey (xs : List (LeaseEntry Id)) (lid : Id) : Bool :=
  (lookupKey xs lid).isSome

def removeKey (xs : List (LeaseEntry Id)) (lid : Id) : List (LeaseEntry Id) :=
  xs.filter (fun e => decide (e.leaseId ≠ lid))

def putEntry (xs : List (LeaseEntry Id)) (lid img : Id) : List (LeaseEntry Id) :=
  { leaseId := lid, image := img } :: removeKey xs lid

def hasId (xs : List Id) (x : Id) : Bool :=
  xs.any (fun y => decide (y = x))

def addId (xs : List Id) (x : Id) : List Id :=
  if hasId xs x then xs else x :: xs

def removeId (xs : List Id) (x : Id) : List Id :=
  xs.filter (fun y => decide (y ≠ x))

def dedupIds (xs : List Id) : List Id :=
  xs.foldr (fun x acc => addId acc x) []

/-- Mirrors `Driver.leaseCountLocked`. -/
def leaseCount (xs : List (LeaseEntry Id)) (img : Id) : Nat :=
  (xs.filter (fun e => decide (e.image = img))).length

/-- True when `lid` has an active, awaiting-spec, or timed-out prepare. -/
def hasInFlightPrepare (s : State Id) (lid : Id) : Bool :=
  hasKey s.inFlight lid || hasKey s.awaitingSpec lid || hasKey s.timedOut lid

/-- True when no prepare is in flight, awaiting a spec, or timed out. -/
def noInFlightPrepares (s : State Id) : Bool :=
  s.inFlight.isEmpty && s.awaitingSpec.isEmpty && s.timedOut.isEmpty

/-- Plugin leases with no overlay spec and no in-flight prepare. -/
def orphanLeases (s : State Id) : List (LeaseEntry Id) :=
  s.pluginLeases.filter (fun e => !hasKey s.specs e.leaseId && !hasInFlightPrepare s e.leaseId)

/-- Mirrors `Driver.notifyDrainedLocked`: `Driver.Drain` can return `true` (all
    leases released) once no lease is held in `Driver.leaseRefs`. In Go,
    `Drain` still returns `false` after `DefaultDrainTimeout` (30m) or context
    cancellation. -/
def canDrain (s : State Id) : Bool :=
  s.pluginLeases.isEmpty

/-- Executable check that every live actor's lease is in `specs`, held by the
    plugin, and mounted. -/
def checkLiveSafety (s : State Id) : Bool :=
  s.liveActors.all (fun e =>
    decide (lookupKey s.specs e.leaseId = some e.image)
      && decide (lookupKey s.pluginLeases e.leaseId = some e.image)
      && hasId s.mounts e.image)

/-- Executable check that every held plugin lease with no in-flight prepare is
    tracked by an overlay spec for the same image. -/
def checkAllTracked (s : State Id) : Bool :=
  s.pluginLeases.all (fun e =>
    hasInFlightPrepare s e.leaseId
      || decide (lookupKey s.specs e.leaseId = some e.image))

end Helpers

/-! ## Protocol transitions -/

/-- Events in the `atelet` and `image-provider-plugin` lease protocol. -/
inductive Action (Id : Type) where
  /-- `imageSource.prepare` starts `PrepareImage(lid, img)`. -/
  | prepareStart (lid img : Id)
  /-- `PrepareImage` succeeds, taking the lease and mounting `img`. -/
  | prepareOk (lid img : Id)
  /-- `PrepareImage` times out on `atelet`, which issues one compensating
      `ReleaseImage(lid, "")` (`oci.go`). `alreadyHeld` says whether the plugin
      had already acquired the lease; `compensateOk` says whether the
      compensating `ReleaseImage` succeeded. -/
  | prepareTimeout (lid img : Id) (alreadyHeld compensateOk : Bool)
  /-- A timed-out server-side `PrepareImage` finishes after the client gave up. -/
  | prepareLateComplete (lid img : Id)
  /-- A timed-out server-side `PrepareImage` exits without taking a lease. -/
  | prepareLateAbort (lid : Id)
  /-- `imagecache.WriteSpec` records `(lid, img)` in the overlay spec. -/
  | writeSpec (lid img : Id)
  /-- `prepareOCIDirectory` fails before `WriteSpec` and its compensating
      `ReleaseImage` succeeds. -/
  | abortPrepareOk (lid : Id)
  /-- `prepareOCIDirectory` fails before `WriteSpec` and its compensating
      `ReleaseImage` fails. -/
  | abortPrepareFail (lid : Id)
  /-- Worker starts running a workload backed by `(lid, img)`. -/
  | startWorker (lid img : Id)
  /-- Worker stops using `lid` (checkpoint complete or terminated). -/
  | stopWorker (lid : Id)
  /-- `releaseProviderLeases` calls `ReleaseImage(lid)` and it succeeds. -/
  | releaseOk (lid : Id)
  /-- `releaseProviderLeases` calls `ReleaseImage(lid)` and it fails. -/
  | releaseFail (lid : Id)
  /-- `releaseProviderLeases` finds no overlay spec for `lid` and sends no RPC. -/
  | releaseNoSpec (lid : Id)
  /-- `releaseProviderLeases` removes the overlay spec for `lid`. -/
  | removeSpec (lid : Id)
  /-- `reconcileProviderLeases` calls `ReconcileImages` with `s.specs`. The
      model blocks `reconcile` while `inFlight` or `awaitingSpec` is non-empty,
      but permits `reconcile` between `releaseOk` and `removeSpec` (which can
      re-add the lease), whereas Go's `releaseProviderLeases` holds
      `providerLeaseMu.RLock()`. -/
  | reconcile (trigger : ReconcileTrigger)
  /-- `Driver.evictIdleLease` fires for `img`. -/
  | idleTimer (img : Id)
  deriving DecidableEq, Repr

/-- True for actions that neither replace the plugin socket nor start a fresh
    `PrepareImage` reusing `lid`. Includes `releaseOk`, `releaseFail`,
    `releaseNoSpec`, `removeSpec`, `idleTimer`, `reconcile .periodic`, and all
    actions on other leases. -/
def Action.isNonRestartWithoutReuse {Id : Type} [DecidableEq Id] (lid : Id) : Action Id → Bool
  | .reconcile .socketReplaced => false
  | .prepareStart l _ => decide (l ≠ lid)
  | _ => true

section Step

variable {Id : Type} [DecidableEq Id]

/-- Single checked protocol step. Returns `.error` when a precondition fails. -/
def step (cfg : Config) (s : State Id) : Action Id → Except String (State Id)
  | .prepareStart lid img =>
      if hasInFlightPrepare s lid then
        .error "prepareStart: lease already has an in-flight prepare"
      else if hasKey s.liveActors lid then
        .error "prepareStart: lease belongs to a live actor"
      else if hasKey s.specs lid then
        .error "prepareStart: lease already has an overlay spec"
      else
        match lookupKey s.pluginLeases lid with
        | some heldImg =>
            if decide (heldImg = img) then
              .ok { s with inFlight := putEntry s.inFlight lid img }
            else
              .error "prepareStart: lease ID is held for another image"
        | none =>
            .ok { s with inFlight := putEntry s.inFlight lid img }
  | .prepareOk lid img =>
      if decide (lookupKey s.inFlight lid = some img) then
        .ok { s with
              inFlight := removeKey s.inFlight lid
              awaitingSpec := putEntry s.awaitingSpec lid img
              pluginLeases := putEntry s.pluginLeases lid img
              mounts := addId s.mounts img }
      else
        .error "prepareOk: matching prepare is not in flight"
  | .prepareTimeout lid img alreadyHeld compensateOk =>
      if decide (lookupKey s.inFlight lid = some img) then
        let inFlight' := removeKey s.inFlight lid
        let timedOut' := if alreadyHeld then s.timedOut else putEntry s.timedOut lid img
        let mounts' := if alreadyHeld then addId s.mounts img else s.mounts
        if alreadyHeld && !compensateOk then
          let specs' :=
            if cfg.dropSpecOnReleaseFail then s.specs else putEntry s.specs lid img
          .ok { s with
                inFlight := inFlight'
                timedOut := timedOut'
                specs := specs'
                pluginLeases := putEntry s.pluginLeases lid img
                mounts := mounts' }
        else if compensateOk then
          .ok { s with
                inFlight := inFlight'
                timedOut := timedOut'
                pluginLeases := removeKey s.pluginLeases lid
                mounts := mounts' }
        else
          .ok { s with inFlight := inFlight', timedOut := timedOut', mounts := mounts' }
      else
        .error "prepareTimeout: matching prepare is not in flight"
  | .prepareLateComplete lid img =>
      if decide (lookupKey s.timedOut lid = some img) then
        let timedOut' := removeKey s.timedOut lid
        if cfg.fenceLatePrepare then
          .ok { s with timedOut := timedOut' }
        else
          .ok { s with
                timedOut := timedOut'
                pluginLeases := putEntry s.pluginLeases lid img
                mounts := addId s.mounts img }
      else
        .error "prepareLateComplete: matching prepare is not timed out"
  | .prepareLateAbort lid =>
      if hasKey s.timedOut lid then
        .ok { s with timedOut := removeKey s.timedOut lid }
      else
        .error "prepareLateAbort: lease is not timed out"
  | .writeSpec lid img =>
      if decide (lookupKey s.awaitingSpec lid = some img) && !hasKey s.specs lid then
        .ok { s with
              awaitingSpec := removeKey s.awaitingSpec lid
              specs := putEntry s.specs lid img }
      else
        .error "writeSpec: lease is not awaiting a spec or already has one"
  | .abortPrepareOk lid =>
      if hasKey s.awaitingSpec lid then
        .ok { s with
              awaitingSpec := removeKey s.awaitingSpec lid
              pluginLeases := removeKey s.pluginLeases lid }
      else
        .error "abortPrepareOk: lease is not awaiting a spec"
  | .abortPrepareFail lid =>
      match lookupKey s.awaitingSpec lid with
      | none => .error "abortPrepareFail: lease is not awaiting a spec"
      | some img =>
          if hasKey s.specs lid then
            .error "abortPrepareFail: lease already has an overlay spec"
          else
            let specs' :=
              if cfg.dropSpecOnReleaseFail then s.specs else putEntry s.specs lid img
            .ok { s with
                  awaitingSpec := removeKey s.awaitingSpec lid
                  specs := specs' }
  | .startWorker lid img =>
      if decide (lookupKey s.specs lid = some img)
          && decide (lookupKey s.pluginLeases lid = some img)
          && hasId s.mounts img
          && !hasInFlightPrepare s lid then
        .ok { s with liveActors := putEntry s.liveActors lid img }
      else
        .error "startWorker: lease must be in specs, held, mounted, and not in flight"
  | .stopWorker lid =>
      if hasKey s.liveActors lid then
        .ok { s with liveActors := removeKey s.liveActors lid }
      else
        .error "stopWorker: lease has no live actor"
  | .releaseOk lid =>
      if !hasKey s.specs lid then
        .error "releaseOk: lease has no overlay spec"
      else if hasKey s.liveActors lid then
        .error "releaseOk: cannot release a live actor's lease"
      else
        .ok { s with
              pluginLeases := removeKey s.pluginLeases lid
              failedRelease := removeId s.failedRelease lid }
  | .releaseFail lid =>
      if !hasKey s.specs lid then
        .error "releaseFail: lease has no overlay spec"
      else if hasKey s.liveActors lid then
        .error "releaseFail: cannot release a live actor's lease"
      else
        .ok { s with failedRelease := addId s.failedRelease lid }
  | .releaseNoSpec lid =>
      if hasKey s.specs lid then
        .error "releaseNoSpec: overlay spec is still present"
      else
        .ok s
  | .removeSpec lid =>
      if !hasKey s.specs lid then
        .error "removeSpec: lease has no overlay spec"
      else if hasKey s.liveActors lid then
        .error "removeSpec: cannot remove a live actor's overlay spec"
      else if !hasKey s.pluginLeases lid
          || (cfg.dropSpecOnReleaseFail && hasId s.failedRelease lid) then
        .ok { s with
              specs := removeKey s.specs lid
              failedRelease := removeId s.failedRelease lid }
      else if !cfg.dropSpecOnReleaseFail then
        .error "removeSpec: plugin still holds the lease and dropSpecOnReleaseFail is false"
      else
        .error "removeSpec: plugin still holds the lease and no failed release was recorded"
  | .reconcile trigger =>
      if decide (trigger = .periodic) && !cfg.periodicReconcile then
        .error "reconcile: periodic reconcile is disabled"
      else if !(s.inFlight.isEmpty && s.awaitingSpec.isEmpty) then
        .error "reconcile: blocked while a bundle prepare holds providerLeaseMu"
      else
        let keptTimedOut :=
          s.pluginLeases.filter (fun e =>
            s.timedOut.any (fun t => decide (t.image = e.image)) && !hasKey s.specs e.leaseId)
        let leases' := s.specs ++ keptTimedOut
        .ok { s with
              pluginLeases := leases'
              mounts := dedupIds (leases'.map LeaseEntry.image) }
  | .idleTimer img =>
      if decide (leaseCount s.pluginLeases img = 0)
          && decide (leaseCount s.inFlight img = 0) then
        .ok { s with mounts := removeId s.mounts img }
      else
        .ok s

/-- Runs a list of actions, stopping at the first invalid transition. -/
def runTrace (cfg : Config) (s : State Id) : List (Action Id) → Except String (State Id)
  | [] => .ok s
  | a :: rest =>
      match step cfg s a with
      | .error msg => .error msg
      | .ok s' => runTrace cfg s' rest

end Step

/-! ## Proposed bounded unleased-mount LRU eviction (issue #73, not yet implemented) -/

/-- Release reason of an unleased image mount. `deleted` actors will not resume
    and are evicted before `suspended` actors. -/
inductive ReleaseReason where
  | deleted
  | suspended
  deriving DecidableEq, Repr

/-- One mounted image tracked by the eviction policy. Smaller `lastUsed` means
    least recently used. -/
structure MountEntry (Id : Type) where
  image : Id
  leased : Bool
  reason : ReleaseReason
  lastUsed : Nat
  deriving DecidableEq, Repr

/-- Number of unleased mounts in `mounts`. -/
def unleasedCount {Id : Type} (mounts : List (MountEntry Id)) : Nat :=
  (mounts.filter (fun m => !m.leased)).length

/-- Inserts `x` into a list sorted in ascending `lastUsed` order (oldest first). -/
def insertByLastUsed {Id : Type} (x : MountEntry Id) :
    List (MountEntry Id) → List (MountEntry Id)
  | [] => [x]
  | y :: ys =>
      if decide (x.lastUsed ≤ y.lastUsed) then x :: y :: ys
      else y :: insertByLastUsed x ys

/-- Sorts mounts in ascending `lastUsed` order (oldest first). -/
def sortByLastUsed {Id : Type} : List (MountEntry Id) → List (MountEntry Id)
  | [] => []
  | x :: xs => insertByLastUsed x (sortByLastUsed xs)

/-- Proposed policy for issue #73 (not yet implemented in
    `image-provider-plugin`): evicts unleased mounts until at most `cap`
    unleased mounts remain. Leased mounts are never evicted. Unleased `deleted`
    mounts are evicted before unleased `suspended` mounts, oldest `lastUsed`
    first within each tier. -/
def evictUnleasedLRU {Id : Type} (cap : Nat) (mounts : List (MountEntry Id)) :
    List (MountEntry Id) :=
  let leased := mounts.filter (fun m => m.leased)
  let deleted := sortByLastUsed (mounts.filter (fun m => !m.leased && decide (m.reason = .deleted)))
  let suspended := sortByLastUsed (mounts.filter (fun m => !m.leased && decide (m.reason = .suspended)))
  let ordered := deleted ++ suspended
  let toDrop := ordered.length - cap
  leased ++ ordered.drop toDrop

end SubstrateFormal.Leases
