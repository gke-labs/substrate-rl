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
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"

	"go.ate.dev/substrate/cmd/ateworker-gvisor/internal/cdiinject"
	"go.ate.dev/substrate/internal/cdi"
	"go.ate.dev/substrate/internal/hardware"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/sandboxruntimes"
)

const (
	// nvidiaDriverRootEnv overrides defaultNvidiaDriverRoot. The controller
	// forwards its own value onto GPU worker pods.
	nvidiaDriverRootEnv = "ATE_NVIDIA_DRIVER_ROOT"

	// defaultNvidiaDriverRoot is where the GPU device plugin mounts the driver
	// into the pod (GKE's does). It is a convention rather than a contract.
	defaultNvidiaDriverRoot = "/usr/local/nvidia"

	// nvidiaDeviceGlob matches the per-GPU device nodes of the pod. The device
	// plugin can assign any indices: a worker that shares a multi-GPU node may
	// get /dev/nvidia2 and no /dev/nvidia0. The [0-9] excludes the control
	// nodes (/dev/nvidiactl, /dev/nvidia-uvm).
	nvidiaDeviceGlob = "/dev/nvidia[0-9]*"

	// cdiAllDevice is the CDI device that carries every GPU assigned to the
	// pod.
	cdiAllDevice = "all"
)

// nvidiaGPUDeviceName matches the name of a per-GPU device node.
var nvidiaGPUDeviceName = regexp.MustCompile(`^nvidia[0-9]+$`)

// nvidiaControlDevices are the control device nodes every GPU container
// needs. They and the per-GPU nodes are all that gVisor's nvproxy supports: a
// device plugin may put more in the pod (/dev/nvidia-uvm-tools,
// /dev/nvidia-modeset, /dev/nvidia-caps), and those are not passed on.
var nvidiaControlDevices = []string{"/dev/nvidiactl", "/dev/nvidia-uvm"}

// gpuSupport passes the NVIDIA GPUs assigned to the worker pod through to
// actors. A nil *gpuSupport means the worker passes none: no runsc command gets
// --nvproxy and no OCI spec gets a device.
//
// All GPUs of the pod go to every application container of every actor on the
// worker. That only holds up while a worker runs one GPU actor at a time.
//
// The device plugin put the device nodes in the pod and mounted the driver at
// driverRoot. The worker passes on exactly that and runs no other program. The
// edits go through cdiinject, which confines each device path to /dev and
// each mount to the driver root.
type gpuSupport struct {
	// driverRoot is where the device plugin mounted the driver. Mounts may
	// only come from it.
	driverRoot string
	// gpuDevices are the per-GPU device nodes of the pod (/dev/nvidiaN).
	gpuDevices []string
	// statDevice overrides the host stat of a device node. Only tests set it;
	// nil stats the host.
	statDevice func(path string) (major, minor int64, err error)
}

// podGPUDevices returns the per-GPU device nodes that deviceGlob matches, as
// paths under /dev.
func podGPUDevices(deviceGlob string) []string {
	matches, _ := filepath.Glob(deviceGlob)
	var devices []string
	for _, m := range matches {
		if name := filepath.Base(m); nvidiaGPUDeviceName.MatchString(name) {
			devices = append(devices, "/dev/"+name)
		}
	}
	return devices
}

// newGPUSupport returns the worker's GPU support, or nil when the worker passes
// no GPU to actors: the ActorGPUs preview gate is off, or no NVIDIA GPU is
// assigned to the pod. deviceGlob matches the pod's GPU device nodes.
//
// It fails on a GPU worker whose driver root (nvidiaDriverRootEnv) is not an
// absolute path or is the filesystem root. The driver root is the only host
// directory that actors get mounts from, so a bad value must stop the worker
// at startup and not at the first actor.
func newGPUSupport(ctx context.Context, gates *preview.Gates, deviceGlob string) (*gpuSupport, error) {
	devices := podGPUDevices(deviceGlob)
	if !gates.IsEnabled(preview.GateActorGPUs) {
		if len(devices) > 0 {
			slog.InfoContext(ctx, "NVIDIA GPUs are assigned to this worker, but the ActorGPUs preview gate is off; actors get none",
				slog.Any("devices", devices))
		}
		return nil, nil
	}
	if len(devices) == 0 {
		return nil, nil
	}
	driverRoot := defaultNvidiaDriverRoot
	if raw := os.Getenv(nvidiaDriverRootEnv); raw != "" {
		var err error
		if driverRoot, err = hardware.CleanHostDir(raw); err != nil {
			return nil, fmt.Errorf("%s: %w", nvidiaDriverRootEnv, err)
		}
	}
	slog.InfoContext(ctx, "NVIDIA GPUs detected; enabling runsc nvproxy and GPU injection for actors",
		slog.Any("devices", devices), slog.String("driverRoot", driverRoot))
	// The control nodes sit next to the GPU nodes. An actor cannot start
	// without them, so say it once here and not only at each actor start.
	for _, ctl := range nvidiaControlDevices {
		if _, err := os.Stat(filepath.Join(filepath.Dir(deviceGlob), filepath.Base(ctl))); err != nil {
			slog.WarnContext(ctx, "NVIDIA control device node is not in the worker pod; GPU actors will fail to start",
				slog.String("device", ctl), slog.Any("err", err))
		}
	}
	return &gpuSupport{
		driverRoot: driverRoot,
		gpuDevices: devices,
	}, nil
}

// driverLibDir holds the driver libraries.
func (g *gpuSupport) driverLibDir() string { return filepath.Join(g.driverRoot, "lib64") }

// driverBinDir holds the driver programs (nvidia-smi).
func (g *gpuSupport) driverBinDir() string { return filepath.Join(g.driverRoot, "bin") }

// cdiSpec returns the edits for a container, in the form cdiinject takes: the
// device nodes that nvproxy supports, and one read-only mount of the driver
// root at the same path, where images built for such nodes expect it. The
// driver root must hold the driver libraries in lib64.
func (g *gpuSupport) cdiSpec() (*cdi.Spec, error) {
	if fi, err := os.Stat(g.driverLibDir()); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("NVIDIA driver root %q has no lib64 directory: the GPU device plugin must mount the driver there, "+
			"or %s must name where it does", g.driverRoot, nvidiaDriverRootEnv)
	}
	var nodes []cdi.Dev
	for _, path := range append(slices.Clone(nvidiaControlDevices), g.gpuDevices...) {
		nodes = append(nodes, cdi.Dev{Path: path})
	}
	return &cdi.Spec{Devices: []cdi.Device{{
		Name: cdiAllDevice,
		ContainerEdits: cdi.Edits{
			DeviceNodes: nodes,
			Mounts: []cdi.Mount{{
				HostPath:      g.driverRoot,
				ContainerPath: g.driverRoot,
				Options:       []string{"ro", "nosuid", "nodev", "bind"},
			}},
		},
	}}}, nil
}

// checkNoMountAtDriverRoot fails when the container at bundleDir already has
// a mount at the driver root or under it. The driver mount comes after the
// mounts of the template and would hide such a volume without a message.
func (g *gpuSupport) checkNoMountAtDriverRoot(bundleDir string) error {
	data, err := os.ReadFile(filepath.Join(bundleDir, "config.json"))
	if err != nil {
		return fmt.Errorf("while reading the OCI spec: %w", err)
	}
	var spec struct {
		Mounts []struct {
			Destination string `json:"destination"`
		} `json:"mounts"`
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		return fmt.Errorf("while parsing the OCI spec: %w", err)
	}
	for _, m := range spec.Mounts {
		dest := filepath.Clean(m.Destination)
		if rel, err := filepath.Rel(g.driverRoot, dest); err == nil && filepath.IsLocal(rel) {
			return fmt.Errorf("the container mounts %q, which is at or under the NVIDIA driver root %q of a GPU worker; use another mount path", dest, g.driverRoot)
		}
	}
	return nil
}

// injectIntoBundle merges the pod's GPUs into the OCI spec of the application
// container bundle at bundleDir: the device nodes, the driver mount and the
// search paths. cdiinject confines each device path to /dev and each host
// path to the driver root, and fails on one outside.
func (g *gpuSupport) injectIntoBundle(ctx context.Context, bundleDir string) error {
	spec, err := g.cdiSpec()
	if err != nil {
		return err
	}
	if err := g.checkNoMountAtDriverRoot(bundleDir); err != nil {
		return err
	}
	opts := cdiinject.Options{
		Devices:         []string{cdiAllDevice},
		AllowedHostDirs: []string{g.driverRoot},
		// The driver root is mounted at its own path.
		LibraryDirs: []string{g.driverLibDir()},
		// runsc runs nvidia-container-cli when it sees NVIDIA_VISIBLE_DEVICES.
		// The GPU is set up here, so strip it.
		DropEnv:    []string{"NVIDIA_VISIBLE_DEVICES"},
		StatDevice: g.statDevice,
	}
	// The driver tools (nvidia-smi) are in bin of the driver root. They go
	// last on PATH, so they shadow nothing of the image.
	if fi, err := os.Stat(g.driverBinDir()); err == nil && fi.IsDir() {
		opts.PathDirs = []string{g.driverBinDir()}
	}
	return cdiinject.IntoBundle(ctx, bundleDir, spec, opts)
}

// gpuWorkerActorLimit is how many actors a GPU worker hosts at once. Each
// actor gets all GPUs of the pod, and nvproxy does not isolate actors that
// share a GPU from each other, so it is one.
const gpuWorkerActorLimit = 1

// actorLimit returns how many actors the worker hosts at once: configured for
// a worker with no GPU support (a nil g), and at most gpuWorkerActorLimit for
// a GPU worker. Zero stays zero.
func (g *gpuSupport) actorLimit(ctx context.Context, configured int) int {
	if g == nil || configured <= gpuWorkerActorLimit {
		return configured
	}
	slog.InfoContext(ctx, "GPU worker hosts one actor at a time",
		slog.Int("configured", configured), slog.Int("limit", gpuWorkerActorLimit))
	return gpuWorkerActorLimit
}

// runtimeAttributes returns the compatibility attributes that a GPU worker
// adds to its sandbox runtime: the number of GPUs it passes to actors. A
// memory snapshot records them, and restores only on a worker that reports
// the same. The sandbox of a GPU actor runs with nvproxy and its containers
// hold GPU device nodes, so its memory state is of no use on a worker with no
// GPU.
//
// A worker with no GPU support (a nil g) adds none, so its snapshots and the
// snapshots taken before this attribute existed stay restorable as before.
// It follows that a snapshot from a worker with no GPU still matches a GPU
// worker: keep such actors off GPU pools with the worker selector.
func (g *gpuSupport) runtimeAttributes() sandboxruntimes.Attributes {
	if g == nil {
		return nil
	}
	return sandboxruntimes.Attributes{hardware.AttrNvidiaGPUCount: strconv.Itoa(len(g.gpuDevices))}
}
