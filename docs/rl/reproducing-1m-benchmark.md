---
docsite: false
---

# Reproducing the 1M-Scale Multi-Turn RL Benchmark on GKE

This guide shows how to set up and run the multi-turn reinforcement learning (RL) benchmark at over one million concurrent active sandboxes across 36,000+ unique container images on a single Google Kubernetes Engine (GKE) cluster.

Everything in this guide uses public code from two repositories:

- **[`gke-labs/substrate-rl`](https://github.com/gke-labs/substrate-rl)** (this repo, `dev` branch): Agent Substrate control plane, gVisor workers, RL scale fixes, and the bundled Riptide image-streaming plugin (`_fork/extern/image-provider-plugin-riptide/`).
- **[`gke-labs/env-rl`](https://github.com/gke-labs/env-rl)** (`main` branch): the `ate-env-api` environment service and the `swebench-loader` benchmark driver.

---

## How the benchmark works

The benchmark simulates a multi-turn RL training loop with a large fleet of isolated sandboxes:

1. **Cold start (Step 1):** 16 parallel `swebench-loader` Jobs create ~2.19 million sandboxes across 36,000+ distinct container images, keeping over 1 million sandboxes active at the same time across two waves per step. Each sandbox runs a fast startup check (`probe`), waits for simulated model think time (`THINK`), runs a lightweight command (`act`), and suspends locally (`suspend-async`).
2. **Warm resume turns (Steps 2 and 3):** Every sandbox wakes up from its local checkpoint, runs the next turn, waits for `THINK`, and suspends again.
3. **Cleanup:** After Step 3 finishes, every sandbox is deleted cleanly so zero actors or worker assignments remain in PostgreSQL.

```text
swebench-loader (16 Jobs)
        │  gRPC (-connections 64)
        ▼
  ate-env-api (14 pods)
        │  gRPC + mTLS
        ├──► ate-api-server (10 pods) ──► PostgreSQL (1 dedicated node)
        │
        └──► atenet-router (12 pods)  ──► Worker nodes (~628 VMs, 11,800 vCPUs)
                                           ├── atelet (checkpoint/restore on tmpfs)
                                           ├── image-provider-riptide (gcfsd-v2 streaming)
                                           └── ateworker-gvisor (~10,300 worker pods)
```

---

## Before you start

Read these notes before provisioning a cluster. They cover every key setting needed at one-million scale:

- **Use GKE Container-Optimized OS (`COS_CONTAINERD`) nodes.** The bundled Riptide plugin uses `gcfsd-v2` and `containerd-gcfs-grpc`, which GKE preinstalls under `/home/kubernetes/bin` on `COS_CONTAINERD` nodes.
- **Mirror your 36,000+ container images into a regional Artifact Registry first.** Put the registry in the same GCP region as your GKE cluster. Pulling tens of terabytes across the public internet hits upstream rate limits and adds cross-region latency.
- **Turn off Riptide disk layer caching (`ENABLE_GCFS_LAYER_CACHING=false`) and place the Riptide cache on local SSD.** With 36,000+ distinct images, saving full uncompressed layers on node disks fills up nodes and slows down cold starts. Streaming directly from same-region Artifact Registry keeps cold starts fast.
- **Enable the `ImageProviderPlugin` preview gate.** Pass `--preview=ImageProviderPlugin` when installing Substrate. Without it, `atelet` ignores the Riptide socket and tries to pull full images to local disk.
- **Mount `tmpfs` at `/var/lib/ate/snapshots` and delay background snapshot uploads (`--snapshot-upload-delay=30m`).** Multi-turn RL suspends and resumes sandboxes on the same worker node between turns. Keeping local checkpoints in `tmpfs` keeps resumes fast and avoids flooding object storage during active steps.
- **Pre-expand dataset shards round-robin (`-rollouts 1`).** In `-mode steps`, passing `-rollouts 60` directly schedules all 60 copies of image 1 onto one node at the same time. Pre-expanding the manifest round-robin across 16 shards (Step 5) spreads images evenly across the fleet, matching a real RL trainer batch.
- **Restart `ate-env-api` whenever you resize `ate-api-server`.** `ate-env-api` holds long-lived gRPC (HTTP/2) connections to `ate-api-server`. Restarting `ate-env-api` after changing the `ate-api-server` replica count balances connections evenly across every API server pod.
- **Start with the 1-shard smoke test (Step 6).** Verify image streaming, authentication, suspend, and wake on 100 images before launching all 16 shards.

### Local tools required

Install these tools on your workstation and ensure `$HOME/go/bin` is on your `PATH`:

| Tool | Purpose |
| :--- | :--- |
| `gcloud` | Create the GKE cluster, node pools, Artifact Registry, and Cloud Storage bucket |
| `kubectl` | Apply manifests, monitor pods, and run database checks |
| `kustomize` | Render the bundled Riptide manifests |
| `ko` | Build and push Substrate, Riptide, `ate-env-api`, and `swebench-loader` images |
| `go` (1.24+) | Run `ate-setup`, `ate-env`, `kubectl-ate`, and `swebench-loader` |
| `python3` (3.10+) | Split round-robin shards and run the fast parallel result verifier |

Set your shared environment variables once and keep them exported in your shell:

```bash
export PROJECT_ID="your-gcp-project"
export REGION="us-central1"
export ZONE="us-central1-b"
export CLUSTER="substrate-rl-1m"
export REPO="${REGION}-docker.pkg.dev/${PROJECT_ID}/substrate-rl"
export BUCKET="your-substrate-snapshots-bucket"
export KO_DOCKER_REPO="${REPO}"
export PATH="${HOME}/go/bin:${PATH}"
```

Clone both repositories side by side:

```bash
git clone -b dev https://github.com/gke-labs/substrate-rl.git
git clone -b main https://github.com/gke-labs/env-rl.git
```

---

## Step 1: Create the GKE cluster and node pools

Create a GKE 1.36+ cluster with `PodCertificateRequest` and `ClusterTrustBundle` enabled (enabled by default on GKE 1.37+; pass `--enable-kubernetes-unstable-apis` on GKE 1.36). Use regional or multi-zone worker pools with roughly 11,800 worker vCPUs and dedicated pools for the control plane and PostgreSQL.

### Recommended cluster layout

| Node pool | Role | Example machine type | Nodes | Node labels / taints |
| :--- | :--- | :--- | ---: | :--- |
| `rl-workers-a` | gVisor sandbox workers | `n2-standard-16` (+ local NVMe SSD) | 336 | `ate.dev/sandboxClass=gvisor` (`NoSchedule` taint) |
| `rl-workers-b` | gVisor sandbox workers | `c3-standard-22-lssd` (local NVMe SSD) | 90 | `ate.dev/sandboxClass=gvisor` (`NoSchedule` taint) |
| `rl-workers-c` | gVisor sandbox workers | `c3-standard-22` (300+ GiB PD or local SSD) | 202 | `ate.dev/sandboxClass=gvisor` (`NoSchedule` taint) |
| `ate-control-plane` | `ate-api-server`, `atenet-router`, `ate-env-api`, `ate-controller`, loader Jobs | `c3-standard-44` | 7–10 | `ate.dev/workloadType=ate-system-infra:NoSchedule` |
| `ate-postgres` | Dedicated PostgreSQL primary | `c3-standard-88` (or larger) | 1 | `ate.dev/workloadType=ate-postgres:NoSchedule` |

> [!NOTE]
> You do not have to mix `n2` and `c3` worker pools. A single uniform pool of ~536 `c3-standard-22-lssd` nodes (11,792 vCPUs) works just as well and simplifies placement and shard widths. Make sure your VPC secondary Pod CIDR has enough room for ~10,300 worker pods plus system pods (a `/16` or `/17` Pod range).

Example cluster and node pool creation commands:

```bash
# 1. Create the Artifact Registry repository and snapshot bucket
gcloud artifacts repositories create substrate-rl \
  --project="${PROJECT_ID}" \
  --location="${REGION}" \
  --repository-format=docker

gcloud storage buckets create "gs://${BUCKET}" \
  --project="${PROJECT_ID}" \
  --location="${REGION}"

# 2. Create the GKE cluster (on GKE 1.37+, you can omit --enable-kubernetes-unstable-apis)
gcloud container clusters create "${CLUSTER}" \
  --project="${PROJECT_ID}" \
  --zone="${ZONE}" \
  --release-channel=rapid \
  --cluster-version=1.36 \
  --image-type=COS_CONTAINERD \
  --machine-type=e2-standard-4 \
  --num-nodes=2 \
  --workload-pool="${PROJECT_ID}.svc.id.goog" \
  --enable-ip-alias \
  --cluster-ipv4-cidr=/16 \
  --enable-kubernetes-unstable-apis=certificates.k8s.io/v1beta1/podcertificaterequests,certificates.k8s.io/v1beta1/clustertrustbundles

gcloud container clusters get-credentials "${CLUSTER}" \
  --project="${PROJECT_ID}" \
  --zone="${ZONE}"

# 3. Create the dedicated control-plane node pool
gcloud container node-pools create ate-control-plane \
  --project="${PROJECT_ID}" \
  --cluster="${CLUSTER}" \
  --zone="${ZONE}" \
  --image-type=COS_CONTAINERD \
  --machine-type=c3-standard-44 \
  --num-nodes=8 \
  --node-labels=ate.dev/workloadType=ate-system-infra \
  --node-taints=ate.dev/workloadType=ate-system-infra:NoSchedule

# 4. Create the dedicated PostgreSQL node pool
gcloud container node-pools create ate-postgres \
  --project="${PROJECT_ID}" \
  --cluster="${CLUSTER}" \
  --zone="${ZONE}" \
  --image-type=COS_CONTAINERD \
  --machine-type=c3-standard-88 \
  --num-nodes=1 \
  --node-labels=ate.dev/workloadType=ate-postgres \
  --node-taints=ate.dev/workloadType=ate-postgres:NoSchedule

# 5. Create gVisor worker node pools (example: uniform c3-standard-22-lssd pool,
#    spread across zones as needed for quota)
gcloud container node-pools create rl-workers \
  --project="${PROJECT_ID}" \
  --cluster="${CLUSTER}" \
  --zone="${ZONE}" \
  --image-type=COS_CONTAINERD \
  --machine-type=c3-standard-22-lssd \
  --ephemeral-storage-local-ssd=count=1 \
  --num-nodes=536 \
  --max-pods-per-node=64 \
  --node-labels=ate.dev/sandboxClass=gvisor,rl-pool=workers \
  --node-taints=ate.dev/sandboxClass=gvisor:NoSchedule
```

---

## Step 2: Prepare worker nodes

Every worker node needs three host-level settings before `atelet` and Riptide start:

1. **Larger Linux kernel tables:** Raise ARP/neighbor table thresholds (`gc_thresh1..3`) and `fs.inotify.max_user_instances` so each node can host hundreds of active gVisor sandboxes.
2. **`tmpfs` for local snapshots:** Mount a memory-backed `tmpfs` (`size=55%`) at `/var/lib/ate/snapshots` so local suspend and resume avoid disk I/O.
3. **Local SSD bind-mount for Riptide:** When a node has a local NVMe SSD at `/mnt/stateful_partition/kube-ephemeral-ssd`, bind-mount a directory on it to `/var/lib/ate/image-plugin-cache/riptide-gcfs` so `gcfsd-v2` metadata and content cache stay off the boot disk.

Create the `ate-system` namespace first, then apply the node-prep DaemonSet:

```bash
kubectl create namespace ate-system --dry-run=client -o yaml | kubectl apply -f -

cat <<'EOF' | kubectl apply -f -
apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: rl-worker-node-prep
  namespace: ate-system
spec:
  selector:
    matchLabels:
      app: rl-worker-node-prep
  template:
    metadata:
      labels:
        app: rl-worker-node-prep
    spec:
      hostPID: true
      hostNetwork: true
      nodeSelector:
        ate.dev/sandboxClass: gvisor
      tolerations:
      - key: ate.dev/sandboxClass
        operator: Exists
        effect: NoSchedule
      containers:
      - name: prep
        image: busybox:1.36
        securityContext:
          privileged: true
        command:
        - /bin/sh
        - -ec
        - |
          nsenter -t 1 -m -u -i -n -- /bin/sh -ec '
            # 1. Raise kernel neighbor and inotify limits
            sysctl -w net.ipv4.neigh.default.gc_thresh1=4096
            sysctl -w net.ipv4.neigh.default.gc_thresh2=16384
            sysctl -w net.ipv4.neigh.default.gc_thresh3=32768
            sysctl -w fs.inotify.max_user_instances=131072
            sysctl -w fs.inotify.max_user_watches=1048576

            # 2. Mount tmpfs for fast local suspend/resume checkpoints
            mkdir -p /var/lib/ate/snapshots
            if ! mountpoint -q /var/lib/ate/snapshots; then
              mount -t tmpfs -o size=55%,mode=0755 tmpfs /var/lib/ate/snapshots
            fi

            # 3. Bind-mount local NVMe SSD for Riptide cache when present
            mkdir -p /var/lib/ate/image-plugin-cache/riptide-gcfs
            if [ -d /mnt/stateful_partition/kube-ephemeral-ssd ] && ! mountpoint -q /var/lib/ate/image-plugin-cache/riptide-gcfs; then
              mkdir -p /mnt/stateful_partition/kube-ephemeral-ssd/ate-riptide-gcfs
              mount --bind /mnt/stateful_partition/kube-ephemeral-ssd/ate-riptide-gcfs /var/lib/ate/image-plugin-cache/riptide-gcfs
            fi
          '
          sleep infinity
EOF

kubectl -n ate-system rollout status ds/rl-worker-node-prep --timeout=300s
```

---

## Step 3: Install Agent Substrate (`substrate-rl`) and Riptide

### 3.1 Install the Substrate control plane and `atelet`

From the `substrate-rl` checkout, run `ate-setup` with `--cluster-size=size10`, `--cordon-system-infra-components`, and `--preview=ImageProviderPlugin`:

- `--cluster-size=size10` applies the large PostgreSQL config (`max_wal_size=16GB`, `autovacuum_max_workers=6`, `random_page_cost=1.1`), sets `ATE_API_POSTGRES_POOL_MAX_CONNS=64`, and raises `podcertificate-controller` rate limits.
- `--cordon-system-infra-components` pins control-plane pods to `ate-control-plane` and PostgreSQL to `ate-postgres`.
- `--preview=ImageProviderPlugin` tells `atelet` to prepare container images through `/run/ate/image-provider.sock` whenever the Riptide plugin is running.
- `--ingress-allowed-spiffe-ids` allows `ate-env-api` in namespace `ate-env` to reach actors through `atenet-router`.

```bash
cd substrate-rl

go run ./cmd/ate-setup \
  --cluster-size=size10 \
  --cordon-system-infra-components \
  --preview=ImageProviderPlugin \
  --ingress-allowed-spiffe-ids="spiffe://cluster.local/ns/ate-env/sa/ate-env-api" \
  --credential-provider='{"enabled":false}' \
  --rollout-timeout=300s \
  deploy ate-system \
  --storage-bucket-name="${BUCKET}"
```

Also publish the `ateworker-gvisor` image and note the digest-pinned image reference it prints (you will pass it to `ate-env manifest` in Step 4):

```bash
go run ./cmd/ate-setup publish worker-images
```

### 3.2 Size the control plane and tune flags for 1M scale

This tested control-plane profile uses a small footprint while leaving comfortable headroom at 1M active sandboxes:

| Component | Namespace | Replicas | CPU req / limit | Key settings |
| :--- | :--- | ---: | :--- | :--- |
| `ate-api-server` | `ate-system` | 10 | `4` / `8` | `ATE_API_POSTGRES_POOL_MAX_CONNS=64`, `--authz-cache-ttl=5m`, `--template-reconciler-workers=20` |
| `atenet-router` | `ate-system` | 12 | `8` / `14` | `--ingress-allowed-spiffe-ids=spiffe://cluster.local/ns/ate-env/sa/ate-env-api` |
| `ate-controller` | `ate-system` | 1 | default | default |
| `postgres` | `ate-system` | 1 | `44` / `44` | `2 TiB pd-balanced`, `max_connections=1000`, `max_wal_size=16GB`, `synchronous_commit=on`, `autovacuum=on` |
| `atelet` | `ate-system` | DaemonSet | default | `--preview=ImageProviderPlugin`, `--snapshot-upload-delay=30m` |

Apply the control-plane sizing and flags:

```bash
# 1. Size ate-api-server, enable authz scope cache TTL, and keep pool at 64 conns/pod
kubectl -n ate-system patch configmap ate-api-server-envvars --type merge \
  -p '{"data":{"ATE_API_POSTGRES_POOL_MAX_CONNS":"64"}}'

kubectl -n ate-system patch deploy ate-api-server --type json -p '[
  {"op":"replace","path":"/spec/replicas","value":10},
  {"op":"replace","path":"/spec/template/spec/containers/0/resources/requests/cpu","value":"4"},
  {"op":"replace","path":"/spec/template/spec/containers/0/resources/limits/cpu","value":"8"}
]'

# Add --authz-cache-ttl=5m and --template-reconciler-workers=20 if not already present
kubectl -n ate-system get deploy ate-api-server -o json \
  | python3 -c '
import json, sys
d = json.load(sys.stdin)
args = d["spec"]["template"]["spec"]["containers"][0].setdefault("args", [])
for flag in ("--authz-cache-ttl=5m", "--template-reconciler-workers=20"):
    key = flag.split("=")[0]
    args = [a for a in args if not a.startswith(key + "=")]
    args.append(flag)
d["spec"]["template"]["spec"]["containers"][0]["args"] = args
print(json.dumps(d))
' | kubectl apply -f -

# 2. Scale atenet-router to 12 replicas
kubectl -n ate-system patch deploy atenet-router --type json -p '[
  {"op":"replace","path":"/spec/replicas","value":12},
  {"op":"replace","path":"/spec/template/spec/containers/0/resources/requests/cpu","value":"8"},
  {"op":"replace","path":"/spec/template/spec/containers/0/resources/limits/cpu","value":"14"}
]'

# 3. Raise PostgreSQL max_connections to 1000 (10 API pods x 64 pool + overhead + headroom)
#    and verify postgres has at least 44 vCPUs and a 2 TiB pd-balanced PVC.
kubectl -n ate-system get cm postgres-config -o json \
  | python3 -c '
import json, re, sys
cm = json.load(sys.stdin)
conf = cm["data"]["postgresql.conf"]
conf = re.sub(r"max_connections\s*=\s*\d+", "max_connections = 1000", conf)
cm["data"]["postgresql.conf"] = conf
print(json.dumps(cm))
' | kubectl apply -f -

kubectl -n ate-system rollout restart sts/postgres
kubectl -n ate-system rollout status sts/postgres --timeout=300s

# 4. Delay background GCS snapshot uploads on atelet so local suspend stays in tmpfs during active steps
kubectl -n ate-system get ds atelet -o json \
  | python3 -c '
import json, sys
ds = json.load(sys.stdin)
args = ds["spec"]["template"]["spec"]["containers"][0].setdefault("args", [])
args = [a for a in args if not a.startswith("--snapshot-upload-delay=")]
args.append("--snapshot-upload-delay=30m")
ds["spec"]["template"]["spec"]["containers"][0]["args"] = args
print(json.dumps(ds))
' | kubectl apply -f -

kubectl -n ate-system rollout status deploy/ate-api-server --timeout=300s
kubectl -n ate-system rollout status deploy/atenet-router --timeout=180s
kubectl -n ate-system rollout status ds/atelet --timeout=300s
```

### 3.3 Deploy the bundled Riptide image provider plugin

Build and deploy the Riptide DaemonSet directly from `_fork/extern/image-provider-plugin-riptide/` inside `substrate-rl`, then turn off disk layer caching and set the `gcfsd-v2` cache budget:

```bash
(
  cd _fork/extern/image-provider-plugin-riptide
  kustomize build manifests \
    | ko resolve -f - \
    | kubectl apply -f -
)

# Restrict to gVisor worker nodes, disable disk layer caching, and size the local SSD cache
kubectl -n ate-system patch ds image-provider-riptide --type merge -p '{
  "spec": {
    "template": {
      "spec": {
        "nodeSelector": {
          "ate.dev/sandboxClass": "gvisor"
        }
      }
    }
  }
}'

kubectl -n ate-system set env ds/image-provider-riptide -c riptide-provider \
  ENABLE_GCFS_V2_API=true \
  ENABLE_GCFS_LAYER_CACHING=false \
  ENABLE_USERNAMESPACE_SUPPORT=false \
  CLEAR_CACHE_ON_START=true \
  GCFSD_CACHE_SIZE_MIB=153600

kubectl -n ate-system rollout status ds/image-provider-riptide --timeout=300s
```

Verify that every worker node reports a Ready `image-provider-riptide` pod before continuing:

```bash
kubectl -n ate-system get ds image-provider-riptide atelet
```

---

## Step 4: Install Env-RL (`gke-labs/env-rl`), WorkerPools, and the Base ActorTemplate

Switch to the `env-rl` checkout and install the `ate-env` CLI, `ate-env-api`, and `kubectl-ate` (from `substrate-rl`):

```bash
# Install kubectl-ate from substrate-rl
(cd substrate-rl && go install ./cmd/kubectl-ate)

# Build and push ate-env-api and ate-env-guest from env-rl
cd env-rl
go install ./cmd/ate-env
make images
```

Note the digest-pinned `ate-env-api` and `ate-env-guest` image references printed by `make images`, along with the `ateworker-gvisor` image from Step 3.1:

```bash
export ATE_ENV_API_IMAGE="${REPO}/ate-env-api@sha256:<digest>"
export ATE_ENV_GUEST_IMAGE="${REPO}/ate-env-guest@sha256:<digest>"
export WORKER_IMAGE="${REPO}/ateworker-gvisor@sha256:<digest>"
```

### 4.1 Create the `ate-env` atespace, access policies, and `ate-env-api`

```bash
# Create the atespace and grant ate-env-api access (plus global viewer for placement domains)
kubectl ate create atespace ate-env
ate-env manifest access-policy | kubectl ate create access-policy -a ate-env -f -
ate-env manifest access-policy --global
# Merge the printed global viewer binding into your cluster's global access policy
# (see env-rl docs/deployment.md for exact merge steps).

# Deploy ate-env namespace, service account, service, and ate-env-api
ate-env manifest \
  --api-image "${ATE_ENV_API_IMAGE}" \
  --worker-image "${WORKER_IMAGE}" | kubectl apply -f -

# Create the bearer token secret (creates Secret/ate-env-api-token)
ate-env manifest auth-secret | kubectl create -f -
```

Scale `ate-env-api` to **14 replicas** (4 vCPU each) pinned to `ate-control-plane`, and set `-router-pool-size=16`, `-wake-budget=5m`, and `-reactive-wake=false`:

```bash
kubectl -n ate-env patch deploy ate-env-api --type merge -p '{
  "spec": {
    "replicas": 14,
    "template": {
      "spec": {
        "nodeSelector": {
          "ate.dev/workloadType": "ate-system-infra"
        },
        "tolerations": [
          {
            "key": "ate.dev/workloadType",
            "operator": "Equal",
            "value": "ate-system-infra",
            "effect": "NoSchedule"
          }
        ]
      }
    }
  }
}'

kubectl -n ate-env get deploy ate-env-api -o json \
  | python3 -c '
import json, sys
d = json.load(sys.stdin)
c = d["spec"]["template"]["spec"]["containers"][0]
c.setdefault("resources", {})["requests"] = {"cpu": "4"}
c["resources"]["limits"] = {"cpu": "4"}
args = c.setdefault("args", [])
for flag in ("-router-pool-size=16", "-wake-budget=5m", "-reactive-wake=false"):
    key = flag.split("=")[0]
    args = [a for a in args if not a.startswith(key + "=")]
    args.append(flag)
c["args"] = args
print(json.dumps(d))
' | kubectl apply -f -

kubectl -n ate-env rollout status deploy/ate-env-api --timeout=180s
```

> [!TIP]
> If you ever scale `ate-api-server` up or down later, run `kubectl -n ate-env rollout restart deploy/ate-env-api` right after `ate-api-server` finishes rolling out. That reopens HTTP/2 connections evenly across all `ate-api-server` pods.

### 4.2 Size the `WorkerPool` and register the base `ActorTemplate`

Scale your gVisor `WorkerPool` so worker pods cover all worker nodes (roughly 16 worker pods per `n2-standard-16` node or 18–20 per `c3-standard-22` node, totaling ~10,300 running worker pods across ~11,800 worker vCPUs). Each worker pod exposes its container resource limits as its scheduling capacity.

Next, generate the base `ActorTemplate` (`rl-base`) using `ate-env manifest template` and add `resources.requests` (supported in `substrate-rl` via worker overcommit) so the scheduler books the active fraction of a sandbox while enforcing the full burst limit:

```bash
ate-env manifest template \
  --template rl-base \
  --atespace ate-env \
  --guest-image "${ATE_ENV_GUEST_IMAGE}" \
  --cpu 1 \
  --memory 2Gi > /tmp/rl-base-template.yaml
```

Edit `/tmp/rl-base-template.yaml` to add a `requests` block under `resources` sized for your target active density on each worker pod (for example, `cpuMillicores: 150` and `memoryBytes` set to `worker_memory_capacity / target_active_sandboxes_per_worker`), then register it:

```bash
kubectl ate create actor-template -a ate-env -f /tmp/rl-base-template.yaml
```

Wait until all worker pods are `Running` and registered in PostgreSQL:

```bash
kubectl -n ate-system exec postgres-0 -c postgres -- \
  psql -U postgres -d atepg -tAc "SELECT count(*) FROM substrate.workers;"
```

---

## Step 5: Prepare the image manifest, placement plan, and 16 round-robin shards

### 5.1 Mirror images and build `rl-36k.jsonl`

Mirror your 36,000+ container images into your regional Artifact Registry (`${REPO}`), and write a JSONL dataset manifest (`rl-36k.jsonl`) with one digest-pinned JSON object per line:

```json
{"instance_id": "task-000001", "image": "us-central1-docker.pkg.dev/your-project/substrate-rl/task-000001@sha256:..."}
```

> [!NOTE]
> Every image reference must be pinned by digest (`repo/name@sha256:...`). Tag-only references are rejected by `ate-env-api`.

### 5.2 Generate the placement plan

Export your cluster's placement domains and build `image-placement.json` so repeated rollouts of the same image route to the same worker domain (maximizing Riptide cache locality):

```bash
cd env-rl

ate-env placement-domains --template rl-base --json > /tmp/domains.json

go run ./cmd/benchmarking/swebench-loader plan-placement \
  -dataset /tmp/rl-36k.jsonl \
  -domains /tmp/domains.json \
  -replication 1 \
  -out /tmp/image-placement.json
```

### 5.3 Split into 16 round-robin shards (`-rollouts 1`)

Instead of passing `-rollouts 60` directly to `swebench-loader -mode steps`, pre-expand the dataset round-robin across 16 shard files (`shard-01.jsonl` through `shard-16.jsonl`) and run each shard with `-rollouts 1`. This spreads rollouts of the same image evenly across waves and prevents 60 cold boots of image 1 from landing on one node at the same time.

```bash
mkdir -p /tmp/shards

python3 - <<'EOF'
import json
from pathlib import Path

src = Path("/tmp/rl-36k.jsonl")
out_dir = Path("/tmp/shards")
num_shards = 16
rollouts_per_image = 60  # ~36,500 images x 60 ~= 2.19M total sandboxes

rows = [json.loads(line) for line in src.open() if line.strip()]
print(f"Loaded {len(rows)} unique images")

handles = [(out_dir / f"shard-{i+1:02d}.jsonl").open("w") for i in range(num_shards)]
try:
    total = 0
    for r in range(rollouts_per_image):
        for idx, row in enumerate(rows):
            shard_idx = (idx + r) % num_shards
            out_row = dict(row)
            out_row["instance_id"] = f"{row['instance_id']}-r{r}"
            handles[shard_idx].write(json.dumps(out_row) + "\n")
            total += 1
finally:
    for h in handles:
        h.close()

print(f"Wrote {total} expanded rows across {num_shards} shards in {out_dir}")
EOF
```

---

## Step 6: Run a 1-shard smoke test

Before launching all 16 shards, run a 2-minute smoke test on 100 images (300 total tasks across 3 steps) to confirm that Riptide image streaming, mTLS routing, `tmpfs` suspend, and warm wake all work with zero errors:

```bash
head -n 100 /tmp/shards/shard-01.jsonl > /tmp/smoke-100.jsonl
mkdir -p /tmp/smoke-out && cd /tmp/smoke-out

AUTH_TOKEN_SECRET=ate-env-api-token \
LOADER_NODEPOOL=ate-control-plane \
LOADER_TOLERATION_KEY=ate.dev/workloadType \
  /path/to/env-rl/benchmarking/swebench/run-in-cluster.sh \
    repro-smoke /tmp/smoke-100.jsonl \
    -mode steps -park suspend-async -park-each \
    -steps 3 -rollouts 1 \
    -width 100 -create-width 50 -wake-width 50 \
    -connections 16 -delete-rate 200 \
    -base-template rl-base \
    -placement /tmp/image-placement.json \
    -trajectory workload-rl-think -set THINK=5s
```

Confirm the log prints `"failed":0` and `loader exit code 0` before running the full benchmark.

---

## Step 7: Run the full 1M-scale benchmark

### Key pacing flags

| Flag | Recommended value | What it controls |
| :--- | :--- | :--- |
| `-mode steps` | `steps` | Multi-turn RL step loop with a barrier between steps |
| `-park suspend-async` | `suspend-async` | Local checkpoint on worker `tmpfs` between turns (background upload delayed by `atelet`) |
| `-park-each` | enabled (required) | Suspends each sandbox as soon as its turn ends instead of holding all ~2.19M sandboxes awake at once; required whenever total sandboxes exceed `-width` |
| `-steps` | `3` | 1 cold-start step + 2 warm-resume steps (~6.57M total tasks across ~2.19M sandboxes) |
| `-rollouts` | `1` | Already expanded round-robin in Step 5.3 |
| `-width` | `66000` per shard | Concurrent active sandboxes per shard (`16 × 66,000 = 1,056,000` concurrent active total; adjust proportionally if your worker pools have uneven sizes) |
| `-create-width` | `250` per shard | In-flight cold starts per shard (bounds burst pressure on Riptide and control plane while sustaining >5,000 starts/s across 16 shards) |
| `-wake-width` | `150` per shard | In-flight warm resumes per shard |
| `-connections` | `64` | gRPC connections per loader pod to `ate-env-api` |
| `-delete-rate` | `6000` | Sandbox delete rate cap per shard at the end of Step 3 |
| `-wake-budget` | `4m` | Retry budget for waking sandboxes under peak load |
| `-trajectory workload-rl-think` | built-in | Built-in `env-rl` multi-turn RL trajectory (`probe` -> `THINK` sleep -> `act`) |
| `-set THINK=180s` | `180s` | Simulated model think time per turn; long enough for all 16 shards to reach 100% of `-width` at the same time (>1M concurrent active sandboxes) without leaving a long idle gap before Wave 2 |

### Launch all 16 shards

Run this script from a clean output directory. Each shard runs as an in-cluster Kubernetes Job pinned to `ate-control-plane` and copies its `.jsonl` event file back to your workstation when finished:

```bash
mkdir -p /tmp/run-1m && cd /tmp/run-1m

export NAMESPACE="ate-env"
export AUTH_TOKEN_SECRET="ate-env-api-token"
export LOADER_NODEPOOL="ate-control-plane"
export LOADER_TOLERATION_KEY="ate.dev/workloadType"
export LOADER_CPU_REQUEST=4
export LOADER_MEM_REQUEST=6Gi
export LOADER_MEM_LIMIT=16Gi
export SKIP_REPORT=1
export KODATA_LOCK_TIMEOUT=900

PIDS=()
for i in $(seq -w 1 16); do
  /path/to/env-rl/benchmarking/swebench/run-in-cluster.sh \
    "rl1m-s${i}" "/tmp/shards/shard-${i}.jsonl" \
    -mode steps -park suspend-async -park-each \
    -steps 3 -rollouts 1 \
    -width 66000 -create-width 250 -wake-width 150 \
    -connections 64 -delete-rate 6000 -wake-budget 4m \
    -base-template rl-base \
    -placement /tmp/image-placement.json \
    -trajectory workload-rl-think -set THINK=180s \
    > "rl1m-s${i}.log" 2>&1 &
  PIDS+=($!)
  sleep 6
done

FAILED=0
for idx in "${!PIDS[@]}"; do
  s=$(printf "%02d" $((idx + 1)))
  if wait "${PIDS[$idx]}"; then
    echo "shard ${s}: OK"
  else
    echo "shard ${s}: FAILED (check rl1m-s${s}.log)"
    FAILED=$((FAILED + 1))
  fi
done
echo "All 16 shards finished (failed_shards=${FAILED})"
```

> [!NOTE]
> The 16-shard run takes roughly 25–35 minutes end to end and writes ~9 GB of event logs (`rl1m-s01.jsonl` through `rl1m-s16.jsonl`). `SKIP_REPORT=1` avoids launching 16 simultaneous local Go builds at exit so you can aggregate all 16 shards together in Step 8.

---

## Step 8: Verify results and check for zero leaked sandboxes

### 8.1 Run the fast parallel result verifier

Running `swebench-loader report` across ~9 GB of JSONL takes several minutes and high RAM. Use this Python 3 standard-library script instead; it processes all 16 shards in parallel in under a minute and reports total tasks, failures, peak concurrent active sandboxes, sustained 5-minute start/resume throughput, and cold-start / warm-resume medians:

```bash
python3 - /tmp/run-1m 11800 <<'EOF'
import concurrent.futures
import datetime
import glob
import json
import os
import sys

run_dir = sys.argv[1]
worker_vcpus = int(sys.argv[2])
files = sorted(glob.glob(os.path.join(run_dir, "rl1m-s*.jsonl")))
assert files, f"No shard JSONL files found in {run_dir}"

def parse_ts(s):
    return datetime.datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp()

def scan_shard(path):
    counts = {}
    failed = 0
    ttfic, wake, susp = [], [], []
    start_secs = []
    active_deltas = []
    with open(path) as f:
        for line in f:
            e = json.loads(line)
            ev = e.get("event")
            counts[ev] = counts.get(ev, 0) + 1
            if ev == "task" and e.get("ok") is False:
                failed += 1
            ts = parse_ts(e["ts"])
            t = int(ts)
            dur_s = e.get("dur_ms", 0.0) / 1000.0
            if ev == "create":
                start_secs.append(t)
                active_deltas.append((ts, 1))
            elif ev == "wake":
                start_secs.append(t)
                active_deltas.append((ts, 1))
                wake.append(e["dur_ms"])
            elif ev == "ttfic":
                ttfic.append(e["dur_ms"])
            elif ev == "suspend":
                active_deltas.append((ts - dur_s, -1))
                susp.append(e["dur_ms"])
            elif ev == "delete":
                active_deltas.append((ts - dur_s, -1))
    return counts, failed, ttfic, wake, susp, start_secs, active_deltas

totals = {}
total_failed = 0
all_ttfic, all_wake, all_susp = [], [], []
sec_starts = {}
all_deltas = []

with concurrent.futures.ProcessPoolExecutor() as pool:
    for counts, failed, ttfic, wake, susp, starts, deltas in pool.map(scan_shard, files):
        for k, v in counts.items():
            totals[k] = totals.get(k, 0) + v
        total_failed += failed
        all_ttfic.extend(ttfic)
        all_wake.extend(wake)
        all_susp.extend(susp)
        for t in starts:
            sec_starts[t] = sec_starts.get(t, 0) + 1
        all_deltas.extend(deltas)

# Peak concurrent active sandboxes across all 16 shards
all_deltas.sort(key=lambda x: x[0])
cur = peak_active = 0
for _, d in all_deltas:
    cur += d
    if cur > peak_active:
        peak_active = cur

# Peak 5-minute (300s) sustained starts+resumes per second
t_min, t_max = min(sec_starts), max(sec_starts)
arr = [sec_starts.get(t, 0) for t in range(t_min, t_max + 1)]
prefix = [0]
for v in arr:
    prefix.append(prefix[-1] + v)
peak_5m = max((prefix[min(len(arr), i + 300)] - prefix[i]) / 300.0 for i in range(len(arr)))

def pct(xs, p):
    xs.sort()
    return xs[min(len(xs) - 1, int(len(xs) * p))] / 1000.0 if xs else 0.0

print(f"Shards analyzed:           {len(files)}")
print(f"Sandboxes created/deleted: {totals.get('create', 0):,} / {totals.get('delete', 0):,}")
print(f"Tasks completed / failed:  {totals.get('task', 0):,} / {total_failed:,}")
print(f"Peak concurrent active:    {peak_active:,} ({peak_active / worker_vcpus:.1f} active/vCPU)")
print(f"Peak 5m starts+resumes/s:  {peak_5m:,.1f}/s")
print(f"Cold start (ttfic) P50:    {pct(all_ttfic, 0.50):.3f}s")
print(f"Warm resume (wake) P50:    {pct(all_wake, 0.50):.3f}s")
print(f"Local suspend P50:         {pct(all_susp, 0.50):.3f}s")
EOF
```

### 8.2 Confirm zero leaked sandboxes in PostgreSQL

After all 16 shards finish, verify that zero actors and zero worker assignments remain:

```bash
kubectl -n ate-system exec postgres-0 -c postgres -- \
  psql -U postgres -d atepg -tAc \
  "SELECT 'actors='||(SELECT count(*) FROM substrate.actors)||' assigns='||(SELECT count(*) FROM substrate.worker_assignments);"
```

Expected output:

```text
actors=0 assigns=0
```

---

## Troubleshooting

| Symptom | Likely cause | Fix |
| :--- | :--- | :--- |
| Cold starts are very slow or worker boot disks fill up | Riptide preview gate is off or disk layer caching is on | Confirm `atelet` has `--preview=ImageProviderPlugin`, `image-provider-riptide` is Ready on every worker node, and `ENABLE_GCFS_LAYER_CACHING=false` is set. |
| One or two `ate-api-server` pods run hot while others sit idle | `ate-env-api` kept old HTTP/2 connections open after `ate-api-server` was resized | Run `kubectl -n ate-env rollout restart deploy/ate-env-api` after `ate-api-server` finishes rolling out. |
| `CreateContainerConfigError` on loader pods (`secret ... not found`) | `AUTH_TOKEN_SECRET` does not match the secret created by `ate-env manifest auth-secret` | Check `kubectl -n ate-env get secrets` (the default name is `ate-env-api-token`). |
| `tls: first record does not look like a TLS handshake` | `ate-env-api` was deployed with `--api-tls=off` while `run-in-cluster.sh` defaults to `API_TLS=podcert` | Either keep the default `--api-tls=podcert` on `ate-env-api`, or export `API_TLS=off` when launching `run-in-cluster.sh`. |
| `FailedPrecondition` or `connection refused` on first guest command | `ate-env-api` SPIFFE ID is missing from `atenet-router` | Ensure `atenet-router` has `--ingress-allowed-spiffe-ids=spiffe://cluster.local/ns/ate-env/sa/ate-env-api`. |
| Loader pod OOMKills at `-width 66000` | Loader memory limit is too low for high-width shards | Keep `LOADER_MEM_REQUEST=6Gi` and `LOADER_MEM_LIMIT=16Gi` exported before launching `run-in-cluster.sh`. |
| `no worker has room for the actor` during Step 1 | `-park-each` was omitted, so `swebench-loader` tried to keep all ~2.19M sandboxes awake simultaneously | Always pass `-park-each` alongside `-mode steps -park suspend-async` so each sandbox frees its worker slot as soon as its turn finishes. |
| Sustained 5-minute throughput sits below 5,000/s or peak active stays below 1M with spare control-plane CPU | `-create-width` is too low, or `THINK` is too short for all 16 shards to reach full `-width` together | Keep `-create-width 250`, `-wake-width 150`, and `-set THINK=180s` (a shorter `THINK` caps peak active sandboxes at `create_rate × THINK`; a much longer `THINK` creates an idle gap between Wave 1 and Wave 2). |
