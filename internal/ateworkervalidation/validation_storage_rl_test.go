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

package ateworkervalidation

import (
	"context"
	"strings"
	"testing"

	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

func TestValidateRunWorkloadRequest_EphemeralStorageAndMountSizeLimit(t *testing.T) {
	req := validRunWorkloadRequest(func(r *ateworkerpb.RunWorkloadRequest) {
		r.Resources = &ateworkerpb.ResourceRequirements{
			Limits: &ateworkerpb.Resources{
				CpuMillicores:         1000,
				MemoryBytes:           512 << 20,
				EphemeralStorageBytes: 64 << 20,
			},
		}
		r.Spec.Containers[0].DurableDirVolumeMounts[0].SizeLimitBytes = 16 << 20
	})
	if err := ValidateRunWorkloadRequest(context.Background(), req); err != nil {
		t.Fatalf("unexpected error for valid durable mount size: %v", err)
	}

	for _, tc := range []struct {
		name   string
		mutate func(*ateworkerpb.RunWorkloadRequest)
		want   string
	}{
		{
			name: "negative ephemeral_storage_bytes",
			mutate: func(r *ateworkerpb.RunWorkloadRequest) {
				r.Resources = &ateworkerpb.ResourceRequirements{
					Limits: &ateworkerpb.Resources{EphemeralStorageBytes: -1},
				}
			},
			want: "ephemeral_storage_bytes",
		},
		{
			name: "size_limit_bytes on external mount forbidden",
			mutate: func(r *ateworkerpb.RunWorkloadRequest) {
				r.Spec.Containers[0].ExternalVolumeMounts[0].SizeLimitBytes = 16 << 20
			},
			want: "external_volume_mounts[0].size_limit_bytes",
		},
		{
			name: "size_limit_bytes on system_info mount forbidden",
			mutate: func(r *ateworkerpb.RunWorkloadRequest) {
				r.Spec.Containers[0].SystemInfoVolumeMounts[0].SizeLimitBytes = 16 << 20
			},
			want: "system_info_volume_mounts[0].size_limit_bytes",
		},
		{
			name: "size_limit_bytes on image mount forbidden",
			mutate: func(r *ateworkerpb.RunWorkloadRequest) {
				r.Spec.Containers[0].ImageVolumeMounts[0].SizeLimitBytes = 16 << 20
			},
			want: "image_volume_mounts[0].size_limit_bytes",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := validRunWorkloadRequest(tc.mutate)
			err := ValidateRunWorkloadRequest(context.Background(), r)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err=%v, want error mentioning %q", err, tc.want)
			}
		})
	}
}
