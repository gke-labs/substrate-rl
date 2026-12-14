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
	"time"

	"go.ate.dev/substrate/internal/ateworker/register"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/resources"
)

const crashReportTimeout = 5 * time.Minute

type crashReporter interface {
	ReportCrashed(ctx context.Context, actor resources.ActorAttribution, message string) error
}

var _ crashReporter = (*register.CrashReporter)(nil)

func (s *AteWorkerService) watchVM(
	attribution resources.ActorAttribution,
	actorDirs *ateworkerpb.ActorDirs,
	ra *runningActor,
) {
	<-ra.fcProc.Done()
	if ra.stopping.Load() || s.shuttingDown.Load() {
		return
	}
	ctx := context.Background()
	message := fmt.Sprintf("firecracker exited: %s", ra.fcProc.Exit())
	if ra.memory.Killed() {
		message = "killed for exceeding its memory limit"
	}
	slog.WarnContext(ctx, "Micro-VM died", slog.String("actorUID", attribution.UID), slog.String("reason", message))

	if !s.teardownCrashedVM(ctx, attribution, actorDirs, ra) || s.crashReporter == nil {
		return
	}
	reportCtx, cancel := context.WithTimeout(ctx, crashReportTimeout)
	defer cancel()
	if err := s.crashReporter.ReportCrashed(reportCtx, attribution, message); err != nil {
		slog.ErrorContext(ctx, "Failed to report the actor crashed", slog.String("actorUID", attribution.UID), slog.Any("err", err))
	}
}

func (s *AteWorkerService) teardownCrashedVM(
	ctx context.Context,
	attribution resources.ActorAttribution,
	actorDirs *ateworkerpb.ActorDirs,
	ra *runningActor,
) bool {
	if !s.locks.Lock(ctx, attribution.UID) {
		return false
	}
	defer s.locks.Unlock(attribution.UID)
	if s.runningVM(attribution.UID) != ra || ra.stopping.Load() {
		return false
	}
	hosted := s.lookupActor(attribution.UID)
	if err := s.terminateWorkload(ctx, attribution, actorDirs); err != nil {
		slog.WarnContext(ctx, "Failed to tear down the dead micro-VM", slog.String("actorUID", attribution.UID), slog.Any("err", err))
	}
	s.recordFinalIfEnded(ctx, hosted)
	return true
}
