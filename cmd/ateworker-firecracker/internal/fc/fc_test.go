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

package fc

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

type recordedReq struct {
	method string
	path   string
	body   map[string]any
}

func startFakeFCServer(t *testing.T) (string, *[]recordedReq) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "fc.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	var reqs []recordedReq
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			var m map[string]any
			if len(raw) > 0 {
				if err := json.Unmarshal(raw, &m); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
			}
			reqs = append(reqs, recordedReq{method: r.Method, path: r.URL.Path, body: m})
			w.WriteHeader(http.StatusNoContent)
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return sock, &reqs
}

func TestConfigureAndStartSchema(t *testing.T) {
	sock, reqs := startFakeFCServer(t)
	ctx := context.Background()
	if err := WaitReady(ctx, sock, time.Second); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
	client := NewClient(sock)
	err := client.ConfigureAndStart(ctx, BootConfig{
		VCPUs:    2,
		MemMiB:   512,
		Kernel:   "/assets/vmlinux",
		BootArgs: "pci=off root=/dev/pmem0p1",
		Serial: &SerialConfig{
			SerialOutPath: "/run/vc/vm/a/console.log",
			RateLimiter:   &TokenBucket{Size: 65536, RefillTime: 1000, OneTimeBurst: 65536},
		},
		Pmems: []Pmem{{
			ID:         GuestImagePmemID,
			PathOnHost: "/assets/rootfs.img",
			RootDevice: false,
			ReadOnly:   true,
		}},
		Drives: []Drive{
			{ID: "etc", PathOnHost: "/work/etc.erofs", ReadOnly: true},
			{ID: "lower0", PathOnHost: "/cache/image.vmdk", ReadOnly: true, ImageFormat: ImageFormatVmdk},
			{ID: "upper", PathOnHost: "/work/upper.ext4", ReadOnly: false, Discard: true},
		},
		TapName:   "tap0_kata",
		GuestMAC:  "02:a8:1e:00:00:02",
		VsockPath: "/run/vc/vm/a/clh.sock",
		Balloon:   &BalloonConfig{AmountMiB: 0, DeflateOnOOM: true, FreePageReporting: true},
	})
	if err != nil {
		t.Fatalf("ConfigureAndStart: %v", err)
	}

	wantPaths := []string{
		"/machine-config",
		"/boot-source",
		"/serial",
		"/pmem/guest_image",
		"/drives/etc",
		"/drives/lower0",
		"/drives/upper",
		"/network-interfaces/eth0",
		"/vsock",
		"/balloon",
		"/entropy",
		"/actions",
	}
	if len(*reqs) != len(wantPaths) {
		t.Fatalf("got %d calls, want %d: %+v", len(*reqs), len(wantPaths), *reqs)
	}
	for i, want := range wantPaths {
		if (*reqs)[i].path != want || (*reqs)[i].method != http.MethodPut {
			t.Errorf("call[%d] = %s %s, want PUT %s", i, (*reqs)[i].method, (*reqs)[i].path, want)
		}
	}

	// Verify /pmem/guest_image has alphanumeric+underscore ID, root_device=false, read_only=true.
	for _, id := range []string{GuestImagePmemID, DefaultIfaceID} {
		for _, r := range id {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_') {
				t.Errorf("Firecracker API resource ID %q contains disallowed char %q", id, r)
			}
		}
	}
	pmemBody := (*reqs)[3].body
	if pmemBody["root_device"] != false || pmemBody["read_only"] != true {
		t.Errorf("unexpected /pmem body: %+v", pmemBody)
	}
	// Verify /serial rate_limiter is a direct TokenBucket (size/refill_time, not bandwidth/ops).
	rl, ok := (*reqs)[2].body["rate_limiter"].(map[string]any)
	if !ok || rl["size"] != float64(65536) || rl["refill_time"] != float64(1000) {
		t.Errorf("unexpected /serial rate_limiter: %+v", (*reqs)[2].body)
	}
	// Verify VMDK drive uses Sync IO engine and image_format=Vmdk.
	vmdkBody := (*reqs)[5].body
	if vmdkBody["image_format"] != "Vmdk" || vmdkBody["io_engine"] != "Sync" || vmdkBody["is_read_only"] != true {
		t.Errorf("unexpected VMDK drive body: %+v", vmdkBody)
	}
	// Verify writable upper drive sets discard=true.
	upperBody := (*reqs)[6].body
	if upperBody["discard"] != true || upperBody["is_read_only"] != false {
		t.Errorf("unexpected upper drive body: %+v", upperBody)
	}
	// Verify /balloon enables free_page_reporting.
	balloonBody := (*reqs)[9].body
	if balloonBody["free_page_reporting"] != true || balloonBody["deflate_on_oom"] != true {
		t.Errorf("unexpected /balloon body: %+v", balloonBody)
	}
}

func TestConfigureAndStartWithCPUConfig(t *testing.T) {
	sock, reqs := startFakeFCServer(t)
	ctx := context.Background()
	client := NewClient(sock)

	err := client.ConfigureAndStart(ctx, BootConfig{
		VCPUs:     2,
		MemMiB:    512,
		CPUConfig: json.RawMessage(`{"cpuid_modifiers":[{"leaf":"0x1","subleaf":"0x0","flags":0,"modifiers":[]}],"msr_modifiers":[]}`),
		Kernel:    "/assets/vmlinux",
		BootArgs:  "pci=off",
		TapName:   "tap0_kata",
		GuestMAC:  "02:a8:1e:00:00:02",
		VsockPath: "/run/vc/vm/a/clh.sock",
	})
	if err != nil {
		t.Fatalf("ConfigureAndStart: %v", err)
	}
	if len(*reqs) < 3 {
		t.Fatalf("got %d calls, want at least 3", len(*reqs))
	}
	if (*reqs)[0].path != "/machine-config" || (*reqs)[1].path != "/cpu-config" || (*reqs)[2].path != "/boot-source" {
		t.Fatalf("got call order [%s, %s, %s], want [/machine-config, /cpu-config, /boot-source]",
			(*reqs)[0].path, (*reqs)[1].path, (*reqs)[2].path)
	}
	if (*reqs)[1].method != http.MethodPut {
		t.Errorf("/cpu-config method = %s, want PUT", (*reqs)[1].method)
	}
	if _, ok := (*reqs)[1].body["cpuid_modifiers"]; !ok {
		t.Errorf("missing cpuid_modifiers in /cpu-config body: %+v", (*reqs)[1].body)
	}
}

func TestSnapshotAndLoadOverrides(t *testing.T) {
	sock, reqs := startFakeFCServer(t)
	ctx := context.Background()
	client := NewClient(sock)

	if err := client.Pause(ctx); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if err := client.SnapshotDiff(ctx, "/snap/fc-vmstate", "/snap/memory-ranges"); err != nil {
		t.Fatalf("SnapshotDiff: %v", err)
	}
	if err := client.SnapshotFull(ctx, "/snap/fc-vmstate", "/snap/memory-ranges"); err != nil {
		t.Fatalf("SnapshotFull: %v", err)
	}
	if err := client.LoadSnapshot(ctx, LoadSnapshotRequest{
		SnapshotPath:    "/snap/fc-vmstate",
		MemBackend:      MemBackend{BackendPath: "/snap/memory-ranges"},
		TrackDirtyPages: true,
		ResumeVM:        false,
		ClockRealtime:   true,
		VsockOverride:   &VsockOverride{UdsPath: "/run/vc/vm/b/clh.sock"},
		NetworkOverrides: []NetworkOverride{{
			IfaceID:     "eth0",
			HostDevName: "tap0_kata",
		}},
		DriveOverrides: []DriveOverride{{
			DriveID:    "upper",
			PathOnHost: "/actors/b/upper.ext4",
		}},
		PmemOverrides: []PmemOverride{{
			ID:         GuestImagePmemID,
			PathOnHost: "/actors/b/rootfs.img",
		}},
	}); err != nil {
		t.Fatalf("LoadSnapshot: %v", err)
	}
	if err := client.Resume(ctx); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	loadBody := (*reqs)[3].body
	if loadBody["clock_realtime"] != true || loadBody["track_dirty_pages"] != true {
		t.Errorf("unexpected load flags: %+v", loadBody)
	}
	vsock, ok := loadBody["vsock_override"].(map[string]any)
	if !ok || vsock["uds_path"] != "/run/vc/vm/b/clh.sock" {
		t.Errorf("unexpected vsock_override: %+v", loadBody["vsock_override"])
	}
	pmems, ok := loadBody["pmem_overrides"].([]any)
	if !ok || len(pmems) != 1 || pmems[0].(map[string]any)["id"] != GuestImagePmemID {
		t.Errorf("unexpected pmem_overrides: %+v", loadBody["pmem_overrides"])
	}
	drives, ok := loadBody["drive_overrides"].([]any)
	if !ok || len(drives) != 1 || drives[0].(map[string]any)["drive_id"] != "upper" {
		t.Errorf("unexpected drive_overrides: %+v", loadBody["drive_overrides"])
	}
}
