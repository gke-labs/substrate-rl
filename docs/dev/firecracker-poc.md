# Firecracker microVM Worker on GKE (PoC)

Standalone `amd64` Firecracker worker (`cmd/ateworker-firecracker`) alongside Cloud Hypervisor (`cmd/ateworker-microvm`, untouched).

## Prerequisites

- GKE cluster with `amd64` bare-metal / KVM nodes (e.g. `c3-highcpu-192-metal`)
- `kubectl`, `gcloud`, and Docker

## Setup

### 1. Build Firecracker (`main`)

```sh
git clone --depth 1 https://github.com/firecracker-microvm/firecracker.git /tmp/firecracker-main
(cd /tmp/firecracker-main && ./tools/devtool -y build --release)
```

### 2. Deploy or upgrade `ate-system`

```sh
go run ./cmd/ate-setup deploy ate-system \
  --context="${KUBECTL_CONTEXT}" \
  --gcp-project-id="${PROJECT_ID}" \
  --gcp-cluster-location="${CLUSTER_LOCATION}" \
  --gcp-cluster-name="${CLUSTER_NAME}" \
  --ko-docker-repo="${KO_DOCKER_REPO}" \
  --ko-default-platforms=linux/amd64 \
  --storage-bucket-name="${BUCKET_NAME}" \
  --snapshot-location="gs://${BUCKET_NAME}/" \
  --snapshot-transfer-gsa-name="${SNAPSHOT_TRANSFER_GSA_NAME}" \
  --credential-provider='{"name":"k8s.io"}'
```

If you already have an install config (e.g. `~/.cache/ate-setup/installs/<cluster>.yaml`), pass `--config <path>` instead. Cloud Hypervisor (`SandboxConfig/microvm`) remains the default for `sandboxClass: microvm`.

### 3. Stage assets and apply `SandboxConfig/firecracker`

```sh
go run ./cmd/ate-setup deploy firecracker-sandboxconfig \
  --context="${KUBECTL_CONTEXT}" \
  --gcp-project-id="${PROJECT_ID}" \
  --storage-bucket-name="${BUCKET_NAME}" \
  --firecracker-binary /tmp/firecracker-main/build/cargo_target/x86_64-unknown-linux-musl/release/firecracker
```

## Running workloads

Point a `WorkerPool` at `ateworker-firecracker` and `configRef: firecracker`. Existing `ActorTemplate`s work unchanged:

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

## Quick smoke test (`counter`)

1. Deploy the `WorkerPool` and `ActorTemplate`:

```sh
export KO_DOCKER_REPO=gcr.io/${PROJECT_ID}/ate-images
export KO_DEFAULTPLATFORMS=linux/amd64

./hack/run-tool.sh ko resolve --base-import-paths -f demos/counter/counter-firecracker.yaml.tmpl \
  | kubectl apply -f -

kubectl ate create atespace ate-demo-counter-firecracker
./hack/run-tool.sh ko resolve --base-import-paths -f demos/counter/counter-firecracker-template.yaml.tmpl \
  | kubectl ate create actor-template -f -
```

2. Wait for the pool and `GOLDEN TAG`:

```sh
kubectl get workerpools -n ate-demo-counter-firecracker
kubectl ate get actor-templates -a ate-demo-counter-firecracker
```

3. Run a `MEMORY` suspend/resume check:

```sh
kubectl ate create actor my-counter-1 -a ate-demo-counter-firecracker --template counter-firecracker
kubectl ate proxy actor my-counter-1 -a ate-demo-counter-firecracker
```

In a second terminal:

```sh
curl -X POST http://localhost:8000
# preserved memory count: 1 | preserved file counter: 1 | preserved rootfs counter: 1

kubectl ate suspend actor my-counter-1 -a ate-demo-counter-firecracker

curl -X POST http://localhost:8000
# preserved memory count: 2 | preserved file counter: 2 | preserved rootfs counter: 2
```

4. Clean up:

```sh
kubectl ate delete actor my-counter-1 -a ate-demo-counter-firecracker
kubectl ate delete actor-template counter-firecracker -a ate-demo-counter-firecracker
kubectl ate delete atespace ate-demo-counter-firecracker
kubectl delete namespace ate-demo-counter-firecracker
```

## Limitations

- `amd64` only (`arm64` is not wired).
- External CSI volumes return `Unimplemented`.
- No `jailer` (uses a capability-dropped netns helper + default Firecracker seccomp).

## Bare-metal A/B summary

5-round alternating benchmark on `swebench-astropy-7336` (GKE `c3-highcpu-192-metal`, p50):

| Metric | Cloud Hypervisor | Firecracker | Delta |
|---|---:|---:|---:|
| Cached cold start (`ResumeActor`) | 263.6 ms | 54.6 ms | -79.3% |
| Warm `ResumeActor` | 312.0 ms | 53.1 ms | -83.0% |
| Exec wall (per chunk) | 1,902 ms | 1,196 ms | -37.1% |
| Per-actor peak PSS | 246.3 MiB | 196.1 MiB | -20.4% |
| Cycle 4 GCS snapshot | 93.0 MiB | 65.5 MiB | -29.6% |
