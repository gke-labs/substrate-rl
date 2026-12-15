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

"""Checkpoint helper for the gke-labs/substrate-rl fork.

Plain Python 3, standard library only. Every git operation the fork's
checkpoints need lives here, so that neither a person nor an agent has to
run blocks of git commands by hand.

Each command is one function whose docstring is also its --help text. The
docstring says how the command runs, step by step, and which quirks to
keep in mind when changing the code.

A checkpoint runs these, in order: populate-prs (or implicitly via plan),
plan, regroup, rebase (only when the base moves), check, report, seal.
Only populate-prs (and plan when --prs is omitted and the ledger has no
legacy Checkpoint Queue table) reads GitHub via gh; plan --prs through
seal stay completely offline and never push, fetch, or sign anything off.

verify-ledger, verify-rebase, parse-pr-meta, and stamp check or repair one
thing each. sign-off is human-only: it requires an interactive terminal,
flips the latest report to finalized, validates the ledger, prompts, and
amends the checkpoint commit with Signed-off-by.

The commands that run a checkpoint keep their notes in a state file under
the git directory (fork-checkpoint/state.json), so that a run can stop on
a conflict and go on later, and so that report can say what happened.

Keep this file and .agents/skills/fork-checkpoint/SKILL.md in sync: editing
subcommands, flags, output contracts, or handoff steps in one always means
checking and updating the other.
"""

import argparse
import datetime
import json
import os
import re
import subprocess
import sys
import tempfile


def git(*args, check=True, stdin=None, cwd=None):
    """Runs git and returns its stdout as text, without the last newline."""
    res = subprocess.run(
        ["git", *args], input=stdin, capture_output=True, text=True, cwd=cwd
    )
    if check and res.returncode != 0:
        sys.exit(f"git {' '.join(args)} failed:\n{res.stderr.strip()}")
    return res.stdout.rstrip("\n")


def changed(base, tip, pathspecs=()):
    """Maps each path that differs between two commits to its status letter.

    Renames are turned off on purpose. A rename would hide one of the two
    paths, and every path has to be claimed by exactly one bucket.
    """
    out = git("diff", "--name-status", "--no-renames", "-z", base, tip, "--", *pathspecs)
    parts = out.split("\0") if out else []
    return {parts[i + 1]: parts[i] for i in range(0, len(parts) - 1, 2)}


def blob(commit, path):
    """Returns the blob id of a path at a commit, or None when it is absent."""
    res = subprocess.run(
        ["git", "rev-parse", "-q", "--verify", f"{commit}:{path}"],
        capture_output=True,
        text=True,
    )
    return res.stdout.strip() if res.returncode == 0 else None


def cmd_verify_rebase(args):
    """Checks a stack that was moved from one upstream base to another.

    After a stack is rebased from OLD_BASE to NEW_BASE there is no tree
    to compare against, because upstream itself differs between the two
    bases. This command checks the next best thing, file by file.

    How it runs:

    1. Lists the fork's files before the move (OLD_BASE..OLD_TIP) and
       after it (NEW_BASE..NEW_TIP).
    2. Fails if the stack now touches a file it did not touch before, or
       no longer touches one it did, unless the file is passed with
       --dropped or --added.
    3. For every file upstream did not change between the two bases, the
       content after the move must be byte-for-byte what it was before.
    4. Every other file is listed for review: upstream changed it between
       the bases, so the fork's edit had to be re-applied by hand or by
       a merge, and only a person can say whether that came out right.

    Quirks:

    - "Upstream did not change it" is decided by comparing blob ids at the
      two bases, so a file that changed and changed back counts as
      unchanged, which is what we want.
    - A clean automatic merge still lands in the review list. Clean does
      not mean correct.
    - Exit status is 0 when only review items remain, and 1 on a failure.
    """
    summary, review, failures = compare_rebase(
        args.old_base, args.old_tip, args.new_base, args.new_tip, args.dropped or [], args.added or [])
    for line in summary:
        print(line)
    for path in review:
        print(f"REVIEW (upstream differs between the bases): {path}")
    for line in failures:
        print(f"FAIL {line}")
    sys.exit(1 if failures else 0)


def compare_rebase(old_base, old_tip, new_base, new_tip, dropped, added):
    """Does the work of verify-rebase. Returns (summary lines, review paths, failures)."""
    ob, ot, nb, nt = (git("rev-parse", "--verify", f"{r}^{{commit}}")
                      for r in (old_base, old_tip, new_base, new_tip))
    before = set(changed(ob, ot))
    after = set(changed(nb, nt))
    dropped, added = set(dropped), set(added)
    failures, review = [], []
    for path in sorted(before - after - dropped):
        failures.append(f"no longer touched: {path}")
    for path in sorted(after - before - added):
        failures.append(f"newly touched: {path}")
    for path in sorted(before & after):
        if blob(ob, path) == blob(nb, path):
            if blob(ot, path) != blob(nt, path):
                failures.append(f"content changed although upstream did not: {path}")
        else:
            review.append(path)
    summary = [f"files before: {len(before)}, after: {len(after)}, "
               f"identical where upstream is identical: {len(before & after) - len(review)}"]
    summary += [f"dropped on purpose: {path}" for path in sorted(dropped & before)]
    summary += [f"added on purpose: {path}" for path in sorted(added & after)]
    return summary, review, failures


KINDS = {"fork ops": 0, "soft": 1, "hard": 1, "override": 2}
STACK_TABLE = "Divergences"
PENDING_TABLE = "Checkpoint Queue"
STACK_COLUMNS = ["Commit(s)", "Description", "Kind", "Added Date", "Upstream", "Depends on", "Maintainer", "Notes"]
# A soft change is meant to leave the fork within about a month.
SOFT_DAYS = 31
PENDING_COLUMNS = ["PR"] + STACK_COLUMNS[1:]
SHORT_LEN = 8
FULL_SHA = re.compile(r"[0-9a-f]{40}")
HASH_CELL = re.compile(rf"`([0-9a-f]{{{SHORT_LEN}}})`|\[`([0-9a-f]{{{SHORT_LEN}}})`\]\([^)\s]+\)")
UPSTREAM_LINK = re.compile(r"\[([\w.-]+)#(\d+)\]\(https://github\.com/[\w.-]+/([\w.-]+)/pull/(\d+)\)")
# A note mark in a cell, such as [1]. Not a link: those have text that is
# not a number, or an address right after.
FOOTNOTE = re.compile(r"\[(\d+)\](?![(:])")
# Longest text a cell may show. Links count by their text, footnote marks
# not at all. Only Notes may run to a sentence; more goes in a footnote.
MAX_SHOWN = {"Description": 60, "Notes": 100}
CHECKPOINT_SUBJECT = "chore(fork): checkpoint "


def ledger_tables(text):
    """Returns {section heading: (header cells, [(cells, line number)])}.

    A section starts at a `## ` heading. Its table is the first run of
    lines that start with `|`: one header line, one separator line, then
    the rows. Cells are split on `|`, so a cell cannot hold that character.
    """
    tables, section, state = {}, None, None
    for number, line in enumerate(text.splitlines(), 1):
        if line.startswith("## "):
            section, state = line[3:].strip(), "before"
            continue
        if section is None or state == "done":
            continue
        if not line.startswith("|"):
            if state != "before":
                state = "done"
            continue
        cells = [c.strip() for c in line.strip().strip("|").split("|")]
        if state == "before":
            tables[section] = (cells, [])
            state = "header"
        elif state == "header":
            state = "rows"  # the separator line
        else:
            tables[section][1].append((cells, number))
    return tables


def cell_list(cell):
    """Splits a cell on commas. N/A is the empty list."""
    return [] if cell == "N/A" else [part.strip() for part in cell.split(",")]


def cell_hashes(cell):
    """Returns the hashes in a cell, or None when it holds anything else.

    A hash is written in backticks, with or without a link around it.
    """
    hashes = []
    for part in cell_list(cell):
        match = HASH_CELL.fullmatch(part)
        if not match:
            return None
        hashes.append(match.group(1) or match.group(2))
    return hashes


BARE_UPSTREAM = re.compile(r"\bsubstrate#(\d+)\b")
UPSTREAM_PR_URL = "https://github.com/agent-substrate/substrate/pull/"


def unlinked_upstream(text, label=""):
    """Returns failures for any substrate#N mention outside a PR link or code span."""
    found = []
    prefix = f"{label}:" if label else "line "
    for number, line in enumerate(text.splitlines(), 1):
        if re.match(r"^\s*\[substrate#\d+\]:", line):
            continue
        cleaned = re.sub(r"`[^`]*`", "", UPSTREAM_LINK.sub("", line))
        for pr in BARE_UPSTREAM.findall(cleaned):
            found.append(f"{prefix}{number}: unlinked substrate#{pr}; use [substrate#{pr}]({UPSTREAM_PR_URL}{pr})")
    return found


def pr_link(number):
    """Formats an upstream PR number as [substrate#N](pull request URL)."""
    return f"[substrate#{number}]({UPSTREAM_PR_URL}{number})"


def upstream_ok(cell):
    """Tells whether an Upstream cell is N/A or a list of upstream PR links.

    A link reads [substrate#4024](https://github.com/<org>/substrate/pull/4024).
    The repo and the number in the text have to match the address.
    """
    if not cell:
        return False
    for part in cell_list(cell):
        match = UPSTREAM_LINK.fullmatch(part)
        if not match or match.group(1) != match.group(3) or match.group(2) != match.group(4):
            return False
    return True


def shown(cell):
    """Returns a cell roughly as it renders: link text only, no footnote marks."""
    cell = FOOTNOTE.sub("", cell)
    cell = re.sub(r"\[([^\]]*)\]\([^)\s]*\)", r"\1", cell)
    return cell.replace("`", "").strip()


def stack_commits(base, tip="HEAD"):
    """Returns (stack, checkpoint) for the commits in base..tip.

    The checkpoint is the newest commit whose title starts with
    "chore(fork): checkpoint ". The stack is every commit below it, oldest
    first, as full hashes. Commits above the checkpoint commit are the
    ones merged since, and are not part of the stack yet.
    """
    lines = git("log", "--reverse", "--format=%H %s", f"{base}..{tip}").splitlines()
    commits = [line.split(" ", 1) for line in lines]
    marks = [i for i, (_, subject) in enumerate(commits) if subject.startswith(CHECKPOINT_SUBJECT)]
    if not marks:
        sys.exit(f"no checkpoint commit in {base}..{tip}")
    return [commit for commit, _ in commits[: marks[-1]]], commits[marks[-1]][0]


def cmd_verify_ledger(args):
    """Checks the tables of the divergence ledger.

    The ledger has two tables with the same columns but the first:

      ## Divergences                the stack as of the last checkpoint
      ## Checkpoint Queue           one row per PR merged to dev after it

    A row in the first table is named by its commit hash, a row in the
    second by its PR number. A commit cannot hold its own hash, and a
    rebase changes every hash, so only the checkpoint commit writes the
    first table. PRs add rows to the second one.

    How it runs:

    1. Reads both tables and fails unless each has exactly its columns.
    2. Commit(s) holds one or more hashes in backticks, each listed once.
       PR holds N/A or PR numbers such as #12.
    3. Kind is fork ops, soft, hard, or override. The second
       table also allows follow-up, for a PR that changes something
       already listed.
    4. Upstream is N/A or links to upstream pull requests, separated by
       commas, and nothing else. Reasons go in Notes.
    5. Depends on is N/A or names of earlier rows: hashes in the first
       table, hashes or PR numbers in the second. A fork ops row never
       depends on a row of another kind. A follow-up row names exactly
       one row, the one the checkpoint folds it into.
    6. The first table runs fork ops, then soft and hard, then
       override. That is the order of the layers on a version branch.
    7. Cells stay short, so the tables can be read at narrow widths.
       Description shows at most 60 characters and Notes at most 100. Longer
       text goes in a numbered note: [1] in the cell, and a list item
       "- [1]: text" right under the same table. These are table notes,
       not Markdown footnotes, which GitHub moves to the end of the page.
       Every note used in a table needs its line under that table, and
       every line has to be used.
    8. Added Date is a day, written as 2026-12-11. A soft row older than
       31 days is printed as a FLAG line. That does not fail the check:
       a person decides what happens to it at the checkpoint.
    9. With --tidy, the second table must be empty. That holds on a
       version branch right after a checkpoint, and not on dev.
    10. With --base, the hashes of the first table must be exactly the
       commits between that base and the checkpoint commit, in order.
       This is what catches hashes that went stale after a rebase or
       after commits were signed again; the stamp command fixes them.
    11. The Checkpoints section is the log of checkpoints, newest first.
       Each row has a date, the base or the two bases, what was absorbed
       and what was dropped (upstream PR links, fork PR numbers, "and N
       more", or N/A), and a link to the report. Each linked report must
       exist under checkpoints/, declare a valid Status (draft,
       in progress, or finalized; finalized forbids **FILL IN** markers),
       link every substrate#N reference, match every [n] footnote between
       its three report tables and flat - [n]: lines in Additional Notes
       (no subheadings, nested bullets, or anchor links), and prints WARN
       lines when prose cells exceed 120 visible characters or notes in
       Additional Notes exceed 240.

    Quirks:

    - This checks that the cells are well formed. It cannot tell whether
      a dependency is missing; that still shows up as a conflict or a
      failed build at a checkpoint.
    - It does not match the commits above the checkpoint commit to the
      rows of the second table yet. Those map through the last (#N) in a
      commit title (a cherry-pick from upstream keeps upstream's number
      before the fork's), and that check comes with the regroup command.
    - Hashes are compared as written, so Depends on must repeat a hash
      with the same length as the Commit(s) cell it points at. The stamp
      command writes both.
    """
    lines, flags, failures, warnings = check_ledger(open(args.ledger).read(), args.ledger, args.tidy, args.base)
    for line in lines:
        print(line)
    for line in flags:
        print(f"FLAG {line}")
    for line in warnings:
        print(f"WARN {line}")
    for line in failures:
        print(f"FAIL {line}")
    sys.exit(1 if failures else 0)


def check_ledger(text, name_of_file, tidy=False, base=None, require_latest_included_prs=False):
    """Does the work of verify-ledger. Returns (row lines, flags, failures)."""
    tables = ledger_tables(text)
    if STACK_TABLE not in tables:
        sys.exit(f"{name_of_file}: no table under '## {STACK_TABLE}'")
    if tables[STACK_TABLE][0] != STACK_COLUMNS:
        sys.exit(f"{name_of_file}: '## {STACK_TABLE}' must have the columns {' | '.join(STACK_COLUMNS)}")
    has_pending_table = PENDING_TABLE in tables
    if has_pending_table and tables[PENDING_TABLE][0] != PENDING_COLUMNS:
        sys.exit(f"{name_of_file}: '## {PENDING_TABLE}' must have the columns {' | '.join(PENDING_COLUMNS)}")
    lines, failures, flags = [], [], []
    if not has_pending_table and section_body(text, PENDING_TABLE) is None:
        failures.append(f"{name_of_file}: missing '## {PENDING_TABLE}' section")
    kinds = {}  # row name (hash or #N) -> kind

    def check_row(cells, number, allowed):
        """Checks the cells both tables share. Returns the row's kind."""
        if len(cells) != len(STACK_COLUMNS):
            failures.append(f"line {number}: expected {len(STACK_COLUMNS)} cells, found {len(cells)}")
            return None
        _, change, kind, added, upstream, depends, maintainer, notes = cells
        try:
            age = (datetime.date.today() - datetime.date.fromisoformat(added)).days
        except ValueError:
            failures.append(f"line {number}: Added Date must be a day such as 2026-12-11: {added!r}")
            age = 0
        if kind == "soft" and age > SOFT_DAYS:
            flags.append(f"line {number}: soft since {added}, {age} days ago")
        if kind not in allowed:
            failures.append(f"line {number}: Kind is {kind!r}, expected one of {', '.join(allowed)}")
            kind = None
        if not change or not maintainer:
            failures.append(f"line {number}: Description and Maintainer cannot be empty")
        if not upstream_ok(upstream):
            failures.append(f"line {number}: Upstream must be N/A or links such as "
                            f"[substrate#4024](pull request address), separated by commas: {upstream!r}")
        for name, cell in (("Description", change), ("Notes", notes)):
            if len(shown(cell)) > MAX_SHOWN[name]:
                failures.append(f"line {number}: {name} shows {len(shown(cell))} characters, more than "
                                f"{MAX_SHOWN[name]}; shorten it and move the rest to a footnote")
        deps = []
        for part in cell_list(depends) if depends else [""]:
            match = HASH_CELL.fullmatch(part) or re.fullmatch(r"(#\d+)", part)
            if not match:
                failures.append(f"line {number}: Depends on must be N/A or names of earlier rows: {depends!r}")
                break
            deps.append(next(group for group in match.groups() if group))
        for dep in deps:
            if dep not in kinds:
                failures.append(f"line {number}: depends on {dep}, which is not an earlier row")
            elif kind == "fork ops" and kinds[dep] not in ("fork ops", None):
                failures.append(f"line {number}: a fork ops row depends on {dep}, a {kinds[dep]} row")
        if kind == "follow-up" and len(deps) != 1:
            failures.append(f"line {number}: a follow-up row names exactly one row in Depends on")
        return kind

    listed, layer = [], 0
    for cells, number in tables[STACK_TABLE][1]:
        kind = check_row(cells, number, tuple(KINDS))
        hashes = cell_hashes(cells[0])
        if not hashes:
            failures.append(f"line {number}: Commit(s) must be hashes in backticks: {cells[0]!r}")
            continue
        for commit in hashes:
            if commit in kinds:
                failures.append(f"line {number}: commit {commit} is listed twice")
            kinds[commit] = kind
        listed += hashes
        if kind:
            if KINDS[kind] < layer:
                failures.append(f"line {number}: a {kind} row comes after a row of a later layer")
            layer = max(layer, KINDS[kind])
        lines.append(f"{', '.join(hashes)} {kind}" + (f" <- {cells[5]}" if cells[5] != "N/A" else ""))
    if not listed:
        failures.append(f"'## {STACK_TABLE}' has no rows")
    if has_pending_table:
        for cells, number in tables[PENDING_TABLE][1]:
            kind = check_row(cells, number, tuple(KINDS) + ("follow-up",))
            numbers = cell_list(cells[0])
            if not cells[0] or not all(re.fullmatch(r"#\d+", pr) for pr in numbers):
                failures.append(f"line {number}: PR must be N/A or PR numbers such as #12: {cells[0]!r}")
                numbers = []
            for pr in numbers:
                kinds[pr] = kind
            lines.append(f"{cells[0]} {kind}, waiting" + (f" <- {cells[5]}" if cells[5] != "N/A" else ""))
    for name, body in re.findall(r"(?ms)^## (.+?)\n(.*?)(?=^## |\Z)", text):
        used = {mark for line in body.splitlines() if line.startswith("|") for mark in FOOTNOTE.findall(line)}
        notes = dict(re.findall(r"(?m)^- \[(\d+)\]: (.*)$", body))
        for mark in sorted(used - set(notes), key=int):
            failures.append(f"'## {name}': note [{mark}] is used in the table and has no line under it")
        for mark in sorted(set(notes) - used, key=int):
            failures.append(f"'## {name}': note [{mark}] has a line and is not used in the table")
        for mark, note in notes.items():
            # "[1]: word" alone is a Markdown link definition and would not show.
            if " " not in note.strip():
                failures.append(f"'## {name}': note [{mark}] needs more than one word")
    if tidy and has_pending_table and tables[PENDING_TABLE][1]:
        failures.append(f"'## {PENDING_TABLE}' still has rows")
    warnings = []
    if CHECKPOINTS_TABLE not in tables or tables[CHECKPOINTS_TABLE][0] != CHECKPOINT_COLUMNS:
        failures.append(f"'## {CHECKPOINTS_TABLE}' must be a table with the columns {' | '.join(CHECKPOINT_COLUMNS)}")
    else:
        newer = None
        for idx, (cells, number) in enumerate(tables[CHECKPOINTS_TABLE][1]):
            if len(cells) != len(CHECKPOINT_COLUMNS):
                failures.append(f"line {number}: expected {len(CHECKPOINT_COLUMNS)} cells, found {len(cells)}")
                continue
            date, bases, absorbed, dropped, report = cells
            try:
                datetime.date.fromisoformat(date)
            except ValueError:
                failures.append(f"line {number}: Date must be a day such as 2026-12-11: {date!r}")
            if newer and date > newer:
                failures.append(f"line {number}: '## {CHECKPOINTS_TABLE}' runs newest first")
            newer = date
            if not bases:
                failures.append(f"line {number}: Base cannot be empty")
            for column, cell in (("Absorbed", absorbed), ("Dropped", dropped)):
                if not cell or not all(UPSTREAM_LINK.fullmatch(part) or PR_ITEM.fullmatch(part) or MORE_ITEM.fullmatch(part)
                                       for part in cell_list(cell)):
                    failures.append(f"line {number}: {column} must be N/A, or upstream PR links and fork PR numbers "
                                    f"separated by commas: {cell!r}")
            link = REPORT_LINK.fullmatch(report)
            if not link:
                failures.append(f"line {number}: Report must be [report]({REPORT_DIR}/<date>-<branch>.md): {report!r}")
            elif not os.path.exists(os.path.join(os.path.dirname(name_of_file), link.group(1))):
                failures.append(f"line {number}: the report {link.group(1)} does not exist")
            else:
                report_path = os.path.join(os.path.dirname(name_of_file), link.group(1))
                rep_warnings, rep_failures = check_report(
                    open(report_path).read(),
                    link.group(1),
                    require_included_prs=(require_latest_included_prs and idx == 0),
                )
                warnings += rep_warnings
                failures += rep_failures
    failures += unlinked_upstream(text)
    if base:
        stack, _ = stack_commits(base)
        resolved = [git("rev-parse", "--verify", "-q", commit + "^{commit}", check=False) for commit in listed]
        if resolved != stack:
            failures.append(f"'## {STACK_TABLE}' lists {len(listed)} commits that do not match the "
                            f"{len(stack)} commits of the stack in order; run stamp")
    return lines, flags, failures, warnings


def cmd_stamp(args):
    """Writes the current commit hashes into the Divergences table.

    A rebase, or signing the commits again, gives every commit of the
    stack a new hash while the table still shows the old ones. This
    command renames them. It is for a stack whose commits are the same
    ones as before, in the same order; it does not add, drop, or move
    rows.

    How it runs:

    1. Finds the stack: the commits between --base and the checkpoint
       commit, which has to be HEAD.
    2. Reads the hashes of the Commit(s) column, top to bottom. The table
       is in stack order, so the first hash stands for the first commit,
       and so on. Fails when the counts differ.
    3. Where an old commit still exists in this clone, fails unless its
       title equals the new commit's title. That catches a stack that
       was reordered.
    4. Replaces every old hash in the file with the new short hash, in
       Commit(s) and in Depends on of both tables. A link around a hash
       keeps its address up to /commit/ and gets the new full hash.
    5. Leaves the change in the work tree. Amend it into the checkpoint
       commit (git commit -a --amend --no-edit); that does not change
       the hashes below it.

    Quirks:

    - Run it on the version branch. On dev the checkpoint commit is not
      HEAD once PRs have merged, and amending it would rewrite them.
    - Step 3 is skipped for old commits that were garbage collected or
      never fetched, so on a fresh clone only the count is checked.
    """
    stack, checkpoint = stack_commits(args.base)
    if git("rev-parse", "HEAD") != checkpoint:
        sys.exit("HEAD is not the checkpoint commit; run stamp on the version branch")
    text = open(args.ledger).read()
    tables = ledger_tables(text)
    if STACK_TABLE not in tables:
        sys.exit(f"{args.ledger}: no table under '## {STACK_TABLE}'")
    old = []
    for cells, number in tables[STACK_TABLE][1]:
        hashes = cell_hashes(cells[0])
        if not hashes:
            sys.exit(f"line {number}: Commit(s) must be hashes in backticks: {cells[0]!r}")
        old += hashes
    if len(old) != len(stack):
        sys.exit(f"the table lists {len(old)} commits and the stack has {len(stack)}; "
                 "stamp only renames hashes")
    for before, after in zip(old, stack):
        title = git("log", "-1", "--format=%s", before, check=False)
        if title and title != git("log", "-1", "--format=%s", after):
            sys.exit(f"{before} is {title!r}, but the commit in its place is "
                     f"{git('log', '-1', '--format=%s', after)!r}")
    for before, after in zip(old, stack):
        abbrev = short(after)
        text = re.sub(r"\[`%s`\]\(([^)\s]*/commit/)[0-9a-f]+\)" % before,
                      lambda m: f"[`{abbrev}`]({m.group(1)}{after})", text)
        text = text.replace(f"`{before}`", f"`{abbrev}`")
        print(f"{before} -> {abbrev}")
    open(args.ledger, "w").write(text)


LAYERS = ("fork ops", "features", "dependency overrides")
COMMIT_URL = "https://github.com/gke-labs/substrate-rl/commit/"
PR_IN_TITLE = re.compile(r"\(#(\d+)\)")
# Notes may start with the fork PRs of a commit: "PRs: #8, #9. More text".
PRS_NOTE = re.compile(r"^PRs?: (#\d+(?:, #\d+)*)\.?\s*")
# Marks what only the agent or the maintainer can write in a report.
FILL_IN = "**FILL IN**"
ACTIONS = ("pick", "squash", "drop", "ledger-only")
CHECKPOINTS_TABLE = "Checkpoints"
CHECKPOINT_COLUMNS = ["Date", "Base", "Absorbed", "Dropped", "Report"]
# Reports sit in this directory, next to the ledger.
REPORT_DIR = "checkpoints"
REPORT_TEMPLATE = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), REPORT_DIR, "TEMPLATE.md")
REPORT_LINK = re.compile(r"\[report\]\((checkpoints/[\w.-]+\.md)\)")
REPORT_STATUSES = ("draft", "in progress", "finalized")


def is_checkpoint_report(path, ledger):
    """Returns True when path is a generated checkpoint report next to ledger."""
    parent = os.path.dirname(ledger).replace(os.sep, "/")
    prefix = f"{parent}/{REPORT_DIR}/" if parent else f"{REPORT_DIR}/"
    if not path.startswith(prefix):
        return False
    rel = path[len(prefix):]
    return "/" not in rel and rel.endswith(".md") and rel not in ("README.md", "TEMPLATE.md")


def checkpoint_reports(commit, ledger):
    """Returns checkpoint report paths touched by a checkpoint commit."""
    return [
        path for path in git("diff", "--name-only", f"{commit}^", commit).splitlines()
        if is_checkpoint_report(path, ledger)
    ]
REPORT_PROSE_COLS = {
    "Absorbed by upstream": (2, 3),
    "Dropped by decision": (2,),
    "Carried Over": (4, 5),
    "API Changes": (1, 4),
}
REPORT_MAX_CELL = 120
REPORT_MAX_NOTE = 240


def check_report(text, label, require_included_prs=False):
    """Checks a checkpoint report. Returns (warnings, failures)."""
    warnings, failures = [], unlinked_upstream(text, label)
    header = re.split(r"(?m)^## ", text, maxsplit=1)[0]
    status_match = re.search(r"(?m)^- Status:[ \t]*(.*)$", header)
    if not status_match:
        failures.append(f"{label}: missing '- Status:' header line (expected {', '.join(REPORT_STATUSES)})")
    else:
        status = status_match.group(1).strip()
        if status not in REPORT_STATUSES:
            failures.append(f"{label}: invalid Status {status!r}; expected one of {', '.join(REPORT_STATUSES)}")
        elif status == "finalized" and FILL_IN in text:
            failures.append(f"{label}: Status cannot be finalized while {FILL_IN} markers remain")
    included_match = re.search(r"(?m)^- Included PRs:[ \t]*(.*)$", header)
    if not included_match:
        if require_included_prs:
            failures.append(f'{label}: Missing "Included PRs" item in header list.')
    else:
        included_val = included_match.group(1).strip()
        if included_val != "None":
            parts = [p.strip() for p in included_val.split(",")]
            if not parts or not all(re.fullmatch(r"#\d+", p) for p in parts):
                failures.append(
                    f"{label}: invalid Included PRs {included_val!r}; expected None or comma-separated #N items"
                )
    tables = ledger_tables(text)
    used = set()
    for section, prose_cols in REPORT_PROSE_COLS.items():
        if section not in tables:
            continue
        cols, rows = tables[section]
        for cells, number in rows:
            for cell in cells:
                plain = re.sub(r"`[^`]*`", "", cell)
                used.update(FOOTNOTE.findall(plain))
                if "](#" in plain:
                    failures.append(f"{label}:{number}: use [n] footnotes instead of anchor links in '{section}'")
            for idx in prose_cols:
                if idx < len(cells):
                    length = len(shown(cells[idx]))
                    if length > REPORT_MAX_CELL:
                        warnings.append(f"{label}:{number}: '{section}' {cols[idx]} is {length} visible chars "
                                        f"(target <= {REPORT_MAX_CELL}); move detail to a [n] note")
    notes, in_notes = {}, False
    for number, line in enumerate(text.splitlines(), 1):
        if line.startswith("## "):
            in_notes = line[3:].strip() == "Additional Notes"
            continue
        if not in_notes:
            continue
        if re.match(r"^#{3,}\s", line):
            failures.append(f"{label}:{number}: '## Additional Notes' must stay flat (no subheadings)")
        elif re.match(r"^[ \t]+[-*]\s", line):
            failures.append(f"{label}:{number}: '## Additional Notes' must stay flat (no nested bullets)")
        elif "<a id=" in line:
            failures.append(f"{label}:{number}: use [n] footnotes instead of HTML anchors in '## Additional Notes'")
        elif (match := re.match(r"^- \[(\d+)\]: (.*)$", line)):
            mark, body = match.group(1), match.group(2)
            if mark in notes:
                failures.append(f"{label}:{number}: duplicate footnote [{mark}] in '## Additional Notes'")
            notes[mark] = body
            if " " not in body.strip():
                failures.append(f"{label}:{number}: note [{mark}] needs more than one word")
            length = len(shown(body))
            if length > REPORT_MAX_NOTE:
                warnings.append(f"{label}:{number}: note [{mark}] is {length} visible chars "
                                f"(target <= {REPORT_MAX_NOTE})")
        elif line.startswith("- "):
            length = len(shown(line[2:]))
            if length > REPORT_MAX_NOTE:
                warnings.append(f"{label}:{number}: note in '## Additional Notes' is {length} visible chars "
                                f"(target <= {REPORT_MAX_NOTE})")
    for mark in sorted(used - set(notes), key=int):
        failures.append(f"{label}: note [{mark}] is used in a report table and missing from '## Additional Notes'")
    for mark in sorted(set(notes) - used, key=int):
        failures.append(f"{label}: note [{mark}] in '## Additional Notes' is not referenced by any report table")
    return warnings, failures
PR_ITEM = re.compile(r"#\d+")
MORE_ITEM = re.compile(r"and \d+ more")
# Most changes a Checkpoints cell names before it says "and N more".
MAX_ITEMS = 6


def git_ok(*args):
    """Runs git and tells whether it exited with status 0."""
    return subprocess.run(["git", *args], capture_output=True, text=True).returncode == 0


def rev(ref):
    """Returns the full hash of the commit a ref names."""
    return git("rev-parse", "--verify", f"{ref}^{{commit}}")


def short(commit):
    """Returns a commit's 8-character hash prefix."""
    full = commit if FULL_SHA.fullmatch(commit) else rev(commit)
    return full[:SHORT_LEN]


def commit_link(commit, url=COMMIT_URL):
    """Formats a commit reference as [`<8-char>`](<url><full-sha>)."""
    full = commit if FULL_SHA.fullmatch(commit) else rev(commit)
    return f"[`{full[:SHORT_LEN]}`]({url}{full})"


def subject(commit):
    """Returns a commit's title."""
    return git("log", "-1", "--format=%s", commit)


def unmerged():
    """Lists the paths that still have a conflict in the index."""
    return git("diff", "--name-only", "--diff-filter=U").splitlines()


def state_path(name):
    """Returns the path of a file the helper keeps under the git directory."""
    directory = git("rev-parse", "--git-path", "fork-checkpoint")
    os.makedirs(directory, exist_ok=True)
    return os.path.join(directory, name)


def load_state():
    """Reads the notes of the checkpoint in progress."""
    path = state_path("state.json")
    if not os.path.exists(path):
        sys.exit("no checkpoint in progress here; run plan, then regroup")
    with open(path) as f:
        return json.load(f)


def save_state(state):
    """Writes the notes of the checkpoint in progress."""
    with open(state_path("state.json"), "w") as f:
        json.dump(state, f, indent=2)
        f.write("\n")


def section_body(text, name):
    """Returns the text under one `## ` heading of the ledger, or None."""
    match = re.search(r"(?ms)^## %s[ \t]*\n(.*?)(?=^## |\Z)" % re.escape(name), text)
    return match.group(1) if match else None


def ledger_rows(text, section, columns):
    """Returns the rows of one ledger table as dicts keyed by column name.

    Each row also gets "footnotes": the numbered notes under the table that
    its cells point at, so that a note can travel with its row.
    """
    tables = ledger_tables(text)
    if section not in tables or tables[section][0] != columns:
        sys.exit(f"the ledger has no '## {section}' table with the columns {' | '.join(columns)}")
    notes = dict(re.findall(r"(?m)^- \[(\d+)\]: (.*)$", section_body(text, section) or ""))
    rows = []
    for cells, number in tables[section][1]:
        if len(cells) != len(columns):
            sys.exit(f"ledger line {number}: expected {len(columns)} cells, found {len(cells)}")
        row = dict(zip(columns, cells))
        row["footnotes"] = {mark: notes[mark] for cell in cells for mark in FOOTNOTE.findall(cell)
                            if mark in notes}
        rows.append(row)
    return rows


def ledger_base(text):
    """Returns (base hash, base name, branch name) from the ledger's Base section.

    The base has to come from here. `git merge-base` against upstream's
    main gives the wrong answer for a release tag, because upstream's
    release branches carry cherry-picks that its main does not contain.
    """
    body = section_body(text, "Base") or ""
    base = re.search(rf"Upstream base\W+([^\n]*?)\s*\(\[`[0-9a-f]{{{SHORT_LEN}}}`\]\([^)\s]*/commit/([0-9a-f]{{40}})\)\)", body)
    branch = re.search(r"Branch\W[^\n]*?`([^`\n]+)`", body)
    if not base:
        sys.exit("the ledger's Base section does not give the upstream base as [`<8-char>`](.../commit/<full>)")
    return base.group(2), base.group(1).strip() or base.group(2), branch.group(1) if branch else None


def placing_hint(commit, title, files, base, ledger):
    """Says what the helper can tell about a commit it could not place."""
    notes = []
    numbers = PR_IN_TITLE.findall(title)
    if not numbers:
        notes.append("its title has no PR number, so it did not come through a PR")
    else:
        notes.append(f"no row of the queue lists #{numbers[-1]}: either its PR added no row, or that is "
                     "upstream's number and the commit did not come through a fork PR")
    notes.append("every commit on dev comes from a PR, and an upstream cherry-pick lands through one like any other change")
    if "dependabot" in git("log", "-1", "--format=%an", commit).lower():
        notes.append("a Dependabot bump")
    if title.startswith("Revert"):
        notes.append("a revert: drop it together with the commit it reverts, or squash it in")
    owners = {git("log", "-1", "--format=%H", f"{base}..{commit}^", "--", path)
              for path in files[:50] if path != ledger}
    if len(owners) == 1 and "" not in owners:
        owner = owners.pop()
        notes.append(f"every file it changes was last changed by {short(owner)} ({subject(owner)}); "
                     "squash it into that commit if it belongs there")
    return "; ".join(notes)


ALL_KINDS = ("fork ops", "soft", "hard", "override", "follow-up")
PR_REPO_URL_RE = re.compile(r"https://github\.com/([\w.-]+/[\w.-]+)/commit/")
UPSTREAM_BARE_URL = re.compile(r"^https://github\.com/[\w.-]+/([\w.-]+)/pull/(\d+)$")
PENDING_LABEL = "checkpoint/pending"
# Bots that write and overwrite their own PR descriptions and therefore cannot
# carry Fork Ledger Metadata. Keep in sync with METADATA_EXEMPT_BOTS in:
# - .github/workflows/fork-policy-check.yml
# - .github/workflows/fork-pr-labels.yml
METADATA_EXEMPT_BOTS = frozenset({"dependabot[bot]"})


PR_META_HEADING_RE = re.compile(r"(?mi)^##[ \t]+Fork Ledger Metadata(?:\b[^\n]*)?[ \t]*$")


def strip_pr_body(body):
    """Removes HTML comments and fenced code blocks before parsing PR metadata."""
    text = (body or "").replace("\r\n", "\n")
    text = re.sub(r"<!--[\s\S]*?-->", "", text)
    return re.sub(r"(?m)^[ \t]*(`{3,}|~{3,})[^\n]*\n[\s\S]*?^[ \t]*\1[ \t]*$", "", text)


def extract_pr_meta_section(clean_body):
    """Returns the body of the `## Fork Ledger Metadata` section, or None."""
    m = PR_META_HEADING_RE.search(clean_body)
    if not m:
        return None
    return re.split(r"(?m)^#{1,2}[ \t]+", clean_body[m.end():], maxsplit=1)[0]


def _pr_meta_field(section, name):
    m = re.search(
        rf"(?mi)^[ \t]*-[ \t]*(?:\*\*)?{re.escape(name)}(?:\*\*)?:(?:\*\*)?[ \t]*([^\n]*)$",
        section,
    )
    if not m:
        return ""
    return re.sub(r"^\*\*|\*\*$", "", m.group(1).strip()).strip()


def parse_pr_metadata(pr, commit_date=None, stack_kinds=None):
    """Parses Fork Ledger Metadata from a PR dict into (row, errors)."""
    num = pr.get("number")
    title = (pr.get("title") or "").strip()
    clean = strip_pr_body(pr.get("body") or "")
    author = pr.get("author") or ""
    if isinstance(author, dict):
        author = author.get("login") or ""
    errors = []

    section = extract_pr_meta_section(clean)
    if section is None:
        errors.append(
            "Missing `## Fork Ledger Metadata (Required)` section in PR description "
            + "(see .github/PULL_REQUEST_TEMPLATE.md and _fork/policy.md)."
        )
        row = {
            "PR": f"#{num}" if num else "N/A",
            "Description": re.sub(r"\s*\(#\d+\)\s*$", "", title).strip(),
            "Kind": "",
            "Added Date": datetime.date.today().isoformat(),
            "Upstream": "N/A",
            "Depends on": "N/A",
            "Maintainer": f"@{author.lstrip('@')}" if author else "",
            "Notes": "",
            "footnotes": {},
        }
        return row, errors

    raw_kind = _pr_meta_field(section, "Kind").strip("`").strip().lower()
    kind = None
    if not raw_kind:
        errors.append(
            "Missing `- **Kind:**` in Fork Ledger Metadata. Set one of: "
            + "`fork ops`, `soft`, `hard`, `override`, or `follow-up` (see _fork/policy.md#kinds-of-divergence)."
        )
    elif raw_kind not in ALL_KINDS:
        errors.append(
            f"Invalid `- **Kind:**` value {raw_kind!r}. Expected one of: "
            + "`fork ops`, `soft`, `hard`, `override`, or `follow-up` (see _fork/policy.md#kinds-of-divergence)."
        )
    else:
        kind = raw_kind

    desc = _pr_meta_field(section, "Description") or re.sub(r"\s*\(#\d+\)\s*$", "", title).strip()
    if not desc:
        errors.append("Description (or PR title) cannot be empty.")
    elif "|" in desc:
        errors.append("Description cannot contain `|` characters.")
    elif len(shown(desc)) > MAX_SHOWN["Description"]:
        errors.append(
            f"Ledger Description is {len(shown(desc))} visible chars (max {MAX_SHOWN['Description']}); "
            + "shorten the PR title or set `- **Description:** <short summary>` in Fork Ledger Metadata."
        )

    raw_up = _pr_meta_field(section, "Upstream")
    if raw_up.strip("`").strip() == "N/A":
        raw_up = "N/A"
    norm_up = []
    if not raw_up:
        errors.append(
            "Missing `- **Upstream:**` in Fork Ledger Metadata. "
            + "Set `[substrate#N](https://github.com/agent-substrate/substrate/pull/N)`, a full PR URL, or `N/A`."
        )
    else:
        for part in cell_list(raw_up):
            m_link = UPSTREAM_LINK.fullmatch(part)
            m_url = UPSTREAM_BARE_URL.fullmatch(part)
            if m_link and m_link.group(1) == m_link.group(3) and m_link.group(2) == m_link.group(4):
                norm_up.append(part)
            elif m_url:
                norm_up.append(f"[{m_url.group(1)}#{m_url.group(2)}]({part})")
            else:
                errors.append(
                    f"Upstream entry {part!r} must be N/A, `[substrate#N](https://github.com/agent-substrate/substrate/pull/N)`, "
                    + "or a full GitHub PR URL."
                )
    upstream = ", ".join(norm_up) if norm_up else "N/A"

    raw_dep = _pr_meta_field(section, "Depends on") or "N/A"
    if raw_dep.strip("`").strip() == "N/A":
        raw_dep = "N/A"
    norm_deps, dep_keys = [], []
    for part in cell_list(raw_dep):
        m_hash = HASH_CELL.fullmatch(part)
        if m_hash:
            h = m_hash.group(1) or m_hash.group(2)
            norm_deps.append(f"`{h}`")
            dep_keys.append(("hash", h))
        elif re.fullmatch(rf"[0-9a-f]{{{SHORT_LEN}}}", part):
            norm_deps.append(f"`{part}`")
            dep_keys.append(("hash", part))
        elif re.fullmatch(r"#\d+", part):
            if num and part == f"#{num}":
                errors.append(f"Depends on cannot reference this PR itself ({part}).")
            norm_deps.append(part)
            dep_keys.append(("pr", part))
        else:
            errors.append(
                f"Depends on entry {part!r} must be N/A, a backticked 8-char hash from Divergences "
                + "(such as `8592e961`), or a pending `#N` PR number."
            )
    if kind == "follow-up" and len(dep_keys) != 1:
        errors.append(
            "Kind `follow-up` must name exactly one target in `- **Depends on:**` "
            + "(a Divergences commit hash or a pending `#N` PR number)."
        )
    if stack_kinds is not None:
        for dep_type, dep_val in dep_keys:
            if dep_type != "hash":
                continue
            if dep_val not in stack_kinds:
                errors.append(f"Depends on hash `{dep_val}` does not match any row in `## Divergences`.")
            elif kind == "fork ops" and stack_kinds[dep_val] != "fork ops":
                errors.append(
                    f"A `fork ops` PR cannot depend on `{dep_val}`, which is a `{stack_kinds[dep_val]}` row."
                )
    depends = ", ".join(norm_deps) if norm_deps else "N/A"

    raw_maint = _pr_meta_field(section, "Maintainer")
    if raw_maint and raw_maint.strip("`").strip() != "N/A":
        handles = []
        for part in [p.strip() for p in raw_maint.split(",") if p.strip()]:
            h = part if part.startswith("@") else f"@{part}"
            if not re.fullmatch(r"@[\w-]+", h):
                errors.append(f"Invalid Maintainer handle {part!r}; use GitHub handles such as `@handle`.")
            else:
                handles.append(h)
        maintainer = ", ".join(handles)
    else:
        maintainer = f"@{author.lstrip('@')}" if author else ""
    if not maintainer:
        errors.append("Maintainer cannot be empty (set `- **Maintainer:** @handle` or provide PR author).")

    notes = _pr_meta_field(section, "Notes") or _pr_meta_field(section, "Reason")
    if notes.strip("`").strip() == "N/A":
        notes = ""
    if not notes:
        errors.append(
            "Missing `- **Notes:**` in Fork Ledger Metadata. "
            + "Provide a short reason or context for the ledger row (<= 100 chars)."
        )
    elif "|" in notes:
        errors.append("Notes cannot contain `|` characters.")
    else:
        for bad in unlinked_upstream(notes):
            errors.append(bad.split(": ", 1)[-1])
        if len(shown(notes)) > MAX_SHOWN["Notes"]:
            errors.append(
                f"Notes is {len(shown(notes))} visible chars (max {MAX_SHOWN['Notes']}); shorten it."
            )

    date_src = (
        pr.get("merged_at") or pr.get("mergedAt") or commit_date
        or pr.get("created_at") or pr.get("createdAt") or datetime.date.today().isoformat()
    )
    added = str(date_src)[:10]
    try:
        datetime.date.fromisoformat(added)
    except ValueError:
        added = datetime.date.today().isoformat()

    row = {
        "PR": f"#{num}" if num else "N/A",
        "Description": desc,
        "Kind": kind or "",
        "Added Date": added,
        "Upstream": upstream,
        "Depends on": depends,
        "Maintainer": maintainer,
        "Notes": notes,
        "footnotes": {},
    }
    return row, errors


def _stack_kinds_from_ledger(ledger_text):
    kinds = {}
    for row in ledger_rows(ledger_text, STACK_TABLE, STACK_COLUMNS):
        for h in cell_hashes(row["Commit(s)"]) or []:
            kinds[h] = row["Kind"]
    return kinds


def cmd_parse_pr_meta(args):
    """Validates PR Kind and Ledger Metadata JSON and prints normalized row JSON.

    Reads a PR JSON object ({number, title, body, author, ...}) from --file
    or stdin. When --ledger is passed, also checks hash entries in Depends on
    against that ledger's Divergences table and fork-ops layer rules. Exits 0
    when valid, 1 when errors are present.
    """
    raw = open(args.file, encoding="utf-8").read() if args.file else sys.stdin.read()
    pr = json.loads(raw)
    stack_kinds = None
    if args.ledger:
        with open(args.ledger, encoding="utf-8") as f:
            stack_kinds = _stack_kinds_from_ledger(f.read())
    row, errors = parse_pr_metadata(pr, stack_kinds=stack_kinds)
    print(json.dumps({"ok": not errors, "kind": row["Kind"] or None, "row": row, "errors": errors}, indent=2))
    sys.exit(0 if not errors else 1)


def infer_github_repo(ledger_text):
    m = PR_REPO_URL_RE.search(ledger_text or "")
    return m.group(1) if m else "gke-labs/substrate-rl"


def _gh_json(*args, check=True):
    try:
        res = subprocess.run(["gh", *args], capture_output=True, text=True)
    except FileNotFoundError:
        if check:
            sys.exit("gh CLI not found; install gh or pass --prs <path> for offline planning")
        return None
    if res.returncode != 0:
        if check:
            sys.exit(
                f"gh {' '.join(args)} failed:\n{res.stderr.strip()}\n"
                + "Authenticate gh, or generate prs.json elsewhere and pass --prs <path>."
            )
        return None
    return json.loads(res.stdout)


def populate_prs(mark, dev, ledger, repo=None, out=None):
    """Fetches GitHub PR metadata for commits in checkpoint..dev and saves prs.json."""
    mark_text = git("show", f"{mark}:{ledger}")
    base_hash, _, _ = ledger_base(mark_text)
    _, checkpoint = stack_commits(rev(base_hash), mark)
    repo = repo or infer_github_repo(mark_text)

    commits = git("rev-list", "--reverse", f"{checkpoint}..{dev}").splitlines()
    pr_nums = []
    for commit in commits:
        nums = PR_IN_TITLE.findall(subject(commit))
        if nums and nums[-1] not in pr_nums:
            pr_nums.append(nums[-1])

    prs = {}
    base_refs = []
    for num in pr_nums:
        data = _gh_json(
            "pr", "view", str(num), "--repo", repo,
            "--json", "number,title,body,author,mergedAt,createdAt,labels,baseRefName,state",
        )
        author = data.get("author") or {}
        labels = [l.get("name", "") for l in (data.get("labels") or []) if isinstance(l, dict)]
        base_ref = data.get("baseRefName") or ""
        if base_ref:
            base_refs.append(base_ref)
        prs[str(num)] = {
            "number": data.get("number", int(num)),
            "title": data.get("title") or "",
            "body": data.get("body") or "",
            "author": author.get("login", "") if isinstance(author, dict) else str(author),
            "merged_at": data.get("mergedAt") or "",
            "created_at": data.get("createdAt") or "",
            "labels": labels,
            "base_ref": base_ref,
            "state": data.get("state") or "",
        }

    target_base = base_refs[-1] if base_refs else "dev"
    pending_list = _gh_json(
        "pr", "list", "--repo", repo, "--state", "merged",
        "--base", target_base, "--label", PENDING_LABEL, "--limit", "200",
        "--json", "number", check=False,
    )
    pending_labeled = [p["number"] for p in pending_list] if isinstance(pending_list, list) else None

    payload = {
        "repo": repo,
        "version_branch": mark,
        "dev": dev,
        "base_ref": target_base,
        "prs": prs,
        "pending_labeled": pending_labeled,
    }
    dest = out or state_path("prs.json")
    os.makedirs(os.path.dirname(os.path.abspath(dest)), exist_ok=True)
    with open(dest, "w", encoding="utf-8") as f:
        json.dump(payload, f, indent=2)
        f.write("\n")
    return payload, dest


def cmd_populate_prs(args):
    """Fetches PR metadata for commits above the last checkpoint into prs.json.

    Run it before plan when you want to separate GitHub API access from offline
    checkpoint planning (plan also invokes this automatically if --prs is
    omitted and the ledger has no legacy Checkpoint Queue table).

    How it runs:

    1. Resolves --version-branch and --dev, and finds the commits above the
       last checkpoint commit.
    2. Extracts the last (#N) PR number from each commit title and fetches
       its metadata from GitHub via gh pr view.
    3. Lists merged PRs carrying the checkpoint/pending label so plan can flag
       any drift between git commits and GitHub labels.
    4. Writes the snapshot to --out (default: <git-dir>/fork-checkpoint/prs.json).
    """
    mark, dev = rev(args.version_branch), rev(args.dev)
    if not git_ok("merge-base", "--is-ancestor", mark, dev):
        sys.exit(f"{args.dev} does not contain {args.version_branch}")
    payload, dest = populate_prs(mark, dev, args.ledger, repo=args.repo, out=args.out)
    print(f"Fetched {len(payload['prs'])} PR(s) from {payload['repo']} -> {dest}")


GOV_SKIP_PREFIXES = ("vendor/", "_LICENSES/")
GOV_OWNERSHIP_RE = re.compile(r"(^|/)((CODE)?OWNERS(_ALIASES)?|MAINTAINERS(\.md)?)$")
GOV_DOC_RE = re.compile(
    r"^(GOVERNANCE|CONTRIBUTING|SECURITY|CODE_OF_CONDUCT|SUPPORT)(\.md)?$"
    r"|^\.github/(SECURITY|CONTRIBUTING|SUPPORT|FUNDING|release)\.(md|ya?ml)$"
    r"|^\.github/(ISSUE_TEMPLATE(/.*)?|PULL_REQUEST_TEMPLATE(\.md)?)$"
)
GOV_ACTIONS = {
    "ownership": (
        "Keep fork .github/CODEOWNERS and MAINTAINERS.md (--ours on conflict). "
        "Remove any newly added upstream CODEOWNERS, OWNERS, or OWNERS_ALIASES file "
        "in the fork-ops commit so upstream maintainers are not requested on fork PRs."
    ),
    "governance": (
        "Accept upstream edits while keeping FORK-ONLY(substrate-rl) blocks. "
        "Flag to the maintainer if any change contradicts fork rules "
        "(CLA vs DCO, security reporting links, or bot commands)."
    ),
    "workflow": (
        "Inspect and ask the maintainer whether to delete, disable, or scope "
        "to agent-substrate/substrate before enabling on gke-labs/substrate-rl."
    ),
}
COMPETING_OWNERSHIP_RE = re.compile(r"(^|/)((CODE)?OWNERS(_ALIASES)?)$")
REQUIRED_FORK_GOVERNANCE = (".github/CODEOWNERS", "MAINTAINERS.md")


def scan_governance_changes(old_base, new_base):
    """Lists upstream governance, ownership, and new workflow changes between two bases."""
    changes = []
    for path, status in sorted(changed(old_base, new_base).items()):
        if path.startswith(GOV_SKIP_PREFIXES):
            continue
        if GOV_OWNERSHIP_RE.search(path):
            cat = "ownership"
        elif GOV_DOC_RE.search(path):
            cat = "governance"
        elif (status == "A" and path.startswith(".github/workflows/")) or path == ".github/dependabot.yml":
            cat = "workflow"
        else:
            continue
        changes.append({"path": path, "status": status, "category": cat})
    return changes


def cmd_plan(args):
    """Lists what a checkpoint has to do, and writes it to a plan file.

    Read-only: it moves no branch and changes no file in the repository.
    The plan file is JSON. Read it, fix what the helper could not decide,
    and give it to regroup.

    How it runs:

    1. Reads the ledger at the tip of the version branch and takes the
       upstream base and branch name from its Base section. Pass
       --target-branch when cutting a new minor branch (for example
       origin/substrate-1.0 to substrate-1.1).
    2. Lists the stack: the commits between the base and the newest
       checkpoint commit. Each one gets its row from Divergences.
    3. Lists the new commits: everything above that checkpoint commit, up
       to the dev ref, oldest first.
    4. Maps each new commit to a queue row through the last (#N) in its title,
       reading from --prs <path> (offline), a legacy Checkpoint Queue table in
       the ledger, or PR metadata fetched via populate-prs (and saved to
       fork-checkpoint/prs.json).
    5. Proposes an action for each new commit:
       - pick: a new commit at the end of its layer. The layer comes from
         the row's Kind.
       - squash: fold it into the commit named in "into". That is the
         target of a follow-up row, or the first commit of a row that
         lists several PR numbers.
       - ledger-only: the commit changes nothing but the ledger, so there
         is nothing to replay. seal still reads its row.
       - unplaced: the helper cannot tell. A commit without a row, such as
         a Dependabot bump, ends up here, with a hint in "note".
    6. Writes the plan file and prints the plan, the unplaced commits, and
       anything that looks wrong.
    7. When the base moves, looks for each row's upstream PRs in the new
       base. It reads the titles of the commits between the two bases and
       takes a PR number from "(#N)" at the end of a title, or from
       "Cherry-pick #N", which upstream's release branches use. It reads
       no remote.
       - Every upstream PR of a row is in the new base: "absorb" is
         "absorbed". rebase will not replay the commit. It writes a
         comparison with upstream's commits instead.
       - Only some are: "absorb" is "partly". The commit is replayed, and
         a conflict names the upstream PRs the new base already has.
       - None are: the commit is replayed as usual.
    8. When the base moves, scans upstream diffs between the old and new
       base for governance, ownership, and new workflow files before
       writing the plan file. Fails closed unless every matching path is
       passed via --ack-governance.

    Editing the plan:

    - Every "unplaced" has to become pick, squash, or drop before regroup
      will run.
    - A pick needs a row. Draft one under "rows" with a new id, give it
      every column of the Checkpoint Queue, and put the id in the commit's
      "row". The report lists drafted rows as flagged.
    - "into" is the hash of a commit in the stack or of a new pick.
    - Inside a layer, new picks keep the order they have in the plan
      file. Move an entry to move its commit.
    - drop leaves a commit out. regroup then fails its comparison with dev
      unless the dropped commits cancel each other, as a commit and its
      full revert do.
    - "absorb" can be changed before regroup: null to replay a commit
      after all, "absorbed" with the upstream commits under "upstream_has"
      when you found them yourself, or "drop" with a "reason" when the
      maintainer decided the new base does not carry the change. A drop
      of something upstream never merged needs that reason.

    Quirks:

    - The last (#N) is the fork's PR number. A cherry-pick from upstream
      keeps upstream's number before it.
    - A PR may add its number to an existing queue row. The first commit
      of a row is the pick, and the later ones are squashed into it.
    - New commits are everything above the checkpoint commit, so commits
      that landed on the version branch itself, such as backports on an
      older branch, are sorted too.
    - The stack's rows come from the version branch. If a commit on dev
      changed Divergences or Base, the plan says so and ignores the edit.
    - Absorption is never found by replaying. A change upstream merged
      conflicts when it is replayed; it does not come out empty. That is
      why the plan looks for the upstream PR numbers.
    - Only the row's own Upstream cell counts, not the links of follow-up
      rows that will be squashed into it.
    - A commit without a fork PR number is always unplaced: every commit
      on dev comes from a PR, upstream cherry-picks included.
    """
    ledger = args.ledger
    mark, dev = rev(args.version_branch), rev(args.dev)
    if not git_ok("merge-base", "--is-ancestor", mark, dev):
        sys.exit(f"{args.dev} does not contain {args.version_branch}")
    mark_text, dev_text = git("show", f"{mark}:{ledger}"), git("show", f"{dev}:{ledger}")
    base_hash, old_name, ledger_branch = ledger_base(mark_text)
    branch = args.target_branch or ledger_branch
    old_base = rev(base_hash)
    new_base, new_name = old_base, old_name
    if args.new_base and rev(args.new_base) != old_base:
        new_base = rev(args.new_base)
        new_name = (git("describe", "--tags", "--exact-match", new_base, check=False)
                    or re.sub(r"\^\{commit\}$", "", args.new_base))
    gov_changes = scan_governance_changes(old_base, new_base) if new_base != old_base else []
    acked = {p.removeprefix("./") for p in args.ack_governance}
    unacked = [item for item in gov_changes if item["path"] not in acked]
    if unacked:
        diff_paths = " ".join(item["path"] for item in unacked)
        ack_flags = " ".join(f"--ack-governance {item['path']}" for item in gov_changes)
        lines = []
        for item in unacked:
            lines.append(f"  [{item['status']}] {item['path']} ({item['category']})")
            lines.append(f"    Recommended action: {GOV_ACTIONS[item['category']]}")
        sys.exit(
            f"Upstream changed governance, ownership, or workflow files between {short(old_base)} and {short(new_base)};\n"
            "stopping before writing plan.json so fork ownership and automation are not altered silently.\n"
            + "\n".join(lines)
            + f"\n  git diff {short(old_base)}..{short(new_base)} -- {diff_paths}\n"
            + f"  Re-run plan with: {ack_flags}"
        )
    stack, checkpoint = stack_commits(old_base, mark)
    suspicious = []
    touched = git("diff", "--name-only", f"{checkpoint}^", checkpoint).splitlines()
    unexpected = [path for path in touched if path != ledger and not is_checkpoint_report(path, ledger)]
    if unexpected:
        suspicious.append(f"the checkpoint commit {short(checkpoint)} changes more than the ledger and reports: "
                          + ", ".join(unexpected[:5]))
    for name in (STACK_TABLE, "Base"):
        if section_body(mark_text, name) != section_body(dev_text, name):
            suspicious.append(f"a commit on dev changed '## {name}', which only a checkpoint writes; "
                              "the edit is ignored")
    rows, row_of = {}, {}
    for index, row in enumerate(ledger_rows(mark_text, STACK_TABLE, STACK_COLUMNS)):
        rows[f"d{index}"] = row
        for name in cell_hashes(row["Commit(s)"]) or []:
            full = git("rev-parse", "--verify", "-q", name + "^{commit}", check=False)
            if full in stack:
                row_of[full] = f"d{index}"
            else:
                suspicious.append(f"a row of Divergences names {name}, which is not a commit of the stack")
    entries = []
    for commit in stack:
        if commit not in row_of:
            suspicious.append(f"stack commit {short(commit)} ({subject(commit)}) has no row in Divergences")
        entries.append({"commit": commit, "title": subject(commit), "row": row_of.get(commit)})
    new_commits = git("rev-list", "--reverse", f"{checkpoint}..{dev}").splitlines()
    dev_tables = ledger_tables(dev_text)
    by_pr, pr_errors = {}, {}
    prs_data = None
    if args.prs:
        with open(args.prs, encoding="utf-8") as f:
            prs_data = json.load(f)
    elif PENDING_TABLE in dev_tables:
        for index, row in enumerate(ledger_rows(dev_text, PENDING_TABLE, PENDING_COLUMNS)):
            rows[f"q{index}"] = row
            for pr in cell_list(row["PR"]):
                if pr in by_pr:
                    suspicious.append(f"{pr} is listed in two rows of the queue")
                by_pr[pr] = f"q{index}"
    elif new_commits:
        prs_data, prs_out = populate_prs(mark, dev, ledger, repo=args.repo)
        print(f"Fetched {len(prs_data['prs'])} PR(s) from {prs_data['repo']} -> {prs_out}")
    else:
        prs_data = {"prs": {}, "pending_labeled": []}

    if prs_data is not None:
        raw_prs = prs_data.get("prs") or {}
        stack_kinds = {h: rows[r]["Kind"] for h, r in (
            (h, rid) for rid, row in rows.items()
            for h in (cell_hashes(row.get("Commit(s)", "")) or [])
        )}
        seen_commit_prs = []
        q_idx = 0
        for commit in new_commits:
            numbers = PR_IN_TITLE.findall(subject(commit))
            if not numbers:
                continue
            pr_num = numbers[-1]
            if pr_num in seen_commit_prs:
                continue
            seen_commit_prs.append(pr_num)
            pr_obj = raw_prs.get(str(pr_num))
            if not pr_obj:
                pr_errors[f"#{pr_num}"] = f"PR #{pr_num} missing from PR metadata snapshot"
                continue
            author = pr_obj.get("author") or ""
            if isinstance(author, dict):
                author = author.get("login") or ""
            if author in METADATA_EXEMPT_BOTS:
                continue
            commit_date = git("log", "-1", "--format=%cs", commit)
            row, errs = parse_pr_metadata(pr_obj, commit_date=commit_date, stack_kinds=stack_kinds)
            if errs:
                pr_errors[f"#{pr_num}"] = f"PR #{pr_num} metadata invalid: {errs[0]}"
            else:
                qid = f"q{q_idx}"
                q_idx += 1
                rows[qid] = row
                by_pr[f"#{pr_num}"] = qid
            labels = pr_obj.get("labels")
            if isinstance(labels, list) and PENDING_LABEL not in labels:
                suspicious.append(
                    f"PR #{pr_num} is in {short(checkpoint)}..{short(dev)} without label `{PENDING_LABEL}`"
                )
        for qid, row in list(rows.items()):
            if not qid.startswith("q") or row["Kind"] != "fork ops":
                continue
            for dep in cell_list(row["Depends on"]):
                if dep in by_pr and rows[by_pr[dep]]["Kind"] != "fork ops":
                    suspicious.append(
                        f"fork ops PR {row['PR']} depends on {dep}, which has Kind {rows[by_pr[dep]]['Kind']!r}"
                    )
        pending_labeled = prs_data.get("pending_labeled")
        if isinstance(pending_labeled, list):
            seen_int = {int(n) for n in seen_commit_prs}
            for num in pending_labeled:
                if int(num) not in seen_int:
                    suspicious.append(
                        f"PR #{num} has label `{PENDING_LABEL}` but is not in {short(checkpoint)}..{short(dev)}"
                    )

    first, new = {}, []  # first: row id -> the first commit that maps to it
    for commit in new_commits:
        title = subject(commit)
        files = git("diff", "--name-only", f"{commit}^", commit).splitlines()
        numbers = PR_IN_TITLE.findall(title)
        pr = f"#{numbers[-1]}" if numbers else None
        row_id = by_pr.get(pr)
        entry = {"commit": commit, "title": title, "pr": pr, "row": row_id,
                 "action": "unplaced", "into": None, "note": ""}
        quiet = "ledger-only" if files == [ledger] else "squash"
        if len(git("rev-list", "--parents", "-n", "1", commit).split()) > 2:
            entry["note"] = "a merge commit; dev takes squash merges only"
        elif row_id is None:
            entry["note"] = pr_errors.get(pr) or placing_hint(commit, title, files, old_base, ledger)
        elif rows[row_id]["Kind"] == "follow-up":
            names = cell_list(rows[row_id]["Depends on"])
            target = None
            if len(names) == 1 and names[0].startswith("#"):
                target = first.get(by_pr.get(names[0]))
            elif len(names) == 1 and cell_hashes(names[0]):
                target = next((c for c in stack if c.startswith(cell_hashes(names[0])[0])), None)
            if target:
                entry.update(action=quiet, into=target)
            else:
                entry["note"] = "its follow-up row does not name one known row in Depends on"
        elif row_id in first:
            entry.update(action=quiet, into=first[row_id])
        elif files == [ledger]:
            entry["note"] = "it changes only the ledger, and its row is not a follow-up"
        elif rows[row_id]["Kind"] not in KINDS:
            entry["note"] = f"its row's Kind is {rows[row_id]['Kind']!r}"
        else:
            first[row_id] = commit
            entry["action"] = "pick"
        new.append(entry)
    used = {entry["row"] for entry in new}
    for row_id, row in rows.items():
        if row_id.startswith("q") and row_id not in used:
            suspicious.append(f"the queue row for {row['PR']} ({row['Description']}) has no commit on dev")
    found = upstream_prs(old_base, new_base) if new_base != old_base else {}
    for entry in entries + new:
        row = rows.get(entry["row"] or "", {})
        numbers = [match.group(2) for match in map(UPSTREAM_LINK.fullmatch, cell_list(row.get("Upstream", "N/A"))) if match]
        own = entry.get("action", "pick") == "pick"
        entry["upstream_has"] = {n: found[n] for n in numbers if n in found} if own else {}
        entry["upstream_missing"] = [n for n in numbers if n not in found] if own else []
        entry["absorb"] = (None if not entry["upstream_has"] else
                           "partly" if entry["upstream_missing"] else "absorbed")
    plan = {"ledger": ledger, "branch": branch, "version": mark, "dev": dev, "checkpoint": checkpoint,
            "old_base": old_base, "old_base_name": old_name, "new_base": new_base, "new_base_name": new_name,
            "governance_changes": gov_changes,
            "rows": rows, "stack": entries, "new": new, "suspicious": suspicious}
    out = args.out or state_path("plan.json")
    with open(out, "w") as f:
        json.dump(plan, f, indent=2)
        f.write("\n")
    moves = "stays" if new_base == old_base else f"moves to {new_name} ({short(new_base)})"
    if branch != ledger_branch:
        print(f"Branch: {ledger_branch} -> {branch}")
    print(f"Base: {old_name} ({short(old_base)}), {moves}")
    print(f"Stack, {len(entries)} commits below {short(checkpoint)}:")
    for entry in entries:
        kind = rows[entry["row"]]["Kind"] if entry["row"] else "NO ROW"
        print(f"  {short(entry['commit'])}  {kind:<9} {entry['title']}")
    print(f"New, {len(new)} commits up to {short(dev)}:")
    for entry in new:
        what = entry["action"]
        if what == "pick":
            what = f"pick, {LAYERS[KINDS[rows[entry['row']]['Kind']]]}"
        elif entry["into"]:
            what = f"{what} into {short(entry['into'])}"
        print(f"  {short(entry['commit'])}  {entry['pr'] or '-':<6} {what:<28} {entry['title']}")
    unplaced = [entry for entry in new if entry["action"] == "unplaced"]
    for entry in unplaced:
        print(f"UNPLACED {short(entry['commit'])} {entry['title']}: {entry['note']}")
    for entry in entries + new:
        if entry["absorb"]:
            has = ", ".join(f"#{n} as {', '.join(c[:SHORT_LEN] for c in commits)}" for n, commits in entry["upstream_has"].items())
            missing = ", ".join(f"#{n}" for n in entry["upstream_missing"])
            label = "ABSORBED" if entry["absorb"] == "absorbed" else "PARTLY ABSORBED"
            print(f"{label} {short(entry['commit'])} {entry['title']}: the new base has upstream {has}"
                  + (f"; it does not have {missing}" if missing else ""))
    for line in suspicious:
        print(f"SUSPICIOUS {line}")
    for item in gov_changes:
        print(f"GOVERNANCE (acked): [{item['status']}] {item['path']} ({item['category']})")
    print(f"Plan written to {out}")
    if unplaced:
        print("Decide every unplaced commit in the plan file before you run regroup.")


def upstream_prs(old_base, new_base):
    """Maps upstream PR numbers to the commits between two bases that carry them.

    A number is taken from "(#N)" at the end of a commit title, which is
    how upstream's squash merges are titled, and from "Cherry-pick #N",
    which its release branches use for a backport of PR N.
    """
    found = {}
    for line in git("log", "--format=%H %s", f"{old_base}..{new_base}").splitlines():
        commit, _, title = line.partition(" ")
        for number in set(re.findall(r"\(#(\d+)\)\s*$", title)) | set(re.findall(r"Cherry-pick #(\d+)", title)):
            found.setdefault(number, []).append(commit)
    return found


def patch_lines(commit, path):
    """Returns the lines one commit adds to and removes from one file, without positions."""
    out = git("diff", "--no-color", "-U0", f"{commit}^", commit, "--", path)
    return [line for line in out.splitlines() if line[:1] in "+-" and not line.startswith(("+++", "---"))]


def compare_absorbed(commit, title, has, new_base):
    """Compares a fork commit with the upstream commits that absorbed it.

    Writes the full comparison next to the state file and returns
    (summary, path of that file). For each file the fork's commit changes,
    it says one of:

    - identical: the new base has exactly the fork's content.
    - same change: upstream's commits add and remove the same lines.
    - differs: both change the file, in different ways. The lines only
      one side has are listed.
    - only ours: upstream's commits do not touch it.

    It also counts how many of the lines the fork's commit added are in
    the new base's files, whichever upstream commit put them there. That
    is the quickest sign of whether upstream's version covers the fork's.

    Files under vendor/ are counted and not compared.
    """
    theirs = sorted({c for commits in has.values() for c in commits})
    their_files = {}
    for upstream in theirs:
        for path in git("diff", "--name-only", f"{upstream}^", upstream).splitlines():
            their_files.setdefault(path, []).append(upstream)
    ours = git("diff", "--name-only", f"{commit}^", commit).splitlines()
    vendored = [path for path in ours if path.startswith("vendor/")]
    groups = {"identical": [], "same change": [], "differs": [], "only ours": []}
    details, added_total, kept_total = [], 0, 0
    for path in ours:
        if path in vendored:
            continue
        mine = patch_lines(commit, path)
        added = [line[1:] for line in mine if line.startswith("+") and line[1:].strip()]
        there = set(git("show", f"{new_base}:{path}", check=False).splitlines())
        missing = [line for line in added if line not in there]
        added_total, kept_total = added_total + len(added), kept_total + len(added) - len(missing)
        other = [line for upstream in their_files.get(path, []) for line in patch_lines(upstream, path)]
        if blob(commit, path) == blob(new_base, path):
            groups["identical"].append(path)
            continue
        if path not in their_files:
            groups["only ours"].append(path)
        elif sorted(mine) == sorted(other):
            groups["same change"].append(path)
            continue
        else:
            groups["differs"].append(path)
        details += [f"### {path}", "",
                    f"The new base has {len(added) - len(missing)} of the {len(added)} lines the fork added to this file.", ""]
        if missing:
            details += ["Lines the fork added that the new base does not have:", "", "```", *missing[:80], "```", ""]
        if other:
            details += ["Only in upstream's:", "", "```diff", *[line for line in other if line not in mine][:40], "```", ""]
    only_theirs = sorted(path for path in their_files if path not in ours and not path.startswith("vendor/"))
    summary = (f"{len(ours) - len(vendored)} files: " + ", ".join(f"{len(paths)} {name}" for name, paths in groups.items())
               + f"; {len(only_theirs)} only in upstream's")
    summary += f". The new base has {kept_total} of the {added_total} lines the fork added"
    lines = [f"# {title}", "", f"The fork's commit `{commit[:SHORT_LEN]}` against upstream's "
             + ", ".join(f"#{n} (`{', '.join(c[:SHORT_LEN] for c in commits)}`)" for n, commits in has.items()) + ".", "",
             summary + (f". {len(vendored)} files under vendor/ were not compared." if vendored else "."), ""]
    for name, paths in list(groups.items()) + [("only in upstream's", only_theirs)]:
        if paths:
            lines += [f"## {name.capitalize()}", "", *[f"- `{path}`" for path in paths], ""]
    if details:
        lines += ["## Where the changes differ", "",
                  "Lines are shown without their position, at most 80 of the fork's and 40 of upstream's per file. "
                  "A line counts as in the new base when the new base's file has the same line anywhere.", ""] + details
    path = state_path(f"absorbed-{commit[:SHORT_LEN]}.md")
    with open(path, "w") as f:
        f.write("\n".join(lines) + "\n")
    named = groups["differs"] + groups["only ours"]
    if named:
        summary += ". Look at: " + ", ".join(f"`{p}`" for p in named[:5]) + (" and more" if len(named) > 5 else "")
    return summary, path


def plan_steps(plan):
    """Turns a plan into what regroup replays.

    Returns (steps, result). steps is the ordered list of commits to
    replay. result maps each commit that is not replayed to where it ends
    up: the commit a ledger-only change belongs to, or None for a drop.
    """
    rows = plan["rows"]
    everything = plan["stack"] + plan["new"]

    def layer(entry):
        row = rows.get(entry.get("row") or "")
        if not row or row.get("Kind") not in KINDS:
            sys.exit(f"{entry['commit'][:SHORT_LEN]} ({entry['title']}) needs a row whose Kind is one of "
                     f"{', '.join(KINDS)} before it can be placed")
        return KINDS[row["Kind"]]

    def find(name):
        matches = [e for e in everything if name and e["commit"].startswith(name)]
        return matches[0] if len(matches) == 1 else None

    def root(entry):
        """Follows "into" until it reaches a commit that is replayed on its own."""
        seen = set()
        while entry.get("action") in ("squash", "ledger-only"):
            target = find(entry.get("into"))
            if target is None or target["commit"] in seen:
                sys.exit(f"{entry['commit'][:SHORT_LEN]} ({entry['title']}): \"into\" has to name one commit "
                         "of the stack or one new pick")
            seen.add(entry["commit"])
            entry = target
        if entry.get("action") == "drop":
            sys.exit(f"{entry['commit'][:SHORT_LEN]} is dropped, so nothing can be squashed into it")
        return entry

    for entry in plan["new"]:
        if entry["action"] not in ACTIONS:
            sys.exit(f"{entry['commit'][:SHORT_LEN]} ({entry['title']}) is {entry['action']!r}; "
                     f"set its action to one of {', '.join(ACTIONS)} in the plan file")
    picks = ([dict(entry, strip=False) for entry in plan["stack"]]
             + [dict(entry, strip=True) for entry in plan["new"] if entry["action"] == "pick"])
    followers, result = {}, {}
    for entry in plan["new"]:
        if entry["action"] == "squash":
            followers.setdefault(root(entry)["commit"], []).append(entry)
        elif entry["action"] == "ledger-only":
            result[entry["commit"]] = root(entry)["commit"] if entry.get("into") else None
        elif entry["action"] == "drop":
            result[entry["commit"]] = None
    steps = []
    for pick in sorted(picks, key=layer):  # a stable sort: merge order inside a layer
        steps.append({"commit": pick["commit"], "title": pick["title"], "mode": "pick", "strip": pick["strip"]})
        for entry in followers.get(pick["commit"], []):
            steps.append({"commit": entry["commit"], "title": entry["title"], "mode": "squash",
                          "strip": True, "into": pick["commit"]})
    return steps, result


def restore_ledger(ledger):
    """Puts the ledger back to what HEAD has, in the index and the work tree.

    This is how a replayed commit loses its ledger change. It also settles
    a conflict on the ledger, which is common: two PRs add their rows at
    the same place.
    """
    if git_ok("cat-file", "-e", f"HEAD:{ledger}"):
        git("checkout", "-q", "HEAD", "--", ledger)
    else:
        git("rm", "-q", "-f", "--cached", "--ignore-unmatch", "--", ledger)
        if os.path.exists(ledger):
            os.remove(ledger)


def replay(state, phase, resume):
    """Replays the steps of one phase, one commit at a time.

    Each step is a `git cherry-pick -n`, then a commit that reuses the
    original message, author, and author date. Working one commit at a
    time is what lets a step lose its ledger change, be squashed into the
    commit before it, or be dropped when it comes out empty.

    On a conflict it records the commit and its files, saves the state,
    and exits with status 2. Called again with resume set, it takes the
    index as the resolution and goes on.
    """
    run, ledger = state[phase], state["plan"]["ledger"]
    script = f"python3 {sys.argv[0]} {phase}"
    while run["next"] < len(run["steps"]):
        step = run["steps"][run["next"]]
        commit, title = step["commit"], step["title"]
        if not resume and step.get("absorb") in ("absorbed", "drop"):
            # Planned: this commit is not replayed on the new base.
            run["map"][commit] = None
            if step["absorb"] == "absorbed":
                summary, path = compare_absorbed(commit, title, step["has"], state["plan"]["new_base"])
                state["events"].append({"phase": phase, "what": "absorbed", "commit": commit, "title": title,
                                        "has": step["has"], "summary": summary, "file": path})
                print(f"ABSORBED {commit[:SHORT_LEN]} ({title}): not replayed. {summary}")
                print(f"  comparison: {path}")
            else:
                state["events"].append({"phase": phase, "what": "dropped", "commit": commit, "title": title,
                                        "reason": step.get("reason")})
                print(f"DROPPED BY DECISION {commit[:SHORT_LEN]} ({title}): {step.get('reason') or 'no reason given'}")
            run["next"] += 1
            save_state(state)
            continue
        has = ", ".join(f"#{n} ({', '.join(c[:SHORT_LEN] for c in commits)})" for n, commits in (step.get("has") or {}).items())
        if resume:
            resume = False
            if unmerged():
                sys.exit("still in conflict: " + ", ".join(unmerged())
                         + "\nResolve each file and `git add` it, then run --continue again.")
            if not git_ok("diff", "--quiet"):
                sys.exit("there are changes that are not staged; `git add` them or discard them, "
                         "then run --continue again")
        else:
            res = subprocess.run(["git", "cherry-pick", "-n", commit], capture_output=True, text=True)
            before = unmerged()
            if res.returncode != 0 and not before:
                sys.exit(f"git cherry-pick -n {commit} failed:\n{res.stderr.strip()}")
            if step["strip"]:
                restore_ledger(ledger)
            files = unmerged()
            if files:
                state["events"].append({"phase": phase, "what": "conflict", "commit": commit,
                                        "title": title, "files": files, "has": step.get("has") or {}})
                run["stopped"] = True
                save_state(state)
                print(f"CONFLICT in {phase} while replaying {commit[:SHORT_LEN]} ({title})")
                for path in files:
                    print(f"  {path}")
                if has:
                    print(f"The new base already has upstream {has}. Take upstream's version of what those cover,")
                    print("and keep only what the fork still adds.")
                print("Resolve each file and `git add` it. Do not commit.")
                print(f"Then run: {script} --continue")
                if phase == "rebase":
                    print("Never drop a change upstream did not merge to get past a conflict. If the maintainer")
                    print(f"decided to drop it: {script} --drop \"their reason\"")
                print(f"To give up and go back: {script} --abort")
                sys.exit(2)
        was_stopped, run["stopped"] = run.get("stopped"), False
        staged = not git_ok("diff", "--cached", "--quiet")
        if step["mode"] == "squash":
            head = git("rev-parse", "HEAD")
            if staged:
                with tempfile.NamedTemporaryFile("w", suffix=".msg", delete=False) as msg:
                    msg.write(git("log", "-1", "--format=%B").rstrip() + f"\n\nAlso includes: {title}\n")
                git("commit", "-q", "--amend", "-F", msg.name)
                os.remove(msg.name)
            new = git("rev-parse", "HEAD")
            for old, value in run["map"].items():
                if value == head:
                    run["map"][old] = new
            run["map"][commit] = new
            state["events"].append({"phase": phase, "what": "squash", "commit": commit, "title": title,
                                    "into": step["into"], "empty": not staged})
        elif staged:
            git("commit", "-q", "-C", commit)
            run["map"][commit] = git("rev-parse", "HEAD")
        else:
            run["map"][commit] = None
            if was_stopped and run.get("drop_reason"):
                reason = run.pop("drop_reason")
                state["events"].append({"phase": phase, "what": "dropped", "commit": commit, "title": title,
                                        "reason": reason, "after_conflict": True})
                print(f"DROPPED BY DECISION {commit[:SHORT_LEN]} ({title}): {reason}")
            else:
                why = ("empty once its conflict was resolved" if was_stopped
                       else "empty on the new base" if phase == "rebase"
                       else "empty once its ledger change was removed")
                state["events"].append({"phase": phase, "what": "empty", "commit": commit, "title": title, "why": why})
                print(f"DROPPED {commit[:SHORT_LEN]} ({title}): {why}")
        run["next"] += 1
        save_state(state)
    run["tip"] = git("rev-parse", "HEAD")
    save_state(state)


def cmd_regroup(args):
    """Sorts the new commits into the stack, on the old base.

    It builds a new local branch that holds the stack and the new commits
    in layer order, without moving the base. The files must come out the
    same as on dev: sorting commits is not allowed to change the code.

    How it runs:

    1. Reads the plan file and refuses to start while a commit is
       unplaced, or the work tree is not clean.
    2. Puts the commits in order: fork ops, features, dependency
       overrides. Inside a layer the stack's commits come first, then the
       new picks in merge order. A squash comes right after its target.
    3. Leaves the leading commits that do not change where they are, and
       starts the new branch on the last of them. With nothing new, that
       is the whole stack, and nothing is replayed.
    4. Replays the rest one commit at a time. A new commit loses its
       ledger change: its row waits in the Checkpoint Queue, and seal
       writes the ledger. A squash is folded into the commit before it,
       which gets an "Also includes:" line with the folded commit's title.
    5. On a conflict it stops. Resolve the files, `git add` them, and run
       regroup --continue. regroup --abort deletes the new branch and
       goes back to where you were.
    6. Compares the result with the dev ref. Every file except the ledger
       has to be identical. If not, it lists the files and exits with
       status 1.

    Quirks:

    - A conflict here can only come from the fork's own commits. If a
      squash conflicts with a later commit, abort, turn the squash into a
      pick with its own row in the plan, and run regroup again.
    - The old checkpoint commit is not replayed. It holds only the ledger,
      and seal writes a new one.
    - Commits are made with your git settings. If commits are signed and
      the key is not at hand, set commit.gpgsign to false for the run;
      the maintainer signs again before the push, and stamp fixes the
      hashes in the ledger.
    - The stack's own commits keep their ledger change. Today only the
      first commit has one: it creates the file.
    """
    if args.abort:
        state = load_state()
        git("reset", "-q", "--hard")
        git("checkout", "-q", state["return_to"])
        git("branch", "-q", "-D", state["branch"])
        os.remove(state_path("state.json"))
        print(f"deleted {state['branch']} and went back to {state['return_to']}")
        return
    if args.resume:
        state = load_state()
        if not state["regroup"].get("stopped"):
            sys.exit("regroup is not stopped on a conflict")
    else:
        with open(args.plan or state_path("plan.json")) as f:
            plan = json.load(f)
        steps, result = plan_steps(plan)
        if git("status", "--porcelain", "--untracked-files=no"):
            sys.exit("the work tree is not clean")
        branch = args.branch or f"sync/preview-{datetime.date.today().isoformat()}"
        if git_ok("rev-parse", "--verify", "-q", f"refs/heads/{branch}"):
            sys.exit(f"the branch {branch} exists already; pass another name with --branch")
        kept = 0
        stack = [entry["commit"] for entry in plan["stack"]]
        while (kept < len(steps) and kept < len(stack) and steps[kept]["mode"] == "pick"
               and steps[kept]["commit"] == stack[kept]):
            kept += 1
        # A squash right after the last kept commit amends it, which is fine.
        start = stack[kept - 1] if kept else plan["old_base"]
        events = [{"phase": "regroup", "what": entry["action"], "commit": entry["commit"], "title": entry["title"]}
                  for entry in plan["new"] if entry["action"] in ("drop", "ledger-only")]
        state = {"plan": plan, "branch": branch, "events": events, "later": result,
                 "return_to": git("symbolic-ref", "-q", "--short", "HEAD", check=False) or git("rev-parse", "HEAD"),
                 "regroup": {"steps": steps, "next": kept, "stopped": False,
                             "map": {commit: commit for commit in stack[:kept]}}}
        git("checkout", "-q", "-b", branch, start)
        save_state(state)
    replay(state, "regroup", args.resume)
    run, plan = state["regroup"], state["plan"]
    for commit, target in state["later"].items():
        run["map"][commit] = run["map"].get(target) if target else None
    prior_reports = set(checkpoint_reports(plan["checkpoint"], plan["ledger"]))
    differ = [path for path in git("diff", "--name-only", plan["dev"], "HEAD").splitlines()
              if path != plan["ledger"] and path not in prior_reports]
    state["tree_check"] = ("identical except the ledger" if not differ
                           else f"{len(differ)} files differ: " + ", ".join(differ[:10]))
    save_state(state)
    print(f"{state['branch']} is at {short('HEAD')}: "
          f"{len(git('rev-list', plan['old_base'] + '..HEAD').splitlines())} commits on the old base")
    if differ:
        print("FAIL the result is not the same as dev. These files differ:")
        for path in differ:
            print(f"  {path}")
        print("Find the mistake in the plan or in a conflict you resolved. Do not add a commit to cover it.")
        sys.exit(1)
    print("every file except the ledger is the same as on dev")
    print("Next: check --fork-ops, then " + ("rebase" if plan["new_base"] != plan["old_base"] else "report"))


def cmd_rebase(args):
    """Moves the regrouped stack onto the new base.

    Run it after regroup, and only when the plan names a new base.

    How it runs:

    1. Moves the preview branch to the new base and replays the stack on
       it, one commit at a time, oldest first.
    2. A commit the plan marks "absorbed" is not replayed. Upstream merged
       it, so the new base has it in upstream's shape. rebase compares
       the fork's commit with upstream's commits and saves that next to
       the state file: which files only one side changes, and where both
       change a file differently. You read it and say whether upstream's
       version covers what the fork's did. The maintainer confirms.
    3. A commit that comes out empty is dropped and recorded as "empty on
       the new base": the new base has the very same change. So is one
       that is empty after you resolved its conflict in upstream's favor;
       the report asks you to confirm that the new base has all of it.
    4. On a conflict it stops and records the commit and its files. For a
       commit the plan marks "partly", it names the upstream PRs the new
       base already has. Resolve the files, `git add` them, and run
       rebase --continue. rebase --abort puts the branch back where
       regroup left it.
    5. rebase --drop "reason" drops the commit it stopped on. That is a
       decision, not a way past a conflict: use it only with the
       maintainer's reason, which goes into the report.
    6. Runs the checks of verify-rebase on the result. The files of
       commits that were left out are not compared.
    7. Saves `git range-diff` of the old stack against the new one next to
       the state file.

    Quirks:

    - A conflict here comes from upstream. Re-apply the fork's edit to
      upstream's new code, and never drop an upstream fix to make the
      conflict go away.
    - A REVIEW line is a file that upstream changed between the bases and
      the fork changes too. The merge may have been clean, and clean does
      not mean correct.
    - A change upstream merged does not come out empty. It conflicts,
      because upstream's code moved on. That is why absorbed commits are
      planned, and why a conflict is never a reason to drop a commit.
    - A clean replay can still break the build, when upstream changed an
      API that the fork's own files call. Those files are not in the
      REVIEW lines. Run check after this step.
    - A FAIL line does not stop seal. Explain each one in the report, or
      fix the replay.
    - vendor/ is replayed like any other directory. After a conflict in
      go.mod, regenerate vendor/ with the Go tools and amend the commit
      that owns the dependency; do not merge vendor/ by hand.
    """
    state = load_state()
    plan = state["plan"]
    if args.abort:
        if "rebase" not in state:
            sys.exit("no rebase in progress")
        git("reset", "-q", "--hard")
        git("checkout", "-q", "-B", state["branch"], state["regroup"]["tip"])
        state["events"] = [event for event in state["events"] if event["phase"] != "rebase"]
        del state["rebase"]
        state.pop("seal", None)
        save_state(state)
        print(f"{state['branch']} is back at {short('HEAD')}, where regroup left it")
        return
    if args.drop is not None:
        if not state.get("rebase", {}).get("stopped"):
            sys.exit("rebase is not stopped on a conflict, so there is nothing to drop")
        if not args.drop.strip():
            sys.exit("--drop needs the maintainer's reason")
        git("reset", "-q", "--hard")
        state["rebase"]["drop_reason"] = args.drop.strip()
        args.resume = True
    if args.resume:
        if not state.get("rebase", {}).get("stopped"):
            sys.exit("rebase is not stopped on a conflict")
    else:
        if "tip" not in state["regroup"] or not state.get("tree_check", "").startswith("identical"):
            sys.exit("regroup has not finished cleanly")
        if "rebase" in state:
            sys.exit("rebase ran already; use --continue or --abort")
        if plan["new_base"] == plan["old_base"]:
            sys.exit("the base does not move in this plan; go on to report")
        if git("rev-parse", "HEAD") != state["regroup"]["tip"] or git("status", "--porcelain", "--untracked-files=no"):
            sys.exit(f"check out {state['branch']} as regroup left it, with a clean work tree")
        commits = git("rev-list", "--reverse", f"{plan['old_base']}..HEAD").splitlines()
        back = sources_of(state)
        steps = []
        for commit in commits:
            main = (back.get(commit) or [{}])[0]
            absorb = main.get("absorb")
            if absorb not in (None, "absorbed", "partly", "drop"):
                sys.exit(f"{commit[:SHORT_LEN]}: \"absorb\" is {absorb!r}; use null, \"absorbed\", \"partly\", or \"drop\"")
            if absorb == "absorbed" and not main.get("upstream_has"):
                sys.exit(f"{commit[:SHORT_LEN]} ({subject(commit)}) is marked absorbed, and \"upstream_has\" names no upstream commit")
            if absorb == "drop" and not (main.get("reason") or "").strip():
                sys.exit(f"{commit[:SHORT_LEN]} ({subject(commit)}) is marked drop; give the maintainer's \"reason\" in the plan")
            steps.append({"commit": commit, "title": subject(commit), "mode": "pick", "strip": False,
                          "absorb": absorb, "has": main.get("upstream_has") or {}, "reason": main.get("reason")})
        state["rebase"] = {"next": 0, "stopped": False, "map": {}, "steps": steps}
        git("checkout", "-q", "-B", state["branch"], plan["new_base"])
        save_state(state)
    replay(state, "rebase", args.resume)
    run = state["rebase"]
    gone = set()
    for commit, new in run["map"].items():
        if new is None:
            gone.update(git("diff", "--name-only", f"{commit}^", commit).splitlines())
    summary, review, failures = compare_rebase(
        plan["old_base"], state["regroup"]["tip"], plan["new_base"], "HEAD", gone, [])
    run["review"], run["failures"] = review, failures
    range_diff = git("range-diff", f"{plan['old_base']}..{state['regroup']['tip']}",
                     f"{plan['new_base']}..HEAD", check=False)
    with open(state_path("range-diff.txt"), "w") as f:
        f.write(range_diff + "\n")
    save_state(state)
    print(f"{state['branch']} is at {short('HEAD')}: "
          f"{len(git('rev-list', plan['new_base'] + '..HEAD').splitlines())} commits on {plan['new_base_name']}")
    for line in summary[:1]:
        print(line)
    if gone:
        print(f"{len(gone)} files of dropped commits were left out of the comparison")
    for path in review:
        print(f"REVIEW (upstream differs between the bases): {path}")
    for line in failures:
        print(f"FAIL {line}")
    print(f"range-diff saved to {state_path('range-diff.txt')}")
    print("Next: check, then report")
    sys.exit(1 if failures else 0)


def final_commits(state):
    """Maps every commit of the plan to the commit it became, or to None."""
    first = state["regroup"]["map"]
    second = state.get("rebase", {}).get("map")
    final = {}
    for entry in state["plan"]["stack"] + state["plan"]["new"]:
        commit = first.get(entry["commit"])
        final[entry["commit"]] = second.get(commit) if (second is not None and commit) else commit
    return final


def with_prs(notes, prs):
    """Returns Notes with these fork PRs cited at its start."""
    match = PRS_NOTE.match(notes)
    listed = match.group(1).split(", ") if match else []
    rest = notes[match.end():] if match else notes
    for pr in prs:
        if pr not in listed:
            listed.append(pr)
    return f"{'PR' if len(listed) == 1 else 'PRs'}: {', '.join(listed)}. {rest}".strip()


def sources_of(state):
    """Maps each commit regroup made to the plan entries it came from, its own entry first."""
    entry_of = {entry["commit"]: entry for entry in state["plan"]["stack"] + state["plan"]["new"]}
    back = {}
    for old, new in state["regroup"]["map"].items():
        if new and old in entry_of:
            back.setdefault(new, []).append(entry_of[old])
    for entries in back.values():
        entries.sort(key=lambda entry: entry.get("action", "pick") != "pick")
    return back


def fork_prs(row, entry):
    """Lists the fork PRs of a change: from its row's Notes, its PR cell, or its commit title."""
    listed = PRS_NOTE.match(row.get("Notes", ""))
    if listed:
        return listed.group(1).split(", ")
    prs = [pr for pr in cell_list(row.get("PR", "N/A")) if PR_ITEM.fullmatch(pr)]
    if prs or entry.get("pr"):
        return prs or [entry["pr"]]
    # A stack commit's title carries its fork PR, unless that number is the upstream PR's own.
    theirs = {match.group(2) for match in map(UPSTREAM_LINK.fullmatch, cell_list(row.get("Upstream", "N/A"))) if match}
    in_title = [number for number in PR_IN_TITLE.findall(entry.get("title", "")) if number not in theirs]
    return [f"#{in_title[-1]}"] if in_title and row else []


def row_items(row, entry, has=None):
    """Names a change for a Checkpoints cell: its upstream PR links, or else its fork PR numbers."""
    links = [part for part in cell_list(row.get("Upstream", "N/A")) if UPSTREAM_LINK.fullmatch(part)]
    if not links and has:
        links = [pr_link(number) for number in has]
    return links or fork_prs(row, entry)


def outcomes(state):
    """Sorts what the run recorded into absorbed, dropped, and conflicts.

    Each item is the recorded event, plus the plan entry and the ledger
    row of the change it is about.
    """
    rows, back = state["plan"]["rows"], sources_of(state)
    entry_of = {entry["commit"]: entry for entry in state["plan"]["stack"] + state["plan"]["new"]}
    result = {"absorbed": [], "dropped": [], "conflicts": []}
    for event in state["events"]:
        if event["phase"] == "rebase":
            entries = back.get(event["commit"], [])
        else:
            entries = [entry_of[event["commit"]]] if event["commit"] in entry_of else []
        main = entries[0] if entries else {}
        row = rows.get(main.get("row") or "", {})
        item = dict(event, row=row, entry=main, items=row_items(row, main, event.get("has") or main.get("upstream_has")))
        if event["what"] == "absorbed" or (event["what"] == "empty" and event["phase"] == "rebase"):
            result["absorbed"].append(item)
        elif event["what"] in ("empty", "drop", "dropped"):
            result["dropped"].append(item)
        elif event["what"] == "conflict":
            result["conflicts"].append(item)
    return result


def items_cell(changes):
    """Writes the Absorbed or Dropped cell of a Checkpoints row."""
    items, unnamed = [], 0
    for change in changes:
        if change["items"]:
            items += [item for item in change["items"] if item not in items]
        else:
            unnamed += 1
    more = unnamed + max(0, len(items) - MAX_ITEMS)
    return ", ".join(items[:MAX_ITEMS] + ([f"and {more} more"] if more else [])) or "N/A"


def set_table(text, name, columns, body_lines, note_lines):
    """Returns the ledger text with one section's table and numbered notes replaced."""
    old = section_body(text, name)
    lead = []
    for line in old.splitlines():
        if line.startswith("|"):
            break
        lead.append(line)
    trail = [line for line in old.splitlines()[len(lead):]
             if line.strip() and not line.startswith("|") and not re.match(r"- \[\d+\]: ", line)]
    new = lead + ["| " + " | ".join(columns) + " |", "| " + " | ".join([":---"] * len(columns)) + " |"] + body_lines
    for part in (note_lines, trail):
        if part:
            new += [""] + part
    return text.replace(f"## {name}\n{old}", f"## {name}\n" + "\n".join(new) + "\n\n", 1)


def project(state, date):
    """Works out what the checkpoint ends with, and writes nothing.

    Returns the new text of the ledger, the rows of the new Divergences
    with their commits, and where the report goes. report and seal both
    use it, so that the report and the ledger say the same thing.
    """
    plan = state["plan"]
    ledger, rows, new_base = plan["ledger"], plan["rows"], plan["new_base"]
    moved = new_base != plan["old_base"]
    run = state.get("rebase") if moved else state["regroup"]
    if not run or "tip" not in run:
        sys.exit("run rebase first: the plan moves the base" if moved else "regroup has not finished")
    replace = subject("HEAD").startswith(CHECKPOINT_SUBJECT)
    tip = git("rev-parse", "HEAD^" if replace else "HEAD")
    actual = git("rev-list", "--reverse", f"{new_base}..{tip}").splitlines()
    recorded = git("rev-list", "--reverse", f"{new_base}..{run['tip']}").splitlines()
    if actual != recorded and [subject(c) for c in actual] != [subject(c) for c in recorded]:
        sys.exit("the stack is not the one regroup and rebase left: the commits or their titles differ")
    now = dict(zip(recorded, actual))
    final = {commit: now.get(new) for commit, new in final_commits(state).items()}
    origins = {}
    for entry in plan["stack"] + plan["new"]:
        if final[entry["commit"]]:
            origins.setdefault(final[entry["commit"]], []).append(entry)
    out, unapplied, lost = [], [], []
    for commit in actual:
        entries = origins.get(commit, [])
        main = next((e for e in entries if e.get("row") and e.get("action", "pick") == "pick"), None)
        if main is None:
            sys.exit(f"{short(commit)} ({subject(commit)}) has no row; give its commit a row in the plan")
        row_id = main["row"]
        if out and out[-1]["id"] == row_id:
            out[-1]["commits"].append(commit)
        elif any(item["id"] == row_id for item in out):
            sys.exit(f"the commits of one row are not next to each other: {rows[row_id]['Description']}")
        else:
            out.append({"id": row_id, "row": dict(rows[row_id]), "commits": [commit], "initial": main["commit"],
                        "prs": [], "new": "action" in main, "absorb": main.get("absorb"),
                        "has": main.get("upstream_has") or {},
                        "title_pr": main.get("pr") or (PR_IN_TITLE.findall(main["title"]) or [None])[-1]})
        item = out[-1]
        for entry in entries:
            if entry is main or "action" not in entry:
                continue
            if entry.get("pr"):
                item["prs"].append(entry["pr"])
            extra = rows.get(entry.get("row") or "")
            if extra and extra.get("Kind") == "follow-up":
                links = [link for link in cell_list(extra["Upstream"]) if link not in cell_list(item["row"]["Upstream"])]
                if links:
                    item["row"]["Upstream"] = ", ".join(cell_list(item["row"]["Upstream"]) + links)
                elif entry["action"] == "ledger-only":
                    unapplied.append({"pr": entry.get("pr"), "onto": commit, "description": extra["Description"],
                                      "notes": extra["Notes"]})
    place = {}  # how another row may name this one -> its first commit now
    for item in out:
        for name in cell_hashes(item["row"].get("Commit(s)", "")) or []:
            place[name] = item["commits"][0]
        for pr in cell_list(item["row"].get("PR", "N/A")):
            place[pr] = item["commits"][0]
    text = git("show", f"{plan['dev']}:{ledger}") + "\n"
    url = re.search(r"\]\((https://[^)\s]*/commit/)[0-9a-f]+\)", text)
    url = url.group(1) if url else COMMIT_URL
    marks, notes, lines = {}, [], []

    def renumber(row_id, cell, footnotes):
        def swap(match):
            key = (row_id[0], match.group(1))
            if key not in marks:
                notes.append(footnotes.get(match.group(1), ""))
                marks[key] = len(notes)
            return f"[{marks[key]}]"
        return FOOTNOTE.sub(swap, cell)

    for item in out:
        row = item["row"]
        depends = []
        for part in cell_list(row["Depends on"]):
            name = (cell_hashes(part) or [part])[0]
            if name in place:
                depends.append(f"`{short(place[name])}`")
            else:
                lost.append({"row": row["Description"], "dependency": name})
        cells = [", ".join(f"[`{short(c)}`]({url}{c})" for c in item["commits"]), row["Description"], row["Kind"],
                 row["Added Date"], row["Upstream"], ", ".join(depends) or "N/A", row["Maintainer"], row["Notes"]]
        cells = [renumber(item["id"], cell, row["footnotes"]) for cell in cells]
        if item["prs"]:
            first = [f"#{item['title_pr'].lstrip('#')}"] if item["title_pr"] and not PRS_NOTE.match(cells[7]) else []
            cells[7] = with_prs(cells[7], first + item["prs"])
            if len(shown(cells[7])) > MAX_SHOWN["Notes"]:
                # Too long for the cell now: the text moves to a numbered note.
                match = PRS_NOTE.match(cells[7])
                rest = cells[7][match.end():]
                notes.append(FOOTNOTE.sub("", rest).strip())
                cells[7] = " ".join([match.group(0).strip()] + [f"[{mark}]" for mark in FOOTNOTE.findall(rest)]
                                    + [f"[{len(notes)}]"])
            item["row"]["Notes"] = cells[7]
        lines.append("| " + " | ".join(cells) + " |")
    stack_notes = [f"- [{n}]: {note}" for n, note in enumerate(notes, 1)]
    text = set_table(text, STACK_TABLE, STACK_COLUMNS, lines, stack_notes)
    if PENDING_TABLE in ledger_tables(text):
        text = set_table(text, PENDING_TABLE, PENDING_COLUMNS, [], [])
    base = section_body(text, "Base")
    kind = f"moved from {plan['old_base_name']}" if moved else "same base"
    new_base_text = re.sub(r"(?m)^(\W*Branch[:*\s]+).*$", lambda m: f"{m.group(1)}`{plan['branch']}`", base)
    new_base_text = re.sub(r"(?m)^(\W*Upstream base\W+).*$",
                           lambda m: f"{m.group(1)}{plan['new_base_name']} ({commit_link(new_base, url)})", new_base_text)
    new_base_text = re.sub(r"(?m)^(\W*Last checkpoint\W+).*$", lambda m: f"{m.group(1)}{date}, {kind}.", new_base_text)
    if new_base_text == base and moved:
        sys.exit("could not update the ledger's Base section; it needs 'Upstream base' and 'Last checkpoint' lines")
    text = text.replace(f"## Base\n{base}", f"## Base\n{new_base_text}", 1)
    done = outcomes(state)
    link = f"{REPORT_DIR}/{date}-{plan['branch']}.md"
    bases = f"{plan['old_base_name']} to {plan['new_base_name']}" if moved else plan["new_base_name"]
    log_row = (f"| {date} | {bases} | {items_cell(done['absorbed'])} | {items_cell(done['dropped'])} | "
               f"[report]({link}) |")
    if section_body(text, CHECKPOINTS_TABLE) is None:
        section = (f"## {CHECKPOINTS_TABLE}\n\n| " + " | ".join(CHECKPOINT_COLUMNS) + " |\n| "
                   + " | ".join([":---"] * len(CHECKPOINT_COLUMNS)) + " |\n\n")
        text = text.replace("## Glossary\n", section + "## Glossary\n", 1) if "\n## Glossary\n" in text else text + "\n" + section
    kept = [line for line in section_body(text, CHECKPOINTS_TABLE).splitlines() if line.startswith("|")][2:]
    text = set_table(text, CHECKPOINTS_TABLE, CHECKPOINT_COLUMNS,
                     [log_row] + [line for line in kept if f"]({link})" not in line], [])
    return {"text": text.rstrip("\n") + "\n", "out": out, "actual": actual, "replace": replace, "now": now, "final": final,
            "unapplied": unapplied, "lost": lost, "done": done, "moved": moved,
            "stack_lines": lines, "stack_notes": stack_notes, "commit_url": url,
            "report": os.path.join(os.path.dirname(ledger), link)}


def cmd_check(args):
    """Runs a build command on the stack, and finds the commit that breaks it.

    A commit can replay without a conflict and still be broken: upstream
    changed something the fork's code calls. Nothing but a build finds
    that. Run check after rebase, and with --fork-ops after regroup.

    How it runs:

    1. Takes the stack as it is now: the commits between the base and
       HEAD, without the checkpoint commit.
    2. With --fork-ops, stops at the last fork ops commit, so that no
       feature is applied. A failure there means a fork ops commit
       depends on a feature.
    3. Checks out the last of those commits in a temporary work tree and
       runs the command there. Your own work tree is not touched.
    4. If the command fails, searches for the first commit at which it
       fails, by halves, and records that commit, its title, and the end
       of the command's output. The whole output goes next to the state
       file.
    5. Exits with status 1 when the command failed.

    Quirks:

    - The default command is `go build ./...`. Pass another with
      --command; it runs through the shell, with your environment.
    - The search by halves assumes that once the stack is broken it stays
      broken. The upstream base itself is not checked.
    - It records every run. After you fix the commit it named, run check
      again: the report shows both the failure and the run that passed.
    - It fixes nothing. You amend the commit that owns the code, and the
      report lists the break under its own heading.
    - A full build is slow. Skipping check is allowed for a dry run; say
      so in the report.
    """
    state = load_state()
    plan, rows = state["plan"], state["plan"]["rows"]
    base = plan["new_base"] if "tip" in state.get("rebase", {}) else plan["old_base"]
    commits = [commit for commit in git("rev-list", "--reverse", f"{base}..HEAD").splitlines()
               if not subject(commit).startswith(CHECKPOINT_SUBJECT)]
    if args.fork_ops:
        final = final_commits(state)
        ops = {final[entry["commit"]] for entry in plan["stack"] + plan["new"]
               if final.get(entry["commit"]) and rows.get(entry.get("row") or "", {}).get("Kind") == "fork ops"}
        last = max((index for index, commit in enumerate(commits) if commit in ops), default=None)
        if last is None:
            sys.exit("cannot tell which commits are fork ops here; run check --fork-ops right after regroup")
        commits = commits[:last + 1]
    if not commits:
        sys.exit("there are no commits to check")
    tree = tempfile.mkdtemp(prefix="fork-check-")
    git("worktree", "add", "-q", "--detach", tree, commits[-1])

    def run_at(commit):
        git("checkout", "-q", "--detach", commit, cwd=tree)
        res = subprocess.run(args.command, shell=True, cwd=tree, capture_output=True, text=True)
        return res.returncode == 0, res.stdout + res.stderr

    try:
        ok, output = run_at(commits[-1])
        first = None
        if not ok:
            low, high = 0, len(commits) - 1  # commits[high] fails
            while low < high:
                middle = (low + high) // 2
                good, seen = run_at(commits[middle])
                if good:
                    low = middle + 1
                else:
                    high, output = middle, seen
            first = commits[high]
    finally:
        git("worktree", "remove", "--force", tree)
    with open(state_path("check.log"), "w") as f:
        f.write(output)
    where = "the last fork ops commit" if args.fork_ops else "the whole stack"
    state.setdefault("checks", []).append({
        "where": where, "command": args.command, "ok": ok, "tip": commits[-1], "first_bad": first,
        "title": subject(first) if first else None, "output": output.strip().splitlines()[-12:]})
    save_state(state)
    if ok:
        print(f"check passed at {short(commits[-1])} ({where}): {args.command}")
        return
    print(f"CHECK FAILED ({where}): {args.command}")
    print(f"The first commit that fails is {short(first)} ({subject(first)})")
    for line in output.strip().splitlines()[-12:]:
        print(f"  {line}")
    print(f"Whole output: {state_path('check.log')}")
    print("Fix the commit that owns the code and amend it, then run check again.")
    sys.exit(1)


def cmd_report(args):
    """Writes the draft of the checkpoint report from _fork/checkpoints/TEMPLATE.md.

    Run it before seal. The report goes to _fork/checkpoints/, named by
    date and branch, for example 2026-12-18-substrate-1.1.md. Keep it
    rigid and terse (an audit record, not a conversation log). Fill in
    each **FILL IN**, put longer detail under Additional Notes with a
    link, and never assert the maintainer confirmed an item until they
    have. seal then commits the report together with the ledger.

    The sections (defined in _fork/checkpoints/TEMPLATE.md):

    1. Header: Reason, Maintainer, Base (8-char linked hashes),
       and Preview branch with stack tip link.
    2. Validation: tree diff vs dev after sorting, verify-rebase, build
       check, and Tests.
    3. Absorbed by upstream: table (Change, Previous fork commit, Changes
       in upstream, Final verdict).
    4. Dropped by decision: table (Change, Previous fork commit, Reason).
    5. Carried Over: table covering every commit in Active stack in order
       (Change, Previous fork commit, Commit, Maintainer, Action needed,
       Validation).
    6. API Changes: table of state, schema, and API divergences vs the new
       base (Type, Summary, Target, Origin, Final verdict), sorted breaking ->
       addition -> trivial. Unchanged addition verdicts carry forward from the
       previous checkpoint report; new and breaking items get **FILL IN**.
    7. Active stack: verbatim snapshot of the ledger's Divergences table.
    8. Additional Notes: free-form notes, helper flags, and overflow
       detail linked from above.

    Quirks:

    - Reads _fork/checkpoints/TEMPLATE.md relative to this script so the
      template and generated draft cannot drift apart.
    - Commit hashes in reports are formatted as [`<8-char>`](<url><full>)
      so GitHub blob view renders them as clickable links.
    - Refuses to write over an existing report; pass --overwrite to
      regenerate it and discard prior edits.
    - The date is fixed here, and seal uses the same one.
    - After the checkpoint commit exists, edit the report in place and
      amend that commit. No hash below it changes.
    """
    state = load_state()
    plan = state["plan"]
    date = args.date or state.get("date") or datetime.date.today().isoformat()
    p = project(state, date)
    path, done, moved = p["report"], p["done"], p["moved"]
    if os.path.exists(path) and not args.overwrite:
        sys.exit(f"{path} exists. Edit it in place, or pass --overwrite to write it again and lose your edits.")
    flags = check_ledger(p["text"], plan["ledger"], tidy=True)[1]

    def clink(commit):
        return commit_link(commit, p["commit_url"])

    def fmt_has(found):
        return ", ".join(f"{pr_link(n)} ({', '.join(clink(c) for c in commits)})" for n, commits in found.items())

    def fmt_label(desc, row, entry, upstream_has=None, extra_prs=()):
        if upstream_has:
            refs = [f"{pr_link(n)} ({', '.join(clink(c) for c in commits)})" for n, commits in upstream_has.items()]
        else:
            refs = [part for part in cell_list(row.get("Upstream", "N/A")) if shown(part) != "N/A"]
        for pr in fork_prs(row, entry) + list(extra_prs):
            if pr not in refs:
                refs.append(pr)
        return f"{desc}: {', '.join(refs)}" if refs else desc

    checks = state.get("checks", [])
    review = state.get("rebase", {}).get("review", [])
    base_line = (f"{plan['old_base_name']} ({clink(plan['old_base'])}) to {plan['new_base_name']} ({clink(plan['new_base'])})"
                 if moved else f"{plan['new_base_name']} ({clink(plan['new_base'])})")
    preview_line = f"`{state['branch']}`, stack tip {clink(p['actual'][-1]) if p['actual'] else 'none'}"
    verify_line = (f"{'FAILED' if state['rebase']['failures'] else 'passed'} ({len(review)} overlapping files)"
                   if moved else "N/A (same base)")
    build_line = (f"{'passed' if checks[-1]['ok'] else 'FAILED'} (`{checks[-1]['command']}` on {checks[-1]['where']})"
                  if checks else f"not run ({FILL_IN})")

    def cell(text):
        return text.replace("|", "/")

    def fmt_files(files):
        return ", ".join(f"`{f}`" for f in files) if len(files) <= 2 else f"{len(files)} files"

    absorbed_lines = []
    for item in done["absorbed"]:
        desc = item["row"].get("Description") or item["title"]
        initial = item["entry"].get("commit") or item["commit"]
        if item["what"] == "absorbed":
            label = fmt_label(desc, item["row"], item["entry"], upstream_has=item["has"])
            absorbed_lines.append(f"| {cell(label)} | {clink(initial)} | {cell(item['summary'])} | {FILL_IN} |")
        else:
            after_conflict = "conflict" in item.get("why", "")
            diff_text = ("Empty after conflict resolution in upstream's favor." if after_conflict
                         else "Empty on new base; identical change.")
            label = fmt_label(desc, item["row"], item["entry"])
            absorbed_lines.append(
                f"| {cell(label)} | {clink(initial)} | {diff_text} | {FILL_IN if after_conflict else 'Identical.'} |")

    dropped_lines = []
    for item in done["dropped"]:
        desc = item["row"].get("Description") or item["title"]
        initial = item["entry"].get("commit") or item["commit"]
        reason = (item.get("reason") or item.get("why") or FILL_IN).rstrip(".")
        if item.get("after_conflict"):
            files = next((c["files"] for c in done["conflicts"] if c["commit"] == item["commit"]), [])
            if files:
                reason += "; conflicted in " + fmt_files(files)
        label = fmt_label(desc, item["row"], item["entry"])
        dropped_lines.append(f"| {cell(label)} | {clink(initial)} | {cell(reason)}. |")

    back = sources_of(state)
    by_final = {c: item["id"] for item in p["out"] for c in item["commits"]}
    by_title = {}
    for item in p["out"]:
        for c in item["commits"]:
            by_title.setdefault(subject(c), item["id"])
    actions = {item["id"]: [] for item in p["out"]}
    validations = {item["id"]: [] for item in p["out"]}
    for conflict in done["conflicts"]:
        sources = ([e["commit"] for e in back.get(conflict["commit"], [])] if conflict["phase"] == "rebase"
                   else [conflict["commit"]])
        row_id = next((by_final[p["final"][s]] for s in sources if p["final"].get(s) in by_final), None)
        if row_id is None:
            continue
        cause = "internal churn" if conflict["phase"] == "regroup" else "upstream drift"
        part = f"{cause} in {fmt_files(conflict['files'])}"
        if conflict.get("has"):
            part += f" (new base already has {fmt_has(conflict['has'])})"
        actions[row_id].append(part)
    unmatched_breaks = []
    for check in checks:
        if check["ok"]:
            continue
        bad = p["now"].get(check["first_bad"]) or check["first_bad"]
        row_id = by_final.get(bad) or by_title.get(check.get("title"))
        if row_id is not None:
            validations[row_id].append(f"Failed `{check['command']}` on {check['where']}. {FILL_IN}")
        else:
            tail = " / ".join(line.strip() for line in check["output"][-3:])
            detail = f": {tail}" if tail else ""
            unmatched_breaks.append(
                f"- Build failure at {clink(bad)} ({check['title']}): `{check['command']}` on {check['where']}{detail}. {FILL_IN}")

    default_val = "Passed." if checks and checks[-1]["ok"] else "Not run."
    carried_lines = []
    for item in p["out"]:
        row_id = item["id"]
        row_actions = list(actions[row_id])
        row_vals = validations[row_id]
        if item["absorb"] == "partly" and moved and item["has"] and not any("new base already has" in a for a in row_actions):
            row_actions.append(f"partly absorbed; new base already has {fmt_has(item['has'])}")
        entry_stub = {"title": subject(item["commits"][0])}
        label = fmt_label(item["row"]["Description"], item["row"], entry_stub, extra_prs=item["prs"])
        action_text = ("; ".join(row_actions) + f". {FILL_IN}") if row_actions else "None."
        val_text = "; ".join(row_vals) if row_vals else default_val
        carried_lines.append(
            f"| {cell(label)} | {clink(item['initial'])} | {', '.join(clink(c) for c in item['commits'])} "
            f"| {cell(item['row']['Maintainer'])} | {cell(action_text)} | {cell(val_text)} |")

    stack_block = p["stack_lines"] + ([""] + p["stack_notes"] if p["stack_notes"] else [])

    api_change_lines, carried_api_notes, api_changes_digests = [], [], ""
    api_upstream_line = "not run (empty stack)"
    if args.no_upstream_main and args.upstream_main is not None:
        die("pass either --upstream-main or --no-upstream-main, not both")
    upstream_arg = None if args.no_upstream_main else (args.upstream_main or "AUTO")
    if p["actual"]:
        tools_dir = os.path.dirname(os.path.abspath(__file__))
        if tools_dir not in sys.path:
            sys.path.insert(0, tools_dir)
        from api_audit import __main__ as api_audit_cli, audit as api_audit_mod

        prev_verdicts, prev_manual, prev_notes = {}, [], {}
        prev_ref = plan.get("version")
        if prev_ref:
            prev_ledger = git("show", f"{prev_ref}:{plan['ledger']}", check=False)
            prev_rows = ledger_tables(prev_ledger).get(CHECKPOINTS_TABLE, (None, []))[1] if prev_ledger else []
            if prev_rows and len(prev_rows[0][0]) >= 5:
                m_link = REPORT_LINK.fullmatch(prev_rows[0][0][4].strip())
                if m_link:
                    prev_rel = os.path.join(os.path.dirname(plan["ledger"]), m_link.group(1))
                    prev_rep = git("show", f"{prev_ref}:{prev_rel}", check=False)
                    if prev_rep:
                        prev_verdicts, prev_manual, prev_notes = api_audit_mod.parse_checkpoint_api_changes(prev_rep)

        audit_data = api_audit_cli.run_scan(
            base=plan["new_base"],
            target=p["actual"][-1],
            upstream_main=upstream_arg,
            ledger_text=p["text"],
        )
        api_change_lines, carried_api_notes = api_audit_mod.render_checkpoint_api_rows(
            audit_data, prev_verdicts, prev_manual, prev_notes, commit_url=p["commit_url"]
        )
        api_changes_digests = api_audit_mod.render_digest_comment(audit_data["findings"])
        if audit_data["upstream_sha"]:
            api_upstream_line = (
                f"checked against `{audit_data['upstream_ref']}` "
                + f"({commit_link(audit_data['upstream_sha'], api_audit_mod.UPSTREAM_COMMIT_URL)})"
            )
        else:
            api_upstream_line = "not checked (`--no-upstream-main`)"

    note_lines = list(carried_api_notes)
    for line in flags:
        note_lines.append(f"- Ledger {line}: soft for over a month. {FILL_IN}")
    for entry in plan["new"]:
        if not (entry.get("row") or "").startswith("q") and entry["action"] != "ledger-only":
            became = clink(p["final"][entry["commit"]]) if p["final"].get(entry["commit"]) else "left out"
            note_lines.append(f"- Unplaced commit ({became}, {entry['title']}): no queue row; placed as {entry['action']}. {FILL_IN}")
    for line in plan.get("suspicious", []):
        note_lines.append(f"- Suspicious: {line}. {FILL_IN}")
    for item in p["unapplied"]:
        note_lines.append(f"- Unapplied ledger-only follow-up {item['pr']} on {clink(item['onto'])} ({item['description']}): {item['notes']}")
    for item in p["lost"]:
        note_lines.append(f"- Dropped dependency: {item['row']} depended on {item['dependency']}. {FILL_IN}")
    for line in state.get("rebase", {}).get("failures", []):
        note_lines.append(f"- `verify-rebase`: {line}. {FILL_IN}")
    for item in plan.get("governance_changes", []):
        note_lines.append(f"- Governance change ([{item['status']}] `{item['path']}`, {item['category']}): {FILL_IN}")
    note_lines += unmatched_breaks

    included_prs = list(dict.fromkeys(entry["pr"] for entry in plan["new"] if entry.get("pr")))
    included_prs_line = ", ".join(included_prs) if included_prs else "None"

    with open(REPORT_TEMPLATE) as f:
        rendered = f.read()
    fields = {
        "branch": plan["branch"],
        "date": date,
        "reason": FILL_IN,
        "status": "draft",
        "maintainer": FILL_IN,
        "base": base_line,
        "preview": preview_line,
        "included_prs": included_prs_line,
        "tree_check": state.get("tree_check", "not run"),
        "verify_rebase": verify_line,
        "build_check": build_line,
        "tests": FILL_IN,
        "api_upstream_check": api_upstream_line,
        "absorbed": "\n".join(absorbed_lines),
        "dropped": "\n".join(dropped_lines),
        "carried": "\n".join(carried_lines),
        "api_changes_digests": api_changes_digests,
        "api_changes": "\n".join(api_change_lines),
        "active_stack": "\n".join(stack_block),
        "notes": "\n".join(note_lines) or "- None.",
    }
    for key in ("absorbed", "dropped", "carried", "api_changes_digests", "api_changes", "active_stack"):
        value = fields.pop(key)
        rendered = rendered.replace("{{" + key + "}}\n", (value + "\n") if value else "")
    for key, value in fields.items():
        rendered = rendered.replace("{{" + key + "}}", value)
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w") as f:
        f.write(rendered)
    state["date"], state["report"] = date, path
    save_state(state)
    print(f"report draft written to {path}")
    for item in done["absorbed"]:
        if item.get("file"):
            print(f"  comparison for {item['title']}: {item['file']}")
    print(f"{rendered.count(FILL_IN)} places are marked {FILL_IN} for you. Fill them in, then run seal.")


def check_head_governance(*required_refs):
    """Refuses to seal if competing ownership files exist or fork governance files were dropped."""
    problems = [
        f"  competing ownership file on HEAD: {path} (remove it so .github/CODEOWNERS stays authoritative)"
        for path in git("ls-tree", "-r", "--name-only", "HEAD").splitlines()
        if not path.startswith(GOV_SKIP_PREFIXES) and path != ".github/CODEOWNERS" and COMPETING_OWNERSHIP_RE.search(path)
    ] + [
        f"  missing fork governance file on HEAD: {path} (restore it)"
        for path in REQUIRED_FORK_GOVERNANCE
        if any(blob(ref, path) is not None for ref in required_refs) and blob("HEAD", path) is None
    ]
    if problems:
        sys.exit(
            "Refusing to seal checkpoint commit because fork governance on HEAD is invalid:\n"
            + "\n".join(problems)
            + "\nFix these files in the stack before running seal again."
        )


def cmd_seal(args):
    """Writes the checkpoint commit: the new ledger and the report.

    Run it on the preview branch, after report, once the report is filled
    in.

    How it runs:

    1. Takes the ledger as it reads at the dev ref, so that edits PRs made
       to its text are kept.
    2. Rebuilds Divergences, one row per commit of the new stack, in stack
       order:
       - A commit that was in the stack keeps its row.
       - A new commit gets its row from the Checkpoint Queue, with its
         Added Date unchanged.
       - A commit that was absorbed or dropped loses its row.
       - Commit(s) and Depends on get the new hashes. A dependency on a
         commit that is gone is removed.
       - A commit that had others squashed into it gets their PR numbers
         at the start of Notes.
       - Numbered notes are renumbered from 1 and stay under the table.
    3. Does not carry follow-up rows over. Upstream links a follow-up row
       adds are copied onto the row it names. A follow-up that changed
       only the ledger and adds no link is listed, for you to apply by
       hand.
    4. Empties the Checkpoint Queue and updates Base.
    5. Adds one row at the top of Checkpoints: the date, the bases, what
       was absorbed, what was dropped, and a link to the report. A change
       is named by its upstream PR links, or else by its fork PR numbers.
       After six names the cell says "and N more".
    6. Commits the ledger and the report as
       "chore(fork): checkpoint YYYY-MM-DD". If the tip is a checkpoint
       commit already, it replaces it.
    7. Runs verify-ledger --tidy --base on the result and exits with
       status 1 when that fails. The commit stays, so that you can fix
       the ledger and amend.

    Quirks:

    - It never adds Signed-off-by. That line is the maintainer's approval.
    - The report has to exist: run report first. seal says how many
      places are still marked **FILL IN**, and does not stop for them.
    - If you amended commits after the report was written, the hashes it
      recorded are stale. It then matches the stack by position, refuses
      unless the count and every title are the same, and rewrites the
      stale hashes in the report.
    - A row that names several commits needs them next to each other in
      the stack.
    - Its checks do not replace reading the table. Compare Divergences
      with `git log` row by row before you hand the branch over.
    - Refuses to commit if .github/CODEOWNERS or MAINTAINERS.md existed on
      the version branch or dev and is missing on HEAD, or if any competing
      ownership file (CODEOWNERS, OWNERS, OWNERS_ALIASES) remains on HEAD.
    """
    state = load_state()
    if "report" not in state:
        sys.exit("run report first: seal commits the report together with the ledger")
    plan = state["plan"]
    ledger, new_base, date = plan["ledger"], plan["new_base"], state["date"]
    p = project(state, date)
    report = p["report"]
    if not os.path.exists(report):
        sys.exit(f"{report} is missing; run report again")
    dirty = [line[3:] for line in git("status", "--porcelain", "--untracked-files=no").splitlines()
             if line[3:] not in (ledger, report)]
    if dirty:
        sys.exit("the work tree is not clean: " + ", ".join(dirty[:5]))
    check_head_governance(plan["version"], plan["dev"])
    with open(report) as f:
        words = f.read()
    stale = {old: new for old, new in p["now"].items() if old != new}
    if stale:
        print("NOTE commits were amended since the last step; matching them by position")
        for old, new in stale.items():
            words = words.replace(old, new)
            words = words.replace(f"`{old[:SHORT_LEN]}`", f"`{new[:SHORT_LEN]}`")
        with open(report, "w") as f:
            f.write(words)
    restored = [
        prev for prev in checkpoint_reports(plan["checkpoint"], ledger)
        if prev != report and blob(plan["checkpoint"], prev) is not None
    ]
    if restored:
        git("checkout", plan["checkpoint"], "--", *restored)
    with open(ledger, "w") as f:
        f.write(p["text"])
    git("add", "--", ledger, report, *restored)
    with tempfile.NamedTemporaryFile("w", suffix=".msg", delete=False) as msg:
        msg.write(f"{CHECKPOINT_SUBJECT}{date}\n\nBase: {plan['new_base_name']} ({short(new_base)}).\n"
                  f"{len(p['out'])} rows in the ledger for {len(p['actual'])} commits.\nReport: {report}\n")
    git("commit", "-q", "--allow-empty", "-F", msg.name, *(["--amend"] if p["replace"] else []))
    os.remove(msg.name)
    row_lines, flags, failures, warnings = check_ledger(
        p["text"], ledger, tidy=True, base=new_base, require_latest_included_prs=True
    )
    state["seal"] = {"commit": git("rev-parse", "HEAD"), "date": date, "flags": flags, "failures": failures}
    save_state(state)
    print(f"checkpoint commit {short('HEAD')}: {len(p['out'])} rows for {len(p['actual'])} commits, with {report}")
    for line in row_lines:
        print(f"  {line}")
    for item in p["unapplied"]:
        print(f"NOT APPLIED follow-up {item['pr']} on {short(item['onto'])}: {item['description']}. {item['notes']}")
    for item in p["lost"]:
        print(f"NOTE '{item['row']}' depended on {item['dependency']}, which is gone")
    for line in flags:
        print(f"FLAG {line}")
    for line in warnings:
        print(f"WARN {line}")
    for line in failures:
        print(f"FAIL {line}")
    left = words.count(FILL_IN)
    if left:
        print(f"NOTE the report still has {left} places marked {FILL_IN}")
    head_ref = git("symbolic-ref", "--quiet", "--short", "HEAD", check=False) or "<preview-branch>"
    print("Now compare Divergences and the new Checkpoints row with `git log --reverse`, row by row.")
    print("To change the report later, edit it and amend this commit.")
    print(f"Once ready to approve, a maintainer runs: python3 _fork/tools/checkpoint.py sign-off {head_ref}")
    sys.exit(1 if failures else 0)


def _finalize_branch_report(report_path):
    """Returns (orig_text, old_status, new_text) with header Status set to finalized."""
    with open(report_path) as f:
        orig = f.read()
    split = re.search(r"(?m)^## ", orig)
    header, rest = (orig[:split.start()], orig[split.start():]) if split else (orig, "")
    match = re.search(r"(?m)^(- Status:[ \t]*)(.*)$", header)
    if not match:
        sys.exit(f"{report_path}: missing '- Status:' header line")
    old_status = match.group(2).strip()
    if old_status not in REPORT_STATUSES:
        sys.exit(f"{report_path}: invalid Status {old_status!r} (expected {', '.join(REPORT_STATUSES)})")
    new_header = header[:match.start(2)] + "finalized" + header[match.end(2):]
    return orig, old_status, new_header + rest


def cmd_sign_off(args):
    """Finalizes the checkpoint report and adds Signed-off-by interactively.

    Human maintainer command only. Agents must never invoke it: it refuses
    to run unless stdin is an interactive TTY and provides no flag to skip
    the confirmation prompt.

    How it runs:

    1. Verifies stdin is a TTY, the work tree is clean, and every target
       is a local branch (defaulting to the currently checked-out branch).
    2. For each branch, checks that its tip commit starts with
       "chore(fork): checkpoint ", reads the upstream base from ## Base
       and the newest report link from ## Checkpoints.
    3. Sets the report header's "- Status:" line to "finalized" and runs
       check_ledger(tidy=True, base=base). Refuses (restoring the report)
       if any **FILL IN** marker remains, hashes drift, or any check fails.
    4. Prints the branch, base, stack size, report transition, committer
       identity, and any FLAG or WARN lines, then prompts "[y/N]".
    5. On "y"/"yes", stages the report and runs
       "git commit --amend --no-edit -s". Never pushes or moves other
       branches.
    6. Restores the originally checked-out branch before returning.

    Quirks:

    - Only the checkpoint commit is amended, so hashes in Divergences stay
      valid without running stamp.
    - If two branch names share the same checkpoint tip (for example a
      version branch and dev), pass only the version branch and reset dev
      to its new tip with "git branch -f dev <version-branch>" afterward
      so both refs point at the exact same commit object.
    - Git honors the repository's commit.gpgsign setting as usual.
    - Declining one branch when several are passed skips it cleanly and
      continues to the next.
    """
    if not sys.stdin.isatty():
        sys.exit("sign-off must be run interactively on a TTY by a human maintainer")
    if git("status", "--porcelain"):
        sys.exit("the work tree is not clean; commit or stash changes before sign-off")
    orig_branch = git("symbolic-ref", "--quiet", "--short", "HEAD", check=False)
    if args.branches:
        targets = list(dict.fromkeys(args.branches))
        for name in targets:
            if not git_ok("show-ref", "--verify", "--quiet", f"refs/heads/{name}"):
                sys.exit(f"{name!r} is not a local branch")
    else:
        if not orig_branch:
            sys.exit("HEAD is detached; check out a local branch or pass branch name(s)")
        targets = [orig_branch]

    signer = re.sub(r"\s+\d+\s+[+-]\d{4}$", "", git("var", "GIT_COMMITTER_IDENT"))
    current = orig_branch
    try:
        for branch in targets:
            if branch != current:
                git("checkout", "-q", branch)
                current = branch
            tip = rev("HEAD")
            title = git("log", "-1", "--format=%s", "HEAD")
            if not title.startswith(CHECKPOINT_SUBJECT):
                sys.exit(f"{branch}: HEAD ({short(tip)}) is {title!r}, not a checkpoint commit")
            if not os.path.exists(args.ledger):
                sys.exit(f"{branch}: {args.ledger} does not exist")
            with open(args.ledger) as f:
                text = f.read()
            base, base_name, ledger_branch = ledger_base(text)
            stack, checkpoint = stack_commits(base)
            if checkpoint != tip:
                sys.exit(f"{branch}: HEAD ({short(tip)}) is not the sole checkpoint commit above {short(base)}")
            tables = ledger_tables(text)
            rows = tables.get(CHECKPOINTS_TABLE, (None, []))[1]
            if not rows:
                sys.exit(f"{branch}: {args.ledger} has no rows under '## {CHECKPOINTS_TABLE}'")
            link = REPORT_LINK.fullmatch(rows[0][0][4].strip())
            if not link:
                sys.exit(f"{branch}: newest Checkpoints row has invalid report link {rows[0][0][4]!r}")
            report_path = os.path.join(os.path.dirname(args.ledger), link.group(1))
            if not os.path.exists(report_path):
                sys.exit(f"{branch}: report {report_path} does not exist")

            orig_report, old_status, new_report = _finalize_branch_report(report_path)
            committed = False
            try:
                if new_report != orig_report:
                    with open(report_path, "w") as f:
                        f.write(new_report)
                _, flags, failures, warnings = check_ledger(
                    text, args.ledger, tidy=True, base=base, require_latest_included_prs=True
                )
                if failures:
                    for line in failures:
                        print(f"FAIL {line}")
                    sys.exit(f"{branch}: ledger/report failed checks; aborting sign-off")
                label = f"{branch} (ledger: {ledger_branch})" if ledger_branch and ledger_branch != branch else branch
                print(f"Branch: {label}")
                print(f"  Commit: {short(tip)} {title}")
                print(f"  Base:   {base_name} ({short(base)}), {len(stack)} commit(s)")
                print(f"  Report: {report_path} ({old_status} -> finalized)")
                print(f"  Signer: {signer}")
                body = git("log", "-1", "--format=%B", "HEAD")
                if f"Signed-off-by: {signer}" in body:
                    print(f"  NOTE already contains Signed-off-by: {signer}")
                for line in flags:
                    print(f"  FLAG {line}")
                for line in warnings:
                    print(f"  WARN {line}")
                try:
                    answer = input(f"Finalize and sign off {branch}? [y/N] ").strip().lower()
                except (EOFError, KeyboardInterrupt):
                    print()
                    print(f"skipped {branch}")
                    return
                if answer not in ("y", "yes"):
                    print(f"skipped {branch}")
                    continue
                if new_report != orig_report:
                    git("add", "--", report_path)
                git("commit", "-q", "--amend", "--no-edit", "-s")
                committed = True
                print(f"signed off {branch}: {short(tip)} -> {short(rev('HEAD'))}")
            finally:
                if not committed and new_report != orig_report:
                    git("reset", "-q", "HEAD", "--", report_path, check=False)
                    with open(report_path, "w") as f:
                        f.write(orig_report)
    finally:
        if orig_branch and current != orig_branch:
            git("checkout", "-q", orig_branch)


def main():
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)

    def add(name, func):
        return sub.add_parser(
            name, description=func.__doc__, help=func.__doc__.splitlines()[0],
            formatter_class=argparse.RawDescriptionHelpFormatter)

    p = add("verify-rebase", cmd_verify_rebase)
    p.add_argument("--old-base", required=True)
    p.add_argument("--old-tip", required=True)
    p.add_argument("--new-base", required=True)
    p.add_argument("--new-tip", required=True)
    p.add_argument("--dropped", action="append", help="path dropped on purpose")
    p.add_argument("--added", action="append", help="path added on purpose")
    p.set_defaults(func=cmd_verify_rebase)

    p = add("verify-ledger", cmd_verify_ledger)
    p.add_argument("--ledger", default="_fork/divergence.md")
    p.add_argument("--tidy", action="store_true",
                   help="also require the second table to be empty")
    p.add_argument("--base", help="upstream commit the stack sits on; also check the hashes")
    p.set_defaults(func=cmd_verify_ledger)

    p = add("stamp", cmd_stamp)
    p.add_argument("--ledger", default="_fork/divergence.md")
    p.add_argument("--base", required=True, help="upstream commit the stack sits on")
    p.set_defaults(func=cmd_stamp)

    p = add("parse-pr-meta", cmd_parse_pr_meta)
    p.add_argument("--file", help="PR JSON file to parse; default stdin")
    p.add_argument("--ledger", help="ledger file to validate Divergences Depends on hashes against")
    p.set_defaults(func=cmd_parse_pr_meta)

    p = add("populate-prs", cmd_populate_prs)
    p.add_argument("--version-branch", required=True, help="the version branch, for example origin/substrate-1.1")
    p.add_argument("--dev", required=True, help="the dev ref; use a hash, so that it cannot move under you")
    p.add_argument("--ledger", default="_fork/divergence.md")
    p.add_argument("--repo", help="GitHub owner/repo override (default: inferred from ledger commit URL)")
    p.add_argument("--out", help="where to write prs.json; default is under the git directory")
    p.set_defaults(func=cmd_populate_prs)

    p = add("plan", cmd_plan)
    p.add_argument("--version-branch", required=True, help="the version branch, for example origin/substrate-1.1")
    p.add_argument("--target-branch", help="target branch written to the ledger and report; default matches --version-branch's ledger")
    p.add_argument("--dev", required=True, help="the dev ref; use a hash, so that it cannot move under you")
    p.add_argument("--new-base", help="upstream commit to move the stack to; leave out to keep the base")
    p.add_argument("--ledger", default="_fork/divergence.md")
    p.add_argument("--prs", help="offline PR metadata JSON from populate-prs (skips gh when given)")
    p.add_argument("--repo", help="GitHub owner/repo override when plan fetches PR metadata implicitly")
    p.add_argument("--out", help="where to write the plan; default is under the git directory")
    p.add_argument("--ack-governance", action="append", default=[], metavar="PATH",
                   help="acknowledge an upstream governance file changed between old and new base (repeatable)")
    p.set_defaults(func=cmd_plan)

    p = add("regroup", cmd_regroup)
    p.add_argument("--plan", help="the plan file; default is the one plan wrote")
    p.add_argument("--branch", help="name of the new local branch; default sync/preview-YYYY-MM-DD")
    p.add_argument("--continue", dest="resume", action="store_true", help="go on after a conflict")
    p.add_argument("--abort", action="store_true", help="delete the new branch and go back")
    p.set_defaults(func=cmd_regroup)

    p = add("rebase", cmd_rebase)
    p.add_argument("--continue", dest="resume", action="store_true", help="go on after a conflict")
    p.add_argument("--abort", action="store_true", help="put the branch back where regroup left it")
    p.add_argument("--drop", metavar="REASON", help="drop the commit it stopped on, with the maintainer's reason")
    p.set_defaults(func=cmd_rebase)

    p = add("check", cmd_check)
    p.add_argument("--command", default="go build ./...", help="what to run; default: go build ./...")
    p.add_argument("--fork-ops", action="store_true", help="stop at the last fork ops commit, with no feature applied")
    p.set_defaults(func=cmd_check)

    p = add("report", cmd_report)
    p.add_argument("--date", help="the checkpoint's date, YYYY-MM-DD; default today")
    p.add_argument("--overwrite", action="store_true", help="write the report again, losing edits made to it")
    p.add_argument(
        "--upstream-main", nargs="?", const="AUTO", default=None, metavar="REF",
        help="upstream main ref for ## API Changes collision checks (default: auto-detect; fails if missing)",
    )
    p.add_argument(
        "--no-upstream-main", action="store_true",
        help="skip upstream main collision checks in ## API Changes (records 'not checked' in Validation)",
    )
    p.set_defaults(func=cmd_report)

    p = add("seal", cmd_seal)
    p.set_defaults(func=cmd_seal)

    p = add("sign-off", cmd_sign_off)
    p.add_argument("branches", nargs="*", help="local branch(es) to finalize and sign off; default: current HEAD")
    p.add_argument("--ledger", default="_fork/divergence.md")
    p.set_defaults(func=cmd_sign_off)

    args = parser.parse_args()
    args.func(args)


if __name__ == "__main__":
    main()
