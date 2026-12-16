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

package gpu

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"go.ate.dev/substrate/internal/e2e"
)

// gpuResource is the extended resource of the NVIDIA device plugin.
const gpuResource = corev1.ResourceName("nvidia.com/gpu")

// TestWorkerPoolGPUAdmission checks the admission rule for nvidia.com/gpu on
// a WorkerPool against the API server of the cluster: only the gVisor class
// takes GPUs, so a microvm pool that asks for one is rejected.
//
// It needs no GPU and no preview gate, and each create is a dry run, so it
// runs in each lane.
func TestWorkerPoolGPUAdmission(t *testing.T) {
	ctx := t.Context()
	clients := e2e.GetClients()
	ns := e2e.CreateNamespace(t).Name

	one := resource.MustParse("1")
	base := corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("1"),
		corev1.ResourceMemory: resource.MustParse("1Gi"),
	}
	withGPU := func() corev1.ResourceList {
		l := base.DeepCopy()
		l[gpuResource] = one
		return l
	}

	for _, tc := range []struct {
		name      string
		class     atev1.SandboxClass
		resources *corev1.ResourceRequirements
		wantErr   bool
	}{
		{name: "microvm-gpu-limit", class: atev1.SandboxClassMicroVM,
			resources: &corev1.ResourceRequirements{Limits: withGPU(), Requests: base}, wantErr: true},
		{name: "microvm-gpu-request", class: atev1.SandboxClassMicroVM,
			resources: &corev1.ResourceRequirements{Limits: base, Requests: withGPU()}, wantErr: true},
		{name: "microvm-gpu-both", class: atev1.SandboxClassMicroVM,
			resources: &corev1.ResourceRequirements{Limits: withGPU(), Requests: withGPU()}, wantErr: true},
		{name: "microvm-no-gpu", class: atev1.SandboxClassMicroVM,
			resources: &corev1.ResourceRequirements{Limits: base, Requests: base}},
		{name: "microvm-no-resources", class: atev1.SandboxClassMicroVM},
		{name: "gvisor-gpu-limit", class: atev1.SandboxClassGvisor,
			resources: &corev1.ResourceRequirements{Limits: withGPU(), Requests: base}},
		{name: "gvisor-gpu-both", class: atev1.SandboxClassGvisor,
			resources: &corev1.ResourceRequirements{Limits: withGPU(), Requests: withGPU()}},
		{name: "gvisor-no-gpu", class: atev1.SandboxClassGvisor,
			resources: &corev1.ResourceRequirements{Limits: base, Requests: base}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := &atev1.WorkerPool{
				ObjectMeta: metav1.ObjectMeta{Name: tc.name, Namespace: ns},
				Spec: atev1.WorkerPoolSpec{
					Replicas: 0,
					// Never pulled: a dry run creates nothing.
					WorkerImage:    "worker:unused",
					SandboxClasses: []atev1.WorkerPoolSandboxClass{{Name: tc.class}},
				},
			}
			if tc.resources != nil {
				pool.Spec.Template = &atev1.WorkerPoolPodTemplate{Resources: tc.resources}
			}
			_, err := clients.SubstrateK8s.AteV1().WorkerPools(ns).Create(ctx, pool,
				metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("dry-run create = %v, want the pool admitted", err)
				}
				return
			}
			if !apierrors.IsInvalid(err) {
				t.Fatalf("dry-run create = %v, want an Invalid error", err)
			}
			if want := "nvidia.com/gpu is not supported when the sandbox class is 'microvm'"; !strings.Contains(err.Error(), want) {
				t.Errorf("dry-run create error = %q, want it to contain %q", err, want)
			}
		})
	}
}
