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

// FORK-ONLY(substrate-rl): per-pool opt-in for worker shutdown auto-suspend.

package controllers

import (
	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
)

const (
	suspendOnShutdownAnnotation            = "rl.ate.dev/suspend-on-shutdown"
	suspendOnShutdownDrainDelayAnnotation  = "rl.ate.dev/suspend-on-shutdown-drain-delay"
	suspendOnShutdownEgressWaitAnnotation  = "rl.ate.dev/suspend-on-shutdown-egress-wait"
	suspendOnShutdownConcurrencyAnnotation = "rl.ate.dev/suspend-on-shutdown-concurrency"
)

// shutdownSuspendArgs translates rl.ate.dev/suspend-on-shutdown* annotations
// into worker CLI flags. Nothing is emitted unless suspend-on-shutdown is
// explicitly "true", so older worker images without the flags remain compatible.
func shutdownSuspendArgs(wp *atev1.WorkerPool) []string {
	if wp.Annotations[suspendOnShutdownAnnotation] != "true" {
		return nil
	}
	args := []string{"--suspend-on-shutdown"}
	if v := wp.Annotations[suspendOnShutdownDrainDelayAnnotation]; v != "" {
		args = append(args, "--suspend-on-shutdown-drain-delay="+v)
	}
	if v := wp.Annotations[suspendOnShutdownEgressWaitAnnotation]; v != "" {
		args = append(args, "--suspend-on-shutdown-egress-wait="+v)
	}
	if v := wp.Annotations[suspendOnShutdownConcurrencyAnnotation]; v != "" {
		args = append(args, "--suspend-on-shutdown-concurrency="+v)
	}
	return args
}
