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

import SubstrateFormal.Jail.JailModel
import SubstrateFormal.Jail.JailProofs

/-!
# Target jail isolation and exclusive ID-allocation specification

Target post-VMM-escape jail containment and exclusive ID-allocation contract
(assuming a working Linux kernel and jailer). Proofs apply to this model;
conformance tests verify the specific production paths and inputs they exercise.
Every theorem has a one-line body delegating to `JailProofs.lean`.
-/

namespace SubstrateFormal.Jail.Spec

open SubstrateFormal.Jail

/-! ## 1. Reusable exclusive ID allocator with kill-before-release -/

/-- Every ID accepted by `inRange` is strictly positive and lies in
    `[base, base + span)`. -/
theorem inRange_pos {r : IdRange} {u : Nat} (h : inRange r u = true) :
    0 < u ∧ r.base ≤ u ∧ u < r.base + r.span :=
  Proofs.inRange_pos h

/-- The executable `checkAllocInv` predicate equals `AllocInv`. -/
theorem checkAllocInv_iff {Id : Type} [DecidableEq Id]
    (r : IdRange) (s : AllocState Id) :
    checkAllocInv r s = true ↔ AllocInv r s :=
  Proofs.checkAllocInv_iff r s

/-- Every state reachable from `initAlloc` satisfies `AllocInv`. -/
theorem alloc_inv_reachable {Id : Type} [DecidableEq Id]
    (r : IdRange) (trace : List (AllocAction Id)) (s : AllocState Id)
    (hrun : runAlloc r (initAlloc Id) trace = .ok s) :
    AllocInv r s :=
  Proofs.alloc_inv_reachable r trace s hrun

/-- At most one actor or surviving process holds any ID `u` in any reachable
    state, and every held ID is positive and in range. -/
theorem alloc_exclusive_id {Id : Type} [DecidableEq Id]
    (r : IdRange) (trace : List (AllocAction Id)) (s : AllocState Id)
    (hrun : runAlloc r (initAlloc Id) trace = .ok s) :
    (∀ a b u, holdsId s a u → holdsId s b u → a = b)
      ∧ (∀ a u, holdsId s a u → inRange r u = true ∧ 0 < u) :=
  Proofs.alloc_exclusive_id r trace s hrun

/-- A stale or concurrent `release(a, u)` succeeds as a no-op and preserves
    `b`'s claim, owner record, and quota limit on `u`. -/
theorem alloc_stale_release_preserves_other {Id : Type} [DecidableEq Id]
    (r : IdRange) (s : AllocState Id) (a b : Id) (u : Nat)
    (hne : a ≠ b) (hown : alistGet s.idOwners u = some b) :
    ∃ s', stepAlloc r s (.release a u) = .ok s'
      ∧ alistGet s'.idOwners u = some b
      ∧ alistGet s'.actorIds b = alistGet s.actorIds b
      ∧ alistGet s'.limits u = alistGet s.limits u :=
  Proofs.alloc_stale_release_preserves_other r s a b u hne hown

/-- Any accepted `release(a, u)` preserves every other actor `b`'s claim and
    quota limit on any ID `u'`. -/
theorem alloc_release_preserves_other_any {Id : Type} [DecidableEq Id]
    (r : IdRange) (s s' : AllocState Id) (a b : Id) (u u' : Nat)
    (hne : a ≠ b) (hown : alistGet s.idOwners u' = some b)
    (hstep : stepAlloc r s (.release a u) = .ok s') :
    alistGet s'.idOwners u' = some b
      ∧ alistGet s'.actorIds b = alistGet s.actorIds b
      ∧ alistGet s'.limits u' = alistGet s.limits u' :=
  Proofs.alloc_release_preserves_other_any r s s' a b u u' hne hown hstep

/-- `release(a, u)` is rejected while any process of `a` may still be alive. -/
theorem alloc_release_blocked_while_alive {Id : Type} [DecidableEq Id]
    (r : IdRange) (s : AllocState Id) (a : Id) (u u' : Nat)
    (hown : alistGet s.idOwners u = some a)
    (halive : (a, u') ∈ s.liveProcs) :
    (stepAlloc r s (.release a u)).isOk = false :=
  Proofs.alloc_release_blocked_while_alive r s a u u' hown halive

/-- In any reachable state, no `release` by any actor frees an ID held by a
    surviving process. -/
theorem alloc_live_proc_never_freed {Id : Type} [DecidableEq Id]
    (r : IdRange) (trace : List (AllocAction Id)) (s s' : AllocState Id)
    (a c : Id) (u : Nat)
    (hrun : runAlloc r (initAlloc Id) trace = .ok s)
    (halive : (a, u) ∈ s.liveProcs)
    (hstep : stepAlloc r s (.release c u) = .ok s') :
    alistGet s'.idOwners u = some a ∧ (a, u) ∈ s'.liveProcs :=
  Proofs.alloc_live_proc_never_freed r trace s s' a c u hrun halive hstep

/-- Ordered teardown rejects release when both primary and fallback kills fail,
    and frees the ID and limit once either kill confirms `processGone`. -/
theorem alloc_teardown_kill_before_release {Id : Type} [DecidableEq Id]
    (r : IdRange) (s : AllocState Id) (a : Id) (u : Nat)
    (hown : alistGet s.idOwners u = some a)
    (halive : (a, u) ∈ s.liveProcs)
    (primaryOk fallbackOk : Bool) :
    (primaryOk = false ∧ fallbackOk = false →
      (runAlloc r s (teardownSteps a u primaryOk fallbackOk)).isOk = false)
    ∧ (primaryOk = true ∨ fallbackOk = true →
      ∃ s', runAlloc r s (teardownSteps a u primaryOk fallbackOk) = .ok s'
        ∧ processGone s' a = true
        ∧ alistGet s'.idOwners u = none
        ∧ alistGet s'.limits u = none) :=
  Proofs.alloc_teardown_kill_before_release r s a u hown halive primaryOk fallbackOk

/-- From any reachable state, `recover` removes all orphaned IDs while keeping
    every recorded owner, its quota limit, and all live processes. -/
theorem alloc_recover_clears_orphans_preserves_live {Id : Type} [DecidableEq Id]
    (r : IdRange) (trace : List (AllocAction Id)) (s s' : AllocState Id)
    (hrun : runAlloc r (initAlloc Id) trace = .ok s)
    (hstep : stepAlloc r s .recover = .ok s') :
    orphanIds s' = []
      ∧ s'.liveProcs = s.liveProcs
      ∧ (∀ a u, alistGet s.actorIds a = some u →
          alistGet s'.idOwners u = some a
            ∧ alistGet s'.actorIds a = some u
            ∧ alistGet s'.limits u = alistGet s.limits u) :=
  Proofs.alloc_recover_clears_orphans_preserves_live r trace s s' hrun hstep

/-! ## 2. Mount-table and path disjointness -/

/-- `dedupePaths` returns a duplicate-free list. -/
theorem dedupePaths_nodup {Seg : Type} [DecidableEq Seg] (ps : List (Path Seg)) :
    (dedupePaths ps).Nodup :=
  Proofs.dedupePaths_nodup ps

/-- No path returned by `dedupePaths` is a strict ancestor of another. -/
theorem dedupePaths_antichain {Seg : Type} [DecidableEq Seg] (ps : List (Path Seg)) :
    ∀ p ∈ dedupePaths ps, ∀ q ∈ dedupePaths ps, isPfx p q = true → p = q :=
  Proofs.dedupePaths_antichain ps

/-- Every path returned by `dedupePaths` comes from the input list. -/
theorem dedupePaths_subset {Seg : Type} [DecidableEq Seg] (ps : List (Path Seg)) :
    ∀ q ∈ dedupePaths ps, q ∈ ps :=
  Proofs.dedupePaths_subset ps

/-- `dedupePaths` covers the exact same set of descendant paths as `ps`. -/
theorem dedupePaths_covered_iff {Seg : Type} [DecidableEq Seg]
    (ps : List (Path Seg)) (x : Path Seg) :
    (∃ q ∈ dedupePaths ps, isPfx q x = true) ↔ (∃ p ∈ ps, isPfx p x = true) :=
  Proofs.dedupePaths_covered_iff ps x

/-- `dedupePaths` preserves disjointness from any private path list. -/
theorem dedupePaths_preserves_disjoint {Seg : Type} [DecidableEq Seg]
    (ps priv : List (Path Seg))
    (h : checkPathsDisjoint ps priv = true) :
    checkPathsDisjoint (dedupePaths ps) priv = true :=
  Proofs.dedupePaths_preserves_disjoint ps priv h

/-- An absent or root `stageDir` is skipped and does not suppress read-only
    drives outside `vmDir` and `upperDir`. -/
theorem empty_stage_skipped {Seg : Type} [DecidableEq Seg]
    (vmDir upperDir kernel image : Path Seg)
    (stageDir restoreDir : Option (Path Seg))
    (drives : List (DriveInput Seg))
    (hempty : stageDir = none ∨ stageDir = some []) :
    let spec := buildJailSpec vmDir upperDir stageDir kernel image restoreDir drives
    spec.snapshotStage = none
      ∧ [] ∉ spec.rw
      ∧ (∀ d ∈ drives, ∀ tgt,
          driveBindTarget d = some tgt →
          (vmDir = [] ∨ isPfx vmDir d.path = false) →
          (upperDir = [] ∨ isPfx upperDir d.path = false) →
          tgt ∈ spec.ro) :=
  Proofs.empty_stage_skipped vmDir upperDir kernel image stageDir restoreDir drives hempty

/-- A flat `.erofs` drive binds only its own file and stays disjoint from
    sibling files in the same directory. -/
theorem erofs_drive_binds_file_only {Seg : Type} [DecidableEq Seg]
    (dir : Path Seg) (file otherFile : Seg) (hne : file ≠ otherFile) :
    driveBindTarget { path := dir ++ [file], isErofs := true } = some (dir ++ [file])
      ∧ pathsOverlap (dir ++ [file]) (dir ++ [otherFile]) = false :=
  Proofs.erofs_drive_binds_file_only dir file otherFile hne

/-- For distinct actors `a ≠ b` under a valid node layout, actor `a`'s `rw`,
    `ro`, and `snapshotStage` paths (and `rw`/`ro` after `dedupePaths`) never
    equal, contain, or lie under any private path of actor `b` (sibling `.erofs`
    files are covered by `erofs_drive_binds_file_only`). -/
theorem jailSpec_disjoint_actors {Seg : Type} [DecidableEq Seg]
    (L : NodeLayout Seg) (hL : ValidLayout L) (a b : Seg) (hne : a ≠ b)
    (upperDir kernel image : Path Seg)
    (stageDir restoreDir : Option (Path Seg))
    (drives : List (DriveInput Seg))
    (hupper : isPfx (L.actorsBase ++ [a]) upperDir = true)
    (hstage : ∀ p, stageDir = some p → p ≠ [] →
      isPfx (L.actorsBase ++ [a]) p = true ∨ isPfx (L.snapshotsBase ++ [a]) p = true)
    (hkernel : isActorOrSharedPath L a kernel)
    (himage : isActorOrSharedPath L a image)
    (hrestore : ∀ p, restoreDir = some p → p ≠ [] → isPfx (L.snapshotsBase ++ [a]) p = true)
    (hdrives : ∀ d ∈ drives, ValidActorDrive L a d) :
    let spec := buildJailSpec (L.vmBase ++ [a]) upperDir stageDir kernel image restoreDir drives
    checkSpecDisjoint spec (actorPrivateRoots L b) = true
      ∧ (∀ m ∈ dedupePaths spec.rw ++ dedupePaths spec.ro,
          ∀ r ∈ actorPrivateRoots L b, ∀ q, isPfx r q = true →
            pathsOverlap m q = false) :=
  Proofs.jailSpec_disjoint_actors L hL a b hne upperDir kernel image stageDir restoreDir drives hupper hstage hkernel himage hrestore hdrives

/-- The executable `checkSpecDisjoint` predicate matches non-root disjointness
    across `rw`, `ro`, and `snapshotStage`. -/
theorem checkSpecDisjoint_iff {Seg : Type} [DecidableEq Seg]
    (spec : JailSpec Seg) (priv : List (Path Seg)) :
    checkSpecDisjoint spec priv = true ↔
      (∀ m ∈ spec.rw ++ spec.ro ++ spec.snapshotStage.toList, m ≠ [])
        ∧ (∀ m ∈ spec.rw ++ spec.ro ++ spec.snapshotStage.toList,
            ∀ q ∈ priv, pathsOverlap m q = false) :=
  Proofs.checkSpecDisjoint_iff spec priv

/-- The executable `checkMountFlags` predicate requires `rdonly`, `nosuid`,
    `nodev`, and `noexec` for RO binds, and `!rdonly`, `nosuid`, `nodev` for RW. -/
theorem checkMountFlags_iff (readOnly : Bool) (f : MountFlags) :
    checkMountFlags readOnly f = true ↔
      (if readOnly then
        f.rdonly = true ∧ f.nosuid = true ∧ f.nodev = true ∧ f.noexec = true
       else
        f.rdonly = false ∧ f.nosuid = true ∧ f.nodev = true) :=
  Proofs.checkMountFlags_iff readOnly f

/-- The executable `checkMountSnapshotPaths` predicate matches per-mount
    containment under `jroot`, `rdonly` on RO mounts, and disjointness. -/
theorem checkMountSnapshotPaths_iff {Seg : Type} [DecidableEq Seg]
    (jroot : Path Seg) (recs : List (MountRecord Seg)) (priv : List (Path Seg)) :
    checkMountSnapshotPaths jroot recs priv = true ↔
      ∀ mr ∈ recs, ∃ rel,
        stripPfx jroot mr.mountPoint = some rel
          ∧ rel ≠ []
          ∧ (mr.readOnly = true → mr.flags.rdonly = true)
          ∧ (∀ q ∈ priv, pathsOverlap rel q = false) :=
  Proofs.checkMountSnapshotPaths_iff jroot recs priv

/-- The executable `checkMountSnapshot` predicate adds full target mount flags
    to `checkMountSnapshotPaths`. -/
theorem checkMountSnapshot_iff {Seg : Type} [DecidableEq Seg]
    (jroot : Path Seg) (recs : List (MountRecord Seg)) (priv : List (Path Seg)) :
    checkMountSnapshot jroot recs priv = true ↔
      checkMountSnapshotPaths jroot recs priv = true
        ∧ ∀ mr ∈ recs, checkMountFlags mr.readOnly mr.flags = true :=
  Proofs.checkMountSnapshot_iff jroot recs priv

/-! ## 3. POSIX DAC and shared-inode isolation -/

/-- Decoding a packed 12-bit POSIX mode recovers the exact `PermBits`. -/
theorem permBits_ofNat_toNat (p : PermBits) :
    PermBits.ofNat p.toNat = p :=
  Proofs.permBits_ofNat_toNat p

/-- `grantRO` leaves every non-symlink inode readable (and searchable for
    directories) by any jailed `(uidA, jailGid)`, never writable or `chmod`-able
    by it, and clears setuid and setgid. -/
theorem grantRO_safe (r : IdRange) (jailGid uidA : Nat) (ino : Inode)
    (hu : inRange r uidA = true) (hns : ino.kind ≠ .symlink) :
    let out := grantRO r jailGid ino
    inRange r out.uid = false
      ∧ out.mode.suid = false
      ∧ out.mode.sgid = false
      ∧ canWrite uidA jailGid out = false
      ∧ canChmod uidA out = false
      ∧ canRead uidA jailGid out = true
      ∧ canAccessRO uidA jailGid out = true :=
  Proofs.grantRO_safe r jailGid uidA ino hu hns

/-- `grantRO` is idempotent. -/
theorem grantRO_idempotent (r : IdRange) (jailGid : Nat) (ino : Inode) :
    grantRO r jailGid (grantRO r jailGid ino) = grantRO r jailGid ino :=
  Proofs.grantRO_idempotent r jailGid ino

/-- `grantRW` denies write and `chmod` to every jailed UID on any shared
    (`nlink > 1`) non-directory inode while preserving read access. -/
theorem grantRW_shared_no_write (r : IdRange) (jailGid uidA uidOwner : Nat) (ino : Inode)
    (hu : inRange r uidA = true)
    (hns : ino.kind ≠ .symlink) (hnd : ino.kind ≠ .dir) (hnl : ino.nlink > 1) :
    let out := grantRW r jailGid uidOwner ino
    out.mode.suid = false
      ∧ out.mode.sgid = false
      ∧ canWrite uidA jailGid out = false
      ∧ canChmod uidA out = false
      ∧ canAccessRO uidA jailGid out = true :=
  Proofs.grantRW_shared_no_write r jailGid uidA uidOwner ino hu hns hnd hnl

/-- `grantRW` for `uidB` denies write and `chmod` to every distinct jailed
    `uidA ≠ uidB` and clears setuid and setgid. -/
theorem grantRW_other_actor_no_write (r : IdRange) (jailGid uidA uidB : Nat) (ino : Inode)
    (huA : inRange r uidA = true) (hne : uidA ≠ uidB) (hns : ino.kind ≠ .symlink) :
    let out := grantRW r jailGid uidB ino
    canWrite uidA jailGid out = false
      ∧ canChmod uidA out = false
      ∧ out.mode.suid = false
      ∧ out.mode.sgid = false :=
  Proofs.grantRW_other_actor_no_write r jailGid uidA uidB ino huA hne hns

/-- `grantRW` preserves `uidA`'s owner read and write bits on exclusive
    (`nlink ≤ 1`) files and directories while clearing setuid and setgid. -/
theorem grantRW_exclusive_owner_access (r : IdRange) (jailGid uidA : Nat) (ino : Inode)
    (huA : inRange r uidA = true) (hns : ino.kind ≠ .symlink)
    (hexcl : ino.kind = .dir ∨ ino.nlink ≤ 1) :
    let out := grantRW r jailGid uidA ino
    out.uid = uidA
      ∧ out.gid = jailGid
      ∧ out.mode.suid = false
      ∧ out.mode.sgid = false
      ∧ canWrite uidA jailGid out = ino.mode.uw
      ∧ canRead uidA jailGid out = ino.mode.ur :=
  Proofs.grantRW_exclusive_owner_access r jailGid uidA ino huA hns hexcl

/-- `reclaimInode` makes non-symlink inodes readable by UID 0 without
    `CAP_DAC_OVERRIDE`, clears setuid and setgid, and denies write and `chmod`
    to every jailed UID. -/
theorem reclaimInode_safe (r : IdRange) (uidA procGid : Nat) (ino : Inode)
    (huA : inRange r uidA = true) (hns : ino.kind ≠ .symlink) :
    let out := reclaimInode ino
    out.uid = 0
      ∧ out.mode.suid = false
      ∧ out.mode.sgid = false
      ∧ canReadNoCap 0 0 out = true
      ∧ (ino.kind = .dir → canExecNoCap 0 0 out = true)
      ∧ canWrite uidA procGid out = false
      ∧ canChmod uidA out = false :=
  Proofs.reclaimInode_safe r uidA procGid ino huA hns

/-- The executable `checkROInode` predicate matches the RO DAC contract. -/
theorem checkROInode_iff (r : IdRange) (jailGid actorUid : Nat) (ino : Inode) :
    checkROInode r jailGid actorUid ino = true ↔
      inRange r actorUid = true
        ∧ (ino.kind ≠ .symlink →
          inRange r ino.uid = false
            ∧ ino.mode.suid = false
            ∧ ino.mode.sgid = false
            ∧ ino.mode.ow = false
            ∧ canAccessRO actorUid jailGid ino = true
            ∧ canWrite actorUid jailGid ino = false
            ∧ canChmod actorUid ino = false) :=
  Proofs.checkROInode_iff r jailGid actorUid ino

/-- The executable `checkRWInode` predicate matches the RW DAC contract. -/
theorem checkRWInode_iff (r : IdRange) (jailGid actorUid : Nat) (ino : Inode) :
    checkRWInode r jailGid actorUid ino = true ↔
      inRange r actorUid = true
        ∧ (ino.kind ≠ .symlink →
          if ino.kind ≠ .dir ∧ ino.nlink > 1 then
            checkROInode r jailGid actorUid ino = true
          else
            ino.uid = actorUid
              ∧ ino.gid = jailGid
              ∧ ino.mode.suid = false
              ∧ ino.mode.sgid = false
              ∧ ino.mode.gw = false
              ∧ ino.mode.ow = false) :=
  Proofs.checkRWInode_iff r jailGid actorUid ino

/-- Every output of `grantRO` satisfies `checkROInode`. -/
theorem grantRO_passes_check (r : IdRange) (jailGid uidA : Nat) (ino : Inode)
    (hu : inRange r uidA = true) :
    checkROInode r jailGid uidA (grantRO r jailGid ino) = true :=
  Proofs.grantRO_passes_check r jailGid uidA ino hu

/-- Every output of `grantRW` satisfies `checkRWInode`. -/
theorem grantRW_passes_check (r : IdRange) (jailGid uidA : Nat) (ino : Inode)
    (hu : inRange r uidA = true) :
    checkRWInode r jailGid uidA (grantRW r jailGid uidA ino) = true :=
  Proofs.grantRW_passes_check r jailGid uidA ino hu

/-! ## 4. `jailer` invocation contract -/

/-- `stripIdFlags` removes every `--id` and `--id=` flag. -/
theorem stripIdFlags_no_id (args : List String) :
    hasIdFlag (stripIdFlags args) = false :=
  Proofs.stripIdFlags_no_id args

/-- The executable `validJailerCmd` predicate matches its conjuncts. -/
theorem validJailerCmd_iff (r : IdRange) (expectedGid : Nat) (cmd : JailerCmd) :
    validJailerCmd r expectedGid cmd = true ↔
      isValidActorId cmd.actorId = true
        ∧ isPlainValue cmd.execFile = true
        ∧ isPlainValue cmd.chrootBase = true
        ∧ isPlainValue cmd.netns = true
        ∧ inRange r cmd.uid = true
        ∧ 0 < expectedGid
        ∧ cmd.gid = expectedGid
        ∧ cmd.newPidNs = true
        ∧ hasNoSeccomp cmd.fcArgs = false
        ∧ isScrubbedEnv cmd.env = true :=
  Proofs.validJailerCmd_iff r expectedGid cmd

/-- Every valid `JailerCmd` renders an argument list with a positive UID and
    GID, exactly one `--id`, `--new-pid-ns`, no `--no-seccomp` or
    `--seccomp-filter` override, and a scrubbed environment. -/
theorem buildJailerArgs_valid (r : IdRange) (expectedGid : Nat) (cmd : JailerCmd)
    (h : validJailerCmd r expectedGid cmd = true) :
    let argv := buildJailerArgs cmd
    0 < cmd.uid
      ∧ 0 < cmd.gid
      ∧ checkJailerArgv r expectedGid cmd.uid cmd.gid argv cmd.env = true
      ∧ countIdFlags argv = 1
      ∧ "--new-pid-ns" ∈ argv
      ∧ "--no-seccomp" ∉ argv
      ∧ hasNoSeccomp argv = false
      ∧ isScrubbedEnv cmd.env = true :=
  Proofs.buildJailerArgs_valid r expectedGid cmd h

/-- A valid pair of `JailerCmd` values has distinct actor IDs, distinct positive
    UIDs, distinct `--netns` paths, `--new-pid-ns`, and scrubbed environments. -/
theorem validJailerPair_isolated (r : IdRange) (expectedGid : Nat) (a b : JailerCmd)
    (h : validJailerPair r expectedGid a b = true) :
    a.actorId ≠ b.actorId
      ∧ a.uid ≠ b.uid
      ∧ a.netns ≠ b.netns
      ∧ 0 < a.uid ∧ 0 < b.uid
      ∧ a.newPidNs = true ∧ b.newPidNs = true
      ∧ isScrubbedEnv a.env = true ∧ isScrubbedEnv b.env = true :=
  Proofs.validJailerPair_isolated r expectedGid a b h

/-! ## 5. Confused-deputy pinned-FD protocol -/

/-- Across any interleaving of adversary mutations and pinned-FD worker steps,
    every read, copy, move, chown, and unmount touches only an inode in that
    actor's `actorRW` zone, and the worker never blocks on a FIFO. Assumes
    single-component lookup, no cross-zone hardlinks, and a caller-pinned
    `actorCkpt a` destination for `renameAtPinned` (which does not sever sibling
    hardlinks in `actorRW a`). -/
theorem pinnedFd_safe {Id : Type} [DecidableEq Id]
    (s : FdState Id) (hinv : FdInv s) (trace : List (FdAction Id)) :
    let s' := runFd s trace
    FdInv s'
      ∧ (∀ eff ∈ s'.effects, effectSafe s' eff)
      ∧ (∀ a ino, WorkerEffect.blocked a ino ∉ s'.effects) :=
  Proofs.pinnedFd_safe s hinv trace

/-- Actions performed by or for actor `a` leave every inode outside
    `actorRW a` unchanged. -/
theorem pinnedFd_preserves_outside_inodes {Id : Type} [DecidableEq Id]
    (s : FdState Id) (hinv : FdInv s) (a : Id) (trace : List (FdAction Id))
    (hact : ∀ act ∈ trace, actionActor act = a)
    (ino : Nat) (fi : FsInode Id)
    (hget : alistGet s.inodes ino = some fi)
    (hout : fi.zone ≠ .actorRW a) :
    alistGet (runFd s trace).inodes ino = some fi :=
  Proofs.pinnedFd_preserves_outside_inodes s hinv a trace hact ino fi hget hout

/-! ## 6. Non-vacuity witnesses -/

/-- Witness covering claim, spawn, blocked release, failed primary kill,
    successful fallback kill, reuse, stale release, crash, and recovery. -/
theorem witness_alloc_lifecycle_and_recovery :
    let r : IdRange := { base := 100, span := 10 }
    ∃ (trace : List (AllocAction Nat)) (sLive sAfter sOrph sRec : AllocState Nat),
      runAlloc r (initAlloc Nat) trace = .ok sLive
        ∧ (1, 101) ∈ sLive.liveProcs
        ∧ (stepAlloc r sLive (.release 1 101)).isOk = false
        ∧ runAlloc r sLive
            [.primaryKill 1 false, .fallbackKill 1 true, .release 1 101,
             .claim 2 101, .setLimit 2 101 4096, .release 1 101] = .ok sAfter
        ∧ alistGet sAfter.idOwners 101 = some 2
        ∧ alistGet sAfter.limits 101 = some 4096
        ∧ stepAlloc r sAfter (.crashMidClaim 3 102) = .ok sOrph
        ∧ orphanIds sOrph ≠ []
        ∧ stepAlloc r sOrph .recover = .ok sRec
        ∧ orphanIds sRec = []
        ∧ alistGet sRec.idOwners 101 = some 2
        ∧ alistGet sRec.limits 101 = some 4096 :=
  Proofs.witness_alloc_lifecycle_and_recovery

/-- Witness covering a valid node layout, disjoint actor spec, file-only `.erofs`
    bind, `dedupePaths`, and mount-flag acceptance and rejection. -/
theorem witness_mount_disjoint_and_dedupe :
    let L : NodeLayout Nat :=
      { vmBase := [1], actorsBase := [2], snapshotsBase := [3], sharedBase := [4], erofsBase := [5] }
    let specA := buildJailSpec [1, 10] [2, 10, 1] (some [3, 10, 2])
      [2, 10, 3] [2, 10, 4] (some [3, 10, 5])
      [ { path := [2, 10, 1, 9], isErofs := false }
      , { path := [4, 7, 8], isErofs := false }
      , { path := [5, 10], isErofs := true } ]
    ValidLayout L
      ∧ checkSpecDisjoint specA (actorPrivateRoots L 20 ++ [[5, 20]]) = true
      ∧ [5, 10] ∈ specA.ro
      ∧ [5] ∉ specA.ro
      ∧ [4, 7] ∈ specA.ro
      ∧ dedupePaths ([[2, 10, 1], [2, 10], [2, 11], [2, 10]] : List (Path Nat)) = [[2, 10], [2, 11]]
      ∧ checkMountFlags true { rdonly := true, nosuid := true, nodev := true, noexec := true } = true
      ∧ checkMountFlags true { rdonly := true, nosuid := true, nodev := true, noexec := false } = false
      ∧ checkMountFlags false { rdonly := false, nosuid := true, nodev := true, noexec := false } = true
      ∧ checkMountFlags false { rdonly := false, nosuid := false, nodev := true, noexec := false } = false :=
  Proofs.witness_mount_disjoint_and_dedupe

/-- Witness covering shared and exclusive `grantRW` outcomes. -/
theorem witness_dac_shared_and_exclusive :
    let r : IdRange := { base := 100, span := 10 }
    let shared : Inode :=
      { kind := .reg, uid := 101, gid := 99
      , mode := { suid := true, sgid := true, sticky := false
                , ur := false, uw := true, ux := true
                , gr := false, gw := true, gx := false
                , or_ := true, ow := true, ox := false }
      , nlink := 2 }
    let excl : Inode :=
      { kind := .reg, uid := 0, gid := 0
      , mode := { suid := false, sgid := false, sticky := false
                , ur := true, uw := true, ux := false
                , gr := false, gw := false, gx := false
                , or_ := false, ow := false, ox := false }
      , nlink := 1 }
    canWrite 101 99 shared = true
      ∧ canWrite 101 99 (grantRW r 99 101 shared) = false
      ∧ canWrite 102 99 (grantRW r 99 101 shared) = false
      ∧ canRead 101 99 (grantRW r 99 101 shared) = true
      ∧ canWrite 101 99 (grantRW r 99 101 excl) = true
      ∧ canWrite 102 99 (grantRW r 99 101 excl) = false :=
  Proofs.witness_dac_shared_and_exclusive

/-- Witness covering a valid `JailerCmd` pair and rejection of missing
    `--new-pid-ns`, `--no-seccomp`, and unscrubbed environment entries. -/
theorem witness_jailer_pair :
    let r : IdRange := { base := 100, span := 10 }
    let ca : JailerCmd :=
      { actorId := "a", execFile := "/fc", uid := 101, gid := 99
      , chrootBase := "/j", netns := "/ns/a", newPidNs := true
      , fcArgs := ["--id", "a", "--id=a", "--level", "Warning"], env := ["PATH=/bin"] }
    let cb : JailerCmd :=
      { actorId := "b", execFile := "/fc", uid := 102, gid := 99
      , chrootBase := "/j", netns := "/ns/b", newPidNs := true
      , fcArgs := ["--level", "Warning"], env := [] }
    validJailerPair r 99 ca cb = true
      ∧ checkJailerArgv r 99 101 99 (buildJailerArgs ca) ca.env = true
      ∧ validJailerCmd r 99 { ca with newPidNs := false } = false
      ∧ validJailerCmd r 99 { ca with fcArgs := ["--no-seccomp"] } = false
      ∧ validJailerCmd r 99 { ca with env := ["SECRET=1"] } = false :=
  Proofs.witness_jailer_pair

/-- Witness showing all five pinned-FD worker effects succeed inside actor 1's
    `actorRW` zone while symlink replacement and FIFO entries are rejected and
    actor 2's inode stays unchanged. -/
theorem witness_pinnedFd_adversary :
    let s0 : FdState Nat :=
      { inodes :=
          [ (1, { kind := .dir, zone := .actorRW 1, ownerUid := 101, isMount := false })
          , (2, { kind := .reg, zone := .actorRW 1, ownerUid := 101, isMount := false })
          , (3, { kind := .fifo, zone := .actorRW 1, ownerUid := 101, isMount := false })
          , (4, { kind := .dir, zone := .actorRW 1, ownerUid := 101, isMount := true })
          , (5, { kind := .dir, zone := .actorCkpt 1, ownerUid := 0, isMount := false })
          , (9, { kind := .reg, zone := .actorRW 2, ownerUid := 102, isMount := true }) ]
      , entries :=
          [ ((1, 10), .direct 2)
          , ((1, 11), .direct 3)
          , ((1, 12), .direct 4) ]
      , openFds :=
          [ (0, { ino := 1, actor := 1, verifiedReg := false, isDir := true }) ]
      , effects := [] }
    let trace : List (FdAction Nat) :=
      [ .openBeneathNoFollowNonBlock 1 0 10 1
      , .advMutate 1 1 10 (some (.symlink 9))
      , .fstatRegular 1 1
      , .readPinned 1 1
      , .copyPinned 1 1
      , .fchownPinned 1 1 0
      , .openBeneathNoFollowNonBlock 1 0 11 2
      , .fstatRegular 1 2
      , .readPinned 1 2
      , .advMutate 1 1 13 (some (.direct 2))
      , .renameAtPinned 1 0 13 5 20
      , .unmountNoFollow 1 0 12 ]
    let s1 := runFd s0 trace
    FdInv s0
      ∧ (stepFd s1 (.openBeneathNoFollowNonBlock 1 0 10 3)).2 = .rejected
      ∧ (stepFd s1 (.unmountNoFollow 1 0 10)).2 = .rejected
      ∧ (stepFd s1 (.fstatRegular 1 2)).2 = .rejected
      ∧ WorkerEffect.read 1 2 ∈ s1.effects
      ∧ WorkerEffect.copy 1 2 ∈ s1.effects
      ∧ WorkerEffect.chown 1 2 ∈ s1.effects
      ∧ WorkerEffect.move 1 2 ∈ s1.effects
      ∧ WorkerEffect.unmount 1 4 ∈ s1.effects
      ∧ alistGet s1.inodes 9 = some { kind := .reg, zone := .actorRW 2, ownerUid := 102, isMount := true } :=
  Proofs.witness_pinnedFd_adversary

end SubstrateFormal.Jail.Spec
