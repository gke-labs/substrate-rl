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

// FORK-ONLY(substrate-rl): checks the Lean 4 AuthzModel golden table against
// the embedded OpenFGA model.fga, Authorizer (with CheckCache), checkCache,
// scopeCanonicalObject, defaultRPCPermissions, and AteletAuthorizer.

package authz

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"github.com/openfga/language/pkg/go/transformer"
	"github.com/openfga/openfga/pkg/storage"
	"github.com/openfga/openfga/pkg/storage/cache/keys"
	"github.com/openfga/openfga/pkg/storage/storagewrappers"
	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/cmd/ateapi/internal/ateletauth/ateletauthtest"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/installdefaults"
	"go.ate.dev/substrate/internal/principal"
	"go.ate.dev/substrate/internal/resources"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
)

const leanAuthzGoldenPath = "testdata/rl_authz_model.golden.json"

type leanAuthzGolden struct {
	SchemaVersion              int                `json:"schema_version"`
	AllTypes                   []string           `json:"all_types"`
	NonCanRelations            []leanTypeRelation `json:"non_can_relations"`
	NonScopeCacheableRelations []leanTypeRelation `json:"non_scope_cacheable_relations"`
	BootstrapOwners            []string           `json:"bootstrap_owners"`
	SystemPrincipals           struct {
		Controller       string `json:"controller"`
		EgressGateway    string `json:"egress_gateway"`
		IngressRouter    string `json:"ingress_router"`
		APIServerSidecar string `json:"api_server_sidecar"`
	} `json:"system_principals"`
	StoredTuples     []modelTuple          `json:"stored_tuples"`
	Principals       []leanPrincipal       `json:"principals"`
	ScopePermissions []leanScopePermission `json:"scope_permissions"`
	ScopeEdgeCases   []leanScopeEdgeCase   `json:"scope_edge_cases"`
	SplitTTLCases    []leanSplitTTLCase    `json:"split_ttl_cases"`
	Checks           []leanCheckRow        `json:"checks"`
	AteletCases      []leanAteletCase      `json:"atelet_cases"`
	CacheCases       []leanCacheCase       `json:"cache_cases"`
}

type leanTypeRelation struct {
	ObjectType string `json:"object_type"`
	Relation   string `json:"relation"`
}

type leanSplitTTLCase struct {
	TotalNS       int64 `json:"total_ns"`
	ScopeTTLNS    int64 `json:"scope_ttl_ns"`
	IteratorTTLNS int64 `json:"iterator_ttl_ns"`
}

type leanPrincipal struct {
	Label    string `json:"label"`
	Type     string `json:"type"`
	ID       string `json:"id"`
	AuthKind string `json:"auth_kind"`
}

type leanScopePermission struct {
	ObjectType        string `json:"object_type"`
	Relation          string `json:"relation"`
	SampleObject      string `json:"sample_object"`
	ScopeClass        string `json:"scope_class"`
	Mode              string `json:"mode"`
	ScopeObj          string `json:"scope_obj"`
	Exact             bool   `json:"exact"`
	NonScopeCacheable bool   `json:"non_scope_cacheable"`
}

type leanScopeEdgeCase struct {
	Relation          string `json:"relation"`
	Object            string `json:"object"`
	ScopeObj          string `json:"scope_obj"`
	Exact             bool   `json:"exact"`
	NonScopeCacheable bool   `json:"non_scope_cacheable"`
}

type leanCheckRow struct {
	Principal string `json:"principal"`
	Object    string `json:"object"`
	Relation  string `json:"relation"`
	Allowed   bool   `json:"allowed"`
}

type leanAteletCase struct {
	RuleAteletByNode bool   `json:"rule_atelet_by_node"`
	Configured       bool   `json:"configured"`
	Caller           string `json:"caller"`
	CertAuth         string `json:"cert_auth"`
	ValidActorRef    bool   `json:"valid_actor_ref"`
	LocatorErr       bool   `json:"locator_err"`
	ActorHost        string `json:"actor_host"`
	Decision         string `json:"decision"`
}

type leanCacheCase struct {
	Name    string `json:"name"`
	Hit     bool   `json:"hit"`
	Stale   bool   `json:"stale"`
	Payload bool   `json:"payload"`
}

func loadLeanAuthzGolden(t *testing.T) *leanAuthzGolden {
	t.Helper()
	raw, err := os.ReadFile(leanAuthzGoldenPath)
	if err != nil {
		t.Fatalf("reading %s: %v", leanAuthzGoldenPath, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var g leanAuthzGolden
	if err := dec.Decode(&g); err != nil {
		t.Fatalf("decoding %s: %v", leanAuthzGoldenPath, err)
	}
	if g.SchemaVersion != 1 {
		t.Fatalf("%s: schema_version = %d, want 1", leanAuthzGoldenPath, g.SchemaVersion)
	}
	if len(g.Checks) == 0 || len(g.ScopePermissions) == 0 || len(g.NonCanRelations) == 0 ||
		len(g.NonScopeCacheableRelations) == 0 || len(g.SplitTTLCases) == 0 ||
		len(g.AteletCases) == 0 || len(g.CacheCases) == 0 {
		t.Fatalf("%s: missing required rows", leanAuthzGoldenPath)
	}
	return &g
}

func indexLeanPrincipals(t *testing.T, rows []leanPrincipal) map[string]leanPrincipal {
	t.Helper()
	out := make(map[string]leanPrincipal, len(rows))
	for _, p := range rows {
		if _, dup := out[p.Label]; dup {
			t.Fatalf("duplicate golden principal label %q", p.Label)
		}
		switch p.Type {
		case "user":
			if p.AuthKind != principal.KindMTLS && p.AuthKind != principal.KindJWT {
				t.Fatalf("principal %q: unknown user auth_kind %q", p.Label, p.AuthKind)
			}
		case "node":
			if p.AuthKind != "" {
				t.Fatalf("principal %q: node auth_kind = %q, want empty", p.Label, p.AuthKind)
			}
		default:
			t.Fatalf("principal %q: unknown type %q", p.Label, p.Type)
		}
		out[p.Label] = p
	}
	return out
}

func scopeModeOf(scopeObj string, exact bool) string {
	if scopeObj == "" {
		return "bypass"
	}
	if exact {
		return "exact"
	}
	return "probe"
}

func sampleRPCRequests() map[string][]any {
	spaceRef := &ateapi.ObjectRef{Name: "team-a"}
	actorRef := &ateapi.ObjectRef{Atespace: "team-a", Name: "actor-1"}
	actorMeta := &ateapi.ResourceMetadata{Atespace: "team-a", Name: "actor-1"}
	tmplRef := &ateapi.ObjectRef{Atespace: "team-a", Name: "tmpl-1"}
	tagRef := &ateapi.ObjectRef{Atespace: "team-a", Name: "tag-1"}
	volRef := &ateapi.ObjectRef{Atespace: "team-a", Name: "vol-1"}
	workerRef := &ateapi.ObjectRef{Name: "w-1"}
	csiRef := &ateapi.ObjectRef{Name: "csi-1"}
	evcRef := &ateapi.ObjectRef{Name: "evc-1"}

	return map[string][]any{
		ateapi.Control_CreateAtespace_FullMethodName: {&ateapi.CreateAtespaceRequest{}},
		ateapi.Control_ListAtespaces_FullMethodName:  {&ateapi.ListAtespacesRequest{}},
		ateapi.Control_GetAtespace_FullMethodName:    {&ateapi.GetAtespaceRequest{Atespace: spaceRef}},
		ateapi.Control_DeleteAtespace_FullMethodName: {&ateapi.DeleteAtespaceRequest{Atespace: spaceRef}},

		ateapi.Control_GetGlobalAccessPolicy_FullMethodName:      {&ateapi.GetGlobalAccessPolicyRequest{}},
		ateapi.Control_CreateGlobalAccessPolicy_FullMethodName:   {&ateapi.CreateGlobalAccessPolicyRequest{}},
		ateapi.Control_UpdateGlobalAccessPolicy_FullMethodName:   {&ateapi.UpdateGlobalAccessPolicyRequest{}},
		ateapi.Control_GetAtespaceAccessPolicy_FullMethodName:    {&ateapi.GetAtespaceAccessPolicyRequest{Atespace: spaceRef}},
		ateapi.Control_CreateAtespaceAccessPolicy_FullMethodName: {&ateapi.CreateAtespaceAccessPolicyRequest{Atespace: spaceRef}},
		ateapi.Control_UpdateAtespaceAccessPolicy_FullMethodName: {&ateapi.UpdateAtespaceAccessPolicyRequest{Atespace: spaceRef}},
		ateapi.Control_DeleteAtespaceAccessPolicy_FullMethodName: {&ateapi.DeleteAtespaceAccessPolicyRequest{Atespace: spaceRef}},

		ateapi.Control_CreateActorTemplate_FullMethodName: {&ateapi.CreateActorTemplateRequest{
			ActorTemplate: &ateapi.ActorTemplate{Metadata: &ateapi.ResourceMetadata{Atespace: "team-a", Name: "tmpl-1"}},
		}},
		ateapi.Control_GetActorTemplate_FullMethodName: {&ateapi.GetActorTemplateRequest{ActorTemplate: tmplRef}},
		ateapi.Control_ListActorTemplates_FullMethodName: {
			&ateapi.ListActorTemplatesRequest{},
			&ateapi.ListActorTemplatesRequest{Atespace: "team-a"},
		},
		ateapi.Control_DeleteActorTemplate_FullMethodName: {&ateapi.DeleteActorTemplateRequest{ActorTemplate: tmplRef}},

		ateapi.Control_CreateActor_FullMethodName: {&ateapi.CreateActorRequest{
			Actor: &ateapi.Actor{Metadata: actorMeta, ActorTemplate: tmplRef, SourceTag: tagRef},
		}},
		ateapi.Control_GetActor_FullMethodName: {&ateapi.GetActorRequest{Actor: actorRef}},
		ateapi.Control_ListActors_FullMethodName: {
			&ateapi.ListActorsRequest{},
			&ateapi.ListActorsRequest{Atespace: "team-a"},
		},
		ateapi.Control_UpdateActor_FullMethodName: {&ateapi.UpdateActorRequest{
			Actor: &ateapi.Actor{Metadata: actorMeta, ActorTemplate: tmplRef},
		}},
		ateapi.Control_DeleteActor_FullMethodName:  {&ateapi.DeleteActorRequest{Actor: actorRef}},
		ateapi.Control_ResumeActor_FullMethodName:  {&ateapi.ResumeActorRequest{Actor: actorRef}},
		ateapi.Control_SuspendActor_FullMethodName: {&ateapi.SuspendActorRequest{Actor: actorRef}},
		ateapi.Control_RevertActor_FullMethodName:  {&ateapi.RevertActorRequest{Actor: actorRef}},

		ateapi.Control_GetActorEgressPolicy_FullMethodName:    {&ateapi.GetActorEgressPolicyRequest{Actor: actorRef}},
		ateapi.Control_CreateActorEgressPolicy_FullMethodName: {&ateapi.CreateActorEgressPolicyRequest{Actor: actorRef}},
		ateapi.Control_UpdateActorEgressPolicy_FullMethodName: {&ateapi.UpdateActorEgressPolicyRequest{Actor: actorRef}},
		ateapi.Control_DeleteActorEgressPolicy_FullMethodName: {&ateapi.DeleteActorEgressPolicyRequest{Actor: actorRef}},

		ateapi.Control_CreateWorker_FullMethodName: {&ateapi.CreateWorkerRequest{}},
		ateapi.Control_ListWorkers_FullMethodName:  {&ateapi.ListWorkersRequest{}},
		ateapi.Control_GetWorker_FullMethodName:    {&ateapi.GetWorkerRequest{Worker: workerRef}},
		ateapi.Control_UpdateWorker_FullMethodName: {&ateapi.UpdateWorkerRequest{
			Worker: &ateapi.Worker{Metadata: &ateapi.ResourceMetadata{Name: "w-1"}},
		}},
		ateapi.Control_DeleteWorker_FullMethodName:               {&ateapi.DeleteWorkerRequest{Worker: workerRef}},
		ateapi.Control_DrainWorker_FullMethodName:                {&ateapi.DrainWorkerRequest{Worker: workerRef}},
		ateapi.Control_MarkWorkerAvailable_FullMethodName:        {&ateapi.MarkWorkerAvailableRequest{Worker: workerRef}},
		ateapi.Control_MarkWorkerUnavailable_FullMethodName:      {&ateapi.MarkWorkerUnavailableRequest{Worker: workerRef}},
		ateapi.Control_ListWorkerActorAssignments_FullMethodName: {&ateapi.ListWorkerActorAssignmentsRequest{Worker: workerRef}},

		ateapi.Control_CreateCsiDriver_FullMethodName: {&ateapi.CreateCsiDriverRequest{}},
		ateapi.Control_ListCsiDrivers_FullMethodName:  {&ateapi.ListCsiDriversRequest{}},
		ateapi.Control_GetCsiDriver_FullMethodName:    {&ateapi.GetCsiDriverRequest{CsiDriver: csiRef}},
		ateapi.Control_UpdateCsiDriver_FullMethodName: {&ateapi.UpdateCsiDriverRequest{
			CsiDriver: &ateapi.CsiDriver{Metadata: &ateapi.ResourceMetadata{Name: "csi-1"}},
		}},
		ateapi.Control_DeleteCsiDriver_FullMethodName: {&ateapi.DeleteCsiDriverRequest{CsiDriver: csiRef}},

		ateapi.Control_CreateExternalVolumeClass_FullMethodName: {&ateapi.CreateExternalVolumeClassRequest{}},
		ateapi.Control_ListExternalVolumeClasses_FullMethodName: {&ateapi.ListExternalVolumeClassesRequest{}},
		ateapi.Control_GetExternalVolumeClass_FullMethodName:    {&ateapi.GetExternalVolumeClassRequest{ExternalVolumeClass: evcRef}},
		ateapi.Control_DeleteExternalVolumeClass_FullMethodName: {&ateapi.DeleteExternalVolumeClassRequest{ExternalVolumeClass: evcRef}},

		ateapi.Control_MintActorJwt_FullMethodName:         {&ateapi.MintActorJwtRequest{Actor: actorRef}},
		ateapi.Control_MintActorCertificate_FullMethodName: {&ateapi.MintActorCertificateRequest{Actor: actorRef}},

		ateapi.Control_CreateTag_FullMethodName: {&ateapi.CreateTagRequest{
			Tag: &ateapi.Tag{SourceActor: actorRef},
		}},
		ateapi.Control_GetTag_FullMethodName: {&ateapi.GetTagRequest{Tag: tagRef}},
		ateapi.Control_ListTags_FullMethodName: {
			&ateapi.ListTagsRequest{},
			&ateapi.ListTagsRequest{Atespace: "team-a"},
		},
		ateapi.Control_UpdateTag_FullMethodName: {&ateapi.UpdateTagRequest{
			Tag: &ateapi.Tag{Metadata: &ateapi.ResourceMetadata{Atespace: "team-a", Name: "tag-1"}},
		}},
		ateapi.Control_DeleteTag_FullMethodName: {&ateapi.DeleteTagRequest{Tag: tagRef}},

		ateapi.Control_GetExternalVolume_FullMethodName: {&ateapi.GetExternalVolumeRequest{ExternalVolume: volRef}},
		ateapi.Control_ListExternalVolumes_FullMethodName: {
			&ateapi.ListExternalVolumesRequest{},
			&ateapi.ListExternalVolumesRequest{Atespace: "team-a"},
		},
	}
}

func TestRLLeanAuthzModelCoverageAndScopeCache(t *testing.T) {
	golden := loadLeanAuthzGolden(t)
	model, err := transformer.TransformDSLToProto(modelDSL)
	if err != nil {
		t.Fatalf("TransformDSLToProto: %v", err)
	}

	if len(model.GetConditions()) != 0 {
		t.Errorf("model.fga declares %d conditions; AuthzModel assumes none", len(model.GetConditions()))
	}

	var fgaTypes []string
	fgaPerms := map[typeRelation]struct{}{}
	fgaNonCan := map[typeRelation]struct{}{}
	for _, td := range model.GetTypeDefinitions() {
		fgaTypes = append(fgaTypes, td.GetType())
		for rel := range td.GetRelations() {
			tr := typeRelation{objectType: td.GetType(), relation: rel}
			if strings.HasPrefix(rel, "can_") {
				fgaPerms[tr] = struct{}{}
			} else {
				fgaNonCan[tr] = struct{}{}
			}
		}
		for rel, rm := range td.GetMetadata().GetRelations() {
			for _, ref := range rm.GetDirectlyRelatedUserTypes() {
				if ref.GetWildcard() != nil || ref.GetRelation() != "" || ref.GetCondition() != "" {
					t.Errorf("model.fga %s#%s has unmodeled direct user type restriction (type=%q wildcard=%v relation=%q condition=%q)",
						td.GetType(), rel, ref.GetType(), ref.GetWildcard() != nil, ref.GetRelation(), ref.GetCondition())
				}
			}
		}
	}
	slices.Sort(fgaTypes)
	gotTypes := slices.Clone(golden.AllTypes)
	slices.Sort(gotTypes)
	if !slices.Equal(gotTypes, fgaTypes) {
		t.Fatalf("golden all_types = %v, want model.fga types %v", gotTypes, fgaTypes)
	}

	goldenNonCan := make(map[typeRelation]struct{}, len(golden.NonCanRelations))
	for _, row := range golden.NonCanRelations {
		tr := typeRelation{objectType: row.ObjectType, relation: row.Relation}
		if _, dup := goldenNonCan[tr]; dup {
			t.Errorf("duplicate golden non_can_relations row %s#%s", row.ObjectType, row.Relation)
		}
		goldenNonCan[tr] = struct{}{}
		if _, ok := fgaNonCan[tr]; !ok {
			t.Errorf("golden non_can_relations has %s#%s missing from model.fga", row.ObjectType, row.Relation)
		}
	}
	for tr := range fgaNonCan {
		if _, ok := goldenNonCan[tr]; !ok {
			t.Errorf("model.fga non-can relation %s#%s missing from golden non_can_relations", tr.objectType, tr.relation)
		}
	}

	goldenPerms := make(map[typeRelation]leanScopePermission, len(golden.ScopePermissions))
	for _, row := range golden.ScopePermissions {
		tr := typeRelation{objectType: row.ObjectType, relation: row.Relation}
		if _, dup := goldenPerms[tr]; dup {
			t.Errorf("duplicate golden scope_permissions row %s#%s", row.ObjectType, row.Relation)
		}
		goldenPerms[tr] = row
		if _, ok := fgaPerms[tr]; !ok {
			t.Errorf("golden scope_permissions has %s#%s missing from model.fga", row.ObjectType, row.Relation)
		}

		gotScope, gotExact := scopeCanonicalObject(row.Relation, row.SampleObject)
		if gotScope != row.ScopeObj || gotExact != row.Exact {
			t.Errorf("scopeCanonicalObject(%q, %q) = (%q, %v), want (%q, %v)",
				row.Relation, row.SampleObject, gotScope, gotExact, row.ScopeObj, row.Exact)
		}
		if gotMode := scopeModeOf(gotScope, gotExact); gotMode != row.Mode {
			t.Errorf("%s#%s scope mode = %q, want %q", row.ObjectType, row.Relation, gotMode, row.Mode)
		}
		_, inExempt := nonScopeCacheableRelations[tr]
		if inExempt != row.NonScopeCacheable {
			t.Errorf("%s#%s in nonScopeCacheableRelations = %v, want %v",
				row.ObjectType, row.Relation, inExempt, row.NonScopeCacheable)
		}
		if row.ScopeClass == "per_object_node" && (gotScope != "" || !inExempt) {
			t.Errorf("per_object_node %s#%s must bypass scope cache and be exempted", row.ObjectType, row.Relation)
		}
		if gotExact && row.ScopeClass != "scope_only" {
			t.Errorf("exact-cached %s#%s has scope_class %q, want scope_only", row.ObjectType, row.Relation, row.ScopeClass)
		}
	}
	for tr := range fgaPerms {
		if _, ok := goldenPerms[tr]; !ok {
			t.Errorf("model.fga permission %s#%s missing from golden scope_permissions", tr.objectType, tr.relation)
		}
	}

	goldenExempt := make(map[typeRelation]struct{}, len(golden.NonScopeCacheableRelations))
	for _, row := range golden.NonScopeCacheableRelations {
		tr := typeRelation{objectType: row.ObjectType, relation: row.Relation}
		if _, dup := goldenExempt[tr]; dup {
			t.Errorf("duplicate golden non_scope_cacheable_relations row %s#%s", row.ObjectType, row.Relation)
		}
		goldenExempt[tr] = struct{}{}
		if _, ok := nonScopeCacheableRelations[tr]; !ok {
			t.Errorf("golden non_scope_cacheable_relations has %s#%s missing from Go", row.ObjectType, row.Relation)
		}
	}
	for tr := range nonScopeCacheableRelations {
		if _, ok := goldenExempt[tr]; !ok {
			t.Errorf("nonScopeCacheableRelations entry %s#%s missing from golden non_scope_cacheable_relations", tr.objectType, tr.relation)
		}
	}

	for _, row := range golden.ScopeEdgeCases {
		gotScope, gotExact := scopeCanonicalObject(row.Relation, row.Object)
		if gotScope != row.ScopeObj || gotExact != row.Exact {
			t.Errorf("edge scopeCanonicalObject(%q, %q) = (%q, %v), want (%q, %v)",
				row.Relation, row.Object, gotScope, gotExact, row.ScopeObj, row.Exact)
		}
		var inExempt bool
		if ot, _, ok := strings.Cut(row.Object, ":"); ok {
			_, inExempt = nonScopeCacheableRelations[typeRelation{objectType: ot, relation: row.Relation}]
		}
		if inExempt != row.NonScopeCacheable {
			t.Errorf("edge (%q, %q) in nonScopeCacheableRelations = %v, want %v",
				row.Relation, row.Object, inExempt, row.NonScopeCacheable)
		}
	}

	for _, tc := range golden.SplitTTLCases {
		gotScope, gotIter := splitCacheTTL(time.Duration(tc.TotalNS))
		if gotScope != time.Duration(tc.ScopeTTLNS) || gotIter != time.Duration(tc.IteratorTTLNS) {
			t.Errorf("splitCacheTTL(%d) = (%d, %d), want (%d, %d)",
				tc.TotalNS, gotScope, gotIter, tc.ScopeTTLNS, tc.IteratorTTLNS)
		}
	}
	if gotScope, gotIter := splitCacheTTL(-time.Second); gotScope != 0 || gotIter != 0 {
		t.Errorf("splitCacheTTL(-1s) = (%v, %v), want (0, 0)", gotScope, gotIter)
	}

	// Verify principal metadata and that golden.Checks covers every (principal, perm).
	principals := indexLeanPrincipals(t, golden.Principals)
	type principalPerm struct {
		label string
		perm  typeRelation
	}
	covered := make(map[principalPerm]struct{}, len(principals)*len(goldenPerms))
	for _, row := range golden.Checks {
		if _, ok := principals[row.Principal]; !ok {
			t.Errorf("golden check references unknown principal %q", row.Principal)
			continue
		}
		ot, _, ok := strings.Cut(row.Object, ":")
		if !ok {
			t.Errorf("golden check has malformed object %q", row.Object)
			continue
		}
		covered[principalPerm{label: row.Principal, perm: typeRelation{objectType: ot, relation: row.Relation}}] = struct{}{}
	}
	for label := range principals {
		for tr := range goldenPerms {
			if _, ok := covered[principalPerm{label: label, perm: tr}]; !ok {
				t.Errorf("golden checks missing (%s, %s#%s)", label, tr.objectType, tr.relation)
			}
		}
	}

	// WorkerService RPCs are authorized in their handlers via ateletauth, not
	// through OpenFGA (so model.fga's actor#can_mint_worker_actor_credential is
	// not invoked by any runtime RPC in defaultRPCPermissions).
	expectedInHandler := map[string]struct{}{
		ateapi.WorkerService_AcquireWorkerEpoch_FullMethodName:         {},
		ateapi.WorkerService_RegisterWorker_FullMethodName:             {},
		ateapi.WorkerService_SetWorkerSandboxRuntimes_FullMethodName:   {},
		ateapi.WorkerService_ReportActorCrashed_FullMethodName:         {},
		ateapi.WorkerService_RequestActorSuspend_FullMethodName:        {},
		ateapi.WorkerService_MintWorkerActorCertificate_FullMethodName: {},
		ateapi.WorkerService_MintWorkerActorJwt_FullMethodName:         {},
		ateapi.WorkerService_ReportActorSnapshotState_FullMethodName:   {},
	}
	seenInHandler := map[string]struct{}{}

	// Verify every extract-based rule in defaultRPCPermissions produces only
	// permissions present in the golden table, with matching scope-cache mode.
	samples := sampleRPCRequests()
	for method, r := range defaultRPCPermissions {
		if r.authorizedInHandler != "" {
			seenInHandler[method] = struct{}{}
			if _, ok := expectedInHandler[method]; !ok {
				t.Errorf("unexpected authorizedInHandler RPC %s (%q)", method, r.authorizedInHandler)
			}
			if r.extract != nil || r.ateletByNode {
				t.Errorf("authorizedInHandler RPC %s must have nil extract and ateletByNode=false", method)
			}
			continue
		}
		if r.extract == nil {
			t.Errorf("defaultRPCPermissions[%s] has nil extract", method)
			continue
		}
		if r.ateletByNode && r.actor == nil {
			t.Errorf("defaultRPCPermissions[%s] sets ateletByNode with nil actor extractor", method)
		}
		reqs, ok := samples[method]
		if !ok {
			t.Errorf("defaultRPCPermissions[%s] missing from sampleRPCRequests", method)
			continue
		}
		for _, req := range reqs {
			checks, err := r.extract(req)
			if err != nil {
				t.Errorf("%s extract(%T): %v", method, req, err)
				continue
			}
			if len(checks) == 0 {
				t.Errorf("%s extract(%T) returned no checks", method, req)
			}
			for _, c := range checks {
				ot, _, ok := strings.Cut(c.object, ":")
				if !ok {
					t.Errorf("%s produced malformed object %q", method, c.object)
					continue
				}
				row, ok := goldenPerms[typeRelation{objectType: ot, relation: c.relation}]
				if !ok {
					t.Errorf("%s checks %s#%s, missing from golden table", method, ot, c.relation)
					continue
				}
				gotScope, gotExact := scopeCanonicalObject(c.relation, c.object)
				if gotMode := scopeModeOf(gotScope, gotExact); gotMode != row.Mode || gotExact != row.Exact {
					t.Errorf("%s check %s#%s: scope=(%q, %v), want mode=%q exact=%v",
						method, ot, c.relation, gotScope, gotExact, row.Mode, row.Exact)
				}
			}
		}
	}
	for method := range expectedInHandler {
		if _, ok := seenInHandler[method]; !ok {
			t.Errorf("expected authorizedInHandler RPC %s missing from defaultRPCPermissions", method)
		}
	}
	for method := range samples {
		if _, ok := defaultRPCPermissions[method]; !ok {
			t.Errorf("sampleRPCRequests contains unregistered method %s", method)
		}
	}
}

func TestRLLeanAuthzAteletConformance(t *testing.T) {
	golden := loadLeanAuthzGolden(t)
	ateletID := installdefaults.SPIFFEID(installdefaults.SystemNamespace, installdefaults.AteletServiceAccount)
	otherID := golden.SystemPrincipals.EgressGateway
	certNode1 := ateletauthtest.CertOn(t, "node-1")
	certNode2 := ateletauthtest.CertOn(t, "node-2")
	certWrongID := ateletauthtest.Cert(t, "/ns/ate-system/sa/ate-worker", ateletauthtest.PodIdentityOn("node-1"))

	actorRef := resources.ActorRef{Atespace: "team-a", Name: "runner"}
	actorObj := &ateapi.ObjectRef{Atespace: actorRef.Atespace, Name: actorRef.Name}

	for i, tc := range golden.AteletCases {
		var cert *x509.Certificate
		switch tc.CertAuth {
		case "ok_node1":
			cert = certNode1
		case "ok_node2":
			cert = certNode2
		case "unauthenticated":
			cert = nil
		case "permission_denied":
			cert = certWrongID
		default:
			t.Fatalf("row %d: unknown cert_auth %q", i, tc.CertAuth)
		}

		ctx := ateletauthtest.ContextWith(cert)
		switch tc.Caller {
		case "none":
		case "atelet_mtls":
			ctx = principal.InjectContext(ctx, principal.PrincipalInfo{ID: ateletID, Kind: principal.KindMTLS})
		case "atelet_jwt":
			ctx = principal.InjectContext(ctx, principal.PrincipalInfo{ID: ateletID, Kind: principal.KindJWT})
		case "other_mtls":
			ctx = principal.InjectContext(ctx, principal.PrincipalInfo{ID: otherID, Kind: principal.KindMTLS})
		default:
			t.Fatalf("row %d: unknown caller %q", i, tc.Caller)
		}

		locator := &fakeActorLocator{hosted: map[resources.ActorRef]string{}}
		if tc.LocatorErr {
			locator.err = apierror.Unavailable("store unavailable")
		}
		if tc.ActorHost != "none" {
			locator.hosted[actorRef] = tc.ActorHost
		}

		var atelet *AteletAuthorizer
		if tc.Configured {
			var err error
			atelet, err = NewAteletAuthorizer(ateletID, locator)
			if err != nil {
				t.Fatalf("NewAteletAuthorizer: %v", err)
			}
		}

		var (
			method string
			req    any
		)
		if tc.RuleAteletByNode {
			method = ateapi.Control_GetActorEgressPolicy_FullMethodName
			if tc.ValidActorRef {
				req = &ateapi.GetActorEgressPolicyRequest{Actor: actorObj, Name: resources.SingletonName}
			} else {
				req = &ateapi.GetActorEgressPolicyRequest{Name: resources.SingletonName}
			}
		} else {
			method = ateapi.Control_UpdateActorEgressPolicy_FullMethodName
			if tc.ValidActorRef {
				req = &ateapi.UpdateActorEgressPolicyRequest{Actor: actorObj}
			} else {
				req = &ateapi.UpdateActorEgressPolicyRequest{}
			}
		}

		reachedOpenFGA := false
		authorizer := &Authorizer{
			checkRawOverride: func(context.Context, string, string, string, ...*openfgav1.TupleKey) (bool, error) {
				reachedOpenFGA = true
				return false, apierror.Internal("sentinel: reached OpenFGA")
			},
		}
		handlerCalled := false
		interceptor := UnaryServerInterceptor(authorizer, atelet)
		_, err := interceptor(ctx, req, &grpc.UnaryServerInfo{FullMethod: method}, func(context.Context, any) (any, error) {
			handlerCalled = true
			return "ok", nil
		})
		gotCode := apierror.Code(err)

		var gotDecision string
		switch {
		case reachedOpenFGA:
			gotDecision = "delegate_to_openfga"
		case gotCode == codes.OK && handlerCalled:
			gotDecision = "allow"
		case gotCode == codes.NotFound:
			gotDecision = "not_found"
		case gotCode == codes.Unauthenticated:
			gotDecision = "unauthenticated"
		case gotCode == codes.PermissionDenied:
			gotDecision = "permission_denied"
		case gotCode == codes.Unavailable:
			gotDecision = "locator_error"
		case gotCode == codes.InvalidArgument:
			// Both authorizeOnNode and the OpenFGA branch's rule.extract reject
			// an invalid actor ref; check whether the atelet branch ran.
			if !tc.RuleAteletByNode {
				gotDecision = "delegate_to_openfga"
			} else {
				_, isAtelet, nodeErr := atelet.node(ctx)
				if nodeErr != nil {
					t.Fatalf("row %d: unexpected atelet.node error: %v", i, nodeErr)
				}
				if isAtelet {
					gotDecision = "invalid_argument"
				} else {
					gotDecision = "delegate_to_openfga"
				}
			}
		default:
			t.Fatalf("row %d (%+v): unexpected code %v (err=%v)", i, tc, gotCode, err)
		}

		if gotDecision != tc.Decision {
			t.Errorf("row %d (%+v): decision = %q, want %q", i, tc, gotDecision, tc.Decision)
		}
		if tc.Decision == "delegate_to_openfga" && len(locator.queries) != 0 {
			t.Errorf("row %d (%+v): delegated call queried ActorLocator %v", i, tc, locator.queries)
		}
		if tc.Decision != "allow" && handlerCalled {
			t.Errorf("row %d (%+v): handler called on decision %q", i, tc, tc.Decision)
		}
	}
}

func TestRLLeanAuthzCheckCacheConformance(t *testing.T) {
	golden := loadLeanAuthzGolden(t)
	makeKey := func(name string) keys.Key {
		b := keys.GetBuilder()
		defer b.Close()
		b.EncodeString(name)
		return b.Key()
	}
	type taggedOther struct {
		policyVersion int
		allowed       bool
	}

	for _, tc := range golden.CacheCases {
		t.Run(tc.Name, func(t *testing.T) {
			const ttl = 10 * time.Second
			cache, err := newCheckCache(64, ttl)
			if err != nil {
				t.Fatalf("newCheckCache: %v", err)
			}
			t.Cleanup(cache.Stop)
			auth := &Authorizer{cache: cache}
			k := makeKey(tc.Name)
			sKey := scopeCheckKey{kind: principal.KindJWT, user: "user:alice", relation: RelationCanGet, scopeObj: "atespace:team-a"}
			base := time.Now()

			var gotHit, gotStale, gotPayload bool
			checkIter := func(lm time.Time, racy, staleIfHit, entryPayload bool) {
				v1Entry := &storage.TupleIteratorCacheEntry{LastModified: lm}
				v2Entry := &storagewrappers.V2IteratorCacheEntry{LastModified: lm}
				k2 := makeKey(tc.Name + "-v2")
				if racy {
					gen := cache.generation.Load()
					cache.lru.Set(k, cachedEntry{generation: gen, value: v1Entry}, ttl)
					cache.lru.Set(k2, cachedEntry{generation: gen, value: v2Entry}, ttl)
				} else {
					cache.Set(k, v1Entry, ttl)
					cache.Set(k2, v2Entry, ttl)
				}
				got1 := cache.Get(k)
				gotHit = got1 != nil
				if gotHit {
					if got1 != v1Entry {
						t.Errorf("TupleIteratorCacheEntry mismatch: got %p, want %p", got1, v1Entry)
					}
					gotStale = staleIfHit
					gotPayload = entryPayload
				}
				got2 := cache.Get(k2)
				if (got2 != nil) != tc.Hit {
					t.Errorf("V2IteratorCacheEntry hit = %v, want %v", got2 != nil, tc.Hit)
				} else if got2 != nil && got2 != v2Entry {
					t.Errorf("V2IteratorCacheEntry mismatch: got %p, want %p", got2, v2Entry)
				}
			}
			switch tc.Name {
			case "iterator_before_invalidate":
				cache.Invalidate()
				inv := *cache.invalidatedAt.Load()
				checkIter(inv.Add(-time.Nanosecond), false, true, true)
			case "iterator_equal_invalidate":
				cache.Invalidate()
				inv := *cache.invalidatedAt.Load()
				checkIter(inv, false, true, true)
			case "iterator_racy_before_invalidate":
				cache.Invalidate()
				inv := *cache.invalidatedAt.Load()
				checkIter(inv.Add(-time.Nanosecond), true, true, true)
			case "iterator_after_invalidate":
				cache.Invalidate()
				inv := *cache.invalidatedAt.Load()
				checkIter(inv.Add(time.Nanosecond), false, false, false)
			case "iterator_deleted":
				cache.Invalidate()
				inv := *cache.invalidatedAt.Load()
				lm := inv.Add(time.Nanosecond)
				k2 := makeKey(tc.Name + "-v2")
				cache.Set(k, &storage.TupleIteratorCacheEntry{LastModified: lm}, ttl)
				cache.Set(k2, &storagewrappers.V2IteratorCacheEntry{LastModified: lm}, ttl)
				if cache.Get(k) == nil || cache.Get(k2) == nil {
					t.Fatal("expected iterator entries to be present before Delete")
				}
				cache.Delete(k)
				cache.Delete(k2)
				gotHit = cache.Get(k) != nil
				gotPayload = gotHit
				if (cache.Get(k2) != nil) != tc.Hit {
					t.Errorf("V2IteratorCacheEntry hit after Delete = %v, want %v", !tc.Hit, tc.Hit)
				}
			case "other_before_invalidate_set_after":
				// Non-iterator value read at policyVersion 0, flushed after Invalidate (policyVersion 1).
				pre := &taggedOther{policyVersion: 0, allowed: true}
				cache.Invalidate()
				cache.Set(k, pre, ttl)
				if got, ok := cache.Get(k).(*taggedOther); ok {
					gotHit = true
					gotStale = got.policyVersion < 1
					gotPayload = got.allowed
				}
			case "scope_stale_gen_put":
				readGen := cache.generation.Load()
				cache.Invalidate()
				auth.putScopeDecision(sKey, readGen, true, base)
				gotPayload, gotHit = auth.getScopeDecision(sKey, cache.generation.Load(), base)
				gotStale = gotHit
			case "scope_fresh_gen_live":
				cache.Invalidate()
				readGen := cache.generation.Load()
				auth.putScopeDecision(sKey, readGen, true, base)
				gotPayload, gotHit = auth.getScopeDecision(sKey, cache.generation.Load(), base.Add(9*time.Second))
				gotStale = false
			case "scope_fresh_gen_negative_live":
				cache.Invalidate()
				readGen := cache.generation.Load()
				auth.putScopeDecision(sKey, readGen, false, base)
				gotPayload, gotHit = auth.getScopeDecision(sKey, cache.generation.Load(), base.Add(9*time.Second))
				gotStale = false
				auth.scopeMu.Lock()
				negLen := auth.negScopeCache.len()
				auth.scopeMu.Unlock()
				if negLen != 1 {
					t.Errorf("negScopeCache.len() = %d, want 1", negLen)
				}
			case "scope_fresh_gen_expired_at_boundary":
				cache.Invalidate()
				readGen := cache.generation.Load()
				auth.putScopeDecision(sKey, readGen, true, base)
				gotPayload, gotHit = auth.getScopeDecision(sKey, cache.generation.Load(), base.Add(10*time.Second))
				gotStale = false
			case "scope_missing_invalidate":
				readGen := cache.generation.Load()
				auth.putScopeDecision(sKey, readGen, true, base)
				// Policy advances from 0 to 1 without calling Invalidate.
				gotPayload, gotHit = auth.getScopeDecision(sKey, cache.generation.Load(), base)
				gotStale = gotHit
			default:
				t.Fatalf("unhandled golden cache case %q", tc.Name)
			}

			if gotHit != tc.Hit || gotStale != tc.Stale {
				t.Errorf("got (hit=%v, stale=%v), want (hit=%v, stale=%v)", gotHit, gotStale, tc.Hit, tc.Stale)
			}
			if gotHit && gotPayload != tc.Payload {
				t.Errorf("got payload=%v, want %v", gotPayload, tc.Payload)
			}
		})
	}
}

// resizeTestPool grows pool to at least minConns to avoid saturating small
// default pgxpool sizes on low-vCPU hosts.
func resizeTestPool(t *testing.T, ctx context.Context, pool *pgxpool.Pool, minConns int32) *pgxpool.Pool {
	t.Helper()
	cfg := pool.Config()
	if cfg.MaxConns >= minConns {
		return pool
	}
	cfg.MaxConns = minConns
	resized, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("pgxpool.NewWithConfig: %v", err)
	}
	pool.Close()
	t.Cleanup(resized.Close)
	return resized
}

func TestRLLeanAuthzOpenFGAConformance(t *testing.T) {
	golden := loadLeanAuthzGolden(t)
	ctx := t.Context()
	// Size the pool and bound each check to avoid saturating small default
	// pgxpool sizes on low-vCPU hosts.
	const (
		minPoolConns = 32
		checkTimeout = 15 * time.Second
	)
	pool := resizeTestPool(t, ctx, startPostgres(t), minPoolConns)

	rawSrv, storeID, modelID := newTestAuthz(t, ctx, pool)
	cachedSrv, cache, err := NewOpenFGAServerWithCache(pool, time.Hour)
	if err != nil {
		t.Fatalf("NewOpenFGAServerWithCache: %v", err)
	}
	t.Cleanup(cachedSrv.Close)

	sys := SystemPrincipals{
		ControllerSPIFFEID:       golden.SystemPrincipals.Controller,
		EgressGatewaySPIFFEIDs:   []string{golden.SystemPrincipals.EgressGateway},
		IngressRouterSPIFFEIDs:   []string{golden.SystemPrincipals.IngressRouter},
		APIServerSidecarSPIFFEID: golden.SystemPrincipals.APIServerSidecar,
	}
	authCached, pmCached, err := New(ctx, pool, cachedSrv, golden.BootstrapOwners, sys, WithCheckCache(cache))
	if err != nil {
		t.Fatalf("authz.New: %v", err)
	}

	for chunk := range slices.Chunk(golden.StoredTuples, maxTuplesPerWrite) {
		tupleKeys := make([]*openfgav1.TupleKey, 0, len(chunk))
		for _, tk := range chunk {
			tupleKeys = append(tupleKeys, &openfgav1.TupleKey{
				User:     tk.User,
				Relation: tk.Relation,
				Object:   tk.Object,
			})
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("pool.Begin: %v", err)
		}
		if _, err := rawSrv.Write(ContextWithTx(ctx, tx), &openfgav1.WriteRequest{
			StoreId:              storeID,
			AuthorizationModelId: modelID,
			Writes:               &openfgav1.WriteRequestWrites{TupleKeys: tupleKeys},
		}); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("writing stored tuples: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("tx.Commit: %v", err)
		}
	}
	pmCached.InvalidateCache()

	principals := indexLeanPrincipals(t, golden.Principals)
	bootSet := make(map[string]bool, len(golden.BootstrapOwners))
	for _, id := range golden.BootstrapOwners {
		bootSet[id] = true
	}
	sysRoles := map[string]string{
		sys.ControllerSPIFFEID:        RoleController,
		sys.EgressGatewaySPIFFEIDs[0]: RoleEgressGateway,
		sys.IngressRouterSPIFFEIDs[0]: RoleIngressRouter,
		sys.APIServerSidecarSPIFFEID:  RoleAPIServerSidecar,
	}

	// 1. Check every row (users and nodes) against uncached OpenFGA with
	//    contextual structural parent links and caller grants.
	workers := max(1, min(8, int(pool.Config().MaxConns)/4))
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	jobs := make(chan leanCheckRow, len(golden.Checks))
	for _, row := range golden.Checks {
		jobs <- row
	}
	close(jobs)

	var (
		errMu sync.Mutex
		errs  []string
		wg    sync.WaitGroup
	)
	recordErr := func(msg string) {
		errMu.Lock()
		errs = append(errs, msg)
		errMu.Unlock()
	}
	for range workers {
		wg.Go(func() {
			for row := range jobs {
				if runCtx.Err() != nil {
					return
				}
				p, ok := principals[row.Principal]
				if !ok {
					recordErr(fmt.Sprintf("unknown principal %q", row.Principal))
					continue
				}
				tuples := contextualTuples(row.Object)
				var fgaUser string
				switch p.Type {
				case "user":
					fgaUser = formatUser(p.ID)
					if p.AuthKind == principal.KindMTLS {
						if role, ok := sysRoles[p.ID]; ok {
							tuples = append(tuples, &openfgav1.TupleKey{
								User: fgaUser, Relation: role, Object: GlobalRootObject,
							})
						}
					}
					if bootSet[p.ID] {
						tuples = append(tuples, &openfgav1.TupleKey{
							User: fgaUser, Relation: RoleOwner, Object: GlobalRootObject,
						})
					}
				case "node":
					fgaUser = "node:" + p.ID
				default:
					recordErr(fmt.Sprintf("unknown principal type %q", p.Type))
					continue
				}
				var ctxTuples *openfgav1.ContextualTupleKeys
				if len(tuples) > 0 {
					ctxTuples = &openfgav1.ContextualTupleKeys{TupleKeys: tuples}
				}
				checkCtx, cancelCheck := context.WithTimeout(runCtx, checkTimeout)
				resp, err := rawSrv.Check(checkCtx, &openfgav1.CheckRequest{
					StoreId:              storeID,
					AuthorizationModelId: modelID,
					TupleKey: &openfgav1.CheckRequestTupleKey{
						User: fgaUser, Relation: row.Relation, Object: row.Object,
					},
					ContextualTuples: ctxTuples,
				})
				timedOut := checkCtx.Err() == context.DeadlineExceeded
				cancelCheck()
				if err != nil {
					if timedOut {
						recordErr(fmt.Sprintf("raw OpenFGA Check(%s, %s, %s): %v", row.Principal, row.Relation, row.Object, err))
						cancelRun()
						return
					}
					if runCtx.Err() != nil {
						return
					}
					recordErr(fmt.Sprintf("raw OpenFGA Check(%s, %s, %s): %v", row.Principal, row.Relation, row.Object, err))
					continue
				}
				if resp.GetAllowed() != row.Allowed {
					recordErr(fmt.Sprintf("raw OpenFGA Check(%s, %s, %s) = %v, want %v",
						row.Principal, row.Relation, row.Object, resp.GetAllowed(), row.Allowed))
				}
			}
		})
	}
	wg.Wait()
	for _, msg := range errs {
		t.Error(msg)
	}
	if runCtx.Err() != nil {
		t.FailNow()
	}

	// 2. Check every user row against Authorizer with CheckCache enabled,
	//    twice in table order (pass 1 warms negScopeCache on actor-2 before
	//    checking actor-1 with direct tuples; pass 2 exercises warm hits).
	for pass := 1; pass <= 2; pass++ {
		for _, row := range golden.Checks {
			p := principals[row.Principal]
			if p.Type != "user" {
				continue
			}
			checkCtx, cancelCheck := context.WithTimeout(ctx, checkTimeout)
			pCtx := principal.InjectContext(checkCtx, principal.PrincipalInfo{ID: p.ID, Kind: p.AuthKind})
			err := authCached.Check(pCtx, row.Relation, row.Object)
			timedOut := checkCtx.Err() == context.DeadlineExceeded
			cancelCheck()
			var gotAllowed bool
			switch {
			case err == nil:
				gotAllowed = true
			case apierror.Code(err) == codes.PermissionDenied:
				gotAllowed = false
			default:
				if timedOut || errors.Is(err, context.DeadlineExceeded) || apierror.Code(err) == codes.Unavailable {
					t.Fatalf("cached pass %d Check(%s, %s, %s): timed out or unavailable: %v",
						pass, row.Principal, row.Relation, row.Object, err)
				}
				t.Errorf("cached pass %d Check(%s, %s, %s): unexpected error %v",
					pass, row.Principal, row.Relation, row.Object, err)
				continue
			}
			if gotAllowed != row.Allowed {
				t.Errorf("cached pass %d Check(%s, %s, %s) = %v, want %v",
					pass, row.Principal, row.Relation, row.Object, gotAllowed, row.Allowed)
			}
		}
	}

	authCached.scopeMu.Lock()
	posLen, negLen := authCached.posScopeCache.len(), authCached.negScopeCache.len()
	authCached.scopeMu.Unlock()
	if posLen == 0 || negLen == 0 {
		t.Fatalf("expected populated scope caches, got pos=%d neg=%d", posLen, negLen)
	}

	// 3. Revoke team-a's atespace bindings and verify InvalidateCache drops
	//    the cached allow immediately while leaving actor-1's direct tuple.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("pool.Begin: %v", err)
	}
	if err := pmCached.DeleteAtespacePolicies(ctx, tx, "team-a"); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("DeleteAtespacePolicies: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("tx.Commit: %v", err)
	}
	pmCached.InvalidateCache()

	editorBase, cancelEditor := context.WithTimeout(ctx, checkTimeout)
	editorCtx := principal.InjectContext(editorBase, principal.PrincipalInfo{ID: "a-editor", Kind: principal.KindJWT})
	editorErr := authCached.Check(editorCtx, RelationCanUpdate, ActorObject("team-a", "actor-1"))
	cancelEditor()
	if apierror.Code(editorErr) != codes.PermissionDenied {
		t.Errorf("a-editor after DeleteAtespacePolicies + InvalidateCache = %v, want PermissionDenied", editorErr)
	}
	resumerBase, cancelResumer := context.WithTimeout(ctx, checkTimeout)
	resumerCtx := principal.InjectContext(resumerBase, principal.PrincipalInfo{ID: "a-resumer", Kind: principal.KindJWT})
	resumerErr := authCached.Check(resumerCtx, RelationCanResume, ActorObject("team-a", "actor-1"))
	cancelResumer()
	if resumerErr != nil {
		t.Errorf("a-resumer direct can_resume after DeleteAtespacePolicies = %v, want nil", resumerErr)
	}
}
