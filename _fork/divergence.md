# Fork Divergence Ledger

This ledger lists what gke-labs/substrate-rl carries on top of [agent-substrate/substrate](https://github.com/agent-substrate/substrate). The [fork guide](README.md) explains how rows are added and retired, and [policy.md](policy.md#the-ledger) has the rules.

It has two tables:

- **Divergences** is what the fork carries as of the last checkpoint: one row per commit on the version branch, in the same order as `git log`. Only a checkpoint writes it, in the checkpoint commit at the tip of the version branch. A PR never edits it.
- **Checkpoint Queue** has one row per PR merged into `dev` after that. A PR adds its own row there, or updates the row it belongs to. The next checkpoint moves the rows into Divergences and empties the queue.

Keep every cell short, so the tables stay readable on a narrow screen. Only Notes may hold a short sentence, and longer text can use a numbered footnote right under the table.

Dependabot PRs do not add a row to the Checkpoint Queue. The checkpoint folds each one into the commit that owns the dependency, or into the dependency overrides commit, so it ends up under a row in Divergences.

**Checkpoints**, near the end, is the log of checkpoints, newest first: when each one was, which base it moved from and to, what upstream absorbed, what was dropped, and a link to its report. The reports are files under [`checkpoints/`](checkpoints/).

Only a checkpoint edits Divergences, Base, and Checkpoints. On a version branch, the checkpoint commit is the one commit that writes this file's tables: a PR's row change is taken out of its commit when the checkpoint sorts it into the stack. The [glossary](#glossary) at the end explains each column.

## Divergences

| Commit(s) | Description | Kind | Added Date | Upstream | Depends on | Maintainer | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| [`cb0cda65`](https://github.com/gke-labs/substrate-rl/commit/cb0cda6592d3886185d623527088b7b542600bcf) | Fork governance, docs, skills, and checkpoint helper | fork ops | 2026-12-04 | N/A | N/A | @tomergee, @diamondburned | PRs: #8, #9, #10, #25. Lives under `_fork/` |
| [`cdc2dd9e`](https://github.com/gke-labs/substrate-rl/commit/cdc2dd9ebe6ab115cd5ede01cc33fec17f4271e7) | Fork CI and Dependabot config | fork ops | 2026-12-08 | N/A | N/A | @tomergee | PRs: #7, #16, #17. Edits `pr-workflow.yaml` |
| [`2f5762c0`](https://github.com/gke-labs/substrate-rl/commit/2f5762c0d8701eaaada299532b3d19ee0aaba088) | Fork release pipeline | fork ops | 2026-11-23 | N/A | N/A | @diamondburned | Images on ghcr.io. Still names the earlier fork's repo |
| [`e1b61484`](https://github.com/gke-labs/substrate-rl/commit/e1b61484c2cbf12fdc0e6960c94d0c766831eab6) | Opt-in warm actor route cache in atenet | soft | 2026-11-19 | [substrate#3823](https://github.com/agent-substrate/substrate/pull/3823) | N/A | @diamondburned | Closed; replaced by [substrate#4331](https://github.com/agent-substrate/substrate/pull/4331). Dropped on 1.1 |
| [`4160b0b4`](https://github.com/gke-labs/substrate-rl/commit/4160b0b4505d6bee3118afae7c52aad2f6763a9c) | Short-circuit static contextual grants in pure Go | hard | 2026-11-19 | [substrate#3824](https://github.com/agent-substrate/substrate/pull/3824) | N/A | @diamondburned | Rejected upstream 2026-12-03; 1.0 carryover [1] |
| [`e8f9440a`](https://github.com/gke-labs/substrate-rl/commit/e8f9440aed5397506dd72b1d0a288438a927658a) | GCS snapshot tokens minted locally | soft | 2026-11-19 | [substrate#3150](https://github.com/agent-substrate/substrate/pull/3150) | N/A | @vicentefb, @diamondburned | Merged upstream (in v1.1.0-rc.1) |
| [`f4aebf03`](https://github.com/gke-labs/substrate-rl/commit/f4aebf0324bb80f27902a9f204f6344843ad4bd3) | Share GCS HTTP/2 connections in objectstore-plugin | soft | 2026-11-19 | [substrate#3588](https://github.com/agent-substrate/substrate/pull/3588) | N/A | @vicentefb, @diamondburned | Merged upstream (in v1.1.0-rc.1) |
| [`fb60327c`](https://github.com/gke-labs/substrate-rl/commit/fb60327c5da92e5e84b8c4f2bcd7445c9cc9c005) | Skip `/proc/self/mountinfo` scan via `STATX_ATTR_MOUNT_ROOT` | soft | 2026-11-19 | [substrate#2963](https://github.com/agent-substrate/substrate/pull/2963) | N/A | @vicentefb, @diamondburned | Merged upstream (in v1.1.0-rc.1) |
| [`d2ccb88e`](https://github.com/gke-labs/substrate-rl/commit/d2ccb88e88f5570ae0ad87123599eb8c114f92d2) | Add `--template-reconciler-workers` flag in ateapi | soft | 2026-11-19 | [substrate#3837](https://github.com/agent-substrate/substrate/pull/3837) | N/A | @diamondburned | Merged upstream (in v1.1.0-rc.1) |
| [`952d9cab`](https://github.com/gke-labs/substrate-rl/commit/952d9cab5b1593ed811108b125e6f2f4455227da) | Rebuild golden snapshot after tag deletion | soft | 2026-11-19 | [substrate#3916](https://github.com/agent-substrate/substrate/pull/3916) | N/A | @vicentefb, @diamondburned | Closed; superseded by [substrate#4234](https://github.com/agent-substrate/substrate/pull/4234) in v1.1.0-rc.1 |
| [`7240b9f8`](https://github.com/gke-labs/substrate-rl/commit/7240b9f85e48599dc45d41bab46751e37096f6b4) | Index cached workers by node for RequiredNodes | soft | 2026-11-19 | [substrate#3002](https://github.com/agent-substrate/substrate/pull/3002) | N/A | @vicentefb, @diamondburned | External author; replaced by [substrate#4211](https://github.com/agent-substrate/substrate/pull/4211) on 1.1 |
| [`98330cfc`](https://github.com/gke-labs/substrate-rl/commit/98330cfca11f2df9b6ac32023a83a52d911eb426) | Select highest-fidelity worker in Schedule pass | soft | 2026-11-19 | [substrate#3777](https://github.com/agent-substrate/substrate/pull/3777) | N/A | @vicentefb, @diamondburned | Merged upstream (in v1.1.0-rc.1) |
| [`b946bfa8`](https://github.com/gke-labs/substrate-rl/commit/b946bfa8ff2960aadddda759124fbfc759a713de) | Image provider plugin modules | soft | 2026-11-19 | N/A | N/A | @diamondburned, @yuekui2 | PR: #2. Out-of-repo code; kept under `repos/` on 1.0 |
| [`40ed168b`](https://github.com/gke-labs/substrate-rl/commit/40ed168b0b8a55d89a1a86a3adbfc4cb79527f51) | ImageProviderPlugin support in atelet | soft | 2026-11-19 | [substrate#4024](https://github.com/agent-substrate/substrate/pull/4024), [substrate#4025](https://github.com/agent-substrate/substrate/pull/4025), [substrate#4026](https://github.com/agent-substrate/substrate/pull/4026), [substrate#4028](https://github.com/agent-substrate/substrate/pull/4028), [substrate#4029](https://github.com/agent-substrate/substrate/pull/4029), [substrate#4030](https://github.com/agent-substrate/substrate/pull/4030), [substrate#4031](https://github.com/agent-substrate/substrate/pull/4031) | `b946bfa8` | @diamondburned, @yuekui2 | Needs plugin API module. #4027 closed unmerged |
| [`ca037f8d`](https://github.com/gke-labs/substrate-rl/commit/ca037f8d9bd8c2f339b3f7ad1ae837e3861636e7) | Bumps of go-jose | override | 2026-12-09 | N/A | N/A | @tomergee | PRs: #13, #5. Dependabot; in v1.1.0-rc.1 |
| [`030618a4`](https://github.com/gke-labs/substrate-rl/commit/030618a430edad54bd15ff78fed235b311a52769) | Bump of source-map-js in `site/` | override | 2026-12-09 | N/A | N/A | @tomergee | PR: #3. Dependabot |

- [1]: Carryover from earlier substrate-fork for 1.0 latency; dropped on 1.1. Approved via Checkpoint 0 `Signed-off-by`.

## Checkpoint Queue

| PR | Description | Kind | Added Date | Upstream | Depends on | Maintainer | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |

## Base

- **Branch:** `substrate-1.0`
- **Upstream base:** release-1.0 ([`a48ef49f`](https://github.com/gke-labs/substrate-rl/commit/a48ef49f53187ea36c02d84f525ac582947e1a23))
- **Last checkpoint:** 2026-12-11, Checkpoint 0. Built from pre-sync 1.0 tip [`440d2fbf`](https://github.com/gke-labs/substrate-rl/commit/440d2fbff9f5e053531fadd51357fafb7c147de7).

## Checkpoints

| Date | Base | Absorbed | Dropped | Report |
| :--- | :--- | :--- | :--- | :--- |
| 2026-12-11 | release-1.0 | N/A | N/A | [report](checkpoints/2026-12-11-substrate-1.0.md) |

## Glossary

- **Commit(s)** is the 8-character hash of the row's commit, in backticks and linked to its full commit URL: ``[`2dc9ec5b`](commit URL)``. A rebase changes every hash, so each checkpoint refreshes this column. A commit cannot hold its own hash, which is why a PR never writes it.
- **PR** is the fork PR's number, `#N`, or N/A when there is none. Only the Checkpoint Queue has this column.
- **Description** names the change in a few words.
- **Kind** is `fork ops`, `soft`, `hard`, or `override`, and in the Checkpoint Queue it can also be `follow-up`. It says how long the change is expected to stay and which layer of the stack it sits in. [policy.md](policy.md#kinds-of-divergence) defines each kind.
- **Added Date** is the day the change entered the fork, as YYYY-MM-DD. A PR writes the day it was opened. The date stays the same through every checkpoint, which a commit's own date does not. A soft row older than a month is flagged at the next checkpoint.
- **Upstream** holds links to upstream PRs, separated by commas, or N/A: `[substrate#4024](PR URL)`. Nothing else goes here, not even a status. Reasoning goes in Notes.
- **Depends on** names the rows this one needs, or N/A. It is never blank. In Divergences it holds 8-character hashes in backticks, such as `` `2dc9ec5b` ``, written exactly as in the other row's Commit(s) cell. Each checkpoint refreshes them. In the Checkpoint Queue it holds such a hash, or the `#N` of another row in the queue. A fork ops row never depends on a row of another kind.
- **Maintainer** is who owns the change and drives its upstream PRs.
- **Notes** is a few words or a short sentence, and most rows need nothing more. Longer text can use a numbered footnote: `[1]` in the cell, and a list item `- [1]: text` right under the same table. These are table footnotes, written as plain text, so they stay under their table on every viewer. In the Checkpoint Queue, use the PR's number as the footnote's number, so that two PRs never pick the same one. The checkpoint renumbers them when it moves rows into Divergences. When a commit's title does not already carry its fork PRs as `(#N)`, Notes starts with them: `PRs: #8, #9`.
- **Date**, in Checkpoints, is the day of the checkpoint, as YYYY-MM-DD.
- **Base**, in Checkpoints, is the upstream base the checkpoint moved from and to, such as `v1.1.0-rc.1 to v1.1.0`. A checkpoint that kept its base names it once.
- **Absorbed** lists the changes that left the fork at this checkpoint because the new base has them. A change is named by its upstream PR links, or by its fork PR numbers when it has no upstream PR. After six names the cell ends with `and N more`. N/A when there are none.
- **Dropped** lists the changes that were left out although upstream did not merge them, named the same way. Each one has the maintainer's reason in the report.
- **Report** links the checkpoint's report: `[report](checkpoints/<date>-<branch>.md)`. The file is committed in the same checkpoint commit.
