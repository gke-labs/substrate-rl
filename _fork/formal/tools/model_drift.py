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

"""Fail when source code described by a Lean 4 model changes unnoticed.

FORK-ONLY(substrate-rl): adapted from gke-labs/env-rl hack/verify/dafny_drift.py.

_fork/formal/modeled-code.json maps repository-relative source paths to
symbols and their {"models": ["Authz/AuthzModel.lean", ...], "sha256": "..."}
entries:

  - For .go files, godecls hashes each top-level declaration's Go tokens
    (comments, blank lines, and indentation ignored).
  - For .fga files, the symbol "*" hashes the file with `#` comment lines,
    blank lines, and trailing whitespace removed.
  - For .rs files, the symbol "*" hashes the file with `//` comment lines,
    blank lines, and trailing whitespace removed.

Because hashes depend on source tokens rather than commit SHAs, they survive
checkpoint rebases and flag upstream changes to modeled functions.

Usage: model_drift.py [--update] [--root DIR] [--manifest FILE] [--models-dir DIR]
"""

from __future__ import annotations

import argparse
import hashlib
import json
import re
import subprocess
import sys
import tempfile
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[3]
DEFAULT_MANIFEST = Path("_fork/formal/modeled-code.json")
DEFAULT_MODELS_DIR = Path("_fork/formal/lean/SubstrateFormal")
GODECLS = Path(__file__).resolve().parent / "godecls" / "main.go"
_MODEL_REL = re.compile(r"^[A-Za-z0-9_][A-Za-z0-9_./-]*\.lean$")


def _no_dups(pairs: list[tuple[str, object]]) -> dict[str, object]:
    out: dict[str, object] = {}
    for k, v in pairs:
        if k in out:
            raise ValueError(f"duplicate JSON key: {k!r}")
        out[k] = v
    return out


def _safe_rel(base: Path, rel: str) -> Path | None:
    if not rel or rel.startswith("/") or "\\" in rel:
        return None
    p = Path(rel)
    if p.is_absolute() or ".." in p.parts:
        return None
    resolved = (base / p).resolve()
    try:
        resolved.relative_to(base.resolve())
    except ValueError:
        return None
    return resolved


_ALT_LINE_SEPS = frozenset("\r\x0b\x0c\x1c\x1d\x1e\x85\u2028\u2029")


def _line_fingerprint(path: Path, comment_prefix: str) -> str:
    # Decode raw bytes and split strictly on LF so universal newlines and
    # Unicode line separators (such as CR, VT, or U+2028) cannot split or hide
    # a comment line differently from the target parser.
    text = path.read_bytes().decode("utf-8")
    kept: list[str] = []
    for raw in text.split("\n"):
        stripped = raw.rstrip(" \t")
        if not stripped:
            continue
        if stripped.lstrip(" \t").startswith(comment_prefix) and not any(
            ch in _ALT_LINE_SEPS for ch in stripped
        ):
            continue
        kept.append(stripped)
    return hashlib.sha256("\n".join(kept).encode("utf-8")).hexdigest()


def fga_fingerprint(path: Path) -> str:
    return _line_fingerprint(path, "#")


def rs_fingerprint(path: Path) -> str:
    return _line_fingerprint(path, "//")


def go_fingerprints(root: Path, rel_paths: list[str]) -> dict[str, dict[str, str]]:
    if not rel_paths:
        return {}
    # Build first because `go run main.go foo.go` treats trailing .go arguments
    # as additional source files to compile rather than program arguments.
    with tempfile.TemporaryDirectory(prefix="godecls-") as tmp:
        exe = Path(tmp) / "godecls"
        build = subprocess.run(
            ["go", "build", "-o", str(exe), str(GODECLS)],
            cwd=REPO_ROOT,
            capture_output=True,
            text=True,
            check=False,
        )
        if build.returncode != 0:
            raise RuntimeError(f"building godecls failed: {build.stderr.strip()}")
        proc = subprocess.run(
            [str(exe), *rel_paths],
            cwd=root,
            capture_output=True,
            text=True,
            check=False,
        )
    if proc.returncode != 0:
        raise RuntimeError(f"godecls failed: {proc.stderr.strip()}")
    return json.loads(proc.stdout)


def check(
    root: Path,
    manifest_path: Path,
    models_dir: Path,
    update: bool = False,
) -> tuple[list[str], list[str]]:
    """Return (structural_errors, drift_errors). Writes manifest only on clean update."""
    structural: list[str] = []
    drift: list[str] = []

    try:
        data = json.loads(
            manifest_path.read_text(encoding="utf-8"),
            object_pairs_hook=_no_dups,
        )
    except (OSError, ValueError) as exc:
        return [f"{manifest_path}: {exc}"], []

    if not isinstance(data, dict):
        return [f"{manifest_path}: top-level value must be a JSON object"], []
    if not data:
        structural.append(f"{manifest_path}: manifest must not be empty")

    existing_models: set[str] = set()
    if not models_dir.is_dir():
        structural.append(f"{models_dir}: models directory does not exist")
    else:
        for p in sorted(models_dir.rglob("*Model.lean")):
            existing_models.add(p.relative_to(models_dir).as_posix())
        if not existing_models:
            structural.append(f"{models_dir}: no *Model.lean files found")

    referenced_models: set[str] = set()
    go_files: list[str] = []
    fga_files: dict[str, Path] = {}
    rs_files: dict[str, Path] = {}

    for rel, symbols in data.items():
        resolved = _safe_rel(root, rel)
        if resolved is None:
            structural.append(f"{rel}: must be a relative path inside the repository")
            continue
        if not resolved.is_file():
            structural.append(f"{rel}: file does not exist")
            continue
        if not isinstance(symbols, dict) or not symbols:
            structural.append(f"{rel}: must map symbol names to entries")
            continue
        if rel.endswith(".go"):
            go_files.append(rel)
        elif rel.endswith(".fga"):
            fga_files[rel] = resolved
        elif rel.endswith(".rs"):
            rs_files[rel] = resolved
        else:
            structural.append(f"{rel}: unsupported extension (expected .go, .fga, or .rs)")
            continue

        for sym, entry in symbols.items():
            if not isinstance(entry, dict) or set(entry.keys()) != {"models", "sha256"}:
                structural.append(f"{rel}:{sym}: entry must have exact keys 'models' and 'sha256'")
                continue
            models = entry["models"]
            digest = entry["sha256"]
            if not isinstance(models, list) or not models or not all(isinstance(m, str) for m in models):
                structural.append(f"{rel}:{sym}: 'models' must be a non-empty list of strings")
                continue
            if not isinstance(digest, str):
                structural.append(f"{rel}:{sym}: 'sha256' must be a string")
                continue
            for m in models:
                mp = _safe_rel(models_dir, m) if _MODEL_REL.match(m) else None
                if mp is None or not mp.is_file():
                    structural.append(f"{rel}:{sym}: model {m!r} does not exist under {models_dir}")
                else:
                    referenced_models.add(m)

    for orphan in sorted(existing_models - referenced_models):
        structural.append(f"model {orphan} is not referenced by any entry in {manifest_path}")

    if structural:
        return structural, drift

    try:
        go_fps = go_fingerprints(root, go_files)
    except RuntimeError as exc:
        return [str(exc)], []

    for rel, symbols in data.items():
        assert isinstance(symbols, dict)
        if rel.endswith(".go"):
            fps = go_fps.get(rel, {})
        elif rel.endswith(".fga"):
            fps = {"*": fga_fingerprint(fga_files[rel])}
        else:
            fps = {"*": rs_fingerprint(rs_files[rel])}
        for sym, entry in symbols.items():
            assert isinstance(entry, dict)
            if sym not in fps:
                structural.append(f"{rel}:{sym}: symbol not found")
                continue
            actual = fps[sym]
            if entry["sha256"] != actual:
                if update:
                    entry["sha256"] = actual
                else:
                    models_str = ", ".join(entry["models"])
                    drift.append(
                        f"{rel}:{sym}: changed (models: {models_str}); "
                        f"expected {entry['sha256'][:12]}, got {actual[:12]}"
                    )

    if structural:
        return structural, drift

    if update:
        manifest_path.write_text(
            json.dumps(data, indent=2, sort_keys=True) + "\n",
            encoding="utf-8",
        )
    return [], drift


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--update", action="store_true", help="rewrite sha256 values in place")
    ap.add_argument("--root", type=Path, default=REPO_ROOT)
    ap.add_argument("--manifest", type=Path, default=None)
    ap.add_argument("--models-dir", type=Path, default=None)
    args = ap.parse_args()

    root = args.root.resolve()
    manifest = args.manifest.resolve() if args.manifest else root / DEFAULT_MANIFEST
    models_dir = args.models_dir.resolve() if args.models_dir else root / DEFAULT_MODELS_DIR

    structural, drift = check(root, manifest, models_dir, update=args.update)
    if structural:
        print("model_drift: structural errors (manifest not updated):", file=sys.stderr)
        for err in structural:
            print(f"  - {err}", file=sys.stderr)
    if drift:
        print("model_drift: modeled source changed; review the listed Lean models and run --update:", file=sys.stderr)
        for err in drift:
            print(f"  - {err}", file=sys.stderr)
    if structural or drift:
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
