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

import SubstrateFormal.Egress.EgressModel

/-!
# Proofs for the Envoy egress SNI rule and policy-store model

FORK-ONLY(substrate-rl): all proofs backing `EgressSpec.lean`.
-/

namespace SubstrateFormal.Egress.Proofs

open SubstrateFormal.Egress

/-! ## Normalization and hostname validation -/

theorem lowerAsciiChar_non_upper (c : Char)
    (h : ¬ (65 ≤ c.toNat ∧ c.toNat ≤ 90)) :
    lowerAsciiChar c = c := by
  unfold lowerAsciiChar
  have hf : (decide (65 ≤ c.toNat) && decide (c.toNat ≤ 90)) = false := by
    simp
    omega
  simp [hf]

theorem lowerAsciiChar_non_ascii (c : Char) (h : 128 ≤ c.toNat) :
    lowerAsciiChar c = c :=
  lowerAsciiChar_non_upper c (by omega)

theorem lowerAsciiChar_idempotent (c : Char) :
    lowerAsciiChar (lowerAsciiChar c) = lowerAsciiChar c := by
  unfold lowerAsciiChar
  by_cases h : 65 ≤ c.toNat ∧ c.toNat ≤ 90
  · have ht : (decide (65 ≤ c.toNat) && decide (c.toNat ≤ 90)) = true := by simp [h]
    rw [ite_eq_left ht]
    have hvalid : (c.toNat + 32).isValidChar := by
      unfold Nat.isValidChar
      omega
    have hnat : (Char.ofNat (c.toNat + 32)).toNat = c.toNat + 32 := by
      unfold Char.ofNat Char.toNat
      split
      · first | rfl | exact Nat.mod_eq_of_lt (by omega)
      · contradiction
    have hf : ¬ ((decide (65 ≤ (Char.ofNat (c.toNat + 32)).toNat) &&
        decide ((Char.ofNat (c.toNat + 32)).toNat ≤ 90)) = true) := by
      simp [hnat]
      omega
    rw [ite_eq_right hf]
  · have hf : ¬ ((decide (65 ≤ c.toNat) && decide (c.toNat ≤ 90)) = true) := by simp [h]
    rw [ite_eq_right hf, ite_eq_right hf]

theorem stripOneTrailingDot_append_dot (cs : List Char) :
    stripOneTrailingDot (cs ++ ['.']) = cs := by
  induction cs with
  | nil => simp [stripOneTrailingDot]
  | cons c rest ih =>
      cases rest with
      | nil => simp [stripOneTrailingDot]
      | cons d tail =>
          simp only [List.cons_append, stripOneTrailingDot] at ih ⊢
          rw [ih]

theorem stripOneTrailingDot_no_trailing_dot (cs : List Char)
    (h : cs.getLast? ≠ some '.') :
    stripOneTrailingDot cs = cs := by
  induction cs with
  | nil => rfl
  | cons c rest ih =>
      cases rest with
      | nil =>
          simp only [List.getLast?_singleton, ne_eq, Option.some.injEq] at h
          simp [stripOneTrailingDot, h]
      | cons d tail =>
          have h' : (d :: tail).getLast? ≠ some '.' := by
            simpa [List.getLast?_cons] using h
          simp only [stripOneTrailingDot, ih h']

theorem normalizeSni_strips_single_dot (cs : List Char) :
    normalizeSniChars (cs ++ ['.']) = lowerAsciiChars cs := by
  unfold normalizeSniChars lowerAsciiChars
  have hdot : lowerAsciiChar '.' = '.' := by decide
  rw [List.map_append, List.map_singleton, hdot, stripOneTrailingDot_append_dot]

private theorem splitDots_ne_nil (cs : List Char) : splitDots cs ≠ [] := by
  induction cs with
  | nil => simp [splitDots]
  | cons c rest _ =>
      unfold splitDots
      split
      · simp
      · split <;> simp

private theorem mem_of_splitDots (cs : List Char) (c : Char) (hc : c ∈ cs) :
    c = '.' ∨ ∃ lbl ∈ splitDots cs, c ∈ lbl := by
  induction cs with
  | nil => simp at hc
  | cons x xs ih =>
      rcases List.mem_cons.mp hc with rfl | hxs
      · by_cases hdot : c = '.'
        · exact Or.inl hdot
        · right
          unfold splitDots
          simp only [beq_iff_eq, hdot, ↓reduceIte]
          split
          · exact ⟨[c], by simp, by simp⟩
          · rename_i hd tl _
            exact ⟨c :: hd, by simp, by simp⟩
      · rcases ih hxs with hdot | ⟨lbl, hlbl, hcl⟩
        · exact Or.inl hdot
        · right
          unfold splitDots
          by_cases hxdot : x = '.'
          · simp only [beq_iff_eq, hxdot, ↓reduceIte]
            exact ⟨lbl, List.mem_cons_of_mem _ hlbl, hcl⟩
          · simp only [beq_iff_eq, hxdot, ↓reduceIte]
            cases hsp : splitDots xs with
            | nil => exact absurd hsp (splitDots_ne_nil xs)
            | cons hd tl =>
                rw [hsp] at hlbl
                rcases List.mem_cons.mp hlbl with rfl | htl
                · exact ⟨x :: lbl, by simp, List.mem_cons_of_mem _ hcl⟩
                · exact ⟨lbl, List.mem_cons_of_mem _ htl, hcl⟩

private theorem splitDots_head_of_dot (xs : List Char) :
    [] ∈ splitDots ('.' :: xs) := by
  simp [splitDots]

private theorem splitDots_last_of_trailing_dot (cs : List Char)
    (h : cs.getLast? = some '.') :
    [] ∈ splitDots cs := by
  induction cs with
  | nil => simp at h
  | cons c rest ih =>
      cases rest with
      | nil =>
          simp only [List.getLast?_singleton, Option.some.injEq] at h
          subst h
          simp [splitDots]
      | cons d tail =>
          have h' : (d :: tail).getLast? = some '.' := by
            simpa [List.getLast?_cons] using h
          have hmem := ih h'
          unfold splitDots
          by_cases hdot : c = '.'
          · simp [hdot]
          · simp only [beq_iff_eq, hdot, ↓reduceIte]
            -- Show splitDots (d :: tail) has [] in its tail (since it ends in '.').
            have hlast : (splitDots (d :: tail)).getLast? = some [] := by
              clear ih hmem h hdot c
              induction tail generalizing d with
              | nil =>
                  simp only [List.getLast?_singleton, Option.some.injEq] at h'
                  subst h'
                  simp [splitDots]
              | cons e es ihe =>
                  have h'' : (e :: es).getLast? = some '.' := by
                    simpa [List.getLast?_cons] using h'
                  have hl := ihe e h''
                  unfold splitDots
                  by_cases hd : d = '.'
                  · simp only [beq_iff_eq, hd, ↓reduceIte]
                    rw [List.getLast?_cons_of_ne_nil (splitDots_ne_nil _)]
                    exact hl
                  · simp only [beq_iff_eq, hd, ↓reduceIte]
                    cases hsp : splitDots (e :: es) with
                    | nil => exact absurd hsp (splitDots_ne_nil _)
                    | cons a as =>
                        rw [hsp] at hl
                        cases as with
                        | nil =>
                            -- Impossible: splitDots (e :: es) has length >= 2 when ending in '.'
                            exfalso
                            simp only [List.getLast?_singleton, Option.some.injEq] at hl
                            subst hl
                            have he : e = '.' ∨ ∃ lbl ∈ splitDots (e :: es), e ∈ lbl :=
                              mem_of_splitDots (e :: es) e (by simp)
                            rcases he with rfl | ⟨lbl, h1, h2⟩
                            · simp [splitDots] at hsp
                              exact splitDots_ne_nil es hsp
                            · rw [hsp] at h1
                              simp at h1
                              subst h1
                              simp at h2
                        | cons b bs =>
                            simpa [List.getLast?_cons] using hl
            cases hsp : splitDots (d :: tail) with
            | nil => exact absurd hsp (splitDots_ne_nil _)
            | cons a as =>
                rw [hsp] at hlast
                cases as with
                | nil =>
                    exfalso
                    simp only [List.getLast?_singleton, Option.some.injEq] at hlast
                    subst hlast
                    have hd := mem_of_splitDots (d :: tail) d (by simp)
                    rcases hd with rfl | ⟨lbl, h1, h2⟩
                    · simp [splitDots] at hsp
                      exact splitDots_ne_nil tail hsp
                    · rw [hsp] at h1; simp at h1; subst h1; simp at h2
                | cons b bs =>
                    rw [List.getLast?_cons_of_ne_nil (by simp)] at hlast
                    exact List.mem_cons_of_mem _ (List.mem_of_getLast? hlast)

theorem isValidHostnameChars_properties (cs : List Char)
    (h : isValidHostnameChars cs = true) :
    cs ≠ []
      ∧ cs.length ≤ maxDnsHostnameLen
      ∧ (∀ c ∈ cs, isDnsHostnameChar c = true)
      ∧ cs.head? ≠ some '.'
      ∧ cs.getLast? ≠ some '.' := by
  unfold isValidHostnameChars at h
  simp only [Bool.and_eq_true, Bool.not_eq_true', List.isEmpty_eq_false_iff,
    decide_eq_true_eq, List.all_eq_true] at h
  rcases h with ⟨⟨⟨hne, hlen⟩, hall⟩, _⟩
  refine ⟨hne, hlen, ?_, ?_, ?_⟩
  · intro c hc
    rcases mem_of_splitDots cs c hc with rfl | ⟨lbl, hlbl, hcl⟩
    · decide
    · have hl := hall lbl hlbl
      unfold isDnsLabelChars at hl
      simp only [Bool.and_eq_true, List.all_eq_true] at hl
      have hdc := hl.1.1.2 c hcl
      unfold isDnsHostnameChar
      simp [hdc]
  · intro hhd
    cases cs with
    | nil => simp at hhd
    | cons x xs =>
        simp only [List.head?_cons, Option.some.injEq] at hhd
        subst hhd
        have hl := hall [] (splitDots_head_of_dot xs)
        simp [isDnsLabelChars] at hl
  · intro hlt
    have hl := hall [] (splitDots_last_of_trailing_dot cs hlt)
    simp [isDnsLabelChars] at hl

theorem normalizeHostname_some_valid (raw h : String)
    (hn : normalizeHostname raw = some h) :
    h = normalizeSni raw ∧ isValidHostname h = true := by
  unfold normalizeHostname normalizeHostnameChars at hn
  dsimp only at hn
  split at hn
  · rename_i hv
    simp only [Option.map_some, Option.some.injEq] at hn
    subst hn
    refine ⟨rfl, ?_⟩
    unfold isValidHostname
    simpa [String.toList_ofList] using hv
  · simp at hn

theorem normalizeHostname_idempotent (raw h : String)
    (hn : normalizeHostname raw = some h) :
    normalizeHostname h = some h := by
  have ⟨_, hv⟩ := normalizeHostname_some_valid raw h hn
  have hprops := isValidHostnameChars_properties h.toList hv
  have hlow : lowerAsciiChars h.toList = h.toList := by
    unfold lowerAsciiChars
    have hmap : ∀ xs : List Char, (∀ c ∈ xs, lowerAsciiChar c = c) →
        xs.map lowerAsciiChar = xs := by
      intro xs
      induction xs with
      | nil => intro _; rfl
      | cons x rest ih =>
          intro hx
          rw [List.map_cons, hx x List.mem_cons_self,
            ih (fun c hc => hx c (List.mem_cons_of_mem _ hc))]
    apply hmap
    intro c hc
    have hdc := hprops.2.2.1 c hc
    apply lowerAsciiChar_non_upper
    unfold isDnsHostnameChar isDnsLabelChar isLowerAlnum isAsciiLower isAsciiDigit at hdc
    simp only [Bool.or_eq_true, Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq] at hdc
    rcases hdc with ((⟨h1, _⟩ | ⟨_, h2⟩) | rfl) | rfl
    · omega
    · omega
    · decide
    · decide
  have hnorm : normalizeSniChars h.toList = h.toList := by
    unfold normalizeSniChars
    rw [hlow, stripOneTrailingDot_no_trailing_dot h.toList hprops.2.2.2.2]
  unfold normalizeHostname normalizeHostnameChars
  dsimp only
  rw [hnorm]
  unfold isValidHostname at hv
  simp [hv, String.ofList_toList]

/-! ## Pattern parsing and wildcard matching -/

private theorem stripPfxChars_eq_some_iff (pfx xs rest : List Char) :
    stripPfxChars pfx xs = some rest ↔ xs = pfx ++ rest := by
  induction pfx generalizing xs with
  | nil => simp [stripPfxChars]
  | cons p ps ih =>
      cases xs with
      | nil => simp [stripPfxChars]
      | cons x ys =>
          unfold stripPfxChars
          by_cases h : p = x
          · subst h
            simp [ih]
          · simp [h, Ne.symm h]

private theorem stripSfxChars_eq_some_iff (xs sfx rest : List Char) :
    stripSfxChars xs sfx = some rest ↔ xs = rest ++ sfx := by
  unfold stripSfxChars
  constructor
  · intro h
    cases hp : stripPfxChars sfx.reverse xs.reverse with
    | none => simp [hp] at h
    | some r =>
        simp only [hp, Option.map_some, Option.some.injEq] at h
        have hxs := (stripPfxChars_eq_some_iff _ _ _).mp hp
        have hrev := congrArg List.reverse hxs
        simpa [List.reverse_append, h] using hrev
  · intro h
    subst h
    have hp : stripPfxChars sfx.reverse (rest ++ sfx).reverse = some rest.reverse := by
      rw [stripPfxChars_eq_some_iff, List.reverse_append]
    rw [hp]
    simp

theorem patternMatchesChars_empty_host (pat : List Char) :
    patternMatchesChars pat [] = false := rfl

theorem patternMatches_empty_host (pat : String) :
    patternMatches pat "" = false := by
  unfold patternMatches
  simp [patternMatchesChars]

theorem patternMatches_star_iff (h : String) :
    patternMatches "*" h = true ↔ h ≠ "" := by
  unfold patternMatches
  have hstar : "*".toList = ['*'] := by decide
  rw [hstar]
  cases hl : h.toList with
  | nil =>
      have he : h = "" := by
        have := congrArg String.ofList hl
        simpa [String.ofList_toList] using this
      simp [patternMatchesChars, he]
  | cons c cs =>
      have hne : h ≠ "" := by
        intro he
        subst he
        simp at hl
      simp [patternMatchesChars, hne]

theorem patternMatchesChars_wildcard_iff (d h : List Char) :
    patternMatchesChars ('*' :: '.' :: d) h = true ↔
      ∃ lbl : List Char, lbl ≠ [] ∧ '.' ∉ lbl ∧ h = lbl ++ '.' :: d := by
  cases h with
  | nil =>
      simp only [patternMatchesChars, Bool.false_eq_true, false_iff, not_exists]
      intro lbl ⟨_, _, heq⟩
      cases lbl <;> simp at heq
  | cons c cs =>
      simp only [patternMatchesChars]
      constructor
      · intro hm
        cases hs : stripSfxChars (c :: cs) ('.' :: d) with
        | none => simp [hs] at hm
        | some lbl =>
            simp only [hs, Bool.and_eq_true, Bool.not_eq_true',
              List.isEmpty_eq_false_iff] at hm
            have hnodot : '.' ∉ lbl := by
              intro hd
              have hc := List.contains_iff_mem.mpr hd
              rw [hm.2] at hc
              cases hc
            exact ⟨lbl, hm.1, hnodot, (stripSfxChars_eq_some_iff _ _ _).mp hs⟩
      · rintro ⟨lbl, hne, hnodot, heq⟩
        have hs := (stripSfxChars_eq_some_iff (c :: cs) ('.' :: d) lbl).mpr heq
        simp [hs, hne, hnodot]

theorem patternMatchesChars_exact_iff (pat h : List Char)
    (hex : patternRankChars pat = .exact) :
    patternMatchesChars pat h = true ↔ h ≠ [] ∧ pat = h := by
  cases h with
  | nil => simp [patternMatchesChars]
  | cons c cs =>
      unfold patternMatchesChars
      split
      · simp [patternRankChars] at hex
      · simp [patternRankChars] at hex
      · simp

theorem wildcard_never_matches_apex (d : List Char) :
    patternMatchesChars ('*' :: '.' :: d) d = false := by
  rw [Bool.eq_false_iff]
  intro h
  rcases (patternMatchesChars_wildcard_iff d d).mp h with ⟨lbl, _, _, heq⟩
  have hlen := congrArg List.length heq
  simp at hlen
  omega

theorem wildcard_never_matches_empty_label (d : List Char) :
    patternMatchesChars ('*' :: '.' :: d) ('.' :: d) = false := by
  rw [Bool.eq_false_iff]
  intro h
  rcases (patternMatchesChars_wildcard_iff d ('.' :: d)).mp h with ⟨lbl, hne, _, heq⟩
  have hlen := congrArg List.length heq
  simp at hlen
  exact hne hlen

theorem wildcard_never_matches_no_dot_boundary (pfx d : List Char)
    (hlast : pfx.getLast? ≠ some '.') :
    patternMatchesChars ('*' :: '.' :: d) (pfx ++ d) = false := by
  rw [Bool.eq_false_iff]
  intro h
  rcases (patternMatchesChars_wildcard_iff d (pfx ++ d)).mp h with ⟨lbl, _, _, heq⟩
  have heq' : pfx ++ d = (lbl ++ ['.']) ++ d := by simpa [List.append_assoc] using heq
  have hpfx : pfx = lbl ++ ['.'] := List.append_cancel_right heq'
  apply hlast
  simp [hpfx]

theorem wildcard_never_matches_multi_label (l1 l2 d : List Char) :
    patternMatchesChars ('*' :: '.' :: d) (l1 ++ '.' :: l2 ++ '.' :: d) = false := by
  rw [Bool.eq_false_iff]
  intro h
  rcases (patternMatchesChars_wildcard_iff d _).mp h with ⟨lbl, _, hnodot, heq⟩
  have heq' : (l1 ++ '.' :: l2) ++ '.' :: d = lbl ++ '.' :: d := by
    simpa [List.append_assoc] using heq
  have hlbl : l1 ++ '.' :: l2 = lbl := List.append_cancel_right heq'
  apply hnodot
  rw [← hlbl]
  simp

private theorem dot_split_unique {l1 l2 d1 d2 : List Char}
    (h1 : '.' ∉ l1) (h2 : '.' ∉ l2)
    (heq : l1 ++ '.' :: d1 = l2 ++ '.' :: d2) :
    l1 = l2 ∧ d1 = d2 := by
  induction l1 generalizing l2 with
  | nil =>
      cases l2 with
      | nil =>
          simp only [List.nil_append, List.cons.injEq, true_and] at heq
          exact ⟨rfl, heq⟩
      | cons y ys =>
          simp only [List.nil_append, List.cons_append, List.cons.injEq] at heq
          exact absurd (by simp [← heq.1]) h2
  | cons x xs ih =>
      cases l2 with
      | nil =>
          simp only [List.cons_append, List.nil_append, List.cons.injEq] at heq
          exact absurd (by simp [heq.1]) h1
      | cons y ys =>
          simp only [List.cons_append, List.cons.injEq] at heq
          have ⟨hl, hd⟩ := ih (fun hm => h1 (List.mem_cons_of_mem _ hm))
            (fun hm => h2 (List.mem_cons_of_mem _ hm)) heq.2
          exact ⟨by rw [heq.1, hl], hd⟩

theorem wildcard_never_matches_trailing_extra (lbl d extra : List Char)
    (hnodot : '.' ∉ lbl) (hextra : extra ≠ []) :
    patternMatchesChars ('*' :: '.' :: d) (lbl ++ '.' :: (d ++ extra)) = false := by
  rw [Bool.eq_false_iff]
  intro h
  rcases (patternMatchesChars_wildcard_iff d _).mp h with ⟨l2, _, h2, heq⟩
  have ⟨_, hd⟩ := dot_split_unique hnodot h2 heq
  have hlen := congrArg List.length hd
  simp at hlen
  exact hextra hlen

/-- Two single-label wildcards matching the same hostname must have the exact
    same suffix. -/
theorem wildcard_match_unique_suffix (d1 d2 h : List Char)
    (h1 : patternMatchesChars ('*' :: '.' :: d1) h = true)
    (h2 : patternMatchesChars ('*' :: '.' :: d2) h = true) :
    d1 = d2 := by
  rcases (patternMatchesChars_wildcard_iff d1 h).mp h1 with ⟨l1, _, hn1, he1⟩
  rcases (patternMatchesChars_wildcard_iff d2 h).mp h2 with ⟨l2, _, hn2, he2⟩
  exact (dot_split_unique hn1 hn2 (he1.symm.trans he2)).2

/-- A deeper wildcard `*.sub.d` and a shallower wildcard `*.d` are disjoint:
    for a single label `x`, `x.sub.d` matches `*.sub.d` and does not match
    `*.d`. -/
theorem wildcard_deeper_excludes_shallower (x sub d : List Char)
    (hx : x ≠ []) (hxdot : '.' ∉ x) :
    patternMatchesChars ('*' :: '.' :: (sub ++ '.' :: d)) (x ++ '.' :: (sub ++ '.' :: d)) = true
      ∧ patternMatchesChars ('*' :: '.' :: d) (x ++ '.' :: (sub ++ '.' :: d)) = false := by
  constructor
  · exact (patternMatchesChars_wildcard_iff _ _).mpr ⟨x, hx, hxdot, rfl⟩
  · simpa [List.append_assoc] using wildcard_never_matches_multi_label x sub d

/-- Any two patterns of the same `NameRank` that both match `h` are equal. -/
theorem same_rank_match_same_pattern (p1 p2 h : String)
    (hr : patternRank p1 = patternRank p2)
    (h1 : patternMatches p1 h = true)
    (h2 : patternMatches p2 h = true) :
    p1 = p2 := by
  have hlist : p1.toList = p2.toList := by
    unfold patternRank at hr
    unfold patternMatches at h1 h2
    cases hr1 : patternRankChars p1.toList with
    | any =>
        rw [hr1] at hr
        have ha : ∀ p : List Char, patternRankChars p = .any → p = ['*'] := by
          intro p hp
          unfold patternRankChars at hp
          split at hp
          · rfl
          · simp at hp
          · simp at hp
        rw [ha p1.toList hr1, ha p2.toList hr.symm]
    | wildcard =>
        rw [hr1] at hr
        have hw : ∀ p : List Char, patternRankChars p = .wildcard →
            ∃ d, p = '*' :: '.' :: d := by
          intro p hp; unfold patternRankChars at hp
          split at hp
          · simp at hp
          · rename_i d; exact ⟨d, rfl⟩
          · simp at hp
        rcases hw p1.toList hr1 with ⟨d1, hd1⟩
        rcases hw p2.toList hr.symm with ⟨d2, hd2⟩
        rw [hd1] at h1 ⊢
        rw [hd2] at h2 ⊢
        rw [wildcard_match_unique_suffix d1 d2 h.toList h1 h2]
    | exact =>
        rw [hr1] at hr
        have e1 := ((patternMatchesChars_exact_iff p1.toList h.toList hr1).mp h1).2
        have e2 := ((patternMatchesChars_exact_iff p2.toList h.toList hr.symm).mp h2).2
        exact e1.trans e2.symm
  have := congrArg String.ofList hlist
  simpa [String.ofList_toList] using this

private theorem validHostname_no_star (cs : List Char)
    (hv : isValidHostnameChars cs = true) : '*' ∉ cs := by
  intro hmem
  have hdc := (isValidHostnameChars_properties cs hv).2.2.1 '*' hmem
  revert hdc
  decide

theorem parseHostnamePattern_roundtrip_and_wf (raw : String) (p : HostnamePattern)
    (hp : parseHostnamePattern raw = some p) :
    p.render = raw ∧ p.WellFormed := by
  unfold parseHostnamePattern at hp
  split at hp
  · rename_i hraw
    simp only [Option.some.injEq] at hp
    subst hp
    constructor
    · have := congrArg String.ofList hraw
      simpa [HostnamePattern.render, String.ofList_toList] using this.symm
    · unfold HostnamePattern.WellFormed HostnamePattern.render HostnamePattern.rank patternRank
      decide
  · rename_i sfx hraw
    split at hp
    · simp only [Option.some.injEq] at hp
      subst hp
      have htl : ("*." ++ String.ofList sfx).toList = '*' :: '.' :: sfx := by
        simp [String.toList_append, String.toList_ofList]
      constructor
      · unfold HostnamePattern.render
        have := congrArg String.ofList (htl.trans hraw.symm)
        rw [String.ofList_toList, String.ofList_toList] at this
        exact this
      · unfold HostnamePattern.WellFormed HostnamePattern.render HostnamePattern.rank patternRank
        rw [htl]
        rfl
    · simp at hp
  · rename_i cs hne1 hne2
    split at hp
    · rename_i hv
      simp only [Option.some.injEq] at hp
      subst hp
      refine ⟨rfl, ?_⟩
      unfold HostnamePattern.WellFormed HostnamePattern.render HostnamePattern.rank patternRank
      have hns := validHostname_no_star raw.toList hv
      unfold patternRankChars
      split
      · rename_i he; exact absurd (by simp [he]) hns
      · rename_i _ he; exact absurd (by simp [he]) hns
      · rfl
    · simp at hp

theorem parseHostnamePattern_rejects_nested_wildcard (d : String) :
    parseHostnamePattern ("*.*." ++ d) = none := by
  unfold parseHostnamePattern
  have htl : ("*.*." ++ d).toList = '*' :: '.' :: '*' :: '.' :: d.toList := by
    simp [String.toList_append]
  rw [htl]
  have hf : isValidHostnameChars ('*' :: '.' :: d.toList) = false := by
    rw [Bool.eq_false_iff]
    intro hv
    exact validHostname_no_star _ hv (by simp)
  simp [hf]

theorem compilePolicy_wellFormed (rules : List PolicyRule) :
    PolicyWellFormed (compilePolicy rules) := by
  intro r hr p hp
  unfold compilePolicy at hr
  rcases List.mem_map.mp hr with ⟨pr, _, rfl⟩
  unfold compileRule at hp
  dsimp only at hp
  rcases List.mem_filterMap.mp hp with ⟨raw, _, hparse⟩
  exact (parseHostnamePattern_roundtrip_and_wf raw p hparse).2

/-! ## Specificity order and stable sort -/

theorem matchRank_beats_irrefl (a : MatchRank) : a.beats a = false := by
  cases a with | mk n p => cases n <;> cases p <;> decide

theorem matchRank_le_refl (a : MatchRank) : a.le a = true := by
  simp [MatchRank.le, matchRank_beats_irrefl]

theorem matchRank_le_trans {a b c : MatchRank}
    (hab : a.le b = true) (hbc : b.le c = true) : a.le c = true := by
  cases a with | mk na pa =>
  cases b with | mk nb pb =>
  cases c with | mk nc pc =>
  cases na <;> cases pa <;> cases nb <;> cases pb <;> cases nc <;> cases pc <;>
    simp_all [MatchRank.le, MatchRank.beats, NameRank.toNat, PortRank.toNat]

theorem matchRank_le_total (a b : MatchRank) :
    a.le b = true ∨ b.le a = true := by
  cases a with | mk na pa =>
  cases b with | mk nb pb =>
  cases na <;> cases pa <;> cases nb <;> cases pb <;> decide

theorem matchRank_le_antisymm {a b : MatchRank}
    (hab : a.le b = true) (hba : b.le a = true) : a = b := by
  cases a with | mk na pa =>
  cases b with | mk nb pb =>
  cases na <;> cases pa <;> cases nb <;> cases pb <;>
    simp_all [MatchRank.le, MatchRank.beats, NameRank.toNat, PortRank.toNat]

theorem matchRank_precedence (p1 p2 : PortRank) (n : NameRank) :
    (MatchRank.mk .exact p1).beats (MatchRank.mk .wildcard p2) = true
      ∧ (MatchRank.mk .exact p1).beats (MatchRank.mk .any p2) = true
      ∧ (MatchRank.mk .wildcard p1).beats (MatchRank.mk .any p2) = true
      ∧ (MatchRank.mk n .named).beats (MatchRank.mk n .all) = true := by
  cases p1 <;> cases p2 <;> cases n <;> decide

private theorem matchRank_le_name_le {a b : MatchRank} (h : a.le b = true) :
    a.name.toNat ≤ b.name.toNat := by
  cases a with | mk na pa =>
  cases b with | mk nb pb =>
  cases na <;> cases pa <;> cases nb <;> cases pb <;>
    simp_all [MatchRank.le, MatchRank.beats, NameRank.toNat, PortRank.toNat]

private theorem insertRanked_perm (x : RankedRule) (xs : List RankedRule) :
    (insertRanked x xs).Perm (x :: xs) := by
  induction xs with
  | nil => exact List.Perm.refl _
  | cons y ys ih =>
      unfold insertRanked
      split
      · exact List.Perm.refl _
      · exact (ih.cons y).trans (List.Perm.swap x y ys)

theorem sortRanked_perm (xs : List RankedRule) :
    (sortRanked xs).Perm xs := by
  induction xs with
  | nil => exact List.Perm.refl _
  | cons x xs ih =>
      exact (insertRanked_perm x (sortRanked xs)).trans (ih.cons x)

theorem sortRanked_mem_iff (xs : List RankedRule) (r : RankedRule) :
    r ∈ sortRanked xs ↔ r ∈ xs :=
  (sortRanked_perm xs).mem_iff

private theorem insertRanked_pairwise (x : RankedRule) (xs : List RankedRule)
    (h : xs.Pairwise (fun a b => a.rank.le b.rank = true)) :
    (insertRanked x xs).Pairwise (fun a b => a.rank.le b.rank = true) := by
  induction xs with
  | nil => simp [insertRanked]
  | cons y ys ih =>
      rcases List.pairwise_cons.mp h with ⟨hy, hys⟩
      unfold insertRanked
      split
      · rename_i hxy
        refine List.pairwise_cons.mpr ⟨?_, h⟩
        intro z hz
        rcases List.mem_cons.mp hz with rfl | hzs
        · exact hxy
        · exact matchRank_le_trans hxy (hy z hzs)
      · rename_i hnxy
        have hyx : y.rank.le x.rank = true := by
          rcases matchRank_le_total x.rank y.rank with h1 | h2
          · exact absurd h1 hnxy
          · exact h2
        refine List.pairwise_cons.mpr ⟨?_, ih hys⟩
        intro z hz
        have hz' := (insertRanked_perm x ys).mem_iff.mp hz
        rcases List.mem_cons.mp hz' with rfl | hzs
        · exact hyx
        · exact hy z hzs

theorem sortRanked_sorted (xs : List RankedRule) :
    (sortRanked xs).Pairwise (fun a b => a.rank.le b.rank = true) := by
  induction xs with
  | nil => simp [sortRanked]
  | cons x xs ih => exact insertRanked_pairwise x (sortRanked xs) ih

private theorem insertRanked_filter_rank (x : RankedRule) (xs : List RankedRule)
    (rk : MatchRank) :
    (insertRanked x xs).filter (fun e => decide (e.rank = rk)) =
      (if x.rank = rk then [x] else []) ++ xs.filter (fun e => decide (e.rank = rk)) := by
  induction xs with
  | nil =>
      unfold insertRanked
      by_cases h : x.rank = rk <;> simp [h]
  | cons y ys ih =>
      unfold insertRanked
      split
      · by_cases hx : x.rank = rk <;> simp [hx]
      · rename_i hnxy
        by_cases hx : x.rank = rk
        · have hyne : y.rank ≠ rk := by
            intro hy
            apply hnxy
            rw [hx, hy]
            exact matchRank_le_refl rk
          simp [hyne, ih, hx]
        · by_cases hy : y.rank = rk <;> simp [hy, ih, hx]

/-- `sortRanked` is stable: within every `MatchRank`, entries keep their exact
    input order and multiplicity. -/
theorem sortRanked_stable (xs : List RankedRule) (rk : MatchRank) :
    (sortRanked xs).filter (fun e => decide (e.rank = rk)) =
      xs.filter (fun e => decide (e.rank = rk)) := by
  induction xs with
  | nil => rfl
  | cons x xs ih =>
      unfold sortRanked
      rw [insertRanked_filter_rank, ih]
      by_cases hx : x.rank = rk <;> simp [hx]

theorem sortRules_sorted (rules : List SniRule) :
    (sortRules rules).Pairwise (fun a b => (patternRank a.pattern).toNat ≤ (patternRank b.pattern).toNat) := by
  unfold sortRules
  have hs := sortRanked_sorted (rules.map fun r => ⟨r, ⟨patternRank r.pattern, .named⟩⟩)
  have hmem : ∀ e ∈ sortRanked (rules.map fun r => ⟨r, ⟨patternRank r.pattern, .named⟩⟩),
      e.rank = ⟨patternRank e.rule.pattern, .named⟩ := by
    intro e he
    rcases List.mem_map.mp ((sortRanked_mem_iff _ _).mp he) with ⟨r, _, rfl⟩
    rfl
  rw [List.pairwise_map]
  exact hs.imp_of_mem fun {a b} ha hb hab => by
    have hle := matchRank_le_name_le hab
    rw [hmem a ha, hmem b hb] at hle
    exact hle

theorem sortRules_perm (rules : List SniRule) :
    (sortRules rules).Perm rules := by
  unfold sortRules
  have hp := (sortRanked_perm (rules.map fun r => ⟨r, ⟨patternRank r.pattern, .named⟩⟩)).map
    RankedRule.rule
  simpa [List.map_map, Function.comp_def] using hp

/-! ## First-match-wins and specificity optimality -/

private theorem firstMatch_map_ranked (entries : List RankedRule) (h : String) :
    firstMatch (entries.map RankedRule.rule) h =
      (firstMatchRanked entries h).map RankedRule.rule := by
  induction entries with
  | nil => rfl
  | cons e es ih =>
      unfold firstMatch firstMatchRanked
      simp only [List.map_cons, List.find?_cons]
      cases patternMatches e.rule.pattern h
      · exact ih
      · rfl

theorem firstMatchRanked_most_specific (entries : List RankedRule) (h : String) (w : RankedRule)
    (hsorted : entries.Pairwise (fun a b => a.rank.le b.rank = true))
    (hfind : firstMatchRanked entries h = some w) :
    w ∈ entries
      ∧ patternMatches w.rule.pattern h = true
      ∧ ∀ r ∈ entries, patternMatches r.rule.pattern h = true →
          w.rank.le r.rank = true ∧ r.rank.beats w.rank = false := by
  induction entries with
  | nil => simp [firstMatchRanked] at hfind
  | cons e es ih =>
      rcases List.pairwise_cons.mp hsorted with ⟨he, hes⟩
      unfold firstMatchRanked at hfind
      simp only [List.find?_cons] at hfind
      cases hm : patternMatches e.rule.pattern h with
      | true =>
          simp only [hm, Option.some.injEq] at hfind
          subst hfind
          refine ⟨List.mem_cons_self, hm, ?_⟩
          intro r hr _
          have hle : e.rank.le r.rank = true := by
            rcases List.mem_cons.mp hr with rfl | hrs
            · exact matchRank_le_refl _
            · exact he r hrs
          exact ⟨hle, by simpa [MatchRank.le] using hle⟩
      | false =>
          simp only [hm] at hfind
          rcases ih hes hfind with ⟨hwm, hwp, hbest⟩
          refine ⟨List.mem_cons_of_mem _ hwm, hwp, ?_⟩
          intro r hr hrm
          rcases List.mem_cons.mp hr with rfl | hrs
          · simp [hm] at hrm
          · exact hbest r hrs hrm

theorem firstMatchRanked_none_iff (entries : List RankedRule) (h : String) :
    firstMatchRanked entries h = none ↔
      ∀ r ∈ entries, patternMatches r.rule.pattern h = false := by
  unfold firstMatchRanked
  simp [List.find?_eq_none]

theorem firstMatch_sortRules_most_specific (rules : List SniRule) (h : String) (w : SniRule)
    (hfind : firstMatch (sortRules rules) h = some w) :
    w ∈ rules
      ∧ patternMatches w.pattern h = true
      ∧ ∀ r ∈ rules, patternMatches r.pattern h = true →
          (patternRank w.pattern).toNat ≤ (patternRank r.pattern).toNat := by
  let tagged := rules.map fun r => (⟨r, ⟨patternRank r.pattern, .named⟩⟩ : RankedRule)
  have hmap : firstMatch (sortRules rules) h =
      (firstMatchRanked (sortRanked tagged) h).map RankedRule.rule :=
    firstMatch_map_ranked (sortRanked tagged) h
  rw [hmap] at hfind
  cases hfr : firstMatchRanked (sortRanked tagged) h with
  | none => simp [hfr] at hfind
  | some wr =>
      simp only [hfr, Option.map_some, Option.some.injEq] at hfind
      subst hfind
      rcases firstMatchRanked_most_specific (sortRanked tagged) h wr
        (sortRanked_sorted tagged) hfr with ⟨hwm, hwp, hbest⟩
      rcases List.mem_map.mp ((sortRanked_mem_iff tagged wr).mp hwm) with ⟨rw0, hrw0, rfl⟩
      refine ⟨hrw0, hwp, ?_⟩
      intro r hr hrm
      have hrt : (⟨r, ⟨patternRank r.pattern, .named⟩⟩ : RankedRule) ∈ sortRanked tagged :=
        (sortRanked_mem_iff tagged _).mpr (List.mem_map_of_mem hr)
      have hle := (hbest _ hrt hrm).1
      cases ha : patternRank rw0.pattern <;> cases hb : patternRank r.pattern <;>
        simp_all [MatchRank.le, MatchRank.beats, NameRank.toNat, PortRank.toNat]

theorem sniRules_most_specific (policy : List CompiledRule) (port : Nat) (h : String) :
    (∀ e ∈ rankedEntries policy port, patternMatches e.rule.pattern h = false)
      ∧ evalFirstMatch (sniRules policy port) h = .denied
    ∨ ∃ w ∈ rankedEntries policy port,
        patternMatches w.rule.pattern h = true
          ∧ firstMatch (sniRules policy port) h = some w.rule
          ∧ evalFirstMatch (sniRules policy port) h = modeToVerdict w.rule.mode
          ∧ ∀ e ∈ rankedEntries policy port, patternMatches e.rule.pattern h = true →
              w.rank.le e.rank = true ∧ e.rank.beats w.rank = false := by
  have hmap := firstMatch_map_ranked (sortRanked (rankedEntries policy port)) h
  cases hfr : firstMatchRanked (sortRanked (rankedEntries policy port)) h with
  | none =>
      left
      have hnone := (firstMatchRanked_none_iff _ h).mp hfr
      refine ⟨fun e he => hnone e ((sortRanked_mem_iff _ _).mpr he), ?_⟩
      unfold evalFirstMatch sniRules
      rw [hmap, hfr]
      rfl
  | some w =>
      right
      rcases firstMatchRanked_most_specific _ h w (sortRanked_sorted _) hfr with ⟨hwm, hwp, hbest⟩
      refine ⟨w, (sortRanked_mem_iff _ _).mp hwm, hwp, ?_, ?_, ?_⟩
      · unfold sniRules; rw [hmap, hfr]; rfl
      · unfold evalFirstMatch sniRules; rw [hmap, hfr]; rfl
      · intro e he hem
        exact hbest e ((sortRanked_mem_iff _ _).mpr he) hem

theorem sniRules_ignores_http (policy : List CompiledRule) (port : Nat) :
    sniRules policy port =
      sniRules (policy.filter fun r => decide (r.proto ≠ .http)) port := by
  have hre : rankedEntries policy port =
      rankedEntries (policy.filter fun r => decide (r.proto ≠ .http)) port := by
    induction policy with
    | nil => rfl
    | cons r rs ih =>
        unfold rankedEntries at ih ⊢
        by_cases h : r.proto = .http
        · have hempty : ruleRankedEntries port r = [] := by
            unfold ruleRankedEntries
            simp [h, Protocol.sniMode?]
          simp [h, hempty, ih]
        · simp [h, ih]
  unfold sniRules
  rw [hre]

theorem http_only_policy_denies_tls (policy : List CompiledRule) (port : Nat)
    (sni : Option String) (honly : ∀ r ∈ policy, r.proto = .http) :
    sniRules policy port = []
      ∧ tlsVerdict (some (sniRules policy port)) sni = .denied := by
  have hfilt : policy.filter (fun r => decide (r.proto ≠ .http)) = [] := by
    rw [List.filter_eq_nil_iff]
    intro r hr
    simp [honly r hr]
  have hempty : sniRules policy port = [] := by
    rw [sniRules_ignores_http, hfilt]
    rfl
  refine ⟨hempty, ?_⟩
  rw [hempty]
  cases sni with
  | none => rfl
  | some raw =>
      simp only [tlsVerdict]
      cases normalizeHostname raw <;> rfl

theorem sniRules_sorted_by_name_rank (policy : List CompiledRule) (port : Nat)
    (hwf : PolicyWellFormed policy) :
    (sniRules policy port).Pairwise
      (fun a b => (patternRank a.pattern).toNat ≤ (patternRank b.pattern).toNat) := by
  unfold sniRules
  have hs := sortRanked_sorted (rankedEntries policy port)
  have hname : ∀ e ∈ sortRanked (rankedEntries policy port),
      e.rank.name = patternRank e.rule.pattern := by
    intro e he
    have he' := (sortRanked_mem_iff _ _).mp he
    unfold rankedEntries at he'
    rcases List.mem_flatMap.mp he' with ⟨r, hr, hre⟩
    unfold ruleRankedEntries at hre
    split at hre
    · cases hm : r.proto.sniMode? with
      | none => simp [hm] at hre
      | some mode =>
          simp only [hm] at hre
          rcases List.mem_map.mp hre with ⟨p, hp, rfl⟩
          exact (hwf r hr p hp).symm
    · simp at hre
  rw [List.pairwise_map]
  exact hs.imp_of_mem fun {a b} ha hb hab => by
    rw [← hname a ha, ← hname b hb]
    exact matchRank_le_name_le hab

private theorem noAdmissionTie_iff_pairwise (policy : List CompiledRule) :
    noAdmissionTie policy = true ↔
      policy.Pairwise (fun a b => rulesTie a b = false) := by
  induction policy with
  | nil => simp [noAdmissionTie]
  | cons r rs ih =>
      simp [noAdmissionTie, List.pairwise_cons, ih]

private theorem rulesTie_of_shared_entry {r1 r2 : CompiledRule} {port : Nat}
    {e1 e2 : RankedRule}
    (he1 : e1 ∈ ruleRankedEntries port r1)
    (he2 : e2 ∈ ruleRankedEntries port r2)
    (hpat : e1.rule.pattern = e2.rule.pattern)
    (hport : e1.rank.port = e2.rank.port) :
    rulesTie r1 r2 = true := by
  unfold ruleRankedEntries at he1 he2
  split at he1
  · rename_i hm1
    split at he2
    · rename_i hm2
      cases hs1 : r1.proto.sniMode? with
      | none => simp [hs1] at he1
      | some m1 =>
          cases hs2 : r2.proto.sniMode? with
          | none => simp [hs2] at he2
          | some m2 =>
              simp only [hs1] at he1
              simp only [hs2] at he2
              rcases List.mem_map.mp he1 with ⟨p1, hp1, rfl⟩
              rcases List.mem_map.mp he2 with ⟨p2, hp2, rfl⟩
              dsimp only at hpat hport
              unfold rulesTie
              simp only [List.any_eq_true, Bool.and_eq_true, decide_eq_true_eq,
                List.contains_iff_mem]
              refine ⟨p1, hp1, p2, hp2, hpat, ?_⟩
              unfold CompiledRule.portRank at hport
              unfold CompiledRule.matchesPort at hm1 hm2
              unfold CompiledRule.portKeys
              cases ha1 : r1.anyPort <;> cases ha2 : r2.anyPort
              · simp only [ha1, Bool.false_or, List.contains_iff_mem] at hm1
                simp only [ha2, Bool.false_or, List.contains_iff_mem] at hm2
                exact ⟨.number port, by simp [hm1], by simp [hm2]⟩
              · simp [ha1, ha2] at hport
              · simp [ha1, ha2] at hport
              · exact ⟨.all, by simp, by simp⟩
    · simp at he2
  · simp at he1

private theorem same_rule_entry_mode {r : CompiledRule} {port : Nat}
    {e1 e2 : RankedRule}
    (he1 : e1 ∈ ruleRankedEntries port r)
    (he2 : e2 ∈ ruleRankedEntries port r) :
    e1.rule.mode = e2.rule.mode := by
  unfold ruleRankedEntries at he1 he2
  split at he1
  · rename_i hm
    simp only [hm, ↓reduceIte] at he2
    cases hs : r.proto.sniMode? with
    | none => simp [hs] at he1
    | some m =>
        simp only [hs] at he1 he2
        rcases List.mem_map.mp he1 with ⟨_, _, rfl⟩
        rcases List.mem_map.mp he2 with ⟨_, _, rfl⟩
        rfl
  · simp at he1

private theorem rankedEntries_no_tie_same_rule
    (policy : List CompiledRule) (port : Nat) (h : String)
    (hwf : PolicyWellFormed policy)
    (hnotie : policy.Pairwise (fun a b => rulesTie a b = false))
    {e1 e2 : RankedRule}
    (he1 : e1 ∈ rankedEntries policy port)
    (he2 : e2 ∈ rankedEntries policy port)
    (hr : e1.rank = e2.rank)
    (hm1 : patternMatches e1.rule.pattern h = true)
    (hm2 : patternMatches e2.rule.pattern h = true) :
    e1.rule = e2.rule := by
  have hname : ∀ e ∈ rankedEntries policy port, e.rank.name = patternRank e.rule.pattern := by
    intro e he
    rcases List.mem_flatMap.mp he with ⟨r, hrm, hre⟩
    unfold ruleRankedEntries at hre
    split at hre
    · cases hs : r.proto.sniMode? with
      | none => simp [hs] at hre
      | some m =>
          simp only [hs] at hre
          rcases List.mem_map.mp hre with ⟨p, hp, rfl⟩
          exact (hwf r hrm p hp).symm
    · simp at hre
  have hpat : e1.rule.pattern = e2.rule.pattern := by
    apply same_rank_match_same_pattern _ _ h _ hm1 hm2
    rw [← hname e1 he1, ← hname e2 he2, hr]
  have hport : e1.rank.port = e2.rank.port := congrArg MatchRank.port hr
  have hmode : e1.rule.mode = e2.rule.mode := by
    clear hwf hname hr hm1 hm2
    induction policy with
    | nil => simp [rankedEntries] at he1
    | cons r rs ih =>
        rcases List.pairwise_cons.mp hnotie with ⟨hd, htl⟩
        unfold rankedEntries at he1 he2
        simp only [List.flatMap_cons, List.mem_append] at he1 he2
        rcases he1 with h1 | h1 <;> rcases he2 with h2 | h2
        · exact same_rule_entry_mode h1 h2
        · rcases List.mem_flatMap.mp h2 with ⟨r2, hr2, h2'⟩
          have ht := rulesTie_of_shared_entry h1 h2' hpat hport
          have hf := hd r2 hr2
          simp [ht] at hf
        · rcases List.mem_flatMap.mp h1 with ⟨r1, hr1, h1'⟩
          have ht := rulesTie_of_shared_entry h2 h1' hpat.symm hport.symm
          have hf := hd r1 hr1
          simp [ht] at hf
        · exact ih htl h1 h2
  cases e1 with | mk ru1 _ =>
  cases e2 with | mk ru2 _ =>
  cases ru1; cases ru2
  simp_all

/-- Under `noAdmissionTie` and `PolicyWellFormed`, `sniRules` yields the exact
    same first matching `SniRule` and verdict for every permutation of the
    policy rules (rules are an unordered set). -/
theorem sniRules_perm_invariant (p1 p2 : List CompiledRule) (port : Nat) (h : String)
    (hwf : PolicyWellFormed p1)
    (hnotie : noAdmissionTie p1 = true)
    (hperm : p1.Perm p2) :
    firstMatch (sniRules p1 port) h = firstMatch (sniRules p2 port) h
      ∧ evalFirstMatch (sniRules p1 port) h = evalFirstMatch (sniRules p2 port) h := by
  have hmem_iff : ∀ e, e ∈ rankedEntries p2 port ↔ e ∈ rankedEntries p1 port := by
    intro e
    unfold rankedEntries
    simp only [List.mem_flatMap]
    constructor <;> rintro ⟨r, hr, he⟩
    · exact ⟨r, hperm.mem_iff.mpr hr, he⟩
    · exact ⟨r, hperm.mem_iff.mp hr, he⟩
  have hfm : firstMatch (sniRules p1 port) h = firstMatch (sniRules p2 port) h := by
    rcases sniRules_most_specific p1 port h with ⟨hn1, _⟩ | ⟨w1, hw1, hm1, hf1, _, hb1⟩
    · rcases sniRules_most_specific p2 port h with ⟨hn2, _⟩ | ⟨w2, hw2, hm2, _, _, _⟩
      · have z1 : firstMatch (sniRules p1 port) h = none := by
          unfold sniRules
          rw [firstMatch_map_ranked, (firstMatchRanked_none_iff _ h).mpr
            (fun e he => hn1 e ((sortRanked_mem_iff _ _).mp he))]
          rfl
        have z2 : firstMatch (sniRules p2 port) h = none := by
          unfold sniRules
          rw [firstMatch_map_ranked, (firstMatchRanked_none_iff _ h).mpr
            (fun e he => hn2 e ((sortRanked_mem_iff _ _).mp he))]
          rfl
        rw [z1, z2]
      · have := hn1 w2 ((hmem_iff w2).mp hw2)
        simp [hm2] at this
    · rcases sniRules_most_specific p2 port h with ⟨hn2, _⟩ | ⟨w2, hw2, hm2, hf2, _, hb2⟩
      · have := hn2 w1 ((hmem_iff w1).mpr hw1)
        simp [hm1] at this
      · have hw2' := (hmem_iff w2).mp hw2
        have hw1' := (hmem_iff w1).mpr hw1
        have hle1 := (hb1 w2 hw2' hm2).1
        have hle2 := (hb2 w1 hw1' hm1).1
        have hreq := matchRank_le_antisymm hle1 hle2
        have hrule := rankedEntries_no_tie_same_rule p1 port h hwf
          ((noAdmissionTie_iff_pairwise p1).mp hnotie) hw1 hw2' hreq hm1 hm2
        rw [hf1, hf2, hrule]
  exact ⟨hfm, by unfold evalFirstMatch; rw [hfm]⟩

/-- A more-specific matching `mitm` rule always prevents a less-specific
    matching `passthrough` rule from winning in `sniRules`. -/
theorem sniRules_more_specific_mitm_blocks_passthrough
    (policy : List CompiledRule) (port : Nat) (h : String) (m : RankedRule)
    (hm_in : m ∈ rankedEntries policy port)
    (hm_match : patternMatches m.rule.pattern h = true)
    (hm_beats : ∀ p ∈ rankedEntries policy port,
        p.rule.mode = sniModePassthrough →
        patternMatches p.rule.pattern h = true →
        m.rank.beats p.rank = true) :
    evalFirstMatch (sniRules policy port) h ≠ .passthrough := by
  rcases sniRules_most_specific policy port h with ⟨_, hd⟩ | ⟨w, hw, hwm, _, hev, hbest⟩
  · simp [hd]
  · rw [hev]
    intro hpt
    have hmode : w.rule.mode = sniModePassthrough := by
      unfold modeToVerdict at hpt
      split at hpt
      · simp at hpt
      · split at hpt
        · assumption
        · simp at hpt
    have h1 := hm_beats w hw hmode hwm
    have h2 := (hbest m hm_in hm_match).2
    simp [h1] at h2

/-! ## Fail-closed verdict theorems -/

theorem tlsVerdict_none_policy (sni : Option String) :
    tlsVerdict none sni = .denied := by
  cases sni <;> rfl

theorem tlsVerdict_none_sni (policy : Option (List SniRule)) :
    tlsVerdict policy none = .denied := by
  cases policy <;> rfl

theorem tlsVerdict_empty_sni (policy : Option (List SniRule)) :
    tlsVerdict policy (some "") = .denied := by
  cases policy with
  | none => rfl
  | some _ =>
      have h : normalizeHostname "" = none := by decide
      simp [tlsVerdict, h]

theorem tlsVerdict_dot_sni (policy : Option (List SniRule)) :
    tlsVerdict policy (some ".") = .denied := by
  cases policy with
  | none => rfl
  | some _ =>
      have h : normalizeHostname "." = none := by decide
      simp [tlsVerdict, h]

theorem tlsVerdict_invalid_sni (policy : Option (List SniRule)) (raw : String)
    (hinv : normalizeHostname raw = none) :
    tlsVerdict policy (some raw) = .denied := by
  cases policy with
  | none => rfl
  | some _ => simp [tlsVerdict, hinv]

theorem tlsVerdict_empty_rules (sni : Option String) :
    tlsVerdict (some []) sni = .denied := by
  cases sni with
  | none => rfl
  | some raw =>
      simp only [tlsVerdict]
      cases normalizeHostname raw <;> rfl

theorem evalFirstMatch_unmatched_denied (rules : List SniRule) (h : String)
    (hnone : ∀ r ∈ rules, patternMatches r.pattern h = false) :
    evalFirstMatch rules h = .denied := by
  unfold evalFirstMatch firstMatch
  have hf : rules.find? (fun r => patternMatches r.pattern h) = none := by
    simp [List.find?_eq_none]
    exact hnone
  rw [hf]

theorem evalFirstMatch_unknown_mode_denied (rules : List SniRule) (h : String) (r : SniRule)
    (hfind : firstMatch rules h = some r)
    (hnm : r.mode ≠ sniModeMitm) (hnp : r.mode ≠ sniModePassthrough) :
    evalFirstMatch rules h = .denied := by
  simp [evalFirstMatch, hfind, modeToVerdict, hnm, hnp]

theorem tlsVerdict_passthrough_iff (policy : Option (List SniRule)) (sni : Option String) :
    tlsVerdict policy sni = .passthrough ↔
      ∃ rules raw h r,
        policy = some rules
          ∧ sni = some raw
          ∧ normalizeHostname raw = some h
          ∧ firstMatch rules h = some r
          ∧ r ∈ rules
          ∧ patternMatches r.pattern h = true
          ∧ r.mode = sniModePassthrough := by
  constructor
  · intro hv
    cases policy with
    | none => simp [tlsVerdict] at hv
    | some rules =>
        cases sni with
        | none => simp [tlsVerdict] at hv
        | some raw =>
            unfold tlsVerdict at hv
            cases hn : normalizeHostname raw with
            | none => simp [hn] at hv
            | some h =>
                simp only [hn, evalFirstMatch] at hv
                cases hf : firstMatch rules h with
                | none => simp [hf] at hv
                | some r =>
                    simp only [hf, modeToVerdict] at hv
                    have hmode : r.mode = sniModePassthrough := by
                      split at hv
                      · simp at hv
                      · split at hv
                        · assumption
                        · simp at hv
                    have hmem : r ∈ rules := List.mem_of_find?_eq_some hf
                    have hpm : patternMatches r.pattern h = true :=
                      List.find?_some (p := fun (r : SniRule) => patternMatches r.pattern h) hf
                    exact ⟨rules, raw, h, r, rfl, rfl, hn, hf, hmem, hpm, hmode⟩
  · rintro ⟨rules, raw, h, r, rfl, rfl, hn, hf, _, _, hmode⟩
    have hne : sniModePassthrough ≠ sniModeMitm := by decide
    simp [tlsVerdict, hn, evalFirstMatch, hf, modeToVerdict, hmode, hne]

theorem tlsVerdict_never_cleartext (policy : Option (List SniRule)) (sni : Option String) :
    tlsVerdict policy sni ≠ .cleartext := by
  cases policy with
  | none => simp [tlsVerdict]
  | some rules =>
      cases sni with
      | none => simp [tlsVerdict]
      | some raw =>
          simp only [tlsVerdict]
          cases normalizeHostname raw with
          | none => simp
          | some h =>
              simp only [evalFirstMatch]
              cases firstMatch rules h with
              | none => simp
              | some r =>
                  simp only [modeToVerdict]
                  split
                  · simp
                  · split <;> simp

theorem transportVerdict_unknown_denied (t : String)
    (h1 : t ≠ transportTls) (h2 : t ≠ transportRawBuffer) :
    transportVerdict (some t) = some .denied := by
  simp [transportVerdict, h1, h2]

theorem connectionVerdict_tls_only_mitm_or_passthrough
    (transport : Option String) (policy : Option (List SniRule)) (sni : Option String)
    (h : connectionVerdict transport policy sni = .mitm ∨
         connectionVerdict transport policy sni = .passthrough) :
    transport = some transportTls := by
  cases transport with
  | none => simp [connectionVerdict, transportVerdict] at h
  | some t =>
      by_cases ht : t = transportTls
      · simp [ht]
      · simp only [connectionVerdict, transportVerdict, ht, ↓reduceIte] at h
        by_cases hr : t = transportRawBuffer <;> simp [hr] at h

/-! ## `EgressPolicyStore` lifecycle proofs -/

private theorem storeLookup_none_not_mem_keys {es : List StoreEntry} {k : UInt64}
    (h : storeLookup es k = none) : k ∉ es.map StoreEntry.key := by
  induction es with
  | nil => simp
  | cons e rest ih =>
      unfold storeLookup at h
      split at h
      · simp at h
      · rename_i hne
        simp [Ne.symm hne, ih h]

private theorem storeLookup_remove_ne (es : List StoreEntry) {k k' : UInt64} (hne : k' ≠ k) :
    storeLookup (storeRemove es k) k' = storeLookup es k' := by
  induction es with
  | nil => rfl
  | cons e rest ih =>
      unfold storeRemove at ih ⊢
      by_cases he : e.key = k
      · have hd : decide (e.key ≠ k) = false := by simp [he]
        have he' : e.key ≠ k' := by rw [he]; exact Ne.symm hne
        rw [List.filter_cons, hd]
        simp only [Bool.false_eq_true, ↓reduceIte, storeLookup, he', ih]
      · have hd : decide (e.key ≠ k) = true := by simp [he]
        rw [List.filter_cons, hd]
        simp only [↓reduceIte, storeLookup, ih]

private theorem storeLookup_remove_self (es : List StoreEntry) (k : UInt64) :
    storeLookup (storeRemove es k) k = none := by
  induction es with
  | nil => rfl
  | cons e rest ih =>
      unfold storeRemove at ih ⊢
      by_cases he : e.key = k
      · have hd : decide (e.key ≠ k) = false := by simp [he]
        rw [List.filter_cons, hd]
        simpa only [Bool.false_eq_true, ↓reduceIte] using ih
      · have hd : decide (e.key ≠ k) = true := by simp [he]
        rw [List.filter_cons, hd]
        simp only [↓reduceIte, storeLookup, he, ih]

private theorem storeRemove_nodup {es : List StoreEntry} (k : UInt64)
    (h : (es.map StoreEntry.key).Nodup) :
    ((storeRemove es k).map StoreEntry.key).Nodup := by
  unfold storeRemove
  exact ((List.filter_sublist).map StoreEntry.key).nodup h

private theorem storeRemove_length_of_some {es : List StoreEntry} {k : UInt64}
    (hnd : (es.map StoreEntry.key).Nodup)
    (hsome : (storeLookup es k).isSome = true) :
    (storeRemove es k).length = es.length - 1 := by
  induction es with
  | nil => simp [storeLookup] at hsome
  | cons e rest ih =>
      simp only [List.map_cons, List.nodup_cons] at hnd
      unfold storeRemove
      by_cases he : e.key = k
      · have hkeep : rest.filter (fun x => decide (x.key ≠ k)) = rest := by
          rw [List.filter_eq_self]
          intro x hx
          simp only [decide_eq_true_eq]
          intro hxk
          exact hnd.1 (by rw [he, ← hxk]; exact List.mem_map_of_mem hx)
        have hd : decide (e.key ≠ k) = false := by simp [he]
        rw [List.filter_cons, hd, hkeep]
        simp
      · have hsome' : (storeLookup rest k).isSome = true := by
          simpa [storeLookup, he] using hsome
        have hlen_pos : 0 < rest.length := by
          cases rest with
          | nil => simp [storeLookup] at hsome'
          | cons _ _ => simp
        have hrec := ih hnd.2 hsome'
        unfold storeRemove at hrec
        have hd : decide (e.key ≠ k) = true := by simp [he]
        rw [List.filter_cons, hd]
        simp only [↓reduceIte, List.length_cons, hrec]
        omega

private theorem streamLookup_some_mem {Sid : Type} [DecidableEq Sid]
    {bs : List (StreamBinding Sid)} {sid : Sid} {k : UInt64} {p : List SniRule}
    (h : streamLookup bs sid = some (k, p)) : ⟨sid, k, p⟩ ∈ bs := by
  induction bs with
  | nil => simp [streamLookup] at h
  | cons b rest ih =>
      unfold streamLookup at h
      split at h
      · rename_i hs
        simp only [Option.some.injEq, Prod.mk.injEq] at h
        cases b; simp_all
      · exact List.mem_cons_of_mem _ (ih h)

private theorem streamLookup_none_not_mem {Sid : Type} [DecidableEq Sid]
    {bs : List (StreamBinding Sid)} {sid : Sid}
    (h : streamLookup bs sid = none) : sid ∉ bs.map StreamBinding.sid := by
  induction bs with
  | nil => simp
  | cons b rest ih =>
      unfold streamLookup at h
      split at h
      · simp at h
      · rename_i hne
        simp [Ne.symm hne, ih h]

private theorem streamRemove_not_mem {Sid : Type} [DecidableEq Sid]
    (bs : List (StreamBinding Sid)) (sid : Sid) :
    sid ∉ (streamRemove bs sid).map StreamBinding.sid := by
  unfold streamRemove
  simp [List.mem_filter]

private theorem streamLookup_remove_self {Sid : Type} [DecidableEq Sid]
    (bs : List (StreamBinding Sid)) (sid : Sid) :
    streamLookup (streamRemove bs sid) sid = none := by
  induction bs with
  | nil => rfl
  | cons b rest ih =>
      unfold streamRemove at ih ⊢
      by_cases hb : b.sid = sid
      · have hd : decide (b.sid ≠ sid) = false := by simp [hb]
        rw [List.filter_cons, hd]
        simpa only [Bool.false_eq_true, ↓reduceIte] using ih
      · have hd : decide (b.sid ≠ sid) = true := by simp [hb]
        rw [List.filter_cons, hd]
        simp only [↓reduceIte, streamLookup, hb, ih]

private theorem streamRemove_nodup {Sid : Type} [DecidableEq Sid]
    {bs : List (StreamBinding Sid)} (sid : Sid)
    (h : (bs.map StreamBinding.sid).Nodup) :
    ((streamRemove bs sid).map StreamBinding.sid).Nodup := by
  unfold streamRemove
  exact ((List.filter_sublist).map StreamBinding.sid).nodup h

private theorem holderCount_eq_zero_iff {Sid : Type}
    (bs : List (StreamBinding Sid)) (k : UInt64) :
    holderCount bs k = 0 ↔ ∀ b ∈ bs, b.key ≠ k := by
  unfold holderCount
  simp [List.length_eq_zero_iff, List.filter_eq_nil_iff]

private theorem holderCount_pos_of_mem {Sid : Type}
    {bs : List (StreamBinding Sid)} {b : StreamBinding Sid} (hb : b ∈ bs) :
    1 ≤ holderCount bs b.key := by
  by_cases h : holderCount bs b.key = 0
  · exact absurd rfl ((holderCount_eq_zero_iff bs b.key).mp h b hb)
  · omega

private theorem holderCount_remove_ne {Sid : Type} [DecidableEq Sid]
    {bs : List (StreamBinding Sid)} {sid : Sid} {k k' : UInt64} {p : List SniRule}
    (hnd : (bs.map StreamBinding.sid).Nodup)
    (hl : streamLookup bs sid = some (k, p))
    (hne : k' ≠ k) :
    holderCount (streamRemove bs sid) k' = holderCount bs k' := by
  have hmem := streamLookup_some_mem hl
  have hfilt : (streamRemove bs sid).filter (fun b => decide (b.key = k')) =
      bs.filter (fun b => decide (b.key = k')) := by
    unfold streamRemove
    rw [List.filter_filter]
    apply List.filter_congr
    intro b hb
    by_cases hbk : b.key = k'
    · have hbs : b.sid ≠ sid := by
        intro hs
        -- By nodup of sids, b must equal ⟨sid, k, p⟩, contradicting k' ≠ k.
        have huniq : ∀ {xs : List (StreamBinding Sid)} {x y : StreamBinding Sid},
            (xs.map StreamBinding.sid).Nodup → x ∈ xs → y ∈ xs → x.sid = y.sid → x = y := by
          intro xs x y hnd' hx hy hxy
          induction xs with
          | nil => simp at hx
          | cons z zs ih =>
              simp only [List.map_cons, List.nodup_cons] at hnd'
              rcases List.mem_cons.mp hx with rfl | hxz <;>
                rcases List.mem_cons.mp hy with rfl | hyz
              · rfl
              · exact absurd (by rw [hxy]; exact List.mem_map_of_mem hyz) hnd'.1
              · exact absurd (by rw [← hxy]; exact List.mem_map_of_mem hxz) hnd'.1
              · exact ih hnd'.2 hxz hyz
        have heq := huniq hnd hb hmem hs
        rw [heq] at hbk
        exact hne hbk.symm
      simp [hbk, hbs]
    · simp [hbk]
  unfold holderCount
  rw [hfilt]

private theorem holderCount_cons_ge {Sid : Type}
    (b : StreamBinding Sid) (bs : List (StreamBinding Sid)) (k : UInt64) :
    holderCount bs k ≤ holderCount (b :: bs) k := by
  unfold holderCount
  by_cases h : b.key = k <;> simp [h]

private theorem releaseStream_inv {Sid : Type} [DecidableEq Sid]
    {s : StoreState Sid} (hinv : StoreInv s) (sid : Sid) :
    StoreInv (releaseStream s sid).1 := by
  unfold releaseStream
  cases hl : streamLookup s.streams sid with
  | none => exact hinv
  | some kp =>
      rcases kp with ⟨k, p⟩
      dsimp only
      have hb_mem := streamLookup_some_mem hl
      have hbacked := hinv.streamsBacked ⟨sid, k, p⟩ hb_mem
      have hsome : (storeLookup s.entries k).isSome = true := by simp [hbacked]
      by_cases hz : holderCount (streamRemove s.streams sid) k = 0
      · simp only [hsome, hz, beq_self_eq_true, Bool.and_self, ↓reduceIte]
        refine ⟨storeRemove_nodup k hinv.entriesNodup,
                streamRemove_nodup sid hinv.streamsNodup, ?_, ?_, ?_⟩
        · intro b hb
          have hbk : b.key ≠ k := (holderCount_eq_zero_iff _ k).mp hz b hb
          have hb_orig : b ∈ s.streams := (List.mem_filter.mp hb).1
          rw [storeLookup_remove_ne s.entries hbk]
          exact hinv.streamsBacked b hb_orig
        · intro e he
          have ⟨he_orig, hek⟩ := List.mem_filter.mp he
          simp only [decide_eq_true_eq] at hek
          rw [holderCount_remove_ne hinv.streamsNodup hl hek]
          exact hinv.entriesHeld e he_orig
        · rw [hinv.gaugeEq, storeRemove_length_of_some hinv.entriesNodup hsome]
      · simp only [hsome, Bool.true_and, beq_iff_eq, hz, ↓reduceIte]
        refine ⟨hinv.entriesNodup, streamRemove_nodup sid hinv.streamsNodup, ?_, ?_, hinv.gaugeEq⟩
        · intro b hb
          exact hinv.streamsBacked b (List.mem_filter.mp hb).1
        · intro e he
          by_cases hek : e.key = k
          · dsimp only; rw [hek]; omega
          · rw [holderCount_remove_ne hinv.streamsNodup hl hek]
            exact hinv.entriesHeld e he

private theorem releaseStream_sid_absent {Sid : Type} [DecidableEq Sid]
    (s : StoreState Sid) (sid : Sid) :
    sid ∉ (releaseStream s sid).1.streams.map StreamBinding.sid := by
  unfold releaseStream
  cases hl : streamLookup s.streams sid with
  | none => exact streamLookup_none_not_mem hl
  | some kp =>
      rcases kp with ⟨k, p⟩
      dsimp only
      split <;> exact streamRemove_not_mem s.streams sid

private theorem releaseStream_lookup_none {Sid : Type} [DecidableEq Sid]
    (s : StoreState Sid) (sid : Sid) (k : UInt64)
    (hnone : storeLookup s.entries k = none) :
    storeLookup (releaseStream s sid).1.entries k = none := by
  unfold releaseStream
  cases streamLookup s.streams sid with
  | none => exact hnone
  | some kp =>
      rcases kp with ⟨oldK, _⟩
      dsimp only
      split
      · by_cases heq : k = oldK
        · subst heq; exact storeLookup_remove_self _ _
        · rw [storeLookup_remove_ne _ heq]; exact hnone
      · exact hnone

private theorem releaseStream_lookup_ne {Sid : Type} [DecidableEq Sid]
    (s : StoreState Sid) (sid : Sid) {oldK k : UInt64} {oldP : List SniRule}
    (hl : streamLookup s.streams sid = some (oldK, oldP))
    (hne : k ≠ oldK) :
    storeLookup (releaseStream s sid).1.entries k = storeLookup s.entries k := by
  unfold releaseStream
  rw [hl]
  dsimp only
  split
  · exact storeLookup_remove_ne _ hne
  · rfl

theorem store_inv_init (Sid : Type) : StoreInv (initStore Sid) :=
  ⟨by simp [initStore], by simp [initStore], by simp [initStore],
   by simp [initStore], by simp [initStore]⟩

theorem store_inv_step {Sid : Type} [DecidableEq Sid]
    (s : StoreState Sid) (a : StoreAction Sid) (hinv : StoreInv s) :
    StoreInv (stepStore s a).1 := by
  cases a with
  | completeStream sid => exact releaseStream_inv hinv sid
  | dropStream sid => exact releaseStream_inv hinv sid
  | openStream sid key rules =>
      simp only [stepStore, openStream]
      cases hlk : storeLookup s.entries key with
      | some existing =>
          dsimp only
          by_cases heq : existing = rules
          · subst heq
            simp only [↓reduceIte]
            cases hsl : streamLookup s.streams sid with
            | none =>
                dsimp only
                refine ⟨hinv.entriesNodup, ?_, ?_, ?_, hinv.gaugeEq⟩
                · rw [List.map_cons, List.nodup_cons]
                  exact ⟨streamLookup_none_not_mem hsl, hinv.streamsNodup⟩
                · intro b hb
                  rcases List.mem_cons.mp hb with rfl | hbs
                  · exact hlk
                  · exact hinv.streamsBacked b hbs
                · intro e he
                  exact Nat.le_trans (hinv.entriesHeld e he) (holderCount_cons_ge _ _ _)
            | some kp =>
                rcases kp with ⟨oldK, oldP⟩
                dsimp only
                by_cases hok : oldK = key
                · subst hok
                  simp only [↓reduceIte]
                  refine ⟨hinv.entriesNodup, ?_, ?_, ?_, hinv.gaugeEq⟩
                  · rw [List.map_cons, List.nodup_cons]
                    exact ⟨streamRemove_not_mem s.streams sid,
                      streamRemove_nodup sid hinv.streamsNodup⟩
                  · intro b hb
                    rcases List.mem_cons.mp hb with rfl | hbs
                    · exact hlk
                    · exact hinv.streamsBacked b (List.mem_filter.mp hbs).1
                  · intro e he
                    by_cases hek : e.key = oldK
                    · rw [hek]
                      exact holderCount_pos_of_mem (b := ⟨sid, oldK, existing⟩) List.mem_cons_self
                    · have hge := holderCount_cons_ge ⟨sid, oldK, existing⟩
                        (streamRemove s.streams sid) e.key
                      rw [holderCount_remove_ne hinv.streamsNodup hsl hek] at hge
                      exact Nat.le_trans (hinv.entriesHeld e he) hge
                · simp only [hok, ↓reduceIte]
                  have hinv1 := releaseStream_inv hinv sid
                  have hlk1 : storeLookup (releaseStream s sid).1.entries key = some existing := by
                    rw [releaseStream_lookup_ne s sid hsl (Ne.symm hok), hlk]
                  refine ⟨hinv1.entriesNodup, ?_, ?_, ?_, hinv1.gaugeEq⟩
                  · rw [List.map_cons, List.nodup_cons]
                    exact ⟨releaseStream_sid_absent s sid, hinv1.streamsNodup⟩
                  · intro b hb
                    rcases List.mem_cons.mp hb with rfl | hbs
                    · exact hlk1
                    · exact hinv1.streamsBacked b hbs
                  · intro e he
                    exact Nat.le_trans (hinv1.entriesHeld e he) (holderCount_cons_ge _ _ _)
          · simp [heq, hinv]
      | none =>
          dsimp only
          have hinv1 := releaseStream_inv hinv sid
          have hnone1 := releaseStream_lookup_none s sid key hlk
          refine ⟨?_, ?_, ?_, ?_, ?_⟩
          · rw [List.map_cons, List.nodup_cons]
            exact ⟨storeLookup_none_not_mem_keys hnone1, hinv1.entriesNodup⟩
          · rw [List.map_cons, List.nodup_cons]
            exact ⟨releaseStream_sid_absent s sid, hinv1.streamsNodup⟩
          · intro b hb
            rcases List.mem_cons.mp hb with rfl | hbs
            · simp [storeLookup]
            · have hbk := hinv1.streamsBacked b hbs
              have hne : key ≠ b.key := by
                intro he; rw [← he, hnone1] at hbk; simp at hbk
              simp [storeLookup, hne, hbk]
          · intro e he
            rcases List.mem_cons.mp he with rfl | hes
            · exact holderCount_pos_of_mem (b := ⟨sid, key, rules⟩) List.mem_cons_self
            · exact Nat.le_trans (hinv1.entriesHeld e hes) (holderCount_cons_ge _ _ _)
          · simp [hinv1.gaugeEq]

theorem store_inv_run {Sid : Type} [DecidableEq Sid]
    (s : StoreState Sid) (trace : List (StoreAction Sid)) (hinv : StoreInv s) :
    StoreInv (runStore s trace).1 := by
  induction trace generalizing s with
  | nil => exact hinv
  | cons a as ih =>
      unfold runStore
      exact ih (stepStore s a).1 (store_inv_step s a hinv)

theorem store_live_stream_lookup_exact {Sid : Type} [DecidableEq Sid]
    (trace : List (StoreAction Sid)) :
    let s := (runStore (initStore Sid) trace).1
    ∀ b ∈ s.streams, storeLookup s.entries b.key = some b.rules :=
  (store_inv_run _ trace (store_inv_init Sid)).streamsBacked

theorem store_collision_rejected_no_swap {Sid : Type} [DecidableEq Sid]
    (s : StoreState Sid) (sid : Sid) (key : UInt64) (p1 p2 : List SniRule)
    (hlk : storeLookup s.entries key = some p1) (hne : p1 ≠ p2) :
    openStream s sid key p2 = (s, .collision)
      ∧ storeLookup (openStream s sid key p2).1.entries key = some p1 := by
  have h : openStream s sid key p2 = (s, .collision) := by
    simp [openStream, hlk, hne]
  exact ⟨h, by rw [h]; exact hlk⟩

theorem store_no_leak_when_all_closed {Sid : Type} [DecidableEq Sid]
    (trace : List (StoreAction Sid))
    (hclosed : (runStore (initStore Sid) trace).1.streams = []) :
    (runStore (initStore Sid) trace).1.entries = []
      ∧ (runStore (initStore Sid) trace).1.gauge = 0 := by
  have hinv := store_inv_run (initStore Sid) trace (store_inv_init Sid)
  have hempty : (runStore (initStore Sid) trace).1.entries = [] := by
    cases he : (runStore (initStore Sid) trace).1.entries with
    | nil => rfl
    | cons e _ =>
        have hh := hinv.entriesHeld e (by simp [he])
        simp [hclosed, holderCount] at hh
  exact ⟨hempty, by rw [hinv.gaugeEq, hempty]; rfl⟩

theorem store_release_idempotent {Sid : Type} [DecidableEq Sid]
    (s : StoreState Sid) (sid : Sid) :
    releaseStream (releaseStream s sid).1 sid = ((releaseStream s sid).1, .noop) := by
  have habs : streamLookup (releaseStream s sid).1.streams sid = none := by
    unfold releaseStream
    cases hl : streamLookup s.streams sid with
    | none => exact hl
    | some kp =>
        rcases kp with ⟨k, p⟩
        dsimp only
        split <;> exact streamLookup_remove_self _ _
  generalize (releaseStream s sid).1 = s1 at habs ⊢
  unfold releaseStream
  rw [habs]

theorem store_strong_count_ge_two {Sid : Type} [DecidableEq Sid]
    (trace : List (StoreAction Sid)) (e : StoreEntry)
    (he : e ∈ (runStore (initStore Sid) trace).1.entries) :
    let s := (runStore (initStore Sid) trace).1
    strongCount s e.key = 1 + holderCount s.streams e.key
      ∧ 2 ≤ strongCount s e.key := by
  have hinv := store_inv_run (initStore Sid) trace (store_inv_init Sid)
  have hsome : (storeLookup (runStore (initStore Sid) trace).1.entries e.key).isSome = true := by
    cases hlk : storeLookup (runStore (initStore Sid) trace).1.entries e.key with
    | some _ => rfl
    | none =>
        exact absurd (List.mem_map_of_mem he) (storeLookup_none_not_mem_keys hlk)
  have hheld := hinv.entriesHeld e he
  dsimp only [strongCount]
  simp only [hsome, ↓reduceIte]
  exact ⟨trivial, by omega⟩

/-! ## Non-vacuity witnesses -/

theorem witness_verdicts_all_four :
    let rules : List SniRule :=
      [ ⟨"api.example.com", "mitm"⟩
      , ⟨"pinned.example.com", "passthrough"⟩
      , ⟨"*.example.org", "unknown-mode"⟩
      , ⟨"*", "passthrough"⟩ ]
    connectionVerdict (some "tls") (some rules) (some "API.Example.COM.") = .mitm
      ∧ connectionVerdict (some "tls") (some rules) (some "pinned.example.com") = .passthrough
      ∧ connectionVerdict (some "tls") (some rules) (some "www.example.org") = .denied
      ∧ connectionVerdict (some "tls") (some rules) (some "other.test") = .passthrough
      ∧ connectionVerdict (some "tls") (some rules) (some "") = .denied
      ∧ connectionVerdict (some "tls") (some rules) (some ".") = .denied
      ∧ connectionVerdict (some "tls") (some rules) (some "192.0.2.1") = .denied
      ∧ connectionVerdict (some "tls") (some []) (some "api.example.com") = .denied
      ∧ connectionVerdict (some "tls") none (some "api.example.com") = .denied
      ∧ connectionVerdict none none none = .cleartext
      ∧ connectionVerdict (some "raw_buffer") none none = .cleartext
      ∧ connectionVerdict (some "quic") (some rules) (some "api.example.com") = .denied
      ∧ connectionVerdict (some "") (some rules) (some "api.example.com") = .denied := by
  decide

theorem witness_specificity_and_port_precedence :
    let raw : List PolicyRule :=
      [ ⟨.tlsPassthrough, ["*"], .numbers [443]⟩
      , ⟨.https, ["*.example.com"], .all⟩
      , ⟨.tlsPassthrough, ["api.example.com"], .all⟩
      , ⟨.https, ["api.example.com"], .unset⟩
      , ⟨.tlsPassthrough, ["x.example.com"], .all⟩
      , ⟨.https, ["*.b.com"], .numbers [443]⟩
      , ⟨.tlsPassthrough, ["*.a.b.com"], .numbers [443]⟩
      , ⟨.http, ["plain.example.com"], .numbers [443]⟩ ]
    let cp := compilePolicy raw
    let cpRev := compilePolicy raw.reverse
    let sr := sniRules cp 443
    let srRev := sniRules cpRev 443
    noAdmissionTie cp = true
      ∧ sr =
          [ ⟨"api.example.com", "mitm"⟩
          , ⟨"api.example.com", "passthrough"⟩
          , ⟨"x.example.com", "passthrough"⟩
          , ⟨"*.b.com", "mitm"⟩
          , ⟨"*.a.b.com", "passthrough"⟩
          , ⟨"*.example.com", "mitm"⟩
          , ⟨"*", "passthrough"⟩ ]
      ∧ tlsVerdict (some sr) (some "api.example.com") = .mitm
      ∧ tlsVerdict (some sr) (some "x.example.com") = .passthrough
      ∧ tlsVerdict (some sr) (some "www.example.com") = .mitm
      ∧ tlsVerdict (some sr) (some "a.b.com") = .mitm
      ∧ tlsVerdict (some sr) (some "x.a.b.com") = .passthrough
      ∧ tlsVerdict (some sr) (some "other.net") = .passthrough
      ∧ tlsVerdict (some srRev) (some "api.example.com") = .mitm
      ∧ tlsVerdict (some srRev) (some "x.a.b.com") = .passthrough
      ∧ tlsVerdict (some srRev) (some "a.b.com") = .mitm
      ∧ tlsVerdict (some (sniRules cp 8443)) (some "api.example.com") = .passthrough
      ∧ tlsVerdict (some (sniRules cp 8443)) (some "other.net") = .denied := by
  decide

theorem witness_normalize_case_dot_and_kelvin :
    normalizeHostname "API.Example.COM." = some "api.example.com"
      ∧ normalizeHostname "api.example.com.." = none
      ∧ normalizeSni "api.example.com.." = "api.example.com."
      ∧ normalizeSni "\u212a.example.com" = "\u212a.example.com"
      ∧ normalizeHostname "\u212a.example.com" = none
      ∧ normalizeHostname "192.0.2.1" = none
      ∧ normalizeHostname "01.2.3.4" = none
      ∧ normalizeHostname "." = none
      ∧ normalizeHostname "" = none
      ∧ patternMatches "k.example.com" (normalizeSni "\u212a.example.com") = false := by
  decide

theorem witness_store_share_collide_and_drain :
    let p1 : List SniRule := [⟨"api.example.com", "mitm"⟩]
    let p2 : List SniRule := [⟨"other.example.com", "passthrough"⟩]
    let k : UInt64 := 42
    let (s1, o1) := stepStore (initStore Nat) (.openStream 1 k p1)
    let (s2, o2) := stepStore s1 (.openStream 2 k p1)
    let (s3, o3) := stepStore s2 (.openStream 3 k p2)
    let (s4, o4) := stepStore s3 (.completeStream 1)
    let (s5, o5) := stepStore s4 (.completeStream 2)
    let (s6, o6) := stepStore s5 (.dropStream 1)
    let (s7, o7) := stepStore s6 (.dropStream 2)
    p1 ≠ p2
      ∧ o1 = .inserted ∧ s1.gauge = 1 ∧ strongCount s1 k = 2
      ∧ o2 = .shared ∧ s2.gauge = 1 ∧ strongCount s2 k = 3
      ∧ o3 = .collision ∧ s3 = s2 ∧ storeLookup s3.entries k = some p1
      ∧ o4 = .releasedKept ∧ s4.gauge = 1 ∧ strongCount s4 k = 2
      ∧ o5 = .releasedRemoved ∧ s5.entries = [] ∧ s5.gauge = 0
      ∧ o6 = .noop ∧ o7 = .noop ∧ s7.entries = [] ∧ s7.gauge = 0 := by
  decide

end SubstrateFormal.Egress.Proofs
