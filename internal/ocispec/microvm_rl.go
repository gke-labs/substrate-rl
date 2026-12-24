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

// FORK-ONLY(substrate-rl): rootless container engines in micro-VM actors.

package ocispec

import (
	"os"
	"runtime"
	"slices"

	"github.com/opencontainers/runtime-spec/specs-go"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

// shapeRootlessEngine gives a non-privileged container what a rootless
// container engine needs, after ShapeMicroVM applied the masks.
//
// Every micro-VM container gets /dev/net/tun, as every gVisor container has.
// Creating an interface needs CAP_NET_ADMIN over a network namespace, which
// containers can't add, so it works only in a namespace the process owns,
// such as a rootless engine's slirp4netns or pasta.
//
// With UnmaskedProcMount the container has no masked or read-only paths and
// no tmpfs over the masked directories, so the engine can mount a fresh
// procfs and sysfs. /sys itself stays read-only. A read-only cgroup2 mount
// lets a rootless runc start containers. Kata gives the container no user
// namespace, so uid 0 in it can then write /proc/sys, including
// kernel.core_pattern, which runs a helper as root in the guest:
// CheckRootlessEngine keeps such a container alone in its actor.
func shapeRootlessEngine(spec *specs.Spec, o MicroVMOptions) {
	if o.Privileged {
		// shapePrivileged gives the whole guest, /dev/net/tun included.
		return
	}
	tunMode := os.FileMode(0o666)
	spec.Linux.Devices = append(spec.Linux.Devices, specs.LinuxDevice{Path: "/dev/net/tun", Type: "c", Major: 10, Minor: 200, FileMode: &tunMode})
	if !o.UnmaskedProcMount {
		return
	}
	spec.Linux.MaskedPaths = nil
	spec.Linux.ReadonlyPaths = nil
	masked := guestMaskedDirPaths(runtime.GOARCH)
	spec.Mounts = slices.DeleteFunc(spec.Mounts, func(m specs.Mount) bool {
		return m.Type == "tmpfs" && slices.Contains(masked, m.Destination)
	})
	spec.Mounts = append(spec.Mounts, specs.Mount{Destination: "/sys/fs/cgroup", Type: "cgroup2", Source: "cgroup2", Options: []string{"nosuid", "noexec", "nodev", "ro"}})
}

// CheckRootlessEngine rejects an actor in which a container with an unmasked
// /proc shares the micro-VM with other containers: uid 0 in it can become
// root in the guest through /proc/sys.
func CheckRootlessEngine(containers []*ateworkerpb.Container) error {
	if len(containers) < 2 {
		return nil
	}
	for _, c := range containers {
		if c.GetContainerSpec().GetUnmaskedProcMount() {
			return apierror.InvalidArgument("container %q has an unmasked /proc, so it must be the actor's only container", c.GetName())
		}
	}
	return nil
}
