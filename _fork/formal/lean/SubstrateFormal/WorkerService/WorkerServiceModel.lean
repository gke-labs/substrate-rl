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

/-!
# WorkerService security contract and decision model

Executable, total Lean 4 model of the target authorization, error-code, and
state-transition contract for `cmd/ateapi/internal/ateletauth` and the 8
`authorizedInHandler` RPCs of `substrate.ateapi.v1.WorkerService` in
`cmd/ateapi/internal/workerservice`:

1. `ateletauth.Authenticate` and `substratex509.PodIdentityFromCertificate`
   (mTLS peer certificate, single verified SPIFFE URI SAN, and non-empty
   `PodIdentity` extension fields), parameterized over an unbounded `Id` type
   with `DecidableEq`.
2. `controlapi.HostingNode` and `resources.TransferStates` across all 8
   `ActorState` values.
3. Authorization and error-code decisions for all 8 `WorkerService` RPCs,
   including `controlapi.ActorWorkflow.CrashActorReportedByWorker` and
   `controlapi.ActorWorkflow.ApplyReportedSnapshotState` placement, UID, lease,
   and state checks.
4. Stateful worker epoch transitions (`AcquireWorkerEpoch`, `RegisterWorker`,
   `SetWorkerSandboxRuntimes`) and snapshot detach/promotion helpers.

Empty Go strings for identifiers (SPIFFE IDs, node names, worker names, and
`PodIdentity` fields) are represented as `none : Option Id`.

Modeling assumptions:
- `AuthorizedOnNode` for `reportActorCrashed` and `requestActorSuspend` assumes
  `inp.worker` is the store lookup keyed by `inp.reqWorker` (`WorkerRecord`
  omits its own name field) and checks `w.nodeName = some node` and
  `assignedWorker a = some inp.reqWorker` without separately checking
  `assignedWorkerNode a = some node`.
- `evalReportCrashed` and `evalReportSnapshotState` reuse `underLeaseActor` for
  the actor re-read after `lease = .conflict`, and return `mapWriteOutcome`
  directly on `write = .conflict` without modeling a second re-read after a
  failed write.
- `canPromoteReportedDurable` and `buildWorkerJwtClaims` are standalone helpers
  not called by `evalReportSnapshotState` or `evalMintJwt`.
  `buildWorkerJwtClaims` uses truncating `Nat` subtraction for
  `nbf := iat - workerActorJWTClockSkewSec` (so `nbf = 0` when `iat < 300`, and
  `nbf + 300 = iat` when `iat ≥ 300`).
-/

namespace SubstrateFormal.WorkerService

/-! ## gRPC status codes and RPC catalog -/

/-- gRPC status codes returned by `WorkerService` handlers and `ateletauth`. -/
inductive Code where
  | ok
  | invalidArgument
  | notFound
  | permissionDenied
  | failedPrecondition
  | aborted
  | internal
  | unauthenticated
  deriving DecidableEq

def Code.name : Code → String
  | .ok => "OK"
  | .invalidArgument => "InvalidArgument"
  | .notFound => "NotFound"
  | .permissionDenied => "PermissionDenied"
  | .failedPrecondition => "FailedPrecondition"
  | .aborted => "Aborted"
  | .internal => "Internal"
  | .unauthenticated => "Unauthenticated"

/-- The 8 `authorizedInHandler` RPCs of `substrate.ateapi.v1.WorkerService`
    registered in `cmd/ateapi/internal/authz/registry.go`. -/
inductive WorkerRPC where
  | acquireWorkerEpoch
  | registerWorker
  | setWorkerSandboxRuntimes
  | reportActorCrashed
  | requestActorSuspend
  | mintWorkerActorCertificate
  | mintWorkerActorJwt
  | reportActorSnapshotState
  deriving DecidableEq

def serviceName : String := "substrate.ateapi.v1.WorkerService"

def WorkerRPC.methodName : WorkerRPC → String
  | .acquireWorkerEpoch => "AcquireWorkerEpoch"
  | .registerWorker => "RegisterWorker"
  | .setWorkerSandboxRuntimes => "SetWorkerSandboxRuntimes"
  | .reportActorCrashed => "ReportActorCrashed"
  | .requestActorSuspend => "RequestActorSuspend"
  | .mintWorkerActorCertificate => "MintWorkerActorCertificate"
  | .mintWorkerActorJwt => "MintWorkerActorJwt"
  | .reportActorSnapshotState => "ReportActorSnapshotState"

def WorkerRPC.fullMethodName (r : WorkerRPC) : String :=
  "/" ++ serviceName ++ "/" ++ r.methodName

def allWorkerRPCs : List WorkerRPC :=
  [ .acquireWorkerEpoch
  , .registerWorker
  , .setWorkerSandboxRuntimes
  , .reportActorCrashed
  , .requestActorSuspend
  , .mintWorkerActorCertificate
  , .mintWorkerActorJwt
  , .reportActorSnapshotState ]

/-! ## Actor lifecycle states and hosting (`actorstate.go`, `hosting.go`) -/

/-- All 8 values of `ateapi.ActorState` in `api/ateapi/v1/ateapi.proto`. -/
inductive ActorState where
  | unspecified
  | resuming
  | running
  | suspending
  | suspended
  | crashed
  | deleting
  | reverting
  deriving DecidableEq

def ActorState.name : ActorState → String
  | .unspecified => "ACTOR_STATE_UNSPECIFIED"
  | .resuming => "ACTOR_STATE_RESUMING"
  | .running => "ACTOR_STATE_RUNNING"
  | .suspending => "ACTOR_STATE_SUSPENDING"
  | .suspended => "ACTOR_STATE_SUSPENDED"
  | .crashed => "ACTOR_STATE_CRASHED"
  | .deleting => "ACTOR_STATE_DELETING"
  | .reverting => "ACTOR_STATE_REVERTING"

def allActorStates : List ActorState :=
  [ .unspecified, .resuming, .running, .suspending
  , .suspended, .crashed, .deleting, .reverting ]

/-- Mirrors `resources.TransferStates` in `internal/resources/actorstate.go`. -/
def transferStates : List ActorState :=
  [ .resuming, .running, .suspending, .suspended ]

def isTransferState : ActorState → Bool
  | .resuming | .running | .suspending | .suspended => true
  | .unspecified | .crashed | .deleting | .reverting => false

/-! ## `atelet` authentication (`ateletauth.go`, `substratex509.go`) -/

/-- Decoded `substratex509.PodIdentity` before empty-field validation. -/
structure PodIdentityRaw (Id : Type) where
  ns : Option Id
  serviceAccountName : Option Id
  serviceAccountUID : Option Id
  podName : Option Id
  podUID : Option Id
  nodeName : Option Id
  nodeUID : Option Id
  deriving DecidableEq

/-- Validated `substratex509.PodIdentity` with all 7 fields non-empty. -/
structure PodIdentity (Id : Type) where
  ns : Id
  serviceAccountName : Id
  serviceAccountUID : Id
  podName : Id
  podUID : Id
  nodeName : Id
  nodeUID : Id
  deriving DecidableEq

/-- Mirrors `substratex509.validatePodIdentity`: rejects any empty field. -/
def validatePodIdentity {Id : Type} (raw : PodIdentityRaw Id) : Option (PodIdentity Id) :=
  match raw.ns, raw.serviceAccountName, raw.serviceAccountUID,
        raw.podName, raw.podUID, raw.nodeName, raw.nodeUID with
  | some ns, some sa, some saUID, some pod, some podUID, some node, some nodeUID =>
      some ⟨ns, sa, saUID, pod, podUID, node, nodeUID⟩
  | _, _, _, _, _, _, _ => none

/-- One X.509 extension carrying `oidPodIdentity`. -/
inductive PodIdExt (Id : Type) where
  | malformed
  | decoded (raw : PodIdentityRaw Id)
  deriving DecidableEq

/-- Outcome of `substratex509.PodIdentityFromCertificate`. -/
inductive PodIdResult (Id : Type) where
  | missing
  | invalid
  | ok (identity : PodIdentity Id)
  deriving DecidableEq

/-- Mirrors `substratex509.PodIdentityFromCertificate`: requires exactly one
    `oidPodIdentity` extension that decodes cleanly and passes
    `validatePodIdentity`. -/
def parsePodIdentity {Id : Type} : List (PodIdExt Id) → PodIdResult Id
  | [] => .missing
  | [.malformed] => .invalid
  | [.decoded raw] =>
      match validatePodIdentity raw with
      | some pid => .ok pid
      | none => .invalid
  | _ :: _ :: _ => .invalid

/-- Leaf client certificate presented on a TLS connection. `uris` stores each
    URI SAN, with `none` representing an empty URI string. -/
structure LeafCert (Id : Type) where
  verified : Bool
  isCA : Bool
  uris : List (Option Id)
  podIdExts : List (PodIdExt Id)
  deriving DecidableEq

/-- Transport-level peer state extracted from `peer.FromContext`. -/
inductive PeerTransport (Id : Type) where
  | noPeer
  | nonTLS
  | tlsNoCert
  | tlsCert (cert : LeafCert Id)
  deriving DecidableEq

def PeerTransport.hasClientCert {Id : Type} : PeerTransport Id → Bool
  | .tlsCert _ => true
  | .noPeer | .nonTLS | .tlsNoCert => false

/-- Caller context reaching a `WorkerService` handler. `bearerJWT` records an
    optional JWT principal subject (for example from `apiauthn`), which
    `ateletauth.Authenticate` never trusts. -/
structure CallerContext (Id : Type) where
  transport : PeerTransport Id
  bearerJWT : Option Id
  deriving DecidableEq

/-- Verified `ateletauth.Caller`. -/
structure Caller (Id : Type) where
  podName : Id
  nodeName : Id
  deriving DecidableEq

/-- Outcome of `authenticate`. -/
inductive AuthResult (Id : Type) where
  | ok (caller : Caller Id)
  | unauthenticated
  | permissionDenied
  deriving DecidableEq

def AuthResult.code {Id : Type} : AuthResult Id → Code
  | .ok _ => .ok
  | .unauthenticated => .unauthenticated
  | .permissionDenied => .permissionDenied

/-- Target contract for `ateletauth.Authenticate`: requires a verified,
    non-CA mTLS leaf certificate whose sole URI SAN equals the non-empty
    configured `atelet` SPIFFE ID, plus a single valid `PodIdentity`
    extension. -/
def authenticate {Id : Type} [DecidableEq Id]
    (expectedSpiffeID : Option Id) (ctx : CallerContext Id) : AuthResult Id :=
  match ctx.transport with
  | .noPeer | .nonTLS | .tlsNoCert => .unauthenticated
  | .tlsCert cert =>
      if !cert.verified then
        .unauthenticated
      else
        match expectedSpiffeID with
        | none => .permissionDenied
        | some expected =>
            if cert.isCA then
              .permissionDenied
            else if decide (cert.uris = [some expected]) then
              match parsePodIdentity cert.podIdExts with
              | .ok pid => .ok ⟨pid.podName, pid.nodeName⟩
              | .missing | .invalid => .permissionDenied
            else
              .permissionDenied

/-! ## Store primitives, actors, and workers -/

/-- Result of reading a single record from `store.Interface`. -/
inductive Lookup (α : Type) where
  | notFound
  | err
  | found (val : α)
  deriving DecidableEq

/-- Result of a precondition-guarded store write. -/
inductive WriteOutcome where
  | ok
  | notFound
  | conflict
  | err
  deriving DecidableEq

/-- Mirrors `workerWriteError` and `actorWriteError` on `store` outcomes. -/
def mapWriteOutcome : WriteOutcome → Code
  | .ok => .ok
  | .notFound => .notFound
  | .conflict => .aborted
  | .err => .internal

/-- Result of `ActorWorkflow.acquireActorLease`. -/
inductive LeaseOutcome where
  | acquired
  | conflict
  | err
  deriving DecidableEq

/-- Authorization-relevant fields of `ateapi.WorkerAssignment`. -/
structure WorkerAssignment (Id : Type) where
  worker : Option Id
  nodeName : Option Id
  deriving DecidableEq

/-- Authorization-relevant fields of `ateapi.Actor`. -/
structure ActorRecord (Id : Type) where
  uid : Id
  state : ActorState
  assignedNode : Option Id
  workerAssignment : Option (WorkerAssignment Id)
  deriving DecidableEq

def assignedWorker {Id : Type} (a : ActorRecord Id) : Option Id :=
  match a.workerAssignment with
  | none => none
  | some wa => wa.worker

def assignedWorkerNode {Id : Type} (a : ActorRecord Id) : Option Id :=
  match a.workerAssignment with
  | none => none
  | some wa => wa.nodeName

/-- Mirrors `controlapi.HostingNode` in `cmd/ateapi/internal/controlapi/hosting.go`. -/
def hostingNode {Id : Type} (a : ActorRecord Id) : Option Id :=
  if !isTransferState a.state then
    none
  else if decide (a.state = .suspended) then
    a.assignedNode
  else
    assignedWorkerNode a

/-- Mirrors `Server.checkActorOnNode` in `cmd/ateapi/internal/workerservice/jwt.go`. -/
def checkActorOnNode {Id : Type} [DecidableEq Id]
    (a : ActorRecord Id) (callerNode : Id) : Bool :=
  decide (hostingNode a = some callerNode)

/-- Mirrors `controlapi.actorOnNode` with a non-empty caller node. -/
def actorOnNode {Id : Type} [DecidableEq Id]
    (a : ActorRecord Id) (callerNode : Id) : Bool :=
  decide (a.assignedNode = some callerNode)

/-- One canonicalized `ateapi.WorkerSandboxClass` entry. `payload` abstracts
    the normalized default runtime, restorable runtimes, and capabilities. -/
structure SandboxEntry (Id : Type) where
  sandboxClass : Id
  payload : Id
  deriving DecidableEq

/-- Authorization- and epoch-relevant fields of `ateapi.Worker`. -/
structure WorkerRecord (Id : Type) where
  nodeName : Option Id
  issuedEpoch : Nat
  registeredEpoch : Nat
  ips : List Id
  capacity : Option Id
  sandboxClasses : List (SandboxEntry Id)
  deriving DecidableEq

/-- Mirrors `hardware.SandboxClass` in `internal/hardware/hardware.go`. -/
def recordedSandboxClass {Id : Type} (w : WorkerRecord Id) : Option Id :=
  match w.sandboxClasses with
  | [] => none
  | c :: _ => some c.sandboxClass

/-- Mirrors `validateSandboxClasses` in `cmd/ateapi/internal/workerservice/register.go`. -/
def validateSandboxClasses {Id : Type} [DecidableEq Id]
    (recorded : Option Id) (classes : List (SandboxEntry Id)) : Bool :=
  match recorded with
  | none => true
  | some recCls => classes.all (fun c => decide (c.sandboxClass = recCls))

/-- Mirrors `Server.workerOnCallerNode`: a worker on another node (or with no
    node name) returns `NotFound`, matching an absent worker. -/
def workerOnCallerNode {Id : Type} [DecidableEq Id]
    (callerNode : Id) (lookup : Lookup (WorkerRecord Id)) : Except Code (WorkerRecord Id) :=
  match lookup with
  | .notFound => .error .notFound
  | .err => .error .internal
  | .found w =>
      if decide (w.nodeName = some callerNode) then
        .ok w
      else
        .error .notFound

/-! ## Worker registration and epoch RPCs (`register.go`) -/

/-- Outcome of a worker-scoped RPC, including whether a store write committed
    and the resulting worker record when the input lookup found one. -/
structure WorkerResult (Id : Type) where
  code : Code
  wrote : Bool
  worker : Option (WorkerRecord Id)
  deriving DecidableEq

def Lookup.toOption {α : Type} : Lookup α → Option α
  | .found v => some v
  | .notFound | .err => none

structure AcquireInput (Id : Type) where
  reqValid : Bool
  worker : Lookup (WorkerRecord Id)
  write : WriteOutcome
  deriving DecidableEq

def evalAcquireEpoch {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : AcquireInput Id) : WorkerResult Id :=
  match authenticate expected ctx with
  | .unauthenticated => ⟨.unauthenticated, false, inp.worker.toOption⟩
  | .permissionDenied => ⟨.permissionDenied, false, inp.worker.toOption⟩
  | .ok caller =>
      if !inp.reqValid then
        ⟨.invalidArgument, false, inp.worker.toOption⟩
      else
        match workerOnCallerNode caller.nodeName inp.worker with
        | .error c => ⟨c, false, inp.worker.toOption⟩
        | .ok w =>
            match inp.write with
            | .ok => ⟨.ok, true, some { w with issuedEpoch := w.issuedEpoch + 1 }⟩
            | other => ⟨mapWriteOutcome other, false, some w⟩

structure RegisterInput (Id : Type) where
  reqValid : Bool
  epoch : Nat
  ips : List Id
  capacity : Id
  worker : Lookup (WorkerRecord Id)
  write : WriteOutcome
  deriving DecidableEq

def evalRegisterWorker {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : RegisterInput Id) : WorkerResult Id :=
  match authenticate expected ctx with
  | .unauthenticated => ⟨.unauthenticated, false, inp.worker.toOption⟩
  | .permissionDenied => ⟨.permissionDenied, false, inp.worker.toOption⟩
  | .ok caller =>
      if !inp.reqValid || decide (inp.epoch = 0) || inp.ips.isEmpty then
        ⟨.invalidArgument, false, inp.worker.toOption⟩
      else
        match workerOnCallerNode caller.nodeName inp.worker with
        | .error c => ⟨c, false, inp.worker.toOption⟩
        | .ok w =>
            if decide (inp.epoch > w.issuedEpoch) then
              ⟨.failedPrecondition, false, some w⟩
            else if decide (inp.epoch < w.registeredEpoch) then
              ⟨.failedPrecondition, false, some w⟩
            else if decide (inp.epoch = w.registeredEpoch) then
              if decide (w.ips = inp.ips) && decide (w.capacity = some inp.capacity) then
                ⟨.ok, false, some w⟩
              else
                ⟨.failedPrecondition, false, some w⟩
            else
              match inp.write with
              | .ok =>
                  ⟨.ok, true, some
                    { w with
                      registeredEpoch := inp.epoch
                      sandboxClasses := []
                      ips := inp.ips
                      capacity := some inp.capacity }⟩
              | other => ⟨mapWriteOutcome other, false, some w⟩

structure SetRuntimesInput (Id : Type) where
  reqValid : Bool
  epoch : Nat
  classes : List (SandboxEntry Id)
  worker : Lookup (WorkerRecord Id)
  write : WriteOutcome
  deriving DecidableEq

def evalSetSandboxRuntimes {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : SetRuntimesInput Id) : WorkerResult Id :=
  match authenticate expected ctx with
  | .unauthenticated => ⟨.unauthenticated, false, inp.worker.toOption⟩
  | .permissionDenied => ⟨.permissionDenied, false, inp.worker.toOption⟩
  | .ok caller =>
      if !inp.reqValid || decide (inp.epoch = 0) || decide (inp.classes.length ≠ 1) then
        ⟨.invalidArgument, false, inp.worker.toOption⟩
      else
        match workerOnCallerNode caller.nodeName inp.worker with
        | .error c => ⟨c, false, inp.worker.toOption⟩
        | .ok w =>
            if decide (inp.epoch ≠ w.registeredEpoch) then
              ⟨.failedPrecondition, false, some w⟩
            else if !validateSandboxClasses (recordedSandboxClass w) inp.classes then
              ⟨.failedPrecondition, false, some w⟩
            else if decide (w.sandboxClasses = inp.classes) then
              ⟨.ok, false, some w⟩
            else
              match inp.write with
              | .ok => ⟨.ok, true, some { w with sandboxClasses := inp.classes }⟩
              | other => ⟨mapWriteOutcome other, false, some w⟩

/-- One stateful operation applied to a single stored `WorkerRecord`. -/
inductive WorkerOp (Id : Type) where
  | acquire (ctx : CallerContext Id) (reqValid : Bool) (write : WriteOutcome)
  | register (ctx : CallerContext Id) (reqValid : Bool) (epoch : Nat)
      (ips : List Id) (capacity : Id) (write : WriteOutcome)
  | setRuntimes (ctx : CallerContext Id) (reqValid : Bool) (epoch : Nat)
      (classes : List (SandboxEntry Id)) (write : WriteOutcome)
  deriving DecidableEq

def WorkerOp.ctx {Id : Type} : WorkerOp Id → CallerContext Id
  | .acquire c _ _ => c
  | .register c _ _ _ _ _ => c
  | .setRuntimes c _ _ _ _ => c

structure WorkerStepResult (Id : Type) where
  code : Code
  wrote : Bool
  next : WorkerRecord Id
  deriving DecidableEq

def stepWorker {Id : Type} [DecidableEq Id]
    (expected : Option Id) (w : WorkerRecord Id) (op : WorkerOp Id) : WorkerStepResult Id :=
  let res :=
    match op with
    | .acquire ctx rv wr =>
        evalAcquireEpoch expected ctx ⟨rv, .found w, wr⟩
    | .register ctx rv ep ips cap wr =>
        evalRegisterWorker expected ctx ⟨rv, ep, ips, cap, .found w, wr⟩
    | .setRuntimes ctx rv ep cls wr =>
        evalSetSandboxRuntimes expected ctx ⟨rv, ep, cls, .found w, wr⟩
  ⟨res.code, res.wrote, res.worker.getD w⟩

def runWorker {Id : Type} [DecidableEq Id]
    (expected : Option Id) (w : WorkerRecord Id) : List (WorkerOp Id) → WorkerRecord Id
  | [] => w
  | op :: rest => runWorker expected (stepWorker expected w op).next rest

/-- Core epoch invariant: no registered epoch exceeds the highest issued epoch. -/
def WorkerInv {Id : Type} (w : WorkerRecord Id) : Prop :=
  w.registeredEpoch ≤ w.issuedEpoch

/-! ## Credential minting RPCs (`certificate.go`, `jwt.go`, `actoridjwt.go`) -/

structure MintCertInput (Id : Type) where
  reqValid : Bool
  reqWorker : Option Id
  reqActorUID : Id
  actor : Lookup (ActorRecord Id)
  csrValid : Bool
  signOk : Bool
  deriving DecidableEq

/-- Target contract for `Server.MintWorkerActorCertificate`. Checks
    authentication, request validity, actor lookup, hosting node, non-suspended
    state, and assigned-worker binding before comparing `actor_uid` or parsing
    the CSR. -/
def evalMintCert {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : MintCertInput Id) : Code :=
  match authenticate expected ctx with
  | .unauthenticated => .unauthenticated
  | .permissionDenied => .permissionDenied
  | .ok caller =>
      if !inp.reqValid then
        .invalidArgument
      else
        match inp.actor with
        | .notFound => .notFound
        | .err => .internal
        | .found a =>
            if !checkActorOnNode a caller.nodeName then
              .notFound
            else if decide (a.state = .suspended) then
              .notFound
            else
              match assignedWorker a with
              | none => .notFound
              | some assigned =>
                  if decide (inp.reqWorker ≠ some assigned) then
                    .notFound
                  else if decide (a.uid ≠ inp.reqActorUID) then
                    .aborted
                  else if !inp.csrValid then
                    .invalidArgument
                  else if !inp.signOk then
                    .internal
                  else
                    .ok

structure MintJwtInput (Id : Type) where
  reqValid : Bool
  reqActorUID : Id
  actor : Lookup (ActorRecord Id)
  signOk : Bool
  deriving DecidableEq

/-- Target contract for `Server.MintWorkerActorJwt`. Unlike
    `MintWorkerActorCertificate`, a `SUSPENDED` actor placed on `caller`'s node
    via `assigned_node` may receive a JWT for snapshot transfers. -/
def evalMintJwt {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : MintJwtInput Id) : Code :=
  match authenticate expected ctx with
  | .unauthenticated => .unauthenticated
  | .permissionDenied => .permissionDenied
  | .ok caller =>
      if !inp.reqValid then
        .invalidArgument
      else
        match inp.actor with
        | .notFound => .notFound
        | .err => .internal
        | .found a =>
            if !checkActorOnNode a caller.nodeName then
              .notFound
            else if decide (a.uid ≠ inp.reqActorUID) then
              .aborted
            else if !inp.signOk then
              .internal
            else
              .ok

/-- Fixed lifetime (`workerActorJWTLifetime = time.Hour`) in seconds. -/
def workerActorJWTLifetimeSec : Nat := 3600

/-- Clock skew subtracted from `iat` for `nbf` (5 minutes) in seconds. -/
def workerActorJWTClockSkewSec : Nat := 300

/-- Mirrors `actoridjwt.Kind` in `internal/actoridjwt/actoridjwt.go`. -/
inductive JwtKind where
  | unspecified
  | actor
  | workerForActor
  deriving DecidableEq

def JwtKind.subjectPfx : JwtKind → String
  | .unspecified => ""
  | .actor => "actor"
  | .workerForActor => "worker-for-actor"

def JwtKind.claimName : JwtKind → String
  | .unspecified => ""
  | .actor => "actor.ate.dev"
  | .workerForActor => "worker-for-actor.ate.dev"

/-- Core claims emitted by `MintWorkerActorJwt`. -/
structure WorkerJwtClaims (Id : Type) where
  kind : JwtKind
  issuer : Id
  actorUID : Id
  node : Id
  audiences : List Id
  iat : Nat
  nbf : Nat
  exp : Nat
  deriving DecidableEq

def buildWorkerJwtClaims {Id : Type}
    (issuer : Id) (a : ActorRecord Id) (caller : Caller Id)
    (audiences : List Id) (iat : Nat) : WorkerJwtClaims Id :=
  { kind := .workerForActor
  , issuer := issuer
  , actorUID := a.uid
  , node := caller.nodeName
  , audiences := audiences
  , iat := iat
  , nbf := iat - workerActorJWTClockSkewSec
  , exp := iat + workerActorJWTLifetimeSec }

/-! ## Hosted-actor lifecycle RPCs (`suspend.go`, `crash.go`, `workflow_worker_crash.go`) -/

/-- Outcome of an actor-scoped workflow RPC. `reachedWorkflow` is true when the
    pre-check passed and the handler invoked `SuspendActor` or attempted to
    acquire the actor lease. `wrote` is true when the operation committed. -/
structure ActionResult where
  code : Code
  reachedWorkflow : Bool
  wrote : Bool
  deriving DecidableEq

/-- Mirrors `checkActorHostedBy` in `cmd/ateapi/internal/workerservice/suspend.go`. -/
def checkActorHostedBy {Id : Type} [DecidableEq Id]
    (a : ActorRecord Id) (workerName reqActorUID : Id) : Bool :=
  decide (a.uid = reqActorUID) && decide (assignedWorker a = some workerName)

/-- Mirrors `Server.authorizeHostedActor` in `cmd/ateapi/internal/workerservice/suspend.go`. -/
def authorizeHostedActor {Id : Type} [DecidableEq Id]
    (callerNode workerName reqActorUID : Id)
    (worker : Lookup (WorkerRecord Id)) (actor : Lookup (ActorRecord Id)) :
    Except Code (ActorRecord Id) :=
  match workerOnCallerNode callerNode worker with
  | .error c => .error c
  | .ok _ =>
      match actor with
      | .notFound => .error .notFound
      | .err => .error .internal
      | .found a =>
          if checkActorHostedBy a workerName reqActorUID then
            .ok a
          else
            .error .notFound

/-- Abstract outcome of `actorControl.SuspendActor`. -/
inductive SuspendOutcome where
  | ok
  | failedPrecondition
  | aborted
  | notFound
  | internal
  deriving DecidableEq

def SuspendOutcome.code : SuspendOutcome → Code
  | .ok => .ok
  | .failedPrecondition => .failedPrecondition
  | .aborted => .aborted
  | .notFound => .notFound
  | .internal => .internal

/-- Outcome of re-running `authorizeHostedActor` after `SuspendActor` returns
    `Aborted`. -/
inductive RecheckOutcome where
  | stillHosted
  | notFound
  | err
  deriving DecidableEq

structure SuspendInput (Id : Type) where
  reqValid : Bool
  reqWorker : Id
  reqActorUID : Id
  worker : Lookup (WorkerRecord Id)
  actor : Lookup (ActorRecord Id)
  control : SuspendOutcome
  recheck : RecheckOutcome
  deriving DecidableEq

/-- Target contract for `Server.RequestActorSuspend`. -/
def evalRequestSuspend {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : SuspendInput Id) : ActionResult :=
  match authenticate expected ctx with
  | .unauthenticated => ⟨.unauthenticated, false, false⟩
  | .permissionDenied => ⟨.permissionDenied, false, false⟩
  | .ok caller =>
      if !inp.reqValid then
        ⟨.invalidArgument, false, false⟩
      else
        match authorizeHostedActor caller.nodeName inp.reqWorker inp.reqActorUID
            inp.worker inp.actor with
        | .error c => ⟨c, false, false⟩
        | .ok _ =>
            match inp.control with
            | .ok => ⟨.ok, true, true⟩
            | .aborted =>
                match inp.recheck with
                | .stillHosted => ⟨.aborted, true, false⟩
                | .notFound => ⟨.notFound, true, false⟩
                | .err => ⟨.internal, true, false⟩
            | other => ⟨other.code, true, false⟩

structure CrashInput (Id : Type) where
  reqValid : Bool
  reqWorker : Id
  reqActorUID : Id
  worker : Lookup (WorkerRecord Id)
  actor : Lookup (ActorRecord Id)
  lease : LeaseOutcome
  underLeaseActor : Lookup (ActorRecord Id)
  write : WriteOutcome
  deriving DecidableEq

/-- Target contract for `Server.ReportActorCrashed` composed with
    `ActorWorkflow.CrashActorReportedByWorker`. -/
def evalReportCrashed {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) (inp : CrashInput Id) : ActionResult :=
  match authenticate expected ctx with
  | .unauthenticated => ⟨.unauthenticated, false, false⟩
  | .permissionDenied => ⟨.permissionDenied, false, false⟩
  | .ok caller =>
      if !inp.reqValid then
        ⟨.invalidArgument, false, false⟩
      else
        match authorizeHostedActor caller.nodeName inp.reqWorker inp.reqActorUID
            inp.worker inp.actor with
        | .error c => ⟨c, false, false⟩
        | .ok _ =>
            match inp.lease with
            | .err => ⟨.internal, true, false⟩
            | .conflict =>
                match inp.underLeaseActor with
                | .notFound => ⟨.notFound, true, false⟩
                | .err => ⟨.internal, true, false⟩
                | .found a2 =>
                    if checkActorHostedBy a2 inp.reqWorker inp.reqActorUID then
                      ⟨.aborted, true, false⟩
                    else
                      ⟨.notFound, true, false⟩
            | .acquired =>
                match inp.underLeaseActor with
                | .notFound => ⟨.notFound, true, false⟩
                | .err => ⟨.internal, true, false⟩
                | .found a2 =>
                    if !checkActorHostedBy a2 inp.reqWorker inp.reqActorUID then
                      ⟨.notFound, true, false⟩
                    else if decide (a2.state ≠ .running) then
                      ⟨.failedPrecondition, true, false⟩
                    else
                      match inp.write with
                      | .ok => ⟨.ok, true, true⟩
                      | other => ⟨mapWriteOutcome other, true, false⟩

/-! ## Snapshot state reporting (`report.go`, `snapshot_report.go`) -/

/-- Mirrors `ActorWorkflow.loadReportedActor`. -/
def loadReportedActor {Id : Type} [DecidableEq Id]
    (callerNode reqActorUID : Id) (actor : Lookup (ActorRecord Id)) :
    Except Code (ActorRecord Id) :=
  match actor with
  | .notFound => .error .notFound
  | .err => .error .internal
  | .found a =>
      if decide (a.uid ≠ reqActorUID) then
        .error .notFound
      else if !actorOnNode a callerNode then
        .error .notFound
      else
        .ok a

/-- Abstract outcome of `applyActorSnapshotState` on an eligible actor. -/
inductive SnapshotApplyOutcome where
  | noChange
  | changed
  | failedPrecondition
  | invalidArgument
  deriving DecidableEq

structure ReportSnapshotInput (Id : Type) where
  reqValid : Bool
  reqActorUID : Id
  actor : Lookup (ActorRecord Id)
  lease : LeaseOutcome
  underLeaseActor : Lookup (ActorRecord Id)
  apply : SnapshotApplyOutcome
  write : WriteOutcome
  deriving DecidableEq

/-- Target contract for `Server.ReportActorSnapshotState` composed with
    `ActorWorkflow.ApplyReportedSnapshotState`. -/
def evalReportSnapshotState {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id)
    (inp : ReportSnapshotInput Id) : ActionResult :=
  match authenticate expected ctx with
  | .unauthenticated => ⟨.unauthenticated, false, false⟩
  | .permissionDenied => ⟨.permissionDenied, false, false⟩
  | .ok caller =>
      if !inp.reqValid then
        ⟨.invalidArgument, false, false⟩
      else
        match loadReportedActor caller.nodeName inp.reqActorUID inp.actor with
        | .error c => ⟨c, false, false⟩
        | .ok _ =>
            match inp.lease with
            | .err => ⟨.internal, true, false⟩
            | .conflict =>
                match loadReportedActor caller.nodeName inp.reqActorUID inp.underLeaseActor with
                | .error c => ⟨c, true, false⟩
                | .ok _ => ⟨.aborted, true, false⟩
            | .acquired =>
                match loadReportedActor caller.nodeName inp.reqActorUID inp.underLeaseActor with
                | .error c => ⟨c, true, false⟩
                | .ok a2 =>
                    match a2.state with
                    | .suspended | .running | .crashed =>
                        match inp.apply with
                        | .noChange => ⟨.ok, true, false⟩
                        | .failedPrecondition => ⟨.failedPrecondition, true, false⟩
                        | .invalidArgument => ⟨.invalidArgument, true, false⟩
                        | .changed =>
                            match inp.write with
                            | .ok => ⟨.ok, true, true⟩
                            | other => ⟨mapWriteOutcome other, true, false⟩
                    | .suspending | .resuming | .deleting | .reverting =>
                        ⟨.aborted, true, false⟩
                    | .unspecified =>
                        ⟨.internal, true, false⟩

/-- Snapshot fields used by `applyDetach` and `canPromoteReportedDurable`. -/
structure SnapshotEntry (Id : Type) where
  gen : Nat
  uuid : Id
  uri : Id
  locality : Option Id
  completed : Bool
  deriving DecidableEq

/-- Structural helper matching `latestSnapshot` in `snapshot_helpers.go`. -/
def latestMatchingAux {Id : Type}
    (p : SnapshotEntry Id → Bool) (best : Option (SnapshotEntry Id)) :
    List (SnapshotEntry Id) → Option (SnapshotEntry Id)
  | [] => best
  | s :: rest =>
      let best' :=
        if p s then
          match best with
          | none => some s
          | some b => if decide (s.gen ≥ b.gen) then some s else some b
        else
          best
      latestMatchingAux p best' rest

def latestMatching {Id : Type}
    (snaps : List (SnapshotEntry Id)) (p : SnapshotEntry Id → Bool) :
    Option (SnapshotEntry Id) :=
  latestMatchingAux p none snaps

/-- Target predicate for promoting a pending snapshot via a node's
    `ReportActorSnapshotState`: the snapshot must not yet be completed, and
    UUID, URI, and local node must all match. -/
def canPromoteReportedDurable {Id : Type} [DecidableEq Id]
    (node : Id) (snap : SnapshotEntry Id) (repUUID repURI : Id) : Bool :=
  decide (snap.uuid = repUUID)
    && decide (snap.uri = repURI)
    && decide (snap.locality = some node)
    && !snap.completed

/-- Mirrors `applyDetach` in `cmd/ateapi/internal/controlapi/snapshot_report.go`. -/
def applyDetach {Id : Type} [DecidableEq Id]
    (state : ActorState) (assignedNode : Option Id)
    (snaps : List (SnapshotEntry Id)) (node : Id) (upTo : Nat) :
    Except Code (Option Id × List (SnapshotEntry Id)) :=
  let isDeleted (s : SnapshotEntry Id) : Bool :=
    decide (s.locality = some node) && decide (s.gen ≤ upTo)
  let refused :=
    match latestMatching snaps isDeleted with
    | none => false
    | some latest => decide (state ≠ ActorState.crashed) && !latest.completed
  if refused then
    .error .failedPrecondition
  else
    let snaps' := snaps.map (fun s => if isDeleted s then { s with locality := none } else s)
    let onNode := latestMatching snaps' (fun s => decide (s.locality = some node))
    let assigned' :=
      if decide (state = ActorState.suspended) && decide (assignedNode = some node) && onNode.isNone then
        none
      else
        assignedNode
    .ok (assigned', snaps')

/-! ## Unified dispatch across all 8 `WorkerService` RPCs -/

/-- Tagged request covering every `WorkerService` RPC. -/
inductive RPCRequest (Id : Type) where
  | acquireWorkerEpoch (inp : AcquireInput Id)
  | registerWorker (inp : RegisterInput Id)
  | setWorkerSandboxRuntimes (inp : SetRuntimesInput Id)
  | reportActorCrashed (inp : CrashInput Id)
  | requestActorSuspend (inp : SuspendInput Id)
  | mintWorkerActorCertificate (inp : MintCertInput Id)
  | mintWorkerActorJwt (inp : MintJwtInput Id)
  | reportActorSnapshotState (inp : ReportSnapshotInput Id)
  deriving DecidableEq

def RPCRequest.rpc {Id : Type} : RPCRequest Id → WorkerRPC
  | .acquireWorkerEpoch _ => .acquireWorkerEpoch
  | .registerWorker _ => .registerWorker
  | .setWorkerSandboxRuntimes _ => .setWorkerSandboxRuntimes
  | .reportActorCrashed _ => .reportActorCrashed
  | .requestActorSuspend _ => .requestActorSuspend
  | .mintWorkerActorCertificate _ => .mintWorkerActorCertificate
  | .mintWorkerActorJwt _ => .mintWorkerActorJwt
  | .reportActorSnapshotState _ => .reportActorSnapshotState

def evalRPC {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) : RPCRequest Id → Code
  | .acquireWorkerEpoch inp => (evalAcquireEpoch expected ctx inp).code
  | .registerWorker inp => (evalRegisterWorker expected ctx inp).code
  | .setWorkerSandboxRuntimes inp => (evalSetSandboxRuntimes expected ctx inp).code
  | .reportActorCrashed inp => (evalReportCrashed expected ctx inp).code
  | .requestActorSuspend inp => (evalRequestSuspend expected ctx inp).code
  | .mintWorkerActorCertificate inp => evalMintCert expected ctx inp
  | .mintWorkerActorJwt inp => evalMintJwt expected ctx inp
  | .reportActorSnapshotState inp => (evalReportSnapshotState expected ctx inp).code

/-- Whether an RPC committed a state write (or minted a credential, for the two
    mint RPCs). -/
def rpcMutatedOrMinted {Id : Type} [DecidableEq Id]
    (expected : Option Id) (ctx : CallerContext Id) : RPCRequest Id → Bool
  | .acquireWorkerEpoch inp => (evalAcquireEpoch expected ctx inp).wrote
  | .registerWorker inp => (evalRegisterWorker expected ctx inp).wrote
  | .setWorkerSandboxRuntimes inp => (evalSetSandboxRuntimes expected ctx inp).wrote
  | .reportActorCrashed inp => (evalReportCrashed expected ctx inp).wrote
  | .requestActorSuspend inp => (evalRequestSuspend expected ctx inp).wrote
  | .mintWorkerActorCertificate inp => decide (evalMintCert expected ctx inp = .ok)
  | .mintWorkerActorJwt inp => decide (evalMintJwt expected ctx inp = .ok)
  | .reportActorSnapshotState inp => (evalReportSnapshotState expected ctx inp).wrote

/-- Authoritative node-ownership predicate required for `node` to succeed on
    `req`. -/
def AuthorizedOnNode {Id : Type} (node : Id) : RPCRequest Id → Prop
  | .acquireWorkerEpoch inp =>
      ∃ w, inp.worker = .found w ∧ w.nodeName = some node
  | .registerWorker inp =>
      ∃ w, inp.worker = .found w ∧ w.nodeName = some node
  | .setWorkerSandboxRuntimes inp =>
      ∃ w, inp.worker = .found w ∧ w.nodeName = some node
  | .reportActorCrashed inp =>
      ∃ w a a2,
        inp.worker = .found w ∧ w.nodeName = some node
          ∧ inp.actor = .found a ∧ a.uid = inp.reqActorUID
          ∧ assignedWorker a = some inp.reqWorker
          ∧ inp.underLeaseActor = .found a2 ∧ a2.uid = inp.reqActorUID
          ∧ assignedWorker a2 = some inp.reqWorker
  | .requestActorSuspend inp =>
      ∃ w a,
        inp.worker = .found w ∧ w.nodeName = some node
          ∧ inp.actor = .found a ∧ a.uid = inp.reqActorUID
          ∧ assignedWorker a = some inp.reqWorker
  | .mintWorkerActorCertificate inp =>
      ∃ a rw,
        inp.actor = .found a ∧ hostingNode a = some node
          ∧ a.state ≠ .suspended
          ∧ assignedWorker a = some rw ∧ inp.reqWorker = some rw
  | .mintWorkerActorJwt inp =>
      ∃ a, inp.actor = .found a ∧ hostingNode a = some node
  | .reportActorSnapshotState inp =>
      ∃ a a2,
        inp.actor = .found a ∧ a.uid = inp.reqActorUID
          ∧ a.assignedNode = some node
          ∧ inp.underLeaseActor = .found a2 ∧ a2.uid = inp.reqActorUID
          ∧ a2.assignedNode = some node

end SubstrateFormal.WorkerService
