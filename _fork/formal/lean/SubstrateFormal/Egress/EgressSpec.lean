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
import SubstrateFormal.Egress.EgressProofs

/-!
# Envoy egress SNI rule and policy-store specification

FORK-ONLY(substrate-rl): public theorem statements for the egress `SniRule`
matching, normalization, specificity-sorting, and per-thread policy-store
contract. Every theorem has a one-line body delegating to `EgressProofs.lean`.

`tlsVerdict` and `StoreState` express the target contract described in
`EgressModel.lean`. The golden conformance table checks `patternMatches`,
`transportVerdict`, `sniRules`, `tlsVerdict`, `normalizeHostname`, and
`StoreState` on the cases in `rl_egress_model.golden.json`.
-/

namespace SubstrateFormal.Egress.Spec

open SubstrateFormal.Egress

/-! ## Normalization and hostname validation -/

/-- `lowerAsciiChar` leaves every scalar value outside ASCII `A`..`Z` intact. -/
theorem lowerAsciiChar_non_upper (c : Char)
    (h : ¬ (65 ≤ c.toNat ∧ c.toNat ≤ 90)) :
    lowerAsciiChar c = c :=
  Proofs.lowerAsciiChar_non_upper c h

/-- `lowerAsciiChar` never folds a non-ASCII scalar value (such as U+212A). -/
theorem lowerAsciiChar_non_ascii (c : Char) (h : 128 ≤ c.toNat) :
    lowerAsciiChar c = c :=
  Proofs.lowerAsciiChar_non_ascii c h

/-- `lowerAsciiChar` is idempotent on all scalar values. -/
theorem lowerAsciiChar_idempotent (c : Char) :
    lowerAsciiChar (lowerAsciiChar c) = lowerAsciiChar c :=
  Proofs.lowerAsciiChar_idempotent c

/-- `stripOneTrailingDot` removes exactly one trailing dot. -/
theorem stripOneTrailingDot_append_dot (cs : List Char) :
    stripOneTrailingDot (cs ++ ['.']) = cs :=
  Proofs.stripOneTrailingDot_append_dot cs

/-- `stripOneTrailingDot` leaves inputs without a trailing dot unchanged. -/
theorem stripOneTrailingDot_no_trailing_dot (cs : List Char)
    (h : cs.getLast? ≠ some '.') :
    stripOneTrailingDot cs = cs :=
  Proofs.stripOneTrailingDot_no_trailing_dot cs h

/-- `normalizeSniChars` folds ASCII and removes only the final dot of `cs ++ ['.']`. -/
theorem normalizeSni_strips_single_dot (cs : List Char) :
    normalizeSniChars (cs ++ ['.']) = lowerAsciiChars cs :=
  Proofs.normalizeSni_strips_single_dot cs

/-- Every valid hostname is non-empty, at most 253 characters long, uses only
    lowercase ASCII letters, digits, `'-'`, and `'.'`, and has no leading or
    trailing dot. -/
theorem isValidHostnameChars_properties (cs : List Char)
    (h : isValidHostnameChars cs = true) :
    cs ≠ []
      ∧ cs.length ≤ maxDnsHostnameLen
      ∧ (∀ c ∈ cs, isDnsHostnameChar c = true)
      ∧ cs.head? ≠ some '.'
      ∧ cs.getLast? ≠ some '.' :=
  Proofs.isValidHostnameChars_properties cs h

/-- Any output of `normalizeHostname` equals `normalizeSni raw` and passes
    `isValidHostname`. -/
theorem normalizeHostname_some_valid (raw h : String)
    (hn : normalizeHostname raw = some h) :
    h = normalizeSni raw ∧ isValidHostname h = true :=
  Proofs.normalizeHostname_some_valid raw h hn

/-- `normalizeHostname` is idempotent on accepted hostnames. -/
theorem normalizeHostname_idempotent (raw h : String)
    (hn : normalizeHostname raw = some h) :
    normalizeHostname h = some h :=
  Proofs.normalizeHostname_idempotent raw h hn

/-! ## Pattern parsing and wildcard soundness -/

/-- No pattern matches the empty character list. -/
theorem patternMatchesChars_empty_host (pat : List Char) :
    patternMatchesChars pat [] = false :=
  Proofs.patternMatchesChars_empty_host pat

/-- No pattern matches the empty hostname string. -/
theorem patternMatches_empty_host (pat : String) :
    patternMatches pat "" = false :=
  Proofs.patternMatches_empty_host pat

/-- `"*"` matches a hostname iff it is non-empty. -/
theorem patternMatches_star_iff (h : String) :
    patternMatches "*" h = true ↔ h ≠ "" :=
  Proofs.patternMatches_star_iff h

/-- `*.d` matches `h` iff `h = lbl ++ '.' :: d` for a single non-empty label
    `lbl` containing no dot. -/
theorem patternMatchesChars_wildcard_iff (d h : List Char) :
    patternMatchesChars ('*' :: '.' :: d) h = true ↔
      ∃ lbl : List Char, lbl ≠ [] ∧ '.' ∉ lbl ∧ h = lbl ++ '.' :: d :=
  Proofs.patternMatchesChars_wildcard_iff d h

/-- An exact-ranked pattern matches `h` iff `h` is non-empty and equals `pat`. -/
theorem patternMatchesChars_exact_iff (pat h : List Char)
    (hex : patternRankChars pat = .exact) :
    patternMatchesChars pat h = true ↔ h ≠ [] ∧ pat = h :=
  Proofs.patternMatchesChars_exact_iff pat h hex

/-- `*.d` never matches the apex `d`. -/
theorem wildcard_never_matches_apex (d : List Char) :
    patternMatchesChars ('*' :: '.' :: d) d = false :=
  Proofs.wildcard_never_matches_apex d

/-- `*.d` never matches `.d` (empty leftmost label). -/
theorem wildcard_never_matches_empty_label (d : List Char) :
    patternMatchesChars ('*' :: '.' :: d) ('.' :: d) = false :=
  Proofs.wildcard_never_matches_empty_label d

/-- `*.d` never matches `pfx ++ d` without a dot boundary immediately before `d`
    (such as `evild` or `evil-example.com`). -/
theorem wildcard_never_matches_no_dot_boundary (pfx d : List Char)
    (hlast : pfx.getLast? ≠ some '.') :
    patternMatchesChars ('*' :: '.' :: d) (pfx ++ d) = false :=
  Proofs.wildcard_never_matches_no_dot_boundary pfx d hlast

/-- `*.d` never matches two or more labels before `d` (such as `a.b.example.com`). -/
theorem wildcard_never_matches_multi_label (l1 l2 d : List Char) :
    patternMatchesChars ('*' :: '.' :: d) (l1 ++ '.' :: l2 ++ '.' :: d) = false :=
  Proofs.wildcard_never_matches_multi_label l1 l2 d

/-- `*.d` never matches a hostname with extra characters appended after `d`. -/
theorem wildcard_never_matches_trailing_extra (lbl d extra : List Char)
    (hnodot : '.' ∉ lbl) (hextra : extra ≠ []) :
    patternMatchesChars ('*' :: '.' :: d) (lbl ++ '.' :: (d ++ extra)) = false :=
  Proofs.wildcard_never_matches_trailing_extra lbl d extra hnodot hextra

/-- Two distinct single-label wildcards never match the same hostname. -/
theorem wildcard_match_unique_suffix (d1 d2 h : List Char)
    (h1 : patternMatchesChars ('*' :: '.' :: d1) h = true)
    (h2 : patternMatchesChars ('*' :: '.' :: d2) h = true) :
    d1 = d2 :=
  Proofs.wildcard_match_unique_suffix d1 d2 h h1 h2

/-- A deeper wildcard `*.sub.d` matches `x.sub.d` while the shallower wildcard
    `*.d` does not. -/
theorem wildcard_deeper_excludes_shallower (x sub d : List Char)
    (hx : x ≠ []) (hxdot : '.' ∉ x) :
    patternMatchesChars ('*' :: '.' :: (sub ++ '.' :: d)) (x ++ '.' :: (sub ++ '.' :: d)) = true
      ∧ patternMatchesChars ('*' :: '.' :: d) (x ++ '.' :: (sub ++ '.' :: d)) = false :=
  Proofs.wildcard_deeper_excludes_shallower x sub d hx hxdot

/-- Two patterns of the same `NameRank` that match the same hostname are equal. -/
theorem same_rank_match_same_pattern (p1 p2 h : String)
    (hr : patternRank p1 = patternRank p2)
    (h1 : patternMatches p1 h = true)
    (h2 : patternMatches p2 h = true) :
    p1 = p2 :=
  Proofs.same_rank_match_same_pattern p1 p2 h hr h1 h2

/-- Every parsed pattern renders back to its input and satisfies `WellFormed`. -/
theorem parseHostnamePattern_roundtrip_and_wf (raw : String) (p : HostnamePattern)
    (hp : parseHostnamePattern raw = some p) :
    p.render = raw ∧ p.WellFormed :=
  Proofs.parseHostnamePattern_roundtrip_and_wf raw p hp

/-- Nested wildcards `*.*.d` are always rejected by `parseHostnamePattern`. -/
theorem parseHostnamePattern_rejects_nested_wildcard (d : String) :
    parseHostnamePattern ("*.*." ++ d) = none :=
  Proofs.parseHostnamePattern_rejects_nested_wildcard d

/-- Every policy produced by `compilePolicy` satisfies `PolicyWellFormed`. -/
theorem compilePolicy_wellFormed (rules : List PolicyRule) :
    PolicyWellFormed (compilePolicy rules) :=
  Proofs.compilePolicy_wellFormed rules

/-! ## Specificity order, sorting, and first-match-wins -/

/-- `MatchRank.beats` is irreflexive. -/
theorem matchRank_beats_irrefl (a : MatchRank) : a.beats a = false :=
  Proofs.matchRank_beats_irrefl a

/-- `MatchRank.le` is reflexive. -/
theorem matchRank_le_refl (a : MatchRank) : a.le a = true :=
  Proofs.matchRank_le_refl a

/-- `MatchRank.le` is transitive. -/
theorem matchRank_le_trans {a b c : MatchRank}
    (hab : a.le b = true) (hbc : b.le c = true) : a.le c = true :=
  Proofs.matchRank_le_trans hab hbc

/-- `MatchRank.le` is total. -/
theorem matchRank_le_total (a b : MatchRank) :
    a.le b = true ∨ b.le a = true :=
  Proofs.matchRank_le_total a b

/-- `MatchRank.le` is antisymmetric. -/
theorem matchRank_le_antisymm {a b : MatchRank}
    (hab : a.le b = true) (hba : b.le a = true) : a = b :=
  Proofs.matchRank_le_antisymm hab hba

/-- Exact beats wildcard, exact and wildcard beat `*` regardless of port rank,
    and a named port beats all ports at equal name rank. -/
theorem matchRank_precedence (p1 p2 : PortRank) (n : NameRank) :
    (MatchRank.mk .exact p1).beats (MatchRank.mk .wildcard p2) = true
      ∧ (MatchRank.mk .exact p1).beats (MatchRank.mk .any p2) = true
      ∧ (MatchRank.mk .wildcard p1).beats (MatchRank.mk .any p2) = true
      ∧ (MatchRank.mk n .named).beats (MatchRank.mk n .all) = true :=
  Proofs.matchRank_precedence p1 p2 n

/-- `sortRanked` returns a permutation of its input. -/
theorem sortRanked_perm (xs : List RankedRule) :
    (sortRanked xs).Perm xs :=
  Proofs.sortRanked_perm xs

/-- `sortRanked` preserves membership. -/
theorem sortRanked_mem_iff (xs : List RankedRule) (r : RankedRule) :
    r ∈ sortRanked xs ↔ r ∈ xs :=
  Proofs.sortRanked_mem_iff xs r

/-- `sortRanked` orders entries from most specific to least specific. -/
theorem sortRanked_sorted (xs : List RankedRule) :
    (sortRanked xs).Pairwise (fun a b => a.rank.le b.rank = true) :=
  Proofs.sortRanked_sorted xs

/-- `sortRanked` preserves input order and multiplicity within each rank. -/
theorem sortRanked_stable (xs : List RankedRule) (rk : MatchRank) :
    (sortRanked xs).filter (fun e => decide (e.rank = rk)) =
      xs.filter (fun e => decide (e.rank = rk)) :=
  Proofs.sortRanked_stable xs rk

/-- `sortRules` orders bare `SniRule` lists from most specific to least specific. -/
theorem sortRules_sorted (rules : List SniRule) :
    (sortRules rules).Pairwise (fun a b => (patternRank a.pattern).toNat ≤ (patternRank b.pattern).toNat) :=
  Proofs.sortRules_sorted rules

/-- `sortRules` returns a permutation of its input. -/
theorem sortRules_perm (rules : List SniRule) :
    (sortRules rules).Perm rules :=
  Proofs.sortRules_perm rules

/-- On any sorted `RankedRule` list, `firstMatchRanked` returns a matching entry
    that no other matching entry strictly beats. -/
theorem firstMatchRanked_most_specific (entries : List RankedRule) (h : String) (w : RankedRule)
    (hsorted : entries.Pairwise (fun a b => a.rank.le b.rank = true))
    (hfind : firstMatchRanked entries h = some w) :
    w ∈ entries
      ∧ patternMatches w.rule.pattern h = true
      ∧ ∀ r ∈ entries, patternMatches r.rule.pattern h = true →
          w.rank.le r.rank = true ∧ r.rank.beats w.rank = false :=
  Proofs.firstMatchRanked_most_specific entries h w hsorted hfind

/-- `firstMatchRanked` returns `none` iff no entry matches `h`. -/
theorem firstMatchRanked_none_iff (entries : List RankedRule) (h : String) :
    firstMatchRanked entries h = none ↔
      ∀ r ∈ entries, patternMatches r.rule.pattern h = false :=
  Proofs.firstMatchRanked_none_iff entries h

/-- For every rule list and hostname, `firstMatch (sortRules rules) h` picks a
    most-specific matching rule from `rules`. -/
theorem firstMatch_sortRules_most_specific (rules : List SniRule) (h : String) (w : SniRule)
    (hfind : firstMatch (sortRules rules) h = some w) :
    w ∈ rules
      ∧ patternMatches w.pattern h = true
      ∧ ∀ r ∈ rules, patternMatches r.pattern h = true →
          (patternRank w.pattern).toNat ≤ (patternRank r.pattern).toNat :=
  Proofs.firstMatch_sortRules_most_specific rules h w hfind

/-- For every compiled policy, port, and hostname, `evalFirstMatch` on
    `sniRules policy port` either denies because no TLS entry matches, or
    returns the verdict of a most-specific matching TLS entry. -/
theorem sniRules_most_specific (policy : List CompiledRule) (port : Nat) (h : String) :
    (∀ e ∈ rankedEntries policy port, patternMatches e.rule.pattern h = false)
      ∧ evalFirstMatch (sniRules policy port) h = .denied
    ∨ ∃ w ∈ rankedEntries policy port,
        patternMatches w.rule.pattern h = true
          ∧ firstMatch (sniRules policy port) h = some w.rule
          ∧ evalFirstMatch (sniRules policy port) h = modeToVerdict w.rule.mode
          ∧ ∀ e ∈ rankedEntries policy port, patternMatches e.rule.pattern h = true →
              w.rank.le e.rank = true ∧ e.rank.beats w.rank = false :=
  Proofs.sniRules_most_specific policy port h

/-- `http` rules never appear in `sniRules`, mirroring `Policy.SNIRules`. -/
theorem sniRules_ignores_http (policy : List CompiledRule) (port : Nat) :
    sniRules policy port =
      sniRules (policy.filter fun r => decide (r.proto ≠ .http)) port :=
  Proofs.sniRules_ignores_http policy port

/-- A policy containing only `http` rules emits no SNI rules and denies TLS. -/
theorem http_only_policy_denies_tls (policy : List CompiledRule) (port : Nat)
    (sni : Option String) (honly : ∀ r ∈ policy, r.proto = .http) :
    sniRules policy port = []
      ∧ tlsVerdict (some (sniRules policy port)) sni = .denied :=
  Proofs.http_only_policy_denies_tls policy port sni honly

/-- `sniRules` of a well-formed policy is sorted by `patternRank`. -/
theorem sniRules_sorted_by_name_rank (policy : List CompiledRule) (port : Nat)
    (hwf : PolicyWellFormed policy) :
    (sniRules policy port).Pairwise
      (fun a b => (patternRank a.pattern).toNat ≤ (patternRank b.pattern).toNat) :=
  Proofs.sniRules_sorted_by_name_rank policy port hwf

/-- For a well-formed policy without admission ties, permuting the rules leaves
    both `firstMatch` and `evalFirstMatch` on `sniRules` unchanged. -/
theorem sniRules_perm_invariant (p1 p2 : List CompiledRule) (port : Nat) (h : String)
    (hwf : PolicyWellFormed p1)
    (hnotie : noAdmissionTie p1 = true)
    (hperm : p1.Perm p2) :
    firstMatch (sniRules p1 port) h = firstMatch (sniRules p2 port) h
      ∧ evalFirstMatch (sniRules p1 port) h = evalFirstMatch (sniRules p2 port) h :=
  Proofs.sniRules_perm_invariant p1 p2 port h hwf hnotie hperm

/-- A matching entry that strictly beats every matching `passthrough` entry
    prevents `sniRules` from selecting `.passthrough`. -/
theorem sniRules_more_specific_mitm_blocks_passthrough
    (policy : List CompiledRule) (port : Nat) (h : String) (m : RankedRule)
    (hm_in : m ∈ rankedEntries policy port)
    (hm_match : patternMatches m.rule.pattern h = true)
    (hm_beats : ∀ p ∈ rankedEntries policy port,
        p.rule.mode = sniModePassthrough →
        patternMatches p.rule.pattern h = true →
        m.rank.beats p.rank = true) :
    evalFirstMatch (sniRules policy port) h ≠ .passthrough :=
  Proofs.sniRules_more_specific_mitm_blocks_passthrough policy port h m hm_in hm_match hm_beats

/-! ## Fail-closed verdicts -/

/-- A missing policy always denies TLS. -/
theorem tlsVerdict_none_policy (sni : Option String) :
    tlsVerdict none sni = .denied :=
  Proofs.tlsVerdict_none_policy sni

/-- A missing SNI always denies TLS. -/
theorem tlsVerdict_none_sni (policy : Option (List SniRule)) :
    tlsVerdict policy none = .denied :=
  Proofs.tlsVerdict_none_sni policy

/-- An empty SNI always denies TLS. -/
theorem tlsVerdict_empty_sni (policy : Option (List SniRule)) :
    tlsVerdict policy (some "") = .denied :=
  Proofs.tlsVerdict_empty_sni policy

/-- A bare dot SNI always denies TLS. -/
theorem tlsVerdict_dot_sni (policy : Option (List SniRule)) :
    tlsVerdict policy (some ".") = .denied :=
  Proofs.tlsVerdict_dot_sni policy

/-- An SNI rejected by `normalizeHostname` always denies TLS. -/
theorem tlsVerdict_invalid_sni (policy : Option (List SniRule)) (raw : String)
    (hinv : normalizeHostname raw = none) :
    tlsVerdict policy (some raw) = .denied :=
  Proofs.tlsVerdict_invalid_sni policy raw hinv

/-- An empty rule list always denies TLS. -/
theorem tlsVerdict_empty_rules (sni : Option String) :
    tlsVerdict (some []) sni = .denied :=
  Proofs.tlsVerdict_empty_rules sni

/-- An unmatched hostname always evaluates to `.denied`. -/
theorem evalFirstMatch_unmatched_denied (rules : List SniRule) (h : String)
    (hnone : ∀ r ∈ rules, patternMatches r.pattern h = false) :
    evalFirstMatch rules h = .denied :=
  Proofs.evalFirstMatch_unmatched_denied rules h hnone

/-- An unknown mode on the first matching rule returns `.denied` without falling
    through to later rules. -/
theorem evalFirstMatch_unknown_mode_denied (rules : List SniRule) (h : String) (r : SniRule)
    (hfind : firstMatch rules h = some r)
    (hnm : r.mode ≠ sniModeMitm) (hnp : r.mode ≠ sniModePassthrough) :
    evalFirstMatch rules h = .denied :=
  Proofs.evalFirstMatch_unknown_mode_denied rules h r hfind hnm hnp

/-- `tlsVerdict` selects `.passthrough` iff a policy and valid SNI are present
    and the first matching rule has mode `"passthrough"`. -/
theorem tlsVerdict_passthrough_iff (policy : Option (List SniRule)) (sni : Option String) :
    tlsVerdict policy sni = .passthrough ↔
      ∃ rules raw h r,
        policy = some rules
          ∧ sni = some raw
          ∧ normalizeHostname raw = some h
          ∧ firstMatch rules h = some r
          ∧ r ∈ rules
          ∧ patternMatches r.pattern h = true
          ∧ r.mode = sniModePassthrough :=
  Proofs.tlsVerdict_passthrough_iff policy sni

/-- `tlsVerdict` never routes a TLS connection to `.cleartext`. -/
theorem tlsVerdict_never_cleartext (policy : Option (List SniRule)) (sni : Option String) :
    tlsVerdict policy sni ≠ .cleartext :=
  Proofs.tlsVerdict_never_cleartext policy sni

/-- Any detected transport other than `"tls"` or `"raw_buffer"` is denied. -/
theorem transportVerdict_unknown_denied (t : String)
    (h1 : t ≠ transportTls) (h2 : t ≠ transportRawBuffer) :
    transportVerdict (some t) = some .denied :=
  Proofs.transportVerdict_unknown_denied t h1 h2

/-- `connectionVerdict` selects `.mitm` or `.passthrough` only when the detected
    transport is `"tls"`. -/
theorem connectionVerdict_tls_only_mitm_or_passthrough
    (transport : Option String) (policy : Option (List SniRule)) (sni : Option String)
    (h : connectionVerdict transport policy sni = .mitm ∨
         connectionVerdict transport policy sni = .passthrough) :
    transport = some transportTls :=
  Proofs.connectionVerdict_tls_only_mitm_or_passthrough transport policy sni h

/-! ## Per-thread `EgressPolicyStore` lifecycle (target contract) -/

/-- The empty store satisfies `StoreInv`. -/
theorem store_inv_init (Sid : Type) : StoreInv (initStore Sid) :=
  Proofs.store_inv_init Sid

/-- Every `StoreAction` preserves `StoreInv`. -/
theorem store_inv_step {Sid : Type} [DecidableEq Sid]
    (s : StoreState Sid) (a : StoreAction Sid) (hinv : StoreInv s) :
    StoreInv (stepStore s a).1 :=
  Proofs.store_inv_step s a hinv

/-- Every finite trace preserves `StoreInv`. -/
theorem store_inv_run {Sid : Type} [DecidableEq Sid]
    (s : StoreState Sid) (trace : List (StoreAction Sid)) (hinv : StoreInv s) :
    StoreInv (runStore s trace).1 :=
  Proofs.store_inv_run s trace hinv

/-- Across every trace from `initStore`, looking up any live stream's key
    returns that stream's exact policy rules. -/
theorem store_live_stream_lookup_exact {Sid : Type} [DecidableEq Sid]
    (trace : List (StoreAction Sid)) :
    let s := (runStore (initStore Sid) trace).1
    ∀ b ∈ s.streams, storeLookup s.entries b.key = some b.rules :=
  Proofs.store_live_stream_lookup_exact trace

/-- Opening a stream whose key already holds a different policy returns
    `.collision` and leaves the store and existing policy unchanged. -/
theorem store_collision_rejected_no_swap {Sid : Type} [DecidableEq Sid]
    (s : StoreState Sid) (sid : Sid) (key : UInt64) (p1 p2 : List SniRule)
    (hlk : storeLookup s.entries key = some p1) (hne : p1 ≠ p2) :
    openStream s sid key p2 = (s, .collision)
      ∧ storeLookup (openStream s sid key p2).1.entries key = some p1 :=
  Proofs.store_collision_rejected_no_swap s sid key p1 p2 hlk hne

/-- Once all streams have been released, the store is empty and the gauge is 0. -/
theorem store_no_leak_when_all_closed {Sid : Type} [DecidableEq Sid]
    (trace : List (StoreAction Sid))
    (hclosed : (runStore (initStore Sid) trace).1.streams = []) :
    (runStore (initStore Sid) trace).1.entries = []
      ∧ (runStore (initStore Sid) trace).1.gauge = 0 :=
  Proofs.store_no_leak_when_all_closed trace hclosed

/-- Releasing an already-released stream (such as a deferred drop after
    `completeStream`) is a no-op. -/
theorem store_release_idempotent {Sid : Type} [DecidableEq Sid]
    (s : StoreState Sid) (sid : Sid) :
    releaseStream (releaseStream s sid).1 sid = ((releaseStream s sid).1, .noop) :=
  Proofs.store_release_idempotent s sid

/-- Every stored entry has reference count `1 + holderCount`, which is at least 2. -/
theorem store_strong_count_ge_two {Sid : Type} [DecidableEq Sid]
    (trace : List (StoreAction Sid)) (e : StoreEntry)
    (he : e ∈ (runStore (initStore Sid) trace).1.entries) :
    let s := (runStore (initStore Sid) trace).1
    strongCount s e.key = 1 + holderCount s.streams e.key
      ∧ 2 ≤ strongCount s e.key :=
  Proofs.store_strong_count_ge_two trace e he

/-! ## Non-vacuity witnesses -/

/-- Concrete witness exercising all four verdicts, unknown-mode fail-closed,
    missing/empty/invalid SNIs, missing/empty policies, and unknown transports. -/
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
      ∧ connectionVerdict (some "") (some rules) (some "api.example.com") = .denied :=
  Proofs.witness_verdicts_all_four

/-- Concrete witness exercising name and port precedence, deeper vs shallower
    wildcards, `http` exclusion, reversal invariance, and per-port filtering. -/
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
      ∧ tlsVerdict (some (sniRules cp 8443)) (some "other.net") = .denied :=
  Proofs.witness_specificity_and_port_precedence

/-- Concrete witness for ASCII-only folding, single trailing-dot stripping,
    U+212A Kelvin sign preservation, and rejection of IP-like and empty names. -/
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
      ∧ patternMatches "k.example.com" (normalizeSni "\u212a.example.com") = false :=
  Proofs.witness_normalize_case_dot_and_kelvin

/-- Concrete witness exercising insert, share, collision rejection without
    policy swap, deferred-drop removal on the second completion, and no-op
    drops afterward. -/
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
      ∧ o6 = .noop ∧ o7 = .noop ∧ s7.entries = [] ∧ s7.gauge = 0 :=
  Proofs.witness_store_share_collide_and_drain

end SubstrateFormal.Egress.Spec
