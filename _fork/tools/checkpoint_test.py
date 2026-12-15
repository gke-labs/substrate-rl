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

"""Tests for checkpoint.py. Run: python3 _fork/tools/checkpoint_test.py

Each test builds a tiny git repository in a temporary directory and drives
the helper as a program. Nothing here reads a local branch of the real
repository or the network.

The toy repository:

- Upstream has two releases, v1.0 and v1.1. Between them it changes
  api.txt in its PR 150 (which conflicts with the fork's feature A), fixes
  core.txt in its PR 200 in another way than the fork's feature B did,
  adds e.txt in a release-branch cherry-pick of its PR 500, and bumps
  dep.txt.
- The version branch substrate-1.0 sits on v1.0: two fork ops commits,
  features A, B, C, and E, and a checkpoint commit. A waits on upstream
  PRs 100 and 150, so it is partly absorbed. B is upstream PR 200 and E is
  upstream PR 500, so both are absorbed.
- dev adds, in merge order: feature D (#10), a fork ops change (#11) that
  conflicts with D when it is sorted before it, a fix to D that added its
  number to D's row (#12), a follow-up to feature A (#13), a Dependabot
  bump without a row, and a follow-up to feature C that changes only the
  ledger (#14).
"""

import datetime
import json
import os
import pty
import re
import subprocess
import sys
import tempfile
import unittest

HELPER = os.path.join(os.path.dirname(os.path.abspath(__file__)), "checkpoint.py")
LEDGER = "_fork/divergence.md"
TODAY = datetime.date.today().isoformat()
COLUMNS = "Description | Kind | Added Date | Upstream | Depends on | Maintainer | Notes"
SEPARATOR = "| " + " | ".join([":---"] * 8) + " |"


def upstream(number):
    return f"[substrate#{number}](https://github.com/agent-substrate/substrate/pull/{number})"


def clink(commit):
    return f"[`{commit[:8]}`](https://github.com/example/fork/commit/{commit})"


def ledger(stack_rows, queue_rows, base, stack_notes=(), queue_notes=()):
    """Returns ledger text. Rows are lists of eight cells."""
    lines = ["# Fork Divergence Ledger", "", "Intro.", "", "## Divergences", "",
             f"| Commit(s) | {COLUMNS} |", SEPARATOR]
    lines += ["| " + " | ".join(row) + " |" for row in stack_rows]
    lines += [""] + list(stack_notes) + ([""] if stack_notes else [])
    lines += ["## Checkpoint Queue", "", f"| PR | {COLUMNS} |", SEPARATOR]
    lines += ["| " + " | ".join(row) + " |" for row in queue_rows]
    lines += [""] + list(queue_notes) + ([""] if queue_notes else [])
    lines += ["## Base", "", "- **Branch:** `substrate-1.0`", f"- **Upstream base:** v1.0 ({clink(base)})",
              "- **Last checkpoint:** 2026-01-01, the first one.", "", "## Checkpoints", "",
              "| Date | Base | Absorbed | Dropped | Report |", "| :--- | :--- | :--- | :--- | :--- |", "",
              "## Glossary", "", "- Words.", ""]
    return "\n".join(lines)


class Repo:
    """A throwaway repository with the toy upstream and fork in it."""

    def __init__(self, path):
        self.path = path
        self.env = dict(os.environ, GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_SYSTEM=os.devnull,
                        GIT_AUTHOR_NAME="Dev", GIT_AUTHOR_EMAIL="dev@example.com",
                        GIT_COMMITTER_NAME="Dev", GIT_COMMITTER_EMAIL="dev@example.com")
        self.git("init", "-q", "-b", "upstream-main")
        self.git("config", "core.abbrev", "9")
        self.build()

    def git(self, *args, env=None):
        res = subprocess.run(["git", *args], cwd=self.path, env=env or self.env, capture_output=True, text=True)
        if res.returncode != 0:
            raise AssertionError(f"git {' '.join(args)}: {res.stderr}")
        return res.stdout.rstrip("\n")

    def helper(self, *args):
        """Runs the helper. Returns (exit status, output)."""
        res = subprocess.run([sys.executable, HELPER, *args], cwd=self.path, env=self.env,
                             capture_output=True, text=True)
        return res.returncode, res.stdout + res.stderr

    def write(self, name, text):
        full = os.path.join(self.path, name)
        os.makedirs(os.path.dirname(full), exist_ok=True)
        with open(full, "w") as f:
            f.write(text)

    def read(self, name, ref=None):
        if ref:
            return self.git("show", f"{ref}:{name}") + "\n"
        with open(os.path.join(self.path, name)) as f:
            return f.read()

    def commit(self, title, files, author=None):
        for name, text in files.items():
            self.write(name, text)
        self.git("add", "-A")
        env = dict(self.env, GIT_AUTHOR_NAME=author) if author else self.env
        self.git("commit", "-q", "-m", title, env=env)
        return self.git("rev-parse", "HEAD")

    def short(self, commit):
        return self.git("rev-parse", "--verify", f"{commit}^{{commit}}")[:8]

    def titles(self, span):
        return self.git("log", "--reverse", "--format=%s", span).splitlines()

    def build(self):
        self.commit("upstream: first release", {
            "api.txt": "one\ntwo\nthree\n", "core.txt": "alpha\nbeta\n", "dep.txt": "lib 1.0\n"})
        self.git("tag", "v1.0")
        self.commit("upstream: rework api (#150)", {"api.txt": "one\nTWO upstream\nthree\n"})
        self.commit("upstream: core fix, done another way (#200)",
                    {"core.txt": "alpha\nbeta fixed upstream\n", "core2.txt": "extra\n"})
        self.commit("[release-1.1] Cherry-pick #500: add e (#501)", {"e.txt": "e\n"})
        self.commit("upstream: bump lib", {"dep.txt": "lib 1.1\n"})
        self.git("tag", "v1.1")
        self.base = self.git("rev-parse", "v1.0")

        self.git("checkout", "-q", "-b", "substrate-1.0", "v1.0")
        empty = ledger([], [], self.base)
        f1 = self.commit("fork: add governance", {LEDGER: empty, "_fork/policy.txt": "rules\n"})
        f2 = self.commit("fork(ci): runners", {"ci.txt": "runner\n"})
        a = self.commit("feature A: api tweak (#1)", {"api.txt": "one\ntwo fork\nthree\n"})
        b = self.commit("feature B: core fix (#2)", {"core.txt": "alpha\nbeta fixed\n"})
        c = self.commit("feature C: new file (#3)", {"c.txt": "c\n"})
        e = self.commit("feature E: add e (#6)", {"e.txt": "e\n"})
        self.stack = {"f1": f1, "f2": f2, "a": a, "b": b, "c": c, "e": e}

        def cell(commit):
            return f"[`{self.short(commit)}`](https://github.com/example/fork/commit/{commit})"

        self.stack_rows = [
            [cell(f1), "Governance", "fork ops", "2026-01-01", "N/A", "N/A", "@ops", "PRs: #4, #5. Docs"],
            [cell(f2), "CI runners", "fork ops", "2026-01-01", "N/A", "N/A", "@ops", "Runners"],
            [cell(a), "Feature A", "soft", "2020-01-01", f"{upstream(100)}, {upstream(150)}", "N/A", "@ann", "Old and soft [2]"],
            [cell(b), "Feature B", "soft", TODAY, upstream(200), "N/A", "@bob", "Same as upstream"],
            [cell(c), "Feature C", "hard", TODAY, "N/A", f"`{self.short(b)}`", "@cat", "Needs B [1]"],
            [cell(e), "Feature E", "soft", TODAY, upstream(500), "N/A", "@eve", "Upstream backported it"],
        ]
        self.stack_notes = ["- [1]: C was written against B.", "- [2]: A waits on an upstream design."]
        self.commit("chore(fork): checkpoint 2026-01-01",
                    {LEDGER: ledger(self.stack_rows, [], self.base, self.stack_notes)})

        self.git("checkout", "-q", "-b", "dev")
        queue, notes = [], []

        def land(title, files, row=None, note=None, edit=None, author=None):
            if row:
                queue.append(row)
            if note:
                notes.append(note)
            if edit:
                edit()
            files = dict(files)
            if row or note or edit:
                files[LEDGER] = ledger(self.stack_rows, queue, self.base, self.stack_notes, notes)
            return self.commit(title, files, author)

        d = land("feature D: new thing (#10)", {"d.txt": "d\n", "ci.txt": "runner\nd-runner\n"},
                 ["#10", "Feature D", "soft", TODAY, upstream(300), f"`{self.short(a)}`", "@dee", "Built on A [10]"],
                 "- [10]: D calls the api A changes.")
        ops = land("fork ops: one more runner (#11)", {"ci.txt": "runner\nd-runner\nops-runner\n"},
                   ["#11", "More runners", "fork ops", TODAY, "N/A", "N/A", "@ops", "One more"])
        fix = land("fix feature D (#12)", {"d.txt": "d fixed\n"},
                   edit=lambda: queue[0].__setitem__(0, "#10, #12"))
        follow = land("follow-up to feature A (#13)", {"a2.txt": "more A\n"},
                      ["#13", "More of A", "follow-up", TODAY, upstream(101), f"`{self.short(a)}`", "@ann", "Adds a2"])
        bump = land("Bump lib from 1.0 to 1.1", {"dep.txt": "lib 1.1\n"}, author="dependabot[bot]")
        link = land("record the upstream PR of feature C (#14)", {},
                    ["#14", "Link for C", "follow-up", TODAY, upstream(400), f"`{self.short(c)}`", "@cat", "New link"])
        self.new = {"d": d, "ops": ops, "fix": fix, "follow": follow, "bump": bump, "link": link}
        self.dev = self.git("rev-parse", "dev")

    def plan(self, *more):
        status, out = self.helper("plan", "--version-branch", "substrate-1.0", "--dev", self.dev, *more)
        assert status == 0, out
        path = os.path.join(self.git("rev-parse", "--git-path", "fork-checkpoint"), "plan.json")
        path = os.path.join(self.path, path)
        with open(path) as f:
            return path, json.load(f), out

    def place_bump(self, path, plan):
        """What the agent does with the Dependabot commit: its own override row."""
        plan["rows"]["x0"] = {"PR": "N/A", "Description": "Bump of lib", "Kind": "override", "Added Date": TODAY,
                              "Upstream": "N/A", "Depends on": "N/A", "Maintainer": "@ops",
                              "Notes": "Upstream has it in v1.1", "footnotes": {}}
        entry = next(e for e in plan["new"] if e["commit"] == self.new["bump"])
        entry.update(action="pick", row="x0")
        with open(path, "w") as f:
            json.dump(plan, f)

    def regroup(self):
        """Runs regroup through the two conflicts sorting #11 before #10 causes."""
        status, out = self.helper("regroup", "--branch", "preview")
        assert status == 2 and "CONFLICT in regroup" in out and "ci.txt" in out, out
        self.write("ci.txt", "runner\nops-runner\n")
        self.git("add", "ci.txt")
        status, out = self.helper("regroup", "--continue")
        assert status == 2 and "feature D" in out, out
        self.write("ci.txt", "runner\nd-runner\nops-runner\n")
        self.git("add", "ci.txt")
        status, out = self.helper("regroup", "--continue")
        return status, out

    def divergences(self):
        text = self.read(LEDGER)
        body = re.search(r"(?ms)^## Divergences\n(.*?)^## ", text).group(1)
        rows = [[c.strip() for c in line.strip("|").split("|")] for line in body.splitlines() if line.startswith("| [")]
        return rows, body

    def checkpoints(self):
        body = re.search(r"(?ms)^## Checkpoints\n(.*?)^## ", self.read(LEDGER)).group(1)
        return [line for line in body.splitlines() if line.startswith("| 2")]

    def state_file(self, name):
        return os.path.join(self.path, self.git("rev-parse", "--git-path", "fork-checkpoint"), name)


class CheckpointTest(unittest.TestCase):

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.repo = Repo(self.tmp.name)

    def tearDown(self):
        self.tmp.cleanup()

    def test_fixture_ledger_is_valid(self):
        status, out = self.repo.helper("verify-ledger", "--base", "v1.0")
        self.assertEqual(status, 0, out)
        self.assertIn("FLAG", out)  # feature A is soft and old

    def test_plan_places_commits(self):
        repo = self.repo
        _, plan, out = repo.plan()
        actions = {e["title"]: (e["action"], e["into"]) for e in plan["new"]}
        self.assertEqual(actions["feature D: new thing (#10)"], ("pick", None))
        self.assertEqual(actions["fork ops: one more runner (#11)"], ("pick", None))
        self.assertEqual(actions["fix feature D (#12)"], ("squash", repo.new["d"]))
        self.assertEqual(actions["follow-up to feature A (#13)"], ("squash", repo.stack["a"]))
        self.assertEqual(actions["Bump lib from 1.0 to 1.1"], ("unplaced", None))
        self.assertEqual(actions["record the upstream PR of feature C (#14)"], ("ledger-only", repo.stack["c"]))
        self.assertIn("UNPLACED", out)
        self.assertIn("Dependabot", out)
        self.assertIn("did not come through a PR", out)
        self.assertIn("an upstream cherry-pick lands through one", out)
        self.assertNotIn("ABSORBED", out)  # the base does not move
        self.assertEqual(plan["suspicious"], [])
        self.assertEqual(plan["old_base"], repo.base)
        self.assertEqual([e["commit"] for e in plan["stack"]], list(repo.stack.values()))
        # plan is read-only
        self.assertEqual(repo.git("rev-parse", "--abbrev-ref", "HEAD"), "dev")
        self.assertEqual(repo.git("status", "--porcelain"), "")

    def test_plan_finds_absorbed_changes(self):
        repo = self.repo
        _, plan, out = repo.plan("--new-base", "v1.1")
        by_title = {e["title"]: e for e in plan["stack"] + plan["new"]}
        a, b, e = by_title["feature A: api tweak (#1)"], by_title["feature B: core fix (#2)"], by_title["feature E: add e (#6)"]
        self.assertEqual(a["absorb"], "partly")
        self.assertEqual(list(a["upstream_has"]), ["150"])
        self.assertEqual(a["upstream_missing"], ["100"])
        self.assertEqual(b["absorb"], "absorbed")
        self.assertEqual(repo.git("log", "-1", "--format=%s", b["upstream_has"]["200"][0]),
                         "upstream: core fix, done another way (#200)")
        # Upstream's release branches title a backport "Cherry-pick #N: ...".
        self.assertEqual(e["absorb"], "absorbed")
        self.assertEqual(repo.git("log", "-1", "--format=%s", e["upstream_has"]["500"][0]),
                         "[release-1.1] Cherry-pick #500: add e (#501)")
        for title in ("fork: add governance", "feature C: new file (#3)", "feature D: new thing (#10)"):
            self.assertIsNone(by_title[title]["absorb"], title)
        self.assertIn("PARTLY ABSORBED", out)
        self.assertIn("it does not have #100", out)
        self.assertRegex(out, r"(?m)^ABSORBED \w+ feature B")

    def test_regroup_refuses_unplaced(self):
        self.repo.plan()
        status, out = self.repo.helper("regroup", "--branch", "preview")
        self.assertNotEqual(status, 0)
        self.assertIn("unplaced", out)

    def test_routine_checkpoint(self):
        repo = self.repo
        path, plan, _ = repo.plan()
        repo.place_bump(path, plan)
        status, out = repo.regroup()
        self.assertEqual(status, 0, out)
        self.assertIn("every file except the ledger is the same as on dev", out)
        self.assertEqual(repo.git("diff", "--name-only", repo.dev, "HEAD"), LEDGER)
        self.assertEqual(repo.titles("v1.0..HEAD"), [
            "fork: add governance", "fork(ci): runners", "fork ops: one more runner (#11)",
            "feature A: api tweak (#1)", "feature B: core fix (#2)", "feature C: new file (#3)",
            "feature E: add e (#6)", "feature D: new thing (#10)", "Bump lib from 1.0 to 1.1"])
        # The two commits nothing was sorted in front of keep their hashes.
        self.assertEqual(repo.git("rev-parse", "HEAD~7"), repo.stack["f2"])
        # New commits lost their ledger change, and squashes say what they hold.
        self.assertEqual(repo.git("log", "--format=%h", f"{repo.stack['f1']}..HEAD", "--", LEDGER), "")
        self.assertIn("Also includes: follow-up to feature A (#13)", repo.git("log", "-1", "--format=%B", "HEAD~5"))
        self.assertIn("Also includes: fix feature D (#12)", repo.git("log", "-1", "--format=%B", "HEAD~1"))
        self.assertEqual(repo.git("log", "-1", "--format=%an", "HEAD"), "dependabot[bot]")

        status, out = repo.helper("rebase")
        self.assertNotEqual(status, 0)  # the base does not move

        # The check command: fine with no feature applied, and it finds the commit that breaks it.
        status, out = repo.helper("check", "--fork-ops", "--command", "grep -q ops-runner ci.txt && test ! -e d.txt")
        self.assertEqual(status, 0, out)
        self.assertIn("the last fork ops commit", out)
        status, out = repo.helper("check", "--command", "test ! -e d.txt")
        self.assertEqual(status, 1, out)
        self.assertIn(f"The first commit that fails is {repo.short('HEAD~1')} (feature D: new thing (#10))", out)
        self.assertEqual(repo.git("status", "--porcelain"), "")
        self.assertEqual(repo.git("worktree", "list").count("\n"), 0)

        status, out = repo.helper("seal")
        self.assertNotEqual(status, 0)  # the report comes first
        name = "_fork/checkpoints/2026-02-02-substrate-1.0.md"
        status, out = repo.helper("report", "--date", "2026-02-02")
        self.assertEqual(status, 0, out)
        self.assertIn(name, out)
        self.assertEqual(repo.git("status", "--porcelain"), f"?? {os.path.dirname(name)}/")
        status, out = repo.helper("report")
        self.assertNotEqual(status, 0)  # it does not write over a report
        self.assertIn("--overwrite", out)

        status, out = repo.helper("seal")
        self.assertEqual(status, 0, out)
        self.assertIn("places marked **FILL IN**", out)
        self.assertEqual(repo.git("log", "-1", "--format=%s"), "chore(fork): checkpoint 2026-02-02")
        self.assertNotIn("Signed-off-by", repo.git("log", "-1", "--format=%B"))
        self.assertEqual(repo.git("diff", "--name-only", "HEAD~1", "HEAD").splitlines(), [name, LEDGER])
        self.assertEqual(repo.git("diff", "--name-only", repo.dev, "HEAD").splitlines(), [name, LEDGER])
        self.assertEqual(repo.checkpoints(),
                         ["| 2026-02-02 | v1.0 | N/A | N/A | [report](checkpoints/2026-02-02-substrate-1.0.md) |"])
        rows, body = repo.divergences()
        self.assertEqual([row[1] for row in rows], [
            "Governance", "CI runners", "More runners", "Feature A", "Feature B", "Feature C", "Feature E",
            "Feature D", "Bump of lib"])
        stack = repo.git("rev-list", "--reverse", "v1.0..HEAD~1").splitlines()
        for row, commit in zip(rows, stack):
            self.assertEqual(row[0], f"[`{repo.short(commit)}`](https://github.com/example/fork/commit/{commit})")
        by_name = {row[1]: row for row in rows}
        # A follow-up row adds its upstream link and its PR number, and is not carried.
        self.assertEqual(by_name["Feature A"][4], f"{upstream(100)}, {upstream(150)}, {upstream(101)}")
        self.assertTrue(by_name["Feature A"][7].startswith("PRs: #1, #13. Old and soft"), by_name["Feature A"][7])
        self.assertEqual(by_name["Feature C"][4], upstream(400))
        self.assertNotIn("More of A", body)
        self.assertNotIn("Link for C", body)
        # Depends on follows the commits, and dates do not move.
        self.assertEqual(by_name["Feature C"][5], f"`{repo.short(stack[4])}`")
        self.assertEqual(by_name["Feature D"][5], f"`{repo.short(stack[3])}`")
        self.assertEqual(by_name["Feature D"][3], TODAY)
        self.assertEqual(by_name["Feature A"][3], "2020-01-01")
        self.assertTrue(by_name["Feature D"][7].startswith("PRs: #10, #12. Built on A"), by_name["Feature D"][7])
        # Notes are renumbered in row order and stay under the table.
        self.assertIn("Old and soft [1]", by_name["Feature A"][7])
        self.assertIn("Needs B [2]", by_name["Feature C"][7])
        self.assertIn("[3]", by_name["Feature D"][7])
        self.assertIn("- [1]: A waits on an upstream design.\n- [2]: C was written against B.\n"
                      "- [3]: D calls the api A changes.\n", body)
        text = repo.read(LEDGER)
        queue = re.search(r"(?ms)^## Checkpoint Queue\n(.*?)^## ", text).group(1)
        self.assertEqual([line for line in queue.splitlines() if line.strip()], [f"| PR | {COLUMNS} |", SEPARATOR])
        self.assertIn(f"- **Upstream base:** v1.0 ({clink(repo.base)})", text)
        self.assertIn("- **Last checkpoint:** 2026-02-02, same base.", text)
        self.assertIn("Intro.", text)
        self.assertIn("## Glossary", text)
        status, out = repo.helper("verify-ledger", "--tidy", "--base", "v1.0")
        self.assertEqual(status, 0, out)

        report = repo.read(name)
        self.assertIn("- Reason: **FILL IN**", report)
        self.assertIn("- Status: draft", report)
        self.assertIn("- Maintainer: **FILL IN**", report)
        self.assertIn(f"- Base: v1.0 ({clink(repo.base)})", report)
        self.assertIn("`verify-rebase`: N/A (same base)", report)
        self.assertNotIn("- Rows:", report)
        self.assertNotIn("## Files to review", report)
        carried = report.split("## Carried Over")[1].split("## ")[0]
        self.assertIn("internal churn", carried)
        self.assertIn("Failed `test ! -e d.txt` on the whole stack", carried)
        self.assertIn(f"| Feature D: {upstream(300)}, #10, #12 |", carried)
        self.assertIn("| @dee |", carried)
        self.assertIn("| None. |", carried)
        notes = report.split("## Additional Notes")[1]
        self.assertIn("soft for over a month", notes)
        self.assertIn("Bump lib from 1.0 to 1.1): no queue row; placed as", notes)
        active = report.split("## Active stack\n\n")[1].split("\n\n## Additional Notes")[0]
        ledger_div = text.split("## Divergences\n\n")[1].split("\n\n## Checkpoint Queue")[0]
        carried_rows = [l for l in carried.splitlines() if l.startswith("| ")][2:]
        active_rows = [l for l in active.splitlines() if l.startswith("| ")][2:]
        self.assertEqual(len(carried_rows), len(active_rows))
        self.assertEqual(active, ledger_div)
        for heading in ("Validation", "Absorbed by upstream", "Dropped by decision",
                        "Carried Over", "API Changes", "Active stack", "Additional Notes"):
            self.assertIn(f"\n## {heading}\n", report)

        # Unlinked substrate#N mentions inside a linked report fail verify-ledger.
        with open(os.path.join(repo.path, name), "a") as f:
            f.write("\nSee substrate#999.\n")
        status, out = repo.helper("verify-ledger", "--tidy", "--base", "v1.0")
        self.assertNotEqual(status, 0)
        self.assertIn("unlinked substrate#999", out)

        # The ledger's log points at the report, and verify-ledger wants the file.
        os.remove(os.path.join(repo.path, name))
        status, out = repo.helper("verify-ledger", "--tidy", "--base", "v1.0")
        self.assertNotEqual(status, 0)
        self.assertIn("the report checkpoints/2026-02-02-substrate-1.0.md does not exist", out)

    def test_release_checkpoint(self):
        repo = self.repo
        path, plan, out = repo.plan("--new-base", "v1.1")
        self.assertIn("moves to v1.1", out)
        repo.place_bump(path, plan)
        status, out = repo.regroup()
        self.assertEqual(status, 0, out)
        status, out = repo.helper("report")
        self.assertNotEqual(status, 0)  # rebase comes first when the base moves
        old_tip = repo.git("rev-parse", "HEAD")

        status, out = repo.helper("rebase")
        self.assertEqual(status, 2, out)
        self.assertIn("CONFLICT in rebase while replaying", out)
        self.assertIn("feature A", out)
        # A is partly absorbed: the conflict says what the new base already has.
        self.assertIn("The new base already has upstream #150", out)
        status, out = repo.helper("rebase", "--continue")
        self.assertNotEqual(status, 0)  # nothing resolved yet
        self.assertIn("still in conflict", out)
        repo.write("api.txt", "one\nTWO upstream, two fork\nthree\n")
        repo.git("add", "api.txt")
        status, out = repo.helper("rebase", "--continue")
        self.assertEqual(status, 0, out)
        # B was merged upstream in another shape: it is not replayed, and it is compared.
        self.assertRegex(out, r"ABSORBED \w+ \(feature B: core fix \(#2\)\): not replayed. 1 files: 0 identical, "
                              r"0 same change, 1 differs, 0 only ours; 1 only in upstream's")
        self.assertRegex(out, r"ABSORBED \w+ \(feature E: add e \(#6\)\): not replayed. 1 files: 1 identical")
        # The Dependabot bump is the same change as upstream's: it comes out empty.
        self.assertRegex(out, r"DROPPED \w+ \(Bump lib from 1.0 to 1.1\): empty on the new base")
        self.assertIn("REVIEW (upstream differs between the bases): api.txt", out)
        self.assertNotIn("FAIL", out)
        self.assertEqual(repo.titles("v1.1..HEAD"), [
            "fork: add governance", "fork(ci): runners", "fork ops: one more runner (#11)",
            "feature A: api tweak (#1)", "feature C: new file (#3)", "feature D: new thing (#10)"])
        self.assertEqual(repo.read("api.txt"), "one\nTWO upstream, two fork\nthree\n")
        self.assertEqual(repo.read("core.txt"), "alpha\nbeta fixed upstream\n")
        self.assertEqual(repo.read("dep.txt"), "lib 1.1\n")
        regrouped_b = repo.git("log", "--format=%H", "--grep=feature B", f"v1.0..{old_tip}")
        with open(repo.state_file(f"absorbed-{regrouped_b[:8]}.md")) as f:
            comparison = f.read()
        self.assertIn("## Only in upstream's\n\n- `core2.txt`", comparison)
        self.assertIn("### core.txt", comparison)
        self.assertIn("+beta fixed upstream", comparison)

        status, out = repo.helper("report", "--date", "2026-03-03")
        self.assertEqual(status, 0, out)
        status, out = repo.helper("seal")
        self.assertEqual(status, 0, out)
        rows, body = repo.divergences()
        self.assertEqual([row[1] for row in rows],
                         ["Governance", "CI runners", "More runners", "Feature A", "Feature C", "Feature D"])
        by_name = {row[1]: row for row in rows}
        self.assertEqual(by_name["Feature C"][5], "N/A")  # it depended on B, which upstream absorbed
        self.assertIn("which is gone", out)
        text = repo.read(LEDGER)
        v11 = repo.git("rev-parse", "v1.1")
        self.assertIn(f"- **Upstream base:** v1.1 ({clink(v11)})", text)
        self.assertIn("- **Last checkpoint:** 2026-03-03, moved from v1.0.", text)
        # The log names what was absorbed by its upstream PRs. The bump has no PR to name.
        self.assertEqual(repo.checkpoints(), [
            f"| 2026-03-03 | v1.0 to v1.1 | {upstream(200)}, {upstream(500)}, and 1 more | N/A | "
            "[report](checkpoints/2026-03-03-substrate-1.0.md) |"])
        status, out = repo.helper("verify-ledger", "--tidy", "--base", "v1.1")
        self.assertEqual(status, 0, out)

        report = repo.read("_fork/checkpoints/2026-03-03-substrate-1.0.md")
        self.assertEqual(repo.git("diff", "--name-only", "HEAD~1", "HEAD").splitlines(),
                         ["_fork/checkpoints/2026-03-03-substrate-1.0.md", LEDGER])
        self.assertIn(f"- Base: v1.0 ({clink(repo.base)}) to v1.1 ({clink(v11)})", report)
        self.assertIn("## Dropped by decision\n\n| Change | Previous fork commit | Reason |\n| :--- | :--- | :--- |\n\n## Carried Over", report)
        absorbed = report.split("## Absorbed by upstream")[1].split("## ")[0]
        self.assertNotIn("maintainer confirms", absorbed.lower())
        self.assertRegex(absorbed, rf"\| Feature B: {re.escape(upstream(200))} \(\[`[0-9a-f]{{8}}`\]\(https://github\.com/example/fork/commit/[0-9a-f]{{40}}\)\), #2 \| {re.escape(clink(repo.stack['b']))} \| 1 files: 0 identical")
        self.assertIn("Look at: `core.txt`", absorbed)
        self.assertRegex(absorbed, rf"\| Feature E: {re.escape(upstream(500))} \(\[`[0-9a-f]{{8}}`\]\(https://github\.com/example/fork/commit/[0-9a-f]{{40}}\)\), #6 \| {re.escape(clink(repo.stack['e']))} \| 1 files: 1 identical")
        self.assertRegex(absorbed, r"\| Bump of lib \| \[`[0-9a-f]{8}`\]\(https://github\.com/example/fork/commit/[0-9a-f]{40}\) \| Empty on new base; identical change\. \| Identical\. \|")
        carried = report.split("## Carried Over")[1].split("## ")[0]
        self.assertIn(f"| Feature A: {upstream(100)}, {upstream(150)}, {upstream(101)}, #1, #13 | {clink(repo.stack['a'])} |", carried)
        self.assertRegex(carried, rf"upstream drift in `api\.txt` \(new base already has {re.escape(upstream(150))} \(\[`[0-9a-f]{{8}}`\]\(https://github\.com/example/fork/commit/[0-9a-f]{{40}}\)\)\)")
        self.assertIn("internal churn", carried)
        self.assertNotIn("## Files to review", report)
        active = report.split("## Active stack\n\n")[1].split("\n\n## Additional Notes")[0]
        ledger_div = text.split("## Divergences\n\n")[1].split("\n\n## Checkpoint Queue")[0]
        carried_rows = [l for l in carried.splitlines() if l.startswith("| ")][2:]
        active_rows = [l for l in active.splitlines() if l.startswith("| ")][2:]
        self.assertEqual(len(carried_rows), len(active_rows))
        self.assertEqual(active, ledger_div)
        with open(repo.state_file("range-diff.txt")) as f:
            self.assertIn("feature A", f.read())

        # rebase --abort puts the branch back where regroup left it.
        status, out = repo.helper("rebase", "--abort")
        self.assertEqual(status, 0, out)
        self.assertEqual(repo.git("rev-parse", "HEAD"), old_tip)

    def test_rebase_drops_only_by_decision(self):
        repo = self.repo
        path, plan, _ = repo.plan("--new-base", "v1.1")
        repo.place_bump(path, plan)
        self.assertEqual(repo.regroup()[0], 0)
        status, out = repo.helper("rebase")
        self.assertEqual(status, 2, out)
        self.assertIn("Never drop a change upstream did not merge", out)
        status, out = repo.helper("rebase", "--drop", " ")
        self.assertNotEqual(status, 0)  # a drop needs the maintainer's reason
        status, out = repo.helper("rebase", "--drop", "the 1.1 line does not carry A")
        self.assertEqual(status, 0, out)
        self.assertRegex(out, r"DROPPED BY DECISION \w+ \(feature A: api tweak \(#1\)\): the 1.1 line does not carry A")
        self.assertNotIn("feature A: api tweak (#1)", repo.titles("v1.1..HEAD"))
        # verify-rebase does not complain about the dropped commit's files.
        self.assertNotIn("FAIL", out)
        self.assertEqual(repo.helper("report", "--date", "2026-03-03")[0], 0)
        report = repo.read("_fork/checkpoints/2026-03-03-substrate-1.0.md")
        dropped = report.split("## Dropped by decision")[1].split("## ")[0]
        self.assertIn(f"| Feature A: {upstream(100)}, {upstream(150)}, #1 | {clink(repo.stack['a'])} | "
                      "the 1.1 line does not carry A; conflicted in `api.txt`. |", dropped)
        self.assertNotIn("Feature A", report.split("## Carried Over")[1].split("## ")[0])
        self.assertEqual(repo.helper("seal")[0], 0)
        self.assertEqual(repo.checkpoints(), [
            f"| 2026-03-03 | v1.0 to v1.1 | {upstream(200)}, {upstream(500)}, and 1 more | {upstream(100)}, {upstream(150)} | "
            "[report](checkpoints/2026-03-03-substrate-1.0.md) |"])

    def test_plan_can_drop_with_a_reason(self):
        repo = self.repo
        path, plan, _ = repo.plan("--new-base", "v1.1")
        repo.place_bump(path, plan)
        with open(path) as f:
            plan = json.load(f)
        entry = next(e for e in plan["stack"] if e["commit"] == repo.stack["a"])
        entry["absorb"] = "drop"
        with open(path, "w") as f:
            json.dump(plan, f)
        self.assertEqual(repo.regroup()[0], 0)
        status, out = repo.helper("rebase")
        self.assertNotEqual(status, 0)
        self.assertIn("give the maintainer's \"reason\"", out)

    def test_regroup_abort(self):
        repo = self.repo
        path, plan, _ = repo.plan()
        repo.place_bump(path, plan)
        status, out = repo.helper("regroup", "--branch", "preview")
        self.assertEqual(status, 2, out)
        status, out = repo.helper("regroup", "--abort")
        self.assertEqual(status, 0, out)
        self.assertEqual(repo.git("rev-parse", "--abbrev-ref", "HEAD"), "dev")
        self.assertEqual(repo.git("status", "--porcelain"), "")
        self.assertEqual(repo.git("branch", "--list", "preview"), "")
        self.assertNotEqual(repo.helper("regroup", "--continue")[0], 0)

    def test_regroup_fails_when_the_tree_differs(self):
        repo = self.repo
        path, plan, _ = repo.plan()
        entry = next(e for e in plan["new"] if e["commit"] == repo.new["bump"])
        entry["action"] = "drop"
        with open(path, "w") as f:
            json.dump(plan, f)
        status, out = repo.regroup()
        self.assertEqual(status, 1, out)
        self.assertIn("FAIL the result is not the same as dev", out)
        self.assertIn("dep.txt", out)

    def test_nothing_new_is_a_no_op(self):
        repo = self.repo
        status, out = repo.helper("plan", "--version-branch", "substrate-1.0", "--dev", "substrate-1.0")
        self.assertEqual(status, 0, out)
        status, out = repo.helper("regroup", "--branch", "preview")
        self.assertEqual(status, 0, out)
        self.assertEqual(repo.git("rev-parse", "HEAD"), repo.stack["e"])
        self.assertEqual(repo.helper("report", "--date", "2026-01-01")[0], 0)
        status, out = repo.helper("seal")
        self.assertEqual(status, 0, out)
        rows, body = repo.divergences()
        self.assertEqual(["| " + " | ".join(row) + " |" for row in rows],
                         ["| " + " | ".join(row).replace("[2]", "[1]").replace("Needs B [1]", "Needs B [2]") + " |"
                          for row in repo.stack_rows])

    def test_seal_matches_amended_commits_by_position(self):
        repo = self.repo
        path, plan, _ = repo.plan()
        repo.place_bump(path, plan)
        self.assertEqual(repo.regroup()[0], 0)
        self.assertEqual(repo.helper("report")[0], 0)
        before_full = repo.git("rev-parse", "HEAD")
        before = repo.short("HEAD")
        repo.git("commit", "-q", "--amend", "--no-edit", "--reset-author")
        status, out = repo.helper("seal")
        self.assertEqual(status, 0, out)
        self.assertIn("matching them by position", out)
        # The report was written before the amend: seal puts the new short and full hashes in it.
        report = repo.read(f"_fork/checkpoints/{TODAY}-substrate-1.0.md")
        after_full = repo.git("rev-parse", "HEAD~1")
        self.assertIn(after_full, report)
        self.assertIn(f"[`{repo.short('HEAD~1')}`]", report)
        self.assertNotIn(before_full, report)
        self.assertNotIn(before, report)

    def test_cross_minor_target_branch_and_manual_upstream_has(self):
        repo = self.repo
        path, plan, out = repo.plan("--new-base", "v1.1", "--target-branch", "substrate-1.1")
        self.assertIn("Branch: substrate-1.0 -> substrate-1.1", out)
        self.assertEqual(plan["branch"], "substrate-1.1")
        repo.place_bump(path, plan)
        with open(path) as f:
            plan = json.load(f)
        upstream_bump = repo.git("rev-parse", "v1.1")
        bump_entry = next(e for e in plan["new"] if e["commit"] == repo.new["bump"])
        bump_entry["absorb"] = "absorbed"
        bump_entry["upstream_has"] = {"700": [upstream_bump]}
        with open(path, "w") as f:
            json.dump(plan, f)
        self.assertEqual(repo.regroup()[0], 0)
        self.assertEqual(repo.helper("rebase")[0], 2)
        repo.write("api.txt", "one\nTWO upstream, two fork\nthree\n")
        repo.git("add", "api.txt")
        self.assertEqual(repo.helper("rebase", "--continue")[0], 0)
        self.assertEqual(repo.helper("report", "--date", "2026-04-04")[0], 0)
        status, out = repo.helper("seal")
        self.assertEqual(status, 0, out)
        text = repo.read(LEDGER)
        self.assertIn("- **Branch:** `substrate-1.1`", text)
        self.assertNotIn("``substrate-1.1`", text)
        self.assertEqual(repo.checkpoints(), [
            f"| 2026-04-04 | v1.0 to v1.1 | {upstream(200)}, {upstream(500)}, {upstream(700)} | N/A | "
            "[report](checkpoints/2026-04-04-substrate-1.1.md) |"])

    def test_report_status_footnotes_and_length_warnings(self):
        repo = self.repo
        status, out = repo.helper("plan", "--version-branch", "substrate-1.0", "--dev", "substrate-1.0")
        self.assertEqual(status, 0, out)
        self.assertEqual(repo.helper("regroup", "--branch", "preview")[0], 0)
        name = "_fork/checkpoints/2026-05-05-substrate-1.0.md"
        self.assertEqual(repo.helper("report", "--date", "2026-05-05")[0], 0)
        self.assertEqual(repo.helper("seal")[0], 0)
        base_report = repo.read(name)

        def check(text):
            repo.write(name, text)
            return repo.helper("verify-ledger", "--tidy", "--base", "v1.0")

        # finalized fails while **FILL IN** remains, and passes once filled with clean footnotes and code spans.
        status, out = check(base_report.replace("- Status: draft", "- Status: finalized"))
        self.assertNotEqual(status, 0)
        self.assertIn("cannot be finalized", out)

        status, out = check(base_report.replace("- Status: draft", "- Status: bogus"))
        self.assertNotEqual(status, 0)
        self.assertIn("invalid Status", out)

        clean = (base_report
                 .replace("**FILL IN**", "Done.")
                 .replace("- Status: draft", "- Status: finalized")
                 .replace("| None. | Not run. |", "| Touched `foo[0]`. [1] | Not run. |", 1)
                 .rstrip("\n") + "\n- Report-wide note.\n- [1]: Short logic explanation.\n")
        status, out = check(clean)
        self.assertEqual(status, 0, out)
        self.assertNotIn("WARN ", out)

        # Missing and unreferenced footnote marks fail.
        status, out = check(clean.replace("\n- [1]: Short logic explanation.", ""))
        self.assertNotEqual(status, 0)
        self.assertIn("note [1] is used in a report table and missing", out)

        status, out = check(clean + "\n- [2]: Unused note.\n")
        self.assertNotEqual(status, 0)
        self.assertIn("note [2] in '## Additional Notes' is not referenced", out)

        # Subheadings, nested bullets, HTML anchors, and same-page table anchor links fail.
        for bad, expected in (
            (clean + "\n### Heading\n", "no subheadings"),
            (clean + "\n  - nested\n", "no nested bullets"),
            (clean + "\n- <a id=\"x\"></a>anchor\n", "HTML anchors"),
            (clean.replace("[1]", "[details](#x)", 1).replace("\n- [1]: Short logic explanation.", ""), "anchor links"),
        ):
            status, out = check(bad)
            self.assertNotEqual(status, 0, expected)
            self.assertIn(expected, out)

        # Long prose cells and notes emit WARN without failing exit status; link URLs are not counted.
        long_cell = "x" * 121
        long_note = "y" * 241
        warned = (clean
                  .replace("Touched `foo[0]`. [1]", f"{long_cell} [1]", 1)
                  .replace("Short logic explanation.", f"word {long_note}"))
        status, out = check(warned)
        self.assertEqual(status, 0, out)
        self.assertIn("WARN ", out)
        self.assertIn("121 visible chars", out)
        self.assertIn("246 visible chars", out)

        url_heavy = clean.replace(
            "Touched `foo[0]`. [1]",
            "See " + ", ".join(upstream(n) for n in range(100, 105)) + ". [1]", 1)
        status, out = check(url_heavy)
        self.assertEqual(status, 0, out)
        self.assertNotIn("WARN ", out)

    def test_report_truncates_many_conflicts_and_omits_compiler_tail(self):
        repo = self.repo
        repo.git("checkout", "-q", "v1.1")
        repo.commit("upstream: touch three files", {"f1.txt": "u1\n", "f2.txt": "u2\n", "f3.txt": "u3\n"})
        repo.git("tag", "-f", "v1.1")
        repo.git("checkout", "-q", "dev")
        repo.commit("feature F: touch three files (#15)", {"f1.txt": "f1\n", "f2.txt": "f2\n", "f3.txt": "f3\n",
                                                            LEDGER: repo.read(LEDGER).replace(
                                                                "| #14 |",
                                                                f"| #15 | Feature F | soft | {TODAY} | N/A | N/A | @ops | Three files |\n| #14 |")})
        repo.dev = repo.git("rev-parse", "dev")
        path, plan, _ = repo.plan("--new-base", "v1.1")
        repo.place_bump(path, plan)
        self.assertEqual(repo.regroup()[0], 0)
        self.assertEqual(repo.helper("rebase")[0], 2)
        repo.write("api.txt", "one\nTWO upstream, two fork\nthree\n")
        repo.git("add", "api.txt")
        self.assertEqual(repo.helper("rebase", "--continue")[0], 2)
        for name in ("f1.txt", "f2.txt", "f3.txt"):
            repo.write(name, "merged\n")
            repo.git("add", name)
        self.assertEqual(repo.helper("rebase", "--continue")[0], 0)
        self.assertEqual(repo.helper("check", "--command", "test ! -e f1.txt || { printf 'UNIQUE_%s\\n' COMPILER_ERR; exit 1; }")[0], 1)
        self.assertEqual(repo.helper("report", "--date", "2026-06-06")[0], 0)
        carried = repo.read("_fork/checkpoints/2026-06-06-substrate-1.0.md").split("## Carried Over")[1].split("## ")[0]
        self.assertIn("upstream drift in 3 files", carried)
        self.assertNotIn("`f1.txt`, `f2.txt`, `f3.txt`", carried)
        self.assertNotIn("UNIQUE_COMPILER_ERR", carried)

    def test_sign_off(self):
        repo = self.repo

        def run_tty(reply, *args):
            master, slave = pty.openpty()
            proc = subprocess.Popen(
                [sys.executable, HELPER, "sign-off", *args],
                cwd=repo.path, env=repo.env,
                stdin=slave, stdout=slave, stderr=slave, close_fds=True,
            )
            os.close(slave)
            if reply:
                os.write(master, reply.encode())
            chunks = []
            while True:
                try:
                    data = os.read(master, 4096)
                except OSError:
                    break
                if not data:
                    break
                chunks.append(data)
            os.close(master)
            return proc.wait(), b"".join(chunks).decode(errors="replace")

        path, plan, _ = repo.plan()
        repo.place_bump(path, plan)
        self.assertEqual(repo.regroup()[0], 0)
        self.assertEqual(repo.helper("report", "--date", "2026-06-07")[0], 0)
        report = "_fork/checkpoints/2026-06-07-substrate-1.0.md"
        repo.helper("seal")
        preview = repo.git("rev-parse", "--abbrev-ref", "HEAD")

        # Non-TTY invocation is rejected without mutating HEAD or the report.
        before_tip = repo.git("rev-parse", "HEAD")
        res = subprocess.run(
            [sys.executable, HELPER, "sign-off"],
            cwd=repo.path, env=repo.env, stdin=subprocess.DEVNULL, capture_output=True, text=True,
        )
        self.assertNotEqual(res.returncode, 0)
        self.assertIn("TTY", res.stdout + res.stderr)
        self.assertEqual(repo.git("rev-parse", "HEAD"), before_tip)

        # Unfinished report (**FILL IN**) is refused and restored untouched.
        status, out = run_tty("y\n")
        self.assertNotEqual(status, 0, out)
        self.assertIn("failed checks", out)
        self.assertIn("- Status: draft", repo.read(report))
        self.assertEqual(repo.git("status", "--porcelain"), "")

        # Replace remaining placeholders and seal as "in progress".
        cleaned = (repo.read(report)
                   .replace("- Status: draft", "- Status: in progress", 1)
                   .replace("**FILL IN**", "Checked."))
        repo.write(report, cleaned)
        repo.git("add", report)
        repo.git("commit", "-q", "--amend", "--no-edit")
        before_tip = repo.git("rev-parse", "HEAD")
        before_stack = repo.git("log", "--reverse", "--format=%H", "v1.0..HEAD~1")

        # Declining skips the branch and restores the report cleanly.
        status, out = run_tty("n\n")
        self.assertEqual(status, 0, out)
        self.assertIn(f"skipped {preview}", out)
        self.assertEqual(repo.git("rev-parse", "HEAD"), before_tip)
        self.assertIn("- Status: in progress", repo.read(report))
        self.assertEqual(repo.git("status", "--porcelain"), "")

        # Non-checkpoint branch is refused.
        status, out = run_tty("y\n", "dev")
        self.assertNotEqual(status, 0)
        self.assertIn("not a checkpoint commit", out)
        self.assertEqual(repo.git("rev-parse", "--abbrev-ref", "HEAD"), preview)

        # Accepting from another checked-out branch finalizes, adds Signed-off-by,
        # preserves stack hashes below tip, and restores the starting branch.
        repo.git("checkout", "-q", "dev")
        status, out = run_tty("y\n", preview)
        self.assertEqual(status, 0, out)
        self.assertIn(f"signed off {preview}:", out)
        self.assertEqual(repo.git("rev-parse", "--abbrev-ref", "HEAD"), "dev")
        self.assertNotEqual(repo.git("rev-parse", preview), before_tip)
        self.assertEqual(repo.git("log", "--reverse", "--format=%H", f"v1.0..{preview}~1"), before_stack)
        self.assertIn("Signed-off-by:", repo.git("log", "-1", "--format=%B", preview))
        repo.git("checkout", "-q", preview)
        self.assertIn("- Status: finalized", repo.read(report))
        status, out = repo.helper("verify-ledger", "--tidy", "--base", "v1.0")
        self.assertEqual(status, 0, out)

    def test_plan_blocks_unacked_governance_and_reports_acked(self):
        repo = self.repo
        repo.git("checkout", "-q", "v1.1")
        repo.commit("upstream: add governance, ownership, and workflow", {
            "CODEOWNERS": "* @upstream\n",
            "cmd/api/OWNERS": "approvers:\n- upstream\n",
            "CONTRIBUTING.md": "DCO rules\n",
            ".github/workflows/triage.yaml": "name: triage\n",
            "vendor/dep/OWNERS": "ignored\n",
        })
        repo.git("tag", "-f", "v1.1")
        repo.git("checkout", "-q", "substrate-1.0")

        plan_path = repo.state_file("plan.json")
        self.assertFalse(os.path.exists(plan_path))

        status, out = repo.helper("plan", "--version-branch", "substrate-1.0", "--dev", "substrate-1.0", "--new-base", "v1.1")
        self.assertNotEqual(status, 0)
        self.assertFalse(os.path.exists(plan_path))
        for expected in ("CODEOWNERS", "cmd/api/OWNERS", "CONTRIBUTING.md", ".github/workflows/triage.yaml",
                         "git diff", "--ack-governance .github/workflows/triage.yaml"):
            self.assertIn(expected, out)
        self.assertNotIn("vendor/dep/OWNERS", out)

        status, out = repo.helper("plan", "--version-branch", "substrate-1.0", "--dev", "substrate-1.0", "--new-base", "v1.1",
                                  "--ack-governance", "CODEOWNERS")
        self.assertNotEqual(status, 0)
        self.assertFalse(os.path.exists(plan_path))

        status, out = repo.helper(
            "plan", "--version-branch", "substrate-1.0", "--dev", "substrate-1.0", "--new-base", "v1.1",
            "--ack-governance", "CODEOWNERS",
            "--ack-governance", "cmd/api/OWNERS",
            "--ack-governance", "CONTRIBUTING.md",
            "--ack-governance", "./.github/workflows/triage.yaml",
        )
        self.assertEqual(status, 0, out)
        self.assertTrue(os.path.exists(plan_path))
        self.assertIn("GOVERNANCE (acked): [A] .github/workflows/triage.yaml (workflow)", out)
        with open(plan_path) as f:
            plan = json.load(f)
        self.assertEqual(
            [(c["path"], c["status"], c["category"]) for c in plan["governance_changes"]],
            [
                (".github/workflows/triage.yaml", "A", "workflow"),
                ("CODEOWNERS", "A", "ownership"),
                ("CONTRIBUTING.md", "A", "governance"),
                ("cmd/api/OWNERS", "A", "ownership"),
            ],
        )

        self.assertEqual(repo.helper("regroup", "--branch", "preview")[0], 0)
        self.assertEqual(repo.helper("rebase")[0], 2)
        repo.write("api.txt", "one\nTWO upstream, two fork\nthree\n")
        repo.git("add", "api.txt")
        self.assertEqual(repo.helper("rebase", "--continue")[0], 0)
        self.assertEqual(repo.helper("report", "--date", "2026-06-08")[0], 0)
        notes = repo.read("_fork/checkpoints/2026-06-08-substrate-1.0.md").split("## Additional Notes")[1]
        for expected in (
            "- Governance change ([A] `.github/workflows/triage.yaml`, workflow): **FILL IN**",
            "- Governance change ([A] `CODEOWNERS`, ownership): **FILL IN**",
            "- Governance change ([A] `CONTRIBUTING.md`, governance): **FILL IN**",
            "- Governance change ([A] `cmd/api/OWNERS`, ownership): **FILL IN**",
        ):
            self.assertIn(expected, notes)

    def test_seal_governance_guard(self):
        repo = self.repo
        # Branch directly off substrate-1.0 to model a first checkpoint promoting .github/CODEOWNERS from dev.
        repo.git("checkout", "-q", "-b", "dev2", "substrate-1.0")
        row = "| #15 | Add CODEOWNERS | fork ops | 2026-06-09 | N/A | N/A | @a |  |"
        updated_ledger = repo.read(LEDGER).replace(f"{SEPARATOR}\n\n## Base", f"{SEPARATOR}\n{row}\n\n## Base")
        repo.commit("fork: add CODEOWNERS (#15)", {
            ".github/CODEOWNERS": "* @diamondburned\n",
            "MAINTAINERS.md": "# Maintainers\n",
            LEDGER: updated_ledger,
        })
        dev_tip = repo.git("rev-parse", "dev2")
        repo.git("checkout", "-q", "substrate-1.0")
        status, out = repo.helper("plan", "--version-branch", "substrate-1.0", "--dev", dev_tip)
        self.assertEqual(status, 0, out)
        status, out = repo.helper("regroup", "--branch", "preview")
        self.assertEqual(status, 0, out)
        report = "_fork/checkpoints/2026-06-09-substrate-1.0.md"
        self.assertEqual(repo.helper("report", "--date", "2026-06-09")[0], 0)

        # Competing OWNERS blocks seal without touching the ledger or committing.
        repo.write("OWNERS", "approvers:\n- upstream\n")
        repo.git("add", "OWNERS")
        repo.git("commit", "-q", "--amend", "--no-edit")
        status, out = repo.helper("seal")
        self.assertNotEqual(status, 0)
        self.assertIn("competing ownership file on HEAD: OWNERS", out)
        self.assertEqual(repo.git("status", "--porcelain"), f"?? {os.path.dirname(report)}/")
        self.assertFalse(repo.git("log", "-1", "--format=%s").startswith("chore(fork): checkpoint "))

        # Dropping .github/CODEOWNERS present on dev (not yet on version branch) also blocks seal.
        repo.git("rm", "-q", "OWNERS", ".github/CODEOWNERS")
        repo.git("commit", "-q", "--amend", "--no-edit")
        status, out = repo.helper("seal")
        self.assertNotEqual(status, 0)
        self.assertIn("missing fork governance file on HEAD: .github/CODEOWNERS", out)

        # Restoring .github/CODEOWNERS (plus ignored vendor/foo/OWNERS) succeeds.
        repo.write(".github/CODEOWNERS", "* @diamondburned\n")
        repo.write("vendor/foo/OWNERS", "ignored\n")
        repo.git("add", ".github/CODEOWNERS", "vendor/foo/OWNERS")
        repo.git("commit", "-q", "--amend", "--no-edit")
        status, out = repo.helper("seal")
        self.assertEqual(status, 0, out)

    def test_parse_pr_meta(self):
        repo = self.repo

        def run_meta(pr_obj, *extra):
            res = subprocess.run(
                [sys.executable, HELPER, "parse-pr-meta", *extra],
                cwd=repo.path,
                env=repo.env,
                input=json.dumps(pr_obj),
                capture_output=True,
                text=True,
            )
            return res.returncode, json.loads(res.stdout)

        # Valid PR: CRLF, stray fields outside the section + HTML comments + fenced code blocks ignored,
        # bare URL normalized, Reason alias accepted, optional Description & Maintainer defaulted.
        valid_body = (
            "Summary text.\r\n"
            + "- **Kind:** hard\r\n"
            + "- **Notes:** stray summary note\r\n"
            + "<!--\r\n"
            + "## Fork Ledger Metadata (Required)\r\n"
            + "- **Kind:** hard\r\n"
            + "-->\r\n"
            + "```markdown\r\n"
            + "## Fork Ledger Metadata (Required)\r\n"
            + "- **Kind:** override\r\n"
            + "```\r\n"
            + "## Fork Ledger Metadata (Required)\r\n"
            + "- **Kind:** `soft`\r\n"
            + "- **Upstream:** https://github.com/agent-substrate/substrate/pull/4024\r\n"
            + f"- **Depends on:** {repo.short(repo.stack['a'])}\r\n"
            + "- **Reason:** Needed for scale testing\r\n"
            + "## Other Section\r\n"
            + "- **Description:** should be ignored\r\n"
        )
        status, data = run_meta(
            {
                "number": 42,
                "title": "feat: add scale hook (#42)",
                "body": valid_body,
                "author": "alice",
                "merged_at": "2026-12-14T10:00:00Z",
            },
            "--ledger",
            LEDGER,
        )
        self.assertEqual(status, 0, data)
        self.assertTrue(data["ok"])
        self.assertEqual(data["kind"], "soft")
        self.assertEqual(data["row"]["PR"], "#42")
        self.assertEqual(data["row"]["Description"], "feat: add scale hook")
        self.assertEqual(data["row"]["Upstream"], upstream(4024))
        self.assertEqual(data["row"]["Depends on"], f"`{repo.short(repo.stack['a'])}`")
        self.assertEqual(data["row"]["Maintainer"], "@alice")
        self.assertEqual(data["row"]["Added Date"], "2026-12-14")
        self.assertEqual(data["row"]["Notes"], "Needed for scale testing")

        # Explicit Description + Maintainer (mixed @ / bare handles).
        status, data = run_meta(
            {
                "number": 43,
                "title": "a very long pull request title that would otherwise exceed sixty visible characters cleanly",
                "body": (
                    "## Fork Ledger Metadata (Required)\n"
                    + "- **Kind:** fork ops\n"
                    + "- **Upstream:** `N/A`\n"
                    + "- **Depends on:** `N/A`\n"
                    + "- **Notes:** Updates fork workflow\n"
                    + "- **Maintainer:** alice, @bob\n"
                    + "- **Description:** Short fork ops title\n"
                ),
                "author": "alice",
            },
            "--ledger",
            LEDGER,
        )
        self.assertEqual(status, 0, data)
        self.assertEqual(data["row"]["Description"], "Short fork ops title")
        self.assertEqual(data["row"]["Maintainer"], "@alice, @bob")

        # Invalid cases.
        hdr = "## Fork Ledger Metadata (Required)\n"
        cases = [
            (
                {"number": 50, "title": "x", "body": "- **Kind:** soft\n- **Upstream:** N/A\n- **Notes:** ok\n", "author": "a"},
                "Missing `## Fork Ledger Metadata (Required)`",
            ),
            (
                {"number": 50, "title": "x", "body": hdr + "- **Upstream:** N/A\n- **Notes:** ok\n", "author": "a"},
                "Missing `- **Kind:**`",
            ),
            (
                {"number": 50, "title": "x", "body": hdr + "- **Kind:** bogus\n- **Upstream:** N/A\n- **Notes:** ok\n", "author": "a"},
                "Invalid `- **Kind:**`",
            ),
            (
                {"number": 50, "title": "x", "body": hdr + "- **Kind:** soft\n- **Notes:** ok\n", "author": "a"},
                "Missing `- **Upstream:**`",
            ),
            (
                {"number": 50, "title": "x", "body": hdr + "- **Kind:** soft\n- **Upstream:** N/A\n", "author": "a"},
                "Missing `- **Notes:**`",
            ),
            (
                {"number": 50, "title": "x", "body": hdr + "- **Kind:** soft\n- **Upstream:** N/A\n- **Notes:** " + ("x" * 101) + "\n", "author": "a"},
                "max 100",
            ),
            (
                {"number": 50, "title": "x", "body": hdr + "- **Kind:** soft\n- **Upstream:** N/A\n- **Notes:** Tracks substrate#999\n", "author": "a"},
                "unlinked substrate#999",
            ),
            (
                {"number": 50, "title": "t" * 61, "body": hdr + "- **Kind:** soft\n- **Upstream:** N/A\n- **Notes:** ok\n", "author": "a"},
                "max 60",
            ),
            (
                {"number": 50, "title": "x", "body": hdr + "- **Kind:** follow-up\n- **Upstream:** N/A\n- **Depends on:** N/A\n- **Notes:** ok\n", "author": "a"},
                "exactly one target",
            ),
            (
                {"number": 50, "title": "x", "body": hdr + "- **Kind:** follow-up\n- **Upstream:** N/A\n- **Depends on:** #10, #11\n- **Notes:** ok\n", "author": "a"},
                "exactly one target",
            ),
            (
                {"number": 50, "title": "x", "body": hdr + "- **Kind:** follow-up\n- **Upstream:** N/A\n- **Depends on:** #50\n- **Notes:** ok\n", "author": "a"},
                "reference this PR itself",
            ),
            (
                {"number": 50, "title": "x", "body": hdr + "- **Kind:** soft\n- **Upstream:** N/A\n- **Depends on:** `deadbeef`\n- **Notes:** ok\n", "author": "a"},
                "does not match any row",
            ),
            (
                {
                    "number": 50,
                    "title": "x",
                    "body": hdr + f"- **Kind:** fork ops\n- **Upstream:** N/A\n- **Depends on:** `{repo.short(repo.stack['a'])}`\n- **Notes:** ok\n",
                    "author": "a",
                },
                "cannot depend on",
            ),
        ]
        for payload, needle in cases:
            status, data = run_meta(payload, "--ledger", LEDGER)
            self.assertEqual(status, 1, f"expected failure for {needle}: {data}")
            self.assertFalse(data["ok"])
            self.assertTrue(any(needle in err for err in data["errors"]), f"{needle!r} not in {data['errors']!r}")

    def _link_only_ledger(self, repo):
        text = repo.read(LEDGER, ref="substrate-1.0")
        old_queue = re.search(r"(?ms)^## Checkpoint Queue\n(.*?)^## Base", text).group(1)
        new_queue = (
            "\nMerged PRs awaiting the next checkpoint are tracked via GitHub PR labels:\n\n"
            + "- Pending PRs on `dev`: [merged PRs](https://github.com/example/fork/pulls)\n\n"
        )
        return text.replace(f"## Checkpoint Queue\n{old_queue}## Base", f"## Checkpoint Queue\n{new_queue}## Base", 1)

    def _install_fake_gh(self, responses_by_pr, pending_numbers, fail=False):
        bin_dir = os.path.join(self.tmp.name, "fake-bin")
        os.makedirs(bin_dir, exist_ok=True)
        data_file = os.path.join(bin_dir, "gh-data.json")
        with open(data_file, "w") as f:
            json.dump({"prs": responses_by_pr, "pending": pending_numbers, "fail": fail}, f)
        gh_path = os.path.join(bin_dir, "gh")
        script = (
            f"#!{sys.executable}\n"
            + "import json, sys\n"
            + f"data = json.load(open({data_file!r}))\n"
            + "if data['fail']:\n"
            + "    sys.stderr.write('simulated gh auth failure\\n')\n"
            + "    sys.exit(1)\n"
            + "args = sys.argv[1:]\n"
            + "if args[:2] == ['pr', 'view']:\n"
            + "    num = args[2]\n"
            + "    if num not in data['prs']:\n"
            + "        sys.stderr.write(f'no PR {num}\\n')\n"
            + "        sys.exit(1)\n"
            + "    print(json.dumps(data['prs'][num]))\n"
            + "elif args[:2] == ['pr', 'list']:\n"
            + "    print(json.dumps([{'number': n} for n in data['pending']]))\n"
            + "else:\n"
            + "    sys.stderr.write(f'unexpected gh args: {args}\\n')\n"
            + "    sys.exit(1)\n"
        )
        with open(gh_path, "w") as f:
            f.write(script)
        os.chmod(gh_path, 0o755)
        return bin_dir

    def test_pr_based_queue_populate_offline_plan_and_e2e_seal(self):
        repo = self.repo
        # Switch substrate-1.0 checkpoint commit to the link-only Checkpoint Queue format.
        repo.git("checkout", "-q", "substrate-1.0")
        repo.write(LEDGER, self._link_only_ledger(repo))
        repo.git("add", LEDGER)
        repo.git("commit", "-q", "--amend", "--no-edit")
        status, out = repo.helper("verify-ledger", "--tidy", "--base", "v1.0")
        self.assertEqual(status, 0, out)

        # Land PRs on dev-pr without touching _fork/divergence.md.
        repo.git("checkout", "-q", "-b", "dev-pr", "substrate-1.0")
        d = repo.commit("feature D: pr queue test (#20)", {"d.txt": "d1\n"})
        fix = repo.commit("fix feature D typo (#21)", {"d.txt": "d2\n"})
        ops_bad = repo.commit("fork ops: helper script (#23)", {"ops.txt": "ops\n"})
        bump = repo.commit("Bump lib from 1.0 to 1.1 (#22)", {"dep.txt": "lib 1.1\n"}, author="dependabot[bot]")
        dev_pr = repo.git("rev-parse", "dev-pr")

        gh_prs = {
            "20": {
                "number": 20,
                "title": "feature D: pr queue test",
                "body": (
                    "## Fork Ledger Metadata (Required)\n"
                    + "- **Kind:** soft\n"
                    + f"- **Upstream:** {upstream(300)}\n"
                    + f"- **Depends on:** `{repo.short(repo.stack['a'])}`\n"
                    + "- **Notes:** Built on A\n"
                ),
                "author": {"login": "dee"},
                "mergedAt": "2026-12-12T12:00:00Z",
                "createdAt": "2026-12-11T12:00:00Z",
                "labels": [{"name": "kind/soft"}, {"name": "checkpoint/pending"}],
                "baseRefName": "dev",
                "state": "MERGED",
            },
            "21": {
                "number": 21,
                "title": "fix feature D typo",
                "body": (
                    "## Fork Ledger Metadata (Required)\n"
                    + "- **Kind:** follow-up\n"
                    + f"- **Upstream:** {upstream(301)}\n"
                    + "- **Depends on:** #20\n"
                    + "- **Notes:** Fix edge case\n"
                ),
                "author": {"login": "dee"},
                "mergedAt": "2026-12-13T12:00:00Z",
                "createdAt": "2026-12-13T11:00:00Z",
                "labels": [{"name": "kind/follow-up"}],  # missing checkpoint/pending -> SUSPICIOUS
                "baseRefName": "dev",
                "state": "MERGED",
            },
            "23": {
                "number": 23,
                "title": "fork ops: helper script",
                "body": (
                    "## Fork Ledger Metadata (Required)\n"
                    + "- **Kind:** fork ops\n"
                    + "- **Upstream:** N/A\n"
                    + "- **Depends on:** #20\n"
                    + "- **Notes:** Helper for ops\n"
                ),
                "author": {"login": "ops"},
                "mergedAt": "2026-12-13T15:00:00Z",
                "createdAt": "2026-12-13T14:00:00Z",
                "labels": [{"name": "kind/fork-ops"}, {"name": "checkpoint/pending"}],
                "baseRefName": "dev",
                "state": "MERGED",
            },
            "22": {
                "number": 22,
                "title": "Bump lib from 1.0 to 1.1",
                "body": "Bumps lib.",
                "author": {"login": "dependabot[bot]"},
                "mergedAt": "2026-12-14T00:00:00Z",
                "createdAt": "2026-12-14T00:00:00Z",
                "labels": [{"name": "checkpoint/pending"}],
                "baseRefName": "dev",
                "state": "MERGED",
            },
        }
        bin_dir = self._install_fake_gh(gh_prs, pending_numbers=[20, 22, 23, 99])
        orig_path = repo.env["PATH"]
        repo.env["PATH"] = bin_dir + os.pathsep + orig_path

        prs_out = os.path.join(self.tmp.name, "snapshot-prs.json")
        status, out = repo.helper("populate-prs", "--version-branch", "substrate-1.0", "--dev", dev_pr, "--out", prs_out)
        self.assertEqual(status, 0, out)
        self.assertIn("Fetched 4 PR(s) from example/fork", out)
        with open(prs_out) as f:
            snap = json.load(f)
        self.assertEqual(sorted(snap["prs"].keys()), ["20", "21", "22", "23"])
        self.assertEqual(snap["pending_labeled"], [20, 22, 23, 99])

        # Now prove `plan --prs` runs strictly offline by making fake gh fail.
        self._install_fake_gh(gh_prs, pending_numbers=[], fail=True)
        status, out = repo.helper("plan", "--version-branch", "substrate-1.0", "--dev", dev_pr, "--prs", prs_out)
        self.assertEqual(status, 0, out)
        plan_path = repo.state_file("plan.json")
        with open(plan_path) as f:
            plan = json.load(f)
        by_pr = {e["pr"]: e for e in plan["new"]}
        self.assertEqual(by_pr["#20"]["action"], "pick")
        self.assertEqual((by_pr["#21"]["action"], by_pr["#21"]["into"]), ("squash", d))
        self.assertEqual(by_pr["#23"]["action"], "pick")
        self.assertEqual(by_pr["#22"]["action"], "unplaced")
        self.assertTrue(any("PR #21" in s and "checkpoint/pending" in s for s in plan["suspicious"]), plan["suspicious"])
        self.assertTrue(any("PR #99" in s and "checkpoint/pending" in s for s in plan["suspicious"]), plan["suspicious"])
        self.assertTrue(any("fork ops PR #23 depends on #20" in s for s in plan["suspicious"]), plan["suspicious"])

        # Place Dependabot bump and resolve the flagged cross-layer fork ops dependency before regroup/seal.
        plan["rows"]["x0"] = {
            "PR": "#22", "Description": "Bump lib", "Kind": "override", "Added Date": TODAY,
            "Upstream": "N/A", "Depends on": "N/A", "Maintainer": "@ops",
            "Notes": "Temporary bump", "footnotes": {},
        }
        next(e for e in plan["new"] if e["commit"] == bump).update(action="pick", row="x0")
        plan["rows"][by_pr["#23"]["row"]]["Depends on"] = "N/A"
        with open(plan_path, "w") as f:
            json.dump(plan, f)

        status, out = repo.helper("regroup", "--branch", "preview-pr")
        self.assertEqual(status, 0, out)
        self.assertEqual(repo.git("diff", "--name-only", dev_pr, "HEAD"), LEDGER)
        self.assertEqual(repo.read("d.txt"), "d2\n")

        report_name = "_fork/checkpoints/2026-07-07-substrate-1.0.md"
        status, out = repo.helper("report", "--date", "2026-07-07")
        self.assertEqual(status, 0, out)
        report = repo.read(report_name)
        self.assertIn("- Included PRs: #20, #21, #23, #22", report)
        self.assertLess(report.index("- Preview:"), report.index("- Included PRs:"))

        # Missing `- Included PRs:` fails seal; restoring it succeeds.
        repo.write(report_name, report.replace("- Included PRs: #20, #21, #23, #22\n", ""))
        status, out = repo.helper("seal")
        self.assertNotEqual(status, 0)
        self.assertIn('Missing "Included PRs" item in header list.', out)
        repo.write(report_name, report)

        status, out = repo.helper("seal")
        self.assertEqual(status, 0, out)
        status, out = repo.helper("verify-ledger", "--tidy", "--base", "v1.0")
        self.assertEqual(status, 0, out)

        # Link-only Checkpoint Queue stayed link-only (no Markdown table added).
        ledger_text = repo.read(LEDGER)
        queue_body = re.search(r"(?ms)^## Checkpoint Queue\n(.*?)^## Base", ledger_text).group(1)
        self.assertIn("https://github.com/example/fork/pulls", queue_body)
        self.assertNotIn("| PR |", queue_body)
        rows, _ = repo.divergences()
        by_desc = {row[1]: row for row in rows}
        self.assertEqual(by_desc["feature D: pr queue test"][4], f"{upstream(300)}, {upstream(301)}")
        self.assertTrue(by_desc["feature D: pr queue test"][7].startswith("PRs: #20, #21. Built on A"))

        # Check invalid `- Included PRs:` values fail check_report.
        repo.write(report_name, report.replace("- Included PRs: #20, #21, #23, #22", "- Included PRs: not-a-pr"))
        status, out = repo.helper("verify-ledger", "--tidy", "--base", "v1.0")
        self.assertNotEqual(status, 0)
        self.assertIn("invalid Included PRs", out)
        repo.write(report_name, report.replace("- Included PRs: #20, #21, #23, #22", "- Included PRs: None"))
        status, out = repo.helper("verify-ledger", "--tidy", "--base", "v1.0")
        self.assertEqual(status, 0, out)
        repo.env["PATH"] = orig_path

    def test_plan_implicitly_runs_populate_prs_and_skips_gh_on_noop(self):
        repo = self.repo
        repo.git("checkout", "-q", "substrate-1.0")
        repo.write(LEDGER, self._link_only_ledger(repo))
        repo.git("add", LEDGER)
        repo.git("commit", "-q", "--amend", "--no-edit")

        # Zero new commits: plan must NOT call gh even when gh fails.
        orig_path = repo.env["PATH"]
        bin_dir = self._install_fake_gh({}, pending_numbers=[], fail=True)
        repo.env["PATH"] = bin_dir + os.pathsep + orig_path
        status, out = repo.helper("plan", "--version-branch", "substrate-1.0", "--dev", "substrate-1.0")
        self.assertEqual(status, 0, out)
        self.assertEqual(repo.helper("regroup", "--branch", "preview-noop")[0], 0)
        self.assertEqual(repo.helper("report", "--date", "2026-07-08")[0], 0)
        self.assertIn("- Included PRs: None", repo.read("_fork/checkpoints/2026-07-08-substrate-1.0.md"))

        # New commit on dev with failing gh -> clear error mentioning --prs.
        repo.git("checkout", "-q", "-b", "dev-implicit", "substrate-1.0")
        repo.commit("feature G: implicit fetch (#31)", {"g.txt": "g\n"})
        dev_imp = repo.git("rev-parse", "dev-implicit")
        status, out = repo.helper("plan", "--version-branch", "substrate-1.0", "--dev", dev_imp)
        self.assertNotEqual(status, 0)
        self.assertIn("--prs", out)

        # With working fake gh, plan implicitly calls populate_prs and writes prs.json.
        self._install_fake_gh(
            {
                "31": {
                    "number": 31,
                    "title": "feature G: implicit fetch",
                    "body": "## Fork Ledger Metadata (Required)\n- **Kind:** soft\n- **Upstream:** N/A\n- **Notes:** Implicit fetch test\n",
                    "author": {"login": "grace"},
                    "mergedAt": "2026-12-14T00:00:00Z",
                    "createdAt": "2026-12-14T00:00:00Z",
                    "labels": [{"name": "checkpoint/pending"}],
                    "baseRefName": "dev",
                    "state": "MERGED",
                }
            },
            pending_numbers=[31],
            fail=False,
        )
        status, out = repo.helper("plan", "--version-branch", "substrate-1.0", "--dev", dev_imp)
        self.assertEqual(status, 0, out)
        self.assertIn("Fetched 1 PR(s) from example/fork", out)
        self.assertTrue(os.path.exists(repo.state_file("prs.json")))
        with open(repo.state_file("plan.json")) as f:
            plan = json.load(f)
        self.assertEqual(plan["new"][0]["action"], "pick")
        self.assertEqual(plan["suspicious"], [])
        repo.env["PATH"] = orig_path

    def test_metadata_exempt_bots_parity(self):
        repo_root = os.path.dirname(os.path.dirname(os.path.dirname(HELPER)))
        with open(HELPER, encoding="utf-8") as f:
            py_match = re.search(r"METADATA_EXEMPT_BOTS\s*=\s*frozenset\(\{([^}]*)\}\)", f.read())
        self.assertIsNotNone(py_match, "METADATA_EXEMPT_BOTS not found in checkpoint.py")
        py_bots = set(re.findall(r'"([^"]+)"', py_match.group(1)))
        self.assertTrue(py_bots, "METADATA_EXEMPT_BOTS in checkpoint.py should not be empty")
        for wf in (".github/workflows/fork-policy-check.yml", ".github/workflows/fork-pr-labels.yml"):
            with open(os.path.join(repo_root, wf), encoding="utf-8") as f:
                wf_text = f.read()
            wf_match = re.search(
                r"(?m)^([ \t]*)METADATA_EXEMPT_BOTS:[ \t]*(?:'(\[[^\n]*\])'|[|>][-+]?\s*\n((?:\1[ \t]+[^\n]*\n?)+))",
                wf_text,
            )
            self.assertIsNotNone(wf_match, f"METADATA_EXEMPT_BOTS env not found in {wf}")
            raw_json = wf_match.group(2) if wf_match.group(2) is not None else wf_match.group(3)
            self.assertEqual(set(json.loads(raw_json)), py_bots, f"METADATA_EXEMPT_BOTS mismatch in {wf}")

    def test_consecutive_checkpoints_preserve_prior_reports(self):
        repo = self.repo
        repo.git("checkout", "-q", "substrate-1.0")
        repo.write(LEDGER, self._link_only_ledger(repo))
        repo.git("add", LEDGER)
        repo.git("commit", "-q", "--amend", "--no-edit")

        # Checkpoint 1: seal a checkpoint commit containing the ledger and its first report.
        status, out = repo.helper("plan", "--version-branch", "substrate-1.0", "--dev", "substrate-1.0")
        self.assertEqual(status, 0, out)
        self.assertEqual(repo.helper("regroup", "--branch", "preview-cp1")[0], 0)
        status, out = repo.helper("report", "--date", "2026-07-01")
        self.assertEqual(status, 0, out)
        first_report = "_fork/checkpoints/2026-07-01-substrate-1.0.md"
        first_report_text = repo.read(first_report)
        status, out = repo.helper("seal")
        self.assertEqual(status, 0, out)
        cp1_tip = repo.git("rev-parse", "HEAD")

        # Promote substrate-1.0 to Checkpoint 1 and land a new PR on dev above it.
        repo.git("branch", "-f", "substrate-1.0", cp1_tip)
        repo.git("checkout", "-q", "-b", "dev-cp2", cp1_tip)
        repo.commit("feature H: after checkpoint 1 (#41)", {"h.txt": "h\n"})
        dev_cp2 = repo.git("rev-parse", "dev-cp2")

        prs_path = os.path.join(repo.path, ".git", "cp2-prs.json")
        with open(prs_path, "w") as f:
            json.dump({
                "repo": "example/fork",
                "prs": {
                    "41": {
                        "number": 41,
                        "title": "feature H: after checkpoint 1",
                        "body": "## Fork Ledger Metadata (Required)\n- **Kind:** soft\n- **Upstream:** N/A\n- **Notes:** Added after CP1\n",
                        "author": "helen",
                        "merged_at": "2026-07-05T00:00:00Z",
                        "created_at": "2026-07-05T00:00:00Z",
                        "labels": ["checkpoint/pending"],
                        "base_ref": "dev",
                        "state": "MERGED",
                    }
                },
                "pending_labeled": [41],
            }, f)

        # Checkpoint 2: plan must not flag SUSPICIOUS on CP1's report, regroup must pass
        # tree_check, and seal must carry forward CP1's report alongside CP2's report.
        status, out = repo.helper(
            "plan", "--version-branch", "substrate-1.0", "--dev", dev_cp2, "--prs", prs_path
        )
        self.assertEqual(status, 0, out)
        self.assertNotIn("SUSPICIOUS", out)
        with open(repo.state_file("plan.json")) as f:
            plan = json.load(f)
        self.assertEqual(plan["suspicious"], [])

        status, out = repo.helper("regroup", "--branch", "preview-cp2")
        self.assertEqual(status, 0, out)
        self.assertIn("every file except the ledger is the same as on dev", out)

        status, out = repo.helper("report", "--date", "2026-07-08")
        self.assertEqual(status, 0, out)
        second_report = "_fork/checkpoints/2026-07-08-substrate-1.0.md"
        status, out = repo.helper("seal")
        self.assertEqual(status, 0, out)

        self.assertEqual(repo.read(first_report), first_report_text)
        self.assertTrue(os.path.exists(os.path.join(repo.path, second_report)))
        cp2_touched = set(repo.git("diff", "--name-only", "HEAD~1", "HEAD").splitlines())
        self.assertEqual(cp2_touched, {LEDGER, first_report, second_report})
        status, out = repo.helper("verify-ledger", "--tidy", "--base", "v1.0")
        self.assertEqual(status, 0, out)

        # Checkpoint 3 against CP2 confirms multi-report carryover and that non-report files
        # in a checkpoint commit still trigger SUSPICIOUS.
        cp2_tip = repo.git("rev-parse", "HEAD")
        repo.git("branch", "-f", "substrate-1.0", cp2_tip)
        repo.git("checkout", "-q", "substrate-1.0")
        repo.write("_fork/checkpoints/README.md", "stray edit in checkpoint commit\n")
        repo.git("add", "_fork/checkpoints/README.md")
        repo.git("commit", "-q", "--amend", "--no-edit")
        status, out = repo.helper(
            "plan", "--version-branch", "substrate-1.0", "--dev", "substrate-1.0"
        )
        self.assertEqual(status, 0, out)
        self.assertIn("SUSPICIOUS", out)
        self.assertIn("_fork/checkpoints/README.md", out)

    def test_api_changes_carry_forward_and_footnotes(self):
        repo = self.repo
        # Add an API-touching PR on dev (preview gate + trivial router file).
        repo.git("checkout", "-q", "dev")
        ledger_txt = repo.read(LEDGER)
        q_hdr = f"| PR | {COLUMNS} |\n{SEPARATOR}\n"
        row_20 = f"| #20 | Preview alpha | soft | {TODAY} | N/A | N/A | @ann | Adds alpha gate |\n"
        repo.dev = repo.commit("feat: add alpha gate (#20)", {
            "internal/preview/preview.go": 'package preview\ntype Gate string\nconst (\n\tGateAlpha Gate = "Alpha"\n)\n',
            "cmd/atenet/internal/router/xds.go": "package router\n// internal tweak\n",
            LEDGER: ledger_txt.replace(q_hdr, q_hdr + row_20, 1),
        })

        # Checkpoint 1: generates ## API Changes, confirms gate:Alpha with [2], adds manual rows + footnotes.
        path, plan, _ = repo.plan()
        repo.place_bump(path, plan)
        self.assertEqual(repo.regroup()[0], 0)
        self.assertEqual(repo.helper("report", "--date", "2026-06-08")[0], 0)
        rep1_path = "_fork/checkpoints/2026-06-08-substrate-1.0.md"
        rep1 = repo.read(rep1_path)
        self.assertIn("`gate:Alpha`", rep1)
        self.assertIn("`contract:cmd/atenet/internal/router`", rep1)
        self.assertIn("- API upstream check: checked against `upstream-main`", rep1)
        self.assertIn("<!-- api-audit-digests:", rep1)

        # --no-upstream-main records 'not checked' explicitly, and missing upstream ref fails closed.
        self.assertEqual(repo.helper("report", "--date", "2026-06-08", "--overwrite", "--no-upstream-main")[0], 0)
        self.assertIn("- API upstream check: not checked (`--no-upstream-main`)", repo.read(rep1_path))
        up_sha = repo.git("rev-parse", "upstream-main")
        repo.git("branch", "-D", "upstream-main")
        fail_status, fail_out = repo.helper("report", "--date", "2026-06-08", "--overwrite")
        self.assertNotEqual(fail_status, 0)
        self.assertIn("could not detect an upstream main ref", fail_out)
        repo.git("branch", "upstream-main", up_sha)
        self.assertEqual(repo.helper("report", "--date", "2026-06-08", "--overwrite")[0], 0)
        rep1 = repo.read(rep1_path)

        rep1 = rep1.replace("- Status: draft", "- Status: finalized", 1)
        rep1 = re.sub(
            r"(\| addition \| Added preview gate `Alpha` \| `gate:Alpha` \| [^|]+ \| )\*\*FILL IN\*\* \|",
            r"\1Accepted for 1.0 [2]. |",
            rep1,
        )
        rep1 = rep1.replace(
            "\n## Active stack",
            "| breaking | Legacy breaking manual item | `manual:old-break` | @ann | Accepted once. |\n"
            + "| addition | Manual behavioral divergence | `manual:body-replay` | @ann | Accepted manually [1]. |\n"
            + "| trivial | Benign manual note | `manual:benign` | @ann | Trivial. |\n\n## Active stack",
            1,
        )
        rep1 = rep1.replace(
            "## Additional Notes\n\n",
            "## Additional Notes\n\n- [1]: Manual note carried across checkpoints.\n- [2]: Alpha note carried across checkpoints.\n",
            1,
        )
        rep1 = rep1.replace("**FILL IN**", "Checked.")
        repo.write(rep1_path, rep1)
        status, out = repo.helper("seal")
        self.assertEqual(status, 0, out)
        cp1_tip = repo.git("rev-parse", "HEAD")
        repo.git("branch", "-f", "substrate-1.0", cp1_tip)
        repo.git("branch", "-f", "dev", cp1_tip)

        # Add a second PR on dev introducing GateBeta while keeping GateAlpha.
        repo.git("checkout", "-q", "dev")
        ledger_cp1 = repo.read(LEDGER)
        row_21 = f"| #21 | Preview beta | soft | {TODAY} | N/A | N/A | @ann | Adds beta gate |\n"
        repo.dev = repo.commit("feat: add beta gate (#21)", {
            "internal/preview/preview.go": 'package preview\ntype Gate string\nconst (\n\tGateAlpha Gate = "Alpha"\n\tGateBeta Gate = "Beta"\n)\n',
            LEDGER: ledger_cp1.replace(q_hdr, q_hdr + row_21, 1),
        })

        # Checkpoint 2: carries forward gate:Alpha + manual:body-replay verdicts and renumbers footnotes [1], [2].
        repo.plan()
        status, out = repo.helper("regroup", "--branch", "preview2")
        self.assertEqual(status, 0, out)
        status, out = repo.helper("report", "--date", "2026-06-09")
        self.assertEqual(status, 0, out)
        rep2_path = "_fork/checkpoints/2026-06-09-substrate-1.0.md"
        rep2 = repo.read(rep2_path)
        api_sec = rep2.split("## API Changes")[1].split("## Active stack")[0]
        api_rows = [l for l in api_sec.splitlines() if l.startswith("| ")][2:]
        self.assertEqual(
            [r.split("|")[1].strip() for r in api_rows],
            ["breaking", "addition", "addition", "addition", "trivial", "trivial"],
        )
        by_target = {r.split("|")[3].strip().strip("`"): [c.strip() for c in r.split("|")[1:-1]] for r in api_rows}
        self.assertEqual(by_target["manual:old-break"][4], "**FILL IN**")
        self.assertEqual(by_target["gate:Alpha"][4], "Accepted for 1.0 [1].")
        self.assertEqual(by_target["gate:Beta"][4], "**FILL IN**")
        self.assertEqual(by_target["manual:body-replay"][4], "Accepted manually [2].")
        self.assertEqual(by_target["contract:cmd/atenet/internal/router"][4], "Trivial.")
        self.assertEqual(by_target["manual:benign"][4], "Trivial.")
        notes_sec = rep2.split("## Additional Notes")[1]
        self.assertIn("- [1]: Alpha note carried across checkpoints.", notes_sec)
        self.assertIn("- [2]: Manual note carried across checkpoints.", notes_sec)

        # Filling remaining placeholders and sealing passes verify-ledger --tidy with zero footnote errors.
        rep2 = rep2.replace("- Status: draft", "- Status: finalized", 1).replace("**FILL IN**", "Checked.")
        repo.write(rep2_path, rep2)
        status, out = repo.helper("seal")
        self.assertEqual(status, 0, out)
        status, out = repo.helper("verify-ledger", "--tidy", "--base", "v1.0")
        self.assertEqual(status, 0, out)


if __name__ == "__main__":
    unittest.main()
