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

package gpu

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/internal/e2e"
	"go.ate.dev/substrate/internal/resources"
)

const (
	// cudaImageEnv names a CUDA workload image for the CUDA step: the
	// gpu-snapshot-probe of the agent-sandbox gpu-l4-snapshot-sandbox example,
	// or an image with the same HTTP surface, pinned by digest. The image is
	// large and not built from this repository, so the step is opt-in.
	cudaImageEnv = "E2E_GPU_CUDA_IMAGE"

	// cudaPort is where that image serves.
	cudaPort = 8888

	cudaTemplate = "gpu-cuda"

	// cudaRequestTimeout bounds one request to the image. The first request
	// allocates the GPU buffer.
	cudaRequestTimeout = 2 * time.Minute

	// cudaBufferElements is the number of float32 elements in the 256 MiB GPU
	// buffer of the image. Each bump adds 1 to each element.
	cudaBufferElements = 256 * 1024 * 1024 / 4
)

// cudaState mirrors GET /state and POST /bump of the CUDA image.
type cudaState struct {
	BootNonce string `json:"boot_nonce"`
	Counter   int64  `json:"counter"`
	Checksum  string `json:"checksum"`
	GPU       string `json:"gpu"`
	BufferMiB int    `json:"buffer_mib"`
}

// testCUDAWorkload runs a CUDA process in an actor on the fixture's GPU
// worker: it keeps a buffer and a counter in GPU memory, and each bump
// computes on the GPU. nvidia-smi (TestGPUActor) proves the driver control
// path; this proves compute and GPU memory through nvproxy.
//
// The worker must be free when it starts.
func testCUDAWorkload(t *testing.T, ctx context.Context, clients *e2e.Clients, rc *e2e.RouterClient) {
	image := os.Getenv(cudaImageEnv)
	if image == "" {
		t.Skipf("%s is not set", cudaImageEnv)
	}
	base, err := clients.SubstrateAPI.GetActorTemplate(ctx, &ateapi.GetActorTemplateRequest{ActorTemplate: actorTemplateRef(gpuTemplate)})
	if err != nil {
		t.Fatalf("GetActorTemplate %q: %v", gpuTemplate, err)
	}
	if _, err := clients.SubstrateAPI.DeleteActorTemplate(ctx, &ateapi.DeleteActorTemplateRequest{ActorTemplate: actorTemplateRef(cudaTemplate)}); err != nil && status.Code(err) != codes.NotFound {
		t.Fatalf("clearing a leaked ActorTemplate %q: %v", cudaTemplate, err)
	}
	if _, err := clients.SubstrateAPI.CreateActorTemplate(ctx, &ateapi.CreateActorTemplateRequest{
		ActorTemplate: &ateapi.ActorTemplate{
			Metadata:       &ateapi.ResourceMetadata{Atespace: gpuAtespace, Name: cudaTemplate},
			WorkerSelector: base.GetWorkerSelector(),
			Containers: []*ateapi.Container{{
				Name:  "cuda",
				Image: image,
				WakeupProbe: &ateapi.WakeupProbe{
					HttpGet:        &ateapi.HttpGetAction{Path: "/healthz", Port: cudaPort},
					TimeoutSeconds: 300,
				},
			}},
			Resources: &ateapi.ResourceRequirements{Limits: resources.CPUMemory(1000, 3<<30)},
			SnapshotConfig: &ateapi.SnapshotConfig{
				// A memory snapshot of a live CUDA context needs
				// cuda-checkpoint, which the worker does not run yet.
				PreferredFidelity:    ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS,
				GoldenSnapshotConfig: &ateapi.GoldenSnapshotConfig{Mode: ateapi.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_DISABLED},
			},
		},
	}); err != nil {
		t.Fatalf("CreateActorTemplate %q: %v", cudaTemplate, err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_, _ = clients.SubstrateAPI.DeleteActorTemplate(cleanupCtx, &ateapi.DeleteActorTemplateRequest{ActorTemplate: actorTemplateRef(cudaTemplate)})
	})

	const name = "gpu-cuda-actor"
	createActorFromTemplate(t, ctx, clients, name, cudaTemplate)
	if _, err := e2e.ResumeActorAwaitCapacity(t, ctx, clients, &ateapi.ResumeActorRequest{Actor: actorRef(name)}); err != nil {
		t.Fatalf("ResumeActor %q: %v", name, err)
	}

	// The image serves on a port other than the primary one, so each request
	// goes through a CONNECT to that port.
	ref := resources.ActorRef{Atespace: gpuAtespace, Name: name}
	// The timeout keeps a request that hangs in the GPU driver from holding
	// the test to the timeout of the test binary, which runs no cleanup.
	client := &http.Client{Timeout: cudaRequestTimeout, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return rc.Connect(ctx, ref, cudaPort)
		},
	}}
	call := func(method, path string) cudaState {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, "http://actor"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s: status %d, body %q", method, path, resp.StatusCode, body)
		}
		var s cudaState
		if err := json.Unmarshal(body, &s); err != nil {
			t.Fatalf("%s %s: %v in %q", method, path, err, body)
		}
		t.Logf("%s %s: %s", method, path, body)
		return s
	}
	checksum := func(s cudaState) float64 {
		t.Helper()
		f, err := strconv.ParseFloat(s.Checksum, 64)
		if err != nil {
			t.Fatalf("checksum %q: %v", s.Checksum, err)
		}
		return f
	}

	start := call(http.MethodGet, "/state")
	if start.GPU == "" {
		t.Errorf("/state reports no GPU name: %+v", start)
	}
	if start.BootNonce == "" {
		t.Fatalf("/state reports no boot_nonce: %+v", start)
	}
	if start.Counter != 0 {
		t.Errorf("/state counter of a new actor = %d, want 0", start.Counter)
	}
	prev := start
	for i := int64(1); i <= 3; i++ {
		got := call(http.MethodPost, "/bump")
		if got.Counter != i {
			t.Errorf("counter after bump %d = %d, want %d", i, got.Counter, i)
		}
		if got.BootNonce != start.BootNonce {
			t.Errorf("boot_nonce changed on bump %d: %q, want %q", i, got.BootNonce, start.BootNonce)
		}
		// The sum of the buffer grows by one per element. float32 rounding
		// in the buffer makes the growth inexact, so allow 1%.
		if diff := checksum(got) - checksum(prev); diff < cudaBufferElements*0.99 || diff > cudaBufferElements*1.01 {
			t.Errorf("checksum grew by %.0f on bump %d, want about %d", diff, i, cudaBufferElements)
		}
		prev = got
	}
	if end := call(http.MethodGet, "/state"); end != prev {
		t.Errorf("/state after the bumps = %+v, want %+v", end, prev)
	}

	// A suspend at ROOTFS fidelity ends the process and its CUDA context. On
	// resume the process starts again: a new boot_nonce, the counter back at
	// zero, and a GPU that computes.
	suspended, err := clients.SubstrateAPI.SuspendActor(ctx, &ateapi.SuspendActorRequest{Actor: actorRef(name)})
	if err != nil {
		t.Fatalf("SuspendActor %q with a live CUDA context: %v", name, err)
	}
	if snap := latestSnapshot(suspended.GetActor().GetStatus()); snap.GetFidelity() != ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS {
		t.Errorf("snapshot fidelity = %v, want %v", snap.GetFidelity(), ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS)
	}
	if _, err := e2e.ResumeActorAwaitCapacity(t, ctx, clients, &ateapi.ResumeActorRequest{Actor: actorRef(name)}); err != nil {
		t.Fatalf("ResumeActor %q after the suspend: %v", name, err)
	}
	resumed := call(http.MethodGet, "/state")
	if resumed.BootNonce == "" || resumed.BootNonce == start.BootNonce {
		t.Errorf("boot_nonce after a ROOTFS resume = %q, want a new one (before: %q)", resumed.BootNonce, start.BootNonce)
	}
	if resumed.Counter != 0 {
		t.Errorf("counter after a ROOTFS resume = %d, want 0", resumed.Counter)
	}
	if resumed.GPU != start.GPU {
		t.Errorf("GPU after the resume = %q, want %q", resumed.GPU, start.GPU)
	}
	if got := call(http.MethodPost, "/bump"); got.Counter != 1 {
		t.Errorf("counter after a bump on the resumed actor = %d, want 1", got.Counter)
	} else if diff := checksum(got) - checksum(resumed); diff < cudaBufferElements*0.99 || diff > cudaBufferElements*1.01 {
		t.Errorf("checksum grew by %.0f on the resumed actor, want about %d", diff, cudaBufferElements)
	}
}

func actorTemplateRef(name string) *ateapi.ObjectRef {
	return &ateapi.ObjectRef{Atespace: gpuAtespace, Name: name}
}
