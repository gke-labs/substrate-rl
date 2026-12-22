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

package controlapi

import (
	"testing"

	"go.ate.dev/substrate/api/ateapi/v1"
)

func TestEphemeralStoragePropagationToAtelet(t *testing.T) {
	const mib = int64(1 << 20)
	res := toAteletResources(&ateapi.ResourceRequirements{
		Limits: &ateapi.Resources{
			CpuMillicores:         1000,
			MemoryBytes:           512 * mib,
			EphemeralStorageBytes: 128 * mib,
		},
	})
	if got := res.GetLimits().GetEphemeralStorageBytes(); got != 128*mib {
		t.Fatalf("toAteletResources EphemeralStorageBytes = %d, want %d", got, 128*mib)
	}

	tmpl := &ateapi.ActorTemplate{
		Volumes: []*ateapi.Volume{{
			Name:       "data",
			DurableDir: &ateapi.DurableDirVolumeSource{SizeLimitBytes: 64 * mib},
		}},
		Containers: []*ateapi.Container{{
			Name:  "app",
			Image: "example.com/app@sha256:0000000000000000000000000000000000000000000000000000000000000000",
			VolumeMounts: []*ateapi.VolumeMount{{
				Name:      "data",
				MountPath: "/data",
			}},
		}},
	}
	spec, err := workloadSpecFromActorTemplate(tmpl, nil, nil)
	if err != nil {
		t.Fatalf("workloadSpecFromActorTemplate: %v", err)
	}
	if len(spec.GetVolumes()) != 1 || spec.GetVolumes()[0].GetDurableDir().GetSizeLimitBytes() != 64*mib {
		t.Fatalf("volumes = %+v, want durableDir size 64MiB", spec.GetVolumes())
	}
}
