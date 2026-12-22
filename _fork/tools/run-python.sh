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

# Runs Python with the hash-pinned _fork/tools/venv provisioned from
# _fork/tools/requirements.txt (using uv when available, else hack/util/venv.sh).

set -o errexit -o nounset -o pipefail

TOOLS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "${TOOLS_DIR}/../.." && pwd)"
VENV="${TOOLS_DIR}/venv"
REQ="${TOOLS_DIR}/requirements.txt"
STAMP="${VENV}/.requirements.sha256"

if command -v sha256sum >/dev/null 2>&1; then
  REQ_HASH="$(sha256sum "${REQ}" | awk '{print $1}')"
else
  REQ_HASH="$(shasum -a 256 "${REQ}" | awk '{print $1}')"
fi

if [[ ! -x "${VENV}/bin/python3" || ! -x "${VENV}/bin/pip" || ! -f "${STAMP}" || "$(cat "${STAMP}")" != "${REQ_HASH}" ]]; then
  if command -v uv >/dev/null 2>&1; then
    uv venv --seed --python-preference system --python python3 --clear --quiet "${VENV}"
    uv pip install --python "${VENV}/bin/python3" --quiet --require-hashes -r "${REQ}"
  else
    [[ -x "${VENV}/bin/pip" ]] || rm -rf "${VENV}"
    source "${ROOT}/hack/util/venv.sh"
    ensure_venv "${VENV}"
    venv_sync_requirements "${VENV}" "${REQ}"
  fi
  printf '%s\n' "${REQ_HASH}" > "${STAMP}"
fi

exec "${VENV}/bin/python3" "$@"
