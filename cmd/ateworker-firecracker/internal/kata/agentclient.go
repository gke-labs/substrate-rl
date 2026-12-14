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
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/containerd/ttrpc"
	specs "github.com/opencontainers/runtime-spec/specs-go"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/third_party/kata/agentpb"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	agentVsockPort        = 1024
	debugConsoleVsockPort = 1026
	agentServiceName      = "grpc.AgentService"
)

func DebugConsoleDump(ctx context.Context, vsockPath, cmd string) string {
	dctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	conn, br, err := dialHybridVsock(dctx, vsockPath, debugConsoleVsockPort)
	if err != nil {
		return "debug-console: " + err.Error()
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	// Split the sentinel with '' so the interactive PTY command echo does not match it.
	if _, err := fmt.Fprintf(conn, "{ %s ; } 2>&1; echo __ATE''_END__\n", cmd); err != nil {
		return "debug-console write: " + err.Error()
	}
	return readUntilSentinel(br, "__ATE_END__")
}

func readUntilSentinel(br *bufio.Reader, sentinel string) string {
	var out strings.Builder
	for {
		line, err := br.ReadString('\n')
		if strings.Contains(line, sentinel) {
			break
		}
		out.WriteString(line)
		if err != nil {
			break
		}
	}
	return out.String()
}

func dialHybridVsock(ctx context.Context, vsockPath string, port int) (net.Conn, *bufio.Reader, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", vsockPath)
	if err != nil {
		return nil, nil, fmt.Errorf("dialing hybrid vsock %q: %w", vsockPath, err)
	}
	dl, ok := ctx.Deadline()
	if !ok {
		dl = time.Now().Add(10 * time.Second)
	}
	_ = conn.SetDeadline(dl)
	if _, err := fmt.Fprintf(conn, "CONNECT %d\n", port); err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("hybrid vsock CONNECT: %w", err)
	}
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("hybrid vsock CONNECT response: %w", err)
	}
	if !strings.HasPrefix(line, "OK ") {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("hybrid vsock CONNECT refused: %q", strings.TrimSpace(line))
	}
	return conn, br, nil
}

type AgentClient struct {
	conn   net.Conn
	client *ttrpc.Client
}

func DialAgent(ctx context.Context, vsockPath string) (*AgentClient, error) {
	conn, _, err := dialHybridVsock(ctx, vsockPath, agentVsockPort)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return &AgentClient{conn: conn, client: ttrpc.NewClient(conn)}, nil
}

func (a *AgentClient) Close() error {
	err := a.client.Close()
	_ = a.conn.Close()
	return err
}

func (a *AgentClient) callEmpty(ctx context.Context, method string, req any) error {
	if err := a.client.Call(ctx, agentServiceName, method, req, &emptypb.Empty{}); err != nil {
		return fmt.Errorf("agent %s: %w", method, err)
	}
	return nil
}

func (a *AgentClient) CreateSandbox(ctx context.Context, req *agentpb.CreateSandboxRequest) error {
	return a.callEmpty(ctx, "CreateSandbox", req)
}

func (a *AgentClient) DestroySandbox(ctx context.Context) error {
	return a.callEmpty(ctx, "DestroySandbox", &agentpb.DestroySandboxRequest{})
}

func (a *AgentClient) CreateContainer(ctx context.Context, req *agentpb.CreateContainerRequest) error {
	return a.callEmpty(ctx, "CreateContainer", req)
}

func (a *AgentClient) CloseStdin(ctx context.Context, containerID, execID string) error {
	return a.callEmpty(ctx, "CloseStdin", &agentpb.CloseStdinRequest{
		ContainerId: containerID,
		ExecId:      execID,
	})
}

func (a *AgentClient) WriteStdin(ctx context.Context, containerID, execID string, data []byte) (uint32, error) {
	resp := &agentpb.WriteStreamResponse{}
	req := &agentpb.WriteStreamRequest{ContainerId: containerID, ExecId: execID, Data: data}
	if err := a.client.Call(ctx, agentServiceName, "WriteStdin", req, resp); err != nil {
		return 0, fmt.Errorf("agent WriteStdin %q: %w", containerID, err)
	}
	return resp.GetLen(), nil
}

func (a *AgentClient) StartContainer(ctx context.Context, containerID string) error {
	return a.callEmpty(ctx, "StartContainer", &agentpb.StartContainerRequest{ContainerId: containerID})
}

func (a *AgentClient) RemoveContainer(ctx context.Context, containerID string, timeout uint32) error {
	return a.callEmpty(ctx, "RemoveContainer", &agentpb.RemoveContainerRequest{
		ContainerId: containerID,
		Timeout:     timeout,
	})
}

func (a *AgentClient) StartRootfsContainer(ctx context.Context, cid string, spec *specs.Spec) error {
	pbSpec := SpecToAgentPB(spec)
	pbSpec.Root = &agentpb.Root{Path: GuestSharedRootfs(cid), Readonly: false}
	if pbSpec.Linux != nil {
		pbSpec.Linux.CgroupsPath = "/actor/" + cid
	}
	if err := a.CreateContainer(ctx, &agentpb.CreateContainerRequest{
		ContainerId: cid,
		ExecId:      cid,
		OCI:         pbSpec,
	}); err != nil {
		return fmt.Errorf("creating rootfs container %q: %w", cid, err)
	}
	// Close the agent's stdin pipe write end so workloads reading stdin see EOF instead of blocking.
	if err := a.CloseStdin(ctx, cid, cid); err != nil {
		return fmt.Errorf("closing stdin of rootfs container %q: %w", cid, err)
	}
	if err := a.StartContainer(ctx, cid); err != nil {
		return fmt.Errorf("starting rootfs container %q: %w", cid, err)
	}
	return nil
}

func (a *AgentClient) SetGuestDateTime(ctx context.Context, t time.Time) error {
	return a.callEmpty(ctx, "SetGuestDateTime", &agentpb.SetGuestDateTimeRequest{
		Sec:  t.Unix(),
		Usec: int64(t.Nanosecond() / 1000),
	})
}

func (a *AgentClient) ReseedRandomDev(ctx context.Context, data []byte) error {
	return a.callEmpty(ctx, "ReseedRandomDev", &agentpb.ReseedRandomDevRequest{Data: data})
}

func (a *AgentClient) CopyFile(ctx context.Context, req *agentpb.CopyFileRequest) error {
	return a.callEmpty(ctx, "CopyFile", req)
}

func (a *AgentClient) ExecProcess(ctx context.Context, req *agentpb.ExecProcessRequest) error {
	return a.callEmpty(ctx, "ExecProcess", req)
}

func (a *AgentClient) UpdateInterface(ctx context.Context, iface *agentpb.Interface) error {
	req := &agentpb.UpdateInterfaceRequest{Interface: iface}
	if err := a.client.Call(ctx, agentServiceName, "UpdateInterface", req, &agentpb.Interface{}); err != nil {
		return fmt.Errorf("agent UpdateInterface: %w", err)
	}
	return nil
}

func (a *AgentClient) UpdateRoutes(ctx context.Context, routes []*agentpb.Route) error {
	req := &agentpb.UpdateRoutesRequest{Routes: &agentpb.Routes{Routes: routes}}
	if err := a.client.Call(ctx, agentServiceName, "UpdateRoutes", req, &agentpb.Routes{}); err != nil {
		return fmt.Errorf("agent UpdateRoutes: %w", err)
	}
	return nil
}

func (a *AgentClient) AddARPNeighbors(ctx context.Context, neighbors []*agentpb.ARPNeighbor) error {
	return a.callEmpty(ctx, "AddARPNeighbors", &agentpb.AddARPNeighborsRequest{
		Neighbors: &agentpb.ARPNeighbors{ARPNeighbors: neighbors},
	})
}

func (a *AgentClient) SignalProcess(ctx context.Context, containerID, execID string, signal uint32) error {
	return a.callEmpty(ctx, "SignalProcess", &agentpb.SignalProcessRequest{
		ContainerId: containerID,
		ExecId:      execID,
		Signal:      signal,
	})
}

func (a *AgentClient) WaitProcess(ctx context.Context, containerID, execID string) (int32, error) {
	resp := &agentpb.WaitProcessResponse{}
	req := &agentpb.WaitProcessRequest{ContainerId: containerID, ExecId: execID}
	if err := a.client.Call(ctx, agentServiceName, "WaitProcess", req, resp); err != nil {
		return 0, fmt.Errorf("agent WaitProcess: %w", err)
	}
	return resp.GetStatus(), nil
}

func (a *AgentClient) ReadStdout(ctx context.Context, containerID, execID string, max uint32) ([]byte, error) {
	return a.readStream(ctx, "ReadStdout", containerID, execID, max)
}

func (a *AgentClient) ReadStderr(ctx context.Context, containerID, execID string, max uint32) ([]byte, error) {
	return a.readStream(ctx, "ReadStderr", containerID, execID, max)
}

func (a *AgentClient) readStream(ctx context.Context, method, containerID, execID string, max uint32) ([]byte, error) {
	resp := &agentpb.ReadStreamResponse{}
	req := &agentpb.ReadStreamRequest{ContainerId: containerID, ExecId: execID, Len: max}
	if err := a.client.Call(ctx, agentServiceName, method, req, resp); err != nil {
		return nil, err
	}
	return resp.GetData(), nil
}

func (a *AgentClient) StatsContainer(ctx context.Context, containerID string) (*agentpb.CgroupStats, error) {
	resp := &agentpb.StatsContainerResponse{}
	req := &agentpb.StatsContainerRequest{ContainerId: containerID}
	if err := a.client.Call(ctx, agentServiceName, "StatsContainer", req, resp); err != nil {
		return nil, fmt.Errorf("agent StatsContainer %q: %w", containerID, err)
	}
	return resp.GetCgroupStats(), nil
}

type StreamReader struct {
	ctx         context.Context
	ac          *AgentClient
	containerID string
	execID      string
	stderr      bool
}

func NewStdioReader(ctx context.Context, ac *AgentClient, containerID, execID string, stderr bool) *StreamReader {
	return &StreamReader{ctx: ctx, ac: ac, containerID: containerID, execID: execID, stderr: stderr}
}

func (r *StreamReader) Read(p []byte) (int, error) {
	var (
		data []byte
		err  error
	)
	if r.stderr {
		data, err = r.ac.ReadStderr(r.ctx, r.containerID, r.execID, uint32(len(p)))
	} else {
		data, err = r.ac.ReadStdout(r.ctx, r.containerID, r.execID, uint32(len(p)))
	}
	if err != nil {
		return 0, io.EOF
	}
	return copy(p, data), nil
}
