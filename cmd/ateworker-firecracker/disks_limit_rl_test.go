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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/imagecache"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"google.golang.org/grpc/codes"
)

func TestPrepareActorDisksWithEphemeralStorageLimit(t *testing.T) {
	const mib = int64(1 << 20)
	st := newTestDiskStore(t)

	setupBundle := func(t *testing.T) (*ateworkerpb.ActorDirs, *imagecache.VMDKSpec) {
		t.Helper()
		dirs := makeTestActorDirs(t)
		vmdk := &imagecache.VMDKSpec{
			Key:            "img-limit",
			Path:           filepath.Join(t.TempDir(), "image.vmdk"),
			ManifestDigest: "sha256:1111",
		}
		writeFakeBundleSpec(t, dirs, "app", &imagecache.OverlaySpec{
			StoreLayers: []string{"/cache/layers/l1"},
			VMDK:        vmdk,
		})
		return dirs, vmdk
	}

	t.Run("no durables gives full limit to upper", func(t *testing.T) {
		dirs, _ := setupBundle(t)
		ctrs := []*ateworkerpb.Container{{Name: "app"}}
		disks, err := st.prepareActorDisksWithLimit(context.Background(), dirs, ctrs, 16*mib, nil)
		if err != nil {
			t.Fatalf("prepareActorDisksWithLimit: %v", err)
		}
		info, err := os.Stat(disks.upper)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() != 16*mib {
			t.Fatalf("upper size = %d, want %d", info.Size(), 16*mib)
		}
	})

	t.Run("equal split across upper and unsized durables", func(t *testing.T) {
		dirs, _ := setupBundle(t)
		ctrs := []*ateworkerpb.Container{{
			Name: "app",
			DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{
				{Name: "a", MountPath: "/a"},
				{Name: "b", MountPath: "/b"},
			},
		}}
		disks, err := st.prepareActorDisksWithLimit(context.Background(), dirs, ctrs, 30*mib, nil)
		if err != nil {
			t.Fatalf("prepareActorDisksWithLimit: %v", err)
		}
		if info, err := os.Stat(disks.upper); err != nil || info.Size() != 10*mib {
			t.Fatalf("upper size = %d (err %v), want %d", info.Size(), err, 10*mib)
		}
		for _, dv := range disks.durables {
			if info, err := os.Stat(dv.path); err != nil || info.Size() != 10*mib {
				t.Fatalf("durable %q size = %d (err %v), want %d", dv.name, info.Size(), err, 10*mib)
			}
		}
	})

	t.Run("explicit durable size overrides split and leaves remainder for upper", func(t *testing.T) {
		dirs, _ := setupBundle(t)
		ctrs := []*ateworkerpb.Container{{
			Name: "app",
			DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{
				{Name: "data", MountPath: "/data", SizeLimitBytes: 20 * mib},
			},
		}}
		disks, err := st.prepareActorDisksWithLimit(context.Background(), dirs, ctrs, 28*mib, nil)
		if err != nil {
			t.Fatalf("prepareActorDisksWithLimit: %v", err)
		}
		if info, err := os.Stat(disks.upper); err != nil || info.Size() != 8*mib {
			t.Fatalf("upper size = %d (err %v), want %d", info.Size(), err, 8*mib)
		}
		if len(disks.durables) != 1 {
			t.Fatalf("durables count = %d, want 1", len(disks.durables))
		}
		if info, err := os.Stat(disks.durables[0].path); err != nil || info.Size() != 20*mib {
			t.Fatalf("durable size = %d (err %v), want %d", info.Size(), err, 20*mib)
		}
	})

	t.Run("restore rejects snapshot disk larger than lowered limit", func(t *testing.T) {
		dirs, _ := setupBundle(t)
		ctrs := []*ateworkerpb.Container{{
			Name: "app",
			DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{
				{Name: "data", MountPath: "/data", SizeLimitBytes: 12 * mib},
			},
		}}
		disks, err := st.prepareActorDisksWithLimit(context.Background(), dirs, ctrs, 20*mib, nil)
		if err != nil {
			t.Fatalf("initial prepare: %v", err)
		}
		snapDir := t.TempDir()
		if _, err := disks.capture(context.Background(), snapDir, ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS); err != nil {
			t.Fatalf("capture: %v", err)
		}

		// Lowering durable size from 12 MiB to 8 MiB must fail restore with FailedPrecondition.
		lowerCtrs := []*ateworkerpb.Container{{
			Name: "app",
			DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{
				{Name: "data", MountPath: "/data", SizeLimitBytes: 8 * mib},
			},
		}}
		_, err = st.prepareActorDisksWithLimit(context.Background(), dirs, lowerCtrs, 16*mib, &restoreSource{
			dir:      snapDir,
			fidelity: ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS,
		})
		if err == nil {
			t.Fatal("expected restore error when snapshot durable disk exceeds lowered limit")
		}
		if got := apierror.Code(err); got != codes.FailedPrecondition {
			t.Fatalf("code = %v (err %v), want FailedPrecondition", got, err)
		}
		if _, statErr := os.Stat(filepath.Join(rootfsUpperDir(dirs), "durable-data.ext4")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected oversized durable disk not to be copied, stat err=%v", statErr)
		}

		// Lowering upper size from 8 MiB to 6 MiB must fail before copying upper.ext4.
		_, err = st.prepareActorDisksWithLimit(context.Background(), dirs, ctrs, 18*mib, &restoreSource{
			dir:      snapDir,
			fidelity: ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS,
		})
		if got := apierror.Code(err); got != codes.FailedPrecondition {
			t.Fatalf("upper code = %v (err %v), want FailedPrecondition", got, err)
		}
		if _, statErr := os.Stat(filepath.Join(rootfsUpperDir(dirs), upperImageFile)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected oversized upper disk not to be copied, stat err=%v", statErr)
		}

		// Raising durable size to 16 MiB keeps the snapshot disk cleanly.
		higherCtrs := []*ateworkerpb.Container{{
			Name: "app",
			DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{
				{Name: "data", MountPath: "/data", SizeLimitBytes: 16 * mib},
			},
		}}
		restored, err := st.prepareActorDisksWithLimit(context.Background(), dirs, higherCtrs, 28*mib, &restoreSource{
			dir:      snapDir,
			fidelity: ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS,
		})
		if err != nil {
			t.Fatalf("restore with higher limit failed: %v", err)
		}
		if info, err := os.Stat(restored.durables[0].path); err != nil || info.Size() != 12*mib {
			t.Fatalf("restored durable size = %d (err %v), want snapshot size %d", info.Size(), err, 12*mib)
		}
	})
}

func TestEvictExcessUpperTemplates(t *testing.T) {
	dir := t.TempDir()
	st := newDiskStore(dir, nil, 8<<20)
	base := time.Now().Add(-time.Hour)
	for i := 0; i < maxCachedUpperTemplates+5; i++ {
		sz := int64(8+i) << 20
		p := filepath.Join(dir, upperTemplateName(sz))
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		ts := base.Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	activeSize := int64(8+maxCachedUpperTemplates+4) << 20
	st.evictExcessUpperTemplates(activeSize)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	var hasDefault, hasActive bool
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), upperTemplatePrefix) {
			count++
		}
		if e.Name() == upperTemplateName(st.upperBytes) {
			hasDefault = true
		}
		if e.Name() == upperTemplateName(activeSize) {
			hasActive = true
		}
	}
	if count != maxCachedUpperTemplates {
		t.Fatalf("cached templates = %d, want %d", count, maxCachedUpperTemplates)
	}
	if !hasDefault || !hasActive {
		t.Fatalf("hasDefault=%v hasActive=%v, want both true", hasDefault, hasActive)
	}
}

func TestCheckRestoredDiskSizeMissingFile(t *testing.T) {
	st := newDiskStore(t.TempDir(), nil, 8<<20)
	missing := filepath.Join(t.TempDir(), "missing.ext4")
	if err := st.checkRestoredDiskSize(missing, 8<<20, true, "rootfs upper"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("limited stat error = %v, want ErrNotExist", err)
	}
	if err := st.checkRestoredDiskSize(missing, 8<<20, false, "rootfs upper"); err != nil {
		t.Fatalf("unlimited stat error = %v, want nil", err)
	}
}

func TestNewSparseExt4SizedLRUEviction(t *testing.T) {
	const mib = int64(1 << 20)
	cacheDir := t.TempDir()
	dstDir := t.TempDir()
	st := newDiskStore(cacheDir, nil, 8*mib)

	hotSize := 9 * mib
	coldSize := 10 * mib
	if err := st.newSparseExt4Sized(context.Background(), filepath.Join(dstDir, "seed.ext4"), hotSize); err != nil {
		t.Fatalf("seed hot template: %v", err)
	}
	base := time.Now().Add(-time.Hour)
	for i := range maxCachedUpperTemplates {
		sz := int64(8+i) * mib
		p := filepath.Join(cacheDir, upperTemplateName(sz))
		if sz != hotSize {
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		ts := base.Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}

	// Cache hit on the oldest non-default template refreshes its mtime.
	if err := st.newSparseExt4Sized(context.Background(), filepath.Join(dstDir, "hit.ext4"), hotSize); err != nil {
		t.Fatalf("hit hot template: %v", err)
	}
	// Adding one more size evicts coldSize instead of hotSize.
	newSize := int64(8+maxCachedUpperTemplates) * mib
	if err := st.newSparseExt4Sized(context.Background(), filepath.Join(dstDir, "new.ext4"), newSize); err != nil {
		t.Fatalf("build new template: %v", err)
	}

	if _, err := os.Stat(filepath.Join(cacheDir, upperTemplateName(hotSize))); err != nil {
		t.Fatalf("expected hot template to survive eviction, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, upperTemplateName(coldSize))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected cold template to be evicted, stat err=%v", err)
	}
}

func TestNewSparseExt4SizedConcurrentEviction(t *testing.T) {
	const (
		mib           = int64(1 << 20)
		distinctSizes = maxCachedUpperTemplates + 12
		workers       = 48
	)
	cacheDir := t.TempDir()
	dstDir := t.TempDir()
	st := newDiskStore(cacheDir, nil, 4*mib)

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			sz := int64(5+(i%distinctSizes)) * mib
			dst := filepath.Join(dstDir, fmt.Sprintf("disk-%d.ext4", i))
			if err := st.newSparseExt4Sized(context.Background(), dst, sz); err != nil {
				errs <- fmt.Errorf("worker %d (%d bytes): %w", i, sz, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), upperTemplatePrefix) && !strings.Contains(e.Name(), ".tmp-") {
			count++
		}
	}
	if count > maxCachedUpperTemplates {
		t.Fatalf("cached templates = %d, want <= %d", count, maxCachedUpperTemplates)
	}
}
