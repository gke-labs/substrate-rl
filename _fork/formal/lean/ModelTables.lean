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
import Cli.Authz
import Cli.Egress
import Cli.ImageCache
import Cli.Jail
import Cli.ObjectStore
import Cli.Privilege
import Cli.WorkerService

/-!
# Golden conformance table generator

Prints or writes the deterministic JSON conformance tables checked by the Go and
Rust Lean conformance tests.
-/

open Lean (Json)
open SubstrateFormal.Authz

namespace ModelTables

private def rootId : String := "root"
private def spaceA : String := "team-a"
private def spaceB : String := "team-b"
private def actorA1 : String := "team-a/actor-1"
private def actorA2 : String := "team-a/actor-2"
private def actorB1 : String := "team-b/actor-1"

private def sysController : String := "spiffe://cluster.local/ns/ate-system/sa/sys-controller"
private def sysEgress : String := "spiffe://cluster.local/ns/ate-system/sa/sys-egress"
private def sysRouter : String := "spiffe://cluster.local/ns/ate-system/sa/sys-router"
private def sysSidecar : String := "spiffe://cluster.local/ns/ate-system/sa/sys-sidecar"
private def ateletSpiffe : String := "spiffe://cluster.local/ns/ate-system/sa/atelet"

private def bootstrapOwners : List String := ["bootstrap"]

private def systemPrincipals : List (String × GlobalRole) :=
  [ (sysController, .controller)
  , (sysEgress, .egressGateway)
  , (sysRouter, .ingressRouter)
  , (sysSidecar, .apiServerSidecar) ]

/-- Base fixture graph containing stored tuples plus the structural parent
    edges that `contextualTuples` injects at evaluation time. -/
private def fixtureGraph : Graph String :=
  { globalRoles :=
      [ ("g-owner", .owner, rootId)
      , ("g-viewer", .viewer, rootId)
      , ("g-and-a-owner", .owner, rootId) ]
  , atespaceRoles :=
      [ ("a-owner", .owner, spaceA)
      , ("a-editor", .editor, spaceA)
      , ("a-viewer", .viewer, spaceA)
      , ("b-owner", .owner, spaceB)
      , ("b-editor", .editor, spaceB)
      , ("b-viewer", .viewer, spaceB)
      , ("g-and-a-owner", .owner, spaceA) ]
  , actorDirect :=
      [ ("a-resumer", .canResume, actorA1)
      , ("a-suspender", .canSuspend, actorA1)
      , ("a-reverter", .canRevert, actorA1) ]
  , workerParentGlobal := [("w-1", rootId), ("w-2", rootId)]
  , csiDriverParentGlobal := [("csi-1", rootId)]
  , extVolClassParentGlobal := [("evc-1", rootId)]
  , atespaceParentGlobal := [(spaceA, rootId), (spaceB, rootId)]
  , actorTemplateParentAtespace := [("team-a/tmpl-1", spaceA), ("team-b/tmpl-1", spaceB)]
  , tagParentAtespace := [("team-a/tag-1", spaceA), ("team-b/tag-1", spaceB)]
  , extVolParentAtespace := [("team-a/vol-1", spaceA), ("team-b/vol-1", spaceB)]
  , actorParentAtespace := [(actorA1, spaceA), (actorA2, spaceA), (actorB1, spaceB)]
  , workerHostNode := [("w-1", "node-1"), ("w-2", "node-2")]
  , actorScheduledWorker := [(actorA1, "w-1")] }

private def tupleJson (user rel obj : String) : Json :=
  Json.mkObj [("user", .str user), ("relation", .str rel), ("object", .str obj)]

/-- Non-structural tuples stored in OpenFGA by the Go conformance test.
    Structural parent edges are omitted because `Authorizer.checkRaw` and the
    raw OpenFGA check supply them through `contextualTuples`. -/
private def storedTuplesJson : List Json :=
  (fixtureGraph.globalRoles.map fun (u, r, gid) =>
    tupleJson ("user:" ++ u) r.name ("global:" ++ gid))
  ++ (fixtureGraph.atespaceRoles.map fun (u, r, s) =>
    tupleJson ("user:" ++ u) r.name ("atespace:" ++ s))
  ++ (fixtureGraph.actorDirect.map fun (u, r, a) =>
    tupleJson ("user:" ++ u) r.name ("actor:" ++ a))
  ++ (fixtureGraph.workerHostNode.map fun (w, n) =>
    tupleJson ("node:" ++ n) "host_node" ("worker:" ++ w))
  ++ (fixtureGraph.actorScheduledWorker.map fun (a, w) =>
    tupleJson ("worker:" ++ w) "scheduled_worker" ("actor:" ++ a))

private structure PrincipalCase where
  label : String
  principal : Principal String
  authKind : Option AuthKind

private def principals : List PrincipalCase :=
  [ ⟨"anon", .user "anon", some .jwt⟩
  , ⟨"global_owner", .user "g-owner", some .jwt⟩
  , ⟨"global_viewer", .user "g-viewer", some .jwt⟩
  , ⟨"bootstrap_owner", .user "bootstrap", some .jwt⟩
  , ⟨"global_and_a_owner", .user "g-and-a-owner", some .jwt⟩
  , ⟨"controller_mtls", .user sysController, some .mtls⟩
  , ⟨"controller_jwt", .user sysController, some .jwt⟩
  , ⟨"egress_gateway_mtls", .user sysEgress, some .mtls⟩
  , ⟨"egress_gateway_jwt", .user sysEgress, some .jwt⟩
  , ⟨"ingress_router_mtls", .user sysRouter, some .mtls⟩
  , ⟨"ingress_router_jwt", .user sysRouter, some .jwt⟩
  , ⟨"api_server_sidecar_mtls", .user sysSidecar, some .mtls⟩
  , ⟨"api_server_sidecar_jwt", .user sysSidecar, some .jwt⟩
  , ⟨"a_owner", .user "a-owner", some .jwt⟩
  , ⟨"a_editor", .user "a-editor", some .jwt⟩
  , ⟨"a_viewer", .user "a-viewer", some .jwt⟩
  , ⟨"b_owner", .user "b-owner", some .jwt⟩
  , ⟨"b_editor", .user "b-editor", some .jwt⟩
  , ⟨"b_viewer", .user "b-viewer", some .jwt⟩
  , ⟨"a_direct_resume", .user "a-resumer", some .jwt⟩
  , ⟨"a_direct_suspend", .user "a-suspender", some .jwt⟩
  , ⟨"a_direct_revert", .user "a-reverter", some .jwt⟩
  , ⟨"node_host", .node "node-1", none⟩
  , ⟨"node_other", .node "node-2", none⟩ ]

private def targetObject : CheckTarget String → String
  | .worker id _ => "worker:" ++ id
  | .global id _ => "global:" ++ id
  | .csiDriver id _ => "csi_driver:" ++ id
  | .externalVolumeClass id _ => "external_volume_class:" ++ id
  | .atespace id _ => "atespace:" ++ id
  | .actorTemplate id _ => "actor_template:" ++ id
  | .tag id _ => "tag:" ++ id
  | .externalVolume id _ => "external_volume:" ++ id
  | .actor id _ => "actor:" ++ id

/-- `actor-2` precedes `actor-1` so cached runs warm `negScopeCache` on the
    sibling without direct tuples before checking `actor-1`. -/
private def targets : List (CheckTarget String) :=
  (allGlobalRels.map (.global rootId))
  ++ (allWorkerRels.map (.worker "w-1"))
  ++ (allCsiDriverRels.map (.csiDriver "csi-1"))
  ++ (allExternalVolumeClassRels.map (.externalVolumeClass "evc-1"))
  ++ (allAtespaceRels.map (.atespace spaceA))
  ++ (allAtespaceRels.map (.atespace spaceB))
  ++ (allActorTemplateRels.map (.actorTemplate "team-a/tmpl-1"))
  ++ (allActorTemplateRels.map (.actorTemplate "team-b/tmpl-1"))
  ++ (allTagRels.map (.tag "team-a/tag-1"))
  ++ (allTagRels.map (.tag "team-b/tag-1"))
  ++ (allExternalVolumeRels.map (.externalVolume "team-a/vol-1"))
  ++ (allExternalVolumeRels.map (.externalVolume "team-b/vol-1"))
  ++ (allActorRels.map (.actor actorA2))
  ++ (allActorRels.map (.actor actorA1))
  ++ (allActorRels.map (.actor actorB1))

private def authKindStr : Option AuthKind → String
  | some .mtls => "mtls"
  | some .jwt => "jwt"
  | none => ""

private def principalsJson : List Json :=
  principals.map fun pc =>
    let (ptype, pid) := match pc.principal with
      | .user u => ("user", u)
      | .node n => ("node", n)
    Json.mkObj
      [ ("label", .str pc.label)
      , ("type", .str ptype)
      , ("id", .str pid)
      , ("auth_kind", .str (authKindStr pc.authKind)) ]

private def evalPrincipal (pc : PrincipalCase) (t : CheckTarget String) : Bool :=
  let g := match pc.principal, pc.authKind with
    | .user u, some kind =>
        withContextualGrants fixtureGraph rootId bootstrapOwners systemPrincipals kind u
    | _, _ => fixtureGraph
  eval g pc.principal t

private def checksJson : List Json :=
  principals.flatMap fun pc =>
    targets.map fun t =>
      Json.mkObj
        [ ("principal", .str pc.label)
        , ("object", .str (targetObject t))
        , ("relation", .str t.perm.relName)
        , ("allowed", .bool (evalPrincipal pc t)) ]

private def sampleObjectFor : ObjType → String
  | .user => "user:u-1"
  | .node => "node:n-1"
  | .worker => "worker:w-1"
  | .global => globalRootObject
  | .csiDriver => "csi_driver:csi-1"
  | .externalVolumeClass => "external_volume_class:evc-1"
  | .atespace => "atespace:team-a"
  | .actorTemplate => "actor_template:team-a/tmpl-1"
  | .tag => "tag:team-a/tag-1"
  | .externalVolume => "external_volume:team-a/vol-1"
  | .actor => "actor:team-a/actor-1"

private def scopePermissionsJson : List Json :=
  allPermissions.map fun p =>
    let obj := sampleObjectFor p.objType
    let (scopeObj, exact) := match scopeCanonicalObject p.relName obj with
      | some (s, e) => (s, e)
      | none => ("", false)
    Json.mkObj
      [ ("object_type", .str p.objType.name)
      , ("relation", .str p.relName)
      , ("sample_object", .str obj)
      , ("scope_class", .str (scopeClass p).name)
      , ("mode", .str (scopeCacheMode p).name)
      , ("scope_obj", .str scopeObj)
      , ("exact", .bool exact)
      , ("non_scope_cacheable", .bool (isNonScopeCacheable p.objType.name p.relName)) ]

private def scopeEdgeInputs : List (String × String) :=
  [ ("can_create_atespace", "global:other")
  , ("can_get", "atespace:team/a")
  , ("can_get", "atespace:team%2Fa")
  , ("can_get", "worker:" ++ scopeProbeSuffix)
  , ("can_get", "worker:a/b")
  , ("host_node", "worker:w-1")
  , ("host_node", "actor:team-a/actor-1")
  , ("can_update", "actor:team-a/" ++ scopeProbeSuffix)
  , ("can_update", "actor:team-a/sub/name")
  , ("can_update", "actor:no-slash")
  , ("can_update", "actor:/name")
  , ("can_update", "actor:team-a/")
  , ("can_get", "actor_template:team-a/" ++ scopeProbeSuffix)
  , ("can_get", "tag:team-a/" ++ scopeProbeSuffix)
  , ("can_get", "unknown:x")
  , ("can_get", "nocolon")
  , ("can_get", "actor:") ]

private def nonCanRelationsJson : List Json :=
  allNonCanRelations.map fun (ot, rel) =>
    Json.mkObj [("object_type", .str ot.name), ("relation", .str rel)]

private def nonScopeCacheableJson : List Json :=
  nonScopeCacheableRelations.map fun (ot, rel) =>
    Json.mkObj [("object_type", .str ot), ("relation", .str rel)]

private def scopeEdgeCasesJson : List Json :=
  scopeEdgeInputs.map fun (rel, obj) =>
    let (scopeObj, exact) := match scopeCanonicalObject rel obj with
      | some (s, e) => (s, e)
      | none => ("", false)
    let nonScope := match cutFirst obj ':' with
      | some (ot, _) => isNonScopeCacheable ot rel
      | none => false
    Json.mkObj
      [ ("relation", .str rel)
      , ("object", .str obj)
      , ("scope_obj", .str scopeObj)
      , ("exact", .bool exact)
      , ("non_scope_cacheable", .bool nonScope) ]

private def splitTTLCasesJson : List Json :=
  ([0, 1, 2, 3, 10, 61000000, 10000000000] : List Nat).map fun total =>
    let (scopeTTL, iteratorTTL) := splitCacheTTL total
    Json.mkObj
      [ ("total_ns", Lean.toJson total)
      , ("scope_ttl_ns", Lean.toJson scopeTTL)
      , ("iterator_ttl_ns", Lean.toJson iteratorTTL) ]

private def ateletCasesJson : List Json :=
  let callers : List (String × Option (String × AuthKind)) :=
    [ ("none", none)
    , ("atelet_mtls", some (ateletSpiffe, .mtls))
    , ("atelet_jwt", some (ateletSpiffe, .jwt))
    , ("other_mtls", some (sysEgress, .mtls)) ]
  let certs : List (String × CertAuthResult String) :=
    [ ("ok_node1", .ok "node-1")
    , ("ok_node2", .ok "node-2")
    , ("unauthenticated", .unauthenticated)
    , ("permission_denied", .permissionDenied) ]
  let hosts : List (String × Option String) :=
    [ ("none", none), ("node-1", some "node-1"), ("node-2", some "node-2") ]
  [false, true].flatMap fun byNode =>
    [false, true].flatMap fun configured =>
      callers.flatMap fun (cLabel, caller) =>
        certs.flatMap fun (certLabel, cert) =>
          [false, true].flatMap fun validRef =>
            [false, true].flatMap fun locErr =>
              hosts.map fun (hLabel, host) =>
                let inp : AteletInput String :=
                  { ruleAteletByNode := byNode
                  , configuredSpiffeID := if configured then some ateletSpiffe else none
                  , caller := caller
                  , certAuth := cert
                  , validActorRef := validRef
                  , locatorErr := locErr
                  , actorHost := host }
                Json.mkObj
                  [ ("rule_atelet_by_node", .bool byNode)
                  , ("configured", .bool configured)
                  , ("caller", .str cLabel)
                  , ("cert_auth", .str certLabel)
                  , ("valid_actor_ref", .bool validRef)
                  , ("locator_err", .bool locErr)
                  , ("actor_host", .str hLabel)
                  , ("decision", .str (evalAtelet inp).name) ]

private def cacheCasesJson : List Json :=
  let mk (name : String) (acts : List (CacheAction Nat)) (isScope : Bool) : Json :=
    let s := runCache (initCache Nat) acts
    let (hit, stale, payload) :=
      if isScope then
        match scopeGet s 0 with
        | none => (false, false, false)
        | some (pv, allowed) => (true, decide (pv < s.policyVersion), allowed)
      else
        match cacheGet s 0 with
        | none => (false, false, false)
        | some v => (true, decide (v.policyVersion < s.policyVersion), v.payload)
    Json.mkObj
      [ ("name", .str name)
      , ("hit", .bool hit)
      , ("stale", .bool stale)
      , ("payload", .bool payload) ]
  [ mk "iterator_before_invalidate"
      [.startRead 0 0 true, .tick 1, .mutateAndInvalidate, .finishSetIterator 0] false
  , mk "iterator_equal_invalidate"
      [.startRead 0 0 true, .mutateAndInvalidate, .finishSetIterator 0] false
  , mk "iterator_racy_before_invalidate"
      [.startRead 0 0 true, .tick 1, .mutateAndInvalidate, .finishSetIteratorRacy 0] false
  , mk "iterator_after_invalidate"
      [.mutateAndInvalidate, .tick 1, .startRead 0 0 false, .finishSetIterator 0] false
  , mk "iterator_deleted"
      [.mutateAndInvalidate, .tick 1, .startRead 0 0 true, .finishSetIterator 0, .delete 0] false
  , mk "other_before_invalidate_set_after"
      [.startRead 0 0 true, .tick 1, .mutateAndInvalidate, .finishSetOther 0] false
  , mk "scope_stale_gen_put"
      [.startRead 0 0 true, .mutateAndInvalidate, .finishPutScope 0 10] true
  , mk "scope_fresh_gen_live"
      [.mutateAndInvalidate, .startRead 0 0 true, .finishPutScope 0 10, .tick 9] true
  , mk "scope_fresh_gen_negative_live"
      [.mutateAndInvalidate, .startRead 0 0 false, .finishPutScope 0 10, .tick 9] true
  , mk "scope_fresh_gen_expired_at_boundary"
      [.mutateAndInvalidate, .startRead 0 0 true, .finishPutScope 0 10, .tick 10] true
  , mk "scope_missing_invalidate"
      [.startRead 0 0 true, .finishPutScope 0 10, .mutateWithoutInvalidate] true ]

private def renderArray (items : List Json) : String :=
  match items with
  | [] => "[]"
  | _ => "[\n" ++ String.intercalate ",\n" (items.map fun j => "    " ++ j.compress) ++ "\n  ]"

def render : String :=
  let sysObj := Json.mkObj
    [ ("controller", .str sysController)
    , ("egress_gateway", .str sysEgress)
    , ("ingress_router", .str sysRouter)
    , ("api_server_sidecar", .str sysSidecar) ]
  let typesArr := Json.arr (allObjTypes.map (fun t => Json.str t.name)).toArray
  let bootArr := Json.arr (bootstrapOwners.map Json.str).toArray
  String.intercalate "\n"
    [ "{"
    , "  \"schema_version\": 1,"
    , "  \"all_types\": " ++ typesArr.compress ++ ","
    , "  \"non_can_relations\": " ++ renderArray nonCanRelationsJson ++ ","
    , "  \"non_scope_cacheable_relations\": " ++ renderArray nonScopeCacheableJson ++ ","
    , "  \"bootstrap_owners\": " ++ bootArr.compress ++ ","
    , "  \"system_principals\": " ++ sysObj.compress ++ ","
    , "  \"stored_tuples\": " ++ renderArray storedTuplesJson ++ ","
    , "  \"principals\": " ++ renderArray principalsJson ++ ","
    , "  \"scope_permissions\": " ++ renderArray scopePermissionsJson ++ ","
    , "  \"scope_edge_cases\": " ++ renderArray scopeEdgeCasesJson ++ ","
    , "  \"split_ttl_cases\": " ++ renderArray splitTTLCasesJson ++ ","
    , "  \"checks\": " ++ renderArray checksJson ++ ","
    , "  \"atelet_cases\": " ++ renderArray ateletCasesJson ++ ","
    , "  \"cache_cases\": " ++ renderArray cacheCasesJson
    , "}"
    , "" ]

end ModelTables

private def renderNamed (name : String) : Option String :=
  match name with
  | "authz" => some ModelTables.render
  | "authz-ext" => some Cli.Authz.renderTable
  | "egress" => some Cli.Egress.renderTable
  | "imagecache" => some Cli.ImageCache.renderTable
  | "jail" => some Cli.Jail.renderTable
  | "objectstore" => some Cli.ObjectStore.renderTable
  | "privilege" => some Cli.Privilege.renderTable
  | "workerservice" => some Cli.WorkerService.renderTable
  | _ => none

private def printUsage : IO Unit := do
  IO.eprintln "usage: model_tables [output.json]"
  IO.eprintln "       model_tables <authz|authz-ext|egress|imagecache|jail|objectstore|privilege|workerservice> <output.json>"

def main (args : List String) : IO UInt32 := do
  match args with
  | [] =>
      IO.print ModelTables.render
      return 0
  | [outPath] =>
      if outPath.isEmpty || outPath.startsWith "-" then
        printUsage
        return 2
      if (renderNamed outPath).isSome then
        IO.eprintln s!"model_tables: missing output path for table {outPath}"
        printUsage
        return 2
      IO.FS.writeFile outPath ModelTables.render
      return 0
  | [name, outPath] =>
      if outPath.isEmpty || outPath.startsWith "-" then
        printUsage
        return 2
      match renderNamed name with
      | some body =>
          IO.FS.writeFile outPath body
          return 0
      | none =>
          IO.eprintln s!"model_tables: unknown table {name}"
          printUsage
          return 2
  | _ =>
      printUsage
      return 2
