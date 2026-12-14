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

package capabilities

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/internal/e2e"
	"go.ate.dev/substrate/internal/resources"
)

// defaultCapabilities mirrors atelet's default set (cmd/atelet/oci.go). It is
// written out rather than imported so that changing the default is a deliberate
// two-place edit, and so this suite fails if the default silently drifts.
var defaultCapabilities = []string{"KILL", "NET_BIND_SERVICE", "AUDIT_WRITE"}

// capabilitiesResponse mirrors the probe's /capabilities payload.
type capabilitiesResponse struct {
	Bounding    []string `json:"bounding"`
	Effective   []string `json:"effective"`
	Permitted   []string `json:"permitted"`
	Inheritable []string `json:"inheritable"`
	Ambient     []string `json:"ambient"`
	NoNewPrivs  bool     `json:"noNewPrivs"`
	Error       string   `json:"error"`
}

// statResponse mirrors the probe's /stat payload.
type statResponse struct {
	Path  string `json:"path"`
	Mode  string `json:"mode"`
	Error string `json:"error"`
}

// TestActorCapabilities asserts that an ActorTemplate's securityContext is
// actually in force inside the sandbox, as the kernel reports it, not merely
// present in the OCI spec atelet writes. atelet does not spawn containers, so
// the spec being right and the sandbox applying it are separate claims; only
// this test covers the second. It checks capability sets, default /proc and
// /sys masking on microVM, and securityContext.procMount: PROC_MOUNT_TYPE_UNMASKED
// on both runtimes.
//
// It runs against whichever sandbox class E2E_SANDBOX_CLASS selects, so CI
// covers both gvisor and micro-VM from one suite.
func TestActorCapabilities(t *testing.T) {
	if _, err := e2e.CheckEnv("KO_DOCKER_REPO"); err != nil {
		t.Fatalf("CheckEnv failed: %v", err)
	}
	ctx := context.Background()
	clients := e2e.GetClients()

	namespace := deployFixture(t, ctx, clients)

	tests := []struct {
		name     string
		template string
		// want is the exact bounding set, in kernel bit order as the probe
		// reports it.
		want []string
		// unmasked is true when the template sets securityContext.procMount to
		// PROC_MOUNT_TYPE_UNMASKED.
		unmasked bool
	}{{
		name:     "no securityContext keeps the default set",
		template: "caps-default",
		want:     defaultCapabilities,
	}, {
		// Proves both halves at once: everything default was dropped, and only
		// the named capability came back.
		name:     "drop ALL plus add yields exactly the added capability",
		template: "caps-exact",
		want:     []string{"NET_BIND_SERVICE"},
	}, {
		// The golden bake in deployFixture is what proves port 80 binds without
		// NET_BIND_SERVICE; this row checks the restored actor still answers
		// with an empty set.
		name:     "drop ALL still binds port 80",
		template: "caps-none",
		want:     nil,
	}, {
		name:     "procMount UNMASKED unmasks /proc and /sys on microVM without changing capabilities",
		template: "caps-proc-unmasked",
		want:     defaultCapabilities,
		unmasked: true,
	}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actor := tt.template + "-actor"
			createAndResumeActor(t, ctx, clients, namespace, tt.template, actor)

			rc, err := e2e.NewRouterClient(t, ctx)
			if err != nil {
				t.Fatalf("NewRouterClient: %v", err)
			}
			defer rc.Close()

			got := probeCapabilities(t, ctx, rc, namespace, actor)
			if got.Error != "" {
				t.Fatalf("probe reported an error reading its capabilities: %s", got.Error)
			}

			// Bounding is the ceiling: no set can exceed it, so asserting it
			// exactly is what proves a dropped capability is truly gone rather
			// than merely inactive.
			assertSameCapabilities(t, "bounding", got.Bounding, tt.want)
			assertSameCapabilities(t, "effective", got.Effective, tt.want)
			assertSameCapabilities(t, "permitted", got.Permitted, tt.want)

			// Inheritable only applies on execve and would let a container that
			// drops to an unprivileged uid regain a capability (CVE-2022-24769);
			// ambient is not supported. Both must reach the guest empty.
			if len(got.Inheritable) != 0 {
				t.Errorf("inheritable = %v, want empty", got.Inheritable)
			}
			if len(got.Ambient) != 0 {
				t.Errorf("ambient = %v, want empty (ambient capabilities are not supported)", got.Ambient)
			}
			// Neither runtime sets no_new_privileges; gVisor runs with --allow-suid.
			if got.NoNewPrivs {
				t.Error("no_new_privs = 1, want 0")
			}

			const enoent = "no such file or directory"
			if tt.unmasked && e2e.IsMicroVM() {
				// With procMount UNMASKED on microVM, uid 0 can write /proc/sys
				// and none of the masked or read-only paths are mounted, while
				// /sys stays read-only.
				if got := probeFile(t, ctx, rc, namespace, actor, "/writefile", "/proc/sys/kernel/domainname"); got["error"] != "" || got["ok"] != "true" {
					t.Errorf("writing /proc/sys/kernel/domainname: got %v, want ok with no error", got)
				}
				if got := probeFile(t, ctx, rc, namespace, actor, "/readfile", "/proc/interrupts"); got["error"] != "" || got["content"] == "" {
					t.Errorf("reading /proc/interrupts = %q, error %q, want non-empty content", got["content"], got["error"])
				}
				kcore := probeStat(t, ctx, rc, namespace, actor, "/proc/kcore")
				if kcore.Error == "" {
					if !strings.HasPrefix(kcore.Mode, "-") {
						t.Errorf("stat /proc/kcore: mode %q, want regular file", kcore.Mode)
					}
				} else if !strings.Contains(kcore.Error, enoent) {
					t.Errorf("stat /proc/kcore: error %q, want empty or %q", kcore.Error, enoent)
				}
				mountinfo := probeFile(t, ctx, rc, namespace, actor, "/readfile", "/proc/self/mountinfo")
				if mountinfo["error"] != "" {
					t.Fatalf("reading /proc/self/mountinfo: %s", mountinfo["error"])
				}
				for _, masked := range []string{"/proc/kcore", "/proc/interrupts", "/proc/sys", "/proc/acpi", "/sys/firmware"} {
					if hasMountPoint(mountinfo["content"], masked) {
						t.Errorf("/proc/self/mountinfo contains mask mount on %s", masked)
					}
				}
				if got := probeFile(t, ctx, rc, namespace, actor, "/writefile", "/sys/firmware/x"); !strings.Contains(got["error"], "read-only file system") {
					t.Errorf("writing /sys/firmware/x: error %q, want read-only file system", got["error"])
				}
				return
			}

			// uid 0 must not write /proc/sys. gVisor's procfs makes this file
			// 0444. On microVM the container is root in the guest kernel, so
			// this relies on the read-only path.
			wantErr := "permission denied"
			if e2e.IsMicroVM() {
				wantErr = "read-only file system"
			}
			if got := probeFile(t, ctx, rc, namespace, actor, "/writefile", "/proc/sys/kernel/domainname"); !strings.Contains(got["error"], wantErr) {
				t.Errorf("writing /proc/sys/kernel/domainname: error %q, want %q", got["error"], wantErr)
			}

			if !e2e.IsMicroVM() {
				// gVisor applies none of the microVM masked or read-only paths,
				// so PROC_MOUNT_TYPE_UNMASKED produces the same results as default.
				if got := probeFile(t, ctx, rc, namespace, actor, "/readfile", "/proc/interrupts"); !strings.Contains(got["error"], enoent) {
					t.Errorf("reading /proc/interrupts: error %q, want %q", got["error"], enoent)
				}
				if kcore := probeStat(t, ctx, rc, namespace, actor, "/proc/kcore"); !strings.Contains(kcore.Error, enoent) {
					t.Errorf("stat /proc/kcore: mode %q error %q, want %q", kcore.Mode, kcore.Error, enoent)
				}
				if got := probeFile(t, ctx, rc, namespace, actor, "/writefile", "/sys/x"); !strings.Contains(got["error"], "read-only file system") {
					t.Errorf("writing /sys/x: error %q, want read-only file system", got["error"])
				}
				return
			}

			// On microVM, /proc/interrupts reads as empty only if the /dev/null
			// mask is in force, and /proc/kcore (when present in the guest
			// kernel) is masked by the /dev/null character device.
			if got := probeFile(t, ctx, rc, namespace, actor, "/readfile", "/proc/interrupts"); got["error"] != "" || got["content"] != "" {
				t.Errorf("reading /proc/interrupts = %q, error %q, want empty content", got["content"], got["error"])
			}
			if kcore := probeStat(t, ctx, rc, namespace, actor, "/proc/kcore"); kcore.Error == "" && !strings.Contains(kcore.Mode, "c") {
				t.Errorf("stat /proc/kcore: mode %q, want character device (/dev/null mask)", kcore.Mode)
			}

			// The mask hides /sys/firmware's contents: acpi on amd64,
			// devicetree on arm64.
			for _, p := range []string{"/sys/firmware/acpi", "/sys/firmware/devicetree"} {
				if got := probeFile(t, ctx, rc, namespace, actor, "/readfile", p); !strings.Contains(got["error"], enoent) {
					t.Errorf("reading %s: error %q, want %q", p, got["error"], enoent)
				}
			}
			// The mask is read-only. Without ro, nr_inodes=1 gives ENOSPC.
			// Unmasked /sys also gives EROFS, which the check above rules
			// out.
			if got := probeFile(t, ctx, rc, namespace, actor, "/writefile", "/sys/firmware/x"); !strings.Contains(got["error"], "read-only file system") {
				t.Errorf("writing /sys/firmware/x: error %q, want read-only file system", got["error"])
			}
			// /proc/acpi is a read-only mask on amd64, and missing on arm64,
			// which has no ACPI. Unmasked, procfs gives permission denied.
			if got := probeFile(t, ctx, rc, namespace, actor, "/writefile", "/proc/acpi/x"); !strings.Contains(got["error"], "read-only file system") && !strings.Contains(got["error"], enoent) {
				t.Errorf("writing /proc/acpi/x: error %q, want read-only file system or %q", got["error"], enoent)
			}
			// These have no mask because the guest kernel lacks them. A
			// kernel that adds them must fail here.
			for _, dir := range []string{"/proc/asound", "/proc/scsi", "/sys/devices/virtual/powercap"} {
				if got := probeFile(t, ctx, rc, namespace, actor, "/readfile", dir); !strings.Contains(got["error"], enoent) {
					t.Errorf("reading %s: error %q, want %q", dir, got["error"], enoent)
				}
			}
		})
	}
}

// assertSameCapabilities compares two capability sets irrespective of order.
func assertSameCapabilities(t *testing.T, set string, got, want []string) {
	t.Helper()
	g := slices.Clone(got)
	w := slices.Clone(want)
	slices.Sort(g)
	slices.Sort(w)
	if !slices.Equal(g, w) {
		t.Errorf("%s capability set = %v, want %v", set, g, w)
	}
}

// deployFixture installs the fixture for the sandbox class under test and
// returns its atespace (which also names the namespace it created, carrying
// the class suffix so the gVisor and micro-VM lanes never share one). Every
// template is golden-snapshotted when this returns; a template whose
// container cannot start — for example because a needed capability was
// dropped — fails the deploy with the template's error message rather than
// timing out per subtest.
func deployFixture(t *testing.T, ctx context.Context, clients *e2e.Clients) string {
	t.Helper()
	atespace, _ := e2e.DeploySubstrateFixture(t, ctx, clients, e2e.SubstrateFixtureManifests{
		Pool:     "internal/e2e/fixtures/capabilities/capabilities.yaml.tmpl",
		Template: "internal/e2e/fixtures/capabilities/capabilities-templates.yaml.tmpl",
	}, "capabilities", nil)
	return atespace
}

func createAndResumeActor(t *testing.T, ctx context.Context, clients *e2e.Clients, namespace, template, id string) {
	t.Helper()
	if _, err := clients.SubstrateAPI.CreateActor(ctx, &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
		Metadata:      &ateapi.ResourceMetadata{Atespace: namespace, Name: id},
		ActorTemplate: &ateapi.ObjectRef{Atespace: namespace, Name: template},
	}}); err != nil {
		t.Fatalf("CreateActor %q: %v", id, err)
	}
	t.Cleanup(func() {
		// DeleteActor requires the actor to be suspended.
		_, _ = clients.SubstrateAPI.SuspendActor(ctx, &ateapi.SuspendActorRequest{Actor: &ateapi.ObjectRef{Atespace: namespace, Name: id}})
		_, _ = clients.SubstrateAPI.DeleteActor(ctx, &ateapi.DeleteActorRequest{Actor: &ateapi.ObjectRef{Atespace: namespace, Name: id}})
	})

	if _, err := e2e.ResumeActorAwaitCapacity(t, ctx, clients, &ateapi.ResumeActorRequest{
		Actor: &ateapi.ObjectRef{Atespace: namespace, Name: id},
	}); err != nil {
		t.Fatalf("ResumeActor %q: %v", id, err)
	}
}

func probeCapabilities(t *testing.T, ctx context.Context, rc *e2e.RouterClient, namespace, id string) capabilitiesResponse {
	t.Helper()
	resp, err := rc.Get(ctx, resources.ActorRef{Atespace: namespace, Name: id}, "/capabilities")
	if err != nil {
		t.Fatalf("GET /capabilities for %q: %v", id, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET /capabilities for %q: status %d, body %q", id, resp.StatusCode, body)
	}
	var out capabilitiesResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decoding /capabilities for %q: %v", id, err)
	}
	return out
}

// probeFile runs the probe's /readfile or /writefile on path and returns its
// response.
func probeFile(t *testing.T, ctx context.Context, rc *e2e.RouterClient, namespace, id, endpoint, path string) map[string]string {
	t.Helper()
	resp, err := rc.Get(ctx, resources.ActorRef{Atespace: namespace, Name: id}, endpoint+"?path="+url.QueryEscape(path))
	if err != nil {
		t.Fatalf("GET %s for %q: %v", endpoint, id, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET %s for %q: status %d, body %q", endpoint, id, resp.StatusCode, body)
	}
	var out map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decoding %s for %q: %v", endpoint, id, err)
	}
	return out
}

// probeStat runs the probe's /stat on path and returns its response.
func probeStat(t *testing.T, ctx context.Context, rc *e2e.RouterClient, namespace, id, path string) statResponse {
	t.Helper()
	resp, err := rc.Get(ctx, resources.ActorRef{Atespace: namespace, Name: id}, "/stat?path="+url.QueryEscape(path))
	if err != nil {
		t.Fatalf("GET /stat for %q: %v", id, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET /stat for %q: status %d, body %q", id, resp.StatusCode, body)
	}
	var out statResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decoding /stat for %q: %v", id, err)
	}
	return out
}

// hasMountPoint reports whether a Linux /proc/self/mountinfo document contains
// a mount at target (field 5 of each line).
func hasMountPoint(mountinfo, target string) bool {
	for line := range strings.SplitSeq(mountinfo, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 5 && fields[4] == target {
			return true
		}
	}
	return false
}
