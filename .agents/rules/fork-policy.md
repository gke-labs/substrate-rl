# Fork Guidelines for AI Coding Agents (`gke-labs/substrate-rl`)

`gke-labs/substrate-rl` is a **soft fork** of [`agent-substrate/substrate`](https://github.com/agent-substrate/substrate) focused on Reinforcement Learning (RL) workloads and performance optimizations.

Every change you make in this repository **must** follow both upstream `AGENTS.md` and [`docs/fork-policy.md`](../../docs/fork-policy.md) so that upstream syncing and feature streaming to `agent-substrate/substrate` remain clean and low-conflict.

## Mandatory Fork Rules

1. **Isolate RL-specific code appropriately:**
   - Place standalone RL-only packages, plugins, benchmarks, and docs under `rl/`, `repos/`, `benchmarking/rl/`, `benchmarks/rl/`, or `docs/rl/`.
   - When adding `fork-only` RL logic inside a core component (such as `cmd/ateapi`, `cmd/atelet`, `cmd/atenet`, or `internal/`), place the new code in a **same-package separate file** (`rl_*.*` or `*_rl.*`) and keep edits to existing upstream files to a minimal hook/callsite.
   - For generalizable core improvements (`upstream-candidate` / `upstream-first`), edit them directly in place with clean, self-contained commits free of RL-only coupling.

2. **Never mix `fork-only` and `upstream-candidate` changes:**
   - Do not combine RL-only changes and general core fixes/optimizations in the same commit or PR.
   - Keep commits touching core upstream files atomic, minimal, and self-contained so they can be cleanly `git cherry-pick`ed onto `upstream-main`.
   - Avoid unrelated reformatting, import shuffling, or drive-by refactors in core upstream files.

3. **Mark unavoidable `fork-only` edits in core upstream files:**
   - Whenever a `fork-only` change must modify an existing core upstream file, add an explicit marker comment:
     - Go / C / JS / TS / Rust: `// FORK-ONLY(substrate-rl): <short reason>`
     - Python / YAML / Shell / Makefile: `# FORK-ONLY(substrate-rl): <short reason>`
     - Markdown / HTML: `<!-- FORK-ONLY(substrate-rl): <short reason> -->`
   - Never include `FORK-ONLY(substrate-rl)` markers in commits intended for upstream PRs.

4. **Keep `docs/fork-divergence.md` up to date:**
   - If your change adds, modifies, or removes a delta in core upstream files, update [`docs/fork-divergence.md`](../../docs/fork-divergence.md) in the same PR.

5. **Respect branch boundaries and upstream PR hygiene:**
   - `main` is the RL fork default branch; PRs target `main` (never `upstream-main`).
   - `upstream-main` is a read-only fast-forward mirror of `agent-substrate/substrate`.
   - Never push to `upstream` or `upstream-main` unless the user explicitly asks for it.
   - Never force-push `main`.
   - Never add AI co-author trailers or sign off DCO on behalf of a human.

6. **Use the repo skills & PR classification:**
   - Every PR description must check **exactly one** classification from `.github/PULL_REQUEST_TEMPLATE.md`: `upstream-first`, `upstream-candidate`, `fork-only`, or `upstream-sync`.
   - Use the `upstream-pr` skill (`.agents/skills/upstream-pr/SKILL.md`) when opening upstream PRs and `sync-upstream` (`.agents/skills/sync-upstream/SKILL.md`) when syncing from upstream.
