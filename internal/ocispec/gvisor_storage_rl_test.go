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

package ocispec

import (
	"testing"

	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

func TestShapeGVisorDurableVolumeSizeLimits(t *testing.T) {
	spec := BuildSandbox("actor-1")
	ShapeGVisor(spec, GVisorOptions{
		ActorUID:       "actor-1",
		ActorDirs:      &ateworkerpb.ActorDirs{DurableDirVolumeMountsDir: "/node/actors/a/durable-dir"},
		ContainerName:  SandboxID,
		DurableVolumes: []string{"data", "cache"},
		DurableVolumeSizeLimits: map[string]int64{
			"data": 33554432,
		},
	})
	if got, want := spec.Annotations["dev.gvisor.spec.mount.data.options"], "mode=0777,size=33554432"; got != want {
		t.Errorf("data mount options = %q, want %q", got, want)
	}
	if got, want := spec.Annotations["dev.gvisor.spec.mount.cache.options"], "mode=0777"; got != want {
		t.Errorf("cache mount options = %q, want %q", got, want)
	}
}
