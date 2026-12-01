# Running the Firecracker microVM worker (PoC)

The `firecracker-worker` branch in `jiayimeow/substrate-private` adds a standalone
`amd64` Firecracker worker (`cmd/ateworker-firecracker`) alongside the existing
Cloud Hypervisor worker (`cmd/ateworker-microvm`, kept untouched). It boots the
same pinned Kata 4.3.1 kernel and rootfs image over `virtio-blk` / read-only VMDK
with no `virtiofsd` sidecar, and registers an opt-in `SandboxConfig/firecracker`
(`sandboxClass: microvm`, without `is-class-default`).

## Prerequisites

- **`amd64` cluster with `/dev/kvm`** — either a local Linux/KVM Kind cluster
  (see [microvm-local.md](microvm-local.md)) or GKE bare-metal nodes (e.g.
  `c3-highcpu-192-metal`), plus the base tooling from the
  [README Quickstart](../../README.md#quickstart-development).
- **Firecracker `main` / `v1.19+` `x86_64` binary** — release `v1.18.0` is too old
  because it lacks read-only VMDK support (`firecracker-microvm/firecracker#5741`)
  and `drive_overrides` / `pmem_overrides` on `/snapshot/load`. Obtain the binary
  in either of two ways:
  - **Build from source (requires Docker)**:
    ```sh
    git clone --depth 1 https://github.com/firecracker-microvm/firecracker.git /tmp/firecracker-main
    (cd /tmp/firecracker-main && ./tools/devtool -y build --release)
    # Output: /tmp/firecracker-main/build/cargo_target/x86_64-unknown-linux-musl/release/firecracker
    ```
    Tested commit: `5d68cf7f` (SHA-256
    `dabb8dc0aea8e8a46280405158ce91ac9572059f88633898ef563116930b156d`).
  - **Prebuilt binary (optional)**: point `--firecracker-url` at a shared GCS
    object (`gs://<bucket>/...`, raw binary or `.tgz`/`.tar.gz`; requires `gcloud`
    in `PATH`) or an `http(s)://` URL.

## Setup (2 steps)

### 1. Deploy the control plane

Install or upgrade `ate-system` as usual. Cloud Hypervisor's `SandboxConfig/microvm`
stays the default for `sandboxClass: microvm`.

On Kind:

```sh
go run ./cmd/ate-setup --kind deploy ate-system \
  --credential-provider='{"name":"k8s.io"}' \
  --ingress-allowed-spiffe-ids=spiffe://cluster.local/ns/ate-system/sa/atenet-client
```

On GKE, run your standard `go run ./cmd/ate-setup deploy ate-system ...` command
with your cluster flags (`--gcp-project-id`, `--storage-bucket-name`,
`--ko-docker-repo`, etc.).

### 2. Stage assets and apply `SandboxConfig/firecracker`

Pass your locally built binary via `--firecracker-binary` (add `--kind` when
targeting Kind):

```sh
go run ./cmd/ate-setup deploy firecracker-sandboxconfig \
  --firecracker-binary /tmp/firecracker-main/build/cargo_target/x86_64-unknown-linux-musl/release/firecracker
```

Or pull a prebuilt binary from GCS / HTTP instead:

```sh
go run ./cmd/ate-setup deploy firecracker-sandboxconfig \
  --firecracker-url gs://<bucket>/<path-to-firecracker> \
  --firecracker-sha256 <64-hex-sha256>
```

This downloads Kata 4.3.1 (`vmlinux` and `rootfs.img`, skipping `virtiofsd`) into
`bin/firecracker-assets/amd64/`, verifies SHA-256 digests, uploads the three
content-addressed objects under `microvm-assets/amd64/<sha256>` (in-cluster
`rustfs` on Kind or `gs://<bucket>-assets` on GKE), updates the `SandboxConfig`
admission policy, and applies `SandboxConfig/firecracker`.

## Running any workload

Firecracker works for **any** `ActorTemplate` — single- or multi-container,
`durableDir`, `imageVolume`, `systemInfo`, `egress`, `jupyter`, SWE-bench, etc. —
with **zero `ActorTemplate` changes**. Point the `WorkerPool` at
`ateworker-firecracker` and `configRef: firecracker`:

```yaml
apiVersion: ate.dev/v1
kind: WorkerPool
metadata:
  name: my-pool
  namespace: my-namespace
  labels:
    workload: my-workload
spec:
  replicas: 2
  sandboxClasses:
  - name: microvm
    configRef:
      name: firecracker
  workerImage: ko://go.ate.dev/substrate/cmd/ateworker-firecracker
  template:
    nodeSelector:
      kubernetes.io/arch: amd64
```

Any `ActorTemplate` whose `workerSelector` matches that pool runs on Firecracker
unchanged.

## Quick smoke test (`counter`)

The checked-in Firecracker manifests are
[`demos/counter/counter-firecracker.yaml.tmpl`](../../demos/counter/counter-firecracker.yaml.tmpl)
and
[`demos/counter/counter-firecracker-template.yaml.tmpl`](../../demos/counter/counter-firecracker-template.yaml.tmpl).

1. Set `KO_DOCKER_REPO` (`localhost:5001` on Kind, or your Artifact Registry repo
   on GKE) and `KO_DEFAULTPLATFORMS=linux/amd64`, then deploy the `WorkerPool`
   and `ActorTemplate`:

```sh
export KO_DOCKER_REPO=localhost:5001   # or your registry on GKE
export KO_DEFAULTPLATFORMS=linux/amd64

./hack/run-tool.sh ko resolve --base-import-paths -f demos/counter/counter-firecracker.yaml.tmpl \
  | kubectl apply -f -

kubectl ate create atespace ate-demo-counter-firecracker
./hack/run-tool.sh ko resolve --base-import-paths -f demos/counter/counter-firecracker-template.yaml.tmpl \
  | kubectl ate create actor-template -f -
```

2. Wait for the worker pool to roll out and the template's `GOLDEN TAG` to populate:

```sh
kubectl get workerpools -n ate-demo-counter-firecracker
kubectl ate get actor-templates -a ate-demo-counter-firecracker
```

3. Create an actor and start a local proxy (install the plugin first with
   `go install ./cmd/kubectl-ate` if needed):

```sh
kubectl ate create actor my-counter-1 -a ate-demo-counter-firecracker --template counter-firecracker
kubectl ate proxy actor my-counter-1 -a ate-demo-counter-firecracker
```

4. In a second terminal, increment the counter, suspend (`MEMORY` fidelity is
   configured on the template; pass `--mode=sync` to wait for object-store upload),
   and hit it again to resume:

```sh
curl -X POST http://localhost:8000
# preserved memory count: 1 | preserved file counter: 1 | preserved rootfs counter: 1

kubectl ate suspend actor my-counter-1 -a ate-demo-counter-firecracker

curl -X POST http://localhost:8000
# preserved memory count: 2 | preserved file counter: 2 | preserved rootfs counter: 2
```

5. Clean up when done:

```sh
kubectl ate delete actor my-counter-1 -a ate-demo-counter-firecracker
kubectl ate delete actor-template counter-firecracker -a ate-demo-counter-firecracker
kubectl ate delete atespace ate-demo-counter-firecracker
kubectl delete namespace ate-demo-counter-firecracker
```

## Known scope and limitations

- **`amd64` only** — `arm64` is not wired in this PoC.
- **No external CSI volumes** — `ExternalVolumes` requests return `Unimplemented`.
- **No `jailer`** — workers use a capability-dropped network-namespace helper and
  Firecracker's default per-thread seccomp filters.
- **Side-by-side with Cloud Hypervisor** — `cmd/ateworker-microvm` and
  `SandboxConfig/microvm` remain completely untouched.

## Verified bare-metal A/B summary

5-round alternating `bperf` on `swebench-astropy-7336` (GKE `c3-highcpu-192-metal`,
commit `8fe707ae`, 10/10 runs passed, p50 medians):

| Metric | Cloud Hypervisor (`ateworker-microvm`) | Firecracker `v1.19.0-dev` (`ateworker-firecracker`) | Delta |
|---|---:|---:|---:|
| Cached cold start (`ResumeActor`) | 263.6 ms | 54.6 ms | -79.3% |
| Warm `ResumeActor` | 312.0 ms | 53.1 ms | -83.0% |
| Exec wall (per chunk) | 1,902 ms | 1,196 ms | -37.1% |
| Per-actor peak PSS (VMM + `virtiofsd`) | 246.3 MiB | 196.1 MiB | -20.4% |
| Cycle 4 GCS snapshot | 93.0 MiB | 65.5 MiB | -29.6% |
