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

	if _, err := copySparseRegions(ctx, d, dst); err != nil {
		return err
	}
	if err := closeDst(); err != nil {
		return err
	}
	return closeD()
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
