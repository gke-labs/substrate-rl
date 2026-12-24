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

package ocispec

import (
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/opencontainers/runtime-spec/specs-go"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

// kata's verify_id, see GuestContainerID
var kataID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]+$`)

func TestGuestContainerID(t *testing.T) {
	shares := []string{ShareDurable, ShareCSI, ShareSystemInfo}
	for _, name := range append([]string{"w", "app", strings.Repeat("a", 63)}, shares...) {
		id := GuestContainerID(name)
		if !kataID.MatchString(id) {
			t.Errorf("GuestContainerID(%q) = %q, which kata rejects", name, id)
		}
		if slices.Contains(shares, id) {
			t.Errorf("GuestContainerID(%q) = %q, which collides with a share dir", name, id)
		}
	}
}

// The device allowlist and CPU shares from guestResources are the proven-good
// kata shape. Overlaying a memory limit must not drop them: a container without
// the allowlist fails in ways that do not point back here.
func TestMergeKataResources_KeepsDefaults(t *testing.T) {
	limit := int64(64 * 1024 * 1024)
	got := mergeKataResources(&specs.LinuxResources{
		Memory: &specs.LinuxMemory{Limit: &limit},
	})

	assertDefaultDeviceAllowlist(t, got.Devices)
	if got.CPU == nil || got.CPU.Shares == nil || *got.CPU.Shares != 1024 {
		t.Errorf("CPU.Shares = %v, want 1024", got.CPU)
	}
	if got.Memory == nil || got.Memory.Limit == nil || *got.Memory.Limit != limit {
		t.Errorf("Memory.Limit = %v, want %d", got.Memory, limit)
	}
}

func TestMergeKataResources_NilIsDefaults(t *testing.T) {
	got := mergeKataResources(nil)
	assertDefaultDeviceAllowlist(t, got.Devices)
	if got.Memory != nil {
		t.Errorf("Memory = %v, want nil when nothing was set", got.Memory)
	}
}

// A field the merge does not know about must reach the guest rather than being
// dropped: silently discarding an upstream addition is the failure this merge
// exists to prevent, and it would look identical to a runtime that ignores it.
func TestMergeKataResources_CarriesUnknownFields(t *testing.T) {
	pids := int64(128)
	nvidia := int64(195)
	got := mergeKataResources(&specs.LinuxResources{
		Pids: &specs.LinuxPids{Limit: &pids},
		Devices: []specs.LinuxDeviceCgroup{
			{Allow: true, Type: "c", Major: &nvidia, Access: "rwm"},
		},
	})

	if got.Pids == nil || got.Pids.Limit == nil || *got.Pids.Limit != pids {
		t.Errorf("Pids = %v, want the caller's limit %d to survive", got.Pids, pids)
	}
	if len(got.Devices) != 1 || got.Devices[0].Major == nil || *got.Devices[0].Major != nvidia {
		t.Errorf("Devices = %+v, want the caller's own allowlist to win", got.Devices)
	}
}

func TestMergeKataResources_CPUQuotaOverlaid(t *testing.T) {
	quota := int64(20000)
	period := uint64(100000)
	got := mergeKataResources(&specs.LinuxResources{
		CPU: &specs.LinuxCPU{Quota: &quota, Period: &period},
	})

	if got.CPU == nil || got.CPU.Quota == nil || *got.CPU.Quota != quota {
		t.Fatalf("CPU.Quota = %v, want %d", got.CPU, quota)
	}
	if got.CPU.Period == nil || *got.CPU.Period != period {
		t.Errorf("CPU.Period = %v, want %d", got.CPU.Period, period)
	}
	if got.CPU.Shares == nil || *got.CPU.Shares != 1024 {
		t.Errorf("CPU.Shares = %v, want the default 1024 to survive", got.CPU.Shares)
	}
}

// assertDefaultDeviceAllowlist compares the entries, not just the count: a
// same-length slice of zero-valued or wrongly-populated rules would pass a
// length check while denying the devices a container needs.
func assertDefaultDeviceAllowlist(t *testing.T, got []specs.LinuxDeviceCgroup) {
	t.Helper()
	want := guestResources().Devices
	if len(got) != len(want) {
		t.Fatalf("Devices = %d entries, want %d", len(got), len(want))
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.Allow != w.Allow || g.Type != w.Type || g.Access != w.Access {
			t.Errorf("Devices[%d] = {allow:%v type:%q access:%q}, want {allow:%v type:%q access:%q}",
				i, g.Allow, g.Type, g.Access, w.Allow, w.Type, w.Access)
			continue
		}
		if !eqInt64Ptr(g.Major, w.Major) || !eqInt64Ptr(g.Minor, w.Minor) {
			t.Errorf("Devices[%d] major/minor = %v/%v, want %v/%v (nil is the wildcard)",
				i, g.Major, g.Minor, w.Major, w.Minor)
		}
	}
}

func eqInt64Ptr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// A container's own declared limit is what must bind inside the guest: it is
// the only input to the spec, so nothing can stamp over it and silently
// unbound the container.
func TestShapeMicroVM_KeepsDeclaredContainerLimits(t *testing.T) {
	const declared = 64 * 1024 * 1024
	spec := Build(Options{Container: &ateworkerpb.Container{ContainerSpec: &ateworkerpb.ContainerSpec{
		Args:      []string{"/app"},
		Resources: &ateworkerpb.ResourceRequirements{Limits: &ateworkerpb.Resources{MemoryBytes: declared}},
	}}})
	if err := ShapeMicroVM(spec, MicroVMOptions{ActorDirs: parityActorDirs, ContainerName: "app"}); err != nil {
		t.Fatalf("ShapeMicroVM() = %v", err)
	}

	if spec.Linux.Resources.Memory == nil || spec.Linux.Resources.Memory.Limit == nil {
		t.Fatal("memory limit = nil, want the declared 64Mi")
	}
	if v := *spec.Linux.Resources.Memory.Limit; v != declared {
		t.Errorf("memory limit = %d, want %d (the container's own declared limit)", v, declared)
	}
}

// A container that declares nothing must stay unbounded inside the guest: guest
// RAM is the real ceiling, and a cap equal to the whole guest can never bind.
func TestShapeMicroVM_LeavesUndeclaredContainerUnlimited(t *testing.T) {
	spec := Build(Options{Container: &ateworkerpb.Container{ContainerSpec: &ateworkerpb.ContainerSpec{Args: []string{"/app"}}}})
	if err := ShapeMicroVM(spec, MicroVMOptions{ActorDirs: parityActorDirs, ContainerName: "app"}); err != nil {
		t.Fatalf("ShapeMicroVM() = %v", err)
	}

	if m := spec.Linux.Resources.Memory; m != nil && m.Limit != nil && *m.Limit > 0 {
		t.Errorf("memory limit = %d, want unset for a container that declared none", *m.Limit)
	}
	if c := spec.Linux.Resources.CPU; c != nil && c.Quota != nil && *c.Quota > 0 {
		t.Errorf("cpu quota = %d, want unset for a container that declared none", *c.Quota)
	}
}

func TestShapeMicroVM_AllowsLowPortsInTheGuest(t *testing.T) {
	const portStart = "net.ipv4.ip_unprivileged_port_start"

	spec := Build(Options{Container: &ateworkerpb.Container{ContainerSpec: &ateworkerpb.ContainerSpec{Args: []string{"/app"}}}})
	if _, ok := spec.Linux.Sysctl[portStart]; ok {
		t.Errorf("Build() set %s; it must be micro-VM only", portStart)
	}
	if err := ShapeMicroVM(spec, MicroVMOptions{ActorDirs: parityActorDirs, ContainerName: "app"}); err != nil {
		t.Fatalf("ShapeMicroVM() = %v", err)
	}
	if v := spec.Linux.Sysctl[portStart]; v != "0" {
		t.Errorf("%s = %q, want \"0\"", portStart, v)
	}

	preset := Build(Options{Container: &ateworkerpb.Container{ContainerSpec: &ateworkerpb.ContainerSpec{Args: []string{"/app"}}}})
	preset.Linux.Sysctl = map[string]string{portStart: "1024"}
	if err := ShapeMicroVM(preset, MicroVMOptions{ActorDirs: parityActorDirs, ContainerName: "app"}); err != nil {
		t.Fatalf("ShapeMicroVM() = %v", err)
	}
	if v := preset.Linux.Sysctl[portStart]; v != "1024" {
		t.Errorf("%s = %q, want the caller's value kept", portStart, v)
	}
}

func TestShapeMicroVM_VolumesAreNodev(t *testing.T) {
	spec := Build(parityOptions)
	if err := ShapeMicroVM(spec, MicroVMOptions{ActorDirs: parityActorDirs, ContainerName: "app"}); err != nil {
		t.Fatal(err)
	}
	for _, dest := range parityMountPaths {
		i := slices.IndexFunc(spec.Mounts, func(m specs.Mount) bool { return m.Destination == dest })
		if i < 0 {
			t.Fatalf("no mount at %s", dest)
		}
		opts := spec.Mounts[i].Options
		for _, want := range []string{"rbind", "nodev"} {
			if !slices.Contains(opts, want) {
				t.Errorf("%s options = %v, want %s", dest, opts, want)
			}
		}
		// Setuid binaries and file capabilities on volumes work, as under
		// containerd and gVisor.
		if slices.Contains(opts, "nosuid") {
			t.Errorf("%s options = %v, want no nosuid", dest, opts)
		}
	}
}

func TestShapeMicroVM_AllowsPingWithoutNetRaw(t *testing.T) {
	const key = "net.ipv4.ping_group_range"
	spec := Build(Options{Container: &ateworkerpb.Container{ContainerSpec: &ateworkerpb.ContainerSpec{Args: []string{"/app"}}}})
	if err := ShapeMicroVM(spec, MicroVMOptions{ActorDirs: parityActorDirs, ContainerName: "app"}); err != nil {
		t.Fatal(err)
	}
	if v := spec.Linux.Sysctl[key]; v != "0 2147483647" {
		t.Errorf("%s = %q, want \"0 2147483647\"", key, v)
	}
}

func TestShapeMicroVM_MasksProcAndSys(t *testing.T) {
	spec := Build(parityOptions)
	if err := ShapeMicroVM(spec, MicroVMOptions{ActorDirs: parityActorDirs, ContainerName: "app"}); err != nil {
		t.Fatalf("ShapeMicroVM() = %v", err)
	}
	roTmpfs := []string{"ro", "nr_blocks=1", "nr_inodes=1"}
	for _, tc := range []struct {
		path     string
		readonly bool
		masked   bool
		mount    *specs.Mount
	}{
		{path: "/proc/sys", readonly: true},
		{path: "/proc/kcore", masked: true},
		{path: "/sys/firmware", mount: &specs.Mount{Destination: "/sys/firmware", Type: "tmpfs", Source: "tmpfs", Options: roTmpfs}},
		// Not in the guest kernel, so masking them would fail container start.
		{path: "/proc/asound"},
		{path: "/proc/scsi"},
		{path: "/sys/devices/virtual/powercap"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			if got := slices.Contains(spec.Linux.ReadonlyPaths, tc.path); got != tc.readonly {
				t.Errorf("in ReadonlyPaths = %v, want %v", got, tc.readonly)
			}
			if got := slices.Contains(spec.Linux.MaskedPaths, tc.path); got != tc.masked {
				t.Errorf("in MaskedPaths = %v, want %v", got, tc.masked)
			}
			var got *specs.Mount
			if i := slices.IndexFunc(spec.Mounts, func(m specs.Mount) bool { return m.Destination == tc.path }); i >= 0 {
				got = &spec.Mounts[i]
			}
			if !reflect.DeepEqual(got, tc.mount) {
				t.Errorf("mount = %+v, want %+v", got, tc.mount)
			}
		})
	}
}

func TestGuestMaskedDirPaths(t *testing.T) {
	for _, tc := range []struct {
		goarch string
		want   []string
	}{
		{goarch: "amd64", want: []string{"/sys/firmware", "/proc/acpi"}},
		{goarch: "arm64", want: []string{"/sys/firmware"}},
	} {
		t.Run(tc.goarch, func(t *testing.T) {
			if got := guestMaskedDirPaths(tc.goarch); !slices.Equal(got, tc.want) {
				t.Errorf("guestMaskedDirPaths(%q) = %v, want %v", tc.goarch, got, tc.want)
			}
		})
	}
}

func TestShapeMicroVM_SystemMounts(t *testing.T) {
	spec := Build(Options{Container: &ateworkerpb.Container{ContainerSpec: &ateworkerpb.ContainerSpec{Args: []string{"/app"}}}})
	if err := ShapeMicroVM(spec, MicroVMOptions{ActorDirs: parityActorDirs, ContainerName: "app"}); err != nil {
		t.Fatalf("ShapeMicroVM() = %v", err)
	}
	for _, want := range []specs.Mount{
		{Destination: "/proc", Type: "proc", Source: "proc", Options: []string{"nosuid", "noexec", "nodev"}},
		{Destination: "/dev", Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "strictatime", "mode=755", "size=65536k"}},
		{Destination: "/dev/pts", Type: "devpts", Source: "devpts", Options: []string{"nosuid", "noexec", "newinstance", "ptmxmode=0666", "mode=0620", "gid=5"}},
		{Destination: "/dev/mqueue", Type: "mqueue", Source: "mqueue", Options: []string{"nosuid", "noexec", "nodev"}},
		{Destination: "/dev/shm", Type: "tmpfs", Source: "shm", Options: []string{"nosuid", "noexec", "nodev", "mode=1777", "size=65536k"}},
		{Destination: "/sys", Type: "sysfs", Source: "sysfs", Options: []string{"nosuid", "noexec", "nodev", "ro"}},
		{Destination: "/tmp", Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "nodev", "mode=1777"}},
	} {
		if got := mountFor(t, spec, want.Destination); !reflect.DeepEqual(got, want) {
			t.Errorf("%s after ShapeMicroVM =\n%+v\nwant\n%+v", want.Destination, got, want)
		}
	}
}

// A privileged container gets the whole guest: every capability and device,
// no masks, and writable /sys and cgroups.
func TestShapeMicroVM_Privileged(t *testing.T) {
	spec := Build(parityOptions)
	if err := ShapeMicroVM(spec, MicroVMOptions{ActorDirs: parityActorDirs, ContainerName: "app", Privileged: true}); err != nil {
		t.Fatalf("ShapeMicroVM() = %v", err)
	}
	if got := len(spec.Process.Capabilities.Bounding); got != 41 {
		t.Errorf("bounding capabilities = %d, want 41", got)
	}
	if !slices.Equal(spec.Process.Capabilities.Effective, allCapabilities) {
		t.Errorf("effective capabilities = %v, want all", spec.Process.Capabilities.Effective)
	}
	if got := spec.Process.Capabilities.Inheritable; len(got) != 0 {
		t.Errorf("inheritable capabilities = %v, want empty (CVE-2022-24769)", got)
	}
	if len(spec.Linux.MaskedPaths) != 0 || len(spec.Linux.ReadonlyPaths) != 0 {
		t.Errorf("MaskedPaths = %v, ReadonlyPaths = %v, want both empty", spec.Linux.MaskedPaths, spec.Linux.ReadonlyPaths)
	}
	for _, m := range spec.Mounts {
		if slices.Contains(guestMaskedDirPaths(runtime.GOARCH), m.Destination) {
			t.Errorf("mount over masked directory %s, want none", m.Destination)
		}
		if m.Destination == "/sys" && slices.Contains(m.Options, "ro") {
			t.Errorf("/sys options = %v, want writable", m.Options)
		}
	}
	if !slices.ContainsFunc(spec.Mounts, func(m specs.Mount) bool { return m.Destination == "/sys/fs/cgroup" && m.Type == "cgroup2" }) {
		t.Error("no cgroup2 mount at /sys/fs/cgroup")
	}
	for _, path := range []string{"/dev/net/tun", "/dev/fuse"} {
		if !slices.ContainsFunc(spec.Linux.Devices, func(d specs.LinuxDevice) bool { return d.Path == path }) {
			t.Errorf("Linux.Devices = %+v, want %s", spec.Linux.Devices, path)
		}
	}
	if want := []specs.LinuxDeviceCgroup{{Allow: true, Access: "rwm"}}; !reflect.DeepEqual(spec.Linux.Resources.Devices, want) {
		t.Errorf("device cgroup = %+v, want %+v", spec.Linux.Resources.Devices, want)
	}
}

func TestCheckAndRejectPrivileged(t *testing.T) {
	ctr := func(name string, privileged bool) *ateworkerpb.Container {
		return &ateworkerpb.Container{Name: name, ContainerSpec: &ateworkerpb.ContainerSpec{Privileged: privileged}}
	}
	for _, tc := range []struct {
		name                  string
		containers            []*ateworkerpb.Container
		wantCheck, wantReject bool
	}{
		{name: "one plain container", containers: []*ateworkerpb.Container{ctr("a", false)}},
		{name: "two plain containers", containers: []*ateworkerpb.Container{ctr("a", false), ctr("b", false)}},
		{name: "one privileged container", containers: []*ateworkerpb.Container{ctr("a", true)}, wantReject: true},
		{name: "privileged with a sidecar", containers: []*ateworkerpb.Container{ctr("a", true), ctr("b", false)}, wantCheck: true, wantReject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := CheckPrivileged(tc.containers); (err != nil) != tc.wantCheck {
				t.Errorf("CheckPrivileged() = %v, want error %v", err, tc.wantCheck)
			}
			if err := RejectPrivileged(tc.containers); (err != nil) != tc.wantReject {
				t.Errorf("RejectPrivileged() = %v, want error %v", err, tc.wantReject)
			}
		})
	}
}

// FORK-ONLY(substrate-rl): an unmasked /proc has no masked or read-only paths,
// no tmpfs over the masked directories and a read-only cgroup2 mount, keeps
// /sys read-only and adds no capability. Every micro-VM container gets
// /dev/net/tun, once.
func TestShapeMicroVM_UnmaskedProcMount(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		unmasked, privileged bool
	}{
		{name: "default"},
		{name: "unmasked", unmasked: true},
		{name: "privileged and unmasked", unmasked: true, privileged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := Build(parityOptions)
			before := slices.Clone(spec.Process.Capabilities.Bounding)
			if err := ShapeMicroVM(spec, MicroVMOptions{ActorDirs: parityActorDirs, ContainerName: "app", UnmaskedProcMount: tc.unmasked, Privileged: tc.privileged}); err != nil {
				t.Fatalf("ShapeMicroVM() = %v", err)
			}
			open := tc.unmasked || tc.privileged
			if got := len(spec.Linux.MaskedPaths) == 0; got != open {
				t.Errorf("MaskedPaths = %v, want empty %v", spec.Linux.MaskedPaths, open)
			}
			if got := len(spec.Linux.ReadonlyPaths) == 0; got != open {
				t.Errorf("ReadonlyPaths = %v, want empty %v", spec.Linux.ReadonlyPaths, open)
			}
			hasMaskMount := slices.ContainsFunc(spec.Mounts, func(m specs.Mount) bool {
				return m.Type == "tmpfs" && slices.Contains(guestMaskedDirPaths(runtime.GOARCH), m.Destination)
			})
			if hasMaskMount == open {
				t.Errorf("tmpfs over masked directories = %v, want %v", hasMaskMount, !open)
			}
			var cgroups []specs.Mount
			for _, m := range spec.Mounts {
				if m.Destination == "/sys/fs/cgroup" {
					cgroups = append(cgroups, m)
				}
			}
			switch {
			case tc.privileged:
				if len(cgroups) != 1 || slices.Contains(cgroups[0].Options, "ro") {
					t.Errorf("cgroup mounts = %+v, want one writable", cgroups)
				}
			case tc.unmasked:
				if len(cgroups) != 1 || cgroups[0].Type != "cgroup2" || !slices.Contains(cgroups[0].Options, "ro") {
					t.Errorf("cgroup mounts = %+v, want one read-only cgroup2", cgroups)
				}
			default:
				if len(cgroups) != 0 {
					t.Errorf("cgroup mounts = %+v, want none", cgroups)
				}
			}
			if !tc.privileged {
				if sys := mountFor(t, spec, "/sys"); !slices.Contains(sys.Options, "ro") {
					t.Errorf("/sys options = %v, want read-only", sys.Options)
				}
				if !slices.Equal(spec.Process.Capabilities.Bounding, before) {
					t.Errorf("bounding capabilities = %v, want unchanged %v", spec.Process.Capabilities.Bounding, before)
				}
			}
			var tun int
			for _, d := range spec.Linux.Devices {
				if d.Path == "/dev/net/tun" && d.Major == 10 && d.Minor == 200 {
					tun++
				}
			}
			if tun != 1 {
				t.Errorf("/dev/net/tun devices = %d, want 1", tun)
			}
		})
	}
}

// FORK-ONLY(substrate-rl): a container with an unmasked /proc must be alone.
func TestCheckRootlessEngine(t *testing.T) {
	c := func(name string, unmasked bool) *ateworkerpb.Container {
		return &ateworkerpb.Container{Name: name, ContainerSpec: &ateworkerpb.ContainerSpec{UnmaskedProcMount: unmasked}}
	}
	if err := CheckRootlessEngine([]*ateworkerpb.Container{c("dind", true)}); err != nil {
		t.Errorf("alone: %v, want nil", err)
	}
	if err := CheckRootlessEngine([]*ateworkerpb.Container{c("a", false), c("b", false)}); err != nil {
		t.Errorf("two masked: %v, want nil", err)
	}
	if err := CheckRootlessEngine([]*ateworkerpb.Container{c("dind", true), c("side", false)}); err == nil {
		t.Error("unmasked with a sidecar: nil, want an error")
	}
}
