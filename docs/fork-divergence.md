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
| Outbox partition SeqScan / DDL lock fix | `internal/atepg/`, `cmd/ateapi/` | `upstream-pr-open` | — | `agent-substrate/substrate#4077` | `@vicentefb` | Eliminates outbox partition SeqScan/DDL lock convoy at 1M scale. |
| `pgx.Batch` actor bind/release | `internal/atepg/` | `upstream-pr-open` | — | `agent-substrate/substrate#4078` | `@vicentefb` | Batches actor bind/release queries for lower Postgres CPU/RTT. |
| Drop hot-path atespace FKs w/ striped advisory locks | `internal/atepg/` | `upstream-pr-open` | — | `agent-substrate/substrate#4079` | `@vicentefb` | Removes hot-path foreign-key contention using striped advisory locks. |
| `--authz-cache-ttl` scope check cache | `cmd/ateapi/`, `internal/authz/` | `upstream-pr-open` | — | `agent-substrate/substrate#4080` | `@vicentefb` | Caches authorization scope checks during high-QPS RL traffic. |
| `ActorTemplate` resource requests / overcommit | `api/ateapi/v1/`, `cmd/ateapi/`, `internal/resources/` | `upstream-pr-open` | — | `agent-substrate/substrate#4177` | `@vicentefb` | Separates resource requests from burst limits for RL overcommit. |
| `workercache` node/label secondary indices | `internal/workercache/` | `upstream-pr-open` | — | `agent-substrate/substrate#4211` | `@vicentefb` | O(1) worker scheduling lookups across 10k+ worker pools. |
| Router `IdleTimeout` / `CleanupInterval` on `actor_connect` & `actor_original_dst` | `cmd/atenet/`, `internal/atenet/` | `upstream-pr-open` | — | `agent-substrate/substrate#4222` | `@vicentefb` | Prevents router connection buildup across 1M+ actor churn. |
| `cleanupExpiredLeases` `statement_timestamp()` + `ctid` index scan | `internal/atepg/` | `upstream-pr-open` | — | `agent-substrate/substrate#4223` | `@vicentefb` | Keeps expired lease cleanup fast and index-driven on PG18. |
| `ImageProviderPlugin` stack & Riptide plugin | `repos/image-provider-plugin/`, `repos/image-provider-plugin-riptide/`, `cmd/atelet/`, `cmd/ateworker-gvisor/`, `internal/imagecache/`, `manifests/`, `go.mod` | `upstream-pr-open` | — | `agent-substrate/substrate#4024`–`#4031`, `ai-on-gke/image-provider-plugin#1` | `@diamondburned` | Plug-in gRPC image provider (`ImageProviderPlugin` preview gate) and Riptide DaemonSet for cold RL image streaming. |
| `atenet` ingress cache opt-in body caching (`--ingress-cache-max-body-bytes`) | `cmd/atenet/`, `internal/atenet/` | `upstream-pr-open` | — | `agent-substrate/substrate#4290` | `@vicentefb` | Caches small request bodies during wake-on-request routing. |

---

## Upstreamed History

Move entries here once they have merged into `agent-substrate/substrate` and been synced back into `substrate-rl`.

| Area / Feature | Fork PR | Upstream PR | Synced Date |
| :--- | :--- | :--- | :--- |
| Upstream `main` sync up to `8c0c62e6c` (includes `#2953`, `#2963`, `#3150`, `#3588`, `#3777`, `#3837`, `#4212`, `#4234`, and `IngressCache`) | — | `#2953`, `#2963`, `#3150`, `#3588`, `#3777`, `#3837`, `#4212`, `#4234` | `2026-12-08` |
