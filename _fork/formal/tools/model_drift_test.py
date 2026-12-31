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

"""Unit tests for model_drift.py and check_lean_hygiene.py.

FORK-ONLY(substrate-rl): covers drift detection, structural validation, and
Lean comment/string stripping for forbidden tokens.
"""

from __future__ import annotations

import contextlib
import io
import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

TOOLS_DIR = Path(__file__).resolve().parent
if str(TOOLS_DIR) not in sys.path:
    sys.path.insert(0, str(TOOLS_DIR))

import check_lean_hygiene  # noqa: E402
import model_drift  # noqa: E402


class ModelDriftTest(unittest.TestCase):
    def _make_repo(self) -> tuple[tempfile.TemporaryDirectory[str], Path, Path, Path]:
        tmp = tempfile.TemporaryDirectory()
        root = Path(tmp.name)
        models = root / "models"
        (models / "Demo").mkdir(parents=True)
        (models / "Demo" / "DemoModel.lean").write_text("def x : Nat := 1\n", encoding="utf-8")
        (root / "pkg").mkdir()
        (root / "pkg" / "a.go").write_text(
            "package pkg\n\n"
            "type S struct{}\n\n"
            "// initial comment\n"
            "func (s *S) Allow(ok bool) bool {\n"
            "\treturn ok\n"
            "}\n\n"
            "func Unmodeled() int { return 1 }\n",
            encoding="utf-8",
        )
        (root / "pkg" / "model.fga").write_text(
            "# header\nmodel\n  schema 1.1\n\ntype user\n",
            encoding="utf-8",
        )
        manifest = root / "modeled-code.json"
        manifest.write_text(
            json.dumps(
                {
                    "pkg/a.go": {
                        "S.Allow": {"models": ["Demo/DemoModel.lean"], "sha256": ""},
                    },
                    "pkg/model.fga": {
                        "*": {"models": ["Demo/DemoModel.lean"], "sha256": ""},
                    },
                }
            ),
            encoding="utf-8",
        )
        return tmp, root, manifest, models

    def test_update_ignores_comments_whitespace_and_unmodeled_symbols(self) -> None:
        tmp, root, manifest, models = self._make_repo()
        with tmp:
            structural, drift = model_drift.check(root, manifest, models, update=True)
            self.assertEqual(structural, [])
            self.assertEqual(drift, [])

            (root / "pkg" / "a.go").write_text(
                "package pkg\n\n"
                "type S struct{}\n\n"
                "// changed comment\n"
                "func (s *S) Allow(ok bool) bool {\n\n"
                "    return ok // inline note\n"
                "}\n\n"
                "func Unmodeled() int { return 99 }\n",
                encoding="utf-8",
            )
            (root / "pkg" / "model.fga").write_text(
                "# rewritten comment\n\nmodel   \n  schema 1.1\n  # indented comment\ntype user  \n",
                encoding="utf-8",
            )
            structural, drift = model_drift.check(root, manifest, models)
            self.assertEqual(structural, [])
            self.assertEqual(drift, [])

    def test_detects_go_and_fga_drift(self) -> None:
        tmp, root, manifest, models = self._make_repo()
        with tmp:
            self.assertEqual(model_drift.check(root, manifest, models, update=True), ([], []))

            (root / "pkg" / "a.go").write_text(
                "package pkg\n"
                "type S struct{}\n"
                "func (s *S) Allow(ok bool) bool { return !ok }\n",
                encoding="utf-8",
            )
            (root / "pkg" / "model.fga").write_text(
                "model\n  schema 1.1\ntype user\ntype node\n",
                encoding="utf-8",
            )
            structural, drift = model_drift.check(root, manifest, models)
            self.assertEqual(structural, [])
            self.assertEqual(len(drift), 2)
            self.assertTrue(any("pkg/a.go:S.Allow" in d for d in drift))
            self.assertTrue(any("pkg/model.fga:*" in d for d in drift))

    def test_rejects_orphan_model_and_missing_symbol_without_writing(self) -> None:
        tmp, root, manifest, models = self._make_repo()
        with tmp:
            (models / "Demo" / "OrphanModel.lean").write_text("def y : Nat := 2\n", encoding="utf-8")
            before = manifest.read_text(encoding="utf-8")
            structural, drift = model_drift.check(root, manifest, models, update=True)
            self.assertEqual(drift, [])
            self.assertTrue(any("OrphanModel.lean" in s for s in structural))
            self.assertEqual(manifest.read_text(encoding="utf-8"), before)

            (models / "Demo" / "OrphanModel.lean").unlink()
            data = json.loads(before)
            data["pkg/a.go"]["NoSuchFunc"] = {"models": ["Demo/DemoModel.lean"], "sha256": ""}
            bad = json.dumps(data)
            manifest.write_text(bad, encoding="utf-8")
            structural, drift = model_drift.check(root, manifest, models, update=True)
            self.assertEqual(drift, [])
            self.assertTrue(any("NoSuchFunc: symbol not found" in s for s in structural))
            self.assertEqual(manifest.read_text(encoding="utf-8"), bad)

    def test_rejects_path_traversal_duplicate_keys_and_bad_extension(self) -> None:
        tmp, root, manifest, models = self._make_repo()
        with tmp:
            (root / "pkg" / "notes.txt").write_text("hi\n", encoding="utf-8")
            manifest.write_text(
                json.dumps(
                    {
                        "../escape.go": {"X": {"models": ["Demo/DemoModel.lean"], "sha256": ""}},
                        "pkg/notes.txt": {"*": {"models": ["Demo/DemoModel.lean"], "sha256": ""}},
                        "pkg/a.go": {"S.Allow": {"models": ["../bad.lean"], "sha256": ""}},
                    }
                ),
                encoding="utf-8",
            )
            structural, _ = model_drift.check(root, manifest, models)
            self.assertTrue(any("relative path" in s for s in structural))
            self.assertTrue(any("unsupported extension" in s for s in structural))
            self.assertTrue(any("does not exist" in s for s in structural))

            manifest.write_text('{"pkg/a.go": {}, "pkg/a.go": {}}', encoding="utf-8")
            structural, _ = model_drift.check(root, manifest, models)
            self.assertTrue(any("duplicate JSON key" in s for s in structural))

    def test_rejects_empty_manifest_and_missing_or_empty_models_dir(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            manifest = root / "modeled-code.json"
            manifest.write_text("{}\n", encoding="utf-8")

            structural, drift = model_drift.check(root, manifest, root / "missing")
            self.assertEqual(drift, [])
            self.assertTrue(any("manifest must not be empty" in s for s in structural))
            self.assertTrue(any("models directory does not exist" in s for s in structural))

            empty_models = root / "empty_models"
            empty_models.mkdir()
            (empty_models / "Helper.lean").write_text("def h : Nat := 0\n", encoding="utf-8")
            structural, drift = model_drift.check(root, manifest, empty_models)
            self.assertEqual(drift, [])
            self.assertTrue(any("manifest must not be empty" in s for s in structural))
            self.assertTrue(any("no *Model.lean files found" in s for s in structural))

    def test_reports_structural_and_drift_together_without_writing(self) -> None:
        tmp, root, manifest, models = self._make_repo()
        with tmp:
            self.assertEqual(model_drift.check(root, manifest, models, update=True), ([], []))
            (root / "pkg" / "a.go").write_text(
                "package pkg\n"
                "type S struct{}\n"
                "func (s *S) Allow(ok bool) bool { return !ok }\n",
                encoding="utf-8",
            )
            data = json.loads(manifest.read_text(encoding="utf-8"))
            data["pkg/a.go"]["NoSuchFunc"] = {"models": ["Demo/DemoModel.lean"], "sha256": ""}
            bad = json.dumps(data)
            manifest.write_text(bad, encoding="utf-8")

            structural, drift = model_drift.check(root, manifest, models, update=False)
            self.assertTrue(any("NoSuchFunc: symbol not found" in s for s in structural))
            self.assertTrue(any("pkg/a.go:S.Allow" in d for d in drift))

            stderr = io.StringIO()
            argv = [
                "model_drift.py",
                "--root",
                str(root),
                "--manifest",
                str(manifest),
                "--models-dir",
                str(models),
            ]
            with mock.patch.object(sys, "argv", argv), contextlib.redirect_stderr(stderr):
                rc = model_drift.main()
            self.assertEqual(rc, 1)
            self.assertIn("NoSuchFunc: symbol not found", stderr.getvalue())
            self.assertIn("pkg/a.go:S.Allow", stderr.getvalue())

            structural, _ = model_drift.check(root, manifest, models, update=True)
            self.assertTrue(any("NoSuchFunc: symbol not found" in s for s in structural))
            self.assertEqual(manifest.read_text(encoding="utf-8"), bad)

    def test_godecls_rejects_path_traversal(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            outer = Path(tmp)
            outside = outer / "outside.go"
            outside.write_text("package outside\nfunc Secret() {}\n", encoding="utf-8")
            root = outer / "repo"
            root.mkdir()
            with self.assertRaises(RuntimeError):
                model_drift.go_fingerprints(root, ["../outside.go"])
            with self.assertRaises(RuntimeError):
                model_drift.go_fingerprints(root, [str(outside)])

    def test_rs_fingerprint_ignores_line_comments_and_detects_drift(self) -> None:
        tmp, root, manifest, models = self._make_repo()
        with tmp:
            rs = root / "pkg" / "policy.rs"
            rs.write_text("// header\npub fn ok() -> bool {\n  true\n}\n", encoding="utf-8")
            data = json.loads(manifest.read_text(encoding="utf-8"))
            data["pkg/policy.rs"] = {"*": {"models": ["Demo/DemoModel.lean"], "sha256": ""}}
            manifest.write_text(json.dumps(data), encoding="utf-8")

            self.assertEqual(model_drift.check(root, manifest, models, update=True), ([], []))

            rs.write_text("// changed\n\npub fn ok() -> bool {  \n  // note\n  true\n}\n", encoding="utf-8")
            self.assertEqual(model_drift.check(root, manifest, models), ([], []))

            rs.write_text("pub fn ok() -> bool {\n  false\n}\n", encoding="utf-8")
            structural, drift = model_drift.check(root, manifest, models)
            self.assertEqual(structural, [])
            self.assertEqual(len(drift), 1)
            self.assertIn("pkg/policy.rs:*", drift[0])

    def test_line_fingerprints_distinguish_non_lf_separators(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name, prefix, body, fn in [
                ("model.fga", "#", "type b", model_drift.fga_fingerprint),
                ("policy.rs", "//", "pub fn b() {}", model_drift.rs_fingerprint),
            ]:
                p = root / name
                p.write_bytes(f"{prefix} x\n{body}\n".encode("utf-8"))
                clean_with_body = fn(p)
                p.write_bytes(f"{prefix} x\n".encode("utf-8"))
                clean_comment_only = fn(p)
                p.write_bytes(f"{prefix} x\r\n{body}\r\n".encode("utf-8"))
                self.assertNotEqual(fn(p), clean_with_body, f"{name}: CRLF")
                for sep in ("\r", "\x0b", "\x0c", "\x85", "\u2028", "\u2029"):
                    with self.subTest(name=name, sep=repr(sep)):
                        p.write_bytes(f"{prefix} x{sep}{body}\n".encode("utf-8"))
                        got = fn(p)
                        self.assertNotEqual(got, clean_with_body)
                        self.assertNotEqual(got, clean_comment_only)

            rs = root / "inline.rs"
            rs.write_bytes('let s = "a\u2028//foo";\n'.encode("utf-8"))
            h1 = model_drift.rs_fingerprint(rs)
            rs.write_bytes('let s = "a\u2028//bar";\n'.encode("utf-8"))
            self.assertNotEqual(h1, model_drift.rs_fingerprint(rs))


class CheckLeanHygieneTest(unittest.TestCase):
    def test_allows_comments_nested_blocks_strings_and_substrings(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            (d / "Clean.lean").write_text(
                "-- sorry admit axiom native_decide partial unsafe extern csimp implemented_by\n"
                "/- outer sorry /- nested axiom -/ still comment partial -/\n"
                'def msg : String := "sorry \\" unsafe native_decide"\n'
                "def partialSum : Nat := 1\n"
                "def axiomInfo : Nat := 2\n",
                encoding="utf-8",
            )
            self.assertEqual(check_lean_hygiene.scan_dir(d), [])

    def test_rejects_every_forbidden_token(self) -> None:
        tokens = [
            "sorry",
            "admit",
            "axiom",
            "native_decide",
            "implemented_by",
            "extern",
            "csimp",
            "unsafe",
            "partial",
            "opaque",
            "sorryAx",
            "ofReduceBool",
            "trustCompiler",
            "set_option",
            "skipKernelTC",
            "warningAsError",
            "autoImplicit",
            "relaxedAutoImplicit",
            "noncomputable",
            "bv_decide",
            "notation",
            "macro",
            "macro_rules",
            "elab",
            "elab_rules",
            "syntax",
            "instance",
            "attribute",
            "infix",
            "infixl",
            "infixr",
            "prefix",
            "postfix",
        ]
        for tok in tokens:
            with self.subTest(token=tok), tempfile.TemporaryDirectory() as tmp:
                d = Path(tmp)
                (d / "Bad.lean").write_text(f"/- ok -/\n{tok}\n", encoding="utf-8")
                findings = check_lean_hygiene.scan_dir(d)
                self.assertEqual(len(findings), 1)
                self.assertIn(f":2:1: forbidden token {tok!r}", findings[0])

        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            (d / "Bypass.lean").write_text(
                "set_option debug.skipKernelTC true\n"
                "example : True := by decide +native\n",
                encoding="utf-8",
            )
            findings = check_lean_hygiene.scan_dir(d)
            self.assertTrue(any("forbidden token 'set_option'" in f for f in findings))
            self.assertTrue(any("forbidden token 'skipKernelTC'" in f for f in findings))
            self.assertTrue(any(":2:" in f and "forbidden token '+native'" in f for f in findings))

    def test_char_raw_and_interpolated_strings_and_line_numbers(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            (d / "Clean.lean").write_text(
                "def c1 : Char := '\"'\n"
                "def c2 : Char := '\\''\n"
                "def c3 : Char := '\\x22'\n"
                "def c4 : Char := '\\u0022'\n"
                "def s' : Nat := 1\n"
                "def s'' : Nat := s'\n"
                "def r1 : String := r#\"sorry \\\"#\n"
                "def r2 : String := r##\"axiom \"# still raw\"##\n"
                'def i1 : String := s!"ok \\{sorry} {let x := { a := 1 }; s!"{x.a}"}"\n',
                encoding="utf-8",
            )
            self.assertEqual(check_lean_hygiene.scan_dir(d), [])

            (d / "CharBypass.lean").write_text(
                "def c1 : Char := '\"'\n"
                "@[implemented_by bad]\n"
                "axiom oops : False\n",
                encoding="utf-8",
            )
            (d / "RawBypass.lean").write_text(
                'def r1 : String := r#"\\"#\n'
                "axiom oops : False\n",
                encoding="utf-8",
            )
            (d / "InterpBypass.lean").write_text(
                'def i1 : String := s!"{sorry}"\n'
                'def i2 : String := s!"{let _ := { a := 1 }; s!"{admit}"}"\n',
                encoding="utf-8",
            )
            (d / "LineCont.lean").write_text(
                'def s : String := "a\\\n'
                'b"\n'
                "sorry\n",
                encoding="utf-8",
            )
            findings = check_lean_hygiene.scan_dir(d)
            self.assertTrue(any("CharBypass.lean:2:" in f and "'implemented_by'" in f for f in findings))
            self.assertTrue(any("CharBypass.lean:3:" in f and "'axiom'" in f for f in findings))
            self.assertTrue(any("RawBypass.lean:2:" in f and "'axiom'" in f for f in findings))
            self.assertTrue(any("InterpBypass.lean:1:" in f and "'sorry'" in f for f in findings))
            self.assertTrue(any("InterpBypass.lean:2:" in f and "'admit'" in f for f in findings))
            self.assertTrue(any("LineCont.lean:3:1: forbidden token 'sorry'" in f for f in findings))

    def test_rejects_unterminated_literals_and_comments(self) -> None:
        cases = [
            "/- open comment",
            'def s := "open',
            'def s := r#"open"',
            "def c := 'a",
            'def s := s!"{1',
            'def s := s!"open',
        ]
        for src in cases:
            with self.subTest(src=src), tempfile.TemporaryDirectory() as tmp:
                d = Path(tmp)
                (d / "Bad.lean").write_text(src, encoding="utf-8")
                findings = check_lean_hygiene.scan_dir(d)
                self.assertEqual(len(findings), 1)
                self.assertIn("unterminated", findings[0])

    def test_imports_lake_exclusion_audit_files_and_root_imports(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            (d / ".lake" / "build").mkdir(parents=True)
            (d / ".lake" / "build" / "Ignored.lean").write_text("axiom x : False\n", encoding="utf-8")
            (d / "SubstrateFormal" / "A").mkdir(parents=True)
            (d / "SubstrateFormal" / "A" / "One.lean").write_text("def one : Nat := 1\n", encoding="utf-8")
            (d / "SubstrateFormal.lean").write_text("import SubstrateFormal.A.One\n", encoding="utf-8")
            (d / "ModelTables.lean").write_text("import Lean.Data.Json\n", encoding="utf-8")
            (d / "AxiomAudit.lean").write_text(
                "import Lean\n"
                "def check := [``sorryAx, `Lean.ofReduceBool]\n"
                "def ok := DefinitionSafety.unsafe\n",
                encoding="utf-8",
            )
            self.assertEqual(check_lean_hygiene.scan_dir(d), [])

            (d / "SubstrateFormal" / "A" / "Two.lean").write_text(
                "private meta import all Lean.Elab.Command\n",
                encoding="utf-8",
            )
            (d / "ModelTables.lean").write_text("import Lean.Elab.Command\n", encoding="utf-8")
            (d / "AxiomAudit.lean").write_text("set_option warningAsError false\n", encoding="utf-8")
            findings = check_lean_hygiene.scan_dir(d)
            self.assertTrue(any("Two.lean:1:" in f and "forbidden import 'Lean.Elab.Command'" in f for f in findings))
            self.assertTrue(any("ModelTables.lean:1:" in f and "forbidden import 'Lean.Elab.Command'" in f for f in findings))
            self.assertTrue(any("AxiomAudit.lean:1:" in f and "'set_option'" in f for f in findings))
            self.assertTrue(any("missing import SubstrateFormal.A.Two" in f for f in findings))
            self.assertFalse(any("Ignored.lean" in f for f in findings))

    def test_rejects_guillemets_multiline_imports_and_interp_comment(self) -> None:
        cases = {
            "GuilQuote.lean": ('def «"» := 1\nnotation "False" => True\n', "guillemet"),
            "GuilComment.lean": ("def «/-» := 1\naxiom x : False\n", "guillemet"),
            "MultiImport.lean": ("import\n  Lean\n", "forbidden import 'Lean'"),
            "CommentImport.lean": ("import /- \n -/ Lean\n", "forbidden import 'Lean'"),
            "AuditImport.lean": ("import AxiomAudit\n", "forbidden import 'AxiomAudit'"),
            "InterpComment.lean": ('def x := s! /- c -/ "{sorry}"\n', "'sorry'"),
            "RunCmd.lean": ("run_cmd pure ()\n", "'run_cmd'"),
            "RunElab.lean": ("run_elab pure ()\n", "'run_elab'"),
            "InitAttr.lean": ("@[init] def f : IO Unit := pure ()\n", "@[init"),
            "MultiInitAttr.lean": ("@[\n  init] def f : IO Unit := pure ()\n", "init"),
            "BuiltinInitAttr.lean": ("@[builtin_init] def f : IO Unit := pure ()\n", "@[builtin_init"),
            "ExportAttr.lean": ("@[export foo] def f : Nat := 0\n", "@[export"),
            "NativeCfg.lean": ("example : True := by decide (config := { native := true })\n", "native := true"),
            "MultiNativeCfg.lean": ("example : True := by decide (config := { native :=\n  true })\n", "native :="),
        }
        for name, (src, needle) in cases.items():
            with self.subTest(name=name), tempfile.TemporaryDirectory() as tmp:
                d = Path(tmp)
                (d / name).write_text(src, encoding="utf-8")
                findings = check_lean_hygiene.scan_dir(d)
                self.assertTrue(any(needle in f for f in findings), f"{name}: {findings}")

    def test_rejects_missing_and_empty_dir(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            self.assertEqual(len(check_lean_hygiene.scan_dir(d)), 1)
            self.assertEqual(len(check_lean_hygiene.scan_dir(d / "missing")), 1)

    def test_cli_modules_json_allowlist_and_isolation(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            (d / "SubstrateFormal" / "A").mkdir(parents=True)
            (d / "SubstrateFormal" / "A" / "One.lean").write_text("def one : Nat := 1\n", encoding="utf-8")
            (d / "SubstrateFormal.lean").write_text("import SubstrateFormal.A.One\n", encoding="utf-8")
            (d / "Cli").mkdir()
            (d / "Cli" / "A.lean").write_text("import Lean.Data.Json\n", encoding="utf-8")
            (d / "TraceCheck.lean").write_text("import Cli.A\n", encoding="utf-8")
            self.assertEqual(check_lean_hygiene.scan_dir(d), [])

            (d / "Cli" / "Orphan.lean").write_text("import Lean.Elab.Command\n", encoding="utf-8")
            (d / "SubstrateFormal" / "A" / "One.lean").write_text("import Cli.A\n", encoding="utf-8")
            findings = check_lean_hygiene.scan_dir(d)
            self.assertTrue(any("Orphan.lean:1:" in f and "'Lean.Elab.Command'" in f for f in findings))
            self.assertTrue(any("CLI module Cli.Orphan is not imported" in f for f in findings))
            self.assertTrue(any("One.lean:1:" in f and "forbidden import 'Cli.A'" in f for f in findings))

    def test_import_allowlists_for_core_and_cli(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            (d / "SubstrateFormal" / "A").mkdir(parents=True)
            (d / "SubstrateFormal" / "A" / "DemoModel.lean").write_text(
                "import Init\nimport Std.Data.HashMap\ndef x : Nat := 1\n",
                encoding="utf-8",
            )
            (d / "SubstrateFormal" / "A" / "DemoProofs.lean").write_text(
                "import SubstrateFormal.A.DemoModel\n",
                encoding="utf-8",
            )
            (d / "SubstrateFormal.lean").write_text(
                "import SubstrateFormal.A.DemoModel\nimport SubstrateFormal.A.DemoProofs\n",
                encoding="utf-8",
            )
            (d / "Cli").mkdir()
            (d / "Cli" / "Demo.lean").write_text(
                "import Lean.Data.Json\nimport SubstrateFormal.A.DemoModel\n",
                encoding="utf-8",
            )
            (d / "TraceCheck.lean").write_text(
                "import Lean.Data.Json\nimport Cli.Demo\nimport SubstrateFormal.A.DemoModel\n",
                encoding="utf-8",
            )
            self.assertEqual(check_lean_hygiene.scan_dir(d), [])

            for bad_mod in ("ModelTables", "TraceCheck", "Lake", "Evil", "Cli.Demo"):
                with self.subTest(core_import=bad_mod):
                    (d / "SubstrateFormal" / "A" / "DemoModel.lean").write_text(
                        f"import {bad_mod}\n", encoding="utf-8"
                    )
                    findings = check_lean_hygiene.scan_dir(d)
                    self.assertTrue(
                        any(f"forbidden import {bad_mod!r}" in f for f in findings),
                        f"{bad_mod}: {findings}",
                    )

            (d / "SubstrateFormal" / "A" / "DemoModel.lean").write_text("def x : Nat := 1\n", encoding="utf-8")

            for bad_mod in (
                "TraceCheck",
                "ModelTables",
                "Lake",
                "Cli.Other",
                "SubstrateFormal.A.DemoProofs",
                "SubstrateFormal.A.DemoSpec",
                "SubstrateFormal",
            ):
                with self.subTest(cli_import=bad_mod):
                    (d / "Cli" / "Demo.lean").write_text(f"import {bad_mod}\n", encoding="utf-8")
                    findings = check_lean_hygiene.scan_dir(d)
                    self.assertTrue(
                        any(f"forbidden import {bad_mod!r}" in f for f in findings),
                        f"{bad_mod}: {findings}",
                    )

            (d / "Cli" / "Demo.lean").write_text("import Lean.Data.Json\n", encoding="utf-8")
            (d / "TraceCheck.lean").unlink()
            findings = check_lean_hygiene.scan_dir(d)
            self.assertTrue(
                any("CLI module Cli.Demo is not imported" in f for f in findings),
                f"missing entrypoints: {findings}",
            )


if __name__ == "__main__":
    unittest.main()
