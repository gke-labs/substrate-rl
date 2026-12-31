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

// FORK-ONLY(substrate-rl): checks total .proto RPC coverage against
// defaultRPCPermissions and streamRules, validates rl_authz_ext.golden.json
// against Go encoders and scope-key wiring, and runs a batched rapid
// differential oracle against `trace_check authz-ext` when
// ATE_LEAN_TRACE_CHECK_BIN is set.

package authz

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"github.com/openfga/language/pkg/go/transformer"
	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/principal"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/reflection/grpc_reflection_v1alpha"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"pgregory.net/rapid"
)

const (
	leanAuthzExtGoldenPath = "testdata/rl_authz_ext.golden.json"
	leanTraceCheckBinEnv   = "ATE_LEAN_TRACE_CHECK_BIN"
)

type leanExtTuple struct {
	User     string `json:"user"`
	Relation string `json:"relation"`
	Object   string `json:"object"`
}

type leanExtRawTuple struct {
	UserType string `json:"user_type"`
	UserID   string `json:"user_id"`
	Relation string `json:"relation"`
	Object   string `json:"object"`
}

type leanExtEncodingCase struct {
	Encoder   string `json:"encoder"`
	A         string `json:"a"`
	B         string `json:"b"`
	Encoded   string `json:"encoded"`
	RoundTrip bool   `json:"round_trip"`
}

type leanExtContextualCase struct {
	Object string         `json:"object"`
	Tuples []leanExtTuple `json:"tuples"`
}

type leanExtScopeKeyCase struct {
	Kind        string `json:"kind"`
	UserID      string `json:"user_id"`
	Relation    string `json:"relation"`
	Object      string `json:"object"`
	Cached      bool   `json:"cached"`
	Exact       bool   `json:"exact"`
	KeyKind     string `json:"key_kind"`
	KeyUser     string `json:"key_user"`
	KeyRelation string `json:"key_relation"`
	KeyScopeObj string `json:"key_scope_obj"`
}

type leanAuthzExtGolden struct {
	SchemaVersion        int                     `json:"schema_version"`
	FGASchemaVersion     string                  `json:"fga_schema_version"`
	FGATypeCount         int                     `json:"fga_type_count"`
	FGARelationCount     int                     `json:"fga_relation_count"`
	FGAMaxDepth          int                     `json:"fga_max_depth"`
	EncodingCases        []leanExtEncodingCase   `json:"encoding_cases"`
	ContextualTupleCases []leanExtContextualCase `json:"contextual_tuple_cases"`
	ScopeKeyCases        []leanExtScopeKeyCase   `json:"scope_key_cases"`
}

func decodeStrictJSON(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return fmt.Errorf("unexpected trailing JSON data: %v", err)
	}
	return nil
}

type rlFataler interface {
	Helper()
	Fatalf(format string, args ...any)
}

func encodeGoResource(t rlFataler, encoder, a, b string) string {
	t.Helper()
	switch encoder {
	case "global_root":
		return GlobalRootObject
	case "format_user":
		return formatUser(a)
	case "atespace":
		return AtespaceObject(a)
	case "worker":
		return WorkerObject(a)
	case "csi_driver":
		return CSIDriverObject(a)
	case "external_volume_class":
		return ExternalVolumeClassObject(a)
	case "atespaced_id":
		return atespacedID(a, b)
	case "actor":
		return ActorObject(a, b)
	case "actor_template":
		return ActorTemplateObject(a, b)
	case "tag":
		return TagObject(a, b)
	case "external_volume":
		return ExternalVolumeObject(a, b)
	default:
		t.Fatalf("unknown encoder %q", encoder)
		return ""
	}
}

func toLeanExtTuples(tks []*openfgav1.TupleKey) []leanExtTuple {
	out := make([]leanExtTuple, len(tks))
	for i, tk := range tks {
		out[i] = leanExtTuple{
			User:     tk.GetUser(),
			Relation: tk.GetRelation(),
			Object:   tk.GetObject(),
		}
	}
	return out
}

func collectGRPCRegistrations(t *testing.T, relPath string) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", relPath, err)
	}
	var calls []string
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		name := sel.Sel.Name
		if name == "RegisterService" {
			if recv, ok := sel.X.(*ast.Ident); ok {
				calls = append(calls, recv.Name+"."+name)
			} else {
				calls = append(calls, "<expr>."+name)
			}
			return true
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		if (strings.HasPrefix(name, "Register") && strings.HasSuffix(name, "Server")) ||
			(pkg.Name == "reflection" && name == "Register") {
			calls = append(calls, pkg.Name+"."+name)
		}
		return true
	})
	return calls
}

func collectGRPCRegistrationsInDir(t *testing.T, relDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(relDir)
	if err != nil {
		t.Fatalf("read dir %s: %v", relDir, err)
	}
	var (
		calls   []string
		scanned int
	)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		scanned++
		calls = append(calls, collectGRPCRegistrations(t, filepath.Join(relDir, name))...)
	}
	if scanned == 0 {
		t.Fatalf("no non-test .go files found in %s", relDir)
	}
	return calls
}

// TestRLLeanAuthzProtoTotalRPCCoverage walks every gRPC service registered by
// cmd/ateapi via protoreflect descriptors and verifies that every unary RPC
// maps in defaultRPCPermissions (to an OpenFGA rule, optionally with
// ateletByNode, or to one of the 8 authorizedInHandler WorkerService RPCs),
// every streaming RPC maps in streamRules, no stale methods remain in either
// map, and no extractor returns an empty check slice.
func TestRLLeanAuthzProtoTotalRPCCoverage(t *testing.T) {
	// Verify server registration calls in all non-test .go files under
	// cmd/ateapi and cmd/ateapi/internal/server match the descriptors below.
	gotRegs := slices.Concat(
		collectGRPCRegistrationsInDir(t, filepath.Join("..", "..")),
		collectGRPCRegistrationsInDir(t, filepath.Join("..", "server")),
	)
	slices.Sort(gotRegs)
	wantRegs := []string{
		"ateapi.RegisterControlServer",
		"ateapi.RegisterWorkerServiceServer",
		"reflection.Register",
	}
	if !slices.Equal(gotRegs, wantRegs) {
		t.Fatalf("gRPC server registrations = %v, want %v", gotRegs, wantRegs)
	}

	model, err := transformer.TransformDSLToProto(modelDSL)
	if err != nil {
		t.Fatalf("TransformDSLToProto: %v", err)
	}
	modelPerms := make(map[typeRelation]struct{})
	for _, td := range model.GetTypeDefinitions() {
		for rel := range td.GetRelations() {
			if strings.HasPrefix(rel, "can_") {
				modelPerms[typeRelation{objectType: td.GetType(), relation: rel}] = struct{}{}
			}
		}
	}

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
	expectedAteletByNode := map[string]struct{}{
		ateapi.Control_GetActorEgressPolicy_FullMethodName: {},
	}

	files := []protoreflect.FileDescriptor{
		ateapi.File_api_ateapi_v1_ateapi_proto,
		grpc_reflection_v1.File_grpc_reflection_v1_reflection_proto,
		grpc_reflection_v1alpha.File_grpc_reflection_v1alpha_reflection_proto,
	}

	samples := sampleRPCRequests()
	seenUnary := make(map[string]struct{})
	seenStream := make(map[string]struct{})
	seenInHandler := make(map[string]struct{})
	seenAteletByNode := make(map[string]struct{})
	var openFGACount int
	validateChecks := func(fullMethod, label string, checks []check) {
		if len(checks) == 0 {
			t.Errorf("%s: extract(%s) returned empty checks", fullMethod, label)
			return
		}
		for _, c := range checks {
			ot, oid, hasColon := strings.Cut(c.object, ":")
			if !hasColon || ot == "" || oid == "" {
				t.Errorf("%s: extract(%s) malformed check object %q", fullMethod, label, c.object)
				continue
			}
			if _, ok := modelPerms[typeRelation{objectType: ot, relation: c.relation}]; !ok {
				t.Errorf("%s: extract(%s) check %s#%s not a can_* relation in model.fga",
					fullMethod, label, ot, c.relation)
			}
		}
	}

	for _, fd := range files {
		svcs := fd.Services()
		for i := range svcs.Len() {
			svc := svcs.Get(i)
			methods := svc.Methods()
			for j := range methods.Len() {
				md := methods.Get(j)
				fullMethod := fmt.Sprintf("/%s/%s", svc.FullName(), md.Name())
				if md.IsStreamingClient() || md.IsStreamingServer() {
					seenStream[fullMethod] = struct{}{}
					if fd == ateapi.File_api_ateapi_v1_ateapi_proto {
						t.Errorf("unexpected streaming RPC in ateapi.proto: %s", fullMethod)
					}
					if !streamRules[fullMethod] {
						t.Errorf("streaming RPC %s missing from streamRules", fullMethod)
					}
					continue
				}

				seenUnary[fullMethod] = struct{}{}
				r, ok := defaultRPCPermissions[fullMethod]
				if !ok {
					t.Errorf("unary RPC %s missing from defaultRPCPermissions", fullMethod)
					continue
				}
				if r.authorizedInHandler != "" {
					seenInHandler[fullMethod] = struct{}{}
					if _, want := expectedInHandler[fullMethod]; !want {
						t.Errorf("unexpected authorizedInHandler RPC %s (%q)", fullMethod, r.authorizedInHandler)
					}
					if r.extract != nil || r.ateletByNode || r.actor != nil {
						t.Errorf("authorizedInHandler RPC %s must not set extract, ateletByNode, or actor", fullMethod)
					}
					continue
				}

				if r.extract == nil {
					t.Errorf("unary RPC %s has nil extract and empty authorizedInHandler", fullMethod)
					continue
				}
				if r.ateletByNode {
					seenAteletByNode[fullMethod] = struct{}{}
					if _, want := expectedAteletByNode[fullMethod]; !want {
						t.Errorf("unexpected ateletByNode RPC %s", fullMethod)
					}
					if r.actor == nil {
						t.Errorf("ateletByNode RPC %s has nil actor extractor", fullMethod)
					}
				} else if r.actor != nil {
					t.Errorf("non-ateletByNode RPC %s must not set actor extractor", fullMethod)
				}
				openFGACount++

				// Check the zero-value request message resolved from the proto
				// descriptor: extract must accept the exact type (never Internal)
				// and either reject with InvalidArgument or return >= 1 check.
				mt, err := protoregistry.GlobalTypes.FindMessageByName(md.Input().FullName())
				if err != nil {
					t.Errorf("%s: FindMessageByName(%s): %v", fullMethod, md.Input().FullName(), err)
					continue
				}
				zeroReq := mt.New().Interface()
				zeroChecks, zeroErr := r.extract(zeroReq)
				if zeroErr != nil {
					if apierror.Code(zeroErr) != codes.InvalidArgument {
						t.Errorf("%s: extract(zero %T) code = %v, want InvalidArgument (err=%v)",
							fullMethod, zeroReq, apierror.Code(zeroErr), zeroErr)
					}
				} else {
					validateChecks(fullMethod, fmt.Sprintf("zero %T", zeroReq), zeroChecks)
				}
				if r.ateletByNode && r.actor != nil {
					if _, aErr := r.actor(zeroReq); apierror.Code(aErr) != codes.InvalidArgument {
						t.Errorf("%s: actor(zero %T) code = %v, want InvalidArgument (err=%v)",
							fullMethod, zeroReq, apierror.Code(aErr), aErr)
					}
				}

				// Check every populated sample request matches the descriptor's
				// input message type and returns >= 1 valid model.fga can_* check.
				reqs := samples[fullMethod]
				if len(reqs) == 0 {
					t.Errorf("%s: missing sample request in sampleRPCRequests", fullMethod)
					continue
				}
				for _, req := range reqs {
					pm, ok := req.(proto.Message)
					if !ok || pm.ProtoReflect().Descriptor().FullName() != md.Input().FullName() {
						t.Errorf("%s: sample request %T does not match input %s",
							fullMethod, req, md.Input().FullName())
						continue
					}
					checks, err := r.extract(req)
					if err != nil {
						t.Errorf("%s: extract(%T): %v", fullMethod, req, err)
						continue
					}
					validateChecks(fullMethod, fmt.Sprintf("%T", req), checks)
					if r.ateletByNode && r.actor != nil {
						ref, aErr := r.actor(req)
						if aErr != nil || ref.Atespace == "" || ref.Name == "" {
							t.Errorf("%s: actor(%T) = (%+v, %v), want valid ActorRef",
								fullMethod, req, ref, aErr)
						}
					}
				}
			}
		}
	}

	for method := range defaultRPCPermissions {
		if _, ok := seenUnary[method]; !ok {
			t.Errorf("stale or unknown method in defaultRPCPermissions: %s", method)
		}
	}
	for method := range streamRules {
		if _, ok := seenStream[method]; !ok {
			t.Errorf("stale or unknown method in streamRules: %s", method)
		}
	}
	for method := range expectedInHandler {
		if _, ok := seenInHandler[method]; !ok {
			t.Errorf("expected authorizedInHandler RPC %s not seen", method)
		}
	}
	for method := range expectedAteletByNode {
		if _, ok := seenAteletByNode[method]; !ok {
			t.Errorf("expected ateletByNode RPC %s not seen", method)
		}
	}
	t.Logf("proto RPC coverage: unary=%d (openfga=%d, ateletByNode=%d, inHandler=%d) stream=%d",
		len(seenUnary), openFGACount, len(seenAteletByNode), len(seenInHandler), len(seenStream))
}

func TestRLLeanAuthzExtGolden(t *testing.T) {
	raw, err := os.ReadFile(leanAuthzExtGoldenPath)
	if err != nil {
		t.Fatalf("read %s: %v", leanAuthzExtGoldenPath, err)
	}
	var golden leanAuthzExtGolden
	if err := decodeStrictJSON(raw, &golden); err != nil {
		t.Fatalf("decode %s: %v", leanAuthzExtGoldenPath, err)
	}
	if golden.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", golden.SchemaVersion)
	}

	// Cross-check generated FGA metadata against embedded model.fga.
	model, err := transformer.TransformDSLToProto(modelDSL)
	if err != nil {
		t.Fatalf("TransformDSLToProto: %v", err)
	}
	var relCount int
	for _, td := range model.GetTypeDefinitions() {
		relCount += len(td.GetRelations())
	}
	if golden.FGASchemaVersion != model.GetSchemaVersion() ||
		golden.FGATypeCount != len(model.GetTypeDefinitions()) ||
		golden.FGARelationCount != relCount ||
		golden.FGAMaxDepth <= 0 {
		t.Fatalf("FGA metadata mismatch: golden=(%q, %d, %d, depth=%d) model=(%q, %d, %d)",
			golden.FGASchemaVersion, golden.FGATypeCount, golden.FGARelationCount, golden.FGAMaxDepth,
			model.GetSchemaVersion(), len(model.GetTypeDefinitions()), relCount)
	}

	// Check every encoder row and global cross-type uniqueness for typed
	// resources (atespaced_id is a bare "<ns>/<name>" fragment, checked on its own).
	if len(golden.EncodingCases) == 0 {
		t.Fatal("encoding_cases is empty")
	}
	seenResource := make(map[string]string, len(golden.EncodingCases))
	seenAtespaced := make(map[string]string)
	for _, tc := range golden.EncodingCases {
		got := encodeGoResource(t, tc.Encoder, tc.A, tc.B)
		if got != tc.Encoded {
			t.Errorf("%s(%q, %q) = %q, want %q", tc.Encoder, tc.A, tc.B, got, tc.Encoded)
		}
		if !tc.RoundTrip {
			t.Errorf("%s(%q, %q): golden round_trip = false", tc.Encoder, tc.A, tc.B)
		}
		label := fmt.Sprintf("%s(%q,%q)", tc.Encoder, tc.A, tc.B)
		if tc.Encoder == "atespaced_id" {
			if prev, dup := seenAtespaced[got]; dup && prev != label {
				t.Errorf("atespaced_id collision: %s and %s -> %q", prev, label, got)
			}
			seenAtespaced[got] = label
		} else {
			if prev, dup := seenResource[got]; dup && prev != label {
				t.Errorf("encoded resource collision: %s and %s -> %q", prev, label, got)
			}
			seenResource[got] = label
		}
	}

	// Check contextualTuples rows.
	if len(golden.ContextualTupleCases) == 0 {
		t.Fatal("contextual_tuple_cases is empty")
	}
	for _, tc := range golden.ContextualTupleCases {
		got := toLeanExtTuples(contextualTuples(tc.Object))
		if !slices.Equal(got, tc.Tuples) {
			t.Errorf("contextualTuples(%q) = %+v, want %+v", tc.Object, got, tc.Tuples)
		}
	}

	// Check scopeCheckKey rows and verify Authorizer's scope cache separates
	// mtls and jwt keys on every cached row.
	if len(golden.ScopeKeyCases) == 0 {
		t.Fatal("scope_key_cases is empty")
	}
	cache := &checkCache{scopeTTL: time.Minute}
	auth := &Authorizer{cache: cache}
	now := time.Now()
	for _, tc := range golden.ScopeKeyCases {
		scopeObj, exact := scopeCanonicalObject(tc.Relation, tc.Object)
		cached := scopeObj != ""
		gotKey := scopeCheckKey{
			kind:     tc.Kind,
			user:     formatUser(tc.UserID),
			relation: tc.Relation,
			scopeObj: scopeObj,
		}
		wantKey := scopeCheckKey{
			kind:     tc.KeyKind,
			user:     tc.KeyUser,
			relation: tc.KeyRelation,
			scopeObj: tc.KeyScopeObj,
		}
		if cached != tc.Cached || exact != tc.Exact || gotKey != wantKey {
			t.Errorf("scope_key(%q, %q, %q, %q) = (cached=%v exact=%v key=%+v), want (cached=%v exact=%v key=%+v)",
				tc.Kind, tc.UserID, tc.Relation, tc.Object, cached, exact, gotKey, tc.Cached, tc.Exact, wantKey)
		}
		if cached {
			auth.putScopeDecision(gotKey, 0, tc.Kind == principal.KindMTLS, now)
		}
	}
	for _, tc := range golden.ScopeKeyCases {
		if !tc.Cached {
			continue
		}
		k := scopeCheckKey{kind: tc.KeyKind, user: tc.KeyUser, relation: tc.KeyRelation, scopeObj: tc.KeyScopeObj}
		allowed, hit := auth.getScopeDecision(k, 0, now)
		wantAllowed := tc.Kind == principal.KindMTLS
		if !hit || allowed != wantAllowed {
			t.Errorf("scope cache isolation for %+v: got (allowed=%v, hit=%v), want (%v, true)",
				k, allowed, hit, wantAllowed)
		}
	}

	// Verify Authorizer.Check keeps all four scopeCheckKey fields (kind, user,
	// relation, and scopeObj) separate when populating and reading the cache.
	sysID := "spiffe://cluster.local/ns/ate-system/sa/atenet-egress"
	sysUser := formatUser(sysID)
	teamAProbe, _ := scopeCanonicalObject(RelationCanGet, ActorObject("team-a", "actor-1"))
	if teamAProbe == "" {
		t.Fatal("expected non-empty scope probe for actor:team-a/actor-1")
	}
	isoAuth := &Authorizer{
		cache:            &checkCache{scopeTTL: time.Minute},
		systemPrincipals: map[string][]string{sysUser: {RoleEgressGateway}},
		checkRawOverride: func(_ context.Context, user, rel, obj string, grants ...*openfgav1.TupleKey) (bool, error) {
			return len(grants) > 0 && user == sysUser && rel == RelationCanGet && obj == teamAProbe, nil
		},
	}
	mtlsCtx := principal.InjectContext(t.Context(), principal.PrincipalInfo{ID: sysID, Kind: principal.KindMTLS})
	jwtCtx := principal.InjectContext(t.Context(), principal.PrincipalInfo{ID: sysID, Kind: principal.KindJWT})
	otherCtx := principal.InjectContext(t.Context(), principal.PrincipalInfo{ID: "other-user", Kind: principal.KindMTLS})
	if err := isoAuth.Check(mtlsCtx, RelationCanGet, ActorObject("team-a", "actor-1")); err != nil {
		t.Fatalf("mtls Check = %v, want nil", err)
	}
	if err := isoAuth.Check(jwtCtx, RelationCanGet, ActorObject("team-a", "actor-1")); apierror.Code(err) != codes.PermissionDenied {
		t.Fatalf("jwt Check after mtls warm = %v, want PermissionDenied", err)
	}
	if err := isoAuth.Check(otherCtx, RelationCanGet, ActorObject("team-a", "actor-1")); apierror.Code(err) != codes.PermissionDenied {
		t.Fatalf("other-user Check after warm = %v, want PermissionDenied", err)
	}
	if err := isoAuth.Check(mtlsCtx, RelationCanUpdate, ActorObject("team-a", "actor-1")); apierror.Code(err) != codes.PermissionDenied {
		t.Fatalf("other-relation Check after warm = %v, want PermissionDenied", err)
	}
	if err := isoAuth.Check(mtlsCtx, RelationCanGet, ActorObject("team-b", "actor-1")); apierror.Code(err) != codes.PermissionDenied {
		t.Fatalf("other-scope Check after warm = %v, want PermissionDenied", err)
	}

	// Verify concurrent scopeFlightKey isolation across auth kind and cache
	// generation.
	t.Run("scopeFlightKey_kind", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			mtlsEntered := make(chan struct{})
			releaseMTLS := make(chan struct{})
			var calls atomic.Int32
			flAuth := &Authorizer{
				cache:            &checkCache{scopeTTL: time.Minute},
				systemPrincipals: map[string][]string{sysUser: {RoleEgressGateway}},
				checkRawOverride: func(ctx context.Context, _, _, _ string, grants ...*openfgav1.TupleKey) (bool, error) {
					calls.Add(1)
					if len(grants) > 0 {
						close(mtlsEntered)
						select {
						case <-releaseMTLS:
							return true, nil
						case <-ctx.Done():
							return false, ctx.Err()
						}
					}
					return false, nil
				},
			}
			mCtx := principal.InjectContext(t.Context(), principal.PrincipalInfo{ID: sysID, Kind: principal.KindMTLS})
			jCtx := principal.InjectContext(t.Context(), principal.PrincipalInfo{ID: sysID, Kind: principal.KindJWT})
			obj := AtespaceObject("team-a")

			mtlsErrCh := make(chan error, 1)
			go func() { mtlsErrCh <- flAuth.Check(mCtx, RelationCanGet, obj) }()
			<-mtlsEntered

			jwtErrCh := make(chan error, 1)
			go func() { jwtErrCh <- flAuth.Check(jCtx, RelationCanGet, obj) }()
			synctest.Wait()

			close(releaseMTLS)
			gotMTLS := <-mtlsErrCh
			gotJWT := <-jwtErrCh
			if gotMTLS != nil {
				t.Errorf("concurrent mtls Check = %v, want nil", gotMTLS)
			}
			if apierror.Code(gotJWT) != codes.PermissionDenied {
				t.Errorf("concurrent jwt Check = %v, want PermissionDenied", gotJWT)
			}
			if got := calls.Load(); got != 2 {
				t.Errorf("scope probe calls = %d, want 2 (mtls and jwt must not share a flight)", got)
			}
		})
	})

	t.Run("scopeFlightKey_generation", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			flCache := &checkCache{scopeTTL: time.Minute}
			gen0Entered := make(chan struct{})
			releaseGen0 := make(chan struct{})
			var calls atomic.Int32
			flAuth := &Authorizer{
				cache: flCache,
				checkRawOverride: func(ctx context.Context, _, _, _ string, _ ...*openfgav1.TupleKey) (bool, error) {
					if calls.Add(1) == 1 {
						close(gen0Entered)
						select {
						case <-releaseGen0:
							return true, nil
						case <-ctx.Done():
							return false, ctx.Err()
						}
					}
					return false, nil
				},
			}
			uCtx := principal.InjectContext(t.Context(), principal.PrincipalInfo{ID: "alice", Kind: principal.KindJWT})
			obj := AtespaceObject("team-a")

			gen0ErrCh := make(chan error, 1)
			go func() { gen0ErrCh <- flAuth.Check(uCtx, RelationCanGet, obj) }()
			<-gen0Entered

			flCache.Invalidate()

			gen1ErrCh := make(chan error, 1)
			go func() { gen1ErrCh <- flAuth.Check(uCtx, RelationCanGet, obj) }()
			synctest.Wait()

			close(releaseGen0)
			<-gen0ErrCh
			gotGen1 := <-gen1ErrCh
			if apierror.Code(gotGen1) != codes.PermissionDenied {
				t.Errorf("post-Invalidate concurrent Check = %v, want PermissionDenied", gotGen1)
			}
			if got := calls.Load(); got != 2 {
				t.Errorf("scope probe calls = %d, want 2 (pre/post-Invalidate must not share a flight)", got)
			}
			if err := flAuth.Check(uCtx, RelationCanGet, obj); apierror.Code(err) != codes.PermissionDenied {
				t.Errorf("follow-up Check after gen0 completes = %v, want PermissionDenied", err)
			}
		})
	})
}

func resolveLeanTraceCheckBin(t *testing.T) (string, bool) {
	t.Helper()
	bin := os.Getenv(leanTraceCheckBinEnv)
	if bin == "" {
		t.Logf("%s is unset; skipping live Lean differential oracle", leanTraceCheckBinEnv)
		return "", false
	}
	info, err := os.Stat(bin)
	if err != nil {
		t.Fatalf("%s=%q is not accessible: %v", leanTraceCheckBinEnv, bin, err)
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		t.Fatalf("%s=%q is not an executable file (mode=%v)", leanTraceCheckBinEnv, bin, info.Mode())
	}
	return bin, true
}

func runLeanAuthzExtBatch(t *testing.T, bin string, queries []any) ([][]byte, [][]byte) {
	t.Helper()
	var in bytes.Buffer
	enc := json.NewEncoder(&in)
	enc.SetEscapeHTML(false)
	reqLines := make([][]byte, 0, len(queries))
	for i, q := range queries {
		start := in.Len()
		if err := enc.Encode(q); err != nil {
			t.Fatalf("encode query %d: %v", i, err)
		}
		reqLines = append(reqLines, bytes.Clone(bytes.TrimSuffix(in.Bytes()[start:], []byte("\n"))))
	}
	tmpPath := filepath.Join(t.TempDir(), "queries.ndjson")
	if err := os.WriteFile(tmpPath, in.Bytes(), 0o600); err != nil {
		t.Fatalf("write %s: %v", tmpPath, err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "authz-ext", tmpPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("trace_check authz-ext failed (%v): stderr=%s", err, stderr.String())
	}

	var lines [][]byte
	sc := bufio.NewScanner(&stdout)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		lines = append(lines, bytes.Clone(line))
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan trace_check stdout: %v", err)
	}
	if len(lines) != len(queries) {
		t.Fatalf("trace_check returned %d lines for %d queries (stderr=%s)",
			len(lines), len(queries), stderr.String())
	}
	return reqLines, lines
}

func rlOracleString(rt *rapid.T, label string) string {
	tokens := []string{
		"", "a", "x", "0", "_", "-", ".", "@",
		":", "/", "#", " ", "*", "%",
		"%25", "%3A", "%23", "%20", "%2A", "%2F", "%2f", "%00",
		"user:", "atespace:", "worker:", "actor:", "global:root", scopeProbeSuffix,
		"\x00", "\t", "\n", "\r", "\x1f", "\u00a0", "é", "日", "😀",
		"\"", "\\", "<", ">", "&",
	}
	if rapid.IntRange(0, 4).Draw(rt, label+"_mode") == 0 {
		return rapid.String().Draw(rt, label+"_any")
	}
	n := rapid.IntRange(0, 6).Draw(rt, label+"_len")
	var sb strings.Builder
	for range n {
		sb.WriteString(rapid.SampledFrom(tokens).Draw(rt, label+"_tok"))
	}
	return sb.String()
}

func TestRLLeanAuthzOracleEncoders(t *testing.T) {
	bin, ok := resolveLeanTraceCheckBin(t)
	if !ok {
		return
	}

	type oracleExpect struct {
		desc  string
		check func(line []byte) error
	}
	var (
		queries []any
		expects []oracleExpect
	)
	unaryEncoders := []string{"format_user", "atespace", "worker", "csi_driver", "external_volume_class"}
	binaryEncoders := []string{"atespaced_id", "actor", "actor_template", "tag", "external_volume"}
	relations := []string{
		RelationCanGet, RelationCanResume, RelationCanSuspend, RelationCanRevert,
		RelationCanUseTemplate, RelationCanUseTag, RelationCanListAtespaces,
		"can_mint_worker_actor_credential", "host_node", "unknown_rel",
	}

	type encRecord struct {
		isAtespaced bool
		label       string
		encoded     string
	}
	var (
		iters, cachedHits, exactHits, bypassHits, emptyInputs int
		records                                               []encRecord
	)

	// Always include global_root once.
	queries = append(queries, map[string]string{"op": "encode", "encoder": "global_root"})
	expects = append(expects, oracleExpect{
		desc: "encode global_root",
		check: func(line []byte) error {
			var resp struct {
				Encoded   string `json:"encoded"`
				RoundTrip bool   `json:"round_trip"`
			}
			if err := decodeStrictJSON(line, &resp); err != nil {
				return err
			}
			if resp.Encoded != GlobalRootObject || !resp.RoundTrip {
				return fmt.Errorf("got %+v, want (%q, true)", resp, GlobalRootObject)
			}
			return nil
		},
	})

	rapid.Check(t, func(rt *rapid.T) {
		iters++
		a := rlOracleString(rt, "a")
		b := rlOracleString(rt, "b")
		if a == "" || b == "" {
			emptyInputs++
		}

		for _, encName := range unaryEncoders {
			want := encodeGoResource(rt, encName, a, "")
			label := fmt.Sprintf("%s(%q)", encName, a)
			records = append(records, encRecord{label: label, encoded: want})
			queries = append(queries, map[string]string{"op": "encode", "encoder": encName, "a": a})
			expects = append(expects, oracleExpect{
				desc: label,
				check: func(line []byte) error {
					var resp struct {
						Encoded   string `json:"encoded"`
						RoundTrip bool   `json:"round_trip"`
					}
					if err := decodeStrictJSON(line, &resp); err != nil {
						return err
					}
					if resp.Encoded != want || !resp.RoundTrip {
						return fmt.Errorf("lean=(%q, rt=%v) go=%q", resp.Encoded, resp.RoundTrip, want)
					}
					return nil
				},
			})
		}

		for _, encName := range binaryEncoders {
			want := encodeGoResource(rt, encName, a, b)
			label := fmt.Sprintf("%s(%q,%q)", encName, a, b)
			records = append(records, encRecord{
				isAtespaced: encName == "atespaced_id",
				label:       label,
				encoded:     want,
			})
			queries = append(queries, map[string]string{"op": "encode", "encoder": encName, "a": a, "b": b})
			expects = append(expects, oracleExpect{
				desc: label,
				check: func(line []byte) error {
					var resp struct {
						Encoded   string `json:"encoded"`
						RoundTrip bool   `json:"round_trip"`
					}
					if err := decodeStrictJSON(line, &resp); err != nil {
						return err
					}
					if resp.Encoded != want || !resp.RoundTrip {
						return fmt.Errorf("lean=(%q, rt=%v) go=%q", resp.Encoded, resp.RoundTrip, want)
					}
					return nil
				},
			})
		}

		// Test contextualTuples and scopeCheckKey on both encoded and raw strings.
		obj := rapid.SampledFrom([]string{
			GlobalRootObject,
			AtespaceObject(a),
			WorkerObject(a),
			CSIDriverObject(a),
			ExternalVolumeClassObject(a),
			ActorObject(a, b),
			ActorTemplateObject(a, b),
			TagObject(a, b),
			ExternalVolumeObject(a, b),
			a,
			"global:" + a,
			"atespace:" + a,
			"worker:" + a,
			"worker:" + a + "/" + b,
			"actor:" + a + "/" + b,
		}).Draw(rt, "obj")
		wantTuples := toLeanExtTuples(contextualTuples(obj))
		queries = append(queries, map[string]string{"op": "contextual_tuples", "object": obj})
		expects = append(expects, oracleExpect{
			desc: fmt.Sprintf("contextual_tuples(%q)", obj),
			check: func(line []byte) error {
				var resp struct {
					Tuples []leanExtTuple `json:"tuples"`
				}
				if err := decodeStrictJSON(line, &resp); err != nil {
					return err
				}
				if !slices.Equal(resp.Tuples, wantTuples) {
					return fmt.Errorf("lean=%+v go=%+v", resp.Tuples, wantTuples)
				}
				return nil
			},
		})

		kind := rapid.SampledFrom([]string{principal.KindMTLS, principal.KindJWT}).Draw(rt, "kind")
		rel := rapid.SampledFrom(relations).Draw(rt, "rel")
		uid := rlOracleString(rt, "uid")
		scopeObj, exact := scopeCanonicalObject(rel, obj)
		cached := scopeObj != ""
		switch {
		case !cached:
			bypassHits++
		case exact:
			exactHits++
		default:
			cachedHits++
		}
		wantUser := formatUser(uid)
		queries = append(queries, map[string]string{
			"op": "scope_key", "kind": kind, "user_id": uid, "relation": rel, "object": obj,
		})
		expects = append(expects, oracleExpect{
			desc: fmt.Sprintf("scope_key(%q,%q,%q,%q)", kind, uid, rel, obj),
			check: func(line []byte) error {
				var resp struct {
					Cached      bool   `json:"cached"`
					Exact       bool   `json:"exact"`
					KeyKind     string `json:"key_kind"`
					KeyUser     string `json:"key_user"`
					KeyRelation string `json:"key_relation"`
					KeyScopeObj string `json:"key_scope_obj"`
				}
				if err := decodeStrictJSON(line, &resp); err != nil {
					return err
				}
				if resp.Cached != cached || resp.Exact != exact ||
					resp.KeyKind != kind || resp.KeyUser != wantUser ||
					resp.KeyRelation != rel || resp.KeyScopeObj != scopeObj {
					return fmt.Errorf("lean=%+v go=(cached=%v exact=%v kind=%q user=%q rel=%q scope=%q)",
						resp, cached, exact, kind, wantUser, rel, scopeObj)
				}
				return nil
			},
		})
	})

	if iters == 0 {
		t.Logf("rapid ran 0 checks; skipping empty oracle batch")
		return
	}
	if len(queries) == 0 {
		t.Fatalf("rapid ran %d checks but produced 0 queries", iters)
	}

	// Check cross-iteration injectivity after rapid.Check so shrinking stays
	// stateless.
	seenResources := map[string]string{GlobalRootObject: "global_root()"}
	seenAtespaced := make(map[string]string)
	for _, rec := range records {
		if rec.isAtespaced {
			if prev, dup := seenAtespaced[rec.encoded]; dup && prev != rec.label {
				t.Errorf("Go atespaced_id collision: %s and %s -> %q", prev, rec.label, rec.encoded)
			}
			seenAtespaced[rec.encoded] = rec.label
		} else {
			if prev, dup := seenResources[rec.encoded]; dup && prev != rec.label {
				t.Errorf("Go encoder collision: %s and %s -> %q", prev, rec.label, rec.encoded)
			}
			seenResources[rec.encoded] = rec.label
		}
	}

	const maxLoggedMismatches = 10
	reqLines, lines := runLeanAuthzExtBatch(t, bin, queries)
	var mismatches int
	for i, exp := range expects {
		if err := exp.check(lines[i]); err != nil {
			mismatches++
			if mismatches <= maxLoggedMismatches {
				t.Errorf("line %d (%s): %v\nquery: %s", i+1, exp.desc, err, reqLines[i])
			}
		}
	}
	if mismatches > maxLoggedMismatches {
		t.Errorf("encoder oracle: %d additional mismatches omitted (total %d)",
			mismatches-maxLoggedMismatches, mismatches)
	}
	t.Logf("encoder oracle: queries=%d emptyInputs=%d scope(probe=%d exact=%d bypass=%d)",
		len(queries), emptyInputs, cachedHits, exactHits, bypassHits)
}

func TestRLLeanAuthzOracleOpenFGA(t *testing.T) {
	bin, ok := resolveLeanTraceCheckBin(t)
	if !ok {
		return
	}

	sys := SystemPrincipals{
		ControllerSPIFFEID:       "spiffe://cluster.local/ns/ate-system/sa/ate-controller",
		EgressGatewaySPIFFEIDs:   []string{"spiffe://cluster.local/ns/ate-system/sa/atenet-egress"},
		IngressRouterSPIFFEIDs:   []string{"spiffe://cluster.local/ns/ate-system/sa/atenet-router"},
		APIServerSidecarSPIFFEID: "spiffe://cluster.local/ns/ate-system/sa/ate-api-server",
	}
	bootstrapOwners := []string{"boot:admin"}
	// Build candidate permissions directly from embedded model.fga before
	// starting Postgres so 0-check runs (e.g. -short -rapid.checks=1) exit fast.
	model, err := transformer.TransformDSLToProto(modelDSL)
	if err != nil {
		t.Fatalf("TransformDSLToProto: %v", err)
	}
	type targetCase struct {
		object   string
		relation string
	}
	spaces := []string{"team-a", "team-b"}
	actors := []string{"actor-1", "actor-2"}
	workers := []string{"w-1", "w-2"}
	nodes := []string{"n-1", "n-2"}
	objectsByType := map[string][]string{
		"global":                {"global:root"},
		"worker":                {"worker:w-1", "worker:w-2"},
		"csi_driver":            {"csi_driver:csi-1"},
		"external_volume_class": {"external_volume_class:evc-1"},
		"atespace":              {"atespace:team-a", "atespace:team-b"},
		"actor_template":        {"actor_template:team-a/t-1", "actor_template:team-b/t-1"},
		"tag":                   {"tag:team-a/v-1", "tag:team-b/v-1"},
		"external_volume":       {"external_volume:team-a/vol-1", "external_volume:team-b/vol-1"},
		"actor": {
			"actor:team-a/actor-1", "actor:team-a/actor-2",
			"actor:team-b/actor-1", "actor:team-b/actor-2",
		},
	}
	relsByType := make(map[string][]string)
	var canTypes []string
	for _, td := range model.GetTypeDefinitions() {
		var rels []string
		for rel := range td.GetRelations() {
			if strings.HasPrefix(rel, "can_") {
				rels = append(rels, rel)
			}
		}
		if len(rels) == 0 {
			continue
		}
		if len(objectsByType[td.GetType()]) == 0 {
			t.Fatalf("model.fga type %q has %d can_* relations but no entries in objectsByType",
				td.GetType(), len(rels))
		}
		slices.Sort(rels)
		relsByType[td.GetType()] = rels
		canTypes = append(canTypes, td.GetType())
	}
	slices.Sort(canTypes)
	drawTarget := func(rt *rapid.T, label string) targetCase {
		ot := rapid.SampledFrom(canTypes).Draw(rt, label+"_type")
		rel := rapid.SampledFrom(relsByType[ot]).Draw(rt, label+"_rel")
		obj := rapid.SampledFrom(objectsByType[ot]).Draw(rt, label+"_obj")
		return targetCase{object: obj, relation: rel}
	}

	rawUsers := []string{
		"alice", "bob:1", "bob%3A1", "carol/x", "boot:admin",
		sys.ControllerSPIFFEID, sys.EgressGatewaySPIFFEIDs[0],
		sys.IngressRouterSPIFFEIDs[0], sys.APIServerSidecarSPIFFEID,
	}
	type leanSysEntry struct {
		ID   string `json:"id"`
		Role string `json:"role"`
	}
	// Pass raw, unencoded IDs to Lean's authz_raw op so Lean applies its own
	// formatUser and contextualTuples independently of Go.
	leanBoot := slices.Clone(bootstrapOwners)
	leanSys := []leanSysEntry{
		{ID: sys.ControllerSPIFFEID, Role: RoleController},
		{ID: sys.EgressGatewaySPIFFEIDs[0], Role: RoleEgressGateway},
		{ID: sys.IngressRouterSPIFFEIDs[0], Role: RoleIngressRouter},
		{ID: sys.APIServerSidecarSPIFFEID, Role: RoleAPIServerSidecar},
	}
	sysRoleByRaw := map[string]string{
		sys.ControllerSPIFFEID:        RoleController,
		sys.EgressGatewaySPIFFEIDs[0]: RoleEgressGateway,
		sys.IngressRouterSPIFFEIDs[0]: RoleIngressRouter,
		sys.APIServerSidecarSPIFFEID:  RoleAPIServerSidecar,
	}

	type sysProbeSpec struct {
		rawID     string
		objType   string
		relation  string
		pairedRel string
	}
	// Ordered so the first four entries cover all four system roles even under -short.
	sysProbes := []sysProbeSpec{
		{sys.APIServerSidecarSPIFFEID, "actor", RelationCanGet, "can_delete"},
		{sys.IngressRouterSPIFFEIDs[0], "actor", RelationCanResume, "can_delete"},
		{sys.EgressGatewaySPIFFEIDs[0], "actor", "can_mint_actor_jwt", "can_delete"},
		{sys.ControllerSPIFFEID, "global", "can_create_worker", "can_create_atespace"},
		{sys.EgressGatewaySPIFFEIDs[0], "actor", RelationCanGet, RelationCanUpdate},
		{sys.EgressGatewaySPIFFEIDs[0], "actor", "can_mint_actor_certificate", "can_delete"},
		{sys.ControllerSPIFFEID, "worker", RelationCanUpdate, "can_delete"},
		{sys.IngressRouterSPIFFEIDs[0], "global", "can_list_actors", "can_create_atespace"},
	}

	type authzRawQuery struct {
		Op               string            `json:"op"`
		PrincipalType    string            `json:"principal_type"`
		PrincipalID      string            `json:"principal_id"`
		Relation         string            `json:"relation"`
		Object           string            `json:"object"`
		Tuples           []leanExtRawTuple `json:"tuples"`
		AuthKind         string            `json:"auth_kind,omitempty"`
		BootstrapOwners  []string          `json:"bootstrap_owners,omitempty"`
		SystemPrincipals []leanSysEntry    `json:"system_principals,omitempty"`
	}
	type authzExpect struct {
		graphIdx      int
		desc          string
		rawAllowed    bool
		hasCached     bool
		cachedAllowed bool
	}

	// Keep default DB-backed graph rounds bounded (25 default, 6 under -short),
	// and scale up when -rapid.checks is explicitly set.
	maxGraphs := 25
	checksPerGraph := 10
	if testing.Short() {
		maxGraphs = 6
		checksPerGraph = 4
	}
	explicitChecks := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "rapid.checks" {
			explicitChecks = true
		}
	})
	if explicitChecks {
		if f := flag.Lookup("rapid.checks"); f != nil {
			if n, convErr := strconv.Atoi(f.Value.String()); convErr == nil && n > 0 {
				if testing.Short() {
					n /= 5
				}
				if n <= maxGraphs {
					maxGraphs = n
				} else {
					maxGraphs = max(maxGraphs, n/4)
				}
			}
		}
	}

	type sampledProbe struct {
		isNode     bool
		directOnly bool
		rawID      string
		authKind   string
		target     targetCase
	}
	type sampledGraph struct {
		tuples []leanExtRawTuple
		probes []sampledProbe
	}
	var (
		graphs          []sampledGraph
		iters           int
		storedSysTuples int
	)
	globalRoles := []string{RoleOwner, RoleViewer}
	atespaceRoles := []string{RoleOwner, RoleEditor, RoleViewer}
	actorDirectRels := []string{RelationCanResume, RelationCanSuspend, RelationCanRevert}
	authKinds := []string{principal.KindMTLS, principal.KindJWT}

	rapid.Check(t, func(rt *rapid.T) {
		iters++
		if len(graphs) >= maxGraphs {
			return
		}
		gi := len(graphs)
		seen := make(map[leanExtRawTuple]struct{})
		hasScopeRole := make(map[string]bool)
		var tuples []leanExtRawTuple
		add := func(tk leanExtRawTuple) {
			if _, dup := seen[tk]; dup {
				return
			}
			seen[tk] = struct{}{}
			tuples = append(tuples, tk)
			if tk.UserType == "user" {
				if tk.Object == "global:root" || strings.HasPrefix(tk.Object, "atespace:") {
					hasScopeRole[tk.UserID] = true
				}
				if _, isSys := sysRoleByRaw[tk.UserID]; isSys || tk.UserID == "boot:admin" {
					storedSysTuples++
				}
			}
		}
		nTuples := rapid.IntRange(0, 12).Draw(rt, "n_tuples")
		for range nTuples {
			switch rapid.IntRange(0, 4).Draw(rt, "tuple_kind") {
			case 0:
				u := rapid.SampledFrom(rawUsers).Draw(rt, "gu")
				r := rapid.SampledFrom(globalRoles).Draw(rt, "gr")
				add(leanExtRawTuple{UserType: "user", UserID: u, Relation: r, Object: "global:root"})
			case 1:
				u := rapid.SampledFrom(rawUsers).Draw(rt, "au")
				r := rapid.SampledFrom(atespaceRoles).Draw(rt, "ar")
				sp := rapid.SampledFrom(spaces).Draw(rt, "as")
				add(leanExtRawTuple{UserType: "user", UserID: u, Relation: r, Object: "atespace:" + sp})
			case 2:
				u := rapid.SampledFrom(rawUsers).Draw(rt, "du")
				r := rapid.SampledFrom(actorDirectRels).Draw(rt, "dr")
				sp := rapid.SampledFrom(spaces).Draw(rt, "ds")
				ac := rapid.SampledFrom(actors).Draw(rt, "da")
				add(leanExtRawTuple{UserType: "user", UserID: u, Relation: r, Object: "actor:" + sp + "/" + ac})
			case 3:
				sp := rapid.SampledFrom(spaces).Draw(rt, "ws")
				ac := rapid.SampledFrom(actors).Draw(rt, "wa")
				w := rapid.SampledFrom(workers).Draw(rt, "ww")
				add(leanExtRawTuple{UserType: "worker", UserID: w, Relation: "scheduled_worker", Object: "actor:" + sp + "/" + ac})
			case 4:
				w := rapid.SampledFrom(workers).Draw(rt, "nw")
				n := rapid.SampledFrom(nodes).Draw(rt, "nn")
				add(leanExtRawTuple{UserType: "node", UserID: n, Relation: "host_node", Object: "worker:" + w})
			}
		}

		// Targeted tuples and probes for system principals, direct-only actor
		// relations, linked node -> worker -> actor chains, and percent-encoded
		// user/scope/relation separation.
		var probes []sampledProbe
		sp := sysProbes[gi%len(sysProbes)]
		spObj := rapid.SampledFrom(objectsByType[sp.objType]).Draw(rt, "sys_obj")
		probes = append(probes,
			sampledProbe{rawID: sp.rawID, authKind: principal.KindMTLS, target: targetCase{object: spObj, relation: sp.relation}},
			sampledProbe{rawID: sp.rawID, authKind: principal.KindMTLS, target: targetCase{object: spObj, relation: sp.pairedRel}},
		)

		dUser := ""
		for _, cand := range []string{"alice", "carol/x", "bob%3A1", "bob:1"} {
			if !hasScopeRole[cand] {
				dUser = cand
				break
			}
		}
		isDirectOnly := dUser != "" && dUser != "bob:1"
		if dUser == "" {
			dUser = rapid.SampledFrom(rawUsers[:4]).Draw(rt, "direct_user")
		}
		dRel := actorDirectRels[gi%len(actorDirectRels)]
		dObj := rapid.SampledFrom(objectsByType["actor"]).Draw(rt, "direct_actor")
		dKind := rapid.SampledFrom(authKinds).Draw(rt, "direct_kind")
		add(leanExtRawTuple{UserType: "user", UserID: dUser, Relation: dRel, Object: dObj})
		probes = append(probes, sampledProbe{
			directOnly: isDirectOnly,
			rawID:      dUser,
			authKind:   dKind,
			target:     targetCase{object: dObj, relation: dRel},
		})

		chainNode := rapid.SampledFrom(nodes).Draw(rt, "chain_node")
		chainWorker := rapid.SampledFrom(workers).Draw(rt, "chain_worker")
		chainActor := rapid.SampledFrom(objectsByType["actor"]).Draw(rt, "chain_actor")
		add(leanExtRawTuple{UserType: "worker", UserID: chainWorker, Relation: "scheduled_worker", Object: chainActor})
		add(leanExtRawTuple{UserType: "node", UserID: chainNode, Relation: "host_node", Object: "worker:" + chainWorker})
		probes = append(probes, sampledProbe{
			isNode: true,
			rawID:  chainNode,
			target: targetCase{object: chainActor, relation: "can_mint_worker_actor_credential"},
		})

		add(leanExtRawTuple{UserType: "user", UserID: "bob:1", Relation: RoleViewer, Object: "atespace:team-a"})
		probes = append(probes, sampledProbe{
			rawID:    "bob:1",
			authKind: principal.KindJWT,
			target:   targetCase{object: "atespace:team-a", relation: RelationCanGet},
		})
		switch gi % 3 {
		case 0:
			probes = append(probes, sampledProbe{rawID: "bob%3A1", authKind: principal.KindJWT, target: targetCase{object: "atespace:team-a", relation: RelationCanGet}})
		case 1:
			probes = append(probes, sampledProbe{rawID: "bob:1", authKind: principal.KindJWT, target: targetCase{object: "atespace:team-b", relation: RelationCanGet}})
		case 2:
			probes = append(probes, sampledProbe{rawID: "bob:1", authKind: principal.KindJWT, target: targetCase{object: "atespace:team-a", relation: "can_delete"}})
		}

		for range checksPerGraph {
			isNode := rapid.IntRange(0, 5).Draw(rt, "is_node") == 5
			var rawID, authKind string
			var tgt targetCase
			if isNode {
				rawID = rapid.SampledFrom(nodes).Draw(rt, "node_id")
				if rapid.Bool().Draw(rt, "node_mint") {
					tgt = targetCase{
						object:   rapid.SampledFrom(objectsByType["actor"]).Draw(rt, "node_actor"),
						relation: "can_mint_worker_actor_credential",
					}
				} else {
					tgt = drawTarget(rt, "node_tgt")
				}
			} else {
				rawID = rapid.SampledFrom(rawUsers).Draw(rt, "user_id")
				authKind = rapid.SampledFrom(authKinds).Draw(rt, "kind")
				tgt = drawTarget(rt, "user_tgt")
			}
			probes = append(probes, sampledProbe{isNode: isNode, rawID: rawID, authKind: authKind, target: tgt})
		}
		graphs = append(graphs, sampledGraph{tuples: tuples, probes: probes})
	})

	if iters == 0 {
		t.Logf("rapid ran 0 checks; skipping empty oracle batch")
		return
	}
	if iters > len(graphs) {
		t.Logf("openfga oracle: capped %d rapid checks to %d DB-backed graphs", iters, len(graphs))
	}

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

	authCached, pmCached, err := New(ctx, pool, cachedSrv, bootstrapOwners, sys, WithCheckCache(cache))
	if err != nil {
		t.Fatalf("authz.New: %v", err)
	}

	encodeGoTupleUser := func(tk leanExtRawTuple) string {
		switch tk.UserType {
		case "user":
			return formatUser(tk.UserID)
		case "worker":
			return WorkerObject(tk.UserID)
		case "node":
			return "node:" + tk.UserID
		default:
			t.Fatalf("unexpected raw tuple user_type %q", tk.UserType)
			return ""
		}
	}

	var (
		queries          []any
		expects          []authzExpect
		allowCount       int
		denyCount        int
		nodeAllows       int
		directOnlyAllows int
		sysAllowByRole   = make(map[string]int)
	)

	for gi, g := range graphs {
		if _, err := pool.Exec(ctx, "DELETE FROM tuple WHERE store = $1", storeID); err != nil {
			t.Fatalf("graph %d: clear tuples: %v", gi, err)
		}
		if len(g.tuples) > 0 {
			seenGo := make(map[leanExtTuple]struct{}, len(g.tuples))
			tks := make([]*openfgav1.TupleKey, 0, len(g.tuples))
			for _, tk := range g.tuples {
				enc := leanExtTuple{User: encodeGoTupleUser(tk), Relation: tk.Relation, Object: tk.Object}
				if _, dup := seenGo[enc]; dup {
					continue
				}
				seenGo[enc] = struct{}{}
				tks = append(tks, &openfgav1.TupleKey{User: enc.User, Relation: enc.Relation, Object: enc.Object})
			}
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatalf("graph %d: pool.Begin: %v", gi, err)
			}
			if _, err := rawSrv.Write(ContextWithTx(ctx, tx), &openfgav1.WriteRequest{
				StoreId:              storeID,
				AuthorizationModelId: modelID,
				Writes:               &openfgav1.WriteRequestWrites{TupleKeys: tks},
			}); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("graph %d: write tuples: %v", gi, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("graph %d: tx.Commit: %v", gi, err)
			}
		}
		pmCached.InvalidateCache()

		for pi, pr := range g.probes {
			rawCtxTuples := slices.Clone(contextualTuples(pr.target.object))

			q := authzRawQuery{
				Op:          "authz_raw",
				PrincipalID: pr.rawID,
				Relation:    pr.target.relation,
				Object:      pr.target.object,
				Tuples:      g.tuples,
			}
			if q.Tuples == nil {
				q.Tuples = []leanExtRawTuple{}
			}

			var fgaUser string
			if pr.isNode {
				q.PrincipalType = "node"
				fgaUser = "node:" + pr.rawID
			} else {
				q.PrincipalType = "user"
				fgaUser = formatUser(pr.rawID)
				q.AuthKind = pr.authKind
				q.BootstrapOwners = leanBoot
				q.SystemPrincipals = leanSys
				if pr.authKind == principal.KindMTLS {
					if role, ok := sysRoleByRaw[pr.rawID]; ok {
						rawCtxTuples = append(rawCtxTuples, &openfgav1.TupleKey{
							User: fgaUser, Relation: role, Object: GlobalRootObject,
						})
					}
				}
				if pr.rawID == "boot:admin" {
					rawCtxTuples = append(rawCtxTuples, &openfgav1.TupleKey{
						User: fgaUser, Relation: RoleOwner, Object: GlobalRootObject,
					})
				}
			}

			var ctxKeys *openfgav1.ContextualTupleKeys
			if len(rawCtxTuples) > 0 {
				ctxKeys = &openfgav1.ContextualTupleKeys{TupleKeys: rawCtxTuples}
			}
			checkCtx, cancel := context.WithTimeout(ctx, checkTimeout)
			resp, err := rawSrv.Check(checkCtx, &openfgav1.CheckRequest{
				StoreId:              storeID,
				AuthorizationModelId: modelID,
				TupleKey: &openfgav1.CheckRequestTupleKey{
					User: fgaUser, Relation: pr.target.relation, Object: pr.target.object,
				},
				ContextualTuples: ctxKeys,
			})
			cancel()
			if err != nil {
				t.Fatalf("graph %d probe %d: raw Check(%s, %s, %s): %v",
					gi, pi, fgaUser, pr.target.relation, pr.target.object, err)
			}
			rawAllowed := resp.GetAllowed()

			var hasCached, cachedAllowed bool
			if !pr.isNode {
				hasCached = true
				cCtx, cCancel := context.WithTimeout(ctx, checkTimeout)
				pCtx := principal.InjectContext(cCtx, principal.PrincipalInfo{ID: pr.rawID, Kind: pr.authKind})
				cErr := authCached.Check(pCtx, pr.target.relation, pr.target.object)
				cCancel()
				switch {
				case cErr == nil:
					cachedAllowed = true
				case apierror.Code(cErr) == codes.PermissionDenied:
					cachedAllowed = false
				default:
					t.Fatalf("graph %d probe %d: cached Check(%s/%s, %s, %s): %v",
						gi, pi, pr.authKind, pr.rawID, pr.target.relation, pr.target.object, cErr)
				}
			}

			if rawAllowed {
				allowCount++
				if pr.isNode {
					nodeAllows++
				}
				if pr.directOnly {
					directOnlyAllows++
				}
				if role, isSys := sysRoleByRaw[pr.rawID]; isSys && pr.authKind == principal.KindMTLS {
					sysAllowByRole[role]++
				}
			} else {
				denyCount++
			}

			queries = append(queries, q)
			expects = append(expects, authzExpect{
				graphIdx: gi,
				desc: fmt.Sprintf("g%d/p%d (%s:%s kind=%s %s %s)",
					gi, pi, q.PrincipalType, pr.rawID, pr.authKind, pr.target.relation, pr.target.object),
				rawAllowed:    rawAllowed,
				hasCached:     hasCached,
				cachedAllowed: cachedAllowed,
			})
		}
	}

	if len(queries) == 0 {
		t.Fatalf("rapid ran %d checks but produced 0 queries", iters)
	}

	const maxLoggedMismatches = 10
	reqLines, lines := runLeanAuthzExtBatch(t, bin, queries)
	var mismatches int
	reportMismatch := func(i int, exp authzExpect, msg string) {
		mismatches++
		if mismatches <= maxLoggedMismatches {
			t.Errorf("line %d %s: %s\nquery: %s\ntuples: %+v",
				i+1, exp.desc, msg, reqLines[i], graphs[exp.graphIdx].tuples)
		}
	}
	for i, exp := range expects {
		var resp struct {
			Allowed    bool `json:"allowed"`
			FGAAllowed bool `json:"fga_allowed"`
		}
		if err := decodeStrictJSON(lines[i], &resp); err != nil {
			reportMismatch(i, exp, fmt.Sprintf("decode: %v", err))
			continue
		}
		if resp.Allowed != resp.FGAAllowed {
			reportMismatch(i, exp, fmt.Sprintf("lean eval=%v != fga_eval=%v", resp.Allowed, resp.FGAAllowed))
		}
		if resp.Allowed != exp.rawAllowed {
			reportMismatch(i, exp, fmt.Sprintf("lean=%v != rawOpenFGA=%v", resp.Allowed, exp.rawAllowed))
		}
		if exp.hasCached && resp.Allowed != exp.cachedAllowed {
			reportMismatch(i, exp, fmt.Sprintf("lean=%v != cachedAuthorizer=%v", resp.Allowed, exp.cachedAllowed))
		}
	}
	if mismatches > maxLoggedMismatches {
		t.Errorf("openfga oracle: %d additional mismatches omitted (total %d)",
			mismatches-maxLoggedMismatches, mismatches)
	}
	t.Logf("openfga oracle: graphs=%d queries=%d allow=%d deny=%d nodeAllow=%d directOnlyAllow=%d storedSysTuples=%d sysAllow(ctrl=%d egr=%d ing=%d side=%d)",
		len(graphs), len(queries), allowCount, denyCount, nodeAllows, directOnlyAllows, storedSysTuples,
		sysAllowByRole[RoleController], sysAllowByRole[RoleEgressGateway],
		sysAllowByRole[RoleIngressRouter], sysAllowByRole[RoleAPIServerSidecar])
}
