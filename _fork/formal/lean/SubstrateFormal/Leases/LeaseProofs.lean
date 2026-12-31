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

import SubstrateFormal.Leases.LeaseModel

/-!
# Image provider lease proofs

Proof bodies backing `SubstrateFormal.Leases.LeaseSpec`. Reviewers inspect
`LeaseSpec.lean`; the Lean kernel and `lake check` verify this file.
-/

namespace SubstrateFormal.Leases.Proofs

open SubstrateFormal.Leases

/-! ## Association-list lemmas -/

section ListLemmas

variable {Id : Type} [DecidableEq Id]

private def UniqueKeys (xs : List (LeaseEntry Id)) : Prop :=
  ∀ e1 ∈ xs, ∀ e2 ∈ xs, e1.leaseId = e2.leaseId → e1.image = e2.image

omit [DecidableEq Id] in
private theorem uniqueKeys_nil : UniqueKeys ([] : List (LeaseEntry Id)) := by
  intro _ h; cases h

private theorem mem_removeKey {xs : List (LeaseEntry Id)} {lid : Id} {e : LeaseEntry Id} :
    e ∈ removeKey xs lid ↔ e ∈ xs ∧ e.leaseId ≠ lid := by
  simp [removeKey, List.mem_filter]

private theorem mem_putEntry {xs : List (LeaseEntry Id)} {lid img : Id} {e : LeaseEntry Id} :
    e ∈ putEntry xs lid img ↔ e = ⟨lid, img⟩ ∨ (e ∈ xs ∧ e.leaseId ≠ lid) := by
  simp [putEntry, mem_removeKey]

private theorem uniqueKeys_removeKey {xs : List (LeaseEntry Id)} {lid : Id}
    (hu : UniqueKeys xs) : UniqueKeys (removeKey xs lid) :=
  fun e1 h1 e2 h2 heq => hu e1 (mem_removeKey.mp h1).1 e2 (mem_removeKey.mp h2).1 heq

private theorem uniqueKeys_putEntry {xs : List (LeaseEntry Id)} {lid img : Id}
    (hu : UniqueKeys xs) : UniqueKeys (putEntry xs lid img) := by
  intro e1 h1 e2 h2 heq
  rcases mem_putEntry.mp h1 with rfl | ⟨hm1, hn1⟩ <;>
    rcases mem_putEntry.mp h2 with rfl | ⟨hm2, hn2⟩
  · rfl
  · exact absurd heq.symm hn2
  · exact absurd heq hn1
  · exact hu e1 hm1 e2 hm2 heq

private theorem lookupKey_mem {xs : List (LeaseEntry Id)} {lid img : Id}
    (h : lookupKey xs lid = some img) : (⟨lid, img⟩ : LeaseEntry Id) ∈ xs := by
  induction xs with
  | nil => cases h
  | cons e rest ih =>
      simp only [lookupKey] at h
      split at h
      · next hk =>
          simp only [decide_eq_true_eq] at hk
          cases h; cases e; dsimp at hk; subst hk
          exact List.Mem.head _
      · exact List.Mem.tail _ (ih h)

private theorem mem_lookupKey_of_unique {xs : List (LeaseEntry Id)} {e : LeaseEntry Id}
    (hu : UniqueKeys xs) (hm : e ∈ xs) : lookupKey xs e.leaseId = some e.image := by
  induction xs with
  | nil => cases hm
  | cons x rest ih =>
      simp only [lookupKey]
      split
      · next hk =>
          simp only [decide_eq_true_eq] at hk
          rw [hu x (List.Mem.head _) e hm hk]
      · next hk =>
          simp only [decide_eq_true_eq] at hk
          rcases List.mem_cons.mp hm with rfl | hrest
          · exact absurd rfl hk
          · exact ih (fun a ha b hb => hu a (List.Mem.tail _ ha) b (List.Mem.tail _ hb)) hrest

private theorem lookupKey_removeKey_self (xs : List (LeaseEntry Id)) (lid : Id) :
    lookupKey (removeKey xs lid) lid = none := by
  cases h : lookupKey (removeKey xs lid) lid with
  | none => rfl
  | some img =>
      have := (mem_removeKey.mp (lookupKey_mem h)).2
      exact absurd rfl this

private theorem lookupKey_removeKey_ne {xs : List (LeaseEntry Id)} {lid k : Id}
    (hne : k ≠ lid) : lookupKey (removeKey xs lid) k = lookupKey xs k := by
  induction xs with
  | nil => rfl
  | cons e rest ih =>
      simp only [removeKey, List.filter_cons]
      by_cases he : e.leaseId = lid
      · simp [he, lookupKey, Ne.symm hne]
        exact ih
      · simp only [ne_eq, he, not_false_eq_true, decide_true, ↓reduceIte, lookupKey]
        split
        · rfl
        · exact ih

private theorem lookupKey_putEntry_self (xs : List (LeaseEntry Id)) (lid img : Id) :
    lookupKey (putEntry xs lid img) lid = some img := by
  simp [putEntry, lookupKey]

private theorem lookupKey_putEntry_ne {xs : List (LeaseEntry Id)} {lid img k : Id}
    (hne : k ≠ lid) : lookupKey (putEntry xs lid img) k = lookupKey xs k := by
  simp [putEntry, lookupKey, Ne.symm hne, lookupKey_removeKey_ne hne]

private theorem lookupKey_append_left {xs ys : List (LeaseEntry Id)} {k img : Id}
    (h : lookupKey xs k = some img) : lookupKey (xs ++ ys) k = some img := by
  induction xs with
  | nil => cases h
  | cons e rest ih =>
      simp only [List.cons_append, lookupKey] at h ⊢
      split at h <;> simp_all

private theorem hasKey_eq_true {xs : List (LeaseEntry Id)} {lid : Id} :
    hasKey xs lid = true ↔ ∃ img, lookupKey xs lid = some img := by
  unfold hasKey
  cases lookupKey xs lid <;> simp

private theorem hasKey_eq_false {xs : List (LeaseEntry Id)} {lid : Id} :
    hasKey xs lid = false ↔ lookupKey xs lid = none := by
  unfold hasKey
  cases lookupKey xs lid <;> simp

private theorem hasKey_of_mem {xs : List (LeaseEntry Id)} {e : LeaseEntry Id}
    (hm : e ∈ xs) : hasKey xs e.leaseId = true := by
  induction xs with
  | nil => cases hm
  | cons x rest ih =>
      simp only [hasKey, lookupKey]
      split
      · rfl
      · next hk =>
          simp only [decide_eq_true_eq] at hk
          rcases List.mem_cons.mp hm with rfl | hr
          · exact absurd rfl hk
          · exact ih hr

private theorem hasKey_removeKey_ne {xs : List (LeaseEntry Id)} {lid k : Id}
    (hne : k ≠ lid) : hasKey (removeKey xs lid) k = hasKey xs k := by
  simp [hasKey, lookupKey_removeKey_ne hne]

private theorem hasKey_putEntry_ne {xs : List (LeaseEntry Id)} {lid img k : Id}
    (hne : k ≠ lid) : hasKey (putEntry xs lid img) k = hasKey xs k := by
  simp [hasKey, lookupKey_putEntry_ne hne]

private theorem hasId_eq_true {xs : List Id} {x : Id} :
    hasId xs x = true ↔ x ∈ xs := by
  simp [hasId, List.any_eq_true]

private theorem mem_addId {xs : List Id} {x y : Id} :
    y ∈ addId xs x ↔ y = x ∨ y ∈ xs := by
  unfold addId
  cases hh : hasId xs x with
  | true =>
      have hx : x ∈ xs := hasId_eq_true.mp hh
      simp only [↓reduceIte]
      constructor
      · exact Or.inr
      · rintro (rfl | hy) <;> assumption
  | false =>
      simp

private theorem mem_removeId {xs : List Id} {x y : Id} :
    y ∈ removeId xs x ↔ y ∈ xs ∧ y ≠ x := by
  simp [removeId, List.mem_filter]

private theorem mem_dedupIds {xs : List Id} {x : Id} :
    x ∈ dedupIds xs ↔ x ∈ xs := by
  induction xs with
  | nil => simp [dedupIds]
  | cons y ys ih =>
      simp only [dedupIds, List.foldr_cons, mem_addId, List.mem_cons]
      exact or_congr_right ih

private theorem leaseCount_pos_of_mem {xs : List (LeaseEntry Id)} {e : LeaseEntry Id}
    (hm : e ∈ xs) : leaseCount xs e.image ≠ 0 := by
  unfold leaseCount
  have hf : e ∈ xs.filter (fun x => decide (x.image = e.image)) := by
    simp [List.mem_filter, hm]
  intro hz
  have hnil := List.eq_nil_of_length_eq_zero hz
  rw [hnil] at hf
  cases hf

/-! ## Reconcile theorem -/

theorem reconcile_matches_specs (cfg : Config) (s s' : State Id) (trigger : ReconcileTrigger)
    (hno : noInFlightPrepares s = true)
    (hstep : step cfg s (.reconcile trigger) = .ok s') :
    s'.pluginLeases = s'.specs ∧ s'.specs = s.specs ∧ orphanLeases s' = [] := by
  simp only [noInFlightPrepares, Bool.and_eq_true, List.isEmpty_iff] at hno
  rcases hno with ⟨⟨hif, haw⟩, hto⟩
  simp only [step, hif, haw, List.isEmpty_nil, Bool.and_self, Bool.not_true,
    Bool.false_eq_true, ↓reduceIte] at hstep
  split at hstep
  · cases hstep
  · cases hstep
    have hfilt : s.pluginLeases.filter (fun e =>
        s.timedOut.any (fun t => decide (t.image = e.image)) && !hasKey s.specs e.leaseId) = [] := by
      simp [hto]
    refine ⟨?_, rfl, ?_⟩
    · simp [hfilt]
    · simp only [orphanLeases, hfilt, List.append_nil]
      apply List.filter_eq_nil_iff.mpr
      intro e he
      simp [hasKey_of_mem he]

/-! ## Live-actor safety (all configs, all traces) -/

private def LiveInv (s : State Id) : Prop :=
  ∀ e ∈ s.liveActors,
    lookupKey s.specs e.leaseId = some e.image
      ∧ lookupKey s.pluginLeases e.leaseId = some e.image
      ∧ e.image ∈ s.mounts
      ∧ hasKey s.inFlight e.leaseId = false
      ∧ hasKey s.awaitingSpec e.leaseId = false
      ∧ hasKey s.timedOut e.leaseId = false

private theorem ne_of_lookup_some_and_hasKey_false {xs : List (LeaseEntry Id)} {lid img k : Id}
    (hs : lookupKey xs lid = some img) (hf : hasKey xs k = false) : k ≠ lid := by
  rintro rfl
  rw [hasKey_eq_false.mp hf] at hs
  cases hs

private theorem ne_of_hasKey_true_and_false {xs : List (LeaseEntry Id)} {lid k : Id}
    (ht : hasKey xs lid = true) (hf : hasKey xs k = false) : k ≠ lid := by
  rintro rfl
  rw [ht] at hf
  cases hf

private theorem step_preserves_liveInv (cfg : Config) {s s' : State Id} {a : Action Id}
    (hinv : LiveInv s) (hstep : step cfg s a = .ok s') : LiveInv s' := by
  cases a with
  | prepareStart lid img =>
      simp only [step] at hstep
      split at hstep; · cases hstep
      split at hstep; · cases hstep
      next hnl =>
      split at hstep; · cases hstep
      have hnlf : hasKey s.liveActors lid = false := Bool.eq_false_iff.mpr hnl
      have finish : s' = { s with inFlight := putEntry s.inFlight lid img } → LiveInv s' := by
        rintro rfl e he
        rcases hinv e he with ⟨h1, h2, h3, h4, h5, h6⟩
        have hne : e.leaseId ≠ lid := (ne_of_hasKey_true_and_false (hasKey_of_mem he) hnlf).symm
        exact ⟨h1, h2, h3, by rw [hasKey_putEntry_ne hne]; exact h4, h5, h6⟩
      split at hstep
      · split at hstep
        · cases hstep; exact finish rfl
        · cases hstep
      · cases hstep; exact finish rfl
  | prepareOk lid img =>
      simp only [step] at hstep
      split at hstep
      · next hs =>
          simp only [decide_eq_true_eq] at hs
          cases hstep
          intro e he
          rcases hinv e he with ⟨h1, h2, h3, h4, h5, h6⟩
          have hne := ne_of_lookup_some_and_hasKey_false hs h4
          exact ⟨h1, by rw [lookupKey_putEntry_ne hne]; exact h2,
            mem_addId.mpr (Or.inr h3),
            by rw [hasKey_removeKey_ne hne]; exact h4,
            by rw [hasKey_putEntry_ne hne]; exact h5, h6⟩
      · cases hstep
  | prepareTimeout lid img alreadyHeld compensateOk =>
      simp only [step] at hstep
      split at hstep
      · next hs =>
          simp only [decide_eq_true_eq] at hs
          have hmounts : ∀ x : Id, x ∈ s.mounts →
              x ∈ (if alreadyHeld then addId s.mounts img else s.mounts) := by
            intro x hx
            cases alreadyHeld
            · exact hx
            · exact mem_addId.mpr (Or.inr hx)
          have htimed : ∀ k : Id, k ≠ lid → hasKey s.timedOut k = false →
              hasKey (if alreadyHeld then s.timedOut else putEntry s.timedOut lid img) k = false := by
            intro k hne hk
            cases alreadyHeld
            · simp only [Bool.false_eq_true, ↓reduceIte, hasKey_putEntry_ne hne]; exact hk
            · exact hk
          split at hstep
          · cases hstep
            intro e he
            rcases hinv e he with ⟨h1, h2, h3, h4, h5, h6⟩
            have hne := ne_of_lookup_some_and_hasKey_false hs h4
            refine ⟨?_, by rw [lookupKey_putEntry_ne hne]; exact h2,
              hmounts e.image h3,
              by rw [hasKey_removeKey_ne hne]; exact h4, h5,
              htimed e.leaseId hne h6⟩
            dsimp only; split
            · exact h1
            · rw [lookupKey_putEntry_ne hne]; exact h1
          · split at hstep
            · cases hstep
              intro e he
              rcases hinv e he with ⟨h1, h2, h3, h4, h5, h6⟩
              have hne := ne_of_lookup_some_and_hasKey_false hs h4
              exact ⟨h1, by rw [lookupKey_removeKey_ne hne]; exact h2,
                hmounts e.image h3,
                by rw [hasKey_removeKey_ne hne]; exact h4, h5,
                htimed e.leaseId hne h6⟩
            · cases hstep
              intro e he
              rcases hinv e he with ⟨h1, h2, h3, h4, h5, h6⟩
              have hne := ne_of_lookup_some_and_hasKey_false hs h4
              exact ⟨h1, h2, hmounts e.image h3,
                by rw [hasKey_removeKey_ne hne]; exact h4, h5,
                htimed e.leaseId hne h6⟩
      · cases hstep
  | prepareLateComplete lid img =>
      simp only [step] at hstep
      split at hstep
      · next hs =>
          simp only [decide_eq_true_eq] at hs
          split at hstep <;> cases hstep <;> intro e he
          · rcases hinv e he with ⟨h1, h2, h3, h4, h5, h6⟩
            have hne := ne_of_lookup_some_and_hasKey_false hs h6
            exact ⟨h1, h2, h3, h4, h5, by rw [hasKey_removeKey_ne hne]; exact h6⟩
          · rcases hinv e he with ⟨h1, h2, h3, h4, h5, h6⟩
            have hne := ne_of_lookup_some_and_hasKey_false hs h6
            exact ⟨h1, by rw [lookupKey_putEntry_ne hne]; exact h2,
              mem_addId.mpr (Or.inr h3), h4, h5,
              by rw [hasKey_removeKey_ne hne]; exact h6⟩
      · cases hstep
  | prepareLateAbort lid =>
      simp only [step] at hstep
      split at hstep
      · next ht =>
          cases hstep; intro e he
          rcases hinv e he with ⟨h1, h2, h3, h4, h5, h6⟩
          have hne := ne_of_hasKey_true_and_false ht h6
          exact ⟨h1, h2, h3, h4, h5, by rw [hasKey_removeKey_ne hne]; exact h6⟩
      · cases hstep
  | writeSpec lid img =>
      simp only [step] at hstep
      split at hstep
      · next hg =>
          simp only [Bool.and_eq_true, decide_eq_true_eq] at hg
          cases hstep; intro e he
          rcases hinv e he with ⟨h1, h2, h3, h4, h5, h6⟩
          have hne := ne_of_lookup_some_and_hasKey_false hg.1 h5
          exact ⟨by rw [lookupKey_putEntry_ne hne]; exact h1, h2, h3, h4,
            by rw [hasKey_removeKey_ne hne]; exact h5, h6⟩
      · cases hstep
  | abortPrepareOk lid =>
      simp only [step] at hstep
      split at hstep
      · next ht =>
          cases hstep; intro e he
          rcases hinv e he with ⟨h1, h2, h3, h4, h5, h6⟩
          have hne := ne_of_hasKey_true_and_false ht h5
          exact ⟨h1, by rw [lookupKey_removeKey_ne hne]; exact h2, h3, h4,
            by rw [hasKey_removeKey_ne hne]; exact h5, h6⟩
      · cases hstep
  | abortPrepareFail lid =>
      simp only [step] at hstep
      cases hs : lookupKey s.awaitingSpec lid with
      | none => simp [hs] at hstep
      | some img =>
          simp only [hs] at hstep
          split at hstep; · cases hstep
          cases hstep; intro e he
          rcases hinv e he with ⟨h1, h2, h3, h4, h5, h6⟩
          have hne := ne_of_lookup_some_and_hasKey_false hs h5
          refine ⟨?_, h2, h3, h4, by rw [hasKey_removeKey_ne hne]; exact h5, h6⟩
          dsimp only; split
          · exact h1
          · rw [lookupKey_putEntry_ne hne]; exact h1
  | startWorker lid img =>
      simp only [step] at hstep
      split at hstep
      · next hg =>
          simp only [Bool.and_eq_true, decide_eq_true_eq, Bool.not_eq_true',
            hasInFlightPrepare, Bool.or_eq_false_iff] at hg
          rcases hg with ⟨⟨⟨hsp, hpl⟩, hm⟩, ⟨hif, haw⟩, hto⟩
          cases hstep; intro e he
          rcases mem_putEntry.mp he with rfl | ⟨hrest, _⟩
          · exact ⟨hsp, hpl, hasId_eq_true.mp hm, hif, haw, hto⟩
          · exact hinv e hrest
      · cases hstep
  | stopWorker lid =>
      simp only [step] at hstep
      split at hstep
      · cases hstep; intro e he; exact hinv e (mem_removeKey.mp he).1
      · cases hstep
  | releaseOk lid =>
      simp only [step] at hstep
      split at hstep; · cases hstep
      split at hstep; · cases hstep
      next hnl =>
      cases hstep; intro e he
      rcases hinv e he with ⟨h1, h2, h3, h4, h5, h6⟩
      have hne := (ne_of_hasKey_true_and_false (hasKey_of_mem he) (Bool.eq_false_iff.mpr hnl)).symm
      exact ⟨h1, by rw [lookupKey_removeKey_ne hne]; exact h2, h3, h4, h5, h6⟩
  | releaseFail lid =>
      simp only [step] at hstep
      split at hstep; · cases hstep
      split at hstep; · cases hstep
      cases hstep; exact hinv
  | releaseNoSpec lid =>
      simp only [step] at hstep
      split at hstep; · cases hstep
      cases hstep; exact hinv
  | removeSpec lid =>
      simp only [step] at hstep
      split at hstep; · cases hstep
      split at hstep; · cases hstep
      next hnl =>
      split at hstep
      · cases hstep; intro e he
        rcases hinv e he with ⟨h1, h2, h3, h4, h5, h6⟩
        have hne := (ne_of_hasKey_true_and_false (hasKey_of_mem he) (Bool.eq_false_iff.mpr hnl)).symm
        exact ⟨by rw [lookupKey_removeKey_ne hne]; exact h1, h2, h3, h4, h5, h6⟩
      · split at hstep <;> cases hstep
  | reconcile trigger =>
      simp only [step] at hstep
      split at hstep; · cases hstep
      split at hstep; · cases hstep
      cases hstep; intro e he
      rcases hinv e he with ⟨h1, _, _, h4, h5, h6⟩
      have hmem : (⟨e.leaseId, e.image⟩ : LeaseEntry Id) ∈ s.specs := lookupKey_mem h1
      refine ⟨h1, lookupKey_append_left h1, ?_, h4, h5, h6⟩
      apply mem_dedupIds.mpr
      apply List.mem_map.mpr
      exact ⟨⟨e.leaseId, e.image⟩, List.mem_append_left _ hmem, rfl⟩
  | idleTimer img =>
      simp only [step] at hstep
      split at hstep
      · next hg =>
          simp only [Bool.and_eq_true, decide_eq_true_eq] at hg
          cases hstep; intro e he
          rcases hinv e he with ⟨h1, h2, h3, h4, h5, h6⟩
          have hne : e.image ≠ img := by
            intro heq
            have hpos := leaseCount_pos_of_mem (lookupKey_mem h2)
            dsimp at hpos
            rw [heq] at hpos
            exact hpos hg.1
          exact ⟨h1, h2, mem_removeId.mpr ⟨h3, hne⟩, h4, h5, h6⟩
      · cases hstep; exact hinv

theorem live_actor_lease_and_mount_safe (cfg : Config) (trace : List (Action Id)) (s : State Id)
    (hrun : runTrace cfg (initState Id) trace = .ok s) :
    ∀ e ∈ s.liveActors,
      lookupKey s.specs e.leaseId = some e.image
        ∧ lookupKey s.pluginLeases e.leaseId = some e.image
        ∧ e.image ∈ s.mounts := by
  have go : ∀ (s0 : State Id) (xs : List (Action Id)),
      LiveInv s0 → runTrace cfg s0 xs = .ok s → LiveInv s := by
    intro s0 xs
    induction xs generalizing s0 with
    | nil => intro hi hr; cases hr; exact hi
    | cons a rest ih =>
        intro hi hr
        simp only [runTrace] at hr
        cases hs : step cfg s0 a with
        | error _ => simp [hs] at hr
        | ok s1 =>
            simp only [hs] at hr
            exact ih s1 (step_preserves_liveInv cfg hi hs) hr
  have hinv := go (initState Id) trace (fun _ h => by cases h) hrun
  intro e he
  rcases hinv e he with ⟨h1, h2, h3, _, _, _⟩
  exact ⟨h1, h2, h3⟩

/-! ## Fixed-model lease tracking (all traces, unbounded `N`) -/

private def TrackedInv (s : State Id) : Prop :=
  UniqueKeys s.specs
    ∧ ∀ e ∈ s.pluginLeases,
        lookupKey s.awaitingSpec e.leaseId = some e.image
          ∨ lookupKey s.specs e.leaseId = some e.image

private theorem step_preserves_trackedInv {s s' : State Id} {a : Action Id}
    (hinv : TrackedInv s) (hstep : step fixedConfig s a = .ok s') : TrackedInv s' := by
  rcases hinv with ⟨hu, htr⟩
  cases a with
  | prepareStart lid img =>
      simp only [step] at hstep
      split at hstep; · cases hstep
      split at hstep; · cases hstep
      split at hstep; · cases hstep
      split at hstep
      · split at hstep
        · cases hstep; exact ⟨hu, htr⟩
        · cases hstep
      · cases hstep; exact ⟨hu, htr⟩
  | prepareOk lid img =>
      simp only [step] at hstep
      split at hstep
      · cases hstep
        refine ⟨hu, fun e he => ?_⟩
        rcases mem_putEntry.mp he with rfl | ⟨hm, hne⟩
        · exact Or.inl (lookupKey_putEntry_self _ _ _)
        · rcases htr e hm with h1 | h2
          · exact Or.inl (by rw [lookupKey_putEntry_ne hne]; exact h1)
          · exact Or.inr h2
      · cases hstep
  | prepareTimeout lid img alreadyHeld compensateOk =>
      simp only [step, fixedConfig, Bool.false_eq_true, ↓reduceIte] at hstep
      split at hstep
      · split at hstep
        · cases hstep
          refine ⟨uniqueKeys_putEntry hu, fun e he => ?_⟩
          rcases mem_putEntry.mp he with rfl | ⟨hm, hne⟩
          · exact Or.inr (lookupKey_putEntry_self _ _ _)
          · rcases htr e hm with h1 | h2
            · exact Or.inl h1
            · exact Or.inr (by rw [lookupKey_putEntry_ne hne]; exact h2)
        · split at hstep
          · cases hstep
            exact ⟨hu, fun e he => htr e (mem_removeKey.mp he).1⟩
          · cases hstep; exact ⟨hu, htr⟩
      · cases hstep
  | prepareLateComplete lid img =>
      simp only [step, fixedConfig, ↓reduceIte] at hstep
      split at hstep
      · cases hstep; exact ⟨hu, htr⟩
      · cases hstep
  | prepareLateAbort lid =>
      simp only [step] at hstep
      split at hstep
      · cases hstep; exact ⟨hu, htr⟩
      · cases hstep
  | writeSpec lid img =>
      simp only [step] at hstep
      split at hstep
      · next hg =>
          simp only [Bool.and_eq_true, decide_eq_true_eq, Bool.not_eq_true'] at hg
          rcases hg with ⟨haw, hnsp⟩
          cases hstep
          refine ⟨uniqueKeys_putEntry hu, fun e he => ?_⟩
          by_cases hke : e.leaseId = lid
          · rcases htr e he with h1 | h2
            · rw [hke, haw, Option.some.injEq] at h1
              subst h1
              exact Or.inr (by rw [hke, lookupKey_putEntry_self])
            · rw [hke, hasKey_eq_false.mp hnsp] at h2; cases h2
          · rcases htr e he with h1 | h2
            · exact Or.inl (by rw [lookupKey_removeKey_ne hke]; exact h1)
            · exact Or.inr (by rw [lookupKey_putEntry_ne hke]; exact h2)
      · cases hstep
  | abortPrepareOk lid =>
      simp only [step] at hstep
      split at hstep
      · cases hstep
        refine ⟨hu, fun e he => ?_⟩
        rcases mem_removeKey.mp he with ⟨hm, hne⟩
        rcases htr e hm with h1 | h2
        · exact Or.inl (by rw [lookupKey_removeKey_ne hne]; exact h1)
        · exact Or.inr h2
      · cases hstep
  | abortPrepareFail lid =>
      simp only [step, fixedConfig, Bool.false_eq_true, ↓reduceIte] at hstep
      cases haw : lookupKey s.awaitingSpec lid with
      | none => simp [haw] at hstep
      | some img =>
          simp only [haw] at hstep
          split at hstep; · cases hstep
          next hnsp =>
          have hnspf := Bool.eq_false_iff.mpr hnsp
          cases hstep
          refine ⟨uniqueKeys_putEntry hu, fun e he => ?_⟩
          by_cases hke : e.leaseId = lid
          · rcases htr e he with h1 | h2
            · rw [hke, haw, Option.some.injEq] at h1
              subst h1
              exact Or.inr (by rw [hke, lookupKey_putEntry_self])
            · rw [hke, hasKey_eq_false.mp hnspf] at h2; cases h2
          · rcases htr e he with h1 | h2
            · exact Or.inl (by rw [lookupKey_removeKey_ne hke]; exact h1)
            · exact Or.inr (by rw [lookupKey_putEntry_ne hke]; exact h2)
  | startWorker lid img =>
      simp only [step] at hstep
      split at hstep
      · cases hstep; exact ⟨hu, htr⟩
      · cases hstep
  | stopWorker lid =>
      simp only [step] at hstep
      split at hstep
      · cases hstep; exact ⟨hu, htr⟩
      · cases hstep
  | releaseOk lid =>
      simp only [step] at hstep
      split at hstep; · cases hstep
      split at hstep; · cases hstep
      cases hstep
      exact ⟨hu, fun e he => htr e (mem_removeKey.mp he).1⟩
  | releaseFail lid =>
      simp only [step] at hstep
      split at hstep; · cases hstep
      split at hstep; · cases hstep
      cases hstep; exact ⟨hu, htr⟩
  | releaseNoSpec lid =>
      simp only [step] at hstep
      split at hstep; · cases hstep
      cases hstep; exact ⟨hu, htr⟩
  | removeSpec lid =>
      simp only [step, fixedConfig, Bool.false_and, Bool.or_false] at hstep
      split at hstep; · cases hstep
      split at hstep; · cases hstep
      split at hstep
      · next hnpl =>
          simp only [Bool.not_eq_true'] at hnpl
          cases hstep
          refine ⟨uniqueKeys_removeKey hu, fun e he => ?_⟩
          have hne := (ne_of_hasKey_true_and_false (hasKey_of_mem he) hnpl).symm
          rcases htr e he with h1 | h2
          · exact Or.inl h1
          · exact Or.inr (by rw [lookupKey_removeKey_ne hne]; exact h2)
      · simp at hstep
  | reconcile trigger =>
      simp only [step] at hstep
      split at hstep; · cases hstep
      split at hstep; · cases hstep
      cases hstep
      refine ⟨hu, fun e he => ?_⟩
      rcases List.mem_append.mp he with hsp | hkt
      · exact Or.inr (mem_lookupKey_of_unique hu hsp)
      · exact htr e (List.mem_filter.mp hkt).1
  | idleTimer img =>
      simp only [step] at hstep
      split at hstep <;> cases hstep <;> exact ⟨hu, htr⟩

theorem fixed_every_lease_tracked (trace : List (Action Id)) (s : State Id)
    (hrun : runTrace fixedConfig (initState Id) trace = .ok s) :
    (∀ e ∈ s.pluginLeases,
        hasInFlightPrepare s e.leaseId = false →
        lookupKey s.specs e.leaseId = some e.image)
      ∧ orphanLeases s = [] := by
  have go : ∀ (s0 : State Id) (xs : List (Action Id)),
      TrackedInv s0 → runTrace fixedConfig s0 xs = .ok s → TrackedInv s := by
    intro s0 xs
    induction xs generalizing s0 with
    | nil => intro hi hr; cases hr; exact hi
    | cons a rest ih =>
        intro hi hr
        simp only [runTrace] at hr
        cases hs : step fixedConfig s0 a with
        | error _ => simp [hs] at hr
        | ok s1 =>
            simp only [hs] at hr
            exact ih s1 (step_preserves_trackedInv hi hs) hr
  have htr := (go (initState Id) trace ⟨uniqueKeys_nil, fun _ h => by cases h⟩ hrun).2
  have hmain : ∀ e ∈ s.pluginLeases,
      hasInFlightPrepare s e.leaseId = false →
      lookupKey s.specs e.leaseId = some e.image := by
    intro e he hnf
    simp only [hasInFlightPrepare, Bool.or_eq_false_iff] at hnf
    rcases htr e he with h1 | h2
    · rw [hasKey_eq_false.mp hnf.1.2] at h1; cases h1
    · exact h2
  refine ⟨hmain, ?_⟩
  apply List.filter_eq_nil_iff.mpr
  intro e he
  cases hnf : hasInFlightPrepare s e.leaseId with
  | true => simp
  | false =>
      have hsp := hmain e he hnf
      have hk : hasKey s.specs e.leaseId = true := hasKey_eq_true.mpr ⟨e.image, hsp⟩
      simp [hk]

theorem checkLiveSafety_iff (s : State Id) :
    checkLiveSafety s = true ↔
      ∀ e ∈ s.liveActors,
        lookupKey s.specs e.leaseId = some e.image
          ∧ lookupKey s.pluginLeases e.leaseId = some e.image
          ∧ e.image ∈ s.mounts := by
  simp [checkLiveSafety, List.all_eq_true, hasId_eq_true, and_assoc]

theorem checkAllTracked_iff (s : State Id) :
    checkAllTracked s = true ↔
      ∀ e ∈ s.pluginLeases,
        hasInFlightPrepare s e.leaseId = false →
        lookupKey s.specs e.leaseId = some e.image := by
  simp only [checkAllTracked, List.all_eq_true, Bool.or_eq_true, decide_eq_true_eq]
  constructor
  · intro h e he hnf
    rcases h e he with ht | hsp
    · rw [hnf] at ht; cases ht
    · exact hsp
  · intro h e he
    cases hnf : hasInFlightPrepare s e.leaseId with
    | true => exact Or.inl rfl
    | false => exact Or.inr (h e he hnf)

/-! ## Orphan persistence under `currentConfig` -/

private def StuckOrphan (s : State Id) (lid img : Id) : Prop :=
  lookupKey s.pluginLeases lid = some img
    ∧ img ∈ s.mounts
    ∧ hasKey s.specs lid = false
    ∧ hasKey s.liveActors lid = false
    ∧ hasKey s.inFlight lid = false
    ∧ hasKey s.awaitingSpec lid = false
    ∧ hasKey s.timedOut lid = false

private theorem current_step_preserves_orphan {s s' : State Id} {lid img : Id} {a : Action Id}
    (ho : StuckOrphan s lid img)
    (ha : a.isNonRestartWithoutReuse lid = true)
    (hstep : step currentConfig s a = .ok s') :
    StuckOrphan s' lid img := by
  rcases ho with ⟨hpl, hm, hsp, hlv, hif, haw, hto⟩
  cases a with
  | prepareStart l i =>
      simp only [Action.isNonRestartWithoutReuse, decide_eq_true_eq] at ha
      have hne : lid ≠ l := ha.symm
      simp only [step] at hstep
      split at hstep; · cases hstep
      split at hstep; · cases hstep
      split at hstep; · cases hstep
      have finish : s' = { s with inFlight := putEntry s.inFlight l i } → StuckOrphan s' lid img := by
        rintro rfl
        exact ⟨hpl, hm, hsp, hlv, by rw [hasKey_putEntry_ne hne]; exact hif, haw, hto⟩
      split at hstep
      · split at hstep
        · cases hstep; exact finish rfl
        · cases hstep
      · cases hstep; exact finish rfl
  | prepareOk l i =>
      simp only [step] at hstep
      split at hstep
      · next hs =>
          simp only [decide_eq_true_eq] at hs
          have hne := ne_of_lookup_some_and_hasKey_false hs hif
          cases hstep
          exact ⟨by rw [lookupKey_putEntry_ne hne]; exact hpl,
            mem_addId.mpr (Or.inr hm), hsp, hlv,
            by rw [hasKey_removeKey_ne hne]; exact hif,
            by rw [hasKey_putEntry_ne hne]; exact haw, hto⟩
      · cases hstep
  | prepareTimeout l i alreadyHeld compensateOk =>
      simp only [step, currentConfig, ↓reduceIte] at hstep
      split at hstep
      · next hs =>
          simp only [decide_eq_true_eq] at hs
          have hne := ne_of_lookup_some_and_hasKey_false hs hif
          have hm' : img ∈ (if alreadyHeld then addId s.mounts i else s.mounts) := by
            cases alreadyHeld
            · exact hm
            · exact mem_addId.mpr (Or.inr hm)
          have hto' : hasKey (if alreadyHeld then s.timedOut else putEntry s.timedOut l i) lid = false := by
            cases alreadyHeld
            · simp only [Bool.false_eq_true, ↓reduceIte, hasKey_putEntry_ne hne]; exact hto
            · exact hto
          split at hstep
          · cases hstep
            exact ⟨by rw [lookupKey_putEntry_ne hne]; exact hpl,
              hm', hsp, hlv,
              by rw [hasKey_removeKey_ne hne]; exact hif, haw, hto'⟩
          · split at hstep
            · cases hstep
              exact ⟨by rw [lookupKey_removeKey_ne hne]; exact hpl,
                hm', hsp, hlv,
                by rw [hasKey_removeKey_ne hne]; exact hif, haw, hto'⟩
            · cases hstep
              exact ⟨hpl, hm', hsp, hlv,
                by rw [hasKey_removeKey_ne hne]; exact hif, haw, hto'⟩
      · cases hstep
  | prepareLateComplete l i =>
      simp only [step, currentConfig, Bool.false_eq_true, ↓reduceIte] at hstep
      split at hstep
      · next hs =>
          simp only [decide_eq_true_eq] at hs
          have hne := ne_of_lookup_some_and_hasKey_false hs hto
          cases hstep
          exact ⟨by rw [lookupKey_putEntry_ne hne]; exact hpl,
            mem_addId.mpr (Or.inr hm), hsp, hlv, hif, haw,
            by rw [hasKey_removeKey_ne hne]; exact hto⟩
      · cases hstep
  | prepareLateAbort l =>
      simp only [step] at hstep
      split at hstep
      · next ht =>
          have hne := ne_of_hasKey_true_and_false ht hto
          cases hstep
          exact ⟨hpl, hm, hsp, hlv, hif, haw, by rw [hasKey_removeKey_ne hne]; exact hto⟩
      · cases hstep
  | writeSpec l i =>
      simp only [step] at hstep
      split at hstep
      · next hg =>
          simp only [Bool.and_eq_true, decide_eq_true_eq] at hg
          have hne := ne_of_lookup_some_and_hasKey_false hg.1 haw
          cases hstep
          exact ⟨hpl, hm, by rw [hasKey_putEntry_ne hne]; exact hsp, hlv, hif,
            by rw [hasKey_removeKey_ne hne]; exact haw, hto⟩
      · cases hstep
  | abortPrepareOk l =>
      simp only [step] at hstep
      split at hstep
      · next ht =>
          have hne := ne_of_hasKey_true_and_false ht haw
          cases hstep
          exact ⟨by rw [lookupKey_removeKey_ne hne]; exact hpl, hm, hsp, hlv, hif,
            by rw [hasKey_removeKey_ne hne]; exact haw, hto⟩
      · cases hstep
  | abortPrepareFail l =>
      simp only [step, currentConfig, ↓reduceIte] at hstep
      cases hs : lookupKey s.awaitingSpec l with
      | none => simp [hs] at hstep
      | some i =>
          simp only [hs] at hstep
          split at hstep; · cases hstep
          have hne := ne_of_lookup_some_and_hasKey_false hs haw
          cases hstep
          exact ⟨hpl, hm, hsp, hlv, hif, by rw [hasKey_removeKey_ne hne]; exact haw, hto⟩
  | startWorker l i =>
      simp only [step] at hstep
      split at hstep
      · next hg =>
          simp only [Bool.and_eq_true, decide_eq_true_eq] at hg
          have hne := ne_of_lookup_some_and_hasKey_false hg.1.1.1 hsp
          cases hstep
          exact ⟨hpl, hm, hsp, by rw [hasKey_putEntry_ne hne]; exact hlv, hif, haw, hto⟩
      · cases hstep
  | stopWorker l =>
      simp only [step] at hstep
      split at hstep
      · next ht =>
          have hne := ne_of_hasKey_true_and_false ht hlv
          cases hstep
          exact ⟨hpl, hm, hsp, by rw [hasKey_removeKey_ne hne]; exact hlv, hif, haw, hto⟩
      · cases hstep
  | releaseOk l =>
      simp only [step] at hstep
      split at hstep; · cases hstep
      next hhas =>
      split at hstep; · cases hstep
      have ht : hasKey s.specs l = true := by simpa using hhas
      have hne := ne_of_hasKey_true_and_false ht hsp
      cases hstep
      exact ⟨by rw [lookupKey_removeKey_ne hne]; exact hpl, hm, hsp, hlv, hif, haw, hto⟩
  | releaseFail l =>
      simp only [step] at hstep
      split at hstep; · cases hstep
      split at hstep; · cases hstep
      cases hstep; exact ⟨hpl, hm, hsp, hlv, hif, haw, hto⟩
  | releaseNoSpec l =>
      simp only [step] at hstep
      split at hstep; · cases hstep
      cases hstep; exact ⟨hpl, hm, hsp, hlv, hif, haw, hto⟩
  | removeSpec l =>
      simp only [step] at hstep
      split at hstep; · cases hstep
      next hhas =>
      split at hstep; · cases hstep
      split at hstep
      · have ht : hasKey s.specs l = true := by simpa using hhas
        have hne := ne_of_hasKey_true_and_false ht hsp
        cases hstep
        exact ⟨hpl, hm, by rw [hasKey_removeKey_ne hne]; exact hsp, hlv, hif, haw, hto⟩
      · split at hstep <;> cases hstep
  | reconcile trigger =>
      cases trigger with
      | socketReplaced => cases ha
      | periodic => simp [step, currentConfig] at hstep
  | idleTimer i =>
      simp only [step] at hstep
      split at hstep
      · next hg =>
          simp only [Bool.and_eq_true, decide_eq_true_eq] at hg
          have hne : img ≠ i := by
            intro heq
            have hpos := leaseCount_pos_of_mem (lookupKey_mem hpl)
            dsimp at hpos; rw [heq] at hpos
            exact hpos hg.1
          cases hstep
          exact ⟨hpl, mem_removeId.mpr ⟨hm, hne⟩, hsp, hlv, hif, haw, hto⟩
      · cases hstep; exact ⟨hpl, hm, hsp, hlv, hif, haw, hto⟩

private theorem current_run_preserves_orphan {s s' : State Id} {lid img : Id}
    {tail : List (Action Id)}
    (ho : StuckOrphan s lid img)
    (htail : ∀ a ∈ tail, a.isNonRestartWithoutReuse lid = true)
    (hrun : runTrace currentConfig s tail = .ok s') :
    StuckOrphan s' lid img := by
  induction tail generalizing s with
  | nil => cases hrun; exact ho
  | cons a rest ih =>
      simp only [runTrace] at hrun
      cases hs : step currentConfig s a with
      | error _ => simp [hs] at hrun
      | ok s1 =>
          simp only [hs] at hrun
          exact ih
            (current_step_preserves_orphan ho (htail a (List.Mem.head _)) hs)
            (fun b hb => htail b (List.Mem.tail _ hb))
            hrun

private theorem canDrain_false_of_lookup {s : State Id} {lid img : Id}
    (h : lookupKey s.pluginLeases lid = some img) : canDrain s = false := by
  unfold canDrain
  cases hpl : s.pluginLeases with
  | nil => simp [hpl, lookupKey] at h
  | cons _ _ => rfl

end ListLemmas

private def leakState : State Nat :=
  { pluginLeases := [⟨1, 10⟩], mounts := [10] }

private def leakTrace : List (Action Nat) :=
  [ .prepareStart 1 10
  , .prepareOk 1 10
  , .writeSpec 1 10
  , .startWorker 1 10
  , .stopWorker 1
  , .releaseFail 1
  , .removeSpec 1 ]

theorem current_drops_spec_leaks_lease :
    ∃ (trace : List (Action Nat)) (s : State Nat) (lid img : Nat),
      runTrace currentConfig (initState Nat) trace = .ok s
        ∧ runTrace { currentConfig with fenceLatePrepare := true } (initState Nat) trace = .ok s
        ∧ .releaseFail lid ∈ trace
        ∧ .removeSpec lid ∈ trace
        ∧ (∀ l i, .prepareLateComplete l i ∉ trace)
        ∧ (∀ l i ah co, .prepareTimeout l i ah co ∉ trace)
        ∧ (∀ l, .abortPrepareFail l ∉ trace)
        ∧ lookupKey s.pluginLeases lid = some img
        ∧ hasKey s.specs lid = false
        ∧ hasKey s.liveActors lid = false
        ∧ (∀ (tail : List (Action Nat)) (s' : State Nat),
            (∀ a ∈ tail, a.isNonRestartWithoutReuse lid = true) →
            runTrace currentConfig s tail = .ok s' →
            lookupKey s'.pluginLeases lid = some img
              ∧ img ∈ s'.mounts
              ∧ canDrain s' = false) := by
  refine ⟨leakTrace, leakState, 1, 10, rfl, rfl, by decide, by decide,
    fun l i => by simp [leakTrace], fun l i ah co => by simp [leakTrace],
    fun l => by simp [leakTrace], rfl, rfl, rfl, ?_⟩
  intro tail s' htail hrun
  have ho0 : StuckOrphan leakState 1 10 :=
    ⟨rfl, by simp [leakState], rfl, rfl, rfl, rfl, rfl⟩
  have ho := current_run_preserves_orphan ho0 htail hrun
  exact ⟨ho.1, ho.2.1, canDrain_false_of_lookup ho.1⟩

private def latePrepareTrace : List (Action Nat) :=
  [ .prepareStart 1 10
  , .prepareTimeout 1 10 false true
  , .prepareLateComplete 1 10 ]

theorem current_late_prepare_leaks_lease :
    ∃ (trace : List (Action Nat)) (s : State Nat) (lid img : Nat),
      runTrace currentConfig (initState Nat) trace = .ok s
        ∧ runTrace { currentConfig with dropSpecOnReleaseFail := false } (initState Nat) trace = .ok s
        ∧ .prepareTimeout lid img false true ∈ trace
        ∧ .prepareLateComplete lid img ∈ trace
        ∧ (∀ l, .releaseFail l ∉ trace)
        ∧ (∀ l, .abortPrepareFail l ∉ trace)
        ∧ lookupKey s.pluginLeases lid = some img
        ∧ hasKey s.specs lid = false
        ∧ hasKey s.liveActors lid = false
        ∧ (∀ (tail : List (Action Nat)) (s' : State Nat),
            (∀ a ∈ tail, a.isNonRestartWithoutReuse lid = true) →
            runTrace currentConfig s tail = .ok s' →
            lookupKey s'.pluginLeases lid = some img
              ∧ img ∈ s'.mounts
              ∧ canDrain s' = false) := by
  refine ⟨latePrepareTrace, leakState, 1, 10, rfl, rfl, by decide, by decide,
    fun l => by simp [latePrepareTrace], fun l => by simp [latePrepareTrace],
    rfl, rfl, rfl, ?_⟩
  intro tail s' htail hrun
  have ho0 : StuckOrphan leakState 1 10 :=
    ⟨rfl, by simp [leakState], rfl, rfl, rfl, rfl, rfl⟩
  have ho := current_run_preserves_orphan ho0 htail hrun
  exact ⟨ho.1, ho.2.1, canDrain_false_of_lookup ho.1⟩

/-! ## Bounded unleased-mount LRU eviction proofs -/

section EvictProofs

variable {Id : Type}

private theorem mem_insertByLastUsed {x m : MountEntry Id} {xs : List (MountEntry Id)} :
    m ∈ insertByLastUsed x xs ↔ m = x ∨ m ∈ xs := by
  induction xs with
  | nil => simp [insertByLastUsed]
  | cons y ys ih =>
      simp only [insertByLastUsed]
      split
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

private theorem mem_sortByLastUsed {m : MountEntry Id} {xs : List (MountEntry Id)} :
    m ∈ sortByLastUsed xs ↔ m ∈ xs := by
  induction xs with
  | nil => simp [sortByLastUsed]
  | cons x xs ih => simp [sortByLastUsed, mem_insertByLastUsed, ih]

private theorem length_insertByLastUsed (x : MountEntry Id) (xs : List (MountEntry Id)) :
    (insertByLastUsed x xs).length = xs.length + 1 := by
  induction xs with
  | nil => rfl
  | cons y ys ih =>
      simp only [insertByLastUsed]
      split <;> simp [ih]

private theorem length_sortByLastUsed (xs : List (MountEntry Id)) :
    (sortByLastUsed xs).length = xs.length := by
  induction xs with
  | nil => rfl
  | cons x xs ih => simp [sortByLastUsed, length_insertByLastUsed, ih]

private theorem pairwise_insertByLastUsed {x : MountEntry Id} {xs : List (MountEntry Id)}
    (hp : List.Pairwise (fun a b => a.lastUsed ≤ b.lastUsed) xs) :
    List.Pairwise (fun a b => a.lastUsed ≤ b.lastUsed) (insertByLastUsed x xs) := by
  induction xs with
  | nil => simp [insertByLastUsed]
  | cons y ys ih =>
      rcases List.pairwise_cons.mp hp with ⟨hy, hys⟩
      simp only [insertByLastUsed]
      split
      · next hle =>
          simp only [decide_eq_true_eq] at hle
          apply List.Pairwise.cons
          · intro z hz
            rcases List.mem_cons.mp hz with rfl | hzy
            · exact hle
            · exact Nat.le_trans hle (hy z hzy)
          · exact List.Pairwise.cons hy hys
      · next hgt =>
          simp only [decide_eq_true_eq] at hgt
          apply List.Pairwise.cons
          · intro z hz
            rcases mem_insertByLastUsed.mp hz with rfl | hzy
            · omega
            · exact hy z hzy
          · exact ih hys

private theorem pairwise_sortByLastUsed (xs : List (MountEntry Id)) :
    List.Pairwise (fun a b => a.lastUsed ≤ b.lastUsed) (sortByLastUsed xs) := by
  induction xs with
  | nil => exact List.Pairwise.nil
  | cons x xs ih => exact pairwise_insertByLastUsed ih

private theorem pairwise_drop_keeps_newer {xs : List (MountEntry Id)} {k : Nat}
    {m1 m2 : MountEntry Id}
    (hp : List.Pairwise (fun a b => a.lastUsed ≤ b.lastUsed) xs)
    (h1 : m1 ∈ xs.drop k) (h2 : m2 ∈ xs) (hlt : m1.lastUsed < m2.lastUsed) :
    m2 ∈ xs.drop k := by
  induction k generalizing xs with
  | zero => simpa using h2
  | succ k ih =>
      cases xs with
      | nil => simp at h1
      | cons x rest =>
          rcases List.pairwise_cons.mp hp with ⟨hx, hrest⟩
          simp only [List.drop_succ_cons] at h1 ⊢
          rcases List.mem_cons.mp h2 with rfl | h2r
          · have hle := hx m1 (List.mem_of_mem_drop h1)
            omega
          · exact ih hrest h1 h2r

private theorem unleased_partition_length (mounts : List (MountEntry Id)) :
    (mounts.filter (fun m => !m.leased && decide (m.reason = .deleted))).length
      + (mounts.filter (fun m => !m.leased && decide (m.reason = .suspended))).length
      = unleasedCount mounts := by
  induction mounts with
  | nil => rfl
  | cons m rest ih =>
      unfold unleasedCount at ih ⊢
      cases hl : m.leased <;> cases hr : m.reason <;> simp [hl, hr] <;> omega

private theorem ordered_all_unleased (mounts : List (MountEntry Id)) (m : MountEntry Id)
    (hm : m ∈ sortByLastUsed (mounts.filter (fun x => !x.leased && decide (x.reason = .deleted)))
            ++ sortByLastUsed (mounts.filter (fun x => !x.leased && decide (x.reason = .suspended)))) :
    m.leased = false ∧ m ∈ mounts := by
  rcases List.mem_append.mp hm with hd | hs
  · have hf := List.mem_filter.mp (mem_sortByLastUsed.mp hd)
    simp only [Bool.and_eq_true, Bool.not_eq_true'] at hf
    exact ⟨hf.2.1, hf.1⟩
  · have hf := List.mem_filter.mp (mem_sortByLastUsed.mp hs)
    simp only [Bool.and_eq_true, Bool.not_eq_true'] at hf
    exact ⟨hf.2.1, hf.1⟩

theorem evictUnleasedLRU_keeps_all_leased (cap : Nat) (mounts : List (MountEntry Id)) :
    (evictUnleasedLRU cap mounts).filter (fun m => m.leased) =
      mounts.filter (fun m => m.leased) := by
  unfold evictUnleasedLRU
  dsimp only
  rw [List.filter_append]
  have h1 : (mounts.filter (fun m => m.leased)).filter (fun m => m.leased) =
      mounts.filter (fun m => m.leased) := by
    apply List.filter_eq_self.mpr
    intro m hm
    exact (List.mem_filter.mp hm).2
  have h2 : ∀ k : Nat,
      ((sortByLastUsed (mounts.filter (fun m => !m.leased && decide (m.reason = .deleted)))
        ++ sortByLastUsed (mounts.filter (fun m => !m.leased && decide (m.reason = .suspended)))).drop
      k).filter (fun m => m.leased) = [] := by
    intro k
    apply List.filter_eq_nil_iff.mpr
    intro m hm
    have := (ordered_all_unleased mounts m (List.mem_of_mem_drop hm)).1
    simp [this]
  rw [h1, h2, List.append_nil]

theorem evictUnleasedLRU_leased_mem_iff (cap : Nat) (mounts : List (MountEntry Id))
    (m : MountEntry Id) (hl : m.leased = true) :
    m ∈ evictUnleasedLRU cap mounts ↔ m ∈ mounts := by
  have heq := evictUnleasedLRU_keeps_all_leased cap mounts
  have : (m ∈ (evictUnleasedLRU cap mounts).filter (fun x => x.leased)) ↔
      (m ∈ mounts.filter (fun x => x.leased)) := by rw [heq]
  simpa [List.mem_filter, hl] using this

theorem evictUnleasedLRU_unleased_count (cap : Nat) (mounts : List (MountEntry Id)) :
    unleasedCount (evictUnleasedLRU cap mounts) = min (unleasedCount mounts) cap := by
  unfold evictUnleasedLRU unleasedCount
  dsimp only
  rw [List.filter_append]
  have h1 : (mounts.filter (fun m => m.leased)).filter (fun m => !m.leased) = [] := by
    apply List.filter_eq_nil_iff.mpr
    intro m hm
    simp [(List.mem_filter.mp hm).2]
  have h2 : ∀ k : Nat,
      ((sortByLastUsed (mounts.filter (fun m => !m.leased && decide (m.reason = .deleted)))
        ++ sortByLastUsed (mounts.filter (fun m => !m.leased && decide (m.reason = .suspended)))).drop
      k).filter (fun m => !m.leased) =
      (sortByLastUsed (mounts.filter (fun m => !m.leased && decide (m.reason = .deleted)))
        ++ sortByLastUsed (mounts.filter (fun m => !m.leased && decide (m.reason = .suspended)))).drop k := by
    intro k
    apply List.filter_eq_self.mpr
    intro m hm
    simp [(ordered_all_unleased mounts m (List.mem_of_mem_drop hm)).1]
  rw [h1, h2, List.nil_append, List.length_drop, List.length_append,
    length_sortByLastUsed, length_sortByLastUsed]
  have hp := unleased_partition_length mounts
  unfold unleasedCount at hp
  omega

theorem evictUnleasedLRU_unleased_le_cap (cap : Nat) (mounts : List (MountEntry Id)) :
    unleasedCount (evictUnleasedLRU cap mounts) ≤ cap := by
  rw [evictUnleasedLRU_unleased_count]
  exact Nat.min_le_right _ _

theorem evictUnleasedLRU_subset (cap : Nat) (mounts : List (MountEntry Id))
    (m : MountEntry Id) (hm : m ∈ evictUnleasedLRU cap mounts) :
    m ∈ mounts := by
  unfold evictUnleasedLRU at hm
  dsimp only at hm
  rcases List.mem_append.mp hm with hl | hu
  · exact (List.mem_filter.mp hl).1
  · exact (ordered_all_unleased mounts m (List.mem_of_mem_drop hu)).2

private theorem nodup_filter {p : MountEntry Id → Bool} {xs : List (MountEntry Id)}
    (h : xs.Nodup) : (xs.filter p).Nodup := by
  induction xs with
  | nil => exact List.Pairwise.nil
  | cons x rest ih =>
      rcases List.pairwise_cons.mp h with ⟨hx, hrest⟩
      simp only [List.filter_cons]
      split
      · exact List.Pairwise.cons (fun y hy => hx y (List.mem_filter.mp hy).1) (ih hrest)
      · exact ih hrest

private theorem nodup_insertByLastUsed {x : MountEntry Id} {xs : List (MountEntry Id)}
    (hx : x ∉ xs) (h : xs.Nodup) : (insertByLastUsed x xs).Nodup := by
  induction xs with
  | nil => simp [insertByLastUsed]
  | cons y ys ih =>
      rcases List.pairwise_cons.mp h with ⟨hy, hys⟩
      have hxy : x ≠ y := fun heq => hx (heq ▸ List.Mem.head _)
      have hxys : x ∉ ys := fun hm => hx (List.Mem.tail _ hm)
      simp only [insertByLastUsed]
      split
      · exact List.Pairwise.cons
          (fun z hz => by
            rcases List.mem_cons.mp hz with rfl | hzy
            · exact hxy
            · exact fun heq => hxys (heq ▸ hzy))
          (List.Pairwise.cons hy hys)
      · exact List.Pairwise.cons
          (fun z hz => by
            rcases mem_insertByLastUsed.mp hz with rfl | hzy
            · exact hxy.symm
            · exact hy z hzy)
          (ih hxys hys)

private theorem nodup_sortByLastUsed {xs : List (MountEntry Id)}
    (h : xs.Nodup) : (sortByLastUsed xs).Nodup := by
  induction xs with
  | nil => exact List.Pairwise.nil
  | cons x rest ih =>
      rcases List.pairwise_cons.mp h with ⟨hx, hrest⟩
      exact nodup_insertByLastUsed
        (fun hm => hx x (mem_sortByLastUsed.mp hm) rfl)
        (ih hrest)

theorem evictUnleasedLRU_nodup (cap : Nat) (mounts : List (MountEntry Id))
    (h : mounts.Nodup) : (evictUnleasedLRU cap mounts).Nodup := by
  unfold evictUnleasedLRU
  dsimp only
  have hleased := nodup_filter (p := fun m => m.leased) h
  have hdel := nodup_sortByLastUsed
    (nodup_filter (p := fun m => !m.leased && decide (m.reason = .deleted)) h)
  have hsusp := nodup_sortByLastUsed
    (nodup_filter (p := fun m => !m.leased && decide (m.reason = .suspended)) h)
  have hord : (sortByLastUsed (mounts.filter (fun m => !m.leased && decide (m.reason = .deleted)))
      ++ sortByLastUsed (mounts.filter (fun m => !m.leased && decide (m.reason = .suspended)))).Nodup := by
    rw [List.nodup_append]
    refine ⟨hdel, hsusp, fun a ha b hb heq => ?_⟩
    subst heq
    have h1 := (List.mem_filter.mp (mem_sortByLastUsed.mp ha)).2
    have h2 := (List.mem_filter.mp (mem_sortByLastUsed.mp hb)).2
    simp only [Bool.and_eq_true, decide_eq_true_eq] at h1 h2
    rw [h1.2] at h2
    cases h2.2
  rw [List.nodup_append]
  refine ⟨hleased, List.Pairwise.drop hord, fun a ha b hb heq => ?_⟩
  subst heq
  have h1 := (List.mem_filter.mp ha).2
  have h2 := (ordered_all_unleased mounts a (List.mem_of_mem_drop hb)).1
  rw [h1] at h2
  cases h2

theorem evictUnleasedLRU_deleted_before_suspended (cap : Nat) (mounts : List (MountEntry Id))
    (d s : MountEntry Id)
    (hd_kept : d ∈ evictUnleasedLRU cap mounts)
    (hd_unleased : d.leased = false)
    (hd_del : d.reason = .deleted)
    (hs_in : s ∈ mounts)
    (hs_unleased : s.leased = false)
    (hs_susp : s.reason = .suspended) :
    s ∈ evictUnleasedLRU cap mounts := by
  unfold evictUnleasedLRU at hd_kept ⊢
  dsimp only at hd_kept ⊢
  generalize sortByLastUsed (mounts.filter (fun m => !m.leased && decide (m.reason = .deleted))) = del at hd_kept ⊢
  generalize hsusp : sortByLastUsed (mounts.filter (fun m => !m.leased && decide (m.reason = .suspended))) = susp at hd_kept ⊢
  generalize (del ++ susp).length - cap = k at hd_kept ⊢
  rcases List.mem_append.mp hd_kept with hdl | hdu
  · have := (List.mem_filter.mp hdl).2; rw [hd_unleased] at this; cases this
  · rw [List.drop_append] at hdu ⊢
    rcases List.mem_append.mp hdu with hdd | hds
    · have hk : k < del.length := by
        by_cases hlt : k < del.length
        · exact hlt
        · have hnil : del.drop k = [] := List.drop_eq_nil_of_le (by omega)
          rw [hnil] at hdd; cases hdd
      have hzero : k - del.length = 0 := by omega
      rw [hzero, List.drop_zero]
      apply List.mem_append_right
      apply List.mem_append_right
      rw [← hsusp]
      apply mem_sortByLastUsed.mpr
      simp [List.mem_filter, hs_in, hs_unleased, hs_susp]
    · have hds' := List.mem_of_mem_drop hds
      rw [← hsusp] at hds'
      have hf := List.mem_filter.mp (mem_sortByLastUsed.mp hds')
      simp [hd_del] at hf

theorem evictUnleasedLRU_lru_within_tier (cap : Nat) (mounts : List (MountEntry Id))
    (m1 m2 : MountEntry Id)
    (h1_kept : m1 ∈ evictUnleasedLRU cap mounts)
    (h2_in : m2 ∈ mounts)
    (h1_u : m1.leased = false)
    (h2_u : m2.leased = false)
    (hreason : m1.reason = m2.reason)
    (hlt : m1.lastUsed < m2.lastUsed) :
    m2 ∈ evictUnleasedLRU cap mounts := by
  unfold evictUnleasedLRU at h1_kept ⊢
  dsimp only at h1_kept ⊢
  generalize hdel : sortByLastUsed (mounts.filter (fun m => !m.leased && decide (m.reason = .deleted))) = del at h1_kept ⊢
  generalize hsusp : sortByLastUsed (mounts.filter (fun m => !m.leased && decide (m.reason = .suspended))) = susp at h1_kept ⊢
  generalize (del ++ susp).length - cap = k at h1_kept ⊢
  rcases List.mem_append.mp h1_kept with hl | hu
  · have := (List.mem_filter.mp hl).2; rw [h1_u] at this; cases this
  · rw [List.drop_append] at hu ⊢
    apply List.mem_append_right
    rcases List.mem_append.mp hu with hd | hs
    · have hr1 : m1.reason = .deleted := by
        have hd' := List.mem_of_mem_drop hd
        rw [← hdel] at hd'
        have hf := List.mem_filter.mp (mem_sortByLastUsed.mp hd')
        simpa [h1_u] using hf.2
      have h2d : m2 ∈ del := by
        rw [← hdel]
        exact mem_sortByLastUsed.mpr (by simp [List.mem_filter, h2_in, h2_u, ← hreason, hr1])
      have hpw : List.Pairwise (fun a b => a.lastUsed ≤ b.lastUsed) del := by
        rw [← hdel]; exact pairwise_sortByLastUsed _
      exact List.mem_append_left _ (pairwise_drop_keeps_newer hpw hd h2d hlt)
    · have hr1 : m1.reason = .suspended := by
        have hs' := List.mem_of_mem_drop hs
        rw [← hsusp] at hs'
        have hf := List.mem_filter.mp (mem_sortByLastUsed.mp hs')
        simpa [h1_u] using hf.2
      have h2s : m2 ∈ susp := by
        rw [← hsusp]
        exact mem_sortByLastUsed.mpr (by simp [List.mem_filter, h2_in, h2_u, ← hreason, hr1])
      have hpw : List.Pairwise (fun a b => a.lastUsed ≤ b.lastUsed) susp := by
        rw [← hsusp]; exact pairwise_sortByLastUsed _
      exact List.mem_append_right _ (pairwise_drop_keeps_newer hpw hs h2s hlt)

end EvictProofs

/-! ## Non-vacuity witnesses -/

theorem witness_fixed_retry_after_failed_release :
    ∃ (beforeRetry : List (Action Nat)) (sMid s : State Nat),
      runTrace fixedConfig (initState Nat) beforeRetry = .ok sMid
        ∧ .releaseFail 1 ∈ beforeRetry
        ∧ lookupKey sMid.specs 1 = some 10
        ∧ lookupKey sMid.pluginLeases 1 = some 10
        ∧ (step fixedConfig sMid (.removeSpec 1)).isOk = false
        ∧ runTrace fixedConfig sMid [.releaseOk 1, .removeSpec 1, .idleTimer 10] = .ok s
        ∧ s.pluginLeases = []
        ∧ s.specs = []
        ∧ s.mounts = []
        ∧ canDrain s = true :=
  ⟨[ .prepareStart 1 10, .prepareOk 1 10, .writeSpec 1 10
   , .startWorker 1 10, .stopWorker 1, .releaseFail 1 ],
   { specs := [⟨1, 10⟩], failedRelease := [1], pluginLeases := [⟨1, 10⟩], mounts := [10] },
   {}, rfl, by decide, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem witness_live_actor_survives_idle_timer :
    ∃ (trace : List (Action Nat)) (s s' : State Nat),
      runTrace fixedConfig (initState Nat) trace = .ok s
        ∧ (⟨1, 10⟩ : LeaseEntry Nat) ∈ s.liveActors
        ∧ step fixedConfig s (.idleTimer 10) = .ok s'
        ∧ (⟨1, 10⟩ : LeaseEntry Nat) ∈ s'.liveActors
        ∧ lookupKey s'.pluginLeases 1 = some 10
        ∧ 10 ∈ s'.mounts :=
  let live : State Nat :=
    { specs := [⟨1, 10⟩], liveActors := [⟨1, 10⟩], pluginLeases := [⟨1, 10⟩], mounts := [10] }
  ⟨[ .prepareStart 1 10, .prepareOk 1 10, .writeSpec 1 10, .startWorker 1 10 ],
   live, live, rfl, by simp [live], rfl, by simp [live], rfl, by simp [live]⟩

theorem witness_reconcile_recovers_orphan :
    ∃ (trace : List (Action Nat)) (s s' : State Nat),
      runTrace currentConfig (initState Nat) trace = .ok s
        ∧ orphanLeases s ≠ []
        ∧ noInFlightPrepares s = true
        ∧ step currentConfig s (.reconcile .socketReplaced) = .ok s'
        ∧ orphanLeases s' = []
        ∧ canDrain s' = true :=
  ⟨leakTrace, leakState, {}, rfl, by decide, rfl, rfl, rfl, rfl⟩

theorem witness_evictUnleasedLRU_priority_and_lru :
    let mLeased : MountEntry Nat := ⟨1, true, .deleted, 0⟩
    let mDelOld : MountEntry Nat := ⟨2, false, .deleted, 1⟩
    let mDelNew : MountEntry Nat := ⟨3, false, .deleted, 9⟩
    let mSuspOld : MountEntry Nat := ⟨4, false, .suspended, 2⟩
    let input := [mDelNew, mSuspOld, mLeased, mDelOld]
    let kept2 := evictUnleasedLRU 2 input
    let kept1 := evictUnleasedLRU 1 input
    mLeased ∈ kept2 ∧ mSuspOld ∈ kept2 ∧ mDelNew ∈ kept2 ∧ mDelOld ∉ kept2
      ∧ unleasedCount kept2 = 2
      ∧ mLeased ∈ kept1 ∧ mSuspOld ∈ kept1 ∧ mDelNew ∉ kept1 ∧ mDelOld ∉ kept1
      ∧ unleasedCount kept1 = 1 := by
  decide

end SubstrateFormal.Leases.Proofs
