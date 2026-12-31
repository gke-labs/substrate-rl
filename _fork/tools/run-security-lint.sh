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
# rowserrcheck, sqlclosecheck) and the raw-API boundary gate
# (_fork/.golangci-boundary.yaml and _fork/tools/boundarycheck).
#
# --new-from-rev runs both the security linters and the boundary gate on new
# lines since <rev>. --full runs the security linters across fork-owned
# packages and _fork/extern modules. --boundary-full runs the boundary gate
# across all scoped packages for local auditing.
#
# Usage:
#   run-security-lint.sh --new-from-rev <rev>
#   run-security-lint.sh --full
#   run-security-lint.sh --boundary-full

set -o errexit -o nounset -o pipefail

MODE="${1:-}"
REV=""

case "${MODE}" in
  --new-from-rev)
    if [[ $# -ne 2 || -z "${2}" ]]; then
      echo "usage: $0 --new-from-rev <rev>" >&2
      exit 2
    fi
    REV="${2}"
    ;;
  --full|--boundary-full)
    if [[ $# -ne 1 ]]; then
      echo "usage: $0 (--new-from-rev <rev> | --full | --boundary-full)" >&2
      exit 2
    fi
    ;;
  *)
    echo "usage: $0 (--new-from-rev <rev> | --full | --boundary-full)" >&2
    exit 2
    ;;
esac

ROOT="$(git rev-parse --show-toplevel)"
cd "${ROOT}"

CFG="${ROOT}/_fork/.golangci-security.yaml"
BOUNDARY_CFG="${ROOT}/_fork/.golangci-boundary.yaml"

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
BOUNDARY_ROOT_PKGS=(
  ./cmd/...
  ./internal/...
  ./pkg/...
)
BOUNDARY_FS_DIRS=(
  cmd/ateworker-firecracker
  cmd/ateworker-microvm
  cmd/ateworker-gvisor
  internal/imagecache
  internal/tarutil
)
BOUNDARY_HTTP_DIRS=(
  cmd
  internal
  pkg
)
for mod in "${EXTERN_MODULES[@]}"; do
  BOUNDARY_HTTP_DIRS+=("_fork/extern/${mod}")
done
# Go's ./... skips _-prefixed directories, so list in-module _fork Go tools
# explicitly when present.
FORK_TOOL_PKGS=()
if [[ -d "${ROOT}/_fork/formal/tools/godecls" ]]; then
  FORK_TOOL_PKGS+=(./_fork/formal/tools/godecls/...)
fi
if [[ -d "${ROOT}/_fork/tools/boundarycheck" ]]; then
  FORK_TOOL_PKGS+=(./_fork/tools/boundarycheck/...)
fi

failed=()
UNTRACKED_FILE=""
cleanup() {
  if [[ -n "${UNTRACKED_FILE}" ]]; then
    rm -f "${UNTRACKED_FILE}"
  fi
}
trap cleanup EXIT

run_boundary() {
  local rev="${1:-}"
  local lint_args=()
  local lint_env=("GOOS=linux")
  local bc_args=()
  local dir
  local mod
  local label="full"
  local untracked
  local git_cfg_idx

  if [[ -n "${rev}" ]]; then
    lint_args+=(--new-from-rev="${rev}")
    # Disable rename detection in revgrep's git diff (git >= 2.31) so files
    # moved into a scoped directory are checked as new while keeping
    # --new-from-rev's untracked-file and --relative handling.
    git_cfg_idx="${GIT_CONFIG_COUNT:-0}"
    lint_env+=(
      "GIT_CONFIG_COUNT=$((git_cfg_idx + 1))"
      "GIT_CONFIG_KEY_${git_cfg_idx}=diff.renames"
      "GIT_CONFIG_VALUE_${git_cfg_idx}=false"
    )
    label="new from ${rev}"
  fi

  for dir in "${BOUNDARY_FS_DIRS[@]}"; do
    bc_args+=(-fs-dir "${dir}")
  done
  for dir in "${BOUNDARY_HTTP_DIRS[@]}"; do
    bc_args+=(-http-dir "${dir}")
  done

  echo "==> boundary lint (root, ${label})"
  if ! env "${lint_env[@]}" "${LINT}" run -c "${BOUNDARY_CFG}" ${lint_args[@]+"${lint_args[@]}"} "${BOUNDARY_ROOT_PKGS[@]}"; then
    failed+=("boundary-root")
  fi
  for mod in "${EXTERN_MODULES[@]}"; do
    echo "==> boundary lint (_fork/extern/${mod}, ${label})"
    if ! (cd "${ROOT}/_fork/extern/${mod}" && env "${lint_env[@]}" "${LINT}" run -c "${BOUNDARY_CFG}" ${lint_args[@]+"${lint_args[@]}"} ./...); then
      failed+=("boundary-_fork/extern/${mod}")
    fi
  done

  echo "==> boundarycheck (${label})"
  if [[ -n "${rev}" ]]; then
    bc_args+=(-diff-stdin)
    if ! UNTRACKED_FILE="$(mktemp)"; then
      echo "failed to create temporary file for untracked Go files" >&2
      failed+=("boundarycheck-untracked")
    elif ! git ls-files -z --others --exclude-standard -- '*.go' > "${UNTRACKED_FILE}"; then
      echo "failed to list untracked Go files" >&2
      failed+=("boundarycheck-untracked")
    else
      while IFS= read -r -d '' untracked; do
        if [[ -n "${untracked}" ]]; then
          bc_args+=(-new-file "${untracked}")
        fi
      done < "${UNTRACKED_FILE}"
      if ! git -c core.quotePath=false diff -U0 --no-renames --no-color --no-ext-diff --src-prefix=a/ --dst-prefix=b/ "${rev}" -- '*.go' \
        | go run ./_fork/tools/boundarycheck "${bc_args[@]}"; then
        failed+=("boundarycheck")
      fi
    fi
    if [[ -n "${UNTRACKED_FILE}" ]]; then
      rm -f "${UNTRACKED_FILE}"
      UNTRACKED_FILE=""
    fi
  else
    if ! go run ./_fork/tools/boundarycheck "${bc_args[@]}"; then
      failed+=("boundarycheck")
    fi
  fi
}

case "${MODE}" in
  --new-from-rev)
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
    echo "==> boundarycheck unit tests"
    if ! go test -race ./_fork/tools/boundarycheck/...; then
      failed+=("boundarycheck-test")
    fi
    run_boundary "${REV}"
    ;;
  --full)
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
    echo "==> boundarycheck unit tests"
    if ! go test -race ./_fork/tools/boundarycheck/...; then
      failed+=("boundarycheck-test")
    fi
    ;;
  --boundary-full)
    run_boundary ""
    ;;
esac

if [[ ${#failed[@]} -gt 0 ]]; then
  echo "security lint failed:" >&2
  printf '  %s\n' "${failed[@]}" >&2
  exit 1
fi
