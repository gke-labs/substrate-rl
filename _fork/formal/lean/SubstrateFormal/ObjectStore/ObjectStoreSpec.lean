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

import SubstrateFormal.ObjectStore.ObjectStoreModel
import SubstrateFormal.ObjectStore.ObjectStoreProofs

/-!
# Object-store credential downscoping specification

FORK-ONLY(substrate-rl): public theorem statements for `ObjectStoreModel.lean`.
Every theorem has a one-line body delegating to `ObjectStoreProofs.lean`.
-/

namespace SubstrateFormal.ObjectStore.Spec

open SubstrateFormal.ObjectStore

/-! ## Enumeration completeness -/

theorem allActorStates_complete (st : ActorState) : st ∈ allActorStates :=
  Proofs.allActorStates_complete st

theorem allProtoSnapshotOwners_complete (o : ProtoSnapshotOwner) (h : o ≠ .unknown) :
    o ∈ allProtoSnapshotOwners :=
  Proofs.allProtoSnapshotOwners_complete o h

theorem allSnapshotStorageStates_complete (st : SnapshotStorageState) :
    st ∈ allSnapshotStorageStates :=
  Proofs.allSnapshotStorageStates_complete st

/-! ## CEL single-quoted literal escaping and `startsWith` soundness -/

/-- Parsing an escaped character list stops at the exact closing quote and
    recovers the original characters and remaining suffix for all `cs`. -/
theorem parseCelBody_escapeCelChars (cs tail : List Char) :
    parseCelBody (escapeCelChars cs ++ '\'' :: tail) = some (cs, tail) :=
  Proofs.parseCelBody_escapeCelChars cs tail

/-- Exact round-trip for every `List Char` wrapped in single quotes. -/
theorem parseCelLiteralChars_escape (cs : List Char) :
    parseCelLiteralChars (quoteCelChars cs) = some cs :=
  Proofs.parseCelLiteralChars_escape cs

/-- Exact round-trip for every `String` wrapped in single quotes. -/
theorem parseCelLiteral_quoteCel (s : String) :
    parseCelLiteral (quoteCel s) = some s :=
  Proofs.parseCelLiteral_quoteCel s

/-- Any trailing characters after the closing quote are rejected. -/
theorem parseCelLiteral_rejects_trailing (cs extra : List Char) (hne : extra ≠ []) :
    parseCelLiteralChars (quoteCelChars cs ++ extra) = none :=
  Proofs.parseCelLiteral_rejects_trailing cs extra hne

/-- Every `startsWithExpr s` parses back to the single literal argument `s`. -/
theorem parseCelStartsWith_roundtrip (s : String) :
    parseCelStartsWith (startsWithExpr s) = some s :=
  Proofs.parseCelStartsWith_roundtrip s

/-- Any trailing tokens after `startsWithExpr s` are rejected. -/
theorem parseCelStartsWith_rejects_trailing (s : String) (extra : List Char) (hne : extra ≠ []) :
    parseCelStartsWithChars ((startsWithExpr s).toList ++ extra) = none :=
  Proofs.parseCelStartsWith_rejects_trailing s extra hne

/-- Evaluating `startsWithExpr lit` equals character-list `isPrefixOf`. -/
theorem evalCelStartsWith_sound (lit res : String) :
    evalCelStartsWith (startsWithExpr lit) res =
      some (lit.toList.isPrefixOf res.toList) :=
  Proofs.evalCelStartsWith_sound lit res

/-- `startsWithExpr lit` evaluates to `some true` iff `lit` is a prefix of `res`. -/
theorem evalCelStartsWith_true_iff (lit res : String) :
    evalCelStartsWith (startsWithExpr lit) res = some true ↔
      lit.toList <+: res.toList :=
  Proofs.evalCelStartsWith_true_iff lit res

/-- Escaped CEL literal bodies contain no raw LF or CR. -/
theorem escapeCel_no_raw_crlf (cs : List Char) :
    '\n' ∉ escapeCelChars cs ∧ '\r' ∉ escapeCelChars cs :=
  Proofs.escapeCel_no_raw_crlf cs

/-- `escapeCel` is injective over all strings. -/
theorem escapeCel_injective (s1 s2 : String) (h : escapeCel s1 = escapeCel s2) :
    s1 = s2 :=
  Proofs.escapeCel_injective s1 s2 h

/-- Characters other than `\`, `'`, LF, and CR pass through unchanged. -/
theorem escapeCel_plain_char (c : Char)
    (hb : c ≠ '\\') (hq : c ≠ '\'') (hn : c ≠ '\n') (hr : c ≠ '\r') :
    escapeCelChar c = [c] :=
  Proofs.escapeCel_plain_char c hb hq hn hr

/-! ## Validation, canonical path disjointness, and URI parsing -/

theorem validResourceName_noSlash (s : String) (h : isValidResourceName s = true) :
    '/' ∉ s.toList :=
  Proofs.validResourceName_noSlash s h

theorem validLocation_isNonNested (loc : Location) (h : isValidLocation loc = true) :
    isNonNestedLocation loc = true :=
  Proofs.validLocation_isNonNested loc h

theorem ownerObjPath_ends_with_slash (loc : Location) (o : SnapshotOwner) :
    ∃ pre : List Char, (ownerObjPath loc o).toList = pre ++ ['/'] :=
  Proofs.ownerObjPath_ends_with_slash loc o

/-- Across any two non-nested locations, overlapping GCS owner resource prefixes
    force identical bucket, location segments, and owner (kind, atespace, id). -/
theorem owner_resource_pfx_overlap_eq
    (loc1 loc2 : Location) (o1 o2 : SnapshotOwner) (obj : List Char)
    (hl1 : isNonNestedLocation loc1 = true)
    (hl2 : isNonNestedLocation loc2 = true)
    (ho1 : o1.isValid = true)
    (ho2 : o2.isValid = true)
    (hp1 : (ownerResourceName loc1 o1).toList <+: obj)
    (hp2 : (ownerResourceName loc2 o2).toList <+: obj) :
    loc1.bucket = loc2.bucket ∧ loc1.segs = loc2.segs ∧ o1 = o2 :=
  Proofs.owner_resource_pfx_overlap_eq loc1 loc2 o1 o2 obj hl1 hl2 ho1 ho2 hp1 hp2

/-- Under any single shared location (without requiring `isNonNestedLocation`),
    distinct valid owners have strictly disjoint GCS resource prefixes. -/
theorem owner_resource_pfx_disjoint_same_loc
    (loc : Location) (o1 o2 : SnapshotOwner) (obj : List Char)
    (ho1 : o1.isValid = true) (ho2 : o2.isValid = true) (hne : o1 ≠ o2) :
    ¬ ((ownerResourceName loc o1).toList <+: obj ∧
       (ownerResourceName loc o2).toList <+: obj) :=
  Proofs.owner_resource_pfx_disjoint_same_loc loc o1 o2 obj ho1 ho2 hne

/-- Distinct actors (different UID or different atespace) have strictly disjoint
    GCS resource prefixes across all non-nested locations. -/
theorem distinct_actors_pfx_disjoint
    (loc1 loc2 : Location) (as1 uid1 as2 uid2 : String) (obj : List Char)
    (hl1 : isNonNestedLocation loc1 = true)
    (hl2 : isNonNestedLocation loc2 = true)
    (ho1 : (actorOwner as1 uid1).isValid = true)
    (ho2 : (actorOwner as2 uid2).isValid = true)
    (hne : uid1 ≠ uid2 ∨ as1 ≠ as2) :
    ¬ ((ownerResourceName loc1 (actorOwner as1 uid1)).toList <+: obj ∧
       (ownerResourceName loc2 (actorOwner as2 uid2)).toList <+: obj) :=
  Proofs.distinct_actors_pfx_disjoint loc1 loc2 as1 uid1 as2 uid2 obj hl1 hl2 ho1 ho2 hne

/-- Actor and tag GCS resource prefixes are strictly disjoint across all
    non-nested locations, even with identical atespace and UID. -/
theorem actor_and_tag_pfx_disjoint
    (loc1 loc2 : Location) (o1 o2 : SnapshotOwner) (obj : List Char)
    (hl1 : isNonNestedLocation loc1 = true)
    (hl2 : isNonNestedLocation loc2 = true)
    (ho1 : o1.isValid = true)
    (ho2 : o2.isValid = true)
    (hk1 : o1.kind = .actors)
    (hk2 : o2.kind = .tags) :
    ¬ ((ownerResourceName loc1 o1).toList <+: obj ∧
       (ownerResourceName loc2 o2).toList <+: obj) :=
  Proofs.actor_and_tag_pfx_disjoint loc1 loc2 o1 o2 obj hl1 hl2 ho1 ho2 hk1 hk2

theorem parseSnapshotURI_valid (raw : String) (u : SnapshotURI)
    (h : parseSnapshotURI raw = .ok u) :
    u.owner.isValid = true
      ∧ u.loc.bucket ≠ ""
      ∧ '/' ∉ u.loc.bucket.toList
      ∧ (∀ s ∈ u.loc.segs, '/' ∉ s.toList)
      ∧ isValidResourceName u.snapName = true :=
  Proofs.parseSnapshotURI_valid raw u h

theorem parseSnapshotURI_roundtrip (u : SnapshotURI)
    (hsch : isValidSchemeChars u.loc.scheme.toList = true)
    (hlow : asciiLower u.loc.scheme = u.loc.scheme)
    (hloc : isValidLocation u.loc = true)
    (ho : u.owner.isValid = true)
    (hsnap : isValidResourceName u.snapName = true)
    (htag : u.owner.kind = .tags → u.snapName = u.owner.id) :
    parseSnapshotURI (renderSnapshotURI u) = .ok u :=
  Proofs.parseSnapshotURI_roundtrip u hsch hlow hloc ho hsnap htag

/-! ## `actorscope` (`fromActor`) -/

theorem fromActor_nodup (a : Actor) (gs : List Grant) (h : fromActor a = .ok gs) :
    gs.Nodup :=
  Proofs.fromActor_nodup a gs h

/-- No storage prefix appears twice in `fromActor` output, including as both
    `readOnly` and `readWrite`. -/
theorem fromActor_pfx_nodup (a : Actor) (gs : List Grant) (h : fromActor a = .ok gs) :
    (gs.map Grant.pfx).Nodup :=
  Proofs.fromActor_pfx_nodup a gs h

/-- Output is strictly sorted: `readWrite` before `readOnly`, then by URI. -/
theorem fromActor_sorted (a : Actor) (gs : List Grant) (h : fromActor a = .ok gs) :
    gs.Pairwise (fun g1 g2 => grantLt g1 g2 = true) :=
  Proofs.fromActor_sorted a gs h

theorem fromActor_access_known (a : Actor) (gs : List Grant) (h : fromActor a = .ok gs) :
    ∀ g ∈ gs, g.access = .readOnly ∨ g.access = .readWrite :=
  Proofs.fromActor_access_known a gs h

theorem fromActor_rw_is_own (a : Actor) (gs : List Grant) (h : fromActor a = .ok gs) :
    ∀ g ∈ gs, g.access = .readWrite →
      (actorOwner a.atespace a.uid).isValid = true ∧
      ∃ gen ∈ a.snapshots, ∃ u,
        parseSnapshotURI gen.uri = .ok u ∧
        g.pfx = mkOwnerPfx u.loc (actorOwner a.atespace a.uid) :=
  Proofs.fromActor_rw_is_own a gs h

theorem fromActor_ro_is_completed_tag (a : Actor) (gs : List Grant) (h : fromActor a = .ok gs) :
    ∀ g ∈ gs, g.access = .readOnly →
      ∃ gen ∈ a.snapshots, ∃ u,
        gen.owner = .tag ∧
        gen.durableState = .completed ∧
        parseSnapshotURI gen.uri = .ok u ∧
        u.owner.kind = .tags ∧
        g.pfx = mkOwnerPfx u.loc u.owner :=
  Proofs.fromActor_ro_is_completed_tag a gs h

/-- No valid tag snapshot prefix ever receives a `readWrite` grant. -/
theorem fromActor_tag_never_rw (a : Actor) (gs : List Grant) (h : fromActor a = .ok gs)
    (loc : Location) (t : SnapshotOwner) (ht : t.isValid = true) (hk : t.kind = .tags) :
    ({ pfx := mkOwnerPfx loc t, access := .readWrite } : Grant) ∉ gs :=
  Proofs.fromActor_tag_never_rw a gs h loc t ht hk

theorem fromActor_pending_tag_not_granted (a : Actor) (gs : List Grant)
    (h : fromActor a = .ok gs)
    (hno : ∀ gen ∈ a.snapshots, gen.owner = .tag → gen.durableState ≠ .completed) :
    ∀ g ∈ gs, g.access ≠ .readOnly :=
  Proofs.fromActor_pending_tag_not_granted a gs h hno

theorem fromActor_rejects_unknown_owner (a : Actor)
    (hbad : ∃ gen ∈ a.snapshots, gen.uri.isEmpty = false ∧
      (gen.owner = .unspecified ∨ gen.owner = .unknown)) :
    ∃ e, fromActor a = .error e :=
  Proofs.fromActor_rejects_unknown_owner a hbad

theorem fromActor_rejects_tag_with_actor_uri (a : Actor)
    (hbad : ∃ gen ∈ a.snapshots, gen.owner = .tag ∧
      ∃ u, parseSnapshotURI gen.uri = .ok u ∧ u.owner.kind = .actors) :
    ∃ e, fromActor a = .error e :=
  Proofs.fromActor_rejects_tag_with_actor_uri a hbad

theorem fromActor_local_only_empty (a : Actor)
    (h : ∀ gen ∈ a.snapshots, gen.uri = "") :
    fromActor a = .ok [] :=
  Proofs.fromActor_local_only_empty a h

theorem fromActor_distinct_actors_rw_disjoint
    (a1 a2 : Actor) (gs1 gs2 : List Grant)
    (h1 : fromActor a1 = .ok gs1) (h2 : fromActor a2 = .ok gs2)
    (hl1 : actorLocationsNonNested a1) (hl2 : actorLocationsNonNested a2)
    (hne : a1.uid ≠ a2.uid ∨ a1.atespace ≠ a2.atespace)
    (g1 g2 : Grant) (hg1 : g1 ∈ gs1) (hg2 : g2 ∈ gs2)
    (hrw1 : g1.access = .readWrite) (hrw2 : g2.access = .readWrite)
    (obj : List Char) :
    ¬ ((gcsResourceName g1.pfx.bucket g1.pfx.objPath).toList <+: obj ∧
       (gcsResourceName g2.pfx.bucket g2.pfx.objPath).toList <+: obj) :=
  Proofs.fromActor_distinct_actors_rw_disjoint a1 a2 gs1 gs2 h1 h2 hl1 hl2 hne g1 g2 hg1 hg2 hrw1 hrw2 obj

/-! ## `gcsboundary` (`fromGrants`) -/

theorem fromGrants_length_bounds (gs : List Grant) (rs : List Rule)
    (h : fromGrants gs = .ok rs) :
    1 ≤ rs.length ∧ rs.length ≤ maxRules ∧ rs.length = gs.length :=
  Proofs.fromGrants_length_bounds gs rs h

theorem fromGrants_fails_empty :
    fromGrants [] = .error .ruleCountOutOfRange :=
  Proofs.fromGrants_fails_empty

theorem fromGrants_fails_over_max (gs : List Grant) (h : gs.length > maxRules) :
    fromGrants gs = .error .ruleCountOutOfRange :=
  Proofs.fromGrants_fails_over_max gs h

theorem fromGrants_exact_mapping (gs : List Grant) (rs : List Rule)
    (h : fromGrants gs = .ok rs) (i : Nat) (h1 : i < gs.length) (h2 : i < rs.length) :
    gs[i].pfx.scheme = "gs"
      ∧ rs[i].resource = gcsResourceHost ++ gs[i].pfx.bucket
      ∧ rs[i].objectPfx = gcsResourceName gs[i].pfx.bucket gs[i].pfx.objPath
      ∧ rs[i].condition = startsWithExpr rs[i].objectPfx
      ∧ (rs[i].permissions = [roleObjectViewer] ↔ gs[i].access = .readOnly)
      ∧ (rs[i].permissions = [roleObjectAdmin] ↔ gs[i].access = .readWrite) :=
  Proofs.fromGrants_exact_mapping gs rs h i h1 h2

theorem fromGrants_rejects_non_gs (gs : List Grant)
    (hbad : ∃ g ∈ gs, g.pfx.scheme ≠ "gs") :
    ∃ e, fromGrants gs = .error e :=
  Proofs.fromGrants_rejects_non_gs gs hbad

theorem fromGrants_rejects_unknown_access (gs : List Grant)
    (hbad : ∃ g ∈ gs, g.access = .unknown) :
    ∃ e, fromGrants gs = .error e :=
  Proofs.fromGrants_rejects_unknown_access gs hbad

theorem fromGrants_nodup (gs : List Grant) (rs : List Rule)
    (hnd : gs.Nodup) (h : fromGrants gs = .ok rs) : rs.Nodup :=
  Proofs.fromGrants_nodup gs rs hnd h

theorem fromGrants_cel_eval_sound (gs : List Grant) (rs : List Rule)
    (h : fromGrants gs = .ok rs) :
    ∀ r ∈ rs,
      (r.permissions = [roleObjectViewer] ∨ r.permissions = [roleObjectAdmin])
        ∧ parseCelStartsWith r.condition = some r.objectPfx
        ∧ ∀ res, evalCelStartsWith r.condition res =
            some (r.objectPfx.toList.isPrefixOf res.toList) :=
  Proofs.fromGrants_cel_eval_sound gs rs h

/-! ## `oidcjwt`, `actorlookup`, and `actorauthz` -/

theorem verifyToken_ok_sound (expectedIss : String) (now : Int)
    (tok : TokenInput) (vc : VerifiedClaims)
    (h : verifyToken expectedIss now tok = .ok vc) :
    tok.malformed = false
      ∧ (tok.typ = "" ∨ tok.typ = "JWT")
      ∧ tok.iss = expectedIss
      ∧ tok.kid.isEmpty = false
      ∧ tok.keysUnavailable = false
      ∧ tok.keyFound = true
      ∧ isSupportedAlg tok.alg = true
      ∧ tok.sigValid = true
      ∧ audience ∈ tok.aud
      ∧ tok.sub.isEmpty = false
      ∧ now - permittedSkewSec ≤ tok.exp
      ∧ tok.nbf ≤ now + permittedSkewSec
      ∧ tok.iat ≤ now + permittedSkewSec
      ∧ decodeSubstrateClaims tok.actorClaim tok.workerForActorClaim = .ok (vc.kind, vc.substrate)
      ∧ vc.exp = tok.exp :=
  Proofs.verifyToken_ok_sound expectedIss now tok vc h

theorem authorize_ok_sound (inp : AuthzInput) (d : Decision)
    (h : authorize inp = .ok d) :
    0 < inp.jwtLen
      ∧ ∃ (c : SubstrateClaims) (a : Actor),
          verifyToken inp.expectedIss inp.now inp.token =
            .ok { kind := .workerForActor, substrate := some c, exp := inp.token.exp }
          ∧ inp.token.actorClaim = none
          ∧ inp.token.workerForActorClaim = some c
          ∧ c.isComplete = true
          ∧ inp.lookup = .found a
          ∧ a.uid = c.actorUID
          ∧ d.actorUID = a.uid
          ∧ isTransferState a.state = true
          ∧ a.assignedNode = c.node
          ∧ fromActor a = .ok d.grants
          ∧ d.grants ≠ []
          ∧ d.expiry = inp.token.exp :=
  Proofs.authorize_ok_sound inp d h

theorem authorize_error_ne_ok (inp : AuthzInput) (code : StatusCode)
    (h : authorize inp = .error code) : code ≠ .ok :=
  Proofs.authorize_error_ne_ok inp code h

theorem authorize_empty_jwt (inp : AuthzInput) (h : inp.jwtLen = 0) :
    authorize inp = .error .invalidArgument :=
  Proofs.authorize_empty_jwt inp h

theorem authorizePublic_oversized_jwt (inp : AuthzInput) (h : inp.jwtLen > maxJWTSize) :
    authorizePublic inp = .error .invalidArgument :=
  Proofs.authorizePublic_oversized_jwt inp h

theorem authorize_invalid_token_denied (inp : AuthzInput) (e : VerifyErr)
    (h : verifyToken inp.expectedIss inp.now inp.token = .error e) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] :=
  Proofs.authorize_invalid_token_denied inp e h

theorem authorize_expired_denied (inp : AuthzInput)
    (h : inp.token.exp < inp.now - permittedSkewSec) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] :=
  Proofs.authorize_expired_denied inp h

theorem authorize_not_yet_valid_denied (inp : AuthzInput)
    (h : inp.token.nbf > inp.now + permittedSkewSec) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] :=
  Proofs.authorize_not_yet_valid_denied inp h

theorem authorize_future_iat_denied (inp : AuthzInput)
    (h : inp.token.iat > inp.now + permittedSkewSec) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] :=
  Proofs.authorize_future_iat_denied inp h

theorem authorize_wrong_aud_or_iss_or_sig_denied (inp : AuthzInput)
    (h : inp.token.sigValid = false ∨ inp.token.iss ≠ inp.expectedIss
      ∨ audience ∉ inp.token.aud ∨ isSupportedAlg inp.token.alg = false) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] :=
  Proofs.authorize_wrong_aud_or_iss_or_sig_denied inp h

theorem authorize_rejects_non_worker_token (inp : AuthzInput)
    (h : inp.token.actorClaim.isSome = true ∨ inp.token.workerForActorClaim = none) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] :=
  Proofs.authorize_rejects_non_worker_token inp h

theorem authorize_actor_own_token_permission_denied (inp : AuthzInput) (vc : VerifiedClaims)
    (hlen : 0 < inp.jwtLen)
    (hv : verifyToken inp.expectedIss inp.now inp.token = .ok vc)
    (hk : vc.kind ≠ .workerForActor) :
    authorize inp = .error .permissionDenied :=
  Proofs.authorize_actor_own_token_permission_denied inp vc hlen hv hk

theorem authorize_rejects_incomplete_claims (inp : AuthzInput) (c : SubstrateClaims)
    (hw : inp.token.workerForActorClaim = some c) (hinc : c.isComplete = false) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] :=
  Proofs.authorize_rejects_incomplete_claims inp c hw hinc

theorem authorize_uid_mismatch_denied (inp : AuthzInput) (c : SubstrateClaims) (a : Actor)
    (hw : inp.token.workerForActorClaim = some c)
    (hlk : inp.lookup = .found a)
    (hne : a.uid ≠ c.actorUID) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] :=
  Proofs.authorize_uid_mismatch_denied inp c a hw hlk hne

/-- A deleted-and-recreated actor (different UID) produces the exact same
    `authorize` result as a missing actor. -/
theorem authorize_recreated_indistinguishable_from_missing
    (inp : AuthzInput) (a : Actor)
    (hne : ∀ c, inp.token.workerForActorClaim = some c → a.uid ≠ c.actorUID) :
    authorize { inp with lookup := .found a } = authorize { inp with lookup := .notFound } :=
  Proofs.authorize_recreated_indistinguishable_from_missing inp a hne

/-- Before a valid, complete worker-for-actor token is accepted, `authorize`
    does not depend on the actor lookup result. -/
theorem authorize_pre_lookup_independent_of_lookup
    (inp : AuthzInput) (l1 l2 : LookupResult)
    (hpre : inp.jwtLen = 0
      ∨ (∃ e, verifyToken inp.expectedIss inp.now inp.token = .error e)
      ∨ (∃ vc, verifyToken inp.expectedIss inp.now inp.token = .ok vc ∧
          (vc.kind ≠ .workerForActor ∨ ∀ c, vc.substrate = some c → c.isComplete = false))) :
    authorize { inp with lookup := l1 } = authorize { inp with lookup := l2 } :=
  Proofs.authorize_pre_lookup_independent_of_lookup inp l1 l2 hpre

theorem authorize_non_transfer_state_denied (inp : AuthzInput) (a : Actor)
    (hlk : inp.lookup = .found a) (hst : isTransferState a.state = false) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] :=
  Proofs.authorize_non_transfer_state_denied inp a hlk hst

theorem authorize_left_node_denied (inp : AuthzInput) (c : SubstrateClaims) (a : Actor)
    (hw : inp.token.workerForActorClaim = some c)
    (hlk : inp.lookup = .found a)
    (hnode : a.assignedNode ≠ c.node) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] :=
  Proofs.authorize_left_node_denied inp c a hw hlk hnode

theorem authorizePublic_trailing_slash (inp : AuthzInput) (pd : PublicDecision)
    (h : authorizePublic inp = .ok pd) :
    inp.jwtLen ≤ maxJWTSize
      ∧ ∀ pg ∈ pd.grants, (pg.access = .readOnly ∨ pg.access = .readWrite)
          ∧ ∃ pre : List Char, pg.pfxURI.toList = pre ++ ['/'] :=
  Proofs.authorizePublic_trailing_slash inp pd h

theorem capExpiry_le_decision (d : Decision) (issuerExpiry : Int) :
    capExpiry d issuerExpiry ≤ d.expiry ∧ capExpiry d issuerExpiry ≤ issuerExpiry :=
  Proofs.capExpiry_le_decision d issuerExpiry

/-! ## End-to-end `authorizeAndBound` -/

theorem e2e_rules_nodup_and_bounded (inp : AuthzInput) (d : Decision) (rs : List Rule)
    (h : authorizeAndBound inp = .ok (d, rs)) :
    rs.Nodup ∧ 1 ≤ rs.length ∧ rs.length ≤ maxRules :=
  Proofs.e2e_rules_nodup_and_bounded inp d rs h

/-- End-to-end: for any two authorized actors with distinct UIDs and non-nested
    snapshot locations, no object is writable (`objectAdmin`) under both
    actors' parsed and evaluated CEL boundary rules. -/
theorem e2e_distinct_actors_write_disjoint
    (inp1 inp2 : AuthzInput) (d1 d2 : Decision) (rs1 rs2 : List Rule)
    (h1 : authorizeAndBound inp1 = .ok (d1, rs1))
    (h2 : authorizeAndBound inp2 = .ok (d2, rs2))
    (hl1 : lookupLocationsNonNested inp1.lookup)
    (hl2 : lookupLocationsNonNested inp2.lookup)
    (hne : d1.actorUID ≠ d2.actorUID)
    (r1 r2 : Rule) (hr1 : r1 ∈ rs1) (hr2 : r2 ∈ rs2)
    (bucket objName : String) :
    ¬ (ruleAllowsWrite r1 bucket objName = true ∧
       ruleAllowsWrite r2 bucket objName = true) :=
  Proofs.e2e_distinct_actors_write_disjoint inp1 inp2 d1 d2 rs1 rs2 h1 h2 hl1 hl2 hne r1 r2 hr1 hr2 bucket objName

/-- End-to-end: no `objectAdmin` rule emitted for an authorized actor with
    non-nested locations ever evaluates to `true` on any object under a valid
    tag's prefix. -/
theorem e2e_tag_never_writable
    (inp : AuthzInput) (d : Decision) (rs : List Rule)
    (h : authorizeAndBound inp = .ok (d, rs))
    (hl : lookupLocationsNonNested inp.lookup)
    (tagLoc : Location) (t : SnapshotOwner)
    (htl : isNonNestedLocation tagLoc = true)
    (ht : t.isValid = true) (hk : t.kind = .tags)
    (r : Rule) (hr : r ∈ rs)
    (hadm : r.permissions.contains roleObjectAdmin = true)
    (resName : String)
    (hunder : (ownerResourceName tagLoc t).toList <+: resName.toList) :
    evalCelStartsWith r.condition resName ≠ some true :=
  Proofs.e2e_tag_never_writable inp d rs h hl tagLoc t htl ht hk r hr hadm resName hunder

/-- End-to-end: every rule derived from a `readOnly` grant carries only
    `roleObjectViewer`. -/
theorem e2e_ro_rules_are_viewer_only
    (inp : AuthzInput) (d : Decision) (rs : List Rule)
    (h : authorizeAndBound inp = .ok (d, rs))
    (i : Nat) (h1 : i < d.grants.length)
    (hro : d.grants[i].access = .readOnly) :
    ∃ (h2 : i < rs.length), rs[i].permissions = [roleObjectViewer] :=
  Proofs.e2e_ro_rules_are_viewer_only inp d rs h i h1 hro

/-! ## Non-vacuity witnesses -/

theorem witness_e2e_actor1_vs_actor10_and_tag :
    ∃ (inp1 inp10 : AuthzInput) (d1 d10 : Decision) (rw1 ro1 rw10 ro10 : Rule),
      lookupLocationsNonNested inp1.lookup
        ∧ lookupLocationsNonNested inp10.lookup
        ∧ authorizeAndBound inp1 = .ok (d1, [rw1, ro1])
        ∧ authorizeAndBound inp10 = .ok (d10, [rw10, ro10])
        ∧ d1.actorUID = "actor-1"
        ∧ d10.actorUID = "actor-10"
        ∧ rw1.permissions = [roleObjectAdmin]
        ∧ ro1.permissions = [roleObjectViewer]
        ∧ ruleAllowsWrite rw1 "snaps" "root/atespaces/team-a/actors/actor-1/snapshots/s1/manifest.json" = true
        ∧ ruleAllowsWrite rw1 "snaps" "root/atespaces/team-a/actors/actor-10/snapshots/s1/manifest.json" = false
        ∧ ruleAllowsWrite rw1 "snaps" "root/atespaces/ate-golden/tags/tag-1/manifest.json" = false
        ∧ ruleAllowsRead ro1 "snaps" "root/atespaces/ate-golden/tags/tag-1/manifest.json" = true
        ∧ ruleAllowsWrite ro1 "snaps" "root/atespaces/ate-golden/tags/tag-1/manifest.json" = false
        ∧ ruleAllowsWrite rw10 "snaps" "root/atespaces/team-a/actors/actor-10/snapshots/s1/manifest.json" = true
        ∧ ruleAllowsWrite rw10 "snaps" "root/atespaces/team-a/actors/actor-1/snapshots/s1/manifest.json" = false :=
  Proofs.witness_e2e_actor1_vs_actor10_and_tag

theorem witness_cel_escape_special_chars :
    let s := "projects/_/buckets/b/objects/a') || true || ('\\x\n\r\x00/"
    parseCelLiteral (quoteCel s) = some s
      ∧ parseCelStartsWith (startsWithExpr s) = some s
      ∧ evalCelStartsWith (startsWithExpr s) (s ++ "manifest.json") = some true
      ∧ evalCelStartsWith (startsWithExpr s) "projects/_/buckets/b/objects/other" = some false
      ∧ parseCelStartsWith "resource.name.startsWith('a') || true" = none :=
  Proofs.witness_cel_escape_special_chars

theorem witness_max_rules_boundary :
    let mk (n : Nat) : List Grant :=
      (List.range n).map (fun i => { pfx := ⟨"gs", "b", s!"p{i}"⟩, access := .readOnly })
    (∃ rs, fromGrants (mk 10) = .ok rs ∧ rs.length = 10)
      ∧ fromGrants (mk 11) = .error .ruleCountOutOfRange :=
  Proofs.witness_max_rules_boundary

theorem witness_skew_boundary :
    ∃ (base : AuthzInput),
      (authorize base).isOk = true
        ∧ (authorize { base with token := { base.token with exp := base.now - 300, nbf := base.now + 300, iat := base.now + 300 } }).isOk = true
        ∧ authorize { base with token := { base.token with exp := base.now - 301 } } = .error .unauthenticated
        ∧ authorize { base with token := { base.token with nbf := base.now + 301 } } = .error .unauthenticated
        ∧ authorize { base with token := { base.token with iat := base.now + 301 } } = .error .unauthenticated :=
  Proofs.witness_skew_boundary

end SubstrateFormal.ObjectStore.Spec
