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
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/fc"
	"go.ate.dev/substrate/internal/actorlog"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/resources"
)

func TestResolveCompressMemorySnapshots(t *testing.T) {
	tests := []struct {
		name        string
		flagVal     string
		flagChanged bool
		envVal      string
		want        fc.CompressCodec
		wantErr     bool
	}{
		{
			name:    "default_off",
			flagVal: "off",
			want:    fc.CodecNone,
		},
		{
			name:    "none_alias_accepted",
			flagVal: "none",
			want:    fc.CodecNone,
		},
		{
			name:    "env_overrides_unset_flag",
			flagVal: "off",
			envVal:  " zstd-raw ",
			want:    fc.CodecZstdRaw,
		},
		{
			name:        "explicit_off_overrides_env_zstd",
			flagVal:     "off",
			flagChanged: true,
			envVal:      "zstd",
			want:        fc.CodecNone,
		},
		{
			name:    "whitespace_only_env_keeps_default",
			flagVal: "off",
			envVal:  "   ",
			want:    fc.CodecNone,
		},
		{
			name:        "explicit_flag_overrides_invalid_env",
			flagVal:     "zstd",
			flagChanged: true,
			envVal:      "bogus-codec",
			want:        fc.CodecZstd,
		},
		{
			name:    "invalid_env_returns_error",
			flagVal: "off",
			envVal:  "snappy",
			wantErr: true,
		},
		{
			name:        "invalid_flag_returns_error",
			flagVal:     "snappy",
			flagChanged: true,
			wantErr:     true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveCompressMemorySnapshots(tc.flagVal, tc.flagChanged, tc.envVal)
			if (err != nil) != tc.wantErr {
				t.Fatalf("resolveCompressMemorySnapshots() err=%v, wantErr=%v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("resolveCompressMemorySnapshots() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWithCompressMemorySnapshotsWriteSlots(t *testing.T) {
	svcOff := NewService("pod", "/bin/fc", false, 100, nil, nil, "boot", nil, WithCompressMemorySnapshots(fc.CodecNone))
	if cap(svcOff.snapshotWrites) != snapshotWriteSlots {
		t.Fatalf("uncompressed snapshotWrites cap = %d, want %d", cap(svcOff.snapshotWrites), snapshotWriteSlots)
	}
	if got := workerMemoryReservedBytes(fc.CodecNone); got != memoryReservedBytes {
		t.Fatalf("workerMemoryReservedBytes(off) = %d, want %d", got, memoryReservedBytes)
	}
	if got := svcOff.unbookedMemory(1 << 30); got != (1<<30)-memoryReservedBytes {
		t.Fatalf("unbookedMemory(off) = %d, want %d", got, (1<<30)-memoryReservedBytes)
	}
	svcOn := NewService("pod", "/bin/fc", false, 100, nil, nil, "boot", nil, WithCompressMemorySnapshots(fc.CodecZstdRaw))
	if cap(svcOn.snapshotWrites) != compressedSnapshotWriteSlots {
		t.Fatalf("compressed snapshotWrites cap = %d, want %d", cap(svcOn.snapshotWrites), compressedSnapshotWriteSlots)
	}
	if got := workerMemoryReservedBytes(fc.CodecZstdRaw); got != compressedMemoryReservedBytes {
		t.Fatalf("workerMemoryReservedBytes(on) = %d, want %d", got, compressedMemoryReservedBytes)
	}
	if got := svcOn.unbookedMemory(1 << 30); got != (1<<30)-compressedMemoryReservedBytes {
		t.Fatalf("unbookedMemory(on) = %d, want %d", got, (1<<30)-compressedMemoryReservedBytes)
	}
}

func TestPrepareRestoreMemoryCleanupAndSymlinkRejection(t *testing.T) {
	t.Run("cleans_staging_dir_on_corrupt_cmem", func(t *testing.T) {
		root := t.TempDir()
		restoreDir := filepath.Join(root, "restore")
		checkpointDir := filepath.Join(root, "actor", "checkpoint")
		if err := os.MkdirAll(restoreDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(restoreDir, memoryRangesCompressedFile), []byte("corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		dirs := &ateworkerpb.ActorDirs{
			RootDir:       filepath.Join(root, "actor"),
			CheckpointDir: checkpointDir,
		}
		if _, _, err := prepareRestoreMemory(context.Background(), dirs, restoreDir, 64<<20); err == nil {
			t.Fatal("expected error decompressing corrupt snapshot")
		}
		memDir := restoreMemDir(dirs.GetRootDir(), dirs.GetCheckpointDir())
		if _, err := os.Stat(memDir); !os.IsNotExist(err) {
			t.Fatalf("expected %q to be cleaned up on error, stat err=%v", memDir, err)
		}
	})

	t.Run("rejects_symlink_cmem", func(t *testing.T) {
		root := t.TempDir()
		restoreDir := filepath.Join(root, "restore")
		if err := os.MkdirAll(restoreDir, 0o755); err != nil {
			t.Fatal(err)
		}
		// Write a valid fc-vmstate and valid compressed target so symlink rejection is actually exercised.
		if err := os.WriteFile(filepath.Join(restoreDir, vmStateFile), []byte("vmstate"), 0o600); err != nil {
			t.Fatal(err)
		}
		rawSrc := filepath.Join(root, "valid.raw")
		if err := os.WriteFile(rawSrc, bytes.Repeat([]byte{0x22}, 8192), 0o600); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, "valid.cmem")
		if _, err := fc.CompressSparseMemory(context.Background(), rawSrc, target, fc.CodecZstdRaw); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(restoreDir, memoryRangesCompressedFile)); err != nil {
			t.Fatal(err)
		}
		if err := checkFirecrackerSnapshot(restoreDir); err == nil || !strings.Contains(err.Error(), memoryRangesCompressedFile) {
			t.Fatalf("checkFirecrackerSnapshot = %v, want missing/non-regular %s error", err, memoryRangesCompressedFile)
		}
		dirs := &ateworkerpb.ActorDirs{
			RootDir:       filepath.Join(root, "actor"),
			CheckpointDir: filepath.Join(root, "actor", "checkpoint"),
		}
		if _, _, err := prepareRestoreMemory(context.Background(), dirs, restoreDir, 64<<20); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("prepareRestoreMemory = %v, want non-regular file error", err)
		}
		// restoreMemoryRangesSize must also ignore symlinked memory-ranges and fall back safely.
		if err := os.Symlink(rawSrc, filepath.Join(restoreDir, memoryRangesFile)); err != nil {
			t.Fatal(err)
		}
		if got := restoreMemoryRangesSize(context.Background(), restoreDir, 64<<20); got != 64<<20 {
			t.Fatalf("restoreMemoryRangesSize(symlink) = %d, want fallback %d", got, 64<<20)
		}
	})

	t.Run("rejects_cmem_exceeding_actor_memory_limit", func(t *testing.T) {
		root := t.TempDir()
		restoreDir := filepath.Join(root, "restore")
		if err := os.MkdirAll(restoreDir, 0o755); err != nil {
			t.Fatal(err)
		}
		rawSrc := filepath.Join(root, "big.raw")
		if err := os.WriteFile(rawSrc, bytes.Repeat([]byte{0x44}, 64*1024), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := fc.CompressSparseMemory(context.Background(), rawSrc, filepath.Join(restoreDir, memoryRangesCompressedFile), fc.CodecZstd); err != nil {
			t.Fatal(err)
		}
		dirs := &ateworkerpb.ActorDirs{
			RootDir:       filepath.Join(root, "actor"),
			CheckpointDir: filepath.Join(root, "actor", "checkpoint"),
		}
		if _, _, err := prepareRestoreMemory(context.Background(), dirs, restoreDir, 16*1024); err == nil || !strings.Contains(err.Error(), "exceeds actor limit") {
			t.Fatalf("prepareRestoreMemory(over limit) = %v, want actor limit error", err)
		}
		if _, _, err := prepareRestoreMemory(context.Background(), dirs, restoreDir, 0); err == nil || !strings.Contains(err.Error(), "positive actor memory limit") {
			t.Fatalf("prepareRestoreMemory(zero limit) = %v, want positive actor memory limit error", err)
		}
	})

	t.Run("removes_stale_restore_mem_on_uncompressed_restore", func(t *testing.T) {
		root := t.TempDir()
		restoreDir := filepath.Join(root, "restore")
		if err := os.MkdirAll(restoreDir, 0o755); err != nil {
			t.Fatal(err)
		}
		rawPath := filepath.Join(restoreDir, memoryRangesFile)
		if err := os.WriteFile(rawPath, bytes.Repeat([]byte{0x33}, 4096), 0o600); err != nil {
			t.Fatal(err)
		}
		dirs := &ateworkerpb.ActorDirs{
			RootDir:       filepath.Join(root, "actor"),
			CheckpointDir: filepath.Join(root, "actor", "checkpoint"),
		}
		staleDir := restoreMemDir(dirs.GetRootDir(), dirs.GetCheckpointDir())
		if err := os.MkdirAll(staleDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(staleDir, memoryRangesFile), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		gotPath, gotDir, err := prepareRestoreMemory(context.Background(), dirs, restoreDir, 0)
		if err != nil || gotPath != rawPath || gotDir != "" {
			t.Fatalf("prepareRestoreMemory = (%q, %q, %v), want (%q, \"\", nil)", gotPath, gotDir, err, rawPath)
		}
		if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
			t.Fatalf("expected stale %q to be removed on uncompressed restore, stat err=%v", staleDir, err)
		}
	})

	t.Run("compress_snapshot_memory_keeps_raw_on_error_and_fails_on_cancel_or_missing_raw", func(t *testing.T) {
		// 1. Non-canceled compression error keeps valid raw memory-ranges, removes stale .cmem,
		// and sparsifies in place when sparsifyOnFallback is true (non-full, non-merge).
		dir := t.TempDir()
		rawPath := filepath.Join(dir, memoryRangesFile)
		cmemPath := filepath.Join(dir, memoryRangesCompressedFile)
		// 1 MiB of all-zero pages + 4 KiB non-zero page, written densely.
		rawData := make([]byte, (1<<20)+4096)
		copy(rawData[1<<20:], bytes.Repeat([]byte{0x55}, 4096))
		if err := os.WriteFile(rawPath, rawData, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cmemPath, []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := compressSnapshotMemory(context.Background(), dir, fc.CompressCodec(99), true); err != nil {
			t.Fatalf("expected nil fallback error with valid raw file, got %v", err)
		}
		gotRaw, err := os.ReadFile(rawPath)
		if err != nil || !bytes.Equal(gotRaw, rawData) {
			t.Fatalf("expected raw %q to remain intact, err=%v", rawPath, err)
		}
		if _, err := os.Stat(cmemPath); !os.IsNotExist(err) {
			t.Fatalf("expected stale %q to be removed on fallback, stat err=%v", cmemPath, err)
		}
		if fi, err := os.Stat(rawPath); err != nil {
			t.Fatal(err)
		} else if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Blocks*512 >= fi.Size() {
			t.Fatalf("expected fallback sparsifyInPlace to punch zero pages: allocated=%d >= size=%d", st.Blocks*512, fi.Size())
		}

		// 2. Missing raw file returns an error (never falls back to success).
		emptyDir := t.TempDir()
		if err := compressSnapshotMemory(context.Background(), emptyDir, fc.CodecZstd, false); err == nil {
			t.Fatal("expected error when raw memory-ranges is missing")
		} else if !errors.Is(err, fc.ErrSourceRead) {
			t.Fatalf("expected fc.ErrSourceRead for missing raw file, got %v", err)
		}

		// 3. Unreadable regular raw file (source read error) returns an error instead of falling back.
		if os.Geteuid() != 0 {
			unreadableDir := t.TempDir()
			unreadableRaw := filepath.Join(unreadableDir, memoryRangesFile)
			if err := os.WriteFile(unreadableRaw, bytes.Repeat([]byte{0x11}, 4096), 0o000); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(unreadableRaw, 0o600) })
			if err := compressSnapshotMemory(context.Background(), unreadableDir, fc.CodecZstd, true); err == nil {
				t.Fatal("expected error when raw memory-ranges is unreadable")
			} else if !errors.Is(err, fc.ErrSourceRead) {
				t.Fatalf("expected fc.ErrSourceRead for unreadable raw file, got %v", err)
			}
		}

		// 4. Canceled context returns context.Canceled.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := compressSnapshotMemory(ctx, dir, fc.CodecZstd, false); err != context.Canceled {
			t.Fatalf("compressSnapshotMemory(canceled) = %v, want context.Canceled", err)
		}
	})
}

func TestRecordCompletedCheckpointCompressedCapability(t *testing.T) {
	svc := NewService("pod", "/bin/fc", false, 100, nil, actorlog.NewActorLogger(io.Discard, false), "boot", nil, WithCompressMemorySnapshots(fc.CodecZstd))
	attr := resources.ActorAttribution{UID: "actor-1"}

	ckptRaw := t.TempDir()
	respRaw := svc.recordCompletedCheckpoint(
		context.Background(), attr, nil, ckptRaw,
		ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
		[]string{vmStateFile, memoryRangesFile}, nil,
	)
	if len(respRaw.GetCapabilities().GetRequired()) != 0 {
		t.Fatalf("uncompressed checkpoint capabilities = %v, want empty", respRaw.GetCapabilities().GetRequired())
	}

	ckptComp := t.TempDir()
	respComp := svc.recordCompletedCheckpoint(
		context.Background(), attr, nil, ckptComp,
		ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
		[]string{vmStateFile, memoryRangesCompressedFile}, nil,
	)
	gotCaps := respComp.GetCapabilities().GetRequired()
	if !slices.Contains(gotCaps, capFirecrackerCompressedMemory) {
		t.Fatalf("compressed checkpoint capabilities = %v, want %q", gotCaps, capFirecrackerCompressedMemory)
	}
}
