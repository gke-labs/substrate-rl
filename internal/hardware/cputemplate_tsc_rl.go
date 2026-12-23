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

import "fmt"

const (
	// AttrKVMTSC records the worker's KVM TSC scaling capability for microVM
	// memory snapshots: "scalable" when KVM_CAP_TSC_CONTROL is available, or
	// the host's nominal TSC frequency rounded to the nearest MHz (e.g.
	// "2700mhz") when hardware TSC scaling is unavailable.
	AttrKVMTSC = "kvm_tsc"

	// KVMTSCScalable is the AttrKVMTSC value reported when hardware KVM TSC
	// scaling (KVM_CAP_TSC_CONTROL) is supported on the host.
	KVMTSCScalable = "scalable"
)

// KVMTSCInfo describes the host KVM subsystem's TSC scaling capability and
// nominal TSC frequency.
type KVMTSCInfo struct {
	ScalingSupported bool
	TSCKHz           uint32
}

// FormatKVMTSCAttr formats info into the AttrKVMTSC compatibility attribute
// value, or returns "" if TSC information is unavailable.
func FormatKVMTSCAttr(info KVMTSCInfo) string {
	if info.ScalingSupported {
		return KVMTSCScalable
	}
	if info.TSCKHz == 0 {
		return ""
	}
	mhz := (uint64(info.TSCKHz) + 500) / 1000
	return fmt.Sprintf("%dmhz", mhz)
}
