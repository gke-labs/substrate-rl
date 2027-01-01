# image-provider-plugin-nydus-erofs

Pure-Go `image-provider-plugin` implementing `LAYER_FORM_EROFS` for Firecracker microVMs on Agent Substrate.

## How it works

1. Fetches a Nydus RAFS v6 OCI image's tiny bootstrap tar (~1–10 MiB) from any OCI registry using `atelet`'s delegated credentials.
2. Parses the RAFS v6 EROFS superblock and chunk table (`rafs.go`) and synthesizes a virtual flat EROFS block device file (`<digest>.erofs`) inside a host FUSE mount (`/var/lib/ate/nydus-erofs`).
3. Returns the virtual `.erofs` file path to `atelet` via `LAYER_FORM_EROFS`, which `ateworker-firecracker` attaches directly as a read-only raw virtio-blk drive.
4. Serves guest block reads on demand over HTTP/2 Range requests backed by a 2-tier 64-shard in-memory LRU cache (L1 content-addressed decompressed chunks shared across all images on the node; L2 compressed range slices, default 512 KiB, configurable via `--window-size-kib`).

## Optional Cluster-Wide In-Memory Range Cache (`--mode=range-proxy`)

When scaling cold boots across hundreds or thousands of nodes against a rate-limited OCI registry (for example, Google Artifact Registry), the same binary can run as a stateless Deployment in `--mode=range-proxy` behind a headless Kubernetes Service (`clusterIP: None`):

- Proxy replicas (`--mode=range-proxy --proxy-listen=:8443 --proxy-cache-mib=4096 --proxy-allowed-hosts=<host> --proxy-tls-cert=... --proxy-tls-key=... --proxy-auth-token-file=...`) coalesce concurrent Range misses via `singleflight` and serve hits from RAM with zero disk I/O.
- Node DaemonSet pods pass `--blob-mirror-headless=<svc>.<ns>.svc.cluster.local:8443 --blob-mirror-hosts=<host> --blob-mirror-auth-token-file=...` to route shared data-blob Range reads by FNV-1a rendezvous hash `(blobID, winIdx)` with transparent upstream HTTPS fallback. `Authorization` headers are only forwarded to `https://` mirrors.
- Ambient GCE metadata OAuth tokens for `.pkg.dev` / `gcr.io` are opt-in via `--allow-ambient-gce-auth` and only used when no explicit `RegistryAuth` is supplied.

## Warm-Restart Bootstrap Disk Cache & Access Verification TTL

For high-density warm restarts across large image catalogs, two opt-in plugin flags reduce repeated registry traffic while keeping Go heap bounded:

- `--boot-disk-cache-mib` (default `0`, immediate delete on final lease release): maximum MiB of unleased `.boot`/`.config.json` bootstrap pairs to retain on local disk in `cache-dir/boots` using oldest-mtime LRU eviction, so warm re-prepares reload RAFS metadata from local disk instead of re-fetching bootstrap blobs over HTTP.
- `--access-verify-ttl` (default `0`, upstream manifest `HEAD` on every `PrepareImage`): optional TTL to cache successful upstream manifest access verifications for digest references (`@sha256:...`) keyed by `sha256(host, repoPath, reference, explicitAuth)`. Tag references always resolve upstream so mutable tags are never served stale.
  - **Security tradeoff:** Setting a positive `--access-verify-ttl` means a revoked or expired credential retains `PrepareImage` access for up to the TTL window (bounded by the cached duration, and never shared across different credentials, repositories, or hosts). Because all leases for a given `(host, repoPath, digest)` share one `.erofs` FUSE file, cold blob range reads fail closed only after all active lease credentials for that image fail: while another active lease holds a valid token, a revoked lease admitted inside the TTL can keep reading through that token, and its TTL cache entry remains until expiry unless upstream rejects that credential with `401`/`403` on a cold read.

## Build

From the repository root:

```bash
docker build -f _fork/extern/image-provider-plugin-nydus-erofs/Dockerfile -t <REPO>/image-provider-nydus-erofs:latest .
```

## Test

```bash
cd _fork/extern/image-provider-plugin-nydus-erofs && go test -race ./...
```
