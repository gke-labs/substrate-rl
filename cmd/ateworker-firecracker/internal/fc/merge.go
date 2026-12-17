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

package fc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

const sparseBlock = 4096

var zeroBlock = make([]byte, sparseBlock)

func MergeSparseOverlay(ctx context.Context, baseFile, deltaFile, outFile string) error {
	if err := checkSameSize(baseFile, deltaFile); err != nil {
		return err
	}
	tmp := outFile + ".merge.tmp"
	_ = os.Remove(tmp)
	if err := CopySparseFile(ctx, baseFile, tmp); err != nil {
		return fmt.Errorf("sparse copy base->tmp: %w", err)
	}
	if err := overlayDataExtents(ctx, deltaFile, tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	// Unlink before rename so ext4 data=ordered does not synchronously flush tmp's dirty pages.
	if err := os.Remove(outFile); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove old out: %w", err)
	}
	return os.Rename(tmp, outFile)
}

func MergeDeltaIntoBase(ctx context.Context, baseFile, deltaFile string) error {
	bi, di, err := statSameSize(baseFile, deltaFile)
	if err != nil {
		return err
	}
	if !canMergeInPlace(bi, di) {
		return MergeSparseOverlay(ctx, baseFile, deltaFile, deltaFile)
	}
	if err := overlayDataExtents(ctx, deltaFile, baseFile); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Remove(deltaFile); err != nil {
		return fmt.Errorf("remove old delta: %w", err)
	}
	return os.Link(baseFile, deltaFile)
}

func checkSameSize(baseFile, deltaFile string) error {
	_, _, err := statSameSize(baseFile, deltaFile)
	return err
}

func statSameSize(baseFile, deltaFile string) (os.FileInfo, os.FileInfo, error) {
	bi, err := os.Stat(baseFile)
	if err != nil {
		return nil, nil, fmt.Errorf("stat base %q: %w", baseFile, err)
	}
	di, err := os.Stat(deltaFile)
	if err != nil {
		return nil, nil, fmt.Errorf("stat delta %q: %w", deltaFile, err)
	}
	if di.Size() != bi.Size() {
		return nil, nil, fmt.Errorf("memfile size mismatch: base=%d delta=%d", bi.Size(), di.Size())
	}
	return bi, di, nil
}

func canMergeInPlace(bi, di os.FileInfo) bool {
	bst, bOk := bi.Sys().(*syscall.Stat_t)
	dst, dOk := di.Sys().(*syscall.Stat_t)
	if !bOk || !dOk {
		return false
	}
	return bst.Nlink == 1 && bst.Dev == dst.Dev
}

func overlayDataExtents(ctx context.Context, deltaFile, dstFile string) error {
	d, err := os.Open(deltaFile)
	if err != nil {
		return fmt.Errorf("open delta %q: %w", deltaFile, err)
	}
	closeD := sync.OnceValue(d.Close)
	defer func() { _ = closeD() }()

	dst, err := os.OpenFile(dstFile, os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	closeDst := sync.OnceValue(dst.Close)
	defer func() { _ = closeDst() }()

	if err := overlaySparseRegions(ctx, d, dst); err != nil {
		return err
	}
	if err := closeDst(); err != nil {
		return err
	}
	return closeD()
}

// PunchZeroPages reclaims allocated filesystem blocks for all-zero 4 KiB pages
// inside data extents of path in place via FALLOC_FL_PUNCH_HOLE, avoiding
// temporary double-space copies on tmpfs. Returns unix.EOPNOTSUPP or
// unix.ENOSYS if the filesystem does not support hole punching.
func PunchZeroPages(ctx context.Context, path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	closeF := sync.OnceValue(f.Close)
	defer func() { _ = closeF() }()

	si, err := f.Stat()
	if err != nil {
		return err
	}
	size := si.Size()
	fd := int(f.Fd())
	buf := make([]byte, 1<<20)
	for off := int64(0); off < size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		ds, de, done, err := nextDataExtent(fd, off)
		if err != nil || done {
			return err
		}
		if err := punchZeroExtent(ctx, f, fd, ds, de, buf); err != nil {
			return err
		}
		off = de
	}
	return closeF()
}

// punchHole releases the allocated blocks for [off, off+length) while keeping
// the file's logical size unchanged, retrying if interrupted by a signal
// (such as Go async preemption).
func punchHole(fd int, off, length int64) error {
	for {
		err := unix.Fallocate(fd, unix.FALLOC_FL_PUNCH_HOLE|unix.FALLOC_FL_KEEP_SIZE, off, length)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func punchZeroExtent(ctx context.Context, f *os.File, fd int, ds, de int64, buf []byte) error {
	for pos := ds; pos < de; {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Align to the next sparseBlock boundary so hole punches only cover
		// full aligned blocks and ReadAt chunks stay block-aligned.
		if rem := pos % sparseBlock; rem != 0 {
			pos += sparseBlock - rem
			if pos >= de {
				return nil
			}
		}
		n := min(int64(len(buf)), de-pos)
		if _, err := f.ReadAt(buf[:n], pos); err != nil {
			return fmt.Errorf("reading data region: %w", err)
		}
		for i := int64(0); i+sparseBlock <= n; {
			if !allZero(buf[i : i+sparseBlock]) {
				i += sparseBlock
				continue
			}
			end := i + sparseBlock
			for end+sparseBlock <= n && allZero(buf[end:end+sparseBlock]) {
				end += sparseBlock
			}
			if err := punchHole(fd, pos+i, end-i); err != nil {
				return err
			}
			i = end
		}
		pos += n
	}
	return nil
}

// overlaySparseRegions copies data extents from delta onto dst while punching
// holes for full 4 KiB all-zero pages so zeroed guest pages both overwrite
// non-zero base pages and release allocated blocks on tmpfs/ext4.
func overlaySparseRegions(ctx context.Context, src, dst *os.File) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	si, err := src.Stat()
	if err != nil {
		return err
	}
	size := si.Size()
	sfd := int(src.Fd())
	dfd := int(dst.Fd())
	buf := make([]byte, 1<<20)
	canPunch := true
	for off := int64(0); off < size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		ds, de, done, err := nextDataExtent(sfd, off)
		if err != nil || done {
			return err
		}
		for pos := ds; pos < de; {
			if err := ctx.Err(); err != nil {
				return err
			}
			n := min(int64(len(buf)), de-pos)
			if _, err := src.ReadAt(buf[:n], pos); err != nil {
				return fmt.Errorf("reading data region: %w", err)
			}
			if err := writeOrPunchExtent(dst, dfd, buf[:n], pos, &canPunch); err != nil {
				return err
			}
			pos += n
		}
		off = de
	}
	return nil
}

func writeOrPunchExtent(dst *os.File, dfd int, p []byte, off int64, canPunch *bool) error {
	for i := 0; i < len(p); {
		if *canPunch && (off+int64(i))%sparseBlock == 0 && i+sparseBlock <= len(p) && allZero(p[i:i+sparseBlock]) {
			end := i + sparseBlock
			for end+sparseBlock <= len(p) && allZero(p[end:end+sparseBlock]) {
				end += sparseBlock
			}
			err := punchHole(dfd, off+int64(i), int64(end-i))
			if err == nil {
				i = end
				continue
			}
			if !errors.Is(err, unix.EOPNOTSUPP) && !errors.Is(err, unix.ENOSYS) {
				return err
			}
			*canPunch = false
		}
		// Align the first step to the next sparseBlock boundary so an
		// unaligned prefix does not prevent punching aligned zero pages later
		// in p.
		step := sparseBlock
		if rem := (off + int64(i)) % sparseBlock; rem != 0 {
			step = int(sparseBlock - rem)
		}
		end := min(i+step, len(p))
		for end < len(p) {
			if *canPunch && (off+int64(end))%sparseBlock == 0 && end+sparseBlock <= len(p) && allZero(p[end:end+sparseBlock]) {
				break
			}
			end = min(end+sparseBlock, len(p))
		}
		if _, err := dst.WriteAt(p[i:end], off+int64(i)); err != nil {
			return err
		}
		i = end
	}
	return nil
}

// CopyExtents preserves explicit zero pages inside data extents so Diff deltas overwrite non-zero base pages.
func CopyExtents(ctx context.Context, srcPath, dstPath string) error {
	return createSparseFrom(srcPath, dstPath, func(s, d *os.File, _ int64) error {
		_, err := copySparseRegions(ctx, s, d)
		return err
	})
}

func CopySparseFile(ctx context.Context, srcPath, dstPath string) error {
	return createSparseFrom(srcPath, dstPath, func(s, d *os.File, size int64) error {
		return copyNonZeroRegions(ctx, s, d, size)
	})
}

func createSparseFrom(srcPath, dstPath string, copyFn func(src, dst *os.File, size int64) error) error {
	s, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer s.Close()
	si, err := s.Stat()
	if err != nil {
		return err
	}
	d, err := os.OpenFile(dstPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	closeD := sync.OnceValue(d.Close)
	defer func() { _ = closeD() }()
	if err := d.Truncate(si.Size()); err != nil {
		return err
	}
	if err := copyFn(s, d, si.Size()); err != nil {
		return err
	}
	return closeD()
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (cr contextReader) Read(p []byte) (int, error) {
	if err := cr.ctx.Err(); err != nil {
		return 0, err
	}
	return cr.r.Read(p)
}

func copySparseRegions(ctx context.Context, src, dst *os.File) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	si, err := src.Stat()
	if err != nil {
		return 0, err
	}
	size := si.Size()
	sfd := int(src.Fd())
	buf := make([]byte, 1<<20)
	var copied int64
	for off := int64(0); off < size; {
		if err := ctx.Err(); err != nil {
			return copied, err
		}
		ds, de, done, err := nextDataExtent(sfd, off)
		if err != nil || done {
			return copied, err
		}
		n, err := copyExtentRange(ctx, src, dst, ds, de, buf)
		copied += n
		if err != nil {
			return copied, err
		}
		off = de
	}
	return copied, nil
}

func nextDataExtent(fd int, off int64) (ds, de int64, done bool, err error) {
	ds, err = unix.Seek(fd, off, unix.SEEK_DATA)
	if errors.Is(err, unix.ENXIO) {
		return 0, 0, true, nil
	}
	if err != nil {
		return 0, 0, false, fmt.Errorf("SEEK_DATA: %w", err)
	}
	de, err = unix.Seek(fd, ds, unix.SEEK_HOLE)
	if err != nil {
		return 0, 0, false, fmt.Errorf("SEEK_HOLE: %w", err)
	}
	return ds, de, false, nil
}

func copyExtentRange(ctx context.Context, src, dst *os.File, ds, de int64, buf []byte) (int64, error) {
	if _, err := src.Seek(ds, io.SeekStart); err != nil {
		return 0, err
	}
	if _, err := dst.Seek(ds, io.SeekStart); err != nil {
		return 0, err
	}
	cr := contextReader{ctx: ctx, r: src}
	var copied int64
	for remaining := de - ds; remaining > 0; {
		n := min(int64(len(buf)), remaining)
		r, err := io.ReadFull(cr, buf[:n])
		if r > 0 {
			if _, werr := dst.Write(buf[:r]); werr != nil {
				return copied, werr
			}
			copied += int64(r)
		}
		if err != nil {
			return copied, fmt.Errorf("reading data region: %w", err)
		}
		remaining -= int64(r)
	}
	return copied, nil
}

func copyNonZeroRegions(ctx context.Context, src, dst *os.File, size int64) error {
	sfd := int(src.Fd())
	buf := make([]byte, 1<<20)
	for off := int64(0); off < size; {
		ds, de, done, err := nextDataExtent(sfd, off)
		if err != nil || done {
			return err
		}
		if err := copyNonZeroExtent(ctx, src, dst, ds, de, buf); err != nil {
			return err
		}
		off = de
	}
	return nil
}

func copyNonZeroExtent(ctx context.Context, src, dst *os.File, ds, de int64, buf []byte) error {
	for pos := ds; pos < de; {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(int64(len(buf)), de-pos)
		if _, err := src.ReadAt(buf[:n], pos); err != nil {
			return fmt.Errorf("reading data region: %w", err)
		}
		if err := writeNonZero(dst, buf[:n], pos); err != nil {
			return err
		}
		pos += n
	}
	return nil
}

func writeNonZero(dst *os.File, p []byte, off int64) error {
	for i := 0; i < len(p); {
		if allZero(p[i:min(i+sparseBlock, len(p))]) {
			i += sparseBlock
			continue
		}
		end := i + sparseBlock
		for end < len(p) && !allZero(p[end:min(end+sparseBlock, len(p))]) {
			end += sparseBlock
		}
		end = min(end, len(p))
		if _, err := dst.WriteAt(p[i:end], off+int64(i)); err != nil {
			return err
		}
		i = end
	}
	return nil
}

func allZero(b []byte) bool {
	return bytes.Equal(b, zeroBlock[:len(b)])
}
