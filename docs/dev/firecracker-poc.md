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

### 3. Provision GKE and GCP resources

Set your environment variables (used by all commands below):

```sh
export PROJECT_ID=<your-gcp-project>
export GCE_REGION=us-west1
export CLUSTER_LOCATION=us-west1-c
export CLUSTER_NAME=substrate-fc-poc
export BUCKET_NAME=ate-snapshots-${PROJECT_ID}   # <= 56 chars
export SNAPSHOT_TRANSFER_GSA_NAME=ate-snapshot-transfer
export KO_DOCKER_REPO=${GCE_REGION}-docker.pkg.dev/${PROJECT_ID}/ate-images
export KO_DEFAULTPLATFORMS=linux/amd64
```

Skip the `setup-gcp bootstrap` command below if you already have a Substrate-bootstrapped GKE `1.37+` cluster (Workload Identity, `<BUCKET_NAME>` + `<BUCKET_NAME>-assets`, `ate-snapshot-transfer` IAM, and an `amd64` KVM node pool). Otherwise, run [`substrate-gke`](https://github.com/ai-on-gke/substrate-gke)'s CLI bootstrapper (creates a GKE `1.37` cluster with a nested-virt `c3-standard-4` KVM worker pool, separate system/postgres pools, GCS buckets, IAM bindings, and the Artifact Registry repo):

```sh
git clone https://github.com/ai-on-gke/substrate-gke.git ~/substrate-gke
go -C ~/substrate-gke/tools/setup-gcp run . bootstrap \
  --create-repository \
  --cluster-version=1.37 \
  --release-channel=rapid
```

### 4. Deploy `ate-system`

From `~/substrate-rl`:

```sh
CLOUDSDK_STORAGE_PARALLEL_COMPOSITE_UPLOAD_ENABLED=False \
go run ./cmd/ate-setup deploy ate-system \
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
  --cordon-system-infra-components \
  --rollout-timeout=10m
```

Drop `--cordon-system-infra-components` if using an existing cluster without separate `ate-system-infra` / `ate-postgres` pools. Cloud Hypervisor (`SandboxConfig/microvm`) remains the default for `sandboxClass: microvm`.

### 5. Stage assets and apply `SandboxConfig/firecracker`

```sh
CLOUDSDK_STORAGE_PARALLEL_COMPOSITE_UPLOAD_ENABLED=False \
go run ./cmd/ate-setup deploy firecracker-sandboxconfig \
  --gcp-project-id="${PROJECT_ID}" \
  --gcp-cluster-location="${CLUSTER_LOCATION}" \
  --gcp-cluster-name="${CLUSTER_NAME}" \
  --storage-bucket-name="${BUCKET_NAME}" \
  --firecracker-binary /tmp/firecracker-main/build/cargo_target/x86_64-unknown-linux-musl/release/firecracker
```

## Quick smoke test (`counter`)

1. Install `kubectl-ate` from this branch:

```sh
go install ./cmd/kubectl-ate
export PATH="$(go env GOPATH)/bin:$PATH"
```

2. Deploy the `WorkerPool` and `ActorTemplate`:

```sh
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

In a second terminal:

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

## Cross-generation CPU templates and KVM TSC gating

To allow `MEMORY` snapshot restores across different CPU generations (for example, Intel Emerald Rapids and Intel Haswell or Sapphire Rapids and Cascade Lake), add an optional `cpu-template-map` asset to a Firecracker `SandboxConfig` version. The version must also list the `firecracker` asset (`atelet` rejects `cpu-template-map` on bundles that rely on `--firecracker-binary` alone). The asset is a JSON object (up to 1 MiB total, with each compacted per-model payload capped at 50 KiB to match Firecracker's default `HTTP_MAX_PAYLOAD_SIZE`) mapping each host CPU vendor string (`vendor_id` from `/proc/cpuinfo`) to a shared `profile` name and per-model (`<family>:<model>`) Firecracker `PUT /cpu-config` payloads:

```json
{
  "GenuineIntel": {
    "profile": "intel-t2",
    "models": {
      "6:85": {"cpuid_modifiers": [], "msr_modifiers": []},
      "6:143": {"cpuid_modifiers": [], "msr_modifiers": []}
    }
  }
}
```

- When the host matches an entry, `atelet` stamps `cpu_model=template:<profile>` instead of the raw `family:model`, and `ateworker-firecracker` sends `PUT /cpu-config` on cold boots (never on `PUT /snapshot/load`). Unmapped hosts fail closed to their raw `family:model`. Lookup matches `family:model` without stepping (for example, `6:85` covers both Skylake-SP and Cascade Lake-SP) and performs no startup CPUID/MSR check. Adding a model to `cpu-template-map` changes `sandbox_bundle_hash`, so prior `template:<profile>` snapshots cannot restore `MEMORY` onto the new version unless the older version remains restorable.
- `atelet` checks JSON syntax and the 50 KiB per-model size cap. Firecracker validates the `/cpu-config` top-level keys on cold boot, so a mistyped key still registers `template:<profile>` and fails at `PUT /cpu-config`.
- `ateworker-firecracker` declares the `firecracker-cpu-template` capability; `atelet` rejects `template:<profile>` runtimes from older workers that do not declare it.
- On `linux/amd64`, `ateworker-firecracker` probes `/dev/kvm` at startup and stamps `kvm_tsc=scalable` when `KVM_CAP_TSC_CONTROL` is supported, or `<N>khz` (`KVM_GET_TSC_KHZ`) otherwise. A `scalable` worker restores any valid `kvm_tsc` snapshot. Two non-scalable hosts match when `snap >= worker` (handled by Linux KVM software `tsc_catchup`) or within `200 ppm` below `worker`, and fall back to `ROOTFS` otherwise. Note that `ROOTFS` fallbacks still drop unflushed buffered writes on journal-less ext4 until [#67](https://github.com/gke-labs/substrate-rl/issues/67) is fixed.
- **Upgrade and rollback:** While `ateworker-firecracker` rolls ahead of `ate-api-server`, an older `ate-api-server` compares `kvm_tsc` by exact string equality, so `scalable` vs `<N>khz`, sub-ppm drift, and faster-to-slower hops (for example `2300000khz` -> `2100000khz`) temporarily fall back to `ROOTFS` until `ate-api-server` updates. Snapshots taken before `kvm_tsc` existed omit the attribute and still match faster-TSC hosts until re-checkpointed. If workers roll back to a build that does not report `kvm_tsc`, snapshots already stamped with `kvm_tsc` do not match those workers and fall back to `ROOTFS` (cold boot) until re-checkpointed.

## Sparse zstd memory snapshot compression

`ateworker-firecracker` supports opt-in userspace sparse zstd compression of Firecracker `MEMORY` checkpoint `memory-ranges` files via `--compress-memory-snapshots` (`off`, `none`, `zstd`, or `zstd-raw`; default `off`, overridden by `ATE_FC_COMPRESS_SNAPSHOTS` when the flag is unset).

- **Scope:** Compresses every `MEMORY` checkpoint written by the worker into `memory-ranges.cmem` (removing the uncompressed `memory-ranges` file). Because `CheckpointWorkloadRequest` carries fidelity rather than upload mode, this applies to both locally parked snapshots and checkpoints later uploaded to object storage or promoted as shared goldens.
- **`ATEFCMEM` v2 format:** A 36-byte header (`ATEFCMEM` magic, version `2`, codec, 3 reserved zero bytes, logical size, chunk count, CRC-32C header checksum, and CRC-32C chunk-table checksum; numbered v2 to match `ATESPRSE` v2, with no v1 in this repo) followed by a contiguous chunk `(offset, length)` table and independent zstd frames of fixed 8 MiB uncompressed input chunks containing `(offset, length, data)` non-zero 4 KiB-aligned runs terminated by an end sentinel. Unlike `ATESPRSE` v2 (which is a single streaming upload format over object storage), `ATEFCMEM` v2 stores a random-access chunk table so local restore can decompress chunks in parallel via lock-free `WriteAt` while bounding encoder heap and decoder concurrency. If encoder or destination compression fails on a non-canceled checkpoint with an intact regular `memory-ranges` file (for example due to `ENOSPC` on `tmpfs`), the worker removes any stale `.cmem`, sparsifies `memory-ranges` in place on non-full non-merge snapshots, logs a warning, and keeps the complete uncompressed `memory-ranges` file intact rather than failing the checkpoint; source read, stat, and invalid-extent errors abort the checkpoint.
- **Trade-offs on durable/golden snapshots:** Uploaded `.cmem` files are additionally wrapped in `ATESPRSE` v2 by the object-storage uploader (double compression). Shared golden snapshots stored as `.cmem` decompress into per-actor private `fc-restore-mem/memory-ranges` files on restore, losing `cacheModeLink` shared-inode `MAP_PRIVATE` deduplication across clones.
- **Compatibility, rollout, and rollback:** Workers running this binary unconditionally advertise the `firecracker-compressed-memory-v2` capability (even when `--compress-memory-snapshots=off`), and `recordCompletedCheckpoint` stamps it in `CheckpointWorkloadResponse.Capabilities.Required` whenever `memory-ranges.cmem` is produced. Because `ate-api-server` does not relax `RequiredCapabilities` on `ROOTFS` fallback, use a two-step rollout: deploy worker binaries with `--compress-memory-snapshots=off` first so every node can restore `.cmem`, then enable `zstd` or `zstd-raw`. Rolling back to `--compress-memory-snapshots=off` is safe on post-PR binaries; rolling back to pre-PR binaries while `.cmem` snapshots exist prevents those older workers from scheduling or restoring them. Restoring a compressed `.cmem` snapshot also requires a positive actor memory limit (`MemoryBytes >= snapshot logical size`; zero or smaller limits are rejected before decompressing into `tmpfs`, while uncompressed `memory-ranges` preserves legacy behavior).

## Limitations

- `amd64` only (`arm64` is not wired).
- External CSI volumes return `Unimplemented`.
- No `jailer` (uses a capability-dropped netns helper + default Firecracker seccomp).
- Without hardware TSC scaling (`KVM_CAP_TSC_CONTROL == 0`), faster-to-slower `MEMORY` restores run in Linux KVM software `tsc_catchup` mode with no upper frequency-gap cap. Between VM-exits the raw TSC ticks at the slower host rate and steps forward on VM-entry, so guest code reading the TSC directly can see clock jumps that grow with the frequency gap. The destination worker also stamps its own lower `kvm_tsc` rate on the next snapshot, so a round-trip back to the faster host (for example `c4 -> n4 -> c4`) falls back to `ROOTFS` (cold boot) on the return hop.

## Bare-metal A/B summary

5-round alternating benchmark on `swebench-astropy-7336` (GKE `c3-highcpu-192-metal`, p50):

| Metric | Cloud Hypervisor | Firecracker | Delta |
|---|---:|---:|---:|
| Cached cold start (`ResumeActor`) | 263.6 ms | 54.6 ms | -79.3% |
| Warm `ResumeActor` | 312.0 ms | 53.1 ms | -83.0% |
| Exec wall (per chunk) | 1,902 ms | 1,196 ms | -37.1% |
| Per-actor peak PSS | 246.3 MiB | 196.1 MiB | -20.4% |
| Cycle 4 GCS snapshot | 93.0 MiB | 65.5 MiB | -29.6% |
