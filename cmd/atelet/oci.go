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
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	imageprovider "github.com/ai-on-gke/image-provider-plugin/api/imageprovider/v1alpha1"
	providerclient "github.com/ai-on-gke/image-provider-plugin/client"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/moby/sys/user"
	"go.ate.dev/substrate/cmd/atelet/internal/ateletpath"
	"go.ate.dev/substrate/internal/ateattr"
	"go.ate.dev/substrate/internal/imagecache"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/proto/ateletpb"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"golang.org/x/sync/errgroup"
)

const (
	// capabilityAll is the sentinel a template may put in drop to clear the
	// whole default set. It is rejected in add (see ateapi.Capabilities).
	capabilityAll = "ALL"

	// providerReleaseTimeout bounds one ReleaseImage call. Releases run on a
	// context detached from the caller, so a failed or cancelled request still
	// returns its leases.
	providerReleaseTimeout = 30 * time.Second
)

// errProviderDeclined reports that the image provider plugin does not serve
// an image, which is not a failure of the plugin.
var errProviderDeclined = errors.New("the image provider plugin declined the image")

// prepareImageError wraps an error returned by provider.PrepareImage so
// imageSource.ensure can distinguish failures during PrepareImage from
// CanProvide or declined-image outcomes.
type prepareImageError struct {
	err error
}

func (e *prepareImageError) Error() string { return e.err.Error() }
func (e *prepareImageError) Unwrap() error { return e.err }

var (
	dialTCPPattern   = regexp.MustCompile(`dial tcp\s+([^\s:]+|\[[^\]]+\]):(\d+)`)
	dnsLookupPattern = regexp.MustCompile(`lookup\s+([^\s:]+)(?:\s+on\s+[^\s:]+(?::\d+)?)?:`)
)

func registryHostPort(authority, defaultPort string) (string, string) {
	a := strings.ToLower(strings.TrimSpace(authority))
	if h, p, err := net.SplitHostPort(a); err == nil {
		return strings.Trim(h, "[]"), p
	}
	return strings.Trim(a, "[]"), defaultPort
}

func isLocalRegistryHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func sameRegistryHost(candidateHost, targetHost string) bool {
	if candidateHost == targetHost {
		return true
	}
	// Docker Hub canonical aliases: index.docker.io <-> registry-1.docker.io.
	if (targetHost == "index.docker.io" || targetHost == "registry-1.docker.io") &&
		(candidateHost == "index.docker.io" || candidateHost == "registry-1.docker.io") {
		return true
	}
	return false
}

func isUnixSocketError(err error) bool {
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		switch opErr.Net {
		case "unix", "unixgram", "unixpacket":
			return true
		}
	}
	return strings.Contains(strings.ToLower(err.Error()), "dial unix")
}

// isSameRegistryTransportFailure reports whether err is a PrepareImage error
// containing positive, non-conflicting evidence of a direct dial or DNS
// failure against ref's own non-local registry authority (excluding proxies,
// mirrors, local/loopback refs that cache.parseRef may rewrite, Unix sockets,
// and generic/ambiguous provider timeouts).
func isSameRegistryTransportFailure(ref string, err error) bool {
	if err == nil || errors.Is(err, errProviderDeclined) {
		return false
	}
	var prepErr *prepareImageError
	if !errors.As(err, &prepErr) {
		return false
	}
	inner := prepErr.err
	if inner == nil || isUnixSocketError(inner) {
		return false
	}

	parsedRef, parseErr := name.ParseReference(ref)
	if parseErr != nil {
		return false
	}
	defaultPort := "443"
	if strings.EqualFold(parsedRef.Context().Registry.Scheme(), "http") {
		defaultPort = "80"
	}
	targetHost, targetPort := registryHostPort(parsedRef.Context().RegistryStr(), defaultPort)
	if targetHost == "" || isLocalRegistryHost(targetHost) {
		return false
	}

	lower := strings.ToLower(inner.Error())
	if strings.Contains(lower, "proxyconnect") {
		return false
	}

	hasTransportFailure := false
	var netErr net.Error
	if errors.As(inner, &netErr) && netErr.Timeout() {
		hasTransportFailure = true
	}
	var dnsErr *net.DNSError
	if errors.As(inner, &dnsErr) {
		hasTransportFailure = true
	}
	if errors.Is(inner, syscall.ENETUNREACH) || errors.Is(inner, syscall.EHOSTUNREACH) {
		hasTransportFailure = true
	}
	if !hasTransportFailure {
		for _, marker := range []string{
			"i/o timeout",
			"context deadline exceeded",
			"no such host",
			"network is unreachable",
			"no route to host",
			"connection refused",
		} {
			if strings.Contains(lower, marker) {
				hasTransportFailure = true
				break
			}
		}
	}
	if !hasTransportFailure {
		return false
	}

	// If any dial tcp endpoint is present, every dialed endpoint must match ref's
	// exact registry host:port (rejecting conflicting proxy/mirror endpoints).
	dialMatches := dialTCPPattern.FindAllStringSubmatch(lower, -1)
	if len(dialMatches) > 0 {
		for _, m := range dialMatches {
			dHost := strings.Trim(m[1], "[]")
			dPort := m[2]
			if !sameRegistryHost(dHost, targetHost) || dPort != targetPort {
				return false
			}
		}
		return true
	}

	// Otherwise, match an explicit DNS lookup failure naming ref's exact host.
	if dnsErr != nil {
		return sameRegistryHost(strings.ToLower(dnsErr.Name), targetHost)
	}
	lookupMatches := dnsLookupPattern.FindAllStringSubmatch(lower, -1)
	if len(lookupMatches) > 0 {
		for _, m := range lookupMatches {
			if !sameRegistryHost(m[1], targetHost) {
				return false
			}
		}
		return true
	}

	return false
}

// imageSource resolves container and volume images. With the
// ImageProviderPlugin preview gate on, it asks the image provider plugin first
// when one is configured, and pulls into the image cache when the plugin
// declines or fails, except when the caller context is already done or
// PrepareImage reports a transport/DNS failure directly against ref's own
// registry authority. With the gate off, it only pulls into the image cache.
type imageSource struct {
	cache *imagecache.Store
	// provider is nil when --image-provider-socket is empty.
	provider providerclient.Client
	// keychain resolves the registry credentials the provider gets.
	keychain authn.Keychain
	// authModes records what the provider reports in auth_refresh for each
	// lease.
	authModes   *providerAuthModes
	instruments *Instruments
	gates       *preview.Gates
	// FORK-ONLY(substrate-rl): requested LayerForm (defaults to LAYER_FORM_DIRS when unset).
	form imageprovider.LayerForm
}

func (s imageSource) effectiveForm() imageprovider.LayerForm {
	if s.form == imageprovider.LayerForm_LAYER_FORM_UNSPECIFIED {
		return imageprovider.LayerForm_LAYER_FORM_DIRS
	}
	return s.form
}

// ensure returns ref's image. A digest ref already in the cache is served from
// it. If the provider prepares the image, it does so under the lease leaseID,
// and the Image's LeaseID is set. The caller releases the lease with release.
func (s imageSource) ensure(ctx context.Context, ref, leaseID string) (*imagecache.Image, error) {
	if s.provider == nil || s.gates == nil || !s.gates.IsEnabled(preview.GateImageProviderPlugin) {
		return s.cache.EnsureImage(ctx, ref)
	}
	if img, err := s.cache.CachedImage(ctx, ref); err != nil || img != nil {
		return img, err
	}
	start := time.Now()
	img, err := s.prepare(ctx, ref, leaseID)
	if err == nil {
		s.instruments.recordImageProvider(ctx, s.provider.Name(), ateattr.ImageProviderOutcomeSuccess, time.Since(start))
		return img, nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		s.instruments.recordImageProvider(ctx, s.provider.Name(), ateattr.ImageProviderOutcomeError, time.Since(start))
		return nil, ctxErr
	}
	if isSameRegistryTransportFailure(ref, err) {
		slog.WarnContext(ctx, "Image provider plugin failed reaching target registry; skipping redundant image cache fallback",
			slog.String("image", ref), slog.String("provider", s.provider.Name()), slog.Any("err", err))
		s.instruments.recordImageProvider(ctx, s.provider.Name(), ateattr.ImageProviderOutcomeError, time.Since(start))
		return nil, err
	}
	if !errors.Is(err, errProviderDeclined) {
		slog.WarnContext(ctx, "Image provider plugin failed; pulling into the image cache",
			slog.String("image", ref), slog.String("provider", s.provider.Name()), slog.Any("err", err))
	}
	img, err = s.cache.EnsureImage(ctx, ref)
	outcome := ateattr.ImageProviderOutcomeFallback
	if err != nil {
		outcome = ateattr.ImageProviderOutcomeError
	}
	s.instruments.recordImageProvider(ctx, s.provider.Name(), outcome, time.Since(start))
	return img, err
}

// prepare has the provider prepare ref's layers under the lease leaseID. It
// returns an error wrapping errProviderDeclined if the provider does not
// serve ref, and wraps PrepareImage failures in prepareImageError so ensure
// can distinguish them from CanProvide errors.
func (s imageSource) prepare(ctx context.Context, ref, leaseID string) (*imagecache.Image, error) {
	if s.keychain != nil {
		ctx = providerclient.WithKeychainContext(ctx, s.keychain)
	}
	req := &providerclient.PrepareRequest{ImageRef: ref, LeaseID: leaseID, Form: s.effectiveForm()}
	ok, err := s.provider.CanProvide(ctx, req)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errProviderDeclined
	}
	res, err := s.provider.PrepareImage(ctx, req)
	if err != nil {
		// The plugin may have taken the lease before the call failed, for
		// example on a timeout. A release without a digest matches it.
		s.release(ctx, leaseID, "")
	}
	if errors.Is(err, providerclient.ErrNotSupported) {
		return nil, fmt.Errorf("%w: %w", errProviderDeclined, err)
	}
	if err != nil {
		return nil, &prepareImageError{err: err}
	}
	img, err := streamedImage(res, leaseID, s.effectiveForm())
	if err != nil {
		s.release(ctx, leaseID, res.ImageDigest)
		return nil, err
	}
	s.authModes.set(leaseID, res.AuthRefresh)
	return img, nil
}

// streamedImage converts the provider's result for one image, held under the
// lease leaseID.
func streamedImage(res *providerclient.PrepareResult, leaseID string, form imageprovider.LayerForm) (*imagecache.Image, error) {
	if res.Config == nil {
		return nil, errors.New("the image provider plugin returned no image config")
	}
	digest, err := v1.NewHash(res.ImageDigest)
	if err != nil {
		return nil, fmt.Errorf("the image provider plugin returned image digest %q: %w", res.ImageDigest, err)
	}
	// FORK-ONLY(substrate-rl): accept single merged EROFS image from LAYER_FORM_EROFS plugins.
	if form == imageprovider.LayerForm_LAYER_FORM_EROFS {
		if len(res.EROFSLayers) != 1 || res.EROFSLayers[0].Path == "" {
			return nil, fmt.Errorf("the image provider plugin returned %d EROFS layers, want 1", len(res.EROFSLayers))
		}
		erofsPath := res.EROFSLayers[0].Path
		if !filepath.IsAbs(erofsPath) || !strings.HasSuffix(erofsPath, ".erofs") {
			return nil, fmt.Errorf("the image provider plugin returned invalid EROFS layer path %q (must be absolute and end with .erofs)", erofsPath)
		}
		erofsDigest := res.EROFSLayers[0].Digest
		if erofsDigest == "" {
			erofsDigest = digest.String()
		}
		return &imagecache.Image{
			Digest:              digest,
			Config:              *res.Config,
			ProviderEROFSPath:   erofsPath,
			ProviderEROFSDigest: erofsDigest,
			LeaseID:             leaseID,
		}, nil
	}
	if len(res.LayerDirs) == 0 {
		return nil, errors.New("the image provider plugin returned no layer directories")
	}
	return &imagecache.Image{Digest: digest, Config: *res.Config, ProviderDirs: res.LayerDirs, LeaseID: leaseID}, nil
}

// release drops the provider lease leaseID on the image with digest. A failed
// release is logged.
func (s imageSource) release(ctx context.Context, leaseID, digest string) {
	s.authModes.forget(leaseID)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), providerReleaseTimeout)
	defer cancel()
	if err := s.provider.ReleaseImage(ctx, &providerclient.ReleaseRequest{LeaseID: leaseID, ImageDigest: digest, Form: s.effectiveForm()}); err != nil {
		slog.WarnContext(ctx, "Failed to release an image provider lease",
			slog.String("lease", leaseID), slog.String("provider", s.provider.Name()), slog.Any("err", err))
	}
}

// providerLeaseID names the provider lease on a container's image, or on the
// image of its volume when volume is set. The name stays the same across runs
// of the actor, so a retried PrepareImage takes no second lease.
func providerLeaseID(actorUID, containerName, volume string) string {
	id := actorUID + "/" + containerName
	if volume != "" {
		id += "/" + volume
	}
	return id
}

// defaultCapabilities is what an actor container gets when its template asks
// for no adjustment. Names are unprefixed; resolveCapabilities adds the OCI
// "CAP_" prefix.
var defaultCapabilities = []string{
	"AUDIT_WRITE",
	"KILL",
	"NET_BIND_SERVICE",
}

// resolveCapabilities computes a container's effective capability set as
// default - drop + add. Drop applies first, so a capability named in both is
// granted. The result is CAP_-prefixed and sorted for a stable OCI spec: the
// spec is written on every run and a reordered set would churn the bundle.
func resolveCapabilities(caps *ateletpb.Capabilities) []string {
	effective := make(map[string]struct{}, len(defaultCapabilities))
	for _, c := range defaultCapabilities {
		effective[c] = struct{}{}
	}
	for _, d := range caps.GetDrop() {
		if d == capabilityAll {
			clear(effective)
			break
		}
		delete(effective, d)
	}
	for _, a := range caps.GetAdd() {
		effective[a] = struct{}{}
	}

	out := make([]string, 0, len(effective))
	for c := range effective {
		out = append(out, "CAP_"+c)
	}
	sort.Strings(out)
	return out
}

// prepareOCIDirectory resolves the container's image and writes the overlay
// spec the worker composes its rootfs from. When buildVMDK is true
// (Firecracker), it also populates deterministic flattened EROFS VMDK specs for
// rootfs and image volumes. The spec records which images hold provider leases;
// on failure, the leases this call took are released.
func prepareOCIDirectory(ctx context.Context, images imageSource, imageCache *imagecache.Store, actorUID, containerName, ref string, volumes []*ateletpb.Volume, volumeMounts []*ateletpb.VolumeMount, buildVMDK bool) (_ *imagecache.Image, _ string, err error) {
	tracer := otel.Tracer("prepareOCIDirectory")

	ctx, span := tracer.Start(ctx, "prepareOCIDirectory")
	span.SetAttributes(attribute.String("image", ref))
	defer span.End()

	bundlePath := ateletpath.OCIBundlePath(actorUID, containerName)
	if err := initBundleDirs(bundlePath); err != nil {
		return nil, "", err
	}
	if buildVMDK {
		// FORK-ONLY(substrate-rl): request LAYER_FORM_EROFS from image provider plugins
		// (e.g. lazy Nydus EROFS) and fall back cleanly to StoreLayers + VMDK when declined.
		images.form = imageprovider.LayerForm_LAYER_FORM_EROFS
	}
	img, imageVolumes, err := resolveBundleImages(ctx, images, actorUID, containerName, ref, volumes, volumeMounts)
	if err != nil {
		return nil, "", err
	}
	defer func() {
		if err == nil {
			return
		}
		if img != nil && img.LeaseID != "" {
			images.release(ctx, img.LeaseID, img.Digest.String())
		}
		for _, v := range imageVolumes {
			if v.LeaseID != "" {
				images.release(ctx, v.LeaseID, v.ImageDigest)
			}
		}
	}()
	cwd, err := resolveCwd(&img.Config)
	if err != nil {
		return nil, "", fmt.Errorf("while resolving the working directory of container %q: %w", containerName, err)
	}

	extraDirs := collectExtraDirs(volumeMounts, cwd)
	spec := &imagecache.OverlaySpec{
		ImageDigest:  img.Digest.String(),
		ImageRef:     ref,
		LeaseID:      img.LeaseID,
		LowerDirs:    img.LowerDirs(),
		StoreLayers:  img.LayerDirs,
		ExtraDirs:    extraDirs,
		ImageVolumes: imageVolumes,
	}
	// FORK-ONLY(substrate-rl): populate VMDK directly when a LAYER_FORM_EROFS plugin served the image.
	if img.ProviderEROFSPath != "" {
		spec.VMDK = &imagecache.VMDKSpec{
			Key:            img.Digest.Hex,
			Path:           img.ProviderEROFSPath,
			ManifestDigest: img.ProviderEROFSDigest,
		}
	}
	if buildVMDK {
		if err := populateContainerVMDKs(ctx, imageCache, containerName, spec); err != nil {
			return nil, "", err
		}
	}
	if err := imagecache.WriteSpec(bundlePath, spec); err != nil {
		return nil, "", fmt.Errorf("while writing overlay spec: %w", err)
	}

	return img, cwd, nil
}

func initBundleDirs(bundlePath string) error {
	if err := imagecache.RemoveAllWritable(bundlePath); err != nil {
		return fmt.Errorf("while clearing bundle %q: %w", bundlePath, err)
	}
	for _, d := range []string{"rootfs", "upper", "work"} {
		if err := os.MkdirAll(path.Join(bundlePath, d), 0o700); err != nil {
			return fmt.Errorf("in os.MkdirAll for container bundle dir: %w", err)
		}
	}
	return nil
}

func resolveBundleImages(ctx context.Context, images imageSource, actorUID, containerName, ref string, volumes []*ateletpb.Volume, volumeMounts []*ateletpb.VolumeMount) (_ *imagecache.Image, _ []imagecache.ImageVolumeOverlay, err error) {
	var (
		img          *imagecache.Image
		imageVolumes []imagecache.ImageVolumeOverlay
	)
	defer func() {
		if err == nil {
			return
		}
		if img != nil && img.LeaseID != "" {
			images.release(ctx, img.LeaseID, img.Digest.String())
		}
		for _, v := range imageVolumes {
			if v.LeaseID != "" {
				images.release(ctx, v.LeaseID, v.ImageDigest)
			}
		}
	}()
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		var err error
		if img, err = images.ensure(gctx, ref, providerLeaseID(actorUID, containerName, "")); err != nil {
			return fmt.Errorf("while resolving image %q: %w", ref, err)
		}
		return nil
	})
	g.Go(func() error {
		var err error
		imageVolumes, err = resolveImageVolumes(gctx, images, actorUID, containerName, volumes, volumeMounts)
		return err
	})
	if err := g.Wait(); err != nil {
		return nil, nil, err
	}
	return img, imageVolumes, nil
}

func collectExtraDirs(volumeMounts []*ateletpb.VolumeMount, cwd string) []string {
	var extraDirs []string
	for _, vm := range volumeMounts {
		extraDirs = append(extraDirs, vm.GetMountPath())
	}
	if cwd != "/" {
		extraDirs = append(extraDirs, cwd)
	}
	return extraDirs
}

func populateContainerVMDKs(ctx context.Context, imageCache *imagecache.Store, containerName string, spec *imagecache.OverlaySpec) error {
	needRootfs := spec.VMDK == nil || spec.VMDK.Path == ""
	if needRootfs && len(spec.StoreLayers) == 0 && len(spec.LowerDirs) > 0 {
		return fmt.Errorf("building rootfs VMDK for container %q: overlay spec has LowerDirs without StoreLayers", containerName)
	}
	for i := range spec.ImageVolumes {
		if spec.ImageVolumes[i].VMDK != nil && spec.ImageVolumes[i].VMDK.Path != "" {
			continue
		}
		if len(spec.ImageVolumes[i].StoreLayers) == 0 && len(spec.ImageVolumes[i].LowerDirs) > 0 {
			return fmt.Errorf("building VMDK for image volume %q: overlay spec has LowerDirs without StoreLayers", spec.ImageVolumes[i].Name)
		}
	}
	vg, vctx := errgroup.WithContext(ctx)
	if needRootfs {
		vg.Go(func() error {
			vmdk, err := imageCache.EnsureVMDK(vctx, spec.StoreLayers, spec.ExtraDirs)
			if err != nil {
				return fmt.Errorf("building rootfs VMDK for container %q: %w", containerName, err)
			}
			spec.VMDK = vmdk
			return nil
		})
	}
	for i := range spec.ImageVolumes {
		if spec.ImageVolumes[i].VMDK != nil && spec.ImageVolumes[i].VMDK.Path != "" {
			continue
		}
		vg.Go(func() error {
			vmdk, err := imageCache.EnsureVMDK(vctx, spec.ImageVolumes[i].StoreLayers, nil)
			if err != nil {
				return fmt.Errorf("building VMDK for image volume %q: %w", spec.ImageVolumes[i].Name, err)
			}
			spec.ImageVolumes[i].VMDK = vmdk
			return nil
		})
	}
	return vg.Wait()
}

// resolveCwd reads the image's WORKDIR; none means "/". The OCI spec requires
// an absolute path.
func resolveCwd(imageCfg *v1.Config) (string, error) {
	if imageCfg == nil || imageCfg.WorkingDir == "" {
		return "/", nil
	}
	if !path.IsAbs(imageCfg.WorkingDir) {
		return "", fmt.Errorf("image WorkingDir %q is not absolute", imageCfg.WorkingDir)
	}
	return path.Clean(imageCfg.WorkingDir), nil
}

// resolveImageVolumes resolves the image behind every image-typed volume this
// container mounts and returns what the overlay spec needs to compose each. On
// failure, the provider leases it took are released.
func resolveImageVolumes(ctx context.Context, images imageSource, actorUID, containerName string, volumes []*ateletpb.Volume, volumeMounts []*ateletpb.VolumeMount) ([]imagecache.ImageVolumeOverlay, error) {
	mounted := make(map[string]bool, len(volumeMounts))
	for _, vm := range volumeMounts {
		mounted[vm.GetName()] = true
	}

	var wanted []*ateletpb.Volume
	for _, vol := range volumes {
		if vol.GetImage() == nil || !mounted[vol.GetName()] {
			continue
		}
		wanted = append(wanted, vol)
	}

	// Resolve the volumes concurrently; each entry lands at its own index so
	// the spec order stays the template order.
	out := make([]imagecache.ImageVolumeOverlay, len(wanted))
	g, gctx := errgroup.WithContext(ctx)
	for i, vol := range wanted {
		g.Go(func() error {
			volRef := vol.GetImage().GetReference()
			img, err := images.ensure(gctx, volRef, providerLeaseID(actorUID, containerName, vol.GetName()))
			if err != nil {
				return fmt.Errorf("while resolving image %q for volume %q: %w", volRef, vol.GetName(), err)
			}
			ov := imagecache.ImageVolumeOverlay{
				Name:        vol.GetName(),
				ImageDigest: img.Digest.String(),
				ImageRef:    volRef,
				LeaseID:     img.LeaseID,
				LowerDirs:   img.LowerDirs(),
				StoreLayers: img.LayerDirs,
			}
			if img.ProviderEROFSPath != "" {
				ov.VMDK = &imagecache.VMDKSpec{
					Key:            img.Digest.Hex,
					Path:           img.ProviderEROFSPath,
					ManifestDigest: img.ProviderEROFSDigest,
				}
			}
			out[i] = ov
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		for _, v := range out {
			if v.LeaseID != "" {
				images.release(ctx, v.LeaseID, v.ImageDigest)
			}
		}
		return nil, err
	}
	return out, nil
}

// resolveActorEnv computes the final container environment from the image's ENV
// and the ActorTemplate env, with the template taking precedence. Duplicate keys
// are removed in favor of template env > image env, and a default PATH stands in
// when neither source sets one.
func resolveActorEnv(imageCfg *v1.Config, templateEnv []string) []string {
	var imageEnv []string
	if imageCfg != nil {
		imageEnv = imageCfg.Env
	}

	seen := make(map[string]struct{})
	var out []string
	add := func(entries ...string) {
		for _, e := range entries {
			key, _, _ := strings.Cut(e, "=")
			if key == "" {
				continue
			}
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, e)
		}
	}

	add(templateEnv...)
	add(imageEnv...)
	add("PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	return out
}

// resolveProcessArgs computes the final process argv for a container,
// following Kubernetes Pod semantics: setting command overrides both the
// image's ENTRYPOINT and its CMD (CMD is dropped, not appended), while
// setting only args overrides just the image's CMD.
func resolveProcessArgs(imageCfg *v1.Config, command, args []string) ([]string, error) {
	var entrypoint, cmd []string
	if imageCfg != nil {
		entrypoint = imageCfg.Entrypoint
		cmd = imageCfg.Cmd
	}
	if len(command) > 0 {
		entrypoint = command
		cmd = nil
	}
	if len(args) > 0 {
		cmd = args
	}

	argv := make([]string, 0, len(entrypoint)+len(cmd))
	argv = append(argv, entrypoint...)
	argv = append(argv, cmd...)
	if len(argv) == 0 {
		return nil, fmt.Errorf("no command specified: image defines neither ENTRYPOINT nor CMD and the container sets neither command nor args")
	}
	return argv, nil
}

// resolveImageUser resolves the container's process identity from the image's
// USER and securityContext. The image's /etc/passwd and /etc/group, either of
// which may be absent, are read only to resolve the image's USER.
func resolveImageUser(img *imagecache.Image, securityContext *ateletpb.SecurityContext) (*ateworkerpb.ProcessUser, error) {
	var passwd, group io.Reader
	if img.Config.User != "" && (securityContext == nil || securityContext.RunAsUser == nil) {
		var err error
		if passwd, err = readOptionalImageFile(img, "etc/passwd"); err != nil {
			return nil, err
		}
		if group, err = readOptionalImageFile(img, "etc/group"); err != nil {
			return nil, err
		}
	}
	return resolveUser(img.Config.User, securityContext, passwd, group)
}

// readOptionalImageFile returns a nil reader for a file the image lacks.
func readOptionalImageFile(img *imagecache.Image, name string) (io.Reader, error) {
	b, err := img.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(b), nil
}

// resolveUser returns the process identity. securityContext's run_as_user and
// run_as_group, which validation requires together, replace the image's USER.
// Otherwise the image's USER follows Docker's rules for "user[:group]":
// numeric ids as is, a bare uid with its login group from passwd (gid 0
// without an entry), names looked up or an error, group memberships as
// supplementary groups. Once securityContext sets any of run_as_user,
// run_as_group or supplemental_groups, the supplementary groups are only
// supplemental_groups, as with the Kubernetes Strict policy. Ids are bounded to
// int32. A nil reader means the image lacks the file. No USER and no security
// settings is root, reported as nil.
func resolveUser(imageUser string, securityContext *ateletpb.SecurityContext, passwd, group io.Reader) (*ateworkerpb.ProcessUser, error) {
	var identity *ateworkerpb.ProcessUser
	switch {
	case securityContext != nil && securityContext.RunAsUser != nil:
		identity = &ateworkerpb.ProcessUser{Uid: uint32(securityContext.GetRunAsUser()), Gid: uint32(securityContext.GetRunAsGroup())}
	case imageUser != "":
		if strings.Count(imageUser, ":") > 1 {
			return nil, fmt.Errorf("image User %q: want user[:group]", imageUser)
		}
		u, err := user.GetExecUser(imageUser, nil, passwd, group)
		if err != nil {
			return nil, fmt.Errorf("image User %q: %w", imageUser, err)
		}
		identity = &ateworkerpb.ProcessUser{Uid: uint32(u.Uid), Gid: uint32(u.Gid)}
		if len(securityContext.GetSupplementalGroups()) == 0 {
			for _, gid := range u.Sgids {
				identity.AdditionalGids = append(identity.AdditionalGids, uint32(gid))
			}
		}
	}
	if groups := securityContext.GetSupplementalGroups(); len(groups) > 0 {
		if identity == nil {
			identity = &ateworkerpb.ProcessUser{}
		}
		for _, gid := range groups {
			if id := uint32(gid); id != identity.Gid && !slices.Contains(identity.AdditionalGids, id) {
				identity.AdditionalGids = append(identity.AdditionalGids, id)
			}
		}
	}
	return identity, nil
}
