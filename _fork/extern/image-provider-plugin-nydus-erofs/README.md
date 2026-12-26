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

## Build

From the repository root:

```bash
docker build -f _fork/extern/image-provider-plugin-nydus-erofs/Dockerfile -t <REPO>/image-provider-nydus-erofs:latest .
```

## Test

```bash
cd _fork/extern/image-provider-plugin-nydus-erofs && go test -race ./...
```
