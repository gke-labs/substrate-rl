//go:build linux && amd64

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

package hardware

import (
	"fmt"
	"math"
	"os"

	"golang.org/x/sys/unix"
)

const (
	kvmDevicePath = "/dev/kvm"

	kvmCreateVM       = 0xAE01
	kvmCheckExtension = 0xAE03
	kvmCreateVCPU     = 0xAE41
	kvmGetTSCKHz      = 0xAEA3

	kvmCapTSCControl = 60
	kvmCapGetTSCKHz  = 61
)

func kvmIoctl(fd int, req, arg uintptr) (int, error) {
	for {
		r1, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), req, arg)
		if errno == unix.EINTR {
			continue
		}
		if errno != 0 {
			return 0, errno
		}
		return int(r1), nil
	}
}

// ProbeKVMTSC queries /dev/kvm for KVM_CAP_TSC_CONTROL and, when hardware TSC
// scaling is unavailable, probes the host's KVM_GET_TSC_KHZ frequency on a
// temporary vCPU.
func ProbeKVMTSC() (KVMTSCInfo, error) {
	kvmFile, err := os.OpenFile(kvmDevicePath, os.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return KVMTSCInfo{}, fmt.Errorf("while opening %s: %w", kvmDevicePath, err)
	}
	defer kvmFile.Close()
	kvmFD := int(kvmFile.Fd())

	capCtrl, err := kvmIoctl(kvmFD, kvmCheckExtension, kvmCapTSCControl)
	if err != nil {
		return KVMTSCInfo{}, fmt.Errorf("while querying KVM_CAP_TSC_CONTROL: %w", err)
	}
	if capCtrl > 0 {
		return KVMTSCInfo{ScalingSupported: true}, nil
	}

	capGet, err := kvmIoctl(kvmFD, kvmCheckExtension, kvmCapGetTSCKHz)
	if err != nil {
		return KVMTSCInfo{}, fmt.Errorf("while querying KVM_CAP_GET_TSC_KHZ: %w", err)
	}
	if capGet <= 0 {
		return KVMTSCInfo{}, fmt.Errorf("KVM_CAP_TSC_CONTROL and KVM_CAP_GET_TSC_KHZ are both unavailable")
	}

	vmFD, err := kvmIoctl(kvmFD, kvmCreateVM, 0)
	if err != nil {
		return KVMTSCInfo{}, fmt.Errorf("while creating probe KVM VM: %w", err)
	}
	defer func() { _ = unix.Close(vmFD) }()

	vcpuFD, err := kvmIoctl(vmFD, kvmCreateVCPU, 0)
	if err != nil {
		return KVMTSCInfo{}, fmt.Errorf("while creating probe KVM vCPU: %w", err)
	}
	defer func() { _ = unix.Close(vcpuFD) }()

	khz, err := kvmIoctl(vcpuFD, kvmGetTSCKHz, 0)
	if err != nil {
		return KVMTSCInfo{}, fmt.Errorf("while querying KVM_GET_TSC_KHZ: %w", err)
	}
	if khz <= 0 || int64(khz) > math.MaxUint32 {
		return KVMTSCInfo{}, fmt.Errorf("unexpected KVM_GET_TSC_KHZ value %d", khz)
	}
	return KVMTSCInfo{ScalingSupported: false, TSCKHz: uint32(khz)}, nil
}
