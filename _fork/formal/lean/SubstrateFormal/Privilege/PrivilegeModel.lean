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
# Privilege gates, OCI spec shaping, and GPU opt-in model

FORK-ONLY(substrate-rl): pure, executable, zero-dependency Lean 4 model of:

1. Linux capabilities, validation, and resolution
   (`internal/ocispec/privileged.go`, `internal/resources/validate.go`,
   `cmd/atelet/oci.go`).
2. Preview-gate parsing, `ActorTemplate` security-context admission, worker
   `Run`/`Restore` privilege checks, and `ActorGPUs` runtime/pool policy
   (`internal/preview/{preview,request}.go`,
   `cmd/ateapi/internal/apivalidation/{actor_template,actor_template_rl,common}.go`,
   `internal/ocispec/{privileged,microvm_rl}.go`,
   `cmd/atecontroller/internal/controllers/workerpool_gpu.go`,
   `cmd/ateworker-gvisor/gpu.go`).
3. Runtime-neutral OCI spec construction and gVisor, microVM, and Firecracker
   shaping of capabilities, mounts, masked/read-only paths, devices, device
   cgroup rules, sysctls, and cgroupsPath (`internal/ocispec/*.go`,
   `cmd/ateworker-firecracker/spec.go`).
4. GPU worker opt-in scheduling (`cmd/ateapi/internal/scheduling/gpu_rl.go`),
   comparing `GPUMode.current` against `GPUMode.strict` (which closes the
   negative-count and `RestorableRuntimes` gaps tracked in
   `cmd/ateapi/internal/scheduling/rl_bug_repro_test.go`).

Modeling scope and assumptions:
- `guestVolumeSource` models clean, non-empty staged host directories and clean
  relative volume paths, matching validated `ActorDirs` and `VolumeMount.name`
  inputs.
- `parseGoInt64` models 64-bit Go `strconv.Atoi` and `strconv.ParseInt(_, 10, 64)`
  (amd64 and arm64).
- `shapeGVisor` omits CRI/durable-volume annotations and CPU/memory cgroup
  fields; `shapeMicroVM` omits CPU shares and non-device resource limits.
- `allowsTemplate` models the container-count and `SecurityContext` slice of
  `ValidateCreateActorTemplateRequest` (excluding `supplemental_groups`,
  volumes, and unrelated template fields).
-/

namespace SubstrateFormal.Privilege

/-! ## Small string and list helpers -/

def hasPfx (s pfx : String) : Bool :=
  pfx.toList.isPrefixOf s.toList

def cutPfxChars : List Char → List Char → Option (List Char)
  | [], rest => some rest
  | p :: ps, c :: cs => if p == c then cutPfxChars ps cs else none
  | _ :: _, [] => none

def cutPfx (s pfx : String) : Option String :=
  (cutPfxChars pfx.toList s.toList).map String.ofList

def hasNoDups : List String → Bool
  | [] => true
  | x :: xs => !xs.contains x && hasNoDups xs

def insertSorted (x : String) : List String → List String
  | [] => [x]
  | y :: ys =>
      if x == y then y :: ys
      else if decide (x < y) then x :: y :: ys
      else y :: insertSorted x ys

def sortUnique (xs : List String) : List String :=
  xs.foldl (fun acc x => if acc.contains x then acc else insertSorted x acc) []

def lookupKV (xs : List (String × String)) (k : String) : Option String :=
  match xs with
  | [] => none
  | (k', v) :: rest => if k' == k then some v else lookupKV rest k

def hasKey (xs : List (String × String)) (k : String) : Bool :=
  (lookupKV xs k).isSome

def setDefaultKV (xs : List (String × String)) (k v : String) : List (String × String) :=
  if hasKey xs k then xs else xs ++ [(k, v)]

/-! ## Linux capabilities (0..40) -/

inductive Capability where
  | chown
  | dacOverride
  | dacReadSearch
  | fowner
  | fsetid
  | kill
  | setgid
  | setuid
  | setpcap
  | linuxImmutable
  | netBindService
  | netBroadcast
  | netAdmin
  | netRaw
  | ipcLock
  | ipcOwner
  | sysModule
  | sysRawio
  | sysChroot
  | sysPtrace
  | sysPacct
  | sysAdmin
  | sysBoot
  | sysNice
  | sysResource
  | sysTime
  | sysTtyConfig
  | mknod
  | lease
  | auditWrite
  | auditControl
  | setfcap
  | macOverride
  | macAdmin
  | syslog
  | wakeAlarm
  | blockSuspend
  | auditRead
  | perfmon
  | bpf
  | checkpointRestore
  deriving DecidableEq, Repr

def Capability.bit : Capability → Nat
  | .chown => 0
  | .dacOverride => 1
  | .dacReadSearch => 2
  | .fowner => 3
  | .fsetid => 4
  | .kill => 5
  | .setgid => 6
  | .setuid => 7
  | .setpcap => 8
  | .linuxImmutable => 9
  | .netBindService => 10
  | .netBroadcast => 11
  | .netAdmin => 12
  | .netRaw => 13
  | .ipcLock => 14
  | .ipcOwner => 15
  | .sysModule => 16
  | .sysRawio => 17
  | .sysChroot => 18
  | .sysPtrace => 19
  | .sysPacct => 20
  | .sysAdmin => 21
  | .sysBoot => 22
  | .sysNice => 23
  | .sysResource => 24
  | .sysTime => 25
  | .sysTtyConfig => 26
  | .mknod => 27
  | .lease => 28
  | .auditWrite => 29
  | .auditControl => 30
  | .setfcap => 31
  | .macOverride => 32
  | .macAdmin => 33
  | .syslog => 34
  | .wakeAlarm => 35
  | .blockSuspend => 36
  | .auditRead => 37
  | .perfmon => 38
  | .bpf => 39
  | .checkpointRestore => 40

def Capability.shortName : Capability → String
  | .chown => "CHOWN"
  | .dacOverride => "DAC_OVERRIDE"
  | .dacReadSearch => "DAC_READ_SEARCH"
  | .fowner => "FOWNER"
  | .fsetid => "FSETID"
  | .kill => "KILL"
  | .setgid => "SETGID"
  | .setuid => "SETUID"
  | .setpcap => "SETPCAP"
  | .linuxImmutable => "LINUX_IMMUTABLE"
  | .netBindService => "NET_BIND_SERVICE"
  | .netBroadcast => "NET_BROADCAST"
  | .netAdmin => "NET_ADMIN"
  | .netRaw => "NET_RAW"
  | .ipcLock => "IPC_LOCK"
  | .ipcOwner => "IPC_OWNER"
  | .sysModule => "SYS_MODULE"
  | .sysRawio => "SYS_RAWIO"
  | .sysChroot => "SYS_CHROOT"
  | .sysPtrace => "SYS_PTRACE"
  | .sysPacct => "SYS_PACCT"
  | .sysAdmin => "SYS_ADMIN"
  | .sysBoot => "SYS_BOOT"
  | .sysNice => "SYS_NICE"
  | .sysResource => "SYS_RESOURCE"
  | .sysTime => "SYS_TIME"
  | .sysTtyConfig => "SYS_TTY_CONFIG"
  | .mknod => "MKNOD"
  | .lease => "LEASE"
  | .auditWrite => "AUDIT_WRITE"
  | .auditControl => "AUDIT_CONTROL"
  | .setfcap => "SETFCAP"
  | .macOverride => "MAC_OVERRIDE"
  | .macAdmin => "MAC_ADMIN"
  | .syslog => "SYSLOG"
  | .wakeAlarm => "WAKE_ALARM"
  | .blockSuspend => "BLOCK_SUSPEND"
  | .auditRead => "AUDIT_READ"
  | .perfmon => "PERFMON"
  | .bpf => "BPF"
  | .checkpointRestore => "CHECKPOINT_RESTORE"

def Capability.ofShortName? : String → Option Capability
  | "CHOWN" => some .chown
  | "DAC_OVERRIDE" => some .dacOverride
  | "DAC_READ_SEARCH" => some .dacReadSearch
  | "FOWNER" => some .fowner
  | "FSETID" => some .fsetid
  | "KILL" => some .kill
  | "SETGID" => some .setgid
  | "SETUID" => some .setuid
  | "SETPCAP" => some .setpcap
  | "LINUX_IMMUTABLE" => some .linuxImmutable
  | "NET_BIND_SERVICE" => some .netBindService
  | "NET_BROADCAST" => some .netBroadcast
  | "NET_ADMIN" => some .netAdmin
  | "NET_RAW" => some .netRaw
  | "IPC_LOCK" => some .ipcLock
  | "IPC_OWNER" => some .ipcOwner
  | "SYS_MODULE" => some .sysModule
  | "SYS_RAWIO" => some .sysRawio
  | "SYS_CHROOT" => some .sysChroot
  | "SYS_PTRACE" => some .sysPtrace
  | "SYS_PACCT" => some .sysPacct
  | "SYS_ADMIN" => some .sysAdmin
  | "SYS_BOOT" => some .sysBoot
  | "SYS_NICE" => some .sysNice
  | "SYS_RESOURCE" => some .sysResource
  | "SYS_TIME" => some .sysTime
  | "SYS_TTY_CONFIG" => some .sysTtyConfig
  | "MKNOD" => some .mknod
  | "LEASE" => some .lease
  | "AUDIT_WRITE" => some .auditWrite
  | "AUDIT_CONTROL" => some .auditControl
  | "SETFCAP" => some .setfcap
  | "MAC_OVERRIDE" => some .macOverride
  | "MAC_ADMIN" => some .macAdmin
  | "SYSLOG" => some .syslog
  | "WAKE_ALARM" => some .wakeAlarm
  | "BLOCK_SUSPEND" => some .blockSuspend
  | "AUDIT_READ" => some .auditRead
  | "PERFMON" => some .perfmon
  | "BPF" => some .bpf
  | "CHECKPOINT_RESTORE" => some .checkpointRestore
  | _ => none

def Capability.ociName (c : Capability) : String :=
  "CAP_" ++ c.shortName

def allCaps : List Capability :=
  [ .chown, .dacOverride, .dacReadSearch, .fowner
  , .fsetid, .kill, .setgid, .setuid, .setpcap
  , .linuxImmutable, .netBindService, .netBroadcast
  , .netAdmin, .netRaw, .ipcLock, .ipcOwner
  , .sysModule, .sysRawio, .sysChroot, .sysPtrace
  , .sysPacct, .sysAdmin, .sysBoot, .sysNice
  , .sysResource, .sysTime, .sysTtyConfig, .mknod
  , .lease, .auditWrite, .auditControl, .setfcap
  , .macOverride, .macAdmin, .syslog, .wakeAlarm
  , .blockSuspend, .auditRead, .perfmon, .bpf
  , .checkpointRestore ]

def allCapShortNames : List String :=
  allCaps.map Capability.shortName

def allCapabilities : List String :=
  allCaps.map Capability.ociName

def defaultCaps : List Capability :=
  [ .auditWrite, .kill, .netBindService ]

def defaultCapNames : List String :=
  defaultCaps.map Capability.shortName

def allowedAddCaps : List Capability :=
  [ .auditWrite, .chown, .dacOverride, .fowner, .fsetid, .kill
  , .netBindService, .setfcap, .setgid, .setpcap, .setuid, .sysChroot ]

def allowedAddCapNames : List String :=
  allowedAddCaps.map Capability.shortName

def allowedAddOciNames : List String :=
  allowedAddCaps.map Capability.ociName

def validCapName (c : String) : Bool :=
  decide (c.utf8ByteSize ≤ 63) && !hasPfx c "CAP_"

def validAddCap (c : String) : Bool :=
  c != "ALL" && validCapName c && allowedAddCapNames.contains c

def validDropCap (c : String) : Bool :=
  c == "ALL" || (validCapName c && allCapShortNames.contains c)

structure CapAdjust where
  add : List String
  drop : List String
  deriving DecidableEq, Repr

def maxCapItems : Nat := 64

def validCapabilities (adj : CapAdjust) : Bool :=
  decide (adj.add.length ≤ maxCapItems)
    && decide (adj.drop.length ≤ maxCapItems)
    && hasNoDups adj.add
    && hasNoDups adj.drop
    && adj.add.all validAddCap
    && adj.drop.all validDropCap

/-- Mirrors `cmd/atelet/oci.go` `resolveCapabilities`: drop runs before add,
    `"ALL"` in drop clears the default set, and output is sorted, unique, and
    `CAP_`-prefixed. -/
def resolveCapabilities (adj : Option CapAdjust) : List String :=
  match adj with
  | none => (sortUnique defaultCapNames).map (fun c => "CAP_" ++ c)
  | some a =>
      let base :=
        if a.drop.contains "ALL" then []
        else defaultCapNames.filter (fun c => !a.drop.contains c)
      (sortUnique (base ++ a.add)).map (fun c => "CAP_" ++ c)

/-! ## Preview gates -/

inductive Gate where
  | actorGPUs
  | actorIPv6
  | egressClientCertificates
  | ephemeralStorageLimit
  | externalVolumes
  | goldenEgressPolicy
  | imageProviderPlugin
  | ingressCache
  | perTemplateSnapshotLocation
  | privilegedContainers
  | unmaskedProcMount
  deriving DecidableEq, Repr

def Gate.name : Gate → String
  | .actorGPUs => "ActorGPUs"
  | .actorIPv6 => "ActorIPv6"
  | .egressClientCertificates => "EgressClientCertificates"
  | .ephemeralStorageLimit => "EphemeralStorageLimit"
  | .externalVolumes => "ExternalVolumes"
  | .goldenEgressPolicy => "GoldenEgressPolicy"
  | .imageProviderPlugin => "ImageProviderPlugin"
  | .ingressCache => "IngressCache"
  | .perTemplateSnapshotLocation => "PerTemplateSnapshotLocation"
  | .privilegedContainers => "PrivilegedContainers"
  | .unmaskedProcMount => "UnmaskedProcMount"

def Gate.ofName? : String → Option Gate
  | "ActorGPUs" => some .actorGPUs
  | "ActorIPv6" => some .actorIPv6
  | "EgressClientCertificates" => some .egressClientCertificates
  | "EphemeralStorageLimit" => some .ephemeralStorageLimit
  | "ExternalVolumes" => some .externalVolumes
  | "GoldenEgressPolicy" => some .goldenEgressPolicy
  | "ImageProviderPlugin" => some .imageProviderPlugin
  | "IngressCache" => some .ingressCache
  | "PerTemplateSnapshotLocation" => some .perTemplateSnapshotLocation
  | "PrivilegedContainers" => some .privilegedContainers
  | "UnmaskedProcMount" => some .unmaskedProcMount
  | _ => none

def Gate.clientOptIn : Gate → Bool
  | .actorGPUs => false
  | .actorIPv6 => false
  | .egressClientCertificates => true
  | .ephemeralStorageLimit => true
  | .externalVolumes => true
  | .goldenEgressPolicy => true
  | .imageProviderPlugin => false
  | .ingressCache => false
  | .perTemplateSnapshotLocation => true
  | .privilegedContainers => true
  | .unmaskedProcMount => true

/-- All declared preview gates, sorted alphabetically by name. -/
def allGates : List Gate :=
  [ .actorGPUs
  , .actorIPv6
  , .egressClientCertificates
  , .ephemeralStorageLimit
  , .externalVolumes
  , .goldenEgressPolicy
  , .imageProviderPlugin
  , .ingressCache
  , .perTemplateSnapshotLocation
  , .privilegedContainers
  , .unmaskedProcMount ]

def allGateNames : List String :=
  allGates.map Gate.name

def gateAllToken : String := "ALL"

def isValidGateToken (v : String) : Bool :=
  v == gateAllToken || (Gate.ofName? v).isSome

/-- Mirrors `preview.New` / `newGateMap`: returns the sorted list of enabled
    gates, or an error naming the first unknown token. -/
def parseGates (values : List String) : Except String (List Gate) :=
  match values.find? (fun v => !isValidGateToken v) with
  | some bad => .error s!"unknown preview gate {bad}"
  | none =>
      let enableAll := values.contains gateAllToken
      .ok (allGates.filter (fun g => enableAll || values.contains g.name))

def gateIsEnabled (enabled : List Gate) (name : String) : Bool :=
  enabled.any (fun g => g.name == name)

def gateIsEnabledFor (enabled : List Gate) (clientOptedOut : Bool) (name : String) : Bool :=
  gateIsEnabled enabled name && !clientOptedOut

/-- The three preview gates governing privilege, `/proc` unmasking, and GPUs. -/
structure GateSet where
  privilegedContainers : Bool
  unmaskedProcMount : Bool
  actorGPUs : Bool
  deriving DecidableEq, Repr

def GateSet.empty : GateSet := ⟨false, false, false⟩
def GateSet.all : GateSet := ⟨true, true, true⟩

def GateSet.ofEnabled (enabled : List Gate) : GateSet :=
  { privilegedContainers := enabled.contains .privilegedContainers
  , unmaskedProcMount := enabled.contains .unmaskedProcMount
  , actorGPUs := enabled.contains .actorGPUs }

def GateSet.subset (g1 g2 : GateSet) : Prop :=
  (g1.privilegedContainers = true → g2.privilegedContainers = true)
    ∧ (g1.unmaskedProcMount = true → g2.unmaskedProcMount = true)
    ∧ (g1.actorGPUs = true → g2.actorGPUs = true)

/-- Effective request-scoped gates used by `apivalidation.optionsFor`.
    `actorGPUs` is not a client-opt-in gate and is preserved for server-side
    checks. -/
def GateSet.effective (g : GateSet) (clientOptedOut : Bool) : GateSet :=
  { privilegedContainers := g.privilegedContainers && !clientOptedOut
  , unmaskedProcMount := g.unmaskedProcMount && !clientOptedOut
  , actorGPUs := g.actorGPUs }

/-! ## Admission and worker privilege gates -/

inductive ProcMountType where
  | unspecified
  | defaultMount
  | unmasked
  deriving DecidableEq, Repr

def ProcMountType.code : ProcMountType → Int
  | .unspecified => 0
  | .defaultMount => 1
  | .unmasked => 2

def procMountUnspecified : Int := 0
def procMountDefault : Int := 1
def procMountUnmasked : Int := 2

inductive RuntimeClass where
  | gvisor
  | microvm
  | firecracker
  deriving DecidableEq, Repr

def RuntimeClass.name : RuntimeClass → String
  | .gvisor => "gvisor"
  | .microvm => "microvm"
  | .firecracker => "firecracker"

inductive LifecycleOp where
  | run
  | restore
  deriving DecidableEq, Repr

def LifecycleOp.name : LifecycleOp → String
  | .run => "run"
  | .restore => "restore"

inductive CheckResult where
  | ok
  | invalidArgument
  | failedPrecondition
  deriving DecidableEq, Repr

def CheckResult.name : CheckResult → String
  | .ok => "ok"
  | .invalidArgument => "invalid_argument"
  | .failedPrecondition => "failed_precondition"

structure ContainerSecurity where
  privileged : Bool := false
  procMount : Int := 0
  capabilities : Option CapAdjust := none
  runAsUser : Option Int := none
  runAsGroup : Option Int := none
  deriving DecidableEq, Repr

def maxContainers : Nat := 10
def maxInt32 : Int := 2147483647
def minInt32 : Int := -2147483648

def validRunAs (u g : Option Int) : Bool :=
  match u, g with
  | none, none => true
  | some uid, some gid =>
      decide (0 ≤ uid) && decide (uid ≤ maxInt32)
        && decide (0 ≤ gid) && decide (gid ≤ maxInt32)
  | _, _ => false

def validProcMountField (unmaskedGate : Bool) (pm : Int) : Bool :=
  if unmaskedGate then decide (0 ≤ pm) && decide (pm ≤ 2)
  else pm == procMountUnspecified

def validContainerSecurity (eff : GateSet) (count : Nat) (c : ContainerSecurity) : Bool :=
  let privGateOk := !c.privileged || eff.privilegedContainers
  let privAloneOk := !c.privileged || decide (count ≤ 1)
  let privNoCapsOk := !c.privileged || c.capabilities.isNone
  let pmFieldOk := validProcMountField eff.unmaskedProcMount c.procMount
  let pmAloneOk := !(c.procMount == procMountUnmasked) || decide (count ≤ 1)
  let capsOk :=
    match c.capabilities with
    | none => true
    | some adj => validCapabilities adj
  let runAsOk := validRunAs c.runAsUser c.runAsGroup
  privGateOk && privAloneOk && privNoCapsOk && pmFieldOk && pmAloneOk && capsOk && runAsOk

/-- Mirrors the container-count and `SecurityContext` rules of
    `apivalidation.ValidateCreateActorTemplateRequest`. -/
def allowsTemplate (g : GateSet) (clientOptedOut : Bool) (containers : List ContainerSecurity) : Bool :=
  let eff := g.effective clientOptedOut
  let n := containers.length
  decide (1 ≤ n) && decide (n ≤ maxContainers)
    && containers.all (validContainerSecurity eff n)

structure WorkerContainer where
  privileged : Bool := false
  unmaskedProcMount : Bool := false
  deriving DecidableEq, Repr

def ContainerSecurity.toWorker (c : ContainerSecurity) : WorkerContainer :=
  { privileged := c.privileged
  , unmaskedProcMount := c.procMount == procMountUnmasked }

/-- Mirrors `ocispec.CheckPrivileged`. -/
def checkPrivileged (containers : List WorkerContainer) : CheckResult :=
  if containers.length < 2 then .ok
  else if containers.any (fun c => c.privileged) then .invalidArgument
  else .ok

/-- Mirrors `ocispec.RejectPrivileged`. -/
def rejectPrivileged (containers : List WorkerContainer) : CheckResult :=
  if containers.any (fun c => c.privileged) then .failedPrecondition
  else .ok

/-- Mirrors `ocispec.CheckRootlessEngine`. -/
def checkRootlessEngine (containers : List WorkerContainer) : CheckResult :=
  if containers.length < 2 then .ok
  else if containers.any (fun c => c.unmaskedProcMount) then .invalidArgument
  else .ok

/-- Mirrors the worker-side privilege checks on `RunWorkload` and
    `RestoreWorkload` across gVisor, microVM, and Firecracker. -/
def workerCheck (rt : RuntimeClass) (_op : LifecycleOp) (containers : List WorkerContainer) : CheckResult :=
  match rt with
  | .gvisor => rejectPrivileged containers
  | .microvm | .firecracker =>
      match checkPrivileged containers with
      | .ok => checkRootlessEngine containers
      | err => err

def workerAllows (rt : RuntimeClass) (op : LifecycleOp) (containers : List WorkerContainer) : Bool :=
  workerCheck rt op containers == .ok

def endToEndAllows
    (g : GateSet) (clientOptedOut : Bool) (rt : RuntimeClass) (op : LifecycleOp)
    (containers : List ContainerSecurity) : Bool :=
  allowsTemplate g clientOptedOut containers
    && workerAllows rt op (containers.map ContainerSecurity.toWorker)

/-! ## `ActorGPUs` controller and worker policy -/

/-- Mirrors `applyGPUWorkerSettings` in
    `cmd/atecontroller/internal/controllers/workerpool_gpu.go`. -/
def gpuPoolForwardsDriverRoot
    (g : GateSet) (driverRoot : String) (sandboxClass : String) (gpuLimit : Int) : Bool :=
  !driverRoot.isEmpty
    && g.actorGPUs
    && (sandboxClass == "gvisor" || sandboxClass == "")
    && decide (gpuLimit > 0)

/-- Mirrors `newGPUSupport` enablement in `cmd/ateworker-gvisor/gpu.go`,
    assuming a valid driver root (the `ATE_NVIDIA_DRIVER_ROOT` validation error
    path is not modeled). -/
def gpuSupportEnabled (g : GateSet) (deviceCount : Nat) : Bool :=
  g.actorGPUs && decide (deviceCount > 0)

def gpuWorkerActorLimit : Int := 1

/-- Mirrors `(*gpuSupport).actorLimit` in `cmd/ateworker-gvisor/gpu.go`. -/
def gpuActorLimit (enabled : Bool) (configured : Int) : Int :=
  if !enabled || decide (configured ≤ gpuWorkerActorLimit) then configured
  else gpuWorkerActorLimit

/-- Mirrors `nvproxyCommand` in `cmd/ateworker-gvisor/runsc.go`. -/
def nvproxyCommand (cmd : String) : Bool :=
  cmd == "create" || cmd == "restore"

/-! ## OCI spec construction and shaping -/

inductive Arch where
  | amd64
  | other
  deriving DecidableEq, Repr

def Arch.name : Arch → String
  | .amd64 => "amd64"
  | .other => "other"

structure Mount where
  destination : String
  mtype : String
  source : String
  options : List String
  deriving DecidableEq, Repr

structure Device where
  path : String
  dtype : String
  major : Int
  minor : Int
  fileMode : Option Nat
  deriving DecidableEq, Repr

structure DeviceCgroup where
  allow : Bool
  dtype : String
  major : Option Int
  minor : Option Int
  access : String
  deriving DecidableEq, Repr

structure LinuxCaps where
  bounding : List String
  effective : List String
  permitted : List String
  inheritable : List String
  ambient : List String
  deriving DecidableEq, Repr

structure ProcessSpec where
  caps : Option LinuxCaps
  deriving DecidableEq, Repr

structure OciSpec where
  process : Option ProcessSpec
  mounts : List Mount
  maskedPaths : List String
  readonlyPaths : List String
  devices : List Device
  deviceCgroups : List DeviceCgroup
  sysctls : List (String × String)
  cgroupsPath : String
  deriving DecidableEq, Repr

def OciSpec.inheritableCaps (s : OciSpec) : List String :=
  match s.process with
  | some ⟨some c⟩ => c.inheritable
  | _ => []

def OciSpec.ambientCaps (s : OciSpec) : List String :=
  match s.process with
  | some ⟨some c⟩ => c.ambient
  | _ => []

def OciSpec.capsEmptyInhAmb (s : OciSpec) : Prop :=
  s.inheritableCaps = [] ∧ s.ambientCaps = []

def guestSharedDir : String := "/run/kata-containers/shared/containers"
def shareDurable : String := "durable"
def shareCSI : String := "csi"
def shareSystemInfo : String := "system-info"
def shareVolumes : String := "volumes"
def sandboxID : String := "_sandbox"

def guestContainerID (name : String) : String := "c_" ++ name
def gvisorCgroupLeaf (actorUID containerName : String) : String :=
  actorUID ++ "-" ++ containerName

def systemMounts : List Mount :=
  [ ⟨"/proc", "proc", "proc", ["nosuid", "noexec", "nodev"]⟩
  , ⟨"/dev", "tmpfs", "tmpfs", ["nosuid", "strictatime", "mode=755", "size=65536k"]⟩
  , ⟨"/dev/pts", "devpts", "devpts", ["nosuid", "noexec", "newinstance", "ptmxmode=0666", "mode=0620", "gid=5"]⟩
  , ⟨"/dev/mqueue", "mqueue", "mqueue", ["nosuid", "noexec", "nodev"]⟩
  , ⟨"/dev/shm", "tmpfs", "shm", ["nosuid", "noexec", "nodev", "mode=1777", "size=65536k"]⟩
  , ⟨"/sys", "sysfs", "sysfs", ["nosuid", "noexec", "nodev", "ro"]⟩
  , ⟨"/tmp", "tmpfs", "tmpfs", ["nosuid", "nodev", "mode=1777"]⟩ ]

structure ActorDirs where
  ociBundleDir : String
  durableDir : String
  systemInfoDir : String
  externalDir : String
  deriving DecidableEq, Repr

structure VolumeMount where
  name : String
  mountPath : String
  deriving DecidableEq, Repr

structure BuildInput where
  actorDirs : ActorDirs
  containerName : String
  caps : List String
  durableMounts : List VolumeMount := []
  externalMounts : List VolumeMount := []
  systemInfoMounts : List VolumeMount := []
  imageMounts : List VolumeMount := []
  deriving DecidableEq, Repr

def replaceOrAppendMount (m : Mount) : List Mount → List Mount
  | [] => [m]
  | x :: xs =>
      if x.destination == m.destination then m :: xs
      else x :: replaceOrAppendMount m xs

def bindVolumes (base mode : String) (ms : List Mount) (vols : List VolumeMount) : List Mount :=
  vols.foldl
    (fun acc v =>
      replaceOrAppendMount
        ⟨v.mountPath, "bind", base ++ "/" ++ v.name, ["bind", mode, "nodev"]⟩
        acc)
    ms

def imageVolumesHostDir (dirs : ActorDirs) (containerName : String) : String :=
  dirs.ociBundleDir ++ "/" ++ containerName ++ "/volumes"

/-- Mirrors `ocispec.Build` on the modeled fields. -/
def buildSpec (inp : BuildInput) : OciSpec :=
  let m1 := bindVolumes inp.actorDirs.durableDir "rw" systemMounts inp.durableMounts
  let m2 := bindVolumes inp.actorDirs.externalDir "rw" m1 inp.externalMounts
  let m3 := bindVolumes inp.actorDirs.systemInfoDir "ro" m2 inp.systemInfoMounts
  let m4 := bindVolumes (imageVolumesHostDir inp.actorDirs inp.containerName) "ro" m3 inp.imageMounts
  { process := some ⟨some
      { bounding := inp.caps
      , effective := inp.caps
      , permitted := inp.caps
      , inheritable := []
      , ambient := [] }⟩
  , mounts := m4
  , maskedPaths := []
  , readonlyPaths := []
  , devices := []
  , deviceCgroups := []
  , sysctls := []
  , cgroupsPath := "" }

/-- Mirrors `ocispec.BuildSandbox` on the modeled fields. -/
def buildSandbox : OciSpec :=
  { process := none
  , mounts := []
  , maskedPaths := []
  , readonlyPaths := []
  , devices := []
  , deviceCgroups := []
  , sysctls := []
  , cgroupsPath := "" }

structure GVisorOptions where
  actorUID : String
  containerName : String
  memoryBytes : Int
  deriving DecidableEq, Repr

def isDroppedGVisorMount (m : Mount) : Bool :=
  m.destination == "/dev" || m.destination == "/dev/pts" || m.mtype == "mqueue"

def stripStrictatime (m : Mount) : Mount :=
  { m with options := m.options.filter (fun opt => opt != "strictatime") }

def tmpCapBytes (mem : Int) : Int :=
  let half := mem / 2
  if half < 1 then 1 else half

def tmpSizeOpt (mem : Int) : String :=
  "size=" ++ toString (tmpCapBytes mem)

def capFirstTmpMount (mem : Int) : List Mount → List Mount
  | [] => []
  | m :: ms =>
      if m.destination == "/tmp" && m.mtype == "tmpfs" then
        let opts := m.options.filter (fun opt => !hasPfx opt "size=")
        { m with options := opts ++ [tmpSizeOpt mem] } :: ms
      else
        m :: capFirstTmpMount mem ms

/-- Mirrors `ocispec.ShapeGVisor` on the modeled fields. -/
def shapeGVisor (spec : OciSpec) (o : GVisorOptions) : OciSpec :=
  let kept := (spec.mounts.filter (fun m => !isDroppedGVisorMount m)).map stripStrictatime
  let mounts := if o.memoryBytes > 0 then capFirstTmpMount o.memoryBytes kept else kept
  let cg :=
    if spec.cgroupsPath == "" then "/" ++ gvisorCgroupLeaf o.actorUID o.containerName
    else spec.cgroupsPath
  { spec with mounts := mounts, cgroupsPath := cg }

def guestMaskedDirPaths : Arch → List String
  | .amd64 => ["/sys/firmware", "/proc/acpi"]
  | .other => ["/sys/firmware"]

def maskedDirMount (dir : String) : Mount :=
  ⟨dir, "tmpfs", "tmpfs", ["ro", "nr_blocks=1", "nr_inodes=1"]⟩

def guestMaskedFilePaths : List String :=
  [ "/proc/interrupts"
  , "/proc/kcore"
  , "/proc/keys"
  , "/proc/latency_stats"
  , "/proc/timer_list"
  , "/proc/timer_stats"
  , "/proc/sched_debug" ]

def guestReadonlyPaths : List String :=
  [ "/proc/bus"
  , "/proc/fs"
  , "/proc/irq"
  , "/proc/sys"
  , "/proc/sysrq-trigger" ]

def tunDevice : Device := ⟨"/dev/net/tun", "c", 10, 200, some 438⟩
def fuseDevice : Device := ⟨"/dev/fuse", "c", 10, 229, some 438⟩

def tunCgroupRule : DeviceCgroup := ⟨true, "c", some 10, some 200, "rwm"⟩
def denyAllCgroupRule : DeviceCgroup := ⟨false, "", none, none, "rwm"⟩
def allowAllCgroupRule : DeviceCgroup := ⟨true, "", none, none, "rwm"⟩

def guestDefaultDeviceCgroups : List DeviceCgroup :=
  [ denyAllCgroupRule
  , ⟨true, "c", some 1, some 3, "rwm"⟩
  , ⟨true, "c", some 1, some 8, "rwm"⟩
  , ⟨true, "c", some 1, some 7, "rwm"⟩
  , ⟨true, "c", some 5, some 0, "rwm"⟩
  , ⟨true, "c", some 1, some 5, "rwm"⟩
  , ⟨true, "c", some 1, some 9, "rwm"⟩
  , ⟨true, "c", some 5, some 1, "rwm"⟩
  , ⟨true, "c", some 136, none, "rwm"⟩
  , ⟨true, "c", some 5, some 2, "rwm"⟩
  , tunCgroupRule ]

def cgroup2RoMount : Mount :=
  ⟨"/sys/fs/cgroup", "cgroup2", "cgroup2", ["nosuid", "noexec", "nodev", "ro"]⟩

def cgroup2RwMount : Mount :=
  ⟨"/sys/fs/cgroup", "cgroup2", "cgroup2", ["nosuid", "noexec", "nodev", "rw"]⟩

def privilegedCaps : LinuxCaps :=
  { bounding := allCapabilities
  , effective := allCapabilities
  , permitted := allCapabilities
  , inheritable := []
  , ambient := [] }

structure MicroVMOptions where
  actorDirs : ActorDirs
  containerName : String
  privileged : Bool
  unmaskedProcMount : Bool
  deriving DecidableEq, Repr

def isCleanRel (rel : String) : Bool :=
  !rel.isEmpty && (rel.splitOn "/").all (fun seg => !seg.isEmpty && seg != "." && seg != "..")

def stagedPairs (dirs : ActorDirs) (containerName : String) : List (String × String) :=
  [ (dirs.durableDir, guestSharedDir ++ "/" ++ shareDurable)
  , (dirs.externalDir, guestSharedDir ++ "/" ++ shareCSI)
  , (dirs.systemInfoDir, guestSharedDir ++ "/" ++ shareSystemInfo)
  , (imageVolumesHostDir dirs containerName,
     guestSharedDir ++ "/" ++ guestContainerID containerName ++ "/" ++ shareVolumes) ]

def matchStaged (hostPath : String) : List (String × String) → Option String
  | [] => none
  | (host, guest) :: rest =>
      if !host.isEmpty then
        match cutPfx hostPath (host ++ "/") with
        | some rel => if isCleanRel rel then some (guest ++ "/" ++ rel) else none
        | none => matchStaged hostPath rest
      else
        matchStaged hostPath rest

/-- Mirrors `ocispec.guestVolumeSource` on clean, non-empty staged host
    directories and clean relative volume paths, matching validated `ActorDirs`
    and `VolumeMount.name` inputs. -/
def guestVolumeSource (hostPath : String) (dirs : ActorDirs) (containerName : String) : Option String :=
  matchStaged hostPath (stagedPairs dirs containerName)

def rewriteBindOpt (opt : String) : String :=
  if opt == "bind" then "rbind" else opt

def repointBindMounts (dirs : ActorDirs) (containerName : String) : List Mount → Except String (List Mount)
  | [] => .ok []
  | m :: ms =>
      if m.mtype == "bind" then
        match guestVolumeSource m.source dirs containerName with
        | none => .error s!"mount {m.destination}: host path {m.source} is not staged into the guest share"
        | some src =>
            match repointBindMounts dirs containerName ms with
            | .error e => .error e
            | .ok rest => .ok ({ m with source := src, options := m.options.map rewriteBindOpt } :: rest)
      else
        match repointBindMounts dirs containerName ms with
        | .error e => .error e
        | .ok rest => .ok (m :: rest)

/-- Mirrors `ocispec.shapeRootlessEngine`. -/
def shapeRootlessEngine (arch : Arch) (spec : OciSpec) (o : MicroVMOptions) : OciSpec :=
  if o.privileged then spec
  else
    let withTun := { spec with devices := spec.devices ++ [tunDevice] }
    if !o.unmaskedProcMount then withTun
    else
      let masked := guestMaskedDirPaths arch
      let kept := withTun.mounts.filter (fun m => !(m.mtype == "tmpfs" && masked.contains m.destination))
      { withTun with
          maskedPaths := []
        , readonlyPaths := []
        , mounts := kept ++ [cgroup2RoMount] }

def mergeKataDeviceCgroups (existing : List DeviceCgroup) : List DeviceCgroup :=
  if existing.isEmpty then guestDefaultDeviceCgroups else existing

def stripSysRo (m : Mount) : Mount :=
  if m.destination == "/sys" then
    { m with options := m.options.filter (fun opt => opt != "ro") }
  else m

/-- Mirrors `ocispec.shapePrivileged`. -/
def shapePrivileged (spec : OciSpec) : OciSpec :=
  { spec with
      process := spec.process.map (fun _ => ⟨some privilegedCaps⟩)
    , maskedPaths := []
    , readonlyPaths := []
    , mounts := (spec.mounts.map stripSysRo) ++ [cgroup2RwMount]
    , devices := spec.devices ++ [tunDevice, fuseDevice]
    , deviceCgroups := [allowAllCgroupRule] }

def applyMicroVMSysctls (xs : List (String × String)) : List (String × String) :=
  setDefaultKV
    (setDefaultKV xs "net.ipv4.ip_unprivileged_port_start" "0")
    "net.ipv4.ping_group_range" "0 2147483647"

/-- Total post-repoint body of `ocispec.ShapeMicroVM`. -/
def shapeMicroVMCore (arch : Arch) (spec : OciSpec) (o : MicroVMOptions) : OciSpec :=
  let withDirs :=
    if o.privileged then spec.mounts
    else spec.mounts ++ (guestMaskedDirPaths arch).map maskedDirMount
  let s1 : OciSpec :=
    { spec with
        mounts := withDirs
      , sysctls := applyMicroVMSysctls spec.sysctls
      , maskedPaths := guestMaskedFilePaths
      , readonlyPaths := guestReadonlyPaths }
  let s2 := shapeRootlessEngine arch s1 o
  let s3 := { s2 with deviceCgroups := mergeKataDeviceCgroups s2.deviceCgroups }
  if o.privileged then shapePrivileged s3 else s3

/-- Mirrors `ocispec.ShapeMicroVM` on the modeled fields. -/
def shapeMicroVM (arch : Arch) (spec : OciSpec) (o : MicroVMOptions) : Except String OciSpec :=
  match repointBindMounts o.actorDirs o.containerName spec.mounts with
  | .error e => .error e
  | .ok ms => .ok (shapeMicroVMCore arch { spec with mounts := ms } o)

/-- Mirrors `stripMissingFirecrackerMasks` in `cmd/ateworker-firecracker/spec.go`. -/
def stripMissingFirecrackerMasks (spec : OciSpec) : OciSpec :=
  { spec with
      mounts := spec.mounts.filter (fun m => m.destination != "/proc/acpi")
    , maskedPaths := spec.maskedPaths.filter (fun p => p != "/proc/acpi") }

/-- Mirrors Firecracker's `ShapeMicroVM` followed by `stripMissingFirecrackerMasks`. -/
def shapeFirecracker (arch : Arch) (spec : OciSpec) (o : MicroVMOptions) : Except String OciSpec :=
  (shapeMicroVM arch spec o).map stripMissingFirecrackerMasks

/-! ## GPU worker opt-in -/

def nvidiaGPULabelKey : String := "rl.ate.dev/nvidia-gpu"
def attrNvidiaGPUCount : String := "nvidia_gpu_count"

def maxInt64Nat : Nat := 9223372036854775807
def minInt64Mag : Nat := 9223372036854775808
def maxInt64 : Int := 9223372036854775807
def minInt64 : Int := -9223372036854775808

def asciiDigit? (c : Char) : Option Nat :=
  match c with
  | '0' => some 0
  | '1' => some 1
  | '2' => some 2
  | '3' => some 3
  | '4' => some 4
  | '5' => some 5
  | '6' => some 6
  | '7' => some 7
  | '8' => some 8
  | '9' => some 9
  | _ => none

def parseDigitsBounded (limit : Nat) : List Char → Nat → Option Nat
  | [], acc => some acc
  | c :: cs, acc =>
      match asciiDigit? c with
      | none => none
      | some d =>
          let next := acc * 10 + d
          if next > limit then none
          else parseDigitsBounded limit cs next

/-- Mirrors 64-bit Go `strconv.Atoi` and `strconv.ParseInt(s, 10, 64)`. -/
def parseGoInt64 (s : String) : Option Int :=
  match s.toList with
  | '-' :: d :: rest =>
      (parseDigitsBounded minInt64Mag (d :: rest) 0).map (fun n => -(Int.ofNat n))
  | '+' :: d :: rest =>
      (parseDigitsBounded maxInt64Nat (d :: rest) 0).map Int.ofNat
  | d :: rest =>
      (parseDigitsBounded maxInt64Nat (d :: rest) 0).map Int.ofNat
  | [] => none

inductive GPUMode where
  | current
  | strict
  deriving DecidableEq, Repr

def GPUMode.name : GPUMode → String
  | .current => "current"
  | .strict => "strict"

structure Attr where
  key : String
  value : String
  deriving DecidableEq, Repr

structure SandboxClassRuntimes where
  defaultAttrs : List Attr
  restorableAttrs : List (List Attr)
  deriving DecidableEq, Repr

structure GPUWorker where
  classes : List SandboxClassRuntimes
  labels : List (String × String)
  deriving DecidableEq, Repr

def gpuCountTriggers (mode : GPUMode) (val : String) : Bool :=
  match parseGoInt64 val with
  | none => true
  | some n =>
      match mode with
      | .current => decide (n > 0)
      | .strict => decide (n ≠ 0)

def attrsReportGPU (mode : GPUMode) (attrs : List Attr) : Bool :=
  attrs.any (fun a => a.key == attrNvidiaGPUCount && gpuCountTriggers mode a.value)

def classReportsGPU (mode : GPUMode) (cls : SandboxClassRuntimes) : Bool :=
  match mode with
  | .current => attrsReportGPU .current cls.defaultAttrs
  | .strict =>
      attrsReportGPU .strict cls.defaultAttrs
        || cls.restorableAttrs.any (attrsReportGPU .strict)

/-- Mirrors `isGPUWorker` (`GPUMode.current`) and the strict target
    (`GPUMode.strict`) covering `n ≠ 0` and `RestorableRuntimes`. -/
def isGPUWorker (mode : GPUMode) (w : GPUWorker) : Bool :=
  w.classes.any (classReportsGPU mode)

/-- All 9 operators of `k8s.io/apimachinery/pkg/selection.Operator`. -/
inductive SelOp where
  | doesNotExist
  | equals
  | doubleEquals
  | inOp
  | notEquals
  | notIn
  | existsOp
  | greaterThan
  | lessThan
  deriving DecidableEq, Repr

def SelOp.symbol : SelOp → String
  | .doesNotExist => "!"
  | .equals => "="
  | .doubleEquals => "=="
  | .inOp => "in"
  | .notEquals => "!="
  | .notIn => "notin"
  | .existsOp => "exists"
  | .greaterThan => "gt"
  | .lessThan => "lt"

def SelOp.ofSymbol? : String → Option SelOp
  | "!" => some .doesNotExist
  | "=" => some .equals
  | "==" => some .doubleEquals
  | "in" => some .inOp
  | "!=" => some .notEquals
  | "notin" => some .notIn
  | "exists" => some .existsOp
  | "gt" => some .greaterThan
  | "lt" => some .lessThan
  | _ => none

def allSelOps : List SelOp :=
  [ .doesNotExist, .equals, .doubleEquals, .inOp
  , .notEquals, .notIn, .existsOp, .greaterThan, .lessThan ]

def SelOp.requiresKey : SelOp → Bool
  | .equals | .doubleEquals | .inOp | .existsOp => true
  | .doesNotExist | .notEquals | .notIn | .greaterThan | .lessThan => false

structure Requirement where
  key : String
  op : SelOp
  values : List String
  deriving DecidableEq, Repr

inductive Selector where
  | absent
  | nothing
  | reqs (items : List Requirement)
  deriving DecidableEq, Repr

/-- Mirrors `selectorRequiresKey` in `cmd/ateapi/internal/scheduling/gpu_rl.go`. -/
def selectorRequiresKey (sel : Selector) (key : String) : Bool :=
  match sel with
  | .absent => false
  | .nothing => false
  | .reqs items => items.any (fun r => r.key == key && r.op.requiresKey)

/-- Mirrors `labels.Requirement.Matches` in `k8s.io/apimachinery/pkg/labels`. -/
def reqMatches (r : Requirement) (lbls : List (String × String)) : Bool :=
  match r.op with
  | .inOp | .equals | .doubleEquals =>
      match lookupKV lbls r.key with
      | none => false
      | some v => r.values.contains v
  | .notIn | .notEquals =>
      match lookupKV lbls r.key with
      | none => true
      | some v => !r.values.contains v
  | .existsOp => hasKey lbls r.key
  | .doesNotExist => !hasKey lbls r.key
  | .greaterThan | .lessThan =>
      match lookupKV lbls r.key with
      | none => false
      | some lsStr =>
          match parseGoInt64 lsStr, r.values with
          | some lsVal, [rStr] =>
              match parseGoInt64 rStr with
              | some rVal =>
                  (r.op == .greaterThan && decide (lsVal > rVal))
                    || (r.op == .lessThan && decide (lsVal < rVal))
              | none => false
          | _, _ => false

def selectorMatches (sel : Selector) (lbls : List (String × String)) : Bool :=
  match sel with
  | .absent => true
  | .nothing => false
  | .reqs items => items.all (fun r => reqMatches r lbls)

def actorOptedIn (tmplSel actorSel : Selector) : Bool :=
  selectorRequiresKey tmplSel nvidiaGPULabelKey
    || selectorRequiresKey actorSel nvidiaGPULabelKey

/-- Mirrors `matchesGPUOptIn` in `cmd/ateapi/internal/scheduling/gpu_rl.go`. -/
def matchesGPUOptIn (mode : GPUMode) (w : GPUWorker) (tmplSel actorSel : Selector) : Bool :=
  !isGPUWorker mode w || actorOptedIn tmplSel actorSel

/-- Combined GPU opt-in and label-selector placement predicate (the GPU and
    selector slice of `Scheduler.Applies` and `Scheduler.Schedule`). -/
def gpuEligible (mode : GPUMode) (w : GPUWorker) (tmplSel actorSel : Selector) : Bool :=
  matchesGPUOptIn mode w tmplSel actorSel
    && selectorMatches tmplSel w.labels
    && selectorMatches actorSel w.labels

end SubstrateFormal.Privilege
