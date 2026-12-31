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

// FORK-ONLY(substrate-rl): Lean 4 golden conformance, rapid property tests, and
// live differential oracle for object-store credential downscoping.

package gcsboundary

import (
	"bufio"
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/cel-go/cel"
	"go.uber.org/goleak"
	exprpb "google.golang.org/genproto/googleapis/api/expr/v1alpha1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"pgregory.net/rapid"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/internal/actoridjwt"
	"go.ate.dev/substrate/internal/localca"
	"go.ate.dev/substrate/internal/localjwtauthority"
	"go.ate.dev/substrate/internal/objectstoreplugin/actorauthz"
	"go.ate.dev/substrate/internal/objectstoreplugin/actorlookup"
	"go.ate.dev/substrate/internal/objectstoreplugin/actorscope"
	"go.ate.dev/substrate/internal/oidcjwt"
	"go.ate.dev/substrate/internal/resources"
	"go.ate.dev/substrate/internal/testcert"
	pubauthz "go.ate.dev/substrate/pkg/objectstore/actorauthz"
)

const (
	rlGoldenPath     = "testdata/rl_objectstore_model.golden.json"
	rlTraceCheckEnv  = "ATE_LEAN_TRACE_CHECK_BIN"
	rlTestServerName = "api.ate-system.svc"
	rlBaseIssuer     = "https://idp.ate-system.svc"
	rlBaseNow        = int64(1800000000)
	rlSkewSec        = int64(300)
)

type rlFataler interface {
	Helper()
	Fatalf(format string, args ...any)
}

type rlGoldenTable struct {
	SchemaVersion            int                `json:"schema_version"`
	Constants                rlGoldenConstants  `json:"constants"`
	AllActorStates           []string           `json:"all_actor_states"`
	TransferStates           []string           `json:"transfer_states"`
	AllSnapshotOwners        []string           `json:"all_snapshot_owners"`
	AllSnapshotStorageStates []string           `json:"all_snapshot_storage_states"`
	ScopeCases               []rlScopeCase      `json:"scope_cases"`
	BoundaryCases            []rlBoundaryCase   `json:"boundary_cases"`
	CELCases                 []rlCELCase        `json:"cel_cases"`
	AuthzCases               []rlAuthzCase      `json:"authz_cases"`
	PublicSizeCases          []rlPublicSizeCase `json:"public_size_cases"`
}

type rlGoldenConstants struct {
	Audience           string   `json:"audience"`
	MaxJWTSize         int      `json:"max_jwt_size"`
	PermittedSkewSec   int64    `json:"permitted_skew_sec"`
	MaxRules           int      `json:"max_rules"`
	MaxResourceNameLen int      `json:"max_resource_name_len"`
	MaxGCSResourceName int      `json:"max_gcs_resource_name"`
	RoleObjectViewer   string   `json:"role_object_viewer"`
	RoleObjectAdmin    string   `json:"role_object_admin"`
	SupportedAlgs      []string `json:"supported_algs"`
}

type rlGrantJSON struct {
	URI    string `json:"uri"`
	Access string `json:"access"`
}

type rlGrantInputJSON struct {
	Scheme string `json:"scheme"`
	Bucket string `json:"bucket"`
	Path   string `json:"path"`
	Access string `json:"access"`
}

type rlRuleJSON struct {
	Resource     string   `json:"resource"`
	Permissions  []string `json:"permissions"`
	Condition    string   `json:"condition"`
	ObjectPrefix string   `json:"object_prefix"`
}

type rlSnapGenJSON struct {
	Owner        string `json:"owner"`
	DurableState string `json:"durable_state"`
	URI          string `json:"uri"`
}

type rlClaimsJSON struct {
	Atespace  string `json:"atespace"`
	ActorName string `json:"actor_name"`
	ActorUID  string `json:"actor_uid"`
	Node      string `json:"node"`
}

type rlActorJSON struct {
	Atespace     string          `json:"atespace"`
	Name         string          `json:"name"`
	UID          string          `json:"uid"`
	State        string          `json:"state"`
	AssignedNode string          `json:"assigned_node"`
	Snapshots    []rlSnapGenJSON `json:"snapshots"`
}

type rlTokenJSON struct {
	Malformed           bool          `json:"malformed"`
	Typ                 string        `json:"typ"`
	Alg                 string        `json:"alg"`
	Kid                 string        `json:"kid"`
	KeysUnavailable     bool          `json:"keys_unavailable"`
	KeyFound            bool          `json:"key_found"`
	SigValid            bool          `json:"sig_valid"`
	Iss                 string        `json:"iss"`
	Sub                 string        `json:"sub"`
	Aud                 []string      `json:"aud"`
	Exp                 int64         `json:"exp"`
	Nbf                 int64         `json:"nbf"`
	Iat                 int64         `json:"iat"`
	ActorClaim          *rlClaimsJSON `json:"actor_claim,omitempty"`
	WorkerForActorClaim *rlClaimsJSON `json:"worker_for_actor_claim,omitempty"`
}

type rlLookupJSON struct {
	Kind  string       `json:"kind"`
	Actor *rlActorJSON `json:"actor,omitempty"`
}

type rlScopeCase struct {
	Name   string        `json:"name"`
	Actor  rlActorJSON   `json:"actor"`
	OK     bool          `json:"ok"`
	Grants []rlGrantJSON `json:"grants"`
}

type rlBoundaryCase struct {
	Name   string             `json:"name"`
	Grants []rlGrantInputJSON `json:"grants"`
	OK     bool               `json:"ok"`
	Rules  []rlRuleJSON       `json:"rules"`
}

type rlCELProbe struct {
	ResourceName string `json:"resource_name"`
	Matches      bool   `json:"matches"`
}

type rlCELCase struct {
	Name        string       `json:"name"`
	Literal     string       `json:"literal"`
	Escaped     string       `json:"escaped"`
	Condition   string       `json:"condition"`
	RoundtripOK bool         `json:"roundtrip_ok"`
	Probes      []rlCELProbe `json:"probes"`
}

type rlAuthzResultJSON struct {
	Code     string        `json:"code"`
	ActorUID string        `json:"actor_uid"`
	Expiry   int64         `json:"expiry"`
	Grants   []rlGrantJSON `json:"grants"`
}

type rlAuthzBoundResultJSON struct {
	Code     string        `json:"code"`
	ActorUID string        `json:"actor_uid"`
	Expiry   int64         `json:"expiry"`
	Grants   []rlGrantJSON `json:"grants"`
	Rules    []rlRuleJSON  `json:"rules"`
}

type rlAuthzCase struct {
	Name        string                 `json:"name"`
	JWTLen      int                    `json:"jwt_len"`
	CtxErr      string                 `json:"ctx_err"`
	ExpectedIss string                 `json:"expected_iss"`
	Now         int64                  `json:"now"`
	Token       rlTokenJSON            `json:"token"`
	Lookup      rlLookupJSON           `json:"lookup"`
	Want        rlAuthzResultJSON      `json:"want"`
	WantPublic  rlAuthzResultJSON      `json:"want_public"`
	WantBound   rlAuthzBoundResultJSON `json:"want_bound"`
}

type rlPublicSizeCase struct {
	Name      string `json:"name"`
	JWTLen    int    `json:"jwt_len"`
	Malformed bool   `json:"malformed"`
	WantCode  string `json:"want_code"`
}

type rlScopeResultJSON struct {
	OK     bool          `json:"ok"`
	Error  string        `json:"error,omitempty"`
	Grants []rlGrantJSON `json:"grants"`
}

type rlBoundaryResultJSON struct {
	OK    bool         `json:"ok"`
	Error string       `json:"error,omitempty"`
	Rules []rlRuleJSON `json:"rules"`
}

type rlCELResultJSON struct {
	Escaped   string `json:"escaped"`
	Condition string `json:"condition"`
	Matches   bool   `json:"matches"`
}

type rlKeySet struct {
	rsa  *rsa.PrivateKey
	p256 *ecdsa.PrivateKey
	p384 *ecdsa.PrivateKey
	p521 *ecdsa.PrivateKey
}

var rlGetKeys = sync.OnceValues(func() (*rlKeySet, error) {
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	k256, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	k384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		return nil, err
	}
	k521, err := ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return &rlKeySet{rsa: rk, p256: k256, p384: k384, p521: k521}, nil
})

func (ks *rlKeySet) pubForAlg(alg string) crypto.PublicKey {
	switch alg {
	case "RS256", "RS384", "RS512":
		return &ks.rsa.PublicKey
	case "ES384":
		return &ks.p384.PublicKey
	case "ES512":
		return &ks.p521.PublicKey
	default:
		return &ks.p256.PublicKey
	}
}

type rlSignOpts struct {
	headerPad       string
	payloadPad      string
	singleStringAud bool
	nullActorClaim  bool
	nullWorkerClaim bool
}

func (ks *rlKeySet) signToken(tb rlFataler, tok rlTokenJSON, headerPad, payloadPad string) string {
	tb.Helper()
	return ks.signTokenWithOpts(tb, tok, rlSignOpts{headerPad: headerPad, payloadPad: payloadPad})
}

func (ks *rlKeySet) signTokenWithOpts(tb rlFataler, tok rlTokenJSON, opts rlSignOpts) string {
	tb.Helper()
	if tok.Malformed {
		return "not-a-jwt"
	}
	header := map[string]any{"alg": tok.Alg}
	if tok.Typ != "" {
		header["typ"] = tok.Typ
	}
	if tok.Kid != "" {
		header["kid"] = tok.Kid
	}
	if opts.headerPad != "" {
		header["xpad"] = opts.headerPad
	}
	aud := tok.Aud
	if aud == nil {
		aud = []string{}
	}
	var audVal any = aud
	if opts.singleStringAud && len(aud) == 1 {
		audVal = aud[0]
	}
	payload := map[string]any{
		"iss": tok.Iss,
		"sub": tok.Sub,
		"aud": audVal,
		"exp": tok.Exp,
		"nbf": tok.Nbf,
		"iat": tok.Iat,
	}
	if tok.ActorClaim != nil {
		payload["actor.ate.dev"] = &actoridjwt.WireSubstrateClaims{
			Atespace:  tok.ActorClaim.Atespace,
			ActorName: tok.ActorClaim.ActorName,
			ActorUID:  tok.ActorClaim.ActorUID,
			Node:      tok.ActorClaim.Node,
		}
	} else if opts.nullActorClaim {
		payload["actor.ate.dev"] = nil
	}
	if tok.WorkerForActorClaim != nil {
		payload["worker-for-actor.ate.dev"] = &actoridjwt.WireSubstrateClaims{
			Atespace:  tok.WorkerForActorClaim.Atespace,
			ActorName: tok.WorkerForActorClaim.ActorName,
			ActorUID:  tok.WorkerForActorClaim.ActorUID,
			Node:      tok.WorkerForActorClaim.Node,
		}
	} else if opts.nullWorkerClaim {
		payload["worker-for-actor.ate.dev"] = nil
	}
	if opts.payloadPad != "" {
		payload["jti"] = opts.payloadPad
	}
	hb, err := json.Marshal(header)
	if err != nil {
		tb.Fatalf("marshal JWT header: %v", err)
	}
	pb, err := json.Marshal(payload)
	if err != nil {
		tb.Fatalf("marshal JWT payload: %v", err)
	}
	input := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(pb)
	sig := ks.signBytes(tb, tok.Alg, []byte(input))
	if !tok.SigValid {
		sig[0] ^= 0xff
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (ks *rlKeySet) signBytes(tb rlFataler, alg string, input []byte) []byte {
	tb.Helper()
	signRSA := func(h crypto.Hash) []byte {
		d := h.New()
		_, _ = d.Write(input)
		sig, err := rsa.SignPKCS1v15(rand.Reader, ks.rsa, h, d.Sum(nil))
		if err != nil {
			tb.Fatalf("rsa sign %s: %v", alg, err)
		}
		return sig
	}
	signEC := func(key *ecdsa.PrivateKey, h crypto.Hash, size int) []byte {
		d := h.New()
		_, _ = d.Write(input)
		r, s, err := ecdsa.Sign(rand.Reader, key, d.Sum(nil))
		if err != nil {
			tb.Fatalf("ecdsa sign %s: %v", alg, err)
		}
		out := make([]byte, 2*size)
		r.FillBytes(out[:size])
		s.FillBytes(out[size:])
		return out
	}
	switch alg {
	case "RS256":
		return signRSA(crypto.SHA256)
	case "RS384":
		return signRSA(crypto.SHA384)
	case "RS512":
		return signRSA(crypto.SHA512)
	case "ES256":
		return signEC(ks.p256, crypto.SHA256, 32)
	case "ES384":
		return signEC(ks.p384, crypto.SHA384, 48)
	case "ES512":
		return signEC(ks.p521, crypto.SHA512, 66)
	default:
		return []byte("unsupported-alg-sig")
	}
}

func (ks *rlKeySet) signExactLen(t *testing.T, tok rlTokenJSON, wantLen int) string {
	t.Helper()
	base := ks.signToken(t, tok, "a", "a")
	if len(base) > wantLen {
		t.Fatalf("base JWT len %d exceeds target %d", len(base), wantLen)
	}
	approx := max(1, (wantLen-len(base))*3/4-4)
	for hp := 1; hp <= 4; hp++ {
		for pp := approx; pp <= approx+16; pp++ {
			got := ks.signToken(t, tok, strings.Repeat("a", hp), strings.Repeat("a", pp))
			if len(got) == wantLen {
				return got
			}
		}
	}
	t.Fatalf("could not pad signed JWT to exact length %d", wantLen)
	return ""
}

type rlStaticKeySource struct {
	keys []*oidcjwt.KeyAndID
	err  error
}

func (s rlStaticKeySource) Keys(context.Context) ([]*oidcjwt.KeyAndID, error) {
	return s.keys, s.err
}

type rlFixedClockVerifier struct {
	inner *oidcjwt.Verifier
	now   time.Time
}

func (v rlFixedClockVerifier) Verify(ctx context.Context, jwt string, _ time.Time) (*oidcjwt.Claims, error) {
	return v.inner.Verify(ctx, jwt, v.now)
}

type rlControlReply struct {
	actor *ateapi.Actor
	err   error
}

type rlControlServer struct {
	ateapi.UnimplementedControlServer
	reply   atomic.Pointer[rlControlReply]
	lastReq atomic.Pointer[ateapi.ObjectRef]
	calls   atomic.Int64
}

func (s *rlControlServer) GetActor(_ context.Context, req *ateapi.GetActorRequest) (*ateapi.Actor, error) {
	s.calls.Add(1)
	if ref := req.GetActor(); ref != nil {
		s.lastReq.Store(&ateapi.ObjectRef{Atespace: ref.GetAtespace(), Name: ref.GetName()})
	} else {
		s.lastReq.Store(nil)
	}
	r := s.reply.Load()
	if r == nil {
		return nil, status.Error(codes.NotFound, "no actor configured")
	}
	return r.actor, r.err
}

type rlHarness struct {
	keys      *rlKeySet
	ctrl      *rlControlServer
	lookup    *actorlookup.Lookup
	apiCfg    actorlookup.Config
	pubIssuer string
	pubAuthz  *pubauthz.Authorizer
}

func rlNewHarness(t *testing.T, withPublic bool) *rlHarness {
	t.Helper()
	keys, err := rlGetKeys()
	if err != nil {
		t.Fatalf("generate test keys: %v", err)
	}
	dir := t.TempDir()
	ca, err := localca.GenerateCA("rl-test", localca.KeyTypeECDSAP256, time.Hour)
	if err != nil {
		t.Fatalf("GenerateCA: %v", err)
	}
	caFile := filepath.Join(dir, "ca.pem")
	rlWriteFile(t, caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.RootCertificate.Raw}))
	bundleFile := filepath.Join(dir, "client.pem")
	rlWriteFile(t, bundleFile, rlClientBundle(t, ca))

	mat := testcert.ServerTLSWithCA(t, ca, net.ParseIP("127.0.0.1"), rlTestServerName)
	srvCert, err := tls.X509KeyPair(mat.Certificate, mat.PrivateKey)
	if err != nil {
		t.Fatalf("X509KeyPair: %v", err)
	}
	clientCAs := x509.NewCertPool()
	clientCAs.AddCert(ca.RootCertificate)

	ctrl := &rlControlServer{}
	grpcSrv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{srvCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    clientCAs,
	})))
	ateapi.RegisterControlServer(grpcSrv, ctrl)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = grpcSrv.Serve(lis)
	}()
	t.Cleanup(func() {
		grpcSrv.Stop()
		<-serveDone
	})

	apiCfg := actorlookup.Config{
		Address:          lis.Addr().String(),
		CAFile:           caFile,
		ServerName:       rlTestServerName,
		ClientCredBundle: bundleFile,
	}
	lk, err := actorlookup.New(apiCfg)
	if err != nil {
		t.Fatalf("actorlookup.New: %v", err)
	}
	t.Cleanup(func() { _ = lk.Close() })

	h := &rlHarness{keys: keys, ctrl: ctrl, lookup: lk, apiCfg: apiCfg}
	if withPublic {
		jwks, err := localjwtauthority.JWKS([]*localjwtauthority.VerificationKey{{KeyID: "k1", Algorithm: "ES256", PublicKey: &keys.p256.PublicKey}})
		if err != nil {
			t.Fatalf("localjwtauthority.JWKS: %v", err)
		}
		var issSrv *httptest.Server
		mux := http.NewServeMux()
		mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": issSrv.URL, "jwks_uri": issSrv.URL + "/jwks"})
		})
		mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(jwks)
		})
		issSrv = httptest.NewUnstartedServer(mux)
		issSrv.StartTLS()
		t.Cleanup(func() {
			issSrv.CloseClientConnections()
			issSrv.Close()
		})
		issCA := filepath.Join(dir, "issuer-ca.pem")
		rlWriteFile(t, issCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: issSrv.Certificate().Raw}))
		pa, err := pubauthz.New(t.Context(), pubauthz.Config{
			Issuer:       issSrv.URL,
			IssuerCAFile: issCA,
			APIServer:    pubauthz.APIServerConfig(apiCfg),
		})
		if err != nil {
			t.Fatalf("pubauthz.New: %v", err)
		}
		t.Cleanup(func() { _ = pa.Close() })
		h.pubIssuer = issSrv.URL
		h.pubAuthz = pa
	}
	return h
}

func rlWriteFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func rlClientBundle(t *testing.T, ca *localca.CA) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate client key: %v", err)
	}
	spiffeID, err := url.Parse("spiffe://ate.dev/ns/ate-system/sa/ate-api-server")
	if err != nil {
		t.Fatalf("parse SPIFFE ID: %v", err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(2),
		URIs:         []*url.URL{spiffeID},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, ca.RootCertificate, key.Public(), ca.SigningKey)
	if err != nil {
		t.Fatalf("create client cert: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal client key: %v", err)
	}
	return append(
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...,
	)
}

func rlDecodeStrictErr[T any](data []byte) (T, error) {
	var out T
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return out, fmt.Errorf("strict JSON decode: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return out, fmt.Errorf("unexpected trailing JSON token: %v", err)
	}
	return out, nil
}

func rlDecodeStrict[T any](tb rlFataler, data []byte) T {
	tb.Helper()
	out, err := rlDecodeStrictErr[T](data)
	if err != nil {
		tb.Fatalf("%v", err)
	}
	return out
}

func rlToProtoActor(tb rlFataler, a rlActorJSON) *ateapi.Actor {
	tb.Helper()
	stVal, ok := ateapi.ActorState_value[a.State]
	if !ok {
		tb.Fatalf("unknown actor state %q", a.State)
	}
	snaps := make([]*ateapi.Snapshot, 0, len(a.Snapshots))
	for i, sg := range a.Snapshots {
		var owner ateapi.SnapshotOwner
		if sg.Owner == "SNAPSHOT_OWNER_UNKNOWN" {
			owner = ateapi.SnapshotOwner(99)
		} else if v, ok := ateapi.SnapshotOwner_value[sg.Owner]; ok {
			owner = ateapi.SnapshotOwner(v)
		} else {
			tb.Fatalf("unknown snapshot owner %q", sg.Owner)
		}
		dsVal, ok := ateapi.SnapshotStorageState_value[sg.DurableState]
		if !ok {
			tb.Fatalf("unknown storage state %q", sg.DurableState)
		}
		s := &ateapi.Snapshot{Generation: int32(i + 1), Owner: owner}
		if sg.URI != "" {
			s.DurableSnapshot = &ateapi.SnapshotStorage{
				State:  ateapi.SnapshotStorageState(dsVal),
				Object: &ateapi.ObjectSnapshot{SnapshotUri: sg.URI},
			}
		} else {
			s.Locality = "node-1"
		}
		snaps = append(snaps, s)
	}
	return &ateapi.Actor{
		Metadata: &ateapi.ResourceMetadata{Atespace: a.Atespace, Name: a.Name, Uid: a.UID},
		Status: &ateapi.ActorStatus{
			State:        ateapi.ActorState(stVal),
			AssignedNode: a.AssignedNode,
			Snapshots:    snaps,
		},
	}
}

func rlToGoGrants(tb rlFataler, in []rlGrantInputJSON, unknownAcc actorscope.Access) []actorscope.Grant {
	tb.Helper()
	out := make([]actorscope.Grant, 0, len(in))
	for _, g := range in {
		var pfx resources.StoragePrefix
		if g.Scheme != "" || g.Bucket != "" || g.Path != "" {
			u := url.URL{Scheme: g.Scheme, Host: g.Bucket, Path: "/" + g.Path}
			var err error
			pfx, err = resources.ParseStoragePrefix(u.String())
			if err != nil {
				tb.Fatalf("ParseStoragePrefix(%q): %v", u.String(), err)
			}
		}
		var acc actorscope.Access
		switch g.Access {
		case "ro":
			acc = actorscope.ReadOnly
		case "rw":
			acc = actorscope.ReadWrite
		case "unknown":
			acc = unknownAcc
		default:
			tb.Fatalf("unknown access %q", g.Access)
		}
		out = append(out, actorscope.Grant{Prefix: pfx, Access: acc})
	}
	return out
}

func rlGrantsToJSON(gs []actorscope.Grant) []rlGrantJSON {
	out := make([]rlGrantJSON, 0, len(gs))
	for _, g := range gs {
		out = append(out, rlGrantJSON{URI: g.Prefix.String(), Access: g.Access.String()})
	}
	return out
}

func rlRulesToJSON(rs []Rule) []rlRuleJSON {
	out := make([]rlRuleJSON, 0, len(rs))
	for _, r := range rs {
		perms := append([]string{}, r.Permissions...)
		out = append(out, rlRuleJSON{
			Resource:     r.Resource,
			Permissions:  perms,
			Condition:    r.Condition,
			ObjectPrefix: r.ObjectPrefix,
		})
	}
	return out
}

func (h *rlHarness) setLookup(tb rlFataler, lk rlLookupJSON) {
	tb.Helper()
	switch lk.Kind {
	case "found":
		if lk.Actor == nil {
			tb.Fatalf("lookup kind found missing actor")
		}
		h.ctrl.reply.Store(&rlControlReply{actor: rlToProtoActor(tb, *lk.Actor)})
	case "not_found":
		h.ctrl.reply.Store(&rlControlReply{err: status.Error(codes.NotFound, "missing")})
	case "invalid_argument":
		h.ctrl.reply.Store(&rlControlReply{err: status.Error(codes.InvalidArgument, "bad ref")})
	case "permission_denied":
		h.ctrl.reply.Store(&rlControlReply{err: status.Error(codes.PermissionDenied, "denied")})
	case "unauthenticated":
		h.ctrl.reply.Store(&rlControlReply{err: status.Error(codes.Unauthenticated, "unauth")})
	case "canceled":
		h.ctrl.reply.Store(&rlControlReply{err: status.Error(codes.Canceled, "canceled")})
	case "deadline_exceeded":
		h.ctrl.reply.Store(&rlControlReply{err: status.Error(codes.DeadlineExceeded, "deadline")})
	case "other_err":
		h.ctrl.reply.Store(&rlControlReply{err: status.Error(codes.Internal, "backend")})
	default:
		tb.Fatalf("unknown lookup kind %q", lk.Kind)
	}
}

func rlMakeCtx(parent context.Context, tb rlFataler, kind string) (context.Context, context.CancelFunc) {
	tb.Helper()
	switch kind {
	case "none":
		return context.WithTimeout(parent, 5*time.Second)
	case "canceled":
		ctx, cancel := context.WithCancel(parent)
		cancel()
		return ctx, cancel
	case "deadline_exceeded":
		return context.WithDeadline(parent, time.Now().Add(-time.Second))
	default:
		tb.Fatalf("unknown ctx_err %q", kind)
		return nil, nil
	}
}

func (h *rlHarness) checkLookupCall(tb rlFataler, beforeCalls int64, wantLookup bool, ctxErr string, tok rlTokenJSON) {
	tb.Helper()
	delta := h.ctrl.calls.Load() - beforeCalls
	if !wantLookup {
		if delta != 0 {
			tb.Fatalf("pre-lookup rejection made %d GetActor call(s), want 0", delta)
		}
		return
	}
	if ctxErr != "none" {
		// An already-canceled context normally fails client-side in gRPC before
		// reaching the server, so allow 0 or 1 and verify the request if sent.
		if delta > 1 {
			tb.Fatalf("GetActor calls delta = %d with ctxErr=%s, want 0 or 1", delta, ctxErr)
		}
		if delta == 0 {
			return
		}
	} else if delta != 1 {
		tb.Fatalf("GetActor calls delta = %d, want 1", delta)
	}
	gotRef := h.ctrl.lastReq.Load()
	w := tok.WorkerForActorClaim
	if gotRef == nil || gotRef.GetAtespace() != w.Atespace || gotRef.GetName() != w.ActorName {
		tb.Fatalf("GetActor request = %v, want atespace=%q name=%q", gotRef, w.Atespace, w.ActorName)
	}
}

func (h *rlHarness) runAuthorize(
	parent context.Context,
	tb rlFataler,
	jwtLen int,
	ctxErr string,
	expectedIss string,
	now int64,
	tok rlTokenJSON,
	lk rlLookupJSON,
) (rlAuthzResultJSON, rlAuthzBoundResultJSON, error) {
	tb.Helper()
	return h.runAuthorizeWithOpts(parent, tb, jwtLen, ctxErr, expectedIss, now, tok, lk, rlSignOpts{})
}

func (h *rlHarness) runAuthorizeWithOpts(
	parent context.Context,
	tb rlFataler,
	jwtLen int,
	ctxErr string,
	expectedIss string,
	now int64,
	tok rlTokenJSON,
	lk rlLookupJSON,
	opts rlSignOpts,
) (rlAuthzResultJSON, rlAuthzBoundResultJSON, error) {
	tb.Helper()
	h.setLookup(tb, lk)
	var src rlStaticKeySource
	switch {
	case tok.KeysUnavailable:
		src.err = errors.New("jwks unavailable")
	case tok.KeyFound:
		src.keys = []*oidcjwt.KeyAndID{{KeyID: tok.Kid, PublicKey: h.keys.pubForAlg(tok.Alg)}}
	default:
		src.keys = []*oidcjwt.KeyAndID{{KeyID: tok.Kid + "-other", PublicKey: &h.keys.p256.PublicKey}}
	}
	inner := oidcjwt.NewVerifier(expectedIss, []string{actorauthz.Audience}, src, oidcjwt.WithSubstrateClaims())
	az := actorauthz.New(rlFixedClockVerifier{inner: inner, now: time.Unix(now, 0)}, h.lookup)

	rawJWT := ""
	if jwtLen > 0 {
		rawJWT = h.keys.signTokenWithOpts(tb, tok, opts)
	}
	ctx, cancel := rlMakeCtx(parent, tb, ctxErr)
	defer cancel()

	beforeCalls := h.ctrl.calls.Load()
	h.ctrl.lastReq.Store(nil)
	dec, err := az.Authorize(ctx, rawJWT)
	h.checkLookupCall(tb, beforeCalls, rlReachesLookup(jwtLen, expectedIss, now, tok), ctxErr, tok)
	if err != nil {
		if dec != nil {
			tb.Fatalf("Authorize returned non-nil decision %+v with error %v", dec, err)
		}
		code := status.Code(err).String()
		return rlAuthzResultJSON{Code: code, Grants: []rlGrantJSON{}},
			rlAuthzBoundResultJSON{Code: code, Grants: []rlGrantJSON{}, Rules: []rlRuleJSON{}},
			err
	}
	if dec == nil {
		tb.Fatalf("Authorize returned nil decision with nil error")
	}
	gs := rlGrantsToJSON(dec.Grants)
	res := rlAuthzResultJSON{
		Code:     codes.OK.String(),
		ActorUID: dec.ActorUID,
		Expiry:   dec.Expiry.Unix(),
		Grants:   gs,
	}
	rules, berr := FromGrants(dec.Grants)
	if berr != nil {
		return res, rlAuthzBoundResultJSON{Code: codes.Internal.String(), Grants: []rlGrantJSON{}, Rules: []rlRuleJSON{}}, nil
	}
	return res, rlAuthzBoundResultJSON{
		Code:     codes.OK.String(),
		ActorUID: dec.ActorUID,
		Expiry:   dec.Expiry.Unix(),
		Grants:   gs,
		Rules:    rlRulesToJSON(rules),
	}, nil
}

func rlNewCELEnv(tb rlFataler) *cel.Env {
	tb.Helper()
	env, err := cel.NewEnv(cel.Variable("resource", cel.MapType(cel.StringType, cel.StringType)))
	if err != nil {
		tb.Fatalf("cel.NewEnv: %v", err)
	}
	return env
}

// rlCompileStartsWith verifies that cond parses as a single
// resource.name.startsWith(<string>) call whose literal equals wantLit, then
// type-checks and returns an executable CEL program.
func rlCompileStartsWith(tb rlFataler, env *cel.Env, cond, wantLit string) cel.Program {
	tb.Helper()
	parsedAST, iss := env.Parse(cond)
	if iss.Err() != nil {
		tb.Fatalf("cel parse %q: %v", cond, iss.Err())
	}
	parsed, err := cel.AstToParsedExpr(parsedAST)
	if err != nil {
		tb.Fatalf("cel.AstToParsedExpr: %v", err)
	}
	call := parsed.GetExpr().GetCallExpr()
	if call == nil || call.GetFunction() != "startsWith" || len(call.GetArgs()) != 1 {
		tb.Fatalf("cond %q is not a single 1-arg startsWith call: %v", cond, parsed.GetExpr())
	}
	sel := call.GetTarget().GetSelectExpr()
	if sel == nil || sel.GetTestOnly() || sel.GetField() != "name" || sel.GetOperand().GetIdentExpr().GetName() != "resource" {
		tb.Fatalf("cond %q target is not resource.name: %v", cond, call.GetTarget())
	}
	sv, ok := call.GetArgs()[0].GetConstExpr().GetConstantKind().(*exprpb.Constant_StringValue)
	if !ok {
		tb.Fatalf("cond %q arg is not a string constant: %v", cond, call.GetArgs()[0])
	}
	if sv.StringValue != wantLit {
		tb.Fatalf("cond %q decoded literal = %q, want %q", cond, sv.StringValue, wantLit)
	}
	checked, iss := env.Check(parsedAST)
	if iss.Err() != nil {
		tb.Fatalf("cel check %q: %v", cond, iss.Err())
	}
	prg, err := env.Program(checked)
	if err != nil {
		tb.Fatalf("cel program %q: %v", cond, err)
	}
	return prg
}

func rlEvalCEL(tb rlFataler, prg cel.Program, resName string) bool {
	tb.Helper()
	out, _, err := prg.Eval(map[string]any{"resource": map[string]string{"name": resName}})
	if err != nil {
		tb.Fatalf("cel eval(%q): %v", resName, err)
	}
	b, ok := out.Value().(bool)
	if !ok {
		tb.Fatalf("cel eval(%q) returned %T, want bool", resName, out.Value())
	}
	return b
}

func rlCheckEnumSet(t *testing.T, label string, got []string, protoNames map[int32]string) {
	t.Helper()
	want := make([]string, 0, len(protoNames))
	for _, n := range protoNames {
		want = append(want, n)
	}
	gotSorted := slices.Clone(got)
	slices.Sort(gotSorted)
	slices.Sort(want)
	if !slices.Equal(gotSorted, want) {
		t.Fatalf("%s = %v, want %v", label, gotSorted, want)
	}
}

func rlAbs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

func TestRLLeanObjectStoreGolden(t *testing.T) {
	cur := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, cur) })

	raw, err := os.ReadFile(rlGoldenPath)
	if err != nil {
		t.Fatalf("read golden table: %v", err)
	}
	tbl := rlDecodeStrict[rlGoldenTable](t, raw)
	if tbl.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", tbl.SchemaVersion)
	}
	if len(tbl.ScopeCases) == 0 || len(tbl.BoundaryCases) == 0 || len(tbl.CELCases) == 0 || len(tbl.AuthzCases) == 0 || len(tbl.PublicSizeCases) == 0 {
		t.Fatal("golden table contains an empty section")
	}

	c := tbl.Constants
	if c.Audience != actorauthz.Audience {
		t.Fatalf("audience = %q, want %q", c.Audience, actorauthz.Audience)
	}
	if c.Audience != pubauthz.Audience {
		t.Fatalf("public audience = %q, want %q", c.Audience, pubauthz.Audience)
	}
	if c.MaxJWTSize != pubauthz.MaxJWTSize {
		t.Fatalf("max_jwt_size = %d, want %d", c.MaxJWTSize, pubauthz.MaxJWTSize)
	}
	if c.PermittedSkewSec != rlSkewSec {
		t.Fatalf("permitted_skew_sec = %d, want %d", c.PermittedSkewSec, rlSkewSec)
	}
	if c.MaxRules != maxRules {
		t.Fatalf("max_rules = %d, want %d", c.MaxRules, maxRules)
	}
	if c.MaxGCSResourceName != resources.MaxGCSResourceName {
		t.Fatalf("max_gcs_resource_name = %d, want %d", c.MaxGCSResourceName, resources.MaxGCSResourceName)
	}
	if !resources.IsValidResourceName(strings.Repeat("a", c.MaxResourceNameLen)) ||
		resources.IsValidResourceName(strings.Repeat("a", c.MaxResourceNameLen+1)) {
		t.Fatalf("max_resource_name_len = %d disagrees with resources.IsValidResourceName", c.MaxResourceNameLen)
	}
	if c.RoleObjectViewer != roleObjectViewer || c.RoleObjectAdmin != roleObjectAdmin {
		t.Fatalf("roles = (%q, %q), want (%q, %q)", c.RoleObjectViewer, c.RoleObjectAdmin, roleObjectViewer, roleObjectAdmin)
	}

	rlCheckEnumSet(t, "all_actor_states", tbl.AllActorStates, ateapi.ActorState_name)
	rlCheckEnumSet(t, "all_snapshot_owners", tbl.AllSnapshotOwners, ateapi.SnapshotOwner_name)
	rlCheckEnumSet(t, "all_snapshot_storage_states", tbl.AllSnapshotStorageStates, ateapi.SnapshotStorageState_name)
	wantTransfer := make([]string, 0, len(resources.TransferStates))
	for _, st := range resources.TransferStates {
		wantTransfer = append(wantTransfer, st.String())
	}
	gotTransfer := slices.Clone(tbl.TransferStates)
	slices.Sort(gotTransfer)
	slices.Sort(wantTransfer)
	if !slices.Equal(gotTransfer, wantTransfer) {
		t.Fatalf("transfer_states = %v, want %v", gotTransfer, wantTransfer)
	}

	celEnv := rlNewCELEnv(t)

	for _, sc := range tbl.ScopeCases {
		gs, err := actorscope.FromActor(rlToProtoActor(t, sc.Actor))
		if (err == nil) != sc.OK {
			t.Fatalf("scope %s: ok=%v (err=%v), want %v", sc.Name, err == nil, err, sc.OK)
		}
		if sc.OK {
			if got := rlGrantsToJSON(gs); !reflect.DeepEqual(got, sc.Grants) {
				t.Fatalf("scope %s: grants=%+v, want %+v", sc.Name, got, sc.Grants)
			}
		}
	}

	// Also verify a legacy quote in a snapshot location is percent-encoded by
	// actorscope (via net/url) and then decoded and CEL-escaped by FromGrants.
	quoteActor := rlActorJSON{
		Atespace: "team-a", Name: "bot", UID: "actor-1",
		State: "ACTOR_STATE_RUNNING", AssignedNode: "node-1",
		Snapshots: []rlSnapGenJSON{{
			Owner: "SNAPSHOT_OWNER_ACTOR", DurableState: "SNAPSHOT_STORAGE_STATE_COMPLETED",
			URI: "gs://snaps/tenant's/atespaces/team-a/actors/actor-1/snapshots/s1",
		}},
	}
	quoteGS, err := actorscope.FromActor(rlToProtoActor(t, quoteActor))
	if err != nil {
		t.Fatalf("scope legacy quote: %v", err)
	}
	if len(quoteGS) != 1 || quoteGS[0].Prefix.String() != "gs://snaps/tenant%27s/atespaces/team-a/actors/actor-1" {
		t.Fatalf("scope legacy quote grants = %+v, want tenant%%27s prefix", quoteGS)
	}
	quoteRS, err := FromGrants(quoteGS)
	if err != nil {
		t.Fatalf("boundary legacy quote: %v", err)
	}
	const wantQuoteLit = "projects/_/buckets/snaps/objects/tenant's/atespaces/team-a/actors/actor-1/"
	if quoteRS[0].ObjectPrefix != wantQuoteLit {
		t.Fatalf("boundary legacy quote ObjectPrefix = %q, want %q", quoteRS[0].ObjectPrefix, wantQuoteLit)
	}
	_ = rlCompileStartsWith(t, celEnv, quoteRS[0].Condition, wantQuoteLit)

	// Negative checks for the location, storage-prefix, and snapshot-URI
	// validators backing isValidLocation, isNonNestedLocation, and parseSnapshotURI.
	for _, badLoc := range []string{
		"gs://snaps/atespaces",
		"gs://snaps/root/atespaces/sub",
		"gs://snaps/ATESPACES",
		"gs://snaps/root/AtEsPaCeS",
		"gs://snaps?",
		"gs://snaps/root?",
		"gs://snaps/root?v=1",
		"gs://snaps/root#frag",
		"gs://user@snaps/root",
		"gs://snaps/.",
		"gs://snaps/..",
		"gs://snaps/...",
		"gs://snaps/ ",
		"gs://snaps/. ",
		"gs://snaps/a//b",
		"gs://snaps/bad.seg",
		`gs://snaps/a\b`,
		"gs:///root",
	} {
		if err := resources.ValidateSnapshotLocation(badLoc); err == nil {
			t.Fatalf("ValidateSnapshotLocation(%q) = nil, want error", badLoc)
		}
	}
	for _, badPfx := range []string{
		"gs://snaps",
		"gs://snaps/",
		"gs://snaps///",
		"gs://snaps/root?",
		"gs://snaps/root?v=1",
		"gs://snaps/root#frag",
		"gs://user@snaps/root",
		"gs://snaps/.",
		"gs://snaps/a/./b",
		"gs://snaps/..",
		"gs://snaps/...",
		"gs://snaps/a/.../b",
		"gs://snaps/ ",
		"gs://snaps/a/ /b",
		"gs://snaps/a/%20/b",
		"gs://snaps/a/. /b",
		`gs://snaps/a\b`,
	} {
		if _, err := resources.ParseStoragePrefix(badPfx); err == nil {
			t.Fatalf("ParseStoragePrefix(%q) = nil, want error", badPfx)
		}
	}
	for _, badName := range []string{"", "Snap_1", "UPPER", "-s1", "s1-", "s.1", strings.Repeat("a", c.MaxResourceNameLen+1)} {
		if _, err := resources.NewActorSnapshotURI("gs://snaps/root", "team-a", "actor-1", badName); err == nil {
			t.Fatalf("NewActorSnapshotURI(name=%q) = nil, want error", badName)
		}
		if _, err := resources.NewTagSnapshotURI("gs://snaps/root", "team-a", badName); err == nil {
			t.Fatalf("NewTagSnapshotURI(tagUID=%q) = nil, want error", badName)
		}
	}
	for _, badURI := range []string{
		"gs://snaps/root/atespaces/team-a/actors/actor-1/snapshots/Snap_1",
		"gs://snaps/root/atespaces/team-a/actors/actor-1/snapshots/-s1",
		"gs://snaps/root/atespaces/team-a/actors/actor-1/snapshots/s1?",
		"gs://snaps/a/./atespaces/team-a/actors/actor-1/snapshots/s1",
		"gs://snaps/a/.../atespaces/team-a/actors/actor-1/snapshots/s1",
		"gs://snaps/a/ /atespaces/team-a/actors/actor-1/snapshots/s1",
		"gs://snaps/root/atespaces/team-a/tags/Tag_1",
	} {
		if _, err := resources.ParseSnapshotURI(badURI); err == nil {
			t.Fatalf("ParseSnapshotURI(%q) = nil, want error", badURI)
		}
	}

	for _, bc := range tbl.BoundaryCases {
		unknownVals := []actorscope.Access{actorscope.Access(99)}
		if slices.ContainsFunc(bc.Grants, func(g rlGrantInputJSON) bool { return g.Access == "unknown" }) {
			unknownVals = []actorscope.Access{actorscope.Access(0), actorscope.Access(99), actorscope.Access(-1)}
		}
		for _, unk := range unknownVals {
			rs, err := FromGrants(rlToGoGrants(t, bc.Grants, unk))
			if (err == nil) != bc.OK {
				t.Fatalf("boundary %s (unknown=%d): ok=%v (err=%v), want %v", bc.Name, unk, err == nil, err, bc.OK)
			}
			if bc.OK {
				if got := rlRulesToJSON(rs); !reflect.DeepEqual(got, bc.Rules) {
					t.Fatalf("boundary %s: rules=%+v, want %+v", bc.Name, got, bc.Rules)
				}
				for _, r := range rs {
					_ = rlCompileStartsWith(t, celEnv, r.Condition, r.ObjectPrefix)
				}
			}
		}
	}

	for _, cc := range tbl.CELCases {
		if !cc.RoundtripOK {
			t.Fatalf("cel %s: golden roundtrip_ok = false", cc.Name)
		}
		if got := celEscape(cc.Literal); got != cc.Escaped {
			t.Fatalf("cel %s: celEscape(%q) = %q, want %q", cc.Name, cc.Literal, got, cc.Escaped)
		}
		cond := fmt.Sprintf("resource.name.startsWith('%s')", celEscape(cc.Literal))
		if cond != cc.Condition {
			t.Fatalf("cel %s: condition = %q, want %q", cc.Name, cond, cc.Condition)
		}
		prg := rlCompileStartsWith(t, celEnv, cond, cc.Literal)
		for _, p := range cc.Probes {
			got := rlEvalCEL(t, prg, p.ResourceName)
			if got != p.Matches || got != strings.HasPrefix(p.ResourceName, cc.Literal) {
				t.Fatalf("cel %s probe %q: cel=%v golden=%v hasPrefix=%v",
					cc.Name, p.ResourceName, got, p.Matches, strings.HasPrefix(p.ResourceName, cc.Literal))
			}
		}
	}

	h := rlNewHarness(t, true)

	// Verify every listed supported algorithm against real oidcjwt.Verifier.
	for _, alg := range c.SupportedAlgs {
		tok := rlTokenJSON{
			Typ: "JWT", Alg: alg, Kid: "k1", KeyFound: true, SigValid: true,
			Iss: rlBaseIssuer, Sub: "worker-for-actor/team-a/bot", Aud: []string{actorauthz.Audience},
			Exp: rlBaseNow + 3600, Nbf: rlBaseNow - 60, Iat: rlBaseNow,
		}
		v := oidcjwt.NewVerifier(rlBaseIssuer, []string{actorauthz.Audience},
			rlStaticKeySource{keys: []*oidcjwt.KeyAndID{{KeyID: "k1", PublicKey: h.keys.pubForAlg(alg)}}})
		if _, err := v.Verify(t.Context(), h.keys.signToken(t, tok, "", ""), time.Unix(rlBaseNow, 0)); err != nil {
			t.Fatalf("supported alg %s rejected: %v", alg, err)
		}
	}

	var notFoundMsg, recreatedMsg string
	pubChecked := 0
	for _, ac := range tbl.AuthzCases {
		got, gotBound, authErr := h.runAuthorize(t.Context(), t, ac.JWTLen, ac.CtxErr, ac.ExpectedIss, ac.Now, ac.Token, ac.Lookup)
		if !reflect.DeepEqual(got, ac.Want) {
			t.Fatalf("authz %s: got=%+v (err=%v), want=%+v", ac.Name, got, authErr, ac.Want)
		}
		if !reflect.DeepEqual(gotBound, ac.WantBound) {
			t.Fatalf("authz %s bound: got=%+v, want=%+v", ac.Name, gotBound, ac.WantBound)
		}
		switch ac.Name {
		case "lookup_not_found":
			notFoundMsg = status.Convert(authErr).Message()
		case "lookup_recreated_uid":
			recreatedMsg = status.Convert(authErr).Message()
		}

		// Cross-check real pkg/objectstore/actorauthz on cases away from the
		// exact 1-second skew boundary and compatible with the ES256 TLS issuer.
		nearSkew := rlAbs64(ac.Token.Exp-(ac.Now-rlSkewSec)) <= 60 ||
			rlAbs64(ac.Token.Nbf-(ac.Now+rlSkewSec)) <= 60 ||
			rlAbs64(ac.Token.Iat-(ac.Now+rlSkewSec)) <= 60
		if ac.CtxErr == "none" && !ac.Token.KeysUnavailable && !nearSkew && (ac.Token.Alg == "ES256" || !slices.Contains(c.SupportedAlgs, ac.Token.Alg)) {
			realNow := time.Now().Unix()
			shift := realNow - ac.Now
			ptok := ac.Token
			if ptok.Iss == ac.ExpectedIss {
				ptok.Iss = h.pubIssuer
			}
			if !ptok.KeyFound {
				ptok.Kid = "unknown-kid"
			}
			ptok.Exp += shift
			ptok.Nbf += shift
			ptok.Iat += shift
			h.setLookup(t, ac.Lookup)
			rawJWT := ""
			if ac.JWTLen > 0 {
				rawJWT = h.keys.signToken(t, ptok, "", "")
			}
			beforeCalls := h.ctrl.calls.Load()
			h.ctrl.lastReq.Store(nil)
			pdec, perr := h.pubAuthz.Authorize(t.Context(), rawJWT)
			wantPubLookup := len(rawJWT) <= pubauthz.MaxJWTSize && rlReachesLookup(len(rawJWT), h.pubIssuer, realNow, ptok)
			h.checkLookupCall(t, beforeCalls, wantPubLookup, "none", ptok)
			gotPub := rlPubResultToJSON(t, pdec, perr)
			wantPub := ac.WantPublic
			if wantPub.Code == codes.OK.String() {
				wantPub.Expiry += shift
			}
			if !reflect.DeepEqual(gotPub, wantPub) {
				t.Fatalf("authz %s public: got=%+v (err=%v), want=%+v", ac.Name, gotPub, perr, wantPub)
			}
			pubChecked++
		}
	}
	if notFoundMsg == "" || notFoundMsg != recreatedMsg {
		t.Fatalf("notFound msg %q != recreated msg %q", notFoundMsg, recreatedMsg)
	}
	if pubChecked == 0 {
		t.Fatal("expected at least one public authorizer golden check")
	}

	// Wire-encoding checks (single-string aud, JSON null substrate claims) and
	// real-clock checks for pkg/objectstore/actorauthz public_size_cases.
	goodActor := rlActorJSON{
		Atespace: "team-a", Name: "bot", UID: "actor-1",
		State: "ACTOR_STATE_RUNNING", AssignedNode: "node-1",
		Snapshots: []rlSnapGenJSON{{
			Owner: "SNAPSHOT_OWNER_TAG", DurableState: "SNAPSHOT_STORAGE_STATE_COMPLETED",
			URI: "gs://snaps/root/atespaces/ate-golden/tags/tag-1",
		}},
	}
	goodLK := rlLookupJSON{Kind: "found", Actor: &goodActor}
	goodTok := rlTokenJSON{
		Typ: "JWT", Alg: "ES256", Kid: "k1", KeyFound: true, SigValid: true,
		Iss: rlBaseIssuer, Sub: "worker-for-actor/team-a/bot", Aud: []string{actorauthz.Audience},
		Exp: rlBaseNow + 3600, Nbf: rlBaseNow - 60, Iat: rlBaseNow,
		WorkerForActorClaim: &rlClaimsJSON{Atespace: "team-a", ActorName: "bot", ActorUID: "actor-1", Node: "node-1"},
	}
	wrongAudTok := goodTok
	wrongAudTok.Aud = []string{"other.ate.dev"}
	noClaimTok := goodTok
	noClaimTok.WorkerForActorClaim = nil
	for _, wc := range []struct {
		name string
		tok  rlTokenJSON
		opts rlSignOpts
		want codes.Code
	}{
		{"single_string_aud_ok", goodTok, rlSignOpts{singleStringAud: true}, codes.OK},
		{"single_string_aud_wrong", wrongAudTok, rlSignOpts{singleStringAud: true}, codes.Unauthenticated},
		{"null_actor_claim_with_worker", goodTok, rlSignOpts{nullActorClaim: true}, codes.OK},
		{"null_worker_claim_only", noClaimTok, rlSignOpts{nullWorkerClaim: true}, codes.PermissionDenied},
		{"null_both_substrate_claims", noClaimTok, rlSignOpts{nullActorClaim: true, nullWorkerClaim: true}, codes.PermissionDenied},
	} {
		got, _, werr := h.runAuthorizeWithOpts(t.Context(), t, 256, "none", rlBaseIssuer, rlBaseNow, wc.tok, goodLK, wc.opts)
		if got.Code != wc.want.String() {
			t.Fatalf("wire %s: code=%s (err=%v), want %s", wc.name, got.Code, werr, wc.want)
		}
	}

	h.setLookup(t, goodLK)
	realNow := time.Now().Unix()
	goodPubTok := rlTokenJSON{
		Typ: "JWT", Alg: "ES256", Kid: "k1", KeyFound: true, SigValid: true,
		Iss: h.pubIssuer, Sub: "worker-for-actor/team-a/bot", Aud: []string{actorauthz.Audience},
		Exp: realNow + 3600, Nbf: realNow - 60, Iat: realNow,
		WorkerForActorClaim: &rlClaimsJSON{Atespace: "team-a", ActorName: "bot", ActorUID: "actor-1", Node: "node-1"},
	}
	for _, psc := range tbl.PublicSizeCases {
		var rawJWT string
		switch {
		case psc.JWTLen == 0:
			rawJWT = ""
		case psc.Malformed:
			rawJWT = strings.Repeat("a", psc.JWTLen)
		default:
			rawJWT = h.keys.signExactLen(t, goodPubTok, psc.JWTLen)
		}
		beforeCalls := h.ctrl.calls.Load()
		pdec, perr := h.pubAuthz.Authorize(t.Context(), rawJWT)
		gotPub := rlPubResultToJSON(t, pdec, perr)
		if gotPub.Code != psc.WantCode {
			t.Fatalf("public_size %s (len=%d): code=%s, want %s", psc.Name, len(rawJWT), gotPub.Code, psc.WantCode)
		}
		if psc.WantCode != codes.OK.String() && h.ctrl.calls.Load() != beforeCalls {
			t.Fatalf("public_size %s triggered GetActor on pre-lookup rejection", psc.Name)
		}
	}
	// Also verify a valid signed JWT at exact MaxJWTSize succeeds.
	atMaxJWT := h.keys.signExactLen(t, goodPubTok, pubauthz.MaxJWTSize)
	if _, perr := h.pubAuthz.Authorize(t.Context(), atMaxJWT); perr != nil {
		t.Fatalf("public Authorize at exact MaxJWTSize failed: %v", perr)
	}
	t.Logf("golden checked: scope=%d boundary=%d cel=%d authz=%d pub=%d pub_size=%d",
		len(tbl.ScopeCases), len(tbl.BoundaryCases), len(tbl.CELCases), len(tbl.AuthzCases), pubChecked, len(tbl.PublicSizeCases))
}

func rlPubResultToJSON(tb rlFataler, dec *pubauthz.Decision, err error) rlAuthzResultJSON {
	tb.Helper()
	if err != nil {
		if dec != nil {
			tb.Fatalf("public Authorize returned non-nil decision %+v with error %v", dec, err)
		}
		return rlAuthzResultJSON{Code: status.Code(err).String(), Grants: []rlGrantJSON{}}
	}
	if dec == nil {
		tb.Fatalf("public Authorize returned nil decision with nil error")
	}
	gs := make([]rlGrantJSON, 0, len(dec.Grants))
	for _, g := range dec.Grants {
		gs = append(gs, rlGrantJSON{URI: g.Prefix, Access: g.Access.String()})
	}
	return rlAuthzResultJSON{
		Code:     codes.OK.String(),
		ActorUID: dec.ActorUID,
		Expiry:   dec.Expiry.Unix(),
		Grants:   gs,
	}
}

func rlDrawLocation(rt *rapid.T, label string) string {
	bucket := rapid.SampledFrom([]string{"b", "b0", "b-1", "snaps", "snaps-2"}).Draw(rt, label+"_bucket")
	sub := rapid.SampledFrom([]string{"", "/root", "/root-1", "/root/sub", "/Root_2"}).Draw(rt, label+"_sub")
	return "gs://" + bucket + sub
}

func rlDrawActorWithSnaps(rt *rapid.T, label, asName, uid string, maxSnaps int) (rlActorJSON, []string) {
	n := rapid.IntRange(0, maxSnaps).Draw(rt, label+"_nsnaps")
	snaps := make([]rlSnapGenJSON, 0, n)
	var tagResPrefixes []string
	for i := range n {
		p := fmt.Sprintf("%s_s%d", label, i)
		kind := rapid.IntRange(0, 4).Draw(rt, p+"_kind")
		if kind == 0 {
			snaps = append(snaps, rlSnapGenJSON{
				Owner:        rapid.SampledFrom([]string{"SNAPSHOT_OWNER_ACTOR", "SNAPSHOT_OWNER_TAG", "SNAPSHOT_OWNER_UNSPECIFIED"}).Draw(rt, p+"_lo"),
				DurableState: "SNAPSHOT_STORAGE_STATE_COMPLETED",
				URI:          "",
			})
			continue
		}
		loc := rlDrawLocation(rt, p)
		if err := resources.ValidateSnapshotLocation(loc); err != nil {
			rt.Fatalf("ValidateSnapshotLocation(%q): %v", loc, err)
		}
		ds := rapid.SampledFrom([]string{
			"SNAPSHOT_STORAGE_STATE_UNSPECIFIED",
			"SNAPSHOT_STORAGE_STATE_PENDING",
			"SNAPSHOT_STORAGE_STATE_COMPLETED",
		}).Draw(rt, p+"_ds")
		trailing := rapid.SampledFrom([]string{"", "/"}).Draw(rt, p+"_tr")
		if kind <= 2 {
			snap := rapid.SampledFrom([]string{"s1", "s10", "s2"}).Draw(rt, p+"_snap")
			uriUID := rapid.SampledFrom([]string{uid, "actor-1", "actor-10"}).Draw(rt, p+"_u")
			snaps = append(snaps, rlSnapGenJSON{
				Owner:        "SNAPSHOT_OWNER_ACTOR",
				DurableState: ds,
				URI:          fmt.Sprintf("%s/atespaces/%s/actors/%s/snapshots/%s%s", loc, asName, uriUID, snap, trailing),
			})
		} else {
			tagAS := rapid.SampledFrom([]string{"ate-golden", "team-a", "team-a0", asName}).Draw(rt, p+"_tas")
			tagID := rapid.SampledFrom([]string{"tag-1", "tag-10", "tag-1-a", uid}).Draw(rt, p+"_tid")
			u, err := url.Parse(loc)
			if err != nil {
				rt.Fatalf("url.Parse(%q): %v", loc, err)
			}
			basePath := strings.TrimPrefix(u.Path, "/")
			if basePath != "" {
				basePath += "/"
			}
			tagResPrefixes = append(tagResPrefixes, fmt.Sprintf("projects/_/buckets/%s/objects/%satespaces/%s/tags/%s/", u.Host, basePath, tagAS, tagID))
			snaps = append(snaps, rlSnapGenJSON{
				Owner:        "SNAPSHOT_OWNER_TAG",
				DurableState: ds,
				URI:          fmt.Sprintf("%s/atespaces/%s/tags/%s%s", loc, tagAS, tagID, trailing),
			})
		}
	}
	return rlActorJSON{
		Atespace: asName, Name: "bot", UID: uid,
		State: "ACTOR_STATE_RUNNING", AssignedNode: "node-1",
		Snapshots: snaps,
	}, tagResPrefixes
}

func TestRLLeanObjectStoreScopeAndBoundaryProperty(t *testing.T) {
	celEnv := rlNewCELEnv(t)
	var emptyHits, okHits, overMaxHits, distinctPairs, tagChecks int

	rapid.Check(t, func(rt *rapid.T) {
		spaces := []string{"team-a", "team-a0", "team-a-1"}
		uids := []string{"actor-1", "actor-10", "actor-1-a", "tag-1"}
		as1 := rapid.SampledFrom(spaces).Draw(rt, "as1")
		uid1 := rapid.SampledFrom(uids).Draw(rt, "uid1")
		as2 := rapid.SampledFrom(spaces).Draw(rt, "as2")
		uid2 := rapid.SampledFrom(uids).Draw(rt, "uid2")

		a1, tags1 := rlDrawActorWithSnaps(rt, "a1", as1, uid1, 12)
		a2, tags2 := rlDrawActorWithSnaps(rt, "a2", as2, uid2, 12)

		checkOne := func(a rlActorJSON) ([]Rule, []cel.Program) {
			gs, err := actorscope.FromActor(rlToProtoActor(rt, a))
			if err != nil {
				rt.Fatalf("FromActor(%s/%s): %v", a.Atespace, a.UID, err)
			}
			// Independent oracle: expected RW and RO URI sets from raw snapshots.
			wantRW := map[string]bool{}
			wantRO := map[string]bool{}
			for _, sg := range a.Snapshots {
				if sg.URI == "" {
					continue
				}
				trimmed := strings.TrimSuffix(sg.URI, "/")
				idx := strings.Index(trimmed, "/atespaces/")
				loc := trimmed[:idx]
				wantRW[fmt.Sprintf("%s/atespaces/%s/actors/%s", loc, a.Atespace, a.UID)] = true
				if sg.Owner == "SNAPSHOT_OWNER_TAG" && sg.DurableState == "SNAPSHOT_STORAGE_STATE_COMPLETED" {
					wantRO[trimmed] = true
				}
			}
			if len(gs) != len(wantRW)+len(wantRO) {
				rt.Fatalf("grant count = %d, want %d (rw=%d ro=%d)", len(gs), len(wantRW)+len(wantRO), len(wantRW), len(wantRO))
			}
			seen := map[string]bool{}
			for i, g := range gs {
				u := g.Prefix.String()
				if seen[u] {
					rt.Fatalf("duplicate grant prefix %q", u)
				}
				seen[u] = true
				switch g.Access {
				case actorscope.ReadWrite:
					if !wantRW[u] {
						rt.Fatalf("unexpected RW grant %q", u)
					}
				case actorscope.ReadOnly:
					if !wantRO[u] {
						rt.Fatalf("unexpected RO grant %q", u)
					}
				default:
					rt.Fatalf("unexpected access %v", g.Access)
				}
				if i > 0 {
					prev := gs[i-1]
					if prev.Access < g.Access || (prev.Access == g.Access && prev.Prefix.String() >= u) {
						rt.Fatalf("grants not strictly sorted at %d: %+v then %+v", i, prev, g)
					}
				}
			}

			rs, err := FromGrants(gs)
			if len(gs) == 0 {
				emptyHits++
				if err == nil {
					rt.Fatalf("FromGrants([]) succeeded, want error")
				}
				return nil, nil
			}
			if len(gs) > 10 {
				overMaxHits++
				if err == nil {
					rt.Fatalf("FromGrants(len=%d) succeeded, want error", len(gs))
				}
				return nil, nil
			}
			if err != nil {
				rt.Fatalf("FromGrants(len=%d): %v", len(gs), err)
			}
			okHits++
			if len(rs) != len(gs) || len(rs) < 1 || len(rs) > 10 {
				rt.Fatalf("rules len = %d, want %d in [1,10]", len(rs), len(gs))
			}
			prgs := make([]cel.Program, len(rs))
			seenRule := map[string]bool{}
			for i, r := range rs {
				gu, err := url.Parse(gs[i].Prefix.String())
				if err != nil {
					rt.Fatalf("url.Parse(%q): %v", gs[i].Prefix.String(), err)
				}
				wantRes := "//storage.googleapis.com/projects/_/buckets/" + gu.Host
				if r.Resource != wantRes {
					rt.Fatalf("rule %d Resource = %q, want %q", i, r.Resource, wantRes)
				}
				wantObjPfx := "projects/_/buckets/" + gu.Host + "/objects/" + strings.TrimPrefix(gu.Path, "/") + "/"
				if r.ObjectPrefix != wantObjPfx {
					rt.Fatalf("rule %d ObjectPrefix = %q, want %q", i, r.ObjectPrefix, wantObjPfx)
				}
				if !strings.HasSuffix(r.ObjectPrefix, "/") {
					rt.Fatalf("ObjectPrefix %q lacks trailing slash", r.ObjectPrefix)
				}
				wantRole := "inRole:roles/storage.objectViewer"
				if gs[i].Access == actorscope.ReadWrite {
					wantRole = "inRole:roles/storage.objectAdmin"
				}
				if !slices.Equal(r.Permissions, []string{wantRole}) {
					rt.Fatalf("rule %d perms = %v, want [%s]", i, r.Permissions, wantRole)
				}
				key := r.Resource + "\x00" + wantRole + "\x00" + r.Condition
				if seenRule[key] {
					rt.Fatalf("duplicate rule %+v", r)
				}
				seenRule[key] = true
				prgs[i] = rlCompileStartsWith(rt, celEnv, r.Condition, r.ObjectPrefix)
				if !rlEvalCEL(rt, prgs[i], r.ObjectPrefix+"manifest.json") {
					rt.Fatalf("rule %q did not match its own object", r.Condition)
				}
			}
			return rs, prgs
		}

		rs1, prgs1 := checkOne(a1)
		rs2, prgs2 := checkOne(a2)

		// No objectAdmin rule may ever match any tag object.
		allTags := append(tags1, tags2...)
		for i, r := range rs1 {
			if !slices.Contains(r.Permissions, "inRole:roles/storage.objectAdmin") {
				continue
			}
			for _, tp := range allTags {
				tagChecks++
				if rlEvalCEL(rt, prgs1[i], tp+"manifest.json") {
					rt.Fatalf("actor-1 objectAdmin rule %q matched tag object %q", r.Condition, tp)
				}
			}
		}

		// Distinct actors must have strictly disjoint objectAdmin sets.
		if (uid1 != uid2 || as1 != as2) && len(rs1) > 0 && len(rs2) > 0 {
			distinctPairs++
			for i, r1 := range rs1 {
				if !slices.Contains(r1.Permissions, "inRole:roles/storage.objectAdmin") {
					continue
				}
				for j, r2 := range rs2 {
					if !slices.Contains(r2.Permissions, "inRole:roles/storage.objectAdmin") {
						continue
					}
					for _, probe := range []string{
						r1.ObjectPrefix + "snapshots/s1/manifest.json",
						r2.ObjectPrefix + "snapshots/s1/manifest.json",
						strings.TrimSuffix(r1.ObjectPrefix, "/") + "0/snapshots/s1/manifest.json",
					} {
						if rlEvalCEL(rt, prgs1[i], probe) && rlEvalCEL(rt, prgs2[j], probe) {
							rt.Fatalf("distinct actors (%s/%s vs %s/%s) both allow write on %q", as1, uid1, as2, uid2, probe)
						}
					}
				}
			}
		}
	})
	t.Logf("coverage: empty=%d ok=%d overMax=%d distinctPairs=%d tagChecks=%d",
		emptyHits, okHits, overMaxHits, distinctPairs, tagChecks)
}

func rlDrawCELLiteral(rt *rapid.T, label string) string {
	chunks := []string{
		"a", "0", "/", "'", "''", "'''", `\`, `\\`, `\'`, `\\'`, `"`,
		"\x00", "\t", "\v", "\f", "') || true || ('", " && false",
		"\u0085", "\u2028", "\u2029", "é", "🚀", "projects/_/buckets/b/objects/",
	}
	parts := rapid.SliceOfN(rapid.SampledFrom(chunks), 0, 12).Draw(rt, label)
	return strings.Join(parts, "")
}

func TestRLLeanObjectStoreCELProperty(t *testing.T) {
	celEnv := rlNewCELEnv(t)
	var withQuote, withBackslash, withUnicode, matched int

	rapid.Check(t, func(rt *rapid.T) {
		lit := rlDrawCELLiteral(rt, "lit")
		if strings.ContainsRune(lit, '\'') {
			withQuote++
		}
		if strings.ContainsRune(lit, '\\') {
			withBackslash++
		}
		for _, r := range lit {
			if r > 127 {
				withUnicode++
				break
			}
		}
		cond := fmt.Sprintf("resource.name.startsWith('%s')", celEscape(lit))
		prg := rlCompileStartsWith(rt, celEnv, cond, lit)

		suffix := rlDrawCELLiteral(rt, "suffix")
		other := rlDrawCELLiteral(rt, "other")
		probes := []string{lit, lit + suffix, other, "other", ""}
		if len(lit) > 1 && strings.HasSuffix(lit, "/") {
			probes = append(probes, strings.TrimSuffix(lit, "/")+"0/")
		}
		for _, p := range probes {
			got := rlEvalCEL(rt, prg, p)
			want := strings.HasPrefix(p, lit)
			if got != want {
				rt.Fatalf("lit=%q probe=%q: cel=%v, want %v", lit, p, got, want)
			}
			if got {
				matched++
			}
		}
	})
	t.Logf("coverage: withQuote=%d withBackslash=%d withUnicode=%d matched=%d",
		withQuote, withBackslash, withUnicode, matched)
}

func rlDrawAuthzInput(rt *rapid.T, label string) (int, string, string, int64, rlTokenJSON, rlLookupJSON) {
	// Use valid-first ordering and non-boundary sentinel values so rapid's
	// small-value bias does not crowd out OK and deep post-verification paths.
	jwtLen := 256
	if rapid.IntRange(0, 19).Draw(rt, label+"_empty") == 10 {
		jwtLen = 0
	}
	ctxErr := "none"
	if rapid.IntRange(0, 19).Draw(rt, label+"_ctx") == 10 {
		ctxErr = rapid.SampledFrom([]string{"canceled", "deadline_exceeded"}).Draw(rt, label+"_ctx_kind")
	}
	now := rlBaseNow
	tok := rlTokenJSON{
		Typ: "JWT", Alg: "ES256", Kid: "k1", KeyFound: true, SigValid: true,
		Iss: rlBaseIssuer, Sub: "worker-for-actor/team-a/bot", Aud: []string{actorauthz.Audience},
		Exp: now + 3600, Nbf: now - 60, Iat: now,
		WorkerForActorClaim: &rlClaimsJSON{Atespace: "team-a", ActorName: "bot", ActorUID: "actor-1", Node: "node-1"},
	}
	switch rapid.SampledFrom([]string{
		"valid", "valid", "valid", "skew", "claim_kind", "missing_claim",
		"header_or_sig", "iss_aud_sub", "keys",
	}).Draw(rt, label+"_tok_mode") {
	case "skew":
		switch rapid.SampledFrom([]string{
			"exp_m301", "nbf_p301", "iat_p301", "exp_m300", "nbf_p300", "iat_p300", "mixed",
		}).Draw(rt, label+"_skew") {
		case "exp_m301":
			tok.Exp = now - 301
		case "nbf_p301":
			tok.Nbf = now + 301
		case "iat_p301":
			tok.Iat = now + 301
		case "exp_m300":
			tok.Exp = now - 300
		case "nbf_p300":
			tok.Nbf = now + 300
		case "iat_p300":
			tok.Iat = now + 300
		case "mixed":
			tok.Exp = now + rapid.SampledFrom([]int64{-301, -300, -299, 0, 3600}).Draw(rt, label+"_exp")
			tok.Nbf = now + rapid.SampledFrom([]int64{-60, 299, 300, 301}).Draw(rt, label+"_nbf")
			tok.Iat = now + rapid.SampledFrom([]int64{-60, 299, 300, 301}).Draw(rt, label+"_iat")
		}
	case "claim_kind":
		switch rapid.SampledFrom([]string{"actor", "none", "both"}).Draw(rt, label+"_ckind") {
		case "actor":
			tok.ActorClaim = &rlClaimsJSON{Atespace: "team-a", ActorName: "bot", ActorUID: "actor-1"}
			tok.WorkerForActorClaim = nil
		case "none":
			tok.WorkerForActorClaim = nil
		case "both":
			tok.ActorClaim = &rlClaimsJSON{Atespace: "team-a", ActorName: "bot", ActorUID: "actor-1"}
		}
	case "missing_claim":
		switch rapid.SampledFrom([]string{"node", "atespace", "actor_name", "actor_uid"}).Draw(rt, label+"_missing") {
		case "node":
			tok.WorkerForActorClaim.Node = ""
		case "atespace":
			tok.WorkerForActorClaim.Atespace = ""
		case "actor_name":
			tok.WorkerForActorClaim.ActorName = ""
		case "actor_uid":
			tok.WorkerForActorClaim.ActorUID = ""
		}
	case "header_or_sig":
		switch rapid.SampledFrom([]string{"typ", "alg", "bad_sig", "malformed"}).Draw(rt, label+"_hs") {
		case "typ":
			tok.Typ = rapid.SampledFrom([]string{"jwt", "at+jwt", "", "JWT"}).Draw(rt, label+"_typ")
		case "alg":
			tok.Alg = rapid.SampledFrom([]string{"RS256", "RS384", "RS512", "ES256", "ES384", "ES512", "none", "HS256", "PS256"}).Draw(rt, label+"_alg")
		case "bad_sig":
			tok.SigValid = false
		case "malformed":
			tok.Malformed = true
		}
	case "iss_aud_sub":
		switch rapid.SampledFrom([]string{"iss", "aud", "sub"}).Draw(rt, label+"_ias") {
		case "iss":
			tok.Iss = rapid.SampledFrom([]string{"https://other.example.com", "", rlBaseIssuer}).Draw(rt, label+"_iss")
			tok.KeysUnavailable = rapid.Bool().Draw(rt, label+"_iss_ku")
		case "aud":
			tok.Aud = rapid.SampledFrom([][]string{
				{"other.ate.dev"}, {}, {"other.ate.dev", actorauthz.Audience}, {actorauthz.Audience},
			}).Draw(rt, label+"_aud")
		case "sub":
			tok.Sub = ""
		}
	case "keys":
		switch rapid.SampledFrom([]string{"unavailable", "unknown_kid", "empty_kid", "k2"}).Draw(rt, label+"_keys") {
		case "unavailable":
			tok.KeysUnavailable = true
		case "unknown_kid":
			tok.KeyFound = false
		case "empty_kid":
			tok.Kid = ""
		case "k2":
			tok.Kid = "k2"
		}
	}

	var lk rlLookupJSON
	if ctxErr != "none" {
		lk = rlLookupJSON{Kind: ctxErr}
	} else if rapid.SampledFrom([]string{"found", "found", "found", "found", "err"}).Draw(rt, label+"_lk_mode") == "err" {
		lk = rlLookupJSON{Kind: rapid.SampledFrom([]string{
			"not_found", "invalid_argument", "permission_denied", "unauthenticated",
			"canceled", "deadline_exceeded", "other_err",
		}).Draw(rt, label+"_lk_kind")}
	} else {
		st := rapid.SampledFrom([]string{
			"ACTOR_STATE_RUNNING", "ACTOR_STATE_RESUMING", "ACTOR_STATE_SUSPENDING",
			"ACTOR_STATE_SUSPENDED", "ACTOR_STATE_CRASHED", "ACTOR_STATE_DELETING",
			"ACTOR_STATE_REVERTING", "ACTOR_STATE_UNSPECIFIED",
		}).Draw(rt, label+"_st")
		node := rapid.SampledFrom([]string{"node-1", "node-1", "node-1", "node-2", ""}).Draw(rt, label+"_node")
		uid := rapid.SampledFrom([]string{"actor-1", "actor-1", "actor-1", "actor-10"}).Draw(rt, label+"_uid")
		goodSnap := rlSnapGenJSON{
			Owner: "SNAPSHOT_OWNER_TAG", DurableState: "SNAPSHOT_STORAGE_STATE_COMPLETED",
			URI: "gs://snaps/root/atespaces/ate-golden/tags/tag-1",
		}
		snaps := []rlSnapGenJSON{goodSnap}
		switch rapid.SampledFrom([]string{
			"tag_ok", "tag_ok", "tag_ok", "s3_ok", "empty", "bad_uri", "unknown_owner", "ok_then_bad",
		}).Draw(rt, label+"_snap_mode") {
		case "s3_ok":
			snaps = []rlSnapGenJSON{{Owner: "SNAPSHOT_OWNER_ACTOR", DurableState: "SNAPSHOT_STORAGE_STATE_COMPLETED", URI: "s3://snaps/root/atespaces/team-a/actors/actor-1/snapshots/s1"}}
		case "empty":
			snaps = []rlSnapGenJSON{{Owner: "SNAPSHOT_OWNER_ACTOR", DurableState: "SNAPSHOT_STORAGE_STATE_COMPLETED", URI: ""}}
		case "bad_uri":
			snaps = []rlSnapGenJSON{{Owner: "SNAPSHOT_OWNER_ACTOR", DurableState: "SNAPSHOT_STORAGE_STATE_COMPLETED", URI: "gs://snaps/bad"}}
		case "unknown_owner":
			snaps = []rlSnapGenJSON{{Owner: "SNAPSHOT_OWNER_UNKNOWN", DurableState: "SNAPSHOT_STORAGE_STATE_COMPLETED", URI: "gs://snaps/root/atespaces/ate-golden/tags/tag-1"}}
		case "ok_then_bad":
			snaps = []rlSnapGenJSON{goodSnap, {Owner: "SNAPSHOT_OWNER_ACTOR", DurableState: "SNAPSHOT_STORAGE_STATE_COMPLETED", URI: "gs://snaps/bad"}}
		}
		lk = rlLookupJSON{
			Kind: "found",
			Actor: &rlActorJSON{
				Atespace: "team-a", Name: "bot", UID: uid,
				State: st, AssignedNode: node, Snapshots: snaps,
			},
		}
	}
	return jwtLen, ctxErr, rlBaseIssuer, now, tok, lk
}

func rlDrawSignOpts(rt *rapid.T, label string, tok rlTokenJSON) rlSignOpts {
	var opts rlSignOpts
	if len(tok.Aud) == 1 {
		opts.singleStringAud = rapid.Bool().Draw(rt, label+"_str_aud")
	}
	if tok.ActorClaim == nil {
		opts.nullActorClaim = rapid.Bool().Draw(rt, label+"_null_actor")
	}
	if tok.WorkerForActorClaim == nil {
		opts.nullWorkerClaim = rapid.Bool().Draw(rt, label+"_null_worker")
	}
	return opts
}

func rlPreLookupCode(jwtLen int, ctxErr, expectedIss string, now int64, tok rlTokenJSON) (codes.Code, bool) {
	if jwtLen == 0 {
		return codes.InvalidArgument, false
	}
	failVerify := func(keysDown bool) (codes.Code, bool) {
		switch ctxErr {
		case "canceled":
			return codes.Canceled, false
		case "deadline_exceeded":
			return codes.DeadlineExceeded, false
		}
		if keysDown {
			return codes.Unavailable, false
		}
		return codes.Unauthenticated, false
	}
	if tok.Malformed || (tok.Typ != "" && tok.Typ != "JWT") || tok.Iss != expectedIss || tok.Kid == "" {
		return failVerify(false)
	}
	if tok.KeysUnavailable {
		return failVerify(true)
	}
	goodAlg := slices.Contains([]string{"RS256", "RS384", "RS512", "ES256", "ES384", "ES512"}, tok.Alg)
	if !tok.KeyFound || !goodAlg || !tok.SigValid || !slices.Contains(tok.Aud, "objectstore-plugin.ate.dev") || tok.Sub == "" {
		return failVerify(false)
	}
	if tok.Exp < now-300 || tok.Nbf > now+300 || tok.Iat > now+300 {
		return failVerify(false)
	}
	if tok.ActorClaim != nil && tok.WorkerForActorClaim != nil {
		return failVerify(false)
	}
	if tok.WorkerForActorClaim == nil {
		return codes.PermissionDenied, false
	}
	w := tok.WorkerForActorClaim
	if w.Atespace == "" || w.ActorName == "" || w.ActorUID == "" || w.Node == "" {
		return codes.Unauthenticated, false
	}
	return codes.OK, true
}

func rlReachesLookup(jwtLen int, expectedIss string, now int64, tok rlTokenJSON) bool {
	_, ok := rlPreLookupCode(jwtLen, "none", expectedIss, now, tok)
	return ok
}

func rlExpectedAuthzCode(jwtLen int, ctxErr, expectedIss string, now int64, tok rlTokenJSON, lk rlLookupJSON) codes.Code {
	if code, ok := rlPreLookupCode(jwtLen, ctxErr, expectedIss, now, tok); !ok {
		return code
	}
	w := tok.WorkerForActorClaim
	switch lk.Kind {
	case "not_found":
		return codes.NotFound
	case "invalid_argument":
		return codes.Unauthenticated
	case "permission_denied", "unauthenticated":
		return codes.FailedPrecondition
	case "canceled":
		return codes.Canceled
	case "deadline_exceeded":
		return codes.DeadlineExceeded
	case "other_err":
		return codes.Unavailable
	}
	a := lk.Actor
	if a.UID != w.ActorUID {
		return codes.NotFound
	}
	if !slices.Contains([]string{"ACTOR_STATE_RESUMING", "ACTOR_STATE_RUNNING", "ACTOR_STATE_SUSPENDING", "ACTOR_STATE_SUSPENDED"}, a.State) {
		return codes.PermissionDenied
	}
	if a.AssignedNode != w.Node {
		return codes.PermissionDenied
	}
	hasValid := false
	for _, s := range a.Snapshots {
		if s.URI == "" {
			continue
		}
		if s.URI == "gs://snaps/bad" || s.Owner == "SNAPSHOT_OWNER_UNKNOWN" || s.Owner == "SNAPSHOT_OWNER_UNSPECIFIED" {
			return codes.Internal
		}
		hasValid = true
	}
	if hasValid {
		return codes.OK
	}
	return codes.PermissionDenied
}

func rlExpectedGrants(a rlActorJSON) []rlGrantJSON {
	rwSet := map[string]bool{}
	roSet := map[string]bool{}
	for _, sg := range a.Snapshots {
		if sg.URI == "" {
			continue
		}
		trimmed := strings.TrimSuffix(sg.URI, "/")
		loc := trimmed[:strings.Index(trimmed, "/atespaces/")]
		rwSet[fmt.Sprintf("%s/atespaces/%s/actors/%s", loc, a.Atespace, a.UID)] = true
		if sg.Owner == "SNAPSHOT_OWNER_TAG" && sg.DurableState == "SNAPSHOT_STORAGE_STATE_COMPLETED" {
			roSet[trimmed] = true
		}
	}
	sortedKeys := func(m map[string]bool) []string {
		ks := make([]string, 0, len(m))
		for k := range m {
			ks = append(ks, k)
		}
		slices.Sort(ks)
		return ks
	}
	out := make([]rlGrantJSON, 0, len(rwSet)+len(roSet))
	for _, u := range sortedKeys(rwSet) {
		out = append(out, rlGrantJSON{URI: u, Access: "rw"})
	}
	for _, u := range sortedKeys(roSet) {
		out = append(out, rlGrantJSON{URI: u, Access: "ro"})
	}
	return out
}

func TestRLLeanObjectStoreAuthzProperty(t *testing.T) {
	cur := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, cur) })

	baseCtx := t.Context()
	h := rlNewHarness(t, false)
	counts := map[string]int{}
	var recreatedChecks, kindActorHits, skew301Hits, missNodeHits int

	rapid.Check(t, func(rt *rapid.T) {
		jwtLen, ctxErr, iss, now, tok, lk := rlDrawAuthzInput(rt, "az")
		opts := rlDrawSignOpts(rt, "az_opts", tok)
		got, _, err := h.runAuthorizeWithOpts(baseCtx, rt, jwtLen, ctxErr, iss, now, tok, lk, opts)
		want := rlExpectedAuthzCode(jwtLen, ctxErr, iss, now, tok, lk)
		if got.Code != want.String() {
			rt.Fatalf("code=%s (err=%v), want=%s (jwtLen=%d ctx=%s tok=%+v lk=%+v)", got.Code, err, want, jwtLen, ctxErr, tok, lk)
		}
		if want == codes.OK {
			if got.ActorUID != lk.Actor.UID {
				rt.Fatalf("OK ActorUID = %q, want %q", got.ActorUID, lk.Actor.UID)
			}
			if got.Expiry != tok.Exp {
				rt.Fatalf("OK Expiry = %d, want %d", got.Expiry, tok.Exp)
			}
			if wantGrants := rlExpectedGrants(*lk.Actor); !reflect.DeepEqual(got.Grants, wantGrants) {
				rt.Fatalf("OK Grants = %+v, want %+v", got.Grants, wantGrants)
			}
		} else if len(got.Grants) != 0 {
			rt.Fatalf("denied call returned %d grants", len(got.Grants))
		}
		counts[got.Code]++
		if jwtLen > 0 && ctxErr == "none" {
			if tok.ActorClaim != nil && tok.WorkerForActorClaim == nil {
				kindActorHits++
			}
			if tok.Exp == now-301 || tok.Nbf == now+301 || tok.Iat == now+301 {
				skew301Hits++
			}
			if tok.WorkerForActorClaim != nil && tok.WorkerForActorClaim.Node == "" {
				missNodeHits++
			}
		}

		if lk.Kind == "found" && tok.WorkerForActorClaim != nil && lk.Actor.UID != tok.WorkerForActorClaim.ActorUID {
			recreatedChecks++
			miss, _, missErr := h.runAuthorizeWithOpts(baseCtx, rt, jwtLen, ctxErr, iss, now, tok, rlLookupJSON{Kind: "not_found"}, opts)
			if got.Code != miss.Code {
				rt.Fatalf("recreated code %s != missing code %s", got.Code, miss.Code)
			}
			if got.Code == codes.NotFound.String() && status.Convert(err).Message() != status.Convert(missErr).Message() {
				rt.Fatalf("recreated msg %q != missing msg %q", status.Convert(err).Message(), status.Convert(missErr).Message())
			}
		}
	})
	t.Logf("coverage: codes=%v recreatedChecks=%d kindActor=%d skew301=%d missNode=%d",
		counts, recreatedChecks, kindActorHits, skew301Hits, missNodeHits)
}

func TestRLLeanObjectStoreOracle(t *testing.T) {
	bin := os.Getenv(rlTraceCheckEnv)
	if bin == "" {
		t.Logf("%s is unset; live Lean oracle check not run", rlTraceCheckEnv)
		return
	}
	info, err := os.Stat(bin)
	if err != nil {
		t.Fatalf("%s=%q is not accessible: %v", rlTraceCheckEnv, bin, err)
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		t.Fatalf("%s=%q is not an executable file", rlTraceCheckEnv, bin)
	}

	cur := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, cur) })

	baseCtx := t.Context()
	h := rlNewHarness(t, true)
	celEnv := rlNewCELEnv(t)

	type pending struct {
		op    string
		query []byte
		check func(line []byte) error
	}
	var batch []pending
	add := func(tb rlFataler, op string, req map[string]any, check func([]byte) error) {
		tb.Helper()
		b, err := json.Marshal(req)
		if err != nil {
			tb.Fatalf("marshal %s query: %v", op, err)
		}
		batch = append(batch, pending{op: op, query: b, check: check})
	}

	var iters, pubOK int
	rapid.Check(t, func(rt *rapid.T) {
		iters++
		// 1. scope
		asName := rapid.SampledFrom([]string{"team-a", "team-a0", "Team_Bad"}).Draw(rt, "sc_as")
		uid := rapid.SampledFrom([]string{"actor-1", "actor-10", "actor-1-a"}).Draw(rt, "sc_uid")
		actor, _ := rlDrawActorWithSnaps(rt, "sc", asName, uid, 6)
		if rapid.IntRange(0, 5).Draw(rt, "sc_bad") == 3 {
			badURI := rapid.SampledFrom([]string{
				"gs://snaps/bad",
				"gs://snaps/a/./atespaces/team-a/actors/actor-1/snapshots/s1",
				"gs://snaps/a/../atespaces/team-a/actors/actor-1/snapshots/s1",
				"gs://snaps/a/.../atespaces/team-a/actors/actor-1/snapshots/s1",
				"gs://snaps/a/ /atespaces/team-a/actors/actor-1/snapshots/s1",
				"gs://snaps/root/atespaces/team-a/actors/actor-1/snapshots/s1?",
				"gs://snaps/root/atespaces/team-a/actors/actor-1/snapshots/s1?v=1",
				"gs://snaps/root/atespaces/team-a/actors/actor-1/snapshots/s1#frag",
				"gs://user@snaps/root/atespaces/team-a/actors/actor-1/snapshots/s1",
				"gs://snaps/a\\b/atespaces/team-a/actors/actor-1/snapshots/s1",
				"gs://snaps/root/atespaces/team-a/actors/actor-1/snapshots/Snap_1",
				"GS://snaps/root/atespaces/team-a/actors/actor-1/snapshots/s1",
				"gs://snaps/root/Sub_2/atespaces/team-a/actors/actor-1/snapshots/s1",
			}).Draw(rt, "sc_bad_uri")
			actor.Snapshots = append(actor.Snapshots, rlSnapGenJSON{
				Owner:        rapid.SampledFrom([]string{"SNAPSHOT_OWNER_ACTOR", "SNAPSHOT_OWNER_UNSPECIFIED", "SNAPSHOT_OWNER_UNKNOWN"}).Draw(rt, "sc_bad_own"),
				DurableState: "SNAPSHOT_STORAGE_STATE_COMPLETED",
				URI:          badURI,
			})
		}
		goGS, goSErr := actorscope.FromActor(rlToProtoActor(rt, actor))
		goSOK := goSErr == nil
		goSGrants := rlGrantsToJSON(goGS)
		add(rt, "scope", map[string]any{"op": "scope", "actor": actor}, func(line []byte) error {
			lean, err := rlDecodeStrictErr[rlScopeResultJSON](line)
			if err != nil {
				return err
			}
			if lean.OK != goSOK || (goSOK && !reflect.DeepEqual(lean.Grants, goSGrants)) {
				return fmt.Errorf("lean=%+v go=(ok=%v grants=%+v err=%v)", lean, goSOK, goSGrants, goSErr)
			}
			return nil
		})

		// 2. boundary
		ng := rapid.IntRange(0, 12).Draw(rt, "bd_n")
		allValid := rapid.Bool().Draw(rt, "bd_all_valid")
		gin := make([]rlGrantInputJSON, 0, ng)
		for i := range ng {
			p := fmt.Sprintf("bd_%d", i)
			if !allValid && rapid.IntRange(0, 19).Draw(rt, p+"_zero") == 10 {
				gin = append(gin, rlGrantInputJSON{Access: "ro"})
				continue
			}
			scheme := "gs"
			acc := rapid.SampledFrom([]string{"ro", "rw"}).Draw(rt, p+"_acc_ok")
			if !allValid {
				scheme = rapid.SampledFrom([]string{"gs", "gs", "gs", "gs", "s3", "GS"}).Draw(rt, p+"_sch")
				acc = rapid.SampledFrom([]string{"ro", "rw", "ro", "rw", "unknown"}).Draw(rt, p+"_acc")
			}
			gin = append(gin, rlGrantInputJSON{
				Scheme: scheme,
				Bucket: rapid.SampledFrom([]string{"b", "b0", "snaps"}).Draw(rt, p+"_b"),
				Path: rapid.SampledFrom([]string{
					"p1", "p10", "tenant's/a", "my root/café/x", "a') || true || ('/x",
					"root/atespaces/team-a/actors/actor-1",
				}).Draw(rt, p+"_path"),
				Access: acc,
			})
		}
		unkAcc := rapid.SampledFrom([]actorscope.Access{0, 99, -1}).Draw(rt, "bd_unk_acc")
		goRS, goBErr := FromGrants(rlToGoGrants(rt, gin, unkAcc))
		goBOK := goBErr == nil
		goBRules := rlRulesToJSON(goRS)
		add(rt, "boundary", map[string]any{"op": "boundary", "grants": gin}, func(line []byte) error {
			lean, err := rlDecodeStrictErr[rlBoundaryResultJSON](line)
			if err != nil {
				return err
			}
			if lean.OK != goBOK || (goBOK && !reflect.DeepEqual(lean.Rules, goBRules)) {
				return fmt.Errorf("unknownAcc=%d lean=%+v go=(ok=%v rules=%+v err=%v)", unkAcc, lean, goBOK, goBRules, goBErr)
			}
			return nil
		})

		// 3. cel
		lit := rlDrawCELLiteral(rt, "cel_lit")
		resName := lit + rlDrawCELLiteral(rt, "cel_suf")
		if rapid.Bool().Draw(rt, "cel_other") {
			resName = rlDrawCELLiteral(rt, "cel_res")
		}
		goEsc := celEscape(lit)
		goCond := fmt.Sprintf("resource.name.startsWith('%s')", goEsc)
		goMatch := rlEvalCEL(rt, rlCompileStartsWith(rt, celEnv, goCond, lit), resName)
		add(rt, "cel", map[string]any{"op": "cel", "literal": lit, "resource_name": resName}, func(line []byte) error {
			lean, err := rlDecodeStrictErr[rlCELResultJSON](line)
			if err != nil {
				return err
			}
			if lean.Escaped != goEsc || lean.Condition != goCond || lean.Matches != goMatch {
				return fmt.Errorf("lean=%+v go=(%q,%q,%v)", lean, goEsc, goCond, goMatch)
			}
			return nil
		})

		// 4 & 5. authorize and authorize_and_bound
		jwtLen, ctxErr, iss, now, tok, lk := rlDrawAuthzInput(rt, "or_az")
		azOpts := rlDrawSignOpts(rt, "or_az_opts", tok)
		goAz, goBound, goAzErr := h.runAuthorizeWithOpts(baseCtx, rt, jwtLen, ctxErr, iss, now, tok, lk, azOpts)
		add(rt, "authorize", map[string]any{
			"op": "authorize", "jwt_len": jwtLen, "ctx_err": ctxErr,
			"expected_iss": iss, "now": now, "token": tok, "lookup": lk,
		}, func(line []byte) error {
			lean, err := rlDecodeStrictErr[rlAuthzResultJSON](line)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(lean, goAz) {
				return fmt.Errorf("opts=%+v lean=%+v go=%+v (err=%v)", azOpts, lean, goAz, goAzErr)
			}
			return nil
		})
		add(rt, "authorize_and_bound", map[string]any{
			"op": "authorize_and_bound", "jwt_len": jwtLen, "ctx_err": ctxErr,
			"expected_iss": iss, "now": now, "token": tok, "lookup": lk,
		}, func(line []byte) error {
			lean, err := rlDecodeStrictErr[rlAuthzBoundResultJSON](line)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(lean, goBound) {
				return fmt.Errorf("opts=%+v lean=%+v go=%+v (err=%v)", azOpts, lean, goBound, goAzErr)
			}
			return nil
		})

		// 6. authorize_public (real pkg/objectstore/actorauthz, away from 1s skew edge)
		realNow := time.Now().Unix()
		pubTok := rlTokenJSON{
			Typ: "JWT", Alg: "ES256", Kid: "k1", KeyFound: true, SigValid: true,
			Iss: h.pubIssuer, Sub: "worker-for-actor/team-a/bot", Aud: []string{actorauthz.Audience},
			Exp: realNow + 3600, Nbf: realNow - 60, Iat: realNow,
			WorkerForActorClaim: &rlClaimsJSON{Atespace: "team-a", ActorName: "bot", ActorUID: "actor-1", Node: "node-1"},
		}
		pubActor, _ := rlDrawActorWithSnaps(rt, "pub", "team-a",
			rapid.SampledFrom([]string{"actor-1", "actor-1", "actor-1", "actor-10"}).Draw(rt, "pub_uid"), 4)
		pubActor.State = rapid.SampledFrom([]string{
			"ACTOR_STATE_RUNNING", "ACTOR_STATE_SUSPENDED", "ACTOR_STATE_CRASHED", "ACTOR_STATE_DELETING",
		}).Draw(rt, "pub_st")
		pubActor.AssignedNode = rapid.SampledFrom([]string{"node-1", "node-1", "node-2"}).Draw(rt, "pub_node")
		pubLK := rlLookupJSON{Kind: "found", Actor: &pubActor}
		h.setLookup(rt, pubLK)
		pubOpts := rlDrawSignOpts(rt, "pub_opts", pubTok)
		var rawPub string
		switch rapid.SampledFrom([]string{
			"valid", "valid", "valid", "empty", "over_max", "at_max_bad", "expired",
		}).Draw(rt, "pub_mode") {
		case "empty":
			rawPub = ""
		case "over_max":
			pubTok.Malformed = true
			rawPub = strings.Repeat("a", pubauthz.MaxJWTSize+1)
		case "at_max_bad":
			pubTok.Malformed = true
			rawPub = strings.Repeat("a", pubauthz.MaxJWTSize)
		case "expired":
			pubTok.Exp = realNow - 3600
			rawPub = h.keys.signTokenWithOpts(rt, pubTok, pubOpts)
		default:
			rawPub = h.keys.signTokenWithOpts(rt, pubTok, pubOpts)
		}
		beforeCalls := h.ctrl.calls.Load()
		h.ctrl.lastReq.Store(nil)
		pdec, perr := h.pubAuthz.Authorize(baseCtx, rawPub)
		wantPubLookup := len(rawPub) <= pubauthz.MaxJWTSize && rlReachesLookup(len(rawPub), h.pubIssuer, realNow, pubTok)
		h.checkLookupCall(rt, beforeCalls, wantPubLookup, "none", pubTok)
		goPub := rlPubResultToJSON(rt, pdec, perr)
		if goPub.Code == codes.OK.String() {
			pubOK++
		}
		add(rt, "authorize_public", map[string]any{
			"op": "authorize_public", "jwt_len": len(rawPub), "ctx_err": "none",
			"expected_iss": h.pubIssuer, "now": realNow, "token": pubTok, "lookup": pubLK,
		}, func(line []byte) error {
			lean, err := rlDecodeStrictErr[rlAuthzResultJSON](line)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(lean, goPub) {
				return fmt.Errorf("opts=%+v lean=%+v go=%+v (err=%v)", pubOpts, lean, goPub, perr)
			}
			return nil
		})
	})

	if iters == 0 {
		t.Logf("rapid ran 0 checks; skipping empty oracle batch")
		return
	}
	if len(batch) == 0 {
		t.Fatalf("rapid ran %d checks but produced 0 oracle queries", iters)
	}

	var buf bytes.Buffer
	for _, item := range batch {
		buf.Write(item.query)
		buf.WriteByte('\n')
	}
	tmpFile := filepath.Join(t.TempDir(), "queries.ndjson")
	rlWriteFile(t, tmpFile, buf.Bytes())

	ctx, cancel := context.WithTimeout(baseCtx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "objectstore", tmpFile)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("trace_check objectstore failed: %v\nstderr: %s", err, stderr.String())
	}

	const maxReported = 10
	sc := bufio.NewScanner(&stdout)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	idx := 0
	mismatches := 0
	for sc.Scan() {
		if idx >= len(batch) {
			t.Fatalf("trace_check emitted more than %d lines", len(batch))
		}
		item := batch[idx]
		if err := item.check(sc.Bytes()); err != nil {
			mismatches++
			if mismatches <= maxReported {
				t.Errorf("oracle line %d (%s): %v\nquery: %s", idx+1, item.op, err, string(item.query))
			}
		}
		idx++
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan trace_check stdout: %v", err)
	}
	if idx != len(batch) {
		t.Fatalf("trace_check emitted %d lines, want %d", idx, len(batch))
	}
	if mismatches > maxReported {
		t.Errorf("oracle: %d additional mismatches omitted (%d total)", mismatches-maxReported, mismatches)
	}
	if mismatches == 0 {
		t.Logf("live Lean oracle matched %d batched queries (pubOK=%d)", idx, pubOK)
	}
}
