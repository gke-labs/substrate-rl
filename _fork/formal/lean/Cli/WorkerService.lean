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
import SubstrateFormal.WorkerService.WorkerServiceModel

/-!
# WorkerService golden table renderer and NDJSON oracle

Provides:
- `Cli.WorkerService.renderTable`: deterministic JSON conformance table for
  `cmd/ateapi/internal/workerservice/testdata/rl_workerservice_model.golden.json`.
- `Cli.WorkerService.runOracle`: fail-closed NDJSON evaluator for
  `trace_check workerservice <queries.ndjson>`.
-/

namespace Cli.WorkerService

open Lean (Json JsonNumber)
open SubstrateFormal.WorkerService

/-! ## Shared JSON encoding helpers -/

private def optStrToJson : Option String → Json
  | none => .str ""
  | some s => .str s

private def strToOpt (s : String) : Option String :=
  if s.isEmpty then none else some s

private def writeOutcomeName : WriteOutcome → String
  | .ok => "ok"
  | .notFound => "not_found"
  | .conflict => "conflict"
  | .err => "err"

private def leaseOutcomeName : LeaseOutcome → String
  | .acquired => "acquired"
  | .conflict => "conflict"
  | .err => "err"

private def suspendOutcomeName : SuspendOutcome → String
  | .ok => "ok"
  | .failedPrecondition => "failed_precondition"
  | .aborted => "aborted"
  | .notFound => "not_found"
  | .internal => "internal"

private def recheckOutcomeName : RecheckOutcome → String
  | .stillHosted => "still_hosted"
  | .notFound => "not_found"
  | .err => "err"

private def snapshotApplyName : SnapshotApplyOutcome → String
  | .noChange => "no_change"
  | .changed => "changed"
  | .failedPrecondition => "failed_precondition"
  | .invalidArgument => "invalid_argument"

private def podIdRawJson (r : PodIdentityRaw String) : Json :=
  Json.mkObj
    [ ("namespace", optStrToJson r.ns)
    , ("service_account_name", optStrToJson r.serviceAccountName)
    , ("service_account_uid", optStrToJson r.serviceAccountUID)
    , ("pod_name", optStrToJson r.podName)
    , ("pod_uid", optStrToJson r.podUID)
    , ("node_name", optStrToJson r.nodeName)
    , ("node_uid", optStrToJson r.nodeUID) ]

private def podIdExtJson : PodIdExt String → Json
  | .malformed => Json.mkObj [("kind", .str "malformed")]
  | .decoded r => Json.mkObj [("kind", .str "decoded"), ("raw", podIdRawJson r)]

private def leafCertJson (c : LeafCert String) : Json :=
  Json.mkObj
    [ ("verified", .bool c.verified)
    , ("is_ca", .bool c.isCA)
    , ("uris", .arr (c.uris.map optStrToJson).toArray)
    , ("pod_id_exts", .arr (c.podIdExts.map podIdExtJson).toArray) ]

private def callerCtxJson (ctx : CallerContext String) : Json :=
  let base :=
    match ctx.transport with
    | .noPeer => [("transport", Json.str "no_peer")]
    | .nonTLS => [("transport", Json.str "non_tls")]
    | .tlsNoCert => [("transport", Json.str "tls_no_cert")]
    | .tlsCert c => [("transport", Json.str "tls_cert"), ("cert", leafCertJson c)]
  Json.mkObj (base ++ [("bearer_jwt", optStrToJson ctx.bearerJWT)])

private def workerAssignmentJson (wa : WorkerAssignment String) : Json :=
  Json.mkObj
    [ ("worker", optStrToJson wa.worker)
    , ("node_name", optStrToJson wa.nodeName) ]

private def actorJson (a : ActorRecord String) : Json :=
  let base :=
    [ ("uid", Json.str a.uid)
    , ("state", Json.str a.state.name)
    , ("assigned_node", optStrToJson a.assignedNode) ]
  let fields :=
    match a.workerAssignment with
    | none => base
    | some wa => base ++ [("worker_assignment", workerAssignmentJson wa)]
  Json.mkObj fields

private def sandboxEntryJson (e : SandboxEntry String) : Json :=
  Json.mkObj [("sandbox_class", .str e.sandboxClass), ("payload", .str e.payload)]

private def workerJson (w : WorkerRecord String) : Json :=
  Json.mkObj
    [ ("node_name", optStrToJson w.nodeName)
    , ("issued_epoch", .num (JsonNumber.fromNat w.issuedEpoch))
    , ("registered_epoch", .num (JsonNumber.fromNat w.registeredEpoch))
    , ("ips", .arr (w.ips.map Json.str).toArray)
    , ("capacity", optStrToJson w.capacity)
    , ("sandbox_classes", .arr (w.sandboxClasses.map sandboxEntryJson).toArray) ]

private def lookupJson {α : Type} (enc : α → Json) : Lookup α → Json
  | .notFound => Json.mkObj [("kind", .str "not_found")]
  | .err => Json.mkObj [("kind", .str "err")]
  | .found v => Json.mkObj [("kind", .str "found"), ("value", enc v)]

private def snapshotEntryJson (s : SnapshotEntry String) : Json :=
  Json.mkObj
    [ ("gen", .num (JsonNumber.fromNat s.gen))
    , ("uuid", .str s.uuid)
    , ("uri", .str s.uri)
    , ("locality", optStrToJson s.locality)
    , ("completed", .bool s.completed) ]

private def authResultJson : AuthResult String → Json
  | .ok c =>
      Json.mkObj
        [ ("code", .str Code.ok.name)
        , ("pod_name", .str c.podName)
        , ("node_name", .str c.nodeName) ]
  | .unauthenticated =>
      Json.mkObj
        [ ("code", .str Code.unauthenticated.name)
        , ("pod_name", .str "")
        , ("node_name", .str "") ]
  | .permissionDenied =>
      Json.mkObj
        [ ("code", .str Code.permissionDenied.name)
        , ("pod_name", .str "")
        , ("node_name", .str "") ]

private def workerResultJson (r : WorkerResult String) : Json :=
  let base := [("code", Json.str r.code.name), ("wrote", Json.bool r.wrote)]
  let fields :=
    match r.worker with
    | none => base
    | some w => base ++ [("worker", workerJson w)]
  Json.mkObj fields

private def actionResultJson (r : ActionResult) : Json :=
  Json.mkObj
    [ ("code", .str r.code.name)
    , ("reached_workflow", .bool r.reachedWorkflow)
    , ("wrote", .bool r.wrote) ]

private def detachResultJson : Except Code (Option String × List (SnapshotEntry String)) → Json
  | .error c => Json.mkObj [("code", .str c.name)]
  | .ok (assigned, snaps) =>
      Json.mkObj
        [ ("code", .str Code.ok.name)
        , ("assigned_node", optStrToJson assigned)
        , ("snapshots", .arr (snaps.map snapshotEntryJson).toArray) ]

/-! ## Golden conformance table -/

private def ateletSpiffe : String := "spiffe://cluster.local/ns/ate-system/sa/atelet"
private def otherSpiffe : String := "spiffe://cluster.local/ns/ate-system/sa/other"
private def node1 : String := "node-1"
private def node2 : String := "node-2"
private def w1 : String := "w1"
private def w2 : String := "w2"
private def uid1 : String := "uid-1"
private def uid2 : String := "uid-2"
private def ips1 : List String := ["10.0.0.1"]
private def ips2 : List String := ["10.0.0.2"]
private def cap1 : String := "cap-1"
private def cap2 : String := "cap-2"
private def clsA1 : SandboxEntry String := ⟨"gvisor", "v1"⟩
private def clsA2 : SandboxEntry String := ⟨"gvisor", "v2"⟩
private def clsB1 : SandboxEntry String := ⟨"microvm", "v1"⟩

private def validPodId (node : String) : PodIdentityRaw String :=
  { ns := some "ate-system"
  , serviceAccountName := some "atelet"
  , serviceAccountUID := some "sa-uid-1"
  , podName := some ("atelet-" ++ node)
  , podUID := some ("pod-uid-" ++ node)
  , nodeName := some node
  , nodeUID := some ("node-uid-" ++ node) }

private def mkCertCtx
    (uris : List (Option String))
    (exts : List (PodIdExt String))
    (jwt : Option String := none) : CallerContext String :=
  { transport := .tlsCert
      { verified := true
      , isCA := false
      , uris := uris
      , podIdExts := exts }
  , bearerJWT := jwt }

private structure NamedCaller where
  label : String
  ctx : CallerContext String

private def callerAnon : NamedCaller := ⟨"anon", ⟨.noPeer, none⟩⟩
private def callerJwt : NamedCaller := ⟨"jwt_atelet", ⟨.tlsNoCert, some ateletSpiffe⟩⟩
private def callerNonAtelet : NamedCaller :=
  ⟨"non_atelet", mkCertCtx [some otherSpiffe] [.decoded (validPodId node1)]⟩
private def callerEmptyNode : NamedCaller :=
  ⟨"empty_node", mkCertCtx [some ateletSpiffe] [.decoded { validPodId node1 with nodeName := none }]⟩
private def callerN1 : NamedCaller :=
  ⟨"atelet_n1", mkCertCtx [some ateletSpiffe] [.decoded (validPodId node1)]⟩
private def callerN2 : NamedCaller :=
  ⟨"atelet_n2", mkCertCtx [some ateletSpiffe] [.decoded (validPodId node2)]⟩

private def deniedCallers : List NamedCaller :=
  [callerAnon, callerJwt, callerNonAtelet, callerEmptyNode]

private def authedCallers : List NamedCaller :=
  [callerN1, callerN2]

private def allCallers : List NamedCaller :=
  deniedCallers ++ authedCallers

private def mkWorker
    (node : Option String) (issued reg : Nat)
    (ips : List String := ips1) (cap : Option String := some cap1)
    (cls : List (SandboxEntry String) := []) : WorkerRecord String :=
  ⟨node, issued, reg, ips, cap, cls⟩

private def mkActor
    (uid : String) (st : ActorState) (assigned : Option String)
    (wa : Option (WorkerAssignment String)) : ActorRecord String :=
  ⟨uid, st, assigned, wa⟩

private def mkAuthRow
    (label : String) (expected : Option String) (ctx : CallerContext String) : Json :=
  Json.mkObj
    [ ("label", .str label)
    , ("expected_spiffe_id", optStrToJson expected)
    , ("caller", callerCtxJson ctx)
    , ("want", authResultJson (authenticate expected ctx)) ]

private def authCases : List Json := Id.run do
  let mut out : Array Json := #[]
  let exp := some ateletSpiffe
  let p1 := validPodId node1
  let p2 := validPodId node2
  let jwts : List (String × Option String) :=
    [("no_jwt", none), ("jwt_atelet", some ateletSpiffe), ("jwt_other", some otherSpiffe)]
  let noCerts : List (String × PeerTransport String) :=
    [("no_peer", .noPeer), ("non_tls", .nonTLS), ("tls_no_cert", .tlsNoCert)]
  for (tl, tr) in noCerts do
    for (jl, jwt) in jwts do
      out := out.push (mkAuthRow s!"{tl}_{jl}" exp ⟨tr, jwt⟩)
  for (jl, jwt) in jwts do
    out := out.push (mkAuthRow s!"valid_n1_{jl}" exp (mkCertCtx [some ateletSpiffe] [.decoded p1] jwt))
  out := out.push (mkAuthRow "valid_n2" exp (mkCertCtx [some ateletSpiffe] [.decoded p2]))
  out := out.push (mkAuthRow "other_sa_with_jwt_atelet" exp
    (mkCertCtx [some otherSpiffe] [.decoded p1] (some ateletSpiffe)))
  let badURIs : List (String × List (Option String)) :=
    [ ("uri_none", [])
    , ("uri_empty", [none])
    , ("uri_other_sa", [some otherSpiffe])
    , ("uri_other_ns", [some "spiffe://cluster.local/ns/other/sa/atelet"])
    , ("uri_other_domain", [some "spiffe://other.local/ns/ate-system/sa/atelet"])
    , ("uri_suffix", [some "spiffe://cluster.local/ns/ate-system/sa/atelet-extra"])
    , ("uri_trailing_slash", [some "spiffe://cluster.local/ns/ate-system/sa/atelet/"])
    , ("uri_short", [some "spiffe://cluster.local/ns/ate-system/sa/ate"])
    , ("uri_upper_host", [some "spiffe://CLUSTER.LOCAL/ns/ate-system/sa/atelet"])
    , ("uri_upper_path", [some "spiffe://cluster.local/ns/ate-system/sa/ATELET"])
    , ("uri_dotdot", [some "spiffe://cluster.local/ns/ate-system/sa/other/../atelet"])
    , ("uri_query", [some "spiffe://cluster.local/ns/ate-system/sa/atelet?x=1"])
    , ("uri_fragment", [some "spiffe://cluster.local/ns/ate-system/sa/atelet#frag"])
    , ("uri_https", [some "https://cluster.local/ns/ate-system/sa/atelet"]) ]
  for (lbl, uris) in badURIs do
    out := out.push (mkAuthRow lbl exp (mkCertCtx uris [.decoded p1]))
  out := out.push (mkAuthRow "unconfigured_atelet_uri" none (mkCertCtx [some ateletSpiffe] [.decoded p1]))
  out := out.push (mkAuthRow "unconfigured_other_uri" none (mkCertCtx [some otherSpiffe] [.decoded p1]))
  out := out.push (mkAuthRow "unconfigured_no_uri" none (mkCertCtx [] [.decoded p1]))
  let badExts : List (String × List (PodIdExt String)) :=
    [ ("podid_missing", [])
    , ("podid_malformed", [.malformed])
    , ("podid_empty_ns", [.decoded { p1 with ns := none }])
    , ("podid_empty_sa", [.decoded { p1 with serviceAccountName := none }])
    , ("podid_empty_sa_uid", [.decoded { p1 with serviceAccountUID := none }])
    , ("podid_empty_pod", [.decoded { p1 with podName := none }])
    , ("podid_empty_pod_uid", [.decoded { p1 with podUID := none }])
    , ("podid_empty_node", [.decoded { p1 with nodeName := none }])
    , ("podid_empty_node_uid", [.decoded { p1 with nodeUID := none }])
    , ("podid_all_empty", [.decoded ⟨none, none, none, none, none, none, none⟩])
    , ("podid_dup_same", [.decoded p1, .decoded p1])
    , ("podid_dup_diff", [.decoded p1, .decoded p2])
    , ("podid_dup_malformed", [.decoded p1, .malformed]) ]
  for (lbl, exts) in badExts do
    out := out.push (mkAuthRow lbl exp (mkCertCtx [some ateletSpiffe] exts))
  return out.toList

private def hostingCases : List Json := Id.run do
  let mut out : Array Json := #[]
  let assignedList : List (Option String) := [none, some node1, some node2]
  let waList : List (Option (WorkerAssignment String)) :=
    [ none
    , some ⟨none, none⟩
    , some ⟨some w1, none⟩
    , some ⟨some w1, some node1⟩
    , some ⟨some w1, some node2⟩ ]
  for st in allActorStates do
    for an in assignedList do
      for wa in waList do
        let a := mkActor uid1 st an wa
        out := out.push (Json.mkObj
          [ ("actor", actorJson a)
          , ("want_hosting_node", optStrToJson (hostingNode a)) ])
  return out.toList

private def mkAcquireRow (c : NamedCaller) (inp : AcquireInput String) : Json :=
  Json.mkObj
    [ ("caller", .str c.label)
    , ("req_valid", .bool inp.reqValid)
    , ("worker", lookupJson workerJson inp.worker)
    , ("write", .str (writeOutcomeName inp.write))
    , ("want", workerResultJson (evalAcquireEpoch (some ateletSpiffe) c.ctx inp)) ]

private def acquireCases : List Json := Id.run do
  let mut out : Array Json := #[]
  let wN1 := mkWorker (some node1) 2 1 ips1 (some cap1) [clsA1]
  let lookups : List (Lookup (WorkerRecord String)) :=
    [ .notFound
    , .err
    , .found (mkWorker (some node1) 0 0 [] none [])
    , .found wN1
    , .found (mkWorker (some node2) 2 1 ips1 (some cap1) [clsA1])
    , .found (mkWorker none 0 0 [] none []) ]
  for c in allCallers do
    for rv in [true, false] do
      for lk in lookups do
        out := out.push (mkAcquireRow c ⟨rv, lk, .ok⟩)
  for c in authedCallers do
    for wr in ([.notFound, .conflict, .err] : List WriteOutcome) do
      out := out.push (mkAcquireRow c ⟨true, .found wN1, wr⟩)
  return out.toList

private def mkRegisterRow (c : NamedCaller) (inp : RegisterInput String) : Json :=
  Json.mkObj
    [ ("caller", .str c.label)
    , ("req_valid", .bool inp.reqValid)
    , ("epoch", .num (JsonNumber.fromNat inp.epoch))
    , ("ips", .arr (inp.ips.map Json.str).toArray)
    , ("capacity", .str inp.capacity)
    , ("worker", lookupJson workerJson inp.worker)
    , ("write", .str (writeOutcomeName inp.write))
    , ("want", workerResultJson (evalRegisterWorker (some ateletSpiffe) c.ctx inp)) ]

private def registerCases : List Json := Id.run do
  let mut out : Array Json := #[]
  let wN1 := mkWorker (some node1) 3 2 ips1 (some cap1) [clsA1]
  let lookups : List (Lookup (WorkerRecord String)) :=
    [ .notFound
    , .err
    , .found wN1
    , .found (mkWorker (some node2) 3 2 ips1 (some cap1) [clsA1])
    , .found (mkWorker none 3 2 ips1 (some cap1) []) ]
  for c in allCallers do
    for rv in [true, false] do
      for lk in lookups do
        out := out.push (mkRegisterRow c ⟨rv, 3, ips1, cap1, lk, .ok⟩)
  let payloads : List (List String × String) :=
    [([], cap1), (ips1, cap1), (ips2, cap1), (ips1, cap2), (ips2, cap2)]
  for c in authedCallers do
    for ep in [0, 1, 2, 3, 4] do
      for (ips, cap) in payloads do
        out := out.push (mkRegisterRow c ⟨true, ep, ips, cap, .found wN1, .ok⟩)
  let wFresh := mkWorker (some node1) 3 0 [] none []
  for ep in [1, 3, 4] do
    out := out.push (mkRegisterRow callerN1 ⟨true, ep, ips1, cap1, .found wFresh, .ok⟩)
  for ep in [2, 3] do
    for wr in ([.notFound, .conflict, .err] : List WriteOutcome) do
      out := out.push (mkRegisterRow callerN1 ⟨true, ep, ips1, cap1, .found wN1, wr⟩)
  return out.toList

private def mkSetRuntimesRow (c : NamedCaller) (inp : SetRuntimesInput String) : Json :=
  Json.mkObj
    [ ("caller", .str c.label)
    , ("req_valid", .bool inp.reqValid)
    , ("epoch", .num (JsonNumber.fromNat inp.epoch))
    , ("classes", .arr (inp.classes.map sandboxEntryJson).toArray)
    , ("worker", lookupJson workerJson inp.worker)
    , ("write", .str (writeOutcomeName inp.write))
    , ("want", workerResultJson (evalSetSandboxRuntimes (some ateletSpiffe) c.ctx inp)) ]

private def setRuntimesCases : List Json := Id.run do
  let mut out : Array Json := #[]
  let lookups : List (Lookup (WorkerRecord String)) :=
    [ .notFound
    , .err
    , .found (mkWorker (some node1) 3 2 ips1 (some cap1) [])
    , .found (mkWorker (some node2) 3 2 ips1 (some cap1) [])
    , .found (mkWorker none 3 2 ips1 (some cap1) []) ]
  for c in allCallers do
    for rv in [true, false] do
      for lk in lookups do
        out := out.push (mkSetRuntimesRow c ⟨rv, 2, [clsA1], lk, .ok⟩)
  let recordedList : List (List (SandboxEntry String)) := [[], [clsA1]]
  let reqClasses : List (List (SandboxEntry String)) :=
    [[], [clsA1], [clsA2], [clsB1], [clsA1, clsA2]]
  for c in authedCallers do
    for recCls in recordedList do
      let w := mkWorker (some node1) 3 2 ips1 (some cap1) recCls
      for ep in [0, 1, 2, 3, 4] do
        for cls in reqClasses do
          out := out.push (mkSetRuntimesRow c ⟨true, ep, cls, .found w, .ok⟩)
  let wRec := mkWorker (some node1) 3 2 ips1 (some cap1) [clsA1]
  for cls in ([[clsA1], [clsA2]] : List (List (SandboxEntry String))) do
    for wr in ([.notFound, .conflict, .err] : List WriteOutcome) do
      out := out.push (mkSetRuntimesRow callerN1 ⟨true, 2, cls, .found wRec, wr⟩)
  return out.toList

private def mkMintCertRow (c : NamedCaller) (inp : MintCertInput String) : Json :=
  Json.mkObj
    [ ("caller", .str c.label)
    , ("req_valid", .bool inp.reqValid)
    , ("req_worker", optStrToJson inp.reqWorker)
    , ("req_actor_uid", .str inp.reqActorUID)
    , ("actor", lookupJson actorJson inp.actor)
    , ("csr_valid", .bool inp.csrValid)
    , ("sign_ok", .bool inp.signOk)
    , ("want_code", .str (evalMintCert (some ateletSpiffe) c.ctx inp).name) ]

private def mintCertCases : List Json := Id.run do
  let mut out : Array Json := #[]
  let runN1 := mkActor uid1 .running (some node1) (some ⟨some w1, some node1⟩)
  for c in deniedCallers do
    for lk in ([.notFound, .found runN1] : List (Lookup (ActorRecord String))) do
      for u in [uid1, uid2] do
        out := out.push (mkMintCertRow c ⟨true, some w1, u, lk, true, true⟩)
  for c in authedCallers do
    for lk in ([.notFound, .found runN1] : List (Lookup (ActorRecord String))) do
      out := out.push (mkMintCertRow c ⟨false, none, uid1, lk, true, true⟩)
  for c in authedCallers do
    for lk in ([.notFound, .err] : List (Lookup (ActorRecord String))) do
      for u in [uid1, uid2] do
        out := out.push (mkMintCertRow c ⟨true, some w1, u, lk, true, true⟩)
  let suspPlacements : List (Option String × Option (WorkerAssignment String)) :=
    [(some node1, none), (some node2, none), (none, none)]
  let otherPlacements : List (Option String × Option (WorkerAssignment String)) :=
    [ (some node1, none)
    , (some node1, some ⟨some w1, some node1⟩)
    , (some node2, some ⟨some w1, some node1⟩)
    , (some node1, some ⟨some w1, some node2⟩)
    , (some node1, some ⟨none, some node1⟩) ]
  for c in authedCallers do
    for st in allActorStates do
      let placements := if st == .suspended then suspPlacements else otherPlacements
      for (an, wa) in placements do
        let a := mkActor uid1 st an wa
        for rw in [w1, w2] do
          for u in [uid1, uid2] do
            out := out.push (mkMintCertRow c ⟨true, some rw, u, .found a, true, true⟩)
  for c in authedCallers do
    for rw in [w1, w2] do
      for u in [uid1, uid2] do
        for (csrOk, signOk) in [(false, true), (true, false), (false, false)] do
          out := out.push (mkMintCertRow c ⟨true, some rw, u, .found runN1, csrOk, signOk⟩)
  return out.toList

private def mkMintJwtRow (c : NamedCaller) (inp : MintJwtInput String) : Json :=
  Json.mkObj
    [ ("caller", .str c.label)
    , ("req_valid", .bool inp.reqValid)
    , ("req_actor_uid", .str inp.reqActorUID)
    , ("actor", lookupJson actorJson inp.actor)
    , ("sign_ok", .bool inp.signOk)
    , ("want_code", .str (evalMintJwt (some ateletSpiffe) c.ctx inp).name) ]

private def mintJwtCases : List Json := Id.run do
  let mut out : Array Json := #[]
  let runN1 := mkActor uid1 .running (some node1) (some ⟨some w1, some node1⟩)
  let suspN1 := mkActor uid1 .suspended (some node1) none
  for c in deniedCallers do
    for lk in ([.notFound, .found runN1, .found suspN1] : List (Lookup (ActorRecord String))) do
      for u in [uid1, uid2] do
        out := out.push (mkMintJwtRow c ⟨true, u, lk, true⟩)
  for c in authedCallers do
    for lk in ([.notFound, .found runN1] : List (Lookup (ActorRecord String))) do
      out := out.push (mkMintJwtRow c ⟨false, uid1, lk, true⟩)
  for c in authedCallers do
    for lk in ([.notFound, .err] : List (Lookup (ActorRecord String))) do
      for u in [uid1, uid2] do
        out := out.push (mkMintJwtRow c ⟨true, u, lk, true⟩)
  let placements : List (Option String × Option (WorkerAssignment String)) :=
    [ (none, none)
    , (some node1, none)
    , (some node2, none)
    , (some node1, some ⟨some w1, some node1⟩)
    , (some node2, some ⟨some w1, some node1⟩)
    , (some node1, some ⟨some w1, some node2⟩)
    , (some node1, some ⟨some w1, none⟩) ]
  for c in authedCallers do
    for st in allActorStates do
      for (an, wa) in placements do
        let a := mkActor uid1 st an wa
        for u in [uid1, uid2] do
          out := out.push (mkMintJwtRow c ⟨true, u, .found a, true⟩)
  for c in authedCallers do
    for a in [runN1, suspN1] do
      for u in [uid1, uid2] do
        out := out.push (mkMintJwtRow c ⟨true, u, .found a, false⟩)
  return out.toList

private def mkSuspendRow (c : NamedCaller) (inp : SuspendInput String) : Json :=
  Json.mkObj
    [ ("caller", .str c.label)
    , ("req_valid", .bool inp.reqValid)
    , ("req_worker", .str inp.reqWorker)
    , ("req_actor_uid", .str inp.reqActorUID)
    , ("worker", lookupJson workerJson inp.worker)
    , ("actor", lookupJson actorJson inp.actor)
    , ("control", .str (suspendOutcomeName inp.control))
    , ("recheck", .str (recheckOutcomeName inp.recheck))
    , ("want", actionResultJson (evalRequestSuspend (some ateletSpiffe) c.ctx inp)) ]

private def suspendCases : List Json := Id.run do
  let mut out : Array Json := #[]
  let wN1 := mkWorker (some node1) 1 1
  let runW1 := mkActor uid1 .running (some node1) (some ⟨some w1, some node1⟩)
  let wLookups : List (Lookup (WorkerRecord String)) :=
    [.notFound, .err, .found wN1, .found (mkWorker (some node2) 1 1), .found (mkWorker none 1 1)]
  for c in allCallers do
    for rv in [true, false] do
      for wl in wLookups do
        out := out.push (mkSuspendRow c ⟨rv, w1, uid1, wl, .found runW1, .ok, .stillHosted⟩)
  let aLookups : List (Lookup (ActorRecord String)) :=
    [ .notFound
    , .err
    , .found runW1
    , .found (mkActor uid1 .running (some node1) (some ⟨some w2, some node1⟩))
    , .found (mkActor uid1 .running (some node1) none)
    , .found (mkActor uid1 .running (some node1) (some ⟨none, some node1⟩))
    , .found (mkActor uid1 .suspended (some node1) none)
    , .found (mkActor uid1 .deleting (some node1) (some ⟨some w1, some node1⟩)) ]
  for c in authedCallers do
    for al in aLookups do
      for u in [uid1, uid2] do
        out := out.push (mkSuspendRow c ⟨true, w1, u, .found wN1, al, .ok, .stillHosted⟩)
  let ctrls : List SuspendOutcome := [.ok, .failedPrecondition, .aborted, .notFound, .internal]
  for ctrl in ctrls do
    for rc in ([.stillHosted, .notFound] : List RecheckOutcome) do
      out := out.push (mkSuspendRow callerN1 ⟨true, w1, uid1, .found wN1, .found runW1, ctrl, rc⟩)
  return out.toList

private def mkCrashRow (c : NamedCaller) (inp : CrashInput String) : Json :=
  Json.mkObj
    [ ("caller", .str c.label)
    , ("req_valid", .bool inp.reqValid)
    , ("req_worker", .str inp.reqWorker)
    , ("req_actor_uid", .str inp.reqActorUID)
    , ("worker", lookupJson workerJson inp.worker)
    , ("actor", lookupJson actorJson inp.actor)
    , ("lease", .str (leaseOutcomeName inp.lease))
    , ("under_lease_actor", lookupJson actorJson inp.underLeaseActor)
    , ("write", .str (writeOutcomeName inp.write))
    , ("want", actionResultJson (evalReportCrashed (some ateletSpiffe) c.ctx inp)) ]

private def crashCases : List Json := Id.run do
  let mut out : Array Json := #[]
  let wN1 := mkWorker (some node1) 1 1
  let runW1 := mkActor uid1 .running (some node1) (some ⟨some w1, some node1⟩)
  let wLookups : List (Lookup (WorkerRecord String)) :=
    [.notFound, .err, .found wN1, .found (mkWorker (some node2) 1 1), .found (mkWorker none 1 1)]
  for c in allCallers do
    for rv in [true, false] do
      for wl in wLookups do
        out := out.push (mkCrashRow c ⟨rv, w1, uid1, wl, .found runW1, .acquired, .found runW1, .ok⟩)
  let aLookups : List (Lookup (ActorRecord String)) :=
    [ .notFound
    , .err
    , .found runW1
    , .found (mkActor uid1 .running (some node1) (some ⟨some w2, some node1⟩))
    , .found (mkActor uid1 .running (some node1) none)
    , .found (mkActor uid1 .suspended (some node1) none) ]
  for c in authedCallers do
    for al in aLookups do
      for u in [uid1, uid2] do
        out := out.push (mkCrashRow c ⟨true, w1, u, .found wN1, al, .acquired, al, .ok⟩)
  for ls in ([.conflict, .err] : List LeaseOutcome) do
    out := out.push (mkCrashRow callerN1 ⟨true, w1, uid1, .found wN1, .found runW1, ls, .found runW1, .ok⟩)
  let underMoved : List (Lookup (ActorRecord String)) :=
    [ .notFound
    , .err
    , .found (mkActor uid1 .running (some node1) (some ⟨some w2, some node1⟩))
    , .found (mkActor uid1 .running (some node1) none)
    , .found (mkActor uid2 .running (some node1) (some ⟨some w1, some node1⟩)) ]
  for ul in underMoved do
    out := out.push (mkCrashRow callerN1 ⟨true, w1, uid1, .found wN1, .found runW1, .acquired, ul, .ok⟩)
  for st in allActorStates do
    let a2 := mkActor uid1 st (some node1) (some ⟨some w1, some node1⟩)
    out := out.push (mkCrashRow callerN1 ⟨true, w1, uid1, .found wN1, .found runW1, .acquired, .found a2, .ok⟩)
  for wr in ([.notFound, .conflict, .err] : List WriteOutcome) do
    out := out.push (mkCrashRow callerN1 ⟨true, w1, uid1, .found wN1, .found runW1, .acquired, .found runW1, wr⟩)
  return out.toList

private def mkSnapshotRow (c : NamedCaller) (inp : ReportSnapshotInput String) : Json :=
  Json.mkObj
    [ ("caller", .str c.label)
    , ("req_valid", .bool inp.reqValid)
    , ("req_actor_uid", .str inp.reqActorUID)
    , ("actor", lookupJson actorJson inp.actor)
    , ("lease", .str (leaseOutcomeName inp.lease))
    , ("under_lease_actor", lookupJson actorJson inp.underLeaseActor)
    , ("apply", .str (snapshotApplyName inp.apply))
    , ("write", .str (writeOutcomeName inp.write))
    , ("want", actionResultJson (evalReportSnapshotState (some ateletSpiffe) c.ctx inp)) ]

private def snapshotCases : List Json := Id.run do
  let mut out : Array Json := #[]
  let suspN1 := mkActor uid1 .suspended (some node1) none
  let suspN2 := mkActor uid1 .suspended (some node2) none
  let suspNone := mkActor uid1 .suspended none none
  let runN1 := mkActor uid1 .running (some node1) (some ⟨some w1, some node1⟩)
  let runN2 := mkActor uid1 .running (some node2) (some ⟨some w1, some node2⟩)
  let preLookups : List (Lookup (ActorRecord String)) :=
    [.notFound, .err, .found suspN1, .found suspN2, .found suspNone]
  for c in allCallers do
    for rv in [true, false] do
      for al in preLookups do
        out := out.push (mkSnapshotRow c ⟨rv, uid1, al, .acquired, al, .changed, .ok⟩)
  let uidLookups : List (Lookup (ActorRecord String)) :=
    [.notFound, .err, .found suspN1, .found runN1, .found runN2, .found suspNone]
  for c in authedCallers do
    for al in uidLookups do
      for u in [uid1, uid2] do
        out := out.push (mkSnapshotRow c ⟨true, u, al, .acquired, al, .changed, .ok⟩)
  for ls in ([.conflict, .err] : List LeaseOutcome) do
    out := out.push (mkSnapshotRow callerN1 ⟨true, uid1, .found suspN1, ls, .found suspN1, .changed, .ok⟩)
  let underMoved : List (Lookup (ActorRecord String)) :=
    [.notFound, .err, .found suspN2, .found suspNone, .found (mkActor uid2 .suspended (some node1) none)]
  for ul in underMoved do
    out := out.push (mkSnapshotRow callerN1 ⟨true, uid1, .found suspN1, .acquired, ul, .changed, .ok⟩)
  let applies : List SnapshotApplyOutcome := [.noChange, .changed, .failedPrecondition, .invalidArgument]
  for st in allActorStates do
    let wa := if st == .running then some ⟨some w1, some node1⟩ else none
    let a2 := mkActor uid1 st (some node1) wa
    for ap in applies do
      out := out.push (mkSnapshotRow callerN1 ⟨true, uid1, .found suspN1, .acquired, .found a2, ap, .ok⟩)
  for ap in ([.noChange, .changed] : List SnapshotApplyOutcome) do
    for wr in ([.notFound, .conflict, .err] : List WriteOutcome) do
      out := out.push (mkSnapshotRow callerN1 ⟨true, uid1, .found suspN1, .acquired, .found suspN1, ap, wr⟩)
  return out.toList

private def mkSnap (gen : Nat) (loc : Option String) (done : Bool) : SnapshotEntry String :=
  ⟨gen, s!"snap-{gen}", s!"gs://bucket/actors/a1/snap-{gen}", loc, done⟩

private def detachCases : List Json := Id.run do
  let mut out : Array Json := #[]
  let configs : List (String × List (SnapshotEntry String) × Nat) :=
    [ ("single_done", [mkSnap 1 (some node1) true], 1)
    , ("single_pending_pruned", [mkSnap 1 (some node1) false], 2)
    , ("done_then_pending_upto_1", [mkSnap 1 (some node1) true, mkSnap 2 (some node1) false], 1)
    , ("done_then_pending_pruned_3", [mkSnap 1 (some node1) true, mkSnap 2 (some node1) false], 3)
    , ("two_done", [mkSnap 1 (some node1) true, mkSnap 2 (some node1) true], 2)
    , ("other_node_pending_upto_1", [mkSnap 1 (some node1) true, mkSnap 2 (some node2) false], 1)
    , ("other_node_pending_pruned_3", [mkSnap 1 (some node1) true, mkSnap 2 (some node2) false], 3)
    , ("other_node_done_upto_2", [mkSnap 1 (some node1) true, mkSnap 2 (some node2) true], 2)
    , ("already_detached", [mkSnap 1 none true], 1)
    , ("pending_then_done", [mkSnap 1 (some node1) false, mkSnap 2 (some node1) true], 2) ]
  for st in ([.suspended, .running, .crashed] : List ActorState) do
    for (lbl, snaps, upTo) in configs do
      out := out.push (Json.mkObj
        [ ("label", .str s!"{st.name}_{lbl}")
        , ("state", .str st.name)
        , ("assigned_node", .str node1)
        , ("node", .str node1)
        , ("up_to", .num (JsonNumber.fromNat upTo))
        , ("snapshots", .arr (snaps.map snapshotEntryJson).toArray)
        , ("want", detachResultJson (applyDetach st (some node1) snaps node1 upTo)) ])
  return out.toList

private def namedWorkerOpJson (callerLabel : String) (op : WorkerOp String) : Json :=
  match op with
  | .acquire _ rv wr =>
      Json.mkObj
        [ ("kind", .str "acquire")
        , ("caller", .str callerLabel)
        , ("req_valid", .bool rv)
        , ("write", .str (writeOutcomeName wr)) ]
  | .register _ rv ep ips cap wr =>
      Json.mkObj
        [ ("kind", .str "register")
        , ("caller", .str callerLabel)
        , ("req_valid", .bool rv)
        , ("epoch", .num (JsonNumber.fromNat ep))
        , ("ips", .arr (ips.map Json.str).toArray)
        , ("capacity", .str cap)
        , ("write", .str (writeOutcomeName wr)) ]
  | .setRuntimes _ rv ep cls wr =>
      Json.mkObj
        [ ("kind", .str "set_runtimes")
        , ("caller", .str callerLabel)
        , ("req_valid", .bool rv)
        , ("epoch", .num (JsonNumber.fromNat ep))
        , ("classes", .arr (cls.map sandboxEntryJson).toArray)
        , ("write", .str (writeOutcomeName wr)) ]

private def mkWorkerTrace
    (label : String) (init : WorkerRecord String)
    (ops : List (String × WorkerOp String)) : Json := Id.run do
  let mut cur := init
  let mut steps : Array Json := #[]
  for (cl, op) in ops do
    let res := stepWorker (some ateletSpiffe) cur op
    cur := res.next
    steps := steps.push (Json.mkObj
      [ ("op", namedWorkerOpJson cl op)
      , ("want_code", .str res.code.name)
      , ("want_wrote", .bool res.wrote)
      , ("want_worker", workerJson res.next) ])
  return Json.mkObj
    [ ("label", .str label)
    , ("initial", workerJson init)
    , ("steps", .arr steps) ]

private def workerTraces : List Json :=
  let c1 := callerN1.ctx
  let c2 := callerN2.ctx
  let cj := callerJwt.ctx
  let cn := callerNonAtelet.ctx
  [ mkWorkerTrace "two_epoch_lifecycle" (mkWorker (some node1) 0 0 [] none [])
      [ ("jwt_atelet", .acquire cj true .ok)
      , ("non_atelet", .acquire cn true .ok)
      , ("atelet_n2", .acquire c2 true .ok)
      , ("atelet_n1", .register c1 true 1 ips1 cap1 .ok)
      , ("atelet_n1", .acquire c1 true .ok)
      , ("atelet_n1", .setRuntimes c1 true 1 [clsA1] .ok)
      , ("atelet_n1", .register c1 true 1 ips1 cap1 .ok)
      , ("atelet_n1", .register c1 true 1 ips1 cap1 .ok)
      , ("atelet_n1", .register c1 true 1 ips2 cap1 .ok)
      , ("atelet_n1", .register c1 true 1 ips1 cap2 .ok)
      , ("atelet_n1", .setRuntimes c1 true 1 [clsA1] .ok)
      , ("atelet_n1", .setRuntimes c1 true 1 [clsA1] .ok)
      , ("atelet_n1", .setRuntimes c1 true 1 [clsB1] .ok)
      , ("atelet_n1", .setRuntimes c1 true 1 [clsA2] .ok)
      , ("atelet_n2", .setRuntimes c2 true 1 [clsA1] .ok)
      , ("atelet_n1", .acquire c1 true .ok)
      , ("atelet_n1", .setRuntimes c1 true 2 [clsA1] .ok)
      , ("atelet_n2", .register c2 true 2 ips2 cap2 .ok)
      , ("atelet_n1", .register c1 true 2 ips2 cap2 .ok)
      , ("atelet_n1", .register c1 true 1 ips1 cap1 .ok)
      , ("atelet_n1", .setRuntimes c1 true 1 [clsA2] .ok)
      , ("atelet_n1", .setRuntimes c1 true 2 [clsB1] .ok) ]
  , mkWorkerTrace "skipped_epoch_and_conflicts" (mkWorker (some node1) 0 0 [] none [])
      [ ("atelet_n1", .acquire c1 true .conflict)
      , ("atelet_n1", .acquire c1 true .ok)
      , ("atelet_n1", .acquire c1 true .ok)
      , ("atelet_n1", .acquire c1 true .ok)
      , ("atelet_n1", .register c1 true 3 ips1 cap1 .conflict)
      , ("atelet_n1", .register c1 true 3 ips1 cap1 .ok)
      , ("atelet_n1", .register c1 true 2 ips2 cap2 .ok)
      , ("atelet_n1", .setRuntimes c1 true 3 [clsA1] .err)
      , ("atelet_n1", .setRuntimes c1 true 3 [clsA1] .ok) ]
  , mkWorkerTrace "empty_node_unwritable" (mkWorker none 2 1 ips1 (some cap1) [])
      [ ("atelet_n1", .acquire c1 true .ok)
      , ("atelet_n2", .acquire c2 true .ok)
      , ("atelet_n1", .register c1 true 2 ips2 cap2 .ok)
      , ("atelet_n1", .setRuntimes c1 true 1 [clsA1] .ok) ] ]

private def renderJsonArray (key : String) (items : List Json) : String :=
  match items with
  | [] => s!"  \"{key}\": []"
  | _ =>
      let body := String.intercalate ",\n" (items.map fun j => "    " ++ j.compress)
      s!"  \"{key}\": [\n{body}\n  ]"

private def renderJsonField (key : String) (val : Json) : String :=
  s!"  \"{key}\": {val.compress}"

/-- Deterministic JSON conformance table with a trailing newline. -/
def renderTable : String :=
  let rpcs := allWorkerRPCs.map fun r =>
    Json.mkObj [("method", .str r.methodName), ("full_method", .str r.fullMethodName)]
  let callers := allCallers.map fun c =>
    Json.mkObj [("label", .str c.label), ("caller", callerCtxJson c.ctx)]
  let jwtKinds := ([.unspecified, .actor, .workerForActor] : List JwtKind).map fun k =>
    Json.mkObj [("subject_pfx", .str k.subjectPfx), ("claim_name", .str k.claimName)]
  let sections : List String :=
    [ renderJsonField "schema_version" (.num (JsonNumber.fromNat 1))
    , renderJsonField "service_name" (.str serviceName)
    , renderJsonField "atelet_spiffe_id" (.str ateletSpiffe)
    , renderJsonField "jwt_lifetime_sec" (.num (JsonNumber.fromNat workerActorJWTLifetimeSec))
    , renderJsonField "jwt_clock_skew_sec" (.num (JsonNumber.fromNat workerActorJWTClockSkewSec))
    , renderJsonArray "jwt_kinds" jwtKinds
    , renderJsonArray "all_rpcs" rpcs
    , renderJsonField "all_actor_states" (.arr (allActorStates.map (fun s => Json.str s.name)).toArray)
    , renderJsonField "transfer_states" (.arr (transferStates.map (fun s => Json.str s.name)).toArray)
    , renderJsonArray "callers" callers
    , renderJsonArray "auth_cases" authCases
    , renderJsonArray "hosting_cases" hostingCases
    , renderJsonArray "acquire_cases" acquireCases
    , renderJsonArray "register_cases" registerCases
    , renderJsonArray "set_runtimes_cases" setRuntimesCases
    , renderJsonArray "mint_cert_cases" mintCertCases
    , renderJsonArray "mint_jwt_cases" mintJwtCases
    , renderJsonArray "suspend_cases" suspendCases
    , renderJsonArray "crash_cases" crashCases
    , renderJsonArray "snapshot_cases" snapshotCases
    , renderJsonArray "detach_cases" detachCases
    , renderJsonArray "worker_traces" workerTraces ]
  "{\n" ++ String.intercalate ",\n" sections ++ "\n}\n"

/-! ## Fail-closed NDJSON oracle -/

private def isBlankLine (s : String) : Bool :=
  s.toList.all Char.isWhitespace

private def checkAllowedKeys (j : Json) (allowed : List String) : Except String Unit := do
  match j with
  | .null => throw "must not be null"
  | _ => pure ()
  let obj ← j.getObj?
  for (k, v) in obj.toList do
    if !allowed.contains k then
      throw s!"unknown field {k}"
    match v with
    | .null => throw s!"{k}: must not be null"
    | _ => pure ()

private def getVal (j : Json) (field : String) : Except String Json := do
  let v ← j.getObjVal? field
  match v with
  | .null => throw s!"{field}: must not be null"
  | _ => return v

private def getStr (j : Json) (field : String) : Except String String := do
  let v ← getVal j field
  v.getStr?.mapError (fun msg => s!"{field}: {msg}")

private def getNonEmptyStr (j : Json) (field : String) : Except String String := do
  let s ← getStr j field
  if s.isEmpty then
    throw s!"{field}: must not be empty"
  return s

private def getOptStr (j : Json) (field : String) : Except String (Option String) := do
  return strToOpt (← getStr j field)

private def getBool (j : Json) (field : String) : Except String Bool := do
  let v ← getVal j field
  v.getBool?.mapError (fun msg => s!"{field}: {msg}")

private def getNat (j : Json) (field : String) : Except String Nat := do
  let v ← getVal j field
  match v with
  | .num n =>
      if n.exponent != 0 then
        throw s!"{field}: expected non-negative integer, got non-integer number"
      else if n.mantissa < 0 then
        throw s!"{field}: expected non-negative integer, got negative number"
      else
        return n.mantissa.toNat
  | _ => throw s!"{field}: expected non-negative integer"

private def getArr (j : Json) (field : String) : Except String (Array Json) := do
  let v ← getVal j field
  let arr ← v.getArr?.mapError (fun msg => s!"{field}: {msg}")
  for item in arr do
    match item with
    | .null => throw s!"{field}: array entry must not be null"
    | _ => pure ()
  return arr

private def getOptObj (j : Json) (field : String) : Except String (Option Json) := do
  let _ ← j.getObj?
  match j.getObjVal? field with
  | .error _ => return none
  | .ok .null => throw s!"{field}: must not be null"
  | .ok v => return some v

private def getStrList (j : Json) (field : String) (allowEmpty : Bool) : Except String (List String) := do
  let arr ← getArr j field
  let mut out : List String := []
  for item in arr do
    let s ← item.getStr?.mapError (fun msg => s!"{field}: {msg}")
    if !allowEmpty && s.isEmpty then
      throw s!"{field}: entries must not be empty"
    out := s :: out
  return out.reverse

private def parseActorState (s : String) : Except String ActorState :=
  match allActorStates.find? (fun st => st.name == s) with
  | some st => .ok st
  | none => .error s!"unknown actor state {s}"

private def parseWriteOutcome : String → Except String WriteOutcome
  | "ok" => .ok .ok
  | "not_found" => .ok .notFound
  | "conflict" => .ok .conflict
  | "err" => .ok .err
  | s => .error s!"unknown write outcome {s}"

private def parseLeaseOutcome : String → Except String LeaseOutcome
  | "acquired" => .ok .acquired
  | "conflict" => .ok .conflict
  | "err" => .ok .err
  | s => .error s!"unknown lease outcome {s}"

private def parseSuspendOutcome : String → Except String SuspendOutcome
  | "ok" => .ok .ok
  | "failed_precondition" => .ok .failedPrecondition
  | "aborted" => .ok .aborted
  | "not_found" => .ok .notFound
  | "internal" => .ok .internal
  | s => .error s!"unknown suspend outcome {s}"

private def parseRecheckOutcome : String → Except String RecheckOutcome
  | "still_hosted" => .ok .stillHosted
  | "not_found" => .ok .notFound
  | "err" => .ok .err
  | s => .error s!"unknown recheck outcome {s}"

private def parseSnapshotApply : String → Except String SnapshotApplyOutcome
  | "no_change" => .ok .noChange
  | "changed" => .ok .changed
  | "failed_precondition" => .ok .failedPrecondition
  | "invalid_argument" => .ok .invalidArgument
  | s => .error s!"unknown snapshot apply outcome {s}"

private def parsePodIdRaw (j : Json) : Except String (PodIdentityRaw String) := do
  checkAllowedKeys j
    [ "namespace", "service_account_name", "service_account_uid"
    , "pod_name", "pod_uid", "node_name", "node_uid" ]
  return
    { ns := ← getOptStr j "namespace"
    , serviceAccountName := ← getOptStr j "service_account_name"
    , serviceAccountUID := ← getOptStr j "service_account_uid"
    , podName := ← getOptStr j "pod_name"
    , podUID := ← getOptStr j "pod_uid"
    , nodeName := ← getOptStr j "node_name"
    , nodeUID := ← getOptStr j "node_uid" }

private def parsePodIdExt (j : Json) : Except String (PodIdExt String) := do
  let kind ← getNonEmptyStr j "kind"
  match kind with
  | "malformed" =>
      checkAllowedKeys j ["kind"]
      return .malformed
  | "decoded" =>
      checkAllowedKeys j ["kind", "raw"]
      return .decoded (← parsePodIdRaw (← getVal j "raw"))
  | s => throw s!"unknown pod_id_ext kind {s}"

private def parseLeafCert (j : Json) : Except String (LeafCert String) := do
  checkAllowedKeys j ["verified", "is_ca", "uris", "pod_id_exts"]
  let uris := (← getStrList j "uris" true).map strToOpt
  let extArr ← getArr j "pod_id_exts"
  let mut exts : List (PodIdExt String) := []
  for item in extArr do
    exts := (← parsePodIdExt item) :: exts
  return
    { verified := ← getBool j "verified"
    , isCA := ← getBool j "is_ca"
    , uris := uris
    , podIdExts := exts.reverse }

private def parseCallerCtx (j : Json) : Except String (CallerContext String) := do
  let tr ← getNonEmptyStr j "transport"
  let transport : PeerTransport String ← match tr with
    | "no_peer" =>
        checkAllowedKeys j ["transport", "bearer_jwt"]
        pure .noPeer
    | "non_tls" =>
        checkAllowedKeys j ["transport", "bearer_jwt"]
        pure .nonTLS
    | "tls_no_cert" =>
        checkAllowedKeys j ["transport", "bearer_jwt"]
        pure .tlsNoCert
    | "tls_cert" =>
        checkAllowedKeys j ["transport", "bearer_jwt", "cert"]
        pure (.tlsCert (← parseLeafCert (← getVal j "cert")))
    | s => throw s!"unknown transport {s}"
  return ⟨transport, ← getOptStr j "bearer_jwt"⟩

private def parseWorkerAssignment (j : Json) : Except String (WorkerAssignment String) := do
  checkAllowedKeys j ["worker", "node_name"]
  return ⟨← getOptStr j "worker", ← getOptStr j "node_name"⟩

private def parseActor (j : Json) : Except String (ActorRecord String) := do
  checkAllowedKeys j ["uid", "state", "assigned_node", "worker_assignment"]
  let wa ← match ← getOptObj j "worker_assignment" with
    | none => pure none
    | some wj => pure (some (← parseWorkerAssignment wj))
  return
    { uid := ← getNonEmptyStr j "uid"
    , state := ← parseActorState (← getNonEmptyStr j "state")
    , assignedNode := ← getOptStr j "assigned_node"
    , workerAssignment := wa }

private def parseSandboxEntry (j : Json) : Except String (SandboxEntry String) := do
  checkAllowedKeys j ["sandbox_class", "payload"]
  return ⟨← getNonEmptyStr j "sandbox_class", ← getNonEmptyStr j "payload"⟩

private def parseSandboxList (j : Json) (field : String) : Except String (List (SandboxEntry String)) := do
  let arr ← getArr j field
  let mut out : List (SandboxEntry String) := []
  for item in arr do
    out := (← parseSandboxEntry item) :: out
  return out.reverse

private def parseWorker (j : Json) : Except String (WorkerRecord String) := do
  checkAllowedKeys j ["node_name", "issued_epoch", "registered_epoch", "ips", "capacity", "sandbox_classes"]
  return
    { nodeName := ← getOptStr j "node_name"
    , issuedEpoch := ← getNat j "issued_epoch"
    , registeredEpoch := ← getNat j "registered_epoch"
    , ips := ← getStrList j "ips" false
    , capacity := ← getOptStr j "capacity"
    , sandboxClasses := ← parseSandboxList j "sandbox_classes" }

private def parseLookup {α : Type} (dec : Json → Except String α) (j : Json) : Except String (Lookup α) := do
  let kind ← getNonEmptyStr j "kind"
  match kind with
  | "not_found" =>
      checkAllowedKeys j ["kind"]
      return .notFound
  | "err" =>
      checkAllowedKeys j ["kind"]
      return .err
  | "found" =>
      checkAllowedKeys j ["kind", "value"]
      return .found (← dec (← getVal j "value"))
  | s => throw s!"unknown lookup kind {s}"

private def parseSnapshotEntry (j : Json) : Except String (SnapshotEntry String) := do
  checkAllowedKeys j ["gen", "uuid", "uri", "locality", "completed"]
  return
    { gen := ← getNat j "gen"
    , uuid := ← getNonEmptyStr j "uuid"
    , uri := ← getNonEmptyStr j "uri"
    , locality := ← getOptStr j "locality"
    , completed := ← getBool j "completed" }

private def parseWorkerOp (j : Json) : Except String (WorkerOp String) := do
  let kind ← getNonEmptyStr j "kind"
  match kind with
  | "acquire" =>
      checkAllowedKeys j ["kind", "caller", "req_valid", "write"]
      return .acquire
        (← parseCallerCtx (← getVal j "caller"))
        (← getBool j "req_valid")
        (← parseWriteOutcome (← getNonEmptyStr j "write"))
  | "register" =>
      checkAllowedKeys j ["kind", "caller", "req_valid", "epoch", "ips", "capacity", "write"]
      return .register
        (← parseCallerCtx (← getVal j "caller"))
        (← getBool j "req_valid")
        (← getNat j "epoch")
        (← getStrList j "ips" false)
        (← getNonEmptyStr j "capacity")
        (← parseWriteOutcome (← getNonEmptyStr j "write"))
  | "set_runtimes" =>
      checkAllowedKeys j ["kind", "caller", "req_valid", "epoch", "classes", "write"]
      return .setRuntimes
        (← parseCallerCtx (← getVal j "caller"))
        (← getBool j "req_valid")
        (← getNat j "epoch")
        (← parseSandboxList j "classes")
        (← parseWriteOutcome (← getNonEmptyStr j "write"))
  | s => throw s!"unknown worker op kind {s}"

private def evalLine (j : Json) : Except String Json := do
  match j with
  | .null => throw "must not be null"
  | _ => pure ()
  let op ← getNonEmptyStr j "op"
  match op with
  | "auth" =>
      checkAllowedKeys j ["op", "expected_spiffe_id", "caller"]
      let exp ← getOptStr j "expected_spiffe_id"
      let ctx ← parseCallerCtx (← getVal j "caller")
      return authResultJson (authenticate exp ctx)
  | "hosting" =>
      checkAllowedKeys j ["op", "actor"]
      let a ← parseActor (← getVal j "actor")
      return Json.mkObj [("hosting_node", optStrToJson (hostingNode a))]
  | "acquire_worker_epoch" =>
      checkAllowedKeys j ["op", "expected_spiffe_id", "caller", "req_valid", "worker", "write"]
      let exp ← getOptStr j "expected_spiffe_id"
      let ctx ← parseCallerCtx (← getVal j "caller")
      let inp : AcquireInput String :=
        { reqValid := ← getBool j "req_valid"
        , worker := ← parseLookup parseWorker (← getVal j "worker")
        , write := ← parseWriteOutcome (← getNonEmptyStr j "write") }
      return workerResultJson (evalAcquireEpoch exp ctx inp)
  | "register_worker" =>
      checkAllowedKeys j
        ["op", "expected_spiffe_id", "caller", "req_valid", "epoch", "ips", "capacity", "worker", "write"]
      let exp ← getOptStr j "expected_spiffe_id"
      let ctx ← parseCallerCtx (← getVal j "caller")
      let inp : RegisterInput String :=
        { reqValid := ← getBool j "req_valid"
        , epoch := ← getNat j "epoch"
        , ips := ← getStrList j "ips" false
        , capacity := ← getNonEmptyStr j "capacity"
        , worker := ← parseLookup parseWorker (← getVal j "worker")
        , write := ← parseWriteOutcome (← getNonEmptyStr j "write") }
      return workerResultJson (evalRegisterWorker exp ctx inp)
  | "set_worker_sandbox_runtimes" =>
      checkAllowedKeys j
        ["op", "expected_spiffe_id", "caller", "req_valid", "epoch", "classes", "worker", "write"]
      let exp ← getOptStr j "expected_spiffe_id"
      let ctx ← parseCallerCtx (← getVal j "caller")
      let inp : SetRuntimesInput String :=
        { reqValid := ← getBool j "req_valid"
        , epoch := ← getNat j "epoch"
        , classes := ← parseSandboxList j "classes"
        , worker := ← parseLookup parseWorker (← getVal j "worker")
        , write := ← parseWriteOutcome (← getNonEmptyStr j "write") }
      return workerResultJson (evalSetSandboxRuntimes exp ctx inp)
  | "mint_worker_actor_certificate" =>
      checkAllowedKeys j
        [ "op", "expected_spiffe_id", "caller", "req_valid", "req_worker"
        , "req_actor_uid", "actor", "csr_valid", "sign_ok" ]
      let exp ← getOptStr j "expected_spiffe_id"
      let ctx ← parseCallerCtx (← getVal j "caller")
      let inp : MintCertInput String :=
        { reqValid := ← getBool j "req_valid"
        , reqWorker := ← getOptStr j "req_worker"
        , reqActorUID := ← getNonEmptyStr j "req_actor_uid"
        , actor := ← parseLookup parseActor (← getVal j "actor")
        , csrValid := ← getBool j "csr_valid"
        , signOk := ← getBool j "sign_ok" }
      return Json.mkObj [("code", .str (evalMintCert exp ctx inp).name)]
  | "mint_worker_actor_jwt" =>
      checkAllowedKeys j
        ["op", "expected_spiffe_id", "caller", "req_valid", "req_actor_uid", "actor", "sign_ok"]
      let exp ← getOptStr j "expected_spiffe_id"
      let ctx ← parseCallerCtx (← getVal j "caller")
      let inp : MintJwtInput String :=
        { reqValid := ← getBool j "req_valid"
        , reqActorUID := ← getNonEmptyStr j "req_actor_uid"
        , actor := ← parseLookup parseActor (← getVal j "actor")
        , signOk := ← getBool j "sign_ok" }
      return Json.mkObj [("code", .str (evalMintJwt exp ctx inp).name)]
  | "request_actor_suspend" =>
      checkAllowedKeys j
        [ "op", "expected_spiffe_id", "caller", "req_valid", "req_worker"
        , "req_actor_uid", "worker", "actor", "control", "recheck" ]
      let exp ← getOptStr j "expected_spiffe_id"
      let ctx ← parseCallerCtx (← getVal j "caller")
      let inp : SuspendInput String :=
        { reqValid := ← getBool j "req_valid"
        , reqWorker := ← getNonEmptyStr j "req_worker"
        , reqActorUID := ← getNonEmptyStr j "req_actor_uid"
        , worker := ← parseLookup parseWorker (← getVal j "worker")
        , actor := ← parseLookup parseActor (← getVal j "actor")
        , control := ← parseSuspendOutcome (← getNonEmptyStr j "control")
        , recheck := ← parseRecheckOutcome (← getNonEmptyStr j "recheck") }
      return actionResultJson (evalRequestSuspend exp ctx inp)
  | "report_actor_crashed" =>
      checkAllowedKeys j
        [ "op", "expected_spiffe_id", "caller", "req_valid", "req_worker"
        , "req_actor_uid", "worker", "actor", "lease", "under_lease_actor", "write" ]
      let exp ← getOptStr j "expected_spiffe_id"
      let ctx ← parseCallerCtx (← getVal j "caller")
      let inp : CrashInput String :=
        { reqValid := ← getBool j "req_valid"
        , reqWorker := ← getNonEmptyStr j "req_worker"
        , reqActorUID := ← getNonEmptyStr j "req_actor_uid"
        , worker := ← parseLookup parseWorker (← getVal j "worker")
        , actor := ← parseLookup parseActor (← getVal j "actor")
        , lease := ← parseLeaseOutcome (← getNonEmptyStr j "lease")
        , underLeaseActor := ← parseLookup parseActor (← getVal j "under_lease_actor")
        , write := ← parseWriteOutcome (← getNonEmptyStr j "write") }
      return actionResultJson (evalReportCrashed exp ctx inp)
  | "report_actor_snapshot_state" =>
      checkAllowedKeys j
        [ "op", "expected_spiffe_id", "caller", "req_valid", "req_actor_uid"
        , "actor", "lease", "under_lease_actor", "apply", "write" ]
      let exp ← getOptStr j "expected_spiffe_id"
      let ctx ← parseCallerCtx (← getVal j "caller")
      let inp : ReportSnapshotInput String :=
        { reqValid := ← getBool j "req_valid"
        , reqActorUID := ← getNonEmptyStr j "req_actor_uid"
        , actor := ← parseLookup parseActor (← getVal j "actor")
        , lease := ← parseLeaseOutcome (← getNonEmptyStr j "lease")
        , underLeaseActor := ← parseLookup parseActor (← getVal j "under_lease_actor")
        , apply := ← parseSnapshotApply (← getNonEmptyStr j "apply")
        , write := ← parseWriteOutcome (← getNonEmptyStr j "write") }
      return actionResultJson (evalReportSnapshotState exp ctx inp)
  | "detach" =>
      checkAllowedKeys j ["op", "state", "assigned_node", "node", "up_to", "snapshots"]
      let st ← parseActorState (← getNonEmptyStr j "state")
      let an ← getOptStr j "assigned_node"
      let node ← getNonEmptyStr j "node"
      let upTo ← getNat j "up_to"
      let snapArr ← getArr j "snapshots"
      let mut snaps : List (SnapshotEntry String) := []
      for item in snapArr do
        snaps := (← parseSnapshotEntry item) :: snaps
      return detachResultJson (applyDetach st an snaps.reverse node upTo)
  | "worker_trace" =>
      checkAllowedKeys j ["op", "expected_spiffe_id", "initial", "ops"]
      let exp ← getOptStr j "expected_spiffe_id"
      let mut cur ← parseWorker (← getVal j "initial")
      let opArr ← getArr j "ops"
      let mut steps : Array Json := #[]
      for item in opArr do
        let wop ← parseWorkerOp item
        let res := stepWorker exp cur wop
        cur := res.next
        steps := steps.push (Json.mkObj
          [ ("code", .str res.code.name)
          , ("wrote", .bool res.wrote)
          , ("worker", workerJson res.next) ])
      return Json.mkObj [("steps", .arr steps)]
  | s => throw s!"unknown op {s}"

private def parseArgs : List String → Except String String
  | [] => .error "usage: trace_check workerservice <queries.ndjson>"
  | [p] =>
      if p.startsWith "-" then
        .error s!"trace_check workerservice: unknown flag {p}"
      else if p.isEmpty then
        .error "usage: trace_check workerservice <queries.ndjson>"
      else
        .ok p
  | a :: _ =>
      if a.startsWith "-" then
        .error s!"trace_check workerservice: unknown flag {a}"
      else
        .error "usage: trace_check workerservice <queries.ndjson>"

/-- Entry point for `trace_check workerservice <queries.ndjson>`. -/
def runOracle (args : List String) : IO UInt32 := do
  let path ← match parseArgs args with
    | .ok p => pure p
    | .error msg =>
        IO.eprintln msg
        return 2
  let lines ← try
      IO.FS.lines path
    catch e =>
      IO.eprintln s!"trace_check workerservice: reading {path}: {e}"
      return 1
  let mut lineNo : Nat := 0
  let mut out : Array String := #[]
  for raw in lines do
    lineNo := lineNo + 1
    if isBlankLine raw then
      continue
    match Json.parse raw >>= evalLine with
    | .error msg =>
        IO.eprintln s!"{path}:{lineNo}: {msg}"
        return 1
    | .ok resp =>
        out := out.push resp.compress
  if out.isEmpty then
    IO.eprintln s!"{path}: empty query file"
    return 1
  IO.print (String.intercalate "\n" out.toList ++ "\n")
  return 0

end Cli.WorkerService
