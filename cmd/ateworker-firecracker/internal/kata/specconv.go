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
	specs "github.com/opencontainers/runtime-spec/specs-go"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/third_party/kata/agentpb"
)

const DefaultCPUPeriodUS = 100000

func SpecToAgentPB(s *specs.Spec) *agentpb.Spec {
	if s == nil {
		return nil
	}
	out := &agentpb.Spec{
		Version:     s.Version,
		Hostname:    s.Hostname,
		Annotations: s.Annotations,
	}
	if s.Process != nil {
		out.Process = processToAgentPB(s.Process)
	}
	if s.Root != nil {
		out.Root = &agentpb.Root{Path: s.Root.Path, Readonly: s.Root.Readonly}
	}
	for _, m := range s.Mounts {
		out.Mounts = append(out.Mounts, &agentpb.Mount{
			Destination: m.Destination,
			Source:      m.Source,
			Type:        m.Type,
			Options:     m.Options,
		})
	}
	if s.Linux != nil {
		out.Linux = linuxToAgentPB(s.Linux)
	}
	return out
}

func processToAgentPB(src *specs.Process) *agentpb.Process {
	p := &agentpb.Process{
		Args:            src.Args,
		Env:             src.Env,
		Cwd:             src.Cwd,
		NoNewPrivileges: src.NoNewPrivileges,
		User: &agentpb.User{
			UID:            src.User.UID,
			GID:            src.User.GID,
			AdditionalGids: src.User.AdditionalGids,
			Username:       src.User.Username,
		},
	}
	if c := src.Capabilities; c != nil {
		p.Capabilities = &agentpb.LinuxCapabilities{
			Bounding:    c.Bounding,
			Effective:   c.Effective,
			Inheritable: c.Inheritable,
			Permitted:   c.Permitted,
			Ambient:     c.Ambient,
		}
	}
	for _, rl := range src.Rlimits {
		p.Rlimits = append(p.Rlimits, &agentpb.POSIXRlimit{
			Type: rl.Type, Hard: rl.Hard, Soft: rl.Soft,
		})
	}
	return p
}

func linuxToAgentPB(src *specs.Linux) *agentpb.Linux {
	l := &agentpb.Linux{
		CgroupsPath:   src.CgroupsPath,
		MaskedPaths:   src.MaskedPaths,
		ReadonlyPaths: src.ReadonlyPaths,
		Sysctl:        src.Sysctl,
	}
	for _, d := range src.Devices {
		ld := &agentpb.LinuxDevice{Path: d.Path, Type: d.Type, Major: d.Major, Minor: d.Minor}
		if d.FileMode != nil {
			ld.FileMode = uint32(*d.FileMode)
		}
		if d.UID != nil {
			ld.UID = *d.UID
		}
		if d.GID != nil {
			ld.GID = *d.GID
		}
		l.Devices = append(l.Devices, ld)
	}
	for _, ns := range src.Namespaces {
		// Drop host-managed or guest-unsupported namespaces; clear host Path so kata-agent creates them in-guest.
		switch ns.Type {
		case specs.NetworkNamespace, specs.CgroupNamespace, specs.TimeNamespace:
			continue
		}
		l.Namespaces = append(l.Namespaces, &agentpb.LinuxNamespace{Type: string(ns.Type)})
	}
	if src.Resources != nil {
		l.Resources = resourcesToAgentPB(src.Resources)
	}
	return l
}

func resourcesToAgentPB(r *specs.LinuxResources) *agentpb.LinuxResources {
	res := &agentpb.LinuxResources{}
	for _, d := range r.Devices {
		dc := &agentpb.LinuxDeviceCgroup{Allow: d.Allow, Type: d.Type, Access: d.Access}
		if d.Major != nil {
			dc.Major = *d.Major
		}
		if d.Minor != nil {
			dc.Minor = *d.Minor
		}
		res.Devices = append(res.Devices, dc)
	}
	if r.Memory != nil && r.Memory.Limit != nil {
		res.Memory = &agentpb.LinuxMemory{Limit: *r.Memory.Limit}
	}
	if r.CPU != nil {
		res.CPU = cpuToAgentPB(r.CPU)
	}
	return res
}

func cpuToAgentPB(src *specs.LinuxCPU) *agentpb.LinuxCPU {
	cpu := &agentpb.LinuxCPU{}
	if src.Shares != nil {
		cpu.Shares = *src.Shares
	}
	if src.Quota != nil && *src.Quota > 0 {
		cpu.Quota = *src.Quota
		cpu.Period = DefaultCPUPeriodUS
	}
	if src.Period != nil && *src.Period > 0 {
		cpu.Period = *src.Period
	}
	return cpu
}
