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

// FORK-ONLY(substrate-rl): conformance and property tests linking Firecracker
// jail helpers to the Lean 4 model in _fork/formal/lean/SubstrateFormal/Jail.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
	"go.ate.dev/substrate/internal/roottest"
	"golang.org/x/sys/unix"
	"pgregory.net/rapid"
)

type rlJailGoldenTable struct {
	SchemaVersion int `json:"schema_version"`
	Constants     struct {
		JailBaseDir          string `json:"jail_base_dir"`
		JailGID              uint32 `json:"jail_gid"`
		JailUIDBase          uint32 `json:"jail_uid_base"`
		JailUIDRange         uint32 `json:"jail_uid_range"`
		ProjIDBase           uint32 `json:"proj_id_base"`
		ProjIDRange          uint32 `json:"proj_id_range"`
		SnapshotStageDirName string `json:"snapshot_stage_dir_name"`
	} `json:"constants"`
	SnapshotStageCases []struct {
		ActorRootDir  string `json:"actor_root_dir"`
		CheckpointDir string `json:"checkpoint_dir"`
		Want          string `json:"want"`
	} `json:"snapshot_stage_cases"`
	DedupeCases []struct {
		Input []string `json:"input"`
		Want  []string `json:"want"`
	} `json:"dedupe_cases"`
	SpecCases []struct {
		Name          string   `json:"name"`
		ActorUID      string   `json:"actor_uid"`
		ActorRootDir  string   `json:"actor_root_dir"`
		CheckpointDir string   `json:"checkpoint_dir"`
		UpperDir      string   `json:"upper_dir"`
		Kernel        string   `json:"kernel"`
		Image         string   `json:"image"`
		RestoreDir    string   `json:"restore_dir"`
		Drives        []string `json:"drives"`
		WantRW        []string `json:"want_rw"`
		WantRO        []string `json:"want_ro"`
		WantStage     string   `json:"want_stage"`
		OtherPrivate  []string `json:"other_private"`
		Disjoint      bool     `json:"disjoint"`
	} `json:"spec_cases"`
	DACCases []struct {
		Name      string `json:"name"`
		Kind      string `json:"kind"`
		UID       uint32 `json:"uid"`
		GID       uint32 `json:"gid"`
		Mode      uint32 `json:"mode"`
		Nlink     uint64 `json:"nlink"`
		ActorUID  uint32 `json:"actor_uid"`
		CanSkipRO bool   `json:"can_skip_ro"`
		ROUID     uint32 `json:"ro_uid"`
		ROGID     uint32 `json:"ro_gid"`
		ROMode    uint32 `json:"ro_mode"`
		RWUID     uint32 `json:"rw_uid"`
		RWGID     uint32 `json:"rw_gid"`
		RWMode    uint32 `json:"rw_mode"`
	} `json:"dac_cases"`
}

func loadRLJailGolden(t *testing.T) rlJailGoldenTable {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "rl_jail_model.golden.json"))
	if err != nil {
		t.Fatalf("reading golden table: %v", err)
	}
	var tbl rlJailGoldenTable
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&tbl); err != nil {
		t.Fatalf("decoding golden table: %v", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		t.Fatalf("unexpected trailing data in golden table: %v", err)
	}
	if tbl.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", tbl.SchemaVersion)
	}
	if len(tbl.SnapshotStageCases) == 0 || len(tbl.DedupeCases) == 0 ||
		len(tbl.SpecCases) == 0 || len(tbl.DACCases) == 0 {
		t.Fatalf("unexpected golden table counts: stage=%d dedupe=%d spec=%d dac=%d",
			len(tbl.SnapshotStageCases), len(tbl.DedupeCases), len(tbl.SpecCases),
			len(tbl.DACCases))
	}
	return tbl
}

func rlCheckExecutableEnv(t *testing.T, envName string) string {
	t.Helper()
	bin := os.Getenv(envName)
	if bin == "" {
		return ""
	}
	info, err := os.Stat(bin)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		t.Fatalf("%s=%q is missing or not an executable regular file: %v", envName, bin, err)
	}
	return bin
}

func rlExtractFailingTraceLine(stderr string, lines []string) string {
	const marker = "line "
	idx := strings.Index(stderr, marker)
	if idx < 0 {
		return ""
	}
	rest := stderr[idx+len(marker):]
	colon := strings.IndexByte(rest, ':')
	if colon <= 0 {
		return ""
	}
	n, err := strconv.Atoi(rest[:colon])
	if err != nil || n < 1 || n > len(lines) {
		return ""
	}
	return fmt.Sprintf("\nfailing record (line %d): %s", n, lines[n-1])
}

func runRLJailTraceCheck(t *testing.T, name string, records []map[string]any) {
	t.Helper()
	bin := rlCheckExecutableEnv(t, "ATE_LEAN_TRACE_CHECK_BIN")
	if len(records) == 0 {
		t.Fatalf("trace %s has no records", name)
	}
	var buf bytes.Buffer
	lines := make([]string, 0, len(records))
	for i, rec := range records {
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("encoding trace %s record %d: %v", name, i, err)
		}
		lines = append(lines, string(raw))
		buf.Write(raw)
		buf.WriteByte('\n')
	}
	tracePath := filepath.Join(t.TempDir(), name+".ndjson")
	if err := os.WriteFile(tracePath, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("writing trace %s: %v", tracePath, err)
	}
	if bin == "" {
		// Log rather than skip or fail: Go-side assertions and NDJSON encoding
		// already ran, and standard Go test jobs do not install Lean.
		t.Logf("ATE_LEAN_TRACE_CHECK_BIN unset; not running trace_check jail on %s (%d records)", name, len(records))
		return
	}
	cmd := exec.CommandContext(t.Context(), bin, "jail", tracePath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := rlExtractFailingTraceLine(stderr.String(), lines)
		t.Fatalf("trace_check jail %s failed: %v\nstdout: %s\nstderr: %s%s",
			tracePath, err, stdout.String(), stderr.String(), detail)
	}
	wantOut := fmt.Sprintf("ok: %s (%d records)\n", tracePath, len(records))
	if stdout.String() != wantOut {
		t.Fatalf("trace_check jail %s stdout = %q, want %q (stderr=%q)",
			tracePath, stdout.String(), wantOut, stderr.String())
	}
}

func rlNonEmptyStrings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func rlPathIsPrefix(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if ca == "/" {
		return strings.HasPrefix(cb, "/")
	}
	return ca == cb || strings.HasPrefix(cb, ca+"/")
}

func rlPathsOverlap(a, b string) bool {
	return rlPathIsPrefix(a, b) || rlPathIsPrefix(b, a)
}

func rlStatToInodeRecord(st *unix.Stat_t) map[string]any {
	kind := "other"
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		kind = "reg"
	case unix.S_IFDIR:
		kind = "dir"
	case unix.S_IFLNK:
		kind = "symlink"
	case unix.S_IFIFO:
		kind = "fifo"
	}
	return map[string]any{
		"kind":  kind,
		"uid":   st.Uid,
		"gid":   st.Gid,
		"mode":  st.Mode & 0o7777,
		"nlink": uint64(st.Nlink),
	}
}

func rlFindCollidingActorUIDs(t *testing.T) (string, string) {
	t.Helper()
	seen := make(map[uint32]string, 4096)
	for i := range 20000 {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012x", i)
		h := fnv.New32a()
		_, _ = h.Write([]byte(id))
		slot := h.Sum32() % jailUIDRange
		if prev, ok := seen[slot]; ok {
			return prev, id
		}
		seen[slot] = id
	}
	t.Fatal("failed to find two actor UUIDs in the same FNV-1a slot")
	return "", ""
}

func TestRLLeanJailGoldenConformance(t *testing.T) {
	tbl := loadRLJailGolden(t)
	c := tbl.Constants
	if c.JailBaseDir != jailBaseDir {
		t.Errorf("jail_base_dir = %q, want %q", c.JailBaseDir, jailBaseDir)
	}
	if c.JailGID != jailGID {
		t.Errorf("jail_gid = %d, want %d", c.JailGID, jailGID)
	}
	if c.JailUIDBase != jailUIDBase {
		t.Errorf("jail_uid_base = %d, want %d", c.JailUIDBase, jailUIDBase)
	}
	if c.JailUIDRange != jailUIDRange {
		t.Errorf("jail_uid_range = %d, want %d", c.JailUIDRange, jailUIDRange)
	}
	if c.ProjIDBase == 0 || c.ProjIDRange == 0 {
		t.Errorf("invalid project ID range: base=%d range=%d", c.ProjIDBase, c.ProjIDRange)
	}
	if c.SnapshotStageDirName != snapshotStageDirName {
		t.Errorf("snapshot_stage_dir_name = %q, want %q", c.SnapshotStageDirName, snapshotStageDirName)
	}

	var records []map[string]any
	for _, tc := range tbl.SnapshotStageCases {
		got := snapshotStageDir(tc.ActorRootDir, tc.CheckpointDir)
		if got != tc.Want {
			t.Errorf("snapshotStageDir(%q, %q) = %q, want %q", tc.ActorRootDir, tc.CheckpointDir, got, tc.Want)
		}
		records = append(records, map[string]any{
			"op":             "snapshot_stage",
			"actor_root_dir": tc.ActorRootDir,
			"checkpoint_dir": tc.CheckpointDir,
			"expect":         got,
		})
	}

	for _, tc := range tbl.DedupeCases {
		got := dedupePaths(tc.Input)
		if got == nil {
			got = []string{}
		}
		if !slices.Equal(got, tc.Want) {
			t.Errorf("dedupePaths(%v) = %v, want %v", tc.Input, got, tc.Want)
		}
		records = append(records, map[string]any{
			"op":     "dedupe_paths",
			"input":  tc.Input,
			"expect": got,
		})
	}

	useTempJailState(t, "000001ffffffffff")
	for _, tc := range tbl.SpecCases {
		jl, err := newJailLaunch(
			"/bin/jailer", tc.ActorUID, tc.ActorRootDir, tc.CheckpointDir,
			tc.UpperDir, tc.Kernel, tc.Image, tc.RestoreDir, tc.Drives,
		)
		if err != nil {
			t.Fatalf("spec case %s: newJailLaunch: %v", tc.Name, err)
		}
		gotRW := rlNonEmptyStrings(jl.spec.rw)
		gotRO := rlNonEmptyStrings(jl.spec.ro)
		if !slices.Equal(gotRW, tc.WantRW) {
			t.Errorf("spec case %s: rw = %v, want %v", tc.Name, gotRW, tc.WantRW)
		}
		if !slices.Equal(gotRO, tc.WantRO) {
			t.Errorf("spec case %s: ro = %v, want %v", tc.Name, gotRO, tc.WantRO)
		}
		if jl.spec.snapshotStage != tc.WantStage {
			t.Errorf("spec case %s: snapshotStage = %q, want %q", tc.Name, jl.spec.snapshotStage, tc.WantStage)
		}
		if !tc.Disjoint {
			t.Errorf("spec case %s: expected disjoint=true in golden table", tc.Name)
		}
		for _, m := range slices.Concat(gotRW, gotRO) {
			for _, priv := range tc.OtherPrivate {
				if rlPathsOverlap(m, priv) {
					t.Errorf("spec case %s: mount %q overlaps private path %q", tc.Name, m, priv)
				}
			}
		}
		records = append(records, map[string]any{
			"op":             "spec_disjoint",
			"rw":             gotRW,
			"ro":             gotRO,
			"snapshot_stage": jl.spec.snapshotStage,
			"private":        tc.OtherPrivate,
			"expect_ok":      tc.Disjoint,
		})
	}

	for _, tc := range tbl.DACCases {
		need := uint32(0o004)
		fmtBit := uint32(unix.S_IFREG)
		if tc.Kind == "dir" {
			need = 0o005
			fmtBit = unix.S_IFDIR
		}
		st := unix.Stat_t{
			Uid:  tc.UID,
			Gid:  tc.GID,
			Mode: fmtBit | tc.Mode,
		}
		if got := canSkipGrantGroupRead(&st, need); got != tc.CanSkipRO {
			t.Errorf("dac case %s: canSkipGrantGroupRead = %v, want %v", tc.Name, got, tc.CanSkipRO)
		}
	}

	runRLJailTraceCheck(t, "golden", records)
}

func TestRootRLLeanJailDACConformance(t *testing.T) {
	roottest.Require(t, "chown and chmod files for grantJailRO and grantJailRW conformance")
	tbl := loadRLJailGolden(t)
	base := t.TempDir()

	makeEntry := func(dir, name, kind string, uid, gid, mode uint32, nlink uint64) string {
		t.Helper()
		p := filepath.Join(dir, name)
		switch kind {
		case "dir":
			if err := os.Mkdir(p, 0o700); err != nil {
				t.Fatal(err)
			}
		case "reg":
			if err := os.WriteFile(p, []byte("data"), 0o600); err != nil {
				t.Fatal(err)
			}
			for i := uint64(1); i < nlink; i++ {
				if err := os.Link(p, fmt.Sprintf("%s.link%d", p, i)); err != nil {
					t.Fatal(err)
				}
			}
		default:
			t.Fatalf("unsupported dac case kind %q", kind)
		}
		if err := os.Lchown(p, int(uid), int(gid)); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, os.FileMode(mode&0o777)|unixModeBits(mode)); err != nil {
			t.Fatal(err)
		}
		return p
	}

	var records []map[string]any
	for _, tc := range tbl.DACCases {
		caseDir := filepath.Join(base, tc.Name)
		if err := os.Mkdir(caseDir, 0o700); err != nil {
			t.Fatal(err)
		}

		roPath := makeEntry(caseDir, "ro", tc.Kind, tc.UID, tc.GID, tc.Mode, tc.Nlink)
		if err := grantJailRO(roPath); err != nil {
			t.Fatalf("dac case %s: grantJailRO: %v", tc.Name, err)
		}
		var roSt unix.Stat_t
		if err := unix.Lstat(roPath, &roSt); err != nil {
			t.Fatal(err)
		}
		if roSt.Uid != tc.ROUID || roSt.Gid != tc.ROGID || roSt.Mode&0o7777 != tc.ROMode {
			t.Errorf("dac case %s: grantJailRO = %d:%d %04o, want %d:%d %04o",
				tc.Name, roSt.Uid, roSt.Gid, roSt.Mode&0o7777, tc.ROUID, tc.ROGID, tc.ROMode)
		}
		records = append(records, map[string]any{
			"op":        "dac_stat",
			"access":    "ro",
			"actor_uid": tc.ActorUID,
			"inode":     rlStatToInodeRecord(&roSt),
		})

		rwPath := makeEntry(caseDir, "rw", tc.Kind, tc.UID, tc.GID, tc.Mode, tc.Nlink)
		if err := grantJailRW(rwPath, tc.ActorUID); err != nil {
			t.Fatalf("dac case %s: grantJailRW: %v", tc.Name, err)
		}
		var rwSt unix.Stat_t
		if err := unix.Lstat(rwPath, &rwSt); err != nil {
			t.Fatal(err)
		}
		if rwSt.Uid != tc.RWUID || rwSt.Gid != tc.RWGID || rwSt.Mode&0o7777 != tc.RWMode {
			t.Errorf("dac case %s: grantJailRW = %d:%d %04o, want %d:%d %04o",
				tc.Name, rwSt.Uid, rwSt.Gid, rwSt.Mode&0o7777, tc.RWUID, tc.RWGID, tc.RWMode)
		}
		records = append(records, map[string]any{
			"op":        "dac_stat",
			"access":    "rw",
			"actor_uid": tc.ActorUID,
			"inode":     rlStatToInodeRecord(&rwSt),
		})
	}

	runRLJailTraceCheck(t, "dac-root", records)
}

func rlDrawUUID(rt *rapid.T, label string) string {
	hi := rapid.Uint64().Draw(rt, label+"_hi")
	lo := rapid.Uint64().Draw(rt, label+"_lo")
	return fmt.Sprintf("%08x-%04x-4%03x-%04x-%012x",
		uint32(hi>>32),
		uint16(hi>>16),
		uint16(hi&0x0fff),
		uint16(0x8000|((lo>>48)&0x3fff)),
		lo&0xffffffffffff,
	)
}

func rlAssertJailerArgs(t *testing.T, fcBin, actorUID string, uid uint32, netnsPath string, fcArgs, wantForwarded []string) {
	t.Helper()
	got := jailerArgs(fcBin, actorUID, uid, netnsPath, fcArgs)
	want := slices.Concat([]string{
		"--id", actorUID,
		"--exec-file", fcBin,
		"--uid", strconv.FormatUint(uint64(uid), 10),
		"--gid", strconv.Itoa(jailGID),
		"--chroot-base-dir", jailBaseDir,
		"--netns", netnsPath,
		"--",
	}, wantForwarded)
	if !slices.Equal(got, want) {
		t.Errorf("jailerArgs = %v, want %v", got, want)
	}
}

func TestRLJailSpecDisjointProperty(t *testing.T) {
	_ = rlCheckExecutableEnv(t, "ATE_LEAN_TRACE_CHECK_BIN")
	useTempJailState(t, "000001ffffffffff")
	c1, c2 := rlFindCollidingActorUIDs(t)
	stateBase := t.TempDir()
	trial := 0
	iters := 0
	var records []map[string]any

	rapid.Check(t, func(rt *rapid.T) {
		trial++
		jailUIDDir = filepath.Join(stateBase, strconv.Itoa(trial))

		var actorA, actorB string
		if rapid.IntRange(0, 3).Draw(rt, "collide") == 0 {
			actorA, actorB = c1, c2
		} else {
			actorA = rlDrawUUID(rt, "actor_a")
			actorB = rlDrawUUID(rt, "actor_b")
			if actorA == actorB {
				if strings.HasSuffix(actorB, "0") {
					actorB = actorB[:len(actorB)-1] + "1"
				} else {
					actorB = actorB[:len(actorB)-1] + "0"
				}
			}
		}

		rootA := "/var/lib/ate/actors/" + actorA
		upperA := rootA + "/rootfs-upper"
		ckptA := ""
		if rapid.Bool().Draw(rt, "with_ckpt") {
			ckptA = "/var/lib/ate/snapshots/" + actorA + "/checkpoint-state"
			if rapid.Bool().Draw(rt, "ckpt_trailing_slash") {
				ckptA += "/"
			}
		}
		restoreA := ""
		if rapid.Bool().Draw(rt, "with_restore") {
			restoreA = "/var/lib/ate/snapshots/" + actorA + "/restore-state"
		}
		kernelA := rootA + "/sandbox-assets/kata-kernel"
		imageA := rootA + "/sandbox-assets/kata-image"

		var drives []string
		var wantVMDKDirs []string
		if rapid.Bool().Draw(rt, "with_upper_drive") {
			drives = append(drives, upperA+"/upper.ext4")
		}
		withSibling := rapid.Bool().Draw(rt, "with_sibling_upper")
		siblingDir := upperA + "2"
		if withSibling {
			drives = append(drives, siblingDir+"/disk.ext4")
		}
		nVMDK := rapid.IntRange(0, 3).Draw(rt, "n_vmdk")
		for i := range nVMDK {
			key := rapid.StringMatching(`[a-f0-9]{4,8}`).Draw(rt, fmt.Sprintf("vmdk_%d", i))
			dir := "/var/lib/ate/image-cache/vmdk/" + key
			drives = append(drives, dir+"/image.vmdk")
			wantVMDKDirs = append(wantVMDKDirs, dir)
		}
		withErofs := rapid.Bool().Draw(rt, "with_erofs")
		erofsA := "/var/lib/ate/nydus-erofs/" + actorA + ".erofs"
		if withErofs {
			drives = append(drives, erofsA)
		}

		jlA, err := newJailLaunch("/bin/jailer", actorA, rootA, ckptA, upperA, kernelA, imageA, restoreA, drives)
		if err != nil {
			rt.Fatalf("newJailLaunch(A): %v", err)
		}
		rootB := "/var/lib/ate/actors/" + actorB
		jlB, err := newJailLaunch("/bin/jailer", actorB, rootB,
			"/var/lib/ate/snapshots/"+actorB+"/checkpoint-state",
			rootB+"/rootfs-upper", rootB+"/sandbox-assets/kata-kernel",
			rootB+"/sandbox-assets/kata-image", "", nil)
		if err != nil {
			rt.Fatalf("newJailLaunch(B): %v", err)
		}

		if jlA.uid == jlB.uid {
			rt.Fatalf("actors %s and %s received identical uid %d", actorA, actorB, jlA.uid)
		}
		for _, u := range []uint32{jlA.uid, jlB.uid} {
			if u < jailUIDBase || u >= jailUIDBase+jailUIDRange {
				rt.Fatalf("uid %d outside [%d, %d)", u, jailUIDBase, jailUIDBase+jailUIDRange)
			}
		}
		if jlA.spec.snapshotStage == "" {
			rt.Fatalf("snapshotStage is empty for rootA=%q ckptA=%q", rootA, ckptA)
		}
		if !slices.Contains(jlA.spec.ro, kernelA) || !slices.Contains(jlA.spec.ro, imageA) {
			rt.Fatalf("spec.ro = %v, missing kernel %q or image %q", jlA.spec.ro, kernelA, imageA)
		}
		if restoreA != "" && !slices.Contains(jlA.spec.ro, restoreA) {
			rt.Fatalf("spec.ro = %v, missing restoreDir %q", jlA.spec.ro, restoreA)
		}
		if slices.Contains(jlA.spec.ro, upperA) {
			rt.Fatalf("spec.ro = %v, must omit writable upperDir %q", jlA.spec.ro, upperA)
		}
		if withSibling && !slices.Contains(jlA.spec.ro, siblingDir) {
			rt.Fatalf("spec.ro = %v, missing sibling drive dir %q", jlA.spec.ro, siblingDir)
		}
		for _, dir := range wantVMDKDirs {
			if !slices.Contains(jlA.spec.ro, dir) {
				rt.Fatalf("spec.ro = %v, missing vmdk dir %q", jlA.spec.ro, dir)
			}
		}
		if withErofs {
			if !slices.Contains(jlA.spec.ro, erofsA) {
				rt.Fatalf("spec.ro = %v, missing %q", jlA.spec.ro, erofsA)
			}
			if slices.Contains(jlA.spec.ro, "/var/lib/ate/nydus-erofs") {
				rt.Fatalf("spec.ro = %v, bound shared erofs parent directory", jlA.spec.ro)
			}
		}

		privB := []string{
			kata.VMDir(actorB),
			rootB,
			"/var/lib/ate/snapshots/" + actorB,
			"/var/lib/ate/nydus-erofs/" + actorB + ".erofs",
		}
		rwA := rlNonEmptyStrings(jlA.spec.rw)
		roA := rlNonEmptyStrings(jlA.spec.ro)
		for _, m := range slices.Concat(rwA, roA, []string{jlA.spec.snapshotStage}) {
			for _, p := range privB {
				if rlPathsOverlap(m, p) {
					rt.Fatalf("actor A mount %q overlaps actor B private path %q", m, p)
				}
			}
		}

		iters++
		records = append(records,
			map[string]any{
				"op":             "snapshot_stage",
				"actor_root_dir": rootA,
				"checkpoint_dir": ckptA,
				"expect":         jlA.spec.snapshotStage,
			},
			map[string]any{
				"op":             "spec_disjoint",
				"rw":             rwA,
				"ro":             roA,
				"snapshot_stage": jlA.spec.snapshotStage,
				"private":        privB,
			},
		)
	})

	if t.Failed() {
		return
	}
	if iters == 0 {
		t.Logf("rapid ran 0 iterations; not running trace_check jail on spec-disjoint-prop")
		return
	}
	runRLJailTraceCheck(t, "spec-disjoint-prop", records)
}

func TestRLJailDedupePathsProperty(t *testing.T) {
	_ = rlCheckExecutableEnv(t, "ATE_LEAN_TRACE_CHECK_BIN")
	cleanSegGen := rapid.SampledFrom([]string{"a", "ab", "a-b", "b", "c", "1", "sub"})
	// Trailing-slash trials keep segment bytes above '/' so pre-clean sorting
	// matches cleaned order; sort-before-clean is tracked in rl_bug_repro_test.go.
	trailingSegGen := rapid.SampledFrom([]string{"a", "ab", "a_b", "b", "c", "1", "sub"})
	iters := 0
	var records []map[string]any

	rapid.Check(t, func(rt *rapid.T) {
		allowTrailing := rapid.Bool().Draw(rt, "allow_trailing")
		segGen := cleanSegGen
		if allowTrailing {
			segGen = trailingSegGen
		}
		n := rapid.IntRange(0, 12).Draw(rt, "n")
		input := make([]string, 0, n)
		cleaned := make([]string, 0, n)
		for i := range n {
			if rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("empty_%d", i)) == 0 {
				input = append(input, "")
				continue
			}
			depth := rapid.IntRange(1, 4).Draw(rt, fmt.Sprintf("depth_%d", i))
			segs := make([]string, depth)
			for d := range depth {
				segs[d] = segGen.Draw(rt, fmt.Sprintf("seg_%d_%d", i, d))
			}
			p := "/" + strings.Join(segs, "/")
			cleaned = append(cleaned, p)
			if allowTrailing && rapid.Bool().Draw(rt, fmt.Sprintf("slash_%d", i)) {
				p += "/"
			}
			input = append(input, p)
		}

		got := dedupePaths(input)
		if got == nil {
			got = []string{}
		}
		if !slices.IsSorted(got) {
			rt.Fatalf("dedupePaths(%v) = %v is not sorted", input, got)
		}
		for i, p := range got {
			if p == "" || p != filepath.Clean(p) || !slices.Contains(cleaned, p) {
				rt.Fatalf("dedupePaths(%v) produced unexpected entry %q", input, p)
			}
			for j := i + 1; j < len(got); j++ {
				if rlPathsOverlap(p, got[j]) {
					rt.Fatalf("dedupePaths(%v) kept overlapping entries %q and %q", input, p, got[j])
				}
			}
		}
		for _, p := range cleaned {
			if !slices.ContainsFunc(got, func(q string) bool { return rlPathIsPrefix(q, p) }) {
				rt.Fatalf("dedupePaths(%v) = %v did not cover %q", input, got, p)
			}
		}
		iters++
		records = append(records, map[string]any{
			"op":     "dedupe_paths",
			"input":  input,
			"expect": got,
		})
	})

	if t.Failed() {
		return
	}
	if iters == 0 {
		t.Logf("rapid ran 0 iterations; not running trace_check jail on dedupe-paths-prop")
		return
	}
	runRLJailTraceCheck(t, "dedupe-paths-prop", records)
}

func TestRLJailUIDAllocProperty(t *testing.T) {
	_ = rlCheckExecutableEnv(t, "ATE_LEAN_TRACE_CHECK_BIN")
	useTempJailState(t, "000001ffffffffff")
	c1, c2 := rlFindCollidingActorUIDs(t)
	actors := []string{
		c1,
		c2,
		"33333333-3333-4333-8333-333333333333",
		"44444444-4444-4444-8444-444444444444",
	}
	stateBase := t.TempDir()
	trial := 0
	iters := 0
	var records []map[string]any

	rapid.Check(t, func(rt *rapid.T) {
		trial++
		jailUIDDir = filepath.Join(stateBase, strconv.Itoa(trial))
		held := make(map[string]uint32)
		last := make(map[string]uint32)
		trialRecords := []map[string]any{{"op": "alloc_reset", "range": "jail_uid"}}

		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for i := range steps {
			actor := rapid.SampledFrom(actors).Draw(rt, fmt.Sprintf("actor_%d", i))
			if rapid.Bool().Draw(rt, fmt.Sprintf("claim_%d", i)) {
				uid, err := claimJailUID(actor)
				if err != nil {
					rt.Fatalf("claimJailUID(%s): %v", actor, err)
				}
				if uid < jailUIDBase || uid >= jailUIDBase+jailUIDRange {
					rt.Fatalf("claimJailUID(%s) = %d, out of range", actor, uid)
				}
				if prev, ok := held[actor]; ok && prev != uid {
					rt.Fatalf("claimJailUID(%s) changed from %d to %d", actor, prev, uid)
				}
				for other, otherUID := range held {
					if other != actor && otherUID == uid {
						rt.Fatalf("actors %s and %s both hold uid %d", actor, other, uid)
					}
				}
				claimPath := filepath.Join(jailUIDDir, "uids", strconv.FormatUint(uint64(uid), 10))
				owner, err := os.ReadFile(claimPath)
				if err != nil || string(owner) != actor {
					rt.Fatalf("uids/%d owner = %q (err=%v), want %q", uid, string(owner), err, actor)
				}
				held[actor] = uid
				last[actor] = uid
				trialRecords = append(trialRecords,
					map[string]any{"op": "alloc", "range": "jail_uid", "action": "claim", "actor": actor, "id": uid},
					map[string]any{"op": "alloc", "range": "jail_uid", "action": "spawn", "actor": actor, "id": uid},
				)
			} else {
				if err := releaseJailUID(actor); err != nil {
					rt.Fatalf("releaseJailUID(%s): %v", actor, err)
				}
				if _, ok := jailUID(actor); ok {
					rt.Fatalf("actor %s still holds a uid after releaseJailUID", actor)
				}
				if uid, ok := held[actor]; ok {
					claimPath := filepath.Join(jailUIDDir, "uids", strconv.FormatUint(uint64(uid), 10))
					if _, err := os.Stat(claimPath); !errors.Is(err, os.ErrNotExist) {
						rt.Fatalf("uids/%d still exists after releaseJailUID(%s): err=%v", uid, actor, err)
					}
					delete(held, actor)
					trialRecords = append(trialRecords,
						map[string]any{"op": "alloc", "range": "jail_uid", "action": "primary_kill", "actor": actor, "ok": true},
						map[string]any{"op": "alloc", "range": "jail_uid", "action": "release", "actor": actor, "id": uid},
					)
				} else if uid, ok := last[actor]; ok {
					trialRecords = append(trialRecords,
						map[string]any{"op": "alloc", "range": "jail_uid", "action": "release", "actor": actor, "id": uid},
					)
				}
			}
		}
		iters++
		records = append(records, trialRecords...)
	})

	if !t.Failed() {
		if iters == 0 {
			t.Logf("rapid ran 0 iterations; not running trace_check jail on uid-alloc-prop")
		} else {
			runRLJailTraceCheck(t, "uid-alloc-prop", records)
		}
	}

	t.Run("concurrent_distinct_actors", func(t *testing.T) {
		jailUIDDir = filepath.Join(stateBase, "concurrent")
		distinct := []string{c1, c2}
		for i := range 14 {
			distinct = append(distinct, fmt.Sprintf("55555555-0000-4000-8000-%012x", i))
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		uids := make([]uint32, len(distinct))
		errs := make([]error, len(distinct))
		for i, actor := range distinct {
			wg.Add(1)
			go func(idx int, id string) {
				defer wg.Done()
				<-start
				uids[idx], errs[idx] = claimJailUID(id)
			}(i, actor)
		}
		close(start)
		wg.Wait()

		seen := make(map[uint32]string, len(distinct))
		for i, actor := range distinct {
			if errs[i] != nil {
				t.Fatalf("claimJailUID(%s): %v", actor, errs[i])
			}
			uid := uids[i]
			if uid < jailUIDBase || uid >= jailUIDBase+jailUIDRange {
				t.Errorf("claimJailUID(%s) = %d, out of range", actor, uid)
			}
			if prev, dup := seen[uid]; dup {
				t.Errorf("actors %s and %s both claimed uid %d", prev, actor, uid)
			}
			seen[uid] = actor
			claimPath := filepath.Join(jailUIDDir, "uids", strconv.FormatUint(uint64(uid), 10))
			owner, err := os.ReadFile(claimPath)
			if err != nil || string(owner) != actor {
				t.Errorf("uids/%d owner = %q (err=%v), want %q", uid, string(owner), err, actor)
			}
		}
		for i, actor := range distinct {
			if err := releaseJailUID(actor); err != nil {
				t.Fatalf("releaseJailUID(%s): %v", actor, err)
			}
			claimPath := filepath.Join(jailUIDDir, "uids", strconv.FormatUint(uint64(uids[i]), 10))
			if _, err := os.Stat(claimPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("uids/%d still exists after releaseJailUID(%s): err=%v", uids[i], actor, err)
			}
		}
	})
}

func rlPOSIXClassBits(procUID, procGID, fileUID, fileGID, mode uint32) uint32 {
	if procUID == fileUID {
		return (mode >> 6) & 0o7
	}
	if procGID == fileGID {
		return (mode >> 3) & 0o7
	}
	return mode & 0o7
}

func TestRLJailCanSkipGrantGroupReadExhaustive(t *testing.T) {
	uids := []uint32{0, 1000, jailUIDBase - 1, jailUIDBase, jailUIDBase + 1, jailUIDBase + jailUIDRange - 1, jailUIDBase + jailUIDRange}
	gids := []uint32{0, 1000, jailGID}
	modes := []uint32{
		0o000,
		0o400, 0o440, 0o444, 0o500, 0o550, 0o555,
		0o600, 0o604, 0o640, 0o644,
		0o700, 0o705, 0o715, 0o745, 0o750, 0o751, 0o755,
	}
	jailReaders := []uint32{jailUIDBase, jailUIDBase + 1, jailUIDBase + jailUIDRange - 1}
	const otherGID uint32 = 65534

	records := make([]map[string]any, 0, len(uids)*len(gids)*len(modes)*2)
	for _, uid := range uids {
		for _, gid := range gids {
			for _, mode := range modes {
				for _, isDir := range []bool{false, true} {
					need := uint32(0o004)
					fmtBit := uint32(unix.S_IFREG)
					st := unix.Stat_t{Uid: uid, Gid: gid, Nlink: 1}
					if isDir {
						need = 0o005
						fmtBit = unix.S_IFDIR
						st.Nlink = 2
					}
					st.Mode = fmtBit | mode
					got := canSkipGrantGroupRead(&st, need)

					// Independent POSIX class check: no jailed reader is the file
					// owner, and both a jailGID reader and a non-group reader
					// receive read (plus search for directories).
					want := true
					for _, readerUID := range jailReaders {
						if readerUID == uid {
							want = false
							break
						}
						jailBits := rlPOSIXClassBits(readerUID, jailGID, uid, gid, mode)
						otherBits := rlPOSIXClassBits(readerUID, otherGID, uid, gid, mode)
						if jailBits&need != need || otherBits&need != need {
							want = false
							break
						}
					}
					if got != want {
						t.Errorf("canSkipGrantGroupRead(uid=%d gid=%d mode=%04o dir=%v) = %v, want %v",
							uid, gid, mode, isDir, got, want)
					}
					records = append(records, map[string]any{
						"op":        "can_skip_ro",
						"inode":     rlStatToInodeRecord(&st),
						"expect_ok": got,
					})
				}
			}
		}
	}

	runRLJailTraceCheck(t, "can-skip-ro", records)
}

func TestRLJailOracleContract(t *testing.T) {
	useTempJailState(t, "000001ffffffffff")
	const (
		actorA = "11111111-1111-4111-8111-111111111111"
		actorB = "22222222-2222-4222-8222-222222222222"
	)
	uidA, err := claimJailUID(actorA)
	if err != nil {
		t.Fatalf("claimJailUID(A): %v", err)
	}
	uidB, err := claimJailUID(actorB)
	if err != nil {
		t.Fatalf("claimJailUID(B): %v", err)
	}
	rlAssertJailerArgs(t, "/bin/firecracker", actorA, uidA, "/run/netns/worker-actor:"+actorA,
		[]string{"--id", actorA, "--level", "Warning"},
		[]string{"--level", "Warning"})
	rlAssertJailerArgs(t, "/bin/firecracker", actorB, uidB, "/run/netns/worker-actor:"+actorB,
		[]string{"--level", "Warning"},
		[]string{"--level", "Warning"})
	if err := releaseJailUID(actorA); err != nil {
		t.Fatalf("releaseJailUID(A): %v", err)
	}
	if err := releaseJailUID(actorB); err != nil {
		t.Fatalf("releaseJailUID(B): %v", err)
	}

	records := []map[string]any{
		{"op": "alloc_reset", "range": "jail_uid"},
		{"op": "alloc", "range": "jail_uid", "action": "claim", "actor": actorA, "id": uidA},
		{"op": "alloc", "range": "jail_uid", "action": "claim", "actor": actorB, "id": uidB},
		{"op": "alloc", "range": "jail_uid", "action": "release", "actor": actorA, "id": uidA},
		{"op": "alloc", "range": "jail_uid", "action": "release", "actor": actorB, "id": uidB},
	}
	runRLJailTraceCheck(t, "oracle-contract", records)
}
