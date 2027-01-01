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

import "go.ate.dev/substrate/internal/ateattr"

const (
	phasePause       = "pause"
	phaseSnapshot    = "snapshot"
	phaseDurableDir  = "durable_dir"
	phaseRootfsUpper = "rootfs_upper"
	phaseTeardown    = "teardown"

	phasePrep        = "prep"
	phaseBundles     = "bundles"
	phaseUpperJoin   = "upper_join"
	phaseLowers      = "lowers"
	phaseDecompress  = "decompress"
	phaseTap         = "tap"
	phaseVMMLaunch   = "vmm_launch"
	phaseVMRestore   = "vm_restore"
	phaseResume      = "resume"
	phaseWakeupProbe = "wakeup_probe"

	phaseTotal = ateattr.SnapshotPhaseTotal
)
