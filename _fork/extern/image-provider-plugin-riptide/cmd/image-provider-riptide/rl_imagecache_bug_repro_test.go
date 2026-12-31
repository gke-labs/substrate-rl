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

package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/ai-on-gke/image-provider-plugin-riptide/internal/proto/riptidekeychain"
	"github.com/ai-on-gke/image-provider-plugin/client"
	"github.com/ai-on-gke/image-provider-plugin/plugin"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"google.golang.org/grpc"
)

// probe only calls os.Stat and ignores ctx, so it reports a stale (closed, not
// unlinked) Unix socket and a canceled context as healthy.
func TestBugRepro_RiptideProbeAcceptsStaleSocketAndCanceledCtx(t *testing.T) {
	dir, err := os.MkdirTemp("", "ipp-probe-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "keychain.sock")

	d, err := newRiptideDriver(config{
		KeychainSocket: sock,
		DriverOpts: []plugin.Option{
			plugin.WithWorkDir(filepath.Join(dir, "work")),
			plugin.WithSnapshotsClient(newFakeGCFSSnapshots(t)),
		},
	})
	if err != nil {
		t.Fatalf("newRiptideDriver: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	t.Run("stale_socket", func(t *testing.T) {
		addr, err := net.ResolveUnixAddr("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		lis, err := net.ListenUnix("unix", addr)
		if err != nil {
			t.Fatal(err)
		}
		lis.SetUnlinkOnClose(false)
		if err := lis.Close(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(sock) })

		if conn, dialErr := net.Dial("unix", sock); dialErr == nil {
			_ = conn.Close()
			t.Fatal("expected stale socket dial to fail")
		}
		if err := d.probe(t.Context()); err == nil {
			t.Fatal("probe returned nil for a stale Unix socket with no listener")
		}
	})

	t.Run("canceled_ctx", func(t *testing.T) {
		lis, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = lis.Close() })

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := d.probe(ctx); err == nil {
			t.Fatal("probe returned nil on an already-canceled context")
		}
	})
}

type barrierKeychain struct {
	riptidekeychain.KeychainClient

	mu           sync.Mutex
	lastApplied  string
	calls        int
	freshApplied chan struct{}
	releaseFresh chan struct{}
	holdOnce     sync.Once
}

func (k *barrierKeychain) UpdateCreds(ctx context.Context, in *riptidekeychain.UpdateCredsRequest, _ ...grpc.CallOption) (*riptidekeychain.UpdateCredsResponse, error) {
	pw := in.GetAuth().GetPassword()
	k.mu.Lock()
	k.lastApplied = pw
	k.calls++
	k.mu.Unlock()

	var holdErr error
	if pw == "fresh" {
		k.holdOnce.Do(func() {
			close(k.freshApplied)
			select {
			case <-k.releaseFresh:
			case <-ctx.Done():
				holdErr = ctx.Err()
			}
		})
	}
	if holdErr != nil {
		return nil, holdErr
	}
	return &riptidekeychain.UpdateCredsResponse{}, nil
}

// pushCreds does not serialize UpdateCreds or order updates to d.pushed, so
// when a concurrent stale push finishes while a fresh push is still returning,
// d.pushed records the fresh digest while gcfsd holds the stale token, and a
// later RefreshAuth with the fresh token skips UpdateCreds for credsPushTTL.
func TestBugRepro_RiptideConcurrentPushCredsDesyncsCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kc := &barrierKeychain{
			freshApplied: make(chan struct{}),
			releaseFresh: make(chan struct{}),
		}
		releaseFresh := sync.OnceFunc(func() { close(kc.releaseFresh) })
		defer releaseFresh()

		d, err := newRiptideDriver(config{
			KeychainClient: kc,
			DriverOpts: []plugin.Option{
				plugin.WithWorkDir(filepath.Join(t.TempDir(), "work")),
				plugin.WithSnapshotsClient(newFakeGCFSSnapshots(t)),
				plugin.WithKeychain(staticKeychain{}),
				plugin.WithImageResolver(func(context.Context, string, *client.AuthConfig) (string, *v1.Config, []string, []string, error) {
					return testImageDigest, &v1.Config{}, testDiffIDs, []string{"sha256:aa", "sha256:bb"}, nil
				}),
			},
		})
		if err != nil {
			t.Fatalf("newRiptideDriver: %v", err)
		}
		defer func() { _ = d.Close() }()

		ctx := t.Context()
		if _, err := d.PrepareImage(ctx, &client.PrepareRequest{ImageRef: testImageRef, LeaseID: "l1"}); err != nil {
			t.Fatalf("PrepareImage: %v", err)
		}

		fresh := &client.AuthConfig{Username: "oauth2accesstoken", Password: "fresh"}
		stale := &client.AuthConfig{Username: "oauth2accesstoken", Password: "stale"}

		freshDone := make(chan error, 1)
		go func() {
			_, rerr := d.RefreshAuth(ctx, &client.RefreshRequest{LeaseID: "l1", AuthConfig: fresh})
			freshDone <- rerr
		}()
		<-kc.freshApplied

		// sync.Mutex.Lock is not durably blocking in testing/synctest, so
		// check whether pushCreds already holds d.mu across UpdateCreds before
		// calling synctest.Wait (channel/sync.Cond serialization blocks durably).
		muHeld := !d.mu.TryLock()
		if !muHeld {
			d.mu.Unlock()
		}

		staleDone := make(chan error, 1)
		go func() {
			_, rerr := d.RefreshAuth(ctx, &client.RefreshRequest{LeaseID: "l1", AuthConfig: stale})
			staleDone <- rerr
		}()
		if !muHeld {
			synctest.Wait()
		}

		releaseFresh()
		freshErr := <-freshDone
		staleErr := <-staleDone
		if freshErr != nil {
			t.Fatalf("fresh RefreshAuth: %v", freshErr)
		}
		if staleErr != nil {
			t.Fatalf("stale RefreshAuth: %v", staleErr)
		}

		kc.mu.Lock()
		callsBefore := kc.calls
		kc.mu.Unlock()

		if _, err := d.RefreshAuth(ctx, &client.RefreshRequest{LeaseID: "l1", AuthConfig: fresh}); err != nil {
			t.Fatalf("retry fresh RefreshAuth: %v", err)
		}

		kc.mu.Lock()
		last := kc.lastApplied
		callsAfter := kc.calls
		kc.mu.Unlock()
		if last != "fresh" {
			t.Fatalf("gcfsd holds %q after retry RefreshAuth(fresh) (calls %d -> %d), want %q",
				last, callsBefore, callsAfter, "fresh")
		}
	})
}

// onWarmHit logs and discards a failed pushCreds call (WarmHitHookFunc has no
// error return), so a warm PrepareImage with rotated credentials succeeds even
// when gcfsd rejects UpdateCreds, unlike mountLayers.
func TestBugRepro_RiptideWarmHitSwallowsPushCredsError(t *testing.T) {
	kc := &fakeKeychain{}
	d, err := newRiptideDriver(config{
		KeychainClient: kc,
		DriverOpts: []plugin.Option{
			plugin.WithWorkDir(filepath.Join(t.TempDir(), "work")),
			plugin.WithSnapshotsClient(newFakeGCFSSnapshots(t)),
			plugin.WithKeychain(staticKeychain{}),
			plugin.WithImageResolver(func(context.Context, string, *client.AuthConfig) (string, *v1.Config, []string, []string, error) {
				return testImageDigest, &v1.Config{}, testDiffIDs, []string{"sha256:aa", "sha256:bb"}, nil
			}),
		},
	})
	if err != nil {
		t.Fatalf("newRiptideDriver: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	ctx := t.Context()
	if _, err := d.PrepareImage(ctx, &client.PrepareRequest{
		ImageRef:   testImageRef,
		LeaseID:    "l1",
		AuthConfig: &client.AuthConfig{Username: "oauth2accesstoken", Password: "old"},
	}); err != nil {
		t.Fatalf("cold PrepareImage: %v", err)
	}

	kc.mu.Lock()
	kc.err = errors.New("keychain unavailable")
	kc.mu.Unlock()

	if _, err := d.PrepareImage(ctx, &client.PrepareRequest{
		ImageRef:   testImageRef,
		LeaseID:    "l2",
		AuthConfig: &client.AuthConfig{Username: "oauth2accesstoken", Password: "new"},
	}); err == nil {
		t.Fatal("warm PrepareImage succeeded although UpdateCreds failed for rotated credentials")
	}
}
