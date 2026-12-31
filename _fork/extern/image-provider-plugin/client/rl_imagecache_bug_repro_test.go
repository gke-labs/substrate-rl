// Copyright 2026 Google LLC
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

//go:build bug_repro

package client_test

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	"github.com/ai-on-gke/image-provider-plugin/client"
	"google.golang.org/grpc"
)

// GRPCClient.PrepareImage only checks form == LAYER_FORM_EROFS and falls
// through to LayerDirs for every other form, accepting a mismatched LayerDirs
// response for LAYER_FORM_ROOTFS.
func TestBugRepro_GRPCClientPrepareImageAcceptsLayerDirsForRootfsForm(t *testing.T) {
	c := startFakeServer(t, &fakeServer{
		prepareResp: &imageprovider.PrepareImageResponse{
			ImageDigest: "sha256:abc123",
			Layers: &imageprovider.PrepareImageResponse_LayerDirs{
				LayerDirs: &imageprovider.LayerDirs{Dirs: []string{"/layers/1"}},
			},
		},
	})

	res, err := c.PrepareImage(t.Context(), &client.PrepareRequest{
		ImageRef: "example.com/app:v1",
		LeaseID:  "l1",
		Form:     imageprovider.LayerForm_LAYER_FORM_ROOTFS,
	})
	if err == nil {
		t.Fatalf("PrepareImage(LAYER_FORM_ROOTFS) accepted LayerDirs response: form=%v dirs=%v",
			res.Form, res.LayerDirs)
	}
}

// GRPCClient reuses a single grpc.ClientConn without checking whether the Unix
// socket inode changed, so after a replacement plugin unlinks and rebinds the
// socket while the old server stays open (for example during drain),
// ReconcileImages and CanProvide still go to the old server.
func TestBugRepro_GRPCClientStaysOnReplacedUnixSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "ipp-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "image-provider.sock")

	startAt := func(srv *fakeServer) *grpc.Server {
		t.Helper()
		lis, lerr := net.Listen("unix", sock)
		if lerr != nil {
			t.Fatalf("listen unix %s: %v", sock, lerr)
		}
		gs := grpc.NewServer()
		imageprovider.RegisterImageProviderPluginServer(gs, srv)
		go func() { _ = gs.Serve(lis) }()
		return gs
	}

	s1 := &fakeServer{
		canProvideResp: &imageprovider.CanProvideResponse{
			CanProvide:   false,
			ProviderName: "old-plugin",
			State:        imageprovider.PluginState_PLUGIN_STATE_DRAINING,
		},
	}
	gs1 := startAt(s1)
	t.Cleanup(gs1.Stop)

	c, err := client.NewGRPCClient(sock)
	if err != nil {
		t.Fatalf("NewGRPCClient: %v", err)
	}
	// Close via defer so c closes before t.Cleanup stops gs2 and gs1.
	defer func() { _ = c.Close() }()

	if _, err := c.State(t.Context()); err != nil {
		t.Fatalf("initial State: %v", err)
	}

	if err := os.Remove(sock); err != nil {
		t.Fatal(err)
	}
	s2 := &fakeServer{
		canProvideResp: &imageprovider.CanProvideResponse{
			CanProvide:   true,
			ProviderName: "new-plugin",
			State:        imageprovider.PluginState_PLUGIN_STATE_SERVING,
		},
	}
	gs2 := startAt(s2)
	t.Cleanup(gs2.Stop)

	if err := c.ReconcileImages(t.Context(), []*client.ActiveLease{{
		LeaseID:     "l1",
		ImageRef:    "example.com/app:v1",
		ImageDigest: "sha256:111",
	}}); err != nil {
		t.Fatalf("ReconcileImages: %v", err)
	}

	s1.mu.Lock()
	s1Got := s1.lastReconcile != nil
	s1.mu.Unlock()
	s2.mu.Lock()
	s2Got := s2.lastReconcile != nil
	s2.mu.Unlock()
	if s1Got || !s2Got {
		t.Fatalf("ReconcileImages after socket replacement routed to old=%v new=%v, want old=false new=true",
			s1Got, s2Got)
	}
}
