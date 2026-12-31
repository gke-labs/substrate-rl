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

package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	"github.com/ai-on-gke/image-provider-plugin/client"
	snapshotsapi "github.com/containerd/containerd/api/services/snapshots/v1"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

// faultyRemoveSnapshots wraps propSnapshots and injects Remove errors.
type faultyRemoveSnapshots struct {
	*propSnapshots
	failRemoves atomic.Int32
	onPrepare   func(ctx context.Context, key string)
}

func (f *faultyRemoveSnapshots) Prepare(ctx context.Context, in *snapshotsapi.PrepareSnapshotRequest, opts ...grpc.CallOption) (*snapshotsapi.PrepareSnapshotResponse, error) {
	if f.onPrepare != nil {
		f.onPrepare(ctx, in.GetKey())
	}
	return f.propSnapshots.Prepare(ctx, in, opts...)
}

func (f *faultyRemoveSnapshots) Remove(ctx context.Context, in *snapshotsapi.RemoveSnapshotRequest, opts ...grpc.CallOption) (*emptypb.Empty, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	if f.failRemoves.Load() > 0 && f.failRemoves.Add(-1) >= 0 {
		return nil, status.Error(codes.Unavailable, "transient snapshotter error")
	}
	return f.propSnapshots.Remove(ctx, in, opts...)
}

func (f *faultyRemoveSnapshots) liveViewCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.liveViews)
}

// TestBugRepro_PrepareImageCommitsLeaseAfterContextCancel shows that
// PrepareImage never checks ctx.Err() before recording a lease (lease.go:75,
// 107-116, 283-321). When a cold mount finishes after ctx is canceled and the
// caller's 30s ReleaseImage already timed out waiting on flight.done, the lease
// stays held forever and idleTimer never evicts the mount.
func TestBugRepro_PrepareImageCommitsLeaseAfterContextCancel(t *testing.T) {
	t.Run("cold_prepare_and_timed_out_release", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			entered := make(chan struct{})
			unblock := make(chan struct{})
			releaseUnblock := sync.OnceFunc(func() { close(unblock) })
			t.Cleanup(releaseUnblock)
			d, _ := newTestDriver(t,
				WithLeaseIdleTTL(time.Minute),
				WithLayerMounter(func(ctx context.Context, env *MountEnv) (*MountedLayers, error) {
					// Mount succeeds before cancellation, then blocks in an
					// uncancelable step (such as a slow FUSE os.ReadDir).
					res, err := StandardMountLayers(ctx, env)
					if err != nil {
						return nil, err
					}
					close(entered)
					<-unblock
					return res, nil
				}),
			)
			const ref = "example.com/app:v1"
			prepCtx, cancelPrep := context.WithCancel(context.Background())
			prepDone := make(chan error, 1)
			go func() {
				_, err := d.PrepareImage(prepCtx, &client.PrepareRequest{ImageRef: ref, LeaseID: "L1"})
				prepDone <- err
			}()
			<-entered
			cancelPrep()

			// Mirror atelet's 30s ReleaseImage(leaseID, "") after a canceled PrepareImage.
			relCtx, cancelRel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancelRel()
			relErr := d.ReleaseImage(relCtx, &client.ReleaseRequest{LeaseID: "L1"})
			if !errors.Is(relErr, context.DeadlineExceeded) {
				t.Fatalf("expected ReleaseImage to time out behind in-flight prepare, got %v", relErr)
			}

			releaseUnblock()
			prepErr := <-prepDone
			time.Sleep(24 * time.Hour)
			synctest.Wait()

			if prepErr == nil || d.holdsLease("L1") || exists(d.imageWorkDir(ref)) {
				t.Fatalf("canceled PrepareImage leaked lease: prepErr=%v holdsLease=%v workDirExists=%v",
					prepErr, d.holdsLease("L1"), exists(d.imageWorkDir(ref)))
			}
		})
	})

	t.Run("warm_hit_canceled_ctx", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d, _ := newTestDriver(t, WithLeaseIdleTTL(time.Minute))
			const ref = "example.com/app:v1"
			prepare(t, d, ref, "L1")
			release(t, d, "L1")

			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := d.PrepareImage(ctx, &client.PrepareRequest{ImageRef: ref, LeaseID: "L2"})
			time.Sleep(24 * time.Hour)
			synctest.Wait()

			if err == nil || d.holdsLease("L2") || exists(d.imageWorkDir(ref)) {
				t.Fatalf("warm PrepareImage on canceled ctx leaked lease: err=%v holdsLease=%v workDirExists=%v",
					err, d.holdsLease("L2"), exists(d.imageWorkDir(ref)))
			}
		})
	})
}

// TestBugRepro_RemoveSnapshotFailurePermanentlyLeaksViews shows that
// teardownWorkDir discards RemoveSnapshot errors and still deletes lease.json
// (lease.go:477-532, snapshots.go:65-76, reconcile.go:252), so later releases,
// reconciles, and restarts can never reclaim the leaked snapshot views.
func TestBugRepro_RemoveSnapshotFailurePermanentlyLeaksViews(t *testing.T) {
	newFaulty := func(t *testing.T, workDir string, snap *faultyRemoveSnapshots, ttl time.Duration) *Driver {
		t.Helper()
		d, err := NewDriver("test-provider", "", "test-snap",
			WithWorkDir(workDir),
			WithSnapshotsClient(snap),
			WithImageResolver(staticResolver(testDiffIDs)),
			WithLeaseIdleTTL(ttl),
			WithAuthRefresh(imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED),
		)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.Close() })
		return d
	}

	t.Run("release_transient_remove_error", func(t *testing.T) {
		snap := &faultyRemoveSnapshots{propSnapshots: newPropSnapshots(t.TempDir())}
		workDir := filepath.Join(t.TempDir(), "work")
		d := newFaulty(t, workDir, snap, 0)
		const ref = "example.com/app:v1"
		prepare(t, d, ref, "L1")

		snap.failRemoves.Store(1)
		_ = d.ReleaseImage(t.Context(), &client.ReleaseRequest{LeaseID: "L1", ImageDigest: testDigest})
		// Retry release, reconcile, and restart + reconcile once the snapshotter recovers.
		_ = d.ReleaseImage(t.Context(), &client.ReleaseRequest{LeaseID: "L1", ImageDigest: testDigest})
		_ = d.ReconcileImages(t.Context(), nil)
		_ = d.Close()
		nd := newFaulty(t, workDir, snap, 0)
		_ = nd.ReconcileImages(t.Context(), nil)

		if got := snap.liveViewCount(); got != 0 {
			t.Fatalf("live snapshot views = %d after transient Remove error and reconcile, want 0", got)
		}
	})

	t.Run("idle_evict_transient_remove_error", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			snap := &faultyRemoveSnapshots{propSnapshots: newPropSnapshots(t.TempDir())}
			workDir := filepath.Join(t.TempDir(), "work")
			d := newFaulty(t, workDir, snap, time.Minute)
			const ref = "example.com/app:v1"
			prepare(t, d, ref, "L1")
			snap.failRemoves.Store(1)
			release(t, d, "L1")

			time.Sleep(10 * time.Minute)
			synctest.Wait()
			_ = d.ReconcileImages(context.Background(), nil)

			if got := snap.liveViewCount(); got != 0 {
				t.Fatalf("live snapshot views = %d after transient Remove error in idle eviction, want 0", got)
			}
		})
	})

	t.Run("reconcile_sweep_canceled_ctx_wipes_lease_json", func(t *testing.T) {
		snap := &faultyRemoveSnapshots{propSnapshots: newPropSnapshots(t.TempDir())}
		workDir := filepath.Join(t.TempDir(), "work")
		d := newFaulty(t, workDir, snap, 0)
		prepare(t, d, "example.com/app:v1", "L1")
		_ = d.Close()

		nd := newFaulty(t, workDir, snap, 0)
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		_ = nd.ReconcileImages(canceled, nil)
		// Retry with a live context, as monitorImageProvider does after a timeout.
		if err := nd.ReconcileImages(t.Context(), nil); err != nil {
			t.Fatalf("retry ReconcileImages: %v", err)
		}
		if got := snap.liveViewCount(); got != 0 {
			t.Fatalf("live snapshot views = %d after canceled sweep and live retry, want 0", got)
		}
	})
}

// TestBugRepro_PrepareRemoteLayerCanceledLeaksPrepSnapshot shows that
// prepareRemoteLayer passes the caller's canceled nsCtx to RemoveSnapshot
// (mount.go:103, 106), leaking the prep snapshot when Prepare is canceled.
func TestBugRepro_PrepareRemoteLayerCanceledLeaksPrepSnapshot(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	snap := &faultyRemoveSnapshots{propSnapshots: newPropSnapshots(t.TempDir())}
	snap.onPrepare = func(_ context.Context, key string) {
		// Snapshotter created the active prep snapshot right as ctx canceled.
		snap.mu.Lock()
		snap.livePreps[key] = true
		snap.mu.Unlock()
		cancel()
	}
	d, err := NewDriver("test-provider", "", "test-snap",
		WithWorkDir(filepath.Join(t.TempDir(), "work")),
		WithSnapshotsClient(snap),
		WithImageResolver(staticResolver(testDiffIDs[:1])),
		WithAuthRefresh(imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	if _, err := d.PrepareImage(ctx, &client.PrepareRequest{ImageRef: "example.com/app:v1", LeaseID: "L1"}); err == nil {
		t.Fatal("expected PrepareImage to fail on canceled ctx")
	}
	snap.mu.Lock()
	leaked := len(snap.livePreps)
	snap.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("live prep snapshots = %d after canceled Prepare, want 0", leaked)
	}
}

// TestBugRepro_FailedReprepareOfMissingLayersLeaksIdleLeaseAndSnapshots shows
// that when an idle image loses a layer dir and re-preparation fails,
// PrepareImage has stopped prev.idleTimer (lease.go:117) and rollback deletes
// prev's lease.json (lease.go:251) without removing prev.snapshotKeys or
// re-arming the timer.
func TestBugRepro_FailedReprepareOfMissingLayersLeaksIdleLeaseAndSnapshots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		snap := newPropSnapshots(t.TempDir())
		workDir := filepath.Join(t.TempDir(), "work")
		var failMount atomic.Bool
		newDrv := func() *Driver {
			d, err := NewDriver("test-provider", "", "test-snap",
				WithWorkDir(workDir),
				WithSnapshotsClient(snap),
				WithImageResolver(staticResolver(testDiffIDs)),
				WithLeaseIdleTTL(time.Minute),
				WithAuthRefresh(imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED),
				WithLayerMounter(func(ctx context.Context, env *MountEnv) (*MountedLayers, error) {
					if failMount.Load() {
						return nil, errors.New("transient mount failure")
					}
					return StandardMountLayers(ctx, env)
				}),
			)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = d.Close() })
			return d
		}

		const ref = "example.com/app:v1"
		d := newDrv()
		res := prepare(t, d, ref, "L1")
		release(t, d, "L1")

		if err := os.RemoveAll(res.LayerDirs[0]); err != nil {
			t.Fatal(err)
		}
		failMount.Store(true)
		time.Sleep(time.Nanosecond)
		if _, err := d.PrepareImage(context.Background(), &client.PrepareRequest{ImageRef: ref, LeaseID: "L2"}); err == nil {
			t.Fatal("expected re-prepare to fail")
		}

		time.Sleep(time.Hour)
		synctest.Wait()
		d.mu.Lock()
		_, stillInLeases := d.leases[ref]
		d.mu.Unlock()

		_ = d.Close()
		nd := newDrv()
		_ = nd.ReconcileImages(context.Background(), nil)

		snap.mu.Lock()
		live := len(snap.liveViews)
		snap.mu.Unlock()
		if stillInLeases || live != 0 {
			t.Fatalf("failed re-prepare leaked idle lease: stillInLeases=%v liveViewsAfterRestartReconcile=%d", stillInLeases, live)
		}
	})
}

// TestBugRepro_PrepareBeforeReconcileAfterRestartLeaksOldSnapshots shows that
// a PrepareImage arriving on a restarted plugin before ReconcileImages
// overwrites lease.json (lease.go:270) without reclaiming the previous
// plugin's snapshot views.
func TestBugRepro_PrepareBeforeReconcileAfterRestartLeaksOldSnapshots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		snap := newPropSnapshots(t.TempDir())
		workDir := filepath.Join(t.TempDir(), "work")
		newDrv := func() *Driver {
			d, err := NewDriver("test-provider", "", "test-snap",
				WithWorkDir(workDir),
				WithSnapshotsClient(snap),
				WithImageResolver(staticResolver(testDiffIDs)),
				WithLeaseIdleTTL(0),
				WithAuthRefresh(imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED),
			)
			if err != nil {
				t.Fatal(err)
			}
			if err := d.prepareWorkDir(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = d.Close() })
			return d
		}

		const ref = "example.com/app:v1"
		d1 := newDrv()
		prepare(t, d1, ref, "L1")
		_ = d1.Close()

		// Plugin restarts and serves PrepareImage before monitorImageProvider reconciles.
		time.Sleep(time.Millisecond)
		d2 := newDrv()
		prepare(t, d2, ref, "L2")
		if err := d2.ReconcileImages(context.Background(), nil); err != nil {
			t.Fatalf("ReconcileImages: %v", err)
		}

		snap.mu.Lock()
		live := len(snap.liveViews)
		snap.mu.Unlock()
		if live != 0 {
			t.Fatalf("live snapshot views = %d after ReconcileImages(nil), want 0 (old views leaked)", live)
		}
	})
}

// TestBugRepro_ConcurrentReconcileSweepRaces shows that ReconcileImages and
// workDirInUseLocked ignore d.sweeping (reconcile.go:101-148, 239-278).
func TestBugRepro_ConcurrentReconcileSweepRaces(t *testing.T) {
	t.Run("restore_during_sweep_use_after_unmount", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			snap := newPropSnapshots(t.TempDir())
			workDir := filepath.Join(t.TempDir(), "work")
			const ref = "example.com/app:v1"

			d1, err := NewDriver("test-provider", "", "test-snap",
				WithWorkDir(workDir),
				WithSnapshotsClient(snap),
				WithImageResolver(staticResolver(testDiffIDs)),
				WithLeaseIdleTTL(0),
				WithAuthRefresh(imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED),
			)
			if err != nil {
				t.Fatal(err)
			}
			prepare(t, d1, ref, "L1")
			_ = d1.Close()

			entered := make(chan struct{})
			unblock := make(chan struct{})
			releaseUnblock := sync.OnceFunc(func() { close(unblock) })
			t.Cleanup(releaseUnblock)
			var once sync.Once
			d2, err := NewDriver("test-provider", "", "test-snap",
				WithWorkDir(workDir),
				WithSnapshotsClient(snap),
				WithImageResolver(staticResolver(testDiffIDs)),
				WithLeaseIdleTTL(0),
				WithAuthRefresh(imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED),
				WithWorkDirTeardownHook(func(string) {
					once.Do(func() {
						close(entered)
						<-unblock
					})
				}),
			)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = d2.Close() })

			rec1Done := make(chan struct{})
			go func() {
				defer close(rec1Done)
				_ = d2.ReconcileImages(context.Background(), nil)
			}()
			<-entered

			// Run the second reconcile concurrently so a fix that waits on
			// d.sweeping does not deadlock before sweep 1 is unblocked.
			rec2Done := make(chan error, 1)
			go func() {
				rec2Done <- d2.ReconcileImages(context.Background(), []*client.ActiveLease{
					{LeaseID: "L1", ImageRef: ref, ImageDigest: testDigest},
				})
			}()
			synctest.Wait()
			releaseUnblock()
			<-rec1Done
			if err := <-rec2Done; err != nil {
				t.Fatalf("second ReconcileImages: %v", err)
			}

			snap.mu.Lock()
			live := len(snap.liveViews)
			snap.mu.Unlock()
			if d2.holdsLease("L1") && (live == 0 || !exists(filepath.Join(d2.imageWorkDir(ref), leaseMetadataFile))) {
				t.Fatalf("active lease L1 lost its snapshots/workDir to concurrent sweep: liveViews=%d leaseJSON=%v",
					live, exists(filepath.Join(d2.imageWorkDir(ref), leaseMetadataFile)))
			}
		})
	})

	t.Run("double_sweep_drops_prepare_exclusion", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const ref = "example.com/app:v1"
			entered := make(chan struct{})
			unblock := make(chan struct{})
			releaseUnblock := sync.OnceFunc(func() { close(unblock) })
			t.Cleanup(releaseUnblock)
			var calls atomic.Int32
			d, _ := newTestDriver(t,
				WithLeaseIdleTTL(0),
				WithWorkDirTeardownHook(func(string) {
					if calls.Add(1) == 1 {
						close(entered)
						<-unblock
					}
				}),
			)
			if err := os.MkdirAll(d.imageWorkDir(ref), 0o700); err != nil {
				t.Fatal(err)
			}

			rec1Done := make(chan struct{})
			go func() {
				defer close(rec1Done)
				_ = d.ReconcileImages(context.Background(), nil)
			}()
			<-entered

			// Second sweep overwrites and deletes d.sweeping[dir] while sweep 1
			// is still active. Run both calls concurrently so a fix that waits
			// on d.sweeping does not deadlock before sweep 1 is unblocked.
			rec2Done := make(chan error, 1)
			go func() {
				rec2Done <- d.ReconcileImages(context.Background(), nil)
			}()
			synctest.Wait()
			prepDone := make(chan error, 1)
			go func() {
				_, err := d.PrepareImage(context.Background(), &client.PrepareRequest{ImageRef: ref, LeaseID: "L1"})
				prepDone <- err
			}()
			synctest.Wait()
			releaseUnblock()
			<-rec1Done
			if err := <-rec2Done; err != nil {
				t.Fatalf("second ReconcileImages: %v", err)
			}
			if err := <-prepDone; err != nil {
				t.Fatalf("PrepareImage: %v", err)
			}

			if d.holdsLease("L1") && !exists(filepath.Join(d.imageWorkDir(ref), leaseMetadataFile)) {
				t.Fatalf("first sweep deleted lease.json of newly prepared active lease L1")
			}
		})
	})
}

// TestBugRepro_ReconcileSkipsDigestCheckOnLoadedLease shows that
// ReconcileImages checks ImageDigest only when d.leases[ref] == nil
// (reconcile.go:101-127), keeping a mismatched lease that ReleaseImage then
// rejects with errLeaseMismatch.
func TestBugRepro_ReconcileSkipsDigestCheckOnLoadedLease(t *testing.T) {
	d, _ := newTestDriver(t, WithLeaseIdleTTL(0))
	const ref = "example.com/app:v1"
	const otherDigest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	prepare(t, d, ref, "L1")

	if err := d.ReconcileImages(t.Context(), []*client.ActiveLease{
		{LeaseID: "L2", ImageRef: ref, ImageDigest: otherDigest},
	}); err != nil {
		t.Fatalf("ReconcileImages: %v", err)
	}
	relErr := d.ReleaseImage(t.Context(), &client.ReleaseRequest{LeaseID: "L2", ImageDigest: otherDigest})
	if d.holdsLease("L2") || relErr != nil {
		t.Fatalf("mismatched lease L2 kept and pinned: holdsLease=%v releaseErr=%v", d.holdsLease("L2"), relErr)
	}
}

// TestBugRepro_SelfRenewalCanceledResolvePoisonsDeclineCache shows that a
// canceled imageResolver call under self-renewal is wrapped in ErrNotSupported
// (lease.go:216-221) and cached in d.declined (lease.go:144-146), causing
// later live callers to be declined for the full decline TTL.
func TestBugRepro_SelfRenewalCanceledResolvePoisonsDeclineCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _ := newTestDriver(t,
			WithDeclineTTL(10*time.Minute),
			WithSelfRenewal(time.Minute),
			WithAuthRefreshHook(func(context.Context, string, *client.RefreshRequest) error { return nil }),
			WithImageResolver(func(ctx context.Context, ref string, auth *client.AuthConfig) (string, *v1.Config, []string, []string, error) {
				if err := ctx.Err(); err != nil {
					return "", nil, nil, nil, err
				}
				return staticResolver(testDiffIDs)(ctx, ref, auth)
			}),
		)
		const ref = "example.com/app:v1"
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		_, _ = d.PrepareImage(canceled, &client.PrepareRequest{ImageRef: ref, LeaseID: "L1"})

		if _, err := d.PrepareImage(context.Background(), &client.PrepareRequest{ImageRef: ref, LeaseID: "L2"}); err != nil {
			t.Fatalf("live PrepareImage after canceled resolve failed: %v", err)
		}
	})
}

// TestBugRepro_CoalescedPrepareLeaderCancelFailsFollower shows that canceling
// the first caller's context fails a concurrent follower whose context is still
// live (lease.go:84-90, 135).
func TestBugRepro_CoalescedPrepareLeaderCancelFailsFollower(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan struct{})
		var calls atomic.Int32
		d, _ := newTestDriver(t,
			WithLeaseIdleTTL(0),
			WithLayerMounter(func(ctx context.Context, env *MountEnv) (*MountedLayers, error) {
				if calls.Add(1) == 1 {
					close(entered)
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return StandardMountLayers(ctx, env)
			}),
		)
		const ref = "example.com/app:v1"
		leaderCtx, cancelLeader := context.WithCancel(context.Background())
		go func() {
			_, _ = d.PrepareImage(leaderCtx, &client.PrepareRequest{ImageRef: ref, LeaseID: "leader"})
		}()
		<-entered

		followerDone := make(chan error, 1)
		go func() {
			_, err := d.PrepareImage(context.Background(), &client.PrepareRequest{ImageRef: ref, LeaseID: "follower"})
			followerDone <- err
		}()
		synctest.Wait()

		cancelLeader()
		if err := <-followerDone; err != nil {
			t.Fatalf("live follower PrepareImage failed when leader canceled: %v", err)
		}
	})
}

// TestBugRepro_DrainReturnsBeforeTeardownAndWithRestoredLease shows that
// notifyDrainedLocked checks only len(d.leaseRefs) == 0 and closes d.drained
// permanently before teardowns finish (drain.go:49-54, 74, 84-105;
// reconcile.go:150).
func TestBugRepro_DrainReturnsBeforeTeardownAndWithRestoredLease(t *testing.T) {
	t.Run("reconcile_notifies_drained_before_teardown", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			entered := make(chan struct{})
			unblock := make(chan struct{})
			t.Cleanup(func() {
				select {
				case <-unblock:
				default:
					close(unblock)
				}
			})
			d, _ := newTestDriver(t,
				WithLeaseIdleTTL(0),
				WithDrainTimeout(time.Hour),
				WithWorkDirTeardownHook(func(string) {
					close(entered)
					<-unblock
				}),
			)
			const ref = "example.com/app:v1"
			prepare(t, d, ref, "L1")

			drainDone := make(chan bool, 1)
			go func() { drainDone <- d.Drain(context.Background()) }()
			synctest.Wait()

			go func() { _ = d.ReconcileImages(context.Background(), nil) }()
			<-entered
			synctest.Wait()

			select {
			case ok := <-drainDone:
				t.Fatalf("Drain returned %v while orphan teardown is still running (workDirExists=%v)",
					ok, exists(d.imageWorkDir(ref)))
			default:
			}
			close(unblock)
		})
	})

	t.Run("drain_returns_true_with_restored_lease", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const idleRef = "example.com/idle:v1"
			const savedRef = "example.com/saved:v1"
			d1, snap := newTestDriver(t, WithLeaseIdleTTL(time.Minute))
			prepare(t, d1, savedRef, "saved")
			_ = d1.Close()

			entered := make(chan struct{})
			unblock := make(chan struct{})
			releaseUnblock := sync.OnceFunc(func() { close(unblock) })
			t.Cleanup(releaseUnblock)
			var once sync.Once
			d2 := restartDriver(t, d1, snap,
				WithLeaseIdleTTL(time.Minute),
				WithDrainTimeout(time.Hour),
				WithWorkDirTeardownHook(func(string) {
					once.Do(func() {
						close(entered)
						<-unblock
					})
				}),
			)
			prepare(t, d2, idleRef, "idle")
			release(t, d2, "idle")

			drainDone := make(chan bool, 1)
			go func() { drainDone <- d2.Drain(context.Background()) }()
			<-entered

			// While StartDrain tears down idleRef, ReconcileImages restores savedRef.
			if err := d2.ReconcileImages(context.Background(), []*client.ActiveLease{
				{LeaseID: "saved", ImageRef: savedRef, ImageDigest: testDigest},
			}); err != nil {
				t.Fatalf("ReconcileImages: %v", err)
			}
			releaseUnblock()
			synctest.Wait()

			select {
			case ok := <-drainDone:
				if ok && d2.holdsLease("saved") {
					t.Fatalf("Drain returned true while lease %q is still held", "saved")
				}
			default:
				release(t, d2, "saved")
			}
		})
	})
}

// TestBugRepro_GetClientDialsAfterClose shows that getClient does not check
// d.closed (driver.go:443-456), so a teardown running after Close opens a new
// gRPC connection that Close never closes.
func TestBugRepro_GetClientDialsAfterClose(t *testing.T) {
	workDir := filepath.Join(t.TempDir(), "work")
	d, err := NewDriver("test-provider", filepath.Join(t.TempDir(), "missing.sock"), "test-snap",
		WithWorkDir(workDir),
		WithAuthRefresh(imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED),
	)
	if err != nil {
		t.Fatal(err)
	}
	orphan := d.imageWorkDir("example.com/orphan:v1")
	if err := os.MkdirAll(orphan, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeLeaseMetadata(orphan, &persistedLease{
		ImageRef:     "example.com/orphan:v1",
		SnapshotKeys: []string{"v1"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = d.ReconcileImages(ctx, nil)

	d.mu.Lock()
	conn := d.conn
	d.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
		t.Fatalf("getClient opened a new grpc.ClientConn after Driver.Close")
	}
}

// TestBugRepro_ReconcileImagesDropsLiveLeaseOnCanceledContext shows that
// ReconcileImages does not check ctx.Err() after acquiring d.mu
// (reconcile.go:94). A timed-out or canceled ReconcileImages carrying a stale
// empty lease list still drops and tears down a live lease.
func TestBugRepro_ReconcileImagesDropsLiveLeaseOnCanceledContext(t *testing.T) {
	d, _ := newTestDriver(t, WithLeaseIdleTTL(0))
	const ref = "example.com/app:v1"
	prepare(t, d, ref, "a1")

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	err := d.ReconcileImages(canceled, nil)
	if !d.holdsLease("a1") || !exists(d.imageWorkDir(ref)) {
		t.Fatalf("canceled ReconcileImages dropped live lease a1: err=%v holdsLease=%v workDirExists=%v",
			err, d.holdsLease("a1"), exists(d.imageWorkDir(ref)))
	}
}
