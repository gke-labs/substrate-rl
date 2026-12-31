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

// FORK-ONLY(substrate-rl): tests for per-pool shutdown auto-suspend annotations.

package controllers

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"go.ate.dev/substrate/internal/egresspolicy"
	"go.ate.dev/substrate/internal/installdefaults"
)

func TestShutdownSuspendAnnotations(t *testing.T) {
	for _, tc := range []struct {
		name        string
		class       atev1.SandboxClass
		annotations map[string]string
		want        []string
	}{
		{
			name:  "unannotated emits nothing",
			class: atev1.SandboxClassMicroVM,
		},
		{
			name:        "false emits nothing even with tuning annotations",
			class:       atev1.SandboxClassMicroVM,
			annotations: map[string]string{suspendOnShutdownAnnotation: "false", suspendOnShutdownEgressWaitAnnotation: "15s"},
		},
		{
			name:        "tuning annotations alone emit nothing",
			class:       atev1.SandboxClassGvisor,
			annotations: map[string]string{suspendOnShutdownConcurrencyAnnotation: "4"},
		},
		{
			name:        "enabled microVM defaults",
			class:       atev1.SandboxClassMicroVM,
			annotations: map[string]string{suspendOnShutdownAnnotation: "true"},
			want:        []string{"--suspend-on-shutdown"},
		},
		{
			name:  "enabled gVisor with all overrides",
			class: atev1.SandboxClassGvisor,
			annotations: map[string]string{
				suspendOnShutdownAnnotation:            "true",
				suspendOnShutdownDrainDelayAnnotation:  "2s",
				suspendOnShutdownEgressWaitAnnotation:  "15s",
				suspendOnShutdownConcurrencyAnnotation: "2",
			},
			want: []string{
				"--suspend-on-shutdown",
				"--suspend-on-shutdown-drain-delay=2s",
				"--suspend-on-shutdown-egress-wait=15s",
				"--suspend-on-shutdown-concurrency=2",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wp := testWorkerPoolApplyConfig(nil)
			wp.Spec.SandboxClasses = []atev1.WorkerPoolSandboxClass{{Name: tc.class}}
			wp.Annotations = tc.annotations
			args := buildDeploymentApplyConfig(wp, workerOTelSettings{}, WorkerPprofSettings{}, installdefaults.SystemNamespace, installdefaults.AteletServiceAccount, installdefaults.RouterServiceAccount, egresspolicy.DNSEgressPolicyEnforceInAtunnel, nil).Spec.Template.Spec.Containers[0].Args
			var got []string
			for _, a := range args {
				if strings.HasPrefix(a, "--suspend-on-shutdown") {
					got = append(got, a)
				}
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("shutdown suspend args mismatch (-want +got):\n%s (all=%v)", diff, slices.Clone(args))
			}
		})
	}
}
