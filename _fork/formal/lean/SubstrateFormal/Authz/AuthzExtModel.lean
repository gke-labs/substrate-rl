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
import SubstrateFormal.Authz.FgaAst
import SubstrateFormal.Authz.FgaGenerated

/-!
# Extended authorization model

Extends `AuthzModel` (without changing any of its exports) with three parts:

1. **Generated `model.fga` bridge:** maps `AuthzModel.Graph`, `ObjType`, and
   `Permission` onto `FgaGenerated.generatedFgaModel` so `AuthzExtSpec` can
   prove `AuthzModel.eval` agrees with the AST parsed directly from
   `cmd/ateapi/internal/authz/model.fga`.
2. **Unbounded user and object-ID encoders and `ScopeCheckKey`:** total
   `List Char` and `String` models of `tupleReplacer`, `objectIDReplacer`,
   `formatUser`, `atespacedID`, all eight `*Object` helpers in `authz_util.go`,
   `contextualTuples` and `parentGlobalTuple` in `authorizer.go`, and concrete
   `scopeCheckKey` / `scopeFlightKey` structs (with round-trip decoders).
   Lean `String` covers all valid Unicode scalar sequences (UTF-8); because all
   six escaped characters are ASCII (`< 0x80`), they never occur inside
   multi-byte UTF-8 sequences. Raw non-UTF-8 Go byte strings are outside this
   model. `FormatMember`'s `unicode.IsControl` check and `PrincipalInfo.Issuer`
   (documented as omitted in `docs/guides/authorization.md`) are not modeled.
3. **Strict target cache, `singleflight`, and TTL contract:** a multi-replica
   target contract (distinct from `AuthzModel.CheckCacheState`) specifying
   `LastModified`-anchored remaining iterator TTL, `startedAt`-bounded
   `singleflight` joining, generation-checked flight completion, concrete
   `ScopeCheckKey` keying, and post-commit invalidation on every commit outcome
   (including ambiguous commit outcomes). This section states the target
   contract for the cache and `singleflight` design. It assumes a shared
   monotonic clock aligned with PostgreSQL commit order (no clock skew) and
   does not model `defaultScopeProbeTimeout` or `scopeLRU` capacity bounds.
   When `startFlightFromDB` or `startFlightFromIter` replaces an expired flight
   (`¬ (now < old.startedAt + cfg.scopeTTL)`), `assocPut` overwrites the
   `ScopeFlightKey` slot and drops `old` and its waiters without modeling
   separate retired-flight completion (generation checks, slot preservation, or
   cache-write suppression for superseded flights). Peer TTL bounds constrain
   `joinedAt`, not `deliveredAt`.
-/

namespace SubstrateFormal.Authz

/-! ## 1. Bridge from `AuthzModel` to `FgaGenerated` -/

def fgaTypeToObjType : FgaType → ObjType
  | .user => .user
  | .node => .node
  | .worker => .worker
  | .global => .global
  | .csi_driver => .csiDriver
  | .external_volume_class => .externalVolumeClass
  | .atespace => .atespace
  | .actor_template => .actorTemplate
  | .tag => .tag
  | .external_volume => .externalVolume
  | .actor => .actor

def objTypeToFgaType : ObjType → FgaType
  | .user => .user
  | .node => .node
  | .worker => .worker
  | .global => .global
  | .csiDriver => .csi_driver
  | .externalVolumeClass => .external_volume_class
  | .atespace => .atespace
  | .actorTemplate => .actor_template
  | .tag => .tag
  | .externalVolume => .external_volume
  | .actor => .actor

def permToFgaRel : Permission → FgaRel
  | .worker .canGet => .worker__can_get
  | .worker .canListActorAssignments => .worker__can_list_actor_assignments
  | .worker .canUpdate => .worker__can_update
  | .worker .canDelete => .worker__can_delete
  | .worker .canDrain => .worker__can_drain
  | .global .canCreateAtespace => .global__can_create_atespace
  | .global .canListAtespaces => .global__can_list_atespaces
  | .global .canCreateWorker => .global__can_create_worker
  | .global .canListWorkers => .global__can_list_workers
  | .global .canListActors => .global__can_list_actors
  | .global .canListActorTemplates => .global__can_list_actor_templates
  | .global .canListTags => .global__can_list_tags
  | .global .canListExternalVolumes => .global__can_list_external_volumes
  | .global .canCreateCsiDriver => .global__can_create_csi_driver
  | .global .canListCsiDrivers => .global__can_list_csi_drivers
  | .global .canCreateExternalVolumeClass => .global__can_create_external_volume_class
  | .global .canListExternalVolumeClasses => .global__can_list_external_volume_classes
  | .global .canCreateAccessPolicy => .global__can_create_access_policy
  | .global .canGetAccessPolicy => .global__can_get_access_policy
  | .global .canUpdateAccessPolicy => .global__can_update_access_policy
  | .csiDriver .canGet => .csi_driver__can_get
  | .csiDriver .canUpdate => .csi_driver__can_update
  | .csiDriver .canDelete => .csi_driver__can_delete
  | .externalVolumeClass .canGet => .external_volume_class__can_get
  | .externalVolumeClass .canDelete => .external_volume_class__can_delete
  | .atespace .canCreateAccessPolicy => .atespace__can_create_access_policy
  | .atespace .canGetAccessPolicy => .atespace__can_get_access_policy
  | .atespace .canUpdateAccessPolicy => .atespace__can_update_access_policy
  | .atespace .canDeleteAccessPolicy => .atespace__can_delete_access_policy
  | .atespace .canCreateActor => .atespace__can_create_actor
  | .atespace .canCreateActorTemplate => .atespace__can_create_actor_template
  | .atespace .canListActors => .atespace__can_list_actors
  | .atespace .canListActorTemplates => .atespace__can_list_actor_templates
  | .atespace .canCreateTag => .atespace__can_create_tag
  | .atespace .canListTags => .atespace__can_list_tags
  | .atespace .canListExternalVolumes => .atespace__can_list_external_volumes
  | .atespace .canGet => .atespace__can_get
  | .atespace .canDelete => .atespace__can_delete
  | .actorTemplate .canGet => .actor_template__can_get
  | .actorTemplate .canUseTemplate => .actor_template__can_use_template
  | .actorTemplate .canDelete => .actor_template__can_delete
  | .tag .canGet => .tag__can_get
  | .tag .canUpdate => .tag__can_update
  | .tag .canDelete => .tag__can_delete
  | .tag .canUseTag => .tag__can_use_tag
  | .externalVolume .canGet => .external_volume__can_get
  | .actor .canGet => .actor__can_get
  | .actor .canUpdate => .actor__can_update
  | .actor .canDelete => .actor__can_delete
  | .actor .canGetEgressPolicy => .actor__can_get_egress_policy
  | .actor .canCreateEgressPolicy => .actor__can_create_egress_policy
  | .actor .canUpdateEgressPolicy => .actor__can_update_egress_policy
  | .actor .canDeleteEgressPolicy => .actor__can_delete_egress_policy
  | .actor .canMintWorkerActorCredential => .actor__can_mint_worker_actor_credential
  | .actor .canMintActorJwt => .actor__can_mint_actor_jwt
  | .actor .canMintActorCertificate => .actor__can_mint_actor_certificate
  | .actor .canResume => .actor__can_resume
  | .actor .canSuspend => .actor__can_suspend
  | .actor .canRevert => .actor__can_revert

def checkTargetObjId {Id : Type} : CheckTarget Id → Id
  | .worker id _ => id
  | .global id _ => id
  | .csiDriver id _ => id
  | .externalVolumeClass id _ => id
  | .atespace id _ => id
  | .actorTemplate id _ => id
  | .tag id _ => id
  | .externalVolume id _ => id
  | .actor id _ => id

/-- Collects every type listed in a `.direct` clause of `e`. -/
def fgaExprDirectTypes {T R : Type} : FgaExpr T R → List T
  | .direct allowed => allowed
  | .computed _ => []
  | .ttu _ _ => []
  | .union lhs rhs => fgaExprDirectTypes lhs ++ fgaExprDirectTypes rhs

/-- Collects every tupleset relation referenced by a `.ttu` clause of `e`. -/
def fgaExprTuplesets {T R : Type} : FgaExpr T R → List R
  | .direct _ => []
  | .computed _ => []
  | .ttu _ ts => [ts]
  | .union lhs rhs => fgaExprTuplesets lhs ++ fgaExprTuplesets rhs

/-- True iff `(t, r)` is backed by a `user` or `node` direct-principal field in
    `graphFgaHasDirect` (12 `[user]` relations and 1 `[node]` relation). -/
def isMappedPrincipalDirect : FgaType → FgaRel → Bool
  | .user, .global__owner => true
  | .user, .global__viewer => true
  | .user, .global__controller => true
  | .user, .global__egress_gateway => true
  | .user, .global__ingress_router => true
  | .user, .global__api_server_sidecar => true
  | .user, .atespace__owner => true
  | .user, .atespace__editor => true
  | .user, .atespace__viewer => true
  | .user, .actor__can_resume => true
  | .user, .actor__can_suspend => true
  | .user, .actor__can_revert => true
  | .node, .worker__host_node => true
  | _, _ => false

/-- True iff `(t, r)` is backed by a structural tupleset edge list in
    `graphFgaEdges` (9 edge relations). -/
def isMappedTuplesetDirect : FgaType → FgaRel → Bool
  | .global, .worker__parent_global => true
  | .global, .csi_driver__parent_global => true
  | .global, .external_volume_class__parent_global => true
  | .global, .atespace__parent_global => true
  | .atespace, .actor_template__parent_atespace => true
  | .atespace, .tag__parent_atespace => true
  | .atespace, .external_volume__parent_atespace => true
  | .atespace, .actor__parent_atespace => true
  | .worker, .actor__scheduled_worker => true
  | _, _ => false

/-- True iff `(t, r)` is backed by a direct field in `AuthzModel.Graph`
    (12 `[user]` relations, 1 `[node]` relation, and 9 structural edge
    relations). -/
def isMappedFgaDirect (t : FgaType) (r : FgaRel) : Bool :=
  isMappedPrincipalDirect t r || isMappedTuplesetDirect t r

/-- True iff `r` is backed by an edge list in `graphFgaEdges`. -/
def isMappedFgaTupleset : FgaRel → Bool
  | .worker__parent_global => true
  | .csi_driver__parent_global => true
  | .external_volume_class__parent_global => true
  | .atespace__parent_global => true
  | .actor_template__parent_atespace => true
  | .tag__parent_atespace => true
  | .external_volume__parent_atespace => true
  | .actor__parent_atespace => true
  | .actor__scheduled_worker => true
  | _ => false

def graphFgaHasDirect {Id : Type} [DecidableEq Id] (g : Graph Id) :
    FgaType → FgaRel → Principal Id → Id → Bool
  | .user, .global__owner => fun p o => hasGlobalDirect g p .owner o
  | .user, .global__viewer => fun p o => hasGlobalDirect g p .viewer o
  | .user, .global__controller => fun p o => hasGlobalDirect g p .controller o
  | .user, .global__egress_gateway => fun p o => hasGlobalDirect g p .egressGateway o
  | .user, .global__ingress_router => fun p o => hasGlobalDirect g p .ingressRouter o
  | .user, .global__api_server_sidecar => fun p o => hasGlobalDirect g p .apiServerSidecar o
  | .user, .atespace__owner => fun p o => hasAtespaceDirect g p .owner o
  | .user, .atespace__editor => fun p o => hasAtespaceDirect g p .editor o
  | .user, .atespace__viewer => fun p o => hasAtespaceDirect g p .viewer o
  | .user, .actor__can_resume => fun p o => hasActorDirect g p .canResume o
  | .user, .actor__can_suspend => fun p o => hasActorDirect g p .canSuspend o
  | .user, .actor__can_revert => fun p o => hasActorDirect g p .canRevert o
  | .node, .worker__host_node => fun p o => isWorkerHostNode g p o
  | _, _ => fun _ _ => false

def graphFgaEdges {Id : Type} (g : Graph Id) : FgaRel → List (Id × Id)
  | .worker__parent_global => g.workerParentGlobal
  | .csi_driver__parent_global => g.csiDriverParentGlobal
  | .external_volume_class__parent_global => g.extVolClassParentGlobal
  | .atespace__parent_global => g.atespaceParentGlobal
  | .actor_template__parent_atespace => g.actorTemplateParentAtespace
  | .tag__parent_atespace => g.tagParentAtespace
  | .external_volume__parent_atespace => g.extVolParentAtespace
  | .actor__parent_atespace => g.actorParentAtespace
  | .actor__scheduled_worker => g.actorScheduledWorker
  | _ => []

def graphFgaInterp {Id : Type} [DecidableEq Id] (g : Graph Id) :
    FgaInterp FgaType FgaRel Id :=
  { hasDirect := graphFgaHasDirect g
  , edges := graphFgaEdges g }

/-- Evaluates a `CheckTarget` through the generated `model.fga` AST. -/
def evalFgaTarget {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id) (fuel : Nat) (t : CheckTarget Id) : Bool :=
  evalFgaRel generatedFgaModel (graphFgaInterp g) p fuel
    (permToFgaRel t.perm) (checkTargetObjId t)

/-! ## 2. User/object-ID encoders, `contextualTuples`, and `ScopeCheckKey` -/

/-- Characters escaped by `tupleReplacer` in `authz_util.go`. -/
def isTupleEscaped (c : Char) : Bool :=
  c == '%' || c == ':' || c == '#' || c == ' ' || c == '*'

/-- Mirrors one character replacement of `tupleReplacer` in `authz_util.go`. -/
def encodeTupleChar (c : Char) : List Char :=
  if c = '%' then ['%', '2', '5']
  else if c = ':' then ['%', '3', 'A']
  else if c = '#' then ['%', '2', '3']
  else if c = ' ' then ['%', '2', '0']
  else if c = '*' then ['%', '2', 'A']
  else [c]

def encodeTupleChars : List Char → List Char
  | [] => []
  | c :: rest => encodeTupleChar c ++ encodeTupleChars rest

def decodeTupleEscape (d1 d2 : Char) : Option Char :=
  if d1 = '2' && d2 = '5' then some '%'
  else if d1 = '3' && d2 = 'A' then some ':'
  else if d1 = '2' && d2 = '3' then some '#'
  else if d1 = '2' && d2 = '0' then some ' '
  else if d1 = '2' && d2 = 'A' then some '*'
  else none

/-- Strict inverse of `encodeTupleChars`. Rejects unescaped reserved characters
    and unknown or truncated `%` escapes. -/
def decodeTupleChars : List Char → Option (List Char)
  | [] => some []
  | c :: rest =>
      if c = '%' then
        match rest with
        | d1 :: d2 :: tail =>
            match decodeTupleEscape d1 d2 with
            | none => none
            | some orig => (decodeTupleChars tail).map (orig :: ·)
        | _ => none
      else if isTupleEscaped c then
        none
      else
        (decodeTupleChars rest).map (c :: ·)

/-- Characters escaped by `objectIDReplacer` in `authz_util.go`. -/
def isObjectIDEscaped (c : Char) : Bool :=
  isTupleEscaped c || c == '/'

/-- Mirrors one character replacement of `objectIDReplacer` in `authz_util.go`. -/
def encodeObjectIDChar (c : Char) : List Char :=
  if c = '/' then ['%', '2', 'F']
  else encodeTupleChar c

def encodeObjectIDChars : List Char → List Char
  | [] => []
  | c :: rest => encodeObjectIDChar c ++ encodeObjectIDChars rest

def decodeObjectIDEscape (d1 d2 : Char) : Option Char :=
  if d1 = '2' && d2 = 'F' then some '/'
  else decodeTupleEscape d1 d2

/-- Strict inverse of `encodeObjectIDChars`. -/
def decodeObjectIDChars : List Char → Option (List Char)
  | [] => some []
  | c :: rest =>
      if c = '%' then
        match rest with
        | d1 :: d2 :: tail =>
            match decodeObjectIDEscape d1 d2 with
            | none => none
            | some orig => (decodeObjectIDChars tail).map (orig :: ·)
        | _ => none
      else if isObjectIDEscaped c then
        none
      else
        (decodeObjectIDChars rest).map (c :: ·)

/-- Splits a character list on the first occurrence of `sep`, mirroring
    `strings.Cut` without `String.splitOn`. -/
def splitOnceChars (sep : Char) : List Char → Option (List Char × List Char)
  | [] => none
  | c :: rest =>
      if c = sep then some ([], rest)
      else (splitOnceChars sep rest).map (fun p => (c :: p.1, p.2))

def splitOnce (s : String) (sep : Char) : Option (String × String) :=
  (splitOnceChars sep s.toList).map (fun p => (String.ofList p.1, String.ofList p.2))

def encodeTuple (s : String) : String :=
  String.ofList (encodeTupleChars s.toList)

def decodeTuple (s : String) : Option String :=
  (decodeTupleChars s.toList).map String.ofList

def encodeObjectID (s : String) : String :=
  String.ofList (encodeObjectIDChars s.toList)

def decodeObjectID (s : String) : Option String :=
  (decodeObjectIDChars s.toList).map String.ofList

/-- Mirrors `formatUser` in `authz_util.go`. -/
def formatUser (id : String) : String :=
  "user:" ++ encodeTuple id

/-- Mirrors `atespacedID` in `authz_util.go`. -/
def atespacedID (atespace name : String) : String :=
  encodeObjectID atespace ++ "/" ++ encodeObjectID name

/-- Mirrors `AtespaceObject` in `authz_util.go`. -/
def atespaceObject (name : String) : String :=
  "atespace:" ++ encodeObjectID name

/-- Mirrors `WorkerObject` in `authz_util.go`. -/
def workerObject (name : String) : String :=
  "worker:" ++ encodeObjectID name

/-- Mirrors `CSIDriverObject` in `authz_util.go`. -/
def csiDriverObject (name : String) : String :=
  "csi_driver:" ++ encodeObjectID name

/-- Mirrors `ExternalVolumeClassObject` in `authz_util.go`. -/
def externalVolumeClassObject (name : String) : String :=
  "external_volume_class:" ++ encodeObjectID name

/-- Mirrors `ActorObject` in `authz_util.go`. -/
def actorObject (atespace name : String) : String :=
  "actor:" ++ atespacedID atespace name

/-- Mirrors `ActorTemplateObject` in `authz_util.go`. -/
def actorTemplateObject (atespace name : String) : String :=
  "actor_template:" ++ atespacedID atespace name

/-- Mirrors `TagObject` in `authz_util.go`. -/
def tagObject (atespace name : String) : String :=
  "tag:" ++ atespacedID atespace name

/-- Mirrors `ExternalVolumeObject` in `authz_util.go`. -/
def externalVolumeObject (atespace name : String) : String :=
  "external_volume:" ++ atespacedID atespace name

/-- Tagged union of every OpenFGA user and object string encoded by
    `authz_util.go` (plus `GlobalRootObject`). -/
inductive EncodedResource where
  | globalRoot
  | user (id : String)
  | atespace (name : String)
  | worker (name : String)
  | csiDriver (name : String)
  | externalVolumeClass (name : String)
  | actor (atespace name : String)
  | actorTemplate (atespace name : String)
  | tag (atespace name : String)
  | externalVolume (atespace name : String)
  deriving DecidableEq, Repr

def EncodedResource.objType : EncodedResource → ObjType
  | .globalRoot => .global
  | .user _ => .user
  | .atespace _ => .atespace
  | .worker _ => .worker
  | .csiDriver _ => .csiDriver
  | .externalVolumeClass _ => .externalVolumeClass
  | .actor _ _ => .actor
  | .actorTemplate _ _ => .actorTemplate
  | .tag _ _ => .tag
  | .externalVolume _ _ => .externalVolume

def encodeResource : EncodedResource → String
  | .globalRoot => globalRootObject
  | .user id => formatUser id
  | .atespace name => atespaceObject name
  | .worker name => workerObject name
  | .csiDriver name => csiDriverObject name
  | .externalVolumeClass name => externalVolumeClassObject name
  | .actor ns name => actorObject ns name
  | .actorTemplate ns name => actorTemplateObject ns name
  | .tag ns name => tagObject ns name
  | .externalVolume ns name => externalVolumeObject ns name

def decodeAtespacedID (s : String) : Option (String × String) :=
  match splitOnce s '/' with
  | none => none
  | some (nsEnc, nameEnc) =>
      match decodeObjectID nsEnc, decodeObjectID nameEnc with
      | some ns, some name => some (ns, name)
      | _, _ => none

/-- Strict inverse of `encodeResource`. -/
def decodeResource (s : String) : Option EncodedResource :=
  match splitOnce s ':' with
  | none => none
  | some (ty, rest) =>
      if ty = "global" then
        if rest = "root" then some .globalRoot else none
      else if ty = "user" then
        (decodeTuple rest).map .user
      else if ty = "atespace" then
        (decodeObjectID rest).map .atespace
      else if ty = "worker" then
        (decodeObjectID rest).map .worker
      else if ty = "csi_driver" then
        (decodeObjectID rest).map .csiDriver
      else if ty = "external_volume_class" then
        (decodeObjectID rest).map .externalVolumeClass
      else if ty = "actor" then
        (decodeAtespacedID rest).map (fun p => .actor p.1 p.2)
      else if ty = "actor_template" then
        (decodeAtespacedID rest).map (fun p => .actorTemplate p.1 p.2)
      else if ty = "tag" then
        (decodeAtespacedID rest).map (fun p => .tag p.1 p.2)
      else if ty = "external_volume" then
        (decodeAtespacedID rest).map (fun p => .externalVolume p.1 p.2)
      else
        none

/-- An OpenFGA `(user, relation, object)` tuple key. -/
structure TupleKey where
  user : String
  relation : String
  object : String
  deriving DecidableEq, Repr

/-- Mirrors `parentGlobalTuple` in `authorizer.go`. -/
def parentGlobalTuple (object : String) : TupleKey :=
  { user := globalRootObject, relation := "parent_global", object := object }

/-- Mirrors `contextualTuples` in `authorizer.go` (including ignoring the `ok`
    boolean from `strings.Cut(object, ":")`). -/
def contextualTuples (object : String) : List TupleKey :=
  let (objectType, id) :=
    match splitOnce object ':' with
    | some p => p
    | none => (object, "")
  if objectType = "atespace" || objectType = "worker"
      || objectType = "csi_driver" || objectType = "external_volume_class" then
    [parentGlobalTuple object]
  else if objectType = "actor" || objectType = "actor_template"
      || objectType = "tag" || objectType = "external_volume" then
    match splitOnce id '/' with
    | none => []
    | some (ns, _) =>
        let parent := "atespace:" ++ ns
        [ { user := parent, relation := "parent_atespace", object := object }
        , parentGlobalTuple parent ]
  else
    []

/-- Wire string of `AuthKind`, matching `principal.KindMTLS` and `KindJWT`. -/
def AuthKind.name : AuthKind → String
  | .mtls => "mtls"
  | .jwt => "jwt"

/-- Concrete `scopeCheckKey` from `authorizer.go`. -/
structure ScopeCheckKey where
  kind : AuthKind
  user : String
  relation : String
  scopeObj : String
  deriving DecidableEq, Repr

/-- Builds a `ScopeCheckKey` from a raw principal ID, matching
    `Authorizer.Check` (`user := formatUser p.ID`). -/
def mkScopeCheckKey (kind : AuthKind) (principalId relation scopeObj : String) :
    ScopeCheckKey :=
  { kind := kind
  , user := formatUser principalId
  , relation := relation
  , scopeObj := scopeObj }

/-- Concrete `scopeFlightKey` from `authorizer.go`. -/
structure ScopeFlightKey where
  key : ScopeCheckKey
  generation : Nat
  deriving DecidableEq, Repr

/-! ## 3. Strict target cache, `singleflight`, and TTL contract -/

/-- TTL budget for the strict target cache contract. -/
structure StrictCacheConfig where
  scopeTTL : Nat
  iteratorTTL : Nat
  deriving DecidableEq, Repr

def StrictCacheConfig.cacheTTL (cfg : StrictCacheConfig) : Nat :=
  cfg.scopeTTL + cfg.iteratorTTL

/-- Builds a `StrictCacheConfig` using `AuthzModel.splitCacheTTL`. -/
def StrictCacheConfig.ofTotal (total : Nat) : StrictCacheConfig :=
  let pair := splitCacheTTL total
  { scopeTTL := pair.1, iteratorTTL := pair.2 }

/-- Remaining TTL anchored at `readAt` (`LastModified`). Returns `0` once
    `now - readAt ≥ ttl`. -/
def remainingTTL (ttl now readAt : Nat) : Nat :=
  ttl - (now - readAt)

/-- True iff `ts` strictly follows `invalidatedAt` (or no invalidation has
    occurred yet). -/
def strictlyAfterOpt (ts : Nat) (invalidatedAt : Option Nat) : Bool :=
  match invalidatedAt with
  | none => true
  | some inv => decide (ts > inv)

/-- Outcome of a policy-mutating transaction commit. Under the strict target
    contract, `commitAndInvalidate` invalidates the writing replica on all
    three outcomes, including ambiguous commit outcomes. -/
inductive CommitOutcome where
  | committed
  | ambiguousCommitted
  | ambiguousAborted
  deriving DecidableEq, Repr

def CommitOutcome.didCommit : CommitOutcome → Bool
  | .committed => true
  | .ambiguousCommitted => true
  | .ambiguousAborted => false

/-- Record of a policy mutation that committed in PostgreSQL. -/
structure CommitRecord (R : Type) where
  writer : R
  version : Nat
  commitAt : Nat
  outcome : CommitOutcome
  deriving DecidableEq, Repr

/-- Iterator cache entry in the strict target contract, with `expiresAt`
    anchored at `lastModified` via `remainingTTL`. -/
structure StrictIterEntry where
  generation : Nat
  lastModified : Nat
  expiresAt : Nat
  policyVersion : Nat
  payload : Bool
  deriving DecidableEq, Repr

/-- Scope cache entry in the strict target contract. `sourceReadAt` is the
    ghost timestamp of the underlying DB read (either `startedAt` or the
    backing iterator entry's `lastModified`). -/
structure StrictScopeEntry where
  generation : Nat
  startedAt : Nat
  sourceReadAt : Nat
  expiresAt : Nat
  policyVersion : Nat
  allowed : Bool
  deriving DecidableEq, Repr

/-- One waiter attached to a `StrictFlight`. -/
structure StrictFollower where
  followerId : Nat
  key : ScopeCheckKey
  joinedAt : Nat
  isLeader : Bool
  deriving DecidableEq, Repr

/-- In-flight coalesced scope probe in the strict target contract. -/
structure StrictFlight where
  fid : Nat
  key : ScopeCheckKey
  generation : Nat
  startedAt : Nat
  sourceReadAt : Nat
  policyVersion : Nat
  allowed : Bool
  followers : List StrictFollower
  deriving DecidableEq, Repr

/-- Record of a decision delivered when a `StrictFlight` completes. `seq` is a
    monotonically increasing counter distinguishing deliveries produced in
    later steps of a trace. -/
structure StrictDelivery (R : Type) where
  seq : Nat
  replica : R
  fid : Nat
  followerId : Nat
  key : ScopeCheckKey
  joinedAt : Nat
  deliveredAt : Nat
  sourceReadAt : Nat
  policyVersion : Nat
  allowed : Bool
  isLeader : Bool
  deriving DecidableEq, Repr

/-- Per-replica cache and `singleflight` state. `invalidatedUpTo` is the ghost
    `policyVersion` observed at the replica's most recent `Invalidate`. -/
structure StrictReplica (IK : Type) where
  generation : Nat := 0
  invalidatedAt : Option Nat := none
  invalidatedUpTo : Nat := 0
  iterEntries : List (IK × StrictIterEntry) := []
  scopeEntries : List (ScopeCheckKey × StrictScopeEntry) := []
  inFlightIters : List (InFlightRead IK) := []
  flights : List (ScopeFlightKey × StrictFlight) := []
  deriving DecidableEq, Repr

/-- Multi-replica state of the strict target cache contract. -/
structure StrictCacheState (R IK : Type) where
  now : Nat := 0
  policyVersion : Nat := 0
  nextSeq : Nat := 0
  commits : List (CommitRecord R) := []
  replicas : List (R × StrictReplica IK) := []
  deliveries : List (StrictDelivery R) := []
  deriving DecidableEq, Repr

def initStrictCache (R IK : Type) : StrictCacheState R IK := {}

def getReplica {R IK : Type} [DecidableEq R]
    (s : StrictCacheState R IK) (r : R) : StrictReplica IK :=
  (assocGet s.replicas r).getD {}

def putReplica {R IK : Type} [DecidableEq R]
    (s : StrictCacheState R IK) (r : R) (rep : StrictReplica IK) :
    StrictCacheState R IK :=
  { s with replicas := assocPut s.replicas r rep }

/-- Live iterator cache lookup on replica `r` at `s.now`. -/
def strictIterGet {R IK : Type} [DecidableEq R] [DecidableEq IK]
    (s : StrictCacheState R IK) (r : R) (ik : IK) : Option StrictIterEntry :=
  let rep := getReplica s r
  match assocGet rep.iterEntries ik with
  | none => none
  | some e =>
      if decide (e.generation = rep.generation)
          && strictlyAfterOpt e.lastModified rep.invalidatedAt
          && decide (s.now < e.expiresAt) then
        some e
      else
        none

/-- Live scope cache lookup on replica `r` at `s.now`. Returns
    `some (policyVersion, allowed)` on a hit. -/
def strictScopeGet {R IK : Type} [DecidableEq R]
    (s : StrictCacheState R IK) (r : R) (k : ScopeCheckKey) :
    Option (Nat × Bool) :=
  let rep := getReplica s r
  match assocGet rep.scopeEntries k with
  | none => none
  | some e =>
      if decide (e.generation = rep.generation) && decide (s.now < e.expiresAt) then
        some (e.policyVersion, e.allowed)
      else
        none

/-- Active flight lookup on replica `r` at its current generation. -/
def strictFlightGet {R IK : Type} [DecidableEq R]
    (s : StrictCacheState R IK) (r : R) (k : ScopeCheckKey) :
    Option StrictFlight :=
  let rep := getReplica s r
  assocGet rep.flights { key := k, generation := rep.generation }

/-- Applies `Invalidate` to replica `r` at `(s.now, s.policyVersion)`. -/
def strictInvalidateReplica {R IK : Type} [DecidableEq R]
    (s : StrictCacheState R IK) (r : R) : StrictCacheState R IK :=
  let rep := getReplica s r
  putReplica s r
    { rep with
      generation := rep.generation + 1
      invalidatedAt := maxOpt rep.invalidatedAt s.now
      invalidatedUpTo := s.policyVersion }

/-- Records a policy commit outcome without yet running `Invalidate`, allowing
    traces to interleave reads between commit and post-commit `Invalidate`. -/
def strictRecordCommit {R IK : Type}
    (s : StrictCacheState R IK) (r : R) (outcome : CommitOutcome) :
    StrictCacheState R IK :=
  if outcome.didCommit then
    let newPv := s.policyVersion + 1
    let recItem : CommitRecord R :=
      { writer := r, version := newPv, commitAt := s.now, outcome := outcome }
    { s with policyVersion := newPv, commits := recItem :: s.commits }
  else
    s

/-- Transitions of the strict target cache and `singleflight` contract. -/
inductive StrictAction (R IK : Type) where
  | tick (dt : Nat)
  /-- Policy commit outcome before post-commit `Invalidate` runs. -/
  | commitPending (r : R) (outcome : CommitOutcome)
  /-- Post-commit `Invalidate` on replica `r`. -/
  | invalidate (r : R)
  /-- Policy commit outcome immediately followed by `Invalidate` on `r` for
      every outcome (including `.ambiguousCommitted` and `.ambiguousAborted`). -/
  | commitAndInvalidate (r : R) (outcome : CommitOutcome)
  /-- Starts a DB iterator read on replica `r` at `s.now`. -/
  | startIterRead (r : R) (rid : Nat) (ik : IK) (payload : Bool)
  /-- Flushes an iterator read with `LastModified`-anchored remaining TTL
      `iteratorTTL - (now - readAt)`, checking `invalidatedAt` before insert. -/
  | flushIter (r : R) (rid : Nat)
  /-- Same as `flushIter`, modeling `Invalidate` racing between the pre-insert
      `invalidatedAt` check and insertion; `strictIterGet` still filters it. -/
  | flushIterRacy (r : R) (rid : Nat)
  /-- Starts a scope probe flight reading directly from PostgreSQL at `s.now`. -/
  | startFlightFromDB (r : R) (fid : Nat) (leaderId : Nat) (key : ScopeCheckKey) (allowed : Bool)
  /-- Starts a scope probe flight backed by a live `strictIterGet` entry. -/
  | startFlightFromIter (r : R) (fid : Nat) (leaderId : Nat) (key : ScopeCheckKey) (ik : IK) (allowed : Bool)
  /-- Joins an active flight on `r` for `(key, rep.generation)` only while
      `s.now < fl.startedAt + cfg.scopeTTL`. -/
  | joinFlight (r : R) (key : ScopeCheckKey) (followerId : Nat)
  /-- Completes flight `fKey`. Delivers to waiters only when
      `fl.generation = rep.generation`, and writes `scopeEntries` only when
      `s.now < fl.startedAt + cfg.scopeTTL` as well. -/
  | finishFlight (r : R) (fKey : ScopeFlightKey)
  /-- Cancels flight `fKey` (last waiter left or probe timeout). -/
  | cancelFlight (r : R) (fKey : ScopeFlightKey)
  /-- Evicts an iterator cache entry. -/
  | evictIter (r : R) (ik : IK)
  /-- Evicts a scope cache entry. -/
  | evictScope (r : R) (key : ScopeCheckKey)
  deriving DecidableEq, Repr

/-- Returns the `ScopeCheckKey` targeted by a scope-cache or flight action, or
    `none` for global, commit, invalidation, or iterator actions. -/
def StrictAction.scopeKey? {R IK : Type} : StrictAction R IK → Option ScopeCheckKey
  | .startFlightFromDB _ _ _ k _ => some k
  | .startFlightFromIter _ _ _ k _ _ => some k
  | .joinFlight _ k _ => some k
  | .finishFlight _ fk => some fk.key
  | .cancelFlight _ fk => some fk.key
  | .evictScope _ k => some k
  | _ => none

def canStartFlight (cfg : StrictCacheConfig) (now : Nat)
    (existing : Option StrictFlight) : Bool :=
  match existing with
  | none => true
  | some old => decide (¬ (now < old.startedAt + cfg.scopeTTL))

def mkDeliveries {R : Type} (seq : Nat) (r : R) (now : Nat)
    (fl : StrictFlight) : List (StrictDelivery R) :=
  fl.followers.map (fun f =>
    { seq := seq
    , replica := r
    , fid := fl.fid
    , followerId := f.followerId
    , key := fl.key
    , joinedAt := f.joinedAt
    , deliveredAt := now
    , sourceReadAt := fl.sourceReadAt
    , policyVersion := fl.policyVersion
    , allowed := fl.allowed
    , isLeader := f.isLeader })

/-- Single-step transition of the strict target cache contract. -/
def strictStep {R IK : Type} [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (s : StrictCacheState R IK) :
    StrictAction R IK → StrictCacheState R IK
  | .tick dt => { s with now := s.now + dt }
  | .commitPending r outcome => strictRecordCommit s r outcome
  | .invalidate r => strictInvalidateReplica s r
  | .commitAndInvalidate r outcome =>
      strictInvalidateReplica (strictRecordCommit s r outcome) r
  | .startIterRead r rid ik payload =>
      let rep := getReplica s r
      let rd : InFlightRead IK :=
        { rid := rid, key := ik, readGen := rep.generation
        , readAt := s.now, policyVersion := s.policyVersion, payload := payload }
      putReplica s r { rep with inFlightIters := rd :: dropRead rep.inFlightIters rid }
  | .flushIter r rid =>
      let rep := getReplica s r
      match findRead rep.inFlightIters rid with
      | none => s
      | some rd =>
          let rem := remainingTTL cfg.iteratorTTL s.now rd.readAt
          let entries' :=
            if decide (rd.readAt ≤ s.now) && decide (rem > 0)
                && strictlyAfterOpt rd.readAt rep.invalidatedAt then
              assocPut rep.iterEntries rd.key
                { generation := rep.generation
                , lastModified := rd.readAt
                , expiresAt := s.now + rem
                , policyVersion := rd.policyVersion
                , payload := rd.payload }
            else
              rep.iterEntries
          putReplica s r
            { rep with
              iterEntries := entries'
              inFlightIters := dropRead rep.inFlightIters rid }
  | .flushIterRacy r rid =>
      let rep := getReplica s r
      match findRead rep.inFlightIters rid with
      | none => s
      | some rd =>
          let rem := remainingTTL cfg.iteratorTTL s.now rd.readAt
          let entries' :=
            if decide (rd.readAt ≤ s.now) && decide (rem > 0) then
              assocPut rep.iterEntries rd.key
                { generation := rep.generation
                , lastModified := rd.readAt
                , expiresAt := s.now + rem
                , policyVersion := rd.policyVersion
                , payload := rd.payload }
            else
              rep.iterEntries
          putReplica s r
            { rep with
              iterEntries := entries'
              inFlightIters := dropRead rep.inFlightIters rid }
  | .startFlightFromDB r fid leaderId key allowed =>
      let rep := getReplica s r
      let fKey : ScopeFlightKey := { key := key, generation := rep.generation }
      if canStartFlight cfg s.now (assocGet rep.flights fKey) then
        let leader : StrictFollower :=
          { followerId := leaderId, key := key, joinedAt := s.now, isLeader := true }
        let fl : StrictFlight :=
          { fid := fid, key := key, generation := rep.generation
          , startedAt := s.now, sourceReadAt := s.now
          , policyVersion := s.policyVersion, allowed := allowed
          , followers := [leader] }
        putReplica s r { rep with flights := assocPut rep.flights fKey fl }
      else
        s
  | .startFlightFromIter r fid leaderId key ik allowed =>
      let rep := getReplica s r
      let fKey : ScopeFlightKey := { key := key, generation := rep.generation }
      match strictIterGet s r ik with
      | none => s
      | some e =>
          if canStartFlight cfg s.now (assocGet rep.flights fKey) then
            let leader : StrictFollower :=
              { followerId := leaderId, key := key, joinedAt := s.now, isLeader := true }
            let fl : StrictFlight :=
              { fid := fid, key := key, generation := rep.generation
              , startedAt := s.now, sourceReadAt := e.lastModified
              , policyVersion := e.policyVersion, allowed := allowed
              , followers := [leader] }
            putReplica s r { rep with flights := assocPut rep.flights fKey fl }
          else
            s
  | .joinFlight r key followerId =>
      let rep := getReplica s r
      let fKey : ScopeFlightKey := { key := key, generation := rep.generation }
      match assocGet rep.flights fKey with
      | none => s
      | some fl =>
          if decide (fl.generation = rep.generation)
              && decide (fl.key = key)
              && decide (s.now < fl.startedAt + cfg.scopeTTL) then
            let f : StrictFollower :=
              { followerId := followerId, key := key, joinedAt := s.now, isLeader := false }
            putReplica s r
              { rep with
                flights := assocPut rep.flights fKey { fl with followers := f :: fl.followers } }
          else
            s
  | .finishFlight r fKey =>
      let rep := getReplica s r
      match assocGet rep.flights fKey with
      | none => s
      | some fl =>
          let flights' := assocDelete rep.flights fKey
          if decide (fl.generation = rep.generation) then
            let scope' :=
              if decide (s.now < fl.startedAt + cfg.scopeTTL) then
                assocPut rep.scopeEntries fKey.key
                  { generation := fl.generation
                  , startedAt := fl.startedAt
                  , sourceReadAt := fl.sourceReadAt
                  , expiresAt := fl.startedAt + cfg.scopeTTL
                  , policyVersion := fl.policyVersion
                  , allowed := fl.allowed }
              else
                rep.scopeEntries
            let s' := putReplica s r { rep with flights := flights', scopeEntries := scope' }
            { s' with
              nextSeq := s.nextSeq + 1
              deliveries := mkDeliveries s.nextSeq r s.now fl ++ s.deliveries }
          else
            putReplica s r { rep with flights := flights' }
  | .cancelFlight r fKey =>
      let rep := getReplica s r
      putReplica s r { rep with flights := assocDelete rep.flights fKey }
  | .evictIter r ik =>
      let rep := getReplica s r
      putReplica s r { rep with iterEntries := assocDelete rep.iterEntries ik }
  | .evictScope r key =>
      let rep := getReplica s r
      putReplica s r { rep with scopeEntries := assocDelete rep.scopeEntries key }

def runStrict {R IK : Type} [DecidableEq R] [DecidableEq IK]
    (cfg : StrictCacheConfig) (s : StrictCacheState R IK)
    (acts : List (StrictAction R IK)) : StrictCacheState R IK :=
  acts.foldl (strictStep cfg) s

end SubstrateFormal.Authz
