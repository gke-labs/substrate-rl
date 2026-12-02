# Firecracker microVM Worker on GKE (PoC)

Standalone `amd64` Firecracker worker (`cmd/ateworker-firecracker`) alongside Cloud Hypervisor (`cmd/ateworker-microvm`, untouched).

## Prerequisites

- **Tools**: `git`, Go `1.27+`, `kubectl`, `gcloud` (with `gke-gcloud-auth-plugin`), and Docker (with `buildx`)
- **GCP auth**: a billing-enabled GCP project with `gcloud auth login`, `gcloud auth application-default login`, and `gcloud auth configure-docker <registry-host>` (e.g. `us-central1-docker.pkg.dev` or `gcr.io`)

## Setup

### 1. Clone the repository

```sh
git clone https://github.com/gke-labs/substrate-rl.git ~/substrate-rl
cd ~/substrate-rl
```


### 2. Build Firecracker (`main`)

```sh
git clone --depth 1 https://github.com/firecracker-microvm/firecracker.git /tmp/firecracker-main
(cd /tmp/firecracker-main && ./tools/devtool -y build --release)
```

### 3. Provision GKE and deploy `ate-system`

**Starting from scratch (no existing Substrate setup)** — use [`substrate-gke`](https://github.com/ai-on-gke/substrate-gke) against this checkout. It creates the GKE `1.37+` cluster (with a KVM-capable `amd64` node pool), snapshot and asset GCS buckets, IAM bindings, Artifact Registry repo, and deploys `ate-system` from `firecracker-worker`:

```sh
git clone https://github.com/ai-on-gke/substrate-gke.git ~/substrate-gke
export ATE_INGRESS_ALLOWED_SPIFFE_IDS=spiffe://cluster.local/ns/ate-system/sa/atenet-client
(cd ~/substrate-gke/installer && go run . --substrate-root="$HOME/substrate-firecracker")
```

In the wizard, choose **Build from source** and **Micro-VM**. When it finishes, run the `export KUBECONFIG=...` command it prints and set `RECORD` to the install record path printed by `ate-setup` (default `~/.cache/ate-setup/installs/gke_<project>_<location>_<cluster>.yaml` on Linux).

**Already have a Substrate-bootstrapped GKE cluster** (GKE `1.37+`, Workload Identity, `<BUCKET_NAME>` + `<BUCKET_NAME>-assets`, `ate-snapshot-transfer` IAM, and an `amd64` KVM node pool) — upgrade `ate-system` directly from `~/substrate-rl`:

```sh
export KUBECTL_CONTEXT=<your-gke-context>
export PROJECT_ID=<your-gcp-project>
export CLUSTER_LOCATION=<zone-or-region>
export CLUSTER_NAME=<cluster-name>
export KO_DOCKER_REPO=<region>-docker.pkg.dev/${PROJECT_ID}/ate-images
export BUCKET_NAME=<snapshot-bucket>
export SNAPSHOT_TRANSFER_GSA_NAME=ate-snapshot-transfer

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
  --credential-provider='{"name":"k8s.io"}' \
  --ingress-allowed-spiffe-ids=spiffe://cluster.local/ns/ate-system/sa/atenet-client \
  --rollout-timeout=10m
```

Cloud Hypervisor (`SandboxConfig/microvm`) remains the default for `sandboxClass: microvm`.

### 4. Stage assets and apply `SandboxConfig/firecracker`

From `~/substrate-rl`, pass the install record from Step 3 (preserves your control-plane settings):

```sh
CLOUDSDK_STORAGE_PARALLEL_COMPOSITE_UPLOAD_ENABLED=False \
go run ./cmd/ate-setup deploy firecracker-sandboxconfig \
  --config="${RECORD}" \
  --firecracker-binary /tmp/firecracker-main/build/cargo_target/x86_64-unknown-linux-musl/release/firecracker
```

Without `--config`, pass `--context="${KUBECTL_CONTEXT}"`, `--gcp-project-id="${PROJECT_ID}"`, and `--storage-bucket-name="${BUCKET_NAME}"` instead.

## Quick smoke test (`counter`)

1. Install `kubectl-ate` from this branch and target your cluster:

```sh
go install ./cmd/kubectl-ate
export PATH="$(go env GOPATH)/bin:$PATH"
kubectl config use-context "${KUBECTL_CONTEXT}"   # skip if using substrate-gke's KUBECONFIG
```

2. Deploy the `WorkerPool` and `ActorTemplate` (set `KO_DOCKER_REPO` to the same registry used in Step 3):

```sh
export KO_DOCKER_REPO=<region>-docker.pkg.dev/${PROJECT_ID}/ate-images
export KO_DEFAULTPLATFORMS=linux/amd64

./hack/run-tool.sh ko resolve --base-import-paths -f demos/counter/counter-firecracker.yaml.tmpl \
  | kubectl apply -f -

kubectl ate create atespace ate-demo-counter-firecracker
./hack/run-tool.sh ko resolve --base-import-paths -f demos/counter/counter-firecracker-template.yaml.tmpl \
  | kubectl ate create actor-template -f -
```

3. Wait for the pool (`2/2` ready) and `GOLDEN TAG`:

```sh
kubectl get workerpools -n ate-demo-counter-firecracker
kubectl ate get actor-templates -a ate-demo-counter-firecracker
```

4. Run a `MEMORY` suspend/resume check:

```sh
kubectl ate create actor my-counter-1 -a ate-demo-counter-firecracker --template counter-firecracker
kubectl ate proxy actor my-counter-1 -a ate-demo-counter-firecracker
```

In a second terminal (with the same `KUBECONFIG` / context):

```sh
curl -X POST http://localhost:8000
# preserved memory count: 1 | preserved file counter: 1 | preserved rootfs counter: 1

kubectl ate suspend actor my-counter-1 -a ate-demo-counter-firecracker

curl -X POST http://localhost:8000
# preserved memory count: 2 | preserved file counter: 2 | preserved rootfs counter: 2
```

5. Clean up:

```sh
kubectl ate delete actor my-counter-1 -a ate-demo-counter-firecracker
kubectl ate delete actor-template counter-firecracker -a ate-demo-counter-firecracker
kubectl ate delete atespace ate-demo-counter-firecracker
kubectl delete workerpool counter-firecracker -n ate-demo-counter-firecracker
kubectl delete namespace ate-demo-counter-firecracker
```

## Running other workloads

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
