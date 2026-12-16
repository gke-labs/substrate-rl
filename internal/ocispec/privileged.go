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
	"os"
	"slices"

	"github.com/opencontainers/runtime-spec/specs-go"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

// allCapabilities is every capability of the guest kernel, CAP_CHOWN (0) to
// CAP_CHECKPOINT_RESTORE (40).
var allCapabilities = []string{
	"CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_DAC_READ_SEARCH", "CAP_FOWNER",
	"CAP_FSETID", "CAP_KILL", "CAP_SETGID", "CAP_SETUID", "CAP_SETPCAP",
	"CAP_LINUX_IMMUTABLE", "CAP_NET_BIND_SERVICE", "CAP_NET_BROADCAST",
	"CAP_NET_ADMIN", "CAP_NET_RAW", "CAP_IPC_LOCK", "CAP_IPC_OWNER",
	"CAP_SYS_MODULE", "CAP_SYS_RAWIO", "CAP_SYS_CHROOT", "CAP_SYS_PTRACE",
	"CAP_SYS_PACCT", "CAP_SYS_ADMIN", "CAP_SYS_BOOT", "CAP_SYS_NICE",
	"CAP_SYS_RESOURCE", "CAP_SYS_TIME", "CAP_SYS_TTY_CONFIG", "CAP_MKNOD",
	"CAP_LEASE", "CAP_AUDIT_WRITE", "CAP_AUDIT_CONTROL", "CAP_SETFCAP",
	"CAP_MAC_OVERRIDE", "CAP_MAC_ADMIN", "CAP_SYSLOG", "CAP_WAKE_ALARM",
	"CAP_BLOCK_SUSPEND", "CAP_AUDIT_READ", "CAP_PERFMON", "CAP_BPF",
	"CAP_CHECKPOINT_RESTORE",
}

// shapePrivileged gives a micro-VM container the whole guest, as a privileged
// container gets the whole host under runc: every capability, every device, no
// masked or read-only paths, a writable /sys, and a writable cgroup2 mount of
// the container's cgroup namespace. It adds /dev/net/tun and /dev/fuse, which
// container engines use, since /dev is a fresh tmpfs.
func shapePrivileged(spec *specs.Spec) {
	if spec.Process != nil {
		// Inheritable stays empty, as runc and containerd leave it for
		// privileged containers since CVE-2022-24769. The capabilities reach
		// only a process running as uid 0, as in any container.
		spec.Process.Capabilities = &specs.LinuxCapabilities{
			Bounding:  slices.Clone(allCapabilities),
			Effective: slices.Clone(allCapabilities),
			Permitted: slices.Clone(allCapabilities),
		}
	}
	spec.Linux.MaskedPaths = nil
	spec.Linux.ReadonlyPaths = nil
	for i := range spec.Mounts {
		if spec.Mounts[i].Destination == "/sys" {
			spec.Mounts[i].Options = slices.DeleteFunc(slices.Clone(spec.Mounts[i].Options), func(o string) bool { return o == "ro" })
		}
	}
	spec.Mounts = append(spec.Mounts, specs.Mount{Destination: "/sys/fs/cgroup", Type: "cgroup2", Source: "cgroup2", Options: []string{"nosuid", "noexec", "nodev", "rw"}})
	mode := os.FileMode(0o666)
	spec.Linux.Devices = append(spec.Linux.Devices,
		specs.LinuxDevice{Path: "/dev/net/tun", Type: "c", Major: 10, Minor: 200, FileMode: &mode},
		specs.LinuxDevice{Path: "/dev/fuse", Type: "c", Major: 10, Minor: 229, FileMode: &mode},
	)
	if spec.Linux.Resources == nil {
		spec.Linux.Resources = &specs.LinuxResources{}
	}
	spec.Linux.Resources.Devices = []specs.LinuxDeviceCgroup{{Allow: true, Access: "rwm"}}
}

// CheckPrivileged fails a micro-VM actor whose privileged container shares the
// guest with other containers, since root in it is root in the guest kernel.
func CheckPrivileged(containers []*ateworkerpb.Container) error {
	if len(containers) < 2 {
		return nil
	}
	for _, c := range containers {
		if c.GetContainerSpec().GetPrivileged() {
			return apierror.InvalidArgument("container %q is privileged, so it must be the actor's only container", c.GetName())
		}
	}
	return nil
}

// RejectPrivileged fails an actor with a privileged container on a sandbox
// class that cannot give it a whole guest.
func RejectPrivileged(containers []*ateworkerpb.Container) error {
	for _, c := range containers {
		if c.GetContainerSpec().GetPrivileged() {
			return apierror.FailedPrecondition("container %q is privileged, which needs a micro-VM sandbox class", c.GetName())
		}
	}
	return nil
}
