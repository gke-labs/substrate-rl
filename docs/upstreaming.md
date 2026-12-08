---
docsite: false
---

# Upstreaming & Sync Runbook

This runbook provides the exact git workflows for syncing from [`agent-substrate/substrate`](https://github.com/agent-substrate/substrate) and streaming features or fixes back upstream.

See [`docs/fork-policy.md`](fork-policy.md) for the governing rules.

---

## 1. One-Time Local Setup

Configure both `origin` (this fork) and `upstream` (`agent-substrate/substrate`):

```bash
git remote add upstream https://github.com/agent-substrate/substrate.git
git fetch origin upstream
```

Verify your remotes:

```bash
git remote -v
# origin    https://github.com/gke-labs/substrate-rl.git (fetch/push)
# upstream  https://github.com/agent-substrate/substrate.git (fetch/push)
```

> [!TIP]
> To prevent accidental pushes to upstream, disable push on the `upstream` remote:
> ```bash
> git remote set-url --push upstream DISABLED
> ```

---

## 2. Inspecting Fork Divergence

At any time, you can inspect the exact delta between `substrate-rl` and `agent-substrate/substrate`:

```bash
git fetch origin upstream

# Commits in substrate-rl not in upstream
git log --oneline upstream/main..origin/main

# Commits in upstream not yet synced into substrate-rl
git log --oneline origin/main..upstream/main

# Files modified compared to upstream
git diff --stat upstream/main..origin/main

# All explicit FORK-ONLY markers in core files
git grep -n "FORK-ONLY(substrate-rl)"
```

---

## 3. Syncing Downstream (`upstream` → `substrate-rl`)

Perform this at least weekly (or when the scheduled sync check flags new upstream commits).

### Step 1: Fast-forward `upstream-main`

```bash
git fetch upstream
git checkout upstream-main
git merge --ff-only upstream/main
git push origin upstream-main
```

*(If `upstream-main` does not exist yet, initialize it once from `upstream/main`: `git checkout -b upstream-main upstream/main && git push -u origin upstream-main`.)*

### Step 2: Merge `upstream-main` into `main` via a Sync PR

```bash
git checkout main
git pull origin main
git checkout -b sync/upstream-$(date +%Y-%m-%d)
git merge --no-ff upstream-main -m "chore: sync upstream/main ($(date +%Y-%m-%d))"
```

### Step 3: Resolve Conflicts & Clean Up
1. Resolve any merge conflicts, preserving upstream bug fixes and security changes.
2. Check whether any entries in [`docs/fork-divergence.md`](fork-divergence.md) were merged upstream; remove redundant `FORK-ONLY(substrate-rl)` code and mark those entries as `upstreamed`.
3. Run the full test suite locally.
4. Push the sync branch and open a PR against `main` classified as `upstream-sync`:

```bash
git push -u origin HEAD
```

---

## 4. Streaming a Feature or Fix Upstream (`substrate-rl` → `upstream`)

### Pre-flight Checklist
Before opening an upstream PR to `agent-substrate/substrate`:
- [ ] For non-trivial changes, open an issue in `agent-substrate/substrate` first to align on design.
- [ ] Confirm the change has no dependencies on `rl/` or `substrate-rl`-only packages.
- [ ] Confirm no `FORK-ONLY(substrate-rl)` comments or fork-specific docs are included.
- [ ] Verify the commits build and pass all tests on a clean `upstream/main` checkout.

### Method A: Cherry-pick from `main` (for `upstream-candidate` changes)

Use this when a feature or perf improvement was developed and validated on `main` first.

```bash
# 1. Start from the latest clean upstream main
git fetch upstream
git checkout -b upstream/<short-topic> upstream/main

# 2. Cherry-pick the atomic commit(s) from substrate-rl
git cherry-pick -x <commit-sha-1> <commit-sha-2>

# 3. Verify build & tests against clean upstream
# (run project build/test commands here)

# 4. Push the branch to your personal fork or origin and open a PR to agent-substrate/substrate
git push -u origin upstream/<short-topic>
```

> [!NOTE]
> If a commit contains mixed RL-only and core changes, use `git cherry-pick -n <sha>` to stage without committing, unstage/drop RL-only hunks, and create clean, focused commit(s) for upstream.

### Method B: Upstream-First Branch (for `upstream-first` changes)

Use this for clean bug fixes or general performance wins you already know belong upstream.

```bash
# 1. Branch directly from clean upstream/main
git fetch upstream
git checkout -b upstream/<short-topic> upstream/main

# 2. Implement, test, and commit cleanly
git push -u origin upstream/<short-topic>
```

From this single branch:
1. Open a PR against `agent-substrate/substrate`'s `main`.
2. If `substrate-rl` needs the change immediately before upstream merges, also open a PR from the same branch into `gke-labs/substrate-rl`'s `main` (classified as `upstream-first`).

### Post-Submission & Post-Merge
1. Add the upstream issue/PR link to [`docs/fork-divergence.md`](fork-divergence.md) and set its status to `upstream-pr-open`.
2. Once `agent-substrate/substrate` merges the PR, the next `upstream-sync` PR will absorb it automatically. Update [`docs/fork-divergence.md`](fork-divergence.md) to `upstreamed` (or archive the row).
