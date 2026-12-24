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

// FORK-ONLY(substrate-rl): rootless container engines in micro-VM actors.

package apivalidation

import (
	"go.ate.dev/substrate/api/ateapi/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// validateUnmaskedProcMount rejects at admission what micro-VM workers reject
// at boot: a container with an unmasked /proc that shares the actor with
// another container. uid 0 in it can become root in the guest.
func validateUnmaskedProcMount(fldPath *field.Path, value *ateapi.ActorTemplate) field.ErrorList {
	if len(value.GetContainers()) < 2 {
		return nil
	}
	var errs field.ErrorList
	for i, c := range value.GetContainers() {
		if c.GetSecurityContext().GetProcMount() == ateapi.ProcMountType_PROC_MOUNT_TYPE_UNMASKED {
			errs = append(errs, field.Forbidden(fldPath.Child("containers").Index(i).Child("security_context", "proc_mount"), "a container with an unmasked /proc must be the actor's only container"))
		}
	}
	return errs
}
