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

// FORK-ONLY(substrate-rl): tests for opt-in worker shutdown auto-suspend.

package suspend

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/pflag"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fakeEgressWaiter struct {
	fn       func(ctx context.Context, actorUID string) (int, func())
	released atomic.Bool
}

func (f *fakeEgressWaiter) WaitIdle(ctx context.Context, actorUID string) (int, func()) {
	if f.fn != nil {
		return f.fn(ctx, actorUID)
	}
	return 0, func() { f.released.Store(true) }
}

type fakeRequester struct {
	fn    func(ctx context.Context, actor Actor) error
	calls atomic.Int32
}

func (f *fakeRequester) RequestSuspend(ctx context.Context, actor Actor) error {
	f.calls.Add(1)
	if f.fn != nil {
		return f.fn(ctx, actor)
	}
	return nil
}

func TestShutdownConfigValidate(t *testing.T) {
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	cfg := RegisterShutdownFlags(fs)
	if cfg.Enabled {
		t.Fatalf("Enabled default = true, want false")
	}
	if cfg.DrainDelay != DefaultShutdownDrainDelay || cfg.EgressWait != DefaultShutdownEgressWait || cfg.Concurrency != DefaultShutdownConcurrency {
		t.Fatalf("unexpected defaults: %+v", *cfg)
	}
	if err := cfg.Validate(30 * time.Minute); err != nil {
		t.Fatalf("Validate(defaults) = %v, want nil", err)
	}

	for _, tc := range []struct {
		name    string
		cfg     ShutdownConfig
		grace   time.Duration
		wantErr bool
	}{
		{"enabled defaults", ShutdownConfig{Enabled: true, DrainDelay: 5 * time.Second, EgressWait: 5 * time.Minute, Concurrency: 16}, 30 * time.Minute, false},
		{"enabled zero waits", ShutdownConfig{Enabled: true, DrainDelay: 0, EgressWait: 0, Concurrency: 1}, 30 * time.Minute, false},
		{"negative drain delay", ShutdownConfig{DrainDelay: -1, Concurrency: 1}, 30 * time.Minute, true},
		{"negative egress wait", ShutdownConfig{EgressWait: -1, Concurrency: 1}, 30 * time.Minute, true},
		{"zero concurrency", ShutdownConfig{Concurrency: 0}, 30 * time.Minute, true},
		{"drain delay equals grace", ShutdownConfig{Enabled: true, DrainDelay: 30 * time.Minute, Concurrency: 1}, 30 * time.Minute, true},
		{"egress wait equals grace", ShutdownConfig{Enabled: true, EgressWait: 30 * time.Minute, Concurrency: 1}, 30 * time.Minute, true},
		{"disabled allows large egress wait", ShutdownConfig{Enabled: false, EgressWait: time.Hour, Concurrency: 1}, 30 * time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate(tc.grace)
			if (err != nil) != tc.wantErr {
				t.Errorf("Validate() err = %v, wantErr = %t", err, tc.wantErr)
			}
		})
	}
}

func TestDrainAndSuspendDisabled(t *testing.T) {
	req := &fakeRequester{}
	now := time.Now()
	ok := DrainAndSuspend(context.Background(), ShutdownConfig{Enabled: false, Concurrency: 1}, now, now.Add(time.Minute), Actor{Atespace: "ns", Name: "a", UID: "u1"}, nil, req, nil)
	if ok {
		t.Fatal("DrainAndSuspend() = true when disabled, want false")
	}
	if req.calls.Load() != 0 {
		t.Fatalf("RequestSuspend calls = %d, want 0", req.calls.Load())
	}
}

func TestDrainAndSuspendWaitsForDrainDelayAndEgress(t *testing.T) {
	egress := &fakeEgressWaiter{}
	var waitCalledAt time.Time
	egress.fn = func(ctx context.Context, actorUID string) (int, func()) {
		waitCalledAt = time.Now()
		if actorUID != "u1" {
			t.Errorf("actorUID = %q, want u1", actorUID)
		}
		return 0, func() { egress.released.Store(true) }
	}
	req := &fakeRequester{}
	start := time.Now()
	cfg := ShutdownConfig{Enabled: true, DrainDelay: 30 * time.Millisecond, EgressWait: time.Second, Concurrency: 1}
	ok := DrainAndSuspend(context.Background(), cfg, start, start.Add(2*time.Second), Actor{Atespace: "ns", Name: "a", UID: "u1"}, egress, req, nil)
	if !ok {
		t.Fatal("DrainAndSuspend() = false, want true")
	}
	if waitCalledAt.Sub(start) < 20*time.Millisecond {
		t.Errorf("WaitIdle called after %v, want >= ~30ms drain delay", waitCalledAt.Sub(start))
	}
	if req.calls.Load() != 1 {
		t.Errorf("RequestSuspend calls = %d, want 1", req.calls.Load())
	}
	if egress.released.Load() {
		t.Errorf("release() was called on successful suspend; want drain held until Deactivate")
	}
}

func TestDrainAndSuspendForcesAfterEgressTimeoutAndReleasesOnFailure(t *testing.T) {
	egress := &fakeEgressWaiter{}
	egress.fn = func(ctx context.Context, _ string) (int, func()) {
		<-ctx.Done()
		return 2, func() { egress.released.Store(true) }
	}
	req := &fakeRequester{
		fn: func(context.Context, Actor) error {
			return status.Error(codes.FailedPrecondition, "non-MEMORY actor")
		},
	}
	start := time.Now()
	cfg := ShutdownConfig{Enabled: true, DrainDelay: 0, EgressWait: 20 * time.Millisecond, Concurrency: 1}
	ok := DrainAndSuspend(context.Background(), cfg, start, start.Add(time.Second), Actor{Atespace: "ns", Name: "a", UID: "u1"}, egress, req, nil)
	if ok {
		t.Fatal("DrainAndSuspend() = true on FailedPrecondition, want false")
	}
	if req.calls.Load() != 1 {
		t.Errorf("RequestSuspend calls = %d, want 1 (should force suspend after egress timeout)", req.calls.Load())
	}
	if !egress.released.Load() {
		t.Errorf("release() was not called after failed suspend")
	}
}

func TestDrainAndSuspendRespectsConcurrencySemaphore(t *testing.T) {
	var inFlight, maxInFlight atomic.Int32
	req := &fakeRequester{
		fn: func(context.Context, Actor) error {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(25 * time.Millisecond)
			inFlight.Add(-1)
			return nil
		},
	}
	sem := make(chan struct{}, 2)
	start := time.Now()
	cfg := ShutdownConfig{Enabled: true, DrainDelay: 0, EgressWait: time.Second, Concurrency: 2}
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if !DrainAndSuspend(context.Background(), cfg, start, start.Add(2*time.Second), Actor{Atespace: "ns", Name: "a", UID: fmt.Sprintf("u%d", i)}, nil, req, sem) {
				t.Errorf("actor %d returned false", i)
			}
		}(i)
	}
	wg.Wait()
	if got := maxInFlight.Load(); got > 2 {
		t.Errorf("max concurrent suspends = %d, want <= 2", got)
	}
	if got := req.calls.Load(); got != 6 {
		t.Errorf("RequestSuspend calls = %d, want 6", got)
	}
}
