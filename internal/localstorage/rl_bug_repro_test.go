//go:build linux && bug_repro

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

// FORK-ONLY(substrate-rl): failing reproducers for confirmed bugs in internal/localstorage.

package localstorage

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

type barrierQuotaOps struct {
	mu      sync.Mutex
	limits  map[uint32]int64
	tagged  map[string]uint32
	onUsage func(projID uint32)
}

func (b *barrierQuotaOps) deviceID(string) (uint64, error) { return 1, nil }
func (b *barrierQuotaOps) probe(string) error              { return nil }

func (b *barrierQuotaOps) projectHasUsage(_ string, projID uint32) (bool, error) {
	if b.onUsage != nil {
		b.onUsage(projID)
	}
	return false, nil
}

func (b *barrierQuotaOps) setDirTreeProjectID(dir string, projID uint32) error {
	b.mu.Lock()
	b.tagged[dir] = projID
	b.mu.Unlock()
	return nil
}

func (b *barrierQuotaOps) setProjectLimit(_ string, projID uint32, limitBytes int64) error {
	b.mu.Lock()
	b.limits[projID] = limitBytes
	b.mu.Unlock()
	return nil
}

// TestBugReproQuotaManagerConcurrentSameKeyLeaksID reproduces two concurrent
// ApplyDirectoryQuota calls for the same (actorUID, slot) each creating a
// distinct ids/<id> file and overwriting keys/<key> via os.Rename
// (prjquota_linux.go:300-345, 376), permanently leaking one project ID claim.
func TestBugReproQuotaManagerConcurrentSameKeyLeaksID(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	dir := filepath.Join(root, "upper")

	var arrived atomic.Int32
	bothIn := make(chan struct{})
	ops := &barrierQuotaOps{
		limits: map[uint32]int64{},
		tagged: map[string]uint32{},
		onUsage: func(uint32) {
			if arrived.Add(1) == 2 {
				close(bothIn)
			}
			<-bothIn
		},
	}
	mgr := newQuotaManager(stateDir, ops)

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := mgr.ApplyDirectoryQuota("actor-1", "all", []string{dir}, 16<<20); err != nil {
				t.Errorf("ApplyDirectoryQuota: %v", err)
			}
		}()
	}
	wg.Wait()

	if err := mgr.ReleaseActor("actor-1"); err != nil {
		t.Fatalf("ReleaseActor: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(stateDir, "ids"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("ids/ leaked %d orphaned project ID claim(s) after concurrent same-key apply and release", len(entries))
	}
}
