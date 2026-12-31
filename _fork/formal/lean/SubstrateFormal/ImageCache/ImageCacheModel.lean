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
# Multi-tenant image-cache security contract model

Target multi-tenant image-cache, credential-scoping, and outbound-redirect
policy contract for image-provider plugins.

This module is executable, total, and free of external dependencies. It covers:

1. Scoped cache keys, singleflight keys, and delimiter-safe key encodings.
2. An unbounded state machine over `prepare`, `read`, `readWindow`,
   `refreshAuth`, `release`, `reconcile`, `proxyGet`, and `tick`, parameterized
   over an arbitrary identifier type `Id` with `DecidableEq`.
3. Pure outbound redirect, header-forwarding, and `serverAddress` matching
   policies.
4. Pure OCI repository path, OCI tag, SHA-256 digest, DNS host/port, Google
   registry, image reference, and closed HTTP byte-range parsers.

Scope and modeling assumptions:
- Caches are unbounded association lists; shared-capacity LRU eviction across
  scopes (and any resulting timing or eviction-based hit-bit channel) is out of
  scope unless cache capacity is partitioned per scope.
- Non-interference (`ScopeEq`) is per-`ScopeKey`, not per-`AuthTag`: callers
  sharing `(host, repo, digest)` share `prepared`, `chunkCache`, and
  `proxyCache`, and `authForScopeFirstValid` (a query helper not called by
  `step`, since `read` and `readWindow` take `upstream` directly) may return a
  sibling lease's valid credential on the same scope.
- Lease IDs share one global namespace. `ActionInScope` assumes `sB`'s lease IDs
  are disjoint from leases held in other scopes; otherwise reusing a lease ID
  across scopes yields `.conflict` or differing `refreshAuth` outcomes.
- `ActionAwayFrom` excludes `tick` and requires `reconcile` to preserve `sB`'s
  exact lease-ID set.
- `retainScopes` clears scope-local image, flight, chunk, and window caches,
  and leaves `proxyCache` and `proxyAuthCache` intact.
- `prepareFlights` is write-only in `step` (never read back); `chunkFlights`
  stores completed chunks and is kept until the scope's last lease is released.
- Abstract `AuthTag` and `ScopeKey` values assume collision-free hashing when
  mapped to fixed-width digests in an implementation.
- `parseStrictHostPortChars` models ASCII DNS/IPv4-shaped registry authorities
  without validating numeric IPv4 octet bounds; bracketed IPv6 literals are
  outside this grammar.
- `classifyIPv4` checks only the listed IPv4 reserved ranges; IPv6 and other
  RFC 6890 special-purpose blocks are outside its classification.
- Payload bytes are modeled as `List Nat` for fast kernel checking.
-/

namespace SubstrateFormal.ImageCache

/-! ## Association-list helpers -/

/-- Look up the first entry matching `k`. -/
def alistGet {K V : Type} [DecidableEq K] (xs : List (K × V)) (k : K) : Option V :=
  match xs with
  | [] => none
  | (k', v) :: rest => if k' = k then some v else alistGet rest k

/-- Remove all entries matching `k`. -/
def alistDel {K V : Type} [DecidableEq K] (xs : List (K × V)) (k : K) : List (K × V) :=
  xs.filter (fun p => decide (p.1 ≠ k))

/-- Insert or replace `k` at the front, removing any prior entry for `k`. -/
def alistPut {K V : Type} [DecidableEq K] (xs : List (K × V)) (k : K) (v : V) : List (K × V) :=
  (k, v) :: alistDel xs k

/-- Keep entries whose key satisfies `pred`. -/
def alistFilterKey {K V : Type} (xs : List (K × V)) (pred : K → Bool) : List (K × V) :=
  xs.filter (fun p => pred p.1)

/-- Check whether every key in `xs` appears at most once. -/
def hasNoDupKeys {K V : Type} [DecidableEq K] : List (K × V) → Bool
  | [] => true
  | (k, _) :: rest => (alistGet rest k).isNone && hasNoDupKeys rest

/-- Deduplicate an association list by key, keeping the first occurrence. -/
def dedupByKey {K V : Type} [DecidableEq K] : List (K × V) → List (K × V)
  | [] => []
  | (k, v) :: rest => (k, v) :: alistDel (dedupByKey rest) k

/-! ## Cache keys, singleflight keys, and encodings -/

/-- Supported chunk digest algorithms. -/
inductive DigestAlgo where
  | blake3
  | sha256
  deriving DecidableEq, Repr

/-- Caller authorization identity: anonymous or a non-empty credential hash. -/
inductive AuthTag (Id : Type) where
  | anon
  | token (authHash : Id)
  deriving DecidableEq, Repr

/-- Map a raw authorization header to its abstract `AuthTag`. -/
def authTagOf (hdr : String) : AuthTag String :=
  if hdr.isEmpty then .anon else .token hdr

/-- Report whether an `AuthTag` represents an anonymous caller. -/
def AuthTag.isAnon {Id : Type} : AuthTag Id → Bool
  | .anon => true
  | .token _ => false

/-- Image scope key binding cached state to `(host, repo, digest)`. -/
structure ScopeKey (Id : Type) where
  host : Id
  repo : Id
  digest : Id
  deriving DecidableEq, Repr

/-- Construct an image scope key. -/
def imageScopeKey {Id : Type} (host repo digest : Id) : ScopeKey Id :=
  { host := host, repo := repo, digest := digest }

/-- Scoped L1 decompressed chunk cache key `(scope, algo, chunkId)`. -/
structure ChunkKey (Id : Type) where
  scope : ScopeKey Id
  algo : DigestAlgo
  chunkId : Id
  deriving DecidableEq, Repr

/-- Construct a scoped L1 chunk cache key. -/
def scopedChunkKey {Id : Type} (scope : ScopeKey Id) (algo : DigestAlgo) (chunkId : Id) : ChunkKey Id :=
  { scope := scope, algo := algo, chunkId := chunkId }

/-- Request parameters for reading one chunk. -/
structure ChunkReq (Id : Type) where
  scope : ScopeKey Id
  blobId : Id
  algo : DigestAlgo
  chunkId : Id
  compOff : Nat
  compSize : Nat
  uncompSize : Nat
  flags : Nat
  deriving DecidableEq, Repr

/-- Chunk singleflight key carrying every field that determines decoded output. -/
structure ChunkFlightKey (Id : Type) where
  scope : ScopeKey Id
  blobId : Id
  algo : DigestAlgo
  chunkId : Id
  compOff : Nat
  compSize : Nat
  uncompSize : Nat
  flags : Nat
  deriving DecidableEq, Repr

/-- Construct the chunk singleflight key for a chunk request. -/
def chunkFlightKey {Id : Type} (req : ChunkReq Id) : ChunkFlightKey Id :=
  { scope := req.scope
  , blobId := req.blobId
  , algo := req.algo
  , chunkId := req.chunkId
  , compOff := req.compOff
  , compSize := req.compSize
  , uncompSize := req.uncompSize
  , flags := req.flags }

/-- Construct the chunk singleflight key directly from its fields. -/
def mkChunkFlightKey {Id : Type}
    (scope : ScopeKey Id) (blobId : Id) (algo : DigestAlgo) (chunkId : Id)
    (compOff compSize uncompSize flags : Nat) : ChunkFlightKey Id :=
  { scope := scope
  , blobId := blobId
  , algo := algo
  , chunkId := chunkId
  , compOff := compOff
  , compSize := compSize
  , uncompSize := uncompSize
  , flags := flags }

/-- Request parameters for one inclusive compressed-blob byte window. -/
structure WindowReq (Id : Type) where
  scope : ScopeKey Id
  blobId : Id
  winIdx : Nat
  winEnd : Nat
  deriving DecidableEq, Repr

/-- Scoped L2 compressed window cache key `(scope, blobId, winIdx, winEnd)`. -/
structure WindowKey (Id : Type) where
  scope : ScopeKey Id
  blobId : Id
  winIdx : Nat
  winEnd : Nat
  deriving DecidableEq, Repr

/-- Construct the window cache key for a window request. -/
def windowKey {Id : Type} (req : WindowReq Id) : WindowKey Id :=
  { scope := req.scope, blobId := req.blobId, winIdx := req.winIdx, winEnd := req.winEnd }

/-- Expected byte length of inclusive window `[winIdx * windowSize, winEnd]`. -/
def windowWantLen (windowSize winIdx winEnd : Nat) : Nat :=
  winEnd - winIdx * windowSize + 1

/-- Proxy authorization-cache key `(host, repo, digest, authHash)`. -/
structure ProxyAuthKey (Id : Type) where
  host : Id
  repo : Id
  digest : Id
  authHash : AuthTag Id
  deriving DecidableEq, Repr

/-- Construct a proxy authorization-cache key. -/
def proxyAuthKey {Id : Type} (host repo digest : Id) (authHash : AuthTag Id) : ProxyAuthKey Id :=
  { host := host, repo := repo, digest := digest, authHash := authHash }

/-- Proxy authorization-cache key for a `ScopeKey` and `AuthTag`. -/
def proxyAuthKeyOfScope {Id : Type} (scope : ScopeKey Id) (authHash : AuthTag Id) : ProxyAuthKey Id :=
  proxyAuthKey scope.host scope.repo scope.digest authHash

/-- Prepare singleflight key `(scope, authHash)`. -/
structure PrepareFlightKey (Id : Type) where
  scope : ScopeKey Id
  authHash : AuthTag Id
  deriving DecidableEq, Repr

/-- Construct a prepare singleflight key. -/
def prepareFlightKey {Id : Type} (scope : ScopeKey Id) (authHash : AuthTag Id) : PrepareFlightKey Id :=
  { scope := scope, authHash := authHash }

/-- Proxy range-cache key `(scope, startByte, endByte)`. -/
structure ProxyRangeKey (Id : Type) where
  scope : ScopeKey Id
  startByte : Nat
  endByte : Nat
  deriving DecidableEq, Repr

/-- Proxy range singleflight key `(scope, startByte, endByte, authHash)`. -/
structure ProxyFlightKey (Id : Type) where
  scope : ScopeKey Id
  startByte : Nat
  endByte : Nat
  authHash : AuthTag Id
  deriving DecidableEq, Repr

/-- Encode a list of fields separated and terminated by `sep`. -/
def encodeSep (sep : Char) : List (List Char) → List Char
  | [] => []
  | f :: fs => f ++ sep :: encodeSep sep fs

/-- NUL-delimited preimage for `(host, repo, digest)` when fields are NUL-free. -/
def encodeScopePreimage (host repo digest : List Char) : List Char :=
  host ++ '\x00' :: (repo ++ '\x00' :: digest)

/-- Escape `'\\'` and `'|'` inside an arbitrary character list. -/
def escapeField : List Char → List Char
  | [] => []
  | c :: cs =>
      if c = '\\' then '\\' :: '\\' :: escapeField cs
      else if c = '|' then '\\' :: '|' :: escapeField cs
      else c :: escapeField cs

/-- Unconditionally injective encoding of arbitrary character-list fields. -/
def encodeEscaped : List (List Char) → List Char
  | [] => []
  | f :: fs => escapeField f ++ '|' :: encodeEscaped fs

/-! ## Multi-tenant cache, lease, credential, and proxy state machine -/

/-- Fixed numeric parameters for the cache and proxy state machine. -/
structure CacheParams where
  windowSize : Nat
  authTTL : Nat
  deriving DecidableEq, Repr

/-- Explicit credential bound to one held lease and its normalized host. -/
structure LeaseCred (Id : Type) where
  scope : ScopeKey Id
  host : Id
  cred : Id
  seq : Nat
  deriving DecidableEq, Repr

/-- Check whether an optional normalized `serverAddress` matches `targetHost`. -/
def serverAddrMatches {Id : Type} [DecidableEq Id] (serverAddr : Option Id) (targetHost : Id) : Bool :=
  match serverAddr with
  | none => true
  | some sa => decide (sa = targetHost)

/-- Joint state of the scoped image cache, lease table, credentials, and proxy. -/
structure State (Id : Type) where
  now : Nat := 0
  nextSeq : Nat := 0
  prepared : List (ScopeKey Id × Id) := []
  prepareFlights : List (PrepareFlightKey Id × Id) := []
  leases : List (Id × ScopeKey Id) := []
  leaseAuth : List (Id × LeaseCred Id) := []
  chunkCache : List (ChunkKey Id × List Nat) := []
  chunkFlights : List (ChunkFlightKey Id × List Nat) := []
  windowCache : List (WindowKey Id × List Nat) := []
  proxyCache : List (ProxyRangeKey Id × List Nat) := []
  proxyAuthCache : List (ProxyAuthKey Id × Nat) := []
  deriving DecidableEq, Repr

/-- Empty initial state at time 0. -/
def initState (Id : Type) : State Id := {}

/-- Report whether at least one lease in `leases` targets `scope`. -/
def hasLeaseForScope {Id : Type} [DecidableEq Id]
    (leases : List (Id × ScopeKey Id)) (scope : ScopeKey Id) : Bool :=
  leases.any (fun p => decide (p.2 = scope))

/-- Count held leases targeting `scope`. -/
def leaseCountForScope {Id : Type} [DecidableEq Id]
    (leases : List (Id × ScopeKey Id)) (scope : ScopeKey Id) : Nat :=
  (leases.filter (fun p => decide (p.2 = scope))).length

/-- Look up the credential bound to a specific held lease on `scope`. -/
def authForLease {Id : Type} [DecidableEq Id]
    (s : State Id) (leaseId : Id) (scope : ScopeKey Id) : Option Id :=
  match alistGet s.leases leaseId, alistGet s.leaseAuth leaseId with
  | some ls, some lc =>
      if ls = scope ∧ lc.scope = scope ∧ lc.host = scope.host then some lc.cred else none
  | _, _ => none

/-- Return all `(leaseId, cred)` pairs bound to `scope`, newest first. -/
def authForScope {Id : Type} [DecidableEq Id]
    (s : State Id) (scope : ScopeKey Id) : List (Id × Id) :=
  s.leaseAuth.filterMap fun p =>
    if p.2.scope = scope ∧ p.2.host = scope.host then some (p.1, p.2.cred) else none

/-- Return the credential values bound to `scope`, newest first. -/
def authCredsForScope {Id : Type} [DecidableEq Id]
    (s : State Id) (scope : ScopeKey Id) : List Id :=
  (authForScope s scope).map Prod.snd

/-- Select the newest credential for `scope` accepted by `isValid`, falling back
    across active leases on the same scope. -/
def authForScopeFirstValid {Id : Type} [DecidableEq Id]
    (s : State Id) (scope : ScopeKey Id) (isValid : Id → Bool) : Option (Id × Id) :=
  (authForScope s scope).find? (fun p => isValid p.2)

/-- Look up a coalesced chunk-flight result for `req`. -/
def coalesceChunkFlight {Id : Type} [DecidableEq Id]
    (s : State Id) (req : ChunkReq Id) : Option (List Nat) :=
  alistGet s.chunkFlights (chunkFlightKey req)

/-- Validate a decoded chunk before publishing it to the cache or flight map. -/
def completeChunkFlight {Id : Type}
    (req : ChunkReq Id) (plain : List Nat) (digestOk : Bool) : Option (List Nat) :=
  if decide (0 < req.uncompSize ∧ plain.length = req.uncompSize) && digestOk then
    some plain
  else
    none

/-- Report whether `req` hits the scoped L1 chunk cache or chunk flight map. -/
def chunkCacheHit {Id : Type} [DecidableEq Id]
    (s : State Id) (req : ChunkReq Id) : Bool :=
  let ck := scopedChunkKey req.scope req.algo req.chunkId
  match alistGet s.chunkCache ck with
  | some plain =>
      if plain.length = req.uncompSize then true
      else (coalesceChunkFlight s req).isSome
  | none => (coalesceChunkFlight s req).isSome

/-- Report whether `ak` has an unexpired proxy authorization-cache entry. -/
def proxyAuthFresh {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (ak : ProxyAuthKey Id) : Bool :=
  match alistGet s.proxyAuthCache ak with
  | some verifiedAt => decide (s.now < verifiedAt + params.authTTL)
  | none => false

/-- Remove per-scope prepared metadata, flights, chunks, and windows for any
    scope that no longer satisfies `keep`. -/
def retainScopes {Id : Type} (s : State Id) (keep : ScopeKey Id → Bool) : State Id :=
  { s with
    prepared := alistFilterKey s.prepared keep
    prepareFlights := alistFilterKey s.prepareFlights (fun k => keep k.scope)
    chunkCache := alistFilterKey s.chunkCache (fun k => keep k.scope)
    chunkFlights := alistFilterKey s.chunkFlights (fun k => keep k.scope)
    windowCache := alistFilterKey s.windowCache (fun k => keep k.scope) }

/-- Actions accepted by the state machine. -/
inductive Action (Id : Type) where
  | prepare
      (leaseId : Id) (scope : ScopeKey Id) (auth : AuthTag Id)
      (cred : Option Id) (serverAddr : Option Id) (authorized : Bool) (metaVal : Id)
  | read (req : ChunkReq Id) (upstream : Option (List Nat)) (digestOk : Bool)
  | readWindow (req : WindowReq Id) (upstream : Option (List Nat))
  | refreshAuth (leaseId : Id) (cred : Option Id) (serverAddr : Option Id)
  | release (leaseId : Id)
  | reconcile (active : List (Id × ScopeKey Id))
  | proxyGet
      (scope : ScopeKey Id) (startByte endByte : Nat) (auth : AuthTag Id)
      (startedAt : Nat) (upstreamAuth : Bool) (upstreamData : Option (List Nat))
  | tick (dt : Nat)
  deriving DecidableEq, Repr

/-- Observable result of one action. -/
inductive Outcome (Id : Type) where
  | ok
  | prepared (metaVal : Id) (cacheHit : Bool)
  | chunk (plain : List Nat) (cacheHit : Bool)
  | window (data : List Nat) (cacheHit : Bool)
  | ok206 (data : List Nat) (cacheHit : Bool)
  | denied
  | conflict
  | notFound
  | readErr
  deriving DecidableEq, Repr

/-- Commit an authorized, non-conflicting `prepare` for `leaseId` on `scope`. -/
def commitPrepare {Id : Type} [DecidableEq Id]
    (s : State Id) (leaseId : Id) (scope : ScopeKey Id) (auth : AuthTag Id)
    (cred : Option Id) (metaVal : Id) : Outcome Id × State Id :=
  let (val, hit) :=
    match alistGet s.prepared scope with
    | some existing => (existing, true)
    | none => (metaVal, false)
  let auth' :=
    match cred with
    | some c => alistPut s.leaseAuth leaseId ⟨scope, scope.host, c, s.nextSeq⟩
    | none => alistDel s.leaseAuth leaseId
  let s' :=
    { s with
      nextSeq := s.nextSeq + 1
      prepared := alistPut s.prepared scope val
      prepareFlights := alistPut s.prepareFlights (prepareFlightKey scope auth) val
      leases := alistPut s.leases leaseId scope
      leaseAuth := auth' }
  (.prepared val hit, s')

/-- Execute one transition of the target image-cache contract. -/
def step {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) (a : Action Id) : Outcome Id × State Id :=
  match a with
  | .prepare leaseId scope auth cred serverAddr authorized metaVal =>
      if cred.isSome && !serverAddrMatches serverAddr scope.host then
        (.denied, s)
      else if !authorized then
        (.denied, s)
      else
        match alistGet s.leases leaseId with
        | some prevScope =>
            if prevScope = scope then
              commitPrepare s leaseId scope auth cred metaVal
            else
              (.conflict, s)
        | none =>
            commitPrepare s leaseId scope auth cred metaVal
  | .read req upstream digestOk =>
      if !hasLeaseForScope s.leases req.scope then
        (.readErr, s)
      else
        let ck := scopedChunkKey req.scope req.algo req.chunkId
        let cached :=
          match alistGet s.chunkCache ck with
          | some plain => if plain.length = req.uncompSize then some plain else none
          | none => none
        match cached with
        | some plain => (.chunk plain true, s)
        | none =>
            match coalesceChunkFlight s req with
            | some plain => (.chunk plain true, s)
            | none =>
                match upstream with
                | none => (.readErr, s)
                | some plain =>
                    match completeChunkFlight req plain digestOk with
                    | none => (.readErr, s)
                    | some verified =>
                        let s' :=
                          { s with
                            chunkCache := alistPut s.chunkCache ck verified
                            chunkFlights := alistPut s.chunkFlights (chunkFlightKey req) verified }
                        (.chunk verified false, s')
  | .readWindow req upstream =>
      if !hasLeaseForScope s.leases req.scope then
        (.readErr, s)
      else
        let wk := windowKey req
        match alistGet s.windowCache wk with
        | some data => (.window data true, s)
        | none =>
            match upstream with
            | none => (.readErr, s)
            | some data =>
                let want := windowWantLen params.windowSize req.winIdx req.winEnd
                if decide (0 < params.windowSize
                    ∧ req.winIdx * params.windowSize ≤ req.winEnd
                    ∧ data.length = want) then
                  (.window data false, { s with windowCache := alistPut s.windowCache wk data })
                else
                  (.readErr, s)
  | .refreshAuth leaseId cred serverAddr =>
      match alistGet s.leases leaseId with
      | none => (.notFound, s)
      | some scope =>
          if cred.isSome && !serverAddrMatches serverAddr scope.host then
            (.denied, s)
          else
            let auth' :=
              match cred with
              | some c => alistPut s.leaseAuth leaseId ⟨scope, scope.host, c, s.nextSeq⟩
              | none => alistDel s.leaseAuth leaseId
            (.ok, { s with nextSeq := s.nextSeq + 1, leaseAuth := auth' })
  | .release leaseId =>
      let leases' := alistDel s.leases leaseId
      let auth' := alistDel s.leaseAuth leaseId
      let base := { s with leases := leases', leaseAuth := auth' }
      match alistGet s.leases leaseId with
      | none => (.ok, base)
      | some scope =>
          if hasLeaseForScope leases' scope then
            (.ok, base)
          else
            (.ok, retainScopes base (fun sc => decide (sc ≠ scope)))
  | .reconcile active =>
      let leases' := dedupByKey active
      let auth' := s.leaseAuth.filter (fun p => decide (alistGet leases' p.1 = some p.2.scope))
      let base := { s with leases := leases', leaseAuth := auth' }
      (.ok, retainScopes base (fun sc => hasLeaseForScope leases' sc))
  | .proxyGet scope startByte endByte auth startedAt upstreamAuth upstreamData =>
      if endByte < startByte then
        (.readErr, s)
      else
        let ak := proxyAuthKeyOfScope scope auth
        let rk : ProxyRangeKey Id := ⟨scope, startByte, endByte⟩
        let vAt := min startedAt s.now
        match alistGet s.proxyCache rk with
        | some data =>
            if proxyAuthFresh params s ak then
              (.ok206 data true, s)
            else if upstreamAuth then
              (.ok206 data true, { s with proxyAuthCache := alistPut s.proxyAuthCache ak vAt })
            else
              (.denied, { s with proxyAuthCache := alistDel s.proxyAuthCache ak })
        | none =>
            if !upstreamAuth then
              (.denied, { s with proxyAuthCache := alistDel s.proxyAuthCache ak })
            else
              match upstreamData with
              | none => (.readErr, s)
              | some data =>
                  if data.length = endByte - startByte + 1 then
                    let s' :=
                      { s with
                        proxyCache := alistPut s.proxyCache rk data
                        proxyAuthCache := alistPut s.proxyAuthCache ak vAt }
                    (.ok206 data false, s')
                  else
                    (.readErr, s)
  | .tick dt =>
      (.ok, { s with now := s.now + dt })

/-- Run a sequence of actions and return the final state. -/
def runTrace {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) : List (Action Id) → State Id
  | [] => s
  | a :: rest => runTrace params (step params s a).2 rest

/-- Run a sequence of actions and return all outcomes and the final state. -/
def runTraceOutcomes {Id : Type} [DecidableEq Id]
    (params : CacheParams) (s : State Id) : List (Action Id) → List (Outcome Id) × State Id
  | [] => ([], s)
  | a :: rest =>
      let (out, s1) := step params s a
      let (outs, s2) := runTraceOutcomes params s1 rest
      (out :: outs, s2)

/-- Report whether `a` neither prepares `leaseId` nor restores it in
    `reconcile`. -/
def Action.doesNotReacquire {Id : Type} [DecidableEq Id] (leaseId : Id) : Action Id → Bool
  | .prepare lid _ _ _ _ _ _ => decide (lid ≠ leaseId)
  | .reconcile active => (alistGet active leaseId).isNone
  | _ => true

/-- Report whether `a` does not grant upstream proxy authorization to `ak`. -/
def Action.doesNotAuthorizeProxy {Id : Type} [DecidableEq Id]
    (ak : ProxyAuthKey Id) : Action Id → Bool
  | .proxyGet scope _ _ auth _ upstreamAuth _ =>
      !(decide (proxyAuthKeyOfScope scope auth = ak) && upstreamAuth)
  | _ => true

/-! ## State invariants and non-interference predicates -/

/-- Propositional invariant maintained by every reachable state. -/
structure StateInv {Id : Type} [DecidableEq Id] (params : CacheParams) (s : State Id) : Prop where
  leasesNoDup : hasNoDupKeys s.leases = true
  authNoDup : hasNoDupKeys s.leaseAuth = true
  authBound : ∀ p ∈ s.leaseAuth,
    alistGet s.leases p.1 = some p.2.scope ∧ p.2.host = p.2.scope.host
  chunkFlightsLen : ∀ p ∈ s.chunkFlights,
    0 < p.1.uncompSize ∧ p.2.length = p.1.uncompSize
  windowsLen : ∀ p ∈ s.windowCache,
    0 < params.windowSize
      ∧ p.1.winIdx * params.windowSize ≤ p.1.winEnd
      ∧ p.2.length = windowWantLen params.windowSize p.1.winIdx p.1.winEnd
  proxyAuthLeNow : ∀ p ∈ s.proxyAuthCache, p.2 ≤ s.now
  proxyCacheLen : ∀ p ∈ s.proxyCache,
    p.1.startByte ≤ p.1.endByte ∧ p.2.length = p.1.endByte - p.1.startByte + 1
  preparedLeased : ∀ p ∈ s.prepared, hasLeaseForScope s.leases p.1 = true
  prepareFlightsLeased : ∀ p ∈ s.prepareFlights, hasLeaseForScope s.leases p.1.scope = true
  chunksLeased : ∀ p ∈ s.chunkCache, hasLeaseForScope s.leases p.1.scope = true
  chunkFlightsLeased : ∀ p ∈ s.chunkFlights, hasLeaseForScope s.leases p.1.scope = true
  windowsLeased : ∀ p ∈ s.windowCache, hasLeaseForScope s.leases p.1.scope = true

/-- Executable boolean checker for `StateInv`. -/
def checkStateInv {Id : Type} [DecidableEq Id] (params : CacheParams) (s : State Id) : Bool :=
  hasNoDupKeys s.leases
    && hasNoDupKeys s.leaseAuth
    && s.leaseAuth.all (fun p =>
        decide (alistGet s.leases p.1 = some p.2.scope ∧ p.2.host = p.2.scope.host))
    && s.chunkFlights.all (fun p =>
        decide (0 < p.1.uncompSize ∧ p.2.length = p.1.uncompSize))
    && s.windowCache.all (fun p =>
        decide (0 < params.windowSize
          ∧ p.1.winIdx * params.windowSize ≤ p.1.winEnd
          ∧ p.2.length = windowWantLen params.windowSize p.1.winIdx p.1.winEnd))
    && s.proxyAuthCache.all (fun p => decide (p.2 ≤ s.now))
    && s.proxyCache.all (fun p =>
        decide (p.1.startByte ≤ p.1.endByte ∧ p.2.length = p.1.endByte - p.1.startByte + 1))
    && s.prepared.all (fun p => hasLeaseForScope s.leases p.1)
    && s.prepareFlights.all (fun p => hasLeaseForScope s.leases p.1.scope)
    && s.chunkCache.all (fun p => hasLeaseForScope s.leases p.1.scope)
    && s.chunkFlights.all (fun p => hasLeaseForScope s.leases p.1.scope)
    && s.windowCache.all (fun p => hasLeaseForScope s.leases p.1.scope)

/-- Observational equivalence of two states restricted to scope `sB`. -/
structure ScopeEq {Id : Type} [DecidableEq Id]
    (sB : ScopeKey Id) (s1 s2 : State Id) : Prop where
  nowEq : s1.now = s2.now
  preparedEq : alistGet s1.prepared sB = alistGet s2.prepared sB
  prepareFlightsEq : ∀ auth,
    alistGet s1.prepareFlights (prepareFlightKey sB auth) =
      alistGet s2.prepareFlights (prepareFlightKey sB auth)
  leasesEq : ∀ lid, alistGet s1.leases lid = some sB ↔ alistGet s2.leases lid = some sB
  hasLeaseEq : hasLeaseForScope s1.leases sB = hasLeaseForScope s2.leases sB
  authLeaseEq : ∀ lid, authForLease s1 lid sB = authForLease s2 lid sB
  authScopeEq : authForScope s1 sB = authForScope s2 sB
  chunksEq : ∀ k, k.scope = sB → alistGet s1.chunkCache k = alistGet s2.chunkCache k
  chunkFlightsEq : ∀ k, k.scope = sB → alistGet s1.chunkFlights k = alistGet s2.chunkFlights k
  windowsEq : ∀ k, k.scope = sB → alistGet s1.windowCache k = alistGet s2.windowCache k
  proxyCacheEq : ∀ k, k.scope = sB → alistGet s1.proxyCache k = alistGet s2.proxyCache k
  proxyAuthEq : ∀ auth,
    alistGet s1.proxyAuthCache (proxyAuthKeyOfScope sB auth) =
      alistGet s2.proxyAuthCache (proxyAuthKeyOfScope sB auth)

/-- Action `a` operates outside scope `sB` when executed in state `s`. -/
def ActionAwayFrom {Id : Type} [DecidableEq Id]
    (sB : ScopeKey Id) (s : State Id) : Action Id → Prop
  | .prepare _ scope _ _ _ _ _ => scope ≠ sB
  | .read req _ _ => req.scope ≠ sB
  | .readWindow req _ => req.scope ≠ sB
  | .refreshAuth lid _ _ => alistGet s.leases lid ≠ some sB
  | .release lid => alistGet s.leases lid ≠ some sB
  | .reconcile active =>
      ∀ lid, alistGet (dedupByKey active) lid = some sB ↔ alistGet s.leases lid = some sB
  | .proxyGet scope _ _ _ _ _ _ => scope ≠ sB
  | .tick _ => False

/-- Every action in `trace` operates outside scope `sB` along execution from `s`. -/
inductive TraceAwayFrom {Id : Type} [DecidableEq Id]
    (params : CacheParams) (sB : ScopeKey Id) : State Id → List (Action Id) → Prop
  | nil (s : State Id) : TraceAwayFrom params sB s []
  | cons (s : State Id) (a : Action Id) (rest : List (Action Id))
      (ha : ActionAwayFrom sB s a)
      (hrest : TraceAwayFrom params sB (step params s a).2 rest) :
      TraceAwayFrom params sB s (a :: rest)

/-- Action `a` operates inside scope `sB` (or advances the shared clock) using
    lease IDs not held by any other scope in `s1` or `s2`. -/
def ActionInScope {Id : Type} [DecidableEq Id]
    (sB : ScopeKey Id) (s1 s2 : State Id) : Action Id → Prop
  | .prepare lid scope _ _ _ _ _ =>
      scope = sB
        ∧ (∀ sc, alistGet s1.leases lid = some sc → sc = sB)
        ∧ (∀ sc, alistGet s2.leases lid = some sc → sc = sB)
  | .read req _ _ => req.scope = sB
  | .readWindow req _ => req.scope = sB
  | .refreshAuth lid _ _ =>
      (∀ sc, alistGet s1.leases lid = some sc → sc = sB)
        ∧ (∀ sc, alistGet s2.leases lid = some sc → sc = sB)
  | .release lid =>
      (∀ sc, alistGet s1.leases lid = some sc → sc = sB)
        ∧ (∀ sc, alistGet s2.leases lid = some sc → sc = sB)
  | .reconcile _ => True
  | .proxyGet scope _ _ _ _ _ _ => scope = sB
  | .tick _ => True

/-! ## Outbound redirect and header-forwarding policy -/

/-- URL scheme for outbound registry or mirror requests. -/
inductive Scheme where
  | http
  | https
  deriving DecidableEq, Repr

/-- Default TCP port for a scheme. -/
def defaultPort : Scheme → Nat
  | .http => 80
  | .https => 443

/-- Classification of a resolved destination IP address. -/
inductive IPClass where
  | publicIP
  | loopback
  | linkLocal
  | privateIP
  | unspecified
  | multicast
  deriving DecidableEq, Repr

/-- Report whether an IP classification is `.publicIP` (outside the
    non-public categories modeled by `IPClass`). -/
def IPClass.isPublic : IPClass → Bool
  | .publicIP => true
  | _ => false

/-- Classify an IPv4 address `(a, b, c, d)` against `0.0.0.0/8`, loopback
    (`127.0.0.0/8`), link-local (`169.254.0.0/16`), RFC 1918, CGNAT
    (`100.64.0.0/10`), multicast (`224.0.0.0/4`), and `240.0.0.0/4`.
    Out-of-range octets (`> 255`) fail closed to `.unspecified`. IPv6 and
    other RFC 6890 non-global blocks (`192.0.0.0/24`, `192.0.2.0/24`,
    `198.18.0.0/15`, `198.51.100.0/24`, `203.0.113.0/24`) are not
    classified here. -/
def classifyIPv4 (a b c d : Nat) : IPClass :=
  if 255 < a ∨ 255 < b ∨ 255 < c ∨ 255 < d then .unspecified
  else if a = 0 then .unspecified
  else if a = 127 then .loopback
  else if a = 169 ∧ b = 254 then .linkLocal
  else if a = 10 then .privateIP
  else if a = 172 ∧ 16 ≤ b ∧ b ≤ 31 then .privateIP
  else if a = 192 ∧ b = 168 then .privateIP
  else if a = 100 ∧ 64 ≤ b ∧ b ≤ 127 then .privateIP
  else if 224 ≤ a ∧ a ≤ 239 then .multicast
  else if 240 ≤ a then .unspecified
  else .publicIP

/-- Normalized outbound origin `(scheme, host, port)`. -/
structure Origin (Id : Type) where
  scheme : Scheme
  host : Id
  port : Nat
  deriving DecidableEq, Repr

/-- Report whether two origins share scheme, host, and port. -/
def isSameOrigin {Id : Type} [DecidableEq Id] (src dst : Origin Id) : Bool :=
  decide (src.scheme = dst.scheme ∧ src.host = dst.host ∧ src.port = dst.port)

/-- Report whether moving from `src` to `dst` downgrades HTTPS to HTTP. -/
def isDowngrade {Id : Type} (src dst : Origin Id) : Bool :=
  decide (src.scheme = .https ∧ dst.scheme = .http)

/-- Policy controlling outbound redirect targets. -/
structure RedirectPolicy (Id : Type) where
  allowHTTP : Bool
  allowedHosts : List Id
  maxHops : Nat
  deriving DecidableEq, Repr

/-- Result of evaluating a single redirect hop. -/
inductive RedirectDecision where
  | allow
  | rejectTooManyHops
  | rejectDowngrade
  | rejectPlaintext
  | rejectInvalidPort
  | rejectNonPublicIP
  | rejectHostNotAllowed
  deriving DecidableEq, Repr

/-- Stable wire name for a `RedirectDecision`. -/
def RedirectDecision.name : RedirectDecision → String
  | .allow => "allow"
  | .rejectTooManyHops => "reject_too_many_hops"
  | .rejectDowngrade => "reject_downgrade"
  | .rejectPlaintext => "reject_plaintext"
  | .rejectInvalidPort => "reject_invalid_port"
  | .rejectNonPublicIP => "reject_non_public_ip"
  | .rejectHostNotAllowed => "reject_host_not_allowed"

/-- Evaluate whether a redirect hop from `src` to `dst` is permitted. -/
def evalRedirect {Id : Type} [DecidableEq Id]
    (pol : RedirectPolicy Id) (src dst : Origin Id) (dstIP : IPClass)
    (hopCount : Nat) : RedirectDecision :=
  if pol.maxHops ≤ hopCount then .rejectTooManyHops
  else if isDowngrade src dst then .rejectDowngrade
  else if dst.scheme = .http ∧ pol.allowHTTP = false then .rejectPlaintext
  else if ¬ (1 ≤ dst.port ∧ dst.port ≤ 65535) then .rejectInvalidPort
  else if !dstIP.isPublic then .rejectNonPublicIP
  else if !decide (dst.host ∈ pol.allowedHosts) then .rejectHostNotAllowed
  else .allow

/-- Outbound HTTP header category. -/
inductive HeaderKind where
  | authorization
  | proxyAuth
  | proxyAuthorization
  | cookie
  | range
  | accept
  | other
  deriving DecidableEq, Repr

/-- Stable wire name for a `HeaderKind`. -/
def HeaderKind.name : HeaderKind → String
  | .authorization => "authorization"
  | .proxyAuth => "proxy_auth"
  | .proxyAuthorization => "proxy_authorization"
  | .cookie => "cookie"
  | .range => "range"
  | .accept => "accept"
  | .other => "other"

/-- Report whether a header carries credentials or session state. -/
def HeaderKind.isSensitive : HeaderKind → Bool
  | .authorization => true
  | .proxyAuth => true
  | .proxyAuthorization => true
  | .cookie => true
  | .range => false
  | .accept => false
  | .other => false

/-- One outbound HTTP header. -/
structure Header (Id : Type) where
  kind : HeaderKind
  value : Id
  deriving DecidableEq, Repr

/-- Report whether sensitive headers may be forwarded from `src` to `dst`. -/
def canForwardSensitive {Id : Type} [DecidableEq Id]
    (src dst : Origin Id) (serverAddr : Option Id) : Bool :=
  decide (dst.scheme = .https)
    && isSameOrigin src dst
    && serverAddrMatches serverAddr dst.host

/-- Filter outbound headers, keeping sensitive headers only when
    `canForwardSensitive` holds. -/
def forwardHeaders {Id : Type} [DecidableEq Id]
    (src dst : Origin Id) (serverAddr : Option Id)
    (hdrs : List (Header Id)) : List (Header Id) :=
  if canForwardSensitive src dst serverAddr then
    hdrs
  else
    hdrs.filter (fun h => !h.kind.isSensitive)

/-- Evaluate a redirect and return the forwarded headers only when allowed. -/
def forwardHeadersOnRedirect {Id : Type} [DecidableEq Id]
    (pol : RedirectPolicy Id) (src dst : Origin Id) (dstIP : IPClass)
    (hopCount : Nat) (serverAddr : Option Id)
    (hdrs : List (Header Id)) : Option (List (Header Id)) :=
  if evalRedirect pol src dst dstIP hopCount = .allow then
    some (forwardHeaders src dst serverAddr hdrs)
  else
    none

/-! ## Pure OCI reference, host/port, registry, and byte-range grammars -/

def isAsciiLower (c : Char) : Bool :=
  decide (97 ≤ c.toNat ∧ c.toNat ≤ 122)

def isAsciiUpper (c : Char) : Bool :=
  decide (65 ≤ c.toNat ∧ c.toNat ≤ 90)

def isAsciiDigit (c : Char) : Bool :=
  decide (48 ≤ c.toNat ∧ c.toNat ≤ 57)

def isNonZeroDigit (c : Char) : Bool :=
  decide (49 ≤ c.toNat ∧ c.toNat ≤ 57)

def isLowerHex (c : Char) : Bool :=
  isAsciiDigit c || decide (97 ≤ c.toNat ∧ c.toNat ≤ 102)

def isLowerAlnum (c : Char) : Bool :=
  isAsciiLower c || isAsciiDigit c

def isAsciiAlnum (c : Char) : Bool :=
  isAsciiLower c || isAsciiUpper c || isAsciiDigit c

/-- ASCII C0/DEL and Unicode C1 control characters. -/
def isControlChar (c : Char) : Bool :=
  decide (c.toNat < 32 ∨ c.toNat = 127 ∨ (128 ≤ c.toNat ∧ c.toNat ≤ 159))

/-- ASCII or common Unicode whitespace (extends `Char.isWhitespace` with
    vertical tab, form feed, NEL, and NBSP). -/
def isSpaceChar (c : Char) : Bool :=
  c.isWhitespace || decide (c.toNat = 11 ∨ c.toNat = 12 ∨ c.toNat = 133 ∨ c.toNat = 160)

/-- Lowercase an ASCII uppercase letter; leave all other characters unchanged. -/
def toAsciiLower (c : Char) : Char :=
  if isAsciiUpper c then Char.ofNat (c.toNat + 32) else c

/-- Split `cs` on every occurrence of `sep`, preserving empty segments. -/
def splitChar (sep : Char) : List Char → List (List Char)
  | [] => [[]]
  | c :: cs =>
      if c = sep then
        [] :: splitChar sep cs
      else
        match splitChar sep cs with
        | [] => [[c]]
        | seg :: rest => (c :: seg) :: rest

/-- Split `cs` on the first occurrence of `sep`. -/
def cutFirstChar (sep : Char) : List Char → Option (List Char × List Char)
  | [] => none
  | c :: cs =>
      if c = sep then some ([], cs)
      else
        match cutFirstChar sep cs with
        | none => none
        | some (l, r) => some (c :: l, r)

/-- Split `cs` on the last occurrence of `sep`. -/
def cutLastChar (sep : Char) (cs : List Char) : Option (List Char × List Char) :=
  match cutFirstChar sep cs.reverse with
  | none => none
  | some (rRev, lRev) => some (lRev.reverse, rRev.reverse)

/-- Report whether `cs` contains two adjacent `'.'` characters. -/
def hasDotDot : List Char → Bool
  | [] => false
  | [_] => false
  | c1 :: c2 :: rest => decide (c1 = '.' ∧ c2 = '.') || hasDotDot (c2 :: rest)

/-- Allowlist of characters permitted in an OCI repository path. -/
def isOCIRepoChar (c : Char) : Bool :=
  isLowerAlnum c || decide (c = '.' ∨ c = '_' ∨ c = '-' ∨ c = '/')

/-- DFA state for one OCI repository path segment:
    `[a-z0-9]+(([._]|__|[-]+)[a-z0-9]+)*`. -/
inductive RepoSegState where
  | start
  | inAlnum
  | afterDot
  | afterUnder1
  | afterUnder2
  | afterDash
  deriving DecidableEq, Repr

/-- Advance the OCI repository segment DFA across `cs`. -/
def runRepoSeg : RepoSegState → List Char → Bool
  | st, [] => decide (st = .inAlnum)
  | .start, c :: cs =>
      if isLowerAlnum c then runRepoSeg .inAlnum cs else false
  | .inAlnum, c :: cs =>
      if isLowerAlnum c then runRepoSeg .inAlnum cs
      else if c = '.' then runRepoSeg .afterDot cs
      else if c = '_' then runRepoSeg .afterUnder1 cs
      else if c = '-' then runRepoSeg .afterDash cs
      else false
  | .afterDot, c :: cs =>
      if isLowerAlnum c then runRepoSeg .inAlnum cs else false
  | .afterUnder1, c :: cs =>
      if isLowerAlnum c then runRepoSeg .inAlnum cs
      else if c = '_' then runRepoSeg .afterUnder2 cs
      else false
  | .afterUnder2, c :: cs =>
      if isLowerAlnum c then runRepoSeg .inAlnum cs else false
  | .afterDash, c :: cs =>
      if isLowerAlnum c then runRepoSeg .inAlnum cs
      else if c = '-' then runRepoSeg .afterDash cs
      else false

/-- Validate one `/`-separated OCI repository path segment. -/
def isValidOCIRepoSeg (seg : List Char) : Bool :=
  runRepoSeg .start seg

/-- Validate an OCI repository path (`1..255` chars, valid segments). -/
def isValidOCIRepoPathChars (cs : List Char) : Bool :=
  decide (1 ≤ cs.length ∧ cs.length ≤ 255) && (splitChar '/' cs).all isValidOCIRepoSeg

/-- Validate an OCI repository path string. -/
def isValidOCIRepoPath (s : String) : Bool :=
  isValidOCIRepoPathChars s.toList

/-- Permitted first character of an OCI tag: `[A-Za-z0-9_]`. -/
def isOCITagStart (c : Char) : Bool :=
  isAsciiAlnum c || decide (c = '_')

/-- Permitted subsequent character of an OCI tag: `[A-Za-z0-9._-]`. -/
def isOCITagRest (c : Char) : Bool :=
  isAsciiAlnum c || decide (c = '_' ∨ c = '.' ∨ c = '-')

/-- Validate an OCI tag (`[A-Za-z0-9_][A-Za-z0-9._-]{0,127}`). -/
def isValidOCITagChars : List Char → Bool
  | [] => false
  | c :: rest => decide (rest.length ≤ 127) && isOCITagStart c && rest.all isOCITagRest

/-- Validate an OCI tag string. -/
def isValidOCITag (s : String) : Bool :=
  isValidOCITagChars s.toList

/-- Validate a 64-character lowercase hexadecimal digest. -/
def isHex64Chars (cs : List Char) : Bool :=
  decide (cs.length = 64) && cs.all isLowerHex

/-- Parse `sha256:<64-lowercase-hex>` and return the 64-char hex suffix. -/
def parseSHA256DigestChars : List Char → Option (List Char)
  | 's' :: 'h' :: 'a' :: '2' :: '5' :: '6' :: ':' :: rest =>
      if isHex64Chars rest then some rest else none
  | _ => none

/-- Permitted character inside an RFC 1123 DNS label. -/
def isDNSLabelChar (c : Char) : Bool :=
  isAsciiAlnum c || decide (c = '-')

/-- Check that a non-empty list's last character satisfies `isAsciiAlnum`. -/
def endsWithAsciiAlnum : List Char → Bool
  | [] => false
  | [c] => isAsciiAlnum c
  | _ :: c2 :: rest => endsWithAsciiAlnum (c2 :: rest)

/-- Validate one RFC 1123 DNS label (`1..63` chars, `[A-Za-z0-9]` ends,
    `[A-Za-z0-9-]` interior). -/
def isValidDNSLabel (lbl : List Char) : Bool :=
  match lbl with
  | [] => false
  | c :: _ =>
      decide (lbl.length ≤ 63)
        && isAsciiAlnum c
        && endsWithAsciiAlnum lbl
        && lbl.all isDNSLabelChar

/-- Validate a dot-separated RFC 1123 DNS hostname (`1..253` chars, no empty
    labels, no trailing dot). -/
def isValidDNSHostChars (cs : List Char) : Bool :=
  decide (1 ≤ cs.length ∧ cs.length ≤ 253) && (splitChar '.' cs).all isValidDNSLabel

/-- Parse unsigned base-10 ASCII digits with an accumulator. -/
def parseDigitsAux (acc : Nat) : List Char → Option Nat
  | [] => some acc
  | c :: cs =>
      if isAsciiDigit c then parseDigitsAux (acc * 10 + (c.toNat - 48)) cs
      else none

/-- Parse a canonical TCP port in `1..65535` (no leading zeros, no sign, no
    whitespace). -/
def parsePortChars (cs : List Char) : Option Nat :=
  match cs with
  | [] => none
  | c :: _ =>
      if decide (cs.length ≤ 5) && isNonZeroDigit c then
        match parseDigitsAux 0 cs with
        | some n => if decide (1 ≤ n ∧ n ≤ 65535) then some n else none
        | none => none
      else
        none

/-- Parse a strict `host` or `host:port` registry authority, returning the
    ASCII-lowercased hostname and optional port. -/
def parseStrictHostPortChars (cs : List Char) : Option (List Char × Option Nat) :=
  match splitChar ':' cs with
  | [h] =>
      if isValidDNSHostChars h then some (h.map toAsciiLower, none) else none
  | [h, p] =>
      if isValidDNSHostChars h then
        match parsePortChars p with
        | some n => some (h.map toAsciiLower, some n)
        | none => none
      else
        none
  | _ => none

/-- Parse a strict `host` or `host:port` string and return the normalized
    authority string. -/
def normalizeHostPort (s : String) : Option String :=
  match parseStrictHostPortChars s.toList with
  | some (h, none) => some (String.ofList h)
  | some (h, some p) => some (String.ofList h ++ ":" ++ toString p)
  | none => none

/-- Fail-closed `serverAddress` check on raw authority strings: empty matches
    any valid target host; non-empty must parse strictly and equal the
    normalized target host. -/
def serverAddrMatchesStr (rawServerAddr targetHost : String) : Bool :=
  match normalizeHostPort targetHost with
  | none => false
  | some tgt =>
      if rawServerAddr.isEmpty then true
      else
        match normalizeHostPort rawServerAddr with
        | some sa => decide (sa = tgt)
        | none => false

/-- Check whether lowercased DNS labels name `gcr.io`, `*.gcr.io`, or
    `*.pkg.dev` (excluding bare `pkg.dev`). -/
def isGoogleRegistryLabels (labels : List (List Char)) : Bool :=
  match labels.reverse with
  | ['i', 'o'] :: ['g', 'c', 'r'] :: _ => true
  | ['d', 'e', 'v'] :: ['p', 'k', 'g'] :: _ :: _ => true
  | _ => false

/-- Strict Google container registry predicate on `List Char`. -/
def isGoogleRegistryChars (cs : List Char) : Bool :=
  match parseStrictHostPortChars cs with
  | some (h, _) => isGoogleRegistryLabels (splitChar '.' h)
  | none => false

/-- Strict Google container registry predicate on `String`. -/
def isGoogleRegistry (s : String) : Bool :=
  isGoogleRegistryChars s.toList

/-- Parsed OCI image reference `(host, repo, reference, digestHex)`. -/
structure ParsedImageRef where
  host : List Char
  port : Option Nat
  repo : List Char
  reference : List Char
  digestHex : Option (List Char)
  deriving DecidableEq, Repr

/-- Parse a strict `host[:port]/repo[:tag][@sha256:<64-hex>]` image reference. -/
def parseImageRefChars (cs : List Char) : Option ParsedImageRef :=
  match cutFirstChar '/' cs with
  | none => none
  | some (hostPart, rest) =>
      match parseStrictHostPortChars hostPart with
      | none => none
      | some (h, port) =>
          match cutFirstChar '@' rest with
          | some (beforeAt, digPart) =>
              match parseSHA256DigestChars digPart with
              | none => none
              | some hexPart =>
                  match cutLastChar ':' beforeAt with
                  | some (repo, tag) =>
                      if isValidOCIRepoPathChars repo && isValidOCITagChars tag then
                        some ⟨h, port, repo, digPart, some hexPart⟩
                      else
                        none
                  | none =>
                      if isValidOCIRepoPathChars beforeAt then
                        some ⟨h, port, beforeAt, digPart, some hexPart⟩
                      else
                        none
          | none =>
              match cutLastChar ':' rest with
              | some (repo, tag) =>
                  if isValidOCIRepoPathChars repo && isValidOCITagChars tag then
                    some ⟨h, port, repo, tag, none⟩
                  else
                    none
              | none =>
                  if isValidOCIRepoPathChars rest then
                    some ⟨h, port, rest, ['l', 'a', 't', 'e', 's', 't'], none⟩
                  else
                    none

/-- Parse a strict image reference string. -/
def parseImageRef (s : String) : Option ParsedImageRef :=
  parseImageRefChars s.toList

/-- Format the normalized `host[:port]` of a `ParsedImageRef`. -/
def ParsedImageRef.hostStr (r : ParsedImageRef) : String :=
  match r.port with
  | none => String.ofList r.host
  | some p => String.ofList r.host ++ ":" ++ toString p

/-- Maximum `uint64` value (`2^64 - 1`) for HTTP byte-range bounds. -/
def maxUint64 : Nat := 18446744073709551615

/-- Parse a non-empty unsigned decimal integer fitting in `uint64`. -/
def parseUint64Chars (cs : List Char) : Option Nat :=
  match cs with
  | [] => none
  | _ =>
      match parseDigitsAux 0 cs with
      | some n => if decide (n ≤ maxUint64) then some n else none
      | none => none

/-- Parse a strict single closed `bytes=<start>-<end>` header with span at most
    `maxLen` and no surrounding whitespace. -/
def parseByteRangeChars (cs : List Char) (maxLen : Nat) : Option (Nat × Nat) :=
  match cs with
  | 'b' :: 'y' :: 't' :: 'e' :: 's' :: '=' :: spec =>
      match splitChar '-' spec with
      | [sPart, ePart] =>
          match parseUint64Chars sPart, parseUint64Chars ePart with
          | some s, some e =>
              if decide (s ≤ e ∧ 0 < maxLen ∧ e - s < maxLen) then some (s, e) else none
          | _, _ => none
      | _ => none
  | _ => none

/-- Parse a strict single closed `bytes=<start>-<end>` string. -/
def parseByteRange (s : String) (maxLen : Nat) : Option (Nat × Nat) :=
  parseByteRangeChars s.toList maxLen

end SubstrateFormal.ImageCache
