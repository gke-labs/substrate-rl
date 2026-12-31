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
# Envoy egress SNI rule and policy-store model

FORK-ONLY(substrate-rl): executable, total, unbounded Lean 4 model of the
egress `SniRule` matching, normalization, compilation, and specificity-sorting
contract shared by `internal/egresspolicy`, `cmd/atenet/internal/router/egress`,
`cmd/ateapi/internal/apivalidation`, and
`cmd/dataplane/envoy/dynamic-modules/egress-policy`, together with the
per-thread `EgressPolicyStore` reference-counting lifecycle.

All functions are structurally recursive and avoid `Lean.*` imports so the
kernel and compiled oracle agree. `tlsVerdict` models the target SNI contract:
it validates the normalized SNI as an RFC 1123 hostname (ASCII lowercase, one
trailing dot stripped, labels of 1 to 63 bytes, total length at most 253 bytes,
last label not all digits) before calling `evalFirstMatch`. `StoreState` models
the target single-thread store contract with equality-checked insertion and
release on both stream completion and filter drop.

Out of scope: TLS ClientHello parsing, DNS resolution, credential injection,
upstream client certificates, and HTTP request-leg `EvaluateRequest` routing.
-/

namespace SubstrateFormal.Egress

/-! ## Wire constants -/

def metadataNamespace : String := "dev.ate.policy.egress"
def policyJsonKey : String := "policy_json"
def sniRulesKey : String := "rules"
def sniRulePatternKey : String := "pattern"
def sniRuleModeKey : String := "mode"
def hashFilterStateKey : String := "dev.ate.policy.egress.hash"
def hashNotSharedFilterStateKey : String := "dev.ate.policy.egress.hash.not_shared"
def filterChainFilterStateKey : String := "dev.ate.egress.filter_chain"

def sniModeMitm : String := "mitm"
def sniModePassthrough : String := "passthrough"

def transportTls : String := "tls"
def transportRawBuffer : String := "raw_buffer"

def defaultHttpPort : Nat := 80
def defaultHttpsPort : Nat := 443
def maxPort : Nat := 65535
def maxDnsLabelLen : Nat := 63
def maxDnsHostnameLen : Nat := 253

/-! ## ASCII normalization and RFC 1123 hostname validation -/

/-- Folds ASCII uppercase `A`..`Z` to `a`..`z` and leaves all other scalar
    values unchanged, matching `lowerASCII` and Rust `to_ascii_lowercase`. -/
def lowerAsciiChar (c : Char) : Char :=
  if 65 ≤ c.toNat && c.toNat ≤ 90 then
    Char.ofNat (c.toNat + 32)
  else
    c

def lowerAsciiChars (cs : List Char) : List Char :=
  cs.map lowerAsciiChar

/-- Removes at most one trailing `'.'`. -/
def stripOneTrailingDot : List Char → List Char
  | [] => []
  | [c] => if c == '.' then [] else [c]
  | c :: d :: rest => c :: stripOneTrailingDot (d :: rest)

/-- ASCII-lowercases a character list and strips at most one trailing dot. -/
def normalizeSniChars (cs : List Char) : List Char :=
  stripOneTrailingDot (lowerAsciiChars cs)

def normalizeSni (sni : String) : String :=
  String.ofList (normalizeSniChars sni.toList)

def isAsciiLower (c : Char) : Bool :=
  97 ≤ c.toNat && c.toNat ≤ 122

def isAsciiDigit (c : Char) : Bool :=
  48 ≤ c.toNat && c.toNat ≤ 57

def isLowerAlnum (c : Char) : Bool :=
  isAsciiLower c || isAsciiDigit c

def isDnsLabelChar (c : Char) : Bool :=
  isLowerAlnum c || c == '-'

def isDnsHostnameChar (c : Char) : Bool :=
  isDnsLabelChar c || c == '.'

def allDigitsChars (cs : List Char) : Bool :=
  cs.all isAsciiDigit

/-- Splits a character list on every `'.'`, keeping empty segments. -/
def splitDots : List Char → List (List Char)
  | [] => [[]]
  | c :: cs =>
      if c == '.' then
        [] :: splitDots cs
      else
        match splitDots cs with
        | [] => [[c]]
        | hd :: tl => (c :: hd) :: tl

/-- Checks one lowercase RFC 1123 DNS label (1 to 63 bytes). -/
def isDnsLabelChars (lbl : List Char) : Bool :=
  !lbl.isEmpty &&
  decide (lbl.length ≤ maxDnsLabelLen) &&
  lbl.all isDnsLabelChar &&
  (match lbl.head? with | some c => isLowerAlnum c | none => false) &&
  (match lbl.getLast? with | some c => isLowerAlnum c | none => false)

/-- Checks a lowercase RFC 1123 DNS hostname (1 to 253 bytes, each label valid,
    and last label not all ASCII digits). -/
def isValidHostnameChars (cs : List Char) : Bool :=
  let labels := splitDots cs
  !cs.isEmpty &&
  decide (cs.length ≤ maxDnsHostnameLen) &&
  labels.all isDnsLabelChars &&
  (match labels.getLast? with | some last => !allDigitsChars last | none => false)

def isValidHostname (s : String) : Bool :=
  isValidHostnameChars s.toList

/-- Normalizes a raw hostname (ASCII lowercase, one trailing dot stripped) and
    accepts it only when `isValidHostnameChars` holds. -/
def normalizeHostnameChars (raw : List Char) : Option (List Char) :=
  let norm := normalizeSniChars raw
  if isValidHostnameChars norm then some norm else none

def normalizeHostname (raw : String) : Option String :=
  (normalizeHostnameChars raw.toList).map String.ofList

/-! ## Hostname patterns and matching -/

/-- Parsed hostname pattern: exact name, single leftmost-label wildcard `*.d`,
    or `*`. -/
inductive HostnamePattern where
  | exact (name : String)
  | wildcard (suffix : String)
  | any
  deriving DecidableEq, Repr

def HostnamePattern.render : HostnamePattern → String
  | .exact name => name
  | .wildcard suffix => "*." ++ suffix
  | .any => "*"

/-- Parses a hostname pattern: `"*"`, `"*."` followed by a valid lowercase
    hostname, or a valid lowercase hostname. -/
def parseHostnamePattern (raw : String) : Option HostnamePattern :=
  match raw.toList with
  | ['*'] => some .any
  | '*' :: '.' :: sfx =>
      if isValidHostnameChars sfx then some (.wildcard (String.ofList sfx)) else none
  | cs =>
      if isValidHostnameChars cs then some (.exact raw) else none

def stripPfxChars : List Char → List Char → Option (List Char)
  | [], xs => some xs
  | _ :: _, [] => none
  | p :: ps, x :: xs => if p == x then stripPfxChars ps xs else none

def stripSfxChars (xs sfx : List Char) : Option (List Char) :=
  (stripPfxChars sfx.reverse xs.reverse).map List.reverse

/-- Reports whether an already-normalized `hostname` matches `pat`, matching
    `listener_filter::pattern_matches` and `HostnamePattern.Matches`. -/
def patternMatchesChars (pat hostname : List Char) : Bool :=
  match hostname with
  | [] => false
  | _ :: _ =>
      match pat with
      | ['*'] => true
      | '*' :: '.' :: sfx =>
          match stripSfxChars hostname ('.' :: sfx) with
          | some lbl => !lbl.isEmpty && !lbl.contains '.'
          | none => false
      | _ => decide (pat = hostname)

def patternMatches (pat hostname : String) : Bool :=
  patternMatchesChars pat.toList hostname.toList

def HostnamePattern.matches (p : HostnamePattern) (hostname : String) : Bool :=
  patternMatches p.render hostname

/-! ## Specificity ranks and stable sorting -/

/-- Name specificity rank; lower `toNat` is more specific. -/
inductive NameRank where
  | exact
  | wildcard
  | any
  deriving DecidableEq, Repr

def NameRank.toNat : NameRank → Nat
  | .exact => 0
  | .wildcard => 1
  | .any => 2

def NameRank.name : NameRank → String
  | .exact => "exact"
  | .wildcard => "wildcard"
  | .any => "any"

/-- Port specificity rank; a named port beats all ports. -/
inductive PortRank where
  | named
  | all
  deriving DecidableEq, Repr

def PortRank.toNat : PortRank → Nat
  | .named => 0
  | .all => 1

def patternRankChars : List Char → NameRank
  | ['*'] => .any
  | '*' :: '.' :: _ => .wildcard
  | _ => .exact

def patternRank (pat : String) : NameRank :=
  patternRankChars pat.toList

def HostnamePattern.rank : HostnamePattern → NameRank
  | .exact _ => .exact
  | .wildcard _ => .wildcard
  | .any => .any

/-- Combined specificity rank: name first, then port. -/
structure MatchRank where
  name : NameRank
  port : PortRank
  deriving DecidableEq, Repr

def MatchRank.beats (a b : MatchRank) : Bool :=
  if a.name.toNat != b.name.toNat then
    decide (a.name.toNat < b.name.toNat)
  else
    decide (a.port.toNat < b.port.toNat)

/-- Total preorder corresponding to `beats`: `a` is at least as specific as `b`. -/
def MatchRank.le (a b : MatchRank) : Bool :=
  !b.beats a

/-- One serialized SNI rule in `policy_json`. `mode` stays a `String` so
    unknown modes are modeled directly and fail closed. -/
structure SniRule where
  pattern : String
  mode : String
  deriving DecidableEq, Repr

/-- An `SniRule` paired with the `MatchRank` computed during `SNIRules`. -/
structure RankedRule where
  rule : SniRule
  rank : MatchRank
  deriving DecidableEq, Repr

/-- Inserts `x` before the first element `y` with `x.rank.le y.rank`, keeping
    earlier entries ahead of equal-rank later entries. -/
def insertRanked (x : RankedRule) : List RankedRule → List RankedRule
  | [] => [x]
  | y :: ys =>
      if x.rank.le y.rank then
        x :: y :: ys
      else
        y :: insertRanked x ys

/-- Stable sort from most specific to least specific, matching Go's
    `slices.SortStableFunc` in `Policy.SNIRules`. -/
def sortRanked : List RankedRule → List RankedRule
  | [] => []
  | x :: xs => insertRanked x (sortRanked xs)

/-- Stable sort of bare `SniRule` values by `patternRank`. -/
def sortRules (rules : List SniRule) : List SniRule :=
  (sortRanked (rules.map fun r => ⟨r, ⟨patternRank r.pattern, .named⟩⟩)).map RankedRule.rule

/-! ## Policy compilation, admission tie check, and `SNIRules` -/

inductive Protocol where
  | http
  | https
  | tlsPassthrough
  deriving DecidableEq, Repr

def Protocol.name : Protocol → String
  | .http => "http"
  | .https => "https"
  | .tlsPassthrough => "tls_passthrough"

/-- Input port selector on an `EgressRule`. `unset` represents a nil `Ports`
    message; `empty` represents a non-nil `Ports` with neither member set. -/
inductive PortSpec where
  | unset
  | empty
  | all
  | numbers (ports : List Int)
  deriving DecidableEq, Repr

structure PolicyRule where
  proto : Protocol
  hostnames : List String
  ports : PortSpec
  deriving DecidableEq, Repr

structure CompiledRule where
  proto : Protocol
  patterns : List HostnamePattern
  ports : List Nat
  anyPort : Bool
  deriving DecidableEq, Repr

def validPortInt (n : Int) : Option Nat :=
  if 1 ≤ n && n ≤ (maxPort : Int) then some n.toNat else none

def compileRule (r : PolicyRule) : CompiledRule :=
  let pats := r.hostnames.filterMap parseHostnamePattern
  let (ports, anyPort) :=
    match r.ports with
    | .unset =>
        match r.proto with
        | .http => ([defaultHttpPort], false)
        | .https => ([defaultHttpsPort], false)
        | .tlsPassthrough => ([], false)
    | .empty => ([], false)
    | .all => ([], true)
    | .numbers ns => (ns.filterMap validPortInt, false)
  { proto := r.proto, patterns := pats, ports := ports, anyPort := anyPort }

def compilePolicy (rules : List PolicyRule) : List CompiledRule :=
  rules.map compileRule

def CompiledRule.matchesPort (r : CompiledRule) (port : Nat) : Bool :=
  r.anyPort || r.ports.contains port

def CompiledRule.portRank (r : CompiledRule) : PortRank :=
  if r.anyPort then .all else .named

def Protocol.sniMode? : Protocol → Option String
  | .http => none
  | .https => some sniModeMitm
  | .tlsPassthrough => some sniModePassthrough

def ruleRankedEntries (port : Nat) (r : CompiledRule) : List RankedRule :=
  if r.matchesPort port then
    match r.proto.sniMode? with
    | none => []
    | some mode =>
        r.patterns.map fun p =>
          { rule := { pattern := p.render, mode := mode }
          , rank := { name := p.rank, port := r.portRank } }
  else
    []

def rankedEntries (policy : List CompiledRule) (port : Nat) : List RankedRule :=
  policy.flatMap (ruleRankedEntries port)

/-- Returns the sorted `SniRule` list for a dialed `port`, matching
    `Policy.SNIRules`. -/
def sniRules (policy : List CompiledRule) (port : Nat) : List SniRule :=
  (sortRanked (rankedEntries policy port)).map RankedRule.rule

/-- Well-formedness of a `HostnamePattern`: an `.exact` pattern is not `"*"`
    and does not begin with `"*."`, so `patternRank p.render = p.rank`. -/
def HostnamePattern.WellFormed (p : HostnamePattern) : Prop :=
  patternRank p.render = p.rank

/-- Every pattern in a compiled policy satisfies `HostnamePattern.WellFormed`. -/
def PolicyWellFormed (policy : List CompiledRule) : Prop :=
  ∀ r ∈ policy, ∀ p ∈ r.patterns, p.WellFormed

/-- Admission port key matching `portKey` in `apivalidation/egress_policy.go`. -/
inductive PortKey where
  | number (n : Nat)
  | all
  deriving DecidableEq, Repr

def CompiledRule.portKeys (r : CompiledRule) : List PortKey :=
  if r.anyPort then [.all] else r.ports.map .number

/-- Reports whether two distinct rules share a rendered pattern and a port key. -/
def rulesTie (a b : CompiledRule) : Bool :=
  a.patterns.any fun pa =>
    b.patterns.any fun pb =>
      decide (pa.render = pb.render) &&
      a.portKeys.any fun pk => b.portKeys.contains pk

/-- Reports whether no two distinct rules in `policy` tie on pattern and port
    key, matching `ValidateCustom_EgressPolicy_Rules` after defaulting. -/
def noAdmissionTie : List CompiledRule → Bool
  | [] => true
  | r :: rs => rs.all (fun r' => !rulesTie r r') && noAdmissionTie rs

/-! ## Listener filter verdicts -/

inductive Verdict where
  | mitm
  | passthrough
  | cleartext
  | denied
  deriving DecidableEq, Repr

def Verdict.name : Verdict → String
  | .mitm => "mitm"
  | .passthrough => "passthrough"
  | .cleartext => "cleartext"
  | .denied => "denied"

def modeToVerdict (mode : String) : Verdict :=
  if mode = sniModeMitm then .mitm
  else if mode = sniModePassthrough then .passthrough
  else .denied

/-- Returns the verdict from the detected transport protocol alone, or `none`
    for TLS, which requires SNI evaluation. Unknown transports are denied. -/
def transportVerdict : Option String → Option Verdict
  | none => some .cleartext
  | some t =>
      if t = transportTls then none
      else if t = transportRawBuffer then some .cleartext
      else some .denied

def firstMatch (rules : List SniRule) (hostname : String) : Option SniRule :=
  rules.find? (fun r => patternMatches r.pattern hostname)

def firstMatchRanked (entries : List RankedRule) (hostname : String) : Option RankedRule :=
  entries.find? (fun e => patternMatches e.rule.pattern hostname)

/-- Evaluates a normalized hostname against `rules` with first-match-wins.
    An unknown mode on the first matching rule returns `.denied` immediately. -/
def evalFirstMatch (rules : List SniRule) (hostname : String) : Verdict :=
  match firstMatch rules hostname with
  | some r => modeToVerdict r.mode
  | none => .denied

/-- Target TLS verdict: requires a policy and an SNI that normalizes to a valid
    RFC 1123 hostname, then returns `evalFirstMatch`. -/
def tlsVerdict (policy : Option (List SniRule)) (sni : Option String) : Verdict :=
  match policy, sni with
  | some rules, some raw =>
      match normalizeHostname raw with
      | some hostname => evalFirstMatch rules hostname
      | none => .denied
  | _, _ => .denied

/-- Combined listener filter verdict for a connection. -/
def connectionVerdict
    (transport : Option String)
    (policy : Option (List SniRule))
    (sni : Option String) : Verdict :=
  match transportVerdict transport with
  | some v => v
  | none => tlsVerdict policy sni

/-! ## Per-thread `EgressPolicyStore` lifecycle (target contract) -/

/-- One stored policy entry in the worker-local map. -/
structure StoreEntry where
  key : UInt64
  rules : List SniRule
  deriving DecidableEq, Repr

/-- One live stream filter holding a shared reference to a stored policy. -/
structure StreamBinding (Sid : Type) where
  sid : Sid
  key : UInt64
  rules : List SniRule
  deriving DecidableEq, Repr

/-- Worker-local store state paired with active stream bindings and the
    `ate_egress.policy_store_size` gauge. -/
structure StoreState (Sid : Type) where
  entries : List StoreEntry
  streams : List (StreamBinding Sid)
  gauge : Nat
  deriving DecidableEq, Repr

def initStore (Sid : Type) : StoreState Sid :=
  { entries := [], streams := [], gauge := 0 }

def storeLookup : List StoreEntry → UInt64 → Option (List SniRule)
  | [], _ => none
  | e :: es, k => if e.key = k then some e.rules else storeLookup es k

def storeRemove (entries : List StoreEntry) (k : UInt64) : List StoreEntry :=
  entries.filter (fun e => decide (e.key ≠ k))

def streamLookup {Sid : Type} [DecidableEq Sid] :
    List (StreamBinding Sid) → Sid → Option (UInt64 × List SniRule)
  | [], _ => none
  | b :: bs, sid => if b.sid = sid then some (b.key, b.rules) else streamLookup bs sid

def streamRemove {Sid : Type} [DecidableEq Sid]
    (streams : List (StreamBinding Sid)) (sid : Sid) : List (StreamBinding Sid) :=
  streams.filter (fun b => decide (b.sid ≠ sid))

def holderCount {Sid : Type} (streams : List (StreamBinding Sid)) (k : UInt64) : Nat :=
  (streams.filter (fun b => decide (b.key = k))).length

/-- Reference count of the policy under `k`: 1 for the store entry (when
    present) plus 1 for each stream binding holding `k`. -/
def strongCount {Sid : Type} (s : StoreState Sid) (k : UInt64) : Nat :=
  (if (storeLookup s.entries k).isSome then 1 else 0) + holderCount s.streams k

inductive StoreOutcome where
  | inserted
  | shared
  | collision
  | releasedKept
  | releasedRemoved
  | noop
  deriving DecidableEq, Repr

def StoreOutcome.name : StoreOutcome → String
  | .inserted => "inserted"
  | .shared => "shared"
  | .collision => "collision"
  | .releasedKept => "released_kept"
  | .releasedRemoved => "released_removed"
  | .noop => "noop"

inductive StoreAction (Sid : Type) where
  | openStream (sid : Sid) (key : UInt64) (rules : List SniRule)
  | completeStream (sid : Sid)
  | dropStream (sid : Sid)
  deriving DecidableEq, Repr

/-- Releases `sid`'s binding and removes its key when the store holds the only
    remaining reference (`holderCount = 0`, i.e., `strongCount = 1`). -/
def releaseStream {Sid : Type} [DecidableEq Sid]
    (s : StoreState Sid) (sid : Sid) : StoreState Sid × StoreOutcome :=
  match streamLookup s.streams sid with
  | none => (s, .noop)
  | some (k, _) =>
      let streams' := streamRemove s.streams sid
      if (storeLookup s.entries k).isSome && holderCount streams' k == 0 then
        ({ entries := storeRemove s.entries k
         , streams := streams'
         , gauge := s.gauge - 1 }, .releasedRemoved)
      else
        ({ s with streams := streams' }, .releasedKept)

/-- Inserts or shares `(key, rules)` for `sid` with an equality check. A hash
    collision with a different stored policy returns `.collision` and leaves
    the state unchanged. Rebinding a stream that already holds a different key
    releases its prior binding. -/
def openStream {Sid : Type} [DecidableEq Sid]
    (s : StoreState Sid) (sid : Sid) (key : UInt64) (rules : List SniRule) :
    StoreState Sid × StoreOutcome :=
  match storeLookup s.entries key with
  | some existing =>
      if existing = rules then
        match streamLookup s.streams sid with
        | some (oldKey, _) =>
            if oldKey = key then
              ({ s with streams := ⟨sid, key, rules⟩ :: streamRemove s.streams sid }, .shared)
            else
              let s1 := (releaseStream s sid).1
              ({ s1 with streams := ⟨sid, key, rules⟩ :: s1.streams }, .shared)
        | none =>
            ({ s with streams := ⟨sid, key, rules⟩ :: s.streams }, .shared)
      else
        (s, .collision)
  | none =>
      let s1 := (releaseStream s sid).1
      ({ entries := ⟨key, rules⟩ :: s1.entries
       , streams := ⟨sid, key, rules⟩ :: s1.streams
       , gauge := s1.gauge + 1 }, .inserted)

def stepStore {Sid : Type} [DecidableEq Sid]
    (s : StoreState Sid) : StoreAction Sid → StoreState Sid × StoreOutcome
  | .openStream sid key rules => openStream s sid key rules
  | .completeStream sid => releaseStream s sid
  | .dropStream sid => releaseStream s sid

def runStore {Sid : Type} [DecidableEq Sid]
    (s : StoreState Sid) : List (StoreAction Sid) → StoreState Sid × List StoreOutcome
  | [] => (s, [])
  | a :: as =>
      let (s1, out) := stepStore s a
      let (s2, outs) := runStore s1 as
      (s2, out :: outs)

/-- Inductive safety and accounting invariant for `StoreState`. -/
structure StoreInv {Sid : Type} (s : StoreState Sid) : Prop where
  entriesNodup : (s.entries.map StoreEntry.key).Nodup
  streamsNodup : (s.streams.map StreamBinding.sid).Nodup
  streamsBacked : ∀ b ∈ s.streams, storeLookup s.entries b.key = some b.rules
  entriesHeld : ∀ e ∈ s.entries, 1 ≤ holderCount s.streams e.key
  gaugeEq : s.gauge = s.entries.length

end SubstrateFormal.Egress
