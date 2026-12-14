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

package imagecache

import (
	"bytes"
	"errors"
	"strings"

	"golang.org/x/sys/unix"
)

func isXattrAbsentOrUnsupported(err error) bool {
	return errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENODATA)
}

func listXattrNames(path string) ([]string, error) {
	sz, err := unix.Llistxattr(path, nil)
	if err != nil {
		if isXattrAbsentOrUnsupported(err) {
			return nil, nil
		}
		return nil, err
	}
	if sz <= 0 {
		return nil, nil
	}
	buf := make([]byte, sz)
	n, err := unix.Llistxattr(path, buf)
	if err != nil {
		if isXattrAbsentOrUnsupported(err) {
			return nil, nil
		}
		return nil, err
	}
	return filterLayerXattrNames(buf[:n]), nil
}

func filterLayerXattrNames(rawList []byte) []string {
	var names []string
	for raw := range bytes.SplitSeq(rawList, []byte{0}) {
		if len(raw) > 0 && keepLayerXattr(string(raw)) {
			names = append(names, string(raw))
		}
	}
	return names
}

func getXattrValue(path, name string) ([]byte, bool, error) {
	vsz, err := unix.Lgetxattr(path, name, nil)
	if err != nil {
		if errors.Is(err, unix.ENODATA) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if vsz == 0 {
		return nil, true, nil
	}
	val := make([]byte, vsz)
	vn, err := unix.Lgetxattr(path, name, val)
	if err != nil {
		if errors.Is(err, unix.ENODATA) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return val[:vn], true, nil
}

// readDeterministicXattrs reads xattrs from path while filtering host-injected
// labels (security.selinux) and FinalizeLayer markers (trusted.overlay.*).
func readDeterministicXattrs(path string) (map[string][]byte, error) {
	names, err := listXattrNames(path)
	if err != nil || len(names) == 0 {
		return nil, err
	}
	out := make(map[string][]byte, len(names))
	for _, name := range names {
		val, ok, err := getXattrValue(path, name)
		if err != nil {
			return nil, err
		}
		if ok {
			out[name] = val
		}
	}
	return out, nil
}

func keepLayerXattr(name string) bool {
	if strings.HasPrefix(name, "trusted.overlay.") || name == "security.selinux" {
		return false
	}
	idx, _ := erofsXattrSplit(name)
	return idx != 0
}
