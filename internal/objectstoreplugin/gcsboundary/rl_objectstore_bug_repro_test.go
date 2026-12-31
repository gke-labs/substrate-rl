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

//go:build bug_repro

// FORK-ONLY(substrate-rl): regression repro for doubled trailing slash in
// objectstore.BucketPrefix and gcsboundary.FromGrants.

package gcsboundary

import (
	"testing"

	"go.ate.dev/substrate/internal/objectstore"
	"go.ate.dev/substrate/internal/objectstoreplugin/actorscope"
	"go.ate.dev/substrate/internal/resources"
)

// TestRLBugRepro_FromGrantsTrailingSlashDoublesSeparator checks that a storage
// prefix already ending in "/" is either rejected by ParseStoragePrefix or
// normalized to keep a single trailing separator instead of producing "//".
func TestRLBugRepro_FromGrantsTrailingSlashDoublesSeparator(t *testing.T) {
	if _, err := resources.ParseStoragePrefix("gs://bucket/root"); err != nil {
		t.Fatalf("baseline ParseStoragePrefix(gs://bucket/root): %v", err)
	}
	pfx, err := resources.ParseStoragePrefix("gs://bucket/root/")
	if err != nil {
		// Rejecting a trailing slash at parse time also satisfies the contract.
		t.Logf("ParseStoragePrefix rejected trailing slash: %v", err)
		return
	}
	bucket, path, err := objectstore.BucketPrefix(pfx)
	if err != nil {
		t.Fatalf("BucketPrefix: %v", err)
	}
	if bucket != "bucket" || path != "root/" {
		t.Errorf("BucketPrefix(%q) = (%q, %q), want (%q, %q)", pfx, bucket, path, "bucket", "root/")
	}
	rules, err := FromGrants([]actorscope.Grant{{Prefix: pfx, Access: actorscope.ReadOnly}})
	if err != nil {
		t.Fatalf("FromGrants: %v", err)
	}
	const want = "projects/_/buckets/bucket/objects/root/"
	if rules[0].ObjectPrefix != want {
		t.Errorf("FromGrants(%q) ObjectPrefix = %q, want %q", pfx, rules[0].ObjectPrefix, want)
	}
}
