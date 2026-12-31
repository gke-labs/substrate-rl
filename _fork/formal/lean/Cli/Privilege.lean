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

import Lean.Data.Json
import SubstrateFormal.Privilege.PrivilegeModel

/-!
# Privilege golden table renderer and NDJSON differential oracle

FORK-ONLY(substrate-rl): shared by `ModelTables.lean` (`Cli.Privilege.renderTable`)
and `TraceCheck.lean` (`Cli.Privilege.runOracle` for
`trace_check privilege <queries.ndjson>`). Defines no `main`.
-/

open Lean (Json JsonNumber)
open SubstrateFormal.Privilege

namespace Cli.Privilege

/-! ## Fail-closed JSON parsing helpers -/

private def checkAllowedKeys (j : Json) (allowed : List String) : Except String Unit := do
  match j with
  | .null => throw "expected object, got null"
  | _ =>
      let obj ← j.getObj?
      for (k, v) in obj.toList do
        if !allowed.contains k then
          throw s!"unknown field {k}"
        if v == .null then
          throw s!"{k}: must not be null"

private def getField (j : Json) (field : String) : Except String Json := do
  let v ← j.getObjVal? field
  match v with
  | .null => throw s!"{field}: must not be null"
  | _ => return v

private def getOptField (j : Json) (field : String) : Except String (Option Json) := do
  let _ ← j.getObj?
  match j.getObjVal? field with
  | .error _ => return none
  | .ok .null => throw s!"{field}: must not be null"
  | .ok v => return some v

private def getStr (j : Json) (field : String) : Except String String := do
  let v ← getField j field
  v.getStr?.mapError (fun msg => s!"{field}: {msg}")

private def getNonEmptyStr (j : Json) (field : String) : Except String String := do
  let s ← getStr j field
  if s.isEmpty then
    throw s!"{field}: must not be empty"
  return s

private def getBool (j : Json) (field : String) : Except String Bool := do
  let v ← getField j field
  v.getBool?.mapError (fun msg => s!"{field}: {msg}")

private def parseBoundedInt (field : String) (lo hi : Int) (v : Json) : Except String Int :=
  match v with
  | .null => .error s!"{field}: must not be null"
  | .num n =>
      if n.exponent != 0 then
        .error s!"{field}: expected integer, got fractional number"
      else if n.mantissa < lo || n.mantissa > hi then
        .error s!"{field}: integer out of range [{lo}, {hi}]"
      else
        .ok n.mantissa
  | _ => .error s!"{field}: expected integer"

private def getInt64 (j : Json) (field : String) : Except String Int := do
  parseBoundedInt field minInt64 maxInt64 (← getField j field)

private def getOptInt64 (j : Json) (field : String) : Except String (Option Int) := do
  match ← getOptField j field with
  | none => return none
  | some v => return some (← parseBoundedInt field minInt64 maxInt64 v)

private def getInt32 (j : Json) (field : String) : Except String Int := do
  parseBoundedInt field minInt32 maxInt32 (← getField j field)

private def getOptInt32 (j : Json) (field : String) : Except String (Option Int) := do
  match ← getOptField j field with
  | none => return none
  | some v => return some (← parseBoundedInt field minInt32 maxInt32 v)

private def getNat64 (j : Json) (field : String) : Except String Nat := do
  let n ← parseBoundedInt field 0 maxInt64 (← getField j field)
  return n.toNat

private def getOptUInt32Nat (j : Json) (field : String) : Except String (Option Nat) := do
  match ← getOptField j field with
  | none => return none
  | some v =>
      let n ← parseBoundedInt field 0 4294967295 v
      return some n.toNat

private def getArr (j : Json) (field : String) : Except String (Array Json) := do
  let v ← getField j field
  let arr ← v.getArr?.mapError (fun msg => s!"{field}: {msg}")
  for item in arr do
    if item == .null then
      throw s!"{field}: array entry must not be null"
  return arr

private def getStrList (j : Json) (field : String) : Except String (List String) := do
  let arr ← getArr j field
  let mut out : List String := []
  for item in arr do
    let s ← item.getStr?.mapError (fun msg => s!"{field}: {msg}")
    out := s :: out
  return out.reverse

private def parseKV (j : Json) : Except String (String × String) := do
  checkAllowedKeys j ["key", "value"]
  return (← getStr j "key", ← getStr j "value")

private def getUniqueKVList (j : Json) (field : String) : Except String (List (String × String)) := do
  let arr ← getArr j field
  let mut out : List (String × String) := []
  for item in arr do
    let (k, v) ← parseKV item
    if out.any (fun p => p.1 == k) then
      throw s!"{field}: duplicate key {k}"
    out := (k, v) :: out
  return out.reverse

private def parseGateSet (j : Json) : Except String GateSet := do
  checkAllowedKeys j ["privileged_containers", "unmasked_proc_mount", "actor_gpus"]
  return
    { privilegedContainers := ← getBool j "privileged_containers"
    , unmaskedProcMount := ← getBool j "unmasked_proc_mount"
    , actorGPUs := ← getBool j "actor_gpus" }

private def parseCapAdjust (j : Json) : Except String CapAdjust := do
  checkAllowedKeys j ["add", "drop"]
  return { add := ← getStrList j "add", drop := ← getStrList j "drop" }

private def parseContainerSecurity (j : Json) : Except String ContainerSecurity := do
  checkAllowedKeys j ["privileged", "proc_mount", "capabilities", "run_as_user", "run_as_group"]
  let caps ←
    match ← getOptField j "capabilities" with
    | none => pure none
    | some v => pure (some (← parseCapAdjust v))
  return
    { privileged := ← getBool j "privileged"
    , procMount := ← getInt32 j "proc_mount"
    , capabilities := caps
    , runAsUser := ← getOptInt32 j "run_as_user"
    , runAsGroup := ← getOptInt32 j "run_as_group" }

private def parseWorkerContainer (j : Json) : Except String WorkerContainer := do
  checkAllowedKeys j ["privileged", "unmasked_proc_mount"]
  return
    { privileged := ← getBool j "privileged"
    , unmaskedProcMount := ← getBool j "unmasked_proc_mount" }

private def parseRuntimeClass (s : String) : Except String RuntimeClass :=
  match s with
  | "gvisor" => .ok .gvisor
  | "microvm" => .ok .microvm
  | "firecracker" => .ok .firecracker
  | _ => .error s!"unknown runtime {s}"

private def parseLifecycleOp (s : String) : Except String LifecycleOp :=
  match s with
  | "run" => .ok .run
  | "restore" => .ok .restore
  | _ => .error s!"unknown lifecycle {s}"

private def parseArch (s : String) : Except String Arch :=
  match s with
  | "amd64" => .ok .amd64
  | "other" => .ok .other
  | _ => .error s!"unknown arch {s}"

private def parseActorDirs (j : Json) : Except String ActorDirs := do
  checkAllowedKeys j ["oci_bundle_dir", "durable_dir", "system_info_dir", "external_dir"]
  return
    { ociBundleDir := ← getNonEmptyStr j "oci_bundle_dir"
    , durableDir := ← getNonEmptyStr j "durable_dir"
    , systemInfoDir := ← getNonEmptyStr j "system_info_dir"
    , externalDir := ← getNonEmptyStr j "external_dir" }

private def parseVolumeMount (j : Json) : Except String VolumeMount := do
  checkAllowedKeys j ["name", "mount_path"]
  return { name := ← getNonEmptyStr j "name", mountPath := ← getNonEmptyStr j "mount_path" }

private def getVolumeMounts (j : Json) (field : String) : Except String (List VolumeMount) := do
  let arr ← getArr j field
  let mut out : List VolumeMount := []
  for item in arr do
    out := (← parseVolumeMount item) :: out
  return out.reverse

private def parseBuildInput (j : Json) : Except String BuildInput := do
  checkAllowedKeys j
    [ "actor_dirs", "container_name", "caps"
    , "durable_mounts", "external_mounts", "system_info_mounts", "image_mounts" ]
  return
    { actorDirs := ← parseActorDirs (← getField j "actor_dirs")
    , containerName := ← getNonEmptyStr j "container_name"
    , caps := ← getStrList j "caps"
    , durableMounts := ← getVolumeMounts j "durable_mounts"
    , externalMounts := ← getVolumeMounts j "external_mounts"
    , systemInfoMounts := ← getVolumeMounts j "system_info_mounts"
    , imageMounts := ← getVolumeMounts j "image_mounts" }

private def parseMount (j : Json) : Except String Mount := do
  checkAllowedKeys j ["destination", "type", "source", "options"]
  return
    { destination := ← getStr j "destination"
    , mtype := ← getStr j "type"
    , source := ← getStr j "source"
    , options := ← getStrList j "options" }

private def parseDevice (j : Json) : Except String Device := do
  checkAllowedKeys j ["path", "type", "major", "minor", "file_mode"]
  return
    { path := ← getStr j "path"
    , dtype := ← getStr j "type"
    , major := ← getInt64 j "major"
    , minor := ← getInt64 j "minor"
    , fileMode := ← getOptUInt32Nat j "file_mode" }

private def parseDeviceCgroup (j : Json) : Except String DeviceCgroup := do
  checkAllowedKeys j ["allow", "type", "major", "minor", "access"]
  return
    { allow := ← getBool j "allow"
    , dtype := ← getStr j "type"
    , major := ← getOptInt64 j "major"
    , minor := ← getOptInt64 j "minor"
    , access := ← getStr j "access" }

private def parseLinuxCaps (j : Json) : Except String LinuxCaps := do
  checkAllowedKeys j ["bounding", "effective", "permitted", "inheritable", "ambient"]
  return
    { bounding := ← getStrList j "bounding"
    , effective := ← getStrList j "effective"
    , permitted := ← getStrList j "permitted"
    , inheritable := ← getStrList j "inheritable"
    , ambient := ← getStrList j "ambient" }

private def parseProcessSpec (j : Json) : Except String ProcessSpec := do
  checkAllowedKeys j ["caps"]
  match ← getOptField j "caps" with
  | none => return ⟨none⟩
  | some v => return ⟨some (← parseLinuxCaps v)⟩

private def parseOciSpec (j : Json) : Except String OciSpec := do
  checkAllowedKeys j
    [ "process", "mounts", "masked_paths", "readonly_paths"
    , "devices", "device_cgroups", "sysctls", "cgroups_path" ]
  let proc ←
    match ← getOptField j "process" with
    | none => pure none
    | some v => pure (some (← parseProcessSpec v))
  let mut mounts : List Mount := []
  for item in ← getArr j "mounts" do
    mounts := (← parseMount item) :: mounts
  let mut devs : List Device := []
  for item in ← getArr j "devices" do
    devs := (← parseDevice item) :: devs
  let mut cgs : List DeviceCgroup := []
  for item in ← getArr j "device_cgroups" do
    cgs := (← parseDeviceCgroup item) :: cgs
  return
    { process := proc
    , mounts := mounts.reverse
    , maskedPaths := ← getStrList j "masked_paths"
    , readonlyPaths := ← getStrList j "readonly_paths"
    , devices := devs.reverse
    , deviceCgroups := cgs.reverse
    , sysctls := ← getUniqueKVList j "sysctls"
    , cgroupsPath := ← getStr j "cgroups_path" }

private def parseAttrList (v : Json) : Except String (List Attr) := do
  match v with
  | .null => throw "attrs: must not be null"
  | _ =>
      let arr ← v.getArr?.mapError (fun msg => s!"attrs: {msg}")
      let mut out : List Attr := []
      for item in arr do
        let (k, val) ← parseKV item
        out := ⟨k, val⟩ :: out
      return out.reverse

private def parseClassRuntimes (j : Json) : Except String SandboxClassRuntimes := do
  checkAllowedKeys j ["default_attrs", "restorable_attrs"]
  let defAttrs ← parseAttrList (← getField j "default_attrs")
  let mut rest : List (List Attr) := []
  for item in ← getArr j "restorable_attrs" do
    rest := (← parseAttrList item) :: rest
  return { defaultAttrs := defAttrs, restorableAttrs := rest.reverse }

private def parseGPUWorker (j : Json) : Except String GPUWorker := do
  checkAllowedKeys j ["classes", "labels"]
  let mut classes : List SandboxClassRuntimes := []
  for item in ← getArr j "classes" do
    classes := (← parseClassRuntimes item) :: classes
  return { classes := classes.reverse, labels := ← getUniqueKVList j "labels" }

private def parseRequirement (j : Json) : Except String Requirement := do
  checkAllowedKeys j ["key", "op", "values"]
  let opStr ← getNonEmptyStr j "op"
  let some op := SelOp.ofSymbol? opStr | throw s!"unknown selector operator {opStr}"
  return { key := ← getStr j "key", op := op, values := ← getStrList j "values" }

private def parseSelector (j : Json) : Except String Selector := do
  checkAllowedKeys j ["kind", "reqs"]
  let kind ← getNonEmptyStr j "kind"
  match kind with
  | "absent" =>
      if (← getOptField j "reqs").isSome then
        throw "selector kind absent must not specify reqs"
      return .absent
  | "nothing" =>
      if (← getOptField j "reqs").isSome then
        throw "selector kind nothing must not specify reqs"
      return .nothing
  | "reqs" =>
      let mut items : List Requirement := []
      for item in ← getArr j "reqs" do
        items := (← parseRequirement item) :: items
      return .reqs items.reverse
  | _ => throw s!"unknown selector kind {kind}"

/-! ## JSON encoders -/

private def strArr (xs : List String) : Json :=
  .arr (xs.map Json.str).toArray

private def intJson (n : Int) : Json :=
  .num (JsonNumber.fromInt n)

private def natJson (n : Nat) : Json :=
  .num (JsonNumber.fromNat n)

private def kvJson (p : String × String) : Json :=
  Json.mkObj [("key", .str p.1), ("value", .str p.2)]

private def gateSetJson (g : GateSet) : Json :=
  Json.mkObj
    [ ("privileged_containers", .bool g.privilegedContainers)
    , ("unmasked_proc_mount", .bool g.unmaskedProcMount)
    , ("actor_gpus", .bool g.actorGPUs) ]

private def capAdjustJson (a : CapAdjust) : Json :=
  Json.mkObj [("add", strArr a.add), ("drop", strArr a.drop)]

private def containerSecurityJson (c : ContainerSecurity) : Json :=
  let fields : List (String × Json) :=
    [("privileged", .bool c.privileged), ("proc_mount", intJson c.procMount)]
      ++ (match c.capabilities with | none => [] | some a => [("capabilities", capAdjustJson a)])
      ++ (match c.runAsUser with | none => [] | some u => [("run_as_user", intJson u)])
      ++ (match c.runAsGroup with | none => [] | some g => [("run_as_group", intJson g)])
  Json.mkObj fields

private def workerContainerJson (c : WorkerContainer) : Json :=
  Json.mkObj
    [ ("privileged", .bool c.privileged)
    , ("unmasked_proc_mount", .bool c.unmaskedProcMount) ]

private def actorDirsJson (d : ActorDirs) : Json :=
  Json.mkObj
    [ ("oci_bundle_dir", .str d.ociBundleDir)
    , ("durable_dir", .str d.durableDir)
    , ("system_info_dir", .str d.systemInfoDir)
    , ("external_dir", .str d.externalDir) ]

private def volumeMountJson (v : VolumeMount) : Json :=
  Json.mkObj [("name", .str v.name), ("mount_path", .str v.mountPath)]

private def buildInputJson (b : BuildInput) : Json :=
  Json.mkObj
    [ ("actor_dirs", actorDirsJson b.actorDirs)
    , ("container_name", .str b.containerName)
    , ("caps", strArr b.caps)
    , ("durable_mounts", .arr (b.durableMounts.map volumeMountJson).toArray)
    , ("external_mounts", .arr (b.externalMounts.map volumeMountJson).toArray)
    , ("system_info_mounts", .arr (b.systemInfoMounts.map volumeMountJson).toArray)
    , ("image_mounts", .arr (b.imageMounts.map volumeMountJson).toArray) ]

private def mountJson (m : Mount) : Json :=
  Json.mkObj
    [ ("destination", .str m.destination)
    , ("type", .str m.mtype)
    , ("source", .str m.source)
    , ("options", strArr m.options) ]

private def deviceJson (d : Device) : Json :=
  let fields : List (String × Json) :=
    [ ("path", .str d.path)
    , ("type", .str d.dtype)
    , ("major", intJson d.major)
    , ("minor", intJson d.minor) ]
      ++ (match d.fileMode with | none => [] | some fm => [("file_mode", natJson fm)])
  Json.mkObj fields

private def deviceCgroupJson (d : DeviceCgroup) : Json :=
  let fields : List (String × Json) :=
    [("allow", .bool d.allow), ("type", .str d.dtype), ("access", .str d.access)]
      ++ (match d.major with | none => [] | some m => [("major", intJson m)])
      ++ (match d.minor with | none => [] | some m => [("minor", intJson m)])
  Json.mkObj fields

private def linuxCapsJson (c : LinuxCaps) : Json :=
  Json.mkObj
    [ ("bounding", strArr c.bounding)
    , ("effective", strArr c.effective)
    , ("permitted", strArr c.permitted)
    , ("inheritable", strArr c.inheritable)
    , ("ambient", strArr c.ambient) ]

private def processSpecJson (p : ProcessSpec) : Json :=
  match p.caps with
  | none => Json.mkObj []
  | some c => Json.mkObj [("caps", linuxCapsJson c)]

private def ociSpecJson (s : OciSpec) : Json :=
  let fields : List (String × Json) :=
    (match s.process with | none => [] | some p => [("process", processSpecJson p)])
      ++ [ ("mounts", .arr (s.mounts.map mountJson).toArray)
         , ("masked_paths", strArr s.maskedPaths)
         , ("readonly_paths", strArr s.readonlyPaths)
         , ("devices", .arr (s.devices.map deviceJson).toArray)
         , ("device_cgroups", .arr (s.deviceCgroups.map deviceCgroupJson).toArray)
         , ("sysctls", .arr (s.sysctls.map kvJson).toArray)
         , ("cgroups_path", .str s.cgroupsPath) ]
  Json.mkObj fields

private def attrJson (a : Attr) : Json :=
  Json.mkObj [("key", .str a.key), ("value", .str a.value)]

private def classRuntimesJson (c : SandboxClassRuntimes) : Json :=
  Json.mkObj
    [ ("default_attrs", .arr (c.defaultAttrs.map attrJson).toArray)
    , ("restorable_attrs", .arr (c.restorableAttrs.map (fun rt => Json.arr (rt.map attrJson).toArray)).toArray) ]

private def gpuWorkerJson (w : GPUWorker) : Json :=
  Json.mkObj
    [ ("classes", .arr (w.classes.map classRuntimesJson).toArray)
    , ("labels", .arr (w.labels.map kvJson).toArray) ]

private def reqJson (r : Requirement) : Json :=
  Json.mkObj
    [ ("key", .str r.key)
    , ("op", .str r.op.symbol)
    , ("values", strArr r.values) ]

private def selectorJson (s : Selector) : Json :=
  match s with
  | .absent => Json.mkObj [("kind", .str "absent")]
  | .nothing => Json.mkObj [("kind", .str "nothing")]
  | .reqs items => Json.mkObj [("kind", .str "reqs"), ("reqs", .arr (items.map reqJson).toArray)]

private def gpuOptInResultFields (w : GPUWorker) (tmpl actor : Selector) : List (String × Json) :=
  [ ("is_gpu_current", .bool (isGPUWorker .current w))
  , ("is_gpu_strict", .bool (isGPUWorker .strict w))
  , ("template_requires_key", .bool (selectorRequiresKey tmpl nvidiaGPULabelKey))
  , ("actor_requires_key", .bool (selectorRequiresKey actor nvidiaGPULabelKey))
  , ("template_matches", .bool (selectorMatches tmpl w.labels))
  , ("actor_matches", .bool (selectorMatches actor w.labels))
  , ("matches_opt_in_current", .bool (matchesGPUOptIn .current w tmpl actor))
  , ("matches_opt_in_strict", .bool (matchesGPUOptIn .strict w tmpl actor))
  , ("eligible_current", .bool (gpuEligible .current w tmpl actor))
  , ("eligible_strict", .bool (gpuEligible .strict w tmpl actor)) ]

/-! ## NDJSON oracle -/

private def evalQuery (j : Json) : Except String Json := do
  let op ← getNonEmptyStr j "op"
  match op with
  | "parse_gates" =>
      checkAllowedKeys j ["op", "values", "client_opted_out", "query"]
      let vals ← getStrList j "values"
      let optOut ← getBool j "client_opted_out"
      let q ← getStr j "query"
      match parseGates vals with
      | .error _ => return Json.mkObj [("ok", .bool false)]
      | .ok enabled =>
          return Json.mkObj
            [ ("ok", .bool true)
            , ("enabled", strArr (enabled.map Gate.name))
            , ("query_enabled", .bool (gateIsEnabled enabled q))
            , ("query_enabled_for", .bool (gateIsEnabledFor enabled optOut q)) ]
  | "resolve_caps" =>
      checkAllowedKeys j ["op", "capabilities"]
      let caps ←
        match ← getOptField j "capabilities" with
        | none => pure none
        | some v => pure (some (← parseCapAdjust v))
      let (valid, validAdd, validDrop) :=
        match caps with
        | none => (true, true, true)
        | some a => (validCapabilities a, a.add.all validAddCap, a.drop.all validDropCap)
      return Json.mkObj
        [ ("valid", .bool valid)
        , ("valid_add", .bool validAdd)
        , ("valid_drop", .bool validDrop)
        , ("resolved", strArr (resolveCapabilities caps)) ]
  | "template_admission" =>
      checkAllowedKeys j ["op", "gates", "client_opted_out", "containers"]
      let g ← parseGateSet (← getField j "gates")
      let optOut ← getBool j "client_opted_out"
      let mut cs : List ContainerSecurity := []
      for item in ← getArr j "containers" do
        cs := (← parseContainerSecurity item) :: cs
      return Json.mkObj [("allowed", .bool (allowsTemplate g optOut cs.reverse))]
  | "worker_check" =>
      checkAllowedKeys j ["op", "runtime", "lifecycle", "containers"]
      let rt ← parseRuntimeClass (← getNonEmptyStr j "runtime")
      let lc ← parseLifecycleOp (← getNonEmptyStr j "lifecycle")
      let mut cs : List WorkerContainer := []
      for item in ← getArr j "containers" do
        cs := (← parseWorkerContainer item) :: cs
      let ordered := cs.reverse
      return Json.mkObj
        [ ("check_privileged", .str (checkPrivileged ordered).name)
        , ("reject_privileged", .str (rejectPrivileged ordered).name)
        , ("check_rootless_engine", .str (checkRootlessEngine ordered).name)
        , ("worker_check", .str (workerCheck rt lc ordered).name)
        , ("allowed", .bool (workerAllows rt lc ordered)) ]
  | "build_spec" =>
      checkAllowedKeys j ["op", "input"]
      let inp ← parseBuildInput (← getField j "input")
      return Json.mkObj [("spec", ociSpecJson (buildSpec inp))]
  | "shape_gvisor" =>
      checkAllowedKeys j ["op", "spec", "actor_uid", "container_name", "memory_bytes"]
      let spec ← parseOciSpec (← getField j "spec")
      let opts : GVisorOptions :=
        { actorUID := ← getStr j "actor_uid"
        , containerName := ← getStr j "container_name"
        , memoryBytes := ← getInt64 j "memory_bytes" }
      return Json.mkObj [("spec", ociSpecJson (shapeGVisor spec opts))]
  | "shape_microvm" =>
      checkAllowedKeys j
        ["op", "arch", "spec", "actor_dirs", "container_name", "privileged", "unmasked_proc_mount"]
      let arch ← parseArch (← getNonEmptyStr j "arch")
      let spec ← parseOciSpec (← getField j "spec")
      let opts : MicroVMOptions :=
        { actorDirs := ← parseActorDirs (← getField j "actor_dirs")
        , containerName := ← getNonEmptyStr j "container_name"
        , privileged := ← getBool j "privileged"
        , unmaskedProcMount := ← getBool j "unmasked_proc_mount" }
      match shapeMicroVM arch spec opts with
      | .error _ => return Json.mkObj [("ok", .bool false)]
      | .ok out => return Json.mkObj [("ok", .bool true), ("spec", ociSpecJson out)]
  | "shape_firecracker" =>
      checkAllowedKeys j
        ["op", "arch", "spec", "actor_dirs", "container_name", "privileged", "unmasked_proc_mount"]
      let arch ← parseArch (← getNonEmptyStr j "arch")
      let spec ← parseOciSpec (← getField j "spec")
      let opts : MicroVMOptions :=
        { actorDirs := ← parseActorDirs (← getField j "actor_dirs")
        , containerName := ← getNonEmptyStr j "container_name"
        , privileged := ← getBool j "privileged"
        , unmaskedProcMount := ← getBool j "unmasked_proc_mount" }
      match shapeFirecracker arch spec opts with
      | .error _ => return Json.mkObj [("ok", .bool false)]
      | .ok out => return Json.mkObj [("ok", .bool true), ("spec", ociSpecJson out)]
  | "gpu_opt_in" =>
      checkAllowedKeys j ["op", "worker", "template_selector", "actor_selector"]
      let w ← parseGPUWorker (← getField j "worker")
      let tmpl ← parseSelector (← getField j "template_selector")
      let actor ← parseSelector (← getField j "actor_selector")
      return Json.mkObj (gpuOptInResultFields w tmpl actor)
  | "gpu_policy" =>
      checkAllowedKeys j
        [ "op", "gates", "driver_root", "sandbox_class", "gpu_limit"
        , "device_count", "configured_actors", "command" ]
      let g ← parseGateSet (← getField j "gates")
      let root ← getStr j "driver_root"
      let cls ← getStr j "sandbox_class"
      let lim ← getInt64 j "gpu_limit"
      let devs ← getNat64 j "device_count"
      let cfg ← getInt64 j "configured_actors"
      let cmd ← getStr j "command"
      let enabled := gpuSupportEnabled g devs
      return Json.mkObj
        [ ("forwards_driver_root", .bool (gpuPoolForwardsDriverRoot g root cls lim))
        , ("support_enabled", .bool enabled)
        , ("actor_limit", intJson (gpuActorLimit enabled cfg))
        , ("nvproxy_command", .bool (nvproxyCommand cmd)) ]
  | _ => throw s!"unknown op {op}"

private def isBlankLine (s : String) : Bool :=
  s.toList.all Char.isWhitespace

/-- Evaluates an NDJSON file of privilege-model queries. Returns `0` on success,
    `1` on IO, empty-file, or parse/validation errors, and `2` on invalid CLI
    arguments. -/
def runOracle (args : List String) : IO UInt32 := do
  let path ←
    match args with
    | [p] =>
        if p.startsWith "-" then
          IO.eprintln s!"trace_check privilege: unknown flag {p}"
          return 2
        else if p.isEmpty then
          IO.eprintln "usage: trace_check privilege <queries.ndjson>"
          return 2
        else
          pure p
    | _ =>
        IO.eprintln "usage: trace_check privilege <queries.ndjson>"
        return 2
  let content ←
    try
      IO.FS.readFile path
    catch e =>
      IO.eprintln s!"trace_check privilege: reading {path}: {e}"
      return 1
  let lines := content.splitOn "\n"
  let mut outputs : Array String := #[]
  let mut lineNo : Nat := 0
  for line in lines do
    lineNo := lineNo + 1
    if isBlankLine line then
      continue
    match Json.parse line with
    | .error err =>
        IO.eprintln s!"trace_check privilege: line {lineNo}: invalid JSON: {err}"
        return 1
    | .ok j =>
        match evalQuery j with
        | .error err =>
            IO.eprintln s!"trace_check privilege: line {lineNo}: {err}"
            return 1
        | .ok res =>
            outputs := outputs.push res.compress
  if outputs.isEmpty then
    IO.eprintln s!"trace_check privilege: {path}: empty query file"
    return 1
  for out in outputs do
    IO.println out
  return 0

/-! ## Golden conformance table -/

private def renderArray (items : List Json) : String :=
  match items with
  | [] => "[]"
  | _ =>
      "[\n" ++ String.intercalate ",\n" (items.map (fun j => "    " ++ j.compress)) ++ "\n  ]"

private def fixtureDirs : ActorDirs :=
  { ociBundleDir := "/node/actors/a/bundles"
  , durableDir := "/node/actors/a/durable-dir"
  , systemInfoDir := "/node/actors/a/system-info"
  , externalDir := "/node/actors/a/volumes" }

private def longCap64 : String :=
  String.ofList (List.replicate 64 'A')

private def capValidationCasesJson : List Json :=
  let names := allCapShortNames ++
    [ "ALL", "", "CAP_KILL", "CAP_CHOWN", "CAP_SYS_ADMIN", "CAP_"
    , "kill", "chown", "all", "UNKNOWN", "KILL ", " KILL", "-KILL", longCap64 ]
  names.map fun c =>
    Json.mkObj
      [ ("name", .str c)
      , ("valid_add", .bool (validAddCap c))
      , ("valid_drop", .bool (validDropCap c)) ]

private def resolveCapCasesJson : List Json :=
  let cases : List (String × Option CapAdjust) :=
    [ ("none", none)
    , ("empty", some ⟨[], []⟩)
    , ("drop_all", some ⟨[], ["ALL"]⟩)
    , ("drop_all_add_two", some ⟨["SETUID", "CHOWN"], ["ALL"]⟩)
    , ("drop_kill", some ⟨[], ["KILL"]⟩)
    , ("drop_and_add_kill", some ⟨["KILL"], ["KILL"]⟩)
    , ("drop_non_default", some ⟨[], ["SYS_ADMIN"]⟩)
    , ("add_default_dup", some ⟨["KILL", "KILL"], []⟩)
    , ("add_all_allowed", some ⟨allowedAddCapNames, ["ALL"]⟩)
    , ("add_forbidden_net_admin", some ⟨["NET_ADMIN"], []⟩)
    , ("add_all_forbidden", some ⟨["ALL"], []⟩)
    , ("drop_prefixed", some ⟨[], ["CAP_KILL"]⟩) ]
  cases.map fun (label, adj) =>
    let (valid, validAdd, validDrop) :=
      match adj with
      | none => (true, true, true)
      | some a => (validCapabilities a, a.add.all validAddCap, a.drop.all validDropCap)
    Json.mkObj
      ([("label", .str label)]
        ++ (match adj with | none => [] | some a => [("capabilities", capAdjustJson a)])
        ++ [ ("valid", .bool valid)
           , ("valid_add", .bool validAdd)
           , ("valid_drop", .bool validDrop)
           , ("resolved", strArr (resolveCapabilities adj)) ])

private def knownGatesJson : List Json :=
  allGates.map fun g =>
    Json.mkObj [("name", .str g.name), ("client_opt_in", .bool g.clientOptIn)]

private def parseGateCasesJson : List Json :=
  let inputs : List (String × List String) :=
    [ ("empty", [])
    , ("all", ["ALL"])
    , ("all_plus_known", ["ALL", "ActorGPUs"])
    , ("priv_and_unmasked_dup", ["UnmaskedProcMount", "PrivilegedContainers", "UnmaskedProcMount"])
    , ("three_priv_gates", ["ActorGPUs", "PrivilegedContainers", "UnmaskedProcMount"])
    , ("all_plus_unknown", ["ALL", "NoSuchGate"])
    , ("unknown_plus_all", ["NoSuchGate", "ALL"])
    , ("empty_token", [""])
    , ("negated_gate", ["-ActorGPUs"])
    , ("all_plus_negated", ["ALL", "-PrivilegedContainers"])
    , ("lowercase_all", ["all"])
    , ("lowercase_gate", ["actorgpus"])
    , ("trailing_space", ["ActorGPUs "])
    , ("comma_joined", ["PrivilegedContainers,UnmaskedProcMount"]) ]
    ++ allGates.map (fun g => ("single_" ++ g.name, [g.name]))
  let probeNames := ["ActorGPUs", "PrivilegedContainers", "UnmaskedProcMount", "ALL", "NoSuchGate", ""]
  inputs.map fun (label, vals) =>
    match parseGates vals with
    | .error _ =>
        Json.mkObj [("label", .str label), ("values", strArr vals), ("ok", .bool false)]
    | .ok enabled =>
        let probes := probeNames.map fun q =>
          Json.mkObj
            [ ("gate", .str q)
            , ("enabled", .bool (gateIsEnabled enabled q))
            , ("enabled_opted_in", .bool (gateIsEnabledFor enabled false q))
            , ("enabled_opted_out", .bool (gateIsEnabledFor enabled true q)) ]
        Json.mkObj
          [ ("label", .str label)
          , ("values", strArr vals)
          , ("ok", .bool true)
          , ("enabled", strArr (enabled.map Gate.name))
          , ("probes", .arr probes.toArray) ]

private def templateAdmissionCasesJson : List Json :=
  let plain : ContainerSecurity := {}
  let matrixSpecs : List (String × List ContainerSecurity) :=
    [ ("plain_1", [plain])
    , ("plain_2", [plain, plain])
    , ("priv_1", [{ privileged := true }])
    , ("priv_empty_caps", [{ privileged := true, capabilities := some ⟨[], []⟩ }])
    , ("priv_drop_all", [{ privileged := true, capabilities := some ⟨[], ["ALL"]⟩ }])
    , ("priv_add_chown", [{ privileged := true, capabilities := some ⟨["CHOWN"], []⟩ }])
    , ("priv_2_first", [{ privileged := true }, plain])
    , ("priv_2_second", [plain, { privileged := true }])
    , ("pm_neg1", [{ procMount := -1 }])
    , ("pm_default_1", [{ procMount := 1 }])
    , ("pm_default_2", [{ procMount := 1 }, plain])
    , ("pm_unmasked_1", [{ procMount := 2 }])
    , ("pm_unmasked_2_first", [{ procMount := 2 }, plain])
    , ("pm_unmasked_2_second", [plain, { procMount := 2 }])
    , ("pm_3", [{ procMount := 3 }])
    , ("priv_and_unmasked_1", [{ privileged := true, procMount := 2 }])
    , ("priv_and_default_1", [{ privileged := true, procMount := 1 }])
    , ("unmasked_with_caps", [{ procMount := 2, capabilities := some ⟨["SETUID", "SETGID"], ["KILL"]⟩ }]) ]
  let gateCombos : List (GateSet × Bool) :=
    [ (⟨false, false, false⟩, false)
    , (⟨true, false, false⟩, false)
    , (⟨false, true, false⟩, false)
    , (⟨true, true, false⟩, false)
    , (⟨true, true, true⟩, false)
    , (⟨true, false, false⟩, true)
    , (⟨false, true, false⟩, true)
    , (⟨true, true, true⟩, true) ]
  let matrix := gateCombos.flatMap fun (g, optOut) =>
    matrixSpecs.map fun (name, cs) =>
      let label := s!"{name}_p{g.privilegedContainers}_u{g.unmaskedProcMount}_g{g.actorGPUs}_out{optOut}"
      (label, g, optOut, cs)
  let extras : List (String × GateSet × Bool × List ContainerSecurity) :=
    [ ("zero_containers", GateSet.all, false, [])
    , ("ten_containers", GateSet.empty, false, List.replicate 10 plain)
    , ("priv_10_last", GateSet.all, false, List.replicate 9 plain ++ [{ privileged := true }])
    , ("unmasked_10_last", GateSet.all, false, List.replicate 9 plain ++ [{ procMount := 2 }])
    , ("eleven_containers", GateSet.all, false, List.replicate 11 plain)
    , ("caps_empty_nonpriv", GateSet.empty, false, [{ capabilities := some ⟨[], []⟩ }])
    , ("caps_valid_add_drop", GateSet.empty, false, [{ capabilities := some ⟨["CHOWN", "SETFCAP"], ["ALL", "KILL"]⟩ }])
    , ("caps_dup_add", GateSet.empty, false, [{ capabilities := some ⟨["CHOWN", "CHOWN"], []⟩ }])
    , ("caps_dup_drop", GateSet.empty, false, [{ capabilities := some ⟨[], ["KILL", "KILL"]⟩ }])
    , ("caps_add_all", GateSet.empty, false, [{ capabilities := some ⟨["ALL"], []⟩ }])
    , ("caps_add_net_admin", GateSet.empty, false, [{ capabilities := some ⟨["NET_ADMIN"], []⟩ }])
    , ("caps_add_prefixed", GateSet.empty, false, [{ capabilities := some ⟨["CAP_CHOWN"], []⟩ }])
    , ("caps_drop_unknown", GateSet.empty, false, [{ capabilities := some ⟨[], ["BOGUS"]⟩ }])
    , ("caps_add_too_long", GateSet.empty, false, [{ capabilities := some ⟨[longCap64], []⟩ }])
    , ("caps_add_65", GateSet.empty, false, [{ capabilities := some ⟨List.replicate 65 "KILL", []⟩ }])
    , ("caps_drop_65", GateSet.empty, false, [{ capabilities := some ⟨[], List.replicate 65 "KILL"⟩ }])
    , ("run_as_zero", GateSet.empty, false, [{ runAsUser := some 0, runAsGroup := some 0 }])
    , ("run_as_max_int32", GateSet.empty, false, [{ runAsUser := some maxInt32, runAsGroup := some maxInt32 }])
    , ("run_as_user_only", GateSet.empty, false, [{ runAsUser := some 1000 }])
    , ("run_as_group_only", GateSet.empty, false, [{ runAsGroup := some 1000 }])
    , ("run_as_neg_user", GateSet.empty, false, [{ runAsUser := some (-1), runAsGroup := some 0 }])
    , ("run_as_neg_group", GateSet.empty, false, [{ runAsUser := some 0, runAsGroup := some (-1) }])
    , ("priv_with_run_as_nonroot", GateSet.all, false, [{ privileged := true, runAsUser := some 1000, runAsGroup := some 1000 }]) ]
  (matrix ++ extras).map fun (label, g, optOut, cs) =>
    Json.mkObj
      [ ("label", .str label)
      , ("gates", gateSetJson g)
      , ("client_opted_out", .bool optOut)
      , ("containers", .arr (cs.map containerSecurityJson).toArray)
      , ("allowed", .bool (allowsTemplate g optOut cs)) ]

private def workerCheckCasesJson : List Json :=
  let sets : List (String × List WorkerContainer) :=
    [ ("empty", [])
    , ("one_plain", [⟨false, false⟩])
    , ("one_priv", [⟨true, false⟩])
    , ("one_unmasked", [⟨false, true⟩])
    , ("one_both", [⟨true, true⟩])
    , ("two_plain", [⟨false, false⟩, ⟨false, false⟩])
    , ("two_priv_first", [⟨true, false⟩, ⟨false, false⟩])
    , ("two_priv_second", [⟨false, false⟩, ⟨true, false⟩])
    , ("two_unmasked_first", [⟨false, true⟩, ⟨false, false⟩])
    , ("two_unmasked_second", [⟨false, false⟩, ⟨false, true⟩])
    , ("two_priv_and_unmasked", [⟨true, false⟩, ⟨false, true⟩])
    , ("three_unmasked_last", [⟨false, false⟩, ⟨false, false⟩, ⟨false, true⟩]) ]
  let rts : List RuntimeClass := [.gvisor, .microvm, .firecracker]
  let lcs : List LifecycleOp := [.run, .restore]
  sets.flatMap fun (name, cs) =>
    rts.flatMap fun rt =>
      lcs.map fun lc =>
        Json.mkObj
          [ ("label", .str s!"{name}_{rt.name}_{lc.name}")
          , ("runtime", .str rt.name)
          , ("lifecycle", .str lc.name)
          , ("containers", .arr (cs.map workerContainerJson).toArray)
          , ("check_privileged", .str (checkPrivileged cs).name)
          , ("reject_privileged", .str (rejectPrivileged cs).name)
          , ("check_rootless_engine", .str (checkRootlessEngine cs).name)
          , ("worker_check", .str (workerCheck rt lc cs).name)
          , ("allowed", .bool (workerAllows rt lc cs)) ]

private def parityInput : BuildInput :=
  { actorDirs := fixtureDirs
  , containerName := "app"
  , caps := ["CAP_AUDIT_WRITE", "CAP_KILL", "CAP_NET_BIND_SERVICE"]
  , durableMounts := [⟨"data", "/var/data"⟩]
  , externalMounts := [⟨"csi", "/mnt/csi"⟩]
  , systemInfoMounts := [⟨"sysinfo", "/run/ate"⟩]
  , imageMounts := [⟨"agent", "/ate"⟩] }

private def buildCasesJson : List Json :=
  let cases : List (String × BuildInput) :=
    [ ("empty_caps", { actorDirs := fixtureDirs, containerName := "app", caps := [] })
    , ("parity_all_volumes", parityInput)
    , ("replace_tmp_and_shm",
        { actorDirs := fixtureDirs
        , containerName := "app"
        , caps := ["CAP_KILL"]
        , durableMounts := [⟨"tmpvol", "/tmp"⟩]
        , externalMounts := [⟨"shmvol", "/dev/shm"⟩] })
    , ("replace_same_dest_order",
        { actorDirs := fixtureDirs
        , containerName := "app"
        , caps := ["CAP_KILL"]
        , durableMounts := [⟨"d1", "/mnt/shared"⟩]
        , imageMounts := [⟨"img1", "/mnt/shared"⟩] }) ]
  cases.map fun (label, inp) =>
    Json.mkObj
      [ ("label", .str label)
      , ("input", buildInputJson inp)
      , ("expected", ociSpecJson (buildSpec inp)) ]

private def dirtyCapsSpec : OciSpec :=
  { buildSpec parityInput with
      process := some ⟨some
        { bounding := ["CAP_KILL"]
        , effective := ["CAP_KILL"]
        , permitted := ["CAP_KILL"]
        , inheritable := ["CAP_KILL"]
        , ambient := ["CAP_KILL"] }⟩ }

private def shapeGVisorCasesJson : List Json :=
  let base := buildSpec parityInput
  let tmpBind := buildSpec
    { actorDirs := fixtureDirs, containerName := "app", caps := ["CAP_KILL"]
    , durableMounts := [⟨"tmpvol", "/tmp"⟩] }
  let customMounts : OciSpec :=
    { base with
        mounts :=
          [ ⟨"/tmp", "tmpfs", "tmpfs", ["nosuid", "strictatime", "size=10m", "size=20m", "nodev"]⟩
          , ⟨"/tmp", "tmpfs", "tmpfs", ["strictatime", "size=99m"]⟩
          , ⟨"/custom/mq", "mqueue", "mqueue", ["nodev"]⟩
          , ⟨"/dev", "tmpfs", "tmpfs", ["nosuid"]⟩
          , ⟨"/dev/pts", "devpts", "devpts", ["nosuid"]⟩
          , ⟨"/mnt/x", "bind", "/node/actors/a/durable-dir/x", ["bind", "rw", "nodev", "strictatime"]⟩ ]
      , cgroupsPath := "/custom-cg" }
  let cases : List (String × OciSpec × GVisorOptions) :=
    [ ("sandbox", buildSandbox, ⟨"actor_uid", sandboxID, 536870912⟩)
    , ("mem_zero", base, ⟨"actor_uid", "app", 0⟩)
    , ("mem_neg", base, ⟨"actor_uid", "app", -1⟩)
    , ("mem_1", base, ⟨"actor_uid", "app", 1⟩)
    , ("mem_2", base, ⟨"actor_uid", "app", 2⟩)
    , ("mem_3", base, ⟨"actor_uid", "app", 3⟩)
    , ("mem_1024", base, ⟨"actor_uid", "app", 1024⟩)
    , ("mem_512mib", base, ⟨"actor_uid", "app", 536870912⟩)
    , ("mem_max_int64", base, ⟨"actor_uid", "app", maxInt64⟩)
    , ("tmp_replaced_by_bind", tmpBind, ⟨"actor_uid", "app", 1024⟩)
    , ("custom_mounts_and_cg", customMounts, ⟨"actor_uid", "app", 2048⟩)
    , ("dirty_caps_preserved", dirtyCapsSpec, ⟨"actor_uid", "app", 1024⟩) ]
  cases.map fun (label, spec, o) =>
    Json.mkObj
      [ ("label", .str label)
      , ("spec", ociSpecJson spec)
      , ("actor_uid", .str o.actorUID)
      , ("container_name", .str o.containerName)
      , ("memory_bytes", intJson o.memoryBytes)
      , ("expected", ociSpecJson (shapeGVisor spec o)) ]

private def shapeMicroVMCasesJson : List Json :=
  let base := buildSpec parityInput
  let nilCapsProc : OciSpec := { base with process := some ⟨none⟩ }
  let customResSysctl : OciSpec :=
    { base with
        deviceCgroups := [⟨true, "c", some 1, some 3, "r"⟩]
      , sysctls :=
          [ ("net.ipv4.ip_unprivileged_port_start", "1024")
          , ("net.ipv4.ping_group_range", "1 0")
          , ("kernel.custom", "1") ] }
  let maskedDirBind : OciSpec :=
    { base with
        mounts := base.mounts ++
          [ ⟨"/sys/firmware", "bind", "/node/actors/a/durable-dir/fw", ["bind", "ro", "nodev"]⟩
          , ⟨"/proc/acpi", "bind", "/node/actors/a/durable-dir/acpi", ["bind", "ro", "nodev"]⟩ ] }
  let unstaged : OciSpec :=
    { base with mounts := base.mounts ++ [⟨"/mnt/bad", "bind", "/etc/hosts", ["bind", "ro", "nodev"]⟩] }
  let siblingPfx : OciSpec :=
    { base with mounts := base.mounts ++ [⟨"/mnt/sib", "bind", "/node/actors/a/durable-dir2/x", ["bind", "rw", "nodev"]⟩] }
  let specs : List (String × OciSpec × Bool × Bool) :=
    [ ("parity_default", base, false, false)
    , ("parity_unmasked", base, false, true)
    , ("parity_priv", base, true, false)
    , ("parity_priv_unmasked", base, true, true)
    , ("sandbox_default", buildSandbox, false, false)
    , ("sandbox_priv", buildSandbox, true, false)
    , ("nil_caps_priv", nilCapsProc, true, false)
    , ("nil_caps_default", nilCapsProc, false, false)
    , ("dirty_caps_priv", dirtyCapsSpec, true, false)
    , ("dirty_caps_default", dirtyCapsSpec, false, false)
    , ("custom_res_sysctl_default", customResSysctl, false, false)
    , ("custom_res_sysctl_priv", customResSysctl, true, false)
    , ("masked_dir_bind_unmasked", maskedDirBind, false, true)
    , ("unstaged_bind", unstaged, false, false)
    , ("sibling_dir_bind", siblingPfx, false, false) ]
  ([Arch.amd64, Arch.other]).flatMap fun arch =>
    specs.map fun (name, spec, priv, unm) =>
      let o : MicroVMOptions := ⟨fixtureDirs, "app", priv, unm⟩
      let head : List (String × Json) :=
        [ ("label", .str s!"{name}_{arch.name}")
        , ("arch", .str arch.name)
        , ("spec", ociSpecJson spec)
        , ("container_name", .str "app")
        , ("privileged", .bool priv)
        , ("unmasked_proc_mount", .bool unm) ]
      match shapeMicroVM arch spec o, shapeFirecracker arch spec o with
      | .ok vmOut, .ok fcOut =>
          Json.mkObj (head ++
            [ ("ok", .bool true)
            , ("expected", ociSpecJson vmOut)
            , ("expected_firecracker", ociSpecJson fcOut) ])
      | _, _ =>
          Json.mkObj (head ++ [("ok", .bool false)])

private def gpuCountCasesJson : List Json :=
  let vals :=
    [ "", "0", "+0", "-0", "00", "000", "1", "+1", "01", "2", "-1", "-2", "-01"
    , "abc", " 1", "1 ", "1_0", "0x1", "+", "-", "--1", "++1", "1.0"
    , "9223372036854775807", "-9223372036854775808"
    , "9223372036854775808", "-9223372036854775809"
    , "99999999999999999999999999" ]
  vals.map fun v =>
    let parsed :=
      match parseGoInt64 v with
      | none => [("parsed_ok", .bool false)]
      | some n => [("parsed_ok", .bool true), ("parsed_value", intJson n)]
    Json.mkObj
      ([("value", .str v)]
        ++ parsed
        ++ [ ("triggers_current", .bool (gpuCountTriggers .current v))
           , ("triggers_strict", .bool (gpuCountTriggers .strict v)) ])

private def gpuOptInCasesJson : List Json :=
  let k := nvidiaGPULabelKey
  let a := attrNvidiaGPUCount
  let lblTrue := [(k, "true"), ("region", "us")]
  let lblOne := [(k, "1"), ("region", "us")]
  let lblFalse := [(k, "false"), ("region", "us")]
  let lblNone := [("region", "us")]
  let workers : List (String × GPUWorker) :=
    [ ("no_classes_unlabeled", ⟨[], lblNone⟩)
    , ("cpu_empty_attrs", ⟨[⟨[], []⟩], lblNone⟩)
    , ("cpu_zero_labeled", ⟨[⟨[⟨a, "0"⟩], []⟩], lblTrue⟩)
    , ("cpu_neg_zero", ⟨[⟨[⟨a, "-0"⟩], []⟩], lblNone⟩)
    , ("cpu_plus_zero", ⟨[⟨[⟨a, "+0"⟩], []⟩], lblNone⟩)
    , ("gpu_1_true", ⟨[⟨[⟨a, "1"⟩], []⟩], lblTrue⟩)
    , ("gpu_2_num1", ⟨[⟨[⟨a, "2"⟩], []⟩], lblOne⟩)
    , ("gpu_1_false_label", ⟨[⟨[⟨a, "1"⟩], []⟩], lblFalse⟩)
    , ("gpu_1_unlabeled", ⟨[⟨[⟨a, "1"⟩], []⟩], lblNone⟩)
    , ("gpu_neg1", ⟨[⟨[⟨a, "-1"⟩], []⟩], lblTrue⟩)
    , ("gpu_min_int64", ⟨[⟨[⟨a, "-9223372036854775808"⟩], []⟩], lblNone⟩)
    , ("gpu_max_int64", ⟨[⟨[⟨a, "9223372036854775807"⟩], []⟩], lblTrue⟩)
    , ("gpu_overflow", ⟨[⟨[⟨a, "9223372036854775808"⟩], []⟩], lblTrue⟩)
    , ("gpu_malformed_abc", ⟨[⟨[⟨a, "abc"⟩], []⟩], lblTrue⟩)
    , ("gpu_malformed_empty", ⟨[⟨[⟨a, ""⟩], []⟩], lblTrue⟩)
    , ("gpu_restorable_1", ⟨[⟨[⟨a, "0"⟩], [[⟨a, "1"⟩]]⟩], lblTrue⟩)
    , ("gpu_restorable_neg1", ⟨[⟨[], [[⟨a, "-1"⟩]]⟩], lblTrue⟩)
    , ("gpu_restorable_bad", ⟨[⟨[], [[⟨a, "bad"⟩]]⟩], lblNone⟩)
    , ("cpu_restorable_0", ⟨[⟨[⟨a, "0"⟩], [[⟨a, "0"⟩]]⟩], lblNone⟩)
    , ("gpu_second_class", ⟨[⟨[⟨a, "0"⟩], []⟩, ⟨[⟨a, "1"⟩], []⟩], lblTrue⟩)
    , ("gpu_dup_attr_0_1", ⟨[⟨[⟨a, "0"⟩, ⟨a, "1"⟩], []⟩], lblTrue⟩) ]
  let selPairs : List (String × Selector × Selector) :=
    [ ("both_absent", .absent, .absent)
    , ("tmpl_nothing", .nothing, .absent)
    , ("actor_nothing_tmpl_eq", .reqs [⟨k, .equals, ["true"]⟩], .nothing)
    , ("everything", .reqs [], .reqs [])
    , ("region_only", .reqs [⟨"region", .equals, ["us"]⟩], .absent)
    , ("tmpl_eq_true", .reqs [⟨k, .equals, ["true"]⟩], .absent)
    , ("actor_eq_true", .reqs [⟨"region", .equals, ["us"]⟩], .reqs [⟨k, .equals, ["true"]⟩])
    , ("tmpl_deq_true", .reqs [⟨k, .doubleEquals, ["true"]⟩], .absent)
    , ("tmpl_in_true_1", .reqs [⟨k, .inOp, ["true", "1"]⟩], .absent)
    , ("tmpl_exists", .reqs [⟨k, .existsOp, []⟩], .absent)
    , ("tmpl_neq_false", .reqs [⟨k, .notEquals, ["false"]⟩], .absent)
    , ("tmpl_notin_false", .reqs [⟨k, .notIn, ["false"]⟩], .absent)
    , ("tmpl_does_not_exist", .reqs [⟨k, .doesNotExist, []⟩], .absent)
    , ("tmpl_gt_0", .reqs [⟨k, .greaterThan, ["0"]⟩], .absent)
    , ("tmpl_lt_2", .reqs [⟨k, .lessThan, ["2"]⟩], .absent)
    , ("actor_exists_tmpl_neq", .reqs [⟨k, .notEquals, ["false"]⟩], .reqs [⟨k, .existsOp, []⟩]) ]
  workers.flatMap fun (wname, w) =>
    selPairs.map fun (sname, tmpl, actor) =>
      Json.mkObj
        ([ ("label", .str s!"{wname}__{sname}")
         , ("worker", gpuWorkerJson w)
         , ("template_selector", selectorJson tmpl)
         , ("actor_selector", selectorJson actor) ]
         ++ gpuOptInResultFields w tmpl actor)

private def gpuPolicyCasesJson : List Json :=
  let cases : List (String × GateSet × String × String × Int × Nat × Int × String) :=
    [ ("on_gvisor_1_create", ⟨false, false, true⟩, "/usr/local/nvidia", "gvisor", 1, 1, 8, "create")
    , ("on_empty_cls_restore", ⟨false, false, true⟩, "/usr/local/nvidia", "", 2, 2, 4, "restore")
    , ("on_microvm_start", ⟨false, false, true⟩, "/usr/local/nvidia", "microvm", 1, 1, 1, "start")
    , ("on_empty_root_delete", ⟨false, false, true⟩, "", "gvisor", 1, 1, 0, "delete")
    , ("on_zero_limit_zero_dev", ⟨false, false, true⟩, "/usr/local/nvidia", "gvisor", 0, 0, 8, "kill")
    , ("on_neg_limit_neg_cfg", ⟨false, false, true⟩, "/usr/local/nvidia", "gvisor", -1, 1, -1, "checkpoint")
    , ("off_gvisor_1", ⟨true, true, false⟩, "/usr/local/nvidia", "gvisor", 1, 2, 8, "create") ]
  cases.map fun (label, g, root, cls, lim, devs, cfg, cmd) =>
    let enabled := gpuSupportEnabled g devs
    Json.mkObj
      [ ("label", .str label)
      , ("gates", gateSetJson g)
      , ("driver_root", .str root)
      , ("sandbox_class", .str cls)
      , ("gpu_limit", intJson lim)
      , ("device_count", natJson devs)
      , ("configured_actors", intJson cfg)
      , ("command", .str cmd)
      , ("forwards_driver_root", .bool (gpuPoolForwardsDriverRoot g root cls lim))
      , ("support_enabled", .bool enabled)
      , ("actor_limit", intJson (gpuActorLimit enabled cfg))
      , ("nvproxy_command", .bool (nvproxyCommand cmd)) ]

/-- Renders the deterministic JSON golden conformance table for
    `internal/ocispec/testdata/rl_privilege_model.golden.json`. -/
def renderTable : String :=
  let ociConsts := Json.mkObj
    [ ("guest_shared_dir", .str guestSharedDir)
    , ("sandbox_id", .str sandboxID)
    , ("masked_dirs_amd64", strArr (guestMaskedDirPaths .amd64))
    , ("masked_dirs_other", strArr (guestMaskedDirPaths .other))
    , ("masked_files", strArr guestMaskedFilePaths)
    , ("readonly_paths", strArr guestReadonlyPaths)
    , ("default_device_cgroups", .arr (guestDefaultDeviceCgroups.map deviceCgroupJson).toArray)
    , ("system_mounts", .arr (systemMounts.map mountJson).toArray)
    , ("tun_device", deviceJson tunDevice)
    , ("fuse_device", deviceJson fuseDevice)
    , ("sandbox_spec", ociSpecJson buildSandbox) ]
  let gpuConsts := Json.mkObj
    [ ("label_key", .str nvidiaGPULabelKey)
    , ("attr_key", .str attrNvidiaGPUCount)
    , ("all_sel_ops", .arr (allSelOps.map fun op =>
        Json.mkObj [("symbol", .str op.symbol), ("requires_key", .bool op.requiresKey)]).toArray) ]
  String.intercalate "\n"
    [ "{"
    , "  \"schema_version\": 1,"
    , "  \"all_capabilities\": " ++ (strArr allCapabilities).compress ++ ","
    , "  \"all_cap_short_names\": " ++ (strArr allCapShortNames).compress ++ ","
    , "  \"default_cap_names\": " ++ (strArr defaultCapNames).compress ++ ","
    , "  \"allowed_add_cap_names\": " ++ (strArr allowedAddCapNames).compress ++ ","
    , "  \"cap_validation_cases\": " ++ renderArray capValidationCasesJson ++ ","
    , "  \"resolve_cap_cases\": " ++ renderArray resolveCapCasesJson ++ ","
    , "  \"known_gates\": " ++ renderArray knownGatesJson ++ ","
    , "  \"parse_gate_cases\": " ++ renderArray parseGateCasesJson ++ ","
    , "  \"template_admission_cases\": " ++ renderArray templateAdmissionCasesJson ++ ","
    , "  \"worker_check_cases\": " ++ renderArray workerCheckCasesJson ++ ","
    , "  \"actor_dirs\": " ++ (actorDirsJson fixtureDirs).compress ++ ","
    , "  \"oci_constants\": " ++ ociConsts.compress ++ ","
    , "  \"build_cases\": " ++ renderArray buildCasesJson ++ ","
    , "  \"shape_gvisor_cases\": " ++ renderArray shapeGVisorCasesJson ++ ","
    , "  \"shape_microvm_cases\": " ++ renderArray shapeMicroVMCasesJson ++ ","
    , "  \"gpu_constants\": " ++ gpuConsts.compress ++ ","
    , "  \"gpu_count_cases\": " ++ renderArray gpuCountCasesJson ++ ","
    , "  \"gpu_opt_in_cases\": " ++ renderArray gpuOptInCasesJson ++ ","
    , "  \"gpu_policy_cases\": " ++ renderArray gpuPolicyCasesJson
    , "}"
    , "" ]

end Cli.Privilege
