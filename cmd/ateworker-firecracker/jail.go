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
	"bufio"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/netns"
	"golang.org/x/sys/unix"
)

// With a jailer asset, each Firecracker process runs under the Firecracker
// jailer: in a chroot that holds only its own actor's files, as a uid no other
// actor on the node holds (see claimJailUID), in its own mount namespace. A VMM escape then reaches neither the other
// actors' disks and snapshots nor their processes.
//
// The chroot mirrors the host paths Firecracker opens, so the API calls keep
// their absolute paths: each path is bind-mounted at the same path under the
// chroot. Per-actor files are owned by the actor's jail uid. Shared read-only
// files (image layers, kernel, guest image, hard-linked golden snapshots) are
// made readable by jailGID, which every jailed VMM shares; a VMM can only reach
// the ones bound into its own chroot.
const (
	jailBaseDir = "/var/lib/ate/jailer"
	jailGID     = 990000
	// Jail uids come from [jailUIDBase, jailUIDBase+jailUIDRange). The base
	// sits far above the ids kubelet hands out to pods with user namespaces,
	// which start at 65536 and grow by 65536 per pod.
	jailUIDBase  = 1 << 30
	jailUIDRange = 1 << 20
)

// jailUIDDir records which jail uid each actor on the node holds: uids/<uid>
// claims a uid and holds the actor's UID, and actors/<actor UID> holds its
// uid. It is on the node, so worker pods on one node never hand out the same
// uid twice.
var jailUIDDir = filepath.Join(jailBaseDir, "uids")

// claimJailUID returns the jail uid the actor holds, claiming a free one if it
// holds none. No two actors on the node hold the same uid, so a VMM escape
// can't signal or ptrace another actor's VMM.
func claimJailUID(actorUID string) (uint32, error) {
	if uid, ok := jailUID(actorUID); ok {
		return uid, nil
	}
	for _, d := range []string{"uids", "actors"} {
		if err := os.MkdirAll(filepath.Join(jailUIDDir, d), 0o700); err != nil {
			return 0, err
		}
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(actorUID))
	start := h.Sum32()
	for i := uint32(0); i < jailUIDRange; i++ {
		uid := jailUIDBase + (start+i)%jailUIDRange
		f, err := os.OpenFile(filepath.Join(jailUIDDir, "uids", strconv.FormatUint(uint64(uid), 10)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("claiming jail uid: %w", err)
		}
		_, werr := f.WriteString(actorUID)
		if err := errors.Join(werr, f.Close()); err != nil {
			return 0, fmt.Errorf("claiming jail uid: %w", err)
		}
		if err := os.WriteFile(filepath.Join(jailUIDDir, "actors", actorUID), []byte(strconv.FormatUint(uint64(uid), 10)), 0o600); err != nil {
			return 0, fmt.Errorf("recording jail uid: %w", err)
		}
		return uid, nil
	}
	return 0, errors.New("no free jail uid on this node")
}

// jailUID returns the jail uid the actor holds, if any.
func jailUID(actorUID string) (uint32, bool) {
	b, err := os.ReadFile(filepath.Join(jailUIDDir, "actors", actorUID))
	if err != nil {
		return 0, false
	}
	uid, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(uid), true
}

// jailUIDInt is the actor's jail uid as an int, or 0 if it holds none.
func jailUIDInt(actorUID string) int {
	uid, _ := jailUID(actorUID)
	return int(uid)
}

// releaseJailUID frees the actor's jail uid once its VMM is gone.
func releaseJailUID(actorUID string) error {
	uid, ok := jailUID(actorUID)
	if !ok {
		return nil
	}
	err := os.Remove(filepath.Join(jailUIDDir, "uids", strconv.FormatUint(uint64(uid), 10)))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	err = os.Remove(filepath.Join(jailUIDDir, "actors", actorUID))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// jailerCapabilities are what the worker needs to run the jailer: CAP_MKNOD
// (27) for /dev/kvm and /dev/net/tun in the chroot, CAP_SYS_CHROOT (18) to
// pivot into it, and CAP_KILL (5) to stop a VMM running as another uid.
var jailerCapabilities = map[string]uint{"CAP_MKNOD": 27, "CAP_SYS_CHROOT": 18, "CAP_KILL": 5}

// readProcStatus reads the worker's /proc/self/status; tests replace it.
var readProcStatus = func() ([]byte, error) { return os.ReadFile("/proc/self/status") }

// checkJailerCapabilities fails clearly when the worker can't run the jailer,
// for example after ate-controller is rolled back to a version that doesn't
// grant these capabilities to pools whose SandboxConfig has a jailer asset.
func checkJailerCapabilities(status []byte) error {
	var eff uint64
	found := false
	for _, line := range strings.Split(string(status), "\n") {
		if v, ok := strings.CutPrefix(line, "CapEff:"); ok {
			var err error
			if eff, err = strconv.ParseUint(strings.TrimSpace(v), 16, 64); err != nil {
				return fmt.Errorf("parsing CapEff: %w", err)
			}
			found = true
		}
	}
	if !found {
		return errors.New("no CapEff in /proc/self/status")
	}
	var missing []string
	for name, bit := range jailerCapabilities {
		if eff&(1<<bit) == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return apierror.FailedPrecondition("the SandboxConfig has a jailer asset, but this worker lacks %s; ate-controller grants them to such pools, so check that it is up to date", strings.Join(missing, ", "))
	}
	return nil
}

// jailDir is the jailer's directory for one VMM: <base>/<exec name>/<id>.
// The chroot is its root subdirectory.
func jailDir(fcBinary, actorUID string) string {
	return filepath.Join(jailBaseDir, filepath.Base(fcBinary), actorUID)
}

func jailRoot(fcBinary, actorUID string) string {
	return filepath.Join(jailDir(fcBinary, actorUID), "root")
}

const (
	snapshotStageDirName = "fc-snapshot-stage"
	restoreMemDirName    = "fc-restore-mem"
)

// snapshotStageDir is where a jailed VMM writes snapshots. It stays for the
// VM's life, unlike checkpoint_dir, which is recreated before each snapshot
// and so can't stay bind-mounted. Placing it beside checkpoint_dir keeps it on
// the same filesystem (typically tmpfs) so finalizing the snapshot is an O(1)
// rename rather than writing gigabytes of guest RAM to the node boot disk and
// copying across filesystems.
func snapshotStageDir(actorRootDir, checkpointDir string) string {
	return siblingTempDir(actorRootDir, checkpointDir, snapshotStageDirName)
}

// restoreMemDir holds the per-actor decompressed sparse memory-ranges while a
// microVM restored from a compressed snapshot is awake. It lives beside
// checkpoint_dir (on tmpfs) and is removed on teardown or failed activation.
func restoreMemDir(actorRootDir, checkpointDir string) string {
	return siblingTempDir(actorRootDir, checkpointDir, restoreMemDirName)
}

func siblingTempDir(actorRootDir, checkpointDir, name string) string {
	if checkpointDir != "" {
		clean := filepath.Clean(checkpointDir)
		parent := filepath.Dir(clean)
		if parent != "/" && parent != "." && parent != clean {
			return filepath.Join(parent, name)
		}
	}
	if actorRootDir == "" {
		return ""
	}
	return filepath.Join(filepath.Clean(actorRootDir), name)
}

// jailLaunch selects the jailer for one VMM launch.
type jailLaunch struct {
	jailer string
	uid    uint32
	spec   jailSpec
}

// owner returns the uid and gid the actor's tap must belong to: the jail's
// when jailed, else the worker's own.
func (j *jailLaunch) owner(actorUID string) (int, int) {
	if j == nil {
		return os.Geteuid(), os.Getegid()
	}
	return int(j.uid), jailGID
}

// newJailLaunch returns the jail for a VMM, or nil when the SandboxConfig has
// no jailer asset. rw are the actor's own directories; ro are the kernel, the
// guest image, restoreDir if set, and the directories of drives outside rw.
func newJailLaunch(jailer, actorUID, actorRootDir, checkpointDir, upperDir, kernel, image, restoreDir, restoreMemDirPath string, drivePaths []string) (*jailLaunch, error) {
	if jailer == "" {
		return nil, nil
	}
	status, err := readProcStatus()
	if err != nil {
		return nil, err
	}
	if err := checkJailerCapabilities(status); err != nil {
		return nil, err
	}
	uid, err := claimJailUID(actorUID)
	if err != nil {
		return nil, err
	}
	stageDir := snapshotStageDir(actorRootDir, checkpointDir)
	spec := jailSpec{
		rw:            []string{kata.VMDir(actorUID), upperDir, stageDir},
		ro:            []string{kernel, image, restoreDir, restoreMemDirPath},
		snapshotStage: stageDir,
	}
	for _, p := range drivePaths {
		if !slices.ContainsFunc(spec.rw, func(d string) bool { return strings.HasPrefix(p, d+"/") }) {
			if strings.HasSuffix(p, ".erofs") {
				// Flat EROFS images (e.g., from a read-only FUSE image provider)
				// are self-contained files; bind only the image itself so the
				// jailed VMM cannot see other actors' images in the same mount.
				spec.ro = append(spec.ro, p)
			} else {
				spec.ro = append(spec.ro, filepath.Dir(p))
			}
		}
	}
	return &jailLaunch{jailer: jailer, uid: uid, spec: spec}, nil
}

// teardownActorJails removes the actor's jails under every exec name.
func teardownActorJails(actorUID string) error {
	dirs, err := filepath.Glob(filepath.Join(jailBaseDir, "*", actorUID))
	if err != nil {
		return err
	}
	var errs []error
	for _, d := range dirs {
		errs = append(errs, teardownJailDir(d))
	}
	if errors.Join(errs...) == nil {
		errs = append(errs, releaseJailUID(actorUID))
	}
	return errors.Join(errs...)
}

// jailSpec lists the host paths a jailed VMM opens.
type jailSpec struct {
	// rw are per-actor directories the VMM writes to.
	rw []string
	// ro are shared files or directories the VMM only reads.
	ro []string
	// snapshotStage is the per-actor snapshot staging directory inside rw.
	// prepareJail resets it before granting jail access so stale files from
	// a crashed worker or previous jailed VMM cannot survive a restart.
	snapshotStage string
}

// prepareJail builds the actor's chroot. It replaces any chroot left from an
// earlier run.
func prepareJail(fcBinary, actorUID string, uid uint32, spec jailSpec) error {
	if err := teardownJail(fcBinary, actorUID); err != nil {
		return err
	}
	if spec.snapshotStage != "" {
		if err := os.RemoveAll(spec.snapshotStage); err != nil {
			return fmt.Errorf("resetting %s: %w", spec.snapshotStage, err)
		}
	}
	root := jailRoot(fcBinary, actorUID)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("creating jail root: %w", err)
	}
	for _, p := range dedupePaths(spec.rw) {
		if err := os.MkdirAll(p, 0o700); err != nil {
			return fmt.Errorf("creating %s: %w", p, err)
		}
		if err := grantJailRW(p, uid); err != nil {
			return err
		}
		if err := bindIntoJail(root, p, false); err != nil {
			return err
		}
	}
	for _, p := range dedupePaths(spec.ro) {
		if err := grantJailRO(p); err != nil {
			return err
		}
		if err := bindIntoJail(root, p, true); err != nil {
			return err
		}
	}
	return nil
}

// dedupePaths drops empty and repeated paths, and paths under another listed
// directory, which its bind already covers.
func dedupePaths(paths []string) []string {
	var out []string
	sorted := slices.Clone(paths)
	slices.Sort(sorted)
	for _, p := range sorted {
		if p == "" {
			continue
		}
		p = filepath.Clean(p)
		if slices.ContainsFunc(out, func(q string) bool { return p == q || strings.HasPrefix(p, q+"/") }) {
			continue
		}
		out = append(out, p)
	}
	return out
}

// bindIntoJail bind-mounts src at the same path under root.
func bindIntoJail(root, src string, readOnly bool) error {
	fi, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("jail source %s: %w", src, err)
	}
	dst := filepath.Join(root, src)
	if fi.IsDir() {
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_RDONLY, 0o444)
		if err != nil {
			return err
		}
		_ = f.Close()
	}
	if err := unix.Mount(src, dst, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind %s into jail: %w", src, err)
	}
	if readOnly {
		if err := unix.Mount("", dst, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV, ""); err != nil {
			return fmt.Errorf("remount %s read-only in jail: %w", src, err)
		}
	}
	return nil
}

// grantJailRW gives the jail uid the actor's own files under dir. It does not
// cross into other mounts, and leaves hard-linked files to grantJailRO's
// treatment, since their inode is shared with other actors or caches.
func grantJailRW(dir string, uid uint32) error {
	return walkSameDevice(dir, func(path string, st *unix.Stat_t) error {
		if st.Mode&unix.S_IFMT != unix.S_IFDIR && st.Nlink > 1 {
			return grantGroupRead(path, st)
		}
		return os.Lchown(path, int(uid), jailGID)
	})
}

// grantJailRO makes path readable by the jail group, without write access.
func grantJailRO(path string) error {
	return walkSameDevice(path, grantGroupRead)
}

func canSkipGrantGroupRead(st *unix.Stat_t, need uint32) bool {
	if st.Mode&need != need {
		return false
	}
	if st.Gid == jailGID && st.Mode&(need<<3) != need<<3 {
		return false
	}
	if st.Uid >= jailUIDBase && st.Uid < jailUIDBase+jailUIDRange {
		return false
	}
	return true
}

func grantGroupRead(path string, st *unix.Stat_t) error {
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return nil
	}
	// Already world-readable (e.g. read-only FUSE/EROFS image mounts with
	// 0444/0555) and not subject to more restrictive owner/group bits for
	// the jail UID/GID: skip lchown/chmod so read-only filesystems do not
	// fail with EROFS or ENOSYS.
	need := uint32(0o004)
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
		need = 0o005
	}
	if canSkipGrantGroupRead(st, need) {
		return nil
	}
	if err := os.Lchown(path, -1, jailGID); err != nil {
		return err
	}
	mode := st.Mode&0o7777 | (need << 3)
	if st.Uid >= jailUIDBase && st.Uid < jailUIDBase+jailUIDRange {
		mode |= need << 6
	}
	return os.Chmod(path, os.FileMode(mode&0o777)|unixModeBits(mode))
}

func unixModeBits(mode uint32) os.FileMode {
	var m os.FileMode
	if mode&unix.S_ISUID != 0 {
		m |= os.ModeSetuid
	}
	if mode&unix.S_ISGID != 0 {
		m |= os.ModeSetgid
	}
	if mode&unix.S_ISVTX != 0 {
		m |= os.ModeSticky
	}
	return m
}

// walkSameDevice calls fn for root and everything under it on root's device.
func walkSameDevice(root string, fn func(string, *unix.Stat_t) error) error {
	var rootSt unix.Stat_t
	if err := unix.Lstat(root, &rootSt); err != nil {
		return fmt.Errorf("stat %s: %w", root, err)
	}
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			return err
		}
		if st.Dev != rootSt.Dev {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		return fn(path, &st)
	})
}

// teardownJail detaches the actor's binds and removes its jail directory. It
// removes nothing while a bind is still mounted, since removal would reach
// through it into the actor's real files.
func teardownJail(fcBinary, actorUID string) error {
	return teardownJailDir(jailDir(fcBinary, actorUID))
}

func teardownJailDir(dir string) error {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	mounts, err := mountsUnder(dir)
	if err != nil {
		return err
	}
	for _, mp := range mounts {
		if err := unix.Unmount(mp, unix.MNT_DETACH); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOENT) {
			return fmt.Errorf("detaching %s: %w", mp, err)
		}
	}
	if left, err := mountsUnder(dir); err != nil {
		return err
	} else if len(left) > 0 {
		return fmt.Errorf("jail %s still has mounts %v; not removing it", dir, left)
	}
	return os.RemoveAll(dir)
}

// mountsUnder returns the mount points below dir, deepest first.
func mountsUnder(dir string) ([]string, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseMountsUnder(bufio.NewScanner(f), dir)
}

func parseMountsUnder(sc *bufio.Scanner, dir string) ([]string, error) {
	prefix := filepath.Clean(dir) + "/"
	var out []string
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 {
			continue
		}
		mp := unescapeMountPath(fields[4])
		if strings.HasPrefix(mp, prefix) {
			out = append(out, mp)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out, nil
}

// unescapeMountPath undoes mountinfo's octal escapes, such as \040 for space.
func unescapeMountPath(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// jailerArgs returns the jailer command line for one VMM. netnsPath names the
// actor's netns; the jailer closes inherited fds, so it can't be one of its own.
func jailerArgs(fcBinary, actorUID string, uid uint32, netnsPath string, fcArgs []string) []string {
	args := []string{
		"--id", actorUID,
		"--exec-file", fcBinary,
		"--uid", strconv.FormatUint(uint64(uid), 10),
		"--gid", strconv.Itoa(jailGID),
		"--chroot-base-dir", jailBaseDir,
		"--netns", netnsPath,
		"--",
	}
	// The jailer passes --id to Firecracker itself, which rejects a second one.
	for i := 0; i < len(fcArgs); i++ {
		if fcArgs[i] == "--id" {
			i++
			continue
		}
		args = append(args, fcArgs[i])
	}
	return args
}

// commandInJail prepares the jailer command. The jailer joins the actor's netns,
// chroots, drops to the jail uid, and execs Firecracker in place, so the
// returned process is the VMM. The caller must invoke cleanup after Start.
func commandInJail(jailerBinary, fcBinary, actorUID string, uid uint32, fcArgs []string, actorNetNS netns.Handle, baseAttr *syscall.SysProcAttr) (*exec.Cmd, func(), error) {
	if actorNetNS < 0 {
		return nil, nil, errors.New("invalid actor netns handle")
	}
	// The worker keeps the handle open for the actor's life, so the jailer
	// can open it through the worker's fd table.
	netnsPath := fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), int(actorNetNS))
	cmd := exec.Command(jailerBinary, jailerArgs(fcBinary, actorUID, uid, netnsPath, fcArgs)...)
	if baseAttr != nil {
		attr := *baseAttr
		cmd.SysProcAttr = &attr
	}
	return cmd, func() {}, nil
}

// jailSnapshotStage returns where the actor's jailed VMM writes snapshots, or
// "" when the VMM is not jailed.
func (p actorBootParams) jailSnapshotStage() string {
	if p.assetPaths[assetJailer] == "" {
		return ""
	}
	return snapshotStageDir(p.actorDirs.GetRootDir(), p.actorDirs.GetCheckpointDir())
}

// jailed reports whether the actor's VMM runs under the jailer.
func (ra *runningActor) jailed() bool {
	return ra != nil && ra.snapshotStage != ""
}

// reclaimFromJail gives every file under dir back to the root user. A checkpoint
// hard-links the actor's disks, which the jailed VMM owned, so after the VMM
// exits they must be readable by root without DAC_OVERRIDE for the upload. A
// later restore under the jailer hands them back to the jail uid.
func reclaimFromJail(dir string) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Uid == 0 {
			return nil
		}
		// Keep the group: shared files hard-linked into a snapshot stay
		// readable by other jailed VMMs through jailGID.
		return os.Lchown(path, 0, -1)
	})
}
