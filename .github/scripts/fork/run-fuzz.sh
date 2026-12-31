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

# FORK-ONLY(substrate-rl): discover and run Go fuzz targets across the root
# module and _fork/extern/image-provider-plugin-nydus-erofs.
#
# Environment variables:
#   FUZZTIME             Duration or iteration count per target (default: 30s).
#   FUZZ_MINIMIZE_TIME   Per-input minimization budget (default: 2s).
#   GOMEMLIMIT           Go runtime soft memory limit (default: 4GiB).
#   FUZZ_TARGET_TIMEOUT  Wall-clock timeout per target including build (default: 10m).
#   ARTIFACTS            Directory for per-target logs and summary.txt.
#   FUZZ_MODULES         Optional space-separated module paths relative to repo root.

set -o errexit -o nounset -o pipefail

ROOT="$(git rev-parse --show-toplevel)"
cd "${ROOT}"

FUZZTIME="${FUZZTIME:-30s}"
FUZZ_MINIMIZE_TIME="${FUZZ_MINIMIZE_TIME:-2s}"
GOMEMLIMIT="${GOMEMLIMIT:-4GiB}"
FUZZ_TARGET_TIMEOUT="${FUZZ_TARGET_TIMEOUT:-10m}"
ARTIFACTS="${ARTIFACTS:-${ROOT}/_artifacts/fuzz}"
export GOMEMLIMIT

mkdir -p "${ARTIFACTS}"
SUMMARY="${ARTIFACTS}/summary.txt"
: > "${SUMMARY}"

if [[ ! "${FUZZTIME}" =~ ^[1-9][0-9]*([smhx]|ms|us|ns)$ ]]; then
  echo "ERROR: invalid FUZZTIME=${FUZZTIME} (expected e.g. 30s, 2m, or 100x)" | tee -a "${SUMMARY}" >&2
  exit 2
fi

if [[ ! "${FUZZ_MINIMIZE_TIME}" =~ ^[0-9]+([smhx]|ms|us|ns)$ ]]; then
  echo "ERROR: invalid FUZZ_MINIMIZE_TIME=${FUZZ_MINIMIZE_TIME}" | tee -a "${SUMMARY}" >&2
  exit 2
fi

if [[ ! "${FUZZ_TARGET_TIMEOUT}" =~ ^[1-9][0-9]*[smh]?$ ]]; then
  echo "ERROR: invalid FUZZ_TARGET_TIMEOUT=${FUZZ_TARGET_TIMEOUT}" | tee -a "${SUMMARY}" >&2
  exit 2
fi

if [[ -n "${FUZZ_MODULES:-}" ]]; then
  read -r -a MODULES <<< "${FUZZ_MODULES}"
else
  MODULES=(
    "."
    "_fork/extern/image-provider-plugin-nydus-erofs"
  )
fi

{
  echo "FUZZTIME=${FUZZTIME}"
  echo "FUZZ_MINIMIZE_TIME=${FUZZ_MINIMIZE_TIME}"
  echo "GOMEMLIMIT=${GOMEMLIMIT}"
  echo "FUZZ_TARGET_TIMEOUT=${FUZZ_TARGET_TIMEOUT}"
} >> "${SUMMARY}"

total_targets=0
failed=()

for mod in "${MODULES[@]}"; do
  mod_dir="${ROOT}/${mod}"
  if [[ ! -f "${mod_dir}/go.mod" ]]; then
    echo "ERROR: missing go.mod in ${mod}" | tee -a "${SUMMARY}" >&2
    failed+=("${mod}:missing-go.mod")
    continue
  fi

  echo "==> Discovering fuzz targets in ${mod}"
  pkg_list_out=""
  if ! pkg_list_out="$(
    cd "${mod_dir}" && go list -f '{{.ImportPath}}	{{.Dir}}	{{join .TestGoFiles " "}} {{join .XTestGoFiles " "}}' ./...
  )"; then
    echo "FAIL ${mod} go-list" | tee -a "${SUMMARY}" >&2
    failed+=("${mod}:go-list")
    continue
  fi
  pkg_lines=()
  if [[ -n "${pkg_list_out}" ]]; then
    while IFS= read -r pkg_line; do
      pkg_lines+=("${pkg_line}")
    done <<< "${pkg_list_out}"
  fi

  candidates=()
  for line in ${pkg_lines[@]+"${pkg_lines[@]}"}; do
    IFS=$'\t' read -r import_path pkg_dir test_files_str <<< "${line}"
    [[ -n "${test_files_str// /}" ]] || continue
    read -r -a test_files <<< "${test_files_str}"
    has_fuzz=0
    for tf in "${test_files[@]}"; do
      if grep -qE '^func Fuzz[^a-z[:space:]]' "${pkg_dir}/${tf}"; then
        has_fuzz=1
        break
      fi
    done
    if [[ "${has_fuzz}" -eq 1 ]]; then
      candidates+=("${import_path}")
    fi
  done

  for pkg in ${candidates[@]+"${candidates[@]}"}; do
    list_out=""
    if ! list_out="$(cd "${mod_dir}" && go test -list '^Fuzz' "${pkg}" 2>&1)"; then
      echo "${list_out}" >&2
      echo "FAIL ${mod} ${pkg} list" | tee -a "${SUMMARY}" >&2
      failed+=("${mod}:${pkg}:list")
      continue
    fi

    targets=()
    while IFS= read -r entry; do
      if [[ "${entry}" =~ ^Fuzz[^[:space:]]*$ ]]; then
        targets+=("${entry}")
      fi
    done <<< "${list_out}"

    for target in ${targets[@]+"${targets[@]}"}; do
      total_targets=$((total_targets + 1))
      mod_label="${mod}"
      if [[ "${mod_label}" == "." ]]; then
        mod_label="root"
      fi
      # Avoid a leading dot so actions/upload-artifact v4 does not skip the log as hidden.
      safe="${mod_label}_${pkg}_${target}"
      safe="${safe//[^A-Za-z0-9_-]/_}"
      log="${ARTIFACTS}/${safe}.log"
      echo "==> Fuzzing ${mod} ${pkg} ${target} (fuzztime=${FUZZTIME}, GOMEMLIMIT=${GOMEMLIMIT})"
      if (cd "${mod_dir}" && timeout "${FUZZ_TARGET_TIMEOUT}" go test -run='^$' -fuzz="^${target}$" -fuzztime="${FUZZTIME}" -fuzzminimizetime="${FUZZ_MINIMIZE_TIME}" "${pkg}") 2>&1 | tee "${log}"; then
        echo "PASS ${mod} ${pkg} ${target}" >> "${SUMMARY}"
      else
        echo "FAIL ${mod} ${pkg} ${target}" >> "${SUMMARY}"
        failed+=("${mod}:${pkg}:${target}")
      fi
    done
  done
done

echo "TOTAL_TARGETS=${total_targets}" | tee -a "${SUMMARY}"

if [[ "${total_targets}" -eq 0 ]]; then
  echo "ERROR: discovered 0 fuzz targets; failing closed" | tee -a "${SUMMARY}" >&2
  exit 1
fi

if [[ ${#failed[@]} -gt 0 ]]; then
  echo "ERROR: ${#failed[@]} fuzz target(s) or step(s) failed:" >&2
  printf '  %s\n' "${failed[@]}" >&2
  exit 1
fi
