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

package imagecache

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"
)

const (
	layerEROFSFileName     = "layer.erofs"
	layerEROFSMetaFileName = "layer.erofs.meta"
	vmdkDirName            = "vmdk"
	vmdkDescriptorName     = "image.vmdk"
	vmdkFSMetaName         = "fsmeta.erofs"
	vmdkMetaFileName       = "meta.json"

	// twoGbMaxExtentSectors matches erofs-utils/lib/vmdk.c (2 GiB / 512).
	twoGbMaxExtentSectors uint64 = 0x80000000 >> 9
)

type layerEROFSMeta struct {
	Version   int    `json:"version"`
	SHA256    string `json:"sha256"`
	Blocks    uint32 `json:"blocks"`
	SizeBytes int64  `json:"sizeBytes"`
}

type vmdkMetaRecord struct {
	Version     int      `json:"version"`
	Spec        VMDKSpec `json:"spec"`
	LayerHexes  []string `json:"layerHexes,omitempty"`
	FSMetaBytes int64    `json:"fsMetaBytes"`
}

type ensuredLayerEROFS struct {
	hex       string
	layerDir  string
	erofsPath string
	sha256Hex string
	blocks    uint32
}

func (s *Store) vmdkRootDir() string {
	return filepath.Join(s.root, vmdkDirName)
}

func (s *Store) vmdkEntryDir(key string) string {
	return filepath.Join(s.vmdkRootDir(), key)
}

// EnsureBundleVMDK ensures VMDK specs are populated on bundlePath's OverlaySpec
// (both container rootfs and image volumes) and persists the updated spec atomically.
func (s *Store) EnsureBundleVMDK(ctx context.Context, bundlePath string) (*OverlaySpec, error) {
	spec, err := ReadSpec(bundlePath)
	if err != nil || spec == nil {
		return spec, err
	}
	updated, err := s.populateOverlayVMDK(ctx, spec)
	if err != nil {
		return nil, err
	}
	if updated {
		if err := WriteSpec(bundlePath, spec); err != nil {
			return nil, err
		}
	}
	return spec, nil
}

func (s *Store) populateOverlayVMDK(ctx context.Context, spec *OverlaySpec) (bool, error) {
	updated := false
	if spec.VMDK == nil {
		if len(spec.StoreLayers) == 0 && len(spec.LowerDirs) > 0 {
			return false, fmt.Errorf("building rootfs VMDK: overlay spec has LowerDirs without StoreLayers")
		}
		vmdk, err := s.EnsureVMDK(ctx, spec.StoreLayers, spec.ExtraDirs)
		if err != nil {
			return false, fmt.Errorf("building rootfs VMDK: %w", err)
		}
		spec.VMDK = vmdk
		updated = true
	}
	for i := range spec.ImageVolumes {
		if spec.ImageVolumes[i].VMDK != nil {
			continue
		}
		if len(spec.ImageVolumes[i].StoreLayers) == 0 && len(spec.ImageVolumes[i].LowerDirs) > 0 {
			return false, fmt.Errorf("building image volume %q VMDK: overlay spec has LowerDirs without StoreLayers", spec.ImageVolumes[i].Name)
		}
		vmdk, err := s.EnsureVMDK(ctx, spec.ImageVolumes[i].StoreLayers, nil)
		if err != nil {
			return false, fmt.Errorf("building image volume %q VMDK: %w", spec.ImageVolumes[i].Name, err)
		}
		spec.ImageVolumes[i].VMDK = vmdk
		updated = true
	}
	return updated, nil
}

// EnsureVMDK builds (or reuses) a cached flattened EROFS VMDK for layerDirs (bottom-first)
// and extraDirs under <cacheRoot>/vmdk/<key>/ with direct-child extents for Firecracker.
func (s *Store) EnsureVMDK(ctx context.Context, layerDirs []string, extraDirs []string) (*VMDKSpec, error) {
	normExtra, err := normalizeExtraDirs(extraDirs)
	if err != nil {
		return nil, err
	}
	layerHexes, uniqueHexes, uniqueDirs := dedupeLayerDirs(layerDirs)
	key := vmdkCacheKey(layerHexes, normExtra)
	if spec, ok := s.cachedVMDKHit(key); ok {
		return spec, nil
	}

	ch := s.vmdkSF.DoChan(key, func() (any, error) {
		if spec, ok := s.cachedVMDKHit(key); ok {
			return spec, nil
		}
		return s.buildVMDK(context.WithoutCancel(ctx), key, layerDirs, layerHexes, uniqueHexes, uniqueDirs, normExtra)
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*VMDKSpec), nil
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for VMDK %s: %w", key[:12], context.Cause(ctx))
	}
}

func dedupeLayerDirs(layerDirs []string) (layerHexes, uniqueHexes, uniqueDirs []string) {
	layerHexes = make([]string, len(layerDirs))
	seen := make(map[string]bool, len(layerDirs))
	for i, d := range layerDirs {
		h := filepath.Base(d)
		layerHexes[i] = h
		if !seen[h] {
			seen[h] = true
			uniqueHexes = append(uniqueHexes, h)
			uniqueDirs = append(uniqueDirs, d)
		}
	}
	return layerHexes, uniqueHexes, uniqueDirs
}

func (s *Store) cachedVMDKHit(key string) (*VMDKSpec, bool) {
	s.hitMu.RLock()
	defer s.hitMu.RUnlock()
	dir := s.vmdkEntryDir(key)
	b, err := os.ReadFile(filepath.Join(dir, vmdkMetaFileName))
	if err != nil {
		return nil, false
	}
	var rec vmdkMetaRecord
	if err := json.Unmarshal(b, &rec); err != nil || rec.Version != 1 {
		return nil, false
	}
	if _, err := os.Stat(rec.Spec.Path); err != nil {
		return nil, false
	}
	now := time.Now()
	_ = os.Chtimes(dir, now, now)
	spec := rec.Spec
	return &spec, true
}

func (s *Store) ensureUniqueLayerEROFS(ctx context.Context, uniqueLayerDirs []string) (map[string]ensuredLayerEROFS, error) {
	ensuredList := make([]ensuredLayerEROFS, len(uniqueLayerDirs))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(layerPullConcurrency)
	for i, ldir := range uniqueLayerDirs {
		g.Go(func() error {
			e, err := s.ensureLayerEROFS(gctx, ldir)
			if err != nil {
				return err
			}
			ensuredList[i] = e
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	out := make(map[string]ensuredLayerEROFS, len(ensuredList))
	for _, e := range ensuredList {
		out[e.hex] = e
	}
	return out, nil
}

func (s *Store) buildVMDK(ctx context.Context, key string, layerDirs, layerHexes, uniqueHexes, uniqueDirs, normExtra []string) (*VMDKSpec, error) {
	if err := os.MkdirAll(s.vmdkRootDir(), 0o755); err != nil {
		return nil, fmt.Errorf("creating vmdk cache dir: %w", err)
	}
	// Pin layers so concurrent GC cannot retire any layer before we link it.
	defer s.pinLayers(uniqueHexes)()

	ensuredByHex, err := s.ensureUniqueLayerEROFS(ctx, uniqueDirs)
	if err != nil {
		return nil, err
	}
	mergedRoot, usedLayers, err := mergeLayersForFSMeta(layerDirs, layerHexes, ensuredByHex, normExtra)
	if err != nil {
		return nil, err
	}
	return s.stageAndPublishVMDK(key, uniqueHexes, mergedRoot, usedLayers)
}

func (s *Store) stageAndPublishVMDK(key string, uniqueHexes []string, mergedRoot *erofsNode, usedLayers []ensuredLayerEROFS) (*VMDKSpec, error) {
	tmpDir, err := os.MkdirTemp(s.vmdkRootDir(), ".tmp-"+key[:12]+"-")
	if err != nil {
		return nil, fmt.Errorf("creating temp vmdk dir: %w", err)
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = RemoveAllWritable(tmpDir)
		}
	}()
	if err := os.Chmod(tmpDir, 0o755); err != nil {
		return nil, err
	}

	finalDir := s.vmdkEntryDir(key)
	spec, err := populateVMDKStageDir(tmpDir, finalDir, key, uniqueHexes, mergedRoot, usedLayers)
	if err != nil {
		return nil, err
	}
	if err := os.Rename(tmpDir, finalDir); err != nil {
		if existing, ok := s.cachedVMDKHit(key); ok {
			return existing, nil
		}
		return nil, fmt.Errorf("publishing vmdk dir %q: %w", finalDir, err)
	}
	cleanupTmp = false
	now := time.Now()
	_ = os.Chtimes(finalDir, now, now)
	return &spec, nil
}

func populateVMDKStageDir(tmpDir, finalDir, key string, uniqueHexes []string, mergedRoot *erofsNode, usedLayers []ensuredLayerEROFS) (VMDKSpec, error) {
	uuid := deterministicUUID("vmdk:" + key)
	fsMetaBlocks, fsMetaHash, err := writeFSMetaFile(filepath.Join(tmpDir, vmdkFSMetaName), mergedRoot, usedLayers, uuid)
	if err != nil {
		return VMDKSpec{}, err
	}
	extents, layerDigests, err := linkVMDKExtents(tmpDir, fsMetaBlocks, usedLayers)
	if err != nil {
		return VMDKSpec{}, err
	}
	descBytes, totalSectors := formatFlatVMDK(uuid, extents)
	if err := os.WriteFile(filepath.Join(tmpDir, vmdkDescriptorName), descBytes, 0o644); err != nil {
		return VMDKSpec{}, fmt.Errorf("writing %s: %w", vmdkDescriptorName, err)
	}

	fsMetaDigest := "sha256:" + fsMetaHash
	spec := VMDKSpec{
		Key:            key,
		Path:           filepath.Join(finalDir, vmdkDescriptorName),
		ManifestDigest: computeVMDKManifestDigest(fsMetaDigest, layerDigests),
		FSMetaDigest:   fsMetaDigest,
		LayerDigests:   layerDigests,
		TotalSectors:   totalSectors,
	}
	if err := writeVMDKMetaFile(filepath.Join(tmpDir, vmdkMetaFileName), vmdkMetaRecord{
		Version:     1,
		Spec:        spec,
		LayerHexes:  uniqueHexes,
		FSMetaBytes: int64(fsMetaBlocks) * erofsBlockSize,
	}); err != nil {
		return VMDKSpec{}, err
	}
	return spec, nil
}

func writeFSMetaFile(dst string, mergedRoot *erofsNode, usedLayers []ensuredLayerEROFS, uuid [16]byte) (uint32, string, error) {
	devices := make([]erofsDevice, len(usedLayers))
	for i, ul := range usedLayers {
		devices[i] = erofsDevice{Tag: ul.hex, Blocks: ul.blocks}
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, "", fmt.Errorf("creating %s: %w", vmdkFSMetaName, err)
	}
	blocks, err := writeEROFS(f, mergedRoot, erofsWriteOptions{devices: devices, uuid: uuid})
	if err != nil {
		f.Close()
		return 0, "", fmt.Errorf("writing %s: %w", vmdkFSMetaName, err)
	}
	sumHex, err := hashFileFromStart(f)
	if closeErr := f.Close(); err == nil && closeErr != nil {
		err = closeErr
	}
	if err != nil {
		return 0, "", fmt.Errorf("hashing %s: %w", vmdkFSMetaName, err)
	}
	return blocks, sumHex, nil
}

func linkVMDKExtents(tmpDir string, fsMetaBlocks uint32, usedLayers []ensuredLayerEROFS) ([]vmdkExtent, []string, error) {
	extents := make([]vmdkExtent, 0, 1+len(usedLayers))
	extents = append(extents, vmdkExtent{
		filename: vmdkFSMetaName,
		sectors:  uint64(fsMetaBlocks) * erofsSectorsPerBlock,
	})
	layerDigests := make([]string, len(usedLayers))
	for i, ul := range usedLayers {
		extName := "layer-" + ul.hex + ".erofs"
		if err := os.Link(ul.erofsPath, filepath.Join(tmpDir, extName)); err != nil {
			return nil, nil, fmt.Errorf("linking layer extent %s: %w", extName, err)
		}
		extents = append(extents, vmdkExtent{
			filename: extName,
			sectors:  uint64(ul.blocks) * erofsSectorsPerBlock,
		})
		layerDigests[i] = "sha256:" + ul.sha256Hex
	}
	return extents, layerDigests, nil
}

func writeVMDKMetaFile(dst string, rec vmdkMetaRecord) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding vmdk metadata: %w", err)
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		return fmt.Errorf("writing vmdk metadata: %w", err)
	}
	return nil
}

type vmdkExtent struct {
	filename string
	sectors  uint64
}

func formatFlatVMDK(uuid [16]byte, extents []vmdkExtent) ([]byte, uint64) {
	cid := binary.LittleEndian.Uint32(uuid[0:4]) ^
		binary.LittleEndian.Uint32(uuid[4:8]) ^
		binary.LittleEndian.Uint32(uuid[8:12]) ^
		binary.LittleEndian.Uint32(uuid[12:16])
	if cid == 0 || cid == 0xffffffff {
		cid = 0xfffffffe
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Disk DescriptorFile\nversion=1\nCID=%08x\nparentCID=ffffffff\ncreateType=\"twoGbMaxExtentFlat\"\n\n# Extent description\n", cid)
	var totalSectors uint64
	for _, ext := range extents {
		rem := ext.sectors
		var off uint64
		for rem > 0 {
			n := min(rem, twoGbMaxExtentSectors)
			fmt.Fprintf(&b, "RDONLY %d FLAT %q %d\n", n, ext.filename, off)
			off += n
			rem -= n
		}
		totalSectors += ext.sectors
	}
	const heads uint64 = 16
	const sectorsPerTrack uint64 = 63
	cylinders := max((totalSectors+heads*sectorsPerTrack-1)/(heads*sectorsPerTrack), 1)
	fmt.Fprintf(&b, "\n# The Disk Data Base\n#DDB\n\nddb.virtualHWVersion = \"4\"\nddb.geometry.cylinders = \"%d\"\nddb.geometry.heads = \"%d\"\nddb.geometry.sectors = \"%d\"\nddb.adapterType = \"ide\"\n",
		cylinders, heads, sectorsPerTrack)
	return []byte(b.String()), totalSectors
}

func computeVMDKManifestDigest(fsMetaDigest string, layerDigests []string) string {
	h := sha256.New()
	fmt.Fprintf(h, "v1\n%s\n", fsMetaDigest)
	for _, d := range layerDigests {
		fmt.Fprintf(h, "%s\n", d)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

const vmdkCacheKeyFormatVersion = "v2"

func writeLenPrefixedString(w io.Writer, s string) {
	var lenBuf [8]byte
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(s)))
	_, _ = w.Write(lenBuf[:])
	_, _ = io.WriteString(w, s)
}

func writeLenPrefixedSlice(w io.Writer, items []string) {
	var countBuf [8]byte
	binary.LittleEndian.PutUint64(countBuf[:], uint64(len(items)))
	_, _ = w.Write(countBuf[:])
	for _, item := range items {
		writeLenPrefixedString(w, item)
	}
}

func vmdkCacheKey(layerHexes, normExtraDirs []string) string {
	h := sha256.New()
	writeLenPrefixedString(h, vmdkCacheKeyFormatVersion)
	writeLenPrefixedSlice(h, layerHexes)
	writeLenPrefixedSlice(h, normExtraDirs)
	return hex.EncodeToString(h.Sum(nil))
}

func normalizeExtraDirs(extraDirs []string) ([]string, error) {
	if len(extraDirs) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(extraDirs))
	out := make([]string, 0, len(extraDirs))
	for _, raw := range extraDirs {
		trimmed := strings.TrimPrefix(raw, "/")
		if trimmed == "" || trimmed == "." {
			continue
		}
		if !filepath.IsLocal(trimmed) {
			return nil, fmt.Errorf("extra dir %q escapes rootfs", raw)
		}
		rel := strings.TrimPrefix(path.Clean("/"+trimmed), "/")
		if rel != "" && !seen[rel] {
			seen[rel] = true
			out = append(out, rel)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (s *Store) ensureLayerEROFS(ctx context.Context, layerDir string) (ensuredLayerEROFS, error) {
	diffHex := filepath.Base(layerDir)
	if e, ok := readCachedLayerEROFS(layerDir, diffHex); ok {
		return e, nil
	}
	v, err, _ := s.erofsLayerSF.Do(layerDir, func() (any, error) {
		if e, ok := readCachedLayerEROFS(layerDir, diffHex); ok {
			return e, nil
		}
		return buildLayerEROFS(layerDir, diffHex)
	})
	if err != nil {
		return ensuredLayerEROFS{}, err
	}
	return v.(ensuredLayerEROFS), nil
}

func readCachedLayerEROFS(layerDir, diffHex string) (ensuredLayerEROFS, bool) {
	erofsPath := filepath.Join(layerDir, layerEROFSFileName)
	fi, err := os.Stat(erofsPath)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 || fi.Size()%erofsBlockSize != 0 {
		return ensuredLayerEROFS{}, false
	}
	metaPath := filepath.Join(layerDir, layerEROFSMetaFileName)
	if m, ok := readLayerEROFSMetaFile(metaPath, fi.Size()); ok {
		return ensuredLayerEROFS{hex: diffHex, layerDir: layerDir, erofsPath: erofsPath, sha256Hex: m.SHA256, blocks: m.Blocks}, true
	}
	return backfillLayerEROFSMeta(layerDir, diffHex, erofsPath, metaPath, fi.Size())
}

func readLayerEROFSMetaFile(metaPath string, wantSize int64) (layerEROFSMeta, bool) {
	b, err := os.ReadFile(metaPath)
	if err != nil {
		return layerEROFSMeta{}, false
	}
	var m layerEROFSMeta
	if json.Unmarshal(b, &m) != nil || m.Version != 1 || m.SizeBytes != wantSize || m.SHA256 == "" || m.Blocks == 0 {
		return layerEROFSMeta{}, false
	}
	return m, true
}

func backfillLayerEROFSMeta(layerDir, diffHex, erofsPath, metaPath string, size int64) (ensuredLayerEROFS, bool) {
	f, err := os.Open(erofsPath)
	if err != nil {
		return ensuredLayerEROFS{}, false
	}
	h, err := hashFileFromStart(f)
	f.Close()
	if err != nil {
		return ensuredLayerEROFS{}, false
	}
	blks := uint32(size / erofsBlockSize)
	_ = writeLayerEROFSMeta(metaPath, layerEROFSMeta{Version: 1, SHA256: h, Blocks: blks, SizeBytes: size})
	return ensuredLayerEROFS{hex: diffHex, layerDir: layerDir, erofsPath: erofsPath, sha256Hex: h, blocks: blks}, true
}

func buildLayerEROFS(layerDir, diffHex string) (ensuredLayerEROFS, error) {
	wh, err := readWhiteouts(layerDir)
	if err != nil {
		return ensuredLayerEROFS{}, err
	}
	rootNode, err := scanLayerFSDir(filepath.Join(layerDir, layerFSDirName), implicitDirSet(wh))
	if err != nil {
		return ensuredLayerEROFS{}, fmt.Errorf("scanning layer %s for EROFS: %w", diffHex, err)
	}
	erofsPath, sumHex, blocks, err := writeLayerEROFSAtomic(layerDir, diffHex, rootNode)
	if err != nil {
		return ensuredLayerEROFS{}, err
	}
	meta := layerEROFSMeta{
		Version:   1,
		SHA256:    sumHex,
		Blocks:    blocks,
		SizeBytes: int64(blocks) * erofsBlockSize,
	}
	if err := writeLayerEROFSMeta(filepath.Join(layerDir, layerEROFSMetaFileName), meta); err != nil {
		slog.Warn("Failed to write layer.erofs.meta", slog.String("diffid", diffHex), slog.Any("err", err))
	}
	return ensuredLayerEROFS{hex: diffHex, layerDir: layerDir, erofsPath: erofsPath, sha256Hex: sumHex, blocks: blocks}, nil
}

func writeLayerEROFSAtomic(layerDir, diffHex string, rootNode *erofsNode) (string, string, uint32, error) {
	tmp, err := os.CreateTemp(layerDir, ".tmp-"+layerEROFSFileName+"-*")
	if err != nil {
		return "", "", 0, fmt.Errorf("creating temp layer.erofs: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	blocks, err := writeEROFS(tmp, rootNode, erofsWriteOptions{
		noInlineRegData: true,
		uuid:            deterministicUUID("layer:" + diffHex),
	})
	if err != nil {
		tmp.Close()
		return "", "", 0, fmt.Errorf("writing layer %s EROFS: %w", diffHex, err)
	}
	sumHex, err := hashFileFromStart(tmp)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if closeErr := tmp.Close(); err == nil && closeErr != nil {
		err = closeErr
	}
	if err != nil {
		return "", "", 0, fmt.Errorf("finalizing layer %s EROFS: %w", diffHex, err)
	}
	erofsPath := filepath.Join(layerDir, layerEROFSFileName)
	if err := os.Rename(tmpName, erofsPath); err != nil {
		return "", "", 0, fmt.Errorf("publishing layer %s EROFS: %w", diffHex, err)
	}
	return erofsPath, sumHex, blocks, nil
}

func implicitDirSet(wh *whiteoutSet) map[string]bool {
	set := make(map[string]bool, len(wh.ImplicitDirs))
	for _, p := range wh.ImplicitDirs {
		if rel, skip, err := validateTarName(p); err == nil && !skip {
			set[rel] = true
		}
	}
	return set
}

func writeLayerEROFSMeta(metaPath string, meta layerEROFSMeta) error {
	b, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(metaPath), ".tmp-"+layerEROFSMetaFileName+"-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, metaPath)
}

type devInoKey struct{ dev, ino uint64 }

type layerScanner struct {
	root        *os.Root
	fsDir       string
	implicitSet map[string]bool
	seenInodes  map[devInoKey]*erofsNode
}

func scanLayerFSDir(fsDir string, implicitSet map[string]bool) (*erofsNode, error) {
	root, err := os.OpenRoot(fsDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	sc := &layerScanner{
		root:        root,
		fsDir:       fsDir,
		implicitSet: implicitSet,
		seenInodes:  make(map[devInoKey]*erofsNode),
	}
	rootNode := newEROFSDir("", erofsStatTypeDir|0o755, 0, 0)
	if err := sc.scanDir("", rootNode); err != nil {
		return nil, err
	}
	return rootNode, nil
}

func (sc *layerScanner) scanDir(rel string, dirNode *erofsNode) error {
	openPath := "."
	if rel != "" {
		openPath = rel
	}
	f, err := sc.root.Open(openPath)
	if err != nil {
		return err
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, de := range entries {
		childRel := de.Name()
		if rel != "" {
			childRel = rel + "/" + de.Name()
		}
		node, include, err := sc.scanEntry(childRel, de.Name())
		if err != nil {
			return err
		}
		if include {
			dirNode.setChild(node)
		}
	}
	return nil
}

func (sc *layerScanner) scanEntry(childRel, name string) (*erofsNode, bool, error) {
	fi, err := sc.root.Lstat(childRel)
	if err != nil {
		return nil, false, err
	}
	// Ignore 0:0 overlayfs whiteout char devices materialized by FinalizeLayer.
	if fi.Mode()&os.ModeDevice != 0 {
		return nil, false, nil
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, false, fmt.Errorf("missing Stat_t for %q", childRel)
	}
	absPath := filepath.Join(sc.fsDir, childRel)
	xattrs, err := readDeterministicXattrs(absPath)
	if err != nil {
		return nil, false, fmt.Errorf("reading xattrs on %q: %w", childRel, err)
	}
	node := &erofsNode{
		name:   name,
		mode:   goModeToEROFSMode(fi.Mode()),
		uid:    st.Uid,
		gid:    st.Gid,
		xattrs: xattrs,
	}
	return sc.populateScannedNode(node, childRel, absPath, fi, st)
}

func (sc *layerScanner) populateScannedNode(node *erofsNode, childRel, absPath string, fi os.FileInfo, st *syscall.Stat_t) (*erofsNode, bool, error) {
	switch {
	case fi.IsDir():
		return sc.scanDirNode(node, childRel, fi)
	case fi.Mode()&os.ModeSymlink != 0:
		target, err := sc.root.Readlink(childRel)
		if err != nil {
			return nil, false, fmt.Errorf("readlink %q: %w", childRel, err)
		}
		node.symlink, node.size = target, uint64(len(target))
	case fi.Mode().IsRegular():
		node.size, node.hostPath = uint64(fi.Size()), absPath
		setNodeMtime(node, fi.ModTime())
		sc.linkHardlinkInode(node, st)
	default:
		setNodeMtime(node, fi.ModTime())
	}
	return node, true, nil
}

func (sc *layerScanner) scanDirNode(node *erofsNode, childRel string, fi os.FileInfo) (*erofsNode, bool, error) {
	node.childMap = make(map[string]*erofsNode)
	if sc.implicitSet[childRel] {
		node.mode, node.uid, node.gid = erofsStatTypeDir|0o755, 0, 0
	} else {
		setNodeMtime(node, fi.ModTime())
	}
	if err := sc.scanDir(childRel, node); err != nil {
		return nil, false, err
	}
	if sc.implicitSet[childRel] && len(node.children) == 0 {
		return nil, false, nil
	}
	return node, true, nil
}

func (sc *layerScanner) linkHardlinkInode(node *erofsNode, st *syscall.Stat_t) {
	if st.Nlink <= 1 {
		return
	}
	dk := devInoKey{dev: uint64(st.Dev), ino: st.Ino}
	if primary, exists := sc.seenInodes[dk]; exists {
		node.hardLinkPrimary = primary
	} else {
		sc.seenInodes[dk] = node
	}
}

func setNodeMtime(n *erofsNode, t time.Time) {
	if sec := t.Unix(); sec > 0 {
		n.mtime = uint64(sec)
		n.mtimeNs = uint32(t.Nanosecond())
	}
}

func mergeLayersForFSMeta(
	layerDirs []string,
	layerHexes []string,
	ensuredByHex map[string]ensuredLayerEROFS,
	normExtra []string,
) (*erofsNode, []ensuredLayerEROFS, error) {
	root := newEROFSDir("", erofsStatTypeDir|0o755, 0, 0)
	tempIDByHex, layerByTempID := assignTempLayerIDs(layerHexes, ensuredByHex)

	for i, layerDir := range layerDirs {
		h := layerHexes[i]
		if err := applyOneLayerToFSMeta(root, layerDir, ensuredByHex[h].erofsPath, tempIDByHex[h]); err != nil {
			return nil, nil, err
		}
	}
	for _, d := range normExtra {
		if err := root.ensureExtraDir(d); err != nil {
			return nil, nil, err
		}
	}

	usedTempIDs := repairHardlinksAndCollectDevices(root)
	usedLayers, remap := compactUsedLayers(layerByTempID, usedTempIDs)
	remapChunkDevices(root, remap)
	return root, usedLayers, nil
}

func assignTempLayerIDs(layerHexes []string, ensuredByHex map[string]ensuredLayerEROFS) (map[string]uint16, []ensuredLayerEROFS) {
	tempIDByHex := make(map[string]uint16, len(ensuredByHex))
	layerByTempID := make([]ensuredLayerEROFS, 0, len(ensuredByHex))
	for _, h := range layerHexes {
		if _, ok := tempIDByHex[h]; !ok {
			layerByTempID = append(layerByTempID, ensuredByHex[h])
			tempIDByHex[h] = uint16(len(layerByTempID))
		}
	}
	return tempIDByHex, layerByTempID
}

func compactUsedLayers(layerByTempID []ensuredLayerEROFS, usedTempIDs map[uint16]bool) ([]ensuredLayerEROFS, map[uint16]uint16) {
	usedLayers := make([]ensuredLayerEROFS, 0, len(usedTempIDs))
	remap := make(map[uint16]uint16, len(usedTempIDs))
	for idx, ens := range layerByTempID {
		tempID := uint16(idx + 1)
		if usedTempIDs[tempID] {
			usedLayers = append(usedLayers, ens)
			remap[tempID] = uint16(len(usedLayers))
		}
	}
	return usedLayers, remap
}

func applyOneLayerToFSMeta(root *erofsNode, layerDir, erofsPath string, tempDevID uint16) error {
	wh, err := readWhiteouts(layerDir)
	if err != nil {
		return err
	}
	applyLayerWhiteouts(root, wh)

	entries, err := readLayerEROFSEntries(erofsPath)
	if err != nil {
		return err
	}
	applyLayerEntries(root, entries, implicitDirSet(wh), tempDevID)
	return nil
}

func readLayerEROFSEntries(erofsPath string) ([]erofsReadEntry, error) {
	f, err := os.Open(erofsPath)
	if err != nil {
		return nil, fmt.Errorf("opening %q: %w", erofsPath, err)
	}
	defer f.Close()
	img, err := openEROFS(f)
	if err != nil {
		return nil, fmt.Errorf("parsing %q: %w", erofsPath, err)
	}
	entries, err := img.walkAll()
	if err != nil {
		return nil, fmt.Errorf("walking %q: %w", erofsPath, err)
	}
	return entries, nil
}

func applyLayerWhiteouts(root *erofsNode, wh *whiteoutSet) {
	applyOpaques(root, wh.Opaques)
	applyDeletedPaths(root, wh.Whiteouts)
}

func applyOpaques(root *erofsNode, opaques []string) {
	for _, opq := range opaques {
		rel, skip, err := validateTarName(opq)
		if err != nil || skip {
			continue
		}
		if existing, _, _ := root.lookup(rel); existing != nil && existing.isDir() {
			existing.clearChildren()
		}
	}
}

func applyDeletedPaths(root *erofsNode, whiteouts []string) {
	for _, del := range whiteouts {
		rel, skip, err := validateTarName(del)
		if err != nil || skip {
			continue
		}
		if _, parent, base := root.lookup(rel); parent != nil {
			parent.removeChild(base)
		}
	}
}

func applyLayerEntries(root *erofsNode, entries []erofsReadEntry, implicitSet map[string]bool, tempDevID uint16) {
	layerHardlinks := make(map[uint64]*erofsNode)
	for _, ent := range entries {
		if ent.path == "" {
			continue
		}
		parentDir, base := path.Dir(ent.path), path.Base(ent.path)
		parent := root
		if parentDir != "." && parentDir != "/" {
			parent = root.ensureDirPath(parentDir)
		}
		if ent.inode.mode&erofsStatTypeMask == erofsStatTypeDir {
			overlayDirEntry(parent, base, ent, implicitSet[ent.path])
		} else {
			overlayNonDirEntry(parent, base, ent, tempDevID, layerHardlinks)
		}
	}
}

func overlayDirEntry(parent *erofsNode, base string, ent erofsReadEntry, implicit bool) {
	if existing, ok := parent.childMap[base]; ok && existing.isDir() {
		if !implicit {
			existing.mode, existing.uid, existing.gid = ent.inode.mode, ent.inode.uid, ent.inode.gid
			existing.mtime, existing.mtimeNs = ent.inode.mtime, ent.inode.mtimeNs
			existing.xattrs = cloneXattrs(ent.inode.xattrs)
		}
		return
	}
	dir := newEROFSDir(base, ent.inode.mode, ent.inode.uid, ent.inode.gid)
	dir.mtime, dir.mtimeNs = ent.inode.mtime, ent.inode.mtimeNs
	dir.xattrs = cloneXattrs(ent.inode.xattrs)
	parent.setChild(dir)
}

func overlayNonDirEntry(parent *erofsNode, base string, ent erofsReadEntry, tempDevID uint16, layerHardlinks map[uint64]*erofsNode) {
	node := &erofsNode{
		name:    base,
		mode:    ent.inode.mode,
		uid:     ent.inode.uid,
		gid:     ent.inode.gid,
		mtime:   ent.inode.mtime,
		mtimeNs: ent.inode.mtimeNs,
		size:    ent.inode.size,
		rdev:    ent.inode.rdev,
		symlink: ent.symlink,
		xattrs:  cloneXattrs(ent.inode.xattrs),
	}
	if ent.inode.mode&erofsStatTypeMask == erofsStatTypeReg && ent.inode.size > 0 {
		node.chunkRef = &erofsChunkRef{DeviceID: tempDevID, StartBlk: ent.inode.startBlk}
	}
	if ent.inode.nlink > 1 {
		if primary, ok := layerHardlinks[ent.inode.nid]; ok {
			node.hardLinkPrimary = primary
		} else {
			layerHardlinks[ent.inode.nid] = node
		}
	}
	parent.setChild(node)
}

func repairHardlinksAndCollectDevices(root *erofsNode) map[uint16]bool {
	present := make(map[*erofsNode]bool)
	var collect func(n *erofsNode)
	collect = func(n *erofsNode) {
		present[n] = true
		for _, c := range n.children {
			collect(c)
		}
	}
	collect(root)

	promoted := make(map[*erofsNode]*erofsNode)
	used := make(map[uint16]bool)
	var fix func(n *erofsNode)
	fix = func(n *erofsNode) {
		if n.hardLinkPrimary != nil && !present[n.hardLinkPrimary] {
			if replacement, ok := promoted[n.hardLinkPrimary]; ok {
				n.hardLinkPrimary = replacement
			} else {
				promoted[n.hardLinkPrimary] = n
				n.hardLinkPrimary = nil
			}
		}
		if n.hardLinkPrimary == nil && n.chunkRef != nil {
			used[n.chunkRef.DeviceID] = true
		}
		for _, c := range n.children {
			fix(c)
		}
	}
	fix(root)
	return used
}

func remapChunkDevices(root *erofsNode, remap map[uint16]uint16) {
	var walk func(n *erofsNode)
	walk = func(n *erofsNode) {
		if n.chunkRef != nil {
			n.chunkRef.DeviceID = remap[n.chunkRef.DeviceID]
		}
		for _, c := range n.children {
			walk(c)
		}
	}
	walk(root)
}

func cloneXattrs(in map[string][]byte) map[string][]byte {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string][]byte, len(in))
	for k, v := range in {
		cp := make([]byte, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out
}

func hashFileFromStart(f *os.File) (string, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// sweepVMDKs removes unrooted VMDK cache dirs past cutoff whose underlying layers
// are no longer referenced or missing on disk.
func (s *Store) sweepVMDKs(ctx context.Context, roots RootSet, refcount map[string]int, cutoff time.Time, dryRun bool, stats *EvictStats) ([]string, []error) {
	vmdkDir := s.vmdkRootDir()
	entries, err := os.ReadDir(vmdkDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, []error{fmt.Errorf("listing vmdk cache dir: %w", err)}
	}
	var retired []string
	var errs []error
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || roots.VMDKKeys[e.Name()] {
			continue
		}
		dst, rerr := s.retireVMDKIfUnused(vmdkDir, e.Name(), refcount, cutoff, dryRun, stats)
		if rerr != nil {
			errs = append(errs, rerr)
		}
		if dst != "" {
			retired = append(retired, dst)
		}
	}
	return retired, errs
}

func (s *Store) retireVMDKIfUnused(vmdkDir, name string, refcount map[string]int, cutoff time.Time, dryRun bool, stats *EvictStats) (string, error) {
	s.hitMu.Lock()
	defer s.hitMu.Unlock()
	dir := filepath.Join(vmdkDir, name)
	fi, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	if fi.ModTime().After(cutoff) {
		return "", nil
	}
	evict, sizeBytes := s.shouldEvictVMDK(dir, refcount)
	if !evict {
		return "", nil
	}
	if dryRun {
		stats.FreedBytes += sizeBytes
		return "", nil
	}
	return renameVMDKAside(vmdkDir, dir, name, sizeBytes, stats)
}

func renameVMDKAside(vmdkDir, dir, name string, sizeBytes int64, stats *EvictStats) (string, error) {
	dst := filepath.Join(vmdkDir, fmt.Sprintf("%s%s-%d", retiredPrefix, name[:min(12, len(name))], time.Now().UnixNano()))
	if err := os.Rename(dir, dst); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("retiring vmdk %s: %w", name, err)
	}
	stats.FreedBytes += sizeBytes
	return dst, nil
}

func (s *Store) shouldEvictVMDK(dir string, refcount map[string]int) (bool, int64) {
	rec, ok := readVMDKMetaRecord(dir)
	if !ok {
		return true, vmdkMetaDiskSize(dir)
	}
	sizeBytes := rec.FSMetaBytes
	if sizeBytes <= 0 {
		sizeBytes = vmdkMetaDiskSize(dir)
	}
	if s.vmdkHasDeadLayer(rec.LayerHexes, refcount) {
		return true, sizeBytes
	}
	return len(rec.LayerHexes) == 0 && len(refcount) == 0, sizeBytes
}

func readVMDKMetaRecord(dir string) (vmdkMetaRecord, bool) {
	b, err := os.ReadFile(filepath.Join(dir, vmdkMetaFileName))
	if err != nil {
		return vmdkMetaRecord{}, false
	}
	var rec vmdkMetaRecord
	if json.Unmarshal(b, &rec) != nil || rec.Version != 1 {
		return vmdkMetaRecord{}, false
	}
	return rec, true
}

func (s *Store) vmdkHasDeadLayer(layerHexes []string, refcount map[string]int) bool {
	for _, h := range layerHexes {
		if refcount[h] == 0 {
			return true
		}
		if _, err := os.Stat(filepath.Join(s.layersDir(), h, layerFSDirName)); err != nil {
			return true
		}
	}
	return false
}

func vmdkMetaDiskSize(dir string) int64 {
	var total int64
	for _, f := range []string{vmdkFSMetaName, vmdkDescriptorName, vmdkMetaFileName} {
		if fi, err := os.Stat(filepath.Join(dir, f)); err == nil {
			total += fi.Size()
		}
	}
	return total
}

func (s *Store) vmdkCacheSize() int64 {
	entries, err := os.ReadDir(s.vmdkRootDir())
	if err != nil {
		return 0
	}
	var total int64
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		total += vmdkMetaDiskSize(filepath.Join(s.vmdkRootDir(), e.Name()))
	}
	return total
}

func sweepLayerEROFSTempFiles(layerDir string) error {
	entries, err := os.ReadDir(layerDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("listing layer dir %q: %w", layerDir, err)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".tmp-"+layerEROFSFileName) {
			continue
		}
		p := filepath.Join(layerDir, e.Name())
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("sweeping orphaned layer erofs temp file %q: %w", p, err)
		}
	}
	return nil
}

func (s *Store) sweepVMDKTempDirs() error {
	vmdkDir := s.vmdkRootDir()
	entries, err := os.ReadDir(vmdkDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("listing vmdk cache dir: %w", err)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".tmp-") && !strings.HasPrefix(e.Name(), retiredPrefix) {
			continue
		}
		p := filepath.Join(vmdkDir, e.Name())
		if err := RemoveAllWritable(p); err != nil {
			return fmt.Errorf("sweeping orphaned vmdk dir %q: %w", p, err)
		}
	}
	return nil
}
