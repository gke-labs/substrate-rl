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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

const (
	ImageFormatRaw  = "Raw"
	ImageFormatVmdk = "Vmdk"
	IOEngineSync    = "Sync"

	GuestImagePmemID = "guest_image"
	DefaultIfaceID   = "eth0"
	DefaultGuestCID  = 3
)

type Client struct {
	http *http.Client
}

func NewClient(apiSocket string) *Client {
	return &Client{
		http: &http.Client{
			Transport: &http.Transport{
				DisableKeepAlives: true,
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", apiSocket)
				},
			},
		},
	}
}

func (c *Client) do(ctx context.Context, method, path string, body any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://localhost"+path, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: status %d: %s", method, path, resp.StatusCode, bytes.TrimSpace(msg))
	}
	return nil
}

func (c *Client) Put(ctx context.Context, path string, body any) error {
	return c.do(ctx, http.MethodPut, path, body)
}

func (c *Client) Patch(ctx context.Context, path string, body any) error {
	return c.do(ctx, http.MethodPatch, path, body)
}

type Pmem struct {
	ID         string `json:"id"`
	PathOnHost string `json:"path_on_host"`
	RootDevice bool   `json:"root_device"`
	ReadOnly   bool   `json:"read_only"`
}

type Drive struct {
	ID          string `json:"drive_id"`
	PathOnHost  string `json:"path_on_host"`
	RootDevice  bool   `json:"is_root_device"`
	ReadOnly    bool   `json:"is_read_only"`
	IOEngine    string `json:"io_engine,omitempty"`
	ImageFormat string `json:"image_format,omitempty"`
	Discard     bool   `json:"discard,omitempty"`
}

type BalloonConfig struct {
	AmountMiB         int  `json:"amount_mib"`
	DeflateOnOOM      bool `json:"deflate_on_oom"`
	FreePageReporting bool `json:"free_page_reporting,omitempty"`
}

// TokenBucket matches Firecracker's direct SerialConfig.rate_limiter schema.
type TokenBucket struct {
	Size         int64 `json:"size"`
	RefillTime   int64 `json:"refill_time"`
	OneTimeBurst int64 `json:"one_time_burst,omitempty"`
}

type SerialConfig struct {
	SerialOutPath string       `json:"serial_out_path,omitempty"`
	RateLimiter   *TokenBucket `json:"rate_limiter,omitempty"`
}

type BootConfig struct {
	VCPUs     int
	MemMiB    int
	CPUConfig json.RawMessage
	Kernel    string
	BootArgs  string
	Pmems     []Pmem
	Drives    []Drive
	TapName   string
	GuestMAC  string
	VsockPath string
	Balloon   *BalloonConfig
	Serial    *SerialConfig
}

type apiCall struct {
	path string
	body any
}

func (c *Client) ConfigureAndStart(ctx context.Context, cfg BootConfig) error {
	for _, call := range bootCalls(cfg) {
		if err := c.Put(ctx, call.path, call.body); err != nil {
			return err
		}
	}
	return nil
}

func bootCalls(cfg BootConfig) []apiCall {
	calls := []apiCall{
		{"/machine-config", map[string]any{
			"vcpu_count":        cfg.VCPUs,
			"mem_size_mib":      cfg.MemMiB,
			"smt":               false,
			"track_dirty_pages": true,
		}},
	}
	if len(cfg.CPUConfig) > 0 {
		calls = append(calls, apiCall{"/cpu-config", cfg.CPUConfig})
	}
	calls = append(calls, apiCall{"/boot-source", map[string]any{
		"kernel_image_path": cfg.Kernel,
		"boot_args":         cfg.BootArgs,
	}})
	if cfg.Serial != nil {
		calls = append(calls, apiCall{"/serial", cfg.Serial})
	}
	for _, p := range cfg.Pmems {
		calls = append(calls, apiCall{"/pmem/" + p.ID, p})
	}
	for _, d := range cfg.Drives {
		if d.IOEngine == "" {
			d.IOEngine = IOEngineSync
		}
		calls = append(calls, apiCall{"/drives/" + d.ID, d})
	}
	calls = append(calls,
		apiCall{"/network-interfaces/" + DefaultIfaceID, map[string]any{
			"iface_id":      DefaultIfaceID,
			"host_dev_name": cfg.TapName,
			"guest_mac":     cfg.GuestMAC,
		}},
		apiCall{"/vsock", map[string]any{
			"guest_cid": DefaultGuestCID,
			"uds_path":  cfg.VsockPath,
		}},
	)
	if cfg.Balloon != nil {
		calls = append(calls, apiCall{"/balloon", cfg.Balloon})
	}
	return append(calls,
		apiCall{"/entropy", map[string]any{}},
		apiCall{"/actions", map[string]any{"action_type": "InstanceStart"}},
	)
}

func (c *Client) Pause(ctx context.Context) error {
	return c.Patch(ctx, "/vm", map[string]any{"state": "Paused"})
}

func (c *Client) Resume(ctx context.Context) error {
	return c.Patch(ctx, "/vm", map[string]any{"state": "Resumed"})
}

func (c *Client) SnapshotDiff(ctx context.Context, vmstatePath, memPath string) error {
	return c.snapshot(ctx, "Diff", vmstatePath, memPath)
}

func (c *Client) SnapshotFull(ctx context.Context, vmstatePath, memPath string) error {
	return c.snapshot(ctx, "Full", vmstatePath, memPath)
}

func (c *Client) snapshot(ctx context.Context, kind, vmstatePath, memPath string) error {
	return c.Put(ctx, "/snapshot/create", map[string]any{
		"snapshot_type":       kind,
		"snapshot_path":       vmstatePath,
		"mem_file_path":       memPath,
		"sync_snapshot_files": false,
	})
}

type VsockOverride struct {
	UdsPath string `json:"uds_path"`
}

type NetworkOverride struct {
	IfaceID     string `json:"iface_id"`
	HostDevName string `json:"host_dev_name"`
}

type DriveOverride struct {
	DriveID    string `json:"drive_id"`
	PathOnHost string `json:"path_on_host"`
}

type PmemOverride struct {
	ID         string `json:"id"`
	PathOnHost string `json:"path_on_host"`
}

type MemBackend struct {
	BackendType string `json:"backend_type"`
	BackendPath string `json:"backend_path"`
}

type LoadSnapshotRequest struct {
	SnapshotPath     string            `json:"snapshot_path"`
	MemBackend       MemBackend        `json:"mem_backend"`
	TrackDirtyPages  bool              `json:"track_dirty_pages"`
	ResumeVM         bool              `json:"resume_vm"`
	ClockRealtime    bool              `json:"clock_realtime,omitempty"`
	VsockOverride    *VsockOverride    `json:"vsock_override,omitempty"`
	NetworkOverrides []NetworkOverride `json:"network_overrides,omitempty"`
	DriveOverrides   []DriveOverride   `json:"drive_overrides,omitempty"`
	PmemOverrides    []PmemOverride    `json:"pmem_overrides,omitempty"`
}

func (c *Client) LoadSnapshot(ctx context.Context, req LoadSnapshotRequest) error {
	if req.MemBackend.BackendType == "" {
		req.MemBackend.BackendType = "File"
	}
	return c.Put(ctx, "/snapshot/load", req)
}

func WaitReady(ctx context.Context, apiSocket string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if conn, err := net.Dial("unix", apiSocket); err == nil {
			_ = conn.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("firecracker api-socket %q not ready after %s", apiSocket, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Millisecond):
		}
	}
}
