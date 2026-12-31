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
import SubstrateFormal.Authz.AuthzProofs

/-!
# Authorization specification

Public theorem statements for `cmd/ateapi/internal/authz`. Every theorem has a
one-line body delegating to `AuthzProofs.lean`. Reviewers check that these
statements match the intended Go contract.
-/

namespace SubstrateFormal.Authz.Spec

open SubstrateFormal.Authz

/-! ## Role hierarchy monotonicity (`model.fga`) -/

/-- In `type atespace`, holding `owner` implies holding `editor`. -/
theorem atespace_owner_implies_editor {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (aid : Id)
    (h : isAtespaceOwner g p aid = true) :
    isAtespaceEditor g p aid = true :=
  Proofs.atespace_owner_implies_editor g p aid h

/-- In `type atespace`, holding `editor` implies holding `viewer`. -/
theorem atespace_editor_implies_viewer {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (aid : Id)
    (h : isAtespaceEditor g p aid = true) :
    isAtespaceViewer g p aid = true :=
  Proofs.atespace_editor_implies_viewer g p aid h

/-- In `type atespace`, holding `owner` implies holding `viewer`. -/
theorem atespace_owner_implies_viewer {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (aid : Id)
    (h : isAtespaceOwner g p aid = true) :
    isAtespaceViewer g p aid = true :=
  Proofs.atespace_owner_implies_viewer g p aid h

/-- In `type global`, holding `owner` implies holding `viewer`. -/
theorem global_owner_implies_global_viewer {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (gid : Id)
    (h : isGlobalOwner g p gid = true) :
    isGlobalViewer g p gid = true :=
  Proofs.global_owner_implies_global_viewer g p gid h

/-- A `global` `owner` inherits `owner` on every child `atespace` linked by
    `parent_global`. -/
theorem global_owner_implies_atespace_owner {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (aid gid : Id)
    (hparent : (aid, gid) ∈ g.atespaceParentGlobal)
    (h : isGlobalOwner g p gid = true) :
    isAtespaceOwner g p aid = true :=
  Proofs.global_owner_implies_atespace_owner g p aid gid hparent h

/-- A `global` `viewer` inherits `viewer` on every child `atespace` linked by
    `parent_global`. -/
theorem global_viewer_implies_atespace_viewer {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (aid gid : Id)
    (hparent : (aid, gid) ∈ g.atespaceParentGlobal)
    (h : isGlobalViewer g p gid = true) :
    isAtespaceViewer g p aid = true :=
  Proofs.global_viewer_implies_atespace_viewer g p aid gid hparent h

/-- Every `atespace` `can_*` relation is monotone in the three-tier roles. -/
theorem atespace_eval_monotone {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p1 p2 : Principal Id) (aid : Id) (rel : AtespaceRel)
    (ho : isAtespaceOwner g p1 aid = true → isAtespaceOwner g p2 aid = true)
    (he : isAtespaceEditor g p1 aid = true → isAtespaceEditor g p2 aid = true)
    (hv : isAtespaceViewer g p1 aid = true → isAtespaceViewer g p2 aid = true)
    (h : evalAtespace g p1 aid rel = true) :
    evalAtespace g p2 aid rel = true :=
  Proofs.atespace_eval_monotone g p1 p2 aid rel ho he hv h

/-! ## Cross-atespace isolation (`model.fga`) -/

/-- A user with roles only in `atespace` `a1`, no `global` role, and no direct
    `actor` tuple is denied every `can_*` relation on every object in `a2`
    when `a1 ≠ a2`. -/
theorem cross_atespace_isolation {Id : Type} [DecidableEq Id]
    (g : Graph Id) (u a1 a2 : Id) (target : CheckTarget Id)
    (hne : a1 ≠ a2)
    (hng : ∀ r gid, (u, r, gid) ∉ g.globalRoles)
    (honly : ∀ r s, (u, r, s) ∈ g.atespaceRoles → s = a1)
    (hnd : ∀ r aid, (u, r, aid) ∉ g.actorDirect)
    (hin : InAtespace g a2 target) :
    eval g (.user u) target = false :=
  Proofs.cross_atespace_isolation g u a1 a2 target hne hng honly hnd hin

/-- A user with no `global` role is denied every `can_*` relation on `global`,
    `worker`, `csi_driver`, and `external_volume_class`, regardless of
    `atespace` or direct `actor` tuples. -/
theorem no_global_role_denies_global_scoped {Id : Type} [DecidableEq Id]
    (g : Graph Id) (u : Id) (target : CheckTarget Id)
    (hng : ∀ r gid, (u, r, gid) ∉ g.globalRoles)
    (hgs : IsGlobalScoped target) :
    eval g (.user u) target = false :=
  Proofs.no_global_role_denies_global_scoped g u target hng hgs

/-! ## Credential minting (`model.fga`) -/

/-- `actor#can_mint_actor_jwt` holds iff the principal is a `user` holding
    `egress_gateway` on a `global` parent of the actor's `parent_atespace`. -/
theorem can_mint_actor_jwt_iff {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (aid : Id) :
    evalActor g p aid .canMintActorJwt = true ↔
      ∃ u space gid, p = .user u
        ∧ (aid, space) ∈ g.actorParentAtespace
        ∧ (space, gid) ∈ g.atespaceParentGlobal
        ∧ (u, .egressGateway, gid) ∈ g.globalRoles :=
  Proofs.can_mint_actor_jwt_iff g p aid

/-- `actor#can_mint_actor_certificate` holds iff the principal is a `user`
    holding `egress_gateway` on a `global` parent of the actor's
    `parent_atespace`. -/
theorem can_mint_actor_certificate_iff {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (aid : Id) :
    evalActor g p aid .canMintActorCertificate = true ↔
      ∃ u space gid, p = .user u
        ∧ (aid, space) ∈ g.actorParentAtespace
        ∧ (space, gid) ∈ g.atespaceParentGlobal
        ∧ (u, .egressGateway, gid) ∈ g.globalRoles :=
  Proofs.can_mint_actor_certificate_iff g p aid

/-- Any user without `egress_gateway` is denied both `can_mint_actor_jwt` and
    `can_mint_actor_certificate`, even if the user holds `global` or `atespace`
    `owner` or `editor`. -/
theorem without_egress_gateway_cannot_mint_actor_identity {Id : Type} [DecidableEq Id]
    (g : Graph Id) (u aid : Id)
    (hno : ∀ gid, (u, .egressGateway, gid) ∉ g.globalRoles) :
    evalActor g (.user u) aid .canMintActorJwt = false
      ∧ evalActor g (.user u) aid .canMintActorCertificate = false :=
  Proofs.without_egress_gateway_cannot_mint_actor_identity g u aid hno

/-- `actor#can_mint_worker_actor_credential` holds iff the principal is a
    `node` that is `host_node` of a `scheduled_worker` of that actor.
    Scope: this characterizes the `model.fga` relation; in `registry.go`,
    `WorkerService.MintWorkerActorCertificate` and
    `WorkerService.MintWorkerActorJwt` are `authorizedInHandler` via
    `ateletauth` and are not checked through OpenFGA. -/
theorem can_mint_worker_actor_credential_iff {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (aid : Id) :
    evalActor g p aid .canMintWorkerActorCredential = true ↔
      ∃ n w, p = .node n
        ∧ (aid, w) ∈ g.actorScheduledWorker
        ∧ (w, n) ∈ g.workerHostNode :=
  Proofs.can_mint_worker_actor_credential_iff g p aid

/-- No `user` principal can hold `actor#can_mint_worker_actor_credential`. -/
theorem user_cannot_mint_worker_actor_credential {Id : Type} [DecidableEq Id]
    (g : Graph Id) (u aid : Id) :
    evalActor g (.user u) aid .canMintWorkerActorCredential = false :=
  Proofs.user_cannot_mint_worker_actor_credential g u aid

/-- A `node` that hosts no `scheduled_worker` of an actor is denied
    `actor#can_mint_worker_actor_credential`. -/
theorem non_hosting_node_cannot_mint_worker_actor_credential {Id : Type} [DecidableEq Id]
    (g : Graph Id) (n aid : Id)
    (hno : ∀ w, (aid, w) ∈ g.actorScheduledWorker → (w, n) ∉ g.workerHostNode) :
    evalActor g (.node n) aid .canMintWorkerActorCredential = false :=
  Proofs.non_hosting_node_cannot_mint_worker_actor_credential g n aid hno

/-- A `node` principal can hold no `can_*` relation other than
    `actor#can_mint_worker_actor_credential`. -/
theorem node_only_mints_worker_actor_credential {Id : Type} [DecidableEq Id]
    (g : Graph Id) (n : Id) (target : CheckTarget Id)
    (h : eval g (.node n) target = true) :
    target.perm = .actor .canMintWorkerActorCredential :=
  Proofs.node_only_mints_worker_actor_credential g n target h

/-! ## System component least privilege (`model.fga`, `authorizer.go`) -/

/-- A user holding only `api_server_sidecar` can only pass `actor#can_get`.
    It cannot update, delete, resume, suspend, revert, list, or mint. -/
theorem api_server_sidecar_least_privilege {Id : Type} [DecidableEq Id]
    (g : Graph Id) (u : Id) (target : CheckTarget Id)
    (honly : OnlyGlobalRole g u .apiServerSidecar)
    (h : eval g (.user u) target = true) :
    target.perm = .actor .canGet :=
  Proofs.api_server_sidecar_least_privilege g u target honly h

/-- A user holding only `ingress_router` can only pass `global#can_list_actors`
    or `actor#can_resume`. -/
theorem ingress_router_least_privilege {Id : Type} [DecidableEq Id]
    (g : Graph Id) (u : Id) (target : CheckTarget Id)
    (honly : OnlyGlobalRole g u .ingressRouter)
    (h : eval g (.user u) target = true) :
    target.perm = .global .canListActors ∨ target.perm = .actor .canResume :=
  Proofs.ingress_router_least_privilege g u target honly h

/-- A user holding only `controller` can only create, list, get, update,
    delete, or drain workers. It cannot list worker actor assignments or access
    actors, atespaces, policies, or volumes. -/
theorem controller_least_privilege {Id : Type} [DecidableEq Id]
    (g : Graph Id) (u : Id) (target : CheckTarget Id)
    (honly : OnlyGlobalRole g u .controller)
    (h : eval g (.user u) target = true) :
    target.perm ∈
      ([ .global .canCreateWorker, .global .canListWorkers
       , .worker .canGet, .worker .canUpdate, .worker .canDelete, .worker .canDrain ] :
        List Permission) :=
  Proofs.controller_least_privilege g u target honly h

/-- A user holding only `egress_gateway` can only list actors globally, read
    actors and their egress policies, and mint actor JWTs and certificates. -/
theorem egress_gateway_least_privilege {Id : Type} [DecidableEq Id]
    (g : Graph Id) (u : Id) (target : CheckTarget Id)
    (honly : OnlyGlobalRole g u .egressGateway)
    (h : eval g (.user u) target = true) :
    target.perm ∈
      ([ .global .canListActors, .actor .canGet, .actor .canGetEgressPolicy
       , .actor .canMintActorJwt, .actor .canMintActorCertificate ] : List Permission) :=
  Proofs.egress_gateway_least_privilege g u target honly h

/-- In `Authorizer.Check`, a `principal.KindJWT` caller receives no contextual
    `systemPrincipals` grants, even if its ID matches a component SPIFFE ID. -/
theorem jwt_gets_no_system_grants {Id : Type} [DecidableEq Id]
    (g : Graph Id) (root uid : Id)
    (bootstrapOwners : List Id) (systemPrincipals : List (Id × GlobalRole)) :
    withContextualGrants g root bootstrapOwners systemPrincipals .jwt uid =
      withContextualGrants g root bootstrapOwners [] .jwt uid :=
  Proofs.jwt_gets_no_system_grants g root uid bootstrapOwners systemPrincipals

/-! ## Scope-cache soundness (`authorizer.go`, `authz_util.go`) -/

/-- For every `scopeOnly` permission, changing direct `actor` tuples,
    `scheduled_worker`, or `host_node` does not change the verdict. -/
theorem scope_only_independent_of_actor_edges {Id : Type} [DecidableEq Id]
    (g1 g2 : Graph Id) (p : Principal Id) (target : CheckTarget Id)
    (hsame : SameScopeGraph g1 g2)
    (hcls : scopeClass target.perm = .scopeOnly) :
    eval g1 p target = eval g2 p target :=
  Proofs.scope_only_independent_of_actor_edges g1 g2 p target hsame hcls

/-- For every `scopeOnly` actor relation, the synthetic scope probe and any
    actor with the same `parent_atespace` edges have the same verdict. -/
theorem actor_scope_only_probe_eq {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (probe aid : Id) (rel : ActorRel)
    (hcls : scopeClass (.actor rel) = .scopeOnly)
    (hparents : ∀ s, (probe, s) ∈ g.actorParentAtespace ↔ (aid, s) ∈ g.actorParentAtespace) :
    evalActor g p probe rel = evalActor g p aid rel :=
  Proofs.actor_scope_only_probe_eq g p probe aid rel hcls hparents

/-- For every probed actor relation (including `can_resume`, `can_suspend`, and
    `can_revert`), a positive check on a clean scope probe implies allow on any
    actor sharing its `parent_atespace` edges. -/
theorem actor_scope_probe_pos_implies_allow {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (probe aid : Id) (rel : ActorRel)
    (hmode : scopeCacheMode (.actor rel) = .probe)
    (hclean : NoActorDirectOn g probe)
    (hsub : ∀ s, (probe, s) ∈ g.actorParentAtespace → (aid, s) ∈ g.actorParentAtespace)
    (hallow : evalActor g p probe rel = true) :
    evalActor g p aid rel = true :=
  Proofs.actor_scope_probe_pos_implies_allow g p probe aid rel hmode hclean hsub hallow

/-- `Authorizer.Check`'s scope-probe path (returning allow on a positive probe
    and falling back to `checkRaw` on a negative probe when `exact = false`)
    matches direct `evalActor` for every actor relation. -/
theorem actor_scope_probe_with_fallback_eq {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (probe aid : Id) (rel : ActorRel)
    (hclean : NoActorDirectOn g probe)
    (hsub : ∀ s, (probe, s) ∈ g.actorParentAtespace → (aid, s) ∈ g.actorParentAtespace) :
    evalWithScopeProbe g p (.actor aid rel) (.actor probe rel) (scopeCacheMode (.actor rel)) =
      evalActor g p aid rel :=
  Proofs.actor_scope_probe_with_fallback_eq g p probe aid rel hclean hsub

/-- `Authorizer.Check`'s scope-probe path matches direct `evalWorker` for every
    `worker` relation when `wid` shares the probe's `parent_global` edges. -/
theorem worker_scope_probe_with_fallback_eq {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (probe wid : Id) (rel : WorkerRel)
    (hsub : ∀ gid, (probe, gid) ∈ g.workerParentGlobal → (wid, gid) ∈ g.workerParentGlobal) :
    evalWithScopeProbe g p (.worker wid rel) (.worker probe rel) (scopeCacheMode (.worker rel)) =
      evalWorker g p wid rel :=
  Proofs.worker_scope_probe_with_fallback_eq g p probe wid rel hsub

/-- `Authorizer.Check`'s scope-probe path matches direct `evalActorTemplate` for
    every `actor_template` relation when `tid` shares the probe's
    `parent_atespace` edges. -/
theorem actorTemplate_scope_probe_with_fallback_eq {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (probe tid : Id) (rel : ActorTemplateRel)
    (hsub : ∀ s, (probe, s) ∈ g.actorTemplateParentAtespace → (tid, s) ∈ g.actorTemplateParentAtespace) :
    evalWithScopeProbe g p (.actorTemplate tid rel) (.actorTemplate probe rel)
        (scopeCacheMode (.actorTemplate rel)) =
      evalActorTemplate g p tid rel :=
  Proofs.actorTemplate_scope_probe_with_fallback_eq g p probe tid rel hsub

/-- `Authorizer.Check`'s scope-probe path matches direct `evalTag` for every
    `tag` relation when `tid` shares the probe's `parent_atespace` edges. -/
theorem tag_scope_probe_with_fallback_eq {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (probe tid : Id) (rel : TagRel)
    (hsub : ∀ s, (probe, s) ∈ g.tagParentAtespace → (tid, s) ∈ g.tagParentAtespace) :
    evalWithScopeProbe g p (.tag tid rel) (.tag probe rel) (scopeCacheMode (.tag rel)) =
      evalTag g p tid rel :=
  Proofs.tag_scope_probe_with_fallback_eq g p probe tid rel hsub

/-- `allObjTypes` lists every constructor of `ObjType`. -/
theorem allObjTypes_complete (t : ObjType) : t ∈ allObjTypes :=
  Proofs.allObjTypes_complete t

/-- `allPermissions` lists every constructor of `Permission`. -/
theorem allPermissions_complete (perm : Permission) : perm ∈ allPermissions :=
  Proofs.allPermissions_complete perm

/-- `scopeCacheMode` maps every node-scoped permission to `.bypass`. -/
theorem scope_cache_mode_bypasses_node_scoped (perm : Permission)
    (h : scopeClass perm = .perObjectNode) :
    scopeCacheMode perm = .bypass :=
  Proofs.scope_cache_mode_bypasses_node_scoped perm h

/-- Every permission cached with `exact = true` (where a negative hit returns
    `PermissionDenied` without fallback) is `scopeOnly`. -/
theorem scope_cache_mode_exact_is_scope_only (perm : Permission)
    (h : scopeCacheMode perm = .exact) :
    scopeClass perm = .scopeOnly :=
  Proofs.scope_cache_mode_exact_is_scope_only perm h

/-- `scopeCanonicalObject` returns `none` for every `(objectType, relation)`
    flagged by `isNonScopeCacheable`. -/
theorem scopeCanonicalObject_bypasses_non_scope_cacheable
    (objectType id relation object : String)
    (hcut : cutFirst object ':' = some (objectType, id))
    (hex : isNonScopeCacheable objectType relation = true) :
    scopeCanonicalObject relation object = none :=
  Proofs.scopeCanonicalObject_bypasses_non_scope_cacheable objectType id relation object hcut hex

/-- Whenever `scopeCanonicalObject` returns `some (scopeObj, exact)` for an
    object of type `perm.objType`, `exact` matches `scopeCacheMode perm`. -/
theorem scopeCanonicalObject_matches_mode
    (perm : Permission) (id object scopeObj : String) (exact : Bool)
    (hcut : cutFirst object ':' = some (perm.objType.name, id))
    (hcanon : scopeCanonicalObject perm.relName object = some (scopeObj, exact)) :
    scopeCacheMode perm = if exact then .exact else .probe :=
  Proofs.scopeCanonicalObject_matches_mode perm id object scopeObj exact hcut hcanon

/-- Every node-scoped permission bypasses `scopeCanonicalObject` (returns
    `none`). -/
theorem scopeCanonicalObject_bypasses_node_scoped
    (perm : Permission) (id object : String)
    (hcut : cutFirst object ':' = some (perm.objType.name, id))
    (hcls : scopeClass perm = .perObjectNode) :
    scopeCanonicalObject perm.relName object = none :=
  Proofs.scopeCanonicalObject_bypasses_node_scoped perm id object hcut hcls

/-- A negative scope probe on `actor#can_resume` does not imply deny: a direct
    `[user]` tuple on the target actor still allows it. -/
theorem actor_scope_probe_neg_not_deny_resume :
    ∃ (g : Graph Nat) (p : Principal Nat) (probe aid : Nat),
      NoActorDirectOn g probe
        ∧ (∃ s, (aid, s) ∈ g.actorParentAtespace)
        ∧ (∀ s, (probe, s) ∈ g.actorParentAtespace ↔ (aid, s) ∈ g.actorParentAtespace)
        ∧ evalActor g p probe .canResume = false
        ∧ evalActor g p aid .canResume = true :=
  Proofs.actor_scope_probe_neg_not_deny_resume

/-- A negative scope probe on `actor#can_suspend` does not imply deny: a direct
    `[user]` tuple on the target actor still allows it. -/
theorem actor_scope_probe_neg_not_deny_suspend :
    ∃ (g : Graph Nat) (p : Principal Nat) (probe aid : Nat),
      NoActorDirectOn g probe
        ∧ (∃ s, (aid, s) ∈ g.actorParentAtespace)
        ∧ (∀ s, (probe, s) ∈ g.actorParentAtespace ↔ (aid, s) ∈ g.actorParentAtespace)
        ∧ evalActor g p probe .canSuspend = false
        ∧ evalActor g p aid .canSuspend = true :=
  Proofs.actor_scope_probe_neg_not_deny_suspend

/-- A negative scope probe on `actor#can_revert` does not imply deny: a direct
    `[user]` tuple on the target actor still allows it. -/
theorem actor_scope_probe_neg_not_deny_revert :
    ∃ (g : Graph Nat) (p : Principal Nat) (probe aid : Nat),
      NoActorDirectOn g probe
        ∧ (∃ s, (aid, s) ∈ g.actorParentAtespace)
        ∧ (∀ s, (probe, s) ∈ g.actorParentAtespace ↔ (aid, s) ∈ g.actorParentAtespace)
        ∧ evalActor g p probe .canRevert = false
        ∧ evalActor g p aid .canRevert = true :=
  Proofs.actor_scope_probe_neg_not_deny_revert

/-- `splitCacheTTL` partitions `total` exactly into `scopeTTL + iteratorTTL`. -/
theorem splitCacheTTL_sum (total : Nat) :
    (splitCacheTTL total).1 + (splitCacheTTL total).2 = total :=
  Proofs.splitCacheTTL_sum total

/-- Standalone `Nat` bound: when an iterator entry's TTL is anchored at `readAt`
    and a scope probe runs before it expires, any `scopeGet` hit occurs strictly
    before `readAt + total`.
    Scope: covers `scopeGet` hits only; it is not connected to `CheckCacheState`
    and does not model coalesced `Authorizer.checkScopeSingleflight` waiters or
    flush-time iterator TTL anchoring at `Stop()`. -/
theorem splitCacheTTL_peer_bound (total readAt probeAt now : Nat)
    (hprobe : probeAt < readAt + (splitCacheTTL total).2)
    (hnow : now < probeAt + (splitCacheTTL total).1) :
    now < readAt + total :=
  Proofs.splitCacheTTL_peer_bound total readAt probeAt now hprobe hnow

/-! ## `checkCache` invalidation (`check_cache.go`) -/

/-- Immediately after `checkCache.Invalidate`, every key reads as absent in
    both `checkCache.Get` and `Authorizer.getScopeDecision`. -/
theorem checkCache_invalidate_clears_all {K : Type} [DecidableEq K]
    (acts : List (CacheAction K)) (k : K) :
    let s := cacheInvalidate (runCache (initCache K) acts)
    cacheGet s k = none ∧ scopeGet s k = none :=
  Proofs.checkCache_invalidate_clears_all acts k

/-- Across any trace of guarded actions (iterator entries with read-start
    `LastModified`, even racing between `Set`'s check and `lru.Set`, plus the
    hypothetical read-generation-guarded `finishSetReadGen` and
    `putScopeDecision`), every hit in `checkCache.Get` and
    `Authorizer.getScopeDecision` reflects the current `policyVersion`.
    Scope: assumes atomic post-commit `InvalidateCache()` on every committed
    mutation (including ambiguous commit outcomes; the window between commit and
    `InvalidateCache()` is not modeled) and lazy read-start `LastModified`
    (true for PostgreSQL's `sqlcommon.NewSQLTupleIterator`).
    `finishSetReadGen` is a hypothetical alternative not in `check_cache.go`,
    `CachedEntry` omits TTL, and `Authorizer.checkScopeSingleflight` is not
    modeled. -/
theorem checkCache_guarded_sound {K : Type} [DecidableEq K]
    (acts : List (CacheAction K))
    (hg : ∀ a ∈ acts, a.isGuarded = true) (k : K) :
    let s := runCache (initCache K) acts
    (∀ v, cacheGet s k = some v → v.policyVersion = s.policyVersion)
      ∧ (∀ pv allowed, scopeGet s k = some (pv, allowed) → pv = s.policyVersion) :=
  Proofs.checkCache_guarded_sound acts hg k

/-- Counterexample: `checkCache.Set` stamps non-iterator entries with
    `Set`-time `generation`, and `isStaleIteratorEntry` returns `false` for
    them. A read started before `Invalidate` that calls `Set` afterward is
    served by `Get` with a stale `policyVersion`. -/
theorem checkCache_other_set_after_invalidate_stale :
    ∃ (acts : List (CacheAction Nat)) (v : CacheValue),
      .mutateWithoutInvalidate ∉ acts
        ∧ .mutateAndInvalidate ∈ acts
        ∧ (∃ rid, .finishSetOther rid ∈ acts)
        ∧ let s := runCache (initCache Nat) acts
          cacheGet s 0 = some v ∧ v.payload = true ∧ v.policyVersion < s.policyVersion :=
  Proofs.checkCache_other_set_after_invalidate_stale

/-- Counterexample: if a policy mutation commits without calling
    `PolicyManager.InvalidateCache`, `Authorizer.getScopeDecision` continues
    serving a stale `allow` until TTL expiry. -/
theorem checkCache_missing_invalidate_stale :
    ∃ (acts : List (CacheAction Nat)) (pv : Nat),
      .mutateWithoutInvalidate ∈ acts
        ∧ (∀ rid, .finishSetOther rid ∉ acts)
        ∧ let s := runCache (initCache Nat) acts
          scopeGet s 0 = some (pv, true) ∧ pv < s.policyVersion :=
  Proofs.checkCache_missing_invalidate_stale

/-! ## `atelet` node-scoped interceptor (`atelet.go`, `interceptor.go`) -/

/-- The `atelet` interceptor branch allows a call iff the RPC declares
    `ateletOnNode`, `AteletAuthorizer` is non-nil, the caller authenticated
    over mTLS as the configured `atelet` SPIFFE ID, certificate authentication
    succeeded for `nodeName`, the actor reference is valid, the locator did not
    error, and `nodeName` hosts the actor. -/
theorem atelet_allow_iff {Id : Type} [DecidableEq Id] (inp : AteletInput Id) :
    evalAtelet inp = .allow ↔
      inp.ruleAteletByNode = true
        ∧ ∃ sid nodeName,
            inp.configuredSpiffeID = some sid
              ∧ inp.caller = some (sid, .mtls)
              ∧ inp.certAuth = .ok nodeName
              ∧ inp.validActorRef = true
              ∧ inp.locatorErr = false
              ∧ inp.actorHost = some nodeName :=
  Proofs.atelet_allow_iff inp

/-- A `principal.KindJWT` caller is never authorized by node; it always
    delegates to OpenFGA, even when its ID equals `atelet`'s SPIFFE ID. -/
theorem atelet_jwt_delegates_to_openfga {Id : Type} [DecidableEq Id]
    (inp : AteletInput Id) (cid : Id)
    (h : inp.caller = some (cid, .jwt)) :
    evalAtelet inp = .delegateToOpenFGA :=
  Proofs.atelet_jwt_delegates_to_openfga inp cid h

/-- Refusal does not leak actor existence: an unscheduled or missing actor and
    an actor hosted on another node produce the same `AteletDecision`. -/
theorem atelet_refusal_hides_existence {Id : Type} [DecidableEq Id]
    (inp : AteletInput Id) (nodeName otherNode : Id)
    (hcert : inp.certAuth = .ok nodeName)
    (hne : otherNode ≠ nodeName) :
    evalAtelet { inp with actorHost := none } =
      evalAtelet { inp with actorHost := some otherNode } :=
  Proofs.atelet_refusal_hides_existence inp nodeName otherNode hcert hne

/-- An `atelet` whose certificate names `nodeName` is never allowed when the
    actor is not hosted on `nodeName`. -/
theorem atelet_non_hosting_never_allows {Id : Type} [DecidableEq Id]
    (inp : AteletInput Id) (nodeName : Id)
    (hcert : inp.certAuth = .ok nodeName)
    (hnot : inp.actorHost ≠ some nodeName) :
    evalAtelet inp ≠ .allow :=
  Proofs.atelet_non_hosting_never_allows inp nodeName hcert hnot

/-! ## Non-vacuity witnesses -/

/-- Witness for `cross_atespace_isolation`: an owner of `a1` can delete an actor
    in `a1` and is denied reading an actor in `a2`. -/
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
        ∧ eval g (.user u) (.actor act2 .canGet) = false :=
  Proofs.witness_cross_atespace_allow_and_deny

/-- Witness showing a `global` and `atespace` `owner` of the actor's parent
    chain is denied actor JWT and certificate minting, while a user holding only
    `egress_gateway` is allowed both. -/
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
  Proofs.witness_owner_denied_and_egress_allowed_mint

/-- Witness showing the hosting `node` can mint a worker actor credential,
    while another `node` and a `global` `owner` `user` on the actor's parent
    `global` are denied. -/
theorem witness_worker_cred_mint_allow_and_deny :
    ∃ (g : Graph Nat) (hostNode otherNode owner aid gid : Nat),
      isGlobalOwner g (.user owner) gid = true
        ∧ (∃ space, (aid, space) ∈ g.actorParentAtespace ∧ (space, gid) ∈ g.atespaceParentGlobal)
        ∧ evalActor g (.node hostNode) aid .canMintWorkerActorCredential = true
        ∧ evalActor g (.node otherNode) aid .canMintWorkerActorCredential = false
        ∧ evalActor g (.user owner) aid .canMintWorkerActorCredential = false :=
  Proofs.witness_worker_cred_mint_allow_and_deny

/-- Witness showing `api_server_sidecar`, `ingress_router`, `controller`, and
    `egress_gateway` each have both an allowed and a denied check under
    `OnlyGlobalRole`. -/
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
        ∧ eval g (.user egress) (.actor aid .canUpdate) = false :=
  Proofs.witness_system_roles_allow_and_deny

/-- Witness showing both an allowed and a denied clean scope probe on
    `actor#can_resume`. -/
theorem witness_scope_probe_allow_and_deny :
    ∃ (g : Graph Nat) (owner outsider probe aid : Nat),
      NoActorDirectOn g probe
        ∧ (∀ s, (probe, s) ∈ g.actorParentAtespace → (aid, s) ∈ g.actorParentAtespace)
        ∧ evalActor g (.user owner) probe .canResume = true
        ∧ evalActor g (.user owner) aid .canResume = true
        ∧ evalActor g (.user outsider) probe .canResume = false
        ∧ evalActor g (.user outsider) aid .canResume = false :=
  Proofs.witness_scope_probe_allow_and_deny

/-- Witness for `checkCache_guarded_sound`: after `Invalidate` and a racy stale
    iterator flush (stored in `entries` at the current generation with an older
    `policyVersion`, yet rejected by `cacheGet`), a later read hits both
    `checkCache.Get` and `scopeGet` at the new positive `policyVersion`. -/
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
            ∧ scopeGet s 0 = some (s.policyVersion, false) :=
  Proofs.witness_checkCache_fresh_hit_after_invalidate

/-- Witness showing `evalAtelet` returns `.allow` on the hosting node and
    `.notFound` on both another node and a missing actor. -/
theorem witness_atelet_allow_and_not_found :
    ∃ (inp : AteletInput Nat),
      evalAtelet inp = .allow
        ∧ evalAtelet { inp with actorHost := some 2 } = .notFound
        ∧ evalAtelet { inp with actorHost := none } = .notFound :=
  Proofs.witness_atelet_allow_and_not_found

end SubstrateFormal.Authz.Spec
