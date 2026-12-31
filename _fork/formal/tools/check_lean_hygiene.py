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

"""Reject compiler-vs-kernel, proof-escape, and shadowing constructs in Lean 4.

FORK-ONLY(substrate-rl): AxiomAudit.lean and `lake check` verify kernel axioms,
and executable differential testing also requires compiled `*Model.lean`,
`ModelTables.lean`, and `TraceCheck.lean` code to match kernel definitions.
This script scans `_fork/formal/lean` (excluding `.lake/`), strips Lean
comments, char literals, raw strings, plain strings, and the literal parts of
interpolated strings (keeping `{...}` expressions as code), then rejects:

  - proof/compiler escapes, option overrides, and syntax/instance shadowing
    across all non-audit files,
  - `import Lean` outside audit files (except `import Lean.Data.Json` in
    `ModelTables.lean`, `TraceCheck.lean`, and `Cli/**/*.lean`),
  - imports outside `Init`, `Std`, and `SubstrateFormal` inside
    `SubstrateFormal` modules, and imports outside `Init`, `Std`,
    `Lean.Data.Json`, and `SubstrateFormal.*Model` inside `Cli/**/*.lean`
    (plus `Cli.*` in `ModelTables.lean` and `TraceCheck.lean`),
  - proof escapes and option overrides in the top-level `AxiomAudit*.lean`
    files,
  - missing module imports in `SubstrateFormal.lean` and unreferenced
    `Cli/**/*.lean` modules (failing closed when `Cli/` holds modules with
    neither `ModelTables.lean` nor `TraceCheck.lean` present).
"""

from __future__ import annotations

import re
import sys
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[3]
DEFAULT_DIR = REPO_ROOT / "_fork/formal/lean"

AUDIT_FILES = frozenset(
    {
        "AxiomAudit.lean",
        "AxiomAuditModelTables.lean",
        "AxiomAuditTraceCheck.lean",
    }
)
CLI_FILES = frozenset({"ModelTables.lean", "TraceCheck.lean"})


def _is_cli_file(rel: str) -> bool:
    return rel in CLI_FILES or rel.startswith("Cli/")


def _is_core_file(rel: str) -> bool:
    return rel == "SubstrateFormal.lean" or rel.startswith("SubstrateFormal/")


def _is_std_import(mod: str) -> bool:
    return mod in ("Init", "Std") or mod.startswith(("Init.", "Std."))


def _is_allowed_import(rel: str, mod: str) -> bool:
    if _is_core_file(rel):
        return _is_std_import(mod) or mod == "SubstrateFormal" or mod.startswith("SubstrateFormal.")
    if _is_cli_file(rel):
        if _is_std_import(mod) or mod == "Lean.Data.Json":
            return True
        if mod.startswith("SubstrateFormal.") and mod.endswith("Model"):
            return True
        if rel in CLI_FILES and mod.startswith("Cli."):
            return True
        return False
    return not (mod == "Lean" or mod.startswith("Lean.") or mod.startswith("AxiomAudit"))


FORBIDDEN_ALL = re.compile(
    r"(?:\b("
    r"sorry|admit|axiom|native_decide|implemented_by|extern|csimp|unsafe|partial"
    r"|opaque|sorryAx|ofReduceBool|trustCompiler"
    r"|set_option|skipKernelTC|warningAsError|autoImplicit|relaxedAutoImplicit"
    r"|noncomputable|bv_decide|run_cmd|run_elab"
    r"|notation|macro|macro_rules|elab|elab_rules|syntax|instance|attribute"
    r"|infix|infixl|infixr|prefix|postfix"
    r")\b|(\+native)\b|(@\[[^\]]*\b(?:init|builtin_init|export)\b)|(\bnative\s*:=\s*true\b))"
)

FORBIDDEN_AUDIT = re.compile(
    r"(?:\b("
    r"sorry|admit|axiom|native_decide"
    r"|set_option|skipKernelTC|warningAsError|autoImplicit|relaxedAutoImplicit"
    r")\b|(\+native)\b)"
)

IMPORT_RE = re.compile(r"\bimport\s+(?:all\s+)?([A-Za-z0-9_.«»]+)")
_RAW_STR_START = re.compile(r'r(#*)"')
_HEX_DIGITS = frozenset("0123456789abcdefABCDEF")


def _is_ident_char(ch: str) -> bool:
    if not ch:
        return False
    return ch.isalnum() or ch in "_'!?«»" or 0x2070 <= ord(ch) <= 0x209F


def _blank(text: str) -> str:
    return "".join("\n" if c == "\n" else " " for c in text)


def _scan_char_literal(src: str, start: int) -> int:
    """Return the index just past a Lean char literal starting at `start`."""
    n = len(src)
    if start + 1 >= n:
        raise ValueError("unterminated char literal")
    if src[start + 1] == "\\":
        if start + 2 >= n:
            raise ValueError("unterminated char literal")
        esc = src[start + 2]
        if esc == "x":
            if start + 5 >= n or not all(c in _HEX_DIGITS for c in src[start + 3 : start + 5]):
                raise ValueError("unterminated or invalid hex char literal")
            close = start + 5
        elif esc == "u":
            if start + 7 >= n or not all(c in _HEX_DIGITS for c in src[start + 3 : start + 7]):
                raise ValueError("unterminated or invalid unicode char literal")
            close = start + 7
        else:
            close = start + 3
    else:
        if src[start + 1] == "'":
            raise ValueError("empty char literal")
        close = start + 2
    if close >= n or src[close] != "'":
        raise ValueError("unterminated char literal")
    return close + 1


def strip_comments_and_strings(src: str) -> str:
    """Replace Lean comments and literal text with spaces, preserving newlines.

    Expressions inside `{...}` of `s!"..."`, `m!"..."`, and `f!"..."` remain
    intact so they are scanned as code. Raises ValueError on any unterminated
    comment, string, char literal, or interpolation.
    """
    out: list[str] = []
    i = 0
    n = len(src)
    comment_depth = 0
    in_str = False
    in_istr = False
    in_raw: int | None = None
    pending_interp = False
    interp_stack: list[int] = []

    while i < n:
        ch = src[i]
        nxt = src[i + 1] if i + 1 < n else ""
        if comment_depth > 0:
            if ch == "/" and nxt == "-":
                comment_depth += 1
                out.append("  ")
                i += 2
            elif ch == "-" and nxt == "/":
                comment_depth -= 1
                out.append("  ")
                i += 2
            else:
                out.append("\n" if ch == "\n" else " ")
                i += 1
        elif in_raw is not None:
            if ch == '"' and src[i + 1 : i + 1 + in_raw] == "#" * in_raw:
                out.append(" " * (1 + in_raw))
                i += 1 + in_raw
                in_raw = None
            else:
                out.append("\n" if ch == "\n" else " ")
                i += 1
        elif in_str or in_istr:
            if ch == "\\":
                if i + 1 >= n:
                    raise ValueError("unterminated string literal")
                out.append(" " + ("\n" if nxt == "\n" else " "))
                i += 2
            elif ch == '"':
                in_str = False
                in_istr = False
                out.append(" ")
                i += 1
            elif in_istr and ch == "{":
                in_istr = False
                interp_stack.append(0)
                out.append(" ")
                i += 1
            else:
                out.append("\n" if ch == "\n" else " ")
                i += 1
        else:
            prev = src[i - 1] if i > 0 else ""
            if ch == "/" and nxt == "-":
                comment_depth = 1
                out.append("  ")
                i += 2
            elif ch == "-" and nxt == "-":
                while i < n and src[i] != "\n":
                    out.append(" ")
                    i += 1
            elif ch in ("«", "»"):
                raise ValueError("guillemet-escaped identifiers are disallowed")
            elif ch == "r" and not _is_ident_char(prev) and prev != "." and (rm := _RAW_STR_START.match(src, i)):
                pending_interp = False
                in_raw = len(rm.group(1))
                out.append(" " * (rm.end() - i))
                i = rm.end()
            elif (
                ch in ("s", "m", "f")
                and nxt == "!"
                and not _is_ident_char(prev)
                and prev != "."
                and not _is_ident_char(src[i + 2] if i + 2 < n else "")
            ):
                pending_interp = True
                out.append("  ")
                i += 2
            elif ch == '"':
                if pending_interp:
                    in_istr = True
                    pending_interp = False
                else:
                    in_str = True
                out.append(" ")
                i += 1
            elif ch == "'" and not _is_ident_char(prev):
                pending_interp = False
                end = _scan_char_literal(src, i)
                out.append(_blank(src[i:end]))
                i = end
            elif interp_stack and ch == "{":
                pending_interp = False
                interp_stack[-1] += 1
                out.append(ch)
                i += 1
            elif interp_stack and ch == "}":
                pending_interp = False
                if interp_stack[-1] == 0:
                    interp_stack.pop()
                    in_istr = True
                    out.append(" ")
                else:
                    interp_stack[-1] -= 1
                    out.append(ch)
                i += 1
            else:
                if not ch.isspace():
                    pending_interp = False
                out.append(ch)
                i += 1

    if comment_depth > 0:
        raise ValueError("unterminated block comment")
    if in_raw is not None:
        raise ValueError("unterminated raw string literal")
    if in_str:
        raise ValueError("unterminated string literal")
    if in_istr or interp_stack:
        raise ValueError("unterminated interpolated string literal")
    return "".join(out)


def _check_root_imports(root: Path, root_cleaned: str | None) -> list[str]:
    pkg_dir = root / "SubstrateFormal"
    root_file = root / "SubstrateFormal.lean"
    if not pkg_dir.is_dir():
        return []
    if not root_file.is_file():
        return [f"{root_file}: missing root module for {pkg_dir}"]
    if root_cleaned is None:
        return []
    imported = {
        m.group(1).replace("«", "").replace("»", "")
        for m in IMPORT_RE.finditer(root_cleaned)
    }
    findings: list[str] = []
    for path in sorted(pkg_dir.rglob("*.lean")):
        rel_parts = path.relative_to(root).with_suffix("").parts
        if ".lake" in rel_parts:
            continue
        mod = ".".join(rel_parts)
        if mod not in imported:
            findings.append(f"{root_file}: missing import {mod}")
    return findings


def _check_cli_imports(root: Path, cli_entry_cleaned: dict[str, str]) -> list[str]:
    cli_dir = root / "Cli"
    if not cli_dir.is_dir():
        return []
    imported: set[str] = set()
    for cleaned in cli_entry_cleaned.values():
        for m in IMPORT_RE.finditer(cleaned):
            imported.add(m.group(1).replace("«", "").replace("»", ""))
    findings: list[str] = []
    for path in sorted(cli_dir.rglob("*.lean")):
        rel_parts = path.relative_to(root).with_suffix("").parts
        if ".lake" in rel_parts:
            continue
        mod = ".".join(rel_parts)
        if mod not in imported:
            findings.append(f"{path}: CLI module {mod} is not imported by ModelTables.lean or TraceCheck.lean")
    return findings


def scan_dir(root: Path) -> list[str]:
    if not root.is_dir():
        return [f"{root}: directory does not exist"]
    files = sorted(
        p for p in root.rglob("*.lean") if ".lake" not in p.relative_to(root).parts
    )
    if not files:
        return [f"{root}: no .lean files found"]
    findings: list[str] = []
    root_cleaned: str | None = None
    cli_entry_cleaned: dict[str, str] = {}
    for path in files:
        rel = path.relative_to(root).as_posix()
        try:
            cleaned = strip_comments_and_strings(path.read_bytes().decode("utf-8"))
        except ValueError as exc:
            findings.append(f"{path}: {exc}")
            continue
        if rel == "SubstrateFormal.lean":
            root_cleaned = cleaned
        if rel in CLI_FILES:
            cli_entry_cleaned[rel] = cleaned
        pattern = FORBIDDEN_AUDIT if rel in AUDIT_FILES else FORBIDDEN_ALL
        for m in pattern.finditer(cleaned):
            tok = m.group(1) or m.group(2) or m.group(0)
            lineno = cleaned.count("\n", 0, m.start()) + 1
            col = m.start() - cleaned.rfind("\n", 0, m.start())
            findings.append(f"{path}:{lineno}:{col}: forbidden token {tok!r}")
        if rel not in AUDIT_FILES:
            for im in IMPORT_RE.finditer(cleaned):
                mod = im.group(1).replace("«", "").replace("»", "")
                if not _is_allowed_import(rel, mod):
                    lineno = cleaned.count("\n", 0, im.start()) + 1
                    col = im.start() - cleaned.rfind("\n", 0, im.start())
                    findings.append(
                        f"{path}:{lineno}:{col}: forbidden import {mod!r}"
                    )
    findings.extend(_check_root_imports(root, root_cleaned))
    findings.extend(_check_cli_imports(root, cli_entry_cleaned))
    return findings


def main() -> int:
    target = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else DEFAULT_DIR
    findings = scan_dir(target)
    if findings:
        print("check_lean_hygiene: failed:", file=sys.stderr)
        for f in findings:
            print(f"  - {f}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
