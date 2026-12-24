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
	"io/fs"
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

const (
	// maxCachedUpperTemplates bounds distinct per-size sparse ext4 templates in
	// fc-disk-cache when templates declare varying ephemeral_storage_bytes values.
	maxCachedUpperTemplates = 32
	// maxUpperTemplateCopyAttempts bounds retries when another worker pod sharing
	// fc-disk-cache unlinks a template between build and open.
	maxUpperTemplateCopyAttempts = 3
)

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
	var (
		built bool
		err   error
	)
	for range maxUpperTemplateCopyAttempts {
		if err = ctx.Err(); err != nil {
			return err
		}
		built, err = st.copyUpperTemplate(ctx, tmpl, dst, sizeBytes)
		if err == nil || !isMissingPath(err, tmpl) {
			break
		}
	}
	if err != nil {
		return err
	}
	if built && sizeBytes != st.upperBytes {
		st.evictExcessUpperTemplates(sizeBytes)
	}
	return nil
}

func (st *diskStore) copyUpperTemplate(ctx context.Context, tmpl, dst string, sizeBytes int64) (bool, error) {
	st.upperCacheMu.RLock()
	defer st.upperCacheMu.RUnlock()

	built := false
	if err := st.buildCachedFile(tmpl, func(tmp string) error {
		built = true
		return formatSparseExt4(tmp, sizeBytes)
	}); err != nil {
		return false, err
	}
	if !built {
		now := time.Now()
		_ = os.Chtimes(tmpl, now, now)
	}
	return built, copyReflinkOrSparse(ctx, tmpl, dst)
}

func isMissingPath(err error, path string) bool {
	var pe *fs.PathError
	return errors.Is(err, fs.ErrNotExist) && errors.As(err, &pe) && pe.Path == path
}

func (st *diskStore) checkRestoredDiskSize(path string, targetBytes int64, limited bool, label string) error {
	info, err := os.Stat(path)
	if err != nil {
		if limited {
			return fmt.Errorf("stat restored %s disk %q: %w", label, path, err)
		}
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

// evictExcessUpperTemplates removes the least recently used current-version
// templates once fc-disk-cache holds more than maxCachedUpperTemplates sizes,
// keeping both the worker's default template and activeSize.
func (st *diskStore) evictExcessUpperTemplates(activeSize int64) {
	st.upperCacheMu.Lock()
	defer st.upperCacheMu.Unlock()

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
		if !strings.HasPrefix(name, upperTemplatePrefix) || strings.Contains(name, ".tmp-") {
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
