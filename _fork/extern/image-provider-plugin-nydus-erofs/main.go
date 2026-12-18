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
	"flag"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	"google.golang.org/grpc"
)

func main() {
	var (
		listenSocket      = flag.String("listen-socket", "/run/ate/image-provider.sock", "Unix socket path for ImageProviderPlugin gRPC")
		mountDir          = flag.String("mount-dir", "/var/lib/ate/nydus-erofs", "FUSE mountpoint exposing <digest>.erofs files")
		cacheDir          = flag.String("cache-dir", "/var/lib/ate/nydus-erofs-cache", "Local cache dir for image.boot metadata files")
		drainCompleteFile = flag.String("drain-complete-file", "/run/ate/drain-complete", "File touched after graceful shutdown")
		chunkCacheMiB     = flag.Int64("chunk-cache-mib", 512, "In-memory content-addressed decompressed chunk LRU size (MiB)")
		windowCacheMiB    = flag.Int64("window-cache-mib", 512, "In-memory 512 KiB HTTP Range window LRU size (MiB)")
	)
	flag.Parse()

	if err := os.MkdirAll(*mountDir, 0o755); err != nil {
		slog.Error("failed to create mount dir", slog.String("dir", *mountDir), slog.Any("err", err))
		os.Exit(1)
	}
	if err := os.MkdirAll(*cacheDir, 0o755); err != nil {
		slog.Error("failed to create cache dir", slog.String("dir", *cacheDir), slog.Any("err", err))
		os.Exit(1)
	}
	if err := os.MkdirAll(filepath.Dir(*listenSocket), 0o755); err != nil {
		slog.Error("failed to create socket dir", slog.String("sock", *listenSocket), slog.Any("err", err))
		os.Exit(1)
	}

	// Clean stale FUSE mount from a previous crash if any.
	_ = syscall.Unmount(*mountDir, syscall.MNT_DETACH)
	_ = os.Remove(*listenSocket)

	store := newBlobStore(*chunkCacheMiB<<20, *windowCacheMiB<<20)
	root := newEROFSRoot(store)
	fuseSrv, err := mountEROFSFUSE(*mountDir, root)
	if err != nil {
		slog.Error("failed to mount FUSE", slog.String("mountDir", *mountDir), slog.Any("err", err))
		os.Exit(1)
	}
	slog.Info("mounted lazy Nydus EROFS FUSE", slog.String("mountDir", *mountDir),
		slog.Int64("chunkCacheMiB", *chunkCacheMiB), slog.Int64("windowCacheMiB", *windowCacheMiB))

	lis, err := net.Listen("unix", *listenSocket)
	if err != nil {
		_ = fuseSrv.Unmount()
		slog.Error("failed to listen on unix socket", slog.String("sock", *listenSocket), slog.Any("err", err))
		os.Exit(1)
	}
	_ = os.Chmod(*listenSocket, 0o660)

	srv := newNydusEROFSServer(store, root, *mountDir, *cacheDir)
	grpcSrv := grpc.NewServer()
	imageprovider.RegisterImageProviderPluginServer(grpcSrv, srv)

	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			srv.mu.RLock()
			nImgs := len(srv.byKey)
			nLeases := len(srv.leases)
			srv.mu.RUnlock()
			slog.Info("nydus-erofs stats",
				slog.Int("images", nImgs),
				slog.Int("leases", nLeases),
				slog.Int64("chunkHits", store.chunkHits.Load()),
				slog.Int64("chunkMisses", store.chunkMisses.Load()),
				slog.Int64("winHits", store.winHits.Load()),
				slog.Int64("winMisses", store.winMisses.Load()),
				slog.Int64("httpMiB", store.httpBytes.Load()/(1<<20)))
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		sig := <-sigCh
		slog.Info("shutting down nydus-erofs plugin", slog.String("signal", sig.String()))
		srv.draining.Store(true)
		grpcSrv.GracefulStop()
		_ = fuseSrv.Unmount()
		_ = os.Remove(*listenSocket)
		if *drainCompleteFile != "" {
			_ = os.WriteFile(*drainCompleteFile, []byte("ok\n"), 0o644)
		}
	}()

	slog.Info("listening for ImageProviderPlugin gRPC", slog.String("sock", *listenSocket))
	if err := grpcSrv.Serve(lis); err != nil {
		slog.Error("gRPC server exited with error", slog.Any("err", err))
		os.Exit(1)
	}
}
