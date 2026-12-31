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
import SubstrateFormal.WorkerService.WorkerServiceProofs

/-!
# WorkerService specification

Public theorem statements for the `WorkerService` and `ateletauth` target
security contract. Every theorem has a one-line body delegating to
`WorkerServiceProofs.lean`.
-/

namespace SubstrateFormal.WorkerService.Spec

open SubstrateFormal.WorkerService

/-! ## Catalog completeness -/

/-- `allWorkerRPCs` lists every constructor of `WorkerRPC`. -/
theorem allWorkerRPCs_complete (r : WorkerRPC) : r ∈ allWorkerRPCs :=
  Proofs.allWorkerRPCs_complete r

/-- `allWorkerRPCs` has exactly 8 entries. -/
theorem allWorkerRPCs_length : allWorkerRPCs.length = 8 :=
  Proofs.allWorkerRPCs_length

/-- `allWorkerRPCs` contains no duplicates. -/
theorem allWorkerRPCs_nodup : allWorkerRPCs.Nodup :=
  Proofs.allWorkerRPCs_nodup

/-- `allActorStates` lists every constructor of `ActorState`. -/
theorem allActorStates_complete (s : ActorState) : s ∈ allActorStates :=
  Proofs.allActorStates_complete s

/-- `allActorStates` has exactly 8 entries. -/
theorem allActorStates_length : allActorStates.length = 8 :=
  Proofs.allActorStates_length

/-- `allActorStates` contains no duplicates. -/
theorem allActorStates_nodup : allActorStates.Nodup :=
  Proofs.allActorStates_nodup

/-- `isTransferState` agrees with membership in `transferStates`. -/
theorem isTransferState_iff_mem (s : ActorState) :
    isTransferState s = true ↔ s ∈ transferStates :=
  Proofs.isTransferState_iff_mem s

/-! ## `ateletauth.Authenticate` and `PodIdentity` -/

/-- `validatePodIdentity` succeeds iff all 7 `PodIdentity` fields are non-empty. -/
theorem validatePodIdentity_some_iff {Id : Type}
    (raw : PodIdentityRaw Id) (pid : PodIdentity Id) :
    validatePodIdentity raw = some pid ↔
      raw.ns = some pid.ns
        ∧ raw.serviceAccountName = some pid.serviceAccountName
        ∧ raw.serviceAccountUID = some pid.serviceAccountUID
        ∧ raw.podName = some pid.podName
        ∧ raw.podUID = some pid.podUID
        ∧ raw.nodeName = some pid.nodeName
        ∧ raw.nodeUID = some pid.nodeUID :=
  Proofs.validatePodIdentity_some_iff raw pid

/-- A `PodIdentity` extension with an empty `nodeName` fails parsing. -/
theorem parsePodIdentity_empty_node_invalid {Id : Type}
    (raw : PodIdentityRaw Id) (h : raw.nodeName = none) :
    parsePodIdentity [.decoded raw] = .invalid :=
  Proofs.parsePodIdentity_empty_node_invalid raw h

/-- Two or more `PodIdentity` extensions fail parsing. -/
theorem parsePodIdentity_duplicate_invalid {Id : Type}
    (e1 e2 : PodIdExt Id) (rest : List (PodIdExt Id)) :
    parsePodIdentity (e1 :: e2 :: rest) = .invalid :=
  Proofs.parsePodIdentity_duplicate_invalid e1 e2 rest

/-- `authenticate` succeeds iff the caller presents a verified, non-CA mTLS leaf
    certificate whose sole URI SAN matches the non-empty configured SPIFFE ID
    and whose `PodIdentity` extension parses with all 7 fields non-empty. -/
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
          ∧ caller = ⟨pid.podName, pid.nodeName⟩ :=
  Proofs.auth_ok_iff expected ctx caller

/-- `authenticate` ignores any bearer JWT subject in the caller context. -/
theorem auth_ignores_bearer_jwt {Id : Type} [DecidableEq Id]
    (expected : Option Id) (t : PeerTransport Id) (j1 j2 : Option Id) :
    authenticate expected ⟨t, j1⟩ = authenticate expected ⟨t, j2⟩ :=
  Proofs.auth_ignores_bearer_jwt expected t j1 j2

/-- Any caller without a TLS client certificate gets `Unauthenticated`. -/
theorem auth_no_client_cert_unauthenticated {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id)
    (h : ctx.transport.hasClientCert = false) :
    authenticate expected ctx = .unauthenticated :=
  Proofs.auth_no_client_cert_unauthenticated expected ctx h

/-- An unverified TLS client certificate gets `Unauthenticated`. -/
theorem auth_unverified_cert_unauthenticated {Id : Type} [DecidableEq Id]
    (expected : Option Id) (cert : LeafCert Id) (jwt : Option Id)
    (h : cert.verified = false) :
    authenticate expected ⟨.tlsCert cert, jwt⟩ = .unauthenticated :=
  Proofs.auth_unverified_cert_unauthenticated expected cert jwt h

/-- An empty configured `atelet` SPIFFE ID denies every verified certificate. -/
theorem auth_unconfigured_denies {Id : Type} [DecidableEq Id]
    (cert : LeafCert Id) (jwt : Option Id) (hv : cert.verified = true) :
    authenticate none ⟨.tlsCert cert, jwt⟩ = .permissionDenied :=
  Proofs.auth_unconfigured_denies cert jwt hv

/-- A verified certificate whose URI SAN list is not `[some sid]` gets
    `PermissionDenied`. -/
theorem auth_wrong_spiffe_denied {Id : Type} [DecidableEq Id]
    (sid : Id) (cert : LeafCert Id) (jwt : Option Id)
    (hv : cert.verified = true) (hne : cert.uris ≠ [some sid]) :
    authenticate (some sid) ⟨.tlsCert cert, jwt⟩ = .permissionDenied :=
  Proofs.auth_wrong_spiffe_denied sid cert jwt hv hne

/-- A verified CA certificate gets `PermissionDenied`. -/
theorem auth_ca_cert_denied {Id : Type} [DecidableEq Id]
    (sid : Id) (cert : LeafCert Id) (jwt : Option Id)
    (hv : cert.verified = true) (hca : cert.isCA = true) :
    authenticate (some sid) ⟨.tlsCert cert, jwt⟩ = .permissionDenied :=
  Proofs.auth_ca_cert_denied sid cert jwt hv hca

/-- A verified certificate with an empty `PodIdentity.NodeName` gets
    `PermissionDenied`. -/
theorem auth_empty_node_denied {Id : Type} [DecidableEq Id]
    (sid : Id) (cert : LeafCert Id) (raw : PodIdentityRaw Id) (jwt : Option Id)
    (hv : cert.verified = true)
    (hexts : cert.podIdExts = [.decoded raw])
    (hnode : raw.nodeName = none) :
    authenticate (some sid) ⟨.tlsCert cert, jwt⟩ = .permissionDenied :=
  Proofs.auth_empty_node_denied sid cert raw jwt hv hexts hnode

/-- A verified certificate with a missing, malformed, incomplete, or duplicate
    `PodIdentity` extension gets `PermissionDenied`. -/
theorem auth_bad_pod_identity_denied {Id : Type} [DecidableEq Id]
    (sid : Id) (cert : LeafCert Id) (jwt : Option Id)
    (hv : cert.verified = true)
    (hbad : ∀ pid, parsePodIdentity cert.podIdExts ≠ .ok pid) :
    authenticate (some sid) ⟨.tlsCert cert, jwt⟩ = .permissionDenied :=
  Proofs.auth_bad_pod_identity_denied sid cert jwt hv hbad

/-! ## Hosting node (`hosting.go`) -/

/-- Outside `TransferStates`, `hostingNode` returns `none`. -/
theorem hostingNode_non_transfer_none {Id : Type}
    (a : ActorRecord Id) (h : isTransferState a.state = false) :
    hostingNode a = none :=
  Proofs.hostingNode_non_transfer_none a h

/-- For a `SUSPENDED` actor, `hostingNode` returns `assignedNode`. -/
theorem hostingNode_suspended_eq_assignedNode {Id : Type}
    (a : ActorRecord Id) (h : a.state = .suspended) :
    hostingNode a = a.assignedNode :=
  Proofs.hostingNode_suspended_eq_assignedNode a h

/-- For `RESUMING`, `RUNNING`, and `SUSPENDING`, `hostingNode` returns the
    worker assignment's `nodeName`. -/
theorem hostingNode_active_eq_workerNode {Id : Type}
    (a : ActorRecord Id)
    (h : a.state = .resuming ∨ a.state = .running ∨ a.state = .suspending) :
    hostingNode a = assignedWorkerNode a :=
  Proofs.hostingNode_active_eq_workerNode a h

/-! ## Unified authentication and cross-node isolation across all 8 RPCs -/

/-- An unauthenticated caller gets `Unauthenticated` and never mutates or mints
    on any of the 8 RPCs. -/
theorem rpc_unauthenticated_denied {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (req : RPCRequest Id)
    (h : authenticate expected ctx = .unauthenticated) :
    evalRPC expected ctx req = .unauthenticated
      ∧ rpcMutatedOrMinted expected ctx req = false :=
  Proofs.rpc_unauthenticated_denied expected ctx req h

/-- A caller denied by `authenticate` gets `PermissionDenied` and never mutates
    or mints on any of the 8 RPCs. -/
theorem rpc_permission_denied {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (req : RPCRequest Id)
    (h : authenticate expected ctx = .permissionDenied) :
    evalRPC expected ctx req = .permissionDenied
      ∧ rpcMutatedOrMinted expected ctx req = false :=
  Proofs.rpc_permission_denied expected ctx req h

/-- A certless JWT caller gets `Unauthenticated` on every RPC, even when its
    JWT subject equals the configured `atelet` SPIFFE ID. -/
theorem rpc_jwt_only_denied {Id : Type} [DecidableEq Id]
    (expected : Option Id) (t : PeerTransport Id) (jwtSub : Id) (req : RPCRequest Id)
    (h : t.hasClientCert = false) :
    evalRPC expected ⟨t, some jwtSub⟩ req = .unauthenticated
      ∧ rpcMutatedOrMinted expected ⟨t, some jwtSub⟩ req = false :=
  Proofs.rpc_jwt_only_denied expected t jwtSub req h

/-- An anonymous caller with no peer or JWT gets `Unauthenticated` on every RPC. -/
theorem rpc_anon_denied {Id : Type} [DecidableEq Id]
    (expected : Option Id) (req : RPCRequest Id) :
    evalRPC expected ⟨.noPeer, none⟩ req = .unauthenticated
      ∧ rpcMutatedOrMinted expected ⟨.noPeer, none⟩ req = false :=
  Proofs.rpc_anon_denied expected req

/-- A verified non-`atelet` mTLS caller gets `PermissionDenied` on every RPC. -/
theorem rpc_non_atelet_denied {Id : Type} [DecidableEq Id]
    (sid : Id) (cert : LeafCert Id) (jwt : Option Id) (req : RPCRequest Id)
    (hv : cert.verified = true) (hne : cert.uris ≠ [some sid]) :
    evalRPC (some sid) ⟨.tlsCert cert, jwt⟩ req = .permissionDenied
      ∧ rpcMutatedOrMinted (some sid) ⟨.tlsCert cert, jwt⟩ req = false :=
  Proofs.rpc_non_atelet_denied sid cert jwt req hv hne

/-- `evalRPC` is invariant under changing the caller's bearer JWT subject. -/
theorem rpc_ignores_bearer_jwt {Id : Type} [DecidableEq Id]
    (expected : Option Id) (t : PeerTransport Id) (j1 j2 : Option Id)
    (req : RPCRequest Id) :
    evalRPC expected ⟨t, j1⟩ req = evalRPC expected ⟨t, j2⟩ req :=
  Proofs.rpc_ignores_bearer_jwt expected t j1 j2 req

/-- Every `OK` result across all 8 RPCs implies a verified `atelet` caller whose
    node satisfies `AuthorizedOnNode`. -/
theorem rpc_ok_requires_auth_and_node {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (req : RPCRequest Id)
    (h : evalRPC expected ctx req = .ok) :
    ∃ c, authenticate expected ctx = .ok c ∧ AuthorizedOnNode c.nodeName req :=
  Proofs.rpc_ok_requires_auth_and_node expected ctx req h

/-- No RPC commits a write or mints a credential unless it returns `OK`. -/
theorem rpc_mutated_implies_ok {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (req : RPCRequest Id)
    (h : rpcMutatedOrMinted expected ctx req = true) :
    evalRPC expected ctx req = .ok :=
  Proofs.rpc_mutated_implies_ok expected ctx req h

/-- Cross-node isolation: an `atelet` whose node fails `AuthorizedOnNode` never
    gets `OK` and never mutates or mints on any of the 8 RPCs. -/
theorem rpc_cross_node_isolation {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (req : RPCRequest Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : ¬ AuthorizedOnNode c.nodeName req) :
    evalRPC expected ctx req ≠ .ok
      ∧ rpcMutatedOrMinted expected ctx req = false :=
  Proofs.rpc_cross_node_isolation expected ctx c req hauth hnot

/-! ## `MintWorkerActorCertificate` and `MintWorkerActorJwt` -/

/-- Exact characterization of when `MintWorkerActorCertificate` returns `OK`. -/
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
          ∧ inp.signOk = true :=
  Proofs.mint_cert_ok_iff expected ctx inp

/-- `MintWorkerActorCertificate` returns the same code for a foreign or
    unhosted actor as for a missing actor, regardless of UID or CSR validity. -/
theorem mint_cert_hides_foreign_actor {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : MintCertInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : hostingNode a ≠ some c.nodeName) :
    evalMintCert expected ctx { inp with actor := .found a } =
      evalMintCert expected ctx { inp with actor := .notFound }
      ∧ (inp.reqValid = true →
          evalMintCert expected ctx { inp with actor := .found a } = .notFound) :=
  Proofs.mint_cert_hides_foreign_actor expected ctx c inp a hauth hnot

/-- `MintWorkerActorCertificate` hides an unassigned actor or an actor assigned
    to a different worker on the same node, even on a stale UID. -/
theorem mint_cert_hides_wrong_or_unassigned_worker {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : MintCertInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : ∀ rw, assignedWorker a = some rw → inp.reqWorker ≠ some rw) :
    evalMintCert expected ctx { inp with actor := .found a } =
      evalMintCert expected ctx { inp with actor := .notFound }
      ∧ (inp.reqValid = true →
          evalMintCert expected ctx { inp with actor := .found a } = .notFound) :=
  Proofs.mint_cert_hides_wrong_or_unassigned_worker expected ctx c inp a hauth hnot

/-- `MintWorkerActorCertificate` always refuses a `SUSPENDED` actor identically
    to a missing actor. -/
theorem mint_cert_suspended_denied {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : MintCertInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hs : a.state = .suspended) :
    evalMintCert expected ctx { inp with actor := .found a } =
      evalMintCert expected ctx { inp with actor := .notFound }
      ∧ (inp.reqValid = true →
          evalMintCert expected ctx { inp with actor := .found a } = .notFound) :=
  Proofs.mint_cert_suspended_denied expected ctx c inp a hauth hs

/-- `MintWorkerActorCertificate` returns `Aborted` only to the hosting node's
    `atelet` naming the assigned worker of a non-`SUSPENDED` actor with a
    mismatched UID. -/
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
        ∧ a.uid ≠ inp.reqActorUID :=
  Proofs.mint_cert_stale_uid_aborted_only_for_assigned expected ctx inp h

/-- Exact characterization of when `MintWorkerActorJwt` returns `OK`. -/
theorem mint_jwt_ok_iff {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : MintJwtInput Id) :
    evalMintJwt expected ctx inp = .ok ↔
      ∃ c a,
        authenticate expected ctx = .ok c
          ∧ inp.reqValid = true
          ∧ inp.actor = .found a
          ∧ hostingNode a = some c.nodeName
          ∧ a.uid = inp.reqActorUID
          ∧ inp.signOk = true :=
  Proofs.mint_jwt_ok_iff expected ctx inp

/-- `MintWorkerActorJwt` returns the same code for a foreign or unhosted actor
    as for a missing actor, regardless of UID. -/
theorem mint_jwt_hides_foreign_actor {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : MintJwtInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : hostingNode a ≠ some c.nodeName) :
    evalMintJwt expected ctx { inp with actor := .found a } =
      evalMintJwt expected ctx { inp with actor := .notFound }
      ∧ (inp.reqValid = true →
          evalMintJwt expected ctx { inp with actor := .found a } = .notFound) :=
  Proofs.mint_jwt_hides_foreign_actor expected ctx c inp a hauth hnot

/-- `MintWorkerActorJwt` returns `Aborted` only to the hosting node's `atelet`
    on a mismatched UID. -/
theorem mint_jwt_stale_uid_aborted_only_for_host {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : MintJwtInput Id)
    (h : evalMintJwt expected ctx inp = .aborted) :
    ∃ c a,
      authenticate expected ctx = .ok c
        ∧ inp.actor = .found a
        ∧ hostingNode a = some c.nodeName
        ∧ a.uid ≠ inp.reqActorUID :=
  Proofs.mint_jwt_stale_uid_aborted_only_for_host expected ctx inp h

/-- `MintWorkerActorJwt` returns `NotFound` for any actor outside
    `TransferStates` (`UNSPECIFIED`, `CRASHED`, `DELETING`, `REVERTING`). -/
theorem mint_jwt_non_transfer_denied {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : MintJwtInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hrv : inp.reqValid = true)
    (hst : isTransferState a.state = false) :
    evalMintJwt expected ctx { inp with actor := .found a } = .notFound :=
  Proofs.mint_jwt_non_transfer_denied expected ctx c inp a hauth hrv hst

/-- `buildWorkerJwtClaims` always emits `KindWorkerForActor` (never `KindActor`),
    preserves `issuer` and `audiences`, binds `node` to the caller's node and
    `actorUID` to the stored actor, and fixes `exp = iat + 3600` with
    `nbf ≤ iat` (and `nbf + 300 = iat` whenever `iat ≥ 300`). -/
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
          cl.nbf + workerActorJWTClockSkewSec = iat) :=
  Proofs.buildWorkerJwtClaims_bound issuer a caller audiences iat

/-! ## Existence hiding on worker and lifecycle RPCs -/

/-- `AcquireWorkerEpoch` hides a worker on another node (or with no node name)
    and never writes it. -/
theorem acquire_hides_foreign_worker {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : AcquireInput Id) (w : WorkerRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : w.nodeName ≠ some c.nodeName) :
    (evalAcquireEpoch expected ctx { inp with worker := .found w }).code =
      (evalAcquireEpoch expected ctx { inp with worker := .notFound }).code
      ∧ (evalAcquireEpoch expected ctx { inp with worker := .found w }).wrote = false
      ∧ (inp.reqValid = true →
          (evalAcquireEpoch expected ctx { inp with worker := .found w }).code = .notFound) :=
  Proofs.acquire_hides_foreign_worker expected ctx c inp w hauth hnot

/-- `RegisterWorker` hides a worker on another node (or with no node name)
    regardless of epoch or payload, and never writes it. -/
theorem register_hides_foreign_worker {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : RegisterInput Id) (w : WorkerRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : w.nodeName ≠ some c.nodeName) :
    (evalRegisterWorker expected ctx { inp with worker := .found w }).code =
      (evalRegisterWorker expected ctx { inp with worker := .notFound }).code
      ∧ (evalRegisterWorker expected ctx { inp with worker := .found w }).wrote = false
      ∧ (inp.reqValid = true → inp.epoch ≠ 0 → inp.ips.isEmpty = false →
          (evalRegisterWorker expected ctx { inp with worker := .found w }).code = .notFound) :=
  Proofs.register_hides_foreign_worker expected ctx c inp w hauth hnot

/-- `SetWorkerSandboxRuntimes` hides a worker on another node (or with no node
    name) regardless of epoch or sandbox class, and never writes it. -/
theorem set_runtimes_hides_foreign_worker {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : SetRuntimesInput Id) (w : WorkerRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : w.nodeName ≠ some c.nodeName) :
    (evalSetSandboxRuntimes expected ctx { inp with worker := .found w }).code =
      (evalSetSandboxRuntimes expected ctx { inp with worker := .notFound }).code
      ∧ (evalSetSandboxRuntimes expected ctx { inp with worker := .found w }).wrote = false
      ∧ (inp.reqValid = true → inp.epoch ≠ 0 → inp.classes.length = 1 →
          (evalSetSandboxRuntimes expected ctx { inp with worker := .found w }).code = .notFound) :=
  Proofs.set_runtimes_hides_foreign_worker expected ctx c inp w hauth hnot

/-- `RequestActorSuspend` hides a foreign worker without calling `SuspendActor`. -/
theorem suspend_hides_foreign_worker {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : SuspendInput Id) (w : WorkerRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : w.nodeName ≠ some c.nodeName) :
    evalRequestSuspend expected ctx { inp with worker := .found w } =
      evalRequestSuspend expected ctx { inp with worker := .notFound }
      ∧ (evalRequestSuspend expected ctx { inp with worker := .found w }).reachedWorkflow = false :=
  Proofs.suspend_hides_foreign_worker expected ctx c inp w hauth hnot

/-- `RequestActorSuspend` hides an actor with a stale UID or assigned to
    another worker without calling `SuspendActor`. -/
theorem suspend_hides_unhosted_actor {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : SuspendInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : a.uid ≠ inp.reqActorUID ∨ assignedWorker a ≠ some inp.reqWorker) :
    evalRequestSuspend expected ctx { inp with actor := .found a } =
      evalRequestSuspend expected ctx { inp with actor := .notFound }
      ∧ (evalRequestSuspend expected ctx { inp with actor := .found a }).reachedWorkflow = false :=
  Proofs.suspend_hides_unhosted_actor expected ctx c inp a hauth hnot

/-- When `SuspendActor` returns `Aborted` and the re-check finds the actor no
    longer hosted, `RequestActorSuspend` returns `NotFound`. -/
theorem suspend_aborted_recheck_hides_moved {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : SuspendInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hrv : inp.reqValid = true)
    (hpre : authorizeHostedActor c.nodeName inp.reqWorker inp.reqActorUID
      inp.worker inp.actor = .ok a)
    (hctrl : inp.control = .aborted)
    (hrec : inp.recheck = .notFound) :
    evalRequestSuspend expected ctx inp = ⟨.notFound, true, false⟩ :=
  Proofs.suspend_aborted_recheck_hides_moved expected ctx c inp a hauth hrv hpre hctrl hrec

/-- `ReportActorCrashed` hides a foreign worker without entering the workflow. -/
theorem crash_hides_foreign_worker {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : CrashInput Id) (w : WorkerRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : w.nodeName ≠ some c.nodeName) :
    evalReportCrashed expected ctx { inp with worker := .found w } =
      evalReportCrashed expected ctx { inp with worker := .notFound }
      ∧ (evalReportCrashed expected ctx { inp with worker := .found w }).reachedWorkflow = false :=
  Proofs.crash_hides_foreign_worker expected ctx c inp w hauth hnot

/-- `ReportActorCrashed` hides an actor with a stale UID or assigned to another
    worker without entering the workflow. -/
theorem crash_hides_unhosted_actor {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : CrashInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : a.uid ≠ inp.reqActorUID ∨ assignedWorker a ≠ some inp.reqWorker) :
    evalReportCrashed expected ctx { inp with actor := .found a } =
      evalReportCrashed expected ctx { inp with actor := .notFound }
      ∧ (evalReportCrashed expected ctx { inp with actor := .found a }).reachedWorkflow = false :=
  Proofs.crash_hides_unhosted_actor expected ctx c inp a hauth hnot

/-- `ReportActorCrashed` returns `OK` only when the actor read under the lease
    is `RUNNING`. -/
theorem crash_ok_requires_running {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : CrashInput Id)
    (h : (evalReportCrashed expected ctx inp).code = .ok) :
    ∃ a2, inp.underLeaseActor = .found a2 ∧ a2.state = .running :=
  Proofs.crash_ok_requires_running expected ctx inp h

/-- If the actor moved or was recreated before the under-lease check,
    `ReportActorCrashed` returns `NotFound` without writing. -/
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
    evalReportCrashed expected ctx inp = ⟨.notFound, true, false⟩ :=
  Proofs.crash_under_lease_moved_not_found expected ctx c inp a a2 hauth hrv hpre hl hu hnot

/-- `ReportActorSnapshotState` hides an actor placed elsewhere or with a stale
    UID without attempting to acquire its lease. -/
theorem snapshot_hides_unplaced_or_stale_actor {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : ReportSnapshotInput Id) (a : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnot : a.uid ≠ inp.reqActorUID ∨ a.assignedNode ≠ some c.nodeName) :
    evalReportSnapshotState expected ctx { inp with actor := .found a } =
      evalReportSnapshotState expected ctx { inp with actor := .notFound }
      ∧ (evalReportSnapshotState expected ctx { inp with actor := .found a }).reachedWorkflow = false
      ∧ (inp.reqValid = true →
          (evalReportSnapshotState expected ctx { inp with actor := .found a }).code = .notFound) :=
  Proofs.snapshot_hides_unplaced_or_stale_actor expected ctx c inp a hauth hnot

/-- `ReportActorSnapshotState` returns `OK` only when the actor read under the
    lease is `SUSPENDED`, `RUNNING`, or `CRASHED`. -/
theorem snapshot_ok_requires_stable_state {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : ReportSnapshotInput Id)
    (h : (evalReportSnapshotState expected ctx inp).code = .ok) :
    ∃ a2, inp.underLeaseActor = .found a2
      ∧ (a2.state = .suspended ∨ a2.state = .running ∨ a2.state = .crashed) :=
  Proofs.snapshot_ok_requires_stable_state expected ctx inp h

/-- If the actor moved or was recreated before the under-lease check,
    `ReportActorSnapshotState` returns `NotFound` without writing. -/
theorem snapshot_under_lease_moved_not_found {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (inp : ReportSnapshotInput Id) (a a2 : ActorRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hrv : inp.reqValid = true)
    (hpre : loadReportedActor c.nodeName inp.reqActorUID inp.actor = .ok a)
    (hl : inp.lease = .acquired ∨ inp.lease = .conflict)
    (hu : inp.underLeaseActor = .found a2)
    (hnot : a2.uid ≠ inp.reqActorUID ∨ a2.assignedNode ≠ some c.nodeName) :
    evalReportSnapshotState expected ctx inp = ⟨.notFound, true, false⟩ :=
  Proofs.snapshot_under_lease_moved_not_found expected ctx c inp a a2 hauth hrv hpre hl hu hnot

/-! ## Worker epoch monotonicity, fencing, and trace invariants -/

/-- `AcquireWorkerEpoch` increments `issuedEpoch` by 1 and leaves
    `registeredEpoch`, IPs, capacity, and sandbox classes unchanged. -/
theorem acquire_ok_increments_issued {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (w : WorkerRecord Id)
    (hauth : authenticate expected ctx = .ok c)
    (hnode : w.nodeName = some c.nodeName) :
    evalAcquireEpoch expected ctx ⟨true, .found w, .ok⟩ =
      ⟨.ok, true, some { w with issuedEpoch := w.issuedEpoch + 1 }⟩ :=
  Proofs.acquire_ok_increments_issued expected ctx c w hauth hnode

/-- `RegisterWorker` rejects an unissued (`> issuedEpoch`) or superseded
    (`< registeredEpoch`) epoch with `FailedPrecondition` and no write. -/
theorem register_rejects_unissued_or_stale {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (w : WorkerRecord Id) (epoch : Nat) (ips : List Id) (cap : Id) (wr : WriteOutcome)
    (hauth : authenticate expected ctx = .ok c)
    (hnode : w.nodeName = some c.nodeName)
    (hpos : epoch ≠ 0) (hips : ips.isEmpty = false)
    (hbad : epoch > w.issuedEpoch ∨ epoch < w.registeredEpoch) :
    evalRegisterWorker expected ctx ⟨true, epoch, ips, cap, .found w, wr⟩ =
      ⟨.failedPrecondition, false, some w⟩ :=
  Proofs.register_rejects_unissued_or_stale expected ctx c w epoch ips cap wr hauth hnode hpos hips hbad

/-- Re-sending `registeredEpoch` with identical IPs and capacity returns `OK`
    without writing, keeping `sandboxClasses` intact. -/
theorem register_idempotent_retry_no_write {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (w : WorkerRecord Id) (cap : Id) (wr : WriteOutcome)
    (hauth : authenticate expected ctx = .ok c)
    (hnode : w.nodeName = some c.nodeName)
    (hinv : WorkerInv w)
    (hpos : w.registeredEpoch ≠ 0) (hips : w.ips.isEmpty = false)
    (hcap : w.capacity = some cap) :
    evalRegisterWorker expected ctx ⟨true, w.registeredEpoch, w.ips, cap, .found w, wr⟩ =
      ⟨.ok, false, some w⟩ :=
  Proofs.register_idempotent_retry_no_write expected ctx c w cap wr hauth hnode hinv hpos hips hcap

/-- Registering a strictly higher issued epoch activates it, replaces IPs and
    capacity, and clears `sandboxClasses`. -/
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
          capacity := some cap }⟩ :=
  Proofs.register_new_epoch_clears_sandbox expected ctx c w epoch ips cap hauth hnode hips hgt hle

/-- `SetWorkerSandboxRuntimes` rejects any epoch other than `registeredEpoch`
    (older or acquired-but-unregistered) with `FailedPrecondition`. -/
theorem set_runtimes_fenced_by_registered_epoch {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (c : Caller Id)
    (w : WorkerRecord Id) (epoch : Nat) (classes : List (SandboxEntry Id)) (wr : WriteOutcome)
    (hauth : authenticate expected ctx = .ok c)
    (hnode : w.nodeName = some c.nodeName)
    (hpos : epoch ≠ 0) (hlen : classes.length = 1)
    (hne : epoch ≠ w.registeredEpoch) :
    evalSetSandboxRuntimes expected ctx ⟨true, epoch, classes, .found w, wr⟩ =
      ⟨.failedPrecondition, false, some w⟩ :=
  Proofs.set_runtimes_fenced_by_registered_epoch expected ctx c w epoch classes wr hauth hnode hpos hlen hne

/-- Any worker operation from an unauthenticated or foreign-node caller leaves
    the worker unchanged without writing. -/
theorem stepWorker_unauthorized_unchanged {Id : Type} [DecidableEq Id]
    (expected : Option Id) (w : WorkerRecord Id) (op : WorkerOp Id)
    (hnot : ∀ c, authenticate expected op.ctx = .ok c → w.nodeName ≠ some c.nodeName) :
    (stepWorker expected w op).wrote = false
      ∧ (stepWorker expected w op).next = w :=
  Proofs.stepWorker_unauthorized_unchanged expected w op hnot

/-- A single `stepWorker` preserves `WorkerInv`, epoch monotonicity, node
    immutability, same-epoch registration immutability, and same-epoch sandbox
    class stickiness. -/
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
          recordedSandboxClass w' = some cls) :=
  Proofs.stepWorker_preserves_invariants expected w op hinv

/-- Across any finite trace of `WorkerOp`s, `WorkerInv`, epoch monotonicity,
    node immutability, same-epoch registration immutability, and same-epoch
    sandbox class stickiness all hold. -/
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
          recordedSandboxClass w' = some cls) :=
  Proofs.runWorker_preserves_invariants expected w ops hinv

/-! ## Snapshot detach and promotion -/

/-- Promoting a pending snapshot from a node report requires a non-completed
    snapshot with matching UUID, URI, and locality on the reporting node. -/
theorem promote_requires_caller_node_locality {Id : Type} [DecidableEq Id]
    (node : Id) (snap : SnapshotEntry Id) (repUUID repURI : Id)
    (h : canPromoteReportedDurable node snap repUUID repURI = true) :
    snap.uuid = repUUID ∧ snap.uri = repURI ∧ snap.locality = some node
      ∧ snap.completed = false :=
  Proofs.promote_requires_caller_node_locality node snap repUUID repURI h

/-- `applyDetach` leaves snapshots on other nodes and snapshots above `upTo`
    intact. -/
theorem detach_preserves_other_node_locality {Id : Type} [DecidableEq Id]
    (state : ActorState) (assignedNode : Option Id)
    (snaps : List (SnapshotEntry Id)) (node : Id) (upTo : Nat)
    (assigned' : Option Id) (snaps' : List (SnapshotEntry Id))
    (hok : applyDetach state assignedNode snaps node upTo = .ok (assigned', snaps'))
    (s : SnapshotEntry Id) (hmem : s ∈ snaps)
    (hkeep : s.locality ≠ some node ∨ upTo < s.gen) :
    s ∈ snaps' :=
  Proofs.detach_preserves_other_node_locality state assignedNode snaps node upTo assigned' snaps' hok s hmem hkeep

/-- `applyDetach` clears `assignedNode` only when the actor is `SUSPENDED`, was
    placed on `node`, and has no remaining snapshot with locality `node`. -/
theorem detach_assigned_node_rule {Id : Type} [DecidableEq Id]
    (state : ActorState) (assignedNode : Option Id)
    (snaps : List (SnapshotEntry Id)) (node : Id) (upTo : Nat)
    (assigned' : Option Id) (snaps' : List (SnapshotEntry Id))
    (hok : applyDetach state assignedNode snaps node upTo = .ok (assigned', snaps')) :
    (assigned' = assignedNode)
      ∨ (assigned' = none
          ∧ state = .suspended
          ∧ assignedNode = some node
          ∧ ∀ s ∈ snaps', s.locality ≠ some node) :=
  Proofs.detach_assigned_node_rule state assignedNode snaps node upTo assigned' snaps' hok

/-! ## Non-vacuity witnesses -/

/-- Witness showing `authenticate` accepts a valid `atelet` mTLS certificate and
    rejects a certless JWT caller claiming the same SPIFFE ID, an otherwise
    valid certificate with a different SPIFFE ID, a certificate whose only
    missing `PodIdentity` field is `nodeName`, and a malformed `PodIdentity`
    extension. -/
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
            ⟨.tlsCert ⟨true, false, [some sid], [.malformed]⟩, none⟩ = .permissionDenied :=
  Proofs.witness_auth_allow_and_rejections

/-- For each of the 8 `WorkerRPC`s, witness a request that succeeds and mutates
    or mints for the hosting node's `atelet`, while a distinct authenticated
    `atelet` on another node gets `NotFound` without mutating or minting. -/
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
        ∧ rpcMutatedOrMinted (some sid) otherCtx req = false :=
  Proofs.witness_every_rpc_allow_and_cross_node_not_found rpc

/-- Witness showing `MintWorkerActorCertificate` and `MintWorkerActorJwt`
    behavior on `RUNNING` vs `SUSPENDED` actors, same-node wrong worker,
    foreign node, and stale UID. -/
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
        ∧ evalMintJwt (some sid) otherCtx ⟨true, stale, .found suspended, true⟩ = .notFound :=
  Proofs.witness_mint_cert_vs_jwt_suspended_and_stale_uid

/-- Witness for a full worker epoch trace: epoch 1 records non-empty sandbox
    classes, epoch 2 clears them, stale and unissued epochs are refused, and
    runtime reporting is allowed only at epoch 2. -/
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
            ∧ (stepWorker (some sid) w1 (.setRuntimes hostCtx true 2 [⟨1, 2⟩] .ok)).code = .ok :=
  Proofs.witness_worker_epoch_lifecycle

/-- Witness showing `canPromoteReportedDurable` accepts only a pending snapshot
    on the local node, and `applyDetach` releases a `SUSPENDED` actor while
    keeping a second node's snapshot at or below `upTo`, keeps a `RUNNING`
    actor placed, and refuses a non-durable detach on a `SUSPENDED` actor. -/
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
            .error .failedPrecondition :=
  Proofs.witness_detach_releases_suspended_and_keeps_other_node

end SubstrateFormal.WorkerService.Spec
