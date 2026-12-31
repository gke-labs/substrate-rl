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

import SubstrateFormal.Authz.AuthzModel

/-!
# Authorization proofs

Proof bodies backing `SubstrateFormal.Authz.AuthzSpec`. Reviewers inspect
`AuthzSpec.lean`; the Lean kernel and `lake check` verify this file.
-/

namespace SubstrateFormal.Authz.Proofs

open SubstrateFormal.Authz

/-! ## Helper lemmas -/

section GraphProofs

variable {Id : Type} [DecidableEq Id]

private theorem anyEdge_eq_true {edges : List (Id × Id)} {src : Id} {pred : Id → Bool} :
    anyEdge edges src pred = true ↔ ∃ dst, (src, dst) ∈ edges ∧ pred dst = true := by
  unfold anyEdge
  simp only [List.any_eq_true, Bool.and_eq_true, decide_eq_true_eq]
  constructor
  · rintro ⟨⟨s, d⟩, hmem, rfl, hp⟩
    exact ⟨d, hmem, hp⟩
  · rintro ⟨d, hmem, hp⟩
    exact ⟨(src, d), hmem, rfl, hp⟩

private theorem anyEdge_eq_false {edges : List (Id × Id)} {src : Id} {pred : Id → Bool}
    (h : ∀ dst, (src, dst) ∈ edges → pred dst = false) :
    anyEdge edges src pred = false := by
  cases he : anyEdge edges src pred with
  | false => rfl
  | true =>
      rcases anyEdge_eq_true.mp he with ⟨d, hmem, hp⟩
      rw [h d hmem] at hp
      cases hp

private theorem anyEdge_mono_edges {edges : List (Id × Id)} {s1 s2 : Id} {pred : Id → Bool}
    (hsub : ∀ d, (s1, d) ∈ edges → (s2, d) ∈ edges)
    (h : anyEdge edges s1 pred = true) :
    anyEdge edges s2 pred = true := by
  rcases anyEdge_eq_true.mp h with ⟨d, hmem, hp⟩
  exact anyEdge_eq_true.mpr ⟨d, hsub d hmem, hp⟩

private theorem anyEdge_congr_edges {edges : List (Id × Id)} {s1 s2 : Id} {pred : Id → Bool}
    (heq : ∀ d, (s1, d) ∈ edges ↔ (s2, d) ∈ edges) :
    anyEdge edges s1 pred = anyEdge edges s2 pred := by
  cases h1 : anyEdge edges s1 pred <;> cases h2 : anyEdge edges s2 pred
  · rfl
  · have := anyEdge_mono_edges (fun d hd => (heq d).mpr hd) h2
    rw [h1] at this; cases this
  · have := anyEdge_mono_edges (fun d hd => (heq d).mp hd) h1
    rw [h2] at this; cases this
  · rfl

private theorem hasGlobalDirect_user_eq_true {g : Graph Id} {u gid : Id} {r : GlobalRole} :
    hasGlobalDirect g (.user u) r gid = true ↔ (u, r, gid) ∈ g.globalRoles := by
  simp [hasGlobalDirect, List.any_eq_true]

private theorem hasGlobalDirect_user_false {g : Graph Id} {u gid : Id} {r : GlobalRole}
    (h : (u, r, gid) ∉ g.globalRoles) :
    hasGlobalDirect g (.user u) r gid = false := by
  cases hv : hasGlobalDirect g (.user u) r gid with
  | false => rfl
  | true => exact absurd (hasGlobalDirect_user_eq_true.mp hv) h

private theorem hasAtespaceDirect_user_eq_true {g : Graph Id} {u aid : Id} {r : AtespaceRole} :
    hasAtespaceDirect g (.user u) r aid = true ↔ (u, r, aid) ∈ g.atespaceRoles := by
  simp [hasAtespaceDirect, List.any_eq_true]

private theorem hasAtespaceDirect_user_false {g : Graph Id} {u aid : Id} {r : AtespaceRole}
    (h : (u, r, aid) ∉ g.atespaceRoles) :
    hasAtespaceDirect g (.user u) r aid = false := by
  cases hv : hasAtespaceDirect g (.user u) r aid with
  | false => rfl
  | true => exact absurd (hasAtespaceDirect_user_eq_true.mp hv) h

private theorem hasActorDirect_user_eq_true {g : Graph Id} {u aid : Id} {r : ActorDirectRel} :
    hasActorDirect g (.user u) r aid = true ↔ (u, r, aid) ∈ g.actorDirect := by
  simp [hasActorDirect, List.any_eq_true]

private theorem hasActorDirect_user_false {g : Graph Id} {u aid : Id} {r : ActorDirectRel}
    (h : (u, r, aid) ∉ g.actorDirect) :
    hasActorDirect g (.user u) r aid = false := by
  cases hv : hasActorDirect g (.user u) r aid with
  | false => rfl
  | true => exact absurd (hasActorDirect_user_eq_true.mp hv) h

private theorem hasActorDirect_false_of_none {g : Graph Id} {p : Principal Id}
    {r : ActorDirectRel} {aid : Id} (h : NoActorDirectOn g aid) :
    hasActorDirect g p r aid = false := by
  cases p with
  | user u => exact hasActorDirect_user_false (h u r)
  | node _ => rfl

private theorem isActorHostNode_user (g : Graph Id) (u aid : Id) :
    isActorHostNode g (.user u) aid = false := by
  unfold isActorHostNode
  exact anyEdge_eq_false (fun _ _ => rfl)

/-! ## Role hierarchy monotonicity -/

theorem atespace_owner_implies_editor (g : Graph Id) (p : Principal Id) (aid : Id)
    (h : isAtespaceOwner g p aid = true) :
    isAtespaceEditor g p aid = true := by
  simp [isAtespaceEditor, h]

theorem atespace_editor_implies_viewer (g : Graph Id) (p : Principal Id) (aid : Id)
    (h : isAtespaceEditor g p aid = true) :
    isAtespaceViewer g p aid = true := by
  simp [isAtespaceViewer, h]

theorem atespace_owner_implies_viewer (g : Graph Id) (p : Principal Id) (aid : Id)
    (h : isAtespaceOwner g p aid = true) :
    isAtespaceViewer g p aid = true :=
  atespace_editor_implies_viewer g p aid (atespace_owner_implies_editor g p aid h)

theorem global_owner_implies_global_viewer (g : Graph Id) (p : Principal Id) (gid : Id)
    (h : isGlobalOwner g p gid = true) :
    isGlobalViewer g p gid = true := by
  simp [isGlobalViewer, h]

theorem global_owner_implies_atespace_owner (g : Graph Id) (p : Principal Id) (aid gid : Id)
    (hparent : (aid, gid) ∈ g.atespaceParentGlobal)
    (h : isGlobalOwner g p gid = true) :
    isAtespaceOwner g p aid = true := by
  unfold isAtespaceOwner
  have he : anyEdge g.atespaceParentGlobal aid (isGlobalOwner g p) = true :=
    anyEdge_eq_true.mpr ⟨gid, hparent, h⟩
  simp [he]

theorem global_viewer_implies_atespace_viewer (g : Graph Id) (p : Principal Id) (aid gid : Id)
    (hparent : (aid, gid) ∈ g.atespaceParentGlobal)
    (h : isGlobalViewer g p gid = true) :
    isAtespaceViewer g p aid = true := by
  unfold isAtespaceViewer
  have he : anyEdge g.atespaceParentGlobal aid (isGlobalViewer g p) = true :=
    anyEdge_eq_true.mpr ⟨gid, hparent, h⟩
  simp [he]

theorem atespace_eval_monotone (g : Graph Id) (p1 p2 : Principal Id) (aid : Id) (rel : AtespaceRel)
    (ho : isAtespaceOwner g p1 aid = true → isAtespaceOwner g p2 aid = true)
    (he : isAtespaceEditor g p1 aid = true → isAtespaceEditor g p2 aid = true)
    (hv : isAtespaceViewer g p1 aid = true → isAtespaceViewer g p2 aid = true)
    (h : evalAtespace g p1 aid rel = true) :
    evalAtespace g p2 aid rel = true := by
  cases rel <;> simp only [evalAtespace] at h ⊢
  all_goals first | exact ho h | exact he h | exact hv h

/-! ## Cross-atespace isolation -/

private theorem no_global_roles_false {g : Graph Id} {u : Id}
    (hng : ∀ r gid, (u, r, gid) ∉ g.globalRoles) (gid : Id) :
    isGlobalOwner g (.user u) gid = false
      ∧ isGlobalViewer g (.user u) gid = false
      ∧ isGlobalController g (.user u) gid = false
      ∧ isGlobalEgressGateway g (.user u) gid = false
      ∧ isGlobalIngressRouter g (.user u) gid = false
      ∧ isGlobalApiServerSidecar g (.user u) gid = false := by
  simp [isGlobalOwner, isGlobalViewer, isGlobalController, isGlobalEgressGateway,
    isGlobalIngressRouter, isGlobalApiServerSidecar,
    hasGlobalDirect_user_false (hng .owner gid),
    hasGlobalDirect_user_false (hng .viewer gid),
    hasGlobalDirect_user_false (hng .controller gid),
    hasGlobalDirect_user_false (hng .egressGateway gid),
    hasGlobalDirect_user_false (hng .ingressRouter gid),
    hasGlobalDirect_user_false (hng .apiServerSidecar gid)]

private theorem no_atespace_roles_false {g : Graph Id} {u a2 : Id}
    (hng : ∀ r gid, (u, r, gid) ∉ g.globalRoles)
    (hna : ∀ r, (u, r, a2) ∉ g.atespaceRoles) :
    isAtespaceOwner g (.user u) a2 = false
      ∧ isAtespaceEditor g (.user u) a2 = false
      ∧ isAtespaceViewer g (.user u) a2 = false
      ∧ isAtespaceEgressGateway g (.user u) a2 = false
      ∧ isAtespaceIngressRouter g (.user u) a2 = false
      ∧ isAtespaceApiServerSidecar g (.user u) a2 = false := by
  have ho : isAtespaceOwner g (.user u) a2 = false := by
    simp [isAtespaceOwner, hasAtespaceDirect_user_false (hna .owner),
      anyEdge_eq_false (fun gid _ => (no_global_roles_false hng gid).1)]
  have he : isAtespaceEditor g (.user u) a2 = false := by
    simp [isAtespaceEditor, hasAtespaceDirect_user_false (hna .editor), ho]
  have hv : isAtespaceViewer g (.user u) a2 = false := by
    simp [isAtespaceViewer, hasAtespaceDirect_user_false (hna .viewer), he,
      anyEdge_eq_false (fun gid _ => (no_global_roles_false hng gid).2.1)]
  have heg : isAtespaceEgressGateway g (.user u) a2 = false :=
    anyEdge_eq_false (fun gid _ => (no_global_roles_false hng gid).2.2.2.1)
  have hir : isAtespaceIngressRouter g (.user u) a2 = false :=
    anyEdge_eq_false (fun gid _ => (no_global_roles_false hng gid).2.2.2.2.1)
  have hsc : isAtespaceApiServerSidecar g (.user u) a2 = false :=
    anyEdge_eq_false (fun gid _ => (no_global_roles_false hng gid).2.2.2.2.2)
  exact ⟨ho, he, hv, heg, hir, hsc⟩

theorem cross_atespace_isolation (g : Graph Id) (u a1 a2 : Id) (target : CheckTarget Id)
    (hne : a1 ≠ a2)
    (hng : ∀ r gid, (u, r, gid) ∉ g.globalRoles)
    (honly : ∀ r s, (u, r, s) ∈ g.atespaceRoles → s = a1)
    (hnd : ∀ r aid, (u, r, aid) ∉ g.actorDirect)
    (hin : InAtespace g a2 target) :
    eval g (.user u) target = false := by
  have hna : ∀ r, (u, r, a2) ∉ g.atespaceRoles := fun r hm => hne (honly r a2 hm).symm
  rcases no_atespace_roles_false hng hna with ⟨ho, he, hv, heg, hir, hsc⟩
  cases target with
  | worker _ _ | global _ _ | csiDriver _ _ | externalVolumeClass _ _ => cases hin
  | atespace id r =>
      subst hin
      cases r <;> simp [eval, evalAtespace, ho, he, hv]
  | actorTemplate id r =>
      cases r <;> simp only [eval, evalActorTemplate] <;>
        exact anyEdge_eq_false (fun s hs => by rw [hin s hs]; first | exact hv | exact he)
  | tag id r =>
      cases r <;> simp only [eval, evalTag] <;>
        exact anyEdge_eq_false (fun s hs => by rw [hin s hs]; first | exact hv | exact he)
  | externalVolume id r =>
      cases r
      exact anyEdge_eq_false (fun s hs => by rw [hin s hs]; exact hv)
  | actor id r =>
      have eV : anyEdge g.actorParentAtespace id (isAtespaceViewer g (.user u)) = false :=
        anyEdge_eq_false (fun s hs => by rw [hin s hs]; exact hv)
      have eE : anyEdge g.actorParentAtespace id (isAtespaceEditor g (.user u)) = false :=
        anyEdge_eq_false (fun s hs => by rw [hin s hs]; exact he)
      have eEG : anyEdge g.actorParentAtespace id (isAtespaceEgressGateway g (.user u)) = false :=
        anyEdge_eq_false (fun s hs => by rw [hin s hs]; exact heg)
      have eIR : anyEdge g.actorParentAtespace id (isAtespaceIngressRouter g (.user u)) = false :=
        anyEdge_eq_false (fun s hs => by rw [hin s hs]; exact hir)
      have eSC : anyEdge g.actorParentAtespace id (isAtespaceApiServerSidecar g (.user u)) = false :=
        anyEdge_eq_false (fun s hs => by rw [hin s hs]; exact hsc)
      cases r <;> simp [eval, evalActor, eV, eE, eEG, eIR, eSC, isActorHostNode_user,
        hasActorDirect_user_false (hnd .canResume id),
        hasActorDirect_user_false (hnd .canSuspend id),
        hasActorDirect_user_false (hnd .canRevert id)]

theorem no_global_role_denies_global_scoped (g : Graph Id) (u : Id) (target : CheckTarget Id)
    (hng : ∀ r gid, (u, r, gid) ∉ g.globalRoles)
    (hgs : IsGlobalScoped target) :
    eval g (.user u) target = false := by
  cases target with
  | atespace _ _ | actorTemplate _ _ | tag _ _ | externalVolume _ _ | actor _ _ => cases hgs
  | global gid r =>
      rcases no_global_roles_false hng gid with ⟨ho, hv, hc, heg, hir, _⟩
      cases r <;> simp [eval, evalGlobal, ho, hv, hc, heg, hir]
  | worker wid r =>
      have eO : anyEdge g.workerParentGlobal wid (isGlobalOwner g (.user u)) = false :=
        anyEdge_eq_false (fun gid _ => (no_global_roles_false hng gid).1)
      have eV : anyEdge g.workerParentGlobal wid (isGlobalViewer g (.user u)) = false :=
        anyEdge_eq_false (fun gid _ => (no_global_roles_false hng gid).2.1)
      have eC : anyEdge g.workerParentGlobal wid (isGlobalController g (.user u)) = false :=
        anyEdge_eq_false (fun gid _ => (no_global_roles_false hng gid).2.2.1)
      cases r <;> simp [eval, evalWorker, eO, eV, eC]
  | csiDriver cid r =>
      have eO : anyEdge g.csiDriverParentGlobal cid (isGlobalOwner g (.user u)) = false :=
        anyEdge_eq_false (fun gid _ => (no_global_roles_false hng gid).1)
      have eV : anyEdge g.csiDriverParentGlobal cid (isGlobalViewer g (.user u)) = false :=
        anyEdge_eq_false (fun gid _ => (no_global_roles_false hng gid).2.1)
      cases r <;> simp [eval, evalCsiDriver, eO, eV]
  | externalVolumeClass cid r =>
      have eO : anyEdge g.extVolClassParentGlobal cid (isGlobalOwner g (.user u)) = false :=
        anyEdge_eq_false (fun gid _ => (no_global_roles_false hng gid).1)
      have eV : anyEdge g.extVolClassParentGlobal cid (isGlobalViewer g (.user u)) = false :=
        anyEdge_eq_false (fun gid _ => (no_global_roles_false hng gid).2.1)
      cases r <;> simp [eval, evalExternalVolumeClass, eO, eV]

/-! ## Credential minting -/

private theorem actor_egress_gateway_iff (g : Graph Id) (p : Principal Id) (aid : Id) :
    anyEdge g.actorParentAtespace aid (isAtespaceEgressGateway g p) = true ↔
      ∃ u space gid, p = .user u
        ∧ (aid, space) ∈ g.actorParentAtespace
        ∧ (space, gid) ∈ g.atespaceParentGlobal
        ∧ (u, .egressGateway, gid) ∈ g.globalRoles := by
  constructor
  · intro h
    rcases anyEdge_eq_true.mp h with ⟨space, h1, h2⟩
    rcases anyEdge_eq_true.mp h2 with ⟨gid, h3, h4⟩
    cases p with
    | node _ => simp [isGlobalEgressGateway, hasGlobalDirect] at h4
    | user u =>
        exact ⟨u, space, gid, rfl, h1, h3, hasGlobalDirect_user_eq_true.mp h4⟩
  · rintro ⟨u, space, gid, rfl, h1, h3, h4⟩
    exact anyEdge_eq_true.mpr ⟨space, h1,
      anyEdge_eq_true.mpr ⟨gid, h3, hasGlobalDirect_user_eq_true.mpr h4⟩⟩

theorem can_mint_actor_jwt_iff (g : Graph Id) (p : Principal Id) (aid : Id) :
    evalActor g p aid .canMintActorJwt = true ↔
      ∃ u space gid, p = .user u
        ∧ (aid, space) ∈ g.actorParentAtespace
        ∧ (space, gid) ∈ g.atespaceParentGlobal
        ∧ (u, .egressGateway, gid) ∈ g.globalRoles :=
  actor_egress_gateway_iff g p aid

theorem can_mint_actor_certificate_iff (g : Graph Id) (p : Principal Id) (aid : Id) :
    evalActor g p aid .canMintActorCertificate = true ↔
      ∃ u space gid, p = .user u
        ∧ (aid, space) ∈ g.actorParentAtespace
        ∧ (space, gid) ∈ g.atespaceParentGlobal
        ∧ (u, .egressGateway, gid) ∈ g.globalRoles :=
  actor_egress_gateway_iff g p aid

theorem without_egress_gateway_cannot_mint_actor_identity
    (g : Graph Id) (u aid : Id)
    (hno : ∀ gid, (u, .egressGateway, gid) ∉ g.globalRoles) :
    evalActor g (.user u) aid .canMintActorJwt = false
      ∧ evalActor g (.user u) aid .canMintActorCertificate = false := by
  have hj : evalActor g (.user u) aid .canMintActorJwt = false := by
    cases hv : evalActor g (.user u) aid .canMintActorJwt with
    | false => rfl
    | true =>
        rcases (can_mint_actor_jwt_iff g (.user u) aid).mp hv with ⟨u', _, gid, heq, _, _, hm⟩
        cases heq
        exact absurd hm (hno gid)
  exact ⟨hj, hj⟩

theorem can_mint_worker_actor_credential_iff (g : Graph Id) (p : Principal Id) (aid : Id) :
    evalActor g p aid .canMintWorkerActorCredential = true ↔
      ∃ n w, p = .node n
        ∧ (aid, w) ∈ g.actorScheduledWorker
        ∧ (w, n) ∈ g.workerHostNode := by
  simp only [evalActor, isActorHostNode]
  constructor
  · intro h
    rcases anyEdge_eq_true.mp h with ⟨w, hw, hn⟩
    cases p with
    | user _ => simp [isWorkerHostNode] at hn
    | node n =>
        simp only [isWorkerHostNode, List.any_eq_true, decide_eq_true_eq] at hn
        rcases hn with ⟨e, hmem, rfl⟩
        exact ⟨n, w, rfl, hw, hmem⟩
  · rintro ⟨n, w, rfl, hw, hmem⟩
    refine anyEdge_eq_true.mpr ⟨w, hw, ?_⟩
    simp only [isWorkerHostNode, List.any_eq_true, decide_eq_true_eq]
    exact ⟨(w, n), hmem, rfl⟩

theorem user_cannot_mint_worker_actor_credential (g : Graph Id) (u aid : Id) :
    evalActor g (.user u) aid .canMintWorkerActorCredential = false :=
  isActorHostNode_user g u aid

theorem non_hosting_node_cannot_mint_worker_actor_credential (g : Graph Id) (n aid : Id)
    (hno : ∀ w, (aid, w) ∈ g.actorScheduledWorker → (w, n) ∉ g.workerHostNode) :
    evalActor g (.node n) aid .canMintWorkerActorCredential = false := by
  cases hv : evalActor g (.node n) aid .canMintWorkerActorCredential with
  | false => rfl
  | true =>
      rcases (can_mint_worker_actor_credential_iff g (.node n) aid).mp hv with ⟨n', w, heq, hw, hn⟩
      cases heq
      exact absurd hn (hno w hw)

theorem node_only_mints_worker_actor_credential (g : Graph Id) (n : Id) (target : CheckTarget Id)
    (h : eval g (.node n) target = true) :
    target.perm = .actor .canMintWorkerActorCredential := by
  have hgo : ∀ gid, isGlobalOwner g (.node n) gid = false := fun _ => rfl
  have hgv : ∀ gid, isGlobalViewer g (.node n) gid = false := fun _ => rfl
  have hgc : ∀ gid, isGlobalController g (.node n) gid = false := fun _ => rfl
  have hgeg : ∀ gid, isGlobalEgressGateway g (.node n) gid = false := fun _ => rfl
  have hgir : ∀ gid, isGlobalIngressRouter g (.node n) gid = false := fun _ => rfl
  have hgsc : ∀ gid, isGlobalApiServerSidecar g (.node n) gid = false := fun _ => rfl
  have hao : ∀ s, isAtespaceOwner g (.node n) s = false := fun s => by
    simp [isAtespaceOwner, hasAtespaceDirect, anyEdge_eq_false (fun gid _ => hgo gid)]
  have hae : ∀ s, isAtespaceEditor g (.node n) s = false := fun s => by
    simp [isAtespaceEditor, hasAtespaceDirect, hao s]
  have hav : ∀ s, isAtespaceViewer g (.node n) s = false := fun s => by
    simp [isAtespaceViewer, hasAtespaceDirect, hae s, anyEdge_eq_false (fun gid _ => hgv gid)]
  have haeg : ∀ s, isAtespaceEgressGateway g (.node n) s = false := fun _ =>
    anyEdge_eq_false (fun gid _ => hgeg gid)
  have hair : ∀ s, isAtespaceIngressRouter g (.node n) s = false := fun _ =>
    anyEdge_eq_false (fun gid _ => hgir gid)
  have hasc : ∀ s, isAtespaceApiServerSidecar g (.node n) s = false := fun _ =>
    anyEdge_eq_false (fun gid _ => hgsc gid)
  cases target with
  | global gid r =>
      cases r <;> simp [eval, evalGlobal, hgo, hgv, hgc, hgeg, hgir] at h
  | worker wid r =>
      cases r <;> simp [eval, evalWorker,
        anyEdge_eq_false (fun gid _ => hgo gid),
        anyEdge_eq_false (fun gid _ => hgv gid),
        anyEdge_eq_false (fun gid _ => hgc gid)] at h
  | csiDriver cid r =>
      cases r <;> simp [eval, evalCsiDriver,
        anyEdge_eq_false (fun gid _ => hgo gid),
        anyEdge_eq_false (fun gid _ => hgv gid)] at h
  | externalVolumeClass cid r =>
      cases r <;> simp [eval, evalExternalVolumeClass,
        anyEdge_eq_false (fun gid _ => hgo gid),
        anyEdge_eq_false (fun gid _ => hgv gid)] at h
  | atespace s r =>
      cases r <;> simp [eval, evalAtespace, hao, hae, hav] at h
  | actorTemplate tid r =>
      cases r <;> simp [eval, evalActorTemplate,
        anyEdge_eq_false (fun s _ => hav s),
        anyEdge_eq_false (fun s _ => hae s)] at h
  | tag tid r =>
      cases r <;> simp [eval, evalTag,
        anyEdge_eq_false (fun s _ => hav s),
        anyEdge_eq_false (fun s _ => hae s)] at h
  | externalVolume vid r =>
      cases r; simp [eval, evalExternalVolume, anyEdge_eq_false (fun s _ => hav s)] at h
  | actor aid r =>
      cases r
      case canMintWorkerActorCredential => rfl
      all_goals
        simp [eval, evalActor, hasActorDirect,
          anyEdge_eq_false (fun s _ => hav s),
          anyEdge_eq_false (fun s _ => hae s),
          anyEdge_eq_false (fun s _ => haeg s),
          anyEdge_eq_false (fun s _ => hair s),
          anyEdge_eq_false (fun s _ => hasc s)] at h

/-! ## System component least-privilege bounds -/

private theorem only_role_not_other {g : Graph Id} {u : Id} {role r : GlobalRole}
    (honly : OnlyGlobalRole g u role) (hne : r ≠ role) (gid : Id) :
    hasGlobalDirect g (.user u) r gid = false :=
  hasGlobalDirect_user_false (fun hm => hne (honly.1 r gid hm))

private theorem only_system_role_no_tier {g : Graph Id} {u : Id} {role : GlobalRole}
    (honly : OnlyGlobalRole g u role) (hno : GlobalRole.owner ≠ role) (hnv : GlobalRole.viewer ≠ role) :
    (∀ gid, isGlobalOwner g (.user u) gid = false)
      ∧ (∀ gid, isGlobalViewer g (.user u) gid = false)
      ∧ (∀ s, isAtespaceOwner g (.user u) s = false)
      ∧ (∀ s, isAtespaceEditor g (.user u) s = false)
      ∧ (∀ s, isAtespaceViewer g (.user u) s = false) := by
  have hgo : ∀ gid, isGlobalOwner g (.user u) gid = false := fun gid =>
    only_role_not_other honly hno gid
  have hgv : ∀ gid, isGlobalViewer g (.user u) gid = false := fun gid => by
    simp [isGlobalViewer, only_role_not_other honly hnv gid, hgo gid]
  have hao : ∀ s, isAtespaceOwner g (.user u) s = false := fun s => by
    simp [isAtespaceOwner, hasAtespaceDirect_user_false (honly.2.1 .owner s),
      anyEdge_eq_false (fun gid _ => hgo gid)]
  have hae : ∀ s, isAtespaceEditor g (.user u) s = false := fun s => by
    simp [isAtespaceEditor, hasAtespaceDirect_user_false (honly.2.1 .editor s), hao s]
  have hav : ∀ s, isAtespaceViewer g (.user u) s = false := fun s => by
    simp [isAtespaceViewer, hasAtespaceDirect_user_false (honly.2.1 .viewer s), hae s,
      anyEdge_eq_false (fun gid _ => hgv gid)]
  exact ⟨hgo, hgv, hao, hae, hav⟩

theorem api_server_sidecar_least_privilege (g : Graph Id) (u : Id) (target : CheckTarget Id)
    (honly : OnlyGlobalRole g u .apiServerSidecar)
    (h : eval g (.user u) target = true) :
    target.perm = .actor .canGet := by
  rcases only_system_role_no_tier honly (by decide) (by decide) with ⟨hgo, hgv, hao, hae, hav⟩
  have hgc : ∀ gid, isGlobalController g (.user u) gid = false :=
    only_role_not_other honly (by decide)
  have hgeg : ∀ gid, isGlobalEgressGateway g (.user u) gid = false :=
    only_role_not_other honly (by decide)
  have hgir : ∀ gid, isGlobalIngressRouter g (.user u) gid = false :=
    only_role_not_other honly (by decide)
  have haeg : ∀ s, isAtespaceEgressGateway g (.user u) s = false := fun _ =>
    anyEdge_eq_false (fun gid _ => hgeg gid)
  have hair : ∀ s, isAtespaceIngressRouter g (.user u) s = false := fun _ =>
    anyEdge_eq_false (fun gid _ => hgir gid)
  cases target with
  | global gid r =>
      cases r <;> simp [eval, evalGlobal, hgo, hgv, hgc, hgeg, hgir] at h
  | worker wid r =>
      cases r <;> simp [eval, evalWorker,
        anyEdge_eq_false (fun gid _ => hgo gid),
        anyEdge_eq_false (fun gid _ => hgv gid),
        anyEdge_eq_false (fun gid _ => hgc gid)] at h
  | csiDriver cid r =>
      cases r <;> simp [eval, evalCsiDriver,
        anyEdge_eq_false (fun gid _ => hgo gid),
        anyEdge_eq_false (fun gid _ => hgv gid)] at h
  | externalVolumeClass cid r =>
      cases r <;> simp [eval, evalExternalVolumeClass,
        anyEdge_eq_false (fun gid _ => hgo gid),
        anyEdge_eq_false (fun gid _ => hgv gid)] at h
  | atespace s r =>
      cases r <;> simp [eval, evalAtespace, hao, hae, hav] at h
  | actorTemplate tid r =>
      cases r <;> simp [eval, evalActorTemplate,
        anyEdge_eq_false (fun s _ => hav s),
        anyEdge_eq_false (fun s _ => hae s)] at h
  | tag tid r =>
      cases r <;> simp [eval, evalTag,
        anyEdge_eq_false (fun s _ => hav s),
        anyEdge_eq_false (fun s _ => hae s)] at h
  | externalVolume vid r =>
      cases r; simp [eval, evalExternalVolume, anyEdge_eq_false (fun s _ => hav s)] at h
  | actor aid r =>
      cases r
      case canGet => rfl
      all_goals
        simp [eval, evalActor, isActorHostNode_user,
          hasActorDirect_user_false (honly.2.2 .canResume aid),
          hasActorDirect_user_false (honly.2.2 .canSuspend aid),
          hasActorDirect_user_false (honly.2.2 .canRevert aid),
          anyEdge_eq_false (fun s _ => hav s),
          anyEdge_eq_false (fun s _ => hae s),
          anyEdge_eq_false (fun s _ => haeg s),
          anyEdge_eq_false (fun s _ => hair s)] at h

theorem ingress_router_least_privilege (g : Graph Id) (u : Id) (target : CheckTarget Id)
    (honly : OnlyGlobalRole g u .ingressRouter)
    (h : eval g (.user u) target = true) :
    target.perm = .global .canListActors ∨ target.perm = .actor .canResume := by
  rcases only_system_role_no_tier honly (by decide) (by decide) with ⟨hgo, hgv, hao, hae, hav⟩
  have hgc : ∀ gid, isGlobalController g (.user u) gid = false :=
    only_role_not_other honly (by decide)
  have hgeg : ∀ gid, isGlobalEgressGateway g (.user u) gid = false :=
    only_role_not_other honly (by decide)
  have hgsc : ∀ gid, isGlobalApiServerSidecar g (.user u) gid = false :=
    only_role_not_other honly (by decide)
  have haeg : ∀ s, isAtespaceEgressGateway g (.user u) s = false := fun _ =>
    anyEdge_eq_false (fun gid _ => hgeg gid)
  have hasc : ∀ s, isAtespaceApiServerSidecar g (.user u) s = false := fun _ =>
    anyEdge_eq_false (fun gid _ => hgsc gid)
  cases target with
  | global gid r =>
      cases r
      case canListActors => exact Or.inl rfl
      all_goals simp [eval, evalGlobal, hgo, hgv, hgc] at h
  | worker wid r =>
      cases r <;> simp [eval, evalWorker,
        anyEdge_eq_false (fun gid _ => hgo gid),
        anyEdge_eq_false (fun gid _ => hgv gid),
        anyEdge_eq_false (fun gid _ => hgc gid)] at h
  | csiDriver cid r =>
      cases r <;> simp [eval, evalCsiDriver,
        anyEdge_eq_false (fun gid _ => hgo gid),
        anyEdge_eq_false (fun gid _ => hgv gid)] at h
  | externalVolumeClass cid r =>
      cases r <;> simp [eval, evalExternalVolumeClass,
        anyEdge_eq_false (fun gid _ => hgo gid),
        anyEdge_eq_false (fun gid _ => hgv gid)] at h
  | atespace s r =>
      cases r <;> simp [eval, evalAtespace, hao, hae, hav] at h
  | actorTemplate tid r =>
      cases r <;> simp [eval, evalActorTemplate,
        anyEdge_eq_false (fun s _ => hav s),
        anyEdge_eq_false (fun s _ => hae s)] at h
  | tag tid r =>
      cases r <;> simp [eval, evalTag,
        anyEdge_eq_false (fun s _ => hav s),
        anyEdge_eq_false (fun s _ => hae s)] at h
  | externalVolume vid r =>
      cases r; simp [eval, evalExternalVolume, anyEdge_eq_false (fun s _ => hav s)] at h
  | actor aid r =>
      cases r
      case canResume => exact Or.inr rfl
      all_goals
        simp [eval, evalActor, isActorHostNode_user,
          hasActorDirect_user_false (honly.2.2 .canSuspend aid),
          hasActorDirect_user_false (honly.2.2 .canRevert aid),
          anyEdge_eq_false (fun s _ => hav s),
          anyEdge_eq_false (fun s _ => hae s),
          anyEdge_eq_false (fun s _ => haeg s),
          anyEdge_eq_false (fun s _ => hasc s)] at h

theorem controller_least_privilege (g : Graph Id) (u : Id) (target : CheckTarget Id)
    (honly : OnlyGlobalRole g u .controller)
    (h : eval g (.user u) target = true) :
    target.perm ∈
      ([ .global .canCreateWorker, .global .canListWorkers
       , .worker .canGet, .worker .canUpdate, .worker .canDelete, .worker .canDrain ] :
        List Permission) := by
  rcases only_system_role_no_tier honly (by decide) (by decide) with ⟨hgo, hgv, hao, hae, hav⟩
  have hgeg : ∀ gid, isGlobalEgressGateway g (.user u) gid = false :=
    only_role_not_other honly (by decide)
  have hgir : ∀ gid, isGlobalIngressRouter g (.user u) gid = false :=
    only_role_not_other honly (by decide)
  have hgsc : ∀ gid, isGlobalApiServerSidecar g (.user u) gid = false :=
    only_role_not_other honly (by decide)
  have haeg : ∀ s, isAtespaceEgressGateway g (.user u) s = false := fun _ =>
    anyEdge_eq_false (fun gid _ => hgeg gid)
  have hair : ∀ s, isAtespaceIngressRouter g (.user u) s = false := fun _ =>
    anyEdge_eq_false (fun gid _ => hgir gid)
  have hasc : ∀ s, isAtespaceApiServerSidecar g (.user u) s = false := fun _ =>
    anyEdge_eq_false (fun gid _ => hgsc gid)
  cases target with
  | global gid r =>
      cases r
      case canCreateWorker => simp [CheckTarget.perm]
      case canListWorkers => simp [CheckTarget.perm]
      all_goals simp [eval, evalGlobal, hgo, hgv, hgeg, hgir] at h
  | worker wid r =>
      cases r
      case canListActorAssignments =>
        simp [eval, evalWorker, anyEdge_eq_false (fun gid _ => hgv gid)] at h
      all_goals simp [CheckTarget.perm]
  | csiDriver cid r =>
      cases r <;> simp [eval, evalCsiDriver,
        anyEdge_eq_false (fun gid _ => hgo gid),
        anyEdge_eq_false (fun gid _ => hgv gid)] at h
  | externalVolumeClass cid r =>
      cases r <;> simp [eval, evalExternalVolumeClass,
        anyEdge_eq_false (fun gid _ => hgo gid),
        anyEdge_eq_false (fun gid _ => hgv gid)] at h
  | atespace s r =>
      cases r <;> simp [eval, evalAtespace, hao, hae, hav] at h
  | actorTemplate tid r =>
      cases r <;> simp [eval, evalActorTemplate,
        anyEdge_eq_false (fun s _ => hav s),
        anyEdge_eq_false (fun s _ => hae s)] at h
  | tag tid r =>
      cases r <;> simp [eval, evalTag,
        anyEdge_eq_false (fun s _ => hav s),
        anyEdge_eq_false (fun s _ => hae s)] at h
  | externalVolume vid r =>
      cases r; simp [eval, evalExternalVolume, anyEdge_eq_false (fun s _ => hav s)] at h
  | actor aid r =>
      cases r <;> simp [eval, evalActor, isActorHostNode_user,
        hasActorDirect_user_false (honly.2.2 .canResume aid),
        hasActorDirect_user_false (honly.2.2 .canSuspend aid),
        hasActorDirect_user_false (honly.2.2 .canRevert aid),
        anyEdge_eq_false (fun s _ => hav s),
        anyEdge_eq_false (fun s _ => hae s),
        anyEdge_eq_false (fun s _ => haeg s),
        anyEdge_eq_false (fun s _ => hair s),
        anyEdge_eq_false (fun s _ => hasc s)] at h

theorem egress_gateway_least_privilege (g : Graph Id) (u : Id) (target : CheckTarget Id)
    (honly : OnlyGlobalRole g u .egressGateway)
    (h : eval g (.user u) target = true) :
    target.perm ∈
      ([ .global .canListActors, .actor .canGet, .actor .canGetEgressPolicy
       , .actor .canMintActorJwt, .actor .canMintActorCertificate ] : List Permission) := by
  rcases only_system_role_no_tier honly (by decide) (by decide) with ⟨hgo, hgv, hao, hae, hav⟩
  have hgc : ∀ gid, isGlobalController g (.user u) gid = false :=
    only_role_not_other honly (by decide)
  have hgir : ∀ gid, isGlobalIngressRouter g (.user u) gid = false :=
    only_role_not_other honly (by decide)
  have hair : ∀ s, isAtespaceIngressRouter g (.user u) s = false := fun _ =>
    anyEdge_eq_false (fun gid _ => hgir gid)
  cases target with
  | global gid r =>
      cases r
      case canListActors => simp [CheckTarget.perm]
      all_goals simp [eval, evalGlobal, hgo, hgv, hgc] at h
  | worker wid r =>
      cases r <;> simp [eval, evalWorker,
        anyEdge_eq_false (fun gid _ => hgo gid),
        anyEdge_eq_false (fun gid _ => hgv gid),
        anyEdge_eq_false (fun gid _ => hgc gid)] at h
  | csiDriver cid r =>
      cases r <;> simp [eval, evalCsiDriver,
        anyEdge_eq_false (fun gid _ => hgo gid),
        anyEdge_eq_false (fun gid _ => hgv gid)] at h
  | externalVolumeClass cid r =>
      cases r <;> simp [eval, evalExternalVolumeClass,
        anyEdge_eq_false (fun gid _ => hgo gid),
        anyEdge_eq_false (fun gid _ => hgv gid)] at h
  | atespace s r =>
      cases r <;> simp [eval, evalAtespace, hao, hae, hav] at h
  | actorTemplate tid r =>
      cases r <;> simp [eval, evalActorTemplate,
        anyEdge_eq_false (fun s _ => hav s),
        anyEdge_eq_false (fun s _ => hae s)] at h
  | tag tid r =>
      cases r <;> simp [eval, evalTag,
        anyEdge_eq_false (fun s _ => hav s),
        anyEdge_eq_false (fun s _ => hae s)] at h
  | externalVolume vid r =>
      cases r; simp [eval, evalExternalVolume, anyEdge_eq_false (fun s _ => hav s)] at h
  | actor aid r =>
      cases r
      case canGet | canGetEgressPolicy | canMintActorJwt | canMintActorCertificate =>
        simp [CheckTarget.perm]
      all_goals
        simp [eval, evalActor, isActorHostNode_user,
          hasActorDirect_user_false (honly.2.2 .canResume aid),
          hasActorDirect_user_false (honly.2.2 .canSuspend aid),
          hasActorDirect_user_false (honly.2.2 .canRevert aid),
          anyEdge_eq_false (fun s _ => hae s),
          anyEdge_eq_false (fun s _ => hair s)] at h

theorem jwt_gets_no_system_grants (g : Graph Id) (root uid : Id)
    (bootstrapOwners : List Id) (systemPrincipals : List (Id × GlobalRole)) :
    withContextualGrants g root bootstrapOwners systemPrincipals .jwt uid =
      withContextualGrants g root bootstrapOwners [] .jwt uid := rfl

/-! ## Scope-cache soundness -/

theorem scope_only_independent_of_actor_edges (g1 g2 : Graph Id) (p : Principal Id)
    (target : CheckTarget Id)
    (hsame : SameScopeGraph g1 g2)
    (hcls : scopeClass target.perm = .scopeOnly) :
    eval g1 p target = eval g2 p target := by
  rcases hsame with ⟨hgr, har, hwp, hcp, hep, hap, htp, htgp, hvp, hacp⟩
  have hgd : ∀ r gid, hasGlobalDirect g1 p r gid = hasGlobalDirect g2 p r gid := by
    intro r gid; cases p <;> simp [hasGlobalDirect, hgr]
  have had : ∀ r s, hasAtespaceDirect g1 p r s = hasAtespaceDirect g2 p r s := by
    intro r s; cases p <;> simp [hasAtespaceDirect, har]
  have hgo : isGlobalOwner g1 p = isGlobalOwner g2 p := by
    funext gid; simp [isGlobalOwner, hgd]
  have hgv : isGlobalViewer g1 p = isGlobalViewer g2 p := by
    funext gid; simp [isGlobalViewer, hgd, hgo]
  have hgc : isGlobalController g1 p = isGlobalController g2 p := by
    funext gid; simp [isGlobalController, hgd]
  have hgeg : isGlobalEgressGateway g1 p = isGlobalEgressGateway g2 p := by
    funext gid; simp [isGlobalEgressGateway, hgd]
  have hgir : isGlobalIngressRouter g1 p = isGlobalIngressRouter g2 p := by
    funext gid; simp [isGlobalIngressRouter, hgd]
  have hgsc : isGlobalApiServerSidecar g1 p = isGlobalApiServerSidecar g2 p := by
    funext gid; simp [isGlobalApiServerSidecar, hgd]
  have hao : isAtespaceOwner g1 p = isAtespaceOwner g2 p := by
    funext s; simp [isAtespaceOwner, had, hap, hgo]
  have hae : isAtespaceEditor g1 p = isAtespaceEditor g2 p := by
    funext s; simp [isAtespaceEditor, had, hao]
  have hav : isAtespaceViewer g1 p = isAtespaceViewer g2 p := by
    funext s; simp [isAtespaceViewer, had, hae, hap, hgv]
  have haeg : isAtespaceEgressGateway g1 p = isAtespaceEgressGateway g2 p := by
    funext s; simp [isAtespaceEgressGateway, hap, hgeg]
  have hasc : isAtespaceApiServerSidecar g1 p = isAtespaceApiServerSidecar g2 p := by
    funext s; simp [isAtespaceApiServerSidecar, hap, hgsc]
  cases target with
  | worker id r => cases r <;> simp [eval, evalWorker, hwp, hgo, hgv, hgc]
  | global id r => cases r <;> simp [eval, evalGlobal, hgo, hgv, hgc, hgeg, hgir]
  | csiDriver id r => cases r <;> simp [eval, evalCsiDriver, hcp, hgo, hgv]
  | externalVolumeClass id r => cases r <;> simp [eval, evalExternalVolumeClass, hep, hgo, hgv]
  | atespace id r => cases r <;> simp [eval, evalAtespace, hao, hae, hav]
  | actorTemplate id r => cases r <;> simp [eval, evalActorTemplate, htp, hae, hav]
  | tag id r => cases r <;> simp [eval, evalTag, htgp, hae, hav]
  | externalVolume id r => cases r; simp [eval, evalExternalVolume, hvp, hav]
  | actor id r =>
      cases r
      case canResume | canSuspend | canRevert | canMintWorkerActorCredential =>
        simp [CheckTarget.perm, scopeClass] at hcls
      all_goals simp [eval, evalActor, hacp, hae, hav, haeg, hasc]

theorem actor_scope_only_probe_eq (g : Graph Id) (p : Principal Id)
    (probe aid : Id) (rel : ActorRel)
    (hcls : scopeClass (.actor rel) = .scopeOnly)
    (hparents : ∀ s, (probe, s) ∈ g.actorParentAtespace ↔ (aid, s) ∈ g.actorParentAtespace) :
    evalActor g p probe rel = evalActor g p aid rel := by
  cases rel
  case canResume | canSuspend | canRevert | canMintWorkerActorCredential =>
    simp [scopeClass] at hcls
  all_goals simp [evalActor, anyEdge_congr_edges hparents]

theorem actor_scope_probe_pos_implies_allow (g : Graph Id) (p : Principal Id)
    (probe aid : Id) (rel : ActorRel)
    (hmode : scopeCacheMode (.actor rel) = .probe)
    (hclean : NoActorDirectOn g probe)
    (hsub : ∀ s, (probe, s) ∈ g.actorParentAtespace → (aid, s) ∈ g.actorParentAtespace)
    (hallow : evalActor g p probe rel = true) :
    evalActor g p aid rel = true := by
  cases rel
  case canMintWorkerActorCredential => simp [scopeCacheMode] at hmode
  case canGet =>
    simp only [evalActor, Bool.or_eq_true] at hallow ⊢
    rcases hallow with (h1 | h2) | h3
    · exact Or.inl (Or.inl (anyEdge_mono_edges hsub h1))
    · exact Or.inl (Or.inr (anyEdge_mono_edges hsub h2))
    · exact Or.inr (anyEdge_mono_edges hsub h3)
  case canGetEgressPolicy =>
    simp only [evalActor, Bool.or_eq_true] at hallow ⊢
    rcases hallow with h1 | h2
    · exact Or.inl (anyEdge_mono_edges hsub h1)
    · exact Or.inr (anyEdge_mono_edges hsub h2)
  case canResume =>
    simp only [evalActor, hasActorDirect_false_of_none hclean, Bool.false_or, Bool.or_eq_true] at hallow
    simp only [evalActor, Bool.or_eq_true]
    rcases hallow with h1 | h2
    · exact Or.inl (Or.inr (anyEdge_mono_edges hsub h1))
    · exact Or.inr (anyEdge_mono_edges hsub h2)
  case canSuspend =>
    simp only [evalActor, hasActorDirect_false_of_none hclean, Bool.false_or] at hallow
    simp only [evalActor, Bool.or_eq_true]
    exact Or.inr (anyEdge_mono_edges hsub hallow)
  case canRevert =>
    simp only [evalActor, hasActorDirect_false_of_none hclean, Bool.false_or] at hallow
    simp only [evalActor, Bool.or_eq_true]
    exact Or.inr (anyEdge_mono_edges hsub hallow)
  all_goals
    simp only [evalActor] at hallow ⊢
    exact anyEdge_mono_edges hsub hallow

theorem actor_scope_probe_with_fallback_eq (g : Graph Id) (p : Principal Id)
    (probe aid : Id) (rel : ActorRel)
    (hclean : NoActorDirectOn g probe)
    (hsub : ∀ s, (probe, s) ∈ g.actorParentAtespace → (aid, s) ∈ g.actorParentAtespace) :
    evalWithScopeProbe g p (.actor aid rel) (.actor probe rel) (scopeCacheMode (.actor rel)) =
      evalActor g p aid rel := by
  cases hm : scopeCacheMode (.actor rel) with
  | bypass => rfl
  | exact => rfl
  | probe =>
      simp only [evalWithScopeProbe, eval]
      by_cases hp : evalActor g p probe rel = true
      · simp [hp, actor_scope_probe_pos_implies_allow g p probe aid rel hm hclean hsub hp]
      · simp [hp]

theorem worker_scope_probe_with_fallback_eq (g : Graph Id) (p : Principal Id)
    (probe wid : Id) (rel : WorkerRel)
    (hsub : ∀ gid, (probe, gid) ∈ g.workerParentGlobal → (wid, gid) ∈ g.workerParentGlobal) :
    evalWithScopeProbe g p (.worker wid rel) (.worker probe rel) (scopeCacheMode (.worker rel)) =
      evalWorker g p wid rel := by
  simp only [scopeCacheMode, evalWithScopeProbe, eval]
  by_cases hp : evalWorker g p probe rel = true
  · have hw : evalWorker g p wid rel = true := by
      cases rel with
      | canListActorAssignments =>
          exact anyEdge_mono_edges hsub hp
      | canGet | canUpdate | canDelete | canDrain =>
          simp only [evalWorker, Bool.or_eq_true] at hp ⊢
          rcases hp with h1 | h2
          · exact Or.inl (anyEdge_mono_edges hsub h1)
          · exact Or.inr (anyEdge_mono_edges hsub h2)
    simp [hp, hw]
  · simp [hp]

theorem actorTemplate_scope_probe_with_fallback_eq (g : Graph Id) (p : Principal Id)
    (probe tid : Id) (rel : ActorTemplateRel)
    (hsub : ∀ s, (probe, s) ∈ g.actorTemplateParentAtespace → (tid, s) ∈ g.actorTemplateParentAtespace) :
    evalWithScopeProbe g p (.actorTemplate tid rel) (.actorTemplate probe rel)
        (scopeCacheMode (.actorTemplate rel)) =
      evalActorTemplate g p tid rel := by
  simp only [scopeCacheMode, evalWithScopeProbe, eval]
  by_cases hp : evalActorTemplate g p probe rel = true
  · have ht : evalActorTemplate g p tid rel = true := by
      cases rel <;> exact anyEdge_mono_edges hsub hp
    simp [hp, ht]
  · simp [hp]

theorem tag_scope_probe_with_fallback_eq (g : Graph Id) (p : Principal Id)
    (probe tid : Id) (rel : TagRel)
    (hsub : ∀ s, (probe, s) ∈ g.tagParentAtespace → (tid, s) ∈ g.tagParentAtespace) :
    evalWithScopeProbe g p (.tag tid rel) (.tag probe rel) (scopeCacheMode (.tag rel)) =
      evalTag g p tid rel := by
  simp only [scopeCacheMode, evalWithScopeProbe, eval]
  by_cases hp : evalTag g p probe rel = true
  · have ht : evalTag g p tid rel = true := by
      cases rel <;> exact anyEdge_mono_edges hsub hp
    simp [hp, ht]
  · simp [hp]

end GraphProofs

theorem allObjTypes_complete (t : ObjType) : t ∈ allObjTypes := by
  cases t <;> decide

theorem allPermissions_complete (perm : Permission) : perm ∈ allPermissions := by
  cases perm with
  | worker r => cases r <;> decide
  | global r => cases r <;> decide
  | csiDriver r => cases r <;> decide
  | externalVolumeClass r => cases r <;> decide
  | atespace r => cases r <;> decide
  | actorTemplate r => cases r <;> decide
  | tag r => cases r <;> decide
  | externalVolume r => cases r <;> decide
  | actor r => cases r <;> decide

theorem scope_cache_mode_bypasses_node_scoped (perm : Permission)
    (h : scopeClass perm = .perObjectNode) :
    scopeCacheMode perm = .bypass := by
  cases perm with
  | actor r => cases r <;> simp [scopeClass, scopeCacheMode] at h ⊢
  | _ => simp [scopeClass] at h

theorem scope_cache_mode_exact_is_scope_only (perm : Permission)
    (h : scopeCacheMode perm = .exact) :
    scopeClass perm = .scopeOnly := by
  cases perm with
  | actor r => cases r <;> simp [scopeCacheMode] at h
  | _ => simp [scopeClass]

theorem scopeCanonicalObject_bypasses_non_scope_cacheable
    (objectType id relation object : String)
    (hcut : cutFirst object ':' = some (objectType, id))
    (hex : isNonScopeCacheable objectType relation = true) :
    scopeCanonicalObject relation object = none := by
  simp [scopeCanonicalObject, hcut, hex]

theorem scopeCanonicalObject_matches_mode
    (perm : Permission) (id object scopeObj : String) (exact : Bool)
    (hcut : cutFirst object ':' = some (perm.objType.name, id))
    (hcanon : scopeCanonicalObject perm.relName object = some (scopeObj, exact)) :
    scopeCacheMode perm = if exact then .exact else .probe := by
  cases perm with
  | global r =>
      simp only [scopeCanonicalObject, hcut, Permission.objType, ObjType.name] at hcanon
      split at hcanon; · cases hcanon
      simp only [beq_self_eq_true, ↓reduceIte] at hcanon
      split at hcanon <;> cases hcanon
      rfl
  | atespace r =>
      simp only [scopeCanonicalObject, hcut, Permission.objType, ObjType.name] at hcanon
      split at hcanon; · cases hcanon
      simp only [show ("atespace" == "global") = false by decide,
        beq_self_eq_true, Bool.false_eq_true, ↓reduceIte] at hcanon
      split at hcanon <;> cases hcanon
      rfl
  | worker r =>
      simp only [scopeCanonicalObject, hcut, Permission.objType, ObjType.name] at hcanon
      split at hcanon; · cases hcanon
      simp only [show ("worker" == "global") = false by decide,
        show ("worker" == "atespace") = false by decide,
        beq_self_eq_true, Bool.false_eq_true, ↓reduceIte] at hcanon
      split at hcanon <;> cases hcanon
      rfl
  | actorTemplate r =>
      simp only [scopeCanonicalObject, hcut, Permission.objType, ObjType.name] at hcanon
      split at hcanon; · cases hcanon
      simp only [show ("actor_template" == "global") = false by decide,
        show ("actor_template" == "atespace") = false by decide,
        show ("actor_template" == "worker") = false by decide,
        show ("actor_template" == "actor") = false by decide,
        beq_self_eq_true, Bool.false_or, Bool.true_or, Bool.false_eq_true, ↓reduceIte] at hcanon
      split at hcanon; · cases hcanon
      split at hcanon <;> cases hcanon
      rfl
  | tag r =>
      simp only [scopeCanonicalObject, hcut, Permission.objType, ObjType.name] at hcanon
      split at hcanon; · cases hcanon
      simp only [show ("tag" == "global") = false by decide,
        show ("tag" == "atespace") = false by decide,
        show ("tag" == "worker") = false by decide,
        show ("tag" == "actor") = false by decide,
        show ("tag" == "actor_template") = false by decide,
        beq_self_eq_true, Bool.false_or, Bool.false_eq_true, ↓reduceIte] at hcanon
      split at hcanon; · cases hcanon
      split at hcanon <;> cases hcanon
      rfl
  | actor r =>
      cases r
      case canMintWorkerActorCredential =>
        have hnone := scopeCanonicalObject_bypasses_non_scope_cacheable
          "actor" id "can_mint_worker_actor_credential" object hcut (by decide)
        simp only [Permission.relName, ActorRel.name, hnone] at hcanon
        cases hcanon
      all_goals
        simp only [scopeCanonicalObject, hcut, Permission.objType, ObjType.name] at hcanon
        split at hcanon; · cases hcanon
        simp only [show ("actor" == "global") = false by decide,
          show ("actor" == "atespace") = false by decide,
          show ("actor" == "worker") = false by decide,
          beq_self_eq_true, Bool.true_or, Bool.false_eq_true, ↓reduceIte] at hcanon
        split at hcanon; · cases hcanon
        split at hcanon <;> cases hcanon
        rfl
  | csiDriver r | externalVolumeClass r | externalVolume r =>
      simp [scopeCanonicalObject, hcut, Permission.objType, ObjType.name] at hcanon

theorem scopeCanonicalObject_bypasses_node_scoped
    (perm : Permission) (id object : String)
    (hcut : cutFirst object ':' = some (perm.objType.name, id))
    (hcls : scopeClass perm = .perObjectNode) :
    scopeCanonicalObject perm.relName object = none := by
  cases hc : scopeCanonicalObject perm.relName object with
  | none => rfl
  | some se =>
      have hm := scopeCanonicalObject_matches_mode perm id object se.1 se.2 hcut hc
      rw [scope_cache_mode_bypasses_node_scoped perm hcls] at hm
      cases hex : se.2 <;> simp [hex] at hm

private def directActorGraph (drel : ActorDirectRel) : Graph Nat :=
  { actorDirect := [(1, drel, 10)]
  , atespaceParentGlobal := [(100, 0)]
  , actorParentAtespace := [(10, 100), (99, 100)] }

theorem actor_scope_probe_neg_not_deny_resume :
    ∃ (g : Graph Nat) (p : Principal Nat) (probe aid : Nat),
      NoActorDirectOn g probe
        ∧ (∃ s, (aid, s) ∈ g.actorParentAtespace)
        ∧ (∀ s, (probe, s) ∈ g.actorParentAtespace ↔ (aid, s) ∈ g.actorParentAtespace)
        ∧ evalActor g p probe .canResume = false
        ∧ evalActor g p aid .canResume = true := by
  refine ⟨directActorGraph .canResume, .user 1, 99, 10, ?_, ⟨100, by decide⟩, ?_, rfl, rfl⟩
  · intro u r; simp [directActorGraph]
  · intro s; simp [directActorGraph]

theorem actor_scope_probe_neg_not_deny_suspend :
    ∃ (g : Graph Nat) (p : Principal Nat) (probe aid : Nat),
      NoActorDirectOn g probe
        ∧ (∃ s, (aid, s) ∈ g.actorParentAtespace)
        ∧ (∀ s, (probe, s) ∈ g.actorParentAtespace ↔ (aid, s) ∈ g.actorParentAtespace)
        ∧ evalActor g p probe .canSuspend = false
        ∧ evalActor g p aid .canSuspend = true := by
  refine ⟨directActorGraph .canSuspend, .user 1, 99, 10, ?_, ⟨100, by decide⟩, ?_, rfl, rfl⟩
  · intro u r; simp [directActorGraph]
  · intro s; simp [directActorGraph]

theorem actor_scope_probe_neg_not_deny_revert :
    ∃ (g : Graph Nat) (p : Principal Nat) (probe aid : Nat),
      NoActorDirectOn g probe
        ∧ (∃ s, (aid, s) ∈ g.actorParentAtespace)
        ∧ (∀ s, (probe, s) ∈ g.actorParentAtespace ↔ (aid, s) ∈ g.actorParentAtespace)
        ∧ evalActor g p probe .canRevert = false
        ∧ evalActor g p aid .canRevert = true := by
  refine ⟨directActorGraph .canRevert, .user 1, 99, 10, ?_, ⟨100, by decide⟩, ?_, rfl, rfl⟩
  · intro u r; simp [directActorGraph]
  · intro s; simp [directActorGraph]

theorem splitCacheTTL_sum (total : Nat) :
    (splitCacheTTL total).1 + (splitCacheTTL total).2 = total := by
  unfold splitCacheTTL
  dsimp
  omega

theorem splitCacheTTL_peer_bound (total readAt probeAt now : Nat)
    (hprobe : probeAt < readAt + (splitCacheTTL total).2)
    (hnow : now < probeAt + (splitCacheTTL total).1) :
    now < readAt + total := by
  have hs := splitCacheTTL_sum total
  omega

/-! ## `checkCache` and scope-cache proofs -/

section CacheProofs

variable {K : Type} [DecidableEq K]

private theorem assocGet_mem {V : Type} {xs : List (K × V)} {k : K} {v : V}
    (h : assocGet xs k = some v) : (k, v) ∈ xs := by
  induction xs with
  | nil => cases h
  | cons kv rest ih =>
      rcases kv with ⟨k', v'⟩
      simp only [assocGet] at h
      split at h
      · next hk =>
          simp only [decide_eq_true_eq] at hk
          cases h; subst hk
          exact List.Mem.head _
      · exact List.Mem.tail _ (ih h)

private theorem mem_assocDelete {V : Type} {xs : List (K × V)} {k : K} {kv : K × V}
    (h : kv ∈ assocDelete xs k) : kv ∈ xs :=
  (List.mem_filter.mp h).1

private theorem mem_assocPut {V : Type} {xs : List (K × V)} {k : K} {v : V} {kv : K × V}
    (h : kv ∈ assocPut xs k v) : kv = (k, v) ∨ kv ∈ xs := by
  simp only [assocPut, List.mem_cons] at h
  rcases h with rfl | hrest
  · exact Or.inl rfl
  · exact Or.inr (mem_assocDelete hrest)

omit [DecidableEq K] in
private theorem findRead_mem {xs : List (InFlightRead K)} {rid : Nat} {r : InFlightRead K}
    (h : findRead xs rid = some r) : r ∈ xs := by
  induction xs with
  | nil => cases h
  | cons r' rest ih =>
      simp only [findRead] at h
      split at h
      · cases h; exact List.Mem.head _
      · exact List.Mem.tail _ (ih h)

omit [DecidableEq K] in
private theorem mem_dropRead {xs : List (InFlightRead K)} {rid : Nat} {r : InFlightRead K}
    (h : r ∈ dropRead xs rid) : r ∈ xs :=
  (List.mem_filter.mp h).1

private def AfterInv (t : Nat) : Option Nat → Prop
  | none => True
  | some inv => t > inv

private def CacheInv (s : CheckCacheState K) : Prop :=
  (∀ t, s.invalidatedAt = some t → t ≤ s.now)
    ∧ (∀ r ∈ s.inFlight,
        r.readAt ≤ s.now
          ∧ r.readGen ≤ s.generation
          ∧ (r.readGen = s.generation → r.policyVersion = s.policyVersion)
          ∧ (AfterInv r.readAt s.invalidatedAt → r.policyVersion = s.policyVersion))
    ∧ (∀ kv ∈ s.entries,
        kv.2.generation ≤ s.generation
          ∧ (kv.2.generation = s.generation →
              isStaleIteratorEntry kv.2.value s.invalidatedAt = false →
              kv.2.value.policyVersion = s.policyVersion))
    ∧ (∀ kv ∈ s.scopeEntries,
        kv.2.generation ≤ s.generation
          ∧ (kv.2.generation = s.generation → kv.2.policyVersion = s.policyVersion))

omit [DecidableEq K] in
private theorem initCache_inv : CacheInv (initCache K) := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> simp [initCache]

private theorem maxOpt_eq_some_now {prev : Option Nat} {now : Nat}
    (h : ∀ t, prev = some t → t ≤ now) :
    maxOpt prev now = some now := by
  cases prev with
  | none => rfl
  | some t =>
      have hle := h t rfl
      simp only [maxOpt]
      split
      · rfl
      · next hng =>
          simp only [decide_eq_true_eq] at hng
          have : t = now := by omega
          subst this; rfl

private theorem cacheStep_preserves_inv {s : CheckCacheState K} {a : CacheAction K}
    (hinv : CacheInv s) (hg : a.isGuarded = true) :
    CacheInv (cacheStep s a) := by
  rcases hinv with ⟨ht, hfl, hent, hsc⟩
  cases a with
  | mutateWithoutInvalidate => cases hg
  | finishSetOther _ => cases hg
  | tick dt =>
      refine ⟨?_, ?_, hent, hsc⟩
      · intro t heq; have := ht t heq; dsimp [cacheStep]; omega
      · intro r hr
        rcases hfl r hr with ⟨h1, h2, h3, h4⟩
        exact ⟨by dsimp [cacheStep]; omega, h2, h3, h4⟩
  | startRead rid key payload =>
      refine ⟨ht, ?_, hent, hsc⟩
      intro r hr
      simp only [cacheStep, List.mem_cons] at hr
      rcases hr with rfl | hrest
      · exact ⟨Nat.le_refl _, Nat.le_refl _, fun _ => rfl, fun _ => rfl⟩
      · exact hfl r (mem_dropRead hrest)
  | mutateAndInvalidate =>
      have hmax : maxOpt s.invalidatedAt s.now = some s.now := maxOpt_eq_some_now ht
      refine ⟨?_, ?_, ?_, ?_⟩
      · intro t heq
        simp only [cacheStep, cacheInvalidate, hmax, Option.some.injEq] at heq
        subst heq; exact Nat.le_refl _
      · intro r hr
        rcases hfl r hr with ⟨h1, h2, _, _⟩
        refine ⟨h1, by dsimp [cacheStep, cacheInvalidate]; omega, ?_, ?_⟩
        · intro heq; dsimp [cacheStep, cacheInvalidate] at heq; omega
        · intro ha
          simp only [cacheStep, cacheInvalidate, hmax, AfterInv] at ha
          omega
      · intro kv hkv
        have hle := (hent kv hkv).1
        refine ⟨by dsimp [cacheStep, cacheInvalidate]; omega, ?_⟩
        intro heq; dsimp [cacheStep, cacheInvalidate] at heq; omega
      · intro kv hkv
        have hle := (hsc kv hkv).1
        refine ⟨by dsimp [cacheStep, cacheInvalidate]; omega, ?_⟩
        intro heq; dsimp [cacheStep, cacheInvalidate] at heq; omega
  | finishSetIterator rid =>
      simp only [cacheStep]
      cases hf : findRead s.inFlight rid with
      | none => exact ⟨ht, hfl, hent, hsc⟩
      | some r =>
          rcases hfl r (findRead_mem hf) with ⟨_, _, _, h4⟩
          refine ⟨ht, fun r' hr' => hfl r' (mem_dropRead hr'), ?_, hsc⟩
          intro kv hkv
          dsimp only at hkv
          split at hkv
          · exact hent kv hkv
          · rcases mem_assocPut hkv with rfl | hrest
            · refine ⟨Nat.le_refl _, fun _ hns => ?_⟩
              apply h4
              cases hi : s.invalidatedAt with
              | none => trivial
              | some inv =>
                  simp only [isStaleIteratorEntry, hi, decide_eq_false_iff_not] at hns
                  dsimp [AfterInv]; omega
            · exact hent kv hrest
  | finishSetIteratorRacy rid =>
      simp only [cacheStep]
      cases hf : findRead s.inFlight rid with
      | none => exact ⟨ht, hfl, hent, hsc⟩
      | some r =>
          rcases hfl r (findRead_mem hf) with ⟨_, _, _, h4⟩
          refine ⟨ht, fun r' hr' => hfl r' (mem_dropRead hr'), ?_, hsc⟩
          intro kv hkv
          rcases mem_assocPut hkv with rfl | hrest
          · refine ⟨Nat.le_refl _, fun _ hns => ?_⟩
            apply h4
            cases hi : s.invalidatedAt with
            | none => trivial
            | some inv =>
                simp only [isStaleIteratorEntry, hi, decide_eq_false_iff_not] at hns
                dsimp [AfterInv]; omega
          · exact hent kv hrest
  | finishSetReadGen rid =>
      simp only [cacheStep]
      cases hf : findRead s.inFlight rid with
      | none => exact ⟨ht, hfl, hent, hsc⟩
      | some r =>
          rcases hfl r (findRead_mem hf) with ⟨_, h2, h3, _⟩
          refine ⟨ht, fun r' hr' => hfl r' (mem_dropRead hr'), ?_, hsc⟩
          intro kv hkv
          dsimp only at hkv
          split at hkv
          · rcases mem_assocPut hkv with rfl | hrest
            · exact ⟨h2, fun heq _ => h3 heq⟩
            · exact hent kv hrest
          · exact hent kv hkv
  | finishPutScope rid ttl =>
      simp only [cacheStep]
      cases hf : findRead s.inFlight rid with
      | none => exact ⟨ht, hfl, hent, hsc⟩
      | some r =>
          rcases hfl r (findRead_mem hf) with ⟨_, h2, h3, _⟩
          refine ⟨ht, fun r' hr' => hfl r' (mem_dropRead hr'), hent, ?_⟩
          intro kv hkv
          dsimp only at hkv
          split at hkv
          · rcases mem_assocPut hkv with rfl | hrest
            · exact ⟨h2, fun heq => h3 heq⟩
            · exact hsc kv hrest
          · exact hsc kv hkv
  | get key =>
      simp only [cacheStep]
      cases cacheGet s key with
      | some _ => exact ⟨ht, hfl, hent, hsc⟩
      | none => exact ⟨ht, hfl, fun kv hkv => hent kv (mem_assocDelete hkv), hsc⟩
  | delete key =>
      exact ⟨ht, hfl, fun kv hkv => hent kv (mem_assocDelete hkv), hsc⟩

private theorem runCache_preserves_inv {s : CheckCacheState K} {acts : List (CacheAction K)}
    (hinv : CacheInv s) (hg : ∀ a ∈ acts, a.isGuarded = true) :
    CacheInv (runCache s acts) := by
  induction acts generalizing s with
  | nil => exact hinv
  | cons a rest ih =>
      exact ih
        (cacheStep_preserves_inv hinv (hg a (List.Mem.head _)))
        (fun b hb => hg b (List.Mem.tail _ hb))

private def GenBounded (s : CheckCacheState K) : Prop :=
  (∀ kv ∈ s.entries, kv.2.generation ≤ s.generation)
    ∧ (∀ kv ∈ s.scopeEntries, kv.2.generation ≤ s.generation)

private theorem cacheStep_preserves_genBounded {s : CheckCacheState K} (a : CacheAction K)
    (hb : GenBounded s) : GenBounded (cacheStep s a) := by
  rcases hb with ⟨he, hs⟩
  cases a with
  | tick _ | startRead _ _ _ | mutateWithoutInvalidate => exact ⟨he, hs⟩
  | mutateAndInvalidate =>
      exact ⟨fun kv h => Nat.le_succ_of_le (he kv h), fun kv h => Nat.le_succ_of_le (hs kv h)⟩
  | finishSetIterator rid | finishSetOther rid =>
      simp only [cacheStep]
      cases findRead s.inFlight rid with
      | none => exact ⟨he, hs⟩
      | some r =>
          refine ⟨fun kv hkv => ?_, hs⟩
          dsimp only at hkv
          split at hkv
          · exact he kv hkv
          · rcases mem_assocPut hkv with rfl | hr
            · exact Nat.le_refl _
            · exact he kv hr
  | finishSetIteratorRacy rid =>
      simp only [cacheStep]
      cases findRead s.inFlight rid with
      | none => exact ⟨he, hs⟩
      | some r =>
          refine ⟨fun kv hkv => ?_, hs⟩
          rcases mem_assocPut hkv with rfl | hr
          · exact Nat.le_refl _
          · exact he kv hr
  | finishSetReadGen rid =>
      simp only [cacheStep]
      cases findRead s.inFlight rid with
      | none => exact ⟨he, hs⟩
      | some r =>
          refine ⟨fun kv hkv => ?_, hs⟩
          dsimp only at hkv
          split at hkv
          · next hgeq =>
              simp only [decide_eq_true_eq] at hgeq
              rcases mem_assocPut hkv with rfl | hr
              · dsimp; omega
              · exact he kv hr
          · exact he kv hkv
  | finishPutScope rid ttl =>
      simp only [cacheStep]
      cases findRead s.inFlight rid with
      | none => exact ⟨he, hs⟩
      | some r =>
          refine ⟨he, fun kv hkv => ?_⟩
          dsimp only at hkv
          split at hkv
          · next hgeq =>
              simp only [decide_eq_true_eq] at hgeq
              rcases mem_assocPut hkv with rfl | hr
              · dsimp; omega
              · exact hs kv hr
          · exact hs kv hkv
  | get key =>
      simp only [cacheStep]
      cases cacheGet s key with
      | some _ => exact ⟨he, hs⟩
      | none => exact ⟨fun kv h => he kv (mem_assocDelete h), hs⟩
  | delete key =>
      exact ⟨fun kv h => he kv (mem_assocDelete h), hs⟩

private theorem runCache_genBounded (acts : List (CacheAction K)) :
    GenBounded (runCache (initCache K) acts) := by
  have go : ∀ (s : CheckCacheState K) (xs : List (CacheAction K)),
      GenBounded s → GenBounded (runCache s xs) := by
    intro s xs
    induction xs generalizing s with
    | nil => exact id
    | cons a rest ih => intro hb; exact ih _ (cacheStep_preserves_genBounded a hb)
  exact go (initCache K) acts ⟨by simp [initCache], by simp [initCache]⟩

theorem checkCache_invalidate_clears_all (acts : List (CacheAction K)) (k : K) :
    let s := cacheInvalidate (runCache (initCache K) acts)
    cacheGet s k = none ∧ scopeGet s k = none := by
  rcases runCache_genBounded acts with ⟨he, hs⟩
  dsimp only
  constructor
  · simp only [cacheGet, cacheInvalidate]
    cases ha : assocGet (runCache (initCache K) acts).entries k with
    | none => rfl
    | some e =>
        have hle := he (k, e) (assocGet_mem ha)
        have hne : e.generation ≠ (runCache (initCache K) acts).generation + 1 := by dsimp at hle; omega
        simp [hne]
  · simp only [scopeGet, cacheInvalidate]
    cases ha : assocGet (runCache (initCache K) acts).scopeEntries k with
    | none => rfl
    | some e =>
        have hle := hs (k, e) (assocGet_mem ha)
        have hne : e.generation ≠ (runCache (initCache K) acts).generation + 1 := by dsimp at hle; omega
        simp [hne]

theorem checkCache_guarded_sound (acts : List (CacheAction K))
    (hg : ∀ a ∈ acts, a.isGuarded = true) (k : K) :
    let s := runCache (initCache K) acts
    (∀ v, cacheGet s k = some v → v.policyVersion = s.policyVersion)
      ∧ (∀ pv allowed, scopeGet s k = some (pv, allowed) → pv = s.policyVersion) := by
  rcases runCache_preserves_inv (initCache_inv (K := K)) hg with ⟨_, _, hent, hsc⟩
  dsimp only
  constructor
  · intro v hget
    simp only [cacheGet] at hget
    cases ha : assocGet (runCache (initCache K) acts).entries k with
    | none => simp [ha] at hget
    | some e =>
        simp only [ha] at hget
        split at hget
        · cases hget
        · next hok =>
            cases hget
            simp only [Bool.or_eq_true, decide_eq_true_eq, not_or,
              Bool.not_eq_true] at hok
            exact (hent (k, e) (assocGet_mem ha)).2 (by dsimp; omega) hok.2
  · intro pv allowed hget
    simp only [scopeGet] at hget
    cases ha : assocGet (runCache (initCache K) acts).scopeEntries k with
    | none => simp [ha] at hget
    | some e =>
        simp only [ha] at hget
        split at hget
        · cases hget
        · next hok =>
            cases hget
            simp only [Bool.or_eq_true, decide_eq_true_eq, not_or] at hok
            exact (hsc (k, e) (assocGet_mem ha)).2 (by dsimp; omega)

end CacheProofs

theorem checkCache_other_set_after_invalidate_stale :
    ∃ (acts : List (CacheAction Nat)) (v : CacheValue),
      .mutateWithoutInvalidate ∉ acts
        ∧ .mutateAndInvalidate ∈ acts
        ∧ (∃ rid, .finishSetOther rid ∈ acts)
        ∧ let s := runCache (initCache Nat) acts
          cacheGet s 0 = some v ∧ v.payload = true ∧ v.policyVersion < s.policyVersion := by
  refine ⟨[.startRead 0 0 true, .mutateAndInvalidate, .finishSetOther 0], .other 0 0 true,
    by decide, by decide, ⟨0, by decide⟩, rfl, rfl, by decide⟩

theorem checkCache_missing_invalidate_stale :
    ∃ (acts : List (CacheAction Nat)) (pv : Nat),
      .mutateWithoutInvalidate ∈ acts
        ∧ (∀ rid, .finishSetOther rid ∉ acts)
        ∧ let s := runCache (initCache Nat) acts
          scopeGet s 0 = some (pv, true) ∧ pv < s.policyVersion := by
  refine ⟨[.startRead 0 0 true, .finishPutScope 0 10, .mutateWithoutInvalidate], 0,
    by decide, fun rid => by simp, rfl, by decide⟩

/-! ## `atelet` node-scoped interceptor proofs -/

section AteletProofs

variable {Id : Type} [DecidableEq Id]

theorem atelet_allow_iff (inp : AteletInput Id) :
    evalAtelet inp = .allow ↔
      inp.ruleAteletByNode = true
        ∧ ∃ sid nodeName,
            inp.configuredSpiffeID = some sid
              ∧ inp.caller = some (sid, .mtls)
              ∧ inp.certAuth = .ok nodeName
              ∧ inp.validActorRef = true
              ∧ inp.locatorErr = false
              ∧ inp.actorHost = some nodeName := by
  rcases inp with ⟨byNode, cfg, caller, cert, valid, lerr, host⟩
  constructor
  · intro h
    cases caller with
    | none => simp [evalAtelet] at h
    | some ck =>
        rcases ck with ⟨cid, kind⟩
        cases byNode <;> simp [evalAtelet] at h
        cases cfg with
        | none => simp at h
        | some sid =>
            cases kind <;> simp at h
            by_cases hcid : cid = sid
            · subst hcid
              cases cert with
              | unauthenticated | permissionDenied => simp at h
              | ok nodeName =>
                  cases valid <;> simp at h
                  cases lerr <;> simp at h
                  by_cases hhost : host = some nodeName
                  · exact ⟨rfl, cid, nodeName, rfl, rfl, rfl, rfl, rfl, hhost⟩
                  · simp [hhost] at h
            · simp [hcid] at h
  · rintro ⟨rfl, sid, nodeName, rfl, rfl, rfl, rfl, rfl, rfl⟩
    simp [evalAtelet]

theorem atelet_jwt_delegates_to_openfga (inp : AteletInput Id) (cid : Id)
    (h : inp.caller = some (cid, .jwt)) :
    evalAtelet inp = .delegateToOpenFGA := by
  rcases inp with ⟨byNode, cfg, caller, cert, valid, lerr, host⟩
  dsimp at h; subst h
  cases byNode <;> cases cfg <;> simp [evalAtelet]

theorem atelet_refusal_hides_existence (inp : AteletInput Id) (nodeName otherNode : Id)
    (hcert : inp.certAuth = .ok nodeName)
    (hne : otherNode ≠ nodeName) :
    evalAtelet { inp with actorHost := none } =
      evalAtelet { inp with actorHost := some otherNode } := by
  rcases inp with ⟨byNode, cfg, caller, cert, valid, lerr, host⟩
  dsimp at hcert; subst hcert
  cases caller with
  | none => rfl
  | some ck =>
      rcases ck with ⟨cid, kind⟩
      cases byNode <;> cases cfg <;> cases kind <;> cases valid <;> cases lerr <;>
        simp [evalAtelet, hne]

theorem atelet_non_hosting_never_allows (inp : AteletInput Id) (nodeName : Id)
    (hcert : inp.certAuth = .ok nodeName)
    (hnot : inp.actorHost ≠ some nodeName) :
    evalAtelet inp ≠ .allow := by
  intro h
  rcases (atelet_allow_iff inp).mp h with ⟨_, _, n, _, _, hc, _, _, hh⟩
  rw [hcert] at hc
  cases hc
  exact hnot hh

end AteletProofs

/-! ## Non-vacuity witnesses -/

private def sampleGraph : Graph Nat :=
  { globalRoles :=
      [ (1, .owner, 0)
      , (2, .egressGateway, 0)
      , (3, .apiServerSidecar, 0)
      , (4, .ingressRouter, 0)
      , (5, .controller, 0) ]
  , atespaceRoles := [(1, .owner, 100), (6, .owner, 100)]
  , workerParentGlobal := [(50, 0)]
  , atespaceParentGlobal := [(100, 0), (200, 0)]
  , actorParentAtespace := [(10, 100), (99, 100), (20, 200)]
  , workerHostNode := [(50, 7)]
  , actorScheduledWorker := [(10, 50)] }

theorem witness_cross_atespace_allow_and_deny :
    ∃ (g : Graph Nat) (u a1 a2 act1 act2 : Nat),
      a1 ≠ a2
        ∧ (∀ r gid, (u, r, gid) ∉ g.globalRoles)
        ∧ (∀ r s, (u, r, s) ∈ g.atespaceRoles → s = a1)
        ∧ (∀ r aid, (u, r, aid) ∉ g.actorDirect)
        ∧ (act1, a1) ∈ g.actorParentAtespace
        ∧ (act2, a2) ∈ g.actorParentAtespace
        ∧ InAtespace g a2 (.actor act2 .canGet)
        ∧ eval g (.user u) (.actor act1 .canDelete) = true
        ∧ eval g (.user u) (.actor act2 .canGet) = false := by
  refine ⟨sampleGraph, 6, 100, 200, 10, 20, by decide, ?_, ?_, ?_, by decide, by decide, ?_, rfl, rfl⟩
  · intro r gid; simp [sampleGraph]
  · intro r s h; simp [sampleGraph] at h; exact h.2
  · intro r aid; simp [sampleGraph]
  · intro s h; simp [sampleGraph] at h; exact h

theorem witness_owner_denied_and_egress_allowed_mint :
    ∃ (g : Graph Nat) (owner egress aid space gid : Nat),
      (aid, space) ∈ g.actorParentAtespace
        ∧ (space, gid) ∈ g.atespaceParentGlobal
        ∧ isGlobalOwner g (.user owner) gid = true
        ∧ isAtespaceOwner g (.user owner) space = true
        ∧ OnlyGlobalRole g egress .egressGateway
        ∧ evalActor g (.user owner) aid .canMintActorJwt = false
        ∧ evalActor g (.user owner) aid .canMintActorCertificate = false
        ∧ evalActor g (.user egress) aid .canMintActorJwt = true
        ∧ evalActor g (.user egress) aid .canMintActorCertificate = true :=
  ⟨sampleGraph, 1, 2, 10, 100, 0, by decide, by decide, rfl, rfl,
    ⟨fun r gid h => by simp [sampleGraph] at h; exact h.1,
     fun r s => by simp [sampleGraph], fun r a => by simp [sampleGraph]⟩,
    rfl, rfl, rfl, rfl⟩

theorem witness_worker_cred_mint_allow_and_deny :
    ∃ (g : Graph Nat) (hostNode otherNode owner aid gid : Nat),
      isGlobalOwner g (.user owner) gid = true
        ∧ (∃ space, (aid, space) ∈ g.actorParentAtespace ∧ (space, gid) ∈ g.atespaceParentGlobal)
        ∧ evalActor g (.node hostNode) aid .canMintWorkerActorCredential = true
        ∧ evalActor g (.node otherNode) aid .canMintWorkerActorCredential = false
        ∧ evalActor g (.user owner) aid .canMintWorkerActorCredential = false :=
  ⟨sampleGraph, 7, 8, 1, 10, 0, rfl, ⟨100, by decide, by decide⟩, rfl, rfl, rfl⟩

theorem witness_system_roles_allow_and_deny :
    ∃ (g : Graph Nat) (sidecar router ctrl egress aid wid : Nat),
      OnlyGlobalRole g sidecar .apiServerSidecar
        ∧ eval g (.user sidecar) (.actor aid .canGet) = true
        ∧ eval g (.user sidecar) (.actor aid .canUpdate) = false
        ∧ OnlyGlobalRole g router .ingressRouter
        ∧ eval g (.user router) (.actor aid .canResume) = true
        ∧ eval g (.user router) (.actor aid .canDelete) = false
        ∧ OnlyGlobalRole g ctrl .controller
        ∧ eval g (.user ctrl) (.worker wid .canDrain) = true
        ∧ eval g (.user ctrl) (.worker wid .canListActorAssignments) = false
        ∧ OnlyGlobalRole g egress .egressGateway
        ∧ eval g (.user egress) (.actor aid .canMintActorJwt) = true
        ∧ eval g (.user egress) (.actor aid .canUpdate) = false := by
  refine ⟨sampleGraph, 3, 4, 5, 2, 10, 50, ?_, rfl, rfl, ?_, rfl, rfl, ?_, rfl, rfl, ?_, rfl, rfl⟩
  · exact ⟨fun r gid h => by simp [sampleGraph] at h; exact h.1,
      fun r s => by simp [sampleGraph], fun r a => by simp [sampleGraph]⟩
  · exact ⟨fun r gid h => by simp [sampleGraph] at h; exact h.1,
      fun r s => by simp [sampleGraph], fun r a => by simp [sampleGraph]⟩
  · exact ⟨fun r gid h => by simp [sampleGraph] at h; exact h.1,
      fun r s => by simp [sampleGraph], fun r a => by simp [sampleGraph]⟩
  · exact ⟨fun r gid h => by simp [sampleGraph] at h; exact h.1,
      fun r s => by simp [sampleGraph], fun r a => by simp [sampleGraph]⟩

theorem witness_scope_probe_allow_and_deny :
    ∃ (g : Graph Nat) (owner outsider probe aid : Nat),
      NoActorDirectOn g probe
        ∧ (∀ s, (probe, s) ∈ g.actorParentAtespace → (aid, s) ∈ g.actorParentAtespace)
        ∧ evalActor g (.user owner) probe .canResume = true
        ∧ evalActor g (.user owner) aid .canResume = true
        ∧ evalActor g (.user outsider) probe .canResume = false
        ∧ evalActor g (.user outsider) aid .canResume = false := by
  refine ⟨sampleGraph, 6, 9, 99, 10, ?_, ?_, rfl, rfl, rfl, rfl⟩
  · intro u r; simp [sampleGraph]
  · intro s h; simp [sampleGraph] at h ⊢; exact h

theorem witness_checkCache_fresh_hit_after_invalidate :
    ∃ (staleActs freshActs : List (CacheAction Nat)) (v : CacheValue),
      (∀ a ∈ staleActs ++ freshActs, a.isGuarded = true)
        ∧ .mutateAndInvalidate ∈ staleActs
        ∧ (∃ rid, .finishSetIteratorRacy rid ∈ staleActs)
        ∧ let sStale := runCache (initCache Nat) staleActs
          let s := runCache sStale freshActs
          sStale.policyVersion > 0
            ∧ (∃ e, assocGet sStale.entries 0 = some e
                ∧ e.generation = sStale.generation
                ∧ e.value.policyVersion < sStale.policyVersion)
            ∧ cacheGet sStale 0 = none
            ∧ s.policyVersion > 0
            ∧ cacheGet s 0 = some v
            ∧ v.policyVersion = s.policyVersion
            ∧ scopeGet s 0 = some (s.policyVersion, false) := by
  refine ⟨[ .startRead 0 0 true, .mutateAndInvalidate, .finishSetIteratorRacy 0 ],
    [ .tick 1, .startRead 1 0 false, .finishSetIterator 1
    , .startRead 2 0 false, .finishPutScope 2 5 ],
    .iterator 1 1 false, ?_, by decide, ⟨0, by decide⟩,
    by decide, ⟨{ generation := 1, value := .iterator 0 0 true }, rfl, rfl, by decide⟩,
    rfl, by decide, rfl, rfl, rfl⟩
  intro a ha
  simp at ha
  rcases ha with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl <;> rfl

theorem witness_atelet_allow_and_not_found :
    ∃ (inp : AteletInput Nat),
      evalAtelet inp = .allow
        ∧ evalAtelet { inp with actorHost := some 2 } = .notFound
        ∧ evalAtelet { inp with actorHost := none } = .notFound :=
  ⟨{ ruleAteletByNode := true
   , configuredSpiffeID := some 10
   , caller := some (10, .mtls)
   , certAuth := .ok 1
   , validActorRef := true
   , locatorErr := false
   , actorHost := some 1 }, rfl, rfl, rfl⟩

end SubstrateFormal.Authz.Proofs
