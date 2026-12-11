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

// testCDISpec is the shape of what `nvidia-ctk cdi generate` writes for a pod
// with one GPU: device nodes with no numbers, the same nodes repeated in the
// per-index device and in "all", device nodes that nvproxy does not support,
// driver mounts from under the driver root, and hooks. DRIVER_ROOT is replaced with the test's driver root.
const testCDISpec = `{
  "cdiVersion": "0.5.0",
  "kind": "nvidia.com/gpu",
  "devices": [
    {"name": "0", "containerEdits": {"deviceNodes": [{"path": "/dev/nvidia0"}]}},
    {"name": "all", "containerEdits": {"deviceNodes": [{"path": "/dev/nvidia0"}]}}
  ],
  "containerEdits": {
    "env": ["NVIDIA_CTK_LIBCUDA_DIR=/usr/local/nvidia/lib64"],
    "deviceNodes": [
      {"path": "/dev/nvidiactl"},
      {"path": "/dev/nvidia-uvm"},
      {"path": "/dev/nvidia-uvm-tools"},
      {"path": "/dev/nvidia-modeset"}
    ],
    "mounts": [
      {"hostPath": "DRIVER_ROOT/lib64/libcuda.so.580.65.06", "containerPath": "/usr/local/nvidia/lib64/libcuda.so.580.65.06",
       "options": ["ro", "nosuid", "nodev", "bind"]},
      {"hostPath": "DRIVER_ROOT/bin/nvidia-smi", "containerPath": "/usr/local/nvidia/bin/nvidia-smi",
       "options": ["ro", "nosuid", "nodev", "bind"]}
    ],
    "hooks": [
      {"hookName": "createContainer", "path": "/usr/bin/nvidia-cdi-hook",
       "args": ["nvidia-cdi-hook", "create-symlinks", "--link", "libcuda.so.1::/usr/local/nvidia/lib64/libcuda.so"]},
      {"hookName": "createContainer", "path": "/usr/bin/nvidia-cdi-hook",
       "args": ["nvidia-cdi-hook", "update-ldcache", "--folder", "/usr/local/nvidia/lib64"]}
    ]
  }
}`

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
	// toolkitDir holds a fake nvidia-ctk that writes the fixture's CDI spec.
	toolkitDir string
	// driverRoot holds the driver files that the CDI spec mounts.
	driverRoot string
	// specDir is where the worker writes the CDI spec.
	specDir string
	// ctkArgs records the arguments of each nvidia-ctk run, one per line.
	ctkArgs string
}

// newGPUFixture makes a pod with one GPU whose nvidia-ctk writes cdiSpec, with
// DRIVER_ROOT replaced.
func newGPUFixture(t *testing.T, cdiSpec string) *gpuFixture {
	t.Helper()
	dir := t.TempDir()
	f := &gpuFixture{
		deviceGlob: filepath.Join(dir, "dev", "nvidia[0-9]*"),
		toolkitDir: filepath.Join(dir, "toolkit"),
		driverRoot: filepath.Join(dir, "driver"),
		specDir:    filepath.Join(dir, "cdi"),
		ctkArgs:    filepath.Join(dir, "ctk-args"),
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
	source := filepath.Join(dir, "spec.json")
	write(source, strings.ReplaceAll(cdiSpec, "DRIVER_ROOT", f.driverRoot), 0o644)
	write(filepath.Join(f.toolkitDir, "nvidia-ctk"), fmt.Sprintf(`#!/bin/sh
echo "$@" >> %q
out=""
for a in "$@"; do
	case "$a" in --output=*) out="${a#--output=}" ;; esac
done
cat %q > "$out"
`, f.ctkArgs, source), 0o755)
	return f
}

// removeToolkit makes the fixture a pod with no NVIDIA container toolkit, as
// on a node whose device plugin only mounts the driver.
func (f *gpuFixture) removeToolkit(t *testing.T) {
	t.Helper()
	if err := os.RemoveAll(f.toolkitDir); err != nil {
		t.Fatal(err)
	}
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
	g.toolkitDir = f.toolkitDir
	g.driverRoot = f.driverRoot
	g.specDir = f.specDir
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
	f := newGPUFixture(t, testCDISpec)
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
	if _, err := os.Stat(f.ctkArgs); err == nil {
		t.Error("nvidia-ctk ran with the gate off")
	}
}

// A worker with the gate on and no GPU assigned to its pod passes none.
func TestGPUSupportNeedsDevice(t *testing.T) {
	f := newGPUFixture(t, testCDISpec)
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

// With the gate on, the OCI spec of an application container has the NVIDIA
// device nodes with the host's numbers, the driver mounts, the env and the
// allowlisted hooks. The sandbox container (_sandbox) has none of them.
func TestGPUInjectedIntoAppContainerOnly(t *testing.T) {
	f := newGPUFixture(t, testCDISpec)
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
	if hasGPUEdits(sandbox) {
		t.Errorf("sandbox OCI spec has GPU devices, mounts or hooks:\n%s", raw)
	}

	raw, app := readBundleSpec(t, r, "app")
	wantDevices := []specs.LinuxDevice{
		{Path: "/dev/nvidiactl", Type: "c", Major: 195, Minor: 255},
		{Path: "/dev/nvidia-uvm", Type: "c", Major: 511, Minor: 0},
		{Path: "/dev/nvidia0", Type: "c", Major: 195, Minor: 0},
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
	if want := []string{"c 195:255 rwm", "c 511:0 rwm", "c 195:0 rwm"}; !reflect.DeepEqual(allowed, want) {
		t.Errorf("app device cgroup rules = %v, want %v", allowed, want)
	}

	for _, want := range []specs.Mount{
		{
			Destination: "/usr/local/nvidia/lib64/libcuda.so.580.65.06", Type: "bind",
			Source:  filepath.Join(f.driverRoot, "lib64", "libcuda.so.580.65.06"),
			Options: []string{"ro", "nosuid", "nodev", "bind"},
		},
		{
			Destination: "/usr/local/nvidia/bin/nvidia-smi", Type: "bind",
			Source:  filepath.Join(f.driverRoot, "bin", "nvidia-smi"),
			Options: []string{"ro", "nosuid", "nodev", "bind"},
		},
	} {
		if !slices.ContainsFunc(app.Mounts, func(m specs.Mount) bool { return reflect.DeepEqual(m, want) }) {
			t.Errorf("app mounts lack %+v:\n%s", want, raw)
		}
	}

	// The search paths are the directories of the container that the CDI
	// mounts put the driver in, not the driver root of the worker pod.
	wantEnv := []string{
		"NVIDIA_CTK_LIBCUDA_DIR=/usr/local/nvidia/lib64",
		"LD_LIBRARY_PATH=/usr/local/nvidia/lib64",
		"PATH=/usr/bin:/usr/local/nvidia/bin",
	}
	if !reflect.DeepEqual(app.Process.Env, wantEnv) {
		t.Errorf("app env = %v, want %v", app.Process.Env, wantEnv)
	}

	// update-ldcache is outside the allowlist. The hook runs from the worker's
	// toolkit mount, not from the path in the CDI spec.
	hook := filepath.Join(f.toolkitDir, "nvidia-cdi-hook")
	wantHooks := &specs.Hooks{CreateContainer: []specs.Hook{{
		Path: hook,
		Args: []string{hook, "create-symlinks", "--link", "libcuda.so.1::/usr/local/nvidia/lib64/libcuda.so"},
	}}}
	if !reflect.DeepEqual(app.Hooks, wantHooks) {
		t.Errorf("app hooks = %+v, want %+v", app.Hooks, wantHooks)
	}

	// The spec is written again on restore; the result must be the same.
	if err := r.prepareBundle(t.Context(), "app"); err != nil {
		t.Fatalf("second prepareBundle(app) = %v", err)
	}
	if again, _ := readBundleSpec(t, r, "app"); string(again) != string(raw) {
		t.Errorf("app OCI spec changed on the second write:\n%s\nfirst:\n%s", again, raw)
	}

	// nvidia-ctk runs once per worker, against the pod's driver.
	b, err := os.ReadFile(f.ctkArgs)
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := fmt.Sprintf("cdi generate --format=json --library-search-path=%s --output=%s\n",
		filepath.Join(f.driverRoot, "lib64"), filepath.Join(f.specDir, cdiSpecFile))
	if string(b) != wantArgs {
		t.Errorf("nvidia-ctk runs:\n%swant one:\n%s", b, wantArgs)
	}
}

// --nvproxy goes on the commands that boot a sentry or add a container to it,
// create and restore, and on no other.
func TestNvproxyOnCreateAndRestoreOnly(t *testing.T) {
	f := newGPUFixture(t, testCDISpec)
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

// A CDI spec may mount host paths only from under the driver root. One that
// names a path outside it fails the container, through the worker's own call
// into cdiinject.
func TestGPUInjectionRejectsHostPathOutsideDriverRoot(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret")
	if err := os.WriteFile(secret, []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	const mounts = `"mounts": [`
	withMount := func(hostPath string) string {
		return strings.Replace(testCDISpec, mounts,
			fmt.Sprintf(`%s{"hostPath": %q, "containerPath": "/usr/local/nvidia/lib64/libextra.so.1"},`, mounts, hostPath), 1)
	}

	for _, tc := range []struct {
		name string
		// spec builds the CDI spec for the fixture's driver root.
		spec    func(t *testing.T, driverRoot string) string
		wantErr string
	}{
		{
			name:    "path outside the driver root",
			spec:    func(*testing.T, string) string { return withMount(secret) },
			wantErr: "is not under any allowed host directory",
		},
		{
			name: "dot-dot out of the driver root",
			spec: func(*testing.T, string) string {
				return withMount("DRIVER_ROOT/../" + filepath.Base(outside) + "/secret")
			},
			wantErr: "must be a clean absolute path",
		},
		{
			name: "symlink out of the driver root",
			spec: func(t *testing.T, driverRoot string) string {
				if err := os.Symlink(secret, filepath.Join(driverRoot, "lib64", "libescape.so.1")); err != nil {
					t.Fatal(err)
				}
				return withMount("DRIVER_ROOT/lib64/libescape.so.1")
			},
			wantErr: "invalid in allowed dir",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The fake nvidia-ctk reads the spec when it runs, so the fixture's
			// driver root can be known before the spec is written.
			f := newGPUFixture(t, testCDISpec)
			spec := strings.ReplaceAll(tc.spec(t, f.driverRoot), "DRIVER_ROOT", f.driverRoot)
			if err := os.WriteFile(filepath.Join(filepath.Dir(f.toolkitDir), "spec.json"), []byte(spec), 0o644); err != nil {
				t.Fatal(err)
			}
			gpu := f.gpuSupport(t, string(preview.GateActorGPUs))
			if gpu == nil {
				t.Fatal("newGPUSupport() = nil with the gate on and a GPU")
			}
			r := gpuTestRunsc(t, gpu)
			err := r.prepareBundle(t.Context(), "app")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("prepareBundle(app) = %v, want an error with %q", err, tc.wantErr)
			}
			// What is left on disk is the spec with no GPU, and runsc never runs.
			if raw, left := readBundleSpec(t, r, "app"); hasGPUEdits(left) {
				t.Errorf("app OCI spec has GPU edits after a rejected CDI spec:\n%s", raw)
			}
		})
	}
}

// A failed nvidia-ctk run fails the container and is tried again for the next.
func TestGPUSpecGenerationFailureIsRetried(t *testing.T) {
	f := newGPUFixture(t, testCDISpec)
	gpu := f.gpuSupport(t, string(preview.GateActorGPUs))
	if gpu == nil {
		t.Fatal("newGPUSupport() = nil with the gate on and a GPU")
	}
	r := gpuTestRunsc(t, gpu)
	ctk := filepath.Join(f.toolkitDir, "nvidia-ctk")
	working, err := os.ReadFile(ctk)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ctk, []byte("#!/bin/sh\necho no driver >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r.prepareBundle(t.Context(), "app"); err == nil || !strings.Contains(err.Error(), "no driver") {
		t.Fatalf("prepareBundle(app) = %v, want the nvidia-ctk failure and its output", err)
	}
	if err := os.WriteFile(ctk, working, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r.prepareBundle(t.Context(), "app"); err != nil {
		t.Fatalf("prepareBundle(app) after nvidia-ctk recovered = %v", err)
	}
	if _, app := readBundleSpec(t, r, "app"); len(app.Linux.Devices) != 3 {
		t.Errorf("app devices = %+v, want the three NVIDIA nodes", app.Linux.Devices)
	}
}

// The unwrapped toolkit binary is preferred: the plain name is often a shell
// wrapper.
func TestToolkitBinaryPrefersReal(t *testing.T) {
	g := &gpuSupport{toolkitDir: t.TempDir()}
	if got, want := g.toolkitBinary("nvidia-ctk"), filepath.Join(g.toolkitDir, "nvidia-ctk"); got != want {
		t.Errorf("toolkitBinary() = %q, want %q", got, want)
	}
	real := filepath.Join(g.toolkitDir, "nvidia-ctk.real")
	if err := os.WriteFile(real, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := g.toolkitBinary("nvidia-ctk"); got != real {
		t.Errorf("toolkitBinary() = %q, want %q", got, real)
	}
}

// With no toolkit in the pod, the worker passes on what the device plugin gave
// the pod: the device nodes that nvproxy supports, with the host's numbers,
// and the driver root, read-only. No hook runs, and the sandbox
// container gets nothing.
func TestGPUDriverRootMode(t *testing.T) {
	f := newGPUFixture(t, testCDISpec)
	f.removeToolkit(t)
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

// The toolkit is used only when its nvidia-ctk exists in the pod. Without it
// the worker uses the driver root and runs nothing.
func TestGPUModeSelection(t *testing.T) {
	appDevices := func(t *testing.T, f *gpuFixture) []string {
		t.Helper()
		gpu := f.gpuSupport(t, string(preview.GateActorGPUs))
		if gpu == nil {
			t.Fatal("newGPUSupport() = nil with the gate on and a GPU")
		}
		r := gpuTestRunsc(t, gpu)
		if err := r.prepareBundle(t.Context(), "app"); err != nil {
			t.Fatalf("prepareBundle(app) = %v", err)
		}
		_, app := readBundleSpec(t, r, "app")
		var paths []string
		for _, d := range app.Linux.Devices {
			paths = append(paths, d.Path)
		}
		return paths
	}
	ran := func(f *gpuFixture) bool {
		_, err := os.Stat(f.ctkArgs)
		return err == nil
	}
	// The CDI spec of the fixture's nvidia-ctk names /dev/nvidia0; the pod
	// holds /dev/nvidia2. The device tells the two sources apart.
	fromToolkit := []string{"/dev/nvidiactl", "/dev/nvidia-uvm", "/dev/nvidia0"}
	fromDriverRoot := []string{"/dev/nvidiactl", "/dev/nvidia-uvm", "/dev/nvidia2"}

	t.Run("nvidia-ctk present", func(t *testing.T) {
		f := newGPUFixture(t, testCDISpec)
		if got := appDevices(t, f); !reflect.DeepEqual(got, fromToolkit) {
			t.Errorf("app devices = %v, want %v from the toolkit's CDI spec", got, fromToolkit)
		}
		if !ran(f) {
			t.Error("nvidia-ctk did not run")
		}
	})
	t.Run("only nvidia-ctk.real present", func(t *testing.T) {
		f := newGPUFixture(t, testCDISpec)
		if err := os.Rename(filepath.Join(f.toolkitDir, "nvidia-ctk"), filepath.Join(f.toolkitDir, "nvidia-ctk.real")); err != nil {
			t.Fatal(err)
		}
		if got := appDevices(t, f); !reflect.DeepEqual(got, fromToolkit) {
			t.Errorf("app devices = %v, want %v from the toolkit's CDI spec", got, fromToolkit)
		}
		if !ran(f) {
			t.Error("nvidia-ctk.real did not run")
		}
	})
	t.Run("toolkit directory without nvidia-ctk", func(t *testing.T) {
		f := newGPUFixture(t, testCDISpec)
		// Any program the worker ran from the toolkit directory would record it.
		ctk := filepath.Join(f.toolkitDir, "nvidia-ctk")
		script, err := os.ReadFile(ctk)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(ctk); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.toolkitDir, "nvidia-cdi-hook"), script, 0o755); err != nil {
			t.Fatal(err)
		}
		if got := appDevices(t, f); !reflect.DeepEqual(got, fromDriverRoot) {
			t.Errorf("app devices = %v, want %v from the pod", got, fromDriverRoot)
		}
		if ran(f) {
			t.Error("a toolkit program ran with no nvidia-ctk in the pod")
		}
		if _, err := os.Stat(f.specDir); err == nil {
			t.Errorf("the CDI spec directory %s exists; want nothing generated", f.specDir)
		}
	})
	t.Run("no toolkit directory", func(t *testing.T) {
		f := newGPUFixture(t, testCDISpec)
		f.removeToolkit(t)
		if got := appDevices(t, f); !reflect.DeepEqual(got, fromDriverRoot) {
			t.Errorf("app devices = %v, want %v from the pod", got, fromDriverRoot)
		}
		if ran(f) {
			t.Error("nvidia-ctk ran with no toolkit in the pod")
		}
	})
}

// A driver root with no lib64 is not a driver: the container fails with an
// error that says so, and the next one is tried again.
func TestGPUDriverRootNeedsLib64(t *testing.T) {
	f := newGPUFixture(t, testCDISpec)
	f.removeToolkit(t)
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

// The runsc driver of a run and of a restore request carries the GPU support
// of the worker, and none on a worker that has none.
func TestNewRunscCarriesGPUSupport(t *testing.T) {
	gpu := &gpuSupport{}
	reqs := map[string]workloadRequest{
		"run":     &ateworkerpb.RunWorkloadRequest{ActorUid: "uid-a", RunscPath: "/usr/bin/runsc"},
		"restore": &ateworkerpb.RestoreWorkloadRequest{ActorUid: "uid-a", RunscPath: "/usr/bin/runsc"},
	}
	for name, req := range reqs {
		if r := (&AteWorkerService{gpu: gpu}).newRunsc(req); r.gpu != gpu {
			t.Errorf("%s: newRunsc().gpu = %p, want the GPU support of the worker", name, r.gpu)
		} else if r.actorUID != "uid-a" || r.path != "/usr/bin/runsc" {
			t.Errorf("%s: newRunsc() = uid %q path %q, want the values of the request", name, r.actorUID, r.path)
		}
		if r := (&AteWorkerService{}).newRunsc(req); r.gpu != nil {
			t.Errorf("%s: newRunsc().gpu on a worker with no GPU support = %p, want nil", name, r.gpu)
		}
	}
}
