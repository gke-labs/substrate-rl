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

package apivalidation

import (
	"fmt"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/internal/localstorage"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// validateEphemeralStorageLimits checks that actor-level ephemeral_storage_bytes
// and per-volume durable_dir.size_limit_bytes stay within supported bounds and
// leave room for the rootfs upper and every unsized durable-dir volume.
// FORK-ONLY(substrate-rl): per-actor local storage limit (substrate#3602).
func validateEphemeralStorageLimits(fldPath *field.Path, value *ateapi.ActorTemplate) field.ErrorList {
	var errs field.ErrorList
	total := value.GetResources().GetLimits().GetEphemeralStorageBytes()
	totalPath := fldPath.Child("resources", "limits", "ephemeral_storage_bytes")
	if total > 0 && (total < localstorage.MinVolumeBytes || total > localstorage.MaxVolumeBytes) {
		errs = append(errs, field.Invalid(
			totalPath, total,
			fmt.Sprintf("must be between %d and %d bytes", localstorage.MinVolumeBytes, localstorage.MaxVolumeBytes),
		))
	}

	var durables []localstorage.DurableVolume
	for i, vol := range value.GetVolumes() {
		dd := vol.GetDurableDir()
		if dd == nil {
			continue
		}
		sz := dd.GetSizeLimitBytes()
		if sz > 0 && (sz < localstorage.MinVolumeBytes || sz > localstorage.MaxVolumeBytes) {
			errs = append(errs, field.Invalid(
				fldPath.Child("volumes").Index(i).Child("durable_dir", "size_limit_bytes"), sz,
				fmt.Sprintf("must be between %d and %d bytes", localstorage.MinVolumeBytes, localstorage.MaxVolumeBytes),
			))
		}
		durables = append(durables, localstorage.DurableVolume{
			Name:           vol.GetName(),
			SizeLimitBytes: sz,
		})
	}
	if len(errs) > 0 || total <= 0 {
		return errs
	}
	if _, err := localstorage.PlanDisks(total, durables); err != nil {
		errs = append(errs, field.Invalid(totalPath, total, err.Error()))
	}
	return errs
}
