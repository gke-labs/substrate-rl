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

// FORK-ONLY(substrate-rl): property tests for internal/localstorage.

package localstorage

import (
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"go.ate.dev/substrate/internal/leakcheck"
	"golang.org/x/sys/unix"
	"pgregory.net/rapid"
)

type syncFakeQuotaOps struct {
	mu           sync.Mutex
	probeErr     error
	usageErr     error
	tagErr       error
	tagFailDir   string
	limitErr     error
	devs         map[string]uint64
	inUse        map[uint32]bool
	tagged       map[string]uint32
	limits       map[uint32]int64
	lastLimitDir map[uint32]string
}

func newSyncFakeQuotaOps() *syncFakeQuotaOps {
	return &syncFakeQuotaOps{
		devs:         map[string]uint64{},
		inUse:        map[uint32]bool{},
		tagged:       map[string]uint32{},
		limits:       map[uint32]int64{},
		lastLimitDir: map[uint32]string{},
	}
}

func (f *syncFakeQuotaOps) deviceID(dir string) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if dev, ok := f.devs[dir]; ok {
		return dev, nil
	}
	return 1, nil
}

func (f *syncFakeQuotaOps) probe(string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.probeErr
}

func (f *syncFakeQuotaOps) projectHasUsage(_ string, projID uint32) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.usageErr != nil {
		return false, f.usageErr
	}
	return f.inUse[projID], nil
}

func (f *syncFakeQuotaOps) setDirTreeProjectID(dir string, projID uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tagErr != nil && (f.tagFailDir == "" || f.tagFailDir == dir) {
		return f.tagErr
	}
	f.tagged[dir] = projID
	return nil
}

func (f *syncFakeQuotaOps) setProjectLimit(dir string, projID uint32, limitBytes int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.limitErr != nil {
		return f.limitErr
	}
	f.limits[projID] = limitBytes
	f.lastLimitDir[projID] = dir
	return nil
}

func (f *syncFakeQuotaOps) clearErrors() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.probeErr, f.usageErr, f.tagErr, f.limitErr = nil, nil, nil, nil
	f.tagFailDir = ""
}

func preferredProjID(key string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return projIDBase + h.Sum32()%projIDRange
}

func findCollidingQuotaActors(t *testing.T, slot string) (string, string) {
	t.Helper()
	seen := make(map[uint32]string, 4096)
	for i := range 100000 {
		actor := fmt.Sprintf("col-%d", i)
		pid := preferredProjID(actor + "+" + slot)
		if prev, ok := seen[pid]; ok {
			return prev, actor
		}
		seen[pid] = actor
	}
	t.Fatal("failed to find colliding FNV-1a actor keys")
	return "", ""
}

func TestPropertyQuotaManagerLifecycle(t *testing.T) {
	checkFDs := leakcheck.Check(t, leakcheck.WithFDsOnly())
	defer checkFDs()

	// Include prefix-related actor names and an FNV-1a-colliding pair.
	colA, colB := findCollidingQuotaActors(t, "all")
	actors := []string{"a", "a1", colA, colB}
	slots := []string{"all", "upper"}
	injectedErr := errors.New("injected quota failure")

	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		stateDir := filepath.Join(root, "state")
		ops := newSyncFakeQuotaOps()
		mgr := newQuotaManager(stateDir, ops)

		// Model: active (actor+slot) -> assigned project ID, limit, and dirs.
		activeID := map[string]uint32{}
		activeLimit := map[string]int64{}
		activeDirs := map[string][]string{}
		activeDirsExact := map[string]bool{}

		steps := rapid.IntRange(1, 14).Draw(rt, "steps")
		for step := range steps {
			var actor, slot, key string
			if len(activeID) > 0 && rapid.Bool().Draw(rt, fmt.Sprintf("pick_active_%d", step)) {
				key = rapid.SampledFrom(slices.Sorted(maps.Keys(activeID))).Draw(rt, fmt.Sprintf("active_key_%d", step))
				actor, slot, _ = strings.Cut(key, "+")
			} else {
				actor = rapid.SampledFrom(actors).Draw(rt, fmt.Sprintf("actor_%d", step))
				slot = rapid.SampledFrom(slots).Draw(rt, fmt.Sprintf("slot_%d", step))
				key = actor + "+" + slot
			}
			action := rapid.IntRange(0, 9).Draw(rt, fmt.Sprintf("action_%d", step))

			switch action {
			case 0, 1, 2, 3, 4, 5: // Apply (1 or 2 dirs, optional cross-device or injected failure)
				limit := rapid.Int64Range(1, MaxVolumeBytes).Draw(rt, fmt.Sprintf("limit_%d", step))
				nDirs := rapid.SampledFrom([]int{1, 2}).Draw(rt, fmt.Sprintf("ndirs_%d", step))
				gen := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("gen_%d", step))
				dirs := make([]string, nDirs)
				for i := range nDirs {
					dirs[i] = filepath.Join(root, "actors", actor, fmt.Sprintf("%s-g%d-d%d", slot, gen, i))
					ops.devs[dirs[i]] = 1
				}
				crossDev := false
				if nDirs == 2 && rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("xdev_%d", step)) == 0 {
					crossDev = true
					ops.devs[dirs[1]] = 2
				}

				prevID, wasActive := activeID[key]
				if !wasActive && rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("mark_busy_%d", step)) == 0 {
					pid := preferredProjID(key)
					ops.inUse[pid] = true
					if rapid.Bool().Draw(rt, fmt.Sprintf("mark_busy_next_%d", step)) {
						next := projIDBase + (pid-projIDBase+1)%projIDRange
						ops.inUse[next] = true
					}
				}

				failMode := rapid.IntRange(0, 11).Draw(rt, fmt.Sprintf("fail_%d", step))
				ops.clearErrors()
				switch failMode {
				case 8:
					ops.probeErr = injectedErr
				case 9:
					ops.usageErr = injectedErr
				case 10:
					ops.tagErr = injectedErr
					if nDirs == 2 && rapid.Bool().Draw(rt, fmt.Sprintf("tag_second_%d", step)) {
						ops.tagFailDir = dirs[1]
					}
				case 11:
					ops.limitErr = injectedErr
				}
				err := mgr.ApplyDirectoryQuota(actor, slot, dirs, limit)
				ops.clearErrors()

				expectErr := crossDev || failMode == 8 || failMode == 10 || failMode == 11 || (failMode == 9 && !wasActive)
				if expectErr {
					if err == nil {
						rt.Fatalf("step %d: expected error for crossDev=%v failMode=%d wasActive=%v", step, crossDev, failMode, wasActive)
					}
					if crossDev && !errors.Is(err, ErrProjectQuotaUnsupported) {
						rt.Fatalf("step %d: cross-device err = %v, want ErrProjectQuotaUnsupported", step, err)
					}
					if wasActive && !crossDev && (failMode == 10 || failMode == 11) {
						// claimProjectID updates keys/<key> before tagging and setting the limit.
						activeDirsExact[key] = false
					}
					break
				}
				if err != nil {
					rt.Fatalf("step %d: ApplyDirectoryQuota(%q, %q): %v", step, actor, slot, err)
				}
				gotID := ops.tagged[dirs[0]]
				for _, d := range dirs {
					if ops.tagged[d] != gotID {
						rt.Fatalf("step %d: dir %q tagged with %d, want %d", step, d, ops.tagged[d], gotID)
					}
				}
				if gotID < projIDBase || gotID >= projIDBase+projIDRange {
					rt.Fatalf("step %d: projID %d outside [%d, %d)", step, gotID, projIDBase, projIDBase+projIDRange)
				}
				if wasActive && gotID != prevID {
					rt.Fatalf("step %d: re-apply of %q changed projID %d -> %d", step, key, prevID, gotID)
				}
				if !wasActive && ops.inUse[gotID] {
					rt.Fatalf("step %d: fresh claim of %q reused busy projID %d", step, key, gotID)
				}
				if ops.lastLimitDir[gotID] != dirs[0] {
					rt.Fatalf("step %d: setProjectLimit dir = %q, want %q", step, ops.lastLimitDir[gotID], dirs[0])
				}
				activeID[key] = gotID
				activeLimit[key] = limit
				activeDirs[key] = slices.Clone(dirs)
				activeDirsExact[key] = true

			case 6, 7: // Release actor (keep dirs, remove target dirs, or remove parent dir)
				actorDir := filepath.Join(root, "actors", actor)
				rmMode := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("rm_mode_%d", step))
				switch rmMode {
				case 1, 2:
					// Remove every target dir while keeping actorDir so parent fallback runs.
					if children, rerr := os.ReadDir(actorDir); rerr == nil {
						for _, ch := range children {
							_ = os.RemoveAll(filepath.Join(actorDir, ch.Name()))
						}
					}
				case 3:
					_ = os.RemoveAll(actorDir)
				}

				relErrMode := rapid.IntRange(0, 7).Draw(rt, fmt.Sprintf("rel_err_%d", step))
				ops.clearErrors()
				switch relErrMode {
				case 5:
					ops.limitErr = unix.ESRCH
				case 6:
					ops.limitErr = rapid.SampledFrom([]error{unix.EOPNOTSUPP, ErrProjectQuotaUnsupported}).Draw(rt, fmt.Sprintf("rel_soft_%d", step))
				case 7:
					ops.limitErr = injectedErr
				}

				hadActive := false
				for k := range activeID {
					if strings.HasPrefix(k, actor+"+") {
						hadActive = true
						break
					}
				}
				err := mgr.ReleaseActor(actor)
				ops.clearErrors()

				wantRelErr := hadActive && rmMode != 3 && relErrMode == 7
				if wantRelErr {
					if !errors.Is(err, injectedErr) {
						rt.Fatalf("step %d: ReleaseActor(%q) err = %v, want %v", step, actor, err, injectedErr)
					}
				} else if err != nil {
					rt.Fatalf("step %d: ReleaseActor(%q): %v", step, actor, err)
				}

				for k, id := range activeID {
					if strings.HasPrefix(k, actor+"+") {
						if relErrMode <= 4 && rmMode != 3 {
							if ops.limits[id] != 0 {
								rt.Fatalf("step %d: released %q (id %d) kept limit %d", step, k, id, ops.limits[id])
							}
							if (rmMode == 1 || rmMode == 2) && ops.lastLimitDir[id] != actorDir {
								rt.Fatalf("step %d: released %q cleared on %q, want parent %q", step, k, ops.lastLimitDir[id], actorDir)
							}
						}
						delete(activeID, k)
						delete(activeLimit, k)
						delete(activeDirs, k)
						delete(activeDirsExact, k)
					}
				}

			case 8: // Toggle lingering usage on 1-2 consecutive IDs from preferredProjID
				pid := preferredProjID(key)
				busy := rapid.Bool().Draw(rt, fmt.Sprintf("busy_%d", step))
				span := rapid.IntRange(1, 2).Draw(rt, fmt.Sprintf("busy_span_%d", step))
				for i := range span {
					ops.inUse[projIDBase+(pid-projIDBase+uint32(i))%projIDRange] = busy
				}

			case 9: // Restart, no-op apply, invalid token, or unknown release
				switch rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("misc_%d", step)) {
				case 0:
					mgr = newQuotaManager(stateDir, ops)
				case 1:
					nonPos := rapid.Int64Range(math.MinInt64, 0).Draw(rt, fmt.Sprintf("nonpos_%d", step))
					dir := filepath.Join(root, "actors", actor, "noop")
					if err := mgr.ApplyDirectoryQuota(actor, slot, []string{dir}, nonPos); err != nil {
						rt.Fatalf("step %d: ApplyDirectoryQuota(limit=%d): %v", step, nonPos, err)
					}
					if err := mgr.ApplyDirectoryQuota(actor, slot, nil, MinVolumeBytes); err != nil {
						rt.Fatalf("step %d: ApplyDirectoryQuota(empty dirs): %v", step, err)
					}
				case 2:
					bad := rapid.SampledFrom([]string{"", ".", "..", "a/b", "a+b", "../x"}).Draw(rt, fmt.Sprintf("bad_tok_%d", step))
					dir := filepath.Join(root, "actors", "bad", "d")
					if err := mgr.ApplyDirectoryQuota(bad, slot, []string{dir}, MinVolumeBytes); err == nil {
						rt.Fatalf("step %d: accepted invalid actorUID %q", step, bad)
					}
					if err := mgr.ApplyDirectoryQuota(actor, bad, []string{dir}, MinVolumeBytes); err == nil {
						rt.Fatalf("step %d: accepted invalid slot %q", step, bad)
					}
				case 3:
					if err := mgr.ReleaseActor("missing-" + actor); err != nil {
						rt.Fatalf("step %d: ReleaseActor(missing): %v", step, err)
					}
				}
			}

			// Invariants: unique IDs, exact limits, exact keys/ and ids/ match, no temp files.
			byID := make(map[uint32]string, len(activeID))
			for k, id := range activeID {
				if other, dup := byID[id]; dup {
					rt.Fatalf("step %d: projID %d shared by %q and %q", step, id, other, k)
				}
				byID[id] = k
				if ops.limits[id] != activeLimit[k] {
					rt.Fatalf("step %d: %q (id %d) limit = %d, want %d", step, k, id, ops.limits[id], activeLimit[k])
				}
			}
			assertClaimDirsMatch(rt, stateDir, activeID, activeDirs, activeDirsExact, byID)
		}
	})
}

func assertClaimDirsMatch(
	rt *rapid.T,
	stateDir string,
	activeID map[string]uint32,
	activeDirs map[string][]string,
	activeDirsExact map[string]bool,
	byID map[uint32]string,
) {
	rt.Helper()
	keysDir := filepath.Join(stateDir, "keys")
	keyEntries, err := os.ReadDir(keysDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		rt.Fatalf("ReadDir(keys): %v", err)
	}
	if len(keyEntries) != len(activeID) {
		rt.Fatalf("keys/ has %d entries, want %d", len(keyEntries), len(activeID))
	}
	for _, e := range keyEntries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			rt.Fatalf("leftover temp file in keys/: %s", e.Name())
		}
		wantID, ok := activeID[e.Name()]
		if !ok {
			rt.Fatalf("unexpected key claim %q", e.Name())
		}
		raw, err := os.ReadFile(filepath.Join(keysDir, e.Name()))
		if err != nil {
			rt.Fatalf("ReadFile(keys/%s): %v", e.Name(), err)
		}
		lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		if len(lines) == 0 || lines[0] != strconv.FormatUint(uint64(wantID), 10) {
			rt.Fatalf("keys/%s id line = %q, want %d", e.Name(), string(raw), wantID)
		}
		if activeDirsExact[e.Name()] && !slices.Equal(lines[1:], activeDirs[e.Name()]) {
			rt.Fatalf("keys/%s dirs = %v, want %v", e.Name(), lines[1:], activeDirs[e.Name()])
		}
	}

	idsDir := filepath.Join(stateDir, "ids")
	idEntries, err := os.ReadDir(idsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		rt.Fatalf("ReadDir(ids): %v", err)
	}
	if len(idEntries) != len(byID) {
		rt.Fatalf("ids/ has %d entries, want %d", len(idEntries), len(byID))
	}
	for _, e := range idEntries {
		n, err := strconv.ParseUint(e.Name(), 10, 32)
		if err != nil {
			rt.Fatalf("non-numeric id claim %q: %v", e.Name(), err)
		}
		wantKey, ok := byID[uint32(n)]
		if !ok {
			rt.Fatalf("orphaned id claim %q", e.Name())
		}
		raw, err := os.ReadFile(filepath.Join(idsDir, e.Name()))
		if err != nil {
			rt.Fatalf("ReadFile(ids/%s): %v", e.Name(), err)
		}
		if string(raw) != wantKey {
			rt.Fatalf("ids/%s owner = %q, want %q", e.Name(), raw, wantKey)
		}
	}
}

func TestQuotaManagerConcurrentDistinctActorsAndHashCollision(t *testing.T) {
	checkFDs := leakcheck.Check(t, leakcheck.WithFDsOnly())
	defer checkFDs()

	// Find two distinct actor keys that share the same FNV-1a bucket mod projIDRange.
	colA, colB := findCollidingQuotaActors(t, "all")

	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	ops := newSyncFakeQuotaOps()
	mgr := newQuotaManager(stateDir, ops)

	actors := []string{colA, colB}
	for i := range 24 {
		actors = append(actors, fmt.Sprintf("actor-%d", i))
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, len(actors))
	for _, actor := range actors {
		wg.Add(1)
		go func(a string) {
			defer wg.Done()
			<-start
			dir := filepath.Join(root, "dirs", a)
			if err := mgr.ApplyDirectoryQuota(a, "all", []string{dir}, 16<<20); err != nil {
				errs <- fmt.Errorf("%s: %w", a, err)
			}
		}(actor)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	gotIDs := make(map[uint32]string, len(actors))
	for _, a := range actors {
		id := ops.tagged[filepath.Join(root, "dirs", a)]
		if prev, dup := gotIDs[id]; dup {
			t.Fatalf("duplicate projID %d for %q and %q", id, prev, a)
		}
		gotIDs[id] = a
	}

	// Simulate a crash-leftover .claim-*.tmp and verify ReleaseActor removes all
	// actor claims concurrently without touching unrelated files.
	staleTmp := filepath.Join(stateDir, "keys", ".claim-stale.tmp")
	if err := os.WriteFile(staleTmp, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, actor := range actors {
		wg.Add(1)
		go func(a string) {
			defer wg.Done()
			if err := mgr.ReleaseActor(a); err != nil {
				t.Errorf("ReleaseActor(%q): %v", a, err)
			}
		}(actor)
	}
	wg.Wait()
	if _, err := os.Lstat(staleTmp); err != nil {
		t.Fatalf("ReleaseActor removed unrelated temp file %q: %v", staleTmp, err)
	}
	if err := os.Remove(staleTmp); err != nil {
		t.Fatal(err)
	}

	for _, sub := range []string{"keys", "ids"} {
		entries, err := os.ReadDir(filepath.Join(stateDir, sub))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("%s/ not empty after releasing all actors: %d entries", sub, len(entries))
		}
	}
}

func drawValidDurables(rt *rapid.T, maxN int) ([]DurableVolume, int64) {
	pool := []string{"v0", "v1", "v2", "v3", "v4", ""}
	n := rapid.IntRange(0, maxN).Draw(rt, "n")
	names := rapid.Permutation(pool).Draw(rt, "names")[:n]
	durables := make([]DurableVolume, 0, n+1)
	var explicitSum int64
	unsized := 0
	for i, name := range names {
		sz := rapid.OneOf(
			rapid.Just(int64(0)),
			rapid.Just(MinVolumeBytes),
			rapid.Int64Range(MinVolumeBytes, 16*MinVolumeBytes),
			rapid.Custom(func(rt *rapid.T) int64 {
				blocks := rapid.Int64Range(0, 4096).Draw(rt, "blk")
				rem := rapid.Int64Range(1, 4095).Draw(rt, "rem")
				return MinVolumeBytes + blocks*4096 + rem
			}),
			rapid.Custom(func(rt *rapid.T) int64 {
				blocks := rapid.Int64Range(1, 4096).Draw(rt, "blk")
				return MinVolumeBytes + blocks*4096
			}),
		).Draw(rt, fmt.Sprintf("sz_%d", i))
		durables = append(durables, DurableVolume{Name: name, SizeLimitBytes: sz})
		if sz > 0 {
			explicitSum += (sz / 4096) * 4096
		} else {
			unsized++
		}
	}
	if len(durables) > 0 && rapid.Bool().Draw(rt, "dup") {
		idx := rapid.IntRange(0, len(durables)-1).Draw(rt, "dup_idx")
		durables = append(durables, durables[idx])
	}
	minTotal := explicitSum + int64(1+unsized)*MinVolumeBytes
	return durables, minTotal
}

func checkPlanDisksOracle(tb rapid.TB, total int64, durables []DurableVolume) {
	tb.Helper()
	wantErr := total < 0 || (total > 0 && (total < MinVolumeBytes || total > MaxVolumeBytes))
	dedup := map[string]int64{}
	for _, d := range durables {
		if d.SizeLimitBytes < 0 || (d.SizeLimitBytes > 0 && (d.SizeLimitBytes < MinVolumeBytes || d.SizeLimitBytes > MaxVolumeBytes)) {
			wantErr = true
		}
		if prev, ok := dedup[d.Name]; ok && prev != d.SizeLimitBytes {
			wantErr = true
		}
		dedup[d.Name] = d.SizeLimitBytes
	}
	explicitSum := new(big.Int)
	unsized := 0
	for _, sz := range dedup {
		if sz > 0 {
			explicitSum.Add(explicitSum, big.NewInt((sz/4096)*4096))
		} else {
			unsized++
		}
	}
	var remBig *big.Int
	if total > 0 && !wantErr {
		remBig = new(big.Int).Sub(big.NewInt(total), explicitSum)
		need := new(big.Int).Mul(big.NewInt(int64(1+unsized)), big.NewInt(MinVolumeBytes))
		if remBig.Cmp(need) < 0 {
			wantErr = true
		}
	}

	plan, err := PlanDisks(total, durables)
	if wantErr {
		if err == nil {
			tb.Fatalf("PlanDisks(%d, %+v) succeeded unexpectedly: %+v", total, durables, plan)
		}
		return
	}
	if err != nil {
		tb.Fatalf("PlanDisks(%d, %+v) failed unexpectedly: %v", total, durables, err)
	}
	if plan.TotalBytes != total {
		tb.Fatalf("TotalBytes = %d, want %d", plan.TotalBytes, total)
	}
	if len(plan.DurableBytes) != len(dedup) {
		tb.Fatalf("DurableBytes len = %d, want %d (got=%v)", len(plan.DurableBytes), len(dedup), plan.DurableBytes)
	}
	if total == 0 {
		if plan.UpperBytes != 0 {
			tb.Fatalf("UpperBytes = %d for total=0, want 0", plan.UpperBytes)
		}
		for name, sz := range dedup {
			got, ok := plan.DurableBytes[name]
			if !ok {
				tb.Fatalf("missing durable key %q in %v", name, plan.DurableBytes)
			}
			if want := (sz / 4096) * 4096; got != want {
				tb.Fatalf("durable %q = %d, want %d", name, got, want)
			}
		}
		return
	}

	rem := remBig.Int64()
	slots := int64(1 + unsized)
	wantShare := ((rem / slots) / 4096) * 4096
	wantUpper := ((rem - int64(unsized)*wantShare) / 4096) * 4096

	if plan.UpperBytes != wantUpper {
		tb.Fatalf("UpperBytes = %d, want %d (total=%d durables=%+v)", plan.UpperBytes, wantUpper, total, durables)
	}
	if plan.UpperBytes < MinVolumeBytes || plan.UpperBytes > MaxVolumeBytes || plan.UpperBytes%4096 != 0 {
		tb.Fatalf("invalid UpperBytes %d", plan.UpperBytes)
	}
	sum := big.NewInt(plan.UpperBytes)
	for name, sz := range dedup {
		got, ok := plan.DurableBytes[name]
		if !ok {
			tb.Fatalf("missing durable key %q in %v", name, plan.DurableBytes)
		}
		want := wantShare
		if sz > 0 {
			want = (sz / 4096) * 4096
		}
		if got != want {
			tb.Fatalf("durable %q = %d, want %d (total=%d sz=%d)", name, got, want, total, sz)
		}
		if got < MinVolumeBytes || got > MaxVolumeBytes || got%4096 != 0 {
			tb.Fatalf("invalid durable %q size %d", name, got)
		}
		sum.Add(sum, big.NewInt(got))
	}
	if sum.Cmp(big.NewInt(total)) > 0 {
		tb.Fatalf("planned sum %s exceeds total %d", sum, total)
	}
	// Alignment drops at most 4095 bytes from the total budget.
	if new(big.Int).Sub(big.NewInt(total), sum).Int64() >= 4096 {
		tb.Fatalf("planned sum %s wasted >= 4096 bytes of total %d", sum, total)
	}
}

func TestPropertyPlanDisks(t *testing.T) {
	t.Run("valid_biased", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			durables, minTotal := drawValidDurables(rt, 5)
			total := rapid.OneOf(
				rapid.Just(int64(0)),
				rapid.Just(minTotal),
				rapid.Just(minTotal-1),
				rapid.Int64Range(minTotal, minTotal+64*MinVolumeBytes),
				rapid.Int64Range(minTotal, MaxVolumeBytes),
				rapid.Just(MaxVolumeBytes),
			).Draw(rt, "total")
			checkPlanDisksOracle(rt, total, durables)
		})
	})

	t.Run("single_fault", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			durables, minTotal := drawValidDurables(rt, 4)
			total := rapid.OneOf(
				rapid.Just(int64(0)),
				rapid.Int64Range(minTotal, minTotal+16*MinVolumeBytes),
			).Draw(rt, "base_total")

			switch rapid.IntRange(0, 8).Draw(rt, "fault") {
			case 0:
				total = rapid.OneOf(rapid.Just(int64(math.MinInt64)), rapid.Int64Range(math.MinInt64, -1)).Draw(rt, "neg_total")
			case 1:
				total = rapid.Int64Range(1, MinVolumeBytes-1).Draw(rt, "small_total")
			case 2:
				total = rapid.OneOf(
					rapid.Just(MaxVolumeBytes+1),
					rapid.Just(int64(math.MaxInt64)),
					rapid.Int64Range(MaxVolumeBytes+1, math.MaxInt64),
				).Draw(rt, "big_total")
			case 3:
				bad := rapid.OneOf(rapid.Just(int64(math.MinInt64)), rapid.Int64Range(math.MinInt64, -1)).Draw(rt, "neg_sz")
				durables = append(durables, DurableVolume{Name: "bad", SizeLimitBytes: bad})
			case 4:
				bad := rapid.Int64Range(1, MinVolumeBytes-1).Draw(rt, "small_sz")
				durables = append(durables, DurableVolume{Name: "bad", SizeLimitBytes: bad})
			case 5:
				bad := rapid.OneOf(rapid.Just(MaxVolumeBytes+1), rapid.Just(int64(math.MaxInt64))).Draw(rt, "big_sz")
				durables = append(durables, DurableVolume{Name: "bad", SizeLimitBytes: bad})
			case 6:
				if len(durables) == 0 {
					durables = append(durables, DurableVolume{Name: "v0", SizeLimitBytes: 0})
				}
				d := durables[0]
				alt := MinVolumeBytes
				if d.SizeLimitBytes == MinVolumeBytes {
					alt = MinVolumeBytes + 4096
				}
				durables = append(durables, DurableVolume{Name: d.Name, SizeLimitBytes: alt})
			case 7:
				total = minTotal - 1
			case 8:
				total = MaxVolumeBytes
				durables = []DurableVolume{
					{Name: "big0", SizeLimitBytes: MaxVolumeBytes},
					{Name: "big1", SizeLimitBytes: MaxVolumeBytes},
				}
			}
			checkPlanDisksOracle(rt, total, durables)
		})
	})
}
