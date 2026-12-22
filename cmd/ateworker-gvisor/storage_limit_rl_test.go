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
	applyErr error
	calls    []quotaCall
	released []string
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
	f.released = append(f.released, actorUID)
	return nil
}

func testGVisorActorDirs(t *testing.T) *ateworkerpb.ActorDirs {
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

func TestGVisorApplyStorageLimit(t *testing.T) {
	const mib = int64(1 << 20)

	t.Run("no limits is a no-op", func(t *testing.T) {
		fq := &fakeStorageQuota{}
		svc := &AteWorkerService{storageQuota: fq}
		limits, err := svc.applyStorageLimit("a1", testGVisorActorDirs(t), []*ateworkerpb.Container{{Name: "app"}}, 0)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if limits != nil || len(fq.calls) != 0 {
			t.Fatalf("got limits=%v calls=%+v, want nil/0", limits, fq.calls)
		}
	})

	t.Run("pooled mode applies one host project quota and sets durableDir ceiling", func(t *testing.T) {
		fq := &fakeStorageQuota{}
		svc := &AteWorkerService{storageQuota: fq}
		dirs := testGVisorActorDirs(t)
		ctrs := []*ateworkerpb.Container{{
			Name: "app",
			DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{
				{Name: "data", MountPath: "/data"},
			},
		}}
		limits, err := svc.applyStorageLimit("a1", dirs, ctrs, 64*mib)
		if err != nil {
			t.Fatalf("applyStorageLimit: %v", err)
		}
		if len(fq.calls) != 1 {
			t.Fatalf("calls = %+v, want 1", fq.calls)
		}
		wantDirs := []string{dirs.GetOciBundleDir(), dirs.GetDurableDirVolumeMountsDir()}
		if fq.calls[0].slot != "all" || fq.calls[0].limitBytes != 64*mib || !reflect.DeepEqual(fq.calls[0].dirs, wantDirs) {
			t.Fatalf("call = %+v, want slot=all 64MiB %v", fq.calls[0], wantDirs)
		}
		if limits["data"] != 64*mib {
			t.Fatalf("durableLimits = %v, want data=64MiB", limits)
		}
	})

	t.Run("durableDir-only size limit works natively without host project quota", func(t *testing.T) {
		fq := &fakeStorageQuota{applyErr: localstorage.ErrProjectQuotaUnsupported}
		svc := &AteWorkerService{storageQuota: fq}
		dirs := testGVisorActorDirs(t)
		ctrs := []*ateworkerpb.Container{{
			Name: "app",
			DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{
				{Name: "data", MountPath: "/data", SizeLimitBytes: 32 * mib},
			},
		}}
		limits, err := svc.applyStorageLimit("a1", dirs, ctrs, 0)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(fq.calls) != 0 {
			t.Fatalf("expected 0 host quota calls, got %+v", fq.calls)
		}
		if limits["data"] != 32*mib {
			t.Fatalf("durableLimits = %v, want data=32MiB", limits)
		}
	})

	t.Run("split mode caps durables via tmpfs and rootfs upper via host quota", func(t *testing.T) {
		fq := &fakeStorageQuota{}
		svc := &AteWorkerService{storageQuota: fq}
		dirs := testGVisorActorDirs(t)
		ctrs := []*ateworkerpb.Container{{
			Name: "app",
			DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{
				{Name: "data", MountPath: "/data", SizeLimitBytes: 40 * mib},
			},
		}}
		limits, err := svc.applyStorageLimit("a1", dirs, ctrs, 64*mib)
		if err != nil {
			t.Fatalf("applyStorageLimit: %v", err)
		}
		if limits["data"] != 40*mib {
			t.Fatalf("durableLimits = %v, want data=40MiB", limits)
		}
		if len(fq.calls) != 1 || fq.calls[0].slot != "upper" || fq.calls[0].limitBytes != 24*mib {
			t.Fatalf("calls = %+v, want 1 upper call at 24MiB", fq.calls)
		}
	})

	t.Run("actor-wide limit on unsupported filesystem fails closed with FailedPrecondition", func(t *testing.T) {
		fq := &fakeStorageQuota{applyErr: localstorage.ErrProjectQuotaUnsupported}
		svc := &AteWorkerService{storageQuota: fq}
		_, err := svc.applyStorageLimit("a1", testGVisorActorDirs(t), []*ateworkerpb.Container{{Name: "app"}}, 32*mib)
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
