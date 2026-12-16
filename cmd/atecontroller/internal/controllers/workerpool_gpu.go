// Copyright 2026 The Agent Substrate Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package controllers

import (
	"slices"

	corev1 "k8s.io/api/core/v1"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"

	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"go.ate.dev/substrate/internal/preview"
)

// nvidiaGPUResource is the extended resource the NVIDIA device plugin serves.
const nvidiaGPUResource = corev1.ResourceName("nvidia.com/gpu")

// nvidiaDriverRootEnv tells ateworker-gvisor where the GPU device plugin
// mounts the driver into the worker pod. The worker has the default.
const nvidiaDriverRootEnv = "ATE_NVIDIA_DRIVER_ROOT"

// workerContainerName is the name of the worker container that
// buildDeploymentApplyConfig makes.
const workerContainerName = "worker"

// applyGPUWorkerSettings forwards the controller's NVIDIA driver root to the
// worker of a gVisor pool that asks for an NVIDIA GPU. It changes nothing
// when the ActorGPUs preview gate is off, when driverRoot is empty (the
// worker then uses its default), or for a pool with no GPU limit or of
// another sandbox class. An empty class means the API default, gvisor.
//
// GPU support adds nothing else to the pod: the device plugin gives the pod
// the devices and the driver, and the security context stays that of any
// other gVisor worker.
func applyGPUWorkerSettings(depAC *appsv1ac.DeploymentApplyConfiguration, wp *atev1.WorkerPool, previewGates []string, driverRoot string) {
	if driverRoot == "" || !slices.Contains(previewGates, string(preview.GateActorGPUs)) {
		return
	}
	if class := wp.Spec.DefaultSandboxClass(); class != atev1.SandboxClassGvisor && class != "" {
		return
	}
	if !templateLimitsGPU(wp.Spec.Template) {
		return
	}
	if depAC.Spec == nil || depAC.Spec.Template == nil || depAC.Spec.Template.Spec == nil {
		return
	}
	containers := depAC.Spec.Template.Spec.Containers
	for i := range containers {
		if containers[i].Name != nil && *containers[i].Name == workerContainerName {
			containers[i].WithEnv(corev1ac.EnvVar().WithName(nvidiaDriverRootEnv).WithValue(driverRoot))
		}
	}
}

// templateLimitsGPU reports whether the pool template has a positive
// nvidia.com/gpu limit.
func templateLimitsGPU(tmpl *atev1.WorkerPoolPodTemplate) bool {
	if tmpl == nil || tmpl.Resources == nil {
		return false
	}
	q, ok := tmpl.Resources.Limits[nvidiaGPUResource]
	return ok && q.Sign() > 0
}
