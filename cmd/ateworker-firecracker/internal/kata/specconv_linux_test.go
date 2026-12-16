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

package kata

import (
	"os"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
	specs "github.com/opencontainers/runtime-spec/specs-go"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/third_party/kata/agentpb"
	"google.golang.org/protobuf/testing/protocmp"
)

func TestSpecToAgentPB(t *testing.T) {
	if SpecToAgentPB(nil) != nil {
		t.Fatal("SpecToAgentPB(nil) != nil")
	}

	memLimit := int64(512 << 20)
	cpuShares := uint64(512)
	cpuQuota := int64(200000)
	major := int64(1)
	minor := int64(3)

	in := &specs.Spec{
		Version:     "1.0.2",
		Hostname:    "actor",
		Annotations: map[string]string{"k": "v"},
		Root:        &specs.Root{Path: "rootfs", Readonly: true},
		Process: &specs.Process{
			Args:            []string{"/bin/app", "--flag"},
			Env:             []string{"A=1"},
			Cwd:             "/work",
			NoNewPrivileges: true,
			User:            specs.User{UID: 1000, GID: 2000, AdditionalGids: []uint32{3000}, Username: "app"},
			Capabilities:    &specs.LinuxCapabilities{Bounding: []string{"CAP_NET_BIND_SERVICE"}},
			Rlimits:         []specs.POSIXRlimit{{Type: "RLIMIT_NOFILE", Soft: 1024, Hard: 4096}},
		},
		Mounts: []specs.Mount{
			{Destination: "/proc", Source: "proc", Type: "proc", Options: []string{"nosuid"}},
		},
		Linux: &specs.Linux{
			CgroupsPath:   "/actor/main",
			MaskedPaths:   []string{"/proc/kcore"},
			ReadonlyPaths: []string{"/proc/sys"},
			Sysctl:        map[string]string{"net.ipv4.ip_unprivileged_port_start": "0"},
			Namespaces: []specs.LinuxNamespace{
				{Type: specs.PIDNamespace, Path: "/proc/1/ns/pid"},
				{Type: specs.MountNamespace},
				{Type: specs.NetworkNamespace, Path: "/var/run/netns/actor"},
				{Type: specs.CgroupNamespace},
				{Type: specs.TimeNamespace},
				{Type: specs.UTSNamespace},
			},
			Resources: &specs.LinuxResources{
				Devices: []specs.LinuxDeviceCgroup{{Allow: true, Type: "c", Major: &major, Minor: &minor, Access: "rwm"}},
				Memory:  &specs.LinuxMemory{Limit: &memLimit},
				CPU:     &specs.LinuxCPU{Shares: &cpuShares, Quota: &cpuQuota},
			},
		},
	}

	got := SpecToAgentPB(in)
	if got.Hostname != "actor" || got.Version != "1.0.2" {
		t.Fatalf("basic fields mismatch: %+v", got)
	}
	if got.Process == nil || !slices.Equal(got.Process.Args, []string{"/bin/app", "--flag"}) || got.Process.User.UID != 1000 {
		t.Fatalf("process mismatch: %+v", got.Process)
	}
	if len(got.Mounts) != 1 || got.Mounts[0].Destination != "/proc" {
		t.Fatalf("mounts mismatch: %+v", got.Mounts)
	}
	var nsTypes []string
	for _, ns := range got.Linux.Namespaces {
		if ns.Path != "" {
			t.Errorf("namespace %q retained host path %q", ns.Type, ns.Path)
		}
		nsTypes = append(nsTypes, ns.Type)
	}
	wantNS := []string{"pid", "mount", "uts"}
	if !slices.Equal(nsTypes, wantNS) {
		t.Errorf("namespaces = %v, want %v", nsTypes, wantNS)
	}
	if got.Linux.Resources.Memory.Limit != memLimit {
		t.Errorf("memory limit = %d, want %d", got.Linux.Resources.Memory.Limit, memLimit)
	}
	if got.Linux.Resources.CPU.Quota != cpuQuota || got.Linux.Resources.CPU.Period != DefaultCPUPeriodUS {
		t.Errorf("cpu = %+v, want quota=%d period=%d", got.Linux.Resources.CPU, cpuQuota, DefaultCPUPeriodUS)
	}
	if len(got.Linux.Resources.Devices) != 1 || got.Linux.Resources.Devices[0].Major != 1 || got.Linux.Resources.Devices[0].Minor != 3 {
		t.Errorf("devices = %+v", got.Linux.Resources.Devices)
	}
}

// The agent creates the device nodes it is sent; a dropped list leaves the
// container without them.
func TestSpecToAgentPB_ForwardsDevices(t *testing.T) {
	mode := os.FileMode(0o666)
	got := SpecToAgentPB(&specs.Spec{
		Linux: &specs.Linux{Devices: []specs.LinuxDevice{{Path: "/dev/net/tun", Type: "c", Major: 10, Minor: 200, FileMode: &mode}}},
	})
	want := []*agentpb.LinuxDevice{{Path: "/dev/net/tun", Type: "c", Major: 10, Minor: 200, FileMode: 0o666}}
	if diff := cmp.Diff(want, got.GetLinux().GetDevices(), protocmp.Transform()); diff != "" {
		t.Errorf("Linux.Devices mismatch (-want +got):\n%s", diff)
	}
}
