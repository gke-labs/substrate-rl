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
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"syscall"
	"time"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
)

const (
	workloadGracePeriod   = 30 * time.Minute
	signalDeliveryTimeout = 10 * time.Second
)

var workloadKillTimeout = 5 * time.Second

type drainTarget struct {
	id          string
	agent       *kata.AgentClient
	workloadIDs []string
	hosted      *hostedActor
}

type guestSignaler interface {
	SignalProcess(ctx context.Context, containerID, execID string, signal uint32) error
	WaitProcess(ctx context.Context, containerID, execID string) (int32, error)
}

func (s *AteWorkerService) gracefulShutdown(ctx context.Context) {
	s.shuttingDown.Store(true)

	shutdownStart := time.Now() // FORK-ONLY(substrate-rl)
	deadline := shutdownStart.Add(workloadGracePeriod)
	// Let in-flight boots, restores, and checkpoints finish before signaling guests.
	waitCtx, waitCancel := context.WithDeadline(ctx, deadline)
	defer waitCancel()
	if !s.inFlight.WaitIdle(waitCtx) {
		slog.ErrorContext(ctx, "Giving up waiting for in-flight RPCs during graceful shutdown",
			slog.Any("rpcs", s.inFlight.Names()))
	}

	targets := s.snapshotDrainTargets()
	if len(targets) == 0 {
		slog.InfoContext(ctx, "No active actor sessions at shutdown; exiting cleanly")
		return
	}

	sem := s.shutdownSuspendSem() // FORK-ONLY(substrate-rl)
	var wg sync.WaitGroup
	for _, t := range targets {
		wg.Add(1)
		go func(t drainTarget) {
			defer wg.Done()
			// FORK-ONLY(substrate-rl): opt-in shutdown auto-suspend; fall back to SIGTERM on error.
			if s.tryShutdownSuspend(ctx, shutdownStart, deadline, t.hosted.attribution, sem) || !s.isHosted(t.id) {
				return
			}
			s.readFinal(ctx, t.hosted)
			gracefullyStopActor(ctx, t, deadline)
			s.recordFinal(ctx, t.hosted)
		}(t)
	}
	wg.Wait()
	slog.InfoContext(ctx, "Shutting down")
}

func (s *AteWorkerService) snapshotDrainTargets() []drainTarget {
	s.actorsMu.RLock()
	defer s.actorsMu.RUnlock()
	targets := make([]drainTarget, 0, len(s.actors))
	for uid, h := range s.actors {
		if h.vm != nil {
			targets = append(targets, drainTarget{
				id:          uid,
				agent:       h.vm.guestAgent,
				workloadIDs: h.vm.workloadIDs,
				hosted:      h,
			})
		}
	}
	return targets
}

func gracefullyStopActor(ctx context.Context, t drainTarget, deadline time.Time) {
	agent := t.agent
	var dialed *kata.AgentClient
	if agent == nil {
		a, err := dialAgentRetry(ctx, kata.VsockSocketPath(t.id), 15*time.Second, nil)
		if err != nil {
			slog.WarnContext(ctx, "Could not dial kata-agent for graceful stop; leaving workload to pod teardown",
				slog.String("id", t.id), slog.Any("err", err))
			return
		}
		agent, dialed = a, a
		defer dialed.Close()
	}

	var wg sync.WaitGroup
	for _, wid := range t.workloadIDs {
		wg.Add(1)
		go func(wid string) {
			defer wg.Done()
			if err := stopGuestWorkload(ctx, agent, t.id, wid, deadline); err != nil {
				slog.WarnContext(ctx, "Failed to stop guest workload during shutdown",
					slog.String("id", t.id), slog.String("workload", wid), slog.Any("err", err))
			}
		}(wid)
	}
	wg.Wait()
}

func stopGuestWorkload(ctx context.Context, agent guestSignaler, id, wid string, deadline time.Time) error {
	slog.InfoContext(ctx, "Sending SIGTERM to guest workload", slog.String("id", id), slog.String("workload", wid))
	if err := signalWorkload(ctx, agent, wid, syscall.SIGTERM); err != nil {
		return fmt.Errorf("while propagating SIGTERM to workload %q: %w", wid, err)
	}

	waitCtx, waitCancel := context.WithCancel(ctx)
	defer waitCancel()
	done := make(chan error, 1)
	go func() {
		_, err := agent.WaitProcess(waitCtx, wid, wid)
		done <- err
	}()

	termCtx, termCancel := context.WithDeadline(ctx, deadline)
	defer termCancel()
	err := waitWorkloadStop(termCtx, done)
	if err == nil {
		slog.InfoContext(ctx, "Guest workload exited after SIGTERM", slog.String("id", id), slog.String("workload", wid))
		return nil
	}
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("while waiting for workload %q to exit: %w", wid, err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	slog.WarnContext(ctx, "Grace period expired; killing guest workload",
		slog.String("id", id), slog.String("workload", wid), slog.Time("deadline", deadline))
	if err := signalWorkload(ctx, agent, wid, syscall.SIGKILL); err != nil {
		slog.WarnContext(ctx, "Failed to SIGKILL guest workload",
			slog.String("id", id), slog.String("workload", wid), slog.Any("err", err))
	}
	killCtx, killCancel := context.WithTimeout(ctx, workloadKillTimeout)
	defer killCancel()
	if err := waitWorkloadStop(killCtx, done); errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("workload %q failed to exit even after SIGKILL: %w", wid, err)
	} else if errors.Is(err, context.Canceled) {
		return err
	}
	slog.InfoContext(ctx, "Guest workload exited after SIGKILL", slog.String("id", id), slog.String("workload", wid))
	return nil
}

func signalWorkload(ctx context.Context, agent guestSignaler, wid string, sig syscall.Signal) error {
	sigCtx, cancel := context.WithTimeout(ctx, signalDeliveryTimeout)
	defer cancel()
	return agent.SignalProcess(sigCtx, wid, wid, uint32(sig))
}

func waitWorkloadStop(ctx context.Context, done <-chan error) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	}
}
