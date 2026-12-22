# substrate-rl fork guide

[gke-labs/substrate-rl](https://github.com/gke-labs/substrate-rl) is a soft fork of Substrate for RL work. It aims to keep a short, readable list of changes on top of stable Substrate releases, so that they can eventually go upstream and drop out of the fork.

The fork lives as long as its longest-running change. Most changes are expected to be merged upstream within ~1 month. Exceptions will be called out in the [Fork Divergence Ledger](divergence.md).

Substrate is [agent-substrate/substrate](https://github.com/agent-substrate/substrate), which this guide calls upstream. RL is short for Reinforcement Learning.

Read "Start here", then the section for what you do in this repository.

| File | What it is |
| :-- | :-- |
| [divergence.md](divergence.md) | The ledger: every change the fork carries |
| [policy.md](policy.md) | The rules, as a reference |
| [upstreaming.md](upstreaming.md) | Git commands for sending a change upstream |
| [tools/checkpoint.py](tools/checkpoint.py) | The helper used at checkpoints |
| [tools/api_audit/](tools/api_audit/) | The helper that audits state, schema, and API divergences |

## Start here

### Branches

Each supported Substrate version will have its own branch in the fork, currently `substrate-1.1` and `substrate-1.0`. A branch is a short stack of fork commits on top of a stable Substrate release. PRs will merge into a separate `dev` branch, which is rebased on top of a `substrate-*` branch.

For example, a workflow for the `substrate-1.1` branch looks like so:

```mermaid
flowchart TD
    U["Substrate release\nfor example v1.1.0"]
    V["substrate-1.1\nlocked: the release plus the fork stack\nmoves only at approved checkpoints"]
    D["dev\nwhere every PR merges to; squash-only"]
    P["temporary branch\ndry run of the next checkpoint"]

    U --> V
    V --> D
    D -. "reconcile" .-> P
    P == "maintainer approves" ==> V
```

Which versions are supported follows user needs. 1.0 stays because some users may still be on it. 1.1 is the upcoming latest, starting on v1.1.0-rc.1 and moving to v1.1.0 once upstream finalizes it. Once users have moved on, 1.0 can be dropped or receive reduced support.

A few more facts about the branches:

- `dev` is the default branch, and it sits on the newest `substrate-*` branch.
- A `substrate-*` branch is called a version branch. It is what you build and run.
- The Substrate release under a version branch is called its base, and the fork's commits on top are called its stack.
- The temporary branch in the diagram is named `sync/preview-YYYY-MM-DD`.
- `upstream-main` is a read-only copy of upstream's `main`.

There is no `main` branch.

### Checkpointing

A **checkpoint** happens whenever we move or create a Substrate version branch. This happens at every Substrate release, and as needed in between.

During this process, forked commits are squashed, tidied up, then rebased on top of the new branch. Whatever upstream has absorbed is not dropped unseen: the checkpoint proposes dropping it, the agent compares the fork's change with upstream's version, and the maintainer confirms.

Every checkpoint leaves a record. The ledger's [Checkpoints](divergence.md#checkpoints) section lists each one, with what was absorbed and what was dropped. Each checkpoint also has its full report as a file under [`checkpoints/`](checkpoints/).

[The stack](policy.md#the-stack) in the policy shows what a branch looks like after a checkpoint. [Running a checkpoint](#running-a-checkpoint) lists the kinds of run: release, routine, and dry run.

#### Maintainer Disclaimer

A maintainer fronts this process along with an AI agent. The agent does the mechanical work, such as squashing and resolving merge conflicts, then writes the report. The maintainer then reviews the flagged changes with their owners, re-runs regression tests as needed, and gives the final approval. This officially swaps the `dev` branch over to the new version.

Fork maintainers are tasked with this job. See [MAINTAINERS.md](../MAINTAINERS.md) for the current list of fork maintainers.

**Maintainers must be humans and do human jobs.** See section ["Checkpoints Need a (Human) Maintainer"](#checkpoints-need-a-human-maintainer) for more details.

### Lifecycle of a Change

```mermaid
flowchart LR
    A["PR"] --> B["dev"]
    B -- "checkpoint" --> C["version branch"]
    C -- "upstream merges it" --> D["Substrate release"]
    D -- "next checkpoint" --> E["retired"]
```

1. You open a PR into `dev` and fill out `## Fork Ledger Metadata (Required)` in the PR description (never editing `_fork/divergence.md`). CI validates the fields and labels the PR with `kind/*` and `checkpoint/pending`.
2. The PR is squash-merged, so it becomes one commit on `dev`.
3. The next checkpoint fetches the pending PRs' metadata (`checkpoint.py populate-prs`), moves each commit into its place in the stack, updates the version branch, and writes the rows into the ledger's Divergences table in the checkpoint commit. Pushing the `substrate-rl-*` checkpoint tag swaps `checkpoint/pending` to `checkpoint/<tag>` on every included PR.
4. The change goes upstream as its own PR, when upstream can take it.
5. Once a Substrate release includes it, the next checkpoint proposes dropping the commit and its row. The agent compares the fork's change with upstream's version, the maintainer confirms, and the checkpoint report and the ledger's Checkpoints section record it.

This model has costs: history is squashed, branches are force-pushed, and every checkpoint needs a person. [Tradeoffs](#tradeoffs) explains each one.

## Commitments

To keep the fork healthy without interfering with upstream Substrate's maintainability, we will uphold these commitments:

- **Every change is auditable in the [ledger table](divergence.md).** Each row reflects a change and lists its maintainer, who drives the upstream PRs or tracks the row if an upstream PR has an external author.

- **Changes are built to go upstream.** Feature commits should hold little to no fork-only code, so the same commit can be opened as one or more upstream PRs. Bundled commits are tracked PR-by-PR in the ledger and handled via partial absorption at checkpoints.

- **The fork follows stable Substrate releases.** It's meant to be rebased onto each one and drop what upstream has taken.

- **A maintainer must recognize the backlog at every checkpoint.** This way, bloating the fork never goes unseen. Changes that conflict are flagged to their maintainers to be fixed or removed altogether.

- **Fork ops code stays out of Substrate's way.** This includes CI, release, and policy changes, which sit in their own commits. We refer to these commits as **fork ops** commits.

## If you use the fork

- Build from a version branch, such as `substrate-1.1`. Do not build from `dev`, which holds PRs that have not been through a checkpoint.
- Pin a commit or a tag, not the branch. A version branch is force-pushed at each checkpoint, so `git pull` on an older clone will not fast-forward.
- Each checkpoint tags the new tip as `substrate-rl-X.Y-YYYY-MM-DD` (matching the `substrate-X.Y` branch). Those tags publish fork images and `kubectl-ate` binaries (see [Releases and security bumps](#releases-and-security-bumps)).
- To see what differs from upstream, read the [ledger](divergence.md). Its Base section names the Substrate release the branch sits on.

| Branch | Base | Status |
| :-- | :-- | :-- |
| `substrate-1.1` | v1.1.0-rc.1, moving to v1.1.0 when it ships | The current line |
| `substrate-1.0` | Upstream's 1.0 release line | The older line. It takes fixes only. |

[Branches](#branches) says which versions are supported and why. Each version branch carries its own ledger.

## If you contribute

### Before you start

Contributions need a [Contributor License Agreement](https://cla.developers.google.com/about) (CLA). You or your employer keep the copyright. The CLA gives permission to use and redistribute the contribution as part of the project. If you have signed the Google CLA before, for any project, you probably do not need to sign again. Check or sign at <https://cla.developers.google.com/>.

This project follows [Google's Open Source Community Guidelines](https://opensource.google.com/conduct/).

### Does the change belong here?

A fix or improvement that is not specific to RL should go upstream first. If the fork needs it before upstream ships it, open the same change here too.

### Open the PR

- Target `dev`. A fix for the newest version also goes to `dev`, and a checkpoint brings it to the version branch.
- A fix for an older version targets that version's branch, for example `substrate-1.0`.
- Do not target the newest version branch or `upstream-main`.

### What a PR needs

- One purpose.
- A completed `## Fork Ledger Metadata (Required)` block in the PR description (`Kind`, `Upstream`, `Depends on`, `Notes`, and optional `Maintainer` / `Description`). Leave `_fork/divergence.md` untouched: only checkpoints edit it. CI checks this and mirrors `Kind` to a `kind/*` label plus `checkpoint/pending`.
- One `Kind` from [policy.md](policy.md#kinds-of-divergence): `fork ops` for what the fork needs to exist, such as CI and these docs, and `soft` or `hard` for a feature. A change that needs both fork ops and a feature is two PRs.
- The `Kind` `follow-up` when the PR fixes or updates an existing change (a commit hash in `Divergences` or an earlier pending `#N` PR on `dev`). Name that single target in `Depends on`, and the checkpoint squashes the PR into that commit.
- A `FORK-ONLY(substrate-rl)` comment on each fork-only edit to one of upstream's files.
- If the PR has `breaking` or `addition` state, schema, or API findings, check `fork-pg-migration` (for Postgres migrations or `pkg/postgressetup/setup.sql`) and/or `api-schema-divergence` (for other `breaking`/`addition` surfaces) in the PR description with a short reason or changelog summary. CI fails without them and stays silent on `trivial` edits; [policy.md](policy.md#state-schema-and-api-lock-in) defines the change types and upgrade implications.

### What happens after review

The PR is squash-merged. GitHub puts the PR number at the end of the commit title, as `(#N)`, and `checkpoint.py populate-prs` uses that number to pull the PR's Fork Ledger Metadata at the next checkpoint.

The commit then sits on `dev`. At the next checkpoint it moves to the end of its layer, or is squashed into the commit it follows up on.

### After a checkpoint

A checkpoint resets `dev`, so every open PR needs a rebase. A maintainer posts the exact command on each open PR. It looks like this:

```bash
git fetch origin
git rebase --onto origin/dev <old-dev-sha>
git push --force-with-lease
```

### The CLA check on upstream commits

The `cla/google` check fails on a PR that cherry-picks upstream commits. Upstream takes contributions under the Developer Certificate of Origin, not the Google CLA, so its authors may have no CLA on file. That failure is expected and does not block the merge.

The reviewer confirms that each commit without a CLA is an unmodified upstream commit. Anything written for this fork needs the CLA.

## If you own a carried feature

You own a change when your handle is in the Maintainer column of its ledger row.

- You drive its upstream PR. Record its URL so the next checkpoint sees it: if the fork PR has not been checkpointed yet, edit `- **Upstream:**` directly in its GitHub PR description; if it is already in Divergences, include the URL in a `follow-up` PR's `- **Upstream:**` field or tell the maintainer at the next checkpoint.
- Know its kind. A soft change is flagged once it has been in the fork for more than about a month. A hard change is looked at again at every checkpoint. [policy.md](policy.md#kinds-of-divergence) defines both.
- When a Substrate release includes your change, the next checkpoint proposes dropping the commit, and compares your change with what upstream merged. Read that comparison in the report: if upstream's version lacks something the fork needs, say so before the maintainer confirms. Then the change is retired.

### When a checkpoint flags your feature

A checkpoint flags a change when it could not be carried over mechanically. The report says why:

- Another fork PR changed how it works.
- Upstream changed the code under it, and the conflict was resolved by hand.
- Its upstream PR was closed without merging.

Read the resolution, confirm it or fix it, and test the feature again. Do this even when CI is green. A clean rebase does not prove the feature still works.

## If you maintain

[Checkpointing](#checkpointing) says what a checkpoint is, and [Maintainer Disclaimer](#maintainer-disclaimer) lists the maintainers.

### Reviewing PRs

- The PR targets the right branch.
- `## Fork Ledger Metadata (Required)` is filled in with the right `Kind`, `Upstream`, `Depends on`, and `Notes` (and `_fork/divergence.md` is untouched).
- A fork ops change does not depend on a feature.
- There is a plan for upstream: a link to the upstream PR, or a clear reason in `Notes`.
- Check the PR's change type (`breaking`/`addition`) and `State, Schema, and API Impact` declaration against the Fork Policy Check job summary before merging ([policy.md](policy.md#state-schema-and-api-lock-in)).
- Squash-merge, and keep `(#N)` in the title.

### Running a checkpoint

There are three kinds of run:

| Kind | Base | When |
| :-- | :-- | :-- |
| Routine | Stays the same | As needed, to bring new `dev` commits to the version branch |
| Release | Moves to a new Substrate release | At every Substrate release |
| Dry run | Either | Any time. It builds a preview and a report, and nothing moves. |

1. Start an agent with the `fork-checkpoint` skill. Say which version branch, which kind of run, and the new base if it moves.
2. The agent sorts the new commits into layers, rebases the stack if the base moves, runs the checks, and writes the report. It leaves the result on a local branch named `sync/preview-YYYY-MM-DD` and stops.
3. Push the preview branch so CI runs on it.
4. Read the report under [`checkpoints/`](checkpoints/) (following [`TEMPLATE.md`](checkpoints/TEMPLATE.md)). It records metadata, Validation, Absorbed by upstream, Dropped by decision, Carried Over (every commit in the new stack, noting conflicts, check failures, and partly absorbed rows), API Changes (state, schema, and API divergences sorted `breaking` -> `addition` -> `trivial`), an Active stack snapshot matching the ledger's Divergences table, and Additional Notes.
5. Confirm each absorbed change: the report says how the fork's change differs from upstream's version. A change upstream never merged is dropped only by your decision, with your reason in the report. Go through every flagged item with its owner, and confirm each row the agent drafted. The agent never decides these.
6. Re-run regression tests as needed, and check that CI is green on the preview.
7. Promote. Tag the old tips of the version branch and `dev` under `archive/`. Push the new stack to the version branch and tag it `substrate-rl-X.Y-YYYY-MM-DD`. Pushing that tag runs `.github/workflows/fork-checkpoint-labels.yml`, which swaps `checkpoint/pending` to `checkpoint/<tag>` on every PR listed in the report's `- Included PRs:` header. Reset `dev` to it. Post the rebase command on every open PR.

Only maintainers push to a version branch or reset `dev`.

The [helper](tools/checkpoint.py) does the git work of these steps: `populate-prs`, `plan`, `regroup`, `rebase`, `check`, `report`, and `seal`. The agent runs them, checks each result by eye, and resolves what the helper cannot decide. The helper never pushes. A human maintainer can run `sign-off [branch ...]` to flip the report to `finalized`, verify the ledger, and amend the checkpoint commit with `Signed-off-by`; it requires an interactive terminal and refuses to run otherwise.

Signing the commits again changes their hashes, and so does any rebase. Before you push the version branch, run `stamp --base <base>` if the hashes changed, amend the checkpoint commit, and make sure `verify-ledger --tidy --base <base>` passes.

### Know the batch and the features

Before approving, look over everything that landed on `dev` since the last checkpoint, and at how the ledger is growing. There is no cap on rows. Seeing that growth and signing off on it is your job, not the agent's. [Tradeoffs](#checkpoints-need-a-human-maintainer) says why.

You have to know a flagged feature well enough to judge its conflict resolution. If you do not, pull in its owner.

### Upstream releases

- A new release of a supported minor: run a release checkpoint on that version branch.
- A new minor: run a release checkpoint that moves `dev` onto it, then cut a new `substrate-X.Y` from the result. Older version branches are not rewritten for that.
- Dropping a version: tag its tip under `archive/` and delete the branch.
- `substrate-1.0` is also stacked from Checkpoint 0 (on Upstream's `release-1.0` line). It takes fixes via PRs and is dropped once users move to 1.1.

### Getting an upstream change early

Cherry-pick the upstream commit onto `dev` through a normal PR with `Kind: soft` and the upstream PR link in `- **Upstream:**`. Every commit on `dev` comes from a PR, and an upstream cherry-pick is no exception. The release checkpoint whose base includes it proposes dropping it, and the maintainer confirms.

When cherry-picks are no longer enough, a maintainer can checkpoint onto a chosen commit of upstream's `main`. The base goes back to a release once one includes that commit.

### Releases and security bumps

- Fork images (`ghcr.io/gke-labs/substrate-rl/<image>:substrate-rl-X.Y-YYYY-MM-DD`) and `kubectl-ate` binaries publish from `substrate-rl-X.Y-YYYY-MM-DD` tags via `.github/workflows/release.yaml`, restricted by a repository tag ruleset on `substrate-rl-*`.
- Record-based `ate-setup deploy --config` redeploys are not supported on checkpoint tags (upstream's upgrade check requires semver); re-run `ate-setup deploy` with flags directly.
- On the first push of a new GHCR package, flip its visibility from private to public as a repo admin (or ask a `gke-labs` org admin if org policy restricts package visibility changes).
- Go consumers pin fork commits via Go pseudo-versions (`v0.0.0-...`), which stay reachable on GitHub through the checkpoint tags.
- Before cutting a release, verify every `breaking` and `addition` row in the latest checkpoint report's `## API Changes` table (populated by `checkpoint.py report` and vetted with the `fork-api-audit` skill) is resolved or confirmed, and copy the public-safe API and upgrade items into the release notes.
- For a security bump, cherry-pick upstream's own bump when there is one. Otherwise it becomes a row of kind `override`, and stays flagged until the base has the fix.

## If you are an AI agent

Read [`.agents/rules/fork-policy.md`](../.agents/rules/fork-policy.md) first. Three skills cover the fork's own work:

- [`fork-checkpoint`](../.agents/skills/fork-checkpoint/SKILL.md): the mechanical side of a checkpoint.
- [`fork-api-audit`](../.agents/skills/fork-api-audit/SKILL.md): auditing PR or checkpoint state, schema, and API divergences (`api_audit` + independent diff review) and vetting the checkpoint report's `## API Changes` table.
- [`fork-upstream-pr`](../.agents/skills/fork-upstream-pr/SKILL.md): preparing a branch for an upstream PR.

Agents do the mechanical work. They never push, never decide a flagged item, and never pick a Kind.

## Tradeoffs

### Checkpoints Are Lossy

Each checkpoint squashes follow-up fixes into the commit of the feature they belong to, then replays every diverged commit on top of the new Substrate release.

In this new branch, the diverged commits are no longer the same as either the pre-checkpoint commits or the commits that are being proposed to upstream Substrate. Each replay is also a chance to resolve a conflict incorrectly and break a feature without anyone noticing. The longer a divergence is carried, the more replays it goes through, further amplifying the problem.

The alternative is a single append-only, no-force-pushed branch, which is what the fork had prior to this model. It keeps a perfectly accurate history, but the fork's changes end up mixed into large merge commits and can no longer be read as a list. The perfect history also accumulated so much that each merge PR ends up having hundreds of commits with thousands of files, overloading GitHub's PR reviewing.

This design is a trade-off from that: we give up the accurate history to gain a maintainable and auditable fork history. The real fix is to get these changes upstreamed quickly, so that they leave the fork.

What softens this: the PRs stay on GitHub, old branch tips stay reachable through tags, and owners test their features again when a checkpoint flags them.

### Branches Get Force-Pushed

A checkpoint replaces the version branch and `dev` instead of merging into them. This means after every checkpoint, all open PRs will need a rebase afterwards. Replacing `dev` also implies force-pushing it.

Keeping the branches append-only would mean bringing upstream in through merge PRs. The first of those was too large to review in one piece and had to be split.

To limit when force pushing happens, we will only permit it while creating a checkpoint, which is hopefully once per Substrate release. Each checkpoint always leaves the new branch in a clean, linear state that is easy to audit and synchronize with the [ledger doc](divergence.md).

A routine checkpoint between releases force-pushes too. Anyone who builds from the fork should pin a commit or a tag, not a branch.

### Checkpoints Need a (Human) Maintainer

As part of this design, **a checkpoint must not run on its own**. A (human) maintainer has to front each one along with their AI agent: they review the flagged changes with their code owners, re-run regression tests as needed (ideally on their own GKE compute), and give the final approval. If no maintainer picks a checkpoint up in time, the fork will fall behind upstream and become stale.

Because of this, the divergence can only grow if a maintainer looks at that growth at each checkpoint, recognizes the extent of it, then signs off on that. Making them recognize the extent is the point, because it forces them to acknowledge the incoming burden of keeping that divergence around.

By handing this task to an autonomous AI agent, we implicitly allow the fork to spiral out of control and decay into a state that is totally incomprehensible.

### Checkpoints Get No SLA

There is no fixed SLA or rotation for checkpointing. Any maintainer kicks one off as needed by signaling the others. If the fork goes stale, that likely signals that we don't need it anymore.

There is also no PR merge gate on GitHub for promoting a checkpoint, because moving a version branch requires force-pushing. Promotion is at the approving maintainer's discretion: they push `sync/preview-*` for CI, run any extra validation needed locally, record any failing lane in the checkpoint report, coordinate with the team as needed, and sign off on the checkpoint commit.

### Tracking Releases Instead of Upstream Main

In these docs, "release" includes release candidates — any tagged cut off Substrate's release line rather than `main`. Tracking releases instead of chasing `main` is an intentional choice to keep maintenance burden low and avoid constant rebase churn from unreleased upstream commits.

When the fork needs a commit that only lives on upstream `main`, prefer cherry-picking it onto `dev` as a `soft` change (like [substrate#2853](https://github.com/agent-substrate/substrate/pull/2853)) rather than moving the branch base. Basing a branch directly on an upstream `main` commit is an exception, returning to a tagged release once one includes that commit.

## Glossary

- **Upstream**: agent-substrate/substrate, the project this fork comes from.
- **Base**: the Substrate release a version branch sits on. The ledger records it.
- **Stack**: the fork's commits on top of the base.
- **Layer**: a part of the stack. The order is fork ops, features, dependency overrides, then the checkpoint commit. A row's kind tells its layer.
- **Ledger**: [divergence.md](divergence.md). Its Divergences table has one row per commit in the stack, and its Checkpoint Queue links to merged PRs labelled `checkpoint/pending` awaiting the next checkpoint.
- **Kind**: how long a change is expected to stay: `fork ops`, `soft`, `hard`, or `override`. A PR's row can also be a `follow-up`. [policy.md](policy.md#kinds-of-divergence) defines each.
- **Checkpoint**: the approved step that moves a version branch.
- **Checkpoint record**: what a checkpoint leaves behind. One row in the ledger's [Checkpoints](divergence.md#checkpoints) section, and its report under [`checkpoints/`](checkpoints/).
- **Absorbed**: upstream merged the change, and the new base has it. The fork's commit is left out at the checkpoint, once the maintainer confirms.
- **Checkpoint commit**: the last commit of the stack. It holds the ledger's Divergences table and its Base section, and it carries the approving maintainer's `Signed-off-by`.
- **Reconcile**: an agent's run of a checkpoint. The reconcile agent is the AI agent a maintainer runs for it.
- **Flagged**: needs a person's decision before the checkpoint is approved.
- **Owner**: the person named in a row's Maintainer column.
