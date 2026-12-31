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

import SubstrateFormal.ObjectStore.ObjectStoreModel

/-!
# Proofs for the object-store credential downscoping model

FORK-ONLY(substrate-rl): machine-checked proofs for every theorem exposed by
`ObjectStoreSpec.lean`.
-/

namespace SubstrateFormal.ObjectStore.Proofs

open SubstrateFormal.ObjectStore

/-! ## Enumeration completeness -/

theorem allActorStates_complete (st : ActorState) : st ∈ allActorStates := by
  cases st <;> decide

theorem allProtoSnapshotOwners_complete (o : ProtoSnapshotOwner) (h : o ≠ .unknown) :
    o ∈ allProtoSnapshotOwners := by
  cases o <;> simp_all [allProtoSnapshotOwners]

theorem allSnapshotStorageStates_complete (st : SnapshotStorageState) :
    st ∈ allSnapshotStorageStates := by
  cases st <;> decide

/-! ## CEL escaping, parsing, and `startsWith` soundness -/

private theorem parseCelBody_plain (c : Char) (rest : List Char)
    (hq : c ≠ '\'') (hn : c ≠ '\n') (hr : c ≠ '\r') (hb : c ≠ '\\') :
    parseCelBody (c :: rest) =
      match parseCelBody rest with
      | none => none
      | some (dec, rem) => some (c :: dec, rem) := by
  rw [parseCelBody]
  · rfl
  · exact hq
  · exact hn
  · exact hr
  · intro h _; exact hb h
  · intro _ _ h _; exact hb h

theorem parseCelBody_escapeCelChars (cs tail : List Char) :
    parseCelBody (escapeCelChars cs ++ '\'' :: tail) = some (cs, tail) := by
  induction cs with
  | nil => simp [escapeCelChars, parseCelBody]
  | cons c rest ih =>
      simp only [escapeCelChars, List.append_assoc, escapeCelChar]
      by_cases hb : c = '\\'
      · subst hb
        simp [parseCelBody, unescapeCelSimple, ih]
      · by_cases hq : c = '\''
        · subst hq
          simp [parseCelBody, unescapeCelSimple, ih]
        · by_cases hn : c = '\n'
          · subst hn
            simp [parseCelBody, unescapeCelSimple, ih]
          · by_cases hr : c = '\r'
            · subst hr
              simp [parseCelBody, unescapeCelSimple, ih]
            · simp only [beq_iff_eq, hb, hq, hn, hr, ↓reduceIte, List.singleton_append]
              rw [parseCelBody_plain c _ hq hn hr hb, ih]

theorem parseCelLiteralChars_escape (cs : List Char) :
    parseCelLiteralChars (quoteCelChars cs) = some cs := by
  simp [quoteCelChars, parseCelLiteralChars, parseCelBody_escapeCelChars]

theorem parseCelLiteral_quoteCel (s : String) :
    parseCelLiteral (quoteCel s) = some s := by
  have hq : "'".toList = ['\''] := by decide
  simp [parseCelLiteral, quoteCel, escapeCel, String.toList_append, hq,
    parseCelLiteralChars, parseCelBody_escapeCelChars]

theorem parseCelLiteral_rejects_trailing (cs extra : List Char) (hne : extra ≠ []) :
    parseCelLiteralChars (quoteCelChars cs ++ extra) = none := by
  cases extra with
  | nil => exact (hne rfl).elim
  | cons e es =>
      simp [quoteCelChars, parseCelLiteralChars, List.append_assoc,
        parseCelBody_escapeCelChars]

private theorem stripHeadChars_append (hd rest : List Char) :
    stripHeadChars hd (hd ++ rest) = some rest := by
  induction hd with
  | nil => rfl
  | cons h hs ih => simp [stripHeadChars, ih]

private theorem startsWithExpr_toList (s : String) :
    (startsWithExpr s).toList =
      celCallHead.toList ++ '\'' :: (escapeCelChars s.toList ++ '\'' :: [')']) := by
  have hhead : celStartsWithHead.toList = celCallHead.toList ++ ['\''] := by decide
  have htail : celStartsWithTail.toList = ['\'', ')'] := by decide
  simp [startsWithExpr, escapeCel, String.toList_append, hhead, htail, List.append_assoc]

theorem parseCelStartsWith_roundtrip (s : String) :
    parseCelStartsWith (startsWithExpr s) = some s := by
  simp [parseCelStartsWith, parseCelStartsWithChars, startsWithExpr_toList,
    stripHeadChars_append, parseCelBody_escapeCelChars]

theorem parseCelStartsWith_rejects_trailing (s : String) (extra : List Char) (hne : extra ≠ []) :
    parseCelStartsWithChars ((startsWithExpr s).toList ++ extra) = none := by
  cases extra with
  | nil => exact (hne rfl).elim
  | cons e es =>
      simp [parseCelStartsWithChars, startsWithExpr_toList, List.append_assoc,
        stripHeadChars_append, parseCelBody_escapeCelChars]

theorem evalCelStartsWith_sound (lit res : String) :
    evalCelStartsWith (startsWithExpr lit) res =
      some (lit.toList.isPrefixOf res.toList) := by
  simp [evalCelStartsWith, parseCelStartsWith_roundtrip]

theorem evalCelStartsWith_true_iff (lit res : String) :
    evalCelStartsWith (startsWithExpr lit) res = some true ↔
      lit.toList <+: res.toList := by
  simp [evalCelStartsWith_sound, List.isPrefixOf_iff_prefix]

theorem escapeCel_no_raw_crlf (cs : List Char) :
    '\n' ∉ escapeCelChars cs ∧ '\r' ∉ escapeCelChars cs := by
  induction cs with
  | nil => simp [escapeCelChars]
  | cons c rest ih =>
      simp only [escapeCelChars, List.mem_append, not_or, escapeCelChar]
      by_cases hb : c = '\\'
      · subst hb; exact ⟨⟨by decide, ih.1⟩, ⟨by decide, ih.2⟩⟩
      · by_cases hq : c = '\''
        · subst hq; exact ⟨⟨by decide, ih.1⟩, ⟨by decide, ih.2⟩⟩
        · by_cases hn : c = '\n'
          · subst hn; exact ⟨⟨by decide, ih.1⟩, ⟨by decide, ih.2⟩⟩
          · by_cases hr : c = '\r'
            · subst hr; exact ⟨⟨by decide, ih.1⟩, ⟨by decide, ih.2⟩⟩
            · simp only [beq_iff_eq, hb, hq, hn, hr, ↓reduceIte, List.mem_singleton]
              exact ⟨⟨Ne.symm hn, ih.1⟩, ⟨Ne.symm hr, ih.2⟩⟩

theorem escapeCel_injective (s1 s2 : String) (h : escapeCel s1 = escapeCel s2) :
    s1 = s2 := by
  have hq : quoteCel s1 = quoteCel s2 := by simp [quoteCel, h]
  have hp := congrArg parseCelLiteral hq
  rw [parseCelLiteral_quoteCel, parseCelLiteral_quoteCel] at hp
  exact Option.some.inj hp

theorem escapeCel_plain_char (c : Char)
    (hb : c ≠ '\\') (hq : c ≠ '\'') (hn : c ≠ '\n') (hr : c ≠ '\r') :
    escapeCelChar c = [c] := by
  simp [escapeCelChar, hb, hq, hn, hr]

/-! ## Character validation and segment-delimited path disjointness -/

private theorem string_eq_of_toList_eq {s1 s2 : String} (h : s1.toList = s2.toList) :
    s1 = s2 := by
  have := congrArg String.ofList h
  simpa using this

private theorem isDNS1123Char_ne_slash (c : Char) (h : isDNS1123Char c = true) : c ≠ '/' := by
  intro heq; subst heq; revert h; decide

private theorem isLocSegChar_ne_slash (c : Char) (h : isLocSegChar c = true) : c ≠ '/' := by
  intro heq; subst heq; revert h; decide

private theorem isBucketChar_ne_slash (c : Char) (h : isBucketChar c = true) : c ≠ '/' := by
  intro heq; subst heq; revert h; decide

private theorem isHostSafeChar_ne_slash (c : Char) (h : isHostSafeChar c = true) : c ≠ '/' := by
  intro heq; subst heq; revert h; decide

private theorem isSchemeChar_ne_colon (c : Char) (h : isSchemeChar c = true) : c ≠ ':' := by
  intro heq; subst heq; revert h; decide

private theorem isSchemeChar_ne_slash (c : Char) (h : isSchemeChar c = true) : c ≠ '/' := by
  intro heq; subst heq; revert h; decide

private theorem noSlashChars_iff (cs : List Char) :
    noSlashChars cs = true ↔ '/' ∉ cs := by
  simp [noSlashChars, List.all_eq_true, bne_iff_ne]
  constructor
  · intro h hm; exact h '/' hm rfl
  · intro h c hc heq; subst heq; exact h hc

theorem validResourceName_noSlash (s : String) (h : isValidResourceName s = true) :
    '/' ∉ s.toList := by
  unfold isValidResourceName isValidResourceNameChars at h
  cases hcs : s.toList with
  | nil => simp [hcs] at h
  | cons first rest =>
      rw [hcs] at h
      simp only [Bool.and_eq_true, List.all_eq_true] at h
      intro hm
      exact isDNS1123Char_ne_slash '/' (h.2 '/' hm) rfl

private theorem validResourceName_nonempty (s : String) (h : isValidResourceName s = true) :
    s.toList ≠ [] := by
  unfold isValidResourceName isValidResourceNameChars at h
  intro heq
  simp [heq] at h

theorem validLocation_isNonNested (loc : Location) (h : isValidLocation loc = true) :
    isNonNestedLocation loc = true := by
  simp only [isValidLocation, isValidBucket, isValidLocationSeg, isNonNestedLocation,
    Bool.and_eq_true, List.all_eq_true, bne_iff_ne, Bool.not_eq_true'] at h ⊢
  rcases h with ⟨⟨⟨⟨hbne, _⟩, _⟩, hbchars⟩, hsegs⟩
  refine ⟨⟨hbne, ?_⟩, ?_⟩
  · rw [noSlashChars_iff]
    intro hm
    exact isBucketChar_ne_slash '/' (hbchars '/' hm) rfl
  · intro s hs
    rcases hsegs s hs with ⟨⟨_, hschars⟩, hnot⟩
    refine ⟨?_, ?_⟩
    · rw [noSlashChars_iff]
      intro hm
      exact isLocSegChar_ne_slash '/' (hschars '/' hm) rfl
    · intro heq
      subst heq
      have hfold : isAtespacesFold atespacesSeg = true := by decide
      rw [hfold] at hnot
      cases hnot

private theorem seg_sep_eq {sep : Char} {x y xs ys : List Char}
    (hx : sep ∉ x) (hy : sep ∉ y) (h : x ++ sep :: xs = y ++ sep :: ys) :
    x = y ∧ xs = ys := by
  induction x generalizing y with
  | nil =>
      cases y with
      | nil =>
          simp only [List.nil_append, List.cons.injEq] at h
          exact ⟨rfl, h.2⟩
      | cons b bs =>
          simp only [List.nil_append, List.cons_append, List.cons.injEq] at h
          exact (hy (h.1 ▸ List.mem_cons_self)).elim
  | cons a as ih =>
      cases y with
      | nil =>
          simp only [List.cons_append, List.nil_append, List.cons.injEq] at h
          exact (hx (h.1.symm ▸ List.mem_cons_self)).elim
      | cons b bs =>
          simp only [List.cons_append, List.cons.injEq] at h
          have hx' : sep ∉ as := fun m => hx (List.mem_cons_of_mem a m)
          have hy' : sep ∉ bs := fun m => hy (List.mem_cons_of_mem b m)
          rcases ih hx' hy' h.2 with ⟨heq, htail⟩
          exact ⟨by rw [h.1, heq], htail⟩

private theorem concatSlashChars_append (xs ys : List (List Char)) :
    concatSlashChars (xs ++ ys) = concatSlashChars xs ++ concatSlashChars ys := by
  induction xs with
  | nil => rfl
  | cons x rest ih => simp [concatSlashChars, ih, List.append_assoc]

private theorem joinSlashChars_append_slash (xs : List (List Char)) (hne : xs ≠ []) :
    joinSlashChars xs ++ ['/'] = concatSlashChars xs := by
  induction xs with
  | nil => exact (hne rfl).elim
  | cons x rest ih =>
      cases rest with
      | nil => simp [joinSlashChars, concatSlashChars]
      | cons y ys =>
          simp only [joinSlashChars, concatSlashChars, List.append_assoc, List.cons_append]
          rw [ih (List.cons_ne_nil y ys)]
          rfl

private theorem ownerObjPath_toList (loc : Location) (o : SnapshotOwner) :
    (ownerObjPath loc o).toList = ownerObjPathChars loc o := by
  have hslash : "/".toList = ['/'] := by decide
  have hne : (ownerSegs loc o).map String.toList ≠ [] := by
    simp [ownerSegs]
  simp only [ownerObjPath, ownerPathNoSlash, joinSlash, ownerObjPathChars,
    String.toList_append, String.toList_ofList, hslash]
  exact joinSlashChars_append_slash _ hne

theorem ownerObjPath_ends_with_slash (loc : Location) (o : SnapshotOwner) :
    ∃ pre : List Char, (ownerObjPath loc o).toList = pre ++ ['/'] := by
  have hslash : "/".toList = ['/'] := by decide
  exact ⟨(ownerPathNoSlash loc o).toList, by simp [ownerObjPath, String.toList_append, hslash]⟩

private theorem ownerResourceName_toList (loc : Location) (o : SnapshotOwner) :
    (ownerResourceName loc o).toList =
      gcsBucketHead.toList ++
        (loc.bucket.toList ++ '/' ::
          ("objects".toList ++ '/' ::
            (concatSlashChars (loc.segs.map String.toList) ++
              (atespacesSeg.toList ++ '/' ::
                (o.atespace.toList ++ '/' ::
                  (o.kind.segment.toList ++ '/' ::
                    (o.id.toList ++ ['/']))))))) := by
  have hmid : gcsObjectsMid.toList = '/' :: ("objects".toList ++ ['/']) := by decide
  simp only [ownerResourceName, gcsResourceName, String.toList_append, hmid,
    ownerObjPath_toList, ownerObjPathChars, ownerSegs, List.map_append, List.map_cons,
    List.map_nil, concatSlashChars_append, concatSlashChars, List.append_assoc,
    List.cons_append, List.nil_append]

private theorem atespaces_noSlash : '/' ∉ atespacesSeg.toList := by decide

private theorem ownerKind_noSlash (k : OwnerKind) : '/' ∉ k.segment.toList := by
  cases k <;> decide

private theorem ownerKind_segment_inj {k1 k2 : OwnerKind}
    (h : k1.segment.toList = k2.segment.toList) : k1 = k2 := by
  cases k1 <;> cases k2 <;> first | rfl | (revert h; decide)

private theorem segs_before_sentinel_eq
    (s1 s2 : List String) (t1 t2 : List Char)
    (h1 : ∀ s ∈ s1, '/' ∉ s.toList ∧ s ≠ atespacesSeg)
    (h2 : ∀ s ∈ s2, '/' ∉ s.toList ∧ s ≠ atespacesSeg)
    (heq : concatSlashChars (s1.map String.toList) ++ (atespacesSeg.toList ++ '/' :: t1) =
           concatSlashChars (s2.map String.toList) ++ (atespacesSeg.toList ++ '/' :: t2)) :
    s1 = s2 ∧ t1 = t2 := by
  induction s1 generalizing s2 with
  | nil =>
      cases s2 with
      | nil =>
          simp only [List.map_nil, concatSlashChars, List.nil_append] at heq
          exact ⟨rfl, (seg_sep_eq atespaces_noSlash atespaces_noSlash heq).2⟩
      | cons b bs =>
          simp only [List.map_nil, List.map_cons, concatSlashChars, List.nil_append,
            List.append_assoc, List.cons_append] at heq
          have hb := h2 b List.mem_cons_self
          have h := (seg_sep_eq atespaces_noSlash hb.1 heq).1
          exact (hb.2 (string_eq_of_toList_eq h.symm)).elim
  | cons a as ih =>
      cases s2 with
      | nil =>
          simp only [List.map_nil, List.map_cons, concatSlashChars, List.nil_append,
            List.append_assoc, List.cons_append] at heq
          have ha := h1 a List.mem_cons_self
          have h := (seg_sep_eq ha.1 atespaces_noSlash heq).1
          exact (ha.2 (string_eq_of_toList_eq h)).elim
      | cons b bs =>
          simp only [List.map_cons, concatSlashChars, List.append_assoc, List.cons_append] at heq
          have ha := h1 a List.mem_cons_self
          have hb := h2 b List.mem_cons_self
          rcases seg_sep_eq ha.1 hb.1 heq with ⟨hab, hrest⟩
          have h1' : ∀ s ∈ as, '/' ∉ s.toList ∧ s ≠ atespacesSeg :=
            fun s hs => h1 s (List.mem_cons_of_mem a hs)
          have h2' : ∀ s ∈ bs, '/' ∉ s.toList ∧ s ≠ atespacesSeg :=
            fun s hs => h2 s (List.mem_cons_of_mem b hs)
          rcases ih bs h1' h2' hrest with ⟨has, ht⟩
          exact ⟨by rw [string_eq_of_toList_eq hab, has], ht⟩

private theorem owner_tail_eq {o1 o2 : SnapshotOwner} {t1 t2 : List Char}
    (ho1 : o1.isValid = true) (ho2 : o2.isValid = true)
    (heq : o1.atespace.toList ++ '/' :: (o1.kind.segment.toList ++ '/' :: (o1.id.toList ++ '/' :: t1)) =
           o2.atespace.toList ++ '/' :: (o2.kind.segment.toList ++ '/' :: (o2.id.toList ++ '/' :: t2))) :
    o1 = o2 := by
  simp only [SnapshotOwner.isValid, Bool.and_eq_true] at ho1 ho2
  rcases seg_sep_eq (validResourceName_noSlash _ ho1.1) (validResourceName_noSlash _ ho2.1) heq
    with ⟨has, hrest1⟩
  rcases seg_sep_eq (ownerKind_noSlash o1.kind) (ownerKind_noSlash o2.kind) hrest1
    with ⟨hk, hrest2⟩
  rcases seg_sep_eq (validResourceName_noSlash _ ho1.2) (validResourceName_noSlash _ ho2.2) hrest2
    with ⟨hid, _⟩
  cases o1; cases o2
  simp only [SnapshotOwner.mk.injEq]
  exact ⟨ownerKind_segment_inj hk, string_eq_of_toList_eq has, string_eq_of_toList_eq hid⟩

theorem owner_resource_pfx_overlap_eq
    (loc1 loc2 : Location) (o1 o2 : SnapshotOwner) (obj : List Char)
    (hl1 : isNonNestedLocation loc1 = true)
    (hl2 : isNonNestedLocation loc2 = true)
    (ho1 : o1.isValid = true)
    (ho2 : o2.isValid = true)
    (hp1 : (ownerResourceName loc1 o1).toList <+: obj)
    (hp2 : (ownerResourceName loc2 o2).toList <+: obj) :
    loc1.bucket = loc2.bucket ∧ loc1.segs = loc2.segs ∧ o1 = o2 := by
  rcases hp1 with ⟨t1, ht1⟩
  rcases hp2 with ⟨t2, ht2⟩
  have heq := ht1.trans ht2.symm
  rw [ownerResourceName_toList, ownerResourceName_toList] at heq
  simp only [List.append_assoc, List.cons_append, List.nil_append] at heq
  have heq1 := List.append_cancel_left heq
  simp only [isNonNestedLocation, Bool.and_eq_true, List.all_eq_true, bne_iff_ne] at hl1 hl2
  have hb1 : '/' ∉ loc1.bucket.toList := (noSlashChars_iff _).mp hl1.1.2
  have hb2 : '/' ∉ loc2.bucket.toList := (noSlashChars_iff _).mp hl2.1.2
  rcases seg_sep_eq hb1 hb2 heq1 with ⟨hb, heq2⟩
  have heq3 := (List.cons.inj (List.append_cancel_left heq2)).2
  have hs1 : ∀ s ∈ loc1.segs, '/' ∉ s.toList ∧ s ≠ atespacesSeg :=
    fun s hs => ⟨(noSlashChars_iff _).mp (hl1.2 s hs).1, (hl1.2 s hs).2⟩
  have hs2 : ∀ s ∈ loc2.segs, '/' ∉ s.toList ∧ s ≠ atespacesSeg :=
    fun s hs => ⟨(noSlashChars_iff _).mp (hl2.2 s hs).1, (hl2.2 s hs).2⟩
  rcases segs_before_sentinel_eq loc1.segs loc2.segs _ _ hs1 hs2 heq3 with ⟨hsegs, heq4⟩
  exact ⟨string_eq_of_toList_eq hb, hsegs, owner_tail_eq ho1 ho2 heq4⟩

theorem owner_resource_pfx_disjoint_same_loc
    (loc : Location) (o1 o2 : SnapshotOwner) (obj : List Char)
    (ho1 : o1.isValid = true) (ho2 : o2.isValid = true) (hne : o1 ≠ o2) :
    ¬ ((ownerResourceName loc o1).toList <+: obj ∧
       (ownerResourceName loc o2).toList <+: obj) := by
  rintro ⟨⟨t1, ht1⟩, ⟨t2, ht2⟩⟩
  have heq := ht1.trans ht2.symm
  rw [ownerResourceName_toList, ownerResourceName_toList] at heq
  simp only [List.append_assoc, List.cons_append, List.nil_append] at heq
  have h1 := List.append_cancel_left heq
  have h2 := (List.cons.inj (List.append_cancel_left h1)).2
  have h3 := (List.cons.inj (List.append_cancel_left h2)).2
  have h4 := List.append_cancel_left h3
  have h5 := (List.cons.inj (List.append_cancel_left h4)).2
  exact hne (owner_tail_eq ho1 ho2 h5)

theorem distinct_actors_pfx_disjoint
    (loc1 loc2 : Location) (as1 uid1 as2 uid2 : String) (obj : List Char)
    (hl1 : isNonNestedLocation loc1 = true)
    (hl2 : isNonNestedLocation loc2 = true)
    (ho1 : (actorOwner as1 uid1).isValid = true)
    (ho2 : (actorOwner as2 uid2).isValid = true)
    (hne : uid1 ≠ uid2 ∨ as1 ≠ as2) :
    ¬ ((ownerResourceName loc1 (actorOwner as1 uid1)).toList <+: obj ∧
       (ownerResourceName loc2 (actorOwner as2 uid2)).toList <+: obj) := by
  rintro ⟨hp1, hp2⟩
  have ho := (owner_resource_pfx_overlap_eq loc1 loc2 _ _ obj hl1 hl2 ho1 ho2 hp1 hp2).2.2
  simp only [actorOwner, SnapshotOwner.mk.injEq, true_and] at ho
  rcases hne with h | h
  · exact h ho.2
  · exact h ho.1

theorem actor_and_tag_pfx_disjoint
    (loc1 loc2 : Location) (o1 o2 : SnapshotOwner) (obj : List Char)
    (hl1 : isNonNestedLocation loc1 = true)
    (hl2 : isNonNestedLocation loc2 = true)
    (ho1 : o1.isValid = true)
    (ho2 : o2.isValid = true)
    (hk1 : o1.kind = .actors)
    (hk2 : o2.kind = .tags) :
    ¬ ((ownerResourceName loc1 o1).toList <+: obj ∧
       (ownerResourceName loc2 o2).toList <+: obj) := by
  rintro ⟨hp1, hp2⟩
  have ho := (owner_resource_pfx_overlap_eq loc1 loc2 o1 o2 obj hl1 hl2 ho1 ho2 hp1 hp2).2.2
  rw [ho, hk2] at hk1
  cases hk1

/-- Even on arbitrary (possibly nested) locations, an actor's `mkOwnerPfx` and a
    tag's `mkOwnerPfx` are never equal when both owners are valid, because their
    trailing `/<kind>/<id>` segments differ. -/
private theorem mkOwnerPfx_kind_ne
    (loc1 loc2 : Location) (o1 o2 : SnapshotOwner)
    (ho1 : o1.isValid = true) (ho2 : o2.isValid = true)
    (hk : o1.kind ≠ o2.kind) :
    mkOwnerPfx loc1 o1 ≠ mkOwnerPfx loc2 o2 := by
  intro heq
  have hp : ownerObjPath loc1 o1 = ownerObjPath loc2 o2 := by
    have := congrArg StoragePfx.path heq
    simp only [mkOwnerPfx] at this
    simp [ownerObjPath, this]
  have hrev := congrArg (fun s : String => s.toList.reverse) hp
  rw [ownerObjPath_toList, ownerObjPath_toList] at hrev
  simp only [ownerObjPathChars, ownerSegs, List.map_append, List.map_cons, List.map_nil,
    concatSlashChars_append, concatSlashChars, List.reverse_append, List.reverse_cons,
    List.reverse_nil, List.nil_append, List.append_assoc, List.cons_append] at hrev
  have h1 := (List.cons.inj hrev).2
  simp only [SnapshotOwner.isValid, Bool.and_eq_true] at ho1 ho2
  have hid1 : '/' ∉ o1.id.toList.reverse := by
    simp [validResourceName_noSlash _ ho1.2]
  have hid2 : '/' ∉ o2.id.toList.reverse := by
    simp [validResourceName_noSlash _ ho2.2]
  have h2 := (seg_sep_eq hid1 hid2 h1).2
  have hk1 : '/' ∉ o1.kind.segment.toList.reverse := by
    simp [ownerKind_noSlash o1.kind]
  have hk2 : '/' ∉ o2.kind.segment.toList.reverse := by
    simp [ownerKind_noSlash o2.kind]
  have h3 := (seg_sep_eq hk1 hk2 h2).1
  have h4 := congrArg List.reverse h3
  simp only [List.reverse_reverse] at h4
  exact hk (ownerKind_segment_inj h4)

/-! ## `parseSnapshotURI` soundness and round-trip -/

private theorem splitOnChar_no_sep (sep : Char) (cs : List Char) :
    ∀ s ∈ splitOnChar sep cs, sep ∉ s := by
  induction cs with
  | nil => simp [splitOnChar]
  | cons c rest ih =>
      simp only [splitOnChar]
      by_cases hc : c = sep
      · simp only [hc, beq_self_eq_true, ↓reduceIte, List.mem_cons]
        rintro s (rfl | hs)
        · simp
        · exact ih s hs
      · simp only [beq_iff_eq, hc, ↓reduceIte]
        cases hsp : splitOnChar sep rest with
        | nil =>
            intro s hs
            simp only [List.mem_singleton] at hs
            subst hs
            simp [Ne.symm hc]
        | cons h t =>
            intro s hs
            simp only [List.mem_cons] at hs
            rcases hs with rfl | hs
            · simp only [List.mem_cons, not_or]
              exact ⟨Ne.symm hc, ih h (by simp [hsp])⟩
            · exact ih s (by simp [hsp, hs])

private theorem dropTrailingEmpty_sub (xs : List (List Char)) :
    ∀ s ∈ dropTrailingEmpty xs, s ∈ xs := by
  induction xs with
  | nil => simp [dropTrailingEmpty]
  | cons x rest ih =>
      cases rest with
      | nil =>
          cases x <;> simp [dropTrailingEmpty]
      | cons y ys =>
          simp only [dropTrailingEmpty, List.mem_cons]
          rintro s (rfl | hs)
          · exact Or.inl rfl
          · exact Or.inr (List.mem_cons.mp (ih s hs))

private theorem splitSchemePrefix_go_no_colon (cs sch tail : List Char)
    (h : splitSchemePrefix.go cs = some (sch, tail)) :
    ':' ∉ sch ∧ '/' ∉ sch := by
  induction cs generalizing sch tail with
  | nil => simp [splitSchemePrefix.go] at h
  | cons c rest ih =>
      by_cases hc : c = ':'
      · subst hc
        cases rest with
        | nil => simp [splitSchemePrefix.go] at h
        | cons c1 r1 =>
            cases r1 with
            | nil => simp [splitSchemePrefix.go] at h
            | cons c2 r2 =>
                by_cases h1 : c1 = '/' <;> by_cases h2 : c2 = '/'
                · subst h1; subst h2
                  simp only [splitSchemePrefix.go, Option.some.injEq, Prod.mk.injEq] at h
                  rcases h with ⟨rfl, _⟩; simp
                · simp [splitSchemePrefix.go, h1, h2] at h
                · simp [splitSchemePrefix.go, h1, h2] at h
                · simp [splitSchemePrefix.go, h1, h2] at h
      · by_cases hs : c = '/'
        · subst hs; simp [splitSchemePrefix.go] at h
        · rw [splitSchemePrefix.go] at h
          · cases hgo : splitSchemePrefix.go rest with
            | none => simp [hgo] at h
            | some p =>
                rcases p with ⟨sch', tail'⟩
                simp only [hgo, Option.some.injEq, Prod.mk.injEq] at h
                rcases ih sch' tail' hgo with ⟨hnc, hns⟩
                rw [← h.1]
                exact ⟨by simp [Ne.symm hc, hnc], by simp [Ne.symm hs, hns]⟩
          · intro _ heq _; exact hc heq
          · exact hc
          · exact hs

private theorem asciiLowerChar_ne_colon_slash (c : Char) (hc : c ≠ ':') (hs : c ≠ '/') :
    asciiLowerChar c ≠ ':' ∧ asciiLowerChar c ≠ '/' := by
  unfold asciiLowerChar isAsciiUpper
  split
  · next hu =>
      simp only [Bool.and_eq_true, decide_eq_true_eq] at hu
      have h1 : 65 ≤ c.toNat := hu.1
      have h2 : c.toNat ≤ 90 := hu.2
      have hv : Nat.isValidChar (c.toNat + 32) := by
        unfold Nat.isValidChar; omega
      have hval : (Char.ofNat (c.toNat + 32)).toNat = c.toNat + 32 := by
        simp [Char.ofNat, Char.ofNatAux, hv]
        omega
      have hcol : ':'.toNat = 58 := by decide
      have hsl : '/'.toNat = 47 := by decide
      constructor <;> (intro heq; have := congrArg Char.toNat heq; rw [hval] at this; omega)
  · exact ⟨hc, hs⟩

private theorem splitSchemePrefix_no_colon_slash (cs sch tail : List Char)
    (h : splitSchemePrefix cs = some (sch, tail)) :
    ':' ∉ sch ∧ '/' ∉ sch := by
  unfold splitSchemePrefix at h
  split at h
  · simp only [Option.some.injEq, Prod.mk.injEq] at h
    rw [← h.1]; simp
  · next _ =>
      cases hgo : splitSchemePrefix.go cs with
      | none => simp [hgo] at h
      | some p =>
          rcases p with ⟨rawSch, t⟩
          simp only [hgo] at h
          split at h
          · simp only [Option.some.injEq, Prod.mk.injEq] at h
            rcases splitSchemePrefix_go_no_colon cs rawSch t hgo with ⟨hnc, hns⟩
            rw [← h.1]
            constructor <;> intro hm <;>
              (rcases List.mem_map.mp hm with ⟨c, hc, hceq⟩
               have := asciiLowerChar_ne_colon_slash c (fun e => hnc (e ▸ hc)) (fun e => hns (e ▸ hc))
               first | exact this.1 hceq | exact this.2 hceq)
          · cases h

private theorem parseSnapshotURI_valid_aux (raw : String) (u : SnapshotURI)
    (h : parseSnapshotURI raw = .ok u) :
    u.owner.isValid = true
      ∧ u.loc.bucket ≠ ""
      ∧ '/' ∉ u.loc.bucket.toList
      ∧ ':' ∉ u.loc.scheme.toList
      ∧ '/' ∉ u.loc.scheme.toList
      ∧ (∀ s ∈ u.loc.segs, '/' ∉ s.toList)
      ∧ isValidResourceName u.snapName = true := by
  unfold parseSnapshotURI at h
  cases hsch : splitSchemePrefix raw.toList with
  | none => simp [hsch] at h
  | some sp =>
      rcases sp with ⟨sch, afterScheme⟩
      rw [hsch] at h
      dsimp only at h
      cases hsl : splitFirstSlash afterScheme with
      | none => simp [hsl] at h
      | some hp =>
          rcases hp with ⟨host, pathChars⟩
          rw [hsl] at h
          dsimp only at h
          split at h
          · cases h
          · next hok =>
              simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at hok
              rcases hok with ⟨⟨hhostne, hhostsafe⟩, _⟩
              split at h
              · cases h
              · next _ =>
                  have hsch_ok := splitSchemePrefix_no_colon_slash _ _ _ hsch
                  have hbucket_ne : String.ofList host ≠ "" := by
                    intro heq
                    have := congrArg String.toList heq
                    simp only [String.toList_ofList, String.toList_empty] at this
                    simp [this] at hhostne
                  have hbucket_ns : '/' ∉ (String.ofList host).toList := by
                    rw [String.toList_ofList]
                    intro hm
                    exact isHostSafeChar_ne_slash '/' (List.all_eq_true.mp hhostsafe '/' hm) rfl
                  have hseg_ns : ∀ s ∈ (dropTrailingEmpty (splitOnChar '/' pathChars)).map String.ofList,
                      '/' ∉ s.toList := by
                    intro s hs
                    rcases List.mem_map.mp hs with ⟨cs, hcs, rfl⟩
                    rw [String.toList_ofList]
                    exact splitOnChar_no_sep '/' pathChars cs (dropTrailingEmpty_sub _ cs hcs)
                  have hfilt_ns : ∀ (revLoc : List String),
                      (∀ s ∈ revLoc, s ∈ ((dropTrailingEmpty (splitOnChar '/' pathChars)).map String.ofList).reverse) →
                      ∀ s ∈ revLoc.reverse.filter (fun s => !s.isEmpty), '/' ∉ s.toList := by
                    intro revLoc hsub s hs
                    have hm := (List.mem_filter.mp hs).1
                    rw [List.mem_reverse] at hm
                    exact hseg_ns s (List.mem_reverse.mp (hsub s hm))
                  split at h
                  · next snap kSnap uid kKind asName kRoot revLoc hrev =>
                      split at h
                      · split at h
                        · next hv =>
                            simp only [Bool.and_eq_true] at hv
                            cases h
                            refine ⟨by simp [SnapshotOwner.isValid, actorOwner, hv.1.1, hv.1.2],
                              hbucket_ne, hbucket_ns, by simpa using hsch_ok.1,
                              by simpa using hsch_ok.2, ?_, hv.2⟩
                            exact hfilt_ns revLoc (fun s hs => by rw [hrev]; simp [hs])
                        · cases h
                      · split at h
                        · split at h
                          · next hv =>
                              simp only [Bool.and_eq_true] at hv
                              cases h
                              refine ⟨by simp [SnapshotOwner.isValid, tagOwner, hv.1, hv.2],
                                hbucket_ne, hbucket_ns, by simpa using hsch_ok.1,
                                by simpa using hsch_ok.2, ?_, hv.2⟩
                              exact hfilt_ns (asName :: kRoot :: revLoc) (fun s hs => by
                                rw [hrev]; simp only [List.mem_cons] at hs ⊢
                                rcases hs with rfl | rfl | hs <;> simp [*])
                          · cases h
                        · cases h
                  · next tagId kKind asName kRoot revLoc _ hrev =>
                      split at h
                      · split at h
                        · next hv =>
                            simp only [Bool.and_eq_true] at hv
                            cases h
                            refine ⟨by simp [SnapshotOwner.isValid, tagOwner, hv.1, hv.2],
                              hbucket_ne, hbucket_ns, by simpa using hsch_ok.1,
                              by simpa using hsch_ok.2, ?_, hv.2⟩
                            exact hfilt_ns revLoc (fun s hs => by rw [hrev]; simp [hs])
                        · cases h
                      · cases h
                  · cases h

theorem parseSnapshotURI_valid (raw : String) (u : SnapshotURI)
    (h : parseSnapshotURI raw = .ok u) :
    u.owner.isValid = true
      ∧ u.loc.bucket ≠ ""
      ∧ '/' ∉ u.loc.bucket.toList
      ∧ (∀ s ∈ u.loc.segs, '/' ∉ s.toList)
      ∧ isValidResourceName u.snapName = true := by
  rcases parseSnapshotURI_valid_aux raw u h with ⟨h1, h2, h3, _, _, h6, h7⟩
  exact ⟨h1, h2, h3, h6, h7⟩

private theorem splitOnChar_prepend_no_sep (sep : Char) (s : List Char) (rest : List Char)
    (hs : sep ∉ s) :
    splitOnChar sep (s ++ sep :: rest) = s :: splitOnChar sep rest := by
  induction s with
  | nil => simp [splitOnChar]
  | cons c cs ih =>
      have hc : c ≠ sep := fun e => hs (e ▸ List.mem_cons_self)
      have hcs : sep ∉ cs := fun m => hs (List.mem_cons_of_mem c m)
      simp [splitOnChar, hc, ih hcs]

private theorem splitOnChar_single (sep : Char) (s : List Char) (hs : sep ∉ s) :
    splitOnChar sep s = [s] := by
  induction s with
  | nil => rfl
  | cons c cs ih =>
      have hc : c ≠ sep := fun e => hs (e ▸ List.mem_cons_self)
      have hcs : sep ∉ cs := fun m => hs (List.mem_cons_of_mem c m)
      simp [splitOnChar, hc, ih hcs]

private theorem splitOnChar_joinSlashChars (xs : List (List Char))
    (hne : xs ≠ []) (hns : ∀ s ∈ xs, '/' ∉ s) :
    splitOnChar '/' (joinSlashChars xs) = xs := by
  induction xs with
  | nil => exact (hne rfl).elim
  | cons x rest ih =>
      cases rest with
      | nil =>
          simp only [joinSlashChars]
          exact splitOnChar_single '/' x (hns x List.mem_cons_self)
      | cons y ys =>
          simp only [joinSlashChars]
          rw [splitOnChar_prepend_no_sep '/' x _ (hns x List.mem_cons_self)]
          rw [ih (List.cons_ne_nil y ys) (fun s hs => hns s (List.mem_cons_of_mem x hs))]

private theorem dropTrailingEmpty_of_all_ne (xs : List (List Char))
    (h : ∀ s ∈ xs, s ≠ []) : dropTrailingEmpty xs = xs := by
  induction xs with
  | nil => rfl
  | cons x rest ih =>
      cases rest with
      | nil =>
          cases x with
          | nil => exact (h [] List.mem_cons_self rfl).elim
          | cons c cs => rfl
      | cons y ys =>
          simp only [dropTrailingEmpty]
          rw [ih (fun s hs => h s (List.mem_cons_of_mem x hs))]

private theorem splitFirstSlash_append (host path : List Char) (hns : '/' ∉ host) :
    splitFirstSlash (host ++ '/' :: path) = some (host, path) := by
  induction host with
  | nil => rfl
  | cons c cs ih =>
      have hc : c ≠ '/' := fun e => hns (e ▸ List.mem_cons_self)
      have hcs : '/' ∉ cs := fun m => hns (List.mem_cons_of_mem c m)
      simp only [List.cons_append]
      rw [splitFirstSlash]
      · rw [ih hcs]
      · exact hc

private theorem splitSchemePrefix_go_append (sch tail : List Char)
    (hnc : ':' ∉ sch) (hns : '/' ∉ sch) :
    splitSchemePrefix.go (sch ++ ':' :: '/' :: '/' :: tail) = some (sch, tail) := by
  induction sch with
  | nil => rfl
  | cons c cs ih =>
      have hc : c ≠ ':' := fun e => hnc (e ▸ List.mem_cons_self)
      have hs : c ≠ '/' := fun e => hns (e ▸ List.mem_cons_self)
      simp only [List.cons_append]
      rw [splitSchemePrefix.go]
      · rw [ih (fun m => hnc (List.mem_cons_of_mem c m)) (fun m => hns (List.mem_cons_of_mem c m))]
      · intro _ e _; exact hc e
      · exact hc
      · exact hs

private theorem joinSlashChars_append (xs ys : List (List Char)) (hx : xs ≠ []) (hy : ys ≠ []) :
    joinSlashChars (xs ++ ys) = joinSlashChars xs ++ '/' :: joinSlashChars ys := by
  induction xs with
  | nil => exact (hx rfl).elim
  | cons x rest ih =>
      cases rest with
      | nil =>
          cases ys with
          | nil => exact (hy rfl).elim
          | cons y yrest => rfl
      | cons z zs =>
          simp only [List.cons_append, joinSlashChars, List.append_assoc]
          exact congrArg (fun t => x ++ '/' :: t) (ih (List.cons_ne_nil z zs))

private theorem isLocSegChar_pathSafe (c : Char) (h : isLocSegChar c = true) :
    isPathSafeChar c = true := by
  simp only [isLocSegChar, isAsciiUpper, isAsciiLower, isAsciiDigit, Bool.or_eq_true,
    Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq] at h
  simp only [isPathSafeChar, isAsciiControl, Bool.and_eq_true, bne_iff_ne, Bool.not_eq_true',
    Bool.or_eq_false_iff, decide_eq_false_iff_not, beq_eq_false_iff_ne]
  have hnat : (48 ≤ c.toNat ∧ c.toNat ≤ 57) ∨ (65 ≤ c.toNat ∧ c.toNat ≤ 90)
      ∨ (97 ≤ c.toNat ∧ c.toNat ≤ 122) ∨ c.toNat = 95 ∨ c.toNat = 45 := by
    rcases h with (((⟨a, b⟩ | ⟨a, b⟩) | ⟨a, b⟩) | rfl) | rfl
    · exact Or.inr (Or.inl ⟨a, b⟩)
    · exact Or.inr (Or.inr (Or.inl ⟨a, b⟩))
    · exact Or.inl ⟨a, b⟩
    · exact Or.inr (Or.inr (Or.inr (Or.inl (by decide))))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (by decide))))
  have hc1 : '\\'.toNat = 92 := by decide
  have hc2 : '?'.toNat = 63 := by decide
  have hc3 : '#'.toNat = 35 := by decide
  have hc4 : '%'.toNat = 37 := by decide
  refine ⟨⟨⟨⟨?_, ?_⟩, ?_⟩, ?_⟩, by omega, by omega⟩ <;>
    (intro e; have := congrArg Char.toNat e; omega)

private theorem isLocSegChar_not_dot_space (c : Char) (h : isLocSegChar c = true) :
    c ≠ '.' ∧ c ≠ ' ' := by
  constructor <;> (intro e; subst e; revert h; decide)

private theorem isDNS1123Char_isLocSegChar (c : Char) (h : isDNS1123Char c = true) :
    isLocSegChar c = true := by
  simp only [isDNS1123Char, isAsciiLowerAlnum, isLocSegChar, Bool.or_eq_true] at h ⊢
  rcases h with (h | h) | h <;> simp [h]

private theorem isBucketChar_hostSafe (c : Char) (h : isBucketChar c = true) :
    isHostSafeChar c = true := by
  simp only [isBucketChar, isAsciiLowerAlnum, isAsciiLower, isAsciiDigit, Bool.or_eq_true,
    Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq] at h
  simp only [isHostSafeChar, isAsciiControl, Bool.and_eq_true, bne_iff_ne, Bool.not_eq_true',
    Bool.or_eq_false_iff, decide_eq_false_iff_not, beq_eq_false_iff_ne]
  have hnat : (48 ≤ c.toNat ∧ c.toNat ≤ 57) ∨ (97 ≤ c.toNat ∧ c.toNat ≤ 122)
      ∨ c.toNat = 46 ∨ c.toNat = 95 ∨ c.toNat = 45 := by
    rcases h with (((⟨a, b⟩ | ⟨a, b⟩) | rfl) | rfl) | rfl
    · exact Or.inr (Or.inl ⟨a, b⟩)
    · exact Or.inl ⟨a, b⟩
    · exact Or.inr (Or.inr (Or.inl (by decide)))
    · exact Or.inr (Or.inr (Or.inr (Or.inl (by decide))))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (by decide))))
  have hc1 : '/'.toNat = 47 := by decide
  have hc2 : '@'.toNat = 64 := by decide
  have hc3 : '\\'.toNat = 92 := by decide
  have hc4 : '?'.toNat = 63 := by decide
  have hc5 : '#'.toNat = 35 := by decide
  have hc6 : '%'.toNat = 37 := by decide
  have hc7 : ' '.toNat = 32 := by decide
  refine ⟨⟨⟨⟨⟨⟨⟨?_, ?_⟩, ?_⟩, ?_⟩, ?_⟩, ?_⟩, ?_⟩, by omega, by omega⟩ <;>
    (intro e; have := congrArg Char.toNat e; omega)

private theorem joinSlashChars_all_pathSafe (xs : List (List Char))
    (h : ∀ s ∈ xs, ∀ c ∈ s, isPathSafeChar c = true) :
    (joinSlashChars xs).all isPathSafeChar = true := by
  rw [List.all_eq_true]
  induction xs with
  | nil => simp [joinSlashChars]
  | cons x rest ih =>
      cases rest with
      | nil => exact h x List.mem_cons_self
      | cons y ys =>
          simp only [joinSlashChars, List.mem_append, List.mem_cons]
          rintro c (hx | rfl | hr)
          · exact h x List.mem_cons_self c hx
          · decide
          · exact ih (fun s hs => h s (List.mem_cons_of_mem x hs)) c hr

private theorem validResourceName_all_locSeg (s : String) (h : isValidResourceName s = true) :
    ∀ c ∈ s.toList, isLocSegChar c = true := by
  unfold isValidResourceName isValidResourceNameChars at h
  cases hcs : s.toList with
  | nil => simp [hcs] at h
  | cons first rest =>
      rw [hcs] at h
      simp only [Bool.and_eq_true, List.all_eq_true] at h
      intro c hc
      exact isDNS1123Char_isLocSegChar c (h.2 c hc)

theorem parseSnapshotURI_roundtrip (u : SnapshotURI)
    (hsch : isValidSchemeChars u.loc.scheme.toList = true)
    (hlow : asciiLower u.loc.scheme = u.loc.scheme)
    (hloc : isValidLocation u.loc = true)
    (ho : u.owner.isValid = true)
    (hsnap : isValidResourceName u.snapName = true)
    (htag : u.owner.kind = .tags → u.snapName = u.owner.id) :
    parseSnapshotURI (renderSnapshotURI u) = .ok u := by
  rcases u with ⟨⟨scheme, bucket, segs⟩, ⟨kind, asName, id⟩, snapName⟩
  dsimp only at hsch hlow hloc ho hsnap htag
  simp only [isValidLocation, isValidBucket, isValidLocationSeg, Bool.and_eq_true,
    List.all_eq_true, Bool.not_eq_true'] at hloc
  rcases hloc with ⟨⟨⟨⟨hbne, _⟩, _⟩, hbchars⟩, hsegs⟩
  simp only [SnapshotOwner.isValid, Bool.and_eq_true] at ho
  have hsch_ne : scheme.isEmpty = false := by
    cases hcs : scheme.toList with
    | nil => simp [isValidSchemeChars, hcs] at hsch
    | cons c cs => simp [← String.toList_eq_nil_iff, hcs]
  have hsch_nc_ns : ':' ∉ scheme.toList ∧ '/' ∉ scheme.toList := by
    cases hcs : scheme.toList with
    | nil => simp [isValidSchemeChars, hcs] at hsch
    | cons c cs =>
        rw [hcs] at hsch
        simp only [isValidSchemeChars, Bool.and_eq_true, List.all_eq_true] at hsch
        have hc_sc : isSchemeChar c = true := by
          simp only [isSchemeChar, Bool.or_eq_true] at hsch ⊢
          rcases hsch.1 with h | h <;> simp [h]
        constructor <;> intro hm <;>
          (rcases List.mem_cons.mp hm with he | hm'
           · first
             | exact isSchemeChar_ne_colon c hc_sc he.symm
             | exact isSchemeChar_ne_slash c hc_sc he.symm
           · first
             | exact isSchemeChar_ne_colon ':' (hsch.2 ':' hm') rfl
             | exact isSchemeChar_ne_slash '/' (hsch.2 '/' hm') rfl)
  have hsch_split : ∀ tail,
      splitSchemePrefix (scheme.toList ++ ':' :: '/' :: '/' :: tail) =
        some (scheme.toList, tail) := by
    intro tail
    have hmap : scheme.toList.map asciiLowerChar = scheme.toList := by
      have := congrArg String.toList hlow
      simpa [asciiLower] using this
    unfold splitSchemePrefix
    split
    · next rest heq =>
        cases hcs : scheme.toList with
        | nil => simp [isValidSchemeChars, hcs] at hsch
        | cons c cs =>
            rw [hcs] at heq
            simp only [List.cons_append, List.cons.injEq] at heq
            exact (hsch_nc_ns.2 (by rw [hcs, heq.1]; exact List.mem_cons_self)).elim
    · rw [splitSchemePrefix_go_append _ _ hsch_nc_ns.1 hsch_nc_ns.2]
      simp [hsch, hmap]
  have hhost_ne : bucket.toList.isEmpty = false := by
    cases hcs : bucket.toList with
    | nil =>
        have : bucket = "" := string_eq_of_toList_eq (by simp [hcs])
        simp [this] at hbne
    | cons _ _ => rfl
  have hhost_ns : '/' ∉ bucket.toList := fun hm => isBucketChar_ne_slash '/' (hbchars '/' hm) rfl
  have hhost_safe : bucket.toList.all isHostSafeChar = true :=
    List.all_eq_true.mpr (fun c hc => isBucketChar_hostSafe c (hbchars c hc))
  have hsegs_filt : segs.filter (fun s => !s.isEmpty) = segs := by
    apply List.filter_eq_self.mpr
    intro s hs
    simp [(hsegs s hs).1.1]
  have hsegs_ok : ∀ s ∈ segs, s.toList ≠ [] ∧ ∀ c ∈ s.toList, isLocSegChar c = true := by
    intro s hs
    refine ⟨?_, (hsegs s hs).1.2⟩
    intro heq
    have : s = "" := string_eq_of_toList_eq (by simp [heq])
    have hne := (hsegs s hs).1.1
    simp [this] at hne
  have hsep : "://".toList = [':', '/', '/'] := by decide
  have hsl : "/".toList = ['/'] := by decide
  have hpath_props : ∀ (full : List String),
      full ≠ [] →
      (∀ s ∈ full, s.toList ≠ [] ∧ ∀ c ∈ s.toList, isLocSegChar c = true) →
      (joinSlashChars (full.map String.toList)).all isPathSafeChar = true
        ∧ dropTrailingEmpty (splitOnChar '/' (joinSlashChars (full.map String.toList))) =
            full.map String.toList
        ∧ (full.map String.toList).any isDotOrSpaceOnly = false := by
    intro full hfne hfok
    have hmne : full.map String.toList ≠ [] := by simp [hfne]
    refine ⟨?_, ?_, ?_⟩
    · apply joinSlashChars_all_pathSafe
      intro cs hcs c hc
      rcases List.mem_map.mp hcs with ⟨s, hs, rfl⟩
      exact isLocSegChar_pathSafe c ((hfok s hs).2 c hc)
    · rw [splitOnChar_joinSlashChars _ hmne (by
        intro cs hcs
        rcases List.mem_map.mp hcs with ⟨s, hs, rfl⟩
        intro hm
        exact isLocSegChar_ne_slash '/' ((hfok s hs).2 '/' hm) rfl)]
      apply dropTrailingEmpty_of_all_ne
      intro cs hcs
      rcases List.mem_map.mp hcs with ⟨s, hs, rfl⟩
      exact (hfok s hs).1
    · rw [List.any_eq_false]
      intro cs hcs
      rcases List.mem_map.mp hcs with ⟨s, hs, rfl⟩
      rcases hfok s hs with ⟨hne, hall⟩
      cases hcl : s.toList with
      | nil => exact (hne hcl).elim
      | cons c rest =>
          have hnd := isLocSegChar_not_dot_space c (hall c (by simp [hcl]))
          simp [isDotOrSpaceOnly, hnd.1, hnd.2]
  have hmap_ofList : ∀ (xs : List String), (xs.map String.toList).map String.ofList = xs := by
    intro xs; simp [List.map_map]
  cases kind with
  | actors =>
      let full := segs ++ [atespacesSeg, asName, actorsSeg, id, snapshotsSeg, snapName]
      have hrender : (renderSnapshotURI ⟨⟨scheme, bucket, segs⟩, ⟨.actors, asName, id⟩, snapName⟩).toList =
          scheme.toList ++ ':' :: '/' :: '/' ::
            (bucket.toList ++ '/' :: joinSlashChars (full.map String.toList)) := by
        have hjoin : joinSlashChars (full.map String.toList) =
            joinSlashChars ((segs ++ [atespacesSeg, asName, actorsSeg, id]).map String.toList)
              ++ '/' :: (snapshotsSeg.toList ++ '/' :: snapName.toList) := by
          have : full = (segs ++ [atespacesSeg, asName, actorsSeg, id]) ++ [snapshotsSeg, snapName] := by
            simp [full, List.append_assoc]
          rw [this, List.map_append, joinSlashChars_append _ _ (by simp) (by simp)]
          rfl
        simp [renderSnapshotURI, mkOwnerPfx, StoragePfx.uri, StoragePfx.isZero, hsch_ne,
          ownerPathNoSlash, ownerSegs, OwnerKind.segment, joinSlash, String.toList_append,
          hsep, hsl, hjoin, List.append_assoc]
      have hfok : ∀ s ∈ full, s.toList ≠ [] ∧ ∀ c ∈ s.toList, isLocSegChar c = true := by
        intro s hs
        simp only [full, List.mem_append, List.mem_cons, List.not_mem_nil, or_false] at hs
        rcases hs with hs | rfl | rfl | rfl | rfl | rfl | rfl
        · exact hsegs_ok s hs
        · exact ⟨by decide, by decide⟩
        · exact ⟨validResourceName_nonempty _ ho.1, validResourceName_all_locSeg _ ho.1⟩
        · exact ⟨by decide, by decide⟩
        · exact ⟨validResourceName_nonempty _ ho.2, validResourceName_all_locSeg _ ho.2⟩
        · exact ⟨by decide, by decide⟩
        · exact ⟨validResourceName_nonempty _ hsnap, validResourceName_all_locSeg _ hsnap⟩
      rcases hpath_props full (by simp [full]) hfok with ⟨hps, hdrop, hdot⟩
      unfold parseSnapshotURI
      rw [hrender, hsch_split]
      dsimp only
      rw [splitFirstSlash_append _ _ hhost_ns]
      simp only [hhost_ne, hhost_safe, hps, Bool.not_true, Bool.or_self, Bool.false_eq_true,
        ↓reduceIte, hdrop, hdot, hmap_ofList]
      simp [full, ho.1, ho.2, hsnap, hsegs_filt, actorOwner]
  | tags =>
      have hsnap_eq := htag rfl
      subst snapName
      let full := segs ++ [atespacesSeg, asName, tagsSeg, id]
      have hrender : (renderSnapshotURI ⟨⟨scheme, bucket, segs⟩, ⟨.tags, asName, id⟩, id⟩).toList =
          scheme.toList ++ ':' :: '/' :: '/' ::
            (bucket.toList ++ '/' :: joinSlashChars (full.map String.toList)) := by
        simp [renderSnapshotURI, mkOwnerPfx, StoragePfx.uri, StoragePfx.isZero, hsch_ne,
          ownerPathNoSlash, ownerSegs, OwnerKind.segment, joinSlash, String.toList_append,
          hsep, hsl, full, List.append_assoc]
      have hfok : ∀ s ∈ full, s.toList ≠ [] ∧ ∀ c ∈ s.toList, isLocSegChar c = true := by
        intro s hs
        simp only [full, List.mem_append, List.mem_cons, List.not_mem_nil, or_false] at hs
        rcases hs with hs | rfl | rfl | rfl | rfl
        · exact hsegs_ok s hs
        · exact ⟨by decide, by decide⟩
        · exact ⟨validResourceName_nonempty _ ho.1, validResourceName_all_locSeg _ ho.1⟩
        · exact ⟨by decide, by decide⟩
        · exact ⟨validResourceName_nonempty _ ho.2, validResourceName_all_locSeg _ ho.2⟩
      rcases hpath_props full (by simp [full]) hfok with ⟨hps, hdrop, hdot⟩
      unfold parseSnapshotURI
      rw [hrender, hsch_split]
      dsimp only
      rw [splitFirstSlash_append _ _ hhost_ns]
      have hrev_eq : full.reverse = id :: tagsSeg :: asName :: atespacesSeg :: segs.reverse := by
        simp [full]
      have hts : (tagsSeg == snapshotsSeg) = false := by decide
      simp only [hhost_ne, hhost_safe, hps, Bool.not_true, Bool.or_self, Bool.false_eq_true,
        ↓reduceIte, hdrop, hdot, hmap_ofList, hrev_eq]
      cases hsr : segs.reverse with
      | nil =>
          have hsn : segs = [] := by
            have := congrArg List.reverse hsr; simpa using this
          simp [ho.1, ho.2, hsn, tagOwner]
      | cons r1 rs =>
          cases rs with
          | nil =>
              have hsn : [r1] = segs := by
                have := congrArg List.reverse hsr; simpa using this.symm
              simp [ho.1, ho.2, hsn, hsegs_filt, hsr, tagOwner]
          | cons r2 rs2 =>
              have hsn : (r1 :: r2 :: rs2).reverse = segs := by
                rw [← hsr, List.reverse_reverse]
              simp [hts, ho.1, ho.2, hsn, hsegs_filt, tagOwner]

/-! ## `actorscope` (`fromActor`) proofs -/

private theorem mem_addUniqueGrant (acc : List Grant) (g x : Grant) :
    x ∈ addUniqueGrant acc g ↔ x ∈ acc ∨ x = g := by
  unfold addUniqueGrant
  split
  · next hc =>
      have hg : g ∈ acc := List.contains_iff_mem.mp hc
      constructor
      · exact Or.inl
      · rintro (hx | rfl) <;> assumption
  · simp

private theorem nodup_addUniqueGrant (acc : List Grant) (g : Grant) (h : acc.Nodup) :
    (addUniqueGrant acc g).Nodup := by
  unfold addUniqueGrant
  split
  · exact h
  · next hc =>
      have hng : g ∉ acc := by
        intro hm; exact hc (List.contains_iff_mem.mpr hm)
      rw [List.nodup_append]
      exact ⟨h, by simp, fun a ha b hb => by
        simp only [List.mem_singleton] at hb
        subst hb; intro heq; exact hng (heq ▸ ha)⟩

private theorem mem_insertGrant (g x : Grant) (xs : List Grant) :
    x ∈ insertGrant g xs ↔ x = g ∨ x ∈ xs := by
  induction xs with
  | nil => simp [insertGrant]
  | cons h t ih =>
      simp only [insertGrant]
      split
      · simp
      · simp only [List.mem_cons, ih]
        constructor <;> rintro (hx | hx | hx) <;> simp [hx]

private theorem mem_sortGrants (x : Grant) (xs : List Grant) :
    x ∈ sortGrants xs ↔ x ∈ xs := by
  induction xs with
  | nil => rfl
  | cons g rest ih => simp [sortGrants, mem_insertGrant, ih]

private theorem nodup_insertGrant (g : Grant) (xs : List Grant)
    (h : xs.Nodup) (hng : g ∉ xs) : (insertGrant g xs).Nodup := by
  induction xs with
  | nil => simp [insertGrant]
  | cons hd tl ih =>
      simp only [insertGrant]
      split
      · exact List.nodup_cons.mpr ⟨hng, h⟩
      · rcases List.nodup_cons.mp h with ⟨hhd, htl⟩
        simp only [List.mem_cons, not_or] at hng
        apply List.nodup_cons.mpr
        refine ⟨?_, ih htl hng.2⟩
        rw [mem_insertGrant]
        rintro (rfl | hm)
        · exact hng.1 rfl
        · exact hhd hm

private theorem nodup_sortGrants (xs : List Grant) (h : xs.Nodup) :
    (sortGrants xs).Nodup := by
  induction xs with
  | nil => simp [sortGrants]
  | cons g rest ih =>
      rcases List.nodup_cons.mp h with ⟨hg, hr⟩
      exact nodup_insertGrant g (sortGrants rest) (ih hr) (by rwa [mem_sortGrants])

private theorem access_rank_inj {a b : Access} (h : a.rank = b.rank) : a = b := by
  cases a <;> cases b <;> first | rfl | (simp [Access.rank] at h)

private theorem string_lt_trans {a b c : String} (h1 : a < b) (h2 : b < c) : a < c :=
  Std.lt_trans h1 h2

private theorem string_lt_trichotomy (a b : String) : a < b ∨ a = b ∨ b < a := by
  by_cases h1 : a < b
  · exact Or.inl h1
  · by_cases h2 : a = b
    · exact Or.inr (Or.inl h2)
    · exact Or.inr (Or.inr (by
        have hle : b ≤ a := Std.not_lt.mp h1
        exact Std.lt_of_le_of_ne hle (Ne.symm h2)))

private theorem grantLt_trans {a b c : Grant}
    (h1 : grantLt a b = true) (h2 : grantLt b c = true) : grantLt a c = true := by
  unfold grantLt at h1 h2 ⊢
  by_cases hab : a.access = b.access <;> by_cases hbc : b.access = c.access
  · simp only [bne_iff_ne, ne_eq, hab, hbc, not_true_eq_false, ↓reduceIte,
      decide_eq_true_eq] at h1 h2 ⊢
    exact string_lt_trans h1 h2
  · have hac : a.access ≠ c.access := hab ▸ hbc
    simp only [bne_iff_ne, ne_eq, hbc, hac, not_false_eq_true, ↓reduceIte,
      decide_eq_true_eq] at h2 ⊢
    rwa [hab]
  · have hac : a.access ≠ c.access := hbc ▸ hab
    simp only [bne_iff_ne, ne_eq, hab, hac, not_false_eq_true, ↓reduceIte,
      decide_eq_true_eq] at h1 ⊢
    rwa [← hbc]
  · simp only [bne_iff_ne, ne_eq, hab, hbc, not_false_eq_true, ↓reduceIte,
      decide_eq_true_eq] at h1 h2
    have hlt : c.access.rank < a.access.rank := Nat.lt_trans h2 h1
    have hac : a.access ≠ c.access := fun e => by rw [e] at hlt; exact Nat.lt_irrefl _ hlt
    simp [hac, hlt]

private theorem grantLt_of_not_lt {a b : Grant}
    (hnot : grantLt a b = false)
    (hne : a.access ≠ b.access ∨ a.pfx.uri ≠ b.pfx.uri) :
    grantLt b a = true := by
  unfold grantLt at hnot ⊢
  by_cases hab : a.access = b.access
  · simp only [bne_iff_ne, ne_eq, hab, not_true_eq_false, ↓reduceIte,
      decide_eq_false_iff_not, decide_eq_true_eq] at hnot ⊢
    rcases hne with h | h
    · exact (h hab).elim
    · rcases string_lt_trichotomy a.pfx.uri b.pfx.uri with h1 | h2 | h3
      · exact (hnot h1).elim
      · exact (h h2).elim
      · exact h3
  · have hba : b.access ≠ a.access := Ne.symm hab
    simp only [bne_iff_ne, ne_eq, hab, hba, not_false_eq_true, ↓reduceIte,
      decide_eq_false_iff_not, decide_eq_true_eq] at hnot ⊢
    have hrne : a.access.rank ≠ b.access.rank := fun e => hab (access_rank_inj e)
    omega

private theorem pairwise_insertGrant (g : Grant) (xs : List Grant)
    (hp : xs.Pairwise (fun a b => grantLt a b = true))
    (hkey : ∀ x ∈ xs, g.access ≠ x.access ∨ g.pfx.uri ≠ x.pfx.uri) :
    (insertGrant g xs).Pairwise (fun a b => grantLt a b = true) := by
  induction xs with
  | nil => simp [insertGrant]
  | cons hd tl ih =>
      simp only [insertGrant]
      rcases List.pairwise_cons.mp hp with ⟨hhd, htl⟩
      by_cases hlt : grantLt g hd = true
      · simp only [hlt, ↓reduceIte]
        apply List.pairwise_cons.mpr
        refine ⟨?_, hp⟩
        intro x hx
        rcases List.mem_cons.mp hx with rfl | hx
        · exact hlt
        · exact grantLt_trans hlt (hhd x hx)
      · have hfalse : grantLt g hd = false := Bool.eq_false_iff.mpr hlt
        simp only [hfalse, Bool.false_eq_true, ↓reduceIte]
        apply List.pairwise_cons.mpr
        refine ⟨?_, ih htl (fun x hx => hkey x (List.mem_cons_of_mem hd hx))⟩
        intro x hx
        rcases (mem_insertGrant g x tl).mp hx with rfl | hx
        · exact grantLt_of_not_lt hfalse (hkey hd List.mem_cons_self)
        · exact hhd x hx

private theorem pairwise_sortGrants (xs : List Grant)
    (hnd : xs.Nodup)
    (hinj : ∀ a ∈ xs, ∀ b ∈ xs, a.access = b.access → a.pfx.uri = b.pfx.uri → a = b) :
    (sortGrants xs).Pairwise (fun a b => grantLt a b = true) := by
  induction xs with
  | nil => simp [sortGrants]
  | cons g rest ih =>
      rcases List.nodup_cons.mp hnd with ⟨hg, hr⟩
      apply pairwise_insertGrant
      · exact ih hr (fun a ha b hb => hinj a (List.mem_cons_of_mem g ha) b (List.mem_cons_of_mem g hb))
      · intro x hx
        have hxr : x ∈ rest := (mem_sortGrants x rest).mp hx
        by_cases ha : g.access = x.access
        · right; intro hu
          exact hg (hinj g List.mem_cons_self x (List.mem_cons_of_mem g hxr) ha hu ▸ hxr)
        · exact Or.inl ha

private def pfxWellFormed (p : StoragePfx) : Prop :=
  p.bucket ≠ "" ∧ '/' ∉ p.bucket.toList ∧ ':' ∉ p.scheme.toList ∧ '/' ∉ p.scheme.toList

private theorem storagePfx_uri_inj {p1 p2 : StoragePfx}
    (h1 : pfxWellFormed p1) (h2 : pfxWellFormed p2) (heq : p1.uri = p2.uri) : p1 = p2 := by
  rcases h1 with ⟨hb1, hns1, hnc1, hss1⟩
  rcases h2 with ⟨hb2, hns2, hnc2, hss2⟩
  have hz1 : p1.isZero = false := by simp [StoragePfx.isZero, String.isEmpty_iff, hb1]
  have hz2 : p2.isZero = false := by simp [StoragePfx.isZero, String.isEmpty_iff, hb2]
  have hl := congrArg String.toList heq
  have hsep : "://".toList = [':', '/', '/'] := by decide
  have hds : "//".toList = ['/', '/'] := by decide
  have hsl : "/".toList = ['/'] := by decide
  simp only [StoragePfx.uri, hz1, hz2, Bool.false_eq_true, ↓reduceIte] at hl
  by_cases hs1 : p1.scheme.isEmpty = true <;> by_cases hs2 : p2.scheme.isEmpty = true
  · simp only [hs1, hs2, ↓reduceIte, String.toList_append, hds, hsl,
      List.append_assoc, List.cons_append, List.nil_append, List.cons.injEq, true_and] at hl
    rcases seg_sep_eq hns1 hns2 hl with ⟨hb, hp⟩
    have e1 : p1.scheme = "" := String.isEmpty_iff.mp hs1
    have e2 : p2.scheme = "" := String.isEmpty_iff.mp hs2
    cases p1; cases p2
    simp only [StoragePfx.mk.injEq]
    exact ⟨e1.trans e2.symm, string_eq_of_toList_eq hb, string_eq_of_toList_eq hp⟩
  · simp only [hs1, hs2, Bool.false_eq_true, ↓reduceIte, String.toList_append, hds, hsep, hsl,
      List.append_assoc, List.cons_append, List.nil_append] at hl
    cases hcs : p2.scheme.toList with
    | nil => exact (hs2 (String.isEmpty_iff.mpr (string_eq_of_toList_eq (by simp [hcs])))).elim
    | cons c cs =>
        rw [hcs] at hl
        simp only [List.cons_append, List.cons.injEq] at hl
        exact (hss2 (by rw [hcs, ← hl.1]; exact List.mem_cons_self)).elim
  · simp only [hs1, hs2, Bool.false_eq_true, ↓reduceIte, String.toList_append, hds, hsep, hsl,
      List.append_assoc, List.cons_append, List.nil_append] at hl
    cases hcs : p1.scheme.toList with
    | nil => exact (hs1 (String.isEmpty_iff.mpr (string_eq_of_toList_eq (by simp [hcs])))).elim
    | cons c cs =>
        rw [hcs] at hl
        simp only [List.cons_append, List.cons.injEq] at hl
        exact (hss1 (by rw [hcs, hl.1]; exact List.mem_cons_self)).elim
  · simp only [hs1, hs2, Bool.false_eq_true, ↓reduceIte, String.toList_append, hsep, hsl,
      List.append_assoc, List.cons_append, List.nil_append] at hl
    rcases seg_sep_eq hnc1 hnc2 hl with ⟨hsch, hrest⟩
    simp only [List.cons.injEq, true_and] at hrest
    rcases seg_sep_eq hns1 hns2 hrest with ⟨hb, hp⟩
    cases p1; cases p2
    simp only [StoragePfx.mk.injEq]
    exact ⟨string_eq_of_toList_eq hsch, string_eq_of_toList_eq hb, string_eq_of_toList_eq hp⟩

private def validGrantFrom (self : SnapshotOwner) (snaps : List SnapshotGen) (g : Grant) : Prop :=
  (g.access = .readWrite ∧ self.isValid = true ∧
    ∃ gen ∈ snaps, ∃ u, parseSnapshotURI gen.uri = .ok u ∧ g.pfx = mkOwnerPfx u.loc self)
  ∨
  (g.access = .readOnly ∧
    ∃ gen ∈ snaps, ∃ u, gen.owner = .tag ∧ gen.durableState = .completed ∧
      parseSnapshotURI gen.uri = .ok u ∧ u.owner.kind = .tags ∧
      g.pfx = mkOwnerPfx u.loc u.owner)

private theorem validGrantFrom_cons {self : SnapshotOwner} {gen : SnapshotGen}
    {rest : List SnapshotGen} {g : Grant} (h : validGrantFrom self rest g) :
    validGrantFrom self (gen :: rest) g := by
  rcases h with ⟨ha, hv, g', hg', u, hu, hp⟩ | ⟨ha, g', hg', u, ho, hs, hu, hk, hp⟩
  · exact Or.inl ⟨ha, hv, g', List.mem_cons_of_mem gen hg', u, hu, hp⟩
  · exact Or.inr ⟨ha, g', List.mem_cons_of_mem gen hg', u, ho, hs, hu, hk, hp⟩

private theorem collectGrants_inv (self : SnapshotOwner) (acc : List Grant)
    (snaps : List SnapshotGen) (out : List Grant)
    (hnd : acc.Nodup)
    (h : collectGrants self acc snaps = .ok out) :
    out.Nodup ∧ ∀ g ∈ out, g ∈ acc ∨ validGrantFrom self snaps g := by
  induction snaps generalizing acc with
  | nil =>
      simp only [collectGrants, Except.ok.injEq] at h
      subst h
      exact ⟨hnd, fun g hg => Or.inl hg⟩
  | cons gen rest ih =>
      unfold collectGrants at h
      split at h
      · rcases ih acc hnd h with ⟨hout, hmem⟩
        exact ⟨hout, fun g hg => (hmem g hg).imp id validGrantFrom_cons⟩
      · cases hp : parseSnapshotURI gen.uri with
        | error e => simp [hp] at h
        | ok parsed =>
            rw [hp] at h
            dsimp only at h
            cases hown : ownerPfx parsed.loc self with
            | error e => simp [hown] at h
            | ok own =>
                rw [hown] at h
                have hown_info : self.isValid = true ∧ own = mkOwnerPfx parsed.loc self := by
                  unfold ownerPfx at hown
                  split at hown
                  · cases hown
                  · next hv =>
                      split at hown
                      · cases hown
                      · cases hown
                        exact ⟨by simpa using hv, rfl⟩
                let rwG : Grant := { pfx := own, access := .readWrite }
                have hnd1 : (addUniqueGrant acc rwG).Nodup := nodup_addUniqueGrant acc rwG hnd
                have hrw_valid : validGrantFrom self (gen :: rest) rwG :=
                  Or.inl ⟨rfl, hown_info.1, gen, List.mem_cons_self, parsed, hp, hown_info.2⟩
                dsimp only at h
                cases hgo : gen.owner with
                | actor =>
                    rw [hgo] at h
                    rcases ih _ hnd1 h with ⟨hout, hmem⟩
                    refine ⟨hout, fun g hg => ?_⟩
                    rcases hmem g hg with hm | hv
                    · rcases (mem_addUniqueGrant acc rwG g).mp hm with ha | rfl
                      · exact Or.inl ha
                      · exact Or.inr hrw_valid
                    · exact Or.inr (validGrantFrom_cons hv)
                | tag =>
                    rw [hgo] at h
                    dsimp only at h
                    split at h
                    · cases h
                    · next hk =>
                        have hk' : parsed.owner.kind = .tags := by simpa using hk
                        split at h
                        · rcases ih _ hnd1 h with ⟨hout, hmem⟩
                          refine ⟨hout, fun g hg => ?_⟩
                          rcases hmem g hg with hm | hv
                          · rcases (mem_addUniqueGrant acc rwG g).mp hm with ha | rfl
                            · exact Or.inl ha
                            · exact Or.inr hrw_valid
                          · exact Or.inr (validGrantFrom_cons hv)
                        · next hst =>
                            have hst' : gen.durableState = .completed := by simpa using hst
                            let roG : Grant := { pfx := parsed.ownerPfx, access := .readOnly }
                            have hnd2 := nodup_addUniqueGrant _ roG hnd1
                            rcases ih _ hnd2 h with ⟨hout, hmem⟩
                            refine ⟨hout, fun g hg => ?_⟩
                            rcases hmem g hg with hm | hv
                            · rcases (mem_addUniqueGrant _ roG g).mp hm with hm1 | rfl
                              · rcases (mem_addUniqueGrant acc rwG g).mp hm1 with ha | rfl
                                · exact Or.inl ha
                                · exact Or.inr hrw_valid
                              · exact Or.inr (Or.inr ⟨rfl, gen, List.mem_cons_self, parsed,
                                  hgo, hst', hp, hk', rfl⟩)
                            · exact Or.inr (validGrantFrom_cons hv)
                | unspecified => simp [hgo] at h
                | unknown => simp [hgo] at h

private theorem fromActor_inv (a : Actor) (gs : List Grant) (h : fromActor a = .ok gs) :
    gs.Nodup ∧ ∀ g ∈ gs, validGrantFrom (actorOwner a.atespace a.uid) a.snapshots g := by
  unfold fromActor at h
  cases hc : collectGrants (actorOwner a.atespace a.uid) [] a.snapshots with
  | error e => simp [hc] at h
  | ok raw =>
      simp only [hc, Except.ok.injEq] at h
      subst h
      rcases collectGrants_inv _ [] _ raw List.nodup_nil hc with ⟨hnd, hmem⟩
      refine ⟨nodup_sortGrants raw hnd, fun g hg => ?_⟩
      rcases hmem g ((mem_sortGrants g raw).mp hg) with hm | hv
      · cases hm
      · exact hv

theorem fromActor_nodup (a : Actor) (gs : List Grant) (h : fromActor a = .ok gs) :
    gs.Nodup :=
  (fromActor_inv a gs h).1

theorem fromActor_access_known (a : Actor) (gs : List Grant) (h : fromActor a = .ok gs) :
    ∀ g ∈ gs, g.access = .readOnly ∨ g.access = .readWrite := by
  intro g hg
  rcases (fromActor_inv a gs h).2 g hg with ⟨ha, _⟩ | ⟨ha, _⟩
  · exact Or.inr ha
  · exact Or.inl ha

theorem fromActor_rw_is_own (a : Actor) (gs : List Grant) (h : fromActor a = .ok gs) :
    ∀ g ∈ gs, g.access = .readWrite →
      (actorOwner a.atespace a.uid).isValid = true ∧
      ∃ gen ∈ a.snapshots, ∃ u,
        parseSnapshotURI gen.uri = .ok u ∧
        g.pfx = mkOwnerPfx u.loc (actorOwner a.atespace a.uid) := by
  intro g hg hrw
  rcases (fromActor_inv a gs h).2 g hg with ⟨_, hv, hex⟩ | ⟨hro, _⟩
  · exact ⟨hv, hex⟩
  · rw [hrw] at hro; cases hro

theorem fromActor_ro_is_completed_tag (a : Actor) (gs : List Grant) (h : fromActor a = .ok gs) :
    ∀ g ∈ gs, g.access = .readOnly →
      ∃ gen ∈ a.snapshots, ∃ u,
        gen.owner = .tag ∧
        gen.durableState = .completed ∧
        parseSnapshotURI gen.uri = .ok u ∧
        u.owner.kind = .tags ∧
        g.pfx = mkOwnerPfx u.loc u.owner := by
  intro g hg hro
  rcases (fromActor_inv a gs h).2 g hg with ⟨hrw, _⟩ | ⟨_, hex⟩
  · rw [hro] at hrw; cases hrw
  · exact hex

private theorem nodup_map_of_injOn {α β : Type} (f : α → β) (xs : List α)
    (hnd : xs.Nodup) (hinj : ∀ a ∈ xs, ∀ b ∈ xs, f a = f b → a = b) :
    (xs.map f).Nodup := by
  induction xs with
  | nil => simp
  | cons x rest ih =>
      rcases List.nodup_cons.mp hnd with ⟨hx, hr⟩
      simp only [List.map_cons, List.nodup_cons, List.mem_map]
      refine ⟨?_, ih hr (fun a ha b hb => hinj a (List.mem_cons_of_mem x ha) b (List.mem_cons_of_mem x hb))⟩
      rintro ⟨y, hy, hfy⟩
      exact hx (hinj y (List.mem_cons_of_mem x hy) x List.mem_cons_self hfy ▸ hy)

theorem fromActor_pfx_nodup (a : Actor) (gs : List Grant) (h : fromActor a = .ok gs) :
    (gs.map Grant.pfx).Nodup := by
  rcases fromActor_inv a gs h with ⟨hnd, hmem⟩
  apply nodup_map_of_injOn Grant.pfx gs hnd
  intro g1 hg1 g2 hg2 hpfx
  have h1 := hmem g1 hg1
  have h2 := hmem g2 hg2
  rcases h1 with ⟨ha1, hv1, _, _, u1, _, hp1⟩ | ⟨ha1, _, _, u1, _, _, hu1, hk1, hp1⟩ <;>
    rcases h2 with ⟨ha2, hv2, _, _, u2, _, hp2⟩ | ⟨ha2, _, _, u2, _, _, hu2, hk2, hp2⟩
  · cases g1; cases g2; simp_all
  · have hu2v := (parseSnapshotURI_valid _ _ hu2).1
    exact (mkOwnerPfx_kind_ne u1.loc u2.loc _ _ hv1 hu2v (by simp [actorOwner, hk2])
      (hp1.symm.trans (hpfx.trans hp2))).elim
  · have hu1v := (parseSnapshotURI_valid _ _ hu1).1
    exact (mkOwnerPfx_kind_ne u1.loc u2.loc _ _ hu1v hv2 (by simp [actorOwner, hk1])
      (hp1.symm.trans (hpfx.trans hp2))).elim
  · cases g1; cases g2; simp_all

theorem fromActor_sorted (a : Actor) (gs : List Grant) (h : fromActor a = .ok gs) :
    gs.Pairwise (fun g1 g2 => grantLt g1 g2 = true) := by
  unfold fromActor at h
  cases hc : collectGrants (actorOwner a.atespace a.uid) [] a.snapshots with
  | error e => simp [hc] at h
  | ok raw =>
      simp only [hc, Except.ok.injEq] at h
      subst h
      rcases collectGrants_inv _ [] _ raw List.nodup_nil hc with ⟨hnd, hmem⟩
      have hwf : ∀ g ∈ raw, pfxWellFormed g.pfx := by
        intro g hg
        rcases hmem g hg with hm | hv
        · cases hm
        · rcases hv with ⟨_, _, _, _, u, hu, hp⟩ | ⟨_, _, _, u, _, _, hu, _, hp⟩ <;>
            (rcases parseSnapshotURI_valid_aux _ _ hu with ⟨_, hb, hns, hnc, hss, _, _⟩
             rw [hp]; exact ⟨hb, hns, hnc, hss⟩)
      apply pairwise_sortGrants raw hnd
      intro g1 hg1 g2 hg2 ha hu
      have hp := storagePfx_uri_inj (hwf g1 hg1) (hwf g2 hg2) hu
      cases g1; cases g2; simp_all

theorem fromActor_tag_never_rw (a : Actor) (gs : List Grant) (h : fromActor a = .ok gs)
    (loc : Location) (t : SnapshotOwner) (ht : t.isValid = true) (hk : t.kind = .tags) :
    ({ pfx := mkOwnerPfx loc t, access := .readWrite } : Grant) ∉ gs := by
  intro hm
  rcases fromActor_rw_is_own a gs h _ hm rfl with ⟨hv, _, _, u, _, hp⟩
  exact mkOwnerPfx_kind_ne loc u.loc t (actorOwner a.atespace a.uid) ht hv
    (by simp [hk, actorOwner]) hp

theorem fromActor_pending_tag_not_granted (a : Actor) (gs : List Grant)
    (h : fromActor a = .ok gs)
    (hno : ∀ gen ∈ a.snapshots, gen.owner = .tag → gen.durableState ≠ .completed) :
    ∀ g ∈ gs, g.access ≠ .readOnly := by
  intro g hg hro
  rcases fromActor_ro_is_completed_tag a gs h g hg hro with ⟨gen, hgen, _, ho, hs, _⟩
  exact hno gen hgen ho hs

private theorem collectGrants_every_ok (self : SnapshotOwner) (acc : List Grant)
    (snaps : List SnapshotGen) (out : List Grant)
    (h : collectGrants self acc snaps = .ok out) :
    ∀ gen ∈ snaps, gen.uri.isEmpty = false →
      ∃ u, parseSnapshotURI gen.uri = .ok u ∧
        (gen.owner = .actor ∨ (gen.owner = .tag ∧ u.owner.kind = .tags)) := by
  induction snaps generalizing acc with
  | nil => simp
  | cons gen rest ih =>
      unfold collectGrants at h
      split at h
      · next hemp =>
          intro g hg hne
          rcases List.mem_cons.mp hg with rfl | hg'
          · rw [hemp] at hne; cases hne
          · exact ih acc h g hg' hne
      · cases hp : parseSnapshotURI gen.uri with
        | error e => simp [hp] at h
        | ok parsed =>
            rw [hp] at h
            dsimp only at h
            cases hown : ownerPfx parsed.loc self with
            | error e => simp [hown] at h
            | ok own =>
                rw [hown] at h
                dsimp only at h
                cases hgo : gen.owner with
                | actor =>
                    rw [hgo] at h
                    intro g hg hne
                    rcases List.mem_cons.mp hg with rfl | hg'
                    · exact ⟨parsed, hp, Or.inl hgo⟩
                    · exact ih _ h g hg' hne
                | tag =>
                    rw [hgo] at h
                    dsimp only at h
                    split at h
                    · cases h
                    · next hk =>
                        have hk' : parsed.owner.kind = .tags := by simpa using hk
                        split at h <;>
                          (intro g hg hne
                           rcases List.mem_cons.mp hg with rfl | hg'
                           · exact ⟨parsed, hp, Or.inr ⟨hgo, hk'⟩⟩
                           · exact ih _ h g hg' hne)
                | unspecified => simp [hgo] at h
                | unknown => simp [hgo] at h

theorem fromActor_rejects_unknown_owner (a : Actor)
    (hbad : ∃ gen ∈ a.snapshots, gen.uri.isEmpty = false ∧
      (gen.owner = .unspecified ∨ gen.owner = .unknown)) :
    ∃ e, fromActor a = .error e := by
  cases hf : fromActor a with
  | error e => exact ⟨e, rfl⟩
  | ok gs =>
      unfold fromActor at hf
      cases hc : collectGrants (actorOwner a.atespace a.uid) [] a.snapshots with
      | error e => simp [hc] at hf
      | ok raw =>
          rcases hbad with ⟨gen, hgen, hne, ho⟩
          rcases collectGrants_every_ok _ _ _ _ hc gen hgen hne with ⟨_, _, hok⟩
          rcases ho with h1 | h1 <;> rcases hok with h2 | ⟨h2, _⟩ <;> (rw [h1] at h2; cases h2)

theorem fromActor_rejects_tag_with_actor_uri (a : Actor)
    (hbad : ∃ gen ∈ a.snapshots, gen.owner = .tag ∧
      ∃ u, parseSnapshotURI gen.uri = .ok u ∧ u.owner.kind = .actors) :
    ∃ e, fromActor a = .error e := by
  cases hf : fromActor a with
  | error e => exact ⟨e, rfl⟩
  | ok gs =>
      unfold fromActor at hf
      cases hc : collectGrants (actorOwner a.atespace a.uid) [] a.snapshots with
      | error e => simp [hc] at hf
      | ok raw =>
          rcases hbad with ⟨gen, hgen, ho, u, hu, hk⟩
          have hne : gen.uri.isEmpty = false := by
            cases he : gen.uri.isEmpty with
            | false => rfl
            | true =>
                have : gen.uri = "" := String.isEmpty_iff.mp he
                rw [this] at hu
                have : parseSnapshotURI "" = .error .invalidURI := rfl
                rw [this] at hu; cases hu
          rcases collectGrants_every_ok _ _ _ _ hc gen hgen hne with ⟨u', hu', hok⟩
          rw [hu] at hu'; cases hu'
          rcases hok with h1 | ⟨_, h2⟩
          · rw [ho] at h1; cases h1
          · rw [hk] at h2; cases h2

private theorem collectGrants_local_only (self : SnapshotOwner) (snaps : List SnapshotGen)
    (h : ∀ gen ∈ snaps, gen.uri = "") :
    collectGrants self [] snaps = .ok [] := by
  induction snaps with
  | nil => rfl
  | cons gen rest ih =>
      have hg := h gen List.mem_cons_self
      simp [collectGrants, hg, ih (fun g hm => h g (List.mem_cons_of_mem gen hm))]

theorem fromActor_local_only_empty (a : Actor)
    (h : ∀ gen ∈ a.snapshots, gen.uri = "") :
    fromActor a = .ok [] := by
  simp [fromActor, collectGrants_local_only _ _ h, sortGrants]

theorem fromActor_distinct_actors_rw_disjoint
    (a1 a2 : Actor) (gs1 gs2 : List Grant)
    (h1 : fromActor a1 = .ok gs1) (h2 : fromActor a2 = .ok gs2)
    (hl1 : actorLocationsNonNested a1) (hl2 : actorLocationsNonNested a2)
    (hne : a1.uid ≠ a2.uid ∨ a1.atespace ≠ a2.atespace)
    (g1 g2 : Grant) (hg1 : g1 ∈ gs1) (hg2 : g2 ∈ gs2)
    (hrw1 : g1.access = .readWrite) (hrw2 : g2.access = .readWrite)
    (obj : List Char) :
    ¬ ((gcsResourceName g1.pfx.bucket g1.pfx.objPath).toList <+: obj ∧
       (gcsResourceName g2.pfx.bucket g2.pfx.objPath).toList <+: obj) := by
  rcases fromActor_rw_is_own a1 gs1 h1 g1 hg1 hrw1 with ⟨hv1, gen1, hgen1, u1, hu1, hp1⟩
  rcases fromActor_rw_is_own a2 gs2 h2 g2 hg2 hrw2 with ⟨hv2, gen2, hgen2, u2, hu2, hp2⟩
  rw [hp1, hp2]
  exact distinct_actors_pfx_disjoint u1.loc u2.loc a1.atespace a1.uid a2.atespace a2.uid obj
    (hl1 gen1 hgen1 u1 hu1) (hl2 gen2 hgen2 u2 hu2) hv1 hv2 hne

/-! ## `gcsboundary` (`fromGrants`) proofs -/

private theorem ruleFromGrant_ok_iff (g : Grant) (r : Rule) :
    ruleFromGrant g = .ok r ↔
      g.pfx.scheme = "gs"
        ∧ g.pfx.bucket.isEmpty = false
        ∧ g.pfx.path.isEmpty = false
        ∧ ∃ role, g.access.role? = some role
            ∧ r =
              { resource := gcsResourceHost ++ g.pfx.bucket
              , permissions := [role]
              , condition := startsWithExpr (gcsResourceName g.pfx.bucket g.pfx.objPath)
              , objectPfx := gcsResourceName g.pfx.bucket g.pfx.objPath } := by
  unfold ruleFromGrant
  constructor
  · intro h
    split at h
    · cases h
    · next hs =>
        split at h
        · cases h
        · next hb =>
            split at h
            · cases h
            · next hp =>
                cases hr : g.access.role? with
                | none => simp [hr] at h
                | some role =>
                    simp only [hr, Except.ok.injEq] at h
                    exact ⟨by simpa using hs, Bool.eq_false_iff.mpr hb,
                      Bool.eq_false_iff.mpr hp, role, rfl, h.symm⟩
  · rintro ⟨hs, hb, hp, role, hr, rfl⟩
    simp [hs, hb, hp, hr]

private theorem ruleFromGrant_inj {g1 g2 : Grant} {r : Rule}
    (h1 : ruleFromGrant g1 = .ok r) (h2 : ruleFromGrant g2 = .ok r) : g1 = g2 := by
  rcases (ruleFromGrant_ok_iff g1 r).mp h1 with ⟨hs1, _, _, role1, hr1, heq1⟩
  rcases (ruleFromGrant_ok_iff g2 r).mp h2 with ⟨hs2, _, _, role2, hr2, heq2⟩
  have heq := heq1.symm.trans heq2
  simp only [Rule.mk.injEq, List.cons.injEq, and_true] at heq
  rcases heq with ⟨hres, hrole, _, hop⟩
  have hb : g1.pfx.bucket = g2.pfx.bucket := by
    have hl := congrArg String.toList hres
    simp only [String.toList_append] at hl
    exact string_eq_of_toList_eq (List.append_cancel_left hl)
  have hp : g1.pfx.path = g2.pfx.path := by
    have hl := congrArg String.toList hop
    simp only [gcsResourceName, StoragePfx.objPath, hb, String.toList_append,
      List.append_assoc] at hl
    have hl1 := List.append_cancel_left hl
    have hl2 := List.append_cancel_left hl1
    have hl3 := List.append_cancel_left hl2
    exact string_eq_of_toList_eq (List.append_cancel_right hl3)
  have hacc : g1.access = g2.access := by
    rw [hrole] at hr1
    cases ha1 : g1.access <;> cases ha2 : g2.access <;>
      simp only [ha1, ha2, Access.role?] at hr1 hr2 <;>
      first | rfl | (cases hr1; done) | (cases hr2; done) |
        (rw [← hr1] at hr2; revert hr2; decide)
  rcases g1 with ⟨⟨s1, b1, p1⟩, a1⟩
  rcases g2 with ⟨⟨s2, b2, p2⟩, a2⟩
  simp_all

private theorem mapRules_length {gs : List Grant} {rs : List Rule}
    (h : mapRules gs = .ok rs) : rs.length = gs.length := by
  induction gs generalizing rs with
  | nil => simp only [mapRules, Except.ok.injEq] at h; subst h; rfl
  | cons g rest ih =>
      unfold mapRules at h
      cases hg : ruleFromGrant g with
      | error e => simp [hg] at h
      | ok r =>
          cases hr : mapRules rest with
          | error e => simp [hg, hr] at h
          | ok rs' =>
              simp only [hg, hr, Except.ok.injEq] at h
              subst h
              simp [ih hr]

private theorem mapRules_getElem {gs : List Grant} {rs : List Rule}
    (h : mapRules gs = .ok rs) (i : Nat) (h1 : i < gs.length) (h2 : i < rs.length) :
    ruleFromGrant gs[i] = .ok rs[i] := by
  induction gs generalizing rs i with
  | nil => simp at h1
  | cons g rest ih =>
      unfold mapRules at h
      cases hg : ruleFromGrant g with
      | error e => simp [hg] at h
      | ok r =>
          cases hr : mapRules rest with
          | error e => simp [hg, hr] at h
          | ok rs' =>
              simp only [hg, hr, Except.ok.injEq] at h
              subst h
              cases i with
              | zero => exact hg
              | succ j =>
                  exact ih hr j (Nat.lt_of_succ_lt_succ h1) (Nat.lt_of_succ_lt_succ h2)

private theorem mapRules_mem {gs : List Grant} {rs : List Rule}
    (h : mapRules gs = .ok rs) :
    ∀ r ∈ rs, ∃ g ∈ gs, ruleFromGrant g = .ok r := by
  induction gs generalizing rs with
  | nil => simp only [mapRules, Except.ok.injEq] at h; subst h; simp
  | cons g rest ih =>
      unfold mapRules at h
      cases hg : ruleFromGrant g with
      | error e => simp [hg] at h
      | ok r0 =>
          cases hr : mapRules rest with
          | error e => simp [hg, hr] at h
          | ok rs' =>
              simp only [hg, hr, Except.ok.injEq] at h
              subst h
              intro r hm
              rcases List.mem_cons.mp hm with rfl | hm'
              · exact ⟨g, List.mem_cons_self, hg⟩
              · rcases ih hr r hm' with ⟨g', hg', hrg'⟩
                exact ⟨g', List.mem_cons_of_mem g hg', hrg'⟩

private theorem mapRules_mem_rev {gs : List Grant} {rs : List Rule}
    (h : mapRules gs = .ok rs) :
    ∀ g ∈ gs, ∃ r ∈ rs, ruleFromGrant g = .ok r := by
  induction gs generalizing rs with
  | nil => simp
  | cons g rest ih =>
      unfold mapRules at h
      cases hg : ruleFromGrant g with
      | error e => simp [hg] at h
      | ok r0 =>
          cases hr : mapRules rest with
          | error e => simp [hg, hr] at h
          | ok rs' =>
              simp only [hg, hr, Except.ok.injEq] at h
              subst h
              intro g' hm
              rcases List.mem_cons.mp hm with rfl | hm'
              · exact ⟨r0, List.mem_cons_self, hg⟩
              · rcases ih hr g' hm' with ⟨r', hr', hrg'⟩
                exact ⟨r', List.mem_cons_of_mem r0 hr', hrg'⟩

private theorem mapRules_nodup {gs : List Grant} {rs : List Rule}
    (hnd : gs.Nodup) (h : mapRules gs = .ok rs) : rs.Nodup := by
  induction gs generalizing rs with
  | nil => simp only [mapRules, Except.ok.injEq] at h; subst h; exact List.nodup_nil
  | cons g rest ih =>
      rcases List.nodup_cons.mp hnd with ⟨hng, hnr⟩
      unfold mapRules at h
      cases hg : ruleFromGrant g with
      | error e => simp [hg] at h
      | ok r0 =>
          cases hr : mapRules rest with
          | error e => simp [hg, hr] at h
          | ok rs' =>
              simp only [hg, hr, Except.ok.injEq] at h
              subst h
              apply List.nodup_cons.mpr
              refine ⟨?_, ih hnr hr⟩
              intro hm
              rcases mapRules_mem hr r0 hm with ⟨g', hg', hrg'⟩
              exact hng (ruleFromGrant_inj hg hrg' ▸ hg')

private theorem fromGrants_unfold {gs : List Grant} {rs : List Rule}
    (h : fromGrants gs = .ok rs) :
    gs ≠ [] ∧ gs.length ≤ maxRules ∧ mapRules gs = .ok rs := by
  unfold fromGrants at h
  split at h
  · cases h
  · next hok =>
      simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, List.isEmpty_iff] at hok
      exact ⟨hok.1, Nat.le_of_not_gt hok.2, h⟩

theorem fromGrants_length_bounds (gs : List Grant) (rs : List Rule)
    (h : fromGrants gs = .ok rs) :
    1 ≤ rs.length ∧ rs.length ≤ maxRules ∧ rs.length = gs.length := by
  rcases fromGrants_unfold h with ⟨hne, hle, hm⟩
  have hlen := mapRules_length hm
  have hpos : 0 < gs.length := List.length_pos_iff.mpr hne
  omega

theorem fromGrants_fails_empty :
    fromGrants [] = .error .ruleCountOutOfRange := rfl

theorem fromGrants_fails_over_max (gs : List Grant) (h : gs.length > maxRules) :
    fromGrants gs = .error .ruleCountOutOfRange := by
  simp [fromGrants, h]

theorem fromGrants_exact_mapping (gs : List Grant) (rs : List Rule)
    (h : fromGrants gs = .ok rs) (i : Nat) (h1 : i < gs.length) (h2 : i < rs.length) :
    gs[i].pfx.scheme = "gs"
      ∧ rs[i].resource = gcsResourceHost ++ gs[i].pfx.bucket
      ∧ rs[i].objectPfx = gcsResourceName gs[i].pfx.bucket gs[i].pfx.objPath
      ∧ rs[i].condition = startsWithExpr rs[i].objectPfx
      ∧ (rs[i].permissions = [roleObjectViewer] ↔ gs[i].access = .readOnly)
      ∧ (rs[i].permissions = [roleObjectAdmin] ↔ gs[i].access = .readWrite) := by
  have hm := (fromGrants_unfold h).2.2
  rcases (ruleFromGrant_ok_iff _ _).mp (mapRules_getElem hm i h1 h2) with
    ⟨hs, _, _, role, hrole, hreq⟩
  rw [hreq]
  refine ⟨hs, rfl, rfl, rfl, ?_, ?_⟩ <;>
    (cases ha : gs[i].access <;> simp only [ha, Access.role?] at hrole <;>
      first | (cases hrole; done) | (cases hrole; simp; try decide))

theorem fromGrants_rejects_non_gs (gs : List Grant)
    (hbad : ∃ g ∈ gs, g.pfx.scheme ≠ "gs") :
    ∃ e, fromGrants gs = .error e := by
  cases hf : fromGrants gs with
  | error e => exact ⟨e, rfl⟩
  | ok rs =>
      rcases hbad with ⟨g, hg, hne⟩
      rcases mapRules_mem_rev (fromGrants_unfold hf).2.2 g hg with ⟨r, _, hrg⟩
      exact (hne ((ruleFromGrant_ok_iff g r).mp hrg).1).elim

theorem fromGrants_rejects_unknown_access (gs : List Grant)
    (hbad : ∃ g ∈ gs, g.access = .unknown) :
    ∃ e, fromGrants gs = .error e := by
  cases hf : fromGrants gs with
  | error e => exact ⟨e, rfl⟩
  | ok rs =>
      rcases hbad with ⟨g, hg, hu⟩
      rcases mapRules_mem_rev (fromGrants_unfold hf).2.2 g hg with ⟨r, _, hrg⟩
      rcases ((ruleFromGrant_ok_iff g r).mp hrg).2.2.2 with ⟨role, hr, _⟩
      simp [hu, Access.role?] at hr

theorem fromGrants_nodup (gs : List Grant) (rs : List Rule)
    (hnd : gs.Nodup) (h : fromGrants gs = .ok rs) : rs.Nodup :=
  mapRules_nodup hnd (fromGrants_unfold h).2.2

theorem fromGrants_cel_eval_sound (gs : List Grant) (rs : List Rule)
    (h : fromGrants gs = .ok rs) :
    ∀ r ∈ rs,
      (r.permissions = [roleObjectViewer] ∨ r.permissions = [roleObjectAdmin])
        ∧ parseCelStartsWith r.condition = some r.objectPfx
        ∧ ∀ res, evalCelStartsWith r.condition res =
            some (r.objectPfx.toList.isPrefixOf res.toList) := by
  intro r hr
  rcases mapRules_mem (fromGrants_unfold h).2.2 r hr with ⟨g, _, hrg⟩
  rcases (ruleFromGrant_ok_iff g r).mp hrg with ⟨_, _, _, role, hrole, rfl⟩
  refine ⟨?_, parseCelStartsWith_roundtrip _, fun res => evalCelStartsWith_sound _ res⟩
  cases ha : g.access <;> simp only [ha, Access.role?] at hrole
  · cases hrole; exact Or.inl rfl
  · cases hrole; exact Or.inr rfl
  · cases hrole

/-! ## `oidcjwt`, `actorlookup`, and `actorauthz` proofs -/

theorem verifyToken_ok_sound (expectedIss : String) (now : Int)
    (tok : TokenInput) (vc : VerifiedClaims)
    (h : verifyToken expectedIss now tok = .ok vc) :
    tok.malformed = false
      ∧ (tok.typ = "" ∨ tok.typ = "JWT")
      ∧ tok.iss = expectedIss
      ∧ tok.kid.isEmpty = false
      ∧ tok.keysUnavailable = false
      ∧ tok.keyFound = true
      ∧ isSupportedAlg tok.alg = true
      ∧ tok.sigValid = true
      ∧ audience ∈ tok.aud
      ∧ tok.sub.isEmpty = false
      ∧ now - permittedSkewSec ≤ tok.exp
      ∧ tok.nbf ≤ now + permittedSkewSec
      ∧ tok.iat ≤ now + permittedSkewSec
      ∧ decodeSubstrateClaims tok.actorClaim tok.workerForActorClaim = .ok (vc.kind, vc.substrate)
      ∧ vc.exp = tok.exp := by
  have step : ∀ {c : Bool} {e : VerifyErr} {rhs : Except VerifyErr VerifiedClaims},
      (if c then Except.error e else rhs) = Except.ok vc → c = false ∧ rhs = Except.ok vc := by
    intro c e rhs he; cases c <;> simp at he; exact ⟨rfl, he⟩
  unfold verifyToken at h
  rcases step h with ⟨h1, h⟩
  rcases step h with ⟨h2, h⟩
  rcases step h with ⟨h3, h⟩
  rcases step h with ⟨h4, h⟩
  rcases step h with ⟨h5, h⟩
  rcases step h with ⟨h6, h⟩
  rcases step h with ⟨h7, h⟩
  rcases step h with ⟨h8, h⟩
  rcases step h with ⟨h9, h⟩
  rcases step h with ⟨h10, h⟩
  rcases step h with ⟨h11, h⟩
  rcases step h with ⟨h12, h⟩
  cases hdec : decodeSubstrateClaims tok.actorClaim tok.workerForActorClaim with
  | error e => simp [hdec] at h
  | ok p =>
      rcases p with ⟨kind, sub⟩
      simp only [hdec, Except.ok.injEq] at h
      subst h
      grind [List.contains_iff_mem]

theorem authorize_ok_sound (inp : AuthzInput) (d : Decision)
    (h : authorize inp = .ok d) :
    0 < inp.jwtLen
      ∧ ∃ (c : SubstrateClaims) (a : Actor),
          verifyToken inp.expectedIss inp.now inp.token =
            .ok { kind := .workerForActor, substrate := some c, exp := inp.token.exp }
          ∧ inp.token.actorClaim = none
          ∧ inp.token.workerForActorClaim = some c
          ∧ c.isComplete = true
          ∧ inp.lookup = .found a
          ∧ a.uid = c.actorUID
          ∧ d.actorUID = a.uid
          ∧ isTransferState a.state = true
          ∧ a.assignedNode = c.node
          ∧ fromActor a = .ok d.grants
          ∧ d.grants ≠ []
          ∧ d.expiry = inp.token.exp := by
  unfold authorize at h
  split at h
  · cases h
  · next hlen =>
      cases hv : verifyToken inp.expectedIss inp.now inp.token with
      | error e => simp [hv] at h
      | ok vc =>
          rw [hv] at h
          dsimp only at h
          split at h
          · cases h
          · next hk =>
              have hk' : vc.kind = .workerForActor := by simpa using hk
              cases hsub : vc.substrate with
              | none => simp [hsub] at h
              | some c =>
                  rw [hsub] at h
                  dsimp only at h
                  split at h
                  · cases h
                  · next hcomp =>
                      have hcomp' : c.isComplete = true := by simpa using hcomp
                      cases hlk : lookupActor c inp.lookup with
                      | error code => simp [hlk] at h
                      | ok a =>
                          rw [hlk] at h
                          dsimp only at h
                          cases hnode : actorStillOnNode a c.node with
                          | error code => simp [hnode] at h
                          | ok u =>
                              cases u
                              rw [hnode] at h
                              dsimp only at h
                              cases hfa : fromActor a with
                              | error e => simp [hfa] at h
                              | ok gs =>
                                  rw [hfa] at h
                                  dsimp only at h
                                  split at h
                                  · cases h
                                  · next hgsne =>
                                      cases h
                                      have hvs := verifyToken_ok_sound _ _ _ _ hv
                                      have hdec := hvs.2.2.2.2.2.2.2.2.2.2.2.2.2.1
                                      have hexp := hvs.2.2.2.2.2.2.2.2.2.2.2.2.2.2
                                      have hclaims : inp.token.actorClaim = none ∧
                                          inp.token.workerForActorClaim = some c := by
                                        rw [hk', hsub] at hdec
                                        cases ha : inp.token.actorClaim <;>
                                          cases hw : inp.token.workerForActorClaim <;>
                                          simp [decodeSubstrateClaims, ha, hw] at hdec
                                        exact ⟨rfl, congrArg some hdec⟩
                                      have hlk_info : inp.lookup = .found a ∧ a.uid = c.actorUID := by
                                        cases hl : inp.lookup <;> simp [lookupActor, hl] at hlk
                                        split at hlk
                                        · next huid =>
                                            cases hlk
                                            exact ⟨rfl, huid⟩
                                        · cases hlk
                                      have hnode_info : isTransferState a.state = true ∧
                                          a.assignedNode = c.node := by
                                        unfold actorStillOnNode at hnode
                                        split at hnode
                                        · cases hnode
                                        · next hst =>
                                            split at hnode
                                            · cases hnode
                                            · next han =>
                                                exact ⟨by simpa using hst, by simpa using han⟩
                                      have hvc : vc = { kind := .workerForActor, substrate := some c, exp := inp.token.exp } := by
                                        cases vc; simp_all
                                      refine ⟨by simp at hlen; omega, c, a, hvc ▸ rfl,
                                        hclaims.1, hclaims.2, hcomp', hlk_info.1, hlk_info.2,
                                        rfl, hnode_info.1, hnode_info.2, hfa,
                                        by simpa [List.isEmpty_iff] using hgsne, hexp⟩

private theorem mapVerifyErr_ne_ok (ce : CtxErr) (e : VerifyErr) :
    mapVerifyErr ce e ≠ .ok := by
  cases ce <;> cases e <;> decide

private theorem lookupActor_error_ne_ok (c : SubstrateClaims) (res : LookupResult)
    (code : StatusCode) (h : lookupActor c res = .error code) : code ≠ .ok := by
  cases res <;> simp only [lookupActor] at h
  · split at h
    · cases h
    · cases h; decide
  all_goals (cases h; decide)

private theorem actorStillOnNode_error_ne_ok (a : Actor) (node : String)
    (code : StatusCode) (h : actorStillOnNode a node = .error code) : code ≠ .ok := by
  unfold actorStillOnNode at h
  split at h
  · cases h; decide
  · split at h
    · cases h; decide
    · cases h

theorem authorize_error_ne_ok (inp : AuthzInput) (code : StatusCode)
    (h : authorize inp = .error code) : code ≠ .ok := by
  unfold authorize at h
  split at h
  · cases h; decide
  · cases hv : verifyToken inp.expectedIss inp.now inp.token with
    | error e =>
        simp only [hv, Except.error.injEq] at h
        subst h
        exact mapVerifyErr_ne_ok _ _
    | ok vc =>
        rw [hv] at h
        dsimp only at h
        split at h
        · cases h; decide
        · cases hsub : vc.substrate with
          | none =>
              simp only [hsub, Except.error.injEq] at h
              subst h; decide
          | some sub =>
              rw [hsub] at h
              dsimp only at h
              split at h
              · cases h; decide
              · cases hlk : lookupActor sub inp.lookup with
                | error c =>
                    simp only [hlk, Except.error.injEq] at h
                    subst h
                    exact lookupActor_error_ne_ok _ _ _ hlk
                | ok a =>
                    rw [hlk] at h
                    dsimp only at h
                    cases hn : actorStillOnNode a sub.node with
                    | error c =>
                        simp only [hn, Except.error.injEq] at h
                        subst h
                        exact actorStillOnNode_error_ne_ok _ _ _ hn
                    | ok u =>
                        cases u
                        rw [hn] at h
                        dsimp only at h
                        cases hfa : fromActor a with
                        | error e =>
                            simp only [hfa, Except.error.injEq] at h
                            subst h; decide
                        | ok gs =>
                            rw [hfa] at h
                            dsimp only at h
                            split at h
                            · cases h; decide
                            · cases h

private theorem denied_of_not_ok (inp : AuthzInput) (h : ∀ d, authorize inp ≠ .ok d) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] := by
  cases ha : authorize inp with
  | ok d => exact (h d ha).elim
  | error code => exact ⟨⟨code, authorize_error_ne_ok inp code ha, rfl⟩, rfl⟩

theorem authorize_empty_jwt (inp : AuthzInput) (h : inp.jwtLen = 0) :
    authorize inp = .error .invalidArgument := by
  simp [authorize, h]

theorem authorizePublic_oversized_jwt (inp : AuthzInput) (h : inp.jwtLen > maxJWTSize) :
    authorizePublic inp = .error .invalidArgument := by
  simp [authorizePublic, h]

theorem authorize_invalid_token_denied (inp : AuthzInput) (e : VerifyErr)
    (h : verifyToken inp.expectedIss inp.now inp.token = .error e) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] := by
  apply denied_of_not_ok
  intro d hd
  rcases (authorize_ok_sound inp d hd).2 with ⟨_, _, hv, _⟩
  rw [h] at hv; cases hv

theorem authorize_expired_denied (inp : AuthzInput)
    (h : inp.token.exp < inp.now - permittedSkewSec) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] := by
  apply denied_of_not_ok
  intro d hd
  rcases (authorize_ok_sound inp d hd).2 with ⟨_, _, hv, _⟩
  have hvs := verifyToken_ok_sound _ _ _ _ hv
  omega

theorem authorize_not_yet_valid_denied (inp : AuthzInput)
    (h : inp.token.nbf > inp.now + permittedSkewSec) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] := by
  apply denied_of_not_ok
  intro d hd
  rcases (authorize_ok_sound inp d hd).2 with ⟨_, _, hv, _⟩
  have hvs := verifyToken_ok_sound _ _ _ _ hv
  omega

theorem authorize_future_iat_denied (inp : AuthzInput)
    (h : inp.token.iat > inp.now + permittedSkewSec) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] := by
  apply denied_of_not_ok
  intro d hd
  rcases (authorize_ok_sound inp d hd).2 with ⟨_, _, hv, _⟩
  have hvs := verifyToken_ok_sound _ _ _ _ hv
  omega

theorem authorize_wrong_aud_or_iss_or_sig_denied (inp : AuthzInput)
    (h : inp.token.sigValid = false ∨ inp.token.iss ≠ inp.expectedIss
      ∨ audience ∉ inp.token.aud ∨ isSupportedAlg inp.token.alg = false) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] := by
  apply denied_of_not_ok
  intro d hd
  rcases (authorize_ok_sound inp d hd).2 with ⟨_, _, hv, _⟩
  have hvs := verifyToken_ok_sound _ _ _ _ hv
  rcases h with h1 | h1 | h1 | h1 <;> simp_all

theorem authorize_rejects_non_worker_token (inp : AuthzInput)
    (h : inp.token.actorClaim.isSome = true ∨ inp.token.workerForActorClaim = none) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] := by
  apply denied_of_not_ok
  intro d hd
  rcases (authorize_ok_sound inp d hd).2 with ⟨_, _, _, ha, hw, _⟩
  rcases h with h1 | h1
  · simp [ha] at h1
  · rw [hw] at h1; cases h1

theorem authorize_actor_own_token_permission_denied (inp : AuthzInput) (vc : VerifiedClaims)
    (hlen : 0 < inp.jwtLen)
    (hv : verifyToken inp.expectedIss inp.now inp.token = .ok vc)
    (hk : vc.kind ≠ .workerForActor) :
    authorize inp = .error .permissionDenied := by
  have hne : (inp.jwtLen == 0) = false := by simp; omega
  simp [authorize, hne, hv, hk]

theorem authorize_rejects_incomplete_claims (inp : AuthzInput) (c : SubstrateClaims)
    (hw : inp.token.workerForActorClaim = some c) (hinc : c.isComplete = false) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] := by
  apply denied_of_not_ok
  intro d hd
  rcases (authorize_ok_sound inp d hd).2 with ⟨c', _, _, _, hw', hcomp, _⟩
  rw [hw] at hw'; cases hw'
  rw [hinc] at hcomp; cases hcomp

theorem authorize_uid_mismatch_denied (inp : AuthzInput) (c : SubstrateClaims) (a : Actor)
    (hw : inp.token.workerForActorClaim = some c)
    (hlk : inp.lookup = .found a)
    (hne : a.uid ≠ c.actorUID) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] := by
  apply denied_of_not_ok
  intro d hd
  rcases (authorize_ok_sound inp d hd).2 with ⟨c', a', _, _, hw', _, hlk', huid, _⟩
  rw [hw] at hw'; cases hw'
  rw [hlk] at hlk'; cases hlk'
  exact hne huid

theorem authorize_recreated_indistinguishable_from_missing
    (inp : AuthzInput) (a : Actor)
    (hne : ∀ c, inp.token.workerForActorClaim = some c → a.uid ≠ c.actorUID) :
    authorize { inp with lookup := .found a } = authorize { inp with lookup := .notFound } := by
  unfold authorize
  dsimp only
  split
  · rfl
  · cases hv : verifyToken inp.expectedIss inp.now inp.token with
    | error _ => rfl
    | ok vc =>
        dsimp only
        split
        · rfl
        · next hk =>
            have hk' : vc.kind = .workerForActor := by simpa using hk
            cases hsub : vc.substrate with
            | none => rfl
            | some c =>
                dsimp only
                split
                · rfl
                · have hdec := (verifyToken_ok_sound _ _ _ _ hv).2.2.2.2.2.2.2.2.2.2.2.2.2.1
                  rw [hk', hsub] at hdec
                  have hw : inp.token.workerForActorClaim = some c := by
                    cases ha : inp.token.actorClaim <;>
                      cases hw' : inp.token.workerForActorClaim <;>
                      simp [decodeSubstrateClaims, ha, hw'] at hdec
                    exact congrArg some hdec
                  have huid := hne c hw
                  simp [lookupActor, huid]

theorem authorize_pre_lookup_independent_of_lookup
    (inp : AuthzInput) (l1 l2 : LookupResult)
    (hpre : inp.jwtLen = 0
      ∨ (∃ e, verifyToken inp.expectedIss inp.now inp.token = .error e)
      ∨ (∃ vc, verifyToken inp.expectedIss inp.now inp.token = .ok vc ∧
          (vc.kind ≠ .workerForActor ∨ ∀ c, vc.substrate = some c → c.isComplete = false))) :
    authorize { inp with lookup := l1 } = authorize { inp with lookup := l2 } := by
  unfold authorize
  dsimp only
  rcases hpre with h0 | ⟨e, he⟩ | ⟨vc, hv, hbad⟩
  · simp [h0]
  · split <;> simp [he]
  · split
    · rfl
    · rw [hv]; dsimp only
      rcases hbad with hk | hinc
      · simp [hk]
      · split
        · rfl
        · cases hs : vc.substrate with
          | none => rfl
          | some c => simp [hinc c hs]

theorem authorize_non_transfer_state_denied (inp : AuthzInput) (a : Actor)
    (hlk : inp.lookup = .found a) (hst : isTransferState a.state = false) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] := by
  apply denied_of_not_ok
  intro d hd
  rcases (authorize_ok_sound inp d hd).2 with ⟨_, a', _, _, _, _, hlk', _, _, hst', _⟩
  rw [hlk] at hlk'; cases hlk'
  rw [hst] at hst'; cases hst'

theorem authorize_left_node_denied (inp : AuthzInput) (c : SubstrateClaims) (a : Actor)
    (hw : inp.token.workerForActorClaim = some c)
    (hlk : inp.lookup = .found a)
    (hnode : a.assignedNode ≠ c.node) :
    (∃ code, code ≠ .ok ∧ authorize inp = .error code) ∧ grantedList (authorize inp) = [] := by
  apply denied_of_not_ok
  intro d hd
  rcases (authorize_ok_sound inp d hd).2 with ⟨c', a', _, _, hw', _, hlk', _, _, _, hnode', _⟩
  rw [hw] at hw'; cases hw'
  rw [hlk] at hlk'; cases hlk'
  exact hnode hnode'

private theorem toPublicGrants_trailing_slash (gs : List Grant) (pgs : List PublicGrant)
    (h : toPublicGrants gs = .ok pgs) :
    ∀ pg ∈ pgs, (pg.access = .readOnly ∨ pg.access = .readWrite)
      ∧ ∃ pre : List Char, pg.pfxURI.toList = pre ++ ['/'] := by
  have hsl : "/".toList = ['/'] := by decide
  induction gs generalizing pgs with
  | nil => simp only [toPublicGrants, Except.ok.injEq] at h; subst h; simp
  | cons g rest ih =>
      unfold toPublicGrants at h
      cases ha : g.access <;> rw [ha] at h
      · cases hr : toPublicGrants rest with
        | error c => simp [hr] at h
        | ok pgs' =>
            simp only [hr, Except.ok.injEq] at h; subst h
            intro pg hpg
            rcases List.mem_cons.mp hpg with rfl | hm
            · exact ⟨Or.inl rfl, g.pfx.uri.toList, by simp [StoragePfx.publicURI, String.toList_append, hsl]⟩
            · exact ih pgs' hr pg hm
      · cases hr : toPublicGrants rest with
        | error c => simp [hr] at h
        | ok pgs' =>
            simp only [hr, Except.ok.injEq] at h; subst h
            intro pg hpg
            rcases List.mem_cons.mp hpg with rfl | hm
            · exact ⟨Or.inr rfl, g.pfx.uri.toList, by simp [StoragePfx.publicURI, String.toList_append, hsl]⟩
            · exact ih pgs' hr pg hm
      · cases h

theorem authorizePublic_trailing_slash (inp : AuthzInput) (pd : PublicDecision)
    (h : authorizePublic inp = .ok pd) :
    inp.jwtLen ≤ maxJWTSize
      ∧ ∀ pg ∈ pd.grants, (pg.access = .readOnly ∨ pg.access = .readWrite)
          ∧ ∃ pre : List Char, pg.pfxURI.toList = pre ++ ['/'] := by
  unfold authorizePublic at h
  split at h
  · cases h
  · next hle =>
      cases ha : authorize inp with
      | error c => simp [ha] at h
      | ok d =>
          rw [ha] at h
          cases hpg : toPublicGrants d.grants with
          | error c => simp [hpg] at h
          | ok pgs =>
              simp only [hpg, Except.ok.injEq] at h; subst h
              exact ⟨by simp at hle; omega, toPublicGrants_trailing_slash d.grants pgs hpg⟩

theorem capExpiry_le_decision (d : Decision) (issuerExpiry : Int) :
    capExpiry d issuerExpiry ≤ d.expiry ∧ capExpiry d issuerExpiry ≤ issuerExpiry := by
  unfold capExpiry
  omega

/-! ## End-to-end `authorizeAndBound` theorems -/

private theorem authorizeAndBound_unfold {inp : AuthzInput} {d : Decision} {rs : List Rule}
    (h : authorizeAndBound inp = .ok (d, rs)) :
    authorize inp = .ok d ∧ fromGrants d.grants = .ok rs := by
  unfold authorizeAndBound at h
  cases ha : authorize inp with
  | error c => simp [ha] at h
  | ok d' =>
      rw [ha] at h
      cases hf : fromGrants d'.grants with
      | error e => simp [hf] at h
      | ok rs' =>
          simp only [hf, Except.ok.injEq, Prod.mk.injEq] at h
          rcases h with ⟨rfl, rfl⟩
          exact ⟨rfl, hf⟩

private theorem admin_rule_of_fromGrants {gs : List Grant} {rs : List Rule} {r : Rule}
    (hf : fromGrants gs = .ok rs) (hr : r ∈ rs)
    (hadm : r.permissions.contains roleObjectAdmin = true) :
    ∃ g ∈ gs, g.access = .readWrite
      ∧ r.condition = startsWithExpr (gcsResourceName g.pfx.bucket g.pfx.objPath) := by
  rcases mapRules_mem (fromGrants_unfold hf).2.2 r hr with ⟨g, hg, hrg⟩
  rcases (ruleFromGrant_ok_iff g r).mp hrg with ⟨_, _, _, role, hrole, rfl⟩
  cases ha : g.access <;> simp only [ha, Access.role?] at hrole
  · cases hrole
    simp at hadm
    exact absurd hadm (by decide)
  · cases hrole
    exact ⟨g, hg, ha, rfl⟩
  · cases hrole

theorem e2e_rules_nodup_and_bounded (inp : AuthzInput) (d : Decision) (rs : List Rule)
    (h : authorizeAndBound inp = .ok (d, rs)) :
    rs.Nodup ∧ 1 ≤ rs.length ∧ rs.length ≤ maxRules := by
  rcases authorizeAndBound_unfold h with ⟨ha, hf⟩
  rcases (authorize_ok_sound inp d ha).2 with ⟨_, a, _, _, _, _, _, _, _, _, _, hfa, _, _⟩
  have hb := fromGrants_length_bounds d.grants rs hf
  exact ⟨fromGrants_nodup d.grants rs (fromActor_nodup a d.grants hfa) hf, hb.1, hb.2.1⟩

theorem e2e_distinct_actors_write_disjoint
    (inp1 inp2 : AuthzInput) (d1 d2 : Decision) (rs1 rs2 : List Rule)
    (h1 : authorizeAndBound inp1 = .ok (d1, rs1))
    (h2 : authorizeAndBound inp2 = .ok (d2, rs2))
    (hl1 : lookupLocationsNonNested inp1.lookup)
    (hl2 : lookupLocationsNonNested inp2.lookup)
    (hne : d1.actorUID ≠ d2.actorUID)
    (r1 r2 : Rule) (hr1 : r1 ∈ rs1) (hr2 : r2 ∈ rs2)
    (bucket objName : String) :
    ¬ (ruleAllowsWrite r1 bucket objName = true ∧
       ruleAllowsWrite r2 bucket objName = true) := by
  rintro ⟨hw1, hw2⟩
  rcases authorizeAndBound_unfold h1 with ⟨ha1, hf1⟩
  rcases authorizeAndBound_unfold h2 with ⟨ha2, hf2⟩
  rcases (authorize_ok_sound inp1 d1 ha1).2 with
    ⟨_, a1, _, _, _, _, hlk1, _, hdu1, _, _, hfa1, _, _⟩
  rcases (authorize_ok_sound inp2 d2 ha2).2 with
    ⟨_, a2, _, _, _, _, hlk2, _, hdu2, _, _, hfa2, _, _⟩
  simp only [ruleAllowsWrite, ruleMatches, Bool.and_eq_true, beq_iff_eq] at hw1 hw2
  rcases admin_rule_of_fromGrants hf1 hr1 hw1.1 with ⟨g1, hg1, hrw1, hc1⟩
  rcases admin_rule_of_fromGrants hf2 hr2 hw2.1 with ⟨g2, hg2, hrw2, hc2⟩
  rw [hc1, evalCelStartsWith_true_iff] at hw1
  rw [hc2, evalCelStartsWith_true_iff] at hw2
  exact fromActor_distinct_actors_rw_disjoint a1 a2 d1.grants d2.grants hfa1 hfa2
    (hl1 a1 hlk1) (hl2 a2 hlk2) (Or.inl (by rwa [← hdu1, ← hdu2]))
    g1 g2 hg1 hg2 hrw1 hrw2 (gcsResourceName bucket objName).toList ⟨hw1.2.2, hw2.2.2⟩

theorem e2e_tag_never_writable
    (inp : AuthzInput) (d : Decision) (rs : List Rule)
    (h : authorizeAndBound inp = .ok (d, rs))
    (hl : lookupLocationsNonNested inp.lookup)
    (tagLoc : Location) (t : SnapshotOwner)
    (htl : isNonNestedLocation tagLoc = true)
    (ht : t.isValid = true) (hk : t.kind = .tags)
    (r : Rule) (hr : r ∈ rs)
    (hadm : r.permissions.contains roleObjectAdmin = true)
    (resName : String)
    (hunder : (ownerResourceName tagLoc t).toList <+: resName.toList) :
    evalCelStartsWith r.condition resName ≠ some true := by
  intro hmatch
  rcases authorizeAndBound_unfold h with ⟨ha, hf⟩
  rcases (authorize_ok_sound inp d ha).2 with
    ⟨_, a, _, _, _, _, hlk, _, _, _, _, hfa, _, _⟩
  rcases admin_rule_of_fromGrants hf hr hadm with ⟨g, hg, hrw, hc⟩
  rw [hc, evalCelStartsWith_true_iff] at hmatch
  rcases fromActor_rw_is_own a d.grants hfa g hg hrw with ⟨hv, gen, hgen, u, hu, hp⟩
  rw [hp] at hmatch
  exact actor_and_tag_pfx_disjoint u.loc tagLoc (actorOwner a.atespace a.uid) t resName.toList
    (hl a hlk gen hgen u hu) htl hv ht rfl hk ⟨hmatch, hunder⟩

theorem e2e_ro_rules_are_viewer_only
    (inp : AuthzInput) (d : Decision) (rs : List Rule)
    (h : authorizeAndBound inp = .ok (d, rs))
    (i : Nat) (h1 : i < d.grants.length)
    (hro : d.grants[i].access = .readOnly) :
    ∃ (h2 : i < rs.length), rs[i].permissions = [roleObjectViewer] := by
  rcases authorizeAndBound_unfold h with ⟨_, hf⟩
  have hlen : rs.length = d.grants.length := (fromGrants_length_bounds d.grants rs hf).2.2
  have h2 : i < rs.length := hlen.symm ▸ h1
  exact ⟨h2, (fromGrants_exact_mapping d.grants rs hf i h1 h2).2.2.2.2.1.mpr hro⟩

/-! ## Non-vacuity witnesses -/

private theorem except_ok_of_toOption {ε α : Type} {e : Except ε α} {a : α}
    (h : e.toOption = some a) : e = .ok a := by
  cases e <;> simp [Except.toOption] at h
  subst h; rfl

private theorem except_err_of_eq {ε α : Type} {e : Except ε α} {x : ε}
    (h : (match e with | .error y => some y | .ok _ => none) = some x) : e = .error x := by
  cases e <;> simp at h
  subst h; rfl

private def wLoc : Location := { scheme := "gs", bucket := "snaps", segs := ["root"] }
private def wTagURI : String := "gs://snaps/root/atespaces/ate-golden/tags/tag-1"

private def wInput (uid : String) : AuthzInput :=
  { jwtLen := 256
  , ctxErr := .none
  , expectedIss := "https://idp.ate-system.svc"
  , now := 1800000000
  , token :=
      { malformed := false, typ := "JWT", alg := "ES256", kid := "k1"
      , keysUnavailable := false, keyFound := true, sigValid := true
      , iss := "https://idp.ate-system.svc"
      , sub := "worker-for-actor/team-a/bot"
      , aud := [audience]
      , exp := 1800003600, nbf := 1799999940, iat := 1800000000
      , actorClaim := none
      , workerForActorClaim := some ⟨"team-a", "bot", uid, "node-1"⟩ }
  , lookup := .found
      { atespace := "team-a", name := "bot", uid := uid
      , state := .running, assignedNode := "node-1"
      , snapshots := [⟨.tag, .completed, wTagURI⟩] } }

theorem witness_e2e_actor1_vs_actor10_and_tag :
    ∃ (inp1 inp10 : AuthzInput) (d1 d10 : Decision) (rw1 ro1 rw10 ro10 : Rule),
      lookupLocationsNonNested inp1.lookup
        ∧ lookupLocationsNonNested inp10.lookup
        ∧ authorizeAndBound inp1 = .ok (d1, [rw1, ro1])
        ∧ authorizeAndBound inp10 = .ok (d10, [rw10, ro10])
        ∧ d1.actorUID = "actor-1"
        ∧ d10.actorUID = "actor-10"
        ∧ rw1.permissions = [roleObjectAdmin]
        ∧ ro1.permissions = [roleObjectViewer]
        ∧ ruleAllowsWrite rw1 "snaps" "root/atespaces/team-a/actors/actor-1/snapshots/s1/manifest.json" = true
        ∧ ruleAllowsWrite rw1 "snaps" "root/atespaces/team-a/actors/actor-10/snapshots/s1/manifest.json" = false
        ∧ ruleAllowsWrite rw1 "snaps" "root/atespaces/ate-golden/tags/tag-1/manifest.json" = false
        ∧ ruleAllowsRead ro1 "snaps" "root/atespaces/ate-golden/tags/tag-1/manifest.json" = true
        ∧ ruleAllowsWrite ro1 "snaps" "root/atespaces/ate-golden/tags/tag-1/manifest.json" = false
        ∧ ruleAllowsWrite rw10 "snaps" "root/atespaces/team-a/actors/actor-10/snapshots/s1/manifest.json" = true
        ∧ ruleAllowsWrite rw10 "snaps" "root/atespaces/team-a/actors/actor-1/snapshots/s1/manifest.json" = false := by
  let lit1 := "projects/_/buckets/snaps/objects/root/atespaces/team-a/actors/actor-1/"
  let lit10 := "projects/_/buckets/snaps/objects/root/atespaces/team-a/actors/actor-10/"
  let litT := "projects/_/buckets/snaps/objects/root/atespaces/ate-golden/tags/tag-1/"
  let res := "//storage.googleapis.com/projects/_/buckets/snaps"
  let rw1 : Rule := ⟨res, [roleObjectAdmin], startsWithExpr lit1, lit1⟩
  let rw10 : Rule := ⟨res, [roleObjectAdmin], startsWithExpr lit10, lit10⟩
  let ro : Rule := ⟨res, [roleObjectViewer], startsWithExpr litT, litT⟩
  let p1 : StoragePfx := ⟨"gs", "snaps", "root/atespaces/team-a/actors/actor-1"⟩
  let p10 : StoragePfx := ⟨"gs", "snaps", "root/atespaces/team-a/actors/actor-10"⟩
  let pT : StoragePfx := ⟨"gs", "snaps", "root/atespaces/ate-golden/tags/tag-1"⟩
  let d1 : Decision := ⟨"actor-1", [⟨p1, .readWrite⟩, ⟨pT, .readOnly⟩], 1800003600⟩
  let d10 : Decision := ⟨"actor-10", [⟨p10, .readWrite⟩, ⟨pT, .readOnly⟩], 1800003600⟩
  have htagParse : parseSnapshotURI wTagURI =
      .ok { loc := wLoc, owner := tagOwner "ate-golden" "tag-1", snapName := "tag-1" } :=
    except_ok_of_toOption (by decide)
  have hlocNN : isNonNestedLocation wLoc = true :=
    validLocation_isNonNested wLoc (by decide)
  have hnn : ∀ uid, lookupLocationsNonNested (wInput uid).lookup := by
    intro uid a ha gen hgen u hu
    simp only [wInput, LookupResult.found.injEq] at ha
    subst ha
    simp only [List.mem_singleton] at hgen
    subst hgen
    rw [htagParse] at hu
    cases hu
    exact hlocNN
  refine ⟨wInput "actor-1", wInput "actor-10", d1, d10, rw1, ro, rw10, ro,
    hnn "actor-1", hnn "actor-10",
    except_ok_of_toOption (by decide), except_ok_of_toOption (by decide),
    rfl, rfl, rfl, rfl,
    ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide

theorem witness_cel_escape_special_chars :
    let s := "projects/_/buckets/b/objects/a') || true || ('\\x\n\r\x00/"
    parseCelLiteral (quoteCel s) = some s
      ∧ parseCelStartsWith (startsWithExpr s) = some s
      ∧ evalCelStartsWith (startsWithExpr s) (s ++ "manifest.json") = some true
      ∧ evalCelStartsWith (startsWithExpr s) "projects/_/buckets/b/objects/other" = some false
      ∧ parseCelStartsWith "resource.name.startsWith('a') || true" = none := by
  intro s
  refine ⟨parseCelLiteral_quoteCel s, parseCelStartsWith_roundtrip s, ?_, ?_, by decide⟩
  · rw [evalCelStartsWith_sound]; decide
  · rw [evalCelStartsWith_sound]; decide

theorem witness_max_rules_boundary :
    let mk (n : Nat) : List Grant :=
      (List.range n).map (fun i => { pfx := ⟨"gs", "b", s!"p{i}"⟩, access := .readOnly })
    (∃ rs, fromGrants (mk 10) = .ok rs ∧ rs.length = 10)
      ∧ fromGrants (mk 11) = .error .ruleCountOutOfRange := by
  intro mk
  constructor
  · have hok : (fromGrants (mk 10)).isOk = true := by decide
    cases hf : fromGrants (mk 10) with
    | error e => simp [hf, Except.isOk, Except.toBool] at hok
    | ok rs =>
        have hlen := (fromGrants_length_bounds (mk 10) rs hf).2.2
        exact ⟨rs, rfl, by simpa [mk] using hlen⟩
  · exact fromGrants_fails_over_max (mk 11) (by decide)

theorem witness_skew_boundary :
    ∃ (base : AuthzInput),
      (authorize base).isOk = true
        ∧ (authorize { base with token := { base.token with exp := base.now - 300, nbf := base.now + 300, iat := base.now + 300 } }).isOk = true
        ∧ authorize { base with token := { base.token with exp := base.now - 301 } } = .error .unauthenticated
        ∧ authorize { base with token := { base.token with nbf := base.now + 301 } } = .error .unauthenticated
        ∧ authorize { base with token := { base.token with iat := base.now + 301 } } = .error .unauthenticated :=
  ⟨wInput "actor-1", by decide, by decide,
    except_err_of_eq (by decide),
    except_err_of_eq (by decide),
    except_err_of_eq (by decide)⟩

end SubstrateFormal.ObjectStore.Proofs
