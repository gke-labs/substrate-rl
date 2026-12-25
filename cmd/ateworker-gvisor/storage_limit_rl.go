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

	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/localstorage"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

type storageQuotaEnforcer interface {
	ApplyDirectoryQuota(actorUID, slot string, dirs []string, limitBytes int64) error
	ReleaseActor(actorUID string) error
}

// applyStorageLimit enforces ephemeral_storage_bytes and optional per-volume
// durable-dir size limits for a gVisor sandbox.
//
// Per-volume durable-dir limits are enforced natively via runsc's tmpfs mount
// option (size=<bytes>). Actor-wide ephemeral_storage_bytes additionally
// applies a Linux project quota across the actor's OCI bundle directory (rootfs
// upper and filestore) and durable-dir host directory so combined writes return
// ENOSPC.
func (s *AteWorkerService) applyStorageLimit(
	actorUID string,
	actorDirs *ateworkerpb.ActorDirs,
	containers []*ateworkerpb.Container,
	limitBytes int64,
) (map[string]int64, error) {
	durables, err := localstorage.DurableVolumesFromContainers(containers)
	if err != nil {
		return nil, apierror.InvalidArgument("%v", err)
	}
	if limitBytes <= 0 && !localstorage.HasExplicitDurableLimits(durables) {
		return nil, nil
	}
	plan, err := localstorage.PlanDisks(limitBytes, durables)
	if err != nil {
		return nil, apierror.InvalidArgument("%v", err)
	}

	durableLimits := make(map[string]int64, len(durables))

	// Pooled mode: actor-wide limit without per-volume overrides.
	// One host project quota caps oci-bundles + durable-dir together, while each
	// durableDir tmpfs also receives TotalBytes as its mount size ceiling.
	if plan.TotalBytes > 0 && !localstorage.HasExplicitDurableLimits(durables) {
		if s.storageQuota == nil {
			return nil, apierror.FailedPrecondition("ephemeral storage limit enforcement is not configured on this worker")
		}
		dirs := []string{actorDirs.GetOciBundleDir()}
		if len(durables) > 0 {
			dirs = append(dirs, actorDirs.GetDurableDirVolumeMountsDir())
		}
		if err := s.storageQuota.ApplyDirectoryQuota(actorUID, "all", dirs, plan.TotalBytes); err != nil {
			return nil, mapQuotaError(err)
		}
		for _, d := range durables {
			durableLimits[d.Name] = plan.TotalBytes
		}
		return durableLimits, nil
	}

	// Split / per-volume mode: durableDir limits run natively via tmpfs size=.
	// When an actor-wide limit is also set, the rootfs upper remainder is capped
	// via host project quota on oci-bundles.
	for _, d := range durables {
		if sz := plan.DurableBytes[d.Name]; sz > 0 {
			durableLimits[d.Name] = sz
		}
	}
	if plan.UpperBytes > 0 {
		if s.storageQuota == nil {
			return nil, apierror.FailedPrecondition("ephemeral storage limit enforcement is not configured on this worker")
		}
		if err := s.storageQuota.ApplyDirectoryQuota(actorUID, "upper", []string{actorDirs.GetOciBundleDir()}, plan.UpperBytes); err != nil {
			return nil, mapQuotaError(err)
		}
	}
	return durableLimits, nil
}

func (s *AteWorkerService) releaseStorageLimit(ctx context.Context, actorUID string) {
	if s.storageQuota == nil {
		return
	}
	if err := s.storageQuota.ReleaseActor(actorUID); err != nil {
		slog.WarnContext(ctx, "Failed to release actor storage quota", slog.String("actorUID", actorUID), slog.Any("err", err))
	}
}

func mapQuotaError(err error) error {
	if errors.Is(err, localstorage.ErrProjectQuotaUnsupported) {
		return apierror.FailedPrecondition("ephemeral storage limit requires a host filesystem with enforcing project quotas (for example XFS mounted with prjquota): %v", err)
	}
	return fmt.Errorf("while applying actor storage quota: %w", err)
}
