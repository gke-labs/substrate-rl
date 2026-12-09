<!-- The PR title becomes the release note. Write it for users. -->
<!-- Every PR (including drafts and small fixes) must link an issue with the `ready-for-pr` label. See CONTRIBUTING.md. -->

Why is this needed?

<!-- Keep `Fixes #NNN` if this PR fully resolves the issue, or replace with `Part of #NNN` so merging does not close it early. -->
Fixes #

<!-- e.g. "AI-assisted, I reviewed and tested it." No AI co-author trailers. -->
AI use:

<!-- Breaking change or upgrade note (such as a worker pod template change)? Describe what users must do or expect on upgrade and ask for the `breaking-change` or `upgrade-note` label. -->

- [ ] Tests pass
- [ ] Docs updated

<!-- FORK-ONLY(substrate-rl): Fork classification and hygiene checklist -->
## Fork Classification (Required)

Check **exactly one** classification (see [`docs/fork-policy.md`](docs/fork-policy.md)):

- [ ] `upstream-first` — General fix/perf/hook branched from `upstream-main` and submitted (or ready to submit) directly to `agent-substrate/substrate`.
- [ ] `upstream-candidate` — RL-motivated change in `substrate-rl` that is generalizable and planned to be streamed to `agent-substrate/substrate`.
- [ ] `fork-only` — RL-specific feature, benchmark, or experiment not intended for upstream right now.
- [ ] `upstream-sync` — Periodic sync from `agent-substrate/substrate` (`upstream-main` -> `main`) or post-upstream cleanup.

- **Upstream Issue / PR (if applicable):** <!-- URL or N/A -->
- [ ] Commits are atomic and do not mix `fork-only` RL code with `upstream-candidate` core changes.
- [ ] Standalone RL code is under `rl/` / `repos/` / `benchmarking/rl/`, and `fork-only` additions inside core packages use same-package `rl_*.*` / `*_rl.*` files with minimal `FORK-ONLY(substrate-rl):` hooks.
- [ ] [`docs/fork-divergence.md`](docs/fork-divergence.md) is updated if this PR adds, changes, or removes a core upstream delta.
