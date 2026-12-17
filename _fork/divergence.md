# Fork Divergence Ledger

This ledger lists what gke-labs/substrate-rl carries on top of [agent-substrate/substrate](https://github.com/agent-substrate/substrate). The [fork guide](README.md) explains how rows are added and retired, and [policy.md](policy.md#the-ledger) has the rules.

This file has two ledger tables plus a link to pending PRs:

- **Divergences** is what the fork carries as of the last checkpoint: one row per commit on the version branch, in the same order as `git log`. Only a checkpoint writes it, in the checkpoint commit at the tip of the version branch. A PR never edits it.
- **Checkpoint Queue** links to merged PRs awaiting the next checkpoint on GitHub (labelled `checkpoint/pending`). PRs declare their Kind and ledger metadata in the PR description instead of editing this file, so concurrent PRs never conflict on `_fork/divergence.md`. At each checkpoint, `checkpoint.py populate-prs` (or `plan`) reads those PRs and `seal` moves them into Divergences.

Keep every cell short, so the tables stay readable on a narrow screen. Only Notes may hold a short sentence, and longer text can use a numbered footnote right under the table.

Dependabot PRs carry no Fork Ledger Metadata block. The checkpoint folds each one into the commit that owns the dependency, or into the dependency overrides commit, so it ends up under a row in Divergences.

**Checkpoints**, near the end, is the log of checkpoints, newest first: when each one was, which base it moved from and to, what upstream absorbed, what was dropped, and a link to its report. The reports are files under [`checkpoints/`](checkpoints/).

Only a checkpoint edits Divergences, Base, and Checkpoints. On a version branch, the checkpoint commit is the one commit that writes this file's tables. The [glossary](#glossary) at the end explains each column.

## Divergences

| Commit(s) | Description | Kind | Added Date | Upstream | Depends on | Maintainer | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| [`a7a99a3d`](https://github.com/gke-labs/substrate-rl/commit/a7a99a3d68c89c27a54ed93ee7d0326e8758e42f) | Fork governance, docs, skills, and checkpoint helper | fork ops | 2026-12-04 | N/A | N/A | @tomergee, @diamondburned | PRs: #8, #9, #10, #25. Lives under `_fork/` |
| [`be0220ca`](https://github.com/gke-labs/substrate-rl/commit/be0220cafd826a4a57ec261e0f8876817356aade) | Fork CI and Dependabot config | fork ops | 2026-12-08 | N/A | N/A | @tomergee | PRs: #7, #16, #17. Edits `pr-workflow.yaml` and `proto-breaking.sh` |
| [`ac9d4471`](https://github.com/gke-labs/substrate-rl/commit/ac9d44715a1bff29bc24b0ad5caa9334255e40ff) | Fork release pipeline | fork ops | 2026-11-23 | N/A | N/A | @diamondburned | Images on ghcr.io. Still names the earlier fork's repo |
| [`4c7cd0ae`](https://github.com/gke-labs/substrate-rl/commit/4c7cd0aebcdb640b1e46e5773446f582d9f0db3b) | Checkpoint-tag releases, CODEOWNERS, and governance guard | fork ops | 2026-12-15 | N/A | `a7a99a3d`, `ac9d4471` | @diamondburned | Uses `substrate-rl-*`; CODEOWNERS, MAINTAINERS, plan guard (fold Riptide URLs into `ce048641`) |
| [`95b4b3b6`](https://github.com/gke-labs/substrate-rl/commit/95b4b3b6645fe05683df6a51dac6f95ce287bce5) | fork: move Checkpoint Queue to PR metadata | fork ops | 2026-12-15 | N/A | `4c7cd0ae` | @diamondburned | Move pending PR Checkpoint Queue from `_fork/divergence.md` to PR metadata and labels |
| [`fe9e77da`](https://github.com/gke-labs/substrate-rl/commit/fe9e77dafc5504d914429bda4e24ed3b37c0150d) | fork(release): publish amd64 ateworker-firecracker | fork ops | 2026-12-16 | N/A | N/A | @diamondburned | Publish amd64 ateworker-firecracker image in fork checkpoint releases. |
| [`c77bec5a`](https://github.com/gke-labs/substrate-rl/commit/c77bec5a5534eb3af9f477f29b2076170addb608) | fork(checkpoint): preserve prior checkpoint reports | fork ops | 2026-12-17 | N/A | N/A | @diamondburned | Preserve prior checkpoint reports across plan, regroup, and seal in checkpoint.py. |
| [`748e9689`](https://github.com/gke-labs/substrate-rl/commit/748e9689700c94fff066b9aabe3c2db5c54e0b4b) | Image provider plugin modules | soft | 2026-11-19 | N/A | N/A | @diamondburned, @yuekui2 | PR: #2. Out-of-repo code, no upstream PR. Adds Riptide steps to `release.yaml` |
| [`e8c70665`](https://github.com/gke-labs/substrate-rl/commit/e8c706659f80a32acac10167826068f12b566589) | ImageProviderPlugin support in atelet | soft | 2026-11-19 | [substrate#4024](https://github.com/agent-substrate/substrate/pull/4024), [substrate#4025](https://github.com/agent-substrate/substrate/pull/4025), [substrate#4026](https://github.com/agent-substrate/substrate/pull/4026), [substrate#4028](https://github.com/agent-substrate/substrate/pull/4028), [substrate#4029](https://github.com/agent-substrate/substrate/pull/4029), [substrate#4030](https://github.com/agent-substrate/substrate/pull/4030), [substrate#4031](https://github.com/agent-substrate/substrate/pull/4031) | `748e9689` | @diamondburned, @yuekui2 | PR: #18. Needs plugin API module. #4027 closed unmerged |
| [`a2841936`](https://github.com/gke-labs/substrate-rl/commit/a28419365bc7db5931dc209731cb752b847ed68c) | Postgres scale work in atepg | soft | 2026-12-09 | [substrate#4077](https://github.com/agent-substrate/substrate/pull/4077), [substrate#4078](https://github.com/agent-substrate/substrate/pull/4078), [substrate#4079](https://github.com/agent-substrate/substrate/pull/4079), [substrate#4223](https://github.com/agent-substrate/substrate/pull/4223) | N/A | @vicentefb | 4223 is merged upstream, not in 1.1 yet. The other three are open |
| [`01295c06`](https://github.com/gke-labs/substrate-rl/commit/01295c06081046d68ea825c6d86e2d219de6317c) | Resource requests on ActorTemplate | soft | 2026-12-09 | [substrate#4177](https://github.com/agent-substrate/substrate/pull/4177) | N/A | @vicentefb | Optional, for worker overcommit |
| [`20af0c9f`](https://github.com/gke-labs/substrate-rl/commit/20af0c9fd317c30e7d0044180c907a320ee0e4bf) | Router timeouts and ingress cache body caching | hard | 2026-12-09 | [substrate#4222](https://github.com/agent-substrate/substrate/pull/4222), [substrate#4290](https://github.com/agent-substrate/substrate/pull/4290) | N/A | @vicentefb, @diamondburned | Opt-in body caching. @diamondburned owns 4290 [1] |
| [`51e8cfc1`](https://github.com/gke-labs/substrate-rl/commit/51e8cfc19ec7bd906f284a17e598588f1c71cc53) | Upstream's atelet node auth check | soft | 2026-12-09 | [substrate#2853](https://github.com/agent-substrate/substrate/pull/2853) | N/A | @vicentefb | Upstream cherry-pick, not in 1.1 yet. Leaves when the base has it |
| [`66a5586b`](https://github.com/gke-labs/substrate-rl/commit/66a5586b1a76072a8ffbdefc08c1841fb1598237) | Authz check cache and worker indices | soft | 2026-12-09 | [substrate#4080](https://github.com/agent-substrate/substrate/pull/4080), [substrate#4211](https://github.com/agent-substrate/substrate/pull/4211) | `51e8cfc1` | @vicentefb | Written against the atelet auth check |
| [`8542e628`](https://github.com/gke-labs/substrate-rl/commit/8542e628c3858de74e4e85eabec4c792d4adc040) | Firecracker microVM worker and scale fixes | soft | 2026-12-14 | N/A | `01295c06`, `e8c70665` | @jybao, @vicentefb | PRs: #30, #48. Standalone amd64 Firecracker worker, EROFS/VMDK builder, tap/netns fixes; unreleased |
| [`2d13a57f`](https://github.com/gke-labs/substrate-rl/commit/2d13a57f949d9a0c7ba69f3d9a3871692ae1fd45) | Plan for NVIDIA GPUs on gVisor actors | hard | 2026-12-15 | N/A | N/A | @tomergee | Docs only, under `docs/rl/gpu-gvisor/`. Code in #33 |
| [`a61ef666`](https://github.com/gke-labs/substrate-rl/commit/a61ef666ea7bc7eabef8036f4bc7c96909115ec4) | NVIDIA GPU passthrough for gVisor actors (ActorGPUs gate) | hard | 2026-12-16 | N/A | N/A | @tomergee | Interim API until the upstream device design lands. Issues [substrate#752](https://github.com/agent-substrate/substrate/pull/752), [substrate#4594](https://github.com/agent-substrate/substrate/pull/4594) |
| [`afb6b70b`](https://github.com/gke-labs/substrate-rl/commit/afb6b70b0be83715a3f1fb5599e72005062ab82d) | securityContext.privileged for micro-VM DinD | hard | 2026-12-16 | N/A | N/A | @sunnylovestiramisu | Fork-only DinD (preview gate); upstream #4033 has no agreed design. Jailer and memory-guard fixes |
| [`82d2ff6c`](https://github.com/gke-labs/substrate-rl/commit/82d2ff6c427d1724f6f64bcc2be1a96b3576e03b) | Leader-elected ActorTemplateReconciler + 1000 page size | soft | 2026-12-16 | [substrate#4500](https://github.com/agent-substrate/substrate/pull/4500) | N/A | @vicentefb | Merged upstream as a0bcacbc1a; drops idle template reconciler DB scans on dev until next sync |
| [`f0bfc4a1`](https://github.com/gke-labs/substrate-rl/commit/f0bfc4a12a6686441dddb452db3cbe0ed6d04490) | Node-sized Firecracker writable disks | hard | 2026-12-16 | N/A | `afb6b70b` | @sunnylovestiramisu | Stopgap until [substrate#3602](https://github.com/agent-substrate/substrate/pull/3602) adds a per-actor limit |
| [`d8a601d4`](https://github.com/gke-labs/substrate-rl/commit/d8a601d49bd8d11050ee51018066d12174267444) | Allow opting out of gVisor --enable-core-tags | soft | 2026-12-17 | [substrate#4506](https://github.com/agent-substrate/substrate/pull/4506) | N/A | @vicentefb | Allow disabling runsc --enable-core-tags for single-tenant RL clusters and benchmark sweeps |
| [`ba315ccc`](https://github.com/gke-labs/substrate-rl/commit/ba315ccc2aa90c281319204415868bbe8ed29a91) | Extract tar.TypeFifo entries safely in imagecache unpack | soft | 2026-12-17 | [substrate#4633](https://github.com/agent-substrate/substrate/pull/4633) | N/A | @vicentefb | Extract tar.TypeFifo via tarutil.CreateFifo in imagecache unpack to avoid SWE-RL image crashes |
| [`0595d337`](https://github.com/gke-labs/substrate-rl/commit/0595d337c54cf93bb1322221409787eefaa0eb9b) | Opt-in space-pressure early snapshot detach in atelet | soft | 2026-12-17 | N/A | N/A | @vicentefb | Opt-in tmpfs high-watermark early snapshot detach to prevent ENOSPC and node OOMs |
| [`21a9ae75`](https://github.com/gke-labs/substrate-rl/commit/21a9ae75e5a412355360b0bb761af8a71e5ab95c) | Bump go-security deps in hack/tools/ko and hack/tools/buf | override | 2026-12-16 | N/A | N/A | @diamondburned | Dependabot go-security bump (klauspost/compress, swag/yamlutils); drafted, confirm |

- [1]: Hard for Checkpoint 0: carries [substrate#4290](https://github.com/agent-substrate/substrate/pull/4290) (replaced by [substrate#4331](https://github.com/agent-substrate/substrate/pull/4331)). Drop it and switch to soft once [substrate#4331](https://github.com/agent-substrate/substrate/pull/4331) is in a release.

## Checkpoint Queue

Merged PRs awaiting the next checkpoint are tracked via GitHub PR labels and descriptions: [merged PRs labelled `checkpoint/pending` targeting `dev`](https://github.com/gke-labs/substrate-rl/pulls?q=is%3Apr+is%3Amerged+base%3Adev+label%3Acheckpoint%2Fpending).

## Base

- **Branch:** `substrate-1.1`
- **Upstream base:** v1.1.0 ([`16a64bfc`](https://github.com/gke-labs/substrate-rl/commit/16a64bfcacc70d0c151d3a4be810fe87632f34a5))
- **Last checkpoint:** 2026-12-16, moved from v1.1.0-rc.1.

## Checkpoints

| Date | Base | Absorbed | Dropped | Report |
| :--- | :--- | :--- | :--- | :--- |
| 2026-12-16 | v1.1.0-rc.1 to v1.1.0 | N/A | N/A | [report](checkpoints/2026-12-16-substrate-1.1.md) |
| 2026-12-11 | release-1.0 to v1.1.0-rc.1 | [substrate#3150](https://github.com/agent-substrate/substrate/pull/3150), [substrate#3588](https://github.com/agent-substrate/substrate/pull/3588), [substrate#2963](https://github.com/agent-substrate/substrate/pull/2963), [substrate#3837](https://github.com/agent-substrate/substrate/pull/3837), [substrate#3777](https://github.com/agent-substrate/substrate/pull/3777), #13, and 1 more | [substrate#3823](https://github.com/agent-substrate/substrate/pull/3823), [substrate#3824](https://github.com/agent-substrate/substrate/pull/3824), [substrate#3916](https://github.com/agent-substrate/substrate/pull/3916), [substrate#3002](https://github.com/agent-substrate/substrate/pull/3002), #3 | [report](checkpoints/2026-12-11-substrate-1.1.md) |

## Glossary

- **Commit(s)** is the 8-character hash of the row's commit, in backticks and linked to its full commit URL: ``[`2dc9ec5b`](commit URL)``. A rebase changes every hash, so each checkpoint refreshes this column. A commit cannot hold its own hash, which is why a PR never writes it.
- **Description** names the change in a few words (<= 60 visible chars). Defaults to the PR title unless overridden in the PR's Fork Ledger Metadata.
- **Kind** is `fork ops`, `soft`, `hard`, or `override`, and on a PR it can also be `follow-up`. It says how long the change is expected to stay and which layer of the stack it sits in. [policy.md](policy.md#kinds-of-divergence) defines each kind.
- **Added Date** is the day the change entered the fork, as YYYY-MM-DD (taken from the PR's merge date at its first checkpoint). The date stays the same through every checkpoint, which a commit's own date does not. A soft row older than a month is flagged at the next checkpoint.
- **Upstream** holds links to upstream PRs, separated by commas, or N/A: `[substrate#4024](PR URL)`. Nothing else goes here, not even a status. Reasoning goes in Notes.
- **Depends on** names the rows this one needs, or N/A. It is never blank. In Divergences it holds 8-character hashes in backticks, such as `` `2dc9ec5b` ``, written exactly as in the other row's Commit(s) cell. Each checkpoint refreshes them. In a PR's Fork Ledger Metadata it holds such a hash, or the `#N` of another pending PR. A fork ops row never depends on a row of another kind.
- **Maintainer** is who owns the change and drives its upstream PRs (defaults to the PR author).
- **Notes** is a few words or a short sentence (<= 100 visible chars) giving the reason or context for the row. Longer text in Divergences can use a numbered footnote: `[1]` in the cell, and a list item `- [1]: text` right under the table. These are table footnotes, written as plain text, so they stay under their table on every viewer. When a commit's title does not already carry its fork PRs as `(#N)`, Notes starts with them: `PRs: #8, #9`.
- **Date**, in Checkpoints, is the day of the checkpoint, as YYYY-MM-DD.
- **Base**, in Checkpoints, is the upstream base the checkpoint moved from and to, such as `v1.1.0-rc.1 to v1.1.0`. A checkpoint that kept its base names it once.
- **Absorbed** lists the changes that left the fork at this checkpoint because the new base has them. A change is named by its upstream PR links, or by its fork PR numbers when it has no upstream PR. After six names the cell ends with `and N more`. N/A when there are none.
- **Dropped** lists the changes that were left out although upstream did not merge them, named the same way. Each one has the maintainer's reason in the report.
- **Report** links the checkpoint's report: `[report](checkpoints/<date>-<branch>.md)`. The file is committed in the same checkpoint commit.
