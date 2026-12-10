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
| Fork governance, policies, skills, and GitHub workflows | `README.md`, `docs/`, `.github/`, `.agents/`, `AGENTS.md` | `fork-only` | — | N/A | `@gke-labs` | Fork-specific operating policies, agent skills, self-hosted CI (`pr-workflow.yaml`), Dependabot grouping, and upstreaming automation. |
| ImageProviderPlugin & Riptide image streaming | `repos/image-provider-plugin/`, `repos/image-provider-plugin-riptide/`, `cmd/atelet/`, `internal/imagecache/`, `internal/preview/`, `manifests/`, `go.mod` | `upstream-candidate` | — | `#4024`–`#4031` | `@diamondburned` | Plug-in gRPC image provider (`ImageProviderPlugin` gate) and Riptide DaemonSet for fast RL image prep. |
| Soft-fork GHCR release image publishing | `.github/workflows/release.yaml`, `cmd/ate-setup/internal/images/release.go`, `hack/release/draft-release.sh` | `fork-only` | — | N/A | `@diamondburned` | Publishes fork release images to `ghcr.io` and frees runner disk space before builds. |
| `proto-breaking.sh` tagless fork fallback | `hack/verify/proto-breaking.sh` | `fork-only` | — | N/A | `@gke-labs` | Falls back to merge-base comparison when the fork has no mirrored `v[1-9]*` release tags. |
| Postgres (`atepg`) scale optimizations | `cmd/ateapi/internal/store/atepg/`, `docs/dev/postgresql-schema-evolution.md` | `upstream-pr-open` | — | `#4077`, `#4078`, `#4079`, `#4223` | `@vicentefb` | Outbox partition SeqScan/DDL lock fix, `pgx.Batch` bind/release, striped advisory locks for FK removal prep, and `cleanupExpiredLeases` index/Tid Scan. |
| `ActorTemplate` resource requests & worker overcommit | `api/ateapi/v1/`, `internal/proto/`, `cmd/ateapi/`, `cmd/atelet/`, `cmd/ateworker-{gvisor,microvm}/`, `internal/{ateworker,resources,sizing}/`, `docs/reference/` | `upstream-pr-open` | — | `#4177` | `@vicentefb` | Optional `resources.requests` on `ActorTemplate` for scheduling/overcommit, cgroup CPU weight/shares, and `memborrow` in-flight write budgets. |
| Router idle timeout & ingress cache body caching (`atenet`) | `cmd/atenet/internal/router/`, `cmd/dataplane/envoy/`, `hack/verify/golangci-lint.sh` | `upstream-pr-open` | — | `#4222`, `#4290` | `@vicentefb`, `@diamondburned` | `IdleTimeout`/`CleanupInterval` on `actor_connect` & `actor_original_dst` clusters, and opt-in body caching (`--ingress-cache-max-body-bytes`) in Envoy ingress cache. |
| Control-plane authz cache & workercache secondary indices | `cmd/ateapi/internal/authz/`, `cmd/ateapi/internal/scheduling/`, `cmd/ateapi/internal/workercache/`, `cmd/ateapi/internal/store/atepg/{access_policy,atespace}.go`, `cmd/ateapi/main.go`, `docs/guides/authorization.md` | `upstream-pr-open` | — | `#4080`, `#4211` | `@vicentefb` | Bounded scope-level positive Check cache (`--authz-cache-ttl`) and O(1) node/label secondary indices in `workercache` and `scheduling`. |

---

## Upstreamed History

Move entries here once they have merged into `agent-substrate/substrate` and been synced back into `substrate-rl`.

| Area / Feature | Fork PR | Upstream PR | Synced Date |
| :--- | :--- | :--- | :--- |
| Backports from upstream `main` onto `release-1.0` (`ateapi` scheduling/authz/reconciler, `atenet` warm route cache, `imagecache` statx, `objectstore-plugin` GCS HTTP/2 & local token minting, golden snapshot rebuild) | — | `#2963`, `#3150`, `#3588`, `#3777`, `#3837`, `#4234` (absorbed/superseded via upstream sync to `fcb153d98`) | 2026-12-08 |
