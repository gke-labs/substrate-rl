# Upstreaming

Git commands for comparing the fork with [agent-substrate/substrate](https://github.com/agent-substrate/substrate) and for sending a change upstream. The rules are in [policy.md](policy.md#upstreaming).

Upstream's changes come into the fork at checkpoints, not through merges. See "If you maintain" in the [fork guide](README.md#if-you-maintain).

## Local setup

Configure both `origin` (this fork) and `upstream` (agent-substrate/substrate):

```bash
git remote add upstream https://github.com/agent-substrate/substrate.git
git fetch origin
git fetch upstream --tags
```

Check your remotes:

```bash
git remote -v
# origin    https://github.com/gke-labs/substrate-rl.git (fetch/push)
# upstream  https://github.com/agent-substrate/substrate.git (fetch/push)
```

To prevent an accidental push to upstream, disable push on that remote:

```bash
git remote set-url --push upstream DISABLED
```

## Inspecting divergence

The ledger, [divergence.md](divergence.md), lists what the fork carries. Its Divergences table names each commit, and its Base section names the commit a version branch sits on. To compare it with git:

```bash
git fetch origin

# The upstream base, copied from the ledger's Base section
BASE=<commit>

# The fork's commits on a version branch
git log --oneline "$BASE..origin/substrate-1.1"

# Files that differ from the base
git diff --stat "$BASE" origin/substrate-1.1

# What is waiting on dev for the next checkpoint
git log --oneline origin/substrate-1.1..origin/dev

# Every FORK-ONLY marker
git grep -n "FORK-ONLY(substrate-rl)"
```

Take the base from the ledger. Do not work it out with `git merge-base` against upstream's `main`: upstream's release branches carry cherry-picks that its `main` does not contain.

## Sending a change upstream

### Before you start

- [ ] For a non-trivial change, open an issue upstream first to agree on the design.
- [ ] The change does not depend on `_fork/`, `rl/`, or other fork-only code.
- [ ] It builds and passes its tests on a clean checkout of upstream's `main`.

### From a commit the fork carries

Use this for an `upstream-candidate` change that was developed here first.

Each carried change is one commit on its version branch, so one cherry-pick brings all of it. The ledger's Divergences table names that commit. Upstream does not have the ledger, so an upstream branch must leave the ledger file out.

```bash
# 1. Start from upstream's main
git fetch upstream
git checkout -b upstream/<short-topic> upstream/main

# 2. Apply the change's commit without committing
git cherry-pick -n <commit>

# 3. Leave the ledger out. If the commit edits it, git reports a conflict
#    on it, because upstream has no such file. This settles it.
git rm --ignore-unmatch _fork/divergence.md

# 4. Remove anything else that is fork-only, then check what is staged
git diff --cached --name-only
git diff --cached | grep -n "FORK-ONLY(substrate-rl)"

# 5. Commit with the original author and message
git commit -c <commit>
```

In step 5, take the fork's `(#N)` out of the title. Then build, run the tests, push the branch to your own fork or to `origin`, and open the PR against upstream's `main`.

Upstream may want a large change as several PRs. Make one branch for each, and stage only that part in step 4. The fork still carries the change as one commit.

### Upstream first

Use this for an `upstream-first` change: a general fix or improvement that belongs upstream from the start.

```bash
git fetch upstream
git checkout -b upstream/<short-topic> upstream/main
# Implement, test, commit, push, and open the upstream PR
```

If the fork needs the change before a Substrate release includes it, cherry-pick the same commits onto a branch cut from `dev`. Open a PR into `dev`, classified `upstream-first`, with a ledger row that holds the upstream PR's URL.

### After the upstream PR is open

1. Record the upstream PR's URL in the ledger. If the change's row is still in the Checkpoint Queue, a small PR into `dev` edits its Upstream cell. Otherwise open a small PR into `dev` that adds a `follow-up` row to the Checkpoint Queue, with the URL in Upstream and the hash of the change's row in Depends on. The next checkpoint copies the URL onto that row.
2. When upstream merges it, nothing needs doing until the next checkpoint whose base includes the change. That checkpoint proposes dropping the fork's commit and its row, and compares the fork's change with what upstream merged. Read the comparison in the checkpoint report: upstream may have merged it in another shape. The maintainer confirms the drop.
