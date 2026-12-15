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
| [`8592e961`](https://github.com/gke-labs/substrate-rl/commit/8592e961946c3ff36bf28c0839075a483726b791) | Fork governance, docs, skills, and checkpoint helper | fork ops | 2026-12-04 | N/A | N/A | @tomergee, @diamondburned | PRs: #8, #9, #10, #25. Lives under `_fork/` |
| [`a0df1f32`](https://github.com/gke-labs/substrate-rl/commit/a0df1f32ae9dbe6b07e6003753b3ca500664924b) | Fork CI and Dependabot config | fork ops | 2026-12-08 | N/A | N/A | @tomergee | PRs: #7, #16, #17. Edits `pr-workflow.yaml` and `proto-breaking.sh` |
| [`ccd78377`](https://github.com/gke-labs/substrate-rl/commit/ccd7837709b1b56a58c7d73f8c8da774b7f5b892) | Fork release pipeline | fork ops | 2026-11-23 | N/A | N/A | @diamondburned | Images on ghcr.io. Still names the earlier fork's repo |
| [`ce048641`](https://github.com/gke-labs/substrate-rl/commit/ce048641cad32b24b41063c1f04ef195ee819255) | Image provider plugin modules | soft | 2026-11-19 | N/A | N/A | @diamondburned, @yuekui2 | PR: #2. Out-of-repo code, no upstream PR. Adds Riptide steps to `release.yaml` |
| [`e5738ba9`](https://github.com/gke-labs/substrate-rl/commit/e5738ba908104412474add16e5e113cb8807d264) | ImageProviderPlugin support in atelet | soft | 2026-11-19 | [substrate#4024](https://github.com/agent-substrate/substrate/pull/4024), [substrate#4025](https://github.com/agent-substrate/substrate/pull/4025), [substrate#4026](https://github.com/agent-substrate/substrate/pull/4026), [substrate#4028](https://github.com/agent-substrate/substrate/pull/4028), [substrate#4029](https://github.com/agent-substrate/substrate/pull/4029), [substrate#4030](https://github.com/agent-substrate/substrate/pull/4030), [substrate#4031](https://github.com/agent-substrate/substrate/pull/4031) | `ce048641` | @diamondburned, @yuekui2 | PR: #18. Needs plugin API module. #4027 closed unmerged |
| [`f99eefd5`](https://github.com/gke-labs/substrate-rl/commit/f99eefd552409cf48076694810d9a9bd9526f682) | Postgres scale work in atepg | soft | 2026-12-09 | [substrate#4077](https://github.com/agent-substrate/substrate/pull/4077), [substrate#4078](https://github.com/agent-substrate/substrate/pull/4078), [substrate#4079](https://github.com/agent-substrate/substrate/pull/4079), [substrate#4223](https://github.com/agent-substrate/substrate/pull/4223) | N/A | @vicentefb | 4223 is merged upstream, not in 1.1 yet. The other three are open |
| [`5999e8cc`](https://github.com/gke-labs/substrate-rl/commit/5999e8cc94263def3838ebe88898a2e10429544f) | Resource requests on ActorTemplate | soft | 2026-12-09 | [substrate#4177](https://github.com/agent-substrate/substrate/pull/4177) | N/A | @vicentefb | Optional, for worker overcommit |
| [`68ef31d7`](https://github.com/gke-labs/substrate-rl/commit/68ef31d794496aa5ba988d1f7ab49d0cacb93fe1) | Router timeouts and ingress cache body caching | hard | 2026-12-09 | [substrate#4222](https://github.com/agent-substrate/substrate/pull/4222), [substrate#4290](https://github.com/agent-substrate/substrate/pull/4290) | N/A | @vicentefb, @diamondburned | Opt-in body caching. @diamondburned owns 4290 [1] |
| [`d8094679`](https://github.com/gke-labs/substrate-rl/commit/d8094679bc5f197553dbebc7535ed54a7b194bd7) | Upstream's atelet node auth check | soft | 2026-12-09 | [substrate#2853](https://github.com/agent-substrate/substrate/pull/2853) | N/A | @vicentefb | Upstream cherry-pick, not in 1.1 yet. Leaves when the base has it |
| [`a54b81cc`](https://github.com/gke-labs/substrate-rl/commit/a54b81cc8c3eafa846b956ac030a6be6a089e3ab) | Authz check cache and worker indices | soft | 2026-12-09 | [substrate#4080](https://github.com/agent-substrate/substrate/pull/4080), [substrate#4211](https://github.com/agent-substrate/substrate/pull/4211) | `d8094679` | @vicentefb | Written against the atelet auth check |

- [1]: Hard for Checkpoint 0: carries [substrate#4290](https://github.com/agent-substrate/substrate/pull/4290) (replaced by [substrate#4331](https://github.com/agent-substrate/substrate/pull/4331)). Drop it and switch to soft once [substrate#4331](https://github.com/agent-substrate/substrate/pull/4331) is in a release.

## Checkpoint Queue

| PR | Description | Kind | Added Date | Upstream | Depends on | Maintainer | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| #30 | Firecracker microVM worker and scale fixes | soft | 2026-12-10 | N/A | `5999e8cc`, `e5738ba9` | @jybao, @vicentefb | Standalone amd64 Firecracker worker, pure-Go EROFS/VMDK builder, and tap/netns concurrency fixes. Not in released list |
| #32 | Plan for NVIDIA GPUs on gVisor actors | hard | 2026-12-11 | N/A | N/A | @tomergee | Docs only, under `docs/rl/gpu-gvisor/`. Code in #33 |
| #38 | Checkpoint-tag releases, CODEOWNERS, and governance guard | fork ops | 2026-12-14 | N/A | `8592e961`, `ccd78377` | @diamondburned | Uses `substrate-rl-*`; CODEOWNERS, MAINTAINERS, plan guard (fold Riptide URLs into `ce048641`) |

## Base

- **Branch:** `substrate-1.1`
- **Upstream base:** v1.1.0-rc.1 ([`9b84e8b4`](https://github.com/gke-labs/substrate-rl/commit/9b84e8b4bf35ff343e2b1e022564fb4c97083df7))
- **Last checkpoint:** 2026-12-11, Checkpoint 0. Built from `main` at [`137478c0`](https://github.com/gke-labs/substrate-rl/commit/137478c047cce8449e6721b44484ebcdae354ea8).

## Checkpoints

| Date | Base | Absorbed | Dropped | Report |
| :--- | :--- | :--- | :--- | :--- |
| 2026-12-11 | release-1.0 to v1.1.0-rc.1 | [substrate#3150](https://github.com/agent-substrate/substrate/pull/3150), [substrate#3588](https://github.com/agent-substrate/substrate/pull/3588), [substrate#2963](https://github.com/agent-substrate/substrate/pull/2963), [substrate#3837](https://github.com/agent-substrate/substrate/pull/3837), [substrate#3777](https://github.com/agent-substrate/substrate/pull/3777), #13, and 1 more | [substrate#3823](https://github.com/agent-substrate/substrate/pull/3823), [substrate#3824](https://github.com/agent-substrate/substrate/pull/3824), [substrate#3916](https://github.com/agent-substrate/substrate/pull/3916), [substrate#3002](https://github.com/agent-substrate/substrate/pull/3002), #3 | [report](checkpoints/2026-12-11-substrate-1.1.md) |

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
