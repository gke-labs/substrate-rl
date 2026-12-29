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

package apivalidation

import (
	"context"
	"strings"
	"testing"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/internal/localstorage"
	"go.ate.dev/substrate/internal/preview"
)

func TestValidateCreateActorTemplateRequest_EphemeralStorageLimit(t *testing.T) {
	const mib = int64(1 << 20)
	enabled := preview.NewForTest(t, string(preview.GateEphemeralStorageLimit))
	disabled := preview.NewForTest(t)

	cases := []struct {
		name      string
		gates     *preview.Gates
		ctx       context.Context
		mutate    func(*ateapi.ActorTemplate)
		wantErr   bool
		wantField string
	}{
		{
			name:  "rejected when preview gate disabled on ephemeral_storage_bytes",
			gates: disabled,
			mutate: func(tmpl *ateapi.ActorTemplate) {
				tmpl.Resources.Limits.EphemeralStorageBytes = 64 * mib
			},
			wantErr:   true,
			wantField: "ephemeral_storage_bytes",
		},
		{
			name:  "rejected when client did not opt in",
			gates: enabled,
			ctx:   preview.ContextWithOptOut(context.Background()),
			mutate: func(tmpl *ateapi.ActorTemplate) {
				tmpl.Resources.Limits.EphemeralStorageBytes = 64 * mib
			},
			wantErr:   true,
			wantField: "ephemeral_storage_bytes",
		},
		{
			name:  "rejected when preview gate disabled on durable_dir size_limit_bytes",
			gates: disabled,
			mutate: func(tmpl *ateapi.ActorTemplate) {
				tmpl.Volumes = []*ateapi.Volume{{
					Name:       "data",
					DurableDir: &ateapi.DurableDirVolumeSource{SizeLimitBytes: 16 * mib},
				}}
			},
			wantErr:   true,
			wantField: "size_limit_bytes",
		},
		{
			name:  "valid actor limit without durableDir",
			gates: enabled,
			mutate: func(tmpl *ateapi.ActorTemplate) {
				tmpl.Resources.Limits.EphemeralStorageBytes = 64 * mib
			},
		},
		{
			name:  "valid actor limit with unsized durableDirs",
			gates: enabled,
			mutate: func(tmpl *ateapi.ActorTemplate) {
				tmpl.Resources.Limits.EphemeralStorageBytes = 64 * mib
				tmpl.Volumes = []*ateapi.Volume{
					{Name: "data", DurableDir: &ateapi.DurableDirVolumeSource{}},
					{Name: "cache", DurableDir: &ateapi.DurableDirVolumeSource{}},
				}
			},
		},
		{
			name:  "valid actor limit with explicit durableDir size leaving room for upper",
			gates: enabled,
			mutate: func(tmpl *ateapi.ActorTemplate) {
				tmpl.Resources.Limits.EphemeralStorageBytes = 64 * mib
				tmpl.Volumes = []*ateapi.Volume{
					{Name: "data", DurableDir: &ateapi.DurableDirVolumeSource{SizeLimitBytes: 48 * mib}},
				}
			},
		},
		{
			name:  "valid durableDir size without actor-wide limit",
			gates: enabled,
			mutate: func(tmpl *ateapi.ActorTemplate) {
				tmpl.Volumes = []*ateapi.Volume{
					{Name: "data", DurableDir: &ateapi.DurableDirVolumeSource{SizeLimitBytes: 32 * mib}},
				}
			},
		},
		{
			name:  "rejected on requests.ephemeral_storage_bytes",
			gates: enabled,
			mutate: func(tmpl *ateapi.ActorTemplate) {
				tmpl.Resources.Requests = &ateapi.Resources{EphemeralStorageBytes: 16 * mib}
			},
			wantErr:   true,
			wantField: "requests.ephemeral_storage_bytes",
		},
		{
			name:  "rejected on per-container limits.ephemeral_storage_bytes",
			gates: enabled,
			mutate: func(tmpl *ateapi.ActorTemplate) {
				tmpl.Containers[0].Resources = &ateapi.ResourceRequirements{
					Limits: &ateapi.Resources{EphemeralStorageBytes: 16 * mib},
				}
			},
			wantErr:   true,
			wantField: "containers[0].resources.limits.ephemeral_storage_bytes",
		},
		{
			name:  "rejected when ephemeral_storage_bytes below minimum",
			gates: enabled,
			mutate: func(tmpl *ateapi.ActorTemplate) {
				tmpl.Resources.Limits.EphemeralStorageBytes = localstorage.MinVolumeBytes - 1
			},
			wantErr:   true,
			wantField: "ephemeral_storage_bytes",
		},
		{
			name:  "rejected when durableDir size below minimum",
			gates: enabled,
			mutate: func(tmpl *ateapi.ActorTemplate) {
				tmpl.Volumes = []*ateapi.Volume{
					{Name: "data", DurableDir: &ateapi.DurableDirVolumeSource{SizeLimitBytes: localstorage.MinVolumeBytes - 1}},
				}
			},
			wantErr:   true,
			wantField: "size_limit_bytes",
		},
		{
			name:  "rejected when durableDir sizes leave no room for rootfs upper",
			gates: enabled,
			mutate: func(tmpl *ateapi.ActorTemplate) {
				tmpl.Resources.Limits.EphemeralStorageBytes = 64 * mib
				tmpl.Volumes = []*ateapi.Volume{
					{Name: "data", DurableDir: &ateapi.DurableDirVolumeSource{SizeLimitBytes: 64 * mib}},
				}
			},
			wantErr:   true,
			wantField: "ephemeral_storage_bytes",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := tc.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			req := &ateapi.CreateActorTemplateRequest{
				ActorTemplate: validActorTemplate(tc.mutate),
			}
			errs := ValidateCreateActorTemplateRequest(ctx, tc.gates, req)
			if tc.wantErr {
				if len(errs) == 0 {
					t.Fatalf("expected validation error containing %q, got none", tc.wantField)
				}
				if tc.wantField != "" && !strings.Contains(errs.ToAggregate().Error(), tc.wantField) {
					t.Fatalf("errors %v do not mention %q", errs, tc.wantField)
				}
				return
			}
			if len(errs) != 0 {
				t.Fatalf("unexpected validation errors: %v", errs)
			}
		})
	}
}
