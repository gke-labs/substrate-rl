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
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/yaml"

	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"go.ate.dev/substrate/cmd/ate-setup/internal/config"
	"go.ate.dev/substrate/cmd/ate-setup/internal/kube"
	"go.ate.dev/substrate/cmd/ate-setup/internal/render"
)

func buildFirecrackerTarGz(t *testing.T, entries []tarTestEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			mode = 0o755
		}
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: e.typeflag,
			Size:     int64(len(e.body)),
			Mode:     mode,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if e.typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func fakeRustfsObjects() []runtime.Object {
	replicas := int32(1)
	return []runtime.Object{
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "rustfs", Namespace: "ate-system", Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
			Status: appsv1.DeploymentStatus{
				ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1,
			},
		},
		&batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Name: "rustfs-bucket-init", Namespace: "ate-system"},
			Status:     batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "rustfs-0", Namespace: "ate-system", Labels: map[string]string{"app": "rustfs"}},
			Spec:       corev1.PodSpec{NodeName: "kind-control-plane"},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "rustfs", Namespace: "ate-system"},
			Spec:       corev1.ServiceSpec{ClusterIP: "10.96.0.10"},
		},
	}
}

func fakeFirecrackerApplyKube(t *testing.T, typed ...runtime.Object) (*kube.Client, *[]*unstructured.Unstructured) {
	t.Helper()
	cs := fake.NewClientset(typed...)
	cs.Fake.Resources = []*metav1.APIResourceList{
		{GroupVersion: "apiextensions.k8s.io/v1", APIResources: []metav1.APIResource{
			{Name: "customresourcedefinitions", Kind: "CustomResourceDefinition"},
		}},
		{GroupVersion: "admissionregistration.k8s.io/v1", APIResources: []metav1.APIResource{
			{Name: "validatingadmissionpolicies", Kind: "ValidatingAdmissionPolicy"},
			{Name: "validatingadmissionpolicybindings", Kind: "ValidatingAdmissionPolicyBinding"},
		}},
		{GroupVersion: "ate.dev/v1", APIResources: []metav1.APIResource{
			{Name: "sandboxconfigs", Kind: "SandboxConfig"},
		}},
	}
	// Seed existing CRDs so EnsureCRDs takes its fast no-op path.
	var existingCRDs []runtime.Object
	for _, name := range []string{"csidriverconfigs.ate.dev", "sandboxconfigs.ate.dev", "workerpools.ate.dev"} {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("apiextensions.k8s.io/v1")
		u.SetKind("CustomResourceDefinition")
		u.SetName(name)
		existingCRDs = append(existingCRDs, u)
	}
	dc := dynamicfake.NewSimpleDynamicClient(clientgoscheme.Scheme, existingCRDs...)
	var applied []*unstructured.Unstructured
	dc.PrependReactor("patch", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pa := action.(k8stesting.PatchAction)
		obj := &unstructured.Unstructured{}
		if err := yaml.Unmarshal(pa.GetPatch(), &obj.Object); err != nil {
			return true, nil, err
		}
		applied = append(applied, obj)
		return true, obj, nil
	})
	return kube.NewFromClients(nil, cs, dc, cs.Discovery()), &applied
}

func writeFakeCLI(t *testing.T, binDir, name, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func seedFirecrackerRoot(t *testing.T) (root, fcSrc string, kataDigests map[string]string) {
	t.Helper()
	root = t.TempDir()
	realRoot := repoRoot(t)
	// Copy only the manifests DeployFirecrackerSandboxConfig reads.
	manifestDir := filepath.Join(root, "manifests", "ate-install")
	if err := os.MkdirAll(filepath.Join(manifestDir, "generated"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		"sandboxconfig-firecracker.yaml.tmpl",
		"sandboxconfig-validation.yaml",
		"generated/ate.dev_sandboxconfigs.yaml",
	} {
		data, err := os.ReadFile(filepath.Join(realRoot, "manifests", "ate-install", rel))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(manifestDir, rel), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Replace Kata digests in the copied template with small local test files so
	// prepareFirecrackerDeps exercises the full flow without hitting GitHub.
	vmlinuxBody, rootfsBody := "test-vmlinux-bytes", "test-rootfs-bytes"
	kataDigests = map[string]string{
		"vmlinux":    sha256HexString(vmlinuxBody),
		"rootfs.img": sha256HexString(rootfsBody),
	}
	realDigests, err := loadFirecrackerKataDigests(filepath.Join(manifestDir, "sandboxconfig-firecracker.yaml.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	rawTmpl, err := os.ReadFile(filepath.Join(manifestDir, "sandboxconfig-firecracker.yaml.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	patched := strings.NewReplacer(
		realDigests["vmlinux"], kataDigests["vmlinux"],
		realDigests["rootfs.img"], kataDigests["rootfs.img"],
	).Replace(string(rawTmpl))
	if err := os.WriteFile(filepath.Join(manifestDir, "sandboxconfig-firecracker.yaml.tmpl"), []byte(patched), 0o644); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(root, "bin", firecrackerAssetsDir, firecrackerArch)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "vmlinux"), []byte(vmlinuxBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "rootfs.img"), []byte(rootfsBody), 0o644); err != nil {
		t.Fatal(err)
	}
	fcSrc = filepath.Join(t.TempDir(), "firecracker")
	if err := os.WriteFile(fcSrc, []byte("test-firecracker-bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root, fcSrc, kataDigests
}

func TestFirecrackerOptionsValidate(t *testing.T) {
	validSHA := sha256HexString("fc")
	for _, tc := range []struct {
		name    string
		opts    FirecrackerOptions
		wantErr bool
	}{
		{name: "empty uses cached binary", opts: FirecrackerOptions{}},
		{name: "local binary", opts: FirecrackerOptions{BinaryPath: "/tmp/firecracker"}},
		{name: "url with valid sha", opts: FirecrackerOptions{BinaryURL: "https://example.com/fc", SHA256: validSHA}},
		{name: "gs url with valid sha", opts: FirecrackerOptions{BinaryURL: "gs://bucket/firecracker", SHA256: validSHA}},
		{name: "both path and url rejected", opts: FirecrackerOptions{BinaryPath: "/a", BinaryURL: "https://b"}, wantErr: true},
		{name: "file scheme url rejected", opts: FirecrackerOptions{BinaryURL: "file:///etc/passwd"}, wantErr: true},
		{name: "ftp scheme url rejected", opts: FirecrackerOptions{BinaryURL: "ftp://example.com/fc"}, wantErr: true},
		{name: "url without host rejected", opts: FirecrackerOptions{BinaryURL: "https:///fc"}, wantErr: true},
		{name: "short sha rejected", opts: FirecrackerOptions{BinaryPath: "/a", SHA256: "deadbeef"}, wantErr: true},
		{name: "uppercase sha rejected", opts: FirecrackerOptions{BinaryPath: "/a", SHA256: strings.ToUpper(validSHA)}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.opts.Validate()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate() = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestFirecrackerSandboxConfigTemplate(t *testing.T) {
	tmplPath := filepath.Join(repoRoot(t), firecrackerSandboxConfigTemplate)
	kataDigests, err := loadFirecrackerKataDigests(tmplPath)
	if err != nil {
		t.Fatalf("loadFirecrackerKataDigests(%s) = %v", tmplPath, err)
	}

	// Kata kernel and rootfs digests must match sandboxconfig-microvm.yaml.tmpl for amd64.
	chvDigests, err := loadMicroVMAssetDigests(filepath.Join(repoRoot(t), microvmSandboxConfigTemplate))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"vmlinux", "rootfs.img"} {
		if kataDigests[file] != chvDigests["amd64"][file] {
			t.Errorf("%s digest = %q, want %q (matching microvm amd64)", file, kataDigests[file], chvDigests["amd64"][file])
		}
	}

	fcSHA := sha256HexString("firecracker-v1.19")
	rendered, err := render.Template(tmplPath, map[string]string{
		"BUCKET_SCHEME":      "s3",
		"ASSET_BUCKET_NAME":  defaultKindMicroVMBucket,
		"FIRECRACKER_SHA256": fcSHA,
	}, nil)
	if err != nil {
		t.Fatalf("render.Template() = %v", err)
	}
	if strings.Contains(string(rendered), "${") {
		t.Errorf("rendered manifest still has unexpanded placeholder:\n%s", rendered)
	}
	objs, err := kube.DecodeManifestBytes(rendered)
	if err != nil {
		t.Fatalf("DecodeManifestBytes() = %v", err)
	}
	wantGVK := atev1.GroupVersion.WithKind("SandboxConfig")
	if len(objs) != 1 || objs[0].GroupVersionKind() != wantGVK || objs[0].GetName() != firecrackerSandboxConfigName {
		t.Errorf("decoded = %v, want single %v/%s", objs, wantGVK, firecrackerSandboxConfigName)
	}
	if objs[0].GetAnnotations()[atev1.SandboxConfigClassDefaultAnnotation] == "true" {
		t.Errorf("firecracker SandboxConfig must not set %s=true", atev1.SandboxConfigClassDefaultAnnotation)
	}
}

func TestLoadFirecrackerKataDigestsErrors(t *testing.T) {
	validSHA := sha256HexString("x")
	cases := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name:    "multiple objects",
			yaml:    "apiVersion: ate.dev/v1\nkind: SandboxConfig\nmetadata:\n  name: a\n---\napiVersion: ate.dev/v1\nkind: SandboxConfig\nmetadata:\n  name: b\n",
			wantErr: "want 1",
		},
		{
			name:    "missing default version",
			yaml:    "apiVersion: ate.dev/v1\nkind: SandboxConfig\nmetadata:\n  name: fc\nspec:\n  sandboxClass: microvm\n  defaultVersion: v9\n  versions:\n  - name: v1\n",
			wantErr: "no enabled version",
		},
		{
			name:    "missing amd64 arch",
			yaml:    "apiVersion: ate.dev/v1\nkind: SandboxConfig\nmetadata:\n  name: fc\nspec:\n  sandboxClass: microvm\n  defaultVersion: v1\n  versions:\n  - name: v1\n    assets:\n      arm64: {}\n",
			wantErr: "no assets for arch",
		},
		{
			name:    "forbidden virtiofsd key",
			yaml:    "apiVersion: ate.dev/v1\nkind: SandboxConfig\nmetadata:\n  name: fc\nspec:\n  sandboxClass: microvm\n  defaultVersion: v1\n  versions:\n  - name: v1\n    assets:\n      amd64:\n        firecracker:\n          url: gs://b/microvm-assets/amd64/" + validSHA + "\n          sha256: " + validSHA + "\n        virtiofsd:\n          url: gs://b/microvm-assets/amd64/" + validSHA + "\n          sha256: " + validSHA + "\n",
			wantErr: "must not define \"virtiofsd\"",
		},
		{
			name:    "bad url suffix",
			yaml:    "apiVersion: ate.dev/v1\nkind: SandboxConfig\nmetadata:\n  name: fc\nspec:\n  sandboxClass: microvm\n  defaultVersion: v1\n  versions:\n  - name: v1\n    assets:\n      amd64:\n        firecracker:\n          url: gs://b/wrong/path\n          sha256: " + validSHA + "\n",
			wantErr: "does not end with",
		},
		{
			name:    "missing kata-kernel",
			yaml:    "apiVersion: ate.dev/v1\nkind: SandboxConfig\nmetadata:\n  name: fc\nspec:\n  sandboxClass: microvm\n  defaultVersion: v1\n  versions:\n  - name: v1\n    assets:\n      amd64:\n        firecracker:\n          url: gs://b/microvm-assets/amd64/" + validSHA + "\n          sha256: " + validSHA + "\n",
			wantErr: "missing sha256",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "sc.yaml.tmpl")
			if err := os.WriteFile(p, []byte(tc.yaml), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := loadFirecrackerKataDigests(p)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("loadFirecrackerKataDigests() = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestAssembleFirecrackerAssetsLocalBinary(t *testing.T) {
	silenceStepLog(t)

	const fcBody = "fake-firecracker-v1.19-binary"
	fcSrc := filepath.Join(t.TempDir(), "firecracker")
	if err := os.WriteFile(fcSrc, []byte(fcBody), 0o755); err != nil {
		t.Fatal(err)
	}

	kataDigests := map[string]string{
		"vmlinux":    sha256HexString("fake-kernel-bytes"),
		"rootfs.img": sha256HexString("fake-rootfs-bytes"),
	}
	archive := validKataSubstrateArchive(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/kata-containers/kata-containers/releases/download/"+defaultKataVersion+"/kata-static-substrate-"+defaultKataVersion+"-amd64.tar.zst" {
			_, _ = w.Write(archive)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	outDir := t.TempDir()
	digests, err := (&Env{}).assembleFirecrackerAssets(t.Context(), srv.URL, outDir, defaultKataVersion, FirecrackerOptions{BinaryPath: fcSrc}, kataDigests)
	if err != nil {
		t.Fatalf("assembleFirecrackerAssets() = %v", err)
	}
	if digests["firecracker"] != sha256HexString(fcBody) {
		t.Errorf("firecracker digest = %q, want %q", digests["firecracker"], sha256HexString(fcBody))
	}
	if _, err := os.Stat(filepath.Join(outDir, "virtiofsd")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("virtiofsd should not be staged in Firecracker asset dir, stat err = %v", err)
	}
	fi, err := os.Stat(filepath.Join(outDir, "firecracker"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		t.Errorf("firecracker mode = %v, want executable bit set", fi.Mode())
	}
	stamp, err := os.ReadFile(filepath.Join(outDir, assetStampFile))
	if err != nil {
		t.Fatal(err)
	}
	if want := firecrackerAssetStamp(defaultKataVersion, sha256HexString(fcBody)); string(stamp) != want {
		t.Errorf("stamp = %q, want %q", stamp, want)
	}
}

func TestAssembleFirecrackerAssetsFromTarGzURLAndRawURL(t *testing.T) {
	silenceStepLog(t)

	const fcBody = "fake-firecracker-release-tarball-bin"
	const rawBody = "fake-firecracker-raw-bin"
	fcTgz := buildFirecrackerTarGz(t, []tarTestEntry{
		{name: "release-v1.19.0-x86_64/", typeflag: tar.TypeDir},
		{name: "release-v1.19.0-x86_64/jailer-v1.19.0-x86_64", typeflag: tar.TypeReg, body: "jailer"},
		{name: "release-v1.19.0-x86_64/firecracker-v1.19.0-x86_64", typeflag: tar.TypeReg, body: fcBody},
	})
	emptyTgz := buildFirecrackerTarGz(t, []tarTestEntry{
		{name: "release-v1.19.0-x86_64/jailer-v1.19.0-x86_64", typeflag: tar.TypeReg, body: "jailer"},
	})
	kataArchive := validKataSubstrateArchive(t)
	kataHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/kata-containers/kata-containers/releases/download/" + defaultKataVersion + "/kata-static-substrate-" + defaultKataVersion + "-amd64.tar.zst":
			kataHits++
			_, _ = w.Write(kataArchive)
		case "/firecracker-v1.19.0-x86_64.tgz":
			_, _ = w.Write(fcTgz)
		case "/empty.tgz":
			_, _ = w.Write(emptyTgz)
		case "/firecracker-raw":
			_, _ = w.Write([]byte(rawBody))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	kataDigests := map[string]string{
		"vmlinux":    sha256HexString("fake-kernel-bytes"),
		"rootfs.img": sha256HexString("fake-rootfs-bytes"),
	}
	outDir := t.TempDir()
	opts := FirecrackerOptions{
		BinaryURL: srv.URL + "/firecracker-v1.19.0-x86_64.tgz",
		SHA256:    sha256HexString(fcBody),
	}
	env := &Env{}
	if _, err := env.assembleFirecrackerAssets(t.Context(), srv.URL, outDir, defaultKataVersion, opts, kataDigests); err != nil {
		t.Fatalf("assembleFirecrackerAssets() = %v", err)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "firecracker"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != fcBody {
		t.Errorf("firecracker bytes = %q, want %q", got, fcBody)
	}

	// Re-running with cached Kata files skips re-downloading kata-static-substrate.
	if _, err := env.assembleFirecrackerAssets(t.Context(), srv.URL, outDir, defaultKataVersion, FirecrackerOptions{SHA256: opts.SHA256}, kataDigests); err != nil {
		t.Fatalf("second assembleFirecrackerAssets() = %v", err)
	}
	if kataHits != 1 {
		t.Errorf("kata downloads = %d, want 1", kataHits)
	}

	// Raw binary URL also works.
	if _, err := env.assembleFirecrackerAssets(t.Context(), srv.URL, outDir, defaultKataVersion, FirecrackerOptions{BinaryURL: srv.URL + "/firecracker-raw"}, kataDigests); err != nil {
		t.Fatalf("raw url assembleFirecrackerAssets() = %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(outDir, "firecracker")); string(got) != rawBody {
		t.Errorf("raw firecracker = %q, want %q", got, rawBody)
	}

	// Archive missing binary and HTTP 404 both fail cleanly.
	if err := downloadAndExtractFirecrackerTarGz(t.Context(), srv.URL+"/empty.tgz", filepath.Join(t.TempDir(), "fc")); err == nil {
		t.Error("empty.tgz succeeded, want missing binary error")
	}
	if err := downloadAndExtractFirecrackerTarGz(t.Context(), srv.URL+"/missing.tgz", filepath.Join(t.TempDir(), "fc")); err == nil {
		t.Error("404 tgz succeeded, want HTTP error")
	}
	if err := extractFirecrackerTarGz(t.Context(), bytes.NewReader([]byte("not-gzip")), filepath.Join(t.TempDir(), "fc")); err == nil {
		t.Error("bad gzip succeeded, want error")
	}
}

func TestAssembleFirecrackerAssetsFromGCSURL(t *testing.T) {
	silenceStepLog(t)

	const rawBody = "fake-gcs-raw-firecracker"
	const tgzBody = "fake-gcs-tgz-firecracker"
	fixtures := t.TempDir()
	rawFile := filepath.Join(fixtures, "raw-fc")
	if err := os.WriteFile(rawFile, []byte(rawBody), 0o644); err != nil {
		t.Fatal(err)
	}
	tgzFile := filepath.Join(fixtures, "fc.tgz")
	tgzBytes := buildFirecrackerTarGz(t, []tarTestEntry{
		{name: "release-v1.19.0-x86_64/firecracker-v1.19.0-x86_64", typeflag: tar.TypeReg, body: tgzBody},
	})
	if err := os.WriteFile(tgzFile, tgzBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	binDir := t.TempDir()
	callsFile := filepath.Join(t.TempDir(), "gcloud-calls.txt")
	script := "#!/bin/sh\necho \"$*\" >> " + callsFile + "\nsrc=\"\"\ndst=\"\"\nfor arg in \"$@\"; do\n  src=\"$dst\"\n  dst=\"$arg\"\ndone\ncase \"$src\" in\n  *raw-fc) cp " + rawFile + " \"$dst\" ;;\n  *.tgz|*.tar.gz) cp " + tgzFile + " \"$dst\" ;;\n  *) exit 1 ;;\nesac\n"
	writeFakeCLI(t, binDir, "gcloud", script)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	outDir := t.TempDir()
	for name, body := range map[string]string{"vmlinux": "k", "rootfs.img": "r"} {
		if err := os.WriteFile(filepath.Join(outDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	kataDigests := map[string]string{"vmlinux": sha256HexString("k"), "rootfs.img": sha256HexString("r")}

	envWithProject := &Env{Cfg: &config.Config{Root: t.TempDir(), ProjectID: "proj-1"}}
	rawOpts := FirecrackerOptions{BinaryURL: "gs://shared-bucket/fc/raw-fc", SHA256: sha256HexString(rawBody)}
	if _, err := envWithProject.assembleFirecrackerAssets(t.Context(), "http://unused", outDir, "4.3.1", rawOpts, kataDigests); err != nil {
		t.Fatalf("raw gs:// assembleFirecrackerAssets() = %v", err)
	}
	fi, err := os.Stat(filepath.Join(outDir, "firecracker"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		t.Errorf("firecracker mode = %v, want executable bit set", fi.Mode())
	}

	envNoProject := &Env{}
	for _, url := range []string{"gs://shared-bucket/fc/firecracker.tgz", "gs://shared-bucket/fc/firecracker.tar.gz"} {
		opts := FirecrackerOptions{BinaryURL: url, SHA256: sha256HexString(tgzBody)}
		if _, err := envNoProject.assembleFirecrackerAssets(t.Context(), "http://unused", outDir, "4.3.1", opts, kataDigests); err != nil {
			t.Fatalf("%s assembleFirecrackerAssets() = %v", url, err)
		}
		got, err := os.ReadFile(filepath.Join(outDir, "firecracker"))
		if err != nil || string(got) != tgzBody {
			t.Fatalf("%s staged = %q (err=%v), want %q", url, got, err, tgzBody)
		}
	}

	calls, err := os.ReadFile(callsFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), "storage cp --project=proj-1 gs://shared-bucket/fc/raw-fc ") {
		t.Errorf("missing expected project-scoped gcloud cp in:\n%s", calls)
	}
	if !strings.Contains(string(calls), "storage cp gs://shared-bucket/fc/firecracker.tgz ") {
		t.Errorf("missing expected unscoped gcloud cp in:\n%s", calls)
	}

	if err := envNoProject.stageFirecrackerFromGCS(t.Context(), "gs://shared-bucket/fc/missing", filepath.Join(t.TempDir(), "fc")); err == nil || !strings.Contains(err.Error(), "from GCS") {
		t.Errorf("failed gcloud cp err = %v, want 'from GCS'", err)
	}
	if err := extractFirecrackerTarGzFile(t.Context(), filepath.Join(t.TempDir(), "missing.tgz"), filepath.Join(t.TempDir(), "fc")); err == nil {
		t.Error("extractFirecrackerTarGzFile(missing) succeeded, want error")
	}

	t.Setenv("PATH", t.TempDir())
	if err := envNoProject.stageFirecrackerFromGCS(t.Context(), "gs://shared-bucket/fc/raw-fc", filepath.Join(t.TempDir(), "fc")); err == nil || !strings.Contains(err.Error(), "'gcloud' is required") {
		t.Errorf("missing gcloud err = %v, want gcloud required error", err)
	}
}

func TestAssembleFirecrackerAssetsErrors(t *testing.T) {
	silenceStepLog(t)

	outDir := t.TempDir()
	kataDigests := map[string]string{"vmlinux": sha256HexString("k"), "rootfs.img": sha256HexString("r")}

	// Missing firecracker with neither path nor url.
	if _, err := (&Env{}).assembleFirecrackerAssets(t.Context(), "http://unused", outDir, "4.3.1", FirecrackerOptions{}, kataDigests); err == nil || !strings.Contains(err.Error(), "supply --firecracker-binary") {
		t.Fatalf("missing binary err = %v, want supply hint", err)
	}

	// Non-regular BinaryPath rejected.
	if err := copyRegularExecutable(t.TempDir(), filepath.Join(t.TempDir(), "fc")); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("directory BinaryPath err = %v, want not a regular file", err)
	}

	// Digest mismatch fails before renaming onto outDir/firecracker and without writing stamp.
	fcSrc := filepath.Join(t.TempDir(), "firecracker")
	if err := os.WriteFile(fcSrc, []byte("actual-bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"vmlinux": "k", "rootfs.img": "r"} {
		if err := os.WriteFile(filepath.Join(outDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	opts := FirecrackerOptions{BinaryPath: fcSrc, SHA256: sha256HexString("different-bytes")}
	if _, err := (&Env{}).assembleFirecrackerAssets(t.Context(), "http://unused", outDir, defaultKataVersion, opts, kataDigests); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("mismatch err = %v, want sha256 mismatch", err)
	}
	if _, statErr := os.Stat(filepath.Join(outDir, "firecracker")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("rejected binary was moved into outDir/firecracker despite digest mismatch: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(outDir, assetStampFile)); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("stamp written despite digest mismatch: %v", statErr)
	}
	// Subsequent reuse run without flags must fail rather than publish anything.
	if _, err := (&Env{}).assembleFirecrackerAssets(t.Context(), "http://unused", outDir, defaultKataVersion, FirecrackerOptions{}, kataDigests); err == nil {
		t.Errorf("reuse after rejected binary unexpectedly succeeded")
	}

	// An unstamped or tampered outDir/firecracker must be rejected on reuse.
	if err := os.WriteFile(filepath.Join(outDir, "firecracker"), []byte("unverified-bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Env{}).assembleFirecrackerAssets(t.Context(), "http://unused", outDir, defaultKataVersion, FirecrackerOptions{}, kataDigests); err == nil || !strings.Contains(err.Error(), assetStampFile) {
		t.Fatalf("unstamped reuse err = %v, want stamp error", err)
	}
	if err := os.WriteFile(filepath.Join(outDir, assetStampFile), []byte(firecrackerAssetStamp(defaultKataVersion, sha256HexString("other-bytes"))), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Env{}).assembleFirecrackerAssets(t.Context(), "http://unused", outDir, defaultKataVersion, FirecrackerOptions{}, kataDigests); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("mismatched stamp reuse err = %v, want mismatch error", err)
	}

	// Empty Kata digests map rejected.
	if _, err := finalizeFirecrackerDigests(outDir, "", nil); err == nil {
		t.Error("finalizeFirecrackerDigests(nil) succeeded, want error")
	}
	// Missing asset file rejected.
	if _, err := verifyFirecrackerAsset(t.TempDir(), "firecracker", ""); err == nil {
		t.Error("verifyFirecrackerAsset(missing) succeeded, want error")
	}

	// Missing Kata file in archive rejected.
	if err := installKataAssetFile(t.TempDir(), t.TempDir(), kataKernelSymlink, "missing", "vmlinux"); err == nil {
		t.Error("installKataAssetFile(missing) succeeded, want error")
	}
}

func TestStageFirecrackerAssetsToGCS(t *testing.T) {
	silenceStepLog(t)

	digests := map[string]string{
		"firecracker": sha256HexString("fc"),
		"vmlinux":     sha256HexString("vmlinux"),
		"rootfs.img":  sha256HexString("rootfs"),
	}
	root := t.TempDir()
	binDir := t.TempDir()
	callsFile := filepath.Join(t.TempDir(), "gcloud-calls.txt")
	existingObj := "gs://test-bucket-assets/" + microvmAssetsPrefix + "/amd64/" + digests["vmlinux"]
	writeFakeCLI(t, binDir, "gcloud", "#!/bin/sh\necho \"$*\" >> "+callsFile+"\nif [ \"$2\" = \"ls\" ]; then\n  echo \""+existingObj+"\"\nfi\n")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	dir := filepath.Join(root, "bin", firecrackerAssetsDir, firecrackerArch)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range firecrackerAssets {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	env := &Env{Cfg: &config.Config{Root: root, BucketName: "test-bucket", ProjectID: "proj-1"}}
	if err := env.stageFirecrackerAssetsToGCS(t.Context(), "test-bucket-assets", digests); err != nil {
		t.Fatalf("stageFirecrackerAssetsToGCS() = %v", err)
	}
	gotBytes, err := os.ReadFile(callsFile)
	if err != nil {
		t.Fatal(err)
	}
	got := string(gotBytes)
	for _, f := range firecrackerAssets {
		src := filepath.Join(dir, f)
		dst := "gs://test-bucket-assets/" + microvmAssetsPrefix + "/amd64/" + digests[f]
		want := "storage cp --project=proj-1 " + src + " " + dst
		if dst == existingObj {
			if strings.Contains(got, want) {
				t.Errorf("existing object %q was re-uploaded:\n%s", dst, got)
			}
			continue
		}
		if !strings.Contains(got, want) {
			t.Errorf("missing expected upload %q in:\n%s", want, got)
		}
	}
}

func TestStageFirecrackerAssetsToRustfs(t *testing.T) {
	silenceStepLog(t)

	digests := map[string]string{
		"firecracker": sha256HexString("fc"),
		"vmlinux":     sha256HexString("vmlinux"),
		"rootfs.img":  sha256HexString("rootfs"),
	}
	root := t.TempDir()
	binDir := t.TempDir()
	callsFile := filepath.Join(t.TempDir(), "docker-calls.txt")
	existingKey := microvmAssetsPrefix + "/amd64/" + digests["rootfs.img"]
	writeFakeCLI(t, binDir, "docker", "#!/bin/sh\necho \"$*\" >> "+callsFile+"\ncase \"$*\" in\n  *\"head-bucket\"*) exit 1 ;;\n  *\"s3 ls --recursive\"*) echo \"2026-10-28 00:00:00 123 "+existingKey+"\" ;;\nesac\n")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	dir := filepath.Join(root, "bin", firecrackerAssetsDir, firecrackerArch)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range firecrackerAssets {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cs := fake.NewClientset(fakeRustfsObjects()...)
	env := &Env{
		Cfg:  &config.Config{Root: root, Kind: true},
		Kube: kube.NewFromClients(nil, cs, nil, cs.Discovery()),
	}
	// Non-default bucket exercises head-bucket miss -> create-bucket.
	if err := env.stageFirecrackerAssetsToRustfs(t.Context(), "custom-bucket", digests); err != nil {
		t.Fatalf("stageFirecrackerAssetsToRustfs() = %v", err)
	}

	gotBytes, err := os.ReadFile(callsFile)
	if err != nil {
		t.Fatal(err)
	}
	got := string(gotBytes)
	if !strings.Contains(got, "s3api create-bucket --bucket custom-bucket") {
		t.Errorf("expected create-bucket call, got:\n%s", got)
	}
	for _, f := range firecrackerAssets {
		key := microvmAssetsPrefix + "/amd64/" + digests[f]
		want := "s3 cp - s3://custom-bucket/" + key
		if key == existingKey {
			if strings.Contains(got, want) {
				t.Errorf("existing object %q was re-uploaded:\n%s", key, got)
			}
			continue
		}
		if !strings.Contains(got, want) {
			t.Errorf("missing expected upload %q in:\n%s", want, got)
		}
	}
}

func TestDeployFirecrackerSandboxConfigEndToEnd(t *testing.T) {
	silenceStepLog(t)

	for _, tc := range []struct {
		name       string
		kind       bool
		bucket     string
		wantScheme string
		wantBucket string
		cliName    string
	}{
		{name: "kind rustfs", kind: true, wantScheme: "s3", wantBucket: defaultKindMicroVMBucket, cliName: "docker"},
		{name: "non-kind gcs", kind: false, bucket: "my-bucket", wantScheme: "gs", wantBucket: "my-bucket-assets", cliName: "gcloud"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, fcSrc, _ := seedFirecrackerRoot(t)
			binDir := t.TempDir()
			writeFakeCLI(t, binDir, tc.cliName, "#!/bin/sh\nexit 0\n")
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

			var typed []runtime.Object
			if tc.kind {
				typed = fakeRustfsObjects()
			}
			kc, applied := fakeFirecrackerApplyKube(t, typed...)
			env := &Env{
				Cfg:  &config.Config{Root: root, Kind: tc.kind, BucketName: tc.bucket},
				Kube: kc,
			}
			if err := env.DeployFirecrackerSandboxConfig(t.Context(), FirecrackerOptions{BinaryPath: fcSrc}); err != nil {
				t.Fatalf("DeployFirecrackerSandboxConfig() = %v", err)
			}

			wantFCSHA := sha256HexString("test-firecracker-bin")
			wantURL := tc.wantScheme + "://" + tc.wantBucket + "/" + microvmAssetsPrefix + "/amd64/" + wantFCSHA
			var foundSC bool
			for _, obj := range *applied {
				if obj.GetKind() != "SandboxConfig" || obj.GetName() != firecrackerSandboxConfigName {
					continue
				}
				foundSC = true
				var sc atev1.SandboxConfig
				if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &sc); err != nil {
					t.Fatalf("decode applied SandboxConfig: %v", err)
				}
				fcAsset := sc.Spec.Versions[0].Assets["amd64"]["firecracker"]
				if fcAsset.SHA256 != wantFCSHA || fcAsset.URL != wantURL {
					t.Errorf("applied firecracker asset = %+v, want url=%q sha256=%q", fcAsset, wantURL, wantFCSHA)
				}
			}
			if !foundSC {
				t.Fatalf("SandboxConfig/%s was not applied; applied %d objects", firecrackerSandboxConfigName, len(*applied))
			}
		})
	}
}

func TestPrepareFirecrackerDepsErrors(t *testing.T) {
	silenceStepLog(t)

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	env := &Env{Cfg: &config.Config{Root: t.TempDir(), Kind: false}}
	if _, err := env.prepareFirecrackerDeps(canceledCtx, FirecrackerOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled ctx err = %v, want context.Canceled", err)
	}
	if _, err := env.prepareFirecrackerDeps(t.Context(), FirecrackerOptions{BinaryPath: "/a", BinaryURL: "https://b"}); err == nil {
		t.Error("invalid opts succeeded, want error")
	}
	if err := env.DeployFirecrackerSandboxConfig(t.Context(), FirecrackerOptions{}); err == nil || !strings.Contains(err.Error(), "BUCKET_NAME") {
		t.Errorf("non-kind missing bucket err = %v, want BUCKET_NAME", err)
	}
	if err := env.applyFirecrackerSandboxConfig(canceledCtx, &firecrackerPrepared{}); !errors.Is(err, context.Canceled) {
		t.Errorf("applyFirecrackerSandboxConfig canceled err = %v, want context.Canceled", err)
	}
}

func TestAddFirecrackerJailerAsset(t *testing.T) {
	in := []byte(`apiVersion: ate.dev/v1
kind: SandboxConfig
metadata:
  name: firecracker
spec:
  sandboxClass: microvm
  versions:
  - name: v1
    assets:
      amd64:
        firecracker:
          url: gs://b/microvm-assets/amd64/aaa
          sha256: aaa
`)
	out, err := addFirecrackerJailerAsset(in, "gs://b/microvm-assets/amd64/bbb", "bbb")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"jailer:", "url: gs://b/microvm-assets/amd64/bbb", "sha256: bbb", "url: gs://b/microvm-assets/amd64/aaa"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, err := addFirecrackerJailerAsset([]byte("spec: {versions: []}"), "u", "s"); err == nil {
		t.Error("no error for a config without versions")
	}
}
