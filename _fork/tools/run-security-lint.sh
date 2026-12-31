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

# FORK-ONLY(substrate-rl): run _fork/.golangci-security.yaml (bodyclose, gosec,
# rowserrcheck, sqlclosecheck) against either new lines since a git revision or
# the full set of fork-owned packages and _fork/extern modules.
#
# Usage:
#   run-security-lint.sh --new-from-rev <rev>
#   run-security-lint.sh --full

set -o errexit -o nounset -o pipefail

ROOT="$(git rev-parse --show-toplevel)"
cd "${ROOT}"

CFG="${ROOT}/_fork/.golangci-security.yaml"
MODE="${1:-}"
REV=""

case "${MODE}" in
  --new-from-rev)
    REV="${2:-}"
    if [[ -z "${REV}" ]]; then
      echo "usage: $0 --new-from-rev <rev>" >&2
      exit 2
    fi
    ;;
  --full)
    ;;
  *)
    echo "usage: $0 (--new-from-rev <rev> | --full)" >&2
    exit 2
    ;;
esac

LINT="$("${ROOT}/hack/run-tool.sh" --print-bin-path golangci-lint)"
EXTERN_MODULES=(
  image-provider-plugin
  image-provider-plugin-riptide
  image-provider-plugin-nydus-erofs
)
FORK_ROOT_PKGS=(
  ./cmd/ateworker-firecracker/...
  ./internal/localstorage/...
)
# Go's ./... skips _-prefixed directories, so list in-module _fork Go tools
# explicitly when present.
FORK_TOOL_PKGS=()
if [[ -d "${ROOT}/_fork/formal/tools/godecls" ]]; then
  FORK_TOOL_PKGS+=(./_fork/formal/tools/godecls/...)
fi

failed=()

if [[ "${MODE}" == "--new-from-rev" ]]; then
  echo "==> security lint (root, new from ${REV})"
  if ! GOOS=linux "${LINT}" run -c "${CFG}" --new-from-rev="${REV}" ./... ${FORK_TOOL_PKGS[@]+"${FORK_TOOL_PKGS[@]}"}; then
    failed+=("root")
  fi
  for mod in "${EXTERN_MODULES[@]}"; do
    echo "==> security lint (_fork/extern/${mod}, new from ${REV})"
    if ! (cd "${ROOT}/_fork/extern/${mod}" && GOOS=linux "${LINT}" run -c "${CFG}" --new-from-rev="${REV}" ./...); then
      failed+=("_fork/extern/${mod}")
    fi
  done
else
  echo "==> security lint (fork-owned root packages)"
  if ! GOOS=linux "${LINT}" run -c "${CFG}" "${FORK_ROOT_PKGS[@]}" ${FORK_TOOL_PKGS[@]+"${FORK_TOOL_PKGS[@]}"}; then
    failed+=("root-fork-pkgs")
  fi
  for mod in "${EXTERN_MODULES[@]}"; do
    echo "==> security lint (_fork/extern/${mod})"
    if ! (cd "${ROOT}/_fork/extern/${mod}" && GOOS=linux "${LINT}" run -c "${CFG}" ./...); then
      failed+=("_fork/extern/${mod}")
    fi
  done
fi

if [[ ${#failed[@]} -gt 0 ]]; then
  echo "security lint failed:" >&2
  printf '  %s\n' "${failed[@]}" >&2
  exit 1
fi
