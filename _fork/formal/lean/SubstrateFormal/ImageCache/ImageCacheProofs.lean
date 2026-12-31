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

import SubstrateFormal.ImageCache.ImageCacheModel

/-!
# Proofs for the multi-tenant image-cache security contract

All proofs use only Lean's standard axioms (`propext`, `Classical.choice`,
`Quot.sound`) with no proof escapes or custom axioms.
-/

namespace SubstrateFormal.ImageCache.Proofs

open SubstrateFormal.ImageCache

/-! ## Association-list lemmas -/

private theorem mem_of_filter {α : Type} {xs : List α} {p : α → Bool} {x : α}
    (h : x ∈ xs.filter p) : x ∈ xs :=
  (List.mem_filter.mp h).1

private theorem alistGet_mem {K V : Type} [DecidableEq K]
    {xs : List (K × V)} {k : K} {v : V}
    (h : alistGet xs k = some v) : (k, v) ∈ xs := by
  induction xs with
  | nil => simp [alistGet] at h
  | cons p rest ih =>
      rcases p with ⟨k', v'⟩
      simp only [alistGet] at h
      split at h
      · next heq =>
          cases h
          subst heq
          exact List.Mem.head _
      · exact List.Mem.tail _ (ih h)

private theorem alistGet_none_iff {K V : Type} [DecidableEq K]
    (xs : List (K × V)) (k : K) :
    alistGet xs k = none ↔ ∀ p ∈ xs, p.1 ≠ k := by
  induction xs with
  | nil => simp [alistGet]
  | cons p rest ih =>
      rcases p with ⟨k', v'⟩
      simp only [alistGet]
      split
      · next heq =>
          subst heq
          simp
      · next hne =>
          rw [ih]
          constructor
          · intro h q hq
            cases hq with
            | head => exact hne
            | tail _ ht => exact h q ht
          · intro h q hq
            exact h q (List.Mem.tail _ hq)

private theorem mem_of_noDup_alistGet {K V : Type} [DecidableEq K]
    {xs : List (K × V)} (hnd : hasNoDupKeys xs = true)
    {k : K} {v : V} (hm : (k, v) ∈ xs) : alistGet xs k = some v := by
  induction xs with
  | nil => cases hm
  | cons p rest ih =>
      rcases p with ⟨k', v'⟩
      simp only [hasNoDupKeys, Bool.and_eq_true, Option.isNone_iff_eq_none] at hnd
      cases hm with
      | head => simp [alistGet]
      | tail _ ht =>
          have hne : k ≠ k' := (alistGet_none_iff rest k').mp hnd.1 (k, v) ht
          simp only [alistGet, Ne.symm hne, ↓reduceIte]
          exact ih hnd.2 ht

private theorem alistGet_filter_key {K V : Type} [DecidableEq K]
    (xs : List (K × V)) (pred : K → Bool) (k : K) :
    alistGet (alistFilterKey xs pred) k =
      if pred k then alistGet xs k else none := by
  induction xs with
  | nil => simp [alistFilterKey, alistGet]
  | cons p rest ih =>
      rcases p with ⟨k', v'⟩
      simp only [alistFilterKey, List.filter_cons]
      cases hp : pred k'
      · simp only [Bool.false_eq_true, ↓reduceIte, alistGet]
        by_cases hkk : k' = k
        · subst hkk
          simp only [hp, Bool.false_eq_true, ↓reduceIte]
          simpa [alistFilterKey, hp] using ih
        · simp only [hkk, ↓reduceIte]
          simpa [alistFilterKey] using ih
      · simp only [↓reduceIte, alistGet]
        by_cases hkk : k' = k
        · subst hkk
          simp [hp]
        · simp only [hkk, ↓reduceIte]
          simpa [alistFilterKey] using ih

private theorem alistGet_del_same {K V : Type} [DecidableEq K]
    (xs : List (K × V)) (k : K) : alistGet (alistDel xs k) k = none := by
  have h := alistGet_filter_key xs (fun x => decide (x ≠ k)) k
  simpa [alistDel, alistFilterKey] using h

private theorem alistGet_del_ne {K V : Type} [DecidableEq K]
    (xs : List (K × V)) {k k' : K} (hne : k' ≠ k) :
    alistGet (alistDel xs k) k' = alistGet xs k' := by
  have h := alistGet_filter_key xs (fun x => decide (x ≠ k)) k'
  simpa [alistDel, alistFilterKey, hne] using h

private theorem alistGet_put_same {K V : Type} [DecidableEq K]
    (xs : List (K × V)) (k : K) (v : V) :
    alistGet (alistPut xs k v) k = some v := by
  simp [alistPut, alistGet]

private theorem alistGet_put_ne {K V : Type} [DecidableEq K]
    (xs : List (K × V)) {k k' : K} (v : V) (hne : k' ≠ k) :
    alistGet (alistPut xs k v) k' = alistGet xs k' := by
  simp [alistPut, alistGet, Ne.symm hne, alistGet_del_ne xs hne]

private theorem hasNoDupKeys_filter {K V : Type} [DecidableEq K]
    {xs : List (K × V)} (pred : K × V → Bool)
    (hnd : hasNoDupKeys xs = true) :
    hasNoDupKeys (xs.filter pred) = true := by
  induction xs with
  | nil => simp [hasNoDupKeys]
  | cons p rest ih =>
      rcases p with ⟨k, v⟩
      simp only [hasNoDupKeys, Bool.and_eq_true, Option.isNone_iff_eq_none] at hnd
      simp only [List.filter_cons]
      cases pred (k, v)
      · exact ih hnd.2
      · simp only [↓reduceIte, hasNoDupKeys, Bool.and_eq_true, Option.isNone_iff_eq_none]
        refine ⟨?_, ih hnd.2⟩
        rw [alistGet_none_iff]
        intro q hq
        exact (alistGet_none_iff rest k).mp hnd.1 q (mem_of_filter hq)

private theorem hasNoDupKeys_del {K V : Type} [DecidableEq K]
    {xs : List (K × V)} (k : K) (hnd : hasNoDupKeys xs = true) :
    hasNoDupKeys (alistDel xs k) = true :=
  hasNoDupKeys_filter _ hnd

private theorem hasNoDupKeys_put {K V : Type} [DecidableEq K]
    {xs : List (K × V)} (k : K) (v : V) (hnd : hasNoDupKeys xs = true) :
    hasNoDupKeys (alistPut xs k v) = true := by
  simp [alistPut, hasNoDupKeys, alistGet_del_same, hasNoDupKeys_del k hnd]

private theorem hasNoDupKeys_dedup {K V : Type} [DecidableEq K]
    (xs : List (K × V)) : hasNoDupKeys (dedupByKey xs) = true := by
  induction xs with
  | nil => rfl
  | cons p rest ih =>
      rcases p with ⟨k, v⟩
      simp [dedupByKey, hasNoDupKeys, alistGet_del_same, hasNoDupKeys_del k ih]

private theorem alistGet_dedup {K V : Type} [DecidableEq K]
    (xs : List (K × V)) (k : K) :
    alistGet (dedupByKey xs) k = alistGet xs k := by
  induction xs with
  | nil => rfl
  | cons p rest ih =>
      rcases p with ⟨k', v'⟩
      simp only [dedupByKey, alistGet]
      by_cases h : k' = k
      · simp [h]
      · simp [h, alistGet_del_ne _ (Ne.symm h), ih]

private theorem hasLeaseForScope_iff {Id : Type} [DecidableEq Id]
    {leases : List (Id × ScopeKey Id)} (hnd : hasNoDupKeys leases = true)
    (sc : ScopeKey Id) :
    hasLeaseForScope leases sc = true ↔ ∃ lid, alistGet leases lid = some sc := by
  simp only [hasLeaseForScope, List.any_eq_true, decide_eq_true_eq]
  constructor
  · rintro ⟨⟨lid, sc'⟩, hm, rfl⟩
    exact ⟨lid, mem_of_noDup_alistGet hnd hm⟩
  · rintro ⟨lid, hg⟩
    exact ⟨(lid, sc), alistGet_mem hg, rfl⟩

private theorem hasLeaseForScope_eq_of_iff {Id : Type} [DecidableEq Id]
    {l1 l2 : List (Id × ScopeKey Id)}
    (hnd1 : hasNoDupKeys l1 = true) (hnd2 : hasNoDupKeys l2 = true)
    (sc : ScopeKey Id)
    (hiff : ∀ lid, alistGet l1 lid = some sc ↔ alistGet l2 lid = some sc) :
    hasLeaseForScope l1 sc = hasLeaseForScope l2 sc := by
  apply Bool.eq_iff_iff.mpr
  rw [hasLeaseForScope_iff hnd1, hasLeaseForScope_iff hnd2]
  constructor
  · rintro ⟨lid, h⟩; exact ⟨lid, (hiff lid).mp h⟩
  · rintro ⟨lid, h⟩; exact ⟨lid, (hiff lid).mpr h⟩

private theorem hasLeaseForScope_put_preserve {Id : Type} [DecidableEq Id]
    {leases : List (Id × ScopeKey Id)} (hnd : hasNoDupKeys leases = true)
    {lid : Id} {scope sc : ScopeKey Id}
    (hprev : ∀ old, alistGet leases lid = some old → old = scope)
    (h : hasLeaseForScope leases sc = true) :
    hasLeaseForScope (alistPut leases lid scope) sc = true := by
  rw [hasLeaseForScope_iff hnd] at h
  rw [hasLeaseForScope_iff (hasNoDupKeys_put lid scope hnd)]
  rcases h with ⟨lid', hg⟩
  by_cases heq : lid' = lid
  · subst heq
    have hs := hprev sc hg
    subst hs
    exact ⟨lid', alistGet_put_same _ _ _⟩
  · exact ⟨lid', by rw [alistGet_put_ne _ _ heq]; exact hg⟩

private theorem hasLeaseForScope_del_other {Id : Type} [DecidableEq Id]
    {leases : List (Id × ScopeKey Id)} (hnd : hasNoDupKeys leases = true)
    {lid : Id} {sc : ScopeKey Id}
    (hne : alistGet leases lid ≠ some sc) :
    hasLeaseForScope (alistDel leases lid) sc = hasLeaseForScope leases sc := by
  apply hasLeaseForScope_eq_of_iff (hasNoDupKeys_del lid hnd) hnd sc
  intro l
  by_cases hl : l = lid
  · subst hl
    simp [alistGet_del_same, hne]
  · simp [alistGet_del_ne _ hl]

/-! ## Cache-key and encoding injectivity -/

theorem imageScopeKey_injective {Id : Type}
    (h1 r1 d1 h2 r2 d2 : Id) :
    imageScopeKey h1 r1 d1 = imageScopeKey h2 r2 d2 ↔
      h1 = h2 ∧ r1 = r2 ∧ d1 = d2 := by
  simp [imageScopeKey]

theorem scopedChunkKey_injective {Id : Type}
    (s1 s2 : ScopeKey Id) (a1 a2 : DigestAlgo) (c1 c2 : Id) :
    scopedChunkKey s1 a1 c1 = scopedChunkKey s2 a2 c2 ↔
      s1 = s2 ∧ a1 = a2 ∧ c1 = c2 := by
  simp [scopedChunkKey]

theorem chunkFlightKey_injective {Id : Type} (r1 r2 : ChunkReq Id) :
    chunkFlightKey r1 = chunkFlightKey r2 ↔ r1 = r2 := by
  cases r1; cases r2
  simp [chunkFlightKey]

theorem windowKey_injective {Id : Type} (r1 r2 : WindowReq Id) :
    windowKey r1 = windowKey r2 ↔ r1 = r2 := by
  cases r1; cases r2
  simp [windowKey]

theorem proxyAuthKey_injective {Id : Type}
    (h1 r1 d1 h2 r2 d2 : Id) (a1 a2 : AuthTag Id) :
    proxyAuthKey h1 r1 d1 a1 = proxyAuthKey h2 r2 d2 a2 ↔
      h1 = h2 ∧ r1 = r2 ∧ d1 = d2 ∧ a1 = a2 := by
  simp [proxyAuthKey]

theorem prepareFlightKey_injective {Id : Type}
    (s1 s2 : ScopeKey Id) (a1 a2 : AuthTag Id) :
    prepareFlightKey s1 a1 = prepareFlightKey s2 a2 ↔
      s1 = s2 ∧ a1 = a2 := by
  simp [prepareFlightKey]

theorem authTagOf_anon_iff (hdr : String) :
    (authTagOf hdr).isAnon = true ↔ hdr.isEmpty = true := by
  unfold authTagOf
  cases hdr.isEmpty <;> simp [AuthTag.isAnon]

theorem authTagOf_injective (h1 h2 : String) :
    authTagOf h1 = authTagOf h2 ↔ h1 = h2 := by
  constructor
  · intro heq
    unfold authTagOf at heq
    split at heq <;> split at heq
    · next e1 e2 =>
        rw [String.isEmpty_iff] at e1 e2
        rw [e1, e2]
    · cases heq
    · cases heq
    · cases heq; rfl
  · intro h; subst h; rfl

private theorem append_sep_injective (sep : Char)
    {a1 a2 t1 t2 : List Char}
    (ha1 : sep ∉ a1) (ha2 : sep ∉ a2)
    (heq : a1 ++ sep :: t1 = a2 ++ sep :: t2) :
    a1 = a2 ∧ t1 = t2 := by
  induction a1 generalizing a2 with
  | nil =>
      cases a2 with
      | nil =>
          simp only [List.nil_append, List.cons.injEq] at heq
          exact ⟨rfl, heq.2⟩
      | cons c2 r2 =>
          simp only [List.nil_append, List.cons_append, List.cons.injEq] at heq
          exact absurd (heq.1 ▸ List.Mem.head r2) ha2
  | cons c1 r1 ih =>
      cases a2 with
      | nil =>
          simp only [List.cons_append, List.nil_append, List.cons.injEq] at heq
          exact absurd (heq.1.symm ▸ List.Mem.head r1) ha1
      | cons c2 r2 =>
          simp only [List.cons_append, List.cons.injEq] at heq
          have hr1 : sep ∉ r1 := fun hm => ha1 (List.Mem.tail _ hm)
          have hr2 : sep ∉ r2 := fun hm => ha2 (List.Mem.tail _ hm)
          obtain ⟨hr, ht⟩ := ih hr1 hr2 heq.2
          exact ⟨by rw [heq.1, hr], ht⟩

theorem encodeSep_injective (sep : Char)
    (fs1 fs2 : List (List Char))
    (h1 : ∀ f ∈ fs1, sep ∉ f) (h2 : ∀ f ∈ fs2, sep ∉ f)
    (heq : encodeSep sep fs1 = encodeSep sep fs2) :
    fs1 = fs2 := by
  induction fs1 generalizing fs2 with
  | nil =>
      cases fs2 with
      | nil => rfl
      | cons f2 r2 =>
          simp only [encodeSep] at heq
          cases f2 <;> simp at heq
  | cons f1 r1 ih =>
      cases fs2 with
      | nil =>
          simp only [encodeSep] at heq
          cases f1 <;> simp at heq
      | cons f2 r2 =>
          simp only [encodeSep] at heq
          obtain ⟨hf, hr⟩ := append_sep_injective sep
            (h1 f1 (List.Mem.head _)) (h2 f2 (List.Mem.head _)) heq
          have hrest := ih r2
            (fun f hm => h1 f (List.Mem.tail _ hm))
            (fun f hm => h2 f (List.Mem.tail _ hm)) hr
          rw [hf, hrest]

theorem encodeScopePreimage_injective
    (h1 r1 d1 h2 r2 d2 : List Char)
    (nh1 : '\x00' ∉ h1) (nr1 : '\x00' ∉ r1)
    (nh2 : '\x00' ∉ h2) (nr2 : '\x00' ∉ r2)
    (heq : encodeScopePreimage h1 r1 d1 = encodeScopePreimage h2 r2 d2) :
    h1 = h2 ∧ r1 = r2 ∧ d1 = d2 := by
  unfold encodeScopePreimage at heq
  obtain ⟨hh, htail⟩ := append_sep_injective '\x00' nh1 nh2 heq
  obtain ⟨hr, hd⟩ := append_sep_injective '\x00' nr1 nr2 htail
  exact ⟨hh, hr, hd⟩

private theorem escapeField_append_injective
    {a1 a2 t1 t2 : List Char}
    (heq : escapeField a1 ++ '|' :: t1 = escapeField a2 ++ '|' :: t2) :
    a1 = a2 ∧ t1 = t2 := by
  induction a1 generalizing a2 with
  | nil =>
      cases a2 with
      | nil =>
          simp only [escapeField, List.nil_append, List.cons.injEq] at heq
          exact ⟨rfl, heq.2⟩
      | cons c2 r2 =>
          simp only [escapeField, List.nil_append] at heq
          split at heq
          · simp at heq
          · split at heq
            · simp at heq
            · next _ hne =>
                simp only [List.cons_append, List.cons.injEq] at heq
                exact absurd heq.1.symm hne
  | cons c1 r1 ih =>
      cases a2 with
      | nil =>
          simp only [escapeField, List.nil_append] at heq
          split at heq
          · simp at heq
          · split at heq
            · simp at heq
            · next _ hne =>
                simp only [List.cons_append, List.cons.injEq] at heq
                exact absurd heq.1 hne
      | cons c2 r2 =>
          simp only [escapeField] at heq
          by_cases hb1 : c1 = '\\'
          · subst hb1
            simp only [↓reduceIte, List.cons_append] at heq
            by_cases hb2 : c2 = '\\'
            · subst hb2
              simp only [↓reduceIte, List.cons_append, List.cons.injEq, true_and] at heq
              obtain ⟨hr, ht⟩ := ih heq
              exact ⟨by rw [hr], ht⟩
            · by_cases hp2 : c2 = '|'
              · subst hp2; simp at heq
              · simp [hb2, hp2] at heq; exact False.elim (hb2 heq.1.symm)
          · by_cases hp1 : c1 = '|'
            · subst hp1
              simp only [hb1, ↓reduceIte, List.cons_append] at heq
              by_cases hb2 : c2 = '\\'
              · subst hb2; simp at heq
              · by_cases hp2 : c2 = '|'
                · subst hp2
                  simp only [hb2, ↓reduceIte, List.cons_append, List.cons.injEq, true_and] at heq
                  obtain ⟨hr, ht⟩ := ih heq
                  exact ⟨by rw [hr], ht⟩
                · simp [hb2, hp2] at heq; exact False.elim (hb2 heq.1.symm)
            · simp only [hb1, hp1, ↓reduceIte, List.cons_append] at heq
              by_cases hb2 : c2 = '\\'
              · subst hb2; simp [hb1] at heq
              · by_cases hp2 : c2 = '|'
                · subst hp2; simp [hb1] at heq
                · simp only [hb2, hp2, ↓reduceIte, List.cons_append, List.cons.injEq] at heq
                  obtain ⟨hr, ht⟩ := ih heq.2
                  exact ⟨by rw [heq.1, hr], ht⟩

theorem encodeEscaped_injective (fs1 fs2 : List (List Char)) :
    encodeEscaped fs1 = encodeEscaped fs2 ↔ fs1 = fs2 := by
  constructor
  · intro heq
    induction fs1 generalizing fs2 with
    | nil =>
        cases fs2 with
        | nil => rfl
        | cons f2 r2 =>
            simp only [encodeEscaped] at heq
            have hne := List.append_ne_nil_of_right_ne_nil (escapeField f2)
              (List.cons_ne_nil '|' (encodeEscaped r2))
            exact absurd heq.symm hne
    | cons f1 r1 ih =>
        cases fs2 with
        | nil =>
            simp only [encodeEscaped] at heq
            have hne := List.append_ne_nil_of_right_ne_nil (escapeField f1)
              (List.cons_ne_nil '|' (encodeEscaped r1))
            exact absurd heq hne
        | cons f2 r2 =>
            simp only [encodeEscaped] at heq
            obtain ⟨hf, hr⟩ := escapeField_append_injective heq
            rw [hf, ih r2 hr]
  · intro h; subst h; rfl

/-! ## State invariant preservation and `checkStateInv_iff` -/

theorem checkStateInv_iff {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) :
    checkStateInv params s = true ↔ StateInv params s := by
  simp only [checkStateInv, Bool.and_eq_true, List.all_eq_true, decide_eq_true_eq]
  constructor
  · rintro ⟨⟨⟨⟨⟨⟨⟨⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h5⟩, h6⟩, h7⟩, h8⟩, h9⟩, h10⟩, h11⟩, h12⟩
    exact ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12⟩
  · rintro ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12⟩
    exact ⟨⟨⟨⟨⟨⟨⟨⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h5⟩, h6⟩, h7⟩, h8⟩, h9⟩, h10⟩, h11⟩, h12⟩

theorem initState_inv {Id : Type} [DecidableEq Id] (params : CacheParams) :
    StateInv params (initState Id) := by
  refine ⟨rfl, rfl, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;>
    simp [initState]

private theorem commitPrepare_inv {Id : Type} [DecidableEq Id]
    {params : CacheParams} {s : State Id} (hinv : StateInv params s)
    (lid : Id) (scope : ScopeKey Id) (auth : AuthTag Id)
    (cred : Option Id) (metaVal : Id)
    (hprev : ∀ old, alistGet s.leases lid = some old → old = scope) :
    StateInv params (commitPrepare s lid scope auth cred metaVal).2 := by
  have hhasSelf : hasLeaseForScope (alistPut s.leases lid scope) scope = true := by
    rw [hasLeaseForScope_iff (hasNoDupKeys_put lid scope hinv.leasesNoDup)]
    exact ⟨lid, alistGet_put_same _ _ _⟩
  have hpres : ∀ sc, hasLeaseForScope s.leases sc = true →
      hasLeaseForScope (alistPut s.leases lid scope) sc = true :=
    fun _ h => hasLeaseForScope_put_preserve hinv.leasesNoDup hprev h
  unfold commitPrepare
  dsimp only
  refine
    { leasesNoDup := hasNoDupKeys_put lid scope hinv.leasesNoDup
    , authNoDup := by
        cases cred
        · exact hasNoDupKeys_del lid hinv.authNoDup
        · exact hasNoDupKeys_put lid _ hinv.authNoDup
    , authBound := by
        intro p hp
        cases cred with
        | none =>
            simp only [alistDel, List.mem_filter, decide_eq_true_eq] at hp
            obtain ⟨hm, hne⟩ := hp
            obtain ⟨hb, hh⟩ := hinv.authBound p hm
            exact ⟨by rw [alistGet_put_ne _ _ hne]; exact hb, hh⟩
        | some c =>
            simp only [alistPut, List.mem_cons, alistDel, List.mem_filter, decide_eq_true_eq] at hp
            rcases hp with rfl | ⟨hm, hne⟩
            · exact ⟨alistGet_put_same _ _ _, rfl⟩
            · obtain ⟨hb, hh⟩ := hinv.authBound p hm
              exact ⟨by rw [alistGet_put_ne _ _ hne]; exact hb, hh⟩
    , chunkFlightsLen := hinv.chunkFlightsLen
    , windowsLen := hinv.windowsLen
    , proxyAuthLeNow := hinv.proxyAuthLeNow
    , proxyCacheLen := hinv.proxyCacheLen
    , preparedLeased := by
        intro p hp
        simp only [alistPut, List.mem_cons, alistDel, List.mem_filter] at hp
        rcases hp with rfl | ⟨hm, _⟩
        · exact hhasSelf
        · exact hpres _ (hinv.preparedLeased p hm)
    , prepareFlightsLeased := by
        intro p hp
        simp only [alistPut, List.mem_cons, alistDel, List.mem_filter] at hp
        rcases hp with rfl | ⟨hm, _⟩
        · exact hhasSelf
        · exact hpres _ (hinv.prepareFlightsLeased p hm)
    , chunksLeased := fun p hp => hpres _ (hinv.chunksLeased p hp)
    , chunkFlightsLeased := fun p hp => hpres _ (hinv.chunkFlightsLeased p hp)
    , windowsLeased := fun p hp => hpres _ (hinv.windowsLeased p hp) }

theorem step_preserves_inv {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (a : Action Id)
    (hinv : StateInv params s) :
    StateInv params (step params s a).2 := by
  cases a with
  | prepare lid scope auth cred sa authorized metaVal =>
      simp only [step]
      split
      · exact hinv
      · split
        · exact hinv
        · cases hg : alistGet s.leases lid with
          | none =>
              exact commitPrepare_inv hinv lid scope auth cred metaVal (by simp [hg])
          | some prev =>
              dsimp only
              split
              · next heq =>
                  subst heq
                  exact commitPrepare_inv hinv lid prev auth cred metaVal
                    (fun old ho => by rw [hg] at ho; cases ho; rfl)
              · exact hinv
  | read req upstream digestOk =>
      simp only [step]
      split
      · exact hinv
      · next hnot =>
          have hleased : hasLeaseForScope s.leases req.scope = true := by
            simpa using hnot
          split
          · exact hinv
          · split
            · exact hinv
            · cases upstream with
              | none => exact hinv
              | some plain =>
                  dsimp only
                  cases hc : completeChunkFlight req plain digestOk with
                  | none => exact hinv
                  | some verified =>
                      simp only [completeChunkFlight, Bool.and_eq_true, decide_eq_true_eq] at hc
                      split at hc
                      · next hok =>
                          cases hc
                          refine { hinv with
                            chunkFlightsLen := by
                              intro p hp
                              simp only [alistPut, List.mem_cons, alistDel, List.mem_filter] at hp
                              rcases hp with rfl | ⟨hm, _⟩
                              · exact ⟨hok.1.1, hok.1.2⟩
                              · exact hinv.chunkFlightsLen p hm
                            chunksLeased := by
                              intro p hp
                              simp only [alistPut, List.mem_cons, alistDel, List.mem_filter] at hp
                              rcases hp with rfl | ⟨hm, _⟩
                              · exact hleased
                              · exact hinv.chunksLeased p hm
                            chunkFlightsLeased := by
                              intro p hp
                              simp only [alistPut, List.mem_cons, alistDel, List.mem_filter] at hp
                              rcases hp with rfl | ⟨hm, _⟩
                              · exact hleased
                              · exact hinv.chunkFlightsLeased p hm }
                      · cases hc
  | readWindow req upstream =>
      simp only [step]
      split
      · exact hinv
      · next hnot =>
          have hleased : hasLeaseForScope s.leases req.scope = true := by
            simpa using hnot
          split
          · exact hinv
          · cases upstream with
            | none => exact hinv
            | some data =>
                dsimp only
                split
                · next hok =>
                    simp only [decide_eq_true_eq] at hok
                    refine { hinv with
                      windowsLen := by
                        intro p hp
                        simp only [alistPut, List.mem_cons, alistDel, List.mem_filter] at hp
                        rcases hp with rfl | ⟨hm, _⟩
                        · exact hok
                        · exact hinv.windowsLen p hm
                      windowsLeased := by
                        intro p hp
                        simp only [alistPut, List.mem_cons, alistDel, List.mem_filter] at hp
                        rcases hp with rfl | ⟨hm, _⟩
                        · exact hleased
                        · exact hinv.windowsLeased p hm }
                · exact hinv
  | refreshAuth lid cred sa =>
      simp only [step]
      cases hg : alistGet s.leases lid with
      | none => exact hinv
      | some scope =>
          dsimp only
          split
          · exact hinv
          · refine { hinv with
              authNoDup := by
                cases cred
                · exact hasNoDupKeys_del lid hinv.authNoDup
                · exact hasNoDupKeys_put lid _ hinv.authNoDup
              authBound := by
                intro p hp
                cases cred with
                | none =>
                    exact hinv.authBound p (mem_of_filter hp)
                | some c =>
                    simp only [alistPut, List.mem_cons, alistDel, List.mem_filter] at hp
                    rcases hp with rfl | ⟨hm, _⟩
                    · exact ⟨hg, rfl⟩
                    · exact hinv.authBound p hm }
  | release lid =>
      simp only [step]
      have hauthBound : ∀ p ∈ alistDel s.leaseAuth lid,
          alistGet (alistDel s.leases lid) p.1 = some p.2.scope ∧ p.2.host = p.2.scope.host := by
        intro p hp
        simp only [alistDel, List.mem_filter, decide_eq_true_eq] at hp
        obtain ⟨hb, hh⟩ := hinv.authBound p hp.1
        exact ⟨by rw [alistGet_del_ne _ hp.2]; exact hb, hh⟩
      cases hg : alistGet s.leases lid with
      | none =>
          have hkeep : ∀ sc, hasLeaseForScope s.leases sc = true →
              hasLeaseForScope (alistDel s.leases lid) sc = true := by
            intro sc hs
            rw [hasLeaseForScope_del_other hinv.leasesNoDup (by simp [hg])]
            exact hs
          exact
            { hinv with
              leasesNoDup := hasNoDupKeys_del lid hinv.leasesNoDup
              authNoDup := hasNoDupKeys_del lid hinv.authNoDup
              authBound := hauthBound
              preparedLeased := fun p hp => hkeep _ (hinv.preparedLeased p hp)
              prepareFlightsLeased := fun p hp => hkeep _ (hinv.prepareFlightsLeased p hp)
              chunksLeased := fun p hp => hkeep _ (hinv.chunksLeased p hp)
              chunkFlightsLeased := fun p hp => hkeep _ (hinv.chunkFlightsLeased p hp)
              windowsLeased := fun p hp => hkeep _ (hinv.windowsLeased p hp) }
      | some scope =>
          dsimp only
          split
          · next hstill =>
              have hkeep : ∀ sc, hasLeaseForScope s.leases sc = true →
                  hasLeaseForScope (alistDel s.leases lid) sc = true := by
                intro sc hs
                by_cases hsc : sc = scope
                · subst hsc; exact hstill
                · rw [hasLeaseForScope_del_other hinv.leasesNoDup (by simp [hg, Ne.symm hsc])]
                  exact hs
              exact
                { hinv with
                  leasesNoDup := hasNoDupKeys_del lid hinv.leasesNoDup
                  authNoDup := hasNoDupKeys_del lid hinv.authNoDup
                  authBound := hauthBound
                  preparedLeased := fun p hp => hkeep _ (hinv.preparedLeased p hp)
                  prepareFlightsLeased := fun p hp => hkeep _ (hinv.prepareFlightsLeased p hp)
                  chunksLeased := fun p hp => hkeep _ (hinv.chunksLeased p hp)
                  chunkFlightsLeased := fun p hp => hkeep _ (hinv.chunkFlightsLeased p hp)
                  windowsLeased := fun p hp => hkeep _ (hinv.windowsLeased p hp) }
          · have hkeep : ∀ sc, sc ≠ scope → hasLeaseForScope s.leases sc = true →
                hasLeaseForScope (alistDel s.leases lid) sc = true := by
              intro sc hsc hs
              rw [hasLeaseForScope_del_other hinv.leasesNoDup (by simp [hg, Ne.symm hsc])]
              exact hs
            refine
              { leasesNoDup := hasNoDupKeys_del lid hinv.leasesNoDup
              , authNoDup := hasNoDupKeys_del lid hinv.authNoDup
              , authBound := hauthBound
              , chunkFlightsLen := fun p hp =>
                  hinv.chunkFlightsLen p (mem_of_filter hp)
              , windowsLen := fun p hp =>
                  hinv.windowsLen p (mem_of_filter hp)
              , proxyAuthLeNow := hinv.proxyAuthLeNow
              , proxyCacheLen := hinv.proxyCacheLen
              , preparedLeased := by
                  intro p hp
                  simp only [retainScopes, alistFilterKey, List.mem_filter, decide_eq_true_eq] at hp
                  exact hkeep _ hp.2 (hinv.preparedLeased p hp.1)
              , prepareFlightsLeased := by
                  intro p hp
                  simp only [retainScopes, alistFilterKey, List.mem_filter, decide_eq_true_eq] at hp
                  exact hkeep _ hp.2 (hinv.prepareFlightsLeased p hp.1)
              , chunksLeased := by
                  intro p hp
                  simp only [retainScopes, alistFilterKey, List.mem_filter, decide_eq_true_eq] at hp
                  exact hkeep _ hp.2 (hinv.chunksLeased p hp.1)
              , chunkFlightsLeased := by
                  intro p hp
                  simp only [retainScopes, alistFilterKey, List.mem_filter, decide_eq_true_eq] at hp
                  exact hkeep _ hp.2 (hinv.chunkFlightsLeased p hp.1)
              , windowsLeased := by
                  intro p hp
                  simp only [retainScopes, alistFilterKey, List.mem_filter, decide_eq_true_eq] at hp
                  exact hkeep _ hp.2 (hinv.windowsLeased p hp.1) }
  | reconcile active =>
      simp only [step, retainScopes]
      refine
        { leasesNoDup := hasNoDupKeys_dedup active
        , authNoDup := hasNoDupKeys_filter _ hinv.authNoDup
        , authBound := by
            intro p hp
            simp only [List.mem_filter, decide_eq_true_eq] at hp
            exact ⟨hp.2, (hinv.authBound p hp.1).2⟩
        , chunkFlightsLen := fun p hp =>
            hinv.chunkFlightsLen p (mem_of_filter hp)
        , windowsLen := fun p hp =>
            hinv.windowsLen p (mem_of_filter hp)
        , proxyAuthLeNow := hinv.proxyAuthLeNow
        , proxyCacheLen := hinv.proxyCacheLen
        , preparedLeased := by
            intro p hp
            simp only [alistFilterKey, List.mem_filter] at hp
            exact hp.2
        , prepareFlightsLeased := by
            intro p hp
            simp only [alistFilterKey, List.mem_filter] at hp
            exact hp.2
        , chunksLeased := by
            intro p hp
            simp only [alistFilterKey, List.mem_filter] at hp
            exact hp.2
        , chunkFlightsLeased := by
            intro p hp
            simp only [alistFilterKey, List.mem_filter] at hp
            exact hp.2
        , windowsLeased := by
            intro p hp
            simp only [alistFilterKey, List.mem_filter] at hp
            exact hp.2 }
  | proxyGet scope startByte endByte auth startedAt upstreamAuth upstreamData =>
      simp only [step]
      split
      · exact hinv
      · next hle =>
          have hse : startByte ≤ endByte := Nat.le_of_not_lt hle
          have hputAuth : ∀ p ∈ alistPut s.proxyAuthCache (proxyAuthKeyOfScope scope auth) (min startedAt s.now),
              p.2 ≤ s.now := by
            intro p hp
            simp only [alistPut, List.mem_cons, alistDel, List.mem_filter] at hp
            rcases hp with rfl | ⟨hm, _⟩
            · exact Nat.min_le_right _ _
            · exact hinv.proxyAuthLeNow p hm
          have hdelAuth : ∀ p ∈ alistDel s.proxyAuthCache (proxyAuthKeyOfScope scope auth),
              p.2 ≤ s.now :=
            fun p hp => hinv.proxyAuthLeNow p (mem_of_filter hp)
          split
          · split
            · exact hinv
            · split
              · exact { hinv with proxyAuthLeNow := hputAuth }
              · exact { hinv with proxyAuthLeNow := hdelAuth }
          · split
            · exact { hinv with proxyAuthLeNow := hdelAuth }
            · cases upstreamData with
              | none => exact hinv
              | some data =>
                  dsimp only
                  split
                  · next hlen =>
                      exact { hinv with
                        proxyAuthLeNow := hputAuth
                        proxyCacheLen := by
                          intro p hp
                          simp only [alistPut, List.mem_cons, alistDel, List.mem_filter] at hp
                          rcases hp with rfl | ⟨hm, _⟩
                          · exact ⟨hse, hlen⟩
                          · exact hinv.proxyCacheLen p hm }
                  · exact hinv
  | tick dt =>
      simp only [step]
      exact { hinv with
        proxyAuthLeNow := fun p hp => Nat.le_trans (hinv.proxyAuthLeNow p hp) (Nat.le_add_right _ _) }

theorem runTrace_preserves_inv {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (trace : List (Action Id))
    (hinv : StateInv params s) :
    StateInv params (runTrace params s trace) := by
  induction trace generalizing s with
  | nil => exact hinv
  | cons a rest ih => exact ih _ (step_preserves_inv params s a hinv)

theorem reachable_inv {Id : Type} [DecidableEq Id]
    (params : CacheParams) (trace : List (Action Id)) :
    StateInv params (runTrace params (initState Id) trace) :=
  runTrace_preserves_inv params (initState Id) trace (initState_inv params)

/-! ## Chunk-flight coalescing, chunk-slice bounds, and window-cache length -/

theorem chunkFlight_coalesce_preserves_len {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (req : ChunkReq Id) (plain : List Nat)
    (hinv : StateInv params s)
    (hhit : coalesceChunkFlight s req = some plain) :
    0 < req.uncompSize ∧ plain.length = req.uncompSize := by
  have hm := alistGet_mem hhit
  exact hinv.chunkFlightsLen (chunkFlightKey req, plain) hm

theorem read_chunk_preserves_len {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (req : ChunkReq Id)
    (upstream : Option (List Nat)) (digestOk : Bool)
    (plain : List Nat) (hit : Bool)
    (hinv : StateInv params s)
    (hout : (step params s (.read req upstream digestOk)).1 = .chunk plain hit) :
    plain.length = req.uncompSize := by
  simp only [step] at hout
  split at hout
  · cases hout
  · cases hcc : alistGet s.chunkCache (scopedChunkKey req.scope req.algo req.chunkId) with
    | some cp =>
        simp only [hcc] at hout
        by_cases hlen : cp.length = req.uncompSize
        · simp only [hlen, ↓reduceIte] at hout
          cases hout; exact hlen
        · simp only [hlen, ↓reduceIte] at hout
          cases hcf : coalesceChunkFlight s req with
          | some fp =>
              simp only [hcf] at hout
              cases hout
              exact (chunkFlight_coalesce_preserves_len params s req plain hinv hcf).2
          | none =>
              simp only [hcf] at hout
              cases upstream with
              | none => cases hout
              | some up =>
                  cases hc : completeChunkFlight req up digestOk with
                  | none => simp [hc] at hout
                  | some v =>
                      simp only [hc] at hout
                      cases hout
                      simp only [completeChunkFlight] at hc
                      split at hc
                      · next hok =>
                          simp only [Bool.and_eq_true, decide_eq_true_eq] at hok
                          cases hc; exact hok.1.2
                      · cases hc
    | none =>
        simp only [hcc] at hout
        cases hcf : coalesceChunkFlight s req with
        | some fp =>
            simp only [hcf] at hout
            cases hout
            exact (chunkFlight_coalesce_preserves_len params s req plain hinv hcf).2
        | none =>
            simp only [hcf] at hout
            cases upstream with
            | none => cases hout
            | some up =>
                cases hc : completeChunkFlight req up digestOk with
                | none => simp [hc] at hout
                | some v =>
                    simp only [hc] at hout
                    cases hout
                    simp only [completeChunkFlight] at hc
                    split at hc
                    · next hok =>
                        simp only [Bool.and_eq_true, decide_eq_true_eq] at hok
                        cases hc; exact hok.1.2
                    · cases hc

theorem chunk_slice_in_bounds {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (req : ChunkReq Id)
    (upstream : Option (List Nat)) (digestOk : Bool)
    (data : List Nat) (hit : Bool)
    (chunkOff reqStart reqEnd : Nat)
    (hinv : StateInv params s)
    (hout : (step params s (.read req upstream digestOk)).1 = .chunk data hit)
    (hov : max reqStart chunkOff < min reqEnd (chunkOff + req.uncompSize)) :
    let lo := max reqStart chunkOff
    let hi := min reqEnd (chunkOff + req.uncompSize)
    let off := lo - chunkOff
    off + (hi - lo) ≤ data.length := by
  have hlen := read_chunk_preserves_len params s req upstream digestOk data hit hinv hout
  dsimp only
  omega

theorem windowCache_hit_len {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (req : WindowReq Id) (data : List Nat)
    (hinv : StateInv params s)
    (hhit : alistGet s.windowCache (windowKey req) = some data) :
    0 < params.windowSize
      ∧ req.winIdx * params.windowSize ≤ req.winEnd
      ∧ data.length = windowWantLen params.windowSize req.winIdx req.winEnd :=
  hinv.windowsLen (windowKey req, data) (alistGet_mem hhit)

theorem readWindow_preserves_len {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (req : WindowReq Id)
    (upstream : Option (List Nat)) (data : List Nat) (hit : Bool)
    (hinv : StateInv params s)
    (hout : (step params s (.readWindow req upstream)).1 = .window data hit) :
    0 < params.windowSize
      ∧ req.winIdx * params.windowSize ≤ req.winEnd
      ∧ data.length = windowWantLen params.windowSize req.winIdx req.winEnd := by
  simp only [step] at hout
  split at hout
  · cases hout
  · cases hw : alistGet s.windowCache (windowKey req) with
    | some d =>
        simp only [hw] at hout
        cases hout
        exact windowCache_hit_len params s req data hinv hw
    | none =>
        simp only [hw] at hout
        cases upstream with
        | none => cases hout
        | some d =>
            dsimp only at hout
            split at hout
            · next hok =>
                simp only [decide_eq_true_eq] at hok
                cases hout; exact hok
            · cases hout

theorem readWindow_distinct_end_isolated {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (r1 r2 : WindowReq Id)
    (upstream : Option (List Nat)) (hne : r1.winEnd ≠ r2.winEnd) :
    alistGet (step params s (.readWindow r1 upstream)).2.windowCache (windowKey r2) =
      alistGet s.windowCache (windowKey r2) := by
  have hkne : windowKey r2 ≠ windowKey r1 := by
    intro h
    have := (windowKey_injective r2 r1).mp h
    exact hne (by rw [this])
  simp only [step]
  split
  · rfl
  · split
    · rfl
    · cases upstream with
      | none => rfl
      | some _ =>
          dsimp only
          split
          · exact alistGet_put_ne _ _ hkne
          · rfl

/-! ## Credential scoping, release, refreshAuth, and reconcile -/

private theorem mem_authForScope_iff {Id : Type} [DecidableEq Id]
    (s : State Id) (scope : ScopeKey Id) (lid c : Id) :
    (lid, c) ∈ authForScope s scope ↔
      ∃ lc, (lid, lc) ∈ s.leaseAuth ∧ lc.scope = scope ∧ lc.host = scope.host ∧ lc.cred = c := by
  simp only [authForScope, List.mem_filterMap]
  constructor
  · rintro ⟨⟨l, lc⟩, hm, hf⟩
    split at hf
    · next hcond =>
        cases hf
        exact ⟨lc, hm, hcond.1, hcond.2, rfl⟩
    · cases hf
  · rintro ⟨lc, hm, hs, hh, rfl⟩
    exact ⟨(lid, lc), hm, by simp [hs, hh]⟩

theorem release_removes_lease_auth {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (lid : Id) :
    let s' := (step params s (.release lid)).2
    alistGet s'.leases lid = none
      ∧ alistGet s'.leaseAuth lid = none
      ∧ (∀ scope, authForLease s' lid scope = none)
      ∧ (∀ scope c, (lid, c) ∉ authForScope s' scope) := by
  dsimp only
  have hfields :
      (step params s (.release lid)).2.leases = alistDel s.leases lid
        ∧ (step params s (.release lid)).2.leaseAuth = alistDel s.leaseAuth lid := by
    simp only [step]
    split
    · exact ⟨rfl, rfl⟩
    · split <;> simp [retainScopes]
  refine ⟨by rw [hfields.1]; exact alistGet_del_same _ _,
          by rw [hfields.2]; exact alistGet_del_same _ _,
          ?_, ?_⟩
  · intro scope
    simp [authForLease, hfields.1, alistGet_del_same]
  · intro scope c hm
    rw [mem_authForScope_iff, hfields.2] at hm
    rcases hm with ⟨lc, hmem, _⟩
    simp [alistDel, List.mem_filter] at hmem

private theorem step_keeps_unheld_no_auth {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (a : Action Id) (lid : Id)
    (hl : alistGet s.leases lid = none)
    (ha : alistGet s.leaseAuth lid = none)
    (hno : a.doesNotReacquire lid = true) :
    alistGet (step params s a).2.leases lid = none
      ∧ alistGet (step params s a).2.leaseAuth lid = none := by
  cases a with
  | prepare lid' scope auth cred sa authorized metaVal =>
      simp only [Action.doesNotReacquire, decide_eq_true_eq] at hno
      have hne : lid ≠ lid' := Ne.symm hno
      have hcp :
          alistGet (commitPrepare s lid' scope auth cred metaVal).2.leases lid = none
            ∧ alistGet (commitPrepare s lid' scope auth cred metaVal).2.leaseAuth lid = none := by
        unfold commitPrepare
        dsimp only
        refine ⟨by rw [alistGet_put_ne _ _ hne]; exact hl, ?_⟩
        cases cred
        · rw [alistGet_del_ne _ hne]; exact ha
        · rw [alistGet_put_ne _ _ hne]; exact ha
      simp only [step]
      split
      · exact ⟨hl, ha⟩
      · split
        · exact ⟨hl, ha⟩
        · split
          · split
            · exact hcp
            · exact ⟨hl, ha⟩
          · exact hcp
  | read req upstream digestOk =>
      simp only [step]
      split
      · exact ⟨hl, ha⟩
      · split
        · exact ⟨hl, ha⟩
        · split
          · exact ⟨hl, ha⟩
          · cases upstream with
            | none => exact ⟨hl, ha⟩
            | some _ => dsimp only; split <;> exact ⟨hl, ha⟩
  | readWindow req upstream =>
      simp only [step]
      split
      · exact ⟨hl, ha⟩
      · split
        · exact ⟨hl, ha⟩
        · cases upstream with
          | none => exact ⟨hl, ha⟩
          | some _ => dsimp only; split <;> exact ⟨hl, ha⟩
  | refreshAuth lid' cred sa =>
      simp only [step]
      by_cases heq : lid' = lid
      · subst heq
        simp [hl, ha]
      · have hne : lid ≠ lid' := Ne.symm heq
        split
        · exact ⟨hl, ha⟩
        · split
          · exact ⟨hl, ha⟩
          · refine ⟨hl, ?_⟩
            cases cred
            · rw [alistGet_del_ne _ hne]; exact ha
            · rw [alistGet_put_ne _ _ hne]; exact ha
  | release lid' =>
      have hfields :
          (step params s (.release lid')).2.leases = alistDel s.leases lid'
            ∧ (step params s (.release lid')).2.leaseAuth = alistDel s.leaseAuth lid' := by
        simp only [step]
        split
        · exact ⟨rfl, rfl⟩
        · split <;> simp [retainScopes]
      rw [hfields.1, hfields.2]
      by_cases heq : lid = lid'
      · subst heq; exact ⟨alistGet_del_same _ _, alistGet_del_same _ _⟩
      · exact ⟨by rw [alistGet_del_ne _ heq]; exact hl,
               by rw [alistGet_del_ne _ heq]; exact ha⟩
  | reconcile active =>
      simp only [Action.doesNotReacquire, Option.isNone_iff_eq_none] at hno
      simp only [step, retainScopes]
      refine ⟨by rw [alistGet_dedup]; exact hno, ?_⟩
      rw [alistGet_none_iff]
      intro p hp
      exact (alistGet_none_iff s.leaseAuth lid).mp ha p (mem_of_filter hp)
  | proxyGet scope startByte endByte auth startedAt upstreamAuth upstreamData =>
      simp only [step]
      split
      · exact ⟨hl, ha⟩
      · split
        · split
          · exact ⟨hl, ha⟩
          · split <;> exact ⟨hl, ha⟩
        · split
          · exact ⟨hl, ha⟩
          · cases upstreamData with
            | none => exact ⟨hl, ha⟩
            | some _ => dsimp only; split <;> exact ⟨hl, ha⟩
  | tick _ => exact ⟨hl, ha⟩

theorem released_auth_stays_absent {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (lid : Id) (tail : List (Action Id))
    (htail : ∀ a ∈ tail, a.doesNotReacquire lid = true) :
    let s'' := runTrace params (step params s (.release lid)).2 tail
    alistGet s''.leases lid = none
      ∧ (∀ scope, authForLease s'' lid scope = none)
      ∧ (∀ scope c, (lid, c) ∉ authForScope s'' scope)
      ∧ (∀ scope c, (∀ l', l' ≠ lid → (l', c) ∉ authForScope s'' scope) →
          c ∉ authCredsForScope s'' scope) := by
  have h0 := release_removes_lease_auth params s lid
  have hrun : ∀ (st : State Id) (tr : List (Action Id)),
      alistGet st.leases lid = none →
      alistGet st.leaseAuth lid = none →
      (∀ a ∈ tr, a.doesNotReacquire lid = true) →
      alistGet (runTrace params st tr).leases lid = none
        ∧ alistGet (runTrace params st tr).leaseAuth lid = none := by
    intro st tr
    induction tr generalizing st with
    | nil => intro hl ha _; exact ⟨hl, ha⟩
    | cons a rest ih =>
        intro hl ha hall
        obtain ⟨hl', ha'⟩ := step_keeps_unheld_no_auth params st a lid hl ha
          (hall a (List.Mem.head _))
        exact ih _ hl' ha' (fun x hx => hall x (List.Mem.tail _ hx))
  obtain ⟨hl, ha⟩ := hrun _ tail h0.1 h0.2.1 htail
  have hnotmem : ∀ scope c,
      (lid, c) ∉ authForScope (runTrace params (step params s (.release lid)).2 tail) scope := by
    intro scope c hm
    rw [mem_authForScope_iff] at hm
    rcases hm with ⟨lc, hmem, _⟩
    exact (alistGet_none_iff _ lid).mp ha (lid, lc) hmem rfl
  refine ⟨hl, fun scope => by simp [authForLease, hl], hnotmem, ?_⟩
  intro scope c hother hc
  simp only [authCredsForScope, List.mem_map] at hc
  rcases hc with ⟨⟨l', c'⟩, hm, rfl⟩
  by_cases heq : l' = lid
  · subst heq; exact hnotmem scope c' hm
  · exact hother l' heq hm

theorem reconcile_drops_unmatched_auth {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (active : List (Id × ScopeKey Id))
    (lid : Id) (scope : ScopeKey Id)
    (hne : alistGet active lid ≠ some scope) :
    ∀ c, (lid, c) ∉ authForScope (step params s (.reconcile active)).2 scope := by
  intro c hm
  rw [mem_authForScope_iff] at hm
  rcases hm with ⟨lc, hmem, hsc, _, _⟩
  simp only [step, retainScopes, List.mem_filter, decide_eq_true_eq, alistGet_dedup] at hmem
  rw [hsc] at hmem
  exact hne hmem.2

theorem reconcile_dedups_leases {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (active : List (Id × ScopeKey Id)) :
    hasNoDupKeys (step params s (.reconcile active)).2.leases = true := by
  simp [step, retainScopes, hasNoDupKeys_dedup]

private theorem find?_some_of_mem {α : Type} (xs : List α) (p : α → Bool)
    {x : α} (hm : x ∈ xs) (hx : p x = true) :
    ∃ y, xs.find? p = some y ∧ p y = true := by
  induction xs with
  | nil => cases hm
  | cons a rest ih =>
      simp only [List.find?_cons]
      cases ha : p a
      · cases hm with
        | head => rw [hx] at ha; cases ha
        | tail _ ht => exact ih ht
      · exact ⟨a, rfl, ha⟩

theorem refreshAuth_preserves_other_lease {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id)
    (lid1 lid2 : Id) (scope : ScopeKey Id) (c1 : Id)
    (newCred serverAddr : Option Id) (isValid : Id → Bool)
    (hne : lid1 ≠ lid2)
    (hheld : authForLease s lid1 scope = some c1)
    (hvalid : isValid c1 = true) :
    let s' := (step params s (.refreshAuth lid2 newCred serverAddr)).2
    authForLease s' lid1 scope = some c1
      ∧ (lid1, c1) ∈ authForScope s' scope
      ∧ ∃ lid c, authForScopeFirstValid s' scope isValid = some (lid, c)
          ∧ isValid c = true := by
  dsimp only
  have hsame :
      alistGet (step params s (.refreshAuth lid2 newCred serverAddr)).2.leases lid1 =
        alistGet s.leases lid1
      ∧ alistGet (step params s (.refreshAuth lid2 newCred serverAddr)).2.leaseAuth lid1 =
        alistGet s.leaseAuth lid1 := by
    simp only [step]
    split
    · exact ⟨rfl, rfl⟩
    · split
      · exact ⟨rfl, rfl⟩
      · refine ⟨rfl, ?_⟩
        cases newCred
        · exact alistGet_del_ne _ hne
        · exact alistGet_put_ne _ _ hne
  have hheld' : authForLease (step params s (.refreshAuth lid2 newCred serverAddr)).2 lid1 scope = some c1 := by
    unfold authForLease
    rw [hsame.1, hsame.2]
    exact hheld
  have hmem' : (lid1, c1) ∈ authForScope (step params s (.refreshAuth lid2 newCred serverAddr)).2 scope := by
    unfold authForLease at hheld'
    cases hl : alistGet (step params s (.refreshAuth lid2 newCred serverAddr)).2.leases lid1 <;>
      cases ha : alistGet (step params s (.refreshAuth lid2 newCred serverAddr)).2.leaseAuth lid1 <;>
      simp only [hl, ha] at hheld'
    · cases hheld'
    · cases hheld'
    · cases hheld'
    · next ls lc =>
        split at hheld'
        · next hcond =>
            cases hheld'
            rw [mem_authForScope_iff]
            exact ⟨lc, alistGet_mem ha, hcond.2.1, hcond.2.2, rfl⟩
        · cases hheld'
  obtain ⟨⟨lid, c⟩, hf, hv⟩ := find?_some_of_mem
    (authForScope (step params s (.refreshAuth lid2 newCred serverAddr)).2 scope)
    (fun p => isValid p.2) hmem' hvalid
  exact ⟨hheld', hmem', lid, c, hf, hv⟩

/-! ## Authorization checks on `prepare` and `proxyGet` -/

theorem proxyAuthFresh_iff {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (ak : ProxyAuthKey Id) :
    proxyAuthFresh params s ak = true ↔
      ∃ verifiedAt, alistGet s.proxyAuthCache ak = some verifiedAt
        ∧ s.now < verifiedAt + params.authTTL := by
  unfold proxyAuthFresh
  cases alistGet s.proxyAuthCache ak <;> simp

theorem prepare_unauthorized_denied {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id)
    (lid : Id) (scope : ScopeKey Id) (auth : AuthTag Id)
    (cred serverAddr : Option Id) (metaVal : Id) :
    step params s (.prepare lid scope auth cred serverAddr false metaVal) = (.denied, s) := by
  simp only [step]
  split <;> simp

theorem prepare_serverAddr_mismatch_denied {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id)
    (lid : Id) (scope : ScopeKey Id) (auth : AuthTag Id)
    (c sa : Id) (authorized : Bool) (metaVal : Id)
    (hne : sa ≠ scope.host) :
    step params s (.prepare lid scope auth (some c) (some sa) authorized metaVal) = (.denied, s) := by
  simp [step, serverAddrMatches, hne]

theorem proxyGet_unauthorized_no_206_when_not_fresh {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id)
    (scope : ScopeKey Id) (startByte endByte : Nat) (auth : AuthTag Id)
    (startedAt : Nat) (upstreamData : Option (List Nat))
    (hrange : startByte ≤ endByte)
    (hstale : proxyAuthFresh params s (proxyAuthKeyOfScope scope auth) = false) :
    let res := step params s (.proxyGet scope startByte endByte auth startedAt false upstreamData)
    res.1 = .denied
      ∧ alistGet res.2.proxyAuthCache (proxyAuthKeyOfScope scope auth) = none := by
  dsimp only
  have hnotlt : ¬ endByte < startByte := Nat.not_lt_of_ge hrange
  simp only [step, hnotlt, ↓reduceIte]
  cases alistGet s.proxyCache ⟨scope, startByte, endByte⟩ <;>
    simp [hstale, alistGet_del_same]

theorem proxyGet_unauthorized_after_ttl_denied {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id)
    (scope : ScopeKey Id) (startByte endByte : Nat) (auth : AuthTag Id)
    (dt startedAt : Nat) (upstreamData : Option (List Nat))
    (hinv : StateInv params s)
    (hdt : params.authTTL ≤ dt)
    (hrange : startByte ≤ endByte) :
    let s' := (step params s (.tick dt)).2
    (step params s' (.proxyGet scope startByte endByte auth startedAt false upstreamData)).1 = .denied := by
  dsimp only
  have hstale : proxyAuthFresh params (step params s (.tick dt)).2 (proxyAuthKeyOfScope scope auth) = false := by
    apply Bool.eq_false_iff.mpr
    intro hf
    rw [proxyAuthFresh_iff] at hf
    rcases hf with ⟨vAt, hg, hlt⟩
    simp only [step] at hg hlt
    have hle := hinv.proxyAuthLeNow _ (alistGet_mem hg)
    dsimp only at hle
    omega
  exact (proxyGet_unauthorized_no_206_when_not_fresh params _ scope startByte endByte auth startedAt upstreamData hrange hstale).1

theorem proxyGet_never_authorized_trace_denied {Id : Type} [DecidableEq Id]
    (params : CacheParams) (trace : List (Action Id))
    (scope : ScopeKey Id) (startByte endByte : Nat) (auth : AuthTag Id)
    (startedAt : Nat) (upstreamData : Option (List Nat))
    (hrange : startByte ≤ endByte)
    (hnever : ∀ a ∈ trace, a.doesNotAuthorizeProxy (proxyAuthKeyOfScope scope auth) = true) :
    let s := runTrace params (initState Id) trace
    (step params s (.proxyGet scope startByte endByte auth startedAt false upstreamData)).1 = .denied := by
  let ak := proxyAuthKeyOfScope scope auth
  have habs : ∀ (st : State Id) (tr : List (Action Id)),
      alistGet st.proxyAuthCache ak = none →
      (∀ a ∈ tr, a.doesNotAuthorizeProxy ak = true) →
      alistGet (runTrace params st tr).proxyAuthCache ak = none := by
    intro st tr
    induction tr generalizing st with
    | nil => intro h _; exact h
    | cons a rest ih =>
        intro h hall
        have ha := hall a (List.Mem.head _)
        apply ih _ ?_ (fun x hx => hall x (List.Mem.tail _ hx))
        cases a with
        | prepare lid sc au cr sa ok mv =>
            simp only [step, commitPrepare]
            split <;> try exact h
            split <;> try exact h
            split <;> try exact h
            split <;> exact h
        | read req up dok =>
            simp only [step]
            split <;> try exact h
            split <;> try exact h
            split <;> try exact h
            cases up with
            | none => exact h
            | some _ => dsimp only; split <;> exact h
        | readWindow req up =>
            simp only [step]
            split <;> try exact h
            split <;> try exact h
            cases up with
            | none => exact h
            | some _ => dsimp only; split <;> exact h
        | refreshAuth lid cr sa =>
            simp only [step]
            split <;> try exact h
            split <;> exact h
        | release lid =>
            simp only [step]
            split <;> try exact h
            split <;> simpa [retainScopes] using h
        | reconcile _ => simpa [step, retainScopes] using h
        | tick _ => exact h
        | proxyGet sc sb eb au stAt upAuth upData =>
            simp only [Action.doesNotAuthorizeProxy, Bool.not_eq_true', Bool.and_eq_false_iff,
              decide_eq_false_iff_not] at ha
            have hdel : alistGet (alistDel st.proxyAuthCache (proxyAuthKeyOfScope sc au)) ak = none := by
              by_cases heq : ak = proxyAuthKeyOfScope sc au
              · rw [heq]; exact alistGet_del_same _ _
              · rw [alistGet_del_ne _ heq]; exact h
            simp only [step]
            split <;> try exact h
            split
            · split <;> try exact h
              split
              · next hup =>
                  have hne : ak ≠ proxyAuthKeyOfScope sc au := by
                    rcases ha with h1 | h2
                    · exact Ne.symm h1
                    · rw [hup] at h2; cases h2
                  rw [alistGet_put_ne _ _ hne]; exact h
              · exact hdel
            · split
              · exact hdel
              · next hnot =>
                  have hup : upAuth = true := by simpa using hnot
                  have hne : ak ≠ proxyAuthKeyOfScope sc au := by
                    rcases ha with h1 | h2
                    · exact Ne.symm h1
                    · rw [hup] at h2; cases h2
                  cases upData with
                  | none => exact h
                  | some _ =>
                      dsimp only
                      split
                      · rw [alistGet_put_ne _ _ hne]; exact h
                      · exact h
  have hnone := habs (initState Id) trace rfl hnever
  have hstale : proxyAuthFresh params (runTrace params (initState Id) trace) ak = false := by
    simp [proxyAuthFresh, hnone]
  exact (proxyGet_unauthorized_no_206_when_not_fresh params _ scope startByte endByte auth startedAt upstreamData hrange hstale).1

theorem proxyGet_miss_deny_revokes_auth {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id)
    (scope : ScopeKey Id) (startByte endByte : Nat) (auth : AuthTag Id)
    (startedAt : Nat) (upstreamData : Option (List Nat))
    (hrange : startByte ≤ endByte)
    (hmiss : alistGet s.proxyCache ⟨scope, startByte, endByte⟩ = none) :
    let res := step params s (.proxyGet scope startByte endByte auth startedAt false upstreamData)
    res.1 = .denied
      ∧ alistGet res.2.proxyAuthCache (proxyAuthKeyOfScope scope auth) = none := by
  have hnotlt : ¬ endByte < startByte := Nat.not_lt_of_ge hrange
  simp [step, hnotlt, hmiss, alistGet_del_same]

theorem proxyGet_auth_timestamp_bound {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id)
    (scope : ScopeKey Id) (startByte endByte : Nat) (auth : AuthTag Id)
    (startedAt : Nat) (upstreamData : Option (List Nat))
    (data : List Nat) (hit : Bool)
    (hrefresh : proxyAuthFresh params s (proxyAuthKeyOfScope scope auth) = false
      ∨ alistGet s.proxyCache ⟨scope, startByte, endByte⟩ = none)
    (hok : (step params s (.proxyGet scope startByte endByte auth startedAt true upstreamData)).1 =
      .ok206 data hit) :
    let s' := (step params s (.proxyGet scope startByte endByte auth startedAt true upstreamData)).2
    ∃ vAt, alistGet s'.proxyAuthCache (proxyAuthKeyOfScope scope auth) = some vAt
      ∧ vAt ≤ min startedAt s.now := by
  dsimp only
  simp only [step] at hok ⊢
  by_cases hlt : endByte < startByte
  · simp [hlt] at hok
  · simp only [hlt, ↓reduceIte] at hok ⊢
    cases hpc : alistGet s.proxyCache ⟨scope, startByte, endByte⟩ with
    | some cached =>
        have hstale : proxyAuthFresh params s (proxyAuthKeyOfScope scope auth) = false := by
          rcases hrefresh with hs | hm
          · exact hs
          · rw [hpc] at hm; cases hm
        simp only [hstale, Bool.false_eq_true, ↓reduceIte]
        exact ⟨min startedAt s.now, by simp [alistPut, alistGet], Nat.le_refl _⟩
    | none =>
        simp only [hpc, Bool.not_true, Bool.false_eq_true, ↓reduceIte] at hok ⊢
        cases upstreamData with
        | none => cases hok
        | some d =>
            by_cases hlen : d.length = endByte - startByte + 1
            · simp only [hlen, ↓reduceIte]
              exact ⟨min startedAt s.now, by simp [alistPut, alistGet], Nat.le_refl _⟩
            · simp [hlen] at hok

/-! ## Multi-tenant non-interference -/

private theorem scopeEq_refl {Id : Type} [DecidableEq Id]
    (sB : ScopeKey Id) (s : State Id) : ScopeEq sB s s :=
  ⟨rfl, rfl, fun _ => rfl, fun _ => Iff.rfl, rfl, fun _ => rfl, rfl,
   fun _ _ => rfl, fun _ _ => rfl, fun _ _ => rfl, fun _ _ => rfl, fun _ => rfl⟩

private theorem scopeEq_trans {Id : Type} [DecidableEq Id]
    {sB : ScopeKey Id} {s1 s2 s3 : State Id}
    (h12 : ScopeEq sB s1 s2) (h23 : ScopeEq sB s2 s3) : ScopeEq sB s1 s3 :=
  ⟨h12.nowEq.trans h23.nowEq,
   h12.preparedEq.trans h23.preparedEq,
   fun a => (h12.prepareFlightsEq a).trans (h23.prepareFlightsEq a),
   fun l => (h12.leasesEq l).trans (h23.leasesEq l),
   h12.hasLeaseEq.trans h23.hasLeaseEq,
   fun l => (h12.authLeaseEq l).trans (h23.authLeaseEq l),
   h12.authScopeEq.trans h23.authScopeEq,
   fun k hk => (h12.chunksEq k hk).trans (h23.chunksEq k hk),
   fun k hk => (h12.chunkFlightsEq k hk).trans (h23.chunkFlightsEq k hk),
   fun k hk => (h12.windowsEq k hk).trans (h23.windowsEq k hk),
   fun k hk => (h12.proxyCacheEq k hk).trans (h23.proxyCacheEq k hk),
   fun a => (h12.proxyAuthEq a).trans (h23.proxyAuthEq a)⟩

private def authScopeList {Id : Type} [DecidableEq Id]
    (xs : List (Id × LeaseCred Id)) (sB : ScopeKey Id) : List (Id × Id) :=
  xs.filterMap fun p =>
    if p.2.scope = sB ∧ p.2.host = sB.host then some (p.1, p.2.cred) else none

private theorem authScopeList_del_other {Id : Type} [DecidableEq Id]
    (xs : List (Id × LeaseCred Id)) (sB : ScopeKey Id) (lid : Id)
    (hnot : ∀ p ∈ xs, p.1 = lid → p.2.scope ≠ sB) :
    authScopeList (alistDel xs lid) sB = authScopeList xs sB := by
  induction xs with
  | nil => rfl
  | cons p rest ih =>
      have hrest := ih (fun q hq => hnot q (List.Mem.tail _ hq))
      simp only [alistDel, List.filter_cons, authScopeList, List.filterMap_cons]
      by_cases hp : p.1 = lid
      · have hsc := hnot p (List.Mem.head _) hp
        simp only [hp, ne_eq, not_true_eq_false, decide_false, hsc, false_and, ↓reduceIte]
        exact hrest
      · simp only [ne_eq, hp, not_false_eq_true, decide_true, ↓reduceIte, List.filterMap_cons]
        by_cases hs : p.2.scope = sB ∧ p.2.host = sB.host
        · simp only [hs]
          exact congrArg (List.cons (p.1, p.2.cred)) hrest
        · simp only [hs, ↓reduceIte]
          exact hrest

private theorem authScopeList_filter_keep {Id : Type} [DecidableEq Id]
    (xs : List (Id × LeaseCred Id)) (sB : ScopeKey Id)
    (pred : Id × LeaseCred Id → Bool)
    (hkeep : ∀ p ∈ xs, p.2.scope = sB → pred p = true) :
    authScopeList (xs.filter pred) sB = authScopeList xs sB := by
  induction xs with
  | nil => rfl
  | cons p rest ih =>
      have hrest := ih (fun q hq => hkeep q (List.Mem.tail _ hq))
      simp only [List.filter_cons, authScopeList, List.filterMap_cons]
      cases hp : pred p
      · by_cases hsc : p.2.scope = sB
        · have := hkeep p (List.Mem.head _) hsc
          rw [this] at hp; cases hp
        · simp only [hsc, false_and, ↓reduceIte]
          exact hrest
      · simp only [↓reduceIte, List.filterMap_cons]
        by_cases hs : p.2.scope = sB ∧ p.2.host = sB.host
        · simp only [hs]
          exact congrArg (List.cons (p.1, p.2.cred)) hrest
        · simp only [hs, ↓reduceIte]
          exact hrest

private theorem authScopeList_del_eq_filter {Id : Type} [DecidableEq Id]
    (xs : List (Id × LeaseCred Id)) (sB : ScopeKey Id) (lid : Id) :
    authScopeList (alistDel xs lid) sB =
      (authScopeList xs sB).filter (fun q => decide (q.1 ≠ lid)) := by
  induction xs with
  | nil => rfl
  | cons p rest ih =>
      simp only [alistDel, List.filter_cons, authScopeList, List.filterMap_cons]
      by_cases hl : p.1 = lid <;> by_cases hs : p.2.scope = sB ∧ p.2.host = sB.host <;>
        simp [hl, hs, authScopeList, alistDel] at ih ⊢ <;> exact ih

private theorem authScopeList_reconcile_eq_filter {Id : Type} [DecidableEq Id]
    (xs : List (Id × LeaseCred Id)) (sB : ScopeKey Id)
    (leases' : List (Id × ScopeKey Id)) :
    authScopeList (xs.filter (fun p => decide (alistGet leases' p.1 = some p.2.scope))) sB =
      (authScopeList xs sB).filter (fun q => decide (alistGet leases' q.1 = some sB)) := by
  induction xs with
  | nil => rfl
  | cons p rest ih =>
      simp only [List.filter_cons, authScopeList, List.filterMap_cons]
      by_cases hs : p.2.scope = sB
      · by_cases hk : alistGet leases' p.1 = some sB <;>
          by_cases hh : p.2.host = sB.host <;>
          simp [hs, hk, hh, authScopeList] at ih ⊢ <;> exact ih
      · by_cases hk : alistGet leases' p.1 = some p.2.scope <;>
          simp [hs, hk, authScopeList] at ih ⊢ <;> exact ih

private theorem commitPrepare_away {Id : Type} [DecidableEq Id]
    {params : CacheParams} {s : State Id} (hinv : StateInv params s)
    {sB scope : ScopeKey Id} (hsc : scope ≠ sB)
    (lid : Id) (auth : AuthTag Id) (cred : Option Id) (metaVal : Id)
    (hlid : alistGet s.leases lid ≠ some sB) :
    ScopeEq sB s (commitPrepare s lid scope auth cred metaVal).2 := by
  have hnotAuth : ∀ p ∈ s.leaseAuth, p.1 = lid → p.2.scope ≠ sB := by
    intro p hp h1 h2
    have hb := (hinv.authBound p hp).1
    rw [h1, h2] at hb
    exact hlid hb
  have hleases : ∀ l,
      alistGet s.leases l = some sB ↔ alistGet (alistPut s.leases lid scope) l = some sB := by
    intro l
    by_cases hl : l = lid
    · subst hl; simp [alistGet_put_same, hlid, hsc]
    · simp [alistGet_put_ne _ _ hl]
  unfold commitPrepare
  dsimp only
  refine
    { nowEq := rfl
    , preparedEq := (alistGet_put_ne _ _ (Ne.symm hsc)).symm
    , prepareFlightsEq := fun a =>
        (alistGet_put_ne _ _ (by intro h; simp [prepareFlightKey] at h; exact hsc h.1.symm)).symm
    , leasesEq := hleases
    , hasLeaseEq := hasLeaseForScope_eq_of_iff hinv.leasesNoDup
        (hasNoDupKeys_put lid scope hinv.leasesNoDup) sB hleases
    , authLeaseEq := by
        intro l
        by_cases hl : l = lid
        · subst hl
          unfold authForLease
          simp only [alistGet_put_same]
          cases hg : alistGet s.leases l <;> cases alistGet s.leaseAuth l <;>
            cases cred <;> simp [alistGet_put_same, alistGet_del_same, hsc] <;>
            (intro he _ _; exact hlid (by rw [hg, he]))
        · unfold authForLease
          rw [alistGet_put_ne _ _ hl]
          cases cred
          · rw [alistGet_del_ne _ hl]
          · rw [alistGet_put_ne _ _ hl]
    , authScopeEq := by
        change authScopeList s.leaseAuth sB = _
        cases cred with
        | none => exact (authScopeList_del_other s.leaseAuth sB lid hnotAuth).symm
        | some c =>
            change authScopeList s.leaseAuth sB =
              authScopeList ((lid, ⟨scope, scope.host, c, s.nextSeq⟩) :: alistDel s.leaseAuth lid) sB
            simp only [authScopeList, List.filterMap_cons, hsc, false_and, ↓reduceIte]
            exact (authScopeList_del_other s.leaseAuth sB lid hnotAuth).symm
    , chunksEq := fun _ _ => rfl
    , chunkFlightsEq := fun _ _ => rfl
    , windowsEq := fun _ _ => rfl
    , proxyCacheEq := fun _ _ => rfl
    , proxyAuthEq := fun _ => rfl }

private theorem alistGet_filter_none_of_unleased {K V : Type} [DecidableEq K]
    {xs : List (K × V)} {pred : K → Bool} {k : K}
    (hall : ∀ p ∈ xs, pred p.1 = true) :
    alistGet xs k = alistGet (alistFilterKey xs pred) k := by
  rw [alistGet_filter_key]
  cases hp : pred k
  · simp only [Bool.false_eq_true, ↓reduceIte]
    rw [alistGet_none_iff]
    intro p hm heq
    have := hall p hm
    rw [heq, hp] at this
    cases this
  · simp

private theorem proxyAuthKeyOfScope_ne {Id : Type}
    {s1 s2 : ScopeKey Id} (hne : s1 ≠ s2) (a1 a2 : AuthTag Id) :
    proxyAuthKeyOfScope s1 a1 ≠ proxyAuthKeyOfScope s2 a2 := by
  intro h
  cases s1; cases s2
  simp [proxyAuthKeyOfScope, proxyAuthKey] at h
  exact hne (by simp [h.1, h.2.1, h.2.2.1])

theorem noninterference_step {Id : Type} [DecidableEq Id]
    (params : CacheParams) (sB : ScopeKey Id) (s : State Id) (a : Action Id)
    (hinv : StateInv params s)
    (haway : ActionAwayFrom sB s a) :
    ScopeEq sB s (step params s a).2 := by
  cases a with
  | prepare lid scope auth cred sa authorized metaVal =>
      simp only [ActionAwayFrom] at haway
      simp only [step]
      split
      · exact scopeEq_refl sB s
      · split
        · exact scopeEq_refl sB s
        · cases hg : alistGet s.leases lid with
          | none =>
              exact commitPrepare_away hinv haway lid auth cred metaVal (by simp [hg])
          | some prev =>
              dsimp only
              split
              · next heq =>
                  subst heq
                  exact commitPrepare_away hinv haway lid auth cred metaVal (by simp [hg, haway])
              · exact scopeEq_refl sB s
  | read req upstream digestOk =>
      simp only [ActionAwayFrom] at haway
      simp only [step]
      split <;> try exact scopeEq_refl sB s
      split <;> try exact scopeEq_refl sB s
      split <;> try exact scopeEq_refl sB s
      cases upstream with
      | none => exact scopeEq_refl sB s
      | some plain =>
          dsimp only
          split
          · exact scopeEq_refl sB s
          · exact { scopeEq_refl sB s with
              chunksEq := fun k hk =>
                (alistGet_put_ne _ _ (by intro h; rw [h] at hk; exact haway hk)).symm
              chunkFlightsEq := fun k hk =>
                (alistGet_put_ne _ _ (by intro h; rw [h] at hk; exact haway hk)).symm }
  | readWindow req upstream =>
      simp only [ActionAwayFrom] at haway
      simp only [step]
      split <;> try exact scopeEq_refl sB s
      split <;> try exact scopeEq_refl sB s
      cases upstream with
      | none => exact scopeEq_refl sB s
      | some data =>
          dsimp only
          split
          · exact { scopeEq_refl sB s with
              windowsEq := fun k hk =>
                (alistGet_put_ne _ _ (by intro h; rw [h] at hk; exact haway hk)).symm }
          · exact scopeEq_refl sB s
  | refreshAuth lid cred sa =>
      simp only [ActionAwayFrom] at haway
      simp only [step]
      cases hg : alistGet s.leases lid with
      | none => exact scopeEq_refl sB s
      | some scope =>
          have hsc : scope ≠ sB := fun he => haway (by rw [hg, he])
          have hnotAuth : ∀ p ∈ s.leaseAuth, p.1 = lid → p.2.scope ≠ sB := by
            intro p hp h1 h2
            have hb := (hinv.authBound p hp).1
            rw [h1, h2] at hb
            exact haway hb
          dsimp only
          split
          · exact scopeEq_refl sB s
          · refine { scopeEq_refl sB s with
              authLeaseEq := by
                intro l
                by_cases hl : l = lid
                · subst hl
                  unfold authForLease
                  simp only [hg]
                  cases alistGet s.leaseAuth l <;> cases cred <;>
                    simp [alistGet_put_same, alistGet_del_same, hsc]
                · unfold authForLease
                  cases cred
                  · rw [alistGet_del_ne _ hl]
                  · rw [alistGet_put_ne _ _ hl]
              authScopeEq := by
                change authScopeList s.leaseAuth sB = _
                cases cred with
                | none => exact (authScopeList_del_other s.leaseAuth sB lid hnotAuth).symm
                | some c =>
                    change authScopeList s.leaseAuth sB =
                      authScopeList ((lid, ⟨scope, scope.host, c, s.nextSeq⟩) :: alistDel s.leaseAuth lid) sB
                    simp only [authScopeList, List.filterMap_cons, hsc, false_and, ↓reduceIte]
                    exact (authScopeList_del_other s.leaseAuth sB lid hnotAuth).symm }
  | release lid =>
      simp only [ActionAwayFrom] at haway
      have hnotAuth : ∀ p ∈ s.leaseAuth, p.1 = lid → p.2.scope ≠ sB := by
        intro p hp h1 h2
        have hb := (hinv.authBound p hp).1
        rw [h1, h2] at hb
        exact haway hb
      have hleases : ∀ l,
          alistGet s.leases l = some sB ↔ alistGet (alistDel s.leases lid) l = some sB := by
        intro l
        by_cases hl : l = lid
        · subst hl; simp [alistGet_del_same, haway]
        · simp [alistGet_del_ne _ hl]
      have hhas := (hasLeaseForScope_del_other hinv.leasesNoDup haway).symm
      have hauthL : ∀ l,
          authForLease s l sB =
            authForLease { s with leases := alistDel s.leases lid, leaseAuth := alistDel s.leaseAuth lid } l sB := by
        intro l
        by_cases hl : l = lid
        · subst hl
          unfold authForLease
          simp only [alistGet_del_same]
          cases hg : alistGet s.leases l <;> cases alistGet s.leaseAuth l <;> simp
          intro he _ _; exact haway (by rw [hg, he])
        · unfold authForLease
          simp [alistGet_del_ne _ hl]
      have hbase : ScopeEq sB s
          { s with leases := alistDel s.leases lid, leaseAuth := alistDel s.leaseAuth lid } :=
        { scopeEq_refl sB s with
          leasesEq := hleases
          hasLeaseEq := hhas
          authLeaseEq := hauthL
          authScopeEq := (authScopeList_del_other s.leaseAuth sB lid hnotAuth).symm }
      simp only [step]
      cases hg : alistGet s.leases lid with
      | none => exact hbase
      | some scope =>
          dsimp only
          split
          · exact hbase
          · have hsc : sB ≠ scope := fun he => haway (by rw [hg, he])
            exact { hbase with
              preparedEq := by simp [retainScopes, alistGet_filter_key, hsc]
              prepareFlightsEq := fun a => by
                simp [retainScopes, alistGet_filter_key, prepareFlightKey, hsc]
              chunksEq := fun k hk => by simp [retainScopes, alistGet_filter_key, hk, hsc]
              chunkFlightsEq := fun k hk => by simp [retainScopes, alistGet_filter_key, hk, hsc]
              windowsEq := fun k hk => by simp [retainScopes, alistGet_filter_key, hk, hsc] }
  | reconcile active =>
      simp only [ActionAwayFrom] at haway
      let leases' := dedupByKey active
      have hleases : ∀ l, alistGet s.leases l = some sB ↔ alistGet leases' l = some sB :=
        fun l => (haway l).symm
      have hhas : hasLeaseForScope s.leases sB = hasLeaseForScope leases' sB :=
        hasLeaseForScope_eq_of_iff hinv.leasesNoDup (hasNoDupKeys_dedup active) sB hleases
      have hkeep : ∀ p ∈ s.leaseAuth, p.2.scope = sB →
          decide (alistGet leases' p.1 = some p.2.scope) = true := by
        intro p hp hsc
        simp only [decide_eq_true_eq, hsc]
        exact (hleases p.1).mp (hsc ▸ (hinv.authBound p hp).1)
      have hfilt : ∀ {K V : Type} [DecidableEq K] (xs : List (K × V))
          (scOf : K → ScopeKey Id) (k : K),
          scOf k = sB →
          (∀ p ∈ xs, hasLeaseForScope s.leases (scOf p.1) = true) →
          alistGet xs k = alistGet (alistFilterKey xs (fun x => hasLeaseForScope leases' (scOf x))) k := by
        intro K V _ xs scOf k hk hall
        rw [alistGet_filter_key, hk, ← hhas]
        have := alistGet_filter_none_of_unleased (pred := fun x => hasLeaseForScope s.leases (scOf x)) (k := k) hall
        rwa [alistGet_filter_key, hk] at this
      simp only [step, retainScopes]
      refine
        { nowEq := rfl
        , preparedEq := hfilt s.prepared id sB rfl hinv.preparedLeased
        , prepareFlightsEq := fun a =>
            hfilt s.prepareFlights (fun k => k.scope) (prepareFlightKey sB a) rfl hinv.prepareFlightsLeased
        , leasesEq := hleases
        , hasLeaseEq := hhas
        , authLeaseEq := by
            intro l
            let auth' := s.leaseAuth.filter (fun p => decide (alistGet leases' p.1 = some p.2.scope))
            have hnd' : hasNoDupKeys auth' = true := hasNoDupKeys_filter _ hinv.authNoDup
            by_cases hl : alistGet s.leases l = some sB
            · have hl' : alistGet leases' l = some sB := (hleases l).mp hl
              unfold authForLease
              dsimp only
              change (match alistGet s.leases l, alistGet s.leaseAuth l with
                | some ls, some lc => if ls = sB ∧ lc.scope = sB ∧ lc.host = sB.host then some lc.cred else none
                | _, _ => none) =
                (match alistGet leases' l, alistGet auth' l with
                | some ls, some lc => if ls = sB ∧ lc.scope = sB ∧ lc.host = sB.host then some lc.cred else none
                | _, _ => none)
              rw [hl, hl']
              cases ha : alistGet s.leaseAuth l with
              | none =>
                  have ha' : alistGet auth' l = none := by
                    rw [alistGet_none_iff]
                    intro p hp
                    exact (alistGet_none_iff s.leaseAuth l).mp ha p (mem_of_filter hp)
                  simp [ha']
              | some lc =>
                  have hm := alistGet_mem ha
                  have hb := (hinv.authBound (l, lc) hm).1
                  rw [hl] at hb
                  cases hb
                  have hm' : (l, lc) ∈ auth' :=
                    List.mem_filter.mpr ⟨hm, by simp [hl']⟩
                  rw [mem_of_noDup_alistGet hnd' hm']
            · have hl' : alistGet leases' l ≠ some sB := fun h => hl ((hleases l).mpr h)
              unfold authForLease
              dsimp only
              change (match alistGet s.leases l, alistGet s.leaseAuth l with
                | some ls, some lc => if ls = sB ∧ lc.scope = sB ∧ lc.host = sB.host then some lc.cred else none
                | _, _ => none) =
                (match alistGet leases' l, alistGet auth' l with
                | some ls, some lc => if ls = sB ∧ lc.scope = sB ∧ lc.host = sB.host then some lc.cred else none
                | _, _ => none)
              have lhsNone : (match alistGet s.leases l, alistGet s.leaseAuth l with
                | some ls, some lc => if ls = sB ∧ lc.scope = sB ∧ lc.host = sB.host then some lc.cred else none
                | _, _ => none) = none := by
                cases hg : alistGet s.leases l <;> cases alistGet s.leaseAuth l <;> simp
                intro he _ _; exact hl (by rw [hg, he])
              have rhsNone : (match alistGet leases' l, alistGet auth' l with
                | some ls, some lc => if ls = sB ∧ lc.scope = sB ∧ lc.host = sB.host then some lc.cred else none
                | _, _ => none) = none := by
                cases hg : alistGet leases' l <;> cases alistGet auth' l <;> simp
                intro he _ _; exact hl' (by rw [hg, he])
              rw [lhsNone, rhsNone]
        , authScopeEq := (authScopeList_filter_keep s.leaseAuth sB _ hkeep).symm
        , chunksEq := fun k hk => hfilt s.chunkCache (fun x => x.scope) k hk hinv.chunksLeased
        , chunkFlightsEq := fun k hk => hfilt s.chunkFlights (fun x => x.scope) k hk hinv.chunkFlightsLeased
        , windowsEq := fun k hk => hfilt s.windowCache (fun x => x.scope) k hk hinv.windowsLeased
        , proxyCacheEq := fun _ _ => rfl
        , proxyAuthEq := fun _ => rfl }
  | proxyGet scope startByte endByte auth startedAt upstreamAuth upstreamData =>
      simp only [ActionAwayFrom] at haway
      have hakNe : ∀ a, proxyAuthKeyOfScope sB a ≠ proxyAuthKeyOfScope scope auth :=
        fun a => proxyAuthKeyOfScope_ne (Ne.symm haway) a auth
      have hrkNe : ∀ k : ProxyRangeKey Id, k.scope = sB → k ≠ ⟨scope, startByte, endByte⟩ := by
        intro k hk he; rw [he] at hk; exact haway hk
      simp only [step]
      split <;> try exact scopeEq_refl sB s
      split
      · split <;> try exact scopeEq_refl sB s
        split
        · exact { scopeEq_refl sB s with
            proxyAuthEq := fun a => (alistGet_put_ne _ _ (hakNe a)).symm }
        · exact { scopeEq_refl sB s with
            proxyAuthEq := fun a => (alistGet_del_ne _ (hakNe a)).symm }
      · split
        · exact { scopeEq_refl sB s with
            proxyAuthEq := fun a => (alistGet_del_ne _ (hakNe a)).symm }
        · cases upstreamData with
          | none => exact scopeEq_refl sB s
          | some data =>
              dsimp only
              split
              · exact { scopeEq_refl sB s with
                  proxyCacheEq := fun k hk => (alistGet_put_ne _ _ (hrkNe k hk)).symm
                  proxyAuthEq := fun a => (alistGet_put_ne _ _ (hakNe a)).symm }
              · exact scopeEq_refl sB s
  | tick _ => exact False.elim haway

theorem noninterference_trace {Id : Type} [DecidableEq Id]
    (params : CacheParams) (sB : ScopeKey Id) (s : State Id)
    (trace : List (Action Id))
    (hinv : StateInv params s)
    (htrace : TraceAwayFrom params sB s trace) :
    ScopeEq sB s (runTrace params s trace) := by
  induction htrace with
  | nil st => exact scopeEq_refl sB st
  | cons st a rest ha _ ih =>
      exact scopeEq_trans
        (noninterference_step params sB st a hinv ha)
        (ih (step_preserves_inv params st a hinv))

theorem scopeEq_read_and_hit {Id : Type} [DecidableEq Id]
    (params : CacheParams) (sB : ScopeKey Id) (s1 s2 : State Id)
    (req : ChunkReq Id) (upstream : Option (List Nat)) (digestOk : Bool)
    (heq : ScopeEq sB s1 s2) (hsc : req.scope = sB) :
    (step params s1 (.read req upstream digestOk)).1 =
      (step params s2 (.read req upstream digestOk)).1
      ∧ chunkCacheHit s1 req = chunkCacheHit s2 req := by
  have hcc := heq.chunksEq (scopedChunkKey req.scope req.algo req.chunkId) hsc
  have hcf := heq.chunkFlightsEq (chunkFlightKey req) hsc
  have hhl : hasLeaseForScope s1.leases req.scope = hasLeaseForScope s2.leases req.scope := by
    rw [hsc]; exact heq.hasLeaseEq
  constructor
  · simp only [step, coalesceChunkFlight, hhl, hcc, hcf]
    split <;> try rfl
    split <;> try rfl
    split <;> try rfl
    cases upstream with
    | none => rfl
    | some _ => dsimp only; split <;> rfl
  · simp only [chunkCacheHit, coalesceChunkFlight, hcc, hcf]

theorem noninterference_read_after_trace {Id : Type} [DecidableEq Id]
    (params : CacheParams) (sB : ScopeKey Id) (s : State Id)
    (trace : List (Action Id)) (req : ChunkReq Id)
    (upstream : Option (List Nat)) (digestOk : Bool)
    (hinv : StateInv params s)
    (htrace : TraceAwayFrom params sB s trace)
    (hsc : req.scope = sB) :
    let s' := runTrace params s trace
    (step params s' (.read req upstream digestOk)).1 =
      (step params s (.read req upstream digestOk)).1
      ∧ chunkCacheHit s' req = chunkCacheHit s req
      ∧ authForScope s' sB = authForScope s sB := by
  have heq := noninterference_trace params sB s trace hinv htrace
  obtain ⟨hr, hh⟩ := scopeEq_read_and_hit params sB s _ req upstream digestOk heq hsc
  exact ⟨hr.symm, hh.symm, heq.authScopeEq.symm⟩

private theorem alistGet_eq_of_only_sB {Id : Type} [DecidableEq Id]
    {sB : ScopeKey Id} {l1 l2 : List (Id × ScopeKey Id)} {lid : Id}
    (hiff : alistGet l1 lid = some sB ↔ alistGet l2 lid = some sB)
    (h1 : ∀ sc, alistGet l1 lid = some sc → sc = sB)
    (h2 : ∀ sc, alistGet l2 lid = some sc → sc = sB) :
    alistGet l1 lid = alistGet l2 lid := by
  cases hg1 : alistGet l1 lid with
  | none =>
      cases hg2 : alistGet l2 lid with
      | none => rfl
      | some sc =>
          have := h2 sc hg2; subst this
          have := hiff.mpr hg2; rw [hg1] at this; cases this
  | some sc =>
      have := h1 sc hg1; subst this
      exact (hiff.mp hg1).symm

private theorem commitPrepare_cong {Id : Type} [DecidableEq Id]
    {params : CacheParams} {sB : ScopeKey Id} {s1 s2 : State Id}
    (hinv1 : StateInv params s1) (hinv2 : StateInv params s2)
    (heq : ScopeEq sB s1 s2)
    (lid : Id) (auth : AuthTag Id) (cred : Option Id) (metaVal : Id) :
    (commitPrepare s1 lid sB auth cred metaVal).1 =
      (commitPrepare s2 lid sB auth cred metaVal).1
      ∧ ScopeEq sB (commitPrepare s1 lid sB auth cred metaVal).2
          (commitPrepare s2 lid sB auth cred metaVal).2 := by
  have hleases : ∀ l,
      alistGet (alistPut s1.leases lid sB) l = some sB ↔
        alistGet (alistPut s2.leases lid sB) l = some sB := by
    intro l
    by_cases hl : l = lid
    · subst hl; simp [alistGet_put_same]
    · simp [alistGet_put_ne _ _ hl, heq.leasesEq l]
  unfold commitPrepare
  dsimp only
  rw [heq.preparedEq]
  refine ⟨rfl,
    { nowEq := heq.nowEq
    , preparedEq := by simp [alistGet_put_same]
    , prepareFlightsEq := fun a => by
        by_cases ha : a = auth
        · subst ha; simp [alistGet_put_same]
        · have hne : prepareFlightKey sB a ≠ prepareFlightKey sB auth := by
            simp [prepareFlightKey, ha]
          simp [alistGet_put_ne _ _ hne, heq.prepareFlightsEq a]
    , leasesEq := hleases
    , hasLeaseEq := hasLeaseForScope_eq_of_iff
        (hasNoDupKeys_put lid sB hinv1.leasesNoDup)
        (hasNoDupKeys_put lid sB hinv2.leasesNoDup) sB hleases
    , authLeaseEq := fun l => by
        by_cases hl : l = lid
        · subst hl
          cases cred <;> simp [authForLease, alistGet_put_same, alistGet_del_same]
        · unfold authForLease
          cases cred <;> simp only [alistGet_put_ne _ _ hl, alistGet_del_ne _ hl] <;>
            exact heq.authLeaseEq l
    , authScopeEq := by
        have hdel : authScopeList (alistDel s1.leaseAuth lid) sB =
            authScopeList (alistDel s2.leaseAuth lid) sB := by
          rw [authScopeList_del_eq_filter, authScopeList_del_eq_filter]
          exact congrArg (fun xs => xs.filter (fun q => decide (q.1 ≠ lid))) heq.authScopeEq
        cases cred with
        | none => exact hdel
        | some c =>
            change authScopeList ((lid, ⟨sB, sB.host, c, s1.nextSeq⟩) :: alistDel s1.leaseAuth lid) sB =
              authScopeList ((lid, ⟨sB, sB.host, c, s2.nextSeq⟩) :: alistDel s2.leaseAuth lid) sB
            simp only [authScopeList, List.filterMap_cons, and_self, ↓reduceIte]
            exact congrArg (List.cons (lid, c)) hdel
    , chunksEq := heq.chunksEq
    , chunkFlightsEq := heq.chunkFlightsEq
    , windowsEq := heq.windowsEq
    , proxyCacheEq := heq.proxyCacheEq
    , proxyAuthEq := heq.proxyAuthEq }⟩

theorem scopeEq_step_consistent {Id : Type} [DecidableEq Id]
    (params : CacheParams) (sB : ScopeKey Id) (s1 s2 : State Id) (a : Action Id)
    (hinv1 : StateInv params s1) (hinv2 : StateInv params s2)
    (heq : ScopeEq sB s1 s2)
    (hin : ActionInScope sB s1 s2 a) :
    (step params s1 a).1 = (step params s2 a).1
      ∧ ScopeEq sB (step params s1 a).2 (step params s2 a).2 := by
  cases a with
  | prepare lid scope auth cred sa authorized metaVal =>
      rcases hin with ⟨rfl, h1, h2⟩
      have hgl := alistGet_eq_of_only_sB (heq.leasesEq lid) h1 h2
      simp only [step, hgl]
      split <;> try exact ⟨rfl, heq⟩
      split <;> try exact ⟨rfl, heq⟩
      split
      · split
        · exact commitPrepare_cong hinv1 hinv2 heq lid auth cred metaVal
        · exact ⟨rfl, heq⟩
      · exact commitPrepare_cong hinv1 hinv2 heq lid auth cred metaVal
  | read req upstream digestOk =>
      simp only [ActionInScope] at hin
      have hcc := heq.chunksEq (scopedChunkKey req.scope req.algo req.chunkId) hin
      have hcf := heq.chunkFlightsEq (chunkFlightKey req) hin
      have hhl : hasLeaseForScope s1.leases req.scope = hasLeaseForScope s2.leases req.scope := by
        rw [hin]; exact heq.hasLeaseEq
      simp only [step, coalesceChunkFlight, hhl, hcc, hcf]
      split <;> try exact ⟨rfl, heq⟩
      split <;> try exact ⟨rfl, heq⟩
      split <;> try exact ⟨rfl, heq⟩
      cases upstream with
      | none => exact ⟨rfl, heq⟩
      | some plain =>
          dsimp only
          split
          · exact ⟨rfl, heq⟩
          · refine ⟨rfl, { heq with
              chunksEq := fun k hk => by
                by_cases hke : k = scopedChunkKey req.scope req.algo req.chunkId
                · subst hke; simp [alistGet_put_same]
                · simp [alistGet_put_ne _ _ hke, heq.chunksEq k hk]
              chunkFlightsEq := fun k hk => by
                by_cases hke : k = chunkFlightKey req
                · subst hke; simp [alistGet_put_same]
                · simp [alistGet_put_ne _ _ hke, heq.chunkFlightsEq k hk] }⟩
  | readWindow req upstream =>
      simp only [ActionInScope] at hin
      have hw := heq.windowsEq (windowKey req) hin
      have hhl : hasLeaseForScope s1.leases req.scope = hasLeaseForScope s2.leases req.scope := by
        rw [hin]; exact heq.hasLeaseEq
      simp only [step, hhl, hw]
      split <;> try exact ⟨rfl, heq⟩
      split <;> try exact ⟨rfl, heq⟩
      cases upstream with
      | none => exact ⟨rfl, heq⟩
      | some data =>
          dsimp only
          split
          · refine ⟨rfl, { heq with
              windowsEq := fun k hk => by
                by_cases hke : k = windowKey req
                · subst hke; simp [alistGet_put_same]
                · simp [alistGet_put_ne _ _ hke, heq.windowsEq k hk] }⟩
          · exact ⟨rfl, heq⟩
  | refreshAuth lid cred sa =>
      rcases hin with ⟨h1, h2⟩
      have hgl := alistGet_eq_of_only_sB (heq.leasesEq lid) h1 h2
      simp only [step]
      cases hg2 : alistGet s2.leases lid with
      | none =>
          rw [hg2] at hgl
          simp [hgl, heq]
      | some sc =>
          have hsc := h2 sc hg2; subst hsc
          rw [hg2] at hgl
          simp only [hgl]
          split <;> try exact ⟨rfl, heq⟩
          refine ⟨rfl, { heq with
            authLeaseEq := fun l => by
              by_cases hl : l = lid
              · subst hl
                cases cred <;> simp [authForLease, hgl, hg2, alistGet_put_same, alistGet_del_same]
              · unfold authForLease
                cases cred <;> simp only [alistGet_put_ne _ _ hl, alistGet_del_ne _ hl] <;>
                  exact heq.authLeaseEq l
            authScopeEq := by
              have hdel : authScopeList (alistDel s1.leaseAuth lid) sc =
                  authScopeList (alistDel s2.leaseAuth lid) sc := by
                rw [authScopeList_del_eq_filter, authScopeList_del_eq_filter]
                exact congrArg (fun xs => xs.filter (fun q => decide (q.1 ≠ lid))) heq.authScopeEq
              cases cred with
              | none => exact hdel
              | some c =>
                  change authScopeList ((lid, ⟨sc, sc.host, c, s1.nextSeq⟩) :: alistDel s1.leaseAuth lid) sc =
                    authScopeList ((lid, ⟨sc, sc.host, c, s2.nextSeq⟩) :: alistDel s2.leaseAuth lid) sc
                  simp only [authScopeList, List.filterMap_cons, and_self, ↓reduceIte]
                  exact congrArg (List.cons (lid, c)) hdel }⟩
  | release lid =>
      rcases hin with ⟨h1, h2⟩
      have hgl := alistGet_eq_of_only_sB (heq.leasesEq lid) h1 h2
      have hleases : ∀ l,
          alistGet (alistDel s1.leases lid) l = some sB ↔
            alistGet (alistDel s2.leases lid) l = some sB := by
        intro l
        by_cases hl : l = lid
        · subst hl; simp [alistGet_del_same]
        · simp [alistGet_del_ne _ hl, heq.leasesEq l]
      have hhas := hasLeaseForScope_eq_of_iff
        (hasNoDupKeys_del lid hinv1.leasesNoDup)
        (hasNoDupKeys_del lid hinv2.leasesNoDup) sB hleases
      have hbase : ScopeEq sB
          { s1 with leases := alistDel s1.leases lid, leaseAuth := alistDel s1.leaseAuth lid }
          { s2 with leases := alistDel s2.leases lid, leaseAuth := alistDel s2.leaseAuth lid } :=
        { heq with
          leasesEq := hleases
          hasLeaseEq := hhas
          authLeaseEq := fun l => by
            by_cases hl : l = lid
            · subst hl; simp [authForLease, alistGet_del_same]
            · unfold authForLease
              simp only [alistGet_del_ne _ hl]
              exact heq.authLeaseEq l
          authScopeEq := by
            change authScopeList (alistDel s1.leaseAuth lid) sB =
              authScopeList (alistDel s2.leaseAuth lid) sB
            rw [authScopeList_del_eq_filter, authScopeList_del_eq_filter]
            exact congrArg (fun xs => xs.filter (fun q => decide (q.1 ≠ lid))) heq.authScopeEq }
      simp only [step]
      cases hg2 : alistGet s2.leases lid with
      | none =>
          rw [hg2] at hgl
          simp only [hgl]
          exact ⟨trivial, hbase⟩
      | some sc =>
          have hsc := h2 sc hg2; subst hsc
          rw [hg2] at hgl
          simp only [hgl, hhas]
          split
          · exact ⟨rfl, hbase⟩
          · exact ⟨rfl, { hbase with
              preparedEq := by simp [retainScopes, alistGet_filter_key]
              prepareFlightsEq := fun _ => by simp [retainScopes, alistGet_filter_key, prepareFlightKey]
              chunksEq := fun k hk => by simp [retainScopes, alistGet_filter_key, hk]
              chunkFlightsEq := fun k hk => by simp [retainScopes, alistGet_filter_key, hk]
              windowsEq := fun k hk => by simp [retainScopes, alistGet_filter_key, hk] }⟩
  | reconcile active =>
      let leases' := dedupByKey active
      have hauthRec : ∀ (st : State Id), StateInv params st → ∀ l,
          authForLease (step params st (.reconcile active)).2 l sB =
            if alistGet leases' l = some sB then authForLease st l sB else none := by
        intro st hinv l
        let auth' := st.leaseAuth.filter (fun p => decide (alistGet leases' p.1 = some p.2.scope))
        have hnd' : hasNoDupKeys auth' = true := hasNoDupKeys_filter _ hinv.authNoDup
        simp only [step, retainScopes, authForLease]
        change (match alistGet leases' l, alistGet auth' l with
          | some ls, some lc => if ls = sB ∧ lc.scope = sB ∧ lc.host = sB.host then some lc.cred else none
          | _, _ => none) = _
        by_cases hl' : alistGet leases' l = some sB
        · simp only [hl', ↓reduceIte]
          cases ha : alistGet st.leaseAuth l with
          | none =>
              have ha' : alistGet auth' l = none := by
                rw [alistGet_none_iff]
                intro p hp
                exact (alistGet_none_iff st.leaseAuth l).mp ha p (mem_of_filter hp)
              simp only [ha']
              cases alistGet st.leases l <;> rfl
          | some lc =>
              have hm := alistGet_mem ha
              have hb := hinv.authBound (l, lc) hm
              by_cases hsc : lc.scope = sB
              · have hm' : (l, lc) ∈ auth' := List.mem_filter.mpr ⟨hm, by simp [hsc, hl']⟩
                rw [mem_of_noDup_alistGet hnd' hm', hb.1]
                simp [hsc]
              · have ha' : alistGet auth' l = none := by
                  rw [alistGet_none_iff]
                  intro p hp heq1
                  rcases p with ⟨lp, lcp⟩
                  dsimp only at heq1; subst heq1
                  simp only [auth', List.mem_filter, decide_eq_true_eq] at hp
                  have hsame := mem_of_noDup_alistGet hinv.authNoDup hp.1
                  rw [ha] at hsame; cases hsame
                  rw [hl'] at hp; cases hp.2; exact hsc rfl
                rw [ha', hb.1]
                simp [hsc]
        · simp only [hl', ↓reduceIte]
          cases hg : alistGet leases' l <;> cases alistGet auth' l <;> simp
          intro he _ _; exact hl' (by rw [hg, he])
      refine ⟨rfl,
        { nowEq := heq.nowEq
        , preparedEq := by simp [step, retainScopes, alistGet_filter_key, heq.preparedEq]
        , prepareFlightsEq := fun a => by
            simp only [step, retainScopes, alistGet_filter_key, heq.prepareFlightsEq a]
        , leasesEq := fun _ => Iff.rfl
        , hasLeaseEq := rfl
        , authLeaseEq := fun l => by
            rw [hauthRec s1 hinv1 l, hauthRec s2 hinv2 l, heq.authLeaseEq l]
        , authScopeEq := by
            change authScopeList (s1.leaseAuth.filter _) sB =
              authScopeList (s2.leaseAuth.filter _) sB
            rw [authScopeList_reconcile_eq_filter, authScopeList_reconcile_eq_filter]
            exact congrArg (fun xs => xs.filter (fun q => decide (alistGet leases' q.1 = some sB))) heq.authScopeEq
        , chunksEq := fun k hk => by
            simp [step, retainScopes, alistGet_filter_key, hk, heq.chunksEq k hk]
        , chunkFlightsEq := fun k hk => by
            simp [step, retainScopes, alistGet_filter_key, hk, heq.chunkFlightsEq k hk]
        , windowsEq := fun k hk => by
            simp [step, retainScopes, alistGet_filter_key, hk, heq.windowsEq k hk]
        , proxyCacheEq := heq.proxyCacheEq
        , proxyAuthEq := heq.proxyAuthEq }⟩
  | proxyGet scope startByte endByte auth startedAt upstreamAuth upstreamData =>
      simp only [ActionInScope] at hin
      subst hin
      have hpc := heq.proxyCacheEq ⟨scope, startByte, endByte⟩ rfl
      have hpa := heq.proxyAuthEq auth
      have hfresh : proxyAuthFresh params s1 (proxyAuthKeyOfScope scope auth) =
          proxyAuthFresh params s2 (proxyAuthKeyOfScope scope auth) := by
        simp [proxyAuthFresh, hpa, heq.nowEq]
      have hputPA : ∀ v a,
          alistGet (alistPut s1.proxyAuthCache (proxyAuthKeyOfScope scope auth) v) (proxyAuthKeyOfScope scope a) =
            alistGet (alistPut s2.proxyAuthCache (proxyAuthKeyOfScope scope auth) v) (proxyAuthKeyOfScope scope a) := by
        intro v a
        by_cases ha : a = auth
        · subst ha; simp [alistGet_put_same]
        · have hne : proxyAuthKeyOfScope scope a ≠ proxyAuthKeyOfScope scope auth := by
            simp [proxyAuthKeyOfScope, proxyAuthKey, ha]
          simp [alistGet_put_ne _ _ hne, heq.proxyAuthEq a]
      have hdelPA : ∀ a,
          alistGet (alistDel s1.proxyAuthCache (proxyAuthKeyOfScope scope auth)) (proxyAuthKeyOfScope scope a) =
            alistGet (alistDel s2.proxyAuthCache (proxyAuthKeyOfScope scope auth)) (proxyAuthKeyOfScope scope a) := by
        intro a
        by_cases ha : a = auth
        · subst ha; simp [alistGet_del_same]
        · have hne : proxyAuthKeyOfScope scope a ≠ proxyAuthKeyOfScope scope auth := by
            simp [proxyAuthKeyOfScope, proxyAuthKey, ha]
          simp [alistGet_del_ne _ hne, heq.proxyAuthEq a]
      simp only [step, hpc, hfresh, heq.nowEq]
      split <;> try exact ⟨rfl, heq⟩
      split
      · split <;> try exact ⟨rfl, heq⟩
        split
        · exact ⟨rfl, { heq with nowEq := rfl, proxyAuthEq := hputPA _ }⟩
        · exact ⟨rfl, { heq with nowEq := rfl, proxyAuthEq := hdelPA }⟩
      · split
        · exact ⟨rfl, { heq with nowEq := rfl, proxyAuthEq := hdelPA }⟩
        · cases upstreamData with
          | none => exact ⟨rfl, heq⟩
          | some data =>
              dsimp only
              split
              · refine ⟨rfl, { heq with
                  nowEq := rfl
                  proxyCacheEq := fun k hk => by
                    by_cases hke : k = ⟨scope, startByte, endByte⟩
                    · subst hke; simp [alistGet_put_same]
                    · simp [alistGet_put_ne _ _ hke, heq.proxyCacheEq k hk]
                  proxyAuthEq := hputPA _ }⟩
              · exact ⟨rfl, heq⟩
  | tick dt =>
      exact ⟨rfl, { heq with nowEq := by simp [step, heq.nowEq] }⟩

/-! ## Outbound redirect and header-forwarding proofs -/

theorem evalRedirect_allow_iff {Id : Type} [DecidableEq Id]
    (pol : RedirectPolicy Id) (src dst : Origin Id) (dstIP : IPClass)
    (hopCount : Nat) :
    evalRedirect pol src dst dstIP hopCount = .allow ↔
      hopCount < pol.maxHops
        ∧ ¬ (src.scheme = .https ∧ dst.scheme = .http)
        ∧ (dst.scheme = .https ∨ pol.allowHTTP = true)
        ∧ 1 ≤ dst.port ∧ dst.port ≤ 65535
        ∧ dstIP = .publicIP
        ∧ dst.host ∈ pol.allowedHosts := by
  unfold evalRedirect isDowngrade
  split
  · next h => simp [Nat.not_lt_of_ge h]
  · next h1 =>
      have h1' : hopCount < pol.maxHops := Nat.lt_of_not_ge h1
      split
      · next h => simp only [decide_eq_true_eq] at h; simp [h]
      · next h2 =>
          have h2' : ¬ (src.scheme = .https ∧ dst.scheme = .http) := by simpa using h2
          split
          · next h => simp [h.1, h.2]
          · next h3 =>
              have h3' : dst.scheme = .https ∨ pol.allowHTTP = true := by
                cases hs : dst.scheme <;> cases ha : pol.allowHTTP <;> simp_all
              split
              · next h =>
                  simp only [reduceCtorEq, false_iff, not_and]
                  intro _ _ _ hp1 hp2 _ _; exact h ⟨hp1, hp2⟩
              · next h4 =>
                  have h4' : 1 ≤ dst.port ∧ dst.port ≤ 65535 := by
                    by_cases hp : 1 ≤ dst.port ∧ dst.port ≤ 65535
                    · exact hp
                    · exact absurd hp h4
                  split
                  · next h =>
                      cases dstIP <;> simp [IPClass.isPublic] at h ⊢
                  · next h5 =>
                      have h5' : dstIP = .publicIP := by
                        cases dstIP <;> simp [IPClass.isPublic] at h5 ⊢
                      split
                      · next h =>
                          have : dst.host ∉ pol.allowedHosts := by simpa using h
                          simp [this]
                      · next h6 =>
                          have h6' : dst.host ∈ pol.allowedHosts := by simpa using h6
                          simp [h1', h2', h3', h4'.1, h4'.2, h5', h6']

theorem evalRedirect_rejects_disallowed {Id : Type} [DecidableEq Id]
    (pol : RedirectPolicy Id) (src dst : Origin Id) (dstIP : IPClass)
    (hopCount : Nat)
    (hbad :
      (src.scheme = .https ∧ dst.scheme = .http)
        ∨ (dst.scheme = .http ∧ pol.allowHTTP = false)
        ∨ dstIP = .loopback
        ∨ dstIP = .linkLocal
        ∨ dstIP = .privateIP
        ∨ dstIP = .unspecified
        ∨ dstIP = .multicast
        ∨ dst.host ∉ pol.allowedHosts) :
    evalRedirect pol src dst dstIP hopCount ≠ .allow := by
  intro hall
  rw [evalRedirect_allow_iff] at hall
  rcases hall with ⟨_, hnd, hhttp, _, _, hip, hmem⟩
  rcases hbad with h | h | h | h | h | h | h | h <;> simp_all

theorem classifyIPv4_reserved_not_public (a b c d : Nat)
    (hres :
      a = 0 ∨ a = 127 ∨ (a = 169 ∧ b = 254) ∨ a = 10
        ∨ (a = 172 ∧ 16 ≤ b ∧ b ≤ 31) ∨ (a = 192 ∧ b = 168)
        ∨ (a = 100 ∧ 64 ≤ b ∧ b ≤ 127) ∨ 224 ≤ a
        ∨ 255 < b ∨ 255 < c ∨ 255 < d) :
    (classifyIPv4 a b c d).isPublic = false := by
  unfold classifyIPv4
  repeat (split; · rfl)
  omega

theorem canForwardSensitive_iff {Id : Type} [DecidableEq Id]
    (src dst : Origin Id) (serverAddr : Option Id) :
    canForwardSensitive src dst serverAddr = true ↔
      src.scheme = .https
        ∧ dst.scheme = .https
        ∧ src.host = dst.host
        ∧ src.port = dst.port
        ∧ (∀ sa, serverAddr = some sa → sa = dst.host) := by
  unfold canForwardSensitive isSameOrigin serverAddrMatches
  cases serverAddr <;> simp only [Bool.and_eq_true, decide_eq_true_eq] <;>
    constructor <;> intro h <;> simp_all

theorem forwardHeaders_strips_sensitive {Id : Type} [DecidableEq Id]
    (src dst : Origin Id) (serverAddr : Option Id)
    (hdrs : List (Header Id))
    (hbad :
      (src.scheme = .https ∧ dst.scheme = .http)
        ∨ dst.scheme = .http
        ∨ src.host ≠ dst.host
        ∨ src.port ≠ dst.port
        ∨ (∃ sa, serverAddr = some sa ∧ sa ≠ dst.host)) :
    ∀ h ∈ forwardHeaders src dst serverAddr hdrs, h.kind.isSensitive = false := by
  have hno : canForwardSensitive src dst serverAddr = false := by
    apply Bool.eq_false_iff.mpr
    intro hok
    rw [canForwardSensitive_iff] at hok
    rcases hok with ⟨hs, hd, hh, hp, hsa⟩
    rcases hbad with ⟨_, h⟩ | h | h | h | ⟨sa, h1, h2⟩
    · rw [hd] at h; cases h
    · rw [hd] at h; cases h
    · exact h hh
    · exact h hp
    · exact h2 (hsa sa h1)
  intro h hm
  simp only [forwardHeaders, hno, Bool.false_eq_true, ↓reduceIte,
    List.mem_filter, Bool.not_eq_true'] at hm
  exact hm.2

theorem forwardHeaders_strips_on_subdomain
    (src dst : Origin (List Char)) (lbl : List Char)
    (serverAddr : Option (List Char)) (hdrs : List (Header (List Char)))
    (hsub : dst.host = lbl ++ '.' :: src.host) :
    ∀ h ∈ forwardHeaders src dst serverAddr hdrs, h.kind.isSensitive = false := by
  apply forwardHeaders_strips_sensitive
  right; right; left
  intro heq
  have hlen := congrArg List.length (heq.trans hsub)
  simp at hlen
  omega

theorem forwardHeaders_preserves_nonsensitive {Id : Type} [DecidableEq Id]
    (src dst : Origin Id) (serverAddr : Option Id)
    (hdrs : List (Header Id)) (h : Header Id)
    (hns : h.kind.isSensitive = false) :
    h ∈ forwardHeaders src dst serverAddr hdrs ↔ h ∈ hdrs := by
  unfold forwardHeaders
  split
  · exact Iff.rfl
  · simp [List.mem_filter, hns]

theorem forwardHeaders_keeps_all_same_origin_https {Id : Type} [DecidableEq Id]
    (src dst : Origin Id) (serverAddr : Option Id)
    (hdrs : List (Header Id))
    (hok : canForwardSensitive src dst serverAddr = true) :
    forwardHeaders src dst serverAddr hdrs = hdrs := by
  simp [forwardHeaders, hok]

/-! ## OCI grammar, host/port, `isGoogleRegistry`, and byte-range proofs -/

private theorem splitChar_ne_nil (sep : Char) (cs : List Char) :
    splitChar sep cs ≠ [] := by
  cases cs with
  | nil => simp [splitChar]
  | cons c rest =>
      simp only [splitChar]
      split
      · simp
      · cases splitChar sep rest <;> simp

private theorem mem_of_splitChar (sep : Char) {cs : List Char} {c : Char}
    (hm : c ∈ cs) :
    c = sep ∨ ∃ seg ∈ splitChar sep cs, c ∈ seg := by
  induction cs with
  | nil => cases hm
  | cons x rest ih =>
      cases hm with
      | head =>
          by_cases hx : c = sep
          · exact Or.inl hx
          · right
            simp only [splitChar, hx, ↓reduceIte]
            cases splitChar sep rest with
            | nil => exact ⟨[c], List.Mem.head _, List.Mem.head _⟩
            | cons seg tail => exact ⟨c :: seg, List.Mem.head _, List.Mem.head _⟩
      | tail _ ht =>
          rcases ih ht with rfl | ⟨seg, hseg, hc⟩
          · exact Or.inl rfl
          · right
            simp only [splitChar]
            by_cases hx : x = sep
            · simp only [hx, ↓reduceIte]
              exact ⟨seg, List.Mem.tail _ hseg, hc⟩
            · simp only [hx, ↓reduceIte]
              cases hs : splitChar sep rest with
              | nil => rw [hs] at hseg; cases hseg
              | cons s0 tail =>
                  rw [hs] at hseg
                  cases hseg with
                  | head => exact ⟨x :: seg, List.Mem.head _, List.Mem.tail _ hc⟩
                  | tail _ htl => exact ⟨seg, List.Mem.tail _ htl, hc⟩

private theorem splitChar_map_eq (sep : Char) (f : Char → Char)
    (hf : ∀ c, f c = sep ↔ c = sep) (cs : List Char) :
    splitChar sep (cs.map f) = (splitChar sep cs).map (List.map f) := by
  induction cs with
  | nil => rfl
  | cons c rest ih =>
      simp only [List.map_cons, splitChar, ih]
      by_cases hc : c = sep
      · have hfc := (hf c).mpr hc
        subst hc
        simp [hfc]
      · have hfc : f c ≠ sep := fun h => hc ((hf c).mp h)
        simp only [hc, hfc, ↓reduceIte]
        cases splitChar sep rest <;> simp

private theorem splitChar_append_sep (sep : Char) (cs : List Char) :
    splitChar sep (cs ++ [sep]) = splitChar sep cs ++ [[]] := by
  induction cs with
  | nil => simp [splitChar]
  | cons c rest ih =>
      simp only [List.cons_append, splitChar, ih]
      by_cases hc : c = sep
      · simp [hc]
      · simp only [hc, ↓reduceIte]
        cases hs : splitChar sep rest with
        | nil => exact absurd hs (splitChar_ne_nil sep rest)
        | cons s0 tail => simp

private theorem char_not_ws_of_range {c : Char} (h : 33 ≤ c.toNat ∧ c.toNat ≤ 126) :
    isSpaceChar c = false ∧ isControlChar c = false := by
  constructor
  · simp only [isSpaceChar, Char.isWhitespace, Bool.or_eq_false_iff,
      decide_eq_false_iff_not]
    refine ⟨?_, by omega⟩
    have hne : ∀ d : Char, d.toNat ≤ 32 → c ≠ d := fun d hd he => by
      subst he; omega
    simp [hne ' ' (by decide), hne '\t' (by decide), hne '\r' (by decide), hne '\n' (by decide)]
  · simp only [isControlChar, decide_eq_false_iff_not]
    omega

private theorem runRepoSeg_chars (st : RepoSegState) (cs : List Char)
    (h : runRepoSeg st cs = true) :
    ∀ c ∈ cs, isLowerAlnum c = true ∨ c = '.' ∨ c = '_' ∨ c = '-' := by
  induction cs generalizing st with
  | nil => intro _ hm; cases hm
  | cons x rest ih =>
      intro c hm
      have stepOk : (isLowerAlnum x = true ∨ x = '.' ∨ x = '_' ∨ x = '-')
          ∧ ∃ st', runRepoSeg st' rest = true := by
        cases st <;> simp only [runRepoSeg] at h <;>
          repeat (first
            | (split at h; · next hx => exact ⟨by simp [hx], _, h⟩)
            | (cases h))
      cases hm with
      | head => exact stepOk.1
      | tail _ ht =>
          rcases stepOk.2 with ⟨st', hst'⟩
          exact ih st' hst' c ht

private theorem runRepoSeg_no_dotdot (st : RepoSegState) (cs : List Char)
    (h : runRepoSeg st cs = true) : hasDotDot cs = false := by
  induction cs generalizing st with
  | nil => rfl
  | cons x rest ih =>
      cases rest with
      | nil => rfl
      | cons y tail =>
          have hdotNotAlnum : isLowerAlnum '.' = false := by decide
          simp only [hasDotDot, Bool.or_eq_false_iff, decide_eq_false_iff_not]
          cases st <;> (rw [runRepoSeg] at h)
          · split at h
            · next hx =>
                refine ⟨fun ⟨he, _⟩ => by subst he; simp [hdotNotAlnum] at hx, ih _ h⟩
            · cases h
          · split at h
            · next hx =>
                refine ⟨fun ⟨he, _⟩ => by subst he; simp [hdotNotAlnum] at hx, ih _ h⟩
            · split at h
              · refine ⟨?_, ih _ h⟩
                rintro ⟨_, rfl⟩
                simp [runRepoSeg, hdotNotAlnum] at h
              · split at h
                · next hx => exact ⟨fun ⟨he, _⟩ => (by subst hx; cases he), ih _ h⟩
                · split at h
                  · next hx => exact ⟨fun ⟨he, _⟩ => (by subst hx; cases he), ih _ h⟩
                  · cases h
          · split at h
            · next hx =>
                refine ⟨fun ⟨he, _⟩ => by subst he; simp [hdotNotAlnum] at hx, ih _ h⟩
            · cases h
          · split at h
            · next hx =>
                refine ⟨fun ⟨he, _⟩ => by subst he; simp [hdotNotAlnum] at hx, ih _ h⟩
            · split at h
              · next hx => exact ⟨fun ⟨he, _⟩ => (by subst hx; cases he), ih _ h⟩
              · cases h
          · split at h
            · next hx =>
                refine ⟨fun ⟨he, _⟩ => by subst he; simp [hdotNotAlnum] at hx, ih _ h⟩
            · cases h
          · split at h
            · next hx =>
                refine ⟨fun ⟨he, _⟩ => by subst he; simp [hdotNotAlnum] at hx, ih _ h⟩
            · split at h
              · next hx => exact ⟨fun ⟨he, _⟩ => (by subst hx; cases he), ih _ h⟩
              · cases h

private theorem hasDotDot_of_split_slash (cs : List Char)
    (h : ∀ seg ∈ splitChar '/' cs, hasDotDot seg = false) :
    hasDotDot cs = false := by
  induction cs with
  | nil => rfl
  | cons x rest ih =>
      cases rest with
      | nil => rfl
      | cons y tail =>
          have htail : ∀ seg ∈ splitChar '/' (y :: tail), hasDotDot seg = false := by
            intro seg hseg
            by_cases hx : x = '/'
            · apply h seg
              rw [splitChar]
              simp only [hx, ↓reduceIte]
              exact List.Mem.tail _ hseg
            · cases hs : splitChar '/' (y :: tail) with
              | nil => rw [hs] at hseg; cases hseg
              | cons s0 rs =>
                  have h' : ∀ s ∈ (x :: s0) :: rs, hasDotDot s = false := by
                    intro s hsm
                    apply h s
                    rw [splitChar]
                    simp only [hx, ↓reduceIte, hs]
                    exact hsm
                  rw [hs] at hseg
                  cases hseg with
                  | head =>
                      have h0 := h' (x :: seg) (List.Mem.head _)
                      cases seg with
                      | nil => rfl
                      | cons z zs =>
                          simp only [hasDotDot, Bool.or_eq_false_iff] at h0
                          exact h0.2
                  | tail _ ht => exact h' seg (List.Mem.tail _ ht)
          simp only [hasDotDot, Bool.or_eq_false_iff, decide_eq_false_iff_not]
          refine ⟨?_, ih htail⟩
          rintro ⟨rfl, rfl⟩
          have hne : ('.' : Char) ≠ '/' := by decide
          simp only [splitChar, hne, ↓reduceIte] at h
          cases hs : splitChar '/' tail with
          | nil =>
              rw [hs] at h
              have h0 := h ['.', '.'] (List.Mem.head _)
              simp [hasDotDot] at h0
          | cons s0 rs =>
              rw [hs] at h
              have h0 := h ('.' :: '.' :: s0) (List.Mem.head _)
              simp [hasDotDot] at h0

theorem isValidOCIRepoPathChars_iff (cs : List Char) :
    isValidOCIRepoPathChars cs = true ↔
      1 ≤ cs.length ∧ cs.length ≤ 255
        ∧ ∀ seg ∈ splitChar '/' cs, isValidOCIRepoSeg seg = true := by
  simp [isValidOCIRepoPathChars, Bool.and_eq_true, List.all_eq_true, and_assoc]

theorem isValidOCIRepoPath_properties (cs : List Char)
    (h : isValidOCIRepoPathChars cs = true) :
    1 ≤ cs.length ∧ cs.length ≤ 255
      ∧ (∀ c ∈ cs, isOCIRepoChar c = true)
      ∧ '%' ∉ cs ∧ '\x00' ∉ cs ∧ '|' ∉ cs
      ∧ (∀ c ∈ cs, isControlChar c = false ∧ isSpaceChar c = false)
      ∧ (∀ seg ∈ splitChar '/' cs, seg ≠ [] ∧ seg ≠ ['.'] ∧ seg ≠ ['.', '.'])
      ∧ hasDotDot cs = false := by
  rw [isValidOCIRepoPathChars_iff] at h
  rcases h with ⟨hl1, hl2, hsegs⟩
  have hallow : ∀ c ∈ cs, isOCIRepoChar c = true := by
    intro c hc
    rcases mem_of_splitChar '/' hc with rfl | ⟨seg, hseg, hcs⟩
    · decide
    · rcases runRepoSeg_chars .start seg (hsegs seg hseg) c hcs with ha | rfl | rfl | rfl
      · simp [isOCIRepoChar, ha]
      · decide
      · decide
      · decide
  have hrange : ∀ c, isOCIRepoChar c = true → 33 ≤ c.toNat ∧ c.toNat ≤ 126 := by
    intro c hc
    simp only [isOCIRepoChar, isLowerAlnum, isAsciiLower, isAsciiDigit,
      Bool.or_eq_true, decide_eq_true_eq] at hc
    rcases hc with (⟨_, _⟩ | ⟨_, _⟩) | rfl | rfl | rfl | rfl <;>
      first | omega | decide
  refine ⟨hl1, hl2, hallow, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro hm; have := hallow '%' hm; revert this; decide
  · intro hm; have := hallow '\x00' hm; revert this; decide
  · intro hm; have := hallow '|' hm; revert this; decide
  · intro c hc
    have ⟨hws, hctl⟩ := char_not_ws_of_range (hrange c (hallow c hc))
    exact ⟨hctl, hws⟩
  · intro seg hseg
    have hs := hsegs seg hseg
    refine ⟨?_, ?_, ?_⟩ <;> (rintro rfl; revert hs; decide)
  · exact hasDotDot_of_split_slash cs (fun seg hseg => runRepoSeg_no_dotdot .start seg (hsegs seg hseg))

theorem isValidOCITagChars_iff (cs : List Char) :
    isValidOCITagChars cs = true ↔
      ∃ c rest, cs = c :: rest ∧ rest.length ≤ 127
        ∧ isOCITagStart c = true ∧ ∀ x ∈ rest, isOCITagRest x = true := by
  cases cs with
  | nil => simp [isValidOCITagChars]
  | cons c rest =>
      simp [isValidOCITagChars, Bool.and_eq_true, List.all_eq_true, and_assoc]

theorem isValidOCITag_properties (cs : List Char)
    (h : isValidOCITagChars cs = true) :
    1 ≤ cs.length ∧ cs.length ≤ 128
      ∧ cs ≠ ['.'] ∧ cs ≠ ['.', '.']
      ∧ (∀ c ∈ cs, isOCITagRest c = true)
      ∧ '%' ∉ cs ∧ '/' ∉ cs ∧ '\x00' ∉ cs ∧ '|' ∉ cs
      ∧ (∀ c ∈ cs, isControlChar c = false ∧ isSpaceChar c = false) := by
  rw [isValidOCITagChars_iff] at h
  rcases h with ⟨c0, rest, rfl, hlen, hstart, hrest⟩
  have hallow : ∀ c ∈ c0 :: rest, isOCITagRest c = true := by
    intro c hc
    cases hc with
    | head =>
        simp only [isOCITagStart, Bool.or_eq_true, decide_eq_true_eq] at hstart
        simp only [isOCITagRest, Bool.or_eq_true, decide_eq_true_eq]
        rcases hstart with ha | rfl
        · exact Or.inl ha
        · exact Or.inr (Or.inl rfl)
    | tail _ ht => exact hrest c ht
  have hrange : ∀ c, isOCITagRest c = true → 33 ≤ c.toNat ∧ c.toNat ≤ 126 := by
    intro c hc
    simp only [isOCITagRest, isAsciiAlnum, isAsciiLower, isAsciiUpper, isAsciiDigit,
      Bool.or_eq_true, decide_eq_true_eq] at hc
    rcases hc with ((⟨_, _⟩ | ⟨_, _⟩) | ⟨_, _⟩) | rfl | rfl | rfl <;>
      first | omega | decide
  have hnotdot : c0 ≠ '.' := by
    rintro rfl; revert hstart; decide
  refine ⟨by simp, by simp; omega,
          by intro he; cases he; exact hnotdot rfl,
          by intro he; cases he; exact hnotdot rfl,
          hallow, ?_, ?_, ?_, ?_, ?_⟩
  · intro hm; have := hallow '%' hm; revert this; decide
  · intro hm; have := hallow '/' hm; revert this; decide
  · intro hm; have := hallow '\x00' hm; revert this; decide
  · intro hm; have := hallow '|' hm; revert this; decide
  · intro c hc
    have ⟨hws, hctl⟩ := char_not_ws_of_range (hrange c (hallow c hc))
    exact ⟨hctl, hws⟩

private theorem parseDigitsAux_all_digits (acc : Nat) (cs : List Char) {n : Nat}
    (h : parseDigitsAux acc cs = some n) : ∀ c ∈ cs, isAsciiDigit c = true := by
  induction cs generalizing acc with
  | nil => intro _ hm; cases hm
  | cons x rest ih =>
      simp only [parseDigitsAux] at h
      split at h
      · next hx =>
          intro c hm
          cases hm with
          | head => exact hx
          | tail _ ht => exact ih _ h c ht
      · cases h

theorem parsePortChars_bounds (cs : List Char) (n : Nat)
    (h : parsePortChars cs = some n) :
    1 ≤ n ∧ n ≤ 65535 ∧ 1 ≤ cs.length ∧ cs.length ≤ 5
      ∧ ∀ c ∈ cs, isAsciiDigit c = true := by
  cases cs with
  | nil => simp [parsePortChars] at h
  | cons c rest =>
      simp only [parsePortChars] at h
      split at h
      · next hok =>
          simp only [Bool.and_eq_true, decide_eq_true_eq] at hok
          cases hd : parseDigitsAux 0 (c :: rest) with
          | none => simp [hd] at h
          | some m =>
              simp only [hd] at h
              split at h
              · next hb =>
                  simp only [decide_eq_true_eq] at hb
                  cases h
                  exact ⟨hb.1, hb.2, by simp, hok.1, parseDigitsAux_all_digits 0 _ hd⟩
              · cases h
      · cases h

private theorem toAsciiLower_toNat_upper {c : Char} (hu : isAsciiUpper c = true) :
    (toAsciiLower c).toNat = c.toNat + 32 := by
  simp only [toAsciiLower, hu, ↓reduceIte]
  simp only [isAsciiUpper, decide_eq_true_eq] at hu
  have hv : (c.toNat + 32).isValidChar := by
    simp [Nat.isValidChar]; omega
  simp only [Char.ofNat, hv, ↓reduceDIte]
  rfl

private theorem toAsciiLower_eq_dot_iff (c : Char) :
    toAsciiLower c = '.' ↔ c = '.' := by
  cases hu : isAsciiUpper c
  · simp [toAsciiLower, hu]
  · have htn := toAsciiLower_toNat_upper hu
    simp only [isAsciiUpper, decide_eq_true_eq] at hu
    have hdot : ('.' : Char).toNat = 46 := by decide
    constructor <;> intro he <;> (have := congrArg Char.toNat he; omega)

private theorem toAsciiLower_alnum {c : Char} (h : isAsciiAlnum c = true) :
    isAsciiAlnum (toAsciiLower c) = true := by
  cases hu : isAsciiUpper c
  · simpa [toAsciiLower, hu] using h
  · have htn := toAsciiLower_toNat_upper hu
    simp only [isAsciiUpper, decide_eq_true_eq] at hu
    simp only [isAsciiAlnum, isAsciiLower, Bool.or_eq_true, decide_eq_true_eq]
    left; left; omega

private theorem toAsciiLower_labelChar {c : Char} (h : isDNSLabelChar c = true) :
    isDNSLabelChar (toAsciiLower c) = true := by
  simp only [isDNSLabelChar, Bool.or_eq_true, decide_eq_true_eq] at h ⊢
  rcases h with ha | rfl
  · exact Or.inl (toAsciiLower_alnum ha)
  · exact Or.inr (by decide)

private theorem endsWithAsciiAlnum_lower {lbl : List Char}
    (h : endsWithAsciiAlnum lbl = true) :
    endsWithAsciiAlnum (lbl.map toAsciiLower) = true := by
  induction lbl with
  | nil => cases h
  | cons c rest ih =>
      cases rest with
      | nil => exact toAsciiLower_alnum h
      | cons c2 tail => exact ih h

private theorem isValidDNSLabel_lower {lbl : List Char}
    (h : isValidDNSLabel lbl = true) :
    isValidDNSLabel (lbl.map toAsciiLower) = true := by
  cases lbl with
  | nil => cases h
  | cons c rest =>
      simp only [isValidDNSLabel, Bool.and_eq_true, decide_eq_true_eq, List.all_eq_true] at h
      rcases h with ⟨⟨⟨hlen, hc⟩, hend⟩, hall⟩
      simp only [List.map_cons, isValidDNSLabel, Bool.and_eq_true, decide_eq_true_eq,
        List.all_eq_true, List.length_cons, List.length_map]
      refine ⟨⟨⟨by simpa using hlen, toAsciiLower_alnum hc⟩, ?_⟩, ?_⟩
      · simpa using endsWithAsciiAlnum_lower hend
      · intro x hx
        cases hx with
        | head => exact toAsciiLower_labelChar (hall c (List.Mem.head _))
        | tail _ ht =>
            rcases List.mem_map.mp ht with ⟨y, hy, rfl⟩
            exact toAsciiLower_labelChar (hall y (List.Mem.tail _ hy))

private theorem isValidDNSHost_char_ok {h : List Char}
    (hv : isValidDNSHostChars h = true) {c : Char} (hc : c ∈ h) :
    (33 ≤ c.toNat ∧ c.toNat ≤ 126) ∧ c ≠ '\x00' ∧ c ≠ '|' ∧ c ≠ '%' := by
  simp only [isValidDNSHostChars, Bool.and_eq_true, List.all_eq_true] at hv
  rcases mem_of_splitChar '.' hc with rfl | ⟨lbl, hlbl, hcl⟩
  · decide
  · have hl := hv.2 lbl hlbl
    cases lbl with
    | nil => cases hl
    | cons _ _ =>
        simp only [isValidDNSLabel, Bool.and_eq_true, List.all_eq_true] at hl
        have hch := hl.2 c hcl
        simp only [isDNSLabelChar, isAsciiAlnum, isAsciiLower, isAsciiUpper, isAsciiDigit,
          Bool.or_eq_true, decide_eq_true_eq] at hch
        have hne : ∀ d : Char, c.toNat ≠ d.toNat → c ≠ d := fun _ hn he => hn (congrArg Char.toNat he)
        have h0 : ('\x00' : Char).toNat = 0 := by decide
        have hp : ('|' : Char).toNat = 124 := by decide
        have hpc : ('%' : Char).toNat = 37 := by decide
        rcases hch with ((⟨_, _⟩ | ⟨_, _⟩) | ⟨_, _⟩) | rfl <;>
          first
            | exact ⟨by omega, hne _ (by omega), hne _ (by omega), hne _ (by omega)⟩
            | decide

theorem parseStrictHostPort_properties (cs h : List Char) (port : Option Nat)
    (hp : parseStrictHostPortChars cs = some (h, port)) :
    isValidDNSHostChars h = true
      ∧ (∀ lbl ∈ splitChar '.' h, lbl ≠ [] ∧ isValidDNSLabel lbl = true)
      ∧ (∀ n, port = some n → 1 ≤ n ∧ n ≤ 65535)
      ∧ (∀ c ∈ cs, isSpaceChar c = false ∧ isControlChar c = false
          ∧ c ≠ '\x00' ∧ c ≠ '|' ∧ c ≠ '%') := by
  have hlowerHost : ∀ raw, isValidDNSHostChars raw = true →
      isValidDNSHostChars (raw.map toAsciiLower) = true
        ∧ ∀ lbl ∈ splitChar '.' (raw.map toAsciiLower), lbl ≠ [] ∧ isValidDNSLabel lbl = true := by
    intro raw hraw
    simp only [isValidDNSHostChars, Bool.and_eq_true, decide_eq_true_eq, List.all_eq_true] at hraw
    have hlbls : ∀ lbl ∈ splitChar '.' (raw.map toAsciiLower), lbl ≠ [] ∧ isValidDNSLabel lbl = true := by
      intro lbl hl
      rw [splitChar_map_eq '.' toAsciiLower toAsciiLower_eq_dot_iff] at hl
      rcases List.mem_map.mp hl with ⟨rl, hrl, rfl⟩
      have hvl := isValidDNSLabel_lower (hraw.2 rl hrl)
      exact ⟨(by intro he; rw [he] at hvl; cases hvl), hvl⟩
    refine ⟨?_, hlbls⟩
    simp only [isValidDNSHostChars, Bool.and_eq_true, decide_eq_true_eq,
      List.all_eq_true, List.length_map]
    exact ⟨hraw.1, fun lbl hl => (hlbls lbl hl).2⟩
  unfold parseStrictHostPortChars at hp
  cases hsp : splitChar ':' cs with
  | nil => simp [hsp] at hp
  | cons raw rest =>
      cases rest with
      | nil =>
          simp only [hsp] at hp
          split at hp
          · next hraw =>
              cases hp
              obtain ⟨hvh, hlbls⟩ := hlowerHost raw hraw
              refine ⟨hvh, hlbls, by simp, ?_⟩
              intro c hc
              rcases mem_of_splitChar ':' hc with rfl | ⟨seg, hseg, hcs⟩
              · exact ⟨by decide, by decide, by decide, by decide, by decide⟩
              · rw [hsp] at hseg
                cases hseg with
                | head =>
                    obtain ⟨hr, h0, hpi, hpc⟩ := isValidDNSHost_char_ok hraw hcs
                    obtain ⟨hws, hctl⟩ := char_not_ws_of_range hr
                    exact ⟨hws, hctl, h0, hpi, hpc⟩
                | tail _ ht => cases ht
          · cases hp
      | cons pPart rest2 =>
          cases rest2 with
          | nil =>
              simp only [hsp] at hp
              split at hp
              · next hraw =>
                  cases hpp : parsePortChars pPart with
                  | none => simp [hpp] at hp
                  | some n =>
                      simp only [hpp] at hp
                      cases hp
                      obtain ⟨hvh, hlbls⟩ := hlowerHost raw hraw
                      obtain ⟨hn1, hn2, _, _, hdig⟩ := parsePortChars_bounds pPart n hpp
                      refine ⟨hvh, hlbls, fun m hm => by cases hm; exact ⟨hn1, hn2⟩, ?_⟩
                      intro c hc
                      rcases mem_of_splitChar ':' hc with rfl | ⟨seg, hseg, hcs⟩
                      · exact ⟨by decide, by decide, by decide, by decide, by decide⟩
                      · rw [hsp] at hseg
                        cases hseg with
                        | head =>
                            obtain ⟨hr, h0, hpi, hpc⟩ := isValidDNSHost_char_ok hraw hcs
                            obtain ⟨hws, hctl⟩ := char_not_ws_of_range hr
                            exact ⟨hws, hctl, h0, hpi, hpc⟩
                        | tail _ ht =>
                            cases ht with
                            | head =>
                                have hd := hdig c hcs
                                simp only [isAsciiDigit, decide_eq_true_eq] at hd
                                obtain ⟨hws, hctl⟩ := char_not_ws_of_range (c := c) (by omega)
                                have hne : ∀ d : Char, c.toNat ≠ d.toNat → c ≠ d :=
                                  fun _ hn he => hn (congrArg Char.toNat he)
                                have h0 : ('\x00' : Char).toNat = 0 := by decide
                                have hpi : ('|' : Char).toNat = 124 := by decide
                                have hpc : ('%' : Char).toNat = 37 := by decide
                                exact ⟨hws, hctl, hne _ (by omega), hne _ (by omega), hne _ (by omega)⟩
                            | tail _ ht2 => cases ht2
              · cases hp
          | cons _ _ => simp [hsp] at hp

theorem encodeScopePreimage_injective_of_valid
    (h1 r1 d1 h2 r2 d2 : List Char)
    (vh1 : (parseStrictHostPortChars h1).isSome = true)
    (vr1 : isValidOCIRepoPathChars r1 = true)
    (vh2 : (parseStrictHostPortChars h2).isSome = true)
    (vr2 : isValidOCIRepoPathChars r2 = true)
    (heq : encodeScopePreimage h1 r1 d1 = encodeScopePreimage h2 r2 d2) :
    h1 = h2 ∧ r1 = r2 ∧ d1 = d2 := by
  obtain ⟨⟨nh1, p1⟩, hp1⟩ := Option.isSome_iff_exists.mp vh1
  obtain ⟨⟨nh2, p2⟩, hp2⟩ := Option.isSome_iff_exists.mp vh2
  apply encodeScopePreimage_injective h1 r1 d1 h2 r2 d2
  · intro hm; exact ((parseStrictHostPort_properties h1 nh1 p1 hp1).2.2.2 '\x00' hm).2.2.1 rfl
  · exact (isValidOCIRepoPath_properties r1 vr1).2.2.2.2.1
  · intro hm; exact ((parseStrictHostPort_properties h2 nh2 p2 hp2).2.2.2 '\x00' hm).2.2.1 rfl
  · exact (isValidOCIRepoPath_properties r2 vr2).2.2.2.2.1
  · exact heq

theorem isGoogleRegistryChars_iff (cs : List Char) :
    isGoogleRegistryChars cs = true ↔
      ∃ h port, parseStrictHostPortChars cs = some (h, port)
        ∧ isGoogleRegistryLabels (splitChar '.' h) = true := by
  unfold isGoogleRegistryChars
  cases parseStrictHostPortChars cs with
  | none => simp
  | some p =>
      rcases p with ⟨h, port⟩
      simp

theorem isGoogleRegistry_properties (cs : List Char)
    (h : isGoogleRegistryChars cs = true) :
    (∃ host port, parseStrictHostPortChars cs = some (host, port)
      ∧ (∀ lbl ∈ splitChar '.' host, lbl ≠ [] ∧ isValidDNSLabel lbl = true)
      ∧ (∀ n, port = some n → 1 ≤ n ∧ n ≤ 65535)
      ∧ host ≠ ['p', 'k', 'g', '.', 'd', 'e', 'v'])
      ∧ (∀ c ∈ cs, isSpaceChar c = false ∧ isControlChar c = false
          ∧ c ≠ '\x00' ∧ c ≠ '|' ∧ c ≠ '%') := by
  rw [isGoogleRegistryChars_iff] at h
  rcases h with ⟨host, port, hp, hgl⟩
  obtain ⟨_, hlbls, hport, hchars⟩ := parseStrictHostPort_properties cs host port hp
  refine ⟨⟨host, port, hp, hlbls, hport, ?_⟩, hchars⟩
  rintro rfl
  revert hgl; decide

theorem isGoogleRegistry_rejects_empty_port (h : List Char) :
    isGoogleRegistryChars (h ++ [':']) = false := by
  unfold isGoogleRegistryChars parseStrictHostPortChars
  rw [splitChar_append_sep]
  cases splitChar ':' h with
  | nil => simp [isValidDNSHostChars]
  | cons s0 rest =>
      cases rest with
      | nil => simp [parsePortChars]
      | cons _ _ => simp

theorem isGoogleRegistry_rejects_outer_space (c : Char) (cs : List Char)
    (hws : isSpaceChar c = true) :
    isGoogleRegistryChars (c :: cs) = false
      ∧ isGoogleRegistryChars (cs ++ [c]) = false := by
  constructor
  · apply Bool.eq_false_iff.mpr
    intro h
    have := ((isGoogleRegistry_properties _ h).2 c (List.Mem.head _)).1
    rw [hws] at this; cases this
  · apply Bool.eq_false_iff.mpr
    intro h
    have := ((isGoogleRegistry_properties _ h).2 c (by simp)).1
    rw [hws] at this; cases this

theorem parseImageRef_properties (cs : List Char) (r : ParsedImageRef)
    (h : parseImageRefChars cs = some r) :
    isValidDNSHostChars r.host = true
      ∧ (∀ n, r.port = some n → 1 ≤ n ∧ n ≤ 65535)
      ∧ isValidOCIRepoPathChars r.repo = true
      ∧ (match r.digestHex with
         | some hex =>
             isHex64Chars hex = true
               ∧ r.reference = ['s', 'h', 'a', '2', '5', '6', ':'] ++ hex
         | none => isValidOCITagChars r.reference = true) := by
  unfold parseImageRefChars at h
  cases hcut : cutFirstChar '/' cs with
  | none => simp [hcut] at h
  | some pr =>
      rcases pr with ⟨hostPart, rest⟩
      simp only [hcut] at h
      cases hhp : parseStrictHostPortChars hostPart with
      | none => simp [hhp] at h
      | some hp =>
          rcases hp with ⟨host, port⟩
          obtain ⟨hvh, _, hport, _⟩ := parseStrictHostPort_properties hostPart host port hhp
          simp only [hhp] at h
          cases hat : cutFirstChar '@' rest with
          | some ar =>
              rcases ar with ⟨beforeAt, digPart⟩
              simp only [hat] at h
              cases hdig : parseSHA256DigestChars digPart with
              | none => simp [hdig] at h
              | some hexPart =>
                  have hhex : isHex64Chars hexPart = true
                      ∧ digPart = ['s', 'h', 'a', '2', '5', '6', ':'] ++ hexPart := by
                    unfold parseSHA256DigestChars at hdig
                    split at hdig
                    · split at hdig
                      · next hh => cases hdig; exact ⟨hh, rfl⟩
                      · cases hdig
                    · cases hdig
                  simp only [hdig] at h
                  cases hcol : cutLastChar ':' beforeAt with
                  | some rt =>
                      rcases rt with ⟨repo, tag⟩
                      simp only [hcol] at h
                      split at h
                      · next hok =>
                          simp only [Bool.and_eq_true] at hok
                          cases h; exact ⟨hvh, hport, hok.1, hhex⟩
                      · cases h
                  | none =>
                      simp only [hcol] at h
                      split at h
                      · next hok => cases h; exact ⟨hvh, hport, hok, hhex⟩
                      · cases h
          | none =>
              simp only [hat] at h
              cases hcol : cutLastChar ':' rest with
              | some rt =>
                  rcases rt with ⟨repo, tag⟩
                  simp only [hcol] at h
                  split at h
                  · next hok =>
                      simp only [Bool.and_eq_true] at hok
                      cases h; exact ⟨hvh, hport, hok.1, hok.2⟩
                  · cases h
              | none =>
                  simp only [hcol] at h
                  split at h
                  · next hok =>
                      cases h
                      exact ⟨hvh, hport, hok, show isValidOCITagChars ['l', 'a', 't', 'e', 's', 't'] = true by decide⟩
                  · cases h

theorem parseByteRange_bounds (cs : List Char) (maxLen s e : Nat)
    (h : parseByteRangeChars cs maxLen = some (s, e)) :
    s ≤ e ∧ e ≤ maxUint64 ∧ 0 < maxLen ∧ e - s + 1 ≤ maxLen := by
  unfold parseByteRangeChars at h
  split at h
  · split at h
    · next sPart ePart _ =>
        cases hs : parseUint64Chars sPart <;> cases he : parseUint64Chars ePart <;>
          simp only [hs, he] at h
        · cases h
        · cases h
        · cases h
        · next sv ev =>
            split at h
            · next hok =>
                simp only [decide_eq_true_eq] at hok
                cases h
                have hemax : e ≤ maxUint64 := by
                  unfold parseUint64Chars at he
                  split at he
                  · cases he
                  · split at he
                    · split at he
                      · next hm =>
                          simp only [decide_eq_true_eq] at hm
                          cases he; exact hm
                      · cases he
                    · cases he
                exact ⟨hok.1, hemax, hok.2.1, by omega⟩
            · cases h
    · cases h
  · cases h

theorem serverAddrMatchesStr_iff (rawServerAddr targetHost : String) :
    serverAddrMatchesStr rawServerAddr targetHost = true ↔
      ∃ tgt, normalizeHostPort targetHost = some tgt
        ∧ (rawServerAddr.isEmpty = true ∨ normalizeHostPort rawServerAddr = some tgt) := by
  unfold serverAddrMatchesStr
  cases normalizeHostPort targetHost with
  | none => simp
  | some tgt =>
      cases rawServerAddr.isEmpty <;> cases normalizeHostPort rawServerAddr <;> simp

/-! ## Tight non-vacuity witnesses -/

theorem witness_cross_scope_same_chunk_isolation :
    let params : CacheParams := ⟨8, 60⟩
    let sA : ScopeKey Nat := imageScopeKey 1 10 99
    let sB : ScopeKey Nat := imageScopeKey 2 20 99
    let reqA : ChunkReq Nat := ⟨sA, 5, .blake3, 7, 0, 2, 2, 0⟩
    let reqB : ChunkReq Nat := ⟨sB, 5, .blake3, 7, 0, 2, 2, 0⟩
    let s1 := runTrace params (initState Nat)
      [ .prepare 1 sA (.token 100) (some 100) (some 1) true 50
      , .read reqA (some [10, 20]) true
      , .prepare 2 sB (.token 200) (some 200) (some 2) true 51 ]
    let s2 := (step params s1 (.release 1)).2
    sA ≠ sB
      ∧ reqA.chunkId = reqB.chunkId
      ∧ (step params s1 (.read reqA none false)).1 = .chunk [10, 20] true
      ∧ chunkCacheHit s1 reqB = false
      ∧ chunkCacheHit s2 reqA = false
      ∧ (step params s2 (.read reqB none false)).1 = .readErr
      ∧ (step params s2 (.read reqB (some [30, 40]) true)).1 = .chunk [30, 40] false
      ∧ checkStateInv params s2 = true := by
  decide

theorem witness_chunk_flight_and_window_hit :
    let params : CacheParams := ⟨8, 60⟩
    let sc : ScopeKey Nat := imageScopeKey 1 10 99
    let reqA : ChunkReq Nat := ⟨sc, 5, .sha256, 7, 0, 4, 4, 1⟩
    let reqB : ChunkReq Nat := ⟨sc, 5, .sha256, 7, 4, 6, 8, 1⟩
    let winA : WindowReq Nat := ⟨sc, 5, 0, 2⟩
    let winB : WindowReq Nat := ⟨sc, 5, 0, 5⟩
    let s := runTrace params (initState Nat)
      [ .prepare 1 sc (.token 10) (some 10) none true 50
      , .read reqA (some [1, 2, 3, 4]) true
      , .readWindow winA (some [5, 6, 7]) ]
    coalesceChunkFlight s reqA = some [1, 2, 3, 4]
      ∧ coalesceChunkFlight s reqB = none
      ∧ (step params s (.readWindow winA none)).1 = .window [5, 6, 7] true
      ∧ (step params s (.readWindow winB none)).1 = .readErr
      ∧ (step params s (.readWindow winB (some [1, 2]))).1 = .readErr
      ∧ checkStateInv params s = true := by
  decide

theorem witness_release_refresh_and_fallback :
    let params : CacheParams := ⟨8, 60⟩
    let sc : ScopeKey Nat := imageScopeKey 1 10 99
    let isValid : Nat → Bool := fun c => decide (c = 100 ∨ c = 200)
    let s1 := runTrace params (initState Nat)
      [ .prepare 1 sc (.token 100) (some 100) (some 1) true 50
      , .prepare 2 sc (.token 200) (some 200) (some 1) true 50
      , .refreshAuth 2 (some 999) (some 1) ]
    let s2 := (step params s1 (.release 1)).2
    let r3 := step params s2 (.refreshAuth 1 (some 101) (some 1))
    authForLease s1 1 sc = some 100
      ∧ authForLease s1 2 sc = some 999
      ∧ authForScopeFirstValid s1 sc isValid = some (1, 100)
      ∧ r3.1 = .notFound
      ∧ authForLease r3.2 1 sc = none
      ∧ (1, 100) ∉ authForScope r3.2 sc
      ∧ (1, 101) ∉ authForScope r3.2 sc
      ∧ checkStateInv params r3.2 = true := by
  decide

theorem witness_proxy_auth_ttl_boundary :
    let params : CacheParams := ⟨8, 60⟩
    let sc : ScopeKey Nat := imageScopeKey 1 10 99
    let r0 := step params (initState Nat) (.proxyGet sc 0 1 (.token 1) 0 true (some [7, 8]))
    let rOther := step params r0.2 (.proxyGet sc 0 1 (.token 2) 0 false none)
    let s59 := (step params r0.2 (.tick 59)).2
    let r59 := step params s59 (.proxyGet sc 0 1 (.token 1) 59 false none)
    let s60 := (step params s59 (.tick 1)).2
    let r60 := step params s60 (.proxyGet sc 0 1 (.token 1) 60 false none)
    let rRetry := step params
      (step params (initState Nat) (.prepare 1 sc (.token 1) (some 1) none true 50)).2
      (.prepare 1 sc .anon none none false 50)
    r0.1 = .ok206 [7, 8] false
      ∧ rOther.1 = .denied
      ∧ r59.1 = .ok206 [7, 8] true
      ∧ r60.1 = .denied
      ∧ rRetry.1 = .denied
      ∧ checkStateInv params r60.2 = true := by
  decide

theorem witness_redirect_and_headers :
    let pol : RedirectPolicy (List Char) := ⟨false, [['a'], ['b'], ['s', '.', 'a']], 3⟩
    let src : Origin (List Char) := ⟨.https, ['a'], 443⟩
    let hdrs : List (Header (List Char)) :=
      [⟨.authorization, ['t']⟩, ⟨.proxyAuth, ['p']⟩, ⟨.range, ['r']⟩]
    let kept : List (Header (List Char)) := [⟨.range, ['r']⟩]
    evalRedirect pol src src .publicIP 0 = .allow
      ∧ forwardHeaders src src (some ['a']) hdrs = hdrs
      ∧ forwardHeaders src src (some ['b']) hdrs = kept
      ∧ evalRedirect pol src ⟨.https, ['b'], 443⟩ .publicIP 0 = .allow
      ∧ forwardHeaders src ⟨.https, ['b'], 443⟩ none hdrs = kept
      ∧ forwardHeaders src ⟨.https, ['a'], 8443⟩ none hdrs = kept
      ∧ forwardHeaders src ⟨.https, ['s', '.', 'a'], 443⟩ none hdrs = kept
      ∧ evalRedirect pol src ⟨.http, ['a'], 80⟩ .publicIP 0 = .rejectDowngrade
      ∧ evalRedirect pol ⟨.http, ['a'], 80⟩ ⟨.http, ['a'], 80⟩ .publicIP 0 = .rejectPlaintext
      ∧ evalRedirect pol src src .loopback 0 = .rejectNonPublicIP
      ∧ evalRedirect pol src src .linkLocal 0 = .rejectNonPublicIP
      ∧ evalRedirect pol src src .privateIP 0 = .rejectNonPublicIP
      ∧ evalRedirect pol src ⟨.https, ['c'], 443⟩ .publicIP 0 = .rejectHostNotAllowed
      ∧ evalRedirect pol src src .publicIP 3 = .rejectTooManyHops := by
  decide

theorem witness_oci_and_google_registry :
    isValidOCIRepoPathChars ['a', '-', '1', '/', 'b', '_', '_', '2'] = true
      ∧ isValidOCIRepoPathChars ['a', '/', '.', '.', '/', 'b'] = false
      ∧ isValidOCIRepoPathChars ['a', '%', 'b'] = false
      ∧ isValidOCIRepoPathChars ['a', '/', '/', 'b'] = false
      ∧ isValidOCIRepoPathChars ['a', '_', '_', '_', 'b'] = false
      ∧ isValidOCITagChars ['v', '1', '.', '0', '-', 'a'] = true
      ∧ isValidOCITagChars ['.', '.'] = false
      ∧ isValidOCITagChars ['a', '%', 'b'] = false
      ∧ isGoogleRegistryChars ['g', 'c', 'r', '.', 'i', 'o'] = true
      ∧ isGoogleRegistryChars ['u', 's', '.', 'p', 'k', 'g', '.', 'd', 'e', 'v', ':', '4', '4', '3'] = true
      ∧ isGoogleRegistryChars ['p', 'k', 'g', '.', 'd', 'e', 'v'] = false
      ∧ isGoogleRegistryChars ['.', 'g', 'c', 'r', '.', 'i', 'o'] = false
      ∧ isGoogleRegistryChars ['g', 'c', 'r', '.', 'i', 'o', '.'] = false
      ∧ isGoogleRegistryChars ['a', ' ', 'b'] = false
      ∧ isGoogleRegistryChars ['g', 'c', 'r', '.', 'i', 'o', ':', '0'] = false
      ∧ parseImageRefChars ['g', 'c', 'r', '.', 'i', 'o', '/', 'a', ':', 'v', '1'] =
          some ⟨['g', 'c', 'r', '.', 'i', 'o'], none, ['a'], ['v', '1'], none⟩
      ∧ parseByteRangeChars ['b', 'y', 't', 'e', 's', '=', '0', '-', '9'] 10 = some (0, 9)
      ∧ parseByteRangeChars ['b', 'y', 't', 'e', 's', '=', '0', '-', '9'] 9 = none := by
  decide

end SubstrateFormal.ImageCache.Proofs
