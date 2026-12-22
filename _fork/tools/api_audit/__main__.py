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

"""CLI entrypoint for `python3 _fork/tools/api_audit`."""

import argparse
from dataclasses import asdict
import json
import os
import re
import sys

_TOOLS_DIR = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
if _TOOLS_DIR not in sys.path:
    sys.path.insert(0, _TOOLS_DIR)

from api_audit import audit, contract, crd, postgres, proto, snapshot  # noqa: E402
from api_audit.audit import cp  # noqa: E402


SCANNERS = (postgres, proto, crd, snapshot, contract)


def resolve_pr_base(pr_ref, target_sha):
    """Resolves merge-base against the PR target branch (default: dev)."""
    if pr_ref != "AUTO":
        return cp.git("merge-base", cp.rev(pr_ref), target_sha), f"merge-base({pr_ref})"
    for cand in ("gke-labs/dev", "origin/dev", "dev"):
        if cp.git_ok("rev-parse", "--verify", f"{cand}^{{commit}}"):
            return cp.git("merge-base", cand, target_sha), f"merge-base({cand})"
    sys.exit("cannot auto-detect PR target branch; pass --pr <ref> or --base <rev>")


def run_scan(base, target, upstream_main=None, pr_ref=None, ledger_text=None):
    if base and pr_ref:
        sys.exit("pass either --base or --pr, not both")
    target_sha = cp.rev(target)
    ledger_txt = ledger_text if ledger_text is not None else (audit.read_blob(target_sha, audit.LEDGER) or "")
    if pr_ref or base:
        base_sha, base_name = resolve_pr_base(pr_ref, target_sha) if pr_ref else (cp.rev(base), base)
        bm = re.search(r"Branch\W[^\n]*?`([^`\n]+)`", cp.section_body(ledger_txt, "Base") or "")
        branch_name = bm.group(1) if bm else None
    else:
        if not ledger_txt:
            sys.exit(f"cannot determine base from {audit.LEDGER} at {target}; pass --base <rev>")
        l_sha, base_name, branch_name = cp.ledger_base(ledger_txt)
        base_sha = cp.rev(l_sha)

    if upstream_main == "AUTO":
        up_ref = audit.detect_upstream_main()
        if not up_ref:
            sys.exit("error: --upstream-main could not detect an upstream main ref (fetch upstream or pass --upstream-main <ref>)")
    else:
        up_ref = upstream_main or None
    up_sha = cp.rev(up_ref) if up_ref else None
    diff_map = cp.changed(base_sha, target_sha)
    path_commits = audit.map_path_commits(base_sha, target_sha)
    by_sha, by_pr = audit.parse_ledger_rows(ledger_txt)

    findings = []
    for mod in SCANNERS:
        findings.extend(mod.scan(base_sha, target_sha, up_sha, diff_map))
    path_diffs = audit.map_path_diffs(base_sha, target_sha, findings)
    for f in findings:
        audit.enrich_finding(f, path_commits, by_sha, by_pr)
        f.digest = audit.compute_finding_digest(f, path_diffs)
    return {
        "branch": branch_name or "unknown", "target_ref": target, "target_sha": target_sha,
        "base_name": base_name, "base_sha": base_sha,
        "upstream_ref": up_ref, "upstream_sha": up_sha,
        "change_type": audit.overall_change_type(findings),
        "findings": findings,
    }


def cmd_scan(args):
    """Scans a branch stack or PR diff across all five state, schema, and API surfaces.

    Exit codes:
      0 - scan completed with no collisions (or --fail-on-collision not set)
      1 - --fail-on-collision requested without --upstream-main
      2 - active collision with upstream/main detected with --fail-on-collision
    """
    if args.fail_on_collision and not args.upstream_main:
        sys.exit("error: --fail-on-collision requires --upstream-main [ref]")
    data = run_scan(args.base, args.target, args.upstream_main, pr_ref=args.pr)
    if args.format == "json":
        print(json.dumps({**data, "findings": [asdict(f) for f in data["findings"]]}, indent=2))
    elif args.format == "table":
        prev_v, prev_m, prev_n = {}, [], {}
        if args.prev_report:
            with open(args.prev_report, encoding="utf-8") as f:
                prev_v, prev_m, prev_n = audit.parse_checkpoint_api_changes(f.read())
        print(audit.render_checkpoint_table(data, prev_v, prev_m, prev_n), end="")
    else:
        print(audit.render_scan_markdown(data), end="")
    if args.fail_on_collision and any(f.upstream_status == "COLLISION" for f in data["findings"]):
        sys.exit(2)


def build_parser():
    p = argparse.ArgumentParser(
        prog="api_audit",
        description="Audit state, schema, and API divergences in gke-labs/substrate-rl.",
    )
    sub = p.add_subparsers(dest="cmd", required=True)

    sp_scan = sub.add_parser(
        "scan", help="Scan all five divergence surfaces.",
        description=cmd_scan.__doc__, formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    sp_scan.add_argument("--base", help="Upstream base commit or tag (default: from _fork/divergence.md).")
    sp_scan.add_argument("--target", default="HEAD", help="Target branch or commit to audit (default: HEAD).")
    sp_scan.add_argument(
        "--upstream-main", nargs="?", const="AUTO", default=None, metavar="REF",
        help="Check collisions against upstream main (opt-in; auto-detects ref if omitted).",
    )
    sp_scan.add_argument(
        "--pr", nargs="?", const="AUTO", default=None, metavar="REF",
        help="Scan only the PR commits since merge-base with REF (default: dev).",
    )
    sp_scan.add_argument(
        "--format", choices=("markdown", "table", "json"), default="markdown",
        help="Output format (markdown list for CLI/PR summary, table for checkpoint reports, or json).",
    )
    sp_scan.add_argument(
        "--prev-report", metavar="PATH",
        help="Prior checkpoint report path to carry forward unchanged addition verdicts in --format table.",
    )
    sp_scan.add_argument("--fail-on-collision", action="store_true", help="Exit 2 on upstream collision, 1 without --upstream-main.")
    sp_scan.set_defaults(func=cmd_scan)
    return p


def main(argv=None):
    args = build_parser().parse_args(argv)
    try:
        args.func(args)
    except ValueError as exc:
        sys.exit(f"error: {exc}")


if __name__ == "__main__":
    main()
