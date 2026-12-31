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

// FORK-ONLY(substrate-rl): tests for gVisor worker shutdown auto-suspend hook.

package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.ate.dev/substrate/internal/actorlock"
	"go.ate.dev/substrate/internal/ateworker/suspend"
	"go.ate.dev/substrate/internal/resources"
	"go.ate.dev/substrate/internal/workerstats"
)

type fakeShutdownRequester struct {
	err   error
	calls atomic.Int32
}

func (f *fakeShutdownRequester) RequestSuspend(context.Context, suspend.Actor) error {
	f.calls.Add(1)
	return f.err
}

func TestGracefulShutdownWithSuspend(t *testing.T) {
	for _, tc := range []struct {
		name        string
		suspendErr  error
		wantSignals []string
	}{
		{"suspend succeeds skips SIGTERM", nil, nil},
		{"suspend fails falls back to SIGTERM", status.Error(codes.FailedPrecondition, "non-MEMORY"), []string{"SIGTERM"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := newFakeRuntime("SIGTERM", nil, nil)
			req := &fakeShutdownRequester{err: tc.suspendErr}
			svc := &AteWorkerService{
				locks:    actorlock.New(),
				inFlight: actorlock.NewInFlight(),
				actors: map[string]*hostedActor{
					"uid-1": {
						attribution: resources.ActorAttribution{
							Ref: resources.ActorRef{Atespace: "ns", Name: "a1"},
							UID: "uid-1",
						},
						session: &workloadSession{rcmd: rt, containers: []string{"app"}},
						usage:   workerstats.NewActivation(time.Now(), false),
					},
				},
				shutdownSuspendCfg: suspend.ShutdownConfig{Enabled: true, DrainDelay: 0, EgressWait: time.Second, Concurrency: 1},
				suspendRequester:   req,
			}
			svc.gracefulShutdown(context.Background())
			if req.calls.Load() != 1 {
				t.Fatalf("RequestSuspend calls = %d, want 1", req.calls.Load())
			}
			rt.mu.Lock()
			got := append([]string(nil), rt.signals...)
			rt.mu.Unlock()
			if len(got) != len(tc.wantSignals) || (len(got) == 1 && got[0] != tc.wantSignals[0]) {
				t.Errorf("signals = %v, want %v", got, tc.wantSignals)
			}
		})
	}
}
