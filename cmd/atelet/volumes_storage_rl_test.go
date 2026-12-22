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

package main

import (
	"testing"

	"go.ate.dev/substrate/internal/proto/ateletpb"
)

func TestEphemeralStoragePropagationToWorker(t *testing.T) {
	const mib = int64(1 << 20)
	res := toAteworkerResources(&ateletpb.ResourceRequirements{
		Limits: &ateletpb.Resources{
			CpuMillicores:         1000,
			MemoryBytes:           512 * mib,
			EphemeralStorageBytes: 128 * mib,
		},
	})
	if got := res.GetLimits().GetEphemeralStorageBytes(); got != 128*mib {
		t.Fatalf("toAteworkerResources EphemeralStorageBytes = %d, want %d", got, 128*mib)
	}

	ws, err := buildWorkerWorkloadSpec(&ateletpb.WorkloadSpec{
		Volumes: []*ateletpb.Volume{{
			Name:       "data",
			DurableDir: &ateletpb.DurableDirVolumeSource{SizeLimitBytes: 48 * mib},
		}},
		Containers: []*ateletpb.Container{{
			Name: "app",
			VolumeMounts: []*ateletpb.VolumeMount{{
				Name:      "data",
				MountPath: "/data",
			}},
		}},
	}, nil)
	if err != nil {
		t.Fatalf("toWorkerWorkloadSpec: %v", err)
	}
	mounts := ws.GetContainers()[0].GetDurableDirVolumeMounts()
	if len(mounts) != 1 || mounts[0].GetSizeLimitBytes() != 48*mib {
		t.Fatalf("durable mounts = %+v, want size 48MiB", mounts)
	}
}
