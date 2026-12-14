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

// Package gpu is the e2e suite for NVIDIA GPU passthrough to gVisor actors
// (the ActorGPUs preview gate).
//
// TestWorkerPoolGPUAdmission runs on any cluster. The other tests need the
// gate on in the install and a node with an allocatable nvidia.com/gpu. They
// skip without one of those, or fail when E2E_GPU_REQUIRED=true so that a
// lane meant to cover GPUs cannot pass by skipping.
package gpu

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/internal/e2e"
	"go.ate.dev/substrate/internal/hardware"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/resources"
)

const (
	// gpuRequiredEnv turns a skip for a missing gate or GPU node into a
	// failure.
	gpuRequiredEnv = "E2E_GPU_REQUIRED"

	gpuTemplate = "gpuprobe"

	// driverLibDir and driverBinDir are where the device plugin mounts the
	// driver into the worker pod, and thus into the actor.
	driverLibDir = "/usr/local/nvidia/lib64"
	driverBinDir = "/usr/local/nvidia/bin"
)

// gpuAtespace is the atespace of the fixture, and the namespace of its pool.
// It must agree with gpuprobe-template.yaml.tmpl.
const gpuAtespace = "ate-e2e-gpuprobe-gpu"

// gpuDeviceName matches the name of a per-GPU device node.
var gpuDeviceName = regexp.MustCompile(`^/dev/nvidia[0-9]+$`)

// gpuInfo is one GPU as nvidia-smi reports it.
type gpuInfo struct {
	Name           string `json:"name"`
	DriverVersion  string `json:"driver_version"`
	MemoryTotalMiB string `json:"memory_total_mib"`
}

// report mirrors the /gpu endpoint of the gpuprobe fixture.
type report struct {
	BootID  string `json:"boot_id"`
	Devices []struct {
		Path  string `json:"path"`
		Char  bool   `json:"char"`
		Major uint32 `json:"major"`
		Minor uint32 `json:"minor"`
	} `json:"devices"`
	Env        map[string]string `json:"env"`
	DriverRoot struct {
		LibDir   string `json:"lib_dir"`
		Writable bool   `json:"writable"`
	} `json:"driver_root"`
	SMI struct {
		Path     string    `json:"path"`
		ExitCode int       `json:"exit_code"`
		GPUs     []gpuInfo `json:"gpus"`
		Output   string    `json:"output"`
		Error    string    `json:"error"`
	} `json:"nvidia_smi"`
}

// requireGPUCluster skips the test unless the cluster under test can run a
// GPU actor: the gVisor lane, the ActorGPUs gate on, and a node with an
// allocatable NVIDIA GPU. With E2E_GPU_REQUIRED=true it fails instead.
func requireGPUCluster(t *testing.T, ctx context.Context, clients *e2e.Clients) {
	t.Helper()
	missing := func(format string, args ...any) {
		t.Helper()
		if os.Getenv(gpuRequiredEnv) == "true" {
			t.Fatalf(format+" ("+gpuRequiredEnv+"=true)", args...)
		}
		t.Skipf(format, args...)
	}
	if e2e.IsMicroVM() {
		missing("GPUs are passed to gVisor actors only, and this is the microVM lane")
	}
	if !e2e.PreviewEnabled(preview.GateActorGPUs) {
		missing("preview gate %q is not enabled (pass --preview)", preview.GateActorGPUs)
	}
	nodes, err := clients.K8s.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatalf("listing nodes: %v", err)
	}
	for _, n := range nodes.Items {
		if q, ok := n.Status.Allocatable[gpuResource]; ok && !q.IsZero() {
			t.Logf("GPU node: %s (%s %s)", n.Name, gpuResource, q.String())
			return
		}
	}
	missing("no node has an allocatable %s", gpuResource)
}

// TestGPUActor runs the gpuprobe fixture on a GPU WorkerPool of one worker
// and checks, from inside the actor and through the Substrate API:
//
//   - what the actor gets: the device nodes nvproxy supports and no other,
//     the driver mounted read-only, the library and program paths, and a
//     working nvidia-smi;
//   - that a GPU worker hosts one actor at a time;
//   - that the GPU still works after a suspend and a resume;
//   - that a suspended actor frees the GPU for the next one;
//   - with E2E_GPU_CUDA_IMAGE set, that a CUDA process computes on the GPU.
//
// The steps share one pool and run in order: each depends on the state the
// one before left.
func TestGPUActor(t *testing.T) {
	ctx := t.Context()
	clients := e2e.GetClients()
	requireGPUCluster(t, ctx, clients)
	if _, err := e2e.CheckEnv("KO_DOCKER_REPO"); err != nil {
		t.Fatalf("CheckEnv failed: %v", err)
	}

	atespace, _ := e2e.DeploySubstrateFixture(t, ctx, clients, e2e.SubstrateFixtureManifests{
		Pool:     "internal/e2e/fixtures/gpuprobe/gpuprobe.yaml.tmpl",
		Template: "internal/e2e/fixtures/gpuprobe/gpuprobe-template.yaml.tmpl",
	}, "gpu", nil, e2e.WithGoldenSnapshotDisabled())
	if atespace != gpuAtespace {
		t.Fatalf("fixture atespace = %q, want %q", atespace, gpuAtespace)
	}

	rc, err := e2e.NewRouterClient(t, ctx)
	if err != nil {
		t.Fatalf("NewRouterClient: %v", err)
	}
	defer rc.Close()

	const first, second = "gpu-actor-1", "gpu-actor-2"
	createActor(t, ctx, clients, first)
	createActor(t, ctx, clients, second)

	// The worker of a new pool can take a while to register: a GPU node pulls
	// the worker image and stages the sandbox assets first.
	resumeWhenWorkerReady(t, ctx, clients, first)

	parent := t
	var before report
	if !t.Run("actor sees the GPU", func(t *testing.T) {
		before = getReport(t, ctx, rc, first)
		assertGPUReport(t, before)
	}) {
		t.FailNow()
	}

	t.Run("worker hosts one actor", func(t *testing.T) {
		actor, err := clients.SubstrateAPI.GetActor(ctx, &ateapi.GetActorRequest{Actor: actorRef(first)})
		if err != nil {
			t.Fatalf("GetActor %q: %v", first, err)
		}
		workerRef := actor.GetStatus().GetWorkerAssignment().GetWorker()
		worker, err := clients.SubstrateAPI.GetWorker(ctx, &ateapi.GetWorkerRequest{Worker: workerRef})
		if err != nil {
			t.Fatalf("GetWorker %v: %v", workerRef, err)
		}
		if got := worker.GetStatus().GetCapacity().GetActors(); got != 1 {
			t.Errorf("GPU worker capacity actors = %d, want 1", got)
		}
		// The pool has one worker and it is full, so the second actor has
		// nowhere to go.
		_, err = e2e.RetryAborted(t, ctx, clients.SubstrateAPI.ResumeActor, &ateapi.ResumeActorRequest{Actor: actorRef(second)})
		if status.Code(err) != codes.ResourceExhausted {
			t.Errorf("ResumeActor of a second actor on the GPU worker = %v, want ResourceExhausted", err)
		}
		// The first actor is not disturbed.
		if got := getReport(t, ctx, rc, first); got.BootID != before.BootID {
			t.Errorf("first actor boot_id = %q after the refused resume, want %q", got.BootID, before.BootID)
		}
	})

	t.Run("GPU works after suspend and resume", func(t *testing.T) {
		needsEarlierSteps(t, parent)
		suspended, err := clients.SubstrateAPI.SuspendActor(ctx, &ateapi.SuspendActorRequest{Actor: actorRef(first)})
		if err != nil {
			t.Fatalf("SuspendActor %q: %v", first, err)
		}
		if got := suspended.GetActor().GetStatus().GetState(); got != ateapi.ActorState_ACTOR_STATE_SUSPENDED {
			t.Fatalf("SuspendActor %q: state %v, want %v", first, got, ateapi.ActorState_ACTOR_STATE_SUSPENDED)
		}
		snapshot := latestSnapshot(suspended.GetActor().GetStatus())
		if snapshot == nil {
			t.Fatalf("suspended actor %q has no snapshot at its latest generation: %v", first, suspended.GetActor().GetStatus().GetSnapshots())
		}
		fidelity := snapshot.GetFidelity()
		t.Logf("snapshot fidelity: %v", fidelity)
		// The snapshot records the GPU count of the worker, so that it
		// restores only on a worker with the same count.
		var gpuCount string
		for _, a := range snapshot.GetSandboxRuntime().GetVersion().GetAttributes() {
			if a.GetKey() == hardware.AttrNvidiaGPUCount {
				gpuCount = a.GetValue()
			}
		}
		if want := strconv.Itoa(len(before.SMI.GPUs)); gpuCount != want {
			t.Errorf("snapshot %s = %q, want %q; attributes: %v", hardware.AttrNvidiaGPUCount, gpuCount, want,
				snapshot.GetSandboxRuntime().GetVersion().GetAttributes())
		}

		if _, err := e2e.ResumeActorAwaitCapacity(t, ctx, clients, &ateapi.ResumeActorRequest{Actor: actorRef(first)}); err != nil {
			t.Fatalf("ResumeActor %q after suspend: %v", first, err)
		}
		after := getReport(t, ctx, rc, first)
		assertGPUReport(t, after)
		// The probe holds no CUDA context, so a memory snapshot is possible
		// and the process survives. That is the path that runs
		// `runsc restore --nvproxy`.
		if fidelity == ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY && after.BootID != before.BootID {
			t.Errorf("boot_id after a memory restore = %q, want %q: the actor cold-booted", after.BootID, before.BootID)
		}
		if !slices.Equal(after.SMI.GPUs, before.SMI.GPUs) {
			t.Errorf("GPUs after resume = %+v, want %+v", after.SMI.GPUs, before.SMI.GPUs)
		}
	})

	t.Run("suspended actor frees the GPU", func(t *testing.T) {
		needsEarlierSteps(t, parent)
		if _, err := clients.SubstrateAPI.SuspendActor(ctx, &ateapi.SuspendActorRequest{Actor: actorRef(first)}); err != nil {
			t.Fatalf("SuspendActor %q: %v", first, err)
		}
		if _, err := e2e.ResumeActorAwaitCapacity(t, ctx, clients, &ateapi.ResumeActorRequest{Actor: actorRef(second)}); err != nil {
			t.Fatalf("ResumeActor %q after %q was suspended: %v", second, first, err)
		}
		got := getReport(t, ctx, rc, second)
		assertGPUReport(t, got)
		if got.BootID == before.BootID {
			t.Errorf("second actor has the boot_id of the first (%q)", got.BootID)
		}
	})

	t.Run("CUDA workload computes on the GPU", func(t *testing.T) {
		needsEarlierSteps(t, parent)
		if _, err := clients.SubstrateAPI.SuspendActor(ctx, &ateapi.SuspendActorRequest{Actor: actorRef(second)}); err != nil {
			t.Fatalf("SuspendActor %q: %v", second, err)
		}
		testCUDAWorkload(t, ctx, clients, rc)
	})
}

// latestSnapshot returns the snapshot of the newest generation of the actor,
// or nil.
func latestSnapshot(st *ateapi.ActorStatus) *ateapi.Snapshot {
	for _, snap := range st.GetSnapshots() {
		if snap.GetGeneration() == st.GetLastAssignedGeneration() {
			return snap
		}
	}
	return nil
}

// needsEarlierSteps skips a step when a step before it failed: the steps
// share state, and a failure that follows from an earlier one hides it.
func needsEarlierSteps(t *testing.T, parent *testing.T) {
	t.Helper()
	if parent.Failed() {
		t.Skip("an earlier step failed")
	}
}

// assertGPUReport checks what an actor on a GPU worker must see.
func assertGPUReport(t *testing.T, r report) {
	t.Helper()

	// Devices: /dev/nvidiactl, /dev/nvidia-uvm and one or more /dev/nvidiaN,
	// each a character device. Other NVIDIA nodes of the pod
	// (nvidia-uvm-tools, nvidia-modeset) are not passed on.
	var gpus int
	seen := map[string]bool{}
	for _, d := range r.Devices {
		seen[d.Path] = true
		if !d.Char {
			t.Errorf("%s is not a character device", d.Path)
		}
		switch {
		case d.Path == "/dev/nvidiactl", d.Path == "/dev/nvidia-uvm":
		case gpuDeviceName.MatchString(d.Path):
			gpus++
		default:
			t.Errorf("actor has device %s, which nvproxy does not support", d.Path)
		}
	}
	for _, want := range []string{"/dev/nvidiactl", "/dev/nvidia-uvm"} {
		if !seen[want] {
			t.Errorf("actor lacks device %s; devices: %+v", want, r.Devices)
		}
	}
	if gpus == 0 {
		t.Errorf("actor has no /dev/nvidiaN device; devices: %+v", r.Devices)
	}

	// Environment: the driver libraries first on LD_LIBRARY_PATH, the driver
	// programs last on PATH, and no NVIDIA_VISIBLE_DEVICES although the
	// template sets it.
	if got := r.Env["LD_LIBRARY_PATH"]; strings.Split(got, ":")[0] != driverLibDir {
		t.Errorf("LD_LIBRARY_PATH = %q, want %s first", got, driverLibDir)
	}
	path := strings.Split(r.Env["PATH"], ":")
	if path[len(path)-1] != driverBinDir {
		t.Errorf("PATH = %q, want %s last", r.Env["PATH"], driverBinDir)
	}
	if v, ok := r.Env["NVIDIA_VISIBLE_DEVICES"]; ok {
		t.Errorf("NVIDIA_VISIBLE_DEVICES = %q, want it removed", v)
	}

	// Driver mount: present and read-only.
	if r.DriverRoot.LibDir != driverLibDir {
		t.Errorf("driver libraries found in %q, want %s", r.DriverRoot.LibDir, driverLibDir)
	}
	if r.DriverRoot.Writable {
		t.Errorf("the actor can write to %s; the driver mount must be read-only", r.DriverRoot.LibDir)
	}

	// nvidia-smi, run by name, talks to the driver through nvproxy.
	if r.SMI.ExitCode != 0 || r.SMI.Error != "" {
		t.Fatalf("nvidia-smi: exit code %d, error %q, output %q", r.SMI.ExitCode, r.SMI.Error, r.SMI.Output)
	}
	if want := driverBinDir + "/nvidia-smi"; r.SMI.Path != want {
		t.Errorf("nvidia-smi resolves to %q, want %q", r.SMI.Path, want)
	}
	if len(r.SMI.GPUs) != gpus {
		t.Errorf("nvidia-smi reports %d GPUs, want %d (one per /dev/nvidiaN): %q", len(r.SMI.GPUs), gpus, r.SMI.Output)
	}
	for i, g := range r.SMI.GPUs {
		if g.Name == "" || g.DriverVersion == "" || g.MemoryTotalMiB == "" || g.MemoryTotalMiB == "0" {
			t.Errorf("nvidia-smi GPU %d = %+v, want a name, a driver version and memory", i, g)
		}
	}
}

func actorRef(name string) *ateapi.ObjectRef {
	return &ateapi.ObjectRef{Atespace: gpuAtespace, Name: name}
}

// createActor creates a suspended actor from the fixture template and removes
// it when the test ends.
func createActor(t *testing.T, ctx context.Context, clients *e2e.Clients, name string) {
	t.Helper()
	createActorFromTemplate(t, ctx, clients, name, gpuTemplate)
}

func createActorFromTemplate(t *testing.T, ctx context.Context, clients *e2e.Clients, name, template string) {
	t.Helper()
	if _, err := clients.SubstrateAPI.CreateActor(ctx, &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
		Metadata:      &ateapi.ResourceMetadata{Atespace: gpuAtespace, Name: name},
		ActorTemplate: &ateapi.ObjectRef{Atespace: gpuAtespace, Name: template},
	}}); err != nil {
		t.Fatalf("CreateActor %q: %v", name, err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		// DeleteActor requires the actor to be suspended.
		_, _ = clients.SubstrateAPI.SuspendActor(cleanupCtx, &ateapi.SuspendActorRequest{Actor: actorRef(name)})
		_, _ = clients.SubstrateAPI.DeleteActor(cleanupCtx, &ateapi.DeleteActorRequest{Actor: actorRef(name)})
	})
}

// resumeWhenWorkerReady resumes the actor, waiting for the worker of the new
// pool to register. Until then the control plane has no worker for the actor.
func resumeWhenWorkerReady(t *testing.T, ctx context.Context, clients *e2e.Clients, name string) {
	t.Helper()
	deadline := time.Now().Add(workerReadyTimeout(t))
	for {
		_, err := e2e.ResumeActorAwaitCapacity(t, ctx, clients, &ateapi.ResumeActorRequest{Actor: actorRef(name)})
		if err == nil {
			return
		}
		// ResourceExhausted is "no worker yet". FailedPrecondition is not
		// retried: it means the actor does not fit or has crashed, and
		// neither changes with time.
		if c := status.Code(err); (c != codes.ResourceExhausted && c != codes.Unavailable) || time.Now().After(deadline) {
			t.Fatalf("ResumeActor %q: %v", name, err)
		}
		t.Logf("ResumeActor %q: %v; waiting for the GPU worker", name, err)
		select {
		case <-ctx.Done():
			t.Fatalf("ResumeActor %q: %v", name, ctx.Err())
		case <-time.After(5 * time.Second):
		}
	}
}

// workerReadyTimeout is how long to wait for the GPU worker to take its first
// actor. E2E_GPU_WORKER_READY_TIMEOUT overrides the default.
func workerReadyTimeout(t *testing.T) time.Duration {
	t.Helper()
	if v := os.Getenv("E2E_GPU_WORKER_READY_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			t.Fatalf("invalid E2E_GPU_WORKER_READY_TIMEOUT %q: %v", v, err)
		}
		return d
	}
	return 10 * time.Minute
}

func getReport(t *testing.T, ctx context.Context, rc *e2e.RouterClient, name string) report {
	t.Helper()
	resp, err := rc.Get(ctx, resources.ActorRef{Atespace: gpuAtespace, Name: name}, "/gpu")
	if err != nil {
		t.Fatalf("GET /gpu for %q: %v", name, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("GET /gpu for %q: reading the body: %v", name, err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /gpu for %q: status %d, body %q", name, resp.StatusCode, body)
	}
	var out report
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("GET /gpu for %q: %v in %q", name, err, body)
	}
	t.Logf("%s /gpu: %s", name, strings.TrimSpace(string(body)))
	return out
}
