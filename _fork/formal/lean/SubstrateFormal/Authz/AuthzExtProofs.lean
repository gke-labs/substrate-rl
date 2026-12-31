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

/-!
# Proofs for `AuthzExtSpec`

Kernel-checked proofs backing `SubstrateFormal.Authz.AuthzExtSpec`.
-/

namespace SubstrateFormal.Authz.ExtProofs

/-! ## 1. `FgaGenerated` equivalence with `AuthzModel` -/

theorem anyAllowed_eq_any {T : Type} (f : T → Bool) (ts : List T) :
    anyAllowed f ts = ts.any f := by
  induction ts with
  | nil => rfl
  | cons t rest ih =>
      cases rest with
      | nil => simp [anyAllowed]
      | cons t2 tail => simp [anyAllowed, ih]

private def strictlyInc : List Nat → Bool
  | [] => true
  | [_] => true
  | a :: b :: rest => decide (a < b) && strictlyInc (b :: rest)

private theorem pairwise_lt_of_strictlyInc :
    ∀ (xs : List Nat), strictlyInc xs = true → xs.Pairwise (· < ·)
  | [], _ => .nil
  | [_], _ => .cons (by intro _ h; cases h) .nil
  | a :: b :: rest, h => by
      simp only [strictlyInc, Bool.and_eq_true, decide_eq_true_eq] at h
      have htail := pairwise_lt_of_strictlyInc (b :: rest) h.2
      refine .cons ?_ htail
      intro y hy
      cases hy with
      | head => exact h.1
      | tail _ hy' =>
          cases htail with
          | cons hb _ => exact Nat.lt_trans h.1 (hb y hy')

private theorem nodup_of_map_strictlyInc {α : Type} (f : α → Nat) (xs : List α)
    (h : strictlyInc (xs.map f) = true) : xs.Nodup := by
  have hpw := pairwise_lt_of_strictlyInc (xs.map f) h
  have hpw' : xs.Pairwise (fun x y => f x < f y) := List.pairwise_map.mp hpw
  exact hpw'.imp (fun hlt heq => by subst heq; exact Nat.lt_irrefl _ hlt)

theorem fga_schema_version : generatedFgaModel.schemaVersion = "1.1" := rfl

theorem fga_types_length : generatedFgaModel.types.length = 11 := rfl

theorem fga_types_match_names :
    generatedFgaModel.types.map generatedFgaModel.typeName =
      allObjTypes.map ObjType.name := rfl

theorem fga_types_complete (t : FgaType) : t ∈ generatedFgaModel.types := by
  cases t <;> decide

theorem fga_types_nodup : generatedFgaModel.types.Nodup :=
  nodup_of_map_strictlyInc FgaType.ctorIdx generatedFgaModel.types (by decide)

theorem fga_type_roundtrip_to_obj (t : FgaType) :
    objTypeToFgaType (fgaTypeToObjType t) = t := by
  cases t <;> rfl

theorem fga_type_roundtrip_to_fga (t : ObjType) :
    fgaTypeToObjType (objTypeToFgaType t) = t := by
  cases t <;> rfl

theorem fgaTypeToObjType_name (t : FgaType) :
    (fgaTypeToObjType t).name = t.name := by
  cases t <;> rfl

theorem fga_relations_length : generatedFgaModel.relations.length = 82 := rfl

theorem fga_relations_complete (r : FgaRel) : r ∈ generatedFgaModel.relations := by
  cases r <;> decide

theorem fga_relations_nodup : generatedFgaModel.relations.Nodup :=
  nodup_of_map_strictlyInc FgaRel.ctorIdx generatedFgaModel.relations (by decide)

theorem fga_can_relations_match :
    (generatedFgaModel.relations.filter FgaRel.isCan).length = 59
      ∧ (generatedFgaModel.relations.filter FgaRel.isCan).map
          (fun r => (generatedFgaModel.typeName (generatedFgaModel.relOwner r),
                     generatedFgaModel.relName r)) =
        allPermissions.map (fun p => (p.objType.name, p.relName)) :=
  ⟨rfl, rfl⟩

theorem fga_non_can_relations_match :
    (generatedFgaModel.relations.filter (fun r => !r.isCan)).length = 23
      ∧ (generatedFgaModel.relations.filter (fun r => !r.isCan)).map
          (fun r => (generatedFgaModel.typeName (generatedFgaModel.relOwner r),
                     generatedFgaModel.relName r)) =
        allNonCanRelations.map (fun p => (p.1.name, p.2)) :=
  ⟨rfl, rfl⟩

theorem permToFgaRel_matches_name (perm : Permission) :
    (permToFgaRel perm).isCan = true
      ∧ (permToFgaRel perm).owner.name = perm.objType.name
      ∧ (permToFgaRel perm).name = perm.relName := by
  cases perm with
  | worker r => cases r <;> exact ⟨rfl, rfl, rfl⟩
  | global r => cases r <;> exact ⟨rfl, rfl, rfl⟩
  | csiDriver r => cases r <;> exact ⟨rfl, rfl, rfl⟩
  | externalVolumeClass r => cases r <;> exact ⟨rfl, rfl, rfl⟩
  | atespace r => cases r <;> exact ⟨rfl, rfl, rfl⟩
  | actorTemplate r => cases r <;> exact ⟨rfl, rfl, rfl⟩
  | tag r => cases r <;> exact ⟨rfl, rfl, rfl⟩
  | externalVolume r => cases r <;> exact ⟨rfl, rfl, rfl⟩
  | actor r => cases r <;> exact ⟨rfl, rfl, rfl⟩

theorem fga_all_direct_types_mapped (r : FgaRel) (t : FgaType)
    (ht : t ∈ fgaExprDirectTypes (generatedFgaModel.ruleOf r)) :
    isMappedFgaDirect t r = true := by
  have hall : (fgaExprDirectTypes (generatedFgaModel.ruleOf r)).all
      (fun x => isMappedFgaDirect x r) = true := by
    cases r <;> rfl
  exact List.all_eq_true.mp hall t ht

theorem fga_all_tuplesets_mapped (r : FgaRel) (ts : FgaRel)
    (hts : ts ∈ fgaExprTuplesets (generatedFgaModel.ruleOf r)) :
    isMappedFgaTupleset ts = true := by
  have hall : (fgaExprTuplesets (generatedFgaModel.ruleOf r)).all
      isMappedFgaTupleset = true := by
    cases r <;> rfl
  exact List.all_eq_true.mp hall ts hts

theorem fga_mapped_direct_split (t : FgaType) (r : FgaRel) :
    (isMappedPrincipalDirect t r = true → t = .user ∨ t = .node)
      ∧ (isMappedTuplesetDirect t r = true →
          t ≠ .user ∧ t ≠ .node ∧ isMappedFgaTupleset r = true)
      ∧ ¬ (isMappedPrincipalDirect t r = true ∧ isMappedTuplesetDirect t r = true) := by
  have hp : isMappedPrincipalDirect t r = true → t = .user ∨ t = .node := by
    intro h
    cases t with
    | user => exact Or.inl rfl
    | node => exact Or.inr rfl
    | _ => simp [isMappedPrincipalDirect] at h
  have ht : isMappedTuplesetDirect t r = true →
      t ≠ .user ∧ t ≠ .node ∧ isMappedFgaTupleset r = true := by
    intro h
    cases t with
    | global | atespace | worker =>
        refine ⟨by decide, by decide, ?_⟩
        cases r <;> first | rfl | cases h
    | _ => simp [isMappedTuplesetDirect] at h
  refine ⟨hp, ht, fun ⟨h1, h2⟩ => ?_⟩
  rcases hp h1 with rfl | rfl
  · exact (ht h2).1 rfl
  · exact (ht h2).2.1 rfl

theorem fga_principal_direct_matches_graph (t : FgaType) (r : FgaRel) :
    isMappedPrincipalDirect t r = true ↔
      ∃ (g : Graph Nat) (p : Principal Nat), graphFgaHasDirect g t r p 0 = true := by
  constructor
  · intro h
    cases t with
    | user =>
        cases r with
        | global__owner => exact ⟨{ globalRoles := [(1, .owner, 0)] }, .user 1, rfl⟩
        | global__viewer => exact ⟨{ globalRoles := [(1, .viewer, 0)] }, .user 1, rfl⟩
        | global__controller => exact ⟨{ globalRoles := [(1, .controller, 0)] }, .user 1, rfl⟩
        | global__egress_gateway => exact ⟨{ globalRoles := [(1, .egressGateway, 0)] }, .user 1, rfl⟩
        | global__ingress_router => exact ⟨{ globalRoles := [(1, .ingressRouter, 0)] }, .user 1, rfl⟩
        | global__api_server_sidecar => exact ⟨{ globalRoles := [(1, .apiServerSidecar, 0)] }, .user 1, rfl⟩
        | atespace__owner => exact ⟨{ atespaceRoles := [(1, .owner, 0)] }, .user 1, rfl⟩
        | atespace__editor => exact ⟨{ atespaceRoles := [(1, .editor, 0)] }, .user 1, rfl⟩
        | atespace__viewer => exact ⟨{ atespaceRoles := [(1, .viewer, 0)] }, .user 1, rfl⟩
        | actor__can_resume => exact ⟨{ actorDirect := [(1, .canResume, 0)] }, .user 1, rfl⟩
        | actor__can_suspend => exact ⟨{ actorDirect := [(1, .canSuspend, 0)] }, .user 1, rfl⟩
        | actor__can_revert => exact ⟨{ actorDirect := [(1, .canRevert, 0)] }, .user 1, rfl⟩
        | _ => cases h
    | node =>
        cases r with
        | worker__host_node => exact ⟨{ workerHostNode := [(0, 1)] }, .node 1, rfl⟩
        | _ => cases h
    | _ => simp [isMappedPrincipalDirect] at h
  · rintro ⟨g, p, h⟩
    cases t with
    | user | node => cases r <;> first | rfl | cases h
    | _ => simp [graphFgaHasDirect] at h

theorem fga_can_only_principal_direct (r : FgaRel) (hr : r.isCan = true)
    (fuel : Nat) (hfuel : fuel ≥ generatedFgaMaxDepth) :
    evalFgaRel generatedFgaModel
      { hasDirect := fun t rel _ _ => !isMappedPrincipalDirect t rel
      , edges := fun _ => [(0, 0)] }
      (.user 0) fuel r 0 = false := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le' hfuel
  cases r <;> first | rfl | cases hr

theorem fga_eval_eq_model_eval {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (t : CheckTarget Id) (fuel : Nat)
    (hfuel : fuel ≥ generatedFgaMaxDepth) :
    evalFgaTarget g p fuel t = eval g p t := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le' hfuel
  cases t with
  | worker id r => cases r <;> rfl
  | global id r => cases r <;> rfl
  | csiDriver id r => cases r <;> rfl
  | externalVolumeClass id r => cases r <;> rfl
  | atespace id r => cases r <;> rfl
  | actorTemplate id r => cases r <;> rfl
  | tag id r => cases r <;> rfl
  | externalVolume id r => cases r <;> rfl
  | actor id r => cases r <;> rfl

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
      ∧ ev .actor__host_node oid = isActorHostNode g p oid := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le' hfuel
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-! ## 2. Encoder round-trips, injectivity, disjointness, and `ScopeCheckKey` -/

private theorem decodeTupleChars_encode_cons (c : Char) (rest : List Char) :
    decodeTupleChars (encodeTupleChar c ++ rest) =
      (decodeTupleChars rest).map (c :: ·) := by
  unfold encodeTupleChar
  by_cases h1 : c = '%'
  · subst h1; simp [decodeTupleChars, decodeTupleEscape]
  by_cases h2 : c = ':'
  · subst h2; simp [decodeTupleChars, decodeTupleEscape]
  by_cases h3 : c = '#'
  · subst h3; simp [decodeTupleChars, decodeTupleEscape]
  by_cases h4 : c = ' '
  · subst h4; simp [decodeTupleChars, decodeTupleEscape]
  by_cases h5 : c = '*'
  · subst h5; simp [decodeTupleChars, decodeTupleEscape]
  simp only [h1, h2, h3, h4, h5, ↓reduceIte, List.singleton_append]
  cases rest with
  | nil => simp [decodeTupleChars, h1, h2, h3, h4, h5, isTupleEscaped]
  | cons d1 r1 =>
      cases r1 <;> simp [decodeTupleChars, h1, h2, h3, h4, h5, isTupleEscaped]

theorem decodeTupleChars_encodeTupleChars (cs : List Char) :
    decodeTupleChars (encodeTupleChars cs) = some cs := by
  induction cs with
  | nil => rfl
  | cons c rest ih =>
      rw [encodeTupleChars, decodeTupleChars_encode_cons, ih]
      rfl

private theorem decodeObjectIDChars_encode_cons (c : Char) (rest : List Char) :
    decodeObjectIDChars (encodeObjectIDChar c ++ rest) =
      (decodeObjectIDChars rest).map (c :: ·) := by
  unfold encodeObjectIDChar encodeTupleChar
  by_cases h0 : c = '/'
  · subst h0; simp [decodeObjectIDChars, decodeObjectIDEscape]
  by_cases h1 : c = '%'
  · subst h1; simp [decodeObjectIDChars, decodeObjectIDEscape, decodeTupleEscape]
  by_cases h2 : c = ':'
  · subst h2; simp [decodeObjectIDChars, decodeObjectIDEscape, decodeTupleEscape]
  by_cases h3 : c = '#'
  · subst h3; simp [decodeObjectIDChars, decodeObjectIDEscape, decodeTupleEscape]
  by_cases h4 : c = ' '
  · subst h4; simp [decodeObjectIDChars, decodeObjectIDEscape, decodeTupleEscape]
  by_cases h5 : c = '*'
  · subst h5; simp [decodeObjectIDChars, decodeObjectIDEscape, decodeTupleEscape]
  simp only [h0, h1, h2, h3, h4, h5, ↓reduceIte, List.singleton_append]
  cases rest with
  | nil => simp [decodeObjectIDChars, h0, h1, h2, h3, h4, h5, isObjectIDEscaped, isTupleEscaped]
  | cons d1 r1 =>
      cases r1 <;> simp [decodeObjectIDChars, h0, h1, h2, h3, h4, h5, isObjectIDEscaped, isTupleEscaped]

theorem decodeObjectIDChars_encodeObjectIDChars (cs : List Char) :
    decodeObjectIDChars (encodeObjectIDChars cs) = some cs := by
  induction cs with
  | nil => rfl
  | cons c rest ih =>
      rw [encodeObjectIDChars, decodeObjectIDChars_encode_cons, ih]
      rfl

theorem decodeTuple_encodeTuple (s : String) :
    decodeTuple (encodeTuple s) = some s := by
  unfold decodeTuple encodeTuple
  rw [String.toList_ofList, decodeTupleChars_encodeTupleChars]
  simp [String.ofList_toList]

theorem decodeObjectID_encodeObjectID (s : String) :
    decodeObjectID (encodeObjectID s) = some s := by
  unfold decodeObjectID encodeObjectID
  rw [String.toList_ofList, decodeObjectIDChars_encodeObjectIDChars]
  simp [String.ofList_toList]

private theorem encodeTupleChar_no_delim (c d : Char)
    (hd : d = ':' ∨ d = '#' ∨ d = ' ' ∨ d = '*') :
    d ∉ encodeTupleChar c := by
  unfold encodeTupleChar
  by_cases h1 : c = '%'
  · subst h1; rcases hd with rfl | rfl | rfl | rfl <;> decide
  by_cases h2 : c = ':'
  · subst h2; rcases hd with rfl | rfl | rfl | rfl <;> decide
  by_cases h3 : c = '#'
  · subst h3; rcases hd with rfl | rfl | rfl | rfl <;> decide
  by_cases h4 : c = ' '
  · subst h4; rcases hd with rfl | rfl | rfl | rfl <;> decide
  by_cases h5 : c = '*'
  · subst h5; rcases hd with rfl | rfl | rfl | rfl <;> decide
  simp only [h1, h2, h3, h4, h5, ↓reduceIte, List.mem_singleton]
  intro heq
  subst heq
  rcases hd with h | h | h | h
  · exact h2 h
  · exact h3 h
  · exact h4 h
  · exact h5 h

theorem encodeTupleChars_no_delims (cs : List Char) (d : Char)
    (hd : d = ':' ∨ d = '#' ∨ d = ' ' ∨ d = '*') :
    d ∉ encodeTupleChars cs := by
  induction cs with
  | nil => simp [encodeTupleChars]
  | cons c rest ih =>
      simp only [encodeTupleChars, List.mem_append, not_or]
      exact ⟨encodeTupleChar_no_delim c d hd, ih⟩

private theorem encodeObjectIDChar_no_delim (c d : Char)
    (hd : d = ':' ∨ d = '#' ∨ d = ' ' ∨ d = '*' ∨ d = '/') :
    d ∉ encodeObjectIDChar c := by
  unfold encodeObjectIDChar
  by_cases h0 : c = '/'
  · subst h0; rcases hd with rfl | rfl | rfl | rfl | rfl <;> decide
  simp only [h0, ↓reduceIte]
  rcases hd with h | h | h | h | rfl
  · exact encodeTupleChar_no_delim c d (.inl h)
  · exact encodeTupleChar_no_delim c d (.inr (.inl h))
  · exact encodeTupleChar_no_delim c d (.inr (.inr (.inl h)))
  · exact encodeTupleChar_no_delim c d (.inr (.inr (.inr h)))
  · unfold encodeTupleChar
    by_cases h1 : c = '%'
    · subst h1; decide
    by_cases h2 : c = ':'
    · subst h2; decide
    by_cases h3 : c = '#'
    · subst h3; decide
    by_cases h4 : c = ' '
    · subst h4; decide
    by_cases h5 : c = '*'
    · subst h5; decide
    simp only [h1, h2, h3, h4, h5, ↓reduceIte, List.mem_singleton]
    intro heq
    exact h0 heq.symm

theorem encodeObjectIDChars_no_delims (cs : List Char) (d : Char)
    (hd : d = ':' ∨ d = '#' ∨ d = ' ' ∨ d = '*' ∨ d = '/') :
    d ∉ encodeObjectIDChars cs := by
  induction cs with
  | nil => simp [encodeObjectIDChars]
  | cons c rest ih =>
      simp only [encodeObjectIDChars, List.mem_append, not_or]
      exact ⟨encodeObjectIDChar_no_delim c d hd, ih⟩

private theorem splitOnceChars_append (sep : Char) (lhs rhs : List Char)
    (hno : sep ∉ lhs) :
    splitOnceChars sep (lhs ++ sep :: rhs) = some (lhs, rhs) := by
  induction lhs with
  | nil => simp [splitOnceChars]
  | cons c rest ih =>
      have hc : c ≠ sep := fun h => hno (by subst h; exact .head _)
      have hr : sep ∉ rest := fun h => hno (.tail _ h)
      simp [splitOnceChars, hc, ih hr]

private theorem splitOnce_tag (ty tyColon rest : String)
    (h : tyColon.toList = ty.toList ++ [':'])
    (hno : ':' ∉ ty.toList) :
    splitOnce (tyColon ++ rest) ':' = some (ty, rest) := by
  unfold splitOnce
  rw [String.toList_append, h, List.append_assoc, List.singleton_append,
      splitOnceChars_append ':' ty.toList rest.toList hno]
  simp [String.ofList_toList]

private theorem splitOnce_atespacedID (ns name : String) :
    splitOnce (atespacedID ns name) '/' =
      some (encodeObjectID ns, encodeObjectID name) := by
  unfold splitOnce atespacedID
  have hslash : "/".toList = ['/'] := by decide
  have hno : '/' ∉ (encodeObjectID ns).toList := by
    rw [encodeObjectID, String.toList_ofList]
    exact encodeObjectIDChars_no_delims ns.toList '/' (.inr (.inr (.inr (.inr rfl))))
  rw [String.toList_append, String.toList_append, hslash, List.append_assoc,
      List.singleton_append, splitOnceChars_append '/' _ _ hno]
  simp [String.ofList_toList]

theorem decodeAtespacedID_atespacedID (ns name : String) :
    decodeAtespacedID (atespacedID ns name) = some (ns, name) := by
  unfold decodeAtespacedID
  rw [splitOnce_atespacedID]
  dsimp only
  rw [decodeObjectID_encodeObjectID, decodeObjectID_encodeObjectID]

theorem atespacedID_injective {ns1 n1 ns2 n2 : String}
    (h : atespacedID ns1 n1 = atespacedID ns2 n2) :
    ns1 = ns2 ∧ n1 = n2 := by
  have hd := congrArg decodeAtespacedID h
  rw [decodeAtespacedID_atespacedID, decodeAtespacedID_atespacedID] at hd
  cases hd
  exact ⟨rfl, rfl⟩

theorem decodeResource_encodeResource (r : EncodedResource) :
    decodeResource (encodeResource r) = some r := by
  cases r with
  | globalRoot =>
      unfold encodeResource globalRootObject decodeResource
      have hs : splitOnce "global:root" ':' = some ("global", "root") := by decide
      rw [hs]; simp
  | user id =>
      unfold encodeResource formatUser decodeResource
      rw [splitOnce_tag "user" "user:" _ (by decide) (by decide)]
      simp [decodeTuple_encodeTuple]
  | atespace name =>
      unfold encodeResource atespaceObject decodeResource
      rw [splitOnce_tag "atespace" "atespace:" _ (by decide) (by decide)]
      simp [decodeObjectID_encodeObjectID]
  | worker name =>
      unfold encodeResource workerObject decodeResource
      rw [splitOnce_tag "worker" "worker:" _ (by decide) (by decide)]
      simp [decodeObjectID_encodeObjectID]
  | csiDriver name =>
      unfold encodeResource csiDriverObject decodeResource
      rw [splitOnce_tag "csi_driver" "csi_driver:" _ (by decide) (by decide)]
      simp [decodeObjectID_encodeObjectID]
  | externalVolumeClass name =>
      unfold encodeResource externalVolumeClassObject decodeResource
      rw [splitOnce_tag "external_volume_class" "external_volume_class:" _ (by decide) (by decide)]
      simp [decodeObjectID_encodeObjectID]
  | actor ns name =>
      unfold encodeResource actorObject decodeResource
      rw [splitOnce_tag "actor" "actor:" _ (by decide) (by decide)]
      simp [decodeAtespacedID_atespacedID]
  | actorTemplate ns name =>
      unfold encodeResource actorTemplateObject decodeResource
      rw [splitOnce_tag "actor_template" "actor_template:" _ (by decide) (by decide)]
      simp [decodeAtespacedID_atespacedID]
  | tag ns name =>
      unfold encodeResource tagObject decodeResource
      rw [splitOnce_tag "tag" "tag:" _ (by decide) (by decide)]
      simp [decodeAtespacedID_atespacedID]
  | externalVolume ns name =>
      unfold encodeResource externalVolumeObject decodeResource
      rw [splitOnce_tag "external_volume" "external_volume:" _ (by decide) (by decide)]
      simp [decodeAtespacedID_atespacedID]

theorem encodeResource_injective {r1 r2 : EncodedResource}
    (h : encodeResource r1 = encodeResource r2) : r1 = r2 := by
  have hd := congrArg decodeResource h
  rw [decodeResource_encodeResource, decodeResource_encodeResource] at hd
  exact Option.some.inj hd

theorem encodeResource_cross_type_disjoint {r1 r2 : EncodedResource}
    (hty : r1.objType ≠ r2.objType) :
    encodeResource r1 ≠ encodeResource r2 := by
  intro h
  have heq := encodeResource_injective h
  subst heq
  exact hty rfl

theorem formatUser_injective {a b : String} (h : formatUser a = formatUser b) : a = b := by
  have := encodeResource_injective (r1 := .user a) (r2 := .user b) h
  cases this; rfl

theorem formatUser_ne_wildcard (id : String) :
    formatUser id ≠ "user:*" ∧ formatUser id ≠ "*" := by
  constructor
  · intro h
    have hd := congrArg decodeResource h
    have h1 : decodeResource (formatUser id) = some (.user id) :=
      decodeResource_encodeResource (.user id)
    have h2 : decodeResource "user:*" = none := by decide
    rw [h1, h2] at hd
    cases hd
  · intro h
    have hd := congrArg decodeResource h
    have h1 : decodeResource (formatUser id) = some (.user id) :=
      decodeResource_encodeResource (.user id)
    have h2 : decodeResource "*" = none := by decide
    rw [h1, h2] at hd
    cases hd

theorem atespaceObject_injective {a b : String}
    (h : atespaceObject a = atespaceObject b) : a = b := by
  have := encodeResource_injective (r1 := .atespace a) (r2 := .atespace b) h
  cases this; rfl

theorem workerObject_injective {a b : String}
    (h : workerObject a = workerObject b) : a = b := by
  have := encodeResource_injective (r1 := .worker a) (r2 := .worker b) h
  cases this; rfl

theorem csiDriverObject_injective {a b : String}
    (h : csiDriverObject a = csiDriverObject b) : a = b := by
  have := encodeResource_injective (r1 := .csiDriver a) (r2 := .csiDriver b) h
  cases this; rfl

theorem externalVolumeClassObject_injective {a b : String}
    (h : externalVolumeClassObject a = externalVolumeClassObject b) : a = b := by
  have := encodeResource_injective (r1 := .externalVolumeClass a) (r2 := .externalVolumeClass b) h
  cases this; rfl

theorem actorObject_injective {ns1 n1 ns2 n2 : String}
    (h : actorObject ns1 n1 = actorObject ns2 n2) : ns1 = ns2 ∧ n1 = n2 := by
  have := encodeResource_injective (r1 := .actor ns1 n1) (r2 := .actor ns2 n2) h
  cases this; exact ⟨rfl, rfl⟩

theorem actorTemplateObject_injective {ns1 n1 ns2 n2 : String}
    (h : actorTemplateObject ns1 n1 = actorTemplateObject ns2 n2) : ns1 = ns2 ∧ n1 = n2 := by
  have := encodeResource_injective (r1 := .actorTemplate ns1 n1) (r2 := .actorTemplate ns2 n2) h
  cases this; exact ⟨rfl, rfl⟩

theorem tagObject_injective {ns1 n1 ns2 n2 : String}
    (h : tagObject ns1 n1 = tagObject ns2 n2) : ns1 = ns2 ∧ n1 = n2 := by
  have := encodeResource_injective (r1 := .tag ns1 n1) (r2 := .tag ns2 n2) h
  cases this; exact ⟨rfl, rfl⟩

theorem externalVolumeObject_injective {ns1 n1 ns2 n2 : String}
    (h : externalVolumeObject ns1 n1 = externalVolumeObject ns2 n2) : ns1 = ns2 ∧ n1 = n2 := by
  have := encodeResource_injective (r1 := .externalVolume ns1 n1) (r2 := .externalVolume ns2 n2) h
  cases this; exact ⟨rfl, rfl⟩

theorem contextualTuples_global_scoped (name : String) :
    contextualTuples (atespaceObject name) = [parentGlobalTuple (atespaceObject name)]
      ∧ contextualTuples (workerObject name) = [parentGlobalTuple (workerObject name)]
      ∧ contextualTuples (csiDriverObject name) = [parentGlobalTuple (csiDriverObject name)]
      ∧ contextualTuples (externalVolumeClassObject name) =
          [parentGlobalTuple (externalVolumeClassObject name)] := by
  refine ⟨?_, ?_, ?_, ?_⟩
  · unfold contextualTuples atespaceObject
    rw [splitOnce_tag "atespace" "atespace:" _ (by decide) (by decide)]; simp
  · unfold contextualTuples workerObject
    rw [splitOnce_tag "worker" "worker:" _ (by decide) (by decide)]; simp
  · unfold contextualTuples csiDriverObject
    rw [splitOnce_tag "csi_driver" "csi_driver:" _ (by decide) (by decide)]; simp
  · unfold contextualTuples externalVolumeClassObject
    rw [splitOnce_tag "external_volume_class" "external_volume_class:" _ (by decide) (by decide)]; simp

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
         parentGlobalTuple parent] := by
  dsimp only
  refine ⟨?_, ?_, ?_, ?_⟩
  · unfold contextualTuples actorObject atespaceObject
    rw [splitOnce_tag "actor" "actor:" _ (by decide) (by decide)]
    simp [splitOnce_atespacedID]
  · unfold contextualTuples actorTemplateObject atespaceObject
    rw [splitOnce_tag "actor_template" "actor_template:" _ (by decide) (by decide)]
    simp [splitOnce_atespacedID]
  · unfold contextualTuples tagObject atespaceObject
    rw [splitOnce_tag "tag" "tag:" _ (by decide) (by decide)]
    simp [splitOnce_atespacedID]
  · unfold contextualTuples externalVolumeObject atespaceObject
    rw [splitOnce_tag "external_volume" "external_volume:" _ (by decide) (by decide)]
    simp [splitOnce_atespacedID]

theorem mkScopeCheckKey_injective
    {k1 k2 : AuthKind} {u1 u2 rel1 rel2 obj1 obj2 : String}
    (h : mkScopeCheckKey k1 u1 rel1 obj1 = mkScopeCheckKey k2 u2 rel2 obj2) :
    k1 = k2 ∧ u1 = u2 ∧ rel1 = rel2 ∧ obj1 = obj2 := by
  simp only [mkScopeCheckKey, ScopeCheckKey.mk.injEq] at h
  exact ⟨h.1, formatUser_injective h.2.1, h.2.2.1, h.2.2.2⟩

theorem mkScopeCheckKey_mtls_ne_jwt (u1 u2 rel1 rel2 obj1 obj2 : String) :
    mkScopeCheckKey .mtls u1 rel1 obj1 ≠ mkScopeCheckKey .jwt u2 rel2 obj2 := by
  intro h
  have hk := (mkScopeCheckKey_injective h).1
  cases hk

theorem scopeFlightKey_mtls_ne_jwt {k1 k2 : ScopeCheckKey} (g1 g2 : Nat)
    (h1 : k1.kind = .mtls) (h2 : k2.kind = .jwt) :
    ({ key := k1, generation := g1 } : ScopeFlightKey) ≠
      { key := k2, generation := g2 } := by
  intro h
  cases h
  rw [h1] at h2
  cases h2

/-! ## 3. Strict target cache, `singleflight`, and TTL contract -/

private theorem assocGet_mem {K V : Type} [DecidableEq K] :
    ∀ (xs : List (K × V)) (k : K) (v : V),
      assocGet xs k = some v → (k, v) ∈ xs
  | [], _, _, h => by cases h
  | (k', v') :: rest, k, v, h => by
      simp only [assocGet] at h
      by_cases hk : k' = k
      · subst hk; simp at h; subst h; exact .head _
      · simp [hk] at h; exact .tail _ (assocGet_mem rest k v h)

private theorem assocDelete_mem {K V : Type} [DecidableEq K]
    {xs : List (K × V)} {k : K} {kv : K × V}
    (h : kv ∈ assocDelete xs k) : kv ∈ xs :=
  (List.mem_filter.mp h).1

private theorem assocPut_mem {K V : Type} [DecidableEq K]
    {xs : List (K × V)} {k : K} {v : V} {kv : K × V}
    (h : kv ∈ assocPut xs k v) : kv = (k, v) ∨ kv ∈ xs := by
  simp only [assocPut, List.mem_cons] at h
  exact h.imp id assocDelete_mem

private theorem assocGet_delete_ne {K V : Type} [DecidableEq K]
    (xs : List (K × V)) {k1 k2 : K} (hne : k1 ≠ k2) :
    assocGet (assocDelete xs k1) k2 = assocGet xs k2 := by
  induction xs with
  | nil => rfl
  | cons kv rest ih =>
      rcases kv with ⟨k', v'⟩
      unfold assocDelete at ih ⊢
      simp only [List.filter_cons]
      by_cases h1 : k' = k1
      · subst h1
        simp only [ne_eq, not_true_eq_false, decide_false, Bool.false_eq_true,
          ↓reduceIte, assocGet, hne]
        exact ih
      · simp only [ne_eq, h1, not_false_eq_true, decide_true, ↓reduceIte, assocGet]
        by_cases h2 : k' = k2
        · simp [h2]
        · simp only [h2, decide_false, Bool.false_eq_true, ↓reduceIte]
          exact ih

private theorem assocGet_put_eq {K V : Type} [DecidableEq K]
    (xs : List (K × V)) (k : K) (v : V) :
    assocGet (assocPut xs k v) k = some v := by
  simp [assocPut, assocGet]

private theorem assocGet_put_ne {K V : Type} [DecidableEq K]
    (xs : List (K × V)) {k1 k2 : K} (v : V) (hne : k1 ≠ k2) :
    assocGet (assocPut xs k1 v) k2 = assocGet xs k2 := by
  simp [assocPut, assocGet, hne, assocGet_delete_ne xs hne]

private theorem findRead_mem {K : Type} :
    ∀ (xs : List (InFlightRead K)) (rid : Nat) (r : InFlightRead K),
      findRead xs rid = some r → r ∈ xs
  | [], _, _, h => by cases h
  | r' :: rest, rid, r, h => by
      simp only [findRead] at h
      by_cases hr : r'.rid = rid
      · simp [hr] at h; subst h; exact .head _
      · simp [hr] at h; exact .tail _ (findRead_mem rest rid r h)

private theorem dropRead_mem {K : Type}
    {xs : List (InFlightRead K)} {rid : Nat} {r : InFlightRead K}
    (h : r ∈ dropRead xs rid) : r ∈ xs :=
  (List.mem_filter.mp h).1

private theorem getReplica_put_eq {R IK : Type} [DecidableEq R]
    (s : StrictCacheState R IK) (r : R) (rep : StrictReplica IK) :
    getReplica (putReplica s r rep) r = rep := by
  simp [getReplica, putReplica, assocGet_put_eq]

private theorem getReplica_put_ne {R IK : Type} [DecidableEq R]
    (s : StrictCacheState R IK) {r1 r2 : R} (rep : StrictReplica IK) (hne : r1 ≠ r2) :
    getReplica (putReplica s r1 rep) r2 = getReplica s r2 := by
  simp [getReplica, putReplica, assocGet_put_ne _ _ hne]

private theorem maxOpt_bounds (prev : Option Nat) (now : Nat)
    (hprev : ∀ inv, prev = some inv → inv ≤ now) :
    ∃ inv, maxOpt prev now = some inv ∧ now ≤ inv ∧ inv ≤ now := by
  cases prev with
  | none => exact ⟨now, rfl, Nat.le_refl _, Nat.le_refl _⟩
  | some t =>
      have ht := hprev t rfl
      unfold maxOpt
      by_cases h : now > t
      · simp [h]
      · simp [h]; omega

private def FreshAfter {R : Type} (commits : List (CommitRecord R))
    (readAt pv : Nat) : Prop :=
  ∀ c ∈ commits, readAt > c.commitAt → pv ≥ c.version

private def ReplicaInv {R IK : Type} (cfg : StrictCacheConfig)
    (now pv : Nat) (commits : List (CommitRecord R))
    (rep : StrictReplica IK) : Prop :=
  rep.invalidatedUpTo ≤ pv
    ∧ (∀ inv, rep.invalidatedAt = some inv → inv ≤ now)
    ∧ (∀ rd ∈ rep.inFlightIters,
        rd.readAt ≤ now
          ∧ rd.readGen ≤ rep.generation
          ∧ rd.policyVersion ≤ pv
          ∧ FreshAfter commits rd.readAt rd.policyVersion
          ∧ (strictlyAfterOpt rd.readAt rep.invalidatedAt = true →
              rd.policyVersion ≥ rep.invalidatedUpTo))
    ∧ (∀ kv ∈ rep.iterEntries,
        kv.2.lastModified ≤ now
          ∧ kv.2.generation ≤ rep.generation
          ∧ kv.2.expiresAt ≤ kv.2.lastModified + cfg.iteratorTTL
          ∧ kv.2.policyVersion ≤ pv
          ∧ FreshAfter commits kv.2.lastModified kv.2.policyVersion
          ∧ (strictlyAfterOpt kv.2.lastModified rep.invalidatedAt = true →
              kv.2.policyVersion ≥ rep.invalidatedUpTo))
    ∧ (∀ kv ∈ rep.scopeEntries,
        kv.2.sourceReadAt ≤ kv.2.startedAt
          ∧ kv.2.startedAt ≤ now
          ∧ kv.2.generation ≤ rep.generation
          ∧ kv.2.expiresAt ≤ kv.2.sourceReadAt + cfg.cacheTTL
          ∧ kv.2.policyVersion ≤ pv
          ∧ FreshAfter commits kv.2.sourceReadAt kv.2.policyVersion
          ∧ (kv.2.generation = rep.generation →
              kv.2.policyVersion ≥ rep.invalidatedUpTo))
    ∧ (∀ kv ∈ rep.flights,
        kv.2.key = kv.1.key
          ∧ kv.2.generation = kv.1.generation
          ∧ kv.2.generation ≤ rep.generation
          ∧ kv.2.sourceReadAt ≤ kv.2.startedAt
          ∧ kv.2.startedAt ≤ now
          ∧ kv.2.startedAt ≤ kv.2.sourceReadAt + cfg.iteratorTTL
          ∧ kv.2.policyVersion ≤ pv
          ∧ FreshAfter commits kv.2.sourceReadAt kv.2.policyVersion
          ∧ (kv.2.generation = rep.generation →
              kv.2.policyVersion ≥ rep.invalidatedUpTo)
          ∧ (∀ f ∈ kv.2.followers,
              f.key = kv.1.key
                ∧ f.joinedAt ≤ now
                ∧ (f.isLeader = false → f.joinedAt < kv.2.startedAt + cfg.scopeTTL)
                ∧ (f.isLeader = true → f.joinedAt = kv.2.startedAt)))

private def StrictInv {R IK : Type} (cfg : StrictCacheConfig)
    (s : StrictCacheState R IK) : Prop :=
  (∀ c ∈ s.commits,
      c.version ≤ s.policyVersion ∧ c.commitAt ≤ s.now ∧ c.outcome.didCommit = true)
    ∧ (∀ kv ∈ s.replicas, ReplicaInv cfg s.now s.policyVersion s.commits kv.2)
    ∧ (∀ d ∈ s.deliveries,
        d.seq < s.nextSeq
          ∧ d.sourceReadAt ≤ s.now
          ∧ d.joinedAt ≤ d.deliveredAt
          ∧ d.deliveredAt ≤ s.now
          ∧ d.policyVersion ≤ s.policyVersion
          ∧ FreshAfter s.commits d.sourceReadAt d.policyVersion
          ∧ (d.isLeader = false → d.joinedAt < d.sourceReadAt + cfg.cacheTTL)
          ∧ (d.isLeader = true → d.joinedAt ≤ d.sourceReadAt + cfg.iteratorTTL))

private theorem empty_replica_inv {R IK : Type} (cfg : StrictCacheConfig)
    (now pv : Nat) (commits : List (CommitRecord R)) :
    ReplicaInv cfg now pv commits ({} : StrictReplica IK) := by
  refine ⟨Nat.zero_le _, ?_, ?_, ?_, ?_, ?_⟩ <;> intro _ h <;> cases h

private theorem getReplica_inv {R IK : Type} [DecidableEq R]
    {cfg : StrictCacheConfig} {s : StrictCacheState R IK}
    (hinv : StrictInv cfg s) (r : R) :
    ReplicaInv cfg s.now s.policyVersion s.commits (getReplica s r) := by
  unfold getReplica
  cases h : assocGet s.replicas r with
  | none => exact empty_replica_inv cfg s.now s.policyVersion s.commits
  | some rep => exact hinv.2.1 (r, rep) (assocGet_mem s.replicas r rep h)

private theorem putReplica_inv {R IK : Type} [DecidableEq R]
    {cfg : StrictCacheConfig} {s : StrictCacheState R IK}
    (hinv : StrictInv cfg s) (r : R) (rep : StrictReplica IK)
    (hrep : ReplicaInv cfg s.now s.policyVersion s.commits rep) :
    StrictInv cfg (putReplica s r rep) := by
  refine ⟨hinv.1, ?_, hinv.2.2⟩
  intro kv hkv
  rcases assocPut_mem hkv with rfl | hmem
  · exact hrep
  · exact hinv.2.1 kv hmem

private theorem freshAfter_cons {R : Type} {commits : List (CommitRecord R)}
    {c0 : CommitRecord R} {readAt pv : Nat}
    (hf : FreshAfter commits readAt pv) (hle : readAt ≤ c0.commitAt) :
    FreshAfter (c0 :: commits) readAt pv := by
  intro c hc hgt
  rcases List.mem_cons.mp hc with rfl | hmem
  · omega
  · exact hf c hmem hgt

private theorem strictRecordCommit_inv {R IK : Type}
    {cfg : StrictCacheConfig} {s : StrictCacheState R IK}
    (hinv : StrictInv cfg s) (r : R) (outcome : CommitOutcome) :
    StrictInv cfg (strictRecordCommit s r outcome) := by
  unfold strictRecordCommit
  cases hd : outcome.didCommit with
  | false => exact hinv
  | true =>
      simp only [↓reduceIte]
      rcases hinv with ⟨hc, hreps, hdel⟩
      refine ⟨?_, ?_, ?_⟩
      · intro c hcm
        rcases List.mem_cons.mp hcm with rfl | hmem
        · exact ⟨Nat.le_refl _, Nat.le_refl _, hd⟩
        · have ⟨h1, h2, h3⟩ := hc c hmem
          exact ⟨by dsimp only; omega, h2, h3⟩
      · intro kv hkv
        rcases hreps kv hkv with ⟨hup, hia, hif, hit, hsc, hfl⟩
        refine ⟨by dsimp only; omega, hia, ?_, ?_, ?_, ?_⟩
        · intro rd hrd
          rcases hif rd hrd with ⟨a1, a2, a3, a4, a5⟩
          exact ⟨a1, a2, by dsimp only; omega, freshAfter_cons a4 a1, a5⟩
        · intro e he
          rcases hit e he with ⟨a1, a2, a3, a4, a5, a6⟩
          exact ⟨a1, a2, a3, by dsimp only; omega, freshAfter_cons a5 a1, a6⟩
        · intro e he
          rcases hsc e he with ⟨a1, a2, a3, a4, a5, a6, a7⟩
          exact ⟨a1, a2, a3, a4, by dsimp only; omega, freshAfter_cons a6 (by dsimp only; omega), a7⟩
        · intro e he
          rcases hfl e he with ⟨a1, a2, a3, a4, a5, a6, a7, a8, a9, a10⟩
          exact ⟨a1, a2, a3, a4, a5, a6, by dsimp only; omega, freshAfter_cons a8 (by dsimp only; omega), a9, a10⟩
      · intro d hdm
        rcases hdel d hdm with ⟨a1, a2, a3, a4, a5, a6, a7, a8⟩
        exact ⟨a1, a2, a3, a4, by dsimp only; omega, freshAfter_cons a6 a2, a7, a8⟩

private theorem strictInvalidateReplica_inv {R IK : Type} [DecidableEq R]
    {cfg : StrictCacheConfig} {s : StrictCacheState R IK}
    (hinv : StrictInv cfg s) (r : R) :
    StrictInv cfg (strictInvalidateReplica s r) := by
  unfold strictInvalidateReplica
  rcases getReplica_inv hinv r with ⟨_, hia, hif, hit, hsc, hfl⟩
  obtain ⟨inv, hmax, hge, hle⟩ := maxOpt_bounds _ s.now hia
  apply putReplica_inv hinv r
  refine ⟨Nat.le_refl _, ?_, ?_, ?_, ?_, ?_⟩
  · intro inv' h'; rw [hmax] at h'; cases h'; exact hle
  · intro rd hrd
    rcases hif rd hrd with ⟨a1, a2, a3, a4, _⟩
    refine ⟨a1, by dsimp only; omega, a3, a4, ?_⟩
    intro ha
    simp only [hmax, strictlyAfterOpt, decide_eq_true_eq] at ha
    omega
  · intro e he
    rcases hit e he with ⟨a1, a2, a3, a4, a5, _⟩
    refine ⟨a1, by dsimp only; omega, a3, a4, a5, ?_⟩
    intro ha
    simp only [hmax, strictlyAfterOpt, decide_eq_true_eq] at ha
    omega
  · intro e he
    rcases hsc e he with ⟨a1, a2, a3, a4, a5, a6, _⟩
    exact ⟨a1, a2, by dsimp only; omega, a4, a5, a6, fun hg => by dsimp only at hg; omega⟩
  · intro e he
    rcases hfl e he with ⟨a1, a2, a3, a4, a5, a6, a7, a8, _, a10⟩
    exact ⟨a1, a2, by dsimp only; omega, a4, a5, a6, a7, a8, (fun hg => by dsimp only at hg; omega), a10⟩

private theorem strictStep_inv {R IK : Type} [DecidableEq R] [DecidableEq IK]
    {cfg : StrictCacheConfig} {s : StrictCacheState R IK}
    (hinv : StrictInv cfg s) (act : StrictAction R IK) :
    StrictInv cfg (strictStep cfg s act) := by
  cases act with
  | tick dt =>
      dsimp only [strictStep]
      rcases hinv with ⟨hc, hreps, hdel⟩
      refine ⟨?_, ?_, ?_⟩
      · intro c hcm; rcases hc c hcm with ⟨a1, a2, a3⟩; exact ⟨a1, by dsimp only; omega, a3⟩
      · intro kv hkv
        rcases hreps kv hkv with ⟨hup, hia, hif, hit, hsc, hfl⟩
        refine ⟨hup, (fun inv h => by have := hia inv h; dsimp only; omega), ?_, ?_, ?_, ?_⟩
        · intro rd hrd; rcases hif rd hrd with ⟨a1, a2, a3, a4, a5⟩
          exact ⟨by dsimp only; omega, a2, a3, a4, a5⟩
        · intro e he; rcases hit e he with ⟨a1, a2, a3, a4, a5, a6⟩
          exact ⟨by dsimp only; omega, a2, a3, a4, a5, a6⟩
        · intro e he; rcases hsc e he with ⟨a1, a2, a3, a4, a5, a6, a7⟩
          exact ⟨a1, by dsimp only; omega, a3, a4, a5, a6, a7⟩
        · intro e he; rcases hfl e he with ⟨a1, a2, a3, a4, a5, a6, a7, a8, a9, a10⟩
          refine ⟨a1, a2, a3, a4, by dsimp only; omega, a6, a7, a8, a9, ?_⟩
          intro f hf; rcases a10 f hf with ⟨b1, b2, b3, b4⟩
          exact ⟨b1, by dsimp only; omega, b3, b4⟩
      · intro d hdm; rcases hdel d hdm with ⟨a1, a2, a3, a4, a5, a6, a7, a8⟩
        exact ⟨a1, by dsimp only; omega, a3, by dsimp only; omega, a5, a6, a7, a8⟩
  | commitPending r outcome =>
      exact strictRecordCommit_inv hinv r outcome
  | invalidate r =>
      exact strictInvalidateReplica_inv hinv r
  | commitAndInvalidate r outcome =>
      exact strictInvalidateReplica_inv (strictRecordCommit_inv hinv r outcome) r
  | startIterRead r rid ik payload =>
      dsimp only [strictStep]
      rcases getReplica_inv hinv r with ⟨hup, hia, hif, hit, hsc, hfl⟩
      apply putReplica_inv hinv r
      refine ⟨hup, hia, ?_, hit, hsc, hfl⟩
      intro rd hrd
      rcases List.mem_cons.mp hrd with rfl | hmem
      · exact ⟨Nat.le_refl _, Nat.le_refl _, Nat.le_refl _,
          fun c hc _ => (hinv.1 c hc).1, fun _ => hup⟩
      · exact hif rd (dropRead_mem hmem)
  | flushIter r rid =>
      dsimp only [strictStep]
      cases hfind : findRead (getReplica s r).inFlightIters rid with
      | none => exact hinv
      | some rd =>
          rcases getReplica_inv hinv r with ⟨hup, hia, hif, hit, hsc, hfl⟩
          rcases hif rd (findRead_mem _ _ _ hfind) with ⟨r1, _, r3, r4, r5⟩
          apply putReplica_inv hinv r
          refine ⟨hup, hia, fun x hx => hif x (dropRead_mem hx), ?_, hsc, hfl⟩
          intro kv hkv
          dsimp only at hkv
          split at hkv
          · rename_i hcond
            simp only [Bool.and_eq_true, decide_eq_true_eq, remainingTTL] at hcond
            have hrem : 0 < cfg.iteratorTTL - (s.now - rd.readAt) := of_decide_eq_true hcond.1.2
            rcases assocPut_mem hkv with rfl | hmem
            · refine ⟨r1, Nat.le_refl _, ?_, r3, r4, r5⟩
              dsimp only [remainingTTL]; omega
            · exact hit kv hmem
          · exact hit kv hkv
  | flushIterRacy r rid =>
      dsimp only [strictStep]
      cases hfind : findRead (getReplica s r).inFlightIters rid with
      | none => exact hinv
      | some rd =>
          rcases getReplica_inv hinv r with ⟨hup, hia, hif, hit, hsc, hfl⟩
          rcases hif rd (findRead_mem _ _ _ hfind) with ⟨r1, _, r3, r4, r5⟩
          apply putReplica_inv hinv r
          refine ⟨hup, hia, fun x hx => hif x (dropRead_mem hx), ?_, hsc, hfl⟩
          intro kv hkv
          dsimp only at hkv
          split at hkv
          · rename_i hcond
            simp only [Bool.and_eq_true, decide_eq_true_eq, remainingTTL] at hcond
            have hrem : 0 < cfg.iteratorTTL - (s.now - rd.readAt) := of_decide_eq_true hcond.2
            rcases assocPut_mem hkv with rfl | hmem
            · refine ⟨r1, Nat.le_refl _, ?_, r3, r4, r5⟩
              dsimp only [remainingTTL]; omega
            · exact hit kv hmem
          · exact hit kv hkv
  | startFlightFromDB r fid leaderId key allowed =>
      dsimp only [strictStep]
      split
      · rcases getReplica_inv hinv r with ⟨hup, hia, hif, hit, hsc, hfl⟩
        apply putReplica_inv hinv r
        refine ⟨hup, hia, hif, hit, hsc, ?_⟩
        intro kv hkv
        rcases assocPut_mem hkv with rfl | hmem
        · refine ⟨rfl, rfl, Nat.le_refl _, Nat.le_refl _, Nat.le_refl _, by dsimp only; omega,
            Nat.le_refl _, fun c hc _ => (hinv.1 c hc).1, fun _ => hup, ?_⟩
          intro f hf
          rcases List.mem_singleton.mp hf with rfl
          exact ⟨rfl, Nat.le_refl _, (fun h => by cases h), fun _ => rfl⟩
        · exact hfl kv hmem
      · exact hinv
  | startFlightFromIter r fid leaderId key ik allowed =>
      dsimp only [strictStep]
      cases hget : strictIterGet s r ik with
      | none => exact hinv
      | some e =>
          dsimp only
          split
          · rcases getReplica_inv hinv r with ⟨hup, hia, hif, hit, hsc, hfl⟩
            unfold strictIterGet at hget
            cases ha : assocGet (getReplica s r).iterEntries ik with
            | none => simp [ha] at hget
            | some e' =>
                simp only [ha] at hget
                split at hget
                · rename_i hcond
                  cases hget
                  simp only [Bool.and_eq_true, decide_eq_true_eq] at hcond
                  rcases hit (ik, e) (assocGet_mem _ _ _ ha) with ⟨e1, _, e3, e4, e5, e6⟩
                  dsimp only at e1 e3 e4 e5 e6
                  apply putReplica_inv hinv r
                  refine ⟨hup, hia, hif, hit, hsc, ?_⟩
                  intro kv hkv
                  rcases assocPut_mem hkv with rfl | hmem
                  · refine ⟨rfl, rfl, Nat.le_refl _, e1, Nat.le_refl _, by dsimp only; omega,
                      e4, e5, fun _ => e6 hcond.1.2, ?_⟩
                    intro f hf
                    rcases List.mem_singleton.mp hf with rfl
                    exact ⟨rfl, Nat.le_refl _, (fun h => by cases h), fun _ => rfl⟩
                  · exact hfl kv hmem
                · cases hget
          · exact hinv
  | joinFlight r key followerId =>
      dsimp only [strictStep]
      cases hget : assocGet (getReplica s r).flights { key := key, generation := (getReplica s r).generation } with
      | none => exact hinv
      | some fl =>
          dsimp only
          split
          · rename_i hcond
            simp only [Bool.and_eq_true, decide_eq_true_eq] at hcond
            rcases getReplica_inv hinv r with ⟨hup, hia, hif, hit, hsc, hfl⟩
            rcases hfl (_, fl) (assocGet_mem _ _ _ hget) with ⟨a1, a2, a3, a4, a5, a6, a7, a8, a9, a10⟩
            apply putReplica_inv hinv r
            refine ⟨hup, hia, hif, hit, hsc, ?_⟩
            intro kv hkv
            rcases assocPut_mem hkv with rfl | hmem
            · refine ⟨a1, a2, a3, a4, a5, a6, a7, a8, a9, ?_⟩
              intro f hf
              rcases List.mem_cons.mp hf with rfl | hfm
              · exact ⟨rfl, Nat.le_refl _, fun _ => hcond.2, (fun h => by cases h)⟩
              · exact a10 f hfm
            · exact hfl kv hmem
          · exact hinv
  | finishFlight r fKey =>
      dsimp only [strictStep]
      cases hget : assocGet (getReplica s r).flights fKey with
      | none => exact hinv
      | some fl =>
          dsimp only
          rcases getReplica_inv hinv r with ⟨hup, hia, hif, hit, hsc, hfl⟩
          rcases hfl (fKey, fl) (assocGet_mem _ _ _ hget) with ⟨_, _, a3, a4, a5, a6, a7, a8, a9, a10⟩
          dsimp only at a3 a4 a5 a6 a7 a8 a9 a10
          split
          · rename_i hgen
            have hgen' : fl.generation = (getReplica s r).generation := of_decide_eq_true hgen
            refine ⟨hinv.1, ?_, ?_⟩
            · intro kv hkv
              rcases assocPut_mem hkv with rfl | hmem
              · refine ⟨hup, hia, hif, hit, ?_, fun x hx => hfl x (assocDelete_mem hx)⟩
                intro skv hskv
                dsimp only at hskv
                split at hskv
                · rcases assocPut_mem hskv with rfl | hsm
                  · refine ⟨a4, a5, a3, ?_, a7, a8, fun _ => a9 hgen'⟩
                    dsimp only [StrictCacheConfig.cacheTTL]; omega
                  · exact hsc skv hsm
                · exact hsc skv hskv
              · exact hinv.2.1 kv hmem
            · intro d hd
              rcases List.mem_append.mp hd with hnew | hold
              · simp only [mkDeliveries, List.mem_map] at hnew
                rcases hnew with ⟨f, hf, rfl⟩
                rcases a10 f hf with ⟨_, b2, b3, b4⟩
                refine ⟨by dsimp only; omega, by dsimp only [putReplica]; omega,
                  b2, Nat.le_refl _, a7, a8, ?_, ?_⟩
                · intro hnl
                  have := b3 hnl
                  dsimp only [StrictCacheConfig.cacheTTL]; omega
                · intro hl
                  have := b4 hl
                  dsimp only; omega
              · rcases hinv.2.2 d hold with ⟨c1, c2, c3, c4, c5, c6, c7, c8⟩
                exact ⟨by dsimp only; omega, c2, c3, c4, c5, c6, c7, c8⟩
          · apply putReplica_inv hinv r
            exact ⟨hup, hia, hif, hit, hsc, fun x hx => hfl x (assocDelete_mem hx)⟩
  | cancelFlight r fKey =>
      dsimp only [strictStep]
      rcases getReplica_inv hinv r with ⟨hup, hia, hif, hit, hsc, hfl⟩
      apply putReplica_inv hinv r
      exact ⟨hup, hia, hif, hit, hsc, fun x hx => hfl x (assocDelete_mem hx)⟩
  | evictIter r ik =>
      dsimp only [strictStep]
      rcases getReplica_inv hinv r with ⟨hup, hia, hif, hit, hsc, hfl⟩
      apply putReplica_inv hinv r
      exact ⟨hup, hia, hif, fun x hx => hit x (assocDelete_mem hx), hsc, hfl⟩
  | evictScope r key =>
      dsimp only [strictStep]
      rcases getReplica_inv hinv r with ⟨hup, hia, hif, hit, hsc, hfl⟩
      apply putReplica_inv hinv r
      exact ⟨hup, hia, hif, hit, fun x hx => hsc x (assocDelete_mem hx), hfl⟩

private theorem runStrict_inv_from {R IK : Type} [DecidableEq R] [DecidableEq IK]
    {cfg : StrictCacheConfig} (s : StrictCacheState R IK)
    (acts : List (StrictAction R IK)) (hinv : StrictInv cfg s) :
    StrictInv cfg (runStrict cfg s acts) := by
  induction acts generalizing s with
  | nil => exact hinv
  | cons a rest ih => exact ih (strictStep cfg s a) (strictStep_inv hinv a)

private theorem initStrictCache_inv {R IK : Type} (cfg : StrictCacheConfig) :
    StrictInv cfg (initStrictCache R IK) :=
  ⟨(fun _ h => by cases h), (fun _ h => by cases h), (fun _ h => by cases h)⟩

private theorem runStrict_inv {R IK : Type} [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (acts : List (StrictAction R IK)) :
    StrictInv cfg (runStrict cfg (initStrictCache R IK) acts) :=
  runStrict_inv_from _ acts (initStrictCache_inv cfg)

private theorem putReplica_upTo_ge {R IK : Type} [DecidableEq R]
    (s : StrictCacheState R IK) (r r' : R) (rep : StrictReplica IK) (v : Nat)
    (hcur : (getReplica s r).invalidatedUpTo ≥ v)
    (hnew : rep.invalidatedUpTo ≥ (getReplica s r').invalidatedUpTo) :
    (getReplica (putReplica s r' rep) r).invalidatedUpTo ≥ v := by
  by_cases hr : r' = r
  · subst hr; rw [getReplica_put_eq]; omega
  · rw [getReplica_put_ne s rep hr]; exact hcur

private theorem strictStep_local_post {R IK : Type} [DecidableEq R] [DecidableEq IK]
    {cfg : StrictCacheConfig} {s : StrictCacheState R IK}
    (r : R) (v seq0 : Nat)
    (hinv : StrictInv cfg s)
    (hup : (getReplica s r).invalidatedUpTo ≥ v)
    (hseq : s.nextSeq ≥ seq0)
    (hdel : ∀ d ∈ s.deliveries, d.seq ≥ seq0 → d.replica = r → d.policyVersion ≥ v)
    (act : StrictAction R IK) :
    let s' := strictStep cfg s act
    (getReplica s' r).invalidatedUpTo ≥ v
      ∧ s'.nextSeq ≥ seq0
      ∧ (∀ d ∈ s'.deliveries, d.seq ≥ seq0 → d.replica = r → d.policyVersion ≥ v) := by
  cases act with
  | tick _ => exact ⟨hup, hseq, hdel⟩
  | commitPending r' outcome =>
      dsimp only [strictStep, strictRecordCommit]
      cases outcome.didCommit <;> exact ⟨hup, hseq, hdel⟩
  | invalidate r' =>
      dsimp only [strictStep, strictInvalidateReplica]
      have hle := (getReplica_inv hinv r').1
      exact ⟨putReplica_upTo_ge s r r' _ v hup hle, hseq, hdel⟩
  | commitAndInvalidate r' outcome =>
      dsimp only [strictStep]
      have hinv1 := strictRecordCommit_inv hinv r' outcome
      have hup1 : (getReplica (strictRecordCommit s r' outcome) r).invalidatedUpTo ≥ v := by
        unfold strictRecordCommit; cases outcome.didCommit <;> exact hup
      have hseq1 : (strictRecordCommit s r' outcome).nextSeq ≥ seq0 := by
        unfold strictRecordCommit; cases outcome.didCommit <;> exact hseq
      have hdel1 : ∀ d ∈ (strictRecordCommit s r' outcome).deliveries,
          d.seq ≥ seq0 → d.replica = r → d.policyVersion ≥ v := by
        unfold strictRecordCommit; cases outcome.didCommit <;> exact hdel
      have hle := (getReplica_inv hinv1 r').1
      exact ⟨putReplica_upTo_ge _ r r' _ v hup1 hle, hseq1, hdel1⟩
  | startIterRead r' _ _ _ =>
      exact ⟨putReplica_upTo_ge s r r' _ v hup (Nat.le_refl _), hseq, hdel⟩
  | flushIter r' rid =>
      dsimp only [strictStep]
      cases findRead (getReplica s r').inFlightIters rid with
      | none => exact ⟨hup, hseq, hdel⟩
      | some _ => exact ⟨putReplica_upTo_ge s r r' _ v hup (Nat.le_refl _), hseq, hdel⟩
  | flushIterRacy r' rid =>
      dsimp only [strictStep]
      cases findRead (getReplica s r').inFlightIters rid with
      | none => exact ⟨hup, hseq, hdel⟩
      | some _ => exact ⟨putReplica_upTo_ge s r r' _ v hup (Nat.le_refl _), hseq, hdel⟩
  | startFlightFromDB r' _ _ _ _ =>
      dsimp only [strictStep]
      split
      · exact ⟨putReplica_upTo_ge s r r' _ v hup (Nat.le_refl _), hseq, hdel⟩
      · exact ⟨hup, hseq, hdel⟩
  | startFlightFromIter r' _ _ _ ik _ =>
      dsimp only [strictStep]
      cases strictIterGet s r' ik with
      | none => exact ⟨hup, hseq, hdel⟩
      | some _ =>
          dsimp only
          split
          · exact ⟨putReplica_upTo_ge s r r' _ v hup (Nat.le_refl _), hseq, hdel⟩
          · exact ⟨hup, hseq, hdel⟩
  | joinFlight r' key _ =>
      dsimp only [strictStep]
      cases assocGet (getReplica s r').flights { key := key, generation := (getReplica s r').generation } with
      | none => exact ⟨hup, hseq, hdel⟩
      | some _ =>
          dsimp only
          split
          · exact ⟨putReplica_upTo_ge s r r' _ v hup (Nat.le_refl _), hseq, hdel⟩
          · exact ⟨hup, hseq, hdel⟩
  | finishFlight r' fKey =>
      dsimp only [strictStep]
      cases hget : assocGet (getReplica s r').flights fKey with
      | none => exact ⟨hup, hseq, hdel⟩
      | some fl =>
          dsimp only
          split
          · rename_i hgen
            have hgen' : fl.generation = (getReplica s r').generation := of_decide_eq_true hgen
            refine ⟨putReplica_upTo_ge s r r' _ v hup (Nat.le_refl _), by dsimp only; omega, ?_⟩
            intro d hd hds hdr
            rcases List.mem_append.mp hd with hnew | hold
            · simp only [mkDeliveries, List.mem_map] at hnew
              rcases hnew with ⟨f, _, rfl⟩
              dsimp only at hdr ⊢
              subst hdr
              have hfl := (getReplica_inv hinv r').2.2.2.2.2 (fKey, fl) (assocGet_mem _ _ _ hget)
              have hpv := hfl.2.2.2.2.2.2.2.2.1 hgen'
              dsimp only at hpv
              omega
            · exact hdel d hold hds hdr
          · exact ⟨putReplica_upTo_ge s r r' _ v hup (Nat.le_refl _), hseq, hdel⟩
  | cancelFlight r' _ =>
      exact ⟨putReplica_upTo_ge s r r' _ v hup (Nat.le_refl _), hseq, hdel⟩
  | evictIter r' _ =>
      exact ⟨putReplica_upTo_ge s r r' _ v hup (Nat.le_refl _), hseq, hdel⟩
  | evictScope r' _ =>
      exact ⟨putReplica_upTo_ge s r r' _ v hup (Nat.le_refl _), hseq, hdel⟩

private theorem runStrict_local_post {R IK : Type} [DecidableEq R] [DecidableEq IK]
    {cfg : StrictCacheConfig} (s : StrictCacheState R IK)
    (post : List (StrictAction R IK)) (r : R) (v seq0 : Nat)
    (hinv : StrictInv cfg s)
    (hup : (getReplica s r).invalidatedUpTo ≥ v)
    (hseq : s.nextSeq ≥ seq0)
    (hdel : ∀ d ∈ s.deliveries, d.seq ≥ seq0 → d.replica = r → d.policyVersion ≥ v) :
    let s' := runStrict cfg s post
    (getReplica s' r).invalidatedUpTo ≥ v
      ∧ (∀ d ∈ s'.deliveries, d.seq ≥ seq0 → d.replica = r → d.policyVersion ≥ v) := by
  induction post generalizing s with
  | nil => exact ⟨hup, hdel⟩
  | cons a rest ih =>
      have ⟨u', q', d'⟩ := strictStep_local_post r v seq0 hinv hup hseq hdel a
      exact ih (strictStep cfg s a) (strictStep_inv hinv a) u' q' d'

private theorem local_fresh_from_inv {R IK : Type} [DecidableEq R] [DecidableEq IK]
    {cfg : StrictCacheConfig} {s : StrictCacheState R IK} (r : R) (v : Nat)
    (hinv : StrictInv cfg s) (hup : (getReplica s r).invalidatedUpTo ≥ v) :
    (∀ ik e, strictIterGet s r ik = some e → e.policyVersion ≥ v)
      ∧ (∀ k pv b, strictScopeGet s r k = some (pv, b) → pv ≥ v) := by
  have hrep := getReplica_inv hinv r
  constructor
  · intro ik e hget
    unfold strictIterGet at hget
    cases ha : assocGet (getReplica s r).iterEntries ik with
    | none => simp [ha] at hget
    | some e' =>
        simp only [ha] at hget
        split at hget
        · rename_i hcond
          cases hget
          simp only [Bool.and_eq_true, decide_eq_true_eq] at hcond
          have he := hrep.2.2.2.1 (ik, e) (assocGet_mem _ _ _ ha)
          have hpv := he.2.2.2.2.2 hcond.1.2
          dsimp only at hpv
          omega
        · cases hget
  · intro k pv b hget
    unfold strictScopeGet at hget
    cases ha : assocGet (getReplica s r).scopeEntries k with
    | none => simp [ha] at hget
    | some e' =>
        simp only [ha] at hget
        split at hget
        · rename_i hcond
          cases hget
          simp only [Bool.and_eq_true, decide_eq_true_eq] at hcond
          have he := hrep.2.2.2.2.1 (k, e') (assocGet_mem _ _ _ ha)
          have hpv := he.2.2.2.2.2.2 hcond.1
          dsimp only at hpv
          omega
        · cases hget

theorem strict_ofTotal_ttl (total : Nat) :
    (StrictCacheConfig.ofTotal total).cacheTTL = total
      ∧ (total > 0 → (StrictCacheConfig.ofTotal total).scopeTTL > 0) := by
  unfold StrictCacheConfig.ofTotal StrictCacheConfig.cacheTTL splitCacheTTL
  dsimp only
  constructor <;> omega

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
          d.policyVersion ≥ s0.policyVersion) := by
  dsimp only
  have hinv0 := runStrict_inv cfg pre
  have hinv1 := strictStep_inv hinv0 (.invalidate r)
  have hinv2 := runStrict_inv_from _ post hinv1
  have hup1 : (getReplica (strictStep cfg (runStrict cfg (initStrictCache R IK) pre) (.invalidate r)) r).invalidatedUpTo
      ≥ (runStrict cfg (initStrictCache R IK) pre).policyVersion := by
    simp [strictStep, strictInvalidateReplica, getReplica_put_eq]
  have hdel1 : ∀ d ∈ (strictStep cfg (runStrict cfg (initStrictCache R IK) pre) (.invalidate r)).deliveries,
      d.seq ≥ (strictStep cfg (runStrict cfg (initStrictCache R IK) pre) (.invalidate r)).nextSeq →
      d.replica = r → d.policyVersion ≥ (runStrict cfg (initStrictCache R IK) pre).policyVersion := by
    intro d hd hds
    have hlt := (hinv1.2.2 d hd).1
    omega
  have ⟨hup2, hdel2⟩ := runStrict_local_post _ post r _ _ hinv1 hup1 (Nat.le_refl _) hdel1
  have ⟨hit, hsc⟩ := local_fresh_from_inv r _ hinv2 hup2
  exact ⟨fun c hc => (hinv0.1 c hc).1, hit, hsc, hdel2⟩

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
          d.policyVersion ≥ s1.policyVersion) := by
  dsimp only
  have h := strict_local_no_stale_after_invalidate cfg (pre ++ [.commitPending r outcome]) post r
  have hrun : runStrict cfg (initStrictCache R IK) (pre ++ [.commitPending r outcome]) =
      strictRecordCommit (runStrict cfg (initStrictCache R IK) pre) r outcome := by
    simp [runStrict, List.foldl_append, strictStep]
  have hpv : (strictRecordCommit (runStrict cfg (initStrictCache R IK) pre) r outcome).policyVersion =
      (runStrict cfg (initStrictCache R IK) pre).policyVersion + 1 := by
    simp [strictRecordCommit, hcommit]
  have hstep : strictStep cfg (strictRecordCommit (runStrict cfg (initStrictCache R IK) pre) r outcome) (.invalidate r) =
      strictStep cfg (runStrict cfg (initStrictCache R IK) pre) (.commitAndInvalidate r outcome) := rfl
  have hpv1 : (strictStep cfg (runStrict cfg (initStrictCache R IK) pre) (.commitAndInvalidate r outcome)).policyVersion =
      (strictRecordCommit (runStrict cfg (initStrictCache R IK) pre) r outcome).policyVersion := rfl
  dsimp only at h
  rw [hrun, hstep] at h
  rw [hpv1]
  exact ⟨hpv, h.2.1, h.2.2.1, h.2.2.2⟩

theorem strict_ambiguous_abort_invalidates {R IK : Type}
    [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (s : StrictCacheState R IK) (r : R) :
    let s' := strictStep cfg s (.commitAndInvalidate r .ambiguousAborted)
    s'.policyVersion = s.policyVersion
      ∧ s'.commits = s.commits
      ∧ (getReplica s' r).generation = (getReplica s r).generation + 1
      ∧ (∃ inv, (getReplica s' r).invalidatedAt = some inv ∧ s.now ≤ inv) := by
  simp only [strictStep, strictRecordCommit, CommitOutcome.didCommit, Bool.false_eq_true,
    ↓reduceIte, strictInvalidateReplica]
  refine ⟨rfl, rfl, ?_, ?_⟩
  · simp [getReplica_put_eq]
  · rw [getReplica_put_eq]
    dsimp only
    cases (getReplica s r).invalidatedAt with
    | none => exact ⟨s.now, rfl, Nat.le_refl _⟩
    | some t =>
        unfold maxOpt
        by_cases h : s.now > t
        · simp [h]
        · simp [h]; omega

theorem strict_peer_scopeGet_no_stale_after_ttl {R IK : Type}
    [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (acts : List (StrictAction R IK))
    (r : R) (k : ScopeCheckKey) (c : CommitRecord R) (pv : Nat) (allowed : Bool)
    (hc : c ∈ (runStrict cfg (initStrictCache R IK) acts).commits)
    (hnow : (runStrict cfg (initStrictCache R IK) acts).now ≥ c.commitAt + cfg.cacheTTL)
    (hget : strictScopeGet (runStrict cfg (initStrictCache R IK) acts) r k = some (pv, allowed)) :
    pv ≥ c.version := by
  have hinv := runStrict_inv cfg acts
  have hrep := getReplica_inv hinv r
  unfold strictScopeGet at hget
  cases ha : assocGet (getReplica (runStrict cfg (initStrictCache R IK) acts) r).scopeEntries k with
  | none => simp [ha] at hget
  | some e =>
      simp only [ha] at hget
      split at hget
      · rename_i hcond
        cases hget
        simp only [Bool.and_eq_true, decide_eq_true_eq] at hcond
        rcases hrep.2.2.2.2.1 (k, e) (assocGet_mem _ _ _ ha) with ⟨_, _, _, hexp, _, hfresh, _⟩
        dsimp only at hexp hfresh
        exact hfresh c hc (by omega)
      · cases hget

theorem strict_peer_follower_no_stale_after_ttl {R IK : Type}
    [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (acts : List (StrictAction R IK))
    (c : CommitRecord R) (d : StrictDelivery R)
    (hc : c ∈ (runStrict cfg (initStrictCache R IK) acts).commits)
    (hd : d ∈ (runStrict cfg (initStrictCache R IK) acts).deliveries)
    (hfollower : d.isLeader = false)
    (hjoin : d.joinedAt ≥ c.commitAt + cfg.cacheTTL) :
    d.policyVersion ≥ c.version := by
  have hinv := runStrict_inv cfg acts
  rcases hinv.2.2 d hd with ⟨_, _, _, _, _, hfresh, hfb, _⟩
  have hlt := hfb hfollower
  exact hfresh c hc (by omega)

theorem strict_peer_delivery_no_stale_after_ttl {R IK : Type}
    [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (acts : List (StrictAction R IK))
    (c : CommitRecord R) (d : StrictDelivery R)
    (hpos : cfg.scopeTTL > 0)
    (hc : c ∈ (runStrict cfg (initStrictCache R IK) acts).commits)
    (hd : d ∈ (runStrict cfg (initStrictCache R IK) acts).deliveries)
    (hjoin : d.joinedAt ≥ c.commitAt + cfg.cacheTTL) :
    d.policyVersion ≥ c.version := by
  have hinv := runStrict_inv cfg acts
  rcases hinv.2.2 d hd with ⟨_, _, _, _, _, hfresh, hfb, hlb⟩
  cases hl : d.isLeader with
  | false =>
      have hlt := hfb hl
      exact hfresh c hc (by omega)
  | true =>
      have hle := hlb hl
      unfold StrictCacheConfig.cacheTTL at hjoin
      exact hfresh c hc (by omega)

theorem strict_flight_followers_same_key {R IK : Type}
    [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (acts : List (StrictAction R IK))
    (r : R) (fk : ScopeFlightKey) (fl : StrictFlight)
    (hfl : (fk, fl) ∈ (getReplica (runStrict cfg (initStrictCache R IK) acts) r).flights) :
    fl.key = fk.key ∧ ∀ f ∈ fl.followers, f.key = fk.key := by
  have hrep := getReplica_inv (runStrict_inv cfg acts) r
  have h := hrep.2.2.2.2.2 (fk, fl) hfl
  exact ⟨h.1, fun f hf => (h.2.2.2.2.2.2.2.2.2 f hf).1⟩

private theorem scopeGet_eq_of_rep {R IK : Type} [DecidableEq R]
    (s1 s2 : StrictCacheState R IK) (r : R) (k : ScopeCheckKey)
    (hnow : s1.now = s2.now)
    (hgen : (getReplica s1 r).generation = (getReplica s2 r).generation)
    (hsc : assocGet (getReplica s1 r).scopeEntries k = assocGet (getReplica s2 r).scopeEntries k) :
    strictScopeGet s1 r k = strictScopeGet s2 r k := by
  dsimp only [strictScopeGet]
  rw [hnow, hgen, hsc]

private theorem flightGet_eq_of_rep {R IK : Type} [DecidableEq R]
    (s1 s2 : StrictCacheState R IK) (r : R) (k : ScopeCheckKey)
    (hgen : (getReplica s1 r).generation = (getReplica s2 r).generation)
    (hfl : ∀ g, assocGet (getReplica s1 r).flights { key := k, generation := g } =
        assocGet (getReplica s2 r).flights { key := k, generation := g }) :
    strictFlightGet s1 r k = strictFlightGet s2 r k := by
  dsimp only [strictFlightGet]
  rw [hgen, hfl]

private theorem fkey_ne_of_key_ne {k1 k2 : ScopeCheckKey} (g1 g2 : Nat)
    (hne : k1 ≠ k2) :
    ({ key := k1, generation := g1 } : ScopeFlightKey) ≠ { key := k2, generation := g2 } := by
  intro h; cases h; exact hne rfl

theorem strict_scope_and_flight_kind_noninterference {R IK : Type}
    [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (s : StrictCacheState R IK)
    (act : StrictAction R IK) (r : R) (k1 k2 : ScopeCheckKey)
    (hact : act.scopeKey? = some k1) (hkind : k1.kind ≠ k2.kind) :
    let s' := strictStep cfg s act
    strictScopeGet s' r k2 = strictScopeGet s r k2
      ∧ strictFlightGet s' r k2 = strictFlightGet s r k2 := by
  have hne : k1 ≠ k2 := fun h => hkind (by subst h; rfl)
  cases act with
  | startFlightFromDB r' _ _ k _ =>
      simp only [StrictAction.scopeKey?, Option.some.injEq] at hact; subst hact
      dsimp only [strictStep]
      split
      · by_cases hr : r' = r
        · subst hr
          refine ⟨scopeGet_eq_of_rep _ _ _ _ rfl (by simp [getReplica_put_eq]) (by simp [getReplica_put_eq]),
            flightGet_eq_of_rep _ _ _ _ (by simp [getReplica_put_eq]) ?_⟩
          intro g; simp [getReplica_put_eq, assocGet_put_ne _ _ (fkey_ne_of_key_ne _ _ hne)]
        · exact ⟨scopeGet_eq_of_rep _ _ _ _ rfl (by simp [getReplica_put_ne _ _ hr]) (by simp [getReplica_put_ne _ _ hr]),
            flightGet_eq_of_rep _ _ _ _ (by simp [getReplica_put_ne _ _ hr]) (fun _ => by simp [getReplica_put_ne _ _ hr])⟩
      · exact ⟨rfl, rfl⟩
  | startFlightFromIter r' _ _ k ik _ =>
      simp only [StrictAction.scopeKey?, Option.some.injEq] at hact; subst hact
      dsimp only [strictStep]
      cases strictIterGet s r' ik with
      | none => exact ⟨rfl, rfl⟩
      | some _ =>
          dsimp only
          split
          · by_cases hr : r' = r
            · subst hr
              refine ⟨scopeGet_eq_of_rep _ _ _ _ rfl (by simp [getReplica_put_eq]) (by simp [getReplica_put_eq]),
                flightGet_eq_of_rep _ _ _ _ (by simp [getReplica_put_eq]) ?_⟩
              intro g; simp [getReplica_put_eq, assocGet_put_ne _ _ (fkey_ne_of_key_ne _ _ hne)]
            · exact ⟨scopeGet_eq_of_rep _ _ _ _ rfl (by simp [getReplica_put_ne _ _ hr]) (by simp [getReplica_put_ne _ _ hr]),
                flightGet_eq_of_rep _ _ _ _ (by simp [getReplica_put_ne _ _ hr]) (fun _ => by simp [getReplica_put_ne _ _ hr])⟩
          · exact ⟨rfl, rfl⟩
  | joinFlight r' k _ =>
      simp only [StrictAction.scopeKey?, Option.some.injEq] at hact; subst hact
      dsimp only [strictStep]
      cases assocGet (getReplica s r').flights { key := k, generation := (getReplica s r').generation } with
      | none => exact ⟨rfl, rfl⟩
      | some _ =>
          dsimp only
          split
          · by_cases hr : r' = r
            · subst hr
              refine ⟨scopeGet_eq_of_rep _ _ _ _ rfl (by simp [getReplica_put_eq]) (by simp [getReplica_put_eq]),
                flightGet_eq_of_rep _ _ _ _ (by simp [getReplica_put_eq]) ?_⟩
              intro g; simp [getReplica_put_eq, assocGet_put_ne _ _ (fkey_ne_of_key_ne _ _ hne)]
            · exact ⟨scopeGet_eq_of_rep _ _ _ _ rfl (by simp [getReplica_put_ne _ _ hr]) (by simp [getReplica_put_ne _ _ hr]),
                flightGet_eq_of_rep _ _ _ _ (by simp [getReplica_put_ne _ _ hr]) (fun _ => by simp [getReplica_put_ne _ _ hr])⟩
          · exact ⟨rfl, rfl⟩
  | finishFlight r' fk =>
      simp only [StrictAction.scopeKey?, Option.some.injEq] at hact; subst hact
      rcases fk with ⟨fkKey, fkGen⟩
      dsimp only at hne
      dsimp only [strictStep]
      cases assocGet (getReplica s r').flights { key := fkKey, generation := fkGen } with
      | none => exact ⟨rfl, rfl⟩
      | some fl =>
          dsimp only
          split
          · by_cases hr : r' = r
            · subst hr
              refine ⟨scopeGet_eq_of_rep _ _ _ _ rfl
                  (by simp [getReplica, putReplica, assocGet_put_eq]) ?_,
                flightGet_eq_of_rep _ _ _ _
                  (by simp [getReplica, putReplica, assocGet_put_eq]) ?_⟩
              · simp only [getReplica, putReplica, assocGet_put_eq, Option.getD_some]
                split
                · exact assocGet_put_ne _ _ hne
                · rfl
              · intro g
                simp [getReplica, putReplica, assocGet_put_eq,
                  assocGet_delete_ne _ (fkey_ne_of_key_ne _ _ hne)]
            · exact ⟨scopeGet_eq_of_rep _ _ _ _ rfl
                  (by simp [getReplica, putReplica, assocGet_put_ne _ _ hr])
                  (by simp [getReplica, putReplica, assocGet_put_ne _ _ hr]),
                flightGet_eq_of_rep _ _ _ _
                  (by simp [getReplica, putReplica, assocGet_put_ne _ _ hr])
                  (fun _ => by simp [getReplica, putReplica, assocGet_put_ne _ _ hr])⟩
          · by_cases hr : r' = r
            · subst hr
              refine ⟨scopeGet_eq_of_rep _ _ _ _ rfl (by simp [getReplica_put_eq]) (by simp [getReplica_put_eq]),
                flightGet_eq_of_rep _ _ _ _ (by simp [getReplica_put_eq]) ?_⟩
              intro g; simp [getReplica_put_eq, assocGet_delete_ne _ (fkey_ne_of_key_ne _ _ hne)]
            · exact ⟨scopeGet_eq_of_rep _ _ _ _ rfl (by simp [getReplica_put_ne _ _ hr]) (by simp [getReplica_put_ne _ _ hr]),
                flightGet_eq_of_rep _ _ _ _ (by simp [getReplica_put_ne _ _ hr]) (fun _ => by simp [getReplica_put_ne _ _ hr])⟩
  | cancelFlight r' fk =>
      simp only [StrictAction.scopeKey?, Option.some.injEq] at hact; subst hact
      rcases fk with ⟨fkKey, fkGen⟩
      dsimp only at hne
      dsimp only [strictStep]
      by_cases hr : r' = r
      · subst hr
        refine ⟨scopeGet_eq_of_rep _ _ _ _ rfl (by simp [getReplica_put_eq]) (by simp [getReplica_put_eq]),
          flightGet_eq_of_rep _ _ _ _ (by simp [getReplica_put_eq]) ?_⟩
        intro g; simp [getReplica_put_eq, assocGet_delete_ne _ (fkey_ne_of_key_ne _ _ hne)]
      · exact ⟨scopeGet_eq_of_rep _ _ _ _ rfl (by simp [getReplica_put_ne _ _ hr]) (by simp [getReplica_put_ne _ _ hr]),
          flightGet_eq_of_rep _ _ _ _ (by simp [getReplica_put_ne _ _ hr]) (fun _ => by simp [getReplica_put_ne _ _ hr])⟩
  | evictScope r' k =>
      simp only [StrictAction.scopeKey?, Option.some.injEq] at hact; subst hact
      dsimp only [strictStep]
      by_cases hr : r' = r
      · subst hr
        exact ⟨scopeGet_eq_of_rep _ _ _ _ rfl (by simp [getReplica_put_eq])
            (by simp [getReplica_put_eq, assocGet_delete_ne _ hne]),
          flightGet_eq_of_rep _ _ _ _ (by simp [getReplica_put_eq]) (fun _ => by simp [getReplica_put_eq])⟩
      · exact ⟨scopeGet_eq_of_rep _ _ _ _ rfl (by simp [getReplica_put_ne _ _ hr]) (by simp [getReplica_put_ne _ _ hr]),
          flightGet_eq_of_rep _ _ _ _ (by simp [getReplica_put_ne _ _ hr]) (fun _ => by simp [getReplica_put_ne _ _ hr])⟩
  | tick _ | commitPending _ _ | invalidate _ | commitAndInvalidate _ _
  | startIterRead _ _ _ _ | flushIter _ _ | flushIterRacy _ _ | evictIter _ _ =>
      cases hact

/-! ## 4. Non-vacuity witnesses -/

private def sampleFgaGraph : Graph Nat :=
  { globalRoles := [(1, .owner, 0)]
  , atespaceParentGlobal := [(10, 0)]
  , actorParentAtespace := [(100, 10)]
  , actorScheduledWorker := [(100, 50)]
  , workerHostNode := [(50, 7)] }

theorem witness_fga_eval_allow_deny_and_fuel :
    ∃ (g : Graph Nat) (owner outsider hostNode otherNode aid : Nat),
      evalFgaTarget g (.user owner) 3 (.actor aid .canUpdate) = false
        ∧ evalFgaTarget g (.user owner) generatedFgaMaxDepth (.actor aid .canUpdate) = true
        ∧ evalFgaTarget g (.user owner) generatedFgaMaxDepth (.actor aid .canGet) = true
        ∧ evalFgaTarget g (.user outsider) generatedFgaMaxDepth (.actor aid .canGet) = false
        ∧ evalFgaTarget g (.node hostNode) generatedFgaMaxDepth (.actor aid .canMintWorkerActorCredential) = true
        ∧ evalFgaTarget g (.node otherNode) generatedFgaMaxDepth (.actor aid .canMintWorkerActorCredential) = false :=
  ⟨sampleFgaGraph, 1, 2, 7, 8, 100, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem witness_encoding_distinct_and_roundtrip :
    formatUser "a:b" ≠ formatUser "a%3Ab"
      ∧ formatUser "*" = "user:%2A"
      ∧ actorObject "team-a/mid" "leaf" ≠ actorObject "team-a" "mid/leaf"
      ∧ actorObject "team-a" "x" ≠ tagObject "team-a" "x"
      ∧ decodeResource (actorObject "team-a/mid" "leaf") = some (.actor "team-a/mid" "leaf")
      ∧ contextualTuples (actorObject "team-a/mid" "leaf") ≠
          contextualTuples (actorObject "team-a" "mid/leaf") := by
  refine ⟨?_, by decide, ?_, ?_, decodeResource_encodeResource (.actor "team-a/mid" "leaf"), ?_⟩
  · intro h; have := formatUser_injective h; contradiction
  · intro h; have := (actorObject_injective h).1; contradiction
  · exact encodeResource_cross_type_disjoint (r1 := .actor "team-a" "x") (r2 := .tag "team-a" "x") (by decide)
  · rw [(contextualTuples_atespaced "team-a/mid" "leaf").1,
        (contextualTuples_atespaced "team-a" "mid/leaf").1]
    intro h
    simp only [List.cons.injEq, TupleKey.mk.injEq] at h
    have := atespaceObject_injective h.1.1
    contradiction

private def wKeyJwt : ScopeCheckKey :=
  { kind := .jwt, user := "user:alice", relation := "can_get", scopeObj := "atespace:team-a" }

private def wKeyMtls : ScopeCheckKey :=
  { kind := .mtls, user := "user:alice", relation := "can_get", scopeObj := "atespace:team-a" }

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
            ∧ d.isLeader = false ∧ d.policyVersion = 1 ∧ d.allowed = false) := by
  refine ⟨wKeyJwt,
    [ .startFlightFromDB 0 1 10 wKeyJwt true
    , .finishFlight 0 { key := wKeyJwt, generation := 0 }
    , .startIterRead 0 0 0 true
    , .startFlightFromDB 0 2 20 wKeyJwt true
    , .joinFlight 0 wKeyJwt 21 ],
    [ .tick 1
    , .startIterRead 0 1 0 false
    , .flushIter 0 1
    , .startFlightFromIter 0 3 30 wKeyJwt 0 false
    , .joinFlight 0 wKeyJwt 31
    , .finishFlight 0 { key := wKeyJwt, generation := 1 } ],
    ?_⟩
  simp [StrictCacheConfig.ofTotal, splitCacheTTL, initStrictCache, runStrict,
    strictStep, strictRecordCommit, strictInvalidateReplica, CommitOutcome.didCommit,
    getReplica, putReplica, strictIterGet, strictScopeGet, strictFlightGet,
    canStartFlight, mkDeliveries, remainingTTL, strictlyAfterOpt, maxOpt,
    assocGet, assocPut, assocDelete, findRead, dropRead]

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
            ∧ d.policyVersion = 1 ∧ d.allowed = false) := by
  refine ⟨wKeyJwt,
    [ .startIterRead 1 0 0 true
    , .commitAndInvalidate 0 .committed
    , .tick 4 ],
    [ .startFlightFromDB 1 2 13 wKeyJwt false
    , .joinFlight 1 wKeyJwt 12
    , .finishFlight 1 { key := wKeyJwt, generation := 0 } ],
    ?_⟩
  simp [StrictCacheConfig.ofTotal, StrictCacheConfig.cacheTTL, splitCacheTTL,
    initStrictCache, runStrict, strictStep, strictRecordCommit,
    strictInvalidateReplica, CommitOutcome.didCommit, getReplica, putReplica,
    strictIterGet, strictScopeGet, strictFlightGet, canStartFlight, mkDeliveries,
    remainingTTL, strictlyAfterOpt, maxOpt, assocGet, assocPut, assocDelete,
    findRead, dropRead]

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
        ∧ strictScopeGet s 0 kJwt = some (0, false) := by
  have hm : mkScopeCheckKey .mtls "alice" "can_get" "atespace:team-a" = wKeyMtls := by decide
  have hj : mkScopeCheckKey .jwt "alice" "can_get" "atespace:team-a" = wKeyJwt := by decide
  refine ⟨"alice", "can_get", "atespace:team-a",
    [ .startFlightFromDB 0 1 10 wKeyMtls true ],
    [ .finishFlight 0 { key := wKeyMtls, generation := 0 }
    , .startFlightFromDB 0 2 20 wKeyJwt false
    , .finishFlight 0 { key := wKeyJwt, generation := 0 } ],
    ?_⟩
  have hne : wKeyMtls ≠ wKeyJwt := by intro h; cases h
  have hne' : wKeyJwt ≠ wKeyMtls := hne.symm
  dsimp only
  rw [hm, hj]
  simp [hne, hne', StrictCacheConfig.ofTotal, splitCacheTTL, initStrictCache,
    runStrict, strictStep, getReplica, putReplica, strictScopeGet,
    strictFlightGet, canStartFlight, mkDeliveries, assocGet, assocPut,
    assocDelete]

end SubstrateFormal.Authz.ExtProofs
