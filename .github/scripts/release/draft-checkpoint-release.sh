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

# Creates a DRAFT GitHub release for a fork checkpoint tag on gke-labs/substrate-rl.
#
#   .github/scripts/release/draft-checkpoint-release.sh [--dry-run] <tag>
#
# --dry-run prints the release notes and exits without contacting GitHub. If a
# release for <tag> already exists, prints a notice and leaves it unchanged.

set -o errexit -o nounset -o pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(git -C "${SCRIPT_DIR}" rev-parse --show-toplevel)"
REPO="${GITHUB_REPOSITORY:-gke-labs/substrate-rl}"
RELEASE_IMAGE_REPO="ghcr.io/${REPO}"

usage() {
  echo "usage: $0 [--dry-run] <tag>" >&2
  exit 2
}

source "${ROOT}/hack/util/gh-retry.sh"

dry_run=false
if [[ "${1:-}" == --dry-run ]]; then
  dry_run=true
  shift
fi
[[ $# -eq 1 ]] || usage
tag="$1"

CHECKPOINT_RE='^substrate-rl-([0-9]+\.[0-9]+)-([0-9]{4}-[0-9]{2}-[0-9]{2})(-[0-9]+)?$'
if [[ ! "${tag}" =~ ${CHECKPOINT_RE} ]]; then
  echo "error: ${tag} is not a checkpoint tag (substrate-rl-X.Y-YYYY-MM-DD[-N])" >&2
  exit 1
fi
branch="substrate-${BASH_REMATCH[1]}"
date="${BASH_REMATCH[2]}"

ledger_link="[divergence ledger](https://github.com/${REPO}/blob/${tag}/_fork/divergence.md)"
if [[ -f "${ROOT}/_fork/checkpoints/${date}-${branch}.md" ]]; then
  links_line="See the [checkpoint report](https://github.com/${REPO}/blob/${tag}/_fork/checkpoints/${date}-${branch}.md) and ${ledger_link}."
else
  links_line="See the ${ledger_link}."
fi

notes="$(cat <<'EOF'
Fork checkpoint release `__TAG__`.

__LINKS__

## Highlights

_TODO: summarize notable changes and breaking notes from the checkpoint report before publishing._

## Images

Container images for this release are published as `__IMAGE_REPO__/<image>:__TAG__` for `linux/amd64` and `linux/arm64`. They cover the images listed in [Release images](https://github.com/__REPO__/blob/__TAG__/docs/dev/releasing.md#release-images) and `image-provider-riptide`, plus `ateworker-firecracker` (`linux/amd64` only).

## Install

From a checkout of `__TAG__`, with Go, install the release images into the current kubectl context. On GKE, the default `--sandbox-classes=gvisor,microvm` downloads microVM guest assets from GitHub and uploads them with `gcloud` to `gs://<bucket>-assets` (created with atelet read access by `tools/setup-gcp create bucket` and `create iam` in https://github.com/ai-on-gke/substrate-gke). Add `--kind` for a kind cluster, or `--sandbox-classes=gvisor` to skip microVM staging.

```sh
git clone --depth 1 --branch __TAG__ https://github.com/__REPO__.git
cd substrate-rl
go run ./cmd/ate-setup deploy ate-system \
  --image-repo __IMAGE_REPO__ --image-tag __TAG__ \
  --storage-bucket-name=<bucket> \
  --credential-provider='{"name":"k8s.io"}' \
  --ingress-allowed-spiffe-ids=<SPIFFE IDs of your ingress clients>
```

See [Installing pre-built images](https://github.com/__REPO__/blob/__TAG__/cmd/ate-setup/commands.md#installing-pre-built-images) for the flags.

## kubectl-ate

`kubectl-ate` is attached for Linux and macOS on amd64 and arm64. Download the binary for your platform and its `.sha256` file, check it, and put it on your `PATH` as `kubectl-ate`:

```sh
shasum -a 256 -c kubectl-ate-linux-amd64.sha256
install -m 0755 kubectl-ate-linux-amd64 ~/.local/bin/kubectl-ate
```
EOF
)"
notes="${notes//__LINKS__/${links_line}}"
notes="${notes//__IMAGE_REPO__/${RELEASE_IMAGE_REPO}}"
notes="${notes//__REPO__/${REPO}}"
notes="${notes//__TAG__/${tag}}"

echo "Release notes for ${tag}:"
echo
echo "${notes}"
echo

if [[ "${dry_run}" == true ]]; then
  echo "Dry run: no release created."
  exit 0
fi

existing="$(gh_with_retries api "repos/${REPO}/releases" --paginate \
  | jq -r --arg tag "${tag}" '.[] | select(.tag_name == $tag) | .id')"
if [[ -n "${existing}" ]]; then
  echo "A release for ${tag} already exists; left unchanged."
  exit 0
fi

gh release create "${tag}" --repo "${REPO}" --draft --verify-tag --title "${tag}" --notes-file - <<<"${notes}"
