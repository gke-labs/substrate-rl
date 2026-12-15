# Fork rules for AI coding agents (gke-labs/substrate-rl)

gke-labs/substrate-rl is a soft fork of [agent-substrate/substrate](https://github.com/agent-substrate/substrate) for Reinforcement Learning (RL) workloads. Follow upstream's `AGENTS.md` and the rules below.

[`_fork/README.md`](../../_fork/README.md) explains how the fork works and defines the terms. [`_fork/policy.md`](../../_fork/policy.md) has the full rules.

## Branches

- PRs go to `dev`. A backport goes to the older `substrate-X.Y` branch it fixes. There is no `main`.
- Never push to or force-push a version branch (`substrate-X.Y`) or `upstream-main`, and never push to `dev` directly. Maintainers move those branches at checkpoints.
- Never push to the `upstream` remote. Never open a PR, comment, or react on agent-substrate/substrate. A human does that.

## Every change

- Never edit [`_fork/divergence.md`](../../_fork/divergence.md) on regular PRs. Only checkpoints write `Divergences`, `Base`, and `Checkpoints`.
- Fill out `## Fork Ledger Metadata (Required)` (`Kind`, `Upstream`, `Depends on`, `Notes`, and optional `Maintainer` / `Description`) in the PR description. CI validates it via `python3 _fork/tools/checkpoint.py parse-pr-meta`, mirrors `Kind` to a `kind/*` label, and applies `checkpoint/pending`.
- To fix or update a change already in `Divergences` or an earlier pending PR on `dev`, set `Kind: follow-up` and name that single target (8-char commit hash or `#N`) in `Depends on`. To add an upstream PR link for a merged PR that has not been checkpointed yet, edit `- **Upstream:**` directly in that PR's GitHub description.
- CI fails if a PR has Postgres migration or `pkg/postgressetup/setup.sql` findings without ``- [x] `fork-pg-migration`: <reason>``, or any other `breaking`/`addition` API or schema findings (protobufs, CRDs/CEL, `model.fga`, snapshot formats, preview gates, CLI flags, or dataplane/router/validation headers or flags) without ``- [x] `api-schema-divergence`: <changelog summary>``. `trivial` edits stay silent. Run `python3 _fork/tools/api_audit scan --pr` locally to check a PR's change type.
- Keep each PR to one Kind. `fork ops` is what the fork needs in order to exist, and `soft` and `hard` are features. A fork ops change must not depend on a feature.
- Never add AI co-author trailers, and never sign off the DCO for a human.
- In fork Markdown files (`_fork/`), format every commit hash mention as an 8-character backticked link to the full commit URL (``[`2dc9ec5b`](https://github.com/gke-labs/substrate-rl/commit/<full>)``), except `Depends on` cells which use bare backticked 8-character hashes matching `Commit(s)`, and link every `substrate#N` reference as `[substrate#N](https://github.com/agent-substrate/substrate/pull/N)`.

## Code

- Fork-owned files go under `_fork/`, with out-of-repo modules under `_fork/extern/`. Standalone RL code goes under `rl/`, `benchmarks/rl/`, or `benchmarking/rl/`.
- Fork-only logic inside a core package goes in a separate file in the same package, named `rl_*.*` or `*_rl.*`. Keep the edit to upstream's file to a small hook.
- Mark every fork-only edit to one of upstream's files:
  - Go, C, JS, TS, Rust: `// FORK-ONLY(substrate-rl): <short reason>`
  - Python, YAML, shell, Makefile: `# FORK-ONLY(substrate-rl): <short reason>`
  - Markdown, HTML: `<!-- FORK-ONLY(substrate-rl): <short reason> -->`
- Do not mix fork-only edits and edits meant for upstream in one PR.
- Keep a change meant for upstream single-purpose. Do not reformat or refactor upstream's files along the way.

## Checkpoints

- A checkpoint is the only time a version branch moves. A maintainer starts and approves each one.
- Do the mechanical work only. Never decide a flagged item: report it and stop.

## Skills

- [`fork-checkpoint`](../skills/fork-checkpoint/SKILL.md): the agent's side of a checkpoint.
- [`fork-api-audit`](../skills/fork-api-audit/SKILL.md): auditing PR or checkpoint state, schema, and API divergences (`api_audit` + independent diff review) and vetting the checkpoint report's `## API Changes` table.
- [`fork-upstream-pr`](../skills/fork-upstream-pr/SKILL.md): preparing a local branch for an upstream PR.
