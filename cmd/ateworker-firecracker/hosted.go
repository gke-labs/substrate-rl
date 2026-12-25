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

package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"time"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/ateworker/actornet"
	"go.ate.dev/substrate/internal/ateworker/cgroup"
	"go.ate.dev/substrate/internal/atunnel/ingress"
	"go.ate.dev/substrate/internal/netns"
	"go.ate.dev/substrate/internal/resources"
	"go.ate.dev/substrate/internal/workerstats"
)

type hostedActor struct {
	attribution       resources.ActorAttribution
	network           *actornet.SandboxSession
	vm                *runningActor
	guest             *guestStatsTarget
	usage             *workerstats.Activation
	memoryBytes       int64
	limitMemoryBytes  int64
	restoreShmemBytes int64
}

func (s *AteWorkerService) admitActor(
	attribution resources.ActorAttribution,
	resumesGuest bool,
	memoryBytes, limitMemoryBytes int64,
) (*hostedActor, *actornet.SandboxSession, error) {
	s.actorsMu.Lock()
	defer s.actorsMu.Unlock()
	var stale *actornet.SandboxSession
	if old, ok := s.actors[attribution.UID]; ok {
		stale = old.network
	} else if len(s.actors)+s.draining >= s.maxActors {
		return nil, nil, apierror.ResourceExhausted("worker is full: %d actors", s.maxActors)
	}
	hosted := &hostedActor{
		attribution:      attribution,
		usage:            workerstats.NewActivation(time.Now(), resumesGuest),
		memoryBytes:      memoryBytes,
		limitMemoryBytes: limitMemoryBytes,
	}
	s.actors[attribution.UID] = hosted
	return hosted, stale, nil
}

func (s *AteWorkerService) hostActor(
	ctx context.Context,
	attribution resources.ActorAttribution,
	resumesGuest bool,
	memoryBytes, limitMemoryBytes int64,
) (*hostedActor, error) {
	uid := attribution.UID
	hosted, stale, err := s.admitActor(attribution, resumesGuest, memoryBytes, limitMemoryBytes)
	if err != nil {
		return nil, err
	}
	if stale != nil {
		if err := stale.Close(ctx); err != nil {
			s.actorsMu.Lock()
			delete(s.actors, uid)
			s.actorsMu.Unlock()
			return nil, fmt.Errorf("while clearing stale state for actor %s: %w", uid, err)
		}
	}
	session, err := actornet.ServeSandbox(ctx, actornet.SandboxNetworkConfig{
		ActorUID:   uid,
		EgressPort: s.tunnel.EgressPort,
		DNSPolicy:  s.tunnel.ActorEgressPolicy(attribution),
	}, s.tunnel.Egress, s.tunnel.DNSRelay)
	if err != nil {
		s.actorsMu.Lock()
		delete(s.actors, uid)
		s.actorsMu.Unlock()
		return nil, fmt.Errorf("while setting up the sandbox network: %w", err)
	}
	s.actorsMu.Lock()
	hosted.network = session
	s.actorsMu.Unlock()
	return hosted, nil
}

func (s *AteWorkerService) cleanupSandboxState(ctx context.Context, actorUID string) {
	killCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	killErr := cgroup.KillActorLeaf(killCtx, actorUID)
	if killErr != nil {
		slog.WarnContext(ctx, "Failed to kill the actor's leftover processes", slog.Any("err", killErr))
	}
	cancel()
	if err := teardownActorJails(actorUID); err != nil {
		slog.WarnContext(ctx, "Failed to remove the actor's jail", slog.Any("err", err))
	}
	kata.CleanupSandboxDirs(ctx, actorUID)
	// Only fall back to scanning /proc when O(1) cgroup.kill is unavailable or failed.
	if killErr != nil || !s.cgroupKillAvailable {
		kata.KillOrphanedSandboxProcesses(ctx, actorUID)
	}
}

func (s *AteWorkerService) unhostActor(ctx context.Context, actorUID string) error {
	s.actorsMu.Lock()
	hosted, ok := s.actors[actorUID]
	delete(s.actors, actorUID)
	if ok {
		s.draining++
	}
	s.actorsMu.Unlock()
	if !ok {
		return nil
	}
	defer func() {
		s.actorsMu.Lock()
		s.draining--
		s.actorsMu.Unlock()
	}()
	if err := cgroup.RemoveActorLeaf(actorUID); err != nil {
		slog.WarnContext(ctx, "Failed to remove the actor's cgroup", slog.Any("err", err))
	}
	if hosted.network == nil {
		return nil
	}
	if err := hosted.network.Close(ctx); err != nil {
		slog.WarnContext(ctx, "Failed to remove the sandbox network", slog.Any("err", err))
		return err
	}
	return nil
}

func (s *AteWorkerService) lookupActor(actorUID string) *hostedActor {
	s.actorsMu.RLock()
	defer s.actorsMu.RUnlock()
	return s.actors[actorUID]
}

func (s *AteWorkerService) hostedActors() []*hostedActor {
	s.actorsMu.RLock()
	defer s.actorsMu.RUnlock()
	out := make([]*hostedActor, 0, len(s.actors))
	for _, h := range s.actors {
		out = append(out, h)
	}
	return out
}

func (s *AteWorkerService) withHostedActor(actorUID string, fn func(*hostedActor)) {
	s.actorsMu.Lock()
	defer s.actorsMu.Unlock()
	if h, ok := s.actors[actorUID]; ok {
		fn(h)
	}
}

func (s *AteWorkerService) setRunningVM(actorUID string, vm *runningActor) {
	s.withHostedActor(actorUID, func(h *hostedActor) { h.vm = vm })
}

func (s *AteWorkerService) setRestoreShmemBytes(actorUID string, shmemBytes int64) {
	s.withHostedActor(actorUID, func(h *hostedActor) { h.restoreShmemBytes = shmemBytes })
}

func (s *AteWorkerService) runningVM(actorUID string) *runningActor {
	s.actorsMu.RLock()
	defer s.actorsMu.RUnlock()
	if h := s.actors[actorUID]; h != nil {
		return h.vm
	}
	return nil
}

func (s *AteWorkerService) setGuestStats(actorUID string, guest *guestStatsTarget) {
	s.withHostedActor(actorUID, func(h *hostedActor) { h.guest = guest })
}

func (s *AteWorkerService) guestOf(h *hostedActor) *guestStatsTarget {
	s.actorsMu.RLock()
	defer s.actorsMu.RUnlock()
	return h.guest
}

func (s *AteWorkerService) sandboxNetNS(actorUID string) netns.Handle {
	s.actorsMu.RLock()
	defer s.actorsMu.RUnlock()
	h := s.actors[actorUID]
	if h == nil || h.network == nil {
		return -1
	}
	return h.network.Network.GatewayNetNS
}

func (s *AteWorkerService) sandboxDialer(actorUID string) ingress.DialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		s.actorsMu.RLock()
		h := s.actors[actorUID]
		var session *actornet.SandboxSession
		if h != nil {
			session = h.network
		}
		s.actorsMu.RUnlock()
		if session == nil {
			return nil, fmt.Errorf("actor %s is not hosted here", actorUID)
		}
		return session.Dialer()(ctx, network, address)
	}
}
