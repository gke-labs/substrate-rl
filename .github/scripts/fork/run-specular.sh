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

# FORK-ONLY(substrate-rl): runs `specular ci` for one initialized modeling
# target on a dedicated self-hosted runner. Called by
# .github/workflows/fork-specular.yml.

set -o errexit -o nounset -o pipefail

legacy_vars=(
  LEGACY_SPECULA_CI_DIR
  LEGACY_SPECULA_AGENT
  LEGACY_SPECULA_MODEL
  LEGACY_SPECULA_EFFORT
  LEGACY_SPECULA_CI_ENVIRONMENT
  LEGACY_SPECULA_CI_BRANCH
)
for var_name in "${legacy_vars[@]}"; do
  if [[ -n "${!var_name:-}" ]]; then
    echo "error: rename legacy SPECULA_* repository variables to SPECULAR_*" >&2
    exit 1
  fi
done

: "${SPECULAR_CI_DIR:?Set the SPECULAR_CI_DIR repository variable}"
: "${SPECULAR_MODEL:?Set an explicit SPECULAR_MODEL repository variable}"
: "${GITHUB_WORKSPACE:?GITHUB_WORKSPACE must be set}"
: "${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must be set}"
: "${REPORTS:?REPORTS must be set}"

agent="${SPECULAR_AGENT:-codex}"
effort="${SPECULAR_EFFORT:-high}"
target="${SPECULAR_TARGET:-leases}"
branch="${TARGET_BRANCH:-dev}"
revision="${TARGET_REVISION:-}"
force="${FORCE_CHECK:-false}"

case "${target}" in
  leases|authz|controlapi) ;;
  *)
    echo "error: unsupported SPECULAR_TARGET '${target}' (expected leases, authz, or controlapi)" >&2
    exit 1
    ;;
esac

if [[ "${GITHUB_EVENT_NAME}" != "workflow_dispatch" && "${GITHUB_EVENT_NAME}" != "schedule" ]]; then
  echo "error: unsupported event '${GITHUB_EVENT_NAME}' (only workflow_dispatch and schedule are allowed)" >&2
  exit 1
fi

if [[ "${branch}" != "dev" && ! "${branch}" =~ ^sync/preview-[A-Za-z0-9._-]+$ ]]; then
  echo "error: unsupported TARGET_BRANCH '${branch}' (expected dev or sync/preview-*)" >&2
  exit 1
fi
if [[ "${branch}" == *".."* ]]; then
  echo "error: TARGET_BRANCH must not contain '..'" >&2
  exit 1
fi

if [[ -n "${revision}" && ! "${revision}" =~ ^[0-9a-fA-F]{7,40}$ ]]; then
  echo "error: TARGET_REVISION must be a 7-to-40 character hex commit SHA" >&2
  exit 1
fi

if ! command -v specular >/dev/null 2>&1; then
  echo "error: specular is not installed on PATH on this runner" >&2
  exit 1
fi

# Each branch and target keeps its own persistent CI directory outside the
# checkout. Replace '/' with '--' so sync/preview-* maps to one directory name.
branch_key="${branch//\//--}"
target_ci_dir="${SPECULAR_CI_DIR%/}/${branch_key}/${target}"
if [[ ! -d "${target_ci_dir}" ]]; then
  echo "error: CI directory '${target_ci_dir}' does not exist; initialize it with 'specular run --ci-init' first" >&2
  exit 1
fi

# Do not pre-create REPORTS; `specular ci` requires a directory that does not exist yet.
if [[ -e "${REPORTS}" ]]; then
  echo "error: REPORTS path '${REPORTS}' already exists" >&2
  exit 1
fi

args=(
  "--ci-dir=${target_ci_dir}"
  "--artifact=${GITHUB_WORKSPACE}"
  "--reports-dir=${REPORTS}"
  "--agent=${agent}"
  "--model=${SPECULAR_MODEL}"
  "--effort=${effort}"
  "--branch=${branch}"
)

if [[ -n "${revision}" ]]; then
  args+=("--revision=${revision}")
fi
if [[ "${force}" == "true" ]]; then
  args+=("--force")
fi

# Use the trusted Specular installation on the runner.
exec specular ci "${args[@]}"
