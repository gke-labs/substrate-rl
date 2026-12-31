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

//go:build bug_repro

// FORK-ONLY(substrate-rl): deterministic reproductions of image provider lifecycle bugs in atelet.

package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	providerclient "github.com/ai-on-gke/image-provider-plugin/client"
	providermock "github.com/ai-on-gke/image-provider-plugin/client/mock"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/utils/clock"

	"go.ate.dev/substrate/cmd/atelet/internal/ateletpath"
	"go.ate.dev/substrate/cmd/atelet/internal/snapshottracker"
	"go.ate.dev/substrate/internal/imagecache"
	"go.ate.dev/substrate/internal/nodepath"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/proto/ateletpb"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

// TestBugRepro_ReleaseProviderLeasesFailureDeletesSpecAndNeverRetries shows
// that releaseProviderLeases removes rootfs-overlay.json even when ReleaseImage
// fails or times out (main.go:2440-2462, oci.go:194-202), and
// monitorImageProvider never reconciles again while the plugin socket stays the
// same (imageprovider_reconcile.go:259). The lease stays held in the plugin
// until atelet or the plugin restarts.
func TestBugRepro_ReleaseProviderLeasesFailureDeletesSpecAndNeverRetries(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout bool
	}{
		{name: "transient_error"},
		{name: "release_timeout", timeout: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				useTempNodeDirs(t)
				sockDir, err := os.MkdirTemp("", "ipp-repro-")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
				sock := filepath.Join(sockDir, "p.sock")
				lis, err := net.Listen("unix", sock)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = lis.Close() })

				const actorUID = "actor-1"
				const leaseID = "actor-1/app"
				writeTestBundle(t, nodepath.ActorsDir, actorUID, "app", &imagecache.OverlaySpec{
					ImageRef:    pinnedTestRef(1),
					ImageDigest: testStreamedDigest,
					LeaseID:     leaseID,
					LowerDirs:   []string{"/plugin/0"},
				})

				var held atomic.Bool
				held.Store(true)
				var failFirst atomic.Bool
				failFirst.Store(true)
				prov := providermock.New("riptide")
				prov.ReleaseImageFunc = func(ctx context.Context, _ *providerclient.ReleaseRequest) error {
					if failFirst.CompareAndSwap(true, false) {
						if tc.timeout {
							<-ctx.Done()
							return ctx.Err()
						}
						return status.Error(codes.Unavailable, "transient plugin error")
					}
					held.Store(false)
					return nil
				}
				prov.ReconcileFunc = func(_ context.Context, active []*providerclient.ActiveLease) error {
					found := false
					for _, a := range active {
						if a.LeaseID == leaseID {
							found = true
						}
					}
					held.Store(found)
					return nil
				}

				s := &Atelet{imageProvider: prov, drainSuspended: map[string]bool{}}
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				t.Cleanup(func() {
					cancel()
					<-done
				})
				go func() {
					defer close(done)
					s.monitorImageProvider(ctx, sock, nodepath.ActorsDir, t.TempDir())
				}()
				synctest.Wait()

				// First release fails or times out; plugin recovers right after.
				s.releaseProviderLeases(context.Background(), actorUID)
				// A retried Terminate/Checkpoint calls releaseProviderLeases again.
				s.releaseProviderLeases(context.Background(), actorUID)
				// Let monitorImageProvider run for 10 minutes on the same socket.
				time.Sleep(10 * time.Minute)
				synctest.Wait()

				if held.Load() {
					specPath := filepath.Join(ateletpath.OCIBundlePath(actorUID, "app"), imagecache.OverlaySpecFileName)
					_, statErr := os.Stat(specPath)
					t.Fatalf("lease %q stayed held after failed ReleaseImage, retry, and 10m monitor (releaseCalls=%d reconcileCalls=%d specExists=%v)",
						leaseID, len(prov.ReleaseCalls), len(prov.ReconcileCalls), statErr == nil)
				}
			})
		})
	}
}

// TestBugRepro_RefreshProviderAuthRacesWithReleaseAndRestore shows that
// refreshProviderAuth writes providerAuth.modes without coordinating with
// release or prepare (imageprovider_authrefresh.go:98-130, oci.go:151, 195).
func TestBugRepro_RefreshProviderAuthRacesWithReleaseAndRestore(t *testing.T) {
	t.Run("leaks_auth_mode_after_release", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			useTempNodeDirs(t)
			const actorUID = "actor-1"
			const leaseID = "actor-1/app"
			writeTestBundle(t, nodepath.ActorsDir, actorUID, "app", &imagecache.OverlaySpec{
				ImageRef:    pinnedTestRef(1),
				ImageDigest: testStreamedDigest,
				LeaseID:     leaseID,
				LowerDirs:   []string{"/plugin/0"},
			})

			entered := make(chan struct{})
			unblock := make(chan struct{})
			releaseUnblock := sync.OnceFunc(func() { close(unblock) })
			t.Cleanup(releaseUnblock)
			prov := providermock.New("riptide")
			prov.RefreshAuthFunc = func(context.Context, *providerclient.RefreshRequest) (imageprovider.AuthRefresh, error) {
				close(entered)
				<-unblock
				return imageprovider.AuthRefresh_AUTH_REFRESH_UNSPECIFIED, providerclient.ErrLeaseNotHeld
			}
			s := &Atelet{imageProvider: prov}
			s.providerAuth.set(leaseID, imageprovider.AuthRefresh_AUTH_REFRESH_REQUIRED)

			done := make(chan struct{})
			go func() {
				defer close(done)
				s.refreshProviderAuth(context.Background(), nodepath.ActorsDir)
			}()
			<-entered

			s.releaseProviderLeases(context.Background(), actorUID)
			releaseUnblock()
			<-done

			// A later refresh with no active leases does not prune the entry either.
			s.refreshProviderAuth(context.Background(), nodepath.ActorsDir)

			s.providerAuth.mu.Lock()
			mode, leaked := s.providerAuth.modes[leaseID]
			s.providerAuth.mu.Unlock()
			if leaked {
				t.Fatalf("providerAuth.modes leaked released lease %q with mode %v", leaseID, mode)
			}
		})
	})

	t.Run("disables_refresh_for_restored_lease", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			useTempNodeDirs(t)
			const actorUID = "actor-1"
			const leaseID = "actor-1/app"
			ref := pinnedTestRef(1)
			writeTestBundle(t, nodepath.ActorsDir, actorUID, "app", &imagecache.OverlaySpec{
				ImageRef:    ref,
				ImageDigest: testStreamedDigest,
				LeaseID:     leaseID,
				LowerDirs:   []string{"/plugin/0"},
			})

			entered := make(chan struct{})
			unblock := make(chan struct{})
			releaseUnblock := sync.OnceFunc(func() { close(unblock) })
			t.Cleanup(releaseUnblock)
			var once sync.Once
			prov := providermock.New("riptide")
			prov.RefreshAuthFunc = func(context.Context, *providerclient.RefreshRequest) (imageprovider.AuthRefresh, error) {
				stale := false
				once.Do(func() {
					stale = true
					close(entered)
					<-unblock
				})
				if stale {
					return imageprovider.AuthRefresh_AUTH_REFRESH_UNSPECIFIED, providerclient.ErrLeaseNotHeld
				}
				return imageprovider.AuthRefresh_AUTH_REFRESH_REQUIRED, nil
			}
			prov.PrepareImageFunc = func(context.Context, *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
				return &providerclient.PrepareResult{
					ImageDigest:  testStreamedDigest,
					Config:       &v1.Config{Entrypoint: []string{"/bin/app"}},
					LayerDirs:    []string{t.TempDir()},
					ProviderName: "riptide",
					AuthRefresh:  imageprovider.AuthRefresh_AUTH_REFRESH_REQUIRED,
				}, nil
			}
			s := &Atelet{
				imageProvider: prov,
				previewGates:  preview.NewForTest(t, string(preview.GateImageProviderPlugin)),
			}

			done := make(chan struct{})
			go func() {
				defer close(done)
				s.refreshProviderAuth(context.Background(), nodepath.ActorsDir)
			}()
			<-entered

			// Actor checkpoints (releases lease) and restores under the same leaseID.
			s.releaseProviderLeases(context.Background(), actorUID)
			if _, err := s.imageSource().prepare(context.Background(), ref, leaseID); err != nil {
				t.Fatalf("prepare on restore: %v", err)
			}
			writeTestBundle(t, nodepath.ActorsDir, actorUID, "app", &imagecache.OverlaySpec{
				ImageRef:    ref,
				ImageDigest: testStreamedDigest,
				LeaseID:     leaseID,
				LowerDirs:   []string{"/plugin/0"},
			})

			// Stale RefreshAuth now returns ErrLeaseNotHeld and overwrites REQUIRED.
			releaseUnblock()
			<-done

			if !s.providerAuth.needsRefresh(leaseID) {
				t.Fatalf("stale ErrLeaseNotHeld disabled credential refresh for live restored lease %q", leaseID)
			}
		})
	})
}

// TestBugRepro_DrainSuspendedNotClearedAcrossReleaseOrPluginRestart shows that
// neither releaseProviderLeases nor a new plugin socket clears drainSuspended
// (imageprovider_reconcile.go:166-172, 210-216, 260-267). An actor suspended
// during one plugin drain that resumes on the replacement plugin is never
// suspended during the next drain.
func TestBugRepro_DrainSuspendedNotClearedAcrossReleaseOrPluginRestart(t *testing.T) {
	useTempNodeDirs(t)
	actorsDir := nodepath.ActorsDir
	workersDir := t.TempDir()
	const actorUID = "actor-1"
	const podUID = "worker-pod-1"
	if err := os.MkdirAll(filepath.Join(workersDir, podUID), 0o700); err != nil {
		t.Fatal(err)
	}

	sockDir, err := os.MkdirTemp("", "ipp-drain-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	workerSock := filepath.Join(sockDir, "w.sock")
	wLis, err := net.Listen("unix", workerSock)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	ateworkerpb.RegisterWorkerServer(srv, &fakeStatsWorkerServer{samples: []*ateworkerpb.WorkloadStatsSample{
		{Atespace: "ns", ActorName: "a1", ActorUid: actorUID},
	}})
	go func() { _ = srv.Serve(wLis) }()
	t.Cleanup(srv.Stop)
	origSocketPath := workerSocketPath
	workerSocketPath = func(string) string { return workerSock }
	t.Cleanup(func() { workerSocketPath = origSocketPath })

	pluginSock := filepath.Join(sockDir, "p.sock")
	pLis, err := net.Listen("unix", pluginSock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pLis.Close() })

	// Signal from StateFunc, which runs strictly after reconcileProviderLeases
	// returns and monitorImageProvider finishes its post-reconcile reset.
	postReconcile := make(chan struct{}, 1)
	var reconciled atomic.Bool
	prov := providermock.New("riptide")
	prov.ReconcileFunc = func(context.Context, []*providerclient.ActiveLease) error {
		reconciled.Store(true)
		return nil
	}
	prov.StateFunc = func(context.Context) (imageprovider.PluginState, error) {
		if reconciled.Load() {
			select {
			case postReconcile <- struct{}{}:
			default:
			}
		}
		return imageprovider.PluginState_PLUGIN_STATE_SERVING, nil
	}
	workers := &fakeSuspendWorkers{}
	dialer := newWorkerDialer(1)
	t.Cleanup(dialer.conns.Clear)
	s := &Atelet{
		imageProvider:  prov,
		workerDialer:   dialer,
		workers:        workers,
		drainSuspended: map[string]bool{},
	}

	writeLease := func() {
		writeTestBundle(t, actorsDir, actorUID, "main", &imagecache.OverlaySpec{
			ImageRef:    pinnedTestRef(1),
			ImageDigest: testStreamedDigest,
			LeaseID:     actorUID + "/main",
			LowerDirs:   []string{"/plugin/0"},
		})
	}

	// Drain 1: actor-1 is the last lease and is suspended, then checkpointed.
	writeLease()
	if got := s.suspendStreamedActors(t.Context(), actorsDir, workersDir); got != 1 {
		t.Fatalf("drain 1 suspended %d actors, want 1", got)
	}
	s.releaseProviderLeases(t.Context(), actorUID)

	// Plugin 1 exits; plugin 2 starts SERVING and monitorImageProvider reconciles.
	monCtx, cancelMon := context.WithCancel(t.Context())
	monDone := make(chan struct{})
	go func() {
		defer close(monDone)
		s.monitorImageProvider(monCtx, pluginSock, actorsDir, workersDir)
	}()
	<-postReconcile
	cancelMon()
	<-monDone

	// actor-1 resumes on plugin 2 with a new streamed lease, then plugin 2 drains.
	writeLease()
	if got := s.suspendStreamedActors(t.Context(), actorsDir, workersDir); got != 1 {
		t.Fatalf("drain 2 suspended %d actors, want 1 (actor-1 skipped due to stale drainSuspended)", got)
	}
}

// TestBugRepro_EnsureStartsDetachedCachePullAfterContextCancel shows that
// imageSource.ensure falls back to imagecache.Store.EnsureImage without
// checking ctx.Err() (oci.go:101-110), starting a detached pull with a live
// context after the caller already canceled (imagecache.go:558-562).
func TestBugRepro_EnsureStartsDetachedCachePullAfterContextCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var pullCalled atomic.Bool
		var pullCtxLive atomic.Bool
		store, err := imagecache.New(t.TempDir(), imagecache.WithKeychain(failingKeychain{
			onCall: func(ctx context.Context) {
				pullCalled.Store(true)
				pullCtxLive.Store(ctx.Err() == nil)
			},
		}))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		prov := providermock.New("riptide")
		prov.PrepareImageFunc = func(context.Context, *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
			cancel()
			return nil, context.Canceled
		}
		images := imageSource{
			cache:     store,
			provider:  prov,
			authModes: &providerAuthModes{},
			gates:     preview.NewForTest(t, string(preview.GateImageProviderPlugin)),
		}

		_, _ = images.ensure(ctx, pinnedTestRef(1), "actor-1/app")
		synctest.Wait()

		if pullCalled.Load() {
			t.Fatalf("canceled ensure started a fallback imagecache pull (detachedCtxLive=%v)", pullCtxLive.Load())
		}
	})
}

type noopSnapshotStore struct{}

func (noopSnapshotStore) UploadLocalSnapshot(context.Context, string, snapshottracker.SnapshotRef) (bool, error) {
	return true, nil
}

// TestBugRepro_DetachAfterInterruptedCheckpointWipesOverlaySpecWithoutRelease
// shows that if atelet crashes between CommitLocal (main.go:1223) and
// releaseProviderLeases (main.go:1317), a subsequent snapshottracker detach
// removes bundles/*/rootfs-overlay.json (detach.go:170) without releasing the
// provider lease, leaving the lease stranded in the plugin.
func TestBugRepro_DetachAfterInterruptedCheckpointWipesOverlaySpecWithoutRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		useTempNodeDirs(t)
		const actorUID = "actor-1"
		const leaseID = "actor-1/app"
		writeTestBundle(t, nodepath.ActorsDir, actorUID, "app", &imagecache.OverlaySpec{
			ImageRef:    pinnedTestRef(1),
			ImageDigest: testStreamedDigest,
			LeaseID:     leaseID,
			LowerDirs:   []string{"/plugin/0"},
		})

		trCtx, stopTr := context.WithCancel(context.Background())
		tr := snapshottracker.New(trCtx, noopSnapshotStore{}, clock.RealClock{})
		t.Cleanup(func() {
			stopTr()
			_ = tr.Wait(context.Background())
		})
		tr.CommitLocal(actorUID, snapshottracker.SnapshotRef{
			Snapshot: &ateletpb.Snapshot{
				SnapshotUuid: "snap-1",
				Generation:   1,
				Fidelity:     ateletpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
				Object:       &ateletpb.ObjectStorage{SnapshotUri: "gs://bucket/actors/actor-1/snapshots/snap-1"},
			},
			CommitTime: time.Now(),
		})

		// Simulate restart before cleanUpAfterCheckpoint ran: reconcile keeps the lease.
		var held atomic.Bool
		prov := providermock.New("riptide")
		prov.ReconcileFunc = func(_ context.Context, active []*providerclient.ActiveLease) error {
			held.Store(len(active) > 0)
			return nil
		}
		prov.ReleaseImageFunc = func(context.Context, *providerclient.ReleaseRequest) error {
			held.Store(false)
			return nil
		}
		s := &Atelet{imageProvider: prov, snapshots: tr}
		if err := s.reconcileProviderLeases(context.Background(), nodepath.ActorsDir); err != nil {
			t.Fatalf("reconcileProviderLeases: %v", err)
		}
		if !held.Load() {
			t.Fatal("expected reconcile to restore lease")
		}

		if _, err := tr.Detach(context.Background(), actorUID); err != nil {
			t.Fatalf("Detach: %v", err)
		}
		// Even a later Terminate's releaseProviderLeases finds no overlay spec.
		s.releaseProviderLeases(context.Background(), actorUID)
		if held.Load() {
			t.Fatalf("lease %q stayed held after detach wiped rootfs-overlay.json (releaseCalls=%d)",
				leaseID, len(prov.ReleaseCalls))
		}
	})
}

// TestBugRepro_RunAndRestoreReleaseProviderLeasesAfterWorkerCalled shows that
// Run and Restore keep SandboxAssetsDir when the worker RPC fails after
// workerCalled is set (main.go:928-933, 1785-1797), yet still call
// releaseProviderLeases unconditionally (main.go:956-963, 1806-1810),
// violating releaseProviderLeases's contract (main.go:2408).
func TestBugRepro_RunAndRestoreReleaseProviderLeasesAfterWorkerCalled(t *testing.T) {
	setup := func(t *testing.T) (*Atelet, *fakeWorker, *providermock.Client, *sandboxAssetsRecord, *ateletpb.WorkloadSpec) {
		t.Helper()
		useTempNodeDirs(t)

		worker := &fakeWorker{snapshotFiles: map[string]string{"checkpoint.img": "guest-memory"}}
		serveFakeWorker(t, worker)

		release := newGVisorTestRelease(t)
		s := newPluginHerder(t, &recordingObjectStorage{})
		s.workerDialer = newWorkerDialer(1)
		t.Cleanup(s.workerDialer.conns.Clear)
		s.imageCache = newImageVolumeStore(t)
		s.sandboxAssetCache = newTestAssetCache(t)
		s.anonGCSClient = fakeObjectStorage{data: release.tarball}
		s.systemInfoVolumes = newSystemInfoVolumeRefresher(nil, nil)
		s.previewGates = preview.NewForTest(t, string(preview.GateImageProviderPlugin))

		layerDir := t.TempDir()
		prov := providermock.New("riptide")
		prov.PrepareImageFunc = func(_ context.Context, req *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
			return &providerclient.PrepareResult{
				ImageDigest:  digestForRef(req.ImageRef),
				Config:       &v1.Config{Entrypoint: []string{"/bin/app"}},
				LayerDirs:    []string{layerDir},
				ProviderName: "riptide",
			}, nil
		}
		s.imageProvider = prov

		rec := testSandboxRecord(release)
		advertiseRuntime(t, s, rec)
		spec := &ateletpb.WorkloadSpec{
			Containers: []*ateletpb.Container{{Name: "app", Image: pinnedTestRef(1), Command: []string{"/bin/app"}}},
		}
		return s, worker, prov, rec, spec
	}

	runReq := func(t *testing.T, rec *sandboxAssetsRecord, spec *ateletpb.WorkloadSpec) *ateletpb.RunRequest {
		t.Helper()
		return &ateletpb.RunRequest{
			Atespace:              "ate-demo",
			ActorName:             "counter",
			ActorUid:              pluginActorUID,
			ActorTemplateAtespace: "default",
			ActorTemplateName:     "counter",
			WorkerPodUid:          pluginWorkerPodUID,
			SandboxRuntime:        runtimeFor(t, rec),
			Spec:                  spec,
		}
	}

	t.Run("run", func(t *testing.T) {
		s, worker, prov, rec, spec := setup(t)
		worker.runErr = status.Error(codes.DeadlineExceeded, "worker RPC timed out")

		_, err := s.Run(t.Context(), runReq(t, rec, spec))
		if err == nil {
			t.Fatal("expected Run to fail after RunWorkload timed out")
		}
		worker.mu.Lock()
		called := worker.actorDirs["RunWorkload"] != nil
		worker.mu.Unlock()
		if !called {
			t.Fatalf("Run failed before calling RunWorkload: %v", err)
		}
		if len(prov.PrepareCalls) != 1 {
			t.Fatalf("PrepareImage calls = %d, want 1", len(prov.PrepareCalls))
		}
		if _, statErr := os.Stat(ateletpath.SandboxAssetsDir(pluginActorUID)); statErr != nil {
			t.Fatalf("expected SandboxAssetsDir to stay after workerCalled, got %v", statErr)
		}
		if len(prov.ReleaseCalls) != 0 {
			t.Fatalf("Run released %d provider lease(s) after RunWorkload was called while keeping SandboxAssetsDir (err=%v)",
				len(prov.ReleaseCalls), err)
		}
	})

	t.Run("restore", func(t *testing.T) {
		s, worker, prov, rec, spec := setup(t)
		if _, err := s.Run(t.Context(), runReq(t, rec, spec)); err != nil {
			t.Fatalf("initial Run: %v", err)
		}
		snap := lifecycleSnapshot(pluginActorUID, "snap-1", 1, ateletpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY)
		if _, err := s.Checkpoint(t.Context(), &ateletpb.CheckpointRequest{
			Atespace:              "ate-demo",
			ActorName:             "counter",
			ActorUid:              pluginActorUID,
			ActorTemplateAtespace: "default",
			ActorTemplateName:     "counter",
			WorkerPodUid:          pluginWorkerPodUID,
			Spec:                  spec,
			Snapshot:              snap,
			UploadConfig:          &ateletpb.UploadConfig{Mode: ateletpb.UploadMode_UPLOAD_MODE_DEFERRED},
		}); err != nil {
			t.Fatalf("Checkpoint: %v", err)
		}

		preparesBefore := len(prov.PrepareCalls)
		releasesBefore := len(prov.ReleaseCalls)
		worker.restoreErr = status.Error(codes.DeadlineExceeded, "worker RPC timed out")

		_, err := s.Restore(t.Context(), &ateletpb.RestoreRequest{
			Atespace:              "ate-demo",
			ActorName:             "counter",
			ActorUid:              pluginActorUID,
			ActorTemplateAtespace: "default",
			ActorTemplateName:     "counter",
			WorkerPodUid:          pluginWorkerPodUID,
			SandboxRuntime:        runtimeFor(t, rec),
			Spec:                  spec,
			Snapshot:              snap,
		})
		if err == nil {
			t.Fatal("expected Restore to fail after RestoreWorkload timed out")
		}
		worker.mu.Lock()
		called := worker.actorDirs["RestoreWorkload"] != nil
		worker.mu.Unlock()
		if !called {
			t.Fatalf("Restore failed before calling RestoreWorkload: %v", err)
		}
		if got := len(prov.PrepareCalls) - preparesBefore; got != 1 {
			t.Fatalf("Restore PrepareImage calls = %d, want 1", got)
		}
		if _, statErr := os.Stat(ateletpath.SandboxAssetsDir(pluginActorUID)); statErr != nil {
			t.Fatalf("expected SandboxAssetsDir to stay after workerCalled, got %v", statErr)
		}
		if got := len(prov.ReleaseCalls) - releasesBefore; got != 0 {
			t.Fatalf("Restore released %d provider lease(s) after RestoreWorkload was called while keeping SandboxAssetsDir (err=%v)",
				got, err)
		}
	})
}
