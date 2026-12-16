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
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
)

func TestSandboxConfigsUseJailer(t *testing.T) {
	config := func(name string, assets ...string) atev1.SandboxConfig {
		files := map[string]atev1.AssetFile{}
		for _, a := range assets {
			files[a] = atev1.AssetFile{}
		}
		return atev1.SandboxConfig{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec:       atev1.SandboxConfigSpec{Versions: []atev1.SandboxVersionConfig{{Name: "v1", Assets: map[string]map[string]atev1.AssetFile{"amd64": files}}}},
		}
	}
	configs := []atev1.SandboxConfig{
		config("chv", "cloud-hypervisor", "kata-kernel", "kata-image"),
		config("fc", "firecracker", "kata-kernel", "kata-image"),
		config("fc-jailed", "firecracker", "jailer", "kata-kernel", "kata-image"),
	}
	uses := func(name string) []atev1.WorkerPoolSandboxClassStatus {
		return []atev1.WorkerPoolSandboxClassStatus{{Name: atev1.SandboxClassMicroVM, ConfigRef: &atev1.SandboxConfigReference{Name: name}}}
	}
	for _, tc := range []struct {
		name    string
		classes []atev1.WorkerPoolSandboxClassStatus
		want    bool
	}{
		{"Cloud Hypervisor", uses("chv"), false},
		{"Firecracker without the jailer", uses("fc"), false},
		{"Firecracker with the jailer", uses("fc-jailed"), true},
		{"switching to a jailed config", []atev1.WorkerPoolSandboxClassStatus{{Name: atev1.SandboxClassMicroVM, ConfigRef: &atev1.SandboxConfigReference{Name: "fc"}, PendingConfigRef: &atev1.SandboxConfigReference{Name: "fc-jailed"}}}, true},
		{"no config yet", []atev1.WorkerPoolSandboxClassStatus{{Name: atev1.SandboxClassMicroVM}}, false},
		{"missing config", uses("gone"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sandboxConfigsUseJailer(tc.classes, configs); got != tc.want {
				t.Errorf("sandboxConfigsUseJailer = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDeploymentHasJailerCapabilities(t *testing.T) {
	dep := func(caps ...corev1.Capability) *appsv1.Deployment {
		return &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
			SecurityContext: &corev1.SecurityContext{Capabilities: &corev1.Capabilities{Add: caps}},
		}}}}}}
	}
	if deploymentHasJailerCapabilities(dep("NET_ADMIN", "SYS_ADMIN")) {
		t.Error("a pool without jailer capabilities reports them")
	}
	if !deploymentHasJailerCapabilities(dep("NET_ADMIN", "MKNOD", "SYS_CHROOT", "KILL")) {
		t.Error("a pool with jailer capabilities doesn't report them")
	}
}
