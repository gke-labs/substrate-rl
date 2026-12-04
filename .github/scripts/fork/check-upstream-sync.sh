#!/usr/bin/env bash
set -euo pipefail

UPSTREAM_URL="${UPSTREAM_URL:-https://github.com/agent-substrate/substrate.git}"
UPSTREAM_BRANCH="${UPSTREAM_BRANCH:-main}"

if ! git remote get-url upstream >/dev/null 2>&1; then
  git remote add upstream "${UPSTREAM_URL}"
fi
git fetch upstream "${UPSTREAM_BRANCH}" --quiet

BEHIND=$(git rev-list --count "HEAD..upstream/${UPSTREAM_BRANCH}")
AHEAD=$(git rev-list --count "upstream/${UPSTREAM_BRANCH}..HEAD")

if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
  {
    echo "## Upstream Sync Status"
    echo ""
    echo "- **Upstream:** \`agent-substrate/substrate\` (\`${UPSTREAM_BRANCH}\`)"
    echo "- **Commits behind upstream:** ${BEHIND}"
    echo "- **Commits ahead of upstream:** ${AHEAD}"
    echo ""
  } >> "${GITHUB_STEP_SUMMARY}"
fi

if [[ "${BEHIND}" -gt 0 ]]; then
  if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
    {
      echo "### Recent Unsynced Upstream Commits (up to 20)"
      echo '```text'
      git log --oneline -n 20 "HEAD..upstream/${UPSTREAM_BRANCH}"
      echo '```'
      echo ""
      echo "Follow \`docs/upstreaming.md\` (Section 3) or use the \`sync-upstream\` skill to fast-forward \`upstream-main\` and open a \`sync/upstream-YYYY-MM-DD\` PR."
    } >> "${GITHUB_STEP_SUMMARY}"
  fi
  echo "::notice::substrate-rl is ${BEHIND} commit(s) behind agent-substrate/substrate (${UPSTREAM_BRANCH})."
else
  if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
    echo "substrate-rl is up to date with agent-substrate/substrate (${UPSTREAM_BRANCH})." >> "${GITHUB_STEP_SUMMARY}"
  fi
  echo "Up to date with upstream/${UPSTREAM_BRANCH}."
fi
