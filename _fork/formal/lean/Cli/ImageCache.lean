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

import Lean.Data.Json
import SubstrateFormal.ImageCache.ImageCacheModel

/-!
# ImageCache golden table generator and NDJSON oracle

Provides `Cli.ImageCache.renderTable` (for `model_tables`) and
`Cli.ImageCache.runOracle` (for `trace_check imagecache <file.ndjson>`).

Optional `server_address` and `cred` fields in `run_trace` and `eval_redirect`
must be omitted to represent `none`; both `null` and `""` are rejected. By
contrast, `server_addr_matches` takes a required `server_address` string where
`""` means unset, matching `serverAddrMatchesStr`. Output lines are buffered and
written to stdout only after every query line succeeds.
-/

open Lean (Json)
open SubstrateFormal.ImageCache

namespace Cli.ImageCache

/-! ## Fail-closed JSON helpers -/

private def checkAllowedKeys (j : Json) (allowed : List String) : Except String Unit := do
  let obj ← j.getObj?
  for (k, _) in obj.toList do
    if !allowed.contains k then
      throw s!"unknown field {k}"

private def getRequired (j : Json) (field : String) : Except String Json := do
  let v ← j.getObjVal? field
  match v with
  | .null => .error s!"{field}: must not be null"
  | _ => .ok v

private def getStr (j : Json) (field : String) : Except String String := do
  let v ← getRequired j field
  v.getStr?.mapError (fun msg => s!"{field}: {msg}")

private def getNonEmptyStr (j : Json) (field : String) : Except String String := do
  let s ← getStr j field
  if s.isEmpty then
    throw s!"{field}: must not be empty"
  return s

/-- Read an optional non-empty string field. Omit the field for `none`; `null`
    and `""` are rejected. -/
private def getNonEmptyStrOpt (j : Json) (field : String) : Except String (Option String) := do
  let _ ← j.getObj?
  match j.getObjVal? field with
  | .error _ => return none
  | .ok .null => throw s!"{field}: must not be null"
  | .ok v =>
      let s ← v.getStr?.mapError (fun msg => s!"{field}: {msg}")
      if s.isEmpty then
        throw s!"{field}: must not be empty (omit field when unset)"
      return some s

private def getBool (j : Json) (field : String) : Except String Bool := do
  let v ← getRequired j field
  v.getBool?.mapError (fun msg => s!"{field}: {msg}")

/-- Parse a non-negative integer from a `Lean.Json` number. Rejects `null`,
    negative mantissas, and `JsonNumber` values with non-zero decimal exponent
    (note `Lean.Json.parse` normalizes integer-valued positive-exponent literals
    such as `1e2` and `-0` to `exponent = 0`). -/
private def parseExactNat (field : String) (v : Json) : Except String Nat :=
  match v with
  | .null => .error s!"{field}: must not be null"
  | .num n =>
      if n.exponent != 0 then
        .error s!"{field}: expected non-negative integer, got fractional or scaled number"
      else if n.mantissa < 0 then
        .error s!"{field}: expected non-negative integer, got negative number"
      else
        .ok n.mantissa.toNat
  | _ => .error s!"{field}: expected non-negative integer"

private def getNat (j : Json) (field : String) : Except String Nat := do
  let v ← getRequired j field
  parseExactNat field v

private def getStrList (j : Json) (field : String) : Except String (List String) := do
  let v ← getRequired j field
  let arr ← v.getArr?.mapError (fun msg => s!"{field}: {msg}")
  let mut out : List String := []
  for item in arr do
    match item with
    | .null => throw s!"{field}: entries must not be null"
    | _ =>
        let s ← item.getStr?.mapError (fun msg => s!"{field}: {msg}")
        out := s :: out
  return out.reverse

private def getByteListOpt (j : Json) (field : String) : Except String (Option (List Nat)) := do
  let _ ← j.getObj?
  match j.getObjVal? field with
  | .error _ => return none
  | .ok .null => throw s!"{field}: must not be null"
  | .ok v =>
      let arr ← v.getArr?.mapError (fun msg => s!"{field}: {msg}")
      let mut out : List Nat := []
      for item in arr do
        let n ← parseExactNat field item
        if n > 255 then
          throw s!"{field}: byte value {n} out of range 0..255"
        out := n :: out
      return some out.reverse

private def parseScheme (field s : String) : Except String Scheme :=
  match s with
  | "http" => .ok .http
  | "https" => .ok .https
  | _ => .error s!"{field}: unknown scheme {s}"

private def parseIPClass (field s : String) : Except String IPClass :=
  match s with
  | "public" => .ok .publicIP
  | "loopback" => .ok .loopback
  | "link_local" => .ok .linkLocal
  | "private" => .ok .privateIP
  | "unspecified" => .ok .unspecified
  | "multicast" => .ok .multicast
  | _ => .error s!"{field}: unknown ip_class {s}"

private def ipClassName : IPClass → String
  | .publicIP => "public"
  | .loopback => "loopback"
  | .linkLocal => "link_local"
  | .privateIP => "private"
  | .unspecified => "unspecified"
  | .multicast => "multicast"

private def parseHeaderKind (s : String) : Except String HeaderKind :=
  match s with
  | "authorization" => .ok .authorization
  | "proxy_auth" => .ok .proxyAuth
  | "proxy_authorization" => .ok .proxyAuthorization
  | "cookie" => .ok .cookie
  | "range" => .ok .range
  | "accept" => .ok .accept
  | "other" => .ok .other
  | _ => .error s!"unknown header kind {s}"

private def parseDigestAlgo (field s : String) : Except String DigestAlgo :=
  match s with
  | "blake3" => .ok .blake3
  | "sha256" => .ok .sha256
  | _ => .error s!"{field}: unknown digest algo {s}"

private def parseScope (j : Json) : Except String (ScopeKey String) := do
  checkAllowedKeys j ["host", "repo", "digest"]
  return imageScopeKey (← getStr j "host") (← getStr j "repo") (← getStr j "digest")

private def parseOrigin (j : Json) : Except String (Origin String) := do
  checkAllowedKeys j ["scheme", "host", "port"]
  let scheme ← parseScheme "scheme" (← getNonEmptyStr j "scheme")
  let host ← getNonEmptyStr j "host"
  let port ← getNat j "port"
  return ⟨scheme, host, port⟩

private def parseHeader (j : Json) : Except String (Header String) := do
  checkAllowedKeys j ["kind", "value"]
  let kind ← parseHeaderKind (← getNonEmptyStr j "kind")
  let value ← getStr j "value"
  return ⟨kind, value⟩

private def headerToJson (h : Header String) : Json :=
  Json.mkObj [("kind", .str h.kind.name), ("value", .str h.value)]

private def outcomeToJson : Outcome String → Json
  | .ok => Json.mkObj [("outcome", .str "ok")]
  | .prepared m hit =>
      Json.mkObj [("outcome", .str "prepared"), ("meta", .str m), ("cache_hit", .bool hit)]
  | .chunk bs hit =>
      Json.mkObj
        [ ("outcome", .str "chunk")
        , ("data", .arr (bs.map Lean.toJson).toArray)
        , ("cache_hit", .bool hit) ]
  | .window bs hit =>
      Json.mkObj
        [ ("outcome", .str "window")
        , ("data", .arr (bs.map Lean.toJson).toArray)
        , ("cache_hit", .bool hit) ]
  | .ok206 bs hit =>
      Json.mkObj
        [ ("outcome", .str "ok_206")
        , ("data", .arr (bs.map Lean.toJson).toArray)
        , ("cache_hit", .bool hit) ]
  | .denied => Json.mkObj [("outcome", .str "denied")]
  | .conflict => Json.mkObj [("outcome", .str "conflict")]
  | .notFound => Json.mkObj [("outcome", .str "not_found")]
  | .readErr => Json.mkObj [("outcome", .str "read_err")]

private def parseTraceAction (j : Json) : Except String (Action String) := do
  let kind ← getNonEmptyStr j "action"
  match kind with
  | "prepare" =>
      checkAllowedKeys j ["action", "lease_id", "scope", "auth_header", "cred", "server_address", "authorized", "meta"]
      let lid ← getNonEmptyStr j "lease_id"
      let scope ← parseScope (← getRequired j "scope")
      let auth := authTagOf (← getStr j "auth_header")
      let cred ← getNonEmptyStrOpt j "cred"
      let sa ← getNonEmptyStrOpt j "server_address"
      let authorized ← getBool j "authorized"
      let metaVal ← getStr j "meta"
      return .prepare lid scope auth cred sa authorized metaVal
  | "read" =>
      checkAllowedKeys j ["action", "scope", "blob_id", "algo", "chunk_id", "comp_off", "comp_size", "uncomp_size", "flags", "upstream", "digest_ok"]
      let scope ← parseScope (← getRequired j "scope")
      let req : ChunkReq String :=
        { scope := scope
        , blobId := ← getNonEmptyStr j "blob_id"
        , algo := ← parseDigestAlgo "algo" (← getNonEmptyStr j "algo")
        , chunkId := ← getNonEmptyStr j "chunk_id"
        , compOff := ← getNat j "comp_off"
        , compSize := ← getNat j "comp_size"
        , uncompSize := ← getNat j "uncomp_size"
        , flags := ← getNat j "flags" }
      let upstream ← getByteListOpt j "upstream"
      let digestOk ← getBool j "digest_ok"
      return .read req upstream digestOk
  | "read_window" =>
      checkAllowedKeys j ["action", "scope", "blob_id", "win_idx", "win_end", "upstream"]
      let scope ← parseScope (← getRequired j "scope")
      let req : WindowReq String :=
        { scope := scope
        , blobId := ← getNonEmptyStr j "blob_id"
        , winIdx := ← getNat j "win_idx"
        , winEnd := ← getNat j "win_end" }
      let upstream ← getByteListOpt j "upstream"
      return .readWindow req upstream
  | "refresh_auth" =>
      checkAllowedKeys j ["action", "lease_id", "cred", "server_address"]
      let lid ← getNonEmptyStr j "lease_id"
      let cred ← getNonEmptyStrOpt j "cred"
      let sa ← getNonEmptyStrOpt j "server_address"
      return .refreshAuth lid cred sa
  | "release" =>
      checkAllowedKeys j ["action", "lease_id"]
      return .release (← getNonEmptyStr j "lease_id")
  | "reconcile" =>
      checkAllowedKeys j ["action", "active"]
      let arr ← (← getRequired j "active").getArr?.mapError (fun msg => s!"active: {msg}")
      let mut out : List (String × ScopeKey String) := []
      for item in arr do
        checkAllowedKeys item ["lease_id", "scope"]
        let lid ← getNonEmptyStr item "lease_id"
        let scope ← parseScope (← getRequired item "scope")
        out := (lid, scope) :: out
      return .reconcile out.reverse
  | "proxy_get" =>
      checkAllowedKeys j ["action", "scope", "start", "end", "auth_header", "started_at", "upstream_auth", "upstream_data"]
      let scope ← parseScope (← getRequired j "scope")
      let startByte ← getNat j "start"
      let endByte ← getNat j "end"
      let auth := authTagOf (← getStr j "auth_header")
      let startedAt ← getNat j "started_at"
      let upstreamAuth ← getBool j "upstream_auth"
      let upstreamData ← getByteListOpt j "upstream_data"
      return .proxyGet scope startByte endByte auth startedAt upstreamAuth upstreamData
  | "tick" =>
      checkAllowedKeys j ["action", "dt"]
      return .tick (← getNat j "dt")
  | _ => .error s!"unknown action {kind}"

private def evalQuery (j : Json) : Except String Json := do
  let op ← getNonEmptyStr j "op"
  match op with
  | "is_google_registry" =>
      checkAllowedKeys j ["op", "host"]
      let h ← getStr j "host"
      return Json.mkObj [("valid", .bool (isGoogleRegistry h))]
  | "parse_host" =>
      checkAllowedKeys j ["op", "host"]
      let h ← getStr j "host"
      match normalizeHostPort h with
      | some norm => return Json.mkObj [("valid", .bool true), ("normalized", .str norm)]
      | none => return Json.mkObj [("valid", .bool false), ("normalized", .str "")]
  | "is_valid_repo" =>
      checkAllowedKeys j ["op", "repo"]
      let r ← getStr j "repo"
      return Json.mkObj [("valid", .bool (isValidOCIRepoPath r))]
  | "is_valid_tag" =>
      checkAllowedKeys j ["op", "tag"]
      let t ← getStr j "tag"
      return Json.mkObj [("valid", .bool (isValidOCITag t))]
  | "parse_image_ref" =>
      checkAllowedKeys j ["op", "ref"]
      let r ← getStr j "ref"
      match parseImageRef r with
      | some p =>
          return Json.mkObj
            [ ("valid", .bool true)
            , ("host", .str p.hostStr)
            , ("repo", .str (String.ofList p.repo))
            , ("reference", .str (String.ofList p.reference))
            , ("digest_hex", .str ((p.digestHex.map String.ofList).getD "")) ]
      | none =>
          return Json.mkObj
            [ ("valid", .bool false)
            , ("host", .str "")
            , ("repo", .str "")
            , ("reference", .str "")
            , ("digest_hex", .str "") ]
  | "parse_byte_range" =>
      checkAllowedKeys j ["op", "range", "max_len"]
      let rng ← getStr j "range"
      let maxLen ← getNat j "max_len"
      match parseByteRange rng maxLen with
      | some (s, e) =>
          return Json.mkObj
            [ ("valid", .bool true)
            , ("start", Lean.toJson s)
            , ("end", Lean.toJson e) ]
      | none =>
          return Json.mkObj
            [ ("valid", .bool false)
            , ("start", Lean.toJson (0 : Nat))
            , ("end", Lean.toJson (0 : Nat)) ]
  | "scope_key_eq" =>
      checkAllowedKeys j ["op", "a", "b"]
      let a ← parseScope (← getRequired j "a")
      let b ← parseScope (← getRequired j "b")
      let sameKey := decide (a = b)
      let sameEsc := decide (
        encodeEscaped [a.host.toList, a.repo.toList, a.digest.toList] =
          encodeEscaped [b.host.toList, b.repo.toList, b.digest.toList])
      return Json.mkObj [("equal", .bool sameKey), ("escaped_equal", .bool sameEsc)]
  | "auth_tag_eq" =>
      checkAllowedKeys j ["op", "a", "b"]
      let a := authTagOf (← getStr j "a")
      let b := authTagOf (← getStr j "b")
      return Json.mkObj
        [ ("equal", .bool (decide (a = b)))
        , ("a_anon", .bool a.isAnon)
        , ("b_anon", .bool b.isAnon) ]
  | "server_addr_matches" =>
      checkAllowedKeys j ["op", "server_address", "target_host"]
      let sa ← getStr j "server_address"
      let tgt ← getStr j "target_host"
      return Json.mkObj [("matches", .bool (serverAddrMatchesStr sa tgt))]
  | "classify_ipv4" =>
      checkAllowedKeys j ["op", "a", "b", "c", "d"]
      let a ← getNat j "a"
      let b ← getNat j "b"
      let c ← getNat j "c"
      let d ← getNat j "d"
      return Json.mkObj [("ip_class", .str (ipClassName (classifyIPv4 a b c d)))]
  | "eval_redirect" =>
      checkAllowedKeys j ["op", "allow_http", "allowed_hosts", "max_hops", "src", "dst", "dst_ip", "hop_count", "server_address", "headers"]
      let pol : RedirectPolicy String :=
        { allowHTTP := ← getBool j "allow_http"
        , allowedHosts := ← getStrList j "allowed_hosts"
        , maxHops := ← getNat j "max_hops" }
      let src ← parseOrigin (← getRequired j "src")
      let dst ← parseOrigin (← getRequired j "dst")
      let dstIP ← parseIPClass "dst_ip" (← getNonEmptyStr j "dst_ip")
      let hopCount ← getNat j "hop_count"
      let sa ← getNonEmptyStrOpt j "server_address"
      let hdrArr ← (← getRequired j "headers").getArr?.mapError (fun msg => s!"headers: {msg}")
      let mut hdrs : List (Header String) := []
      for item in hdrArr do
        hdrs := (← parseHeader item) :: hdrs
      let hdrList := hdrs.reverse
      let dec := evalRedirect pol src dst dstIP hopCount
      let fwd := (forwardHeadersOnRedirect pol src dst dstIP hopCount sa hdrList).getD []
      return Json.mkObj
        [ ("decision", .str dec.name)
        , ("forwarded", .arr (fwd.map headerToJson).toArray) ]
  | "run_trace" =>
      checkAllowedKeys j ["op", "window_size", "auth_ttl", "actions", "query_scopes"]
      let params : CacheParams :=
        { windowSize := ← getNat j "window_size"
        , authTTL := ← getNat j "auth_ttl" }
      let arr ← (← getRequired j "actions").getArr?.mapError (fun msg => s!"actions: {msg}")
      if arr.isEmpty then
        throw "actions: must not be empty"
      let mut qScopes : List (ScopeKey String) := []
      match j.getObjVal? "query_scopes" with
      | .error _ => pure ()
      | .ok .null => throw "query_scopes: must not be null"
      | .ok v =>
          let qArr ← v.getArr?.mapError (fun msg => s!"query_scopes: {msg}")
          for item in qArr do
            qScopes := (← parseScope item) :: qScopes
          qScopes := qScopes.reverse
      let mut s := initState String
      let mut outs : List Json := []
      for item in arr do
        let act ← parseTraceAction item
        let (out, s') := step params s act
        if !checkStateInv params s' then
          throw "internal invariant violation in checkStateInv"
        s := s'
        outs := outcomeToJson out :: outs
      let authJson := qScopes.map fun sc =>
        Json.arr ((authForScope s sc).map fun (lid, c) =>
          Json.mkObj [("lease_id", .str lid), ("cred", .str c)]).toArray
      return Json.mkObj
        [ ("inv_ok", .bool (checkStateInv params s))
        , ("outcomes", .arr outs.reverse.toArray)
        , ("scope_auth", .arr authJson.toArray) ]
  | _ => .error s!"unknown op {op}"

private def isBlankLine (s : String) : Bool :=
  s.toList.all Char.isWhitespace

/-- Run the NDJSON oracle for `trace_check imagecache <file.ndjson>`. -/
def runOracle (args : List String) : IO UInt32 := do
  let path ← match args with
    | [p] =>
        if p.isEmpty then
          IO.eprintln "usage: trace_check imagecache <queries.ndjson>"
          return 2
        else if p.startsWith "-" then
          IO.eprintln s!"trace_check imagecache: unknown flag {p}"
          return 2
        else
          pure p
    | _ =>
        IO.eprintln "usage: trace_check imagecache <queries.ndjson>"
        return 2
  let lines ← try
      IO.FS.lines path
    catch e =>
      IO.eprintln s!"trace_check imagecache: reading {path}: {e}"
      return 1
  let mut lineNo : Nat := 0
  let mut out : Array String := #[]
  for raw in lines do
    lineNo := lineNo + 1
    if isBlankLine raw then
      continue
    match Json.parse raw >>= evalQuery with
    | .error msg =>
        IO.eprintln s!"{path}:{lineNo}: {msg}"
        return 1
    | .ok res =>
        out := out.push res.compress
  if out.isEmpty then
    IO.eprintln s!"{path}: empty query file"
    return 1
  IO.print (String.intercalate "\n" out.toList ++ "\n")
  return 0

/-! ## Deterministic golden conformance table -/

private def digestA : String :=
  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

private def digestA63 : String :=
  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

private def digestB : String :=
  "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

private def scopeKeyPairs : List (ScopeKey String × ScopeKey String) :=
  [ (⟨"gcr.io", "team-a/app", digestA⟩, ⟨"gcr.io", "team-a/app", digestA⟩)
  , (⟨"gcr.io", "team-a/app", digestA⟩, ⟨"gcr.io", "team-b/app", digestA⟩)
  , (⟨"gcr.io", "team-a/app", digestA⟩, ⟨"us.gcr.io", "team-a/app", digestA⟩)
  , (⟨"gcr.io", "team-a/app", digestA⟩, ⟨"gcr.io", "team-a/app", digestB⟩)
  , (⟨"gcr.io", "team-a/app", digestA⟩, ⟨"gcr.io:443", "team-a/app", digestA⟩)
  , (⟨"a", "bc", digestA⟩, ⟨"ab", "c", digestA⟩)
  , (⟨"a", "b/c", digestA⟩, ⟨"a/b", "c", digestA⟩)
  , (⟨"a|b", "c", digestA⟩, ⟨"a", "b|c", digestA⟩)
  , (⟨"", "0", digestA⟩, ⟨"0", "", digestA⟩)
  , (⟨"us-central1-docker.pkg.dev", "proj/repo/img", digestA⟩,
     ⟨"us-central1-docker.pkg.dev", "proj/repo/img", digestA⟩)
  , (⟨"us-central1-docker.pkg.dev", "proj/repo/img", digestA⟩,
     ⟨"us-east1-docker.pkg.dev", "proj/repo/img", digestA⟩) ]

private def scopeToJson (s : ScopeKey String) : Json :=
  Json.mkObj [("host", .str s.host), ("repo", .str s.repo), ("digest", .str s.digest)]

private def scopeKeyCasesJson : List Json :=
  scopeKeyPairs.map fun (a, b) =>
    Json.mkObj
      [ ("a", scopeToJson a)
      , ("b", scopeToJson b)
      , ("equal", .bool (decide (a = b))) ]

private def authTagPairs : List (String × String) :=
  [ ("", "")
  , ("", "anon")
  , ("", "Bearer tok-a")
  , ("", " ")
  , ("Bearer tok-a", "Bearer tok-a")
  , ("Bearer tok-a", "Bearer tok-b")
  , ("Bearer tok-a", "Basic tok-a")
  , ("Bearer tok-a", "bearer tok-a")
  , ("Basic dXNlcjpwYXNz", "Basic dXNlcjpwYXNz")
  , ("anon", "anon") ]

private def authTagCasesJson : List Json :=
  authTagPairs.map fun (a, b) =>
    let ta := authTagOf a
    let tb := authTagOf b
    Json.mkObj
      [ ("a", .str a)
      , ("b", .str b)
      , ("equal", .bool (decide (ta = tb)))
      , ("a_anon", .bool ta.isAnon)
      , ("b_anon", .bool tb.isAnon) ]

private def googleRegistryInputs : List String :=
  [ "gcr.io"
  , "GCR.IO"
  , "gcr.io:1"
  , "gcr.io:443"
  , "gcr.io:8443"
  , "gcr.io:65535"
  , "us.gcr.io"
  , "US.GCR.IO:443"
  , "eu.gcr.io"
  , "asia.gcr.io"
  , "us.pkg.dev"
  , "us-docker.pkg.dev"
  , "us-central1-docker.pkg.dev"
  , "us-central1-docker.pkg.dev:443"
  , "US-CENTRAL1-DOCKER.PKG.DEV:8443"
  , "pkg.dev"
  , "PKG.DEV"
  , "pkg.dev:443"
  , ".gcr.io"
  , ".pkg.dev"
  , "gcr.io."
  , "us.pkg.dev."
  , "evilgcr.io"
  , "evilpkg.dev"
  , "gcr.io.example.com"
  , "pkg.dev.example.com"
  , "gcr.io:0"
  , "gcr.io:65536"
  , "gcr.io:99999"
  , "gcr.io:abc"
  , "gcr.io:-1"
  , "https://gcr.io"
  , "user@gcr.io"
  , "gcr.io/v2"
  , "gcr.io?a=1"
  , "gcr.io#frag"
  , "bad host"
  , "a\nb"
  , ":443"
  , "registry.example.com"
  , "127.0.0.1:5000"
  , "[::1]"
  , "" ]

private def googleRegistryCasesJson : List Json :=
  googleRegistryInputs.map fun h =>
    Json.mkObj [("host", .str h), ("valid", .bool (isGoogleRegistry h))]

private def hostInputs : List String :=
  [ "gcr.io"
  , "gcr.io:443"
  , "us-central1-docker.pkg.dev"
  , "registry.example.com:1"
  , "registry.example.com:65535"
  , "127.0.0.1:5000"
  , "localhost:5000"
  , ""
  , ":443"
  , "registry.example.com:0"
  , "registry.example.com:65536"
  , "registry.example.com:abc"
  , "https://registry.example.com"
  , "user@registry.example.com"
  , "registry.example.com/v2"
  , "registry.example.com?x=1"
  , "registry.example.com#x"
  , "a|b"
  , "a b"
  , "a\nb"
  , "a\rb"
  , "a\\b" ]

private def hostCasesJson : List Json :=
  hostInputs.map fun h =>
    match normalizeHostPort h with
    | some norm =>
        Json.mkObj [("host", .str h), ("valid", .bool true), ("normalized", .str norm)]
    | none =>
        Json.mkObj [("host", .str h), ("valid", .bool false), ("normalized", .str "")]

private def repoInputs : List String :=
  [ "app"
  , "library/alpine"
  , "proj/repo/agent"
  , "team-a/sub_1/img__2/v1.0"
  , "a--b/c.d/e0"
  , "0/1/2"
  , ""
  , "/"
  , "/app"
  , "app/"
  , "a//b"
  , "."
  , ".."
  , "a/./b"
  , "a/../b"
  , "a/.."
  , "a?b"
  , "a#b"
  , "a@b"
  , "a\\b"
  , "a b"
  , "a\tb"
  , "a\nb"
  , "a\rb" ]

private def repoCasesJson : List Json :=
  repoInputs.map fun r =>
    Json.mkObj [("repo", .str r), ("valid", .bool (isValidOCIRepoPath r))]

private def tagInputs : List String :=
  [ "latest"
  , "v1"
  , "v1.2.3"
  , "V2_0-alpha.1"
  , "_build-42.rc1"
  , "0"
  , "a"
  , ""
  , "a/b"
  , "a?b"
  , "a#b"
  , "a@b"
  , "a\\b"
  , "a b"
  , "a\tb"
  , "a\nb"
  , "a\rb" ]

private def tagCasesJson : List Json :=
  tagInputs.map fun t =>
    Json.mkObj [("tag", .str t), ("valid", .bool (isValidOCITag t))]

private def imageRefInputs : List String :=
  [ "gcr.io/proj/app"
  , "gcr.io/proj/app:v1.2.3"
  , "gcr.io/proj/app:_build-42.rc1"
  , "gcr.io:443/proj/app:latest"
  , "us-central1-docker.pkg.dev/proj/repo/agent@sha256:" ++ digestA
  , "us-central1-docker.pkg.dev/proj/repo/agent:v1@sha256:" ++ digestB
  , "registry.example.com:5000/team-a/sub_1/img__2:V2_0-alpha.1"
  , "127.0.0.1:5000/a/b:0"
  , ""
  , "noslash"
  , "/proj/app:v1"
  , "gcr.io/"
  , "gcr.io/proj/app:"
  , "gcr.io/proj/app:a/b"
  , "gcr.io/proj/app:a?b"
  , "gcr.io/proj/app:a#b"
  , "gcr.io/proj/app:a b"
  , "gcr.io/proj/app:a\rb"
  , "gcr.io/proj/../app:v1"
  , "gcr.io/proj//app:v1"
  , "gcr.io/proj/../app@sha256:" ++ digestA
  , "gcr.io/proj/./app@sha256:" ++ digestA
  , "gcr.io/@sha256:" ++ digestA
  , "gcr.io/proj/app@sha256:short"
  , "gcr.io/proj/app@sha256:" ++ digestA63
  , "gcr.io/proj/app@sha256:" ++ digestA ++ "a"
  , "gcr.io/proj/app@sha256:" ++ digestA63 ++ "g"
  , "gcr.io/proj/app@sha256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
  , "gcr.io/proj/app@sha512:" ++ digestA
  , ":443/proj/app:v1"
  , "gcr.io:0/proj/app:v1"
  , "gcr.io:65536/proj/app:v1"
  , "user@gcr.io/proj/app:v1" ]

private def imageRefCasesJson : List Json :=
  imageRefInputs.map fun r =>
    match parseImageRef r with
    | some p =>
        Json.mkObj
          [ ("ref", .str r)
          , ("valid", .bool true)
          , ("host", .str p.hostStr)
          , ("repo", .str (String.ofList p.repo))
          , ("reference", .str (String.ofList p.reference))
          , ("digest_hex", .str ((p.digestHex.map String.ofList).getD "")) ]
    | none =>
        Json.mkObj
          [ ("ref", .str r)
          , ("valid", .bool false)
          , ("host", .str "")
          , ("repo", .str "")
          , ("reference", .str "")
          , ("digest_hex", .str "") ]

private def byteRangeInputs : List (String × Nat) :=
  [ ("bytes=0-0", 1)
  , ("bytes=0-0", 0)
  , ("bytes=0-9", 10)
  , ("bytes=0-10", 10)
  , ("bytes=100-199", 100)
  , ("bytes=100-200", 100)
  , ("bytes=00-05", 10)
  , ("bytes=18446744073709551615-18446744073709551615", 1)
  , ("bytes=18446744073709551614-18446744073709551615", 2)
  , ("bytes=18446744073709551614-18446744073709551615", 1)
  , ("bytes=0-18446744073709551615", 1)
  , ("bytes=0-18446744073709551615", 18446744073709551615)
  , ("bytes=18446744073709551616-18446744073709551616", 1)
  , ("bytes=10-5", 100)
  , ("bytes=0-", 100)
  , ("bytes=-5", 100)
  , ("bytes=0-1,2-3", 100)
  , ("bytes=0-1-2", 100)
  , ("bytes=+0-5", 100)
  , ("bytes=a-b", 100)
  , ("items=0-5", 100)
  , ("", 100) ]

private def byteRangeCasesJson : List Json :=
  byteRangeInputs.map fun (rng, maxLen) =>
    match parseByteRange rng maxLen with
    | some (s, e) =>
        Json.mkObj
          [ ("range", .str rng)
          , ("max_len", Lean.toJson maxLen)
          , ("valid", .bool true)
          , ("start", Lean.toJson s)
          , ("end", Lean.toJson e) ]
    | none =>
        Json.mkObj
          [ ("range", .str rng)
          , ("max_len", Lean.toJson maxLen)
          , ("valid", .bool false)
          , ("start", Lean.toJson (0 : Nat))
          , ("end", Lean.toJson (0 : Nat)) ]

private def renderArray (items : List Json) : String :=
  match items with
  | [] => "[]"
  | _ => "[\n" ++ String.intercalate ",\n" (items.map fun j => "    " ++ j.compress) ++ "\n  ]"

/-- Render the deterministic JSON conformance table for `ImageCacheModel`. -/
def renderTable : String :=
  String.intercalate "\n"
    [ "{"
    , "  \"schema_version\": 1,"
    , "  \"scope_key_cases\": " ++ renderArray scopeKeyCasesJson ++ ","
    , "  \"auth_tag_cases\": " ++ renderArray authTagCasesJson ++ ","
    , "  \"google_registry_cases\": " ++ renderArray googleRegistryCasesJson ++ ","
    , "  \"host_cases\": " ++ renderArray hostCasesJson ++ ","
    , "  \"repo_cases\": " ++ renderArray repoCasesJson ++ ","
    , "  \"tag_cases\": " ++ renderArray tagCasesJson ++ ","
    , "  \"image_ref_cases\": " ++ renderArray imageRefCasesJson ++ ","
    , "  \"byte_range_cases\": " ++ renderArray byteRangeCasesJson
    , "}"
    , "" ]

end Cli.ImageCache
