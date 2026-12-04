# substrate-rl

Reinforcement Learning (RL) fork of [`agent-substrate/substrate`](https://github.com/agent-substrate/substrate).

`substrate-rl` is a **soft fork** where we develop RL-focused features, performance optimizations, and benchmarks while staying cleanly aligned with upstream `agent-substrate/substrate` and streaming generalizable improvements back upstream as issues and pull requests.

## How the Fork Works

`substrate-rl` maintains two long-lived branches:

- **`main`** (default branch): Where all RL features, performance optimizations, and community PRs land.
- **`upstream-main`** (read-only mirror): Strictly fast-forwards from `agent-substrate/substrate`'s `main` and never receives fork PRs directly.

### 1. Periodic Upstream Sync (`agent-substrate/substrate` → `substrate-rl`)

At least weekly (or when the scheduled [Upstream Sync Status](.github/workflows/upstream-sync-check.yml) check detects new upstream commits), maintainers fast-forward `upstream-main` and merge it into `main` via a sync PR:

```mermaid
flowchart LR
    U["agent-substrate/substrate\n(main)"] -->|"1. git merge --ff-only"| UM["substrate-rl\n(upstream-main mirror)"]
    UM -->|"2. Cut sync/upstream-YYYY-MM-DD\n& merge --no-ff"| SYNC["Sync PR\n(classification: upstream-sync)"]
    SYNC -->|"3. Resolve conflicts,\nprune absorbed FORK-ONLY code,\nupdate docs/fork-divergence.md"| M["substrate-rl\n(main)"]
```

- `upstream-main` always stays a clean 1:1 mirror of upstream `main`.
- `main` is updated via standard merge commits (never rebased or force-pushed).
- Any fork patches that have since landed upstream are removed during the sync and marked `upstreamed` in [`docs/fork-divergence.md`](docs/fork-divergence.md).

### 2. Streaming Features Back Upstream (`substrate-rl` → `agent-substrate/substrate`)

Core components like `ate-api` and `atenv` are edited directly for generalizable fixes and performance wins (kept in atomic commits), while RL-only logic is isolated in `rl/` or in same-package `rl_*.*` / `*_rl.*` files with minimal hooks. This allows general improvements to flow back to `agent-substrate/substrate` cleanly via two paths:

```mermaid
flowchart TD
    subgraph Fork["gke-labs/substrate-rl"]
        UM["upstream-main\n(clean upstream mirror)"]
        M["main\n(RL fork default branch)"]
        F["feat/* or perf/*\n(atomic core commits)"]
        U_BR["upstream/topic\n(clean upstream PR branch)"]
    end

    subgraph Upstream["agent-substrate/substrate"]
        UP_MAIN["main"]
    end

    M -->|"Path A: upstream-candidate\ndevelop & validate in fork"| F
    F -->|"PR into fork main"| M
    UM -->|"Branch off clean mirror"| U_BR
    M -->|"git cherry-pick -x\n(atomic core commits only)"| U_BR

    UM -.->|"Path B: upstream-first\nbranch directly for general fixes"| U_BR
    U_BR -.->|"Optional PR if fork\nneeds change immediately"| M

    U_BR -->|"Open upstream PR\n(no rl/ or FORK-ONLY code)"| UP_MAIN
    UP_MAIN -->|"Absorbed on next\nperiodic upstream sync"| UM
```

- **Path A (`upstream-candidate`):** Develop and validate an RL-motivated optimization on `main` using atomic core commits (separate from `rl/` code), then cut `upstream/<topic>` from `upstream-main`, `git cherry-pick -x` those commits, and open a PR to `agent-substrate/substrate`.
- **Path B (`upstream-first`):** For general bug fixes or hooks, branch `upstream/<topic>` directly from `upstream-main`, open a PR to `agent-substrate/substrate`, and (if needed immediately) merge the same branch into `substrate-rl`'s `main`.
- Once merged upstream, the next periodic sync absorbs the change automatically and the entry in [`docs/fork-divergence.md`](docs/fork-divergence.md) is moved to `Upstreamed History`.

## Fork Governance & Workflows

If you are contributing to or maintaining this fork, please read:

- **[Fork Operating Policy](docs/fork-policy.md)** — Branching model (`main` + `upstream-main`), change classification, directory/commit isolation, and `FORK-ONLY` markers.
- **[Upstreaming & Sync Runbook](docs/upstreaming.md)** — Step-by-step git commands for syncing from `agent-substrate/substrate` and streaming PRs upstream.
- **[Fork Divergence Ledger](docs/fork-divergence.md)** — Live tracking of deltas between `substrate-rl` and upstream `agent-substrate/substrate`.
- **Workspace Agent Skills (`.agents/skills/`):**
  - [`upstream-pr`](.agents/skills/upstream-pr/SKILL.md) — Extracts atomic core commits onto a clean `upstream/<topic>` branch, audits for fork-only leakage, and opens a PR against `agent-substrate/substrate` `main`.
  - [`sync-upstream`](.agents/skills/sync-upstream/SKILL.md) — Fast-forwards `upstream-main`, merges into `main` via a sync PR, prunes absorbed fork deltas, and reconciles dependency updates/lockfiles.

## Contributing

This project is licensed under the [Apache 2.0 License](LICENSE).

We welcome contributions! Please see [docs/contributing.md](docs/contributing.md) for more information.

We follow [Google's Open Source Community Guidelines](https://opensource.google.com/conduct/).

## Disclaimer

This is not an officially supported Google product.

This project is not eligible for the Google Open Source Software Vulnerability Rewards Program.
