//go:build !linux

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

package localstorage

import "errors"

// ErrProjectQuotaUnsupported indicates that project quotas are unavailable on
// non-Linux platforms.
var ErrProjectQuotaUnsupported = errors.New("project quotas require Linux")

// QuotaManager is a stub on non-Linux builds.
type QuotaManager struct{}

// NewQuotaManager returns a stub QuotaManager on non-Linux builds.
func NewQuotaManager(string) *QuotaManager { return &QuotaManager{} }

// ApplyDirectoryQuota always reports ErrProjectQuotaUnsupported on non-Linux.
func (*QuotaManager) ApplyDirectoryQuota(_, _ string, _ []string, limitBytes int64) error {
	if limitBytes <= 0 {
		return nil
	}
	return ErrProjectQuotaUnsupported
}

// ReleaseActor is a no-op on non-Linux builds.
func (*QuotaManager) ReleaseActor(string) error { return nil }
