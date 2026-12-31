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

// FORK-ONLY(substrate-rl): emits NDJSON lease traces from real Atelet methods
// for checking against the Lean 4 LeaseModel via trace_check.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	providerclient "github.com/ai-on-gke/image-provider-plugin/client"
	providermock "github.com/ai-on-gke/image-provider-plugin/client/mock"

	"go.ate.dev/substrate/internal/nodepath"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/proto/ateletpb"
)

type leaseTraceEvent struct {
	Op           string    `json:"op"`
	LeaseID      string    `json:"lease_id,omitempty"`
	Image        string    `json:"image,omitempty"`
	AlreadyHeld  *bool     `json:"already_held,omitempty"`
	CompensateOk *bool     `json:"compensate_ok,omitempty"`
	Trigger      string    `json:"trigger,omitempty"`
	ActiveLeases *[]string `json:"active_leases,omitempty"`
	ExpectHeld   *[]string `json:"expect_held,omitempty"`
	ExpectSpecs  *[]string `json:"expect_specs,omitempty"`
}

func boolPtr(b bool) *bool {
	return &b
}

func slicePtr(xs []string) *[]string {
	if xs == nil {
		xs = []string{}
	}
	return &xs
}

// tracingProviderClient wraps a providerclient.Client, tracks the leases the
// simulated plugin holds, and records NDJSON events for trace_check.
type tracingProviderClient struct {
	providerclient.Client

	mu             sync.Mutex
	held           map[string]string
	specWritten    map[string]bool
	pendingTimeout map[string]string
	events         []leaseTraceEvent
	releaseCalls   int
}

func newTracingProviderClient(inner providerclient.Client) *tracingProviderClient {
	return &tracingProviderClient{
		Client:         inner,
		held:           map[string]string{},
		specWritten:    map[string]bool{},
		pendingTimeout: map[string]string{},
	}
}

func (c *tracingProviderClient) setSpecWritten(leaseID string, written bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if written {
		c.specWritten[leaseID] = true
	} else {
		delete(c.specWritten, leaseID)
	}
}

func (c *tracingProviderClient) heldIDsLocked() []string {
	out := slices.Collect(maps.Keys(c.held))
	slices.Sort(out)
	return out
}

func (c *tracingProviderClient) heldIDs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.heldIDsLocked()
}

func (c *tracingProviderClient) emit(ev leaseTraceEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
}

func (c *tracingProviderClient) releaseCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.releaseCalls
}

func (c *tracingProviderClient) PrepareImage(ctx context.Context, req *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
	c.emit(leaseTraceEvent{Op: "prepare_start", LeaseID: req.LeaseID, Image: req.ImageRef})
	res, err := c.Client.PrepareImage(ctx, req)
	if err != nil {
		c.mu.Lock()
		c.pendingTimeout[req.LeaseID] = req.ImageRef
		c.mu.Unlock()
		return nil, err
	}
	c.mu.Lock()
	c.held[req.LeaseID] = req.ImageRef
	c.events = append(c.events, leaseTraceEvent{
		Op:         "prepare_ok",
		LeaseID:    req.LeaseID,
		Image:      req.ImageRef,
		ExpectHeld: slicePtr(c.heldIDsLocked()),
	})
	c.mu.Unlock()
	return res, nil
}

func (c *tracingProviderClient) ReleaseImage(ctx context.Context, req *providerclient.ReleaseRequest) error {
	err := c.Client.ReleaseImage(ctx, req)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.releaseCalls++
	if img, ok := c.pendingTimeout[req.LeaseID]; ok {
		delete(c.pendingTimeout, req.LeaseID)
		_, alreadyHeld := c.held[req.LeaseID]
		compensateOk := err == nil
		if compensateOk {
			delete(c.held, req.LeaseID)
		}
		c.events = append(c.events, leaseTraceEvent{
			Op:           "prepare_timeout",
			LeaseID:      req.LeaseID,
			Image:        img,
			AlreadyHeld:  boolPtr(alreadyHeld),
			CompensateOk: boolPtr(compensateOk),
			ExpectHeld:   slicePtr(c.heldIDsLocked()),
		})
		return err
	}
	failOp, okOp := "release_fail", "release_ok"
	if !c.specWritten[req.LeaseID] {
		failOp, okOp = "abort_prepare_fail", "abort_prepare_ok"
	}
	if err != nil {
		c.events = append(c.events, leaseTraceEvent{
			Op:         failOp,
			LeaseID:    req.LeaseID,
			ExpectHeld: slicePtr(c.heldIDsLocked()),
		})
		return err
	}
	delete(c.held, req.LeaseID)
	c.events = append(c.events, leaseTraceEvent{
		Op:         okOp,
		LeaseID:    req.LeaseID,
		ExpectHeld: slicePtr(c.heldIDsLocked()),
	})
	return nil
}

func (c *tracingProviderClient) ReconcileImages(ctx context.Context, active []*providerclient.ActiveLease) error {
	if err := c.Client.ReconcileImages(ctx, active); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	next := make(map[string]string, len(active))
	activeIDs := make([]string, 0, len(active))
	for _, a := range active {
		if a != nil && a.LeaseID != "" && a.ImageRef != "" {
			next[a.LeaseID] = a.ImageRef
			activeIDs = append(activeIDs, a.LeaseID)
		}
	}
	slices.Sort(activeIDs)
	c.held = next
	c.events = append(c.events, leaseTraceEvent{
		Op:           "reconcile",
		Trigger:      "socket_replaced",
		ActiveLeases: slicePtr(activeIDs),
		ExpectHeld:   slicePtr(c.heldIDsLocked()),
	})
	return nil
}

func snapshotSpecLeases(t *testing.T) map[string]string {
	t.Helper()
	leases, err := activeProviderLeases(nodepath.ActorsDir)
	if err != nil {
		t.Fatalf("activeProviderLeases: %v", err)
	}
	out := make(map[string]string, len(leases))
	for _, l := range leases {
		out[l.LeaseID] = l.ImageRef
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	out := slices.Collect(maps.Keys(m))
	slices.Sort(out)
	return out
}

func recordSpecWrites(t *testing.T, tc *tracingProviderClient, before map[string]string) map[string]string {
	t.Helper()
	after := snapshotSpecLeases(t)
	var added []string
	for id := range after {
		if _, ok := before[id]; !ok {
			added = append(added, id)
		}
	}
	slices.Sort(added)
	for i, id := range added {
		ev := leaseTraceEvent{Op: "write_spec", LeaseID: id, Image: after[id]}
		if i == len(added)-1 {
			ev.ExpectSpecs = slicePtr(sortedKeys(after))
			ev.ExpectHeld = slicePtr(tc.heldIDs())
		}
		tc.setSpecWritten(id, true)
		tc.emit(ev)
	}
	return after
}

func recordSpecRemovals(t *testing.T, tc *tracingProviderClient, before map[string]string, expectedIDs []string, releasesBefore int) map[string]string {
	t.Helper()
	after := snapshotSpecLeases(t)
	var removed []string
	for id := range before {
		if _, ok := after[id]; !ok {
			removed = append(removed, id)
		}
	}
	slices.Sort(removed)
	for i, id := range removed {
		ev := leaseTraceEvent{Op: "remove_spec", LeaseID: id}
		if i == len(removed)-1 {
			ev.ExpectSpecs = slicePtr(sortedKeys(after))
			ev.ExpectHeld = slicePtr(tc.heldIDs())
		}
		tc.setSpecWritten(id, false)
		tc.emit(ev)
	}
	if tc.releaseCount() == releasesBefore {
		for _, id := range expectedIDs {
			if _, ok := before[id]; !ok {
				tc.emit(leaseTraceEvent{
					Op:          "release_no_spec",
					LeaseID:     id,
					ExpectSpecs: slicePtr(sortedKeys(after)),
					ExpectHeld:  slicePtr(tc.heldIDs()),
				})
			}
		}
	}
	return after
}

func writeLeaseTrace(t *testing.T, name string, tc *tracingProviderClient) string {
	t.Helper()
	dir := os.Getenv("ATE_LEASE_TRACE_DIR")
	if dir == "" {
		dir = t.TempDir()
	} else if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("creating ATE_LEASE_TRACE_DIR %q: %v", dir, err)
	}
	tc.mu.Lock()
	events := slices.Clone(tc.events)
	tc.mu.Unlock()
	if len(events) == 0 {
		t.Fatalf("trace %s has no events", name)
	}
	var buf bytes.Buffer
	for _, ev := range events {
		line, err := json.Marshal(ev)
		if err != nil {
			t.Fatalf("marshaling trace event: %v", err)
		}
		if !json.Valid(line) {
			t.Fatalf("invalid JSON line: %s", line)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	outPath := filepath.Join(dir, name+".ndjson")
	if err := os.WriteFile(outPath, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("writing trace %s: %v", outPath, err)
	}
	return outPath
}

func runTraceCheckIfConfigured(t *testing.T, tracePath, mode string, checkNoOrphan, wantAccept bool, wantErrSubstr string) {
	t.Helper()
	bin := os.Getenv("ATE_LEASE_TRACE_CHECK_BIN")
	if bin == "" {
		// Log instead of t.Skip or t.Fatal: the Go-side Atelet assertions and
		// NDJSON emission already ran and must pass in pr-workflow.yaml, which
		// does not install Lean. _fork/formal/tools/verify_formal.sh sets
		// ATE_LEASE_TRACE_CHECK_BIN and fails closed when it is missing.
		t.Logf("ATE_LEASE_TRACE_CHECK_BIN unset; skipping trace_check for %s (mode=%s, checkNoOrphan=%v)",
			filepath.Base(tracePath), mode, checkNoOrphan)
		return
	}
	info, err := os.Stat(bin)
	if err != nil || info.IsDir() {
		t.Fatalf("ATE_LEASE_TRACE_CHECK_BIN=%q is missing or not a file: %v", bin, err)
	}
	args := []string{"leases", "--mode", mode}
	if checkNoOrphan {
		args = append(args, "--check-no-orphan")
	}
	args = append(args, tracePath)
	out, err := exec.CommandContext(t.Context(), bin, args...).CombinedOutput()
	if wantAccept {
		if err != nil {
			t.Fatalf("trace_check %v failed: %v\n%s", args, err, out)
		}
		return
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("trace_check %v: want exit code 1, got err=%v\n%s", args, err, out)
	}
	if wantErrSubstr != "" && !strings.Contains(string(out), wantErrSubstr) {
		t.Fatalf("trace_check %v output %q does not contain %q", args, out, wantErrSubstr)
	}
}

func newTracedLeaseAtelet(t *testing.T, mock *providermock.Client) (*Atelet, *tracingProviderClient) {
	t.Helper()
	useTempNodeDirs(t)
	gates := preview.NewForTest(t, string(preview.GateImageProviderPlugin))
	layerDir := streamedLayerDir(t)
	if mock.PrepareImageFunc == nil {
		mock.PrepareImageFunc = func(context.Context, *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
			return streamedResult(layerDir), nil
		}
	}
	tc := newTracingProviderClient(mock)
	s := &Atelet{
		imageCache:    newImageVolumeStore(t),
		imageProvider: tc,
		previewGates:  gates,
	}
	return s, tc
}

func TestRLLeaseTrace_HappyPath(t *testing.T) {
	mock := providermock.New("nydus")
	s, tc := newTracedLeaseAtelet(t, mock)
	ctx := t.Context()

	const (
		actorUID = "actor-1"
		appRef   = "registry.example/app:v1"
		volRef   = "registry.example/models:v1"
		appLease = "actor-1/app"
		volLease = "actor-1/app/models"
	)
	spec := &ateletpb.WorkloadSpec{
		Volumes: []*ateletpb.Volume{
			{Name: "models", Image: &ateletpb.ImageVolumeSource{Reference: volRef}},
		},
		Containers: []*ateletpb.Container{{
			Name:         "app",
			Image:        appRef,
			VolumeMounts: []*ateletpb.VolumeMount{{Name: "models", MountPath: "/models"}},
		}},
	}

	before := snapshotSpecLeases(t)
	if _, err := s.prepareOCIBundlesForRuntime(ctx, actorUID, spec, nil); err != nil {
		t.Fatalf("prepareOCIBundlesForRuntime: %v", err)
	}
	afterPrep := recordSpecWrites(t, tc, before)
	if want := []string{appLease, volLease}; !slices.Equal(sortedKeys(afterPrep), want) {
		t.Fatalf("specs after prepare = %v, want %v", sortedKeys(afterPrep), want)
	}

	tc.emit(leaseTraceEvent{Op: "start_worker", LeaseID: appLease, Image: appRef})
	tc.emit(leaseTraceEvent{Op: "start_worker", LeaseID: volLease, Image: volRef})
	tc.emit(leaseTraceEvent{Op: "stop_worker", LeaseID: appLease})
	tc.emit(leaseTraceEvent{Op: "stop_worker", LeaseID: volLease})

	relBefore := tc.releaseCount()
	s.releaseProviderLeases(ctx, actorUID)
	afterRel := recordSpecRemovals(t, tc, afterPrep, []string{appLease, volLease}, relBefore)
	if len(afterRel) != 0 || len(tc.heldIDs()) != 0 {
		t.Fatalf("after release: specs=%v held=%v, want both empty", afterRel, tc.heldIDs())
	}
	tc.emit(leaseTraceEvent{Op: "idle_timer", Image: appRef})
	tc.emit(leaseTraceEvent{Op: "idle_timer", Image: volRef})

	tracePath := writeLeaseTrace(t, "happy_path", tc)
	runTraceCheckIfConfigured(t, tracePath, "current", true, true, "")
	runTraceCheckIfConfigured(t, tracePath, "fixed", true, true, "")
}

func TestRLLeaseTrace_FailedReleaseOrphansLease(t *testing.T) {
	mock := providermock.New("nydus")
	var (
		mu       sync.Mutex
		attempts int
	)
	mock.ReleaseImageFunc = func(context.Context, *providerclient.ReleaseRequest) error {
		mu.Lock()
		defer mu.Unlock()
		attempts++
		if attempts == 1 {
			return context.DeadlineExceeded
		}
		return nil
	}
	s, tc := newTracedLeaseAtelet(t, mock)
	ctx := t.Context()

	const (
		actorUID = "actor-1"
		appRef   = "registry.example/app:v1"
		appLease = "actor-1/app"
	)
	spec := &ateletpb.WorkloadSpec{
		Containers: []*ateletpb.Container{{Name: "app", Image: appRef}},
	}

	before := snapshotSpecLeases(t)
	if _, err := s.prepareOCIBundlesForRuntime(ctx, actorUID, spec, nil); err != nil {
		t.Fatalf("prepareOCIBundlesForRuntime: %v", err)
	}
	afterPrep := recordSpecWrites(t, tc, before)

	tc.emit(leaseTraceEvent{Op: "start_worker", LeaseID: appLease, Image: appRef})
	tc.emit(leaseTraceEvent{Op: "stop_worker", LeaseID: appLease})

	// First release fails with a transient timeout; current releaseProviderLeases
	// still removes the overlay spec. See TestRepro_ReleaseProviderLeasesDropsSpecOnError
	// (build tag bug_repro) for the failing contract assertion.
	relBefore1 := tc.releaseCount()
	s.releaseProviderLeases(ctx, actorUID)
	afterRel1 := recordSpecRemovals(t, tc, afterPrep, []string{appLease}, relBefore1)

	// Second release finds no overlay spec and issues no ReleaseImage RPC.
	relBefore2 := tc.releaseCount()
	s.releaseProviderLeases(ctx, actorUID)
	afterRel2 := recordSpecRemovals(t, tc, afterRel1, []string{appLease}, relBefore2)
	tc.emit(leaseTraceEvent{Op: "idle_timer", Image: appRef, ExpectHeld: slicePtr(tc.heldIDs())})

	if len(afterRel2) != 0 {
		t.Fatalf("specs after second release = %v, want empty under current behavior", afterRel2)
	}
	if got := tc.releaseCount(); got != 1 {
		t.Fatalf("ReleaseImage calls = %d, want 1 under current behavior", got)
	}
	if want := []string{appLease}; !slices.Equal(tc.heldIDs(), want) {
		t.Fatalf("held leases = %v, want %v under current behavior", tc.heldIDs(), want)
	}

	tracePath := writeLeaseTrace(t, "failed_release", tc)
	runTraceCheckIfConfigured(t, tracePath, "current", false, true, "")
	runTraceCheckIfConfigured(t, tracePath, "current", true, false, "orphan plugin lease")
	runTraceCheckIfConfigured(t, tracePath, "fixed", false, false, "dropSpecOnReleaseFail is false")
}

func TestRLLeaseTrace_ReconcileAfterSocketReplacement(t *testing.T) {
	mock := providermock.New("nydus")
	var (
		mu       sync.Mutex
		attempts int
	)
	mock.ReleaseImageFunc = func(context.Context, *providerclient.ReleaseRequest) error {
		mu.Lock()
		defer mu.Unlock()
		attempts++
		if attempts == 1 {
			return context.DeadlineExceeded
		}
		return nil
	}
	s, tc := newTracedLeaseAtelet(t, mock)
	ctx := t.Context()

	const (
		orphanActor = "actor-1"
		liveActor   = "actor-2"
		appRef      = "registry.example/app:v1"
		liveRef     = "registry.example/live:v1"
		orphanLease = "actor-1/app"
		liveLease   = "actor-2/app"
	)

	specs := snapshotSpecLeases(t)
	if _, err := s.prepareOCIBundlesForRuntime(ctx, orphanActor, &ateletpb.WorkloadSpec{
		Containers: []*ateletpb.Container{{Name: "app", Image: appRef}},
	}, nil); err != nil {
		t.Fatalf("prepareOCIBundlesForRuntime(%s): %v", orphanActor, err)
	}
	specs = recordSpecWrites(t, tc, specs)

	if _, err := s.prepareOCIBundlesForRuntime(ctx, liveActor, &ateletpb.WorkloadSpec{
		Containers: []*ateletpb.Container{{Name: "app", Image: liveRef}},
	}, nil); err != nil {
		t.Fatalf("prepareOCIBundlesForRuntime(%s): %v", liveActor, err)
	}
	specs = recordSpecWrites(t, tc, specs)

	tc.emit(leaseTraceEvent{Op: "start_worker", LeaseID: orphanLease, Image: appRef})
	tc.emit(leaseTraceEvent{Op: "start_worker", LeaseID: liveLease, Image: liveRef})
	tc.emit(leaseTraceEvent{Op: "stop_worker", LeaseID: orphanLease})

	relBefore := tc.releaseCount()
	s.releaseProviderLeases(ctx, orphanActor)
	specs = recordSpecRemovals(t, tc, specs, []string{orphanLease}, relBefore)
	if want := []string{liveLease}; !slices.Equal(sortedKeys(specs), want) {
		t.Fatalf("specs after failed release = %v, want %v", sortedKeys(specs), want)
	}
	if want := []string{orphanLease, liveLease}; !slices.Equal(tc.heldIDs(), want) {
		t.Fatalf("held before reconcile = %v, want %v", tc.heldIDs(), want)
	}

	// Simulate plugin restart by replacing the Unix socket file and confirming
	// newProviderSocket triggers reconciliation.
	sockDir, err := os.MkdirTemp("", "ipp-trace-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "p.sock")
	listen := func() os.FileInfo {
		t.Helper()
		os.Remove(sock)
		lis, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { lis.Close() })
		info := providerSocketInfo(sock)
		if info == nil {
			t.Fatalf("providerSocketInfo(%q) = nil", sock)
		}
		return info
	}
	first := listen()
	if newProviderSocket(first, providerSocketInfo(sock)) {
		t.Fatal("newProviderSocket reported replacement for unchanged socket")
	}
	second := listen()
	if !newProviderSocket(first, second) {
		t.Fatal("newProviderSocket missed replaced socket")
	}

	if err := s.reconcileProviderLeases(ctx, nodepath.ActorsDir); err != nil {
		t.Fatalf("reconcileProviderLeases: %v", err)
	}
	if want := []string{liveLease}; !slices.Equal(tc.heldIDs(), want) {
		t.Fatalf("held after reconcile = %v, want %v", tc.heldIDs(), want)
	}

	tracePath := writeLeaseTrace(t, "reconcile_recovery", tc)
	runTraceCheckIfConfigured(t, tracePath, "current", true, true, "")
}

func TestRLLeaseTrace_AbortPrepare(t *testing.T) {
	mock := providermock.New("nydus")
	layerDir := streamedLayerDir(t)
	mock.PrepareImageFunc = func(context.Context, *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
		res := streamedResult(layerDir)
		// A relative WorkingDir fails resolveCwd after PrepareImage succeeds and
		// before imagecache.WriteSpec, triggering the compensating release.
		res.Config.WorkingDir = "relative"
		return res, nil
	}
	s, tc := newTracedLeaseAtelet(t, mock)
	ctx := t.Context()

	const (
		actorUID = "actor-abort"
		appRef   = "registry.example/app:v1"
	)
	spec := &ateletpb.WorkloadSpec{
		Containers: []*ateletpb.Container{{Name: "app", Image: appRef}},
	}
	_, err := s.prepareOCIBundlesForRuntime(ctx, actorUID, spec, nil)
	if err == nil || !strings.Contains(err.Error(), "not absolute") {
		t.Fatalf("prepareOCIBundlesForRuntime err = %v, want non-absolute WorkingDir error", err)
	}
	if specs := snapshotSpecLeases(t); len(specs) != 0 {
		t.Fatalf("specs after aborted prepare = %v, want empty", specs)
	}
	if got := tc.releaseCount(); got != 1 {
		t.Fatalf("ReleaseImage calls after aborted prepare = %d, want 1", got)
	}
	if held := tc.heldIDs(); len(held) != 0 {
		t.Fatalf("held leases after aborted prepare = %v, want empty", held)
	}
	tc.emit(leaseTraceEvent{
		Op:          "idle_timer",
		Image:       appRef,
		ExpectHeld:  slicePtr(tc.heldIDs()),
		ExpectSpecs: slicePtr(nil),
	})

	tracePath := writeLeaseTrace(t, "abort_prepare", tc)
	runTraceCheckIfConfigured(t, tracePath, "current", true, true, "")
	runTraceCheckIfConfigured(t, tracePath, "fixed", true, true, "")
}

func TestRLLeaseTrace_PrepareTimeout(t *testing.T) {
	mock := providermock.New("nydus")
	mock.PrepareImageFunc = func(context.Context, *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
		return nil, context.DeadlineExceeded
	}
	s, tc := newTracedLeaseAtelet(t, mock)
	ctx := t.Context()

	const (
		appRef   = "registry.example/app:v1"
		appLease = "actor-timeout/app"
	)
	_, err := s.imageSource().prepare(ctx, appRef, appLease)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("imageSource.prepare err = %v, want %v", err, context.DeadlineExceeded)
	}
	if got := tc.releaseCount(); got != 1 {
		t.Fatalf("compensating ReleaseImage calls = %d, want 1", got)
	}
	if held := tc.heldIDs(); len(held) != 0 {
		t.Fatalf("held leases after prepare timeout = %v, want empty", held)
	}
	if specs := snapshotSpecLeases(t); len(specs) != 0 {
		t.Fatalf("specs after prepare timeout = %v, want empty", specs)
	}
	tc.emit(leaseTraceEvent{
		Op:          "prepare_late_abort",
		LeaseID:     appLease,
		ExpectHeld:  slicePtr(tc.heldIDs()),
		ExpectSpecs: slicePtr(nil),
	})

	tracePath := writeLeaseTrace(t, "prepare_timeout", tc)
	runTraceCheckIfConfigured(t, tracePath, "current", true, true, "")
	runTraceCheckIfConfigured(t, tracePath, "fixed", true, true, "")
}
