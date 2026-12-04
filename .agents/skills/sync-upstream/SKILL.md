---
name: sync-upstream
description: >-
  Syncs agent-substrate/substrate main back into gke-labs/substrate-rl
  (fast-forwarding upstream-main, merging into main via a sync PR), prunes
  absorbed fork deltas, and reconciles/updates dependencies and lockfiles. Use
  this skill when the user asks to sync from upstream substrate, pull upstream
  changes, or update fork dependencies after upstream changes.
---

# Sync Upstream & Update Dependencies (`agent-substrate/substrate` -> `substrate-rl`)

Follow this procedure to pull the latest changes from `agent-substrate/substrate` (`main`) into `gke-labs/substrate-rl`, reconcile dependency updates, and open an `upstream-sync` PR.

## Prerequisites & Guardrails

- Read [`docs/fork-policy.md`](../../../docs/fork-policy.md) and [`docs/upstreaming.md`](../../../docs/upstreaming.md) if you need policy details.
- **Never** rebase or force-push `main`. Always merge `upstream-main` into `main` using a standard merge commit (`--no-ff`) via a `sync/upstream-YYYY-MM-DD` PR.
- **Never** silently drop upstream bug fixes or security patches when resolving merge conflicts.
- **Always** ask the user for confirmation before pushing branches or opening PRs.

## Step 1: Verify Git State & Inspect Upstream Delta

1. Ensure the working tree is clean (`git status --short`).
2. Verify `upstream` remote points to `https://github.com/agent-substrate/substrate.git` (add it if missing) and fetch both remotes:
   ```bash
   git fetch origin
   git fetch upstream main
   ```
3. Check how many commits `main` is behind `upstream/main`:
   ```bash
   git rev-list --count origin/main..upstream/main
   git log --oneline -n 30 origin/main..upstream/main
   ```
   If the count is `0`, report that `substrate-rl` is already up to date with `agent-substrate/substrate` `main` and stop.

## Step 2: Fast-Forward `upstream-main`

1. Fast-forward the read-only mirror branch `upstream-main` to `upstream/main`:
   ```bash
   # If upstream-main already exists:
   git checkout upstream-main
   git merge --ff-only upstream/main

   # If initializing upstream-main for the first time:
   # git checkout -b upstream-main upstream/main
   ```
2. Record the commit range being synced (old `upstream-main` SHA to new `upstream/main` SHA).

## Step 3: Create Sync Branch & Merge `upstream-main`

1. Cut a dated sync branch from `origin/main`:
   ```bash
   git checkout main
   git pull --ff-only origin main
   git checkout -b sync/upstream-$(date +%Y-%m-%d)
   ```
2. Merge `upstream-main` with a merge commit:
   ```bash
   git merge --no-ff upstream-main -m "chore: sync upstream/main ($(date +%Y-%m-%d))"
   ```

## Step 4: Resolve Conflicts & Prune Absorbed Fork Deltas

1. If merge conflicts occur:
   - Inspect each conflicted file carefully. Preserve upstream bug fixes/refactors and re-apply minimal `FORK-ONLY(substrate-rl)` hooks cleanly.
   - Check [`docs/fork-divergence.md`](../../../docs/fork-divergence.md) and `git grep -n "FORK-ONLY(substrate-rl)"` to see if any `upstream-pr-open` or `upstream-candidate` deltas were merged upstream.
   - Delete redundant `FORK-ONLY` patches that upstream has absorbed and move those rows to `Upstreamed History` in [`docs/fork-divergence.md`](../../../docs/fork-divergence.md).

## Step 5: Reconcile & Update Dependencies

Upstream merges often bump dependency versions or alter module graphs across core packages (`ate-api`, `atenv`, etc.) and fork-only RL code (`rl/`).

1. Inspect which dependency manifests or lockfiles changed in the upstream range:
   ```bash
   git diff --name-only origin/main..HEAD -- '*go.mod' '*go.sum' '*pyproject.toml' '*requirements*.txt' '*uv.lock' '*package.json' '*package-lock.json' '*Cargo.toml' '*Cargo.lock' '*MODULE.bazel'
   ```
2. Run the appropriate ecosystem sync/tidy commands for every affected manifest so both core packages and fork modules (`rl/`, `repos/*`) resolve cleanly against updated upstream dependencies:
   - **Go (with vendoring):** `go mod tidy && go mod vendor` (and run `go mod tidy` in any sub-modules under `repos/*` that import core packages)
   - **Python:** `uv lock` / project-configured dependency sync (follow virtual env / project tooling—never global `pip install`)
   - **Node/TS:** `npm install` / `pnpm install` (matching existing lockfile)
   - **Rust:** `cargo update --workspace`
3. If dependency bumps require small compatibility fixes in `rl/` or `rl_*.*`/`*_rl.*` files, commit them in a separate commit on the sync branch (e.g., `chore(rl): update dependencies after upstream sync`) so the merge commit stays clean.
4. Run the full build and test suite and confirm everything passes.

## Step 6: Confirm, Push & Open `upstream-sync` PR

1. Present a concise summary to the user:
   - Synced upstream commit range and count
   - Any conflicts resolved and absorbed deltas pruned from `docs/fork-divergence.md`
   - Dependency manifests/lockfiles updated
   - Build & test verification results
2. After the user approves, push `upstream-main` and the sync branch, then open a PR against `gke-labs/substrate-rl` `main` classified as `upstream-sync`:
   ```bash
   git push origin upstream-main
   git push -u origin HEAD
   gh pr create \
     --base main \
     --title "chore: sync upstream/main ($(date +%Y-%m-%d))" \
     --body "<filled .github/PULL_REQUEST_TEMPLATE.md with - [x] \`upstream-sync\`>"
   ```
