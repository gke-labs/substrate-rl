---
docsite: false
---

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
| ImageProviderPlugin & Riptide image streaming | `repos/image-provider-plugin/`, `repos/image-provider-plugin-riptide/`, `cmd/atelet/`, `internal/imagecache/`, `manifests/`, `go.mod` | `upstream-candidate` | — | TBD | `@diamondburned` | Plug-in gRPC image provider (`ImageProviderPlugin` gate) and Riptide DaemonSet for fast RL image prep. |
| Soft-fork GHCR release image publishing | `.github/workflows/release.yaml`, `cmd/ate-setup/internal/images/release.go` | `fork-only` | — | N/A | `@diamondburned` | Publishes fork release images to `ghcr.io` and frees runner disk space before builds. |

---

## Upstreamed History

Move entries here once they have merged into `agent-substrate/substrate` and been synced back into `substrate-rl`.

| Area / Feature | Fork PR | Upstream PR | Synced Date |
| :--- | :--- | :--- | :--- |
| Backports from upstream `main` onto `release-1.0` (`ateapi` scheduling/authz/reconciler, `atenet` warm route cache, `imagecache` statx, `objectstore-plugin` GCS HTTP/2 & local token minting, golden snapshot rebuild) | — | `#2963`, `#3002`, `#3150`, `#3588`, `#3777`, `#3823`, `#3824`, `#3837`, `#3916` | Backported in `diamondburned/release-1.0` |
