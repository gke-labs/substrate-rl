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

import SubstrateFormal.Privilege.PrivilegeModel

/-!
# Proofs for the privilege gates, OCI shaping, and GPU opt-in model

FORK-ONLY(substrate-rl): all proofs backing `PrivilegeSpec.lean`.
-/

namespace SubstrateFormal.Privilege.Proofs

/-! ## Helper lemmas -/

private theorem string_append_left_cancel (p a b : String) (h : p ++ a = p ++ b) : a = b := by
  have hl : (p ++ a).toList = (p ++ b).toList := congrArg String.toList h
  rw [String.toList_append, String.toList_append] at hl
  exact String.toList_inj.mp (List.append_cancel_left hl)

private theorem nodup_map_of_inj {α β : Type} {f : α → β} {xs : List α}
    (hinj : ∀ a b, f a = f b → a = b) (h : xs.Nodup) : (xs.map f).Nodup := by
  induction xs with
  | nil => simp
  | cons x xs ih =>
      rw [List.nodup_cons] at h
      rw [List.map_cons, List.nodup_cons]
      refine ⟨?_, ih h.2⟩
      intro hmem
      rw [List.mem_map] at hmem
      rcases hmem with ⟨y, hy, hfy⟩
      exact h.1 (hinj y x hfy ▸ hy)

private theorem mem_insertSorted (z x : String) (xs : List String) :
    z ∈ insertSorted x xs ↔ z = x ∨ z ∈ xs := by
  induction xs with
  | nil => simp [insertSorted]
  | cons y ys ih =>
      simp only [insertSorted]
      split
      · next hxy =>
          have hxy' : x = y := beq_iff_eq.mp hxy
          subst hxy'
          simp
      · split
        · simp
        · simp only [List.mem_cons, ih]
          constructor
          · rintro (rfl | rfl | h)
            · exact Or.inr (Or.inl rfl)
            · exact Or.inl rfl
            · exact Or.inr (Or.inr h)
          · rintro (rfl | rfl | h)
            · exact Or.inr (Or.inl rfl)
            · exact Or.inl rfl
            · exact Or.inr (Or.inr h)

private theorem nodup_insertSorted (x : String) (xs : List String)
    (hx : x ∉ xs) (h : xs.Nodup) : (insertSorted x xs).Nodup := by
  induction xs with
  | nil => simp [insertSorted]
  | cons y ys ih =>
      rw [List.nodup_cons] at h
      have hne : x ≠ y := fun heq => hx (heq ▸ List.mem_cons_self)
      have hxys : x ∉ ys := fun hm => hx (List.mem_cons_of_mem y hm)
      simp only [insertSorted]
      split
      · exact List.nodup_cons.mpr h
      · split
        · exact List.nodup_cons.mpr ⟨hx, List.nodup_cons.mpr h⟩
        · rw [List.nodup_cons, mem_insertSorted]
          exact ⟨fun hc => hc.elim (fun hyx => hne hyx.symm) h.1, ih hxys h.2⟩

private theorem sortUnique_foldl_mem (xs acc : List String) (z : String) :
    z ∈ xs.foldl (fun a x => if a.contains x then a else insertSorted x a) acc
      ↔ z ∈ acc ∨ z ∈ xs := by
  induction xs generalizing acc with
  | nil => simp
  | cons x xs ih =>
      simp only [List.foldl_cons, ih, List.mem_cons]
      split
      · next hc =>
          have hx : x ∈ acc := List.contains_iff_mem.mp hc
          constructor
          · rintro (h | h)
            · exact Or.inl h
            · exact Or.inr (Or.inr h)
          · rintro (h | rfl | h)
            · exact Or.inl h
            · exact Or.inl hx
            · exact Or.inr h
      · rw [mem_insertSorted]
        constructor
        · rintro ((rfl | h) | h)
          · exact Or.inr (Or.inl rfl)
          · exact Or.inl h
          · exact Or.inr (Or.inr h)
        · rintro (h | rfl | h)
          · exact Or.inl (Or.inr h)
          · exact Or.inl (Or.inl rfl)
          · exact Or.inr h

private theorem mem_sortUnique (xs : List String) (z : String) :
    z ∈ sortUnique xs ↔ z ∈ xs := by
  unfold sortUnique
  rw [sortUnique_foldl_mem]
  simp

private theorem sortUnique_foldl_nodup (xs acc : List String) (h : acc.Nodup) :
    (xs.foldl (fun a x => if a.contains x then a else insertSorted x a) acc).Nodup := by
  induction xs generalizing acc with
  | nil => exact h
  | cons x xs ih =>
      simp only [List.foldl_cons]
      apply ih
      split
      · exact h
      · next hnc =>
          have hx : x ∉ acc := fun hm => hnc (List.contains_iff_mem.mpr hm)
          exact nodup_insertSorted x acc hx h

private theorem nodup_sortUnique (xs : List String) : (sortUnique xs).Nodup :=
  sortUnique_foldl_nodup xs [] List.nodup_nil

/-! ## 1. Capabilities -/

theorem allCaps_length : allCaps.length = 41 := rfl

theorem allCaps_bits : allCaps.map Capability.bit = List.range 41 := by decide

theorem allCaps_complete (c : Capability) : c ∈ allCaps := by
  cases c <;> decide

private theorem nodup_of_map {α β : Type} (f : α → β) {xs : List α}
    (h : (xs.map f).Nodup) : xs.Nodup := by
  induction xs with
  | nil => simp
  | cons x xs ih =>
      rw [List.map_cons, List.nodup_cons] at h
      exact List.nodup_cons.mpr ⟨fun hx => h.1 (List.mem_map_of_mem hx), ih h.2⟩

theorem allCaps_nodup : allCaps.Nodup := by
  apply nodup_of_map Capability.bit
  rw [allCaps_bits]
  exact List.nodup_range

private theorem cap_ofShortName_roundtrip (c : Capability) :
    Capability.ofShortName? c.shortName = some c := by
  cases c <;> rfl

theorem cap_shortName_injective (c1 c2 : Capability)
    (h : c1.shortName = c2.shortName) : c1 = c2 := by
  have h1 := cap_ofShortName_roundtrip c1
  have h2 := cap_ofShortName_roundtrip c2
  rw [h, h2] at h1
  exact Option.some.inj h1.symm

theorem cap_ociName_injective (c1 c2 : Capability)
    (h : c1.ociName = c2.ociName) : c1 = c2 :=
  cap_shortName_injective c1 c2 (string_append_left_cancel "CAP_" _ _ h)

theorem allCapabilities_length : allCapabilities.length = 41 := by
  simp [allCapabilities, allCaps_length]

theorem allCapabilities_complete (c : Capability) : c.ociName ∈ allCapabilities :=
  List.mem_map_of_mem (allCaps_complete c)

theorem allCapabilities_nodup : allCapabilities.Nodup :=
  nodup_map_of_inj cap_ociName_injective allCaps_nodup

theorem defaultCaps_subset_allowedAdd (c : Capability)
    (h : c ∈ defaultCaps) : c ∈ allowedAddCaps := by
  simp [defaultCaps] at h
  rcases h with rfl | rfl | rfl <;> decide

theorem allowedAddCaps_excludes_elevated :
    Capability.netAdmin ∉ allowedAddCaps
      ∧ Capability.netRaw ∉ allowedAddCaps
      ∧ Capability.mknod ∉ allowedAddCaps
      ∧ Capability.sysAdmin ∉ allowedAddCaps
      ∧ Capability.sysPtrace ∉ allowedAddCaps
      ∧ validAddCap "ALL" = false := by
  decide

private theorem defaultCapNames_subset_allowedAdd (s : String)
    (h : s ∈ defaultCapNames) : s ∈ allowedAddCapNames := by
  simp only [defaultCapNames, List.mem_map] at h
  rcases h with ⟨c, hc, rfl⟩
  exact List.mem_map_of_mem (defaultCaps_subset_allowedAdd c hc)

private theorem cap_pfx_mem_allowedAddOci (s : String)
    (h : s ∈ allowedAddCapNames) : ("CAP_" ++ s) ∈ allowedAddOciNames := by
  simp only [allowedAddCapNames, List.mem_map] at h
  rcases h with ⟨c, hc, rfl⟩
  exact List.mem_map_of_mem (f := Capability.ociName) hc

theorem resolveCapabilities_nodup (adj : Option CapAdjust) :
    (resolveCapabilities adj).Nodup := by
  cases adj with
  | none =>
      exact nodup_map_of_inj (string_append_left_cancel "CAP_") (nodup_sortUnique _)
  | some a =>
      exact nodup_map_of_inj (string_append_left_cancel "CAP_") (nodup_sortUnique _)

theorem resolveCapabilities_subset_allowedAdd (adj : Option CapAdjust)
    (hvalid : ∀ a, adj = some a → validCapabilities a = true)
    (s : String) (hs : s ∈ resolveCapabilities adj) : s ∈ allowedAddOciNames := by
  cases adj with
  | none =>
      simp only [resolveCapabilities, List.mem_map, mem_sortUnique] at hs
      rcases hs with ⟨c, hc, rfl⟩
      exact cap_pfx_mem_allowedAddOci c (defaultCapNames_subset_allowedAdd c hc)
  | some a =>
      have hv := hvalid a rfl
      simp only [validCapabilities, Bool.and_eq_true, List.all_eq_true] at hv
      have hadd := hv.1.2
      simp only [resolveCapabilities, List.mem_map, mem_sortUnique, List.mem_append] at hs
      rcases hs with ⟨c, hc | hc, rfl⟩
      · apply cap_pfx_mem_allowedAddOci
        apply defaultCapNames_subset_allowedAdd
        split at hc
        · simp at hc
        · exact (List.mem_filter.mp hc).1
      · have hca := hadd c hc
        simp only [validAddCap, Bool.and_eq_true] at hca
        exact cap_pfx_mem_allowedAddOci c (List.contains_iff_mem.mp hca.2)

theorem resolveCapabilities_drop_all (a : CapAdjust) (hall : "ALL" ∈ a.drop) (s : String) :
    s ∈ resolveCapabilities (some a) ↔ ∃ c, c ∈ a.add ∧ s = "CAP_" ++ c := by
  have hc : a.drop.contains "ALL" = true := List.contains_iff_mem.mpr hall
  simp only [resolveCapabilities, hc, ↓reduceIte, List.nil_append, List.mem_map, mem_sortUnique]
  constructor
  · rintro ⟨c, hm, rfl⟩; exact ⟨c, hm, rfl⟩
  · rintro ⟨c, hm, rfl⟩; exact ⟨c, hm, rfl⟩

theorem resolveCapabilities_add_wins_over_drop (a : CapAdjust) (c : String)
    (hc : c ∈ a.add) : ("CAP_" ++ c) ∈ resolveCapabilities (some a) := by
  simp only [resolveCapabilities, List.mem_map, mem_sortUnique, List.mem_append]
  exact ⟨c, Or.inr hc, rfl⟩

theorem resolveCapabilities_drop_removes_default (a : CapAdjust) (c : String)
    (hd : c ∈ a.drop) (hna : c ∉ a.add) :
    ("CAP_" ++ c) ∉ resolveCapabilities (some a) := by
  intro hm
  simp only [resolveCapabilities, List.mem_map, mem_sortUnique, List.mem_append] at hm
  rcases hm with ⟨c', hc' | hc', heq⟩
  · have : c' = c := string_append_left_cancel "CAP_" _ _ heq
    subst this
    split at hc'
    · simp at hc'
    · have hf := (List.mem_filter.mp hc').2
      simp [hd] at hf
  · have : c' = c := string_append_left_cancel "CAP_" _ _ heq
    exact hna (this ▸ hc')

/-! ## 2. Preview gates -/

theorem allGates_length : allGates.length = 11 := rfl

theorem allGates_complete (g : Gate) : g ∈ allGates := by
  cases g <;> decide

theorem allGates_nodup : allGates.Nodup := by decide

private theorem gate_ofName_roundtrip (g : Gate) : Gate.ofName? g.name = some g := by
  cases g <;> rfl

theorem allGateNames_nodup : allGateNames.Nodup := by
  apply nodup_map_of_inj _ allGates_nodup
  intro g1 g2 h
  have h1 := gate_ofName_roundtrip g1
  have h2 := gate_ofName_roundtrip g2
  rw [h, h2] at h1
  exact Option.some.inj h1.symm

theorem parseGates_empty : parseGates [] = .ok [] := rfl

theorem parseGates_rejects_unknown (vals : List String) (v : String)
    (hv : v ∈ vals) (hbad : isValidGateToken v = false) :
    ∃ msg, parseGates vals = .error msg := by
  unfold parseGates
  cases hf : vals.find? (fun x => !isValidGateToken x) with
  | some bad => exact ⟨s!"unknown preview gate {bad}", rfl⟩
  | none =>
      have hnone := List.find?_eq_none.mp hf v hv
      simp [hbad] at hnone

theorem parseGates_all_enables_every_gate (vals : List String) (out : List Gate)
    (hall : "ALL" ∈ vals) (hok : parseGates vals = .ok out) : out = allGates := by
  unfold parseGates at hok
  cases hf : vals.find? (fun x => !isValidGateToken x) with
  | some bad => simp [hf] at hok
  | none =>
      simp [hf, gateAllToken, hall] at hok
      exact hok.symm

theorem gateIsEnabledFor_optOut_false (enabled : List Gate) (name : String) :
    gateIsEnabledFor enabled true name = false := by
  simp [gateIsEnabledFor]

theorem gateIsEnabled_unknown_false (enabled : List Gate) (name : String)
    (hunk : Gate.ofName? name = none) : gateIsEnabled enabled name = false := by
  simp only [gateIsEnabled, List.any_eq_false, beq_iff_eq]
  intro g _ heq
  have hr := gate_ofName_roundtrip g
  rw [heq, hunk] at hr
  cases hr

/-! ## 3. Admission, worker checks, and gate monotonicity -/

theorem gvisor_rejects_privileged_worker (op : LifecycleOp)
    (cs : List WorkerContainer) (c : WorkerContainer)
    (hc : c ∈ cs) (hp : c.privileged = true) :
    workerCheck .gvisor op cs = .failedPrecondition ∧ workerAllows .gvisor op cs = false := by
  have hany : cs.any (fun x => x.privileged) = true := List.any_eq_true.mpr ⟨c, hc, hp⟩
  simp [workerAllows, workerCheck, rejectPrivileged, hany]

theorem gvisor_rejects_privileged_endToEnd (g : GateSet) (optOut : Bool)
    (op : LifecycleOp) (cs : List ContainerSecurity) (c : ContainerSecurity)
    (hc : c ∈ cs) (hp : c.privileged = true) :
    endToEndAllows g optOut .gvisor op cs = false := by
  have hw := (gvisor_rejects_privileged_worker op (cs.map ContainerSecurity.toWorker)
    c.toWorker (List.mem_map_of_mem hc) hp).2
  simp [endToEndAllows, hw]

theorem workerCheck_run_restore_parity (rt : RuntimeClass) (cs : List WorkerContainer) :
    workerCheck rt .run cs = workerCheck rt .restore cs := by
  cases rt <;> rfl

theorem multi_container_rejects_privileged_template (g : GateSet) (optOut : Bool)
    (cs : List ContainerSecurity) (c : ContainerSecurity)
    (hlen : 2 ≤ cs.length) (hc : c ∈ cs) (hp : c.privileged = true) :
    allowsTemplate g optOut cs = false := by
  cases h : allowsTemplate g optOut cs with
  | false => rfl
  | true =>
      simp only [allowsTemplate, Bool.and_eq_true, List.all_eq_true] at h
      have hvc := h.2 c hc
      simp only [validContainerSecurity, hp, Bool.not_true, Bool.false_or,
        Bool.and_eq_true, decide_eq_true_eq] at hvc
      omega

theorem multi_container_rejects_unmasked_template (g : GateSet) (optOut : Bool)
    (cs : List ContainerSecurity) (c : ContainerSecurity)
    (hlen : 2 ≤ cs.length) (hc : c ∈ cs) (hpm : c.procMount = procMountUnmasked) :
    allowsTemplate g optOut cs = false := by
  cases h : allowsTemplate g optOut cs with
  | false => rfl
  | true =>
      simp only [allowsTemplate, Bool.and_eq_true, List.all_eq_true] at h
      have hvc := h.2 c hc
      simp only [validContainerSecurity, hpm, beq_self_eq_true, Bool.not_true,
        Bool.false_or, Bool.and_eq_true, decide_eq_true_eq] at hvc
      omega

theorem multi_container_rejects_privileged_worker (rt : RuntimeClass) (op : LifecycleOp)
    (cs : List WorkerContainer) (c : WorkerContainer)
    (hlen : 2 ≤ cs.length) (hc : c ∈ cs) (hp : c.privileged = true) :
    workerAllows rt op cs = false := by
  have hany : cs.any (fun x => x.privileged) = true := List.any_eq_true.mpr ⟨c, hc, hp⟩
  have hlt : ¬ (cs.length < 2) := by omega
  cases rt <;> simp [workerAllows, workerCheck, rejectPrivileged, checkPrivileged, hany, hlt]

theorem multi_container_rejects_unmasked_vm_worker (rt : RuntimeClass) (op : LifecycleOp)
    (cs : List WorkerContainer) (c : WorkerContainer)
    (hrt : rt = .microvm ∨ rt = .firecracker)
    (hlen : 2 ≤ cs.length) (hc : c ∈ cs) (hu : c.unmaskedProcMount = true) :
    workerCheck rt op cs = .invalidArgument ∧ workerAllows rt op cs = false := by
  have hany : cs.any (fun x => x.unmaskedProcMount) = true := List.any_eq_true.mpr ⟨c, hc, hu⟩
  have hlt : ¬ (cs.length < 2) := by omega
  rcases hrt with rfl | rfl <;>
    · simp only [workerAllows, workerCheck, checkPrivileged, checkRootlessEngine, hlt,
        ↓reduceIte, hany]
      cases cs.any (fun x => x.privileged) <;> simp

theorem multi_container_rejects_privileged_or_unmasked_endToEnd
    (g : GateSet) (optOut : Bool) (rt : RuntimeClass) (op : LifecycleOp)
    (cs : List ContainerSecurity) (c : ContainerSecurity)
    (hlen : 2 ≤ cs.length) (hc : c ∈ cs)
    (hpu : c.privileged = true ∨ c.procMount = procMountUnmasked) :
    endToEndAllows g optOut rt op cs = false := by
  rcases hpu with hp | hu
  · simp [endToEndAllows, multi_container_rejects_privileged_template g optOut cs c hlen hc hp]
  · simp [endToEndAllows, multi_container_rejects_unmasked_template g optOut cs c hlen hc hu]

theorem privileged_with_capabilities_rejected (g : GateSet) (optOut : Bool)
    (cs : List ContainerSecurity) (c : ContainerSecurity) (adj : CapAdjust)
    (hc : c ∈ cs) (hp : c.privileged = true) (hcaps : c.capabilities = some adj) :
    allowsTemplate g optOut cs = false := by
  cases h : allowsTemplate g optOut cs with
  | false => rfl
  | true =>
      simp only [allowsTemplate, Bool.and_eq_true, List.all_eq_true] at h
      have hvc := h.2 c hc
      simp [validContainerSecurity, hp, hcaps] at hvc

theorem privileged_requires_gate_and_optIn (g : GateSet) (optOut : Bool)
    (cs : List ContainerSecurity) (c : ContainerSecurity)
    (hok : allowsTemplate g optOut cs = true) (hc : c ∈ cs) (hp : c.privileged = true) :
    g.privilegedContainers = true ∧ optOut = false := by
  simp only [allowsTemplate, Bool.and_eq_true, List.all_eq_true] at hok
  have hvc := hok.2 c hc
  simp only [validContainerSecurity, GateSet.effective, hp, Bool.not_true, Bool.false_or,
    Bool.and_eq_true, Bool.not_eq_true'] at hvc
  exact hvc.1.1.1.1.1.1

theorem nonzero_procMount_requires_gate_and_optIn (g : GateSet) (optOut : Bool)
    (cs : List ContainerSecurity) (c : ContainerSecurity)
    (hok : allowsTemplate g optOut cs = true) (hc : c ∈ cs)
    (hpm : c.procMount ≠ procMountUnspecified) :
    g.unmaskedProcMount = true ∧ optOut = false := by
  simp only [allowsTemplate, Bool.and_eq_true, List.all_eq_true] at hok
  have hvc := hok.2 c hc
  simp only [validContainerSecurity, Bool.and_eq_true] at hvc
  have hpf := hvc.1.1.1.2
  simp only [validProcMountField, GateSet.effective] at hpf
  cases hg : g.unmaskedProcMount <;> cases ho : optOut <;> simp [hg, ho, hpm] at hpf ⊢

private theorem validContainerSecurity_mono (e1 e2 : GateSet) (n : Nat) (c : ContainerSecurity)
    (hsub : e1.subset e2) (h : validContainerSecurity e1 n c = true) :
    validContainerSecurity e2 n c = true := by
  simp only [validContainerSecurity, Bool.and_eq_true] at h ⊢
  rcases h with ⟨⟨⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h5⟩, h6⟩, h7⟩
  refine ⟨⟨⟨⟨⟨⟨?_, h2⟩, h3⟩, ?_⟩, h5⟩, h6⟩, h7⟩
  · cases hp : c.privileged
    · simp
    · simp [hp] at h1 ⊢
      exact hsub.1 h1
  · simp only [validProcMountField] at h4 ⊢
    cases hu1 : e1.unmaskedProcMount
    · simp [hu1, procMountUnspecified] at h4
      cases e2.unmaskedProcMount <;> simp [h4, procMountUnspecified]
    · have hu2 := hsub.2.1 hu1
      simp [hu1, hu2] at h4 ⊢
      exact h4

private theorem effective_mono (g1 g2 : GateSet) (optOut : Bool) (hsub : g1.subset g2) :
    (g1.effective optOut).subset (g2.effective optOut) := by
  refine ⟨?_, ?_, hsub.2.2⟩
  · intro h
    simp only [GateSet.effective, Bool.and_eq_true] at h ⊢
    exact ⟨hsub.1 h.1, h.2⟩
  · intro h
    simp only [GateSet.effective, Bool.and_eq_true] at h ⊢
    exact ⟨hsub.2.1 h.1, h.2⟩

theorem allowsTemplate_mono (g1 g2 : GateSet) (optOut : Bool) (cs : List ContainerSecurity)
    (hsub : g1.subset g2) (h : allowsTemplate g1 optOut cs = true) :
    allowsTemplate g2 optOut cs = true := by
  simp only [allowsTemplate, Bool.and_eq_true, List.all_eq_true] at h ⊢
  exact ⟨h.1, fun c hc => validContainerSecurity_mono _ _ _ c (effective_mono g1 g2 optOut hsub) (h.2 c hc)⟩

theorem endToEndAllows_mono (g1 g2 : GateSet) (optOut : Bool)
    (rt : RuntimeClass) (op : LifecycleOp) (cs : List ContainerSecurity)
    (hsub : g1.subset g2) (h : endToEndAllows g1 optOut rt op cs = true) :
    endToEndAllows g2 optOut rt op cs = true := by
  simp only [endToEndAllows, Bool.and_eq_true] at h ⊢
  exact ⟨allowsTemplate_mono g1 g2 optOut cs hsub h.1, h.2⟩

theorem allowsTemplate_optOut_mono (g : GateSet) (cs : List ContainerSecurity)
    (h : allowsTemplate g true cs = true) : allowsTemplate g false cs = true := by
  have hsub : (g.effective true).subset (g.effective false) := by
    simp [GateSet.subset, GateSet.effective]
  simp only [allowsTemplate, Bool.and_eq_true, List.all_eq_true] at h ⊢
  exact ⟨h.1, fun c hc => validContainerSecurity_mono _ _ _ c hsub (h.2 c hc)⟩

theorem gpuSupportEnabled_mono (g1 g2 : GateSet) (n : Nat)
    (hsub : g1.subset g2) (h : gpuSupportEnabled g1 n = true) :
    gpuSupportEnabled g2 n = true := by
  simp only [gpuSupportEnabled, Bool.and_eq_true] at h ⊢
  exact ⟨hsub.2.2 h.1, h.2⟩

theorem gpuPoolForwardsDriverRoot_mono (g1 g2 : GateSet)
    (root cls : String) (lim : Int)
    (hsub : g1.subset g2)
    (h : gpuPoolForwardsDriverRoot g1 root cls lim = true) :
    gpuPoolForwardsDriverRoot g2 root cls lim = true := by
  simp only [gpuPoolForwardsDriverRoot, Bool.and_eq_true] at h ⊢
  exact ⟨⟨⟨h.1.1.1, hsub.2.2 h.1.1.2⟩, h.1.2⟩, h.2⟩

theorem gpuActorLimit_enabled_le_one (configured : Int) :
    gpuActorLimit true configured ≤ 1 := by
  simp only [gpuActorLimit, gpuWorkerActorLimit, Bool.not_true, Bool.false_or]
  split
  · next h => exact of_decide_eq_true h
  · omega

theorem gpuActorLimit_zero_and_disabled :
    gpuActorLimit true 0 = 0 ∧ ∀ configured, gpuActorLimit false configured = configured := by
  constructor
  · decide
  · intro configured; simp [gpuActorLimit]

/-! ## 4. OCI spec shaping -/

private theorem shapeMicroVM_eq_ok (arch : Arch) (spec : OciSpec) (o : MicroVMOptions)
    (out : OciSpec) (h : shapeMicroVM arch spec o = .ok out) :
    ∃ ms, repointBindMounts o.actorDirs o.containerName spec.mounts = .ok ms
      ∧ out = shapeMicroVMCore arch { spec with mounts := ms } o := by
  unfold shapeMicroVM at h
  cases hr : repointBindMounts o.actorDirs o.containerName spec.mounts with
  | error e => simp [hr] at h
  | ok ms =>
      simp [hr] at h
      exact ⟨ms, rfl, h.symm⟩

private theorem shapeFirecracker_eq_ok (arch : Arch) (spec : OciSpec) (o : MicroVMOptions)
    (out : OciSpec) (h : shapeFirecracker arch spec o = .ok out) :
    ∃ mid, shapeMicroVM arch spec o = .ok mid ∧ out = stripMissingFirecrackerMasks mid := by
  unfold shapeFirecracker at h
  cases hm : shapeMicroVM arch spec o with
  | error e => simp [hm, Except.map] at h
  | ok mid =>
      simp [hm, Except.map] at h
      exact ⟨mid, rfl, h.symm⟩

theorem buildSpec_empty_inh_amb (inp : BuildInput) : (buildSpec inp).capsEmptyInhAmb := by
  simp [OciSpec.capsEmptyInhAmb, OciSpec.inheritableCaps, OciSpec.ambientCaps, buildSpec]

theorem buildSandbox_empty_inh_amb : buildSandbox.capsEmptyInhAmb := by
  simp [OciSpec.capsEmptyInhAmb, OciSpec.inheritableCaps, OciSpec.ambientCaps, buildSandbox]

theorem shapePrivileged_clears_inh_amb (spec : OciSpec) :
    (shapePrivileged spec).capsEmptyInhAmb := by
  cases hp : spec.process <;>
    simp [OciSpec.capsEmptyInhAmb, OciSpec.inheritableCaps, OciSpec.ambientCaps,
      shapePrivileged, privilegedCaps, hp]

theorem shapeMicroVM_privileged_clears_inh_amb (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (hp : o.privileged = true) (hok : shapeMicroVM arch spec o = .ok out) :
    out.capsEmptyInhAmb := by
  rcases shapeMicroVM_eq_ok arch spec o out hok with ⟨ms, _, rfl⟩
  simp only [shapeMicroVMCore, hp, ↓reduceIte]
  exact shapePrivileged_clears_inh_amb _

theorem shapeGVisor_preserves_process_and_inh_amb (spec : OciSpec) (o : GVisorOptions) :
    (shapeGVisor spec o).process = spec.process
      ∧ (spec.capsEmptyInhAmb → (shapeGVisor spec o).capsEmptyInhAmb) := by
  refine ⟨rfl, fun h => ?_⟩
  simpa [OciSpec.capsEmptyInhAmb, OciSpec.inheritableCaps, OciSpec.ambientCaps, shapeGVisor] using h

theorem shapeMicroVM_nonpriv_preserves_process (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (hp : o.privileged = false) (hok : shapeMicroVM arch spec o = .ok out) :
    out.process = spec.process := by
  rcases shapeMicroVM_eq_ok arch spec o out hok with ⟨ms, _, rfl⟩
  cases hu : o.unmaskedProcMount <;>
    simp [shapeMicroVMCore, shapeRootlessEngine, hp, hu]

theorem shapeMicroVM_preserves_empty_inh_amb (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (he : spec.capsEmptyInhAmb) (hok : shapeMicroVM arch spec o = .ok out) :
    out.capsEmptyInhAmb := by
  cases hp : o.privileged with
  | true => exact shapeMicroVM_privileged_clears_inh_amb arch spec o out hp hok
  | false =>
      have hproc := shapeMicroVM_nonpriv_preserves_process arch spec o out hp hok
      simpa [OciSpec.capsEmptyInhAmb, OciSpec.inheritableCaps, OciSpec.ambientCaps, hproc] using he

theorem shapeFirecracker_preserves_empty_inh_amb (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (he : spec.capsEmptyInhAmb) (hok : shapeFirecracker arch spec o = .ok out) :
    out.capsEmptyInhAmb := by
  rcases shapeFirecracker_eq_ok arch spec o out hok with ⟨mid, hmid, rfl⟩
  have h := shapeMicroVM_preserves_empty_inh_amb arch spec o mid he hmid
  simpa [OciSpec.capsEmptyInhAmb, OciSpec.inheritableCaps, OciSpec.ambientCaps,
    stripMissingFirecrackerMasks] using h

theorem built_spec_shaped_empty_inh_amb (inp : BuildInput) (go : GVisorOptions)
    (arch : Arch) (mo : MicroVMOptions) :
    (shapeGVisor (buildSpec inp) go).capsEmptyInhAmb
      ∧ (∀ out, shapeMicroVM arch (buildSpec inp) mo = .ok out → out.capsEmptyInhAmb)
      ∧ (∀ out, shapeFirecracker arch (buildSpec inp) mo = .ok out → out.capsEmptyInhAmb) :=
  ⟨ (shapeGVisor_preserves_process_and_inh_amb _ go).2 (buildSpec_empty_inh_amb inp)
  , fun out h => shapeMicroVM_preserves_empty_inh_amb arch _ mo out (buildSpec_empty_inh_amb inp) h
  , fun out h => shapeFirecracker_preserves_empty_inh_amb arch _ mo out (buildSpec_empty_inh_amb inp) h ⟩

theorem shapeRootlessEngine_unconditional_tun (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (hp : o.privileged = false) :
    tunDevice ∈ (shapeRootlessEngine arch spec o).devices
      ∧ tunCgroupRule ∈ guestDefaultDeviceCgroups := by
  constructor
  · cases hu : o.unmaskedProcMount <;> simp [shapeRootlessEngine, hp, hu]
  · decide

theorem shapeMicroVM_always_adds_tun (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec) (hok : shapeMicroVM arch spec o = .ok out) :
    tunDevice ∈ out.devices := by
  rcases shapeMicroVM_eq_ok arch spec o out hok with ⟨ms, _, rfl⟩
  cases hp : o.privileged <;> cases hu : o.unmaskedProcMount <;>
    simp [shapeMicroVMCore, shapeRootlessEngine, shapePrivileged, hp, hu]

theorem shapeMicroVM_nonpriv_default_keeps_masks (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (hp : o.privileged = false) (hu : o.unmaskedProcMount = false)
    (hok : shapeMicroVM arch spec o = .ok out) :
    out.maskedPaths = guestMaskedFilePaths
      ∧ out.maskedPaths ≠ []
      ∧ out.readonlyPaths = guestReadonlyPaths
      ∧ out.readonlyPaths ≠ []
      ∧ maskedDirMount "/sys/firmware" ∈ out.mounts := by
  rcases shapeMicroVM_eq_ok arch spec o out hok with ⟨ms, _, rfl⟩
  cases arch <;>
    simp [shapeMicroVMCore, shapeRootlessEngine, hp, hu, guestMaskedFilePaths,
      guestReadonlyPaths, guestMaskedDirPaths]

theorem shapeFirecracker_nonpriv_default_keeps_masks (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (hp : o.privileged = false) (hu : o.unmaskedProcMount = false)
    (hok : shapeFirecracker arch spec o = .ok out) :
    out.maskedPaths = guestMaskedFilePaths
      ∧ out.maskedPaths ≠ []
      ∧ out.readonlyPaths = guestReadonlyPaths
      ∧ out.readonlyPaths ≠ []
      ∧ maskedDirMount "/sys/firmware" ∈ out.mounts
      ∧ ∀ m ∈ out.mounts, m.destination ≠ "/proc/acpi" := by
  rcases shapeFirecracker_eq_ok arch spec o out hok with ⟨mid, hmid, rfl⟩
  rcases shapeMicroVM_nonpriv_default_keeps_masks arch spec o mid hp hu hmid with
    ⟨hmp, _, hrp, hrpne, hfw⟩
  have hfilt : guestMaskedFilePaths.filter (fun p => p != "/proc/acpi") = guestMaskedFilePaths := by
    decide
  refine ⟨?_, ?_, hrp, hrpne, ?_, ?_⟩
  · simp [stripMissingFirecrackerMasks, hmp, hfilt]
  · simp [stripMissingFirecrackerMasks, hmp, guestMaskedFilePaths]
  · simp only [stripMissingFirecrackerMasks, List.mem_filter]
    exact ⟨hfw, by decide⟩
  · intro m hm
    simp only [stripMissingFirecrackerMasks, List.mem_filter, bne_iff_ne, ne_eq] at hm
    exact hm.2

theorem shapeMicroVM_masks_wiped_iff (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec) (hok : shapeMicroVM arch spec o = .ok out) :
    out.maskedPaths = [] ↔ o.privileged = true ∨ o.unmaskedProcMount = true := by
  rcases shapeMicroVM_eq_ok arch spec o out hok with ⟨ms, _, rfl⟩
  cases hp : o.privileged <;> cases hu : o.unmaskedProcMount <;>
    simp [shapeMicroVMCore, shapeRootlessEngine, shapePrivileged, hp, hu, guestMaskedFilePaths]

theorem shapeMicroVM_nonpriv_no_fuse (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (hp : o.privileged = false) (hnf : fuseDevice ∉ spec.devices)
    (hok : shapeMicroVM arch spec o = .ok out) : fuseDevice ∉ out.devices := by
  rcases shapeMicroVM_eq_ok arch spec o out hok with ⟨ms, _, rfl⟩
  have hne : fuseDevice ≠ tunDevice := by decide
  cases hu : o.unmaskedProcMount <;>
    simp [shapeMicroVMCore, shapeRootlessEngine, hp, hu, hnf, hne]

private theorem repointBindMounts_mem_nonbind (dirs : ActorDirs) (cname : String)
    (xs ys : List Mount) (h : repointBindMounts dirs cname xs = .ok ys)
    (m : Mount) (hm : m ∈ xs) (hnb : m.mtype ≠ "bind") : m ∈ ys := by
  induction xs generalizing ys with
  | nil => simp at hm
  | cons x xs ih =>
      unfold repointBindMounts at h
      split at h
      · next hb =>
          cases hg : guestVolumeSource x.source dirs cname with
          | none => simp [hg] at h
          | some src =>
              cases hr : repointBindMounts dirs cname xs with
              | error e => simp [hg, hr] at h
              | ok rest =>
                  simp [hg, hr] at h
                  subst h
                  rcases List.mem_cons.mp hm with rfl | htail
                  · exact absurd (beq_iff_eq.mp hb) hnb
                  · exact List.mem_cons_of_mem _ (ih rest hr htail)
      · cases hr : repointBindMounts dirs cname xs with
        | error e => simp [hr] at h
        | ok rest =>
            simp [hr] at h
            subst h
            rcases List.mem_cons.mp hm with rfl | htail
            · exact List.mem_cons_self
            · exact List.mem_cons_of_mem _ (ih rest hr htail)

private theorem repointBindMounts_mem_inv (dirs : ActorDirs) (cname : String)
    (xs ys : List Mount) (h : repointBindMounts dirs cname xs = .ok ys)
    (m : Mount) (hm : m ∈ ys) :
    (m.mtype ≠ "bind" ∧ m ∈ xs)
      ∨ (∃ m0 ∈ xs, ∃ src, m0.mtype = "bind"
          ∧ m = { m0 with source := src, options := m0.options.map rewriteBindOpt }) := by
  induction xs generalizing ys with
  | nil =>
      simp [repointBindMounts] at h
      subst h
      simp at hm
  | cons x xs ih =>
      unfold repointBindMounts at h
      split at h
      · next hb =>
          cases hg : guestVolumeSource x.source dirs cname with
          | none => simp [hg] at h
          | some src =>
              cases hr : repointBindMounts dirs cname xs with
              | error e => simp [hg, hr] at h
              | ok rest =>
                  simp [hg, hr] at h
                  subst h
                  rcases List.mem_cons.mp hm with rfl | htail
                  · exact Or.inr ⟨x, List.mem_cons_self, src, beq_iff_eq.mp hb, rfl⟩
                  · rcases ih rest hr htail with ⟨hnb, hx⟩ | ⟨m0, hx, s, hbt, heq⟩
                    · exact Or.inl ⟨hnb, List.mem_cons_of_mem x hx⟩
                    · exact Or.inr ⟨m0, List.mem_cons_of_mem x hx, s, hbt, heq⟩
      · next hnb =>
          cases hr : repointBindMounts dirs cname xs with
          | error e => simp [hr] at h
          | ok rest =>
              simp [hr] at h
              subst h
              rcases List.mem_cons.mp hm with rfl | htail
              · exact Or.inl ⟨fun heq => hnb (beq_iff_eq.mpr heq), List.mem_cons_self⟩
              · rcases ih rest hr htail with ⟨hnb', hx⟩ | ⟨m0, hx, s, hbt, heq⟩
                · exact Or.inl ⟨hnb', List.mem_cons_of_mem x hx⟩
                · exact Or.inr ⟨m0, List.mem_cons_of_mem x hx, s, hbt, heq⟩

theorem shapeMicroVM_nonpriv_preserves_sys_ro (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec) (m : Mount)
    (hp : o.privileged = false) (hok : shapeMicroVM arch spec o = .ok out)
    (hm : m ∈ spec.mounts) (hdest : m.destination = "/sys") (hnb : m.mtype ≠ "bind") :
    m ∈ out.mounts := by
  rcases shapeMicroVM_eq_ok arch spec o out hok with ⟨ms, hr, rfl⟩
  have hms : m ∈ ms := repointBindMounts_mem_nonbind _ _ _ _ hr m hm hnb
  have hnotmasked : "/sys" ∉ guestMaskedDirPaths arch := by
    cases arch <;> decide
  cases hu : o.unmaskedProcMount with
  | false => simp [shapeMicroVMCore, shapeRootlessEngine, hp, hu, hms]
  | true => simp [shapeMicroVMCore, shapeRootlessEngine, hp, hu, hms, hdest, hnotmasked]

theorem shapeMicroVM_nonpriv_unmasked_cgroup_ro (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (hp : o.privileged = false) (hu : o.unmaskedProcMount = true)
    (hnrw : cgroup2RwMount ∉ spec.mounts)
    (hok : shapeMicroVM arch spec o = .ok out) :
    cgroup2RoMount ∈ out.mounts
      ∧ cgroup2RwMount ∉ out.mounts
      ∧ out.maskedPaths = []
      ∧ out.readonlyPaths = [] := by
  rcases shapeMicroVM_eq_ok arch spec o out hok with ⟨ms, hr, rfl⟩
  refine ⟨?_, ?_, ?_, ?_⟩
  · simp [shapeMicroVMCore, shapeRootlessEngine, hp, hu]
  · intro hmem
    simp only [shapeMicroVMCore, shapeRootlessEngine, hp, hu, Bool.false_eq_true, ↓reduceIte,
      Bool.not_true, List.mem_append, List.mem_filter, List.mem_singleton] at hmem
    rcases hmem with ⟨hm, _⟩ | heq
    · rcases hm with hms | hdir
      · rcases repointBindMounts_mem_inv _ _ _ _ hr cgroup2RwMount hms with
          ⟨_, hin⟩ | ⟨m0, _, src, hbt, heq⟩
        · exact hnrw hin
        · have ht : cgroup2RwMount.mtype = m0.mtype := by rw [heq]
          rw [hbt] at ht
          simp [cgroup2RwMount] at ht
      · simp only [List.mem_map] at hdir
        rcases hdir with ⟨d, _, hd⟩
        have ht := congrArg Mount.mtype hd
        simp [maskedDirMount, cgroup2RwMount] at ht
    · exact absurd heq (by decide)
  · simp [shapeMicroVMCore, shapeRootlessEngine, hp, hu]
  · simp [shapeMicroVMCore, shapeRootlessEngine, hp, hu]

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
      ∧ (∀ p, spec.process = some p → out.process = some ⟨some privilegedCaps⟩) := by
  rcases shapeMicroVM_eq_ok arch spec o out hok with ⟨ms, _, rfl⟩
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · simp [shapeMicroVMCore, shapePrivileged, hp]
  · simp [shapeMicroVMCore, shapePrivileged, hp]
  · simp [shapeMicroVMCore, shapePrivileged, hp]
  · simp [shapeMicroVMCore, shapePrivileged, hp]
  · simp [shapeMicroVMCore, shapePrivileged, hp]
  · simp [shapeMicroVMCore, shapePrivileged, hp]
  · intro m hm hdest
    simp only [shapeMicroVMCore, shapeRootlessEngine, shapePrivileged, hp, ↓reduceIte,
      List.mem_append, List.mem_map, List.mem_singleton] at hm
    rcases hm with ⟨m0, _, rfl⟩ | rfl
    · unfold stripSysRo at hdest ⊢
      by_cases hsys : (m0.destination == "/sys") = true
      · simp [hsys]
      · simp only [hsys] at hdest
        exact absurd (beq_iff_eq.mpr hdest) hsys
    · simp [cgroup2RwMount] at hdest
  · intro p hproc
    simp [shapeMicroVMCore, shapeRootlessEngine, shapePrivileged, hp, hproc]

private theorem hasPfx_tmpSizeOpt (mem : Int) : hasPfx (tmpSizeOpt mem) "size=" = true := by
  unfold hasPfx tmpSizeOpt
  rw [String.toList_append]
  have h : "size=".toList = ['s', 'i', 'z', 'e', '='] := by decide
  rw [h]
  simp [List.isPrefixOf]

private theorem tmpSizeOpt_ne_strictatime (mem : Int) : tmpSizeOpt mem ≠ "strictatime" := by
  intro h
  have hl := congrArg String.toList h
  unfold tmpSizeOpt at hl
  rw [String.toList_append] at hl
  have h1 : "size=".toList = ['s', 'i', 'z', 'e', '='] := by decide
  have h2 : "strictatime".toList = ['s', 't', 'r', 'i', 'c', 't', 'a', 't', 'i', 'm', 'e'] := by decide
  rw [h1, h2] at hl
  simp at hl

private theorem slash_append_ne_empty (s : String) : "/" ++ s ≠ "" := by
  intro h
  have hl := congrArg String.toList h
  rw [String.toList_append] at hl
  have h1 : "/".toList = ['/'] := by decide
  have h2 : "".toList = [] := by decide
  rw [h1, h2] at hl
  simp at hl

private theorem capFirstTmpMount_preserves_clean (mem : Int) (ms : List Mount)
    (h : ∀ m ∈ ms, isDroppedGVisorMount m = false ∧ "strictatime" ∉ m.options) :
    ∀ m ∈ capFirstTmpMount mem ms, isDroppedGVisorMount m = false ∧ "strictatime" ∉ m.options := by
  induction ms with
  | nil => simp [capFirstTmpMount]
  | cons x xs ih =>
      simp only [capFirstTmpMount]
      split
      · intro m hm
        rcases List.mem_cons.mp hm with rfl | htail
        · have hx := h x List.mem_cons_self
          refine ⟨hx.1, ?_⟩
          simp only [List.mem_append, List.mem_filter, List.mem_singleton, not_or]
          exact ⟨fun hc => hx.2 hc.1, fun heq => tmpSizeOpt_ne_strictatime mem heq.symm⟩
        · exact h m (List.mem_cons_of_mem x htail)
      · intro m hm
        rcases List.mem_cons.mp hm with rfl | htail
        · exact h _ List.mem_cons_self
        · exact ih (fun y hy => h y (List.mem_cons_of_mem x hy)) m htail

theorem shapeGVisor_drops_mounts_and_strictatime (spec : OciSpec) (o : GVisorOptions)
    (m : Mount) (hm : m ∈ (shapeGVisor spec o).mounts) :
    isDroppedGVisorMount m = false ∧ "strictatime" ∉ m.options := by
  have hkept : ∀ y ∈ (spec.mounts.filter (fun x => !isDroppedGVisorMount x)).map stripStrictatime,
      isDroppedGVisorMount y = false ∧ "strictatime" ∉ y.options := by
    intro y hy
    simp only [List.mem_map, List.mem_filter, Bool.not_eq_true'] at hy
    rcases hy with ⟨x, ⟨_, hnd⟩, rfl⟩
    exact ⟨hnd, by simp [stripStrictatime, List.mem_filter]⟩
  simp only [shapeGVisor] at hm
  split at hm
  · exact capFirstTmpMount_preserves_clean o.memoryBytes _ hkept m hm
  · exact hkept m hm

private theorem filter_eq_self_of_all {α : Type} (p : α → Bool) (xs : List α)
    (h : ∀ x ∈ xs, p x = true) : xs.filter p = xs := by
  induction xs with
  | nil => rfl
  | cons x xs ih =>
      simp [h x List.mem_cons_self, ih (fun y hy => h y (List.mem_cons_of_mem x hy))]

private theorem map_eq_self_of_all {α : Type} (f : α → α) (xs : List α)
    (h : ∀ x ∈ xs, f x = x) : xs.map f = xs := by
  induction xs with
  | nil => rfl
  | cons x xs ih =>
      simp [h x List.mem_cons_self, ih (fun y hy => h y (List.mem_cons_of_mem x hy))]

private theorem stripStrictatime_eq_self (m : Mount) (h : "strictatime" ∉ m.options) :
    stripStrictatime m = m := by
  cases m with
  | mk d t s opts =>
      simp only [stripStrictatime, Mount.mk.injEq, true_and]
      apply filter_eq_self_of_all
      intro opt hopt
      simp only [bne_iff_ne, ne_eq]
      intro heq
      exact h (heq ▸ hopt)

private theorem capFirstTmpMount_idempotent (mem : Int) (ms : List Mount) :
    capFirstTmpMount mem (capFirstTmpMount mem ms) = capFirstTmpMount mem ms := by
  induction ms with
  | nil => rfl
  | cons x xs ih =>
      simp only [capFirstTmpMount]
      split
      · next htmp =>
          simp only [capFirstTmpMount, htmp, ↓reduceIte, List.cons.injEq, and_true,
            Mount.mk.injEq, true_and, List.filter_append, List.filter_cons, List.filter_nil,
            hasPfx_tmpSizeOpt, Bool.not_true, Bool.false_eq_true, List.append_nil]
          rw [filter_eq_self_of_all]
          intro opt hopt
          exact (List.mem_filter.mp hopt).2
      · next hntmp =>
          simp [capFirstTmpMount, hntmp, ih]

theorem shapeGVisor_idempotent (spec : OciSpec) (o : GVisorOptions) :
    shapeGVisor (shapeGVisor spec o) o = shapeGVisor spec o := by
  have hclean := shapeGVisor_drops_mounts_and_strictatime spec o
  have hfilt : (shapeGVisor spec o).mounts.filter (fun m => !isDroppedGVisorMount m)
      = (shapeGVisor spec o).mounts := by
    apply filter_eq_self_of_all
    intro m hm
    simp [(hclean m hm).1]
  have hmap : (shapeGVisor spec o).mounts.map stripStrictatime = (shapeGVisor spec o).mounts := by
    apply map_eq_self_of_all
    intro m hm
    exact stripStrictatime_eq_self m (hclean m hm).2
  have hcg : (shapeGVisor spec o).cgroupsPath ≠ "" := by
    simp only [shapeGVisor]
    split
    · exact slash_append_ne_empty _
    · next hne => exact fun heq => hne (beq_iff_eq.mpr heq)
  have hcgbeq : ((shapeGVisor spec o).cgroupsPath == "") = false := beq_false_of_ne hcg
  have hmounts : (shapeGVisor (shapeGVisor spec o) o).mounts = (shapeGVisor spec o).mounts := by
    change
      (if o.memoryBytes > 0 then
        capFirstTmpMount o.memoryBytes
          (((shapeGVisor spec o).mounts.filter (fun m => !isDroppedGVisorMount m)).map stripStrictatime)
      else
        ((shapeGVisor spec o).mounts.filter (fun m => !isDroppedGVisorMount m)).map stripStrictatime)
      = (shapeGVisor spec o).mounts
    rw [hfilt, hmap]
    split
    · next hpos =>
        simp only [shapeGVisor, hpos, ↓reduceIte]
        exact capFirstTmpMount_idempotent o.memoryBytes _
    · rfl
  have hcg2 : (shapeGVisor (shapeGVisor spec o) o).cgroupsPath = (shapeGVisor spec o).cgroupsPath := by
    change
      (if (shapeGVisor spec o).cgroupsPath == "" then "/" ++ gvisorCgroupLeaf o.actorUID o.containerName
      else (shapeGVisor spec o).cgroupsPath)
      = (shapeGVisor spec o).cgroupsPath
    rw [hcgbeq]
    rfl
  simp only [shapeGVisor, OciSpec.mk.injEq, true_and] at hmounts hcg2 ⊢
  exact ⟨hmounts, hcg2⟩

private theorem replaceOrAppendMount_mem (m : Mount) (xs : List Mount) (z : Mount)
    (hz : z ∈ replaceOrAppendMount m xs) : z = m ∨ z ∈ xs := by
  induction xs with
  | nil => simp [replaceOrAppendMount] at hz; exact Or.inl hz
  | cons x xs ih =>
      simp only [replaceOrAppendMount] at hz
      split at hz
      · rcases List.mem_cons.mp hz with rfl | ht
        · exact Or.inl rfl
        · exact Or.inr (List.mem_cons_of_mem x ht)
      · rcases List.mem_cons.mp hz with rfl | ht
        · exact Or.inr List.mem_cons_self
        · exact (ih ht).imp id (List.mem_cons_of_mem x)

private theorem bindVolumes_preserves_nodev (base mode : String) (ms : List Mount)
    (vols : List VolumeMount)
    (h : ∀ m ∈ ms, m.mtype = "bind" → "nodev" ∈ m.options) :
    ∀ m ∈ bindVolumes base mode ms vols, m.mtype = "bind" → "nodev" ∈ m.options := by
  unfold bindVolumes
  induction vols generalizing ms with
  | nil => exact h
  | cons v vs ih =>
      simp only [List.foldl_cons]
      apply ih
      intro m hm hbt
      rcases replaceOrAppendMount_mem _ ms m hm with rfl | hin
      · simp
      · exact h m hin hbt

theorem buildSpec_binds_have_nodev (inp : BuildInput) (m : Mount)
    (hm : m ∈ (buildSpec inp).mounts) (hbt : m.mtype = "bind") :
    "nodev" ∈ m.options := by
  have h0 : ∀ x ∈ systemMounts, x.mtype = "bind" → "nodev" ∈ x.options := by decide
  have h1 := bindVolumes_preserves_nodev inp.actorDirs.durableDir "rw" _ inp.durableMounts h0
  have h2 := bindVolumes_preserves_nodev inp.actorDirs.externalDir "rw" _ inp.externalMounts h1
  have h3 := bindVolumes_preserves_nodev inp.actorDirs.systemInfoDir "ro" _ inp.systemInfoMounts h2
  have h4 := bindVolumes_preserves_nodev (imageVolumesHostDir inp.actorDirs inp.containerName) "ro" _ inp.imageMounts h3
  exact h4 m hm hbt

private theorem capFirstTmpMount_preserves_bind (mem : Int) (ms : List Mount)
    (m : Mount) (hm : m ∈ capFirstTmpMount mem ms) (hbt : m.mtype = "bind") : m ∈ ms := by
  induction ms with
  | nil => simp [capFirstTmpMount] at hm
  | cons x xs ih =>
      simp only [capFirstTmpMount] at hm
      split at hm
      · next htmp =>
          rcases List.mem_cons.mp hm with rfl | ht
          · simp only [Bool.and_eq_true, beq_iff_eq] at htmp
            simp [htmp.2] at hbt
          · exact List.mem_cons_of_mem x ht
      · rcases List.mem_cons.mp hm with rfl | ht
        · exact List.mem_cons_self
        · exact List.mem_cons_of_mem x (ih ht)

theorem shapeGVisor_preserves_bind_nodev (spec : OciSpec) (o : GVisorOptions)
    (h : ∀ m ∈ spec.mounts, m.mtype = "bind" → "nodev" ∈ m.options)
    (m : Mount) (hm : m ∈ (shapeGVisor spec o).mounts) (hbt : m.mtype = "bind") :
    "nodev" ∈ m.options := by
  have hkept : m ∈ (spec.mounts.filter (fun x => !isDroppedGVisorMount x)).map stripStrictatime := by
    simp only [shapeGVisor] at hm
    split at hm
    · exact capFirstTmpMount_preserves_bind o.memoryBytes _ m hm hbt
    · exact hm
  simp only [List.mem_map, List.mem_filter] at hkept
  rcases hkept with ⟨x, ⟨hx, _⟩, rfl⟩
  simp [stripStrictatime, List.mem_filter, h x hx hbt]

private theorem rewriteBindOpt_preserves (opt : String) (opts : List String)
    (hne : opt ≠ "bind") (h : opt ∈ opts) : opt ∈ opts.map rewriteBindOpt := by
  rw [List.mem_map]
  exact ⟨opt, h, by simp [rewriteBindOpt, hne]⟩

theorem shapeMicroVM_preserves_bind_nodev (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec)
    (hok : shapeMicroVM arch spec o = .ok out)
    (h : ∀ m ∈ spec.mounts, m.mtype = "bind" → "nodev" ∈ m.options)
    (m : Mount) (hm : m ∈ out.mounts) (hbt : m.mtype = "bind") :
    "nodev" ∈ m.options := by
  rcases shapeMicroVM_eq_ok arch spec o out hok with ⟨ms, hr, rfl⟩
  have hms : ∀ y ∈ ms, y.mtype = "bind" → "nodev" ∈ y.options := by
    intro y hy hyb
    rcases repointBindMounts_mem_inv _ _ _ _ hr y hy with ⟨hnb, _⟩ | ⟨m0, hm0, _, hm0b, rfl⟩
    · exact absurd hyb hnb
    · exact rewriteBindOpt_preserves "nodev" m0.options (by decide) (h m0 hm0 hm0b)
  cases hp : o.privileged with
  | true =>
      simp only [shapeMicroVMCore, shapeRootlessEngine, shapePrivileged, hp, ↓reduceIte,
        List.mem_append, List.mem_map, List.mem_singleton] at hm
      rcases hm with ⟨y, hy, rfl⟩ | rfl
      · unfold stripSysRo at hbt ⊢
        by_cases hsys : (y.destination == "/sys") = true
        · simp only [hsys, ↓reduceIte] at hbt ⊢
          simp [hms y hy hbt]
        · simp only [hsys] at hbt ⊢
          exact hms y hy hbt
      · simp [cgroup2RwMount] at hbt
  | false =>
      cases hu : o.unmaskedProcMount with
      | false =>
          simp only [shapeMicroVMCore, shapeRootlessEngine, hp, hu, Bool.false_eq_true,
            ↓reduceIte, Bool.not_false, List.mem_append, List.mem_map] at hm
          rcases hm with hy | ⟨d, _, rfl⟩
          · exact hms m hy hbt
          · simp [maskedDirMount] at hbt
      | true =>
          simp only [shapeMicroVMCore, shapeRootlessEngine, hp, hu, Bool.false_eq_true,
            ↓reduceIte, Bool.not_true, List.mem_append, List.mem_filter, List.mem_map,
            List.mem_singleton] at hm
          rcases hm with ⟨hy | ⟨d, _, rfl⟩, _⟩ | rfl
          · exact hms m hy hbt
          · simp [maskedDirMount] at hbt
          · simp [cgroup2RoMount] at hbt

theorem shapeMicroVM_preserves_bind_ro_non_sys (arch : Arch) (spec : OciSpec)
    (o : MicroVMOptions) (out : OciSpec) (dest : String)
    (hnsys : dest ≠ "/sys")
    (hok : shapeMicroVM arch spec o = .ok out)
    (h : ∀ m ∈ spec.mounts, m.mtype = "bind" → m.destination = dest → "ro" ∈ m.options)
    (m : Mount) (hm : m ∈ out.mounts) (hbt : m.mtype = "bind") (hd : m.destination = dest) :
    "ro" ∈ m.options := by
  rcases shapeMicroVM_eq_ok arch spec o out hok with ⟨ms, hr, rfl⟩
  have hms : ∀ y ∈ ms, y.mtype = "bind" → y.destination = dest → "ro" ∈ y.options := by
    intro y hy hyb hyd
    rcases repointBindMounts_mem_inv _ _ _ _ hr y hy with ⟨hnb, _⟩ | ⟨m0, hm0, _, hm0b, rfl⟩
    · exact absurd hyb hnb
    · exact rewriteBindOpt_preserves "ro" m0.options (by decide) (h m0 hm0 hm0b hyd)
  cases hp : o.privileged with
  | true =>
      simp only [shapeMicroVMCore, shapeRootlessEngine, shapePrivileged, hp, ↓reduceIte,
        List.mem_append, List.mem_map, List.mem_singleton] at hm
      rcases hm with ⟨y, hy, rfl⟩ | rfl
      · unfold stripSysRo at hbt hd ⊢
        by_cases hsys : (y.destination == "/sys") = true
        · simp only [hsys, ↓reduceIte] at hd
          exact absurd (hd.symm.trans (beq_iff_eq.mp hsys)) hnsys
        · simp only [hsys] at hbt hd ⊢
          exact hms y hy hbt hd
      · simp [cgroup2RwMount] at hbt
  | false =>
      cases hu : o.unmaskedProcMount with
      | false =>
          simp only [shapeMicroVMCore, shapeRootlessEngine, hp, hu, Bool.false_eq_true,
            ↓reduceIte, Bool.not_false, List.mem_append, List.mem_map] at hm
          rcases hm with hy | ⟨d, _, rfl⟩
          · exact hms m hy hbt hd
          · simp [maskedDirMount] at hbt
      | true =>
          simp only [shapeMicroVMCore, shapeRootlessEngine, hp, hu, Bool.false_eq_true,
            ↓reduceIte, Bool.not_true, List.mem_append, List.mem_filter, List.mem_map,
            List.mem_singleton] at hm
          rcases hm with ⟨hy | ⟨d, _, rfl⟩, _⟩ | rfl
          · exact hms m hy hbt hd
          · simp [maskedDirMount] at hbt
          · simp [cgroup2RoMount] at hbt

theorem shapeMicroVM_buildSpec_no_binds_ok (dirs : ActorDirs) (cname : String)
    (caps : List String) (arch : Arch) (o : MicroVMOptions) :
    ∃ out, shapeMicroVM arch (buildSpec ⟨dirs, cname, caps, [], [], [], []⟩) o = .ok out := by
  refine ⟨shapeMicroVMCore arch (buildSpec ⟨dirs, cname, caps, [], [], [], []⟩) o, ?_⟩
  simp [shapeMicroVM, buildSpec, bindVolumes, systemMounts, repointBindMounts]

theorem shapeMicroVM_buildSandbox_ok (arch : Arch) (o : MicroVMOptions) :
    ∃ out, shapeMicroVM arch buildSandbox o = .ok out ∧ out.capsEmptyInhAmb := by
  refine ⟨shapeMicroVMCore arch buildSandbox o, rfl, ?_⟩
  exact shapeMicroVM_preserves_empty_inh_amb arch buildSandbox o _ buildSandbox_empty_inh_amb rfl

/-! ## 5. GPU worker opt-in -/

theorem allSelOps_length : allSelOps.length = 9 := rfl

theorem allSelOps_complete (op : SelOp) : op ∈ allSelOps := by
  cases op <;> decide

theorem allSelOps_nodup : allSelOps.Nodup := by decide

private theorem gpuCountTriggers_current_implies_strict (val : String)
    (h : gpuCountTriggers .current val = true) : gpuCountTriggers .strict val = true := by
  unfold gpuCountTriggers at h ⊢
  cases hp : parseGoInt64 val with
  | none => rfl
  | some n =>
      simp only [hp, decide_eq_true_eq] at h ⊢
      omega

theorem isGPUWorker_current_implies_strict (w : GPUWorker)
    (h : isGPUWorker .current w = true) : isGPUWorker .strict w = true := by
  simp only [isGPUWorker, List.any_eq_true] at h ⊢
  rcases h with ⟨cls, hcls, hrep⟩
  refine ⟨cls, hcls, ?_⟩
  simp only [classReportsGPU, attrsReportGPU, Bool.or_eq_true, List.any_eq_true,
    Bool.and_eq_true] at hrep ⊢
  rcases hrep with ⟨a, ha, hk, ht⟩
  exact Or.inl ⟨a, ha, hk, gpuCountTriggers_current_implies_strict a.value ht⟩

private theorem gpuCountTriggers_strict_of_ne_zero (val : String)
    (h : parseGoInt64 val ≠ some 0) : gpuCountTriggers .strict val = true := by
  unfold gpuCountTriggers
  cases hp : parseGoInt64 val with
  | none => rfl
  | some n =>
      simp only [decide_eq_true_eq]
      intro hn
      exact h (hp.trans (congrArg some hn))

theorem isGPUWorker_strict_of_default_nonzero_or_malformed
    (w : GPUWorker) (cls : SandboxClassRuntimes) (a : Attr)
    (hcls : cls ∈ w.classes) (ha : a ∈ cls.defaultAttrs)
    (hk : a.key = attrNvidiaGPUCount) (hv : parseGoInt64 a.value ≠ some 0) :
    isGPUWorker .strict w = true := by
  simp only [isGPUWorker, classReportsGPU, attrsReportGPU, List.any_eq_true,
    Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq]
  exact ⟨cls, hcls, Or.inl ⟨a, ha, hk, gpuCountTriggers_strict_of_ne_zero a.value hv⟩⟩

theorem isGPUWorker_strict_of_restorable_nonzero_or_malformed
    (w : GPUWorker) (cls : SandboxClassRuntimes) (rt : List Attr) (a : Attr)
    (hcls : cls ∈ w.classes) (hrt : rt ∈ cls.restorableAttrs) (ha : a ∈ rt)
    (hk : a.key = attrNvidiaGPUCount) (hv : parseGoInt64 a.value ≠ some 0) :
    isGPUWorker .strict w = true := by
  simp only [isGPUWorker, classReportsGPU, attrsReportGPU, List.any_eq_true,
    Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq]
  exact ⟨cls, hcls, Or.inr ⟨rt, hrt, a, ha, hk, gpuCountTriggers_strict_of_ne_zero a.value hv⟩⟩

theorem isGPUWorker_strict_of_negative
    (w : GPUWorker) (cls : SandboxClassRuntimes) (a : Attr) (n : Int)
    (hcls : cls ∈ w.classes)
    (ha : a ∈ cls.defaultAttrs ∨ ∃ rt ∈ cls.restorableAttrs, a ∈ rt)
    (hk : a.key = attrNvidiaGPUCount)
    (hp : parseGoInt64 a.value = some n) (hneg : n < 0) :
    isGPUWorker .strict w = true := by
  have hne : parseGoInt64 a.value ≠ some 0 := by
    intro h0
    have : n = 0 := Option.some.inj (hp.symm.trans h0)
    omega
  rcases ha with hd | ⟨rt, hrt, hr⟩
  · exact isGPUWorker_strict_of_default_nonzero_or_malformed w cls a hcls hd hk hne
  · exact isGPUWorker_strict_of_restorable_nonzero_or_malformed w cls rt a hcls hrt hr hk hne

theorem isGPUWorker_strict_of_malformed
    (w : GPUWorker) (cls : SandboxClassRuntimes) (a : Attr)
    (hcls : cls ∈ w.classes)
    (ha : a ∈ cls.defaultAttrs ∨ ∃ rt ∈ cls.restorableAttrs, a ∈ rt)
    (hk : a.key = attrNvidiaGPUCount) (hp : parseGoInt64 a.value = none) :
    isGPUWorker .strict w = true := by
  have hne : parseGoInt64 a.value ≠ some 0 := by simp [hp]
  rcases ha with hd | ⟨rt, hrt, hr⟩
  · exact isGPUWorker_strict_of_default_nonzero_or_malformed w cls a hcls hd hk hne
  · exact isGPUWorker_strict_of_restorable_nonzero_or_malformed w cls rt a hcls hrt hr hk hne

theorem selectorRequiresKey_non_optin_ops (items : List Requirement) (key : String)
    (h : ∀ r ∈ items, r.key = key →
      r.op = .notIn ∨ r.op = .notEquals ∨ r.op = .doesNotExist
        ∨ r.op = .greaterThan ∨ r.op = .lessThan) :
    selectorRequiresKey (.reqs items) key = false := by
  simp only [selectorRequiresKey, List.any_eq_false, Bool.and_eq_true, beq_iff_eq, not_and]
  intro r hr hk
  rcases h r hr hk with hop | hop | hop | hop | hop <;> simp [hop, SelOp.requiresKey]

theorem strict_non_opted_in_never_on_gpu_worker (w : GPUWorker) (tmpl actor : Selector)
    (hgpu : isGPUWorker .strict w = true) (hno : actorOptedIn tmpl actor = false) :
    matchesGPUOptIn .strict w tmpl actor = false
      ∧ gpuEligible .strict w tmpl actor = false := by
  simp [gpuEligible, matchesGPUOptIn, hgpu, hno]

theorem strict_negative_ops_never_on_gpu_worker (w : GPUWorker)
    (tItems aItems : List Requirement)
    (hgpu : isGPUWorker .strict w = true)
    (ht : ∀ r ∈ tItems, r.key = nvidiaGPULabelKey →
      r.op = .notIn ∨ r.op = .notEquals ∨ r.op = .doesNotExist
        ∨ r.op = .greaterThan ∨ r.op = .lessThan)
    (ha : ∀ r ∈ aItems, r.key = nvidiaGPULabelKey →
      r.op = .notIn ∨ r.op = .notEquals ∨ r.op = .doesNotExist
        ∨ r.op = .greaterThan ∨ r.op = .lessThan) :
    gpuEligible .strict w (.reqs tItems) (.reqs aItems) = false := by
  have hno : actorOptedIn (.reqs tItems) (.reqs aItems) = false := by
    simp [actorOptedIn, selectorRequiresKey_non_optin_ops tItems _ ht,
      selectorRequiresKey_non_optin_ops aItems _ ha]
  exact (strict_non_opted_in_never_on_gpu_worker w _ _ hgpu hno).2

theorem selectorRequiresKey_sound (sel : Selector) (key : String)
    (lbls : List (String × String))
    (hreq : selectorRequiresKey sel key = true)
    (hmatch : selectorMatches sel lbls = true) :
    hasKey lbls key = true := by
  cases sel with
  | absent => simp [selectorRequiresKey] at hreq
  | nothing => simp [selectorRequiresKey] at hreq
  | reqs items =>
      simp only [selectorRequiresKey, List.any_eq_true, Bool.and_eq_true, beq_iff_eq] at hreq
      simp only [selectorMatches, List.all_eq_true] at hmatch
      rcases hreq with ⟨r, hr, hk, hop⟩
      have hm := hmatch r hr
      subst hk
      unfold reqMatches at hm
      unfold hasKey
      cases hrop : r.op <;> simp [hrop, SelOp.requiresKey] at hop <;>
        simp [hrop, hasKey] at hm <;>
        cases hl : lookupKV lbls r.key <;> simp [hl] at hm ⊢

theorem opted_in_never_on_unlabeled_worker (mode : GPUMode) (w : GPUWorker)
    (tmpl actor : Selector)
    (hopt : actorOptedIn tmpl actor = true)
    (hunl : hasKey w.labels nvidiaGPULabelKey = false) :
    gpuEligible mode w tmpl actor = false := by
  cases h : gpuEligible mode w tmpl actor with
  | false => rfl
  | true =>
      simp only [gpuEligible, Bool.and_eq_true] at h
      simp only [actorOptedIn, Bool.or_eq_true] at hopt
      rcases hopt with ht | ha
      · have := selectorRequiresKey_sound tmpl nvidiaGPULabelKey w.labels ht h.1.2
        simp [hunl] at this
      · have := selectorRequiresKey_sound actor nvidiaGPULabelKey w.labels ha h.2
        simp [hunl] at this

theorem strict_unlabeled_gpu_worker_rejects_all (w : GPUWorker) (tmpl actor : Selector)
    (hgpu : isGPUWorker .strict w = true)
    (hunl : hasKey w.labels nvidiaGPULabelKey = false) :
    gpuEligible .strict w tmpl actor = false := by
  cases hopt : actorOptedIn tmpl actor with
  | false => exact (strict_non_opted_in_never_on_gpu_worker w tmpl actor hgpu hopt).2
  | true => exact opted_in_never_on_unlabeled_worker .strict w tmpl actor hopt hunl

private theorem parseDigitsBounded_le (limit : Nat) (cs : List Char) (acc n : Nat)
    (hacc : acc ≤ limit) (h : parseDigitsBounded limit cs acc = some n) : n ≤ limit := by
  induction cs generalizing acc with
  | nil =>
      simp [parseDigitsBounded] at h
      exact h ▸ hacc
  | cons c cs ih =>
      unfold parseDigitsBounded at h
      cases hd : asciiDigit? c with
      | none => simp [hd] at h
      | some d =>
          simp only [hd] at h
          split at h
          · simp at h
          · next hle => exact ih _ (by omega) h

theorem parseGoInt64_bounds (s : String) (n : Int)
    (h : parseGoInt64 s = some n) : minInt64 ≤ n ∧ n ≤ maxInt64 := by
  unfold parseGoInt64 at h
  split at h
  · simp only [Option.map_eq_some_iff] at h
    rcases h with ⟨k, hk, rfl⟩
    have hle := parseDigitsBounded_le minInt64Mag _ 0 k (by omega) hk
    simp only [minInt64Mag, minInt64, maxInt64, Int.ofNat_eq_natCast] at hle ⊢
    omega
  · simp only [Option.map_eq_some_iff] at h
    rcases h with ⟨k, hk, rfl⟩
    have hle := parseDigitsBounded_le maxInt64Nat _ 0 k (by omega) hk
    simp only [maxInt64Nat, minInt64, maxInt64, Int.ofNat_eq_natCast] at hle ⊢
    omega
  · simp only [Option.map_eq_some_iff] at h
    rcases h with ⟨k, hk, rfl⟩
    have hle := parseDigitsBounded_le maxInt64Nat _ 0 k (by omega) hk
    simp only [maxInt64Nat, minInt64, maxInt64, Int.ofNat_eq_natCast] at hle ⊢
    omega
  · simp at h

/-! ## 6. Counterexamples and tight non-vacuity witnesses -/

theorem counterexample_negative_gpu_count :
    let w : GPUWorker :=
      { classes := [⟨[⟨attrNvidiaGPUCount, "-1"⟩], []⟩]
      , labels := [(nvidiaGPULabelKey, "true")] }
    parseGoInt64 "-1" = some (-1)
      ∧ isGPUWorker .current w = false
      ∧ isGPUWorker .strict w = true
      ∧ gpuEligible .current w .absent .absent = true
      ∧ gpuEligible .strict w .absent .absent = false := by
  decide

theorem counterexample_restorable_gpu_count :
    let w : GPUWorker :=
      { classes := [⟨[⟨attrNvidiaGPUCount, "0"⟩], [[⟨attrNvidiaGPUCount, "1"⟩]]⟩]
      , labels := [(nvidiaGPULabelKey, "true")] }
    isGPUWorker .current w = false
      ∧ isGPUWorker .strict w = true
      ∧ gpuEligible .current w .absent .absent = true
      ∧ gpuEligible .strict w .absent .absent = false := by
  decide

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
      ∧ allowsTemplate GateSet.all false [privEmptyCaps] = false := by
  decide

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
      ∧ endToEndAllows ⟨true, true, false⟩ false .microvm .run [both] = true := by
  decide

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
      ∧ nvproxyCommand "delete" = false := by
  decide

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
      ∧ gpuEligible .strict cpuW .absent .absent = true := by
  decide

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
      ∧ gpuEligible .strict gpuW gtSel ltSel = false := by
  decide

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
      ∧ maskedDirMount "/sys/firmware" ∉ vmUnm.mounts := by
  decide

end SubstrateFormal.Privilege.Proofs
