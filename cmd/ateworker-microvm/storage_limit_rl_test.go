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
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/localstorage"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"google.golang.org/grpc/codes"
)

type quotaCall struct {
	actorUID   string
	slot       string
	dirs       []string
	limitBytes int64
}

type fakeStorageQuota struct {
	applyErr  error
	onRelease func(actorUID string)
	calls     []quotaCall
	released  []string
}

func (f *fakeStorageQuota) ApplyDirectoryQuota(actorUID, slot string, dirs []string, limitBytes int64) error {
	f.calls = append(f.calls, quotaCall{
		actorUID:   actorUID,
		slot:       slot,
		dirs:       append([]string(nil), dirs...),
		limitBytes: limitBytes,
	})
	return f.applyErr
}

func (f *fakeStorageQuota) ReleaseActor(actorUID string) error {
	if f.onRelease != nil {
		f.onRelease(actorUID)
	}
	f.released = append(f.released, actorUID)
	return nil
}

func testActorDirs(t *testing.T) *ateworkerpb.ActorDirs {
	t.Helper()
	root := t.TempDir()
	return &ateworkerpb.ActorDirs{
		RootDir:                   root,
		OciBundleDir:              filepath.Join(root, "bundles"),
		CheckpointDir:             filepath.Join(root, "checkpoint"),
		RestoreDir:                filepath.Join(root, "restore"),
		ExternalVolumeMountsDir:   filepath.Join(root, "external"),
		DurableDirVolumeMountsDir: filepath.Join(root, "durable-dir"),
		SystemInfoVolumeRootsDir:  filepath.Join(root, "sysinfo"),
		SandboxAssetsDir:          filepath.Join(root, "assets"),
	}
}

func TestMicroVMApplyStorageLimit(t *testing.T) {
	const mib = int64(1 << 20)

	t.Run("no limits is a no-op", func(t *testing.T) {
		fq := &fakeStorageQuota{}
		svc := &AteWorkerService{storageQuota: fq}
		if err := svc.applyStorageLimit("a1", testActorDirs(t), []*ateworkerpb.Container{{Name: "app"}}, 0); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(fq.calls) != 0 {
			t.Fatalf("expected 0 quota calls, got %+v", fq.calls)
		}
	})

	t.Run("pooled mode tags rootfs upper and durable-dir with one project ID", func(t *testing.T) {
		fq := &fakeStorageQuota{}
		svc := &AteWorkerService{storageQuota: fq}
		dirs := testActorDirs(t)
		ctrs := []*ateworkerpb.Container{{
			Name: "app",
			DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{
				{Name: "data", MountPath: "/data"},
			},
		}}
		if err := svc.applyStorageLimit("a1", dirs, ctrs, 64*mib); err != nil {
			t.Fatalf("applyStorageLimit: %v", err)
		}
		if len(fq.calls) != 1 {
			t.Fatalf("calls = %+v, want 1 pooled call", fq.calls)
		}
		wantDirs := []string{rootfsUpperDir(dirs), dirs.GetDurableDirVolumeMountsDir()}
		if fq.calls[0].slot != "all" || fq.calls[0].limitBytes != 64*mib || !reflect.DeepEqual(fq.calls[0].dirs, wantDirs) {
			t.Fatalf("got call %+v, want slot=all limit=64MiB dirs=%v", fq.calls[0], wantDirs)
		}
	})

	t.Run("split mode tags upper and each durable volume separately", func(t *testing.T) {
		fq := &fakeStorageQuota{}
		svc := &AteWorkerService{storageQuota: fq}
		dirs := testActorDirs(t)
		ctrs := []*ateworkerpb.Container{{
			Name: "app",
			DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{
				{Name: "data", MountPath: "/data", SizeLimitBytes: 40 * mib},
				{Name: "cache", MountPath: "/cache"},
			},
		}}
		if err := svc.applyStorageLimit("a1", dirs, ctrs, 64*mib); err != nil {
			t.Fatalf("applyStorageLimit: %v", err)
		}
		if len(fq.calls) != 3 {
			t.Fatalf("calls = %+v, want 3 calls", fq.calls)
		}
		if fq.calls[0].slot != "upper" || fq.calls[0].limitBytes != 12*mib {
			t.Errorf("upper call = %+v, want slot=upper limit=12MiB", fq.calls[0])
		}
		if fq.calls[1].slot != "durable-cache" || fq.calls[1].limitBytes != 12*mib {
			t.Errorf("cache call = %+v, want slot=durable-cache limit=12MiB", fq.calls[1])
		}
		if fq.calls[2].slot != "durable-data" || fq.calls[2].limitBytes != 40*mib {
			t.Errorf("data call = %+v, want slot=durable-data limit=40MiB", fq.calls[2])
		}
	})

	t.Run("unsupported filesystem fails closed with FailedPrecondition", func(t *testing.T) {
		fq := &fakeStorageQuota{applyErr: localstorage.ErrProjectQuotaUnsupported}
		svc := &AteWorkerService{storageQuota: fq}
		err := svc.applyStorageLimit("a1", testActorDirs(t), []*ateworkerpb.Container{{Name: "app"}}, 32*mib)
		if got := apierror.Code(err); got != codes.FailedPrecondition {
			t.Fatalf("code = %v (err %v), want FailedPrecondition", got, err)
		}
	})

	t.Run("release clears quota state", func(t *testing.T) {
		fq := &fakeStorageQuota{}
		svc := &AteWorkerService{storageQuota: fq}
		svc.releaseStorageLimit(context.Background(), "a1")
		if len(fq.released) != 1 || fq.released[0] != "a1" {
			t.Fatalf("released = %v, want [a1]", fq.released)
		}
	})
}

func TestResetDirKeepingQuotaPreservesParentInode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rootfs-upper")
	if err := os.MkdirAll(filepath.Join(dir, "app", "fs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app", "fs", "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := resetDirKeepingQuota(dir, 0o700); err != nil {
		t.Fatalf("resetDirKeepingQuota: %v", err)
	}
	after, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("resetDirKeepingQuota replaced directory inode instead of keeping it")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected empty dir after reset, got %d entries", len(entries))
	}
}

func TestTeardownActorReleasesQuotaAfterRemovingRootfsUpper(t *testing.T) {
	dirs := testActorDirs(t)
	upper := rootfsUpperDir(dirs)
	if err := os.MkdirAll(upper, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upper, "blob"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	var upperStatErr error
	fq := &fakeStorageQuota{
		onRelease: func(string) {
			_, upperStatErr = os.Stat(upper)
		},
	}
	svc := &AteWorkerService{storageQuota: fq}
	const uid = "test-teardown-quota-order-nonexistent"
	if err := svc.teardownActor(context.Background(), uid, dirs, nil); err != nil {
		t.Fatalf("teardownActor: %v", err)
	}
	if len(fq.released) != 1 || fq.released[0] != uid {
		t.Fatalf("released = %v, want [%s]", fq.released, uid)
	}
	if !errors.Is(upperStatErr, os.ErrNotExist) {
		t.Fatalf("rootfs-upper stat during ReleaseActor = %v, want ErrNotExist", upperStatErr)
	}
}
