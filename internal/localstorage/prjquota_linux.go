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

package localstorage

import (
	"bufio"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Linux kernel ABI constants verified against linux/fs.h, linux/quota.h,
// and linux/dqblk_xfs.h.
const (
	fsMagicXFS  int64 = 0x58465342
	fsMagicExt4 int64 = 0xEF53

	fsIOCFSGetXAttr    uintptr = 0x801c581f
	fsIOCFSSetXAttr    uintptr = 0x401c5820
	fsXFlagProjInherit uint32  = 0x00000200

	prjQuotaType  uint32 = 2
	qCmdXGetQuota uint32 = (('X'<<8 + 3) << 8) | prjQuotaType // 0x580302
	qCmdXSetQLim  uint32 = (('X'<<8 + 4) << 8) | prjQuotaType // 0x580402
	qCmdXGetQStat uint32 = (('X'<<8 + 5) << 8) | prjQuotaType // 0x580502
	qCmdGetFmt    uint32 = (0x800004 << 8) | prjQuotaType     // 0x80000402
	qCmdGetQuota  uint32 = (0x800007 << 8) | prjQuotaType     // 0x80000702
	qCmdSetQuota  uint32 = (0x800008 << 8) | prjQuotaType     // 0x80000802

	fsDQuotVersion int8   = 1
	fsProjQuota    int8   = 1 << 1
	fsDQBSoft      uint16 = 1 << 2
	fsDQBHard      uint16 = 1 << 3
	fsQuotaPDQAcct uint16 = 1 << 4
	fsQuotaPDQEnfd uint16 = 1 << 5
	qifBLimits     uint32 = 1 << 0

	// Project ID range claimed per actor on the node. Kept above typical
	// static /etc/projects IDs so worker-managed quotas never collide.
	projIDBase  uint32 = 100000
	projIDRange uint32 = 1 << 20
)

// ErrProjectQuotaUnsupported indicates that the backing filesystem does not
// have enforcing Linux project quotas enabled.
var ErrProjectQuotaUnsupported = errors.New("backing filesystem does not support enforcing project quotas")

type fsxattr struct {
	Xflags     uint32
	Extsize    uint32
	Nextents   uint32
	Projid     uint32
	Cowextsize uint32
	Pad        [8]byte
}

type fsDiskQuota struct {
	Version      int8
	Flags        int8
	Fieldmask    uint16
	ID           uint32
	BlkHardlimit uint64
	BlkSoftlimit uint64
	InoHardlimit uint64
	InoSoftlimit uint64
	Bcount       uint64
	Icount       uint64
	Itimer       int32
	Btimer       int32
	Iwarns       uint16
	Bwarns       uint16
	ItimerHi     int8
	BtimerHi     int8
	RTBtimerHi   int8
	Padding2     int8
	RTBHardlimit uint64
	RTBSoftlimit uint64
	RTBcount     uint64
	RTBtimer     int32
	RTBwarns     uint16
	Padding3     int16
	Padding4     [8]byte
}

type fsQuotaStat struct {
	Version int8
	_       int8
	Flags   uint16
	Pad     [76]byte
}

type ifDqblk struct {
	Bhardlimit uint64
	Bsoftlimit uint64
	Curspace   uint64
	Ihardlimit uint64
	Isoftlimit uint64
	Curinodes  uint64
	Btime      uint64
	Itime      uint64
	Valid      uint32
	_          uint32
}

type quotaOps interface {
	deviceID(dir string) (uint64, error)
	probe(dir string) error
	projectHasUsage(dir string, projID uint32) (bool, error)
	setDirTreeProjectID(dir string, projID uint32) error
	setProjectLimit(dir string, projID uint32, limitBytes int64) error
}

// QuotaManager assigns per-actor Linux project IDs and enforces hard block
// limits on host directories under a prjquota-enabled XFS or ext4 filesystem.
type QuotaManager struct {
	stateDir string
	ops      quotaOps
}

// NewQuotaManager returns a QuotaManager storing node-wide project ID claims
// under stateDir (for example /var/lib/ate/prjquota-ids).
func NewQuotaManager(stateDir string) *QuotaManager {
	return newQuotaManager(stateDir, linuxQuotaOps{})
}

func newQuotaManager(stateDir string, ops quotaOps) *QuotaManager {
	return &QuotaManager{stateDir: stateDir, ops: ops}
}

// ApplyDirectoryQuota attaches a unique project ID to every directory in dirs
// (and their existing regular files and subdirectories) and enforces a single
// hard byte limit across all of them. Re-applying for the same actorUID and
// slot reuses the existing project ID and updates its limit.
func (m *QuotaManager) ApplyDirectoryQuota(actorUID, slot string, dirs []string, limitBytes int64) error {
	if limitBytes <= 0 || len(dirs) == 0 {
		return nil
	}
	if err := validateQuotaToken(actorUID); err != nil {
		return fmt.Errorf("invalid actorUID: %w", err)
	}
	if err := validateQuotaToken(slot); err != nil {
		return fmt.Errorf("invalid quota slot: %w", err)
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("creating quota directory %q: %w", d, err)
		}
	}
	if len(dirs) > 1 {
		baseDev, err := m.ops.deviceID(dirs[0])
		if err != nil {
			return err
		}
		for _, d := range dirs[1:] {
			dev, err := m.ops.deviceID(d)
			if err != nil {
				return err
			}
			if dev != baseDev {
				return fmt.Errorf("%w: pooled quota directory %q (device %d:%d) is on a different filesystem than %q (device %d:%d)",
					ErrProjectQuotaUnsupported, d, unix.Major(dev), unix.Minor(dev), dirs[0], unix.Major(baseDev), unix.Minor(baseDev))
			}
		}
	}
	if err := m.ops.probe(dirs[0]); err != nil {
		return err
	}
	key := actorUID + "+" + slot
	projID, freshClaim, err := m.claimProjectID(key, dirs)
	if err != nil {
		return err
	}
	cleanupFreshClaim := func() {
		if freshClaim {
			_ = os.Remove(filepath.Join(m.stateDir, "keys", key))
			_ = os.Remove(filepath.Join(m.stateDir, "ids", strconv.FormatUint(uint64(projID), 10)))
		}
	}
	for _, d := range dirs {
		if err := m.ops.setDirTreeProjectID(d, projID); err != nil {
			cleanupFreshClaim()
			return fmt.Errorf("tagging %q with project id %d: %w", d, projID, err)
		}
	}
	if err := m.ops.setProjectLimit(dirs[0], projID, limitBytes); err != nil {
		cleanupFreshClaim()
		return fmt.Errorf("setting project quota %d to %d bytes on %q: %w", projID, limitBytes, dirs[0], err)
	}
	return nil
}

// ReleaseActor clears all project quota limits claimed by actorUID and removes
// its claim files. Missing directories are ignored. Released IDs that still
// have tagged blocks or inodes on disk are skipped by claimProjectID until the
// filesystem reports zero usage.
func (m *QuotaManager) ReleaseActor(actorUID string) error {
	if err := validateQuotaToken(actorUID); err != nil {
		return nil
	}
	keysDir := filepath.Join(m.stateDir, "keys")
	entries, err := os.ReadDir(keysDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("listing project quota keys: %w", err)
	}
	prefix := actorUID + "+"
	var errs []error
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		keyPath := filepath.Join(keysDir, name)
		projID, dirs, err := readKeyClaim(keyPath)
		if err != nil {
			_ = os.Remove(keyPath)
			continue
		}
		if clearDir := firstExistingQuotaDir(dirs); clearDir != "" {
			if clearErr := m.ops.setProjectLimit(clearDir, projID, 0); clearErr != nil &&
				!errors.Is(clearErr, ErrProjectQuotaUnsupported) &&
				!errors.Is(clearErr, unix.ESRCH) &&
				!errors.Is(clearErr, unix.EOPNOTSUPP) {
				errs = append(errs, fmt.Errorf("clearing project quota %d on %q: %w", projID, clearDir, clearErr))
			}
		}
		// Remove the key before freeing the ID so a concurrent or retried release
		// cannot unlink an ID already claimed by another actor.
		if err := os.Remove(keyPath); err == nil {
			_ = os.Remove(filepath.Join(m.stateDir, "ids", strconv.FormatUint(uint64(projID), 10)))
		} else if !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("removing project quota claim %q: %w", keyPath, err))
		}
	}
	return errors.Join(errs...)
}

func validateQuotaToken(s string) error {
	if s == "" || s == "." || s == ".." || strings.ContainsAny(s, "/+") || !filepath.IsLocal(s) {
		return fmt.Errorf("unsafe token %q", s)
	}
	return nil
}

// firstExistingQuotaDir returns the first directory in dirs that still exists,
// or else the first existing parent directory, so quotactl_fd still reaches the
// backing filesystem after teardown removes a target directory.
func firstExistingQuotaDir(dirs []string) string {
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		if _, err := os.Stat(dir); err == nil {
			return dir
		}
	}
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		parent := filepath.Dir(dir)
		if parent != dir {
			if _, err := os.Stat(parent); err == nil {
				return parent
			}
		}
	}
	return ""
}

func (m *QuotaManager) claimProjectID(key string, dirs []string) (uint32, bool, error) {
	idsDir := filepath.Join(m.stateDir, "ids")
	keysDir := filepath.Join(m.stateDir, "keys")
	keyPath := filepath.Join(keysDir, key)
	if projID, _, err := readKeyClaim(keyPath); err == nil {
		if err := writeKeyClaim(keyPath, projID, dirs); err != nil {
			return 0, false, fmt.Errorf("updating project id claim: %w", err)
		}
		return projID, false, nil
	}
	for _, d := range []string{idsDir, keysDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return 0, false, fmt.Errorf("creating project quota state dir %q: %w", d, err)
		}
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	start := h.Sum32()
	for i := uint32(0); i < projIDRange; i++ {
		id := projIDBase + (start+i)%projIDRange
		idPath := filepath.Join(idsDir, strconv.FormatUint(uint64(id), 10))
		f, err := os.OpenFile(idPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return 0, false, fmt.Errorf("claiming project id: %w", err)
		}
		_, werr := f.WriteString(key)
		if err := errors.Join(werr, f.Close()); err != nil {
			_ = os.Remove(idPath)
			return 0, false, fmt.Errorf("claiming project id: %w", err)
		}
		// Skip IDs that still have blocks or inodes charged from files awaiting
		// cleanup, unlinked open files, or symlinks. Checked after O_EXCL so no
		// other worker can start tagging this ID concurrently.
		inUse, err := m.ops.projectHasUsage(dirs[0], id)
		if err != nil {
			_ = os.Remove(idPath)
			return 0, false, fmt.Errorf("checking project quota usage for %d: %w", id, err)
		}
		if inUse {
			_ = os.Remove(idPath)
			continue
		}
		if err := writeKeyClaim(keyPath, id, dirs); err != nil {
			_ = os.Remove(idPath)
			return 0, false, fmt.Errorf("recording project id claim: %w", err)
		}
		return id, true, nil
	}
	return 0, false, errors.New("no free project quota id available on this node")
}

func writeKeyClaim(path string, projID uint32, dirs []string) error {
	var b strings.Builder
	b.WriteString(strconv.FormatUint(uint64(projID), 10))
	b.WriteByte('\n')
	for _, d := range dirs {
		b.WriteString(d)
		b.WriteByte('\n')
	}
	// Temp name has no '+' so ReleaseActor's prefix scan ignores it.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".claim-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.WriteString(b.String()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func readKeyClaim(path string) (uint32, []string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) == 0 || lines[0] == "" {
		return 0, nil, errors.New("empty project id claim")
	}
	n, err := strconv.ParseUint(strings.TrimSpace(lines[0]), 10, 32)
	if err != nil || n == 0 {
		return 0, nil, fmt.Errorf("invalid project id claim %q", lines[0])
	}
	var dirs []string
	for _, line := range lines[1:] {
		if d := strings.TrimSpace(line); d != "" {
			dirs = append(dirs, d)
		}
	}
	return uint32(n), dirs, nil
}

type linuxQuotaOps struct{}

func (linuxQuotaOps) deviceID(dir string) (uint64, error) {
	var st unix.Stat_t
	if err := unix.Stat(dir, &st); err != nil {
		return 0, fmt.Errorf("stat %q: %w", dir, err)
	}
	return st.Dev, nil
}

func (linuxQuotaOps) probe(dir string) error {
	fsType, err := dirFSType(dir)
	if err != nil {
		return err
	}
	switch fsType {
	case fsMagicXFS:
		var qs fsQuotaStat
		if err := doQuotactl(dir, qCmdXGetQStat, 0, unsafe.Pointer(&qs)); err != nil {
			return fmt.Errorf("%w: XFS project quota probe on %q failed: %v", ErrProjectQuotaUnsupported, dir, err)
		}
		const wantFlags = fsQuotaPDQAcct | fsQuotaPDQEnfd
		if qs.Flags&wantFlags != wantFlags {
			return fmt.Errorf("%w: XFS on %q does not have enforcing project quotas enabled (qs_flags=0x%x)", ErrProjectQuotaUnsupported, dir, qs.Flags)
		}
		return nil
	case fsMagicExt4:
		if opts, _, ok := mountInfoForPath(dir); ok && !hasMountOpt(opts, "prjquota") {
			return fmt.Errorf("%w: ext4 on %q is not mounted with prjquota", ErrProjectQuotaUnsupported, dir)
		}
		var qfmt uint32
		if err := doQuotactl(dir, qCmdGetFmt, 0, unsafe.Pointer(&qfmt)); err != nil {
			return fmt.Errorf("%w: ext4 project quota probe on %q failed: %v", ErrProjectQuotaUnsupported, dir, err)
		}
		return nil
	default:
		return fmt.Errorf("%w: filesystem type 0x%x on %q is neither XFS nor ext4", ErrProjectQuotaUnsupported, fsType, dir)
	}
}

func (linuxQuotaOps) setDirTreeProjectID(dir string, projID uint32) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		// Never follow symlinks or open special nodes such as overlayfs 0:0 whiteout char devices.
		mode := d.Type()
		if mode&fs.ModeSymlink != 0 {
			return nil
		}
		if !mode.IsDir() && !mode.IsRegular() {
			return nil
		}
		return setInodeProjectID(p, projID, mode.IsDir())
	})
}

func setInodeProjectID(path string, projID uint32, inherit bool) error {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	if inherit {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Open(path, flags, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)

	var attr fsxattr
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), fsIOCFSGetXAttr, uintptr(unsafe.Pointer(&attr))); errno != 0 {
		if errno == unix.ENOTTY || errno == unix.EOPNOTSUPP {
			return fmt.Errorf("%w: FS_IOC_FSGETXATTR on %q: %v", ErrProjectQuotaUnsupported, path, errno)
		}
		return errno
	}
	attr.Projid = projID
	if inherit {
		attr.Xflags |= fsXFlagProjInherit
	}
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), fsIOCFSSetXAttr, uintptr(unsafe.Pointer(&attr))); errno != 0 {
		if errno == unix.ENOTTY || errno == unix.EOPNOTSUPP {
			return fmt.Errorf("%w: FS_IOC_FSSETXATTR on %q: %v", ErrProjectQuotaUnsupported, path, errno)
		}
		return errno
	}
	return nil
}

func (linuxQuotaOps) projectHasUsage(dir string, projID uint32) (bool, error) {
	fsType, err := dirFSType(dir)
	if err != nil {
		return false, err
	}
	switch fsType {
	case fsMagicXFS:
		var q fsDiskQuota
		if err := doQuotactl(dir, qCmdXGetQuota, projID, unsafe.Pointer(&q)); err != nil {
			if errors.Is(err, unix.ENOENT) {
				return false, nil
			}
			return false, err
		}
		return q.Bcount > 0 || q.Icount > 0 || q.RTBcount > 0, nil
	case fsMagicExt4:
		var q ifDqblk
		if err := doQuotactl(dir, qCmdGetQuota, projID, unsafe.Pointer(&q)); err != nil {
			if errors.Is(err, unix.ENOENT) {
				return false, nil
			}
			return false, err
		}
		return q.Curspace > 0 || q.Curinodes > 0, nil
	default:
		return false, fmt.Errorf("%w: filesystem type 0x%x on %q", ErrProjectQuotaUnsupported, fsType, dir)
	}
}

func (linuxQuotaOps) setProjectLimit(dir string, projID uint32, limitBytes int64) error {
	fsType, err := dirFSType(dir)
	if err != nil {
		return err
	}
	switch fsType {
	case fsMagicXFS:
		var blocks uint64
		if limitBytes > 0 {
			blocks = (uint64(limitBytes) + 511) / 512
		}
		q := fsDiskQuota{
			Version:      fsDQuotVersion,
			Flags:        fsProjQuota,
			Fieldmask:    fsDQBHard | fsDQBSoft,
			ID:           projID,
			BlkHardlimit: blocks,
			BlkSoftlimit: blocks,
		}
		return doQuotactl(dir, qCmdXSetQLim, projID, unsafe.Pointer(&q))
	case fsMagicExt4:
		var blocks uint64
		if limitBytes > 0 {
			blocks = (uint64(limitBytes) + 1023) / 1024
		}
		q := ifDqblk{
			Bhardlimit: blocks,
			Bsoftlimit: blocks,
			Valid:      qifBLimits,
		}
		return doQuotactl(dir, qCmdSetQuota, projID, unsafe.Pointer(&q))
	default:
		return fmt.Errorf("%w: filesystem type 0x%x on %q", ErrProjectQuotaUnsupported, fsType, dir)
	}
}

func dirFSType(dir string) (int64, error) {
	var sfs unix.Statfs_t
	if err := unix.Statfs(dir, &sfs); err != nil {
		return 0, fmt.Errorf("statfs %q: %w", dir, err)
	}
	return int64(sfs.Type), nil
}

// doQuotactl uses quotactl_fd (Linux 5.14+) so containers do not need host
// /dev block nodes exposed, falling back to legacy quotactl(device) on ENOSYS.
func doQuotactl(dir string, cmd, id uint32, addr unsafe.Pointer) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)

	_, _, errno := unix.Syscall6(unix.SYS_QUOTACTL_FD, uintptr(fd), uintptr(cmd), uintptr(id), uintptr(addr), 0, 0)
	if errno == 0 {
		return nil
	}
	if errno != unix.ENOSYS {
		return errno
	}
	_, dev, ok := mountInfoForPath(dir)
	if !ok || dev == "" {
		return syscall.ENOSYS
	}
	devPtr, err := unix.BytePtrFromString(dev)
	if err != nil {
		return err
	}
	_, _, errno = unix.Syscall6(unix.SYS_QUOTACTL, uintptr(cmd), uintptr(unsafe.Pointer(devPtr)), uintptr(id), uintptr(addr), 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func mountInfoForPath(path string) (superOpts, source string, ok bool) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return "", "", false
	}
	wantDev := fmt.Sprintf("%d:%d", unix.Major(st.Dev), unix.Minor(st.Dev))
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return "", "", false
	}
	defer f.Close()
	return parseMountInfo(f, wantDev, path)
}

func parseMountInfo(r *os.File, wantDev, targetPath string) (superOpts, source string, ok bool) {
	cleanTarget := filepath.Clean(targetPath)
	bestLen := -1
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		sep := strings.Index(line, " - ")
		if sep < 0 {
			continue
		}
		pre := strings.Fields(line[:sep])
		post := strings.Fields(line[sep+3:])
		if len(pre) < 5 || len(post) < 3 {
			continue
		}
		if pre[2] != wantDev {
			continue
		}
		mp := unescapeMountInfoField(pre[4])
		if mp == cleanTarget || strings.HasPrefix(cleanTarget, strings.TrimSuffix(mp, "/")+"/") || mp == "/" {
			if len(mp) > bestLen {
				bestLen = len(mp)
				source = unescapeMountInfoField(post[1])
				superOpts = post[2]
				ok = true
			}
		}
	}
	return superOpts, source, ok
}

func unescapeMountInfoField(s string) string {
	r := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return r.Replace(s)
}

func hasMountOpt(opts, want string) bool {
	for _, opt := range strings.Split(opts, ",") {
		if opt == want {
			return true
		}
	}
	return false
}
