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
	"runtime/debug"
	"sync"
	"time"

	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/agentstats"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/third_party/kata/agentpb"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/ateattr"
	"go.ate.dev/substrate/internal/ateworkervalidation"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/resources"
)

const (
	statsCallTimeout = 2 * time.Second
	finalReadTimeout = 10 * time.Millisecond
	statsFanOut      = 32
	statsSweepBudget = 45 * time.Second
)

type containerStatsReader interface {
	StatsContainer(ctx context.Context, containerID string) (*agentpb.CgroupStats, error)
}

type guestStatsTarget struct {
	actorUID    string
	agent       containerStatsReader
	workloadIDs []string
}

var errStaleGuestTarget = errors.New("guest agent connection belongs to a different actor")

func (s *AteWorkerService) GetWorkloadStats(
	ctx context.Context,
	req *ateworkerpb.GetWorkloadStatsRequest,
) (*ateworkerpb.GetWorkloadStatsResponse, error) {
	if err := ateworkervalidation.ValidateGetWorkloadStatsRequest(ctx, req); err != nil {
		return nil, err
	}
	hosted := s.lookupActor(req.GetActorUid())
	if hosted == nil {
		return nil, apierror.NotFound("worker is not executing actor %q", req.GetActorUid())
	}
	sample, err := s.measureGuest(ctx, hosted)
	if err != nil {
		if errors.Is(err, errStaleGuestTarget) {
			return nil, apierror.Internal("%v", err)
		}
		return nil, apierror.FailedPrecondition("%v", err)
	}
	if s.lookupActor(req.GetActorUid()) != hosted {
		return nil, apierror.NotFound("worker stopped executing actor %q while the sample was being taken", req.GetActorUid())
	}
	hosted.usage.Store(sample)
	return &ateworkerpb.GetWorkloadStatsResponse{Sample: sample}, nil
}

func (s *AteWorkerService) GetActiveWorkloadStats(
	_ context.Context,
	_ *ateworkerpb.GetActiveWorkloadStatsRequest,
) (*ateworkerpb.GetActiveWorkloadStatsResponse, error) {
	hosted := s.hostedActors()
	samples := make([]*ateworkerpb.WorkloadStatsSample, 0, len(hosted))
	for _, h := range hosted {
		sample := h.usage.Latest()
		if sample == nil {
			sample = h.usage.WithEpoch(pendingSample(&h.attribution))
		}
		samples = append(samples, sample)
	}
	return &ateworkerpb.GetActiveWorkloadStatsResponse{Samples: samples}, nil
}

func (s *AteWorkerService) sweepUsage(ctx context.Context) {
	sweepCtx, cancel := context.WithTimeout(ctx, statsSweepBudget)
	defer cancel()
	var wg sync.WaitGroup
	for _, h := range s.hostedActors() {
		wg.Add(1)
		go func(h *hostedActor) {
			defer wg.Done()
			defer recoverStatsPanic(ctx, "Usage sample panicked", h.attribution.UID, nil)
			s.sampleHostedGuest(sweepCtx, h)
		}(h)
	}
	wg.Wait()
}

func recoverStatsPanic(ctx context.Context, msg, actorUID string, onPanic func()) {
	if r := recover(); r != nil {
		slog.ErrorContext(ctx, msg,
			slog.String(string(ateattr.ActorUIDKey), actorUID),
			slog.Any("panic", r),
			slog.String("stack", string(debug.Stack())))
		if onPanic != nil {
			onPanic()
		}
	}
}

func (s *AteWorkerService) sampleHostedGuest(ctx context.Context, h *hostedActor) {
	if !h.usage.Sampling() {
		return
	}
	sample := h.usage.WithEpoch(pendingSample(&h.attribution))
	measured, err := h.usage.Measure(ctx, func() (*ateworkerpb.WorkloadStatsSample, map[string]uint64, error) {
		return s.sampleGuestInSlot(ctx, h)
	})
	if errors.Is(err, errStaleGuestTarget) {
		slog.ErrorContext(ctx, "Guest stats target belongs to another actor",
			slog.String(string(ateattr.ActorUIDKey), h.attribution.UID), slog.Any("err", err))
	}
	if err == nil {
		sample = measured
	}
	if s.lookupActor(h.attribution.UID) != h {
		return
	}
	h.usage.Periodic(sample, func() { s.usage.Emit(ctx, ateattr.StatsKindPeriodic, sample) })
}

func (s *AteWorkerService) measureGuest(ctx context.Context, h *hostedActor) (*ateworkerpb.WorkloadStatsSample, error) {
	return h.usage.Measure(ctx, func() (*ateworkerpb.WorkloadStatsSample, map[string]uint64, error) {
		return s.sampleGuest(ctx, h)
	})
}

func (s *AteWorkerService) sampleGuestInSlot(
	ctx context.Context,
	h *hostedActor,
) (*ateworkerpb.WorkloadStatsSample, map[string]uint64, error) {
	select {
	case s.guestSlots <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	defer func() { <-s.guestSlots }()
	return s.sampleGuest(ctx, h)
}

func (s *AteWorkerService) recordInitial(ctx context.Context, h *hostedActor) {
	actorUID := h.attribution.UID
	defer recoverStatsPanic(ctx, "Initial usage sample panicked", actorUID, func() {
		h.usage.Initial(nil, nil)
	})
	ctx, cancel := context.WithTimeout(ctx, statsSweepBudget)
	defer cancel()
	sample, err := h.usage.Measure(ctx, func() (*ateworkerpb.WorkloadStatsSample, map[string]uint64, error) {
		return s.sampleGuestInSlot(ctx, h)
	})
	if err != nil {
		slog.WarnContext(ctx, "No initial usage sample", slog.String(string(ateattr.ActorUIDKey), actorUID), slog.Any("err", err))
		sample = nil
	}
	h.usage.Initial(sample, func() { s.usage.Emit(ctx, ateattr.StatsKindInitial, sample) })
}

func (s *AteWorkerService) recordFinalIfEnded(ctx context.Context, h *hostedActor) {
	if h != nil && s.lookupActor(h.attribution.UID) != h {
		s.recordFinal(ctx, h)
	}
}

func (s *AteWorkerService) readFinal(ctx context.Context, h *hostedActor) {
	readCtx, cancel := context.WithTimeout(ctx, finalReadTimeout)
	defer cancel()
	sample, err := s.measureGuest(readCtx, h)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelDebug, "Final usage reading failed; using newest sample",
			append(ateattr.ActorLogAttrs(h.attribution), slog.Any("err", err))...)
		return
	}
	h.usage.Store(sample)
}

func (s *AteWorkerService) recordFinal(ctx context.Context, h *hostedActor) {
	pending := h.usage.WithEpoch(pendingSample(&h.attribution))
	h.usage.Final(func(measured *ateworkerpb.WorkloadStatsSample) {
		if measured == nil {
			measured = pending
		}
		s.usage.Emit(ctx, ateattr.StatsKindFinal, measured)
	})
}

func pendingSample(active *resources.ActorAttribution) *ateworkerpb.WorkloadStatsSample {
	return &ateworkerpb.WorkloadStatsSample{
		Atespace:              active.Ref.Atespace,
		ActorName:             active.Ref.Name,
		ActorUid:              active.UID,
		ActorTemplateAtespace: active.TemplateAtespace,
		ActorTemplateName:     active.TemplateName,
		SandboxClass:          string(atev1.SandboxClassMicroVM),
		ObservedAtUnixNano:    time.Now().UnixNano(),
	}
}

func (s *AteWorkerService) sampleGuest(
	ctx context.Context,
	h *hostedActor,
) (*ateworkerpb.WorkloadStatsSample, map[string]uint64, error) {
	active := &h.attribution
	target := s.guestOf(h)
	if target == nil {
		return nil, nil, errors.New("no guest agent connection to measure yet")
	}
	if target.actorUID != active.UID {
		return nil, nil, fmt.Errorf("%w: %q, not %q", errStaleGuestTarget, target.actorUID, active.UID)
	}
	observedAt := time.Now()
	sample, cpuByContainer, err := sumContainerStats(ctx, target)
	if err != nil {
		return nil, nil, fmt.Errorf("no container stats from the guest agent: %w", err)
	}
	return &ateworkerpb.WorkloadStatsSample{
		Atespace:              active.Ref.Atespace,
		ActorName:             active.Ref.Name,
		ActorUid:              active.UID,
		ActorTemplateAtespace: active.TemplateAtespace,
		ActorTemplateName:     active.TemplateName,
		SandboxClass:          string(atev1.SandboxClassMicroVM),
		Source:                ateworkerpb.StatsSource_STATS_SOURCE_GUEST_AGENT,
		MemoryCurrentBytes:    sample.MemoryCurrentBytes,
		MemoryPeakBytes:       sample.MemoryPeakBytes,
		MemoryWorkingSetBytes: sample.MemoryWorkingSetBytes,
		CpuUsageUsec:          sample.CPUUsageUsec,
		ObservedAtUnixNano:    observedAt.UnixNano(),
	}, cpuByContainer, nil
}

func sumContainerStats(ctx context.Context, target *guestStatsTarget) (agentstats.Sample, map[string]uint64, error) {
	var total agentstats.Sample
	cpu := make(map[string]uint64, len(target.workloadIDs))
	var lastErr error
	for _, id := range target.workloadIDs {
		if err := ctx.Err(); err != nil {
			return agentstats.Sample{}, nil, err
		}
		callCtx, cancel := context.WithTimeout(ctx, statsCallTimeout)
		cs, err := target.agent.StatsContainer(callCtx, id)
		cancel()
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return agentstats.Sample{}, nil, ctxErr
			}
			lastErr = err
			continue
		}
		one := agentstats.FromCgroupStats(cs)
		cpu[id] = one.CPUUsageUsec
		total = total.Plus(one)
	}
	if len(cpu) == 0 {
		if lastErr == nil {
			lastErr = errors.New("no containers to measure")
		}
		return agentstats.Sample{}, nil, lastErr
	}
	return total, cpu, nil
}
