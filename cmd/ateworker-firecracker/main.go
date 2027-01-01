//go:build linux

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

// Command ateworker-firecracker is the Firecracker micro-VM implementation of ateworkerpb.Worker.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"cloud.google.com/go/compute/metadata"
	"github.com/spf13/pflag"
	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/fc"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
	"go.ate.dev/substrate/internal/actorlock"
	"go.ate.dev/substrate/internal/actorlog"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/ateinterceptors"
	"go.ate.dev/substrate/internal/ateworker/actornet"
	"go.ate.dev/substrate/internal/ateworker/cgroup"
	"go.ate.dev/substrate/internal/ateworker/memborrow"
	"go.ate.dev/substrate/internal/ateworker/pid1"
	"go.ate.dev/substrate/internal/ateworker/register"
	"go.ate.dev/substrate/internal/atunnel"
	"go.ate.dev/substrate/internal/bootid"
	"go.ate.dev/substrate/internal/hardware"
	"go.ate.dev/substrate/internal/nodepath"
	"go.ate.dev/substrate/internal/otlprelay"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/resources"
	"go.ate.dev/substrate/internal/serverboot"
	"go.ate.dev/substrate/internal/version"
	"go.ate.dev/substrate/internal/workerstats"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/reflection"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

const serviceName = "ateworker-firecracker"

const (
	minUsageSampleInterval = 50 * time.Second

	rpcRunWorkload        = "RunWorkload"
	rpcRestoreWorkload    = "RestoreWorkload"
	rpcCheckpointWorkload = "CheckpointWorkload"
)

var (
	podUID             = pflag.String("pod-uid", "", "The UID of the current pod")
	podIPs             = pflag.String("pod-ips", "", "The comma-separated IPs of the current pod")
	fcBinary           = pflag.String("firecracker-binary", "firecracker", "Path to the firecracker binary when omitted from runtime_asset_paths.")
	snapshotStagingDir = pflag.String("snapshot-staging-dir", "", "Optional directory (e.g. tmpfs) where Firecracker writes snapshots before sparse/extent copy to checkpoint_dir.")
	blockDiskBytes     = pflag.Int64("block-disk-bytes", 0, "Size of each actor's writable disks (rootfs upper and durable-dir volumes), in bytes. 0 sizes them to the node filesystem with no reserve, so only the node's disk bounds an actor, as on gVisor and Cloud Hypervisor. The images are sparse, but restoring an actor copies everything it wrote, at roughly 110 MB/s, so keep written data under about 60 GB to resume within the 10-minute API limit.")
	guestDebug         = pflag.Bool("guest-debug", false, "Enable guest debugging (agent debug logs, debug console, and serial console).")
	showVersion        = pflag.Bool("version", false, "Print version and exit.")
	logLevelFlag       = pflag.String("log-level", "info", "Minimum log level: debug, info, warn, or error.")
	previewFlags       = pflag.StringSlice("preview", nil, "Preview gates to enable.")

	otlpRelaySocket = pflag.String("otlp-relay-socket", nodepath.AteletOTLPSocketPath(),
		"Unix socket of atelet's OTLP relay to export telemetry through.")

	tunnelConfig = atunnel.RegisterFlags(pflag.CommandLine)

	readinessListenAddress  = pflag.String("readiness-listen-address", "0.0.0.0:8080", "Address for the HTTP /readyz and /healthz probes")
	maxActors               = pflag.Int("max-actors", 4000, "How many actors this worker will host at once")
	usageSampleInterval     = pflag.Duration("usage-sample-interval", time.Minute, "How often the ateworker samples actor resource usage.")
	compressMemorySnapshots = pflag.String("compress-memory-snapshots", "off", "Compress Firecracker MEMORY checkpoint memory-ranges files in userspace (off, none, zstd, or zstd-raw). Applies to all MEMORY checkpoints written by this worker (including durable/promoted snapshots). Env ATE_FC_COMPRESS_SNAPSHOTS overrides when the flag is unset.")
)

const (
	// capFirecrackerCompressedMemory is advertised by workers able to restore
	// ATEFCMEM v2 memory-ranges.cmem snapshots (even when compression writes are off)
	// and stamped in CheckpointWorkloadResponse.Capabilities.Required when a
	// checkpoint produces memory-ranges.cmem.
	capFirecrackerCompressedMemory = "firecracker-compressed-memory-v2"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == fc.NetNSExecFlag {
		if err := fc.RunNetNSExec(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	pid1.RunIfPID1(pid1.Options{})
	pflag.Parse()
	if *showVersion {
		fmt.Println(version.String())
		return
	}
	ctx := context.Background()
	if err := do(ctx); err != nil {
		slog.ErrorContext(ctx, "Error while executing", slog.Any("err", err))
		os.Exit(1)
	}
}

func do(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	logWriter := actorlog.NewSyncedWriter(os.Stdout)
	serverboot.InitLoggerWithWriter(logWriter)
	if err := serverboot.SetLogLevel(*logLevelFlag); err != nil {
		return err
	}
	previewGates, err := preview.New(*previewFlags...)
	if err != nil {
		return fmt.Errorf("invalid --preview: %w", err)
	}
	if err := validatePreviewGates(previewGates); err != nil {
		return err
	}
	slog.InfoContext(ctx, "ateworker-firecracker booting", slog.String("version", version.Version))
	if *maxActors < 0 {
		return fmt.Errorf("--max-actors must not be negative, got %d", *maxActors)
	}
	if err := validateBlockDiskBytes(*blockDiskBytes); err != nil {
		return fmt.Errorf("--block-disk-bytes: %w", err)
	}
	if *usageSampleInterval < minUsageSampleInterval {
		return fmt.Errorf("--usage-sample-interval must be at least %v, got %v", minUsageSampleInterval, *usageSampleInterval)
	}
	compressCodec, err := resolveCompressMemorySnapshots(
		*compressMemorySnapshots,
		pflag.CommandLine.Changed("compress-memory-snapshots"),
		os.Getenv("ATE_FC_COMPRESS_SNAPSHOTS"),
	)
	if err != nil {
		return fmt.Errorf("--compress-memory-snapshots: %w", err)
	}
	bootID, err := bootid.Read(bootid.Path)
	if err != nil {
		return err
	}

	relayConn, err := otlprelay.Dial(ctx, *otlpRelaySocket)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to connect to the OTLP relay; falling back to the OTLP endpoint, if one is set",
			slog.String("socket", *otlpRelaySocket), slog.Any("err", err))
	}
	if relayConn != nil {
		defer relayConn.Close()
	}

	tp, err := serverboot.InitTracing(ctx, serverboot.TracingOptions{
		ServiceName:  serviceName,
		Sampling:     serverboot.ResolveTraceSampling(ctx, serverboot.ParentRatioSampling(serverboot.ControlPlaneTraceRatio)),
		ExporterConn: relayConn,
		RelayCapable: true,
	})
	if err != nil {
		serverboot.Fatal(ctx, "Failed to initialize tracing", err)
	}
	defer serverboot.ShutdownProvider("TracerProvider", tp.Shutdown)

	mp, err := serverboot.InitMetricsPushOnlyVia(ctx, serviceName, relayConn)
	if err != nil {
		serverboot.Fatal(ctx, "Failed to initialize metrics", err)
	}
	defer serverboot.ShutdownProvider("MeterProvider", mp.Shutdown)

	lp, err := serverboot.InitLogging(ctx, serverboot.LoggingOptions{
		ServiceName:  serviceName,
		Exporter:     serverboot.ResolveLogsExporter(ctx),
		ExporterConn: relayConn,
		RelayCapable: true,
	})
	if err != nil {
		serverboot.Fatal(ctx, "Failed to initialize logging", err)
	}
	if lp != nil {
		defer serverboot.ShutdownProvider("LoggerProvider", lp.Shutdown)
	}

	ateworkerDir := nodepath.WorkerPath(*podUID)
	if err := resources.ValidateWorkerPodUID(*podUID); err != nil {
		return fmt.Errorf("in resources.ValidateWorkerPodUID: %w", err)
	}
	if err := os.MkdirAll(ateworkerDir, 0o700); err != nil {
		return fmt.Errorf("in os.MkdirAll(%q): %w", ateworkerDir, err)
	}

	sockPath := nodepath.WorkerSocketPath(*podUID)
	if err := os.RemoveAll(sockPath); err != nil {
		return fmt.Errorf("while removing %q: %w", sockPath, err)
	}
	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("while opening unix socket: %w", err)
	}
	defer func() {
		if err := os.Remove(sockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.ErrorContext(ctx, "Failed to remove the ateworker socket on shutdown", slog.Any("err", err))
		}
	}()

	actorLogger := actorlog.NewActorLogger(logWriter, metadata.OnGCE())
	if err := cgroup.Delegate(ctx); err != nil {
		return fmt.Errorf("while delegating the worker cgroup: %w", err)
	}
	kata.CleanupOrphanedSandboxes(ctx)

	tunnel, err := atunnel.Start(ctx, *tunnelConfig, actornet.ActorHTTPUpstream, mp.Meter(serviceName))
	if err != nil {
		return err
	}
	disks := newDefaultDiskStore(*blockDiskBytes)
	disks.prewarmUpperTemplate()
	svc := NewService(*podUID, *fcBinary, *guestDebug, *maxActors, tunnel, actorLogger, bootID, disks, WithCompressMemorySnapshots(compressCodec))
	svc.snapshotStagingDir = *snapshotStagingDir
	if compressCodec != fc.CodecNone {
		slog.InfoContext(ctx, "Firecracker memory snapshot compression enabled", slog.String("codec", compressCodec.String()))
	}
	svc.throttleMemory = cgroup.PSIEnabled(cgroup.Root)
	_, cgroupKillErr := os.Stat(filepath.Join(cgroup.Root, "cgroup.kill"))
	svc.cgroupKillAvailable = cgroupKillErr == nil
	if !svc.throttleMemory {
		slog.WarnContext(ctx, "Kernel has no cgroup memory pressure (PSI), so actor cgroups get no memory limit")
	}

	pool := workerstats.Pool{Namespace: os.Getenv("POD_NAMESPACE"), Name: os.Getenv("WORKER_POOL_NAME")}
	if pool.Namespace == "" || pool.Name == "" {
		slog.WarnContext(ctx, "Worker pool unknown; usage records will name no pool", slog.Any("pool", pool))
	}
	usageStdout := workerstats.NewStdoutHandler(logWriter)
	defer usageStdout.Close()
	svc.usage = workerstats.NewUsageEmitter(lp, usageStdout, pool)
	defer workerstats.StartSampler(ctx, *usageSampleInterval, func(ctx context.Context) { svc.sweepUsage(ctx) })()
	if svc.throttleMemory {
		go svc.watchMemory(ctx)
	}

	svr := grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		grpc.UnaryInterceptor(ateinterceptors.InternalServerUnaryInterceptor),
	)
	ateworkerpb.RegisterWorkerServer(svr, svc)
	reflection.Register(svr)

	var sandboxRuntimes register.SandboxRuntimes
	readiness := &serverboot.Readiness{}
	readiness.AddCheck("registered", svc.epoch.Registered)
	readiness.AddCheck("sandbox-runtimes", sandboxRuntimes.Reported)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM)
	go func() {
		sig := <-sigCh
		slog.InfoContext(ctx, "Received signal; beginning graceful shutdown", slog.String("signal", sig.String()))
		readiness.MarkNotReady()
		svc.gracefulShutdown(context.Background())
		svr.GracefulStop()
	}()

	kvmTSCAttrs, err := probeKVMTSCRuntimeAttrs(ctx, hardware.ProbeKVMTSC)
	if err != nil {
		return fmt.Errorf("while probing KVM TSC capability: %w", err)
	}
	reportConfig := register.ReportConfig{
		SocketPath:           nodepath.WorkerSupportSocket,
		CredentialBundlePath: tunnelConfig.CredentialBundle,
		TrustBundlePath:      tunnelConfig.TrustBundle,
		AteletSPIFFEID:       tunnelConfig.BrokerIdentity,
		Actors:               *maxActors,
		PodIPs:               register.ParsePodIPs(*podIPs),
		MemoryReservedBytes:  workerMemoryReservedBytes(compressCodec),
		ActorOverhead:        actorOverhead,
		RuntimeAttributes:    kvmTSCAttrs,
		Capabilities:         []string{hardware.CapFirecrackerCPUTemplate, capFirecrackerCompressedMemory},
		SandboxClass:         string(atev1.SandboxClassMicroVM),
		RuntimesFile:         nodepath.WorkerSandboxRuntimesPath(*podUID),
	}
	if reporter, err := register.NewCrashReporter(reportConfig); err != nil {
		slog.ErrorContext(ctx, "Crashed actors will not be reported", slog.Any("err", err))
	} else {
		svc.crashReporter = reporter
	}
	go func() {
		err := register.Report(ctx, reportConfig, &svc.epoch, &sandboxRuntimes)
		if err != nil && ctx.Err() == nil {
			serverboot.Fatal(ctx, "Failed to register worker", err)
		}
	}()

	go serverboot.StartHealthServer(ctx, *readinessListenAddress, readiness)

	slog.InfoContext(ctx, "ateworker-firecracker serving", slog.String("socket", sockPath))
	if err := svr.Serve(lis); err != nil {
		return fmt.Errorf("while serving: %w", err)
	}
	return nil
}

type AteWorkerService struct {
	ateworkerpb.UnimplementedWorkerServer

	locks               *actorlock.Locks
	inFlight            *actorlock.InFlight
	crashReporter       crashReporter
	bootID              string
	shuttingDown        atomic.Bool
	epoch               register.Epoch
	podUID              string
	selfExe             string
	fcBinary            string
	snapshotStagingDir  string
	compressSnapshots   fc.CompressCodec
	guestDebug          bool
	disks               *diskStore
	snapshotWrites      chan struct{}
	borrow              *memborrow.Ledger
	throttleMemory      bool
	cgroupKillAvailable bool
	actorLogger         *actorlog.ActorLogger
	tunnel              *atunnel.Tunnel
	usage               *workerstats.UsageEmitter

	actorsMu   sync.RWMutex
	guestSlots chan struct{}
	actors     map[string]*hostedActor
	draining   int
	maxActors  int

	hostCPUMu        sync.Mutex
	hostCPUVendor    string
	hostCPUModel     string
	probeCPUIdentity func() (vendor, model string, err error)
}

var _ ateworkerpb.WorkerServer = (*AteWorkerService)(nil)

func NewService(
	podUID, fcBinary string,
	guestDebug bool,
	maxActors int,
	tunnel *atunnel.Tunnel,
	actorLogger *actorlog.ActorLogger,
	bootID string,
	disks *diskStore,
	opts ...ServiceOption,
) *AteWorkerService {
	selfExe, err := os.Executable()
	if err != nil || selfExe == "" {
		selfExe = os.Args[0]
	}
	s := &AteWorkerService{
		locks:            actorlock.New(),
		inFlight:         actorlock.NewInFlight(),
		actors:           map[string]*hostedActor{},
		guestSlots:       make(chan struct{}, statsFanOut),
		maxActors:        maxActors,
		podUID:           podUID,
		selfExe:          selfExe,
		fcBinary:         fcBinary,
		guestDebug:       guestDebug,
		disks:            disks,
		snapshotWrites:   make(chan struct{}, snapshotWriteSlots),
		tunnel:           tunnel,
		actorLogger:      actorLogger,
		bootID:           bootID,
		probeCPUIdentity: hardware.ProbeCPUIdentity,
	}
	for _, opt := range opts {
		opt(s)
	}
	s.borrow = &memborrow.Ledger{Unbooked: s.unbookedMemory}
	return s
}

// WithCompressMemorySnapshots configures userspace sparse compression for
// Firecracker MEMORY checkpoint memory-ranges files and bounds concurrent
// snapshot writes when compression is enabled.
func WithCompressMemorySnapshots(codec fc.CompressCodec) ServiceOption {
	return func(s *AteWorkerService) {
		s.compressSnapshots = codec
		if codec != fc.CodecNone {
			s.snapshotWrites = make(chan struct{}, compressedSnapshotWriteSlots)
		}
	}
}

func resolveCompressMemorySnapshots(flagVal string, flagChanged bool, envVal string) (fc.CompressCodec, error) {
	mode := flagVal
	if !flagChanged && strings.TrimSpace(envVal) != "" {
		mode = envVal
	}
	return fc.ParseCompressCodec(mode)
}

// beginRPC registers before checking the drain flag so shutdown cannot miss it.
func (s *AteWorkerService) beginRPC(actorUID, name string) (func(), error) {
	release := s.inFlight.Add(actorUID, name)
	if err := s.rejectIfDraining(); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

var supportedFidelities = []ateworkerpb.SnapshotFidelity{
	ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES,
	ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS,
	ateworkerpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
}

func validatePreviewGates(gates *preview.Gates) error {
	if gates != nil && gates.IsEnabled(preview.GateActorIPv6) {
		return fmt.Errorf("preview gate %q is not supported by %s", preview.GateActorIPv6, serviceName)
	}
	return nil
}

func validateFidelity(fidelity ateworkerpb.SnapshotFidelity) error {
	errs := resources.ValidateSnapshotFidelity(fidelity, supportedFidelities, field.NewPath("fidelity"))
	return resources.ToAPIError(errs)
}

func validateRuntimeAssetPaths(actorUID string, actorDirs *ateworkerpb.ActorDirs, paths map[string]string) error {
	root := actorDirs.GetSandboxAssetsDir()
	if errs := resources.ValidateSandboxAssetsDir(actorUID, root, field.NewPath("actor_dirs", "sandbox_assets_dir")); len(errs) > 0 {
		return resources.ToAPIError(errs)
	}
	var errs field.ErrorList
	for name, p := range paths {
		errs = append(errs, resources.ValidateRuntimeAssetPath(root, p, field.NewPath("runtime_asset_paths").Key(name))...)
	}
	return resources.ToAPIError(errs)
}

func (s *AteWorkerService) rejectIfDraining() error {
	if s.shuttingDown.Load() {
		return apierror.Unavailable("worker draining: not accepting new workloads")
	}
	return nil
}

func (s *AteWorkerService) deactivateTunnel(ctx context.Context, actor resources.ActorAttribution) error {
	if s.tunnel == nil {
		return nil
	}
	return s.tunnel.Deactivate(ctx, actor)
}

func (s *AteWorkerService) prepareEgress(ctx context.Context, actor resources.ActorAttribution, gw *ateworkerpb.EgressGateway) (*atunnel.ActorEgress, error) {
	if s.tunnel == nil {
		return nil, nil
	}
	return s.tunnel.PrepareEgress(ctx, actor, gw)
}

func (s *AteWorkerService) activateEgress(actor resources.ActorAttribution, egress *atunnel.ActorEgress) error {
	if s.tunnel == nil {
		return nil
	}
	return s.tunnel.ActivateEgress(actor, egress)
}

func (s *AteWorkerService) activateIngress(actor resources.ActorAttribution, dial func(context.Context, string, string) (net.Conn, error)) error {
	if s.tunnel == nil {
		return nil
	}
	return s.tunnel.ActivateIngress(actor, dial)
}
