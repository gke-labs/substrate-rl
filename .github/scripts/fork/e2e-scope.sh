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

# FORK-ONLY(substrate-rl): decides which e2e lanes pr-workflow.yaml runs.
#
#   - PR changing only docs, site, CI config, formal models, or build/test
#     tools that run-tests already exercises: no e2e.
#   - PR touching non-test preview-gated fork paths: envoy, preview off and on,
#     ipv4.
#   - Other PRs, merge queue, push to dev: envoy, preview off, ipv4.
#   - Weekly schedule, pushes to and PRs into substrate-*, and pushes to
#     sync/preview-*: every lane (both dataplanes, preview off and on, ipv4 and
#     ipv6).
#
# Reads EVENT, BASE_REF, REF_NAME, MERGE_GROUP_BASE_REF, and GITHUB_OUTPUT.
# Optional CHANGED_FILES (newline-separated) overrides `git diff HEAD^1 HEAD`
# for unit tests.

set -o errexit -o nounset -o pipefail

NO_E2E_PATHS='^(docs/|site/|\.agents/|\.github/|tools/|_fork/tools/|_fork/formal/|_fork/\.golangci-(security|boundary)\.yaml$|LICENSE$)|\.md$|^hack/tools/(buf|code-generator|controller-gen|go-licenses|golangci-lint|gotestsum|kube-api-linter|protoc-gen-go|protoc-gen-go-grpc|setup-envtest)/|^_fork/extern/[^/]+/hack/tools/'

# Non-test paths that implement fork preview-gated features (ActorGPUs,
# EphemeralStorageLimit, PrivilegedContainers, UnmaskedProcMount,
# ImageProviderPlugin, IngressCache).
PREVIEW_E2E_PATHS='^(internal/preview/|internal/localstorage/|internal/e2e/preview\.go$|cmd/ateapi/internal/apivalidation/actor_template_.*rl\.go$|cmd/ateapi/internal/scheduling/gpu_rl\.go$|cmd/atecontroller/internal/controllers/workerpool_(gpu|disk_rl|jailer_rl)\.go$|cmd/ateworker-gvisor/gpu\.go$|cmd/atelet/(imageprovider_.*|oci|main)\.go$|cmd/atenet/internal/router/(dataplane|xds)\.go$|cmd/dataplane/envoy/dynamic-modules/ingress-cache/|_fork/extern/image-provider-plugin)'

EVENT="${EVENT:-}"
BASE_REF="${BASE_REF:-}"
REF_NAME="${REF_NAME:-}"
MERGE_GROUP_BASE_REF="${MERGE_GROUP_BASE_REF:-}"
OUT="${GITHUB_OUTPUT:-/dev/stdout}"

run=true
full=false
preview_on=false

case "${EVENT}" in
  schedule)
    full=true
    ;;
  push)
    if [[ "${REF_NAME}" == substrate-* || "${REF_NAME}" == sync/preview-* ]]; then
      full=true
    fi
    ;;
  merge_group)
    if [[ "${MERGE_GROUP_BASE_REF}" == refs/heads/substrate-* ]]; then
      full=true
    fi
    ;;
  pull_request)
    if [[ "${BASE_REF}" == substrate-* ]]; then
      full=true
    else
      if [[ -n "${CHANGED_FILES+x}" ]]; then
        changed="${CHANGED_FILES}"
      else
        # HEAD is the merge commit; its first parent is the base branch.
        changed="$(git diff --name-only HEAD^1 HEAD)"
      fi
      code="$(printf '%s\n' "${changed}" | grep -v -E '^$' | grep -v -E "${NO_E2E_PATHS}" || true)"
      # A change to pr-workflow.yaml or this script counts as code.
      wf="$(printf '%s\n' "${changed}" | grep -x -E '\.github/workflows/pr-workflow\.yaml|\.github/scripts/fork/e2e-scope\.sh' || true)"
      if [[ -z "${code}" && -z "${wf}" ]]; then
        run=false
      else
        preview_hits="$(printf '%s\n' "${code}" \
          | grep -v -E '(_test\.go|/go\.(mod|sum)|/testdata/)$' \
          | grep -v -E '/testdata/' \
          | grep -E "${PREVIEW_E2E_PATHS}" || true)"
        if [[ -n "${preview_hits}" ]]; then
          preview_on=true
        fi
      fi
    fi
    ;;
esac

if [[ "${full}" == true ]]; then
  dataplanes='["envoy", "agentgateway"]'
  previews='["off", "on"]'
  ip_families='["ipv4", "ipv6"]'
elif [[ "${preview_on}" == true ]]; then
  dataplanes='["envoy"]'
  previews='["off", "on"]'
  ip_families='["ipv4"]'
else
  dataplanes='["envoy"]'
  previews='["off"]'
  ip_families='["ipv4"]'
fi

result="$(printf 'run=%s\ndataplanes=%s\npreviews=%s\nip_families=%s\n' \
  "${run}" "${dataplanes}" "${previews}" "${ip_families}")"
if [[ "${OUT}" == "/dev/stdout" ]]; then
  printf '%s\n' "${result}"
else
  printf '%s\n' "${result}" | tee -a "${OUT}"
fi
