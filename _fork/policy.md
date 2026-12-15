# Fork policy

The rules for gke-labs/substrate-rl, a soft fork of [agent-substrate/substrate](https://github.com/agent-substrate/substrate) for Reinforcement Learning (RL) workloads. The fork has two goals: move fast on RL features, and send what is generally useful upstream with little friction.

This file is a reference. The [fork guide](README.md) explains the model and defines the terms.

## Branches

| Branch | Purpose | Who writes |
| :--- | :--- | :--- |
| `dev` | Default branch. Every PR lands here. It sits on top of the newest version branch. | Squash merges. A maintainer resets it at each checkpoint. |
| `substrate-X.Y` | Version branch, one per supported upstream minor: a Substrate release plus the fork's stack. | The newest one: maintainers, at approved checkpoints only. Older ones: backport PRs. |
| `upstream-main` | Read-only mirror of upstream's `main`. | Fast-forward only. Never a PR target. |
| `upstream/<topic>` | Clean branch for a PR to upstream. | Cut from upstream's `main`. See [upstreaming.md](upstreaming.md). |
| `sync/preview-YYYY-MM-DD` | Result of a checkpoint run, for CI and review. | Maintainers. Deleted after two weeks. |

- There is no `main`.
- Supported versions follow what users need. Today they are `substrate-1.1` and `substrate-1.0`.
- A new upstream minor gets a new version branch, cut from `dev` once `dev` has moved onto it. Older version branches are not rewritten for that.
- A version branch is force-pushed only at its own checkpoints.
- `substrate-1.0` is also stacked from Checkpoint 0 (on `release-1.0`, [`a48ef49f`](https://github.com/gke-labs/substrate-rl/commit/a48ef49f53187ea36c02d84f525ac582947e1a23)). It takes backports as reviewed PRs and is dropped or gets reduced support once users have moved to 1.1.
- Each promoted tip is tagged `substrate-rl-X.Y-YYYY-MM-DD` (matching `substrate-X.Y`). Old tips are tagged under `archive/` before they move or go away.

## The stack

This diagram shows the typical structure of the `dev` branch after a checkpoint:

```mermaid
flowchart LR
    U["Substrate release"]
    subgraph stack["a version branch, right after a checkpoint"]
        direction LR
        O["(1) fork ops"] --> F["(2) features"]
        F --> X["(3) dependency overrides"]
        X --> C["(4) checkpoint commit"]
    end
    N["new PRs on dev\nmoved into (1) or (2)\nat the next checkpoint"]
    U --> O
    C --> N
```

1. **Fork ops:** code policy additions such as AI agent skills, CI changes, and release code.
2. **Features:** every diverged change as of this checkpoint. Each change is considered either a "soft divergence" or a "hard divergence" (explained in [Kinds of divergence](#kinds-of-divergence)).
3. **Dependency overrides:** Dependency and security bumps that we don't have yet, either because upstream doesn't have it yet or it hasn't reached us yet. Usually empty.
4. **Checkpoint commit:** Ledger edits made by the reconcile agent. This is always the tip of the version branch.

Between checkpoints, new commits land on `dev` on top of the checkpoint commit, in whatever order they merge. At a checkpoint, each new commit moves into its layer: a new feature to the end of (2), an ops change into (1), a dependency bump into the commit that owns the module, etc.

(1) is assumed to never depend on (2): a feature that brings its own ops piece, such as a CI check, should keep that inside the feature commit or is split into one ops commit and one feature commit.

A few more rules:

- Inside a layer, commits stay in the order they merged.
- A follow-up fix is squashed into the commit it fixes.
- The checkpoint commit holds the ledger's Divergences table and its Base section, and carries the approving maintainer's `Signed-off-by`.
- The base is a Substrate release (including release candidates: any tagged cut off Substrate's release line, not upstream's `main`). Sticking to releases keeps maintenance burden low; prefer cherry-picking commits off `main` as `soft` changes. A maintainer may pick a commit of upstream's `main` as an exception, and the base goes back to a release once one includes that commit.

## Kinds of divergence

We define two types of divergence to track feature additions:

- **Soft divergence** is short-lived. Changes that are considered soft often must have accompanying upstream PRs, and are expected to only live in the fork for ~1 month at most. Changes that live past this time will be flagged, forcing fork maintainers to either fix the change or drop it altogether.

- **Hard divergence** may be kept in the fork for a long while. Changes of this type will often contain design that has not yet been settled and will take a long time to agree on, but are kept in the fork anyway, often to meet users' needs. They are marked as such in the ledger with a written reason and a maintainer's sign-off, and are looked at again at every checkpoint.

If needed, a flagged `soft` row can be reclassified as `hard`. Either way, keeping it around requires a written reason and checkpoint sign-off to surface the increasing debt to the maintainer.

Additionally, we refer to base commits that form the branch as **fork ops** commits. These commits usually contain code policy additions such as AI agent skills, CI changes, and release code. They will be tracked in the ledger table too.

In the ledger, each row's Kind is `soft`, `hard`, or `fork ops`. The Kind also tells which layer of [the stack](#the-stack) the row's commit sits in.

A few more rules:

- Out-of-repo code that a feature needs, such as the modules under `_fork/extern/`, is a soft row placed before the feature that needs it. It has no upstream PR of its own and leaves with that feature.
- A checkpoint tells how old a soft change is from its Added Date in the ledger.
- The sign-off on a hard change is the checkpoint commit: the maintainer who approves the checkpoint adds their `Signed-off-by` to it.

Two more kinds are for bookkeeping:

- `override` is a dependency or security bump the branch does not have yet.
- `follow-up` appears only in the Checkpoint Queue. The PR changes something already in Divergences: its code, or only its row, such as a new upstream PR link. Its Depends on names exactly one row. The checkpoint squashes a code change into that row's commit, copies a row update onto that row, and does not carry the follow-up row over.

### End-goal

The fork is no longer needed once it carries no changes to Substrate itself. Then, only fork ops commits are left, and [env-rl](https://github.com/gke-labs/env-rl) can run on upstream Substrate. Getting there depends on upstream reviewing and merging the open PRs.

### Where Divergences Originate

We expect divergences to occur from at least two places.

The first place is **changes that introduce major performance gains but break upstream API guarantees or contracts**. The end goal for these changes involves working on a design that both sides agree on and will often end with two outcomes.

- [substrate#4331] demonstrates the first outcome. Upstream Substrate agreed to introduce a client-side opt-in mechanism that would violate a behavior that it had previously provided in exchange for performance gains. Two upstream reviewers have approved the initial plan, and this change has already been merged.

- [substrate#3824] demonstrates the second outcome. It tries to re-implement part of OpenFGA's ruleset, which was deemed too risky for upstream Substrate. It exists on 1.0 as a hard-divergence carryover from the earlier fork and is dropped on 1.1.

The second place is **major features that would cause a lot of friction upstream**.

[Docker-in-Docker support](https://github.com/agent-substrate/substrate/issues/4033) is one example. For this change to be added to upstream, it first needs a design that upstream Substrate maintainers have agreed to. Despite that, Docker-in-Docker support remains a top-priority use case for our users. For this reason, we expect to keep it in the fork as a hard divergence.

## The ledger

[divergence.md](divergence.md) lists what the fork carries. Its [glossary](divergence.md#glossary) explains every column.

- The Divergences table has one row per commit on the version branch, in commit order. Only a checkpoint writes it, in the checkpoint commit. A PR never edits it.
- The Checkpoint Queue has the rows for what merged into `dev` since. A PR adds its own row there, or updates the row it belongs to and adds its number to that row's PR cell. Dependabot PRs add none: the checkpoint folds each one into a commit that has a row in Divergences.
- The next checkpoint moves those rows into Divergences and empties the table.
- Commits in the stack do not change the ledger. The checkpoint takes each PR's row change out of its commit, and the checkpoint commit writes the whole ledger.
- A row's identity is its commit. Commit(s) holds the commit's 8-character hash as a backticked link to its full commit URL (``[`2dc9ec5b`](commit URL)``), and each checkpoint refreshes it, because a rebase changes every hash. Use the same 8-character backticked link format for commit mentions across `_fork/`.
- Every row has a Kind. [Kinds of divergence](#kinds-of-divergence) defines them.
- A PR changes only the Checkpoint Queue: it adds a row, or edits one that is still there. A change to a row already in Divergences is a `follow-up` row.
- Upstream holds links to upstream PRs or N/A, and nothing else. Link every `substrate#N` mention across `_fork/` as `[substrate#N](https://github.com/agent-substrate/substrate/pull/N)`.
- Cells stay short. Notes is a few words, and longer text goes in a numbered note right under the table.
- Depends on is never blank. It holds 8-character hashes in backticks from Divergences, the `#N` of a row in the Checkpoint Queue, or N/A. A fork ops row never depends on a row of another kind.
- Every row names a maintainer, who drives the change's upstream PRs or tracks the row when an upstream PR has an external author.
- Only a checkpoint edits the Base section.
- The Checkpoints section is the log of checkpoints, newest first. Only a checkpoint writes it. Each row links that checkpoint's report.
- Every row has an Added Date, the day the change entered the fork. A commit's own date changes at every checkpoint, so the ledger keeps it. A soft row older than a month is flagged at the next checkpoint.
- There is no cap on rows. A maintainer looks at the growth at each checkpoint.
- Each version branch carries its own ledger.

`python3 _fork/tools/checkpoint.py` is the checkpoint helper. Its `plan`, `regroup`, `rebase`, `check`, `report`, and `seal` commands run a checkpoint. `verify-ledger` checks the ledger's format, and with `--base` it also checks the hashes in Divergences against the stack. `stamp` rewrites those hashes after commits were amended or signed again. `sign-off` is interactive and human-only: it marks the newest report `finalized`, re-checks the ledger, prompts for confirmation, and amends the checkpoint commit with `Signed-off-by`. A PR author never has to run it.

## Pull requests

- A PR targets `dev`. A backport targets the older `substrate-X.Y` branch it fixes.
- Squash is the only merge method. Each PR becomes one commit whose title ends in its PR number, `(#N)`. Do not edit the number out.
- Every PR adds a row to the ledger's Checkpoint Queue, or updates the row it belongs to. Dependabot PRs are the exception.
- A change that upstream could take goes upstream first when possible.

### Classification

Every PR declares exactly one classification in its description:

1. `upstream-first`: a general bug fix, performance improvement, or extensibility hook that should land upstream first, or at the same time. Its fork PR is a cherry-pick of the upstream change onto `dev`.
2. `upstream-candidate`: a change developed in this fork that is generally useful and planned for upstream once validated.
3. `fork-only`: an RL-specific feature, experiment, benchmark, temporary workaround, or fork ops change that is not meant for upstream right now.
4. `upstream-sync`: code upstream has already merged. That is a cherry-pick of an upstream commit the base does not include yet, or cleanup that removes fork code upstream has absorbed.

The classification describes the PR. The Kind in the ledger row says how long the change is expected to stay.

Dependabot PRs carry no classification, because Dependabot writes the PR description. The Fork Policy Check skips them.

### What CI checks

The Fork Policy Check runs on each PR. It fails when the PR:

- targets `upstream-main`;
- does not have exactly one classification checked;
- does not change the ledger's Checkpoint Queue: every PR adds a row there or updates one;
- adds or edits a queue row that is not well formed;
- changes what only a checkpoint writes in the ledger: the Divergences table, Base, or Checkpoints.

The check also warns, without failing, when no row in the queue lists the PR's number. Open the PR first, then push the row with its number. Reviewers check the other rules.

## Code and directory isolation

Keeping the fork's changes in few places is what makes a rebase onto a new release, and sending a change upstream, cheap.

### Fork-owned directories

- `_fork/` holds what the fork owns: these docs, the ledger, `tools/`, and `extern/` for out-of-repo code that a feature needs. Upstream has no such directory, so files here never conflict.
- `rl/`, `benchmarks/rl/`, and `benchmarking/rl/` are for standalone RL components and benchmarks that do not need to live inside core packages.
- Files that GitHub or agent tools look for in fixed places stay there: `.github/`, `.agents/`, `README.md`, and `AGENTS.md`.

Code under `_fork/extern/` needs a ledger row like any feature.

### Changes inside upstream's code

Many RL features and performance changes have to edit core components directly. That is expected.

For a change meant for upstream (`upstream-candidate` or `upstream-first`):

- Edit the core component in place.
- Keep the change single-purpose and free of RL-only coupling, so it can be cherry-picked onto upstream's `main`.
- Avoid reformatting, import reordering, and unrelated refactors in upstream's files. They cause conflicts at every checkpoint.

For a `fork-only` addition inside a core package:

- Put the new code in a separate file in the same package, named `rl_*.*` or `*_rl.*`.
- Keep the edit to upstream's file to a small hook, interface call, or config check.
- Mark that edit with a `FORK-ONLY(substrate-rl)` comment.

Never mix `fork-only` edits and edits meant for upstream in one PR.

### The FORK-ONLY marker

Every fork-only edit to one of upstream's files carries a comment, so that `git grep "FORK-ONLY(substrate-rl)"` lists them all:

```text
// FORK-ONLY(substrate-rl): <short reason>
```

Use `# FORK-ONLY(substrate-rl): ...` in YAML, Python, and shell files, and `<!-- FORK-ONLY(substrate-rl): ... -->` in Markdown.

## Checkpoints

A checkpoint is the only time a version branch moves, or a new one is created.

- What it does: it moves the new commits on `dev` into their layers, squashes follow-ups into the commits they change, rebases the stack when the base moves, leaves out what upstream has absorbed, and rewrites the ledger in the checkpoint commit.
- Cadence: no fixed SLA or rotation. Checkpointing happens at Substrate releases and as needed, initiated by any maintainer signaling the others.
- Promotion gate: because promoting a version branch requires force-pushing, there is no PR merge gate. Promotion is at the approving maintainer's discretion after CI on `sync/preview-*` and any needed local validation, recording any failing lane in the checkpoint report.
- A checkpoint must not run on its own. A human maintainer fronts each one together with their AI agent. The guide [lists the maintainers](README.md#maintainer-disclaimer) and [says why](README.md#checkpoints-need-a-human-maintainer) this is a rule.
- The agent does the mechanical work and writes a report. It flags and does not decide. Its own ledger edits go in the checkpoint commit and nowhere else.
- The maintainer reviews the flagged changes with their owners, re-runs regression tests as needed, looks at how the ledger has grown, gives the final approval, and pushes. Nothing moves without that approval.
- Sorting commits into layers without moving the base must not change any file outside the ledger.
- After a checkpoint, `dev` is reset to the version branch, and the rebase command is posted on every open PR.
- Owners re-check the features a checkpoint flags.
- A change upstream merged does not leave the fork by itself. When the new base has a row's upstream PRs, the checkpoint proposes dropping the commit and does not replay it. The agent compares the fork's change with upstream's version, and the maintainer confirms.
- A change upstream did not merge is never dropped to get past a conflict. It is resolved, or the checkpoint stops. Dropping it is the maintainer's decision, and the report gives their reason.
- The stack is built after it moves. A commit that replayed without a conflict and still broke the build is fixed in that commit and named in the report.
- Every checkpoint leaves a record: a report under [`checkpoints/`](checkpoints/), committed in the checkpoint commit, and one row in the ledger's [Checkpoints](divergence.md#checkpoints) section.

## Dependabot

- Version updates are off.
- For a security fix in a module upstream owns, cherry-pick upstream's own bump onto `dev` through a PR when there is one. The checkpoint whose base includes it proposes dropping it.
- A bump upstream does not have yet is a row of Kind `override`. It is flagged at every checkpoint until the base has the fix.
- A bump of a fork-owned module or workflow is squashed into the commit that owns it at the next checkpoint.
- Dependabot PRs add no row to the Checkpoint Queue. The checkpoint folds each one into the commit that owns the dependency, or into the dependency overrides commit.
- Whether Dependabot stays on for the fork's own modules under `_fork/extern/` and for its own workflows is not decided.

## Upstreaming

- Open an upstream issue early for a non-trivial feature or design change, to agree with upstream's maintainers before polishing a large PR.
- Keep an upstream PR self-contained. It must build, pass tests, and make sense on upstream's `main`, with no fork-only packages, no `FORK-ONLY` markers, and without the ledger file.
- When an upstream PR is opened, its URL goes in the Upstream cell of the change's ledger row. For a row still in the Checkpoint Queue, edit the row. For a row already in Divergences, that is a small PR that adds a `follow-up` row with the URL.

For the git commands, see [upstreaming.md](upstreaming.md).

[substrate#3824]: https://github.com/agent-substrate/substrate/pull/3824
[substrate#4331]: https://github.com/agent-substrate/substrate/pull/4331
