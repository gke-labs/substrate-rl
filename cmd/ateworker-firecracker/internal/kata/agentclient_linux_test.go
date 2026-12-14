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
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/containerd/ttrpc"
	specs "github.com/opencontainers/runtime-spec/specs-go"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/third_party/kata/agentpb"
	"google.golang.org/protobuf/types/known/emptypb"
)

type fakeAgent struct {
	mu          sync.Mutex
	calls       []string
	lastCreate  *agentpb.CreateContainerRequest
	lastClock   *agentpb.SetGuestDateTimeRequest
	lastReseed  []byte
	lastCopy    *agentpb.CopyFileRequest
	stdoutReads int
	stderrReads int
}

func (f *fakeAgent) record(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
}

func (f *fakeAgent) register(srv *ttrpc.Server) {
	srv.Register(agentServiceName, map[string]ttrpc.Method{
		"CreateSandbox": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.CreateSandboxRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			f.record("CreateSandbox")
			return &emptypb.Empty{}, nil
		},
		"DestroySandbox": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.DestroySandboxRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			f.record("DestroySandbox")
			return &emptypb.Empty{}, nil
		},
		"CreateContainer": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.CreateContainerRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			f.mu.Lock()
			f.calls = append(f.calls, "CreateContainer:"+req.ContainerId)
			f.lastCreate = &req
			f.mu.Unlock()
			return &emptypb.Empty{}, nil
		},
		"CloseStdin": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.CloseStdinRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			f.record("CloseStdin:" + req.ContainerId)
			return &emptypb.Empty{}, nil
		},
		"WriteStdin": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.WriteStreamRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			f.record("WriteStdin")
			return &agentpb.WriteStreamResponse{Len: uint32(len(req.Data))}, nil
		},
		"StartContainer": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.StartContainerRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			f.record("StartContainer:" + req.ContainerId)
			return &emptypb.Empty{}, nil
		},
		"RemoveContainer": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.RemoveContainerRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			f.record("RemoveContainer:" + req.ContainerId)
			return &emptypb.Empty{}, nil
		},
		"SetGuestDateTime": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.SetGuestDateTimeRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			f.mu.Lock()
			f.calls = append(f.calls, "SetGuestDateTime")
			f.lastClock = &req
			f.mu.Unlock()
			return &emptypb.Empty{}, nil
		},
		"ReseedRandomDev": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.ReseedRandomDevRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			f.mu.Lock()
			f.calls = append(f.calls, "ReseedRandomDev")
			f.lastReseed = slices.Clone(req.Data)
			f.mu.Unlock()
			return &emptypb.Empty{}, nil
		},
		"CopyFile": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.CopyFileRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			f.mu.Lock()
			f.calls = append(f.calls, "CopyFile")
			f.lastCopy = &req
			f.mu.Unlock()
			return &emptypb.Empty{}, nil
		},
		"WaitProcess": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.WaitProcessRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			f.record("WaitProcess:" + req.ContainerId)
			return &agentpb.WaitProcessResponse{Status: 42}, nil
		},
		"ReadStdout": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.ReadStreamRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			f.stdoutReads++
			if f.stdoutReads == 1 {
				return &agentpb.ReadStreamResponse{Data: []byte("hello-out")}, nil
			}
			return nil, errors.New("eof")
		},
		"ReadStderr": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.ReadStreamRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			f.stderrReads++
			if f.stderrReads == 1 {
				return &agentpb.ReadStreamResponse{Data: []byte("hello-err")}, nil
			}
			return nil, errors.New("eof")
		},
		"StatsContainer": func(_ context.Context, unmarshal func(any) error) (any, error) {
			var req agentpb.StatsContainerRequest
			if err := unmarshal(&req); err != nil {
				return nil, err
			}
			f.record("StatsContainer:" + req.ContainerId)
			return &agentpb.StatsContainerResponse{
				CgroupStats: &agentpb.CgroupStats{
					PidsStats: &agentpb.PidsStats{Current: 7},
				},
			}, nil
		},
	})
}

type chanListener struct {
	addr      net.Addr
	conns     chan net.Conn
	closed    chan struct{}
	closeOnce sync.Once
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *chanListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}
func (l *chanListener) Addr() net.Addr { return l.addr }

func startFakeHybridVsock(t *testing.T, agent *fakeAgent) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "vsock.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := ttrpc.NewServer()
	if err != nil {
		t.Fatal(err)
	}
	agent.register(srv)
	ttrpcLn := &chanListener{addr: ln.Addr(), conns: make(chan net.Conn, 8), closed: make(chan struct{})}
	go func() { _ = srv.Serve(context.Background(), ttrpcLn) }()

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				br := bufio.NewReader(conn)
				line, err := br.ReadString('\n')
				if err != nil {
					_ = conn.Close()
					return
				}
				switch strings.TrimSpace(line) {
				case "CONNECT 1024":
					_, _ = fmt.Fprintf(conn, "OK 10000\n")
					ttrpcLn.conns <- conn
				case "CONNECT 1026":
					_, _ = fmt.Fprintf(conn, "OK 10001\n")
					_, _ = br.ReadString('\n')
					_, _ = fmt.Fprintf(conn, "debug-line-1\n__ATE_END__\n")
					_ = conn.Close()
				default:
					_, _ = fmt.Fprintf(conn, "ERR unknown port\n")
					_ = conn.Close()
				}
			}(c)
		}
	}()

	t.Cleanup(func() {
		_ = ln.Close()
		_ = srv.Close()
		_ = ttrpcLn.Close()
	})
	return sock
}

func TestAgentClientRPCs(t *testing.T) {
	agent := &fakeAgent{}
	sock := startFakeHybridVsock(t, agent)
	ctx := context.Background()

	ac, err := DialAgent(ctx, sock)
	if err != nil {
		t.Fatalf("DialAgent: %v", err)
	}
	defer ac.Close()

	spec := &specs.Spec{
		Process: &specs.Process{Args: []string{"/bin/sh"}},
		Linux:   &specs.Linux{},
	}
	if err := ac.StartRootfsContainer(ctx, "ctr-main", spec); err != nil {
		t.Fatalf("StartRootfsContainer: %v", err)
	}
	if agent.lastCreate == nil || agent.lastCreate.OCI.Root.Path != GuestSharedRootfs("ctr-main") || agent.lastCreate.OCI.Linux.CgroupsPath != "/actor/ctr-main" {
		t.Fatalf("unexpected CreateContainer req: %+v", agent.lastCreate)
	}

	now := time.Unix(1700000000, 123456000)
	if err := ac.SetGuestDateTime(ctx, now); err != nil {
		t.Fatalf("SetGuestDateTime: %v", err)
	}
	if agent.lastClock.Sec != 1700000000 || agent.lastClock.Usec != 123456 {
		t.Errorf("clock = %+v", agent.lastClock)
	}

	if err := ac.ReseedRandomDev(ctx, []byte("seed-bytes")); err != nil {
		t.Fatalf("ReseedRandomDev: %v", err)
	}
	if string(agent.lastReseed) != "seed-bytes" {
		t.Errorf("reseed = %q", agent.lastReseed)
	}

	if err := ac.CopyFile(ctx, &agentpb.CopyFileRequest{Path: "/mnt/system-info/token", Data: []byte("tok")}); err != nil {
		t.Fatalf("CopyFile: %v", err)
	}
	if agent.lastCopy.Path != "/mnt/system-info/token" {
		t.Errorf("copy path = %q", agent.lastCopy.Path)
	}

	if n, err := ac.WriteStdin(ctx, "ctr-main", "ctr-main", []byte("abc")); err != nil || n != 3 {
		t.Errorf("WriteStdin = (%d, %v)", n, err)
	}
	if st, err := ac.WaitProcess(ctx, "ctr-main", "ctr-main"); err != nil || st != 42 {
		t.Errorf("WaitProcess = (%d, %v)", st, err)
	}
	if stats, err := ac.StatsContainer(ctx, "ctr-main"); err != nil || stats.PidsStats.Current != 7 {
		t.Errorf("StatsContainer = (%+v, %v)", stats, err)
	}

	outBytes, err := io.ReadAll(NewStdioReader(ctx, ac, "ctr-main", "ctr-main", false))
	if err != nil || string(outBytes) != "hello-out" {
		t.Errorf("stdout = (%q, %v)", outBytes, err)
	}
	errBytes, err := io.ReadAll(NewStdioReader(ctx, ac, "ctr-main", "ctr-main", true))
	if err != nil || string(errBytes) != "hello-err" {
		t.Errorf("stderr = (%q, %v)", errBytes, err)
	}

	if err := ac.RemoveContainer(ctx, "ctr-main", 5); err != nil {
		t.Fatalf("RemoveContainer: %v", err)
	}
	if err := ac.DestroySandbox(ctx); err != nil {
		t.Fatalf("DestroySandbox: %v", err)
	}

	// Verify CloseStdin runs between CreateContainer and StartContainer.
	wantPrefix := []string{"CreateContainer:ctr-main", "CloseStdin:ctr-main", "StartContainer:ctr-main"}
	if len(agent.calls) < len(wantPrefix) || !slices.Equal(agent.calls[:3], wantPrefix) {
		t.Errorf("call prefix = %v, want %v", agent.calls, wantPrefix)
	}

	if dump := DebugConsoleDump(ctx, sock, "dmesg"); !strings.Contains(dump, "debug-line-1") {
		t.Errorf("DebugConsoleDump = %q", dump)
	}
}
