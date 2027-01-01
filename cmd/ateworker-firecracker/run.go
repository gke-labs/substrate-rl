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

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"sync"
	"time"

	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/child"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/fc"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/kata"
	"go.ate.dev/substrate/cmd/ateworker-firecracker/internal/third_party/kata/agentpb"
	"go.ate.dev/substrate/internal/ateattr"
	"go.ate.dev/substrate/internal/ateworker/actornet"
	"go.ate.dev/substrate/internal/ateworker/cgroup"
	"go.ate.dev/substrate/internal/ateworkervalidation"
	"go.ate.dev/substrate/internal/imagecache"
	"go.ate.dev/substrate/internal/ocispec"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/resources"
	"go.ate.dev/substrate/internal/sizing"
	"go.ate.dev/substrate/internal/wakeupprobe"
	"golang.org/x/sys/unix"
)

const (
	assetFC                 = "firecracker"
	assetKernel             = "kata-kernel"
	assetImage              = "kata-image"
	assetJailer             = "jailer"
	minGuestMemMiB          = 128
	coldBootAttempts        = 2
	agentDialAttemptTimeout = 300 * time.Millisecond
	agentDialInterval       = 20 * time.Millisecond
)

var errGuestStopped = errors.New("micro-VM stopped before the kata-agent answered")

type actorBootParams struct {
	executionUID      string
	actorRef          resources.ActorRef
	actorUID          string
	actorDirs         *ateworkerpb.ActorDirs
	templateAtespace  string
	templateName      string
	containers        []*ateworkerpb.Container
	assetPaths        map[string]string
	egressGateway     *ateworkerpb.EgressGateway
	size              sizing.SandboxSize
	bookedMemoryBytes int64
	from              *restoreSource
}

func (p actorBootParams) attribution() resources.ActorAttribution {
	return resources.ActorAttribution{
		Ref:              p.actorRef,
		UID:              p.actorUID,
		TemplateAtespace: p.templateAtespace,
		TemplateName:     p.templateName,
	}
}

func workloadIDs(ctrs []actorContainer) []string {
	ids := make([]string, 0, len(ctrs))
	for _, c := range ctrs {
		ids = append(ids, c.id)
	}
	return ids
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func (s *AteWorkerService) resolveAssets(paths map[string]string) (fcBin, kernel, image string, err error) {
	kernel, image = paths[assetKernel], paths[assetImage]
	if kernel == "" || image == "" {
		return "", "", "", fmt.Errorf("ateworker-firecracker requires %q and %q asset paths", assetKernel, assetImage)
	}
	return firstNonEmpty(paths[assetFC], s.fcBinary), kernel, image, nil
}

func (s *AteWorkerService) RunWorkload(
	ctx context.Context,
	req *ateworkerpb.RunWorkloadRequest,
) (*ateworkerpb.RunWorkloadResponse, error) {
	if err := ateworkervalidation.ValidateRunWorkloadRequest(ctx, req); err != nil {
		return nil, err
	}
	epoch, err := s.epoch.Require()
	if err != nil {
		return nil, err
	}
	if err := validateRuntimeAssetPaths(req.GetActorUid(), req.GetActorDirs(), req.GetRuntimeAssetPaths()); err != nil {
		return nil, err
	}
	if !s.locks.Lock(ctx, req.GetActorUid()) {
		return nil, fmt.Errorf("gave up waiting for the actor's lock: %w", ctx.Err())
	}
	defer s.locks.Unlock(req.GetActorUid())

	p := bootParamsFromRequest(req)
	if err := s.runUnderActivation(ctx, rpcRunWorkload, p, false, "Actor starting", func(runCtx context.Context) error {
		return s.coldBootActorRetrying(runCtx, p)
	}); err != nil {
		return nil, err
	}
	s.actorLogger.EmitLifecycleLog(ctx, "Actor started", p.attribution())
	slog.InfoContext(ctx, "Actor started (firecracker)", slog.String("id", p.actorUID))
	return &ateworkerpb.RunWorkloadResponse{WorkerEpoch: epoch}, nil
}

type workloadBootRequest interface {
	GetAtespace() string
	GetActorName() string
	GetActorUid() string
	GetActorDirs() *ateworkerpb.ActorDirs
	GetActorTemplateAtespace() string
	GetActorTemplateName() string
	GetSpec() *ateworkerpb.WorkloadSpec
	GetRuntimeAssetPaths() map[string]string
	GetEgressGateway() *ateworkerpb.EgressGateway
	GetResources() *ateworkerpb.ResourceRequirements
}

func bootParamsFromRequest(req workloadBootRequest) actorBootParams {
	return actorBootParams{
		actorRef:          resources.ActorRef{Atespace: req.GetAtespace(), Name: req.GetActorName()},
		actorUID:          req.GetActorUid(),
		actorDirs:         req.GetActorDirs(),
		templateAtespace:  req.GetActorTemplateAtespace(),
		templateName:      req.GetActorTemplateName(),
		containers:        req.GetSpec().GetContainers(),
		assetPaths:        req.GetRuntimeAssetPaths(),
		egressGateway:     req.GetEgressGateway(),
		size:              sizing.FromResources(req.GetResources()),
		bookedMemoryBytes: sizing.BookedMemoryBytes(req.GetResources()),
	}
}

func (s *AteWorkerService) runUnderActivation(
	ctx context.Context,
	rpcName string,
	p actorBootParams,
	resumesGuest bool,
	startEvent string,
	fn func(context.Context) error,
) (retErr error) {
	release, err := s.beginRPC(p.actorUID, rpcName)
	if err != nil {
		return err
	}
	defer release()

	attr := p.attribution()
	if err := s.deactivateTunnel(ctx, attr); err != nil {
		return err
	}
	s.actorLogger.EmitLifecycleLog(ctx, startEvent, attr)
	if err := s.endPreviousActivation(ctx, attr.UID, p.actorDirs); err != nil {
		return err
	}
	if _, err := s.hostActor(ctx, attr, resumesGuest, p.bookedMemoryBytes, p.size.MemoryBytes); err != nil {
		return err
	}
	defer func() {
		if retErr != nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			_ = s.unhostActor(cleanupCtx, attr.UID)
		}
	}()
	if err := s.borrow.Wait(ctx); err != nil {
		return err
	}
	return fn(ctx)
}

func (s *AteWorkerService) coldBootActorRetrying(ctx context.Context, p actorBootParams) error {
	for attempt := 1; ; attempt++ {
		err := s.coldBootActor(ctx, p)
		if err == nil || attempt >= coldBootAttempts || !errors.Is(err, errGuestStopped) {
			return err
		}
		slog.WarnContext(ctx, "Micro-VM stopped before the kata-agent answered; retrying cold boot",
			slog.String("id", p.actorUID), slog.Int("attempt", attempt), slog.Any("err", err))
		if _, err := s.hostActor(ctx, p.attribution(), false, p.bookedMemoryBytes, p.size.MemoryBytes); err != nil {
			return err
		}
	}
}

func (s *AteWorkerService) coldBootActor(ctx context.Context, p actorBootParams) (retErr error) {
	fcBin, kernel, image, err := s.resolveAssets(p.assetPaths)
	if err != nil {
		return err
	}
	cpuConfig, err := s.resolveCPUConfig(ctx, p.assetPaths)
	if err != nil {
		return err
	}
	vcpus, memMiB, err := sizeGuestVM(p.size)
	if err != nil {
		return err
	}
	egress, err := s.prepareEgress(ctx, p.attribution(), p.egressGateway)
	if err != nil {
		return err
	}
	defer func() {
		if retErr != nil {
			s.cleanupFailedActivation(ctx, p.attribution(), p.actorDirs)
		}
	}()

	s.cleanupSandboxState(ctx, p.actorUID)
	if memDir := restoreMemDir(p.actorDirs.GetRootDir(), p.actorDirs.GetCheckpointDir()); memDir != "" {
		_ = os.RemoveAll(memDir)
	}
	if err := os.MkdirAll(kata.VMDir(p.actorUID), 0o700); err != nil {
		return fmt.Errorf("while creating VM dir: %w", err)
	}
	if err := s.activateEgress(p.attribution(), egress); err != nil {
		return err
	}

	ctrs, err := buildActorContainers(p.actorUID, p.actorDirs, p.containers)
	if err != nil {
		return err
	}
	if err := checkResourceEnvelope(ctrs, guestEnvelope{memMiB: memMiB, vcpus: vcpus}); err != nil {
		return err
	}
	// FORK-ONLY(substrate-rl): size writable ext4 disks from actor ephemeral_storage_bytes (substrate#3602).
	disks, err := s.disks.prepareActorDisksWithLimit(ctx, p.actorDirs, p.containers, p.size.EphemeralStorageBytes, p.from)
	if err != nil {
		return err
	}

	fcProc, apiSocket, ac, err := s.bootColdFirecrackerVM(ctx, p, fcBin, kernel, image, vcpus, memMiB, cpuConfig, disks)
	if err != nil {
		return err
	}
	defer func() {
		if retErr != nil {
			_ = ac.Close()
			fcProc.Stop()
		}
	}()

	vsockPath := kata.VsockSocketPath(p.actorUID)
	// Cold boot pushes initial SystemInfo before workload containers exist, so direct CopyFile is safe.
	syncer := newOptionalSystemInfoSyncer(p.actorDirs, p.containers, false)
	if err := s.startActorContainers(ctx, ac, p.actorUID, vsockPath, ctrs, disks, syncer); err != nil {
		return err
	}
	if err := wakeupprobe.WaitAll(ctx, p.containers, actornet.ActorVethIP, wakeupprobe.DialFunc(s.sandboxDialer(p.actorUID))); err != nil {
		return fmt.Errorf("while waiting for container wakeup probe: %w", err)
	}

	ra := &runningActor{
		snapshotStage: p.jailSnapshotStage(),
		jailUID:       jailUIDInt(p.actorUID),
		executionUID:  p.executionUID,
		fcProc:        fcProc,
		apiSocket:     apiSocket,
		disks:         disks,
		layout:        fcLayout{DriveIDs: disks.driveIDs(), PmemIDs: []string{fc.GuestImagePmemID}},
		memoryBytes:   p.bookedMemoryBytes,
		guestAgent:    ac,
		workloadIDs:   workloadIDs(ctrs),
	}
	return s.publishRunningActor(ctx, p, ra, ctrs, syncer)
}

func (s *AteWorkerService) bootColdFirecrackerVM(
	ctx context.Context,
	p actorBootParams,
	fcBin, kernel, image string,
	vcpus, memMiB int,
	cpuConfig json.RawMessage,
	disks *actorDisks,
) (_ *child.Process, _ string, _ *kata.AgentClient, retErr error) {
	leaf, err := cgroup.OpenActorLeaf(p.actorUID, p.size.MilliCPU, p.size.CPUWeight(), s.leafMemoryHigh(p.size.MemoryBytes))
	if err != nil {
		return nil, "", nil, err
	}
	defer leaf.Close()
	jail, err := newJailLaunch(p.assetPaths[assetJailer], p.actorUID, p.actorDirs.GetRootDir(), p.actorDirs.GetCheckpointDir(), rootfsUpperDir(p.actorDirs), kernel, image, "", "", disks.drivePaths())
	if err != nil {
		return nil, "", nil, err
	}
	tapUID, tapGID := jail.owner(p.actorUID)
	if err := setupActorTap(ctx, s.sandboxNetNS(p.actorUID), tapUID, tapGID); err != nil {
		return nil, "", nil, fmt.Errorf("while building tap: %w", err)
	}

	fcProc, client, apiSocket, err := launchFirecracker(ctx, s.selfExe, fcBin, p.actorUID, s.sandboxNetNS(p.actorUID), leaf.SysProcAttr(), jail)
	if err != nil {
		return nil, "", nil, fmt.Errorf("while launching firecracker: %w", err)
	}
	ac, err := s.configureAndDialColdVM(ctx, p.actorUID, fcProc, client, kernel, image, vcpus, memMiB, cpuConfig, disks)
	if err != nil {
		return nil, "", nil, err
	}
	return fcProc, apiSocket, ac, nil
}

func (s *AteWorkerService) configureAndDialColdVM(
	ctx context.Context,
	actorUID string,
	fcProc *child.Process,
	client *fc.Client,
	kernel, image string,
	vcpus, memMiB int,
	cpuConfig json.RawMessage,
	disks *actorDisks,
) (_ *kata.AgentClient, retErr error) {
	defer func() {
		if retErr != nil {
			fcProc.Stop()
		}
	}()

	vsockPath := kata.VsockSocketPath(actorUID)
	pmems := []fc.Pmem{{ID: fc.GuestImagePmemID, PathOnHost: image, RootDevice: false, ReadOnly: true}}
	if err := client.ConfigureAndStart(ctx, fc.BootConfig{
		Kernel:    kernel,
		BootArgs:  bootArgs(s.kernelParams(), s.guestDebug),
		VCPUs:     vcpus,
		MemMiB:    memMiB,
		CPUConfig: cpuConfig,
		Pmems:     pmems,
		Drives:    disks.fcDrives(),
		TapName:   actorTapName,
		GuestMAC:  actorGuestMAC,
		VsockPath: vsockPath,
		Balloon:   defaultBalloonConfig(),
		Serial:    defaultSerialConfig(actorUID),
	}); err != nil {
		return nil, fmt.Errorf("while starting firecracker VM: %w", err)
	}

	ac, err := dialBootedAgent(ctx, actorUID, vsockPath, fcProc.Done())
	if err != nil {
		return nil, err
	}
	return ac, nil
}

func (s *AteWorkerService) publishRunningActor(
	ctx context.Context,
	p actorBootParams,
	ra *runningActor,
	ctrs []actorContainer,
	syncer *systemInfoSyncer,
) error {
	if err := s.activateIngress(p.attribution(), s.sandboxDialer(p.actorUID)); err != nil {
		return err
	}
	if syncer != nil {
		ra.stopSysInfo = sync.OnceFunc(syncer.StartWatcher(context.Background(), ra.guestAgent))
	}
	s.armMemoryGuard(ra, p.size.MemoryBytes)
	s.setRunningVM(p.actorUID, ra)
	go s.watchVM(p.attribution(), p.actorDirs, ra)

	attr := p.attribution()
	for _, c := range ctrs {
		s.startActorLogForwarding(ra.guestAgent, attr, c.id, c.name)
	}
	s.setGuestStats(p.actorUID, &guestStatsTarget{actorUID: p.actorUID, agent: ra.guestAgent, workloadIDs: ra.workloadIDs})
	if hosted := s.lookupActor(p.actorUID); hosted != nil {
		go s.recordInitial(context.WithoutCancel(ctx), hosted)
	}
	return nil
}

func (s *AteWorkerService) cleanupFailedActivation(
	ctx context.Context,
	attr resources.ActorAttribution,
	actorDirs *ateworkerpb.ActorDirs,
) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := s.deactivateTunnel(cleanupCtx, attr); err != nil {
		slog.WarnContext(cleanupCtx, "Failed to deactivate actor networking after failure", slog.Any("err", err))
	}
	s.cleanupSandboxState(cleanupCtx, attr.UID)
	if err := os.RemoveAll(rootfsUpperDir(actorDirs)); err != nil {
		slog.WarnContext(cleanupCtx, "Failed to remove rootfs upper dir after failure", slog.Any("err", err))
	}
	if stageDir := snapshotStageDir(actorDirs.GetRootDir(), actorDirs.GetCheckpointDir()); stageDir != "" {
		if err := os.RemoveAll(stageDir); err != nil {
			slog.WarnContext(cleanupCtx, "Failed to remove snapshot stage dir after failure", slog.Any("err", err))
		}
	}
	if memDir := restoreMemDir(actorDirs.GetRootDir(), actorDirs.GetCheckpointDir()); memDir != "" {
		if err := os.RemoveAll(memDir); err != nil {
			slog.WarnContext(cleanupCtx, "Failed to remove restore memory dir after failure", slog.Any("err", err))
		}
	}
	if err := imagecache.UnmountAllUnder(actorDirs.GetOciBundleDir()); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.WarnContext(cleanupCtx, "Failed to unmount bundle rootfs overlays after failure", slog.Any("err", err))
	}
}

func newOptionalSystemInfoSyncer(actorDirs *ateworkerpb.ActorDirs, containers []*ateworkerpb.Container, inPlace bool) *systemInfoSyncer {
	if !hasSystemInfoVolumes(containers) {
		return nil
	}
	return newSystemInfoSyncer(actorDirs.GetSystemInfoVolumeRootsDir(), systemInfoVolumeNames(containers), inPlace)
}

func buildActorContainers(
	actorUID string,
	actorDirs *ateworkerpb.ActorDirs,
	containers []*ateworkerpb.Container,
) ([]actorContainer, error) {
	if err := ocispec.CheckPrivileged(containers); err != nil {
		return nil, err
	}
	// FORK-ONLY(substrate-rl): rootless engines.
	if err := ocispec.CheckRootlessEngine(containers); err != nil {
		return nil, err
	}
	ctrs := make([]actorContainer, len(containers))
	for i, c := range containers {
		cn := c.GetName()
		bundle := ociBundlePath(actorDirs, cn)
		spec := ocispec.Build(ocispec.Options{ActorUID: actorUID, ActorDirs: actorDirs, Container: c})
		if err := ocispec.ShapeMicroVM(spec, ocispec.MicroVMOptions{ActorDirs: actorDirs, ContainerName: cn, Privileged: c.GetContainerSpec().GetPrivileged(), UnmaskedProcMount: c.GetContainerSpec().GetUnmaskedProcMount() /* FORK-ONLY(substrate-rl) */}); err != nil {
			return nil, fmt.Errorf("while shaping the OCI spec for %q: %w", cn, err)
		}
		stripMissingFirecrackerMasks(spec)
		ctrs[i] = actorContainer{
			name:   cn,
			id:     ocispec.GuestContainerID(cn),
			bundle: bundle,
			spec:   spec,
		}
	}
	return ctrs, nil
}

func (s *AteWorkerService) kernelParams() string {
	kparams := kata.BaseKernelParams
	if s.guestDebug {
		kparams = kata.WithAgentDebug(kparams)
	}
	return kparams
}

func sizeGuestVM(sz sizing.SandboxSize) (vcpus, memMiB int, err error) {
	vcpus = sz.VCPUs()
	if vcpus == 0 {
		return 0, 0, errors.New("actor has no cpu limit to size the micro-VM's vCPUs")
	}
	memMiB, err = resolveGuestMemMiB(sz.MemoryBytes)
	return vcpus, memMiB, err
}

func resolveGuestMemMiB(declaredBytes int64) (int, error) {
	if declaredBytes <= 0 {
		return 0, errors.New("actor has no memory limit to size the micro-VM's RAM")
	}
	m := int(declaredBytes / (1024 * 1024))
	if m < minGuestMemMiB {
		return 0, fmt.Errorf("actor memory limit %dMiB is too small for a microVM, the minimum is %dMiB",
			m, minGuestMemMiB)
	}
	return m, nil
}

func (s *AteWorkerService) startActorContainers(
	ctx context.Context,
	ac *kata.AgentClient,
	id, vsockPath string,
	ctrs []actorContainer,
	disks *actorDisks,
	syncer *systemInfoSyncer,
) error {
	sbCtx, sbCancel := context.WithTimeout(ctx, 20*time.Second)
	err := ac.CreateSandbox(sbCtx, &agentpb.CreateSandboxRequest{
		Hostname:     ctrs[0].spec.Hostname,
		SandboxId:    id,
		Storages:     disks.guestMounts(syncer != nil),
		SandboxPidns: false,
	})
	sbCancel()
	if err != nil {
		return fmt.Errorf("while creating agent sandbox: %w", err)
	}

	mtu := uint64(actorTapMTUOf(ctx, s.sandboxNetNS(id), actorTapName))
	netCtx, netCancel := context.WithTimeout(ctx, 20*time.Second)
	err = configureGuestNetwork(netCtx, ac, mtu)
	netCancel()
	if err != nil {
		return fmt.Errorf("while configuring guest network: %w", err)
	}
	if syncer != nil {
		if err := syncer.Sync(ctx, ac); err != nil {
			return fmt.Errorf("while syncing system-info into guest: %w", err)
		}
	}
	for _, c := range ctrs {
		if extraDirs := disks.providerExtraDirs[c.name]; len(extraDirs) > 0 {
			if err := ensureProviderExtraDirs(ctx, ac, c.id, extraDirs); err != nil {
				return fmt.Errorf("while creating extra dirs for rootfs container %q: %w", c.name, err)
			}
		}
		cCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := ac.StartRootfsContainer(cCtx, c.id, c.spec)
		cancel()
		if err != nil {
			if s.guestDebug {
				dump := kata.DebugConsoleDump(ctx, vsockPath,
					"ls -la /run/kata-containers/shared/containers/ 2>&1 | head -40; grep -E 'kata|erofs|ext4|overlay' /proc/mounts 2>&1")
				slog.ErrorContext(ctx, "rootfs container failed; dump", slog.String("container", c.name), slog.String("dump", dump))
			}
			return fmt.Errorf("while starting rootfs container %q: %w", c.name, err)
		}
	}
	return nil
}

func configureGuestNetwork(ctx context.Context, ac *kata.AgentClient, mtu uint64) error {
	if err := ac.UpdateInterface(ctx, &agentpb.Interface{
		Device: actornet.ActorVethName,
		Name:   actornet.ActorVethName,
		HwAddr: actorGuestMAC,
		Mtu:    mtu,
		IPAddresses: []*agentpb.IPAddress{
			{Family: agentpb.IPFamily_v4, Address: actornet.ActorVethIP, Mask: "30"},
		},
	}); err != nil {
		return err
	}
	if err := ac.UpdateRoutes(ctx, []*agentpb.Route{
		{Dest: actornet.ActorVethSubnet, Device: actornet.ActorVethName, Scope: uint32(unix.RT_SCOPE_LINK), Family: agentpb.IPFamily_v4},
		{Dest: "", Gateway: actornet.ActorVethGateway, Device: actornet.ActorVethName, Family: agentpb.IPFamily_v4},
	}); err != nil {
		return err
	}
	return ac.AddARPNeighbors(ctx, []*agentpb.ARPNeighbor{{
		ToIPAddress: &agentpb.IPAddress{Family: agentpb.IPFamily_v4, Address: actornet.ActorVethGateway},
		Device:      actornet.ActorVethName,
		Lladdr:      gatewayMAC,
		State:       0x80, // NUD_PERMANENT
	}})
}

func (s *AteWorkerService) startActorLogForwarding(
	ac *kata.AgentClient,
	a resources.ActorAttribution,
	streamID, containerName string,
) {
	go s.actorLogger.WrapContainerLogs(kata.NewStdioReader(context.Background(), ac, streamID, streamID, false), a, containerName, ateattr.LogIostreamStdout)
	go s.actorLogger.WrapContainerLogs(kata.NewStdioReader(context.Background(), ac, streamID, streamID, true), a, containerName, ateattr.LogIostreamStderr)
}

func dialBootedAgent(ctx context.Context, actorUID, vsockPath string, stopped <-chan struct{}) (*kata.AgentClient, error) {
	if err := waitForVsock(ctx, vsockPath, 15*time.Second, stopped); err != nil {
		logGuestBootDiagnostics(ctx, actorUID)
		return nil, err
	}
	ac, err := dialAgentRetry(ctx, vsockPath, 60*time.Second, stopped)
	if err != nil {
		logGuestBootDiagnostics(ctx, actorUID)
		return nil, fmt.Errorf("while dialing kata-agent: %w", err)
	}
	return ac, nil
}

func waitForVsock(ctx context.Context, vsockPath string, timeout time.Duration, stopped <-chan struct{}) error {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(vsockPath); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("kata-agent vsock socket %q did not appear", vsockPath)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-stopped:
			return fmt.Errorf("%w: firecracker exited before creating %q", errGuestStopped, vsockPath)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// dialAgentRetry polls DialAgent and selects on stopped so a crashed Firecracker
// fails fast even though Firecracker does not unlink its vsock UDS on exit.
func dialAgentRetry(
	ctx context.Context,
	vsockPath string,
	timeout time.Duration,
	stopped <-chan struct{},
) (*kata.AgentClient, error) {
	return dialAgentRetrySchedule(ctx, vsockPath, timeout, stopped, []time.Duration{agentDialAttemptTimeout}, agentDialInterval)
}

func dialAgentRetrySchedule(
	ctx context.Context,
	vsockPath string,
	timeout time.Duration,
	stopped <-chan struct{},
	attemptTimeouts []time.Duration,
	interval time.Duration,
) (*kata.AgentClient, error) {
	return dialAgentRetryScheduleWith(ctx, vsockPath, timeout, stopped, attemptTimeouts, interval, func(dctx context.Context) (*kata.AgentClient, error) {
		return kata.DialAgent(dctx, vsockPath)
	})
}

func dialAgentRetryScheduleWith(
	ctx context.Context,
	vsockPath string,
	timeout time.Duration,
	stopped <-chan struct{},
	attemptTimeouts []time.Duration,
	interval time.Duration,
	dial func(context.Context) (*kata.AgentClient, error),
) (*kata.AgentClient, error) {
	deadline := time.Now().Add(timeout)
	var lastErr error
	attempt := 0
	for {
		select {
		case <-stopped:
			return nil, fmt.Errorf("%w (firecracker process exited): %v", errGuestStopped, lastErr)
		default:
		}
		perAttempt := agentDialAttemptTimeout
		if len(attemptTimeouts) > 0 {
			idx := min(attempt, len(attemptTimeouts)-1)
			perAttempt = attemptTimeouts[idx]
		}
		attempt++
		dctx, cancel := context.WithTimeout(ctx, perAttempt)
		ac, err := dial(dctx)
		cancel()
		if err == nil {
			return ac, nil
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w (vsock %q missing): %w", errGuestStopped, vsockPath, err)
		}
		lastErr = err
		if time.Now().After(deadline) {
			return nil, lastErr
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-stopped:
			return nil, fmt.Errorf("%w (firecracker process exited): %w", errGuestStopped, lastErr)
		case <-time.After(interval):
		}
	}
}

func logGuestBootDiagnostics(ctx context.Context, actorUID string) {
	b, err := os.ReadFile(kata.ConsoleLogPath(actorUID))
	if err != nil || len(b) == 0 {
		return
	}
	tail := string(b)
	if len(tail) > 3000 {
		tail = tail[len(tail)-3000:]
	}
	slog.ErrorContext(ctx, "agent dial failed; guest boot diagnostics",
		slog.String("actorUID", actorUID), slog.String("tail", tail))
}
