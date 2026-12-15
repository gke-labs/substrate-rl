---
name: fork-upstream-pr
description: >-
  Prepares a clean local branch for an upstream pull request from one change that gke-labs/substrate-rl carries. Branches from upstream's main, cherry-picks the change's commit, leaves out the ledger and fork-only code, and verifies the result. Use when asked to upstream a carried feature or fix to agent-substrate/substrate. Stops before pushing. A human opens the PR.
---

# Prepare an upstream PR

Each change the fork carries is one commit on its version branch. This skill turns one of those commits into a local branch that a human can open as a PR against agent-substrate/substrate.

The rules are in [`_fork/policy.md`](../../../_fork/policy.md). The same commands, written for people, are in [`_fork/upstreaming.md`](../../../_fork/upstreaming.md).

## Limits

- Never open, edit, comment on, review, or react to anything on agent-substrate/substrate. A human does all of that.
- Never push. Hand the local branch to the human.
- Follow upstream's `AGENTS.md` and `CONTRIBUTING.md`. Add no AI co-author or assisted-by trailers. Never add `Signed-off-by`: only a human can certify the DCO.
- Keep fork-only code out of the branch: `_fork/`, `rl/`, `benchmarks/rl/`, `benchmarking/rl/`, same-package `rl_*.*` and `*_rl.*` files, `MAINTAINERS.md`, the fork's files under `.agents/` and `.github/`, and anything marked `FORK-ONLY(substrate-rl)`.

## Steps

### 1. Check the state

- The work tree is clean. If it is not, ask before switching branches.
- The `upstream` remote points at `https://github.com/agent-substrate/substrate.git`. Run `git fetch upstream`.

### 2. Find the commit

- Ask which change to send, if you were not told. The ledger is [`_fork/divergence.md`](../../../_fork/divergence.md).
- A row in its Divergences table names its commit in the Commit(s) cell.
- A change that has not been through a checkpoint yet is listed under merged PRs labelled `checkpoint/pending` (linked from `_fork/divergence.md`'s Checkpoint Queue). Find its commit on `dev` by the last `(#N)` in the title, along with any `follow-up` PRs whose `Depends on` names it, in order.

### 3. Branch and cherry-pick

```bash
git checkout -b upstream/<short-topic> upstream/main
git cherry-pick -n <commit>
git rm --ignore-unmatch _fork/divergence.md
```

Upstream has no ledger, so the branch must not have one. If the commit edits the ledger, git reports a conflict on it. That is expected, and the `git rm` settles it.

Any other conflict means upstream's `main` differs from the fork's base. Re-apply the change to upstream's code, and write down what you changed for the human.

### 4. Remove fork-only code

- Unstage and remove any file from the list under "Limits".
- Remove each hunk marked `FORK-ONLY(substrate-rl)`.
- If `go.mod` changed, run `go mod tidy && go mod vendor`.

### 5. Commit

Reuse the original author and message with `git commit -C <commit>`. Then amend only the title, to take out the fork's `(#N)`. Do not write a new message.

Upstream may want a large change as several PRs. If the human asks for that, make one branch for each the same way, and stage only that part.

### 6. Verify

- `git diff --name-only upstream/main..HEAD` shows no fork-only path.
- `git diff upstream/main..HEAD | grep -n "FORK-ONLY(substrate-rl)"` prints nothing.
- The touched packages build and their tests pass on this branch.

### 7. Hand over

Stop here and tell the human:

- The branch name, and the output of `git diff --stat upstream/main..HEAD`.
- The test results.
- Anything that differs from the fork's commit, and why.

What is left is theirs: push the branch, open the PR the way upstream's `CONTRIBUTING.md` asks, and sign off the DCO.

Once the upstream PR exists, record its URL so the next checkpoint detects absorption. If the fork PR has not been checkpointed yet, ask the human to edit `- **Upstream:**` directly in its GitHub PR description (no follow-up PR needed). If the change is already in Divergences, include the URL in any `follow-up` PR's `- **Upstream:**` field or note it for the next checkpoint.
