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

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseSMI(t *testing.T) {
	for _, tc := range []struct {
		name    string
		out     string
		want    []GPU
		wantErr bool
	}{
		{name: "one GPU", out: "Tesla T4, 580.178.04, 15360\n",
			want: []GPU{{Name: "Tesla T4", DriverVersion: "580.178.04", MemoryTotalMiB: "15360"}}},
		{name: "two GPUs", out: "NVIDIA L4, 580.178.04, 23034\nNVIDIA L4, 580.178.04, 23034",
			want: []GPU{
				{Name: "NVIDIA L4", DriverVersion: "580.178.04", MemoryTotalMiB: "23034"},
				{Name: "NVIDIA L4", DriverVersion: "580.178.04", MemoryTotalMiB: "23034"},
			}},
		{name: "empty output", out: "\n"},
		{name: "error text", out: "NVIDIA-SMI has failed because it couldn't communicate with the NVIDIA driver.", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseSMI(tc.out)
			if (err != nil) != tc.wantErr {
				t.Fatalf("parseSMI() error = %v, wantErr %v", err, tc.wantErr)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("parseSMI() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestListDevices(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"nvidiactl", "nvidia0", "nvidia-uvm", "null", "tty"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "nvidia-caps"), 0o700); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range listDevices(dir) {
		if d.Char {
			t.Errorf("%s: Char = true for a regular file", d.Path)
		}
		got = append(got, filepath.Base(d.Path))
	}
	if want := []string{"nvidia-uvm", "nvidia0", "nvidiactl"}; !reflect.DeepEqual(got, want) {
		t.Errorf("listDevices() = %v, want %v", got, want)
	}
}

func TestDriverRoot(t *testing.T) {
	empty, lib := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(lib, "libnvidia-ml.so.1"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := driverRoot(empty + string(os.PathListSeparator) + lib)
	if got.LibDir != lib || !got.Writable {
		t.Errorf("driverRoot() = %+v, want LibDir %q and Writable (a temp dir)", got, lib)
	}
	if got := driverRoot(empty); got.LibDir != "" || got.Writable {
		t.Errorf("driverRoot() with no library = %+v, want zero", got)
	}
}
