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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/fc"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/third_party/kata/agentpb"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/ateworker/actornet"
	"go.ate.dev/substrate/internal/imagecache"
	"go.ate.dev/substrate/internal/localstorage"
	"go.ate.dev/substrate/internal/nodepath"
	"go.ate.dev/substrate/internal/ocispec"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/tarutil"
	"golang.org/x/sys/unix"
)

const (
	// fallbackBlockDiskBytes sizes writable disks when the node filesystem
	// can't be measured.
	fallbackBlockDiskBytes = 8 << 30
	// minNodeDiskBytes is the smallest node-derived size: a node filesystem
	// smaller than this still gets disks of this size.
	minNodeDiskBytes = 8 << 30
	// staleTempAge is how old a template's leftover .tmp-* file must be
	// before startup deletes it, so it never races a format in progress.
	staleTempAge = time.Hour
	// maxBlockDiskBytes is the largest ext4 image formatSparseExt4 can lay
	// out with 4 KiB blocks, rounded down to whole block groups.
	maxBlockDiskBytes     = (0xFFFFFFFF &^ (ext4BlocksPerGroup - 1)) * ext4BlockSize
	etcImageFile          = "etc.erofs"
	etcSnapshotFile       = "rootfs-etc.erofs"
	upperImageFile        = "upper.ext4"
	upperSnapshotFile     = "rootfs-upper.ext4"
	diskImageManifestFile = "diskimage.json"
	ext4FixedUUID         = "00000000-0000-4000-8000-00000000abcd"

	driverMMIOBlock = "mmioblk"
	guestBlkBaseDir = "/run/kata-containers/blk"
)

var ext4MountOpts = []string{"nobarrier", "noatime", "discard"}

type restoreSource struct {
	dir      string
	fidelity ateworkerpb.SnapshotFidelity
	preserve bool
}

type lowerImage struct {
	Key    string `json:"key"`
	Digest string `json:"digest"`
	Path   string `json:"-"`
}

type imageVolumeDisk struct {
	ContainerID string `json:"containerID"`
	VolumeName  string `json:"volumeName"`
	Digest      string `json:"digest"`
	Path        string `json:"-"`
}

type durableVolumeDisk struct {
	name string
	path string
}

type diskImageManifest struct {
	Images       []lowerImage      `json:"images"`
	ImageVolumes []imageVolumeDisk `json:"imageVolumes,omitempty"`
}

type diskStore struct {
	cacheDir   string
	imageStore *imagecache.Store
	upperBytes int64
	podResolv  string
	locks      sync.Map
	// FORK-ONLY(substrate-rl): guards upper template build/copy against eviction (substrate#3602).
	upperCacheMu sync.RWMutex
}

// newDefaultDiskStore sizes each writable disk (rootfs upper and durable-dir
// volumes) at diskBytes, or at the node filesystem holding them when diskBytes
// is 0. diskBytes must have passed validateBlockDiskBytes.
func newDefaultDiskStore(diskBytes int64) *diskStore {
	size, source := resolveBlockDiskBytes(diskBytes, nodepath.BasePath)
	cacheDir := filepath.Join(nodepath.BasePath, "fc-disk-cache")
	slog.Info("Sizing actor writable disks", slog.Int64("bytes", size), slog.String("source", source))
	removeStaleUpperTemplates(cacheDir, size, time.Now())
	return &diskStore{
		cacheDir:   cacheDir,
		upperBytes: size,
		podResolv:  "/etc/resolv.conf",
	}
}

// prewarmUpperTemplate formats the sparse ext4 upper template during worker
// startup so the first cold actor on a fresh node does not pay template build
// latency. Errors are logged and ignored so on-demand creation can retry later.
func (st *diskStore) prewarmUpperTemplate() {
	tmpl := filepath.Join(st.cacheDir, upperTemplateName(st.upperBytes))
	if err := st.buildCachedFile(tmpl, func(tmp string) error {
		return formatSparseExt4(tmp, st.upperBytes)
	}); err != nil {
		slog.Warn("Skipped startup upper ext4 template prewarm", slog.String("path", tmpl), slog.Any("err", err))
	}
}

// validateBlockDiskBytes checks --block-disk-bytes at startup, so a bad value
// stops the worker instead of failing every actor's disk preparation later.
func validateBlockDiskBytes(n int64) error {
	if n < 0 {
		return fmt.Errorf("must not be negative, got %d", n)
	}
	if n == 0 {
		return nil
	}
	if _, err := computeExt4Layout(n); err != nil {
		return fmt.Errorf("%d bytes is not a size the worker can format (up to %d): %w", n, int64(maxBlockDiskBytes), err)
	}
	return nil
}

// resolveBlockDiskBytes returns the writable disk size and where it came
// from: the flag, the node filesystem, or the fallback.
func resolveBlockDiskBytes(flag int64, dir string) (int64, string) {
	if flag > 0 {
		return flag, "flag"
	}
	if n, ok := nodeDiskBytes(dir); ok {
		return n, "node filesystem"
	}
	return fallbackBlockDiskBytes, "fallback"
}

// nodeDiskBytes returns the size of the filesystem holding dir, so an actor's
// writable disks are bounded only by the node, as gVisor and Cloud Hypervisor
// actors writing to host directories are. The size is the filesystem's total,
// with no reserve, so a full node gives the guests I/O errors. The images are
// sparse: until the guest writes, a disk allocates only ext4 metadata, about
// 284 KiB per TiB of size, and snapshot uploads skip the holes.
func nodeDiskBytes(dir string) (int64, bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		slog.Warn("Can't measure the node filesystem; using the fallback disk size",
			slog.String("dir", dir), slog.Int64("bytes", fallbackBlockDiskBytes), slog.Any("err", err))
		return 0, false
	}
	return clampBlockDiskBytes(int64(st.Blocks) * int64(st.Bsize)), true
}

// clampBlockDiskBytes rounds n down to whole MiB, within minNodeDiskBytes and
// the largest image ext4 supports.
func clampBlockDiskBytes(n int64) int64 {
	n = min(n, maxBlockDiskBytes) &^ (1<<20 - 1)
	return max(n, minNodeDiskBytes)
}

// FORK-ONLY(substrate-rl): v4, the root directory is mode 1777.
const upperTemplatePrefix = "upper-template-v4-"

func upperTemplateName(size int64) string {
	return fmt.Sprintf("%s%d.ext4", upperTemplatePrefix, size)
}

// removeStaleUpperTemplates deletes cached upper templates of other sizes,
// left by an earlier version or a different node disk, and template temp
// files older than staleTempAge. An actor copying a template keeps its open
// file, and buildCachedFile rebuilds a missing template on demand.
func removeStaleUpperTemplates(cacheDir string, size int64, now time.Time) {
	keep := upperTemplateName(size)
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "upper-template-") || name == keep {
			continue
		}
		if strings.Contains(name, ".tmp-") {
			info, err := e.Info()
			if err != nil || now.Sub(info.ModTime()) < staleTempAge {
				continue
			}
		}
		if err := os.Remove(filepath.Join(cacheDir, name)); err == nil {
			slog.Info("Removed a stale disk template", slog.String("file", name))
		}
	}
}

func newDiskStore(cacheDir string, imageStore *imagecache.Store, upperBytes int64) *diskStore {
	return &diskStore{
		cacheDir:   cacheDir,
		imageStore: imageStore,
		upperBytes: upperBytes,
		podResolv:  "/etc/resolv.conf",
	}
}

func guestDiskPath(n int) string {
	name := ""
	for n++; n > 0; n = (n - 1) / 26 {
		name = string(rune('a'+(n-1)%26)) + name
	}
	return "/dev/vd" + name
}

// stageSnapshotDisk copies src via reflink/sparse copy so restore retries
// (including coldBootActorRetrying and Unavailable RPC retries) never lose
// source disks from from.dir and guest writes never mutate shared cache inodes.
func stageSnapshotDisk(ctx context.Context, src, dst string) error {
	if _, err := os.Stat(src); err != nil {
		return err
	}
	return copyReflinkOrSparse(ctx, src, dst)
}

func copyReflinkOrSparse(ctx context.Context, srcPath, dstPath string) error {
	s, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer s.Close()
	d, err := os.OpenFile(dstPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := unix.IoctlFileClone(int(d.Fd()), int(s.Fd())); err == nil {
		return d.Close()
	}
	_ = d.Close()
	return fc.CopySparseFile(ctx, srcPath, dstPath)
}

type actorDisks struct {
	etc               string
	images            []lowerImage
	imageOf           []int
	imgVols           []imageVolumeDisk
	durables          []durableVolumeDisk
	upper             string
	containerNames    []string
	workDirName       string
	providerExtraDirs map[string][]string
}

func (st *diskStore) lockPath(p string) func() {
	mu, _ := st.locks.LoadOrStore(p, &sync.Mutex{})
	m := mu.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

func (st *diskStore) buildCachedFile(p string, build func(tmp string) error) error {
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	defer st.lockPath(p)()
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), filepath.Base(p)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_ = f.Close()
	defer os.Remove(tmp)
	if err := build(tmp); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (st *diskStore) prepareActorDisks(
	ctx context.Context,
	actorDirs *ateworkerpb.ActorDirs,
	containers []*ateworkerpb.Container,
	from *restoreSource,
) (*actorDisks, error) {
	return st.prepareActorDisksWithLimit(ctx, actorDirs, containers, 0, from)
}

// FORK-ONLY(substrate-rl): per-actor local storage limit (substrate#3602).
func (st *diskStore) prepareActorDisksWithLimit(
	ctx context.Context,
	actorDirs *ateworkerpb.ActorDirs,
	containers []*ateworkerpb.Container,
	ephemeralStorageBytes int64,
	from *restoreSource,
) (*actorDisks, error) {
	if hasCsiVolumes(containers) {
		return nil, apierror.Unimplemented("ateworker-firecracker does not support CSI volumes")
	}
	plan, err := planActorDisks(ephemeralStorageBytes, containers)
	if err != nil {
		return nil, err
	}
	upperBase := rootfsUpperDir(actorDirs)
	if err := resetPrivateDir(upperBase, "rootfs upper dir"); err != nil {
		return nil, err
	}
	// Fresh workdir name on ROOTFS restore avoids overlayfs rejecting a dirty volatile workdir.
	workDirName := "work"
	if from != nil && includesRootfs(from.fidelity) {
		workDirName = fmt.Sprintf("work-%x", time.Now().UnixNano())
	}
	out := &actorDisks{
		etc:         filepath.Join(upperBase, etcImageFile),
		upper:       filepath.Join(upperBase, upperImageFile),
		workDirName: workDirName,
	}
	if err := st.prepareLowerAndVolumeDisks(ctx, out, actorDirs, containers, from); err != nil {
		return nil, err
	}
	if err := st.stageEtcDisk(ctx, out.etc, from); err != nil {
		return nil, err
	}
	if err := st.prepareDurableDisks(ctx, out, actorDirs, containers, plan, from); err != nil {
		return nil, err
	}
	if err := st.prepareUpperDisk(ctx, out.upper, containers, plan, from); err != nil {
		return nil, err
	}
	return out, nil
}

func (st *diskStore) stageEtcDisk(ctx context.Context, dst string, from *restoreSource) error {
	if from != nil && includesMemory(from.fidelity) {
		return stageSnapshotDisk(ctx, filepath.Join(from.dir, etcSnapshotFile), dst)
	}
	return st.buildEtcImage(dst)
}

// buildEtcImage writes only shared network config and base mountpoint dirs.
// Per-container ExtraDirs are baked into each container's rootfs VMDK so etc.erofs
// never shadows image symlinks like /var/run -> /run.
func (st *diskStore) buildEtcImage(dst string) error {
	podResolv, err := os.ReadFile(st.podResolv)
	if err != nil {
		return fmt.Errorf("reading worker pod resolv.conf: %w", err)
	}
	files := map[string]imagecache.EROFSFile{
		"etc/resolv.conf": {Data: actornet.SandboxResolvConf(actornet.ActorVethGateway, podResolv), Mode: 0o644},
		"etc/hosts":       {Data: actornet.SandboxHosts(ocispec.Hostname, actornet.ActorVethIP), Mode: 0o644},
		"proc":            {Mode: os.ModeDir | 0o755},
		"sys":             {Mode: os.ModeDir | 0o755},
		"dev":             {Mode: os.ModeDir | 0o755},
	}
	return imagecache.WriteSingleDirEROFS(dst, files)
}

func (st *diskStore) prepareLowerAndVolumeDisks(
	ctx context.Context,
	out *actorDisks,
	actorDirs *ateworkerpb.ActorDirs,
	containers []*ateworkerpb.Container,
	from *restoreSource,
) error {
	byKey := map[string]int{}
	for _, c := range containers {
		cname := c.GetName()
		if !isSafeSnapshotToken(cname) {
			return fmt.Errorf("invalid container name %q", cname)
		}
		out.containerNames = append(out.containerNames, cname)
		bundle := ociBundlePath(actorDirs, cname)
		ospec, err := st.ensureBundleVMDKSpec(ctx, bundle)
		if err != nil {
			return fmt.Errorf("preparing VMDK disk for %q: %w", cname, err)
		}
		img := lowerImage{
			Key:    ospec.VMDK.Key,
			Digest: ospec.VMDK.ManifestDigest,
			Path:   ospec.VMDK.Path,
		}
		idx, ok := byKey[img.Key]
		if !ok {
			idx = len(out.images)
			byKey[img.Key] = idx
			out.images = append(out.images, img)
		}
		out.imageOf = append(out.imageOf, idx)

		// Provider-backed EROFS images bypass EnsureVMDK, so record ExtraDirs
		// to create any missing volume mount targets or WORKDIR inside the
		// guest overlayfs before starting the container.
		if strings.HasSuffix(img.Path, ".erofs") && len(ospec.ExtraDirs) > 0 {
			extraDirs, err := normalizeProviderExtraDirs(ospec.ExtraDirs)
			if err != nil {
				return fmt.Errorf("normalizing extra dirs for %q: %w", cname, err)
			}
			if len(extraDirs) > 0 {
				if out.providerExtraDirs == nil {
					out.providerExtraDirs = map[string][]string{}
				}
				out.providerExtraDirs[cname] = extraDirs
			}
		}

		cid := ocispec.GuestContainerID(cname)
		for _, vm := range c.GetImageVolumeMounts() {
			iv := findImageVolumeVMDK(ospec, vm.GetName())
			if iv == nil {
				return fmt.Errorf("image volume %q for %q has no VMDK spec", vm.GetName(), cname)
			}
			out.imgVols = append(out.imgVols, imageVolumeDisk{
				ContainerID: cid,
				VolumeName:  vm.GetName(),
				Digest:      iv.ManifestDigest,
				Path:        iv.Path,
			})
		}
	}
	if from != nil && includesMemory(from.fidelity) {
		return verifyDiskImages(from.dir, out.images, out.imgVols)
	}
	return nil
}

func (st *diskStore) ensureBundleVMDKSpec(ctx context.Context, bundle string) (*imagecache.OverlaySpec, error) {
	ospec, err := imagecache.ReadSpec(bundle)
	if err != nil {
		return nil, err
	}
	if ospec == nil {
		return nil, fmt.Errorf("bundle %q has no overlay spec", bundle)
	}
	if hasAllVMDKs(ospec) {
		return ospec, nil
	}
	return st.buildMissingBundleVMDKs(ctx, bundle)
}

func (st *diskStore) buildMissingBundleVMDKs(ctx context.Context, bundle string) (*imagecache.OverlaySpec, error) {
	if st.imageStore == nil {
		return nil, fmt.Errorf("bundle %q is missing VMDK metadata and no image store is configured", bundle)
	}
	ospec, err := st.imageStore.EnsureBundleVMDK(ctx, bundle)
	if err != nil {
		return nil, err
	}
	if ospec == nil || ospec.VMDK == nil {
		return nil, fmt.Errorf("bundle %q produced no VMDK spec", bundle)
	}
	return ospec, nil
}

func hasAllVMDKs(ospec *imagecache.OverlaySpec) bool {
	if ospec.VMDK == nil || ospec.VMDK.Path == "" {
		return false
	}
	for _, iv := range ospec.ImageVolumes {
		if iv.VMDK == nil || iv.VMDK.Path == "" {
			return false
		}
	}
	return true
}

func findImageVolumeVMDK(ospec *imagecache.OverlaySpec, name string) *imagecache.VMDKSpec {
	for _, iv := range ospec.ImageVolumes {
		if iv.Name == name {
			return iv.VMDK
		}
	}
	return nil
}

func (st *diskStore) prepareDurableDisks(
	ctx context.Context,
	out *actorDisks,
	actorDirs *ateworkerpb.ActorDirs,
	containers []*ateworkerpb.Container,
	plan localstorage.DiskPlan,
	from *restoreSource,
) error {
	upperBase := rootfsUpperDir(actorDirs)
	for _, vol := range durableVolumeNames(containers) {
		if !isSafeSnapshotToken(vol) {
			return fmt.Errorf("invalid durable volume name %q", vol)
		}
		dst := filepath.Join(upperBase, "durable-"+vol+".ext4")
		sizeBytes, limited := st.resolveDiskSize(plan.DurableBytes[vol])
		if err := st.stageDurableDisk(ctx, dst, vol, sizeBytes, limited, from); err != nil {
			return fmt.Errorf("preparing durable volume %q: %w", vol, err)
		}
		out.durables = append(out.durables, durableVolumeDisk{name: vol, path: dst})
	}
	return nil
}

func (st *diskStore) stageDurableDisk(ctx context.Context, dst, vol string, sizeBytes int64, limited bool, from *restoreSource) error {
	if from == nil {
		return st.newSparseExt4Sized(ctx, dst, sizeBytes)
	}
	ext4Snap, err := durableExt4SnapshotFile(vol)
	if err != nil {
		return err
	}
	ext4Path := filepath.Join(from.dir, ext4Snap)
	if _, err := os.Stat(ext4Path); err == nil {
		if err := st.checkRestoredDiskSize(ext4Path, sizeBytes, limited, "durable-dir "+vol); err != nil {
			return err
		}
		return stageSnapshotDisk(ctx, ext4Path, dst)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Fallback for legacy CHV ROOTFS/VOLUMES snapshots carrying per-volume tar archives.
	tarSnap, err := durableTarSnapshotFile(vol)
	if err != nil {
		return err
	}
	tarPath := filepath.Join(from.dir, tarSnap)
	if _, err := os.Stat(tarPath); errors.Is(err, fs.ErrNotExist) {
		return st.newSparseExt4Sized(ctx, dst, sizeBytes)
	}
	stageDir, err := os.MkdirTemp(filepath.Dir(dst), ".legacy-durable-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stageDir) }()
	if err := tarutil.Extract(tarPath, stageDir); err != nil {
		return err
	}
	return st.buildExt4FromDir(ctx, dst, stageDir, sizeBytes)
}

func (st *diskStore) prepareUpperDisk(
	ctx context.Context,
	dst string,
	containers []*ateworkerpb.Container,
	plan localstorage.DiskPlan,
	from *restoreSource,
) error {
	sizeBytes, limited := st.resolveDiskSize(plan.UpperBytes)
	if from == nil || !includesRootfs(from.fidelity) {
		return st.newSparseExt4Sized(ctx, dst, sizeBytes)
	}
	snapPath := filepath.Join(from.dir, upperSnapshotFile)
	if _, err := os.Stat(snapPath); err == nil {
		if err := st.checkRestoredDiskSize(snapPath, sizeBytes, limited, "rootfs upper"); err != nil {
			return err
		}
		return stageSnapshotDisk(ctx, snapPath, dst)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Fallback for legacy CHV ROOTFS snapshots carrying rootfs-upper-<container>.tar files.
	return st.stageLegacyTarUppers(ctx, dst, containers, from.dir, sizeBytes)
}

func (st *diskStore) stageLegacyTarUppers(
	ctx context.Context,
	dst string,
	containers []*ateworkerpb.Container,
	snapshotDir string,
	sizeBytes int64,
) error {
	stageDir, err := os.MkdirTemp(filepath.Dir(dst), ".legacy-upper-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stageDir) }()

	foundAny := false
	for _, c := range containers {
		found, err := extractLegacyUpperTar(stageDir, snapshotDir, c.GetName())
		if err != nil {
			return err
		}
		foundAny = foundAny || found
	}
	if !foundAny {
		return apierror.FailedPrecondition("snapshot in %q has neither %s nor legacy rootfs-upper-*.tar files", snapshotDir, upperSnapshotFile)
	}
	return st.buildExt4FromDir(ctx, dst, stageDir, sizeBytes)
}

func extractLegacyUpperTar(stageDir, snapshotDir, cname string) (bool, error) {
	tarName, err := rootfsUpperTarSnapshotFile(cname)
	if err != nil {
		return false, err
	}
	tarPath := filepath.Join(snapshotDir, tarName)
	if _, err := os.Stat(tarPath); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	upperDir := filepath.Join(stageDir, cname, "upper")
	workDir := filepath.Join(stageDir, cname, "work")
	if err := os.MkdirAll(upperDir, 0o755); err != nil {
		return false, err
	}
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return false, err
	}
	if err := tarutil.Extract(tarPath, upperDir); err != nil {
		return false, fmt.Errorf("extracting legacy rootfs upper %q: %w", tarName, err)
	}
	return true, nil
}

func (st *diskStore) buildExt4FromDir(ctx context.Context, dst, srcDir string, sizeBytes int64) error {
	if sizeBytes <= 0 {
		sizeBytes = st.upperBytes
	}
	mkfs, err := findBinary("mkfs.ext4", "/sbin/mkfs.ext4", "/usr/sbin/mkfs.ext4")
	if err != nil {
		return fmt.Errorf("populating ext4 from legacy tar requires mkfs.ext4: %w", err)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_ = f.Close()
	if err := os.Truncate(dst, sizeBytes); err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, mkfs, "-F", "-q", "-O", "^has_journal", "-U", ext4FixedUUID, "-d", srcDir, dst).CombinedOutput()
	if err != nil {
		return fmt.Errorf("mkfs.ext4 -d %s: %w: %s", srcDir, err, out)
	}
	return nil
}

func findBinary(name string, fallbacks ...string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	for _, p := range fallbacks {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("required binary %q not found", name)
}

func (d *actorDisks) fcDrives() []fc.Drive {
	drives := []fc.Drive{
		{ID: "etc", PathOnHost: d.etc, ReadOnly: true, IOEngine: fc.IOEngineSync},
	}
	for i, img := range d.images {
		imgFmt := fc.ImageFormatVmdk
		if strings.HasSuffix(img.Path, ".erofs") {
			imgFmt = ""
		}
		drives = append(drives, fc.Drive{
			ID:          fmt.Sprintf("lower%d", i),
			PathOnHost:  img.Path,
			ReadOnly:    true,
			IOEngine:    fc.IOEngineSync,
			ImageFormat: imgFmt,
		})
	}
	for i, iv := range d.imgVols {
		imgFmt := fc.ImageFormatVmdk
		if strings.HasSuffix(iv.Path, ".erofs") {
			imgFmt = ""
		}
		drives = append(drives, fc.Drive{
			ID:          fmt.Sprintf("imgvol%d", i),
			PathOnHost:  iv.Path,
			ReadOnly:    true,
			IOEngine:    fc.IOEngineSync,
			ImageFormat: imgFmt,
		})
	}
	for i, dv := range d.durables {
		drives = append(drives, fc.Drive{
			ID:         fmt.Sprintf("durable%d", i),
			PathOnHost: dv.path,
			ReadOnly:   false,
			IOEngine:   fc.IOEngineSync,
			Discard:    true,
		})
	}
	drives = append(drives, fc.Drive{
		ID:         "upper",
		PathOnHost: d.upper,
		ReadOnly:   false,
		IOEngine:   fc.IOEngineSync,
		Discard:    true,
	})
	return drives
}

func (d *actorDisks) driveOverrides() []fc.DriveOverride {
	drives := d.fcDrives()
	out := make([]fc.DriveOverride, len(drives))
	for i, drv := range drives {
		out[i] = fc.DriveOverride{DriveID: drv.ID, PathOnHost: drv.PathOnHost}
	}
	return out
}

func (d *actorDisks) driveIDs() []string {
	drives := d.fcDrives()
	ids := make([]string, len(drives))
	for i, drv := range drives {
		ids[i] = drv.ID
	}
	return ids
}

func (d *actorDisks) guestMounts(hasSystemInfo bool) []*agentpb.Storage {
	var out []*agentpb.Storage
	// guest_image is attached via /pmem (/dev/pmem0), so the first virtio-blk drive is /dev/vda.
	nextDisk := 0
	takeDev := func() string {
		dev := guestDiskPath(nextDisk)
		nextDisk++
		return dev
	}

	etcMount := guestBlkBaseDir + "/etc"
	out = append(out, &agentpb.Storage{
		Driver: driverMMIOBlock, Source: takeDev(), Fstype: "erofs", Options: []string{"ro"}, MountPoint: etcMount,
	})
	for i := range d.images {
		out = append(out, &agentpb.Storage{
			Driver: driverMMIOBlock, Source: takeDev(), Fstype: "erofs", Options: []string{"ro"},
			MountPoint: fmt.Sprintf("%s/image%d", guestBlkBaseDir, i),
		})
	}
	for _, iv := range d.imgVols {
		out = append(out, &agentpb.Storage{
			Driver: driverMMIOBlock, Source: takeDev(), Fstype: "erofs", Options: []string{"ro"},
			MountPoint: kata.GuestSharedVolumeDir(iv.ContainerID, iv.VolumeName),
		})
	}
	for _, dv := range d.durables {
		out = append(out, &agentpb.Storage{
			Driver: driverMMIOBlock, Source: takeDev(), Fstype: "ext4", Options: slices.Clone(ext4MountOpts),
			MountPoint: path.Join(ocispec.GuestSharedDir, ocispec.ShareDurable, dv.name),
		})
	}
	if hasSystemInfo {
		out = append(out, &agentpb.Storage{
			Driver: "ephemeral", Source: "tmpfs", Fstype: "tmpfs",
			MountPoint: path.Join(ocispec.GuestSharedDir, ocispec.ShareSystemInfo),
		})
	}

	upperMount := guestBlkBaseDir + "/upper"
	out = append(out, &agentpb.Storage{
		Driver: driverMMIOBlock, Source: takeDev(), Fstype: "ext4", Options: slices.Clone(ext4MountOpts),
		MountPoint: upperMount,
	})

	workDir := d.workDirName
	if workDir == "" {
		workDir = "work"
	}
	for i, cname := range d.containerNames {
		cid := ocispec.GuestContainerID(cname)
		ctrBase := upperMount + "/" + cname
		upperPath := ctrBase + "/upper"
		workPath := ctrBase + "/" + workDir
		out = append(out, &agentpb.Storage{
			Driver: "overlayfs", Source: "overlay", Fstype: "overlay",
			DriverOptions: []string{
				"io.katacontainers.volume.overlayfs.create_directory=" + ctrBase,
				"io.katacontainers.volume.overlayfs.create_directory=" + upperPath,
				"io.katacontainers.volume.overlayfs.create_directory=" + workPath,
			},
			Options: []string{
				fmt.Sprintf("lowerdir=%s:%s/image%d", etcMount, guestBlkBaseDir, d.imageOf[i]),
				"upperdir=" + upperPath,
				"workdir=" + workPath,
				"index=off",
				"volatile",
			},
			MountPoint: kata.GuestSharedRootfs(cid),
		})
	}
	return out
}

func (d *actorDisks) capture(ctx context.Context, checkpointDir string, fidelity ateworkerpb.SnapshotFidelity) ([]string, error) {
	durableFiles, err := d.captureDurables(ctx, checkpointDir)
	if err != nil {
		return nil, err
	}
	if includesRootfs(fidelity) {
		if err := linkOrCopyDisk(ctx, d.upper, filepath.Join(checkpointDir, upperSnapshotFile)); err != nil {
			return nil, fmt.Errorf("capturing writable upper disk: %w", err)
		}
	}
	if includesMemory(fidelity) {
		if err := d.captureMemoryMetadata(ctx, checkpointDir); err != nil {
			return nil, err
		}
	}
	return durableFiles, nil
}

func (d *actorDisks) captureDurables(ctx context.Context, checkpointDir string) ([]string, error) {
	var durableFiles []string
	for _, dv := range d.durables {
		name, err := durableExt4SnapshotFile(dv.name)
		if err != nil {
			return nil, err
		}
		if err := linkOrCopyDisk(ctx, dv.path, filepath.Join(checkpointDir, name)); err != nil {
			return nil, fmt.Errorf("capturing durable volume %q: %w", dv.name, err)
		}
		durableFiles = append(durableFiles, name)
	}
	return durableFiles, nil
}

func (d *actorDisks) captureMemoryMetadata(ctx context.Context, checkpointDir string) error {
	if err := linkOrCopyDisk(ctx, d.etc, filepath.Join(checkpointDir, etcSnapshotFile)); err != nil {
		return fmt.Errorf("capturing etc disk: %w", err)
	}
	return writeDiskImageManifest(checkpointDir, d.images, d.imgVols)
}

func linkOrCopyDisk(ctx context.Context, src, dst string) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	return copyReflinkOrSparse(ctx, src, dst)
}

func durableExt4SnapshotFile(volumeName string) (string, error) {
	return snapshotTokenFile("durable-dir-", volumeName, ".ext4", "durable-dir volume")
}

func durableTarSnapshotFile(volumeName string) (string, error) {
	return snapshotTokenFile("durable-dir-", volumeName, ".tar", "durable-dir volume")
}

func rootfsUpperTarSnapshotFile(containerName string) (string, error) {
	return snapshotTokenFile("rootfs-upper-", containerName, ".tar", "container")
}

func snapshotTokenFile(prefix, token, ext, kind string) (string, error) {
	if !isSafeSnapshotToken(token) {
		return "", fmt.Errorf("invalid %s name %q", kind, token)
	}
	return prefix + token + ext, nil
}

func isSafeSnapshotToken(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.Contains(s, "/") && filepath.IsLocal(s)
}

func hasCsiVolumes(containers []*ateworkerpb.Container) bool {
	return slices.ContainsFunc(containers, func(c *ateworkerpb.Container) bool {
		return len(c.GetExternalVolumeMounts()) > 0
	})
}

func hasDurableVolumes(containers []*ateworkerpb.Container) bool {
	return slices.ContainsFunc(containers, func(c *ateworkerpb.Container) bool {
		return len(c.GetDurableDirVolumeMounts()) > 0
	})
}

func durableVolumeNames(containers []*ateworkerpb.Container) []string {
	var names []string
	for _, c := range containers {
		for _, m := range c.GetDurableDirVolumeMounts() {
			names = append(names, m.GetName())
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func writeDiskImageManifest(checkpointDir string, images []lowerImage, imgVols []imageVolumeDisk) error {
	b, err := json.MarshalIndent(diskImageManifest{Images: images, ImageVolumes: imgVols}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(checkpointDir, diskImageManifestFile), b, 0o600)
}

func verifyDiskImages(checkpointDir string, images []lowerImage, imgVols []imageVolumeDisk) error {
	b, err := os.ReadFile(filepath.Join(checkpointDir, diskImageManifestFile))
	if err != nil {
		return apierror.FailedPrecondition("checkpoint has no %s: %v", diskImageManifestFile, err)
	}
	var m diskImageManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("reading %s: %w", diskImageManifestFile, err)
	}
	if len(m.Images) != len(images) {
		return apierror.FailedPrecondition("checkpoint has %d image disks, actor has %d", len(m.Images), len(images))
	}
	for i := range images {
		if m.Images[i].Digest != images[i].Digest {
			return apierror.FailedPrecondition("image disk %d digest %s does not match checkpoint %s", i, images[i].Digest, m.Images[i].Digest)
		}
	}
	if len(m.ImageVolumes) != len(imgVols) {
		return apierror.FailedPrecondition("checkpoint has %d image volumes, actor has %d", len(m.ImageVolumes), len(imgVols))
	}
	for i := range imgVols {
		if m.ImageVolumes[i].Digest != imgVols[i].Digest {
			return apierror.FailedPrecondition("image volume %q digest %s does not match checkpoint %s", imgVols[i].VolumeName, imgVols[i].Digest, m.ImageVolumes[i].Digest)
		}
	}
	return nil
}

// drivePaths returns the host files of the actor's drives.
func (d *actorDisks) drivePaths() []string {
	var out []string
	for _, drv := range d.fcDrives() {
		out = append(out, drv.PathOnHost)
	}
	return out
}

func normalizeProviderExtraDirs(extraDirs []string) ([]string, error) {
	var out []string
	for _, raw := range extraDirs {
		if raw == "" || strings.ContainsRune(raw, '\x00') || !strings.HasPrefix(raw, "/") {
			return nil, fmt.Errorf("invalid extra dir %q", raw)
		}
		clean := path.Clean(raw)
		if clean == "/" {
			continue
		}
		out = append(out, clean)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// providerExtraDirsScript creates missing ExtraDirs inside a container's
// mounted overlayfs rootfs while confining symlink resolution to that rootfs,
// so existing lower symlinks (such as /var/run -> /run) are followed inside
// the container rather than shadowed in upperdir or followed into the guest OS.
const providerExtraDirsScript = `root="$1"
shift
umask 022
mkdir_in_root() {
  target="$1"
  hops=0
  while :; do
    cur="$root"
    rel="${target#/}"
    restarted=0
    while [ -n "$rel" ]; do
      case "$rel" in
        */*) seg="${rel%%/*}"; rel="${rel#*/}" ;;
        *)   seg="$rel"; rel="" ;;
      esac
      if [ -z "$seg" ] || [ "$seg" = "." ]; then
        continue
      fi
      if [ "$seg" = ".." ]; then
        if [ "$cur" != "$root" ]; then
          cur="${cur%/*}"
        fi
        continue
      fi
      next="$cur/$seg"
      if [ -L "$next" ]; then
        hops=$((hops + 1))
        if [ "$hops" -gt 40 ]; then
          echo "too many symlinks resolving $target" >&2
          exit 1
        fi
        link="$(readlink "$next")"
        case "$link" in
          /*) prefix="$link" ;;
          *)  prefix="${cur#"$root"}/$link" ;;
        esac
        if [ -n "$rel" ]; then
          target="$prefix/$rel"
        else
          target="$prefix"
        fi
        restarted=1
        break
      elif [ ! -e "$next" ]; then
        mkdir "$next"
      elif [ ! -d "$next" ]; then
        echo "extra dir component $next is not a directory" >&2
        exit 1
      fi
      cur="$next"
    done
    if [ "$restarted" -eq 0 ]; then
      break
    fi
  done
}
for d in "$@"; do
  mkdir_in_root "$d"
done`

func ensureProviderExtraDirs(ctx context.Context, ac guestContainerRunner, cid string, extraDirs []string) error {
	if len(extraDirs) == 0 {
		return nil
	}
	return runGuestOverlayHelper(ctx, ac, guestOverlayHelperSpec{
		role: "extra-dirs",
		cid:  nextGuestHelperCID("extra-dirs"),
		args: append([]string{"/bin/sh", "-euc", providerExtraDirsScript, "--", "/mnt/rootfs"}, extraDirs...),
		extraMounts: []*agentpb.Mount{
			{Destination: "/mnt/rootfs", Type: "bind", Source: kata.GuestSharedRootfs(cid), Options: []string{"rbind", "rw"}},
		},
		capabilities: []string{"CAP_DAC_OVERRIDE"},
		timeout:      sysInfoHelperTimeout,
	})
}
