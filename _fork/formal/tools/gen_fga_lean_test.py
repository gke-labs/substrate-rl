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

"""Unit tests for _fork/formal/tools/gen_fga_lean.py."""

from __future__ import annotations

import contextlib
import importlib.util
import io
from pathlib import Path
import sys
import tempfile
import unittest

TOOLS_DIR = Path(__file__).resolve().parent
SPEC = importlib.util.spec_from_file_location(
    "gen_fga_lean", TOOLS_DIR / "gen_fga_lean.py"
)
assert SPEC is not None and SPEC.loader is not None
gen = importlib.util.module_from_spec(SPEC)
sys.modules[SPEC.name] = gen
SPEC.loader.exec_module(gen)

HEADER = "model\n  schema 1.1\n"


class GenFgaLeanTest(unittest.TestCase):
    def test_repo_model_counts_and_determinism(self) -> None:
        src = gen.DEFAULT_INPUT.read_bytes().decode("utf-8")
        parsed = gen.parse_fga(src)
        self.assertEqual(parsed.schema_version, "1.1")
        self.assertEqual(len(parsed.types), 11)
        self.assertEqual(len(parsed.relations), 82)
        self.assertEqual(sum(1 for r in parsed.relations if r.is_can), 59)
        self.assertEqual(sum(1 for r in parsed.relations if not r.is_can), 23)
        self.assertEqual(parsed.max_depth, 5)

        first = gen.render_lean(parsed)
        second = gen.render_lean(gen.parse_fga(src))
        self.assertEqual(first, second)
        self.assertEqual(first, gen.DEFAULT_OUTPUT.read_bytes().decode("utf-8"))

    def test_left_associative_union_and_multi_direct(self) -> None:
        src = (
            HEADER
            + "type user\n"
            + "type node\n"
            + "type doc\n"
            + "  relations\n"
            + "    define owner: [user, node]\n"
            + "    define editor: [user]\n"
            + "    define can_get: [user] or editor or owner\n"
        )
        parsed = gen.parse_fga(src)
        self.assertEqual(parsed.max_depth, 2)
        out = gen.render_lean(parsed)
        self.assertIn("| .doc__owner => .direct [.user, .node]", out)
        self.assertIn(
            "| .doc__can_get => .union (.union (.direct [.user]) "
            "(.computed .doc__editor)) (.computed .doc__owner)",
            out,
        )

    def test_rejects_unsupported_and_malformed_inputs(self) -> None:
        cases = [
            ("empty", "", "empty model"),
            ("comments_only", "# just a comment\n\n", "empty model"),
            ("missing_model", "type user\n", "expected top-level 'model'"),
            ("missing_schema", "model\n", "missing 'schema 1.1'"),
            ("bad_schema", "model\n  schema 1.0\ntype user\n", "schema 1.1"),
            ("dup_model", HEADER + "model\n", "duplicate 'model'"),
            ("dup_schema", HEADER + "  schema 1.1\n", "duplicate 'schema'"),
            ("no_types", HEADER, "no types"),
            ("crlf", "model\r\n  schema 1.1\r\ntype user\r\n", "CR line endings"),
            ("bare_cr", "model\r  schema 1.1\rtype user\r", "CR line endings"),
            ("bare_cr_in_comment", HEADER + "# note\rtype user\n", "CR line endings"),
            ("tab", HEADER + "type user\n\trelations\n", "tabs"),
            ("bad_indent", HEADER + "type user\n   relations\n", "indentation"),
            ("unknown_top", HEADER + "foobar baz\n", "unsupported top-level"),
            ("module", HEADER + "module core\n", "modular"),
            ("extend", HEADER + "extend type user\n", "modular"),
            (
                "condition_decl",
                HEADER + "type user\ncondition ip_ok(x: string) {\n  x == \"1\"\n}\n",
                "condition",
            ),
            (
                "condition_with",
                HEADER + "type user\ntype doc\n  relations\n    define r: [user with cond]\n",
                "conditions",
            ),
            (
                "and_op",
                HEADER
                + "type user\ntype doc\n  relations\n"
                + "    define a: [user]\n    define b: [user]\n    define c: a and b\n",
                "'and'",
            ),
            (
                "but_not_op",
                HEADER
                + "type user\ntype doc\n  relations\n"
                + "    define a: [user]\n    define b: [user]\n    define c: a but not b\n",
                "'but not'",
            ),
            (
                "parens",
                HEADER
                + "type user\ntype doc\n  relations\n"
                + "    define a: [user]\n    define b: (a)\n",
                "parentheses",
            ),
            (
                "wildcard_typed",
                HEADER + "type user\ntype doc\n  relations\n    define r: [user:*]\n",
                "wildcards",
            ),
            (
                "wildcard_bare",
                HEADER + "type user\ntype doc\n  relations\n    define r: [*]\n",
                "wildcards",
            ),
            (
                "userset",
                HEADER
                + "type user\ntype grp\n  relations\n    define m: [user]\n"
                + "type doc\n  relations\n    define r: [grp#m]\n",
                "usersets",
            ),
            (
                "inline_comment",
                HEADER + "type user\ntype doc\n  relations\n    define r: [user] # note\n",
                "usersets and inline comments",
            ),
            ("dup_type", HEADER + "type user\ntype user\n", "duplicate type"),
            (
                "dup_relations_block",
                HEADER
                + "type user\ntype doc\n  relations\n    define a: [user]\n  relations\n",
                "duplicate 'relations'",
            ),
            (
                "empty_relations_block",
                HEADER + "type user\n  relations\n",
                "empty 'relations'",
            ),
            (
                "dup_relation",
                HEADER
                + "type user\ntype doc\n  relations\n"
                + "    define a: [user]\n    define a: [user]\n",
                "duplicate relation",
            ),
            (
                "define_outside_relations",
                HEADER + "type user\n    define a: [user]\n",
                "inside a 'relations' block",
            ),
            (
                "missing_colon",
                HEADER + "type user\ntype doc\n  relations\n    define a [user]\n",
                "missing ':'",
            ),
            (
                "empty_rhs",
                HEADER + "type user\ntype doc\n  relations\n    define a:   \n",
                "empty relation expression",
            ),
            (
                "empty_brackets",
                HEADER + "type user\ntype doc\n  relations\n    define a: []\n",
                "empty direct type list",
            ),
            (
                "unterminated_bracket",
                HEADER + "type user\ntype doc\n  relations\n    define a: [user\n",
                "unterminated '['",
            ),
            (
                "dup_direct_type",
                HEADER + "type user\ntype doc\n  relations\n    define a: [user, user]\n",
                "duplicate direct type",
            ),
            (
                "two_direct_clauses",
                HEADER
                + "type user\ntype node\ntype doc\n  relations\n"
                + "    define a: [user] or [node]\n",
                "multiple direct",
            ),
            (
                "direct_not_first",
                HEADER
                + "type user\ntype doc\n  relations\n"
                + "    define a: [user]\n    define b: a or [user]\n",
                "must appear first",
            ),
            (
                "missing_space_after_bracket",
                HEADER
                + "type user\ntype doc\n  relations\n"
                + "    define a: [user]\n    define b: [user]or a\n",
                "expected space after ']'",
            ),
            (
                "nbsp_in_rhs",
                HEADER
                + "type user\ntype doc\n  relations\n"
                + "    define a: [user]\n    define b: [user]\u00a0or a\n",
                "unexpected character",
            ),
            (
                "nbsp_between_idents",
                HEADER
                + "type user\ntype doc\n  relations\n"
                + "    define a: [user]\n    define b: a\u00a0or a\n",
                "unexpected character",
            ),
            (
                "trailing_or",
                HEADER + "type user\ntype doc\n  relations\n    define a: [user] or\n",
                "expected term after 'or'",
            ),
            (
                "trailing_junk",
                HEADER
                + "type user\ntype doc\n  relations\n"
                + "    define a: [user] extra\n",
                "expected 'or'",
            ),
            (
                "missing_from_target",
                HEADER + "type user\ntype doc\n  relations\n    define a: v from\n",
                "after 'from'",
            ),
            (
                "double_underscore",
                HEADER + "type user__bad\n",
                "must not contain '__'",
            ),
            (
                "reserved_ident",
                HEADER + "type prefix\n",
                "reserved type identifier",
            ),
            (
                "reserved_name",
                HEADER + "type name\n",
                "reserved type identifier",
            ),
            (
                "reserved_public",
                HEADER + "type public\n",
                "reserved type identifier",
            ),
            (
                "reserved_meta",
                HEADER + "type meta\n",
                "reserved type identifier",
            ),
            (
                "reserved_nonrec",
                HEADER + "type nonrec\n",
                "reserved type identifier",
            ),
            (
                "uppercase_ident",
                HEADER + "type User\n",
                "invalid type identifier",
            ),
            (
                "undefined_direct_type",
                HEADER + "type doc\n  relations\n    define a: [ghost]\n",
                "undefined type 'ghost'",
            ),
            (
                "undefined_computed_rel",
                HEADER + "type doc\n  relations\n    define a: missing\n",
                "undefined relation doc#missing",
            ),
            (
                "undefined_tupleset",
                HEADER + "type doc\n  relations\n    define a: v from parent\n",
                "undefined tupleset relation doc#parent",
            ),
            (
                "non_direct_tupleset",
                HEADER
                + "type user\ntype folder\n  relations\n    define v: [user]\n"
                + "type doc\n  relations\n"
                + "    define p0: [folder]\n    define p1: p0\n    define a: v from p1\n",
                "direct-only relation",
            ),
            (
                "multi_type_tupleset",
                HEADER
                + "type user\ntype f1\n  relations\n    define v: [user]\n"
                + "type f2\n  relations\n    define v: [user]\n"
                + "type doc\n  relations\n"
                + "    define p: [f1, f2]\n    define a: v from p\n",
                "multi-type tupleset",
            ),
            (
                "undefined_ttu_computed",
                HEADER
                + "type folder\ntype doc\n  relations\n"
                + "    define p: [folder]\n    define a: v from p\n",
                "undefined relation folder#v",
            ),
            (
                "self_cycle",
                HEADER + "type doc\n  relations\n    define a: a\n",
                "cyclic relation",
            ),
            (
                "ttu_cycle",
                HEADER
                + "type user\ntype folder\n  relations\n"
                + "    define parent: [folder]\n"
                + "    define viewer: [user] or viewer from parent\n",
                "cyclic relation",
            ),
        ]
        for sep in ("\x0b", "\x0c", "\x1c", "\x1d", "\x1e", "\x85", "\u2028", "\u2029"):
            cases.append(
                (
                    f"line_sep_in_comment_U+{ord(sep):04X}",
                    HEADER + f"type user\n# comment{sep}type extra\n",
                    f"U+{ord(sep):04X}",
                )
            )
        for name, src, want_substr in cases:
            with self.subTest(case=name):
                with self.assertRaises(gen.FgaParseError) as ctx:
                    gen.parse_fga(src)
                self.assertIn(want_substr, str(ctx.exception))

        with self.assertRaises(gen.FgaParseError):
            gen._check_ident("user\n", "type", 1)

    def test_deep_chain_and_cycle_iterative(self) -> None:
        n = 1200
        # Reverse order forces compute_depth to walk all 1200 nodes in one pass.
        rev_lines = [HEADER, "type user\n", "type doc\n", "  relations\n"]
        for i in range(n - 1, 0, -1):
            rev_lines.append(f"    define r{i}: r{i - 1}\n")
        rev_lines.append("    define r0: [user]\n")
        parsed = gen.parse_fga("".join(rev_lines))
        self.assertEqual(parsed.max_depth, n)
        self.assertEqual(len(parsed.relations), n)

        rev_lines[-1] = f"    define r0: r{n - 1}\n"
        with self.assertRaises(gen.FgaParseError) as ctx:
            gen.parse_fga("".join(rev_lines))
        self.assertIn("cyclic relation", str(ctx.exception))

    def test_cli_write_and_check(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            inp = tmp_path / "model.fga"
            out = tmp_path / "FgaGenerated.lean"
            inp.write_text(HEADER + "type user\n", encoding="utf-8")

            buf_out, buf_err = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(buf_out), contextlib.redirect_stderr(buf_err):
                self.assertEqual(
                    gen.main(["--input", str(inp), "--output", str(out), "--check"]), 1
                )

            with contextlib.redirect_stdout(buf_out), contextlib.redirect_stderr(buf_err):
                self.assertEqual(
                    gen.main(["--input", str(inp), "--output", str(out)]), 0
                )
                self.assertEqual(
                    gen.main(["--input", str(inp), "--output", str(out), "--check"]), 0
                )

            out.write_text(out.read_text(encoding="utf-8") + "-- drift\n", encoding="utf-8")
            with contextlib.redirect_stdout(buf_out), contextlib.redirect_stderr(buf_err):
                self.assertEqual(
                    gen.main(["--input", str(inp), "--output", str(out), "--check"]), 1
                )
            self.assertIn("out of date", buf_err.getvalue())

            # Adding a new relation changes the generated output deterministically.
            inp.write_text(
                HEADER + "type user\ntype doc\n  relations\n    define can_read: [user]\n",
                encoding="utf-8",
            )
            with contextlib.redirect_stdout(buf_out), contextlib.redirect_stderr(buf_err):
                self.assertEqual(
                    gen.main(["--input", str(inp), "--output", str(out)]), 0
                )
            out_bytes = out.read_bytes()
            self.assertNotIn(b"\r", out_bytes)
            self.assertIn("| doc__can_read", out_bytes.decode("utf-8"))

    def test_cli_rejects_non_lf_and_invalid_utf8(self) -> None:
        def run_cli(args: list[str]) -> tuple[int, str, str]:
            buf_out, buf_err = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(buf_out), contextlib.redirect_stderr(buf_err):
                rc = gen.main(args)
            return rc, buf_out.getvalue(), buf_err.getvalue()

        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            inp = tmp_path / "model.fga"
            out = tmp_path / "FgaGenerated.lean"
            valid_src = (HEADER + "type user\n").encode("utf-8")
            inp.write_bytes(valid_src)
            rc, _, err = run_cli(["--input", str(inp), "--output", str(out)])
            self.assertEqual(rc, 0, err)
            valid_out = out.read_bytes()
            self.assertNotIn(b"\r", valid_out)

            # CRLF and bare CR in --input must not be folded by universal newlines.
            for label, payload in [
                ("crlf_input", valid_src.replace(b"\n", b"\r\n")),
                ("bare_cr_input", valid_src.replace(b"\n", b"\r")),
                ("bare_cr_comment", (HEADER + "# note\rtype user\n").encode("utf-8")),
            ]:
                with self.subTest(case=label):
                    inp.write_bytes(payload)
                    rc, _, err = run_cli(["--input", str(inp), "--output", str(out), "--check"])
                    self.assertEqual(rc, 1)
                    self.assertIn("CR line endings", err)

            # Non-LF line separators inside comments must fail in CLI --check.
            for sep in ("\x0b", "\x0c", "\x1c", "\x1d", "\x1e", "\x85", "\u2028", "\u2029"):
                with self.subTest(case=f"cli_comment_U+{ord(sep):04X}"):
                    inp.write_bytes((HEADER + f"# note{sep}type user\n").encode("utf-8"))
                    rc, _, err = run_cli(["--input", str(inp), "--output", str(out), "--check"])
                    self.assertEqual(rc, 1)
                    self.assertIn(f"U+{ord(sep):04X}", err)

            # CRLF in --output must fail --check.
            inp.write_bytes(valid_src)
            out.write_bytes(valid_out.replace(b"\n", b"\r\n"))
            rc, _, err = run_cli(["--input", str(inp), "--output", str(out), "--check"])
            self.assertEqual(rc, 1)
            self.assertIn("out of date", err)

            # Invalid UTF-8 in --input and --output returns 1 cleanly.
            out.write_bytes(valid_out)
            inp.write_bytes(b"model\n  schema 1.1\n# \xff\xfe\ntype user\n")
            rc, _, err = run_cli(["--input", str(inp), "--output", str(out), "--check"])
            self.assertEqual(rc, 1)
            self.assertIn("reading", err)

            inp.write_bytes(valid_src)
            out.write_bytes(b"-- \xff\xfe\n")
            rc, _, err = run_cli(["--input", str(inp), "--output", str(out), "--check"])
            self.assertEqual(rc, 1)
            self.assertIn("reading", err)


if __name__ == "__main__":
    unittest.main()
