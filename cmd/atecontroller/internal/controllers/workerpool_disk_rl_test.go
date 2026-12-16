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
	"slices"
	"strings"
	"testing"

	"go.ate.dev/substrate/internal/egresspolicy"
	"go.ate.dev/substrate/internal/installdefaults"

	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
)

// The annotation reaches a micro-VM worker as --block-disk-bytes; a pool
// without it, or a gVisor pool, gets no flag.
func TestBlockDiskBytesAnnotation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		class       atev1.SandboxClass
		annotations map[string]string
		want        string
	}{
		{"micro-VM pool with the annotation", atev1.SandboxClassMicroVM, map[string]string{blockDiskBytesAnnotation: "8589934592"}, "--block-disk-bytes=8589934592"},
		{"micro-VM pool asking for the node size", atev1.SandboxClassMicroVM, map[string]string{blockDiskBytesAnnotation: "0"}, "--block-disk-bytes=0"},
		{"micro-VM pool without the annotation", atev1.SandboxClassMicroVM, nil, ""},
		{"gVisor pool with the annotation", atev1.SandboxClassGvisor, map[string]string{blockDiskBytesAnnotation: "8589934592"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wp := testWorkerPoolApplyConfig(nil)
			wp.Spec.SandboxClasses = []atev1.WorkerPoolSandboxClass{{Name: tc.class}}
			wp.Annotations = tc.annotations
			args := buildDeploymentApplyConfig(wp, workerOTelSettings{}, WorkerPprofSettings{}, installdefaults.SystemNamespace, installdefaults.AteletServiceAccount, installdefaults.RouterServiceAccount, egresspolicy.DNSEgressPolicyEnforceInAtunnel, nil).Spec.Template.Spec.Containers[0].Args
			got := slices.IndexFunc(args, func(a string) bool { return strings.HasPrefix(a, "--block-disk-bytes") })
			switch {
			case tc.want == "" && got >= 0:
				t.Errorf("args have %q, want no --block-disk-bytes", args[got])
			case tc.want != "" && (got < 0 || args[got] != tc.want):
				t.Errorf("args = %v, want %q", args, tc.want)
			}
		})
	}
}
