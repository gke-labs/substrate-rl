---
name: upstream-pr
description: >-
  Prepares and opens a clean upstream pull request from gke-labs/substrate-rl to
  agent-substrate/substrate main. Use this skill when the user asks to upstream a
  feature, fix, performance optimization, or diff from substrate-rl to
  agent-substrate/substrate.
---

# Open Upstream Diff PR (`substrate-rl` -> `agent-substrate/substrate`)

Follow this procedure to extract clean, self-contained changes from `gke-labs/substrate-rl` and open a pull request against `agent-substrate/substrate` (`main`).

## Prerequisites & Guardrails

- Read [`docs/fork-policy.md`](../../../docs/fork-policy.md), [`docs/upstreaming.md`](../../../docs/upstreaming.md), and upstream `AGENTS.md` / `CONTRIBUTING.md`.
- **Never** include `rl/`, `benchmarks/rl/`, `benchmarking/rl/`, `docs/rl/`, same-package `rl_*.*`/`*_rl.*` files, `docs/fork-*.md`, or `FORK-ONLY(substrate-rl)` comments in an upstream PR.
- **Follow upstream contributor rules:**
  - Never add AI co-author or assisted-by trailers.
  - Never sign off DCO (`Signed-off-by`) on behalf of a human; remind the human contributor to certify DCO.
  - Include `AI use:` in the upstream PR description explaining how AI assisted.
  - Keep commit messages and PR descriptions brief, plain English, and free of em-dashes or filler.
- **Never** push to `upstream` or `upstream-main`, and **always** ask the user for explicit confirmation before pushing a branch or running `gh pr create` against `agent-substrate/substrate`.

## Step 1: Verify Git State & Remotes

1. Ensure the working tree is clean (`git status --short`). If uncommitted changes exist, ask the user how to proceed before switching branches.
2. Verify the `upstream` remote points to `https://github.com/agent-substrate/substrate.git` (add it if missing) and fetch latest upstream `main`:
   ```bash
   git remote -v
   git fetch upstream main
   ```

## Step 2: Identify Commits or Diff to Upstream

1. If the user specified commit SHAs, a PR, or a feature/component (e.g., an `ate-api` or `atenv` optimization), inspect those commits:
   ```bash
   git log --oneline upstream/main..HEAD
   ```
2. Otherwise, check [`docs/fork-divergence.md`](../../../docs/fork-divergence.md) for entries marked `upstream-candidate` or `upstream-first` and confirm with the user which change to upstream.

## Step 3: Create Clean Upstream Branch & Apply Changes

1. Cut a fresh branch rooted on clean `upstream/main`:
   ```bash
   git checkout -b upstream/<short-topic> upstream/main
   ```
2. Apply the selected commit(s):
   - **Clean atomic commits:**
     ```bash
     git cherry-pick -x <sha1> [<sha2> ...]
     ```
   - **Mixed commits (need to drop RL-only hunks):**
     ```bash
     git cherry-pick -n <sha>
     # Unstage/revert any RL-only files or hunks, then commit cleanly
     ```

## Step 4: Mandatory Upstream Hygiene Audit

Run all three checks before proposing to push:

1. **Changed file list** — confirm no fork-only paths (`rl/`, `benchmarks/rl/`, `docs/rl/`, `.agents/`, `docs/fork-*.md`, `rl_*.*`, `*_rl.*`) appear:
   ```bash
   git diff --name-only upstream/main..HEAD
   ```
2. **Fork marker scan** — confirm zero `FORK-ONLY(substrate-rl)` markers exist in the diff:
   ```bash
   git diff upstream/main..HEAD | grep -n "FORK-ONLY(substrate-rl)" || echo "Clean: no FORK-ONLY markers"
   ```
3. **Build & tests on clean upstream** — run the relevant build/test suite for the touched components (e.g., `go test ./...`, `pytest`, etc.) and verify everything passes with zero fork-only dependencies.

## Step 5: Confirm & Open the Upstream PR

1. Present a concise summary to the user:
   - Target: `agent-substrate/substrate` (`main`)
   - Branch: `upstream/<short-topic>` (pushed to `origin`)
   - Commits & `git diff --stat upstream/main..HEAD`
   - Test results
   - Proposed PR title & body (referencing any existing upstream issue)
2. After the user approves, push the branch and open the PR (prefer `--draft` if the user wants to review on GitHub first):
   ```bash
   git push -u origin upstream/<short-topic>
   gh pr create \
     --repo agent-substrate/substrate \
     --base main \
     --head gke-labs:upstream/<short-topic> \
     --title "<concise upstream title>" \
     --body "<summary, motivation, and verification>"
   ```

## Step 6: Update Fork Divergence Ledger

1. Return to the user's working branch (e.g., `main`).
2. Update [`docs/fork-divergence.md`](../../../docs/fork-divergence.md) to record the upstream PR URL and set the entry's classification/status to `upstream-pr-open`.
