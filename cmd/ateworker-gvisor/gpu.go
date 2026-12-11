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
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"go.ate.dev/substrate/cmd/ateworker-gvisor/internal/cdiinject"
	"go.ate.dev/substrate/internal/cdi"
	"go.ate.dev/substrate/internal/hardware"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/sandboxruntimes"
)

const (
	// nvidiaToolkitDir is where the controller mounts the host's NVIDIA
	// container toolkit (nvidia-ctk, nvidia-cdi-hook) into a GPU worker pod,
	// read-only, when it is configured with the toolkit's host path. It must
	// match nvidiaToolkitContainerPath in atecontroller. Without the toolkit
	// the worker uses the driver root alone.
	nvidiaToolkitDir = "/opt/nvidia-toolkit"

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

	// cdiSpecDir is where the worker writes the CDI spec it generates.
	cdiSpecDir = "/run/ate-cdi"

	// cdiSpecFile is the generated CDI spec, in cdiSpecDir.
	cdiSpecFile = "nvidia.json"

	// cdiAllDevice is the CDI device that carries every GPU assigned to the
	// pod. nvidia-ctk repeats the same nodes in per-index and per-UUID devices,
	// so only one of them may be applied.
	cdiAllDevice = "all"
)

// nvidiaGPUDeviceName matches the name of a per-GPU device node.
var nvidiaGPUDeviceName = regexp.MustCompile(`^nvidia[0-9]+$`)

// nvproxyDevicePath matches the device nodes that gVisor's nvproxy supports.
var nvproxyDevicePath = regexp.MustCompile(`^/dev/(nvidiactl|nvidia-uvm|nvidia[0-9]+)$`)

// sharedLibraryName matches the file name of a shared library, with or without
// a version suffix.
var sharedLibraryName = regexp.MustCompile(`\.so(\.[0-9A-Za-z_.-]+)?$`)

// nvidiaControlDevices are the control device nodes every GPU container
// needs. They and the per-GPU nodes are all that gVisor's nvproxy supports: a
// device plugin may put more in the pod (/dev/nvidia-uvm-tools,
// /dev/nvidia-modeset, /dev/nvidia-caps), and those are not passed on.
var nvidiaControlDevices = []string{"/dev/nvidiactl", "/dev/nvidia-uvm"}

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
//
// The edits to a container come from one of two sources, chosen on first use:
//
//   - Driver root, the default. The device plugin put the device nodes in the
//     pod and mounted the driver at driverRoot. The worker passes on exactly
//     that and runs no other program.
//   - Toolkit, when nvidia-ctk exists in toolkitDir. The worker runs it to
//     generate a CDI spec, for clusters whose device plugin mounts no driver
//     root.
//
// Both go through cdiinject with the same confinement: the device nodes are
// the ones nvproxy supports, and each mount comes from the driver root. The
// toolkit mode thus also needs the driver under driverRoot in the pod.
type gpuSupport struct {
	// toolkitDir holds nvidia-ctk and nvidia-cdi-hook, when the pod has them.
	toolkitDir string
	// driverRoot is where the device plugin mounted the driver. CDI mounts may
	// only come from it.
	driverRoot string
	// specDir is where the CDI spec that nvidia-ctk generates is written.
	specDir string
	// gpuDevices are the per-GPU device nodes of the pod (/dev/nvidiaN).
	gpuDevices []string
	// statDevice overrides the host stat of a device node. Only tests set it;
	// nil stats the host.
	statDevice func(path string) (major, minor int64, err error)

	// mu guards spec and toolkit.
	mu sync.Mutex
	// spec is the CDI spec of the pod's GPUs. Nil until the first actor needs
	// it.
	spec *cdi.Spec
	// toolkit is set when spec came from nvidia-ctk.
	toolkit bool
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
		slog.Any("devices", devices))
	return &gpuSupport{
		toolkitDir: nvidiaToolkitDir,
		driverRoot: driverRoot,
		specDir:    cdiSpecDir,
		gpuDevices: devices,
	}, nil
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
	spec, err := cdi.Parse(data)
	if err != nil {
		return nil, err
	}
	if dropped := keepNvproxyDevices(spec); len(dropped) > 0 {
		slog.InfoContext(ctx, "Dropped the device nodes of the CDI spec that nvproxy does not support",
			slog.Any("devices", dropped))
	}
	return spec, nil
}

// keepNvproxyDevices removes from spec each device node that nvproxy does not
// support, and returns the removed paths. nvidia-ctk lists what the node has
// (/dev/nvidia-uvm-tools, /dev/nvidia-modeset, /dev/nvidia-caps); the driver
// root mode passes none of those, and the two modes must give an actor the
// same devices.
func keepNvproxyDevices(spec *cdi.Spec) []string {
	var dropped []string
	keep := func(nodes []cdi.Dev) []cdi.Dev {
		return slices.DeleteFunc(nodes, func(d cdi.Dev) bool {
			if nvproxyDevicePath.MatchString(d.Path) {
				return false
			}
			if !slices.Contains(dropped, d.Path) {
				dropped = append(dropped, d.Path)
			}
			return true
		})
	}
	spec.ContainerEdits.DeviceNodes = keep(spec.ContainerEdits.DeviceNodes)
	for i := range spec.Devices {
		spec.Devices[i].ContainerEdits.DeviceNodes = keep(spec.Devices[i].ContainerEdits.DeviceNodes)
	}
	return dropped
}

// containerDriverDirs returns the directories of the container that hold the
// driver libraries and the driver programs, from the mounts of a toolkit CDI
// spec. nvidia-ctk chooses the container path of each file, and it can differ
// from the host path, so the directories of the driver root in the pod are
// not the ones to put on the search paths of the container. A library is a
// mount with a shared library name. A program is a mount of a file from bin
// of the driver root.
func (g *gpuSupport) containerDriverDirs(mounts []cdi.Mount) (libDirs, binDirs []string) {
	binPrefix := g.driverBinDir() + string(filepath.Separator)
	for _, m := range mounts {
		dir := filepath.Dir(m.ContainerPath)
		switch {
		case !filepath.IsAbs(m.ContainerPath):
		case sharedLibraryName.MatchString(filepath.Base(m.ContainerPath)):
			if !slices.Contains(libDirs, dir) {
				libDirs = append(libDirs, dir)
			}
		case strings.HasPrefix(m.HostPath, binPrefix):
			if !slices.Contains(binDirs, dir) {
				binDirs = append(binDirs, dir)
			}
		}
	}
	return libDirs, binDirs
}

// driverRootCDISpec returns the CDI spec for a pod whose device plugin mounted
// the driver at the driver root: the device nodes that nvproxy supports, and
// one read-only mount of the driver root at the same path, where images built
// for such nodes expect it. It runs no program. The driver root must hold the
// driver libraries in lib64.
func (g *gpuSupport) driverRootCDISpec() (*cdi.Spec, error) {
	if fi, err := os.Stat(g.driverLibDir()); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("NVIDIA driver root %q has no lib64 directory: the GPU device plugin must mount the driver there, "+
			"or %s must name where it does, or the NVIDIA container toolkit must be mounted at %s", g.driverRoot, nvidiaDriverRootEnv, g.toolkitDir)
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

// cdiSpec returns the pod's CDI spec and whether it came from nvidia-ctk,
// making it on first use. A failure is not remembered: the next actor
// retries, so a transient error does not cost the worker its GPUs for the life
// of the pod.
func (g *gpuSupport) cdiSpec(ctx context.Context) (*cdi.Spec, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.spec != nil {
		return g.spec, g.toolkit, nil
	}
	ctk := g.toolkitBinary("nvidia-ctk")
	toolkit := fileExists(ctk)
	var spec *cdi.Spec
	var err error
	if toolkit {
		spec, err = g.generateCDISpec(ctx)
	} else {
		spec, err = g.driverRootCDISpec()
	}
	if err != nil {
		return nil, false, err
	}
	if toolkit {
		slog.InfoContext(ctx, "GPU injection uses the CDI spec from the NVIDIA container toolkit", slog.String("nvidia-ctk", ctk))
	} else {
		slog.InfoContext(ctx, "GPU injection uses the driver root; no NVIDIA container toolkit in the pod",
			slog.String("driverRoot", g.driverRoot), slog.Any("devices", g.gpuDevices))
	}
	g.spec, g.toolkit = spec, toolkit
	return spec, toolkit, nil
}

// injectIntoBundle merges the pod's GPUs into the OCI spec of the application
// container bundle at bundleDir: device nodes, driver mounts, env and, with
// the toolkit, the allowlisted hooks. cdiinject confines each device path to
// /dev and each host path of the CDI spec to the driver root, and fails on one
// outside.
func (g *gpuSupport) injectIntoBundle(ctx context.Context, bundleDir string) error {
	spec, toolkit, err := g.cdiSpec(ctx)
	if err != nil {
		return err
	}
	opts := cdiinject.Options{
		Devices:         []string{cdiAllDevice},
		AllowedHostDirs: []string{g.driverRoot},
		// runsc runs nvidia-container-cli when it sees NVIDIA_VISIBLE_DEVICES.
		// The GPU is set up through CDI here, so strip it.
		DropEnv:    []string{"NVIDIA_VISIBLE_DEVICES"},
		StatDevice: g.statDevice,
	}
	// The search paths name directories of the container. The driver tools
	// (nvidia-smi) go last on PATH, so they shadow nothing of the image.
	if toolkit {
		// nvidia-ctk chooses where each driver file goes in the container.
		edits, err := spec.EditsFor(opts.Devices)
		if err != nil {
			return err
		}
		opts.LibraryDirs, opts.PathDirs = g.containerDriverDirs(edits.Mounts)
		opts.AllowedHooks = allowedCDIHooks
		opts.HookBinary = g.toolkitBinary("nvidia-cdi-hook")
	} else {
		// The driver root is mounted at its own path.
		opts.LibraryDirs = []string{g.driverLibDir()}
		if fi, err := os.Stat(g.driverBinDir()); err == nil && fi.IsDir() {
			opts.PathDirs = []string{g.driverBinDir()}
		}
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
