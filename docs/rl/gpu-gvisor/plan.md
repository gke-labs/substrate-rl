---
docsite: false
---

# Plan: NVIDIA GPUs for gVisor actors

Status: proposal. Nothing in this document is implemented on `dev`. Phase 1
is in review in [#33](https://github.com/gke-labs/substrate-rl/pull/33); see
[Results so far](#results-so-far).

Acceptance criteria: [acceptance-criteria.md](acceptance-criteria.md).

## Goal

An actor in the `gvisor` sandbox class can use an NVIDIA GPU. It can suspend
and resume: its files survive, its process starts again, and the workload
loads its GPU state again.

The agent-sandbox example
[gpu-l4-snapshot-sandbox](https://github.com/kubernetes-sigs/agent-sandbox/tree/main/examples/gpu-l4-snapshot-sandbox)
goes further: a process keeps a buffer and a counter in GPU memory, is
snapshotted, and after resume reports the same values. That needs
`cuda-checkpoint` and is [future work](#future-work-cuda-state-in-snapshots).
The probe image of the example is still the test workload of this plan.

## Non-goals

- CUDA state across a suspend (`cuda-checkpoint`). Decided on 2026-12-11:
  left for the future. The analysis is kept in
  [Future work](#future-work-cuda-state-in-snapshots).
- GPUs for `microvm` actors (upstream
  [#762](https://github.com/agent-substrate/substrate/issues/762)).
- Multi-Instance GPU (MIG), GPU time-sharing, non-NVIDIA accelerators.
- A final device API. The API in this plan is an interim one; see
  [API shape](#api-shape).
- Releasing the GPU to the cluster while an actor is suspended. The worker pod
  holds the GPU; a suspended actor frees it for another actor on that worker.

## Background

### What upstream did

| Date | Change | State today |
| :--- | :--- | :--- |
| 2026-08 | [#502](https://github.com/agent-substrate/substrate/pull/502): CDI-based NVIDIA passthrough into gVisor actors, `runsc --nvproxy` | Removed |
| 2026-09 | [#1389](https://github.com/agent-substrate/substrate/pull/1389): "temporarily drop device support" | Merged; maintainers want a different device API |
| 2026-10 | [#2315](https://github.com/agent-substrate/substrate/pull/2315): confine CDI device paths and host mounts | Merged; the code has no caller |
| open | [#752](https://github.com/agent-substrate/substrate/issues/752): select devices per container; discussion favors a model based on Dynamic Resource Allocation (DRA) | Design only |
| open | [#779](https://github.com/agent-substrate/substrate/issues/779): snapshot and restore for GPU actors | Tested by hand, not implemented |
| closed | [#1366](https://github.com/agent-substrate/substrate/pull/1366): gate actor placement on worker device capacity | Closed without merge |

What remains on upstream `main` and on `dev`:

- `internal/cdi/cdi.go`: reads a CDI spec.
- `cmd/ateworker-gvisor/internal/cdiinject/`: merges CDI devices, mounts, env
  and allowlisted `createContainer` hooks into an OCI bundle. Only tests call
  it.
- A WorkerPool can carry `nvidia.com/gpu` in `template.resources`. It is
  copied to the worker pod as an ordinary extended resource and nothing else
  reads it.

What does not exist there:

- `runsc` runs without `--nvproxy`.
- The OCI spec has no devices and no hooks.
- Resources are CPU and memory only, in the API, the scheduler and the worker
  capacity report.
- Snapshot compatibility (`VersionedSandboxCompat`) has `architecture`,
  `sandbox_bundle_hash` and `cpu_features` for gVisor. It has no GPU or driver
  key.
- No hook runs before a checkpoint or after a restore.

### What gVisor provides

From the gVisor source and user guide:

- nvproxy forwards an allowlisted set of ioctls from the sandbox to the host
  NVIDIA driver through `/dev/nvidiactl`, `/dev/nvidia-uvm` and `/dev/nvidiaN`.
  It does not emulate the driver.
- The host driver version must be in the table that the pinned `runsc`
  supports (`runsc nvproxy list-supported-drivers`). A version that is not in
  the list fails at sandbox start by default. The table follows the drivers
  that GKE ships.
- `--nvproxy` must be set when the sandbox is created. In Substrate the sandbox
  is created as `_sandbox` with `runsc create -no-root-container`, which holds
  no device, so automatic
  detection does not apply.
- Default driver capabilities are `utility,compute`.
- `runsc checkpoint --cuda-checkpoint-path=<path in the container>` runs
  NVIDIA's [`cuda-checkpoint`](https://github.com/NVIDIA/cuda-checkpoint) for
  each CUDA process before the save. The tool copies GPU memory into process
  memory. `runsc restore` needs no flag: the setting is in the image and the
  sentry runs the tool again after restore.
- Without that flag, a checkpoint of a process with a live CUDA context
  fails and the sandbox exits (reported in upstream #779). The 2026-12-14 L4
  run shows the same in Substrate: the actor goes to `CRASHED` and the worker
  pod stays up.
- Not supported by gVisor: MIG, GPU checkpoints on arm64. Not supported by
  `cuda-checkpoint` (its README): UVM memory and CUDA IPC memory.

Reports in upstream #779, with the `runsc` releases that Substrate pinned at
the time:

| GPU | Driver | Result |
| :--- | :--- | :--- |
| T4 | not stated | Checkpoint with the flag succeeds, 301 MB image, workload keeps running |
| RTX 3090 | 580.178.04 | Checkpoint 2.7 s (1.8 s in `cuda-checkpoint`), about 2 GB image for 2 GB of GPU memory, restore without a flag, two restores from one image |

These are reports from other people. Our own runs are in
[Results so far](#results-so-far).

### Difference from the agent-sandbox example

| | agent-sandbox example | Substrate |
| :--- | :--- | :--- |
| Snapshot | GKE Pod Snapshots | The worker runs `runsc checkpoint` |
| GPU injection | GKE Sandbox node pool | Substrate builds the OCI spec |
| Node pool | `--sandbox=type=gvisor` | Ordinary GPU node pool; the worker pod runs `runsc` |
| Restore match | Hash of the pod spec; a mismatch is a silent cold start | Explicit compatibility keys; a mismatch is a cold boot at a lower fidelity |

The probe image of the example is the test workload for this plan.

## Design

### Separation: same sandbox class, dedicated pools

A GPU actor is not a new sandbox class and not a new actor type.

- **Sandbox class stays `gvisor`.** The class decides the worker binary and the
  runtime. Both are the same with and without a GPU. A new class would
  duplicate the gVisor configuration and the class enum, and an actor is pinned
  to its class by its first snapshot.
- **GPU workers are a separate WorkerPool on a GPU node pool.** The pool
  requests `nvidia.com/gpu` and selects the node pool with `nodeSelector` (for
  example `cloud.google.com/gke-accelerator: nvidia-l4`). One pool has one GPU
  type and one GPU count per worker. This is a convention: nothing checks it.
- **A GPU pool can use the default SandboxConfig.**
  `spec.sandboxClasses[].configRef` already exists. A dedicated `gvisor-gpu`
  SandboxConfig is necessary only for the `cuda-checkpoint` asset, if that
  work is done later. A SandboxConfig is not what keeps snapshots apart: `configRef` is optional, and
  `sandbox_bundle_hash` covers asset digests only, so a GPU pool that shares a
  SandboxConfig with another pool has the same hash.
- **Snapshots are kept apart by explicit compatibility attributes**, stamped by
  the worker, as `actor_ip_families` is for `ActorIPv6`. See
  [Snapshot separation](#snapshot-separation).
- **An ActorTemplate asks for a GPU explicitly** from phase 2a (see
  [API shape](#api-shape)), and placement puts it only on a worker that has
  one.
- **GPU count is a compatibility attribute, not a type.** The worker
  reports its GPU count (phase 1). A memory snapshot records it, and a resume
  needs a worker where it is equal. GPU model and driver version are future
  work.

### Snapshot separation

The compatibility check (`matchesCompat`) needs each attribute of the snapshot
on the worker with an equal value, and ignores attributes that only the worker
has. Two directions follow:

| Snapshot from | Restore on | Kept apart by |
| :--- | :--- | :--- |
| GPU worker | Worker with no GPU, or another GPU count | `nvidia_gpu_count`, stamped by GPU workers. Phase 1. |
| GPU worker | GPU worker with another model or driver | Not kept apart. `nvidia_gpu_model` and `nvidia_driver_version` are future work; a GPU template uses `ROOTFS` fidelity (phase 3). |
| Worker with no GPU | GPU worker | Phase 4: with the gate on, a gVisor worker with no GPU stamps `nvidia_gpu_count=0`. Until then, the worker selector only. |

Limits of this design, stated plainly:

- A snapshot taken before a worker stamped the attribute has no such key, and
  still matches a GPU worker. Only the worker selector keeps it away.
- Stamping `nvidia_gpu_count=0` on workers with no GPU is behind the gate
  because it follows the rule for non-API snapshot changes in the
  [version skew policy](../../reference/version-skew-policy.md): a snapshot
  with the key does not restore memory on a worker that does not report it,
  for example after the gate is turned off. The actor then cold boots with its
  files.
- We do not make a dedicated SandboxConfig mandatory at admission. The
  attribute gives the same separation with no new admission rule, and it also
  covers pools that share a SandboxConfig.

### API shape

Interim, behind a preview gate `ActorGPUs` (off by default):

- WorkerPool: `template.resources.limits["nvidia.com/gpu"]: N` on a `gvisor`
  pool turns on GPU support for that pool. The same request on a `microvm` pool
  is rejected at admission. That rule and the atelet toleration of phase 1 are
  not behind the gate.
- A GPU worker hosts one actor at a time, and that actor gets all GPUs of the
  worker.
- Phase 1 has no ActorTemplate field. Each actor that lands on a GPU worker
  gets its GPUs. The template reaches the pool through `workerSelector`.
- Phase 2a adds no field. A GPU template names the reserved label key
  `rl.ate.dev/nvidia-gpu` in its `workerSelector`, and only such a template
  reaches a GPU worker.
- Phase 2 (deferred) adds a GPU count to the resource limits of the
  ActorTemplate. The count must equal the count of the pool, because an actor
  gets all GPUs of its worker.

This is the model that upstream removed. It is used here because the code
exists and because it gives a working system to measure. When upstream settles
#752, the fork moves to that API; the gate keeps the interim fields out of
default use.

### Phases

Each phase is one or more PRs. Phases 1 to 4 are `upstream-candidate` and
follow
[Changes inside upstream's code](../../../_fork/policy.md#changes-inside-upstreams-code)
in the fork policy.

**Phase 0: spike.** Not run as a separate step. The passthrough part is
covered by the phase 1 run in [Results so far](#results-so-far). The manual
checkpoint with `--cuda-checkpoint-path` is future work.

**Phase 1: passthrough.**

- `internal/preview`: gate `ActorGPUs`.
- `cmd/ateworker-gvisor`: build the device and mount list, call
  `cdiinject.IntoBundle` for app containers, pass `--nvproxy` on sandbox create
  and on restore. The GKE device plugin puts the device nodes in the worker
  pod and mounts the driver at the driver root, `/usr/local/nvidia`. The
  worker passes on `/dev/nvidiactl`, `/dev/nvidia-uvm`, each `/dev/nvidiaN`
  and that directory. It runs no other program, so the distroless worker image
  works and the node needs no NVIDIA container toolkit.
- No toolkit mode. A mode that runs `nvidia-ctk cdi generate` was in an early
  revision of #33 and was removed: `runsc` does not run the `createContainer`
  hooks of the CDI spec, the mode still needed the driver root, and it never
  ran on a cluster. A cluster whose device plugin mounts no driver into the
  pod (gpu-operator) is not supported; that is future work.
- The worker stays unprivileged.
- Admission: reject GPU on `microvm` pools.
- A GPU worker registers and enforces a capacity of one actor.
- A GPU worker reports `nvidia_gpu_count` as a runtime compatibility
  attribute (see [Snapshot separation](#snapshot-separation)).
- The atelet DaemonSet tolerates the `nvidia.com/gpu` node taint.

**Phase 2a: placement with a reserved selector label.**

Phase 2a gives the placement rules of phase 2 with no API change. It comes
first, because the template field of phase 2 is not the shape that upstream
takes (see [NVIDIA design flags](#nvidia-design-flags)): upstream names device
requests in the template. A field of our own is a second API divergence that
goes away when the upstream design lands. An ActorTemplate has no annotations
or labels, thus the opt-in uses the one field that exists: the worker
selector.

- The label key `rl.ate.dev/nvidia-gpu` is reserved. The operator sets
  `rl.ate.dev/nvidia-gpu: "true"` on the labels of a GPU WorkerPool. A GPU
  template names the key in its worker selector. That is the opt-in.
- A GPU worker is a worker that reports `nvidia_gpu_count` larger than 0 (see
  [Snapshot separation](#snapshot-separation)). The scheduler reads the
  attribute from the worker record. The static filter of the scheduler gets
  one rule: a GPU worker is a candidate only for an actor whose template
  selector or actor selector requires the reserved key. A broad selector (a
  region or an environment label) thus no longer matches a GPU worker.
- The other direction needs no new code. A selector with the reserved key
  matches only a pool that carries the label. With no such worker, placement
  returns `ErrNoCapacity` and the API returns `ResourceExhausted`.
- The rule fails closed. A GPU pool with no label gets no actors. A pool with
  the label and no GPU gets GPU actors that find no device; the guide tells
  the operator to set the label only on GPU pools.
- The worker does not change. It injects the GPUs into each actor that it
  hosts, and the placement rule decides which actors those are. A check in
  the worker for each actor needs a field in the run request, which is
  phase 2.
- The rule is in a fork-only file of the scheduling package. It needs no
  gate of its own: only a worker with the `ActorGPUs` gate on reports the
  attribute.
- The admission rule of phase 3 uses the same opt-in: a template whose worker
  selector requires the reserved key is a GPU template.
- Not covered: a GPU count for each actor (a GPU worker gives all its GPUs to
  its one actor), and an actor that selects a GPU pool through its actor
  selector only (admission sees the template, not the actor).

**Phase 2: placement with a GPU count in the template.** Deferred. Phase 2a
gives the placement rules. This phase is kept for the case that the upstream
device API does not land; when it lands, the fork moves to it instead.

- The ActorTemplate gets a GPU count in its resource limits.
- Worker capacity reports devices. The scheduler places an actor that asks for
  a GPU only on a worker that has one. An absent device is "none", not
  "unknown". This is the content of upstream #1366. A worker with no GPU is
  not eligible for a GPU actor (a static filter, not a capacity dimension).
  With no GPU worker at all, placement returns `ErrNoCapacity` and the API
  returns `ResourceExhausted`; a GPU actor never starts on a worker with no
  GPU.
- A worker selector is a label selector: it matches each pool that carries its
  labels, so a broad selector (a region or an environment label) also matches
  a GPU pool. A selector thus cannot be the opt-in. From this phase the opt-in
  is the GPU count of the template: a GPU worker is not a candidate for an
  actor that asks for no GPU, whatever its selector matches, and the worker
  injects GPUs only into an actor that asks for them.
- Until phase 2a lands, the opt-in is a convention: a GPU pool carries a
  label that no other pool has, GPU templates select it, and the pool carries
  no label that other templates select. An actor that lands on a GPU worker
  anyway gets the GPUs.

**Phase 3: suspend and resume without `cuda-checkpoint`.**

`cuda-checkpoint` is out of scope for now (see
[Future work](#future-work-cuda-state-in-snapshots)). A GPU actor thus keeps
its files across a suspend, not its CUDA state.

- A GPU actor suspends at `ROOTFS` (or `VOLUMES`) fidelity. On resume the
  process starts again and the workload loads its GPU state again. Phase 1
  needs no more code for this. The 2026-12-14 run on L4 proves it with a live
  CUDA context (GPU-3.9).
- A memory suspend of a process with a live CUDA context fails and the actor
  crashes. The 2026-12-14 run shows this: the actor is `CRASHED`, the worker
  pod stays up, and the next actor gets a clean GPU. The control plane cannot see if a context is open. Phase 2a
  makes a GPU template visible (its worker selector requires the reserved
  key). Phase 3 adds the admission rule: a GPU template
  that asks for memory fidelity is rejected, for its suspends and for its
  golden snapshot. A GPU template sets `preferredFidelity: ROOTFS` or
  `VOLUMES`, and a golden snapshot at that fidelity or
  `goldenSnapshotConfig.mode: DISABLED`.
- The default of `preferredFidelity` is `MEMORY` and golden snapshots are on
  by default. A GPU template with no `snapshotConfig` is thus rejected.
- A template that exists before phase 3 is not checked again. The guide tells
  the operator to make such templates again.
- Until phase 3 this is a rule in the guide, not a check.
- A memory snapshot of a GPU actor in which no process holds an NVIDIA device
  open works today (T4 run with `nvidia-smi` only). Not tested: a process that
  opened a CUDA context and released it. The rule above gives both up for
  safety. An opt-in for such templates is an open decision.

**Phase 4: restore compatibility.**

- `nvidia_gpu_count` (phase 1) keeps a memory snapshot of a GPU worker off
  other workers. It stays, because phase 1 permits such snapshots and old ones
  exist.
- With the gate on, a gVisor worker with no GPU stamps `nvidia_gpu_count=0`
  (see [Snapshot separation](#snapshot-separation)).
- A resume with no GPU worker at all returns `ResourceExhausted` (phase 2a); it
  does not cold-boot on a worker with no GPU.
- GPU model and driver version attributes are future work: they matter only
  for memory snapshots with CUDA state.

**Phase 5: verification.**

- The e2e suite `internal/e2e/suites/gpu` (PR #33) runs on a cluster with a
  GPU node: start, GPU check, one actor per worker, suspend, resume, GPU check
  again. Its CUDA step suspends a process with a live CUDA context at `ROOTFS`
  fidelity, resumes it and checks GPU-3.9. CI runners have no GPU, so this is
  a manual or scheduled run.
- A run records suspend time and resume time at `ROOTFS` fidelity for the
  probe, including the time until the workload has its GPU state again.

**Phase 6: documentation.**

- A device row in `docs/reference/sandbox-classes.md`, a guide, and an entry in
  the threat model for the wider host surface that `ActorGPUs` adds (nvproxy
  passes ioctls to the host NVIDIA driver). A change to `docs/security/threat-model.md` needs
  `docs/threats.json` regenerated (`hack/verify/threats.sh` checks it).

## Results so far

Phase 1, 2026-12-11, PR [#33](https://github.com/gke-labs/substrate-rl/pull/33):

| Item | Value |
| :--- | :--- |
| Node | GKE, n1-standard-4, 1x Tesla T4 |
| NVIDIA driver | 580.178.04 |
| `runsc` | release-20261102.0, which is `v7` of `gvisor-default` and the default of the upstream control plane on the test cluster |
| Worker | Driver root, distroless worker image |

- The probe starts in a gVisor actor through the Substrate API. `/state`
  reports `Tesla T4`, and three bumps move the counter from 0 to 3 and the
  checksum by 2^26 each.
- `nvidia-smi` runs by name in the actor.
- A second actor on the same GPU worker is refused.
- An actor with no open CUDA context (it runs `nvidia-smi` only) suspends with
  a memory snapshot and resumes: the process survives and `nvidia-smi` works
  after the restore.
- The default of this repository is `v8` (nightly 2026-12-02), not `v7`. No
  actor ran on `v8`. `runsc nvproxy list-supported-drivers` of the `v8` bundle
  lists 580.178.04 (run on the arm64 build of the bundle; `v7` is covered by
  the run itself; there is no command output for `v7`).
- The run had manual steps: the gate was forced on in the worker image (the
  test cluster runs an upstream control plane), the `nvidia.com/gpu` taint was
  removed from the node by hand, and `/state` was called from inside the
  actor.
- Not run on that day: the gate plumbing from the controller, suspend and
  resume of a live CUDA context, and L4 (out of stock in us-central1). The
  second run below covers them.

Phase 1, 2026-12-14, head `005e14589` of #33, run by @sunnylovestiramisu
([report](https://github.com/gke-labs/substrate-rl/pull/33#issuecomment-7724786644)):

| Item | Value |
| :--- | :--- |
| Node | GKE, g2-standard-8, 1x NVIDIA L4, `nvidia.com/gpu` taint in place |
| NVIDIA driver | 580.178.04 |
| `runsc` | `v8` of `gvisor-default` (nightly 2026-12-02) |
| Control plane | This branch, unmodified. `atecontroller` runs with `--preview=ActorGPUs` |

- The e2e suite passes as Go tests through the router, with
  `E2E_GPU_REQUIRED=true` and the CUDA step: `TestWorkerPoolGPUAdmission` and
  `TestGPUActor`. The only manual step is an allow list entry on
  `atenet-router` for the test client.
- The controller passes the gate to the worker, and `atelet` runs on the
  tainted node.
- `ROOTFS` suspend and resume with a live CUDA context works: new
  `boot_nonce`, files intact, the GPU works after the resume.
- A memory suspend with a live CUDA context fails. The actor is `CRASHED` and
  the worker pod stays up.
- A container mount at the driver root fails the actor start.
- Two RL evaluation loops run through the `env-rl` Python SDK (RSI-bench and
  MLE-bench images) with PyTorch, TensorFlow, XGBoost and CuPy.
- Not run on a cluster: more than one GPU in a pod, a pool with more than one
  replica, a driver root other than the default, a restore on another worker,
  and a restore after the gate is turned off.

## Future work: CUDA state in snapshots

Not in the scope of this plan. Kept here so that the analysis is not lost.

### `cuda-checkpoint`: pros and cons

CUDA state in a snapshot depends on NVIDIA's
[`cuda-checkpoint`](https://github.com/NVIDIA/cuda-checkpoint). This section
records what the tool gives, what it costs, and the options that follow.

How it works: before the save, the tool moves each CUDA process to a
checkpointed state. The driver copies GPU memory into host memory of the
process and releases the GPU. `runsc checkpoint` then saves the process as
ordinary memory. After a restore the sentry runs the tool again, and the
driver copies the data back to the GPU.

#### Pros

- **The only path to a memory snapshot of a live CUDA context.** Without it,
  `runsc checkpoint` of such a process fails and the sandbox exits.
- **No change to the workload.** The process does not know about the
  checkpoint. Frameworks (CuPy, PyTorch) need no hook. This is the behavior of
  the agent-sandbox example.
- **gVisor has the integration.** `--cuda-checkpoint-path` on checkpoint, and
  no flag on restore. Substrate adds an asset, a bind mount and one flag. It
  adds no checkpoint logic.
- **The GPU is free while the actor is suspended.** GPU memory is in the
  snapshot, not on the device. The next actor on that worker gets the full
  GPU.
- **Small cost in time for small states.** Upstream #779 reports 2.7 s for a
  checkpoint with 2 GB of GPU memory, of which 1.8 s is the tool.
- **Restore from one image more than once.** Upstream #779 reports two
  restores from one image. This is what a golden snapshot needs.

#### Cons

- **Binary only, from NVIDIA.** We cannot fix or audit it. Its behavior
  follows the driver. A driver upgrade can change or break it, in addition to
  the nvproxy driver table.
- **Needs glibc and `libcuda.so.1` in the container.** The binary is
  dynamically linked (interpreter `/lib64/ld-linux-x86-64.so.2`, `libc.so.6`,
  `libcuda.so.1`), and gVisor runs it in the mount namespace of the container.
  An image on musl, distroless static or scratch cannot use it.
- **x86_64 only in gVisor.** GPU checkpoints on arm64 are not supported.
- **Workloads that it cannot checkpoint.** UVM memory, CUDA IPC memory, and
  some multi-GPU setups. The failure shows at suspend, not at start.
- **A failure is fatal for the actor today.** A failed checkpoint follows the
  crash path (see the design notes below). The plan refuses only the case that it can see
  before the suspend: the tool is absent.
- **Memory at suspend.** GPU memory in use becomes host memory during the
  checkpoint. The actor limit and the worker pod limit must both cover it, or
  the worker pod is OOM-killed with all its state. A T4 has 15 GB and an L4
  has 23 GB of GPU memory; a worker for a full GPU needs that much more RAM
  than the workload alone.
- **Snapshot size and time grow with GPU memory in use.** The image holds the
  GPU memory (about 2 GB of image for 2 GB of GPU memory in #779). Upload,
  download and restore times follow. We have no measurement on our hardware
  yet (GPU-0.5).
- **Restore needs an equal GPU and driver.** The saved state belongs to a GPU
  model and a driver version. It needs GPU model and driver attributes on the snapshot. A node
  pool upgrade that changes the driver turns each memory snapshot of that pool
  into a cold boot.
- **One more asset to distribute.** The binary must be mirrored to a `gs://`
  or `s3://` location, pinned by digest in a dedicated SandboxConfig, and
  updated together with the driver.
- **More code runs against the host driver.** The tool drives the driver
  through nvproxy at each suspend and resume. This adds to the exposure in
  [Risks](#risks).

#### Alternatives

| Option | What the actor keeps | Cost |
| :--- | :--- | :--- |
| A. `cuda-checkpoint` (future work) | Process memory and GPU memory | All cons above |
| B. `ROOTFS` fidelity for GPU actors | Files only; the process starts again and loads its GPU state again | No new dependency. Resume time is the cold start of the workload (model load). Needs no code beyond phase 1. The 2026-12-14 L4 run covers it (GPU-3.9). |
| C. The workload releases its CUDA context before suspend | Process memory; GPU state is rebuilt by the workload | Needs a suspend signal to the workload and code in the workload. Not tested: the T4 run covers a process that never opened a context. |

B and C need no work in Substrate beyond phase 1. A is the only option that
is transparent to the workload, and the only one that matches the
agent-sandbox example.

#### Decision

Option B is the scope of this plan (phase 3). Option C is not tested and is
not protected by a check. Option A is left for the future because of its cost:
a binary-only dependency tied to the driver, the glibc need, the memory at
suspend, and a failure mode that crashes the actor. Revisit when a user has a
workload where the rebuild of GPU state is too slow, and start with the
manual run of GPU-0.3 to GPU-0.5 to get numbers.

### Design notes for a later implementation

- First step: the manual run of GPU-0.3 to GPU-0.5 (checkpoint by hand with
  `--cuda-checkpoint-path`, restore, compare, record times and sizes).
- **Where the tool comes from.** Two options:
  - An image volume in the ActorTemplate that holds `cuda-checkpoint`. The
    upstream prototype does this (see
    [NVIDIA design flags](#nvidia-design-flags), answers of 2026-12-21). GPU
    nodes need no install, application images do not change, and a new tool
    version is a new template. This is the preferred option, because it is
    the upstream direction. Not checked on this fork: an image volume at the
    path that `runsc restore` needs.
  - An asset of the `gvisor-gpu` SandboxConfig, which was the first design of
    this plan. atelet already stages named assets. atelet fetches assets
    through the object-store plugin (`gs://`, `s3://`) or anonymous GCS only,
    not from an `https://` URL, so the binary must be mirrored to a bucket.
    The worker then binds the tool read-only into each GPU container.
- The tool is at a fixed container path, on run and on restore. `runsc
  restore` runs the tool again at the path that the image recorded, so the
  same mount must be there before `runsc restore`.
- The worker passes `--cuda-checkpoint-path` on memory checkpoints. Upstream
  puts this in `ateworker-gvisor` for each sandbox that holds an NVIDIA GPU,
  together with `--nvproxy` on create and restore.
- NVIDIA's `cuda-checkpoint` binary is dynamically linked: interpreter
  `/lib64/ld-linux-x86-64.so.2`, `libc.so.6`, `libcuda.so.1` (checked on the
  x86_64 binary of the NVIDIA repository). gVisor runs it in the mount
  namespace of the container. A GPU actor image thus needs glibc; an image
  based on musl, distroless static or scratch cannot checkpoint a CUDA
  context. The guide states this.
- **Refusal when the tool is absent.** Today a failed checkpoint cannot leave
  the actor running: `SuspendActor` marks the actor `SUSPENDING` before it
  calls atelet, a non-retriable error then marks it `CRASHED`, atelet wraps
  worker errors as crashes, and the worker deactivates the tunnel before it
  runs the checkpoint. The refusal thus happens in `ate-api-server`, before
  `MarkSuspending`:
  - With the asset option, the worker knows if the tool is staged, because
    the asset is in the sandbox asset directory of the actor next to `runsc`.
    No new field in `CheckpointWorkloadRequest` is necessary. With the image
    volume option, the template shows if the tool is there, thus the check
    reads the template.
  - A GPU worker with the tool reports a snapshot capability for it. A suspend
    at memory fidelity of an actor on a GPU worker with no such capability
    returns `FailedPrecondition`, and the actor stays `RUNNING`. A template
    can ask for `ROOTFS` fidelity instead.
  - A failure of the tool during a checkpoint (for example CUDA IPC memory)
    still follows the crash path of today. A rollback to `RUNNING` is not in
    this plan.
- **Memory.** During a checkpoint the tool copies GPU memory into process
  memory, and `runsc checkpoint` writes the pages through the host page cache
  in the checkpoint cgroup. Two limits apply:
  - `limits.memoryBytes` of the actor sizes the sentry. It must cover the
    process memory plus the GPU memory in use.
  - `template.resources.limits.memory` of the worker pod bounds the actor, the
    copy and the page cache. The checkpoint cgroup has only 16 MiB of headroom
    (`checkpointWriteHeadroom`) when bookings fill the pod, and a pod over its
    limit is OOM-killed as a whole.
  - Bookings use `requests.memoryBytes`. A GPU template sets requests equal to
    limits for memory, so the booking covers the peak.
  The guide states the rule with the measured peak from GPU-0.5; admission
  enforces what it can (requests equal to limits on a GPU template).
- GPU checkpoints on arm64 are refused.
- Compatibility attributes gain `nvidia_gpu_model` and
  `nvidia_driver_version`. A resume with no worker that matches them, but with
  another eligible GPU worker, falls back to a cold boot at a lower fidelity
  on that worker, as for a CPU mismatch. Upstream has the same rule: the
  `snapshotDeviceAttributes` of the `DeviceProfile` name the attributes (GPU
  model and driver version for NVIDIA on gVisor), and an actor with no
  matching worker cold starts from its files and volumes.

## Risks

- **Isolation.** nvproxy exposes the host driver to the sandbox. The gVisor
  guide says that gVisor "is much less effective at mitigating vulnerabilities
  within the NVIDIA GPU drivers themselves". Mitigations: `utility,compute`
  only, one actor per GPU, current drivers, and the preview gate. Whether this
  is acceptable for untrusted RL code is a decision, not a fact.
- **Driver window.** A node upgrade can install a driver that the pinned
  `runsc` does not list. GPU actors then fail to start until `runsc` is
  updated. The agent-sandbox example reports this for driver 580.173.02.
- **Resume cost.** With no CUDA state in the snapshot, each resume pays the
  cold start of the workload (for example a model load). For workloads where
  this is slow, suspend and resume loses most of its value.
- **Memory suspend with a live CUDA context.** It crashes the actor. Until
  phase 3 adds the admission check, only the guide prevents it.
- **Golden snapshots.** A golden snapshot uses `preferredFidelity` of the
  template. At memory fidelity, a template that holds a CUDA context at that
  moment crashes its golden actor. A GPU template uses `ROOTFS` or `VOLUMES`
  fidelity, or `goldenSnapshotConfig.mode: DISABLED` (phase 3).
- **Node pools with GPU sharing.** GKE time-sharing or MPS gives several pods
  one GPU. "One actor per GPU" then does not hold across workers. Do not use
  such node pools for GPU WorkerPools; nothing checks this.
- **GPU memory between actors.** Actors use a GPU one after the other. The
  plan relies on the driver to clear GPU memory between processes and adds no
  check of its own.
- **Gate turned off with suspended GPU actors.** Their memory snapshots have
  `nvidia_gpu_count` and no worker reports it, so they cold boot with their
  files on a worker with no GPU. Not run.
- **Gate turned on with old worker images.** `atecontroller` passes the gate
  to the workers of each pool. A worker image that does not know the gate
  stops at startup. The guide tells the operator to update each pool first.
- **Memory restore on another GPU worker.** The snapshot records the GPU
  count only, not the driver version, the GPU model or the device minor. A
  memory restore of an actor with no open CUDA context on another worker, or
  after a driver upgrade, is not run. Upstream plans to record the model and
  the driver version (#752 design). Until then, such a restore is not
  supported.
- **Idle GPU workers.** A GPU worker holds its GPU with no actor on it. The
  pool size is the cost; scale-down of a GPU pool is not in this plan.
- **Upstream direction.** The final API will differ from the interim one.

## NVIDIA design flags

Points that we flag on the upstream device design, "Substrate: Devices across
suspend and resume" (linked from upstream
[#752](https://github.com/agent-substrate/substrate/issues/752)). They come
from the runs in [Results so far](#results-so-far) and from the discussion in
upstream [#4594](https://github.com/agent-substrate/substrate/issues/4594).
They are input for a review of that design. Check each one against the
current text of the design first: its author changes it at this time.

What the upstream design does differently from this plan:

- Workers get devices through Kubernetes Dynamic Resource Allocation (DRA):
  `template.resourceClaims` on the WorkerPool. This plan uses the
  `nvidia.com/gpu` extended resource of the device plugin.
- A `DeviceProfile` resource carries the `runsc` flags and the attributes
  that a snapshot depends on. The ActorTemplate names device requests for
  each container.
- Its phase 1 has the same result as phase 1 here: a GPU actor on gVisor that
  keeps its files, not its memory, across a suspend.

Answers from the author of the design (2026-12-15, in #4594):

- No date. Phase 1 must be approved first.
- The GPU e2e suite and the probe fixture of #33 are welcome upstream now.
  The worker and `cdiinject` changes wait for `resourceClaims` and
  `DeviceProfile`.
- Upstream also uses no hooks on gVisor. It takes the mounts from the CDI
  spec that the DRA driver writes, not from the driver mount of the device
  plugin.
- In the upstream prototype, a memory suspend with a live CUDA context works
  when the worker passes `--cuda-checkpoint-path` to `runsc checkpoint` and
  keeps the GPU device nodes out of the `_sandbox` spec. This is input for
  [Future work](#future-work-cuda-state-in-snapshots).
- A gated path on the extended resource until phase 1 lands: withdrawn on
  2026-12-16. Upstream adds no API for one sandbox class only, thus the
  trigger on the pool stays on this fork.

Answers from the author of the design (2026-12-21, in #4594), on memory
suspend with a live CUDA context in the upstream prototype:

- **Source of `cuda-checkpoint`:** an image volume in the ActorTemplate. GPU
  nodes need no install and application images do not change. A new tool
  version is a new template. Tool versions in the `DeviceProfile` are future
  work upstream. The tool version can depend on the driver version.
- **Who passes the flags:** `ateworker-gvisor`. For a sandbox that holds an
  NVIDIA GPU it adds `--nvproxy` on create and restore, and
  `--cuda-checkpoint-path` on checkpoint. Flags in the SandboxConfig or in the
  `DeviceProfile` are alternatives in the design ("Device runtime flags").
- **What a resume needs:** the `snapshotDeviceAttributes` of the
  `DeviceProfile`, which the vendor selects. For NVIDIA on gVisor these are
  the GPU model and the driver version. With no matching worker, the actor
  cold starts from its files and volumes.
- **Memory and failure:** `cuda-checkpoint` copies the GPU memory of the
  actor into host memory before the snapshot. A suspend needs that much free
  host memory in addition to the memory of the actor. When the checkpoint
  stops the sandbox, the actor is `CRASHED` and the worker continues. This
  agrees with flag 4 below.
- **microVM:** the design supports VFIO passthrough for microVM. Mediated
  devices (vGPU) can come later as device classes. API remoting is out.

The design notes in
[Future work](#design-notes-for-a-later-implementation) use these answers.

Flags with a run behind them:

| # | Flag | Evidence |
| :--- | :--- | :--- |
| 1 | The node prerequisites fit the GPU Operator, not the default GKE install. The design needs the NVIDIA Container Toolkit and the NVIDIA DRA driver on the node. | The T4 and L4 runs use the default GKE install: device plugin, driver in `/usr/local/nvidia`, no toolkit. Not checked: the NVIDIA DRA driver on GKE GPU nodes. |
| 2 | The appendix says that `runsc` runs `nvidia-cdi-hook` from the node toolkit. The author now says that gVisor uses no hooks. The text is out of date. | Reply in #4594. |
| 3 | Phase 1 does not say what happens to a template with default settings. A device actor gets no memory layer, but the default is memory fidelity with golden snapshots on. | The `env-rl` templates of the L4 run needed `ROOTFS` fidelity and no golden snapshot, set by hand. |
| 4 | A failed GPU checkpoint is not a soft failure. The design says that a suspend "fails at checkpoint" when the tool is absent. The sandbox exits and the actor is `CRASHED`. The check must come before the suspend starts. | L4 run: `runsc checkpoint: exit status 128`, actor `CRASHED`. |
| 5 | No rollout rule for workers of different versions. A worker image that does not know a new gate or flag does not start. | L4 run, rollout note. `internal/preview` rejects an unknown gate name at startup. |
| 6 | Client behavior on a full pool. One device serves one actor, thus a full pool is a usual state. The design says that a second actor is refused, and nothing about how a caller waits. | L4 run: `ate-env-api` retried for 5 minutes (57 attempts). Follow-up: gke-labs/env-rl#217. |
| 7 | No test plan for GPUs. CI has no GPU runner. | The e2e suite of #33 skips in CI. It passes on a GPU cluster. |

Flags from a reading of the design, with no run:

- Security scope. The design covers the flag allow list only. It does not say
  if a GPU actor can run code that the operator does not trust, or what
  clears GPU memory between actors.
- Container environment. The design does not name the library path, `PATH`,
  or an image that has files at the driver mount path. The CDI spec of the
  DRA driver can cover this. #33 handles each of them in the worker.

What this means for this plan:

- #33 stays a `hard` divergence. Upstream does not take the worker code in
  the shape of #33.
- The probe fixture can go upstream alone. The e2e suite needs GPU
  passthrough, which upstream `main` does not have.
- When upstream phase 1 lands, this plan moves to the upstream API. The
  trigger on the pool (`nvidia.com/gpu`) and `nvidia_gpu_count` then go away.

## Open decisions

1. Interim API as described, or wait for upstream #752.
2. First target GPU. Decided by the runs: T4 (2026-12-11) and L4 on G2
   (2026-12-14) both work.
3. Whether a GPU template can opt in to memory fidelity when it holds no CUDA
   context at suspend (option C in
   [`cuda-checkpoint`: pros and cons](#cuda-checkpoint-pros-and-cons)), or
   memory fidelity stays rejected for all GPU templates. This needs a run
   first: a process that opened a CUDA context and released it is not tested.
4. Whether GPU actors run code that the operator does not trust.

## Decided

- Driver libraries (phase 1): a fixed device list and the driver root of the
  device plugin. No `nvidia-ctk` (2026-12-14).
- Snapshot separation: explicit compatibility attributes stamped by the
  worker, not a mandatory dedicated SandboxConfig.
- `cuda-checkpoint` (2026-12-11): left for the future. GPU actors suspend at
  `ROOTFS` or `VOLUMES` fidelity.
