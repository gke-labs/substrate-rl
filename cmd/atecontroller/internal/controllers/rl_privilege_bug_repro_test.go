//go:build bug_repro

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

// FORK-ONLY(substrate-rl): deterministic repro for addDeviceResourceLimits
// mutating the caller's WorkerPoolPodTemplate.Resources.Limits map in place.

package controllers

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"

	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"go.ate.dev/substrate/internal/deviceplugin"
)

// TestRLBugRepro_AddDeviceResourceLimitsMutatesCallerMap checks that applying
// a WorkerPoolPodTemplate and adding the KVM extended resource limit does not
// mutate the caller's Limits map.
func TestRLBugRepro_AddDeviceResourceLimitsMutatesCallerMap(t *testing.T) {
	tmpl := &atev1.WorkerPoolPodTemplate{
		Resources: &corev1.ResourceRequirements{
			Limits: corev1.ResourceList{
				corev1.ResourceMemory: resource.MustParse("1Gi"),
			},
		},
	}
	podSpecAC := corev1ac.PodSpec()
	containerAC := corev1ac.Container()
	applyWorkerPoolPodTemplate(podSpecAC, containerAC, tmpl)
	addDeviceResourceLimits(containerAC, deviceplugin.ResourceKVM)

	if containerAC.Resources == nil || containerAC.Resources.Limits == nil {
		t.Fatal("containerAC.Resources.Limits is nil, want memory=1Gi and KVM limit")
	}
	gotLimits := *containerAC.Resources.Limits
	if mem, ok := gotLimits[corev1.ResourceMemory]; !ok || mem.Cmp(resource.MustParse("1Gi")) != 0 {
		t.Fatalf("containerAC memory limit = (%s, %t), want 1Gi", mem.String(), ok)
	}
	kvmKey := corev1.ResourceName(deviceplugin.ResourceKVM)
	if kvm, ok := gotLimits[kvmKey]; !ok || kvm.Cmp(resource.MustParse("1")) != 0 {
		t.Fatalf("containerAC %s limit = (%s, %t), want 1", deviceplugin.ResourceKVM, kvm.String(), ok)
	}

	if qty, ok := tmpl.Resources.Limits[kvmKey]; ok {
		t.Fatalf("caller tmpl.Resources.Limits was mutated in place with %s=%s", deviceplugin.ResourceKVM, qty.String())
	}
}
