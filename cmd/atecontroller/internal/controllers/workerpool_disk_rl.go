// Copyright 2026 The Agent Substrate Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// FORK-ONLY(substrate-rl): per-pool Firecracker disk size.

package controllers

import (
	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
)

// blockDiskBytesAnnotation on a Firecracker WorkerPool sets each actor's
// writable disk size in bytes, passed to ateworker-firecracker as
// --block-disk-bytes. "0" or no annotation sizes the disks to the node
// filesystem. Set it only on Firecracker pools: ateworker-microvm (Cloud
// Hypervisor) doesn't know the flag. The worker validates the value at
// startup and exits with a clear error if it is out of range.
const blockDiskBytesAnnotation = "rl.ate.dev/firecracker-block-disk-bytes"

// blockDiskBytesArgs returns the worker flag for a micro-VM pool that has the
// annotation, and nothing otherwise.
func blockDiskBytesArgs(wp *atev1.WorkerPool) []string {
	v, ok := wp.Annotations[blockDiskBytesAnnotation]
	if !ok || wp.Spec.DefaultSandboxClass() != atev1.SandboxClassMicroVM {
		return nil
	}
	return []string{"--block-disk-bytes=" + v}
}
