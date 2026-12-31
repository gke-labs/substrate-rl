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
# Target jail isolation and exclusive ID-allocation model

Target post-VMM-escape jail containment and exclusive ID-allocation contract
(assuming a working Linux kernel and jailer). Proofs apply to this model;
conformance tests verify the specific production paths and inputs they exercise.

Covers five components:
1. A reusable exclusive ID allocator with kill-before-release and crash recovery
   (shared by jail UIDs and project-quota IDs).
2. Normalized mount-table path disjointness, `dedupePaths`, and mount flags.
3. POSIX DAC and shared-inode isolation for `grantRO`, `grantRW`, and `reclaim`.
4. The `jailer` invocation contract (UID range, `--netns`, `--new-pid-ns`,
   seccomp, scrubbed environment, and single `--id`).
5. A pinned-FD protocol for a privileged worker acting on an actor's writable
   directory under an active adversary.
-/

namespace SubstrateFormal.Jail

/-! ## Shared association-list helpers -/

def alistGet {K V : Type} [DecidableEq K] (xs : List (K × V)) (k : K) : Option V :=
  match xs with
  | [] => none
  | (k', v) :: rest => if k' = k then some v else alistGet rest k

def alistDel {K V : Type} [DecidableEq K] (xs : List (K × V)) (k : K) : List (K × V) :=
  xs.filter (fun p => decide (p.1 ≠ k))

def alistPut {K V : Type} [DecidableEq K] (xs : List (K × V)) (k : K) (v : V) : List (K × V) :=
  (k, v) :: alistDel xs k

def nodupB {A : Type} [DecidableEq A] : List A → Bool
  | [] => true
  | x :: xs => !xs.any (fun y => decide (y = x)) && nodupB xs

/-! ## 1. Reusable exclusive ID allocator with kill-before-release -/

/-- Half-open positive ID range `[base, base + span)`. -/
structure IdRange where
  base : Nat
  span : Nat
  deriving DecidableEq, Repr

/-- Node-local jail UID range (`1 << 30`, `1 << 20`). -/
def jailUIDRangeCfg : IdRange := { base := 1073741824, span := 1048576 }

/-- Shared group ID for jailed Firecracker VMMs. -/
def jailGID : Nat := 990000

/-- Node-local project-quota ID range (`100000`, `1 << 20`). -/
def projIDRangeCfg : IdRange := { base := 100000, span := 1048576 }

/-- Default jailer base directory. -/
def jailBaseDir : String := "/var/lib/ate/jailer"

/-- Per-actor snapshot staging directory name. -/
def snapshotStageDirName : String := "fc-snapshot-stage"

def inRange (r : IdRange) (u : Nat) : Bool :=
  decide (0 < r.base ∧ r.base ≤ u ∧ u < r.base + r.span)

/-- Two-table allocator state (ID-to-owner and owner-to-ID) plus per-ID quota
    limits and the set of surviving `(actor, id)` processes. -/
structure AllocState (Id : Type) where
  idOwners : List (Nat × Id)
  actorIds : List (Id × Nat)
  limits : List (Nat × Nat)
  liveProcs : List (Id × Nat)
  deriving DecidableEq, Repr

def initAlloc (Id : Type) : AllocState Id :=
  { idOwners := [], actorIds := [], limits := [], liveProcs := [] }

def processGone {Id : Type} [DecidableEq Id] (s : AllocState Id) (a : Id) : Bool :=
  s.liveProcs.all (fun p => decide (p.1 ≠ a))

def idProcessGone {Id : Type} (s : AllocState Id) (u : Nat) : Bool :=
  s.liveProcs.all (fun p => decide (p.2 ≠ u))

/-- An actor holds `u` if either table names `(a, u)` or a surviving process of
    `a` runs with `u`. -/
def holdsId {Id : Type} [DecidableEq Id] (s : AllocState Id) (a : Id) (u : Nat) : Prop :=
  alistGet s.idOwners u = some a
    ∨ alistGet s.actorIds a = some u
    ∨ (a, u) ∈ s.liveProcs

/-- ID claims left on disk without a matching owner-to-ID record. -/
def orphanIds {Id : Type} [DecidableEq Id] (s : AllocState Id) : List (Nat × Id) :=
  s.idOwners.filter (fun p => decide (alistGet s.actorIds p.2 ≠ some p.1))

/-- Allocator and lifecycle transitions serialized under a node-local lock. -/
inductive AllocAction (Id : Type) where
  | claim (actor : Id) (u : Nat)
  | spawn (actor : Id) (u : Nat)
  | setLimit (actor : Id) (u : Nat) (limit : Nat)
  | primaryKill (actor : Id) (ok : Bool)
  | fallbackKill (actor : Id) (ok : Bool)
  | release (actor : Id) (u : Nat)
  | crashMidClaim (actor : Id) (u : Nat)
  | crashMidRelease (actor : Id) (u : Nat)
  | recover
  deriving DecidableEq, Repr

def clearActorProcs {Id : Type} [DecidableEq Id] (s : AllocState Id) (a : Id) : AllocState Id :=
  { s with liveProcs := s.liveProcs.filter (fun p => decide (p.1 ≠ a)) }

def recoverAlloc {Id : Type} [DecidableEq Id] (s : AllocState Id) : AllocState Id :=
  let keptActors := s.actorIds.filter (fun p => decide (alistGet s.idOwners p.2 = some p.1))
  let keptIds := s.idOwners.filter (fun p =>
    decide (alistGet keptActors p.2 = some p.1) || !idProcessGone s p.1)
  let keptLimits := s.limits.filter (fun p => decide ((alistGet keptIds p.1).isSome))
  { idOwners := keptIds
  , actorIds := keptActors
  , limits := keptLimits
  , liveProcs := s.liveProcs }

def stepAlloc {Id : Type} [DecidableEq Id]
    (r : IdRange) (s : AllocState Id) (act : AllocAction Id) : Except String (AllocState Id) :=
  match act with
  | .claim a u =>
      if !inRange r u then
        .error "id out of range"
      else
        match alistGet s.actorIds a with
        | some u0 =>
            if u0 = u && decide (alistGet s.idOwners u0 = some a) then
              .ok s
            else
              .error "actor already holds a different or unverified id"
        | none =>
            match alistGet s.idOwners u with
            | some _ => .error "id already claimed"
            | none =>
                .ok { s with
                  idOwners := alistPut s.idOwners u a
                  actorIds := alistPut s.actorIds a u }
  | .spawn a u =>
      if decide (alistGet s.idOwners u = some a ∧ alistGet s.actorIds a = some u) then
        if s.liveProcs.any (fun p => decide (p = (a, u))) then
          .ok s
        else
          .ok { s with liveProcs := (a, u) :: s.liveProcs }
      else
        .error "spawn requires active verified claim"
  | .setLimit a u lim =>
      if decide (alistGet s.idOwners u = some a ∧ alistGet s.actorIds a = some u) then
        .ok { s with limits := alistPut s.limits u lim }
      else
        .error "setLimit requires active verified claim"
  | .primaryKill a ok =>
      if ok then .ok (clearActorProcs s a) else .ok s
  | .fallbackKill a ok =>
      if ok then .ok (clearActorProcs s a) else .ok s
  | .release a u =>
      if alistGet s.idOwners u = some a then
        if processGone s a then
          let nextActors :=
            if alistGet s.actorIds a = some u then alistDel s.actorIds a else s.actorIds
          .ok { s with
            actorIds := nextActors
            limits := alistDel s.limits u
            idOwners := alistDel s.idOwners u }
        else
          .error "cannot release id while actor process may be alive"
      else
        -- Stale or concurrent release for an ID no longer held by `a` is a no-op.
        .ok s
  | .crashMidClaim a u =>
      if !inRange r u then
        .error "id out of range"
      else if decide (alistGet s.idOwners u = none ∧ alistGet s.actorIds a = none) then
        .ok { s with idOwners := alistPut s.idOwners u a }
      else
        .error "crashMidClaim requires free id and unclaimed actor"
  | .crashMidRelease a u =>
      if decide (alistGet s.idOwners u = some a ∧ alistGet s.actorIds a = some u) then
        if processGone s a then
          .ok { s with actorIds := alistDel s.actorIds a }
        else
          .error "cannot begin release while actor process may be alive"
      else
        .error "crashMidRelease requires active verified claim"
  | .recover =>
      .ok (recoverAlloc s)

def runAlloc {Id : Type} [DecidableEq Id]
    (r : IdRange) (s : AllocState Id) (acts : List (AllocAction Id)) : Except String (AllocState Id) :=
  match acts with
  | [] => .ok s
  | act :: rest =>
      match stepAlloc r s act with
      | .ok s' => runAlloc r s' rest
      | .error e => .error e

/-- Ordered teardown: primary kill, fallback kill only on primary failure, then
    release guarded by `processGone`. -/
def teardownSteps {Id : Type} (a : Id) (u : Nat) (primaryOk fallbackOk : Bool) : List (AllocAction Id) :=
  if primaryOk then
    [.primaryKill a true, .release a u]
  else
    [.primaryKill a false, .fallbackKill a fallbackOk, .release a u]

/-- Inductive allocator invariant. -/
def AllocInv {Id : Type} [DecidableEq Id] (r : IdRange) (s : AllocState Id) : Prop :=
  (s.idOwners.map Prod.fst).Nodup
    ∧ (s.actorIds.map Prod.fst).Nodup
    ∧ (∀ p ∈ s.idOwners, inRange r p.1 = true)
    ∧ (∀ p ∈ s.actorIds, alistGet s.idOwners p.2 = some p.1)
    ∧ (∀ p ∈ s.liveProcs,
        alistGet s.idOwners p.2 = some p.1 ∧ alistGet s.actorIds p.1 = some p.2)

/-- Executable checker for `AllocInv`. -/
def checkAllocInv {Id : Type} [DecidableEq Id] (r : IdRange) (s : AllocState Id) : Bool :=
  nodupB (s.idOwners.map Prod.fst)
    && nodupB (s.actorIds.map Prod.fst)
    && s.idOwners.all (fun p => inRange r p.1)
    && s.actorIds.all (fun p => decide (alistGet s.idOwners p.2 = some p.1))
    && s.liveProcs.all (fun p =>
        decide (alistGet s.idOwners p.2 = some p.1 ∧ alistGet s.actorIds p.1 = some p.2))

/-! ## 2. Mount-table and path disjointness -/

/-- A normalized absolute path represented as its list of path segments.
    `[]` represents `/`. -/
abbrev Path (Seg : Type) := List Seg

def isPfx {Seg : Type} [DecidableEq Seg] : Path Seg → Path Seg → Bool
  | [], _ => true
  | _ :: _, [] => false
  | x :: xs, y :: ys => decide (x = y) && isPfx xs ys

/-- Two paths overlap if either equals or is an ancestor of the other. -/
def pathsOverlap {Seg : Type} [DecidableEq Seg] (p q : Path Seg) : Bool :=
  isPfx p q || isPfx q p

def dedupeStep {Seg : Type} [DecidableEq Seg] (acc : List (Path Seg)) (p : Path Seg) : List (Path Seg) :=
  if acc.any (fun q => isPfx q p) then
    acc
  else
    acc.filter (fun q => !isPfx p q) ++ [p]

/-- Drops repeated paths and any path already covered by an ancestor in `ps`. -/
def dedupePaths {Seg : Type} [DecidableEq Seg] (ps : List (Path Seg)) : List (Path Seg) :=
  ps.foldl dedupeStep []

/-- Normalize raw segments of an absolute path (dropping empty and `.`, popping on `..`). -/
def cleanSegsStep (acc : List String) (seg : String) : List String :=
  if seg == "" || seg == "." then acc
  else if seg == ".." then acc.dropLast
  else acc ++ [seg]

def parseAbsPath (s : String) : Option (Path String) :=
  if s.startsWith "/" then
    some ((s.splitOn "/").foldl cleanSegsStep [])
  else
    none

def renderAbsPath (p : Path String) : String :=
  "/" ++ String.intercalate "/" p

def insertStr (x : String) : List String → List String
  | [] => [x]
  | y :: ys => if x ≤ y then x :: y :: ys else y :: insertStr x ys

def sortStrs : List String → List String
  | [] => []
  | x :: xs => insertStr x (sortStrs xs)

/-- Clean, sort, and deduplicate absolute path strings, dropping empty entries. -/
def dedupeAbsPathStrings (raw : List String) : Option (List String) :=
  let nonEmpty := raw.filter (fun s => !s.isEmpty)
  match nonEmpty.mapM parseAbsPath with
  | none => none
  | some parsed =>
      let deduped := dedupePaths parsed
      some (sortStrs (deduped.map renderAbsPath))

/-- Normalize raw segments of a relative path, preserving leading `..`. -/
def cleanRelSegsStep (acc : List String) (seg : String) : List String :=
  if seg == "" || seg == "." then acc
  else if seg == ".." then
    match acc.getLast? with
    | none => [".."]
    | some last => if last == ".." then acc ++ [".."] else acc.dropLast
  else acc ++ [seg]

/-- Target `snapshotStageDir` on normalized absolute and relative paths. -/
def snapshotStagePath (actorRootDir checkpointDir : String) : String :=
  let fromCkpt : Option String :=
    if checkpointDir.isEmpty then none
    else
      match parseAbsPath checkpointDir with
      | some segs =>
          let parent := segs.dropLast
          if parent.isEmpty then none
          else some (renderAbsPath (parent ++ [snapshotStageDirName]))
      | none =>
          -- Relative checkpoint paths with a non-trivial parent.
          let segs := (checkpointDir.splitOn "/").foldl cleanRelSegsStep []
          let parent := segs.dropLast
          if parent.isEmpty then none
          else some (String.intercalate "/" (parent ++ [snapshotStageDirName]))
  match fromCkpt with
  | some p => p
  | none =>
      if actorRootDir.isEmpty then ""
      else
        match parseAbsPath actorRootDir with
        | some segs => renderAbsPath (segs ++ [snapshotStageDirName])
        | none =>
            let segs := (actorRootDir.splitOn "/").foldl cleanRelSegsStep []
            String.intercalate "/" (segs ++ [snapshotStageDirName])

structure DriveInput (Seg : Type) where
  path : Path Seg
  isErofs : Bool
  deriving DecidableEq, Repr

/-- Flat `.erofs` drives bind the single file; other drives bind their
    non-root parent directory. -/
def driveBindTarget {Seg : Type} (d : DriveInput Seg) : Option (Path Seg) :=
  if d.path.isEmpty then
    none
  else if d.isErofs then
    some d.path
  else
    let parent := d.path.dropLast
    if parent.isEmpty then none else some parent

structure JailSpec (Seg : Type) where
  rw : List (Path Seg)
  ro : List (Path Seg)
  snapshotStage : Option (Path Seg)
  deriving DecidableEq, Repr

def nonRootOpt {Seg : Type} : Option (Path Seg) → List (Path Seg)
  | some p => if p.isEmpty then [] else [p]
  | none => []

def nonRootPath {Seg : Type} (p : Path Seg) : List (Path Seg) :=
  if p.isEmpty then [] else [p]

def buildJailSpec {Seg : Type} [DecidableEq Seg]
    (vmDir upperDir : Path Seg)
    (stageDir : Option (Path Seg))
    (kernel image : Path Seg)
    (restoreDir : Option (Path Seg))
    (drives : List (DriveInput Seg)) : JailSpec Seg :=
  let stage := match stageDir with
    | some p => if p.isEmpty then none else some p
    | none => none
  let rw := nonRootPath vmDir ++ nonRootPath upperDir ++ nonRootOpt stage
  let driveRO := drives.filterMap (fun d =>
    if rw.any (fun r => isPfx r d.path) then none
    else driveBindTarget d)
  let ro := nonRootPath kernel ++ nonRootPath image ++ nonRootOpt restoreDir ++ driveRO
  { rw := rw, ro := ro, snapshotStage := stage }

/-- Node directory layout separating per-actor roots from shared image roots. -/
structure NodeLayout (Seg : Type) where
  vmBase : Path Seg
  actorsBase : Path Seg
  snapshotsBase : Path Seg
  sharedBase : Path Seg
  erofsBase : Path Seg
  deriving DecidableEq, Repr

def layoutBases {Seg : Type} (L : NodeLayout Seg) : List (Path Seg) :=
  [L.vmBase, L.actorsBase, L.snapshotsBase, L.sharedBase, L.erofsBase]

def ValidLayout {Seg : Type} [DecidableEq Seg] (L : NodeLayout Seg) : Prop :=
  (∀ b ∈ layoutBases L, b ≠ [])
    ∧ (layoutBases L).Pairwise (fun p q => pathsOverlap p q = false)

def actorPrivateRoots {Seg : Type} (L : NodeLayout Seg) (a : Seg) : List (Path Seg) :=
  [L.vmBase ++ [a], L.actorsBase ++ [a], L.snapshotsBase ++ [a]]

/-- A path is scoped to actor `a` or the shared non-actor image root. -/
def isActorOrSharedPath {Seg : Type} [DecidableEq Seg]
    (L : NodeLayout Seg) (a : Seg) (p : Path Seg) : Prop :=
  isPfx (L.actorsBase ++ [a]) p = true ∨ isPfx L.sharedBase p = true

/-- A drive is scoped to actor `a`'s writable root, a per-image subdirectory of
    `sharedBase`, or a single `.erofs` file directly under `erofsBase`. -/
def ValidActorDrive {Seg : Type} [DecidableEq Seg]
    (L : NodeLayout Seg) (a : Seg) (d : DriveInput Seg) : Prop :=
  (isPfx (L.actorsBase ++ [a]) d.path = true ∧ d.path.length ≥ (L.actorsBase ++ [a]).length + 1)
    ∨ (d.isErofs = true ∧ ∃ file, d.path = L.erofsBase ++ [file])
    ∨ (d.isErofs = false ∧ ∃ key file, d.path = L.sharedBase ++ [key, file])

/-- Executable check that no path in `mounts` overlaps any path in `priv`. -/
def checkPathsDisjoint {Seg : Type} [DecidableEq Seg]
    (mounts priv : List (Path Seg)) : Bool :=
  mounts.all (fun m => priv.all (fun q => !pathsOverlap m q))

/-- Executable check that a `JailSpec` keeps `rw`, `ro`, and `snapshotStage`
    disjoint from `priv` and contains no root (`/`) bind. -/
def checkSpecDisjoint {Seg : Type} [DecidableEq Seg]
    (spec : JailSpec Seg) (priv : List (Path Seg)) : Bool :=
  let all := spec.rw ++ spec.ro ++ spec.snapshotStage.toList
  all.all (fun m => !m.isEmpty)
    && checkPathsDisjoint all priv

/-- VFS bind-mount flags. -/
structure MountFlags where
  rdonly : Bool
  nosuid : Bool
  nodev : Bool
  noexec : Bool
  deriving DecidableEq, Repr

def validROFlags (f : MountFlags) : Bool :=
  f.rdonly && f.nosuid && f.nodev && f.noexec

def validRWFlags (f : MountFlags) : Bool :=
  !f.rdonly && f.nosuid && f.nodev

def checkMountFlags (readOnly : Bool) (f : MountFlags) : Bool :=
  if readOnly then validROFlags f else validRWFlags f

/-- A bind-mount entry under `jailRoot`, as observed in `mountinfo`. -/
structure MountRecord (Seg : Type) where
  mountPoint : Path Seg
  readOnly : Bool
  flags : MountFlags
  deriving DecidableEq, Repr

def stripPfx {Seg : Type} [DecidableEq Seg] : Path Seg → Path Seg → Option (Path Seg)
  | [], ys => some ys
  | _ :: _, [] => none
  | x :: xs, y :: ys => if x = y then stripPfx xs ys else none

/-- Checks that every mount under `jroot` maps to a non-root host path disjoint
    from `priv`, and that read-only entries carry `rdonly`. -/
def checkMountSnapshotPaths {Seg : Type} [DecidableEq Seg]
    (jroot : Path Seg) (recs : List (MountRecord Seg)) (priv : List (Path Seg)) : Bool :=
  recs.all (fun mr =>
    match stripPfx jroot mr.mountPoint with
    | none => false
    | some rel =>
        !rel.isEmpty
          && (!mr.readOnly || mr.flags.rdonly)
          && priv.all (fun q => !pathsOverlap rel q))

/-- Checks a `mountinfo` snapshot against both path disjointness and full target
    mount flags. -/
def checkMountSnapshot {Seg : Type} [DecidableEq Seg]
    (jroot : Path Seg) (recs : List (MountRecord Seg)) (priv : List (Path Seg)) : Bool :=
  checkMountSnapshotPaths jroot recs priv
    && recs.all (fun mr => checkMountFlags mr.readOnly mr.flags)

/-! ## 3. POSIX DAC and shared-inode isolation -/

structure PermBits where
  suid : Bool
  sgid : Bool
  sticky : Bool
  ur : Bool
  uw : Bool
  ux : Bool
  gr : Bool
  gw : Bool
  gx : Bool
  or_ : Bool
  ow : Bool
  ox : Bool
  deriving DecidableEq, Repr

def bitSet (m mask : Nat) : Bool :=
  decide ((m / mask) % 2 = 1)

def PermBits.ofNat (m : Nat) : PermBits :=
  { suid := bitSet m 2048
  , sgid := bitSet m 1024
  , sticky := bitSet m 512
  , ur := bitSet m 256
  , uw := bitSet m 128
  , ux := bitSet m 64
  , gr := bitSet m 32
  , gw := bitSet m 16
  , gx := bitSet m 8
  , or_ := bitSet m 4
  , ow := bitSet m 2
  , ox := bitSet m 1 }

def bitVal (b : Bool) (mask : Nat) : Nat :=
  if b then mask else 0

def PermBits.toNat (p : PermBits) : Nat :=
  bitVal p.suid 2048 + bitVal p.sgid 1024 + bitVal p.sticky 512
    + bitVal p.ur 256 + bitVal p.uw 128 + bitVal p.ux 64
    + bitVal p.gr 32 + bitVal p.gw 16 + bitVal p.gx 8
    + bitVal p.or_ 4 + bitVal p.ow 2 + bitVal p.ox 1

inductive FileKind where
  | reg
  | dir
  | symlink
  | fifo
  | other
  deriving DecidableEq, Repr

structure Inode where
  kind : FileKind
  uid : Nat
  gid : Nat
  mode : PermBits
  nlink : Nat
  deriving DecidableEq, Repr

/-- POSIX read check without `CAP_DAC_OVERRIDE` (applies even to UID 0). -/
def canReadNoCap (procUid procGid : Nat) (ino : Inode) : Bool :=
  if procUid = ino.uid then ino.mode.ur
  else if procGid = ino.gid then ino.mode.gr
  else ino.mode.or_

/-- POSIX execute/search check without `CAP_DAC_OVERRIDE`. -/
def canExecNoCap (procUid procGid : Nat) (ino : Inode) : Bool :=
  if procUid = ino.uid then ino.mode.ux
  else if procGid = ino.gid then ino.mode.gx
  else ino.mode.ox

/-- POSIX read check (UID 0 modeled with `CAP_DAC_OVERRIDE`). -/
def canRead (procUid procGid : Nat) (ino : Inode) : Bool :=
  if procUid = 0 then true else canReadNoCap procUid procGid ino

/-- POSIX read access, plus search (`x`) for directories. -/
def canAccessRO (procUid procGid : Nat) (ino : Inode) : Bool :=
  if procUid = 0 then true
  else
    canReadNoCap procUid procGid ino
      && (decide (ino.kind ≠ .dir) || canExecNoCap procUid procGid ino)

/-- POSIX write check (UID 0 modeled with `CAP_DAC_OVERRIDE`). -/
def canWrite (procUid procGid : Nat) (ino : Inode) : Bool :=
  if procUid = 0 then true
  else if procUid = ino.uid then ino.mode.uw
  else if procGid = ino.gid then ino.mode.gw
  else ino.mode.ow

/-- POSIX `chmod` authority (UID 0 or inode owner). -/
def canChmod (procUid : Nat) (ino : Inode) : Bool :=
  decide (procUid = 0 ∨ procUid = ino.uid)

/-- Whether a non-symlink inode already grants safe read-only access to every
    jailed `(uid, jailGid)` without modifying a read-only filesystem. -/
def canSkipGrantRO (r : IdRange) (jailGid : Nat) (ino : Inode) : Bool :=
  let isDir := decide (ino.kind = .dir)
  decide (ino.kind ≠ .symlink)
    && !inRange r ino.uid
    && !ino.mode.suid
    && !ino.mode.sgid
    && !ino.mode.ow
    && ino.mode.or_
    && (!isDir || ino.mode.ox)
    && (if ino.gid = jailGid then
          !ino.mode.gw && ino.mode.gr && (!isDir || ino.mode.gx)
        else true)

/-- Target read-only DAC transform for shared or read-only inodes. -/
def grantRO (r : IdRange) (jailGid : Nat) (ino : Inode) : Inode :=
  if ino.kind = .symlink then
    ino
  else if canSkipGrantRO r jailGid ino then
    ino
  else
    let isDir := decide (ino.kind = .dir)
    { ino with
      uid := if inRange r ino.uid then 0 else ino.uid
      gid := jailGid
      mode :=
        { ino.mode with
          suid := false
          sgid := false
          gr := true
          gw := false
          gx := ino.mode.gx || isDir
          ow := false } }

/-- Target read-write DAC transform: shared non-directory inodes (`nlink > 1`)
    delegate to `grantRO`; exclusive inodes belong to `actorUid` alone. -/
def grantRW (r : IdRange) (jailGid actorUid : Nat) (ino : Inode) : Inode :=
  if ino.kind = .symlink then
    { ino with uid := actorUid, gid := jailGid }
  else if decide (ino.kind ≠ .dir ∧ ino.nlink > 1) then
    grantRO r jailGid ino
  else
    { ino with
      uid := actorUid
      gid := jailGid
      mode :=
        { ino.mode with
          suid := false
          sgid := false
          gw := false
          ow := false } }

/-- Target post-exit reclaim transform for checkpointed inodes: returns
    ownership to UID 0, ensures owner read (and search for directories) without
    `CAP_DAC_OVERRIDE`, and clears group/other write and setuid/setgid. -/
def reclaimInode (ino : Inode) : Inode :=
  if ino.kind = .symlink then
    { ino with uid := 0 }
  else
    let isDir := decide (ino.kind = .dir)
    { ino with
      uid := 0
      mode :=
        { ino.mode with
          suid := false
          sgid := false
          ur := true
          ux := ino.mode.ux || isDir
          gw := false
          ow := false } }

/-- Executable checker for a read-only or shared inode observed by `stat`. -/
def checkROInode (r : IdRange) (jailGid actorUid : Nat) (ino : Inode) : Bool :=
  inRange r actorUid
    && (if ino.kind = .symlink then
          true
        else
          !inRange r ino.uid
            && !ino.mode.suid
            && !ino.mode.sgid
            && !ino.mode.ow
            && canAccessRO actorUid jailGid ino
            && !canWrite actorUid jailGid ino
            && !canChmod actorUid ino)

/-- Executable checker for an inode inside `actorUid`'s writable directory. -/
def checkRWInode (r : IdRange) (jailGid actorUid : Nat) (ino : Inode) : Bool :=
  inRange r actorUid
    && (if ino.kind = .symlink then
          true
        else if decide (ino.kind ≠ .dir ∧ ino.nlink > 1) then
          checkROInode r jailGid actorUid ino
        else
          decide (ino.uid = actorUid)
            && decide (ino.gid = jailGid)
            && !ino.mode.suid
            && !ino.mode.sgid
            && !ino.mode.gw
            && !ino.mode.ow)

/-! ## 4. `jailer` invocation contract -/

def isIdFlag (arg : String) : Bool :=
  arg == "--id" || isPfx ['-', '-', 'i', 'd', '='] arg.toList

def isNoSeccompFlag (arg : String) : Bool :=
  arg == "--no-seccomp"
    || arg == "--seccomp-filter"
    || isPfx ['-', '-', 's', 'e', 'c', 'c', 'o', 'm', 'p', '-', 'f', 'i', 'l', 't', 'e', 'r', '='] arg.toList

/-- Removes `--id <val>` and `--id=<val>` from forwarded Firecracker arguments. -/
def stripIdFlags : List String → List String
  | [] => []
  | [x] => if isIdFlag x then [] else [x]
  | x :: y :: rest =>
      if x == "--id" then stripIdFlags rest
      else if isIdFlag x then stripIdFlags (y :: rest)
      else x :: stripIdFlags (y :: rest)

def hasIdFlag (args : List String) : Bool :=
  args.any isIdFlag

def hasNoSeccomp (args : List String) : Bool :=
  args.any isNoSeccompFlag

def countIdFlags (args : List String) : Nat :=
  (args.filter isIdFlag).length

def allowedEnvKeys : List String := ["PATH"]

def takeBeforeEq : List Char → Option (List Char)
  | [] => none
  | c :: cs =>
      if c = '=' then some []
      else (takeBeforeEq cs).map (fun rest => c :: rest)

def envEntryKey (entry : String) : Option String :=
  match takeBeforeEq entry.toList with
  | some k => if k.isEmpty then none else some (String.ofList k)
  | none => none

def isScrubbedEnv (env : List String) : Bool :=
  match env.mapM envEntryKey with
  | none => false
  | some keys =>
      nodupB keys && keys.all (fun k => allowedEnvKeys.any (fun a => decide (a = k)))

structure JailerCmd where
  actorId : String
  execFile : String
  uid : Nat
  gid : Nat
  chrootBase : String
  netns : String
  newPidNs : Bool
  fcArgs : List String
  env : List String
  deriving DecidableEq, Repr

def isPlainValue (s : String) : Bool :=
  !s.isEmpty
    && !isPfx ['-'] s.toList
    && !isIdFlag s
    && !isNoSeccompFlag s
    && decide (s ≠ "--")

def isValidActorId (s : String) : Bool :=
  isPlainValue s
    && decide (s ≠ ".")
    && decide (s ≠ "..")
    && s.toList.all (fun c => decide (c ≠ '/'))

def validJailerCmd (r : IdRange) (expectedGid : Nat) (cmd : JailerCmd) : Bool :=
  isValidActorId cmd.actorId
    && isPlainValue cmd.execFile
    && isPlainValue cmd.chrootBase
    && isPlainValue cmd.netns
    && inRange r cmd.uid
    && decide (0 < expectedGid)
    && decide (cmd.gid = expectedGid)
    && cmd.newPidNs
    && !hasNoSeccomp cmd.fcArgs
    && isScrubbedEnv cmd.env

def validJailerPair (r : IdRange) (expectedGid : Nat) (a b : JailerCmd) : Bool :=
  validJailerCmd r expectedGid a
    && validJailerCmd r expectedGid b
    && decide (a.actorId ≠ b.actorId)
    && decide (a.uid ≠ b.uid)
    && decide (a.netns ≠ b.netns)

def buildJailerArgs (cmd : JailerCmd) : List String :=
  let pidFlag := if cmd.newPidNs then ["--new-pid-ns"] else []
  [ "--id", cmd.actorId
  , "--exec-file", cmd.execFile
  , "--uid", Nat.repr cmd.uid
  , "--gid", Nat.repr cmd.gid
  , "--chroot-base-dir", cmd.chrootBase
  , "--netns", cmd.netns ]
    ++ pidFlag
    ++ ["--"]
    ++ stripIdFlags cmd.fcArgs

/-- Split `argv` at the first `"--"` separator. -/
def splitAtSep : List String → Option (List String × List String)
  | [] => none
  | x :: xs =>
      if x == "--" then some ([], xs)
      else
        match splitAtSep xs with
        | none => none
        | some (pre, post) => some (x :: pre, post)

def hasFlagPair (flag val : String) : List String → Bool
  | [] => false
  | [_] => false
  | x :: y :: rest =>
      (decide (x = flag ∧ y = val)) || hasFlagPair flag val (y :: rest)

def isFlagOrEq (flag : String) (arg : String) : Bool :=
  arg == flag || isPfx (flag.toList ++ ['=']) arg.toList

def countFlag (flag : String) (args : List String) : Nat :=
  (args.filter (isFlagOrEq flag)).length

/-- Validate the sequential `jailer` flag and value tokens before `"--"`. -/
def validJailerPre (uid gid : Nat) : List String → Bool
  | [f1, actorId, f2, execFile, f3, uidStr, f4, gidStr, f5, chrootBase, f6, netns, f7] =>
      decide (f1 = "--id") && isValidActorId actorId
        && decide (f2 = "--exec-file") && isPlainValue execFile
        && decide (f3 = "--uid") && decide (uidStr = Nat.repr uid)
        && decide (f4 = "--gid") && decide (gidStr = Nat.repr gid)
        && decide (f5 = "--chroot-base-dir") && isPlainValue chrootBase
        && decide (f6 = "--netns") && isPlainValue netns
        && decide (f7 = "--new-pid-ns")
  | _ => false

/-- Validate a rendered `jailer` argument list and environment directly. -/
def checkJailerArgv (r : IdRange) (expectedGid : Nat) (uid gid : Nat)
    (argv env : List String) : Bool :=
  match splitAtSep argv with
  | none => false
  | some (pre, post) =>
      inRange r uid
        && decide (0 < expectedGid)
        && decide (gid = expectedGid)
        && validJailerPre uid gid pre
        && decide (countIdFlags pre = 1)
        && decide (countFlag "--uid" pre = 1)
        && decide (countFlag "--gid" pre = 1)
        && !hasIdFlag post
        && !hasNoSeccomp pre
        && !hasNoSeccomp post
        && isScrubbedEnv env

/-! ## 5. Confused-deputy pinned-FD protocol -/

inductive Zone (Id : Type) where
  | actorRW (actor : Id)
  | actorCkpt (actor : Id)
  | host
  deriving DecidableEq, Repr

structure FsInode (Id : Type) where
  kind : FileKind
  zone : Zone Id
  ownerUid : Nat
  isMount : Bool
  deriving DecidableEq, Repr

/-- A directory entry is either a direct link to an inode or a symlink whose
    target may name any inode on the host. -/
inductive DirEntry where
  | direct (ino : Nat)
  | symlink (target : Nat)
  deriving DecidableEq, Repr

structure OpenFd (Id : Type) where
  ino : Nat
  actor : Id
  verifiedReg : Bool
  isDir : Bool
  deriving DecidableEq, Repr

inductive WorkerEffect (Id : Type) where
  | read (actor : Id) (ino : Nat)
  | copy (actor : Id) (ino : Nat)
  | move (actor : Id) (ino : Nat)
  | chown (actor : Id) (ino : Nat)
  | unmount (actor : Id) (ino : Nat)
  | blocked (actor : Id) (ino : Nat)
  deriving DecidableEq, Repr

structure FdState (Id : Type) where
  inodes : List (Nat × FsInode Id)
  entries : List ((Nat × Nat) × DirEntry)
  openFds : List (Nat × OpenFd Id)
  effects : List (WorkerEffect Id)
  deriving DecidableEq, Repr

inductive FdOutcome where
  | ok
  | rejected
  deriving DecidableEq, Repr

/-- Actions interleaved between an adversary inside `actor`'s writable zone and
    a privileged worker restricted to pinned-FD primitives. -/
inductive FdAction (Id : Type) where
  | advAlloc (actor : Id) (ino : Nat) (kind : FileKind)
  | advMutate (actor : Id) (dirIno : Nat) (name : Nat) (entry : Option DirEntry)
  | openBeneathNoFollowNonBlock (actor : Id) (dirFd : Nat) (name : Nat) (newFd : Nat)
  | fstatRegular (actor : Id) (fd : Nat)
  | readPinned (actor : Id) (fd : Nat)
  | copyPinned (actor : Id) (fd : Nat)
  | renameAtPinned (actor : Id) (srcDirFd : Nat) (srcName : Nat) (dstDirIno : Nat) (dstName : Nat)
  | fchownPinned (actor : Id) (fd : Nat) (newUid : Nat)
  | unmountNoFollow (actor : Id) (dirFd : Nat) (name : Nat)
  deriving DecidableEq, Repr

def isActorDir {Id : Type} [DecidableEq Id] (s : FdState Id) (a : Id) (dirIno : Nat) : Bool :=
  match alistGet s.inodes dirIno with
  | some fi => decide (fi.kind = .dir ∧ fi.zone = .actorRW a)
  | none => false

def isActorCkptDir {Id : Type} [DecidableEq Id] (s : FdState Id) (a : Id) (dirIno : Nat) : Bool :=
  match alistGet s.inodes dirIno with
  | some fi => decide (fi.kind = .dir ∧ fi.zone = .actorCkpt a)
  | none => false

/-- An adversary may insert a symlink targeting any inode, remove an entry, or
    directly link an inode that already lies in its own `actorRW` zone. -/
def advEntryAllowed {Id : Type} [DecidableEq Id]
    (s : FdState Id) (a : Id) (entry : Option DirEntry) : Bool :=
  match entry with
  | none => true
  | some (.symlink _) => true
  | some (.direct ino) =>
      match alistGet s.inodes ino with
      | some fi => decide (fi.zone = .actorRW a)
      | none => false

def lookupActorDirFd {Id : Type} [DecidableEq Id]
    (s : FdState Id) (a : Id) (fd : Nat) : Option Nat :=
  match alistGet s.openFds fd with
  | some ofd => if ofd.actor = a && ofd.isDir then some ofd.ino else none
  | none => none

/-- Single step of the pinned-FD protocol. Worker primitives never inspect an
    inode's `zone` on source lookup (`renameAtPinned` assumes a caller-pinned
    destination in `actorCkpt a`); containment follows from directory-FD pinning
    and refusing symlinks.

    Model assumptions: lookups are single-component names (no `..`), there are
    no cross-zone or pre-existing shared hardlinks inside `actorRW a`, and
    `renameAtPinned` does not sever sibling hardlinks that remain in
    `actorRW a`. -/
def stepFd {Id : Type} [DecidableEq Id]
    (s : FdState Id) (act : FdAction Id) : FdState Id × FdOutcome :=
  match act with
  | .advAlloc a ino kind =>
      if decide (alistGet s.inodes ino = none ∧ kind ≠ .symlink)
          && s.entries.all (fun p => decide (p.1.1 ≠ ino)) then
        let fi : FsInode Id := { kind := kind, zone := .actorRW a, ownerUid := 1, isMount := false }
        ({ s with inodes := alistPut s.inodes ino fi }, .ok)
      else
        (s, .rejected)
  | .advMutate a dirIno name entry =>
      if isActorDir s a dirIno && advEntryAllowed s a entry then
        let nextEntries :=
          match entry with
          | none => alistDel s.entries (dirIno, name)
          | some e => alistPut s.entries (dirIno, name) e
        ({ s with entries := nextEntries }, .ok)
      else
        (s, .rejected)
  | .openBeneathNoFollowNonBlock a dirFd name newFd =>
      match lookupActorDirFd s a dirFd with
      | none => (s, .rejected)
      | some dirIno =>
          match alistGet s.entries (dirIno, name) with
          | some (.direct ino) =>
              match alistGet s.inodes ino with
              | some fi =>
                  let ofd : OpenFd Id :=
                    { ino := ino
                    , actor := a
                    , verifiedReg := false
                    , isDir := decide (fi.kind = .dir) }
                  ({ s with openFds := alistPut s.openFds newFd ofd }, .ok)
              | none => (s, .rejected)
          | _ => (s, .rejected)
  | .fstatRegular a fd =>
      match alistGet s.openFds fd with
      | some ofd =>
          if ofd.actor = a then
            match alistGet s.inodes ofd.ino with
            | some fi =>
                if fi.kind = .reg then
                  ({ s with openFds := alistPut s.openFds fd { ofd with verifiedReg := true } }, .ok)
                else
                  (s, .rejected)
            | none => (s, .rejected)
          else
            (s, .rejected)
      | none => (s, .rejected)
  | .readPinned a fd =>
      match alistGet s.openFds fd with
      | some ofd =>
          if ofd.actor = a && ofd.verifiedReg then
            match alistGet s.inodes ofd.ino with
            | some fi =>
                let eff := if fi.kind = .fifo then WorkerEffect.blocked a ofd.ino
                           else WorkerEffect.read a ofd.ino
                ({ s with effects := eff :: s.effects }, .ok)
            | none => (s, .rejected)
          else
            (s, .rejected)
      | none => (s, .rejected)
  | .copyPinned a fd =>
      match alistGet s.openFds fd with
      | some ofd =>
          if ofd.actor = a && ofd.verifiedReg then
            match alistGet s.inodes ofd.ino with
            | some fi =>
                let eff := if fi.kind = .fifo then WorkerEffect.blocked a ofd.ino
                           else WorkerEffect.copy a ofd.ino
                ({ s with effects := eff :: s.effects }, .ok)
            | none => (s, .rejected)
          else
            (s, .rejected)
      | none => (s, .rejected)
  | .renameAtPinned a srcDirFd srcName dstDirIno dstName =>
      if !isActorCkptDir s a dstDirIno then
        (s, .rejected)
      else
        match lookupActorDirFd s a srcDirFd with
        | none => (s, .rejected)
        | some srcDirIno =>
            match alistGet s.entries (srcDirIno, srcName) with
            | some (.direct ino) =>
                match alistGet s.inodes ino with
                | some fi =>
                    if fi.kind = .reg then
                      let e1 := alistDel s.entries (srcDirIno, srcName)
                      let e2 := alistPut e1 (dstDirIno, dstName) (.direct ino)
                      ({ s with entries := e2, effects := .move a ino :: s.effects }, .ok)
                    else
                      (s, .rejected)
                | none => (s, .rejected)
            | _ => (s, .rejected)
  | .fchownPinned a fd newUid =>
      match alistGet s.openFds fd with
      | some ofd =>
          if ofd.actor = a && (ofd.verifiedReg || ofd.isDir) then
            match alistGet s.inodes ofd.ino with
            | some fi =>
                let fi' := { fi with ownerUid := newUid }
                ({ s with
                  inodes := alistPut s.inodes ofd.ino fi'
                  effects := .chown a ofd.ino :: s.effects }, .ok)
            | none => (s, .rejected)
          else
            (s, .rejected)
      | none => (s, .rejected)
  | .unmountNoFollow a dirFd name =>
      match lookupActorDirFd s a dirFd with
      | none => (s, .rejected)
      | some dirIno =>
          match alistGet s.entries (dirIno, name) with
          | some (.direct ino) =>
              match alistGet s.inodes ino with
              | some fi =>
                  if fi.isMount then
                    let fi' := { fi with isMount := false }
                    ({ s with
                      inodes := alistPut s.inodes ino fi'
                      effects := .unmount a ino :: s.effects }, .ok)
                  else
                    (s, .rejected)
              | none => (s, .rejected)
          | _ => (s, .rejected)

def runFd {Id : Type} [DecidableEq Id] (s : FdState Id) : List (FdAction Id) → FdState Id
  | [] => s
  | act :: rest => runFd (stepFd s act).1 rest

def effectSafe {Id : Type} [DecidableEq Id] (s : FdState Id) (eff : WorkerEffect Id) : Prop :=
  match eff with
  | .blocked _ _ => False
  | .read a ino | .copy a ino | .move a ino | .chown a ino | .unmount a ino =>
      ∃ fi, alistGet s.inodes ino = some fi ∧ fi.zone = .actorRW a

def FdInv {Id : Type} [DecidableEq Id] (s : FdState Id) : Prop :=
  (∀ dirIno name ino a dfi,
    alistGet s.inodes dirIno = some dfi →
    dfi.zone = .actorRW a →
    alistGet s.entries (dirIno, name) = some (.direct ino) →
    ∃ fi, alistGet s.inodes ino = some fi ∧ fi.zone = .actorRW a)
  ∧ (∀ fd ofd,
    alistGet s.openFds fd = some ofd →
    ∃ fi, alistGet s.inodes ofd.ino = some fi
      ∧ fi.zone = .actorRW ofd.actor
      ∧ (ofd.verifiedReg = true → fi.kind = .reg)
      ∧ (ofd.isDir = true → fi.kind = .dir))
  ∧ (∀ eff ∈ s.effects, effectSafe s eff)

def actionActor {Id : Type} : FdAction Id → Id
  | .advAlloc a _ _ => a
  | .advMutate a _ _ _ => a
  | .openBeneathNoFollowNonBlock a _ _ _ => a
  | .fstatRegular a _ => a
  | .readPinned a _ => a
  | .copyPinned a _ => a
  | .renameAtPinned a _ _ _ _ => a
  | .fchownPinned a _ _ => a
  | .unmountNoFollow a _ _ => a

end SubstrateFormal.Jail
