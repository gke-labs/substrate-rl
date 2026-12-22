---
docsite: false
---

# Acceptance criteria: NVIDIA GPUs for gVisor actors

Plan: [plan.md](plan.md).

Each criterion is checkable. "Probe" is the `gpu-snapshot-probe` image of the
agent-sandbox example
[gpu-l4-snapshot-sandbox](https://github.com/kubernetes-sigs/agent-sandbox/tree/main/examples/gpu-l4-snapshot-sandbox):
`GET /state` returns `boot_nonce`, `counter`, `checksum` and `gpu`;
`POST /bump` adds 1 to the counter and to each element of the GPU buffer.

`cuda-checkpoint` is out of scope (plan, 2026-12-11). The criteria that need
it are in [Future work](#future-work-cuda-state-in-snapshots). They keep their
IDs and do not count for a phase. IDs are not reused.

A criterion is met only with the evidence named in its row. A phase is done
when all of its rows are met.

## Phase 0: spike

Phase 0 was not run as a separate step. GPU-0.2 is met by the phase 1 cluster
runs. GPU-0.1 is met for `v8`: its bundle lists 580.178.04 (arm64 build), and
the 2026-12-14 run uses that driver on `v8`. `v7` has no command output. GPU-0.3 to GPU-0.5 are in
[Future work](#future-work-cuda-state-in-snapshots) and keep their IDs.

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-0.1 | The driver version of the node is in the output of `runsc nvproxy list-supported-drivers` for the pinned `runsc`. | Command output with the driver version and the `runsc` version |
| GPU-0.2 | The probe starts in a gVisor actor and `GET /state` reports the GPU name. | Probe output |

## Phase 1: passthrough

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-1.1 | With gate `ActorGPUs` off, a `gvisor` pool with `nvidia.com/gpu` has the worker and the pod spec of `dev` today: no `--nvproxy`, no devices in the OCI spec. | Unit test |
| GPU-1.2 | With the gate on, the OCI spec of an app container on a GPU pool has the NVIDIA device nodes with host major and minor numbers, the driver library mounts and the env. The `_sandbox` container (created with `-no-root-container`) has none. | Unit test on the generated spec |
| GPU-1.3 | `--nvproxy` is passed on sandbox create and on restore, and on no other command. | Unit test on the argument list |
| GPU-1.4 | A `microvm` pool that requests `nvidia.com/gpu` is rejected at admission. | Validation test |
| GPU-1.5 | The worker pod of a GPU pool is not privileged and has the same capability set as other gVisor workers. | Unit test on the pod spec |
| GPU-1.6 | Each host path that the CDI spec mounts is inside the allowed roots; a spec with a path outside them is rejected. | Existing `cdiinject` tests still pass, plus one test through the new caller |
| GPU-1.7 | The probe meets GPU-0.2 through the Substrate API, with no manual step. Met by the 2026-12-14 run (see the plan, Results so far); the 2026-12-11 run had manual steps. | Cluster run |
| GPU-1.8 | A GPU worker registers a capacity of one actor, and a second actor on it is refused. | Unit test, plus a cluster run |
| GPU-1.9 | The atelet DaemonSet tolerates the `nvidia.com/gpu` node taint. | Test on the manifest |
| GPU-1.10 | A GPU worker reports `nvidia_gpu_count`. A memory snapshot with that attribute does not match a worker with no GPU or with another count. A worker with no GPU support reports no new attribute. | Unit tests |

## Phase 2a: placement with a reserved selector label

No API change. The opt-in is the reserved key `rl.ate.dev/nvidia-gpu` in the
worker selector; see the plan.

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-2a.1 | A worker that reports `nvidia_gpu_count` larger than 0 is a candidate only for an actor whose template selector or actor selector requires the key `rl.ate.dev/nvidia-gpu`. This includes an actor whose selector matches other labels of the GPU pool, and an actor with no selector. | Scheduler test |
| GPU-2a.2 | An actor whose selector requires the key is never placed on a worker that does not carry the label, including when that worker has free CPU and memory. | Scheduler test |
| GPU-2a.3 | With no worker that carries the label, placement of an actor whose selector requires the key returns `ErrNoCapacity`, and the API returns `ResourceExhausted`. | Scheduler test |
| GPU-2a.4 | A GPU worker with no `rl.ate.dev/nvidia-gpu` label gets no actor. | Scheduler test |
| GPU-2a.5 | The rule holds in each place that checks a worker for an actor: the first placement, the check of the assigned worker on resume, and the admit step. | Scheduler test |
| GPU-2a.6 | A worker that reports no `nvidia_gpu_count`, or a count of 0, is placed as before. | Scheduler test |
| GPU-2a.7 | The guide states the label, the selector, and that the label goes only on GPU pools. | Diff |

## Phase 2: placement with a GPU count in the template

Deferred; see the plan. GPU-2.2, GPU-2.3 and GPU-2.5 are covered by
GPU-2a.1 to GPU-2a.3. GPU-2.4 is covered by GPU-1.8.

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-2.1 | A worker of a GPU pool reports its GPU count in its capacity. A worker of another pool reports none. | Unit test |
| GPU-2.2 | An actor that asks for a GPU is never placed on a worker with no GPU, including when that worker has free CPU and memory. | Scheduler test |
| GPU-2.3 | An actor that asks for no GPU is never placed on a GPU worker, including when its worker selector matches the labels of the GPU pool. | Scheduler test |
| GPU-2.4 | A GPU worker hosts at most one actor at a time. | Scheduler test |
| GPU-2.5 | With no GPU worker, placement of an actor that asks for a GPU returns `ErrNoCapacity`, and the API returns `ResourceExhausted`. | Scheduler test |
| GPU-2.6 | A GPU worker injects GPUs only into an actor that asks for them. | Unit test |
| GPU-2.7 | An actor whose GPU count is not equal to the count of a GPU worker is not placed on it. | Scheduler test |
| GPU-2.8 | With the gate off, a template with a GPU count is rejected. | Validation test |

## Phase 3: suspend and resume without `cuda-checkpoint`

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-3.9 | A GPU actor with `ROOTFS` fidelity suspends and resumes through the Substrate API. After the resume the probe reports the GPU, a new `boot_nonce` and `counter` 0, a bump works, and a file that the actor wrote before the suspend is present. Met by the 2026-12-14 run on L4: the CUDA step of the e2e suite shows the probe values, and the `env-rl` evaluation loops of the same run show the file. The e2e suite has no file check yet (follow-up). | Cluster run |
| GPU-3.10 | A second suspend and resume of the same actor gives the same result. | Cluster run |
| GPU-3.11 | Admission rejects a template that asks for a GPU and for memory fidelity, for suspends and for the golden snapshot. A GPU template with no `snapshotConfig` is rejected, because the default is `MEMORY`. A GPU template with `ROOTFS` or `VOLUMES` fidelity for its suspends, and the same for its golden snapshot or golden snapshots disabled, is accepted. | Validation test |
| GPU-3.12 | A golden snapshot of a GPU template at `ROOTFS` fidelity is created, and an actor from it starts with a working GPU. | Cluster run |
| GPU-3.13 | A suspend of an actor with no GPU has the same behavior as on `dev` today. | Unit test |

## Phase 4: restore compatibility

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-4.5 | A memory snapshot from a GPU worker does not restore on a worker with no GPU (`nvidia_gpu_count`, phase 1). With the gate on, a memory snapshot from a gVisor worker with no GPU does not restore on a GPU worker (`nvidia_gpu_count=0`). Two pools that share one SandboxConfig are in the test. | Test on the compatibility attributes |
| GPU-4.6 | A snapshot with `nvidia_gpu_count=0` cold-boots with its files on a worker that does not report the key. | Scheduler test |
| GPU-4.7 | With no GPU worker at all, a resume of a GPU actor returns `ErrNoCapacity`, and the API returns `ResourceExhausted`. The actor does not start on a worker with no GPU. | Scheduler test |

## Phase 5: verification

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-5.1 | The e2e suite `internal/e2e/suites/gpu` passes on a cluster with a GPU node, with `E2E_GPU_REQUIRED=true` and the CUDA step on. The CUDA step includes the `ROOTFS` suspend and resume of GPU-3.9, without its file check. Met by the 2026-12-14 run on L4. | One passing run |
| GPU-5.2 | Suspend time, resume time, and the time until the probe has its GPU buffer again, are recorded at `ROOTFS` fidelity for the default 256 MiB buffer. | Results file |

## Phase 6: documentation

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-6.1 | `docs/reference/sandbox-classes.md` has a device row. | Diff |
| GPU-6.2 | The guide states the supported GPU and driver matrix, the fidelity rule for GPU templates, and the limits (no CUDA state across a suspend, no MIG, no time-sharing). | Diff |
| GPU-6.3 | The threat model has an entry for the wider host surface that `ActorGPUs` adds (nvproxy passes ioctls to the host NVIDIA driver), with the invariants that limit it. | Diff |

## Future work: CUDA state in snapshots

Not in scope. These criteria need `cuda-checkpoint`. They are kept for a later
implementation; see the plan. The plan now prefers an image volume in the
ActorTemplate as the source of the tool, as upstream does. In the criteria
below, "asset" means the tool from either source.

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-0.3 | After three bumps, a manual `runsc checkpoint` with `--cuda-checkpoint-path` and a restore, `GET /state` returns the same `boot_nonce`, `counter` and `checksum`. | Probe output before and after |
| GPU-0.4 | A further bump after the restore returns `counter` plus 1. | Probe output |
| GPU-0.5 | Checkpoint time, restore time and image size are recorded. | A results file in this directory |
| GPU-3.1 | A memory checkpoint of a GPU actor passes `--cuda-checkpoint-path` with a path that exists in the container. The same bind exists before `runsc restore`. | Unit test on the argument list and the mounts of run and restore |
| GPU-3.2 | A memory suspend of an actor on a GPU worker with no `cuda-checkpoint` asset returns `FailedPrecondition` before the actor leaves `RUNNING`. | Control plane test, plus a cluster run |
| GPU-3.3 | A memory checkpoint of an actor with no GPU has the same argument list as on `dev` today. | Unit test |
| GPU-3.4 | Suspend and resume through the Substrate API keeps `boot_nonce`, `counter` and `checksum` of the probe. | Cluster run |
| GPU-3.5 | A second suspend and resume of the same actor keeps them again. | Cluster run |
| GPU-3.6 | A GPU checkpoint on arm64 is refused with an error. | Unit test |
| GPU-3.7 | The guide states the memory rule for GPU actors with the measured peak from GPU-0.5: the actor limit, the worker pod limit, and requests equal to limits. Admission rejects a GPU template whose memory request is not equal to its limit. | Documentation and a validation test |
| GPU-3.8 | The guide states that a CUDA checkpoint needs a glibc image, and that the `cuda-checkpoint` asset must be in a `gs://` or `s3://` location. | Diff |
| GPU-4.1 | A GPU worker reports `nvidia_gpu_model`, `nvidia_gpu_count` and `nvidia_driver_version` in its compatibility attributes. | Unit test |
| GPU-4.2 | A memory snapshot of a GPU actor records those attributes. | Unit test |
| GPU-4.3 | A resume is placed only on a worker where the three attributes are equal. | Scheduler test |
| GPU-4.4 | With no worker where the GPU model and driver attributes are equal, and another GPU worker that is eligible, the actor cold-boots at a lower fidelity on that worker. | Scheduler test |
