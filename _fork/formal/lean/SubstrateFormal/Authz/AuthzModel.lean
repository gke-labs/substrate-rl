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
# Authorization model

Executable, total Lean 4 model of `cmd/ateapi/internal/authz`:

1. Every type and `can_*` relation in `model.fga`, parameterized over an
   arbitrary identifier type `Id` with `DecidableEq`.
2. Contextual grant injection and scope-level caching in `authorizer.go`
   (`scopeCanonicalObject`, `nonScopeCacheableRelations`, `Authorizer.Check`,
   and `splitCacheTTL` in `authz_util.go`).
3. Generation and `invalidatedAt` invalidation in `check_cache.go`
   (`checkCache.Get`, `checkCache.Set`, `checkCache.Invalidate`,
   `isStaleIteratorEntry`) alongside `Authorizer.putScopeDecision`.
4. The `atelet` node-scoped interceptor rule in `atelet.go` and
   `interceptor.go`, modeled separately from `model.fga`.
-/

namespace SubstrateFormal.Authz

/-! ## OpenFGA types, principals, and relations (`model.fga`) -/

/-- All 11 object types declared in `cmd/ateapi/internal/authz/model.fga`. -/
inductive ObjType where
  | user
  | node
  | worker
  | global
  | csiDriver
  | externalVolumeClass
  | atespace
  | actorTemplate
  | tag
  | externalVolume
  | actor
  deriving DecidableEq, Repr

def ObjType.name : ObjType → String
  | .user => "user"
  | .node => "node"
  | .worker => "worker"
  | .global => "global"
  | .csiDriver => "csi_driver"
  | .externalVolumeClass => "external_volume_class"
  | .atespace => "atespace"
  | .actorTemplate => "actor_template"
  | .tag => "tag"
  | .externalVolume => "external_volume"
  | .actor => "actor"

def allObjTypes : List ObjType :=
  [ .user, .node, .worker, .global, .csiDriver, .externalVolumeClass
  , .atespace, .actorTemplate, .tag, .externalVolume, .actor ]

/-- A principal evaluated by `model.fga`: either `user:<id>` or `node:<id>`. -/
inductive Principal (Id : Type) where
  | user (id : Id)
  | node (id : Id)
  deriving DecidableEq, Repr

/-- Authentication method from `internal/principal` (`KindMTLS`, `KindJWT`). -/
inductive AuthKind where
  | mtls
  | jwt
  deriving DecidableEq, Repr

/-- Direct `[user]` roles on `type global`. -/
inductive GlobalRole where
  | owner
  | viewer
  | controller
  | egressGateway
  | ingressRouter
  | apiServerSidecar
  deriving DecidableEq, Repr

def GlobalRole.name : GlobalRole → String
  | .owner => "owner"
  | .viewer => "viewer"
  | .controller => "controller"
  | .egressGateway => "egress_gateway"
  | .ingressRouter => "ingress_router"
  | .apiServerSidecar => "api_server_sidecar"

/-- Direct `[user]` roles on `type atespace`. -/
inductive AtespaceRole where
  | owner
  | editor
  | viewer
  deriving DecidableEq, Repr

def AtespaceRole.name : AtespaceRole → String
  | .owner => "owner"
  | .editor => "editor"
  | .viewer => "viewer"

/-- Direct `[user]` relations on `type actor`. -/
inductive ActorDirectRel where
  | canResume
  | canSuspend
  | canRevert
  deriving DecidableEq, Repr

def ActorDirectRel.name : ActorDirectRel → String
  | .canResume => "can_resume"
  | .canSuspend => "can_suspend"
  | .canRevert => "can_revert"

/-- All `can_*` relations on `type worker`. -/
inductive WorkerRel where
  | canGet
  | canListActorAssignments
  | canUpdate
  | canDelete
  | canDrain
  deriving DecidableEq, Repr

def WorkerRel.name : WorkerRel → String
  | .canGet => "can_get"
  | .canListActorAssignments => "can_list_actor_assignments"
  | .canUpdate => "can_update"
  | .canDelete => "can_delete"
  | .canDrain => "can_drain"

def allWorkerRels : List WorkerRel :=
  [ .canGet, .canListActorAssignments, .canUpdate, .canDelete, .canDrain ]

/-- All `can_*` relations on `type global`. -/
inductive GlobalRel where
  | canCreateAtespace
  | canListAtespaces
  | canCreateWorker
  | canListWorkers
  | canListActors
  | canListActorTemplates
  | canListTags
  | canListExternalVolumes
  | canCreateCsiDriver
  | canListCsiDrivers
  | canCreateExternalVolumeClass
  | canListExternalVolumeClasses
  | canCreateAccessPolicy
  | canGetAccessPolicy
  | canUpdateAccessPolicy
  deriving DecidableEq, Repr

def GlobalRel.name : GlobalRel → String
  | .canCreateAtespace => "can_create_atespace"
  | .canListAtespaces => "can_list_atespaces"
  | .canCreateWorker => "can_create_worker"
  | .canListWorkers => "can_list_workers"
  | .canListActors => "can_list_actors"
  | .canListActorTemplates => "can_list_actor_templates"
  | .canListTags => "can_list_tags"
  | .canListExternalVolumes => "can_list_external_volumes"
  | .canCreateCsiDriver => "can_create_csi_driver"
  | .canListCsiDrivers => "can_list_csi_drivers"
  | .canCreateExternalVolumeClass => "can_create_external_volume_class"
  | .canListExternalVolumeClasses => "can_list_external_volume_classes"
  | .canCreateAccessPolicy => "can_create_access_policy"
  | .canGetAccessPolicy => "can_get_access_policy"
  | .canUpdateAccessPolicy => "can_update_access_policy"

def allGlobalRels : List GlobalRel :=
  [ .canCreateAtespace, .canListAtespaces, .canCreateWorker, .canListWorkers
  , .canListActors, .canListActorTemplates, .canListTags, .canListExternalVolumes
  , .canCreateCsiDriver, .canListCsiDrivers
  , .canCreateExternalVolumeClass, .canListExternalVolumeClasses
  , .canCreateAccessPolicy, .canGetAccessPolicy, .canUpdateAccessPolicy ]

/-- All `can_*` relations on `type csi_driver`. -/
inductive CsiDriverRel where
  | canGet
  | canUpdate
  | canDelete
  deriving DecidableEq, Repr

def CsiDriverRel.name : CsiDriverRel → String
  | .canGet => "can_get"
  | .canUpdate => "can_update"
  | .canDelete => "can_delete"

def allCsiDriverRels : List CsiDriverRel :=
  [ .canGet, .canUpdate, .canDelete ]

/-- All `can_*` relations on `type external_volume_class`. -/
inductive ExternalVolumeClassRel where
  | canGet
  | canDelete
  deriving DecidableEq, Repr

def ExternalVolumeClassRel.name : ExternalVolumeClassRel → String
  | .canGet => "can_get"
  | .canDelete => "can_delete"

def allExternalVolumeClassRels : List ExternalVolumeClassRel :=
  [ .canGet, .canDelete ]

/-- All `can_*` relations on `type atespace`. -/
inductive AtespaceRel where
  | canCreateAccessPolicy
  | canGetAccessPolicy
  | canUpdateAccessPolicy
  | canDeleteAccessPolicy
  | canCreateActor
  | canCreateActorTemplate
  | canListActors
  | canListActorTemplates
  | canCreateTag
  | canListTags
  | canListExternalVolumes
  | canGet
  | canDelete
  deriving DecidableEq, Repr

def AtespaceRel.name : AtespaceRel → String
  | .canCreateAccessPolicy => "can_create_access_policy"
  | .canGetAccessPolicy => "can_get_access_policy"
  | .canUpdateAccessPolicy => "can_update_access_policy"
  | .canDeleteAccessPolicy => "can_delete_access_policy"
  | .canCreateActor => "can_create_actor"
  | .canCreateActorTemplate => "can_create_actor_template"
  | .canListActors => "can_list_actors"
  | .canListActorTemplates => "can_list_actor_templates"
  | .canCreateTag => "can_create_tag"
  | .canListTags => "can_list_tags"
  | .canListExternalVolumes => "can_list_external_volumes"
  | .canGet => "can_get"
  | .canDelete => "can_delete"

def allAtespaceRels : List AtespaceRel :=
  [ .canCreateAccessPolicy, .canGetAccessPolicy, .canUpdateAccessPolicy
  , .canDeleteAccessPolicy, .canCreateActor, .canCreateActorTemplate
  , .canListActors, .canListActorTemplates, .canCreateTag, .canListTags
  , .canListExternalVolumes, .canGet, .canDelete ]

/-- All `can_*` relations on `type actor_template`. -/
inductive ActorTemplateRel where
  | canGet
  | canUseTemplate
  | canDelete
  deriving DecidableEq, Repr

def ActorTemplateRel.name : ActorTemplateRel → String
  | .canGet => "can_get"
  | .canUseTemplate => "can_use_template"
  | .canDelete => "can_delete"

def allActorTemplateRels : List ActorTemplateRel :=
  [ .canGet, .canUseTemplate, .canDelete ]

/-- All `can_*` relations on `type tag`. -/
inductive TagRel where
  | canGet
  | canUpdate
  | canDelete
  | canUseTag
  deriving DecidableEq, Repr

def TagRel.name : TagRel → String
  | .canGet => "can_get"
  | .canUpdate => "can_update"
  | .canDelete => "can_delete"
  | .canUseTag => "can_use_tag"

def allTagRels : List TagRel :=
  [ .canGet, .canUpdate, .canDelete, .canUseTag ]

/-- All `can_*` relations on `type external_volume`. -/
inductive ExternalVolumeRel where
  | canGet
  deriving DecidableEq, Repr

def ExternalVolumeRel.name : ExternalVolumeRel → String
  | .canGet => "can_get"

def allExternalVolumeRels : List ExternalVolumeRel :=
  [ .canGet ]

/-- All `can_*` relations on `type actor`. -/
inductive ActorRel where
  | canGet
  | canUpdate
  | canDelete
  | canGetEgressPolicy
  | canCreateEgressPolicy
  | canUpdateEgressPolicy
  | canDeleteEgressPolicy
  | canMintWorkerActorCredential
  | canMintActorJwt
  | canMintActorCertificate
  | canResume
  | canSuspend
  | canRevert
  deriving DecidableEq, Repr

def ActorRel.name : ActorRel → String
  | .canGet => "can_get"
  | .canUpdate => "can_update"
  | .canDelete => "can_delete"
  | .canGetEgressPolicy => "can_get_egress_policy"
  | .canCreateEgressPolicy => "can_create_egress_policy"
  | .canUpdateEgressPolicy => "can_update_egress_policy"
  | .canDeleteEgressPolicy => "can_delete_egress_policy"
  | .canMintWorkerActorCredential => "can_mint_worker_actor_credential"
  | .canMintActorJwt => "can_mint_actor_jwt"
  | .canMintActorCertificate => "can_mint_actor_certificate"
  | .canResume => "can_resume"
  | .canSuspend => "can_suspend"
  | .canRevert => "can_revert"

def allActorRels : List ActorRel :=
  [ .canGet, .canUpdate, .canDelete
  , .canGetEgressPolicy, .canCreateEgressPolicy, .canUpdateEgressPolicy, .canDeleteEgressPolicy
  , .canMintWorkerActorCredential, .canMintActorJwt, .canMintActorCertificate
  , .canResume, .canSuspend, .canRevert ]

/-- A `(type, can_*)` pair declared in `model.fga`. -/
inductive Permission where
  | worker (rel : WorkerRel)
  | global (rel : GlobalRel)
  | csiDriver (rel : CsiDriverRel)
  | externalVolumeClass (rel : ExternalVolumeClassRel)
  | atespace (rel : AtespaceRel)
  | actorTemplate (rel : ActorTemplateRel)
  | tag (rel : TagRel)
  | externalVolume (rel : ExternalVolumeRel)
  | actor (rel : ActorRel)
  deriving DecidableEq, Repr

def Permission.objType : Permission → ObjType
  | .worker _ => .worker
  | .global _ => .global
  | .csiDriver _ => .csiDriver
  | .externalVolumeClass _ => .externalVolumeClass
  | .atespace _ => .atespace
  | .actorTemplate _ => .actorTemplate
  | .tag _ => .tag
  | .externalVolume _ => .externalVolume
  | .actor _ => .actor

def Permission.relName : Permission → String
  | .worker r => r.name
  | .global r => r.name
  | .csiDriver r => r.name
  | .externalVolumeClass r => r.name
  | .atespace r => r.name
  | .actorTemplate r => r.name
  | .tag r => r.name
  | .externalVolume r => r.name
  | .actor r => r.name

def allPermissions : List Permission :=
  allWorkerRels.map .worker
    ++ allGlobalRels.map .global
    ++ allCsiDriverRels.map .csiDriver
    ++ allExternalVolumeClassRels.map .externalVolumeClass
    ++ allAtespaceRels.map .atespace
    ++ allActorTemplateRels.map .actorTemplate
    ++ allTagRels.map .tag
    ++ allExternalVolumeRels.map .externalVolume
    ++ allActorRels.map .actor

/-- All 23 non-`can_*` relations (roles and structural links) declared in
    `cmd/ateapi/internal/authz/model.fga`. -/
def allNonCanRelations : List (ObjType × String) :=
  [ (.worker, "parent_global"), (.worker, "host_node")
  , (.global, "owner"), (.global, "viewer"), (.global, "controller")
  , (.global, "egress_gateway"), (.global, "ingress_router"), (.global, "api_server_sidecar")
  , (.csiDriver, "parent_global")
  , (.externalVolumeClass, "parent_global")
  , (.atespace, "parent_global"), (.atespace, "owner"), (.atespace, "editor")
  , (.atespace, "viewer"), (.atespace, "egress_gateway"), (.atespace, "ingress_router")
  , (.atespace, "api_server_sidecar")
  , (.actorTemplate, "parent_atespace")
  , (.tag, "parent_atespace")
  , (.externalVolume, "parent_atespace")
  , (.actor, "parent_atespace"), (.actor, "scheduled_worker"), (.actor, "host_node") ]

/-- A concrete object ID paired with a `can_*` relation valid for its type. -/
inductive CheckTarget (Id : Type) where
  | worker (id : Id) (rel : WorkerRel)
  | global (id : Id) (rel : GlobalRel)
  | csiDriver (id : Id) (rel : CsiDriverRel)
  | externalVolumeClass (id : Id) (rel : ExternalVolumeClassRel)
  | atespace (id : Id) (rel : AtespaceRel)
  | actorTemplate (id : Id) (rel : ActorTemplateRel)
  | tag (id : Id) (rel : TagRel)
  | externalVolume (id : Id) (rel : ExternalVolumeRel)
  | actor (id : Id) (rel : ActorRel)
  deriving DecidableEq, Repr

def CheckTarget.perm {Id : Type} : CheckTarget Id → Permission
  | .worker _ r => .worker r
  | .global _ r => .global r
  | .csiDriver _ r => .csiDriver r
  | .externalVolumeClass _ r => .externalVolumeClass r
  | .atespace _ r => .atespace r
  | .actorTemplate _ r => .actorTemplate r
  | .tag _ r => .tag r
  | .externalVolume _ r => .externalVolume r
  | .actor _ r => .actor r

/-- Tuple graph storing every direct relation allowed by `model.fga`.
    Edge pairs are `(object, target)`, matching OpenFGA's `target` in the
    `user` slot of a `parent_global`, `parent_atespace`, `host_node`, or
    `scheduled_worker` tuple. -/
structure Graph (Id : Type) where
  globalRoles : List (Id × GlobalRole × Id) := []
  atespaceRoles : List (Id × AtespaceRole × Id) := []
  actorDirect : List (Id × ActorDirectRel × Id) := []
  workerParentGlobal : List (Id × Id) := []
  csiDriverParentGlobal : List (Id × Id) := []
  extVolClassParentGlobal : List (Id × Id) := []
  atespaceParentGlobal : List (Id × Id) := []
  actorTemplateParentAtespace : List (Id × Id) := []
  tagParentAtespace : List (Id × Id) := []
  extVolParentAtespace : List (Id × Id) := []
  actorParentAtespace : List (Id × Id) := []
  workerHostNode : List (Id × Id) := []
  actorScheduledWorker : List (Id × Id) := []
  deriving DecidableEq, Repr

section Eval

variable {Id : Type} [DecidableEq Id]

/-- True iff some `(src, dst)` edge in `edges` satisfies `pred dst`. -/
def anyEdge (edges : List (Id × Id)) (src : Id) (pred : Id → Bool) : Bool :=
  edges.any (fun e => decide (e.1 = src) && pred e.2)

def hasGlobalDirect (g : Graph Id) (p : Principal Id) (r : GlobalRole) (gid : Id) : Bool :=
  match p with
  | .user u => g.globalRoles.any (fun t => decide (t = (u, r, gid)))
  | .node _ => false

def hasAtespaceDirect (g : Graph Id) (p : Principal Id) (r : AtespaceRole) (aid : Id) : Bool :=
  match p with
  | .user u => g.atespaceRoles.any (fun t => decide (t = (u, r, aid)))
  | .node _ => false

def hasActorDirect (g : Graph Id) (p : Principal Id) (r : ActorDirectRel) (aid : Id) : Bool :=
  match p with
  | .user u => g.actorDirect.any (fun t => decide (t = (u, r, aid)))
  | .node _ => false

def isGlobalOwner (g : Graph Id) (p : Principal Id) (gid : Id) : Bool :=
  hasGlobalDirect g p .owner gid

def isGlobalViewer (g : Graph Id) (p : Principal Id) (gid : Id) : Bool :=
  hasGlobalDirect g p .viewer gid || isGlobalOwner g p gid

def isGlobalController (g : Graph Id) (p : Principal Id) (gid : Id) : Bool :=
  hasGlobalDirect g p .controller gid

def isGlobalEgressGateway (g : Graph Id) (p : Principal Id) (gid : Id) : Bool :=
  hasGlobalDirect g p .egressGateway gid

def isGlobalIngressRouter (g : Graph Id) (p : Principal Id) (gid : Id) : Bool :=
  hasGlobalDirect g p .ingressRouter gid

def isGlobalApiServerSidecar (g : Graph Id) (p : Principal Id) (gid : Id) : Bool :=
  hasGlobalDirect g p .apiServerSidecar gid

def isAtespaceOwner (g : Graph Id) (p : Principal Id) (aid : Id) : Bool :=
  hasAtespaceDirect g p .owner aid
    || anyEdge g.atespaceParentGlobal aid (isGlobalOwner g p)

def isAtespaceEditor (g : Graph Id) (p : Principal Id) (aid : Id) : Bool :=
  hasAtespaceDirect g p .editor aid || isAtespaceOwner g p aid

def isAtespaceViewer (g : Graph Id) (p : Principal Id) (aid : Id) : Bool :=
  hasAtespaceDirect g p .viewer aid
    || isAtespaceEditor g p aid
    || anyEdge g.atespaceParentGlobal aid (isGlobalViewer g p)

def isAtespaceEgressGateway (g : Graph Id) (p : Principal Id) (aid : Id) : Bool :=
  anyEdge g.atespaceParentGlobal aid (isGlobalEgressGateway g p)

def isAtespaceIngressRouter (g : Graph Id) (p : Principal Id) (aid : Id) : Bool :=
  anyEdge g.atespaceParentGlobal aid (isGlobalIngressRouter g p)

def isAtespaceApiServerSidecar (g : Graph Id) (p : Principal Id) (aid : Id) : Bool :=
  anyEdge g.atespaceParentGlobal aid (isGlobalApiServerSidecar g p)

def isWorkerHostNode (g : Graph Id) (p : Principal Id) (wid : Id) : Bool :=
  match p with
  | .user _ => false
  | .node n => g.workerHostNode.any (fun e => decide (e = (wid, n)))

def isActorHostNode (g : Graph Id) (p : Principal Id) (aid : Id) : Bool :=
  anyEdge g.actorScheduledWorker aid (isWorkerHostNode g p)

def evalWorker (g : Graph Id) (p : Principal Id) (wid : Id) : WorkerRel → Bool
  | .canGet =>
      anyEdge g.workerParentGlobal wid (isGlobalViewer g p)
        || anyEdge g.workerParentGlobal wid (isGlobalController g p)
  | .canListActorAssignments =>
      anyEdge g.workerParentGlobal wid (isGlobalViewer g p)
  | .canUpdate =>
      anyEdge g.workerParentGlobal wid (isGlobalOwner g p)
        || anyEdge g.workerParentGlobal wid (isGlobalController g p)
  | .canDelete =>
      anyEdge g.workerParentGlobal wid (isGlobalOwner g p)
        || anyEdge g.workerParentGlobal wid (isGlobalController g p)
  | .canDrain =>
      anyEdge g.workerParentGlobal wid (isGlobalOwner g p)
        || anyEdge g.workerParentGlobal wid (isGlobalController g p)

def evalGlobal (g : Graph Id) (p : Principal Id) (gid : Id) : GlobalRel → Bool
  | .canCreateAtespace => isGlobalOwner g p gid
  | .canListAtespaces => isGlobalViewer g p gid
  | .canCreateWorker => isGlobalOwner g p gid || isGlobalController g p gid
  | .canListWorkers => isGlobalViewer g p gid || isGlobalController g p gid
  | .canListActors =>
      isGlobalViewer g p gid || isGlobalIngressRouter g p gid || isGlobalEgressGateway g p gid
  | .canListActorTemplates => isGlobalViewer g p gid
  | .canListTags => isGlobalViewer g p gid
  | .canListExternalVolumes => isGlobalViewer g p gid
  | .canCreateCsiDriver => isGlobalOwner g p gid
  | .canListCsiDrivers => isGlobalViewer g p gid
  | .canCreateExternalVolumeClass => isGlobalOwner g p gid
  | .canListExternalVolumeClasses => isGlobalViewer g p gid
  | .canCreateAccessPolicy => isGlobalOwner g p gid
  | .canGetAccessPolicy => isGlobalViewer g p gid
  | .canUpdateAccessPolicy => isGlobalOwner g p gid

def evalCsiDriver (g : Graph Id) (p : Principal Id) (cid : Id) : CsiDriverRel → Bool
  | .canGet => anyEdge g.csiDriverParentGlobal cid (isGlobalViewer g p)
  | .canUpdate => anyEdge g.csiDriverParentGlobal cid (isGlobalOwner g p)
  | .canDelete => anyEdge g.csiDriverParentGlobal cid (isGlobalOwner g p)

def evalExternalVolumeClass (g : Graph Id) (p : Principal Id) (cid : Id) : ExternalVolumeClassRel → Bool
  | .canGet => anyEdge g.extVolClassParentGlobal cid (isGlobalViewer g p)
  | .canDelete => anyEdge g.extVolClassParentGlobal cid (isGlobalOwner g p)

def evalAtespace (g : Graph Id) (p : Principal Id) (aid : Id) : AtespaceRel → Bool
  | .canCreateAccessPolicy => isAtespaceOwner g p aid
  | .canGetAccessPolicy => isAtespaceViewer g p aid
  | .canUpdateAccessPolicy => isAtespaceOwner g p aid
  | .canDeleteAccessPolicy => isAtespaceOwner g p aid
  | .canCreateActor => isAtespaceEditor g p aid
  | .canCreateActorTemplate => isAtespaceEditor g p aid
  | .canListActors => isAtespaceViewer g p aid
  | .canListActorTemplates => isAtespaceViewer g p aid
  | .canCreateTag => isAtespaceEditor g p aid
  | .canListTags => isAtespaceViewer g p aid
  | .canListExternalVolumes => isAtespaceViewer g p aid
  | .canGet => isAtespaceViewer g p aid
  | .canDelete => isAtespaceOwner g p aid

def evalActorTemplate (g : Graph Id) (p : Principal Id) (tid : Id) : ActorTemplateRel → Bool
  | .canGet => anyEdge g.actorTemplateParentAtespace tid (isAtespaceViewer g p)
  | .canUseTemplate => anyEdge g.actorTemplateParentAtespace tid (isAtespaceViewer g p)
  | .canDelete => anyEdge g.actorTemplateParentAtespace tid (isAtespaceEditor g p)

def evalTag (g : Graph Id) (p : Principal Id) (tid : Id) : TagRel → Bool
  | .canGet => anyEdge g.tagParentAtespace tid (isAtespaceViewer g p)
  | .canUpdate => anyEdge g.tagParentAtespace tid (isAtespaceEditor g p)
  | .canDelete => anyEdge g.tagParentAtespace tid (isAtespaceEditor g p)
  | .canUseTag => anyEdge g.tagParentAtespace tid (isAtespaceEditor g p)

def evalExternalVolume (g : Graph Id) (p : Principal Id) (vid : Id) : ExternalVolumeRel → Bool
  | .canGet => anyEdge g.extVolParentAtespace vid (isAtespaceViewer g p)

def evalActor (g : Graph Id) (p : Principal Id) (aid : Id) : ActorRel → Bool
  | .canGet =>
      anyEdge g.actorParentAtespace aid (isAtespaceViewer g p)
        || anyEdge g.actorParentAtespace aid (isAtespaceEgressGateway g p)
        || anyEdge g.actorParentAtespace aid (isAtespaceApiServerSidecar g p)
  | .canUpdate => anyEdge g.actorParentAtespace aid (isAtespaceEditor g p)
  | .canDelete => anyEdge g.actorParentAtespace aid (isAtespaceEditor g p)
  | .canGetEgressPolicy =>
      anyEdge g.actorParentAtespace aid (isAtespaceViewer g p)
        || anyEdge g.actorParentAtespace aid (isAtespaceEgressGateway g p)
  | .canCreateEgressPolicy => anyEdge g.actorParentAtespace aid (isAtespaceEditor g p)
  | .canUpdateEgressPolicy => anyEdge g.actorParentAtespace aid (isAtespaceEditor g p)
  | .canDeleteEgressPolicy => anyEdge g.actorParentAtespace aid (isAtespaceEditor g p)
  | .canMintWorkerActorCredential => isActorHostNode g p aid
  | .canMintActorJwt => anyEdge g.actorParentAtespace aid (isAtespaceEgressGateway g p)
  | .canMintActorCertificate => anyEdge g.actorParentAtespace aid (isAtespaceEgressGateway g p)
  | .canResume =>
      hasActorDirect g p .canResume aid
        || anyEdge g.actorParentAtespace aid (isAtespaceEditor g p)
        || anyEdge g.actorParentAtespace aid (isAtespaceIngressRouter g p)
  | .canSuspend =>
      hasActorDirect g p .canSuspend aid
        || anyEdge g.actorParentAtespace aid (isAtespaceEditor g p)
  | .canRevert =>
      hasActorDirect g p .canRevert aid
        || anyEdge g.actorParentAtespace aid (isAtespaceEditor g p)

/-- Evaluates any `model.fga` `can_*` check on `g`. -/
def eval (g : Graph Id) (p : Principal Id) : CheckTarget Id → Bool
  | .worker id r => evalWorker g p id r
  | .global id r => evalGlobal g p id r
  | .csiDriver id r => evalCsiDriver g p id r
  | .externalVolumeClass id r => evalExternalVolumeClass g p id r
  | .atespace id r => evalAtespace g p id r
  | .actorTemplate id r => evalActorTemplate g p id r
  | .tag id r => evalTag g p id r
  | .externalVolume id r => evalExternalVolume g p id r
  | .actor id r => evalActor g p id r

/-- Injects the caller's contextual `global:root` grants, mirroring
    `Authorizer.Check` and `Authorizer.checkRaw`: `systemPrincipals` apply
    only when `kind = .mtls`, while `bootstrapOwners` apply for either kind. -/
def withContextualGrants
    (g : Graph Id)
    (root : Id)
    (bootstrapOwners : List Id)
    (systemPrincipals : List (Id × GlobalRole))
    (kind : AuthKind)
    (uid : Id) : Graph Id :=
  let sys : List (Id × GlobalRole × Id) :=
    match kind with
    | .mtls =>
        systemPrincipals.filterMap (fun sr =>
          if decide (sr.1 = uid) then some (uid, sr.2, root) else none)
    | .jwt => []
  let boot : List (Id × GlobalRole × Id) :=
    if bootstrapOwners.any (fun b => decide (b = uid)) then [(uid, .owner, root)] else []
  { g with globalRoles := sys ++ boot ++ g.globalRoles }

/-- True when `target` is an atespace-scoped object whose every parent edge
    points to `space`. -/
def InAtespace (g : Graph Id) (space : Id) : CheckTarget Id → Prop
  | .atespace id _ => id = space
  | .actorTemplate id _ => ∀ s, (id, s) ∈ g.actorTemplateParentAtespace → s = space
  | .tag id _ => ∀ s, (id, s) ∈ g.tagParentAtespace → s = space
  | .externalVolume id _ => ∀ s, (id, s) ∈ g.extVolParentAtespace → s = space
  | .actor id _ => ∀ s, (id, s) ∈ g.actorParentAtespace → s = space
  | .worker _ _ | .global _ _ | .csiDriver _ _ | .externalVolumeClass _ _ => False

/-- True when `target` is global-scoped (not under any atespace). -/
def IsGlobalScoped : CheckTarget Id → Prop
  | .worker _ _ | .global _ _ | .csiDriver _ _ | .externalVolumeClass _ _ => True
  | _ => False

/-- True when user `u` holds at most the single global role `role` (possibly on
    any global object) and no atespace role or direct actor tuple. -/
def OnlyGlobalRole (g : Graph Id) (u : Id) (role : GlobalRole) : Prop :=
  (∀ r gid, (u, r, gid) ∈ g.globalRoles → r = role)
    ∧ (∀ r aid, (u, r, aid) ∉ g.atespaceRoles)
    ∧ (∀ r aid, (u, r, aid) ∉ g.actorDirect)

/-- True when `g1` and `g2` agree on all fields except `actorDirect`,
    `actorScheduledWorker`, and `workerHostNode`. -/
def SameScopeGraph (g1 g2 : Graph Id) : Prop :=
  g1.globalRoles = g2.globalRoles
    ∧ g1.atespaceRoles = g2.atespaceRoles
    ∧ g1.workerParentGlobal = g2.workerParentGlobal
    ∧ g1.csiDriverParentGlobal = g2.csiDriverParentGlobal
    ∧ g1.extVolClassParentGlobal = g2.extVolClassParentGlobal
    ∧ g1.atespaceParentGlobal = g2.atespaceParentGlobal
    ∧ g1.actorTemplateParentAtespace = g2.actorTemplateParentAtespace
    ∧ g1.tagParentAtespace = g2.tagParentAtespace
    ∧ g1.extVolParentAtespace = g2.extVolParentAtespace
    ∧ g1.actorParentAtespace = g2.actorParentAtespace

/-- True when no direct `[user]` tuple targets actor `aid`. -/
def NoActorDirectOn (g : Graph Id) (aid : Id) : Prop :=
  ∀ u r, (u, r, aid) ∉ g.actorDirect

end Eval

/-! ## Scope-level caching (`authorizer.go`, `authz_util.go`) -/

def globalRootObject : String := "global:root"
def scopeProbeSuffix : String := "__ate_scope_probe__"

/-- Semantic dependence of a `model.fga` permission on per-actor tuples. -/
inductive ScopeClass where
  /-- Depends only on global and atespace roles and structural parent links. -/
  | scopeOnly
  /-- Scope grant plus a direct `[user]` tuple on the actor (`can_resume`,
      `can_suspend`, `can_revert`). -/
  | scopePlusDirect
  /-- Resolves through `scheduled_worker` and `host_node`. -/
  | perObjectNode
  deriving DecidableEq, Repr

def ScopeClass.name : ScopeClass → String
  | .scopeOnly => "scope_only"
  | .scopePlusDirect => "scope_plus_direct"
  | .perObjectNode => "per_object_node"

def scopeClass : Permission → ScopeClass
  | .actor .canResume => .scopePlusDirect
  | .actor .canSuspend => .scopePlusDirect
  | .actor .canRevert => .scopePlusDirect
  | .actor .canMintWorkerActorCredential => .perObjectNode
  | _ => .scopeOnly

/-- How `scopeCanonicalObject` in `authorizer.go` routes a well-formed object
    of the given permission. `csi_driver`, `external_volume_class`, and
    `external_volume` are omitted from `scopeCanonicalObject` and bypass the
    scope cache. -/
inductive ScopeCacheMode where
  | bypass
  | exact
  | probe
  deriving DecidableEq, Repr

def ScopeCacheMode.name : ScopeCacheMode → String
  | .bypass => "bypass"
  | .exact => "exact"
  | .probe => "probe"

def scopeCacheMode : Permission → ScopeCacheMode
  | .global _ => .exact
  | .atespace _ => .exact
  | .worker _ => .probe
  | .actor .canMintWorkerActorCredential => .bypass
  | .actor _ => .probe
  | .actorTemplate _ => .probe
  | .tag _ => .probe
  | .csiDriver _ => .bypass
  | .externalVolumeClass _ => .bypass
  | .externalVolume _ => .bypass

/-- Mirrors `nonScopeCacheableRelations` in `authorizer.go`. -/
def nonScopeCacheableRelations : List (String × String) :=
  [ ("actor", "host_node")
  , ("actor", "can_mint_worker_actor_credential") ]

/-- True when `(objectType, relation)` is in `nonScopeCacheableRelations`. -/
def isNonScopeCacheable (objectType relation : String) : Bool :=
  nonScopeCacheableRelations.any (fun p => p.1 == objectType && p.2 == relation)

/-- Splits `s` on the first occurrence of `sep`, mirroring `strings.Cut`. -/
def cutFirst (s : String) (sep : Char) : Option (String × String) :=
  match s.splitOn (String.singleton sep) with
  | [] => none
  | [_] => none
  | head :: tail => some (head, String.intercalate (String.singleton sep) tail)

private def containsChar (s : String) (c : Char) : Bool :=
  s.toList.any (fun ch => decide (ch = c))

/-- Mirrors `scopeCanonicalObject(relation, object)` in `authorizer.go`.
    Returns `some (scopeObj, exact)` when cached, or `none` for `("", false)`. -/
def scopeCanonicalObject (relation object : String) : Option (String × Bool) :=
  match cutFirst object ':' with
  | none => none
  | some (objectType, id) =>
      if id.isEmpty || isNonScopeCacheable objectType relation then
        none
      else if objectType == "global" then
        if object == globalRootObject then some (object, true) else none
      else if objectType == "atespace" then
        if containsChar id '/' then none else some (object, true)
      else if objectType == "worker" then
        if id == scopeProbeSuffix || containsChar id '/' then none
        else some ("worker:" ++ scopeProbeSuffix, false)
      else if objectType == "actor" || objectType == "actor_template" || objectType == "tag" then
        match cutFirst id '/' with
        | none => none
        | some (atespace, name) =>
            if atespace.isEmpty || name.isEmpty || name == scopeProbeSuffix || containsChar name '/' then
              none
            else
              some (objectType ++ ":" ++ atespace ++ "/" ++ scopeProbeSuffix, false)
      else
        none

/-- Mirrors `Authorizer.Check`'s decision with a scope probe: on `.probe`, a
    positive probe returns `true` and a negative probe falls back to checking
    `target` directly (`exact = false`). -/
def evalWithScopeProbe {Id : Type} [DecidableEq Id]
    (g : Graph Id) (p : Principal Id)
    (target probeTarget : CheckTarget Id) (mode : ScopeCacheMode) : Bool :=
  match mode with
  | .bypass => eval g p target
  | .exact => eval g p target
  | .probe => if eval g p probeTarget then true else eval g p target

/-- Mirrors `splitCacheTTL` in `authz_util.go` for non-negative durations.
    Returns `(scopeTTL, iteratorTTL)`. -/
def splitCacheTTL (total : Nat) : Nat × Nat :=
  let iteratorTTL := total / 2
  (total - iteratorTTL, iteratorTTL)

/-! ## `checkCache` and scope-cache invalidation (`check_cache.go`) -/

/-- A value stored in `checkCache`. `policyVersion` is the ghost policy version
    observed when the read started. `iterator` models
    `*storage.TupleIteratorCacheEntry` and `*storagewrappers.V2IteratorCacheEntry`.
    `other` models any non-iterator value, which `isStaleIteratorEntry` ignores. -/
inductive CacheValue where
  | iterator (lastModified : Nat) (policyVersion : Nat) (payload : Bool)
  | other (readAt : Nat) (policyVersion : Nat) (payload : Bool)
  deriving DecidableEq, Repr

def CacheValue.policyVersion : CacheValue → Nat
  | .iterator _ pv _ => pv
  | .other _ pv _ => pv

def CacheValue.payload : CacheValue → Bool
  | .iterator _ _ b => b
  | .other _ _ b => b

/-- Mirrors `isStaleIteratorEntry` in `check_cache.go`: rejects iterator entries
    whose `lastModified` does not strictly follow `invalidatedAt`. -/
def isStaleIteratorEntry (v : CacheValue) (invalidatedAt : Option Nat) : Bool :=
  match invalidatedAt with
  | none => false
  | some inv =>
      match v with
      | .iterator lm _ _ => decide (¬ (lm > inv))
      | .other _ _ _ => false

/-- One entry in `checkCache`. Omits LRU TTL expiry; `splitCacheTTL` is checked
    separately as a standalone duration bound. -/
structure CachedEntry where
  generation : Nat
  value : CacheValue
  deriving DecidableEq, Repr

structure ScopeEntry where
  generation : Nat
  expiresAt : Nat
  policyVersion : Nat
  allowed : Bool
  deriving DecidableEq, Repr

structure InFlightRead (K : Type) where
  rid : Nat
  key : K
  readGen : Nat
  readAt : Nat
  policyVersion : Nat
  payload : Bool
  deriving DecidableEq, Repr

/-- Combined state of `checkCache` and `Authorizer`'s scope cache, keyed by an
    abstract type `K`. Does not model `Authorizer.checkScopeSingleflight`
    request coalescing or `scopeCheckKey` field layout. -/
structure CheckCacheState (K : Type) where
  now : Nat := 0
  policyVersion : Nat := 0
  generation : Nat := 0
  invalidatedAt : Option Nat := none
  entries : List (K × CachedEntry) := []
  scopeEntries : List (K × ScopeEntry) := []
  inFlight : List (InFlightRead K) := []
  deriving DecidableEq, Repr

def initCache (K : Type) : CheckCacheState K := {}

def assocGet {K V : Type} [DecidableEq K] (xs : List (K × V)) (k : K) : Option V :=
  match xs with
  | [] => none
  | (k', v) :: rest => if decide (k' = k) then some v else assocGet rest k

def assocDelete {K V : Type} [DecidableEq K] (xs : List (K × V)) (k : K) : List (K × V) :=
  xs.filter (fun kv => decide (kv.1 ≠ k))

def assocPut {K V : Type} [DecidableEq K] (xs : List (K × V)) (k : K) (v : V) : List (K × V) :=
  (k, v) :: assocDelete xs k

def findRead {K : Type} (xs : List (InFlightRead K)) (rid : Nat) : Option (InFlightRead K) :=
  match xs with
  | [] => none
  | r :: rest => if decide (r.rid = rid) then some r else findRead rest rid

def dropRead {K : Type} (xs : List (InFlightRead K)) (rid : Nat) : List (InFlightRead K) :=
  xs.filter (fun r => decide (r.rid ≠ rid))

def maxOpt (prev : Option Nat) (now : Nat) : Option Nat :=
  match prev with
  | none => some now
  | some t => if decide (now > t) then some now else some t

/-- Mirrors `checkCache.Invalidate`: advances `invalidatedAt` monotonically to
    `s.now` and increments `generation`. -/
def cacheInvalidate {K : Type} (s : CheckCacheState K) : CheckCacheState K :=
  { s with
    invalidatedAt := maxOpt s.invalidatedAt s.now
    generation := s.generation + 1 }

/-- Read result of `checkCache.Get` without returning the post-eviction state. -/
def cacheGet {K : Type} [DecidableEq K] (s : CheckCacheState K) (k : K) : Option CacheValue :=
  match assocGet s.entries k with
  | none => none
  | some e =>
      if decide (e.generation ≠ s.generation) || isStaleIteratorEntry e.value s.invalidatedAt then
        none
      else
        some e.value

/-- Read result of `Authorizer.getScopeDecision` at `(s.generation, s.now)`.
    Returns `some (policyVersion, allowed)` on a live hit. -/
def scopeGet {K : Type} [DecidableEq K] (s : CheckCacheState K) (k : K) : Option (Nat × Bool) :=
  match assocGet s.scopeEntries k with
  | none => none
  | some e =>
      if decide (e.generation ≠ s.generation) || decide (¬ (s.now < e.expiresAt)) then
        none
      else
        some (e.policyVersion, e.allowed)

/-- Transitions of the combined `checkCache` and scope-cache model. -/
inductive CacheAction (K : Type) where
  | tick (dt : Nat)
  | startRead (rid : Nat) (key : K) (payload : Bool)
  /-- Atomic policy commit paired with post-commit
      `PolicyManager.InvalidateCache()`. Does not model the window between
      commit and invalidation. -/
  | mutateAndInvalidate
  /-- Policy commit without a following `InvalidateCache()` call. -/
  | mutateWithoutInvalidate
  /-- `checkCache.Set` of an iterator entry with `LastModified = r.readAt`,
      stamped with `Set`-time `s.generation`. Assumes `LastModified` precedes
      the underlying query (true for PostgreSQL's lazy
      `sqlcommon.NewSQLTupleIterator`). -/
  | finishSetIterator (rid : Nat)
  /-- Same as `finishSetIterator`, modeling `Invalidate` racing between the
      `isStaleIteratorEntry` check in `Set` and `c.lru.Set`. -/
  | finishSetIteratorRacy (rid : Nat)
  /-- `checkCache.Set` of a non-iterator entry, stamped with `Set`-time
      `s.generation` (no timestamp guard in `isStaleIteratorEntry`). -/
  | finishSetOther (rid : Nat)
  /-- Hypothetical guarded `Set` of a non-iterator entry using read-time
      `r.readGen` (not implemented in `check_cache.go`). -/
  | finishSetReadGen (rid : Nat)
  /-- `Authorizer.putScopeDecision` using read-time `r.readGen` and `r.readAt`. -/
  | finishPutScope (rid : Nat) (ttl : Nat)
  /-- `checkCache.Get` eviction side effect on a stale entry. -/
  | get (key : K)
  /-- `checkCache.Delete`. -/
  | delete (key : K)
  deriving DecidableEq, Repr

/-- Actions permitted by the guarded cache contract: every policy mutation calls
    `Invalidate`, and every `checkCache.Set` either carries a read-start
    iterator timestamp or is guarded by read-time generation. -/
def CacheAction.isGuarded {K : Type} : CacheAction K → Bool
  | .mutateWithoutInvalidate => false
  | .finishSetOther _ => false
  | _ => true

def cacheStep {K : Type} [DecidableEq K] (s : CheckCacheState K) : CacheAction K → CheckCacheState K
  | .tick dt => { s with now := s.now + dt }
  | .startRead rid key payload =>
      let r : InFlightRead K :=
        { rid := rid, key := key, readGen := s.generation
        , readAt := s.now, policyVersion := s.policyVersion, payload := payload }
      { s with inFlight := r :: dropRead s.inFlight rid }
  | .mutateAndInvalidate =>
      cacheInvalidate { s with policyVersion := s.policyVersion + 1 }
  | .mutateWithoutInvalidate =>
      { s with policyVersion := s.policyVersion + 1 }
  | .finishSetIterator rid =>
      match findRead s.inFlight rid with
      | none => s
      | some r =>
          let v := CacheValue.iterator r.readAt r.policyVersion r.payload
          let entries' :=
            if isStaleIteratorEntry v s.invalidatedAt then s.entries
            else assocPut s.entries r.key { generation := s.generation, value := v }
          { s with entries := entries', inFlight := dropRead s.inFlight rid }
  | .finishSetIteratorRacy rid =>
      match findRead s.inFlight rid with
      | none => s
      | some r =>
          let v := CacheValue.iterator r.readAt r.policyVersion r.payload
          { s with
            entries := assocPut s.entries r.key { generation := s.generation, value := v }
            inFlight := dropRead s.inFlight rid }
  | .finishSetOther rid =>
      match findRead s.inFlight rid with
      | none => s
      | some r =>
          let v := CacheValue.other r.readAt r.policyVersion r.payload
          let entries' :=
            if isStaleIteratorEntry v s.invalidatedAt then s.entries
            else assocPut s.entries r.key { generation := s.generation, value := v }
          { s with entries := entries', inFlight := dropRead s.inFlight rid }
  | .finishSetReadGen rid =>
      match findRead s.inFlight rid with
      | none => s
      | some r =>
          let v := CacheValue.other r.readAt r.policyVersion r.payload
          let entries' :=
            if decide (s.generation = r.readGen) then
              assocPut s.entries r.key { generation := r.readGen, value := v }
            else
              s.entries
          { s with entries := entries', inFlight := dropRead s.inFlight rid }
  | .finishPutScope rid ttl =>
      match findRead s.inFlight rid with
      | none => s
      | some r =>
          let scope' :=
            if decide (s.generation = r.readGen) then
              assocPut s.scopeEntries r.key
                { generation := r.readGen, expiresAt := r.readAt + ttl
                , policyVersion := r.policyVersion, allowed := r.payload }
            else
              s.scopeEntries
          { s with scopeEntries := scope', inFlight := dropRead s.inFlight rid }
  | .get key =>
      match cacheGet s key with
      | some _ => s
      | none => { s with entries := assocDelete s.entries key }
  | .delete key =>
      { s with entries := assocDelete s.entries key }

def runCache {K : Type} [DecidableEq K] (s : CheckCacheState K) (acts : List (CacheAction K)) :
    CheckCacheState K :=
  acts.foldl cacheStep s

/-! ## `atelet` node-scoped interceptor rule (`atelet.go`, `interceptor.go`) -/

/-- Outcome of `ateletauth.Authenticate(ctx, a.spiffeID)`. -/
inductive CertAuthResult (Id : Type) where
  | ok (nodeName : Id)
  | unauthenticated
  | permissionDenied
  deriving DecidableEq, Repr

/-- Decision of the `atelet` branch of `UnaryServerInterceptor` for a
    registered RPC that is not bypassed and not `authorizedInHandler`. -/
inductive AteletDecision where
  | allow
  | notFound
  | unauthenticated
  | permissionDenied
  | invalidArgument
  | locatorError
  | delegateToOpenFGA
  deriving DecidableEq, Repr

def AteletDecision.name : AteletDecision → String
  | .allow => "allow"
  | .notFound => "not_found"
  | .unauthenticated => "unauthenticated"
  | .permissionDenied => "permission_denied"
  | .invalidArgument => "invalid_argument"
  | .locatorError => "locator_error"
  | .delegateToOpenFGA => "delegate_to_openfga"

/-- Inputs to the `atelet` node-scoped check in `atelet.go` and
    `interceptor.go`. `configuredSpiffeID = none` models a nil
    `*AteletAuthorizer`. `caller = none` models a missing or empty principal.
    `actorHost = none` models an actor that is unscheduled or does not exist. -/
structure AteletInput (Id : Type) where
  ruleAteletByNode : Bool
  configuredSpiffeID : Option Id
  caller : Option (Id × AuthKind)
  certAuth : CertAuthResult Id
  validActorRef : Bool
  locatorErr : Bool
  actorHost : Option Id
  deriving DecidableEq, Repr

/-- Mirrors `UnaryServerInterceptor`'s authentication gate,
    `AteletAuthorizer.node`, and `AteletAuthorizer.authorizeOnNode`. -/
def evalAtelet {Id : Type} [DecidableEq Id] (inp : AteletInput Id) : AteletDecision :=
  match inp.caller with
  | none => .unauthenticated
  | some (cid, kind) =>
      if !inp.ruleAteletByNode then
        .delegateToOpenFGA
      else
        match inp.configuredSpiffeID with
        | none => .delegateToOpenFGA
        | some sid =>
            if !(decide (kind = .mtls) && decide (cid = sid)) then
              .delegateToOpenFGA
            else
              match inp.certAuth with
              | .unauthenticated => .unauthenticated
              | .permissionDenied => .permissionDenied
              | .ok nodeName =>
                  if !inp.validActorRef then
                    .invalidArgument
                  else if inp.locatorErr then
                    .locatorError
                  else if decide (inp.actorHost = some nodeName) then
                    .allow
                  else
                    .notFound

end SubstrateFormal.Authz
