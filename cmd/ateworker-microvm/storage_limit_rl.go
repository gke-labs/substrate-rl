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
	"os"
	"path/filepath"

	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/localstorage"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

type storageQuotaEnforcer interface {
	ApplyDirectoryQuota(actorUID, slot string, dirs []string, limitBytes int64) error
	ReleaseActor(actorUID string) error
}

// applyStorageLimit enforces ephemeral_storage_bytes and optional per-volume
// durable-dir size limits via host Linux project quotas before any rootfs upper
// or durable-dir files are staged or untarred.
func (s *AteWorkerService) applyStorageLimit(
	actorUID string,
	actorDirs *ateworkerpb.ActorDirs,
	containers []*ateworkerpb.Container,
	limitBytes int64,
) error {
	durables, err := localstorage.DurableVolumesFromContainers(containers)
	if err != nil {
		return apierror.InvalidArgument("%v", err)
	}
	if limitBytes <= 0 && !localstorage.HasExplicitDurableLimits(durables) {
		return nil
	}
	plan, err := localstorage.PlanDisks(limitBytes, durables)
	if err != nil {
		return apierror.InvalidArgument("%v", err)
	}
	if s.storageQuota == nil {
		return apierror.FailedPrecondition("ephemeral storage limit enforcement is not configured on this worker")
	}

	upperDir := rootfsUpperDir(actorDirs)
	durableRoot := actorDirs.GetDurableDirVolumeMountsDir()

	// Pooled mode: one project ID caps rootfs upper and all durable-dir volumes together.
	if plan.TotalBytes > 0 && !localstorage.HasExplicitDurableLimits(durables) {
		dirs := []string{upperDir}
		if len(durables) > 0 {
			dirs = append(dirs, durableRoot)
		}
		if err := s.storageQuota.ApplyDirectoryQuota(actorUID, "all", dirs, plan.TotalBytes); err != nil {
			return mapQuotaError(err)
		}
		return nil
	}

	// Split mode: explicit per-volume durable-dir limits plus optional rootfs upper remainder.
	if plan.UpperBytes > 0 {
		if err := s.storageQuota.ApplyDirectoryQuota(actorUID, "upper", []string{upperDir}, plan.UpperBytes); err != nil {
			return mapQuotaError(err)
		}
	}
	for _, d := range durables {
		sz := plan.DurableBytes[d.Name]
		if sz <= 0 {
			continue
		}
		volDir := filepath.Join(durableRoot, d.Name)
		if err := s.storageQuota.ApplyDirectoryQuota(actorUID, "durable-"+d.Name, []string{volDir}, sz); err != nil {
			return mapQuotaError(err)
		}
	}
	return nil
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

// resetDirKeepingQuota empties dir without removing dir itself, so an XFS or
// ext4 project ID and PROJINHERIT flag set on dir stay intact.
func resetDirKeepingQuota(dir string, mode os.FileMode) error {
	if err := os.MkdirAll(dir, mode); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}
