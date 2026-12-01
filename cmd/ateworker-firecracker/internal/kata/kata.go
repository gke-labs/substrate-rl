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

package kata

import (
	"path/filepath"

	"go.ate.dev/substrate/internal/ocispec"
)

const (
	vcVMDir        = "/run/vc/vm"
	guestSharedDir = ocispec.GuestSharedDir + "/"
)

func VMDir(id string) string { return filepath.Join(vcVMDir, id) }

func VsockSocketPath(id string) string { return filepath.Join(VMDir(id), "clh.sock") }

func ConsoleLogPath(id string) string { return filepath.Join(VMDir(id), "console.log") }

func GuestSharedRootfs(containerID string) string { return guestSharedDir + containerID + "/rootfs" }

func GuestSharedVolumeDir(containerID, volumeName string) string {
	return filepath.Join(guestSharedDir, containerID, ocispec.ShareVolumes, volumeName)
}
