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
import SubstrateFormal.Authz.AuthzExtModel

/-!
# Extended authorization golden table and differential oracle CLI

Exports `Cli.Authz.renderTable` (for `rl_authz_ext.golden.json`) and
`Cli.Authz.runOracle` (for `trace_check authz-ext <queries.ndjson>`).

Supported NDJSON query operations:
- `encode`: `{"op":"encode","encoder":"<name>","a":"..."}` (or with `"b":"..."`
  for two-argument encoders `atespaced_id`, `actor`, `actor_template`, `tag`,
  `external_volume`; no `a`/`b` for `global_root`). Empty strings are allowed;
  `null` is rejected.
- `contextual_tuples`: `{"op":"contextual_tuples","object":"..."}`.
- `scope_key`: `{"op":"scope_key","kind":"mtls"|"jwt","user_id":"...","relation":"...","object":"..."}`.
- `authz`: `{"op":"authz","user":"type:id","relation":"...","object":"type:id","tuples":[...]}`
  with optional `auth_kind` (`"mtls"` or `"jwt"`), `bootstrap_owners` (list of
  IDs matching the `id` part of `user:<id>`), and `system_principals` (list of
  `{"id":"...","role":"..."}`, also matching the `id` part of `user:<id>`).
  When `auth_kind` is provided for a `user:` principal, contextual grants are
  applied via `withContextualGrants` on `"root"`.
- `authz_raw`: `{"op":"authz_raw","principal_type":"user"|"node","principal_id":"...","relation":"...","object":"type:id","tuples":[...]}`
  where each tuple is `{"user_type":"user"|"node"|"worker","user_id":"...","relation":"...","object":"type:id"}`,
  plus optional `auth_kind`, `bootstrap_owners`, and `system_principals` taking
  raw unencoded user IDs. Encodes `user` IDs with Lean's `formatUser` and
  `worker` IDs with `workerObject`, and appends Lean's `contextualTuples object`
  so callers do not rely on Go's encoding or contextual-tuple helpers.

All JSON objects reject unknown keys and `null` field values. Output is buffered
and printed only after every line succeeds. Empty files and invalid lines fail
with exit code `1` and empty stdout; invalid CLI arguments fail with exit code
`2`.
-/

open Lean (Json)

namespace Cli.Authz

open SubstrateFormal.Authz

/-! ## Shared JSON helpers -/

private def tupleToJson (tk : TupleKey) : Json :=
  Json.mkObj
    [ ("user", .str tk.user)
    , ("relation", .str tk.relation)
    , ("object", .str tk.object) ]

private def checkAllowedKeys (j : Json) (allowed : List String) : Except String Unit := do
  let obj ← j.getObj?
  for (k, v) in obj.toList do
    if !allowed.contains k then
      throw s!"unknown field {k}"
    if v == .null then
      throw s!"{k}: must not be null"

private def getStr (j : Json) (field : String) : Except String String := do
  let v ← j.getObjVal? field
  match v with
  | .null => .error s!"{field}: must not be null"
  | _ => v.getStr?.mapError (fun msg => s!"{field}: {msg}")

private def getNonEmptyStr (j : Json) (field : String) : Except String String := do
  let s ← getStr j field
  if s.isEmpty then
    throw s!"{field}: must not be empty"
  return s

private def getStrOpt (j : Json) (field : String) : Except String (Option String) := do
  let _ ← j.getObj?
  match j.getObjVal? field with
  | .error _ => return none
  | .ok .null => throw s!"{field}: must not be null"
  | .ok v =>
      let s ← v.getStr?.mapError (fun msg => s!"{field}: {msg}")
      return some s

private def getArr (j : Json) (field : String) : Except String (Array Json) := do
  let v ← j.getObjVal? field
  match v with
  | .null => .error s!"{field}: must not be null"
  | _ => v.getArr?.mapError (fun msg => s!"{field}: {msg}")

private def getArrOpt (j : Json) (field : String) : Except String (Option (Array Json)) := do
  let _ ← j.getObj?
  match j.getObjVal? field with
  | .error _ => return none
  | .ok .null => throw s!"{field}: must not be null"
  | .ok v =>
      let arr ← v.getArr?.mapError (fun msg => s!"{field}: {msg}")
      return some arr

private def parseAuthKind : String → Except String AuthKind
  | "mtls" => .ok .mtls
  | "jwt" => .ok .jwt
  | other => .error s!"unknown auth kind {other} (expected mtls or jwt)"

private def parseGlobalRole : String → Except String GlobalRole
  | "owner" => .ok .owner
  | "viewer" => .ok .viewer
  | "controller" => .ok .controller
  | "egress_gateway" => .ok .egressGateway
  | "ingress_router" => .ok .ingressRouter
  | "api_server_sidecar" => .ok .apiServerSidecar
  | other => .error s!"unknown global role {other}"

private def isBlankLine (s : String) : Bool :=
  s.toList.all Char.isWhitespace

/-! ## Golden table rendering -/

private def sampleSingleInputs : List String :=
  [ ""
  , "alice"
  , "team-a"
  , "system:serviceaccount:ate-system:ate-client"
  , "spiffe://cluster.local/ns/ate-system/sa/atenet-egress"
  , "user:alice"
  , "user:user:alice"
  , "%"
  , ":"
  , "#"
  , " "
  , "*"
  , "/"
  , "%25"
  , "%3A"
  , "%23"
  , "%20"
  , "%2A"
  , "%2F"
  , "%2f"
  , "a%b:c#d e*f/g"
  , " alice "
  , scopeProbeSuffix
  , "a\tb\nc\r"
  , "nul\x00byte"
  , "nbsp\u00a0x"
  , "caf\u00e9-\u65e5\u672c"
  , "a/b/c"
  , "global:root" ]

private def samplePairInputs : List (String × String) :=
  [ ("", "")
  , ("", "actor-1")
  , ("team-a", "")
  , ("team-a", "actor-1")
  , ("team-a/mid", "leaf")
  , ("team-a", "mid/leaf")
  , ("team-a%2Fmid", "leaf")
  , ("team-a", "mid%2Fleaf")
  , ("team-a", scopeProbeSuffix)
  , (scopeProbeSuffix, "actor-1")
  , ("ns:1#x y*z%", "nm/2:3#4 5*6%")
  , ("%", "%25")
  , ("/", "/")
  , ("caf\u00e9", "v\u00a01")
  , ("a\x00b", "c\nd") ]

private def mkEncRow (encoder a b encoded : String) (roundTrip : Bool) : Json :=
  Json.mkObj
    [ ("encoder", .str encoder)
    , ("a", .str a)
    , ("b", .str b)
    , ("encoded", .str encoded)
    , ("round_trip", .bool roundTrip) ]

private def renderEncodingCases : List Json :=
  let rootRow :=
    mkEncRow "global_root" "" "" globalRootObject
      (decodeResource globalRootObject == some .globalRoot)
  let unarySpecs : List (String × (String → EncodedResource)) :=
    [ ("format_user", .user)
    , ("atespace", .atespace)
    , ("worker", .worker)
    , ("csi_driver", .csiDriver)
    , ("external_volume_class", .externalVolumeClass) ]
  let unaryRows := unarySpecs.flatMap (fun (name, mk) =>
    sampleSingleInputs.map (fun a =>
      let r := mk a
      let enc := encodeResource r
      mkEncRow name a "" enc (decodeResource enc == some r)))
  let idRows := samplePairInputs.map (fun (a, b) =>
    let enc := atespacedID a b
    mkEncRow "atespaced_id" a b enc (decodeAtespacedID enc == some (a, b)))
  let binarySpecs : List (String × (String → String → EncodedResource)) :=
    [ ("actor", .actor)
    , ("actor_template", .actorTemplate)
    , ("tag", .tag)
    , ("external_volume", .externalVolume) ]
  let binaryRows := binarySpecs.flatMap (fun (name, mk) =>
    samplePairInputs.map (fun (a, b) =>
      let r := mk a b
      let enc := encodeResource r
      mkEncRow name a b enc (decodeResource enc == some r)))
  rootRow :: (unaryRows ++ idRows ++ binaryRows)

private def sampleContextualObjects : List String :=
  [ ""
  , globalRootObject
  , "global:other"
  , "user:alice"
  , "node:n-1"
  , "atespace"
  , "atespace:"
  , atespaceObject "team-a"
  , atespaceObject "team-a/sub:1"
  , workerObject "w-1"
  , csiDriverObject "csi/1"
  , externalVolumeClassObject "evc:1"
  , "actor"
  , "actor:"
  , "actor:noslash"
  , "actor:/name"
  , "actor:team-a/"
  , "actor:team-a/mid/leaf"
  , actorObject "team-a" "actor-1"
  , actorObject "team-a/mid" "leaf"
  , actorObject "team-a" "mid/leaf"
  , actorObject "team-a" scopeProbeSuffix
  , actorTemplateObject "team-a" "tmpl-1"
  , tagObject "team-a:1" "v/1"
  , externalVolumeObject "team-a" "vol-1"
  , "unknown:team-a/x" ]

private def renderContextualCases : List Json :=
  sampleContextualObjects.map (fun obj =>
    Json.mkObj
      [ ("object", .str obj)
      , ("tuples", .arr ((contextualTuples obj).map tupleToJson).toArray) ])

private def sampleScopeKeyInputs : List (AuthKind × String × String × String) :=
  let users :=
    [ "alice"
    , "spiffe://cluster.local/ns/ate-system/sa/atenet-egress"
    , "a:b"
    , "a%3Ab"
    , "*" ]
  let targets : List (String × String) :=
    [ ("can_list_atespaces", globalRootObject)
    , ("can_list_atespaces", "global:other")
    , ("can_get", atespaceObject "team-a")
    , ("can_get", atespaceObject "team-a/sub")
    , ("can_get", workerObject "w-1")
    , ("can_get", workerObject scopeProbeSuffix)
    , ("can_get", "worker:w/1")
    , ("can_get", actorObject "team-a" "actor-1")
    , ("can_get", actorObject "team-a/mid" "leaf")
    , ("can_get", actorObject "team-a" "mid/leaf")
    , ("can_resume", actorObject "team-a" scopeProbeSuffix)
    , ("can_mint_worker_actor_credential", actorObject "team-a" "actor-1")
    , ("host_node", actorObject "team-a" "actor-1")
    , ("can_use_template", actorTemplateObject "team-a" "tmpl-1")
    , ("can_use_tag", tagObject "team-a" "v1")
    , ("can_get", csiDriverObject "csi-1")
    , ("can_get", externalVolumeClassObject "evc-1")
    , ("can_get", externalVolumeObject "team-a" "vol-1")
    , ("can_get", "actor:team-a/mid/leaf")
    , ("can_get", "atespace:team-a/raw") ]
  [AuthKind.mtls, AuthKind.jwt].flatMap (fun kind =>
    users.flatMap (fun uid =>
      targets.map (fun (rel, obj) => (kind, uid, rel, obj))))

private def renderScopeKeyCases : List Json :=
  sampleScopeKeyInputs.map (fun (kind, uid, rel, obj) =>
    let (cached, scopeObj, exact) :=
      match scopeCanonicalObject rel obj with
      | none => (false, "", false)
      | some (so, ex) => (true, so, ex)
    let sk := mkScopeCheckKey kind uid rel scopeObj
    Json.mkObj
      [ ("kind", .str kind.name)
      , ("user_id", .str uid)
      , ("relation", .str rel)
      , ("object", .str obj)
      , ("cached", .bool cached)
      , ("exact", .bool exact)
      , ("key_kind", .str sk.kind.name)
      , ("key_user", .str sk.user)
      , ("key_relation", .str sk.relation)
      , ("key_scope_obj", .str sk.scopeObj) ])

/-- Renders `cmd/ateapi/internal/authz/testdata/rl_authz_ext.golden.json`. -/
def renderTable : String :=
  let root := Json.mkObj
    [ ("schema_version", .num 1)
    , ("fga_schema_version", .str generatedFgaModel.schemaVersion)
    , ("fga_type_count", .num generatedFgaModel.types.length)
    , ("fga_relation_count", .num generatedFgaModel.relations.length)
    , ("fga_max_depth", .num generatedFgaMaxDepth)
    , ("encoding_cases", .arr renderEncodingCases.toArray)
    , ("contextual_tuple_cases", .arr renderContextualCases.toArray)
    , ("scope_key_cases", .arr renderScopeKeyCases.toArray) ]
  root.pretty 2 ++ "\n"

/-! ## NDJSON differential oracle (`trace_check authz-ext <file.ndjson>`) -/

private def evalEncode (j : Json) : Except String Json := do
  let enc ← getNonEmptyStr j "encoder"
  match enc with
  | "global_root" =>
      checkAllowedKeys j ["op", "encoder"]
      return Json.mkObj
        [ ("encoded", .str globalRootObject)
        , ("round_trip", .bool (decodeResource globalRootObject == some .globalRoot)) ]
  | "format_user" =>
      checkAllowedKeys j ["op", "encoder", "a"]
      let a ← getStr j "a"
      let s := formatUser a
      return Json.mkObj
        [ ("encoded", .str s)
        , ("round_trip", .bool (decodeResource s == some (.user a))) ]
  | "atespace" =>
      checkAllowedKeys j ["op", "encoder", "a"]
      let a ← getStr j "a"
      let s := atespaceObject a
      return Json.mkObj
        [ ("encoded", .str s)
        , ("round_trip", .bool (decodeResource s == some (.atespace a))) ]
  | "worker" =>
      checkAllowedKeys j ["op", "encoder", "a"]
      let a ← getStr j "a"
      let s := workerObject a
      return Json.mkObj
        [ ("encoded", .str s)
        , ("round_trip", .bool (decodeResource s == some (.worker a))) ]
  | "csi_driver" =>
      checkAllowedKeys j ["op", "encoder", "a"]
      let a ← getStr j "a"
      let s := csiDriverObject a
      return Json.mkObj
        [ ("encoded", .str s)
        , ("round_trip", .bool (decodeResource s == some (.csiDriver a))) ]
  | "external_volume_class" =>
      checkAllowedKeys j ["op", "encoder", "a"]
      let a ← getStr j "a"
      let s := externalVolumeClassObject a
      return Json.mkObj
        [ ("encoded", .str s)
        , ("round_trip", .bool (decodeResource s == some (.externalVolumeClass a))) ]
  | "atespaced_id" =>
      checkAllowedKeys j ["op", "encoder", "a", "b"]
      let a ← getStr j "a"
      let b ← getStr j "b"
      let s := atespacedID a b
      return Json.mkObj
        [ ("encoded", .str s)
        , ("round_trip", .bool (decodeAtespacedID s == some (a, b))) ]
  | "actor" =>
      checkAllowedKeys j ["op", "encoder", "a", "b"]
      let a ← getStr j "a"
      let b ← getStr j "b"
      let s := actorObject a b
      return Json.mkObj
        [ ("encoded", .str s)
        , ("round_trip", .bool (decodeResource s == some (.actor a b))) ]
  | "actor_template" =>
      checkAllowedKeys j ["op", "encoder", "a", "b"]
      let a ← getStr j "a"
      let b ← getStr j "b"
      let s := actorTemplateObject a b
      return Json.mkObj
        [ ("encoded", .str s)
        , ("round_trip", .bool (decodeResource s == some (.actorTemplate a b))) ]
  | "tag" =>
      checkAllowedKeys j ["op", "encoder", "a", "b"]
      let a ← getStr j "a"
      let b ← getStr j "b"
      let s := tagObject a b
      return Json.mkObj
        [ ("encoded", .str s)
        , ("round_trip", .bool (decodeResource s == some (.tag a b))) ]
  | "external_volume" =>
      checkAllowedKeys j ["op", "encoder", "a", "b"]
      let a ← getStr j "a"
      let b ← getStr j "b"
      let s := externalVolumeObject a b
      return Json.mkObj
        [ ("encoded", .str s)
        , ("round_trip", .bool (decodeResource s == some (.externalVolume a b))) ]
  | other => .error s!"unknown encoder {other}"

private def evalContextual (j : Json) : Except String Json := do
  checkAllowedKeys j ["op", "object"]
  let obj ← getStr j "object"
  return Json.mkObj
    [ ("tuples", .arr ((contextualTuples obj).map tupleToJson).toArray) ]

private def evalScopeKey (j : Json) : Except String Json := do
  checkAllowedKeys j ["op", "kind", "user_id", "relation", "object"]
  let kind ← parseAuthKind (← getNonEmptyStr j "kind")
  let uid ← getStr j "user_id"
  let rel ← getStr j "relation"
  let obj ← getStr j "object"
  let (cached, scopeObj, exact) :=
    match scopeCanonicalObject rel obj with
    | none => (false, "", false)
    | some (so, ex) => (true, so, ex)
  let sk := mkScopeCheckKey kind uid rel scopeObj
  return Json.mkObj
    [ ("cached", .bool cached)
    , ("exact", .bool exact)
    , ("key_kind", .str sk.kind.name)
    , ("key_user", .str sk.user)
    , ("key_relation", .str sk.relation)
    , ("key_scope_obj", .str sk.scopeObj) ]

private def splitColon (s : String) : Except String (String × String) :=
  match splitOnce s ':' with
  | none => .error s!"expected type:id, got {s}"
  | some (t, id) =>
      if t.isEmpty || id.isEmpty then
        .error s!"expected non-empty type and id, got {s}"
      else
        .ok (t, id)

private def addTupleParts (g : Graph String) (userStr rel objStr : String) :
    Except String (Graph String) := do
  let (ut, uid) ← splitColon userStr
  let (ot, oid) ← splitColon objStr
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

private def addTuple (g : Graph String) (j : Json) : Except String (Graph String) := do
  checkAllowedKeys j ["user", "relation", "object"]
  let userStr ← getNonEmptyStr j "user"
  let rel ← getNonEmptyStr j "relation"
  let objStr ← getNonEmptyStr j "object"
  addTupleParts g userStr rel objStr

private def addRawTuple (g : Graph String) (j : Json) : Except String (Graph String) := do
  checkAllowedKeys j ["user_type", "user_id", "relation", "object"]
  let ut ← getNonEmptyStr j "user_type"
  let rawId ← getNonEmptyStr j "user_id"
  let userStr ← match ut with
    | "user" => pure (formatUser rawId)
    | "node" => pure ("node:" ++ rawId)
    | "worker" => pure (workerObject rawId)
    | other => throw s!"unsupported raw tuple user_type {other}"
  let rel ← getNonEmptyStr j "relation"
  let objStr ← getNonEmptyStr j "object"
  addTupleParts g userStr rel objStr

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

private def finishAuthz
    (j : Json) (g : Graph String) (p : Principal String)
    (target : CheckTarget String) (mapUserId : String → String) : Except String Json := do
  let kindOpt ← getStrOpt j "auth_kind"
  let bootOpt ← getArrOpt j "bootstrap_owners"
  let sysOpt ← getArrOpt j "system_principals"
  let mut boot : List String := []
  if let some arr := bootOpt then
    for item in arr do
      match item with
      | .null => throw "bootstrap_owners: entries must not be null"
      | _ =>
          let s ← item.getStr?.mapError (fun msg => s!"bootstrap_owners: {msg}")
          if s.isEmpty then
            throw "bootstrap_owners: entries must not be empty"
          boot := mapUserId s :: boot
  let mut sys : List (String × GlobalRole) := []
  if let some arr := sysOpt then
    for item in arr do
      checkAllowedKeys item ["id", "role"]
      let sid ← getNonEmptyStr item "id"
      let role ← parseGlobalRole (← getNonEmptyStr item "role")
      sys := (mapUserId sid, role) :: sys
  let g' ← match p, kindOpt with
    | .user uid, some ks =>
        let kind ← parseAuthKind ks
        pure (withContextualGrants g "root" boot.reverse sys.reverse kind uid)
    | .user _, none =>
        if bootOpt.isSome || sysOpt.isSome then
          throw "auth_kind is required when bootstrap_owners or system_principals is set"
        pure g
    | .node _, some _ =>
        throw "auth_kind is only valid for user principals"
    | .node _, none =>
        if bootOpt.isSome || sysOpt.isSome then
          throw "bootstrap_owners and system_principals are only valid for user principals"
        pure g
  let allowed := eval g' p target
  let fgaAllowed := evalFgaTarget g' p generatedFgaMaxDepth target
  return Json.mkObj
    [ ("allowed", .bool allowed)
    , ("fga_allowed", .bool fgaAllowed) ]

private def evalAuthz (j : Json) : Except String Json := do
  checkAllowedKeys j
    ["op", "user", "relation", "object", "tuples", "auth_kind", "bootstrap_owners", "system_principals"]
  let (pt, pid) ← splitColon (← getNonEmptyStr j "user")
  let p : Principal String ← match pt with
    | "user" => .ok (.user pid)
    | "node" => .ok (.node pid)
    | _ => .error s!"unsupported principal type {pt}"
  let (ot, oid) ← splitColon (← getNonEmptyStr j "object")
  let rel ← getNonEmptyStr j "relation"
  let target ← parseTarget ot oid rel
  let tuplesArr ← getArr j "tuples"
  let mut g : Graph String := {}
  for tj in tuplesArr do
    g ← addTuple g tj
  finishAuthz j g p target id

private def evalAuthzRaw (j : Json) : Except String Json := do
  checkAllowedKeys j
    [ "op", "principal_type", "principal_id", "relation", "object"
    , "tuples", "auth_kind", "bootstrap_owners", "system_principals" ]
  let pt ← getNonEmptyStr j "principal_type"
  let rawPid ← getNonEmptyStr j "principal_id"
  let p : Principal String ← match pt with
    | "user" =>
        let (_, encId) ← splitColon (formatUser rawPid)
        pure (.user encId)
    | "node" => pure (.node rawPid)
    | _ => throw s!"unsupported principal type {pt}"
  let objStr ← getNonEmptyStr j "object"
  let (ot, oid) ← splitColon objStr
  let rel ← getNonEmptyStr j "relation"
  let target ← parseTarget ot oid rel
  let tuplesArr ← getArr j "tuples"
  let mut g : Graph String := {}
  for tj in tuplesArr do
    g ← addRawTuple g tj
  for tk in contextualTuples objStr do
    g ← addTupleParts g tk.user tk.relation tk.object
  finishAuthz j g p target encodeTuple

private def evalLine (j : Json) : Except String Json := do
  let op ← getNonEmptyStr j "op"
  match op with
  | "encode" => evalEncode j
  | "contextual_tuples" => evalContextual j
  | "scope_key" => evalScopeKey j
  | "authz" => evalAuthz j
  | "authz_raw" => evalAuthzRaw j
  | other => .error s!"unknown op {other}"

/-- Entry point for `trace_check authz-ext <queries.ndjson>`. -/
def runOracle (args : List String) : IO UInt32 := do
  let path ← match args with
    | [p] =>
        if p.isEmpty || p.startsWith "-" then
          IO.eprintln s!"trace_check authz-ext: invalid path argument {p}"
          return 2
        pure p
    | _ =>
        IO.eprintln "usage: trace_check authz-ext <queries.ndjson>"
        return 2
  let lines ← try
      IO.FS.lines path
    catch e =>
      IO.eprintln s!"trace_check authz-ext: reading {path}: {e}"
      return 1
  let mut lineNo : Nat := 0
  let mut outputs : Array String := #[]
  for raw in lines do
    lineNo := lineNo + 1
    if isBlankLine raw then
      continue
    match Json.parse raw >>= evalLine with
    | .error msg =>
        IO.eprintln s!"{path}:{lineNo}: {msg}"
        return 1
    | .ok out =>
        outputs := outputs.push out.compress
  if outputs.isEmpty then
    IO.eprintln s!"{path}: empty query file"
    return 1
  IO.print (String.intercalate "\n" outputs.toList ++ "\n")
  return 0

end Cli.Authz
