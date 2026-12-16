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

// FORK-ONLY(substrate-rl): Firecracker jailer.

package controllers

import (
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
)

// jailerAsset is the SandboxConfig asset name that turns on the Firecracker
// jailer in ateworker-firecracker.
const jailerAsset = "jailer"

// sandboxConfigsUseJailer reports whether any config that classes use has a
// jailer asset, in any version and for any architecture: a worker may boot
// an actor pinned to any enabled version.
func sandboxConfigsUseJailer(classes []atev1.WorkerPoolSandboxClassStatus, configs []atev1.SandboxConfig) bool {
	for _, class := range classes {
		for _, ref := range []*atev1.SandboxConfigReference{class.ConfigRef, class.PendingConfigRef} {
			if ref == nil {
				continue
			}
			i := slices.IndexFunc(configs, func(sc atev1.SandboxConfig) bool { return sc.Name == ref.Name })
			if i < 0 {
				continue
			}
			for _, v := range configs[i].Spec.Versions {
				for _, assets := range v.Assets {
					if _, ok := assets[jailerAsset]; ok {
						return true
					}
				}
			}
		}
	}
	return false
}

// deploymentHasJailerCapabilities reports whether dep's worker container
// already has the jailer capabilities, so a reconcile that can't read the
// SandboxConfigs keeps them.
func deploymentHasJailerCapabilities(dep *appsv1.Deployment) bool {
	for _, c := range dep.Spec.Template.Spec.Containers {
		sc := c.SecurityContext
		if sc == nil || sc.Capabilities == nil {
			continue
		}
		if slices.ContainsFunc(workerJailerCapabilities, func(want corev1.Capability) bool {
			return slices.Contains(sc.Capabilities.Add, want)
		}) {
			return true
		}
	}
	return false
}
