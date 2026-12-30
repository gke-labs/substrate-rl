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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/fc"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

func TestResolveCompressLocalSnapshots(t *testing.T) {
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
			name:    "env_overrides_unset_flag",
			flagVal: "off",
			envVal:  " zstd-raw ",
			want:    fc.CodecZstdRaw,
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
			got, err := resolveCompressLocalSnapshots(tc.flagVal, tc.flagChanged, tc.envVal)
			if (err != nil) != tc.wantErr {
				t.Fatalf("resolveCompressLocalSnapshots() err=%v, wantErr=%v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("resolveCompressLocalSnapshots() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWithCompressLocalSnapshotsWriteSlots(t *testing.T) {
	svcOff := NewService("pod", "/bin/fc", false, 100, nil, nil, "boot", nil, WithCompressLocalSnapshots(fc.CodecNone))
	if cap(svcOff.snapshotWrites) != snapshotWriteSlots {
		t.Fatalf("uncompressed snapshotWrites cap = %d, want %d", cap(svcOff.snapshotWrites), snapshotWriteSlots)
	}
	svcOn := NewService("pod", "/bin/fc", false, 100, nil, nil, "boot", nil, WithCompressLocalSnapshots(fc.CodecZstdRaw))
	if cap(svcOn.snapshotWrites) != compressedSnapshotWriteSlots {
		t.Fatalf("compressed snapshotWrites cap = %d, want %d", cap(svcOn.snapshotWrites), compressedSnapshotWriteSlots)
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
		if _, _, err := prepareRestoreMemory(context.Background(), dirs, restoreDir); err == nil {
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
		if _, _, err := prepareRestoreMemory(context.Background(), dirs, restoreDir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("prepareRestoreMemory = %v, want non-regular file error", err)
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
		gotPath, gotDir, err := prepareRestoreMemory(context.Background(), dirs, restoreDir)
		if err != nil || gotPath != rawPath || gotDir != "" {
			t.Fatalf("prepareRestoreMemory = (%q, %q, %v), want (%q, \"\", nil)", gotPath, gotDir, err, rawPath)
		}
		if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
			t.Fatalf("expected stale %q to be removed on uncompressed restore, stat err=%v", staleDir, err)
		}
	})
}
