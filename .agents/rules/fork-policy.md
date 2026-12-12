# Fork rules for AI coding agents (gke-labs/substrate-rl)

gke-labs/substrate-rl is a soft fork of [agent-substrate/substrate](https://github.com/agent-substrate/substrate) for Reinforcement Learning (RL) workloads. Follow upstream's `AGENTS.md` and the rules below.

[`_fork/README.md`](../../_fork/README.md) explains how the fork works and defines the terms. [`_fork/policy.md`](../../_fork/policy.md) has the full rules.

## Branches

- PRs go to `dev`. A backport goes to the older `substrate-X.Y` branch it fixes. There is no `main`.
- Never push to or force-push a version branch (`substrate-X.Y`) or `upstream-main`, and never push to `dev` directly. Maintainers move those branches at checkpoints.
- Never push to the `upstream` remote. Never open a PR, comment, or react on agent-substrate/substrate. A human does that.

## Every change

- Add your row to the Checkpoint Queue, or update the row the PR belongs to, in [`_fork/divergence.md`](../../_fork/divergence.md), in the same PR. The glossary at the end of that file explains each column.
- Never edit the Divergences table, Base, or Checkpoints. Only a checkpoint writes them.
- To change a row that is still in the Checkpoint Queue, edit the row and add the PR's number to its PR cell. To change something already in Divergences, add a row of Kind `follow-up` to the queue and name the Divergences row in Depends on. That covers code, and it covers the row itself, such as a new upstream PR link.
- CI checks the row on the PR. Nothing has to be run locally. `python3 _fork/tools/checkpoint.py verify-ledger` is there if you want a stricter check before pushing: it also checks link formats, Depends on, and cell lengths.
- Keep each PR to one Kind. `fork ops` is what the fork needs in order to exist, and `soft` and `hard` are features. A fork ops change must not depend on a feature.
- The PR's classification and the row's Kind are the human's call. Propose them and ask.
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
- [`fork-upstream-pr`](../skills/fork-upstream-pr/SKILL.md): preparing a local branch for an upstream PR.
