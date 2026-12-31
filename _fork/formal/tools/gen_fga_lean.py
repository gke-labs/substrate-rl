#!/usr/bin/env python3
# Copyright 2026 The Agent Substrate Authors
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""Generate SubstrateFormal/Authz/FgaGenerated.lean from model.fga.

Fail-closed parser for the monotonic, acyclic OpenFGA 1.1 DSL subset used by
cmd/ateapi/internal/authz/model.fga:
  - `model` and `schema 1.1` header
  - `type <ident>` declarations with optional `relations` block
  - `define <ident>: <term> (or <term>)*` where each term is:
      * `[<type>(, <type>)*]` (at most one direct clause per relation, first)
      * `<rel>` (computed userset on the same type)
      * `<rel> from <tupleset>` (tuple-to-userset over a single-type direct
        tupleset relation on the same type)

Rejects unknown syntax, `and`, `but not`, `condition`, `with`, `module`,
`extend`, parentheses, wildcards (`*`, `:*`), usersets (`#`), inline comments,
tabs, CR and non-LF line separators, duplicate types/relations, dangling references,
non-direct or multi-type tuplesets, and cyclic relation definitions.
"""

from __future__ import annotations

import argparse
from dataclasses import dataclass
from pathlib import Path
import re
import sys

REPO_ROOT = Path(__file__).resolve().parents[3]
DEFAULT_INPUT = REPO_ROOT / "cmd/ateapi/internal/authz/model.fga"
DEFAULT_OUTPUT = (
    REPO_ROOT / "_fork/formal/lean/SubstrateFormal/Authz/FgaGenerated.lean"
)

IDENT_RE = re.compile(r"^[a-z][a-z0-9_]*\Z")
TOKEN_RE = re.compile(r" +|([\[\],]|[A-Za-z0-9_]+)")
FORBIDDEN_LINE_BREAKS = (
    "\x0b",
    "\x0c",
    "\x1c",
    "\x1d",
    "\x1e",
    "\x85",
    "\u2028",
    "\u2029",
)

# OpenFGA DSL keywords, Lean 4 keywords, and check_lean_hygiene.py forbidden
# identifiers that must not appear as bare generated constructor names.
RESERVED_IDENTS = frozenset(
    {
        # OpenFGA DSL keywords
        "model",
        "schema",
        "type",
        "relations",
        "define",
        "or",
        "and",
        "but",
        "not",
        "from",
        "with",
        "condition",
        "module",
        "extend",
        # Lean 4 keywords / hygiene-forbidden tokens
        "abbrev",
        "admit",
        "at",
        "attribute",
        "axiom",
        "bv_decide",
        "by",
        "calc",
        "class",
        "csimp",
        "def",
        "deriving",
        "do",
        "elab",
        "elab_rules",
        "else",
        "end",
        "example",
        "export",
        "extern",
        "false",
        "for",
        "fun",
        "have",
        "if",
        "implemented_by",
        "import",
        "in",
        "inductive",
        "infix",
        "infixl",
        "infixr",
        "init",
        "instance",
        "let",
        "macro",
        "macro_rules",
        "match",
        "meta",
        "mutual",
        "name",
        "namespace",
        "native_decide",
        "noncomputable",
        "nonrec",
        "notation",
        "opaque",
        "open",
        "partial",
        "postfix",
        "prefix",
        "private",
        "protected",
        "public",
        "rec",
        "return",
        "run_cmd",
        "section",
        "set_option",
        "show",
        "sorry",
        "structure",
        "syntax",
        "then",
        "theorem",
        "true",
        "universe",
        "unsafe",
        "variable",
        "where",
    }
)


class FgaParseError(ValueError):
    """Raised when an OpenFGA DSL input violates the accepted subset."""


@dataclass(frozen=True)
class DirectTerm:
    allowed: tuple[str, ...]


@dataclass(frozen=True)
class ComputedTerm:
    rel: str


@dataclass(frozen=True)
class TtuTerm:
    computed_rel: str
    tupleset_rel: str


RawTerm = DirectTerm | ComputedTerm | TtuTerm


@dataclass(frozen=True)
class ResolvedDirect:
    allowed: tuple[str, ...]


@dataclass(frozen=True)
class ResolvedComputed:
    target_type: str
    rel: str


@dataclass(frozen=True)
class ResolvedTtu:
    computed_type: str
    computed_rel: str
    owner_type: str
    tupleset_rel: str


ResolvedTerm = ResolvedDirect | ResolvedComputed | ResolvedTtu


@dataclass(frozen=True)
class RawRelation:
    owner: str
    name: str
    line: int
    terms: tuple[RawTerm, ...]


@dataclass(frozen=True)
class ResolvedRelation:
    owner: str
    name: str
    terms: tuple[ResolvedTerm, ...]

    @property
    def ctor(self) -> str:
        return rel_ctor(self.owner, self.name)

    @property
    def is_can(self) -> bool:
        return self.name.startswith("can_")


@dataclass(frozen=True)
class ParsedModel:
    schema_version: str
    types: tuple[str, ...]
    relations: tuple[ResolvedRelation, ...]
    max_depth: int


def rel_ctor(owner: str, name: str) -> str:
    return f"{owner}__{name}"


def _check_ident(value: str, kind: str, line_no: int) -> str:
    if not IDENT_RE.fullmatch(value):
        raise FgaParseError(f"line {line_no}: invalid {kind} identifier {value!r}")
    if "__" in value:
        raise FgaParseError(
            f"line {line_no}: {kind} identifier {value!r} must not contain '__'"
        )
    if value in RESERVED_IDENTS:
        raise FgaParseError(
            f"line {line_no}: reserved {kind} identifier {value!r}"
        )
    return value


def _tokenize_rhs(rhs: str, line_no: int) -> list[str]:
    if ":*" in rhs:
        raise FgaParseError(f"line {line_no}: wildcards (':*') are not supported")
    if "*" in rhs:
        raise FgaParseError(f"line {line_no}: wildcards ('*') are not supported")
    if "#" in rhs:
        raise FgaParseError(
            f"line {line_no}: usersets and inline comments ('#') are not supported"
        )
    if "(" in rhs or ")" in rhs:
        raise FgaParseError(f"line {line_no}: parentheses are not supported")
    if ":" in rhs:
        raise FgaParseError(f"line {line_no}: unexpected ':' in relation expression")

    tokens: list[str] = []
    pos = 0
    had_space = False
    while pos < len(rhs):
        m = TOKEN_RE.match(rhs, pos)
        if m is None:
            raise FgaParseError(
                f"line {line_no}: unexpected character {rhs[pos]!r} in relation expression"
            )
        tok = m.group(1)
        if tok is not None:
            if tokens and tokens[-1] == "]" and not had_space:
                raise FgaParseError(
                    f"line {line_no}: expected space after ']' in relation expression"
                )
            tokens.append(tok)
            had_space = False
        else:
            had_space = True
        pos = m.end()
    if not tokens:
        raise FgaParseError(f"line {line_no}: empty relation expression")

    for tok in tokens:
        if tok == "and":
            raise FgaParseError(f"line {line_no}: 'and' is not supported")
        if tok in ("but", "not"):
            raise FgaParseError(f"line {line_no}: 'but not' is not supported")
        if tok in ("with", "condition"):
            raise FgaParseError(f"line {line_no}: conditions are not supported")
    return tokens


def _parse_rhs(rhs: str, line_no: int) -> tuple[RawTerm, ...]:
    tokens = _tokenize_rhs(rhs, line_no)
    terms: list[RawTerm] = []
    seen_direct = False
    i = 0
    n = len(tokens)

    while True:
        if i >= n:
            raise FgaParseError(f"line {line_no}: expected term after 'or'")
        tok = tokens[i]
        if tok == "[":
            if seen_direct:
                raise FgaParseError(
                    f"line {line_no}: multiple direct '[...]' clauses in one relation"
                )
            if terms:
                raise FgaParseError(
                    f"line {line_no}: direct '[...]' clause must appear first"
                )
            seen_direct = True
            i += 1
            if i < n and tokens[i] == "]":
                raise FgaParseError(f"line {line_no}: empty direct type list '[]'")
            allowed: list[str] = []
            while True:
                if i >= n:
                    raise FgaParseError(f"line {line_no}: unterminated '['")
                tname = _check_ident(tokens[i], "type", line_no)
                if tname in allowed:
                    raise FgaParseError(
                        f"line {line_no}: duplicate direct type {tname!r}"
                    )
                allowed.append(tname)
                i += 1
                if i >= n:
                    raise FgaParseError(f"line {line_no}: unterminated '['")
                if tokens[i] == ",":
                    i += 1
                    continue
                if tokens[i] == "]":
                    i += 1
                    break
                raise FgaParseError(
                    f"line {line_no}: expected ',' or ']' in direct type list, got {tokens[i]!r}"
                )
            terms.append(DirectTerm(tuple(allowed)))
        else:
            rel = _check_ident(tok, "relation", line_no)
            i += 1
            if i < n and tokens[i] == "from":
                i += 1
                if i >= n:
                    raise FgaParseError(
                        f"line {line_no}: expected tupleset relation after 'from'"
                    )
                ts = _check_ident(tokens[i], "tupleset relation", line_no)
                i += 1
                terms.append(TtuTerm(computed_rel=rel, tupleset_rel=ts))
            else:
                terms.append(ComputedTerm(rel=rel))

        if i == n:
            break
        if tokens[i] != "or":
            raise FgaParseError(
                f"line {line_no}: expected 'or' or end of line, got {tokens[i]!r}"
            )
        i += 1

    return tuple(terms)


def parse_fga(src: str) -> ParsedModel:
    """Parse and validate an OpenFGA 1.1 DSL string."""
    if "\r" in src:
        raise FgaParseError("CR line endings are not supported")
    for ch in FORBIDDEN_LINE_BREAKS:
        if ch in src:
            raise FgaParseError(
                f"line separator U+{ord(ch):04X} is not supported"
            )

    seen_model = False
    schema_version: str | None = None
    types: list[str] = []
    type_set: set[str] = set()
    raw_rels: list[RawRelation] = []
    rels_by_type: dict[str, dict[str, RawRelation]] = {}

    cur_type: str | None = None
    in_relations = False
    cur_type_has_relations_block = False
    cur_type_rel_count = 0
    cur_relations_line = 0

    def finish_type() -> None:
        if cur_type is not None and cur_type_has_relations_block and cur_type_rel_count == 0:
            raise FgaParseError(
                f"line {cur_relations_line}: empty 'relations' block on type {cur_type!r}"
            )

    for line_no, raw_line in enumerate(src.split("\n"), start=1):
        if "\t" in raw_line:
            raise FgaParseError(f"line {line_no}: tabs are not supported")
        stripped = raw_line.strip(" ")
        if not stripped or stripped.startswith("#"):
            continue
        if stripped != raw_line.strip():
            raise FgaParseError(
                f"line {line_no}: unsupported whitespace character"
            )
        indent = len(raw_line) - len(raw_line.lstrip(" "))

        if not seen_model:
            if indent != 0 or stripped != "model":
                raise FgaParseError(
                    f"line {line_no}: expected top-level 'model' header, got {raw_line!r}"
                )
            seen_model = True
            continue

        if schema_version is None:
            if indent != 2 or stripped != "schema 1.1":
                raise FgaParseError(
                    f"line {line_no}: expected '  schema 1.1', got {raw_line!r}"
                )
            schema_version = "1.1"
            continue

        if indent == 0:
            finish_type()
            if stripped.startswith("condition ") or stripped == "condition":
                raise FgaParseError(
                    f"line {line_no}: 'condition' declarations are not supported"
                )
            if stripped.startswith("module ") or stripped.startswith("extend "):
                raise FgaParseError(
                    f"line {line_no}: modular OpenFGA syntax is not supported"
                )
            if stripped == "model":
                raise FgaParseError(f"line {line_no}: duplicate 'model' header")
            parts = stripped.split(" ")
            if len(parts) != 2 or parts[0] != "type":
                raise FgaParseError(
                    f"line {line_no}: unsupported top-level declaration {stripped!r}"
                )
            tname = _check_ident(parts[1], "type", line_no)
            if tname in type_set:
                raise FgaParseError(f"line {line_no}: duplicate type {tname!r}")
            types.append(tname)
            type_set.add(tname)
            rels_by_type[tname] = {}
            cur_type = tname
            in_relations = False
            cur_type_has_relations_block = False
            cur_type_rel_count = 0
            continue

        if indent == 2:
            if stripped.startswith("schema "):
                raise FgaParseError(f"line {line_no}: duplicate 'schema' line")
            if cur_type is None or stripped != "relations":
                raise FgaParseError(
                    f"line {line_no}: expected '  relations' inside a type, got {raw_line!r}"
                )
            if cur_type_has_relations_block:
                raise FgaParseError(
                    f"line {line_no}: duplicate 'relations' block on type {cur_type!r}"
                )
            in_relations = True
            cur_type_has_relations_block = True
            cur_relations_line = line_no
            continue

        if indent == 4:
            if cur_type is None or not in_relations:
                raise FgaParseError(
                    f"line {line_no}: 'define' must appear inside a 'relations' block"
                )
            if not stripped.startswith("define "):
                raise FgaParseError(
                    f"line {line_no}: expected 'define <rel>: <expr>', got {stripped!r}"
                )
            after_define = stripped[len("define ") :]
            if ":" not in after_define:
                raise FgaParseError(
                    f"line {line_no}: missing ':' in relation definition"
                )
            lhs, rhs = after_define.split(":", 1)
            if lhs != lhs.strip(" "):
                raise FgaParseError(
                    f"line {line_no}: unexpected space around relation name {lhs!r}"
                )
            rname = _check_ident(lhs, "relation", line_no)
            if rname in rels_by_type[cur_type]:
                raise FgaParseError(
                    f"line {line_no}: duplicate relation {cur_type}#{rname}"
                )
            terms = _parse_rhs(rhs, line_no)
            rr = RawRelation(owner=cur_type, name=rname, line=line_no, terms=terms)
            rels_by_type[cur_type][rname] = rr
            raw_rels.append(rr)
            cur_type_rel_count += 1
            continue

        raise FgaParseError(
            f"line {line_no}: unexpected indentation ({indent} spaces)"
        )

    finish_type()

    if not seen_model:
        raise FgaParseError("empty model: missing 'model' header")
    if schema_version is None:
        raise FgaParseError("missing 'schema 1.1' header")
    if not types:
        raise FgaParseError("model declares no types")

    # Resolve and type-check every relation reference.
    resolved: list[ResolvedRelation] = []
    deps: dict[tuple[str, str], list[tuple[str, str]]] = {}
    for rr in raw_rels:
        rterms: list[ResolvedTerm] = []
        rdeps: list[tuple[str, str]] = []
        for term in rr.terms:
            if isinstance(term, DirectTerm):
                for tname in term.allowed:
                    if tname not in type_set:
                        raise FgaParseError(
                            f"line {rr.line}: undefined type {tname!r} in {rr.owner}#{rr.name}"
                        )
                rterms.append(ResolvedDirect(term.allowed))
            elif isinstance(term, ComputedTerm):
                if term.rel not in rels_by_type[rr.owner]:
                    raise FgaParseError(
                        f"line {rr.line}: undefined relation {rr.owner}#{term.rel}"
                    )
                rterms.append(ResolvedComputed(target_type=rr.owner, rel=term.rel))
                rdeps.append((rr.owner, term.rel))
            else:
                ts_def = rels_by_type[rr.owner].get(term.tupleset_rel)
                if ts_def is None:
                    raise FgaParseError(
                        f"line {rr.line}: undefined tupleset relation {rr.owner}#{term.tupleset_rel}"
                    )
                if len(ts_def.terms) != 1 or not isinstance(ts_def.terms[0], DirectTerm):
                    raise FgaParseError(
                        f"line {rr.line}: tupleset {rr.owner}#{term.tupleset_rel} must be a direct-only relation"
                    )
                ts_allowed = ts_def.terms[0].allowed
                if len(ts_allowed) != 1:
                    raise FgaParseError(
                        f"line {rr.line}: multi-type tupleset {rr.owner}#{term.tupleset_rel} is not supported"
                    )
                target_type = ts_allowed[0]
                if target_type not in type_set:
                    raise FgaParseError(
                        f"line {ts_def.line}: undefined type {target_type!r} in {rr.owner}#{term.tupleset_rel}"
                    )
                if term.computed_rel not in rels_by_type[target_type]:
                    raise FgaParseError(
                        f"line {rr.line}: undefined relation {target_type}#{term.computed_rel} for tupleset {term.tupleset_rel}"
                    )
                rterms.append(
                    ResolvedTtu(
                        computed_type=target_type,
                        computed_rel=term.computed_rel,
                        owner_type=rr.owner,
                        tupleset_rel=term.tupleset_rel,
                    )
                )
                rdeps.append((target_type, term.computed_rel))
        resolved.append(ResolvedRelation(owner=rr.owner, name=rr.name, terms=tuple(rterms)))
        deps[(rr.owner, rr.name)] = rdeps

    # Reject cycles and compute exact maximum evaluation depth (direct = 1).
    depth_memo: dict[tuple[str, str], int] = {}
    visiting: set[tuple[str, str]] = set()

    def compute_depth(start: tuple[str, str]) -> int:
        if start in depth_memo:
            return depth_memo[start]
        visiting.add(start)
        stack: list[tuple[tuple[str, str], int, int]] = [(start, 0, 1)]
        while stack:
            node, idx, best = stack[-1]
            node_deps = deps[node]
            if idx < len(node_deps):
                dep = node_deps[idx]
                if dep in depth_memo:
                    stack[-1] = (node, idx + 1, max(best, 1 + depth_memo[dep]))
                elif dep in visiting:
                    raise FgaParseError(
                        f"cyclic relation definition involving {dep[0]}#{dep[1]}"
                    )
                else:
                    visiting.add(dep)
                    stack.append((dep, 0, 1))
            else:
                stack.pop()
                visiting.remove(node)
                depth_memo[node] = best
        return depth_memo[start]

    max_depth = 0
    for rr in raw_rels:
        max_depth = max(max_depth, compute_depth((rr.owner, rr.name)))

    return ParsedModel(
        schema_version=schema_version,
        types=tuple(types),
        relations=tuple(resolved),
        max_depth=max_depth,
    )


def _render_term(term: ResolvedTerm) -> str:
    if isinstance(term, ResolvedDirect):
        items = ", ".join(f".{t}" for t in term.allowed)
        return f"(.direct [{items}])"
    if isinstance(term, ResolvedComputed):
        return f"(.computed .{rel_ctor(term.target_type, term.rel)})"
    return (
        f"(.ttu .{rel_ctor(term.computed_type, term.computed_rel)}"
        f" .{rel_ctor(term.owner_type, term.tupleset_rel)})"
    )


def _render_expr(terms: tuple[ResolvedTerm, ...]) -> str:
    # Fold left to match Lean's left-associative `||`.
    acc = _render_term(terms[0])
    for term in terms[1:]:
        acc = f"(.union {acc} {_render_term(term)})"
    # Strip the outermost pair of parentheses for readability.
    return acc[1:-1]


def _render_list(items: list[str]) -> list[str]:
    if not items:
        return ["  []"]
    out = [f"  [ {items[0]}"]
    for item in items[1:]:
        out.append(f"  , {item}")
    out[-1] += " ]"
    return out


def render_lean(model: ParsedModel) -> str:
    """Render a deterministic Lean 4 module for `model`."""
    can_rels = [r for r in model.relations if r.is_can]
    non_can_rels = [r for r in model.relations if not r.is_can]

    lines: list[str] = [
        "-- Copyright 2026 The Agent Substrate Authors",
        "--",
        '-- Licensed under the Apache License, Version 2.0 (the "License");',
        "-- you may not use this file except in compliance with the License.",
        "-- You may obtain a copy of the License at",
        "--",
        "--     http://www.apache.org/licenses/LICENSE-2.0",
        "--",
        "-- Unless required by applicable law or agreed to in writing, software",
        '-- distributed under the License is distributed on an "AS IS" BASIS,',
        "-- WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.",
        "-- See the License for the specific language governing permissions and",
        "-- limitations under the License.",
        "",
        "-- Code generated by _fork/formal/tools/gen_fga_lean.py from",
        "-- cmd/ateapi/internal/authz/model.fga. DO NOT EDIT.",
        "",
        "import SubstrateFormal.Authz.FgaAst",
        "",
        "/-!",
        "# Generated OpenFGA model AST",
        "",
        f"Parsed from `cmd/ateapi/internal/authz/model.fga` (schema {model.schema_version}):",
        f"{len(model.types)} types, {len(model.relations)} relations"
        f" ({len(can_rels)} `can_*`, {len(non_can_rels)} non-`can_*`),"
        f" maximum rewrite depth {model.max_depth}.",
        "-/",
        "",
        "namespace SubstrateFormal.Authz",
        "",
        "/-- Object types in declaration order from `model.fga`. -/",
        "inductive FgaType where",
    ]
    for t in model.types:
        lines.append(f"  | {t}")
    lines.extend(["  deriving DecidableEq, Repr", ""])

    lines.append("def FgaType.name : FgaType → String")
    for t in model.types:
        lines.append(f'  | .{t} => "{t}"')
    lines.append("")

    lines.append("def allFgaTypes : List FgaType :=")
    lines.extend(_render_list([f".{t}" for t in model.types]))
    lines.append("")

    lines.append("/-- Relations in declaration order from `model.fga`, named `<type>__<rel>`. -/")
    lines.append("inductive FgaRel where")
    for r in model.relations:
        lines.append(f"  | {r.ctor}")
    lines.extend(["  deriving DecidableEq, Repr", ""])

    if model.relations:
        lines.append("def FgaRel.owner : FgaRel → FgaType")
        for r in model.relations:
            lines.append(f"  | .{r.ctor} => .{r.owner}")
        lines.append("")

        lines.append("def FgaRel.name : FgaRel → String")
        for r in model.relations:
            lines.append(f'  | .{r.ctor} => "{r.name}"')
        lines.append("")

        lines.append("def FgaRel.isCan : FgaRel → Bool")
        for r in model.relations:
            lines.append(f"  | .{r.ctor} => {'true' if r.is_can else 'false'}")
        lines.append("")

        lines.append("def FgaRel.rule : FgaRel → FgaExpr FgaType FgaRel")
        for r in model.relations:
            lines.append(f"  | .{r.ctor} => {_render_expr(r.terms)}")
        lines.append("")
    else:
        lines.extend(
            [
                "def FgaRel.owner (r : FgaRel) : FgaType := nomatch r",
                "def FgaRel.name (r : FgaRel) : String := nomatch r",
                "def FgaRel.isCan (r : FgaRel) : Bool := nomatch r",
                "def FgaRel.rule (r : FgaRel) : FgaExpr FgaType FgaRel := nomatch r",
                "",
            ]
        )

    lines.append("def allFgaRels : List FgaRel :=")
    lines.extend(_render_list([f".{r.ctor}" for r in model.relations]))
    lines.append("")

    lines.extend(
        [
            "/-- Minimum `evalFgaRel` fuel covering the deepest rewrite chain. -/",
            f"def generatedFgaMaxDepth : Nat := {model.max_depth}",
            "",
            "/-- Parsed OpenFGA 1.1 model generated from `model.fga`. -/",
            "def generatedFgaModel : FgaModel FgaType FgaRel :=",
            f'  {{ schemaVersion := "{model.schema_version}"',
            "  , types := allFgaTypes",
            "  , relations := allFgaRels",
            "  , typeName := FgaType.name",
            "  , relOwner := FgaRel.owner",
            "  , relName := FgaRel.name",
            "  , ruleOf := FgaRel.rule }",
            "",
            "end SubstrateFormal.Authz",
            "",
        ]
    )
    return "\n".join(lines)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="Generate FgaGenerated.lean from an OpenFGA 1.1 model.fga file."
    )
    parser.add_argument(
        "--input",
        type=Path,
        default=DEFAULT_INPUT,
        help=f"Path to model.fga (default: {DEFAULT_INPUT})",
    )
    parser.add_argument(
        "--output",
        type=Path,
        default=DEFAULT_OUTPUT,
        help=f"Path to output .lean file (default: {DEFAULT_OUTPUT})",
    )
    parser.add_argument(
        "--check",
        action="store_true",
        help="Exit non-zero if --output is missing or differs from generated output.",
    )
    args = parser.parse_args(argv)

    try:
        src = args.input.read_bytes().decode("utf-8")
    except (OSError, UnicodeDecodeError) as exc:
        print(f"gen_fga_lean: reading {args.input}: {exc}", file=sys.stderr)
        return 1

    try:
        parsed = parse_fga(src)
    except FgaParseError as exc:
        print(f"gen_fga_lean: {args.input}: {exc}", file=sys.stderr)
        return 1

    rendered = render_lean(parsed)

    if args.check:
        try:
            existing = args.output.read_bytes().decode("utf-8")
        except (OSError, UnicodeDecodeError) as exc:
            print(f"gen_fga_lean: reading {args.output}: {exc}", file=sys.stderr)
            return 1
        if existing != rendered:
            print(
                f"gen_fga_lean: {args.output} is out of date; "
                "re-run python3 _fork/formal/tools/gen_fga_lean.py",
                file=sys.stderr,
            )
            return 1
        print(
            f"gen_fga_lean: {args.output} is up to date "
            f"({len(parsed.types)} types, {len(parsed.relations)} relations, "
            f"max_depth={parsed.max_depth})"
        )
        return 0

    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(rendered, encoding="utf-8", newline="\n")
    print(
        f"gen_fga_lean: wrote {args.output} "
        f"({len(parsed.types)} types, {len(parsed.relations)} relations, "
        f"max_depth={parsed.max_depth})"
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
