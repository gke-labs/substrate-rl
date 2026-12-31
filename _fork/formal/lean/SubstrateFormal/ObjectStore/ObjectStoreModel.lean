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
# Object-store credential downscoping model

FORK-ONLY(substrate-rl): executable, zero-dependency Lean 4 model of the target
object-store credential downscoping contract across:

- `internal/resources` (`TransferStates`, `IsValidResourceName`,
  `ValidateSnapshotLocation`, `ParseSnapshotURI`, `SnapshotOwner.Prefix`,
  `GCSResourceName`),
- `internal/objectstore` (`BucketPrefix`),
- `internal/objectstoreplugin/actorscope` (`FromActor`),
- `internal/objectstoreplugin/gcsboundary` (`FromGrants`, CEL single-quoted
  literal escaping, and a `resource.name.startsWith('...')` parser/evaluator),
- `internal/actoridjwt` (`Kind`, `WireClaims.Substrate`),
- `internal/oidcjwt` (`Verifier.Verify` claim, audience, algorithm, and
  clock-skew checks at one-second integer resolution),
- `internal/objectstoreplugin/actorlookup` (`Lookup.Actor` UID check),
- `internal/objectstoreplugin/actorauthz` (`Authorizer.Authorize`,
  `actorStillOnNode`),
- `pkg/objectstore/actorauthz` (`MaxJWTSize`, `Authorizer.Authorize`,
  `toGrants`, and the `Decision.Expiry` bound).

Scope and contract notes:
- `parseSnapshotURI` models canonical unescaped URIs (no percent-encoding or
  ASCII control characters).
- `fromActor` requires a `SNAPSHOT_OWNER_TAG` generation to carry a
  `tags`-kind snapshot URI.
- `escapeCel` follows the CEL single-quoted string literal grammar
  (`' (ESC_SEQ | ~('\\' | '\'' | '\n' | '\r'))* '`), escaping `\`, `'`, `\n`,
  and `\r` over Unicode scalar values (`Char`).
- `verifyToken` checks `exp`, `nbf`, and `iat` as unbounded integers at
  one-second resolution, and `capExpiry` models the `Decision.Expiry` upper
  bound on an issued credential.
- Cryptographic signature verification, TLS, JWKS fetching, STS transport, and
  token caching are outside this model.
-/

namespace SubstrateFormal.ObjectStore

/-! ## Constants -/

def audience : String := "objectstore-plugin.ate.dev"
def maxJWTSize : Nat := 8192
def permittedSkewSec : Int := 300
def maxRules : Nat := 10
def maxResourceNameLen : Nat := 63
def maxGCSResourceName : Nat := 512

def roleObjectViewer : String := "inRole:roles/storage.objectViewer"
def roleObjectAdmin : String := "inRole:roles/storage.objectAdmin"

def atespacesSeg : String := "atespaces"
def snapshotsSeg : String := "snapshots"
def actorsSeg : String := "actors"
def tagsSeg : String := "tags"

def gcsResourceHost : String := "//storage.googleapis.com/projects/_/buckets/"
def gcsBucketHead : String := "projects/_/buckets/"
def gcsObjectsMid : String := "/objects/"
def celCallHead : String := "resource.name.startsWith("
def celStartsWithHead : String := "resource.name.startsWith('"
def celStartsWithTail : String := "')"

def supportedAlgs : List String :=
  ["RS256", "RS384", "RS512", "ES256", "ES384", "ES512"]

def isSupportedAlg (alg : String) : Bool :=
  supportedAlgs.contains alg

/-! ## Enumerations -/

inductive Access where
  | readOnly
  | readWrite
  | unknown
  deriving DecidableEq, Repr

def Access.name : Access → String
  | .readOnly => "ro"
  | .readWrite => "rw"
  | .unknown => "unknown"

def Access.rank : Access → Nat
  | .unknown => 0
  | .readOnly => 1
  | .readWrite => 2

def Access.role? : Access → Option String
  | .readOnly => some roleObjectViewer
  | .readWrite => some roleObjectAdmin
  | .unknown => none

inductive OwnerKind where
  | actors
  | tags
  deriving DecidableEq, Repr

def OwnerKind.segment : OwnerKind → String
  | .actors => actorsSeg
  | .tags => tagsSeg

inductive ProtoSnapshotOwner where
  | unspecified
  | actor
  | tag
  | unknown
  deriving DecidableEq, Repr

def ProtoSnapshotOwner.name : ProtoSnapshotOwner → String
  | .unspecified => "SNAPSHOT_OWNER_UNSPECIFIED"
  | .actor => "SNAPSHOT_OWNER_ACTOR"
  | .tag => "SNAPSHOT_OWNER_TAG"
  | .unknown => "SNAPSHOT_OWNER_UNKNOWN"

def allProtoSnapshotOwners : List ProtoSnapshotOwner :=
  [.unspecified, .actor, .tag]

inductive SnapshotStorageState where
  | unspecified
  | pending
  | completed
  deriving DecidableEq, Repr

def SnapshotStorageState.name : SnapshotStorageState → String
  | .unspecified => "SNAPSHOT_STORAGE_STATE_UNSPECIFIED"
  | .pending => "SNAPSHOT_STORAGE_STATE_PENDING"
  | .completed => "SNAPSHOT_STORAGE_STATE_COMPLETED"

def allSnapshotStorageStates : List SnapshotStorageState :=
  [.unspecified, .pending, .completed]

inductive ActorState where
  | unspecified
  | resuming
  | running
  | suspending
  | suspended
  | crashed
  | deleting
  | reverting
  deriving DecidableEq, Repr

def ActorState.name : ActorState → String
  | .unspecified => "ACTOR_STATE_UNSPECIFIED"
  | .resuming => "ACTOR_STATE_RESUMING"
  | .running => "ACTOR_STATE_RUNNING"
  | .suspending => "ACTOR_STATE_SUSPENDING"
  | .suspended => "ACTOR_STATE_SUSPENDED"
  | .crashed => "ACTOR_STATE_CRASHED"
  | .deleting => "ACTOR_STATE_DELETING"
  | .reverting => "ACTOR_STATE_REVERTING"

def allActorStates : List ActorState :=
  [ .unspecified, .resuming, .running, .suspending
  , .suspended, .crashed, .deleting, .reverting ]

def transferStates : List ActorState :=
  [.resuming, .running, .suspending, .suspended]

def isTransferState (st : ActorState) : Bool :=
  transferStates.contains st

inductive TokenKind where
  | unspecified
  | actor
  | workerForActor
  deriving DecidableEq, Repr

def TokenKind.name : TokenKind → String
  | .unspecified => "unspecified"
  | .actor => "actor"
  | .workerForActor => "worker-for-actor"

inductive StatusCode where
  | ok
  | invalidArgument
  | unauthenticated
  | permissionDenied
  | notFound
  | failedPrecondition
  | unavailable
  | internal
  | canceled
  | deadlineExceeded
  deriving DecidableEq, Repr

def StatusCode.name : StatusCode → String
  | .ok => "OK"
  | .invalidArgument => "InvalidArgument"
  | .unauthenticated => "Unauthenticated"
  | .permissionDenied => "PermissionDenied"
  | .notFound => "NotFound"
  | .failedPrecondition => "FailedPrecondition"
  | .unavailable => "Unavailable"
  | .internal => "Internal"
  | .canceled => "Canceled"
  | .deadlineExceeded => "DeadlineExceeded"

inductive CtxErr where
  | none
  | canceled
  | deadlineExceeded
  deriving DecidableEq, Repr

def CtxErr.name : CtxErr → String
  | .none => "none"
  | .canceled => "canceled"
  | .deadlineExceeded => "deadline_exceeded"

inductive ScopeErr where
  | invalidURI
  | invalidOwner
  | ownerKindMismatch
  | unknownOwner
  deriving DecidableEq, Repr

def ScopeErr.name : ScopeErr → String
  | .invalidURI => "invalid_uri"
  | .invalidOwner => "invalid_owner"
  | .ownerKindMismatch => "owner_kind_mismatch"
  | .unknownOwner => "unknown_owner"

inductive BoundaryErr where
  | ruleCountOutOfRange
  | notGCSScheme
  | emptyPfx
  | missingBucket
  | unknownAccess
  deriving DecidableEq, Repr

def BoundaryErr.name : BoundaryErr → String
  | .ruleCountOutOfRange => "rule_count_out_of_range"
  | .notGCSScheme => "not_gcs_scheme"
  | .emptyPfx => "empty_prefix"
  | .missingBucket => "missing_bucket"
  | .unknownAccess => "unknown_access"

inductive VerifyErr where
  | invalid
  | keysUnavailable
  deriving DecidableEq, Repr

/-! ## Character and segment helpers -/

def isAsciiLower (c : Char) : Bool :=
  'a' ≤ c && c ≤ 'z'

def isAsciiUpper (c : Char) : Bool :=
  'A' ≤ c && c ≤ 'Z'

def isAsciiDigit (c : Char) : Bool :=
  '0' ≤ c && c ≤ '9'

def isAsciiLowerAlnum (c : Char) : Bool :=
  isAsciiLower c || isAsciiDigit c

def isDNS1123Char (c : Char) : Bool :=
  isAsciiLowerAlnum c || c == '-'

def isLocSegChar (c : Char) : Bool :=
  isAsciiUpper c || isAsciiLower c || isAsciiDigit c || c == '_' || c == '-'

def isBucketChar (c : Char) : Bool :=
  isAsciiLowerAlnum c || c == '.' || c == '_' || c == '-'

def isSchemeChar (c : Char) : Bool :=
  isAsciiUpper c || isAsciiLower c || isAsciiDigit c || c == '+' || c == '-' || c == '.'

def isAsciiControl (c : Char) : Bool :=
  c.toNat < 32 || c.toNat == 127

def asciiLowerChar (c : Char) : Char :=
  if isAsciiUpper c then Char.ofNat (c.toNat + 32) else c

def asciiLower (s : String) : String :=
  String.ofList (s.toList.map asciiLowerChar)

def isAtespacesFold (s : String) : Bool :=
  asciiLower s == atespacesSeg

def noSlashChars (cs : List Char) : Bool :=
  cs.all (fun c => c != '/')

def isValidResourceNameChars (cs : List Char) : Bool :=
  match cs with
  | [] => false
  | first :: _ =>
      cs.length ≤ maxResourceNameLen
        && isAsciiLowerAlnum first
        && (match cs.getLast? with | some last => isAsciiLowerAlnum last | none => false)
        && cs.all isDNS1123Char

def isValidResourceName (s : String) : Bool :=
  isValidResourceNameChars s.toList

def isValidLocationSeg (s : String) : Bool :=
  !s.isEmpty && s.toList.all isLocSegChar && !isAtespacesFold s

def isValidBucket (b : String) : Bool :=
  !b.isEmpty && b != "." && b != ".." && b.toList.all isBucketChar

def isValidSchemeChars (cs : List Char) : Bool :=
  match cs with
  | [] => false
  | first :: rest => (isAsciiLower first || isAsciiUpper first) && rest.all isSchemeChar

def isDotOrSpaceOnly (cs : List Char) : Bool :=
  !cs.isEmpty && cs.all (fun c => c == '.' || c == ' ')

def isHostSafeChar (c : Char) : Bool :=
  c != '/' && c != '@' && c != '\\' && c != '?' && c != '#' && c != '%'
    && c != ' ' && !isAsciiControl c

def isPathSafeChar (c : Char) : Bool :=
  c != '\\' && c != '?' && c != '#' && c != '%' && !isAsciiControl c

/-- Split a character list on every occurrence of `sep`, always returning at
    least one segment (matching Go's `strings.Split`). -/
def splitOnChar (sep : Char) : List Char → List (List Char)
  | [] => [[]]
  | c :: cs =>
      if c == sep then
        [] :: splitOnChar sep cs
      else
        match splitOnChar sep cs with
        | [] => [[c]]
        | h :: t => (c :: h) :: t

/-- Join segments with a trailing `'/'` after every segment. -/
def concatSlashChars : List (List Char) → List Char
  | [] => []
  | s :: rest => s ++ '/' :: concatSlashChars rest

/-- Join segments with `'/'` between adjacent segments (no trailing `'/'`). -/
def joinSlashChars : List (List Char) → List Char
  | [] => []
  | [s] => s
  | s :: rest => s ++ '/' :: joinSlashChars rest

def joinSlash (segs : List String) : String :=
  String.ofList (joinSlashChars (segs.map String.toList))

/-- Split on the first `':'` before any `'/'`, returning `(scheme, rest)` when
    `rest` starts with `"//"`. Also accepts a scheme-relative `"//..."` URI. -/
def splitSchemePrefix : List Char → Option (List Char × List Char)
  | '/' :: '/' :: rest => some ([], rest)
  | cs =>
      let rec go : List Char → Option (List Char × List Char)
        | [] => none
        | ':' :: '/' :: '/' :: rest => some ([], rest)
        | ':' :: _ => none
        | '/' :: _ => none
        | c :: rest =>
            match go rest with
            | some (sch, tail) => some (c :: sch, tail)
            | none => none
      match go cs with
      | some (sch, tail) =>
          if isValidSchemeChars sch then some (sch.map asciiLowerChar, tail) else none
      | none => none

/-- Split `authority/path` at the first `'/'`, returning `(host, pathAfterSlash)`. -/
def splitFirstSlash : List Char → Option (List Char × List Char)
  | [] => none
  | '/' :: rest => some ([], rest)
  | c :: rest =>
      match splitFirstSlash rest with
      | some (h, t) => some (c :: h, t)
      | none => none

def dropTrailingEmpty : List (List Char) → List (List Char)
  | [] => []
  | [[]] => []
  | [s] => [s]
  | s :: rest => s :: dropTrailingEmpty rest

/-! ## Locations, owners, storage prefixes, and snapshot URIs -/

structure Location where
  scheme : String
  bucket : String
  segs : List String
  deriving DecidableEq, Repr

/-- `isNonNestedLocation` is the minimal structural invariant for cross-location
    disjointness: a non-empty slash-free bucket and slash-free path segments,
    none equal to `"atespaces"`. -/
def isNonNestedLocation (loc : Location) : Bool :=
  !loc.bucket.isEmpty
    && noSlashChars loc.bucket.toList
    && loc.segs.all (fun s => noSlashChars s.toList && s != atespacesSeg)

/-- `isValidLocation` models `resources.ValidateSnapshotLocation` together with
    a valid bucket name (`[a-z0-9._-]+`, excluding `.` and `..`). -/
def isValidLocation (loc : Location) : Bool :=
  isValidBucket loc.bucket && loc.segs.all isValidLocationSeg

structure SnapshotOwner where
  kind : OwnerKind
  atespace : String
  id : String
  deriving DecidableEq, Repr

def actorOwner (atespace actorUID : String) : SnapshotOwner :=
  { kind := .actors, atespace := atespace, id := actorUID }

def tagOwner (atespace tagUID : String) : SnapshotOwner :=
  { kind := .tags, atespace := atespace, id := tagUID }

def SnapshotOwner.isValid (o : SnapshotOwner) : Bool :=
  isValidResourceName o.atespace && isValidResourceName o.id

def ownerSegs (loc : Location) (o : SnapshotOwner) : List String :=
  loc.segs ++ [atespacesSeg, o.atespace, o.kind.segment, o.id]

def ownerPathNoSlash (loc : Location) (o : SnapshotOwner) : String :=
  joinSlash (ownerSegs loc o)

def ownerObjPath (loc : Location) (o : SnapshotOwner) : String :=
  ownerPathNoSlash loc o ++ "/"

def ownerObjPathChars (loc : Location) (o : SnapshotOwner) : List Char :=
  concatSlashChars ((ownerSegs loc o).map String.toList)

/-- A storage prefix with decoded `path` (no leading `'/'`). `uri` writes
    `<scheme>://<bucket>/<path>` (or `//<bucket>/<path>` for an empty scheme). -/
structure StoragePfx where
  scheme : String
  bucket : String
  path : String
  deriving DecidableEq, Repr

def StoragePfx.isZero (p : StoragePfx) : Bool :=
  p.scheme.isEmpty && p.bucket.isEmpty && p.path.isEmpty

def StoragePfx.uri (p : StoragePfx) : String :=
  if p.isZero then
    ""
  else if p.scheme.isEmpty then
    "//" ++ p.bucket ++ "/" ++ p.path
  else
    p.scheme ++ "://" ++ p.bucket ++ "/" ++ p.path

def StoragePfx.publicURI (p : StoragePfx) : String :=
  p.uri ++ "/"

def StoragePfx.objPath (p : StoragePfx) : String :=
  p.path ++ "/"

def mkOwnerPfx (loc : Location) (o : SnapshotOwner) : StoragePfx :=
  { scheme := loc.scheme, bucket := loc.bucket, path := ownerPathNoSlash loc o }

def ownerPfx (loc : Location) (o : SnapshotOwner) : Except ScopeErr StoragePfx :=
  if !o.isValid then
    .error .invalidOwner
  else if loc.bucket.isEmpty then
    .error .invalidURI
  else
    .ok (mkOwnerPfx loc o)

structure SnapshotURI where
  loc : Location
  owner : SnapshotOwner
  snapName : String
  deriving DecidableEq, Repr

def SnapshotURI.ownerPfx (u : SnapshotURI) : StoragePfx :=
  mkOwnerPfx u.loc u.owner

def renderSnapshotURI (u : SnapshotURI) : String :=
  let base := (mkOwnerPfx u.loc u.owner).uri
  match u.owner.kind with
  | .actors => base ++ "/" ++ snapshotsSeg ++ "/" ++ u.snapName
  | .tags => base

/-- Parse a canonical unescaped snapshot URI, matching `resources.ParseSnapshotURI`
    on the two snapshot layouts:
    - `<loc>/atespaces/<atespace>/actors/<uid>/snapshots/<name>`
    - `<loc>/atespaces/<atespace>/tags/<uid>` -/
def parseSnapshotURI (raw : String) : Except ScopeErr SnapshotURI :=
  match splitSchemePrefix raw.toList with
  | none => .error .invalidURI
  | some (sch, afterScheme) =>
      match splitFirstSlash afterScheme with
      | none => .error .invalidURI
      | some (host, pathChars) =>
          if host.isEmpty || !host.all isHostSafeChar || !pathChars.all isPathSafeChar then
            .error .invalidURI
          else
            let rawSegs := dropTrailingEmpty (splitOnChar '/' pathChars)
            if rawSegs.any isDotOrSpaceOnly then
              .error .invalidURI
            else
              let segStrs := rawSegs.map String.ofList
              let mkLoc (revLoc : List String) : Location :=
                { scheme := String.ofList sch
                , bucket := String.ofList host
                , segs := revLoc.reverse.filter (fun s => !s.isEmpty) }
              match segStrs.reverse with
              | snap :: kSnap :: uid :: kKind :: asName :: kRoot :: revLoc =>
                  if kRoot == atespacesSeg && kKind == actorsSeg && kSnap == snapshotsSeg then
                    if isValidResourceName asName && isValidResourceName uid && isValidResourceName snap then
                      .ok { loc := mkLoc revLoc, owner := actorOwner asName uid, snapName := snap }
                    else
                      .error .invalidURI
                  else if kKind == atespacesSeg && kSnap == tagsSeg then
                    if isValidResourceName uid && isValidResourceName snap then
                      .ok { loc := mkLoc (asName :: kRoot :: revLoc)
                          , owner := tagOwner uid snap
                          , snapName := snap }
                    else
                      .error .invalidURI
                  else
                    .error .invalidURI
              | tagId :: kKind :: asName :: kRoot :: revLoc =>
                  if kRoot == atespacesSeg && kKind == tagsSeg then
                    if isValidResourceName asName && isValidResourceName tagId then
                      .ok { loc := mkLoc revLoc, owner := tagOwner asName tagId, snapName := tagId }
                    else
                      .error .invalidURI
                  else
                    .error .invalidURI
              | _ => .error .invalidURI

/-! ## `actorscope`: grant derivation -/

structure Grant where
  pfx : StoragePfx
  access : Access
  deriving DecidableEq, Repr

structure SnapshotGen where
  owner : ProtoSnapshotOwner
  durableState : SnapshotStorageState
  uri : String
  deriving DecidableEq, Repr

structure Actor where
  atespace : String
  name : String
  uid : String
  state : ActorState
  assignedNode : String
  snapshots : List SnapshotGen
  deriving DecidableEq, Repr

def addUniqueGrant (acc : List Grant) (g : Grant) : List Grant :=
  if acc.contains g then acc else acc ++ [g]

/-- `ReadWrite` before `ReadOnly`, then lexicographically by URI. -/
def grantLt (a b : Grant) : Bool :=
  if a.access != b.access then
    decide (b.access.rank < a.access.rank)
  else
    decide (a.pfx.uri < b.pfx.uri)

def insertGrant (g : Grant) : List Grant → List Grant
  | [] => [g]
  | h :: t =>
      if grantLt g h then g :: h :: t else h :: insertGrant g t

def sortGrants : List Grant → List Grant
  | [] => []
  | g :: rest => insertGrant g (sortGrants rest)

def collectGrants (self : SnapshotOwner) (acc : List Grant) :
    List SnapshotGen → Except ScopeErr (List Grant)
  | [] => .ok acc
  | gen :: rest =>
      if gen.uri.isEmpty then
        collectGrants self acc rest
      else
        match parseSnapshotURI gen.uri with
        | .error e => .error e
        | .ok parsed =>
            match ownerPfx parsed.loc self with
            | .error e => .error e
            | .ok own =>
                let acc1 := addUniqueGrant acc { pfx := own, access := .readWrite }
                match gen.owner with
                | .actor => collectGrants self acc1 rest
                | .tag =>
                    if parsed.owner.kind != .tags then
                      .error .ownerKindMismatch
                    else if gen.durableState != .completed then
                      collectGrants self acc1 rest
                    else
                      collectGrants self (addUniqueGrant acc1 { pfx := parsed.ownerPfx, access := .readOnly }) rest
                | .unspecified | .unknown => .error .unknownOwner

def fromActor (a : Actor) : Except ScopeErr (List Grant) :=
  match collectGrants (actorOwner a.atespace a.uid) [] a.snapshots with
  | .error e => .error e
  | .ok gs => .ok (sortGrants gs)

/-- Every parseable durable snapshot URI on `a` sits under a non-nested location. -/
def actorLocationsNonNested (a : Actor) : Prop :=
  ∀ gen ∈ a.snapshots, ∀ u, parseSnapshotURI gen.uri = .ok u → isNonNestedLocation u.loc = true

/-! ## CEL single-quoted string literal escaping, parsing, and evaluation -/

def escapeCelChar (c : Char) : List Char :=
  if c == '\\' then ['\\', '\\']
  else if c == '\'' then ['\\', '\'']
  else if c == '\n' then ['\\', 'n']
  else if c == '\r' then ['\\', 'r']
  else [c]

def escapeCelChars : List Char → List Char
  | [] => []
  | c :: cs => escapeCelChar c ++ escapeCelChars cs

def escapeCel (s : String) : String :=
  String.ofList (escapeCelChars s.toList)

def quoteCelChars (cs : List Char) : List Char :=
  '\'' :: (escapeCelChars cs ++ ['\''])

def quoteCel (s : String) : String :=
  "'" ++ escapeCel s ++ "'"

def unescapeCelSimple (c : Char) : Option Char :=
  if c == '\\' then some '\\'
  else if c == '\'' then some '\''
  else if c == '"' then some '"'
  else if c == 'n' then some '\n'
  else if c == 'r' then some '\r'
  else if c == 't' then some '\t'
  else if c == 'a' then some '\x07'
  else if c == 'b' then some '\x08'
  else if c == 'f' then some '\x0c'
  else if c == 'v' then some '\x0b'
  else if c == '?' then some '?'
  else if c == '`' then some '`'
  else none

/-- Parse the body of a CEL single-quoted string literal up to the first
    unescaped `'`, returning `(decoded, remaining)`. Supports the 12 simple
    `ESC_CHAR_SEQ` escapes in `unescapeCelSimple` and omits `ESC_OCT_SEQ`,
    `ESC_BYTE_SEQ`, and `ESC_UNI_SEQ` (none of which `escapeCel` emits).
    Rejects raw LF, raw CR, unterminated input, and any other escape sequence. -/
def parseCelBody : List Char → Option (List Char × List Char)
  | [] => none
  | '\'' :: rest => some ([], rest)
  | '\n' :: _ => none
  | '\r' :: _ => none
  | '\\' :: [] => none
  | '\\' :: esc :: rest =>
      match unescapeCelSimple esc with
      | none => none
      | some d =>
          match parseCelBody rest with
          | none => none
          | some (dec, rem) => some (d :: dec, rem)
  | c :: rest =>
      match parseCelBody rest with
      | none => none
      | some (dec, rem) => some (c :: dec, rem)

def parseCelLiteralChars : List Char → Option (List Char)
  | '\'' :: rest =>
      match parseCelBody rest with
      | some (dec, []) => some dec
      | _ => none
  | _ => none

def parseCelLiteral (s : String) : Option String :=
  (parseCelLiteralChars s.toList).map String.ofList

def stripHeadChars : List Char → List Char → Option (List Char)
  | [], cs => some cs
  | _ :: _, [] => none
  | h :: hs, c :: cs => if h == c then stripHeadChars hs cs else none

def startsWithExpr (lit : String) : String :=
  celStartsWithHead ++ escapeCel lit ++ celStartsWithTail

def parseCelStartsWithChars (cs : List Char) : Option (List Char) :=
  match stripHeadChars celCallHead.toList cs with
  | some ('\'' :: rest) =>
      match parseCelBody rest with
      | some (dec, [')']) => some dec
      | _ => none
  | _ => none

def parseCelStartsWith (expr : String) : Option String :=
  (parseCelStartsWithChars expr.toList).map String.ofList

def evalCelStartsWith (expr resourceName : String) : Option Bool :=
  (parseCelStartsWith expr).map (fun lit => lit.toList.isPrefixOf resourceName.toList)

/-! ## `gcsboundary`: Credential Access Boundary rules -/

def gcsResourceName (bucket objPath : String) : String :=
  gcsBucketHead ++ bucket ++ gcsObjectsMid ++ objPath

def ownerResourceName (loc : Location) (o : SnapshotOwner) : String :=
  gcsResourceName loc.bucket (ownerObjPath loc o)

structure Rule where
  resource : String
  permissions : List String
  condition : String
  objectPfx : String
  deriving DecidableEq, Repr

def ruleFromGrant (g : Grant) : Except BoundaryErr Rule :=
  if g.pfx.scheme != "gs" then
    .error .notGCSScheme
  else if g.pfx.bucket.isEmpty then
    .error .missingBucket
  else if g.pfx.path.isEmpty then
    .error .emptyPfx
  else
    match g.access.role? with
    | none => .error .unknownAccess
    | some role =>
        let lit := gcsResourceName g.pfx.bucket g.pfx.objPath
        .ok
          { resource := gcsResourceHost ++ g.pfx.bucket
          , permissions := [role]
          , condition := startsWithExpr lit
          , objectPfx := lit }

def mapRules : List Grant → Except BoundaryErr (List Rule)
  | [] => .ok []
  | g :: rest =>
      match ruleFromGrant g with
      | .error e => .error e
      | .ok r =>
          match mapRules rest with
          | .error e => .error e
          | .ok rs => .ok (r :: rs)

def fromGrants (grants : List Grant) : Except BoundaryErr (List Rule) :=
  if grants.isEmpty || decide (grants.length > maxRules) then
    .error .ruleCountOutOfRange
  else
    mapRules grants

def ruleMatches (r : Rule) (bucket objName : String) : Bool :=
  r.resource == gcsResourceHost ++ bucket
    && evalCelStartsWith r.condition (gcsResourceName bucket objName) == some true

def ruleAllowsWrite (r : Rule) (bucket objName : String) : Bool :=
  r.permissions.contains roleObjectAdmin && ruleMatches r bucket objName

def ruleAllowsRead (r : Rule) (bucket objName : String) : Bool :=
  (r.permissions.contains roleObjectViewer || r.permissions.contains roleObjectAdmin)
    && ruleMatches r bucket objName

/-! ## `oidcjwt`, `actorlookup`, and `actorauthz` -/

structure SubstrateClaims where
  atespace : String
  actorName : String
  actorUID : String
  node : String
  deriving DecidableEq, Repr

def SubstrateClaims.isComplete (c : SubstrateClaims) : Bool :=
  !c.atespace.isEmpty && !c.actorName.isEmpty && !c.actorUID.isEmpty && !c.node.isEmpty

structure TokenInput where
  malformed : Bool
  typ : String
  alg : String
  kid : String
  keysUnavailable : Bool
  keyFound : Bool
  sigValid : Bool
  iss : String
  sub : String
  aud : List String
  exp : Int
  nbf : Int
  iat : Int
  actorClaim : Option SubstrateClaims
  workerForActorClaim : Option SubstrateClaims
  deriving DecidableEq, Repr

structure VerifiedClaims where
  kind : TokenKind
  substrate : Option SubstrateClaims
  exp : Int
  deriving DecidableEq, Repr

def decodeSubstrateClaims (actorClaim workerClaim : Option SubstrateClaims) :
    Except VerifyErr (TokenKind × Option SubstrateClaims) :=
  match actorClaim, workerClaim with
  | none, none => .ok (.unspecified, none)
  | some c, none => .ok (.actor, some c)
  | none, some c => .ok (.workerForActor, some c)
  | some _, some _ => .error .invalid

def verifyToken (expectedIss : String) (now : Int) (tok : TokenInput) :
    Except VerifyErr VerifiedClaims :=
  if tok.malformed then
    .error .invalid
  else if tok.typ != "" && tok.typ != "JWT" then
    .error .invalid
  else if tok.iss != expectedIss then
    .error .invalid
  else if tok.kid.isEmpty then
    .error .invalid
  else if tok.keysUnavailable then
    .error .keysUnavailable
  else if !tok.keyFound then
    .error .invalid
  else if !isSupportedAlg tok.alg || !tok.sigValid then
    .error .invalid
  else if !tok.aud.contains audience then
    .error .invalid
  else if tok.sub.isEmpty then
    .error .invalid
  else if decide (tok.exp < now - permittedSkewSec) then
    .error .invalid
  else if decide (tok.nbf > now + permittedSkewSec) then
    .error .invalid
  else if decide (tok.iat > now + permittedSkewSec) then
    .error .invalid
  else
    match decodeSubstrateClaims tok.actorClaim tok.workerForActorClaim with
    | .error e => .error e
    | .ok (kind, sub) => .ok { kind := kind, substrate := sub, exp := tok.exp }

inductive LookupResult where
  | found (actor : Actor)
  | notFound
  | invalidArgument
  | permissionDenied
  | unauthenticated
  | canceled
  | deadlineExceeded
  | otherErr
  deriving DecidableEq, Repr

def lookupActor (claims : SubstrateClaims) (res : LookupResult) :
    Except StatusCode Actor :=
  match res with
  | .found a => if a.uid == claims.actorUID then .ok a else .error .notFound
  | .notFound => .error .notFound
  | .invalidArgument => .error .unauthenticated
  | .permissionDenied => .error .failedPrecondition
  | .unauthenticated => .error .failedPrecondition
  | .canceled => .error .canceled
  | .deadlineExceeded => .error .deadlineExceeded
  | .otherErr => .error .unavailable

def actorStillOnNode (a : Actor) (node : String) : Except StatusCode Unit :=
  if !isTransferState a.state then
    .error .permissionDenied
  else if a.assignedNode != node then
    .error .permissionDenied
  else
    .ok ()

def mapVerifyErr (ctxErr : CtxErr) (err : VerifyErr) : StatusCode :=
  match ctxErr with
  | .canceled => .canceled
  | .deadlineExceeded => .deadlineExceeded
  | .none =>
      match err with
      | .keysUnavailable => .unavailable
      | .invalid => .unauthenticated

structure Decision where
  actorUID : String
  grants : List Grant
  expiry : Int
  deriving DecidableEq, Repr

structure PublicGrant where
  pfxURI : String
  access : Access
  deriving DecidableEq, Repr

structure PublicDecision where
  actorUID : String
  grants : List PublicGrant
  expiry : Int
  deriving DecidableEq, Repr

structure AuthzInput where
  jwtLen : Nat
  ctxErr : CtxErr
  expectedIss : String
  now : Int
  token : TokenInput
  lookup : LookupResult
  deriving DecidableEq, Repr

def authorize (inp : AuthzInput) : Except StatusCode Decision :=
  if inp.jwtLen == 0 then
    .error .invalidArgument
  else
    match verifyToken inp.expectedIss inp.now inp.token with
    | .error e => .error (mapVerifyErr inp.ctxErr e)
    | .ok claims =>
        if claims.kind != .workerForActor then
          .error .permissionDenied
        else
          match claims.substrate with
          | none => .error .unauthenticated
          | some sub =>
              if !sub.isComplete then
                .error .unauthenticated
              else
                match lookupActor sub inp.lookup with
                | .error code => .error code
                | .ok actor =>
                    match actorStillOnNode actor sub.node with
                    | .error code => .error code
                    | .ok () =>
                        match fromActor actor with
                        | .error _ => .error .internal
                        | .ok grants =>
                            if grants.isEmpty then
                              .error .permissionDenied
                            else
                              .ok { actorUID := actor.uid, grants := grants, expiry := claims.exp }

def toPublicGrants : List Grant → Except StatusCode (List PublicGrant)
  | [] => .ok []
  | g :: rest =>
      match g.access with
      | .readOnly | .readWrite =>
          match toPublicGrants rest with
          | .error c => .error c
          | .ok pgs => .ok ({ pfxURI := g.pfx.publicURI, access := g.access } :: pgs)
      | .unknown => .error .internal

def authorizePublic (inp : AuthzInput) : Except StatusCode PublicDecision :=
  if decide (inp.jwtLen > maxJWTSize) then
    .error .invalidArgument
  else
    match authorize inp with
    | .error c => .error c
    | .ok d =>
        match toPublicGrants d.grants with
        | .error c => .error c
        | .ok pgs => .ok { actorUID := d.actorUID, grants := pgs, expiry := d.expiry }

def authorizeAndBound (inp : AuthzInput) : Except StatusCode (Decision × List Rule) :=
  match authorize inp with
  | .error c => .error c
  | .ok d =>
      match fromGrants d.grants with
      | .error _ => .error .internal
      | .ok rs => .ok (d, rs)

def grantedList : Except StatusCode Decision → List Grant
  | .ok d => d.grants
  | .error _ => []

/-- Contract bound: an issued credential must not outlive `Decision.expiry`. -/
def capExpiry (d : Decision) (issuerExpiry : Int) : Int :=
  min d.expiry issuerExpiry

def lookupLocationsNonNested (res : LookupResult) : Prop :=
  ∀ a, res = .found a → actorLocationsNonNested a

end SubstrateFormal.ObjectStore
