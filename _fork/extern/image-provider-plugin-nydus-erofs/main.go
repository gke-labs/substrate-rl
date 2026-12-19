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
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	"google.golang.org/grpc"
)

func main() {
	var (
		mode               = flag.String("mode", "plugin", "Run mode: 'plugin' (node FUSE+gRPC ImageProviderPlugin) or 'range-proxy' (stateless in-memory HTTP Range cache proxy)")
		listenSocket       = flag.String("listen-socket", "/run/ate/image-provider.sock", "Unix socket path for ImageProviderPlugin gRPC")
		mountDir           = flag.String("mount-dir", "/var/lib/ate/nydus-erofs", "FUSE mountpoint exposing <digest>.erofs files")
		cacheDir           = flag.String("cache-dir", "/var/lib/ate/nydus-erofs-cache", "Local cache dir for image.boot metadata files")
		drainCompleteFile  = flag.String("drain-complete-file", "/run/ate/drain-complete", "File touched after graceful shutdown")
		chunkCacheMiB      = flag.Int64("chunk-cache-mib", 512, "In-memory content-addressed decompressed chunk LRU size (MiB)")
		windowCacheMiB     = flag.Int64("window-cache-mib", 512, "In-memory HTTP Range window LRU size (MiB)")
		windowSizeKiB      = flag.Int64("window-size-kib", 512, "HTTP Range fetch window size (KiB)")
		blobMirror         = flag.String("blob-mirror", "", "Optional comma-separated HTTP registry mirror/cache proxy base URLs for data blob Range reads; falls back to upstream HTTPS on error")
		blobMirrorHeadless = flag.String("blob-mirror-headless", "", "Optional headless Kubernetes Service host:port (e.g. nydus-range-cache.ns.svc.cluster.local:8080) resolved via DNS for rendezvous-hashed Range reads")
		blobMirrorHosts    = flag.String("blob-mirror-hosts", "", "Optional comma-separated registry hostnames to route through --blob-mirror / --blob-mirror-headless (default: all hosts)")
		warmupRegistry     = flag.String("warmup-registry", "", "Optional registry hostname to pre-warm OAuth token and HTTP/2 connection pool on startup")
		proxyListen        = flag.String("proxy-listen", ":8080", "Listen address for --mode=range-proxy")
		proxyCacheMiB      = flag.Int64("proxy-cache-mib", 2048, "In-memory LRU size (MiB) for --mode=range-proxy")
	)
	flag.Parse()

	if *mode == "range-proxy" {
		runRangeProxy(*proxyListen, *proxyCacheMiB, strings.TrimSpace(*warmupRegistry))
		return
	}

	// Clean any stale FUSE mount BEFORE os.MkdirAll: a disconnected FUSE
	// mountpoint returns ENOTCONN on stat, causing os.MkdirAll to call mkdir
	// and fail with EEXIST.
	_ = syscall.Unmount(*mountDir, syscall.MNT_DETACH)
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
	_ = os.Remove(*listenSocket)

	var mirrorURLs []string
	for _, u := range strings.Split(*blobMirror, ",") {
		if u = strings.TrimRight(strings.TrimSpace(u), "/"); u != "" {
			mirrorURLs = append(mirrorURLs, u)
		}
	}
	var mirrorHosts []string
	for _, h := range strings.Split(*blobMirrorHosts, ",") {
		if h = strings.TrimSpace(h); h != "" {
			mirrorHosts = append(mirrorHosts, h)
		}
	}
	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:    *chunkCacheMiB << 20,
		WindowCacheBytes:   *windowCacheMiB << 20,
		WindowSizeBytes:    uint64(*windowSizeKiB) << 10,
		BlobMirrorURLs:     mirrorURLs,
		BlobMirrorHeadless: strings.TrimSpace(*blobMirrorHeadless),
		BlobMirrorHosts:    mirrorHosts,
	})
	if host := strings.TrimSpace(*warmupRegistry); host != "" {
		go func() {
			wctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			store.Warmup(wctx, host)
		}()
	}
	root := newEROFSRoot(store)
	fuseSrv, err := mountEROFSFUSE(*mountDir, root)
	if err != nil {
		slog.Error("failed to mount FUSE", slog.String("mountDir", *mountDir), slog.Any("err", err))
		os.Exit(1)
	}
	slog.Info("mounted lazy Nydus EROFS FUSE", slog.String("mountDir", *mountDir),
		slog.Int64("chunkCacheMiB", *chunkCacheMiB), slog.Int64("windowCacheMiB", *windowCacheMiB),
		slog.Int64("windowSizeKiB", *windowSizeKiB), slog.String("blobMirrorHeadless", store.blobMirrorHeadless),
		slog.Int("mirrorPeers", len(store.blobMirrorURLs)))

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
			store.mirrorMu.RLock()
			nPeers := len(store.blobMirrorURLs)
			store.mirrorMu.RUnlock()
			slog.Info("nydus-erofs stats",
				slog.Int("images", nImgs),
				slog.Int("leases", nLeases),
				slog.Int("mirrorPeers", nPeers),
				slog.Int64("bootFetches", srv.bootFetches.Load()),
				slog.Int64("bootCacheHits", srv.bootCacheHits.Load()),
				slog.Int64("chunkHits", store.chunkHits.Load()),
				slog.Int64("chunkMisses", store.chunkMisses.Load()),
				slog.Int64("winHits", store.winHits.Load()),
				slog.Int64("winMisses", store.winMisses.Load()),
				slog.Int64("mirrorHits", store.mirrorHits.Load()),
				slog.Int64("mirrorFallbacks", store.mirrorFallbacks.Load()),
				slog.Int64("ar429s", store.ar429s.Load()),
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

func runRangeProxy(listenAddr string, cacheMiB int64, warmupHost string) {
	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:  16 << 20,
		WindowCacheBytes: 16 << 20,
	})
	if warmupHost != "" {
		go func() {
			wctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			store.Warmup(wctx, warmupHost)
		}()
	}
	proxy := newRangeCacheProxy(store, cacheMiB<<20)
	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			slog.Info("range-proxy stats",
				slog.Int64("hits", proxy.hits.Load()),
				slog.Int64("misses", proxy.misses.Load()),
				slog.Int64("coalesced", proxy.coalesced.Load()),
				slog.Int64("upstreamErr", proxy.upstreamErr.Load()),
				slog.Int64("ar429s", store.ar429s.Load()),
				slog.Int64("upstreamMiB", store.httpBytes.Load()/(1<<20)),
				slog.Int64("servedMiB", proxy.servedBytes.Load()/(1<<20)))
		}
	}()
	httpSrv := &http.Server{
		Addr:              listenAddr,
		Handler:           proxy,
		ReadHeaderTimeout: 10 * time.Second,
	}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
	}()
	slog.Info("listening for range-proxy HTTP", slog.String("addr", listenAddr), slog.Int64("cacheMiB", cacheMiB))
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("range-proxy exited with error", slog.Any("err", err))
		os.Exit(1)
	}
}
