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

package steps

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"
)

// atelet must run on each node that hosts a worker pod. The DaemonSet thus
// tolerates the taints of the node pools that WorkerPools are sent to: one
// per sandbox class, GKE ComputeClass nodes, and GPU nodes, which managed
// Kubernetes taints with nvidia.com/gpu so that only GPU pods run there.
func TestAteletToleratesWorkerNodeTaints(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repoRoot(t), "manifests", "ate-install", "atelet.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var tolerations []corev1.Toleration
	for _, doc := range bytes.Split(data, []byte("\n---")) {
		var ds appsv1.DaemonSet
		if err := yaml.Unmarshal(doc, &ds); err != nil || ds.Kind != "DaemonSet" || ds.Name != "atelet" {
			continue
		}
		tolerations = ds.Spec.Template.Spec.Tolerations
	}
	if tolerations == nil {
		t.Fatal("no tolerations on the atelet DaemonSet in atelet.yaml")
	}
	for _, key := range []string{"ate.dev/sandboxClass", "cloud.google.com/compute-class", "nvidia.com/gpu"} {
		var found bool
		for _, tol := range tolerations {
			if tol.Key != key {
				continue
			}
			found = true
			// Exists covers each value of the taint, and NoSchedule is the
			// effect these taints carry.
			if tol.Operator != corev1.TolerationOpExists || tol.Effect != corev1.TaintEffectNoSchedule {
				t.Errorf("toleration for %s = %+v, want operator Exists and effect NoSchedule", key, tol)
			}
		}
		if !found {
			t.Errorf("atelet does not tolerate the %s taint; tolerations: %+v", key, tolerations)
		}
	}
}
