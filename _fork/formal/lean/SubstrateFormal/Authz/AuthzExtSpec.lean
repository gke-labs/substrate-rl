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

import SubstrateFormal.Authz.AuthzExtModel
import SubstrateFormal.Authz.AuthzExtProofs

/-!
# Extended authorization specification

Public theorem statements for `AuthzExtModel`, `FgaAst`, and `FgaGenerated`.
Every theorem delegates in one line to `AuthzExtProofs`, which the Lean kernel
checks.

Covers:
1. Exact agreement between `FgaGenerated.generatedFgaModel` (parsed from
   `cmd/ateapi/internal/authz/model.fga` by `_fork/formal/tools/gen_fga_lean.py`)
   and `AuthzModel` across all 11 types, 82 relations (59 `can_*`, 23
   non-`can_*`), and all graphs and `user`/`node` principals (`Principal Id`).
2. Unbounded round-trip decoding, injectivity, delimiter freedom, cross-type
   disjointness, `contextualTuples` parent recovery, and `AuthKind` isolation
   for `authz_util.go` encoders and `authorizer.go` `scopeCheckKey` /
   `scopeFlightKey`.
3. The strict target cache, `singleflight`, and TTL contract (distinct from
   `AuthzModel.CheckCacheState`): local freshness after post-commit
   invalidation (including ambiguous commit outcomes), peer TTL bounds for
   `scopeGet` and `singleflight` followers, and `mtls` vs `jwt` isolation.
4. Non-vacuity witnesses for each section.
-/

namespace SubstrateFormal.Authz.ExtSpec

/-! ## 1. `FgaGenerated` equivalence with `AuthzModel` -/

/-- `anyAllowed` agrees with `List.any` on every list of direct types. -/
theorem anyAllowed_eq_any {T : Type} (f : T → Bool) (ts : List T) :
    anyAllowed f ts = ts.any f :=
  ExtProofs.anyAllowed_eq_any f ts

/-- The parsed `model.fga` declares OpenFGA schema version `1.1`. -/
theorem fga_schema_version : generatedFgaModel.schemaVersion = "1.1" :=
  ExtProofs.fga_schema_version

/-- The parsed `model.fga` declares exactly 11 object types. -/
theorem fga_types_length : generatedFgaModel.types.length = 11 :=
  ExtProofs.fga_types_length

/-- The parsed `model.fga` type names match `AuthzModel.allObjTypes` in order. -/
theorem fga_types_match_names :
    generatedFgaModel.types.map generatedFgaModel.typeName =
      allObjTypes.map ObjType.name :=
  ExtProofs.fga_types_match_names

/-- Every `FgaType` constructor appears in `generatedFgaModel.types`. -/
theorem fga_types_complete (t : FgaType) : t ∈ generatedFgaModel.types :=
  ExtProofs.fga_types_complete t

/-- `generatedFgaModel.types` contains no duplicate entries. -/
theorem fga_types_nodup : generatedFgaModel.types.Nodup :=
  ExtProofs.fga_types_nodup

/-- `fgaTypeToObjType` followed by `objTypeToFgaType` is the identity. -/
theorem fga_type_roundtrip_to_obj (t : FgaType) :
    objTypeToFgaType (fgaTypeToObjType t) = t :=
  ExtProofs.fga_type_roundtrip_to_obj t

/-- `objTypeToFgaType` followed by `fgaTypeToObjType` is the identity. -/
theorem fga_type_roundtrip_to_fga (t : ObjType) :
    fgaTypeToObjType (objTypeToFgaType t) = t :=
  ExtProofs.fga_type_roundtrip_to_fga t

/-- `fgaTypeToObjType` preserves the OpenFGA object type name. -/
theorem fgaTypeToObjType_name (t : FgaType) :
    (fgaTypeToObjType t).name = t.name :=
  ExtProofs.fgaTypeToObjType_name t

/-- The parsed `model.fga` declares exactly 82 relations. -/
theorem fga_relations_length : generatedFgaModel.relations.length = 82 :=
  ExtProofs.fga_relations_length

/-- Every `FgaRel` constructor appears in `generatedFgaModel.relations`. -/
theorem fga_relations_complete (r : FgaRel) : r ∈ generatedFgaModel.relations :=
  ExtProofs.fga_relations_complete r

/-- `generatedFgaModel.relations` contains no duplicate entries. -/
theorem fga_relations_nodup : generatedFgaModel.relations.Nodup :=
  ExtProofs.fga_relations_nodup

/-- The 59 `can_*` relations in `generatedFgaModel` match
    `AuthzModel.allPermissions` in `(type, relation)` order. -/
theorem fga_can_relations_match :
    (generatedFgaModel.relations.filter FgaRel.isCan).length = 59
      ∧ (generatedFgaModel.relations.filter FgaRel.isCan).map
          (fun r => (generatedFgaModel.typeName (generatedFgaModel.relOwner r),
                     generatedFgaModel.relName r)) =
        allPermissions.map (fun p => (p.objType.name, p.relName)) :=
  ExtProofs.fga_can_relations_match

/-- The 23 non-`can_*` relations in `generatedFgaModel` match
    `AuthzModel.allNonCanRelations` in `(type, relation)` order. -/
theorem fga_non_can_relations_match :
    (generatedFgaModel.relations.filter (fun r => !r.isCan)).length = 23
      ∧ (generatedFgaModel.relations.filter (fun r => !r.isCan)).map
          (fun r => (generatedFgaModel.typeName (generatedFgaModel.relOwner r),
                     generatedFgaModel.relName r)) =
        allNonCanRelations.map (fun p => (p.1.name, p.2)) :=
  ExtProofs.fga_non_can_relations_match

/-- `permToFgaRel` preserves the `can_*` flag, owner type name, and relation
    name for every `Permission`. -/
theorem permToFgaRel_matches_name (perm : Permission) :
    (permToFgaRel perm).isCan = true
      ∧ (permToFgaRel perm).owner.name = perm.objType.name
      ∧ (permToFgaRel perm).name = perm.relName :=
  ExtProofs.permToFgaRel_matches_name perm

/-- Every direct `[type]` restriction in `generatedFgaModel` is mapped to a
    field of `AuthzModel.Graph`, so adding a new direct clause (such as
    `[user]` on another relation) cannot silently evaluate to `false`. -/
theorem fga_all_direct_types_mapped (r : FgaRel) (t : FgaType)
    (ht : t ∈ fgaExprDirectTypes (generatedFgaModel.ruleOf r)) :
    isMappedFgaDirect t r = true :=
  ExtProofs.fga_all_direct_types_mapped r t ht

/-- Every tupleset referenced by a `from` clause in `generatedFgaModel` is
    mapped to an edge list in `graphFgaEdges`. -/
theorem fga_all_tuplesets_mapped (r : FgaRel) (ts : FgaRel)
    (hts : ts ∈ fgaExprTuplesets (generatedFgaModel.ruleOf r)) :
    isMappedFgaTupleset ts = true :=
  ExtProofs.fga_all_tuplesets_mapped r ts hts

/-- Principal-direct and tupleset-direct mappings are disjoint: principal-direct
    entries only cover `user` and `node`, while tupleset-direct entries only
    cover non-principal types backed by `isMappedFgaTupleset`. -/
theorem fga_mapped_direct_split (t : FgaType) (r : FgaRel) :
    (isMappedPrincipalDirect t r = true → t = .user ∨ t = .node)
      ∧ (isMappedTuplesetDirect t r = true →
          t ≠ .user ∧ t ≠ .node ∧ isMappedFgaTupleset r = true)
      ∧ ¬ (isMappedPrincipalDirect t r = true ∧ isMappedTuplesetDirect t r = true) :=
  ExtProofs.fga_mapped_direct_split t r

/-- `isMappedPrincipalDirect` holds iff `graphFgaHasDirect` can return `true`
    for some `Graph Nat` and `Principal Nat`. -/
theorem fga_principal_direct_matches_graph (t : FgaType) (r : FgaRel) :
    isMappedPrincipalDirect t r = true ↔
      ∃ (g : Graph Nat) (p : Principal Nat), graphFgaHasDirect g t r p 0 = true :=
  ExtProofs.fga_principal_direct_matches_graph t r

/-- No `can_*` relation in `generatedFgaModel` transitively reaches any direct
    clause outside `isMappedPrincipalDirect` (such as a structural tupleset
    edge or non-`user`/`node` type). -/
theorem fga_can_only_principal_direct (r : FgaRel) (hr : r.isCan = true)
    (fuel : Nat) (hfuel : fuel ≥ generatedFgaMaxDepth) :
    evalFgaRel generatedFgaModel
      { hasDirect := fun t rel _ _ => !isMappedPrincipalDirect t rel
      , edges := fun _ => [(0, 0)] }
      (.user 0) fuel r 0 = false :=
  ExtProofs.fga_can_only_principal_direct r hr fuel hfuel

/-- For every graph, `user`/`node` principal (`Principal Id`), and all 59
    `can_*` permissions, evaluating the parsed `model.fga` AST with any
    `fuel ≥ generatedFgaMaxDepth` returns the exact same boolean as
    `AuthzModel.eval`. -/
theorem fga_eval_eq_model_eval {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (t : CheckTarget Id) (fuel : Nat)
    (hfuel : fuel ≥ generatedFgaMaxDepth) :
    evalFgaTarget g p fuel t = eval g p t :=
  ExtProofs.fga_eval_eq_model_eval g p t fuel hfuel

/-- For every graph, `user`/`node` principal (`Principal Id`), and object ID,
    all 14 non-`can_*` role and `host_node` relations in `generatedFgaModel`
    agree with `AuthzModel` for any `fuel ≥ generatedFgaMaxDepth`. -/
theorem fga_eval_roles_eq_model {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (oid : Id) (fuel : Nat)
    (hfuel : fuel ≥ generatedFgaMaxDepth) :
    let ev := evalFgaRel generatedFgaModel (graphFgaInterp g) p fuel
    ev .global__owner oid = isGlobalOwner g p oid
      ∧ ev .global__viewer oid = isGlobalViewer g p oid
      ∧ ev .global__controller oid = isGlobalController g p oid
      ∧ ev .global__egress_gateway oid = isGlobalEgressGateway g p oid
      ∧ ev .global__ingress_router oid = isGlobalIngressRouter g p oid
      ∧ ev .global__api_server_sidecar oid = isGlobalApiServerSidecar g p oid
      ∧ ev .atespace__owner oid = isAtespaceOwner g p oid
      ∧ ev .atespace__editor oid = isAtespaceEditor g p oid
      ∧ ev .atespace__viewer oid = isAtespaceViewer g p oid
      ∧ ev .atespace__egress_gateway oid = isAtespaceEgressGateway g p oid
      ∧ ev .atespace__ingress_router oid = isAtespaceIngressRouter g p oid
      ∧ ev .atespace__api_server_sidecar oid = isAtespaceApiServerSidecar g p oid
      ∧ ev .worker__host_node oid = isWorkerHostNode g p oid
      ∧ ev .actor__host_node oid = isActorHostNode g p oid :=
  ExtProofs.fga_eval_roles_eq_model g p oid fuel hfuel

/-! ## 2. Encoder round-trips, injectivity, disjointness, and `ScopeCheckKey` -/

/-- `tupleReplacer` encoding round-trips on every `List Char`. -/
theorem decodeTupleChars_encodeTupleChars (cs : List Char) :
    decodeTupleChars (encodeTupleChars cs) = some cs :=
  ExtProofs.decodeTupleChars_encodeTupleChars cs

/-- `objectIDReplacer` encoding round-trips on every `List Char`. -/
theorem decodeObjectIDChars_encodeObjectIDChars (cs : List Char) :
    decodeObjectIDChars (encodeObjectIDChars cs) = some cs :=
  ExtProofs.decodeObjectIDChars_encodeObjectIDChars cs

/-- `tupleReplacer` encoding round-trips on every `String`. -/
theorem decodeTuple_encodeTuple (s : String) :
    decodeTuple (encodeTuple s) = some s :=
  ExtProofs.decodeTuple_encodeTuple s

/-- `objectIDReplacer` encoding round-trips on every `String`. -/
theorem decodeObjectID_encodeObjectID (s : String) :
    decodeObjectID (encodeObjectID s) = some s :=
  ExtProofs.decodeObjectID_encodeObjectID s

/-- `tupleReplacer` output never contains `:`, `#`, ASCII space, or `*`. -/
theorem encodeTupleChars_no_delims (cs : List Char) (d : Char)
    (hd : d = ':' ∨ d = '#' ∨ d = ' ' ∨ d = '*') :
    d ∉ encodeTupleChars cs :=
  ExtProofs.encodeTupleChars_no_delims cs d hd

/-- `objectIDReplacer` output never contains `:`, `#`, ASCII space, `*`, or
    `/`. -/
theorem encodeObjectIDChars_no_delims (cs : List Char) (d : Char)
    (hd : d = ':' ∨ d = '#' ∨ d = ' ' ∨ d = '*' ∨ d = '/') :
    d ∉ encodeObjectIDChars cs :=
  ExtProofs.encodeObjectIDChars_no_delims cs d hd

/-- `atespacedID` round-trips for all `(atespace, name)` string pairs. -/
theorem decodeAtespacedID_atespacedID (ns name : String) :
    decodeAtespacedID (atespacedID ns name) = some (ns, name) :=
  ExtProofs.decodeAtespacedID_atespacedID ns name

/-- `atespacedID` is injective over all `(atespace, name)` string pairs. -/
theorem atespacedID_injective {ns1 n1 ns2 n2 : String}
    (h : atespacedID ns1 n1 = atespacedID ns2 n2) :
    ns1 = ns2 ∧ n1 = n2 :=
  ExtProofs.atespacedID_injective h

/-- `encodeResource` round-trips through `decodeResource` across
    `GlobalRootObject`, `formatUser`, and all eight `*Object` encoders. -/
theorem decodeResource_encodeResource (r : EncodedResource) :
    decodeResource (encodeResource r) = some r :=
  ExtProofs.decodeResource_encodeResource r

/-- `encodeResource` is globally injective across all 10 resource variants. -/
theorem encodeResource_injective {r1 r2 : EncodedResource}
    (h : encodeResource r1 = encodeResource r2) : r1 = r2 :=
  ExtProofs.encodeResource_injective h

/-- Encoded strings of distinct `ObjType`s never collide. -/
theorem encodeResource_cross_type_disjoint {r1 r2 : EncodedResource}
    (hty : r1.objType ≠ r2.objType) :
    encodeResource r1 ≠ encodeResource r2 :=
  ExtProofs.encodeResource_cross_type_disjoint hty

/-- `formatUser` is injective over all strings. -/
theorem formatUser_injective {a b : String} (h : formatUser a = formatUser b) : a = b :=
  ExtProofs.formatUser_injective h

/-- `formatUser` never produces the OpenFGA typed wildcard `user:*` or bare
    wildcard `*`. -/
theorem formatUser_ne_wildcard (id : String) :
    formatUser id ≠ "user:*" ∧ formatUser id ≠ "*" :=
  ExtProofs.formatUser_ne_wildcard id

/-- `AtespaceObject` is injective over all strings. -/
theorem atespaceObject_injective {a b : String}
    (h : atespaceObject a = atespaceObject b) : a = b :=
  ExtProofs.atespaceObject_injective h

/-- `WorkerObject` is injective over all strings. -/
theorem workerObject_injective {a b : String}
    (h : workerObject a = workerObject b) : a = b :=
  ExtProofs.workerObject_injective h

/-- `CSIDriverObject` is injective over all strings. -/
theorem csiDriverObject_injective {a b : String}
    (h : csiDriverObject a = csiDriverObject b) : a = b :=
  ExtProofs.csiDriverObject_injective h

/-- `ExternalVolumeClassObject` is injective over all strings. -/
theorem externalVolumeClassObject_injective {a b : String}
    (h : externalVolumeClassObject a = externalVolumeClassObject b) : a = b :=
  ExtProofs.externalVolumeClassObject_injective h

/-- `ActorObject` is injective over all `(atespace, name)` pairs. -/
theorem actorObject_injective {ns1 n1 ns2 n2 : String}
    (h : actorObject ns1 n1 = actorObject ns2 n2) : ns1 = ns2 ∧ n1 = n2 :=
  ExtProofs.actorObject_injective h

/-- `ActorTemplateObject` is injective over all `(atespace, name)` pairs. -/
theorem actorTemplateObject_injective {ns1 n1 ns2 n2 : String}
    (h : actorTemplateObject ns1 n1 = actorTemplateObject ns2 n2) : ns1 = ns2 ∧ n1 = n2 :=
  ExtProofs.actorTemplateObject_injective h

/-- `TagObject` is injective over all `(atespace, name)` pairs. -/
theorem tagObject_injective {ns1 n1 ns2 n2 : String}
    (h : tagObject ns1 n1 = tagObject ns2 n2) : ns1 = ns2 ∧ n1 = n2 :=
  ExtProofs.tagObject_injective h

/-- `ExternalVolumeObject` is injective over all `(atespace, name)` pairs. -/
theorem externalVolumeObject_injective {ns1 n1 ns2 n2 : String}
    (h : externalVolumeObject ns1 n1 = externalVolumeObject ns2 n2) : ns1 = ns2 ∧ n1 = n2 :=
  ExtProofs.externalVolumeObject_injective h

/-- `contextualTuples` links every encoded global-scoped object directly to
    `global:root` via `parent_global`. -/
theorem contextualTuples_global_scoped (name : String) :
    contextualTuples (atespaceObject name) = [parentGlobalTuple (atespaceObject name)]
      ∧ contextualTuples (workerObject name) = [parentGlobalTuple (workerObject name)]
      ∧ contextualTuples (csiDriverObject name) = [parentGlobalTuple (csiDriverObject name)]
      ∧ contextualTuples (externalVolumeClassObject name) =
          [parentGlobalTuple (externalVolumeClassObject name)] :=
  ExtProofs.contextualTuples_global_scoped name

/-- `contextualTuples` recovers the exact `AtespaceObject ns` parent for every
    encoded atespaced object, even when `ns` or `name` contains `/`, `:`, or
    `%`. -/
theorem contextualTuples_atespaced (ns name : String) :
    let parent := atespaceObject ns
    contextualTuples (actorObject ns name) =
        [{ user := parent, relation := "parent_atespace", object := actorObject ns name },
         parentGlobalTuple parent]
      ∧ contextualTuples (actorTemplateObject ns name) =
        [{ user := parent, relation := "parent_atespace", object := actorTemplateObject ns name },
         parentGlobalTuple parent]
      ∧ contextualTuples (tagObject ns name) =
        [{ user := parent, relation := "parent_atespace", object := tagObject ns name },
         parentGlobalTuple parent]
      ∧ contextualTuples (externalVolumeObject ns name) =
        [{ user := parent, relation := "parent_atespace", object := externalVolumeObject ns name },
         parentGlobalTuple parent] :=
  ExtProofs.contextualTuples_atespaced ns name

/-- `mkScopeCheckKey` is injective in `(kind, principalId, relation, scopeObj)`. -/
theorem mkScopeCheckKey_injective
    {k1 k2 : AuthKind} {u1 u2 rel1 rel2 obj1 obj2 : String}
    (h : mkScopeCheckKey k1 u1 rel1 obj1 = mkScopeCheckKey k2 u2 rel2 obj2) :
    k1 = k2 ∧ u1 = u2 ∧ rel1 = rel2 ∧ obj1 = obj2 :=
  ExtProofs.mkScopeCheckKey_injective h

/-- An `mtls` `ScopeCheckKey` never equals a `jwt` `ScopeCheckKey`. -/
theorem mkScopeCheckKey_mtls_ne_jwt (u1 u2 rel1 rel2 obj1 obj2 : String) :
    mkScopeCheckKey .mtls u1 rel1 obj1 ≠ mkScopeCheckKey .jwt u2 rel2 obj2 :=
  ExtProofs.mkScopeCheckKey_mtls_ne_jwt u1 u2 rel1 rel2 obj1 obj2

/-- An `mtls` `ScopeFlightKey` never equals a `jwt` `ScopeFlightKey`, even at
    the same generation. -/
theorem scopeFlightKey_mtls_ne_jwt {k1 k2 : ScopeCheckKey} (g1 g2 : Nat)
    (h1 : k1.kind = .mtls) (h2 : k2.kind = .jwt) :
    ({ key := k1, generation := g1 } : ScopeFlightKey) ≠
      { key := k2, generation := g2 } :=
  ExtProofs.scopeFlightKey_mtls_ne_jwt g1 g2 h1 h2

/-! ## 3. Strict target cache, `singleflight`, and TTL contract -/

/-- `StrictCacheConfig.ofTotal` preserves `scopeTTL + iteratorTTL = total` and
    gives a positive `scopeTTL` whenever `total > 0`. -/
theorem strict_ofTotal_ttl (total : Nat) :
    (StrictCacheConfig.ofTotal total).cacheTTL = total
      ∧ (total > 0 → (StrictCacheConfig.ofTotal total).scopeTTL > 0) :=
  ExtProofs.strict_ofTotal_ttl total

/-- Strict target contract, local freshness after `Invalidate`: once
    `invalidate r` runs (including after a prior `commitPending` with arbitrary
    intervening reads, flights, or flushes), every subsequent `strictIterGet`,
    `strictScopeGet`, and newly delivered flight result on replica `r` reflects
    a `policyVersion` at least `s0.policyVersion` (and therefore at least every
    commit in `s0.commits`). -/
theorem strict_local_no_stale_after_invalidate {R IK : Type}
    [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (pre post : List (StrictAction R IK)) (r : R) :
    let s0 := runStrict cfg (initStrictCache R IK) pre
    let s1 := strictStep cfg s0 (.invalidate r)
    let s2 := runStrict cfg s1 post
    (∀ c ∈ s0.commits, c.version ≤ s0.policyVersion)
      ∧ (∀ ik e, strictIterGet s2 r ik = some e → e.policyVersion ≥ s0.policyVersion)
      ∧ (∀ k pv b, strictScopeGet s2 r k = some (pv, b) → pv ≥ s0.policyVersion)
      ∧ (∀ d ∈ s2.deliveries, d.seq ≥ s1.nextSeq → d.replica = r →
          d.policyVersion ≥ s0.policyVersion) :=
  ExtProofs.strict_local_no_stale_after_invalidate cfg pre post r

/-- Strict target contract, local freshness after `commitAndInvalidate`: for
    both `.committed` and `.ambiguousCommitted`, no later `strictIterGet`,
    `strictScopeGet`, or newly delivered flight result on the writing replica
    `r` can return a decision (including `allow`) from an older
    `policyVersion`. -/
theorem strict_local_no_stale_after_commit {R IK : Type}
    [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (pre post : List (StrictAction R IK))
    (r : R) (outcome : CommitOutcome) (hcommit : outcome.didCommit = true) :
    let s0 := runStrict cfg (initStrictCache R IK) pre
    let s1 := strictStep cfg s0 (.commitAndInvalidate r outcome)
    let s2 := runStrict cfg s1 post
    s1.policyVersion = s0.policyVersion + 1
      ∧ (∀ ik e, strictIterGet s2 r ik = some e → e.policyVersion ≥ s1.policyVersion)
      ∧ (∀ k pv b, strictScopeGet s2 r k = some (pv, b) → pv ≥ s1.policyVersion)
      ∧ (∀ d ∈ s2.deliveries, d.seq ≥ s1.nextSeq → d.replica = r →
          d.policyVersion ≥ s1.policyVersion) :=
  ExtProofs.strict_local_no_stale_after_commit cfg pre post r outcome hcommit

/-- Strict target contract: an `.ambiguousAborted` `commitAndInvalidate` leaves
    `policyVersion` and `commits` unchanged while still bumping `r`'s
    generation and advancing `invalidatedAt` to at least `s.now`. -/
theorem strict_ambiguous_abort_invalidates {R IK : Type}
    [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (s : StrictCacheState R IK) (r : R) :
    let s' := strictStep cfg s (.commitAndInvalidate r .ambiguousAborted)
    s'.policyVersion = s.policyVersion
      ∧ s'.commits = s.commits
      ∧ (getReplica s' r).generation = (getReplica s r).generation + 1
      ∧ (∃ inv, (getReplica s' r).invalidatedAt = some inv ∧ s.now ≤ inv) :=
  ExtProofs.strict_ambiguous_abort_invalidates cfg s r

/-- Strict target contract, peer `scopeGet` TTL bound: on any replica `r`, once
    `now ≥ c.commitAt + cfg.cacheTTL` (where `cacheTTL = scopeTTL + iteratorTTL`),
    every `strictScopeGet` hit has `pv ≥ c.version`. -/
theorem strict_peer_scopeGet_no_stale_after_ttl {R IK : Type}
    [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (acts : List (StrictAction R IK))
    (r : R) (k : ScopeCheckKey) (c : CommitRecord R) (pv : Nat) (allowed : Bool)
    (hc : c ∈ (runStrict cfg (initStrictCache R IK) acts).commits)
    (hnow : (runStrict cfg (initStrictCache R IK) acts).now ≥ c.commitAt + cfg.cacheTTL)
    (hget : strictScopeGet (runStrict cfg (initStrictCache R IK) acts) r k = some (pv, allowed)) :
    pv ≥ c.version :=
  ExtProofs.strict_peer_scopeGet_no_stale_after_ttl cfg acts r k c pv allowed hc hnow hget

/-- Strict target contract, peer `singleflight` follower TTL bound: on any
    replica, every delivered follower (`isLeader = false`) that joined at
    `joinedAt ≥ c.commitAt + cfg.cacheTTL` receives `policyVersion ≥ c.version`. -/
theorem strict_peer_follower_no_stale_after_ttl {R IK : Type}
    [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (acts : List (StrictAction R IK))
    (c : CommitRecord R) (d : StrictDelivery R)
    (hc : c ∈ (runStrict cfg (initStrictCache R IK) acts).commits)
    (hd : d ∈ (runStrict cfg (initStrictCache R IK) acts).deliveries)
    (hfollower : d.isLeader = false)
    (hjoin : d.joinedAt ≥ c.commitAt + cfg.cacheTTL) :
    d.policyVersion ≥ c.version :=
  ExtProofs.strict_peer_follower_no_stale_after_ttl cfg acts c d hc hd hfollower hjoin

/-- Strict target contract, peer delivery TTL bound (leaders and followers):
    whenever `cfg.scopeTTL > 0`, every delivered waiter that started or joined
    at `joinedAt ≥ c.commitAt + cfg.cacheTTL` receives
    `policyVersion ≥ c.version`. -/
theorem strict_peer_delivery_no_stale_after_ttl {R IK : Type}
    [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (acts : List (StrictAction R IK))
    (c : CommitRecord R) (d : StrictDelivery R)
    (hpos : cfg.scopeTTL > 0)
    (hc : c ∈ (runStrict cfg (initStrictCache R IK) acts).commits)
    (hd : d ∈ (runStrict cfg (initStrictCache R IK) acts).deliveries)
    (hjoin : d.joinedAt ≥ c.commitAt + cfg.cacheTTL) :
    d.policyVersion ≥ c.version :=
  ExtProofs.strict_peer_delivery_no_stale_after_ttl cfg acts c d hpos hc hd hjoin

/-- Strict target contract: every waiter in a reachable `StrictFlight` shares
    the flight's exact `ScopeCheckKey`, so `mtls` and `jwt` callers never share
    a flight. -/
theorem strict_flight_followers_same_key {R IK : Type}
    [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (acts : List (StrictAction R IK))
    (r : R) (fk : ScopeFlightKey) (fl : StrictFlight)
    (hfl : (fk, fl) ∈ (getReplica (runStrict cfg (initStrictCache R IK) acts) r).flights) :
    fl.key = fk.key ∧ ∀ f ∈ fl.followers, f.key = fk.key :=
  ExtProofs.strict_flight_followers_same_key cfg acts r fk fl hfl

/-- Strict target contract: any scope-cache or `singleflight` action targeting
    key `k1` leaves both `strictScopeGet` and `strictFlightGet` unchanged for
    every key `k2` of a different `AuthKind`. -/
theorem strict_scope_and_flight_kind_noninterference {R IK : Type}
    [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (s : StrictCacheState R IK)
    (act : StrictAction R IK) (r : R) (k1 k2 : ScopeCheckKey)
    (hact : act.scopeKey? = some k1) (hkind : k1.kind ≠ k2.kind) :
    let s' := strictStep cfg s act
    strictScopeGet s' r k2 = strictScopeGet s r k2
      ∧ strictFlightGet s' r k2 = strictFlightGet s r k2 :=
  ExtProofs.strict_scope_and_flight_kind_noninterference cfg s act r k1 k2 hact hkind

/-! ## 4. Non-vacuity witnesses -/

/-- Witness for `fga_eval_eq_model_eval`: a global owner reaches
    `actor#can_update` at `generatedFgaMaxDepth` (but not at insufficient fuel
    `3`) and `actor#can_get`, an outsider is denied, and only the hosting node
    gets `actor#can_mint_worker_actor_credential`. -/
theorem witness_fga_eval_allow_deny_and_fuel :
    ∃ (g : Graph Nat) (owner outsider hostNode otherNode aid : Nat),
      evalFgaTarget g (.user owner) 3 (.actor aid .canUpdate) = false
        ∧ evalFgaTarget g (.user owner) generatedFgaMaxDepth (.actor aid .canUpdate) = true
        ∧ evalFgaTarget g (.user owner) generatedFgaMaxDepth (.actor aid .canGet) = true
        ∧ evalFgaTarget g (.user outsider) generatedFgaMaxDepth (.actor aid .canGet) = false
        ∧ evalFgaTarget g (.node hostNode) generatedFgaMaxDepth (.actor aid .canMintWorkerActorCredential) = true
        ∧ evalFgaTarget g (.node otherNode) generatedFgaMaxDepth (.actor aid .canMintWorkerActorCredential) = false :=
  ExtProofs.witness_fga_eval_allow_deny_and_fuel

/-- Witness for encoder distinctness, wildcard escaping, round-trip decoding,
    cross-type separation, and `contextualTuples` parent separation. -/
theorem witness_encoding_distinct_and_roundtrip :
    formatUser "a:b" ≠ formatUser "a%3Ab"
      ∧ formatUser "*" = "user:%2A"
      ∧ actorObject "team-a/mid" "leaf" ≠ actorObject "team-a" "mid/leaf"
      ∧ actorObject "team-a" "x" ≠ tagObject "team-a" "x"
      ∧ decodeResource (actorObject "team-a/mid" "leaf") = some (.actor "team-a/mid" "leaf")
      ∧ contextualTuples (actorObject "team-a/mid" "leaf") ≠
          contextualTuples (actorObject "team-a" "mid/leaf") :=
  ExtProofs.witness_encoding_distinct_and_roundtrip

/-- Witness for `strict_local_no_stale_after_commit` on `.ambiguousCommitted`:
    an active `allow` and 2-waiter flight exist before commit; after commit, a
    racy iterator flush inserts a current-generation stale entry that
    `strictIterGet` rejects, the old flight delivers nothing and is not cached,
    and a later read populates both caches and delivers to a follower at
    `policyVersion = 1`. -/
theorem witness_strict_local_ambiguous_commit :
    let cfg := StrictCacheConfig.ofTotal 10
    ∃ (k : ScopeCheckKey) (pre postFresh : List (StrictAction Nat Nat)),
      let s0 := runStrict cfg (initStrictCache Nat Nat) pre
      let s1 := strictStep cfg s0 (.commitAndInvalidate 0 .ambiguousCommitted)
      let sFlush := strictStep cfg s1 (.flushIterRacy 0 0)
      let sStale := strictStep cfg sFlush (.finishFlight 0 { key := k, generation := 0 })
      let sFresh := runStrict cfg sStale postFresh
      strictScopeGet s0 0 k = some (0, true)
        ∧ (getReplica s0 0).generation = 0
        ∧ (∃ fl, strictFlightGet s0 0 k = some fl ∧ fl.followers.length = 2)
        ∧ s1.policyVersion = 1
        ∧ (∃ c ∈ s1.commits, c.writer = 0 ∧ c.version = 1 ∧ c.outcome = .ambiguousCommitted)
        ∧ (∃ fl, assocGet (getReplica sFlush 0).flights { key := k, generation := 0 } = some fl
            ∧ fl.followers.length = 2 ∧ fl.allowed = true
            ∧ sFlush.now < fl.startedAt + cfg.scopeTTL)
        ∧ assocGet (getReplica sStale 0).flights { key := k, generation := 0 } = none
        ∧ (∃ e, assocGet (getReplica sStale 0).iterEntries 0 = some e
            ∧ e.generation = (getReplica sStale 0).generation
            ∧ e.policyVersion < s1.policyVersion)
        ∧ strictIterGet sStale 0 0 = none
        ∧ strictScopeGet sStale 0 k = none
        ∧ sStale.deliveries.length = s1.deliveries.length
        ∧ (∃ e, strictIterGet sFresh 0 0 = some e ∧ e.policyVersion = 1)
        ∧ strictScopeGet sFresh 0 k = some (1, false)
        ∧ (∃ d ∈ sFresh.deliveries, d.seq ≥ s1.nextSeq ∧ d.replica = 0 ∧ d.key = k
            ∧ d.isLeader = false ∧ d.policyVersion = 1 ∧ d.allowed = false) :=
  ExtProofs.witness_strict_local_ambiguous_commit

/-- Witness for the peer TTL bound (`cacheTTL = 10`, writer `0`, peer `1`): an
    iterator read from `t = 0` flushed at `t = 4` keeps `expiresAt = 5` and
    backs a flight started at `t = 4`; a follower joining at `t = 8` gets the
    cached `allow`, while a follower attempting to join at `t = 10` is excluded,
    `strictScopeGet` misses, and a fresh flight at `t = 10` serves
    `policyVersion = 1`. -/
theorem witness_strict_peer_ttl_boundary :
    let cfg := StrictCacheConfig.ofTotal 10
    ∃ (k : ScopeCheckKey) (preFlush freshTail : List (StrictAction Nat Nat)),
      let sPreFlush := runStrict cfg (initStrictCache Nat Nat) preFlush
      let sSetup := runStrict cfg sPreFlush
        [ .flushIter 1 0, .startFlightFromIter 1 1 10 k 0 true ]
      let sLive := runStrict cfg sSetup
        [ .tick 4, .joinFlight 1 k 11, .finishFlight 1 { key := k, generation := 0 } ]
      let sExp := runStrict cfg sSetup
        [ .tick 6, .joinFlight 1 k 11, .finishFlight 1 { key := k, generation := 0 } ]
      let sFresh := runStrict cfg sExp freshTail
      sPreFlush.now = 4
        ∧ assocGet (getReplica sPreFlush 1).iterEntries 0 = none
        ∧ strictIterGet sPreFlush 1 0 = none
        ∧ strictFlightGet sPreFlush 1 k = none
        ∧ sSetup.now = 4
        ∧ (getReplica sSetup 1).generation = 0
        ∧ (∃ c ∈ sSetup.commits, c.writer = 0 ∧ c.version = 1 ∧ c.commitAt = 0)
        ∧ (∃ e, strictIterGet sSetup 1 0 = some e
            ∧ e.lastModified = 0 ∧ e.expiresAt = 5 ∧ e.policyVersion = 0)
        ∧ (strictFlightGet sSetup 1 k).isSome = true
        ∧ sLive.now = 8
        ∧ strictScopeGet sLive 1 k = some (0, true)
        ∧ (∃ d ∈ sLive.deliveries, d.replica = 1 ∧ d.key = k ∧ d.followerId = 11
            ∧ d.isLeader = false ∧ d.joinedAt = 8 ∧ d.policyVersion = 0 ∧ d.allowed = true)
        ∧ sExp.now = cfg.cacheTTL
        ∧ strictScopeGet sExp 1 k = none
        ∧ (∀ d ∈ sExp.deliveries, d.followerId ≠ 11)
        ∧ strictScopeGet sFresh 1 k = some (1, false)
        ∧ (∃ d ∈ sFresh.deliveries, d.replica = 1 ∧ d.key = k ∧ d.followerId = 12
            ∧ d.isLeader = false ∧ d.joinedAt = cfg.cacheTTL
            ∧ d.policyVersion = 1 ∧ d.allowed = false) :=
  ExtProofs.witness_strict_peer_ttl_boundary

/-- Witness for `mtls` vs `jwt` isolation: for the same principal ID, relation,
    and scope object, a `jwt` follower cannot join a live `mtls` flight (which
    an `mtls` follower can join) and both kinds hold opposite cached decisions
    in the same reachable state. -/
theorem witness_strict_mtls_jwt_isolation :
    let cfg := StrictCacheConfig.ofTotal 10
    ∃ (uid rel obj : String) (pre tail : List (StrictAction Nat Nat)),
      let kMtls := mkScopeCheckKey .mtls uid rel obj
      let kJwt := mkScopeCheckKey .jwt uid rel obj
      let sPre := runStrict cfg (initStrictCache Nat Nat) pre
      let sJoin := strictStep cfg sPre (.joinFlight 0 kJwt 99)
      let s := runStrict cfg sJoin tail
      kMtls ≠ kJwt
        ∧ (∃ fl, strictFlightGet sPre 0 kMtls = some fl
            ∧ sPre.now < fl.startedAt + cfg.scopeTTL)
        ∧ strictFlightGet (strictStep cfg sPre (.joinFlight 0 kMtls 99)) 0 kMtls ≠
            strictFlightGet sPre 0 kMtls
        ∧ strictFlightGet sJoin 0 kMtls = strictFlightGet sPre 0 kMtls
        ∧ strictFlightGet sJoin 0 kJwt = none
        ∧ (∀ d ∈ s.deliveries, d.followerId ≠ 99)
        ∧ strictScopeGet s 0 kMtls = some (0, true)
        ∧ strictScopeGet s 0 kJwt = some (0, false) :=
  ExtProofs.witness_strict_mtls_jwt_isolation

end SubstrateFormal.Authz.ExtSpec
