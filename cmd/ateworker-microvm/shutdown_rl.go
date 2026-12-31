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

// FORK-ONLY(substrate-rl): opt-in actor auto-suspend during graceful shutdown.

package main

import (
	"context"
	"time"

	"go.ate.dev/substrate/internal/ateworker/suspend"
	"go.ate.dev/substrate/internal/resources"
)

func (s *AteWorkerService) initShutdownSuspend(cfg suspend.ShutdownConfig, socketPath, credBundle, trustBundle, ateletSPIFFEID string) error {
	s.shutdownSuspendCfg = cfg
	if !cfg.Enabled {
		return nil
	}
	req, err := suspend.NewRequester(suspend.Config{
		SocketPath:           socketPath,
		CredentialBundlePath: credBundle,
		TrustBundlePath:      trustBundle,
		AteletSPIFFEID:       ateletSPIFFEID,
	})
	if err != nil {
		return err
	}
	s.suspendRequester = req
	return nil
}

func (s *AteWorkerService) shutdownSuspendSem() chan struct{} {
	if !s.shutdownSuspendCfg.Enabled || s.suspendRequester == nil || s.shutdownSuspendCfg.Concurrency < 1 {
		return nil
	}
	return make(chan struct{}, s.shutdownSuspendCfg.Concurrency)
}

func (s *AteWorkerService) tryShutdownSuspend(ctx context.Context, shutdownStart, deadline time.Time, attr resources.ActorAttribution, sem chan struct{}) bool {
	if !s.shutdownSuspendCfg.Enabled || s.suspendRequester == nil {
		return false
	}
	var ew suspend.EgressWaiter
	if s.tunnel != nil && s.tunnel.Egress != nil {
		ew = s.tunnel.Egress
	}
	return suspend.DrainAndSuspend(ctx, s.shutdownSuspendCfg, shutdownStart, deadline, suspend.Actor{
		Atespace: attr.Ref.Atespace,
		Name:     attr.Ref.Name,
		UID:      attr.UID,
	}, ew, s.suspendRequester, sem)
}

func (s *AteWorkerService) isHosted(actorUID string) bool {
	s.actorsMu.RLock()
	defer s.actorsMu.RUnlock()
	_, ok := s.actors[actorUID]
	return ok
}
