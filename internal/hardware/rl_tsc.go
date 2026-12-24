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
	"strconv"
	"strings"
)

const (
	// AttrKVMTSC records the worker's KVM TSC scaling capability for microVM
	// memory snapshots: "scalable" when KVM_CAP_TSC_CONTROL is available, or
	// the host's exact KVM_GET_TSC_KHZ frequency (e.g. "2699998khz") when
	// hardware TSC scaling is unavailable.
	AttrKVMTSC = "kvm_tsc"

	// KVMTSCScalable is the AttrKVMTSC value reported when hardware KVM TSC
	// scaling (KVM_CAP_TSC_CONTROL) is supported on the host.
	KVMTSCScalable = "scalable"

	// kvmTSCTolerancePPM is the maximum relative amount by which a snapshot's
	// TSC frequency may sit below a non-scalable destination worker's host TSC
	// frequency, kept conservatively below Linux KVM's default 250 ppm
	// tsc_tolerance_ppm. Higher snapshot frequencies (snapKHz >= workerKHz)
	// are accepted without an upper cap so faster-to-slower MEMORY restores
	// stay available via Linux KVM software tsc_catchup.
	kvmTSCTolerancePPM = 200

	kvmTSCKHzSuffix = "khz"
)

// KVMTSCInfo describes the host KVM subsystem's TSC scaling capability and
// nominal TSC frequency.
type KVMTSCInfo struct {
	ScalingSupported bool
	TSCKHz           uint32
}

// FormatKVMTSCAttr formats info into the AttrKVMTSC compatibility attribute
// value, or returns "" if TSC information is not applicable or unavailable.
func FormatKVMTSCAttr(info KVMTSCInfo) string {
	if info.ScalingSupported {
		return KVMTSCScalable
	}
	if info.TSCKHz == 0 {
		return ""
	}
	return fmt.Sprintf("%d%s", info.TSCKHz, kvmTSCKHzSuffix)
}

func parseKVMTSCKHz(val string) (uint64, bool) {
	num, ok := strings.CutSuffix(val, kvmTSCKHzSuffix)
	if !ok || num == "" || num[0] == '0' {
		return 0, false
	}
	khz, err := strconv.ParseUint(num, 10, 32)
	if err != nil || khz == 0 {
		return 0, false
	}
	return khz, true
}

// kvmTSCSatisfied reports whether a worker's AttrKVMTSC value can memory-restore
// a snapshot stamped with snapVal. A scalable worker restores any valid
// snapshot. Two non-scalable hosts match when snapKHz >= workerKHz (handled by
// Linux KVM software tsc_catchup) or when snapKHz sits within
// kvmTSCTolerancePPM below workerKHz.
func kvmTSCSatisfied(workerVal, snapVal string) bool {
	var snapKHz uint64
	if snapVal != KVMTSCScalable {
		var ok bool
		snapKHz, ok = parseKVMTSCKHz(snapVal)
		if !ok {
			return false
		}
	}
	if workerVal == KVMTSCScalable {
		return true
	}
	if snapVal == KVMTSCScalable {
		return false
	}
	workerKHz, ok := parseKVMTSCKHz(workerVal)
	if !ok {
		return false
	}
	if snapKHz >= workerKHz {
		return true
	}
	// Both values are parsed as uint32, so multiplying by 1_000_000 cannot
	// overflow uint64.
	const ppmScale = 1_000_000
	return (workerKHz-snapKHz)*ppmScale <= kvmTSCTolerancePPM*workerKHz
}
