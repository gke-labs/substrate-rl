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

// FORK-ONLY(substrate-rl): Docker-in-Docker in micro-VM actors.

package capabilities

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/internal/e2e"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/resources"
)

// TestPrivilegedContainer checks securityContext.privileged end to end: on
// micro-VM the container gets every capability and writable /proc/sys and
// /sys; a privileged container with a sidecar is rejected at admission; and a
// gVisor worker fails the actor with FAILED_PRECONDITION.
func TestPrivilegedContainer(t *testing.T) {
	e2e.RequirePreview(t, preview.GatePrivilegedContainers)
	if _, err := e2e.CheckEnv("KO_DOCKER_REPO"); err != nil {
		t.Fatalf("CheckEnv failed: %v", err)
	}
	ctx := context.Background()
	clients := e2e.GetClients()
	namespace := deployFixture(t, ctx, clients)

	src, err := clients.SubstrateAPI.GetActorTemplate(ctx, &ateapi.GetActorTemplateRequest{
		ActorTemplate: &ateapi.ObjectRef{Atespace: namespace, Name: "caps-default"},
	})
	if err != nil {
		t.Fatalf("GetActorTemplate caps-default: %v", err)
	}
	privileged := func(name string, sidecar bool) *ateapi.ActorTemplate {
		tmpl := &ateapi.ActorTemplate{
			Metadata:       &ateapi.ResourceMetadata{Atespace: namespace, Name: name},
			WorkerSelector: proto.Clone(src.GetWorkerSelector()).(*ateapi.Selector),
			Resources:      proto.Clone(src.GetResources()).(*ateapi.ResourceRequirements),
			SnapshotConfig: &ateapi.SnapshotConfig{
				StorageLocation:      src.GetSnapshotConfig().GetStorageLocation(),
				GoldenSnapshotConfig: &ateapi.GoldenSnapshotConfig{Mode: ateapi.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_DISABLED},
			},
		}
		main := proto.Clone(src.GetContainers()[0]).(*ateapi.Container)
		main.SecurityContext = &ateapi.SecurityContext{Privileged: true}
		tmpl.Containers = []*ateapi.Container{main}
		if sidecar {
			side := proto.Clone(src.GetContainers()[0]).(*ateapi.Container)
			side.Name = "sidecar"
			tmpl.Containers = append(tmpl.Containers, side)
		}
		return tmpl
	}

	t.Run("privileged with a sidecar is rejected at admission", func(t *testing.T) {
		_, err := clients.SubstrateAPI.CreateActorTemplate(ctx, &ateapi.CreateActorTemplateRequest{ActorTemplate: privileged("caps-privileged-sidecar", true)})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("CreateActorTemplate = %v, want InvalidArgument", err)
		}
	})

	const name = "caps-privileged"
	if _, err := clients.SubstrateAPI.CreateActorTemplate(ctx, &ateapi.CreateActorTemplateRequest{ActorTemplate: privileged(name, false)}); err != nil {
		t.Fatalf("CreateActorTemplate %s: %v", name, err)
	}
	t.Cleanup(func() {
		_, _ = clients.SubstrateAPI.DeleteActorTemplate(ctx, &ateapi.DeleteActorTemplateRequest{ActorTemplate: &ateapi.ObjectRef{Atespace: namespace, Name: name}})
	})
	actor := name + "-actor"

	if !e2e.IsMicroVM() {
		t.Run("gVisor fails the actor", func(t *testing.T) {
			if _, err := clients.SubstrateAPI.CreateActor(ctx, &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
				Metadata:      &ateapi.ResourceMetadata{Atespace: namespace, Name: actor},
				ActorTemplate: &ateapi.ObjectRef{Atespace: namespace, Name: name},
			}}); err != nil {
				t.Fatalf("CreateActor: %v", err)
			}
			t.Cleanup(func() {
				_, _ = clients.SubstrateAPI.DeleteActor(ctx, &ateapi.DeleteActorRequest{Actor: &ateapi.ObjectRef{Atespace: namespace, Name: actor}})
			})
			// The worker fails RunWorkload with FAILED_PRECONDITION; ate-api
			// reports the crashed resume with that error wrapped.
			_, err := e2e.ResumeActorAwaitCapacity(t, ctx, clients, &ateapi.ResumeActorRequest{Actor: &ateapi.ObjectRef{Atespace: namespace, Name: actor}})
			if err == nil || !strings.Contains(err.Error(), "code = FailedPrecondition") {
				t.Fatalf("ResumeActor = %v, want the worker's FailedPrecondition", err)
			}
		})
		return
	}

	t.Run("micro-VM gives the container the whole guest", func(t *testing.T) {
		createAndResumeActor(t, ctx, clients, namespace, name, actor)
		rc, err := e2e.NewRouterClient(t, ctx)
		if err != nil {
			t.Fatalf("NewRouterClient: %v", err)
		}
		defer rc.Close()

		got := probeCapabilities(t, ctx, rc, namespace, actor)
		if got.Error != "" {
			t.Fatalf("probe reported an error reading its capabilities: %s", got.Error)
		}
		for _, set := range []struct {
			name string
			caps []string
		}{{"bounding", got.Bounding}, {"effective", got.Effective}, {"permitted", got.Permitted}} {
			for _, c := range []string{"SYS_ADMIN", "MKNOD", "NET_RAW", "SYS_PTRACE"} {
				if !containsCap(set.caps, c) {
					t.Errorf("%s = %v, want the full set including %s", set.name, set.caps, c)
				}
			}
			if len(set.caps) < 41 {
				t.Errorf("%s has %d capabilities, want at least 41", set.name, len(set.caps))
			}
		}
		if len(got.Inheritable) != 0 {
			t.Errorf("inheritable = %v, want empty (CVE-2022-24769)", got.Inheritable)
		}
		// No read-only paths: uid 0 writes /proc/sys, which the default spec
		// makes read-only.
		if w := probeWrite(t, ctx, rc, namespace, actor, "/proc/sys/kernel/domainname", "privileged"); w["ok"] != "true" {
			t.Errorf("writing /proc/sys/kernel/domainname: %v, want success", w)
		}
		// /sys is writable: a write may fail for the file's own reasons, but
		// not because the mount is read-only.
		if w := probeWrite(t, ctx, rc, namespace, actor, "/sys/kernel/mm/transparent_hugepage/enabled", "never"); strings.Contains(w["error"], "read-only file system") {
			t.Errorf("writing below /sys: %q, want a writable /sys", w["error"])
		}
	})
}

// probeWrite runs the probe's /writefile with content on path.
func probeWrite(t *testing.T, ctx context.Context, rc *e2e.RouterClient, namespace, id, path, content string) map[string]string {
	t.Helper()
	resp, err := rc.Get(ctx, resources.ActorRef{Atespace: namespace, Name: id}, "/writefile?path="+url.QueryEscape(path)+"&content="+url.QueryEscape(content))
	if err != nil {
		t.Fatalf("GET /writefile for %q: %v", id, err)
	}
	defer resp.Body.Close()
	var out map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decoding /writefile for %q: %v", id, err)
	}
	return out
}

func containsCap(caps []string, c string) bool {
	for _, x := range caps {
		if x == c || x == "CAP_"+c {
			return true
		}
	}
	return false
}
