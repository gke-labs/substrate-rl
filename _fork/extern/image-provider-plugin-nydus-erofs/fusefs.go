// Copyright 2026 Google LLC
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
	"context"
	"encoding/binary"
	"encoding/hex"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

// erofsRoot is the FUSE root directory exposing <digest_hex>.erofs regular files.
type erofsRoot struct {
	fs.Inode
	mu      sync.RWMutex
	store   *BlobStore
	images  map[string]*RAFSImage // filename ("<hex>.erofs") -> *RAFSImage
	mounted atomic.Bool
}

var (
	_ fs.NodeLookuper  = (*erofsRoot)(nil)
	_ fs.NodeReaddirer = (*erofsRoot)(nil)
	_ fs.NodeGetattrer = (*erofsRoot)(nil)
)

func newEROFSRoot(store *BlobStore) *erofsRoot {
	return &erofsRoot{
		store:  store,
		images: make(map[string]*RAFSImage),
	}
}

func (r *erofsRoot) Register(img *RAFSImage) string {
	name := img.DigestHex + ".erofs"
	r.mu.Lock()
	r.images[name] = img
	r.mu.Unlock()
	return name
}

func (r *erofsRoot) Unregister(name string) {
	r.mu.Lock()
	delete(r.images, name)
	r.mu.Unlock()
	if r.mounted.Load() {
		r.RmChild(name)
		_ = r.NotifyEntry(name)
	}
}

func (r *erofsRoot) Get(name string) (*RAFSImage, bool) {
	r.mu.RLock()
	img, ok := r.images[name]
	r.mu.RUnlock()
	return img, ok
}

func stableIno(name string) uint64 {
	h := strings.TrimSuffix(name, ".erofs")
	if b, err := hex.DecodeString(h); err == nil && len(b) >= 8 {
		v := binary.LittleEndian.Uint64(b[:8])
		if v > 1 {
			return v
		}
	}
	return 2
}

func (r *erofsRoot) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = 0o755
	out.Ino = 1
	return 0
}

func (r *erofsRoot) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	img, ok := r.Get(name)
	if !ok {
		return nil, syscall.ENOENT
	}
	ino := stableIno(name)
	out.Attr.Mode = fuse.S_IFREG | 0o444
	out.Attr.Size = img.TotalSize
	out.Attr.Ino = ino
	out.Attr.Nlink = 1
	out.SetEntryTimeout(time.Hour)
	out.SetAttrTimeout(time.Hour)

	child := r.NewPersistentInode(ctx, &erofsFileNode{
		root:  r,
		store: r.store,
		name:  name,
		ino:   ino,
	}, fs.StableAttr{Mode: fuse.S_IFREG, Ino: ino})
	return child, 0
}

func (r *erofsRoot) Readdir(_ context.Context) (fs.DirStream, syscall.Errno) {
	r.mu.RLock()
	entries := make([]fuse.DirEntry, 0, len(r.images))
	for name := range r.images {
		entries = append(entries, fuse.DirEntry{
			Name: name,
			Mode: fuse.S_IFREG,
			Ino:  stableIno(name),
		})
	}
	r.mu.RUnlock()
	return fs.NewListDirStream(entries), 0
}

type erofsFileNode struct {
	fs.Inode
	root  *erofsRoot
	store *BlobStore
	name  string
	ino   uint64
}

var (
	_ fs.NodeGetattrer = (*erofsFileNode)(nil)
	_ fs.NodeOpener    = (*erofsFileNode)(nil)
	_ fs.NodeReader    = (*erofsFileNode)(nil)
)

func (n *erofsFileNode) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	img, ok := n.root.Get(n.name)
	if !ok {
		return syscall.ENOENT
	}
	out.Mode = fuse.S_IFREG | 0o444
	out.Size = img.TotalSize
	out.Ino = n.ino
	out.Nlink = 1
	out.Blksize = erofsBlockSize
	out.Blocks = (img.TotalSize + 511) / 512
	return 0
}

func (n *erofsFileNode) Open(_ context.Context, _ uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if _, ok := n.root.Get(n.name); !ok {
		return nil, 0, syscall.ENOENT
	}
	// Immutable content-addressed EROFS image: keep kernel page cache across opens/VMs.
	return nil, fuse.FOPEN_KEEP_CACHE, 0
}

func (n *erofsFileNode) Read(ctx context.Context, _ fs.FileHandle, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	img, ok := n.root.Get(n.name)
	if !ok {
		return nil, syscall.ENOENT
	}
	nr, err := n.store.ReadAt(ctx, img, dest, off)
	if err != nil && err != io.EOF {
		slog.Warn("FUSE ReadAt failed", slog.String("digest", shortDigest(img.DigestHex)), slog.Int64("off", off), slog.Int("len", len(dest)), slog.Any("err", err))
		return nil, syscall.EIO
	}
	return fuse.ReadResultData(dest[:nr]), 0
}

func mountEROFSFUSE(mountDir string, root *erofsRoot) (*fuse.Server, error) {
	entryTimeout := time.Hour
	attrTimeout := time.Hour
	opts := &fs.Options{
		MountOptions: fuse.MountOptions{
			AllowOther:     true,
			FsName:         "nydus-erofs",
			Name:           "nydus-erofs",
			MaxReadAhead:   128 * 1024,
			DirectMount:    true,
			DisableXAttrs:  true,
			RememberInodes: true,
			SyncRead:       false,
			EnableLocks:    false,
			MaxBackground:  256,
		},
		EntryTimeout: &entryTimeout,
		AttrTimeout:  &attrTimeout,
	}
	srv, err := fs.Mount(mountDir, root, opts)
	if err != nil {
		return nil, err
	}
	root.mounted.Store(true)
	return srv, nil
}
