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

// FORK-ONLY(substrate-rl): opt-in actor auto-suspend during worker SIGTERM.

package suspend

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/spf13/pflag"
)

const (
	// DefaultShutdownDrainDelay is the minimum delay after SIGTERM before
	// requesting a suspend, giving ate-controller time to mark the worker
	// WORKER_STATE_DRAINING while waiting for upstream PR #4164.
	DefaultShutdownDrainDelay = 5 * time.Second
	// DefaultShutdownEgressWait is the maximum time from SIGTERM to wait for an
	// actor's open egress TCP connections to drop to zero before forcing suspend.
	DefaultShutdownEgressWait = 5 * time.Minute
	// DefaultShutdownConcurrency caps concurrent RequestActorSuspend calls per
	// worker during graceful shutdown.
	DefaultShutdownConcurrency = 16
)

// ShutdownConfig controls opt-in actor suspension on worker SIGTERM.
type ShutdownConfig struct {
	Enabled     bool
	DrainDelay  time.Duration
	EgressWait  time.Duration
	Concurrency int
}

// RegisterShutdownFlags binds the shutdown-suspend flags to fs.
func RegisterShutdownFlags(fs *pflag.FlagSet) *ShutdownConfig {
	cfg := &ShutdownConfig{}
	fs.BoolVar(&cfg.Enabled, "suspend-on-shutdown", false,
		"On SIGTERM, wait for each actor's egress TCP connections to clear and call RequestActorSuspend instead of forwarding SIGTERM to PID 1 (MEMORY-fidelity pools only when paired with ateapi --sync-suspend-on-draining-worker).")
	fs.DurationVar(&cfg.DrainDelay, "suspend-on-shutdown-drain-delay", DefaultShutdownDrainDelay,
		"Minimum time after SIGTERM before issuing RequestActorSuspend, giving ate-controller time to mark the worker WORKER_STATE_DRAINING.")
	fs.DurationVar(&cfg.EgressWait, "suspend-on-shutdown-egress-wait", DefaultShutdownEgressWait,
		"Maximum time from SIGTERM per actor to wait for open egress TCP connections to reach zero before logging a warning and forcing suspend. 0 skips waiting.")
	fs.IntVar(&cfg.Concurrency, "suspend-on-shutdown-concurrency", DefaultShutdownConcurrency,
		"Maximum number of concurrent RequestActorSuspend calls per worker during graceful shutdown.")
	return cfg
}

// Validate checks that ShutdownConfig values are consistent with gracePeriod.
func (c ShutdownConfig) Validate(gracePeriod time.Duration) error {
	if c.DrainDelay < 0 {
		return fmt.Errorf("--suspend-on-shutdown-drain-delay %v must be >= 0", c.DrainDelay)
	}
	if c.EgressWait < 0 {
		return fmt.Errorf("--suspend-on-shutdown-egress-wait %v must be >= 0", c.EgressWait)
	}
	if c.Concurrency < 1 {
		return fmt.Errorf("--suspend-on-shutdown-concurrency %d must be >= 1", c.Concurrency)
	}
	if c.Enabled && gracePeriod > 0 {
		if c.DrainDelay >= gracePeriod {
			return fmt.Errorf("--suspend-on-shutdown-drain-delay %v must be < %v", c.DrainDelay, gracePeriod)
		}
		if c.EgressWait >= gracePeriod {
			return fmt.Errorf("--suspend-on-shutdown-egress-wait %v must be < %v", c.EgressWait, gracePeriod)
		}
	}
	return nil
}

// EgressWaiter waits for an actor's outbound TCP connections to drain.
type EgressWaiter interface {
	WaitIdle(ctx context.Context, actorUID string) (remaining int, release func())
}

// SuspendRequester asks the control plane (via atelet) to suspend an actor.
type SuspendRequester interface {
	RequestSuspend(ctx context.Context, actor Actor) error
}

// DrainAndSuspend waits out DrainDelay and (up to EgressWait from
// shutdownStart) any open egress TCP connections for actor, then calls
// requester.RequestSuspend bounded by sem and deadline.
//
// Returns true when the suspend succeeded so the caller can skip its SIGTERM
// shutdown path; returns false if disabled, cancelled, or the suspend failed
// (including FailedPrecondition for non-MEMORY actors) so the caller falls back
// to SIGTERM.
func DrainAndSuspend(
	ctx context.Context,
	cfg ShutdownConfig,
	shutdownStart, deadline time.Time,
	actor Actor,
	egress EgressWaiter,
	requester SuspendRequester,
	sem chan struct{},
) bool {
	if !cfg.Enabled || requester == nil {
		return false
	}
	suspendCtx, cancelSuspend := context.WithDeadline(ctx, deadline)
	defer cancelSuspend()

	if cfg.DrainDelay > 0 {
		if wait := time.Until(shutdownStart.Add(cfg.DrainDelay)); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-suspendCtx.Done():
				timer.Stop()
				slog.WarnContext(ctx, "Shutdown deadline reached during drain delay; falling back to SIGTERM",
					slog.String("actor_atespace", actor.Atespace),
					slog.String("actor_name", actor.Name),
					slog.String("actor_uid", actor.UID),
					slog.Any("err", suspendCtx.Err()))
				return false
			}
		}
	}

	release := func() {}
	if egress != nil {
		egressDeadline := shutdownStart.Add(cfg.EgressWait)
		if egressDeadline.After(deadline) {
			egressDeadline = deadline
		}
		egressCtx, cancelEgress := context.WithDeadline(suspendCtx, egressDeadline)
		remaining, rel := egress.WaitIdle(egressCtx, actor.UID)
		cancelEgress()
		if rel != nil {
			release = rel
		}
		if remaining > 0 {
			slog.WarnContext(ctx, "Egress wait expired during shutdown; forcing suspend",
				slog.String("actor_atespace", actor.Atespace),
				slog.String("actor_name", actor.Name),
				slog.String("actor_uid", actor.UID),
				slog.Int("open_egress_conns", remaining))
		}
	}

	if sem != nil {
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-suspendCtx.Done():
			release()
			slog.WarnContext(ctx, "Shutdown deadline reached waiting for suspend slot; falling back to SIGTERM",
				slog.String("actor_atespace", actor.Atespace),
				slog.String("actor_name", actor.Name),
				slog.String("actor_uid", actor.UID),
				slog.Any("err", suspendCtx.Err()))
			return false
		}
	}

	if err := requester.RequestSuspend(suspendCtx, actor); err != nil {
		release()
		slog.WarnContext(ctx, "Shutdown suspend failed; falling back to SIGTERM",
			slog.String("actor_atespace", actor.Atespace),
			slog.String("actor_name", actor.Name),
			slog.String("actor_uid", actor.UID),
			slog.Any("err", err))
		return false
	}

	slog.InfoContext(ctx, "Suspended actor during graceful shutdown",
		slog.String("actor_atespace", actor.Atespace),
		slog.String("actor_name", actor.Name),
		slog.String("actor_uid", actor.UID))
	return true
}
