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

// FORK-ONLY(substrate-rl): GPU placement opt-in (docs/rl/gpu-gvisor, phase 2a).

package scheduling

import (
	"context"
	"errors"
	"testing"

	"go.ate.dev/substrate/api/ateapi/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// withGPUs makes the worker report count NVIDIA GPUs, as a gVisor worker
// with the ActorGPUs gate does.
func withGPUs(count string) func(*ateapi.Worker) {
	return func(w *ateapi.Worker) {
		rt := sandboxRuntime("gvisor", "amd64")
		rt.Version.Attributes = append(rt.Version.Attributes, &ateapi.AttributeEntry{Key: "nvidia_gpu_count", Value: count})
		withRuntimes(rt)(w)
	}
}

func mustParseSelector(t *testing.T, s string) labels.Selector {
	t.Helper()
	sel, err := labels.Parse(s)
	if err != nil {
		t.Fatalf("labels.Parse(%q): %v", s, err)
	}
	return sel
}

var gpuPoolLabels = map[string]string{NvidiaGPULabelKey: "true", "region": "us"}

// TestGPUOptInApplies covers GPU-2a.1, GPU-2a.2, GPU-2a.4 and GPU-2a.6 on
// Applies, which the resume path and the admit step use (GPU-2a.5).
func TestGPUOptInApplies(t *testing.T) {
	gpuSel := labels.SelectorFromSet(labels.Set{NvidiaGPULabelKey: "true"})
	regionSel := labels.SelectorFromSet(labels.Set{"region": "us"})

	tests := []struct {
		name        string
		worker      *ateapi.Worker
		constraints Constraints
		want        bool
	}{
		{
			name:        "GPU worker, template selector opts in",
			worker:      worker("w", "", "n", gpuPoolLabels, withGPUs("1")),
			constraints: Constraints{TemplateSelector: gpuSel},
			want:        true,
		},
		{
			name:        "GPU worker, actor selector opts in",
			worker:      worker("w", "", "n", gpuPoolLabels, withGPUs("1")),
			constraints: Constraints{TemplateSelector: regionSel, ActorSelector: gpuSel},
			want:        true,
		},
		{
			name:        "GPU worker, exists selector opts in",
			worker:      worker("w", "", "n", gpuPoolLabels, withGPUs("2")),
			constraints: Constraints{TemplateSelector: mustParseSelector(t, NvidiaGPULabelKey)},
			want:        true,
		},
		{
			name:        "GPU worker, in selector opts in",
			worker:      worker("w", "", "n", gpuPoolLabels, withGPUs("1")),
			constraints: Constraints{TemplateSelector: mustParseSelector(t, NvidiaGPULabelKey+" in (true)")},
			want:        true,
		},
		{
			name:        "GPU worker, no selector",
			worker:      worker("w", "", "n", gpuPoolLabels, withGPUs("1")),
			constraints: Constraints{},
			want:        false,
		},
		{
			name:        "GPU worker, selector matches another label of the pool",
			worker:      worker("w", "", "n", gpuPoolLabels, withGPUs("1")),
			constraints: Constraints{TemplateSelector: regionSel},
			want:        false,
		},
		{
			name:        "GPU worker, selector that matches everything",
			worker:      worker("w", "", "n", gpuPoolLabels, withGPUs("1")),
			constraints: Constraints{TemplateSelector: labels.Everything(), ActorSelector: labels.Everything()},
			want:        false,
		},
		{
			name:        "GPU worker, not-equal selector on the key is no opt-in",
			worker:      worker("w", "", "n", gpuPoolLabels, withGPUs("1")),
			constraints: Constraints{TemplateSelector: mustParseSelector(t, NvidiaGPULabelKey+" != false")},
			want:        false,
		},
		{
			name:        "GPU worker, not-in selector on the key is no opt-in",
			worker:      worker("w", "", "n", gpuPoolLabels, withGPUs("1")),
			constraints: Constraints{TemplateSelector: mustParseSelector(t, NvidiaGPULabelKey+" notin (false)")},
			want:        false,
		},
		{
			name:        "GPU worker with no label gets no opted-in actor",
			worker:      worker("w", "", "n", map[string]string{"region": "us"}, withGPUs("1")),
			constraints: Constraints{TemplateSelector: gpuSel},
			want:        false,
		},
		{
			name:        "GPU worker with no label gets no other actor",
			worker:      worker("w", "", "n", map[string]string{"region": "us"}, withGPUs("1")),
			constraints: Constraints{TemplateSelector: regionSel},
			want:        false,
		},
		{
			name:        "GPU worker with a count that is not a number counts as GPU",
			worker:      worker("w", "", "n", gpuPoolLabels, withGPUs("many")),
			constraints: Constraints{TemplateSelector: regionSel},
			want:        false,
		},
		{
			name:        "worker with no GPU and no label refuses an opted-in actor",
			worker:      worker("w", "gvisor", "n", map[string]string{"region": "us"}),
			constraints: Constraints{TemplateSelector: gpuSel},
			want:        false,
		},
		{
			name:        "worker with a GPU count of 0 is placed as before",
			worker:      worker("w", "", "n", map[string]string{"region": "us"}, withGPUs("0")),
			constraints: Constraints{TemplateSelector: regionSel},
			want:        true,
		},
		{
			name:        "worker with no GPU count is placed as before",
			worker:      worker("w", "gvisor", "n", map[string]string{"region": "us"}),
			constraints: Constraints{},
			want:        true,
		},
	}
	sched := New(fleet{})
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := sched.Applies(tc.worker, tc.constraints); got != tc.want {
				t.Errorf("Applies() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestGPUOptInSchedule covers the first placement (GPU-2a.1 to GPU-2a.5).
func TestGPUOptInSchedule(t *testing.T) {
	gpuSel := labels.SelectorFromSet(labels.Set{NvidiaGPULabelKey: "true"})
	regionSel := labels.SelectorFromSet(labels.Set{"region": "us"})
	gpuWorker := func() *ateapi.Worker {
		return worker("gpu", "", "n1", gpuPoolLabels, withGPUs("1"), withCapacity(64000, 1<<40))
	}
	cpuWorker := func() *ateapi.Worker {
		return worker("cpu", "gvisor", "n2", map[string]string{"region": "us"}, withCapacity(64000, 1<<40))
	}

	t.Run("an actor with a broad selector lands on the worker with no GPU", func(t *testing.T) {
		for i := 0; i < 50; i++ {
			p, err := New(fleet{gpuWorker(), cpuWorker()}).Schedule(context.Background(), Constraints{TemplateSelector: regionSel})
			if err != nil {
				t.Fatalf("Schedule: %v", err)
			}
			if got := p.Worker.GetWorkerPod(); got != "cpu" {
				t.Fatalf("placed on %q, want cpu", got)
			}
		}
	})
	t.Run("an actor with no selector lands on the worker with no GPU", func(t *testing.T) {
		for i := 0; i < 50; i++ {
			p, err := New(fleet{gpuWorker(), cpuWorker()}).Schedule(context.Background(), Constraints{})
			if err != nil {
				t.Fatalf("Schedule: %v", err)
			}
			if got := p.Worker.GetWorkerPod(); got != "cpu" {
				t.Fatalf("placed on %q, want cpu", got)
			}
		}
	})
	t.Run("an actor with a broad selector and only a GPU worker gets no capacity", func(t *testing.T) {
		_, err := New(fleet{gpuWorker()}).Schedule(context.Background(), Constraints{TemplateSelector: regionSel})
		if !errors.Is(err, ErrNoCapacity) || errors.Is(err, ErrDoesNotFit) {
			t.Fatalf("Schedule err = %v, want ErrNoCapacity and not ErrDoesNotFit", err)
		}
	})
	t.Run("an opted-in actor lands on the GPU worker", func(t *testing.T) {
		for i := 0; i < 50; i++ {
			p, err := New(fleet{cpuWorker(), gpuWorker()}).Schedule(context.Background(), Constraints{TemplateSelector: gpuSel})
			if err != nil {
				t.Fatalf("Schedule: %v", err)
			}
			if got := p.Worker.GetWorkerPod(); got != "gpu" {
				t.Fatalf("placed on %q, want gpu", got)
			}
		}
	})
	t.Run("an opted-in actor with no GPU worker gets no capacity", func(t *testing.T) {
		_, err := New(fleet{cpuWorker()}).Schedule(context.Background(), Constraints{TemplateSelector: gpuSel})
		if !errors.Is(err, ErrNoCapacity) || errors.Is(err, ErrDoesNotFit) {
			t.Fatalf("Schedule err = %v, want ErrNoCapacity and not ErrDoesNotFit", err)
		}
	})
	t.Run("a GPU worker with no label gets no actor", func(t *testing.T) {
		unlabelled := worker("gpu", "", "n1", map[string]string{"region": "us"}, withGPUs("1"))
		for _, c := range []Constraints{{}, {TemplateSelector: regionSel}, {TemplateSelector: gpuSel}} {
			if _, err := New(fleet{unlabelled}).Schedule(context.Background(), c); !errors.Is(err, ErrNoCapacity) {
				t.Fatalf("Schedule(%+v) err = %v, want ErrNoCapacity", c, err)
			}
		}
	})
	t.Run("a GPU worker that is not active does not make the actor fit", func(t *testing.T) {
		down := worker("gpu", "", "n1", gpuPoolLabels, withGPUs("1"), withState(ateapi.WorkerState_WORKER_STATE_UNAVAILABLE))
		_, err := New(fleet{down}).Schedule(context.Background(), Constraints{TemplateSelector: regionSel})
		if !errors.Is(err, ErrNoCapacity) || errors.Is(err, ErrDoesNotFit) {
			t.Fatalf("Schedule err = %v, want ErrNoCapacity and not ErrDoesNotFit", err)
		}
	})
}
