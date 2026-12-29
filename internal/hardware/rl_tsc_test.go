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
	"testing"

	"go.ate.dev/substrate/api/ateapi/v1"
)

func TestFormatKVMTSCAttr(t *testing.T) {
	cases := []struct {
		name string
		info KVMTSCInfo
		want string
	}{
		{"scalable", KVMTSCInfo{ScalingSupported: true, TSCKHz: 2695946}, "scalable"},
		{"c3 2.70GHz exact khz", KVMTSCInfo{TSCKHz: 2699998}, "2699998khz"},
		{"n2 2.80GHz exact khz", KVMTSCInfo{TSCKHz: 2800256}, "2800256khz"},
		{"c4 2.30GHz exact khz", KVMTSCInfo{TSCKHz: 2300000}, "2300000khz"},
		{"n4 2.10GHz exact khz", KVMTSCInfo{TSCKHz: 2100000}, "2100000khz"},
		{"unavailable", KVMTSCInfo{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatKVMTSCAttr(tc.info); got != tc.want {
				t.Errorf("FormatKVMTSCAttr(%+v) = %q, want %q", tc.info, got, tc.want)
			}
		})
	}
}

func TestMatchesCompatKVMTSC(t *testing.T) {
	compat := func(tsc string) *ateapi.VersionedSandboxCompat {
		var attrs []*ateapi.AttributeEntry
		if tsc != "" {
			attrs = []*ateapi.AttributeEntry{
				{Key: AttrKVMTSC, Value: tsc},
			}
		}
		return &ateapi.VersionedSandboxCompat{
			SchemaVersion: SchemaVersionV1,
			Attributes:    attrs,
		}
	}

	cases := []struct {
		name      string
		workerVal string
		snapVal   string
		want      bool
	}{
		{"exact khz match", "2300000khz", "2300000khz", true},
		{"sub-ppm drift (n1 to c4)", "2300000khz", "2299998khz", true},
		{"sub-ppm drift (c4 to n1)", "2299998khz", "2300000khz", true},
		{"across half-MHz boundary within 200 ppm", "2699510khz", "2699490khz", true},
		{"exact 200 ppm below worker allowed", "2000000khz", "1999600khz", true},
		{"just over 200 ppm below worker rejected", "2000000khz", "1999599khz", false},
		{"c4 to n4 allowed via tsc_catchup", "2100000khz", "2300000khz", true},
		{"n4 to c4 rejected", "2300000khz", "2100000khz", false},
		{"n2 to c3 allowed via tsc_catchup", "2699998khz", "2800256khz", true},
		{"c3 to n2 rejected", "2800256khz", "2699998khz", false},
		{"wider faster-to-slower gap allowed via tsc_catchup", "2100000khz", "2800256khz", true},
		{"scalable worker restores non-scalable snapshot", "scalable", "2699998khz", true},
		{"scalable worker restores scalable snapshot", "scalable", "scalable", true},
		{"non-scalable worker rejects scalable snapshot", "2699998khz", "scalable", false},
		{"scalable worker rejects malformed snapshot", "scalable", "bogus", false},
		{"zero khz rejected", "0khz", "0khz", false},
		{"leading zero rejected", "02300000khz", "2300000khz", false},
		{"value over uint32 rejected", "4294967296khz", "4294967296khz", false},
		{"mhz unit rejected", "2700mhz", "2700mhz", false},
		{"snapshot without kvm_tsc matches worker with it", "2300000khz", "", true},
		{"snapshot with kvm_tsc rejected by worker without it", "", "2300000khz", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MatchesCompat(compat(tc.workerVal), compat(tc.snapVal)); got != tc.want {
				t.Errorf("MatchesCompat(worker=%q, snap=%q) = %v, want %v", tc.workerVal, tc.snapVal, got, tc.want)
			}
		})
	}
}
