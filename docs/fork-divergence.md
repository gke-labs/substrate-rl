# Fork Divergence Ledger

This ledger tracks intentional differences between `gke-labs/substrate-rl` (`main`) and [`agent-substrate/substrate`](https://github.com/agent-substrate/substrate) (`upstream-main`).

**Policy:** Any PR that modifies core upstream files or introduces a long-lived delta must add or update its entry here. See [`docs/fork-policy.md`](fork-policy.md).

## Status Legend

- `upstream-first` — Branched from `upstream-main`; PR open or ready for upstream immediately.
- `upstream-candidate` — Validated or in progress in `substrate-rl`; planned to stream upstream.
- `upstream-pr-open` — PR submitted to `agent-substrate/substrate`, awaiting upstream review/merge.
- `fork-only` — RL-specific or experimental; not planned for upstream at this time.
- `upstreamed` — Merged into `agent-substrate/substrate` and absorbed via sync (safe to prune on next cleanup).

---

## Active Deltas

| Area / Feature | Touched Core Paths | Classification | Fork PR / Issue | Upstream Issue / PR | Owner | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| Fork governance, policies, skills, and GitHub workflows | `README.md`, `docs/`, `.github/`, `.agents/`, `AGENTS.md` | `fork-only` | — | N/A | `@gke-labs` | Fork-specific operating policies, agent skills, and upstreaming automation. |

---

## Upstreamed History

Move entries here once they have merged into `agent-substrate/substrate` and been synced back into `substrate-rl`.

| Area / Feature | Fork PR | Upstream PR | Synced Date |
| :--- | :--- | :--- | :--- |
| *(none yet)* | — | — | — |
