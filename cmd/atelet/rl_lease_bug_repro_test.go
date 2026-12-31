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

// FORK-ONLY(substrate-rl): reproduces the orphan-lease bug modeled by
// SubstrateFormal.Leases.Spec.current_drops_spec_leaks_lease.

package main

import (
	"context"
	"sync"
	"testing"

	providerclient "github.com/ai-on-gke/image-provider-plugin/client"
	providermock "github.com/ai-on-gke/image-provider-plugin/client/mock"

	"go.ate.dev/substrate/cmd/atelet/internal/ateletpath"
	"go.ate.dev/substrate/internal/imagecache"
	"go.ate.dev/substrate/internal/proto/ateletpb"
)

// TestRepro_ReleaseProviderLeasesDropsSpecOnError demonstrates that a single
// transient ReleaseImage error causes releaseProviderLeases to delete the
// overlay spec anyway, so a retry never calls ReleaseImage again and the lease
// stays held on the plugin until a socket replacement triggers reconcile.
// Note: leaving OverlaySpecFileName unmarked in the bundle dir is not a
// complete fix on its own because callers wipe the bundle dir and
// activeProviderLeases would report it as live during reconcile; track pending
// releases separately from live specs, or pair spec removal with reconcile.
func TestRepro_ReleaseProviderLeasesDropsSpecOnError(t *testing.T) {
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
		actorUID = "actor-repro"
		appRef   = "registry.example/app:v1"
	)
	if _, err := s.prepareOCIBundlesForRuntime(ctx, actorUID, &ateletpb.WorkloadSpec{
		Containers: []*ateletpb.Container{{Name: "app", Image: appRef}},
	}, nil); err != nil {
		t.Fatalf("prepareOCIBundlesForRuntime: %v", err)
	}

	s.releaseProviderLeases(ctx, actorUID)
	spec, err := imagecache.ReadSpec(ateletpath.OCIBundlePath(actorUID, "app"))
	if err != nil {
		t.Fatalf("ReadSpec after failed release: %v", err)
	}
	if spec == nil {
		t.Errorf("overlay spec was removed after ReleaseImage returned %v with no pending-release tracking (separate from live specs) or reconcile retry", context.DeadlineExceeded)
	}

	s.releaseProviderLeases(ctx, actorUID)
	if got := tc.releaseCount(); got != 2 {
		t.Errorf("ReleaseImage calls after retry = %d, want 2", got)
	}
	if held := tc.heldIDs(); len(held) != 0 {
		t.Errorf("plugin still holds orphaned leases %v after retry, want none", held)
	}
}
