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
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	"google.golang.org/grpc"
)

func validateRangeProxyTLS(tlsCert, tlsKey string) error {
	if (strings.TrimSpace(tlsCert) == "") != (strings.TrimSpace(tlsKey) == "") {
		return fmt.Errorf("--proxy-tls-cert and --proxy-tls-key must either both be set or both be empty")
	}
	return nil
}

func validateBootCacheFlags(bootDiskCacheMiB int64, accessVerifyTTL time.Duration) (int64, time.Duration, error) {
	if bootDiskCacheMiB < 0 {
		return 0, 0, fmt.Errorf("--boot-disk-cache-mib must be >= 0 (got %d)", bootDiskCacheMiB)
	}
	if bootDiskCacheMiB > math.MaxInt64>>20 {
		return 0, 0, fmt.Errorf("--boot-disk-cache-mib %d exceeds max %d", bootDiskCacheMiB, int64(math.MaxInt64>>20))
	}
	if accessVerifyTTL < 0 {
		return 0, 0, fmt.Errorf("--access-verify-ttl must be >= 0 (got %v)", accessVerifyTTL)
	}
	return bootDiskCacheMiB << 20, accessVerifyTTL, nil
}

// detectCgroupMemoryLimit returns the tightest container cgroup v2 or v1 memory
// limit in bytes, or 0 if unbounded / unavailable. It resolves the process's
// own path from /proc/self/cgroup so privileged containers (which see the host
// /sys/fs/cgroup root without a cgroup namespace) still detect their container
// and pod memory limits accurately.
func detectCgroupMemoryLimit() int64 {
	return detectCgroupMemoryLimitFrom("/proc/self/cgroup", "/sys/fs/cgroup")
}

func detectCgroupMemoryLimitFrom(procCgroupPath, cgroupRoot string) int64 {
	var v2Rel, v1Rel string
	if b, err := os.ReadFile(procCgroupPath); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			parts := strings.SplitN(line, ":", 3)
			if len(parts) != 3 {
				continue
			}
			subsys, rel := parts[1], strings.TrimPrefix(parts[2], "/")
			if parts[0] == "0" && subsys == "" {
				v2Rel = rel
				continue
			}
			for _, s := range strings.Split(subsys, ",") {
				if s == "memory" {
					v1Rel = rel
				}
			}
		}
	}

	best := int64(0)
	updateBest := func(v int64) {
		if v > 0 && (best == 0 || v < best) {
			best = v
		}
	}

	// Walk cgroup v2 from container leaf up to cgroupRoot (handles both
	// privileged host-root mounts and namespaced 0::/ mounts).
	walkLimit := func(root, rel, filename string) {
		cleanRoot := filepath.Clean(root)
		cur := cleanRoot
		if rel != "" {
			cur = filepath.Clean(filepath.Join(cleanRoot, rel))
		}
		for {
			if cur != cleanRoot && !strings.HasPrefix(cur, cleanRoot+string(os.PathSeparator)) {
				break
			}
			updateBest(parseCgroupMemoryLimitFiles(filepath.Join(cur, filename), ""))
			if cur == cleanRoot {
				break
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	}

	walkLimit(cgroupRoot, v2Rel, "memory.max")
	walkLimit(filepath.Join(cgroupRoot, "memory"), v1Rel, "memory.limit_in_bytes")
	return best
}

func parseCgroupMemoryLimitFiles(v2Path, v1Path string) int64 {
	const maxReasonableLimit = int64(1) << 50 // ignore kernel "unlimited" sentinels (>= 1 PiB)
	for _, p := range []string{v2Path, v1Path} {
		if p == "" {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		s := strings.TrimSpace(string(b))
		if s == "" || s == "max" {
			continue
		}
		if v, err := strconv.ParseInt(s, 10, 64); err == nil && v > 0 && v < maxReasonableLimit {
			return v
		}
	}
	return 0
}

// computeMemoryBudget computes bounded chunk/window cache budgets and a soft
// Go memory limit (65% of container memory limit, leaving 35% headroom for OS
// page cache from image.boot reads, FUSE buffers, and burst allocations).
// Combined L1+L2 cache bytes are clamped to maxCacheBytes (when > 0) and to
// 40% of containerLimitBytes (when > 0) so Go GC never OOMKills at container limit.
func computeMemoryBudget(containerLimitBytes, chunkCacheBytes, windowCacheBytes, maxCacheBytes int64) (chunkBytes, windowBytes, goMemLimit int64) {
	effectiveCacheCap := maxCacheBytes
	if containerLimitBytes > 0 {
		goMemLimit = mulDivInt64(containerLimitBytes, 65, 100)
		safeCacheCap := mulDivInt64(containerLimitBytes, 40, 100)
		if effectiveCacheCap <= 0 || safeCacheCap < effectiveCacheCap {
			effectiveCacheCap = safeCacheCap
		}
	}
	chunkBytes, windowBytes = scaleCacheBudgets(chunkCacheBytes, windowCacheBytes, effectiveCacheCap)
	return chunkBytes, windowBytes, goMemLimit
}

func readTrimmedFile(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func splitCSV(raw string) []string {
	var out []string
	for _, s := range strings.Split(raw, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

type gracefulStopper interface {
	GracefulStop()
}

// shutdownPlugin drains active leases while keeping gRPC open so atelet can
// observe PLUGIN_STATE_DRAINING via CanProvide and release leases, then stops
// gRPC, unmounts FUSE, and writes drainCompleteFile only after unmount succeeds.
func shutdownPlugin(
	ctx context.Context,
	srv *nydusEROFSServer,
	grpcSrv gracefulStopper,
	unmount func() error,
	listenSocket, drainCompleteFile string,
) error {
	srv.draining.Store(true)
	if err := srv.WaitForNoLeases(ctx); err != nil {
		slog.Warn("drain wait ended before all leases were released", slog.Any("err", err))
	}
	grpcSrv.GracefulStop()
	if listenSocket != "" {
		_ = os.Remove(listenSocket)
	}
	if err := unmount(); err != nil {
		return fmt.Errorf("unmounting FUSE: %w", err)
	}
	if drainCompleteFile != "" {
		if err := os.WriteFile(drainCompleteFile, []byte("ok\n"), 0o644); err != nil {
			return fmt.Errorf("writing drain complete file: %w", err)
		}
	}
	return nil
}

func main() {
	var (
		mode                = flag.String("mode", "plugin", "Run mode: 'plugin' (node FUSE+gRPC ImageProviderPlugin) or 'range-proxy' (stateless in-memory HTTP Range cache proxy)")
		listenSocket        = flag.String("listen-socket", "/run/ate/image-provider.sock", "Unix socket path for ImageProviderPlugin gRPC")
		mountDir            = flag.String("mount-dir", "/var/lib/ate/nydus-erofs", "FUSE mountpoint exposing <digest>.erofs files")
		cacheDir            = flag.String("cache-dir", "/var/lib/ate/nydus-erofs-cache", "Local cache dir for image.boot metadata files")
		drainCompleteFile   = flag.String("drain-complete-file", "/run/ate/drain-complete", "File touched after graceful shutdown and FUSE unmount")
		drainTimeout        = flag.Duration("drain-timeout", 5*time.Minute, "Max time to wait for active leases to release during graceful drain")
		chunkCacheMiB       = flag.Int64("chunk-cache-mib", 512, "In-memory content-addressed decompressed chunk LRU size (MiB)")
		bootDiskCacheMiB    = flag.Int64("boot-disk-cache-mib", 0, "Max MiB of unleased .boot/.config.json files to retain on disk LRU (0 = immediate delete on lease release)")
		accessVerifyTTL     = flag.Duration("access-verify-ttl", 0, "Optional TTL to cache per-credential upstream manifest access verification (0 = verify on every PrepareImage)")
		windowCacheMiB      = flag.Int64("window-cache-mib", 512, "In-memory HTTP Range window LRU size (MiB)")
		maxCacheBytes       = flag.Int64("max-cache-bytes", 0, "Optional combined cap (bytes) across chunk + window LRU caches (0 = auto from container memory limit)")
		maxMemoryMiB        = flag.Int64("max-memory-mib", 0, "Optional container memory budget (MiB) for GOMEMLIMIT and cache auto-sizing (0 = auto-detect cgroup limit)")
		windowSizeKiB       = flag.Int64("window-size-kib", 512, "HTTP Range fetch window size (KiB)")
		blobMirror          = flag.String("blob-mirror", "", "Optional comma-separated HTTPS registry mirror/cache proxy base URLs for data blob Range reads; requires --blob-mirror-hosts")
		blobMirrorHeadless  = flag.String("blob-mirror-headless", "", "Optional headless Kubernetes Service host:port resolved via DNS for rendezvous-hashed Range reads; requires --blob-mirror-hosts")
		blobMirrorScheme    = flag.String("blob-mirror-scheme", "https", "Scheme for --blob-mirror-headless peers ('https' or 'http'; Authorization is never sent over http)")
		blobMirrorHosts     = flag.String("blob-mirror-hosts", "", "Comma-separated registry hostnames allowed to route through --blob-mirror / --blob-mirror-headless (required when mirror is configured)")
		blobMirrorAuthFile  = flag.String("blob-mirror-auth-token-file", "", "Optional path to shared secret file sent in X-Proxy-Auth to HTTPS mirror peers")
		allowAmbientGCEAuth = flag.Bool("allow-ambient-gce-auth", false, "Opt in to using ambient GCE metadata OAuth tokens for .pkg.dev / gcr.io when no explicit RegistryAuth is supplied")
		warmupRegistry      = flag.String("warmup-registry", "", "Optional registry hostname to pre-warm HTTP/2 connection pool on startup")
		proxyListen         = flag.String("proxy-listen", ":8080", "Listen address for --mode=range-proxy")
		proxyCacheMiB       = flag.Int64("proxy-cache-mib", 2048, "In-memory LRU size (MiB) for --mode=range-proxy")
		proxyAllowedHosts   = flag.String("proxy-allowed-hosts", "", "Comma-separated allowlist of upstream registry hostnames for --mode=range-proxy (required)")
		proxyAuthTokenFile  = flag.String("proxy-auth-token-file", "", "Optional path to shared secret file required in X-Proxy-Auth for --mode=range-proxy")
		proxyTLSCertFile    = flag.String("proxy-tls-cert", "", "Optional TLS certificate file for --mode=range-proxy")
		proxyTLSKeyFile     = flag.String("proxy-tls-key", "", "Optional TLS private key file for --mode=range-proxy")
	)
	flag.Parse()

	if *mode == "range-proxy" {
		allowed := splitCSV(*proxyAllowedHosts)
		if len(allowed) == 0 {
			slog.Error("--proxy-allowed-hosts is required in --mode=range-proxy")
			os.Exit(1)
		}
		if err := validateRangeProxyTLS(*proxyTLSCertFile, *proxyTLSKeyFile); err != nil {
			slog.Error("invalid range-proxy TLS configuration", slog.Any("err", err))
			os.Exit(1)
		}
		tok, err := readTrimmedFile(*proxyAuthTokenFile)
		if err != nil {
			slog.Error("failed to read --proxy-auth-token-file", slog.Any("err", err))
			os.Exit(1)
		}
		runRangeProxy(*proxyListen, *proxyCacheMiB, *maxMemoryMiB, strings.TrimSpace(*warmupRegistry), allowed, tok, *allowAmbientGCEAuth, *proxyTLSCertFile, *proxyTLSKeyFile)
		return
	}

	maxBootDiskBytes, verifiedAccessTTL, err := validateBootCacheFlags(*bootDiskCacheMiB, *accessVerifyTTL)
	if err != nil {
		slog.Error("invalid boot cache configuration", slog.Any("err", err))
		os.Exit(1)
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
	for _, u := range splitCSV(*blobMirror) {
		if u = strings.TrimRight(u, "/"); u != "" {
			mirrorURLs = append(mirrorURLs, u)
		}
	}
	mirrorHeadless := strings.TrimSpace(*blobMirrorHeadless)
	mirrorHosts := splitCSV(*blobMirrorHosts)
	if (len(mirrorURLs) > 0 || mirrorHeadless != "") && len(mirrorHosts) == 0 {
		slog.Error("--blob-mirror-hosts is required whenever --blob-mirror or --blob-mirror-headless is configured")
		os.Exit(1)
	}
	mirrorAuthTok, err := readTrimmedFile(*blobMirrorAuthFile)
	if err != nil {
		slog.Error("failed to read --blob-mirror-auth-token-file", slog.Any("err", err))
		os.Exit(1)
	}

	containerMemLimit := *maxMemoryMiB << 20
	if containerMemLimit <= 0 {
		containerMemLimit = detectCgroupMemoryLimit()
	}
	effChunkBytes, effWindowBytes, softMemLimit := computeMemoryBudget(
		containerMemLimit,
		*chunkCacheMiB<<20,
		*windowCacheMiB<<20,
		*maxCacheBytes,
	)
	if softMemLimit > 0 && os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(softMemLimit)
	}

	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:     effChunkBytes,
		WindowCacheBytes:    effWindowBytes,
		MaxCacheBytes:       *maxCacheBytes,
		WindowSizeBytes:     uint64(*windowSizeKiB) << 10,
		BlobMirrorURLs:      mirrorURLs,
		BlobMirrorHeadless:  mirrorHeadless,
		BlobMirrorScheme:    strings.TrimSpace(*blobMirrorScheme),
		BlobMirrorHosts:     mirrorHosts,
		BlobMirrorAuthToken: mirrorAuthTok,
		AllowAmbientGCEAuth: *allowAmbientGCEAuth,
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
	store.mirrorMu.RLock()
	initialMirrorPeers := len(store.blobMirrorURLs)
	store.mirrorMu.RUnlock()
	slog.Info("mounted lazy Nydus EROFS FUSE", slog.String("mountDir", *mountDir),
		slog.Int64("chunkCacheMiB", effChunkBytes>>20), slog.Int64("windowCacheMiB", effWindowBytes>>20),
		slog.Int64("softMemLimitMiB", softMemLimit>>20), slog.Int64("containerMemLimitMiB", containerMemLimit>>20),
		slog.Int64("windowSizeKiB", *windowSizeKiB), slog.String("blobMirrorHeadless", store.blobMirrorHeadless),
		slog.Int("mirrorPeers", initialMirrorPeers))

	lis, err := net.Listen("unix", *listenSocket)
	if err != nil {
		_ = fuseSrv.Unmount()
		slog.Error("failed to listen on unix socket", slog.String("sock", *listenSocket), slog.Any("err", err))
		os.Exit(1)
	}
	_ = os.Chmod(*listenSocket, 0o660)

	srv := newNydusEROFSServer(store, root, *mountDir, *cacheDir)
	srv.maxBootDiskBytes = maxBootDiskBytes
	srv.accessVerifyTTL = verifiedAccessTTL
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
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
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
				slog.Int64("httpMiB", store.httpBytes.Load()/(1<<20)),
				slog.Int64("chunkCacheMiB", store.chunkCache.Bytes()/(1<<20)),
				slog.Int64("windowCacheMiB", store.windowCache.Bytes()/(1<<20)),
				slog.Int64("metaMiB", srv.TotalMetaBytes()/(1<<20)),
				slog.Uint64("heapAllocMiB", ms.HeapAlloc/(1<<20)),
				slog.Uint64("heapInuseMiB", ms.HeapInuse/(1<<20)))
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	shutdownDone := make(chan error, 1)
	shutdownStarted := make(chan struct{})
	go func() {
		sig := <-sigCh
		close(shutdownStarted)
		slog.Info("draining nydus-erofs plugin", slog.String("signal", sig.String()))
		dctx, cancel := context.WithTimeout(context.Background(), *drainTimeout)
		defer cancel()
		shutdownDone <- shutdownPlugin(dctx, srv, grpcSrv, fuseSrv.Unmount, *listenSocket, *drainCompleteFile)
	}()

	slog.Info("listening for ImageProviderPlugin gRPC", slog.String("sock", *listenSocket))
	serveErr := grpcSrv.Serve(lis)
	select {
	case <-shutdownStarted:
		if err := <-shutdownDone; err != nil {
			slog.Error("graceful shutdown failed", slog.Any("err", err))
			os.Exit(1)
		}
	default:
		if serveErr != nil {
			_ = fuseSrv.Unmount()
			slog.Error("gRPC server exited with error", slog.Any("err", serveErr))
			os.Exit(1)
		}
	}
}

func runRangeProxy(listenAddr string, cacheMiB, maxMemoryMiB int64, warmupHost string, allowedHosts []string, proxyAuthToken string, allowAmbientGCE bool, tlsCert, tlsKey string) {
	containerMemLimit := maxMemoryMiB << 20
	if containerMemLimit <= 0 {
		containerMemLimit = detectCgroupMemoryLimit()
	}
	effProxyCacheBytes, _, softMemLimit := computeMemoryBudget(containerMemLimit, cacheMiB<<20, 0, 0)
	if softMemLimit > 0 && os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(softMemLimit)
	}
	store := newBlobStoreWithOptions(BlobStoreOptions{
		ChunkCacheBytes:     16 << 20,
		WindowCacheBytes:    16 << 20,
		AllowAmbientGCEAuth: allowAmbientGCE,
	})
	if warmupHost != "" {
		go func() {
			wctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			store.Warmup(wctx, warmupHost)
		}()
	}
	proxy := newRangeCacheProxy(store, rangeProxyOptions{
		CacheBytes:     effProxyCacheBytes,
		AllowedHosts:   allowedHosts,
		ProxyAuthToken: proxyAuthToken,
	})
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
	if err := validateRangeProxyTLS(tlsCert, tlsKey); err != nil {
		slog.Error("invalid range-proxy TLS configuration", slog.Any("err", err))
		os.Exit(1)
	}
	var err error
	if tlsCert != "" && tlsKey != "" {
		err = httpSrv.ListenAndServeTLS(tlsCert, tlsKey)
	} else {
		err = httpSrv.ListenAndServe()
	}
	if err != nil && err != http.ErrServerClosed {
		slog.Error("range-proxy exited with error", slog.Any("err", err))
		os.Exit(1)
	}
}
