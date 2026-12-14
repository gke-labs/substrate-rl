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
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"

	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"go.ate.dev/substrate/internal/egresspolicy"
	"go.ate.dev/substrate/internal/installdefaults"
	"go.ate.dev/substrate/internal/preview"
)

// gpuWorkerPool returns a pool of the given class whose template limits one
// nvidia.com/gpu.
func gpuWorkerPool(class atev1.SandboxClass) *atev1.WorkerPool {
	wp := testWorkerPoolApplyConfig(&atev1.WorkerPoolPodTemplate{
		Resources: &corev1.ResourceRequirements{
			Limits: corev1.ResourceList{nvidiaGPUResource: resource.MustParse("1")},
		},
	})
	if class != "" {
		wp.Spec.SandboxClasses = []atev1.WorkerPoolSandboxClass{{Name: class}}
	}
	return wp
}

// buildGPUTestDeployment builds the Deployment of wp the way applyDeployment
// does: the common builder, then the GPU settings.
func buildGPUTestDeployment(wp *atev1.WorkerPool, gates []string, driverRoot string) *appsv1ac.DeploymentApplyConfiguration {
	d := buildDeploymentApplyConfig(wp, workerOTelSettings{}, WorkerPprofSettings{}, installdefaults.SystemNamespace, installdefaults.AteletServiceAccount, installdefaults.RouterServiceAccount, egresspolicy.DNSEgressPolicyEnforceInAtunnel, gates)
	applyGPUWorkerSettings(d, wp, gates, driverRoot)
	return d
}

// workerDriverRoot returns the driver root env of the worker container, and
// whether it is set.
func workerDriverRoot(ps *corev1ac.PodSpecApplyConfiguration) (string, bool) {
	for _, c := range ps.Containers {
		for _, e := range c.Env {
			if e.Name != nil && *e.Name == nvidiaDriverRootEnv && e.Value != nil {
				return *e.Value, true
			}
		}
	}
	return "", false
}

// With the ActorGPUs gate off, a nvidia.com/gpu limit is an ordinary extended
// resource: the Deployment equals the one for the same pool before GPU
// support existed, whatever driver root the controller has.
func TestGPUPoolGateOffIsUnchanged(t *testing.T) {
	want := expectedDeploymentApplyConfig(func(podSpecAC *corev1ac.PodSpecApplyConfiguration) {
		podSpecAC.Containers[0].WithResources(corev1ac.ResourceRequirements().
			WithLimits(corev1.ResourceList{nvidiaGPUResource: resource.MustParse("1")}))
	})
	for _, gates := range [][]string{nil, {"SomeOtherGate"}} {
		got := buildGPUTestDeployment(gpuWorkerPool(atev1.SandboxClassGvisor), gates, "/opt/nvidia")
		if len(gates) > 0 {
			// Any gate changes the forwarded --preview arg; nothing else may differ.
			args := got.Spec.Template.Spec.Containers[0].Args
			i := slices.Index(args, "--preview="+strings.Join(gates, ","))
			if i < 0 {
				t.Fatalf("no --preview arg for %v in %v", gates, args)
			}
			args[i] = "--preview="
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("gates %v: Deployment of a GPU pool changed with the gate off (-want +got):\n%s", gates, diff)
		}
	}
}

// With the gate on, the worker of a gvisor pool with a nvidia.com/gpu limit
// gets the driver root of the controller, when the controller has one. Other
// pools get nothing.
func TestGPUPoolDriverRoot(t *testing.T) {
	gateOn := []string{"SomeOtherGate", string(preview.GateActorGPUs)}
	noGPU := testWorkerPoolApplyConfig(nil)
	zeroGPU := gpuWorkerPool(atev1.SandboxClassGvisor)
	zeroGPU.Spec.Template.Resources.Limits[nvidiaGPUResource] = resource.MustParse("0")

	for _, tc := range []struct {
		name       string
		wp         *atev1.WorkerPool
		driverRoot string
		want       string
	}{
		{name: "gvisor, no driver root configured", wp: gpuWorkerPool(atev1.SandboxClassGvisor)},
		{name: "gvisor, driver root configured", wp: gpuWorkerPool(atev1.SandboxClassGvisor), driverRoot: "/opt/nvidia", want: "/opt/nvidia"},
		{name: "default class, driver root configured", wp: gpuWorkerPool(""), driverRoot: "/opt/nvidia", want: "/opt/nvidia"},
		// The CRD rejects this pool; one that exists anyway gets nothing.
		{name: "microvm", wp: gpuWorkerPool(atev1.SandboxClassMicroVM), driverRoot: "/opt/nvidia"},
		{name: "no gpu limit", wp: noGPU, driverRoot: "/opt/nvidia"},
		{name: "zero gpu limit", wp: zeroGPU, driverRoot: "/opt/nvidia"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ps := buildGPUTestDeployment(tc.wp, gateOn, tc.driverRoot).Spec.Template.Spec
			got, set := workerDriverRoot(ps)
			if got != tc.want || set != (tc.want != "") {
				t.Errorf("%s = %q (set %v), want %q", nvidiaDriverRootEnv, got, set, tc.want)
			}
		})
	}
}

// With the gate on, a GPU pool's Deployment differs from the gate-off one
// only in the forwarded --preview arg, and in the driver root env when the
// controller has one: no volume, no mount, and the security context of any
// other gVisor worker.
func TestGPUPoolAddsOnlyTheDriverRoot(t *testing.T) {
	gate := string(preview.GateActorGPUs)
	for _, driverRoot := range []string{"", "/opt/nvidia"} {
		want := buildGPUTestDeployment(gpuWorkerPool(atev1.SandboxClassGvisor), nil, driverRoot)
		got := buildGPUTestDeployment(gpuWorkerPool(atev1.SandboxClassGvisor), []string{gate}, driverRoot)
		c := &got.Spec.Template.Spec.Containers[0]
		i := slices.Index(c.Args, "--preview="+gate)
		if i < 0 {
			t.Fatalf("no --preview=%s arg in %v", gate, c.Args)
		}
		c.Args[i] = "--preview="
		if driverRoot != "" {
			last := len(c.Env) - 1
			if last < 0 || c.Env[last].Name == nil || *c.Env[last].Name != nvidiaDriverRootEnv {
				t.Fatalf("driver root %q: the last env of the worker is not %s", driverRoot, nvidiaDriverRootEnv)
			}
			c.Env = c.Env[:last]
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("driver root %q: gated GPU pool differs from the gate-off Deployment (-off +on):\n%s", driverRoot, diff)
		}
	}
}

// Only a positive nvidia.com/gpu limit makes a pool a GPU pool. A request
// alone does not: Kubernetes rejects an extended resource with no limit.
func TestTemplateLimitsGPU(t *testing.T) {
	gpu := func(q string) corev1.ResourceList {
		return corev1.ResourceList{nvidiaGPUResource: resource.MustParse(q)}
	}
	for _, tc := range []struct {
		name string
		tmpl *atev1.WorkerPoolPodTemplate
		want bool
	}{
		{name: "no template"},
		{name: "no resources", tmpl: &atev1.WorkerPoolPodTemplate{}},
		{name: "empty resources", tmpl: &atev1.WorkerPoolPodTemplate{Resources: &corev1.ResourceRequirements{}}},
		{name: "cpu only", tmpl: &atev1.WorkerPoolPodTemplate{Resources: &corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
		}}},
		{name: "other extended resource", tmpl: &atev1.WorkerPoolPodTemplate{Resources: &corev1.ResourceRequirements{
			Limits: corev1.ResourceList{"example.com/fpga": resource.MustParse("1")},
		}}},
		{name: "gpu request only", tmpl: &atev1.WorkerPoolPodTemplate{Resources: &corev1.ResourceRequirements{Requests: gpu("1")}}},
		{name: "zero gpu limit", tmpl: &atev1.WorkerPoolPodTemplate{Resources: &corev1.ResourceRequirements{Limits: gpu("0")}}},
		{name: "one gpu", tmpl: &atev1.WorkerPoolPodTemplate{Resources: &corev1.ResourceRequirements{Limits: gpu("1")}}, want: true},
		{name: "four gpus", tmpl: &atev1.WorkerPoolPodTemplate{Resources: &corev1.ResourceRequirements{Limits: gpu("4"), Requests: gpu("4")}}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := templateLimitsGPU(tc.tmpl); got != tc.want {
				t.Errorf("templateLimitsGPU() = %v, want %v", got, tc.want)
			}
		})
	}
}

// The worker pod of a GPU pool asks the kubelet for the GPU with the gate on
// and with it off: the device plugin, not Substrate, puts the device in the
// pod.
func TestGPUPoolWorkerRequestsTheGPU(t *testing.T) {
	for _, gates := range [][]string{nil, {string(preview.GateActorGPUs)}} {
		c := buildGPUTestDeployment(gpuWorkerPool(atev1.SandboxClassGvisor), gates, "").Spec.Template.Spec.Containers[0]
		if c.Resources == nil || c.Resources.Limits == nil {
			t.Fatalf("gates %v: worker container has no resource limits", gates)
		}
		if q, ok := (*c.Resources.Limits)[nvidiaGPUResource]; !ok || q.Cmp(resource.MustParse("1")) != 0 {
			t.Errorf("gates %v: worker %s limit = %v (set %v), want 1", gates, nvidiaGPUResource, q.String(), ok)
		}
	}
}
