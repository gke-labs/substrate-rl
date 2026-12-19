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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const providerName = "nydus-erofs"

type preparedImage struct {
	digest     string // "sha256:<hex>"
	digestHex  string
	configJSON []byte
	erofsPath  string
	rafs       *RAFSImage
}

type nydusEROFSServer struct {
	imageprovider.UnimplementedImageProviderPluginServer
	store    *BlobStore
	root     *erofsRoot
	mountDir string
	cacheDir string

	draining      atomic.Bool
	bootFetches   atomic.Int64
	bootCacheHits atomic.Int64
	prepSF        singleflight.Group

	mu       sync.RWMutex
	byKey    map[string]*preparedImage // digestHex -> *preparedImage
	notNydus map[string]struct{}       // digestHex -> known non-Nydus OCI image
	leases   map[string]string         // leaseID -> digestHex
}

func newNydusEROFSServer(store *BlobStore, root *erofsRoot, mountDir, cacheDir string) *nydusEROFSServer {
	return &nydusEROFSServer{
		store:    store,
		root:     root,
		mountDir: mountDir,
		cacheDir: cacheDir,
		byKey:    make(map[string]*preparedImage),
		notNydus: make(map[string]struct{}),
		leases:   make(map[string]string),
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

// parseImageRef splits "host/repo/path@sha256:<hex>" or "host/repo/path:tag".
func parseImageRef(ref string) (host, repoPath, reference, digestHex string, err error) {
	if ref == "" {
		return "", "", "", "", errors.New("empty image reference")
	}
	slash := strings.IndexByte(ref, '/')
	if slash <= 0 {
		return "", "", "", "", fmt.Errorf("image ref %q missing registry host", ref)
	}
	host = ref[:slash]
	rest := ref[slash+1:]
	if at := strings.IndexByte(rest, '@'); at >= 0 {
		repoPath = rest[:at]
		// Strip optional ":tag" before "@sha256:..." (e.g. repo:tag@sha256:...).
		if colon := strings.LastIndexByte(repoPath, ':'); colon >= 0 {
			repoPath = repoPath[:colon]
		}
		reference = rest[at+1:]
		if strings.HasPrefix(reference, "sha256:") {
			digestHex = strings.TrimPrefix(reference, "sha256:")
		}
		return host, repoPath, reference, digestHex, nil
	}
	if colon := strings.LastIndexByte(rest, ':'); colon >= 0 {
		repoPath = rest[:colon]
		reference = rest[colon+1:]
		return host, repoPath, reference, "", nil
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

func (s *nydusEROFSServer) ensurePrepared(ctx context.Context, imageRef string, auth *imageprovider.RegistryAuth) (*preparedImage, error) {
	host, repoPath, reference, digestHex, err := parseImageRef(imageRef)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%v", err)
	}
	s.store.auth.RecordAuth(host, auth)

	if digestHex != "" {
		s.mu.RLock()
		if p, ok := s.byKey[digestHex]; ok {
			s.mu.RUnlock()
			return p, nil
		}
		if _, nope := s.notNydus[digestHex]; nope {
			s.mu.RUnlock()
			return nil, status.Errorf(codes.FailedPrecondition, "%v", errNotNydusImage)
		}
		s.mu.RUnlock()
	}

	sfKey := imageRef
	if digestHex != "" {
		sfKey = digestHex
	}
	v, err, _ := s.prepSF.Do(sfKey, func() (any, error) {
		if digestHex != "" {
			s.mu.RLock()
			if p, ok := s.byKey[digestHex]; ok {
				s.mu.RUnlock()
				return p, nil
			}
			if _, nope := s.notNydus[digestHex]; nope {
				s.mu.RUnlock()
				return nil, status.Errorf(codes.FailedPrecondition, "%v", errNotNydusImage)
			}
			s.mu.RUnlock()
		}
		// Detach from the first caller's RPC cancellation so one canceled
		// caller cannot poison concurrent waiters sharing this singleflight.
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer cancel()
		p, lerr := s.loadOrFetch(fetchCtx, imageRef, host, repoPath, reference, digestHex)
		if errors.Is(lerr, errNotNydusImage) && digestHex != "" {
			s.mu.Lock()
			s.notNydus[digestHex] = struct{}{}
			s.mu.Unlock()
		}
		return p, lerr
	})
	if err != nil {
		if errors.Is(err, errNotNydusImage) {
			return nil, status.Errorf(codes.FailedPrecondition, "%v", err)
		}
		return nil, err
	}
	return v.(*preparedImage), nil
}

func (s *nydusEROFSServer) loadOrFetch(ctx context.Context, imageRef, host, repoPath, reference, digestHex string) (*preparedImage, error) {
	bootsDir := filepath.Join(s.cacheDir, "boots")
	if err := os.MkdirAll(bootsDir, 0o755); err != nil {
		return nil, err
	}

	// Fast path: already cached on disk from a previous run.
	if digestHex != "" {
		bootPath := filepath.Join(bootsDir, digestHex+".boot")
		cfgPath := filepath.Join(bootsDir, digestHex+".config.json")
		if cfgBytes, err := os.ReadFile(cfgPath); err == nil {
			if _, err := os.Stat(bootPath); err == nil {
				rafs, err := ParseRAFSv6Boot(bootPath, digestHex, imageRef, host, repoPath)
				if err == nil {
					s.bootCacheHits.Add(1)
					return s.registerPrepared(digestHex, cfgBytes, rafs), nil
				}
			}
		}
	}
	s.bootFetches.Add(1)

	// 1. Fetch OCI manifest.
	mURL := fmt.Sprintf("https://%s/v2/%s/manifests/%s", host, repoPath, reference)
	resp, err := s.store.doAuthRequest(ctx, host, mURL, map[string]string{
		"Accept": "application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json",
	})
	if err != nil {
		return nil, fmt.Errorf("fetching manifest for %s: %w", imageRef, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("manifest GET %s: status %d: %s", imageRef, resp.StatusCode, string(body))
	}
	mBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading manifest body for %s: %w", imageRef, err)
	}
	if digestHex == "" {
		dHdr := resp.Header.Get("Docker-Content-Digest")
		if strings.HasPrefix(dHdr, "sha256:") {
			digestHex = strings.TrimPrefix(dHdr, "sha256:")
		} else {
			sum := sha256.Sum256(mBytes)
			digestHex = hex.EncodeToString(sum[:])
		}
	}

	var mf ociManifest
	if err := json.Unmarshal(mBytes, &mf); err != nil {
		return nil, fmt.Errorf("decoding manifest for %s: %w", imageRef, err)
	}

	var bsDigest string
	for _, l := range mf.Layers {
		if l.Annotations["containerd.io/snapshot/nydus-bootstrap"] == "true" {
			bsDigest = l.Digest
			break
		}
	}
	if bsDigest == "" {
		return nil, errNotNydusImage
	}

	// 2. Fetch config JSON and nydus-bootstrap tar.gz concurrently.
	var (
		cfgBytes []byte
		bootPath = filepath.Join(bootsDir, digestHex+".boot")
		cfgPath  = filepath.Join(bootsDir, digestHex+".config.json")
		wg       sync.WaitGroup
		cfgErr   error
		bootErr  error
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		cURL := fmt.Sprintf("https://%s/v2/%s/blobs/%s", host, repoPath, mf.Config.Digest)
		r, err := s.store.doAuthRequest(ctx, host, cURL, nil)
		if err != nil {
			cfgErr = fmt.Errorf("fetching config %s: %w", mf.Config.Digest, err)
			return
		}
		defer r.Body.Close()
		if r.StatusCode != http.StatusOK {
			cfgErr = fmt.Errorf("config GET %s: status %d", mf.Config.Digest, r.StatusCode)
			return
		}
		rawCfg, err := io.ReadAll(r.Body)
		if err != nil {
			cfgErr = err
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
		if _, err := os.Stat(bootPath); err == nil {
			return
		}
		bURL := fmt.Sprintf("https://%s/v2/%s/blobs/%s", host, repoPath, bsDigest)
		r, err := s.store.doAuthRequest(ctx, host, bURL, nil)
		if err != nil {
			bootErr = fmt.Errorf("fetching nydus-bootstrap %s: %w", bsDigest, err)
			return
		}
		defer r.Body.Close()
		if r.StatusCode != http.StatusOK {
			bootErr = fmt.Errorf("nydus-bootstrap GET %s: status %d", bsDigest, r.StatusCode)
			return
		}
		bootErr = extractBootToFile(r.Body, bootPath)
	}()
	wg.Wait()

	if cfgErr != nil {
		return nil, cfgErr
	}
	if bootErr != nil {
		return nil, bootErr
	}

	rafs, err := ParseRAFSv6Boot(bootPath, digestHex, imageRef, host, repoPath)
	if err != nil {
		return nil, err
	}
	return s.registerPrepared(digestHex, cfgBytes, rafs), nil
}

func (s *nydusEROFSServer) registerPrepared(digestHex string, cfgBytes []byte, rafs *RAFSImage) *preparedImage {
	fname := s.root.Register(rafs)
	p := &preparedImage{
		digest:     "sha256:" + digestHex,
		digestHex:  digestHex,
		configJSON: cfgBytes,
		erofsPath:  filepath.Join(s.mountDir, fname),
		rafs:       rafs,
	}
	s.mu.Lock()
	if existing, ok := s.byKey[digestHex]; ok {
		s.mu.Unlock()
		_ = rafs.Close()
		return existing
	}
	s.byKey[digestHex] = p
	s.mu.Unlock()
	return p
}

func extractBootToFile(r io.Reader, dstPath string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("opening bootstrap gzip: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return errors.New("image/image.boot not found in nydus-bootstrap layer")
		}
		if err != nil {
			return fmt.Errorf("reading bootstrap tar: %w", err)
		}
		if hdr.Typeflag == tar.TypeReg && (hdr.Name == "image/image.boot" || strings.HasSuffix(hdr.Name, "/image.boot") || hdr.Name == "image.boot") {
			tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".boot-*.tmp")
			if err != nil {
				return err
			}
			tmpName := tmp.Name()
			if _, err := io.Copy(tmp, tr); err != nil {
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
			if err := os.Rename(tmpName, dstPath); err != nil {
				_ = os.Remove(tmpName)
				return err
			}
			return nil
		}
	}
}

func writeFileAtomic(dst string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".cfg-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, dst)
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

	prep, err := s.ensurePrepared(ctx, req.GetImageRef(), req.GetAuth())
	if err != nil {
		if _, ok := status.FromError(err); ok {
			return nil, err
		}
		slog.Warn("PrepareImage failed", slog.String("image", req.GetImageRef()), slog.Any("err", err))
		return nil, status.Errorf(codes.Internal, "%v", err)
	}

	s.mu.Lock()
	s.leases[req.GetLeaseId()] = prep.digestHex
	s.mu.Unlock()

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
		AuthRefresh: imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED,
	}, nil
}

func (s *nydusEROFSServer) ReleaseImage(_ context.Context, req *imageprovider.ReleaseImageRequest) (*imageprovider.ReleaseImageResponse, error) {
	if req.GetLeaseId() == "" {
		return nil, status.Error(codes.InvalidArgument, "lease_id is required")
	}
	s.mu.Lock()
	delete(s.leases, req.GetLeaseId())
	s.mu.Unlock()
	return &imageprovider.ReleaseImageResponse{}, nil
}

func (s *nydusEROFSServer) ReconcileImages(_ context.Context, req *imageprovider.ReconcileImagesRequest) (*imageprovider.ReconcileImagesResponse, error) {
	s.mu.Lock()
	s.leases = make(map[string]string, len(req.GetActiveLeases()))
	for _, l := range req.GetActiveLeases() {
		if l.GetForm() != imageprovider.LayerForm_LAYER_FORM_EROFS {
			continue
		}
		hexDigest := strings.TrimPrefix(l.GetImageDigest(), "sha256:")
		if hexDigest != "" {
			s.leases[l.GetLeaseId()] = hexDigest
		}
	}
	s.mu.Unlock()
	return &imageprovider.ReconcileImagesResponse{}, nil
}

func (s *nydusEROFSServer) RefreshAuth(_ context.Context, req *imageprovider.RefreshAuthRequest) (*imageprovider.RefreshAuthResponse, error) {
	if req.GetAuth() != nil && req.GetAuth().GetServerAddress() != "" {
		s.store.auth.RecordAuth(req.GetAuth().GetServerAddress(), req.GetAuth())
	}
	return &imageprovider.RefreshAuthResponse{
		AuthRefresh: imageprovider.AuthRefresh_AUTH_REFRESH_NOT_NEEDED,
	}, nil
}
