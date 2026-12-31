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

package plugin

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	"github.com/ai-on-gke/image-provider-plugin/client"
	snapshotsapi "github.com/containerd/containerd/api/services/snapshots/v1"
	"github.com/containerd/containerd/api/types"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"go.uber.org/goleak"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"pgregory.net/rapid"
)

type propImageSpec struct {
	ref     string
	digest  string
	diffIDs []string
}

var propImages = []propImageSpec{
	{
		ref:    "example.com/repo/a:v1",
		digest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		diffIDs: []string{
			"sha256:1000000000000000000000000000000000000000000000000000000000000001",
			"sha256:2000000000000000000000000000000000000000000000000000000000000001",
		},
	},
	{
		ref:    "example.com/repo/b:v1",
		digest: "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		diffIDs: []string{
			// Shares the base layer with image a to exercise AcquireChainLock.
			"sha256:1000000000000000000000000000000000000000000000000000000000000001",
			"sha256:2000000000000000000000000000000000000000000000000000000000000002",
		},
	},
	{
		ref:    "example.com/repo/c@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		digest: "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		diffIDs: []string{
			"sha256:3000000000000000000000000000000000000000000000000000000000000001",
		},
	},
}

var propLeaseIDs = []string{"actor-1/app", "actor-2/app", "actor-1/app/vol", "actor-3/../odd"}

func propImageByRef(ref string) propImageSpec {
	for _, img := range propImages {
		if img.ref == ref {
			return img
		}
	}
	panic("unknown prop image ref: " + ref)
}

var (
	errInjectedResolve      = errors.New("injected resolve failure")
	errInjectedPartialMount = errors.New("injected partial mount failure")
)

func silencePluginSlog(t *testing.T) {
	t.Helper()
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(prev) })
}

// propSnapshots tracks live view, prep, and mounter-committed snapshots.
type propSnapshots struct {
	snapshotsapi.SnapshotsClient

	root string
	seq  atomic.Uint64

	mu             sync.Mutex
	committed      map[string]bool
	liveViews      map[string]string // viewKey -> mount dir
	livePreps      map[string]bool
	extraCommitted map[string]bool   // mounter-committed keys for rollback checks
	parents        map[string]string // live child key -> parent key
	declineNext    map[string]bool   // keyed by canonical ref
	failViewNext   map[string]bool   // keyed by parent chainID
}

func newPropSnapshots(root string) *propSnapshots {
	return &propSnapshots{
		root:           root,
		committed:      make(map[string]bool),
		liveViews:      make(map[string]string),
		livePreps:      make(map[string]bool),
		extraCommitted: make(map[string]bool),
		parents:        make(map[string]string),
		declineNext:    make(map[string]bool),
		failViewNext:   make(map[string]bool),
	}
}

func (s *propSnapshots) Prepare(ctx context.Context, in *snapshotsapi.PrepareSnapshotRequest, _ ...grpc.CallOption) (*snapshotsapi.PrepareSnapshotResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	imgRef := in.GetLabels()["containerd.io/snapshot/cri.image-ref"]
	if s.declineNext[imgRef] {
		delete(s.declineNext, imgRef)
		s.livePreps[in.GetKey()] = true
		if in.GetParent() != "" {
			s.parents[in.GetKey()] = in.GetParent()
		}
		return &snapshotsapi.PrepareSnapshotResponse{}, nil
	}
	if chainID := in.GetLabels()["containerd.io/snapshot.ref"]; chainID != "" {
		s.committed[chainID] = true
		if in.GetParent() != "" {
			s.parents[chainID] = in.GetParent()
		}
	}
	return nil, status.Error(codes.AlreadyExists, "already exists")
}

func (s *propSnapshots) View(ctx context.Context, in *snapshotsapi.ViewSnapshotRequest, _ ...grpc.CallOption) (*snapshotsapi.ViewSnapshotResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failViewNext[in.GetParent()] {
		delete(s.failViewNext, in.GetParent())
		return nil, status.Error(codes.Internal, "injected view failure")
	}
	if _, dup := s.liveViews[in.GetKey()]; dup {
		return nil, status.Error(codes.AlreadyExists, "view already exists")
	}
	dir := filepath.Join(s.root, fmt.Sprintf("v-%d", s.seq.Add(1)))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s.liveViews[in.GetKey()] = dir
	if in.GetParent() != "" {
		s.parents[in.GetKey()] = in.GetParent()
	}
	return &snapshotsapi.ViewSnapshotResponse{
		Mounts: []*types.Mount{{Type: "bind", Source: dir}},
	}, nil
}

func (s *propSnapshots) Remove(ctx context.Context, in *snapshotsapi.RemoveSnapshotRequest, _ ...grpc.CallOption) (*emptypb.Empty, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := in.GetKey()
	for child, parent := range s.parents {
		if parent == key {
			return nil, status.Errorf(codes.FailedPrecondition, "snapshot %q has active child %q", key, child)
		}
	}
	if dir, ok := s.liveViews[key]; ok {
		delete(s.liveViews, key)
		delete(s.parents, key)
		_ = os.RemoveAll(dir)
		return &emptypb.Empty{}, nil
	}
	if s.livePreps[key] {
		delete(s.livePreps, key)
		delete(s.parents, key)
		return &emptypb.Empty{}, nil
	}
	if s.extraCommitted[key] {
		delete(s.extraCommitted, key)
		delete(s.parents, key)
		return &emptypb.Empty{}, nil
	}
	return nil, status.Error(codes.NotFound, "not found")
}

func (s *propSnapshots) Stat(ctx context.Context, in *snapshotsapi.StatSnapshotRequest, _ ...grpc.CallOption) (*snapshotsapi.StatSnapshotResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.committed[in.GetKey()] {
		return &snapshotsapi.StatSnapshotResponse{}, nil
	}
	return nil, status.Error(codes.NotFound, "not found")
}

type mountOutcome int

const (
	mountOK mountOutcome = iota
	mountFailPartial
	mountFailView
	mountDecline
	mountFailPersist
	mountFailUnlistable
)

type resolveGate struct {
	ref  string
	ch   chan error
	once sync.Once
	done atomic.Bool
}

func (g *resolveGate) finish(err error) {
	g.once.Do(func() {
		g.ch <- err
		close(g.ch)
	})
}

type mountGate struct {
	ref  string
	ch   chan mountOutcome
	once sync.Once
	done atomic.Bool
}

func (g *mountGate) finish(out mountOutcome) {
	g.once.Do(func() {
		g.ch <- out
		close(g.ch)
	})
}

type teardownGate struct {
	workDir string
	ch      chan struct{}
	once    sync.Once
}

func (g *teardownGate) finish() {
	g.once.Do(func() { close(g.ch) })
}

type pendingPrepare struct {
	leaseID           string
	ref               string
	cancel            context.CancelFunc
	canceled          bool
	mayConflict       bool
	sawDecline        bool
	sawCancelOnRef    bool
	sawResolveFail    bool
	sawPartialFail    bool
	sawViewFail       bool
	sawPersistFail    bool
	sawUnlistableFail bool
	done              chan struct{}
	res               *client.PrepareResult
	err               error
}

type pendingRelease struct {
	leaseID        string
	digest         string
	targetRef      string
	targetGen      uint64
	hadTarget      bool
	waitedOnFlight bool
	cancel         context.CancelFunc
	canceled       bool
	done           chan struct{}
	err            error
}

type pendingReconcile struct {
	done chan struct{}
	err  error
}

type driverReach struct {
	trials              int
	prepareCold         int
	prepareWarm         int
	prepareOverlap      int
	prepareConflict     int
	prepareCancel       int
	resolveFail         int
	mountFailPartial    int
	mountFailView       int
	mountDecline        int
	declineCacheHit     int
	mountFailPersist    int
	mountFailUnlistable int
	releaseExact        int
	releaseEmpty        int
	releaseMismatch     int
	releaseUnknown      int
	releaseInFlight     int
	reconcileSubset     int
	reconcileEmpty      int
	reconcileInFlight   int
	refreshHeld         int
	refreshNotHeld      int
	selfRenewalTick     int
	drainStarted        int
	idleKeptBeforeTTL   int
	idleEvicted         int
	restart             int
	reprepareMissing    int
	teardownOverlap     int
}

type driverMachine struct {
	root        string
	reach       *driverReach
	workDir     string
	snap        *propSnapshots
	idleTTL     time.Duration
	declineTTL  time.Duration
	authRefresh imageprovider.AuthRefresh
	selfRenewal time.Duration
	driver      *Driver
	seq         atomic.Uint64

	// Hook state guarded by mu.
	mu                 sync.Mutex
	gateResolve        bool
	gateMount          bool
	gateTeardown       bool
	resolveGates       []*resolveGate
	mountGates         []*mountGate
	teardownGates      []*teardownGate
	activeMounts       map[string]bool // workDir -> mounted
	resolveCalls       map[string]int
	mountCalls         map[string]int
	declinedUntil      map[string]time.Time // ref -> required decline cache expiry
	maybeDeclinedUntil map[string]time.Time // ref -> canceled self-renewal resolve expiry
	leakedAuth         []string
	refreshHookErr     error
	selfRenewCalls     int

	// Pending calls and model state, touched only from the test goroutine after synctest.Wait.
	prepares   []*pendingPrepare
	releases   []*pendingRelease
	reconciles []*pendingReconcile
	drainDone  chan bool
	draining   bool

	// Independent model of settled leases and idle deadlines.
	held      map[string]string    // leaseID -> ref
	heldGen   map[string]uint64    // leaseID -> acquisition generation
	nextGen   uint64               // monotonic counter for heldGen
	idleUntil map[string]time.Time // ref -> earliest eviction time
}

func newDriverMachine(baseDir string, rt *rapid.T, reach *driverReach) *driverMachine {
	root, err := os.MkdirTemp(baseDir, "trial-")
	if err != nil {
		rt.Fatalf("MkdirTemp: %v", err)
	}
	rt.Cleanup(func() { _ = os.RemoveAll(root) })
	idleTTL := rapid.SampledFrom([]time.Duration{0, 0, 10 * time.Second, 10 * time.Second, time.Minute}).Draw(rt, "idleTTL")
	declineTTL := rapid.SampledFrom([]time.Duration{30 * time.Second, 30 * time.Second, 0}).Draw(rt, "declineTTL")
	mode := rapid.IntRange(0, 2).Draw(rt, "authMode")
	authRefresh := imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED
	var selfRenewal time.Duration
	switch mode {
	case 1:
		authRefresh = imageprovider.AuthRefresh_AUTH_REFRESH_REQUIRED
	case 2:
		selfRenewal = 15 * time.Second
	}

	m := &driverMachine{
		root:               root,
		reach:              reach,
		workDir:            filepath.Join(root, "work"),
		snap:               newPropSnapshots(filepath.Join(root, "mounts")),
		idleTTL:            idleTTL,
		declineTTL:         declineTTL,
		authRefresh:        authRefresh,
		selfRenewal:        selfRenewal,
		activeMounts:       make(map[string]bool),
		resolveCalls:       make(map[string]int),
		mountCalls:         make(map[string]int),
		declinedUntil:      make(map[string]time.Time),
		maybeDeclinedUntil: make(map[string]time.Time),
		held:               make(map[string]string),
		heldGen:            make(map[string]uint64),
		idleUntil:          make(map[string]time.Time),
	}
	m.driver = m.openDriver(rt)
	rt.Cleanup(m.cleanup)
	return m
}

func (m *driverMachine) openDriver(rt *rapid.T) *Driver {
	opts := []Option{
		WithWorkDir(m.workDir),
		WithSnapshotsClient(m.snap),
		WithLeaseIdleTTL(m.idleTTL),
		WithDeclineTTL(m.declineTTL),
		WithListableTimeout(20 * time.Millisecond),
		WithDrainTimeout(time.Hour),
		WithAuthRefresh(m.authRefresh),
		WithImageResolver(m.resolve),
		WithLayerMounter(m.mount),
		WithWarmHitHook(m.onWarmHit),
		WithWorkDirTeardownHook(m.onTeardown),
		WithAuthRefreshHook(m.onAuthRefresh),
	}
	if m.selfRenewal > 0 {
		opts = append(opts, WithSelfRenewal(m.selfRenewal))
	}
	d, err := NewDriver("prop-provider", "", "prop-snap", opts...)
	if err != nil {
		rt.Fatalf("NewDriver: %v", err)
	}
	if err := d.prepareWorkDir(context.Background()); err != nil {
		rt.Fatalf("prepareWorkDir: %v", err)
	}
	return d
}

func (m *driverMachine) cleanup() {
	m.mu.Lock()
	m.gateResolve = false
	m.gateMount = false
	m.gateTeardown = false
	m.mu.Unlock()
	for _, p := range m.prepares {
		p.cancel()
	}
	for _, r := range m.releases {
		r.canceled = true
		r.cancel()
	}
	m.unblockAllGates(nil)
	synctest.Wait()
	if m.driver != nil {
		// Release any held leases so a parked Drain returns promptly.
		_ = m.driver.ReconcileImages(context.Background(), nil)
		m.unblockAllGates(nil)
		synctest.Wait()
		_ = m.driver.Close()
		m.driver = nil
	}
	_ = os.RemoveAll(m.root)
}

func (m *driverMachine) unblockAllGates(rt *rapid.T) {
	for {
		// Drain teardown gates before prepare gates so already-committed
		// releases finish and reap before parked prepares proceed.
		m.mu.Lock()
		tgs := m.teardownGates
		m.teardownGates = nil
		m.mu.Unlock()
		if len(tgs) > 0 {
			for _, g := range tgs {
				g.finish()
			}
			if rt != nil {
				m.reap(rt)
			} else {
				synctest.Wait()
			}
			continue
		}
		m.mu.Lock()
		rgs := m.resolveGates
		mgs := m.mountGates
		m.resolveGates = nil
		m.mountGates = nil
		m.mu.Unlock()
		if len(rgs) == 0 && len(mgs) == 0 {
			return
		}
		for _, g := range rgs {
			g.finish(nil)
		}
		for _, g := range mgs {
			g.finish(mountOK)
		}
		if rt != nil {
			m.reap(rt)
		} else {
			synctest.Wait()
		}
	}
}

func (m *driverMachine) recordAuth(where string, auth *client.AuthConfig) {
	if m.selfRenewal > 0 && auth != nil {
		m.mu.Lock()
		m.leakedAuth = append(m.leakedAuth, where)
		m.mu.Unlock()
	}
}

func (m *driverMachine) recordDecline(ref string, maybe bool) {
	if m.declineTTL <= 0 {
		return
	}
	exp := time.Now().Add(m.declineTTL)
	m.mu.Lock()
	if maybe {
		m.maybeDeclinedUntil[ref] = exp
	} else {
		m.declinedUntil[ref] = exp
	}
	m.mu.Unlock()
}

func (m *driverMachine) declineState(ref string, now time.Time) (declined, maybe bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if exp, ok := m.declinedUntil[ref]; ok && now.Before(exp) {
		declined = true
	}
	if exp, ok := m.maybeDeclinedUntil[ref]; ok && now.Before(exp) {
		maybe = true
	}
	return declined, maybe
}

func (m *driverMachine) resolve(ctx context.Context, ref string, auth *client.AuthConfig) (string, *v1.Config, []string, []string, error) {
	m.recordAuth("resolve", auth)
	m.mu.Lock()
	m.resolveCalls[ref]++
	gated := m.gateResolve
	var g *resolveGate
	if gated {
		g = &resolveGate{ref: ref, ch: make(chan error, 1)}
		m.resolveGates = append(m.resolveGates, g)
	}
	m.mu.Unlock()
	if g != nil {
		defer g.done.Store(true)
		select {
		case err := <-g.ch:
			if err != nil {
				if m.selfRenewal > 0 {
					m.recordDecline(ref, false)
				}
				return "", nil, nil, nil, err
			}
		case <-ctx.Done():
			if m.selfRenewal > 0 {
				// Self-renewal currently caches canceled resolves too; allow
				// either behavior here so this test stays green once fixed.
				m.recordDecline(ref, true)
			}
			return "", nil, nil, nil, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		if m.selfRenewal > 0 {
			m.recordDecline(ref, true)
		}
		return "", nil, nil, nil, err
	}
	img := propImageByRef(ref)
	return img.digest, &v1.Config{Entrypoint: []string{"/bin/agent"}}, slices.Clone(img.diffIDs), slices.Clone(img.diffIDs), nil
}

func (m *driverMachine) mount(ctx context.Context, env *MountEnv) (*MountedLayers, error) {
	m.recordAuth("mount", env.AuthConfig)
	m.mu.Lock()
	m.mountCalls[env.ImageRef]++
	gated := m.gateMount
	var g *mountGate
	if gated {
		g = &mountGate{ref: env.ImageRef, ch: make(chan mountOutcome, 1)}
		m.mountGates = append(m.mountGates, g)
	}
	m.mu.Unlock()
	out := mountOK
	if g != nil {
		defer g.done.Store(true)
		select {
		case out = <-g.ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	switch out {
	case mountFailPartial:
		id := m.seq.Add(1)
		vk := fmt.Sprintf("partial-view-%d", id)
		c0 := fmt.Sprintf("partial-c0-%d", id)
		c1 := fmt.Sprintf("partial-c1-%d", id)
		dir := filepath.Join(m.snap.root, vk)
		_ = os.MkdirAll(dir, 0o700)
		m.snap.mu.Lock()
		m.snap.liveViews[vk] = dir
		m.snap.extraCommitted[c0] = true
		m.snap.extraCommitted[c1] = true
		m.snap.parents[c1] = c0
		m.snap.parents[vk] = c1
		m.snap.mu.Unlock()
		m.mu.Lock()
		m.activeMounts[env.ImageWorkDir] = true
		m.mu.Unlock()
		return &MountedLayers{SnapshotKeys: []string{vk}, CommittedKeys: []string{c0, c1}}, errInjectedPartialMount
	case mountFailView:
		if len(env.ChainInfos) > 0 {
			m.snap.mu.Lock()
			m.snap.failViewNext[env.ChainInfos[len(env.ChainInfos)-1].ChainID] = true
			m.snap.mu.Unlock()
		}
		res, err := StandardMountLayers(ctx, env)
		if err == nil {
			m.mu.Lock()
			m.activeMounts[env.ImageWorkDir] = true
			m.mu.Unlock()
		}
		return res, err
	case mountDecline:
		// Force a fresh Prepare if the top layer is not committed yet; otherwise decline directly.
		top := env.ChainInfos[len(env.ChainInfos)-1].ChainID
		m.snap.mu.Lock()
		alreadyCommitted := m.snap.committed[top]
		if !alreadyCommitted {
			m.snap.declineNext[env.CanonicalRef] = true
		}
		m.snap.mu.Unlock()
		if alreadyCommitted {
			m.recordDecline(env.ImageRef, false)
			return nil, fmt.Errorf("injected decline: %w", client.ErrNotSupported)
		}
		res, err := StandardMountLayers(ctx, env)
		if errors.Is(err, client.ErrNotSupported) {
			m.recordDecline(env.ImageRef, false)
		}
		return res, err
	case mountFailUnlistable:
		res, err := StandardMountLayers(ctx, env)
		if err != nil {
			return res, err
		}
		m.mu.Lock()
		m.activeMounts[env.ImageWorkDir] = true
		m.mu.Unlock()
		res.MountDirs[0] = filepath.Join(m.snap.root, "missing-dir")
		return res, nil
	case mountFailPersist:
		res, err := StandardMountLayers(ctx, env)
		if err != nil {
			return res, err
		}
		m.mu.Lock()
		m.activeMounts[env.ImageWorkDir] = true
		m.mu.Unlock()
		// A directory at lease.json makes os.WriteFile fail with EISDIR, even as root.
		if err := os.MkdirAll(filepath.Join(env.ImageWorkDir, leaseMetadataFile), 0o700); err != nil {
			return res, err
		}
		return res, nil
	default:
		res, err := StandardMountLayers(ctx, env)
		if err != nil {
			return res, err
		}
		m.mu.Lock()
		m.activeMounts[env.ImageWorkDir] = true
		m.mu.Unlock()
		return res, nil
	}
}

func (m *driverMachine) onWarmHit(_ context.Context, _ string, req *client.PrepareRequest) {
	m.recordAuth("warmHit", req.AuthConfig)
}

func (m *driverMachine) onAuthRefresh(_ context.Context, _ string, req *client.RefreshRequest) error {
	m.recordAuth("authRefresh", req.AuthConfig)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.selfRenewal > 0 && req.LeaseID == "" {
		m.selfRenewCalls++
	}
	return m.refreshHookErr
}

func (m *driverMachine) onTeardown(workDir string) {
	m.mu.Lock()
	gated := m.gateTeardown
	var g *teardownGate
	if gated {
		g = &teardownGate{workDir: workDir, ch: make(chan struct{})}
		m.teardownGates = append(m.teardownGates, g)
	}
	m.mu.Unlock()
	if g != nil {
		<-g.ch
	}
	m.mu.Lock()
	delete(m.activeMounts, workDir)
	m.mu.Unlock()
}

func (m *driverMachine) pruneDoneGates() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resolveGates = slices.DeleteFunc(m.resolveGates, func(g *resolveGate) bool { return g.done.Load() })
	m.mountGates = slices.DeleteFunc(m.mountGates, func(g *mountGate) bool { return g.done.Load() })
}

func (m *driverMachine) hasPending() bool {
	return len(m.prepares) > 0 || len(m.releases) > 0 || len(m.reconciles) > 0 || m.hasTeardownGate()
}

func (m *driverMachine) hasTeardownGate() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.teardownGates) > 0
}

func (m *driverMachine) modelCount(ref string) int {
	n := 0
	for _, r := range m.held {
		if r == ref {
			n++
		}
	}
	return n
}

func (m *driverMachine) armModelIdle(ref string) {
	if m.modelCount(ref) > 0 {
		delete(m.idleUntil, ref)
		return
	}
	if m.idleTTL > 0 && !m.draining {
		m.idleUntil[ref] = time.Now().Add(m.idleTTL)
	} else {
		delete(m.idleUntil, ref)
	}
}

func (m *driverMachine) setHeld(leaseID, ref string) {
	m.nextGen++
	m.held[leaseID] = ref
	m.heldGen[leaseID] = m.nextGen
}

func (m *driverMachine) reap(rt *rapid.T) {
	synctest.Wait()
	m.pruneDoneGates()

	// Collect completed prepares before completed releases, because a release
	// queued behind an in-flight prepare only proceeds after flight.done closes.
	var stillPrep []*pendingPrepare
	var donePrep []*pendingPrepare
	for _, p := range m.prepares {
		select {
		case <-p.done:
			donePrep = append(donePrep, p)
		default:
			stillPrep = append(stillPrep, p)
		}
	}
	m.prepares = stillPrep

	now := time.Now()
	for _, p := range donePrep {
		if p.err == nil {
			want := propImageByRef(p.ref)
			if p.res == nil || p.res.ImageDigest != want.digest || len(p.res.LayerDirs) != len(want.diffIDs) {
				rt.Fatalf("PrepareImage(%s, %s) = %+v, want digest %s and %d layers", p.ref, p.leaseID, p.res, want.digest, len(want.diffIDs))
			}
			m.setHeld(p.leaseID, p.ref)
			delete(m.idleUntil, p.ref)
			continue
		}
		declined, maybeDeclined := m.declineState(p.ref, now)
		switch {
		case errors.Is(p.err, errLeaseConflict):
			if !p.mayConflict {
				rt.Fatalf("PrepareImage(%s, %s) unexpected conflict: %v", p.ref, p.leaseID, p.err)
			}
			m.reach.prepareConflict++
		case errors.Is(p.err, client.ErrNotSupported):
			if !m.draining && !p.sawDecline && !declined && !maybeDeclined {
				rt.Fatalf("PrepareImage(%s, %s) unexpected ErrNotSupported: %v", p.ref, p.leaseID, p.err)
			}
		case errors.Is(p.err, context.Canceled):
			if !p.canceled && !p.sawCancelOnRef {
				rt.Fatalf("PrepareImage(%s, %s) unexpected cancellation: %v", p.ref, p.leaseID, p.err)
			}
		case errors.Is(p.err, errInjectedResolve) && p.sawResolveFail:
		case errors.Is(p.err, errInjectedPartialMount) && p.sawPartialFail:
		case p.sawViewFail && strings.Contains(p.err.Error(), "injected view failure"):
		case p.sawPersistFail && errors.Is(p.err, syscall.EISDIR):
		case p.sawUnlistableFail && (strings.Contains(p.err.Error(), "missing-dir") || errors.Is(p.err, context.DeadlineExceeded)):
		default:
			rt.Fatalf("PrepareImage(%s, %s) unexpected error: %v", p.ref, p.leaseID, p.err)
		}
	}

	var stillRel []*pendingRelease
	for _, r := range m.releases {
		select {
		case <-r.done:
			if r.canceled && (errors.Is(r.err, context.Canceled) || errors.Is(r.err, context.DeadlineExceeded)) {
				continue
			}
			ref, held := m.held[r.leaseID]
			matchesTarget := held && r.hadTarget && ref == r.targetRef && (r.waitedOnFlight || m.heldGen[r.leaseID] == r.targetGen)
			wantMismatch := matchesTarget && r.digest != "" && r.digest != propImageByRef(ref).digest
			if wantMismatch {
				if !errors.Is(r.err, errLeaseMismatch) {
					rt.Fatalf("ReleaseImage(%s, %q) on %s = %v, want errLeaseMismatch", r.leaseID, r.digest, ref, r.err)
				}
				m.reach.releaseMismatch++
			} else {
				if r.err != nil {
					rt.Fatalf("ReleaseImage(%s, %q) = %v, want nil (held=%v ref=%q)", r.leaseID, r.digest, r.err, held, ref)
				}
				if matchesTarget {
					delete(m.held, r.leaseID)
					delete(m.heldGen, r.leaseID)
					m.armModelIdle(ref)
				}
			}
		default:
			stillRel = append(stillRel, r)
		}
	}
	m.releases = stillRel

	var stillRec []*pendingReconcile
	for _, rc := range m.reconciles {
		select {
		case <-rc.done:
			if rc.err != nil {
				rt.Fatalf("ReconcileImages unexpected error: %v", rc.err)
			}
		default:
			stillRec = append(stillRec, rc)
		}
	}
	m.reconciles = stillRec

	// Drop expired idle deadlines from the model.
	for ref, until := range m.idleUntil {
		if !now.Before(until) {
			delete(m.idleUntil, ref)
		}
	}
}

func (m *driverMachine) pickLeaseID(rt *rapid.T) string {
	var heldIDs []string
	for _, id := range propLeaseIDs {
		if _, ok := m.held[id]; ok {
			heldIDs = append(heldIDs, id)
		}
	}
	if len(heldIDs) > 0 && rapid.SampledFrom([]bool{true, true, true, false}).Draw(rt, "pickHeld") {
		return rapid.SampledFrom(heldIDs).Draw(rt, "leaseID")
	}
	return rapid.SampledFrom(propLeaseIDs).Draw(rt, "leaseID")
}

func (m *driverMachine) isLeasePendingPrepare(leaseID string) bool {
	for _, p := range m.prepares {
		if p.leaseID == leaseID {
			return true
		}
	}
	return false
}

func (m *driverMachine) tearingDownRefs() []string {
	m.mu.Lock()
	dirs := make(map[string]bool, len(m.teardownGates))
	for _, g := range m.teardownGates {
		dirs[g.workDir] = true
	}
	m.mu.Unlock()
	if len(dirs) == 0 {
		return nil
	}
	var refs []string
	for _, img := range propImages {
		if dirs[m.driver.imageWorkDir(img.ref)] {
			refs = append(refs, img.ref)
		}
	}
	return refs
}

func (m *driverMachine) stepStartPrepare(rt *rapid.T) {
	// Advance 1ns so StandardMountLayers gets a distinct UnixNano runID on
	// successive mounts inside the frozen synctest clock.
	time.Sleep(time.Nanosecond)
	m.reap(rt)

	var ref string
	if tdRefs := m.tearingDownRefs(); len(tdRefs) > 0 && rapid.SampledFrom([]bool{true, true, true, false}).Draw(rt, "pickTDRef") {
		ref = rapid.SampledFrom(tdRefs).Draw(rt, "tdImg")
	} else {
		ref = propImages[rapid.IntRange(0, len(propImages)-1).Draw(rt, "img")].ref
	}
	leaseID := rapid.SampledFrom(propLeaseIDs).Draw(rt, "leaseID")
	// Avoid starting a second concurrent PrepareImage for a leaseID that is
	// already awaiting a ReleaseImage, so the sequential model stays exact.
	for _, r := range m.releases {
		if r.leaseID == leaseID {
			return
		}
	}
	withAuth := rapid.Bool().Draw(rt, "withAuth")
	gateRes := rapid.SampledFrom([]bool{true, false, false}).Draw(rt, "gateResolve")
	gateMnt := rapid.SampledFrom([]bool{true, true, false}).Draw(rt, "gateMount")

	m.driver.mu.Lock()
	_, wasInFlight := m.driver.inflight[ref]
	_, wasSweeping := m.driver.sweeping[m.driver.imageWorkDir(ref)]
	existingLease, wasMounted := m.driver.leases[ref]
	wasWarm := wasMounted && !existingLease.evicted && existingLease.config != nil && layersExist(existingLease.layers)
	heldRef, heldOK := m.driver.leaseRefs[leaseID]
	m.driver.mu.Unlock()
	wasConflict := heldOK && heldRef != ref
	if wasInFlight {
		m.reach.prepareOverlap++
		if m.hasTeardownGate() {
			m.reach.teardownOverlap++
		}
	} else if wasMounted {
		m.reach.prepareWarm++
	} else {
		m.reach.prepareCold++
	}

	now := time.Now()
	wasDeclined, wasMaybeDeclined := m.declineState(ref, now)

	m.mu.Lock()
	m.gateResolve = gateRes
	m.gateMount = gateMnt
	resBefore := m.resolveCalls[ref]
	mntBefore := m.mountCalls[ref]
	m.mu.Unlock()

	mayConflict := wasConflict
	for _, q := range m.prepares {
		if q.leaseID == leaseID && q.ref != ref {
			mayConflict = true
			q.mayConflict = true
		}
	}

	var auth *client.AuthConfig
	if withAuth {
		auth = &client.AuthConfig{Username: "u", Password: "secret-" + leaseID}
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &pendingPrepare{
		leaseID:     leaseID,
		ref:         ref,
		cancel:      cancel,
		mayConflict: mayConflict,
		done:        make(chan struct{}),
	}
	m.prepares = append(m.prepares, p)
	go func() {
		defer close(p.done)
		p.res, p.err = m.driver.PrepareImage(ctx, &client.PrepareRequest{
			ImageRef:   ref,
			LeaseID:    leaseID,
			AuthConfig: auth,
		})
	}()
	m.reap(rt)
	switch {
	case m.draining:
		select {
		case <-p.done:
			if !errors.Is(p.err, client.ErrNotSupported) {
				rt.Fatalf("PrepareImage while draining = %v, want ErrNotSupported", p.err)
			}
		default:
			rt.Fatalf("PrepareImage started while draining stayed pending")
		}
	case wasConflict:
		select {
		case <-p.done:
			if !errors.Is(p.err, errLeaseConflict) {
				rt.Fatalf("PrepareImage(%s, %s) with lease on %s = %v, want errLeaseConflict", ref, leaseID, heldRef, p.err)
			}
		default:
			rt.Fatalf("conflicting PrepareImage(%s, %s) stayed pending", ref, leaseID)
		}
	case !wasInFlight && !wasSweeping && !wasWarm && wasDeclined:
		m.mu.Lock()
		resAfter := m.resolveCalls[ref]
		mntAfter := m.mountCalls[ref]
		m.mu.Unlock()
		if resAfter != resBefore || mntAfter != mntBefore {
			rt.Fatalf("declined PrepareImage(%s, %s) bypassed decline cache (resolve %d->%d, mount %d->%d)",
				ref, leaseID, resBefore, resAfter, mntBefore, mntAfter)
		}
		select {
		case <-p.done:
			if !errors.Is(p.err, client.ErrNotSupported) {
				rt.Fatalf("declined PrepareImage(%s, %s) = %v, want ErrNotSupported", ref, leaseID, p.err)
			}
		default:
			rt.Fatalf("declined PrepareImage(%s, %s) stayed pending", ref, leaseID)
		}
		m.reach.declineCacheHit++
	case !wasInFlight && !wasSweeping && (wasWarm || (!wasDeclined && !wasMaybeDeclined && !gateRes && !gateMnt)):
		select {
		case <-p.done:
			if p.err != nil {
				rt.Fatalf("clean PrepareImage(%s, %s) = %v, want nil", ref, leaseID, p.err)
			}
		default:
			rt.Fatalf("ungated clean PrepareImage(%s, %s) stayed pending", ref, leaseID)
		}
	}
}

func (m *driverMachine) stepFinishResolve(rt *rapid.T) {
	m.mu.Lock()
	n := len(m.resolveGates)
	m.mu.Unlock()
	if n == 0 {
		return
	}
	idx := rapid.IntRange(0, n-1).Draw(rt, "resolveIdx")
	gateAfter := rapid.Bool().Draw(rt, "gateMountAfterResolve")
	fail := rapid.IntRange(0, 3).Draw(rt, "resolveOutcome") == 0
	m.mu.Lock()
	g := m.resolveGates[idx]
	m.resolveGates = slices.Delete(m.resolveGates, idx, idx+1)
	m.gateMount = gateAfter
	m.mu.Unlock()

	if fail {
		m.reach.resolveFail++
		for _, p := range m.prepares {
			if p.ref == g.ref {
				p.sawResolveFail = true
				if m.selfRenewal > 0 {
					p.sawDecline = true
				}
			}
		}
		g.finish(errInjectedResolve)
	} else {
		g.finish(nil)
	}
	m.reap(rt)
}

func (m *driverMachine) stepFinishMount(rt *rapid.T) {
	m.mu.Lock()
	n := len(m.mountGates)
	m.mu.Unlock()
	if n == 0 {
		return
	}
	idx := rapid.IntRange(0, n-1).Draw(rt, "mountIdx")
	out := rapid.SampledFrom([]mountOutcome{
		mountOK, mountOK,
		mountFailPartial, mountDecline, mountFailView, mountFailPersist, mountFailUnlistable,
	}).Draw(rt, "mountOutcome")
	m.mu.Lock()
	g := m.mountGates[idx]
	m.mountGates = slices.Delete(m.mountGates, idx, idx+1)
	m.mu.Unlock()

	for _, p := range m.prepares {
		if p.ref != g.ref {
			continue
		}
		switch out {
		case mountFailPartial:
			p.sawPartialFail = true
		case mountFailView:
			p.sawViewFail = true
		case mountDecline:
			p.sawDecline = true
		case mountFailPersist:
			p.sawPersistFail = true
		case mountFailUnlistable:
			p.sawUnlistableFail = true
		}
	}
	switch out {
	case mountFailPartial:
		m.reach.mountFailPartial++
	case mountFailView:
		m.reach.mountFailView++
	case mountDecline:
		m.reach.mountDecline++
	case mountFailPersist:
		m.reach.mountFailPersist++
	case mountFailUnlistable:
		m.reach.mountFailUnlistable++
	}
	g.finish(out)
	if out == mountFailUnlistable {
		// Let probeListable's 20ms timeout expire.
		time.Sleep(50 * time.Millisecond)
	}
	m.reap(rt)
}

func (m *driverMachine) stepCancelPrepare(rt *rapid.T) {
	if len(m.prepares) == 0 {
		return
	}
	idx := rapid.IntRange(0, len(m.prepares)-1).Draw(rt, "cancelIdx")
	p := m.prepares[idx]
	p.canceled = true
	for _, q := range m.prepares {
		if q.ref == p.ref {
			q.sawCancelOnRef = true
			if m.selfRenewal > 0 {
				q.sawDecline = true
			}
		}
	}
	p.cancel()
	m.reach.prepareCancel++
	m.reap(rt)
}

func (m *driverMachine) stepRelease(rt *rapid.T) {
	// Prefer an active lease when one exists so calls frequently hit held
	// leases while still exercising unknown ones.
	leaseID := m.pickLeaseID(rt)
	// Keep at most one pending ReleaseImage per leaseID so concurrent
	// mismatch/release ordering stays deterministic in the model.
	for _, r := range m.releases {
		if r.leaseID == leaseID {
			return
		}
	}
	// Skip a follower PrepareImage whose leaseID is not yet in d.leaseRefs;
	// releasing a leader in flight IS exercised because d.leaseRefs holds it.
	m.driver.mu.Lock()
	driverRef, inDriver := m.driver.leaseRefs[leaseID]
	_, refBusy := m.driver.inflight[driverRef]
	m.driver.mu.Unlock()
	if !inDriver && m.isLeasePendingPrepare(leaseID) {
		return
	}
	// Avoid racing a ReleaseImage with a parked follower PrepareImage for the
	// same leaseID (including one parked on another image while driverRef is
	// idle), keeping the sequential model unambiguous.
	if inDriver {
		if !refBusy && m.isLeasePendingPrepare(leaseID) {
			return
		}
		if refBusy {
			cnt := 0
			for _, p := range m.prepares {
				if p.leaseID == leaseID {
					if p.ref != driverRef {
						return
					}
					cnt++
				}
			}
			if cnt > 1 {
				return
			}
		}
	}

	kind := rapid.SampledFrom([]int{0, 0, 1, 1, 2}).Draw(rt, "digestKind")
	var digest string
	switch kind {
	case 0:
		if inDriver {
			digest = propImageByRef(driverRef).digest
		} else {
			digest = propImages[0].digest
		}
		m.reach.releaseExact++
	case 1:
		digest = ""
		m.reach.releaseEmpty++
	case 2:
		digest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	}
	if !inDriver {
		m.reach.releaseUnknown++
	} else if refBusy {
		m.reach.releaseInFlight++
	}

	gateTD := rapid.SampledFrom([]bool{true, true, true, false}).Draw(rt, "gateTeardown")
	m.mu.Lock()
	m.gateTeardown = gateTD
	m.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	r := &pendingRelease{
		leaseID:        leaseID,
		digest:         digest,
		targetRef:      driverRef,
		targetGen:      m.heldGen[leaseID],
		hadTarget:      inDriver,
		waitedOnFlight: refBusy,
		cancel:         cancel,
		done:           make(chan struct{}),
	}
	m.releases = append(m.releases, r)
	go func() {
		defer close(r.done)
		r.err = m.driver.ReleaseImage(ctx, &client.ReleaseRequest{LeaseID: leaseID, ImageDigest: digest})
	}()
	m.reap(rt)

	m.mu.Lock()
	m.gateTeardown = false
	m.mu.Unlock()
}

func (m *driverMachine) stepFinishTeardown(rt *rapid.T) {
	m.mu.Lock()
	n := len(m.teardownGates)
	m.mu.Unlock()
	if n == 0 {
		return
	}
	idx := rapid.IntRange(0, n-1).Draw(rt, "tdIdx")
	m.mu.Lock()
	g := m.teardownGates[idx]
	m.teardownGates = slices.Delete(m.teardownGates, idx, idx+1)
	m.mu.Unlock()
	g.finish()
	m.reap(rt)
}

func (m *driverMachine) stepReconcile(rt *rapid.T) {
	// Concurrent ReconcileImages calls racing in sweepOrphanWorkDirs are a
	// known bug reproduced in rl_bug_repro_test.go; serialize them here.
	if len(m.reconciles) > 0 {
		return
	}
	empty := rapid.IntRange(0, 2).Draw(rt, "reconcileEmpty") == 0
	var active []*client.ActiveLease
	if !empty {
		for _, id := range propLeaseIDs {
			ref, ok := m.held[id]
			if !ok {
				continue
			}
			if rapid.Bool().Draw(rt, "keep_"+id) {
				active = append(active, &client.ActiveLease{
					LeaseID:     id,
					ImageRef:    ref,
					ImageDigest: propImageByRef(ref).digest,
				})
			}
		}
		if rapid.Bool().Draw(rt, "addStale") {
			active = append(active, &client.ActiveLease{
				LeaseID:     "stale/never",
				ImageRef:    "example.com/repo/never:v1",
				ImageDigest: "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
			})
		}
	}
	if len(active) == 0 {
		m.reach.reconcileEmpty++
	} else {
		m.reach.reconcileSubset++
	}
	if len(m.prepares) > 0 || m.hasTeardownGate() {
		m.reach.reconcileInFlight++
		if m.hasTeardownGate() {
			m.reach.teardownOverlap++
		}
	}

	// Snapshot which refs are in flight and mounted before ReconcileImages runs.
	m.driver.mu.Lock()
	busy := make(map[string]bool, len(m.driver.inflight))
	for ref := range m.driver.inflight {
		busy[ref] = true
	}
	mounted := make(map[string]bool, len(m.driver.leases))
	for ref := range m.driver.leases {
		mounted[ref] = true
	}
	m.driver.mu.Unlock()

	rc := &pendingReconcile{done: make(chan struct{})}
	m.reconciles = append(m.reconciles, rc)
	go func() {
		defer close(rc.done)
		rc.err = m.driver.ReconcileImages(context.Background(), active)
	}()

	// Update the model to match ReconcileImages's contract: keep leases in
	// active (for images that exist or are in flight) plus leases on in-flight
	// refs; drop all idle images not in flight.
	nextHeld := make(map[string]string)
	nextGen := make(map[string]uint64)
	for _, a := range active {
		if a.ImageRef == "example.com/repo/never:v1" {
			continue
		}
		if mounted[a.ImageRef] || busy[a.ImageRef] {
			nextHeld[a.LeaseID] = a.ImageRef
			nextGen[a.LeaseID] = m.heldGen[a.LeaseID]
		}
	}
	for id, ref := range m.held {
		if busy[ref] {
			nextHeld[id] = ref
			nextGen[id] = m.heldGen[id]
		}
	}
	m.held = nextHeld
	m.heldGen = nextGen
	clear(m.idleUntil)
	m.reap(rt)
}

func (m *driverMachine) stepRefreshAuth(rt *rapid.T) {
	// Prefer an active lease when one exists so calls frequently hit held
	// leases while still exercising unknown ones.
	leaseID := m.pickLeaseID(rt)
	m.driver.mu.Lock()
	ref, inDriver := m.driver.leaseRefs[leaseID]
	_, busy := m.driver.inflight[ref]
	m.driver.mu.Unlock()
	if inDriver && busy {
		return
	}
	fail := rapid.IntRange(0, 3).Draw(rt, "refreshFail") == 0
	m.mu.Lock()
	if fail {
		m.refreshHookErr = errors.New("injected refresh error")
	} else {
		m.refreshHookErr = nil
	}
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.refreshHookErr = nil
		m.mu.Unlock()
	}()

	got, err := m.driver.RefreshAuth(context.Background(), &client.RefreshRequest{
		LeaseID:    leaseID,
		AuthConfig: &client.AuthConfig{Username: "u", Password: "fresh"},
	})
	if !inDriver {
		m.reach.refreshNotHeld++
		if !errors.Is(err, errLeaseNotHeld) {
			rt.Fatalf("RefreshAuth(%s) on unheld lease = %v, want errLeaseNotHeld", leaseID, err)
		}
		if m.driver.holdsLease(leaseID) {
			rt.Fatalf("RefreshAuth(%s) took a lease", leaseID)
		}
		return
	}
	m.reach.refreshHeld++
	if got != m.authRefresh {
		rt.Fatalf("RefreshAuth(%s) mode = %v, want %v", leaseID, got, m.authRefresh)
	}
	if m.selfRenewal > 0 {
		if err != nil {
			rt.Fatalf("RefreshAuth(%s) with selfRenewal = %v, want nil", leaseID, err)
		}
	} else if (err != nil) != fail {
		rt.Fatalf("RefreshAuth(%s) err = %v, wantErr %v", leaseID, err, fail)
	}
}

func (m *driverMachine) stepDrain(rt *rapid.T) {
	if m.draining {
		return
	}
	m.draining = true
	m.reach.drainStarted++
	clear(m.idleUntil)
	m.drainDone = make(chan bool, 1)
	go func() {
		m.drainDone <- m.driver.Drain(context.Background())
	}()
	m.reap(rt)
	if !m.driver.Draining() {
		rt.Fatalf("Draining() = false after Drain started")
	}
	ok, err := m.driver.CanProvide(context.Background(), &client.PrepareRequest{ImageRef: propImages[0].ref})
	if err != nil || ok {
		rt.Fatalf("CanProvide while draining = (%v, %v), want (false, nil)", ok, err)
	}
}

func (m *driverMachine) stepAdvanceClock(rt *rapid.T) {
	now := time.Now()
	var delta time.Duration
	switch rapid.SampledFrom([]int{0, 0, 1, 1, 2, 3}).Draw(rt, "clockKind") {
	case 0:
		// Advance to just before the earliest idle deadline when one exists.
		var earliest time.Time
		for _, u := range m.idleUntil {
			if earliest.IsZero() || u.Before(earliest) {
				earliest = u
			}
		}
		if !earliest.IsZero() && earliest.Sub(now) > time.Nanosecond {
			delta = earliest.Sub(now) - time.Nanosecond
		} else {
			delta = 5 * time.Second
		}
	case 1:
		delta = m.idleTTL + time.Second
	case 2:
		delta = 15 * time.Second
	case 3:
		delta = 35 * time.Second
	}

	hadIdle := make(map[string]time.Time, len(m.idleUntil))
	for k, v := range m.idleUntil {
		hadIdle[k] = v
	}
	gateTD := rapid.Bool().Draw(rt, "gateIdleTeardown")
	m.mu.Lock()
	renewBefore := m.selfRenewCalls
	m.gateTeardown = gateTD
	m.mu.Unlock()

	time.Sleep(delta)
	m.reap(rt)

	m.mu.Lock()
	m.gateTeardown = false
	if m.selfRenewCalls > renewBefore {
		m.reach.selfRenewalTick++
	}
	m.mu.Unlock()

	after := time.Now()
	for ref, until := range hadIdle {
		if m.modelCount(ref) > 0 || m.draining {
			continue
		}
		if after.Before(until) {
			m.reach.idleKeptBeforeTTL++
		} else {
			m.reach.idleEvicted++
		}
	}
}

func (m *driverMachine) stepReprepareMissing(rt *rapid.T) {
	// Only exercise a succeeding re-prepare here. A failing re-prepare leaks
	// the previous idle lease and its snapshots; see rl_bug_repro_test.go.
	if m.draining {
		return
	}
	var targetRef string
	var layerDir string
	var leaseID string
	m.driver.mu.Lock()
	for _, img := range propImages {
		if _, busy := m.driver.inflight[img.ref]; busy {
			continue
		}
		if _, swept := m.driver.sweeping[m.driver.imageWorkDir(img.ref)]; swept {
			continue
		}
		l, ok := m.driver.leases[img.ref]
		if !ok || l.evicted || len(l.layers) == 0 {
			continue
		}
		if m.driver.isDeclinedLocked(img.ref, time.Now()) {
			continue
		}
		// Pick a leaseID with no pending call that is free or already on img.ref.
		for _, id := range propLeaseIDs {
			if m.isLeasePendingPrepare(id) {
				continue
			}
			hasRel := false
			for _, r := range m.releases {
				if r.leaseID == id {
					hasRel = true
					break
				}
			}
			if hasRel {
				continue
			}
			if r, ok := m.driver.leaseRefs[id]; ok && r != img.ref {
				continue
			}
			if r, ok := m.held[id]; ok && r != img.ref {
				continue
			}
			targetRef = img.ref
			layerDir = l.layers[0]
			leaseID = id
			break
		}
		if targetRef != "" {
			break
		}
	}
	m.driver.mu.Unlock()
	if targetRef == "" {
		return
	}
	if err := os.RemoveAll(layerDir); err != nil {
		rt.Fatalf("RemoveAll(%s): %v", layerDir, err)
	}
	time.Sleep(time.Nanosecond)
	m.reap(rt)
	m.mu.Lock()
	m.gateResolve = false
	m.gateMount = false
	m.gateTeardown = false
	m.mu.Unlock()
	res, err := m.driver.PrepareImage(context.Background(), &client.PrepareRequest{
		ImageRef: targetRef,
		LeaseID:  leaseID,
	})
	if err != nil {
		rt.Fatalf("re-prepare %s after missing layer: %v", targetRef, err)
	}
	if !layersExist(res.LayerDirs) {
		rt.Fatalf("re-prepared layers missing: %v", res.LayerDirs)
	}
	m.setHeld(leaseID, targetRef)
	delete(m.idleUntil, targetRef)
	m.reach.reprepareMissing++
}

func (m *driverMachine) stepRestart(rt *rapid.T) {
	if m.draining {
		return
	}
	// Settle in-flight operations before simulating a restart so no goroutine
	// of the old driver stays parked inside the bubble.
	m.mu.Lock()
	m.gateResolve = false
	m.gateMount = false
	m.gateTeardown = false
	m.mu.Unlock()
	m.unblockAllGates(rt)
	m.reap(rt)
	if m.hasPending() {
		return
	}
	if err := m.driver.Close(); err != nil {
		rt.Fatalf("Close: %v", err)
	}
	m.driver.mu.Lock()
	for ref, l := range m.driver.leases {
		if l.idleTimer != nil {
			m.driver.mu.Unlock()
			rt.Fatalf("Close left idleTimer armed on %q", ref)
		}
	}
	if m.driver.conn != nil {
		m.driver.mu.Unlock()
		rt.Fatalf("Close left conn open")
	}
	m.driver.mu.Unlock()
	m.driver = m.openDriver(rt)
	// Reconcile immediately after restart; PrepareImage arriving before
	// ReconcileImages is a known leak reproduced in rl_bug_repro_test.go.
	var active []*client.ActiveLease
	nextHeld := make(map[string]string)
	for _, id := range propLeaseIDs {
		ref, ok := m.held[id]
		if !ok {
			continue
		}
		if rapid.Bool().Draw(rt, "survive_"+id) {
			active = append(active, &client.ActiveLease{
				LeaseID:     id,
				ImageRef:    ref,
				ImageDigest: propImageByRef(ref).digest,
			})
			nextHeld[id] = ref
		}
	}
	if err := m.driver.ReconcileImages(context.Background(), active); err != nil {
		rt.Fatalf("ReconcileImages after restart: %v", err)
	}
	m.held = nextHeld
	nextGen := make(map[string]uint64, len(nextHeld))
	for id := range nextHeld {
		m.nextGen++
		nextGen[id] = m.nextGen
	}
	m.heldGen = nextGen
	clear(m.idleUntil)
	m.mu.Lock()
	clear(m.declinedUntil)
	clear(m.maybeDeclinedUntil)
	m.mu.Unlock()
	m.reach.restart++
	m.reap(rt)
}

func (m *driverMachine) checkInvariants(rt *rapid.T) {
	m.mu.Lock()
	leaked := slices.Clone(m.leakedAuth)
	activeMounts := make(map[string]bool, len(m.activeMounts))
	for k, v := range m.activeMounts {
		activeMounts[k] = v
	}
	m.mu.Unlock()
	if len(leaked) > 0 {
		rt.Fatalf("self-renewing driver forwarded caller AuthConfig to %v", leaked)
	}

	m.driver.mu.Lock()
	leaseRefs := make(map[string]string, len(m.driver.leaseRefs))
	for k, v := range m.driver.leaseRefs {
		leaseRefs[k] = v
	}
	inflight := make(map[string]bool, len(m.driver.inflight))
	for k := range m.driver.inflight {
		inflight[k] = true
	}
	type leaseSnap struct {
		evicted bool
		keys    []string
		layers  []string
		workDir string
	}
	leases := make(map[string]leaseSnap, len(m.driver.leases))
	for k, l := range m.driver.leases {
		leases[k] = leaseSnap{
			evicted: l.evicted,
			keys:    slices.Clone(l.snapshotKeys),
			layers:  slices.Clone(l.layers),
			workDir: l.workDir,
		}
	}
	sweeping := len(m.driver.sweeping)
	m.driver.mu.Unlock()

	// Every held lease whose image is not in flight must have a non-nil lease
	// entry (ReleaseImage and RefreshAuth dereference d.leases[ref] directly).
	for id, ref := range leaseRefs {
		if inflight[ref] {
			continue
		}
		if _, ok := leases[ref]; !ok {
			rt.Fatalf("lease %q points to %q with no entry in d.leases and no flight", id, ref)
		}
	}

	m.snap.mu.Lock()
	liveViews := make(map[string]string, len(m.snap.liveViews))
	for k, v := range m.snap.liveViews {
		liveViews[k] = v
	}
	livePreps := len(m.snap.livePreps)
	extraCommitted := len(m.snap.extraCommitted)
	m.snap.mu.Unlock()

	// No use-after-unmount for any active lease.
	for id, ref := range m.held {
		if inflight[ref] {
			continue
		}
		l, ok := leases[ref]
		if !ok || l.evicted {
			rt.Fatalf("active lease %q on %q lost its lease entry (ok=%v evicted=%v)", id, ref, ok, l.evicted)
		}
		for _, key := range l.keys {
			if _, ok := liveViews[key]; !ok {
				rt.Fatalf("active lease %q on %q had snapshot view %q removed", id, ref, key)
			}
		}
		if !activeMounts[l.workDir] {
			rt.Fatalf("active lease %q on %q had workDir %q unmounted", id, ref, l.workDir)
		}
		if !layersExist(l.layers) {
			rt.Fatalf("active lease %q on %q has missing layer dirs %v", id, ref, l.layers)
		}
		if !exists(filepath.Join(l.workDir, leaseMetadataFile)) {
			rt.Fatalf("active lease %q on %q lost lease.json", id, ref)
		}
	}

	// Strict model and orphan checks whenever no operation is parked.
	if !m.hasPending() && len(inflight) == 0 && sweeping == 0 {
		if len(leaseRefs) != len(m.held) {
			rt.Fatalf("d.leaseRefs = %v, model held = %v", leaseRefs, m.held)
		}
		for id, wantRef := range m.held {
			if got := leaseRefs[id]; got != wantRef {
				rt.Fatalf("d.leaseRefs[%q] = %q, want %q", id, got, wantRef)
			}
		}
		now := time.Now()
		for ref, until := range m.idleUntil {
			if now.Before(until) {
				if _, ok := leases[ref]; !ok {
					rt.Fatalf("idle image %q evicted early at %v (deadline %v)", ref, now, until)
				}
			}
		}
		expectedViews := make(map[string]bool)
		expectedDirs := make(map[string]bool)
		for ref, l := range leases {
			_, isIdle := m.idleUntil[ref]
			if m.modelCount(ref) == 0 && !isIdle {
				rt.Fatalf("orphan lease entry for %q (draining=%v idleTTL=%v)", ref, m.draining, m.idleTTL)
			}
			expectedDirs[l.workDir] = true
			for _, k := range l.keys {
				expectedViews[k] = true
			}
		}
		for k := range liveViews {
			if !expectedViews[k] {
				rt.Fatalf("orphan snapshot view %q (expected %v)", k, expectedViews)
			}
		}
		if livePreps != 0 || extraCommitted != 0 {
			rt.Fatalf("orphan prep=%d or committed=%d snapshots", livePreps, extraCommitted)
		}
		for dir := range activeMounts {
			if !expectedDirs[dir] {
				rt.Fatalf("orphan mount at %q (expected %v)", dir, expectedDirs)
			}
		}
		entries, err := os.ReadDir(m.workDir)
		if err != nil {
			rt.Fatalf("ReadDir(workDir): %v", err)
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			full := filepath.Join(m.workDir, e.Name())
			if !expectedDirs[full] {
				rt.Fatalf("orphan work dir %q (expected %v)", full, expectedDirs)
			}
		}
	}
}

func (m *driverMachine) quiesce(rt *rapid.T) {
	m.mu.Lock()
	m.gateResolve = false
	m.gateMount = false
	m.gateTeardown = false
	m.mu.Unlock()
	m.unblockAllGates(rt)
	m.reap(rt)

	for _, id := range propLeaseIDs {
		ref, ok := m.held[id]
		if !ok {
			continue
		}
		if err := m.driver.ReleaseImage(context.Background(), &client.ReleaseRequest{
			LeaseID:     id,
			ImageDigest: propImageByRef(ref).digest,
		}); err != nil {
			rt.Fatalf("quiesce ReleaseImage(%s): %v", id, err)
		}
		delete(m.held, id)
		delete(m.heldGen, id)
		m.armModelIdle(ref)
	}
	time.Sleep(m.idleTTL + time.Second)
	m.reap(rt)
	m.checkInvariants(rt)

	if len(m.held) != 0 || len(m.idleUntil) != 0 {
		rt.Fatalf("model not empty at quiescence: held=%v idle=%v", m.held, m.idleUntil)
	}
	m.driver.mu.Lock()
	nLeases, nRefs, nFlight, nSweep := len(m.driver.leases), len(m.driver.leaseRefs), len(m.driver.inflight), len(m.driver.sweeping)
	m.driver.mu.Unlock()
	if nLeases != 0 || nRefs != 0 || nFlight != 0 || nSweep != 0 {
		rt.Fatalf("driver not empty at quiescence: leases=%d refs=%d inflight=%d sweeping=%d", nLeases, nRefs, nFlight, nSweep)
	}
	if m.drainDone != nil {
		select {
		case ok := <-m.drainDone:
			if !ok {
				rt.Fatalf("Drain returned false after all leases were released")
			}
		default:
			rt.Fatalf("Drain did not return after all leases were released")
		}
		m.drainDone = nil
	}
	if err := m.driver.Close(); err != nil {
		rt.Fatalf("Close at quiescence: %v", err)
	}
	m.driver = nil
}

func TestDriverLeaseStateMachineProperty(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, ignore) })
	silencePluginSlog(t)

	baseDir := t.TempDir()
	var reach driverReach
	synctestCheck(t, func(rt *rapid.T) {
		reach.trials++
		m := newDriverMachine(baseDir, rt, &reach)
		steps := rapid.IntRange(1, 70).Draw(rt, "steps")
		actions := []string{
			"prep", "finMnt", "rel", "prep", "finRes", "clock",
			"finMnt", "rel", "reprep", "prep", "cancel", "rec",
			"finMnt", "rel", "clock", "prep", "finTD", "refresh",
			"finRes", "finMnt", "rel", "clock", "reprep", "rel",
			"clock", "restart", "drain",
		}
		for i := range steps {
			switch rapid.SampledFrom(actions).Draw(rt, fmt.Sprintf("act_%d", i)) {
			case "prep":
				m.stepStartPrepare(rt)
			case "finRes":
				m.stepFinishResolve(rt)
			case "finMnt":
				m.stepFinishMount(rt)
			case "cancel":
				m.stepCancelPrepare(rt)
			case "rel":
				m.stepRelease(rt)
			case "finTD":
				m.stepFinishTeardown(rt)
			case "rec":
				m.stepReconcile(rt)
			case "refresh":
				m.stepRefreshAuth(rt)
			case "clock":
				m.stepAdvanceClock(rt)
			case "reprep":
				m.stepReprepareMissing(rt)
			case "restart":
				m.stepRestart(rt)
			case "drain":
				// Start drain late in some trials so earlier steps stay active.
				if i >= steps/2 && rapid.SampledFrom([]bool{true, false, false}).Draw(rt, "doDrain") {
					m.stepDrain(rt)
				} else {
					m.stepAdvanceClock(rt)
				}
			}
			m.checkInvariants(rt)
		}
		m.quiesce(rt)
	})

	t.Logf("reach: %+v", reach)
	for name, got := range map[string]int{
		"prepareCold":         reach.prepareCold,
		"prepareWarm":         reach.prepareWarm,
		"prepareOverlap":      reach.prepareOverlap,
		"prepareConflict":     reach.prepareConflict,
		"prepareCancel":       reach.prepareCancel,
		"resolveFail":         reach.resolveFail,
		"mountFailPartial":    reach.mountFailPartial,
		"mountFailView":       reach.mountFailView,
		"mountDecline":        reach.mountDecline,
		"declineCacheHit":     reach.declineCacheHit,
		"mountFailPersist":    reach.mountFailPersist,
		"mountFailUnlistable": reach.mountFailUnlistable,
		"releaseExact":        reach.releaseExact,
		"releaseEmpty":        reach.releaseEmpty,
		"releaseMismatch":     reach.releaseMismatch,
		"releaseUnknown":      reach.releaseUnknown,
		"releaseInFlight":     reach.releaseInFlight,
		"reconcileSubset":     reach.reconcileSubset,
		"reconcileEmpty":      reach.reconcileEmpty,
		"reconcileInFlight":   reach.reconcileInFlight,
		"refreshHeld":         reach.refreshHeld,
		"refreshNotHeld":      reach.refreshNotHeld,
		"selfRenewalTick":     reach.selfRenewalTick,
		"drainStarted":        reach.drainStarted,
		"idleKeptBeforeTTL":   reach.idleKeptBeforeTTL,
		"idleEvicted":         reach.idleEvicted,
		"restart":             reach.restart,
		"reprepareMissing":    reach.reprepareMissing,
		"teardownOverlap":     reach.teardownOverlap,
	} {
		if got == 0 {
			t.Logf("note: generator did not reach branch %q in %d trials", name, reach.trials)
		}
	}
}

func TestDriverPathSafetyAndServerFormProperty(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, ignore) })
	silencePluginSlog(t)

	root := t.TempDir()
	workDir := filepath.Join(root, "work")
	outside := filepath.Join(root, "sentinel")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap := newPropSnapshots(filepath.Join(root, "mounts"))
	const sentinelKey = "sibling-sentinel-view"
	sentinelViewDir := filepath.Join(root, "sibling-view")
	if err := os.MkdirAll(sentinelViewDir, 0o700); err != nil {
		t.Fatal(err)
	}
	snap.mu.Lock()
	snap.liveViews[sentinelKey] = sentinelViewDir
	snap.mu.Unlock()

	var (
		tdMu     sync.Mutex
		tornDown []string
	)
	d, err := NewDriver("safe-provider", "", "safe-snap",
		WithWorkDir(workDir),
		WithSnapshotsClient(snap),
		WithImageResolver(staticResolver(testDiffIDs)),
		WithLeaseIdleTTL(0),
		WithAuthRefresh(imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED),
		WithWorkDirTeardownHook(func(dir string) {
			tdMu.Lock()
			tornDown = append(tornDown, dir)
			tdMu.Unlock()
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	srv := NewServer(d)

	// Place a symlink inside workDir pointing to a sibling dir holding a
	// lease.json for a live sentinel snapshot; sweep must skip it completely.
	sibling := filepath.Join(root, "sibling")
	if err := os.MkdirAll(sibling, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeLeaseMetadata(sibling, &persistedLease{
		ImageRef:     "example.com/sibling:v1",
		SnapshotKeys: []string{sentinelKey},
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(workDir, "link")
	if err := os.Symlink(sibling, link); err != nil {
		t.Fatal(err)
	}

	wrongForms := []imageprovider.LayerForm{
		imageprovider.LayerForm_LAYER_FORM_EROFS,
		imageprovider.LayerForm_LAYER_FORM_ROOTFS,
		imageprovider.LayerForm(99),
	}
	rapid.Check(t, func(rt *rapid.T) {
		ref := rapid.OneOf(
			rapid.SampledFrom([]string{"..", "../sentinel", "../../etc/passwd", "a/../../b", "a\x00b", "version", strings.Repeat("x", 512)}),
			rapid.String().Filter(func(s string) bool { return s != "" }),
		).Draw(rt, "ref")
		leaseID := rapid.OneOf(
			rapid.SampledFrom([]string{"..", "../sentinel", "a/b/c", "a\x00b"}),
			rapid.String().Filter(func(s string) bool { return s != "" }),
		).Draw(rt, "leaseID")
		form := rapid.SampledFrom([]imageprovider.LayerForm{
			imageprovider.LayerForm_LAYER_FORM_UNSPECIFIED,
			imageprovider.LayerForm_LAYER_FORM_DIRS,
			imageprovider.LayerForm_LAYER_FORM_EROFS,
			imageprovider.LayerForm_LAYER_FORM_ROOTFS,
			imageprovider.LayerForm(99),
		}).Draw(rt, "form")

		key := SanitizePathKey(ref)
		if len(key) != 32 {
			rt.Fatalf("SanitizePathKey(%q) len = %d, want 32", ref, len(key))
		}
		if _, err := hex.DecodeString(key); err != nil {
			rt.Fatalf("SanitizePathKey(%q) = %q is not hex: %v", ref, key, err)
		}
		dir := d.imageWorkDir(ref)
		if filepath.Dir(dir) != workDir || filepath.Base(dir) != key {
			rt.Fatalf("imageWorkDir(%q) = %q escapes %q", ref, dir, workDir)
		}

		ctx := context.Background()
		rt.Cleanup(func() {
			_ = d.ReleaseImage(context.Background(), &client.ReleaseRequest{LeaseID: leaseID})
		})
		wantDirs := form == imageprovider.LayerForm_LAYER_FORM_UNSPECIFIED || form == imageprovider.LayerForm_LAYER_FORM_DIRS
		if !wantDirs {
			_, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{ImageRef: ref, LeaseId: leaseID, Form: form})
			if status.Code(err) != codes.Unimplemented {
				rt.Fatalf("PrepareImage(form=%v) = %v, want Unimplemented", form, err)
			}
			if d.holdsLease(leaseID) {
				rt.Fatalf("rejected PrepareImage(form=%v) recorded lease %q", form, leaseID)
			}
			return
		}
		resp, err := srv.PrepareImage(ctx, &imageprovider.PrepareImageRequest{ImageRef: ref, LeaseId: leaseID, Form: form})
		if err != nil {
			rt.Fatalf("PrepareImage(%q, %q): %v", ref, leaseID, err)
		}
		wrongForm := rapid.SampledFrom(wrongForms).Draw(rt, "wrongForm")
		if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{
			LeaseId:     leaseID,
			ImageDigest: resp.GetImageDigest(),
			Form:        wrongForm,
		}); status.Code(err) != codes.InvalidArgument {
			rt.Fatalf("ReleaseImage with wrong form %v = %v, want InvalidArgument", wrongForm, err)
		}
		if !d.holdsLease(leaseID) {
			rt.Fatalf("ReleaseImage with wrong form %v dropped lease %q", wrongForm, leaseID)
		}
		if _, err := srv.ReleaseImage(ctx, &imageprovider.ReleaseImageRequest{
			LeaseId:     leaseID,
			ImageDigest: resp.GetImageDigest(),
			Form:        form,
		}); err != nil {
			rt.Fatalf("ReleaseImage(%q): %v", leaseID, err)
		}
		if !exists(outside) {
			rt.Fatalf("sentinel outside workDir was removed")
		}
	})

	if _, err := srv.ReconcileImages(context.Background(), nil); err != nil {
		t.Fatalf("ReconcileImages: %v", err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("sweep removed or replaced symlink %q (err=%v)", link, err)
	}
	siblingMeta := filepath.Join(sibling, leaseMetadataFile)
	if !exists(sibling) || !exists(siblingMeta) || !exists(outside) || !exists(sentinelViewDir) {
		t.Fatalf("sweep followed symlink or escaped workDir (sibling=%v meta=%v outside=%v viewDir=%v)",
			exists(sibling), exists(siblingMeta), exists(outside), exists(sentinelViewDir))
	}
	snap.mu.Lock()
	_, sentinelLive := snap.liveViews[sentinelKey]
	snap.mu.Unlock()
	if !sentinelLive {
		t.Fatalf("sweep read lease.json through symlink and removed sentinel snapshot %q", sentinelKey)
	}
	tdMu.Lock()
	gotTD := slices.Clone(tornDown)
	tdMu.Unlock()
	for _, dir := range gotTD {
		if dir == link || dir == sibling {
			t.Fatalf("sweep ran teardown hook on %q", dir)
		}
	}
}
