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
import SubstrateFormal.ImageCache.ImageCacheProofs

/-!
# Multi-tenant image-cache security contract specification

Target multi-tenant image-cache, credential-scoping, and outbound-redirect
policy contract for image-provider plugins.

Every theorem has a one-line body delegating to `ImageCacheProofs.lean`.
-/

namespace SubstrateFormal.ImageCache.Spec

open SubstrateFormal.ImageCache

/-! ## Cache-key, singleflight-key, and encoding injectivity -/

/-- `imageScopeKey` is injective in `(host, repo, digest)`. -/
theorem imageScopeKey_injective {Id : Type}
    (h1 r1 d1 h2 r2 d2 : Id) :
    imageScopeKey h1 r1 d1 = imageScopeKey h2 r2 d2 ↔
      h1 = h2 ∧ r1 = r2 ∧ d1 = d2 :=
  Proofs.imageScopeKey_injective h1 r1 d1 h2 r2 d2

/-- `scopedChunkKey` is injective in `(scope, algo, chunkId)`. -/
theorem scopedChunkKey_injective {Id : Type}
    (s1 s2 : ScopeKey Id) (a1 a2 : DigestAlgo) (c1 c2 : Id) :
    scopedChunkKey s1 a1 c1 = scopedChunkKey s2 a2 c2 ↔
      s1 = s2 ∧ a1 = a2 ∧ c1 = c2 :=
  Proofs.scopedChunkKey_injective s1 s2 a1 a2 c1 c2

/-- `chunkFlightKey` is injective over all `ChunkReq` fields
    (`scope`, `blobId`, `algo`, `chunkId`, `compOff`, `compSize`,
    `uncompSize`, `flags`). -/
theorem chunkFlightKey_injective {Id : Type} (r1 r2 : ChunkReq Id) :
    chunkFlightKey r1 = chunkFlightKey r2 ↔ r1 = r2 :=
  Proofs.chunkFlightKey_injective r1 r2

/-- `windowKey` is injective in `(scope, blobId, winIdx, winEnd)`. -/
theorem windowKey_injective {Id : Type} (r1 r2 : WindowReq Id) :
    windowKey r1 = windowKey r2 ↔ r1 = r2 :=
  Proofs.windowKey_injective r1 r2

/-- `proxyAuthKey` is injective in `(host, repo, digest, authHash)`. -/
theorem proxyAuthKey_injective {Id : Type}
    (h1 r1 d1 h2 r2 d2 : Id) (a1 a2 : AuthTag Id) :
    proxyAuthKey h1 r1 d1 a1 = proxyAuthKey h2 r2 d2 a2 ↔
      h1 = h2 ∧ r1 = r2 ∧ d1 = d2 ∧ a1 = a2 :=
  Proofs.proxyAuthKey_injective h1 r1 d1 h2 r2 d2 a1 a2

/-- `prepareFlightKey` is injective in `(scope, authHash)`. -/
theorem prepareFlightKey_injective {Id : Type}
    (s1 s2 : ScopeKey Id) (a1 a2 : AuthTag Id) :
    prepareFlightKey s1 a1 = prepareFlightKey s2 a2 ↔
      s1 = s2 ∧ a1 = a2 :=
  Proofs.prepareFlightKey_injective s1 s2 a1 a2

/-- `authTagOf` marks a header anonymous if and only if it is empty. -/
theorem authTagOf_anon_iff (hdr : String) :
    (authTagOf hdr).isAnon = true ↔ hdr.isEmpty = true :=
  Proofs.authTagOf_anon_iff hdr

/-- `authTagOf` is injective, so no non-empty header maps to `.anon`. -/
theorem authTagOf_injective (h1 h2 : String) :
    authTagOf h1 = authTagOf h2 ↔ h1 = h2 :=
  Proofs.authTagOf_injective h1 h2

/-- `encodeSep` is injective when no field contains `sep`. -/
theorem encodeSep_injective (sep : Char)
    (fs1 fs2 : List (List Char))
    (h1 : ∀ f ∈ fs1, sep ∉ f) (h2 : ∀ f ∈ fs2, sep ∉ f)
    (heq : encodeSep sep fs1 = encodeSep sep fs2) :
    fs1 = fs2 :=
  Proofs.encodeSep_injective sep fs1 fs2 h1 h2 heq

/-- `encodeScopePreimage` is injective when `host` and `repo` are NUL-free. -/
theorem encodeScopePreimage_injective
    (h1 r1 d1 h2 r2 d2 : List Char)
    (nh1 : '\x00' ∉ h1) (nr1 : '\x00' ∉ r1)
    (nh2 : '\x00' ∉ h2) (nr2 : '\x00' ∉ r2)
    (heq : encodeScopePreimage h1 r1 d1 = encodeScopePreimage h2 r2 d2) :
    h1 = h2 ∧ r1 = r2 ∧ d1 = d2 :=
  Proofs.encodeScopePreimage_injective h1 r1 d1 h2 r2 d2 nh1 nr1 nh2 nr2 heq

/-- `encodeEscaped` is unconditionally injective over arbitrary field lists. -/
theorem encodeEscaped_injective (fs1 fs2 : List (List Char)) :
    encodeEscaped fs1 = encodeEscaped fs2 ↔ fs1 = fs2 :=
  Proofs.encodeEscaped_injective fs1 fs2

/-! ## State invariant and executable checker -/

/-- The executable `checkStateInv` predicate is equivalent to `StateInv`. -/
theorem checkStateInv_iff {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) :
    checkStateInv params s = true ↔ StateInv params s :=
  Proofs.checkStateInv_iff params s

/-- `initState` satisfies `StateInv`. -/
theorem initState_inv {Id : Type} [DecidableEq Id] (params : CacheParams) :
    StateInv params (initState Id) :=
  Proofs.initState_inv params

/-- Every single transition preserves `StateInv`. -/
theorem step_preserves_inv {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (a : Action Id)
    (hinv : StateInv params s) :
    StateInv params (step params s a).2 :=
  Proofs.step_preserves_inv params s a hinv

/-- Every trace preserves `StateInv`. -/
theorem runTrace_preserves_inv {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (trace : List (Action Id))
    (hinv : StateInv params s) :
    StateInv params (runTrace params s trace) :=
  Proofs.runTrace_preserves_inv params s trace hinv

/-- Every state reachable from `initState` satisfies `StateInv`. -/
theorem reachable_inv {Id : Type} [DecidableEq Id]
    (params : CacheParams) (trace : List (Action Id)) :
    StateInv params (runTrace params (initState Id) trace) :=
  Proofs.reachable_inv params trace

/-! ## Chunk-flight coalescing, slice bounds, and window-cache length -/

/-- Every coalesced chunk-flight hit has positive length equal to
    `req.uncompSize`. -/
theorem chunkFlight_coalesce_preserves_len {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (req : ChunkReq Id) (plain : List Nat)
    (hinv : StateInv params s)
    (hhit : coalesceChunkFlight s req = some plain) :
    0 < req.uncompSize ∧ plain.length = req.uncompSize :=
  Proofs.chunkFlight_coalesce_preserves_len params s req plain hinv hhit

/-- Every chunk returned by `read` (cache hit, flight hit, or miss) has length
    `req.uncompSize`. -/
theorem read_chunk_preserves_len {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (req : ChunkReq Id)
    (upstream : Option (List Nat)) (digestOk : Bool)
    (plain : List Nat) (hit : Bool)
    (hinv : StateInv params s)
    (hout : (step params s (.read req upstream digestOk)).1 = .chunk plain hit) :
    plain.length = req.uncompSize :=
  Proofs.read_chunk_preserves_len params s req upstream digestOk plain hit hinv hout

/-- Slicing an overlapping request span out of a chunk returned by `read`
    stays within `data.length`. -/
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
    off + (hi - lo) ≤ data.length :=
  Proofs.chunk_slice_in_bounds params s req upstream digestOk data hit chunkOff reqStart reqEnd hinv hout hov

/-- Every `windowCache` hit satisfies `data.length = windowWantLen`. -/
theorem windowCache_hit_len {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (req : WindowReq Id) (data : List Nat)
    (hinv : StateInv params s)
    (hhit : alistGet s.windowCache (windowKey req) = some data) :
    0 < params.windowSize
      ∧ req.winIdx * params.windowSize ≤ req.winEnd
      ∧ data.length = windowWantLen params.windowSize req.winIdx req.winEnd :=
  Proofs.windowCache_hit_len params s req data hinv hhit

/-- Every window returned by `readWindow` satisfies `data.length = windowWantLen`. -/
theorem readWindow_preserves_len {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (req : WindowReq Id)
    (upstream : Option (List Nat)) (data : List Nat) (hit : Bool)
    (hinv : StateInv params s)
    (hout : (step params s (.readWindow req upstream)).1 = .window data hit) :
    0 < params.windowSize
      ∧ req.winIdx * params.windowSize ≤ req.winEnd
      ∧ data.length = windowWantLen params.windowSize req.winIdx req.winEnd :=
  Proofs.readWindow_preserves_len params s req upstream data hit hinv hout

/-- Reading a window with `r1.winEnd ≠ r2.winEnd` leaves `r2`'s cache slot
    unchanged. -/
theorem readWindow_distinct_end_isolated {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (r1 r2 : WindowReq Id)
    (upstream : Option (List Nat)) (hne : r1.winEnd ≠ r2.winEnd) :
    alistGet (step params s (.readWindow r1 upstream)).2.windowCache (windowKey r2) =
      alistGet s.windowCache (windowKey r2) :=
  Proofs.readWindow_distinct_end_isolated params s r1 r2 upstream hne

/-! ## Credential scoping, release, refreshAuth, and reconcile -/

/-- `release lid` immediately removes `lid` and its credential from every
    scope. -/
theorem release_removes_lease_auth {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (lid : Id) :
    let s' := (step params s (.release lid)).2
    alistGet s'.leases lid = none
      ∧ alistGet s'.leaseAuth lid = none
      ∧ (∀ scope, authForLease s' lid scope = none)
      ∧ (∀ scope c, (lid, c) ∉ authForScope s' scope) :=
  Proofs.release_removes_lease_auth params s lid

/-- After `release lid`, no subsequent trace that avoids reacquiring `lid`
    (including arbitrary interleaved `refreshAuth lid` calls) ever returns a
    credential for `lid` from `authForLease` or `authForScope`. -/
theorem released_auth_stays_absent {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (lid : Id) (tail : List (Action Id))
    (htail : ∀ a ∈ tail, a.doesNotReacquire lid = true) :
    let s'' := runTrace params (step params s (.release lid)).2 tail
    alistGet s''.leases lid = none
      ∧ (∀ scope, authForLease s'' lid scope = none)
      ∧ (∀ scope c, (lid, c) ∉ authForScope s'' scope)
      ∧ (∀ scope c, (∀ l', l' ≠ lid → (l', c) ∉ authForScope s'' scope) →
          c ∉ authCredsForScope s'' scope) :=
  Proofs.released_auth_stays_absent params s lid tail htail

/-- `reconcile` drops `lid`'s credential from `scope` whenever `active` omits
    `lid` or assigns `lid` to a different scope. -/
theorem reconcile_drops_unmatched_auth {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (active : List (Id × ScopeKey Id))
    (lid : Id) (scope : ScopeKey Id)
    (hne : alistGet active lid ≠ some scope) :
    ∀ c, (lid, c) ∉ authForScope (step params s (.reconcile active)).2 scope :=
  Proofs.reconcile_drops_unmatched_auth params s active lid scope hne

/-- `reconcile` deduplicates `active` by lease ID so each lease is counted at
    most once. -/
theorem reconcile_dedups_leases {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (active : List (Id × ScopeKey Id)) :
    hasNoDupKeys (step params s (.reconcile active)).2.leases = true :=
  Proofs.reconcile_dedups_leases params s active

/-- Refreshing `lid2` (even with an invalid or empty credential) preserves
    `lid1`'s per-lease credential on `scope` and keeps a valid credential
    available through `authForScopeFirstValid`. -/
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
          ∧ isValid c = true :=
  Proofs.refreshAuth_preserves_other_lease params s lid1 lid2 scope c1 newCred serverAddr isValid hne hheld hvalid

/-! ## Authorization checks on `prepare` and `proxyGet` -/

/-- Exact characterization of `proxyAuthFresh`. -/
theorem proxyAuthFresh_iff {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (ak : ProxyAuthKey Id) :
    proxyAuthFresh params s ak = true ↔
      ∃ verifiedAt, alistGet s.proxyAuthCache ak = some verifiedAt
        ∧ s.now < verifiedAt + params.authTTL :=
  Proofs.proxyAuthFresh_iff params s ak

/-- An unauthorized `prepare` always returns `.denied` without mutating state,
    including on cached images and idempotent retries of a held lease. -/
theorem prepare_unauthorized_denied {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id)
    (lid : Id) (scope : ScopeKey Id) (auth : AuthTag Id)
    (cred serverAddr : Option Id) (metaVal : Id) :
    step params s (.prepare lid scope auth cred serverAddr false metaVal) = (.denied, s) :=
  Proofs.prepare_unauthorized_denied params s lid scope auth cred serverAddr metaVal

/-- A `prepare` carrying a credential whose `serverAddress` differs from
    `scope.host` returns `.denied` without mutating state. -/
theorem prepare_serverAddr_mismatch_denied {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id)
    (lid : Id) (scope : ScopeKey Id) (auth : AuthTag Id)
    (c sa : Id) (authorized : Bool) (metaVal : Id)
    (hne : sa ≠ scope.host) :
    step params s (.prepare lid scope auth (some c) (some sa) authorized metaVal) = (.denied, s) :=
  Proofs.prepare_serverAddr_mismatch_denied params s lid scope auth c sa authorized metaVal hne

/-- An unauthorized `proxyGet` with no fresh auth-cache entry (including at or
    past TTL expiry) returns `.denied` and clears any stale auth entry, whether
    or not the range is cached. -/
theorem proxyGet_unauthorized_no_206_when_not_fresh {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id)
    (scope : ScopeKey Id) (startByte endByte : Nat) (auth : AuthTag Id)
    (startedAt : Nat) (upstreamData : Option (List Nat))
    (hrange : startByte ≤ endByte)
    (hstale : proxyAuthFresh params s (proxyAuthKeyOfScope scope auth) = false) :
    let res := step params s (.proxyGet scope startByte endByte auth startedAt false upstreamData)
    res.1 = .denied
      ∧ alistGet res.2.proxyAuthCache (proxyAuthKeyOfScope scope auth) = none :=
  Proofs.proxyGet_unauthorized_no_206_when_not_fresh params s scope startByte endByte auth startedAt upstreamData hrange hstale

/-- Once at least `params.authTTL` elapses, an unauthorized `proxyGet` is
    denied even if the caller previously held a cached authorization entry. -/
theorem proxyGet_unauthorized_after_ttl_denied {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id)
    (scope : ScopeKey Id) (startByte endByte : Nat) (auth : AuthTag Id)
    (dt startedAt : Nat) (upstreamData : Option (List Nat))
    (hinv : StateInv params s)
    (hdt : params.authTTL ≤ dt)
    (hrange : startByte ≤ endByte) :
    let s' := (step params s (.tick dt)).2
    (step params s' (.proxyGet scope startByte endByte auth startedAt false upstreamData)).1 = .denied :=
  Proofs.proxyGet_unauthorized_after_ttl_denied params s scope startByte endByte auth dt startedAt upstreamData hinv hdt hrange

/-- Across any trace from `initState` that never authorizes `(scope, auth)` at
    upstream, an unauthorized `proxyGet` for `(scope, auth)` returns `.denied`,
    even if other callers populated the proxy cache. -/
theorem proxyGet_never_authorized_trace_denied {Id : Type} [DecidableEq Id]
    (params : CacheParams) (trace : List (Action Id))
    (scope : ScopeKey Id) (startByte endByte : Nat) (auth : AuthTag Id)
    (startedAt : Nat) (upstreamData : Option (List Nat))
    (hrange : startByte ≤ endByte)
    (hnever : ∀ a ∈ trace, a.doesNotAuthorizeProxy (proxyAuthKeyOfScope scope auth) = true) :
    let s := runTrace params (initState Id) trace
    (step params s (.proxyGet scope startByte endByte auth startedAt false upstreamData)).1 = .denied :=
  Proofs.proxyGet_never_authorized_trace_denied params trace scope startByte endByte auth startedAt upstreamData hrange hnever

/-- An unauthorized `proxyGet` on a range-cache miss returns `.denied` and
    evicts any cached authorization entry for `(scope, auth)`. -/
theorem proxyGet_miss_deny_revokes_auth {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id)
    (scope : ScopeKey Id) (startByte endByte : Nat) (auth : AuthTag Id)
    (startedAt : Nat) (upstreamData : Option (List Nat))
    (hrange : startByte ≤ endByte)
    (hmiss : alistGet s.proxyCache ⟨scope, startByte, endByte⟩ = none) :
    let res := step params s (.proxyGet scope startByte endByte auth startedAt false upstreamData)
    res.1 = .denied
      ∧ alistGet res.2.proxyAuthCache (proxyAuthKeyOfScope scope auth) = none :=
  Proofs.proxyGet_miss_deny_revokes_auth params s scope startByte endByte auth startedAt upstreamData hrange hmiss

/-- When an authorized `proxyGet` returns `.ok206` on a stale authorization
    entry or a range-cache miss, it records a timestamp bounded by
    `min startedAt s.now`. -/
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
      ∧ vAt ≤ min startedAt s.now :=
  Proofs.proxyGet_auth_timestamp_bound params s scope startByte endByte auth startedAt upstreamData data hit hrefresh hok

/-! ## Multi-tenant non-interference (unbounded caches, no shared-capacity eviction) -/

/-- Local respect: any single action outside `sB` preserves `ScopeEq sB`. -/
theorem noninterference_step {Id : Type} [DecidableEq Id]
    (params : CacheParams) (sB : ScopeKey Id) (s : State Id) (a : Action Id)
    (hinv : StateInv params s)
    (haway : ActionAwayFrom sB s a) :
    ScopeEq sB s (step params s a).2 :=
  Proofs.noninterference_step params sB s a hinv haway

/-- Any trace of actions outside `sB` preserves `ScopeEq sB`. -/
theorem noninterference_trace {Id : Type} [DecidableEq Id]
    (params : CacheParams) (sB : ScopeKey Id) (s : State Id)
    (trace : List (Action Id))
    (hinv : StateInv params s)
    (htrace : TraceAwayFrom params sB s trace) :
    ScopeEq sB s (runTrace params s trace) :=
  Proofs.noninterference_trace params sB s trace hinv htrace

/-- Output consistency for reads: `ScopeEq sB` implies identical `read` outcome
    and `chunkCacheHit` bit for every request in `sB`. -/
theorem scopeEq_read_and_hit {Id : Type} [DecidableEq Id]
    (params : CacheParams) (sB : ScopeKey Id) (s1 s2 : State Id)
    (req : ChunkReq Id) (upstream : Option (List Nat)) (digestOk : Bool)
    (heq : ScopeEq sB s1 s2) (hsc : req.scope = sB) :
    (step params s1 (.read req upstream digestOk)).1 =
      (step params s2 (.read req upstream digestOk)).1
      ∧ chunkCacheHit s1 req = chunkCacheHit s2 req :=
  Proofs.scopeEq_read_and_hit params sB s1 s2 req upstream digestOk heq hsc

/-- Per-`ScopeKey` isolation: a `TraceAwayFrom` of operations in scopes
    `sA ≠ sB` (`prepare`, `read`, `readWindow`, `refreshAuth`, `release`,
    `reconcile`, and `proxyGet`; excluding `tick`, leaving `sB`'s lease IDs
    untouched, and preserving `sB`'s exact lease-ID set on `reconcile`) does
    not change a reader's `read` outcome, `chunkCacheHit` bit, or
    `authForScope` in `sB`, even for identical `chunkId` and after `release`. -/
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
      ∧ authForScope s' sB = authForScope s sB :=
  Proofs.noninterference_read_after_trace params sB s trace req upstream digestOk hinv htrace hsc

/-- Step consistency: an action satisfying `ActionInScope sB` (which requires
    `leaseId` disjointness from leases held in other scopes) produces the same
    outcome and preserves per-`ScopeKey` `ScopeEq sB` across two
    `sB`-equivalent states. -/
theorem scopeEq_step_consistent {Id : Type} [DecidableEq Id]
    (params : CacheParams) (sB : ScopeKey Id) (s1 s2 : State Id) (a : Action Id)
    (hinv1 : StateInv params s1) (hinv2 : StateInv params s2)
    (heq : ScopeEq sB s1 s2)
    (hin : ActionInScope sB s1 s2 a) :
    (step params s1 a).1 = (step params s2 a).1
      ∧ ScopeEq sB (step params s1 a).2 (step params s2 a).2 :=
  Proofs.scopeEq_step_consistent params sB s1 s2 a hinv1 hinv2 heq hin

/-! ## Outbound redirect and header-forwarding policy -/

/-- Exact characterization of when `evalRedirect` returns `.allow`. -/
theorem evalRedirect_allow_iff {Id : Type} [DecidableEq Id]
    (pol : RedirectPolicy Id) (src dst : Origin Id) (dstIP : IPClass)
    (hopCount : Nat) :
    evalRedirect pol src dst dstIP hopCount = .allow ↔
      hopCount < pol.maxHops
        ∧ ¬ (src.scheme = .https ∧ dst.scheme = .http)
        ∧ (dst.scheme = .https ∨ pol.allowHTTP = true)
        ∧ 1 ≤ dst.port ∧ dst.port ≤ 65535
        ∧ dstIP = .publicIP
        ∧ dst.host ∈ pol.allowedHosts :=
  Proofs.evalRedirect_allow_iff pol src dst dstIP hopCount

/-- `evalRedirect` rejects downgrades, plaintext HTTP when `allowHTTP = false`,
    loopback/link-local/private/unspecified/multicast IPs, and hosts outside
    `pol.allowedHosts`. -/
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
    evalRedirect pol src dst dstIP hopCount ≠ .allow :=
  Proofs.evalRedirect_rejects_disallowed pol src dst dstIP hopCount hbad

/-- `classifyIPv4` marks reserved, loopback, link-local, RFC 1918, CGNAT,
    multicast, and out-of-range IPv4 addresses as non-public. -/
theorem classifyIPv4_reserved_not_public (a b c d : Nat)
    (hres :
      a = 0 ∨ a = 127 ∨ (a = 169 ∧ b = 254) ∨ a = 10
        ∨ (a = 172 ∧ 16 ≤ b ∧ b ≤ 31) ∨ (a = 192 ∧ b = 168)
        ∨ (a = 100 ∧ 64 ≤ b ∧ b ≤ 127) ∨ 224 ≤ a
        ∨ 255 < b ∨ 255 < c ∨ 255 < d) :
    (classifyIPv4 a b c d).isPublic = false :=
  Proofs.classifyIPv4_reserved_not_public a b c d hres

/-- Exact characterization of `canForwardSensitive`. -/
theorem canForwardSensitive_iff {Id : Type} [DecidableEq Id]
    (src dst : Origin Id) (serverAddr : Option Id) :
    canForwardSensitive src dst serverAddr = true ↔
      src.scheme = .https
        ∧ dst.scheme = .https
        ∧ src.host = dst.host
        ∧ src.port = dst.port
        ∧ (∀ sa, serverAddr = some sa → sa = dst.host) :=
  Proofs.canForwardSensitive_iff src dst serverAddr

/-- `forwardHeaders` never forwards sensitive headers (including
    `.authorization` and `.proxyAuth`) on HTTPS-to-HTTP downgrade, plaintext
    HTTP, cross-host, cross-port, or `serverAddress` mismatch. -/
theorem forwardHeaders_strips_sensitive {Id : Type} [DecidableEq Id]
    (src dst : Origin Id) (serverAddr : Option Id)
    (hdrs : List (Header Id))
    (hbad :
      (src.scheme = .https ∧ dst.scheme = .http)
        ∨ dst.scheme = .http
        ∨ src.host ≠ dst.host
        ∨ src.port ≠ dst.port
        ∨ (∃ sa, serverAddr = some sa ∧ sa ≠ dst.host)) :
    ∀ h ∈ forwardHeaders src dst serverAddr hdrs, h.kind.isSensitive = false :=
  Proofs.forwardHeaders_strips_sensitive src dst serverAddr hdrs hbad

/-- `forwardHeaders` never forwards sensitive headers on a subdomain redirect
    `dst.host = lbl ++ '.' :: src.host`. -/
theorem forwardHeaders_strips_on_subdomain
    (src dst : Origin (List Char)) (lbl : List Char)
    (serverAddr : Option (List Char)) (hdrs : List (Header (List Char)))
    (hsub : dst.host = lbl ++ '.' :: src.host) :
    ∀ h ∈ forwardHeaders src dst serverAddr hdrs, h.kind.isSensitive = false :=
  Proofs.forwardHeaders_strips_on_subdomain src dst lbl serverAddr hdrs hsub

/-- `forwardHeaders` preserves every non-sensitive header. -/
theorem forwardHeaders_preserves_nonsensitive {Id : Type} [DecidableEq Id]
    (src dst : Origin Id) (serverAddr : Option Id)
    (hdrs : List (Header Id)) (h : Header Id)
    (hns : h.kind.isSensitive = false) :
    h ∈ forwardHeaders src dst serverAddr hdrs ↔ h ∈ hdrs :=
  Proofs.forwardHeaders_preserves_nonsensitive src dst serverAddr hdrs h hns

/-- `forwardHeaders` keeps all headers when `canForwardSensitive` holds. -/
theorem forwardHeaders_keeps_all_same_origin_https {Id : Type} [DecidableEq Id]
    (src dst : Origin Id) (serverAddr : Option Id)
    (hdrs : List (Header Id))
    (hok : canForwardSensitive src dst serverAddr = true) :
    forwardHeaders src dst serverAddr hdrs = hdrs :=
  Proofs.forwardHeaders_keeps_all_same_origin_https src dst serverAddr hdrs hok

/-! ## OCI reference, host/port, `isGoogleRegistry`, and byte-range grammars -/

/-- Exact characterization of `isValidOCIRepoPathChars`. -/
theorem isValidOCIRepoPathChars_iff (cs : List Char) :
    isValidOCIRepoPathChars cs = true ↔
      1 ≤ cs.length ∧ cs.length ≤ 255
        ∧ ∀ seg ∈ splitChar '/' cs, isValidOCIRepoSeg seg = true :=
  Proofs.isValidOCIRepoPathChars_iff cs

/-- Valid OCI repository paths obey the `isOCIRepoChar` allowlist (`a-z`, `0-9`,
    `.`, `_`, `-`, `/`) and contain no `%`, NUL, `|`, control characters,
    whitespace, empty or dot segments, or adjacent `..`. -/
theorem isValidOCIRepoPath_properties (cs : List Char)
    (h : isValidOCIRepoPathChars cs = true) :
    1 ≤ cs.length ∧ cs.length ≤ 255
      ∧ (∀ c ∈ cs, isOCIRepoChar c = true)
      ∧ '%' ∉ cs ∧ '\x00' ∉ cs ∧ '|' ∉ cs
      ∧ (∀ c ∈ cs, isControlChar c = false ∧ isSpaceChar c = false)
      ∧ (∀ seg ∈ splitChar '/' cs, seg ≠ [] ∧ seg ≠ ['.'] ∧ seg ≠ ['.', '.'])
      ∧ hasDotDot cs = false :=
  Proofs.isValidOCIRepoPath_properties cs h

/-- Exact characterization of `isValidOCITagChars`. -/
theorem isValidOCITagChars_iff (cs : List Char) :
    isValidOCITagChars cs = true ↔
      ∃ c rest, cs = c :: rest ∧ rest.length ≤ 127
        ∧ isOCITagStart c = true ∧ ∀ x ∈ rest, isOCITagRest x = true :=
  Proofs.isValidOCITagChars_iff cs

/-- Valid OCI tags have length `1..128`, are neither `.` nor `..`, obey the
    `[A-Za-z0-9._-]` allowlist, and contain no `%`, `/`, NUL, `|`, control
    characters, or whitespace. -/
theorem isValidOCITag_properties (cs : List Char)
    (h : isValidOCITagChars cs = true) :
    1 ≤ cs.length ∧ cs.length ≤ 128
      ∧ cs ≠ ['.'] ∧ cs ≠ ['.', '.']
      ∧ (∀ c ∈ cs, isOCITagRest c = true)
      ∧ '%' ∉ cs ∧ '/' ∉ cs ∧ '\x00' ∉ cs ∧ '|' ∉ cs
      ∧ (∀ c ∈ cs, isControlChar c = false ∧ isSpaceChar c = false) :=
  Proofs.isValidOCITag_properties cs h

/-- `parsePortChars` returns only ASCII-digit ports in `1..65535`. -/
theorem parsePortChars_bounds (cs : List Char) (n : Nat)
    (h : parsePortChars cs = some n) :
    1 ≤ n ∧ n ≤ 65535 ∧ 1 ≤ cs.length ∧ cs.length ≤ 5
      ∧ ∀ c ∈ cs, isAsciiDigit c = true :=
  Proofs.parsePortChars_bounds cs n h

/-- `parseStrictHostPortChars` returns a valid DNS host with non-empty labels,
    an optional port in `1..65535`, and rejects whitespace, control characters,
    NUL, `|`, and `%`. -/
theorem parseStrictHostPort_properties (cs h : List Char) (port : Option Nat)
    (hp : parseStrictHostPortChars cs = some (h, port)) :
    isValidDNSHostChars h = true
      ∧ (∀ lbl ∈ splitChar '.' h, lbl ≠ [] ∧ isValidDNSLabel lbl = true)
      ∧ (∀ n, port = some n → 1 ≤ n ∧ n ≤ 65535)
      ∧ (∀ c ∈ cs, isSpaceChar c = false ∧ isControlChar c = false
          ∧ c ≠ '\x00' ∧ c ≠ '|' ∧ c ≠ '%') :=
  Proofs.parseStrictHostPort_properties cs h port hp

/-- `encodeScopePreimage` is injective on valid strict host/port and OCI repo
    path inputs. -/
theorem encodeScopePreimage_injective_of_valid
    (h1 r1 d1 h2 r2 d2 : List Char)
    (vh1 : (parseStrictHostPortChars h1).isSome = true)
    (vr1 : isValidOCIRepoPathChars r1 = true)
    (vh2 : (parseStrictHostPortChars h2).isSome = true)
    (vr2 : isValidOCIRepoPathChars r2 = true)
    (heq : encodeScopePreimage h1 r1 d1 = encodeScopePreimage h2 r2 d2) :
    h1 = h2 ∧ r1 = r2 ∧ d1 = d2 :=
  Proofs.encodeScopePreimage_injective_of_valid h1 r1 d1 h2 r2 d2 vh1 vr1 vh2 vr2 heq

/-- Exact characterization of `isGoogleRegistryChars`. -/
theorem isGoogleRegistryChars_iff (cs : List Char) :
    isGoogleRegistryChars cs = true ↔
      ∃ h port, parseStrictHostPortChars cs = some (h, port)
        ∧ isGoogleRegistryLabels (splitChar '.' h) = true :=
  Proofs.isGoogleRegistryChars_iff cs

/-- `isGoogleRegistryChars` accepts only strict DNS hosts with non-empty
    labels, optional port in `1..65535`, no bare `pkg.dev`, and no whitespace,
    control characters, NUL, `|`, or `%`. -/
theorem isGoogleRegistry_properties (cs : List Char)
    (h : isGoogleRegistryChars cs = true) :
    (∃ host port, parseStrictHostPortChars cs = some (host, port)
      ∧ (∀ lbl ∈ splitChar '.' host, lbl ≠ [] ∧ isValidDNSLabel lbl = true)
      ∧ (∀ n, port = some n → 1 ≤ n ∧ n ≤ 65535)
      ∧ host ≠ ['p', 'k', 'g', '.', 'd', 'e', 'v'])
      ∧ (∀ c ∈ cs, isSpaceChar c = false ∧ isControlChar c = false
          ∧ c ≠ '\x00' ∧ c ≠ '|' ∧ c ≠ '%') :=
  Proofs.isGoogleRegistry_properties cs h

/-- `isGoogleRegistryChars` rejects any trailing empty port colon. -/
theorem isGoogleRegistry_rejects_empty_port (h : List Char) :
    isGoogleRegistryChars (h ++ [':']) = false :=
  Proofs.isGoogleRegistry_rejects_empty_port h

/-- `isGoogleRegistryChars` rejects leading and trailing whitespace. -/
theorem isGoogleRegistry_rejects_outer_space (c : Char) (cs : List Char)
    (hws : isSpaceChar c = true) :
    isGoogleRegistryChars (c :: cs) = false
      ∧ isGoogleRegistryChars (cs ++ [c]) = false :=
  Proofs.isGoogleRegistry_rejects_outer_space c cs hws

/-- `parseImageRefChars` returns a valid DNS host, optional port in `1..65535`,
    valid OCI repo path, and either a 64-hex digest or a valid OCI tag. -/
theorem parseImageRef_properties (cs : List Char) (r : ParsedImageRef)
    (h : parseImageRefChars cs = some r) :
    isValidDNSHostChars r.host = true
      ∧ (∀ n, r.port = some n → 1 ≤ n ∧ n ≤ 65535)
      ∧ isValidOCIRepoPathChars r.repo = true
      ∧ (match r.digestHex with
         | some hex =>
             isHex64Chars hex = true
               ∧ r.reference = ['s', 'h', 'a', '2', '5', '6', ':'] ++ hex
         | none => isValidOCITagChars r.reference = true) :=
  Proofs.parseImageRef_properties cs r h

/-- `parseByteRangeChars` returns a closed `uint64` range of length at most
    `maxLen`. -/
theorem parseByteRange_bounds (cs : List Char) (maxLen s e : Nat)
    (h : parseByteRangeChars cs maxLen = some (s, e)) :
    s ≤ e ∧ e ≤ maxUint64 ∧ 0 < maxLen ∧ e - s + 1 ≤ maxLen :=
  Proofs.parseByteRange_bounds cs maxLen s e h

/-- Exact characterization of `serverAddrMatchesStr` (fail-closed on invalid
    authority strings). -/
theorem serverAddrMatchesStr_iff (rawServerAddr targetHost : String) :
    serverAddrMatchesStr rawServerAddr targetHost = true ↔
      ∃ tgt, normalizeHostPort targetHost = some tgt
        ∧ (rawServerAddr.isEmpty = true ∨ normalizeHostPort rawServerAddr = some tgt) :=
  Proofs.serverAddrMatchesStr_iff rawServerAddr targetHost

/-! ## Non-vacuity witnesses -/

/-- Witness: two scopes sharing a digest and `chunkId` stay isolated while the
    first lease is active and after it is released. -/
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
      ∧ checkStateInv params s2 = true :=
  Proofs.witness_cross_scope_same_chunk_isolation

/-- Witness: chunk-flight and window-cache lookups match exact request keys
    and lengths, and reject distinct keys or short payloads. -/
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
      ∧ checkStateInv params s = true :=
  Proofs.witness_chunk_flight_and_window_hit

/-- Witness: refreshing one lease to an invalid credential preserves fallback
    to a second valid lease, and refreshing a released lease returns
    `.notFound` without re-inserting credentials. -/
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
      ∧ checkStateInv params r3.2 = true :=
  Proofs.witness_release_refresh_and_fallback

/-- Witness: proxy authorization cache serves a hit at `t = 59`, rejects a
    different caller at `t = 0`, rejects at the exact TTL boundary `t = 60`,
    and `prepare` rejects an unauthorized retry on a held lease. -/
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
      ∧ checkStateInv params r60.2 = true :=
  Proofs.witness_proxy_auth_ttl_boundary

/-- Witness: `evalRedirect` and `forwardHeaders` allow and retain headers on
    same-origin HTTPS, strip sensitive headers on cross-host, cross-port,
    subdomain, and `serverAddress` mismatch, and reject disallowed targets. -/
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
      ∧ evalRedirect pol src src .publicIP 3 = .rejectTooManyHops :=
  Proofs.witness_redirect_and_headers

/-- Witness: positive and negative cases for OCI repo path, OCI tag, Google
    registry, and byte-range predicates. -/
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
      ∧ parseByteRangeChars ['b', 'y', 't', 'e', 's', '=', '0', '-', '9'] 9 = none :=
  Proofs.witness_oci_and_google_registry

end SubstrateFormal.ImageCache.Spec
