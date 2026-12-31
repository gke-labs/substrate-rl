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

# FORK-ONLY(substrate-rl): test or lint every Go module under _fork/extern/.
# Root `go test ./...` and `golangci-lint run ./...` skip both `_`-prefixed
# directories and nested go.mod files, and GitHub Actions ignores nested
# .github/workflows/ci.yaml files inside _fork/extern/.
#
# Usage: test-extern-modules.sh <test|lint>

set -o errexit -o nounset -o pipefail

ROOT="$(git rev-parse --show-toplevel)"
cd "${ROOT}"

MODE="${1:-}"
if [[ "${MODE}" != "test" && "${MODE}" != "lint" ]]; then
  echo "usage: $0 <test|lint>" >&2
  exit 2
fi

MODULES=(
  image-provider-plugin
  image-provider-plugin-riptide
  image-provider-plugin-nydus-erofs
)

failed=()

if [[ "${MODE}" == "test" ]]; then
  ARTIFACTS="${ARTIFACTS:-${ROOT}/_artifacts/extern}"
  mkdir -p "${ARTIFACTS}"
  GOTESTSUM="$("${ROOT}/hack/run-tool.sh" --print-bin-path gotestsum)"

  for mod in "${MODULES[@]}"; do
    dir="${ROOT}/_fork/extern/${mod}"
    junit="${ARTIFACTS}/${mod}.xml"
    json="${ARTIFACTS}/${mod}.json"
    go -C "${ROOT}/tools/junittool" run . register "${junit}"
    echo "==> go test -race in _fork/extern/${mod}"
    if ! (cd "${dir}" && "${GOTESTSUM}" \
      --junitfile "${junit}" \
      --jsonfile "${json}" \
      --format pkgname-and-test-fails \
      --format-hide-empty-pkg \
      -- -race ./...); then
      failed+=("${mod}")
    fi
  done

  if ! go -C "${ROOT}/tools/junittool" run . verify -manifest "${ARTIFACTS}/expected-junit.txt"; then
    failed+=("junit-verify")
  fi
  go -C "${ROOT}/tools/junittool" run . report "${ARTIFACTS}" || true
else
  LINT="$("${ROOT}/hack/run-tool.sh" --print-bin-path golangci-lint)"
  for mod in "${MODULES[@]}"; do
    dir="${ROOT}/_fork/extern/${mod}"
    echo "==> golangci-lint in _fork/extern/${mod}"
    if ! (cd "${dir}" && GOOS=linux "${LINT}" run ./...); then
      failed+=("${mod}")
    fi
  done
fi

if [[ ${#failed[@]} -gt 0 ]]; then
  echo "extern ${MODE} failed:" >&2
  printf '  %s\n' "${failed[@]}" >&2
  exit 1
fi
