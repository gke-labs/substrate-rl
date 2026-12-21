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

// FORK-ONLY(substrate-rl): keep file capabilities when unpacking image layers.

package imagecache

import (
	"archive/tar"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"syscall"
)

// fileCapabilityXattr is the xattr that holds a file's capabilities, which
// tar carries as a PAX record.
const fileCapabilityXattr = "security.capability"

// setFileCapability writes the file capabilities that hdr carries onto f.
// Binaries such as newuidmap and newgidmap in docker:dind-rootless, or ping
// in some images, work only with them. Setting the xattr takes CAP_SETFCAP.
// The owner must already be set: chown clears the xattr. A value the kernel
// refuses (malformed, or no CAP_SETFCAP, or a filesystem without xattrs) is
// skipped with a warning, so the image unpacks as it did before.
func setFileCapability(f *os.File, name string, hdr *tar.Header) error {
	v, ok := hdr.PAXRecords["SCHILY.xattr."+fileCapabilityXattr]
	if !ok {
		return nil
	}
	err := fsetxattr(f, fileCapabilityXattr, []byte(v))
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EINVAL), errors.Is(err, syscall.ENOTSUP), errors.Is(err, syscall.EOPNOTSUPP):
		slog.Warn("Skipping file capabilities the kernel refuses", slog.String("name", name), slog.Any("err", err))
		return nil
	default:
		return fmt.Errorf("while setting the file capabilities of %q: %w", name, err)
	}
}
