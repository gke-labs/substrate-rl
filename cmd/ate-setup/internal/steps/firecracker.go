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

package steps

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"go.ate.dev/substrate/cmd/ate-setup/internal/kube"
	"go.ate.dev/substrate/cmd/ate-setup/internal/log"
	"go.ate.dev/substrate/cmd/ate-setup/internal/render"
	"sigs.k8s.io/yaml"
)

const (
	firecrackerArch                  = "amd64"
	firecrackerAssetsDir             = "firecracker-assets"
	firecrackerSandboxConfigTemplate = "manifests/ate-install/sandboxconfig-firecracker.yaml.tmpl"
	firecrackerSandboxConfigName     = "firecracker"
	firecrackerPlaceholderSHA256     = "0000000000000000000000000000000000000000000000000000000000000000"
)

var (
	firecrackerAssets = []string{"firecracker", "vmlinux", "rootfs.img"}

	firecrackerTemplateKataFiles = map[string]string{
		"kata-kernel": "vmlinux",
		"kata-image":  "rootfs.img",
	}
)

// FirecrackerOptions selects the amd64 Firecracker binary to stage.
type FirecrackerOptions struct {
	BinaryPath string
	BinaryURL  string
	SHA256     string
	// JailerPath is a local jailer binary. When set, it is staged and added to
	// the SandboxConfig as the jailer asset.
	JailerPath string
}

func (o FirecrackerOptions) Validate() error {
	if o.BinaryPath != "" && o.BinaryURL != "" {
		return fmt.Errorf("set at most one of --firecracker-binary and --firecracker-url")
	}
	if o.BinaryURL != "" {
		u, err := url.Parse(o.BinaryURL)
		if err != nil {
			return fmt.Errorf("invalid --firecracker-url %q: %w", o.BinaryURL, err)
		}
		switch u.Scheme {
		case "http", "https", "gs":
		default:
			return fmt.Errorf("--firecracker-url %q must use http://, https://, or gs:// scheme", o.BinaryURL)
		}
		if u.Host == "" {
			return fmt.Errorf("--firecracker-url %q must include a host", o.BinaryURL)
		}
	}
	if o.SHA256 != "" && !isSHA256Hex(o.SHA256) {
		return fmt.Errorf("firecracker sha256 %q must be 64 lowercase hex characters", o.SHA256)
	}
	return nil
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

type firecrackerPrepared struct {
	bucket    string
	digests   map[string]string
	jailerSHA string
}

// DeployFirecrackerSandboxConfig stages amd64 Firecracker and Kata guest assets
// and applies the cluster-wide firecracker SandboxConfig.
func (e *Env) DeployFirecrackerSandboxConfig(ctx context.Context, opts FirecrackerOptions) error {
	log.Step("deploy_firecracker_sandboxconfig")
	prep, err := e.prepareFirecrackerDeps(ctx, opts)
	if err != nil {
		return err
	}
	if err := e.EnsureCRDs(ctx); err != nil {
		return err
	}
	if err := e.Kube.ApplyPath(ctx, e.Cfg.Manifest("sandboxconfig-validation.yaml")); err != nil {
		return err
	}
	return e.applyFirecrackerSandboxConfig(ctx, prep)
}

func (e *Env) validateFirecrackerEnv(ctx context.Context, opts FirecrackerOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := opts.Validate(); err != nil {
		return err
	}
	if e.Cfg.Kind && runtime.GOARCH != firecrackerArch {
		return fmt.Errorf("firecracker on Kind requires %s (host is %s)", firecrackerArch, runtime.GOARCH)
	}
	return nil
}

func (e *Env) prepareFirecrackerDeps(ctx context.Context, opts FirecrackerOptions) (*firecrackerPrepared, error) {
	if err := e.validateFirecrackerEnv(ctx, opts); err != nil {
		return nil, err
	}
	log.Step("prepare_firecracker_deps")

	bucket, err := e.checkMicroVMDeps()
	if err != nil {
		return nil, err
	}
	kataDigests, err := loadFirecrackerKataDigests(e.Cfg.Manifest("sandboxconfig-firecracker.yaml.tmpl"))
	if err != nil {
		return nil, err
	}

	outDir := e.Cfg.Path("bin", firecrackerAssetsDir, firecrackerArch)
	digests, err := e.assembleFirecrackerAssets(ctx, defaultMicroVMReleaseBaseURL, outDir, defaultKataVersion, opts, kataDigests)
	if err != nil {
		return nil, err
	}

	if !e.Cfg.Kind {
		log.Infof("Uploading Firecracker assets to gs://%s/%s/%s/ ...", bucket, microvmAssetsPrefix, firecrackerArch)
		if err := e.stageFirecrackerAssetsToGCS(ctx, bucket, digests); err != nil {
			return nil, err
		}
	}
	prep := &firecrackerPrepared{bucket: bucket, digests: digests}
	if opts.JailerPath != "" {
		if e.Cfg.Kind {
			return nil, fmt.Errorf("--jailer-binary is not supported on Kind yet")
		}
		sha, err := e.stageJailerToGCS(ctx, bucket, opts.JailerPath)
		if err != nil {
			return nil, err
		}
		prep.jailerSHA = sha
	}
	return prep, nil
}

func (e *Env) applyFirecrackerSandboxConfig(ctx context.Context, prep *firecrackerPrepared) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.Cfg.Kind {
		log.Infof("Staging Firecracker assets to in-cluster rustfs bucket %s (%s/%s/)...", prep.bucket, microvmAssetsPrefix, firecrackerArch)
		if err := e.stageFirecrackerAssetsToRustfs(ctx, prep.bucket, prep.digests); err != nil {
			return err
		}
	}

	log.Infof("Applying firecracker SandboxConfig from %s...", firecrackerSandboxConfigTemplate)
	rendered, err := render.Template(
		e.Cfg.Manifest("sandboxconfig-firecracker.yaml.tmpl"),
		map[string]string{
			"BUCKET_SCHEME":      e.microVMBucketScheme(),
			"ASSET_BUCKET_NAME":  prep.bucket,
			"FIRECRACKER_SHA256": prep.digests["firecracker"],
		},
		nil,
	)
	if err != nil {
		return err
	}
	if prep.jailerSHA != "" {
		url := fmt.Sprintf("%s://%s/%s/%s/%s", e.microVMBucketScheme(), prep.bucket, microvmAssetsPrefix, firecrackerArch, prep.jailerSHA)
		if rendered, err = addFirecrackerJailerAsset(rendered, url, prep.jailerSHA); err != nil {
			return err
		}
	}
	if err := e.Kube.ApplyBytes(ctx, rendered); err != nil {
		return err
	}
	log.Infof("Done. Installed cluster-wide firecracker SandboxConfig.")
	return nil
}

func decodeFirecrackerSandboxConfig(tmplPath string) (*atev1.SandboxConfig, error) {
	rendered, err := render.Template(
		tmplPath,
		map[string]string{
			"BUCKET_SCHEME":      "gs",
			"ASSET_BUCKET_NAME":  "placeholder",
			"FIRECRACKER_SHA256": firecrackerPlaceholderSHA256,
		},
		nil,
	)
	if err != nil {
		return nil, err
	}
	objs, err := kube.DecodeManifestBytes(rendered)
	if err != nil {
		return nil, err
	}
	if len(objs) != 1 {
		return nil, fmt.Errorf("%s decoded to %d objects, want 1", tmplPath, len(objs))
	}
	var sc atev1.SandboxConfig
	if err := k8sruntime.DefaultUnstructuredConverter.FromUnstructured(objs[0].Object, &sc); err != nil {
		return nil, fmt.Errorf("decoding %s: %w", tmplPath, err)
	}
	return &sc, nil
}

func requireFirecrackerArchAsset(tmplPath, verName, key string, assets map[string]atev1.AssetFile) (string, error) {
	af, ok := assets[key]
	if !ok || af.SHA256 == "" {
		return "", fmt.Errorf("%s default version %q arch %q missing sha256 for %q", tmplPath, verName, firecrackerArch, key)
	}
	wantSuffix := fmt.Sprintf("/%s/%s/%s", microvmAssetsPrefix, firecrackerArch, af.SHA256)
	if !strings.HasSuffix(af.URL, wantSuffix) {
		return "", fmt.Errorf("%s default version %q arch %q %q url %q does not end with %q", tmplPath, verName, firecrackerArch, key, af.URL, wantSuffix)
	}
	return af.SHA256, nil
}

func loadFirecrackerKataDigests(tmplPath string) (map[string]string, error) {
	sc, err := decodeFirecrackerSandboxConfig(tmplPath)
	if err != nil {
		return nil, err
	}
	defaultVer, ok := sc.Spec.DefaultVersionConfig()
	if !ok {
		return nil, fmt.Errorf("%s has no enabled version matching defaultVersion %q", tmplPath, sc.Spec.DefaultVersion)
	}
	archAssets, ok := defaultVer.Assets[firecrackerArch]
	if !ok {
		return nil, fmt.Errorf("%s default version %q has no assets for arch %q", tmplPath, defaultVer.Name, firecrackerArch)
	}
	if _, err := requireFirecrackerArchAsset(tmplPath, defaultVer.Name, "firecracker", archAssets); err != nil {
		return nil, err
	}
	for _, forbidden := range []string{"cloud-hypervisor", "virtiofsd"} {
		if _, present := archAssets[forbidden]; present {
			return nil, fmt.Errorf("%s default version %q arch %q must not define %q", tmplPath, defaultVer.Name, firecrackerArch, forbidden)
		}
	}

	files := make(map[string]string, len(firecrackerTemplateKataFiles))
	for tmplKey, fileName := range firecrackerTemplateKataFiles {
		sha, err := requireFirecrackerArchAsset(tmplPath, defaultVer.Name, tmplKey, archAssets)
		if err != nil {
			return nil, err
		}
		files[fileName] = sha
	}
	return files, nil
}

func firecrackerAssetStamp(kataVer, fcSHA string) string {
	return fmt.Sprintf("arch=%s\nkata=%s\nfirecracker=%s\n", firecrackerArch, kataVer, fcSHA)
}

func verifyFirecrackerAsset(outDir, name, wantSHA string) (string, error) {
	p := filepath.Join(outDir, name)
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("missing asset %s", p)
	}
	got, err := fileSHA256(p)
	if err != nil {
		return "", err
	}
	if wantSHA != "" && got != wantSHA {
		return "", fmt.Errorf("%s sha256 mismatch: got %s, want %s", name, got, wantSHA)
	}
	return got, nil
}

func kataFilesMatch(outDir string, kataDigests map[string]string) bool {
	for _, name := range []string{"vmlinux", "rootfs.img"} {
		want := kataDigests[name]
		if want == "" {
			return false
		}
		got, err := fileSHA256(filepath.Join(outDir, name))
		if err != nil || got != want {
			return false
		}
	}
	return true
}

func parseFirecrackerStamp(raw string) (arch, kataVer, fcSHA string) {
	for _, line := range strings.Split(raw, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "arch":
			arch = v
		case "kata":
			kataVer = v
		case "firecracker":
			fcSHA = v
		}
	}
	return arch, kataVer, fcSHA
}

func verifyStampedFirecrackerReuse(outDir string) error {
	fcPath := filepath.Join(outDir, "firecracker")
	if fi, err := os.Stat(fcPath); err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("missing %s/firecracker: supply --firecracker-binary or --firecracker-url", outDir)
	}
	raw, err := os.ReadFile(filepath.Join(outDir, assetStampFile))
	if err != nil {
		return fmt.Errorf("cached %s/firecracker has no valid %s stamp (%v): supply --firecracker-binary or --firecracker-url", outDir, assetStampFile, err)
	}
	arch, _, stampedSHA := parseFirecrackerStamp(string(raw))
	if arch != firecrackerArch || !isSHA256Hex(stampedSHA) {
		return fmt.Errorf("cached %s/%s has invalid stamp: supply --firecracker-binary or --firecracker-url", outDir, assetStampFile)
	}
	got, err := fileSHA256(fcPath)
	if err != nil {
		return err
	}
	if got != stampedSHA {
		return fmt.Errorf("cached %s/firecracker sha256 %s does not match %s (%s): supply --firecracker-binary or --firecracker-url", outDir, got, assetStampFile, stampedSHA)
	}
	return nil
}

func firecrackerSourcesNeeded(outDir string, opts FirecrackerOptions, kataDigests map[string]string) (needKata, needFC bool, err error) {
	needKata = !kataFilesMatch(outDir, kataDigests)
	needFC = opts.BinaryPath != "" || opts.BinaryURL != ""
	if !needFC {
		if err := verifyStampedFirecrackerReuse(outDir); err != nil {
			return false, false, err
		}
	}
	return needKata, needFC, nil
}

func (e *Env) populateFirecrackerAssets(ctx context.Context, releaseBaseURL, outDir, kataVer string, opts FirecrackerOptions, needKata, needFC bool) error {
	workDir, err := os.MkdirTemp(outDir, ".assemble-*")
	if err != nil {
		return fmt.Errorf("while creating temporary directory in %s: %w", outDir, err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	if needKata {
		baseURL := strings.TrimSuffix(releaseBaseURL, "/")
		kataURL := fmt.Sprintf("%s/kata-containers/kata-containers/releases/download/%s/kata-static-substrate-%s-%s.tar.zst",
			baseURL, kataVer, kataVer, firecrackerArch)
		log.Infof(">> Downloading kata-static-substrate %s (%s)...", kataVer, firecrackerArch)
		if err := downloadAndExtractFirecrackerKataAssets(ctx, kataURL, workDir, outDir); err != nil {
			return err
		}
	}
	if needFC {
		fcTmp := filepath.Join(workDir, "firecracker")
		if err := e.stageFirecrackerBinary(ctx, opts, fcTmp); err != nil {
			return err
		}
		if opts.SHA256 != "" {
			got, err := fileSHA256(fcTmp)
			if err != nil {
				return err
			}
			if got != opts.SHA256 {
				return fmt.Errorf("firecracker sha256 mismatch: got %s, want %s", got, opts.SHA256)
			}
		}
		if err := os.Rename(fcTmp, filepath.Join(outDir, "firecracker")); err != nil {
			return err
		}
	}
	return nil
}

func finalizeFirecrackerDigests(outDir, wantFCSHA string, kataDigests map[string]string) (map[string]string, error) {
	expected := map[string]string{
		"firecracker": wantFCSHA,
		"vmlinux":     kataDigests["vmlinux"],
		"rootfs.img":  kataDigests["rootfs.img"],
	}
	digests := make(map[string]string, len(firecrackerAssets))
	for _, f := range firecrackerAssets {
		want := expected[f]
		if f != "firecracker" && want == "" {
			return nil, fmt.Errorf("no pinned Firecracker digest for %s", f)
		}
		got, err := verifyFirecrackerAsset(outDir, f, want)
		if err != nil {
			return nil, fmt.Errorf("firecracker asset verification failed in %s: %w", outDir, err)
		}
		digests[f] = got
	}
	return digests, nil
}

func writeFirecrackerStamp(stampPath, kataVer, fcSHA string) error {
	wantStamp := firecrackerAssetStamp(kataVer, fcSHA)
	if got, err := os.ReadFile(stampPath); err == nil && string(got) == wantStamp {
		return nil
	}
	if err := os.WriteFile(stampPath, []byte(wantStamp), 0o644); err != nil {
		return fmt.Errorf("while writing %s: %w", stampPath, err)
	}
	return nil
}

func (e *Env) assembleFirecrackerAssets(ctx context.Context, releaseBaseURL, outDir, kataVer string, opts FirecrackerOptions, kataDigests map[string]string) (map[string]string, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, fmt.Errorf("while creating %s: %w", outDir, err)
	}

	needKata, needFC, err := firecrackerSourcesNeeded(outDir, opts, kataDigests)
	if err != nil {
		return nil, err
	}
	stampPath := filepath.Join(outDir, assetStampFile)
	if needKata || needFC {
		_ = os.Remove(stampPath)
		if err := e.populateFirecrackerAssets(ctx, releaseBaseURL, outDir, kataVer, opts, needKata, needFC); err != nil {
			return nil, err
		}
	}

	digests, err := finalizeFirecrackerDigests(outDir, opts.SHA256, kataDigests)
	if err != nil {
		return nil, err
	}
	if err := writeFirecrackerStamp(stampPath, kataVer, digests["firecracker"]); err != nil {
		return nil, err
	}
	log.Infof(">> Firecracker assets assembled in %s.", outDir)
	return digests, nil
}

func fetchHTTPBody(ctx context.Context, url string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("while downloading %s: %w", url, err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("while downloading %s: unexpected HTTP status %s", url, resp.Status)
	}
	return resp.Body, nil
}

func resolveKataArchiveLink(links map[string]string, archivePath string) string {
	resolved := archivePath
	for range 8 {
		target, ok := links[resolved]
		if !ok {
			break
		}
		resolved = target
	}
	return resolved
}

func installKataAssetFile(workDir, outDir, archivePath, resolved, outName string) error {
	src := filepath.Join(workDir, filepath.FromSlash(resolved))
	if fi, err := os.Stat(src); err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("while resolving %s in kata archive: missing regular file %s", archivePath, resolved)
	}
	if err := os.Chmod(src, 0o644); err != nil {
		return err
	}
	return os.Rename(src, filepath.Join(outDir, outName))
}

func downloadAndExtractFirecrackerKataAssets(ctx context.Context, kataURL, workDir, outDir string) error {
	body, err := fetchHTTPBody(ctx, kataURL)
	if err != nil {
		return err
	}
	defer body.Close()

	links, err := extractKataTarZst(ctx, body, workDir)
	if err != nil {
		return fmt.Errorf("while extracting %s: %w", kataURL, err)
	}

	// Only kernel and rootfs are extracted; Firecracker does not use virtiofsd.
	for _, item := range []struct {
		archivePath string
		outName     string
	}{
		{archivePath: kataKernelSymlink, outName: "vmlinux"},
		{archivePath: kataRootfsImage, outName: "rootfs.img"},
	} {
		resolved := resolveKataArchiveLink(links, item.archivePath)
		if err := installKataAssetFile(workDir, outDir, item.archivePath, resolved, item.outName); err != nil {
			return err
		}
	}
	return nil
}

func isFirecrackerArchiveURL(rawURL string) bool {
	urlPath := strings.SplitN(rawURL, "?", 2)[0]
	return strings.HasSuffix(urlPath, ".tgz") || strings.HasSuffix(urlPath, ".tar.gz")
}

func (e *Env) gcloudProjectFlag() []string {
	if e.Cfg != nil && e.Cfg.ProjectID != "" {
		return []string{"--project=" + e.Cfg.ProjectID}
	}
	return nil
}

func (e *Env) stageFirecrackerBinary(ctx context.Context, opts FirecrackerOptions, dstPath string) error {
	if opts.BinaryPath != "" {
		return copyRegularExecutable(opts.BinaryPath, dstPath)
	}
	if strings.HasPrefix(opts.BinaryURL, "gs://") {
		return e.stageFirecrackerFromGCS(ctx, opts.BinaryURL, dstPath)
	}
	if isFirecrackerArchiveURL(opts.BinaryURL) {
		return downloadAndExtractFirecrackerTarGz(ctx, opts.BinaryURL, dstPath)
	}
	return downloadToFile(ctx, opts.BinaryURL, dstPath, 0o755)
}

func (e *Env) stageFirecrackerFromGCS(ctx context.Context, gcsURL, dstPath string) error {
	if _, err := exec.LookPath("gcloud"); err != nil {
		return fmt.Errorf("'gcloud' is required to download %s but was not found in PATH: %w", gcsURL, err)
	}
	tmpPath := dstPath + ".download"
	defer func() { _ = os.Remove(tmpPath) }()

	args := append(append([]string{"storage", "cp"}, e.gcloudProjectFlag()...), gcsURL, tmpPath)
	if err := e.runCmd(ctx, nil, "gcloud", args...); err != nil {
		return fmt.Errorf("while downloading %s from GCS: %w", gcsURL, err)
	}
	if isFirecrackerArchiveURL(gcsURL) {
		return extractFirecrackerTarGzFile(ctx, tmpPath, dstPath)
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return err
	}
	return os.Rename(tmpPath, dstPath)
}

func extractFirecrackerTarGzFile(ctx context.Context, archivePath, dstPath string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	return extractFirecrackerTarGz(ctx, f, dstPath)
}

func copyRegularExecutable(srcPath, dstPath string) error {
	fi, err := os.Stat(srcPath)
	if err != nil {
		return fmt.Errorf("while stat-ing %s: %w", srcPath, err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("firecracker binary %s is not a regular file", srcPath)
	}
	f, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer f.Close()
	return writeStreamToFile(dstPath, 0o755, f)
}

func downloadAndExtractFirecrackerTarGz(ctx context.Context, archiveURL, dstPath string) error {
	body, err := fetchHTTPBody(ctx, archiveURL)
	if err != nil {
		return err
	}
	defer body.Close()
	return extractFirecrackerTarGz(ctx, body, dstPath)
}

func isFirecrackerTarBinary(hdr *tar.Header) bool {
	if hdr.Typeflag != tar.TypeReg {
		return false
	}
	base := path.Base(hdr.Name)
	return base == "firecracker" || (strings.HasPrefix(base, "firecracker-") && strings.HasSuffix(base, "-x86_64"))
}

func extractFirecrackerTarGz(ctx context.Context, r io.Reader, dstPath string) error {
	gzr, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("creating gzip reader: %w", err)
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			return fmt.Errorf("firecracker archive contains no x86_64 firecracker binary")
		}
		if err != nil {
			return err
		}
		if isFirecrackerTarBinary(hdr) {
			return writeStreamToFile(dstPath, 0o755, tr)
		}
	}
}

func (e *Env) waitRustfsEndpoint(ctx context.Context, ns string) (node, endpoint string, err error) {
	timeout := e.Cfg.WaitTimeout(MicroVMStageTimeout)
	if err := e.Kube.RolloutStatus(ctx, kube.KindDeployment, ns, "rustfs", timeout); err != nil {
		return "", "", err
	}
	if err := e.Kube.WaitJobComplete(ctx, ns, "rustfs-bucket-init", timeout); err != nil {
		return "", "", err
	}
	node, err = e.rustfsNodeName(ctx, ns)
	if err != nil {
		return "", "", err
	}
	svc, err := e.Kube.Typed.CoreV1().Services(ns).Get(ctx, "rustfs", metav1.GetOptions{})
	if err != nil {
		return "", "", fmt.Errorf("while getting service %s/rustfs: %w", ns, err)
	}
	if svc.Spec.ClusterIP == "" || svc.Spec.ClusterIP == corev1.ClusterIPNone {
		return "", "", fmt.Errorf("service %s/rustfs has no ClusterIP", ns)
	}
	return node, "http://" + net.JoinHostPort(svc.Spec.ClusterIP, "9000"), nil
}

func rustfsDockerArgs(node, endpoint string, args ...string) []string {
	return append([]string{
		"run", "--rm", "-i",
		"--network", "container:" + node,
		"-e", "AWS_ACCESS_KEY_ID=rustfsadmin",
		"-e", "AWS_SECRET_ACCESS_KEY=rustfsadmin",
		"-e", "AWS_REGION=us-east-1",
		"-e", "AWS_ENDPOINT_URL=" + endpoint,
		rustfsAWSCLIImage,
	}, args...)
}

func (e *Env) ensureRustfsBucket(ctx context.Context, node, endpoint, bucket string) error {
	if bucket == defaultKindMicroVMBucket {
		return nil
	}
	if _, err := e.runCmdOutput(ctx, "docker", rustfsDockerArgs(node, endpoint, "s3api", "head-bucket", "--bucket", bucket)...); err == nil {
		return nil
	}
	if err := e.runCmd(ctx, nil, "docker", rustfsDockerArgs(node, endpoint, "s3api", "create-bucket", "--bucket", bucket)...); err != nil {
		return fmt.Errorf("while creating bucket %s in rustfs: %w", bucket, err)
	}
	return nil
}

func (e *Env) uploadFirecrackerFileToRustfs(ctx context.Context, node, endpoint, outDir, bucket, file, key string) error {
	f, err := os.Open(filepath.Join(outDir, file))
	if err != nil {
		return err
	}
	defer f.Close()
	dst := fmt.Sprintf("s3://%s/%s", bucket, key)
	if err := e.runCmd(ctx, f, "docker", rustfsDockerArgs(node, endpoint, "s3", "cp", "-", dst)...); err != nil {
		return fmt.Errorf("while uploading %s/%s to rustfs: %w", firecrackerArch, file, err)
	}
	return nil
}

func (e *Env) stageFirecrackerAssetsToRustfs(ctx context.Context, bucket string, digests map[string]string) error {
	node, endpoint, err := e.waitRustfsEndpoint(ctx, e.Namespace())
	if err != nil {
		return err
	}
	if err := e.ensureRustfsBucket(ctx, node, endpoint, bucket); err != nil {
		return err
	}

	prefixURL := fmt.Sprintf("s3://%s/%s/", bucket, microvmAssetsPrefix)
	lsOut, _ := e.runCmdOutput(ctx, "docker", rustfsDockerArgs(node, endpoint, "s3", "ls", "--recursive", prefixURL)...)
	existing := fieldsSet(lsOut)

	outDir := e.Cfg.Path("bin", firecrackerAssetsDir, firecrackerArch)
	for _, f := range firecrackerAssets {
		sha := digests[f]
		key := fmt.Sprintf("%s/%s/%s", microvmAssetsPrefix, firecrackerArch, sha)
		if existing[key] {
			log.Infof("   %s/%s (%s) already in s3://%s; skipping.", firecrackerArch, f, sha, bucket)
			continue
		}
		log.Infof("   %s/%s -> %s", firecrackerArch, f, key)
		if err := e.uploadFirecrackerFileToRustfs(ctx, node, endpoint, outDir, bucket, f, key); err != nil {
			return err
		}
	}
	return e.runCmd(ctx, nil, "docker", rustfsDockerArgs(node, endpoint, "s3", "ls", "--recursive", prefixURL)...)
}

func (e *Env) stageFirecrackerAssetsToGCS(ctx context.Context, bucket string, digests map[string]string) error {
	projectFlag := e.gcloudProjectFlag()

	prefixURL := fmt.Sprintf("gs://%s/%s/", bucket, microvmAssetsPrefix)
	lsArgs := append(append([]string{"storage", "ls", "--recursive"}, projectFlag...), prefixURL)
	lsOut, _ := e.runCmdOutput(ctx, "gcloud", lsArgs...)
	existing := fieldsSet(lsOut)

	outDir := e.Cfg.Path("bin", firecrackerAssetsDir, firecrackerArch)
	for _, f := range firecrackerAssets {
		sha := digests[f]
		dst := fmt.Sprintf("gs://%s/%s/%s/%s", bucket, microvmAssetsPrefix, firecrackerArch, sha)
		if existing[dst] {
			log.Infof("   %s/%s (%s) already in gs://%s; skipping.", firecrackerArch, f, sha, bucket)
			continue
		}
		log.Infof("   %s/%s -> %s", firecrackerArch, f, dst)
		args := append(append([]string{"storage", "cp"}, projectFlag...), filepath.Join(outDir, f), dst)
		if err := e.runCmd(ctx, nil, "gcloud", args...); err != nil {
			return fmt.Errorf("while uploading %s/%s to GCS: %w", firecrackerArch, f, err)
		}
	}
	return e.runCmd(ctx, nil, "gcloud", lsArgs...)
}

// stageJailerToGCS uploads the jailer binary to the asset bucket under its
// digest and returns the digest.
func (e *Env) stageJailerToGCS(ctx context.Context, bucket, path string) (string, error) {
	sha, err := fileSHA256(path)
	if err != nil {
		return "", err
	}
	dst := fmt.Sprintf("gs://%s/%s/%s/%s", bucket, microvmAssetsPrefix, firecrackerArch, sha)
	log.Infof("   %s/jailer -> %s", firecrackerArch, dst)
	args := append(append([]string{"storage", "cp"}, e.gcloudProjectFlag()...), path, dst)
	if err := e.runCmd(ctx, nil, "gcloud", args...); err != nil {
		return "", fmt.Errorf("while uploading the jailer to GCS: %w", err)
	}
	return sha, nil
}

// addFirecrackerJailerAsset adds the jailer asset to every version of the
// rendered firecracker SandboxConfig.
func addFirecrackerJailerAsset(rendered []byte, url, sha string) ([]byte, error) {
	var obj map[string]any
	if err := yaml.Unmarshal(rendered, &obj); err != nil {
		return nil, fmt.Errorf("parsing the firecracker SandboxConfig: %w", err)
	}
	spec, _ := obj["spec"].(map[string]any)
	versions, _ := spec["versions"].([]any)
	if len(versions) == 0 {
		return nil, fmt.Errorf("the firecracker SandboxConfig has no versions")
	}
	for _, v := range versions {
		ver, _ := v.(map[string]any)
		assets, _ := ver["assets"].(map[string]any)
		arch, _ := assets[firecrackerArch].(map[string]any)
		if arch == nil {
			return nil, fmt.Errorf("the firecracker SandboxConfig has no %s assets", firecrackerArch)
		}
		arch["jailer"] = map[string]any{"url": url, "sha256": sha}
	}
	return yaml.Marshal(obj)
}
