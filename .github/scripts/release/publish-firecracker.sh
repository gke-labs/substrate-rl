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

# FORK-ONLY(substrate-rl): Build and push the linux/amd64 Firecracker worker
# image (`ateworker-firecracker`) alongside the standard release images.
#
# Expected environment variables:
#   VERSION                Release tag (e.g. substrate-rl-1.1-2026-12-16).
#   KO_DOCKER_REPO         Target image repository (e.g. ghcr.io/gke-labs/substrate-rl).
#   ATE_PUBLISH_OVERWRITE  Optional; set to "true" to rebuild an existing tag.

set -o errexit -o nounset -o pipefail

: "${VERSION:?VERSION must be set}"
: "${KO_DOCKER_REPO:?KO_DOCKER_REPO must be set}"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(git -C "${SCRIPT_DIR}" rev-parse --show-toplevel)"
REPO="${GITHUB_REPOSITORY:-gke-labs/substrate-rl}"
IMAGE_REPO="${KO_DOCKER_REPO%/}"
TARGET_REF="${IMAGE_REPO}/ateworker-firecracker:${VERSION}"

inspect_published_amd64() {
  local ref="$1"
  local quiet="${2:-false}"
  local inspect_out
  if ! inspect_out="$(docker buildx imagetools inspect "${ref}" 2>&1)"; then
    if [[ "${quiet}" != "true" ]]; then
      echo "${inspect_out}" >&2
    fi
    return 1
  fi
  if grep -q 'Platform:.*linux/amd64' <<<"${inspect_out}"; then
    echo "${inspect_out}"
    return 0
  fi
  local platform
  if platform="$(docker buildx imagetools inspect --format '{{.Image.OS}}/{{.Image.Architecture}}' "${ref}" 2>/dev/null)" \
    && [[ "${platform}" == "linux/amd64" ]]; then
    echo "${inspect_out}"
    echo "Single-manifest platform: ${platform}"
    return 0
  fi
  if [[ "${quiet}" != "true" ]]; then
    echo "${inspect_out}" >&2
    echo "error: ${ref} does not contain a linux/amd64 manifest" >&2
  fi
  return 1
}

if [[ "${ATE_PUBLISH_OVERWRITE:-false}" != "true" ]] && inspect_published_amd64 "${TARGET_REF}" true; then
  echo "ateworker-firecracker already published at ${TARGET_REF} (linux/amd64); skipping build."
  exit 0
fi

cd "${ROOT}"
KO_BIN="${KO_BIN:-$(go -C hack/tools/ko tool -n ko)}"
REVISION="$(git rev-parse HEAD)"
COMMIT_DATE="$(git show -s --format=%cI HEAD)"
VERSION_PKG="go.ate.dev/substrate/internal/version"

ref=""
for attempt in 1 2 3; do
  if ref="$(KO_CONFIG_PATH="${ROOT}/.ko.yaml" \
    KO_DOCKER_REPO="${IMAGE_REPO}" \
    KO_DEFAULTPLATFORMS="linux/amd64" \
    "${KO_BIN}" build --base-import-paths ./cmd/ateworker-firecracker \
      --tags="${VERSION}" \
      --platform="linux/amd64" \
      --ldflags="-X=${VERSION_PKG}.Version=${VERSION}" \
      --ldflags="-X=${VERSION_PKG}.Commit=${REVISION}" \
      --ldflags="-X=${VERSION_PKG}.BuildDate=${COMMIT_DATE}" \
      --image-label="org.opencontainers.image.source=https://github.com/${REPO}" \
      --image-label="org.opencontainers.image.revision=${REVISION}" \
      --image-label="org.opencontainers.image.version=${VERSION}")"; then
    break
  fi
  if [[ "${attempt}" -eq 3 ]]; then
    exit 1
  fi
  sleep $((attempt * 10))
done

echo "Published ateworker-firecracker: ${ref}"
inspect_published_amd64 "${TARGET_REF}"
