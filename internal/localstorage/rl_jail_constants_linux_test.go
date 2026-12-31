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

// FORK-ONLY(substrate-rl): verifies project-quota ID range parity with the
// Lean 4 jail/allocator golden table.

package localstorage

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestRLJailProjectIDConstantsMatchGolden(t *testing.T) {
	path := filepath.Join("..", "..", "cmd", "ateworker-firecracker", "testdata", "rl_jail_model.golden.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden table %s: %v", path, err)
	}
	var tbl struct {
		SchemaVersion int `json:"schema_version"`
		Constants     struct {
			ProjIDBase  uint32 `json:"proj_id_base"`
			ProjIDRange uint32 `json:"proj_id_range"`
		} `json:"constants"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&tbl); err != nil {
		t.Fatalf("decoding golden table: %v", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		t.Fatalf("unexpected trailing data in golden table: %v", err)
	}
	if tbl.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", tbl.SchemaVersion)
	}
	if tbl.Constants.ProjIDBase != projIDBase {
		t.Errorf("proj_id_base = %d, want %d", tbl.Constants.ProjIDBase, projIDBase)
	}
	if tbl.Constants.ProjIDRange != projIDRange {
		t.Errorf("proj_id_range = %d, want %d", tbl.Constants.ProjIDRange, projIDRange)
	}
}
