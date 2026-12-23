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

import "testing"

func TestFormatKVMTSCAttr(t *testing.T) {
	cases := []struct {
		name string
		info KVMTSCInfo
		want string
	}{
		{"scalable", KVMTSCInfo{ScalingSupported: true, TSCKHz: 2695946}, "scalable"},
		{"c3 2.70GHz slight drift", KVMTSCInfo{TSCKHz: 2699998}, "2700mhz"},
		{"n2 2.80GHz slight drift", KVMTSCInfo{TSCKHz: 2800256}, "2800mhz"},
		{"c4 2.30GHz exact", KVMTSCInfo{TSCKHz: 2300000}, "2300mhz"},
		{"n4 2.10GHz exact", KVMTSCInfo{TSCKHz: 2100000}, "2100mhz"},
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
