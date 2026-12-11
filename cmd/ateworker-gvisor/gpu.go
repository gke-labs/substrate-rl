//go:build linux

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
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"

	"go.ate.dev/substrate/cmd/ateworker-gvisor/internal/cdiinject"
	"go.ate.dev/substrate/internal/cdi"
	"go.ate.dev/substrate/internal/preview"
)

const (
	// nvidiaToolkitDir is where the controller mounts the host's NVIDIA
	// container toolkit (nvidia-ctk, nvidia-cdi-hook) into a GPU worker pod,
	// read-only, so the binaries match the toolkit and driver of the node. It
	// must match nvidiaToolkitContainerPath in atecontroller.
	nvidiaToolkitDir = "/opt/nvidia-toolkit"

	// nvidiaDriverRootEnv overrides defaultNvidiaDriverRoot. The controller
	// forwards its own value onto GPU worker pods.
	nvidiaDriverRootEnv = "ATE_NVIDIA_DRIVER_ROOT"

	// defaultNvidiaDriverRoot is where the GPU device plugin mounts the driver
	// into the pod. It is a convention rather than a contract.
	defaultNvidiaDriverRoot = "/usr/local/nvidia"

	// nvidiaDeviceGlob matches the per-GPU device nodes of the pod. The device
	// plugin can assign any indices: a worker that shares a multi-GPU node may
	// get /dev/nvidia2 and no /dev/nvidia0. The [0-9] excludes the control
	// nodes (/dev/nvidiactl, /dev/nvidia-uvm).
	nvidiaDeviceGlob = "/dev/nvidia[0-9]*"

	// cdiSpecDir is where the worker writes the CDI spec it generates.
	cdiSpecDir = "/run/ate-cdi"

	// cdiSpecFile is the generated CDI spec, in cdiSpecDir.
	cdiSpecFile = "nvidia.json"

	// cdiAllDevice is the CDI device that carries every GPU assigned to the
	// pod. nvidia-ctk repeats the same nodes in per-index and per-UUID devices,
	// so only one of them may be applied.
	cdiAllDevice = "all"
)

// allowedCDIHooks is the set of CDI createContainer hooks an actor container
// runs. It is an allowlist because the toolkit is the node's: a newer one can
// emit hooks that nobody has reviewed against the worker's unprivileged
// posture. update-ldcache is absent deliberately: its ldconfig needs a private
// /proc mount, which the pod's masked /proc rejects, so cdiinject stages the
// SONAME symlinks that hook would create.
var allowedCDIHooks = map[string]bool{
	"create-symlinks":    true,
	"enable-cuda-compat": true,
}

// gpuSupport passes the NVIDIA GPUs assigned to the worker pod through to
// actors. A nil *gpuSupport means the worker passes none: no runsc command gets
// --nvproxy and no OCI spec gets a device.
//
// All GPUs of the pod go to every application container of every actor on the
// worker. That only holds up while a worker runs one GPU actor at a time.
type gpuSupport struct {
	// toolkitDir holds nvidia-ctk and nvidia-cdi-hook.
	toolkitDir string
	// driverRoot is where the device plugin mounted the driver. CDI mounts may
	// only come from under it.
	driverRoot string
	// specDir is where the generated CDI spec is written.
	specDir string
	// statDevice overrides the host stat of a device node. Only tests set it;
	// nil stats the host.
	statDevice func(path string) (major, minor int64, err error)

	// mu guards spec.
	mu sync.Mutex
	// spec is the generated CDI spec. Nil until the first actor needs it.
	spec *cdi.Spec
}

// newGPUSupport returns the worker's GPU support, or nil when the worker passes
// no GPU to actors: the ActorGPUs preview gate is off, or no NVIDIA GPU is
// assigned to the pod. deviceGlob matches the pod's GPU device nodes.
func newGPUSupport(ctx context.Context, gates *preview.Gates, deviceGlob string) *gpuSupport {
	devices, _ := filepath.Glob(deviceGlob)
	if !gates.IsEnabled(preview.GateActorGPUs) {
		if len(devices) > 0 {
			slog.InfoContext(ctx, "NVIDIA GPUs are assigned to this worker, but the ActorGPUs preview gate is off; actors get none",
				slog.Any("devices", devices))
		}
		return nil
	}
	if len(devices) == 0 {
		return nil
	}
	slog.InfoContext(ctx, "NVIDIA GPUs detected; enabling runsc nvproxy and GPU injection for actors",
		slog.Any("devices", devices))
	return &gpuSupport{
		toolkitDir: nvidiaToolkitDir,
		driverRoot: cmp.Or(os.Getenv(nvidiaDriverRootEnv), defaultNvidiaDriverRoot),
		specDir:    cdiSpecDir,
	}
}

// driverLibDir holds the driver libraries. nvidia-ctk cannot enumerate the
// GPUs without libnvidia-ml.so.1 from it.
func (g *gpuSupport) driverLibDir() string { return filepath.Join(g.driverRoot, "lib64") }

// driverBinDir holds the driver binaries (nvidia-smi), which nvidia-ctk finds
// through PATH.
func (g *gpuSupport) driverBinDir() string { return filepath.Join(g.driverRoot, "bin") }

// toolkitBinary resolves a toolkit command to an executable path. It prefers
// the unwrapped ".real" binary that the NVIDIA toolkit ships, because the
// plain name is often a /bin/sh wrapper.
func (g *gpuSupport) toolkitBinary(name string) string {
	if real := filepath.Join(g.toolkitDir, name+".real"); fileExists(real) {
		return real
	}
	return filepath.Join(g.toolkitDir, name)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// generateCDISpec runs the node's nvidia-ctk to write a CDI spec for the GPUs
// assigned to this pod, and returns the parsed spec.
func (g *gpuSupport) generateCDISpec(ctx context.Context) (*cdi.Spec, error) {
	if err := os.MkdirAll(g.specDir, 0o755); err != nil {
		return nil, fmt.Errorf("while creating the CDI spec directory %q: %w", g.specDir, err)
	}
	specPath := filepath.Join(g.specDir, cdiSpecFile)
	// No --nvidia-cdi-hook-path: cdiinject replaces the hook path of the spec
	// with the toolkit binary.
	cmd := exec.CommandContext(ctx, g.toolkitBinary("nvidia-ctk"),
		"cdi", "generate",
		"--format=json",
		"--library-search-path="+g.driverLibDir(),
		"--output="+specPath,
	)
	cmd.Env = append(os.Environ(), "PATH="+g.driverBinDir()+":"+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("while running `nvidia-ctk cdi generate`: %w: %s", err, out)
	}
	data, err := os.ReadFile(specPath)
	if err != nil {
		return nil, fmt.Errorf("while reading the generated CDI spec: %w", err)
	}
	return cdi.Parse(data)
}

// cdiSpec returns the pod's CDI spec, generating it on first use. A failure is
// not remembered: the next actor retries, so a transient error does not cost
// the worker its GPUs for the life of the pod.
func (g *gpuSupport) cdiSpec(ctx context.Context) (*cdi.Spec, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.spec != nil {
		return g.spec, nil
	}
	spec, err := g.generateCDISpec(ctx)
	if err != nil {
		return nil, err
	}
	g.spec = spec
	return spec, nil
}

// injectIntoBundle merges the pod's GPUs into the OCI spec of the application
// container bundle at bundleDir: device nodes, driver mounts, env and the
// allowlisted hooks. cdiinject confines each host path of the CDI spec to the
// driver root and fails on one outside it.
func (g *gpuSupport) injectIntoBundle(ctx context.Context, bundleDir string) error {
	spec, err := g.cdiSpec(ctx)
	if err != nil {
		return err
	}
	return cdiinject.IntoBundle(ctx, bundleDir, spec, cdiinject.Options{
		Devices:         []string{cdiAllDevice},
		AllowedHooks:    allowedCDIHooks,
		HookBinary:      g.toolkitBinary("nvidia-cdi-hook"),
		AllowedHostDirs: []string{g.driverRoot},
		LibraryDirs:     []string{g.driverLibDir()},
		// runsc runs nvidia-container-cli when it sees NVIDIA_VISIBLE_DEVICES.
		// The GPU is set up through CDI here, so strip it.
		DropEnv:    []string{"NVIDIA_VISIBLE_DEVICES"},
		StatDevice: g.statDevice,
	})
}
