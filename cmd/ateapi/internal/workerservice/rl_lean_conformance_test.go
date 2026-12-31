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

// FORK-ONLY(substrate-rl): checks the Lean 4 WorkerServiceModel golden table
// and live trace_check oracle against ateletauth.Authenticate,
// controlapi.HostingNode, workerservice.Server, and controlapi.RPCService.

package workerservice

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/cmd/ateapi/internal/ateletauth"
	"go.ate.dev/substrate/cmd/ateapi/internal/authz"
	"go.ate.dev/substrate/cmd/ateapi/internal/controlapi"
	"go.ate.dev/substrate/cmd/ateapi/internal/store"
	"go.ate.dev/substrate/internal/actoridjwt"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/ateinterceptors"
	"go.ate.dev/substrate/internal/localca"
	"go.ate.dev/substrate/internal/localjwtauthority"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/principal"
	"go.ate.dev/substrate/internal/resources"
	"go.ate.dev/substrate/internal/substratex509"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/types/known/timestamppb"
	"pgregory.net/rapid"
)

const (
	rlWorkerServiceGoldenPath = "testdata/rl_workerservice_model.golden.json"
	rlTraceCheckEnv           = "ATE_LEAN_TRACE_CHECK_BIN"

	rlAtespace      = "team-a"
	rlActorName     = "actor-1"
	rlActorVersion  = int64(7)
	rlActivationUID = "f91585ad-2435-4c49-bc02-1096554b774c"
	rlWorker1UUID   = testWorkerName
	rlWorker2UUID   = "3b9f1e77-2c4d-4a80-91be-6d5c8f0a7e21"
	rlWorker3UUID   = "7c4e9a12-1d8b-4f30-a521-9e8d7c6b5a43"
	rlUID1          = "5f2c1a90-7b34-4e6d-8a11-0c3e9d5b7f42"
	rlUID2          = "9a1b2c3d-4e5f-4a6b-8c7d-1e2f3a4b5c6d"
	rlUID3          = "2d3e4f5a-6b7c-4d8e-9f0a-1b2c3d4e5f60"
)

// rlTB is the common failure interface satisfied by both *testing.T and *rapid.T.
type rlTB interface {
	Helper()
	Fatalf(format string, args ...any)
	Errorf(format string, args ...any)
}

type rlGolden struct {
	SchemaVersion    int                 `json:"schema_version"`
	ServiceName      string              `json:"service_name"`
	AteletSPIFFEID   string              `json:"atelet_spiffe_id"`
	JWTLifetimeSec   int64               `json:"jwt_lifetime_sec"`
	JWTClockSkewSec  int64               `json:"jwt_clock_skew_sec"`
	JWTKinds         []rlJWTKind         `json:"jwt_kinds"`
	AllRPCs          []rlRPCEntry        `json:"all_rpcs"`
	AllActorStates   []string            `json:"all_actor_states"`
	TransferStates   []string            `json:"transfer_states"`
	Callers          []rlNamedCaller     `json:"callers"`
	AuthCases        []rlAuthCase        `json:"auth_cases"`
	HostingCases     []rlHostingCase     `json:"hosting_cases"`
	AcquireCases     []rlAcquireCase     `json:"acquire_cases"`
	RegisterCases    []rlRegisterCase    `json:"register_cases"`
	SetRuntimesCases []rlSetRuntimesCase `json:"set_runtimes_cases"`
	MintCertCases    []rlMintCertCase    `json:"mint_cert_cases"`
	MintJWTCases     []rlMintJWTCase     `json:"mint_jwt_cases"`
	SuspendCases     []rlSuspendCase     `json:"suspend_cases"`
	CrashCases       []rlCrashCase       `json:"crash_cases"`
	SnapshotCases    []rlSnapshotCase    `json:"snapshot_cases"`
	DetachCases      []rlDetachCase      `json:"detach_cases"`
	WorkerTraces     []rlWorkerTrace     `json:"worker_traces"`
}

type rlJWTKind struct {
	SubjectPfx string `json:"subject_pfx"`
	ClaimName  string `json:"claim_name"`
}

type rlRPCEntry struct {
	Method     string `json:"method"`
	FullMethod string `json:"full_method"`
}

type rlNamedCaller struct {
	Label  string      `json:"label"`
	Caller rlCallerCtx `json:"caller"`
}

type rlPodIDRaw struct {
	Namespace          string `json:"namespace"`
	ServiceAccountName string `json:"service_account_name"`
	ServiceAccountUID  string `json:"service_account_uid"`
	PodName            string `json:"pod_name"`
	PodUID             string `json:"pod_uid"`
	NodeName           string `json:"node_name"`
	NodeUID            string `json:"node_uid"`
}

type rlPodIDExt struct {
	Kind string      `json:"kind"`
	Raw  *rlPodIDRaw `json:"raw,omitempty"`
}

type rlLeafCert struct {
	Verified  bool         `json:"verified"`
	IsCA      bool         `json:"is_ca"`
	URIs      []string     `json:"uris"`
	PodIDExts []rlPodIDExt `json:"pod_id_exts"`
}

type rlCallerCtx struct {
	Transport string      `json:"transport"`
	Cert      *rlLeafCert `json:"cert,omitempty"`
	BearerJWT string      `json:"bearer_jwt"`
}

type rlWorkerAssignment struct {
	Worker   string `json:"worker"`
	NodeName string `json:"node_name"`
}

type rlActorRecord struct {
	UID              string              `json:"uid"`
	State            string              `json:"state"`
	AssignedNode     string              `json:"assigned_node"`
	WorkerAssignment *rlWorkerAssignment `json:"worker_assignment,omitempty"`
}

type rlSandboxEntry struct {
	SandboxClass string `json:"sandbox_class"`
	Payload      string `json:"payload"`
}

type rlWorkerRecord struct {
	NodeName        string           `json:"node_name"`
	IssuedEpoch     int64            `json:"issued_epoch"`
	RegisteredEpoch int64            `json:"registered_epoch"`
	IPs             []string         `json:"ips"`
	Capacity        string           `json:"capacity"`
	SandboxClasses  []rlSandboxEntry `json:"sandbox_classes"`
}

type rlLookup[T any] struct {
	Kind  string `json:"kind"`
	Value *T     `json:"value,omitempty"`
}

type rlSnapshotEntry struct {
	Gen       int32  `json:"gen"`
	UUID      string `json:"uuid"`
	URI       string `json:"uri"`
	Locality  string `json:"locality"`
	Completed bool   `json:"completed"`
}

type rlAuthResult struct {
	Code     string `json:"code"`
	PodName  string `json:"pod_name"`
	NodeName string `json:"node_name"`
}

type rlWorkerResult struct {
	Code   string          `json:"code"`
	Wrote  bool            `json:"wrote"`
	Worker *rlWorkerRecord `json:"worker,omitempty"`
}

type rlActionResult struct {
	Code            string `json:"code"`
	ReachedWorkflow bool   `json:"reached_workflow"`
	Wrote           bool   `json:"wrote"`
}

type rlDetachResult struct {
	Code         string            `json:"code"`
	AssignedNode string            `json:"assigned_node,omitempty"`
	Snapshots    []rlSnapshotEntry `json:"snapshots,omitempty"`
}

type rlAuthCase struct {
	Label            string       `json:"label"`
	ExpectedSPIFFEID string       `json:"expected_spiffe_id"`
	Caller           rlCallerCtx  `json:"caller"`
	Want             rlAuthResult `json:"want"`
}

type rlHostingCase struct {
	Actor           rlActorRecord `json:"actor"`
	WantHostingNode string        `json:"want_hosting_node"`
}

type rlAcquireCase struct {
	Caller   string                   `json:"caller"`
	ReqValid bool                     `json:"req_valid"`
	Worker   rlLookup[rlWorkerRecord] `json:"worker"`
	Write    string                   `json:"write"`
	Want     rlWorkerResult           `json:"want"`
}

type rlRegisterCase struct {
	Caller   string                   `json:"caller"`
	ReqValid bool                     `json:"req_valid"`
	Epoch    int64                    `json:"epoch"`
	IPs      []string                 `json:"ips"`
	Capacity string                   `json:"capacity"`
	Worker   rlLookup[rlWorkerRecord] `json:"worker"`
	Write    string                   `json:"write"`
	Want     rlWorkerResult           `json:"want"`
}

type rlSetRuntimesCase struct {
	Caller   string                   `json:"caller"`
	ReqValid bool                     `json:"req_valid"`
	Epoch    int64                    `json:"epoch"`
	Classes  []rlSandboxEntry         `json:"classes"`
	Worker   rlLookup[rlWorkerRecord] `json:"worker"`
	Write    string                   `json:"write"`
	Want     rlWorkerResult           `json:"want"`
}

type rlMintCertCase struct {
	Caller      string                  `json:"caller"`
	ReqValid    bool                    `json:"req_valid"`
	ReqWorker   string                  `json:"req_worker"`
	ReqActorUID string                  `json:"req_actor_uid"`
	Actor       rlLookup[rlActorRecord] `json:"actor"`
	CSRValid    bool                    `json:"csr_valid"`
	SignOK      bool                    `json:"sign_ok"`
	WantCode    string                  `json:"want_code"`
}

type rlMintJWTCase struct {
	Caller      string                  `json:"caller"`
	ReqValid    bool                    `json:"req_valid"`
	ReqActorUID string                  `json:"req_actor_uid"`
	Actor       rlLookup[rlActorRecord] `json:"actor"`
	SignOK      bool                    `json:"sign_ok"`
	WantCode    string                  `json:"want_code"`
}

type rlSuspendCase struct {
	Caller      string                   `json:"caller"`
	ReqValid    bool                     `json:"req_valid"`
	ReqWorker   string                   `json:"req_worker"`
	ReqActorUID string                   `json:"req_actor_uid"`
	Worker      rlLookup[rlWorkerRecord] `json:"worker"`
	Actor       rlLookup[rlActorRecord]  `json:"actor"`
	Control     string                   `json:"control"`
	Recheck     string                   `json:"recheck"`
	Want        rlActionResult           `json:"want"`
}

type rlCrashCase struct {
	Caller          string                   `json:"caller"`
	ReqValid        bool                     `json:"req_valid"`
	ReqWorker       string                   `json:"req_worker"`
	ReqActorUID     string                   `json:"req_actor_uid"`
	Worker          rlLookup[rlWorkerRecord] `json:"worker"`
	Actor           rlLookup[rlActorRecord]  `json:"actor"`
	Lease           string                   `json:"lease"`
	UnderLeaseActor rlLookup[rlActorRecord]  `json:"under_lease_actor"`
	Write           string                   `json:"write"`
	Want            rlActionResult           `json:"want"`
}

type rlSnapshotCase struct {
	Caller          string                  `json:"caller"`
	ReqValid        bool                    `json:"req_valid"`
	ReqActorUID     string                  `json:"req_actor_uid"`
	Actor           rlLookup[rlActorRecord] `json:"actor"`
	Lease           string                  `json:"lease"`
	UnderLeaseActor rlLookup[rlActorRecord] `json:"under_lease_actor"`
	Apply           string                  `json:"apply"`
	Write           string                  `json:"write"`
	Want            rlActionResult          `json:"want"`
}

type rlDetachCase struct {
	Label        string            `json:"label"`
	State        string            `json:"state"`
	AssignedNode string            `json:"assigned_node"`
	Node         string            `json:"node"`
	UpTo         int32             `json:"up_to"`
	Snapshots    []rlSnapshotEntry `json:"snapshots"`
	Want         rlDetachResult    `json:"want"`
}

type rlNamedWorkerOp struct {
	Kind     string           `json:"kind"`
	Caller   string           `json:"caller"`
	ReqValid bool             `json:"req_valid"`
	Epoch    int64            `json:"epoch,omitempty"`
	IPs      []string         `json:"ips,omitempty"`
	Capacity string           `json:"capacity,omitempty"`
	Classes  []rlSandboxEntry `json:"classes,omitempty"`
	Write    string           `json:"write"`
}

type rlWorkerTraceStep struct {
	Op         rlNamedWorkerOp `json:"op"`
	WantCode   string          `json:"want_code"`
	WantWrote  bool            `json:"want_wrote"`
	WantWorker rlWorkerRecord  `json:"want_worker"`
}

type rlWorkerTrace struct {
	Label   string              `json:"label"`
	Initial rlWorkerRecord      `json:"initial"`
	Steps   []rlWorkerTraceStep `json:"steps"`
}

func rlDecodeStrictErr(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("decode JSON: %w (input: %s)", err, string(data))
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("unexpected trailing JSON data: %v", err)
	}
	return nil
}

func rlDecodeStrict(tb rlTB, data []byte, dst any) {
	tb.Helper()
	if err := rlDecodeStrictErr(data, dst); err != nil {
		tb.Fatalf("%v", err)
	}
}

func rlLoadGolden(t *testing.T) *rlGolden {
	t.Helper()
	raw, err := os.ReadFile(rlWorkerServiceGoldenPath)
	if err != nil {
		t.Fatalf("read golden table %s: %v", rlWorkerServiceGoldenPath, err)
	}
	var g rlGolden
	rlDecodeStrict(t, raw, &g)
	if g.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", g.SchemaVersion)
	}
	counts := map[string]int{
		"jwt_kinds":          len(g.JWTKinds),
		"all_rpcs":           len(g.AllRPCs),
		"all_actor_states":   len(g.AllActorStates),
		"transfer_states":    len(g.TransferStates),
		"callers":            len(g.Callers),
		"auth_cases":         len(g.AuthCases),
		"hosting_cases":      len(g.HostingCases),
		"acquire_cases":      len(g.AcquireCases),
		"register_cases":     len(g.RegisterCases),
		"set_runtimes_cases": len(g.SetRuntimesCases),
		"mint_cert_cases":    len(g.MintCertCases),
		"mint_jwt_cases":     len(g.MintJWTCases),
		"suspend_cases":      len(g.SuspendCases),
		"crash_cases":        len(g.CrashCases),
		"snapshot_cases":     len(g.SnapshotCases),
		"detach_cases":       len(g.DetachCases),
		"worker_traces":      len(g.WorkerTraces),
	}
	for name, n := range counts {
		if n == 0 {
			t.Fatalf("golden section %s is empty", name)
		}
	}
	return &g
}

// rlMemStore is an in-memory cloning store.Interface subset for fast,
// deterministic WorkerService and controlapi tests without Postgres.
type rlMemStore struct {
	store.Interface

	mu sync.Mutex

	workers map[string]*ateapi.Worker
	actors  map[resources.ActorRef]*ateapi.Actor

	getWorkerErr    error
	updateWorkerErr error
	getActorErr     error
	updateActorErr  error
	leaseErr        error
	onAcquireLease  func()

	workerWrites  int
	actorWrites   int
	leaseAttempts int
	leasesClosed  int
}

func newRLMemStore() *rlMemStore {
	return &rlMemStore{
		workers: make(map[string]*ateapi.Worker),
		actors:  make(map[resources.ActorRef]*ateapi.Actor),
	}
}

func (s *rlMemStore) GetWorker(_ context.Context, name string) (*ateapi.Worker, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.getWorkerErr != nil {
		return nil, s.getWorkerErr
	}
	w, ok := s.workers[name]
	if !ok {
		return nil, store.ErrNotFound
	}
	return proto.CloneOf(w), nil
}

func (s *rlMemStore) UpdateWorker(_ context.Context, name string, pre store.Precondition, mutate func(*ateapi.Worker) error) (*ateapi.Worker, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := pre.ValidateRequired(); err != nil {
		return nil, err
	}
	if s.updateWorkerErr != nil {
		return nil, s.updateWorkerErr
	}
	w, ok := s.workers[name]
	if !ok {
		return nil, store.ErrNotFound
	}
	if err := pre.Check(w.GetMetadata()); err != nil {
		return nil, err
	}
	next := proto.CloneOf(w)
	if err := mutate(next); err != nil {
		return nil, err
	}
	next.Metadata.Version++
	next.Metadata.UpdateTime = timestamppb.Now()
	s.workers[name] = next
	s.workerWrites++
	return proto.CloneOf(next), nil
}

func (s *rlMemStore) GetActor(_ context.Context, ref resources.ActorRef) (*ateapi.Actor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.getActorErr != nil {
		return nil, s.getActorErr
	}
	a, ok := s.actors[ref]
	if !ok {
		return nil, store.ErrNotFound
	}
	return proto.CloneOf(a), nil
}

func (s *rlMemStore) UpdateActor(_ context.Context, ref resources.ActorRef, pre store.Precondition, mutate func(*ateapi.Actor) error) (*ateapi.Actor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := pre.ValidateRequired(); err != nil {
		return nil, err
	}
	if s.updateActorErr != nil {
		return nil, s.updateActorErr
	}
	a, ok := s.actors[ref]
	if !ok {
		return nil, store.ErrNotFound
	}
	if err := pre.Check(a.GetMetadata()); err != nil {
		return nil, err
	}
	next := proto.CloneOf(a)
	if err := mutate(next); err != nil {
		return nil, err
	}
	next.Metadata.Version++
	next.Metadata.UpdateTime = timestamppb.Now()
	s.actors[ref] = next
	s.actorWrites++
	return proto.CloneOf(next), nil
}

func (s *rlMemStore) UpdateActorAndRelease(ctx context.Context, ref resources.ActorRef, pre store.Precondition, mutate func(*ateapi.Actor) error) (*ateapi.Actor, error) {
	return s.UpdateActor(ctx, ref, pre, mutate)
}

func (s *rlMemStore) AcquireLease(ctx context.Context, _ string) (*store.Lease, error) {
	s.mu.Lock()
	s.leaseAttempts++
	hook := s.onAcquireLease
	s.onAcquireLease = nil
	leaseErr := s.leaseErr
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	if leaseErr != nil {
		return nil, leaseErr
	}
	leaseCtx, cancel := context.WithCancel(ctx)
	return store.NewLease(leaseCtx, func() {
		cancel()
		s.mu.Lock()
		s.leasesClosed++
		s.mu.Unlock()
	}), nil
}

type rlControlAdapter struct {
	real    *controlapi.RPCService
	suspend *fakeControl
}

func (c *rlControlAdapter) SuspendActor(ctx context.Context, req *ateapi.SuspendActorRequest) (*ateapi.SuspendActorResponse, error) {
	return c.suspend.SuspendActor(ctx, req)
}

func (c *rlControlAdapter) ApplyActorSnapshotState(ctx context.Context, ref resources.ActorRef, uid, node string, state *ateapi.ActorSnapshotState) error {
	return c.real.ApplyActorSnapshotState(ctx, ref, uid, node, state)
}

func (c *rlControlAdapter) CrashActorReportedByWorker(ctx context.Context, ref resources.ActorRef, uid, workerName, msg string) (*ateapi.Actor, error) {
	return c.real.CrashActorReportedByWorker(ctx, ref, uid, workerName, msg)
}

type rlFailingCAPool struct{}

func (rlFailingCAPool) CreateCertificate(*x509.Certificate, crypto.PublicKey) ([][]byte, error) {
	return nil, errors.New("ca signer unavailable")
}

func (rlFailingCAPool) TrustAnchors() ([]*x509.Certificate, error) {
	return nil, errors.New("ca signer unavailable")
}

type rlFailingJWTPool struct{}

func (rlFailingJWTPool) SignJWT(*actoridjwt.Claims) (string, error) {
	return "", errors.New("jwt signer unavailable")
}

func (rlFailingJWTPool) VerificationKeys() ([]*localjwtauthority.VerificationKey, error) {
	return nil, errors.New("jwt signer unavailable")
}

type rlNonTLSAuthInfo struct{}

func (rlNonTLSAuthInfo) AuthType() string { return "insecure-test" }

type rlHarness struct {
	gates       *preview.Gates
	caPool      localca.Pool
	caRoots     *x509.CertPool
	failCAPool  localca.Pool
	jwtPool     localjwtauthority.Pool
	jwtKeys     []*localjwtauthority.VerificationKey
	failJWTPool localjwtauthority.Pool
	validCSR    []byte
	csrKey      *ecdsa.PrivateKey
	badSigCSR   []byte
	certPub     ed25519.PublicKey
	certPriv    ed25519.PrivateKey
	podIDOID    asn1.ObjectIdentifier
	errInt      grpc.UnaryServerInterceptor
	authzInt    grpc.UnaryServerInterceptor
	conflictErr error
}

func newRLHarness(t *testing.T) *rlHarness {
	t.Helper()
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(prev) })

	csrKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CSR key: %v", err)
	}
	extraURI, err := url.Parse("spiffe://cluster.local/ns/ate-system/sa/atelet")
	if err != nil {
		t.Fatalf("parse extra URI: %v", err)
	}
	validCSR, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:        pkix.Name{CommonName: "ignored-cn"},
		DNSNames:       []string{"ignored.example.com"},
		EmailAddresses: []string{"ignored@example.com"},
		IPAddresses:    []net.IP{net.ParseIP("192.0.2.1")},
		URIs:           []*url.URL{extraURI},
	}, csrKey)
	if err != nil {
		t.Fatalf("create CSR: %v", err)
	}
	badSigCSR := slices.Clone(validCSR)
	badSigCSR[len(badSigCSR)-1] ^= 0x01
	parsedBad, err := x509.ParseCertificateRequest(badSigCSR)
	if err != nil {
		t.Fatalf("expected corrupted-signature CSR to parse: %v", err)
	}
	if err := parsedBad.CheckSignature(); err == nil {
		t.Fatal("expected corrupted-signature CSR to fail CheckSignature")
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate peer cert key: %v", err)
	}
	oid := append(slices.Clone(substratex509.GoogleSubstratePEN), 1)

	caPool := newTestCAPool(t)
	anchors, err := caPool.TrustAnchors()
	if err != nil || len(anchors) == 0 {
		t.Fatalf("CA trust anchors: len=%d err=%v", len(anchors), err)
	}
	caRoots := x509.NewCertPool()
	for _, a := range anchors {
		caRoots.AddCert(a)
	}
	jwtPool := newTestJWTPool(t)
	jwtKeys, err := jwtPool.VerificationKeys()
	if err != nil || len(jwtKeys) == 0 {
		t.Fatalf("JWT verification keys: len=%d err=%v", len(jwtKeys), err)
	}

	return &rlHarness{
		gates:       preview.NewForTest(t),
		caPool:      caPool,
		caRoots:     caRoots,
		failCAPool:  rlFailingCAPool{},
		jwtPool:     jwtPool,
		jwtKeys:     jwtKeys,
		failJWTPool: rlFailingJWTPool{},
		validCSR:    validCSR,
		csrKey:      csrKey,
		badSigCSR:   badSigCSR,
		certPub:     pub,
		certPriv:    priv,
		podIDOID:    oid,
		errInt:      ateinterceptors.NewServerUnaryInterceptor(false),
		authzInt:    authz.UnaryServerInterceptor(nil, nil),
		conflictErr: store.ErrVersionConflict,
	}
}

func (h *rlHarness) newServer(st *rlMemStore, spiffeID string, suspend *fakeControl, caOK, jwtOK bool) *Server {
	ca := h.caPool
	if !caOK {
		ca = h.failCAPool
	}
	jwt := h.jwtPool
	if !jwtOK {
		jwt = h.failJWTPool
	}
	rpcSvc, _ := controlapi.NewRPCService(st, nil, nil, nil, "", nil, nil, testActorJWTIssuer, jwt, ca, "", h.gates)
	if suspend == nil {
		suspend = &fakeControl{}
	}
	return New(st, &rlControlAdapter{real: rpcSvc, suspend: suspend}, spiffeID, ca, testActorJWTIssuer, jwt, h.gates)
}

func rlInvoke[Req, Resp any](h *rlHarness, ctx context.Context, fullMethod string, req Req, fn func(context.Context, Req) (Resp, error)) (Resp, *status.Status) {
	info := &grpc.UnaryServerInfo{FullMethod: fullMethod}
	raw, err := h.errInt(ctx, req, info, func(ctx context.Context, r any) (any, error) {
		return h.authzInt(ctx, r, info, func(ctx context.Context, r any) (any, error) {
			return fn(ctx, r.(Req))
		})
	})
	if err != nil {
		var zero Resp
		return zero, status.Convert(err)
	}
	return raw.(Resp), status.New(codes.OK, "")
}

func (h *rlHarness) buildCallerCtx(tb rlTB, c rlCallerCtx, roundTripDER bool) context.Context {
	tb.Helper()
	ctx := context.Background()
	if c.BearerJWT != "" {
		ctx = principal.InjectContext(ctx, principal.PrincipalInfo{
			ID:     c.BearerJWT,
			Kind:   principal.KindJWT,
			Issuer: "https://issuer.example",
		})
	}
	switch c.Transport {
	case "no_peer":
		return ctx
	case "non_tls":
		return peer.NewContext(ctx, &peer.Peer{AuthInfo: rlNonTLSAuthInfo{}})
	case "tls_no_cert":
		return peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{}})
	case "tls_cert":
		if c.Cert == nil {
			tb.Fatalf("tls_cert caller missing cert")
		}
		cert := h.buildLeafCert(tb, *c.Cert, roundTripDER)
		state := tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
		if c.Cert.Verified {
			state.VerifiedChains = [][]*x509.Certificate{{cert}}
		}
		return peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{State: state}})
	default:
		tb.Fatalf("unknown transport %q", c.Transport)
		return ctx
	}
}

func (h *rlHarness) buildLeafCert(tb rlTB, lc rlLeafCert, roundTripDER bool) *x509.Certificate {
	tb.Helper()
	uris := make([]*url.URL, 0, len(lc.URIs))
	hasEmptyURI := false
	for _, raw := range lc.URIs {
		if raw == "" {
			hasEmptyURI = true
			uris = append(uris, &url.URL{})
			continue
		}
		u, err := url.Parse(raw)
		if err != nil {
			tb.Fatalf("parse URI %q: %v", raw, err)
		}
		if u.String() != raw {
			tb.Fatalf("URI %q normalized to %q", raw, u.String())
		}
		uris = append(uris, u)
	}
	exts := make([]pkix.Extension, 0, len(lc.PodIDExts))
	for _, e := range lc.PodIDExts {
		switch e.Kind {
		case "malformed":
			exts = append(exts, pkix.Extension{Id: h.podIDOID, Value: []byte("{not-json")})
		case "decoded":
			if e.Raw == nil {
				tb.Fatalf("decoded pod_id_ext missing raw")
			}
			b, err := json.Marshal(&substratex509.PodIdentity{
				Namespace:          e.Raw.Namespace,
				ServiceAccountName: e.Raw.ServiceAccountName,
				ServiceAccountUID:  e.Raw.ServiceAccountUID,
				PodName:            e.Raw.PodName,
				PodUID:             e.Raw.PodUID,
				NodeName:           e.Raw.NodeName,
				NodeUID:            e.Raw.NodeUID,
			})
			if err != nil {
				tb.Fatalf("marshal PodIdentity: %v", err)
			}
			exts = append(exts, pkix.Extension{Id: h.podIDOID, Value: b})
		default:
			tb.Fatalf("unknown pod_id_ext kind %q", e.Kind)
		}
	}
	if roundTripDER && !hasEmptyURI && len(exts) <= 1 {
		tmpl := &x509.Certificate{
			SerialNumber:          big.NewInt(1),
			NotBefore:             time.Now().Add(-time.Hour),
			NotAfter:              time.Now().Add(time.Hour),
			BasicConstraintsValid: true,
			IsCA:                  lc.IsCA,
			URIs:                  uris,
			ExtraExtensions:       exts,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, h.certPub, h.certPriv)
		if err != nil {
			tb.Fatalf("create peer cert: %v", err)
		}
		parsed, err := x509.ParseCertificate(der)
		if err != nil {
			tb.Fatalf("parse peer cert: %v", err)
		}
		return parsed
	}
	return &x509.Certificate{
		BasicConstraintsValid: true,
		IsCA:                  lc.IsCA,
		URIs:                  uris,
		Extensions:            exts,
	}
}

func rlMapWorker(tb rlTB, sym string) string {
	tb.Helper()
	switch sym {
	case "":
		return ""
	case "w1":
		return rlWorker1UUID
	case "w2":
		return rlWorker2UUID
	case "w3":
		return rlWorker3UUID
	default:
		tb.Fatalf("unknown worker symbol %q", sym)
		return ""
	}
}

func rlMapUID(tb rlTB, sym string) string {
	tb.Helper()
	switch sym {
	case "uid-1":
		return rlUID1
	case "uid-2":
		return rlUID2
	case "uid-3":
		return rlUID3
	default:
		tb.Fatalf("unknown uid symbol %q", sym)
		return ""
	}
}

func rlMapCapacity(tb rlTB, sym string) *ateapi.WorkerResources {
	tb.Helper()
	switch sym {
	case "":
		return nil
	case "cap-1":
		return &ateapi.WorkerResources{Actors: 1}
	case "cap-2":
		return &ateapi.WorkerResources{Actors: 4}
	case "cap-3":
		return &ateapi.WorkerResources{Actors: 8}
	default:
		tb.Fatalf("unknown capacity symbol %q", sym)
		return nil
	}
}

func rlUnmapCapacity(tb rlTB, cap *ateapi.WorkerResources) string {
	tb.Helper()
	if cap == nil {
		return ""
	}
	switch cap.GetActors() {
	case 1:
		return "cap-1"
	case 4:
		return "cap-2"
	case 8:
		return "cap-3"
	default:
		tb.Fatalf("unexpected capacity actors %d", cap.GetActors())
		return ""
	}
}

func rlMapSandboxEntry(tb rlTB, e rlSandboxEntry) *ateapi.WorkerSandboxClass {
	tb.Helper()
	switch e.Payload {
	case "v1":
		return testClass(e.SandboxClass, testCompat("amd64"))
	case "v2":
		return testClass(e.SandboxClass, testCompat("arm64"))
	case "v3":
		return testClass(e.SandboxClass, testCompat("amd64"), testCompat("arm64"))
	default:
		tb.Fatalf("unknown sandbox payload %q", e.Payload)
		return nil
	}
}

func rlUnmapSandboxEntry(tb rlTB, c *ateapi.WorkerSandboxClass) rlSandboxEntry {
	tb.Helper()
	attrs := c.GetDefaultRuntime().GetVersion().GetAttributes()
	arch := ""
	if len(attrs) == 1 {
		arch = attrs[0].GetValue()
	}
	var payload string
	switch {
	case arch == "amd64" && len(c.GetRestorableRuntimes()) == 0:
		payload = "v1"
	case arch == "arm64" && len(c.GetRestorableRuntimes()) == 0:
		payload = "v2"
	case arch == "amd64" && len(c.GetRestorableRuntimes()) == 1:
		payload = "v3"
	default:
		tb.Fatalf("unexpected sandbox class %v", c)
	}
	return rlSandboxEntry{SandboxClass: c.GetSandboxClass(), Payload: payload}
}

func rlMapActorState(tb rlTB, name string) ateapi.ActorState {
	tb.Helper()
	v, ok := ateapi.ActorState_value[name]
	if !ok {
		tb.Fatalf("unknown actor state %q", name)
	}
	return ateapi.ActorState(v)
}

func (h *rlHarness) mapWriteErr(tb rlTB, outcome string) error {
	tb.Helper()
	switch outcome {
	case "ok":
		return nil
	case "not_found":
		return store.ErrNotFound
	case "conflict":
		if h.conflictErr != nil {
			return h.conflictErr
		}
		return store.ErrVersionConflict
	case "err":
		return errors.New("injected store write error")
	default:
		tb.Fatalf("unknown write outcome %q", outcome)
		return nil
	}
}

func rlMapLeaseErr(tb rlTB, outcome string) error {
	tb.Helper()
	switch outcome {
	case "acquired":
		return nil
	case "conflict":
		return store.ErrLeaseConflict
	case "err":
		return errors.New("injected lease error")
	default:
		tb.Fatalf("unknown lease outcome %q", outcome)
		return nil
	}
}

func rlBuildWorker(tb rlTB, name string, r rlWorkerRecord) *ateapi.Worker {
	tb.Helper()
	ts := timestamppb.New(time.Unix(1700000000, 0))
	cls := make([]*ateapi.WorkerSandboxClass, 0, len(r.SandboxClasses))
	for _, e := range r.SandboxClasses {
		cls = append(cls, rlMapSandboxEntry(tb, e))
	}
	return &ateapi.Worker{
		Metadata: &ateapi.ResourceMetadata{
			Name:       name,
			Uid:        name,
			Version:    1,
			CreateTime: ts,
			UpdateTime: ts,
		},
		WorkerNamespace: "ate-system",
		WorkerPool:      "pool-1",
		WorkerPod:       "worker-pod-1",
		WorkerPodUid:    name,
		NodeName:        r.NodeName,
		Status: &ateapi.WorkerStatus{
			State:           ateapi.WorkerState_WORKER_STATE_ACTIVE,
			IssuedEpoch:     r.IssuedEpoch,
			RegisteredEpoch: r.RegisteredEpoch,
			Ips:             slices.Clone(r.IPs),
			Capacity:        rlMapCapacity(tb, r.Capacity),
			SandboxClasses:  cls,
		},
	}
}

func rlReadWorkerRecord(tb rlTB, w *ateapi.Worker) rlWorkerRecord {
	tb.Helper()
	ips := make([]string, len(w.GetStatus().GetIps()))
	copy(ips, w.GetStatus().GetIps())
	cls := make([]rlSandboxEntry, 0, len(w.GetStatus().GetSandboxClasses()))
	for _, c := range w.GetStatus().GetSandboxClasses() {
		cls = append(cls, rlUnmapSandboxEntry(tb, c))
	}
	return rlWorkerRecord{
		NodeName:        w.GetNodeName(),
		IssuedEpoch:     w.GetStatus().GetIssuedEpoch(),
		RegisteredEpoch: w.GetStatus().GetRegisteredEpoch(),
		IPs:             ips,
		Capacity:        rlUnmapCapacity(tb, w.GetStatus().GetCapacity()),
		SandboxClasses:  cls,
	}
}

func rlBuildActor(tb rlTB, r rlActorRecord) *ateapi.Actor {
	tb.Helper()
	ts := timestamppb.New(time.Unix(1700000000, 0))
	var wa *ateapi.WorkerAssignment
	if r.WorkerAssignment != nil {
		wName := rlMapWorker(tb, r.WorkerAssignment.Worker)
		podUID := wName
		if podUID == "" {
			podUID = rlWorker1UUID
		}
		wa = &ateapi.WorkerAssignment{
			Worker:          &ateapi.ObjectRef{Name: wName},
			WorkerNamespace: "ate-system",
			WorkerPool:      "pool-1",
			WorkerPod:       "worker-pod-1",
			WorkerPodUid:    podUID,
			NodeName:        r.WorkerAssignment.NodeName,
		}
	}
	return &ateapi.Actor{
		Metadata: &ateapi.ResourceMetadata{
			Atespace:   rlAtespace,
			Name:       rlActorName,
			Uid:        rlMapUID(tb, r.UID),
			Version:    rlActorVersion,
			CreateTime: ts,
			UpdateTime: ts,
		},
		ActorTemplate: &ateapi.ObjectRef{Atespace: rlAtespace, Name: "tmpl-1"},
		Status: &ateapi.ActorStatus{
			State:            rlMapActorState(tb, r.State),
			AssignedNode:     r.AssignedNode,
			WorkerAssignment: wa,
		},
	}
}

func rlActorRef() resources.ActorRef {
	return resources.ActorRef{Atespace: rlAtespace, Name: rlActorName}
}

func rlActorObjRef() *ateapi.ObjectRef {
	return &ateapi.ObjectRef{Atespace: rlAtespace, Name: rlActorName}
}

func rlSeedWorkerLookup(tb rlTB, st *rlMemStore, name string, lk rlLookup[rlWorkerRecord]) {
	tb.Helper()
	switch lk.Kind {
	case "not_found":
	case "err":
		st.getWorkerErr = errors.New("injected worker read error")
	case "found":
		if lk.Value == nil {
			tb.Fatalf("found worker lookup missing value")
		}
		st.workers[name] = rlBuildWorker(tb, name, *lk.Value)
	default:
		tb.Fatalf("unknown worker lookup kind %q", lk.Kind)
	}
}

func rlSeedActorLookup(tb rlTB, st *rlMemStore, lk rlLookup[rlActorRecord], decorate func(*ateapi.Actor)) {
	tb.Helper()
	ref := rlActorRef()
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.actors, ref)
	st.getActorErr = nil
	switch lk.Kind {
	case "not_found":
	case "err":
		st.getActorErr = errors.New("injected actor read error")
	case "found":
		if lk.Value == nil {
			tb.Fatalf("found actor lookup missing value")
		}
		a := rlBuildActor(tb, *lk.Value)
		if decorate != nil {
			decorate(a)
		}
		st.actors[ref] = a
	default:
		tb.Fatalf("unknown actor lookup kind %q", lk.Kind)
	}
}

func rlBuildSnapshot(e rlSnapshotEntry) *ateapi.Snapshot {
	st := ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_PENDING
	if e.Completed {
		st = ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED
	}
	return &ateapi.Snapshot{
		Uuid:       e.UUID,
		Generation: e.Gen,
		Owner:      ateapi.SnapshotOwner_SNAPSHOT_OWNER_ACTOR,
		Fidelity:   ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
		Locality:   e.Locality,
		DurableSnapshot: &ateapi.SnapshotStorage{
			State:  st,
			Object: &ateapi.ObjectSnapshot{SnapshotUri: e.URI},
		},
	}
}

func rlBuildSnapshotReport(gen int32, uuid, uri string) *ateapi.SnapshotReport {
	return &ateapi.SnapshotReport{
		Uuid:            uuid,
		Generation:      gen,
		Fidelity:        ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
		Object:          &ateapi.ObjectSnapshot{SnapshotUri: uri},
		LocalCommitTime: timestamppb.New(time.Unix(1700000000, 0)),
	}
}

func rlSnapshotFixture(tb rlTB, apply string) (func(*ateapi.Actor), *ateapi.ActorSnapshotState) {
	tb.Helper()
	const baseURI = "gs://bucket/actors/a1/snap-1"
	const baseUUID = "snap-1"
	local := rlBuildSnapshotReport(1, baseUUID, baseURI)
	switch apply {
	case "no_change":
		dec := func(a *ateapi.Actor) {
			loc := a.GetStatus().GetAssignedNode()
			if loc == "" {
				loc = "node-1"
			}
			a.Status.LastAssignedGeneration = 1
			a.Status.Snapshots = []*ateapi.Snapshot{rlBuildSnapshot(rlSnapshotEntry{
				Gen: 1, UUID: baseUUID, URI: baseURI, Locality: loc, Completed: true,
			})}
		}
		return dec, &ateapi.ActorSnapshotState{LatestLocal: local, LatestDurable: proto.CloneOf(local)}
	case "changed":
		dec := func(a *ateapi.Actor) {
			loc := a.GetStatus().GetAssignedNode()
			if loc == "" {
				loc = "node-1"
			}
			a.Status.LastAssignedGeneration = 1
			snap := rlBuildSnapshot(rlSnapshotEntry{
				Gen: 1, UUID: baseUUID, URI: baseURI, Locality: loc, Completed: false,
			})
			snap.Fidelity = ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS
			a.Status.Snapshots = []*ateapi.Snapshot{snap}
		}
		return dec, &ateapi.ActorSnapshotState{LatestLocal: local, LatestDurable: proto.CloneOf(local)}
	case "failed_precondition":
		dec := func(a *ateapi.Actor) {
			loc := a.GetStatus().GetAssignedNode()
			if loc == "" {
				loc = "node-1"
			}
			a.Status.LastAssignedGeneration = 1
			a.Status.Snapshots = []*ateapi.Snapshot{rlBuildSnapshot(rlSnapshotEntry{
				Gen: 1, UUID: baseUUID, URI: baseURI, Locality: loc, Completed: false,
			})}
		}
		return dec, &ateapi.ActorSnapshotState{
			LatestLocal:   local,
			LatestDurable: rlBuildSnapshotReport(1, "snap-other", baseURI),
		}
	case "invalid_argument":
		dec := func(a *ateapi.Actor) {
			loc := a.GetStatus().GetAssignedNode()
			if loc == "" {
				loc = "node-1"
			}
			a.Status.LastAssignedGeneration = 1
			a.Status.Snapshots = []*ateapi.Snapshot{rlBuildSnapshot(rlSnapshotEntry{
				Gen: 1, UUID: baseUUID, URI: baseURI, Locality: loc, Completed: false,
			})}
		}
		return dec, &ateapi.ActorSnapshotState{
			LatestLocal:   local,
			LatestDurable: rlBuildSnapshotReport(1, baseUUID, "gs://bucket/actors/a1/snap-wrong"),
		}
	default:
		tb.Fatalf("unknown snapshot apply outcome %q", apply)
		return nil, nil
	}
}

func (h *rlHarness) verifyAndDecodeJWT(tb rlTB, token string) actoridjwt.WireClaims {
	tb.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		tb.Fatalf("JWT has %d parts, want 3", len(parts))
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		tb.Fatalf("decode JWT header: %v", err)
	}
	var hdr struct {
		Typ string `json:"typ"`
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		tb.Fatalf("unmarshal JWT header: %v", err)
	}
	if hdr.Typ != "JWT" || hdr.Alg != "ES256" {
		tb.Fatalf("JWT header = %+v, want typ=JWT alg=ES256", hdr)
	}
	var pub *ecdsa.PublicKey
	for _, vk := range h.jwtKeys {
		if vk.KeyID == hdr.Kid && vk.Algorithm == hdr.Alg {
			ec, ok := vk.PublicKey.(*ecdsa.PublicKey)
			if ok {
				pub = ec
				break
			}
		}
	}
	if pub == nil {
		tb.Fatalf("no ES256 verification key found for kid %q", hdr.Kid)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		tb.Fatalf("decode JWT signature: %v", err)
	}
	if len(sig) != 64 {
		tb.Fatalf("ES256 signature length = %d, want 64", len(sig))
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, digest[:], r, s) {
		tb.Fatalf("JWT ES256 signature verification failed")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		tb.Fatalf("decode JWT payload: %v", err)
	}
	var claims actoridjwt.WireClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		tb.Fatalf("unmarshal JWT payload: %v", err)
	}
	return claims
}

func (h *rlHarness) checkMintedCert(tb rlTB, resp *ateapi.MintWorkerActorCertificateResponse, wantUID string, before, after time.Time) {
	tb.Helper()
	chain := resp.GetActorCertificates()
	if len(chain) == 0 {
		tb.Fatalf("empty certificate chain")
	}
	leaf, err := x509.ParseCertificate(chain[0])
	if err != nil {
		tb.Fatalf("parse minted leaf cert: %v", err)
	}
	intermediates := x509.NewCertPool()
	for i, der := range chain[1:] {
		ic, err := x509.ParseCertificate(der)
		if err != nil {
			tb.Fatalf("parse intermediate cert[%d]: %v", i+1, err)
		}
		intermediates.AddCert(ic)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots:         h.caRoots,
		Intermediates: intermediates,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		tb.Fatalf("minted leaf failed Verify: %v", err)
	}
	if !h.csrKey.PublicKey.Equal(leaf.PublicKey) {
		tb.Fatalf("minted leaf public key does not match CSR key")
	}
	if !leaf.BasicConstraintsValid || leaf.IsCA {
		tb.Fatalf("minted leaf BasicConstraintsValid=%v IsCA=%v, want true/false", leaf.BasicConstraintsValid, leaf.IsCA)
	}
	if leaf.KeyUsage != x509.KeyUsageDigitalSignature {
		tb.Fatalf("minted leaf KeyUsage=%v, want KeyUsageDigitalSignature", leaf.KeyUsage)
	}
	wantEKU := []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}
	if !slices.Equal(leaf.ExtKeyUsage, wantEKU) {
		tb.Fatalf("minted leaf ExtKeyUsage=%v, want %v", leaf.ExtKeyUsage, wantEKU)
	}
	lo := before.Truncate(time.Second)
	hi := after.Add(time.Second)
	if leaf.NotBefore.Before(lo.Add(-5*time.Minute)) || leaf.NotBefore.After(hi.Add(-5*time.Minute)) {
		tb.Fatalf("minted leaf NotBefore=%v outside [%v, %v]", leaf.NotBefore, lo.Add(-5*time.Minute), hi.Add(-5*time.Minute))
	}
	if leaf.NotAfter.Before(lo.Add(time.Hour)) || leaf.NotAfter.After(hi.Add(time.Hour)) {
		tb.Fatalf("minted leaf NotAfter=%v outside [%v, %v]", leaf.NotAfter, lo.Add(time.Hour), hi.Add(time.Hour))
	}
	if leaf.Subject.CommonName != "" || len(leaf.DNSNames) != 0 || len(leaf.EmailAddresses) != 0 || len(leaf.IPAddresses) != 0 {
		tb.Fatalf("minted leaf copied CSR fields: cn=%q dns=%v email=%v ips=%v", leaf.Subject.CommonName, leaf.DNSNames, leaf.EmailAddresses, leaf.IPAddresses)
	}
	wantURI := "spiffe://substrate-actor.local/worker-for-actor/" + rlAtespace + "/" + rlActorName
	if len(leaf.URIs) != 1 || leaf.URIs[0].String() != wantURI {
		tb.Fatalf("minted leaf URIs=%v, want [%s]", leaf.URIs, wantURI)
	}
	id, err := substratex509.WorkerForActorIdentityFromCertificate(leaf)
	if err != nil || id == nil {
		tb.Fatalf("WorkerForActorIdentityFromCertificate: id=%v err=%v", id, err)
	}
	wantID := &substratex509.WorkerForActorIdentity{Atespace: rlAtespace, ActorName: rlActorName, ActorUid: wantUID}
	if diff := cmp.Diff(wantID, id); diff != "" {
		tb.Fatalf("WorkerForActorIdentity mismatch (-want +got):\n%s", diff)
	}
}

func (h *rlHarness) checkMintedJWT(tb rlTB, resp *ateapi.MintWorkerActorJwtResponse, wantUID, wantNode string, wantAud []string, lifetimeSec, skewSec int64, before, after time.Time) actoridjwt.WireClaims {
	tb.Helper()
	claims := h.verifyAndDecodeJWT(tb, resp.GetActorJwt())
	if claims.JTI == "" {
		tb.Fatalf("JWT jti is empty")
	}
	if claims.Issuer != testActorJWTIssuer {
		tb.Fatalf("iss = %q, want %q", claims.Issuer, testActorJWTIssuer)
	}
	wantSub := fmt.Sprintf("%s/%s/%s", actoridjwt.KindWorkerForActor.SubjectPrefix(), rlAtespace, rlActorName)
	if claims.Subject != wantSub {
		tb.Fatalf("sub = %q, want %q", claims.Subject, wantSub)
	}
	var aud []string
	if err := json.Unmarshal(claims.Audiences, &aud); err != nil {
		tb.Fatalf("unmarshal aud: %v", err)
	}
	if !slices.Equal(aud, wantAud) {
		tb.Fatalf("aud = %v, want %v", aud, wantAud)
	}
	kind, sub, ok := claims.Substrate()
	if !ok || kind != actoridjwt.KindWorkerForActor {
		tb.Fatalf("JWT kind = %v (ok=%v), want KindWorkerForActor", kind, ok)
	}
	wantClaims := actoridjwt.WireSubstrateClaims{Atespace: rlAtespace, ActorName: rlActorName, ActorUID: wantUID, Node: wantNode}
	if *sub != wantClaims {
		tb.Fatalf("JWT substrate claims = %+v, want %+v", *sub, wantClaims)
	}
	iat, nbf, exp := int64(claims.IssuedAt), int64(claims.NotBefore), int64(claims.Expiration)
	lo, hi := before.Truncate(time.Second).Unix(), after.Truncate(time.Second).Unix()
	if iat < lo || iat > hi {
		tb.Fatalf("iat = %d outside [%d, %d]", iat, lo, hi)
	}
	if exp-iat != lifetimeSec {
		tb.Fatalf("exp - iat = %d, want %d", exp-iat, lifetimeSec)
	}
	if iat-nbf != skewSec {
		tb.Fatalf("iat - nbf = %d, want %d", iat-nbf, skewSec)
	}
	if !time.Unix(exp, 0).Equal(resp.GetExpireTime().AsTime()) {
		tb.Fatalf("expire_time = %v, want unix %d", resp.GetExpireTime().AsTime(), exp)
	}
	return claims
}

func (h *rlHarness) runAuth(tb rlTB, expected string, c rlCallerCtx, roundTripDER bool) (rlAuthResult, *status.Status) {
	tb.Helper()
	ctx := h.buildCallerCtx(tb, c, roundTripDER)
	caller, err := ateletauth.Authenticate(ctx, expected)
	if err != nil {
		st, ok := apierror.FromError(err)
		if !ok {
			tb.Fatalf("Authenticate returned non-apierror: %v", err)
		}
		return rlAuthResult{Code: st.Code().String()}, st
	}
	return rlAuthResult{Code: codes.OK.String(), PodName: caller.PodName, NodeName: caller.NodeName}, status.New(codes.OK, "")
}

func (h *rlHarness) runAcquire(tb rlTB, expected string, ctx context.Context, reqValid bool, lk rlLookup[rlWorkerRecord], write string) (rlWorkerResult, *status.Status) {
	tb.Helper()
	st := newRLMemStore()
	rlSeedWorkerLookup(tb, st, rlWorker1UUID, lk)
	st.updateWorkerErr = h.mapWriteErr(tb, write)
	srv := h.newServer(st, expected, nil, true, true)
	req := &ateapi.AcquireWorkerEpochRequest{Worker: &ateapi.ObjectRef{Name: rlWorker1UUID}}
	if !reqValid {
		req.Worker = nil
	}
	resp, gst := rlInvoke(h, ctx, ateapi.WorkerService_AcquireWorkerEpoch_FullMethodName, req, srv.AcquireWorkerEpoch)
	var after *rlWorkerRecord
	if w, ok := st.workers[rlWorker1UUID]; ok {
		rec := rlReadWorkerRecord(tb, w)
		after = &rec
	}
	if gst.Code() == codes.OK && (after == nil || resp.GetEpoch() != after.IssuedEpoch) {
		tb.Fatalf("AcquireWorkerEpoch resp.Epoch=%d does not match stored %+v", resp.GetEpoch(), after)
	}
	return rlWorkerResult{Code: gst.Code().String(), Wrote: st.workerWrites > 0, Worker: after}, gst
}

func (h *rlHarness) runRegister(tb rlTB, expected string, ctx context.Context, reqValid bool, epoch int64, ips []string, capSym string, lk rlLookup[rlWorkerRecord], write string) (rlWorkerResult, *status.Status) {
	tb.Helper()
	st := newRLMemStore()
	rlSeedWorkerLookup(tb, st, rlWorker1UUID, lk)
	st.updateWorkerErr = h.mapWriteErr(tb, write)
	srv := h.newServer(st, expected, nil, true, true)
	req := &ateapi.RegisterWorkerRequest{
		Worker:   &ateapi.ObjectRef{Name: rlWorker1UUID},
		Epoch:    epoch,
		Ips:      slices.Clone(ips),
		Capacity: rlMapCapacity(tb, capSym),
	}
	if !reqValid {
		req.Worker = nil
	}
	resp, gst := rlInvoke(h, ctx, ateapi.WorkerService_RegisterWorker_FullMethodName, req, srv.RegisterWorker)
	var after *rlWorkerRecord
	if w, ok := st.workers[rlWorker1UUID]; ok {
		rec := rlReadWorkerRecord(tb, w)
		after = &rec
		if gst.Code() == codes.OK && !proto.Equal(resp.GetWorker(), w) {
			tb.Fatalf("RegisterWorker response worker does not match stored worker")
		}
	}
	return rlWorkerResult{Code: gst.Code().String(), Wrote: st.workerWrites > 0, Worker: after}, gst
}

func (h *rlHarness) runSetRuntimes(tb rlTB, expected string, ctx context.Context, reqValid bool, epoch int64, classes []rlSandboxEntry, lk rlLookup[rlWorkerRecord], write string) (rlWorkerResult, *status.Status) {
	tb.Helper()
	st := newRLMemStore()
	rlSeedWorkerLookup(tb, st, rlWorker1UUID, lk)
	st.updateWorkerErr = h.mapWriteErr(tb, write)
	srv := h.newServer(st, expected, nil, true, true)
	pbClasses := make([]*ateapi.WorkerSandboxClass, 0, len(classes))
	for _, e := range classes {
		pbClasses = append(pbClasses, rlMapSandboxEntry(tb, e))
	}
	req := &ateapi.SetWorkerSandboxRuntimesRequest{
		Worker:         &ateapi.ObjectRef{Name: rlWorker1UUID},
		Epoch:          epoch,
		SandboxClasses: pbClasses,
	}
	if !reqValid {
		req.Worker = nil
	}
	resp, gst := rlInvoke(h, ctx, ateapi.WorkerService_SetWorkerSandboxRuntimes_FullMethodName, req, srv.SetWorkerSandboxRuntimes)
	var after *rlWorkerRecord
	if w, ok := st.workers[rlWorker1UUID]; ok {
		rec := rlReadWorkerRecord(tb, w)
		after = &rec
		if gst.Code() == codes.OK && !proto.Equal(resp.GetWorker(), w) {
			tb.Fatalf("SetWorkerSandboxRuntimes response worker does not match stored worker")
		}
	}
	return rlWorkerResult{Code: gst.Code().String(), Wrote: st.workerWrites > 0, Worker: after}, gst
}

func (h *rlHarness) runMintCert(tb rlTB, expected string, ctx context.Context, reqValid bool, reqWorker, reqUID string, lk rlLookup[rlActorRecord], csrValid, signOK bool) (*ateapi.MintWorkerActorCertificateResponse, *status.Status) {
	tb.Helper()
	st := newRLMemStore()
	rlSeedActorLookup(tb, st, lk, nil)
	srv := h.newServer(st, expected, nil, signOK, true)
	csr := h.validCSR
	if !csrValid {
		csr = h.badSigCSR
	}
	req := &ateapi.MintWorkerActorCertificateRequest{
		Actor:                     rlActorObjRef(),
		ActorUid:                  rlMapUID(tb, reqUID),
		Worker:                    &ateapi.ObjectRef{Name: rlMapWorker(tb, reqWorker)},
		CertificateSigningRequest: csr,
	}
	if !reqValid {
		req.Worker = &ateapi.ObjectRef{}
	}
	return rlInvoke(h, ctx, ateapi.WorkerService_MintWorkerActorCertificate_FullMethodName, req, srv.MintWorkerActorCertificate)
}

func (h *rlHarness) runMintJWT(tb rlTB, expected string, ctx context.Context, reqValid bool, reqUID string, lk rlLookup[rlActorRecord], signOK bool) (*ateapi.MintWorkerActorJwtResponse, *status.Status) {
	tb.Helper()
	st := newRLMemStore()
	rlSeedActorLookup(tb, st, lk, nil)
	srv := h.newServer(st, expected, nil, true, signOK)
	req := &ateapi.MintWorkerActorJwtRequest{
		Actor:     rlActorObjRef(),
		ActorUid:  rlMapUID(tb, reqUID),
		Audiences: []string{"snapshot-plugin"},
	}
	if !reqValid {
		req.Audiences = nil
	}
	return rlInvoke(h, ctx, ateapi.WorkerService_MintWorkerActorJwt_FullMethodName, req, srv.MintWorkerActorJwt)
}

func (h *rlHarness) runSuspend(tb rlTB, expected string, ctx context.Context, reqValid bool, reqWorker, reqUID string, wl rlLookup[rlWorkerRecord], al rlLookup[rlActorRecord], ctrl, recheck string) (rlActionResult, *status.Status) {
	tb.Helper()
	st := newRLMemStore()
	wName := rlMapWorker(tb, reqWorker)
	rlSeedWorkerLookup(tb, st, wName, wl)
	rlSeedActorLookup(tb, st, al, nil)
	fc := &fakeControl{}
	switch ctrl {
	case "ok":
		fc.resp = &ateapi.SuspendActorResponse{Actor: &ateapi.Actor{Status: &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_SUSPENDED}}}
	case "failed_precondition":
		fc.err = apierror.FailedPrecondition("actor is not suspendable")
	case "aborted":
		fc.err = apierror.Aborted("Actor %s does not have uid %s", rlActorRef(), rlMapUID(tb, reqUID))
	case "not_found":
		fc.err = apierror.NotFound("Actor %s not found", rlActorRef())
	case "internal":
		fc.err = errors.New("injected suspend error")
	default:
		tb.Fatalf("unknown suspend outcome %q", ctrl)
	}
	switch recheck {
	case "still_hosted":
	case "not_found":
		fc.onSuspend = func() {
			st.mu.Lock()
			defer st.mu.Unlock()
			if a, ok := st.actors[rlActorRef()]; ok {
				other := rlWorker2UUID
				if wName == other {
					other = rlWorker1UUID
				}
				a.Status.WorkerAssignment = &ateapi.WorkerAssignment{
					Worker:   &ateapi.ObjectRef{Name: other},
					NodeName: "node-2",
				}
			}
		}
	default:
		tb.Fatalf("unsupported recheck outcome %q", recheck)
	}
	srv := h.newServer(st, expected, fc, true, true)
	req := &ateapi.RequestActorSuspendRequest{
		Worker:   &ateapi.ObjectRef{Name: wName},
		Actor:    rlActorObjRef(),
		ActorUid: rlMapUID(tb, reqUID),
	}
	if !reqValid {
		req.Worker = nil
	}
	resp, gst := rlInvoke(h, ctx, ateapi.WorkerService_RequestActorSuspend_FullMethodName, req, srv.RequestActorSuspend)
	reached := len(fc.calls) > 0
	if reached {
		if len(fc.calls) != 1 {
			tb.Fatalf("SuspendActor called %d times, want 1", len(fc.calls))
		}
		if !proto.Equal(fc.calls[0].GetActor(), rlActorObjRef()) {
			tb.Fatalf("SuspendActor actor = %v, want %v", fc.calls[0].GetActor(), rlActorObjRef())
		}
		opts := fc.calls[0].GetOptions()
		if opts.GetUid() != rlMapUID(tb, reqUID) || opts.GetVersion() != rlActorVersion {
			tb.Fatalf("SuspendActor options = (uid=%q, ver=%d), want (%q, %d)", opts.GetUid(), opts.GetVersion(), rlMapUID(tb, reqUID), rlActorVersion)
		}
	}
	if gst.Code() == codes.OK && !proto.Equal(resp.GetActor(), fc.resp.GetActor()) {
		tb.Fatalf("RequestActorSuspend response actor = %v, want %v", resp.GetActor(), fc.resp.GetActor())
	}
	return rlActionResult{
		Code:            gst.Code().String(),
		ReachedWorkflow: reached,
		Wrote:           reached && ctrl == "ok" && gst.Code() == codes.OK,
	}, gst
}

func (h *rlHarness) runCrash(tb rlTB, expected string, ctx context.Context, reqValid bool, reqWorker, reqUID string, wl rlLookup[rlWorkerRecord], al rlLookup[rlActorRecord], lease string, ul rlLookup[rlActorRecord], write string) (rlActionResult, *status.Status) {
	tb.Helper()
	st := newRLMemStore()
	wName := rlMapWorker(tb, reqWorker)
	rlSeedWorkerLookup(tb, st, wName, wl)
	rlSeedActorLookup(tb, st, al, nil)
	st.leaseErr = rlMapLeaseErr(tb, lease)
	st.updateActorErr = h.mapWriteErr(tb, write)
	st.onAcquireLease = func() {
		rlSeedActorLookup(tb, st, ul, nil)
	}
	srv := h.newServer(st, expected, nil, true, true)
	req := &ateapi.ReportActorCrashedRequest{
		Worker:        &ateapi.ObjectRef{Name: wName},
		Actor:         rlActorObjRef(),
		ActorUid:      rlMapUID(tb, reqUID),
		Message:       "sandbox exited",
		ActivationUid: rlActivationUID,
	}
	if !reqValid {
		req.Message = ""
	}
	resp, gst := rlInvoke(h, ctx, ateapi.WorkerService_ReportActorCrashed_FullMethodName, req, srv.ReportActorCrashed)
	if st.leaseAttempts > 0 && st.leaseErr == nil && st.leasesClosed != st.leaseAttempts {
		tb.Fatalf("lease leak: attempts=%d closed=%d", st.leaseAttempts, st.leasesClosed)
	}
	if gst.Code() == codes.OK {
		after := st.actors[rlActorRef()]
		if after == nil {
			tb.Fatalf("ReportActorCrashed returned OK with missing stored actor")
		}
		if after.GetMetadata().GetUid() != rlMapUID(tb, reqUID) {
			tb.Fatalf("ReportActorCrashed crashed uid %q, want %q", after.GetMetadata().GetUid(), rlMapUID(tb, reqUID))
		}
		if after.GetStatus().GetState() != ateapi.ActorState_ACTOR_STATE_CRASHED ||
			after.GetStatus().GetWorkerAssignment() != nil ||
			after.GetStatus().GetCrash().GetMessage() != "sandbox exited" {
			tb.Fatalf("ReportActorCrashed post-state = %v, want CRASHED with nil assignment and message %q", after.GetStatus(), "sandbox exited")
		}
		if !proto.Equal(resp.GetActor(), after) {
			tb.Fatalf("ReportActorCrashed response actor does not match stored actor")
		}
	}
	return rlActionResult{
		Code:            gst.Code().String(),
		ReachedWorkflow: st.leaseAttempts > 0,
		Wrote:           st.actorWrites > 0,
	}, gst
}

func (h *rlHarness) runSnapshot(tb rlTB, expected string, ctx context.Context, reqValid bool, reqUID string, al rlLookup[rlActorRecord], lease string, ul rlLookup[rlActorRecord], apply, write string) (rlActionResult, *status.Status) {
	tb.Helper()
	st := newRLMemStore()
	dec, snapState := rlSnapshotFixture(tb, apply)
	rlSeedActorLookup(tb, st, al, dec)
	st.leaseErr = rlMapLeaseErr(tb, lease)
	st.updateActorErr = h.mapWriteErr(tb, write)
	st.onAcquireLease = func() {
		rlSeedActorLookup(tb, st, ul, dec)
	}
	srv := h.newServer(st, expected, nil, true, true)
	req := &ateapi.ReportActorSnapshotStateRequest{
		Actor:    rlActorObjRef(),
		ActorUid: rlMapUID(tb, reqUID),
		State:    snapState,
	}
	if !reqValid {
		req.State = nil
	}
	_, gst := rlInvoke(h, ctx, ateapi.WorkerService_ReportActorSnapshotState_FullMethodName, req, srv.ReportActorSnapshotState)
	if st.leaseAttempts > 0 && st.leaseErr == nil && st.leasesClosed != st.leaseAttempts {
		tb.Fatalf("lease leak: attempts=%d closed=%d", st.leaseAttempts, st.leasesClosed)
	}
	if gst.Code() == codes.OK {
		after := st.actors[rlActorRef()]
		if after == nil || len(after.GetStatus().GetSnapshots()) != 1 {
			tb.Fatalf("ReportActorSnapshotState returned OK with unexpected actor: %v", after)
		}
		if after.GetMetadata().GetUid() != rlMapUID(tb, reqUID) {
			tb.Fatalf("ReportActorSnapshotState updated uid %q, want %q", after.GetMetadata().GetUid(), rlMapUID(tb, reqUID))
		}
		snap := after.GetStatus().GetSnapshots()[0]
		if snap.GetDurableSnapshot().GetState() != ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED ||
			snap.GetFidelity() != ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY ||
			snap.GetLocality() == "" {
			tb.Fatalf("ReportActorSnapshotState post-state snapshot = %v, want COMPLETED/MEMORY with locality preserved", snap)
		}
	}
	return rlActionResult{
		Code:            gst.Code().String(),
		ReachedWorkflow: st.leaseAttempts > 0,
		Wrote:           st.actorWrites > 0,
	}, gst
}

func (h *rlHarness) runDetach(tb rlTB, expected string, state, assignedNode, node string, upTo int32, snaps []rlSnapshotEntry) rlDetachResult {
	tb.Helper()
	st := newRLMemStore()
	var wa *rlWorkerAssignment
	if state == "ACTOR_STATE_RUNNING" {
		wa = &rlWorkerAssignment{Worker: "w1", NodeName: node}
	}
	rec := rlActorRecord{UID: "uid-1", State: state, AssignedNode: assignedNode, WorkerAssignment: wa}
	maxGen := upTo
	repUUID := fmt.Sprintf("snap-%d", upTo)
	repURI := fmt.Sprintf("gs://bucket/actors/a1/snap-%d", upTo)
	for _, s := range snaps {
		if s.Gen > maxGen {
			maxGen = s.Gen
		}
		if s.Gen == upTo {
			repUUID = s.UUID
			repURI = s.URI
		}
	}
	rlSeedActorLookup(tb, st, rlLookup[rlActorRecord]{Kind: "found", Value: &rec}, func(a *ateapi.Actor) {
		a.Status.LastAssignedGeneration = maxGen
		for _, s := range snaps {
			a.Status.Snapshots = append(a.Status.Snapshots, rlBuildSnapshot(s))
		}
	})
	ctx := h.buildCallerCtx(tb, rlValidAteletCaller(expected, node), false)
	srv := h.newServer(st, expected, nil, true, true)
	req := &ateapi.ReportActorSnapshotStateRequest{
		Actor:    rlActorObjRef(),
		ActorUid: rlUID1,
		State:    &ateapi.ActorSnapshotState{LatestDurable: rlBuildSnapshotReport(upTo, repUUID, repURI)},
	}
	_, gst := rlInvoke(h, ctx, ateapi.WorkerService_ReportActorSnapshotState_FullMethodName, req, srv.ReportActorSnapshotState)
	if gst.Code() != codes.OK {
		return rlDetachResult{Code: gst.Code().String()}
	}
	after := st.actors[rlActorRef()]
	out := make([]rlSnapshotEntry, 0, len(after.GetStatus().GetSnapshots()))
	for _, s := range after.GetStatus().GetSnapshots() {
		out = append(out, rlSnapshotEntry{
			Gen:       s.GetGeneration(),
			UUID:      s.GetUuid(),
			URI:       s.GetDurableSnapshot().GetObject().GetSnapshotUri(),
			Locality:  s.GetLocality(),
			Completed: s.GetDurableSnapshot().GetState() == ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED,
		})
	}
	return rlDetachResult{
		Code:         codes.OK.String(),
		AssignedNode: after.GetStatus().GetAssignedNode(),
		Snapshots:    out,
	}
}

func rlValidPodID(node string) rlPodIDRaw {
	return rlPodIDRaw{
		Namespace:          "ate-system",
		ServiceAccountName: "atelet",
		ServiceAccountUID:  "sa-uid-1",
		PodName:            "atelet-" + node,
		PodUID:             "pod-uid-" + node,
		NodeName:           node,
		NodeUID:            "node-uid-" + node,
	}
}

func rlValidAteletCaller(spiffeID, node string) rlCallerCtx {
	pid := rlValidPodID(node)
	return rlCallerCtx{
		Transport: "tls_cert",
		Cert: &rlLeafCert{
			Verified:  true,
			IsCA:      false,
			URIs:      []string{spiffeID},
			PodIDExts: []rlPodIDExt{{Kind: "decoded", Raw: &pid}},
		},
	}
}

func rlCheckNotFoundParity(tb rlTB, seen map[string]string, bucket string, gst *status.Status) {
	tb.Helper()
	if gst.Code() != codes.NotFound {
		return
	}
	if len(gst.Details()) != 0 {
		tb.Fatalf("%s: NotFound carried unexpected details: %v", bucket, gst.Details())
	}
	if prev, ok := seen[bucket]; ok {
		if prev != gst.Message() {
			tb.Fatalf("%s: NotFound message mismatch: got %q, want %q", bucket, gst.Message(), prev)
		}
	} else {
		seen[bucket] = gst.Message()
	}
}

func TestRLLeanWorkerService_Catalog(t *testing.T) {
	g := rlLoadGolden(t)

	if ateapi.WorkerService_ServiceDesc.ServiceName != g.ServiceName {
		t.Fatalf("ServiceName = %q, want %q", ateapi.WorkerService_ServiceDesc.ServiceName, g.ServiceName)
	}
	if len(ateapi.WorkerService_ServiceDesc.Streams) != 0 {
		t.Fatalf("WorkerService has %d streams, want 0", len(ateapi.WorkerService_ServiceDesc.Streams))
	}

	var wantMethods, wantFull []string
	for _, r := range g.AllRPCs {
		wantMethods = append(wantMethods, r.Method)
		wantFull = append(wantFull, r.FullMethod)
		if r.FullMethod != "/"+g.ServiceName+"/"+r.Method {
			t.Errorf("inconsistent full method %q for %q", r.FullMethod, r.Method)
		}
	}
	slices.Sort(wantMethods)
	slices.Sort(wantFull)

	var descMethods []string
	for _, m := range ateapi.WorkerService_ServiceDesc.Methods {
		descMethods = append(descMethods, m.MethodName)
	}
	slices.Sort(descMethods)
	if diff := cmp.Diff(wantMethods, descMethods); diff != "" {
		t.Fatalf("WorkerService_ServiceDesc.Methods mismatch (-want +got):\n%s", diff)
	}

	svcDesc := ateapi.File_api_ateapi_v1_ateapi_proto.Services().ByName("WorkerService")
	if svcDesc == nil {
		t.Fatal("proto descriptor missing WorkerService")
	}
	var protoMethods []string
	for i := range svcDesc.Methods().Len() {
		md := svcDesc.Methods().Get(i)
		if md.IsStreamingClient() || md.IsStreamingServer() {
			t.Fatalf("unexpected streaming method %s", md.Name())
		}
		protoMethods = append(protoMethods, string(md.Name()))
	}
	slices.Sort(protoMethods)
	if diff := cmp.Diff(wantMethods, protoMethods); diff != "" {
		t.Fatalf("proto WorkerService methods mismatch (-want +got):\n%s", diff)
	}

	// Verify authz.UnaryServerInterceptor delegates all 8 RPCs directly to the
	// handler (without requiring a principal or OpenFGA authorizer) and rejects
	// an unregistered method on the same service.
	authzInt := authz.UnaryServerInterceptor(nil, nil)
	for _, fm := range wantFull {
		called := false
		_, err := authzInt(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: fm}, func(context.Context, any) (any, error) {
			called = true
			return nil, nil
		})
		if err != nil || !called {
			t.Fatalf("authz interceptor did not delegate %s: called=%v err=%v", fm, called, err)
		}
	}
	_, err := authzInt(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/" + g.ServiceName + "/DoesNotExist"}, func(context.Context, any) (any, error) {
		t.Fatal("unregistered method reached handler")
		return nil, nil
	})
	if apierror.Code(err) != codes.PermissionDenied {
		t.Fatalf("unregistered method code = %v, want PermissionDenied", apierror.Code(err))
	}

	wantStates := slices.Clone(g.AllActorStates)
	slices.Sort(wantStates)
	var gotStates []string
	for _, name := range ateapi.ActorState_name {
		gotStates = append(gotStates, name)
	}
	slices.Sort(gotStates)
	if diff := cmp.Diff(wantStates, gotStates); diff != "" {
		t.Fatalf("ActorState mismatch (-want +got):\n%s", diff)
	}

	var gotTransfer []string
	for _, st := range resources.TransferStates {
		gotTransfer = append(gotTransfer, st.String())
	}
	if diff := cmp.Diff(g.TransferStates, gotTransfer); diff != "" {
		t.Fatalf("TransferStates mismatch (-want +got):\n%s", diff)
	}

	if got := int64(workerActorJWTLifetime / time.Second); got != g.JWTLifetimeSec {
		t.Fatalf("workerActorJWTLifetime = %ds, want %ds", got, g.JWTLifetimeSec)
	}
	gotKinds := []rlJWTKind{
		{SubjectPfx: actoridjwt.KindUnspecified.SubjectPrefix(), ClaimName: actoridjwt.KindUnspecified.ClaimName()},
		{SubjectPfx: actoridjwt.KindActor.SubjectPrefix(), ClaimName: actoridjwt.KindActor.ClaimName()},
		{SubjectPfx: actoridjwt.KindWorkerForActor.SubjectPrefix(), ClaimName: actoridjwt.KindWorkerForActor.ClaimName()},
	}
	if diff := cmp.Diff(g.JWTKinds, gotKinds); diff != "" {
		t.Fatalf("JWT kinds mismatch (-want +got):\n%s", diff)
	}
}

func TestRLLeanWorkerService_Golden(t *testing.T) {
	g := rlLoadGolden(t)
	h := newRLHarness(t)

	callers := make(map[string]context.Context, len(g.Callers))
	callerNodes := make(map[string]string, len(g.Callers))
	for _, nc := range g.Callers {
		callers[nc.Label] = h.buildCallerCtx(t, nc.Caller, true)
		matched := false
		for _, ac := range g.AuthCases {
			if ac.ExpectedSPIFFEID == g.AteletSPIFFEID && cmp.Equal(ac.Caller, nc.Caller) {
				matched = true
				if ac.Want.Code == "OK" {
					callerNodes[nc.Label] = ac.Want.NodeName
				}
				break
			}
		}
		if !matched {
			t.Fatalf("caller %q has no matching entry in golden auth_cases", nc.Label)
		}
	}
	getCaller := func(label string) context.Context {
		t.Helper()
		ctx, ok := callers[label]
		if !ok {
			t.Fatalf("unknown caller label %q", label)
		}
		return ctx
	}

	var deniedMsg string
	for _, tc := range g.AuthCases {
		got, gst := h.runAuth(t, tc.ExpectedSPIFFEID, tc.Caller, true)
		if diff := cmp.Diff(tc.Want, got); diff != "" {
			t.Fatalf("auth[%s] mismatch (-want +got):\n%s", tc.Label, diff)
		}
		if gst.Code() == codes.PermissionDenied {
			if deniedMsg == "" {
				deniedMsg = gst.Message()
			} else if gst.Message() != deniedMsg {
				t.Fatalf("auth[%s] PermissionDenied message = %q, want uniform %q", tc.Label, gst.Message(), deniedMsg)
			}
		}
	}

	for i, tc := range g.HostingCases {
		got := controlapi.HostingNode(rlBuildActor(t, tc.Actor))
		if got != tc.WantHostingNode {
			t.Fatalf("hosting[%d] (%+v) = %q, want %q", i, tc.Actor, got, tc.WantHostingNode)
		}
	}

	nfMsgs := make(map[string]string)
	conflictErrs := func(write string) []error {
		if write == "conflict" {
			return []error{store.ErrVersionConflict, store.ErrUIDConflict}
		}
		return []error{store.ErrVersionConflict}
	}

	for i, tc := range g.AcquireCases {
		for _, ce := range conflictErrs(tc.Write) {
			h.conflictErr = ce
			got, gst := h.runAcquire(t, g.AteletSPIFFEID, getCaller(tc.Caller), tc.ReqValid, tc.Worker, tc.Write)
			if diff := cmp.Diff(tc.Want, got); diff != "" {
				t.Fatalf("acquire[%d] (conflict=%v) mismatch (-want +got):\n%s (err=%q)", i, ce, diff, gst.Message())
			}
			rlCheckNotFoundParity(t, nfMsgs, "acquire_worker", gst)
		}
	}

	for i, tc := range g.RegisterCases {
		for _, ce := range conflictErrs(tc.Write) {
			h.conflictErr = ce
			got, gst := h.runRegister(t, g.AteletSPIFFEID, getCaller(tc.Caller), tc.ReqValid, tc.Epoch, tc.IPs, tc.Capacity, tc.Worker, tc.Write)
			if diff := cmp.Diff(tc.Want, got); diff != "" {
				t.Fatalf("register[%d] (conflict=%v) mismatch (-want +got):\n%s (err=%q)", i, ce, diff, gst.Message())
			}
			rlCheckNotFoundParity(t, nfMsgs, "register_worker", gst)
		}
	}

	for i, tc := range g.SetRuntimesCases {
		for _, ce := range conflictErrs(tc.Write) {
			h.conflictErr = ce
			got, gst := h.runSetRuntimes(t, g.AteletSPIFFEID, getCaller(tc.Caller), tc.ReqValid, tc.Epoch, tc.Classes, tc.Worker, tc.Write)
			if diff := cmp.Diff(tc.Want, got); diff != "" {
				t.Fatalf("set_runtimes[%d] (conflict=%v) mismatch (-want +got):\n%s (err=%q)", i, ce, diff, gst.Message())
			}
			rlCheckNotFoundParity(t, nfMsgs, "set_runtimes_worker", gst)
		}
	}
	h.conflictErr = store.ErrVersionConflict

	for i, tc := range g.MintCertCases {
		before := time.Now()
		resp, gst := h.runMintCert(t, g.AteletSPIFFEID, getCaller(tc.Caller), tc.ReqValid, tc.ReqWorker, tc.ReqActorUID, tc.Actor, tc.CSRValid, tc.SignOK)
		after := time.Now()
		if gst.Code().String() != tc.WantCode {
			t.Fatalf("mint_cert[%d] code = %s, want %s (err=%q)", i, gst.Code(), tc.WantCode, gst.Message())
		}
		rlCheckNotFoundParity(t, nfMsgs, "mint_cert_actor", gst)
		if gst.Code() == codes.OK {
			h.checkMintedCert(t, resp, rlMapUID(t, tc.ReqActorUID), before, after)
		}
	}

	// Also verify malformed CSR DER (distinct from corrupted signature) is rejected.
	{
		st := newRLMemStore()
		runA := rlActorRecord{UID: "uid-1", State: "ACTOR_STATE_RUNNING", AssignedNode: "node-1", WorkerAssignment: &rlWorkerAssignment{Worker: "w1", NodeName: "node-1"}}
		rlSeedActorLookup(t, st, rlLookup[rlActorRecord]{Kind: "found", Value: &runA}, nil)
		srv := h.newServer(st, g.AteletSPIFFEID, nil, true, true)
		_, gst := rlInvoke(h, getCaller("atelet_n1"), ateapi.WorkerService_MintWorkerActorCertificate_FullMethodName, &ateapi.MintWorkerActorCertificateRequest{
			Actor:                     rlActorObjRef(),
			ActorUid:                  rlUID1,
			Worker:                    &ateapi.ObjectRef{Name: rlWorker1UUID},
			CertificateSigningRequest: []byte("not-der"),
		}, srv.MintWorkerActorCertificate)
		if gst.Code() != codes.InvalidArgument {
			t.Fatalf("malformed CSR code = %s, want InvalidArgument", gst.Code())
		}
	}

	seenJTIs := make(map[string]bool)
	for i, tc := range g.MintJWTCases {
		before := time.Now()
		resp, gst := h.runMintJWT(t, g.AteletSPIFFEID, getCaller(tc.Caller), tc.ReqValid, tc.ReqActorUID, tc.Actor, tc.SignOK)
		after := time.Now()
		if gst.Code().String() != tc.WantCode {
			t.Fatalf("mint_jwt[%d] code = %s, want %s (err=%q)", i, gst.Code(), tc.WantCode, gst.Message())
		}
		rlCheckNotFoundParity(t, nfMsgs, "mint_jwt_actor", gst)
		if gst.Code() == codes.OK {
			claims := h.checkMintedJWT(t, resp, rlMapUID(t, tc.ReqActorUID), callerNodes[tc.Caller], []string{"snapshot-plugin"}, g.JWTLifetimeSec, g.JWTClockSkewSec, before, after)
			if seenJTIs[claims.JTI] {
				t.Fatalf("mint_jwt[%d] reused jti %q", i, claims.JTI)
			}
			seenJTIs[claims.JTI] = true
		}
	}

	for i, tc := range g.SuspendCases {
		got, gst := h.runSuspend(t, g.AteletSPIFFEID, getCaller(tc.Caller), tc.ReqValid, tc.ReqWorker, tc.ReqActorUID, tc.Worker, tc.Actor, tc.Control, tc.Recheck)
		if diff := cmp.Diff(tc.Want, got); diff != "" {
			t.Fatalf("suspend[%d] mismatch (-want +got):\n%s (err=%q)", i, diff, gst.Message())
		}
		if tc.Worker.Kind == "found" && tc.Worker.Value.NodeName == callerNodes[tc.Caller] {
			rlCheckNotFoundParity(t, nfMsgs, "suspend_actor", gst)
		} else {
			rlCheckNotFoundParity(t, nfMsgs, "suspend_worker", gst)
		}
	}

	for i, tc := range g.CrashCases {
		for _, ce := range conflictErrs(tc.Write) {
			h.conflictErr = ce
			got, gst := h.runCrash(t, g.AteletSPIFFEID, getCaller(tc.Caller), tc.ReqValid, tc.ReqWorker, tc.ReqActorUID, tc.Worker, tc.Actor, tc.Lease, tc.UnderLeaseActor, tc.Write)
			if diff := cmp.Diff(tc.Want, got); diff != "" {
				t.Fatalf("crash[%d] (conflict=%v) mismatch (-want +got):\n%s (err=%q)", i, ce, diff, gst.Message())
			}
			if tc.Write != "not_found" {
				if tc.Worker.Kind == "found" && tc.Worker.Value.NodeName == callerNodes[tc.Caller] {
					rlCheckNotFoundParity(t, nfMsgs, "crash_actor", gst)
				} else {
					rlCheckNotFoundParity(t, nfMsgs, "crash_worker", gst)
				}
			}
		}
	}

	for i, tc := range g.SnapshotCases {
		for _, ce := range conflictErrs(tc.Write) {
			h.conflictErr = ce
			got, gst := h.runSnapshot(t, g.AteletSPIFFEID, getCaller(tc.Caller), tc.ReqValid, tc.ReqActorUID, tc.Actor, tc.Lease, tc.UnderLeaseActor, tc.Apply, tc.Write)
			if diff := cmp.Diff(tc.Want, got); diff != "" {
				t.Fatalf("snapshot[%d] (conflict=%v) mismatch (-want +got):\n%s (err=%q)", i, ce, diff, gst.Message())
			}
			if tc.Write != "not_found" {
				rlCheckNotFoundParity(t, nfMsgs, "snapshot_actor", gst)
			}
		}
	}
	h.conflictErr = store.ErrVersionConflict

	for _, tc := range g.DetachCases {
		got := h.runDetach(t, g.AteletSPIFFEID, tc.State, tc.AssignedNode, tc.Node, tc.UpTo, tc.Snapshots)
		if diff := cmp.Diff(tc.Want, got); diff != "" {
			t.Fatalf("detach[%s] mismatch (-want +got):\n%s", tc.Label, diff)
		}
	}

	for _, tr := range g.WorkerTraces {
		cur := tr.Initial
		for i, step := range tr.Steps {
			lk := rlLookup[rlWorkerRecord]{Kind: "found", Value: &cur}
			ctx := getCaller(step.Op.Caller)
			var got rlWorkerResult
			var gst *status.Status
			switch step.Op.Kind {
			case "acquire":
				got, gst = h.runAcquire(t, g.AteletSPIFFEID, ctx, step.Op.ReqValid, lk, step.Op.Write)
			case "register":
				got, gst = h.runRegister(t, g.AteletSPIFFEID, ctx, step.Op.ReqValid, step.Op.Epoch, step.Op.IPs, step.Op.Capacity, lk, step.Op.Write)
			case "set_runtimes":
				got, gst = h.runSetRuntimes(t, g.AteletSPIFFEID, ctx, step.Op.ReqValid, step.Op.Epoch, step.Op.Classes, lk, step.Op.Write)
			default:
				t.Fatalf("trace[%s] step %d: unknown op %q", tr.Label, i, step.Op.Kind)
			}
			want := rlWorkerResult{Code: step.WantCode, Wrote: step.WantWrote, Worker: &step.WantWorker}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Fatalf("trace[%s] step %d (%s) mismatch (-want +got):\n%s (err=%q)", tr.Label, i, step.Op.Kind, diff, gst.Message())
			}
			cur = *got.Worker
		}
	}
}

func TestRLLeanWorkerService_ModeledHelpers(t *testing.T) {
	h := newRLHarness(t)
	const spiffeID = "spiffe://cluster.local/ns/ate-system/sa/atelet"
	ctx := h.buildCallerCtx(t, rlValidAteletCaller(spiffeID, "node-1"), true)

	t.Run("sort_attributes", func(t *testing.T) {
		st := newRLMemStore()
		st.workers[rlWorker1UUID] = rlBuildWorker(t, rlWorker1UUID, rlWorkerRecord{
			NodeName: "node-1", IssuedEpoch: 1, RegisteredEpoch: 1, IPs: []string{"10.0.0.1"}, Capacity: "cap-1",
		})
		srv := h.newServer(st, spiffeID, nil, true, true)
		compatWith := func(keys ...string) *ateapi.VersionedSandboxCompat {
			c := &ateapi.VersionedSandboxCompat{SchemaVersion: "v1"}
			for _, k := range keys {
				c.Attributes = append(c.Attributes, &ateapi.AttributeEntry{Key: k, Value: "v"})
			}
			return c
		}
		send := func(def, rest *ateapi.VersionedSandboxCompat) *ateapi.Worker {
			t.Helper()
			resp, gst := rlInvoke(h, ctx, ateapi.WorkerService_SetWorkerSandboxRuntimes_FullMethodName, &ateapi.SetWorkerSandboxRuntimesRequest{
				Worker:         &ateapi.ObjectRef{Name: rlWorker1UUID},
				Epoch:          1,
				SandboxClasses: []*ateapi.WorkerSandboxClass{testClass("gvisor", def, rest)},
			}, srv.SetWorkerSandboxRuntimes)
			if gst.Code() != codes.OK {
				t.Fatalf("SetWorkerSandboxRuntimes code = %s (%q), want OK", gst.Code(), gst.Message())
			}
			return resp.GetWorker()
		}
		first := send(compatWith("cpu_features", "architecture"), compatWith("sandbox_bundle_hash", "architecture"))
		want := []*ateapi.WorkerSandboxClass{testClass("gvisor", compatWith("architecture", "cpu_features"), compatWith("architecture", "sandbox_bundle_hash"))}
		if diff := cmp.Diff(want, first.GetStatus().GetSandboxClasses(), protocmp.Transform()); diff != "" {
			t.Fatalf("attributes not sorted (-want +got):\n%s", diff)
		}
		if st.workerWrites != 1 {
			t.Fatalf("workerWrites = %d, want 1", st.workerWrites)
		}
		_ = send(compatWith("architecture", "cpu_features"), compatWith("architecture", "sandbox_bundle_hash"))
		if st.workerWrites != 1 {
			t.Fatalf("workerWrites after sorted repeat = %d, want 1", st.workerWrites)
		}
	})

	t.Run("normalize_capabilities", func(t *testing.T) {
		st := newRLMemStore()
		st.workers[rlWorker1UUID] = rlBuildWorker(t, rlWorker1UUID, rlWorkerRecord{
			NodeName: "node-1", IssuedEpoch: 1, RegisteredEpoch: 1, IPs: []string{"10.0.0.1"}, Capacity: "cap-1",
		})
		srv := h.newServer(st, spiffeID, nil, true, true)
		send := func(caps *ateapi.WorkerCapabilities) *ateapi.Worker {
			t.Helper()
			cls := testClass("gvisor", testCompat("amd64"))
			cls.DeclaredCapabilities = caps
			resp, gst := rlInvoke(h, ctx, ateapi.WorkerService_SetWorkerSandboxRuntimes_FullMethodName, &ateapi.SetWorkerSandboxRuntimesRequest{
				Worker:         &ateapi.ObjectRef{Name: rlWorker1UUID},
				Epoch:          1,
				SandboxClasses: []*ateapi.WorkerSandboxClass{cls},
			}, srv.SetWorkerSandboxRuntimes)
			if gst.Code() != codes.OK {
				t.Fatalf("SetWorkerSandboxRuntimes code = %s (%q), want OK", gst.Code(), gst.Message())
			}
			return resp.GetWorker()
		}
		first := send(&ateapi.WorkerCapabilities{Supported: []string{"cap-b-v1", "cap-a-v1"}})
		if got := first.GetStatus().GetSandboxClasses()[0].GetDeclaredCapabilities().GetSupported(); !slices.Equal(got, []string{"cap-a-v1", "cap-b-v1"}) {
			t.Fatalf("capabilities = %v, want [cap-a-v1 cap-b-v1]", got)
		}
		_ = send(&ateapi.WorkerCapabilities{Supported: []string{"cap-a-v1", "cap-b-v1"}})
		if st.workerWrites != 1 {
			t.Fatalf("workerWrites after sorted repeat = %d, want 1", st.workerWrites)
		}
		cleared := send(&ateapi.WorkerCapabilities{})
		if got := cleared.GetStatus().GetSandboxClasses()[0].GetDeclaredCapabilities(); got != nil {
			t.Fatalf("empty capabilities = %v, want nil", got)
		}
		_ = send(nil)
		if st.workerWrites != 2 {
			t.Fatalf("workerWrites after nil repeat = %d, want 2", st.workerWrites)
		}
	})

	t.Run("uploading_prevents_detach", func(t *testing.T) {
		st := newRLMemStore()
		rec := rlActorRecord{UID: "uid-1", State: "ACTOR_STATE_SUSPENDED", AssignedNode: "node-1"}
		const uri = "gs://bucket/actors/a1/snap-1"
		rlSeedActorLookup(t, st, rlLookup[rlActorRecord]{Kind: "found", Value: &rec}, func(a *ateapi.Actor) {
			a.Status.LastAssignedGeneration = 1
			a.Status.Snapshots = []*ateapi.Snapshot{rlBuildSnapshot(rlSnapshotEntry{
				Gen: 1, UUID: "snap-1", URI: uri, Locality: "node-1", Completed: true,
			})}
		})
		srv := h.newServer(st, spiffeID, nil, true, true)
		rep := rlBuildSnapshotReport(1, "snap-1", uri)
		_, gst := rlInvoke(h, ctx, ateapi.WorkerService_ReportActorSnapshotState_FullMethodName, &ateapi.ReportActorSnapshotStateRequest{
			Actor:    rlActorObjRef(),
			ActorUid: rlUID1,
			State:    &ateapi.ActorSnapshotState{Uploading: rep, LatestDurable: proto.CloneOf(rep)},
		}, srv.ReportActorSnapshotState)
		if gst.Code() != codes.OK || st.actorWrites != 0 {
			t.Fatalf("code=%s writes=%d, want OK/0 (err=%q)", gst.Code(), st.actorWrites, gst.Message())
		}
		after := st.actors[rlActorRef()]
		if after.GetStatus().GetAssignedNode() != "node-1" || after.GetStatus().GetSnapshots()[0].GetLocality() != "node-1" {
			t.Fatalf("report with Uploading set detached actor: %v", after.GetStatus())
		}
	})

	t.Run("crashed_empty_locality_ignored", func(t *testing.T) {
		st := newRLMemStore()
		rec := rlActorRecord{UID: "uid-1", State: "ACTOR_STATE_CRASHED", AssignedNode: "node-1"}
		const uri = "gs://bucket/actors/a1/snap-1"
		rlSeedActorLookup(t, st, rlLookup[rlActorRecord]{Kind: "found", Value: &rec}, func(a *ateapi.Actor) {
			a.Status.LastAssignedGeneration = 1
			a.Status.Snapshots = []*ateapi.Snapshot{rlBuildSnapshot(rlSnapshotEntry{
				Gen: 1, UUID: "snap-1", URI: uri, Locality: "", Completed: false,
			})}
		})
		srv := h.newServer(st, spiffeID, nil, true, true)
		rep := rlBuildSnapshotReport(1, "snap-1", uri)
		_, gst := rlInvoke(h, ctx, ateapi.WorkerService_ReportActorSnapshotState_FullMethodName, &ateapi.ReportActorSnapshotStateRequest{
			Actor:    rlActorObjRef(),
			ActorUid: rlUID1,
			State:    &ateapi.ActorSnapshotState{LatestLocal: rep, LatestDurable: proto.CloneOf(rep)},
		}, srv.ReportActorSnapshotState)
		if gst.Code() != codes.OK || st.actorWrites != 0 {
			t.Fatalf("code=%s writes=%d, want OK/0 (err=%q)", gst.Code(), st.actorWrites, gst.Message())
		}
		snap := st.actors[rlActorRef()].GetStatus().GetSnapshots()[0]
		if snap.GetDurableSnapshot().GetState() != ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_PENDING || snap.GetLocality() != "" {
			t.Fatalf("crashed snapshot with empty locality changed: %v", snap)
		}
	})
}

// --- rapid generators, invariants, and live trace_check oracle ---

var (
	rlAllStateNames = []string{
		"ACTOR_STATE_UNSPECIFIED",
		"ACTOR_STATE_RESUMING",
		"ACTOR_STATE_RUNNING",
		"ACTOR_STATE_SUSPENDING",
		"ACTOR_STATE_SUSPENDED",
		"ACTOR_STATE_CRASHED",
		"ACTOR_STATE_DELETING",
		"ACTOR_STATE_REVERTING",
	}
	rlNodes      = []string{"node-1", "node-2", "node-3"}
	rlOptNodes   = []string{"node-1", "node-2", "node-3", ""}
	rlWorkers    = []string{"w1", "w2", "w3"}
	rlUIDs       = []string{"uid-1", "uid-2", "uid-3"}
	rlCaps       = []string{"cap-1", "cap-2", "cap-3"}
	rlWrites     = []string{"ok", "ok", "ok", "conflict", "not_found", "err"}
	rlIPSets     = [][]string{{"10.0.0.1"}, {"10.0.0.2"}, {"10.0.0.1", "fd00::1"}, {}}
	rlClassNames = []string{"gvisor", "microvm"}
	rlPayloads   = []string{"v1", "v2", "v3"}
)

func rlOther(pool []string, cur string) string {
	for _, v := range pool {
		if v != cur {
			return v
		}
	}
	return cur
}

func rlDrawReqValid(rt *rapid.T, label, cNode string) bool {
	if cNode == "" {
		return true
	}
	return rapid.SampledFrom([]bool{true, true, true, true, true, false}).Draw(rt, label)
}

func rlDrawConflictErr(rt *rapid.T, label string) error {
	if rapid.Bool().Draw(rt, label) {
		return store.ErrUIDConflict
	}
	return store.ErrVersionConflict
}

func rlSpecHostingNode(a rlActorRecord) string {
	switch a.State {
	case "ACTOR_STATE_SUSPENDED":
		return a.AssignedNode
	case "ACTOR_STATE_RESUMING", "ACTOR_STATE_RUNNING", "ACTOR_STATE_SUSPENDING":
		if a.WorkerAssignment != nil {
			return a.WorkerAssignment.NodeName
		}
	}
	return ""
}

func rlActorHostedBy(a rlActorRecord, worker, uid string) bool {
	return a.UID == uid && a.WorkerAssignment != nil && a.WorkerAssignment.Worker == worker
}

func rlIsStableSnapshotState(state string) bool {
	return state == "ACTOR_STATE_SUSPENDED" || state == "ACTOR_STATE_RUNNING" || state == "ACTOR_STATE_CRASHED"
}

func rlIsAuthDeniedCode(code string) bool {
	return code == "Unauthenticated" || code == "PermissionDenied"
}

func rlDrawCaller(rt *rapid.T, label, expected string) (rlCallerCtx, string) {
	const other = "spiffe://cluster.local/ns/ate-system/sa/other"
	jwt := rapid.SampledFrom([]string{"", expected, other}).Draw(rt, label+"_jwt")
	kind := rapid.SampledFrom([]int{5, 5, 5, 5, 5, 5, 5, 0, 1, 2, 3, 4}).Draw(rt, label+"_kind")
	switch kind {
	case 0:
		return rlCallerCtx{Transport: "no_peer", BearerJWT: jwt}, ""
	case 1:
		return rlCallerCtx{Transport: "non_tls", BearerJWT: jwt}, ""
	case 2:
		return rlCallerCtx{Transport: "tls_no_cert", BearerJWT: jwt}, ""
	case 3:
		pid := rlValidPodID(rapid.SampledFrom(rlNodes).Draw(rt, label+"_node"))
		uriChoices := [][]string{
			{},
			{other},
			{expected + "-extra"},
			{"spiffe://other.local/ns/ate-system/sa/atelet"},
			{"spiffe://CLUSTER.LOCAL/ns/ate-system/sa/atelet"},
		}
		uris := slices.Clone(rapid.SampledFrom(uriChoices).Draw(rt, label+"_uris"))
		return rlCallerCtx{
			Transport: "tls_cert",
			BearerJWT: jwt,
			Cert:      &rlLeafCert{Verified: true, IsCA: false, URIs: uris, PodIDExts: []rlPodIDExt{{Kind: "decoded", Raw: &pid}}},
		}, ""
	case 4:
		pid := rlValidPodID(rapid.SampledFrom(rlNodes).Draw(rt, label+"_node"))
		var exts []rlPodIDExt
		switch rapid.IntRange(0, 9).Draw(rt, label+"_badext") {
		case 0:
			exts = []rlPodIDExt{}
		case 1:
			exts = []rlPodIDExt{{Kind: "malformed"}}
		case 2:
			pid.Namespace = ""
			exts = []rlPodIDExt{{Kind: "decoded", Raw: &pid}}
		case 3:
			pid.ServiceAccountName = ""
			exts = []rlPodIDExt{{Kind: "decoded", Raw: &pid}}
		case 4:
			pid.ServiceAccountUID = ""
			exts = []rlPodIDExt{{Kind: "decoded", Raw: &pid}}
		case 5:
			pid.PodName = ""
			exts = []rlPodIDExt{{Kind: "decoded", Raw: &pid}}
		case 6:
			pid.PodUID = ""
			exts = []rlPodIDExt{{Kind: "decoded", Raw: &pid}}
		case 7:
			pid.NodeName = ""
			exts = []rlPodIDExt{{Kind: "decoded", Raw: &pid}}
		case 8:
			pid.NodeUID = ""
			exts = []rlPodIDExt{{Kind: "decoded", Raw: &pid}}
		default:
			pid2 := rlValidPodID("node-2")
			exts = []rlPodIDExt{{Kind: "decoded", Raw: &pid}, {Kind: "decoded", Raw: &pid2}}
		}
		return rlCallerCtx{
			Transport: "tls_cert",
			BearerJWT: jwt,
			Cert:      &rlLeafCert{Verified: true, IsCA: false, URIs: []string{expected}, PodIDExts: exts},
		}, ""
	default:
		node := rapid.SampledFrom(rlNodes).Draw(rt, label+"_node")
		c := rlValidAteletCaller(expected, node)
		c.BearerJWT = jwt
		return c, node
	}
}

func rlDrawSandboxEntry(rt *rapid.T, label string) rlSandboxEntry {
	return rlSandboxEntry{
		SandboxClass: rapid.SampledFrom(rlClassNames).Draw(rt, label+"_cls"),
		Payload:      rapid.SampledFrom(rlPayloads).Draw(rt, label+"_pl"),
	}
}

func rlDrawWorker(rt *rapid.T, label string) rlWorkerRecord {
	issued := rapid.Int64Range(0, 4).Draw(rt, label+"_issued")
	reg := rapid.Int64Range(0, issued).Draw(rt, label+"_reg")
	ips := []string{}
	capSym := ""
	cls := []rlSandboxEntry{}
	if reg > 0 {
		ips = slices.Clone(rapid.SampledFrom(rlIPSets[:3]).Draw(rt, label+"_ips"))
		capSym = rapid.SampledFrom(rlCaps).Draw(rt, label+"_cap")
		if rapid.Bool().Draw(rt, label+"_has_cls") {
			cls = []rlSandboxEntry{rlDrawSandboxEntry(rt, label+"_sc")}
		}
	}
	return rlWorkerRecord{
		NodeName:        rapid.SampledFrom(rlOptNodes).Draw(rt, label+"_node"),
		IssuedEpoch:     issued,
		RegisteredEpoch: reg,
		IPs:             ips,
		Capacity:        capSym,
		SandboxClasses:  cls,
	}
}

func rlDrawWorkerLookup(rt *rapid.T, label string) rlLookup[rlWorkerRecord] {
	switch rapid.IntRange(0, 5).Draw(rt, label+"_lk") {
	case 4:
		return rlLookup[rlWorkerRecord]{Kind: "not_found"}
	case 5:
		return rlLookup[rlWorkerRecord]{Kind: "err"}
	default:
		w := rlDrawWorker(rt, label)
		return rlLookup[rlWorkerRecord]{Kind: "found", Value: &w}
	}
}

func rlDrawActor(rt *rapid.T, label string) rlActorRecord {
	st := rapid.SampledFrom(rlAllStateNames).Draw(rt, label+"_state")
	an := rapid.SampledFrom(rlOptNodes).Draw(rt, label+"_an")
	var wa *rlWorkerAssignment
	if st != "ACTOR_STATE_SUSPENDED" && rapid.Bool().Draw(rt, label+"_has_wa") {
		wa = &rlWorkerAssignment{
			Worker:   rapid.SampledFrom([]string{"w1", "w2", "w3", ""}).Draw(rt, label+"_waw"),
			NodeName: rapid.SampledFrom(rlOptNodes).Draw(rt, label+"_wan"),
		}
	}
	return rlActorRecord{
		UID:              rapid.SampledFrom(rlUIDs).Draw(rt, label+"_uid"),
		State:            st,
		AssignedNode:     an,
		WorkerAssignment: wa,
	}
}

func rlDrawActorLookup(rt *rapid.T, label string) rlLookup[rlActorRecord] {
	switch rapid.IntRange(0, 5).Draw(rt, label+"_lk") {
	case 4:
		return rlLookup[rlActorRecord]{Kind: "not_found"}
	case 5:
		return rlLookup[rlActorRecord]{Kind: "err"}
	default:
		a := rlDrawActor(rt, label)
		return rlLookup[rlActorRecord]{Kind: "found", Value: &a}
	}
}

type rlOraclePair struct {
	op    string
	query []byte
	check func(respLine []byte) error
}

func rlMustMarshal(tb rlTB, v any) []byte {
	tb.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		tb.Fatalf("marshal JSON: %v", err)
	}
	return b
}

func rlRecordedClass(w rlWorkerRecord) string {
	if len(w.SandboxClasses) == 0 {
		return ""
	}
	return w.SandboxClasses[0].SandboxClass
}

func rlRunRapidBatch(t *testing.T, h *rlHarness, collect bool) (int, []rlOraclePair, []rlOraclePair) {
	t.Helper()
	const expected = "spiffe://cluster.local/ns/ate-system/sa/atelet"
	reach := make(map[string]int)
	iters := 0
	var stateless []rlOraclePair
	var traces []rlOraclePair
	add := func(rt *rapid.T, op string, q map[string]any, check func([]byte) error) {
		if !collect {
			return
		}
		stateless = append(stateless, rlOraclePair{op: op, query: rlMustMarshal(rt, q), check: check})
	}
	defer func() { h.conflictErr = store.ErrVersionConflict }()

	rapid.Check(t, func(rt *rapid.T) {
		iters++
		// 1. auth
		{
			c, wantNode := rlDrawCaller(rt, "auth_c", expected)
			exp := expected
			if rapid.IntRange(0, 7).Draw(rt, "auth_unconf") == 7 {
				exp = ""
				wantNode = ""
			}
			got, _ := h.runAuth(rt, exp, c, false)
			reach["auth:"+got.Code]++
			if wantNode == "" && !rlIsAuthDeniedCode(got.Code) {
				rt.Fatalf("auth got %+v for denied caller %+v (exp=%q)", got, c, exp)
			}
			if wantNode != "" && (got.Code != "OK" || got.NodeName != wantNode) {
				rt.Fatalf("auth got %+v, want OK on %q", got, wantNode)
			}
			add(rt, "auth", map[string]any{"op": "auth", "expected_spiffe_id": exp, "caller": c}, func(line []byte) error {
				var want rlAuthResult
				if err := rlDecodeStrictErr(line, &want); err != nil {
					return err
				}
				if diff := cmp.Diff(want, got); diff != "" {
					return fmt.Errorf("auth mismatch (-lean +go):\n%s", diff)
				}
				return nil
			})
		}

		// 2. hosting
		{
			a := rlDrawActor(rt, "host_a")
			if a.State == "ACTOR_STATE_SUSPENDED" && rapid.Bool().Draw(rt, "host_susp_wa") {
				a.WorkerAssignment = &rlWorkerAssignment{
					Worker:   rapid.SampledFrom([]string{"w1", "w2", "w3", ""}).Draw(rt, "host_waw"),
					NodeName: rapid.SampledFrom(rlOptNodes).Draw(rt, "host_wan"),
				}
			}
			got := controlapi.HostingNode(rlBuildActor(rt, a))
			if want := rlSpecHostingNode(a); got != want {
				rt.Fatalf("HostingNode(%+v) = %q, want %q", a, got, want)
			}
			if got == "" {
				reach["hosting:none"]++
			} else {
				reach["hosting:some"]++
			}
			add(rt, "hosting", map[string]any{"op": "hosting", "actor": a}, func(line []byte) error {
				var want struct {
					HostingNode string `json:"hosting_node"`
				}
				if err := rlDecodeStrictErr(line, &want); err != nil {
					return err
				}
				if got != want.HostingNode {
					return fmt.Errorf("hosting got %q, lean %q", got, want.HostingNode)
				}
				return nil
			})
		}

		// 3. acquire_worker_epoch
		{
			c, cNode := rlDrawCaller(rt, "acq_c", expected)
			ctx := h.buildCallerCtx(rt, c, false)
			rv := rlDrawReqValid(rt, "acq_rv", cNode)
			wl := rlDrawWorkerLookup(rt, "acq_w")
			if cNode != "" && rapid.SampledFrom([]bool{true, false}).Draw(rt, "acq_bias") {
				w := rlDrawWorker(rt, "acq_bw")
				w.NodeName = cNode
				wl = rlLookup[rlWorkerRecord]{Kind: "found", Value: &w}
			}
			wr := rapid.SampledFrom(rlWrites).Draw(rt, "acq_wr")
			h.conflictErr = rlDrawConflictErr(rt, "acq_ce")
			got, gst := h.runAcquire(rt, expected, ctx, rv, wl, wr)
			reach["acquire:"+got.Code]++
			if cNode == "" && (!rlIsAuthDeniedCode(got.Code) || got.Wrote) {
				rt.Fatalf("acquire unexpected result for denied caller: %+v", got)
			}
			if cNode != "" && wl.Kind == "found" {
				if wl.Value.NodeName != cNode {
					miss, missSt := h.runAcquire(rt, expected, ctx, rv, rlLookup[rlWorkerRecord]{Kind: "not_found"}, wr)
					if got.Code != miss.Code || gst.Message() != missSt.Message() || got.Wrote {
						rt.Fatalf("acquire leaked foreign worker: got=%v/%q miss=%v/%q wrote=%v", got.Code, gst.Message(), miss.Code, missSt.Message(), got.Wrote)
					}
				} else if rv {
					if wr == "ok" && (got.Code != "OK" || !got.Wrote || got.Worker.IssuedEpoch != wl.Value.IssuedEpoch+1) {
						rt.Fatalf("acquire expected OK/write, got %+v (%q)", got, gst.Message())
					}
					if wr == "conflict" && (got.Code != "Aborted" || got.Wrote) {
						rt.Fatalf("acquire expected Aborted on %v, got %+v (%q)", h.conflictErr, got, gst.Message())
					}
				}
			}
			add(rt, "acquire_worker_epoch", map[string]any{
				"op": "acquire_worker_epoch", "expected_spiffe_id": expected, "caller": c,
				"req_valid": rv, "worker": wl, "write": wr,
			}, func(line []byte) error {
				var want rlWorkerResult
				if err := rlDecodeStrictErr(line, &want); err != nil {
					return err
				}
				if diff := cmp.Diff(want, got); diff != "" {
					return fmt.Errorf("acquire mismatch (-lean +go):\n%s", diff)
				}
				return nil
			})
		}

		// 4. register_worker
		{
			c, cNode := rlDrawCaller(rt, "reg_c", expected)
			ctx := h.buildCallerCtx(rt, c, false)
			rv := rlDrawReqValid(rt, "reg_rv", cNode)
			ep := rapid.Int64Range(0, 5).Draw(rt, "reg_ep")
			ips := slices.Clone(rapid.SampledFrom(rlIPSets).Draw(rt, "reg_ips"))
			capSym := rapid.SampledFrom(rlCaps).Draw(rt, "reg_cap")
			wl := rlDrawWorkerLookup(rt, "reg_w")
			if cNode != "" && rapid.SampledFrom([]bool{true, false}).Draw(rt, "reg_bias") {
				w := rlDrawWorker(rt, "reg_bw")
				w.NodeName = cNode
				if w.IssuedEpoch == 0 {
					w.IssuedEpoch = 2
				}
				wl = rlLookup[rlWorkerRecord]{Kind: "found", Value: &w}
				ep = rapid.SampledFrom([]int64{w.IssuedEpoch, max(1, w.RegisteredEpoch), w.IssuedEpoch + 1}).Draw(rt, "reg_bep")
				if len(ips) == 0 {
					ips = []string{"10.0.0.1"}
				}
			}
			wr := rapid.SampledFrom(rlWrites).Draw(rt, "reg_wr")
			h.conflictErr = rlDrawConflictErr(rt, "reg_ce")
			got, gst := h.runRegister(rt, expected, ctx, rv, ep, ips, capSym, wl, wr)
			reach["register:"+got.Code]++
			if cNode == "" && (!rlIsAuthDeniedCode(got.Code) || got.Wrote) {
				rt.Fatalf("register unexpected result for denied caller: %+v", got)
			}
			if cNode != "" && wl.Kind == "found" {
				w := *wl.Value
				if w.NodeName != cNode {
					miss, missSt := h.runRegister(rt, expected, ctx, rv, ep, ips, capSym, rlLookup[rlWorkerRecord]{Kind: "not_found"}, wr)
					if got.Code != miss.Code || gst.Message() != missSt.Message() || got.Wrote {
						rt.Fatalf("register leaked foreign worker: got=%v/%q miss=%v/%q wrote=%v", got.Code, gst.Message(), miss.Code, missSt.Message(), got.Wrote)
					}
				} else if rv && ep > 0 && len(ips) > 0 {
					if ep > w.RegisteredEpoch && ep <= w.IssuedEpoch {
						if wr == "ok" && (got.Code != "OK" || !got.Wrote) {
							rt.Fatalf("register expected OK/write, got %+v (%q)", got, gst.Message())
						}
						if wr == "conflict" && (got.Code != "Aborted" || got.Wrote) {
							rt.Fatalf("register expected Aborted on %v, got %+v (%q)", h.conflictErr, got, gst.Message())
						}
					} else if ep == w.RegisteredEpoch && ep <= w.IssuedEpoch && slices.Equal(w.IPs, ips) && w.Capacity == capSym {
						if got.Code != "OK" || got.Wrote {
							rt.Fatalf("register idempotent retry expected OK/no-write, got %+v (%q)", got, gst.Message())
						}
					}
				}
			}
			add(rt, "register_worker", map[string]any{
				"op": "register_worker", "expected_spiffe_id": expected, "caller": c,
				"req_valid": rv, "epoch": ep, "ips": ips, "capacity": capSym, "worker": wl, "write": wr,
			}, func(line []byte) error {
				var want rlWorkerResult
				if err := rlDecodeStrictErr(line, &want); err != nil {
					return err
				}
				if diff := cmp.Diff(want, got); diff != "" {
					return fmt.Errorf("register mismatch (-lean +go):\n%s", diff)
				}
				return nil
			})
		}

		// 5. set_worker_sandbox_runtimes
		{
			c, cNode := rlDrawCaller(rt, "sr_c", expected)
			ctx := h.buildCallerCtx(rt, c, false)
			rv := rlDrawReqValid(rt, "sr_rv", cNode)
			ep := rapid.Int64Range(0, 5).Draw(rt, "sr_ep")
			nCls := rapid.SampledFrom([]int{1, 1, 1, 0, 2}).Draw(rt, "sr_ncls")
			cls := make([]rlSandboxEntry, 0, nCls)
			for i := range nCls {
				cls = append(cls, rlDrawSandboxEntry(rt, fmt.Sprintf("sr_c%d", i)))
			}
			wl := rlDrawWorkerLookup(rt, "sr_w")
			if cNode != "" && rapid.SampledFrom([]bool{true, false}).Draw(rt, "sr_bias") {
				w := rlDrawWorker(rt, "sr_bw")
				w.NodeName = cNode
				if w.RegisteredEpoch == 0 {
					w.IssuedEpoch = max(w.IssuedEpoch, 2)
					w.RegisteredEpoch = 1
					w.IPs = []string{"10.0.0.1"}
					w.Capacity = "cap-1"
				}
				if len(w.SandboxClasses) == 0 && rapid.Bool().Draw(rt, "sr_seed_cls") {
					w.SandboxClasses = []rlSandboxEntry{rlDrawSandboxEntry(rt, "sr_sc")}
				}
				wl = rlLookup[rlWorkerRecord]{Kind: "found", Value: &w}
				ep = rapid.SampledFrom([]int64{w.RegisteredEpoch, w.RegisteredEpoch, w.RegisteredEpoch + 1}).Draw(rt, "sr_bep")
				if len(w.SandboxClasses) == 1 && rapid.Bool().Draw(rt, "sr_same") {
					cls = slices.Clone(w.SandboxClasses)
				} else if len(cls) != 1 {
					cls = []rlSandboxEntry{rlDrawSandboxEntry(rt, "sr_bc")}
				}
			}
			wr := rapid.SampledFrom(rlWrites).Draw(rt, "sr_wr")
			h.conflictErr = rlDrawConflictErr(rt, "sr_ce")
			got, gst := h.runSetRuntimes(rt, expected, ctx, rv, ep, cls, wl, wr)
			reach["set_runtimes:"+got.Code]++
			if cNode == "" && (!rlIsAuthDeniedCode(got.Code) || got.Wrote) {
				rt.Fatalf("set_runtimes unexpected result for denied caller: %+v", got)
			}
			if cNode != "" && wl.Kind == "found" {
				w := *wl.Value
				if w.NodeName != cNode {
					miss, missSt := h.runSetRuntimes(rt, expected, ctx, rv, ep, cls, rlLookup[rlWorkerRecord]{Kind: "not_found"}, wr)
					if got.Code != miss.Code || gst.Message() != missSt.Message() || got.Wrote {
						rt.Fatalf("set_runtimes leaked foreign worker: got=%v/%q miss=%v/%q wrote=%v", got.Code, gst.Message(), miss.Code, missSt.Message(), got.Wrote)
					}
				} else if rv && ep > 0 && len(cls) == 1 && ep == w.RegisteredEpoch {
					if slices.Equal(w.SandboxClasses, cls) {
						if got.Code != "OK" || got.Wrote {
							rt.Fatalf("set_runtimes identical repeat expected OK/no-write, got %+v (%q)", got, gst.Message())
						}
					} else if rlRecordedClass(w) == "" || rlRecordedClass(w) == cls[0].SandboxClass {
						if wr == "ok" && (got.Code != "OK" || !got.Wrote) {
							rt.Fatalf("set_runtimes expected OK/write, got %+v (%q)", got, gst.Message())
						}
						if wr == "conflict" && (got.Code != "Aborted" || got.Wrote) {
							rt.Fatalf("set_runtimes expected Aborted on %v, got %+v (%q)", h.conflictErr, got, gst.Message())
						}
					}
				}
			}
			add(rt, "set_worker_sandbox_runtimes", map[string]any{
				"op": "set_worker_sandbox_runtimes", "expected_spiffe_id": expected, "caller": c,
				"req_valid": rv, "epoch": ep, "classes": cls, "worker": wl, "write": wr,
			}, func(line []byte) error {
				var want rlWorkerResult
				if err := rlDecodeStrictErr(line, &want); err != nil {
					return err
				}
				if diff := cmp.Diff(want, got); diff != "" {
					return fmt.Errorf("set_runtimes mismatch (-lean +go):\n%s", diff)
				}
				return nil
			})
		}

		// 6. mint_worker_actor_certificate
		{
			c, cNode := rlDrawCaller(rt, "mc_c", expected)
			ctx := h.buildCallerCtx(rt, c, false)
			rv := rlDrawReqValid(rt, "mc_rv", cNode)
			rw := rapid.SampledFrom(rlWorkers).Draw(rt, "mc_rw")
			ru := rapid.SampledFrom(rlUIDs).Draw(rt, "mc_ru")
			al := rlDrawActorLookup(rt, "mc_a")
			if cNode != "" && rapid.SampledFrom([]bool{true, true, false}).Draw(rt, "mc_bias") {
				rv = true
				aUID := ru
				if rapid.SampledFrom([]bool{false, false, true}).Draw(rt, "mc_stale") {
					aUID = rlOther(rlUIDs, ru)
				}
				aWorker := rw
				if rapid.SampledFrom([]bool{false, false, true}).Draw(rt, "mc_wrongw") {
					aWorker = rlOther(rlWorkers, rw)
				}
				a := rlActorRecord{
					UID:              aUID,
					State:            rapid.SampledFrom([]string{"ACTOR_STATE_RUNNING", "ACTOR_STATE_RESUMING", "ACTOR_STATE_SUSPENDING"}).Draw(rt, "mc_bst"),
					AssignedNode:     cNode,
					WorkerAssignment: &rlWorkerAssignment{Worker: aWorker, NodeName: cNode},
				}
				al = rlLookup[rlActorRecord]{Kind: "found", Value: &a}
			}
			csrOK := rapid.SampledFrom([]bool{true, true, true, true, false}).Draw(rt, "mc_csr")
			signOK := rapid.SampledFrom([]bool{true, true, true, true, false}).Draw(rt, "mc_sign")
			before := time.Now()
			resp, gst := h.runMintCert(rt, expected, ctx, rv, rw, ru, al, csrOK, signOK)
			after := time.Now()
			gotCode := gst.Code().String()
			reach["mint_cert:"+gotCode]++
			if cNode == "" && !rlIsAuthDeniedCode(gotCode) {
				rt.Fatalf("mint_cert unexpected code %s for denied caller", gotCode)
			}
			if gst.Code() == codes.OK {
				h.checkMintedCert(rt, resp, rlMapUID(rt, ru), before, after)
			}
			if cNode != "" && al.Kind == "found" {
				hn := rlSpecHostingNode(*al.Value)
				aw := ""
				if al.Value.WorkerAssignment != nil {
					aw = al.Value.WorkerAssignment.Worker
				}
				if hn != cNode || al.Value.State == "ACTOR_STATE_SUSPENDED" || aw == "" || aw != rw {
					_, missSt := h.runMintCert(rt, expected, ctx, rv, rw, ru, rlLookup[rlActorRecord]{Kind: "not_found"}, csrOK, signOK)
					if gst.Code() != missSt.Code() || gst.Message() != missSt.Message() {
						rt.Fatalf("mint_cert leaked actor: got=%v/%q miss=%v/%q", gst.Code(), gst.Message(), missSt.Code(), missSt.Message())
					}
				} else if rv && al.Value.UID == ru && csrOK && signOK && gst.Code() != codes.OK {
					rt.Fatalf("mint_cert expected OK, got %s (%q)", gst.Code(), gst.Message())
				}
			}
			add(rt, "mint_worker_actor_certificate", map[string]any{
				"op": "mint_worker_actor_certificate", "expected_spiffe_id": expected, "caller": c,
				"req_valid": rv, "req_worker": rw, "req_actor_uid": ru, "actor": al,
				"csr_valid": csrOK, "sign_ok": signOK,
			}, func(line []byte) error {
				var want struct {
					Code string `json:"code"`
				}
				if err := rlDecodeStrictErr(line, &want); err != nil {
					return err
				}
				if gotCode != want.Code {
					return fmt.Errorf("mint_cert got %s, lean %s", gotCode, want.Code)
				}
				return nil
			})
		}

		// 7. mint_worker_actor_jwt
		{
			c, cNode := rlDrawCaller(rt, "mj_c", expected)
			ctx := h.buildCallerCtx(rt, c, false)
			rv := rlDrawReqValid(rt, "mj_rv", cNode)
			ru := rapid.SampledFrom(rlUIDs).Draw(rt, "mj_ru")
			al := rlDrawActorLookup(rt, "mj_a")
			if cNode != "" && rapid.SampledFrom([]bool{true, false}).Draw(rt, "mj_bias") {
				aUID := ru
				if rapid.SampledFrom([]bool{false, false, true}).Draw(rt, "mj_stale") {
					aUID = rlOther(rlUIDs, ru)
				}
				st := rapid.SampledFrom([]string{
					"ACTOR_STATE_SUSPENDED",
					"ACTOR_STATE_RUNNING",
					"ACTOR_STATE_RESUMING",
					"ACTOR_STATE_SUSPENDING",
				}).Draw(rt, "mj_bst")
				a := rlActorRecord{UID: aUID, State: st, AssignedNode: cNode}
				if st != "ACTOR_STATE_SUSPENDED" {
					a.WorkerAssignment = &rlWorkerAssignment{Worker: "w1", NodeName: cNode}
				}
				al = rlLookup[rlActorRecord]{Kind: "found", Value: &a}
			}
			signOK := rapid.SampledFrom([]bool{true, true, true, true, false}).Draw(rt, "mj_sign")
			before := time.Now()
			resp, gst := h.runMintJWT(rt, expected, ctx, rv, ru, al, signOK)
			after := time.Now()
			gotCode := gst.Code().String()
			reach["mint_jwt:"+gotCode]++
			if cNode == "" && !rlIsAuthDeniedCode(gotCode) {
				rt.Fatalf("mint_jwt unexpected code %s for denied caller", gotCode)
			}
			if gst.Code() == codes.OK {
				h.checkMintedJWT(rt, resp, rlMapUID(rt, ru), cNode, []string{"snapshot-plugin"}, 3600, 300, before, after)
			}
			if cNode != "" && al.Kind == "found" {
				if rlSpecHostingNode(*al.Value) != cNode {
					_, missSt := h.runMintJWT(rt, expected, ctx, rv, ru, rlLookup[rlActorRecord]{Kind: "not_found"}, signOK)
					if gst.Code() != missSt.Code() || gst.Message() != missSt.Message() {
						rt.Fatalf("mint_jwt leaked actor: got=%v/%q miss=%v/%q", gst.Code(), gst.Message(), missSt.Code(), missSt.Message())
					}
				} else if rv && al.Value.UID == ru && signOK && gst.Code() != codes.OK {
					rt.Fatalf("mint_jwt expected OK, got %s (%q)", gst.Code(), gst.Message())
				}
			}
			add(rt, "mint_worker_actor_jwt", map[string]any{
				"op": "mint_worker_actor_jwt", "expected_spiffe_id": expected, "caller": c,
				"req_valid": rv, "req_actor_uid": ru, "actor": al, "sign_ok": signOK,
			}, func(line []byte) error {
				var want struct {
					Code string `json:"code"`
				}
				if err := rlDecodeStrictErr(line, &want); err != nil {
					return err
				}
				if gotCode != want.Code {
					return fmt.Errorf("mint_jwt got %s, lean %s", gotCode, want.Code)
				}
				return nil
			})
		}

		// 8. request_actor_suspend
		{
			c, cNode := rlDrawCaller(rt, "su_c", expected)
			ctx := h.buildCallerCtx(rt, c, false)
			rv := rlDrawReqValid(rt, "su_rv", cNode)
			rw := rapid.SampledFrom(rlWorkers).Draw(rt, "su_rw")
			ru := rapid.SampledFrom(rlUIDs).Draw(rt, "su_ru")
			wl := rlDrawWorkerLookup(rt, "su_w")
			al := rlDrawActorLookup(rt, "su_a")
			if cNode != "" && rapid.SampledFrom([]bool{true, false}).Draw(rt, "su_bias") {
				rv = true
				w := rlWorkerRecord{NodeName: cNode, IssuedEpoch: 1, RegisteredEpoch: 1, IPs: []string{"10.0.0.1"}, Capacity: "cap-1", SandboxClasses: []rlSandboxEntry{}}
				a := rlActorRecord{UID: ru, State: "ACTOR_STATE_RUNNING", AssignedNode: cNode, WorkerAssignment: &rlWorkerAssignment{Worker: rw, NodeName: cNode}}
				switch rapid.SampledFrom([]int{0, 0, 0, 1, 2}).Draw(rt, "su_akind") {
				case 1:
					a.UID = rlOther(rlUIDs, ru)
				case 2:
					a.WorkerAssignment.Worker = rlOther(rlWorkers, rw)
				}
				wl = rlLookup[rlWorkerRecord]{Kind: "found", Value: &w}
				al = rlLookup[rlActorRecord]{Kind: "found", Value: &a}
			}
			ctrl := rapid.SampledFrom([]string{"ok", "aborted", "failed_precondition", "not_found", "internal"}).Draw(rt, "su_ctrl")
			rc := rapid.SampledFrom([]string{"still_hosted", "not_found"}).Draw(rt, "su_rc")
			got, gst := h.runSuspend(rt, expected, ctx, rv, rw, ru, wl, al, ctrl, rc)
			reach["suspend:"+got.Code]++
			if cNode == "" && (!rlIsAuthDeniedCode(got.Code) || got.ReachedWorkflow || got.Wrote) {
				rt.Fatalf("suspend unexpected result for denied caller: %+v", got)
			}
			if cNode != "" && wl.Kind == "found" {
				if wl.Value.NodeName != cNode {
					miss, missSt := h.runSuspend(rt, expected, ctx, rv, rw, ru, rlLookup[rlWorkerRecord]{Kind: "not_found"}, al, ctrl, rc)
					if got != miss || gst.Message() != missSt.Message() || got.ReachedWorkflow {
						rt.Fatalf("suspend leaked foreign worker: got=%+v/%q miss=%+v/%q", got, gst.Message(), miss, missSt.Message())
					}
				} else if al.Kind == "found" {
					if !rlActorHostedBy(*al.Value, rw, ru) {
						miss, missSt := h.runSuspend(rt, expected, ctx, rv, rw, ru, wl, rlLookup[rlActorRecord]{Kind: "not_found"}, ctrl, rc)
						if got != miss || gst.Message() != missSt.Message() || got.ReachedWorkflow {
							rt.Fatalf("suspend leaked unhosted actor: got=%+v/%q miss=%+v/%q", got, gst.Message(), miss, missSt.Message())
						}
					} else if rv && ctrl == "ok" && (got.Code != "OK" || !got.ReachedWorkflow || !got.Wrote) {
						rt.Fatalf("suspend expected OK, got %+v (%q)", got, gst.Message())
					}
				}
			}
			add(rt, "request_actor_suspend", map[string]any{
				"op": "request_actor_suspend", "expected_spiffe_id": expected, "caller": c,
				"req_valid": rv, "req_worker": rw, "req_actor_uid": ru,
				"worker": wl, "actor": al, "control": ctrl, "recheck": rc,
			}, func(line []byte) error {
				var want rlActionResult
				if err := rlDecodeStrictErr(line, &want); err != nil {
					return err
				}
				if diff := cmp.Diff(want, got); diff != "" {
					return fmt.Errorf("suspend mismatch (-lean +go):\n%s", diff)
				}
				return nil
			})
		}

		// 9. report_actor_crashed
		{
			c, cNode := rlDrawCaller(rt, "cr_c", expected)
			ctx := h.buildCallerCtx(rt, c, false)
			rv := rlDrawReqValid(rt, "cr_rv", cNode)
			rw := rapid.SampledFrom(rlWorkers).Draw(rt, "cr_rw")
			ru := rapid.SampledFrom(rlUIDs).Draw(rt, "cr_ru")
			wl := rlDrawWorkerLookup(rt, "cr_w")
			al := rlDrawActorLookup(rt, "cr_a")
			lease := rapid.SampledFrom([]string{"acquired", "acquired", "acquired", "acquired", "conflict", "err"}).Draw(rt, "cr_lease")
			wr := rapid.SampledFrom(rlWrites).Draw(rt, "cr_wr")
			biased := cNode != "" && rapid.SampledFrom([]bool{true, true, false}).Draw(rt, "cr_bias")
			if biased {
				rv = true
				w := rlWorkerRecord{NodeName: cNode, IssuedEpoch: 1, RegisteredEpoch: 1, IPs: []string{"10.0.0.1"}, Capacity: "cap-1", SandboxClasses: []rlSandboxEntry{}}
				a := rlActorRecord{UID: ru, State: "ACTOR_STATE_RUNNING", AssignedNode: cNode, WorkerAssignment: &rlWorkerAssignment{Worker: rw, NodeName: cNode}}
				wl = rlLookup[rlWorkerRecord]{Kind: "found", Value: &w}
				al = rlLookup[rlActorRecord]{Kind: "found", Value: &a}
			}
			ul := al
			if lease == "acquired" {
				if biased {
					a2 := *al.Value
					a2.WorkerAssignment = &rlWorkerAssignment{Worker: rw, NodeName: cNode}
					switch rapid.SampledFrom([]int{0, 0, 1, 2, 3, 4}).Draw(rt, "cr_ul_kind") {
					case 0:
						if rapid.Bool().Draw(rt, "cr_wr_ok") {
							wr = "ok"
						}
						ul = rlLookup[rlActorRecord]{Kind: "found", Value: &a2}
					case 1:
						a2.UID = rlOther(rlUIDs, ru)
						ul = rlLookup[rlActorRecord]{Kind: "found", Value: &a2}
					case 2:
						a2.WorkerAssignment.Worker = rlOther(rlWorkers, rw)
						ul = rlLookup[rlActorRecord]{Kind: "found", Value: &a2}
					case 3:
						a2.State = rapid.SampledFrom([]string{"ACTOR_STATE_SUSPENDING", "ACTOR_STATE_DELETING", "ACTOR_STATE_RESUMING", "ACTOR_STATE_CRASHED", "ACTOR_STATE_REVERTING"}).Draw(rt, "cr_ul_st")
						ul = rlLookup[rlActorRecord]{Kind: "found", Value: &a2}
					default:
						ul = rlDrawActorLookup(rt, "cr_ul")
					}
				} else {
					ul = rlDrawActorLookup(rt, "cr_ul")
				}
			}
			h.conflictErr = rlDrawConflictErr(rt, "cr_ce")
			got, gst := h.runCrash(rt, expected, ctx, rv, rw, ru, wl, al, lease, ul, wr)
			reach["crash:"+got.Code]++
			if cNode == "" && (!rlIsAuthDeniedCode(got.Code) || got.ReachedWorkflow || got.Wrote) {
				rt.Fatalf("crash unexpected result for denied caller: %+v", got)
			}
			if cNode != "" && wl.Kind == "found" {
				if wl.Value.NodeName != cNode {
					miss, missSt := h.runCrash(rt, expected, ctx, rv, rw, ru, rlLookup[rlWorkerRecord]{Kind: "not_found"}, al, lease, ul, wr)
					if got != miss || gst.Message() != missSt.Message() || got.ReachedWorkflow {
						rt.Fatalf("crash leaked foreign worker: got=%+v/%q miss=%+v/%q", got, gst.Message(), miss, missSt.Message())
					}
				} else if al.Kind == "found" {
					if !rlActorHostedBy(*al.Value, rw, ru) {
						miss, missSt := h.runCrash(rt, expected, ctx, rv, rw, ru, wl, rlLookup[rlActorRecord]{Kind: "not_found"}, lease, ul, wr)
						if got != miss || gst.Message() != missSt.Message() || got.ReachedWorkflow {
							rt.Fatalf("crash leaked unhosted actor: got=%+v/%q miss=%+v/%q", got, gst.Message(), miss, missSt.Message())
						}
					} else if rv && lease == "acquired" && ul.Kind == "found" {
						if !rlActorHostedBy(*ul.Value, rw, ru) {
							if got.Code != "NotFound" || got.Wrote {
								rt.Fatalf("crash expected NotFound on moved under-lease actor, got %+v (%q)", got, gst.Message())
							}
						} else if ul.Value.State == "ACTOR_STATE_RUNNING" && wr == "ok" && (got.Code != "OK" || !got.Wrote) {
							rt.Fatalf("crash expected OK/write, got %+v (%q)", got, gst.Message())
						}
					}
				}
			}
			add(rt, "report_actor_crashed", map[string]any{
				"op": "report_actor_crashed", "expected_spiffe_id": expected, "caller": c,
				"req_valid": rv, "req_worker": rw, "req_actor_uid": ru,
				"worker": wl, "actor": al, "lease": lease, "under_lease_actor": ul, "write": wr,
			}, func(line []byte) error {
				var want rlActionResult
				if err := rlDecodeStrictErr(line, &want); err != nil {
					return err
				}
				if diff := cmp.Diff(want, got); diff != "" {
					return fmt.Errorf("crash mismatch (-lean +go):\n%s", diff)
				}
				return nil
			})
		}

		// 10. report_actor_snapshot_state
		{
			c, cNode := rlDrawCaller(rt, "sn_c", expected)
			ctx := h.buildCallerCtx(rt, c, false)
			rv := rlDrawReqValid(rt, "sn_rv", cNode)
			ru := rapid.SampledFrom(rlUIDs).Draw(rt, "sn_ru")
			al := rlDrawActorLookup(rt, "sn_a")
			lease := rapid.SampledFrom([]string{"acquired", "acquired", "acquired", "acquired", "conflict", "err"}).Draw(rt, "sn_lease")
			apply := rapid.SampledFrom([]string{"changed", "no_change", "failed_precondition", "invalid_argument"}).Draw(rt, "sn_apply")
			wr := rapid.SampledFrom(rlWrites).Draw(rt, "sn_wr")
			biased := cNode != "" && rapid.SampledFrom([]bool{true, true, false}).Draw(rt, "sn_bias")
			if biased {
				rv = true
				a := rlActorRecord{UID: ru, State: "ACTOR_STATE_SUSPENDED", AssignedNode: cNode}
				al = rlLookup[rlActorRecord]{Kind: "found", Value: &a}
			}
			ul := al
			if lease == "acquired" {
				if biased {
					a2 := *al.Value
					switch rapid.SampledFrom([]int{0, 0, 1, 2, 3}).Draw(rt, "sn_ul_kind") {
					case 0:
						a2.State = rapid.SampledFrom([]string{
							"ACTOR_STATE_SUSPENDED",
							"ACTOR_STATE_RUNNING",
							"ACTOR_STATE_CRASHED",
							"ACTOR_STATE_SUSPENDING",
							"ACTOR_STATE_RESUMING",
							"ACTOR_STATE_DELETING",
							"ACTOR_STATE_REVERTING",
							"ACTOR_STATE_UNSPECIFIED",
						}).Draw(rt, "sn_ul_st")
						if a2.State == "ACTOR_STATE_RUNNING" {
							a2.WorkerAssignment = &rlWorkerAssignment{Worker: "w1", NodeName: cNode}
						}
						if rapid.Bool().Draw(rt, "sn_wr_ok") {
							wr = "ok"
						}
						ul = rlLookup[rlActorRecord]{Kind: "found", Value: &a2}
					case 1:
						a2.UID = rlOther(rlUIDs, ru)
						ul = rlLookup[rlActorRecord]{Kind: "found", Value: &a2}
					case 2:
						a2.AssignedNode = rlOther(rlNodes, cNode)
						ul = rlLookup[rlActorRecord]{Kind: "found", Value: &a2}
					default:
						ul = rlDrawActorLookup(rt, "sn_ul")
					}
				} else {
					ul = rlDrawActorLookup(rt, "sn_ul")
				}
				// Keep worker_assignment fields valid for any actor that may be written.
				if ul.Kind == "found" && ul.Value.WorkerAssignment != nil && ul.Value.WorkerAssignment.Worker == "" {
					ul.Value.WorkerAssignment.Worker = "w1"
				}
			}
			h.conflictErr = rlDrawConflictErr(rt, "sn_ce")
			got, gst := h.runSnapshot(rt, expected, ctx, rv, ru, al, lease, ul, apply, wr)
			reach["snapshot:"+got.Code]++
			if cNode == "" && (!rlIsAuthDeniedCode(got.Code) || got.ReachedWorkflow || got.Wrote) {
				rt.Fatalf("snapshot unexpected result for denied caller: %+v", got)
			}
			if cNode != "" && al.Kind == "found" {
				if al.Value.AssignedNode != cNode || al.Value.UID != ru {
					miss, missSt := h.runSnapshot(rt, expected, ctx, rv, ru, rlLookup[rlActorRecord]{Kind: "not_found"}, lease, ul, apply, wr)
					if got != miss || gst.Message() != missSt.Message() || got.ReachedWorkflow {
						rt.Fatalf("snapshot leaked actor: got=%+v/%q miss=%+v/%q", got, gst.Message(), miss, missSt.Message())
					}
				} else if rv && lease == "acquired" && ul.Kind == "found" {
					if ul.Value.AssignedNode != cNode || ul.Value.UID != ru {
						if got.Code != "NotFound" || got.Wrote {
							rt.Fatalf("snapshot expected NotFound on moved under-lease actor, got %+v (%q)", got, gst.Message())
						}
					} else if rlIsStableSnapshotState(ul.Value.State) {
						if apply == "no_change" && (got.Code != "OK" || got.Wrote) {
							rt.Fatalf("snapshot no_change expected OK/no-write, got %+v (%q)", got, gst.Message())
						}
						if apply == "changed" && wr == "ok" && (got.Code != "OK" || !got.Wrote) {
							rt.Fatalf("snapshot changed expected OK/write, got %+v (%q)", got, gst.Message())
						}
					}
				}
			}
			add(rt, "report_actor_snapshot_state", map[string]any{
				"op": "report_actor_snapshot_state", "expected_spiffe_id": expected, "caller": c,
				"req_valid": rv, "req_actor_uid": ru, "actor": al, "lease": lease,
				"under_lease_actor": ul, "apply": apply, "write": wr,
			}, func(line []byte) error {
				var want rlActionResult
				if err := rlDecodeStrictErr(line, &want); err != nil {
					return err
				}
				if diff := cmp.Diff(want, got); diff != "" {
					return fmt.Errorf("snapshot mismatch (-lean +go):\n%s", diff)
				}
				return nil
			})
		}

		// 11. detach
		{
			node := rapid.SampledFrom(rlNodes).Draw(rt, "dt_node")
			st := rapid.SampledFrom([]string{"ACTOR_STATE_SUSPENDED", "ACTOR_STATE_RUNNING", "ACTOR_STATE_CRASHED"}).Draw(rt, "dt_st")
			n := rapid.IntRange(1, 3).Draw(rt, "dt_n")
			snaps := make([]rlSnapshotEntry, 0, n)
			var upToChoices []int32
			for i := 1; i <= n; i++ {
				gen := int32(i)
				done := rapid.Bool().Draw(rt, fmt.Sprintf("dt_done_%d", i))
				loc := rapid.SampledFrom(rlOptNodes).Draw(rt, fmt.Sprintf("dt_loc_%d", i))
				snaps = append(snaps, rlSnapshotEntry{
					Gen:       gen,
					UUID:      fmt.Sprintf("snap-%d", gen),
					URI:       fmt.Sprintf("gs://bucket/actors/a1/snap-%d", gen),
					Locality:  loc,
					Completed: done,
				})
				if done {
					upToChoices = append(upToChoices, gen)
				}
			}
			upToChoices = append(upToChoices, int32(n+1))
			upTo := rapid.SampledFrom(upToChoices).Draw(rt, "dt_upto")
			got := h.runDetach(rt, expected, st, node, node, upTo, snaps)
			reach["detach:"+got.Code]++
			if st == "ACTOR_STATE_CRASHED" && got.Code != "OK" {
				rt.Fatalf("detach on CRASHED actor expected OK, got %+v", got)
			}
			if got.Code == "OK" {
				if len(got.Snapshots) != len(snaps) {
					rt.Fatalf("detach snapshot count = %d, want %d", len(got.Snapshots), len(snaps))
				}
				for i, s := range snaps {
					if (s.Locality != node || s.Gen > upTo) && got.Snapshots[i] != s {
						rt.Fatalf("detach altered preserved snapshot: before=%+v after=%+v", s, got.Snapshots[i])
					}
				}
				if got.AssignedNode == "" {
					if st != "ACTOR_STATE_SUSPENDED" {
						rt.Fatalf("detach cleared assigned_node in state %s", st)
					}
					for _, s := range got.Snapshots {
						if s.Locality == node {
							rt.Fatalf("detach cleared assigned_node while snapshot %+v remained on %s", s, node)
						}
					}
				}
			}
			add(rt, "detach", map[string]any{
				"op": "detach", "state": st, "assigned_node": node, "node": node,
				"up_to": upTo, "snapshots": snaps,
			}, func(line []byte) error {
				var want rlDetachResult
				if err := rlDecodeStrictErr(line, &want); err != nil {
					return err
				}
				if diff := cmp.Diff(want, got); diff != "" {
					return fmt.Errorf("detach mismatch (-lean +go):\n%s", diff)
				}
				return nil
			})
		}

		// 12. stateful worker_trace
		{
			initW := rlDrawWorker(rt, "tr_init")
			cur := initW
			nOps := rapid.IntRange(1, 12).Draw(rt, "tr_len")
			opsJSON := make([]map[string]any, 0, nOps)
			gotSteps := make([]rlWorkerResult, 0, nOps)
			for i := range nOps {
				lbl := fmt.Sprintf("tr_%d", i)
				c, cNode := rlDrawCaller(rt, lbl+"_c", expected)
				if initW.NodeName != "" && rapid.SampledFrom([]bool{true, true, false}).Draw(rt, lbl+"_owner") {
					c = rlValidAteletCaller(expected, initW.NodeName)
					cNode = initW.NodeName
				}
				ctx := h.buildCallerCtx(rt, c, false)
				rv := rlDrawReqValid(rt, lbl+"_rv", cNode)
				wr := rapid.SampledFrom(rlWrites).Draw(rt, lbl+"_wr")
				h.conflictErr = rlDrawConflictErr(rt, lbl+"_ce")
				lk := rlLookup[rlWorkerRecord]{Kind: "found", Value: &cur}
				var res rlWorkerResult
				switch rapid.IntRange(0, 2).Draw(rt, lbl+"_op") {
				case 0:
					res, _ = h.runAcquire(rt, expected, ctx, rv, lk, wr)
					opsJSON = append(opsJSON, map[string]any{
						"kind": "acquire", "caller": c, "req_valid": rv, "write": wr,
					})
				case 1:
					var ep int64
					var ips []string
					if cur.IssuedEpoch > 0 && rapid.SampledFrom([]bool{true, true, false}).Draw(rt, lbl+"_bep") {
						rv = true
						ep = cur.IssuedEpoch
						ips = slices.Clone(rapid.SampledFrom(rlIPSets[:3]).Draw(rt, lbl+"_bips"))
					} else {
						ep = rapid.Int64Range(0, cur.IssuedEpoch+1).Draw(rt, lbl+"_ep")
						ips = slices.Clone(rapid.SampledFrom(rlIPSets).Draw(rt, lbl+"_ips"))
					}
					capSym := rapid.SampledFrom(rlCaps).Draw(rt, lbl+"_cap")
					res, _ = h.runRegister(rt, expected, ctx, rv, ep, ips, capSym, lk, wr)
					opsJSON = append(opsJSON, map[string]any{
						"kind": "register", "caller": c, "req_valid": rv,
						"epoch": ep, "ips": ips, "capacity": capSym, "write": wr,
					})
				default:
					var ep int64
					var cls []rlSandboxEntry
					if cur.RegisteredEpoch > 0 && rapid.SampledFrom([]bool{true, true, false}).Draw(rt, lbl+"_bep") {
						rv = true
						ep = cur.RegisteredEpoch
						if len(cur.SandboxClasses) == 1 && rapid.Bool().Draw(rt, lbl+"_same") {
							cls = slices.Clone(cur.SandboxClasses)
						} else {
							cls = []rlSandboxEntry{rlDrawSandboxEntry(rt, lbl+"_bc")}
						}
					} else {
						ep = rapid.Int64Range(0, cur.IssuedEpoch+1).Draw(rt, lbl+"_ep")
						nCls := rapid.SampledFrom([]int{1, 1, 1, 0, 2}).Draw(rt, lbl+"_ncls")
						cls = make([]rlSandboxEntry, 0, nCls)
						for j := range nCls {
							cls = append(cls, rlDrawSandboxEntry(rt, fmt.Sprintf("%s_c%d", lbl, j)))
						}
					}
					res, _ = h.runSetRuntimes(rt, expected, ctx, rv, ep, cls, lk, wr)
					opsJSON = append(opsJSON, map[string]any{
						"kind": "set_runtimes", "caller": c, "req_valid": rv,
						"epoch": ep, "classes": cls, "write": wr,
					})
				}
				next := *res.Worker
				if next.RegisteredEpoch > next.IssuedEpoch {
					rt.Fatalf("WorkerInv violated: %+v", next)
				}
				if next.IssuedEpoch < cur.IssuedEpoch || next.RegisteredEpoch < cur.RegisteredEpoch {
					rt.Fatalf("epoch regressed: %+v -> %+v", cur, next)
				}
				if next.NodeName != cur.NodeName {
					rt.Fatalf("nodeName changed: %q -> %q", cur.NodeName, next.NodeName)
				}
				if next.RegisteredEpoch == cur.RegisteredEpoch {
					if !slices.Equal(next.IPs, cur.IPs) || next.Capacity != cur.Capacity {
						rt.Fatalf("same-epoch registration mutated: %+v -> %+v", cur, next)
					}
					if prevCls := rlRecordedClass(cur); prevCls != "" && rlRecordedClass(next) != prevCls {
						rt.Fatalf("same-epoch sandbox class changed: %q -> %q", prevCls, rlRecordedClass(next))
					}
				} else if len(next.SandboxClasses) != 0 {
					rt.Fatalf("new epoch did not clear sandbox classes: %+v -> %+v", cur, next)
				}
				if cNode == "" || cNode != cur.NodeName {
					if res.Wrote || cmp.Diff(cur, next) != "" {
						rt.Fatalf("unauthorized op mutated worker: wrote=%v %+v -> %+v", res.Wrote, cur, next)
					}
				}
				reach["trace_step:"+res.Code]++
				gotSteps = append(gotSteps, res)
				cur = next
			}
			if collect {
				q := rlMustMarshal(rt, map[string]any{
					"op": "worker_trace", "expected_spiffe_id": expected,
					"initial": initW, "ops": opsJSON,
				})
				traces = append(traces, rlOraclePair{
					op:    "worker_trace",
					query: q,
					check: func(line []byte) error {
						var want struct {
							Steps []rlWorkerResult `json:"steps"`
						}
						if err := rlDecodeStrictErr(line, &want); err != nil {
							return err
						}
						if diff := cmp.Diff(want.Steps, gotSteps); diff != "" {
							return fmt.Errorf("worker_trace mismatch (-lean +go):\n%s", diff)
						}
						return nil
					},
				})
			}
		}
	})

	keys := make([]string, 0, len(reach))
	for k := range reach {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, reach[k]))
	}
	t.Logf("rapid reach: %s", strings.Join(parts, " "))
	return iters, stateless, traces
}

func rlResolveTraceCheckBin(t *testing.T) (string, bool) {
	t.Helper()
	raw := os.Getenv(rlTraceCheckEnv)
	if raw == "" {
		t.Logf("%s is unset; live Lean oracle comparison not run", rlTraceCheckEnv)
		return "", false
	}
	info, err := os.Stat(raw)
	if err != nil {
		t.Fatalf("%s=%q cannot be stat'd: %v", rlTraceCheckEnv, raw, err)
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		t.Fatalf("%s=%q is not an executable file (mode=%v)", rlTraceCheckEnv, raw, info.Mode())
	}
	return raw, true
}

func rlCheckOracleBatch(t *testing.T, bin, name string, pairs []rlOraclePair) {
	t.Helper()
	if len(pairs) == 0 {
		t.Fatalf("oracle batch %s has 0 queries", name)
	}
	var in bytes.Buffer
	for _, p := range pairs {
		in.Write(p.query)
		in.WriteByte('\n')
	}
	tmpPath := filepath.Join(t.TempDir(), name+".ndjson")
	if err := os.WriteFile(tmpPath, in.Bytes(), 0o600); err != nil {
		t.Fatalf("write %s: %v", tmpPath, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "workerservice", tmpPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("trace_check workerservice %s failed: %v\nstderr: %s", name, err, stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	if len(lines) != len(pairs) {
		t.Fatalf("trace_check %s returned %d lines, want %d", name, len(lines), len(pairs))
	}
	const maxReported = 10
	mismatches := 0
	for i, p := range pairs {
		var err error
		if len(lines[i]) == 0 {
			err = errors.New("empty response")
		} else {
			err = p.check([]byte(lines[i]))
		}
		if err != nil {
			mismatches++
			if mismatches <= maxReported {
				t.Errorf("trace_check %s line %d (%s): %v\nquery: %s", name, i+1, p.op, err, string(p.query))
			}
		}
	}
	if mismatches > maxReported {
		t.Errorf("trace_check %s: %d total mismatches (showing first %d)", name, mismatches, maxReported)
	}
	if mismatches == 0 {
		t.Logf("trace_check %s: verified %d queries against %s", name, len(pairs), bin)
	}
}

func TestRLLeanWorkerService_RapidProperties(t *testing.T) {
	h := newRLHarness(t)
	rlRunRapidBatch(t, h, false)
}

func TestRLLeanWorkerService_LiveOracle(t *testing.T) {
	bin, ok := rlResolveTraceCheckBin(t)
	if !ok {
		return
	}
	h := newRLHarness(t)
	iters, stateless, traces := rlRunRapidBatch(t, h, true)
	if iters == 0 {
		t.Logf("rapid ran 0 checks; skipping empty oracle batch")
		return
	}
	rlCheckOracleBatch(t, bin, "stateless", stateless)
	rlCheckOracleBatch(t, bin, "traces", traces)
}
