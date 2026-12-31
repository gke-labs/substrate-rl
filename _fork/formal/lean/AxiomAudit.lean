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
`SubstrateFormal`, `SubstrateFormal.*`, and any caller-supplied extra modules
(used by `AxiomAuditModelTables` and `AxiomAuditTraceCheck`, which stay separate
because both executables define `main`).

Fails to elaborate on:
- any axiom or opaque declaration (including in `env.checked`),
- any transitive axiom outside `propext`, `Classical.choice`, and `Quot.sound`,
- any unsafe inductive, constructor, or recursor,
- any `extern` declaration,
- any `csimp` entry whose source, target, or theorem lives in a target module,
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

def coreMinConsts : List (Name × Nat) :=
  [ (`SubstrateFormal, 0)
  , (`SubstrateFormal.Authz.AuthzModel, 100)
  , (`SubstrateFormal.Authz.AuthzProofs, 55)
  , (`SubstrateFormal.Authz.AuthzSpec, 55)
  , (`SubstrateFormal.Leases.LeaseModel, 50)
  , (`SubstrateFormal.Leases.LeaseProofs, 19)
  , (`SubstrateFormal.Leases.LeaseSpec, 19) ]

def coreMinThms : List (Name × Nat) :=
  [ (`SubstrateFormal.Authz.AuthzProofs, 55)
  , (`SubstrateFormal.Authz.AuthzSpec, 55)
  , (`SubstrateFormal.Leases.LeaseProofs, 19)
  , (`SubstrateFormal.Leases.LeaseSpec, 19) ]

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
      if s == "SubstrateFormal" || s.startsWith "SubstrateFormal." || extraMods.contains mn then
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
    | _ => pure ()
    match env.checked.get.find? n with
    | some (.axiomInfo _) => bad := bad.push m!"{mn}::{n} is an axiom in checked env"
    | some (.opaqueInfo _) => bad := bad.push m!"{mn}::{n} is opaque in checked env"
    | _ => pure ()
    if isExtern env n then
      bad := bad.push m!"{mn}::{n} is extern"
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
