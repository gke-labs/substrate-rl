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
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/opencontainers/runtime-spec/specs-go"

	"go.ate.dev/substrate/internal/hardware"
	"go.ate.dev/substrate/internal/ocispec"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

// addDevices puts more device nodes in the /dev of the fixture's pod.
func (f *gpuFixture) addDevices(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(filepath.Dir(f.deviceGlob), name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// mustGPUSupport returns the GPU support of a gated worker in the fixture.
func (f *gpuFixture) mustGPUSupport(t *testing.T) *gpuSupport {
	t.Helper()
	gpu := f.gpuSupport(t, string(preview.GateActorGPUs))
	if gpu == nil {
		t.Fatal("newGPUSupport() = nil with the gate on and a GPU")
	}
	return gpu
}

// devicePaths returns the paths of the device nodes of an OCI spec, in order.
func devicePaths(spec *specs.Spec) []string {
	if spec.Linux == nil {
		return nil
	}
	var out []string
	for _, d := range spec.Linux.Devices {
		out = append(out, d.Path)
	}
	return out
}

// envValue returns the value of key in an OCI env list.
func envValue(env []string, key string) (string, bool) {
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, key+"="); ok {
			return v, true
		}
	}
	return "", false
}

// Only /dev/nvidiaN nodes count as GPUs: not the control nodes, not the nodes
// nvproxy cannot serve, not a name that merely starts like one.
func TestPodGPUDevices(t *testing.T) {
	for _, tc := range []struct {
		name  string
		nodes []string
		want  []string
	}{
		{name: "empty /dev"},
		{name: "control nodes only", nodes: []string{"nvidiactl", "nvidia-uvm", "nvidia-uvm-tools", "nvidia-modeset"}},
		{name: "one GPU", nodes: []string{"nvidia0", "nvidiactl", "nvidia-uvm"}, want: []string{"/dev/nvidia0"}},
		{name: "index other than 0", nodes: []string{"nvidia3", "nvidiactl"}, want: []string{"/dev/nvidia3"}},
		{name: "several GPUs, in order", nodes: []string{"nvidia2", "nvidia0", "nvidia1"},
			want: []string{"/dev/nvidia0", "/dev/nvidia1", "/dev/nvidia2"}},
		{name: "two digits", nodes: []string{"nvidia10", "nvidia9"}, want: []string{"/dev/nvidia10", "/dev/nvidia9"}},
		{name: "look-alike names", nodes: []string{"nvidia0p1", "nvidia0-caps", "nvidiax", "xnvidia0", "nvidia"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, n := range tc.nodes {
				if err := os.WriteFile(filepath.Join(dir, n), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if got := podGPUDevices(filepath.Join(dir, "nvidia[0-9]*")); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("podGPUDevices() = %v, want %v", got, tc.want)
			}
		})
	}
}

// The driver root is /usr/local/nvidia unless ATE_NVIDIA_DRIVER_ROOT names
// another directory. The worker cleans the value. It does not start with a
// relative path or with the filesystem root, with which each host path would
// be inside the driver root.
func TestGPUDriverRootFromEnv(t *testing.T) {
	f := newGPUFixture(t, testCDISpec)
	gates := preview.NewForTest(t, string(preview.GateActorGPUs))
	for _, tc := range []struct{ env, want string }{
		{env: "", want: defaultNvidiaDriverRoot},
		{env: "/opt/nvidia", want: "/opt/nvidia"},
		{env: "/opt//nvidia/", want: "/opt/nvidia"},
		{env: "/opt/x/../nvidia", want: "/opt/nvidia"},
	} {
		t.Setenv(nvidiaDriverRootEnv, tc.env)
		g, err := newGPUSupport(t.Context(), gates, f.deviceGlob)
		if err != nil || g == nil {
			t.Fatalf("%s=%q: newGPUSupport() = %v, %v", nvidiaDriverRootEnv, tc.env, g, err)
		}
		if g.driverRoot != tc.want {
			t.Errorf("%s=%q: driver root = %q, want %q", nvidiaDriverRootEnv, tc.env, g.driverRoot, tc.want)
		}
		if g.toolkitDir != nvidiaToolkitDir || g.specDir != cdiSpecDir {
			t.Errorf("toolkit dir %q, spec dir %q; want %q, %q", g.toolkitDir, g.specDir, nvidiaToolkitDir, cdiSpecDir)
		}
	}
	for _, bad := range []string{"/", "//", "/opt/..", "nvidia", "./nvidia", "../usr/local/nvidia"} {
		t.Setenv(nvidiaDriverRootEnv, bad)
		g, err := newGPUSupport(t.Context(), gates, f.deviceGlob)
		if err == nil || !strings.Contains(err.Error(), nvidiaDriverRootEnv) {
			t.Errorf("%s=%q: newGPUSupport() = %v, %v; want an error that names the variable", nvidiaDriverRootEnv, bad, g, err)
		}
		// A worker that passes no GPU does not read the variable.
		if g, err := newGPUSupport(t.Context(), preview.NewForTest(t), f.deviceGlob); g != nil || err != nil {
			t.Errorf("%s=%q, gate off: newGPUSupport() = %v, %v; want nil, nil", nvidiaDriverRootEnv, bad, g, err)
		}
	}
}

// In toolkit mode the search paths of a container come from the container
// paths of the CDI mounts: the directory of each library, and the directory
// of each program from bin of the driver root. Other mounts add nothing.
func TestGPUToolkitSearchPathsFollowContainerPaths(t *testing.T) {
	f := newGPUFixture(t, strings.ReplaceAll(testCDISpec, `"mounts": [`, `"mounts": [
      {"hostPath": "DRIVER_ROOT/lib64/libnvidia-ml.so.1", "containerPath": "/usr/lib/x86_64-linux-gnu/libnvidia-ml.so.1"},
      {"hostPath": "DRIVER_ROOT/lib64/libcuda.so", "containerPath": "/usr/lib/x86_64-linux-gnu/libcuda.so"},
      {"hostPath": "DRIVER_ROOT/bin/nvidia-debugdump", "containerPath": "/usr/bin/nvidia-debugdump"},
      {"hostPath": "DRIVER_ROOT/share/nvidia/application-profiles", "containerPath": "/usr/share/nvidia/application-profiles"},`))
	for _, rel := range []string{"lib64/libnvidia-ml.so.1", "lib64/libcuda.so", "bin/nvidia-debugdump", "share/nvidia/application-profiles"} {
		path := filepath.Join(f.driverRoot, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("not an ELF file"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := gpuTestRunsc(t, f.mustGPUSupport(t))
	if err := r.prepareBundle(t.Context(), "app"); err != nil {
		t.Fatalf("prepareBundle(app) = %v", err)
	}
	_, app := readBundleSpec(t, r, "app")
	want := []string{
		"LD_LIBRARY_PATH=/usr/lib/x86_64-linux-gnu:/usr/local/nvidia/lib64",
		// /usr/bin is on PATH of the image already.
		"PATH=/usr/bin:/usr/local/nvidia/bin",
	}
	for _, w := range want {
		if !slices.Contains(app.Process.Env, w) {
			t.Errorf("app env = %v, want %q in it", app.Process.Env, w)
		}
	}
	for _, e := range app.Process.Env {
		if strings.Contains(e, f.driverRoot) {
			t.Errorf("app env has %q: a path of the worker pod, not of the container", e)
		}
	}
}

// The toolkit lists each NVIDIA device node of the node. An actor gets only
// the ones that nvproxy supports, the same as in driver-root mode.
func TestGPUToolkitDevicesAreTheNvproxySet(t *testing.T) {
	f := newGPUFixture(t, strings.ReplaceAll(testCDISpec,
		`{"name": "all", "containerEdits": {"deviceNodes": [{"path": "/dev/nvidia0"}]}}`,
		`{"name": "all", "containerEdits": {"deviceNodes": [{"path": "/dev/nvidia0"}, {"path": "/dev/nvidia-caps/nvidia-cap1"}, {"path": "/dev/nvidia-caps-imex-channels/channel0"}]}}`))
	gpu := f.mustGPUSupport(t)
	r := gpuTestRunsc(t, gpu)
	if err := r.prepareBundle(t.Context(), "app"); err != nil {
		t.Fatalf("prepareBundle(app) = %v", err)
	}
	_, app := readBundleSpec(t, r, "app")
	if got, want := devicePaths(app), []string{"/dev/nvidiactl", "/dev/nvidia-uvm", "/dev/nvidia0"}; !reflect.DeepEqual(got, want) {
		t.Errorf("app devices = %v, want %v", got, want)
	}
	if n := len(app.Linux.Resources.Devices); n != 3 {
		t.Errorf("app has %d device cgroup rules, want 3", n)
	}
}

// A worker with several GPUs passes each of them on, after the two control
// nodes, with the host numbers of each.
func TestGPUDriverRootSeveralGPUs(t *testing.T) {
	f := newGPUFixture(t, "")
	f.removeToolkit(t)
	f.addDevices(t, "nvidia0", "nvidia1", "nvidia3")
	r := gpuTestRunsc(t, f.mustGPUSupport(t))
	if err := r.prepareBundle(t.Context(), "app"); err != nil {
		t.Fatalf("prepareBundle(app) = %v", err)
	}
	_, app := readBundleSpec(t, r, "app")
	want := []string{"/dev/nvidiactl", "/dev/nvidia-uvm", "/dev/nvidia0", "/dev/nvidia1", "/dev/nvidia2", "/dev/nvidia3"}
	if got := devicePaths(app); !reflect.DeepEqual(got, want) {
		t.Errorf("app devices = %v, want %v", got, want)
	}
	for _, d := range app.Linux.Devices {
		n := testNvidiaDevices[d.Path]
		if d.Type != "c" || d.Major != n[0] || d.Minor != n[1] {
			t.Errorf("device %s = %s %d:%d, want c %d:%d", d.Path, d.Type, d.Major, d.Minor, n[0], n[1])
		}
	}
	if got, want := len(app.Linux.Resources.Devices), len(want); got != want {
		t.Errorf("app has %d device cgroup rules, want %d", got, want)
	}
}

// Each application container of an actor gets the GPUs. The sandbox container
// gets none, in either mode.
func TestGPUEachAppContainerGetsTheGPUs(t *testing.T) {
	for _, mode := range []string{"driver root", "toolkit"} {
		t.Run(mode, func(t *testing.T) {
			f := newGPUFixture(t, testCDISpec)
			if mode == "driver root" {
				f.removeToolkit(t)
			}
			r := gpuTestRunsc(t, f.mustGPUSupport(t))
			r.containers = append(r.containers, &ateworkerpb.Container{Name: "sidecar", ContainerSpec: &ateworkerpb.ContainerSpec{
				Args: []string{"/sidecar"},
			}})
			if err := os.MkdirAll(filepath.Join(ociBundlePath(r.actorDirs, "sidecar"), "rootfs"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(ociBundlePath(r.actorDirs, ocispec.SandboxID), "rootfs"), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{ocispec.SandboxID, "app", "sidecar"} {
				if err := r.prepareBundle(t.Context(), name); err != nil {
					t.Fatalf("prepareBundle(%s) = %v", name, err)
				}
			}
			_, app := readBundleSpec(t, r, "app")
			_, sidecar := readBundleSpec(t, r, "sidecar")
			_, sandbox := readBundleSpec(t, r, ocispec.SandboxID)
			if !hasGPUEdits(app) || !hasGPUEdits(sidecar) {
				t.Errorf("GPU edits: app %v, sidecar %v; want both", hasGPUEdits(app), hasGPUEdits(sidecar))
			}
			if !reflect.DeepEqual(devicePaths(app), devicePaths(sidecar)) {
				t.Errorf("devices differ: app %v, sidecar %v", devicePaths(app), devicePaths(sidecar))
			}
			if hasGPUEdits(sandbox) {
				t.Errorf("the sandbox container has GPU edits: %+v", sandbox.Linux)
			}
			// A container whose image sets no LD_LIBRARY_PATH still finds the
			// driver libraries, where they are in the container: at the
			// driver root, or where the toolkit spec mounts them.
			wantLib := filepath.Join(f.driverRoot, "lib64")
			if mode == "toolkit" {
				wantLib = "/usr/local/nvidia/lib64"
			}
			if v, _ := envValue(sidecar.Process.Env, "LD_LIBRARY_PATH"); v != wantLib {
				t.Errorf("sidecar LD_LIBRARY_PATH = %q, want %q", v, wantLib)
			}
		})
	}
}

// A device node that cannot be read fails the container: an actor must not
// start with a part of the GPU devices.
func TestGPUStatFailureFailsTheContainer(t *testing.T) {
	f := newGPUFixture(t, "")
	f.removeToolkit(t)
	gpu := f.mustGPUSupport(t)
	gpu.statDevice = func(path string) (int64, int64, error) {
		if path == "/dev/nvidia-uvm" {
			return 0, 0, errors.New("no such device")
		}
		n := testNvidiaDevices[path]
		return n[0], n[1], nil
	}
	r := gpuTestRunsc(t, gpu)
	err := r.prepareBundle(t.Context(), "app")
	if err == nil {
		t.Fatal("prepareBundle(app) = nil, want an error for the unreadable device")
	}
	if !strings.Contains(err.Error(), "while injecting GPUs") || !strings.Contains(err.Error(), "/dev/nvidia-uvm") {
		t.Errorf("prepareBundle(app) = %v, want it to name the GPU injection and /dev/nvidia-uvm", err)
	}
}

// A driver root with no bin directory changes no PATH.
func TestGPUDriverRootWithoutBin(t *testing.T) {
	f := newGPUFixture(t, "")
	f.removeToolkit(t)
	if err := os.RemoveAll(filepath.Join(f.driverRoot, "bin")); err != nil {
		t.Fatal(err)
	}
	r := gpuTestRunsc(t, f.mustGPUSupport(t))
	if err := r.prepareBundle(t.Context(), "app"); err != nil {
		t.Fatalf("prepareBundle(app) = %v", err)
	}
	_, app := readBundleSpec(t, r, "app")
	if v, _ := envValue(app.Process.Env, "PATH"); v != "/usr/bin" {
		t.Errorf("app PATH = %q, want /usr/bin unchanged", v)
	}
}

// The image's own LD_LIBRARY_PATH and PATH entries are kept: the driver
// libraries go in front, the driver programs go last.
func TestGPUKeepsImagePaths(t *testing.T) {
	f := newGPUFixture(t, "")
	f.removeToolkit(t)
	r := gpuTestRunsc(t, f.mustGPUSupport(t))
	r.containers[0].ContainerSpec.Env = []string{
		"PATH=/opt/app/bin:/usr/bin",
		"LD_LIBRARY_PATH=/opt/app/lib",
		"NVIDIA_VISIBLE_DEVICES=all",
		"NVIDIA_DRIVER_CAPABILITIES=compute,utility",
	}
	if err := r.prepareBundle(t.Context(), "app"); err != nil {
		t.Fatalf("prepareBundle(app) = %v", err)
	}
	_, app := readBundleSpec(t, r, "app")
	if v, _ := envValue(app.Process.Env, "LD_LIBRARY_PATH"); v != filepath.Join(f.driverRoot, "lib64")+":/opt/app/lib" {
		t.Errorf("app LD_LIBRARY_PATH = %q, want the driver lib64 before /opt/app/lib", v)
	}
	if v, _ := envValue(app.Process.Env, "PATH"); v != "/opt/app/bin:/usr/bin:"+filepath.Join(f.driverRoot, "bin") {
		t.Errorf("app PATH = %q, want the driver bin after the image path", v)
	}
	if v, ok := envValue(app.Process.Env, "NVIDIA_VISIBLE_DEVICES"); ok {
		t.Errorf("app NVIDIA_VISIBLE_DEVICES = %q, want it removed", v)
	}
	if v, _ := envValue(app.Process.Env, "NVIDIA_DRIVER_CAPABILITIES"); v != "compute,utility" {
		t.Errorf("app NVIDIA_DRIVER_CAPABILITIES = %q, want it kept", v)
	}
}

// The CDI spec is made once per worker and shared by all actors, also when
// their containers start at the same time.
func TestGPUSpecIsMadeOnce(t *testing.T) {
	for _, mode := range []string{"driver root", "toolkit"} {
		t.Run(mode, func(t *testing.T) {
			f := newGPUFixture(t, testCDISpec)
			if mode == "driver root" {
				f.removeToolkit(t)
			}
			gpu := f.mustGPUSupport(t)

			const actors = 8
			runscs := make([]*runsc, actors)
			for i := range runscs {
				runscs[i] = gpuTestRunsc(t, gpu)
			}
			var wg sync.WaitGroup
			errs := make([]error, actors)
			for i, r := range runscs {
				wg.Add(1)
				go func() {
					defer wg.Done()
					errs[i] = r.prepareBundle(t.Context(), "app")
				}()
			}
			wg.Wait()
			var first []string
			for i, r := range runscs {
				if errs[i] != nil {
					t.Fatalf("actor %d: prepareBundle(app) = %v", i, errs[i])
				}
				_, app := readBundleSpec(t, r, "app")
				if i == 0 {
					first = devicePaths(app)
					if len(first) == 0 {
						t.Fatal("actor 0 has no devices")
					}
				} else if got := devicePaths(app); !reflect.DeepEqual(got, first) {
					t.Errorf("actor %d devices = %v, want %v as actor 0", i, got, first)
				}
			}

			spec1, toolkit, err := gpu.cdiSpec(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			spec2, _, _ := gpu.cdiSpec(t.Context())
			if spec1 != spec2 {
				t.Error("cdiSpec() returned two different specs, want the cached one")
			}
			if toolkit != (mode == "toolkit") {
				t.Errorf("cdiSpec() toolkit = %v in %s mode", toolkit, mode)
			}
			runs, err := os.ReadFile(f.ctkArgs)
			if mode == "driver root" {
				if !os.IsNotExist(err) {
					t.Errorf("nvidia-ctk ran in driver root mode: %q, %v", runs, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if n := len(slices.DeleteFunc(strings.Split(string(runs), "\n"), func(l string) bool { return l == "" })); n != 1 {
				t.Errorf("nvidia-ctk ran %d times, want 1:\n%s", n, runs)
			}
		})
	}
}

// A worker with the gate off and a worker with no GPU write the same bundle
// as before GPU support, also for a template that sets NVIDIA variables.
func TestNoGPUSupportKeepsNvidiaEnv(t *testing.T) {
	r := gpuTestRunsc(t, nil)
	if err := r.prepareBundle(t.Context(), "app"); err != nil {
		t.Fatalf("prepareBundle(app) = %v", err)
	}
	_, app := readBundleSpec(t, r, "app")
	if hasGPUEdits(app) {
		t.Errorf("app has GPU edits on a worker with no GPU support: %+v", app.Linux)
	}
	if v, ok := envValue(app.Process.Env, "NVIDIA_VISIBLE_DEVICES"); !ok || v != "all" {
		t.Errorf("app NVIDIA_VISIBLE_DEVICES = %q (set %v), want the template value kept", v, ok)
	}
	if _, ok := envValue(app.Process.Env, "LD_LIBRARY_PATH"); ok {
		t.Errorf("app has LD_LIBRARY_PATH on a worker with no GPU support: %v", app.Process.Env)
	}
}

// --nvproxy belongs to runsc create and restore. Every other command of the
// worker, known or new, does not get it.
func TestNvproxyCommand(t *testing.T) {
	for command, want := range map[string]bool{
		"create": true, "restore": true,
		"start": false, "checkpoint": false, "fscheckpoint": false, "delete": false, "kill": false,
		"wait": false, "state": false, "exec": false, "events": false, "ps": false, "": false,
	} {
		if got := nvproxyCommand(command); got != want {
			t.Errorf("nvproxyCommand(%q) = %v, want %v", command, got, want)
		}
	}
}

// A GPU worker reports its GPU count as a compatibility attribute, so a
// memory snapshot of a GPU actor restores only on a worker with the same
// count. A worker with no GPU support reports nothing more than before.
func TestGPURuntimeAttributes(t *testing.T) {
	var none *gpuSupport
	if got := none.runtimeAttributes(); got != nil {
		t.Errorf("runtimeAttributes() with no GPU support = %v, want nil", got)
	}

	f := newGPUFixture(t, "")
	if got := f.gpuSupport(t).runtimeAttributes(); got != nil {
		t.Errorf("runtimeAttributes() with the gate off = %v, want nil", got)
	}
	one := f.mustGPUSupport(t).runtimeAttributes()
	if want := map[string]string{hardware.AttrNvidiaGPUCount: "1"}; !reflect.DeepEqual(map[string]string(one), want) {
		t.Errorf("runtimeAttributes() with one GPU = %v, want %v", one, want)
	}
	f.addDevices(t, "nvidia0", "nvidia5")
	three := f.mustGPUSupport(t).runtimeAttributes()
	if want := map[string]string{hardware.AttrNvidiaGPUCount: "3"}; !reflect.DeepEqual(map[string]string(three), want) {
		t.Errorf("runtimeAttributes() with three GPUs = %v, want %v", three, want)
	}
}
