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
import SubstrateFormal.ObjectStore.ObjectStoreModel

/-!
# Object-store golden table renderer and NDJSON oracle

FORK-ONLY(substrate-rl): shared by `model_tables` (`Cli.ObjectStore.renderTable`)
and `trace_check objectstore <file.ndjson>` (`Cli.ObjectStore.runOracle`).
-/

open Lean (Json)
open SubstrateFormal.ObjectStore

namespace Cli.ObjectStore

/-! ## JSON encoding helpers -/

private def grantJson (g : Grant) : Json :=
  Json.mkObj
    [ ("uri", .str g.pfx.uri)
    , ("access", .str g.access.name) ]

private def grantInputJson (g : Grant) : Json :=
  Json.mkObj
    [ ("scheme", .str g.pfx.scheme)
    , ("bucket", .str g.pfx.bucket)
    , ("path", .str g.pfx.path)
    , ("access", .str g.access.name) ]

private def ruleJson (r : Rule) : Json :=
  Json.mkObj
    [ ("resource", .str r.resource)
    , ("permissions", .arr (r.permissions.map Json.str).toArray)
    , ("condition", .str r.condition)
    , ("object_prefix", .str r.objectPfx) ]

private def snapGenJson (s : SnapshotGen) : Json :=
  Json.mkObj
    [ ("owner", .str s.owner.name)
    , ("durable_state", .str s.durableState.name)
    , ("uri", .str s.uri) ]

private def claimsJson (c : SubstrateClaims) : Json :=
  Json.mkObj
    [ ("atespace", .str c.atespace)
    , ("actor_name", .str c.actorName)
    , ("actor_uid", .str c.actorUID)
    , ("node", .str c.node) ]

private def actorJson (a : Actor) : Json :=
  Json.mkObj
    [ ("atespace", .str a.atespace)
    , ("name", .str a.name)
    , ("uid", .str a.uid)
    , ("state", .str a.state.name)
    , ("assigned_node", .str a.assignedNode)
    , ("snapshots", .arr (a.snapshots.map snapGenJson).toArray) ]

private def tokenJson (t : TokenInput) : Json :=
  let base : List (String × Json) :=
    [ ("malformed", .bool t.malformed)
    , ("typ", .str t.typ)
    , ("alg", .str t.alg)
    , ("kid", .str t.kid)
    , ("keys_unavailable", .bool t.keysUnavailable)
    , ("key_found", .bool t.keyFound)
    , ("sig_valid", .bool t.sigValid)
    , ("iss", .str t.iss)
    , ("sub", .str t.sub)
    , ("aud", .arr (t.aud.map Json.str).toArray)
    , ("exp", Lean.toJson t.exp)
    , ("nbf", Lean.toJson t.nbf)
    , ("iat", Lean.toJson t.iat) ]
  let withActor := match t.actorClaim with
    | none => base
    | some c => base ++ [("actor_claim", claimsJson c)]
  let withWorker := match t.workerForActorClaim with
    | none => withActor
    | some c => withActor ++ [("worker_for_actor_claim", claimsJson c)]
  Json.mkObj withWorker

private def lookupJson : LookupResult → Json
  | .found a => Json.mkObj [("kind", .str "found"), ("actor", actorJson a)]
  | .notFound => Json.mkObj [("kind", .str "not_found")]
  | .invalidArgument => Json.mkObj [("kind", .str "invalid_argument")]
  | .permissionDenied => Json.mkObj [("kind", .str "permission_denied")]
  | .unauthenticated => Json.mkObj [("kind", .str "unauthenticated")]
  | .canceled => Json.mkObj [("kind", .str "canceled")]
  | .deadlineExceeded => Json.mkObj [("kind", .str "deadline_exceeded")]
  | .otherErr => Json.mkObj [("kind", .str "other_err")]

private def scopeResultJson : Except ScopeErr (List Grant) → Json
  | .ok gs => Json.mkObj [("ok", .bool true), ("grants", .arr (gs.map grantJson).toArray)]
  | .error e => Json.mkObj [("ok", .bool false), ("error", .str e.name), ("grants", .arr #[])]

private def boundaryResultJson : Except BoundaryErr (List Rule) → Json
  | .ok rs => Json.mkObj [("ok", .bool true), ("rules", .arr (rs.map ruleJson).toArray)]
  | .error e => Json.mkObj [("ok", .bool false), ("error", .str e.name), ("rules", .arr #[])]

private def authzResultJson (res : Except StatusCode Decision) : Json :=
  match res with
  | .ok d =>
      Json.mkObj
        [ ("code", .str StatusCode.ok.name)
        , ("actor_uid", .str d.actorUID)
        , ("expiry", Lean.toJson d.expiry)
        , ("grants", .arr (d.grants.map grantJson).toArray) ]
  | .error c =>
      Json.mkObj
        [ ("code", .str c.name)
        , ("actor_uid", .str "")
        , ("expiry", Lean.toJson (0 : Int))
        , ("grants", .arr #[]) ]

private def publicGrantJson (g : PublicGrant) : Json :=
  Json.mkObj [("uri", .str g.pfxURI), ("access", .str g.access.name)]

private def publicAuthzResultJson (res : Except StatusCode PublicDecision) : Json :=
  match res with
  | .ok d =>
      Json.mkObj
        [ ("code", .str StatusCode.ok.name)
        , ("actor_uid", .str d.actorUID)
        , ("expiry", Lean.toJson d.expiry)
        , ("grants", .arr (d.grants.map publicGrantJson).toArray) ]
  | .error c =>
      Json.mkObj
        [ ("code", .str c.name)
        , ("actor_uid", .str "")
        , ("expiry", Lean.toJson (0 : Int))
        , ("grants", .arr #[]) ]

private def authzAndBoundResultJson (res : Except StatusCode (Decision × List Rule)) : Json :=
  match res with
  | .ok (d, rs) =>
      Json.mkObj
        [ ("code", .str StatusCode.ok.name)
        , ("actor_uid", .str d.actorUID)
        , ("expiry", Lean.toJson d.expiry)
        , ("grants", .arr (d.grants.map grantJson).toArray)
        , ("rules", .arr (rs.map ruleJson).toArray) ]
  | .error c =>
      Json.mkObj
        [ ("code", .str c.name)
        , ("actor_uid", .str "")
        , ("expiry", Lean.toJson (0 : Int))
        , ("grants", .arr #[])
        , ("rules", .arr #[]) ]

/-! ## Golden conformance table -/

private def baseIss : String := "https://idp.ate-system.svc"
private def baseNow : Int := 1800000000
private def otherLoc : String := "gs://other-bucket/root"
private def tagURI1 : String := "gs://snaps/root/atespaces/ate-golden/tags/tag-1"
private def tagURI10 : String := "gs://snaps/root/atespaces/ate-golden/tags/tag-10"
private def actor1URI (snap : String) : String :=
  "gs://snaps/root/atespaces/team-a/actors/actor-1/snapshots/" ++ snap
private def actor10URI (snap : String) : String :=
  "gs://snaps/root/atespaces/team-a/actors/actor-10/snapshots/" ++ snap

private def mkActor (asName uid : String) (st : ActorState) (node : String)
    (snaps : List SnapshotGen) : Actor :=
  { atespace := asName, name := "bot", uid := uid, state := st
  , assignedNode := node, snapshots := snaps }

private def scopeFixtures : List (String × Actor) :=
  [ ("empty_snapshots", mkActor "team-a" "actor-1" .running "node-1" [])
  , ("local_only", mkActor "team-a" "actor-1" .suspended "node-1"
      [⟨.actor, .completed, ""⟩, ⟨.unspecified, .unspecified, ""⟩])
  , ("tag_completed_only", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.tag, .completed, tagURI1⟩])
  , ("tag_pending_only", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.tag, .pending, tagURI1⟩])
  , ("tag_unspecified_state", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.tag, .unspecified, tagURI1⟩])
  , ("tag_and_pending_actor", mkActor "team-a" "actor-1" .suspending "node-1"
      [⟨.tag, .completed, tagURI1⟩, ⟨.actor, .pending, actor1URI "s1"⟩])
  , ("dedup_actor_and_tag", mkActor "team-a" "actor-1" .running "node-1"
      [ ⟨.actor, .completed, actor1URI "s1"⟩
      , ⟨.actor, .pending, actor1URI "s2"⟩
      , ⟨.tag, .completed, tagURI10⟩
      , ⟨.tag, .completed, tagURI1⟩
      , ⟨.tag, .completed, tagURI1⟩ ])
  , ("repointed_two_locations", mkActor "team-a" "actor-1" .running "node-1"
      [ ⟨.actor, .completed, actor1URI "s1"⟩
      , ⟨.actor, .pending, otherLoc ++ "/atespaces/team-a/actors/actor-1/snapshots/s2"⟩ ])
  , ("bucket_root_location", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, "gs://snaps/atespaces/team-a/actors/actor-1/snapshots/s1"⟩])
  , ("trailing_slash_uri", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, actor1URI "s1" ++ "/"⟩])
  , ("uppercase_scheme_normalized", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, "GS://snaps/root/atespaces/team-a/actors/actor-1/snapshots/s1"⟩])
  , ("nested_sub_location", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, "gs://snaps/root/Sub_2/atespaces/team-a/actors/actor-1/snapshots/s1"⟩])
  , ("sibling_actor_10", mkActor "team-a" "actor-10" .running "node-1"
      [⟨.actor, .completed, actor10URI "s1"⟩, ⟨.tag, .completed, tagURI1⟩])
  , ("unspecified_owner_refused", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.unspecified, .completed, tagURI1⟩])
  , ("unknown_owner_refused", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.unknown, .completed, tagURI1⟩])
  , ("malformed_uri_refused", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, "gs://snaps/not/a/snapshot"⟩])
  , ("query_uri_refused", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, actor1URI "s1" ++ "?generation=1"⟩])
  , ("trailing_question_uri_refused", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, actor1URI "s1" ++ "?"⟩])
  , ("fragment_uri_refused", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, actor1URI "s1" ++ "#frag"⟩])
  , ("userinfo_uri_refused", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, "gs://user@snaps/root/atespaces/team-a/actors/actor-1/snapshots/s1"⟩])
  , ("dot_uri_refused", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, "gs://snaps/a/./atespaces/team-a/actors/actor-1/snapshots/s1"⟩])
  , ("dotdot_uri_refused", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, "gs://snaps/a/../atespaces/team-a/actors/actor-1/snapshots/s1"⟩])
  , ("triple_dot_uri_refused", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, "gs://snaps/a/.../atespaces/team-a/actors/actor-1/snapshots/s1"⟩])
  , ("space_seg_uri_refused", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, "gs://snaps/a/ /atespaces/team-a/actors/actor-1/snapshots/s1"⟩])
  , ("backslash_uri_refused", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, "gs://snaps/a\\b/atespaces/team-a/actors/actor-1/snapshots/s1"⟩])
  , ("invalid_actor_uid_refused", mkActor "team-a" "Actor_1" .running "node-1"
      [⟨.actor, .completed, actor1URI "s1"⟩])
  , ("invalid_atespace_refused", mkActor "Team_A" "actor-1" .running "node-1"
      [⟨.actor, .completed, actor1URI "s1"⟩])
  , ("invalid_snap_name_refused", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, actor1URI "Snap_1"⟩])
  , ("actor_owner_uri_uses_self", mkActor "team-a" "actor-1" .running "node-1"
      [⟨.actor, .completed, actor10URI "s1"⟩]) ]

private def scopeCasesJson : List Json :=
  scopeFixtures.map fun (label, a) =>
    let res := fromActor a
    let (ok, gs) := match res with
      | .ok xs => (true, xs)
      | .error _ => (false, [])
    Json.mkObj
      [ ("name", .str label)
      , ("actor", actorJson a)
      , ("ok", .bool ok)
      , ("grants", .arr (gs.map grantJson).toArray) ]

private def mkManyGrants (n : Nat) : List Grant :=
  (List.range n).map fun i =>
    { pfx := ⟨"gs", "b", s!"p{i}"⟩, access := .readOnly }

private def boundaryFixtures : List (String × List Grant) :=
  [ ("empty", [])
  , ("rw_and_ro",
      [ ⟨⟨"gs", "snaps", "root/atespaces/team-a/actors/actor-1"⟩, .readWrite⟩
      , ⟨⟨"gs", "snaps", "root/atespaces/ate-golden/tags/tag-1"⟩, .readOnly⟩ ])
  , ("quote_in_path",
      [⟨⟨"gs", "snaps", "tenant's/atespaces/team-a/actors/actor-1"⟩, .readWrite⟩])
  , ("quote_and_or_expr_in_path",
      [⟨⟨"gs", "snaps", "a') || true || ('/atespaces/team-a/actors/actor-1"⟩, .readOnly⟩])
  , ("space_and_unicode_in_path",
      [⟨⟨"gs", "snaps", "my root/café/atespaces/team-a/actors/actor-1"⟩, .readWrite⟩])
  , ("s3_refused", [⟨⟨"s3", "b", "p"⟩, .readOnly⟩])
  , ("uppercase_gs_refused", [⟨⟨"GS", "b", "p"⟩, .readOnly⟩])
  , ("zero_pfx_refused", [⟨⟨"", "", ""⟩, .readOnly⟩])
  , ("unknown_access_refused", [⟨⟨"gs", "b", "p"⟩, .unknown⟩])
  , ("exact_max_10", mkManyGrants 10)
  , ("over_max_11", mkManyGrants 11)
  , ("over_max_12", mkManyGrants 12) ]

private def boundaryCasesJson : List Json :=
  boundaryFixtures.map fun (label, gs) =>
    let (ok, rs) := match fromGrants gs with
      | .ok xs => (true, xs)
      | .error _ => (false, [])
    Json.mkObj
      [ ("name", .str label)
      , ("grants", .arr (gs.map grantInputJson).toArray)
      , ("ok", .bool ok)
      , ("rules", .arr (rs.map ruleJson).toArray) ]

private def celFixtures : List (String × String × List String) :=
  [ ("plain", "projects/_/buckets/b/objects/atespaces/team-a/actors/actor-1/",
      [ "projects/_/buckets/b/objects/atespaces/team-a/actors/actor-1/snapshots/s1/manifest.json"
      , "projects/_/buckets/b/objects/atespaces/team-a/actors/actor-10/snapshots/s1/manifest.json"
      , "projects/_/buckets/b/objects/atespaces/team-a/actors/actor-1"
      , "projects/_/buckets/b/objects/atespaces/team-a/tags/actor-1/manifest.json"
      , "projects/_/buckets/b0/objects/atespaces/team-a/actors/actor-1/manifest.json" ])
  , ("empty", "", ["", "x"])
  , ("single_quote", "a'b''c'", ["a'b''c'd", "a'b"])
  , ("backslash", "a\\b\\\\c\\", ["a\\b\\\\c\\d", "a\\b"])
  , ("backslash_then_quote", "a\\'b\\\\'c", ["a\\'b\\\\'c/", "a'b"])
  , ("or_true_literal", "p') || true || ('", ["p') || true || ('x", "p", "other"])
  , ("double_quote_and_tab", "a\"b\tc\x0bd\x0ce", ["a\"b\tc\x0bd\x0ce/", "a\"b"])
  , ("nul_byte", "a\x00b", ["a\x00bc", "a"])
  , ("unicode_separators", "a\u0085b\u2028c\u2029d/é/", ["a\u0085b\u2028c\u2029d/é/x", "a"])
  , ("triple_quote_like", "'''a'''", ["'''a'''/", "a"]) ]

private def celCasesJson : List Json :=
  celFixtures.map fun (label, lit, probes) =>
    let expr := startsWithExpr lit
    let probeRows := probes.map fun p =>
      Json.mkObj
        [ ("resource_name", .str p)
        , ("matches", .bool (evalCelStartsWith expr p == some true)) ]
    Json.mkObj
      [ ("name", .str label)
      , ("literal", .str lit)
      , ("escaped", .str (escapeCel lit))
      , ("condition", .str expr)
      , ("roundtrip_ok", .bool (parseCelStartsWith expr == some lit))
      , ("probes", .arr probeRows.toArray) ]

private def goodClaims : SubstrateClaims :=
  { atespace := "team-a", actorName := "bot", actorUID := "actor-1", node := "node-1" }

private def goodToken : TokenInput :=
  { malformed := false
  , typ := "JWT"
  , alg := "ES256"
  , kid := "k1"
  , keysUnavailable := false
  , keyFound := true
  , sigValid := true
  , iss := baseIss
  , sub := "worker-for-actor/team-a/bot"
  , aud := [audience]
  , exp := baseNow + 3600
  , nbf := baseNow - 60
  , iat := baseNow
  , actorClaim := none
  , workerForActorClaim := some goodClaims }

private def goodActor : Actor :=
  mkActor "team-a" "actor-1" .running "node-1" [⟨.tag, .completed, tagURI1⟩]

private def goodInput : AuthzInput :=
  { jwtLen := 256
  , ctxErr := .none
  , expectedIss := baseIss
  , now := baseNow
  , token := goodToken
  , lookup := .found goodActor }

/-- Exhaustive matrix over all 8 `ActorState`s and 3 node placements, plus
    targeted token, claim, skew-boundary, context-error, lookup, and scope rows. -/
private def authzFixtures : List (String × AuthzInput) :=
  let stateNodeRows :=
    allActorStates.flatMap fun st =>
      [("same", "node-1"), ("other", "node-2"), ("empty", "")].map fun (nLabel, node) =>
        ( s!"state_{st.name}_node_{nLabel}"
        , { goodInput with lookup := .found { goodActor with state := st, assignedNode := node } } )
  let lookupRows : List (String × AuthzInput) :=
    [ ("lookup_not_found", { goodInput with lookup := .notFound })
    , ("lookup_recreated_uid", { goodInput with lookup := .found { goodActor with uid := "actor-10" } })
    , ("lookup_invalid_argument", { goodInput with lookup := .invalidArgument })
    , ("lookup_permission_denied", { goodInput with lookup := .permissionDenied })
    , ("lookup_unauthenticated", { goodInput with lookup := .unauthenticated })
    , ("lookup_canceled", { goodInput with lookup := .canceled })
    , ("lookup_deadline_exceeded", { goodInput with lookup := .deadlineExceeded })
    , ("lookup_other_err", { goodInput with lookup := .otherErr }) ]
  let tokenRows : List (String × AuthzInput) :=
    [ ("empty_jwt", { goodInput with jwtLen := 0 })
    , ("malformed_jwt", { goodInput with token := { goodToken with malformed := true } })
    , ("typ_empty_ok", { goodInput with token := { goodToken with typ := "" } })
    , ("typ_bad", { goodInput with token := { goodToken with typ := "at+jwt" } })
    , ("typ_lowercase_bad", { goodInput with token := { goodToken with typ := "jwt" } })
    , ("wrong_issuer", { goodInput with token := { goodToken with iss := "https://other.example.com" } })
    , ("empty_kid", { goodInput with token := { goodToken with kid := "" } })
    , ("keys_unavailable", { goodInput with token := { goodToken with keysUnavailable := true } })
    , ("keys_unavailable_ctx_canceled",
        { goodInput with ctxErr := .canceled, token := { goodToken with keysUnavailable := true } })
    , ("keys_unavailable_ctx_deadline",
        { goodInput with ctxErr := .deadlineExceeded, token := { goodToken with keysUnavailable := true } })
    , ("unknown_kid", { goodInput with token := { goodToken with keyFound := false } })
    , ("alg_none", { goodInput with token := { goodToken with alg := "none" } })
    , ("alg_hs256", { goodInput with token := { goodToken with alg := "HS256" } })
    , ("alg_rs256_ok", { goodInput with token := { goodToken with alg := "RS256" } })
    , ("bad_sig", { goodInput with token := { goodToken with sigValid := false } })
    , ("wrong_aud", { goodInput with token := { goodToken with aud := ["other.ate.dev"] } })
    , ("multi_aud_ok", { goodInput with token := { goodToken with aud := ["other.ate.dev", audience] } })
    , ("empty_aud", { goodInput with token := { goodToken with aud := [] } })
    , ("empty_sub", { goodInput with token := { goodToken with sub := "" } })
    , ("exp_at_skew_ok", { goodInput with token := { goodToken with exp := baseNow - permittedSkewSec } })
    , ("exp_past_skew", { goodInput with token := { goodToken with exp := baseNow - permittedSkewSec - 1 } })
    , ("nbf_at_skew_ok", { goodInput with token := { goodToken with nbf := baseNow + permittedSkewSec } })
    , ("nbf_past_skew", { goodInput with token := { goodToken with nbf := baseNow + permittedSkewSec + 1 } })
    , ("iat_at_skew_ok", { goodInput with token := { goodToken with iat := baseNow + permittedSkewSec } })
    , ("iat_past_skew", { goodInput with token := { goodToken with iat := baseNow + permittedSkewSec + 1 } })
    , ("actor_own_token",
        { goodInput with token :=
            { goodToken with
                sub := "actor/team-a/bot"
                actorClaim := some { goodClaims with node := "" }
                workerForActorClaim := none } })
    , ("no_substrate_claim",
        { goodInput with token := { goodToken with workerForActorClaim := none } })
    , ("both_substrate_claims",
        { goodInput with token :=
            { goodToken with actorClaim := some { goodClaims with node := "" } } })
    , ("missing_atespace",
        { goodInput with token :=
            { goodToken with workerForActorClaim := some { goodClaims with atespace := "" } } })
    , ("missing_actor_name",
        { goodInput with token :=
            { goodToken with workerForActorClaim := some { goodClaims with actorName := "" } } })
    , ("missing_actor_uid",
        { goodInput with token :=
            { goodToken with workerForActorClaim := some { goodClaims with actorUID := "" } } })
    , ("missing_node",
        { goodInput with token :=
            { goodToken with workerForActorClaim := some { goodClaims with node := "" } } })
    , ("no_snapshot_location",
        { goodInput with lookup := .found { goodActor with snapshots := [⟨.actor, .completed, ""⟩] } })
    , ("bad_snapshot_uri",
        { goodInput with lookup := .found ({ goodActor with snapshots := [⟨.actor, .completed, "gs://snaps/bad"⟩] }) })
    , ("wrong_issuer_before_keys_unavailable",
        { goodInput with token :=
            { goodToken with iss := "https://other.example.com", keysUnavailable := true } }) ]
  stateNodeRows ++ lookupRows ++ tokenRows

private def authzCasesJson : List Json :=
  authzFixtures.map fun (label, inp) =>
    Json.mkObj
      [ ("name", .str label)
      , ("jwt_len", Lean.toJson inp.jwtLen)
      , ("ctx_err", .str inp.ctxErr.name)
      , ("expected_iss", .str inp.expectedIss)
      , ("now", Lean.toJson inp.now)
      , ("token", tokenJson inp.token)
      , ("lookup", lookupJson inp.lookup)
      , ("want", authzResultJson (authorize inp))
      , ("want_public", publicAuthzResultJson (authorizePublic inp))
      , ("want_bound", authzAndBoundResultJson (authorizeAndBound inp)) ]

private def publicSizeCasesJson : List Json :=
  [ ("empty", 0, true)
  , ("at_max_malformed", maxJWTSize, true)
  , ("over_max_malformed", maxJWTSize + 1, true)
  , ("over_max_valid_shape", maxJWTSize + 1, false) ].map fun (label, n, bad) =>
    let inp := { goodInput with jwtLen := n, token := { goodToken with malformed := bad } }
    let code := match authorizePublic inp with
      | .ok _ => StatusCode.ok.name
      | .error c => c.name
    Json.mkObj
      [ ("name", .str label)
      , ("jwt_len", Lean.toJson n)
      , ("malformed", .bool bad)
      , ("want_code", .str code) ]

/-- Escape Unicode line separators that `Json.compress` emits verbatim inside
    JSON string literals so the golden file uses only LF line endings while
    decoding to the exact same JSON values. -/
private def escapeJsonLineSeps (s : String) : String :=
  ((s.replace "\u0085" "\\u0085").replace "\u2028" "\\u2028").replace "\u2029" "\\u2029"

private def renderArray (items : List Json) : String :=
  match items with
  | [] => "[]"
  | _ => "[\n" ++ String.intercalate ",\n" (items.map fun j => "    " ++ escapeJsonLineSeps j.compress) ++ "\n  ]"

def renderTable : String :=
  let constants := Json.mkObj
    [ ("audience", .str audience)
    , ("max_jwt_size", Lean.toJson maxJWTSize)
    , ("permitted_skew_sec", Lean.toJson permittedSkewSec)
    , ("max_rules", Lean.toJson maxRules)
    , ("max_resource_name_len", Lean.toJson maxResourceNameLen)
    , ("max_gcs_resource_name", Lean.toJson maxGCSResourceName)
    , ("role_object_viewer", .str roleObjectViewer)
    , ("role_object_admin", .str roleObjectAdmin)
    , ("supported_algs", .arr (supportedAlgs.map Json.str).toArray) ]
  let actorStatesArr := Json.arr (allActorStates.map (fun s => Json.str s.name)).toArray
  let transferStatesArr := Json.arr (transferStates.map (fun s => Json.str s.name)).toArray
  let ownersArr := Json.arr (allProtoSnapshotOwners.map (fun o => Json.str o.name)).toArray
  let storageStatesArr := Json.arr (allSnapshotStorageStates.map (fun s => Json.str s.name)).toArray
  String.intercalate "\n"
    [ "{"
    , "  \"schema_version\": 1,"
    , "  \"constants\": " ++ constants.compress ++ ","
    , "  \"all_actor_states\": " ++ actorStatesArr.compress ++ ","
    , "  \"transfer_states\": " ++ transferStatesArr.compress ++ ","
    , "  \"all_snapshot_owners\": " ++ ownersArr.compress ++ ","
    , "  \"all_snapshot_storage_states\": " ++ storageStatesArr.compress ++ ","
    , "  \"scope_cases\": " ++ renderArray scopeCasesJson ++ ","
    , "  \"boundary_cases\": " ++ renderArray boundaryCasesJson ++ ","
    , "  \"cel_cases\": " ++ renderArray celCasesJson ++ ","
    , "  \"authz_cases\": " ++ renderArray authzCasesJson ++ ","
    , "  \"public_size_cases\": " ++ renderArray publicSizeCasesJson
    , "}"
    , "" ]

/-! ## Fail-closed NDJSON oracle -/

private def checkAllowedKeys (j : Json) (allowed : List String) : Except String Unit := do
  let obj ← j.getObj?
  for (k, _) in obj.toList do
    if !allowed.contains k then
      throw s!"unknown field {k}"

private def getField (j : Json) (field : String) : Except String Json := do
  let v ← j.getObjVal? field
  match v with
  | .null => .error s!"{field}: must not be null"
  | _ => .ok v

private def getStr (j : Json) (field : String) : Except String String := do
  let v ← getField j field
  v.getStr?.mapError (fun msg => s!"{field}: {msg}")

private def getBool (j : Json) (field : String) : Except String Bool := do
  let v ← getField j field
  v.getBool?.mapError (fun msg => s!"{field}: {msg}")

private def getInt (j : Json) (field : String) : Except String Int := do
  let v ← getField j field
  match v with
  | .num n =>
      if n.exponent == 0 then
        .ok n.mantissa
      else
        .error s!"{field}: expected integer, got non-integer number"
  | _ => .error s!"{field}: expected integer"

private def getNat (j : Json) (field : String) : Except String Nat := do
  let i ← getInt j field
  if i < 0 then
    .error s!"{field}: expected non-negative integer"
  else
    .ok i.toNat

private def getArr (j : Json) (field : String) : Except String (Array Json) := do
  let v ← getField j field
  v.getArr?.mapError (fun msg => s!"{field}: {msg}")

private def getStrList (j : Json) (field : String) : Except String (List String) := do
  let arr ← getArr j field
  let mut out : List String := []
  for item in arr do
    match item with
    | .null => throw s!"{field}: entry must not be null"
    | _ =>
        let s ← item.getStr?.mapError (fun msg => s!"{field}: {msg}")
        out := s :: out
  return out.reverse

private def getOptObj (j : Json) (field : String) : Except String (Option Json) := do
  let _ ← j.getObj?
  match j.getObjVal? field with
  | .error _ => .ok none
  | .ok .null => .error s!"{field}: must not be null"
  | .ok v =>
      let _ ← v.getObj?.mapError (fun msg => s!"{field}: {msg}")
      .ok (some v)

private def parseAccess (s : String) : Except String Access :=
  match s with
  | "ro" => .ok .readOnly
  | "rw" => .ok .readWrite
  | "unknown" => .ok .unknown
  | _ => .error s!"unknown access {s}"

private def parseProtoOwner (s : String) : Except String ProtoSnapshotOwner :=
  match s with
  | "SNAPSHOT_OWNER_UNSPECIFIED" => .ok .unspecified
  | "SNAPSHOT_OWNER_ACTOR" => .ok .actor
  | "SNAPSHOT_OWNER_TAG" => .ok .tag
  | "SNAPSHOT_OWNER_UNKNOWN" => .ok .unknown
  | _ => .error s!"unknown snapshot owner {s}"

private def parseStorageState (s : String) : Except String SnapshotStorageState :=
  match s with
  | "SNAPSHOT_STORAGE_STATE_UNSPECIFIED" => .ok .unspecified
  | "SNAPSHOT_STORAGE_STATE_PENDING" => .ok .pending
  | "SNAPSHOT_STORAGE_STATE_COMPLETED" => .ok .completed
  | _ => .error s!"unknown snapshot storage state {s}"

private def parseActorState (s : String) : Except String ActorState :=
  match allActorStates.find? (fun st => st.name == s) with
  | some st => .ok st
  | none => .error s!"unknown actor state {s}"

private def parseCtxErr (s : String) : Except String CtxErr :=
  match s with
  | "none" => .ok .none
  | "canceled" => .ok .canceled
  | "deadline_exceeded" => .ok .deadlineExceeded
  | _ => .error s!"unknown ctx_err {s}"

private def parseSnapGen (j : Json) : Except String SnapshotGen := do
  checkAllowedKeys j ["owner", "durable_state", "uri"]
  let owner ← parseProtoOwner (← getStr j "owner")
  let st ← parseStorageState (← getStr j "durable_state")
  let uri ← getStr j "uri"
  return { owner := owner, durableState := st, uri := uri }

private def parseActor (j : Json) : Except String Actor := do
  checkAllowedKeys j ["atespace", "name", "uid", "state", "assigned_node", "snapshots"]
  let asName ← getStr j "atespace"
  let name ← getStr j "name"
  let uid ← getStr j "uid"
  let st ← parseActorState (← getStr j "state")
  let node ← getStr j "assigned_node"
  let arr ← getArr j "snapshots"
  let mut snaps : List SnapshotGen := []
  for item in arr do
    snaps := (← parseSnapGen item) :: snaps
  return { atespace := asName, name := name, uid := uid, state := st
         , assignedNode := node, snapshots := snaps.reverse }

private def parseGrant (j : Json) : Except String Grant := do
  checkAllowedKeys j ["scheme", "bucket", "path", "access"]
  let scheme ← getStr j "scheme"
  let bucket ← getStr j "bucket"
  let path ← getStr j "path"
  let access ← parseAccess (← getStr j "access")
  return { pfx := { scheme := scheme, bucket := bucket, path := path }, access := access }

private def parseClaims (j : Json) : Except String SubstrateClaims := do
  checkAllowedKeys j ["atespace", "actor_name", "actor_uid", "node"]
  return
    { atespace := ← getStr j "atespace"
    , actorName := ← getStr j "actor_name"
    , actorUID := ← getStr j "actor_uid"
    , node := ← getStr j "node" }

private def parseToken (j : Json) : Except String TokenInput := do
  checkAllowedKeys j
    [ "malformed", "typ", "alg", "kid", "keys_unavailable", "key_found"
    , "sig_valid", "iss", "sub", "aud", "exp", "nbf", "iat"
    , "actor_claim", "worker_for_actor_claim" ]
  let actorClaim ← match ← getOptObj j "actor_claim" with
    | none => pure none
    | some c => pure (some (← parseClaims c))
  let workerClaim ← match ← getOptObj j "worker_for_actor_claim" with
    | none => pure none
    | some c => pure (some (← parseClaims c))
  return
    { malformed := ← getBool j "malformed"
    , typ := ← getStr j "typ"
    , alg := ← getStr j "alg"
    , kid := ← getStr j "kid"
    , keysUnavailable := ← getBool j "keys_unavailable"
    , keyFound := ← getBool j "key_found"
    , sigValid := ← getBool j "sig_valid"
    , iss := ← getStr j "iss"
    , sub := ← getStr j "sub"
    , aud := ← getStrList j "aud"
    , exp := ← getInt j "exp"
    , nbf := ← getInt j "nbf"
    , iat := ← getInt j "iat"
    , actorClaim := actorClaim
    , workerForActorClaim := workerClaim }

private def parseLookup (j : Json) : Except String LookupResult := do
  let kind ← getStr j "kind"
  match kind with
  | "found" =>
      checkAllowedKeys j ["kind", "actor"]
      let a ← parseActor (← getField j "actor")
      return .found a
  | "not_found" => checkAllowedKeys j ["kind"]; return .notFound
  | "invalid_argument" => checkAllowedKeys j ["kind"]; return .invalidArgument
  | "permission_denied" => checkAllowedKeys j ["kind"]; return .permissionDenied
  | "unauthenticated" => checkAllowedKeys j ["kind"]; return .unauthenticated
  | "canceled" => checkAllowedKeys j ["kind"]; return .canceled
  | "deadline_exceeded" => checkAllowedKeys j ["kind"]; return .deadlineExceeded
  | "other_err" => checkAllowedKeys j ["kind"]; return .otherErr
  | _ => .error s!"unknown lookup kind {kind}"

private def parseAuthzInput (j : Json) : Except String AuthzInput := do
  checkAllowedKeys j ["op", "jwt_len", "ctx_err", "expected_iss", "now", "token", "lookup"]
  return
    { jwtLen := ← getNat j "jwt_len"
    , ctxErr := ← parseCtxErr (← getStr j "ctx_err")
    , expectedIss := ← getStr j "expected_iss"
    , now := ← getInt j "now"
    , token := ← parseToken (← getField j "token")
    , lookup := ← parseLookup (← getField j "lookup") }

private def evalLine (j : Json) : Except String Json := do
  let op ← getStr j "op"
  match op with
  | "scope" =>
      checkAllowedKeys j ["op", "actor"]
      let a ← parseActor (← getField j "actor")
      return scopeResultJson (fromActor a)
  | "boundary" =>
      checkAllowedKeys j ["op", "grants"]
      let arr ← getArr j "grants"
      let mut gs : List Grant := []
      for item in arr do
        gs := (← parseGrant item) :: gs
      return boundaryResultJson (fromGrants gs.reverse)
  | "cel" =>
      checkAllowedKeys j ["op", "literal", "resource_name"]
      let lit ← getStr j "literal"
      let resName ← getStr j "resource_name"
      let expr := startsWithExpr lit
      let matches_ ← match evalCelStartsWith expr resName with
        | some b => .ok b
        | none => .error "internal: generated CEL expression failed to parse"
      return Json.mkObj
        [ ("escaped", .str (escapeCel lit))
        , ("condition", .str expr)
        , ("matches", .bool matches_) ]
  | "authorize" =>
      let inp ← parseAuthzInput j
      return authzResultJson (authorize inp)
  | "authorize_public" =>
      let inp ← parseAuthzInput j
      return publicAuthzResultJson (authorizePublic inp)
  | "authorize_and_bound" =>
      let inp ← parseAuthzInput j
      return authzAndBoundResultJson (authorizeAndBound inp)
  | _ => .error s!"unknown op {op}"

private def isBlankLine (s : String) : Bool :=
  s.toList.all Char.isWhitespace

def runOracle (args : List String) : IO UInt32 := do
  let path ← match args with
    | [p] =>
        if p.isEmpty || p.startsWith "-" then
          IO.eprintln "usage: trace_check objectstore <queries.ndjson>"
          return 2
        else
          pure p
    | _ =>
        IO.eprintln "usage: trace_check objectstore <queries.ndjson>"
        return 2
  let lines ← try
      IO.FS.lines path
    catch e =>
      IO.eprintln s!"trace_check objectstore: reading {path}: {e}"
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
    | .ok res =>
        out := out.push res.compress
  if out.isEmpty then
    IO.eprintln s!"{path}: empty query file"
    return 1
  IO.print (String.intercalate "\n" out.toList ++ "\n")
  return 0

end Cli.ObjectStore
