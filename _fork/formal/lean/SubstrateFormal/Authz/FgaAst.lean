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

import SubstrateFormal.Authz.AuthzModel

/-!
# OpenFGA 1.1 subset AST and evaluator

Defines the minimal, monotonic OpenFGA 1.1 rewrite AST emitted by
`_fork/formal/tools/gen_fga_lean.py` into `FgaGenerated.lean`, together with a
total, fuel-bounded evaluator over typed object-type and relation indices.

Using typed indices keeps kernel reduction free of string comparisons when
proving `FgaGenerated` matches `AuthzModel.eval`.
-/

namespace SubstrateFormal.Authz

/-- Monotonic OpenFGA 1.1 rewrite expression: direct type restrictions,
    computed usersets, tuple-to-usersets, and binary unions. -/
inductive FgaExpr (T R : Type) where
  | direct (allowed : List T)
  | computed (rel : R)
  | ttu (computedRel : R) (tuplesetRel : R)
  | union (lhs rhs : FgaExpr T R)
  deriving DecidableEq, Repr

/-- A parsed OpenFGA 1.1 model over typed object-type and relation indices. -/
structure FgaModel (T R : Type) where
  schemaVersion : String
  types : List T
  relations : List R
  typeName : T → String
  relOwner : R → T
  relName : R → String
  ruleOf : R → FgaExpr T R

/-- Direct-tuple and tupleset-edge view of a graph for an `FgaModel`.
    `hasDirect t r p obj` holds iff `p` has object type `t` and a direct tuple
    `(p, r, obj)` is present. `edges ts` lists `(obj, target)` pairs for
    tupleset relation `ts`. -/
structure FgaInterp (T R Id : Type) where
  hasDirect : T → R → Principal Id → Id → Bool
  edges : R → List (Id × Id)

/-- Disjunction of `f` over a list of allowed direct types, equivalent to
    `List.any` without a trailing `|| false` on singleton lists. -/
def anyAllowed {T : Type} (f : T → Bool) : List T → Bool
  | [] => false
  | [t] => f t
  | t :: t2 :: rest => f t || anyAllowed f (t2 :: rest)

/-- Evaluates one `FgaExpr` given a continuation `evalSub` for nested relation
    lookups. -/
def evalFgaExpr {T R Id : Type} [DecidableEq Id]
    (interp : FgaInterp T R Id)
    (evalSub : R → Id → Bool)
    (selfRel : R) (p : Principal Id) (obj : Id) : FgaExpr T R → Bool
  | .direct allowed => anyAllowed (fun t => interp.hasDirect t selfRel p obj) allowed
  | .computed rel => evalSub rel obj
  | .ttu computedRel tuplesetRel => anyEdge (interp.edges tuplesetRel) obj (evalSub computedRel)
  | .union lhs rhs =>
      evalFgaExpr interp evalSub selfRel p obj lhs
        || evalFgaExpr interp evalSub selfRel p obj rhs

/-- Total, fuel-bounded evaluator for `FgaModel`. Returns `false` when `fuel`
    reaches `0`. For an acyclic model of maximum rewrite depth `d`, every
    `fuel ≥ d` produces the exact fixed-point result. -/
def evalFgaRel {T R Id : Type} [DecidableEq Id]
    (m : FgaModel T R) (interp : FgaInterp T R Id)
    (p : Principal Id) : Nat → R → Id → Bool
  | 0, _, _ => false
  | fuel + 1, rel, obj =>
      evalFgaExpr interp (evalFgaRel m interp p fuel) rel p obj (m.ruleOf rel)

end SubstrateFormal.Authz
