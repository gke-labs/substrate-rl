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
	"strconv"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/internal/hardware"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
)

// NvidiaGPULabelKey is the reserved worker label key by which an actor opts in
// to a GPU worker. A GPU WorkerPool carries the label, and a GPU
// ActorTemplate (or actor) names the key in its worker selector. A worker
// that passes NVIDIA GPUs to its actors is a candidate only for an actor
// whose selector requires this key, so a broad selector, or none, never puts
// an actor on a GPU worker by accident. An ActorTemplate has no annotations,
// which is why the opt-in is in the selector.
const NvidiaGPULabelKey = "rl.ate.dev/nvidia-gpu"

// matchesGPUOptIn reports whether constraints may use worker as far as GPUs
// go: any actor may use a worker with no GPU, and only an actor that opted in
// may use a GPU worker. The other direction needs no rule here: a selector
// that names the key matches only a worker that carries the label.
func matchesGPUOptIn(worker *ateapi.Worker, constraints Constraints) bool {
	if !isGPUWorker(worker) {
		return true
	}
	return selectorRequiresKey(constraints.TemplateSelector, NvidiaGPULabelKey) ||
		selectorRequiresKey(constraints.ActorSelector, NvidiaGPULabelKey)
}

// isGPUWorker reports whether worker passes NVIDIA GPUs to its actors: the
// default runtime of one of its sandbox classes reports a nvidia_gpu_count
// other than 0. A value that is not a number counts as a GPU worker, so a
// malformed report keeps actors that did not opt in away.
func isGPUWorker(worker *ateapi.Worker) bool {
	for _, class := range worker.GetStatus().GetSandboxClasses() {
		for _, attr := range class.GetDefaultRuntime().GetVersion().GetAttributes() {
			if attr.GetKey() != hardware.AttrNvidiaGPUCount {
				continue
			}
			if n, err := strconv.Atoi(attr.GetValue()); err != nil || n > 0 {
				return true
			}
		}
	}
	return false
}

// selectorRequiresKey reports whether each set of labels that sel matches has
// the label key: sel has a requirement on key with an operator that needs
// the label to be present.
func selectorRequiresKey(sel labels.Selector, key string) bool {
	if sel == nil {
		return false
	}
	reqs, selectable := sel.Requirements()
	if !selectable {
		return false
	}
	for _, r := range reqs {
		if r.Key() != key {
			continue
		}
		switch r.Operator() {
		case selection.Equals, selection.DoubleEquals, selection.In, selection.Exists:
			return true
		}
	}
	return false
}
