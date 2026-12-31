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

import Lean
import SubstrateFormal

/-!
# Axiom and compiler-soundness audit

Selects every constant by module index (`env.getModuleIdxFor?`) across
`SubstrateFormal`, `SubstrateFormal.*`, `Cli`, `Cli.*`, and any caller-supplied
extra modules (used by `AxiomAuditModelTables` and `AxiomAuditTraceCheck`, which
stay separate because both executables define `main`).

Fails to elaborate on:
- any axiom, opaque, or quotient declaration, or any constant missing from or
  differing in kind, type, or value from `env.checked`,
- any transitive axiom outside `propext`, `Classical.choice`, and `Quot.sound`,
- any unsafe inductive, constructor, or recursor,
- any `extern` declaration or `init`/`builtin_init` registration,
- any `csimp` entry whose source, target, or theorem lives in a target module,
- any direct import outside `Init`, `Std`, and `SubstrateFormal` in a
  `SubstrateFormal` module (or outside `Init`, `Std`, `Lean.Data.Json`, and
  `SubstrateFormal.*Model` in a `Cli.*` module),
- any `unsafe` or `partial` definition except Lean-generated `*.ctorIdx._impl`
  (on a safe inductive with safe `ctorIdx`) and `*._unsafe_rec` (with a safe
  base definition),
- any `implemented_by` override touching a target module except Lean-generated
  `*.ctorIdx -> *.ctorIdx._impl` on a safe inductive,
- any missing required module or module below its minimum constant or theorem
  count.
-/

namespace AxiomAudit

open Lean Elab Command

private def isSafeInduct (env : Environment) (ind : Name) : Bool :=
  match env.find? ind with
  | some (.inductInfo ii) => !ii.isUnsafe
  | _ => false

private def isSafeDefn (env : Environment) (n : Name) : Bool :=
  match env.find? n with
  | some (.defnInfo di) =>
      match di.safety with
      | .safe => true
      | _ => false
  | _ => false

private def isAllowedCtorIdxImpl (env : Environment) (n : Name) : Bool :=
  match n with
  | .str (.str ind "ctorIdx") "_impl" =>
      isSafeInduct env ind && isSafeDefn env (.str ind "ctorIdx")
  | _ => false

private def isAllowedUnsafeRec (env : Environment) (n : Name) : Bool :=
  match n with
  | .str base "_unsafe_rec" => isSafeDefn env base
  | _ => false

private def isAllowedImplementedBy (env : Environment) (n impl : Name) : Bool :=
  match n with
  | .str ind "ctorIdx" =>
      impl == .str n "_impl" && isSafeInduct env ind && isSafeDefn env n
  | _ => false

private def safetyStr : DefinitionSafety → String
  | .safe => "safe"
  | .unsafe => "unsafe"
  | .partial => "partial"

private def kindStr : ConstantInfo → String
  | .axiomInfo _ => "axiom"
  | .defnInfo di => s!"defn({safetyStr di.safety})"
  | .thmInfo _ => "thm"
  | .opaqueInfo oi => s!"opaque(unsafe={oi.isUnsafe})"
  | .quotInfo _ => "quot"
  | .inductInfo ii => s!"induct(unsafe={ii.isUnsafe})"
  | .ctorInfo ci => s!"ctor(unsafe={ci.isUnsafe})"
  | .recInfo ri => s!"rec(unsafe={ri.isUnsafe})"

private def isStdImport (s : String) : Bool :=
  s == "Init" || s.startsWith "Init." || s == "Std" || s.startsWith "Std."

private def isAllowedCoreImport (m : Name) : Bool :=
  let s := m.toString
  isStdImport s || s == "SubstrateFormal" || s.startsWith "SubstrateFormal."

private def isAllowedCliImport (m : Name) : Bool :=
  let s := m.toString
  isStdImport s || s == "Lean.Data.Json"
    || (s.startsWith "SubstrateFormal." && s.endsWith "Model")

def coreMinConsts : List (Name × Nat) :=
  [ (`SubstrateFormal, 0)
  , (`SubstrateFormal.Authz.AuthzModel, 100)
  , (`SubstrateFormal.Authz.AuthzProofs, 55)
  , (`SubstrateFormal.Authz.AuthzSpec, 55)
  , (`SubstrateFormal.Authz.FgaAst, 100)
  , (`SubstrateFormal.Authz.FgaGenerated, 300)
  , (`SubstrateFormal.Authz.AuthzExtModel, 500)
  , (`SubstrateFormal.Authz.AuthzExtProofs, 62)
  , (`SubstrateFormal.Authz.AuthzExtSpec, 62)
  , (`SubstrateFormal.Egress.EgressModel, 500)
  , (`SubstrateFormal.Egress.EgressProofs, 70)
  , (`SubstrateFormal.Egress.EgressSpec, 70)
  , (`SubstrateFormal.ImageCache.ImageCacheModel, 1000)
  , (`SubstrateFormal.ImageCache.ImageCacheProofs, 68)
  , (`SubstrateFormal.ImageCache.ImageCacheSpec, 68)
  , (`SubstrateFormal.Jail.JailModel, 1000)
  , (`SubstrateFormal.Jail.JailProofs, 44)
  , (`SubstrateFormal.Jail.JailSpec, 44)
  , (`SubstrateFormal.Leases.LeaseModel, 50)
  , (`SubstrateFormal.Leases.LeaseProofs, 19)
  , (`SubstrateFormal.Leases.LeaseSpec, 19)
  , (`SubstrateFormal.ObjectStore.ObjectStoreModel, 1000)
  , (`SubstrateFormal.ObjectStore.ObjectStoreProofs, 71)
  , (`SubstrateFormal.ObjectStore.ObjectStoreSpec, 71)
  , (`SubstrateFormal.Privilege.PrivilegeModel, 1000)
  , (`SubstrateFormal.Privilege.PrivilegeProofs, 92)
  , (`SubstrateFormal.Privilege.PrivilegeSpec, 92)
  , (`SubstrateFormal.WorkerService.WorkerServiceModel, 1000)
  , (`SubstrateFormal.WorkerService.WorkerServiceProofs, 70)
  , (`SubstrateFormal.WorkerService.WorkerServiceSpec, 70) ]

def coreMinThms : List (Name × Nat) :=
  [ (`SubstrateFormal.Authz.AuthzProofs, 55)
  , (`SubstrateFormal.Authz.AuthzSpec, 55)
  , (`SubstrateFormal.Authz.AuthzExtProofs, 62)
  , (`SubstrateFormal.Authz.AuthzExtSpec, 62)
  , (`SubstrateFormal.Egress.EgressProofs, 70)
  , (`SubstrateFormal.Egress.EgressSpec, 70)
  , (`SubstrateFormal.ImageCache.ImageCacheProofs, 68)
  , (`SubstrateFormal.ImageCache.ImageCacheSpec, 68)
  , (`SubstrateFormal.Jail.JailProofs, 44)
  , (`SubstrateFormal.Jail.JailSpec, 44)
  , (`SubstrateFormal.Leases.LeaseProofs, 19)
  , (`SubstrateFormal.Leases.LeaseSpec, 19)
  , (`SubstrateFormal.ObjectStore.ObjectStoreProofs, 71)
  , (`SubstrateFormal.ObjectStore.ObjectStoreSpec, 71)
  , (`SubstrateFormal.Privilege.PrivilegeProofs, 92)
  , (`SubstrateFormal.Privilege.PrivilegeSpec, 92)
  , (`SubstrateFormal.WorkerService.WorkerServiceProofs, 70)
  , (`SubstrateFormal.WorkerService.WorkerServiceSpec, 70) ]

def cliMinConsts : List (Name × Nat) :=
  [ (`Cli.Authz, 50)
  , (`Cli.Egress, 100)
  , (`Cli.ImageCache, 50)
  , (`Cli.Jail, 50)
  , (`Cli.ObjectStore, 50)
  , (`Cli.Privilege, 100)
  , (`Cli.WorkerService, 100) ]

def run
    (extraMods : List Name)
    (minConsts : List (Name × Nat))
    (minThms : List (Name × Nat)) : CommandElabM Unit := do
  let env ← getEnv
  let allowed : List Name := [``propext, ``Classical.choice, ``Quot.sound]
  for forbidden in [``sorryAx, `Lean.ofReduceBool, `Lean.trustCompiler] do
    if allowed.contains forbidden then
      throwError m!"audit self-check failed: {forbidden} is in the allowlist"

  let targetMods : Array (Nat × Name) := Id.run do
    let mut out := #[]
    for h : i in [0:env.header.moduleNames.size] do
      let mn := env.header.moduleNames[i]
      let s := mn.toString
      if s == "SubstrateFormal" || s.startsWith "SubstrateFormal."
          || s == "Cli" || s.startsWith "Cli." || extraMods.contains mn then
        out := out.push (i, mn)
    return out
  let targetIdxs := targetMods.map Prod.fst
  let inTarget (n : Name) : Bool :=
    match env.getModuleIdxFor? n with
    | some idx => targetIdxs.contains idx.toNat
    | none => false

  let mut bad : Array MessageData := #[]
  let mut required : List Name := `SubstrateFormal :: extraMods
  for (m, _) in minConsts do
    if !required.contains m then required := m :: required
  for (m, _) in minThms do
    if !required.contains m then required := m :: required
  for m in required do
    if !env.header.moduleNames.contains m then
      bad := bad.push m!"required module {m} is not loaded"

  for (idx, mn) in targetMods do
    let s := mn.toString
    let md := env.header.moduleData[idx]!
    if s == "SubstrateFormal" || s.startsWith "SubstrateFormal." then
      for imp in md.imports do
        if !isAllowedCoreImport imp.module then
          bad := bad.push m!"{mn} has disallowed import {imp.module}"
    else if s == "Cli" || s.startsWith "Cli." then
      for imp in md.imports do
        if !isAllowedCliImport imp.module then
          bad := bad.push m!"{mn} has disallowed import {imp.module}"

  let (targetConsts, implOverrides) := env.constants.fold
    (fun (acc : Array (Name × ConstantInfo) × Array (Name × Name)) (n : Name) (ci : ConstantInfo) =>
      let (cs, ovs) := acc
      let nIn := inTarget n
      let cs' := if nIn then cs.push (n, ci) else cs
      let ovs' :=
        match Compiler.getImplementedBy? env n with
        | some impl =>
            if (nIn || inTarget impl) && !isAllowedImplementedBy env n impl then
              ovs.push (n, impl)
            else
              ovs
        | none => ovs
      (cs', ovs'))
    (#[], #[])

  for (n, impl) in implOverrides do
    bad := bad.push m!"{n} has disallowed implemented_by {impl}"

  let checked := env.checked.get
  let mut constCounts : Array (Name × Nat) := targetMods.map (fun (_, mn) => (mn, 0))
  let mut thmCounts : Array (Name × Nat) := targetMods.map (fun (_, mn) => (mn, 0))

  for (n, ci) in targetConsts do
    let some idx := env.getModuleIdxFor? n | continue
    let mn := env.header.moduleNames[idx.toNat]!
    constCounts := constCounts.map (fun (m, c) => if m == mn then (m, c + 1) else (m, c))
    match ci with
    | .thmInfo _ =>
        thmCounts := thmCounts.map (fun (m, c) => if m == mn then (m, c + 1) else (m, c))
    | .axiomInfo _ =>
        bad := bad.push m!"{mn}::{n} is an axiom"
    | .opaqueInfo _ =>
        bad := bad.push m!"{mn}::{n} is opaque"
    | .defnInfo di =>
        match di.safety with
        | .safe => pure ()
        | .unsafe =>
            if !(isAllowedCtorIdxImpl env n || isAllowedUnsafeRec env n) then
              bad := bad.push m!"{mn}::{n} is an unsafe definition"
        | .partial =>
            if !isAllowedUnsafeRec env n then
              bad := bad.push m!"{mn}::{n} is a partial definition"
    | .inductInfo ii =>
        if ii.isUnsafe then bad := bad.push m!"{mn}::{n} is an unsafe inductive"
    | .ctorInfo c =>
        if c.isUnsafe then bad := bad.push m!"{mn}::{n} is an unsafe constructor"
    | .recInfo r =>
        if r.isUnsafe then bad := bad.push m!"{mn}::{n} is an unsafe recursor"
    | .quotInfo _ =>
        bad := bad.push m!"{mn}::{n} is a quotient primitive"
    match checked.find? n with
    | none => bad := bad.push m!"{mn}::{n} is missing from checked env"
    | some cci =>
        if kindStr ci != kindStr cci then
          bad := bad.push m!"{mn}::{n} kind {kindStr ci} != checked {kindStr cci}"
        if ci.type != cci.type then
          bad := bad.push m!"{mn}::{n} type mismatch in checked env"
        if ci.value? != cci.value? then
          bad := bad.push m!"{mn}::{n} value mismatch in checked env"
    if isExtern env n then
      bad := bad.push m!"{mn}::{n} is extern"
    if isIOUnitInitFn env n then
      bad := bad.push m!"{mn}::{n} is an IO Unit init function"
    if isIOUnitBuiltinInitFn env n then
      bad := bad.push m!"{mn}::{n} is an IO Unit builtin_init function"
    if let some fn := getInitFnNameFor? env n then
      bad := bad.push m!"{mn}::{n} has init function {fn}"
    if let some fn := getBuiltinInitFnNameFor? env n then
      bad := bad.push m!"{mn}::{n} has builtin_init function {fn}"
    for ax in ← collectAxioms n do
      if !allowed.contains ax then
        bad := bad.push m!"{mn}::{n} uses disallowed axiom {ax}"

  let csimpMap := (Compiler.CSimp.ext.getState env).map
  for (_, entry) in csimpMap.toList do
    if inTarget entry.fromDeclName || inTarget entry.toDeclName || inTarget entry.thmName then
      bad := bad.push m!"disallowed csimp {entry.thmName}: {entry.fromDeclName} -> {entry.toDeclName}"

  for (m, minC) in minConsts do
    let got := (constCounts.find? (fun p => p.1 == m)).map Prod.snd |>.getD 0
    if got < minC then
      bad := bad.push m!"module {m} has {got} constants, want at least {minC}"

  for (m, minT) in minThms do
    let got := (thmCounts.find? (fun p => p.1 == m)).map Prod.snd |>.getD 0
    if got < minT then
      bad := bad.push m!"module {m} has {got} theorems, want at least {minT}"

  unless bad.isEmpty do
    throwError m!"axiom audit failed: {bad.toList}"

end AxiomAudit

run_cmd AxiomAudit.run [] AxiomAudit.coreMinConsts AxiomAudit.coreMinThms
