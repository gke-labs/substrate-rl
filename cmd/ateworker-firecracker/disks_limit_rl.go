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
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/localstorage"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

// maxCachedUpperTemplates bounds distinct per-size sparse ext4 templates in
// fc-disk-cache when templates declare varying ephemeral_storage_bytes values.
const maxCachedUpperTemplates = 32

func planActorDisks(limitBytes int64, containers []*ateworkerpb.Container) (localstorage.DiskPlan, error) {
	durables, err := localstorage.DurableVolumesFromContainers(containers)
	if err != nil {
		return localstorage.DiskPlan{}, apierror.InvalidArgument("%v", err)
	}
	plan, err := localstorage.PlanDisks(limitBytes, durables)
	if err != nil {
		return localstorage.DiskPlan{}, apierror.InvalidArgument("%v", err)
	}
	return plan, nil
}

func (st *diskStore) resolveDiskSize(planned int64) (sizeBytes int64, limited bool) {
	if planned > 0 {
		return planned, true
	}
	return st.upperBytes, false
}

func (st *diskStore) newSparseExt4Sized(ctx context.Context, dst string, sizeBytes int64) error {
	if sizeBytes <= 0 {
		sizeBytes = st.upperBytes
	}
	tmpl := filepath.Join(st.cacheDir, upperTemplateName(sizeBytes))
	if err := st.buildCachedFile(tmpl, func(tmp string) error {
		return formatSparseExt4(tmp, sizeBytes)
	}); err != nil {
		return err
	}
	if sizeBytes != st.upperBytes {
		st.evictExcessUpperTemplates(sizeBytes)
	}
	return copyReflinkOrSparse(ctx, tmpl, dst)
}

func (st *diskStore) checkRestoredDiskSize(path string, targetBytes int64, limited bool, label string) error {
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	if limited && info.Size() > targetBytes {
		return apierror.FailedPrecondition("restored %s disk (%d bytes) exceeds configured limit (%d bytes)", label, info.Size(), targetBytes)
	}
	if info.Size() != targetBytes {
		slog.Info("Restored disk keeps the snapshot's size",
			slog.String("disk", filepath.Base(path)), slog.Int64("bytes", info.Size()), slog.Int64("configuredBytes", targetBytes))
	}
	return nil
}

// evictExcessUpperTemplates removes the oldest cached v2 templates once
// fc-disk-cache holds more than maxCachedUpperTemplates sizes, keeping both
// the worker's default template and activeSize.
func (st *diskStore) evictExcessUpperTemplates(activeSize int64) {
	entries, err := os.ReadDir(st.cacheDir)
	if err != nil {
		return
	}
	keepDefault := upperTemplateName(st.upperBytes)
	keepActive := upperTemplateName(activeSize)
	type cached struct {
		name  string
		mtime time.Time
	}
	var evictable []cached
	kept := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "upper-template-v2-") || strings.Contains(name, ".tmp-") {
			continue
		}
		if name == keepDefault || name == keepActive {
			kept++
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		evictable = append(evictable, cached{name: name, mtime: info.ModTime()})
	}
	excess := kept + len(evictable) - maxCachedUpperTemplates
	if excess <= 0 {
		return
	}
	slices.SortFunc(evictable, func(a, b cached) int {
		return a.mtime.Compare(b.mtime)
	})
	for i := 0; i < excess && i < len(evictable); i++ {
		_ = os.Remove(filepath.Join(st.cacheDir, evictable[i].name))
	}
}
