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

import SubstrateFormal.Jail.JailModel

/-!
# Proofs for the target jail isolation and exclusive ID-allocation model

Target post-VMM-escape jail containment and exclusive ID-allocation contract
(assuming a working Linux kernel and jailer). Proofs apply to this model;
conformance tests verify the specific production paths and inputs they exercise.
-/

namespace SubstrateFormal.Jail.Proofs

open SubstrateFormal.Jail

/-! ## Association-list lemmas -/

private theorem alistGet_mem {K V : Type} [DecidableEq K]
    {xs : List (K × V)} {k : K} {v : V} (h : alistGet xs k = some v) :
    (k, v) ∈ xs := by
  induction xs with
  | nil => simp [alistGet] at h
  | cons p rest ih =>
      rcases p with ⟨k', v'⟩
      simp only [alistGet] at h
      split at h
      · next heq =>
          subst heq
          cases h
          exact List.mem_cons_self
      · exact List.mem_cons_of_mem _ (ih h)

private theorem alistGet_of_mem_nodup {K V : Type} [DecidableEq K]
    {xs : List (K × V)} {k : K} {v : V}
    (hnd : (xs.map Prod.fst).Nodup) (hm : (k, v) ∈ xs) :
    alistGet xs k = some v := by
  induction xs with
  | nil => cases hm
  | cons p rest ih =>
      rcases p with ⟨k', v'⟩
      simp only [List.map_cons, List.nodup_cons] at hnd
      rcases hnd with ⟨hnot, hnd'⟩
      rcases List.mem_cons.mp hm with heq | hm'
      · cases heq
        simp [alistGet]
      · have hne : k' ≠ k := by
          intro heq
          subst heq
          exact hnot (List.mem_map_of_mem hm')
        simp [alistGet, hne, ih hnd' hm']

private theorem alistGet_del_self {K V : Type} [DecidableEq K]
    (xs : List (K × V)) (k : K) :
    alistGet (alistDel xs k) k = none := by
  induction xs with
  | nil => rfl
  | cons p rest ih =>
      rcases p with ⟨k', v'⟩
      by_cases h : k' = k
      · subst h; simpa [alistDel] using ih
      · simpa [alistDel, alistGet, h] using ih

private theorem alistGet_del_ne {K V : Type} [DecidableEq K]
    (xs : List (K × V)) {k k' : K} (hne : k' ≠ k) :
    alistGet (alistDel xs k) k' = alistGet xs k' := by
  induction xs with
  | nil => rfl
  | cons p rest ih =>
      rcases p with ⟨a, v⟩
      by_cases ha : a = k
      · subst ha
        have hak : a ≠ k' := Ne.symm hne
        simpa [alistDel, alistGet, hak] using ih
      · by_cases hak : a = k'
        · subst hak; simp [alistDel, alistGet, ha]
        · simpa [alistDel, alistGet, ha, hak] using ih

private theorem alistGet_put_self {K V : Type} [DecidableEq K]
    (xs : List (K × V)) (k : K) (v : V) :
    alistGet (alistPut xs k v) k = some v := by
  simp [alistPut, alistGet]

private theorem alistGet_put_ne {K V : Type} [DecidableEq K]
    (xs : List (K × V)) {k k' : K} (v : V) (hne : k' ≠ k) :
    alistGet (alistPut xs k v) k' = alistGet xs k' := by
  simp [alistPut, alistGet, Ne.symm hne, alistGet_del_ne xs hne]

private theorem nodup_map_fst_filter {K V : Type}
    {xs : List (K × V)} (f : K × V → Bool)
    (hnd : (xs.map Prod.fst).Nodup) :
    ((xs.filter f).map Prod.fst).Nodup := by
  induction xs with
  | nil => simp
  | cons p rest ih =>
      simp only [List.map_cons, List.nodup_cons] at hnd
      rcases hnd with ⟨hnot, hnd'⟩
      cases hf : f p with
      | false => simpa [List.filter_cons, hf] using ih hnd'
      | true =>
          simp only [List.filter_cons, hf, ↓reduceIte, List.map_cons, List.nodup_cons]
          refine ⟨?_, ih hnd'⟩
          intro hm
          rcases List.mem_map.mp hm with ⟨q, hq, hqf⟩
          exact hnot (List.mem_map.mpr ⟨q, (List.mem_filter.mp hq).1, hqf⟩)

private theorem nodup_map_fst_del {K V : Type} [DecidableEq K]
    {xs : List (K × V)} (k : K) (hnd : (xs.map Prod.fst).Nodup) :
    ((alistDel xs k).map Prod.fst).Nodup :=
  nodup_map_fst_filter _ hnd

private theorem nodup_map_fst_put {K V : Type} [DecidableEq K]
    {xs : List (K × V)} (k : K) (v : V) (hnd : (xs.map Prod.fst).Nodup) :
    ((alistPut xs k v).map Prod.fst).Nodup := by
  simp only [alistPut, List.map_cons, List.nodup_cons]
  refine ⟨?_, nodup_map_fst_del k hnd⟩
  intro hm
  rcases List.mem_map.mp hm with ⟨q, hq, hqf⟩
  have hne := (List.mem_filter.mp hq).2
  simp [hqf] at hne

private theorem alistGet_filter_key {K V : Type} [DecidableEq K]
    (xs : List (K × V)) (f : K → Bool) (k : K) (hk : f k = true) :
    alistGet (xs.filter (fun p => f p.1)) k = alistGet xs k := by
  induction xs with
  | nil => rfl
  | cons p rest ih =>
      rcases p with ⟨a, v⟩
      by_cases ha : a = k
      · subst ha; simp [hk, alistGet]
      · cases hfa : f a <;> simp [hfa, alistGet, ha, ih]

private theorem nodupB_iff {A : Type} [DecidableEq A] (xs : List A) :
    nodupB xs = true ↔ xs.Nodup := by
  induction xs with
  | nil => simp [nodupB]
  | cons x rest ih =>
      simp only [nodupB, Bool.and_eq_true, Bool.not_eq_true', List.any_eq_false,
        decide_eq_true_eq, List.nodup_cons, ih]
      constructor
      · rintro ⟨h1, h2⟩; exact ⟨fun hm => h1 x hm rfl, h2⟩
      · rintro ⟨h1, h2⟩; exact ⟨fun y hy heq => h1 (heq ▸ hy), h2⟩

/-! ## 1. Exclusive ID allocator proofs -/

theorem inRange_pos {r : IdRange} {u : Nat} (h : inRange r u = true) :
    0 < u ∧ r.base ≤ u ∧ u < r.base + r.span := by
  simp only [inRange, decide_eq_true_eq] at h
  exact ⟨Nat.lt_of_lt_of_le h.1 h.2.1, h.2.1, h.2.2⟩

theorem checkAllocInv_iff {Id : Type} [DecidableEq Id]
    (r : IdRange) (s : AllocState Id) :
    checkAllocInv r s = true ↔ AllocInv r s := by
  simp [checkAllocInv, AllocInv, nodupB_iff, Bool.and_eq_true, List.all_eq_true, and_assoc]

private theorem initAlloc_inv {Id : Type} [DecidableEq Id] (r : IdRange) :
    AllocInv r (initAlloc Id) := by
  simp [AllocInv, initAlloc]

private theorem processGone_no_proc {Id : Type} [DecidableEq Id]
    {s : AllocState Id} {a : Id} (hg : processGone s a = true)
    {p : Id × Nat} (hp : p ∈ s.liveProcs) : p.1 ≠ a := by
  simp only [processGone, List.all_eq_true, decide_eq_true_eq] at hg
  exact hg p hp

private theorem clearActorProcs_gone {Id : Type} [DecidableEq Id]
    (s : AllocState Id) (a : Id) :
    processGone (clearActorProcs s a) a = true := by
  simp [processGone, clearActorProcs, List.all_eq_true]

private theorem clearActorProcs_inv {Id : Type} [DecidableEq Id]
    {r : IdRange} {s : AllocState Id} (hinv : AllocInv r s) (a : Id) :
    AllocInv r (clearActorProcs s a) := by
  rcases hinv with ⟨hndI, hndA, hrng, hact, hproc⟩
  refine ⟨hndI, hndA, hrng, hact, ?_⟩
  intro p hp
  exact hproc p (List.mem_filter.mp hp).1

private theorem recoverAlloc_keptActors_eq {Id : Type} [DecidableEq Id]
    {r : IdRange} {s : AllocState Id} (hinv : AllocInv r s) :
    s.actorIds.filter (fun p => decide (alistGet s.idOwners p.2 = some p.1)) = s.actorIds := by
  apply List.filter_eq_self.mpr
  intro p hp
  simp [hinv.2.2.2.1 p hp]

private theorem stepAlloc_inv {Id : Type} [DecidableEq Id]
    {r : IdRange} {s s' : AllocState Id} {act : AllocAction Id}
    (hinv : AllocInv r s) (hstep : stepAlloc r s act = .ok s') :
    AllocInv r s' := by
  rcases hinv with ⟨hndI, hndA, hrng, hact, hproc⟩
  cases act with
  | claim a u =>
      simp only [stepAlloc] at hstep
      split at hstep
      · cases hstep
      · next hnr =>
          have hru : inRange r u = true := by simpa using hnr
          split at hstep
          · next u0 _ =>
              split at hstep
              · cases hstep; exact ⟨hndI, hndA, hrng, hact, hproc⟩
              · cases hstep
          · next haNone =>
              split at hstep
              · cases hstep
              · next huNone =>
                  cases hstep
                  refine ⟨nodup_map_fst_put u a hndI, nodup_map_fst_put a u hndA, ?_, ?_, ?_⟩
                  · intro p hp
                    rcases List.mem_cons.mp hp with heq | hp'
                    · subst heq; exact hru
                    · exact hrng p (List.mem_filter.mp hp').1
                  · intro p hp
                    rcases List.mem_cons.mp hp with heq | hp'
                    · subst heq; simp [alistGet_put_self]
                    · have hpm := (List.mem_filter.mp hp').1
                      have hown := hact p hpm
                      have hne : p.2 ≠ u := by
                        intro heq; rw [heq, huNone] at hown; cases hown
                      rw [alistGet_put_ne _ _ hne]; exact hown
                  · intro p hp
                    rcases hproc p hp with ⟨hown, haid⟩
                    have hneu : p.2 ≠ u := by
                      intro heq; rw [heq, huNone] at hown; cases hown
                    have hnea : p.1 ≠ a := by
                      intro heq; rw [heq, haNone] at haid; cases haid
                    exact ⟨by rw [alistGet_put_ne _ _ hneu]; exact hown,
                           by rw [alistGet_put_ne _ _ hnea]; exact haid⟩
  | spawn a u =>
      simp only [stepAlloc] at hstep
      split at hstep
      · next hok =>
          simp only [decide_eq_true_eq] at hok
          split at hstep
          · cases hstep; exact ⟨hndI, hndA, hrng, hact, hproc⟩
          · cases hstep
            refine ⟨hndI, hndA, hrng, hact, ?_⟩
            intro p hp
            rcases List.mem_cons.mp hp with heq | hp'
            · subst heq; exact hok
            · exact hproc p hp'
      · cases hstep
  | setLimit a u lim =>
      simp only [stepAlloc] at hstep
      split at hstep
      · cases hstep; exact ⟨hndI, hndA, hrng, hact, hproc⟩
      · cases hstep
  | primaryKill a ok =>
      simp only [stepAlloc] at hstep
      cases ok <;> simp at hstep <;> subst hstep
      · exact ⟨hndI, hndA, hrng, hact, hproc⟩
      · exact clearActorProcs_inv ⟨hndI, hndA, hrng, hact, hproc⟩ a
  | fallbackKill a ok =>
      simp only [stepAlloc] at hstep
      cases ok <;> simp at hstep <;> subst hstep
      · exact ⟨hndI, hndA, hrng, hact, hproc⟩
      · exact clearActorProcs_inv ⟨hndI, hndA, hrng, hact, hproc⟩ a
  | release a u =>
      simp only [stepAlloc] at hstep
      split at hstep
      · next hownU =>
          split at hstep
          · next hgone =>
              cases hstep
              refine ⟨nodup_map_fst_del u hndI, ?_, ?_, ?_, ?_⟩
              · dsimp only
                split
                · exact nodup_map_fst_del a hndA
                · exact hndA
              · intro p hp
                exact hrng p (List.mem_filter.mp hp).1
              · intro p hp
                dsimp only at hp ⊢
                by_cases hAu : alistGet s.actorIds a = some u
                · simp only [hAu, ↓reduceIte] at hp
                  rcases List.mem_filter.mp hp with ⟨hpm, hneA⟩
                  simp only [decide_eq_true_eq] at hneA
                  have hownP := hact p hpm
                  have hneU : p.2 ≠ u := by
                    intro heq; rw [heq, hownU] at hownP; cases hownP; exact hneA rfl
                  rw [alistGet_del_ne _ hneU]; exact hownP
                · simp only [hAu, ↓reduceIte] at hp
                  have hownP := hact p hp
                  have hneU : p.2 ≠ u := by
                    intro heq
                    rw [heq, hownU] at hownP
                    cases hownP
                    have hget := alistGet_of_mem_nodup hndA hp
                    rw [heq] at hget
                    exact hAu hget
                  rw [alistGet_del_ne _ hneU]; exact hownP
              · intro p hp
                have hneA : p.1 ≠ a := processGone_no_proc hgone hp
                rcases hproc p hp with ⟨hownP, haidP⟩
                have hneU : p.2 ≠ u := by
                  intro heq; rw [heq, hownU] at hownP; cases hownP; exact hneA rfl
                refine ⟨by rw [alistGet_del_ne _ hneU]; exact hownP, ?_⟩
                dsimp only
                split
                · rw [alistGet_del_ne _ hneA]; exact haidP
                · exact haidP
          · cases hstep
      · cases hstep; exact ⟨hndI, hndA, hrng, hact, hproc⟩
  | crashMidClaim a u =>
      simp only [stepAlloc] at hstep
      split at hstep
      · cases hstep
      · next hnr =>
          have hru : inRange r u = true := by simpa using hnr
          split at hstep
          · next hfree =>
              simp only [decide_eq_true_eq] at hfree
              cases hstep
              refine ⟨nodup_map_fst_put u a hndI, hndA, ?_, ?_, ?_⟩
              · intro p hp
                rcases List.mem_cons.mp hp with heq | hp'
                · subst heq; exact hru
                · exact hrng p (List.mem_filter.mp hp').1
              · intro p hp
                have hown := hact p hp
                have hne : p.2 ≠ u := by
                  intro heq; rw [heq, hfree.1] at hown; cases hown
                rw [alistGet_put_ne _ _ hne]; exact hown
              · intro p hp
                rcases hproc p hp with ⟨hown, haid⟩
                have hne : p.2 ≠ u := by
                  intro heq; rw [heq, hfree.1] at hown; cases hown
                exact ⟨by rw [alistGet_put_ne _ _ hne]; exact hown, haid⟩
          · cases hstep
  | crashMidRelease a u =>
      simp only [stepAlloc] at hstep
      split at hstep
      · next _ =>
          split at hstep
          · next hgone =>
              cases hstep
              refine ⟨hndI, nodup_map_fst_del a hndA, hrng, ?_, ?_⟩
              · intro p hp; exact hact p (List.mem_filter.mp hp).1
              · intro p hp
                have hneA : p.1 ≠ a := processGone_no_proc hgone hp
                rcases hproc p hp with ⟨hown, haid⟩
                exact ⟨hown, by rw [alistGet_del_ne _ hneA]; exact haid⟩
          · cases hstep
      · cases hstep
  | recover =>
      simp only [stepAlloc] at hstep
      cases hstep
      have hka := recoverAlloc_keptActors_eq ⟨hndI, hndA, hrng, hact, hproc⟩
      have hndKI : ((recoverAlloc s).idOwners.map Prod.fst).Nodup :=
        nodup_map_fst_filter _ hndI
      refine ⟨hndKI, ?_, ?_, ?_, ?_⟩
      · simp [recoverAlloc, hka, hndA]
      · intro p hp
        exact hrng p (List.mem_filter.mp hp).1
      · intro p hp
        simp only [recoverAlloc, hka] at hp
        have hown := hact p hp
        have hmemI := alistGet_mem hown
        have hgetA := alistGet_of_mem_nodup hndA hp
        apply alistGet_of_mem_nodup hndKI
        simp only [recoverAlloc, hka, List.mem_filter]
        exact ⟨hmemI, by simp [hgetA]⟩
      · intro p hp
        rcases hproc p hp with ⟨hown, haid⟩
        have hmemI := alistGet_mem hown
        refine ⟨?_, by simp [recoverAlloc, hka, haid]⟩
        apply alistGet_of_mem_nodup hndKI
        simp only [recoverAlloc, hka, List.mem_filter]
        exact ⟨hmemI, by simp [haid]⟩

private theorem runAlloc_inv_from {Id : Type} [DecidableEq Id]
    {r : IdRange} {s s' : AllocState Id} {trace : List (AllocAction Id)}
    (hinv : AllocInv r s) (hrun : runAlloc r s trace = .ok s') :
    AllocInv r s' := by
  induction trace generalizing s with
  | nil => simp [runAlloc] at hrun; subst hrun; exact hinv
  | cons act rest ih =>
      simp only [runAlloc] at hrun
      cases hs : stepAlloc r s act with
      | error e => simp [hs] at hrun
      | ok sm =>
          simp only [hs] at hrun
          exact ih (stepAlloc_inv hinv hs) hrun

theorem alloc_inv_reachable {Id : Type} [DecidableEq Id]
    (r : IdRange) (trace : List (AllocAction Id)) (s : AllocState Id)
    (hrun : runAlloc r (initAlloc Id) trace = .ok s) :
    AllocInv r s :=
  runAlloc_inv_from (initAlloc_inv r) hrun

private theorem holdsId_owner {Id : Type} [DecidableEq Id]
    {r : IdRange} {s : AllocState Id} (hinv : AllocInv r s)
    {a : Id} {u : Nat} (hh : holdsId s a u) :
    alistGet s.idOwners u = some a := by
  rcases hh with h | h | h
  · exact h
  · exact hinv.2.2.2.1 (a, u) (alistGet_mem h)
  · exact (hinv.2.2.2.2 (a, u) h).1

theorem alloc_exclusive_id {Id : Type} [DecidableEq Id]
    (r : IdRange) (trace : List (AllocAction Id)) (s : AllocState Id)
    (hrun : runAlloc r (initAlloc Id) trace = .ok s) :
    (∀ a b u, holdsId s a u → holdsId s b u → a = b)
      ∧ (∀ a u, holdsId s a u → inRange r u = true ∧ 0 < u) := by
  have hinv := alloc_inv_reachable r trace s hrun
  refine ⟨?_, ?_⟩
  · intro a b u ha hb
    have hoa := holdsId_owner hinv ha
    have hob := holdsId_owner hinv hb
    rw [hoa] at hob
    cases hob
    rfl
  · intro a u ha
    have hoa := holdsId_owner hinv ha
    have hr := hinv.2.2.1 (u, a) (alistGet_mem hoa)
    exact ⟨hr, (inRange_pos hr).1⟩

theorem alloc_stale_release_preserves_other {Id : Type} [DecidableEq Id]
    (r : IdRange) (s : AllocState Id) (a b : Id) (u : Nat)
    (hne : a ≠ b) (hown : alistGet s.idOwners u = some b) :
    ∃ s', stepAlloc r s (.release a u) = .ok s'
      ∧ alistGet s'.idOwners u = some b
      ∧ alistGet s'.actorIds b = alistGet s.actorIds b
      ∧ alistGet s'.limits u = alistGet s.limits u := by
  refine ⟨s, ?_, hown, rfl, rfl⟩
  have hnot : alistGet s.idOwners u ≠ some a := by
    intro heq; rw [hown] at heq; cases heq; exact hne rfl
  simp [stepAlloc, hnot]

theorem alloc_release_preserves_other_any {Id : Type} [DecidableEq Id]
    (r : IdRange) (s s' : AllocState Id) (a b : Id) (u u' : Nat)
    (hne : a ≠ b) (hown : alistGet s.idOwners u' = some b)
    (hstep : stepAlloc r s (.release a u) = .ok s') :
    alistGet s'.idOwners u' = some b
      ∧ alistGet s'.actorIds b = alistGet s.actorIds b
      ∧ alistGet s'.limits u' = alistGet s.limits u' := by
  simp only [stepAlloc] at hstep
  split at hstep
  · next hownU =>
      split at hstep
      · cases hstep
        have hneU : u' ≠ u := by
          intro heq; rw [heq, hownU] at hown; cases hown; exact hne rfl
        refine ⟨by rw [alistGet_del_ne _ hneU]; exact hown, ?_, alistGet_del_ne _ hneU⟩
        dsimp only
        split
        · exact alistGet_del_ne _ (Ne.symm hne)
        · rfl
      · cases hstep
  · cases hstep; exact ⟨hown, rfl, rfl⟩

theorem alloc_release_blocked_while_alive {Id : Type} [DecidableEq Id]
    (r : IdRange) (s : AllocState Id) (a : Id) (u u' : Nat)
    (hown : alistGet s.idOwners u = some a)
    (halive : (a, u') ∈ s.liveProcs) :
    (stepAlloc r s (.release a u)).isOk = false := by
  have hng : processGone s a = false := by
    cases hg : processGone s a with
    | false => rfl
    | true => exact absurd rfl (processGone_no_proc hg halive)
  simp [stepAlloc, hown, hng, Except.isOk, Except.toBool]

theorem alloc_live_proc_never_freed {Id : Type} [DecidableEq Id]
    (r : IdRange) (trace : List (AllocAction Id)) (s s' : AllocState Id)
    (a c : Id) (u : Nat)
    (hrun : runAlloc r (initAlloc Id) trace = .ok s)
    (halive : (a, u) ∈ s.liveProcs)
    (hstep : stepAlloc r s (.release c u) = .ok s') :
    alistGet s'.idOwners u = some a ∧ (a, u) ∈ s'.liveProcs := by
  have hinv := alloc_inv_reachable r trace s hrun
  have hown := (hinv.2.2.2.2 (a, u) halive).1
  by_cases hca : c = a
  · subst hca
    have hblk := alloc_release_blocked_while_alive r s c u u hown halive
    simp [hstep, Except.isOk, Except.toBool] at hblk
  · have hnot : alistGet s.idOwners u ≠ some c := by
      intro heq; rw [hown] at heq; cases heq; exact hca rfl
    simp [stepAlloc, hnot] at hstep
    subst hstep
    exact ⟨hown, halive⟩

theorem alloc_teardown_kill_before_release {Id : Type} [DecidableEq Id]
    (r : IdRange) (s : AllocState Id) (a : Id) (u : Nat)
    (hown : alistGet s.idOwners u = some a)
    (halive : (a, u) ∈ s.liveProcs)
    (primaryOk fallbackOk : Bool) :
    (primaryOk = false ∧ fallbackOk = false →
      (runAlloc r s (teardownSteps a u primaryOk fallbackOk)).isOk = false)
    ∧ (primaryOk = true ∨ fallbackOk = true →
      ∃ s', runAlloc r s (teardownSteps a u primaryOk fallbackOk) = .ok s'
        ∧ processGone s' a = true
        ∧ alistGet s'.idOwners u = none
        ∧ alistGet s'.limits u = none) := by
  constructor
  · rintro ⟨rfl, rfl⟩
    have hng : processGone s a = false := by
      cases hg : processGone s a with
      | false => rfl
      | true => exact absurd rfl (processGone_no_proc hg halive)
    simp [teardownSteps, runAlloc, stepAlloc, hown, hng, Except.isOk, Except.toBool]
  · intro hok
    let s' : AllocState Id :=
      { idOwners := alistDel s.idOwners u
      , actorIds := if alistGet s.actorIds a = some u then alistDel s.actorIds a else s.actorIds
      , limits := alistDel s.limits u
      , liveProcs := s.liveProcs.filter (fun p => decide (p.1 ≠ a)) }
    cases primaryOk with
    | true =>
        refine ⟨s', ?_, ?_, alistGet_del_self _ u, alistGet_del_self _ u⟩
        · simp [s', teardownSteps, runAlloc, stepAlloc, clearActorProcs, processGone, hown]
        · simp [s', processGone]
    | false =>
        have hfb : fallbackOk = true := by rcases hok with h | h <;> simp_all
        subst hfb
        refine ⟨s', ?_, ?_, alistGet_del_self _ u, alistGet_del_self _ u⟩
        · simp [s', teardownSteps, runAlloc, stepAlloc, clearActorProcs, processGone, hown]
        · simp [s', processGone]

theorem alloc_recover_clears_orphans_preserves_live {Id : Type} [DecidableEq Id]
    (r : IdRange) (trace : List (AllocAction Id)) (s s' : AllocState Id)
    (hrun : runAlloc r (initAlloc Id) trace = .ok s)
    (hstep : stepAlloc r s .recover = .ok s') :
    orphanIds s' = []
      ∧ s'.liveProcs = s.liveProcs
      ∧ (∀ a u, alistGet s.actorIds a = some u →
          alistGet s'.idOwners u = some a
            ∧ alistGet s'.actorIds a = some u
            ∧ alistGet s'.limits u = alistGet s.limits u) := by
  have hinv := alloc_inv_reachable r trace s hrun
  have hka := recoverAlloc_keptActors_eq hinv
  have hinv' := stepAlloc_inv hinv hstep
  simp only [stepAlloc] at hstep
  cases hstep
  refine ⟨?_, rfl, ?_⟩
  · apply List.filter_eq_nil_iff.mpr
    intro p hp
    simp only [recoverAlloc, hka, List.mem_filter, Bool.or_eq_true, decide_eq_true_eq,
      Bool.not_eq_true'] at hp
    rcases hp with ⟨hmemI, hmatch | hbusy⟩
    · simp [recoverAlloc, hka, hmatch]
    · simp only [idProcessGone, List.all_eq_false, decide_eq_true_eq, Decidable.not_not] at hbusy
      rcases hbusy with ⟨q, hq, hqu⟩
      rcases hinv.2.2.2.2 q hq with ⟨hownQ, haidQ⟩
      have hownP := alistGet_of_mem_nodup hinv.1 hmemI
      rw [hqu, hownP] at hownQ
      have hqp : p.2 = q.1 := Option.some.inj hownQ
      rw [hqu, ← hqp] at haidQ
      simp [recoverAlloc, hka, haidQ]
  · intro a u ha
    have ha' : alistGet (recoverAlloc s).actorIds a = some u := by
      simp [recoverAlloc, hka, ha]
    have hown' : alistGet (recoverAlloc s).idOwners u = some a :=
      hinv'.2.2.2.1 (a, u) (alistGet_mem ha')
    refine ⟨hown', ha', ?_⟩
    simp only [recoverAlloc]
    apply alistGet_filter_key s.limits (fun k => decide ((alistGet (recoverAlloc s).idOwners k).isSome)) u
    simp [hown']

/-! ## 2. Mount-table and path disjointness proofs -/

private theorem isPfx_refl {Seg : Type} [DecidableEq Seg] (p : Path Seg) :
    isPfx p p = true := by
  induction p with
  | nil => rfl
  | cons x xs ih => simp [isPfx, ih]

private theorem isPfx_trans {Seg : Type} [DecidableEq Seg]
    {p q r : Path Seg} (hpq : isPfx p q = true) (hqr : isPfx q r = true) :
    isPfx p r = true := by
  induction p generalizing q r with
  | nil => rfl
  | cons x xs ih =>
      cases q with
      | nil => simp [isPfx] at hpq
      | cons y ys =>
          cases r with
          | nil => simp [isPfx] at hqr
          | cons z zs =>
              simp only [isPfx, Bool.and_eq_true, decide_eq_true_eq] at hpq hqr ⊢
              exact ⟨hpq.1.trans hqr.1, ih hpq.2 hqr.2⟩

private theorem isPfx_total_on_common {Seg : Type} [DecidableEq Seg]
    {p q r : Path Seg} (hpr : isPfx p r = true) (hqr : isPfx q r = true) :
    isPfx p q = true ∨ isPfx q p = true := by
  induction p generalizing q r with
  | nil => exact Or.inl rfl
  | cons x xs ih =>
      cases q with
      | nil => exact Or.inr rfl
      | cons y ys =>
          cases r with
          | nil => simp [isPfx] at hpr
          | cons z zs =>
              simp only [isPfx, Bool.and_eq_true, decide_eq_true_eq] at hpr hqr
              have hxy : x = y := hpr.1.trans hqr.1.symm
              subst hxy
              rcases ih hpr.2 hqr.2 with h | h
              · exact Or.inl (by simp [isPfx, h])
              · exact Or.inr (by simp [isPfx, h])

private theorem isPfx_append_left {Seg : Type} [DecidableEq Seg]
    (p q : Path Seg) : isPfx p (p ++ q) = true := by
  induction p with
  | nil => rfl
  | cons x xs ih => simp [isPfx, ih]

private theorem isPfx_append_cancel {Seg : Type} [DecidableEq Seg]
    (base p q : Path Seg) : isPfx (base ++ p) (base ++ q) = isPfx p q := by
  induction base with
  | nil => rfl
  | cons x xs ih => simp [isPfx, ih]

private theorem isPfx_dropLast {Seg : Type} [DecidableEq Seg]
    {base p : Path Seg} (hp : isPfx base p = true)
    (hlen : p.length ≥ base.length + 1) :
    isPfx base p.dropLast = true := by
  induction base generalizing p with
  | nil => rfl
  | cons x xs ih =>
      cases p with
      | nil => simp [isPfx] at hp
      | cons y ys =>
          simp only [isPfx, Bool.and_eq_true, decide_eq_true_eq] at hp
          simp only [List.length_cons] at hlen
          have hys : ys ≠ [] := by
            intro h; subst h; simp at hlen
          rw [List.dropLast_cons_of_ne_nil hys]
          simp only [isPfx, Bool.and_eq_true, decide_eq_true_eq]
          exact ⟨hp.1, ih hp.2 (by omega)⟩

private theorem pathsOverlap_symm {Seg : Type} [DecidableEq Seg] (p q : Path Seg) :
    pathsOverlap p q = pathsOverlap q p := by
  simp [pathsOverlap, Bool.or_comm]

private theorem disjoint_of_disjoint_bases {Seg : Type} [DecidableEq Seg]
    {b1 b2 p q : Path Seg}
    (hb : pathsOverlap b1 b2 = false)
    (hp : isPfx b1 p = true) (hq : isPfx b2 q = true) :
    pathsOverlap p q = false := by
  cases hov : pathsOverlap p q with
  | false => rfl
  | true =>
      exfalso
      simp only [pathsOverlap, Bool.or_eq_true] at hov
      simp only [pathsOverlap, Bool.or_eq_false_iff] at hb
      rcases hov with hpq | hqp
      · rcases isPfx_total_on_common (isPfx_trans hp hpq) hq with h | h
        · rw [h] at hb; exact Bool.noConfusion hb.1
        · rw [h] at hb; exact Bool.noConfusion hb.2
      · rcases isPfx_total_on_common hp (isPfx_trans hq hqp) with h | h
        · rw [h] at hb; exact Bool.noConfusion hb.1
        · rw [h] at hb; exact Bool.noConfusion hb.2

private theorem disjoint_siblings {Seg : Type} [DecidableEq Seg]
    (base : Path Seg) {a b : Seg} (hne : a ≠ b) :
    pathsOverlap (base ++ [a]) (base ++ [b]) = false := by
  simp [pathsOverlap, isPfx_append_cancel, isPfx, hne, Ne.symm hne]

private def DedupeInv {Seg : Type} [DecidableEq Seg] (acc : List (Path Seg)) : Prop :=
  acc.Nodup ∧ ∀ p ∈ acc, ∀ q ∈ acc, isPfx p q = true → p = q

private theorem dedupeStep_inv {Seg : Type} [DecidableEq Seg]
    {acc : List (Path Seg)} (hinv : DedupeInv acc) (p : Path Seg) :
    DedupeInv (dedupeStep acc p) := by
  rcases hinv with ⟨hnd, hanti⟩
  unfold dedupeStep
  split
  · exact ⟨hnd, hanti⟩
  · next hnot =>
      simp only [List.any_eq_true, not_exists, not_and] at hnot
      have hndF : (acc.filter (fun q => !isPfx p q)).Nodup := hnd.filter _
      have hpNotF : p ∉ acc.filter (fun q => !isPfx p q) := by
        intro hm
        have hf := (List.mem_filter.mp hm).2
        simp [isPfx_refl] at hf
      refine ⟨List.nodup_append.mpr ⟨hndF, by simp, ?_⟩, ?_⟩
      · intro x hx y hy hxy
        simp only [List.mem_singleton] at hy
        subst hy; subst hxy; exact hpNotF hx
      · intro x hx y hy hxy
        rcases List.mem_append.mp hx with hxF | hxP <;>
          rcases List.mem_append.mp hy with hyF | hyP
        · exact hanti x (List.mem_filter.mp hxF).1 y (List.mem_filter.mp hyF).1 hxy
        · simp only [List.mem_singleton] at hyP
          subst hyP
          exact absurd hxy (hnot x (List.mem_filter.mp hxF).1)
        · simp only [List.mem_singleton] at hxP
          subst hxP
          have hf := (List.mem_filter.mp hyF).2
          simp [hxy] at hf
        · simp only [List.mem_singleton] at hxP hyP
          rw [hxP, hyP]

private theorem dedupe_foldl_props {Seg : Type} [DecidableEq Seg]
    (ps acc : List (Path Seg)) (hinv : DedupeInv acc) :
    DedupeInv (ps.foldl dedupeStep acc)
      ∧ (∀ q ∈ ps.foldl dedupeStep acc, q ∈ acc ∨ q ∈ ps)
      ∧ (∀ p, (p ∈ acc ∨ p ∈ ps) → ∃ q ∈ ps.foldl dedupeStep acc, isPfx q p = true) := by
  induction ps generalizing acc with
  | nil =>
      refine ⟨hinv, ?_, ?_⟩
      · intro q hq; exact Or.inl hq
      · intro p hp
        rcases hp with h | h
        · exact ⟨p, h, isPfx_refl p⟩
        · cases h
  | cons x xs ih =>
      simp only [List.foldl_cons]
      have hstepInv := dedupeStep_inv hinv x
      rcases ih (dedupeStep acc x) hstepInv with ⟨hinv', hsub', hcov'⟩
      refine ⟨hinv', ?_, ?_⟩
      · intro q hq
        rcases hsub' q hq with hqS | hqX
        · unfold dedupeStep at hqS
          split at hqS
          · exact Or.inl hqS
          · rcases List.mem_append.mp hqS with hF | hE
            · exact Or.inl (List.mem_filter.mp hF).1
            · simp only [List.mem_singleton] at hE
              subst hE; exact Or.inr List.mem_cons_self
        · exact Or.inr (List.mem_cons_of_mem _ hqX)
      · intro p hp
        have hcovStep : ∀ z, (z ∈ acc ∨ z = x) → ∃ w ∈ dedupeStep acc x, isPfx w z = true := by
          intro z hz
          unfold dedupeStep
          split
          · next hany =>
              rcases hz with hzA | rfl
              · exact ⟨z, hzA, isPfx_refl z⟩
              · exact List.any_eq_true.mp hany
          · rcases hz with hzA | rfl
            · by_cases hxz : isPfx x z = true
              · exact ⟨x, List.mem_append_right _ (List.mem_singleton_self x), hxz⟩
              · exact ⟨z, List.mem_append_left _ (List.mem_filter.mpr ⟨hzA, by simp [hxz]⟩),
                  isPfx_refl z⟩
            · exact ⟨z, List.mem_append_right _ (List.mem_singleton_self z), isPfx_refl z⟩
        rcases hp with hpA | hpC
        · rcases hcovStep p (Or.inl hpA) with ⟨w, hw, hwp⟩
          rcases hcov' w (Or.inl hw) with ⟨q, hq, hqw⟩
          exact ⟨q, hq, isPfx_trans hqw hwp⟩
        · rcases List.mem_cons.mp hpC with rfl | hpXs
          · rcases hcovStep p (Or.inr rfl) with ⟨w, hw, hwp⟩
            rcases hcov' w (Or.inl hw) with ⟨q, hq, hqw⟩
            exact ⟨q, hq, isPfx_trans hqw hwp⟩
          · exact hcov' p (Or.inr hpXs)

theorem dedupePaths_nodup {Seg : Type} [DecidableEq Seg] (ps : List (Path Seg)) :
    (dedupePaths ps).Nodup :=
  (dedupe_foldl_props ps [] ⟨List.nodup_nil, by simp⟩).1.1

theorem dedupePaths_antichain {Seg : Type} [DecidableEq Seg] (ps : List (Path Seg)) :
    ∀ p ∈ dedupePaths ps, ∀ q ∈ dedupePaths ps, isPfx p q = true → p = q :=
  (dedupe_foldl_props ps [] ⟨List.nodup_nil, by simp⟩).1.2

theorem dedupePaths_subset {Seg : Type} [DecidableEq Seg] (ps : List (Path Seg)) :
    ∀ q ∈ dedupePaths ps, q ∈ ps := by
  intro q hq
  rcases (dedupe_foldl_props ps [] ⟨List.nodup_nil, by simp⟩).2.1 q hq with h | h
  · cases h
  · exact h

theorem dedupePaths_covered_iff {Seg : Type} [DecidableEq Seg]
    (ps : List (Path Seg)) (x : Path Seg) :
    (∃ q ∈ dedupePaths ps, isPfx q x = true) ↔ (∃ p ∈ ps, isPfx p x = true) := by
  constructor
  · rintro ⟨q, hq, hqx⟩
    exact ⟨q, dedupePaths_subset ps q hq, hqx⟩
  · rintro ⟨p, hp, hpx⟩
    rcases (dedupe_foldl_props ps [] ⟨List.nodup_nil, by simp⟩).2.2 p (Or.inr hp) with ⟨q, hq, hqp⟩
    exact ⟨q, hq, isPfx_trans hqp hpx⟩

theorem dedupePaths_preserves_disjoint {Seg : Type} [DecidableEq Seg]
    (ps priv : List (Path Seg))
    (h : checkPathsDisjoint ps priv = true) :
    checkPathsDisjoint (dedupePaths ps) priv = true := by
  simp only [checkPathsDisjoint, List.all_eq_true] at h ⊢
  intro m hm
  exact h m (dedupePaths_subset ps m hm)

theorem empty_stage_skipped {Seg : Type} [DecidableEq Seg]
    (vmDir upperDir kernel image : Path Seg)
    (stageDir restoreDir : Option (Path Seg))
    (drives : List (DriveInput Seg))
    (hempty : stageDir = none ∨ stageDir = some []) :
    let spec := buildJailSpec vmDir upperDir stageDir kernel image restoreDir drives
    spec.snapshotStage = none
      ∧ [] ∉ spec.rw
      ∧ (∀ d ∈ drives, ∀ tgt,
          driveBindTarget d = some tgt →
          (vmDir = [] ∨ isPfx vmDir d.path = false) →
          (upperDir = [] ∨ isPfx upperDir d.path = false) →
          tgt ∈ spec.ro) := by
  have hspec : buildJailSpec vmDir upperDir stageDir kernel image restoreDir drives =
      buildJailSpec vmDir upperDir none kernel image restoreDir drives := by
    rcases hempty with rfl | rfl <;> rfl
  dsimp only
  rw [hspec]
  dsimp only [buildJailSpec]
  refine ⟨rfl, ?_, ?_⟩
  · intro hm
    simp only [nonRootPath, nonRootOpt, List.append_nil, List.mem_append] at hm
    rcases hm with h | h <;> (split at h <;> simp_all)
  · intro d hd tgt htgt hvm hup
    apply List.mem_append_right
    apply List.mem_filterMap.mpr
    refine ⟨d, hd, ?_⟩
    have hno : (nonRootPath vmDir ++ nonRootPath upperDir ++ nonRootOpt none).any
        (fun r => isPfx r d.path) = false := by
      simp only [nonRootOpt, List.append_nil, List.any_eq_false, List.mem_append, nonRootPath]
      intro r hr
      rcases hr with h | h
      · split at h
        · cases h
        · next hne =>
            simp only [List.mem_singleton] at h; subst h
            rcases hvm with rfl | hf
            · simp at hne
            · simp [hf]
      · split at h
        · cases h
        · next hne =>
            simp only [List.mem_singleton] at h; subst h
            rcases hup with rfl | hf
            · simp at hne
            · simp [hf]
    rw [hno]
    simp [htgt]

theorem erofs_drive_binds_file_only {Seg : Type} [DecidableEq Seg]
    (dir : Path Seg) (file otherFile : Seg) (hne : file ≠ otherFile) :
    driveBindTarget { path := dir ++ [file], isErofs := true } = some (dir ++ [file])
      ∧ pathsOverlap (dir ++ [file]) (dir ++ [otherFile]) = false := by
  refine ⟨?_, disjoint_siblings dir hne⟩
  simp [driveBindTarget]

private theorem disjoint_from_actor_priv {Seg : Type} [DecidableEq Seg]
    {L : NodeLayout Seg} (hL : ValidLayout L) {a b : Seg} (hne : a ≠ b)
    {p : Path Seg}
    (hp : isPfx (L.vmBase ++ [a]) p = true
        ∨ isPfx (L.actorsBase ++ [a]) p = true
        ∨ isPfx (L.snapshotsBase ++ [a]) p = true
        ∨ isPfx L.sharedBase p = true
        ∨ isPfx L.erofsBase p = true) :
    ∀ q ∈ actorPrivateRoots L b, pathsOverlap p q = false := by
  rcases hL with ⟨_, hpw⟩
  simp only [layoutBases, List.pairwise_cons, List.mem_cons, List.not_mem_nil, or_false,
    forall_eq_or_imp, forall_eq, List.Pairwise.nil, and_true] at hpw
  rcases hpw with ⟨⟨hva, hvs, hvsh, hve⟩, ⟨has, hash, hae⟩, ⟨hssh, hse⟩, _⟩
  have hsym := @pathsOverlap_symm Seg _
  intro q hq
  simp only [actorPrivateRoots, List.mem_cons, List.not_mem_nil, or_false] at hq
  have hvmB : isPfx L.vmBase (L.vmBase ++ [b]) = true := isPfx_append_left _ _
  have hacB : isPfx L.actorsBase (L.actorsBase ++ [b]) = true := isPfx_append_left _ _
  have hsnB : isPfx L.snapshotsBase (L.snapshotsBase ++ [b]) = true := isPfx_append_left _ _
  rcases hq with rfl | rfl | rfl <;> rcases hp with h | h | h | h | h
  · exact disjoint_of_disjoint_bases (disjoint_siblings L.vmBase hne) h (isPfx_refl _)
  · exact disjoint_of_disjoint_bases (by rw [hsym]; exact hva) (isPfx_trans (isPfx_append_left _ _) h) hvmB
  · exact disjoint_of_disjoint_bases (by rw [hsym]; exact hvs) (isPfx_trans (isPfx_append_left _ _) h) hvmB
  · exact disjoint_of_disjoint_bases (by rw [hsym]; exact hvsh) h hvmB
  · exact disjoint_of_disjoint_bases (by rw [hsym]; exact hve) h hvmB
  · exact disjoint_of_disjoint_bases hva (isPfx_trans (isPfx_append_left _ _) h) hacB
  · exact disjoint_of_disjoint_bases (disjoint_siblings L.actorsBase hne) h (isPfx_refl _)
  · exact disjoint_of_disjoint_bases (by rw [hsym]; exact has) (isPfx_trans (isPfx_append_left _ _) h) hacB
  · exact disjoint_of_disjoint_bases (by rw [hsym]; exact hash) h hacB
  · exact disjoint_of_disjoint_bases (by rw [hsym]; exact hae) h hacB
  · exact disjoint_of_disjoint_bases hvs (isPfx_trans (isPfx_append_left _ _) h) hsnB
  · exact disjoint_of_disjoint_bases has (isPfx_trans (isPfx_append_left _ _) h) hsnB
  · exact disjoint_of_disjoint_bases (disjoint_siblings L.snapshotsBase hne) h (isPfx_refl _)
  · exact disjoint_of_disjoint_bases (by rw [hsym]; exact hssh) h hsnB
  · exact disjoint_of_disjoint_bases (by rw [hsym]; exact hse) h hsnB

private theorem buildJailSpec_no_root {Seg : Type} [DecidableEq Seg]
    (vmDir upperDir kernel image : Path Seg)
    (stageDir restoreDir : Option (Path Seg))
    (drives : List (DriveInput Seg)) :
    ∀ m ∈ (buildJailSpec vmDir upperDir stageDir kernel image restoreDir drives).rw
        ++ (buildJailSpec vmDir upperDir stageDir kernel image restoreDir drives).ro,
      m ≠ [] := by
  intro m hm
  simp only [buildJailSpec, List.mem_append, List.mem_filterMap] at hm
  rcases hm with ((h | h) | h) | (((h | h) | h) | ⟨d, _, hd⟩)
  · simp only [nonRootPath] at h; split at h <;> simp_all
  · simp only [nonRootPath] at h; split at h <;> simp_all
  · cases stageDir <;> simp only [nonRootOpt] at h <;> (repeat split at h) <;> simp_all
  · simp only [nonRootPath] at h; split at h <;> simp_all
  · simp only [nonRootPath] at h; split at h <;> simp_all
  · cases restoreDir <;> simp only [nonRootOpt] at h <;> (repeat split at h) <;> simp_all
  · by_cases hcov : ((buildJailSpec vmDir upperDir stageDir kernel image restoreDir drives).rw.any
        (fun r => isPfx r d.path)) = true
    · simp only [buildJailSpec] at hcov
      simp only [hcov, ↓reduceIte] at hd
      cases hd
    · simp only [buildJailSpec] at hcov
      simp only [hcov, Bool.false_eq_true, ↓reduceIte, driveBindTarget] at hd
      split at hd
      · cases hd
      · split at hd
        · cases hd; simp_all
        · split at hd
          · cases hd
          · cases hd; simp_all

theorem jailSpec_disjoint_actors {Seg : Type} [DecidableEq Seg]
    (L : NodeLayout Seg) (hL : ValidLayout L) (a b : Seg) (hne : a ≠ b)
    (upperDir kernel image : Path Seg)
    (stageDir restoreDir : Option (Path Seg))
    (drives : List (DriveInput Seg))
    (hupper : isPfx (L.actorsBase ++ [a]) upperDir = true)
    (hstage : ∀ p, stageDir = some p → p ≠ [] →
      isPfx (L.actorsBase ++ [a]) p = true ∨ isPfx (L.snapshotsBase ++ [a]) p = true)
    (hkernel : isActorOrSharedPath L a kernel)
    (himage : isActorOrSharedPath L a image)
    (hrestore : ∀ p, restoreDir = some p → p ≠ [] → isPfx (L.snapshotsBase ++ [a]) p = true)
    (hdrives : ∀ d ∈ drives, ValidActorDrive L a d) :
    let spec := buildJailSpec (L.vmBase ++ [a]) upperDir stageDir kernel image restoreDir drives
    checkSpecDisjoint spec (actorPrivateRoots L b) = true
      ∧ (∀ m ∈ dedupePaths spec.rw ++ dedupePaths spec.ro,
          ∀ r ∈ actorPrivateRoots L b, ∀ q, isPfx r q = true →
            pathsOverlap m q = false) := by
  intro spec
  have hdisj : ∀ m ∈ spec.rw ++ spec.ro, ∀ r ∈ actorPrivateRoots L b, pathsOverlap m r = false := by
    intro m hm
    apply disjoint_from_actor_priv hL hne
    simp only [spec, buildJailSpec, List.mem_append, List.mem_filterMap] at hm
    rcases hm with ((h | h) | h) | (((h | h) | h) | ⟨d, hd, hdt⟩)
    · simp only [nonRootPath] at h; split at h
      · cases h
      · simp only [List.mem_singleton] at h; subst h; exact Or.inl (isPfx_refl _)
    · simp only [nonRootPath] at h; split at h
      · cases h
      · simp only [List.mem_singleton] at h; subst h; exact Or.inr (Or.inl hupper)
    · cases hs : stageDir with
      | none => simp [hs, nonRootOpt] at h
      | some p =>
          simp only [hs] at h
          by_cases hp : p.isEmpty = true
          · simp [hp, nonRootOpt] at h
          · simp only [hp, Bool.false_eq_true, ↓reduceIte, nonRootOpt, List.mem_singleton] at h
            subst h
            have hpne : m ≠ [] := by intro he; subst he; simp at hp
            rcases hstage m hs hpne with h1 | h2
            · exact Or.inr (Or.inl h1)
            · exact Or.inr (Or.inr (Or.inl h2))
    · simp only [nonRootPath] at h; split at h
      · cases h
      · simp only [List.mem_singleton] at h; subst h
        rcases hkernel with h1 | h2
        · exact Or.inr (Or.inl h1)
        · exact Or.inr (Or.inr (Or.inr (Or.inl h2)))
    · simp only [nonRootPath] at h; split at h
      · cases h
      · simp only [List.mem_singleton] at h; subst h
        rcases himage with h1 | h2
        · exact Or.inr (Or.inl h1)
        · exact Or.inr (Or.inr (Or.inr (Or.inl h2)))
    · cases hr : restoreDir with
      | none => simp [hr, nonRootOpt] at h
      | some p =>
          simp only [hr, nonRootOpt] at h
          split at h
          · cases h
          · next hp =>
              simp only [List.mem_singleton] at h; subst h
              have hpne : m ≠ [] := by intro he; subst he; simp at hp
              exact Or.inr (Or.inr (Or.inl (hrestore m hr hpne)))
    · by_cases hcov : spec.rw.any (fun r => isPfx r d.path) = true
      · simp only [spec, buildJailSpec] at hcov
        simp only [hcov, ↓reduceIte] at hdt
        cases hdt
      · simp only [spec, buildJailSpec] at hcov
        simp only [hcov, Bool.false_eq_true, ↓reduceIte] at hdt
        rcases hdrives d hd with ⟨hpa, hlen⟩ | ⟨he, file, hdp⟩ | ⟨hneE, key, file, hdp⟩
        · simp only [driveBindTarget] at hdt
          split at hdt
          · cases hdt
          · split at hdt
            · cases hdt; exact Or.inr (Or.inl hpa)
            · split at hdt
              · cases hdt
              · cases hdt; exact Or.inr (Or.inl (isPfx_dropLast hpa hlen))
        · simp [driveBindTarget, he, hdp] at hdt
          subst hdt
          exact Or.inr (Or.inr (Or.inr (Or.inr (isPfx_append_left _ _))))
        · have hdl : (L.sharedBase ++ [key, file]).dropLast = L.sharedBase ++ [key] := by
            rw [show [key, file] = [key] ++ [file] by rfl, ← List.append_assoc,
              List.dropLast_concat]
          simp [driveBindTarget, hneE, hdp, hdl] at hdt
          subst hdt
          exact Or.inr (Or.inr (Or.inr (Or.inl (isPfx_append_left _ _))))
  have hstageIn : ∀ m ∈ spec.snapshotStage.toList, m ∈ spec.rw ++ spec.ro := by
    intro m hm
    apply List.mem_append_left
    simp only [spec, buildJailSpec] at hm ⊢
    apply List.mem_append_right
    cases stageDir with
    | none => simp at hm
    | some p =>
        by_cases hp : p.isEmpty = true
        · simp [hp] at hm
        · simp [hp, nonRootOpt] at hm ⊢; exact hm
  have hallIn : ∀ m ∈ spec.rw ++ spec.ro ++ spec.snapshotStage.toList, m ∈ spec.rw ++ spec.ro :=
    fun m hm => (List.mem_append.mp hm).elim id (hstageIn m)
  refine ⟨?_, ?_⟩
  · simp only [checkSpecDisjoint, checkPathsDisjoint, Bool.and_eq_true, List.all_eq_true,
      Bool.not_eq_true']
    refine ⟨?_, fun m hm => hdisj m (hallIn m hm)⟩
    intro m hm
    have hneM := buildJailSpec_no_root (L.vmBase ++ [a]) upperDir kernel image stageDir restoreDir drives m (hallIn m hm)
    cases m with
    | nil => exact absurd rfl hneM
    | cons _ _ => rfl
  · intro m hm r hr q hrq
    have hm' : m ∈ spec.rw ++ spec.ro := by
      rcases List.mem_append.mp hm with h | h
      · exact List.mem_append_left _ (dedupePaths_subset _ m h)
      · exact List.mem_append_right _ (dedupePaths_subset _ m h)
    exact disjoint_of_disjoint_bases (hdisj m hm' r hr) (isPfx_refl m) hrq

theorem checkSpecDisjoint_iff {Seg : Type} [DecidableEq Seg]
    (spec : JailSpec Seg) (priv : List (Path Seg)) :
    checkSpecDisjoint spec priv = true ↔
      (∀ m ∈ spec.rw ++ spec.ro ++ spec.snapshotStage.toList, m ≠ [])
        ∧ (∀ m ∈ spec.rw ++ spec.ro ++ spec.snapshotStage.toList,
            ∀ q ∈ priv, pathsOverlap m q = false) := by
  simp only [checkSpecDisjoint, checkPathsDisjoint, Bool.and_eq_true, List.all_eq_true,
    Bool.not_eq_true', List.isEmpty_eq_false_iff]

theorem checkMountFlags_iff (readOnly : Bool) (f : MountFlags) :
    checkMountFlags readOnly f = true ↔
      (if readOnly then
        f.rdonly = true ∧ f.nosuid = true ∧ f.nodev = true ∧ f.noexec = true
       else
        f.rdonly = false ∧ f.nosuid = true ∧ f.nodev = true) := by
  cases readOnly <;> simp [checkMountFlags, validROFlags, validRWFlags, and_assoc]

theorem checkMountSnapshotPaths_iff {Seg : Type} [DecidableEq Seg]
    (jroot : Path Seg) (recs : List (MountRecord Seg)) (priv : List (Path Seg)) :
    checkMountSnapshotPaths jroot recs priv = true ↔
      ∀ mr ∈ recs, ∃ rel,
        stripPfx jroot mr.mountPoint = some rel
          ∧ rel ≠ []
          ∧ (mr.readOnly = true → mr.flags.rdonly = true)
          ∧ (∀ q ∈ priv, pathsOverlap rel q = false) := by
  simp only [checkMountSnapshotPaths, List.all_eq_true]
  constructor
  · intro h mr hmr
    have := h mr hmr
    cases hs : stripPfx jroot mr.mountPoint with
    | none => simp [hs] at this
    | some rel =>
        simp only [hs, Bool.and_eq_true, Bool.not_eq_true', Bool.or_eq_true,
          List.all_eq_true] at this
        refine ⟨rel, rfl, ?_, ?_, this.2⟩
        · intro he; subst he; simp at this
        · intro hro; rcases this.1.2 with h1 | h2
          · rw [hro] at h1; cases h1
          · exact h2
  · intro h mr hmr
    rcases h mr hmr with ⟨rel, hs, hne, hro, hdisj⟩
    simp only [hs, Bool.and_eq_true, Bool.not_eq_true', Bool.or_eq_true, List.all_eq_true]
    refine ⟨⟨?_, ?_⟩, hdisj⟩
    · cases rel with
      | nil => exact absurd rfl hne
      | cons _ _ => rfl
    · cases hr : mr.readOnly with
      | false => exact Or.inl rfl
      | true => exact Or.inr (hro hr)

theorem checkMountSnapshot_iff {Seg : Type} [DecidableEq Seg]
    (jroot : Path Seg) (recs : List (MountRecord Seg)) (priv : List (Path Seg)) :
    checkMountSnapshot jroot recs priv = true ↔
      checkMountSnapshotPaths jroot recs priv = true
        ∧ ∀ mr ∈ recs, checkMountFlags mr.readOnly mr.flags = true := by
  simp [checkMountSnapshot, Bool.and_eq_true, List.all_eq_true]

/-! ## 3. POSIX DAC and shared-inode isolation proofs -/

private theorem bitVal_le (b : Bool) (m : Nat) : bitVal b m ≤ m := by
  cases b <;> simp [bitVal]

theorem permBits_ofNat_toNat (p : PermBits) :
    PermBits.ofNat p.toNat = p := by
  rcases p with ⟨b0, b1, b2, b3, b4, b5, b6, b7, b8, b9, b10, b11⟩
  have h0 := bitVal_le b0 1; have h1 := bitVal_le b1 1; have h2 := bitVal_le b2 1
  have h3 := bitVal_le b3 1; have h4 := bitVal_le b4 1; have h5 := bitVal_le b5 1
  have h6 := bitVal_le b6 1; have h7 := bitVal_le b7 1; have h8 := bitVal_le b8 1
  have h9 := bitVal_le b9 1; have h10 := bitVal_le b10 1; have h11 := bitVal_le b11 1
  have hbv : ∀ (b : Bool) (m : Nat), bitVal b m = bitVal b 1 * m := fun b m => by
    cases b <;> simp [bitVal]
  have htot : PermBits.toNat ⟨b0, b1, b2, b3, b4, b5, b6, b7, b8, b9, b10, b11⟩ =
      bitVal b0 1 * 2048 + bitVal b1 1 * 1024 + bitVal b2 1 * 512
        + bitVal b3 1 * 256 + bitVal b4 1 * 128 + bitVal b5 1 * 64
        + bitVal b6 1 * 32 + bitVal b7 1 * 16 + bitVal b8 1 * 8
        + bitVal b9 1 * 4 + bitVal b10 1 * 2 + bitVal b11 1 := by
    simp only [PermBits.toNat]
    rw [hbv b0 2048, hbv b1 1024, hbv b2 512, hbv b3 256, hbv b4 128, hbv b5 64,
        hbv b6 32, hbv b7 16, hbv b8 8, hbv b9 4, hbv b10 2]
  have hdec : ∀ (n : Nat) (b : Bool), n = bitVal b 1 → decide (n = 1) = b := by
    intro n b hn; subst hn; cases b <;> rfl
  simp only [PermBits.ofNat, htot, bitSet, PermBits.mk.injEq]
  refine ⟨hdec _ b0 (by omega), hdec _ b1 (by omega), hdec _ b2 (by omega),
          hdec _ b3 (by omega), hdec _ b4 (by omega), hdec _ b5 (by omega),
          hdec _ b6 (by omega), hdec _ b7 (by omega), hdec _ b8 (by omega),
          hdec _ b9 (by omega), hdec _ b10 (by omega), hdec _ b11 (by omega)⟩

private theorem inRange_ne_zero {r : IdRange} {u : Nat} (h : inRange r u = true) :
    u ≠ 0 :=
  Nat.ne_of_gt (inRange_pos h).1

private theorem inRange_zero (r : IdRange) : inRange r 0 = false := by
  cases h : inRange r 0 with
  | false => rfl
  | true => exact absurd rfl (inRange_ne_zero h)

private theorem inRange_ne_outside {r : IdRange} {u v : Nat}
    (hu : inRange r u = true) (hv : inRange r v = false) : u ≠ v := by
  intro heq; subst heq; rw [hu] at hv; cases hv

theorem grantRO_safe (r : IdRange) (jailGid uidA : Nat) (ino : Inode)
    (hu : inRange r uidA = true) (hns : ino.kind ≠ .symlink) :
    let out := grantRO r jailGid ino
    inRange r out.uid = false
      ∧ out.mode.suid = false
      ∧ out.mode.sgid = false
      ∧ canWrite uidA jailGid out = false
      ∧ canChmod uidA out = false
      ∧ canRead uidA jailGid out = true
      ∧ canAccessRO uidA jailGid out = true := by
  have hu0 : uidA ≠ 0 := inRange_ne_zero hu
  dsimp only [grantRO]
  simp only [hns, ↓reduceIte]
  by_cases hskip : canSkipGrantRO r jailGid ino = true
  · simp only [hskip, ↓reduceIte]
    simp only [canSkipGrantRO, Bool.and_eq_true, Bool.not_eq_true', Bool.or_eq_true,
      decide_eq_true_eq, decide_eq_false_iff_not] at hskip
    rcases hskip with ⟨⟨⟨⟨⟨⟨⟨_, hnotR⟩, hsu⟩, hsg⟩, how⟩, hor⟩, hox⟩, hgrp⟩
    have hneU : uidA ≠ ino.uid := inRange_ne_outside hu hnotR
    refine ⟨hnotR, hsu, hsg, ?_, ?_, ?_, ?_⟩
    · simp only [canWrite, hu0, hneU, ↓reduceIte]
      by_cases hg : jailGid = ino.gid
      · simp only [hg.symm, ↓reduceIte, Bool.and_eq_true, Bool.not_eq_true'] at hgrp
        simp [hg, hgrp.1.1]
      · simp [hg, how]
    · simp [canChmod, hu0, hneU]
    · simp only [canRead, canReadNoCap, hu0, hneU, ↓reduceIte]
      by_cases hg : jailGid = ino.gid
      · simp only [hg.symm, ↓reduceIte, Bool.and_eq_true] at hgrp
        simp [hg, hgrp.1.2]
      · simp [hg, hor]
    · simp only [canAccessRO, canReadNoCap, canExecNoCap, hu0, hneU, ↓reduceIte,
        Bool.and_eq_true, Bool.or_eq_true, decide_eq_true_eq]
      by_cases hg : jailGid = ino.gid
      · simp only [hg.symm, ↓reduceIte, Bool.and_eq_true, Bool.or_eq_true,
          Bool.not_eq_true', decide_eq_false_iff_not] at hgrp
        simp [hg, hgrp.1.2, hgrp.2]
      · simp [hg, hor, hox]
  · simp only [hskip, Bool.false_eq_true, ↓reduceIte]
    have hnotR : inRange r (if inRange r ino.uid then 0 else ino.uid) = false := by
      cases hr : inRange r ino.uid <;> simp [inRange_zero, hr]
    have hneU : uidA ≠ (if inRange r ino.uid then 0 else ino.uid) :=
      inRange_ne_outside hu hnotR
    refine ⟨hnotR, trivial, trivial, ?_, ?_, ?_, ?_⟩
    · simp [canWrite, hu0, hneU]
    · simp [canChmod, hu0, hneU]
    · simp [canRead, canReadNoCap, hu0, hneU]
    · simp only [canAccessRO, canReadNoCap, canExecNoCap, hu0, hneU, ↓reduceIte,
        Bool.and_eq_true, Bool.or_eq_true, decide_eq_true_eq, true_and]
      by_cases hd : ino.kind = .dir
      · exact Or.inr (Or.inr hd)
      · exact Or.inl hd

theorem grantRO_idempotent (r : IdRange) (jailGid : Nat) (ino : Inode) :
    grantRO r jailGid (grantRO r jailGid ino) = grantRO r jailGid ino := by
  by_cases hs : ino.kind = .symlink
  · simp [grantRO, hs]
  · by_cases hskip : canSkipGrantRO r jailGid ino = true
    · simp [grantRO, hs, hskip]
    · have h1 : grantRO r jailGid ino =
          { ino with
            uid := if inRange r ino.uid then 0 else ino.uid
            gid := jailGid
            mode := { ino.mode with
              suid := false, sgid := false, gr := true, gw := false,
              gx := ino.mode.gx || decide (ino.kind = .dir), ow := false } } := by
        simp [grantRO, hs, hskip]
      rw [h1]
      let out : Inode :=
        { ino with
          uid := if inRange r ino.uid then 0 else ino.uid
          gid := jailGid
          mode := { ino.mode with
            suid := false, sgid := false, gr := true, gw := false,
            gx := ino.mode.gx || decide (ino.kind = .dir), ow := false } }
      change grantRO r jailGid out = out
      have hns' : out.kind ≠ .symlink := hs
      unfold grantRO
      by_cases hskip2 : canSkipGrantRO r jailGid out = true
      · simp only [hns', hskip2, ↓reduceIte]
      · have hnotR : inRange r (if inRange r ino.uid then 0 else ino.uid) = false := by
          cases hr : inRange r ino.uid <;> simp [inRange_zero, hr]
        simp only [hns', hskip2, Bool.false_eq_true, ↓reduceIte]
        simp only [out, hnotR, Bool.false_eq_true, ↓reduceIte, Bool.or_assoc, Bool.or_self]

theorem grantRW_shared_no_write (r : IdRange) (jailGid uidA uidOwner : Nat) (ino : Inode)
    (hu : inRange r uidA = true)
    (hns : ino.kind ≠ .symlink) (hnd : ino.kind ≠ .dir) (hnl : ino.nlink > 1) :
    let out := grantRW r jailGid uidOwner ino
    out.mode.suid = false
      ∧ out.mode.sgid = false
      ∧ canWrite uidA jailGid out = false
      ∧ canChmod uidA out = false
      ∧ canAccessRO uidA jailGid out = true := by
  have h := grantRO_safe r jailGid uidA ino hu hns
  have hcond : decide (ino.kind ≠ .dir ∧ ino.nlink > 1) = true := by simp [hnd, hnl]
  simp only [grantRW, hns, hcond, ↓reduceIte]
  exact ⟨h.2.1, h.2.2.1, h.2.2.2.1, h.2.2.2.2.1, h.2.2.2.2.2.2⟩

theorem grantRW_other_actor_no_write (r : IdRange) (jailGid uidA uidB : Nat) (ino : Inode)
    (huA : inRange r uidA = true) (hne : uidA ≠ uidB) (hns : ino.kind ≠ .symlink) :
    let out := grantRW r jailGid uidB ino
    canWrite uidA jailGid out = false
      ∧ canChmod uidA out = false
      ∧ out.mode.suid = false
      ∧ out.mode.sgid = false := by
  have hu0 : uidA ≠ 0 := inRange_ne_zero huA
  dsimp only [grantRW]
  simp only [hns, ↓reduceIte]
  split
  · have h := grantRO_safe r jailGid uidA ino huA hns
    exact ⟨h.2.2.2.1, h.2.2.2.2.1, h.2.1, h.2.2.1⟩
  · exact ⟨by simp [canWrite, hu0, hne], by simp [canChmod, hu0, hne], rfl, rfl⟩

theorem grantRW_exclusive_owner_access (r : IdRange) (jailGid uidA : Nat) (ino : Inode)
    (huA : inRange r uidA = true) (hns : ino.kind ≠ .symlink)
    (hexcl : ino.kind = .dir ∨ ino.nlink ≤ 1) :
    let out := grantRW r jailGid uidA ino
    out.uid = uidA
      ∧ out.gid = jailGid
      ∧ out.mode.suid = false
      ∧ out.mode.sgid = false
      ∧ canWrite uidA jailGid out = ino.mode.uw
      ∧ canRead uidA jailGid out = ino.mode.ur := by
  have hu0 : uidA ≠ 0 := inRange_ne_zero huA
  have hnot : ¬ (ino.kind ≠ .dir ∧ ino.nlink > 1) := by
    rintro ⟨h1, h2⟩
    rcases hexcl with h | h
    · exact h1 h
    · omega
  simp [grantRW, hns, hnot, canWrite, canRead, canReadNoCap, hu0]

theorem reclaimInode_safe (r : IdRange) (uidA procGid : Nat) (ino : Inode)
    (huA : inRange r uidA = true) (hns : ino.kind ≠ .symlink) :
    let out := reclaimInode ino
    out.uid = 0
      ∧ out.mode.suid = false
      ∧ out.mode.sgid = false
      ∧ canReadNoCap 0 0 out = true
      ∧ (ino.kind = .dir → canExecNoCap 0 0 out = true)
      ∧ canWrite uidA procGid out = false
      ∧ canChmod uidA out = false := by
  have hu0 : uidA ≠ 0 := inRange_ne_zero huA
  simp only [reclaimInode, hns, ↓reduceIte]
  refine ⟨trivial, trivial, trivial, by simp [canReadNoCap], ?_, ?_, by simp [canChmod, hu0]⟩
  · intro hd; simp [canExecNoCap, hd]
  · simp [canWrite, hu0]

theorem checkROInode_iff (r : IdRange) (jailGid actorUid : Nat) (ino : Inode) :
    checkROInode r jailGid actorUid ino = true ↔
      inRange r actorUid = true
        ∧ (ino.kind ≠ .symlink →
          inRange r ino.uid = false
            ∧ ino.mode.suid = false
            ∧ ino.mode.sgid = false
            ∧ ino.mode.ow = false
            ∧ canAccessRO actorUid jailGid ino = true
            ∧ canWrite actorUid jailGid ino = false
            ∧ canChmod actorUid ino = false) := by
  by_cases hs : ino.kind = .symlink <;>
    simp [checkROInode, hs, Bool.and_eq_true, and_assoc]

theorem checkRWInode_iff (r : IdRange) (jailGid actorUid : Nat) (ino : Inode) :
    checkRWInode r jailGid actorUid ino = true ↔
      inRange r actorUid = true
        ∧ (ino.kind ≠ .symlink →
          if ino.kind ≠ .dir ∧ ino.nlink > 1 then
            checkROInode r jailGid actorUid ino = true
          else
            ino.uid = actorUid
              ∧ ino.gid = jailGid
              ∧ ino.mode.suid = false
              ∧ ino.mode.sgid = false
              ∧ ino.mode.gw = false
              ∧ ino.mode.ow = false) := by
  by_cases hs : ino.kind = .symlink
  · simp [checkRWInode, hs]
  · by_cases hsh : ino.kind ≠ .dir ∧ ino.nlink > 1 <;>
      simp [checkRWInode, hs, hsh, Bool.and_eq_true, and_assoc]

theorem grantRO_passes_check (r : IdRange) (jailGid uidA : Nat) (ino : Inode)
    (hu : inRange r uidA = true) :
    checkROInode r jailGid uidA (grantRO r jailGid ino) = true := by
  rw [checkROInode_iff]
  refine ⟨hu, ?_⟩
  intro hns
  have hns0 : ino.kind ≠ .symlink := by
    intro hs; simp [grantRO, hs] at hns
  have h := grantRO_safe r jailGid uidA ino hu hns0
  have how : (grantRO r jailGid ino).mode.ow = false := by
    unfold grantRO
    simp only [hns0, ↓reduceIte]
    split
    · next hskip =>
        simp only [canSkipGrantRO, Bool.and_eq_true, Bool.not_eq_true'] at hskip
        exact hskip.1.1.1.2
    · rfl
  exact ⟨h.1, h.2.1, h.2.2.1, how, h.2.2.2.2.2.2, h.2.2.2.1, h.2.2.2.2.1⟩

theorem grantRW_passes_check (r : IdRange) (jailGid uidA : Nat) (ino : Inode)
    (hu : inRange r uidA = true) :
    checkRWInode r jailGid uidA (grantRW r jailGid uidA ino) = true := by
  by_cases hs : ino.kind = .symlink
  · simp [grantRW, checkRWInode, hs, hu]
  · by_cases hsh : ino.kind ≠ .dir ∧ ino.nlink > 1
    · have hro := grantRO_passes_check r jailGid uidA ino hu
      have hkind : (grantRO r jailGid ino).kind = ino.kind := by
        unfold grantRO
        split
        · rfl
        · split <;> rfl
      have hnl : (grantRO r jailGid ino).nlink = ino.nlink := by
        unfold grantRO
        split
        · rfl
        · split <;> rfl
      simp [grantRW, checkRWInode, hs, hsh, hkind, hnl, hro, hu]
    · simp [grantRW, checkRWInode, hs, hsh, hu]

/-! ## 4. `jailer` invocation contract proofs -/

theorem stripIdFlags_no_id (args : List String) :
    hasIdFlag (stripIdFlags args) = false := by
  induction args using stripIdFlags.induct with
  | case1 => rfl
  | case2 x hx => simp [stripIdFlags, hx, hasIdFlag]
  | case3 x hx => simp [stripIdFlags, hx, hasIdFlag]
  | case4 x y rest hx ih => simp [stripIdFlags, hx, ih]
  | case5 x y rest hx1 hx2 ih => simp [stripIdFlags, hx1, hx2, ih]
  | case6 x y rest hx1 hx2 ih =>
      have hstep : stripIdFlags (x :: y :: rest) = x :: stripIdFlags (y :: rest) := by
        rw [stripIdFlags]; simp [hx1, hx2]
      rw [hstep]
      simp only [hasIdFlag, List.any_cons, Bool.or_eq_false_iff]
      exact ⟨by simpa using hx2, ih⟩

private theorem stripIdFlags_subset (args : List String) :
    ∀ a ∈ stripIdFlags args, a ∈ args := by
  induction args using stripIdFlags.induct with
  | case1 => simp [stripIdFlags]
  | case2 x hx => simp [stripIdFlags, hx]
  | case3 x hx =>
      intro a ha
      simpa [stripIdFlags, hx] using ha
  | case4 x y rest hx ih =>
      intro a ha
      simp only [stripIdFlags, hx, ↓reduceIte] at ha
      exact List.mem_cons_of_mem _ (List.mem_cons_of_mem _ (ih a ha))
  | case5 x y rest hx1 hx2 ih =>
      intro a ha
      simp only [stripIdFlags, hx1, hx2, ↓reduceIte] at ha
      exact List.mem_cons_of_mem _ (ih a ha)
  | case6 x y rest hx1 hx2 ih =>
      intro a ha
      have hstep : stripIdFlags (x :: y :: rest) = x :: stripIdFlags (y :: rest) := by
        rw [stripIdFlags]; simp [hx1, hx2]
      rw [hstep, List.mem_cons] at ha
      rcases ha with rfl | ha'
      · exact List.mem_cons_self
      · exact List.mem_cons_of_mem _ (ih a ha')

private theorem stripIdFlags_no_seccomp {args : List String}
    (h : hasNoSeccomp args = false) :
    hasNoSeccomp (stripIdFlags args) = false := by
  simp only [hasNoSeccomp, List.any_eq_false] at h ⊢
  intro a ha
  exact h a (stripIdFlags_subset args a ha)

private theorem digitChar_ne_dash (n : Nat) : Nat.digitChar n ≠ '-' := by
  match n with
  | 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 | 10 | 11 | 12 | 13 | 14 | 15 => decide
  | n + 16 => simp [Nat.digitChar]

private theorem toDigitsCore_no_dash (base fuel n : Nat) (ds : List Char)
    (hds : ∀ c ∈ ds, c ≠ '-') :
    ∀ c ∈ Nat.toDigitsCore base fuel n ds, c ≠ '-' := by
  induction fuel generalizing n ds with
  | zero => exact hds
  | succ f ih =>
      unfold Nat.toDigitsCore
      dsimp only
      split
      · intro c hc
        rcases List.mem_cons.mp hc with rfl | hc'
        · exact digitChar_ne_dash _
        · exact hds c hc'
      · apply ih
        intro c hc
        rcases List.mem_cons.mp hc with rfl | hc'
        · exact digitChar_ne_dash _
        · exact hds c hc'

private theorem nat_repr_no_dash (n : Nat) :
    ∀ c ∈ (Nat.repr n).toList, c ≠ '-' := by
  simp only [Nat.repr, Nat.toDigits, String.toList_ofList]
  exact toDigitsCore_no_dash 10 (n + 1) n [] (by simp)

private theorem no_lead_dash_not_flagOrEq {flag s : String}
    (hf : isPfx ['-'] flag.toList = true)
    (hs : isPfx ['-'] s.toList = false) :
    isFlagOrEq flag s = false := by
  simp only [isFlagOrEq, Bool.or_eq_false_iff, beq_eq_false_iff_ne]
  refine ⟨?_, ?_⟩
  · intro heq; subst heq; rw [hf] at hs; cases hs
  · cases hfl : flag.toList with
    | nil => simp [hfl, isPfx] at hf
    | cons fc fcs =>
        simp only [hfl, isPfx, Bool.and_true, decide_eq_true_eq] at hf
        subst hf
        cases hsl : s.toList with
        | nil => rfl
        | cons sc scs =>
            simp only [hsl, isPfx, Bool.and_true, decide_eq_false_iff_not] at hs
            simp [isPfx, hs]

private theorem nat_repr_not_dash_flag (n : Nat) :
    isPfx ['-'] (Nat.repr n).toList = false
      ∧ Nat.repr n ≠ "--"
      ∧ isIdFlag (Nat.repr n) = false
      ∧ isNoSeccompFlag (Nat.repr n) = false := by
  have hnd := nat_repr_no_dash n
  refine ⟨?_, ?_, ?_, ?_⟩
  · cases hl : (Nat.repr n).toList with
    | nil => rfl
    | cons c cs =>
        have hc : c ≠ '-' := hnd c (by simp [hl])
        simp [isPfx, Ne.symm hc]
  · intro heq
    exact hnd '-' (by simp [heq]) rfl
  · simp only [isIdFlag, Bool.or_eq_false_iff, beq_eq_false_iff_ne]
    refine ⟨?_, ?_⟩
    · intro heq
      exact hnd '-' (by simp [heq]) rfl
    · cases hl : (Nat.repr n).toList with
      | nil => rfl
      | cons c cs =>
          have hc : c ≠ '-' := hnd c (by simp [hl])
          simp [isPfx, Ne.symm hc]
  · simp only [isNoSeccompFlag, Bool.or_eq_false_iff, beq_eq_false_iff_ne]
    refine ⟨⟨?_, ?_⟩, ?_⟩
    · intro heq; exact hnd '-' (by simp [heq]) rfl
    · intro heq; exact hnd '-' (by simp [heq]) rfl
    · cases hl : (Nat.repr n).toList with
      | nil => rfl
      | cons c cs =>
          have hc : c ≠ '-' := hnd c (by simp [hl])
          simp [isPfx, Ne.symm hc]

theorem validJailerCmd_iff (r : IdRange) (expectedGid : Nat) (cmd : JailerCmd) :
    validJailerCmd r expectedGid cmd = true ↔
      isValidActorId cmd.actorId = true
        ∧ isPlainValue cmd.execFile = true
        ∧ isPlainValue cmd.chrootBase = true
        ∧ isPlainValue cmd.netns = true
        ∧ inRange r cmd.uid = true
        ∧ 0 < expectedGid
        ∧ cmd.gid = expectedGid
        ∧ cmd.newPidNs = true
        ∧ hasNoSeccomp cmd.fcArgs = false
        ∧ isScrubbedEnv cmd.env = true := by
  simp [validJailerCmd, Bool.and_eq_true, and_assoc]

theorem buildJailerArgs_valid (r : IdRange) (expectedGid : Nat) (cmd : JailerCmd)
    (h : validJailerCmd r expectedGid cmd = true) :
    let argv := buildJailerArgs cmd
    0 < cmd.uid
      ∧ 0 < cmd.gid
      ∧ checkJailerArgv r expectedGid cmd.uid cmd.gid argv cmd.env = true
      ∧ countIdFlags argv = 1
      ∧ "--new-pid-ns" ∈ argv
      ∧ "--no-seccomp" ∉ argv
      ∧ hasNoSeccomp argv = false
      ∧ isScrubbedEnv cmd.env = true := by
  rcases (validJailerCmd_iff r expectedGid cmd).mp h with
    ⟨haValid, he0, hc0, hn0, hu, hgPos, hg, hpid, hsec, henv⟩
  have ha0 : isPlainValue cmd.actorId = true := by
    simp only [isValidActorId, Bool.and_eq_true] at haValid
    exact haValid.1.1.1
  have ha := ha0; have he := he0; have hc := hc0; have hn := hn0
  simp only [isPlainValue, Bool.and_eq_true, Bool.not_eq_true', decide_eq_true_eq] at ha he hc hn
  rcases nat_repr_not_dash_flag cmd.uid with ⟨huDash, huSep, huId, huSec⟩
  rcases nat_repr_not_dash_flag cmd.gid with ⟨hgDash, hgSep, hgId, hgSec⟩
  have hpostId := stripIdFlags_no_id cmd.fcArgs
  have hpostSec := stripIdFlags_no_seccomp hsec
  have hpostFilt : (stripIdFlags cmd.fcArgs).filter isIdFlag = [] := by
    apply List.filter_eq_nil_iff.mpr
    intro x hx
    simp only [hasIdFlag, List.any_eq_false] at hpostId
    exact hpostId x hx
  have hfId : isIdFlag "--id" = true := by decide
  have hfExec : isIdFlag "--exec-file" = false := by decide
  have hfUid : isIdFlag "--uid" = false := by decide
  have hfGid : isIdFlag "--gid" = false := by decide
  have hfBase : isIdFlag "--chroot-base-dir" = false := by decide
  have hfNet : isIdFlag "--netns" = false := by decide
  have hfPid : isIdFlag "--new-pid-ns" = false := by decide
  have hfSep : isIdFlag "--" = false := by decide
  let pre : List String :=
    [ "--id", cmd.actorId, "--exec-file", cmd.execFile
    , "--uid", Nat.repr cmd.uid, "--gid", Nat.repr cmd.gid
    , "--chroot-base-dir", cmd.chrootBase, "--netns", cmd.netns
    , "--new-pid-ns" ]
  have hargv : buildJailerArgs cmd = pre ++ ["--"] ++ stripIdFlags cmd.fcArgs := by
    simp [buildJailerArgs, hpid, pre]
  have hsplit : splitAtSep (buildJailerArgs cmd) = some (pre, stripIdFlags cmd.fcArgs) := by
    rw [hargv]
    simp [pre, splitAtSep, ha.2, he.2, hc.2, hn.2, huSep, hgSep]
  have hpreCount : countIdFlags pre = 1 := by
    simp [pre, countIdFlags, hfId, hfExec, hfUid, hfGid, hfBase, hfNet, hfPid,
      ha.1.1.2, he.1.1.2, hc.1.1.2, hn.1.1.2, huId, hgId]
  have huidCount : countFlag "--uid" pre = 1 := by
    have hd : isPfx ['-'] "--uid".toList = true := by decide
    have h1 : isFlagOrEq "--uid" "--id" = false := by decide
    have h2 : isFlagOrEq "--uid" "--exec-file" = false := by decide
    have h3 : isFlagOrEq "--uid" "--uid" = true := by decide
    have h4 : isFlagOrEq "--uid" "--gid" = false := by decide
    have h5 : isFlagOrEq "--uid" "--chroot-base-dir" = false := by decide
    have h6 : isFlagOrEq "--uid" "--netns" = false := by decide
    have h7 : isFlagOrEq "--uid" "--new-pid-ns" = false := by decide
    simp [pre, countFlag, h1, h2, h3, h4, h5, h6, h7,
      no_lead_dash_not_flagOrEq hd ha.1.1.1.2,
      no_lead_dash_not_flagOrEq hd he.1.1.1.2,
      no_lead_dash_not_flagOrEq hd hc.1.1.1.2,
      no_lead_dash_not_flagOrEq hd hn.1.1.1.2,
      no_lead_dash_not_flagOrEq hd huDash,
      no_lead_dash_not_flagOrEq hd hgDash]
  have hgidCount : countFlag "--gid" pre = 1 := by
    have hd : isPfx ['-'] "--gid".toList = true := by decide
    have h1 : isFlagOrEq "--gid" "--id" = false := by decide
    have h2 : isFlagOrEq "--gid" "--exec-file" = false := by decide
    have h3 : isFlagOrEq "--gid" "--uid" = false := by decide
    have h4 : isFlagOrEq "--gid" "--gid" = true := by decide
    have h5 : isFlagOrEq "--gid" "--chroot-base-dir" = false := by decide
    have h6 : isFlagOrEq "--gid" "--netns" = false := by decide
    have h7 : isFlagOrEq "--gid" "--new-pid-ns" = false := by decide
    simp [pre, countFlag, h1, h2, h3, h4, h5, h6, h7,
      no_lead_dash_not_flagOrEq hd ha.1.1.1.2,
      no_lead_dash_not_flagOrEq hd he.1.1.1.2,
      no_lead_dash_not_flagOrEq hd hc.1.1.1.2,
      no_lead_dash_not_flagOrEq hd hn.1.1.1.2,
      no_lead_dash_not_flagOrEq hd huDash,
      no_lead_dash_not_flagOrEq hd hgDash]
  have hpreSec : hasNoSeccomp pre = false := by
    have hs1 : isNoSeccompFlag "--id" = false := by decide
    have hs2 : isNoSeccompFlag "--exec-file" = false := by decide
    have hs3 : isNoSeccompFlag "--uid" = false := by decide
    have hs4 : isNoSeccompFlag "--gid" = false := by decide
    have hs5 : isNoSeccompFlag "--chroot-base-dir" = false := by decide
    have hs6 : isNoSeccompFlag "--netns" = false := by decide
    have hs7 : isNoSeccompFlag "--new-pid-ns" = false := by decide
    simp [pre, hasNoSeccomp, hs1, hs2, hs3, hs4, hs5, hs6, hs7,
      ha.1.2, he.1.2, hc.1.2, hn.1.2, huSec, hgSec]
  have hpreValid : validJailerPre cmd.uid expectedGid pre = true := by
    simp [pre, validJailerPre, haValid, he0, hc0, hn0, hg]
  have hargvSec : hasNoSeccomp (buildJailerArgs cmd) = false := by
    have hsSep : isNoSeccompFlag "--" = false := by decide
    rw [hargv]
    simp only [hasNoSeccomp, List.any_append, List.any_cons, List.any_nil, Bool.or_false,
      Bool.or_eq_false_iff]
    exact ⟨⟨hpreSec, hsSep⟩, hpostSec⟩
  refine ⟨(inRange_pos hu).1, by rw [hg]; exact hgPos, ?_, ?_, ?_, ?_, hargvSec, henv⟩
  · simp only [checkJailerArgv, hsplit, hu, hgPos, hg, hpreValid,
      hpreCount, huidCount, hgidCount, hpostId, hpreSec, hpostSec, henv,
      decide_true, Bool.not_false, Bool.and_self]
  · rw [hargv]
    simp [countIdFlags, List.filter_append, hfSep, hpostFilt]
    exact hpreCount
  · simp [buildJailerArgs, hpid]
  · intro hm
    simp only [hasNoSeccomp, List.any_eq_false] at hargvSec
    exact hargvSec "--no-seccomp" hm (by decide)

theorem validJailerPair_isolated (r : IdRange) (expectedGid : Nat) (a b : JailerCmd)
    (h : validJailerPair r expectedGid a b = true) :
    a.actorId ≠ b.actorId
      ∧ a.uid ≠ b.uid
      ∧ a.netns ≠ b.netns
      ∧ 0 < a.uid ∧ 0 < b.uid
      ∧ a.newPidNs = true ∧ b.newPidNs = true
      ∧ isScrubbedEnv a.env = true ∧ isScrubbedEnv b.env = true := by
  simp only [validJailerPair, Bool.and_eq_true, decide_eq_true_eq] at h
  rcases h with ⟨⟨⟨⟨hva, hvb⟩, hid⟩, huid⟩, hns⟩
  rcases (validJailerCmd_iff r expectedGid a).mp hva with ⟨_, _, _, _, hua, _, _, hpa, _, hea⟩
  rcases (validJailerCmd_iff r expectedGid b).mp hvb with ⟨_, _, _, _, hub, _, _, hpb, _, heb⟩
  exact ⟨hid, huid, hns, (inRange_pos hua).1, (inRange_pos hub).1, hpa, hpb, hea, heb⟩

/-! ## 5. Confused-deputy pinned-FD protocol proofs -/

private theorem lookupActorDirFd_spec {Id : Type} [DecidableEq Id]
    {s : FdState Id} (hinv : FdInv s) {a : Id} {fd dirIno : Nat}
    (h : lookupActorDirFd s a fd = some dirIno) :
    ∃ dfi, alistGet s.inodes dirIno = some dfi
      ∧ dfi.zone = .actorRW a ∧ dfi.kind = .dir := by
  simp only [lookupActorDirFd] at h
  cases hget : alistGet s.openFds fd with
  | none => simp [hget] at h
  | some ofd =>
      simp only [hget] at h
      split at h
      · next hok =>
          simp only [Bool.and_eq_true, decide_eq_true_eq] at hok
          cases h
          rcases hinv.2.1 fd ofd hget with ⟨dfi, hdfi, hz, _, hd⟩
          rw [hok.1] at hz
          exact ⟨dfi, hdfi, hz, hd hok.2⟩
      · cases h

private theorem fdInv_update_inode_meta {Id : Type} [DecidableEq Id]
    {s : FdState Id} (hinv : FdInv s) {ino : Nat} {fi fi' : FsInode Id}
    (hget : alistGet s.inodes ino = some fi)
    (hz : fi'.zone = fi.zone) (hk : fi'.kind = fi.kind)
    (eff : WorkerEffect Id)
    (heff : effectSafe { s with inodes := alistPut s.inodes ino fi' } eff) :
    FdInv { s with inodes := alistPut s.inodes ino fi', effects := eff :: s.effects } := by
  rcases hinv with ⟨hent, hfd, heffs⟩
  have hpres : ∀ x fx, alistGet s.inodes x = some fx →
      ∃ fx', alistGet (alistPut s.inodes ino fi') x = some fx'
        ∧ fx'.zone = fx.zone ∧ fx'.kind = fx.kind := by
    intro x fx hx
    by_cases h : x = ino
    · subst h; rw [hget] at hx; cases hx
      exact ⟨fi', alistGet_put_self _ _ _, hz, hk⟩
    · exact ⟨fx, by rw [alistGet_put_ne _ _ h]; exact hx, rfl, rfl⟩
  have hback : ∀ x fx', alistGet (alistPut s.inodes ino fi') x = some fx' →
      ∃ fx, alistGet s.inodes x = some fx ∧ fx.zone = fx'.zone := by
    intro x fx' hx
    by_cases h : x = ino
    · subst h; rw [alistGet_put_self] at hx; cases hx
      exact ⟨fi, hget, hz.symm⟩
    · rw [alistGet_put_ne _ _ h] at hx
      exact ⟨fx', hx, rfl⟩
  refine ⟨?_, ?_, ?_⟩
  · intro d nm i a dfi' hd' hzd' he
    rcases hback d dfi' hd' with ⟨dfi, hd, hzd⟩
    rcases hent d nm i a dfi hd (hzd.trans hzd') he with ⟨gi, hgi, hzg⟩
    rcases hpres i gi hgi with ⟨gi', hgi', hzg', _⟩
    exact ⟨gi', hgi', hzg'.trans hzg⟩
  · intro fd ofd hf
    rcases hfd fd ofd hf with ⟨gi, hgi, hzg, hreg, hdir⟩
    rcases hpres ofd.ino gi hgi with ⟨gi', hgi', hzg', hkg'⟩
    exact ⟨gi', hgi', hzg'.trans hzg,
      fun hr => hkg'.trans (hreg hr), fun hd => hkg'.trans (hdir hd)⟩
  · intro e he
    rcases List.mem_cons.mp he with rfl | he'
    · exact heff
    · have hs := heffs e he'
      cases e with
      | blocked _ _ => exact hs
      | read a i | copy a i | move a i | chown a i | unmount a i =>
          rcases hs with ⟨gi, hgi, hzg⟩
          rcases hpres i gi hgi with ⟨gi', hgi', hzg', _⟩
          exact ⟨gi', hgi', hzg'.trans hzg⟩

private theorem stepFd_inv {Id : Type} [DecidableEq Id]
    {s : FdState Id} (hinv : FdInv s) (act : FdAction Id) :
    FdInv (stepFd s act).1 := by
  rcases hinv with ⟨hent, hfd, heffs⟩
  have hinv0 : FdInv s := ⟨hent, hfd, heffs⟩
  cases act with
  | advAlloc a ino kind =>
      simp only [stepFd]
      split
      · next hok =>
          simp only [Bool.and_eq_true, decide_eq_true_eq, List.all_eq_true] at hok
          rcases hok with ⟨⟨hnone, _⟩, hfresh⟩
          dsimp only
          have hpres : ∀ x fx, alistGet s.inodes x = some fx →
              alistGet (alistPut s.inodes ino { kind := kind, zone := .actorRW a, ownerUid := 1, isMount := false }) x = some fx := by
            intro x fx hx
            have hne : x ≠ ino := by intro he; rw [he, hnone] at hx; cases hx
            rw [alistGet_put_ne _ _ hne]; exact hx
          refine ⟨?_, ?_, ?_⟩
          · intro d nm i b dfi hd hzd he
            by_cases hdi : d = ino
            · subst hdi
              exact absurd rfl (hfresh ((d, nm), .direct i) (alistGet_mem he))
            · rw [alistGet_put_ne _ _ hdi] at hd
              rcases hent d nm i b dfi hd hzd he with ⟨gi, hgi, hzg⟩
              exact ⟨gi, hpres i gi hgi, hzg⟩
          · intro fd ofd hf
            rcases hfd fd ofd hf with ⟨gi, hgi, hzg, hreg, hdir⟩
            exact ⟨gi, hpres ofd.ino gi hgi, hzg, hreg, hdir⟩
          · intro e he
            have hs := heffs e he
            cases e with
            | blocked _ _ => exact hs
            | read b i | copy b i | move b i | chown b i | unmount b i =>
                rcases hs with ⟨gi, hgi, hzg⟩
                exact ⟨gi, hpres i gi hgi, hzg⟩
      · exact hinv0
  | advMutate a dirIno name entry =>
      simp only [stepFd]
      split
      · next hok =>
          simp only [Bool.and_eq_true] at hok
          rcases hok with ⟨hdir, hall⟩
          dsimp only
          refine ⟨?_, hfd, heffs⟩
          intro d nm i b dfi hd hzd he
          cases entry with
          | none =>
              dsimp only at he
              by_cases hkeq : (d, nm) = (dirIno, name)
              · rw [hkeq, alistGet_del_self] at he; cases he
              · rw [alistGet_del_ne _ hkeq] at he
                exact hent d nm i b dfi hd hzd he
          | some e =>
              dsimp only at he
              by_cases hkeq : (d, nm) = (dirIno, name)
              · cases hkeq
                rw [alistGet_put_self] at he
                cases he
                simp only [isActorDir, hd, decide_eq_true_eq] at hdir
                rw [hdir.2] at hzd
                cases hzd
                simp only [advEntryAllowed] at hall
                cases hgi : alistGet s.inodes i with
                | none => simp [hgi] at hall
                | some gi =>
                    simp only [hgi, decide_eq_true_eq] at hall
                    exact ⟨gi, rfl, hall⟩
              · rw [alistGet_put_ne _ _ hkeq] at he
                exact hent d nm i b dfi hd hzd he
      · exact hinv0
  | openBeneathNoFollowNonBlock a dirFd name newFd =>
      simp only [stepFd]
      cases hlf : lookupActorDirFd s a dirFd with
      | none => exact hinv0
      | some dirIno =>
          dsimp only
          cases he : alistGet s.entries (dirIno, name) with
          | none => exact hinv0
          | some ent =>
              cases ent with
              | symlink _ => exact hinv0
              | direct ino =>
                  dsimp only
                  cases hfi : alistGet s.inodes ino with
                  | none => exact hinv0
                  | some fi =>
                      dsimp only
                      rcases lookupActorDirFd_spec hinv0 hlf with ⟨dfi, hdfi, hzd, _⟩
                      rcases hent dirIno name ino a dfi hdfi hzd he with ⟨gi, hgi, hzg⟩
                      rw [hfi] at hgi; cases hgi
                      refine ⟨hent, ?_, heffs⟩
                      intro fd ofd hf
                      by_cases hfe : fd = newFd
                      · subst hfe; rw [alistGet_put_self] at hf; cases hf
                        exact ⟨fi, hfi, hzg, by simp, by simp⟩
                      · rw [alistGet_put_ne _ _ hfe] at hf
                        exact hfd fd ofd hf
  | fstatRegular a fd =>
      simp only [stepFd]
      cases hof : alistGet s.openFds fd with
      | none => exact hinv0
      | some ofd =>
          dsimp only
          split
          · cases hfi : alistGet s.inodes ofd.ino with
            | none => exact hinv0
            | some fi =>
                dsimp only
                split
                · next hreg =>
                    rcases hfd fd ofd hof with ⟨gi, hgi, hzg, _, hdir⟩
                    rw [hfi] at hgi; cases hgi
                    refine ⟨hent, ?_, heffs⟩
                    intro fd' ofd' hf'
                    by_cases hfe : fd' = fd
                    · subst hfe; rw [alistGet_put_self] at hf'; cases hf'
                      exact ⟨fi, hfi, hzg, fun _ => hreg, hdir⟩
                    · rw [alistGet_put_ne _ _ hfe] at hf'
                      exact hfd fd' ofd' hf'
                · exact hinv0
          · exact hinv0
  | readPinned a fd =>
      simp only [stepFd]
      cases hof : alistGet s.openFds fd with
      | none => exact hinv0
      | some ofd =>
          dsimp only
          split
          · next hok =>
              simp only [Bool.and_eq_true, decide_eq_true_eq] at hok
              cases hfi : alistGet s.inodes ofd.ino with
              | none => exact hinv0
              | some fi =>
                  rcases hfd fd ofd hof with ⟨gi, hgi, hzg, hreg, _⟩
                  rw [hfi] at hgi; cases hgi
                  have hk : fi.kind = .reg := hreg hok.2
                  rw [hok.1] at hzg
                  refine ⟨hent, hfd, ?_⟩
                  intro e he
                  simp only [hk, reduceCtorEq, ↓reduceIte, List.mem_cons] at he
                  rcases he with rfl | he'
                  · exact ⟨fi, hfi, hzg⟩
                  · exact heffs e he'
          · exact hinv0
  | copyPinned a fd =>
      simp only [stepFd]
      cases hof : alistGet s.openFds fd with
      | none => exact hinv0
      | some ofd =>
          dsimp only
          split
          · next hok =>
              simp only [Bool.and_eq_true, decide_eq_true_eq] at hok
              cases hfi : alistGet s.inodes ofd.ino with
              | none => exact hinv0
              | some fi =>
                  rcases hfd fd ofd hof with ⟨gi, hgi, hzg, hreg, _⟩
                  rw [hfi] at hgi; cases hgi
                  have hk : fi.kind = .reg := hreg hok.2
                  rw [hok.1] at hzg
                  refine ⟨hent, hfd, ?_⟩
                  intro e he
                  simp only [hk, reduceCtorEq, ↓reduceIte, List.mem_cons] at he
                  rcases he with rfl | he'
                  · exact ⟨fi, hfi, hzg⟩
                  · exact heffs e he'
          · exact hinv0
  | renameAtPinned a srcDirFd srcName dstDirIno dstName =>
      simp only [stepFd]
      split
      · exact hinv0
      · next hnck =>
          have hck : isActorCkptDir s a dstDirIno = true := by simpa using hnck
          cases hlf : lookupActorDirFd s a srcDirFd with
          | none => exact hinv0
          | some srcDirIno =>
              dsimp only
              cases he : alistGet s.entries (srcDirIno, srcName) with
              | none => exact hinv0
              | some ent =>
                  cases ent with
                  | symlink _ => exact hinv0
                  | direct ino =>
                      dsimp only
                      cases hfi : alistGet s.inodes ino with
                      | none => exact hinv0
                      | some fi =>
                          dsimp only
                          split
                          · rcases lookupActorDirFd_spec hinv0 hlf with ⟨dfi, hdfi, hzd, _⟩
                            rcases hent srcDirIno srcName ino a dfi hdfi hzd he with ⟨gi, hgi, hzg⟩
                            rw [hfi] at hgi; cases hgi
                            refine ⟨?_, hfd, ?_⟩
                            · intro d nm i b bfi hb hzb hbe
                              by_cases h1 : (d, nm) = (dstDirIno, dstName)
                              · cases h1
                                simp only [isActorCkptDir, hb, decide_eq_true_eq] at hck
                                rw [hck.2] at hzb
                                cases hzb
                              · rw [alistGet_put_ne _ _ h1] at hbe
                                by_cases h2 : (d, nm) = (srcDirIno, srcName)
                                · rw [h2, alistGet_del_self] at hbe; cases hbe
                                · rw [alistGet_del_ne _ h2] at hbe
                                  exact hent d nm i b bfi hb hzb hbe
                            · intro e hem
                              rcases List.mem_cons.mp hem with rfl | hem'
                              · exact ⟨fi, hfi, hzg⟩
                              · exact heffs e hem'
                          · exact hinv0
  | fchownPinned a fd newUid =>
      simp only [stepFd]
      cases hof : alistGet s.openFds fd with
      | none => exact hinv0
      | some ofd =>
          dsimp only
          split
          · next hok =>
              simp only [Bool.and_eq_true, decide_eq_true_eq] at hok
              cases hfi : alistGet s.inodes ofd.ino with
              | none => exact hinv0
              | some fi =>
                  rcases hfd fd ofd hof with ⟨gi, hgi, hzg, _, _⟩
                  rw [hfi] at hgi; cases hgi
                  rw [hok.1] at hzg
                  exact fdInv_update_inode_meta (fi' := { fi with ownerUid := newUid })
                    hinv0 hfi rfl rfl (.chown a ofd.ino)
                    ⟨{ fi with ownerUid := newUid }, alistGet_put_self _ _ _, hzg⟩
          · exact hinv0
  | unmountNoFollow a dirFd name =>
      simp only [stepFd]
      cases hlf : lookupActorDirFd s a dirFd with
      | none => exact hinv0
      | some dirIno =>
          dsimp only
          cases he : alistGet s.entries (dirIno, name) with
          | none => exact hinv0
          | some ent =>
              cases ent with
              | symlink _ => exact hinv0
              | direct ino =>
                  dsimp only
                  cases hfi : alistGet s.inodes ino with
                  | none => exact hinv0
                  | some fi =>
                      dsimp only
                      split
                      · rcases lookupActorDirFd_spec hinv0 hlf with ⟨dfi, hdfi, hzd, _⟩
                        rcases hent dirIno name ino a dfi hdfi hzd he with ⟨gi, hgi, hzg⟩
                        rw [hfi] at hgi; cases hgi
                        exact fdInv_update_inode_meta (fi' := { fi with isMount := false })
                          hinv0 hfi rfl rfl (.unmount a ino)
                          ⟨{ fi with isMount := false }, alistGet_put_self _ _ _, hzg⟩
                      · exact hinv0

theorem pinnedFd_safe {Id : Type} [DecidableEq Id]
    (s : FdState Id) (hinv : FdInv s) (trace : List (FdAction Id)) :
    let s' := runFd s trace
    FdInv s'
      ∧ (∀ eff ∈ s'.effects, effectSafe s' eff)
      ∧ (∀ a ino, WorkerEffect.blocked a ino ∉ s'.effects) := by
  have hrun : ∀ (t : List (FdAction Id)) (st : FdState Id), FdInv st → FdInv (runFd st t) := by
    intro t
    induction t with
    | nil => intro st h; exact h
    | cons act rest ih => intro st h; exact ih _ (stepFd_inv h act)
  have hinv' := hrun trace s hinv
  refine ⟨hinv', hinv'.2.2, ?_⟩
  intro a ino hm
  exact hinv'.2.2 _ hm

private theorem stepFd_preserves_outside_inode {Id : Type} [DecidableEq Id]
    {s : FdState Id} (hinv : FdInv s) (act : FdAction Id)
    {ino : Nat} {fi : FsInode Id}
    (hget : alistGet s.inodes ino = some fi)
    (hout : fi.zone ≠ .actorRW (actionActor act)) :
    alistGet (stepFd s act).1.inodes ino = some fi := by
  cases act with
  | advAlloc a i kind =>
      simp only [stepFd]
      split
      · next hok =>
          simp only [Bool.and_eq_true, decide_eq_true_eq] at hok
          have hne : ino ≠ i := by intro he; rw [he, hok.1.1] at hget; cases hget
          simpa [alistGet_put_ne _ _ hne] using hget
      · exact hget
  | advMutate _ _ _ _ =>
      simp only [stepFd]; split <;> exact hget
  | openBeneathNoFollowNonBlock _ _ _ _ =>
      simp only [stepFd]
      repeat (first | exact hget | split)
  | fstatRegular _ _ =>
      simp only [stepFd]
      repeat split
      all_goals exact hget
  | readPinned _ _ =>
      simp only [stepFd]
      repeat split
      all_goals exact hget
  | copyPinned _ _ =>
      simp only [stepFd]
      repeat split
      all_goals exact hget
  | renameAtPinned _ _ _ _ _ =>
      simp only [stepFd]
      repeat (first | exact hget | split)
  | fchownPinned a fd newUid =>
      simp only [stepFd]
      cases hof : alistGet s.openFds fd with
      | none => exact hget
      | some ofd =>
          dsimp only
          split
          · next hok =>
              simp only [Bool.and_eq_true, decide_eq_true_eq] at hok
              cases hfi : alistGet s.inodes ofd.ino with
              | none => exact hget
              | some gi =>
                  rcases hinv.2.1 fd ofd hof with ⟨hi, hhi, hzh, _, _⟩
                  have hne : ino ≠ ofd.ino := by
                    intro he; subst he; rw [hget] at hhi; cases hhi
                    rw [hok.1] at hzh; exact hout hzh
                  simpa [alistGet_put_ne _ _ hne] using hget
          · exact hget
  | unmountNoFollow a dirFd name =>
      simp only [stepFd]
      cases hlf : lookupActorDirFd s a dirFd with
      | none => exact hget
      | some dirIno =>
          dsimp only
          cases he : alistGet s.entries (dirIno, name) with
          | none => exact hget
          | some ent =>
              cases ent with
              | symlink _ => exact hget
              | direct i =>
                  dsimp only
                  cases hfi : alistGet s.inodes i with
                  | none => exact hget
                  | some gi =>
                      dsimp only
                      split
                      · rcases lookupActorDirFd_spec hinv hlf with ⟨dfi, hdfi, hzd, _⟩
                        rcases hinv.1 dirIno name i a dfi hdfi hzd he with ⟨hi, hhi, hzh⟩
                        have hne : ino ≠ i := by
                          intro heq; subst heq; rw [hget] at hhi; cases hhi; exact hout hzh
                        simpa [alistGet_put_ne _ _ hne] using hget
                      · exact hget

theorem pinnedFd_preserves_outside_inodes {Id : Type} [DecidableEq Id]
    (s : FdState Id) (hinv : FdInv s) (a : Id) (trace : List (FdAction Id))
    (hact : ∀ act ∈ trace, actionActor act = a)
    (ino : Nat) (fi : FsInode Id)
    (hget : alistGet s.inodes ino = some fi)
    (hout : fi.zone ≠ .actorRW a) :
    alistGet (runFd s trace).inodes ino = some fi := by
  induction trace generalizing s with
  | nil => exact hget
  | cons act rest ih =>
      have ha : actionActor act = a := hact act List.mem_cons_self
      have hget' := stepFd_preserves_outside_inode hinv act hget (by rw [ha]; exact hout)
      exact ih (stepFd s act).1 (stepFd_inv hinv act)
        (fun x hx => hact x (List.mem_cons_of_mem _ hx)) hget'

/-! ## 6. Non-vacuity witnesses (Nat IDs for fast kernel replay) -/

theorem witness_alloc_lifecycle_and_recovery :
    let r : IdRange := { base := 100, span := 10 }
    ∃ (trace : List (AllocAction Nat)) (sLive sAfter sOrph sRec : AllocState Nat),
      runAlloc r (initAlloc Nat) trace = .ok sLive
        ∧ (1, 101) ∈ sLive.liveProcs
        ∧ (stepAlloc r sLive (.release 1 101)).isOk = false
        ∧ runAlloc r sLive
            [.primaryKill 1 false, .fallbackKill 1 true, .release 1 101,
             .claim 2 101, .setLimit 2 101 4096, .release 1 101] = .ok sAfter
        ∧ alistGet sAfter.idOwners 101 = some 2
        ∧ alistGet sAfter.limits 101 = some 4096
        ∧ stepAlloc r sAfter (.crashMidClaim 3 102) = .ok sOrph
        ∧ orphanIds sOrph ≠ []
        ∧ stepAlloc r sOrph .recover = .ok sRec
        ∧ orphanIds sRec = []
        ∧ alistGet sRec.idOwners 101 = some 2
        ∧ alistGet sRec.limits 101 = some 4096 := by
  let r : IdRange := { base := 100, span := 10 }
  let trace : List (AllocAction Nat) := [.claim 1 101, .spawn 1 101]
  refine ⟨trace,
    { idOwners := [(101, 1)], actorIds := [(1, 101)], limits := [], liveProcs := [(1, 101)] },
    { idOwners := [(101, 2)], actorIds := [(2, 101)], limits := [(101, 4096)], liveProcs := [] },
    { idOwners := [(102, 3), (101, 2)], actorIds := [(2, 101)], limits := [(101, 4096)], liveProcs := [] },
    { idOwners := [(101, 2)], actorIds := [(2, 101)], limits := [(101, 4096)], liveProcs := [] },
    ?_⟩
  exact ⟨rfl, by decide, rfl, rfl, rfl, rfl, rfl, by decide, rfl, rfl, rfl, rfl⟩

theorem witness_mount_disjoint_and_dedupe :
    let L : NodeLayout Nat :=
      { vmBase := [1], actorsBase := [2], snapshotsBase := [3], sharedBase := [4], erofsBase := [5] }
    let specA := buildJailSpec [1, 10] [2, 10, 1] (some [3, 10, 2])
      [2, 10, 3] [2, 10, 4] (some [3, 10, 5])
      [ { path := [2, 10, 1, 9], isErofs := false }
      , { path := [4, 7, 8], isErofs := false }
      , { path := [5, 10], isErofs := true } ]
    ValidLayout L
      ∧ checkSpecDisjoint specA (actorPrivateRoots L 20 ++ [[5, 20]]) = true
      ∧ [5, 10] ∈ specA.ro
      ∧ [5] ∉ specA.ro
      ∧ [4, 7] ∈ specA.ro
      ∧ dedupePaths ([[2, 10, 1], [2, 10], [2, 11], [2, 10]] : List (Path Nat)) = [[2, 10], [2, 11]]
      ∧ checkMountFlags true { rdonly := true, nosuid := true, nodev := true, noexec := true } = true
      ∧ checkMountFlags true { rdonly := true, nosuid := true, nodev := true, noexec := false } = false
      ∧ checkMountFlags false { rdonly := false, nosuid := true, nodev := true, noexec := false } = true
      ∧ checkMountFlags false { rdonly := false, nosuid := false, nodev := true, noexec := false } = false := by
  refine ⟨⟨?_, ?_⟩, ?_⟩
  · decide
  · decide
  · decide

theorem witness_dac_shared_and_exclusive :
    let r : IdRange := { base := 100, span := 10 }
    let shared : Inode :=
      { kind := .reg, uid := 101, gid := 99
      , mode := { suid := true, sgid := true, sticky := false
                , ur := false, uw := true, ux := true
                , gr := false, gw := true, gx := false
                , or_ := true, ow := true, ox := false }
      , nlink := 2 }
    let excl : Inode :=
      { kind := .reg, uid := 0, gid := 0
      , mode := { suid := false, sgid := false, sticky := false
                , ur := true, uw := true, ux := false
                , gr := false, gw := false, gx := false
                , or_ := false, ow := false, ox := false }
      , nlink := 1 }
    canWrite 101 99 shared = true
      ∧ canWrite 101 99 (grantRW r 99 101 shared) = false
      ∧ canWrite 102 99 (grantRW r 99 101 shared) = false
      ∧ canRead 101 99 (grantRW r 99 101 shared) = true
      ∧ canWrite 101 99 (grantRW r 99 101 excl) = true
      ∧ canWrite 102 99 (grantRW r 99 101 excl) = false := by
  decide

theorem witness_jailer_pair :
    let r : IdRange := { base := 100, span := 10 }
    let ca : JailerCmd :=
      { actorId := "a", execFile := "/fc", uid := 101, gid := 99
      , chrootBase := "/j", netns := "/ns/a", newPidNs := true
      , fcArgs := ["--id", "a", "--id=a", "--level", "Warning"], env := ["PATH=/bin"] }
    let cb : JailerCmd :=
      { actorId := "b", execFile := "/fc", uid := 102, gid := 99
      , chrootBase := "/j", netns := "/ns/b", newPidNs := true
      , fcArgs := ["--level", "Warning"], env := [] }
    validJailerPair r 99 ca cb = true
      ∧ checkJailerArgv r 99 101 99 (buildJailerArgs ca) ca.env = true
      ∧ validJailerCmd r 99 { ca with newPidNs := false } = false
      ∧ validJailerCmd r 99 { ca with fcArgs := ["--no-seccomp"] } = false
      ∧ validJailerCmd r 99 { ca with env := ["SECRET=1"] } = false := by
  decide

theorem witness_pinnedFd_adversary :
    let s0 : FdState Nat :=
      { inodes :=
          [ (1, { kind := .dir, zone := .actorRW 1, ownerUid := 101, isMount := false })
          , (2, { kind := .reg, zone := .actorRW 1, ownerUid := 101, isMount := false })
          , (3, { kind := .fifo, zone := .actorRW 1, ownerUid := 101, isMount := false })
          , (4, { kind := .dir, zone := .actorRW 1, ownerUid := 101, isMount := true })
          , (5, { kind := .dir, zone := .actorCkpt 1, ownerUid := 0, isMount := false })
          , (9, { kind := .reg, zone := .actorRW 2, ownerUid := 102, isMount := true }) ]
      , entries :=
          [ ((1, 10), .direct 2)
          , ((1, 11), .direct 3)
          , ((1, 12), .direct 4) ]
      , openFds :=
          [ (0, { ino := 1, actor := 1, verifiedReg := false, isDir := true }) ]
      , effects := [] }
    let trace : List (FdAction Nat) :=
      [ .openBeneathNoFollowNonBlock 1 0 10 1
      , .advMutate 1 1 10 (some (.symlink 9))
      , .fstatRegular 1 1
      , .readPinned 1 1
      , .copyPinned 1 1
      , .fchownPinned 1 1 0
      , .openBeneathNoFollowNonBlock 1 0 11 2
      , .fstatRegular 1 2
      , .readPinned 1 2
      , .advMutate 1 1 13 (some (.direct 2))
      , .renameAtPinned 1 0 13 5 20
      , .unmountNoFollow 1 0 12 ]
    let s1 := runFd s0 trace
    FdInv s0
      ∧ (stepFd s1 (.openBeneathNoFollowNonBlock 1 0 10 3)).2 = .rejected
      ∧ (stepFd s1 (.unmountNoFollow 1 0 10)).2 = .rejected
      ∧ (stepFd s1 (.fstatRegular 1 2)).2 = .rejected
      ∧ WorkerEffect.read 1 2 ∈ s1.effects
      ∧ WorkerEffect.copy 1 2 ∈ s1.effects
      ∧ WorkerEffect.chown 1 2 ∈ s1.effects
      ∧ WorkerEffect.move 1 2 ∈ s1.effects
      ∧ WorkerEffect.unmount 1 4 ∈ s1.effects
      ∧ alistGet s1.inodes 9 = some { kind := .reg, zone := .actorRW 2, ownerUid := 102, isMount := true } := by
  refine ⟨?_, ?_⟩
  · refine ⟨?_, ?_, by simp⟩
    · intro d nm i a dfi hd hzd he
      simp only [alistGet] at he
      split at he
      · next h1 => cases h1; cases he; simp [alistGet] at hd; subst hd; cases hzd; simp [alistGet]
      · split at he
        · next h2 => cases h2; cases he; simp [alistGet] at hd; subst hd; cases hzd; simp [alistGet]
        · split at he
          · next h3 => cases h3; cases he; simp [alistGet] at hd; subst hd; cases hzd; simp [alistGet]
          · cases he
    · intro fd ofd hf
      simp only [alistGet] at hf
      split at hf
      · cases hf; simp [alistGet]
      · cases hf
  · decide

end SubstrateFormal.Jail.Proofs
