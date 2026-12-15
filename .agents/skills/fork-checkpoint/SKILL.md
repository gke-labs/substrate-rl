---
name: fork-checkpoint
description: >-
  Runs the mechanical side of a gke-labs/substrate-rl checkpoint with _fork/tools/checkpoint.py. Plans the run, sorts the new commits on dev into the stack's layers, rebases the stack onto a new Substrate release, leaves out what upstream absorbed, checks the build, and writes the report and the ledger in the checkpoint commit. Use when a maintainer asks for a checkpoint, a dry run of one, or a move to a new upstream release. Stops before anything is pushed or decided.
---

# Fork checkpoint

A checkpoint moves a version branch (`substrate-X.Y`) forward. You do the mechanical work and write a report. A maintainer decides everything else.

[`_fork/README.md`](../../../_fork/README.md) explains the model and its terms. [`_fork/policy.md`](../../../_fork/policy.md) has the rules.

## Limits

- Never push, and never move or delete a branch or tag on a remote. The maintainer pushes.
- Never decide a flagged item. Resolve what is mechanical, flag the rest, and say what you did.
- Never pick or change a row's Kind or maintainer. If a row is missing, draft one and flag it.
- Never drop an upstream fix to make a conflict go away.
- Never post on GitHub. Give the report to the maintainer.
- Never add `Signed-off-by` to the checkpoint commit. That line is the maintainer's sign-off on the checkpoint, and only they add it.
- Work on the new local branch the helper makes. Leave `dev`, the version branches, and `upstream-main` alone.

## The helper

[`_fork/tools/checkpoint.py`](../../../_fork/tools/checkpoint.py) is the single source of truth for every checkpoint command's mechanics, flags, state files, and quirks (each function's docstring is rendered verbatim as its `--help` text). This skill only covers run order, human-judgment rules, and by-eye verification; if it ever disagrees with the helper on mechanics, follow the helper.

Run `python3 _fork/tools/checkpoint.py --help` to list subcommands (`populate-prs`, `plan`, `regroup`, `rebase`, `check`, `report`, `seal`, plus `parse-pr-meta`, `verify-ledger`, `verify-rebase`, `stamp`, and the human-only `sign-off`), and read `python3 _fork/tools/checkpoint.py <command> --help` before running an unfamiliar step.

Only `populate-prs` (and `plan` when `--prs` is omitted and the ledger has no legacy Checkpoint Queue table) reads GitHub via `gh`. `plan --prs <path>` through `seal` stay completely offline and never push, fetch, talk to GitHub, or add `Signed-off-by`. Never run `sign-off`: it is strictly for a human maintainer on an interactive terminal. The helper's checks do not replace yours: after every step, walk through the "Check the result" list by eye before continuing. A PR author never needs the helper; it is a checkpoint tool.

Keep this file and `_fork/tools/checkpoint.py` in sync: editing subcommands, flags, output contracts, or handoff steps in one always means checking and updating the other.

If commits are set to be signed and the key is not at hand, turn signing off for your commands. The maintainer signs again before the push.

## Before you start

Ask the maintainer for whatever is missing:

- Which version branch.
- The kind of run.
- The new base, when it moves.

| Kind | Base | Ends with |
| :-- | :-- | :-- |
| Dry run | The same one, a new release, or the tip of upstream's `main` to look ahead | The report draft. Nothing is sealed or promoted. |
| Routine checkpoint | The same one. Skip step 3. | The report, then sign-off |
| Release checkpoint | A new upstream release | The report, then sign-off |
| Off-stable checkpoint | A commit of upstream's `main` that the maintainer chose | The report, then sign-off |

## Procedure

### 1. Plan

Fetch `origin` and `upstream`, with upstream's tags. Note the hash of `origin/dev` as `DEV_TIP` and use that hash from here on, not the moving branch.

```bash
# Optional: pre-fetch PR metadata separately (plan runs this implicitly if --prs is omitted)
python3 _fork/tools/checkpoint.py populate-prs \
  --version-branch origin/substrate-X.Y --dev <DEV_TIP>

python3 _fork/tools/checkpoint.py plan \
  --version-branch origin/substrate-X.Y [--target-branch substrate-X.Z] --dev <DEV_TIP> \
  [--prs <path-to-prs.json>] [--new-base <upstream commit>]
```

Pass `--prs <path>` to run `plan` fully offline from a saved `prs.json` snapshot (default output of `populate-prs` is `<git-dir>/fork-checkpoint/prs.json`). When `--prs` is omitted and `_fork/divergence.md` has no legacy Checkpoint Queue table, `plan` fetches PR metadata via `gh` and overwrites `fork-checkpoint/prs.json`.

If the base stays and there are no new commits, report "no changes" and stop.

When the base moves, `plan` fails closed on upstream governance, ownership, and new workflow changes and prints a recommended action per file. Inspect each diff, follow the CLI's recommendation or escalate to the maintainer, re-run `plan` with `--ack-governance <path>` for every flagged path, and fill in the `Governance change` bullets in `Additional Notes`.

Check the result:

- The base it prints is the one in the ledger's Base section on the version branch.
- The new commits are all there, in the order of `git log --reverse <version branch>..<DEV_TIP>`.
- Each new commit is mapped to the right row: its PR number, and its row's Kind for the layer.
- Each squash names the right target. Read the follow-up's diff if you are not sure.
- Every `UNPLACED` line: find its case under "Commit cases" and set its action in the plan file. `plan --help` says how to edit the file. A commit without a fork PR number did not come through a PR: flag it.
- Every `SUSPICIOUS` line: explain it in the report, or stop and ask the maintainer.
- Every `ABSORBED` line: the upstream commits it names really are that row's upstream PRs. Look at their titles.
- Every `PARTLY ABSORBED` line: note which upstream PRs the new base has and which it does not.
- Every row with an upstream PR you know is merged, and no `ABSORBED` line: find out why. The PR may have merged after the new base, or under another number.

Absorption is what the fork is for, and it never shows up by itself. A change upstream merged does not come out empty when it is replayed. It conflicts. So the plan looks for each row's upstream PRs in the new base, and an absorbed commit is not replayed at all.

If the maintainer has already decided that the new base will not carry a change upstream never merged, set that commit's `"absorb"` to `"drop"` in the plan, with their `"reason"`.

### 2. Sort into layers

```bash
python3 _fork/tools/checkpoint.py regroup
python3 _fork/tools/checkpoint.py check --fork-ops
```

`python3 _fork/tools/checkpoint.py regroup --help` and `check --help` cover the flags and `--continue`/`--abort` flow. Conflicts here are internal churn (between the fork's own commits). Resolve, `git add`, and run `regroup --continue`.

Check the result:

- `regroup` printed "every file except the ledger is the same as on dev". If it listed files instead, find the mistake in the plan or in a conflict you resolved. Do not add a commit to cover it.
- `git log --reverse --format='%h %s' <old base>..HEAD` runs fork ops, then features, then dependency overrides, and nothing is missing or twice.
- Each squashed commit is inside the right commit: look at `git show --stat` of the target and at its "Also includes:" line.
- No commit above the first one changes `_fork/divergence.md`.
- `check --fork-ops` passed. A failure means a fork ops commit depends on a feature. Flag it.

### 3. Move to the new base

Only when the base moves.

```bash
python3 _fork/tools/checkpoint.py rebase
```

See `python3 _fork/tools/checkpoint.py rebase --help` for how absorption, empty commits, and resume flags work. Conflicts here are upstream drift: note for the report when a resolution changed logic (plus the upstream PR that explains it); skip per-file context-only merges and regenerated `vendor/` trivia in the report and leave full play-by-play for conversation with the maintainer. For a partly absorbed commit, take upstream's version for the PRs already in the base and keep only what the fork still adds.

Never drop a change that upstream did not merge to get past a conflict. Resolve it, or stop and ask the maintainer; only drop with `rebase --drop "<their reason>"`.

Do not merge `vendor/` by hand. Resolve `go.mod`, run `go mod tidy && go mod vendor`, `git add` the result, and run `go mod tidy` in each module under `_fork/extern/`.

Check the result:

- Every `ABSORBED` line: read its comparison file. Say what the fork's commit did that upstream's does not: files only the fork changed, and places where both changed a file differently. Then judge whether upstream's version works for the fork. The maintainer confirms each absorbed change, so write this down for them.
- Every `DROPPED` line that says "empty on the new base": the new base has the very same change. Nothing more to do.
- Every `DROPPED BY DECISION` line has the maintainer's reason.
- Every `REVIEW` line: read that file's diff in the commit that owns it. A clean merge is not a correct one.
- Every `FAIL` line: explain it in the report, or fix the replay.
- Read the saved `git range-diff`. Each commit should differ from its old self only where upstream moved.
- `git log --reverse --format='%h %s' <new base>..HEAD` is the old list without the absorbed and dropped commits.

### 4. Check that it builds

```bash
python3 _fork/tools/checkpoint.py check
```

Catches commits that replayed cleanly but broke against upstream API changes. See `python3 _fork/tools/checkpoint.py check --help` for `--command` and `--fork-ops`.

Check the result:

- When it fails: fix the commit it names, in that commit, and run `check` again until it passes. `report` records the failure under `Carried Over` (in that row's `Validation` column), where you add the fix and confirmation.
- Run the arm64 build too: `check --command 'GOARCH=arm64 go build ./...'`.
- Then run the unit tests of the touched packages, `hack/verify/boilerplate.sh`, and `hack/verify/proto-breaking.sh`. `report` also populates `## API Changes` via `api_audit`; follow the `fork-api-audit` skill's independent diff review to catch behavioral breakages static scanning misses before sealing.
- A full build is slow. For a dry run you may skip this step. Say so in the report.

### 5. Write the report

```bash
python3 _fork/tools/checkpoint.py report [--upstream-main <ref> | --no-upstream-main]
```

`report` checks `## API Changes` against upstream `main` by default (auto-detecting `upstream/main`, `origin/upstream-main`, or `upstream-main` and recording the checked ref under `## Validation`; it fails closed if no ref is found unless `--no-upstream-main` is passed for an offline dry run). See `python3 _fork/tools/checkpoint.py report --help`, [`_fork/checkpoints/TEMPLATE.md`](../../../_fork/checkpoints/TEMPLATE.md), and [`_fork/checkpoints/README.md`](../../../_fork/checkpoints/README.md) for output path, schema, brevity targets, and `--overwrite`. Keep the report rigid and terse: it is an audit record, not a file-by-file changelog; surface full context and tradeoffs in conversation with the maintainer. Keep prose table cells to one short phrase or sentence (target 120 visible chars; do not repeat repo-wide build/test details from `Validation`). Move row overflow into flat, single-level `- [n]: ...` lines (1 to 2 sentences, target 240 visible chars) in `Additional Notes` referenced via `[n]` from `Absorbed by upstream`, `Dropped by decision`, `Carried Over`, or `API Changes`; no `###` subheadings, nested bullets, or `<a id>` / `[details](#...)` anchors. Unnumbered bullets in `Additional Notes` are only for report-wide items tied to no single row. Format commit hashes as 8-character backticked links to the full commit URL (``[`<8-char>`](.../commit/<full>)``), and link every `substrate#N` mention as `[substrate#N](https://github.com/agent-substrate/substrate/pull/N)`. Never assert the maintainer confirmed an item until they actually have.

Check the result, and fill in every place marked `**FILL IN**`:

- Header: `Reason` (from the maintainer's request), `Status` (leave `draft` for a dry run; set `in progress` when sealing a preview awaiting confirmations, CI, and sign-off; never set `finalized` until all verdicts are confirmed and the maintainer approves promotion), `Maintainer`, and `Included PRs` (auto-populated from commits above the prior checkpoint; used by `.github/workflows/fork-checkpoint-labels.yml` on tag push).
- Validation: `Tests` you ran (or note that none were run).
- Absorbed by upstream: tighten `Changes in upstream` to one short line (cite a `[n]` note in `Additional Notes` if longer), and set `Final verdict`.
- Dropped by decision: verify each item has the maintainer's `Reason`. If one has none, stop and ask.
- Carried Over: lists every commit in `Active stack` in order with its `Maintainer`. Leave `Action needed` as `None.` when nothing was required; keep conflict resolutions and build fixes to one short line citing a `[n]` note only for logic changes, follow-up risks, or adjusted checks.
- API Changes: sorted `breaking` -> `addition` -> `trivial`. Prior `addition` verdicts carry forward only when the finding's content digest is unchanged; new, modified, and `breaking` items start as `**FILL IN**`. Follow `fork-api-audit` step 2 to add any behavioral divergences static scanning missed (`manual:<slug>`) and confirm verdicts with the maintainer (leave `**FILL IN**` until confirmed).
- Active stack: leave as the verbatim snapshot of the ledger's `Divergences` table (do not add columns; keep its own table notes right under `Active stack`).
- Additional Notes: flat `- [n]: ...` footnotes referenced from the four tables above, plus unnumbered bullets strictly for report-wide notes and helper flags (`UNPLACED`, `SUSPICIOUS`, soft rows over a month, unapplied ledger-only follow-ups, dropped dependencies, `verify-rebase` failures). Use `- None.` if empty.

Do not run `report` again after you filled it in. It refuses, because it would lose your text.

### 6. Write the checkpoint commit

```bash
python3 _fork/tools/checkpoint.py seal
```

It commits the new ledger and the report together, and adds one row to the ledger's Checkpoints section. `seal` refuses to commit if `.github/CODEOWNERS` or `MAINTAINERS.md` was dropped or a competing ownership file (`CODEOWNERS`, `OWNERS`, `OWNERS_ALIASES`) remains on `HEAD`.

Check the result. This is the longest check, and the helper's own `verify-ledger` run does not replace it. Open `_fork/divergence.md` next to `git log --reverse --format='%h %s' <new base>..HEAD~1`:

- Divergences has one row per commit, in the same order, with no row lost and none twice.
- Each row's Commit(s) is that commit's hash, and its Description fits that commit's title.
- Each row's Kind fits its layer: `fork ops` rows first, then `soft` and `hard`, then `override`.
- Each Depends on hash is the Commit(s) of the row it should point at.
- Each Added Date matches the PR's merge date (or its existing Added Date in Divergences).
- A commit with others squashed in has their PR numbers at the start of Notes.
- Numbered notes sit right under the table, and each one is used.
- The Checkpoint Queue section keeps its GitHub search links (and no legacy queue table rows remain).
- Base names the right branch, the new upstream base, and today's date.
- Every absorbed or dropped commit has no row.
- The new row at the top of Checkpoints has today's date and the right bases. Its Absorbed and Dropped cells name the same changes as the report's two sections. Its link opens the report.
- The report file is in the checkpoint commit: `git show --stat HEAD` lists it next to the ledger.
- Every `NOT APPLIED` line: copy that follow-up's change onto the row it names by hand.
- Every `FLAG` line is a soft row older than a month. It is in the report.

When the ledger or the report is wrong, edit it, run `git commit -a --amend --no-edit`, and run `verify-ledger --tidy --base <new base>` until it passes. That changes no hash below the checkpoint commit. If you amended a commit below it, run `seal` again: it puts the new hashes in the ledger and in the report.

Tell the maintainer the preview branch and its hash, where the report is, and each item that needs them: every absorbed change to confirm, every drop, every flag, and every `**FILL IN**` or `breaking` row under `## API Changes`. Give them the exact command to run once verdicts are confirmed and CI looks good: `python3 _fork/tools/checkpoint.py sign-off <preview-branch>` (when `dev` shares a version branch's tip, sign only the version branch and reset `dev` to match). Then stop. The maintainer pushes the preview branch so CI runs on it, and decides.

## Commit cases

`plan` handles the first three by itself. The others come up as `UNPLACED`, or need your eye.

| # | Case | How to spot it | What happens |
| :-: | :-- | :-- | :-- |
| 1 | New change | Its row's Kind is `fork ops`, `soft`, `hard`, or `override` | `plan` picks it for the end of its layer |
| 2 | Follow-up | Its PR's Kind is `follow-up` (naming its target hash or `#N` in `Depends on`) | `plan` squashes it into the target commit. Flag as internal churn if it changed behavior or an API. |
| 3 | Ledger-only PR | Touches only `_fork/divergence.md` | `plan` marks it `ledger-only`, and `seal` copies a new upstream link onto the row. Any other row change shows as `NOT APPLIED`. A PR that edited Divergences or Base shows as `SUSPICIOUS`: flag it. |
| 4 | Follow-up tangled with a later commit | Squashing it back conflicts in `regroup` | Do not force it. Abort, make it a `pick` with its own drafted row, and flag both rows. |
| 5 | Feature with a fork ops piece | A feature PR that also adds a check, workflow, or script for itself | Keep the whole PR in the feature layer. If a fork ops commit then needs that piece, flag it for a split. |
| 6 | Bump of a fork-owned module | No row. Files under `_fork/extern/` or in fork workflows | `squash` it into the commit that owns the module or workflow. `plan` hints at the owner. |
| 7 | Bump of a module upstream owns | No row. Files under `/`, `/site`, `/tools/*`, or `/hack/tools/*` | `squash` it into the one `override` commit after the features, or `pick` it with a drafted `override` row if there is none. If the new base has that version, `rebase` drops it. Flag it. |
| 8 | Revert | The title starts with `Revert` and names an earlier commit | Full revert: `drop` both commits. Partial revert: `squash` it in and flag. |
| 9 | PR that was not squashed | Several commits for one PR, or no `(#N)` | `squash` the later commits into the first, and note it |
| 10 | Absorbed upstream | `plan` prints `ABSORBED` or `PARTLY ABSORBED` for it | Absorbed: `rebase` leaves it out and writes a comparison. Read it, and say whether upstream's version works for the fork. Partly absorbed: it is replayed, and you keep only what the fork still adds. |
| 11 | Upstream PR closed unmerged | The linked upstream PR is closed without a merge | Keep it building. Say so in the row's Notes. Flag it for the owner. Dropping it is the maintainer's decision, with a reason. |
| 12 | Cherry-pick of an upstream PR | A `soft` PR cherry-picking an upstream commit | Feature layer. Flag it if its row's Upstream cell is N/A. |
| 13 | Commit without a row | `UNPLACED`, and none of the cases above | Draft a row in the plan, `pick` it, and flag it. Leave its Kind for the owner to confirm. |

## When something stops you

| What happened | What to do |
| :-- | :-- |
| Conflict in `regroup` | Internal churn. If a squash conflicts with a later commit, use case 4. |
| Conflict in `rebase` | Upstream drift. If the fix takes more than moving context, resolve it as well as you can, flag it, and describe the logic you changed. Never drop the commit to get past it. |
| `check` fails | Fix the commit it names and amend it. Run `check` again. |
| `report` says the file exists | Edit the file in place. `--overwrite` starts it again and loses your text. |
| `regroup` says files differ from dev | A mistake in the plan or in a resolution. `regroup --abort`, fix the plan, and run it again. |
| `check --fork-ops` fails | A fork ops commit depends on a feature. Flag it. |
| `report` or `seal` says a commit has no row | Give that commit a row in the plan file and start again from `regroup`. |
| `verify-ledger` fails | If the hashes are stale, run `stamp` and amend. Fix what else is mechanical, such as a blank cell or a hash without backticks. A dependency, Kind, or maintainer that looks wrong is the owner's call. Flag it. |
| `rebase` prints `FAIL newly touched` or `no longer touched` | Explain each path in the report. Regenerated `vendor/` files are a usual cause. |
| `rebase` prints `FAIL content changed although upstream did not` | A mistake in a resolution. Fix it and amend that commit. |
| You cannot tell where a commit belongs | Draft a `soft` row, `pick` it, and flag it. |
| A command stops half way for another reason | Run it again with `--continue`. `--abort` goes back to before the command. |

## After sign-off

Promotion is the maintainer's. You may prepare it, and you do not run anything that pushes.

- Check whether `origin/dev` moved past `DEV_TIP`. If it did, start again from step 1 with the new hash, and tell the maintainer.
- If the maintainer signs the commits again, every hash changes. Run `stamp`, amend the checkpoint commit, and run `verify-ledger --tidy --base` again.
- Once every verdict is confirmed and the maintainer approves promotion, the maintainer runs `python3 _fork/tools/checkpoint.py sign-off [branch ...]` interactively as the last change before pushing. It sets `- Status:` in the report to `finalized`, re-runs `verify-ledger --tidy --base`, prompts for confirmation, and amends the checkpoint commit with `Signed-off-by` (changing only the tip, so no hash in the ledger moves). Pass only the version branch(es) and reset `dev` to match afterward so they share the signed commit.
- The order of promotion: tag the old tips of the version branch and `dev` under `archive/`, move the version branch to the approved SHA, tag it `substrate-rl-X.Y-YYYY-MM-DD` (which triggers `.github/workflows/fork-checkpoint-labels.yml` to swap `checkpoint/pending` to `checkpoint/<tag>` for the report's `Included PRs`), and reset `dev` to it.
- For a new upstream minor, a new `substrate-X.Y` is cut from the result. The older version branch does not move.
- The rebase command for each open PR is `git rebase --onto origin/dev <old-dev-sha>`.
