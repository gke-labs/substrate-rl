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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/opencontainers/runtime-spec/specs-go"

	"go.ate.dev/substrate/internal/ocispec"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

// testNvidiaDevices are the host numbers of the NVIDIA device nodes of the
// test pod. No such node exists where the tests run.
var testNvidiaDevices = map[string][2]int64{
	"/dev/nvidia0":          {195, 0},
	"/dev/nvidia1":          {195, 1},
	"/dev/nvidia2":          {195, 2},
	"/dev/nvidia3":          {195, 3},
	"/dev/nvidiactl":        {195, 255},
	"/dev/nvidia-modeset":   {195, 254},
	"/dev/nvidia-uvm":       {511, 0},
	"/dev/nvidia-uvm-tools": {511, 1},
}

// gpuFixture is a GPU worker's view of its pod, under a temporary directory.
type gpuFixture struct {
	// deviceGlob matches the pod's GPU device nodes.
	deviceGlob string
	// driverRoot holds the driver files, as the device plugin mounts them.
	driverRoot string
}

// newGPUFixture makes a pod with one GPU and a driver root.
func newGPUFixture(t *testing.T) *gpuFixture {
	t.Helper()
	dir := t.TempDir()
	f := &gpuFixture{
		deviceGlob: filepath.Join(dir, "dev", "nvidia[0-9]*"),
		driverRoot: filepath.Join(dir, "driver"),
	}
	write := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	// The device plugin can assign any index, not only 0. It also puts nodes
	// in the pod that nvproxy does not support.
	for _, name := range []string{"nvidia2", "nvidiactl", "nvidia-uvm", "nvidia-uvm-tools", "nvidia-modeset"} {
		write(filepath.Join(dir, "dev", name), "", 0o644)
	}
	write(filepath.Join(f.driverRoot, "lib64", "libcuda.so.580.65.06"), "not an ELF file", 0o644)
	write(filepath.Join(f.driverRoot, "bin", "nvidia-smi"), "", 0o755)
	return f
}

// mustNewGPUSupport is newGPUSupport for a pod whose configuration is valid.
func mustNewGPUSupport(t *testing.T, gates *preview.Gates, deviceGlob string) *gpuSupport {
	t.Helper()
	g, err := newGPUSupport(t.Context(), gates, deviceGlob)
	if err != nil {
		t.Fatalf("newGPUSupport() = %v", err)
	}
	return g
}

// gpuSupport returns the GPU support of a worker in the fixture's pod that
// runs with the given preview gates. Nil when the worker passes no GPU.
func (f *gpuFixture) gpuSupport(t *testing.T, gates ...string) *gpuSupport {
	t.Helper()
	g := mustNewGPUSupport(t, preview.NewForTest(t, gates...), f.deviceGlob)
	if g == nil {
		return nil
	}
	g.driverRoot = f.driverRoot
	g.statDevice = func(path string) (int64, int64, error) {
		n, ok := testNvidiaDevices[path]
		if !ok {
			return 0, 0, os.ErrNotExist
		}
		return n[0], n[1], nil
	}
	return g
}

// gpuTestRunsc returns a runsc for an actor with one application container,
// "app", whose image sets NVIDIA_VISIBLE_DEVICES as CUDA images do. The bundle
// of the container exists, as atelet makes it.
func gpuTestRunsc(t *testing.T, gpu *gpuSupport) *runsc {
	t.Helper()
	root := t.TempDir()
	actorDirs := &ateworkerpb.ActorDirs{RootDir: root, OciBundleDir: filepath.Join(root, "bundles")}
	if err := os.MkdirAll(filepath.Join(ociBundlePath(actorDirs, "app"), "rootfs"), 0o700); err != nil {
		t.Fatal(err)
	}
	return &runsc{
		path:      "/usr/bin/runsc",
		actorUID:  "uid-a",
		actorDirs: actorDirs,
		containers: []*ateworkerpb.Container{{Name: "app", ContainerSpec: &ateworkerpb.ContainerSpec{
			Args: []string{"/app", "serve"},
			Env:  []string{"PATH=/usr/bin", "NVIDIA_VISIBLE_DEVICES=all"},
		}}},
		flags: mustFlagStore(t),
		gpu:   gpu,
	}
}

// readBundleSpec returns the raw and the parsed OCI spec of a container.
func readBundleSpec(t *testing.T, r *runsc, containerName string) ([]byte, *specs.Spec) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ociBundlePath(r.actorDirs, containerName), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec specs.Spec
	if err := json.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}
	return b, &spec
}

// runscArgLists returns the argument list of every runsc command the worker
// runs for an actor, by a name for the command.
func runscArgLists(r *runsc) map[string][]string {
	return map[string][]string{
		"create sandbox":  r.createArgs(ocispec.SandboxID, nil),
		"create app":      r.createArgs("app", nil),
		"restore sandbox": r.restoreArgs(ocispec.SandboxID, "/snap"),
		"restore app":     r.restoreArgs("app", "/snap"),
		"start":           r.buildArgs("start", "app"),
		"checkpoint":      r.checkpointArgs(ocispec.SandboxID, "/snap", []string{"/data"}),
		"fscheckpoint":    r.fsCheckpointArgs("app", "/snap", []string{"/data"}),
		"delete":          r.buildArgs("delete", "", ocispec.SandboxID, "app"),
		"kill":            r.buildArgs("kill", "", "app", "TERM"),
		"wait":            r.buildArgs("wait", "app"),
		"wait restore":    r.buildArgs("wait", ocispec.SandboxID, "-restore"),
		"wait fsrestore":  r.buildArgs("wait", "app", "-fsrestore"),
		"state":           r.buildArgs("state", "app"),
	}
}

// hasGPUEdits reports whether an OCI spec carries anything GPU injection adds.
func hasGPUEdits(spec *specs.Spec) bool {
	if spec.Hooks != nil {
		return true
	}
	if spec.Linux != nil && (len(spec.Linux.Devices) > 0 ||
		(spec.Linux.Resources != nil && len(spec.Linux.Resources.Devices) > 0)) {
		return true
	}
	return slices.ContainsFunc(spec.Mounts, func(m specs.Mount) bool {
		return strings.Contains(m.Destination, "nvidia")
	})
}

// With the ActorGPUs gate off, a worker whose pod holds a GPU behaves as one
// with no GPU: the same runsc arguments and the same OCI specs.
func TestGPUGateOff(t *testing.T) {
	f := newGPUFixture(t)
	if devices, _ := filepath.Glob(f.deviceGlob); len(devices) == 0 {
		t.Fatal("the fixture pod has no GPU device node, so this test checks nothing")
	}
	gpu := f.gpuSupport(t)
	if gpu != nil {
		t.Errorf("newGPUSupport() = %+v with the ActorGPUs gate off, want nil", gpu)
	}

	gated, plain := gpuTestRunsc(t, gpu), gpuTestRunsc(t, nil)
	plain.actorDirs = gated.actorDirs
	gatedArgs := runscArgLists(gated)
	for name, want := range runscArgLists(plain) {
		if got := gatedArgs[name]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s args = %v, want %v as on a worker with no GPU", name, got, want)
		}
		if slices.Contains(gatedArgs[name], "--nvproxy") {
			t.Errorf("%s args = %v, want no --nvproxy with the gate off", name, gatedArgs[name])
		}
	}

	for _, name := range []string{ocispec.SandboxID, "app"} {
		if err := plain.writeSpec(name); err != nil {
			t.Fatalf("writeSpec(%q) = %v", name, err)
		}
		want, _ := readBundleSpec(t, plain, name)
		if err := gated.prepareBundle(t.Context(), name); err != nil {
			t.Fatalf("prepareBundle(%q) = %v", name, err)
		}
		got, spec := readBundleSpec(t, gated, name)
		if string(got) != string(want) {
			t.Errorf("%s OCI spec with the gate off:\n%s\nwant the spec of a worker with no GPU:\n%s", name, got, want)
		}
		if hasGPUEdits(spec) {
			t.Errorf("%s OCI spec has GPU devices, mounts or hooks with the gate off:\n%s", name, got)
		}
	}
}

// A worker with the gate on and no GPU assigned to its pod passes none.
func TestGPUSupportNeedsDevice(t *testing.T) {
	f := newGPUFixture(t)
	if g := mustNewGPUSupport(t, preview.NewForTest(t, string(preview.GateActorGPUs)), filepath.Join(t.TempDir(), "nvidia[0-9]*")); g != nil {
		t.Errorf("newGPUSupport() = %+v with no GPU device node, want nil", g)
	}
	// The control nodes alone are not a GPU, nor is a name that only starts
	// like a GPU node.
	ctlOnly := t.TempDir()
	for _, name := range []string{"nvidiactl", "nvidia-uvm", "nvidia0-caps"} {
		if err := os.WriteFile(filepath.Join(ctlOnly, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if g := mustNewGPUSupport(t, preview.NewForTest(t, string(preview.GateActorGPUs)), filepath.Join(ctlOnly, "nvidia[0-9]*")); g != nil {
		t.Errorf("newGPUSupport() = %+v with only control device nodes, want nil", g)
	}
	if g := f.gpuSupport(t, string(preview.GateActorGPUs)); g == nil {
		t.Error("newGPUSupport() = nil with the gate on and /dev/nvidia2 present, want GPU support")
	}
}

// --nvproxy goes on the commands that boot a sentry or add a container to it,
// create and restore, and on no other.
func TestNvproxyOnCreateAndRestoreOnly(t *testing.T) {
	f := newGPUFixture(t)
	gpu := f.gpuSupport(t, string(preview.GateActorGPUs))
	if gpu == nil {
		t.Fatal("newGPUSupport() = nil with the gate on and a GPU")
	}
	withGPU, without := gpuTestRunsc(t, gpu), gpuTestRunsc(t, nil)
	without.actorDirs = withGPU.actorDirs
	plainArgs := runscArgLists(without)

	wantNvproxy := map[string]bool{"create sandbox": true, "create app": true, "restore sandbox": true, "restore app": true}
	for name, args := range runscArgLists(withGPU) {
		if n := len(args) - len(slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--nvproxy" })); n > 0 != wantNvproxy[name] || n > 1 {
			t.Errorf("%s args = %v have --nvproxy %d times, want it: %v", name, args, n, wantNvproxy[name])
		}
		if !wantNvproxy[name] {
			if !reflect.DeepEqual(args, plainArgs[name]) {
				t.Errorf("%s args = %v, want %v as on a worker with no GPU", name, args, plainArgs[name])
			}
			continue
		}
		// A global flag: it precedes -root and the command.
		if slices.Index(args, "--nvproxy") > slices.Index(args, "-root") {
			t.Errorf("%s args = %v, want --nvproxy among the global flags", name, args)
		}
		rest := slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--nvproxy" })
		if !reflect.DeepEqual(rest, plainArgs[name]) {
			t.Errorf("%s args without --nvproxy = %v, want %v as on a worker with no GPU", name, rest, plainArgs[name])
		}
	}
	for name, args := range plainArgs {
		if slices.Contains(args, "--nvproxy") {
			t.Errorf("%s args = %v on a worker with no GPU, want no --nvproxy", name, args)
		}
	}
}

// With the gate on, an application container gets what the device plugin gave
// the pod: the device nodes that nvproxy supports, with the host's numbers,
// the driver root, read-only, and the search paths. The OCI spec has no hook,
// and the sandbox container (_sandbox) gets nothing.
func TestGPUInjectedIntoAppContainerOnly(t *testing.T) {
	f := newGPUFixture(t)
	gpu := f.gpuSupport(t, string(preview.GateActorGPUs))
	if gpu == nil {
		t.Fatal("newGPUSupport() = nil with the gate on and a GPU")
	}
	r := gpuTestRunsc(t, gpu)
	for _, name := range []string{ocispec.SandboxID, "app"} {
		if err := r.prepareBundle(t.Context(), name); err != nil {
			t.Fatalf("prepareBundle(%q) = %v", name, err)
		}
	}

	raw, sandbox := readBundleSpec(t, r, ocispec.SandboxID)
	if hasGPUEdits(sandbox) || slices.ContainsFunc(sandbox.Mounts, func(m specs.Mount) bool { return m.Source == f.driverRoot }) {
		t.Errorf("sandbox OCI spec has GPU devices, mounts or hooks:\n%s", raw)
	}

	raw, app := readBundleSpec(t, r, "app")
	// The pod also has /dev/nvidia-uvm-tools and /dev/nvidia-modeset, which
	// nvproxy does not support.
	wantDevices := []specs.LinuxDevice{
		{Path: "/dev/nvidiactl", Type: "c", Major: 195, Minor: 255},
		{Path: "/dev/nvidia-uvm", Type: "c", Major: 511, Minor: 0},
		{Path: "/dev/nvidia2", Type: "c", Major: 195, Minor: 2},
	}
	if !reflect.DeepEqual(app.Linux.Devices, wantDevices) {
		t.Errorf("app devices = %+v, want %+v", app.Linux.Devices, wantDevices)
	}
	var allowed []string
	for _, d := range app.Linux.Resources.Devices {
		if !d.Allow || d.Major == nil || d.Minor == nil {
			t.Errorf("app device cgroup rule = %+v, want an allow rule with numbers", d)
			continue
		}
		allowed = append(allowed, fmt.Sprintf("%s %d:%d %s", d.Type, *d.Major, *d.Minor, d.Access))
	}
	if want := []string{"c 195:255 rwm", "c 511:0 rwm", "c 195:2 rwm"}; !reflect.DeepEqual(allowed, want) {
		t.Errorf("app device cgroup rules = %v, want %v", allowed, want)
	}

	var driverMounts []specs.Mount
	for _, m := range app.Mounts {
		if strings.HasPrefix(m.Source, f.driverRoot) {
			driverMounts = append(driverMounts, m)
		}
	}
	wantMounts := []specs.Mount{{
		Destination: f.driverRoot, Type: "bind", Source: f.driverRoot,
		Options: []string{"ro", "nosuid", "nodev", "bind"},
	}}
	if !reflect.DeepEqual(driverMounts, wantMounts) {
		t.Errorf("app driver mounts = %+v, want %+v", driverMounts, wantMounts)
	}

	// The driver tools are last on PATH, after the path of the image.
	wantEnv := []string{
		"LD_LIBRARY_PATH=" + filepath.Join(f.driverRoot, "lib64"),
		"PATH=/usr/bin:" + filepath.Join(f.driverRoot, "bin"),
	}
	if !reflect.DeepEqual(app.Process.Env, wantEnv) {
		t.Errorf("app env = %v, want %v", app.Process.Env, wantEnv)
	}
	if app.Hooks != nil && !reflect.DeepEqual(*app.Hooks, specs.Hooks{}) {
		t.Errorf("app hooks = %+v, want none", app.Hooks)
	}

	// The spec is written again on restore; the result must be the same.
	if err := r.prepareBundle(t.Context(), "app"); err != nil {
		t.Fatalf("second prepareBundle(app) = %v", err)
	}
	if again, _ := readBundleSpec(t, r, "app"); string(again) != string(raw) {
		t.Errorf("app OCI spec changed on the second write:\n%s\nfirst:\n%s", again, raw)
	}
}

// A driver root with no lib64 is not a driver: the container fails with an
// error that says so, and the next one is tried again.
func TestGPUDriverRootNeedsLib64(t *testing.T) {
	f := newGPUFixture(t)
	lib64 := filepath.Join(f.driverRoot, "lib64")
	if err := os.RemoveAll(lib64); err != nil {
		t.Fatal(err)
	}
	gpu := f.gpuSupport(t, string(preview.GateActorGPUs))
	if gpu == nil {
		t.Fatal("newGPUSupport() = nil with the gate on and a GPU")
	}
	r := gpuTestRunsc(t, gpu)
	wantErr := fmt.Sprintf("NVIDIA driver root %q has no lib64 directory", f.driverRoot)
	if err := r.prepareBundle(t.Context(), "app"); err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Fatalf("prepareBundle(app) = %v, want an error with %q", err, wantErr)
	}
	if raw, left := readBundleSpec(t, r, "app"); hasGPUEdits(left) {
		t.Errorf("app OCI spec has GPU edits with no driver:\n%s", raw)
	}
	// A file named lib64 is not the library directory either.
	if err := os.WriteFile(lib64, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.prepareBundle(t.Context(), "app"); err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Fatalf("prepareBundle(app) with a lib64 file = %v, want an error with %q", err, wantErr)
	}
	if err := os.Remove(lib64); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lib64, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r.prepareBundle(t.Context(), "app"); err != nil {
		t.Fatalf("prepareBundle(app) after the driver appeared = %v", err)
	}
}

// A GPU worker hosts one actor at a time; a worker with no GPU support keeps
// the configured limit.
func TestGPUWorkerActorLimit(t *testing.T) {
	var none *gpuSupport
	if got := none.actorLimit(t.Context(), 1000); got != 1000 {
		t.Errorf("actorLimit(1000) with no GPU support = %d, want 1000", got)
	}
	gpu := &gpuSupport{}
	for configured, want := range map[int]int{1000: 1, 1: 1, 0: 0} {
		if got := gpu.actorLimit(t.Context(), configured); got != want {
			t.Errorf("actorLimit(%d) on a GPU worker = %d, want %d", configured, got, want)
		}
	}
}

// A driver root that is a symlink is passed on as it is named: the mount
// source and destination are the configured path, and the kernel resolves the
// link when runsc mounts it. A lib64 that links out of the driver root is not
// rejected either: the worker mounts the driver root as a whole and names no
// file under it. The device plugin owns that tree; a container cannot write it.
func TestGPUDriverRootSymlinks(t *testing.T) {
	t.Run("driver root is a symlink", func(t *testing.T) {
		f := newGPUFixture(t)
		link := filepath.Join(filepath.Dir(f.driverRoot), "driver-link")
		if err := os.Symlink(f.driverRoot, link); err != nil {
			t.Fatal(err)
		}
		gpu := f.gpuSupport(t, string(preview.GateActorGPUs))
		gpu.driverRoot = link
		r := gpuTestRunsc(t, gpu)
		if err := r.prepareBundle(t.Context(), "app"); err != nil {
			t.Fatalf("prepareBundle(app) = %v", err)
		}
		_, app := readBundleSpec(t, r, "app")
		want := specs.Mount{Destination: link, Type: "bind", Source: link, Options: []string{"ro", "nosuid", "nodev", "bind"}}
		if !slices.ContainsFunc(app.Mounts, func(m specs.Mount) bool { return reflect.DeepEqual(m, want) }) {
			t.Errorf("app mounts = %+v, want %+v among them", app.Mounts, want)
		}
	})
	t.Run("lib64 links out of the driver root", func(t *testing.T) {
		f := newGPUFixture(t)
		outside := t.TempDir()
		lib64 := filepath.Join(f.driverRoot, "lib64")
		if err := os.RemoveAll(lib64); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, lib64); err != nil {
			t.Fatal(err)
		}
		r := gpuTestRunsc(t, f.gpuSupport(t, string(preview.GateActorGPUs)))
		if err := r.prepareBundle(t.Context(), "app"); err != nil {
			t.Fatalf("prepareBundle(app) = %v", err)
		}
		_, app := readBundleSpec(t, r, "app")
		for _, m := range app.Mounts {
			if strings.HasPrefix(m.Source, outside) {
				t.Errorf("app mount %+v has a source outside the driver root", m)
			}
		}
	})
}

// A volume of the template at the driver root, or under it, fails the
// container: the driver mount would hide it. A volume above the driver root
// and one elsewhere pass.
func TestGPURejectsMountAtDriverRoot(t *testing.T) {
	f := newGPUFixture(t)
	for _, tc := range []struct {
		name      string
		mountPath string
		wantErr   bool
	}{
		{name: "at the driver root", mountPath: f.driverRoot, wantErr: true},
		{name: "at the driver root, not clean", mountPath: f.driverRoot + "/", wantErr: true},
		{name: "under the driver root", mountPath: filepath.Join(f.driverRoot, "lib64", "extra"), wantErr: true},
		{name: "above the driver root", mountPath: filepath.Dir(f.driverRoot)},
		{name: "a path that only starts like the driver root", mountPath: f.driverRoot + "-data"},
		{name: "elsewhere", mountPath: "/data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := gpuTestRunsc(t, f.gpuSupport(t, string(preview.GateActorGPUs)))
			r.durableVolumes = []string{"data"}
			r.containers[0].DurableDirVolumeMounts = []*ateworkerpb.VolumeMount{{Name: "data", MountPath: tc.mountPath}}
			err := r.prepareBundle(t.Context(), "app")
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("prepareBundle(app) = %v, want no error", err)
				}
				if _, app := readBundleSpec(t, r, "app"); !hasGPUEdits(app) {
					t.Error("app has no GPU edits")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), filepath.Clean(tc.mountPath)) || !strings.Contains(err.Error(), "NVIDIA driver root") {
				t.Fatalf("prepareBundle(app) = %v, want an error that names %q and the driver root", err, filepath.Clean(tc.mountPath))
			}
			if raw, app := readBundleSpec(t, r, "app"); hasGPUEdits(app) {
				t.Errorf("app OCI spec has GPU edits after the refusal:\n%s", raw)
			}
		})
	}
}

// A pod with a GPU node and no /dev/nvidia-uvm still gets GPU support: the
// worker logs the missing node, and the actor start reports it.
func TestGPUSupportWithoutControlNode(t *testing.T) {
	f := newGPUFixture(t)
	if err := os.Remove(filepath.Join(filepath.Dir(f.deviceGlob), "nvidia-uvm")); err != nil {
		t.Fatal(err)
	}
	g, err := newGPUSupport(t.Context(), preview.NewForTest(t, string(preview.GateActorGPUs)), f.deviceGlob)
	if err != nil || g == nil {
		t.Fatalf("newGPUSupport() = %v, %v; want GPU support and no error", g, err)
	}
	if want := []string{"/dev/nvidia2"}; !reflect.DeepEqual(g.gpuDevices, want) {
		t.Errorf("GPU devices = %v, want %v", g.gpuDevices, want)
	}
}
