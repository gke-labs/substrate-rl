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
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	providerName           = "nydus-erofs"
	maxManifestBytes       = 4 << 20
	maxConfigBytes         = 4 << 20
	maxBootFileBytes       = 128 << 20
	maxBootTarBytes        = 256 << 20
	maxNotNydusEntries     = 4096
	maxAccessVerifyEntries = 65536
)

type preparedImage struct {
	cacheKey   string // imageScopeKey(host, repoPath, digestHex)
	digest     string // "sha256:<hex>"
	digestHex  string
	configJSON []byte
	erofsPath  string
	rafs       *RAFSImage
}

type leaseRecord struct {
	imageRef  string
	cacheKey  string
	digestHex string
	form      imageprovider.LayerForm
	explicit  bool
}

type pruneBatch struct {
	startCh  chan struct{}
	done     chan struct{}
	maxBytes int64
	hasCap   bool
	intent   map[string]struct{}
}

type nydusEROFSServer struct {
	imageprovider.UnimplementedImageProviderPluginServer
	store    *BlobStore
	root     *erofsRoot
	mountDir string
	cacheDir string

	draining          atomic.Bool
	bootFetches       atomic.Int64
	bootCacheHits     atomic.Int64
	maxBootDiskBytes  int64
	accessVerifyTTL   time.Duration
	accessVerifyCache *ttlSetCache
	pruneMu           sync.Mutex
	pruneStateMu      sync.Mutex
	pruneRunning      bool
	pruneQueued       *pruneBatch
	prepSF            singleflight.Group

	mu             sync.RWMutex
	byKey          map[string]*preparedImage // cacheKey -> *preparedImage
	notNydus       map[string]struct{}       // cacheKey -> known non-Nydus OCI image
	leases         map[string]leaseRecord    // leaseID -> leaseRecord
	digestRefCount map[string]int            // cacheKey -> active lease count
	inFlightPrep   map[string]int            // cacheKey -> active PrepareImage pins before lease registration
	inFlightDisk   map[string]int            // cacheKey -> active loadOrFetch disk reads/writes
	deferredEvict  map[string]struct{}       // cacheKey -> disk eviction/prune deferred while key was active
	leaseChangeCh  chan struct{}             // closed & recreated whenever leases change
}

func newNydusEROFSServer(store *BlobStore, root *erofsRoot, mountDir, cacheDir string) *nydusEROFSServer {
	srv := &nydusEROFSServer{
		store:             store,
		root:              root,
		mountDir:          mountDir,
		cacheDir:          cacheDir,
		accessVerifyCache: newTTLSetCache(maxAccessVerifyEntries),
		byKey:             make(map[string]*preparedImage),
		notNydus:          make(map[string]struct{}),
		leases:            make(map[string]leaseRecord),
		digestRefCount:    make(map[string]int),
		inFlightPrep:      make(map[string]int),
		inFlightDisk:      make(map[string]int),
		deferredEvict:     make(map[string]struct{}),
		leaseChangeCh:     make(chan struct{}),
	}
	if store != nil && store.auth != nil {
		store.auth.SetOnAuthRejected(func(verifyKey string) {
			if srv.accessVerifyCache != nil {
				srv.accessVerifyCache.Delete(verifyKey)
			}
		})
	}
	cleanTempBootFiles(cacheDir)
	return srv
}

// cleanTempBootFiles removes leftover temporary staging files from previous
// crashed runs before the server begins accepting requests.
func cleanTempBootFiles(cacheDir string) {
	if cacheDir == "" {
		return
	}
	bootsDir := filepath.Join(cacheDir, "boots")
	entries, err := os.ReadDir(bootsDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".tmp") {
			continue
		}
		if strings.HasPrefix(name, ".boot-") || strings.HasPrefix(name, ".cfg-") || strings.HasPrefix(name, ".sha256-") {
			_ = os.Remove(filepath.Join(bootsDir, name))
		}
	}
}

func (s *nydusEROFSServer) TotalMetaBytes() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var total int64
	for _, p := range s.byKey {
		if p != nil && p.rafs != nil {
			total += p.rafs.MetaBytes + int64(len(p.configJSON))
		}
	}
	return total
}

func (s *nydusEROFSServer) pinDigest(cacheKey string) func() {
	if cacheKey == "" {
		return func() {}
	}
	s.mu.Lock()
	s.inFlightPrep[cacheKey]++
	s.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			var evictedRAFS *RAFSImage
			var evictedKey string
			var cleanupKey string
			s.mu.Lock()
			s.inFlightPrep[cacheKey]--
			if s.inFlightPrep[cacheKey] <= 0 {
				delete(s.inFlightPrep, cacheKey)
				if s.digestRefCount[cacheKey] <= 0 {
					if _, has := s.byKey[cacheKey]; has {
						evictedKey = cacheKey
						evictedRAFS = s.evictDigestLocked(cacheKey)
					} else if !s.isKeyActiveLocked(cacheKey) {
						if _, deferred := s.deferredEvict[cacheKey]; deferred {
							delete(s.deferredEvict, cacheKey)
							cleanupKey = cacheKey
						}
					}
				}
			}
			s.mu.Unlock()
			if evictedRAFS != nil {
				_ = evictedRAFS.Close()
			}
			if evictedKey != "" {
				s.onBootKeyEvicted(evictedKey)
			} else if cleanupKey != "" {
				s.cleanupInactiveBootKey(cleanupKey)
			}
		})
	}
}

func (s *nydusEROFSServer) pinDiskWrite(cacheKey string) func() {
	if cacheKey == "" {
		return func() {}
	}
	s.mu.Lock()
	s.inFlightDisk[cacheKey]++
	s.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			var cleanupKey string
			s.mu.Lock()
			s.inFlightDisk[cacheKey]--
			if s.inFlightDisk[cacheKey] <= 0 {
				delete(s.inFlightDisk, cacheKey)
				if !s.isKeyActiveLocked(cacheKey) {
					if _, deferred := s.deferredEvict[cacheKey]; deferred {
						delete(s.deferredEvict, cacheKey)
						cleanupKey = cacheKey
					}
				}
			}
			s.mu.Unlock()
			if cleanupKey != "" {
				s.cleanupInactiveBootKey(cleanupKey)
			}
		})
	}
}

func (s *nydusEROFSServer) evictIfUnused(cacheKey string) {
	if cacheKey == "" {
		return
	}
	var evictedRAFS *RAFSImage
	var evictedKey string
	s.mu.Lock()
	if s.digestRefCount[cacheKey] <= 0 && s.inFlightPrep[cacheKey] <= 0 {
		if _, has := s.byKey[cacheKey]; has {
			evictedKey = cacheKey
			evictedRAFS = s.evictDigestLocked(cacheKey)
		}
	}
	s.mu.Unlock()
	if evictedRAFS != nil {
		_ = evictedRAFS.Close()
	}
	if evictedKey != "" {
		s.onBootKeyEvicted(evictedKey)
	}
}

func (s *nydusEROFSServer) recordNotNydusLocked(digestHex string) {
	if digestHex == "" {
		return
	}
	if len(s.notNydus) >= maxNotNydusEntries {
		clear(s.notNydus)
	}
	s.notNydus[digestHex] = struct{}{}
}

func (s *nydusEROFSServer) notifyLeaseChangeLocked() {
	close(s.leaseChangeCh)
	s.leaseChangeCh = make(chan struct{})
}

// WaitForNoLeases blocks until all active leases have been released or ctx is canceled.
func (s *nydusEROFSServer) WaitForNoLeases(ctx context.Context) error {
	for {
		s.mu.RLock()
		n := len(s.leases)
		ch := s.leaseChangeCh
		s.mu.RUnlock()
		if n == 0 {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *nydusEROFSServer) CanProvide(_ context.Context, req *imageprovider.CanProvideRequest) (*imageprovider.CanProvideResponse, error) {
	state := imageprovider.PluginState_PLUGIN_STATE_SERVING
	if s.draining.Load() {
		state = imageprovider.PluginState_PLUGIN_STATE_DRAINING
	}
	ok := req.GetForm() == imageprovider.LayerForm_LAYER_FORM_EROFS && !s.draining.Load()
	return &imageprovider.CanProvideResponse{
		CanProvide:   ok,
		ProviderName: providerName,
		State:        state,
	}, nil
}

// parseImageRef splits "host/repo/path@sha256:<64-hex>" or "host/repo/path:tag".
func parseImageRef(ref string) (host, repoPath, reference, digestHex string, err error) {
	if ref == "" {
		return "", "", "", "", errors.New("empty image reference")
	}
	slash := strings.IndexByte(ref, '/')
	if slash <= 0 {
		return "", "", "", "", fmt.Errorf("image ref %q missing registry host", ref)
	}
	host, err = parseStrictUpstreamHost(ref[:slash])
	if err != nil {
		return "", "", "", "", fmt.Errorf("image ref %q: %w", ref, err)
	}
	rest := ref[slash+1:]
	if at := strings.IndexByte(rest, '@'); at >= 0 {
		repoPath = rest[:at]
		// Strip optional ":tag" before "@sha256:..." (e.g. repo:tag@sha256:...).
		if colon := strings.LastIndexByte(repoPath, ':'); colon >= 0 {
			repoPath = repoPath[:colon]
		}
		if !isValidRepoPath(repoPath) {
			return "", "", "", "", fmt.Errorf("image ref %q has invalid repo path %q", ref, repoPath)
		}
		reference = rest[at+1:]
		hexPart, ok := parseSHA256Digest(reference)
		if !ok {
			return "", "", "", "", fmt.Errorf("image ref %q has invalid sha256 digest %q", ref, reference)
		}
		return host, repoPath, reference, hexPart, nil
	}
	if colon := strings.LastIndexByte(rest, ':'); colon >= 0 {
		repoPath = rest[:colon]
		reference = rest[colon+1:]
		if !isValidRepoPath(repoPath) || reference == "" || strings.ContainsAny(reference, "/?#@\\ \t\r\n") {
			return "", "", "", "", fmt.Errorf("image ref %q has invalid repo or tag", ref)
		}
		return host, repoPath, reference, "", nil
	}
	if !isValidRepoPath(rest) {
		return "", "", "", "", fmt.Errorf("image ref %q has invalid repo path %q", ref, rest)
	}
	return host, rest, "latest", "", nil
}

type ociManifest struct {
	Config struct {
		Digest string `json:"digest"`
	} `json:"config"`
	Layers []struct {
		MediaType   string            `json:"mediaType"`
		Digest      string            `json:"digest"`
		Size        int64             `json:"size"`
		Annotations map[string]string `json:"annotations"`
	} `json:"layers"`
}

var errNotNydusImage = errors.New("image does not carry a Nydus RAFS v6 bootstrap layer")

const manifestAcceptHeader = "application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

func (s *nydusEROFSServer) accessVerifyKey(host, repoPath, reference, explicitAuth string) string {
	sum := sha256.Sum256([]byte(host + "\x00" + repoPath + "\x00" + reference + "\x00" + explicitAuth))
	return hex.EncodeToString(sum[:])
}

func (s *nydusEROFSServer) recordAccessVerified(host, repoPath, reference, explicitAuth string) {
	if s.accessVerifyTTL <= 0 || s.accessVerifyCache == nil {
		return
	}
	s.accessVerifyCache.Add(s.accessVerifyKey(host, repoPath, reference, explicitAuth), s.accessVerifyTTL)
}

func (s *nydusEROFSServer) deleteAccessVerified(host, repoPath, reference, explicitAuth string) {
	if s.accessVerifyCache == nil {
		return
	}
	s.accessVerifyCache.Delete(s.accessVerifyKey(host, repoPath, reference, explicitAuth))
}

// verifyManifestAccess checks caller authorization against upstream using a
// manifest HEAD request with only the caller's own credentials (or ambient GCE
// when explicitly opted-in, never another lease's stored credentials).
// When accessVerifyTTL > 0, successful verifications are cached strictly per
// sha256(host, repoPath, reference, explicitAuth) for up to accessVerifyTTL.
// It returns fromCache=true when authorization was satisfied from the TTL cache
// without contacting upstream.
func (s *nydusEROFSServer) verifyManifestAccess(ctx context.Context, imageRef, host, repoPath, reference, explicitAuth string) (bool, error) {
	if s.accessVerifyTTL > 0 && s.accessVerifyCache != nil {
		if s.accessVerifyCache.Has(s.accessVerifyKey(host, repoPath, reference, explicitAuth)) {
			return true, nil
		}
	}
	mURL := fmt.Sprintf("%s://%s/v2/%s/manifests/%s", s.store.upstreamScheme, host, repoPath, reference)
	resp, err := s.store.doAuthHeadRequestWithAuth(ctx, host, mURL, explicitAuth, map[string]string{
		"Accept": manifestAcceptHeader,
	})
	if err != nil {
		return false, fmt.Errorf("verifying manifest access for %s: %w", imageRef, err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		s.recordAccessVerified(host, repoPath, reference, explicitAuth)
		return false, nil
	case http.StatusUnauthorized:
		s.deleteAccessVerified(host, repoPath, reference, explicitAuth)
		return false, status.Errorf(codes.Unauthenticated, "manifest HEAD %s unauthorized: status %d", imageRef, resp.StatusCode)
	case http.StatusForbidden:
		s.deleteAccessVerified(host, repoPath, reference, explicitAuth)
		return false, status.Errorf(codes.PermissionDenied, "manifest HEAD %s forbidden: status %d", imageRef, resp.StatusCode)
	default:
		return false, fmt.Errorf("manifest HEAD %s: status %d", imageRef, resp.StatusCode)
	}
}

type prepResult struct {
	prep      *preparedImage
	fromCache bool
}

func (s *nydusEROFSServer) ensurePrepared(ctx context.Context, imageRef string, explicitAuth string) (*preparedImage, string, bool, string, func(), error) {
	host, repoPath, reference, digestHex, err := parseImageRef(imageRef)
	if err != nil {
		return nil, "", false, "", nil, status.Errorf(codes.InvalidArgument, "%v", err)
	}
	cacheKey := ""
	if digestHex != "" {
		cacheKey = imageScopeKey(host, repoPath, digestHex)
	}

	// Pin scoped keys up front so concurrent ReleaseImage/ReconcileImages
	// cannot evict a cached or newly prepared entry before lease registration.
	unpin := func() {}
	if cacheKey != "" {
		unpin = s.pinDigest(cacheKey)
	}
	keepPin := false
	defer func() {
		if !keepPin {
			unpin()
		}
	}()

	if cacheKey != "" {
		s.mu.RLock()
		p, ok := s.byKey[cacheKey]
		_, nope := s.notNydus[cacheKey]
		s.mu.RUnlock()
		if ok {
			fromCache, verr := s.verifyManifestAccess(ctx, imageRef, host, repoPath, reference, explicitAuth)
			if verr != nil {
				return nil, "", false, "", nil, verr
			}
			keepPin = true
			return p, host, fromCache, s.accessVerifyKey(host, repoPath, p.digest, explicitAuth), unpin, nil
		}
		if nope {
			if _, verr := s.verifyManifestAccess(ctx, imageRef, host, repoPath, reference, explicitAuth); verr != nil {
				return nil, "", false, "", nil, verr
			}
			return nil, "", false, "", nil, status.Errorf(codes.FailedPrecondition, "%v", errNotNydusImage)
		}
	}

	sfKey := imageRef
	if cacheKey != "" {
		sfKey = cacheKey
	}
	sfKey += "|" + hashAuthHeader(explicitAuth)

	ch := s.prepSF.DoChan(sfKey, func() (any, error) {
		if cacheKey != "" {
			s.mu.RLock()
			p, ok := s.byKey[cacheKey]
			_, nope := s.notNydus[cacheKey]
			s.mu.RUnlock()
			if ok {
				fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
				fromCache, verr := s.verifyManifestAccess(fctx, imageRef, host, repoPath, reference, explicitAuth)
				cancel()
				if verr != nil {
					return nil, verr
				}
				return prepResult{prep: p, fromCache: fromCache}, nil
			}
			if nope {
				fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
				_, verr := s.verifyManifestAccess(fctx, imageRef, host, repoPath, reference, explicitAuth)
				cancel()
				if verr != nil {
					return nil, verr
				}
				return nil, status.Errorf(codes.FailedPrecondition, "%v", errNotNydusImage)
			}
		}
		// Detach from the first caller's RPC cancellation so one canceled
		// caller cannot poison concurrent waiters sharing this singleflight.
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer cancel()
		p, fromCache, lerr := s.loadOrFetch(fetchCtx, imageRef, host, repoPath, reference, digestHex, explicitAuth)
		if errors.Is(lerr, errNotNydusImage) && cacheKey != "" {
			s.mu.Lock()
			s.recordNotNydusLocked(cacheKey)
			s.mu.Unlock()
		}
		if lerr != nil {
			return nil, lerr
		}
		return prepResult{prep: p, fromCache: fromCache}, nil
	})
	var res singleflight.Result
	select {
	case res = <-ch:
	case <-ctx.Done():
		// If our detached loadOrFetch finishes after we unpin with no remaining
		// active leases or in-flight callers, evict it so it does not linger.
		go func() {
			if r := <-ch; r.Err == nil {
				if pr, ok := r.Val.(prepResult); ok && pr.prep != nil {
					s.evictIfUnused(pr.prep.cacheKey)
				}
			}
		}()
		return nil, "", false, "", nil, status.FromContextError(ctx.Err()).Err()
	}
	if res.Err != nil {
		if errors.Is(res.Err, errNotNydusImage) {
			return nil, "", false, "", nil, status.Errorf(codes.FailedPrecondition, "%v", res.Err)
		}
		return nil, "", false, "", nil, res.Err
	}
	pr := res.Val.(prepResult)
	p := pr.prep
	if cacheKey == "" {
		unpin = s.pinDigest(p.cacheKey)
	}
	keepPin = true
	return p, host, pr.fromCache, s.accessVerifyKey(host, repoPath, p.digest, explicitAuth), unpin, nil
}

func (s *nydusEROFSServer) loadOrFetch(ctx context.Context, imageRef, host, repoPath, reference, digestHex, explicitAuth string) (*preparedImage, bool, error) {
	bootsDir := filepath.Join(s.cacheDir, "boots")
	if err := os.MkdirAll(bootsDir, 0o755); err != nil {
		return nil, false, err
	}

	var unpinDisk func()
	defer func() {
		if unpinDisk != nil {
			unpinDisk()
		}
	}()

	// Fast path: already cached on disk from a previous run for this (host, repoPath, digest).
	// Verify caller access (via upstream manifest HEAD, or TTL cache when enabled) before serving cached files.
	if digestHex != "" {
		cacheKey := imageScopeKey(host, repoPath, digestHex)
		unpinDisk = s.pinDiskWrite(cacheKey)
		bootPath := filepath.Join(bootsDir, cacheKey+".boot")
		cfgPath := filepath.Join(bootsDir, cacheKey+".config.json")
		if _, err := os.Stat(cfgPath); err == nil {
			if _, err := os.Stat(bootPath); err == nil {
				fromCache, verr := s.verifyManifestAccess(ctx, imageRef, host, repoPath, reference, explicitAuth)
				if verr != nil {
					return nil, false, verr
				}
				if cfgBytes, ok := verifyBootDiskCache(bootsDir, cacheKey); ok {
					rafs, perr := ParseRAFSv6Boot(bootPath, digestHex, imageRef, host, repoPath)
					if perr == nil {
						s.touchBootCacheFiles(cacheKey)
						s.bootCacheHits.Add(1)
						return s.registerPrepared(cacheKey, digestHex, cfgBytes, rafs), fromCache, nil
					}
				}
				// Remove corrupt/unverified cached files only if no other active writer/holder
				// exists for cacheKey, so the fallback download re-fetches cleanly without
				// deleting files out from under a concurrent prepare.
				s.removeBootCacheFilesIfSoleDiskPin(cacheKey)
			}
		}
	}

	// 1. Fetch OCI manifest.
	mURL := fmt.Sprintf("%s://%s/v2/%s/manifests/%s", s.store.upstreamScheme, host, repoPath, reference)
	resp, err := s.store.doAuthRequestWithAuth(ctx, host, mURL, explicitAuth, map[string]string{
		"Accept": manifestAcceptHeader,
	})
	if err != nil {
		return nil, false, fmt.Errorf("fetching manifest for %s: %w", imageRef, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		s.deleteAccessVerified(host, repoPath, reference, explicitAuth)
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, false, status.Errorf(codes.Unauthenticated, "manifest GET %s: status %d: %s", imageRef, resp.StatusCode, string(body))
	}
	if resp.StatusCode == http.StatusForbidden {
		s.deleteAccessVerified(host, repoPath, reference, explicitAuth)
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, false, status.Errorf(codes.PermissionDenied, "manifest GET %s: status %d: %s", imageRef, resp.StatusCode, string(body))
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, false, fmt.Errorf("manifest GET %s: status %d: %s", imageRef, resp.StatusCode, string(body))
	}
	mBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
	if err != nil {
		return nil, false, fmt.Errorf("reading manifest body for %s: %w", imageRef, err)
	}
	if len(mBytes) > maxManifestBytes {
		return nil, false, fmt.Errorf("manifest body for %s exceeded %d bytes", imageRef, maxManifestBytes)
	}

	mSum := sha256.Sum256(mBytes)
	computedHex := hex.EncodeToString(mSum[:])
	if digestHex != "" {
		if computedHex != digestHex {
			return nil, false, fmt.Errorf("manifest digest mismatch for %s: got sha256:%s want sha256:%s", imageRef, computedHex, digestHex)
		}
		s.recordAccessVerified(host, repoPath, reference, explicitAuth)
	} else {
		if dHdr := strings.TrimSpace(resp.Header.Get("Docker-Content-Digest")); dHdr != "" {
			hdrHex, ok := parseSHA256Digest(dHdr)
			if !ok {
				return nil, false, fmt.Errorf("invalid Docker-Content-Digest %q for %s", dHdr, imageRef)
			}
			if hdrHex != computedHex {
				return nil, false, fmt.Errorf("Docker-Content-Digest mismatch for %s: header %s != body sha256:%s", imageRef, dHdr, computedHex)
			}
		}
		digestHex = computedHex
	}

	cacheKey := imageScopeKey(host, repoPath, digestHex)
	if unpinDisk == nil {
		unpinDisk = s.pinDiskWrite(cacheKey)
	}

	// Re-check s.byKey after resolving a tag to its manifest digest.
	s.mu.RLock()
	if existing, ok := s.byKey[cacheKey]; ok {
		s.mu.RUnlock()
		return existing, false, nil
	}
	s.mu.RUnlock()

	// Check disk boot cache after tag->digest resolution (manifest GET already verified caller access).
	{
		bootPath := filepath.Join(bootsDir, cacheKey+".boot")
		cfgPath := filepath.Join(bootsDir, cacheKey+".config.json")
		if _, err := os.Stat(cfgPath); err == nil {
			if _, err := os.Stat(bootPath); err == nil {
				if cfgBytes, ok := verifyBootDiskCache(bootsDir, cacheKey); ok {
					if rafs, perr := ParseRAFSv6Boot(bootPath, digestHex, imageRef, host, repoPath); perr == nil {
						s.touchBootCacheFiles(cacheKey)
						s.bootCacheHits.Add(1)
						return s.registerPrepared(cacheKey, digestHex, cfgBytes, rafs), false, nil
					}
				}
				s.removeBootCacheFilesIfSoleDiskPin(cacheKey)
			}
		}
	}
	s.bootFetches.Add(1)

	var mf ociManifest
	if err := json.Unmarshal(mBytes, &mf); err != nil {
		return nil, false, fmt.Errorf("decoding manifest for %s: %w", imageRef, err)
	}

	var bsDigest string
	for _, l := range mf.Layers {
		if l.Annotations["containerd.io/snapshot/nydus-bootstrap"] == "true" {
			bsDigest = l.Digest
			break
		}
	}
	if bsDigest == "" {
		return nil, false, errNotNydusImage
	}

	cfgHex, ok := parseSHA256Digest(mf.Config.Digest)
	if !ok {
		return nil, false, fmt.Errorf("invalid config digest %q for %s", mf.Config.Digest, imageRef)
	}
	bsHex, ok := parseSHA256Digest(bsDigest)
	if !ok {
		return nil, false, fmt.Errorf("invalid bootstrap digest %q for %s", bsDigest, imageRef)
	}

	// 2. Fetch config JSON and nydus-bootstrap tar.gz concurrently.
	var (
		cfgBytes       []byte
		bootPath       = filepath.Join(bootsDir, cacheKey+".boot")
		cfgPath        = filepath.Join(bootsDir, cacheKey+".config.json")
		bootFileSHA256 string
		wg             sync.WaitGroup
		cfgErr         error
		bootErr        error
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		cURL := fmt.Sprintf("%s://%s/v2/%s/blobs/%s", s.store.upstreamScheme, host, repoPath, mf.Config.Digest)
		r, err := s.store.doAuthRequestWithAuth(ctx, host, cURL, explicitAuth, nil)
		if err != nil {
			cfgErr = fmt.Errorf("fetching config %s: %w", mf.Config.Digest, err)
			return
		}
		defer r.Body.Close()
		if r.StatusCode != http.StatusOK {
			cfgErr = fmt.Errorf("config GET %s: status %d", mf.Config.Digest, r.StatusCode)
			return
		}
		rawCfg, err := io.ReadAll(io.LimitReader(r.Body, maxConfigBytes+1))
		if err != nil {
			cfgErr = err
			return
		}
		if len(rawCfg) > maxConfigBytes {
			cfgErr = fmt.Errorf("config blob %s exceeded %d bytes", mf.Config.Digest, maxConfigBytes)
			return
		}
		cSum := sha256.Sum256(rawCfg)
		if hex.EncodeToString(cSum[:]) != cfgHex {
			cfgErr = fmt.Errorf("config digest mismatch: got sha256:%s want %s", hex.EncodeToString(cSum[:]), mf.Config.Digest)
			return
		}
		// Extract the inner OCI Image.Config object (ConfigJson expects v1.Config).
		var outer struct {
			Config json.RawMessage `json:"config"`
		}
		if err := json.Unmarshal(rawCfg, &outer); err != nil || len(outer.Config) == 0 {
			cfgBytes = rawCfg
		} else {
			cfgBytes = outer.Config
		}
		_ = writeFileAtomic(cfgPath, cfgBytes)
	}()

	go func() {
		defer wg.Done()
		bURL := fmt.Sprintf("%s://%s/v2/%s/blobs/%s", s.store.upstreamScheme, host, repoPath, bsDigest)
		r, err := s.store.doAuthRequestWithAuth(ctx, host, bURL, explicitAuth, nil)
		if err != nil {
			bootErr = fmt.Errorf("fetching nydus-bootstrap %s: %w", bsDigest, err)
			return
		}
		defer r.Body.Close()
		if r.StatusCode != http.StatusOK {
			bootErr = fmt.Errorf("nydus-bootstrap GET %s: status %d", bsDigest, r.StatusCode)
			return
		}
		bootFileSHA256, bootErr = extractVerifiedBootToFile(r.Body, bsHex, bootPath)
	}()
	wg.Wait()

	if cfgErr != nil || bootErr != nil {
		// Arm deferred eviction so unpinDisk cleans up any partial .boot or
		// .config.json file when no other active holder exists for cacheKey.
		s.mu.Lock()
		s.deferredEvict[cacheKey] = struct{}{}
		s.mu.Unlock()
		if cfgErr != nil {
			return nil, false, cfgErr
		}
		return nil, false, bootErr
	}

	rafs, err := ParseRAFSv6Boot(bootPath, digestHex, imageRef, host, repoPath)
	if err != nil {
		s.mu.Lock()
		if s.digestRefCount[cacheKey] <= 0 && s.inFlightDisk[cacheKey] <= 1 {
			if _, inMem := s.byKey[cacheKey]; !inMem {
				s.removeBootCacheFiles(cacheKey)
			}
		}
		s.deferredEvict[cacheKey] = struct{}{}
		s.mu.Unlock()
		return nil, false, err
	}
	_ = writeBootChecksums(bootsDir, cacheKey, bootFileSHA256, cfgBytes)
	return s.registerPrepared(cacheKey, digestHex, cfgBytes, rafs), false, nil
}

func (s *nydusEROFSServer) registerPrepared(cacheKey, digestHex string, cfgBytes []byte, rafs *RAFSImage) *preparedImage {
	s.mu.Lock()
	if existing, ok := s.byKey[cacheKey]; ok {
		s.mu.Unlock()
		_ = rafs.Close()
		return existing
	}
	fname := s.root.Register(rafs)
	p := &preparedImage{
		cacheKey:   cacheKey,
		digest:     "sha256:" + digestHex,
		digestHex:  digestHex,
		configJSON: cfgBytes,
		erofsPath:  filepath.Join(s.mountDir, fname),
		rafs:       rafs,
	}
	s.byKey[cacheKey] = p
	delete(s.deferredEvict, cacheKey)
	s.mu.Unlock()
	return p
}

type bootDiskChecksums struct {
	BootSHA256   string `json:"boot_sha256"`
	ConfigSHA256 string `json:"config_sha256"`
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeBootChecksums(bootsDir, cacheKey, bootSHA256 string, cfgBytes []byte) error {
	if !isHex64(bootSHA256) || len(cfgBytes) == 0 {
		return errors.New("invalid boot checksum inputs")
	}
	cfgSum := sha256.Sum256(cfgBytes)
	raw, err := json.Marshal(bootDiskChecksums{
		BootSHA256:   bootSHA256,
		ConfigSHA256: hex.EncodeToString(cfgSum[:]),
	})
	if err != nil {
		return err
	}
	return writeFileAtomicWithPrefix(filepath.Join(bootsDir, cacheKey+".sha256"), ".sha256-*.tmp", raw)
}

func verifyBootDiskCache(bootsDir, cacheKey string) ([]byte, bool) {
	sumBytes, err := os.ReadFile(filepath.Join(bootsDir, cacheKey+".sha256"))
	if err != nil {
		return nil, false
	}
	var want bootDiskChecksums
	if err := json.Unmarshal(sumBytes, &want); err != nil {
		return nil, false
	}
	if !isHex64(want.BootSHA256) || !isHex64(want.ConfigSHA256) {
		return nil, false
	}
	cfgBytes, err := os.ReadFile(filepath.Join(bootsDir, cacheKey+".config.json"))
	if err != nil || len(cfgBytes) == 0 {
		return nil, false
	}
	cfgSum := sha256.Sum256(cfgBytes)
	if hex.EncodeToString(cfgSum[:]) != want.ConfigSHA256 {
		return nil, false
	}
	bootSum, err := sha256File(filepath.Join(bootsDir, cacheKey+".boot"))
	if err != nil || bootSum != want.BootSHA256 {
		return nil, false
	}
	return cfgBytes, true
}

func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

// extractVerifiedBootToFile verifies the SHA-256 of the compressed bootstrap
// tar.gz stream against expectedHex, extracts image.boot with strict size
// bounds, fsyncs it, and atomically renames it into dstPath. It returns the
// SHA-256 hex digest of the extracted image.boot file.
func extractVerifiedBootToFile(r io.Reader, expectedHex, dstPath string) (string, error) {
	h := sha256.New()
	limitedCompressed := io.LimitReader(r, maxBootTarBytes+1)
	var compressedRead int64
	tee := io.TeeReader(limitedCompressed, h)
	counting := &countingReader{r: tee, n: &compressedRead}

	gz, err := gzip.NewReader(counting)
	if err != nil {
		return "", fmt.Errorf("opening bootstrap gzip: %w", err)
	}
	defer gz.Close()

	limitedTar := io.LimitReader(gz, maxBootTarBytes+1)
	tr := tar.NewReader(limitedTar)

	var tmpName string
	cleanupTmp := func() {
		if tmpName != "" {
			_ = os.Remove(tmpName)
			tmpName = ""
		}
	}
	defer cleanupTmp()

	found := false
	var bootFileSHA256 string
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("reading bootstrap tar: %w", err)
		}
		if hdr.Typeflag == tar.TypeReg && (hdr.Name == "image/image.boot" || strings.HasSuffix(hdr.Name, "/image.boot") || hdr.Name == "image.boot") {
			if hdr.Size > maxBootFileBytes {
				return "", fmt.Errorf("bootstrap image.boot size %d exceeds max %d", hdr.Size, maxBootFileBytes)
			}
			tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".boot-*.tmp")
			if err != nil {
				return "", err
			}
			tmpName = tmp.Name()
			bootHash := sha256.New()
			n, err := io.Copy(io.MultiWriter(tmp, bootHash), io.LimitReader(tr, maxBootFileBytes+1))
			if err != nil {
				_ = tmp.Close()
				return "", err
			}
			if n > maxBootFileBytes {
				_ = tmp.Close()
				return "", fmt.Errorf("bootstrap image.boot exceeded max size %d", maxBootFileBytes)
			}
			if err := tmp.Sync(); err != nil {
				_ = tmp.Close()
				return "", err
			}
			if err := tmp.Close(); err != nil {
				return "", err
			}
			if err := os.Chmod(tmpName, 0o644); err != nil {
				return "", err
			}
			bootFileSHA256 = hex.EncodeToString(bootHash.Sum(nil))
			found = true
			break
		}
	}
	if !found {
		return "", errors.New("image/image.boot not found in nydus-bootstrap layer")
	}
	// Drain any remaining bytes of the compressed stream so SHA-256 covers the whole blob.
	if _, err := io.Copy(io.Discard, counting); err != nil {
		return "", fmt.Errorf("draining bootstrap stream: %w", err)
	}
	if compressedRead > maxBootTarBytes {
		return "", fmt.Errorf("bootstrap blob exceeded max size %d", maxBootTarBytes)
	}
	gotHex := hex.EncodeToString(h.Sum(nil))
	if gotHex != expectedHex {
		return "", fmt.Errorf("bootstrap digest mismatch: got sha256:%s want sha256:%s", gotHex, expectedHex)
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		return "", err
	}
	tmpName = ""
	syncDir(filepath.Dir(dstPath))
	return bootFileSHA256, nil
}

type countingReader struct {
	r io.Reader
	n *int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	*c.n += int64(n)
	return n, err
}

func writeFileAtomic(dst string, data []byte) error {
	return writeFileAtomicWithPrefix(dst, ".cfg-*.tmp", data)
}

func writeFileAtomicWithPrefix(dst, pattern string, data []byte) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	syncDir(dir)
	return nil
}

func checkRequiredEROFSDigests(required []string, actual string) error {
	if len(required) == 0 {
		return nil
	}
	if len(required) != 1 || required[0] != actual {
		return status.Errorf(codes.FailedPrecondition, "required_erofs_digests %v does not match prepared EROFS digest %q", required, actual)
	}
	return nil
}

func authRefreshForExplicit(explicit bool) imageprovider.AuthRefresh {
	if explicit {
		return imageprovider.AuthRefresh_AUTH_REFRESH_REQUIRED
	}
	return imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED
}

func (s *nydusEROFSServer) PrepareImage(ctx context.Context, req *imageprovider.PrepareImageRequest) (*imageprovider.PrepareImageResponse, error) {
	if req.GetImageRef() == "" || req.GetLeaseId() == "" {
		return nil, status.Error(codes.InvalidArgument, "image_ref and lease_id are required")
	}
	if req.GetForm() != imageprovider.LayerForm_LAYER_FORM_EROFS {
		return nil, status.Error(codes.Unimplemented, "only LAYER_FORM_EROFS is supported")
	}
	if s.draining.Load() {
		return nil, status.Error(codes.Unavailable, "plugin is draining")
	}

	leaseID := req.GetLeaseId()
	explicitHdr := authHeaderFromProto(req.GetAuth())
	hasExplicit := explicitHdr != ""

	// Check idempotent retry vs conflicting lease_id reuse.
	s.mu.RLock()
	if existing, ok := s.leases[leaseID]; ok {
		if existing.imageRef != req.GetImageRef() || existing.form != req.GetForm() {
			s.mu.RUnlock()
			return nil, status.Errorf(codes.AlreadyExists, "lease %q is already held for %q (form %v)", leaseID, existing.imageRef, existing.form)
		}
		if prep, ok := s.byKey[existing.cacheKey]; ok {
			s.mu.RUnlock()
			if err := checkRequiredEROFSDigests(req.GetRequiredErofsDigests(), prep.digest); err != nil {
				return nil, err
			}
			return &imageprovider.PrepareImageResponse{
				ImageDigest:  prep.digest,
				ConfigJson:   prep.configJSON,
				ProviderName: providerName,
				Layers: &imageprovider.PrepareImageResponse_ErofsLayers{
					ErofsLayers: &imageprovider.ErofsLayers{
						Layers: []*imageprovider.ErofsLayer{
							{
								Path:   prep.erofsPath,
								Digest: prep.digest,
							},
						},
					},
				},
				AuthRefresh: authRefreshForExplicit(existing.explicit),
			}, nil
		}
	}
	s.mu.RUnlock()

	var prep *preparedImage
	var host string
	var authFromCache bool
	var verifyKey string
	const maxPrepareAttempts = 3
	for attempt := 0; attempt < maxPrepareAttempts; attempt++ {
		var unpin func()
		var err error
		prep, host, authFromCache, verifyKey, unpin, err = s.ensurePrepared(ctx, req.GetImageRef(), explicitHdr)
		if err != nil {
			if _, ok := status.FromError(err); ok {
				return nil, err
			}
			slog.Warn("PrepareImage failed", slog.String("image", req.GetImageRef()), slog.Any("err", err))
			return nil, status.Errorf(codes.Internal, "%v", err)
		}
		if err := checkRequiredEROFSDigests(req.GetRequiredErofsDigests(), prep.digest); err != nil {
			unpin()
			return nil, err
		}

		s.mu.Lock()
		if s.byKey[prep.cacheKey] != prep {
			s.mu.Unlock()
			unpin()
			if attempt+1 == maxPrepareAttempts {
				return nil, status.Errorf(codes.Aborted, "prepared image %s was evicted before lease registration", prep.digest)
			}
			continue
		}
		if existing, ok := s.leases[leaseID]; ok {
			if existing.imageRef != req.GetImageRef() || existing.form != req.GetForm() || existing.cacheKey != prep.cacheKey {
				s.mu.Unlock()
				unpin()
				return nil, status.Errorf(codes.AlreadyExists, "lease %q is already held for %q (digest sha256:%s, form %v)", leaseID, existing.imageRef, existing.digestHex, existing.form)
			}
		} else {
			s.leases[leaseID] = leaseRecord{
				imageRef:  req.GetImageRef(),
				cacheKey:  prep.cacheKey,
				digestHex: prep.digestHex,
				form:      req.GetForm(),
				explicit:  hasExplicit,
			}
			s.digestRefCount[prep.cacheKey]++
			s.notifyLeaseChangeLocked()
		}
		s.mu.Unlock()
		unpin()
		break
	}

	s.store.auth.SetLeaseAuthVerified(leaseID, prep.cacheKey, host, req.GetAuth(), !authFromCache, verifyKey)

	return &imageprovider.PrepareImageResponse{
		ImageDigest:  prep.digest,
		ConfigJson:   prep.configJSON,
		ProviderName: providerName,
		Layers: &imageprovider.PrepareImageResponse_ErofsLayers{
			ErofsLayers: &imageprovider.ErofsLayers{
				Layers: []*imageprovider.ErofsLayer{
					{
						Path:   prep.erofsPath,
						Digest: prep.digest,
					},
				},
			},
		},
		AuthRefresh: authRefreshForExplicit(hasExplicit),
	}, nil
}

func (s *nydusEROFSServer) removeBootCacheFiles(cacheKey string) {
	bootsDir := filepath.Join(s.cacheDir, "boots")
	_ = os.Remove(filepath.Join(bootsDir, cacheKey+".boot"))
	_ = os.Remove(filepath.Join(bootsDir, cacheKey+".config.json"))
	_ = os.Remove(filepath.Join(bootsDir, cacheKey+".sha256"))
}

// removeBootCacheFilesIfSoleDiskPin removes cached disk files for cacheKey only
// when the caller is the sole active disk holder (no active leases, no in-memory
// entry, and at most this caller's own inFlightDisk pin).
func (s *nydusEROFSServer) removeBootCacheFilesIfSoleDiskPin(cacheKey string) {
	s.mu.Lock()
	if s.digestRefCount[cacheKey] <= 0 && s.inFlightDisk[cacheKey] <= 1 {
		if _, inMem := s.byKey[cacheKey]; !inMem {
			s.removeBootCacheFiles(cacheKey)
		}
	}
	s.mu.Unlock()
}

// evictVictimIfInactive re-checks that cacheKey is still inactive under s.mu
// before removing its disk files. If cacheKey became active since the directory
// scan, it arms deferredEvict[cacheKey] so the final unpin retries cleanup and
// returns false.
func (s *nydusEROFSServer) evictVictimIfInactive(cacheKey string) bool {
	s.mu.Lock()
	if s.isKeyActiveLocked(cacheKey) {
		s.deferredEvict[cacheKey] = struct{}{}
		s.mu.Unlock()
		return false
	}
	delete(s.deferredEvict, cacheKey)
	s.removeBootCacheFiles(cacheKey)
	s.mu.Unlock()
	return true
}

func (s *nydusEROFSServer) touchBootCacheFiles(cacheKey string) {
	bootsDir := filepath.Join(s.cacheDir, "boots")
	now := time.Now()
	_ = os.Chtimes(filepath.Join(bootsDir, cacheKey+".boot"), now, now)
	_ = os.Chtimes(filepath.Join(bootsDir, cacheKey+".config.json"), now, now)
	_ = os.Chtimes(filepath.Join(bootsDir, cacheKey+".sha256"), now, now)
}

func (s *nydusEROFSServer) isKeyActiveLocked(cacheKey string) bool {
	if s.digestRefCount[cacheKey] > 0 || s.inFlightPrep[cacheKey] > 0 || s.inFlightDisk[cacheKey] > 0 {
		return true
	}
	_, inMem := s.byKey[cacheKey]
	return inMem
}

// onBootKeyEvicted handles disk cleanup/pruning after evictedKey has been
// removed from s.byKey. When maxBootDiskBytes <= 0 it removes only evictedKey
// after re-checking inactivity, avoiding a full bootsDir scan. When
// maxBootDiskBytes > 0 it refreshes evictedKey's mtime so hot recently-released
// images are retained ahead of older idle ones, then prunes unleased disk files.
func (s *nydusEROFSServer) onBootKeyEvicted(evictedKey string) {
	if evictedKey == "" {
		return
	}
	if s.maxBootDiskBytes <= 0 {
		s.pruneMu.Lock()
		s.mu.Lock()
		if s.isKeyActiveLocked(evictedKey) {
			s.deferredEvict[evictedKey] = struct{}{}
		} else {
			delete(s.deferredEvict, evictedKey)
			s.removeBootCacheFiles(evictedKey)
		}
		s.mu.Unlock()
		s.pruneMu.Unlock()
		return
	}
	s.mu.Lock()
	if s.isKeyActiveLocked(evictedKey) {
		s.deferredEvict[evictedKey] = struct{}{}
	} else {
		delete(s.deferredEvict, evictedKey)
		s.touchBootCacheFiles(evictedKey)
	}
	s.mu.Unlock()
	s.pruneBootCacheDiskWithIntent(s.maxBootDiskBytes, []string{evictedKey})
}

// cleanupInactiveBootKey retries deferred disk eviction/pruning when the final
// in-flight disk or prepare pin for cacheKey drops with no remaining active
// holders (no lease, no s.byKey entry, no pins). Unlike onBootKeyEvicted, it
// does not refresh mtime so failed or unrelated reads never promote disk LRU.
func (s *nydusEROFSServer) cleanupInactiveBootKey(cacheKey string) {
	if cacheKey == "" {
		return
	}
	if s.maxBootDiskBytes <= 0 {
		s.pruneMu.Lock()
		s.mu.Lock()
		if s.isKeyActiveLocked(cacheKey) {
			s.deferredEvict[cacheKey] = struct{}{}
		} else {
			delete(s.deferredEvict, cacheKey)
			s.removeBootCacheFiles(cacheKey)
		}
		s.mu.Unlock()
		s.pruneMu.Unlock()
		return
	}
	s.pruneBootCacheDiskWithIntent(s.maxBootDiskBytes, []string{cacheKey})
}

// pruneBootCacheDiskWithIntent coalesces concurrent prune requests so bursts of
// releases or reconciles scan bootsDir at most once per overlapping wave while
// handing leadership to the next queued batch so no single caller can starve
// under steady release traffic.
func (s *nydusEROFSServer) pruneBootCacheDiskWithIntent(maxBytes int64, intentKeys []string) {
	s.pruneStateMu.Lock()
	if !s.pruneRunning {
		s.pruneRunning = true
		s.pruneStateMu.Unlock()
		s.runPrunePassAndHandoff(maxBytes, intentKeys)
		return
	}
	if s.pruneQueued == nil {
		b := &pruneBatch{
			startCh: make(chan struct{}),
			done:    make(chan struct{}),
			intent:  make(map[string]struct{}),
		}
		b.add(maxBytes, intentKeys)
		s.pruneQueued = b
		s.pruneStateMu.Unlock()

		<-b.startCh
		capBytes, batchIntent := b.snapshot()
		s.runPrunePassAndHandoff(capBytes, batchIntent)
		close(b.done)
		return
	}
	b := s.pruneQueued
	b.add(maxBytes, intentKeys)
	s.pruneStateMu.Unlock()
	<-b.done
}

func (b *pruneBatch) add(maxBytes int64, intentKeys []string) {
	for _, k := range intentKeys {
		if k != "" {
			b.intent[k] = struct{}{}
		}
	}
	if !b.hasCap || maxBytes < b.maxBytes {
		b.maxBytes = maxBytes
		b.hasCap = true
	}
}

func (b *pruneBatch) snapshot() (int64, []string) {
	if len(b.intent) == 0 {
		return b.maxBytes, nil
	}
	out := make([]string, 0, len(b.intent))
	for k := range b.intent {
		out = append(out, k)
	}
	return b.maxBytes, out
}

func (s *nydusEROFSServer) runPrunePassAndHandoff(maxBytes int64, intentKeys []string) {
	s.pruneMu.Lock()
	s.pruneBootCacheDiskLocked(maxBytes, intentKeys)
	s.pruneMu.Unlock()

	s.pruneStateMu.Lock()
	if s.pruneQueued != nil {
		next := s.pruneQueued
		s.pruneQueued = nil
		// Keep s.pruneRunning = true while transferring leadership to next.
		close(next.startCh)
	} else {
		s.pruneRunning = false
	}
	s.pruneStateMu.Unlock()
}

// pruneBootCacheDiskLocked retains unleased .boot/.config.json pairs on disk up to maxBytes
// (evicting oldest-mtime unleased pairs first) so warm re-prepares hit bootsDir instead
// of re-downloading nydus-bootstrap blobs over HTTP, while keeping Go heap/RSS bounded.
func (s *nydusEROFSServer) pruneBootCacheDiskLocked(maxBytes int64, intentKeys []string) {
	activeKeys := s.snapshotActiveAndUpdateDeferred(intentKeys)
	bootsDir := filepath.Join(s.cacheDir, "boots")
	entries, err := os.ReadDir(bootsDir)
	if err != nil {
		return
	}
	type diskItem struct {
		key     string
		size    int64
		mtime   time.Time
		hasBoot bool
		hasCfg  bool
	}
	byKey := make(map[string]*diskItem)
	var total int64
	for _, e := range entries {
		name := e.Name()
		var k string
		var isBoot, isCfg bool
		switch {
		case strings.HasSuffix(name, ".boot"):
			k = strings.TrimSuffix(name, ".boot")
			isBoot = true
		case strings.HasSuffix(name, ".config.json"):
			k = strings.TrimSuffix(name, ".config.json")
			isCfg = true
		case strings.HasSuffix(name, ".sha256"):
			k = strings.TrimSuffix(name, ".sha256")
		default:
			continue
		}
		if !isHex64(k) {
			continue
		}
		if _, active := activeKeys[k]; active {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		total += info.Size()
		it := byKey[k]
		if it == nil {
			it = &diskItem{key: k}
			byKey[k] = it
		}
		it.size += info.Size()
		if isBoot {
			it.hasBoot = true
		}
		if isCfg {
			it.hasCfg = true
		}
		if info.ModTime().After(it.mtime) {
			it.mtime = info.ModTime()
		}
	}
	// Remove unusable incomplete/orphan single files (missing .boot or .config.json)
	// before considering valid pairs.
	victims := make([]*diskItem, 0, len(byKey))
	for _, it := range byKey {
		if !it.hasBoot || !it.hasCfg {
			s.mu.RLock()
			if !s.isKeyActiveLocked(it.key) {
				s.removeBootCacheFiles(it.key)
				total -= it.size
			}
			s.mu.RUnlock()
			continue
		}
		victims = append(victims, it)
	}
	if maxBytes > 0 && total <= maxBytes {
		return
	}
	sort.Slice(victims, func(i, j int) bool { return victims[i].mtime.Before(victims[j].mtime) })
	for _, v := range victims {
		if maxBytes > 0 && total <= maxBytes {
			break
		}
		if s.evictVictimIfInactive(v.key) {
			total -= v.size
		}
	}
}

func (s *nydusEROFSServer) snapshotActiveKeysLocked() map[string]struct{} {
	active := make(map[string]struct{}, len(s.digestRefCount)+len(s.inFlightPrep)+len(s.inFlightDisk)+len(s.byKey))
	for k, n := range s.digestRefCount {
		if n > 0 {
			active[k] = struct{}{}
		}
	}
	for k, n := range s.inFlightPrep {
		if n > 0 {
			active[k] = struct{}{}
		}
	}
	for k, n := range s.inFlightDisk {
		if n > 0 {
			active[k] = struct{}{}
		}
	}
	for k := range s.byKey {
		active[k] = struct{}{}
	}
	return active
}

// snapshotActiveAndUpdateDeferred atomically snapshots active keys and updates
// deferredEvict for intentKeys: any intent key that is currently active is
// marked deferred so its final unpin retries cleanup; any inactive intent key
// has any prior deferred marker cleared so this prune pass handles it cleanly.
func (s *nydusEROFSServer) snapshotActiveAndUpdateDeferred(intentKeys []string) map[string]struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	active := s.snapshotActiveKeysLocked()
	for _, k := range intentKeys {
		if k == "" {
			continue
		}
		if _, isAct := active[k]; isAct {
			s.deferredEvict[k] = struct{}{}
		} else {
			delete(s.deferredEvict, k)
		}
	}
	return active
}

func (s *nydusEROFSServer) evictDigestLocked(cacheKey string) *RAFSImage {
	delete(s.digestRefCount, cacheKey)
	delete(s.notNydus, cacheKey)
	s.root.Unregister(cacheKey + ".erofs")
	if p, ok := s.byKey[cacheKey]; ok {
		delete(s.byKey, cacheKey)
		return p.rafs
	}
	return nil
}

func (s *nydusEROFSServer) ReleaseImage(_ context.Context, req *imageprovider.ReleaseImageRequest) (*imageprovider.ReleaseImageResponse, error) {
	leaseID := req.GetLeaseId()
	if leaseID == "" {
		return nil, status.Error(codes.InvalidArgument, "lease_id is required")
	}

	var evictedRAFS *RAFSImage
	var evictedKey string

	s.mu.Lock()
	rec, ok := s.leases[leaseID]
	if ok {
		if req.GetImageDigest() != "" && req.GetImageDigest() != "sha256:"+rec.digestHex {
			s.mu.Unlock()
			return nil, status.Errorf(codes.InvalidArgument, "lease %q digest mismatch: got %q want %q", leaseID, req.GetImageDigest(), "sha256:"+rec.digestHex)
		}
		if req.GetForm() != imageprovider.LayerForm_LAYER_FORM_UNSPECIFIED && req.GetForm() != rec.form {
			s.mu.Unlock()
			return nil, status.Errorf(codes.InvalidArgument, "lease %q form mismatch: got %v want %v", leaseID, req.GetForm(), rec.form)
		}
		delete(s.leases, leaseID)
		s.digestRefCount[rec.cacheKey]--
		if s.digestRefCount[rec.cacheKey] <= 0 {
			delete(s.digestRefCount, rec.cacheKey)
			if s.inFlightPrep[rec.cacheKey] <= 0 {
				evictedKey = rec.cacheKey
				evictedRAFS = s.evictDigestLocked(rec.cacheKey)
			} else {
				s.deferredEvict[rec.cacheKey] = struct{}{}
			}
		}
		s.notifyLeaseChangeLocked()
	}
	s.mu.Unlock()

	s.store.auth.DeleteLeaseAuth(leaseID)
	if evictedRAFS != nil {
		_ = evictedRAFS.Close()
	}
	if evictedKey != "" {
		s.onBootKeyEvicted(evictedKey)
	}
	return &imageprovider.ReleaseImageResponse{}, nil
}

func (s *nydusEROFSServer) ReconcileImages(_ context.Context, req *imageprovider.ReconcileImagesRequest) (*imageprovider.ReconcileImagesResponse, error) {
	newLeases := make(map[string]leaseRecord, len(req.GetActiveLeases()))
	newCounts := make(map[string]int, len(req.GetActiveLeases()))
	activeLeaseIDs := make(map[string]struct{}, len(req.GetActiveLeases()))

	var evictedRAFS []*RAFSImage

	s.mu.Lock()
	for _, l := range req.GetActiveLeases() {
		if l.GetForm() != imageprovider.LayerForm_LAYER_FORM_EROFS || l.GetLeaseId() == "" {
			continue
		}
		hexDigest, ok := parseSHA256Digest(l.GetImageDigest())
		if !ok {
			continue
		}
		explicit := false
		cacheKey := hexDigest
		if host, repoPath, _, _, perr := parseImageRef(l.GetImageRef()); perr == nil {
			cacheKey = imageScopeKey(host, repoPath, hexDigest)
		}
		if prev, had := s.leases[l.GetLeaseId()]; had {
			explicit = prev.explicit
			if l.GetImageRef() == "" && prev.digestHex == hexDigest && prev.cacheKey != "" {
				cacheKey = prev.cacheKey
			}
		}
		newLeases[l.GetLeaseId()] = leaseRecord{
			imageRef:  l.GetImageRef(),
			cacheKey:  cacheKey,
			digestHex: hexDigest,
			form:      l.GetForm(),
			explicit:  explicit,
		}
		newCounts[cacheKey]++
		activeLeaseIDs[l.GetLeaseId()] = struct{}{}
	}

	oldCounts := s.digestRefCount
	s.leases = newLeases
	s.digestRefCount = newCounts
	// Copy active and in-flight keys into an independent snapshot before
	// unlocking s.mu so eviction and notNydus cleanup never read s.digestRefCount unlocked.
	activeKeys := make(map[string]struct{}, len(newCounts)+len(s.inFlightPrep))
	for k, n := range newCounts {
		if n > 0 {
			activeKeys[k] = struct{}{}
		}
	}
	for k, n := range s.inFlightPrep {
		if n > 0 {
			activeKeys[k] = struct{}{}
		}
	}
	intentSet := make(map[string]struct{})
	for k, n := range oldCounts {
		if n > 0 && newCounts[k] <= 0 {
			intentSet[k] = struct{}{}
		}
	}
	for k := range s.byKey {
		if _, keep := activeKeys[k]; keep {
			continue
		}
		if rafs := s.evictDigestLocked(k); rafs != nil {
			evictedRAFS = append(evictedRAFS, rafs)
		}
		intentSet[k] = struct{}{}
	}
	reconcileIntent := make([]string, 0, len(intentSet))
	for k := range intentSet {
		reconcileIntent = append(reconcileIntent, k)
		if s.isKeyActiveLocked(k) {
			s.deferredEvict[k] = struct{}{}
		}
	}
	for k := range s.notNydus {
		if _, keep := activeKeys[k]; !keep {
			delete(s.notNydus, k)
		}
	}
	s.notifyLeaseChangeLocked()
	s.mu.Unlock()

	s.store.auth.RetainLeases(activeLeaseIDs)
	for _, rafs := range evictedRAFS {
		_ = rafs.Close()
	}
	s.pruneBootCacheDiskWithIntent(s.maxBootDiskBytes, reconcileIntent)
	return &imageprovider.ReconcileImagesResponse{}, nil
}

func (s *nydusEROFSServer) RefreshAuth(_ context.Context, req *imageprovider.RefreshAuthRequest) (*imageprovider.RefreshAuthResponse, error) {
	leaseID := req.GetLeaseId()
	if leaseID == "" {
		return nil, status.Error(codes.InvalidArgument, "lease_id is required")
	}
	s.mu.Lock()
	rec, ok := s.leases[leaseID]
	if !ok {
		s.mu.Unlock()
		return nil, status.Errorf(codes.NotFound, "unknown lease %q", leaseID)
	}
	explicitHdr := authHeaderFromProto(req.GetAuth())
	hasExplicit := explicitHdr != ""
	rec.explicit = hasExplicit
	s.leases[leaseID] = rec
	s.mu.Unlock()

	var verifyKey string
	if host, repoPath, _, _, perr := parseImageRef(rec.imageRef); perr == nil && rec.digestHex != "" {
		verifyKey = s.accessVerifyKey(host, repoPath, "sha256:"+rec.digestHex, explicitHdr)
	}
	if !s.store.auth.RefreshLeaseAuth(leaseID, req.GetAuth(), verifyKey) {
		s.store.auth.SetLeaseAuthVerified(leaseID, rec.cacheKey, req.GetAuth().GetServerAddress(), req.GetAuth(), true, verifyKey)
	}
	return &imageprovider.RefreshAuthResponse{
		AuthRefresh: authRefreshForExplicit(hasExplicit),
	}, nil
}
