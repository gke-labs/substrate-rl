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

// FORK-ONLY(substrate-rl): property-based and leak tests for atelet's image provider lease lifecycle.

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	providerclient "github.com/ai-on-gke/image-provider-plugin/client"
	"github.com/google/go-containerregistry/pkg/authn"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"go.uber.org/goleak"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"pgregory.net/rapid"

	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"go.ate.dev/substrate/cmd/atelet/internal/apivalidation"
	"go.ate.dev/substrate/cmd/atelet/internal/ateletpath"
	"go.ate.dev/substrate/internal/imagecache"
	"go.ate.dev/substrate/internal/leakcheck"
	"go.ate.dev/substrate/internal/nodepath"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/proto/ateletpb"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/synctestrapid"
)

func silenceRLTestSlog(t *testing.T) {
	t.Helper()
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(prev) })
}

func writePropBundle(rt *rapid.T, actorsDir, actorUID, container string, spec *imagecache.OverlaySpec) {
	rt.Helper()
	dir := filepath.Join(actorsDir, actorUID, "bundles", container)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		rt.Fatal(err)
	}
	if err := imagecache.WriteSpec(dir, spec); err != nil {
		rt.Fatal(err)
	}
}

// failingKeychain makes imagecache.Store.EnsureImage fail without network I/O
// so imageSource tests can run deterministically inside testing/synctest.
type failingKeychain struct {
	onCall func(ctx context.Context)
}

func (k failingKeychain) Resolve(authn.Resource) (authn.Authenticator, error) {
	return nil, errors.New("offline test keychain")
}

func (k failingKeychain) Candidates(ctx context.Context, _ authn.Resource) ([]authn.Authenticator, error) {
	if k.onCall != nil {
		k.onCall(ctx)
	}
	return nil, errors.New("offline test keychain")
}

type strictLease struct {
	ref    string
	digest string
	form   imageprovider.LayerForm
}

type leaseFault int

const (
	faultNone leaseFault = iota
	faultCanProvideFalse
	faultCanProvideErr
	faultPrepareNotSupported
	faultPrepareErrNoLease
	faultPrepareErrTookLease
	faultPrepareCancelTookLease
	faultInvalidResult
	faultBadWorkDir
	faultWriteSpec
	faultNoCommand
	faultBadUser
)

type leasePlan struct {
	fault       leaseFault
	authRefresh imageprovider.AuthRefresh
	bundlePath  string
	invalidKind int
}

// strictFakeProvider enforces the ImageProviderPlugin lease, digest, and form
// rules and records every protocol violation.
type strictFakeProvider struct {
	layerDir  string
	erofsPath string
	cancelRun context.CancelFunc

	mu              sync.Mutex
	plans           map[string]leasePlan
	held            map[string]strictLease
	violations      []string
	canProvideCalls int
	executedFaults  map[leaseFault]int
	prepareCalls    []*providerclient.PrepareRequest
	releaseCalls    []*providerclient.ReleaseRequest
	reconciles      [][]*providerclient.ActiveLease
	writeSpecDir    []string
}

func normForm(f imageprovider.LayerForm) imageprovider.LayerForm {
	if f == imageprovider.LayerForm_LAYER_FORM_UNSPECIFIED {
		return imageprovider.LayerForm_LAYER_FORM_DIRS
	}
	return f
}

func (p *strictFakeProvider) Name() string { return "strict-fake" }
func (p *strictFakeProvider) Close() error { return nil }

func (p *strictFakeProvider) State(context.Context) (imageprovider.PluginState, error) {
	return imageprovider.PluginState_PLUGIN_STATE_SERVING, nil
}

func (p *strictFakeProvider) RefreshAuth(context.Context, *providerclient.RefreshRequest) (imageprovider.AuthRefresh, error) {
	return imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED, nil
}

func (p *strictFakeProvider) CanProvide(ctx context.Context, req *providerclient.PrepareRequest) (bool, error) {
	p.mu.Lock()
	p.canProvideCalls++
	plan := p.plans[req.LeaseID]
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		return false, err
	}
	if plan.fault == faultCanProvideFalse || plan.fault == faultCanProvideErr {
		p.executedFaults[plan.fault]++
	}
	p.mu.Unlock()
	switch plan.fault {
	case faultCanProvideFalse:
		return false, nil
	case faultCanProvideErr:
		return false, status.Error(codes.Unavailable, "injected CanProvide error")
	default:
		return true, nil
	}
}

func (p *strictFakeProvider) PrepareImage(ctx context.Context, req *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
	form := normForm(req.Form)
	p.mu.Lock()
	cp := *req
	p.prepareCalls = append(p.prepareCalls, &cp)
	plan := p.plans[req.LeaseID]
	if plan.fault == faultCanProvideFalse || plan.fault == faultCanProvideErr {
		p.violations = append(p.violations, fmt.Sprintf("PrepareImage called for %q after CanProvide rejected it (fault=%d)", req.LeaseID, plan.fault))
	}
	if existing, ok := p.held[req.LeaseID]; ok && (existing.ref != req.ImageRef || existing.form != form) {
		p.violations = append(p.violations, fmt.Sprintf("PrepareImage conflict on %q: held=%+v got=(%s,%v)", req.LeaseID, existing, req.ImageRef, form))
		p.mu.Unlock()
		return nil, status.Error(codes.AlreadyExists, "lease conflict")
	}
	digest := digestForRef(req.ImageRef)
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		return nil, err
	}
	if plan.fault != faultNone && plan.fault != faultCanProvideFalse && plan.fault != faultCanProvideErr {
		p.executedFaults[plan.fault]++
	}
	switch plan.fault {
	case faultPrepareNotSupported:
		p.mu.Unlock()
		return nil, providerclient.ErrNotSupported
	case faultPrepareErrNoLease:
		p.mu.Unlock()
		return nil, status.Error(codes.Internal, "injected prepare error")
	case faultPrepareErrTookLease:
		p.held[req.LeaseID] = strictLease{ref: req.ImageRef, digest: digest, form: form}
		p.mu.Unlock()
		return nil, status.Error(codes.DeadlineExceeded, "timed out after taking lease")
	case faultPrepareCancelTookLease:
		p.held[req.LeaseID] = strictLease{ref: req.ImageRef, digest: digest, form: form}
		cancel := p.cancelRun
		p.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return nil, context.Canceled
	}

	if plan.fault == faultWriteSpec && plan.bundlePath != "" {
		specPath := filepath.Join(plan.bundlePath, imagecache.OverlaySpecFileName)
		// A directory at rootfs-overlay.json makes WriteSpec's os.Rename fail
		// with EISDIR even when running as root.
		_ = os.MkdirAll(specPath, 0o700)
		p.writeSpecDir = append(p.writeSpecDir, specPath)
	}

	cfg := &v1.Config{Entrypoint: []string{"/bin/app"}}
	switch plan.fault {
	case faultBadWorkDir:
		cfg.WorkingDir = "relative/dir"
	case faultNoCommand:
		cfg.Entrypoint = nil
		cfg.Cmd = nil
	case faultBadUser:
		cfg.User = "nosuchuser"
	}

	res := &providerclient.PrepareResult{
		ImageDigest:  digest,
		Config:       cfg,
		Form:         form,
		ProviderName: "strict-fake",
		AuthRefresh:  plan.authRefresh,
	}
	if form == imageprovider.LayerForm_LAYER_FORM_EROFS {
		res.EROFSLayers = []providerclient.EROFSLayer{{Path: p.erofsPath, Digest: digest}}
	} else {
		res.LayerDirs = []string{p.layerDir}
	}

	if plan.fault == faultInvalidResult {
		switch plan.invalidKind % 3 {
		case 0:
			res.Config = nil
		case 1:
			res.ImageDigest = "not-a-digest"
		case 2:
			if form == imageprovider.LayerForm_LAYER_FORM_EROFS {
				res.EROFSLayers = []providerclient.EROFSLayer{{Path: "/var/lib/ate/bad.img", Digest: digest}}
			} else {
				res.LayerDirs = nil
			}
		}
	}
	p.held[req.LeaseID] = strictLease{ref: req.ImageRef, digest: res.ImageDigest, form: form}
	p.mu.Unlock()
	return res, nil
}

func (p *strictFakeProvider) ReleaseImage(ctx context.Context, req *providerclient.ReleaseRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	form := normForm(req.Form)
	p.mu.Lock()
	defer p.mu.Unlock()
	cp := *req
	p.releaseCalls = append(p.releaseCalls, &cp)
	existing, ok := p.held[req.LeaseID]
	if !ok {
		return nil
	}
	if existing.form != form {
		msg := fmt.Sprintf("ReleaseImage form mismatch on %q: held=%v got=%v", req.LeaseID, existing.form, form)
		p.violations = append(p.violations, msg)
		return status.Error(codes.InvalidArgument, msg)
	}
	if req.ImageDigest != "" && existing.digest != req.ImageDigest {
		msg := fmt.Sprintf("ReleaseImage digest mismatch on %q: held=%q got=%q", req.LeaseID, existing.digest, req.ImageDigest)
		p.violations = append(p.violations, msg)
		return status.Error(codes.InvalidArgument, msg)
	}
	delete(p.held, req.LeaseID)
	return nil
}

func (p *strictFakeProvider) ReconcileImages(_ context.Context, active []*providerclient.ActiveLease) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	cp := make([]*providerclient.ActiveLease, len(active))
	for i, a := range active {
		v := *a
		cp[i] = &v
	}
	p.reconciles = append(p.reconciles, cp)
	return nil
}

func digestForRef(ref string) string {
	for i := range len(ref) {
		if ref[i] == '@' {
			return ref[i+1:]
		}
	}
	return testStreamedDigest
}

func pinnedTestRef(idx int) string {
	return fmt.Sprintf("registry.example/img-%d@sha256:%064x", idx, idx+1)
}

func TestPrepareOCIBundlesProviderLeaseProperty(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, ignore) })
	silenceRLTestSlog(t)

	shared := t.TempDir()
	layerDir := filepath.Join(shared, "layer")
	if err := os.MkdirAll(layerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	erofsPath := filepath.Join(shared, "rootfs.erofs")
	if err := imagecache.WriteSingleDirEROFS(erofsPath, map[string]imagecache.EROFSFile{
		"etc/passwd": {Data: []byte("root:x:0:0:root:/root:/bin/sh\n"), Mode: 0o644},
		"etc/group":  {Data: []byte("root:x:0:\n"), Mode: 0o644},
	}); err != nil {
		t.Fatal(err)
	}

	reach := map[string]int{
		"success":           0,
		"formDirs":          0,
		"formEROFS":         0,
		"erofsRelease":      0,
		"imageVolume":       0,
		"unmountedVolume":   0,
		"partialSibling":    0,
		"decline":           0,
		"errTookLease":      0,
		"cancelTookLease":   0,
		"emptyDigestRel":    0,
		"invalidResult":     0,
		"badWorkDir":        0,
		"writeSpecFail":     0,
		"noCommand":         0,
		"badUser":           0,
		"gateOffRelease":    0,
		"gateOffPrepare":    0,
		"reconcileVerified": 0,
	}
	trials := 0

	gatesOn := preview.NewForTest(t, string(preview.GateImageProviderPlugin))
	gatesOff := preview.NewForTest(t)

	synctestrapid.Check(t, func(bt *testing.T, rt *rapid.T) {
		trials++
		useTempNodeDirs(bt)
		store, err := imagecache.New(filepath.Join(bt.TempDir(), "cache"), imagecache.WithKeychain(failingKeychain{}))
		if err != nil {
			rt.Fatalf("imagecache.New: %v", err)
		}

		gateOn := rapid.IntRange(0, 14).Draw(rt, "gateOn") != 0
		gates := gatesOn
		if !gateOn {
			gates = gatesOff
			reach["gateOffPrepare"]++
		}
		buildVMDK := rapid.Bool().Draw(rt, "buildVMDK")
		var runtimeRec *sandboxAssetsRecord
		wantForm := imageprovider.LayerForm_LAYER_FORM_DIRS
		if buildVMDK {
			runtimeRec = &sandboxAssetsRecord{
				SandboxClass: string(atev1.SandboxClassMicroVM),
				Assets:       map[string]assetEntry{firecrackerAssetName: {}},
			}
			wantForm = imageprovider.LayerForm_LAYER_FORM_EROFS
			reach["formEROFS"]++
		} else {
			reach["formDirs"]++
		}

		const actorUID = "01234567-89ab-cdef-0123-456789abcdef"
		nCtrs := rapid.SampledFrom([]int{1, 2, 3, 4, 4}).Draw(rt, "nCtrs")
		nVols := rapid.SampledFrom([]int{0, 1, 2, 3}).Draw(rt, "nVols")
		allClean := rapid.SampledFrom([]bool{true, false, false, false, false}).Draw(rt, "allClean")

		volumes := make([]*ateletpb.Volume, nVols)
		for i := range nVols {
			volumes[i] = &ateletpb.Volume{
				Name:  fmt.Sprintf("vol-%d", i),
				Image: &ateletpb.ImageVolumeSource{Reference: pinnedTestRef(10 + i)},
			}
		}

		ctrFaults := []leaseFault{
			faultNone, faultNone, faultNone,
			faultInvalidResult, faultNoCommand, faultBadUser, faultWriteSpec,
			faultInvalidResult, faultBadWorkDir, faultWriteSpec, faultNoCommand,
			faultBadUser, faultInvalidResult, faultWriteSpec, faultNoCommand,
			faultBadUser, faultInvalidResult, faultBadWorkDir,
			faultCanProvideFalse, faultCanProvideErr, faultPrepareNotSupported,
			faultPrepareErrNoLease, faultPrepareErrTookLease, faultPrepareCancelTookLease,
		}
		volFaults := []leaseFault{
			faultNone, faultNone, faultNone, faultNone, faultNone, faultNone,
			faultInvalidResult, faultInvalidResult, faultInvalidResult,
			faultCanProvideFalse, faultPrepareNotSupported,
			faultPrepareErrTookLease, faultPrepareCancelTookLease,
		}
		authModes := []imageprovider.AuthRefresh{
			imageprovider.AuthRefresh_AUTH_REFRESH_UNSPECIFIED,
			imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED,
			imageprovider.AuthRefresh_AUTH_REFRESH_REQUIRED,
		}

		plans := make(map[string]leasePlan)
		expected := make(map[string]strictLease)
		mountedAny := make(map[string]bool)
		containers := make([]*ateletpb.Container, nCtrs)
		for i := range nCtrs {
			name := fmt.Sprintf("ctr-%d", i)
			ref := pinnedTestRef(rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("ctrRef_%d", i)))
			lid := providerLeaseID(actorUID, name, "")
			f := faultNone
			if !allClean {
				f = rapid.SampledFrom(ctrFaults).Draw(rt, fmt.Sprintf("ctrFault_%d", i))
			}
			plans[lid] = leasePlan{
				fault:       f,
				authRefresh: rapid.SampledFrom(authModes).Draw(rt, fmt.Sprintf("ctrAuth_%d", i)),
				bundlePath:  ateletpath.OCIBundlePath(actorUID, name),
				invalidKind: rapid.SampledFrom([]int{2, 2, 2, 0, 1}).Draw(rt, fmt.Sprintf("ctrInv_%d", i)),
			}
			expected[lid] = strictLease{ref: ref, digest: digestForRef(ref), form: wantForm}

			var mounts []*ateletpb.VolumeMount
			for j, vol := range volumes {
				if !rapid.Bool().Draw(rt, fmt.Sprintf("mnt_%d_%d", i, j)) {
					continue
				}
				mountedAny[vol.Name] = true
				mounts = append(mounts, &ateletpb.VolumeMount{Name: vol.Name, MountPath: "/mnt/" + vol.Name})
				vlid := providerLeaseID(actorUID, name, vol.Name)
				vf := faultNone
				if !allClean && (f == faultNone || rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("volAlsoFault_%d_%d", i, j)) == 0) {
					vf = rapid.SampledFrom(volFaults).Draw(rt, fmt.Sprintf("volFault_%d_%d", i, j))
				}
				plans[vlid] = leasePlan{
					fault:       vf,
					authRefresh: rapid.SampledFrom(authModes).Draw(rt, fmt.Sprintf("volAuth_%d_%d", i, j)),
					invalidKind: rapid.SampledFrom([]int{2, 2, 2, 0, 1}).Draw(rt, fmt.Sprintf("volInv_%d_%d", i, j)),
				}
				vref := vol.GetImage().GetReference()
				expected[vlid] = strictLease{ref: vref, digest: digestForRef(vref), form: wantForm}
			}
			containers[i] = &ateletpb.Container{Name: name, Image: ref, VolumeMounts: mounts}
		}
		for _, vol := range volumes {
			if mountedAny[vol.Name] {
				reach["imageVolume"]++
			} else {
				reach["unmountedVolume"]++
			}
		}
		allFaultsNone := true
		for _, pl := range plans {
			if pl.fault != faultNone {
				allFaultsNone = false
				break
			}
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		prov := &strictFakeProvider{
			layerDir:       layerDir,
			erofsPath:      erofsPath,
			cancelRun:      cancel,
			plans:          plans,
			held:           make(map[string]strictLease),
			executedFaults: make(map[leaseFault]int),
		}
		s := &Atelet{
			imageCache:    store,
			imageProvider: prov,
			previewGates:  gates,
		}
		spec := &ateletpb.WorkloadSpec{Containers: containers, Volumes: volumes}

		_, prepErr := s.prepareOCIBundlesForRuntime(ctx, actorUID, spec, runtimeRec)
		synctest.Wait()

		prov.mu.Lock()
		violations := slices.Clone(prov.violations)
		canProvideCalls := prov.canProvideCalls
		prepCalls := slices.Clone(prov.prepareCalls)
		wsDirs := slices.Clone(prov.writeSpecDir)
		heldAfterPrep := make(map[string]strictLease, len(prov.held))
		for k, v := range prov.held {
			heldAfterPrep[k] = v
		}
		execFaults := make(map[leaseFault]int, len(prov.executedFaults))
		for k, v := range prov.executedFaults {
			execFaults[k] = v
		}
		prov.mu.Unlock()

		reach["decline"] += execFaults[faultCanProvideFalse] + execFaults[faultPrepareNotSupported]
		reach["errTookLease"] += execFaults[faultPrepareErrTookLease]
		reach["cancelTookLease"] += execFaults[faultPrepareCancelTookLease]
		reach["invalidResult"] += execFaults[faultInvalidResult]
		reach["badWorkDir"] += execFaults[faultBadWorkDir]
		reach["writeSpecFail"] += len(wsDirs)
		reach["noCommand"] += execFaults[faultNoCommand]
		reach["badUser"] += execFaults[faultBadUser]
		if len(violations) > 0 {
			rt.Fatalf("provider protocol violations: %v", violations)
		}
		if !gateOn && (canProvideCalls != 0 || len(prepCalls) != 0) {
			rt.Fatalf("gate off made %d CanProvide and %d PrepareImage calls, want 0", canProvideCalls, len(prepCalls))
		}
		for _, call := range prepCalls {
			if _, ok := expected[call.LeaseID]; !ok {
				rt.Fatalf("PrepareImage called for unexpected/unmounted lease %q", call.LeaseID)
			}
			if normForm(call.Form) != wantForm {
				rt.Fatalf("PrepareImage(%q) form = %v, want %v", call.LeaseID, call.Form, wantForm)
			}
		}

		// Remove injected directory sentinels used to fail WriteSpec so
		// activeProviderLeases can inspect the remaining bundles.
		for _, p := range wsDirs {
			if fi, err := os.Stat(p); err == nil && fi.IsDir() {
				_ = os.Remove(p)
			}
		}

		recorded, err := activeProviderLeases(nodepath.ActorsDir)
		if err != nil {
			rt.Fatalf("activeProviderLeases: %v", err)
		}
		recordedMap := make(map[string]strictLease, len(recorded))
		for _, a := range recorded {
			recordedMap[a.LeaseID] = strictLease{ref: a.ImageRef, digest: a.ImageDigest, form: normForm(a.Form)}
		}

		// Every lease still held after prepareOCIBundlesForRuntime (success or
		// failure) must match the on-disk overlay specs exactly, so Run and
		// Restore's deferred releaseProviderLeases can reclaim every one.
		if len(heldAfterPrep) != len(recordedMap) {
			rt.Fatalf("held=%v does not match recorded overlay specs=%v (prepErr=%v)", heldAfterPrep, recordedMap, prepErr)
		}
		for id, h := range heldAfterPrep {
			if r, ok := recordedMap[id]; !ok || r != h {
				rt.Fatalf("lease %q: held=%+v recorded=%+v (ok=%v)", id, h, r, ok)
			}
			switch plans[id].fault {
			case faultCanProvideFalse, faultCanProvideErr, faultPrepareNotSupported,
				faultPrepareErrNoLease, faultPrepareErrTookLease, faultPrepareCancelTookLease,
				faultInvalidResult, faultBadWorkDir, faultWriteSpec:
				rt.Fatalf("rejected lease %q (fault=%d) stayed recorded in overlay spec", id, plans[id].fault)
			}
		}

		// Verify PrepareImage recorded the provider's AuthRefresh mode for every
		// retained lease (and forgot every released one) before cleanup runs.
		s.providerAuth.mu.Lock()
		gotAuth := make(map[string]imageprovider.AuthRefresh, len(s.providerAuth.modes))
		for k, v := range s.providerAuth.modes {
			gotAuth[k] = v
		}
		s.providerAuth.mu.Unlock()
		if len(gotAuth) != len(heldAfterPrep) {
			rt.Fatalf("providerAuth.modes before release = %v, want entries for %v", gotAuth, heldAfterPrep)
		}
		for id := range heldAfterPrep {
			if got, ok := gotAuth[id]; !ok || got != plans[id].authRefresh {
				rt.Fatalf("providerAuth.modes[%q] = (%v, %v), want (%v, true)", id, got, ok, plans[id].authRefresh)
			}
		}

		wantSuccess := gateOn && allFaultsNone
		if (prepErr == nil) != wantSuccess {
			rt.Fatalf("prepareOCIBundlesForRuntime err = %v, wantSuccess = %v (gateOn=%v allFaultsNone=%v)",
				prepErr, wantSuccess, gateOn, allFaultsNone)
		}

		if prepErr == nil {
			reach["success"]++
			if len(heldAfterPrep) != len(expected) {
				rt.Fatalf("succeeded with held=%v, want %v", heldAfterPrep, expected)
			}
			if err := s.reconcileProviderLeases(context.Background(), nodepath.ActorsDir); err != nil {
				rt.Fatalf("reconcileProviderLeases: %v", err)
			}
			reach["reconcileVerified"]++
			prov.mu.Lock()
			gotRec := prov.reconciles[len(prov.reconciles)-1]
			prov.mu.Unlock()
			if len(gotRec) != len(expected) {
				rt.Fatalf("reconciled %d leases, want %d", len(gotRec), len(expected))
			}
			seenRec := make(map[string]bool, len(gotRec))
			for _, a := range gotRec {
				if seenRec[a.LeaseID] {
					rt.Fatalf("duplicate reconciled lease %q", a.LeaseID)
				}
				seenRec[a.LeaseID] = true
				got := strictLease{ref: a.ImageRef, digest: a.ImageDigest, form: normForm(a.Form)}
				if want, ok := expected[a.LeaseID]; !ok || got != want {
					rt.Fatalf("reconciled lease %q = %+v, want %+v (ok=%v)", a.LeaseID, got, want, ok)
				}
			}
		} else if len(heldAfterPrep) > 0 {
			reach["partialSibling"]++
		}

		// Flip the preview gate off on some releases to verify leases still return.
		if rapid.Bool().Draw(rt, "gateOffRelease") && len(heldAfterPrep) > 0 {
			s.previewGates = gatesOff
			reach["gateOffRelease"]++
		}

		// Mirror Run/Restore/Checkpoint/Terminate calling releaseProviderLeases,
		// even when ctx is already canceled.
		s.releaseProviderLeases(ctx, actorUID)
		synctest.Wait()

		prov.mu.Lock()
		violations = slices.Clone(prov.violations)
		relCalls := slices.Clone(prov.releaseCalls)
		remaining := len(prov.held)
		prov.mu.Unlock()
		if len(violations) > 0 {
			rt.Fatalf("provider protocol violations after release: %v", violations)
		}
		if remaining != 0 {
			rt.Fatalf("%d leases still held after releaseProviderLeases", remaining)
		}
		for _, rc := range relCalls {
			if rc.ImageDigest == "" {
				reach["emptyDigestRel"]++
			}
			if rc.Form == imageprovider.LayerForm_LAYER_FORM_EROFS {
				reach["erofsRelease"]++
			}
		}

		s.providerAuth.mu.Lock()
		authLeft := len(s.providerAuth.modes)
		s.providerAuth.mu.Unlock()
		if authLeft != 0 {
			rt.Fatalf("providerAuth.modes retained %d entries after releaseProviderLeases", authLeft)
		}
		after, err := activeProviderLeases(nodepath.ActorsDir)
		if err != nil || len(after) != 0 {
			rt.Fatalf("activeProviderLeases after release = (%v, %v), want empty", after, err)
		}

		// A second releaseProviderLeases must be a no-op.
		beforeSecond := len(relCalls)
		s.releaseProviderLeases(context.Background(), actorUID)
		prov.mu.Lock()
		afterSecond := len(prov.releaseCalls)
		prov.mu.Unlock()
		if afterSecond != beforeSecond {
			rt.Fatalf("second releaseProviderLeases issued %d extra calls", afterSecond-beforeSecond)
		}
	})

	t.Logf("trials=%d reach=%v", trials, reach)
	for k, v := range reach {
		if v == 0 {
			t.Logf("note: generator did not reach branch %q in %d trials", k, trials)
		}
	}
}

type monitorFakeProvider struct {
	mu             sync.Mutex
	reconcileErr   error
	state          imageprovider.PluginState
	stateErr       error
	refreshMode    map[string]imageprovider.AuthRefresh
	refreshErr     map[string]error
	reconcileCalls [][]*providerclient.ActiveLease
	refreshCalls   []string
}

func (m *monitorFakeProvider) Name() string { return "mon-fake" }
func (m *monitorFakeProvider) Close() error { return nil }
func (m *monitorFakeProvider) CanProvide(context.Context, *providerclient.PrepareRequest) (bool, error) {
	return true, nil
}
func (m *monitorFakeProvider) PrepareImage(context.Context, *providerclient.PrepareRequest) (*providerclient.PrepareResult, error) {
	return nil, providerclient.ErrNotSupported
}
func (m *monitorFakeProvider) ReleaseImage(context.Context, *providerclient.ReleaseRequest) error {
	return nil
}

func (m *monitorFakeProvider) State(context.Context) (imageprovider.PluginState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state, m.stateErr
}

func (m *monitorFakeProvider) ReconcileImages(_ context.Context, active []*providerclient.ActiveLease) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]*providerclient.ActiveLease, len(active))
	for i, a := range active {
		v := *a
		cp[i] = &v
	}
	m.reconcileCalls = append(m.reconcileCalls, cp)
	return m.reconcileErr
}

func (m *monitorFakeProvider) RefreshAuth(_ context.Context, req *providerclient.RefreshRequest) (imageprovider.AuthRefresh, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refreshCalls = append(m.refreshCalls, req.LeaseID)
	if err := m.refreshErr[req.LeaseID]; err != nil {
		return imageprovider.AuthRefresh_AUTH_REFRESH_UNSPECIFIED, err
	}
	return m.refreshMode[req.LeaseID], nil
}

func TestMonitorImageProviderAndAuthRefreshProperty(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, ignore) })
	silenceRLTestSlog(t)

	// Warm up the Go runtime netpoller once before capturing the FD baseline so
	// its process-lifetime epoll/eventfd descriptors are not flagged as leaks.
	warmDir, err := os.MkdirTemp("", "ipp-warm-")
	if err != nil {
		t.Fatal(err)
	}
	warmLis, err := net.Listen("unix", filepath.Join(warmDir, "w.sock"))
	if err != nil {
		_ = os.RemoveAll(warmDir)
		t.Fatal(err)
	}
	_ = warmLis.Close()
	_ = os.RemoveAll(warmDir)
	t.Cleanup(leakcheck.Check(t, leakcheck.WithFDsOnly()))

	reach := map[string]int{
		"socketCreate":    0,
		"socketReplace":   0,
		"socketRemove":    0,
		"reconcileOK":     0,
		"reconcileFail":   0,
		"unreadableSpec":  0,
		"refreshRequired": 0,
		"refreshSkip":     0,
		"refreshNotHeld":  0,
		"refreshUnsup":    0,
		"refreshErr":      0,
		"draining":        0,
		"drainSuspend":    0,
		"releaseActor":    0,
	}
	trials := 0

	synctestrapid.Check(t, func(bt *testing.T, rt *rapid.T) {
		trials++
		useTempNodeDirs(bt)
		actorsDir := nodepath.ActorsDir
		workersDir := filepath.Join(bt.TempDir(), "workers")
		if err := os.MkdirAll(workersDir, 0o700); err != nil {
			rt.Fatal(err)
		}
		sockDir, err := os.MkdirTemp("", "ipp-mon-")
		if err != nil {
			rt.Fatal(err)
		}
		bt.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		sock := filepath.Join(sockDir, "p.sock")

		var curLis *net.UnixListener
		bt.Cleanup(func() {
			if curLis != nil {
				_ = curLis.Close()
			}
		})
		listenNew := func() {
			old := curLis
			if old != nil {
				old.SetUnlinkOnClose(false)
			}
			_ = os.Remove(sock)
			lis, err := net.Listen("unix", sock)
			if err != nil {
				rt.Fatalf("net.Listen: %v", err)
			}
			curLis = lis.(*net.UnixListener)
			// Close old after creating new so the kernel cannot reuse its inode.
			if old != nil {
				_ = old.Close()
			}
		}

		// Always keep one cached (non-leased) actor; it must never be refreshed
		// or suspended on plugin drain.
		writePropBundle(rt, actorsDir, "cached", "main", &imagecache.OverlaySpec{
			ImageRef: pinnedTestRef(99), ImageDigest: digestForRef(pinnedTestRef(99)), StoreLayers: []string{"/cache/99"},
		})

		// Wire an in-memory worker stats connection so suspendStreamedActors
		// executes deterministically inside synctest without real socket I/O.
		const podUID = "worker-pod-1"
		if err := os.MkdirAll(filepath.Join(workersDir, podUID), 0o700); err != nil {
			rt.Fatal(err)
		}
		workerSock := filepath.Join(sockDir, "w.sock")
		if err := os.WriteFile(workerSock, nil, 0o600); err != nil {
			rt.Fatal(err)
		}
		origSocketPath := workerSocketPath
		workerSocketPath = func(string) string { return workerSock }
		bt.Cleanup(func() { workerSocketPath = origSocketPath })

		actorNames := []string{"a1", "a2", "a3"}
		workerConn, err := grpc.NewClient(
			"passthrough:///fake-worker",
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithUnaryInterceptor(func(_ context.Context, method string, _, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
				resp, ok := reply.(*ateworkerpb.GetActiveWorkloadStatsResponse)
				if !ok {
					return status.Errorf(codes.Unimplemented, "unexpected method %s", method)
				}
				resp.Samples = []*ateworkerpb.WorkloadStatsSample{
					{Atespace: "ns", ActorName: "cached", ActorUid: "cached"},
					{Atespace: "ns", ActorName: "a1", ActorUid: "a1"},
					{Atespace: "ns", ActorName: "a2", ActorUid: "a2"},
					{Atespace: "ns", ActorName: "a3", ActorUid: "a3"},
				}
				return nil
			}),
		)
		if err != nil {
			rt.Fatalf("grpc.NewClient: %v", err)
		}
		dialer := newWorkerDialer(1)
		dialer.conns.Add(podUID, workerConn)
		bt.Cleanup(dialer.conns.Clear)
		suspendWorkers := &fakeSuspendWorkers{}

		prov := &monitorFakeProvider{
			state:       imageprovider.PluginState_PLUGIN_STATE_SERVING,
			refreshMode: make(map[string]imageprovider.AuthRefresh),
			refreshErr:  make(map[string]error),
		}
		s := &Atelet{
			imageProvider:  prov,
			workerDialer:   dialer,
			workers:        suspendWorkers,
			drainSuspended: map[string]bool{},
		}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		bt.Cleanup(func() {
			cancel()
			<-done
		})
		go func() {
			defer close(done)
			s.monitorImageProvider(ctx, sock, actorsDir, workersDir)
		}()
		synctest.Wait()

		// Model state mirroring monitorImageProvider's contract.
		active := make(map[string]imageprovider.LayerForm) // leaseID -> form
		sockGen := 0
		reconciledGen := 0
		hasBadSpec := false
		var lastRefresh time.Time
		knownMode := make(map[string]imageprovider.AuthRefresh)
		unsupported := false
		suspended := make(map[string]bool)
		// staleSuspended tracks actors suspended before a release or socket
		// replacement; drainSuspended is not yet cleared there (reproduced in
		// rl_imageprovider_bug_repro_test.go), so allow either outcome for them.
		staleSuspended := make(map[string]bool)

		badDir := filepath.Join(actorsDir, "bad-actor", "bundles", "main")

		steps := rapid.IntRange(1, 36).Draw(rt, "steps")
		ops := []int{0, 2, 0, 6, 1, 2, 5, 3, 4, 6}
		for i := range steps {
			// Mutate environment between ticks (no in-flight RefreshAuth race;
			// that race is reproduced in rl_imageprovider_bug_repro_test.go).
			switch rapid.SampledFrom(ops).Draw(rt, fmt.Sprintf("op_%d", i)) {
			case 0: // create or replace socket
				if curLis == nil {
					reach["socketCreate"]++
				} else {
					reach["socketReplace"]++
				}
				listenNew()
				sockGen++
			case 1: // remove socket
				if curLis != nil {
					_ = curLis.Close()
					curLis = nil
					_ = os.Remove(sock)
					reach["socketRemove"]++
				}
			case 2, 3: // add or update a streamed actor and its refresh response
				uid := rapid.SampledFrom(actorNames).Draw(rt, "uid")
				lid := uid + "/main"
				erofs := rapid.Bool().Draw(rt, "erofs")
				sp := &imagecache.OverlaySpec{
					ImageRef:    pinnedTestRef(1),
					ImageDigest: digestForRef(pinnedTestRef(1)),
					LeaseID:     lid,
				}
				if erofs {
					sp.VMDK = &imagecache.VMDKSpec{Path: "/var/lib/ate/x.erofs"}
					active[lid] = imageprovider.LayerForm_LAYER_FORM_EROFS
				} else {
					sp.LowerDirs = []string{"/plugin/0"}
					active[lid] = imageprovider.LayerForm_LAYER_FORM_DIRS
				}
				writePropBundle(rt, actorsDir, uid, "main", sp)
				rmode := rapid.SampledFrom([]int{0, 1, 2, 3, 4, 5}).Draw(rt, "rmode")
				prov.mu.Lock()
				delete(prov.refreshErr, lid)
				switch rmode {
				case 0:
					prov.refreshMode[lid] = imageprovider.AuthRefresh_AUTH_REFRESH_REQUIRED
				case 1:
					prov.refreshMode[lid] = imageprovider.AuthRefresh_AUTH_REFRESH_UNSPECIFIED
				case 2:
					prov.refreshMode[lid] = imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED
				case 3:
					prov.refreshErr[lid] = providerclient.ErrLeaseNotHeld
				case 4:
					prov.refreshErr[lid] = providerclient.ErrNotSupported
				case 5:
					prov.refreshErr[lid] = errors.New("transient auth error")
				}
				prov.mu.Unlock()
			case 4: // release an actor
				uid := rapid.SampledFrom(actorNames).Draw(rt, "relUID")
				lid := uid + "/main"
				if _, ok := active[lid]; ok {
					s.releaseProviderLeases(context.Background(), uid)
					delete(active, lid)
					delete(knownMode, lid)
					if suspended[uid] {
						delete(suspended, uid)
						staleSuspended[uid] = true
					}
					reach["releaseActor"]++
				}
			case 5: // toggle reconcile error or unreadable spec
				recFail := rapid.Bool().Draw(rt, "recFail")
				prov.mu.Lock()
				if recFail {
					prov.reconcileErr = status.Error(codes.Unavailable, "reconcile down")
				} else {
					prov.reconcileErr = nil
				}
				prov.mu.Unlock()
				if rapid.IntRange(0, 2).Draw(rt, "badSpec") == 0 {
					_ = os.MkdirAll(badDir, 0o700)
					_ = os.WriteFile(filepath.Join(badDir, imagecache.OverlaySpecFileName), []byte("{"), 0o600)
					hasBadSpec = true
					reach["unreadableSpec"]++
				} else if hasBadSpec {
					_ = os.RemoveAll(filepath.Join(actorsDir, "bad-actor"))
					hasBadSpec = false
				}
			case 6: // change plugin state
				stateKind := rapid.SampledFrom([]int{1, 0, 1, 2, 3}).Draw(rt, "state")
				prov.mu.Lock()
				prov.stateErr = nil
				switch stateKind {
				case 0:
					prov.state = imageprovider.PluginState_PLUGIN_STATE_SERVING
				case 1:
					prov.state = imageprovider.PluginState_PLUGIN_STATE_DRAINING
					reach["draining"]++
				case 2:
					prov.state = imageprovider.PluginState_PLUGIN_STATE_UNSPECIFIED
				case 3:
					prov.stateErr = errors.New("state error")
				}
				prov.mu.Unlock()
			}

			// Advance one monitor tick, or a full refresh period when already reconciled.
			ticks := 1
			if curLis != nil && reconciledGen == sockGen && rapid.IntRange(0, 2).Draw(rt, "longWait") == 0 {
				ticks = int(providerAuthRefreshPeriod / imageProviderMonitorPeriod)
			}
			for range ticks {
				prov.mu.Lock()
				prov.reconcileCalls = nil
				prov.refreshCalls = nil
				recErr := prov.reconcileErr
				curState := prov.state
				curStateErr := prov.stateErr
				prov.mu.Unlock()
				suspendWorkers.mu.Lock()
				suspBefore := len(suspendWorkers.requests)
				suspendWorkers.mu.Unlock()

				time.Sleep(imageProviderMonitorPeriod)
				synctest.Wait()
				now := time.Now()

				prov.mu.Lock()
				gotRec := slices.Clone(prov.reconcileCalls)
				gotRef := slices.Clone(prov.refreshCalls)
				prov.mu.Unlock()
				suspendWorkers.mu.Lock()
				var gotSusp []string
				for _, req := range suspendWorkers.requests[suspBefore:] {
					gotSusp = append(gotSusp, req.GetActorUid())
				}
				suspendWorkers.mu.Unlock()
				slices.Sort(gotSusp)

				wantReconcile := curLis != nil && reconciledGen != sockGen
				reconciledThisTick := false
				if curLis == nil {
					reconciledGen = 0
					if len(gotRec) != 0 || len(gotRef) != 0 || len(gotSusp) != 0 {
						rt.Fatalf("calls without socket: rec=%d ref=%v susp=%v", len(gotRec), gotRef, gotSusp)
					}
					continue
				}
				if wantReconcile {
					if hasBadSpec {
						if len(gotRec) != 0 {
							rt.Fatalf("ReconcileImages called despite unreadable spec")
						}
						if len(gotRef) != 0 || len(gotSusp) != 0 {
							rt.Fatalf("calls after unreadable-spec reconcile failure: ref=%v susp=%v", gotRef, gotSusp)
						}
						reconciledGen = 0
						continue
					}
					if len(gotRec) != 1 {
						rt.Fatalf("ReconcileImages calls = %d, want 1", len(gotRec))
					}
					if len(gotRec[0]) != len(active) {
						rt.Fatalf("reconciled %v, want %d active leases", gotRec[0], len(active))
					}
					for _, a := range gotRec[0] {
						if wantF, ok := active[a.LeaseID]; !ok || normForm(a.Form) != wantF {
							rt.Fatalf("reconciled unexpected lease %+v (active=%v)", a, active)
						}
					}
					if recErr != nil {
						if len(gotRef) != 0 || len(gotSusp) != 0 {
							rt.Fatalf("calls after failed reconcile: ref=%v susp=%v", gotRef, gotSusp)
						}
						reach["reconcileFail"]++
						reconciledGen = 0
						continue
					}
					reach["reconcileOK"]++
					reconciledGen = sockGen
					reconciledThisTick = true
					clear(knownMode)
					unsupported = false
					lastRefresh = time.Time{}
					for uid := range suspended {
						staleSuspended[uid] = true
					}
					clear(suspended)
				} else if len(gotRec) != 0 {
					rt.Fatalf("unexpected ReconcileImages on unchanged socket")
				}

				if now.Sub(lastRefresh) >= providerAuthRefreshPeriod {
					lastRefresh = now
					if hasBadSpec {
						if len(gotRef) != 0 {
							rt.Fatalf("RefreshAuth called despite unreadable spec: %v", gotRef)
						}
					} else {
						var sorted []string
						for lid := range active {
							sorted = append(sorted, lid)
						}
						slices.Sort(sorted)
						var wantRef []string
						for _, lid := range sorted {
							if unsupported || knownMode[lid] == imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED {
								if !reconciledThisTick {
									reach["refreshSkip"]++
								}
								continue
							}
							wantRef = append(wantRef, lid)
							prov.mu.Lock()
							rerr := prov.refreshErr[lid]
							rmode := prov.refreshMode[lid]
							prov.mu.Unlock()
							switch {
							case errors.Is(rerr, providerclient.ErrNotSupported):
								unsupported = true
								reach["refreshUnsup"]++
							case errors.Is(rerr, providerclient.ErrLeaseNotHeld):
								knownMode[lid] = imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED
								reach["refreshNotHeld"]++
							case rerr != nil:
								reach["refreshErr"]++
							default:
								knownMode[lid] = rmode
								if rmode != imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED {
									reach["refreshRequired"]++
								}
							}
							if unsupported {
								break
							}
						}
						if !slices.Equal(gotRef, wantRef) {
							rt.Fatalf("RefreshAuth calls = %v, want %v", gotRef, wantRef)
						}
					}
				} else if len(gotRef) != 0 {
					rt.Fatalf("unexpected RefreshAuth before period elapsed: %v", gotRef)
				}

				if s.drainSuspending.Load() {
					rt.Fatalf("drainSuspending stayed true after synctest.Wait")
				}
				wantDrain := curStateErr == nil && curState == imageprovider.PluginState_PLUGIN_STATE_DRAINING
				if !wantDrain || hasBadSpec {
					if len(gotSusp) != 0 {
						rt.Fatalf("unexpected drain suspends %v (state=%v err=%v badSpec=%v)", gotSusp, curState, curStateErr, hasBadSpec)
					}
				} else {
					seenSusp := make(map[string]bool, len(gotSusp))
					for _, uid := range gotSusp {
						if seenSusp[uid] {
							rt.Fatalf("duplicate drain suspend for %q: %v", uid, gotSusp)
						}
						seenSusp[uid] = true
						if _, ok := active[uid+"/main"]; !ok {
							rt.Fatalf("drain suspended non-leased actor %q", uid)
						}
					}
					for _, uid := range actorNames {
						if _, ok := active[uid+"/main"]; !ok {
							delete(suspended, uid)
							delete(staleSuspended, uid)
							continue
						}
						switch {
						case suspended[uid]:
							if seenSusp[uid] {
								rt.Fatalf("drain re-suspended already-suspended actor %q", uid)
							}
						case staleSuspended[uid]:
							delete(staleSuspended, uid)
							suspended[uid] = true
						default:
							if !seenSusp[uid] {
								rt.Fatalf("draining plugin did not suspend active actor %q (got %v)", uid, gotSusp)
							}
							suspended[uid] = true
						}
					}
					if len(gotSusp) > 0 {
						reach["drainSuspend"]++
					}
				}
			}
		}

		cancel()
		<-done
	})

	t.Logf("trials=%d reach=%v", trials, reach)
	for k, v := range reach {
		if v == 0 {
			t.Logf("note: generator did not reach branch %q in %d trials", k, trials)
		}
	}
}

func TestProviderLeaseIDInjectivityProperty(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, ignore) })

	uuidGen := rapid.OneOf(
		rapid.SampledFrom([]string{
			"00000000-0000-0000-0000-000000000000",
			"00000000-0000-0000-0000-000000000001",
			"11111111-1111-1111-1111-111111111111",
		}),
		rapid.StringMatching(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`),
	)
	dnsLabelGen := rapid.OneOf(
		rapid.SampledFrom([]string{"a", "b", "a-b", "b-a", "a-b-a", "ab", "0", "0-0"}),
		rapid.StringMatching(`[a-z0-9]([a-z0-9-]{0,10}[a-z0-9])?`),
	)
	optVolGen := rapid.OneOf(rapid.Just(""), dnsLabelGen)

	rapid.Check(t, func(rt *rapid.T) {
		u1, c1, v1 := uuidGen.Draw(rt, "u1"), dnsLabelGen.Draw(rt, "c1"), optVolGen.Draw(rt, "v1")
		u2 := rapid.OneOf(rapid.Just(u1), uuidGen).Draw(rt, "u2")
		c2 := rapid.OneOf(rapid.Just(c1), dnsLabelGen).Draw(rt, "c2")
		v2 := rapid.OneOf(rapid.Just(v1), optVolGen).Draw(rt, "v2")
		if v1 != "" && rapid.Bool().Draw(rt, "hyphenSplit") {
			u2, c2, v2 = u1, c1+"-"+v1, ""
		}
		id1 := providerLeaseID(u1, c1, v1)
		id2 := providerLeaseID(u2, c2, v2)
		same := u1 == u2 && c1 == c2 && v1 == v2
		if (id1 == id2) != same {
			rt.Fatalf("providerLeaseID collision: (%q,%q,%q) vs (%q,%q,%q) -> %q", u1, c1, v1, u2, c2, v2, id1)
		}
		wantParts := []string{u1, c1}
		if v1 != "" {
			wantParts = append(wantParts, v1)
		}
		if gotParts := strings.Split(id1, "/"); !slices.Equal(gotParts, wantParts) {
			rt.Fatalf("providerLeaseID(%q,%q,%q) = %q split to %q, want %q", u1, c1, v1, id1, gotParts, wantParts)
		}
	})

	// Confirm the RPC edge rejects '/' in every component, so unescaped
	// collisions such as ("u", "a/b", "") vs ("u", "a", "b") cannot reach Run
	// or Restore.
	const validUID = "01234567-89ab-cdef-0123-456789abcdef"
	ref := pinnedTestRef(1)
	for _, tc := range []struct {
		name, uid, ctr, vol, mnt string
		wantField                string
	}{
		{"slash in actor_uid", "a/b", "app", "vol", "", "actor_uid"},
		{"slash in container", validUID, "a/b", "vol", "", "spec.containers[0].name"},
		{"slash in volume", validUID, "app", "a/b", "", "spec.volumes[0].name"},
		{"slash in volume_mount", validUID, "app", "vol", "a/b", "spec.containers[0].volume_mounts[0].name"},
	} {
		var mounts []*ateletpb.VolumeMount
		if tc.mnt != "" {
			mounts = []*ateletpb.VolumeMount{{Name: tc.mnt, MountPath: "/mnt/v"}}
		}
		spec := &ateletpb.WorkloadSpec{
			Containers: []*ateletpb.Container{{Name: tc.ctr, Image: ref, VolumeMounts: mounts}},
			Volumes:    []*ateletpb.Volume{{Name: tc.vol, Image: &ateletpb.ImageVolumeSource{Reference: ref}}},
		}
		runErrs := apivalidation.ValidateRunRequest(t.Context(), &ateletpb.RunRequest{ActorUid: tc.uid, Spec: spec})
		if !hasFieldErr(runErrs, tc.wantField) {
			t.Errorf("%s: ValidateRunRequest did not reject %s (errs=%v)", tc.name, tc.wantField, runErrs)
		}
		restoreErrs := apivalidation.ValidateRestoreRequest(t.Context(), &ateletpb.RestoreRequest{ActorUid: tc.uid, Spec: spec})
		if !hasFieldErr(restoreErrs, tc.wantField) {
			t.Errorf("%s: ValidateRestoreRequest did not reject %s (errs=%v)", tc.name, tc.wantField, restoreErrs)
		}
	}
}

func hasFieldErr(errs field.ErrorList, fieldPath string) bool {
	for _, e := range errs {
		if e.Field == fieldPath {
			return true
		}
	}
	return false
}
