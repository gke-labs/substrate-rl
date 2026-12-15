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

"""Unit and CLI tests for _fork/tools/api_audit."""

import contextlib
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest

TOOLS_DIR = os.path.dirname(os.path.abspath(__file__))
REPO_ROOT = os.path.abspath(os.path.join(TOOLS_DIR, "..", ".."))
PACKAGE_DIR = os.path.join(TOOLS_DIR, "api_audit")

sys.path.insert(0, TOOLS_DIR)
from api_audit import __main__ as cli  # noqa: E402
from api_audit import audit, proto  # noqa: E402


@contextlib.contextmanager
def chdir(path):
    prev = os.getcwd()
    os.chdir(path)
    try:
        yield
    finally:
        os.chdir(prev)


def _git(cwd, *args):
    res = subprocess.run(["git", *args], cwd=cwd, capture_output=True, text=True, check=True)
    return res.stdout.strip()


def _write(root, relpath, content):
    full = os.path.join(root, relpath)
    os.makedirs(os.path.dirname(full), exist_ok=True)
    with open(full, "w", encoding="utf-8") as f:
        f.write(content)


def _commit_all(root, message):
    _git(root, "add", "-A")
    _git(root, "commit", "-m", message)
    return _git(root, "rev-parse", "HEAD")


class ParseProtoTest(unittest.TestCase):
    def test_parses_messages_oneofs_maps_enums_rpcs_reserved_and_aliases(self):
        src = '''
        syntax = "proto3";
        package example.v1;
        option go_package = "example.com/v1;examplev1";

        // string ignored = 99;
        /* message Fake { int32 nope = 1; } */
        extend google.protobuf.MethodOptions {
          string resource = 50001;
        }

        message Empty {}

        message Outer {
          reserved 3, 5 to 7;
          reserved "legacy";
          string url = 1 [(opt) = { pattern: "https://example.com" }, json_name = "customUrl"];
          map<string, string> labels = 2;
          oneof source {
            string inline = 4;
            Nested nested = 8;
          }
          message Nested {
            optional int64 count = 1;
          }
          enum Mode {
            option allow_alias = true;
            reserved -10 to -1;
            reserved "OLD_MODE";
            MODE_UNSPECIFIED = 0;
            MODE_FAST = 1;
            MODE_QUICK = 1;
          }
        }

        service Control {
          rpc Get(Outer) returns (Outer) {
            option (resource) = "Outer";
          }
          rpc Watch(stream Outer) returns (stream Outer) {}
        }
        '''
        parsed = proto.parse_proto(src)
        self.assertEqual(
            parsed["meta"],
            {"syntax": "proto3", "package": "example.v1", "go_package": "example.com/v1;examplev1"},
        )
        self.assertEqual(parsed["messages"], {"Empty", "Outer", "Outer.Nested"})
        self.assertEqual(parsed["fields"][("Outer", 1)], ("url", "string", "", "", "customUrl"))
        self.assertEqual(parsed["fields"][("Outer", 2)], ("labels", "map<string,string>", "map", "", ""))
        self.assertEqual(parsed["fields"][("Outer", 4)], ("inline", "string", "", "source", ""))
        self.assertEqual(parsed["fields"][("Outer.Nested", 1)], ("count", "int64", "optional", "", ""))
        self.assertEqual(parsed["fields"][("extend:google.protobuf.MethodOptions", 50001)], ("resource", "string", "", "", ""))
        self.assertEqual(parsed["enums"][("Outer.Mode", 1)], ("MODE_FAST", "MODE_QUICK"))
        self.assertEqual(parsed["rpcs"][("Control", "Get")], ("Outer", "Outer"))
        self.assertEqual(parsed["rpcs"][("Control", "Watch")], ("stream Outer", "stream Outer"))
        self.assertTrue(proto.tag_is_reserved(parsed["reserved"], "Outer.Mode", -5))
        self.assertTrue(proto.tag_is_reserved(parsed["reserved"], "Outer", 6))
        self.assertFalse(proto.tag_is_reserved(parsed["reserved"], "Outer", 4))
        self.assertEqual(parsed["reserved_names"]["Outer"], {"legacy"})
        self.assertEqual(parsed["reserved_names"]["Outer.Mode"], {"OLD_MODE"})

    def test_syntax_error_fails_closed(self):
        with self.assertRaises(ValueError) as ctx:
            proto.parse_proto('syntax = "proto3";\nmessage Broken { string = ; }\n', "abc12345:api/bad.proto")
        self.assertIn("abc12345:api/bad.proto", str(ctx.exception))


class GitAuditTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.repo = self.tmp.name
        _git(self.repo, "init", "-b", "base")
        _git(self.repo, "config", "user.name", "Test")
        _git(self.repo, "config", "user.email", "test@example.com")
        _git(self.repo, "config", "commit.gpgsign", "false")
        _git(self.repo, "config", "tag.gpgsign", "false")

        _write(self.repo, "cmd/ateapi/internal/store/atepg/migrations/000001_initial.sql", "-- +goose Up\nCREATE TABLE t (id int);\n")
        _write(self.repo, "pkg/postgressetup/setup.sql", "CREATE ROLE ate;\n")
        _write(self.repo, "cmd/ateapi/internal/authz/model.fga", "model\n  schema 1.1\n")
        _write(
            self.repo,
            "api/ateapi/v1/ateapi.proto",
            'syntax = "proto3";\n'
            + 'message ResourceRequirements {\n  string limits = 1;\n}\n'
            + 'enum Mode {\n  MODE_UNSPECIFIED = 0;\n  MODE_OLD = 1;\n}\n'
            + 'service Control {\n  rpc Keep(ResourceRequirements) returns (ResourceRequirements) {}\n'
            + '  rpc DropMe(ResourceRequirements) returns (ResourceRequirements) {}\n}\n',
        )
        _write(self.repo, "internal/preview/preview.go", 'package preview\ntype Gate string\nconst (\n\tGateIngressCache Gate = "IngressCache"\n)\nvar realGates = map[Gate]int{GateIngressCache: 1}\n')
        _write(self.repo, "manifests/ate-install/sandboxconfig-validation.yaml", 'message: "cloud-hypervisor only"\n')
        _write(self.repo, "api/infra/k8s/ate/v1/workerpool_types.go", 'package v1\ntype Spec struct {\n\tOld string `json:"old"`\n}\n')
        _write(self.repo, "cmd/ateapi/main.go", 'package main\nfunc main() {}\n')
        _write(self.repo, "internal/compat/compat.go", 'package compat\nvar x = VersionedSandboxCompat{}\n')
        self.base_sha = _commit_all(self.repo, "upstream release base")

    def tearDown(self):
        self.tmp.cleanup()

    def _write_ledger(self, base_sha, queue_rows=None):
        rows = queue_rows or [
            "| #42 | Test feature | soft | 2026-12-14 | [substrate#999](https://github.com/agent-substrate/substrate/pull/999) | N/A | @tester | Test |"
        ]
        _write(
            self.repo,
            "_fork/divergence.md",
            "# Fork Divergence Ledger\n\n## Divergences\n\n"
            + "| Commit(s) | Description | Kind | Added Date | Upstream | Depends on | Maintainer | Notes |\n"
            + "| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |\n\n"
            + "## Checkpoint Queue\n\n"
            + "| PR | Description | Kind | Added Date | Upstream | Depends on | Maintainer | Notes |\n"
            + "| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |\n"
            + "\n".join(rows)
            + "\n\n## Base\n\n- **Branch:** `substrate-1.1`\n"
            + f"- **Upstream base:** v1.1.0-rc.1 ([`{base_sha[:8]}`](https://github.com/gke-labs/substrate-rl/commit/{base_sha}))\n",
        )

    def test_postgres_and_proto_collisions_including_renames_name_tags_rpcs_and_new_files(self):
        _git(self.repo, "checkout", "-b", "upstream-main", self.base_sha)
        _write(self.repo, "cmd/ateapi/internal/store/atepg/migrations/000002_upstream_ext.sql", "-- +goose Up\nCREATE TABLE up (id int);\n")
        _write(
            self.repo,
            "api/ateapi/v1/ateapi.proto",
            'syntax = "proto3";\n'
            + 'message ResourceRequirements {\n  string limits = 1;\n  string burst = 2;\n  reserved 3;\n  reserved "blocked_name";\n  int64 renamed_tag = 5;\n}\n'
            + 'enum Mode {\n  MODE_UNSPECIFIED = 0;\n  reserved 1;\n  MODE_UPSTREAM = 2;\n}\n'
            + 'service Control {\n  rpc Keep(ResourceRequirements) returns (ResourceRequirements) {}\n'
            + '  rpc DropMe(ResourceRequirements) returns (ResourceRequirements) {}\n'
            + '  rpc SharedAdd(ResourceRequirements) returns (ResourceRequirements) {}\n}\n',
        )
        _write(self.repo, "api/ateapi/v1/extra.proto", 'syntax = "proto3";\nmessage Extra { string up = 1; }\n')
        _write(self.repo, "api/ateapi/v1/cherry.proto", 'syntax = "proto3";\nmessage Cherry { string ok = 1; }\n')
        up_sha = _commit_all(self.repo, "upstream main advances")

        _git(self.repo, "checkout", "-b", "dev", self.base_sha)
        self._write_ledger(self.base_sha)
        # Rename migration 000001 (D + A same version) + colliding 000002 + non-Goose SQL + setup.sql
        os.remove(os.path.join(self.repo, "cmd/ateapi/internal/store/atepg/migrations/000001_initial.sql"))
        _write(self.repo, "cmd/ateapi/internal/store/atepg/migrations/000001_renamed.sql", "-- +goose Up\nCREATE TABLE t (id int);\n")
        _write(self.repo, "cmd/ateapi/internal/store/atepg/migrations/000002_fork_only.sql", "-- +goose Up\nCREATE TABLE fork_t (id int);\n")
        _write(self.repo, "cmd/ateapi/internal/store/atepg/migrations/hotfix.sql", "ALTER TABLE t ADD COLUMN x int;\n")
        _write(self.repo, "pkg/postgressetup/setup.sql", "CREATE ROLE ate;\nCREATE ROLE extra;\n")
        _write(self.repo, "cmd/ateapi/internal/authz/model.fga", "model\n  schema 1.1\ntype actor\n")
        # Proto edits: cardinality change on tag 1, colliding tag 2, reserved tag 3, same-name-different-tag (4 vs 5),
        # unclaimed tag 6, enum rename against reserved 1, enum value colliding on 2, removed RPC, matching RPC add.
        _write(
            self.repo,
            "api/ateapi/v1/ateapi.proto",
            'syntax = "proto3";\n'
            + 'message ResourceRequirements {\n  repeated string limits = 1;\n  int64 requests = 2;\n  int64 extra = 3;\n  int64 renamed_tag = 4;\n  int64 unclaimed = 6;\n  string blocked_name = 7;\n}\n'
            + 'enum Mode {\n  MODE_UNSPECIFIED = 0;\n  MODE_FORK = 1;\n  MODE_ALT = 2;\n}\n'
            + 'service Control {\n  rpc Keep(ResourceRequirements) returns (ResourceRequirements) {}\n'
            + '  rpc SharedAdd(ResourceRequirements) returns (ResourceRequirements) {}\n}\n',
        )
        _write(self.repo, "api/ateapi/v1/extra.proto", 'syntax = "proto3";\nmessage Extra { int64 fork = 1; }\n')
        _write(self.repo, "api/ateapi/v1/cherry.proto", 'syntax = "proto3";\nmessage Cherry { string ok = 1; }\n')
        _write(self.repo, "api/ateapi/v1/ateapi.pb.go", "package ateapiv1\ntype VersionedSandboxCompat struct{}\n")
        dev_sha = _commit_all(self.repo, "feat: test fork changes (#2853) (#42)")

        with chdir(self.repo):
            data = cli.run_scan(None, dev_sha, up_sha)
        by_id = {f.id: f for f in data["findings"]}

        # Distinct IDs for renamed migration, non-Goose SQL, setup.sql, model.fga
        self.assertEqual(by_id["pg:000001_initial.sql"].upstream_status, "COLLISION")
        self.assertEqual(by_id["pg:000001_initial.sql"].change_type, "breaking")
        self.assertEqual(by_id["pg:000001_renamed.sql"].upstream_status, "COLLISION")
        self.assertEqual(by_id["pg:000002_fork_only.sql"].upstream_status, "COLLISION")
        # Even additive fork-only migrations under migrations/ are breaking (no Goose Down / out-of-order)
        self.assertEqual(by_id["pg:hotfix.sql"].change_type, "breaking")
        self.assertEqual(by_id["pg:setup.sql"].change_type, "addition")
        self.assertIn("authz:model.fga", by_id)

        # Last (#N) only treated as fork PR (#2853 ignored)
        self.assertEqual(by_id["pg:000002_fork_only.sql"].prs, ["#42"])
        self.assertEqual(by_id["pg:000002_fork_only.sql"].maintainers, ["@tester"])

        # Proto checks
        changed_f1 = by_id["proto:api/ateapi/v1/ateapi.proto:ResourceRequirements.tag1:changed"]
        self.assertIn("repeated string limits", changed_f1.detail)
        self.assertEqual(changed_f1.upstream_status, "COLLISION")
        self.assertEqual(by_id["proto:api/ateapi/v1/ateapi.proto:ResourceRequirements.requests=2"].upstream_status, "COLLISION")
        self.assertEqual(by_id["proto:api/ateapi/v1/ateapi.proto:ResourceRequirements.extra=3"].upstream_status, "COLLISION")
        # Same field name at different tag upstream (4 vs 5) -> COLLISION
        self.assertEqual(by_id["proto:api/ateapi/v1/ateapi.proto:ResourceRequirements.renamed_tag=4"].upstream_status, "COLLISION")
        self.assertEqual(by_id["proto:api/ateapi/v1/ateapi.proto:ResourceRequirements.unclaimed=6"].upstream_status, "unclaimed on upstream/main")
        self.assertEqual(by_id["proto:api/ateapi/v1/ateapi.proto:ResourceRequirements.unclaimed=6"].change_type, "addition")
        self.assertEqual(by_id["proto:api/ateapi/v1/ateapi.proto:ResourceRequirements.blocked_name=7"].upstream_status, "COLLISION")
        self.assertEqual(by_id["proto:api/ateapi/v1/ateapi.proto:ResourceRequirements.blocked_name=7"].change_type, "breaking")
        # Enum rename against reserved 1 -> COLLISION (not matches!)
        self.assertEqual(by_id["proto:api/ateapi/v1/ateapi.proto:Mode=1:changed"].upstream_status, "COLLISION")
        self.assertEqual(by_id["proto:api/ateapi/v1/ateapi.proto:Mode.MODE_ALT=2"].upstream_status, "COLLISION")
        # RPC removal still upstream -> differs (not unclaimed) and breaking; identical RPC add -> matches
        self.assertEqual(by_id["proto:api/ateapi/v1/ateapi.proto:Control.DropMe:removed"].upstream_status, "differs from upstream/main")
        self.assertEqual(by_id["proto:api/ateapi/v1/ateapi.proto:Control.DropMe:removed"].change_type, "breaking")
        self.assertEqual(by_id["proto:api/ateapi/v1/ateapi.proto:Control.SharedAdd"].upstream_status, "matches upstream/main")
        # Newly added proto colliding with upstream/main gets per-tag COLLISION; identical cherry-pick matches
        self.assertEqual(by_id["proto:api/ateapi/v1/extra.proto:Extra.fork=1"].upstream_status, "COLLISION")
        self.assertEqual(by_id["proto:api/ateapi/v1/cherry.proto:new-file"].upstream_status, "matches upstream/main")
        self.assertEqual(data["change_type"], "breaking")
        # Change Types legend is the first ## section and inventory uses nested bullets (no tables)
        scan_md = audit.render_scan_markdown(data)
        self.assertEqual(re.findall(r"^## .+$", scan_md, re.MULTILINE)[0], "## Change Types")
        self.assertIn("- **Change type:** `breaking`", scan_md)
        self.assertIn("  - **Upstream Status:** ", scan_md)
        self.assertIn("  - **Origin:** ", scan_md)
        self.assertIn("): feat: test fork changes (#2853) (#42)", scan_md)
        self.assertNotIn("· #42", scan_md)
        self.assertIn("  - **Notes:** ", scan_md)
        self.assertNotIn("| :--- |", scan_md)
        # Generated .pb.go ignored by snapshot compat scanner
        self.assertNotIn("snap:api/ateapi/v1/ateapi.pb.go", by_id)

    def test_postgres_cherry_pick_matches_upstream_main(self):
        sql = "-- +goose Up\nCREATE TABLE up (id int);\n"
        _git(self.repo, "checkout", "-b", "upstream-main", self.base_sha)
        _write(self.repo, "cmd/ateapi/internal/store/atepg/migrations/000002_upstream_ext.sql", sql)
        up_sha = _commit_all(self.repo, "upstream migration")

        _git(self.repo, "checkout", "-b", "dev", self.base_sha)
        self._write_ledger(self.base_sha)
        _write(self.repo, "cmd/ateapi/internal/store/atepg/migrations/000002_upstream_ext.sql", sql)
        dev_sha = _commit_all(self.repo, "cherry-pick upstream migration (#42)")

        for run_cwd in (self.repo, os.path.join(self.repo, "_fork")):
            with chdir(run_cwd):
                data = cli.run_scan(None, dev_sha, up_sha)
            by_id = {f.id: f for f in data["findings"]}
            self.assertEqual(
                by_id["pg:000002_upstream_ext.sql"].upstream_status,
                "matches upstream/main",
                msg=f"wrong status from cwd={run_cwd}",
            )
            self.assertEqual(by_id["pg:000002_upstream_ext.sql"].change_type, "addition")

        # Without upstream/main proof, even an added migration is conservatively breaking.
        with chdir(self.repo):
            no_up = cli.run_scan(None, dev_sha, "")
        self.assertEqual(no_up["change_type"], "breaking")
        self.assertEqual(no_up["findings"][0].change_type, "breaking")

        # An unclaimed fork-only Goose migration is also breaking even when upstream/main is checked.
        _write(self.repo, "cmd/ateapi/internal/store/atepg/migrations/000003_fork_only.sql", "-- +goose Up\nCREATE TABLE f (id int);\n")
        dev_unclaimed = _commit_all(self.repo, "fork-only migration (#43)")
        with chdir(self.repo):
            unclaimed = cli.run_scan(None, dev_unclaimed, up_sha)
        u_by_id = {f.id: f for f in unclaimed["findings"]}
        self.assertEqual(u_by_id["pg:000003_fork_only.sql"].upstream_status, "unclaimed on upstream/main")
        self.assertEqual(u_by_id["pg:000003_fork_only.sql"].change_type, "breaking")

    def test_surfaces_3_to_5_flags_metadata_compat_and_grouped_attribution(self):
        _git(self.repo, "checkout", "-b", "dev", self.base_sha)
        self._write_ledger(
            self.base_sha,
            queue_rows=[
                "| #42 | First change | soft | 2026-12-14 | N/A | N/A | @alice | First |",
                "| #43 | Second change | soft | 2026-12-14 | N/A | N/A | @bob | Second |",
            ],
        )
        # Surface 3: CRD Go type + CEL message truncation on word boundary
        _write(self.repo, "api/infra/k8s/ate/v1/workerpool_types.go", 'package v1\ntype Spec struct {\n\tOld string `json:"old"`\n\tNewField string `json:"newField,omitempty"`\n}\n')
        _write(self.repo, "manifests/ate-install/sandboxconfig-validation.yaml", 'message: "' + ("word " * 30).strip() + '"\n')
        # Surface 4: remove compat symbol (tests git diff -G catches deletions) + new worker file 1
        _write(self.repo, "internal/compat/compat.go", "package compat\n")
        _write(self.repo, "cmd/ateworker-fc/checkpoint.go", "package main\n")
        # Surface 5: preview.go metadata-only edit, pflag value-returning & multi-line flags,
        # non-main.go CLI flag under cmd/, router edit with no header/flag change (trivial),
        # dataplane README.md ignored, dataplane edit adding a header (addition).
        _write(self.repo, "internal/preview/preview.go", 'package preview\ntype Gate string\nconst (\n\tGateIngressCache Gate = "IngressCache"\n)\nvar realGates = map[Gate]int{GateIngressCache: 2}\n')
        _write(
            self.repo,
            "cmd/ateapi/main.go",
            'package main\nfunc main() {\n\t_ = pflag.Duration("authz-cache-ttl", 0, "")\n\t_ = pflag.String(\n\t\t"multi-line-flag", "", "")\n\t_ = slog.String("not-a-flag", "v")\n}\n',
        )
        _write(
            self.repo,
            "cmd/kubectl-ate/internal/cmd/extra.go",
            'package cmd\nfunc init() { rootCmd.Flags().BoolVar(&ok, "extra-subcmd-flag", false, "") }\n',
        )
        _write(self.repo, "cmd/atenet/internal/router/xds.go", "package router\n// internal refactor only\n")
        _write(self.repo, "cmd/dataplane/envoy/dynamic-modules/ingress-cache/README.md", '# docs "x-ate-doc-only"\n')
        _write(self.repo, "cmd/dataplane/envoy/dynamic-modules/ingress-cache/src/filter.rs", 'const H: &str = "x-ate-ingress-cache-replay";\n')
        # Top-level third_party proto grouping
        _write(self.repo, "third_party/ext/foo.proto", 'syntax = "proto3";\nmessage Foo { string x = 1; }\n')
        _commit_all(self.repo, "feat: first batch (#42)")

        # Second commit adds a second file to the same grouped finding (ateworker-fc)
        _write(self.repo, "cmd/ateworker-fc/restore.go", "package main\n")
        dev_sha = _commit_all(self.repo, "feat: second worker file (#43)")

        with chdir(self.repo):
            data = cli.run_scan(None, dev_sha, "")
        by_id = {f.id: f for f in data["findings"]}

        self.assertEqual(data["change_type"], "addition")
        self.assertIn("`newField`", by_id["crd:api/infra/k8s/ate/v1/workerpool_types.go"].detail)
        cel_detail = by_id["crd:manifests/ate-install/sandboxconfig-validation.yaml"].detail
        self.assertTrue(cel_detail.endswith("..."))
        self.assertIn("snap:internal/compat/compat.go", by_id)
        # Grouped finding collects maintainers/PRs from BOTH commits (paths[0] and paths[1])
        self.assertEqual(by_id["snap:ateworker-fc"].maintainers, ["@alice", "@bob"])
        self.assertEqual(by_id["snap:ateworker-fc"].prs, ["#42", "#43"])
        self.assertIn("gate:preview-metadata", by_id)
        self.assertEqual(by_id["contract:cmd/atenet/internal/router"].change_type, "trivial")
        dp = by_id["contract:cmd/dataplane/envoy/dynamic-modules/ingress-cache"]
        self.assertEqual(dp.change_type, "addition")
        self.assertEqual(dp.paths, ["cmd/dataplane/envoy/dynamic-modules/ingress-cache/src/filter.rs"])
        self.assertNotIn("x-ate-doc-only", dp.detail)
        flags_detail = by_id["contract:cmd/ateapi:flags"].detail
        self.assertIn("--authz-cache-ttl", flags_detail)
        self.assertIn("--multi-line-flag", flags_detail)
        self.assertNotIn("not-a-flag", flags_detail)
        self.assertIn("--extra-subcmd-flag", by_id["contract:cmd/kubectl-ate:flags"].detail)
        self.assertIn("proto:third_party/:third-party", by_id)

    def test_multiline_flag_rename_existing_header_deleted_non_goose_and_truncate(self):
        # Put a multi-line flag, existing x-ate header, and non-Goose migration on base2.
        _git(self.repo, "checkout", "-b", "base2", self.base_sha)
        _write(
            self.repo,
            "cmd/podcertcontroller/main.go",
            'package main\nfunc main() {\n\t_ = pflag.String(\n\t\t"old-ml-flag",\n\t\t"default",\n\t\t"help",\n\t)\n}\n',
        )
        _write(
            self.repo,
            "cmd/dataplane/envoy/dynamic-modules/ingress-cache/src/routing.rs",
            'const TARGET: &str = "x-ate-target-port";\nfn route() -> u32 { 1 }\n',
        )
        _write(self.repo, "cmd/ateapi/internal/store/atepg/migrations/manual_hotfix.sql", "SELECT 1;\n")
        base2_sha = _commit_all(self.repo, "base2")

        # Upstream main also lacks manual_hotfix.sql and Control.DropMe.
        _git(self.repo, "checkout", "-b", "up2", base2_sha)
        os.remove(os.path.join(self.repo, "cmd/ateapi/internal/store/atepg/migrations/manual_hotfix.sql"))
        _write(
            self.repo,
            "api/ateapi/v1/ateapi.proto",
            'syntax = "proto3";\n'
            + 'message ResourceRequirements {\n  string limits = 1;\n}\n'
            + 'enum Mode {\n  MODE_UNSPECIFIED = 0;\n  MODE_OLD = 1;\n}\n'
            + 'service Control {\n  rpc Keep(ResourceRequirements) returns (ResourceRequirements) {}\n}\n',
        )
        up2_sha = _commit_all(self.repo, "upstream drops hotfix and DropMe")

        # Fork PR renames multi-line flag (only flag-name line changes), touches routing.rs without
        # changing x-ate-target-port, deletes manual_hotfix.sql, and drops Control.DropMe.
        _git(self.repo, "checkout", "-b", "dev2", base2_sha)
        self._write_ledger(base2_sha)
        _write(
            self.repo,
            "cmd/podcertcontroller/main.go",
            'package main\nfunc main() {\n\t_ = pflag.String(\n\t\t"new-ml-flag",\n\t\t"default",\n\t\t"help",\n\t)\n}\n',
        )
        _write(
            self.repo,
            "cmd/dataplane/envoy/dynamic-modules/ingress-cache/src/routing.rs",
            'const TARGET: &str = "x-ate-target-port";\nfn route() -> u32 { 2 }\n',
        )
        os.remove(os.path.join(self.repo, "cmd/ateapi/internal/store/atepg/migrations/manual_hotfix.sql"))
        _write(
            self.repo,
            "api/ateapi/v1/ateapi.proto",
            'syntax = "proto3";\n'
            + 'message ResourceRequirements {\n  string limits = 1;\n}\n'
            + 'enum Mode {\n  MODE_UNSPECIFIED = 0;\n  MODE_OLD = 1;\n}\n'
            + 'service Control {\n  rpc Keep(ResourceRequirements) returns (ResourceRequirements) {}\n}\n',
        )
        dev2_sha = _commit_all(self.repo, "rename multiline flag and drop hotfix (#44)")

        with chdir(self.repo):
            data = cli.run_scan(base2_sha, dev2_sha, up2_sha)
        by_id = {f.id: f for f in data["findings"]}
        # Multi-line flag rename caught as breaking with both old and new flags
        ml = by_id["contract:cmd/podcertcontroller:flags"]
        self.assertEqual(ml.change_type, "breaking")
        self.assertIn("--old-ml-flag", ml.detail)
        self.assertIn("--new-ml-flag", ml.detail)
        # Pre-existing x-ate-target-port is NOT falsely reported as an added header
        dp = by_id["contract:cmd/dataplane/envoy/dynamic-modules/ingress-cache"]
        self.assertEqual(dp.change_type, "trivial")
        self.assertNotIn("x-ate-target-port", dp.detail)
        # Deleted non-Goose SQL absent on upstream/main stays breaking (never addition)
        self.assertEqual(by_id["pg:manual_hotfix.sql"].change_type, "breaking")
        # Breaking findings keep **FILL IN** in checkpoint table even when upstream_status matches upstream/main
        tbl = audit.render_checkpoint_table(data)
        tbl_rows = {
            r.split("|")[3].strip().strip("`"): [c.strip() for c in r.split("|")[1:-1]]
            for r in tbl.splitlines()
            if r.startswith("| ")
        }
        self.assertEqual(tbl_rows["pg:manual_hotfix.sql"][4], "**FILL IN**")
        self.assertEqual(tbl_rows["proto:api/ateapi/v1/ateapi.proto:Control.DropMe:removed"][4], "**FILL IN**")

        # Backtick-safe truncation preserves balanced backticks and <= limit
        for sample, lim in (
            ("Added `very-long-backticked-identifier-with-no-spaces-whatsoever`", 25),
            ("Added `foo` and `bar` plus `baz-qux-long`", 22),
            ("Short `a` and `x` tail text here", 18),
        ):
            out = audit.truncate(sample, lim)
            self.assertLessEqual(len(out), lim, msg=out)
            self.assertEqual(out.count("`") % 2, 0, msg=out)
            self.assertNotIn("``", out, msg=out)
            self.assertTrue(out.endswith("..."), msg=out)

    def test_checkpoint_table_sorting_and_verdict_carry_forward(self):
        _git(self.repo, "checkout", "-b", "dev", self.base_sha)
        self._write_ledger(self.base_sha)
        _write(self.repo, "internal/preview/preview.go", 'package preview\ntype Gate string\nconst (\n\tGateIngressCache Gate = "IngressCache"\n\tGateAlpha Gate = "Alpha"\n\tGateBeta Gate = "Beta"\n)\n')
        _write(self.repo, "cmd/atenet/internal/router/xds.go", "package router\n// refactor only\n")
        dev1 = _commit_all(self.repo, "add alpha, beta, and trivial router edit (#42)")

        with chdir(self.repo):
            data1 = cli.run_scan(None, dev1, None)
        tbl1 = audit.render_checkpoint_table(data1)
        rows1 = [l for l in tbl1.splitlines() if l.startswith("| ")][2:]
        # Addition rows come before trivial rows; trivial auto-fills "Trivial.", additions get **FILL IN**
        self.assertEqual([r.split("|")[1].strip() for r in rows1], ["addition", "addition", "trivial"])
        self.assertIn("`gate:Alpha`", rows1[0])
        self.assertTrue(rows1[0].endswith("| **FILL IN** |"))
        self.assertTrue(rows1[2].endswith("| Trivial. |"))

        # Simulate prior checkpoint report with confirmed GateAlpha (with [4] footnote),
        # unconfirmed GateBeta (with dangling [9] footnote), and manual breaking/addition/trivial rows.
        prev_report = (
            "# Checkpoint report: substrate-1.1, 2026-12-14\n\n## API Changes\n\n"
            + tbl1.replace(
                f"{rows1[0]}",
                rows1[0].replace("| **FILL IN** |", "| Accepted for 1.1 [4]. |"),
            ).replace(
                f"{rows1[1]}",
                rows1[1].replace("| **FILL IN** |", "| Missing footnote ref [9]. |"),
            )
            + "| addition | Buffered body replay in ingress cache | `manual:body-replay` | @diamondburned | Accepted for 1.1 [2]. |\n"
            + "| breaking | Legacy breaking manual item | `manual:old-break` | @diamondburned | Accepted once. |\n"
            + "| trivial | Benign manual note | `manual:benign` | @diamondburned | Trivial. |\n"
            + "\n## Additional Notes\n\n"
            + "- [2]: Carried manual footnote body.\n"
            + "- [4]: Carried alpha footnote body.\n"
        )
        prev_v, prev_m, prev_n = audit.parse_checkpoint_api_changes(prev_report)

        # Next checkpoint: keep GateAlpha and GateBeta (addition), remove GateIngressCache (breaking!), add GateGamma
        _write(self.repo, "internal/preview/preview.go", 'package preview\ntype Gate string\nconst (\n\tGateAlpha Gate = "Alpha"\n\tGateBeta Gate = "Beta"\n\tGateGamma Gate = "Gamma"\n)\n')
        dev2 = _commit_all(self.repo, "drop IngressCache, add Gamma (#43)")

        with chdir(self.repo):
            data2 = cli.run_scan(None, dev2, None)
        tbl2 = audit.render_checkpoint_table(data2, prev_v, prev_m, prev_n)
        rows2 = [l for l in tbl2.splitlines() if l.startswith("| ")][2:]
        types2 = [r.split("|")[1].strip() for r in rows2]
        # Strict order: all breaking (scanned + manual) before all addition before all trivial
        self.assertEqual(types2, ["breaking", "breaking", "addition", "addition", "addition", "addition", "trivial", "trivial"])
        by_target = {r.split("|")[3].strip().strip("`"): [c.strip() for c in r.split("|")[1:-1]] for r in rows2}
        self.assertEqual(by_target["gate:IngressCache:removed"][4], "**FILL IN**")
        # Unchanged addition carries forward verdict with renumbered footnote [1]
        self.assertEqual(by_target["gate:Alpha"][4], "Accepted for 1.1 [1].")
        # Prior verdict referencing undefined [9] resets safely to **FILL IN**
        self.assertEqual(by_target["gate:Beta"][4], "**FILL IN**")
        # New addition gets **FILL IN**
        self.assertEqual(by_target["gate:Gamma"][4], "**FILL IN**")
        # Manual addition row keeps verdict with renumbered [2]; manual breaking resets; manual trivial stays Trivial.
        self.assertEqual(by_target["manual:body-replay"][4], "Accepted for 1.1 [2].")
        self.assertEqual(by_target["manual:old-break"][4], "**FILL IN**")
        self.assertEqual(by_target["manual:benign"][4], "Trivial.")
        self.assertIn("- [1]: Carried alpha footnote body.", tbl2)
        self.assertIn("- [2]: Carried manual footnote body.", tbl2)
        self.assertNotIn("[9]", tbl2)

        # CLI --format table --prev-report works end to end
        prev_path = os.path.join(self.repo, "prev.md")
        with open(prev_path, "w", encoding="utf-8") as f:
            f.write(prev_report)
        r_tbl = subprocess.run(
            [sys.executable, PACKAGE_DIR, "scan", "--format", "table", "--prev-report", prev_path],
            cwd=self.repo, capture_output=True, text=True, check=True,
        )
        self.assertIn("Accepted for 1.1 [1].", r_tbl.stdout)
        self.assertIn("- [1]: Carried alpha footnote body.", r_tbl.stdout)
        self.assertIn("| breaking | Removed preview gate `IngressCache`", r_tbl.stdout)

    def test_cli_exit_codes_json_and_table_output(self):
        _git(self.repo, "checkout", "-b", "upstream-main", self.base_sha)
        _write(self.repo, "cmd/ateapi/internal/store/atepg/migrations/000002_up.sql", "-- +goose Up\nCREATE TABLE u (id int);\n")
        _commit_all(self.repo, "upstream migration")

        _git(self.repo, "checkout", "-b", "dev", self.base_sha)
        self._write_ledger(self.base_sha)
        _write(self.repo, "cmd/ateapi/internal/store/atepg/migrations/000002_fork.sql", "-- +goose Up\nCREATE TABLE f (id int);\n")
        _commit_all(self.repo, "fork migration (#42)")

        # --fail-on-collision without --upstream-main exits 1 (fail closed; upstream check is opt-in)
        r_no_up = subprocess.run(
            [sys.executable, PACKAGE_DIR, "scan", "--fail-on-collision"],
            cwd=self.repo, capture_output=True, text=True,
        )
        self.assertEqual(r_no_up.returncode, 1)
        self.assertIn("--fail-on-collision requires --upstream-main", r_no_up.stderr)

        # --upstream-main with no ref auto-detects upstream-main and exits 2 on collision
        r_auto = subprocess.run(
            [sys.executable, PACKAGE_DIR, "scan", "--upstream-main", "--format", "json", "--fail-on-collision"],
            cwd=self.repo, capture_output=True, text=True,
        )
        self.assertEqual(r_auto.returncode, 2)
        self.assertEqual(json.loads(r_auto.stdout)["upstream_ref"], "upstream-main")

        # --fail-on-collision with explicit --upstream-main exits 2 (from root AND from a subdirectory)
        for run_cwd in (self.repo, os.path.join(self.repo, "_fork")):
            r_col = subprocess.run(
                [sys.executable, PACKAGE_DIR, "scan", "--upstream-main", "upstream-main", "--format", "json", "--fail-on-collision"],
                cwd=run_cwd, capture_output=True, text=True,
            )
            self.assertEqual(r_col.returncode, 2, msg=f"failed from cwd={run_cwd}: {r_col.stderr}")
            parsed = json.loads(r_col.stdout)
            self.assertEqual(parsed["change_type"], "breaking")
            self.assertEqual(parsed["findings"][0]["upstream_status"], "COLLISION")
            self.assertEqual(parsed["findings"][0]["change_type"], "breaking")

        # --format table renders COLLISION row with breaking and **FILL IN**
        r_tbl = subprocess.run(
            [sys.executable, PACKAGE_DIR, "scan", "--upstream-main", "upstream-main", "--format", "table"],
            cwd=self.repo, capture_output=True, text=True, check=True,
        )
        self.assertIn("| breaking | COLLISION:", r_tbl.stdout)
        self.assertIn("| **FILL IN** |", r_tbl.stdout)


    def test_pr_scope_shallow_merge_commit_and_workflow_wiring(self):
        # Put an existing divergence on dev (must NOT show up in PR-scoped scan).
        _git(self.repo, "checkout", "-b", "dev", self.base_sha)
        self._write_ledger(self.base_sha)
        _write(self.repo, "internal/preview/preview.go", 'package preview\ntype Gate string\nconst (\n\tGateIngressCache Gate = "IngressCache"\n\tGateAlreadyOnDev Gate = "AlreadyOnDev"\n)\n')
        _write(self.repo, "cmd/ateapi/main.go", 'package main\nfunc main() { _ = pflag.String("keep-flag", "", ""); _ = pflag.String("drop-flag", "", "") }\n')
        _commit_all(self.repo, "existing dev stack (#41)")

        # Feature PR 1: comment-only proto edit + internal router tweak -> trivial only
        _git(self.repo, "checkout", "-b", "pr-trivial", "dev")
        proto_path = os.path.join(self.repo, "api/ateapi/v1/ateapi.proto")
        with open(proto_path, encoding="utf-8") as f:
            proto_src = f.read()
        _write(self.repo, "api/ateapi/v1/ateapi.proto", "// doc comment\n" + proto_src)
        _write(self.repo, "cmd/atenet/internal/router/xds.go", "package router\n// bugfix\n")
        _commit_all(self.repo, "docs: trivial proto comment and router refactor")

        r_triv = subprocess.run(
            [sys.executable, PACKAGE_DIR, "scan", "--pr", "--format", "json"],
            cwd=self.repo, capture_output=True, text=True, check=True,
        )
        triv = json.loads(r_triv.stdout)
        self.assertEqual(triv["change_type"], "trivial")
        self.assertNotIn("gate:AlreadyOnDev", [f["id"] for f in triv["findings"]])

        # Feature PR 2: drops CLI flag -> breaking (even without upstream-main!)
        _git(self.repo, "checkout", "-b", "pr-breaking", "dev")
        _write(self.repo, "cmd/ateapi/main.go", 'package main\nfunc main() { _ = pflag.String("keep-flag", "", "") }\n')
        _commit_all(self.repo, "chore: drop flag")
        # Simulate GitHub Actions PR merge commit (HEAD^1 = dev, HEAD^2 = pr-breaking) + shallow depth=2 clone
        _git(self.repo, "checkout", "-b", "pr-merge", "dev")
        _git(self.repo, "merge", "--no-ff", "pr-breaking", "-m", "Merge pr-breaking into dev")
        shallow = tempfile.mkdtemp(prefix="api_audit_shallow_")
        self.addCleanup(lambda: subprocess.run(["rm", "-rf", shallow], check=False))
        _git(shallow, "clone", "--depth=2", "--branch", "pr-merge", f"file://{self.repo}", ".")

        r_brk = subprocess.run(
            [sys.executable, PACKAGE_DIR, "scan", "--base", "HEAD^1", "--target", "HEAD", "--format", "json"],
            cwd=shallow, capture_output=True, text=True, check=True,
        )
        brk = json.loads(r_brk.stdout)
        self.assertIsNone(brk["upstream_sha"])
        self.assertEqual(brk["change_type"], "breaking")
        self.assertEqual([f["id"] for f in brk["findings"]], ["contract:cmd/ateapi:flags"])
        self.assertIn("--drop-flag", brk["findings"][0]["detail"])

        # Verify fork-policy-check.yml uses fetch-depth: 2, invokes api_audit scan on HEAD^1..HEAD
        # without upstream-main, writes the report to Job Summary, and never posts PR comments.
        wf_path = os.path.join(REPO_ROOT, ".github", "workflows", "fork-policy-check.yml")
        with open(wf_path, encoding="utf-8") as f:
            wf_text = f.read()
        self.assertIn("fetch-depth: 2", wf_text)
        self.assertIn("'_fork/tools/api_audit'", wf_text)
        self.assertNotIn("'--upstream-main'", wf_text)
        self.assertNotIn("createComment", wf_text)

    def test_proto_json_name_meta_reserved_third_party_and_syntax_error(self):
        _write(
            self.repo,
            "api/ateapi/v1/extra_meta.proto",
            'syntax = "proto3";\n'
            + 'package ateapi.v1;\n'
            + 'option go_package = "example.com/ateapi/v1;ateapiv1";\n'
            + 'message Spec {\n'
            + '  string limits = 1;\n'
            + '  reserved 30 to 32;\n'
            + '  reserved "keep_res", "drop_res";\n'
            + '}\n',
        )
        base_sha = _commit_all(self.repo, "base with meta and reserved")

        _git(self.repo, "checkout", "-b", "upstream-main", base_sha)
        _write(
            self.repo,
            "api/ateapi/v1/extra_meta.proto",
            'syntax = "proto3";\n'
            + 'package ateapi.v1;\n'
            + 'option go_package = "example.com/ateapi/v1;ateapiv1";\n'
            + 'message Spec {\n'
            + '  string limits = 1;\n'
            + '  string burst = 2;\n'
            + '  int64 renamed_tag = 5;\n'
            + '  string custom = 10 [json_name = "customWire"];\n'
            + '  reserved 20 to 22;\n'
            + '  reserved 30 to 32;\n'
            + '  reserved "keep_res", "drop_res";\n'
            + '}\n',
        )
        _write(self.repo, "pkg/same/third_party/up.proto", 'syntax = "proto3";\nmessage Same { string a = 1; }\n')
        _write(self.repo, "pkg/diff/third_party/d.proto", 'syntax = "proto3";\nmessage Diff { string a = 1; }\n')
        up_sha = _commit_all(self.repo, "upstream meta proto advances")

        _git(self.repo, "checkout", "-b", "dev", base_sha)
        self._write_ledger(base_sha)
        _write(
            self.repo,
            "api/ateapi/v1/extra_meta.proto",
            'syntax = "proto3";\n'
            + 'package ateapi.v2;\n'
            + 'option go_package = "example.com/ateapi/v2;ateapiv2";\n'
            + 'message Spec {\n'
            + '  string limits = 1;\n'
            + '  string alias_burst = 8 [json_name = "burst"];\n'
            + '  int64 renamedTag = 9;\n'
            + '  string custom_wire = 11;\n'
            + '  reserved 2, 21, 99;\n'
            + '  reserved 30, 31, 32, 33;\n'
            + '  reserved "keep_res", "burst", "renamedTag";\n'
            + '}\n',
        )
        _write(self.repo, "pkg/same/third_party/up.proto", 'syntax = "proto3";\nmessage Same { string a = 1; }\n')
        _write(self.repo, "pkg/diff/third_party/d.proto", 'syntax = "proto3";\nmessage Diff { string b = 1; }\n')
        _write(self.repo, "pkg/fork/third_party/f.proto", 'syntax = "proto3";\nmessage Fork { string c = 1; }\n')
        dev_sha = _commit_all(self.repo, "feat: proto json, meta, reserved, third_party (#42)")

        with chdir(self.repo):
            data = cli.run_scan(None, dev_sha, up_sha)
        by_id = {f.id: f for f in data["findings"]}

        # Cross-tag effective JSON name collisions
        for fid in (
            "proto:api/ateapi/v1/extra_meta.proto:Spec.alias_burst=8",
            "proto:api/ateapi/v1/extra_meta.proto:Spec.renamedTag=9",
            "proto:api/ateapi/v1/extra_meta.proto:Spec.custom_wire=11",
        ):
            self.assertEqual(by_id[fid].upstream_status, "COLLISION", msg=fid)
            self.assertEqual(by_id[fid].change_type, "breaking", msg=fid)

        # File-level package and go_package changes are breaking (not trivial annotations)
        self.assertEqual(by_id["proto:api/ateapi/v1/extra_meta.proto:meta:package"].change_type, "breaking")
        self.assertEqual(by_id["proto:api/ateapi/v1/extra_meta.proto:meta:go_package"].change_type, "breaking")
        self.assertNotIn("proto:api/ateapi/v1/extra_meta.proto:annotations", by_id)

        # Reserved tag and name diffs + upstream collision checks + range-merge normalization
        self.assertEqual(by_id["proto:api/ateapi/v1/extra_meta.proto:Spec:reserved:2"].upstream_status, "COLLISION")
        self.assertEqual(by_id["proto:api/ateapi/v1/extra_meta.proto:Spec:reserved:2"].change_type, "breaking")
        self.assertEqual(by_id["proto:api/ateapi/v1/extra_meta.proto:Spec:reserved:21"].upstream_status, "matches upstream/main")
        self.assertEqual(by_id["proto:api/ateapi/v1/extra_meta.proto:Spec:reserved:21"].change_type, "addition")
        self.assertEqual(by_id["proto:api/ateapi/v1/extra_meta.proto:Spec:reserved:99"].upstream_status, "unclaimed on upstream/main")
        self.assertEqual(by_id["proto:api/ateapi/v1/extra_meta.proto:Spec:reserved:33"].change_type, "addition")
        self.assertNotIn("proto:api/ateapi/v1/extra_meta.proto:Spec:reserved:30-32:removed", by_id)
        self.assertEqual(by_id["proto:api/ateapi/v1/extra_meta.proto:Spec:reserved-name:burst"].upstream_status, "COLLISION")
        self.assertEqual(by_id["proto:api/ateapi/v1/extra_meta.proto:Spec:reserved-name:renamedTag"].upstream_status, "COLLISION")
        self.assertEqual(by_id["proto:api/ateapi/v1/extra_meta.proto:Spec:reserved-name:drop_res:removed"].change_type, "breaking")
        self.assertEqual(by_id["proto:api/ateapi/v1/extra_meta.proto:Spec:reserved-name:drop_res:removed"].upstream_status, "differs from upstream/main")

        # third_party/ upstream status matches real blob comparison
        self.assertEqual(by_id["proto:pkg/same/third_party/:third-party"].upstream_status, "matches upstream/main")
        self.assertEqual(by_id["proto:pkg/diff/third_party/:third-party"].upstream_status, "differs from upstream/main")
        self.assertEqual(by_id["proto:pkg/fork/third_party/:third-party"].upstream_status, "unclaimed on upstream/main")

        # Syntax error in a scanned commit fails closed with commit SHA + file path
        _write(self.repo, "api/ateapi/v1/broken.proto", 'syntax = "proto3";\nmessage Bad { string = ; }\n')
        bad_sha = _commit_all(self.repo, "chore: broken proto")
        with chdir(self.repo):
            with self.assertRaises(ValueError) as ctx:
                cli.run_scan(None, bad_sha, up_sha)
        self.assertIn(f"{bad_sha[:8]}:api/ateapi/v1/broken.proto", str(ctx.exception))

    def test_carry_forward_digest_flags_snapshot_exclusions_and_comment_only(self):
        # Set up base with local flag-set var (ate-setup), CountVarP (kubectl-ate),
        # moved flag, benchmark/functionaltest SchemaVersion, and CRD kubebuilder markers.
        _write(
            self.repo,
            "cmd/ate-setup/internal/cmd/root.go",
            'package cmd\nfunc init() {\n'
            + '\tf := rootCmd.PersistentFlags()\n'
            + '\tf.StringVar(&cfg, "config", "", "config file")\n'
            + '\tf.BoolVar(&noEnv, "no-dev-env", false, "skip env")\n'
            + '\tf.Var(&custom, "custom-val", "custom")\n'
            + '\tf.Func("hook", "hook fn", fn)\n'
            + '\tf.BoolFunc("bf", "bool fn", bfn)\n'
            + '\tf.TextVar(&tv, "text-val", def, "text")\n'
            + '\tf.StringToString("labels", nil, "labels")\n'
            + '}\n',
        )
        _write(
            self.repo,
            "cmd/kubectl-ate/internal/cmd/root.go",
            'package cmd\nfunc init() {\n'
            + '\trootCmd.PersistentFlags().CountVarP(&v, "verbose", "v", "verbosity")\n'
            + '\t_ = strings.Count("abc", "a")\n'
            + '\t_ = attribute.String("not-flag", "val")\n'
            + '}\n',
        )
        _write(
            self.repo,
            "cmd/mybin/a.go",
            'package main\nfunc init() { fs.String("moved", "", "desc") }\n',
        )
        _write(
            self.repo,
            "api/infra/k8s/ate/v1/workerpool_types.go",
            'package v1\n// Old doc.\n// +kubebuilder:validation:Minimum=1\ntype Spec struct {\n\tOld string `json:"old"`\n}\n',
        )
        base2 = _commit_all(self.repo, "base2 for review fixes")

        # Case 1: Removing --config (f.StringVar) and --verbose (CountVarP) is breaking;
        # moving --moved between cmd/mybin/{a,b}.go is silent; SchemaVersion in functionaltest/benchmarking is silent.
        _git(self.repo, "checkout", "-b", "pr-flags-and-noise", base2)
        self._write_ledger(base2)
        _write(
            self.repo,
            "cmd/ate-setup/internal/cmd/root.go",
            'package cmd\nfunc init() {\n'
            + '\tf := rootCmd.PersistentFlags()\n'
            + '\tf.BoolVar(&noEnv, "no-dev-env", false, "skip env")\n'
            + '\tf.Var(&custom, "custom-val", "custom")\n'
            + '\tf.Func("hook", "hook fn", fn)\n'
            + '\tf.BoolFunc("bf", "bool fn", bfn)\n'
            + '\tf.TextVar(&tv, "text-val", def, "text")\n'
            + '\tf.StringToString("labels", nil, "labels")\n'
            + '\tf.StringToString("extra-map", nil, "extra")\n'
            + '}\n',
        )
        _write(self.repo, "cmd/kubectl-ate/internal/cmd/root.go", 'package cmd\nfunc init() {}\n')
        _write(self.repo, "cmd/mybin/a.go", 'package main\nfunc init() {}\n')
        _write(self.repo, "cmd/mybin/b.go", 'package main\nfunc init() { fs.String("moved", "", "desc") }\n')
        _write(self.repo, "cmd/ateapi/internal/functionaltest/harness/cluster.go", 'package harness\nconst SchemaVersion = 2\n')
        _write(self.repo, "cmd/benchmarking/runner.go", 'package main\nconst SchemaVersion = 2\n')
        _write(self.repo, "benchmarks/rl/bench.go", 'package rl\nconst SchemaVersion = 2\n')
        sha1 = _commit_all(self.repo, "test flags, moved flag, and harness exclusions (#50)")

        with chdir(self.repo):
            d1 = cli.run_scan(base2, sha1, None)
        b1 = {f.id: f for f in d1["findings"]}
        self.assertEqual(b1["contract:cmd/ate-setup:flags"].change_type, "breaking")
        self.assertIn("--config", b1["contract:cmd/ate-setup:flags"].detail)
        self.assertIn("--extra-map", b1["contract:cmd/ate-setup:flags"].detail)
        self.assertEqual(b1["contract:cmd/kubectl-ate:flags"].change_type, "breaking")
        self.assertIn("--verbose", b1["contract:cmd/kubectl-ate:flags"].detail)
        self.assertNotIn("not-flag", b1["contract:cmd/kubectl-ate:flags"].detail)
        self.assertNotIn("contract:cmd/mybin:flags", b1)
        self.assertFalse(any(fid.startswith("snap:") for fid in b1))

        # Case 2: Comment-only edits to CRD Go type and preview.go are trivial; kubebuilder directive stays addition.
        _git(self.repo, "checkout", "-b", "pr-comments", base2)
        self._write_ledger(base2)
        _write(
            self.repo,
            "api/infra/k8s/ate/v1/workerpool_types.go",
            'package v1\n// Updated doc comment.\n// +kubebuilder:validation:Minimum=1\ntype Spec struct {\n\tOld string `json:"old"`\n}\n',
        )
        _write(
            self.repo,
            "internal/preview/preview.go",
            'package preview\n// Clarify comment.\ntype Gate string\nconst (\n\tGateIngressCache Gate = "IngressCache"\n)\nvar realGates = map[Gate]int{GateIngressCache: 1}\n',
        )
        sha_triv = _commit_all(self.repo, "docs: comment-only edits (#51)")
        with chdir(self.repo):
            d_triv = cli.run_scan(base2, sha_triv, None)
        self.assertEqual(d_triv["change_type"], "trivial")
        self.assertEqual({f.id: f.change_type for f in d_triv["findings"]}, {
            "crd:api/infra/k8s/ate/v1/workerpool_types.go": "trivial",
            "gate:preview-metadata": "trivial",
        })
        # Changing a +kubebuilder directive comment must stay addition
        _write(
            self.repo,
            "api/infra/k8s/ate/v1/workerpool_types.go",
            'package v1\n// Updated doc comment.\n// +kubebuilder:validation:Minimum=2\ntype Spec struct {\n\tOld string `json:"old"`\n}\n',
        )
        sha_kb = _commit_all(self.repo, "chore: tighten kubebuilder validation (#52)")
        with chdir(self.repo):
            d_kb = cli.run_scan(base2, sha_kb, None)
        self.assertEqual(
            {f.id: f.change_type for f in d_kb["findings"]}["crd:api/infra/k8s/ate/v1/workerpool_types.go"],
            "addition",
        )

        # Case 3: Carry-forward digest invalidates a finding whose content changed under the same id.
        _git(self.repo, "checkout", "-b", "pr-digest", base2)
        self._write_ledger(base2)
        _write(self.repo, "cmd/atenet/internal/router/xds.go", 'package router\nfunc init() { fs.String("a", "", "a") }\n')
        _write(self.repo, "cmd/ateapi/internal/authz/model.fga", "model\n  schema 1.1\ntype actor\n")
        cp1 = _commit_all(self.repo, "cp1 router flag a and model.fga (#53)")
        with chdir(self.repo):
            scan1 = cli.run_scan(base2, cp1, None)
        tbl1 = audit.render_checkpoint_table(scan1)
        prev_rep = "# Checkpoint report\n\n## API Changes\n\n" + tbl1.replace("| **FILL IN** |", "| Approved for 1.1. |")
        pv, pm, pn = audit.parse_checkpoint_api_changes(prev_rep)

        # Add --brand-new and x-ate-new under the SAME contract:cmd/atenet/internal/router id,
        # while leaving authz:model.fga unchanged.
        _write(
            self.repo,
            "cmd/atenet/internal/router/xds.go",
            'package router\nconst H = "x-ate-new"\nfunc init() { fs.String("a", "", "a"); fs.String("brand-new", "", "b") }\n',
        )
        cp2 = _commit_all(self.repo, "cp2 router adds brand-new flag and header (#54)")
        with chdir(self.repo):
            scan2 = cli.run_scan(base2, cp2, None)
        tbl2 = audit.render_checkpoint_table(scan2, pv, pm, pn)
        rows2 = {r.split("|")[3].strip().strip("`"): r.split("|")[5].strip() for r in tbl2.splitlines() if r.startswith("| ") and "---" not in r and "Target" not in r}
        self.assertEqual(rows2["contract:cmd/atenet/internal/router"], "**FILL IN**")
        self.assertEqual(rows2["authz:model.fga"], "Approved for 1.1.")

    def test_round2_flag_subcmd_comments_ip_directives_crd_yaml_and_cli_error(self):
        _write(
            self.repo,
            "cmd/kubectl-ate/internal/cmd/tag.go",
            'package cmd\nfunc init() { fs.Bool("all-atespaces", false, "all") }\n',
        )
        _write(
            self.repo,
            "cmd/kubectl-ate/internal/cmd/actor.go",
            'package cmd\nfunc init() { fs.Bool("all-atespaces", false, "all") }\n',
        )
        _write(
            self.repo,
            "cmd/mybin/c.go",
            'package main\n'
            + '// example: flag.String("commented", "", "u")\n'
            + 'func init() { flag.String(/* name */ "real", "", "u") }\n',
        )
        _write(
            self.repo,
            "api/infra/k8s/ate/v1/gen.go",
            'package v1\n//go:generate controller-gen crd\nconst raw = `\n  line1\n\n  line2\n`\n',
        )
        _write(
            self.repo,
            "manifests/ate-install/generated/ate.dev_workerpools.yaml",
            "apiVersion: apiextensions.k8s.io/v1\n"
            + "kind: CustomResourceDefinition\n"
            + "spec:\n"
            + "  versions:\n"
            + "  - schema:\n"
            + "      openAPIV3Schema:\n"
            + "        description: Old summary\n"
            + "        properties:\n"
            + "          description:\n"
            + "            description: |-\n"
            + "              Old block doc.\n"
            + "              Second line.\n"
            + "            type: string\n"
            + "          replicas:\n"
            + "            description: Old wrapped\n"
            + "              doc line.\n"
            + "            minimum: 0\n"
            + "            type: integer\n",
        )
        base3 = _commit_all(self.repo, "base3 for round 2")

        # 1. Removing --all-atespaces from tag.go while actor.go keeps it (comment edit) -> breaking!
        # 2. Removing commented flag.String("commented", ...) -> none (no false positive).
        # 3. Adding pflag.IP("bind-ip", nil, "u") -> addition; Rust lifetime file -> header only.
        _git(self.repo, "checkout", "-b", "r2-flags", base3)
        self._write_ledger(base3)
        _write(self.repo, "cmd/kubectl-ate/internal/cmd/tag.go", "package cmd\nfunc init() {}\n")
        _write(
            self.repo,
            "cmd/kubectl-ate/internal/cmd/actor.go",
            'package cmd\n// unrelated note\nfunc init() { fs.Bool("all-atespaces", false, "all") }\n',
        )
        _write(
            self.repo,
            "cmd/mybin/c.go",
            'package main\nfunc init() { flag.String(/* name */ "real", "", "u"); pflag.IP("bind-ip", nil, "u") }\n',
        )
        _write(
            self.repo,
            "cmd/dataplane/envoy/dynamic-modules/ingress-cache/src/life.rs",
            'fn f<\'a>(s: &\'a str) -> &\'a str { "x-ate-life" }\n',
        )
        s1 = _commit_all(self.repo, "r2 subcmd removal, comment strip, IP flag, rust lifetime (#60)")
        with chdir(self.repo):
            d1 = cli.run_scan(base3, s1, None)
        b1 = {f.id: f for f in d1["findings"]}
        self.assertEqual(b1["contract:cmd/kubectl-ate:flags"].change_type, "breaking")
        self.assertIn("--all-atespaces", b1["contract:cmd/kubectl-ate:flags"].detail)
        self.assertEqual(b1["contract:cmd/kubectl-ate:flags"].paths, ["cmd/kubectl-ate/internal/cmd/tag.go"])
        self.assertEqual(b1["contract:cmd/mybin:flags"].change_type, "addition")
        self.assertIn("--bind-ip", b1["contract:cmd/mybin:flags"].detail)
        self.assertNotIn("--commented", b1["contract:cmd/mybin:flags"].detail)
        self.assertIn("`x-ate-life`", b1["contract:cmd/dataplane/envoy/dynamic-modules/ingress-cache"].detail)

        # Removing flag.String(/* name */ "real", "", "u") must report breaking!
        _write(self.repo, "cmd/mybin/c.go", 'package main\nfunc init() { pflag.IP("bind-ip", nil, "u") }\n')
        s2 = _commit_all(self.repo, "r2 remove real flag with inline comment (#61)")
        with chdir(self.repo):
            d2 = cli.run_scan(s1, s2, None)
        b2 = {f.id: f for f in d2["findings"]}
        self.assertEqual(b2["contract:cmd/mybin:flags"].change_type, "breaking")
        self.assertIn("--real", b2["contract:cmd/mybin:flags"].detail)

        # 4. //go:generate edit and raw-string whitespace edit both stay addition (not trivial).
        _git(self.repo, "checkout", "-b", "r2-directives", base3)
        self._write_ledger(base3)
        _write(
            self.repo,
            "api/infra/k8s/ate/v1/gen.go",
            'package v1\n//go:generate controller-gen crd:maxDescLen=0\nconst raw = `\n  line1\n\n  line2\n`\n',
        )
        s_dir = _commit_all(self.repo, "r2 go:generate directive (#62)")
        with chdir(self.repo):
            d_dir = cli.run_scan(base3, s_dir, None)
        self.assertEqual(d_dir["change_type"], "addition")

        _git(self.repo, "checkout", "-b", "r2-raw", base3)
        self._write_ledger(base3)
        _write(
            self.repo,
            "api/infra/k8s/ate/v1/gen.go",
            'package v1\n//go:generate controller-gen crd\nconst raw = `\nline1\nline2\n`\n',
        )
        s_raw = _commit_all(self.repo, "r2 raw string indentation (#63)")
        with chdir(self.repo):
            d_raw = cli.run_scan(base3, s_raw, None)
        self.assertEqual(d_raw["change_type"], "addition")

        # 5. Generated CRD YAML: description-only edit -> trivial; schema change -> addition.
        _git(self.repo, "checkout", "-b", "r2-crd-yaml", base3)
        self._write_ledger(base3)
        _write(
            self.repo,
            "manifests/ate-install/generated/ate.dev_workerpools.yaml",
            "apiVersion: apiextensions.k8s.io/v1\n"
            + "kind: CustomResourceDefinition\n"
            + "spec:\n"
            + "  versions:\n"
            + "  - schema:\n"
            + "      openAPIV3Schema:\n"
            + "        description: Updated summary text\n"
            + "        properties:\n"
            + "          description:\n"
            + "            description: |-\n"
            + "              Updated block doc.\n"
            + "              More lines here.\n"
            + "            type: string\n"
            + "          replicas:\n"
            + "            description: Updated wrapped\n"
            + "              doc text.\n"
            + "            minimum: 0\n"
            + "            type: integer\n",
        )
        s_desc = _commit_all(self.repo, "r2 crd description only (#64)")
        with chdir(self.repo):
            d_desc = cli.run_scan(base3, s_desc, None)
        self.assertEqual(d_desc["change_type"], "trivial")
        self.assertEqual(d_desc["findings"][0].change_type, "trivial")

        _write(
            self.repo,
            "manifests/ate-install/generated/ate.dev_workerpools.yaml",
            "apiVersion: apiextensions.k8s.io/v1\n"
            + "kind: CustomResourceDefinition\n"
            + "spec:\n"
            + "  versions:\n"
            + "  - schema:\n"
            + "      openAPIV3Schema:\n"
            + "        description: Updated summary text\n"
            + "        properties:\n"
            + "          description:\n"
            + "            description: |-\n"
            + "              Updated block doc.\n"
            + "            type: string\n"
            + "          replicas:\n"
            + "            description: Updated wrapped\n"
            + "              doc text.\n"
            + "            minimum: 1\n"
            + "            type: integer\n",
        )
        s_schema = _commit_all(self.repo, "r2 crd schema minimum change (#65)")
        with chdir(self.repo):
            d_schema = cli.run_scan(base3, s_schema, None)
        self.assertEqual(d_schema["change_type"], "addition")

        # 6. CLI ValueError exits 1 with concise one-line message (no Python traceback).
        _write(self.repo, "api/ateapi/v1/broken_cli.proto", 'syntax = "proto3";\nmessage Bad { string = ; }\n')
        s_bad = _commit_all(self.repo, "r2 bad proto (#66)")
        r_bad = subprocess.run(
            [sys.executable, PACKAGE_DIR, "scan", "--base", base3, "--target", s_bad, "--format", "json"],
            cwd=self.repo, capture_output=True, text=True,
        )
        self.assertEqual(r_bad.returncode, 1)
        self.assertIn(f"error: failed to parse proto {s_bad[:8]}:api/ateapi/v1/broken_cli.proto", r_bad.stderr)
        self.assertNotIn("Traceback", r_bad.stderr)


if __name__ == "__main__":
    unittest.main()
