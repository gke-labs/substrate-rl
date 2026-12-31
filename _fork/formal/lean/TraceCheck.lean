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
import SubstrateFormal.Authz.AuthzModel
import SubstrateFormal.Leases.LeaseModel
import Cli.Authz
import Cli.Egress
import Cli.ImageCache
import Cli.Jail
import Cli.ObjectStore
import Cli.Privilege
import Cli.WorkerService

/-!
# Trace checker CLI

Usage:
  trace_check leases [--mode current|fixed] [--check-no-orphan] <trace.ndjson>
  trace_check authz <queries.ndjson>
  trace_check authz-ext <queries.ndjson>
  trace_check egress <queries.ndjson>
  trace_check imagecache <queries.ndjson>
  trace_check jail <trace.ndjson>
  trace_check objectstore <queries.ndjson>
  trace_check privilege <queries.ndjson>
  trace_check workerservice <queries.ndjson>
-/

open Lean (Json)

namespace TraceCheck

private def checkAllowedKeys (j : Json) (allowed : List String) : Except String Unit := do
  let obj ← j.getObj?
  for (k, _) in obj.toList do
    if !allowed.contains k then
      throw s!"unknown field {k}"

private def getNonEmptyStr (j : Json) (field : String) : Except String String := do
  let v ← j.getObjVal? field
  let s ← v.getStr?.mapError (fun msg => s!"{field}: {msg}")
  if s.isEmpty then
    throw s!"{field}: must not be empty"
  return s

private def getBool (j : Json) (field : String) : Except String Bool := do
  let v ← j.getObjVal? field
  match v with
  | .null => .error s!"{field}: must not be null"
  | _ => v.getBool?.mapError (fun msg => s!"{field}: {msg}")

private def getStrListOpt (j : Json) (field : String) : Except String (Option (List String)) := do
  let _ ← j.getObj?
  match j.getObjVal? field with
  | .error _ => return none
  | .ok .null => throw "must not be null"
  | .ok v =>
      let arr ← v.getArr?
      let mut out : List String := []
      for item in arr do
        let s ← item.getStr?
        if s.isEmpty then
          throw "entries must not be empty"
        if out.contains s then
          throw s!"duplicate entry {s}"
        out := s :: out
      return some out.reverse

private def hasNoDups (xs : List String) : Bool :=
  xs.eraseDups.length == xs.length

private def sameUniqueSet (a b : List String) : Bool :=
  hasNoDups a && hasNoDups b && a.all (fun x => b.contains x) && b.all (fun x => a.contains x)

private def isBlankLine (s : String) : Bool :=
  s.toList.all Char.isWhitespace

/-! ## Lease trace checking -/

section Leases

open SubstrateFormal.Leases

private structure LeaseOpts where
  mode : String := "current"
  cfg : Config := currentConfig
  checkNoOrphan : Bool := false
  path : Option String := none

private def parseLeaseArgs : List String → LeaseOpts → Except String LeaseOpts
  | [], opts =>
      match opts.path with
      | some _ => .ok opts
      | none => .error "missing <trace.ndjson> path"
  | "--mode" :: "current" :: rest, opts =>
      parseLeaseArgs rest { opts with mode := "current", cfg := currentConfig }
  | "--mode" :: "fixed" :: rest, opts =>
      parseLeaseArgs rest { opts with mode := "fixed", cfg := fixedConfig }
  | "--mode" :: other :: _, _ =>
      .error s!"unknown --mode {other} (expected current or fixed)"
  | ["--mode"], _ =>
      .error "--mode requires a value (current or fixed)"
  | "--check-no-orphan" :: rest, opts =>
      parseLeaseArgs rest { opts with checkNoOrphan := true }
  | arg :: rest, opts =>
      if arg.isEmpty then
        .error "empty <trace.ndjson> path"
      else if arg.startsWith "-" then
        .error s!"unknown flag {arg}"
      else
        match opts.path with
        | some _ => .error s!"unexpected extra argument {arg}"
        | none => parseLeaseArgs rest { opts with path := some arg }

private def commonLeaseKeys : List String :=
  ["op", "expect_held", "expect_specs"]

private def parseLeaseAction (j : Json) : Except String (Action String) := do
  let op ← getNonEmptyStr j "op"
  match op with
  | "prepare_start" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["lease_id", "image"])
      return .prepareStart (← getNonEmptyStr j "lease_id") (← getNonEmptyStr j "image")
  | "prepare_ok" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["lease_id", "image"])
      return .prepareOk (← getNonEmptyStr j "lease_id") (← getNonEmptyStr j "image")
  | "prepare_timeout" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["lease_id", "image", "already_held", "compensate_ok"])
      return .prepareTimeout
        (← getNonEmptyStr j "lease_id")
        (← getNonEmptyStr j "image")
        (← getBool j "already_held")
        (← getBool j "compensate_ok")
  | "prepare_late_complete" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["lease_id", "image"])
      return .prepareLateComplete (← getNonEmptyStr j "lease_id") (← getNonEmptyStr j "image")
  | "prepare_late_abort" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["lease_id"])
      return .prepareLateAbort (← getNonEmptyStr j "lease_id")
  | "write_spec" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["lease_id", "image"])
      return .writeSpec (← getNonEmptyStr j "lease_id") (← getNonEmptyStr j "image")
  | "abort_prepare_ok" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["lease_id"])
      return .abortPrepareOk (← getNonEmptyStr j "lease_id")
  | "abort_prepare_fail" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["lease_id"])
      return .abortPrepareFail (← getNonEmptyStr j "lease_id")
  | "start_worker" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["lease_id", "image"])
      return .startWorker (← getNonEmptyStr j "lease_id") (← getNonEmptyStr j "image")
  | "stop_worker" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["lease_id"])
      return .stopWorker (← getNonEmptyStr j "lease_id")
  | "release_ok" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["lease_id"])
      return .releaseOk (← getNonEmptyStr j "lease_id")
  | "release_fail" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["lease_id"])
      return .releaseFail (← getNonEmptyStr j "lease_id")
  | "release_no_spec" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["lease_id"])
      return .releaseNoSpec (← getNonEmptyStr j "lease_id")
  | "remove_spec" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["lease_id"])
      return .removeSpec (← getNonEmptyStr j "lease_id")
  | "reconcile" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["trigger", "active_leases"])
      match ← getNonEmptyStr j "trigger" with
      | "socket_replaced" => return .reconcile .socketReplaced
      | "periodic" => return .reconcile .periodic
      | other => .error s!"unknown reconcile trigger {other}"
  | "idle_timer" =>
      checkAllowedKeys j (commonLeaseKeys ++ ["image"])
      return .idleTimer (← getNonEmptyStr j "image")
  | other => .error s!"unknown op {other}"

def runLeases (args : List String) : IO UInt32 := do
  let opts ← match parseLeaseArgs args {} with
    | .ok o => pure o
    | .error msg =>
        IO.eprintln s!"trace_check leases: {msg}"
        return 2
  let path := opts.path.getD ""
  let lines ← try
      IO.FS.lines path
    catch e =>
      IO.eprintln s!"trace_check leases: reading {path}: {e}"
      return 1
  let mut state : State String := initState String
  let mut lineNo : Nat := 0
  let mut events : Nat := 0
  for raw in lines do
    lineNo := lineNo + 1
    if isBlankLine raw then
      continue
    events := events + 1
    let j ← match Json.parse raw with
      | .ok v => pure v
      | .error msg =>
          IO.eprintln s!"{path}:{lineNo}: invalid JSON: {msg}"
          return 1
    let act ← match parseLeaseAction j with
      | .ok a => pure a
      | .error msg =>
          IO.eprintln s!"{path}:{lineNo}: {msg}"
          return 1
    if let .reconcile _ := act then
      match getStrListOpt j "active_leases" with
      | .error msg =>
          IO.eprintln s!"{path}:{lineNo}: active_leases: {msg}"
          return 1
      | .ok (some active) =>
          let modelSpecs := state.specs.map LeaseEntry.leaseId
          if !sameUniqueSet active modelSpecs then
            IO.eprintln s!"{path}:{lineNo}: reconcile active_leases {active} != model specs {modelSpecs}"
            return 1
      | .ok none => pure ()
    match step opts.cfg state act with
    | .error msg =>
        IO.eprintln s!"{path}:{lineNo}: mode={opts.mode}: {msg}"
        return 1
    | .ok next =>
        state := next
    if !checkLiveSafety state then
      IO.eprintln s!"{path}:{lineNo}: mode={opts.mode}: live-actor safety invariant violated"
      return 1
    if opts.mode == "fixed" && !checkAllTracked state then
      let orphans := (orphanLeases state).map LeaseEntry.leaseId
      IO.eprintln s!"{path}:{lineNo}: mode=fixed: untracked plugin lease(s): {orphans}"
      return 1
    match getStrListOpt j "expect_held" with
    | .error msg =>
        IO.eprintln s!"{path}:{lineNo}: expect_held: {msg}"
        return 1
    | .ok (some want) =>
        let got := state.pluginLeases.map LeaseEntry.leaseId
        if !sameUniqueSet want got then
          IO.eprintln s!"{path}:{lineNo}: mode={opts.mode}: held leases {got} != observed {want}"
          return 1
    | .ok none => pure ()
    match getStrListOpt j "expect_specs" with
    | .error msg =>
        IO.eprintln s!"{path}:{lineNo}: expect_specs: {msg}"
        return 1
    | .ok (some want) =>
        let got := state.specs.map LeaseEntry.leaseId
        if !sameUniqueSet want got then
          IO.eprintln s!"{path}:{lineNo}: mode={opts.mode}: spec leases {got} != observed {want}"
          return 1
    | .ok none => pure ()
  if events == 0 then
    IO.eprintln s!"{path}: empty trace"
    return 1
  if opts.checkNoOrphan then
    let orphans := (orphanLeases state).map LeaseEntry.leaseId
    if !orphans.isEmpty then
      IO.eprintln s!"{path}: mode={opts.mode}: orphan plugin lease(s) at end of trace: {orphans}"
      return 1
  IO.println s!"ok: {path} ({events} events, mode={opts.mode})"
  return 0

end Leases

/-! ## Authz query evaluation -/

section Authz

open SubstrateFormal.Authz

private def splitColon (s : String) : Except String (String × String) :=
  match s.splitOn ":" with
  | [] | [_] => .error s!"expected type:id, got {s}"
  | t :: rest =>
      let id := String.intercalate ":" rest
      if t.isEmpty || id.isEmpty then
        .error s!"expected non-empty type and id, got {s}"
      else
        .ok (t, id)

private def addTuple (g : Graph String) (j : Json) : Except String (Graph String) := do
  checkAllowedKeys j ["user", "relation", "object"]
  let (ut, uid) ← splitColon (← getNonEmptyStr j "user")
  let rel ← getNonEmptyStr j "relation"
  let (ot, oid) ← splitColon (← getNonEmptyStr j "object")
  match ot, rel, ut with
  | "global", "owner", "user" => return { g with globalRoles := (uid, .owner, oid) :: g.globalRoles }
  | "global", "viewer", "user" => return { g with globalRoles := (uid, .viewer, oid) :: g.globalRoles }
  | "global", "controller", "user" => return { g with globalRoles := (uid, .controller, oid) :: g.globalRoles }
  | "global", "egress_gateway", "user" => return { g with globalRoles := (uid, .egressGateway, oid) :: g.globalRoles }
  | "global", "ingress_router", "user" => return { g with globalRoles := (uid, .ingressRouter, oid) :: g.globalRoles }
  | "global", "api_server_sidecar", "user" => return { g with globalRoles := (uid, .apiServerSidecar, oid) :: g.globalRoles }
  | "atespace", "owner", "user" => return { g with atespaceRoles := (uid, .owner, oid) :: g.atespaceRoles }
  | "atespace", "editor", "user" => return { g with atespaceRoles := (uid, .editor, oid) :: g.atespaceRoles }
  | "atespace", "viewer", "user" => return { g with atespaceRoles := (uid, .viewer, oid) :: g.atespaceRoles }
  | "actor", "can_resume", "user" => return { g with actorDirect := (uid, .canResume, oid) :: g.actorDirect }
  | "actor", "can_suspend", "user" => return { g with actorDirect := (uid, .canSuspend, oid) :: g.actorDirect }
  | "actor", "can_revert", "user" => return { g with actorDirect := (uid, .canRevert, oid) :: g.actorDirect }
  | "worker", "parent_global", "global" => return { g with workerParentGlobal := (oid, uid) :: g.workerParentGlobal }
  | "csi_driver", "parent_global", "global" => return { g with csiDriverParentGlobal := (oid, uid) :: g.csiDriverParentGlobal }
  | "external_volume_class", "parent_global", "global" => return { g with extVolClassParentGlobal := (oid, uid) :: g.extVolClassParentGlobal }
  | "atespace", "parent_global", "global" => return { g with atespaceParentGlobal := (oid, uid) :: g.atespaceParentGlobal }
  | "actor_template", "parent_atespace", "atespace" => return { g with actorTemplateParentAtespace := (oid, uid) :: g.actorTemplateParentAtespace }
  | "tag", "parent_atespace", "atespace" => return { g with tagParentAtespace := (oid, uid) :: g.tagParentAtespace }
  | "external_volume", "parent_atespace", "atespace" => return { g with extVolParentAtespace := (oid, uid) :: g.extVolParentAtespace }
  | "actor", "parent_atespace", "atespace" => return { g with actorParentAtespace := (oid, uid) :: g.actorParentAtespace }
  | "worker", "host_node", "node" => return { g with workerHostNode := (oid, uid) :: g.workerHostNode }
  | "actor", "scheduled_worker", "worker" => return { g with actorScheduledWorker := (oid, uid) :: g.actorScheduledWorker }
  | _, _, _ => .error s!"unsupported tuple ({ut}:{uid}, {rel}, {ot}:{oid})"

private def parseTarget (ot oid rel : String) : Except String (CheckTarget String) :=
  match allPermissions.find? (fun p => p.objType.name == ot && p.relName == rel) with
  | some (.worker r) => .ok (.worker oid r)
  | some (.global r) => .ok (.global oid r)
  | some (.csiDriver r) => .ok (.csiDriver oid r)
  | some (.externalVolumeClass r) => .ok (.externalVolumeClass oid r)
  | some (.atespace r) => .ok (.atespace oid r)
  | some (.actorTemplate r) => .ok (.actorTemplate oid r)
  | some (.tag r) => .ok (.tag oid r)
  | some (.externalVolume r) => .ok (.externalVolume oid r)
  | some (.actor r) => .ok (.actor oid r)
  | none => .error s!"unknown permission {ot}#{rel}"

private def evalAuthzLine (j : Json) : Except String Bool := do
  checkAllowedKeys j ["user", "relation", "object", "tuples"]
  let (pt, pid) ← splitColon (← getNonEmptyStr j "user")
  let p : Principal String ← match pt with
    | "user" => .ok (.user pid)
    | "node" => .ok (.node pid)
    | _ => .error s!"unsupported principal type {pt}"
  let (ot, oid) ← splitColon (← getNonEmptyStr j "object")
  let rel ← getNonEmptyStr j "relation"
  let target ← parseTarget ot oid rel
  let tuplesArr ← (← j.getObjVal? "tuples").getArr?
  let mut g : Graph String := {}
  for tj in tuplesArr do
    g ← addTuple g tj
  return eval g p target

def runAuthz (args : List String) : IO UInt32 := do
  let path ← match args with
    | [p] =>
        if p.isEmpty || p.startsWith "-" then
          IO.eprintln "usage: trace_check authz <queries.ndjson>"
          return 2
        pure p
    | _ =>
        IO.eprintln "usage: trace_check authz <queries.ndjson>"
        return 2
  let lines ← try
      IO.FS.lines path
    catch e =>
      IO.eprintln s!"trace_check authz: reading {path}: {e}"
      return 1
  let mut lineNo : Nat := 0
  let mut out : Array String := #[]
  for raw in lines do
    lineNo := lineNo + 1
    if isBlankLine raw then
      continue
    let res := Json.parse raw >>= evalAuthzLine
    match res with
    | .error msg =>
        IO.eprintln s!"{path}:{lineNo}: {msg}"
        return 1
    | .ok allowed =>
        out := out.push (Json.mkObj [("allowed", .bool allowed)]).compress
  if out.isEmpty then
    IO.eprintln s!"{path}: empty query file"
    return 1
  IO.print (String.intercalate "\n" out.toList ++ "\n")
  return 0

end Authz

end TraceCheck

def main (args : List String) : IO UInt32 := do
  match args with
  | "leases" :: rest => TraceCheck.runLeases rest
  | "authz" :: rest => TraceCheck.runAuthz rest
  | "authz-ext" :: rest => Cli.Authz.runOracle rest
  | "egress" :: rest => Cli.Egress.runOracle rest
  | "imagecache" :: rest => Cli.ImageCache.runOracle rest
  | "jail" :: rest => Cli.Jail.runOracle rest
  | "objectstore" :: rest => Cli.ObjectStore.runOracle rest
  | "privilege" :: rest => Cli.Privilege.runOracle rest
  | "workerservice" :: rest => Cli.WorkerService.runOracle rest
  | _ =>
      IO.eprintln "usage: trace_check leases [--mode current|fixed] [--check-no-orphan] <trace.ndjson>"
      IO.eprintln "       trace_check jail <trace.ndjson>"
      IO.eprintln "       trace_check <authz|authz-ext|egress|imagecache|objectstore|privilege|workerservice> <queries.ndjson>"
      return 2
