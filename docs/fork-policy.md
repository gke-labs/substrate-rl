---
docsite: false
---

# Fork Operating Policy

`gke-labs/substrate-rl` is a **soft fork** of [`agent-substrate/substrate`](https://github.com/agent-substrate/substrate) focused on Reinforcement Learning (RL) workloads, performance optimizations, and experimentation.

Our goal is twofold:
1. **Move fast on RL capabilities** for public users and community contributors on `main`.
2. **Stream generalizable improvements upstream** (performance wins, bug fixes, extensibility hooks) to `agent-substrate/substrate` with minimal friction and merge overhead.

---

## 1. Branching Model

We use a **fork-on-`main` with a clean upstream mirror** model:

| Branch | Purpose | Push / Merge Rules |
| :--- | :--- | :--- |
| `main` | Default branch. Contains all merged RL features, performance improvements, and synced upstream changes. | PRs only. Never force-push. |
| `upstream-main` | Read-only 1:1 mirror of `agent-substrate/substrate`'s `main` branch. | Fast-forward only from `upstream/main`. Never open fork feature PRs against this branch. |
| `feat/*`, `perf/*`, `fix/*` | Short-lived contributor branches for individual changes. | Cut from `main` (or from `upstream-main` for upstream-first changes). Merged via PR into `main`. |
| `sync/upstream-YYYY-MM-DD` | Periodic upstream sync branches. | Merges `upstream-main` into `main` via PR. |
| `upstream/<topic>` | Clean submission branches for PRs to `agent-substrate/substrate`. | Cut from `upstream-main`; receives cherry-picked atomic commits from `main`. |

### Why this model?
- Public users cloning `gke-labs/substrate-rl` get the full RL-enabled runtime on `main` immediately.
- Community contributors follow the standard GitHub PR workflow against `main`.
- `upstream-main` gives us a clean baseline for diffing (`git diff upstream-main..main`), periodic syncs, and cherry-picking upstream PRs.

---

## 2. Change Classification

Every PR in `substrate-rl` **must** declare one of four classifications in its PR description:

1. **`upstream-first`** — A general bug fix, performance improvement, or extensibility hook that should land in `agent-substrate/substrate` first (or simultaneously). Branched from `upstream-main` so the exact same branch can be opened as an upstream PR and merged into `main`.
2. **`upstream-candidate`** — A change developed in `substrate-rl` (e.g., an RL-motivated scheduling, snapshotting, or runtime optimization) that is generally useful and planned for upstreaming once validated.
3. **`fork-only`** — RL-specific features, experiments, benchmarks, or temporary workarounds that are not intended for `agent-substrate/substrate` right now.
4. **`upstream-sync`** — A periodic merge of `upstream-main` into `main`, or cleanup removing fork patches that have been absorbed upstream.

Dependabot PRs are exempt: the Fork Policy Check skips them, because Dependabot writes the PR description and the PR only bumps dependencies.

---

## 3. Code & Directory Isolation Rules

Keeping divergence localized is the single biggest factor in making upstream syncing and feature streaming painless.

### 3.1 Standalone RL Components
Place standalone RL-specific components, configs, examples, and benchmarks that do not need to live inside core packages in dedicated directories:
- `rl/` — Standalone RL controllers, rollout managers, or extensions
- `benchmarks/rl/` — RL performance harnesses and evaluation scripts
- `docs/rl/` — RL-specific design docs and guides

### 3.2 In-Place Changes in Core Components (e.g., `ate-api`, `atenv`)
Many RL performance optimizations and features must modify core components like `ate-api` or `atenv` directly. This is expected—follow these rules to keep upstream syncs and cherry-picks clean:

- **For generalizable improvements (`upstream-candidate` / `upstream-first`):**
  - Edit the core component directly in place.
  - Keep commits **atomic, single-purpose, and free of RL-only coupling** so they can be cleanly `git cherry-pick`ed onto `upstream-main` without untangling fork-only code.
  - Avoid gratuitous reformatting, import reordering, or unrelated refactors in core upstream files—these cause noisy merge conflicts during upstream syncs.
- **For RL-only additions inside a core package (`fork-only`):**
  - **Use same-package separate files:** Put new RL handlers, helpers, or logic in a dedicated file inside the same package (named `rl_*.*` or `*_rl.*`, e.g., `ate-api/.../rl_batch.go` or `atenv/.../rl_hooks.py`) rather than adding large blocks to an existing upstream file.
  - **Minimize the hook diff:** Keep the edit inside the existing upstream file to a small hook, interface call, or config check (typically a few lines).
  - **Mark unavoidable fork-only edits:** Annotate any `fork-only` edit in an existing core upstream file with:
    ```text
    // FORK-ONLY(substrate-rl): <short reason and link to issue/divergence entry>
    ```
    (Use `# FORK-ONLY(substrate-rl): ...` in YAML/Python/Shell files.) This makes every core-file delta auditable via `git grep "FORK-ONLY(substrate-rl)"`.
- **Never mix intents in one commit or PR:** Do not combine `fork-only` RL edits with `upstream-candidate` core edits in the same commit or PR. Split them so upstream-bound commits remain self-contained.

### 3.3 Divergence Ledger
Any PR that introduces or removes a meaningful delta in core upstream files **must** update [`docs/fork-divergence.md`](fork-divergence.md) in the same PR.

---

## 4. Upstream Sync Policy

- **Cadence:** Sync `upstream-main` into `main` at least **weekly** (or ahead of major releases / large refactors). Smaller, frequent syncs prevent painful conflict accumulation.
- **Method:** Always merge `upstream-main` into `main` via a dedicated `sync/upstream-YYYY-MM-DD` PR using a standard merge commit (never rebase or force-push `main`).
- **Conflict resolution:**
  - Never silently drop upstream bug fixes or security patches when resolving conflicts.
  - If an upstream change supersedes a `FORK-ONLY(substrate-rl)` patch or an `upstream-candidate` commit that was merged upstream, delete the redundant fork code and update [`docs/fork-divergence.md`](fork-divergence.md).
- **`cla/google` check:** This check fails on sync PRs and on cherry-picks of upstream commits. That failure is expected and does not block the merge. Upstream ([`agent-substrate/substrate`](https://github.com/agent-substrate/substrate)) takes contributions under the Developer Certificate of Origin (`Signed-off-by`), not the Google CLA, so upstream authors from outside Google have no CLA on file. Their commits are already published upstream under Apache 2.0; a sync imports them and adds no new contribution. Reviewers must still confirm that each commit without a CLA is an unmodified upstream commit: a change written for this fork needs the CLA (see [`docs/contributing.md`](contributing.md)).

---

## 5. Upstreaming Policy

- **Open an upstream issue early** for non-trivial features or architectural changes in `agent-substrate/substrate` to align with upstream maintainers before spending time polishing a large PR.
- **Keep upstream PRs self-contained:** Upstream PRs must compile, pass tests, and make sense against clean `upstream-main` with zero references to `substrate-rl`-only packages or `FORK-ONLY` markers.
- **Track status:** When an upstream issue or PR is opened, record its URL in [`docs/fork-divergence.md`](fork-divergence.md) and in the corresponding `substrate-rl` issue.

For exact git commands and checklists, see [`docs/upstreaming.md`](upstreaming.md).
