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

A criterion is met only with the evidence named in its row. A phase is done
when all of its rows are met.

## Phase 0: spike

Phase 0 was not run as a separate step. GPU-0.1 and GPU-0.2 are met by the
phase 1 cluster run (GPU-1.7). GPU-0.3 to GPU-0.5 are the first step of
phase 3 and keep their IDs.

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-0.1 | The driver version of the node is in the output of `runsc nvproxy list-supported-drivers` for the pinned `runsc`. | Command output with the driver version and the `runsc` version |
| GPU-0.2 | The probe starts in a gVisor actor and `GET /state` reports the GPU name. | Probe output |
| GPU-0.3 | After three bumps, a manual `runsc checkpoint` with `--cuda-checkpoint-path` and a restore, `GET /state` returns the same `boot_nonce`, `counter` and `checksum`. | Probe output before and after |
| GPU-0.4 | A further bump after the restore returns `counter` plus 1. | Probe output |
| GPU-0.5 | Checkpoint time, restore time and image size are recorded. | A results file in this directory |

## Phase 1: passthrough

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-1.1 | With gate `ActorGPUs` off, a pool with `nvidia.com/gpu` behaves as on `main` today: no `--nvproxy`, no devices in the OCI spec. | Unit test |
| GPU-1.2 | With the gate on, the OCI spec of an app container on a GPU pool has the NVIDIA device nodes with host major and minor numbers, the driver library mounts and the env. The `_sandbox` container (created with `-no-root-container`) has none. | Unit test on the generated spec |
| GPU-1.3 | `--nvproxy` is passed on sandbox create and on restore, and on no other command. | Unit test on the argument list |
| GPU-1.4 | A `microvm` pool that requests `nvidia.com/gpu` is rejected at admission. | Validation test |
| GPU-1.5 | The worker pod of a GPU pool is not privileged and has the same capability set as other gVisor workers. | Unit test on the pod spec |
| GPU-1.6 | Each host path that the CDI spec mounts is inside the allowed roots; a spec with a path outside them is rejected. | Existing `cdiinject` tests still pass, plus one test through the new caller |
| GPU-1.7 | The probe meets GPU-0.2 through the Substrate API, with no manual step. | Cluster run |
| GPU-1.8 | A GPU worker registers a capacity of one actor, and a second actor on it is refused. | Unit test, plus a cluster run |
| GPU-1.9 | The atelet DaemonSet tolerates the `nvidia.com/gpu` node taint. | Test on the manifest |
| GPU-1.10 | A GPU worker reports `nvidia_gpu_count`. A memory snapshot with that attribute does not match a worker with no GPU or with another count. A worker with no GPU support reports no new attribute. | Unit tests |

## Phase 2: placement

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-2.1 | A worker of a GPU pool reports its GPU count in its capacity. A worker of another pool reports none. | Unit test |
| GPU-2.2 | An actor that asks for a GPU is never placed on a worker with no GPU, including when that worker has free CPU and memory. | Scheduler test |
| GPU-2.3 | An actor that asks for no GPU is never placed on a GPU worker, including when its worker selector matches the labels of the GPU pool. | Scheduler test |
| GPU-2.5 | With no GPU worker, placement of an actor that asks for a GPU returns `ErrNoCapacity`. | Scheduler test |
| GPU-2.6 | A GPU worker injects GPUs only into an actor that asks for them. | Unit test |
| GPU-2.4 | A GPU worker hosts at most one actor at a time. | Scheduler test |

## Phase 3: snapshot and restore

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-3.1 | A memory checkpoint of a GPU actor passes `--cuda-checkpoint-path` with a path that exists in the container. The same bind exists before `runsc restore`. | Unit test on the argument list and the mounts of run and restore |
| GPU-3.2 | A memory suspend of an actor on a GPU worker with no `cuda-checkpoint` asset returns `FailedPrecondition` before the actor leaves `RUNNING`. | Control plane test, plus a cluster run |
| GPU-3.8 | The guide states that a CUDA checkpoint needs a glibc image, and that the `cuda-checkpoint` asset must be in a `gs://` or `s3://` location. | Diff |
| GPU-3.3 | A memory checkpoint of an actor with no GPU has the same argument list as on `main` today. | Unit test |
| GPU-3.4 | Suspend and resume through the Substrate API keeps `boot_nonce`, `counter` and `checksum` of the probe. | Cluster run |
| GPU-3.5 | A second suspend and resume of the same actor keeps them again. | Cluster run |
| GPU-3.6 | A GPU checkpoint on arm64 is refused with an error. | Unit test |
| GPU-3.7 | The guide states the memory rule for GPU actors with the measured peak from GPU-0.5: the actor limit, the worker pod limit, and requests equal to limits. Admission rejects a GPU template whose memory request is not equal to its limit. | Documentation and a validation test |

## Phase 4: restore compatibility

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-4.1 | A GPU worker reports `nvidia_gpu_model`, `nvidia_gpu_count` and `nvidia_driver_version` in its compatibility attributes. | Unit test |
| GPU-4.2 | A memory snapshot of a GPU actor records those attributes. | Unit test |
| GPU-4.3 | A resume is placed only on a worker where the three attributes are equal. | Scheduler test |
| GPU-4.4 | With no worker where the attributes are equal, and another GPU worker that is eligible, the actor cold-boots at a lower fidelity on that worker. With no GPU worker at all, the resume returns `ErrNoCapacity` and the actor does not start on a worker with no GPU. | Scheduler test |
| GPU-4.5 | A memory snapshot from a GPU worker does not restore on a worker with no GPU (`nvidia_gpu_count`, phase 1). With the gate on, a memory snapshot from a gVisor worker with no GPU does not restore on a GPU worker (`nvidia_gpu_count=0`). Two pools that share one SandboxConfig are in the test. | Test on the compatibility attributes |
| GPU-4.6 | A snapshot with `nvidia_gpu_count=0` cold-boots with its files on a worker that does not report the key. | Scheduler test |

## Phase 5: verification

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-5.1 | One script runs start, three bumps, suspend, resume, compare, bump, and exits non-zero on a mismatch. | Script in the repo and one passing run |
| GPU-5.2 | Snapshot time, resume time and image size for the default 256 MiB buffer are recorded. | Results file |

## Phase 6: documentation

| ID | Criterion | Evidence |
| :--- | :--- | :--- |
| GPU-6.1 | `docs/reference/sandbox-classes.md` has a device row. | Diff |
| GPU-6.2 | The guide states the supported GPU and driver matrix, the memory rule and the limits (no MIG, no time-sharing, no arm64 GPU checkpoint). | Diff |
| GPU-6.3 | The threat model has an entry for the host driver exposure through nvproxy. | Diff |
