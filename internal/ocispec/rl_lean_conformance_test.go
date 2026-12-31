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

// FORK-ONLY(substrate-rl): checks internal/ocispec, internal/preview, and
// internal/resources capability validation against the Lean 4 PrivilegeModel
// golden table and live trace_check oracle.

package ocispec

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opencontainers/runtime-spec/specs-go"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/resources"
	"go.ate.dev/substrate/internal/sizing"
	"google.golang.org/grpc/codes"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"pgregory.net/rapid"
)

const (
	leanPrivilegeGoldenPath = "testdata/rl_privilege_model.golden.json"
	leanOracleTimeout       = 60 * time.Second
)

type leanKV struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type leanCapAdjust struct {
	Add  []string `json:"add"`
	Drop []string `json:"drop"`
}

type leanCapValidationCase struct {
	Name      string `json:"name"`
	ValidAdd  bool   `json:"valid_add"`
	ValidDrop bool   `json:"valid_drop"`
}

type leanResolveCapCase struct {
	Label        string         `json:"label"`
	Capabilities *leanCapAdjust `json:"capabilities,omitempty"`
	Valid        bool           `json:"valid"`
	ValidAdd     bool           `json:"valid_add"`
	ValidDrop    bool           `json:"valid_drop"`
	Resolved     []string       `json:"resolved"`
}

type leanKnownGate struct {
	Name        string `json:"name"`
	ClientOptIn bool   `json:"client_opt_in"`
}

type leanGateProbe struct {
	Gate            string `json:"gate"`
	Enabled         bool   `json:"enabled"`
	EnabledOptedIn  bool   `json:"enabled_opted_in"`
	EnabledOptedOut bool   `json:"enabled_opted_out"`
}

type leanParseGateCase struct {
	Label   string          `json:"label"`
	Values  []string        `json:"values"`
	OK      bool            `json:"ok"`
	Enabled []string        `json:"enabled,omitempty"`
	Probes  []leanGateProbe `json:"probes,omitempty"`
}

type leanWorkerContainer struct {
	Privileged        bool `json:"privileged"`
	UnmaskedProcMount bool `json:"unmasked_proc_mount"`
}

type leanWorkerCheckCase struct {
	Label               string                `json:"label"`
	Runtime             string                `json:"runtime"`
	Lifecycle           string                `json:"lifecycle"`
	Containers          []leanWorkerContainer `json:"containers"`
	CheckPrivileged     string                `json:"check_privileged"`
	RejectPrivileged    string                `json:"reject_privileged"`
	CheckRootlessEngine string                `json:"check_rootless_engine"`
	WorkerCheck         string                `json:"worker_check"`
	Allowed             bool                  `json:"allowed"`
}

type leanActorDirs struct {
	OciBundleDir  string `json:"oci_bundle_dir"`
	DurableDir    string `json:"durable_dir"`
	SystemInfoDir string `json:"system_info_dir"`
	ExternalDir   string `json:"external_dir"`
}

type leanVolumeMount struct {
	Name      string `json:"name"`
	MountPath string `json:"mount_path"`
}

type leanBuildInput struct {
	ActorDirs        leanActorDirs     `json:"actor_dirs"`
	ContainerName    string            `json:"container_name"`
	Caps             []string          `json:"caps"`
	DurableMounts    []leanVolumeMount `json:"durable_mounts"`
	ExternalMounts   []leanVolumeMount `json:"external_mounts"`
	SystemInfoMounts []leanVolumeMount `json:"system_info_mounts"`
	ImageMounts      []leanVolumeMount `json:"image_mounts"`
}

type leanMount struct {
	Destination string   `json:"destination"`
	Type        string   `json:"type"`
	Source      string   `json:"source"`
	Options     []string `json:"options"`
}

type leanDevice struct {
	Path     string  `json:"path"`
	Type     string  `json:"type"`
	Major    int64   `json:"major"`
	Minor    int64   `json:"minor"`
	FileMode *uint32 `json:"file_mode,omitempty"`
}

type leanDeviceCgroup struct {
	Allow  bool   `json:"allow"`
	Type   string `json:"type"`
	Major  *int64 `json:"major,omitempty"`
	Minor  *int64 `json:"minor,omitempty"`
	Access string `json:"access"`
}

type leanLinuxCaps struct {
	Bounding    []string `json:"bounding"`
	Effective   []string `json:"effective"`
	Permitted   []string `json:"permitted"`
	Inheritable []string `json:"inheritable"`
	Ambient     []string `json:"ambient"`
}

type leanProcessSpec struct {
	Caps *leanLinuxCaps `json:"caps,omitempty"`
}

type leanOciSpec struct {
	Process       *leanProcessSpec   `json:"process,omitempty"`
	Mounts        []leanMount        `json:"mounts"`
	MaskedPaths   []string           `json:"masked_paths"`
	ReadonlyPaths []string           `json:"readonly_paths"`
	Devices       []leanDevice       `json:"devices"`
	DeviceCgroups []leanDeviceCgroup `json:"device_cgroups"`
	Sysctls       []leanKV           `json:"sysctls"`
	CgroupsPath   string             `json:"cgroups_path"`
}

type leanOciConstants struct {
	GuestSharedDir       string             `json:"guest_shared_dir"`
	SandboxID            string             `json:"sandbox_id"`
	MaskedDirsAmd64      []string           `json:"masked_dirs_amd64"`
	MaskedDirsOther      []string           `json:"masked_dirs_other"`
	MaskedFiles          []string           `json:"masked_files"`
	ReadonlyPaths        []string           `json:"readonly_paths"`
	DefaultDeviceCgroups []leanDeviceCgroup `json:"default_device_cgroups"`
	SystemMounts         []leanMount        `json:"system_mounts"`
	TunDevice            leanDevice         `json:"tun_device"`
	FuseDevice           leanDevice         `json:"fuse_device"`
	SandboxSpec          leanOciSpec        `json:"sandbox_spec"`
}

type leanBuildCase struct {
	Label    string         `json:"label"`
	Input    leanBuildInput `json:"input"`
	Expected leanOciSpec    `json:"expected"`
}

type leanShapeGVisorCase struct {
	Label         string      `json:"label"`
	Spec          leanOciSpec `json:"spec"`
	ActorUID      string      `json:"actor_uid"`
	ContainerName string      `json:"container_name"`
	MemoryBytes   int64       `json:"memory_bytes"`
	Expected      leanOciSpec `json:"expected"`
}

type leanShapeMicroVMCase struct {
	Label               string       `json:"label"`
	Arch                string       `json:"arch"`
	Spec                leanOciSpec  `json:"spec"`
	ContainerName       string       `json:"container_name"`
	Privileged          bool         `json:"privileged"`
	UnmaskedProcMount   bool         `json:"unmasked_proc_mount"`
	OK                  bool         `json:"ok"`
	Expected            *leanOciSpec `json:"expected,omitempty"`
	ExpectedFirecracker *leanOciSpec `json:"expected_firecracker,omitempty"`
}

type leanPrivilegeGolden struct {
	SchemaVersion          int                     `json:"schema_version"`
	AllCapabilities        []string                `json:"all_capabilities"`
	AllCapShortNames       []string                `json:"all_cap_short_names"`
	DefaultCapNames        []string                `json:"default_cap_names"`
	AllowedAddCapNames     []string                `json:"allowed_add_cap_names"`
	CapValidationCases     []leanCapValidationCase `json:"cap_validation_cases"`
	ResolveCapCases        []leanResolveCapCase    `json:"resolve_cap_cases"`
	KnownGates             []leanKnownGate         `json:"known_gates"`
	ParseGateCases         []leanParseGateCase     `json:"parse_gate_cases"`
	TemplateAdmissionCases json.RawMessage         `json:"template_admission_cases"`
	WorkerCheckCases       []leanWorkerCheckCase   `json:"worker_check_cases"`
	ActorDirs              leanActorDirs           `json:"actor_dirs"`
	OciConstants           leanOciConstants        `json:"oci_constants"`
	BuildCases             []leanBuildCase         `json:"build_cases"`
	ShapeGVisorCases       []leanShapeGVisorCase   `json:"shape_gvisor_cases"`
	ShapeMicroVMCases      []leanShapeMicroVMCase  `json:"shape_microvm_cases"`
	GPUConstants           json.RawMessage         `json:"gpu_constants"`
	GPUCountCases          json.RawMessage         `json:"gpu_count_cases"`
	GPUOptInCases          json.RawMessage         `json:"gpu_opt_in_cases"`
	GPUPolicyCases         json.RawMessage         `json:"gpu_policy_cases"`
}

func loadLeanPrivilegeGolden(t *testing.T) leanPrivilegeGolden {
	t.Helper()
	raw, err := os.ReadFile(leanPrivilegeGoldenPath)
	if err != nil {
		t.Fatalf("read %s: %v", leanPrivilegeGoldenPath, err)
	}
	var g leanPrivilegeGolden
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		t.Fatalf("decode %s: %v", leanPrivilegeGoldenPath, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		t.Fatalf("decode %s: unexpected trailing JSON (err=%v)", leanPrivilegeGoldenPath, err)
	}
	if g.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", g.SchemaVersion)
	}
	if len(g.CapValidationCases) == 0 || len(g.ResolveCapCases) == 0 ||
		len(g.KnownGates) == 0 || len(g.ParseGateCases) == 0 ||
		len(g.WorkerCheckCases) == 0 || len(g.BuildCases) == 0 ||
		len(g.ShapeGVisorCases) == 0 || len(g.ShapeMicroVMCases) == 0 {
		t.Fatalf("golden table %s has an empty case slice", leanPrivilegeGoldenPath)
	}
	return g
}

func nonNilStrings(xs []string) []string {
	if len(xs) == 0 {
		return []string{}
	}
	return slices.Clone(xs)
}

func toProtoActorDirs(d leanActorDirs) *ateworkerpb.ActorDirs {
	return &ateworkerpb.ActorDirs{
		RootDir:                   "/node/actors/a",
		OciBundleDir:              d.OciBundleDir,
		DurableDirVolumeMountsDir: d.DurableDir,
		SystemInfoVolumeRootsDir:  d.SystemInfoDir,
		ExternalVolumeMountsDir:   d.ExternalDir,
	}
}

func toProtoVolMounts(xs []leanVolumeMount) []*ateworkerpb.VolumeMount {
	out := make([]*ateworkerpb.VolumeMount, len(xs))
	for i, v := range xs {
		out[i] = &ateworkerpb.VolumeMount{Name: v.Name, MountPath: v.MountPath}
	}
	return out
}

func toProtoWorkerContainers(xs []leanWorkerContainer) []*ateworkerpb.Container {
	out := make([]*ateworkerpb.Container, len(xs))
	for i, c := range xs {
		out[i] = &ateworkerpb.Container{
			Name: fmt.Sprintf("c%d", i),
			ContainerSpec: &ateworkerpb.ContainerSpec{
				Privileged:        c.Privileged,
				UnmaskedProcMount: c.UnmaskedProcMount,
			},
		}
	}
	return out
}

func checkResultName(err error) string {
	if err == nil {
		return "ok"
	}
	switch apierror.Code(err) {
	case codes.InvalidArgument:
		return "invalid_argument"
	case codes.FailedPrecondition:
		return "failed_precondition"
	default:
		return "unexpected:" + apierror.Code(err).String()
	}
}

// goWorkerCheck exercises the ocispec helper composition for a runtime class.
// It is helper-level only: it does not invoke worker RunWorkload or
// RestoreWorkload handlers or verify their call-site wiring (tracked separately
// via _fork/formal/modeled-code.json).
func goWorkerCheck(rt string, ctrs []*ateworkerpb.Container) string {
	switch rt {
	case "gvisor":
		return checkResultName(RejectPrivileged(ctrs))
	case "microvm", "firecracker":
		if err := CheckPrivileged(ctrs); err != nil {
			return checkResultName(err)
		}
		return checkResultName(CheckRootlessEngine(ctrs))
	default:
		return "unknown_runtime:" + rt
	}
}

func leanSpecFromGo(s *specs.Spec) leanOciSpec {
	out := leanOciSpec{
		Mounts:        make([]leanMount, len(s.Mounts)),
		MaskedPaths:   []string{},
		ReadonlyPaths: []string{},
		Devices:       []leanDevice{},
		DeviceCgroups: []leanDeviceCgroup{},
		Sysctls:       []leanKV{},
	}
	if s.Process != nil {
		ps := &leanProcessSpec{}
		if c := s.Process.Capabilities; c != nil {
			ps.Caps = &leanLinuxCaps{
				Bounding:    nonNilStrings(c.Bounding),
				Effective:   nonNilStrings(c.Effective),
				Permitted:   nonNilStrings(c.Permitted),
				Inheritable: nonNilStrings(c.Inheritable),
				Ambient:     nonNilStrings(c.Ambient),
			}
		}
		out.Process = ps
	}
	for i, m := range s.Mounts {
		out.Mounts[i] = leanMount{
			Destination: m.Destination,
			Type:        m.Type,
			Source:      m.Source,
			Options:     nonNilStrings(m.Options),
		}
	}
	if l := s.Linux; l != nil {
		out.MaskedPaths = nonNilStrings(l.MaskedPaths)
		out.ReadonlyPaths = nonNilStrings(l.ReadonlyPaths)
		out.CgroupsPath = l.CgroupsPath
		out.Devices = make([]leanDevice, len(l.Devices))
		for i, d := range l.Devices {
			var fm *uint32
			if d.FileMode != nil {
				v := uint32(*d.FileMode)
				fm = &v
			}
			out.Devices[i] = leanDevice{
				Path:     d.Path,
				Type:     d.Type,
				Major:    d.Major,
				Minor:    d.Minor,
				FileMode: fm,
			}
		}
		if l.Resources != nil {
			out.DeviceCgroups = leanDeviceCgroupsFromGo(l.Resources.Devices)
		}
		for _, k := range slices.Sorted(maps.Keys(l.Sysctl)) {
			out.Sysctls = append(out.Sysctls, leanKV{Key: k, Value: l.Sysctl[k]})
		}
	}
	return out
}

func leanDeviceCgroupsFromGo(ds []specs.LinuxDeviceCgroup) []leanDeviceCgroup {
	out := make([]leanDeviceCgroup, len(ds))
	for i, d := range ds {
		var maj, minP *int64
		if d.Major != nil {
			v := *d.Major
			maj = &v
		}
		if d.Minor != nil {
			v := *d.Minor
			minP = &v
		}
		out[i] = leanDeviceCgroup{
			Allow:  d.Allow,
			Type:   d.Type,
			Major:  maj,
			Minor:  minP,
			Access: d.Access,
		}
	}
	return out
}

func goSpecFromLean(ls leanOciSpec, omitEmptyLinux, emptyResources bool) *specs.Spec {
	s := &specs.Spec{
		Mounts: make([]specs.Mount, len(ls.Mounts)),
	}
	if ls.Process != nil {
		s.Process = &specs.Process{}
		if c := ls.Process.Caps; c != nil {
			s.Process.Capabilities = &specs.LinuxCapabilities{
				Bounding:    slices.Clone(c.Bounding),
				Effective:   slices.Clone(c.Effective),
				Permitted:   slices.Clone(c.Permitted),
				Inheritable: slices.Clone(c.Inheritable),
				Ambient:     slices.Clone(c.Ambient),
			}
		}
	}
	for i, m := range ls.Mounts {
		s.Mounts[i] = specs.Mount{
			Destination: m.Destination,
			Type:        m.Type,
			Source:      m.Source,
			Options:     slices.Clone(m.Options),
		}
	}
	linuxEmpty := len(ls.MaskedPaths) == 0 && len(ls.ReadonlyPaths) == 0 &&
		len(ls.Devices) == 0 && len(ls.DeviceCgroups) == 0 &&
		len(ls.Sysctls) == 0 && ls.CgroupsPath == ""
	if omitEmptyLinux && !emptyResources && linuxEmpty {
		return s
	}
	l := &specs.Linux{
		MaskedPaths:   slices.Clone(ls.MaskedPaths),
		ReadonlyPaths: slices.Clone(ls.ReadonlyPaths),
		CgroupsPath:   ls.CgroupsPath,
	}
	for _, d := range ls.Devices {
		var fm *os.FileMode
		if d.FileMode != nil {
			v := os.FileMode(*d.FileMode)
			fm = &v
		}
		l.Devices = append(l.Devices, specs.LinuxDevice{
			Path:     d.Path,
			Type:     d.Type,
			Major:    d.Major,
			Minor:    d.Minor,
			FileMode: fm,
		})
	}
	if len(ls.DeviceCgroups) > 0 {
		l.Resources = &specs.LinuxResources{
			Devices: make([]specs.LinuxDeviceCgroup, len(ls.DeviceCgroups)),
		}
		for i, d := range ls.DeviceCgroups {
			var maj, minP *int64
			if d.Major != nil {
				v := *d.Major
				maj = &v
			}
			if d.Minor != nil {
				v := *d.Minor
				minP = &v
			}
			l.Resources.Devices[i] = specs.LinuxDeviceCgroup{
				Allow:  d.Allow,
				Type:   d.Type,
				Major:  maj,
				Minor:  minP,
				Access: d.Access,
			}
		}
	} else if emptyResources {
		l.Resources = &specs.LinuxResources{}
	}
	if len(ls.Sysctls) > 0 {
		l.Sysctl = make(map[string]string, len(ls.Sysctls))
		for _, kv := range ls.Sysctls {
			l.Sysctl[kv.Key] = kv.Value
		}
	}
	s.Linux = l
	return s
}

func normalizeLeanSpec(s leanOciSpec) leanOciSpec {
	s.MaskedPaths = nonNilStrings(s.MaskedPaths)
	s.ReadonlyPaths = nonNilStrings(s.ReadonlyPaths)
	if s.Mounts == nil {
		s.Mounts = []leanMount{}
	}
	for i := range s.Mounts {
		s.Mounts[i].Options = nonNilStrings(s.Mounts[i].Options)
	}
	if s.Devices == nil {
		s.Devices = []leanDevice{}
	}
	if s.DeviceCgroups == nil {
		s.DeviceCgroups = []leanDeviceCgroup{}
	}
	if s.Sysctls == nil {
		s.Sysctls = []leanKV{}
	} else {
		s.Sysctls = slices.Clone(s.Sysctls)
		slices.SortFunc(s.Sysctls, func(a, b leanKV) int {
			return strings.Compare(a.Key, b.Key)
		})
	}
	if s.Process != nil && s.Process.Caps != nil {
		c := *s.Process.Caps
		c.Bounding = nonNilStrings(c.Bounding)
		c.Effective = nonNilStrings(c.Effective)
		c.Permitted = nonNilStrings(c.Permitted)
		c.Inheritable = nonNilStrings(c.Inheritable)
		c.Ambient = nonNilStrings(c.Ambient)
		s.Process = &leanProcessSpec{Caps: &c}
	}
	return s
}

func assertLeanSpecEqual(tb rapid.TB, label string, got, want leanOciSpec) {
	tb.Helper()
	ng := normalizeLeanSpec(got)
	nw := normalizeLeanSpec(want)
	if !reflect.DeepEqual(ng, nw) {
		gj, _ := json.Marshal(ng)
		wj, _ := json.Marshal(nw)
		tb.Fatalf("%s: spec mismatch\n got: %s\nwant: %s", label, gj, wj)
	}
}

func currentLeanArch() string {
	if runtime.GOARCH == "amd64" {
		return "amd64"
	}
	return "other"
}

func TestRLLeanPrivilegeConformance(t *testing.T) {
	g := loadLeanPrivilegeGolden(t)

	t.Run("capabilities", func(t *testing.T) {
		if !slices.Equal(allCapabilities, g.AllCapabilities) {
			t.Fatalf("allCapabilities = %v, want %v", allCapabilities, g.AllCapabilities)
		}
		if len(g.AllCapabilities) != 41 || len(g.AllCapShortNames) != 41 {
			t.Fatalf("cap counts = (%d, %d), want (41, 41)", len(g.AllCapabilities), len(g.AllCapShortNames))
		}
		gotAllowed := sets.List(resources.AllowedAddCapabilities)
		wantAllowed := slices.Sorted(slices.Values(g.AllowedAddCapNames))
		if !slices.Equal(gotAllowed, wantAllowed) {
			t.Fatalf("AllowedAddCapabilities = %v, want %v", gotAllowed, wantAllowed)
		}
		fp := field.NewPath("caps")
		for i, short := range g.AllCapShortNames {
			if "CAP_"+short != allCapabilities[i] {
				t.Errorf("all_cap_short_names[%d] = %q, want suffix of %q", i, short, allCapabilities[i])
			}
			if errs := resources.ValidateDropCapabilities(fp, []string{short}); len(errs) != 0 {
				t.Errorf("ValidateDropCapabilities(%q) = %v, want valid", short, errs)
			}
		}
		for _, tc := range g.CapValidationCases {
			gotAdd := len(resources.ValidateAddCapabilities(fp, []string{tc.Name})) == 0
			if gotAdd != tc.ValidAdd {
				t.Errorf("ValidateAddCapabilities(%q) = %t, want %t", tc.Name, gotAdd, tc.ValidAdd)
			}
			gotDrop := len(resources.ValidateDropCapabilities(fp, []string{tc.Name})) == 0
			if gotDrop != tc.ValidDrop {
				t.Errorf("ValidateDropCapabilities(%q) = %t, want %t", tc.Name, gotDrop, tc.ValidDrop)
			}
		}
		// Resolved and DefaultCapNames live in cmd/atelet (outside this package);
		// ExpectedFirecracker and GPUPolicyCases likewise live in worker/controller
		// packages and are documented scope limits tracked by modeled-code.json.
		for _, tc := range g.ResolveCapCases {
			if tc.Capabilities == nil {
				if !tc.Valid || !tc.ValidAdd || !tc.ValidDrop {
					t.Errorf("%s: nil capabilities got (%t, %t, %t), want all true",
						tc.Label, tc.Valid, tc.ValidAdd, tc.ValidDrop)
				}
				continue
			}
			add, drop := tc.Capabilities.Add, tc.Capabilities.Drop
			gotAdd := len(resources.ValidateAddCapabilities(fp, add)) == 0
			gotDrop := len(resources.ValidateDropCapabilities(fp, drop)) == 0
			gotValid := gotAdd && gotDrop && len(add) <= 64 && len(drop) <= 64 &&
				sets.New(add...).Len() == len(add) && sets.New(drop...).Len() == len(drop)
			if gotValid != tc.Valid || gotAdd != tc.ValidAdd || gotDrop != tc.ValidDrop {
				t.Errorf("%s: (valid, validAdd, validDrop) = (%t, %t, %t), want (%t, %t, %t)",
					tc.Label, gotValid, gotAdd, gotDrop, tc.Valid, tc.ValidAdd, tc.ValidDrop)
			}
		}
	})

	t.Run("preview_gates", func(t *testing.T) {
		known := preview.KnownGates()
		gotKnown := make([]leanKnownGate, len(known))
		for i, info := range known {
			gotKnown[i] = leanKnownGate{Name: string(info.Name), ClientOptIn: info.ClientOptIn}
		}
		if !reflect.DeepEqual(gotKnown, g.KnownGates) {
			t.Fatalf("KnownGates = %+v, want %+v", gotKnown, g.KnownGates)
		}
		ctxIn := context.Background()
		ctxOut := preview.ContextWithOptOut(ctxIn)
		for _, tc := range g.ParseGateCases {
			gates, err := preview.New(tc.Values...)
			verr := preview.Verify(tc.Values...)
			if (err == nil) != tc.OK || (verr == nil) != tc.OK {
				t.Errorf("%s: New err=%v Verify err=%v, want ok=%t", tc.Label, err, verr, tc.OK)
				continue
			}
			if !tc.OK {
				continue
			}
			if got := nonNilStrings(gates.Enabled()); !slices.Equal(got, tc.Enabled) {
				t.Errorf("%s: Enabled() = %v, want %v", tc.Label, got, tc.Enabled)
			}
			for _, p := range tc.Probes {
				gate := preview.Gate(p.Gate)
				if got := gates.IsEnabled(gate); got != p.Enabled {
					t.Errorf("%s: IsEnabled(%q) = %t, want %t", tc.Label, p.Gate, got, p.Enabled)
				}
				if got := gates.IsEnabledFor(ctxIn, gate); got != p.EnabledOptedIn {
					t.Errorf("%s: IsEnabledFor(in, %q) = %t, want %t", tc.Label, p.Gate, got, p.EnabledOptedIn)
				}
				if got := gates.IsEnabledFor(ctxOut, gate); got != p.EnabledOptedOut {
					t.Errorf("%s: IsEnabledFor(out, %q) = %t, want %t", tc.Label, p.Gate, got, p.EnabledOptedOut)
				}
			}
		}
	})

	t.Run("worker_checks", func(t *testing.T) {
		for _, tc := range g.WorkerCheckCases {
			ctrs := toProtoWorkerContainers(tc.Containers)
			if got := checkResultName(CheckPrivileged(ctrs)); got != tc.CheckPrivileged {
				t.Errorf("%s: CheckPrivileged = %s, want %s", tc.Label, got, tc.CheckPrivileged)
			}
			if got := checkResultName(RejectPrivileged(ctrs)); got != tc.RejectPrivileged {
				t.Errorf("%s: RejectPrivileged = %s, want %s", tc.Label, got, tc.RejectPrivileged)
			}
			if got := checkResultName(CheckRootlessEngine(ctrs)); got != tc.CheckRootlessEngine {
				t.Errorf("%s: CheckRootlessEngine = %s, want %s", tc.Label, got, tc.CheckRootlessEngine)
			}
			gotWC := goWorkerCheck(tc.Runtime, ctrs)
			if gotWC != tc.WorkerCheck || (gotWC == "ok") != tc.Allowed {
				t.Errorf("%s: workerCheck = %s, want %s (allowed=%t)", tc.Label, gotWC, tc.WorkerCheck, tc.Allowed)
			}
		}
	})

	t.Run("oci_constants_and_build", func(t *testing.T) {
		c := g.OciConstants
		if GuestSharedDir != c.GuestSharedDir || SandboxID != c.SandboxID {
			t.Fatalf("constants = (%q, %q), want (%q, %q)", GuestSharedDir, SandboxID, c.GuestSharedDir, c.SandboxID)
		}
		if got := guestMaskedDirPaths("amd64"); !slices.Equal(got, c.MaskedDirsAmd64) {
			t.Errorf("guestMaskedDirPaths(amd64) = %v, want %v", got, c.MaskedDirsAmd64)
		}
		for _, arch := range []string{"arm64", "riscv64", ""} {
			if got := guestMaskedDirPaths(arch); !slices.Equal(got, c.MaskedDirsOther) {
				t.Errorf("guestMaskedDirPaths(%q) = %v, want %v", arch, got, c.MaskedDirsOther)
			}
		}
		if got := guestMaskedFilePaths(); !slices.Equal(got, c.MaskedFiles) {
			t.Errorf("guestMaskedFilePaths = %v, want %v", got, c.MaskedFiles)
		}
		if got := guestReadonlyPaths(); !slices.Equal(got, c.ReadonlyPaths) {
			t.Errorf("guestReadonlyPaths = %v, want %v", got, c.ReadonlyPaths)
		}
		if got := leanDeviceCgroupsFromGo(guestResources().Devices); !reflect.DeepEqual(got, c.DefaultDeviceCgroups) {
			t.Errorf("guestResources().Devices = %+v, want %+v", got, c.DefaultDeviceCgroups)
		}
		gotSys := leanSpecFromGo(&specs.Spec{Mounts: systemMounts()}).Mounts
		if !reflect.DeepEqual(gotSys, c.SystemMounts) {
			t.Errorf("systemMounts = %+v, want %+v", gotSys, c.SystemMounts)
		}
		assertLeanSpecEqual(t, "BuildSandbox", leanSpecFromGo(BuildSandbox(testActorUID)), c.SandboxSpec)

		dirs := toProtoActorDirs(g.ActorDirs)
		nonPrivSB := BuildSandbox(testActorUID)
		if err := ShapeMicroVM(nonPrivSB, MicroVMOptions{ActorDirs: dirs, ContainerName: "app"}); err != nil {
			t.Fatalf("ShapeMicroVM(non-priv sandbox): %v", err)
		}
		if got := leanSpecFromGo(nonPrivSB).Devices; !reflect.DeepEqual(got, []leanDevice{c.TunDevice}) {
			t.Errorf("non-privileged devices = %+v, want [%+v]", got, c.TunDevice)
		}
		privSB := BuildSandbox(testActorUID)
		if err := ShapeMicroVM(privSB, MicroVMOptions{ActorDirs: dirs, ContainerName: "app", Privileged: true}); err != nil {
			t.Fatalf("ShapeMicroVM(priv sandbox): %v", err)
		}
		if got := leanSpecFromGo(privSB).Devices; !reflect.DeepEqual(got, []leanDevice{c.TunDevice, c.FuseDevice}) {
			t.Errorf("privileged devices = %+v, want [%+v, %+v]", got, c.TunDevice, c.FuseDevice)
		}

		for _, tc := range g.BuildCases {
			spec := Build(Options{
				ActorUID:  testActorUID,
				ActorDirs: toProtoActorDirs(tc.Input.ActorDirs),
				Container: &ateworkerpb.Container{
					Name:                   tc.Input.ContainerName,
					ContainerSpec:          &ateworkerpb.ContainerSpec{Args: []string{"/app"}, Capabilities: slices.Clone(tc.Input.Caps)},
					DurableDirVolumeMounts: toProtoVolMounts(tc.Input.DurableMounts),
					ExternalVolumeMounts:   toProtoVolMounts(tc.Input.ExternalMounts),
					SystemInfoVolumeMounts: toProtoVolMounts(tc.Input.SystemInfoMounts),
					ImageVolumeMounts:      toProtoVolMounts(tc.Input.ImageMounts),
				},
			})
			assertLeanSpecEqual(t, tc.Label, leanSpecFromGo(spec), tc.Expected)
		}
	})

	linuxModes := []struct {
		name      string
		omitLinux bool
		emptyRes  bool
	}{
		{name: "nil_res", omitLinux: false, emptyRes: false},
		{name: "empty_res", omitLinux: false, emptyRes: true},
		{name: "omit_linux", omitLinux: true, emptyRes: false},
	}

	t.Run("shape_gvisor", func(t *testing.T) {
		dirs := toProtoActorDirs(g.ActorDirs)
		for _, tc := range g.ShapeGVisorCases {
			for _, lm := range linuxModes {
				spec := goSpecFromLean(tc.Spec, lm.omitLinux, lm.emptyRes)
				opts := GVisorOptions{
					ActorUID:      tc.ActorUID,
					ActorDirs:     dirs,
					ContainerName: tc.ContainerName,
					Size:          sizing.SandboxSize{MemoryBytes: tc.MemoryBytes},
				}
				ShapeGVisor(spec, opts)
				assertLeanSpecEqual(t, fmt.Sprintf("%s/%s", tc.Label, lm.name), leanSpecFromGo(spec), tc.Expected)
				// Idempotence check matching shapeGVisor_idempotent.
				ShapeGVisor(spec, opts)
				assertLeanSpecEqual(t, fmt.Sprintf("%s/%s/twice", tc.Label, lm.name), leanSpecFromGo(spec), tc.Expected)
			}
		}
	})

	t.Run("shape_microvm", func(t *testing.T) {
		dirs := toProtoActorDirs(g.ActorDirs)
		wantArch := currentLeanArch()
		var checked, otherArch int
		for _, tc := range g.ShapeMicroVMCases {
			if tc.Arch != wantArch {
				otherArch++
				continue
			}
			checked++
			for _, lm := range linuxModes {
				spec := goSpecFromLean(tc.Spec, lm.omitLinux, lm.emptyRes)
				err := ShapeMicroVM(spec, MicroVMOptions{
					ActorDirs:         dirs,
					ContainerName:     tc.ContainerName,
					Privileged:        tc.Privileged,
					UnmaskedProcMount: tc.UnmaskedProcMount,
				})
				if (err == nil) != tc.OK {
					t.Fatalf("%s/%s: err = %v, want ok=%t", tc.Label, lm.name, err, tc.OK)
				}
				if tc.OK {
					assertLeanSpecEqual(t, fmt.Sprintf("%s/%s", tc.Label, lm.name), leanSpecFromGo(spec), *tc.Expected)
				}
			}
		}
		if checked == 0 {
			t.Fatalf("no golden shape_microvm rows for arch %q", wantArch)
		}
		t.Logf("checked %d shape_microvm rows for arch=%s (other_arch=%d)", checked, wantArch, otherArch)
	})
}

func requireLeanTraceCheckBin(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("ATE_LEAN_TRACE_CHECK_BIN")
	if bin == "" {
		t.Logf("ATE_LEAN_TRACE_CHECK_BIN is unset; skipping live Lean oracle run")
		return ""
	}
	info, err := os.Stat(bin)
	if err != nil {
		t.Fatalf("ATE_LEAN_TRACE_CHECK_BIN=%q is missing or unreadable: %v", bin, err)
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		t.Fatalf("ATE_LEAN_TRACE_CHECK_BIN=%q is not an executable file", bin)
	}
	return bin
}

func runLeanOracleNDJSON(t *testing.T, bin, dir string, queries []json.RawMessage) []string {
	t.Helper()
	var buf bytes.Buffer
	for _, q := range queries {
		buf.Write(q)
		buf.WriteByte('\n')
	}
	path := filepath.Join(dir, "queries.ndjson")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), leanOracleTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "privilege", path)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("trace_check privilege failed: %v\nstderr: %s", err, stderr.String())
	}
	rawOut := stdout.String()
	if !strings.HasSuffix(rawOut, "\n") {
		t.Fatalf("trace_check output missing trailing newline (len=%d, want %d lines)", len(rawOut), len(queries))
	}
	lines := strings.Split(strings.TrimSuffix(rawOut, "\n"), "\n")
	if len(lines) != len(queries) {
		t.Fatalf("trace_check returned %d lines, want %d", len(lines), len(queries))
	}
	return lines
}

func decodeStrict[T any](tb rapid.TB, line string) T {
	tb.Helper()
	var out T
	dec := json.NewDecoder(strings.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		tb.Fatalf("decode reply %q: %v", line, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		tb.Fatalf("decode reply %q: unexpected trailing JSON (err=%v)", line, err)
	}
	return out
}

func TestRLLeanPrivilegeOracle(t *testing.T) {
	bin := requireLeanTraceCheckBin(t)
	if bin == "" {
		return
	}
	tmpDir := t.TempDir()
	dirs := leanActorDirs{
		OciBundleDir:  parityActorDirs.OciBundleDir,
		DurableDir:    parityActorDirs.DurableDirVolumeMountsDir,
		SystemInfoDir: parityActorDirs.SystemInfoVolumeRootsDir,
		ExternalDir:   parityActorDirs.ExternalVolumeMountsDir,
	}
	protoDirs := toProtoActorDirs(dirs)
	arch := currentLeanArch()
	gateTokens := []string{
		"ALL", "ActorGPUs", "ActorIPv6", "EgressClientCertificates",
		"EphemeralStorageLimit", "ExternalVolumes", "GoldenEgressPolicy",
		"ImageProviderPlugin", "IngressCache", "PerTemplateSnapshotLocation",
		"PrivilegedContainers", "UnmaskedProcMount",
		"", "all", "-ActorGPUs", "actorgpus", "NoSuchGate", "ActorGPUs ",
	}
	allowedCaps := []string{
		"AUDIT_WRITE", "CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID", "KILL",
		"NET_BIND_SERVICE", "SETFCAP", "SETGID", "SETPCAP", "SETUID", "SYS_CHROOT",
	}
	capTokens := slices.Concat(allowedCaps, []string{
		"NET_ADMIN", "NET_RAW", "MKNOD", "SYS_ADMIN", "CHECKPOINT_RESTORE",
		"ALL", "CAP_KILL", "kill", "", "BOGUS", strings.Repeat("A", 64),
	})
	mountDests := []string{"/var/data", "/mnt/csi", "/run/ate", "/ate", "/tmp", "/dev/shm", "/mnt/shared"}
	volNames := []string{"v1", "v2", "data", "agent"}
	drawVols := func(rt *rapid.T, label string) []leanVolumeMount {
		n := rapid.IntRange(0, 2).Draw(rt, label+"_n")
		out := make([]leanVolumeMount, n)
		for i := range n {
			out[i] = leanVolumeMount{
				Name:      rapid.SampledFrom(volNames).Draw(rt, label+"_name"),
				MountPath: rapid.SampledFrom(mountDests).Draw(rt, label+"_dest"),
			}
		}
		return out
	}

	rounds := 3
	if testing.Short() {
		rounds = 1
	}
	var (
		queries []json.RawMessage
		checks  []func(lineNo int, queryJSON, reply string)
		iters   int
	)
	addQuery := func(rt *rapid.T, q any, fn func(lineNo int, queryJSON, reply string)) {
		rt.Helper()
		raw, err := json.Marshal(q)
		if err != nil {
			rt.Fatalf("marshal query: %v", err)
		}
		queries = append(queries, raw)
		checks = append(checks, fn)
	}
	var hitGateOK, hitGateErr, hitVMOK, hitVMErr, hitPriv, hitUnm, hitTotal int
	var hitGVTmpSize, hitVMEmptyRes, hitVMMaskedBind int
	rapid.Check(t, func(rt *rapid.T) {
		iters++
		for range rounds {
			// 1. parse_gates
			vals := nonNilStrings(rapid.SliceOfN(rapid.SampledFrom(gateTokens), 0, 4).Draw(rt, "gate_vals"))
			optOut := rapid.Bool().Draw(rt, "gate_opt_out")
			qGate := rapid.SampledFrom(gateTokens).Draw(rt, "gate_query")
			addQuery(rt, map[string]any{
				"op": "parse_gates", "values": vals, "client_opted_out": optOut, "query": qGate,
			}, func(lineNo int, queryJSON, line string) {
				rep := decodeStrict[struct {
					OK              bool     `json:"ok"`
					Enabled         []string `json:"enabled,omitempty"`
					QueryEnabled    bool     `json:"query_enabled,omitempty"`
					QueryEnabledFor bool     `json:"query_enabled_for,omitempty"`
				}](t, line)
				gates, err := preview.New(vals...)
				verr := preview.Verify(vals...)
				if (err == nil) != rep.OK || (verr == nil) != rep.OK {
					t.Fatalf("line %d query=%s: New err=%v Verify err=%v, Lean ok=%t", lineNo, queryJSON, err, verr, rep.OK)
				}
				if !rep.OK {
					hitGateErr++
					return
				}
				hitGateOK++
				if got := nonNilStrings(gates.Enabled()); !slices.Equal(got, rep.Enabled) {
					t.Fatalf("line %d query=%s: Enabled=%v, want %v", lineNo, queryJSON, got, rep.Enabled)
				}
				ctx := context.Background()
				if optOut {
					ctx = preview.ContextWithOptOut(ctx)
				}
				if got := gates.IsEnabled(preview.Gate(qGate)); got != rep.QueryEnabled {
					t.Fatalf("line %d query=%s: IsEnabled(%q)=%t, want %t", lineNo, queryJSON, qGate, got, rep.QueryEnabled)
				}
				if got := gates.IsEnabledFor(ctx, preview.Gate(qGate)); got != rep.QueryEnabledFor {
					t.Fatalf("line %d query=%s: IsEnabledFor(optOut=%t, %q)=%t, want %t", lineNo, queryJSON, optOut, qGate, got, rep.QueryEnabledFor)
				}
			})

			// 2. resolve_caps (valid / valid_add / valid_drop)
			var add []string
			if rapid.Bool().Draw(rt, "cap_add_allowed_only") {
				add = nonNilStrings(rapid.SliceOfN(rapid.SampledFrom(allowedCaps), 1, 4).Draw(rt, "cap_add_ok"))
			} else {
				add = nonNilStrings(rapid.SliceOfN(rapid.SampledFrom(capTokens), 0, 4).Draw(rt, "cap_add"))
			}
			drop := nonNilStrings(rapid.SliceOfN(rapid.SampledFrom(capTokens), 0, 4).Draw(rt, "cap_drop"))
			addQuery(rt, map[string]any{
				"op":           "resolve_caps",
				"capabilities": leanCapAdjust{Add: add, Drop: drop},
			}, func(lineNo int, queryJSON, line string) {
				rep := decodeStrict[struct {
					Valid     bool     `json:"valid"`
					ValidAdd  bool     `json:"valid_add"`
					ValidDrop bool     `json:"valid_drop"`
					Resolved  []string `json:"resolved"`
				}](t, line)
				fp := field.NewPath("caps")
				gotAdd := len(resources.ValidateAddCapabilities(fp, add)) == 0
				gotDrop := len(resources.ValidateDropCapabilities(fp, drop)) == 0
				gotValid := gotAdd && gotDrop && len(add) <= 64 && len(drop) <= 64 &&
					sets.New(add...).Len() == len(add) && sets.New(drop...).Len() == len(drop)
				if gotValid != rep.Valid || gotAdd != rep.ValidAdd || gotDrop != rep.ValidDrop {
					t.Fatalf("line %d query=%s: Go=(%t,%t,%t), Lean=(%t,%t,%t)",
						lineNo, queryJSON, gotValid, gotAdd, gotDrop, rep.Valid, rep.ValidAdd, rep.ValidDrop)
				}
			})

			// 3. worker_check
			nCtrs := rapid.IntRange(0, 4).Draw(rt, "wc_n")
			wcs := make([]leanWorkerContainer, nCtrs)
			for i := range nCtrs {
				wcs[i] = leanWorkerContainer{
					Privileged:        rapid.Bool().Draw(rt, "wc_priv"),
					UnmaskedProcMount: rapid.Bool().Draw(rt, "wc_unm"),
				}
			}
			rtName := rapid.SampledFrom([]string{"gvisor", "microvm", "firecracker"}).Draw(rt, "wc_rt")
			lcName := rapid.SampledFrom([]string{"run", "restore"}).Draw(rt, "wc_lc")
			addQuery(rt, map[string]any{
				"op": "worker_check", "runtime": rtName, "lifecycle": lcName, "containers": wcs,
			}, func(lineNo int, queryJSON, line string) {
				rep := decodeStrict[struct {
					CheckPrivileged     string `json:"check_privileged"`
					RejectPrivileged    string `json:"reject_privileged"`
					CheckRootlessEngine string `json:"check_rootless_engine"`
					WorkerCheck         string `json:"worker_check"`
					Allowed             bool   `json:"allowed"`
				}](t, line)
				ctrs := toProtoWorkerContainers(wcs)
				if got := checkResultName(CheckPrivileged(ctrs)); got != rep.CheckPrivileged {
					t.Fatalf("line %d query=%s: CheckPrivileged=%s, want %s", lineNo, queryJSON, got, rep.CheckPrivileged)
				}
				if got := checkResultName(RejectPrivileged(ctrs)); got != rep.RejectPrivileged {
					t.Fatalf("line %d query=%s: RejectPrivileged=%s, want %s", lineNo, queryJSON, got, rep.RejectPrivileged)
				}
				if got := checkResultName(CheckRootlessEngine(ctrs)); got != rep.CheckRootlessEngine {
					t.Fatalf("line %d query=%s: CheckRootlessEngine=%s, want %s", lineNo, queryJSON, got, rep.CheckRootlessEngine)
				}
				gotWC := goWorkerCheck(rtName, ctrs)
				if gotWC != rep.WorkerCheck || (gotWC == "ok") != rep.Allowed {
					t.Fatalf("line %d query=%s: workerCheck=%s, want %s (allowed=%t)", lineNo, queryJSON, gotWC, rep.WorkerCheck, rep.Allowed)
				}
			})

			// 4. build_spec
			cname := rapid.SampledFrom([]string{"app", "a", "sidecar"}).Draw(rt, "cname")
			inp := leanBuildInput{
				ActorDirs:        dirs,
				ContainerName:    cname,
				Caps:             nonNilStrings(rapid.SliceOfN(rapid.SampledFrom(allCapabilities), 0, 5).Draw(rt, "b_caps")),
				DurableMounts:    drawVols(rt, "dur"),
				ExternalMounts:   drawVols(rt, "ext"),
				SystemInfoMounts: drawVols(rt, "sys"),
				ImageMounts:      drawVols(rt, "img"),
			}
			builtGo := Build(Options{
				ActorUID:  testActorUID,
				ActorDirs: protoDirs,
				Container: &ateworkerpb.Container{
					Name:                   inp.ContainerName,
					ContainerSpec:          &ateworkerpb.ContainerSpec{Args: []string{"/app"}, Capabilities: slices.Clone(inp.Caps)},
					DurableDirVolumeMounts: toProtoVolMounts(inp.DurableMounts),
					ExternalVolumeMounts:   toProtoVolMounts(inp.ExternalMounts),
					SystemInfoVolumeMounts: toProtoVolMounts(inp.SystemInfoMounts),
					ImageVolumeMounts:      toProtoVolMounts(inp.ImageMounts),
				},
			})
			builtLean := leanSpecFromGo(builtGo)
			addQuery(rt, map[string]any{"op": "build_spec", "input": inp}, func(lineNo int, queryJSON, line string) {
				rep := decodeStrict[struct {
					Spec leanOciSpec `json:"spec"`
				}](t, line)
				assertLeanSpecEqual(t, fmt.Sprintf("line %d query=%s", lineNo, queryJSON), builtLean, rep.Spec)
			})

			// 5. shape_gvisor (on mutated copy of builtLean)
			gvIn := builtLean
			gvIn.Mounts = slices.Clone(builtLean.Mounts)
			if rapid.Bool().Draw(rt, "gv_extra_mount") {
				extra := leanMount{
					Destination: rapid.SampledFrom([]string{"/tmp", "/dev", "/dev/pts", "/mnt/q", "/mnt/x"}).Draw(rt, "gv_dest"),
					Type:        rapid.SampledFrom([]string{"tmpfs", "mqueue", "bind"}).Draw(rt, "gv_type"),
					Source:      dirs.DurableDir + "/v1",
					Options:     nonNilStrings(rapid.SliceOfN(rapid.SampledFrom([]string{"nosuid", "nodev", "strictatime", "size=4m", "size=8k", "ro", "bind"}), 0, 4).Draw(rt, "gv_opts")),
				}
				if rapid.Bool().Draw(rt, "gv_prepend_mount") {
					gvIn.Mounts = slices.Insert(gvIn.Mounts, 0, extra)
				} else {
					gvIn.Mounts = append(gvIn.Mounts, extra)
				}
			}
			gvHasTmpSize := false
			if rapid.Bool().Draw(rt, "gv_tmp_size") {
				if idx := slices.IndexFunc(gvIn.Mounts, func(m leanMount) bool {
					return m.Destination == "/tmp" && m.Type == "tmpfs"
				}); idx >= 0 {
					sz := rapid.SampledFrom([]string{"size=4m", "size=8k", "size=0"}).Draw(rt, "gv_tmp_sz")
					gvIn.Mounts[idx].Options = append(slices.Clone(gvIn.Mounts[idx].Options), sz)
					gvHasTmpSize = true
				}
			}
			if rapid.Bool().Draw(rt, "gv_preset_cg") {
				gvIn.CgroupsPath = "/preset"
			}
			gvEmptyRes := rapid.Bool().Draw(rt, "gv_empty_res")
			mem := rapid.SampledFrom([]int64{math.MinInt64, -1, 0, 1, 2, 3, 1024, 512 << 20, math.MaxInt64}).Draw(rt, "gv_mem")
			gvCname := rapid.SampledFrom([]string{cname, SandboxID}).Draw(rt, "gv_cname")
			addQuery(rt, map[string]any{
				"op": "shape_gvisor", "spec": gvIn, "actor_uid": testActorUID,
				"container_name": gvCname, "memory_bytes": mem,
			}, func(lineNo int, queryJSON, line string) {
				rep := decodeStrict[struct {
					Spec leanOciSpec `json:"spec"`
				}](t, line)
				gs := goSpecFromLean(gvIn, !gvEmptyRes, gvEmptyRes)
				ShapeGVisor(gs, GVisorOptions{
					ActorUID:      testActorUID,
					ActorDirs:     protoDirs,
					ContainerName: gvCname,
					Size:          sizing.SandboxSize{MemoryBytes: mem},
				})
				if gvHasTmpSize && mem > 0 {
					hitGVTmpSize++
				}
				assertLeanSpecEqual(t, fmt.Sprintf("line %d emptyRes=%t query=%s", lineNo, gvEmptyRes, queryJSON), leanSpecFromGo(gs), rep.Spec)
			})

			// 6. shape_microvm (on mutated copy of builtLean)
			vmIn := builtLean
			vmIn.Mounts = slices.Clone(builtLean.Mounts)
			switch rapid.IntRange(0, 3).Draw(rt, "vm_proc_mode") {
			case 1:
				vmIn.Process = nil
			case 2:
				vmIn.Process = &leanProcessSpec{}
			case 3:
				vmIn.Process = &leanProcessSpec{Caps: &leanLinuxCaps{
					Bounding: []string{"CAP_KILL"}, Effective: []string{"CAP_KILL"},
					Permitted: []string{"CAP_KILL"}, Inheritable: []string{"CAP_KILL"},
					Ambient: []string{"CAP_KILL"},
				}}
			}
			if rapid.Bool().Draw(rt, "vm_custom_cg") {
				maj, minV := int64(1), int64(3)
				vmIn.DeviceCgroups = []leanDeviceCgroup{{Allow: true, Type: "c", Major: &maj, Minor: &minV, Access: "r"}}
			}
			vmSysctls := []leanKV{}
			if rapid.Bool().Draw(rt, "vm_sysctl_port") {
				vmSysctls = append(vmSysctls, leanKV{Key: "net.ipv4.ip_unprivileged_port_start", Value: "1024"})
			}
			if rapid.Bool().Draw(rt, "vm_sysctl_ping") {
				vmSysctls = append(vmSysctls, leanKV{Key: "net.ipv4.ping_group_range", Value: "1 0"})
			}
			vmIn.Sysctls = vmSysctls
			vmHasMaskedBind := false
			if rapid.IntRange(0, 2).Draw(rt, "vm_masked_bind") == 0 {
				dest := rapid.SampledFrom([]string{"/sys/firmware", "/proc/acpi"}).Draw(rt, "vm_masked_dest")
				vmIn.Mounts = append(vmIn.Mounts, leanMount{
					Destination: dest, Type: "bind", Source: dirs.DurableDir + "/v1", Options: []string{"bind", "ro", "nodev"},
				})
				vmHasMaskedBind = true
			}
			if rapid.IntRange(0, 4).Draw(rt, "vm_unstaged") == 0 {
				src := rapid.SampledFrom([]string{"/etc/hosts", dirs.DurableDir + "2/x", dirs.DurableDir}).Draw(rt, "vm_bad_src")
				vmIn.Mounts = append(vmIn.Mounts, leanMount{
					Destination: "/mnt/bad", Type: "bind", Source: src, Options: []string{"bind", "ro", "nodev"},
				})
			}
			vmEmptyRes := rapid.Bool().Draw(rt, "vm_empty_res")
			priv := rapid.Bool().Draw(rt, "vm_priv")
			unm := rapid.Bool().Draw(rt, "vm_unm")
			addQuery(rt, map[string]any{
				"op": "shape_microvm", "arch": arch, "spec": vmIn,
				"actor_dirs": dirs, "container_name": cname,
				"privileged": priv, "unmasked_proc_mount": unm,
			}, func(lineNo int, queryJSON, line string) {
				rep := decodeStrict[struct {
					OK   bool         `json:"ok"`
					Spec *leanOciSpec `json:"spec,omitempty"`
				}](t, line)
				gs := goSpecFromLean(vmIn, !vmEmptyRes, vmEmptyRes)
				err := ShapeMicroVM(gs, MicroVMOptions{
					ActorDirs:         protoDirs,
					ContainerName:     cname,
					Privileged:        priv,
					UnmaskedProcMount: unm,
				})
				if (err == nil) != rep.OK {
					t.Fatalf("line %d emptyRes=%t query=%s: Go err=%v, Lean ok=%t", lineNo, vmEmptyRes, queryJSON, err, rep.OK)
				}
				if !rep.OK {
					hitVMErr++
					return
				}
				hitVMOK++
				if priv {
					hitPriv++
				}
				if unm {
					hitUnm++
				}
				if vmEmptyRes && len(vmIn.DeviceCgroups) == 0 && !priv {
					hitVMEmptyRes++
				}
				if vmHasMaskedBind && !priv && unm {
					hitVMMaskedBind++
				}
				assertLeanSpecEqual(t, fmt.Sprintf("line %d emptyRes=%t query=%s", lineNo, vmEmptyRes, queryJSON), leanSpecFromGo(gs), *rep.Spec)
			})
		}
	})
	if t.Failed() {
		return
	}
	if iters == 0 || len(queries) == 0 {
		t.Logf("rapid ran 0 iterations; skipping live Lean oracle invocation")
		return
	}
	// Batch all trials into one trace_check invocation to avoid per-trial
	// process startup and shrink-loop stalls; mismatches print the exact query.
	lines := runLeanOracleNDJSON(t, bin, tmpDir, queries)
	for i, line := range lines {
		checks[i](i+1, string(queries[i]), line)
		hitTotal++
	}
	t.Logf("oracle checked %d queries (gate_ok=%d gate_err=%d vm_ok=%d vm_err=%d priv=%d unmasked=%d gv_tmp_size=%d vm_empty_res=%d vm_masked_bind=%d)",
		hitTotal, hitGateOK, hitGateErr, hitVMOK, hitVMErr, hitPriv, hitUnm, hitGVTmpSize, hitVMEmptyRes, hitVMMaskedBind)
}
