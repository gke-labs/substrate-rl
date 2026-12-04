## Summary

<!-- Briefly describe what this PR does and why. -->

## Fork Classification (Required)

Check **exactly one** classification (see [`docs/fork-policy.md`](docs/fork-policy.md)):

- [ ] `upstream-first` — General fix/perf/hook branched from `upstream-main` and submitted (or ready to submit) directly to `agent-substrate/substrate`.
- [ ] `upstream-candidate` — RL-motivated change in `substrate-rl` that is generalizable and planned to be streamed to `agent-substrate/substrate`.
- [ ] `fork-only` — RL-specific feature, benchmark, or experiment not intended for upstream right now.
- [ ] `upstream-sync` — Periodic sync from `agent-substrate/substrate` (`upstream-main` -> `main`) or post-upstream cleanup.

## Upstream Tracking

- **Upstream Issue / PR (if applicable):** <!-- e.g. https://github.com/agent-substrate/substrate/issues/123 or N/A -->
- **Touched Core Upstream Files:** <!-- None, or list core paths outside rl/, benchmarks/rl/, docs/ -->

## Fork Hygiene Checklist

- [ ] Commits are atomic and do **not** mix `fork-only` RL code with `upstream-candidate` core changes.
- [ ] Standalone RL code is under `rl/` (or `benchmarks/rl/`, `docs/rl/`), and `fork-only` additions inside core packages (e.g., `ate-api`, `atenv`) use same-package `rl_*.*` / `*_rl.*` files with minimal hooks.
- [ ] Any unavoidable `fork-only` edits in core upstream files are marked with `FORK-ONLY(substrate-rl): <reason>`.
- [ ] [`docs/fork-divergence.md`](docs/fork-divergence.md) is updated if this PR adds, changes, or removes a core upstream delta.
- [ ] Tests and benchmarks (if performance-related) have been run and documented below.

## Verification

<!-- Describe how you tested this change, including benchmark results for performance PRs. -->
