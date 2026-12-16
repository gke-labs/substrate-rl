#!/usr/bin/env bash

# Copyright 2026 The Agent Substrate Authors
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Unit tests for draft-checkpoint-release.sh.
# Makes no network calls.

set -o errexit -o nounset -o pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DRAFT_SCRIPT="${SCRIPT_DIR}/draft-checkpoint-release.sh"

unset GITHUB_REPOSITORY

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

assert_contains() {
  local haystack="$1" needle="$2" msg="$3"
  if ! grep -Fq "${needle}" <<<"${haystack}"; then
    fail "${msg}: missing '${needle}' in output"
  fi
}

assert_not_contains() {
  local haystack="$1" needle="$2" msg="$3"
  if grep -Fq "${needle}" <<<"${haystack}"; then
    fail "${msg}: unexpected '${needle}' in output"
  fi
}

assert_fails() {
  local msg="$1"
  shift
  if "$@" >/dev/null 2>&1; then
    fail "${msg}: expected non-zero exit"
  fi
}

# Valid checkpoint tag with matching report.
notes_out="$("${DRAFT_SCRIPT}" --dry-run "substrate-rl-1.1-2026-12-11")"
assert_contains "${notes_out}" "substrate-rl-1.1-2026-12-11" "dry-run tag"
assert_contains "${notes_out}" "ghcr.io/gke-labs/substrate-rl" "dry-run image repo"
assert_contains "${notes_out}" "cd substrate-rl" "dry-run checkout dir"
assert_contains "${notes_out}" "_fork/checkpoints/2026-12-11-substrate-1.1.md" "dry-run checkpoint report link"
assert_contains "${notes_out}" "_fork/divergence.md" "dry-run divergence ledger link"
assert_contains "${notes_out}" "image-provider-riptide" "dry-run riptide image mention"
assert_contains "${notes_out}" "ateworker-firecracker" "dry-run firecracker image mention"

# Numeric suffix still resolves the date's checkpoint report.
suffix_out="$("${DRAFT_SCRIPT}" --dry-run "substrate-rl-1.1-2026-12-11-2")"
assert_contains "${suffix_out}" "substrate-rl-1.1-2026-12-11-2" "dry-run suffixed tag"
assert_contains "${suffix_out}" "_fork/checkpoints/2026-12-11-substrate-1.1.md" "dry-run suffixed report link"

# Always links the divergence ledger even when no report matches the tag date.
no_report_out="$("${DRAFT_SCRIPT}" --dry-run "substrate-rl-12.0-2026-12-12-10")"
assert_contains "${no_report_out}" "_fork/divergence.md" "dry-run ledger link without report"
assert_not_contains "${no_report_out}" "_fork/checkpoints/" "dry-run omits missing report link"

# Invalid tags (including upstream semver and unprefixed substrate tags) are rejected.
for bad_tag in \
  "substrate-1.1-2026-12-11" \
  "checkpoint/substrate-1.1/2026-12-11" \
  "substrate-rl-1.1-latest" \
  "substrate-rl-1.1-2026-12-11-foo" \
  "substrate-rl-1-2026-12-11" \
  "v1.2.3" \
  "v1.1.0-rc.1" \
  ""; do
  assert_fails "invalid tag '${bad_tag}'" "${DRAFT_SCRIPT}" --dry-run "${bad_tag}"
done

echo "PASS: draft-checkpoint-release-test.sh"
