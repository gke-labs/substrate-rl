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
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/fc"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/imagecache"
	"go.ate.dev/substrate/internal/ocispec"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/tarutil"
	"google.golang.org/grpc/codes"
)

func TestGuestDiskPath(t *testing.T) {
	cases := map[int]string{
		0:  "/dev/vda",
		1:  "/dev/vdb",
		25: "/dev/vdz",
		26: "/dev/vdaa",
		27: "/dev/vdab",
	}
	for n, want := range cases {
		if got := guestDiskPath(n); got != want {
			t.Errorf("guestDiskPath(%d) = %q, want %q", n, got, want)
		}
	}
}

func makeTestActorDirs(t *testing.T) *ateworkerpb.ActorDirs {
	t.Helper()
	root := t.TempDir()
	dirs := &ateworkerpb.ActorDirs{
		RootDir:                   root,
		OciBundleDir:              filepath.Join(root, "bundles"),
		CheckpointDir:             filepath.Join(root, "checkpoint"),
		RestoreDir:                filepath.Join(root, "restore"),
		ExternalVolumeMountsDir:   filepath.Join(root, "external"),
		DurableDirVolumeMountsDir: filepath.Join(root, "durable"),
		SystemInfoVolumeRootsDir:  filepath.Join(root, "sysinfo"),
		SandboxAssetsDir:          filepath.Join(root, "assets"),
	}
	for _, d := range []string{
		dirs.OciBundleDir, dirs.CheckpointDir, dirs.RestoreDir,
		dirs.ExternalVolumeMountsDir, dirs.DurableDirVolumeMountsDir,
		dirs.SystemInfoVolumeRootsDir, dirs.SandboxAssetsDir,
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dirs
}

func writeFakeBundleSpec(t *testing.T, actorDirs *ateworkerpb.ActorDirs, containerName string, spec *imagecache.OverlaySpec) {
	t.Helper()
	bundle := ociBundlePath(actorDirs, containerName)
	if err := os.MkdirAll(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := imagecache.WriteSpec(bundle, spec); err != nil {
		t.Fatal(err)
	}
}

func newTestDiskStore(t *testing.T) *diskStore {
	t.Helper()
	resolv := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(resolv, []byte("nameserver 10.96.0.10\nsearch default.svc.cluster.local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := newDiskStore(filepath.Join(t.TempDir(), "cache"), nil, 4<<20)
	st.podResolv = resolv
	return st
}

func TestPrepareActorDisksVMDKAndGuestMounts(t *testing.T) {
	st := newTestDiskStore(t)
	dirs := makeTestActorDirs(t)

	vmdkA := &imagecache.VMDKSpec{
		Key:            "img-shared",
		Path:           filepath.Join(t.TempDir(), "image.vmdk"),
		ManifestDigest: "sha256:aaaa",
	}
	vmdkVol := &imagecache.VMDKSpec{
		Key:            "vol-models",
		Path:           filepath.Join(t.TempDir(), "vol.vmdk"),
		ManifestDigest: "sha256:bbbb",
	}
	writeFakeBundleSpec(t, dirs, "app", &imagecache.OverlaySpec{
		StoreLayers: []string{"/cache/layers/l1"},
		ExtraDirs:   []string{"/workspace", "/var/run/ate/identity"},
		VMDK:        vmdkA,
		ImageVolumes: []imagecache.ImageVolumeOverlay{{
			Name:        "models",
			StoreLayers: []string{"/cache/layers/v1"},
			VMDK:        vmdkVol,
		}},
	})
	writeFakeBundleSpec(t, dirs, "sidecar", &imagecache.OverlaySpec{
		StoreLayers: []string{"/cache/layers/l1"},
		VMDK:        vmdkA,
	})

	containers := []*ateworkerpb.Container{
		{
			Name:                   "app",
			ImageVolumeMounts:      []*ateworkerpb.VolumeMount{{Name: "models", MountPath: "/models"}},
			DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{{Name: "data", MountPath: "/data"}},
			SystemInfoVolumeMounts: []*ateworkerpb.VolumeMount{{Name: "identity", MountPath: "/var/run/ate/identity"}},
		},
		{
			Name: "sidecar",
		},
	}

	disks, err := st.prepareActorDisks(context.Background(), dirs, containers, nil)
	if err != nil {
		t.Fatalf("prepareActorDisks: %v", err)
	}

	// Shared lower image key deduplicates across containers.
	if len(disks.images) != 1 || !slices.Equal(disks.imageOf, []int{0, 0}) {
		t.Fatalf("expected 1 deduplicated lower image, got images=%+v imageOf=%v", disks.images, disks.imageOf)
	}

	// Verify etc.erofs starts with EROFS superblock magic and does not carry container ExtraDirs.
	etcBytes, err := os.ReadFile(disks.etc)
	if err != nil {
		t.Fatalf("reading etc.erofs: %v", err)
	}
	if len(etcBytes) < 1028 || binary.LittleEndian.Uint32(etcBytes[1024:1028]) != 0xe0f5e1e2 {
		t.Fatalf("etc.erofs missing EROFS magic")
	}
	if strings.Contains(string(etcBytes), "workspace") || strings.Contains(string(etcBytes), "identity") {
		t.Errorf("etc.erofs must not contain container ExtraDirs (which would shadow rootfs symlinks)")
	}

	drives := disks.fcDrives()
	wantIDs := []string{"etc", "lower0", "imgvol0", "durable0", "upper"}
	if gotIDs := disks.driveIDs(); !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("driveIDs = %v, want %v", gotIDs, wantIDs)
	}
	if drives[0].ImageFormat != "" || !drives[0].ReadOnly || drives[0].IOEngine != fc.IOEngineSync {
		t.Errorf("unexpected etc drive: %+v", drives[0])
	}
	if drives[1].ImageFormat != fc.ImageFormatVmdk || !drives[1].ReadOnly || drives[1].IOEngine != fc.IOEngineSync {
		t.Errorf("unexpected lower0 drive: %+v", drives[1])
	}
	if drives[2].ImageFormat != fc.ImageFormatVmdk || !drives[2].ReadOnly {
		t.Errorf("unexpected imgvol0 drive: %+v", drives[2])
	}
	if drives[3].ReadOnly || !drives[3].Discard || drives[4].ReadOnly || !drives[4].Discard {
		t.Errorf("expected RW discard on durable/upper: %+v %+v", drives[3], drives[4])
	}

	overrides := disks.driveOverrides()
	if len(overrides) != len(drives) || overrides[1].DriveID != "lower0" || overrides[1].PathOnHost != vmdkA.Path {
		t.Errorf("unexpected driveOverrides: %+v", overrides)
	}

	// Verify /dev/vda is etc (guest_image is /dev/pmem0) and single shared upper.ext4 backs both overlays.
	mounts := disks.guestMounts(true)
	if mounts[0].Source != "/dev/vda" || mounts[0].Fstype != "erofs" || mounts[0].MountPoint != guestBlkBaseDir+"/etc" {
		t.Errorf("mounts[0] = %+v, want /dev/vda etc erofs", mounts[0])
	}
	if mounts[1].Source != "/dev/vdb" || mounts[1].MountPoint != guestBlkBaseDir+"/image0" {
		t.Errorf("mounts[1] = %+v, want /dev/vdb image0", mounts[1])
	}
	if mounts[2].Source != "/dev/vdc" || mounts[2].MountPoint != kata.GuestSharedVolumeDir(ocispec.GuestContainerID("app"), "models") {
		t.Errorf("mounts[2] = %+v, want /dev/vdc imgvol0", mounts[2])
	}
	if mounts[3].Source != "/dev/vdd" || mounts[3].Fstype != "ext4" {
		t.Errorf("mounts[3] = %+v, want /dev/vdd durable0 ext4", mounts[3])
	}
	if mounts[4].Driver != "ephemeral" || mounts[4].Fstype != "tmpfs" {
		t.Errorf("mounts[4] = %+v, want system-info tmpfs", mounts[4])
	}
	if mounts[5].Source != "/dev/vde" || mounts[5].MountPoint != guestBlkBaseDir+"/upper" {
		t.Errorf("mounts[5] = %+v, want /dev/vde shared upper", mounts[5])
	}
	if mounts[6].Driver != "overlayfs" || !slices.Contains(mounts[6].Options, "upperdir="+guestBlkBaseDir+"/upper/app/upper") {
		t.Errorf("mounts[6] = %+v", mounts[6])
	}
	if mounts[7].Driver != "overlayfs" || !slices.Contains(mounts[7].Options, "upperdir="+guestBlkBaseDir+"/upper/sidecar/upper") {
		t.Errorf("mounts[7] = %+v", mounts[7])
	}
}

func TestPrepareActorDisksCSIReturnsUnimplemented(t *testing.T) {
	st := newTestDiskStore(t)
	dirs := makeTestActorDirs(t)
	containers := []*ateworkerpb.Container{{
		Name:                 "app",
		ExternalVolumeMounts: []*ateworkerpb.VolumeMount{{Name: "pvc", MountPath: "/pvc"}},
	}}
	_, err := st.prepareActorDisks(context.Background(), dirs, containers, nil)
	if apierror.Code(err) != codes.Unimplemented {
		t.Fatalf("expected Unimplemented for CSI volumes, got %v", err)
	}
}

func TestCaptureAndRestoreMemoryDisksAndDigestVerification(t *testing.T) {
	st := newTestDiskStore(t)
	dirs := makeTestActorDirs(t)
	vmdk := &imagecache.VMDKSpec{Key: "k1", Path: "/vmdk/k1/image.vmdk", ManifestDigest: "sha256:1111"}
	writeFakeBundleSpec(t, dirs, "app", &imagecache.OverlaySpec{StoreLayers: []string{"/l1"}, VMDK: vmdk})

	containers := []*ateworkerpb.Container{{
		Name:                   "app",
		DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{{Name: "work", MountPath: "/work"}},
	}}
	disks, err := st.prepareActorDisks(context.Background(), dirs, containers, nil)
	if err != nil {
		t.Fatalf("prepareActorDisks: %v", err)
	}

	durableFiles, err := disks.capture(context.Background(), dirs.CheckpointDir, ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if !slices.Equal(durableFiles, []string{"durable-dir-work.ext4"}) {
		t.Fatalf("durableFiles = %v", durableFiles)
	}
	for _, f := range []string{"durable-dir-work.ext4", upperSnapshotFile, etcSnapshotFile, diskImageManifestFile} {
		if _, err := os.Stat(filepath.Join(dirs.CheckpointDir, f)); err != nil {
			t.Errorf("missing captured file %s: %v", f, err)
		}
	}

	// Restore with preserve=true succeeds and leaves checkpoint files intact.
	restored, err := st.prepareActorDisks(context.Background(), dirs, containers, &restoreSource{
		dir:      dirs.CheckpointDir,
		fidelity: ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
		preserve: true,
	})
	if err != nil {
		t.Fatalf("prepareActorDisks restore MEMORY: %v", err)
	}
	if !strings.HasPrefix(restored.workDirName, "work-") {
		t.Errorf("expected fresh workDirName on restore, got %q", restored.workDirName)
	}
	if _, err := os.Stat(filepath.Join(dirs.CheckpointDir, upperSnapshotFile)); err != nil {
		t.Errorf("preserve=true removed checkpoint upper: %v", err)
	}

	// Digest mismatch fails with FailedPrecondition before staging etc.erofs.
	vmdkChanged := &imagecache.VMDKSpec{Key: "k1", Path: "/vmdk/k1/image.vmdk", ManifestDigest: "sha256:2222"}
	writeFakeBundleSpec(t, dirs, "app", &imagecache.OverlaySpec{StoreLayers: []string{"/l1"}, VMDK: vmdkChanged})
	_, err = st.prepareActorDisks(context.Background(), dirs, containers, &restoreSource{
		dir:      dirs.CheckpointDir,
		fidelity: ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
		preserve: false,
	})
	if apierror.Code(err) != codes.FailedPrecondition {
		t.Fatalf("expected FailedPrecondition on digest mismatch, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(rootfsUpperDir(dirs), etcImageFile)); !os.IsNotExist(statErr) {
		t.Errorf("etc.erofs should not be staged when verifyDiskImages fails, stat err = %v", statErr)
	}
	// Source snapshot files in CheckpointDir must remain intact for retries even with preserve=false.
	for _, f := range []string{"durable-dir-work.ext4", upperSnapshotFile, etcSnapshotFile} {
		if _, statErr := os.Stat(filepath.Join(dirs.CheckpointDir, f)); statErr != nil {
			t.Errorf("source snapshot file %s was removed from restoreDir: %v", f, statErr)
		}
	}
}

func TestStageSnapshotDiskPreservesSourceAcrossRetries(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.ext4")
	link := filepath.Join(dir, "cached-link.ext4")
	dst := filepath.Join(dir, "dst.ext4")

	if err := os.WriteFile(src, []byte("original-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(src, link); err != nil {
		t.Fatal(err)
	}

	if err := stageSnapshotDisk(context.Background(), src, dst); err != nil {
		t.Fatalf("stageSnapshotDisk hardlinked: %v", err)
	}
	if err := os.WriteFile(dst, []byte("mutated-data!"), 0o600); err != nil {
		t.Fatal(err)
	}
	gotLink, err := os.ReadFile(link)
	if err != nil || string(gotLink) != "original-data" {
		t.Fatalf("hard-linked cache entry was mutated: got %q, err=%v", gotLink, err)
	}

	// Single-link source must ALSO be copied (not renamed) so failed restore retries keep their data.
	single := filepath.Join(dir, "single.ext4")
	dstCopy := filepath.Join(dir, "dst-copy.ext4")
	if err := os.WriteFile(single, []byte("durable-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := stageSnapshotDisk(context.Background(), single, dstCopy); err != nil {
		t.Fatalf("stageSnapshotDisk single-link: %v", err)
	}
	// Simulate cleanupFailedActivation deleting the staged copy; retry must still read single.
	if err := os.Remove(dstCopy); err != nil {
		t.Fatal(err)
	}
	dstRetry := filepath.Join(dir, "dst-retry.ext4")
	if err := stageSnapshotDisk(context.Background(), single, dstRetry); err != nil {
		t.Fatalf("stageSnapshotDisk retry: %v", err)
	}
	gotRetry, err := os.ReadFile(dstRetry)
	if err != nil || string(gotRetry) != "durable-data" {
		t.Fatalf("retry copy = %q (err=%v), want durable-data", gotRetry, err)
	}
}

func TestPrepareDurableDisksRejectsUnsafeVolumeName(t *testing.T) {
	st := newTestDiskStore(t)
	dirs := makeTestActorDirs(t)
	vmdk := &imagecache.VMDKSpec{Key: "k1", Path: "/vmdk/k1/image.vmdk", ManifestDigest: "sha256:1111"}
	writeFakeBundleSpec(t, dirs, "app", &imagecache.OverlaySpec{StoreLayers: []string{"/l1"}, VMDK: vmdk})

	for _, badVol := range []string{"../escape", "a/b", "", "."} {
		containers := []*ateworkerpb.Container{{
			Name:                   "app",
			DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{{Name: badVol, MountPath: "/data"}},
		}}
		if _, err := st.prepareActorDisks(context.Background(), dirs, containers, nil); err == nil {
			t.Errorf("prepareActorDisks accepted unsafe durable volume name %q", badVol)
		}
	}
}

func TestPrepareActorDisksLegacyTarFallback(t *testing.T) {
	if _, err := findBinary("mkfs.ext4", "/sbin/mkfs.ext4", "/usr/sbin/mkfs.ext4"); err != nil {
		t.Skip("mkfs.ext4 not installed on test host")
	}
	st := newTestDiskStore(t)
	dirs := makeTestActorDirs(t)
	vmdk := &imagecache.VMDKSpec{Key: "k1", Path: "/vmdk/k1/image.vmdk", ManifestDigest: "sha256:1111"}
	writeFakeBundleSpec(t, dirs, "app", &imagecache.OverlaySpec{StoreLayers: []string{"/l1"}, VMDK: vmdk})

	// Build legacy CHV tarballs in restoreDir.
	upperSrc := t.TempDir()
	if err := os.WriteFile(filepath.Join(upperSrc, "marker.txt"), []byte("from-chv-upper"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tarutil.Create(context.Background(), filepath.Join(dirs.RestoreDir, "rootfs-upper-app.tar"), upperSrc); err != nil {
		t.Fatal(err)
	}
	durableSrc := t.TempDir()
	if err := os.WriteFile(filepath.Join(durableSrc, "state.txt"), []byte("from-chv-durable"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tarutil.Create(context.Background(), filepath.Join(dirs.RestoreDir, "durable-dir-data.tar"), durableSrc); err != nil {
		t.Fatal(err)
	}

	containers := []*ateworkerpb.Container{{
		Name:                   "app",
		DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{{Name: "data", MountPath: "/data"}},
	}}
	disks, err := st.prepareActorDisks(context.Background(), dirs, containers, &restoreSource{
		dir:      dirs.RestoreDir,
		fidelity: ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS,
		preserve: true,
	})
	if err != nil {
		t.Fatalf("prepareActorDisks legacy tar fallback: %v", err)
	}
	if e2fsck, err := findBinary("e2fsck", "/sbin/e2fsck", "/usr/sbin/e2fsck"); err == nil {
		for _, img := range []string{disks.upper, disks.durables[0].path} {
			if out, err := exec.Command(e2fsck, "-f", "-n", img).CombinedOutput(); err != nil {
				t.Fatalf("e2fsck %s failed: %v\n%s", img, err, out)
			}
		}
	}
	// Legacy durable tar extraction must use a temp dir and leave DurableDirVolumeMountsDir empty.
	entries, err := os.ReadDir(dirs.DurableDirVolumeMountsDir)
	if err != nil || len(entries) != 0 {
		t.Errorf("expected DurableDirVolumeMountsDir untouched, got entries=%v err=%v", entries, err)
	}
}

func TestEnsureBundleVMDKSpecAndVerifyDiskImages(t *testing.T) {
	st := newTestDiskStore(t)
	dirs := makeTestActorDirs(t)

	// Missing overlay spec fails.
	if _, err := st.ensureBundleVMDKSpec(context.Background(), ociBundlePath(dirs, "missing")); err == nil {
		t.Error("expected error when bundle has no overlay spec")
	}

	// Overlay spec missing VMDK with nil imageStore fails.
	writeFakeBundleSpec(t, dirs, "novmdk", &imagecache.OverlaySpec{StoreLayers: []string{"/l1"}})
	if _, err := st.ensureBundleVMDKSpec(context.Background(), ociBundlePath(dirs, "novmdk")); err == nil {
		t.Error("expected error when VMDK missing and imageStore is nil")
	}

	// Overlay spec with image volume missing VMDK fails.
	writeFakeBundleSpec(t, dirs, "novolvmdk", &imagecache.OverlaySpec{
		StoreLayers:  []string{"/l1"},
		VMDK:         &imagecache.VMDKSpec{Key: "k", Path: "/p"},
		ImageVolumes: []imagecache.ImageVolumeOverlay{{Name: "v", StoreLayers: []string{"/vl1"}}},
	})
	if _, err := st.ensureBundleVMDKSpec(context.Background(), ociBundlePath(dirs, "novolvmdk")); err == nil {
		t.Error("expected error when image volume VMDK missing")
	}

	// Missing rootfs upper tarball on ROOTFS restore returns FailedPrecondition.
	if err := st.stageLegacyTarUppers(context.Background(), filepath.Join(t.TempDir(), "u.ext4"),
		[]*ateworkerpb.Container{{Name: "app"}}, t.TempDir(), st.upperBytes); apierror.Code(err) != codes.FailedPrecondition {
		t.Errorf("expected FailedPrecondition for missing legacy tars, got %v", err)
	}

	// verifyDiskImages mismatch paths.
	ckpt := t.TempDir()
	imgs := []lowerImage{{Key: "k1", Digest: "sha256:aaa"}}
	vols := []imageVolumeDisk{{ContainerID: "c1", VolumeName: "v1", Digest: "sha256:bbb"}}
	if err := verifyDiskImages(ckpt, imgs, vols); apierror.Code(err) != codes.FailedPrecondition {
		t.Errorf("missing manifest expected FailedPrecondition, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(ckpt, diskImageManifestFile), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyDiskImages(ckpt, imgs, vols); err == nil {
		t.Error("corrupt manifest expected error")
	}
	if err := writeDiskImageManifest(ckpt, imgs, vols); err != nil {
		t.Fatal(err)
	}
	if err := verifyDiskImages(ckpt, nil, vols); apierror.Code(err) != codes.FailedPrecondition {
		t.Errorf("image count mismatch expected FailedPrecondition, got %v", err)
	}
	if err := verifyDiskImages(ckpt, imgs, nil); apierror.Code(err) != codes.FailedPrecondition {
		t.Errorf("volume count mismatch expected FailedPrecondition, got %v", err)
	}
	if err := verifyDiskImages(ckpt, imgs, []imageVolumeDisk{{ContainerID: "c1", VolumeName: "v1", Digest: "sha256:ccc"}}); apierror.Code(err) != codes.FailedPrecondition {
		t.Errorf("volume digest mismatch expected FailedPrecondition, got %v", err)
	}
	if err := verifyDiskImages(ckpt, imgs, vols); err != nil {
		t.Errorf("exact verifyDiskImages failed: %v", err)
	}
}

func TestProviderExtraDirsRecordingAndCreation(t *testing.T) {
	st := newTestDiskStore(t)
	dirs := makeTestActorDirs(t)

	writeFakeBundleSpec(t, dirs, "erofs-ctr", &imagecache.OverlaySpec{
		ExtraDirs: []string{"/workspace", "/var/run/ate/identity", "/workspace", "/"},
		VMDK: &imagecache.VMDKSpec{
			Key:            "erofs-k",
			Path:           "/var/lib/ate/nydus-erofs/test.erofs",
			ManifestDigest: "sha256:1111",
		},
	})
	writeFakeBundleSpec(t, dirs, "vmdk-ctr", &imagecache.OverlaySpec{
		ExtraDirs: []string{"/workspace"},
		VMDK: &imagecache.VMDKSpec{
			Key:            "vmdk-k",
			Path:           "/cache/vmdk/k/image.vmdk",
			ManifestDigest: "sha256:2222",
		},
	})
	disks, err := st.prepareActorDisks(context.Background(), dirs, []*ateworkerpb.Container{
		{Name: "erofs-ctr"},
		{Name: "vmdk-ctr"},
	}, nil)
	if err != nil {
		t.Fatalf("prepareActorDisks: %v", err)
	}
	if want := []string{"/var/run/ate/identity", "/workspace"}; !slices.Equal(disks.providerExtraDirs["erofs-ctr"], want) {
		t.Fatalf("providerExtraDirs[erofs-ctr] = %v, want %v", disks.providerExtraDirs["erofs-ctr"], want)
	}
	if len(disks.providerExtraDirs["vmdk-ctr"]) != 0 {
		t.Fatalf("providerExtraDirs[vmdk-ctr] = %v, want empty for VMDK", disks.providerExtraDirs["vmdk-ctr"])
	}

	// Verify helper container mounts GuestSharedRootfs(cid) and invokes the script.
	agent := &fakeSysInfoAgent{}
	if err := ensureProviderExtraDirs(context.Background(), agent, "ctr-erofs-ctr", disks.providerExtraDirs["erofs-ctr"]); err != nil {
		t.Fatalf("ensureProviderExtraDirs: %v", err)
	}
	if agent.lastHelper == nil {
		t.Fatal("expected helper CreateContainer call")
	}
	wantSrc := kata.GuestSharedRootfs("ctr-erofs-ctr")
	foundMount := false
	for _, m := range agent.lastHelper.OCI.Mounts {
		if m.Destination == "/mnt/rootfs" && m.Source == wantSrc {
			foundMount = true
			break
		}
	}
	if !foundMount {
		t.Fatalf("helper mounts missing %s -> /mnt/rootfs: %+v", wantSrc, agent.lastHelper.OCI.Mounts)
	}
	caps := agent.lastHelper.OCI.Process.GetCapabilities()
	if !slices.Contains(caps.GetEffective(), "CAP_DAC_OVERRIDE") || !slices.Contains(caps.GetPermitted(), "CAP_DAC_OVERRIDE") {
		t.Fatalf("extra-dirs helper must grant CAP_DAC_OVERRIDE for non-root/0555 parents, got %+v", caps)
	}

	// Execute providerExtraDirsScript directly against a temp rootfs with symlinks,
	// parent escapes, existing dirs, and a non-directory conflict.
	rootfs := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rootfs, "var"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/run", filepath.Join(rootfs, "var", "run")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../../../etc", filepath.Join(rootfs, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootfs, "blocker"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmdArgs := append([]string{"-euc", providerExtraDirsScript, "--", rootfs},
		"/workspace/app", "/var/run/ate/identity", "/escape/sub")
	if out, err := exec.Command("/bin/sh", cmdArgs...).CombinedOutput(); err != nil {
		t.Fatalf("providerExtraDirsScript failed: %v: %s", err, out)
	}
	for _, wantDir := range []string{
		filepath.Join(rootfs, "workspace", "app"),
		filepath.Join(rootfs, "run", "ate", "identity"),
		filepath.Join(rootfs, "etc", "sub"),
	} {
		info, err := os.Stat(wantDir)
		if err != nil || !info.IsDir() {
			t.Errorf("expected directory %s: info=%v err=%v", wantDir, info, err)
		}
	}
	// /var/run must remain a symlink to /run (not shadowed).
	if target, err := os.Readlink(filepath.Join(rootfs, "var", "run")); err != nil || target != "/run" {
		t.Errorf("var/run symlink changed: target=%q err=%v", target, err)
	}
	// Non-directory component must fail clearly.
	badArgs := []string{"-euc", providerExtraDirsScript, "--", rootfs, "/blocker/sub"}
	if out, err := exec.Command("/bin/sh", badArgs...).CombinedOutput(); err == nil {
		t.Errorf("expected failure for non-dir component /blocker/sub, got success: %s", out)
	}
}
