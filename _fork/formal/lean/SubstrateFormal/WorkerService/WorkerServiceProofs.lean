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

import SubstrateFormal.WorkerService.WorkerServiceModel

/-!
# WorkerService proofs

Proofs of the theorems exposed in `WorkerServiceSpec.lean`.
-/

namespace SubstrateFormal.WorkerService.Proofs

open SubstrateFormal.WorkerService

/-! ## Catalog completeness -/

theorem allWorkerRPCs_complete (r : WorkerRPC) : r ∈ allWorkerRPCs := by
  cases r <;> simp [allWorkerRPCs]

theorem allWorkerRPCs_length : allWorkerRPCs.length = 8 := rfl

theorem allWorkerRPCs_nodup : allWorkerRPCs.Nodup := by
  decide

theorem allActorStates_complete (s : ActorState) : s ∈ allActorStates := by
  cases s <;> simp [allActorStates]

theorem allActorStates_length : allActorStates.length = 8 := rfl

theorem allActorStates_nodup : allActorStates.Nodup := by
  decide

theorem isTransferState_iff_mem (s : ActorState) :
    isTransferState s = true ↔ s ∈ transferStates := by
  cases s <;> simp [isTransferState, transferStates]

/-! ## `ateletauth.Authenticate` and `PodIdentity` -/

theorem validatePodIdentity_some_iff {Id : Type}
    (raw : PodIdentityRaw Id) (pid : PodIdentity Id) :
    validatePodIdentity raw = some pid ↔
      raw.ns = some pid.ns
        ∧ raw.serviceAccountName = some pid.serviceAccountName
        ∧ raw.serviceAccountUID = some pid.serviceAccountUID
        ∧ raw.podName = some pid.podName
        ∧ raw.podUID = some pid.podUID
        ∧ raw.nodeName = some pid.nodeName
        ∧ raw.nodeUID = some pid.nodeUID := by
  cases raw with
  | mk ns sa saUID pod podUID node nodeUID =>
    cases pid with
    | mk pns psa psaUID ppod ppodUID pnode pnodeUID =>
      cases ns <;> cases sa <;> cases saUID <;> cases pod <;>
        cases podUID <;> cases node <;> cases nodeUID <;>
        simp [validatePodIdentity]

theorem parsePodIdentity_empty_node_invalid {Id : Type}
    (raw : PodIdentityRaw Id) (h : raw.nodeName = none) :
    parsePodIdentity [.decoded raw] = .invalid := by
  cases raw with
  | mk ns sa saUID pod podUID node nodeUID =>
    simp only at h
    subst h
    cases ns <;> cases sa <;> cases saUID <;> cases pod <;>
      cases podUID <;> cases nodeUID <;>
      rfl

theorem parsePodIdentity_duplicate_invalid {Id : Type}
    (e1 e2 : PodIdExt Id) (rest : List (PodIdExt Id)) :
    parsePodIdentity (e1 :: e2 :: rest) = .invalid := by
  cases e1 <;> rfl

theorem auth_ok_iff {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (caller : Caller Id) :
    authenticate expected ctx = .ok caller ↔
      ∃ sid cert pid,
        expected = some sid
          ∧ ctx.transport = .tlsCert cert
          ∧ cert.verified = true
          ∧ cert.isCA = false
          ∧ cert.uris = [some sid]
          ∧ parsePodIdentity cert.podIdExts = .ok pid
          ∧ caller = ⟨pid.podName, pid.nodeName⟩ := by
  constructor
  · intro h
    unfold authenticate at h
    cases ht : ctx.transport with
    | noPeer | nonTLS | tlsNoCert => simp [ht] at h
    | tlsCert cert =>
      simp only [ht] at h
      cases hv : cert.verified with
      | false => simp [hv] at h
      | true =>
        simp only [hv, Bool.not_true, Bool.false_eq_true, ↓reduceIte] at h
        cases expected with
        | none => simp at h
        | some sid =>
          simp only at h
          cases hca : cert.isCA with
          | true => simp [hca] at h
          | false =>
            simp only [hca, Bool.false_eq_true, ↓reduceIte] at h
            by_cases hu : cert.uris = [some sid]
            · simp only [hu, decide_true, ↓reduceIte] at h
              cases hp : parsePodIdentity cert.podIdExts with
              | missing | invalid => simp [hp] at h
              | ok pid =>
                simp only [hp, AuthResult.ok.injEq] at h
                exact ⟨sid, cert, pid, rfl, rfl, hv, hca, hu, hp, h.symm⟩
            · simp [hu] at h
  · rintro ⟨sid, cert, pid, rfl, ht, hv, hca, hu, hp, rfl⟩
    simp [authenticate, ht, hv, hca, hu, hp]

theorem auth_ignores_bearer_jwt {Id : Type} [DecidableEq Id]
    (expected : Option Id) (t : PeerTransport Id) (j1 j2 : Option Id) :
    authenticate expected ⟨t, j1⟩ = authenticate expected ⟨t, j2⟩ := by
  rfl

theorem auth_no_client_cert_unauthenticated {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id)
    (h : ctx.transport.hasClientCert = false) :
    authenticate expected ctx = .unauthenticated := by
  cases ht : ctx.transport <;> simp_all [PeerTransport.hasClientCert, authenticate]

theorem auth_unverified_cert_unauthenticated {Id : Type} [DecidableEq Id]
    (expected : Option Id) (cert : LeafCert Id) (jwt : Option Id)
    (h : cert.verified = false) :
    authenticate expected ⟨.tlsCert cert, jwt⟩ = .unauthenticated := by
  simp [authenticate, h]

theorem auth_unconfigured_denies {Id : Type} [DecidableEq Id]
    (cert : LeafCert Id) (jwt : Option Id) (hv : cert.verified = true) :
    authenticate none ⟨.tlsCert cert, jwt⟩ = .permissionDenied := by
  simp [authenticate, hv]

theorem auth_wrong_spiffe_denied {Id : Type} [DecidableEq Id]
    (sid : Id) (cert : LeafCert Id) (jwt : Option Id)
    (hv : cert.verified = true) (hne : cert.uris ≠ [some sid]) :
    authenticate (some sid) ⟨.tlsCert cert, jwt⟩ = .permissionDenied := by
  cases hca : cert.isCA <;> simp [authenticate, hv, hca, hne]

theorem auth_ca_cert_denied {Id : Type} [DecidableEq Id]
    (sid : Id) (cert : LeafCert Id) (jwt : Option Id)
    (hv : cert.verified = true) (hca : cert.isCA = true) :
    authenticate (some sid) ⟨.tlsCert cert, jwt⟩ = .permissionDenied := by
  simp [authenticate, hv, hca]

theorem auth_empty_node_denied {Id : Type} [DecidableEq Id]
    (sid : Id) (cert : LeafCert Id) (raw : PodIdentityRaw Id) (jwt : Option Id)
    (hv : cert.verified = true)
    (hexts : cert.podIdExts = [.decoded raw])
    (hnode : raw.nodeName = none) :
    authenticate (some sid) ⟨.tlsCert cert, jwt⟩ = .permissionDenied := by
  have hp := parsePodIdentity_empty_node_invalid raw hnode
  cases hca : cert.isCA <;> by_cases hu : cert.uris = [some sid] <;>
    simp [authenticate, hv, hca, hu, hexts, hp]

theorem auth_bad_pod_identity_denied {Id : Type} [DecidableEq Id]
    (sid : Id) (cert : LeafCert Id) (jwt : Option Id)
    (hv : cert.verified = true)
    (hbad : ∀ pid, parsePodIdentity cert.podIdExts ≠ .ok pid) :
    authenticate (some sid) ⟨.tlsCert cert, jwt⟩ = .permissionDenied := by
  cases hca : cert.isCA <;> by_cases hu : cert.uris = [some sid]
  · simp [authenticate, hv, hca, hu]
    cases hp : parsePodIdentity cert.podIdExts with
    | missing | invalid => rfl
    | ok pid => exact absurd hp (hbad pid)
  · simp [authenticate, hv, hca, hu]
  · simp [authenticate, hv, hca]
  · simp [authenticate, hv, hca]

/-! ## Hosting node (`hosting.go`) -/

theorem hostingNode_non_transfer_none {Id : Type}
    (a : ActorRecord Id) (h : isTransferState a.state = false) :
    hostingNode a = none := by
  simp [hostingNode, h]

theorem hostingNode_suspended_eq_assignedNode {Id : Type}
    (a : ActorRecord Id) (h : a.state = .suspended) :
    hostingNode a = a.assignedNode := by
  simp [hostingNode, isTransferState, h]

theorem hostingNode_active_eq_workerNode {Id : Type}
    (a : ActorRecord Id)
    (h : a.state = .resuming ∨ a.state = .running ∨ a.state = .suspending) :
    hostingNode a = assignedWorkerNode a := by
  rcases h with h | h | h <;> simp [hostingNode, isTransferState, h]

/-! ## Unified authentication and cross-node isolation across all 8 RPCs -/

theorem rpc_unauthenticated_denied {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (req : RPCRequest Id)
    (h : authenticate expected ctx = .unauthenticated) :
    evalRPC expected ctx req = .unauthenticated
      ∧ rpcMutatedOrMinted expected ctx req = false := by
  cases req <;>
    simp [evalRPC, rpcMutatedOrMinted, evalAcquireEpoch, evalRegisterWorker,
      evalSetSandboxRuntimes, evalReportCrashed, evalRequestSuspend,
      evalMintCert, evalMintJwt, evalReportSnapshotState, h]

theorem rpc_permission_denied {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (req : RPCRequest Id)
    (h : authenticate expected ctx = .permissionDenied) :
    evalRPC expected ctx req = .permissionDenied
      ∧ rpcMutatedOrMinted expected ctx req = false := by
  cases req <;>
    simp [evalRPC, rpcMutatedOrMinted, evalAcquireEpoch, evalRegisterWorker,
      evalSetSandboxRuntimes, evalReportCrashed, evalRequestSuspend,
      evalMintCert, evalMintJwt, evalReportSnapshotState, h]

theorem rpc_jwt_only_denied {Id : Type} [DecidableEq Id]
    (expected : Option Id) (t : PeerTransport Id) (jwtSub : Id) (req : RPCRequest Id)
    (h : t.hasClientCert = false) :
    evalRPC expected ⟨t, some jwtSub⟩ req = .unauthenticated
      ∧ rpcMutatedOrMinted expected ⟨t, some jwtSub⟩ req = false :=
  rpc_unauthenticated_denied expected ⟨t, some jwtSub⟩ req
    (auth_no_client_cert_unauthenticated expected ⟨t, some jwtSub⟩ h)

theorem rpc_anon_denied {Id : Type} [DecidableEq Id]
    (expected : Option Id) (req : RPCRequest Id) :
    evalRPC expected ⟨.noPeer, none⟩ req = .unauthenticated
      ∧ rpcMutatedOrMinted expected ⟨.noPeer, none⟩ req = false :=
  rpc_unauthenticated_denied expected ⟨.noPeer, none⟩ req rfl

theorem rpc_non_atelet_denied {Id : Type} [DecidableEq Id]
    (sid : Id) (cert : LeafCert Id) (jwt : Option Id) (req : RPCRequest Id)
    (hv : cert.verified = true) (hne : cert.uris ≠ [some sid]) :
    evalRPC (some sid) ⟨.tlsCert cert, jwt⟩ req = .permissionDenied
      ∧ rpcMutatedOrMinted (some sid) ⟨.tlsCert cert, jwt⟩ req = false :=
  rpc_permission_denied (some sid) ⟨.tlsCert cert, jwt⟩ req
    (auth_wrong_spiffe_denied sid cert jwt hv hne)

theorem rpc_ignores_bearer_jwt {Id : Type} [DecidableEq Id]
    (expected : Option Id) (t : PeerTransport Id) (j1 j2 : Option Id)
    (req : RPCRequest Id) :
    evalRPC expected ⟨t, j1⟩ req = evalRPC expected ⟨t, j2⟩ req := by
  have ha := auth_ignores_bearer_jwt expected t j1 j2
  cases req <;>
    simp only [evalRPC, evalAcquireEpoch, evalRegisterWorker,
      evalSetSandboxRuntimes, evalReportCrashed, evalRequestSuspend,
      evalMintCert, evalMintJwt, evalReportSnapshotState, ha]

private theorem workerOnCallerNode_ok_iff {Id : Type} [DecidableEq Id]
    (node : Id) (lk : Lookup (WorkerRecord Id)) (w : WorkerRecord Id) :
    workerOnCallerNode node lk = .ok w ↔
      lk = .found w ∧ w.nodeName = some node := by
  cases lk with
  | notFound | err => simp [workerOnCallerNode]
  | found w' =>
    by_cases hn : w'.nodeName = some node
    · simp [workerOnCallerNode, hn]
      rintro rfl; exact hn
    · simp [workerOnCallerNode, hn]
      rintro rfl h; exact hn h

private theorem authorizeHostedActor_ok_iff {Id : Type} [DecidableEq Id]
    (node wn uid : Id) (wlk : Lookup (WorkerRecord Id))
    (alk : Lookup (ActorRecord Id)) (a : ActorRecord Id) :
    authorizeHostedActor node wn uid wlk alk = .ok a ↔
      (∃ w, wlk = .found w ∧ w.nodeName = some node)
        ∧ alk = .found a ∧ a.uid = uid ∧ assignedWorker a = some wn := by
  unfold authorizeHostedActor
  cases hw : workerOnCallerNode node wlk with
  | error c =>
    simp only [reduceCtorEq, false_iff, not_and, forall_exists_index]
    rintro w ⟨h1, h2⟩ _ _ _
    have := (workerOnCallerNode_ok_iff node wlk w).mpr ⟨h1, h2⟩
    rw [hw] at this; cases this
  | ok w =>
    have ⟨hw1, hw2⟩ := (workerOnCallerNode_ok_iff node wlk w).mp hw
    cases alk with
    | notFound | err => simp
    | found a' =>
      by_cases hc : checkActorHostedBy a' wn uid = true
      · simp only [hc, ↓reduceIte, Except.ok.injEq, Lookup.found.injEq]
        simp only [checkActorHostedBy, Bool.and_eq_true, decide_eq_true_eq] at hc
        constructor
        · rintro rfl; exact ⟨⟨w, hw1, hw2⟩, rfl, hc.1, hc.2⟩
        · rintro ⟨_, rfl, _, _⟩; rfl
      · simp only [hc, Bool.false_eq_true, ↓reduceIte, reduceCtorEq, false_iff,
          Lookup.found.injEq, not_and]
        rintro _ rfl hu ha
        simp [checkActorHostedBy, hu, ha] at hc

private theorem loadReportedActor_ok_iff {Id : Type} [DecidableEq Id]
    (node uid : Id) (alk : Lookup (ActorRecord Id)) (a : ActorRecord Id) :
    loadReportedActor node uid alk = .ok a ↔
      alk = .found a ∧ a.uid = uid ∧ a.assignedNode = some node := by
  cases alk with
  | notFound | err => simp [loadReportedActor]
  | found a' =>
    unfold loadReportedActor actorOnNode
    by_cases hu : a'.uid = uid <;> by_cases hn : a'.assignedNode = some node <;>
      simp [hu, hn]
    · rintro rfl; exact ⟨hu, hn⟩
    · rintro rfl _ h; exact hn h
    · rintro rfl h _; exact hu h
    · rintro rfl h _; exact hu h

private theorem workerOnCallerNode_err_ne_ok {Id : Type} [DecidableEq Id]
    (node : Id) (lk : Lookup (WorkerRecord Id)) (e : Code)
    (h : workerOnCallerNode node lk = .error e) : e ≠ .ok := by
  cases lk with
  | notFound | err => simp [workerOnCallerNode] at h; subst h; decide
  | found w =>
    by_cases hn : w.nodeName = some node <;> simp [workerOnCallerNode, hn] at h
    subst h; decide

private theorem authorizeHostedActor_err_ne_ok {Id : Type} [DecidableEq Id]
    (node wn uid : Id) (wlk : Lookup (WorkerRecord Id))
    (alk : Lookup (ActorRecord Id)) (e : Code)
    (h : authorizeHostedActor node wn uid wlk alk = .error e) : e ≠ .ok := by
  unfold authorizeHostedActor at h
  cases hw : workerOnCallerNode node wlk with
  | error e' =>
    simp only [hw, Except.error.injEq] at h; subst h
    exact workerOnCallerNode_err_ne_ok node wlk e' hw
  | ok _ =>
    simp only [hw] at h
    cases alk with
    | notFound | err => simp at h; subst h; decide
    | found a =>
      by_cases hc : checkActorHostedBy a wn uid = true <;> simp [hc] at h
      subst h; decide

private theorem loadReportedActor_err_ne_ok {Id : Type} [DecidableEq Id]
    (node uid : Id) (alk : Lookup (ActorRecord Id)) (e : Code)
    (h : loadReportedActor node uid alk = .error e) : e ≠ .ok := by
  cases alk with
  | notFound | err => simp [loadReportedActor] at h; subst h; decide
  | found a =>
    by_cases hu : a.uid = uid
    · by_cases hn : actorOnNode a node = true <;> simp [loadReportedActor, hu, hn] at h
      subst h; decide
    · simp [loadReportedActor, hu] at h; subst h; decide

theorem rpc_ok_requires_auth_and_node {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (req : RPCRequest Id)
    (h : evalRPC expected ctx req = .ok) :
    ∃ c, authenticate expected ctx = .ok c ∧ AuthorizedOnNode c.nodeName req := by
  cases ha : authenticate expected ctx with
  | unauthenticated =>
    have := (rpc_unauthenticated_denied expected ctx req ha).1
    rw [this] at h; cases h
  | permissionDenied =>
    have := (rpc_permission_denied expected ctx req ha).1
    rw [this] at h; cases h
  | ok c =>
    refine ⟨c, rfl, ?_⟩
    cases req with
    | acquireWorkerEpoch inp =>
      simp only [evalRPC, evalAcquireEpoch, ha] at h
      split at h; · cases h
      cases hw : workerOnCallerNode c.nodeName inp.worker with
      | error e =>
        simp only [hw] at h
        exact absurd h (workerOnCallerNode_err_ne_ok _ _ _ hw)
      | ok w => exact ⟨w, (workerOnCallerNode_ok_iff _ _ _).mp hw⟩
    | registerWorker inp =>
      simp only [evalRPC, evalRegisterWorker, ha] at h
      split at h; · cases h
      cases hw : workerOnCallerNode c.nodeName inp.worker with
      | error e =>
        simp only [hw] at h
        exact absurd h (workerOnCallerNode_err_ne_ok _ _ _ hw)
      | ok w => exact ⟨w, (workerOnCallerNode_ok_iff _ _ _).mp hw⟩
    | setWorkerSandboxRuntimes inp =>
      simp only [evalRPC, evalSetSandboxRuntimes, ha] at h
      split at h; · cases h
      cases hw : workerOnCallerNode c.nodeName inp.worker with
      | error e =>
        simp only [hw] at h
        exact absurd h (workerOnCallerNode_err_ne_ok _ _ _ hw)
      | ok w => exact ⟨w, (workerOnCallerNode_ok_iff _ _ _).mp hw⟩
    | requestActorSuspend inp =>
      simp only [evalRPC, evalRequestSuspend, ha] at h
      split at h; · cases h
      cases hauth : authorizeHostedActor c.nodeName inp.reqWorker inp.reqActorUID
          inp.worker inp.actor with
      | error e =>
        simp only [hauth] at h
        exact absurd h (authorizeHostedActor_err_ne_ok _ _ _ _ _ _ hauth)
      | ok a =>
        rcases (authorizeHostedActor_ok_iff _ _ _ _ _ _).mp hauth with ⟨⟨w, hw1, hw2⟩, ha1, ha2, ha3⟩
        exact ⟨w, a, hw1, hw2, ha1, ha2, ha3⟩
    | reportActorCrashed inp =>
      simp only [evalRPC, evalReportCrashed, ha] at h
      split at h; · cases h
      cases hauth : authorizeHostedActor c.nodeName inp.reqWorker inp.reqActorUID
          inp.worker inp.actor with
      | error e =>
        simp only [hauth] at h
        exact absurd h (authorizeHostedActor_err_ne_ok _ _ _ _ _ _ hauth)
      | ok a =>
        rcases (authorizeHostedActor_ok_iff _ _ _ _ _ _).mp hauth with ⟨⟨w, hw1, hw2⟩, ha1, ha2, ha3⟩
        simp only [hauth] at h
        cases hl : inp.lease with
        | err => simp [hl] at h
        | conflict =>
          simp only [hl] at h
          cases hu : inp.underLeaseActor with
          | notFound | err => simp [hu] at h
          | found a2 =>
            simp only [hu] at h
            by_cases hc2 : checkActorHostedBy a2 inp.reqWorker inp.reqActorUID = true <;>
              simp [hc2] at h
        | acquired =>
          simp only [hl] at h
          cases hu : inp.underLeaseActor with
          | notFound | err => simp [hu] at h
          | found a2 =>
            simp only [hu] at h
            by_cases hc2 : checkActorHostedBy a2 inp.reqWorker inp.reqActorUID = true
            · simp only [checkActorHostedBy, Bool.and_eq_true, decide_eq_true_eq] at hc2
              exact ⟨w, a, a2, hw1, hw2, ha1, ha2, ha3, hu, hc2.1, hc2.2⟩
            · simp [hc2] at h
    | mintWorkerActorCertificate inp =>
      simp only [evalRPC, evalMintCert, ha] at h
      split at h; · cases h
      cases hact : inp.actor with
      | notFound | err => simp [hact] at h
      | found a =>
        simp only [hact] at h
        by_cases hn : checkActorOnNode a c.nodeName = true
        · simp only [hn, Bool.not_true, Bool.false_eq_true, ↓reduceIte] at h
          by_cases hs : a.state = .suspended
          · simp [hs] at h
          · simp only [hs, decide_false, Bool.false_eq_true, ↓reduceIte] at h
            cases haw : assignedWorker a with
            | none => simp [haw] at h
            | some rw =>
              simp only [haw] at h
              by_cases hrw : inp.reqWorker = some rw
              · simp only [checkActorOnNode, decide_eq_true_eq] at hn
                exact ⟨a, rw, hact, hn, hs, haw, hrw⟩
              · simp [hrw] at h
        · simp [hn] at h
    | mintWorkerActorJwt inp =>
      simp only [evalRPC, evalMintJwt, ha] at h
      split at h; · cases h
      cases hact : inp.actor with
      | notFound | err => simp [hact] at h
      | found a =>
        simp only [hact] at h
        by_cases hn : checkActorOnNode a c.nodeName = true
        · simp only [checkActorOnNode, decide_eq_true_eq] at hn
          exact ⟨a, hact, hn⟩
        · simp [hn] at h
    | reportActorSnapshotState inp =>
      simp only [evalRPC, evalReportSnapshotState, ha] at h
      split at h; · cases h
      cases h1 : loadReportedActor c.nodeName inp.reqActorUID inp.actor with
      | error e =>
        simp only [h1] at h
        exact absurd h (loadReportedActor_err_ne_ok _ _ _ _ h1)
      | ok a =>
        rcases (loadReportedActor_ok_iff _ _ _ _).mp h1 with ⟨ha1, ha2, ha3⟩
        simp only [h1] at h
        cases hl : inp.lease with
        | err => simp [hl] at h
        | conflict =>
          simp only [hl] at h
          cases h2 : loadReportedActor c.nodeName inp.reqActorUID inp.underLeaseActor with
          | ok _ => simp [h2] at h
          | error e =>
            simp only [h2] at h
            exact absurd h (loadReportedActor_err_ne_ok _ _ _ _ h2)
        | acquired =>
          simp only [hl] at h
          cases h2 : loadReportedActor c.nodeName inp.reqActorUID inp.underLeaseActor with
          | error e =>
            simp only [h2] at h
            exact absurd h (loadReportedActor_err_ne_ok _ _ _ _ h2)
          | ok a2 =>
            rcases (loadReportedActor_ok_iff _ _ _ _).mp h2 with ⟨hb1, hb2, hb3⟩
            exact ⟨a, a2, ha1, ha2, ha3, hb1, hb2, hb3⟩

theorem rpc_mutated_implies_ok {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (req : RPCRequest Id)
    (h : rpcMutatedOrMinted expected ctx req = true) :
    evalRPC expected ctx req = .ok := by
  cases req with
  | mintWorkerActorCertificate inp =>
    simpa [rpcMutatedOrMinted, evalRPC] using h
  | mintWorkerActorJwt inp =>
    simpa [rpcMutatedOrMinted, evalRPC] using h
  | acquireWorkerEpoch inp =>
    simp only [rpcMutatedOrMinted, evalRPC, evalAcquireEpoch] at h ⊢
    repeat (first | split at h | (dsimp only at h; contradiction))
    all_goals simp_all
  | registerWorker inp =>
    simp only [rpcMutatedOrMinted, evalRPC, evalRegisterWorker] at h ⊢
    repeat (first | split at h | (dsimp only at h; contradiction))
    all_goals simp_all
    split; · omega
    split; · omega
    rfl
  | setWorkerSandboxRuntimes inp =>
    simp only [rpcMutatedOrMinted, evalRPC, evalSetSandboxRuntimes] at h ⊢
    repeat (first | split at h | (dsimp only at h; contradiction))
    all_goals simp_all
  | requestActorSuspend inp =>
    simp only [rpcMutatedOrMinted, evalRPC, evalRequestSuspend] at h ⊢
    repeat (first | split at h | (dsimp only at h; contradiction))
    all_goals (first | (simp_all; done) | (cases hrc : inp.recheck <;> simp_all))
  | reportActorCrashed inp =>
    simp only [rpcMutatedOrMinted, evalRPC, evalReportCrashed] at h ⊢
    repeat (first | split at h | (dsimp only at h; contradiction))
    all_goals simp_all
  | reportActorSnapshotState inp =>
    simp only [rpcMutatedOrMinted, evalRPC, evalReportSnapshotState] at h ⊢
    repeat (first | split at h | (dsimp only at h; contradiction))
    all_goals (first | (simp_all; done) | (cases hap : inp.apply <;> cases hwr : inp.write <;> simp_all))

theorem rpc_cross_node_isolation {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (req : RPCRequest Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : ¬ AuthorizedOnNode c.nodeName req) :
    evalRPC expected ctx req ≠ .ok
      ∧ rpcMutatedOrMinted expected ctx req = false := by
  have hne : evalRPC expected ctx req ≠ .ok := by
    intro hok
    rcases rpc_ok_requires_auth_and_node expected ctx req hok with ⟨c', hc', hon⟩
    rw [hauth] at hc'
    cases hc'
    exact hnot hon
  refine ⟨hne, ?_⟩
  cases hm : rpcMutatedOrMinted expected ctx req with
  | false => rfl
  | true => exact absurd (rpc_mutated_implies_ok expected ctx req hm) hne

/-! ## `MintWorkerActorCertificate` and `MintWorkerActorJwt` -/

theorem mint_cert_ok_iff {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : MintCertInput Id) :
    evalMintCert expected ctx inp = .ok ↔
      ∃ c a rw,
        authenticate expected ctx = .ok c
          ∧ inp.reqValid = true
          ∧ inp.actor = .found a
          ∧ hostingNode a = some c.nodeName
          ∧ a.state ≠ .suspended
          ∧ assignedWorker a = some rw
          ∧ inp.reqWorker = some rw
          ∧ a.uid = inp.reqActorUID
          ∧ inp.csrValid = true
          ∧ inp.signOk = true := by
  constructor
  · intro h
    unfold evalMintCert at h
    cases ha : authenticate expected ctx with
    | unauthenticated | permissionDenied => simp [ha] at h
    | ok c =>
      simp only [ha] at h
      cases hrv : inp.reqValid with
      | false => simp [hrv] at h
      | true =>
        simp only [hrv, Bool.not_true, Bool.false_eq_true, ↓reduceIte] at h
        cases hact : inp.actor with
        | notFound | err => simp [hact] at h
        | found a =>
          simp only [hact] at h
          by_cases hn : hostingNode a = some c.nodeName
          · simp only [checkActorOnNode, hn, decide_true, Bool.not_true,
              Bool.false_eq_true, ↓reduceIte] at h
            by_cases hs : a.state = .suspended
            · simp [hs] at h
            · simp only [hs, decide_false, Bool.false_eq_true, ↓reduceIte] at h
              cases haw : assignedWorker a with
              | none => simp [haw] at h
              | some rw =>
                simp only [haw] at h
                by_cases hrw : inp.reqWorker = some rw
                · simp only [hrw, ne_eq, not_true_eq_false, decide_false,
                    Bool.false_eq_true, ↓reduceIte] at h
                  by_cases hu : a.uid = inp.reqActorUID
                  · simp only [hu, not_true_eq_false, decide_false,
                      Bool.false_eq_true, ↓reduceIte] at h
                    cases hcsr : inp.csrValid <;> cases hsig : inp.signOk <;>
                      simp [hcsr, hsig] at h
                    exact ⟨c, a, rw, rfl, rfl, rfl, hn, hs, haw, hrw, hu, rfl, rfl⟩
                  · simp [hu] at h
                · simp [hrw] at h
          · simp [checkActorOnNode, hn] at h
  · rintro ⟨c, a, rw, ha, hrv, hact, hn, hs, haw, hrw, hu, hcsr, hsig⟩
    simp [evalMintCert, checkActorOnNode, ha, hrv, hact, hn, hs, haw, hrw, hu, hcsr, hsig]

theorem mint_cert_hides_foreign_actor {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : MintCertInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : hostingNode a ≠ some c.nodeName) :
    evalMintCert expected ctx { inp with actor := .found a } =
      evalMintCert expected ctx { inp with actor := .notFound }
      ∧ (inp.reqValid = true →
          evalMintCert expected ctx { inp with actor := .found a } = .notFound) := by
  cases inp.reqValid <;>
    simp [evalMintCert, checkActorOnNode, hauth, hnot]

theorem mint_cert_hides_wrong_or_unassigned_worker {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : MintCertInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : ∀ rw, assignedWorker a = some rw → inp.reqWorker ≠ some rw) :
    evalMintCert expected ctx { inp with actor := .found a } =
      evalMintCert expected ctx { inp with actor := .notFound }
      ∧ (inp.reqValid = true →
          evalMintCert expected ctx { inp with actor := .found a } = .notFound) := by
  cases inp.reqValid with
  | false => simp [evalMintCert, hauth]
  | true =>
    by_cases hn : hostingNode a = some c.nodeName <;>
      by_cases hs : a.state = .suspended <;>
      cases haw : assignedWorker a with
      | none => simp [evalMintCert, checkActorOnNode, hauth, hn, hs, haw]
      | some rw =>
        have hne := hnot rw haw
        simp [evalMintCert, checkActorOnNode, hauth, hn, hs, haw, hne]

theorem mint_cert_suspended_denied {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : MintCertInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hs : a.state = .suspended) :
    evalMintCert expected ctx { inp with actor := .found a } =
      evalMintCert expected ctx { inp with actor := .notFound }
      ∧ (inp.reqValid = true →
          evalMintCert expected ctx { inp with actor := .found a } = .notFound) := by
  cases inp.reqValid <;> by_cases hn : hostingNode a = some c.nodeName <;>
    simp [evalMintCert, checkActorOnNode, hauth, hn, hs]

theorem mint_cert_stale_uid_aborted_only_for_assigned {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : MintCertInput Id)
    (h : evalMintCert expected ctx inp = .aborted) :
    ∃ c a rw,
      authenticate expected ctx = .ok c
        ∧ inp.actor = .found a
        ∧ hostingNode a = some c.nodeName
        ∧ a.state ≠ .suspended
        ∧ assignedWorker a = some rw
        ∧ inp.reqWorker = some rw
        ∧ a.uid ≠ inp.reqActorUID := by
  unfold evalMintCert at h
  cases ha : authenticate expected ctx with
  | unauthenticated | permissionDenied => simp [ha] at h
  | ok c =>
    simp only [ha] at h
    cases hrv : inp.reqValid with
    | false => simp [hrv] at h
    | true =>
      simp only [hrv, Bool.not_true, Bool.false_eq_true, ↓reduceIte] at h
      cases hact : inp.actor with
      | notFound | err => simp [hact] at h
      | found a =>
        simp only [hact] at h
        by_cases hn : hostingNode a = some c.nodeName
        · simp only [checkActorOnNode, hn, decide_true, Bool.not_true,
            Bool.false_eq_true, ↓reduceIte] at h
          by_cases hs : a.state = .suspended
          · simp [hs] at h
          · simp only [hs, decide_false, Bool.false_eq_true, ↓reduceIte] at h
            cases haw : assignedWorker a with
            | none => simp [haw] at h
            | some rw =>
              simp only [haw] at h
              by_cases hrw : inp.reqWorker = some rw
              · simp only [hrw, ne_eq, not_true_eq_false, decide_false,
                  Bool.false_eq_true, ↓reduceIte] at h
                by_cases hu : a.uid = inp.reqActorUID
                · cases hcsr : inp.csrValid <;> cases hsig : inp.signOk <;>
                    simp [hu, hcsr, hsig] at h
                · exact ⟨c, a, rw, rfl, rfl, hn, hs, haw, hrw, hu⟩
              · simp [hrw] at h
        · simp [checkActorOnNode, hn] at h

theorem mint_jwt_ok_iff {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : MintJwtInput Id) :
    evalMintJwt expected ctx inp = .ok ↔
      ∃ c a,
        authenticate expected ctx = .ok c
          ∧ inp.reqValid = true
          ∧ inp.actor = .found a
          ∧ hostingNode a = some c.nodeName
          ∧ a.uid = inp.reqActorUID
          ∧ inp.signOk = true := by
  constructor
  · intro h
    unfold evalMintJwt at h
    cases ha : authenticate expected ctx with
    | unauthenticated | permissionDenied => simp [ha] at h
    | ok c =>
      simp only [ha] at h
      cases hrv : inp.reqValid with
      | false => simp [hrv] at h
      | true =>
        simp only [hrv, Bool.not_true, Bool.false_eq_true, ↓reduceIte] at h
        cases hact : inp.actor with
        | notFound | err => simp [hact] at h
        | found a =>
          simp only [hact] at h
          by_cases hn : hostingNode a = some c.nodeName
          · simp only [checkActorOnNode, hn, decide_true, Bool.not_true,
              Bool.false_eq_true, ↓reduceIte] at h
            by_cases hu : a.uid = inp.reqActorUID
            · cases hsig : inp.signOk <;> simp [hu, hsig] at h
              exact ⟨c, a, rfl, rfl, rfl, hn, hu, rfl⟩
            · simp [hu] at h
          · simp [checkActorOnNode, hn] at h
  · rintro ⟨c, a, ha, hrv, hact, hn, hu, hsig⟩
    simp [evalMintJwt, checkActorOnNode, ha, hrv, hact, hn, hu, hsig]

theorem mint_jwt_hides_foreign_actor {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : MintJwtInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : hostingNode a ≠ some c.nodeName) :
    evalMintJwt expected ctx { inp with actor := .found a } =
      evalMintJwt expected ctx { inp with actor := .notFound }
      ∧ (inp.reqValid = true →
          evalMintJwt expected ctx { inp with actor := .found a } = .notFound) := by
  cases inp.reqValid <;>
    simp [evalMintJwt, checkActorOnNode, hauth, hnot]

theorem mint_jwt_stale_uid_aborted_only_for_host {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : MintJwtInput Id)
    (h : evalMintJwt expected ctx inp = .aborted) :
    ∃ c a,
      authenticate expected ctx = .ok c
        ∧ inp.actor = .found a
        ∧ hostingNode a = some c.nodeName
        ∧ a.uid ≠ inp.reqActorUID := by
  unfold evalMintJwt at h
  cases ha : authenticate expected ctx with
  | unauthenticated | permissionDenied => simp [ha] at h
  | ok c =>
    simp only [ha] at h
    cases hrv : inp.reqValid with
    | false => simp [hrv] at h
    | true =>
      simp only [hrv, Bool.not_true, Bool.false_eq_true, ↓reduceIte] at h
      cases hact : inp.actor with
      | notFound | err => simp [hact] at h
      | found a =>
        simp only [hact] at h
        by_cases hn : hostingNode a = some c.nodeName
        · simp only [checkActorOnNode, hn, decide_true, Bool.not_true,
            Bool.false_eq_true, ↓reduceIte] at h
          by_cases hu : a.uid = inp.reqActorUID
          · cases hsig : inp.signOk <;> simp [hu, hsig] at h
          · exact ⟨c, a, rfl, rfl, hn, hu⟩
        · simp [checkActorOnNode, hn] at h

theorem mint_jwt_non_transfer_denied {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : MintJwtInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hrv : inp.reqValid = true)
    (hst : isTransferState a.state = false) :
    evalMintJwt expected ctx { inp with actor := .found a } = .notFound := by
  have hn : hostingNode a ≠ some c.nodeName := by
    simp [hostingNode_non_transfer_none a hst]
  exact (mint_jwt_hides_foreign_actor expected ctx c inp a hauth hn).2 hrv

theorem buildWorkerJwtClaims_bound {Id : Type}
    (issuer : Id) (a : ActorRecord Id) (caller : Caller Id)
    (audiences : List Id) (iat : Nat) :
    let cl := buildWorkerJwtClaims issuer a caller audiences iat
    cl.kind = .workerForActor
      ∧ cl.kind ≠ .actor
      ∧ cl.issuer = issuer
      ∧ cl.audiences = audiences
      ∧ cl.node = caller.nodeName
      ∧ cl.actorUID = a.uid
      ∧ cl.exp = iat + workerActorJWTLifetimeSec
      ∧ cl.nbf ≤ cl.iat
      ∧ (workerActorJWTClockSkewSec ≤ iat →
          cl.nbf + workerActorJWTClockSkewSec = iat) := by
  exact ⟨rfl, (fun h => by cases h), rfl, rfl, rfl, rfl, rfl, Nat.sub_le _ _, Nat.sub_add_cancel⟩

/-! ## Existence hiding on worker and lifecycle RPCs -/

theorem acquire_hides_foreign_worker {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : AcquireInput Id) (w : WorkerRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : w.nodeName ≠ some c.nodeName) :
    (evalAcquireEpoch expected ctx { inp with worker := .found w }).code =
      (evalAcquireEpoch expected ctx { inp with worker := .notFound }).code
      ∧ (evalAcquireEpoch expected ctx { inp with worker := .found w }).wrote = false
      ∧ (inp.reqValid = true →
          (evalAcquireEpoch expected ctx { inp with worker := .found w }).code = .notFound) := by
  cases inp.reqValid <;>
    simp [evalAcquireEpoch, workerOnCallerNode, hauth, hnot]

theorem register_hides_foreign_worker {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : RegisterInput Id) (w : WorkerRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : w.nodeName ≠ some c.nodeName) :
    (evalRegisterWorker expected ctx { inp with worker := .found w }).code =
      (evalRegisterWorker expected ctx { inp with worker := .notFound }).code
      ∧ (evalRegisterWorker expected ctx { inp with worker := .found w }).wrote = false
      ∧ (inp.reqValid = true → inp.epoch ≠ 0 → inp.ips.isEmpty = false →
          (evalRegisterWorker expected ctx { inp with worker := .found w }).code = .notFound) := by
  by_cases hbad : (!inp.reqValid || decide (inp.epoch = 0) || inp.ips.isEmpty) = true
  · simp only [evalRegisterWorker, hauth, hbad, ↓reduceIte, true_and]
    intro hrv hep hips
    simp [hrv, hep, hips] at hbad
  · simp [evalRegisterWorker, workerOnCallerNode, hauth, hbad, hnot]

theorem set_runtimes_hides_foreign_worker {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : SetRuntimesInput Id) (w : WorkerRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : w.nodeName ≠ some c.nodeName) :
    (evalSetSandboxRuntimes expected ctx { inp with worker := .found w }).code =
      (evalSetSandboxRuntimes expected ctx { inp with worker := .notFound }).code
      ∧ (evalSetSandboxRuntimes expected ctx { inp with worker := .found w }).wrote = false
      ∧ (inp.reqValid = true → inp.epoch ≠ 0 → inp.classes.length = 1 →
          (evalSetSandboxRuntimes expected ctx { inp with worker := .found w }).code = .notFound) := by
  by_cases hbad : (!inp.reqValid || decide (inp.epoch = 0) || decide (inp.classes.length ≠ 1)) = true
  · simp only [evalSetSandboxRuntimes, hauth, hbad, ↓reduceIte, true_and]
    intro hrv hep hlen
    simp [hrv, hep, hlen] at hbad
  · simp only [evalSetSandboxRuntimes, hauth, hbad]
    simp [workerOnCallerNode, hnot]

theorem suspend_hides_foreign_worker {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : SuspendInput Id) (w : WorkerRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : w.nodeName ≠ some c.nodeName) :
    evalRequestSuspend expected ctx { inp with worker := .found w } =
      evalRequestSuspend expected ctx { inp with worker := .notFound }
      ∧ (evalRequestSuspend expected ctx { inp with worker := .found w }).reachedWorkflow = false := by
  cases inp.reqValid <;>
    simp [evalRequestSuspend, authorizeHostedActor, workerOnCallerNode, hauth, hnot]

theorem suspend_hides_unhosted_actor {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : SuspendInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : a.uid ≠ inp.reqActorUID ∨ assignedWorker a ≠ some inp.reqWorker) :
    evalRequestSuspend expected ctx { inp with actor := .found a } =
      evalRequestSuspend expected ctx { inp with actor := .notFound }
      ∧ (evalRequestSuspend expected ctx { inp with actor := .found a }).reachedWorkflow = false := by
  have hc : checkActorHostedBy a inp.reqWorker inp.reqActorUID = false := by
    rcases hnot with h | h <;> simp [checkActorHostedBy, h]
  cases inp.reqValid with
  | false => simp [evalRequestSuspend, hauth]
  | true =>
    cases hw : workerOnCallerNode c.nodeName inp.worker <;>
      simp [evalRequestSuspend, authorizeHostedActor, hauth, hw, hc]

theorem suspend_aborted_recheck_hides_moved {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : SuspendInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hrv : inp.reqValid = true)
    (hpre : authorizeHostedActor c.nodeName inp.reqWorker inp.reqActorUID
      inp.worker inp.actor = .ok a)
    (hctrl : inp.control = .aborted)
    (hrec : inp.recheck = .notFound) :
    evalRequestSuspend expected ctx inp = ⟨.notFound, true, false⟩ := by
  simp [evalRequestSuspend, hauth, hrv, hpre, hctrl, hrec]

theorem crash_hides_foreign_worker {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : CrashInput Id) (w : WorkerRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : w.nodeName ≠ some c.nodeName) :
    evalReportCrashed expected ctx { inp with worker := .found w } =
      evalReportCrashed expected ctx { inp with worker := .notFound }
      ∧ (evalReportCrashed expected ctx { inp with worker := .found w }).reachedWorkflow = false := by
  cases inp.reqValid <;>
    simp [evalReportCrashed, authorizeHostedActor, workerOnCallerNode, hauth, hnot]

theorem crash_hides_unhosted_actor {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : CrashInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : a.uid ≠ inp.reqActorUID ∨ assignedWorker a ≠ some inp.reqWorker) :
    evalReportCrashed expected ctx { inp with actor := .found a } =
      evalReportCrashed expected ctx { inp with actor := .notFound }
      ∧ (evalReportCrashed expected ctx { inp with actor := .found a }).reachedWorkflow = false := by
  have hc : checkActorHostedBy a inp.reqWorker inp.reqActorUID = false := by
    rcases hnot with h | h <;> simp [checkActorHostedBy, h]
  cases inp.reqValid with
  | false => simp [evalReportCrashed, hauth]
  | true =>
    cases hw : workerOnCallerNode c.nodeName inp.worker <;>
      simp [evalReportCrashed, authorizeHostedActor, hauth, hw, hc]

theorem crash_ok_requires_running {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : CrashInput Id)
    (h : (evalReportCrashed expected ctx inp).code = .ok) :
    ∃ a2, inp.underLeaseActor = .found a2 ∧ a2.state = .running := by
  rcases rpc_ok_requires_auth_and_node expected ctx (.reportActorCrashed inp) h with
    ⟨c, ha, w, a, a2, hw1, hw2, ha1, ha2, ha3, hb1, hb2, hb3⟩
  refine ⟨a2, hb1, ?_⟩
  simp only [evalReportCrashed, ha, authorizeHostedActor, workerOnCallerNode,
    hw1, hw2, ha1, hb1, checkActorHostedBy, ha2, ha3, hb2, hb3,
    decide_true, Bool.and_self, Bool.not_true, Bool.false_eq_true, ↓reduceIte] at h
  cases hrv : inp.reqValid <;> cases hl : inp.lease <;> simp [hrv, hl] at h
  by_cases hst : a2.state = .running
  · exact hst
  · simp [hst] at h

theorem crash_under_lease_moved_not_found {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : CrashInput Id) (a a2 : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hrv : inp.reqValid = true)
    (hpre : authorizeHostedActor c.nodeName inp.reqWorker inp.reqActorUID
      inp.worker inp.actor = .ok a)
    (hl : inp.lease = .acquired ∨ inp.lease = .conflict)
    (hu : inp.underLeaseActor = .found a2)
    (hnot : a2.uid ≠ inp.reqActorUID ∨ assignedWorker a2 ≠ some inp.reqWorker) :
    evalReportCrashed expected ctx inp = ⟨.notFound, true, false⟩ := by
  have hc : checkActorHostedBy a2 inp.reqWorker inp.reqActorUID = false := by
    rcases hnot with h | h <;> simp [checkActorHostedBy, h]
  rcases hl with hl | hl <;>
    simp [evalReportCrashed, hauth, hrv, hpre, hl, hu, hc]

theorem snapshot_hides_unplaced_or_stale_actor {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : ReportSnapshotInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : a.uid ≠ inp.reqActorUID ∨ a.assignedNode ≠ some c.nodeName) :
    evalReportSnapshotState expected ctx { inp with actor := .found a } =
      evalReportSnapshotState expected ctx { inp with actor := .notFound }
      ∧ (evalReportSnapshotState expected ctx { inp with actor := .found a }).reachedWorkflow = false
      ∧ (inp.reqValid = true →
          (evalReportSnapshotState expected ctx { inp with actor := .found a }).code = .notFound) := by
  have hload : loadReportedActor c.nodeName inp.reqActorUID (.found a) = .error .notFound := by
    rcases hnot with h | h <;> simp [loadReportedActor, actorOnNode, h]
  have hnf : loadReportedActor c.nodeName inp.reqActorUID .notFound = .error .notFound := rfl
  cases inp.reqValid <;>
    simp [evalReportSnapshotState, hauth, hload, hnf]

theorem snapshot_ok_requires_stable_state {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : ReportSnapshotInput Id)
    (h : (evalReportSnapshotState expected ctx inp).code = .ok) :
    ∃ a2, inp.underLeaseActor = .found a2
      ∧ (a2.state = .suspended ∨ a2.state = .running ∨ a2.state = .crashed) := by
  rcases rpc_ok_requires_auth_and_node expected ctx (.reportActorSnapshotState inp) h with
    ⟨c, ha, a, a2, ha1, ha2, ha3, hb1, hb2, hb3⟩
  refine ⟨a2, hb1, ?_⟩
  simp only [evalReportSnapshotState, ha, loadReportedActor, actorOnNode,
    ha1, ha2, ha3, hb1, hb2, hb3, ne_eq, not_true_eq_false, decide_false,
    decide_true, Bool.not_true, Bool.false_eq_true, ↓reduceIte] at h
  cases hrv : inp.reqValid <;> cases hl : inp.lease <;> simp [hrv, hl] at h
  cases hst : a2.state <;> simp [hst] at h ⊢

theorem snapshot_under_lease_moved_not_found {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : ReportSnapshotInput Id) (a a2 : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hrv : inp.reqValid = true)
    (hpre : loadReportedActor c.nodeName inp.reqActorUID inp.actor = .ok a)
    (hl : inp.lease = .acquired ∨ inp.lease = .conflict)
    (hu : inp.underLeaseActor = .found a2)
    (hnot : a2.uid ≠ inp.reqActorUID ∨ a2.assignedNode ≠ some c.nodeName) :
    evalReportSnapshotState expected ctx inp = ⟨.notFound, true, false⟩ := by
  have hload : loadReportedActor c.nodeName inp.reqActorUID (.found a2) = .error .notFound := by
    rcases hnot with h | h <;> simp [loadReportedActor, actorOnNode, h]
  rcases hl with hl | hl <;>
    simp [evalReportSnapshotState, hauth, hrv, hpre, hl, hu, hload]

/-! ## Worker epoch monotonicity, fencing, and trace invariants -/

theorem acquire_ok_increments_issued {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (w : WorkerRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnode : w.nodeName = some c.nodeName) :
    evalAcquireEpoch expected ctx ⟨true, .found w, .ok⟩ =
      ⟨.ok, true, some { w with issuedEpoch := w.issuedEpoch + 1 }⟩ := by
  simp [evalAcquireEpoch, workerOnCallerNode, hauth, hnode]

theorem register_rejects_unissued_or_stale {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (w : WorkerRecord Id) (epoch : Nat) (ips : List Id) (cap : Id) (wr : WriteOutcome)
    (hauth : authenticate expected ctx = .ok c)
    (hnode : w.nodeName = some c.nodeName)
    (hpos : epoch ≠ 0) (hips : ips.isEmpty = false)
    (hbad : epoch > w.issuedEpoch ∨ epoch < w.registeredEpoch) :
    evalRegisterWorker expected ctx ⟨true, epoch, ips, cap, .found w, wr⟩ =
      ⟨.failedPrecondition, false, some w⟩ := by
  rcases hbad with hgt | hlt
  · simp [evalRegisterWorker, workerOnCallerNode, hauth, hnode, hpos, hips, hgt]
  · by_cases hgt : epoch > w.issuedEpoch <;>
      simp [evalRegisterWorker, workerOnCallerNode, hauth, hnode, hpos, hips, hgt, hlt]

theorem register_idempotent_retry_no_write {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (w : WorkerRecord Id) (cap : Id) (wr : WriteOutcome)
    (hauth : authenticate expected ctx = .ok c)
    (hnode : w.nodeName = some c.nodeName)
    (hinv : WorkerInv w)
    (hpos : w.registeredEpoch ≠ 0) (hips : w.ips.isEmpty = false)
    (hcap : w.capacity = some cap) :
    evalRegisterWorker expected ctx ⟨true, w.registeredEpoch, w.ips, cap, .found w, wr⟩ =
      ⟨.ok, false, some w⟩ := by
  have hngt : ¬ (w.registeredEpoch > w.issuedEpoch) := Nat.not_lt.mpr hinv
  have hnlt : ¬ (w.registeredEpoch < w.registeredEpoch) := Nat.lt_irrefl _
  simp [evalRegisterWorker, workerOnCallerNode, hauth, hnode, hpos, hips, hngt, hnlt, hcap]

theorem register_new_epoch_clears_sandbox {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (w : WorkerRecord Id) (epoch : Nat) (ips : List Id) (cap : Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnode : w.nodeName = some c.nodeName)
    (hips : ips.isEmpty = false)
    (hgt : w.registeredEpoch < epoch) (hle : epoch ≤ w.issuedEpoch) :
    evalRegisterWorker expected ctx ⟨true, epoch, ips, cap, .found w, .ok⟩ =
      ⟨.ok, true, some
        { w with
          registeredEpoch := epoch
          sandboxClasses := []
          ips := ips
          capacity := some cap }⟩ := by
  have hpos : epoch ≠ 0 := by omega
  have hngt : ¬ (epoch > w.issuedEpoch) := by omega
  have hnlt : ¬ (epoch < w.registeredEpoch) := by omega
  have hne : epoch ≠ w.registeredEpoch := by omega
  simp [evalRegisterWorker, workerOnCallerNode, hauth, hnode, hpos, hips, hngt, hnlt, hne]

theorem set_runtimes_fenced_by_registered_epoch {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (w : WorkerRecord Id) (epoch : Nat) (classes : List (SandboxEntry Id)) (wr : WriteOutcome)
    (hauth : authenticate expected ctx = .ok c)
    (hnode : w.nodeName = some c.nodeName)
    (hpos : epoch ≠ 0) (hlen : classes.length = 1)
    (hne : epoch ≠ w.registeredEpoch) :
    evalSetSandboxRuntimes expected ctx ⟨true, epoch, classes, .found w, wr⟩ =
      ⟨.failedPrecondition, false, some w⟩ := by
  simp [evalSetSandboxRuntimes, workerOnCallerNode, hauth, hnode, hpos, hlen, hne]

theorem stepWorker_unauthorized_unchanged {Id : Type} [DecidableEq Id]
    (expected : Option Id) (w : WorkerRecord Id) (op : WorkerOp Id)
    (hnot : ∀ c, authenticate expected op.ctx = .ok c → w.nodeName ≠ some c.nodeName) :
    (stepWorker expected w op).wrote = false
      ∧ (stepWorker expected w op).next = w := by
  cases op with
  | acquire ctx rv wr =>
    cases ha : authenticate expected ctx with
    | unauthenticated | permissionDenied =>
      simp [stepWorker, evalAcquireEpoch, ha, Lookup.toOption]
    | ok c =>
      have hn := hnot c ha
      cases rv <;> simp [stepWorker, evalAcquireEpoch, workerOnCallerNode, ha, hn, Lookup.toOption]
  | register ctx rv ep ips cap wr =>
    cases ha : authenticate expected ctx with
    | unauthenticated | permissionDenied =>
      simp [stepWorker, evalRegisterWorker, ha, Lookup.toOption]
    | ok c =>
      have hn := hnot c ha
      simp only [stepWorker, evalRegisterWorker, workerOnCallerNode, ha, hn,
        decide_false, Bool.false_eq_true, ↓reduceIte, Lookup.toOption]
      split <;> simp
  | setRuntimes ctx rv ep cls wr =>
    cases ha : authenticate expected ctx with
    | unauthenticated | permissionDenied =>
      simp [stepWorker, evalSetSandboxRuntimes, ha, Lookup.toOption]
    | ok c =>
      have hn := hnot c ha
      simp only [stepWorker, evalSetSandboxRuntimes, workerOnCallerNode, ha, hn,
        decide_false, Bool.false_eq_true, ↓reduceIte, Lookup.toOption]
      split <;> simp

theorem stepWorker_preserves_invariants {Id : Type} [DecidableEq Id]
    (expected : Option Id) (w : WorkerRecord Id) (op : WorkerOp Id)
    (hinv : WorkerInv w) :
    let w' := (stepWorker expected w op).next
    WorkerInv w'
      ∧ w.issuedEpoch ≤ w'.issuedEpoch
      ∧ w.registeredEpoch ≤ w'.registeredEpoch
      ∧ w'.nodeName = w.nodeName
      ∧ (w'.registeredEpoch = w.registeredEpoch →
          w'.ips = w.ips ∧ w'.capacity = w.capacity)
      ∧ (∀ cls, w'.registeredEpoch = w.registeredEpoch →
          recordedSandboxClass w = some cls →
          recordedSandboxClass w' = some cls) := by
  unfold WorkerInv at hinv ⊢
  cases op with
  | acquire ctx rv wr =>
    cases ha : authenticate expected ctx with
    | unauthenticated | permissionDenied =>
      simp [stepWorker, evalAcquireEpoch, ha, Lookup.toOption, hinv]
    | ok c =>
      cases rv with
      | false => simp [stepWorker, evalAcquireEpoch, ha, Lookup.toOption, hinv]
      | true =>
        by_cases hn : w.nodeName = some c.nodeName
        · cases wr with
          | ok =>
            simp [stepWorker, evalAcquireEpoch, workerOnCallerNode, ha, hn, recordedSandboxClass]
            omega
          | notFound | conflict | err =>
            simp [stepWorker, evalAcquireEpoch, workerOnCallerNode, ha, hn, hinv]
        · simp [stepWorker, evalAcquireEpoch, workerOnCallerNode, ha, hn, Lookup.toOption, hinv]
  | register ctx rv ep ips cap wr =>
    cases ha : authenticate expected ctx with
    | unauthenticated | permissionDenied =>
      simp [stepWorker, evalRegisterWorker, ha, Lookup.toOption, hinv]
    | ok c =>
      by_cases hbad : (!rv || decide (ep = 0) || ips.isEmpty) = true
      · simp only [stepWorker, evalRegisterWorker, ha, hbad, ↓reduceIte]
        simp [Lookup.toOption, hinv]
      · simp only [stepWorker, evalRegisterWorker, ha, hbad]
        by_cases hn : w.nodeName = some c.nodeName
        · by_cases hgt : ep > w.issuedEpoch
          · simp [workerOnCallerNode, hn, hgt, hinv]
          · by_cases hlt : ep < w.registeredEpoch
            · simp [workerOnCallerNode, hn, hgt, hlt, hinv]
            · by_cases heq : ep = w.registeredEpoch
              · simp only [workerOnCallerNode, hn, hgt, hlt, decide_true, decide_false,
                  Bool.false_eq_true, ↓reduceIte]
                simp only [heq, decide_true, ↓reduceIte]
                by_cases hsame : (decide (w.ips = ips) && decide (w.capacity = some cap)) = true <;>
                  (simp only [hsame]; simp [hinv, hn])
              · cases wr with
                | ok =>
                  simp only [workerOnCallerNode, hn, hgt, hlt, heq, decide_true, decide_false,
                    Bool.false_eq_true, ↓reduceIte, Option.getD_some, Nat.le_refl, true_and,
                    and_true, false_implies, implies_true]
                  exact ⟨by omega, by omega⟩
                | notFound | conflict | err =>
                  simp [workerOnCallerNode, hn, hgt, hlt, heq, hinv]
        · simp [workerOnCallerNode, hn, Lookup.toOption, hinv]
  | setRuntimes ctx rv ep cls wr =>
    cases ha : authenticate expected ctx with
    | unauthenticated | permissionDenied =>
      simp [stepWorker, evalSetSandboxRuntimes, ha, Lookup.toOption, hinv]
    | ok c =>
      by_cases hbad : (!rv || decide (ep = 0) || decide (cls.length ≠ 1)) = true
      · simp only [stepWorker, evalSetSandboxRuntimes, ha, hbad]
        simp [Lookup.toOption, hinv]
      · simp only [stepWorker, evalSetSandboxRuntimes, ha, hbad]
        by_cases hn : w.nodeName = some c.nodeName
        · by_cases hep : ep = w.registeredEpoch
          · by_cases hcls : validateSandboxClasses (recordedSandboxClass w) cls = true
            · by_cases hsame : w.sandboxClasses = cls
              · simp [workerOnCallerNode, hn, hep, hcls, hsame, hinv]
              · cases wr with
                | ok =>
                  simp only [workerOnCallerNode, hn, hep, hcls, hsame, ne_eq, not_true_eq_false,
                    decide_true, decide_false, Bool.not_true, Bool.false_eq_true, ↓reduceIte,
                    Option.getD_some, hinv, Nat.le_refl, and_self, implies_true, true_and]
                  intro c0 _ hrec
                  simp only [validateSandboxClasses, hrec, List.all_eq_true, decide_eq_true_eq] at hcls
                  cases cls with
                  | nil => simp at hbad
                  | cons hd tl =>
                    simp only [recordedSandboxClass, Option.some.injEq]
                    exact hcls hd (List.mem_cons_self ..)
                | notFound | conflict | err =>
                  simp [workerOnCallerNode, hn, hep, hcls, hsame, hinv]
            · simp [workerOnCallerNode, hn, hep, hcls, hinv]
          · simp [workerOnCallerNode, hn, hep, hinv]
        · simp [workerOnCallerNode, hn, Lookup.toOption, hinv]

theorem runWorker_preserves_invariants {Id : Type} [DecidableEq Id]
    (expected : Option Id) (w : WorkerRecord Id) (ops : List (WorkerOp Id))
    (hinv : WorkerInv w) :
    let w' := runWorker expected w ops
    WorkerInv w'
      ∧ w.issuedEpoch ≤ w'.issuedEpoch
      ∧ w.registeredEpoch ≤ w'.registeredEpoch
      ∧ w'.nodeName = w.nodeName
      ∧ (w'.registeredEpoch = w.registeredEpoch →
          w'.ips = w.ips ∧ w'.capacity = w.capacity)
      ∧ (∀ cls, w'.registeredEpoch = w.registeredEpoch →
          recordedSandboxClass w = some cls →
          recordedSandboxClass w' = some cls) := by
  induction ops generalizing w with
  | nil =>
    simp [runWorker, hinv]
  | cons op rest ih =>
    dsimp only [runWorker]
    rcases stepWorker_preserves_invariants expected w op hinv with
      ⟨hinv1, hi1, hr1, hn1, hreg1, hcls1⟩
    rcases ih (stepWorker expected w op).next hinv1 with
      ⟨hinv2, hi2, hr2, hn2, hreg2, hcls2⟩
    refine ⟨hinv2, Nat.le_trans hi1 hi2, Nat.le_trans hr1 hr2, hn2.trans hn1, ?_, ?_⟩
    · intro heq
      have h1 : (stepWorker expected w op).next.registeredEpoch = w.registeredEpoch := by omega
      have h2 : (runWorker expected (stepWorker expected w op).next rest).registeredEpoch =
          (stepWorker expected w op).next.registeredEpoch := by omega
      rcases hreg1 h1 with ⟨hip1, hcap1⟩
      rcases hreg2 h2 with ⟨hip2, hcap2⟩
      exact ⟨hip2.trans hip1, hcap2.trans hcap1⟩
    · intro cls heq hrec
      have h1 : (stepWorker expected w op).next.registeredEpoch = w.registeredEpoch := by omega
      have h2 : (runWorker expected (stepWorker expected w op).next rest).registeredEpoch =
          (stepWorker expected w op).next.registeredEpoch := by omega
      exact hcls2 cls h2 (hcls1 cls h1 hrec)

/-! ## Snapshot detach and promotion -/

private theorem latestMatchingAux_none_iff {Id : Type}
    (p : SnapshotEntry Id → Bool) (best : Option (SnapshotEntry Id))
    (snaps : List (SnapshotEntry Id)) :
    latestMatchingAux p best snaps = none ↔
      best = none ∧ ∀ s ∈ snaps, p s = false := by
  induction snaps generalizing best with
  | nil => simp [latestMatchingAux]
  | cons s rest ih =>
    simp only [latestMatchingAux, ih, List.mem_cons, forall_eq_or_imp]
    cases hp : p s with
    | false => simp
    | true =>
      cases best with
      | none => simp
      | some b =>
        by_cases hge : s.gen ≥ b.gen <;> simp [hge]

theorem promote_requires_caller_node_locality {Id : Type} [DecidableEq Id]
    (node : Id) (snap : SnapshotEntry Id) (repUUID repURI : Id)
    (h : canPromoteReportedDurable node snap repUUID repURI = true) :
    snap.uuid = repUUID ∧ snap.uri = repURI ∧ snap.locality = some node
      ∧ snap.completed = false := by
  simpa [canPromoteReportedDurable, Bool.and_eq_true, decide_eq_true_eq, and_assoc] using h

private theorem applyDetach_ok_eq {Id : Type} [DecidableEq Id]
    (state : ActorState) (assignedNode : Option Id)
    (snaps : List (SnapshotEntry Id)) (node : Id) (upTo : Nat)
    (assigned' : Option Id) (snaps' : List (SnapshotEntry Id))
    (hok : applyDetach state assignedNode snaps node upTo = .ok (assigned', snaps')) :
    snaps' = snaps.map (fun s =>
      if decide (s.locality = some node) && decide (s.gen ≤ upTo) then
        { s with locality := none }
      else s)
      ∧ assigned' =
        (if decide (state = ActorState.suspended) && decide (assignedNode = some node)
            && (latestMatching snaps' (fun s => decide (s.locality = some node))).isNone then
          none
        else assignedNode) := by
  unfold applyDetach at hok
  dsimp only at hok
  cases hlm : latestMatching snaps (fun s =>
      decide (s.locality = some node) && decide (s.gen ≤ upTo)) with
  | none =>
    simp only [hlm, Bool.false_eq_true, ↓reduceIte, Except.ok.injEq, Prod.mk.injEq] at hok
    rcases hok with ⟨hasn, hsn⟩
    exact ⟨hsn.symm, by rw [← hsn]; exact hasn.symm⟩
  | some latest =>
    simp only [hlm] at hok
    by_cases href : (decide (state ≠ ActorState.crashed) && !latest.completed) = true
    · simp only [href, ↓reduceIte, reduceCtorEq] at hok
    · simp only [href] at hok
      cases hok
      exact ⟨rfl, rfl⟩

theorem detach_preserves_other_node_locality {Id : Type} [DecidableEq Id]
    (state : ActorState) (assignedNode : Option Id)
    (snaps : List (SnapshotEntry Id)) (node : Id) (upTo : Nat)
    (assigned' : Option Id) (snaps' : List (SnapshotEntry Id))
    (hok : applyDetach state assignedNode snaps node upTo = .ok (assigned', snaps'))
    (s : SnapshotEntry Id) (hmem : s ∈ snaps)
    (hkeep : s.locality ≠ some node ∨ upTo < s.gen) :
    s ∈ snaps' := by
  rw [(applyDetach_ok_eq state assignedNode snaps node upTo assigned' snaps' hok).1]
  refine List.mem_map.mpr ⟨s, hmem, ?_⟩
  rcases hkeep with hloc | hgen
  · simp [hloc]
  · have hnle : ¬ (s.gen ≤ upTo) := Nat.not_le.mpr hgen
    simp [hnle]

theorem detach_assigned_node_rule {Id : Type} [DecidableEq Id]
    (state : ActorState) (assignedNode : Option Id)
    (snaps : List (SnapshotEntry Id)) (node : Id) (upTo : Nat)
    (assigned' : Option Id) (snaps' : List (SnapshotEntry Id))
    (hok : applyDetach state assignedNode snaps node upTo = .ok (assigned', snaps')) :
    (assigned' = assignedNode)
      ∨ (assigned' = none
          ∧ state = .suspended
          ∧ assignedNode = some node
          ∧ ∀ s ∈ snaps', s.locality ≠ some node) := by
  have hasn := (applyDetach_ok_eq state assignedNode snaps node upTo assigned' snaps' hok).2
  by_cases hcond : (decide (state = ActorState.suspended) && decide (assignedNode = some node)
      && (latestMatching snaps' (fun s => decide (s.locality = some node))).isNone) = true
  · simp only [hcond, ↓reduceIte] at hasn
    simp only [Bool.and_eq_true, decide_eq_true_eq, Option.isNone_iff_eq_none] at hcond
    rcases hcond with ⟨⟨hst, han⟩, hnone⟩
    have hall := (latestMatchingAux_none_iff (fun s => decide (s.locality = some node)) none snaps').mp hnone
    refine Or.inr ⟨hasn, hst, han, fun s hs => ?_⟩
    have := hall.2 s hs
    simpa [decide_eq_false_iff_not] using this
  · simp only [hcond] at hasn
    exact Or.inl hasn

/-! ## Non-vacuity witnesses (instantiated on `Nat`) -/

private def samplePodId (node : Nat) : PodIdentityRaw Nat :=
  ⟨some 10, some 11, some 12, some 13, some 14, some node, some 15⟩

private def sampleAteletCtx (sid node : Nat) : CallerContext Nat :=
  { transport := .tlsCert
      { verified := true
      , isCA := false
      , uris := [some sid]
      , podIdExts := [.decoded (samplePodId node)] }
  , bearerJWT := none }

private def sampleWorker (node issued reg : Nat) (cls : List (SandboxEntry Nat)) : WorkerRecord Nat :=
  { nodeName := some node
  , issuedEpoch := issued
  , registeredEpoch := reg
  , ips := [100]
  , capacity := some 200
  , sandboxClasses := cls }

private def sampleRunningActor (uid node worker : Nat) : ActorRecord Nat :=
  { uid := uid
  , state := .running
  , assignedNode := some node
  , workerAssignment := some ⟨some worker, some node⟩ }

theorem witness_auth_allow_and_rejections :
    ∃ (sid otherSid node pod : Nat) (raw : PodIdentityRaw Nat) (pid : PodIdentity Nat),
      sid ≠ otherSid
        ∧ validatePodIdentity raw = some pid
        ∧ pid.podName = pod
        ∧ pid.nodeName = node
        ∧ authenticate (some sid)
            ⟨.tlsCert ⟨true, false, [some sid], [.decoded raw]⟩, none⟩ = .ok ⟨pod, node⟩
        ∧ authenticate (some sid)
            ⟨.tlsNoCert, some sid⟩ = .unauthenticated
        ∧ authenticate (some sid)
            ⟨.tlsCert ⟨true, false, [some otherSid], [.decoded raw]⟩, none⟩ = .permissionDenied
        ∧ authenticate (some sid)
            ⟨.tlsCert ⟨true, false, [some sid], [.decoded { raw with nodeName := none }]⟩, none⟩ =
              .permissionDenied
        ∧ authenticate (some sid)
            ⟨.tlsCert ⟨true, false, [some sid], [.malformed]⟩, none⟩ = .permissionDenied := by
  exact ⟨1, 2, 10, 13, samplePodId 10, ⟨10, 11, 12, 13, 14, 10, 15⟩,
    by decide, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem witness_every_rpc_allow_and_cross_node_not_found (rpc : WorkerRPC) :
    ∃ (sid : Nat) (hostCtx otherCtx : CallerContext Nat)
      (hostCaller otherCaller : Caller Nat) (req : RPCRequest Nat),
      req.rpc = rpc
        ∧ hostCaller.nodeName ≠ otherCaller.nodeName
        ∧ authenticate (some sid) hostCtx = .ok hostCaller
        ∧ authenticate (some sid) otherCtx = .ok otherCaller
        ∧ AuthorizedOnNode hostCaller.nodeName req
        ∧ ¬ AuthorizedOnNode otherCaller.nodeName req
        ∧ evalRPC (some sid) hostCtx req = .ok
        ∧ rpcMutatedOrMinted (some sid) hostCtx req = true
        ∧ evalRPC (some sid) otherCtx req = .notFound
        ∧ rpcMutatedOrMinted (some sid) otherCtx req = false := by
  let hCtx := sampleAteletCtx 1 10
  let oCtx := sampleAteletCtx 1 20
  let hc : Caller Nat := ⟨13, 10⟩
  let oc : Caller Nat := ⟨13, 20⟩
  let w := sampleWorker 10 2 1 []
  let a := sampleRunningActor 50 10 7
  cases rpc with
  | acquireWorkerEpoch =>
    refine ⟨1, hCtx, oCtx, hc, oc, .acquireWorkerEpoch ⟨true, .found w, .ok⟩,
      rfl, by decide, rfl, rfl, ⟨w, rfl, rfl⟩, ?_, rfl, rfl, rfl, rfl⟩
    rintro ⟨w', h1, h2⟩; cases h1; cases h2
  | registerWorker =>
    refine ⟨1, hCtx, oCtx, hc, oc,
      .registerWorker ⟨true, 2, [101], 201, .found w, .ok⟩,
      rfl, by decide, rfl, rfl, ⟨w, rfl, rfl⟩, ?_, rfl, rfl, rfl, rfl⟩
    rintro ⟨w', h1, h2⟩; cases h1; cases h2
  | setWorkerSandboxRuntimes =>
    refine ⟨1, hCtx, oCtx, hc, oc,
      .setWorkerSandboxRuntimes ⟨true, 1, [⟨1, 1⟩], .found w, .ok⟩,
      rfl, by decide, rfl, rfl, ⟨w, rfl, rfl⟩, ?_, rfl, rfl, rfl, rfl⟩
    rintro ⟨w', h1, h2⟩; cases h1; cases h2
  | reportActorCrashed =>
    refine ⟨1, hCtx, oCtx, hc, oc,
      .reportActorCrashed ⟨true, 7, 50, .found w, .found a, .acquired, .found a, .ok⟩,
      rfl, by decide, rfl, rfl, ⟨w, a, a, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩,
      ?_, rfl, rfl, rfl, rfl⟩
    rintro ⟨w', _, _, h1, h2, _⟩; cases h1; cases h2
  | requestActorSuspend =>
    refine ⟨1, hCtx, oCtx, hc, oc,
      .requestActorSuspend ⟨true, 7, 50, .found w, .found a, .ok, .stillHosted⟩,
      rfl, by decide, rfl, rfl, ⟨w, a, rfl, rfl, rfl, rfl, rfl⟩,
      ?_, rfl, rfl, rfl, rfl⟩
    rintro ⟨w', _, h1, h2, _⟩; cases h1; cases h2
  | mintWorkerActorCertificate =>
    refine ⟨1, hCtx, oCtx, hc, oc,
      .mintWorkerActorCertificate ⟨true, some 7, 50, .found a, true, true⟩,
      rfl, by decide, rfl, rfl, ⟨a, 7, rfl, rfl, by decide, rfl, rfl⟩,
      ?_, rfl, rfl, rfl, rfl⟩
    rintro ⟨a', _, h1, h2, _⟩; cases h1; cases h2
  | mintWorkerActorJwt =>
    refine ⟨1, hCtx, oCtx, hc, oc,
      .mintWorkerActorJwt ⟨true, 50, .found a, true⟩,
      rfl, by decide, rfl, rfl, ⟨a, rfl, rfl⟩,
      ?_, rfl, rfl, rfl, rfl⟩
    rintro ⟨a', h1, h2⟩; cases h1; cases h2
  | reportActorSnapshotState =>
    refine ⟨1, hCtx, oCtx, hc, oc,
      .reportActorSnapshotState ⟨true, 50, .found a, .acquired, .found a, .changed, .ok⟩,
      rfl, by decide, rfl, rfl, ⟨a, a, rfl, rfl, rfl, rfl, rfl, rfl⟩,
      ?_, rfl, rfl, rfl, rfl⟩
    rintro ⟨a', _, h1, _, h2, _⟩; cases h1; cases h2

theorem witness_mint_cert_vs_jwt_suspended_and_stale_uid :
    ∃ (sid w1 w2 uid stale : Nat) (hostCtx otherCtx : CallerContext Nat)
      (hc oc : Caller Nat) (running suspended : ActorRecord Nat),
      w1 ≠ w2 ∧ uid ≠ stale ∧ hc.nodeName ≠ oc.nodeName
        ∧ authenticate (some sid) hostCtx = .ok hc
        ∧ authenticate (some sid) otherCtx = .ok oc
        ∧ running.state = .running
        ∧ suspended.state = .suspended
        ∧ suspended.workerAssignment = none
        ∧ evalMintCert (some sid) hostCtx ⟨true, some w1, uid, .found running, true, true⟩ = .ok
        ∧ evalMintCert (some sid) hostCtx ⟨true, some w1, stale, .found running, true, true⟩ = .aborted
        ∧ evalMintCert (some sid) hostCtx ⟨true, some w2, stale, .found running, true, true⟩ = .notFound
        ∧ evalMintCert (some sid) otherCtx ⟨true, some w1, stale, .found running, true, true⟩ = .notFound
        ∧ evalMintCert (some sid) hostCtx ⟨true, some w1, uid, .found suspended, true, true⟩ = .notFound
        ∧ evalMintJwt (some sid) hostCtx ⟨true, uid, .found suspended, true⟩ = .ok
        ∧ evalMintJwt (some sid) hostCtx ⟨true, stale, .found suspended, true⟩ = .aborted
        ∧ evalMintJwt (some sid) otherCtx ⟨true, stale, .found suspended, true⟩ = .notFound := by
  let runA := sampleRunningActor 50 10 7
  let suspA : ActorRecord Nat := ⟨50, .suspended, some 10, none⟩
  exact ⟨1, 7, 8, 50, 99, sampleAteletCtx 1 10, sampleAteletCtx 1 20,
    ⟨13, 10⟩, ⟨13, 20⟩, runA, suspA,
    by decide, by decide, by decide, rfl, rfl, rfl, rfl, rfl,
    rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem witness_worker_epoch_lifecycle :
    ∃ (sid : Nat) (hostCtx : CallerContext Nat) (hc : Caller Nat)
      (w0 : WorkerRecord Nat) (ops1 ops2 : List (WorkerOp Nat)),
      authenticate (some sid) hostCtx = .ok hc
        ∧ w0.nodeName = some hc.nodeName
        ∧ WorkerInv w0
        ∧ w0.issuedEpoch = 0
        ∧ w0.registeredEpoch = 0
        ∧ w0.sandboxClasses = []
        ∧ let wMid := runWorker (some sid) w0 ops1
          let w1 := runWorker (some sid) wMid ops2
          wMid.issuedEpoch = 1
            ∧ wMid.registeredEpoch = 1
            ∧ wMid.sandboxClasses ≠ []
            ∧ w1.issuedEpoch = 2
            ∧ w1.registeredEpoch = 2
            ∧ w1.sandboxClasses = []
            ∧ (stepWorker (some sid) w1 (.register hostCtx true 1 [100] 200 .ok)).code = .failedPrecondition
            ∧ (stepWorker (some sid) w1 (.register hostCtx true 3 [100] 200 .ok)).code = .failedPrecondition
            ∧ (stepWorker (some sid) w1 (.setRuntimes hostCtx true 1 [⟨1, 1⟩] .ok)).code = .failedPrecondition
            ∧ (stepWorker (some sid) w1 (.setRuntimes hostCtx true 2 [⟨1, 2⟩] .ok)).code = .ok := by
  let hCtx := sampleAteletCtx 1 10
  let oCtx := sampleAteletCtx 1 20
  let w0 : WorkerRecord Nat := ⟨some 10, 0, 0, [], none, []⟩
  let ops1 : List (WorkerOp Nat) :=
    [ .acquire hCtx true .ok
    , .register hCtx true 1 [100] 200 .ok
    , .setRuntimes hCtx true 1 [⟨1, 1⟩] .ok
    , .acquire oCtx true .ok ]
  let ops2 : List (WorkerOp Nat) :=
    [ .acquire hCtx true .ok
    , .register hCtx true 2 [101] 201 .ok ]
  have ha1 : authenticate (some 1) hCtx = .ok ⟨13, 10⟩ := rfl
  have ha2 : authenticate (some 1) oCtx = .ok ⟨13, 20⟩ := rfl
  let wMidVal : WorkerRecord Nat := ⟨some 10, 1, 1, [100], some 200, [⟨1, 1⟩]⟩
  let w1Val : WorkerRecord Nat := ⟨some 10, 2, 2, [101], some 201, []⟩
  have hMid : runWorker (some 1) w0 ops1 = wMidVal := by
    simp [ops1, w0, wMidVal, runWorker, stepWorker, evalAcquireEpoch, evalRegisterWorker,
      evalSetSandboxRuntimes, workerOnCallerNode, recordedSandboxClass, validateSandboxClasses,
      Lookup.toOption, ha1, ha2]
  have h1 : runWorker (some 1) wMidVal ops2 = w1Val := by
    simp [ops2, wMidVal, w1Val, runWorker, stepWorker, evalAcquireEpoch, evalRegisterWorker,
      workerOnCallerNode, ha1]
  refine ⟨1, hCtx, ⟨13, 10⟩, w0, ops1, ops2, ha1, rfl, Nat.le_refl 0, rfl, rfl, rfl, ?_⟩
  dsimp only
  rw [hMid, h1]
  simp [wMidVal, w1Val, stepWorker, evalRegisterWorker, evalSetSandboxRuntimes,
    workerOnCallerNode, recordedSandboxClass, validateSandboxClasses, ha1]

theorem witness_detach_releases_suspended_and_keeps_other_node :
    ∃ (n1 n2 : Nat) (s1 s2 : SnapshotEntry Nat),
      n1 ≠ n2
        ∧ s1.gen ≤ s2.gen
        ∧ s1.locality = some n1 ∧ s1.completed = true
        ∧ s2.locality = some n2 ∧ s2.completed = false
        ∧ canPromoteReportedDurable n1 { s1 with completed := false } s1.uuid s1.uri = true
        ∧ canPromoteReportedDurable n2 { s1 with completed := false } s1.uuid s1.uri = false
        ∧ canPromoteReportedDurable n1 s1 s1.uuid s1.uri = false
        ∧ applyDetach .suspended (some n1) [s1, s2] n1 s2.gen =
            .ok (none, [{ s1 with locality := none }, s2])
        ∧ applyDetach .running (some n1) [s1, s2] n1 s2.gen =
            .ok (some n1, [{ s1 with locality := none }, s2])
        ∧ applyDetach .suspended (some n1) [{ s1 with completed := false }] n1 s1.gen =
            .error .failedPrecondition := by
  let s1 : SnapshotEntry Nat := ⟨1, 10, 100, some 1, true⟩
  let s2 : SnapshotEntry Nat := ⟨2, 20, 200, some 2, false⟩
  exact ⟨1, 2, s1, s2, by decide, by decide, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

end SubstrateFormal.WorkerService.Proofs
