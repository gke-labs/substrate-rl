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

import SubstrateFormal.Privilege.PrivilegeProofs

/-!
# Privilege gates, OCI spec shaping, and GPU opt-in specification

FORK-ONLY(substrate-rl): theorem surface for `PrivilegeModel.lean`. Every
theorem is a one-line delegation to `SubstrateFormal.Privilege.Proofs`.
-/

namespace SubstrateFormal.Privilege.Spec

/-! ## 1. Capabilities -/

/-- `allCaps` holds all 41 Linux capabilities (bits 0 through 40). -/
theorem allCaps_length : allCaps.length = 41 :=
  Proofs.allCaps_length

/-- `allCaps` is ordered by Linux capability bit index 0..40. -/
theorem allCaps_bits : allCaps.map Capability.bit = List.range 41 :=
  Proofs.allCaps_bits

/-- Every `Capability` constructor appears in `allCaps`. -/
theorem allCaps_complete (c : Capability) : c ∈ allCaps :=
  Proofs.allCaps_complete c

/-- `allCaps` contains no duplicate constructors. -/
theorem allCaps_nodup : allCaps.Nodup :=
  Proofs.allCaps_nodup

/-- Unprefixed capability names uniquely identify each `Capability`. -/
theorem cap_shortName_injective (c1 c2 : Capability)
    (h : c1.shortName = c2.shortName) : c1 = c2 :=
  Proofs.cap_shortName_injective c1 c2 h

/-- OCI `CAP_`-prefixed names uniquely identify each `Capability`. -/
theorem cap_ociName_injective (c1 c2 : Capability)
    (h : c1.ociName = c2.ociName) : c1 = c2 :=
  Proofs.cap_ociName_injective c1 c2 h

/-- `allCapabilities` contains 41 OCI capability strings. -/
theorem allCapabilities_length : allCapabilities.length = 41 :=
  Proofs.allCapabilities_length

/-- Every `Capability`'s OCI name appears in `allCapabilities`. -/
theorem allCapabilities_complete (c : Capability) : c.ociName ∈ allCapabilities :=
  Proofs.allCapabilities_complete c

/-- `allCapabilities` contains no duplicate strings. -/
theorem allCapabilities_nodup : allCapabilities.Nodup :=
  Proofs.allCapabilities_nodup

/-- Every default capability belongs to `allowedAddCaps`. -/
theorem defaultCaps_subset_allowedAdd (c : Capability)
    (h : c ∈ defaultCaps) : c ∈ allowedAddCaps :=
  Proofs.defaultCaps_subset_allowedAdd c h

/-- `allowedAddCaps` excludes `NET_ADMIN`, `NET_RAW`, `MKNOD`, `SYS_ADMIN`,
    `SYS_PTRACE`, and `validAddCap` rejects `"ALL"`. -/
theorem allowedAddCaps_excludes_elevated :
    Capability.netAdmin ∉ allowedAddCaps
      ∧ Capability.netRaw ∉ allowedAddCaps
      ∧ Capability.mknod ∉ allowedAddCaps
      ∧ Capability.sysAdmin ∉ allowedAddCaps
      ∧ Capability.sysPtrace ∉ allowedAddCaps
      ∧ validAddCap "ALL" = false :=
  Proofs.allowedAddCaps_excludes_elevated

/-- `resolveCapabilities` emits no duplicate capability strings. -/
theorem resolveCapabilities_nodup (adj : Option CapAdjust) :
    (resolveCapabilities adj).Nodup :=
  Proofs.resolveCapabilities_nodup adj

/-- Valid capability adjustments resolve strictly within `allowedAddOciNames`. -/
theorem resolveCapabilities_subset_allowedAdd (adj : Option CapAdjust)
    (hvalid : ∀ a, adj = some a → validCapabilities a = true)
    (s : String) (hs : s ∈ resolveCapabilities adj) : s ∈ allowedAddOciNames :=
  Proofs.resolveCapabilities_subset_allowedAdd adj hvalid s hs

/-- Dropping `"ALL"` clears the default set so only `add` entries remain. -/
theorem resolveCapabilities_drop_all (a : CapAdjust) (hall : "ALL" ∈ a.drop) (s : String) :
    s ∈ resolveCapabilities (some a) ↔ ∃ c, c ∈ a.add ∧ s = "CAP_" ++ c :=
  Proofs.resolveCapabilities_drop_all a hall s

/-- Drop runs before add: a capability in `add` is always granted. -/
theorem resolveCapabilities_add_wins_over_drop (a : CapAdjust) (c : String)
    (hc : c ∈ a.add) : ("CAP_" ++ c) ∈ resolveCapabilities (some a) :=
  Proofs.resolveCapabilities_add_wins_over_drop a c hc

/-- A dropped capability that is not re-added is absent from the result. -/
theorem resolveCapabilities_drop_removes_default (a : CapAdjust) (c : String)
    (hd : c ∈ a.drop) (hna : c ∉ a.add) :
    ("CAP_" ++ c) ∉ resolveCapabilities (some a) :=
  Proofs.resolveCapabilities_drop_removes_default a c hd hna

/-! ## 2. Preview gates -/

/-- `allGates` holds all 11 declared preview gates. -/
theorem allGates_length : allGates.length = 11 :=
  Proofs.allGates_length

/-- Every `Gate` constructor appears in `allGates`. -/
theorem allGates_complete (g : Gate) : g ∈ allGates :=
  Proofs.allGates_complete g

/-- `allGates` contains no duplicates. -/
theorem allGates_nodup : allGates.Nodup :=
  Proofs.allGates_nodup

/-- `allGateNames` contains no duplicate strings. -/
theorem allGateNames_nodup : allGateNames.Nodup :=
  Proofs.allGateNames_nodup

/-- Passing no `--preview` values disables every gate. -/
theorem parseGates_empty : parseGates [] = .ok [] :=
  Proofs.parseGates_empty

/-- Any unknown token (including `""`, `"-Gate"`, or wrong case) fails `parseGates`,
    even alongside `"ALL"`. -/
theorem parseGates_rejects_unknown (vals : List String) (v : String)
    (hv : v ∈ vals) (hbad : isValidGateToken v = false) :
    ∃ msg, parseGates vals = .error msg :=
  Proofs.parseGates_rejects_unknown vals v hv hbad

/-- When `parseGates` succeeds on a list containing `"ALL"`, every gate is enabled. -/
theorem parseGates_all_enables_every_gate (vals : List String) (out : List Gate)
    (hall : "ALL" ∈ vals) (hok : parseGates vals = .ok out) : out = allGates :=
  Proofs.parseGates_all_enables_every_gate vals out hall hok

/-- `gateIsEnabledFor` returns `false` whenever the request opted out. -/
theorem gateIsEnabledFor_optOut_false (enabled : List Gate) (name : String) :
    gateIsEnabledFor enabled true name = false :=
  Proofs.gateIsEnabledFor_optOut_false enabled name

/-- `gateIsEnabled` returns `false` for any undeclared gate name. -/
theorem gateIsEnabled_unknown_false (enabled : List Gate) (name : String)
    (hunk : Gate.ofName? name = none) : gateIsEnabled enabled name = false :=
  Proofs.gateIsEnabled_unknown_false enabled name hunk

/-! ## 3. Admission, worker checks, and gate monotonicity -/

/-- gVisor rejects any privileged container with `failedPrecondition` on both
    `run` and `restore`. -/
theorem gvisor_rejects_privileged_worker (op : LifecycleOp)
    (cs : List WorkerContainer) (c : WorkerContainer)
    (hc : c ∈ cs) (hp : c.privileged = true) :
    workerCheck .gvisor op cs = .failedPrecondition ∧ workerAllows .gvisor op cs = false :=
  Proofs.gvisor_rejects_privileged_worker op cs c hc hp

/-- End-to-end, gVisor never accepts a privileged container under any gate set,
    opt-out flag, or lifecycle operation. -/
theorem gvisor_rejects_privileged_endToEnd (g : GateSet) (optOut : Bool)
    (op : LifecycleOp) (cs : List ContainerSecurity) (c : ContainerSecurity)
    (hc : c ∈ cs) (hp : c.privileged = true) :
    endToEndAllows g optOut .gvisor op cs = false :=
  Proofs.gvisor_rejects_privileged_endToEnd g optOut op cs c hc hp

/-- Worker privilege checks are identical on `run` and `restore` for all runtimes. -/
theorem workerCheck_run_restore_parity (rt : RuntimeClass) (cs : List WorkerContainer) :
    workerCheck rt .run cs = workerCheck rt .restore cs :=
  Proofs.workerCheck_run_restore_parity rt cs

/-- Template admission rejects `privileged` when `containers.length ≥ 2`. -/
theorem multi_container_rejects_privileged_template (g : GateSet) (optOut : Bool)
    (cs : List ContainerSecurity) (c : ContainerSecurity)
    (hlen : 2 ≤ cs.length) (hc : c ∈ cs) (hp : c.privileged = true) :
    allowsTemplate g optOut cs = false :=
  Proofs.multi_container_rejects_privileged_template g optOut cs c hlen hc hp

/-- Template admission rejects `PROC_MOUNT_TYPE_UNMASKED` when `containers.length ≥ 2`. -/
theorem multi_container_rejects_unmasked_template (g : GateSet) (optOut : Bool)
    (cs : List ContainerSecurity) (c : ContainerSecurity)
    (hlen : 2 ≤ cs.length) (hc : c ∈ cs) (hpm : c.procMount = procMountUnmasked) :
    allowsTemplate g optOut cs = false :=
  Proofs.multi_container_rejects_unmasked_template g optOut cs c hlen hc hpm

/-- Every worker runtime rejects `privileged` when `containers.length ≥ 2` on
    both `run` and `restore`. -/
theorem multi_container_rejects_privileged_worker (rt : RuntimeClass) (op : LifecycleOp)
    (cs : List WorkerContainer) (c : WorkerContainer)
    (hlen : 2 ≤ cs.length) (hc : c ∈ cs) (hp : c.privileged = true) :
    workerAllows rt op cs = false :=
  Proofs.multi_container_rejects_privileged_worker rt op cs c hlen hc hp

/-- microVM and Firecracker workers reject `unmaskedProcMount` with
    `invalidArgument` when `containers.length ≥ 2` on both `run` and `restore`. -/
theorem multi_container_rejects_unmasked_vm_worker (rt : RuntimeClass) (op : LifecycleOp)
    (cs : List WorkerContainer) (c : WorkerContainer)
    (hrt : rt = .microvm ∨ rt = .firecracker)
    (hlen : 2 ≤ cs.length) (hc : c ∈ cs) (hu : c.unmaskedProcMount = true) :
    workerCheck rt op cs = .invalidArgument ∧ workerAllows rt op cs = false :=
  Proofs.multi_container_rejects_unmasked_vm_worker rt op cs c hrt hlen hc hu

/-- End-to-end, no runtime accepts a multi-container actor with `privileged` or
    `PROC_MOUNT_TYPE_UNMASKED`. -/
theorem multi_container_rejects_privileged_or_unmasked_endToEnd
    (g : GateSet) (optOut : Bool) (rt : RuntimeClass) (op : LifecycleOp)
    (cs : List ContainerSecurity) (c : ContainerSecurity)
    (hlen : 2 ≤ cs.length) (hc : c ∈ cs)
    (hpu : c.privileged = true ∨ c.procMount = procMountUnmasked) :
    endToEndAllows g optOut rt op cs = false :=
  Proofs.multi_container_rejects_privileged_or_unmasked_endToEnd g optOut rt op cs c hlen hc hpu

/-- `privileged` combined with any non-nil `capabilities` (including empty) is
    rejected by template admission. -/
theorem privileged_with_capabilities_rejected (g : GateSet) (optOut : Bool)
    (cs : List ContainerSecurity) (c : ContainerSecurity) (adj : CapAdjust)
    (hc : c ∈ cs) (hp : c.privileged = true) (hcaps : c.capabilities = some adj) :
    allowsTemplate g optOut cs = false :=
  Proofs.privileged_with_capabilities_rejected g optOut cs c adj hc hp hcaps

/-- Accepting a `privileged` container requires `PrivilegedContainers` enabled
    and the client not opted out. -/
theorem privileged_requires_gate_and_optIn (g : GateSet) (optOut : Bool)
    (cs : List ContainerSecurity) (c : ContainerSecurity)
    (hok : allowsTemplate g optOut cs = true) (hc : c ∈ cs) (hp : c.privileged = true) :
    g.privilegedContainers = true ∧ optOut = false :=
  Proofs.privileged_requires_gate_and_optIn g optOut cs c hok hc hp

/-- Accepting any non-zero `proc_mount` (including `DEFAULT` = 1) requires
    `UnmaskedProcMount` enabled and the client not opted out. -/
theorem nonzero_procMount_requires_gate_and_optIn (g : GateSet) (optOut : Bool)
    (cs : List ContainerSecurity) (c : ContainerSecurity)
    (hok : allowsTemplate g optOut cs = true) (hc : c ∈ cs)
    (hpm : c.procMount ≠ procMountUnspecified) :
    g.unmaskedProcMount = true ∧ optOut = false :=
  Proofs.nonzero_procMount_requires_gate_and_optIn g optOut cs c hok hc hpm

/-- Gate monotonicity for template admission: `g1 ⊆ g2` preserves acceptance. -/
theorem allowsTemplate_mono (g1 g2 : GateSet) (optOut : Bool) (cs : List ContainerSecurity)
    (hsub : g1.subset g2) (h : allowsTemplate g1 optOut cs = true) :
    allowsTemplate g2 optOut cs = true :=
  Proofs.allowsTemplate_mono g1 g2 optOut cs hsub h

/-- Gate monotonicity for end-to-end acceptance across all runtimes and ops. -/
theorem endToEndAllows_mono (g1 g2 : GateSet) (optOut : Bool)
    (rt : RuntimeClass) (op : LifecycleOp) (cs : List ContainerSecurity)
    (hsub : g1.subset g2) (h : endToEndAllows g1 optOut rt op cs = true) :
    endToEndAllows g2 optOut rt op cs = true :=
  Proofs.endToEndAllows_mono g1 g2 optOut rt op cs hsub h

/-- Any template accepted when opted out is also accepted when opted in. -/
theorem allowsTemplate_optOut_mono (g : GateSet) (cs : List ContainerSecurity)
    (h : allowsTemplate g true cs = true) : allowsTemplate g false cs = true :=
  Proofs.allowsTemplate_optOut_mono g cs h

/-- Gate monotonicity for gVisor worker GPU support enablement. -/
theorem gpuSupportEnabled_mono (g1 g2 : GateSet) (n : Nat)
    (hsub : g1.subset g2) (h : gpuSupportEnabled g1 n = true) :
    gpuSupportEnabled g2 n = true :=
  Proofs.gpuSupportEnabled_mono g1 g2 n hsub h

/-- Gate monotonicity for `WorkerPool` NVIDIA driver-root forwarding. -/
theorem gpuPoolForwardsDriverRoot_mono (g1 g2 : GateSet)
    (root cls : String) (lim : Int)
    (hsub : g1.subset g2)
    (h : gpuPoolForwardsDriverRoot g1 root cls lim = true) :
    gpuPoolForwardsDriverRoot g2 root cls lim = true :=
  Proofs.gpuPoolForwardsDriverRoot_mono g1 g2 root cls lim hsub h

/-- When GPU support is enabled, `gpuActorLimit` is at most 1. -/
theorem gpuActorLimit_enabled_le_one (configured : Int) :
    gpuActorLimit true configured ≤ 1 :=
  Proofs.gpuActorLimit_enabled_le_one configured

/-- `gpuActorLimit` keeps 0 as 0 and leaves `configured` unchanged when disabled. -/
theorem gpuActorLimit_zero_and_disabled :
    gpuActorLimit true 0 = 0 ∧ ∀ configured, gpuActorLimit false configured = configured :=
  Proofs.gpuActorLimit_zero_and_disabled

/-! ## 4. OCI spec shaping -/

/-- `buildSpec` always produces empty `Inheritable` and `Ambient` capabilities. -/
theorem buildSpec_empty_inh_amb (inp : BuildInput) : (buildSpec inp).capsEmptyInhAmb :=
  Proofs.buildSpec_empty_inh_amb inp

/-- `buildSandbox` has no process, so `Inheritable` and `Ambient` are empty. -/
theorem buildSandbox_empty_inh_amb : buildSandbox.capsEmptyInhAmb :=
  Proofs.buildSandbox_empty_inh_amb

/-- `shapePrivileged` clears `Inheritable` and `Ambient` for every input spec
    (CVE-2022-24769). -/
theorem shapePrivileged_clears_inh_amb (spec : OciSpec) :
    (shapePrivileged spec).capsEmptyInhAmb :=
  Proofs.shapePrivileged_clears_inh_amb spec

/-- Privileged `shapeMicroVM` clears `Inheritable` and `Ambient` for every input spec. -/
theorem shapeMicroVM_privileged_clears_inh_amb (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (hp : o.privileged = true) (hok : shapeMicroVM arch spec o = .ok out) :
    out.capsEmptyInhAmb :=
  Proofs.shapeMicroVM_privileged_clears_inh_amb arch spec o out hp hok

/-- `shapeGVisor` leaves `process` untouched and thus preserves empty
    `Inheritable` and `Ambient` capabilities. -/
theorem shapeGVisor_preserves_process_and_inh_amb (spec : OciSpec) (o : GVisorOptions) :
    (shapeGVisor spec o).process = spec.process
      ∧ (spec.capsEmptyInhAmb → (shapeGVisor spec o).capsEmptyInhAmb) :=
  Proofs.shapeGVisor_preserves_process_and_inh_amb spec o

/-- Non-privileged `shapeMicroVM` leaves `process` untouched. -/
theorem shapeMicroVM_nonpriv_preserves_process (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (hp : o.privileged = false) (hok : shapeMicroVM arch spec o = .ok out) :
    out.process = spec.process :=
  Proofs.shapeMicroVM_nonpriv_preserves_process arch spec o out hp hok

/-- `shapeMicroVM` preserves empty `Inheritable` and `Ambient` for all options. -/
theorem shapeMicroVM_preserves_empty_inh_amb (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (he : spec.capsEmptyInhAmb) (hok : shapeMicroVM arch spec o = .ok out) :
    out.capsEmptyInhAmb :=
  Proofs.shapeMicroVM_preserves_empty_inh_amb arch spec o out he hok

/-- `shapeFirecracker` preserves empty `Inheritable` and `Ambient` for all options. -/
theorem shapeFirecracker_preserves_empty_inh_amb (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (he : spec.capsEmptyInhAmb) (hok : shapeFirecracker arch spec o = .ok out) :
    out.capsEmptyInhAmb :=
  Proofs.shapeFirecracker_preserves_empty_inh_amb arch spec o out he hok

/-- Every spec built by `buildSpec` has empty `Inheritable` and `Ambient` after
    gVisor, microVM, or Firecracker shaping under all options and architectures. -/
theorem built_spec_shaped_empty_inh_amb (inp : BuildInput) (go : GVisorOptions)
    (arch : Arch) (mo : MicroVMOptions) :
    (shapeGVisor (buildSpec inp) go).capsEmptyInhAmb
      ∧ (∀ out, shapeMicroVM arch (buildSpec inp) mo = .ok out → out.capsEmptyInhAmb)
      ∧ (∀ out, shapeFirecracker arch (buildSpec inp) mo = .ok out → out.capsEmptyInhAmb) :=
  Proofs.built_spec_shaped_empty_inh_amb inp go arch mo

/-- Factual property (see `_fork/formal/threat-model-gaps.md`):
    `shapeRootlessEngine` unconditionally adds `/dev/net/tun` (mode 0666) to
    every non-privileged microVM spec even when `unmaskedProcMount = false`,
    and `guestDefaultDeviceCgroups` allows `c 10:200 rwm`. -/
theorem shapeRootlessEngine_unconditional_tun (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (hp : o.privileged = false) :
    tunDevice ∈ (shapeRootlessEngine arch spec o).devices
      ∧ tunCgroupRule ∈ guestDefaultDeviceCgroups :=
  Proofs.shapeRootlessEngine_unconditional_tun arch spec o hp

/-- Every spec produced by `shapeMicroVM` contains `/dev/net/tun` regardless of
    `privileged`, `unmaskedProcMount`, or `arch`. -/
theorem shapeMicroVM_always_adds_tun (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec) (hok : shapeMicroVM arch spec o = .ok out) :
    tunDevice ∈ out.devices :=
  Proofs.shapeMicroVM_always_adds_tun arch spec o out hok

/-- Non-privileged `shapeMicroVM` with `unmaskedProcMount = false` retains the
    full non-empty masked and read-only path lists and the `/sys/firmware` mask. -/
theorem shapeMicroVM_nonpriv_default_keeps_masks (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (hp : o.privileged = false) (hu : o.unmaskedProcMount = false)
    (hok : shapeMicroVM arch spec o = .ok out) :
    out.maskedPaths = guestMaskedFilePaths
      ∧ out.maskedPaths ≠ []
      ∧ out.readonlyPaths = guestReadonlyPaths
      ∧ out.readonlyPaths ≠ []
      ∧ maskedDirMount "/sys/firmware" ∈ out.mounts :=
  Proofs.shapeMicroVM_nonpriv_default_keeps_masks arch spec o out hp hu hok

/-- Non-privileged `shapeFirecracker` with `unmaskedProcMount = false` keeps
    all masked/read-only file paths and `/sys/firmware`, while dropping `/proc/acpi`. -/
theorem shapeFirecracker_nonpriv_default_keeps_masks (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (hp : o.privileged = false) (hu : o.unmaskedProcMount = false)
    (hok : shapeFirecracker arch spec o = .ok out) :
    out.maskedPaths = guestMaskedFilePaths
      ∧ out.maskedPaths ≠ []
      ∧ out.readonlyPaths = guestReadonlyPaths
      ∧ out.readonlyPaths ≠ []
      ∧ maskedDirMount "/sys/firmware" ∈ out.mounts
      ∧ ∀ m ∈ out.mounts, m.destination ≠ "/proc/acpi" :=
  Proofs.shapeFirecracker_nonpriv_default_keeps_masks arch spec o out hp hu hok

/-- `shapeMicroVM` wipes `maskedPaths` if and only if `privileged` or
    `unmaskedProcMount` is enabled. -/
theorem shapeMicroVM_masks_wiped_iff (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec) (hok : shapeMicroVM arch spec o = .ok out) :
    out.maskedPaths = [] ↔ o.privileged = true ∨ o.unmaskedProcMount = true :=
  Proofs.shapeMicroVM_masks_wiped_iff arch spec o out hok

/-- Non-privileged `shapeMicroVM` never introduces `fuseDevice`. -/
theorem shapeMicroVM_nonpriv_no_fuse (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (hp : o.privileged = false) (hnf : fuseDevice ∉ spec.devices)
    (hok : shapeMicroVM arch spec o = .ok out) : fuseDevice ∉ out.devices :=
  Proofs.shapeMicroVM_nonpriv_no_fuse arch spec o out hp hnf hok

/-- Non-privileged `shapeMicroVM` keeps any non-bind `/sys` mount (including its
    `ro` option) unchanged. -/
theorem shapeMicroVM_nonpriv_preserves_sys_ro (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec) (m : Mount)
    (hp : o.privileged = false) (hok : shapeMicroVM arch spec o = .ok out)
    (hm : m ∈ spec.mounts) (hdest : m.destination = "/sys") (hnb : m.mtype ≠ "bind") :
    m ∈ out.mounts :=
  Proofs.shapeMicroVM_nonpriv_preserves_sys_ro arch spec o out m hp hok hm hdest hnb

/-- Non-privileged `shapeMicroVM` with `unmaskedProcMount = true` clears masked
    and read-only paths, appends `cgroup2RoMount`, and never introduces
    `cgroup2RwMount`. -/
theorem shapeMicroVM_nonpriv_unmasked_cgroup_ro (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (hp : o.privileged = false) (hu : o.unmaskedProcMount = true)
    (hnrw : cgroup2RwMount ∉ spec.mounts)
    (hok : shapeMicroVM arch spec o = .ok out) :
    cgroup2RoMount ∈ out.mounts
      ∧ cgroup2RwMount ∉ out.mounts
      ∧ out.maskedPaths = []
      ∧ out.readonlyPaths = [] :=
  Proofs.shapeMicroVM_nonpriv_unmasked_cgroup_ro arch spec o out hp hu hnrw hok

/-- Privileged `shapeMicroVM` clears masks, strips `ro` from `/sys`, mounts
    `/sys/fs/cgroup` `rw`, adds `/dev/net/tun` and `/dev/fuse`, allows all
    devices, and grants `privilegedCaps` whenever `process` is present. -/
theorem shapeMicroVM_privileged_contract (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (hp : o.privileged = true) (hok : shapeMicroVM arch spec o = .ok out) :
    out.maskedPaths = []
      ∧ out.readonlyPaths = []
      ∧ cgroup2RwMount ∈ out.mounts
      ∧ tunDevice ∈ out.devices
      ∧ fuseDevice ∈ out.devices
      ∧ out.deviceCgroups = [allowAllCgroupRule]
      ∧ (∀ m ∈ out.mounts, m.destination = "/sys" → "ro" ∉ m.options)
      ∧ (∀ p, spec.process = some p → out.process = some ⟨some privilegedCaps⟩) :=
  Proofs.shapeMicroVM_privileged_contract arch spec o out hp hok

/-- `shapeGVisor` drops `/dev`, `/dev/pts`, and `mqueue` mounts and removes
    `strictatime` from every remaining mount. -/
theorem shapeGVisor_drops_mounts_and_strictatime (spec : OciSpec) (o : GVisorOptions)
    (m : Mount) (hm : m ∈ (shapeGVisor spec o).mounts) :
    isDroppedGVisorMount m = false ∧ "strictatime" ∉ m.options :=
  Proofs.shapeGVisor_drops_mounts_and_strictatime spec o m hm

/-- `shapeGVisor` is idempotent on all modeled `OciSpec` fields. -/
theorem shapeGVisor_idempotent (spec : OciSpec) (o : GVisorOptions) :
    shapeGVisor (shapeGVisor spec o) o = shapeGVisor spec o :=
  Proofs.shapeGVisor_idempotent spec o

/-- Every bind mount created by `buildSpec` carries `nodev`. -/
theorem buildSpec_binds_have_nodev (inp : BuildInput) (m : Mount)
    (hm : m ∈ (buildSpec inp).mounts) (hbt : m.mtype = "bind") :
    "nodev" ∈ m.options :=
  Proofs.buildSpec_binds_have_nodev inp m hm hbt

/-- `shapeGVisor` preserves `nodev` on every bind mount. -/
theorem shapeGVisor_preserves_bind_nodev (spec : OciSpec) (o : GVisorOptions)
    (h : ∀ m ∈ spec.mounts, m.mtype = "bind" → "nodev" ∈ m.options)
    (m : Mount) (hm : m ∈ (shapeGVisor spec o).mounts) (hbt : m.mtype = "bind") :
    "nodev" ∈ m.options :=
  Proofs.shapeGVisor_preserves_bind_nodev spec o h m hm hbt

/-- `shapeMicroVM` preserves `nodev` on every bind mount under all options. -/
theorem shapeMicroVM_preserves_bind_nodev (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (hok : shapeMicroVM arch spec o = .ok out)
    (h : ∀ m ∈ spec.mounts, m.mtype = "bind" → "nodev" ∈ m.options)
    (m : Mount) (hm : m ∈ out.mounts) (hbt : m.mtype = "bind") :
    "nodev" ∈ m.options :=
  Proofs.shapeMicroVM_preserves_bind_nodev arch spec o out hok h m hm hbt

/-- `shapeMicroVM` preserves `ro` on every bind mount whose destination is not `/sys`. -/
theorem shapeMicroVM_preserves_bind_ro_non_sys (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec) (dest : String)
    (hnsys : dest ≠ "/sys")
    (hok : shapeMicroVM arch spec o = .ok out)
    (h : ∀ m ∈ spec.mounts, m.mtype = "bind" → m.destination = dest → "ro" ∈ m.options)
    (m : Mount) (hm : m ∈ out.mounts) (hbt : m.mtype = "bind") (hd : m.destination = dest) :
    "ro" ∈ m.options :=
  Proofs.shapeMicroVM_preserves_bind_ro_non_sys arch spec o out dest hnsys hok h m hm hbt hd

/-- `shapeMicroVM` always succeeds on a `buildSpec` with no volume mounts. -/
theorem shapeMicroVM_buildSpec_no_binds_ok (dirs : ActorDirs) (cname : String)
    (caps : List String) (arch : Arch) (o : MicroVMOptions) :
    ∃ out, shapeMicroVM arch (buildSpec ⟨dirs, cname, caps, [], [], [], []⟩) o = .ok out :=
  Proofs.shapeMicroVM_buildSpec_no_binds_ok dirs cname caps arch o

/-- `shapeMicroVM` always succeeds on `buildSandbox` with empty `Inheritable` and `Ambient`. -/
theorem shapeMicroVM_buildSandbox_ok (arch : Arch) (o : MicroVMOptions) :
    ∃ out, shapeMicroVM arch buildSandbox o = .ok out ∧ out.capsEmptyInhAmb :=
  Proofs.shapeMicroVM_buildSandbox_ok arch o

/-! ## 5. GPU worker opt-in -/

/-- `allSelOps` holds all 9 Kubernetes `selection.Operator` values. -/
theorem allSelOps_length : allSelOps.length = 9 :=
  Proofs.allSelOps_length

/-- Every `SelOp` constructor appears in `allSelOps`. -/
theorem allSelOps_complete (op : SelOp) : op ∈ allSelOps :=
  Proofs.allSelOps_complete op

/-- `allSelOps` contains no duplicates. -/
theorem allSelOps_nodup : allSelOps.Nodup :=
  Proofs.allSelOps_nodup

/-- Every worker flagged as GPU by `current` is also flagged by `strict`. -/
theorem isGPUWorker_current_implies_strict (w : GPUWorker)
    (h : isGPUWorker .current w = true) : isGPUWorker .strict w = true :=
  Proofs.isGPUWorker_current_implies_strict w h

/-- Under `strict`, any default-runtime `nvidia_gpu_count` not parsing to 0
    flags the worker as a GPU worker. -/
theorem isGPUWorker_strict_of_default_nonzero_or_malformed
    (w : GPUWorker) (cls : SandboxClassRuntimes) (a : Attr)
    (hcls : cls ∈ w.classes) (ha : a ∈ cls.defaultAttrs)
    (hk : a.key = attrNvidiaGPUCount) (hv : parseGoInt64 a.value ≠ some 0) :
    isGPUWorker .strict w = true :=
  Proofs.isGPUWorker_strict_of_default_nonzero_or_malformed w cls a hcls ha hk hv

/-- Under `strict`, any `RestorableRuntimes` `nvidia_gpu_count` not parsing to 0
    flags the worker as a GPU worker. -/
theorem isGPUWorker_strict_of_restorable_nonzero_or_malformed
    (w : GPUWorker) (cls : SandboxClassRuntimes) (rt : List Attr) (a : Attr)
    (hcls : cls ∈ w.classes) (hrt : rt ∈ cls.restorableAttrs) (ha : a ∈ rt)
    (hk : a.key = attrNvidiaGPUCount) (hv : parseGoInt64 a.value ≠ some 0) :
    isGPUWorker .strict w = true :=
  Proofs.isGPUWorker_strict_of_restorable_nonzero_or_malformed w cls rt a hcls hrt ha hk hv

/-- Under `strict`, any negative `nvidia_gpu_count` in default or restorable
    runtimes flags the worker as a GPU worker. -/
theorem isGPUWorker_strict_of_negative
    (w : GPUWorker) (cls : SandboxClassRuntimes) (a : Attr) (n : Int)
    (hcls : cls ∈ w.classes)
    (ha : a ∈ cls.defaultAttrs ∨ ∃ rt ∈ cls.restorableAttrs, a ∈ rt)
    (hk : a.key = attrNvidiaGPUCount)
    (hp : parseGoInt64 a.value = some n) (hneg : n < 0) :
    isGPUWorker .strict w = true :=
  Proofs.isGPUWorker_strict_of_negative w cls a n hcls ha hk hp hneg

/-- Under `strict`, any malformed (unparseable) `nvidia_gpu_count` in default or
    restorable runtimes flags the worker as a GPU worker. -/
theorem isGPUWorker_strict_of_malformed
    (w : GPUWorker) (cls : SandboxClassRuntimes) (a : Attr)
    (hcls : cls ∈ w.classes)
    (ha : a ∈ cls.defaultAttrs ∨ ∃ rt ∈ cls.restorableAttrs, a ∈ rt)
    (hk : a.key = attrNvidiaGPUCount) (hp : parseGoInt64 a.value = none) :
    isGPUWorker .strict w = true :=
  Proofs.isGPUWorker_strict_of_malformed w cls a hcls ha hk hp

/-- `NotIn`, `NotEquals`, `DoesNotExist`, `GreaterThan`, and `LessThan` never
    count as opting in via `selectorRequiresKey`. -/
theorem selectorRequiresKey_non_optin_ops (items : List Requirement) (key : String)
    (h : ∀ r ∈ items, r.key = key →
      r.op = .notIn ∨ r.op = .notEquals ∨ r.op = .doesNotExist
        ∨ r.op = .greaterThan ∨ r.op = .lessThan) :
    selectorRequiresKey (.reqs items) key = false :=
  Proofs.selectorRequiresKey_non_optin_ops items key h

/-- Under `strict`, a non-opted-in actor is never placed on a GPU worker. -/
theorem strict_non_opted_in_never_on_gpu_worker (w : GPUWorker) (tmpl actor : Selector)
    (hgpu : isGPUWorker .strict w = true) (hno : actorOptedIn tmpl actor = false) :
    matchesGPUOptIn .strict w tmpl actor = false
      ∧ gpuEligible .strict w tmpl actor = false :=
  Proofs.strict_non_opted_in_never_on_gpu_worker w tmpl actor hgpu hno

/-- Under `strict`, selectors using only `NotIn`, `NotEquals`, `DoesNotExist`,
    `GreaterThan`, or `LessThan` on `rl.ate.dev/nvidia-gpu` never place an actor
    on a GPU worker. -/
theorem strict_negative_ops_never_on_gpu_worker (w : GPUWorker)
    (tItems aItems : List Requirement)
    (hgpu : isGPUWorker .strict w = true)
    (ht : ∀ r ∈ tItems, r.key = nvidiaGPULabelKey →
      r.op = .notIn ∨ r.op = .notEquals ∨ r.op = .doesNotExist
        ∨ r.op = .greaterThan ∨ r.op = .lessThan)
    (ha : ∀ r ∈ aItems, r.key = nvidiaGPULabelKey →
      r.op = .notIn ∨ r.op = .notEquals ∨ r.op = .doesNotExist
        ∨ r.op = .greaterThan ∨ r.op = .lessThan) :
    gpuEligible .strict w (.reqs tItems) (.reqs aItems) = false :=
  Proofs.strict_negative_ops_never_on_gpu_worker w tItems aItems hgpu ht ha

/-- Soundness of `selectorRequiresKey`: any label set matched by a selector that
    requires `key` actually carries `key`. -/
theorem selectorRequiresKey_sound (sel : Selector) (key : String)
    (lbls : List (String × String))
    (hreq : selectorRequiresKey sel key = true)
    (hmatch : selectorMatches sel lbls = true) :
    hasKey lbls key = true :=
  Proofs.selectorRequiresKey_sound sel key lbls hreq hmatch

/-- An opted-in actor is never placed on a worker lacking `rl.ate.dev/nvidia-gpu`. -/
theorem opted_in_never_on_unlabeled_worker (mode : GPUMode) (w : GPUWorker)
    (tmpl actor : Selector)
    (hopt : actorOptedIn tmpl actor = true)
    (hunl : hasKey w.labels nvidiaGPULabelKey = false) :
    gpuEligible mode w tmpl actor = false :=
  Proofs.opted_in_never_on_unlabeled_worker mode w tmpl actor hopt hunl

/-- Under `strict`, an unlabeled GPU worker never accepts any actor. -/
theorem strict_unlabeled_gpu_worker_rejects_all (w : GPUWorker) (tmpl actor : Selector)
    (hgpu : isGPUWorker .strict w = true)
    (hunl : hasKey w.labels nvidiaGPULabelKey = false) :
    gpuEligible .strict w tmpl actor = false :=
  Proofs.strict_unlabeled_gpu_worker_rejects_all w tmpl actor hgpu hunl

/-- Every value returned by `parseGoInt64` lies in `[minInt64, maxInt64]`. -/
theorem parseGoInt64_bounds (s : String) (n : Int)
    (h : parseGoInt64 s = some n) : minInt64 ≤ n ∧ n ≤ maxInt64 :=
  Proofs.parseGoInt64_bounds s n h

/-! ## 6. Counterexamples and tight non-vacuity witnesses -/

/-- Negative GPU count counterexample (`cmd/ateapi/internal/scheduling/rl_bug_repro_test.go`):
    `nvidia_gpu_count = "-1"` with no restorable runtimes is missed by `current`
    and blocked by `strict`. -/
theorem counterexample_negative_gpu_count :
    let w : GPUWorker :=
      { classes := [⟨[⟨attrNvidiaGPUCount, "-1"⟩], []⟩]
      , labels := [(nvidiaGPULabelKey, "true")] }
    parseGoInt64 "-1" = some (-1)
      ∧ isGPUWorker .current w = false
      ∧ isGPUWorker .strict w = true
      ∧ gpuEligible .current w .absent .absent = true
      ∧ gpuEligible .strict w .absent .absent = false :=
  Proofs.counterexample_negative_gpu_count

/-- Restorable-runtime GPU count counterexample (`cmd/ateapi/internal/scheduling/rl_bug_repro_test.go`):
    `nvidia_gpu_count = "1"` only on a restorable runtime (default `"0"`) is
    missed by `current` and blocked by `strict`. -/
theorem counterexample_restorable_gpu_count :
    let w : GPUWorker :=
      { classes := [⟨[⟨attrNvidiaGPUCount, "0"⟩], [[⟨attrNvidiaGPUCount, "1"⟩]]⟩]
      , labels := [(nvidiaGPULabelKey, "true")] }
    isGPUWorker .current w = false
      ∧ isGPUWorker .strict w = true
      ∧ gpuEligible .current w .absent .absent = true
      ∧ gpuEligible .strict w .absent .absent = false :=
  Proofs.counterexample_restorable_gpu_count

/-- Strict shrinking and runtime split for `PrivilegedContainers`, plus
    rejection of empty non-nil `capabilities`. -/
theorem witness_privileged_gate_strict_and_runtime_split :
    let priv : ContainerSecurity := { privileged := true }
    let privEmptyCaps : ContainerSecurity := { privileged := true, capabilities := some ⟨[], []⟩ }
    let gOn : GateSet := ⟨true, false, false⟩
    let gOff : GateSet := ⟨false, false, false⟩
    endToEndAllows gOn false .microvm .run [priv] = true
      ∧ endToEndAllows gOn false .microvm .restore [priv] = true
      ∧ endToEndAllows gOn false .firecracker .run [priv] = true
      ∧ endToEndAllows gOn false .firecracker .restore [priv] = true
      ∧ endToEndAllows gOff false .microvm .run [priv] = false
      ∧ endToEndAllows gOn true .microvm .run [priv] = false
      ∧ endToEndAllows GateSet.all false .gvisor .run [priv] = false
      ∧ endToEndAllows GateSet.all false .gvisor .restore [priv] = false
      ∧ allowsTemplate GateSet.all false [privEmptyCaps] = false :=
  Proofs.witness_privileged_gate_strict_and_runtime_split

/-- Strict shrinking for `UnmaskedProcMount`, including `PROC_MOUNT_TYPE_DEFAULT`
    and combined `privileged` + `UNMASKED`. -/
theorem witness_unmasked_gate_strict_and_default_procMount :
    let unm : ContainerSecurity := { procMount := procMountUnmasked }
    let defPm : ContainerSecurity := { procMount := procMountDefault }
    let plain : ContainerSecurity := {}
    let both : ContainerSecurity := { privileged := true, procMount := procMountUnmasked }
    let gOn : GateSet := ⟨false, true, false⟩
    let gOff : GateSet := ⟨false, false, false⟩
    endToEndAllows gOn false .firecracker .run [unm] = true
      ∧ endToEndAllows gOff false .firecracker .run [unm] = false
      ∧ endToEndAllows gOn false .firecracker .run [unm, plain] = false
      ∧ allowsTemplate gOff false [defPm] = false
      ∧ allowsTemplate gOn false [defPm, plain] = true
      ∧ endToEndAllows ⟨true, true, false⟩ false .microvm .run [both] = true :=
  Proofs.witness_unmasked_gate_strict_and_default_procMount

/-- Strict shrinking and boundary behavior for `ActorGPUs`, `gpuActorLimit`, and
    `nvproxyCommand`. -/
theorem witness_actorGPUs_gate_strict :
    let gOn : GateSet := ⟨false, false, true⟩
    let gOff : GateSet := ⟨false, false, false⟩
    gpuSupportEnabled gOn 1 = true
      ∧ gpuSupportEnabled gOff 1 = false
      ∧ gpuSupportEnabled gOn 0 = false
      ∧ gpuPoolForwardsDriverRoot gOn "/usr/local/nvidia" "gvisor" 1 = true
      ∧ gpuPoolForwardsDriverRoot gOn "/usr/local/nvidia" "" 1 = true
      ∧ gpuPoolForwardsDriverRoot gOff "/usr/local/nvidia" "gvisor" 1 = false
      ∧ gpuPoolForwardsDriverRoot gOn "/usr/local/nvidia" "microvm" 1 = false
      ∧ gpuActorLimit true 8 = 1
      ∧ gpuActorLimit false 8 = 8
      ∧ nvproxyCommand "create" = true
      ∧ nvproxyCommand "restore" = true
      ∧ nvproxyCommand "delete" = false :=
  Proofs.witness_actorGPUs_gate_strict

/-- Positive GPU and non-GPU placement witnesses under `strict`. -/
theorem witness_gpu_placement_positive :
    let gpuW : GPUWorker :=
      { classes := [⟨[⟨attrNvidiaGPUCount, "1"⟩], []⟩]
      , labels := [(nvidiaGPULabelKey, "true"), ("region", "us")] }
    let zeroW : GPUWorker :=
      { classes := [⟨[⟨attrNvidiaGPUCount, "0"⟩, ⟨attrNvidiaGPUCount, "-0"⟩], []⟩]
      , labels := [("region", "us")] }
    let cpuW : GPUWorker :=
      { classes := [⟨[], []⟩], labels := [("region", "us")] }
    let optSel : Selector := .reqs [⟨nvidiaGPULabelKey, .equals, ["true"]⟩]
    let regionSel : Selector := .reqs [⟨"region", .equals, ["us"]⟩]
    gpuEligible .strict gpuW optSel .absent = true
      ∧ gpuEligible .strict gpuW regionSel optSel = true
      ∧ gpuEligible .strict zeroW regionSel .absent = true
      ∧ gpuEligible .strict cpuW .absent .absent = true :=
  Proofs.witness_gpu_placement_positive

/-- `GreaterThan` and `LessThan` match label `"1"` yet do not opt in to a GPU worker. -/
theorem witness_gpu_gt_lt_match_without_optin :
    let gpuW : GPUWorker :=
      { classes := [⟨[⟨attrNvidiaGPUCount, "1"⟩], []⟩]
      , labels := [(nvidiaGPULabelKey, "1")] }
    let gtSel : Selector := .reqs [⟨nvidiaGPULabelKey, .greaterThan, ["0"]⟩]
    let ltSel : Selector := .reqs [⟨nvidiaGPULabelKey, .lessThan, ["2"]⟩]
    selectorMatches gtSel gpuW.labels = true
      ∧ selectorMatches ltSel gpuW.labels = true
      ∧ selectorRequiresKey gtSel nvidiaGPULabelKey = false
      ∧ selectorRequiresKey ltSel nvidiaGPULabelKey = false
      ∧ gpuEligible .strict gpuW gtSel ltSel = false :=
  Proofs.witness_gpu_gt_lt_match_without_optin

/-- Concrete shaping witness: `shapePrivileged` clears non-empty `Inheritable`
    and `Ambient` while `shapeGVisor` leaves caller-supplied `Inheritable`
    intact; `shapeGVisor` caps `/tmp` at `max(mem/2, 1)`; `shapeMicroVMCore`
    adds `/dev/net/tun` and toggles the `/sys/firmware` mask with
    `unmaskedProcMount`. -/
theorem witness_shape_dirty_caps_tmp_cap_and_masks :
    let dirs : ActorDirs := ⟨"/a/b", "/a/d", "/a/s", "/a/v"⟩
    let base := buildSpec ⟨dirs, "app", ["CAP_KILL"], [], [], [], []⟩
    let dirty : OciSpec :=
      { base with process := some ⟨some ⟨["CAP_KILL"], ["CAP_KILL"], ["CAP_KILL"], ["CAP_KILL"], ["CAP_KILL"]⟩⟩ }
    let gv1 := shapeGVisor base ⟨"u", "app", 1⟩
    let gv1024 := shapeGVisor base ⟨"u", "app", 1024⟩
    let vmDef := shapeMicroVMCore .amd64 base ⟨dirs, "app", false, false⟩
    let vmUnm := shapeMicroVMCore .amd64 base ⟨dirs, "app", false, true⟩
    (shapePrivileged dirty).inheritableCaps = []
      ∧ (shapePrivileged dirty).ambientCaps = []
      ∧ (shapeGVisor dirty ⟨"u", "app", 0⟩).inheritableCaps = ["CAP_KILL"]
      ∧ Mount.mk "/tmp" "tmpfs" "tmpfs" ["nosuid", "nodev", "mode=1777", "size=1"] ∈ gv1.mounts
      ∧ Mount.mk "/tmp" "tmpfs" "tmpfs" ["nosuid", "nodev", "mode=1777", "size=512"] ∈ gv1024.mounts
      ∧ tunDevice ∈ vmDef.devices
      ∧ maskedDirMount "/sys/firmware" ∈ vmDef.mounts
      ∧ maskedDirMount "/sys/firmware" ∉ vmUnm.mounts :=
  Proofs.witness_shape_dirty_caps_tmp_cap_and_masks

end SubstrateFormal.Privilege.Spec
