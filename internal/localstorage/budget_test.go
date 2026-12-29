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

package localstorage

import (
	"testing"

	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

func TestPlanDisks(t *testing.T) {
	const mib = int64(1 << 20)

	cases := []struct {
		name         string
		total        int64
		durables     []DurableVolume
		wantUpper    int64
		wantDurables map[string]int64
		wantErr      bool
	}{
		{
			name:         "unset total and no durables",
			total:        0,
			wantUpper:    0,
			wantDurables: map[string]int64{},
		},
		{
			name:  "unset total with explicit durable limit",
			total: 0,
			durables: []DurableVolume{
				{Name: "data", SizeLimitBytes: 64 * mib},
				{Name: "cache", SizeLimitBytes: 0},
			},
			wantUpper:    0,
			wantDurables: map[string]int64{"data": 64 * mib, "cache": 0},
		},
		{
			name:         "total only with no durables",
			total:        100 * mib,
			wantUpper:    100 * mib,
			wantDurables: map[string]int64{},
		},
		{
			name:  "equal split across upper and two unsized durables",
			total: 300 * mib,
			durables: []DurableVolume{
				{Name: "a"},
				{Name: "b"},
			},
			wantUpper:    100 * mib,
			wantDurables: map[string]int64{"a": 100 * mib, "b": 100 * mib},
		},
		{
			name:  "explicit durable sizes leave remainder for upper",
			total: 100 * mib,
			durables: []DurableVolume{
				{Name: "data", SizeLimitBytes: 70 * mib},
			},
			wantUpper:    30 * mib,
			wantDurables: map[string]int64{"data": 70 * mib},
		},
		{
			name:  "mixed explicit and unsized durables split remainder equally with upper",
			total: 100 * mib,
			durables: []DurableVolume{
				{Name: "data", SizeLimitBytes: 60 * mib},
				{Name: "scratch", SizeLimitBytes: 0},
			},
			wantUpper:    20 * mib,
			wantDurables: map[string]int64{"data": 60 * mib, "scratch": 20 * mib},
		},
		{
			name:  "non-divisible total keeps sum at or below total and 4KiB aligned",
			total: 100*mib + 123,
			durables: []DurableVolume{
				{Name: "a"},
				{Name: "b"},
			},
			// 100 MiB / 3 = 34952533 -> aligned down to 4 KiB = 34951168 (33 MiB + 344 KiB)
			// upper = aligned(100 MiB + 123 - 2*34951168) = 34955264
			wantUpper:    34955264,
			wantDurables: map[string]int64{"a": 34951168, "b": 34951168},
		},
		{
			name:    "negative total rejected",
			total:   -1,
			wantErr: true,
		},
		{
			name:    "total below min rejected",
			total:   MinVolumeBytes - 1,
			wantErr: true,
		},
		{
			name:    "total above max rejected",
			total:   MaxVolumeBytes + 4096,
			wantErr: true,
		},
		{
			name:  "durable below min rejected",
			total: 100 * mib,
			durables: []DurableVolume{
				{Name: "tiny", SizeLimitBytes: MinVolumeBytes - 4096},
			},
			wantErr: true,
		},
		{
			name:  "explicit durable consumes entire total leaving no room for upper",
			total: 64 * mib,
			durables: []DurableVolume{
				{Name: "data", SizeLimitBytes: 64 * mib},
			},
			wantErr: true,
		},
		{
			name:  "explicit durable leaves less than MinVolumeBytes for upper",
			total: 64 * mib,
			durables: []DurableVolume{
				{Name: "data", SizeLimitBytes: 62 * mib},
			},
			wantErr: true,
		},
		{
			name:  "unsized durables split below MinVolumeBytes rejected",
			total: 10 * mib,
			durables: []DurableVolume{
				{Name: "a"},
				{Name: "b"},
			},
			wantErr: true,
		},
		{
			name:  "conflicting duplicate durable volumes rejected",
			total: 100 * mib,
			durables: []DurableVolume{
				{Name: "data", SizeLimitBytes: 10 * mib},
				{Name: "data", SizeLimitBytes: 20 * mib},
			},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := PlanDisks(tc.total, tc.durables)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("PlanDisks(%d, %+v) succeeded (%+v), want error", tc.total, tc.durables, plan)
				}
				return
			}
			if err != nil {
				t.Fatalf("PlanDisks(%d, %+v) unexpected error: %v", tc.total, tc.durables, err)
			}
			if plan.UpperBytes != tc.wantUpper {
				t.Errorf("UpperBytes = %d, want %d", plan.UpperBytes, tc.wantUpper)
			}
			if len(plan.DurableBytes) != len(tc.wantDurables) {
				t.Fatalf("DurableBytes = %v, want %v", plan.DurableBytes, tc.wantDurables)
			}
			var sum int64 = plan.UpperBytes
			for k, want := range tc.wantDurables {
				got := plan.DurableBytes[k]
				if got != want {
					t.Errorf("DurableBytes[%q] = %d, want %d", k, got, want)
				}
				sum += got
			}
			if tc.total > 0 && sum > tc.total {
				t.Errorf("planned sum %d exceeds total %d", sum, tc.total)
			}
		})
	}
}

func TestDurableVolumesFromContainers(t *testing.T) {
	ctrs := []*ateworkerpb.Container{
		{
			Name: "app",
			DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{
				{Name: "b", MountPath: "/b", SizeLimitBytes: 16 << 20},
				{Name: "a", MountPath: "/a"},
			},
		},
		{
			Name: "sidecar",
			DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{
				{Name: "b", MountPath: "/shared-b", SizeLimitBytes: 16 << 20},
			},
		},
	}
	vols, err := DurableVolumesFromContainers(ctrs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(vols) != 2 || vols[0].Name != "a" || vols[0].SizeLimitBytes != 0 || vols[1].Name != "b" || vols[1].SizeLimitBytes != 16<<20 {
		t.Fatalf("got %+v, want [a:0, b:16MiB]", vols)
	}
	if !HasExplicitDurableLimits(vols) {
		t.Error("HasExplicitDurableLimits = false, want true")
	}

	conflict := []*ateworkerpb.Container{
		{Name: "a", DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{{Name: "d", MountPath: "/d", SizeLimitBytes: 8 << 20}}},
		{Name: "b", DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{{Name: "d", MountPath: "/d2", SizeLimitBytes: 16 << 20}}},
	}
	if _, err := DurableVolumesFromContainers(conflict); err == nil {
		t.Fatal("expected error for conflicting durable volume sizes")
	}
}
