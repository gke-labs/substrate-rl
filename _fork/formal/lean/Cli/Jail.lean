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

import Lean.Data.Json
import SubstrateFormal.Jail.JailModel

/-!
# Jail isolation CLI helpers

Provides `Cli.Jail.renderTable` for the deterministic golden conformance table
and `Cli.Jail.runOracle` for `trace_check jail <file.ndjson>`.
-/

open Lean (Json)
open SubstrateFormal.Jail

namespace Cli.Jail

/-! ## Strict JSON parsing helpers -/

private def checkAllowedKeys (j : Json) (allowed : List String) : Except String Unit := do
  let obj ← j.getObj?
  for (k, _) in obj.toList do
    if !allowed.contains k then
      throw s!"unknown field {k}"

private def getNonNull (j : Json) (field : String) : Except String Json := do
  let v ← j.getObjVal? field
  match v with
  | .null => .error s!"{field}: must not be null"
  | _ => .ok v

private def getStr (j : Json) (field : String) : Except String String := do
  let v ← getNonNull j field
  v.getStr?.mapError (fun msg => s!"{field}: {msg}")

private def getNonEmptyStr (j : Json) (field : String) : Except String String := do
  let s ← getStr j field
  if s.isEmpty then
    throw s!"{field}: must not be empty"
  return s

private def getBool (j : Json) (field : String) : Except String Bool := do
  let v ← getNonNull j field
  v.getBool?.mapError (fun msg => s!"{field}: {msg}")

private def maxUint32 : Nat := 4294967295
private def maxInt64 : Nat := 9223372036854775807
private def maxUint64 : Nat := 18446744073709551615

private def getNat (j : Json) (field : String) : Except String Nat := do
  let v ← getNonNull j field
  match v with
  | .num n =>
      if n.exponent != 0 then
        .error s!"{field}: must be a non-negative integer"
      else if n.mantissa < 0 then
        .error s!"{field}: must be a non-negative integer"
      else
        .ok n.mantissa.toNat
  | _ => .error s!"{field}: expected integer"

private def getNatBounded (j : Json) (field : String) (hi : Nat) : Except String Nat := do
  let n ← getNat j field
  if n > hi then
    throw s!"{field}: out of range (max {hi})"
  return n

private def getStrList (j : Json) (field : String) (allowEmpty : Bool) : Except String (List String) := do
  let v ← getNonNull j field
  let arr ← v.getArr?.mapError (fun msg => s!"{field}: {msg}")
  let mut out : List String := []
  for item in arr do
    match item with
    | .null => throw s!"{field}: entries must not be null"
    | _ =>
        let s ← item.getStr?.mapError (fun msg => s!"{field}: {msg}")
        if !allowEmpty && s.isEmpty then
          throw s!"{field}: entries must not be empty"
        out := s :: out
  return out.reverse

private def getAbsPath (j : Json) (field : String) : Except String (Path String) := do
  let s ← getNonEmptyStr j field
  match parseAbsPath s with
  | some p => .ok p
  | none => .error s!"{field}: must be an absolute path"

private def getAbsPathList (j : Json) (field : String) : Except String (List (Path String)) := do
  let raw ← getStrList j field false
  let mut out : List (Path String) := []
  for s in raw do
    match parseAbsPath s with
    | some p => out := p :: out
    | none => throw s!"{field}: {s} must be an absolute path"
  return out.reverse

private def getOptAbsPath (j : Json) (field : String) : Except String (Option (Path String)) := do
  let _ ← j.getObj?
  match j.getObjVal? field with
  | .error _ => return none
  | .ok .null => throw s!"{field}: must not be null"
  | .ok v =>
      let s ← v.getStr?.mapError (fun msg => s!"{field}: {msg}")
      if s.isEmpty then return none
      match parseAbsPath s with
      | some p => return some p
      | none => throw s!"{field}: must be an absolute path"

private def getOptNatBounded (j : Json) (field : String) (hi : Nat) : Except String (Option Nat) := do
  let _ ← j.getObj?
  match j.getObjVal? field with
  | .error _ => return none
  | .ok .null => throw s!"{field}: must not be null"
  | .ok _ => return some (← getNatBounded j field hi)

private def getOptBool (j : Json) (field : String) : Except String (Option Bool) := do
  let _ ← j.getObj?
  match j.getObjVal? field with
  | .error _ => return none
  | .ok .null => throw s!"{field}: must not be null"
  | .ok _ => return some (← getBool j field)

private def parseRange (j : Json) : Except String IdRange := do
  match j.getObjVal? "range" with
  | .error _ => return jailUIDRangeCfg
  | .ok .null => throw "range: must not be null"
  | .ok v =>
      let s ← v.getStr?.mapError (fun msg => s!"range: {msg}")
      match s with
      | "jail_uid" => return jailUIDRangeCfg
      | "proj_id" => return projIDRangeCfg
      | _ => throw s!"range: unknown value {s}"

private def parseFileKind (s : String) : Except String FileKind :=
  match s with
  | "reg" => .ok .reg
  | "dir" => .ok .dir
  | "symlink" => .ok .symlink
  | "fifo" => .ok .fifo
  | "other" => .ok .other
  | _ => .error s!"kind: unknown value {s}"

private def fileKindStr : FileKind → String
  | .reg => "reg"
  | .dir => "dir"
  | .symlink => "symlink"
  | .fifo => "fifo"
  | .other => "other"

private def parseMountFlags (j : Json) : Except String MountFlags := do
  checkAllowedKeys j ["rdonly", "nosuid", "nodev", "noexec"]
  return
    { rdonly := ← getBool j "rdonly"
    , nosuid := ← getBool j "nosuid"
    , nodev := ← getBool j "nodev"
    , noexec := ← getBool j "noexec" }

private def parseMountRecord (j : Json) : Except String (MountRecord String) := do
  checkAllowedKeys j ["mount_point", "read_only", "flags"]
  let mp ← getAbsPath j "mount_point"
  let ro ← getBool j "read_only"
  let fj ← getNonNull j "flags"
  let flags ← parseMountFlags fj
  return { mountPoint := mp, readOnly := ro, flags := flags }

private def parseMountRecords (j : Json) (field : String) : Except String (List (MountRecord String)) := do
  let v ← getNonNull j field
  let arr ← v.getArr?.mapError (fun msg => s!"{field}: {msg}")
  let mut out : List (MountRecord String) := []
  for item in arr do
    match item with
    | .null => throw s!"{field}: entries must not be null"
    | _ => out := (← parseMountRecord item) :: out
  return out.reverse

private def parseInode (j : Json) : Except String Inode := do
  checkAllowedKeys j ["kind", "uid", "gid", "mode", "nlink"]
  let kind ← parseFileKind (← getNonEmptyStr j "kind")
  let uid ← getNatBounded j "uid" maxUint32
  let gid ← getNatBounded j "gid" maxUint32
  let mode ← getNat j "mode"
  if mode > 4095 then
    throw s!"mode: {mode} exceeds 0o7777"
  let nlink ← getNatBounded j "nlink" maxUint64
  return { kind := kind, uid := uid, gid := gid, mode := PermBits.ofNat mode, nlink := nlink }

private def parseJailerCmd (j : Json) : Except String JailerCmd := do
  checkAllowedKeys j
    ["actor_id", "exec_file", "uid", "gid", "chroot_base", "netns", "new_pid_ns", "fc_args", "env"]
  return
    { actorId := ← getNonEmptyStr j "actor_id"
    , execFile := ← getNonEmptyStr j "exec_file"
    , uid := ← getNatBounded j "uid" maxUint32
    , gid := ← getNatBounded j "gid" maxUint32
    , chrootBase := ← getNonEmptyStr j "chroot_base"
    , netns := ← getNonEmptyStr j "netns"
    , newPidNs := ← getBool j "new_pid_ns"
    , fcArgs := ← getStrList j "fc_args" false
    , env := ← getStrList j "env" false }

private def parseAllocAction (j : Json) : Except String (AllocAction String) := do
  let act ← getNonEmptyStr j "action"
  match act with
  | "claim" =>
      checkAllowedKeys j ["op", "range", "action", "actor", "id", "expect_ok", "expect_orphans"]
      return .claim (← getNonEmptyStr j "actor") (← getNatBounded j "id" maxUint32)
  | "spawn" =>
      checkAllowedKeys j ["op", "range", "action", "actor", "id", "expect_ok", "expect_orphans"]
      return .spawn (← getNonEmptyStr j "actor") (← getNatBounded j "id" maxUint32)
  | "set_limit" =>
      checkAllowedKeys j ["op", "range", "action", "actor", "id", "limit", "expect_ok", "expect_orphans"]
      return .setLimit (← getNonEmptyStr j "actor") (← getNatBounded j "id" maxUint32) (← getNatBounded j "limit" maxInt64)
  | "primary_kill" =>
      checkAllowedKeys j ["op", "range", "action", "actor", "ok", "expect_ok", "expect_orphans"]
      return .primaryKill (← getNonEmptyStr j "actor") (← getBool j "ok")
  | "fallback_kill" =>
      checkAllowedKeys j ["op", "range", "action", "actor", "ok", "expect_ok", "expect_orphans"]
      return .fallbackKill (← getNonEmptyStr j "actor") (← getBool j "ok")
  | "release" =>
      checkAllowedKeys j ["op", "range", "action", "actor", "id", "expect_ok", "expect_orphans"]
      return .release (← getNonEmptyStr j "actor") (← getNatBounded j "id" maxUint32)
  | "crash_mid_claim" =>
      checkAllowedKeys j ["op", "range", "action", "actor", "id", "expect_ok", "expect_orphans"]
      return .crashMidClaim (← getNonEmptyStr j "actor") (← getNatBounded j "id" maxUint32)
  | "crash_mid_release" =>
      checkAllowedKeys j ["op", "range", "action", "actor", "id", "expect_ok", "expect_orphans"]
      return .crashMidRelease (← getNonEmptyStr j "actor") (← getNatBounded j "id" maxUint32)
  | "recover" =>
      checkAllowedKeys j ["op", "range", "action", "expect_ok", "expect_orphans"]
      return .recover
  | _ => throw s!"action: unknown value {act}"

private def isBlankLine (s : String) : Bool :=
  s.toList.all Char.isWhitespace

/-! ## Oracle execution -/

private structure OracleState where
  jailAlloc : AllocState String
  projAlloc : AllocState String

private def initOracleState : OracleState :=
  { jailAlloc := initAlloc String, projAlloc := initAlloc String }

private def checkExpect (label : String) (got : Bool) (expectOpt : Option Bool) : Except String Unit :=
  let want := expectOpt.getD true
  if got == want then .ok ()
  else .error s!"{label}: got {got}, want {want}"

private def processLine (st : OracleState) (j : Json) : Except String OracleState := do
  let op ← getNonEmptyStr j "op"
  match op with
  | "alloc_reset" =>
      checkAllowedKeys j ["op", "range"]
      let r ← parseRange j
      if r == projIDRangeCfg then
        return { st with projAlloc := initAlloc String }
      else
        return { st with jailAlloc := initAlloc String }
  | "alloc" =>
      let r ← parseRange j
      let act ← parseAllocAction j
      let wantOk := (← getOptBool j "expect_ok").getD true
      let wantOrphans ← getOptNatBounded j "expect_orphans" maxUint64
      let isProj := r == projIDRangeCfg
      let cur := if isProj then st.projAlloc else st.jailAlloc
      let next ← match stepAlloc r cur act with
        | .ok s' =>
            if !wantOk then
              throw "alloc: step succeeded, want rejection"
            pure s'
        | .error msg =>
            if wantOk then
              throw s!"alloc: {msg}"
            pure cur
      if !checkAllocInv r next then
        throw "alloc: invariant violated"
      if let some n := wantOrphans then
        let got := (orphanIds next).length
        if got != n then
          throw s!"alloc: orphan count {got}, want {n}"
      if isProj then
        return { st with projAlloc := next }
      else
        return { st with jailAlloc := next }
  | "spec_disjoint" =>
      checkAllowedKeys j ["op", "rw", "ro", "snapshot_stage", "private", "expect_ok"]
      let rw ← getAbsPathList j "rw"
      let ro ← getAbsPathList j "ro"
      let stage ← getOptAbsPath j "snapshot_stage"
      let priv ← getAbsPathList j "private"
      let expectOpt ← getOptBool j "expect_ok"
      let spec : JailSpec String := { rw := rw, ro := ro, snapshotStage := stage }
      checkExpect "spec_disjoint" (checkSpecDisjoint spec priv) expectOpt
      return st
  | "dedupe_paths" =>
      checkAllowedKeys j ["op", "input", "expect"]
      let input ← getStrList j "input" true
      let expect ← getStrList j "expect" false
      match dedupeAbsPathStrings input with
      | none => throw "dedupe_paths: input must contain only absolute or empty paths"
      | some got =>
          if got != expect then
            throw s!"dedupe_paths: got {got}, want {expect}"
          return st
  | "snapshot_stage" =>
      checkAllowedKeys j ["op", "actor_root_dir", "checkpoint_dir", "expect"]
      let root ← getStr j "actor_root_dir"
      let ckpt ← getStr j "checkpoint_dir"
      let expect ← getStr j "expect"
      let got := snapshotStagePath root ckpt
      if got != expect then
        throw s!"snapshot_stage: got {got}, want {expect}"
      return st
  | "mount_disjoint" =>
      checkAllowedKeys j ["op", "jail_root", "mounts", "private", "expect_ok"]
      let jroot ← getAbsPath j "jail_root"
      let recs ← parseMountRecords j "mounts"
      let priv ← getAbsPathList j "private"
      let expectOpt ← getOptBool j "expect_ok"
      checkExpect "mount_disjoint" (checkMountSnapshotPaths jroot recs priv) expectOpt
      return st
  | "mountinfo" =>
      checkAllowedKeys j ["op", "jail_root", "mounts", "private", "expect_ok"]
      let jroot ← getAbsPath j "jail_root"
      let recs ← parseMountRecords j "mounts"
      let priv ← getAbsPathList j "private"
      let expectOpt ← getOptBool j "expect_ok"
      checkExpect "mountinfo" (checkMountSnapshot jroot recs priv) expectOpt
      return st
  | "mount_flags" =>
      checkAllowedKeys j ["op", "read_only", "flags", "expect_ok"]
      let ro ← getBool j "read_only"
      let flags ← parseMountFlags (← getNonNull j "flags")
      let expectOpt ← getOptBool j "expect_ok"
      checkExpect "mount_flags" (checkMountFlags ro flags) expectOpt
      return st
  | "dac_stat" =>
      checkAllowedKeys j ["op", "access", "actor_uid", "inode", "expect_ok"]
      let access ← getNonEmptyStr j "access"
      let actorUid ← getNatBounded j "actor_uid" maxUint32
      let ino ← parseInode (← getNonNull j "inode")
      let expectOpt ← getOptBool j "expect_ok"
      let got ← match access with
        | "ro" => pure (checkROInode jailUIDRangeCfg jailGID actorUid ino)
        | "rw" => pure (checkRWInode jailUIDRangeCfg jailGID actorUid ino)
        | _ => throw s!"access: unknown value {access}"
      checkExpect "dac_stat" got expectOpt
      return st
  | "can_skip_ro" =>
      checkAllowedKeys j ["op", "inode", "expect_ok"]
      let ino ← parseInode (← getNonNull j "inode")
      let expectOpt ← getOptBool j "expect_ok"
      checkExpect "can_skip_ro" (canSkipGrantRO jailUIDRangeCfg jailGID ino) expectOpt
      return st
  | "jailer_args" =>
      checkAllowedKeys j ["op", "cmd", "expect_ok"]
      let cmd ← parseJailerCmd (← getNonNull j "cmd")
      let expectOpt ← getOptBool j "expect_ok"
      let ok := validJailerCmd jailUIDRangeCfg jailGID cmd
        && checkJailerArgv jailUIDRangeCfg jailGID cmd.uid cmd.gid (buildJailerArgs cmd) cmd.env
      checkExpect "jailer_args" ok expectOpt
      return st
  | "jailer_pair" =>
      checkAllowedKeys j ["op", "a", "b", "expect_ok"]
      let a ← parseJailerCmd (← getNonNull j "a")
      let b ← parseJailerCmd (← getNonNull j "b")
      let expectOpt ← getOptBool j "expect_ok"
      checkExpect "jailer_pair" (validJailerPair jailUIDRangeCfg jailGID a b) expectOpt
      return st
  | _ => throw s!"op: unknown value {op}"

/-- Entry point for `trace_check jail <file.ndjson>`. -/
def runOracle (args : List String) : IO UInt32 := do
  let path ← match args with
    | [p] =>
        if p.isEmpty then
          IO.eprintln "usage: trace_check jail <file.ndjson>"
          return 2
        if p.startsWith "-" then
          IO.eprintln s!"trace_check jail: unknown flag {p}"
          return 2
        pure p
    | _ =>
        IO.eprintln "usage: trace_check jail <file.ndjson>"
        return 2
  let content ← try
      IO.FS.readFile path
    catch e =>
      IO.eprintln s!"trace_check jail: reading {path}: {e}"
      return 1
  let mut st := initOracleState
  let mut lineNo : Nat := 0
  let mut count : Nat := 0
  for line in content.splitOn "\n" do
    lineNo := lineNo + 1
    if isBlankLine line then
      continue
    count := count + 1
    match Json.parse line with
    | .error msg =>
        IO.eprintln s!"trace_check jail: line {lineNo}: invalid JSON: {msg}"
        return 1
    | .ok j =>
        match processLine st j with
        | .error msg =>
            IO.eprintln s!"trace_check jail: line {lineNo}: {msg}"
            return 1
        | .ok st' =>
            st := st'
  if count == 0 then
    IO.eprintln "trace_check jail: empty trace"
    return 1
  IO.println s!"ok: {path} ({count} records)"
  return 0

/-! ## Golden conformance table -/

private def actorA : String := "11111111-1111-4111-8111-111111111111"
private def actorB : String := "22222222-2222-4222-8222-222222222222"

private def snapshotStageCasesJson : List Json :=
  let inputs : List (String × String) :=
    [ ("/var/lib/ate/actors/" ++ actorA, "/var/lib/ate/snapshots/" ++ actorA ++ "/checkpoint-state")
    , ("/var/lib/ate/actors/" ++ actorA, "/var/lib/ate/snapshots/" ++ actorA ++ "/checkpoint-state/")
    , ("/var/lib/ate/actors/" ++ actorA, "")
    , ("/var/lib/ate/actors/" ++ actorA, "/")
    , ("/var/lib/ate/actors/" ++ actorA, "/checkpoint-state")
    , ("/var/lib/ate/actors/" ++ actorA, "checkpoint-state")
    , ("/var/lib/ate/actors/" ++ actorA, ".")
    , ("/var/lib/ate/actors/" ++ actorA ++ "/", "")
    , ("/root", "../foo")
    , ("/root", "../../foo")
    , ("../root", "")
    , ("", "") ]
  inputs.map fun (root, ckpt) =>
    Json.mkObj
      [ ("actor_root_dir", .str root)
      , ("checkpoint_dir", .str ckpt)
      , ("want", .str (snapshotStagePath root ckpt)) ]

private def dedupeCasesJson : List Json :=
  let inputs : List (List String) :=
    [ []
    , [""]
    , ["/a"]
    , ["/a/b", "", "/a", "/a/b/c", "/ab"]
    , ["/a/", "/a/b", "/ab"]
    , ["/a-b", "/a/b", "/a"]
    , ["/var/lib/ate/actors/a/rootfs-upper", "/run/vc/vm/a", "/var/lib/ate/actors/a/rootfs-upper/sub"]
    , ["/cache/vmdk/k1", "/cache/vmdk/k2", "/cache/vmdk/k1"] ]
  inputs.map fun inp =>
    let want := (dedupeAbsPathStrings inp).getD []
    Json.mkObj
      [ ("input", .arr (inp.map Json.str).toArray)
      , ("want", .arr (want.map Json.str).toArray) ]

private def mkSpecCase (name actor other : String) (withRestore : Bool)
    (drives : List String) : Json :=
  let root := "/var/lib/ate/actors/" ++ actor
  let ckpt := "/var/lib/ate/snapshots/" ++ actor ++ "/checkpoint-state"
  let upper := root ++ "/rootfs-upper"
  let vmDir := "/run/vc/vm/" ++ actor
  let kernel := root ++ "/sandbox-assets/kata-kernel"
  let image := root ++ "/sandbox-assets/kata-image"
  let restore := if withRestore then "/var/lib/ate/snapshots/" ++ actor ++ "/restore-state" else ""
  let stage := snapshotStagePath root ckpt
  let p (s : String) : Path String := (parseAbsPath s).getD []
  let dInputs : List (DriveInput String) :=
    drives.map fun d => { path := p d, isErofs := d.endsWith ".erofs" }
  let spec := buildJailSpec (p vmDir) (p upper) (parseAbsPath stage)
    (p kernel) (p image) (if restore.isEmpty then none else parseAbsPath restore) dInputs
  let otherPrivStrs :=
    [ "/run/vc/vm/" ++ other
    , "/var/lib/ate/actors/" ++ other
    , "/var/lib/ate/snapshots/" ++ other
    , "/var/lib/ate/nydus-erofs/" ++ other ++ ".erofs" ]
  let otherPriv := otherPrivStrs.map p
  Json.mkObj
    [ ("name", .str name)
    , ("actor_uid", .str actor)
    , ("actor_root_dir", .str root)
    , ("checkpoint_dir", .str ckpt)
    , ("upper_dir", .str upper)
    , ("kernel", .str kernel)
    , ("image", .str image)
    , ("restore_dir", .str restore)
    , ("drives", .arr (drives.map Json.str).toArray)
    , ("want_rw", .arr (spec.rw.map (fun x => Json.str (renderAbsPath x))).toArray)
    , ("want_ro", .arr (spec.ro.map (fun x => Json.str (renderAbsPath x))).toArray)
    , ("want_stage", .str (match spec.snapshotStage with | some x => renderAbsPath x | none => ""))
    , ("other_private", .arr (otherPrivStrs.map Json.str).toArray)
    , ("disjoint", .bool (checkSpecDisjoint spec otherPriv)) ]

private def specCasesJson : List Json :=
  [ mkSpecCase "cold_boot_vmdk_and_erofs" actorA actorB false
      [ "/var/lib/ate/actors/" ++ actorA ++ "/rootfs-upper/etc.erofs"
      , "/var/lib/ate/image-cache/vmdk/key-a/image.vmdk"
      , "/var/lib/ate/nydus-erofs/" ++ actorA ++ ".erofs"
      , "/var/lib/ate/actors/" ++ actorA ++ "/rootfs-upper/upper.ext4" ]
  , mkSpecCase "restore_with_durable" actorB actorA true
      [ "/var/lib/ate/actors/" ++ actorB ++ "/rootfs-upper/etc.erofs"
      , "/var/lib/ate/image-cache/vmdk/key-b/image.vmdk"
      , "/var/lib/ate/nydus-erofs/" ++ actorB ++ ".erofs"
      , "/var/lib/ate/actors/" ++ actorB ++ "/rootfs-upper/durable-data.ext4"
      , "/var/lib/ate/actors/" ++ actorB ++ "/rootfs-upper/upper.ext4" ] ]

private def dacCasesJson : List Json :=
  let uidA := jailUIDRangeCfg.base + 1
  let cases : List (String × FileKind × Nat × Nat × Nat × Nat) :=
    [ ("reg_0444_root", .reg, 0, 0, 0o444, 1)
    , ("reg_0644_root", .reg, 0, 0, 0o644, 1)
    , ("reg_0644_jailgid", .reg, 0, jailGID, 0o644, 1)
    , ("reg_0604_jailgid", .reg, 0, jailGID, 0o604, 1)
    , ("reg_0640_root", .reg, 0, 0, 0o640, 1)
    , ("reg_0600_root", .reg, 0, 0, 0o600, 1)
    , ("reg_0600_shared", .reg, 0, 0, 0o600, 2)
    , ("reg_0444_shared", .reg, 0, 0, 0o444, 2)
    , ("dir_0555_root", .dir, 0, 0, 0o555, 2)
    , ("dir_0745_jailgid", .dir, 0, jailGID, 0o745, 2)
    , ("dir_0700_root", .dir, 0, 0, 0o700, 2) ]
  cases.map fun (name, kind, uid, gid, mode, nlink) =>
    let ino : Inode := { kind := kind, uid := uid, gid := gid, mode := PermBits.ofNat mode, nlink := nlink }
    let ro := grantRO jailUIDRangeCfg jailGID ino
    let rw := grantRW jailUIDRangeCfg jailGID uidA ino
    Json.mkObj
      [ ("name", .str name)
      , ("kind", .str (fileKindStr kind))
      , ("uid", Lean.toJson uid)
      , ("gid", Lean.toJson gid)
      , ("mode", Lean.toJson mode)
      , ("nlink", Lean.toJson nlink)
      , ("actor_uid", Lean.toJson uidA)
      , ("can_skip_ro", .bool (canSkipGrantRO jailUIDRangeCfg jailGID ino))
      , ("ro_uid", Lean.toJson ro.uid)
      , ("ro_gid", Lean.toJson ro.gid)
      , ("ro_mode", Lean.toJson ro.mode.toNat)
      , ("rw_uid", Lean.toJson rw.uid)
      , ("rw_gid", Lean.toJson rw.gid)
      , ("rw_mode", Lean.toJson rw.mode.toNat) ]

private def renderArray (items : List Json) : String :=
  match items with
  | [] => "[]"
  | _ => "[\n" ++ String.intercalate ",\n" (items.map fun j => "    " ++ j.compress) ++ "\n  ]"

/-- Deterministic JSON conformance table for `rl_jail_model.golden.json`. -/
def renderTable : String :=
  let consts := Json.mkObj
    [ ("jail_base_dir", .str jailBaseDir)
    , ("jail_gid", Lean.toJson jailGID)
    , ("jail_uid_base", Lean.toJson jailUIDRangeCfg.base)
    , ("jail_uid_range", Lean.toJson jailUIDRangeCfg.span)
    , ("proj_id_base", Lean.toJson projIDRangeCfg.base)
    , ("proj_id_range", Lean.toJson projIDRangeCfg.span)
    , ("snapshot_stage_dir_name", .str snapshotStageDirName) ]
  String.intercalate "\n"
    [ "{"
    , "  \"schema_version\": 1,"
    , "  \"constants\": " ++ consts.compress ++ ","
    , "  \"snapshot_stage_cases\": " ++ renderArray snapshotStageCasesJson ++ ","
    , "  \"dedupe_cases\": " ++ renderArray dedupeCasesJson ++ ","
    , "  \"spec_cases\": " ++ renderArray specCasesJson ++ ","
    , "  \"dac_cases\": " ++ renderArray dacCasesJson
    , "}"
    , "" ]

end Cli.Jail
