# image-provider-plugin-nydus-erofs

Pure-Go `image-provider-plugin` implementing `LAYER_FORM_EROFS` for Firecracker microVMs on Agent Substrate.

## How it works

1. Fetches a Nydus RAFS v6 OCI image's tiny bootstrap tar (~1–10 MiB) from any OCI registry using `atelet`'s delegated credentials.
2. Parses the RAFS v6 EROFS superblock and chunk table (`rafs.go`) and synthesizes a virtual flat EROFS block device file (`<digest>.erofs`) inside a host FUSE mount (`/var/lib/ate/nydus-erofs`).
3. Returns the virtual `.erofs` file path to `atelet` via `LAYER_FORM_EROFS`, which `ateworker-firecracker` attaches directly as a read-only raw virtio-blk drive.
4. Serves guest block reads on demand over HTTP/2 Range requests backed by a 2-tier 64-shard in-memory LRU cache (L1 content-addressed decompressed chunks shared across all images on the node; L2 512 KiB compressed range slices).

## Build

From the repository root:

```bash
docker build -f _fork/extern/image-provider-plugin-nydus-erofs/Dockerfile -t <REPO>/image-provider-nydus-erofs:latest .
```

## Test

```bash
cd _fork/extern/image-provider-plugin-nydus-erofs && go test -race ./...
```
