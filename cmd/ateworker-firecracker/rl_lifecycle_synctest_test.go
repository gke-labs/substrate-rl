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

// FORK-ONLY(substrate-rl): synctest, property, and leak tests for Firecracker worker lifecycle.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
	"go.ate.dev/substrate/internal/actorlog"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/ateworker/actornet"
	"go.ate.dev/substrate/internal/ateworker/cgroup"
	"go.ate.dev/substrate/internal/ateworker/memborrow"
	"go.ate.dev/substrate/internal/leakcheck"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/resources"
	"go.ate.dev/substrate/internal/sizing"
	"go.ate.dev/substrate/internal/synctestrapid"
	"go.ate.dev/substrate/internal/workerstats"
	"go.uber.org/goleak"
	"golang.org/x/sys/unix"
	"google.golang.org/grpc/codes"
	"pgregory.net/rapid"
)

func TestLifecycleBeginRPCAndGracefulShutdownSynctest(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	t.Run("admitted_blocks_until_released", func(t *testing.T) {
		type admittedRPC struct {
			uid  string
			name string
			rel  func()
		}
		synctestrapid.Check(t, func(bt *testing.T, rt *rapid.T) {
			svc := NewService("pod-1", "firecracker", false, 16, nil, nil, "boot-1", nil)
			pre := rapid.OneOf(rapid.Just(0), rapid.IntRange(1, 6)).Draw(rt, "pre")
			racers := rapid.IntRange(0, 8).Draw(rt, "racers")

			shutCtx, cancelShut := context.WithCancel(context.Background())
			bt.Cleanup(cancelShut)

			var (
				mu       sync.Mutex
				admitted []admittedRPC
			)
			bt.Cleanup(func() {
				mu.Lock()
				pending := slices.Clone(admitted)
				mu.Unlock()
				for _, a := range pending {
					a.rel()
				}
			})

			for i := range pre {
				uid := fmt.Sprintf("pre-%d", i)
				rel, err := svc.beginRPC(uid, rpcRunWorkload)
				if err != nil {
					rt.Fatalf("pre beginRPC(%d): %v", i, err)
				}
				admitted = append(admitted, admittedRPC{uid: uid, name: rpcRunWorkload, rel: rel})
			}

			start := time.Now()
			gate := make(chan struct{})
			shutdownDone := make(chan struct{})
			var racerWG sync.WaitGroup
			var badCode atomic.Bool

			for i := range racers {
				racerWG.Add(1)
				go func(idx int) {
					defer racerWG.Done()
					<-gate
					uid := fmt.Sprintf("race-%d", idx)
					rel, err := svc.beginRPC(uid, rpcRestoreWorkload)
					if err != nil {
						if apierror.Code(err) != codes.Unavailable {
							badCode.Store(true)
						}
						return
					}
					mu.Lock()
					admitted = append(admitted, admittedRPC{uid: uid, name: rpcRestoreWorkload, rel: rel})
					mu.Unlock()
				}(i)
			}
			go func() {
				<-gate
				svc.gracefulShutdown(shutCtx)
				close(shutdownDone)
			}()

			// Park all racers and gracefulShutdown on gate before releasing them together.
			synctest.Wait()
			close(gate)
			synctest.Wait()
			racerWG.Wait()

			if badCode.Load() {
				rt.Fatal("rejected beginRPC returned code other than Unavailable")
			}

			mu.Lock()
			all := slices.Clone(admitted)
			mu.Unlock()

			if len(all) > 0 {
				select {
				case <-shutdownDone:
					rt.Fatalf("gracefulShutdown returned while %d admitted RPCs were still in flight", len(all))
				default:
				}
			}

			if postRel, err := svc.beginRPC("post", rpcRunWorkload); apierror.Code(err) != codes.Unavailable {
				if postRel != nil {
					postRel()
				}
				rt.Fatalf("post-shutdown beginRPC err = %v, want Unavailable", err)
			}

			wantNames := make(map[string]string, len(all))
			for _, a := range all {
				wantNames[a.uid] = a.name
			}
			if got := svc.inFlight.Names(); !maps.Equal(got, wantNames) {
				rt.Fatalf("in-flight RPCs = %v, want %v", got, wantNames)
			}

			if len(all) > 0 {
				// Release in a shuffled order (with duplicate releases) and confirm
				// shutdown waits until the very last admitted RPC releases.
				order := rapid.Permutation(all).Draw(rt, "releaseOrder")
				for i := 0; i < len(order)-1; i++ {
					order[i].rel()
					order[i].rel()
				}
				synctest.Wait()
				select {
				case <-shutdownDone:
					rt.Fatal("gracefulShutdown returned before last admitted RPC released")
				default:
				}

				order[len(order)-1].rel()
				order[len(order)-1].rel()
				synctest.Wait()
			}

			select {
			case <-shutdownDone:
			default:
				rt.Fatal("gracefulShutdown did not finish after all admitted RPCs released")
			}
			if elapsed := time.Since(start); elapsed != 0 {
				rt.Fatalf("gracefulShutdown waited %v after immediate release, want 0", elapsed)
			}
			if names := svc.inFlight.Names(); len(names) != 0 {
				rt.Fatalf("leftover in-flight RPCs: %v", names)
			}
		})
	})

	t.Run("canceled_shutdown_ctx", func(t *testing.T) {
		synctest.Test(t, func(bt *testing.T) {
			svc := NewService("pod-1", "firecracker", false, 4, nil, nil, "boot-1", nil)
			rel, err := svc.beginRPC("held", rpcRunWorkload)
			if err != nil {
				bt.Fatalf("beginRPC: %v", err)
			}
			defer rel()

			shutCtx, cancelShut := context.WithCancel(context.Background())
			defer cancelShut()
			start := time.Now()
			done := make(chan struct{})
			go func() {
				svc.gracefulShutdown(shutCtx)
				close(done)
			}()
			synctest.Wait()
			cancelShut()
			synctest.Wait()
			select {
			case <-done:
			default:
				bt.Fatal("gracefulShutdown did not return after ctx cancel")
			}
			if elapsed := time.Since(start); elapsed != 0 {
				bt.Fatalf("elapsed = %v, want 0", elapsed)
			}
			if got := svc.inFlight.Names(); !maps.Equal(got, map[string]string{"held": rpcRunWorkload}) {
				bt.Fatalf("in-flight RPCs = %v, want held", got)
			}
		})
	})

	t.Run("wait_idle_times_out_at_grace_period", func(t *testing.T) {
		synctest.Test(t, func(bt *testing.T) {
			svc := NewService("pod-1", "firecracker", false, 4, nil, nil, "boot-1", nil)
			rel, err := svc.beginRPC("stuck", rpcRunWorkload)
			if err != nil {
				bt.Fatalf("beginRPC: %v", err)
			}
			defer rel()

			done := make(chan struct{})
			go func() {
				svc.gracefulShutdown(context.Background())
				close(done)
			}()

			time.Sleep(workloadGracePeriod - time.Second)
			synctest.Wait()
			select {
			case <-done:
				bt.Fatal("gracefulShutdown exited before workloadGracePeriod")
			default:
			}

			time.Sleep(time.Second)
			synctest.Wait()
			select {
			case <-done:
			default:
				bt.Fatal("gracefulShutdown did not exit at workloadGracePeriod")
			}

			rel()
			if names := svc.inFlight.Names(); len(names) != 0 {
				bt.Fatalf("leftover in-flight RPCs: %v", names)
			}
		})
	})
}

type rlFakeSignaler struct {
	mu       sync.Mutex
	signals  []uint32
	onSignal func(ctx context.Context, sig uint32) error
	onWait   func(ctx context.Context) (int32, error)
}

func (f *rlFakeSignaler) SignalProcess(ctx context.Context, _, _ string, sig uint32) error {
	f.mu.Lock()
	f.signals = append(f.signals, sig)
	f.mu.Unlock()
	if f.onSignal != nil {
		return f.onSignal(ctx, sig)
	}
	return nil
}

func (f *rlFakeSignaler) WaitProcess(ctx context.Context, _, _ string) (int32, error) {
	return f.onWait(ctx)
}

func (f *rlFakeSignaler) gotSignals() []uint32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.signals)
}

func TestLifecycleStopGuestWorkloadSynctest(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	t.Run("exit_on_sigterm", func(t *testing.T) {
		synctest.Test(t, func(bt *testing.T) {
			sig := &rlFakeSignaler{
				onWait: func(context.Context) (int32, error) { return 0, nil },
			}
			if err := stopGuestWorkload(context.Background(), sig, "a1", "w1", time.Now().Add(30*time.Second)); err != nil {
				bt.Fatalf("stopGuestWorkload: %v", err)
			}
			if got := sig.gotSignals(); !slices.Equal(got, []uint32{uint32(syscall.SIGTERM)}) {
				bt.Fatalf("signals = %v, want [SIGTERM]", got)
			}
		})
	})

	t.Run("escalate_to_sigkill_at_deadline", func(t *testing.T) {
		synctest.Test(t, func(bt *testing.T) {
			killed := make(chan struct{})
			sig := &rlFakeSignaler{
				onSignal: func(_ context.Context, s uint32) error {
					if s == uint32(syscall.SIGKILL) {
						close(killed)
					}
					return nil
				},
				onWait: func(ctx context.Context) (int32, error) {
					select {
					case <-killed:
						return 137, nil
					case <-ctx.Done():
						return 0, ctx.Err()
					}
				},
			}
			errCh := make(chan error, 1)
			deadline := time.Now().Add(30 * time.Second)
			go func() {
				errCh <- stopGuestWorkload(context.Background(), sig, "a1", "w1", deadline)
			}()

			time.Sleep(29 * time.Second)
			synctest.Wait()
			if got := sig.gotSignals(); !slices.Equal(got, []uint32{uint32(syscall.SIGTERM)}) {
				bt.Fatalf("signals before deadline = %v, want [SIGTERM]", got)
			}

			time.Sleep(time.Second)
			synctest.Wait()
			if err := <-errCh; err != nil {
				bt.Fatalf("stopGuestWorkload after SIGKILL: %v", err)
			}
			want := []uint32{uint32(syscall.SIGTERM), uint32(syscall.SIGKILL)}
			if got := sig.gotSignals(); !slices.Equal(got, want) {
				bt.Fatalf("signals = %v, want %v", got, want)
			}
		})
	})

	t.Run("timeout_after_sigkill", func(t *testing.T) {
		synctest.Test(t, func(bt *testing.T) {
			var waitCanceled atomic.Bool
			sig := &rlFakeSignaler{
				onWait: func(ctx context.Context) (int32, error) {
					<-ctx.Done()
					waitCanceled.Store(true)
					return 0, ctx.Err()
				},
			}
			start := time.Now()
			err := stopGuestWorkload(context.Background(), sig, "a1", "w1", start.Add(30*time.Second))
			synctest.Wait()
			if !errors.Is(err, context.DeadlineExceeded) {
				bt.Fatalf("err = %v, want DeadlineExceeded", err)
			}
			if got, want := time.Since(start), 30*time.Second+workloadKillTimeout; got != want {
				bt.Fatalf("elapsed = %v, want %v", got, want)
			}
			if !waitCanceled.Load() {
				bt.Fatal("WaitProcess context was not canceled on timeout")
			}
		})
	})

	t.Run("parent_ctx_cancel", func(t *testing.T) {
		synctest.Test(t, func(bt *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			sig := &rlFakeSignaler{
				onWait: func(wctx context.Context) (int32, error) {
					<-wctx.Done()
					return 0, wctx.Err()
				},
			}
			errCh := make(chan error, 1)
			go func() {
				errCh <- stopGuestWorkload(ctx, sig, "a1", "w1", time.Now().Add(30*time.Second))
			}()
			time.Sleep(5 * time.Second)
			cancel()
			synctest.Wait()
			if err := <-errCh; !errors.Is(err, context.Canceled) {
				bt.Fatalf("err = %v, want Canceled", err)
			}
			if got := sig.gotSignals(); !slices.Equal(got, []uint32{uint32(syscall.SIGTERM)}) {
				bt.Fatalf("signals = %v, want [SIGTERM]", got)
			}
		})
	})

	t.Run("wait_process_error", func(t *testing.T) {
		synctest.Test(t, func(bt *testing.T) {
			boom := errors.New("ttrpc broken")
			sig := &rlFakeSignaler{
				onWait: func(context.Context) (int32, error) { return 0, boom },
			}
			err := stopGuestWorkload(context.Background(), sig, "a1", "w1", time.Now().Add(30*time.Second))
			if !errors.Is(err, boom) {
				bt.Fatalf("err = %v, want %v", err, boom)
			}
			if got := sig.gotSignals(); !slices.Equal(got, []uint32{uint32(syscall.SIGTERM)}) {
				bt.Fatalf("signals = %v, want [SIGTERM]", got)
			}
		})
	})

	t.Run("sigterm_delivery_timeout", func(t *testing.T) {
		synctest.Test(t, func(bt *testing.T) {
			sig := &rlFakeSignaler{
				onSignal: func(ctx context.Context, _ uint32) error {
					<-ctx.Done()
					return ctx.Err()
				},
				onWait: func(context.Context) (int32, error) { return 0, nil },
			}
			start := time.Now()
			err := stopGuestWorkload(context.Background(), sig, "a1", "w1", start.Add(time.Minute))
			if !errors.Is(err, context.DeadlineExceeded) {
				bt.Fatalf("err = %v, want DeadlineExceeded", err)
			}
			if got := time.Since(start); got != signalDeliveryTimeout {
				bt.Fatalf("elapsed = %v, want %v", got, signalDeliveryTimeout)
			}
		})
	})
}

func makeTempInMemoryDir(t *testing.T) string {
	t.Helper()
	cand := t.TempDir()
	var st unix.Statfs_t
	if err := unix.Statfs(cand, &st); err == nil && isInMemoryFS(int64(st.Type)) {
		return cand
	}
	if err := unix.Statfs("/dev/shm", &st); err == nil && isInMemoryFS(int64(st.Type)) {
		dir, mkErr := os.MkdirTemp("/dev/shm", "rl-fc-restore-*")
		if mkErr == nil {
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			return dir
		}
	}
	t.Fatal("no writable tmpfs/ramfs directory available (checked TMPDIR and /dev/shm); set TMPDIR to a writable tmpfs mount")
	return ""
}

type rlDrainGateKey struct{}

type rlDrainGate struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

type rlBlockingSlogHandler struct {
	next slog.Handler
}

func (h rlBlockingSlogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= slog.LevelWarn || h.next.Enabled(ctx, level)
}

func (h rlBlockingSlogHandler) Handle(ctx context.Context, r slog.Record) error {
	if g, ok := ctx.Value(rlDrainGateKey{}).(*rlDrainGate); ok && r.Message == "Failed to remove the actor's cgroup" {
		g.once.Do(func() { close(g.entered) })
		select {
		case <-g.release:
		case <-ctx.Done():
		}
		return nil
	}
	return h.next.Handle(ctx, r)
}

func (h rlBlockingSlogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return rlBlockingSlogHandler{next: h.next.WithAttrs(attrs)}
}

func (h rlBlockingSlogHandler) WithGroup(name string) slog.Handler {
	return rlBlockingSlogHandler{next: h.next.WithGroup(name)}
}

func TestLifecycleAdmitActorCapacityAndRestoreShmem(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	t.Run("capacity_property", func(t *testing.T) {
		type wantActor struct {
			mem      int64
			limitMem int64
			net      *actornet.SandboxSession
		}
		rapid.Check(t, func(rt *rapid.T) {
			capN := rapid.IntRange(0, 6).Draw(rt, "maxActors")
			svc := NewService("pod-1", "firecracker", false, capN, nil, nil, "boot-1", nil)
			steps := rapid.IntRange(1, 40).Draw(rt, "steps")
			model := map[string]wantActor{}
			simDraining := 0

			for range steps {
				op := rapid.IntRange(0, 3).Draw(rt, "op")
				id := fmt.Sprintf("00000000-0000-4000-8000-0000000000%02d", rapid.IntRange(0, 8).Draw(rt, "uid"))
				switch op {
				case 0: // admit
					mem := rapid.Int64Range(128<<20, 4<<30).Draw(rt, "mem")
					limitMem := rapid.Int64Range(mem, 8<<30).Draw(rt, "limitMem")
					resumes := rapid.Bool().Draw(rt, "resumes")
					attachNet := rapid.Bool().Draw(rt, "attachNet")

					old, existed := model[id]
					used := len(model) + simDraining

					h, stale, err := svc.admitActor(resources.ActorAttribution{UID: id}, resumes, mem, limitMem)
					if existed || used < capN {
						if err != nil || h == nil {
							rt.Fatalf("admitActor(%s) = (%v, %v), want success (existed=%v used=%d cap=%d)", id, h, err, existed, used, capN)
						}
						if stale != old.net {
							rt.Fatalf("admitActor(%s) stale = %p, want %p", id, stale, old.net)
						}
						if h.memoryBytes != mem || h.limitMemoryBytes != limitMem || h.network != nil || h.usage == nil {
							rt.Fatalf("admitActor(%s) fields = (mem=%d lim=%d net=%p usage=%p), want (%d, %d, nil, non-nil)",
								id, h.memoryBytes, h.limitMemoryBytes, h.network, h.usage, mem, limitMem)
						}
						var sess *actornet.SandboxSession
						if attachNet {
							sess = &actornet.SandboxSession{}
							svc.actorsMu.Lock()
							h.network = sess
							svc.actorsMu.Unlock()
						}
						model[id] = wantActor{mem: mem, limitMem: limitMem, net: sess}
					} else if apierror.Code(err) != codes.ResourceExhausted || h != nil || stale != nil {
						rt.Fatalf("admitActor(%s) when full = (%v, %v, %v), want (nil, nil, ResourceExhausted)", id, h, stale, err)
					}
				case 1: // unhost
					if err := svc.unhostActor(context.Background(), id); err != nil {
						rt.Fatalf("unhostActor(%s): %v", id, err)
					}
					delete(model, id)
				case 2: // start simulated drain slot
					if len(model)+simDraining < capN {
						svc.actorsMu.Lock()
						svc.draining++
						svc.actorsMu.Unlock()
						simDraining++
					}
				case 3: // finish simulated drain slot
					if simDraining > 0 {
						svc.actorsMu.Lock()
						svc.draining--
						svc.actorsMu.Unlock()
						simDraining--
					}
				}

				svc.actorsMu.RLock()
				nActors, nDrain := len(svc.actors), svc.draining
				snap := make(map[string]wantActor, nActors)
				for k, h := range svc.actors {
					snap[k] = wantActor{mem: h.memoryBytes, limitMem: h.limitMemoryBytes, net: h.network}
				}
				svc.actorsMu.RUnlock()
				if !maps.Equal(snap, model) {
					rt.Fatalf("hosted actors mismatch: got=%+v want=%+v", snap, model)
				}
				if nDrain != simDraining {
					rt.Fatalf("draining = %d, want %d", nDrain, simDraining)
				}
				if nActors+nDrain > capN {
					rt.Fatalf("capacity exceeded: actors=%d draining=%d max=%d", nActors, nDrain, capN)
				}
			}
		})

		// Verify unhostActor itself holds a draining slot while cleaning up.
		// actornet.SandboxSession's blocking fields are unexported and unhostActor
		// has no close hook, so pause deterministically at the WarnContext emitted
		// when cgroup.RemoveActorLeaf rejects a "/" UID (without touching /sys/fs/cgroup).
		synctest.Test(t, func(bt *testing.T) {
			// Save and restore stdlib log state too: slog.SetDefault redirects
			// log.Default() to the new handler, and wrapping the initial default
			// handler would self-deadlock on log.Logger's mutex.
			prev := slog.Default()
			prevLogOut, prevLogFlags, prevLogPrefix := log.Writer(), log.Flags(), log.Prefix()
			slog.SetDefault(slog.New(rlBlockingSlogHandler{next: slog.DiscardHandler}))
			bt.Cleanup(func() {
				slog.SetDefault(prev)
				log.SetOutput(prevLogOut)
				log.SetFlags(prevLogFlags)
				log.SetPrefix(prevLogPrefix)
			})

			svc := NewService("pod-1", "firecracker", false, 1, nil, nil, "boot-1", nil)
			const (
				drainUID = "drain/probe"
				otherUID = "00000000-0000-4000-8000-000000000055"
			)
			h, _, err := svc.admitActor(resources.ActorAttribution{UID: drainUID}, false, 128<<20, 128<<20)
			if err != nil {
				bt.Fatalf("admitActor: %v", err)
			}
			svc.actorsMu.Lock()
			h.network = &actornet.SandboxSession{}
			svc.actorsMu.Unlock()

			gate := &rlDrainGate{entered: make(chan struct{}), release: make(chan struct{})}
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(gate.release) }) }
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), rlDrainGateKey{}, gate))
			bt.Cleanup(func() {
				unblock()
				cancel()
			})

			errCh := make(chan error, 1)
			go func() { errCh <- svc.unhostActor(ctx, drainUID) }()
			synctest.Wait()

			select {
			case <-gate.entered:
			default:
				bt.Fatal("unhostActor did not reach cleanup warning gate")
			}
			if svc.lookupActor(drainUID) != nil {
				bt.Fatal("unhostActor left actor in map while draining")
			}
			svc.actorsMu.RLock()
			draining := svc.draining
			svc.actorsMu.RUnlock()
			if draining != 1 {
				bt.Fatalf("draining during unhostActor = %d, want 1", draining)
			}
			if _, _, err := svc.admitActor(resources.ActorAttribution{UID: otherUID}, false, 128<<20, 128<<20); apierror.Code(err) != codes.ResourceExhausted {
				bt.Fatalf("admitActor while draining err = %v, want ResourceExhausted", err)
			}

			unblock()
			synctest.Wait()
			if err := <-errCh; err != nil {
				bt.Fatalf("unhostActor: %v", err)
			}
			svc.actorsMu.RLock()
			draining = svc.draining
			svc.actorsMu.RUnlock()
			if draining != 0 {
				bt.Fatalf("draining after unhostActor = %d, want 0", draining)
			}
			if _, _, err := svc.admitActor(resources.ActorAttribution{UID: otherUID}, false, 128<<20, 128<<20); err != nil {
				bt.Fatalf("admitActor after drain finished: %v", err)
			}
		})
	})

	t.Run("open_restore_leaf_resets_shmem_on_cancel_and_error", func(t *testing.T) {
		restoreDir := makeTempInMemoryDir(t)
		const (
			actorUID   = "00000000-0000-4000-8000-000000000077"
			guestMem   = int64(256 << 20)
			shmemBytes = int64(128 << 20)
		)
		memPath := filepath.Join(restoreDir, memoryRangesFile)
		f, err := os.Create(memPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(shmemBytes); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}

		synctest.Test(t, func(bt *testing.T) {
			svc := NewService("pod-1", "firecracker", false, 4, nil, nil, "boot-1", nil)
			svc.throttleMemory = true
			podLimit := memoryReservedBytes + actorBooking(guestMem, guestMem) + (256 << 20)
			svc.borrow = &memborrow.Ledger{
				Unbooked: svc.unbookedMemory,
				PodMemory: func() (int64, int64, error) {
					return podLimit, 0, nil
				},
			}
			if _, _, err := svc.admitActor(resources.ActorAttribution{UID: actorUID}, true, guestMem, guestMem); err != nil {
				bt.Fatalf("admitActor: %v", err)
			}
			taken := svc.borrow.Take(200 << 20)
			if taken != 200<<20 {
				bt.Fatalf("borrow.Take = %d, want %d", taken, 200<<20)
			}
			bt.Cleanup(func() { svc.borrow.Return(taken) })

			readShmem := func() int64 {
				svc.actorsMu.RLock()
				defer svc.actorsMu.RUnlock()
				return svc.actors[actorUID].restoreShmemBytes
			}

			p := actorBootParams{
				actorUID: actorUID,
				size:     sizing.SandboxSize{MilliCPU: 1000, MemoryBytes: guestMem},
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var openCalls atomic.Int32
			errCh := make(chan error, 1)
			go func() {
				_, openErr := svc.openRestoreActorLeafWith(ctx, p, restoreDir, func(string, int64, int64, int64) (*cgroup.ActorLeaf, error) {
					openCalls.Add(1)
					return &cgroup.ActorLeaf{}, nil
				})
				errCh <- openErr
			}()

			synctest.Wait()
			if openCalls.Load() != 0 {
				bt.Fatal("openLeaf ran while borrow.Wait should be blocked")
			}
			if got := readShmem(); got != shmemBytes {
				bt.Fatalf("restoreShmemBytes while waiting = %d, want %d", got, shmemBytes)
			}

			cancel()
			synctest.Wait()
			if err := <-errCh; !errors.Is(err, context.Canceled) {
				bt.Fatalf("canceled openRestoreActorLeafWith err = %v, want Canceled", err)
			}
			if got := readShmem(); got != 0 {
				bt.Fatalf("restoreShmemBytes after cancel = %d, want 0", got)
			}

			svc.borrow.Return(taken)
			taken = 0

			leafErr := errors.New("leaf boom")
			var gotHigh int64
			_, err := svc.openRestoreActorLeafWith(context.Background(), p, restoreDir, func(_ string, _, _, memHigh int64) (*cgroup.ActorLeaf, error) {
				gotHigh = memHigh
				return nil, leafErr
			})
			if !errors.Is(err, leafErr) {
				bt.Fatalf("openRestoreActorLeafWith err = %v, want %v", err, leafErr)
			}
			if wantHigh := actorBooking(guestMem, guestMem) + shmemBytes; gotHigh != wantHigh {
				bt.Fatalf("memHigh = %d, want %d", gotHigh, wantHigh)
			}
			if got := readShmem(); got != 0 {
				bt.Fatalf("restoreShmemBytes after openLeaf error = %d, want 0", got)
			}

			leaf, err := svc.openRestoreActorLeafWith(context.Background(), p, restoreDir, func(string, int64, int64, int64) (*cgroup.ActorLeaf, error) {
				return &cgroup.ActorLeaf{}, nil
			})
			if err != nil || leaf == nil {
				bt.Fatalf("openRestoreActorLeafWith success = (%v, %v)", leaf, err)
			}
			if got := readShmem(); got != shmemBytes {
				bt.Fatalf("restoreShmemBytes after success = %d, want %d", got, shmemBytes)
			}
		})
	})
}

func TestLifecycleDialAgentAndWaitForVsockSynctest(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	t.Run("dial_schedule_and_success", func(t *testing.T) {
		synctest.Test(t, func(bt *testing.T) {
			var budgets []time.Duration
			wantAC := &kata.AgentClient{}
			target := len(restoreDialAttemptTimeouts) + 1
			ac, err := dialAgentRetryScheduleWith(
				context.Background(), "/tmp/vsock.sock", 5*time.Second, nil,
				restoreDialAttemptTimeouts, 10*time.Millisecond,
				func(dctx context.Context) (*kata.AgentClient, error) {
					dl, ok := dctx.Deadline()
					if !ok {
						return nil, errors.New("missing deadline")
					}
					budgets = append(budgets, time.Until(dl))
					if len(budgets) == target {
						return wantAC, nil
					}
					return nil, errors.New("transient")
				},
			)
			if err != nil || ac != wantAC {
				bt.Fatalf("dial = (%v, %v), want (%p, nil)", ac, err, wantAC)
			}
			want := append(slices.Clone(restoreDialAttemptTimeouts), restoreDialAttemptTimeouts[len(restoreDialAttemptTimeouts)-1])
			if !slices.Equal(budgets, want) {
				bt.Fatalf("budgets = %v, want %v", budgets, want)
			}
		})
	})

	t.Run("dial_timeout_not_exist_cancel_stopped", func(t *testing.T) {
		synctest.Test(t, func(bt *testing.T) {
			transient := errors.New("refused")
			start := time.Now()
			_, err := dialAgentRetryScheduleWith(
				context.Background(), "/tmp/vsock.sock", 100*time.Millisecond, nil,
				[]time.Duration{20 * time.Millisecond}, 25*time.Millisecond,
				func(context.Context) (*kata.AgentClient, error) { return nil, transient },
			)
			if !errors.Is(err, transient) {
				bt.Fatalf("timeout err = %v, want %v", err, transient)
			}
			if elapsed := time.Since(start); elapsed <= 100*time.Millisecond || elapsed > 150*time.Millisecond {
				bt.Fatalf("timeout elapsed = %v, want in (100ms, 150ms]", elapsed)
			}

			calls := 0
			_, err = dialAgentRetryScheduleWith(
				context.Background(), "/tmp/missing.sock", 5*time.Second, nil,
				restoreDialAttemptTimeouts, 10*time.Millisecond,
				func(context.Context) (*kata.AgentClient, error) {
					calls++
					return nil, fs.ErrNotExist
				},
			)
			if !errors.Is(err, errGuestStopped) || !errors.Is(err, fs.ErrNotExist) || calls != 1 {
				bt.Fatalf("ErrNotExist: calls=%d err=%v", calls, err)
			}

			ctx, cancel := context.WithCancel(context.Background())
			errCh := make(chan error, 1)
			go func() {
				_, derr := dialAgentRetryScheduleWith(
					ctx, "/tmp/vsock.sock", 5*time.Second, nil,
					restoreDialAttemptTimeouts, 100*time.Millisecond,
					func(context.Context) (*kata.AgentClient, error) { return nil, transient },
				)
				errCh <- derr
			}()
			time.Sleep(10 * time.Millisecond)
			cancel()
			synctest.Wait()
			if err := <-errCh; !errors.Is(err, context.Canceled) {
				bt.Fatalf("cancel err = %v, want Canceled", err)
			}

			stopped := make(chan struct{})
			go func() {
				_, derr := dialAgentRetryScheduleWith(
					context.Background(), "/tmp/vsock.sock", 5*time.Second, stopped,
					restoreDialAttemptTimeouts, 100*time.Millisecond,
					func(context.Context) (*kata.AgentClient, error) { return nil, transient },
				)
				errCh <- derr
			}()
			time.Sleep(10 * time.Millisecond)
			close(stopped)
			synctest.Wait()
			if err := <-errCh; !errors.Is(err, errGuestStopped) {
				bt.Fatalf("stopped err = %v, want errGuestStopped", err)
			}

			// Already-closed stopped channel must not invoke dial at all.
			calls = 0
			_, err = dialAgentRetryScheduleWith(
				context.Background(), "/tmp/vsock.sock", 5*time.Second, stopped,
				restoreDialAttemptTimeouts, 10*time.Millisecond,
				func(context.Context) (*kata.AgentClient, error) {
					calls++
					return nil, transient
				},
			)
			if !errors.Is(err, errGuestStopped) || calls != 0 {
				bt.Fatalf("pre-stopped: calls=%d err=%v", calls, err)
			}
		})
	})

	t.Run("wait_for_vsock", func(t *testing.T) {
		dir := t.TempDir()
		synctest.Test(t, func(bt *testing.T) {
			missing := filepath.Join(dir, "missing.sock")
			start := time.Now()
			if err := waitForVsock(context.Background(), missing, 100*time.Millisecond, nil); err == nil {
				bt.Fatal("expected timeout error")
			}
			if elapsed := time.Since(start); elapsed <= 100*time.Millisecond || elapsed > 140*time.Millisecond {
				bt.Fatalf("waitForVsock elapsed = %v, want in (100ms, 140ms]", elapsed)
			}

			ctx, cancel := context.WithCancel(context.Background())
			errCh := make(chan error, 1)
			go func() { errCh <- waitForVsock(ctx, missing, time.Second, nil) }()
			time.Sleep(5 * time.Millisecond)
			cancel()
			synctest.Wait()
			if err := <-errCh; !errors.Is(err, context.Canceled) {
				bt.Fatalf("cancel err = %v, want Canceled", err)
			}

			stopped := make(chan struct{})
			go func() { errCh <- waitForVsock(context.Background(), missing, time.Second, stopped) }()
			time.Sleep(5 * time.Millisecond)
			close(stopped)
			synctest.Wait()
			if err := <-errCh; !errors.Is(err, errGuestStopped) {
				bt.Fatalf("stopped err = %v, want errGuestStopped", err)
			}

			appear := filepath.Join(dir, "appear.sock")
			go func() { errCh <- waitForVsock(context.Background(), appear, time.Second, nil) }()
			time.Sleep(10 * time.Millisecond)
			if err := os.WriteFile(appear, nil, 0o600); err != nil {
				bt.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
			synctest.Wait()
			if err := <-errCh; err != nil {
				bt.Fatalf("appear err = %v, want nil", err)
			}
		})
	})
}

func TestLifecycleAcquireSnapshotSlotSynctest(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	synctestrapid.Check(t, func(bt *testing.T, rt *rapid.T) {
		// slots == 0 exercises snapshotWrites == nil (unlimited).
		slots := rapid.IntRange(0, 4).Draw(rt, "slots")
		workers := rapid.IntRange(1, 10).Draw(rt, "workers")
		svc := &AteWorkerService{}
		if slots > 0 {
			svc.snapshotWrites = make(chan struct{}, slots)
		}

		wctx, cancelWorkers := context.WithCancel(context.Background())
		hold := make(chan struct{})
		var closeOnce sync.Once
		releaseHold := func() { closeOnce.Do(func() { close(hold) }) }
		bt.Cleanup(func() {
			releaseHold()
			cancelWorkers()
		})

		var (
			active     atomic.Int32
			maxActive  atomic.Int32
			acquired   atomic.Int32
			workerErrs atomic.Int32
			firstErr   atomic.Value
			wg         sync.WaitGroup
		)
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rel, err := svc.acquireSnapshotSlot(wctx)
				if err != nil {
					if workerErrs.Add(1) == 1 {
						firstErr.Store(err.Error())
					}
					return
				}
				acquired.Add(1)
				cur := active.Add(1)
				for {
					prev := maxActive.Load()
					if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
						break
					}
				}
				<-hold
				active.Add(-1)
				rel()
			}()
		}

		synctest.Wait()
		if workerErrs.Load() != 0 {
			rt.Fatalf("acquireSnapshotSlot failed for %d worker(s): first=%v", workerErrs.Load(), firstErr.Load())
		}
		if slots == 0 {
			if got := active.Load(); got != int32(workers) {
				rt.Fatalf("nil snapshotWrites active = %d, want %d", got, workers)
			}
			releaseHold()
			synctest.Wait()
			if got := acquired.Load(); got != int32(workers) {
				rt.Fatalf("nil snapshotWrites acquired = %d, want %d", got, workers)
			}
			wg.Wait()
			return
		}

		wantInitial := int32(min(workers, slots))
		if got := active.Load(); got != wantInitial {
			rt.Fatalf("active holders = %d, want %d", got, wantInitial)
		}

		if workers >= slots {
			cctx, cancel := context.WithCancel(context.Background())
			bt.Cleanup(cancel)
			errCh := make(chan error, 1)
			go func() {
				rel, err := svc.acquireSnapshotSlot(cctx)
				if rel != nil {
					rel()
				}
				errCh <- err
			}()
			synctest.Wait()
			select {
			case err := <-errCh:
				rt.Fatalf("waiter returned before cancel while full: %v", err)
			default:
			}

			pctx, pcancel := context.WithCancel(context.Background())
			pcancel()
			if rel, err := svc.acquireSnapshotSlot(pctx); !errors.Is(err, context.Canceled) {
				if rel != nil {
					rel()
				}
				rt.Fatalf("pre-canceled waiter err = %v, want Canceled", err)
			}

			cancel()
			synctest.Wait()
			select {
			case err := <-errCh:
				if !errors.Is(err, context.Canceled) {
					rt.Fatalf("canceled waiter err = %v, want Canceled", err)
				}
			default:
				rt.Fatal("canceled waiter did not return")
			}
		}

		releaseHold()
		synctest.Wait()
		if workerErrs.Load() != 0 {
			rt.Fatalf("acquireSnapshotSlot failed after release for %d worker(s): first=%v", workerErrs.Load(), firstErr.Load())
		}
		if got := len(svc.snapshotWrites); got != 0 {
			rt.Fatalf("snapshotWrites len = %d, want 0", got)
		}
		if got := acquired.Load(); got != int32(workers) {
			rt.Fatalf("acquired = %d, want %d", got, workers)
		}
		if got := maxActive.Load(); got > int32(slots) {
			rt.Fatalf("maxActive = %d, exceeded slots=%d", got, slots)
		}
		wg.Wait()
	})
}

type rlFakeFCServer struct {
	sockPath  string
	srv       *http.Server
	serveDone chan struct{}
	connsWG   sync.WaitGroup
	closeOnce sync.Once
}

func startRLFakeFCServer(t *testing.T, handler http.Handler) *rlFakeFCServer {
	t.Helper()
	// Use a short directory name so nested subtests stay under the Linux 108-byte sun_path limit.
	sockDir, err := os.MkdirTemp("", "rl-fc-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "fc.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	fsrv := &rlFakeFCServer{
		sockPath:  sockPath,
		serveDone: make(chan struct{}),
	}
	fsrv.srv = &http.Server{
		Handler: handler,
		ConnState: func(_ net.Conn, state http.ConnState) {
			switch state {
			case http.StateNew:
				fsrv.connsWG.Add(1)
			case http.StateClosed, http.StateHijacked:
				fsrv.connsWG.Done()
			}
		},
	}
	go func() {
		defer close(fsrv.serveDone)
		_ = fsrv.srv.Serve(ln)
	}()
	t.Cleanup(fsrv.close)
	return fsrv
}

func (f *rlFakeFCServer) close() {
	f.closeOnce.Do(func() {
		_ = f.srv.Close()
		<-f.serveDone
		f.connsWG.Wait()
	})
}

func TestLifecycleFailedCheckpointCleansStagingAndSlot(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	stagingDir := t.TempDir()
	dirs := makeTestActorDirs(t)
	upperPath := filepath.Join(t.TempDir(), upperImageFile)
	etcPath := filepath.Join(t.TempDir(), etcImageFile)
	for _, p := range []string{upperPath, etcPath} {
		if err := os.WriteFile(p, []byte("disk-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	check := leakcheck.Check(t, leakcheck.WithFDsOnly(), leakcheck.WithWatchDirs(stagingDir))

	var (
		mu        sync.Mutex
		snapTypes []string
	)
	fsrv := startRLFakeFCServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/vm":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPut && r.URL.Path == "/snapshot/create":
			var body struct {
				SnapshotType string `json:"snapshot_type"`
				SnapshotPath string `json:"snapshot_path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.SnapshotPath != "" {
				_ = os.WriteFile(body.SnapshotPath, []byte("partial"), 0o600)
			}
			mu.Lock()
			snapTypes = append(snapTypes, body.SnapshotType)
			mu.Unlock()
			http.Error(w, "injected snapshot failure", http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))

	const actorUID = "00000000-0000-4000-8000-000000000088"
	attr := resources.ActorAttribution{UID: actorUID, Ref: resources.ActorRef{Atespace: "ns", Name: "a1"}}
	svc := NewService("pod-1", "firecracker", false, 4, nil, actorlog.NewActorLogger(io.Discard, false), "boot-1", newTestDiskStore(t))
	svc.snapshotStagingDir = stagingDir
	svc.snapshotWrites = make(chan struct{}, 1)

	ra := &runningActor{
		apiSocket: fsrv.sockPath,
		disks:     &actorDisks{upper: upperPath, etc: etcPath},
	}
	svc.actorsMu.Lock()
	svc.actors[actorUID] = &hostedActor{
		attribution: attr,
		usage:       workerstats.NewActivation(time.Now(), false),
		vm:          ra,
	}
	svc.actorsMu.Unlock()

	req := &ateworkerpb.CheckpointWorkloadRequest{
		Atespace:  "ns",
		ActorName: "a1",
		ActorUid:  actorUID,
		ActorDirs: dirs,
		Fidelity:  ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
		Spec:      &ateworkerpb.WorkloadSpec{Containers: []*ateworkerpb.Container{{Name: "main"}}},
	}

	for attempt := range 2 {
		if _, err := svc.CheckpointWorkload(context.Background(), req); err == nil {
			t.Fatalf("attempt %d: expected CheckpointWorkload failure", attempt)
		}
		if got := len(svc.snapshotWrites); got != 0 {
			t.Fatalf("attempt %d: snapshot slot leaked (len=%d)", attempt, got)
		}
		if names := svc.inFlight.Names(); len(names) != 0 {
			t.Fatalf("attempt %d: in-flight RPC leaked: %v", attempt, names)
		}
	}

	mu.Lock()
	gotTypes := slices.Clone(snapTypes)
	mu.Unlock()
	if !slices.Equal(gotTypes, []string{"Diff", "Full"}) {
		t.Fatalf("snapshot types = %v, want [Diff Full]", gotTypes)
	}

	fsrv.close()
	check()
}

func TestLifecycleTeardownCrashedVMRacesSynctest(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	const actorUID = "00000000-0000-4000-8000-000000000099"
	attr := resources.ActorAttribution{UID: actorUID, Ref: resources.ActorRef{Atespace: "ns", Name: "a1"}}
	dirs := makeTestActorDirs(t)

	t.Run("replaced_vm_is_preserved", func(t *testing.T) {
		synctest.Test(t, func(bt *testing.T) {
			svc := NewService("pod-1", "firecracker", false, 4, nil, nil, "boot-1", nil)
			ra1, ra2 := &runningActor{}, &runningActor{}
			if _, _, err := svc.admitActor(attr, false, 128<<20, 128<<20); err != nil {
				bt.Fatal(err)
			}
			svc.setRunningVM(actorUID, ra1)
			if !svc.locks.Lock(context.Background(), actorUID) {
				bt.Fatal("lock failed")
			}

			resCh := make(chan bool, 1)
			go func() { resCh <- svc.teardownCrashedVM(context.Background(), attr, dirs, ra1) }()
			synctest.Wait()

			svc.setRunningVM(actorUID, ra2)
			svc.locks.Unlock(actorUID)
			synctest.Wait()

			if <-resCh {
				bt.Fatal("teardownCrashedVM tore down a replaced VM")
			}
			if svc.runningVM(actorUID) != ra2 {
				bt.Fatal("replacement VM was removed")
			}
		})
	})

	t.Run("stopping_vm_is_skipped", func(t *testing.T) {
		synctest.Test(t, func(bt *testing.T) {
			svc := NewService("pod-1", "firecracker", false, 4, nil, nil, "boot-1", nil)
			ra1 := &runningActor{}
			if _, _, err := svc.admitActor(attr, false, 128<<20, 128<<20); err != nil {
				bt.Fatal(err)
			}
			svc.setRunningVM(actorUID, ra1)
			if !svc.locks.Lock(context.Background(), actorUID) {
				bt.Fatal("lock failed")
			}

			resCh := make(chan bool, 1)
			go func() { resCh <- svc.teardownCrashedVM(context.Background(), attr, dirs, ra1) }()
			synctest.Wait()

			ra1.stopping.Store(true)
			svc.locks.Unlock(actorUID)
			synctest.Wait()

			if <-resCh {
				bt.Fatal("teardownCrashedVM returned true for stopping VM")
			}
			if svc.runningVM(actorUID) != ra1 {
				bt.Fatal("stopping VM was removed")
			}
		})
	})

	t.Run("canceled_while_waiting_for_lock", func(t *testing.T) {
		synctest.Test(t, func(bt *testing.T) {
			svc := NewService("pod-1", "firecracker", false, 4, nil, nil, "boot-1", nil)
			ra1 := &runningActor{}
			if _, _, err := svc.admitActor(attr, false, 128<<20, 128<<20); err != nil {
				bt.Fatal(err)
			}
			svc.setRunningVM(actorUID, ra1)
			if !svc.locks.Lock(context.Background(), actorUID) {
				bt.Fatal("lock failed")
			}
			defer svc.locks.Unlock(actorUID)

			ctx, cancel := context.WithCancel(context.Background())
			resCh := make(chan bool, 1)
			go func() { resCh <- svc.teardownCrashedVM(ctx, attr, dirs, ra1) }()
			synctest.Wait()
			cancel()
			synctest.Wait()

			if <-resCh {
				bt.Fatal("teardownCrashedVM returned true after ctx cancel")
			}
		})
	})
}
