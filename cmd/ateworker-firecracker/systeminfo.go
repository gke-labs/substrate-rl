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
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/third_party/kata/agentpb"
	"go.ate.dev/substrate/internal/ocispec"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

const (
	copyFileChunkSize      = 1 << 20
	copyFileCallTimeout    = 10 * time.Second
	sysInfoHelperTimeout   = 20 * time.Second
	systemInfoPollInterval = 2 * time.Second
	sysInfoStageDirName    = ".sysinfo-stage"
	sysInfoRootDirName     = ".sysinfo-root"
	sysInfoOverlayBase     = "/run/kata-containers/sysinfo-overlay"
)

type guestContainerRunner interface {
	CreateContainer(ctx context.Context, req *agentpb.CreateContainerRequest) error
	CloseStdin(ctx context.Context, containerID, execID string) error
	StartContainer(ctx context.Context, containerID string) error
	WaitProcess(ctx context.Context, containerID, execID string) (int32, error)
	RemoveContainer(ctx context.Context, containerID string, timeout uint32) error
	ReadStderr(ctx context.Context, containerID, execID string, max uint32) ([]byte, error)
}

type guestSystemInfoAgent interface {
	CopyFile(ctx context.Context, req *agentpb.CopyFileRequest) error
	guestContainerRunner
}

var guestHelperSeq atomic.Uint64

func nextGuestHelperCID(prefix string) string {
	return fmt.Sprintf("%s-%x-%d", prefix, time.Now().UnixNano(), guestHelperSeq.Add(1))
}

func hasSystemInfoVolumes(containers []*ateworkerpb.Container) bool {
	return slices.ContainsFunc(containers, func(c *ateworkerpb.Container) bool {
		return len(c.GetSystemInfoVolumeMounts()) > 0
	})
}

func systemInfoVolumeNames(containers []*ateworkerpb.Container) []string {
	var names []string
	for _, c := range containers {
		for _, m := range c.GetSystemInfoVolumeMounts() {
			names = append(names, m.GetName())
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

type stagedSysInfoFile struct {
	rel       string
	guestPath string
	sum       [32]byte
}

type systemInfoSyncer struct {
	rootsDir string
	volumes  []string
	mu       sync.Mutex
	inPlace  bool
	sentDirs map[string]bool
	sentSums map[string][32]byte
}

func newSystemInfoSyncer(rootsDir string, volumes []string, inPlace bool) *systemInfoSyncer {
	return &systemInfoSyncer{
		rootsDir: rootsDir,
		volumes:  slices.Clone(volumes),
		inPlace:  inPlace,
		sentDirs: map[string]bool{},
		sentSums: map[string][32]byte{},
	}
}

// EnableInPlace switches subsequent syncs to overwrite existing files in place
// so workload processes holding open FDs observe updated contents.
func (s *systemInfoSyncer) EnableInPlace() {
	s.mu.Lock()
	s.inPlace = true
	s.mu.Unlock()
}

func (s *systemInfoSyncer) Sync(ctx context.Context, ac guestSystemInfoAgent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inPlace {
		return s.syncInPlaceLocked(ctx, ac)
	}
	return s.syncDirectLocked(ctx, ac)
}

func (s *systemInfoSyncer) syncDirectLocked(ctx context.Context, ac guestSystemInfoAgent) error {
	guestBase := path.Join(ocispec.GuestSharedDir, ocispec.ShareSystemInfo)
	for _, vol := range s.volumes {
		if err := s.syncVolumeDirect(ctx, ac, filepath.Join(s.rootsDir, vol), path.Join(guestBase, vol)); err != nil {
			return fmt.Errorf("syncing system-info volume %q: %w", vol, err)
		}
	}
	return nil
}

func (s *systemInfoSyncer) syncVolumeDirect(ctx context.Context, ac guestSystemInfoAgent, hostRoot, guestRoot string) error {
	if err := s.ensureGuestDir(ctx, ac, guestRoot); err != nil {
		return err
	}
	if _, err := os.Stat(hostRoot); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return filepath.WalkDir(hostRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		return s.syncDirectEntry(ctx, ac, hostRoot, guestRoot, p, d)
	})
}

func (s *systemInfoSyncer) syncDirectEntry(ctx context.Context, ac guestSystemInfoAgent, hostRoot, guestRoot, p string, d fs.DirEntry) error {
	if p == hostRoot || isAtomicTempFile(d.Name()) {
		return nil
	}
	rel, err := filepath.Rel(hostRoot, p)
	if err != nil {
		return err
	}
	guestPath := path.Join(guestRoot, filepath.ToSlash(rel))
	if d.IsDir() {
		return s.ensureGuestDir(ctx, ac, guestPath)
	}
	if !d.Type().IsRegular() {
		return nil
	}
	return s.pushDirectIfChanged(ctx, ac, p, guestPath)
}

func (s *systemInfoSyncer) pushDirectIfChanged(ctx context.Context, ac guestSystemInfoAgent, hostPath, guestPath string) error {
	data, sum, ok, err := s.readIfChanged(hostPath, guestPath)
	if err != nil || !ok {
		return err
	}
	if err := copyGuestFile(ctx, ac, guestPath, data); err != nil {
		return err
	}
	s.sentSums[guestPath] = sum
	return nil
}

// syncInPlaceLocked stages changed files via CopyFile outside system-info/ and
// runs one helper container that truncates/overwrites targets with POSIX '>' so
// existing tmpfs inodes (and held-open FDs) are preserved.
func (s *systemInfoSyncer) syncInPlaceLocked(ctx context.Context, ac guestSystemInfoAgent) error {
	guestBase := path.Join(ocispec.GuestSharedDir, ocispec.ShareSystemInfo)
	stageBase := path.Join(ocispec.GuestSharedDir, sysInfoStageDirName)
	var staged []stagedSysInfoFile

	for _, vol := range s.volumes {
		files, err := s.stageVolumeFiles(ctx, ac, vol, guestBase, stageBase)
		if err != nil {
			return err
		}
		staged = append(staged, files...)
	}
	if len(staged) == 0 {
		return nil
	}
	rels := make([]string, len(staged))
	for i, f := range staged {
		rels[i] = f.rel
	}
	cid := nextGuestHelperCID("sysinfo-sync")
	if err := runInPlaceSysInfoHelper(ctx, ac, cid, rels); err != nil {
		return err
	}
	for _, f := range staged {
		s.sentSums[f.guestPath] = f.sum
	}
	return nil
}

func (s *systemInfoSyncer) stageVolumeFiles(
	ctx context.Context,
	ac guestSystemInfoAgent,
	vol, guestBase, stageBase string,
) ([]stagedSysInfoFile, error) {
	if !isSafeRelSegment(vol) {
		return nil, fmt.Errorf("invalid system-info volume name %q", vol)
	}
	hostRoot := filepath.Join(s.rootsDir, vol)
	if _, err := os.Stat(hostRoot); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var staged []stagedSysInfoFile
	err := filepath.WalkDir(hostRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		entry, ok, err := s.stageOneSysInfoEntry(ctx, ac, vol, hostRoot, guestBase, stageBase, p, d)
		if err != nil || !ok {
			return err
		}
		staged = append(staged, entry)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("staging system-info volume %q: %w", vol, err)
	}
	return staged, nil
}

func (s *systemInfoSyncer) stageOneSysInfoEntry(
	ctx context.Context,
	ac guestSystemInfoAgent,
	vol, hostRoot, guestBase, stageBase, p string,
	d fs.DirEntry,
) (stagedSysInfoFile, bool, error) {
	rel, ok, err := resolveSysInfoRel(vol, hostRoot, p, d)
	if err != nil || !ok {
		return stagedSysInfoFile{}, false, err
	}
	guestPath := path.Join(guestBase, rel)
	data, sum, changed, err := s.readIfChanged(p, guestPath)
	if err != nil || !changed {
		return stagedSysInfoFile{}, false, err
	}
	stagePath := path.Join(stageBase, rel)
	if err := s.ensureGuestDir(ctx, ac, path.Dir(stagePath)); err != nil {
		return stagedSysInfoFile{}, false, err
	}
	if err := copyGuestFile(ctx, ac, stagePath, data); err != nil {
		return stagedSysInfoFile{}, false, fmt.Errorf("staging system-info %q: %w", rel, err)
	}
	return stagedSysInfoFile{rel: rel, guestPath: guestPath, sum: sum}, true, nil
}

func resolveSysInfoRel(vol, hostRoot, p string, d fs.DirEntry) (string, bool, error) {
	if p == hostRoot || isAtomicTempFile(d.Name()) || d.IsDir() || !d.Type().IsRegular() {
		return "", false, nil
	}
	relFromVol, err := filepath.Rel(hostRoot, p)
	if err != nil {
		return "", false, err
	}
	rel := path.Join(vol, filepath.ToSlash(relFromVol))
	if !isSafeSysInfoRel(rel) {
		return "", false, fmt.Errorf("unsafe system-info relative path %q", rel)
	}
	return rel, true, nil
}

const inPlaceCopyScript = `umask 022
for rel in "$@"; do
  dst="/mnt/system-info/$rel"
  mkdir -p "${dst%/*}"
  cat "/mnt/.sysinfo-stage/$rel" > "$dst"
  chmod 0644 "$dst"
  rm -f "/mnt/.sysinfo-stage/$rel"
done`

type guestOverlayHelperSpec struct {
	role         string
	cid          string
	args         []string
	extraMounts  []*agentpb.Mount
	capabilities []string
	timeout      time.Duration
}

func buildGuestOverlayHelperRequest(h guestOverlayHelperSpec) *agentpb.CreateContainerRequest {
	// Reuse one non-volatile tmpfs overlay dir per role to avoid leaking dirs across rotations
	// or hitting EINVAL from persisted incompat/volatile across snapshot generations.
	overlayDir := sysInfoOverlayBase + "/" + h.role
	upperDir := overlayDir + "/upper"
	workDir := overlayDir + "/work"
	helperRoot := path.Join(ocispec.GuestSharedDir, sysInfoRootDirName, h.cid)

	storages := []*agentpb.Storage{{
		Driver: "overlayfs",
		Source: "overlay",
		Fstype: "overlay",
		DriverOptions: []string{
			"io.katacontainers.volume.overlayfs.create_directory=" + sysInfoOverlayBase,
			"io.katacontainers.volume.overlayfs.create_directory=" + overlayDir,
			"io.katacontainers.volume.overlayfs.create_directory=" + upperDir,
			"io.katacontainers.volume.overlayfs.create_directory=" + workDir,
		},
		Options: []string{
			"lowerdir=/",
			"upperdir=" + upperDir,
			"workdir=" + workDir,
			"index=off",
		},
		MountPoint: helperRoot,
	}}
	mounts := []*agentpb.Mount{
		{Destination: "/proc", Type: "proc", Source: "proc"},
		{Destination: "/dev", Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "strictatime", "mode=755", "size=65536k"}},
	}
	mounts = append(mounts, h.extraMounts...)
	caps := &agentpb.LinuxCapabilities{}
	if len(h.capabilities) > 0 {
		caps.Bounding = h.capabilities
		caps.Effective = h.capabilities
		caps.Inheritable = h.capabilities
		caps.Permitted = h.capabilities
	}
	spec := &agentpb.Spec{
		Version: "1.0.2",
		Root:    &agentpb.Root{Path: helperRoot, Readonly: false},
		Process: &agentpb.Process{
			User:         &agentpb.User{UID: 0, GID: 0},
			Cwd:          "/",
			Env:          []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"},
			Args:         h.args,
			Capabilities: caps,
		},
		Mounts: mounts,
		Linux: &agentpb.Linux{
			CgroupsPath: "/sysinfo-sync/" + h.cid,
			Namespaces: []*agentpb.LinuxNamespace{
				{Type: "mount"},
				{Type: "pid"},
				{Type: "uts"},
				{Type: "ipc"},
			},
		},
	}
	return &agentpb.CreateContainerRequest{
		ContainerId: h.cid,
		ExecId:      h.cid,
		OCI:         spec,
		Storages:    storages,
	}
}

func runGuestOverlayHelper(ctx context.Context, ac guestContainerRunner, h guestOverlayHelperSpec) error {
	hctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()

	if err := ac.CreateContainer(hctx, buildGuestOverlayHelperRequest(h)); err != nil {
		return fmt.Errorf("creating %s helper %q: %w", h.role, h.cid, err)
	}
	defer func() {
		rmCtx, rmCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer rmCancel()
		_ = ac.RemoveContainer(rmCtx, h.cid, 5)
	}()

	if err := ac.CloseStdin(hctx, h.cid, h.cid); err != nil {
		return fmt.Errorf("closing stdin of %s helper %q: %w", h.role, h.cid, err)
	}
	if err := ac.StartContainer(hctx, h.cid); err != nil {
		return fmt.Errorf("starting %s helper %q: %w", h.role, h.cid, err)
	}
	status, err := ac.WaitProcess(hctx, h.cid, h.cid)
	if err != nil {
		return fmt.Errorf("waiting for %s helper %q: %w", h.role, h.cid, err)
	}
	if status != 0 {
		errOut, _ := ac.ReadStderr(hctx, h.cid, h.cid, 4096)
		return fmt.Errorf("%s helper %q exited with status %d: %s", h.role, h.cid, status, strings.TrimSpace(string(errOut)))
	}
	return nil
}

func runInPlaceSysInfoHelper(ctx context.Context, ac guestContainerRunner, cid string, rels []string) error {
	return runGuestOverlayHelper(ctx, ac, guestOverlayHelperSpec{
		role: "sysinfo",
		cid:  cid,
		args: append([]string{"/bin/sh", "-euc", inPlaceCopyScript, "--"}, rels...),
		extraMounts: []*agentpb.Mount{
			{Destination: "/mnt", Type: "bind", Source: ocispec.GuestSharedDir, Options: []string{"rbind", "rw"}},
		},
		timeout: sysInfoHelperTimeout,
	})
}

func (s *systemInfoSyncer) readIfChanged(hostPath, guestPath string) ([]byte, [32]byte, bool, error) {
	data, err := os.ReadFile(hostPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, [32]byte{}, false, nil
		}
		return nil, [32]byte{}, false, err
	}
	sum := sha256.Sum256(data)
	if prev, ok := s.sentSums[guestPath]; ok && prev == sum {
		return nil, sum, false, nil
	}
	return data, sum, true, nil
}

func isAtomicTempFile(name string) bool {
	return strings.HasPrefix(name, ".") && strings.HasSuffix(name, ".tmp")
}

func isSafeRelSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\x00")
}

func isSafeSysInfoRel(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.ContainsRune(rel, '\x00') {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func (s *systemInfoSyncer) ensureGuestDir(ctx context.Context, ac guestSystemInfoAgent, guestDir string) error {
	if s.sentDirs[guestDir] {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, copyFileCallTimeout)
	defer cancel()
	if err := ac.CopyFile(cctx, &agentpb.CopyFileRequest{
		Path:     guestDir,
		FileMode: syscall.S_IFDIR | 0o755,
		DirMode:  0o755,
	}); err != nil {
		return err
	}
	s.sentDirs[guestDir] = true
	return nil
}

func copyGuestFile(ctx context.Context, ac guestSystemInfoAgent, guestPath string, data []byte) error {
	total := int64(len(data))
	if total == 0 {
		return sendFileChunk(ctx, ac, guestPath, 0, 0, nil)
	}
	for off := int64(0); off < total; off += copyFileChunkSize {
		end := min(off+copyFileChunkSize, total)
		if err := sendFileChunk(ctx, ac, guestPath, total, off, data[off:end]); err != nil {
			return err
		}
	}
	return nil
}

func sendFileChunk(ctx context.Context, ac guestSystemInfoAgent, guestPath string, size, offset int64, chunk []byte) error {
	cctx, cancel := context.WithTimeout(ctx, copyFileCallTimeout)
	defer cancel()
	return ac.CopyFile(cctx, &agentpb.CopyFileRequest{
		Path:     guestPath,
		FileSize: size,
		FileMode: syscall.S_IFREG | 0o644,
		DirMode:  0o755,
		Offset:   offset,
		Data:     chunk,
	})
}

// sysInfoWatchHub multiplexes a single fsnotify.Watcher across all actors in
// the worker so scaling to --max-actors=4000 never exhausts Linux's default
// fs.inotify.max_user_instances (128).
type sysInfoWatchHub struct {
	mu      sync.Mutex
	watcher *fsnotify.Watcher
	subs    map[string]map[chan fsnotify.Event]struct{}
	chDirs  map[chan fsnotify.Event]map[string]struct{}
}

var sharedSysInfoHub sysInfoWatchHub

func (h *sysInfoWatchHub) ensureStarted() error {
	if h.watcher != nil {
		return nil
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	h.watcher = w
	h.subs = make(map[string]map[chan fsnotify.Event]struct{})
	h.chDirs = make(map[chan fsnotify.Event]map[string]struct{})
	go h.dispatch(w)
	return nil
}

func (h *sysInfoWatchHub) dispatch(w *fsnotify.Watcher) {
	for {
		select {
		case ev, ok := <-w.Events:
			if !ok {
				return
			}
			h.fanOut(ev)
		case _, ok := <-w.Errors:
			if !ok {
				return
			}
		}
	}
}

func (h *sysInfoWatchHub) fanOut(ev fsnotify.Event) {
	name := filepath.Clean(ev.Name)
	dir := filepath.Clean(filepath.Dir(name))
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[dir] {
		select {
		case ch <- ev:
		default:
		}
	}
	if name != dir {
		for ch := range h.subs[name] {
			select {
			case ch <- ev:
			default:
			}
		}
	}
}

func (h *sysInfoWatchHub) subscribe() (chan fsnotify.Event, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.ensureStarted(); err != nil {
		return nil, err
	}
	ch := make(chan fsnotify.Event, 16)
	h.chDirs[ch] = make(map[string]struct{})
	return ch, nil
}

func (h *sysInfoWatchHub) addDir(ch chan fsnotify.Event, dir string) {
	dir = filepath.Clean(dir)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.watcher == nil {
		return
	}
	dirs, ok := h.chDirs[ch]
	if !ok {
		return
	}
	if _, exists := dirs[dir]; exists {
		return
	}
	set := h.subs[dir]
	if len(set) == 0 {
		if err := h.watcher.Add(dir); err != nil {
			return
		}
		set = make(map[chan fsnotify.Event]struct{})
		h.subs[dir] = set
	}
	set[ch] = struct{}{}
	dirs[dir] = struct{}{}
}

func (h *sysInfoWatchHub) unsubscribe(ch chan fsnotify.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	dirs := h.chDirs[ch]
	delete(h.chDirs, ch)
	for dir := range dirs {
		set := h.subs[dir]
		delete(set, ch)
		if len(set) == 0 {
			delete(h.subs, dir)
			if h.watcher != nil {
				_ = h.watcher.Remove(dir)
			}
		}
	}
}

func (s *systemInfoSyncer) StartWatcher(parent context.Context, ac guestSystemInfoAgent) context.CancelFunc {
	return s.startWatcherWithHub(parent, ac, &sharedSysInfoHub)
}

func (s *systemInfoSyncer) startWatcherWithHub(parent context.Context, ac guestSystemInfoAgent, hub *sysInfoWatchHub) context.CancelFunc {
	s.EnableInPlace()
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	ch, err := hub.subscribe()
	if err != nil {
		slog.WarnContext(ctx, "fsnotify unavailable for system-info; polling only", slog.Any("err", err))
		go func() {
			defer close(done)
			s.pollLoop(ctx, ac, nil, nil)
		}()
		return func() {
			cancel()
			<-done
		}
	}
	s.addWatchDirs(hub, ch)
	go func() {
		defer close(done)
		defer hub.unsubscribe(ch)
		s.pollLoop(ctx, ac, hub, ch)
	}()
	return func() {
		cancel()
		<-done
	}
}

func (s *systemInfoSyncer) addWatchDirs(hub *sysInfoWatchHub, ch chan fsnotify.Event) {
	hub.addDir(ch, s.rootsDir)
	for _, vol := range s.volumes {
		_ = filepath.WalkDir(filepath.Join(s.rootsDir, vol), func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				hub.addDir(ch, p)
			}
			return nil
		})
	}
}

func (s *systemInfoSyncer) pollLoop(ctx context.Context, ac guestSystemInfoAgent, hub *sysInfoWatchHub, events chan fsnotify.Event) {
	ticker := time.NewTicker(systemInfoPollInterval)
	defer ticker.Stop()
	for {
		if !s.pollOnce(ctx, ac, hub, events, ticker.C) {
			return
		}
	}
}

func (s *systemInfoSyncer) pollOnce(
	ctx context.Context,
	ac guestSystemInfoAgent,
	hub *sysInfoWatchHub,
	events chan fsnotify.Event,
	ticks <-chan time.Time,
) bool {
	select {
	case <-ctx.Done():
		return false
	case ev, ok := <-events:
		if !ok {
			return false
		}
		s.handleWatchEvent(ctx, ac, hub, events, ev)
	case <-ticks:
		s.syncQuietly(ctx, ac)
	}
	return true
}

func (s *systemInfoSyncer) handleWatchEvent(ctx context.Context, ac guestSystemInfoAgent, hub *sysInfoWatchHub, ch chan fsnotify.Event, ev fsnotify.Event) {
	if isAtomicTempFile(filepath.Base(ev.Name)) {
		return
	}
	if hub != nil && ch != nil && ev.Has(fsnotify.Create) {
		s.addWatchDirs(hub, ch)
	}
	s.syncQuietly(ctx, ac)
}

func (s *systemInfoSyncer) syncQuietly(ctx context.Context, ac guestSystemInfoAgent) {
	if err := s.Sync(ctx, ac); err != nil && ctx.Err() == nil {
		slog.WarnContext(ctx, "Failed to refresh system-info in guest", slog.Any("err", err))
	}
}
