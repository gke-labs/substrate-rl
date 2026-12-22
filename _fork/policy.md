# Fork policy

The rules for gke-labs/substrate-rl, a soft fork of [agent-substrate/substrate](https://github.com/agent-substrate/substrate) for Reinforcement Learning (RL) workloads. The fork has two goals: move fast on RL features, and send what is generally useful upstream with little friction.

This file is a reference. The [fork guide](README.md) explains the model and defines the terms.

## Branches

| Branch | Purpose | Who writes |
| :-- | :-- | :-- |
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
- `follow-up` is used only on PRs (never as a permanent Divergences row). The PR updates a change already in Divergences or an earlier pending PR on `dev`. Its `Depends on` names that single target (`8`-char commit hash or `#N`). The checkpoint squashes the code change into that target's commit, copies any new upstream PR links onto that row, and does not carry a separate follow-up row over.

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
- Pending PRs merged into `dev` (or a backport branch) since the last checkpoint are tracked via their PR descriptions (`## Fork Ledger Metadata (Required)`) and the `checkpoint/pending` GitHub label, linked from the Checkpoint Queue section of [divergence.md](divergence.md). PRs never edit [divergence.md](divergence.md), so concurrent PRs do not conflict on the ledger.
- At the next checkpoint, `checkpoint.py populate-prs` (or `plan` implicitly) reads those merged PRs' metadata, `seal` writes their rows into Divergences, and pushing the `substrate-rl-X.Y-YYYY-MM-DD` tag triggers `.github/workflows/fork-checkpoint-labels.yml` to swap `checkpoint/pending` to `checkpoint/<tag>` for the PRs listed in the report's `- Included PRs:` header.
- Commits in the stack do not change the ledger. Only the checkpoint commit writes its tables.
- A row's identity is its commit. Commit(s) holds the commit's 8-character hash as a backticked link to its full commit URL (``[`2dc9ec5b`](commit URL)``), and each checkpoint refreshes it, because a rebase changes every hash. Use the same 8-character backticked link format for commit mentions across `_fork/`.
- Every row has a Kind. [Kinds of divergence](#kinds-of-divergence) defines them.
- Upstream holds links to upstream PRs or N/A, and nothing else. Link every `substrate#N` mention across `_fork/` as `[substrate#N](https://github.com/agent-substrate/substrate/pull/N)`.
- Cells stay short. Notes is a few words (<= 100 chars), and longer text in Divergences goes in a numbered note right under the table.
- Depends on is never blank. It holds 8-character hashes in backticks from Divergences, the `#N` of another pending PR, or N/A. A fork ops row never depends on a row of another kind.
- Every row names a maintainer, who drives the change's upstream PRs or tracks the row when an upstream PR has an external author.
- Only a checkpoint edits the Base section.
- The Checkpoints section is the log of checkpoints, newest first. Only a checkpoint writes it. Each row links that checkpoint's report.
- Every row has an Added Date, the day the change entered the fork (captured from the PR merge date at its first checkpoint). A commit's own date changes at every checkpoint, so the ledger keeps it. A soft row older than a month is flagged at the next checkpoint.
- There is no cap on rows. A maintainer looks at the growth at each checkpoint.
- Each version branch carries its own ledger.

`python3 _fork/tools/checkpoint.py` is the checkpoint helper. Its `populate-prs`, `plan`, `regroup`, `rebase`, `check`, `report`, and `seal` commands run a checkpoint. `parse-pr-meta` validates PR metadata JSON (used by CI). `verify-ledger` checks the ledger's format, and with `--base` it also checks the hashes in Divergences against the stack. `stamp` rewrites those hashes after commits were amended or signed again. `sign-off` is interactive and human-only: it marks the newest report `finalized`, re-checks the ledger, prompts for confirmation, and amends the checkpoint commit with `Signed-off-by`. A PR author never has to run it.

## Pull requests

- A PR targets `dev`. A backport targets the older `substrate-X.Y` branch it fixes.
- Squash is the only merge method. Each PR becomes one commit whose title ends in its PR number, `(#N)`. Do not edit the number out.
- Every PR fills in the `## Fork Ledger Metadata (Required)` block in its description rather than editing `_fork/divergence.md`. Dependabot PRs are the exception.
- A change that upstream could take goes upstream first when possible.

### Fork Ledger Metadata

Every PR fills out the `## Fork Ledger Metadata (Required)` fields in its description:

- **Kind** (required): one of `fork ops`, `soft`, `hard`, `override`, or `follow-up` ([Kinds of divergence](#kinds-of-divergence)). `.github/workflows/fork-pr-labels.yml` mirrors this value to a `kind/*` label and applies `checkpoint/pending` on PRs targeting `dev` or `substrate-*`.
- **Upstream** (required): `N/A`, or comma-separated `[substrate#N](https://github.com/agent-substrate/substrate/pull/N)` links / full upstream PR URLs.
- **Depends on** (defaults to `N/A`): `N/A`, comma-separated backticked 8-char hashes from `Divergences`, or pending `#N` PR numbers. Required to name exactly one target when `Kind` is `follow-up`.
- **Notes** (required, <= 100 visible chars): short reason or context for the ledger row (why carried, upstream plan, or follow-up scope).
- **Maintainer** (optional): defaults to `@<author>`, or comma-separated `@handle`s.
- **Description** (optional, <= 60 visible chars): defaults to the PR title (override when the PR title exceeds 60 chars).

Dependabot PRs carry no Fork Ledger Metadata block, because Dependabot writes the PR description. The Fork Policy Check skips them.

### What CI checks

The Fork Policy Check runs on each PR (calling `checkpoint.py parse-pr-meta`). It fails when the PR:

- targets `upstream-main`;
- is missing or has an invalid `Kind`, `Upstream`, `Depends on`, `Notes`, `Maintainer`, or `Description` field in its Fork Ledger Metadata block (including a `follow-up` PR that does not name exactly one target, a `fork ops` PR depending on a non-`fork ops` row, or an unlinked `substrate#N` mention);
- edits `_fork/divergence.md` (only `fork ops` doc/glossary PRs may touch `_fork/divergence.md`, and never its `Divergences`, `Base`, or `Checkpoints` sections or table rows under `Checkpoint Queue`);
- has Postgres migration or `pkg/postgressetup/setup.sql` findings without ``- [x] `fork-pg-migration`: <reason>`` in the PR description;
- has `breaking` or `addition` API/schema findings (protobufs, CRDs/CEL, `model.fga`, snapshot formats, preview gates, CLI flags, or dataplane/router/validation headers or flags) without ``- [x] `api-schema-divergence`: <changelog summary>`` in the PR description.

Trivial edits (such as proto comments, vendored `third_party/` protos, or internal router/dataplane refactors that change no headers or flags) do not warn or fail. Whenever any surface is touched, the workflow writes the full `api_audit` Markdown report into the GitHub Actions job summary without posting PR comments.

The check warns, without failing, when:

- a `soft` PR mixes core upstream files with RL-isolated files;
- `fork-pg-migration` or `api-schema-divergence` is checked even though the PR has no matching `breaking` or `addition` findings.

Reviewers check the other rules.

### State, schema, and API lock-in

Keep `cmd/ateapi/internal/store/atepg/migrations/` upstream-only by default. Substrate forbids `-- +goose Down` migrations and does not enable Goose out-of-order replay, so even an additive fork-only migration poisons sequential `schema_migrations` and is classified `breaking` (returning to upstream requires manual DDL and `schema_migrations` cleanup, or a DB reset); only an unmodified cherry-pick matching upstream `main` verbatim is upgrade-safe (`addition`). If the fork ever genuinely needs a fork-only Postgres schema change before upstream merges it, do not add it to `migrations/` or use high version offsets: introduce a separate Goose provider with its own ledger table (`fork_schema_migrations`, separate advisory lock, and `rl_migrations/` directory) and `rl_`-prefixed additive objects (nullable/defaulted columns, partial indexes, or fork-only tables) so upstream's `schema_migrations` stays clean and future upstream migrations cannot clash on object names.

Additive protobuf tag numbers, CRD/CEL changes, snapshot format changes, preview gates, and CLI flags can also trap clusters off mainline upgrades or change user-facing contracts. `python3 _fork/tools/api_audit` classifies every finding into one of three change types (a PR or branch takes the highest type across its findings: `breaking` > `addition` > `trivial` > `none`):

- **`breaking`**: Active collisions with upstream `main`, destructive schema or wire edits (modifying or deleting migrations, changing or removing protobuf fields/enums/RPCs, removing preview gates or CLI flags, deleting CRDs or snapshot format files), or any fork-only Postgres migration under `cmd/ateapi/internal/store/atepg/migrations/`. Blocks mainline upgrades or switchback without manual cleanup or a DB reset (or breaks live callers/listings if a persisted proto tag collides). PR CI fails unless explicitly declared, and releases must resolve or document the breaking migration step.
- **`addition`**: Additive state, schema, or contract divergences (unclaimed persisted/plugin/ephemeral proto tags, new persisted or external-plugin proto files, unmodified upstream Postgres cherry-picks, `model.fga` edits, CRD/CEL edits, snapshot format or `OverlaySpec` edits, new preview gates, CLI flags, or dataplane/router/validation edits that change headers or flags). Works while unclaimed, but creates switchback cleanup (stripping fork CLI flags or `--preview` gates to avoid fail-closed startup crashes, deleting fork `SandboxConfig` objects or worker-specific durable snapshots) or latent persisted-proto tag-collision risk if dropped later. PR CI fails without a changelog declaration (`api-schema-divergence` or `fork-pg-migration`), and checkpoint reports record each item under `## API Changes` for maintainer sign-off and release notes.
- **`trivial`**: Non-contract edits (proto comment/validation-only edits, non-directive comment-only edits to CRD Go types or `internal/preview/preview.go`, `description`-only edits in generated CRD manifests, vendored `third_party/` protos, new internal ephemeral protos, or internal dataplane/router/validation edits that change no headers or flags). No upgrade or switchback impact; silent in PR CI and auto-marked `Trivial.` in checkpoint reports.

Running `scan --pr` checks only the current PR's commits against its target branch (PR CI runs offline against `HEAD^1..HEAD` without fetching upstream `main`, since `substrate-rl`'s upstream base only advances at checkpoints and failing PRs on moving upstream `main` would be disruptive); running `scan` with no `--base` checks the full divergence stack against the upstream base in `_fork/divergence.md`, and passing `--upstream-main [ref]` checks upstream `main` for collisions. `checkpoint.py report` checks upstream `main` by default at every checkpoint (recording the checked ref under `## Validation` and failing closed if missing unless `--no-upstream-main` is explicitly passed) and embeds the `## API Changes` table directly into the checkpoint report (carrying forward `addition` verdicts only when the finding content digest is unchanged, and marking new, modified, or `breaking` items `**FILL IN**` before `sign-off`), so release notes draw straight from the latest checkpoint report with no separate tracking file or issue. Use the `fork-api-audit` skill on PRs to draft changelog declarations and during checkpoints to review `## API Changes` independently against the full diff.

## Code and directory isolation

Keeping the fork's changes in few places is what makes a rebase onto a new release, and sending a change upstream, cheap.

### Fork-owned directories

- `_fork/` holds what the fork owns: these docs, the ledger, `tools/`, and `extern/` for out-of-repo code that a feature needs. Upstream has no such directory, so files here never conflict.
- `rl/`, `benchmarks/rl/`, and `benchmarking/rl/` are for standalone RL components and benchmarks that do not need to live inside core packages.
- Files that GitHub or agent tools look for in fixed places stay there: `.github/`, `.agents/`, `README.md`, and `AGENTS.md`.

Code under `_fork/extern/` needs a ledger row like any feature.

### Changes inside upstream's code

Many RL features and performance changes have to edit core components directly. That is expected.

For a `soft` change (or any change meant for upstream):

- Edit the core component in place.
- Keep the change single-purpose and free of RL-only coupling, so it can be cherry-picked onto upstream's `main`.
- Avoid reformatting, import reordering, and unrelated refactors in upstream's files. They cause conflicts at every checkpoint.

For a fork-only addition inside a core package (for example in a `hard` change):

- Put the new code in a separate file in the same package, named `rl_*.*` or `*_rl.*`.
- Keep the edit to upstream's file to a small hook, interface call, or config check.
- Mark that edit with a `FORK-ONLY(substrate-rl)` comment.

Never mix fork-only edits and edits meant for upstream in one PR.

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
- Dependabot PRs carry no Fork Ledger Metadata block. The checkpoint folds each one into the commit that owns the dependency, or into the dependency overrides commit.
- Whether Dependabot stays on for the fork's own modules under `_fork/extern/` and for its own workflows is not decided.

## Upstreaming

- Open an upstream issue early for a non-trivial feature or design change, to agree with upstream's maintainers before polishing a large PR.
- Keep an upstream PR self-contained. It must build, pass tests, and make sense on upstream's `main`, with no fork-only packages, no `FORK-ONLY` markers, and without the ledger file.
- When an upstream PR is opened, record its URL so the next checkpoint detects absorption. If the fork PR has not been checkpointed yet, edit its `- **Upstream:**` line directly on GitHub (no follow-up PR needed). If the change is already in Divergences, include the URL in any `follow-up` PR's `- **Upstream:**` field or give it to the maintainer at the next checkpoint.

For the git commands, see [upstreaming.md](upstreaming.md).

[substrate#3824]: https://github.com/agent-substrate/substrate/pull/3824
[substrate#4331]: https://github.com/agent-substrate/substrate/pull/4331
