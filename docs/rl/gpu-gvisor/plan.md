---
docsite: false
---

# Plan: NVIDIA GPUs for gVisor actors

Status: proposal. Nothing in this document is implemented on `main`.

Acceptance criteria: [acceptance-criteria.md](acceptance-criteria.md).

## Goal

An actor in the `gvisor` sandbox class can use an NVIDIA GPU, and can suspend
and resume with its CUDA state intact. The reference for the user-visible
behaviour is the agent-sandbox example
[gpu-l4-snapshot-sandbox](https://github.com/kubernetes-sigs/agent-sandbox/tree/main/examples/gpu-l4-snapshot-sandbox):
a process keeps a buffer and a counter in GPU memory, is snapshotted, and
after resume reports the same values.

## Non-goals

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
| open | [#752](https://github.com/agent-substrate/substrate/issues/752): select devices per container; discussion favours a model based on Dynamic Resource Allocation (DRA) | Design only |
| open | [#779](https://github.com/agent-substrate/substrate/issues/779): snapshot and restore for GPU actors | Tested by hand, not implemented |
| closed | [#1366](https://github.com/agent-substrate/substrate/pull/1366): gate actor placement on worker device capacity | Closed without merge |

What remains on `main`:

- `internal/cdi/cdi.go`: reads a CDI spec.
- `cmd/ateworker-gvisor/internal/cdiinject/`: merges CDI devices, mounts, env
  and allowlisted `createContainer` hooks into an OCI bundle. Only tests call
  it.
- A WorkerPool can carry `nvidia.com/gpu` in `template.resources`. It is
  copied to the worker pod as an ordinary extended resource and nothing else
  reads it.

What does not exist on `main`:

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
  supports (`runsc nvproxy list-supported-drivers`). An unlisted version fails
  at sandbox start. The table follows the drivers that GKE ships.
- `--nvproxy` must be set when the sandbox is created. In Substrate the sandbox
  is created with a `pause` container that holds no device, so automatic
  detection does not apply.
- Default driver capabilities are `utility,compute`.
- `runsc checkpoint --cuda-checkpoint-path=<path in the container>` runs
  NVIDIA's [`cuda-checkpoint`](https://github.com/NVIDIA/cuda-checkpoint) for
  each CUDA process before the save. The tool copies GPU memory into process
  memory. `runsc restore` needs no flag: the setting is in the image and the
  sentry runs the tool again after restore.
- Without that flag, a checkpoint of a process with a live CUDA context fails
  and the sandbox exits. In Substrate the actor then stays in suspending
  (upstream #779).
- Not supported: MIG, GPU checkpoints on arm64, `cuda-checkpoint` with UVM
  memory or CUDA IPC memory.

Reports in upstream #779, with the `runsc` releases that Substrate pinned at
the time:

| GPU | Driver | Result |
| :--- | :--- | :--- |
| T4 | not stated | Checkpoint with the flag succeeds, 301 MB image, workload keeps running |
| RTX 3090 | 580.178.04 | Checkpoint 2.7 s (1.8 s in `cuda-checkpoint`), about 2 GB image for 2 GB of GPU memory, restore without a flag, two restores from one image |

These are reports from other people. Nothing in this plan has been run by the
authors of this document yet; phase 0 does that.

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
  type and one GPU count per worker.
- **The pool references its own SandboxConfig.** `spec.sandboxClasses[].configRef`
  already exists. A `gvisor-gpu` SandboxConfig has `sandboxClass: gvisor` and
  one more asset, `cuda-checkpoint`. The asset set is part of
  `sandbox_bundle_hash`, so memory snapshots do not cross between GPU pools and
  other pools.
- **An ActorTemplate asks for a GPU explicitly** (see [API shape](#api-shape)),
  and placement puts it only on a worker that has one.
- **Machine and GPU type are compatibility attributes, not types.** The worker
  reports GPU model, GPU count and driver version. A memory snapshot records
  them, and a resume needs a worker where they are equal.

### API shape

Interim, behind a preview gate `ActorGPU` (off by default):

- WorkerPool: `template.resources.limits["nvidia.com/gpu"]: N` on a `gvisor`
  pool turns on GPU support for that pool. The same request on a `microvm` pool
  is rejected at admission.
- ActorTemplate: a GPU count in the resource limits of the template. Phase 1
  gives a GPU actor all GPUs of its worker, so the count must equal the count
  of the pool.
- A GPU pool hosts one actor per worker at a time.

This is the model that upstream removed. It is used here because the code
exists and because it gives a working system to measure. When upstream settles
#752, the fork moves to that API; the gate keeps the interim fields out of
default use.

### Phases

Each phase is one or more PRs. Phases 1 to 4 are `upstream-candidate` and
follow section 3.2 of the [fork policy](../../fork-policy.md).

**Phase 0: spike, no merge.**
Restore the removed code on a branch. Run it on one L4 node pool. Confirm the
driver version against the pinned `runsc`. Run the probe, take a checkpoint by
hand with `--cuda-checkpoint-path`, restore, compare. Record times and sizes in
this directory.

**Phase 1: passthrough.**

- `internal/preview`: gate `ActorGPU`.
- `cmd/atecontroller`: for a gated `gvisor` pool that requests
  `nvidia.com/gpu`, mount the host NVIDIA toolkit read-only into the worker.
  The worker stays unprivileged.
- `cmd/ateworker-gvisor`: generate the CDI spec, call `cdiinject.IntoBundle`
  for app containers, pass `--nvproxy` on sandbox create and on restore.
- Admission: reject GPU on `microvm` pools; limit GPU pools to one actor per
  worker.

**Phase 2: placement.**

- Worker capacity reports devices. The scheduler places an actor that asks for
  a GPU only on a worker that has one. An absent device is "none", not
  "unknown". This is the content of upstream #1366.
- Until this lands, a pool label and `worker_selector` do the same by
  convention.

**Phase 3: snapshot and restore.**

- `cuda-checkpoint` is an asset of the `gvisor-gpu` SandboxConfig. atelet
  already stages named assets.
- The worker binds the tool read-only into each GPU container and passes
  `--cuda-checkpoint-path` on memory checkpoints.
- A memory checkpoint of a GPU actor is refused with an error when the tool is
  absent. The sandbox must not exit.
- GPU memory is copied into process memory during the checkpoint. The memory
  limit of the actor must cover it; admission or documentation states the rule.
- GPU checkpoints on arm64 are refused.

**Phase 4: restore compatibility.**

- gVisor compatibility attributes gain `gpu_model`, `gpu_count` and
  `nvidia_driver_version`.
- A resume with no matching worker falls back to a cold boot at a lower
  fidelity, as for a CPU mismatch.

**Phase 5: verification.**

- A script runs the probe flow on a cluster: start, bump, suspend, resume,
  compare nonce, counter and checksum. CI runners have no GPU, so this is a
  manual or scheduled run.
- A benchmark records snapshot time, resume time and image size.

**Phase 6: documentation.**

- A device row in `docs/reference/sandbox-classes.md`, a guide, and an entry in
  the threat model.

## Risks

- **Isolation.** nvproxy exposes the host driver to the sandbox. The gVisor
  guide says that gVisor "is much less effective at mitigating vulnerabilities
  within the NVIDIA GPU drivers themselves". Mitigations: `utility,compute`
  only, one actor per GPU, current drivers, and the preview gate. Whether this
  is acceptable for untrusted RL code is a decision, not a fact.
- **Driver window.** A node upgrade can install a driver that the pinned
  `runsc` does not list. GPU actors then fail to start until `runsc` is
  updated. The agent-sandbox example reports this for driver 580.173.02.
- **Memory.** A checkpoint needs host memory for the GPU memory in use. A
  template with a small limit fails at suspend, not at start.
- **Workloads that cannot checkpoint.** Processes that share CUDA memory
  through IPC, and some multi-GPU setups, fail in `cuda-checkpoint`.
- **Golden snapshots.** A golden snapshot is always a memory snapshot. A
  template that holds a CUDA context at that moment needs phase 3.
- **Upstream direction.** The final API will differ from the interim one.

## Open decisions

1. Interim API as described, or wait for upstream #752.
2. Driver libraries through `nvidia-ctk cdi generate` in the worker (as in
   #502), or a fixed device and library list for GKE nodes.
3. First target GPU. This plan assumes L4 on G2, as in the example.
4. Golden snapshots with a live CUDA context: allow after phase 3, or forbid.
5. Whether GPU actors run code that the operator does not trust.
