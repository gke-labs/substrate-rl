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

# FORK-ONLY(substrate-rl): verifies Lean 4 hygiene, source-to-model drift,
# AxiomAudit, golden conformance table freshness, trace_check CLI checks,
# atelet lease traces, and authz conformance tests.

set -o errexit -o nounset -o pipefail

ROOT="$(git rev-parse --show-toplevel)"
cd "${ROOT}"

if ! command -v lake >/dev/null 2>&1 && [[ -x "${HOME}/.elan/bin/lake" ]]; then
  export PATH="${HOME}/.elan/bin:${PATH}"
fi

if ! command -v lake >/dev/null 2>&1; then
  echo "verify_formal: lake not found on PATH" >&2
  exit 1
fi

LEAN_DIR="${ROOT}/_fork/formal/lean"
GOLDEN="${ROOT}/cmd/ateapi/internal/authz/testdata/rl_authz_model.golden.json"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT

echo "==> Checking Lean hygiene"
python3 -B "${ROOT}/_fork/formal/tools/check_lean_hygiene.py" "${LEAN_DIR}"

echo "==> Running formal tool unit tests"
python3 -B -m unittest "${ROOT}/_fork/formal/tools/model_drift_test.py"

echo "==> Checking modeled-code drift"
python3 -B "${ROOT}/_fork/formal/tools/model_drift.py"

echo "==> Building AxiomAudit, model_tables, and trace_check"
(
  cd "${LEAN_DIR}"
  lake build SubstrateFormal AxiomAudit model_tables trace_check
  lake exe model_tables "${TMP_DIR}/rl_authz_model.golden.json"
)

echo "==> Checking authz golden table freshness"
if ! diff -u "${GOLDEN}" "${TMP_DIR}/rl_authz_model.golden.json"; then
  echo "verify_formal: ${GOLDEN} is stale; regenerate with:" >&2
  echo "  (cd _fork/formal/lean && lake exe model_tables ../../../cmd/ateapi/internal/authz/testdata/rl_authz_model.golden.json)" >&2
  exit 1
fi

TRACE_CHECK_BIN="${LEAN_DIR}/.lake/build/bin/trace_check"
if [[ ! -x "${TRACE_CHECK_BIN}" ]]; then
  echo "verify_formal: compiled trace_check binary missing at ${TRACE_CHECK_BIN}" >&2
  exit 1
fi

expect_trace_fail() {
  local want_rc="$1"
  local want_substr="$2"
  shift 2
  local out rc
  if out="$("${TRACE_CHECK_BIN}" "$@" 2>&1)"; then
    rc=0
  else
    rc=$?
  fi
  if [[ "${rc}" -ne "${want_rc}" ]]; then
    echo "verify_formal: trace_check $* exited ${rc}, want ${want_rc}; output: ${out}" >&2
    exit 1
  fi
  if [[ "${out}" != *"${want_substr}"* ]]; then
    printf 'verify_formal: trace_check %s output missing %q; output: %s\n' "$*" "${want_substr}" "${out}" >&2
    exit 1
  fi
}

TRACE_DIR="${TMP_DIR}/traces"
mkdir -p "${TRACE_DIR}"

echo "==> Running atelet lease trace tests against trace_check"
ATE_LEASE_TRACE_DIR="${TRACE_DIR}" \
  ATE_LEASE_TRACE_CHECK_BIN="${TRACE_CHECK_BIN}" \
  go test -race -count=1 ./cmd/atelet -run '^TestRLLeaseTrace'

for trace in \
  happy_path.ndjson \
  failed_release.ndjson \
  reconcile_recovery.ndjson \
  abort_prepare.ndjson \
  prepare_timeout.ndjson; do
  if [[ ! -s "${TRACE_DIR}/${trace}" ]]; then
    echo "verify_formal: expected non-empty trace ${TRACE_DIR}/${trace}" >&2
    exit 1
  fi
done

echo "==> Re-checking emitted lease traces with trace_check"
for trace in happy_path.ndjson abort_prepare.ndjson prepare_timeout.ndjson; do
  "${TRACE_CHECK_BIN}" leases --mode current --check-no-orphan "${TRACE_DIR}/${trace}"
  "${TRACE_CHECK_BIN}" leases --mode fixed --check-no-orphan "${TRACE_DIR}/${trace}"
done
"${TRACE_CHECK_BIN}" leases --mode current "${TRACE_DIR}/failed_release.ndjson"
expect_trace_fail 1 "orphan plugin lease" \
  leases --mode current --check-no-orphan "${TRACE_DIR}/failed_release.ndjson"
expect_trace_fail 1 "dropSpecOnReleaseFail is false" \
  leases --mode fixed "${TRACE_DIR}/failed_release.ndjson"
"${TRACE_CHECK_BIN}" leases --mode current --check-no-orphan "${TRACE_DIR}/reconcile_recovery.ndjson"

echo "==> Running trace_check positive and fail-closed CLI checks"
SMOKE_DIR="${TMP_DIR}/smoke"
mkdir -p "${SMOKE_DIR}"

cat >"${SMOKE_DIR}/extra_actions_fixed.ndjson" <<'EOF'
{"op":"prepare_start","lease_id":"l1","image":"img:1"}
{"op":"prepare_timeout","lease_id":"l1","image":"img:1","already_held":true,"compensate_ok":true,"expect_held":[]}
{"op":"idle_timer","image":"img:1"}
{"op":"prepare_start","lease_id":"l2","image":"img:1"}
{"op":"prepare_timeout","lease_id":"l2","image":"img:1","already_held":false,"compensate_ok":true,"expect_held":[]}
{"op":"prepare_late_complete","lease_id":"l2","image":"img:1","expect_held":[]}
{"op":"prepare_start","lease_id":"l3","image":"img:2"}
{"op":"prepare_ok","lease_id":"l3","image":"img:2","expect_held":["l3"]}
{"op":"abort_prepare_fail","lease_id":"l3","expect_held":["l3"],"expect_specs":["l3"]}
{"op":"reconcile","trigger":"periodic","active_leases":["l3"],"expect_held":["l3"]}
{"op":"release_ok","lease_id":"l3","expect_held":[]}
{"op":"remove_spec","lease_id":"l3","expect_specs":[]}
EOF
"${TRACE_CHECK_BIN}" leases --mode fixed --check-no-orphan "${SMOKE_DIR}/extra_actions_fixed.ndjson"

cat >"${SMOKE_DIR}/late_complete_current.ndjson" <<'EOF'
{"op":"prepare_start","lease_id":"l1","image":"img:1"}
{"op":"prepare_timeout","lease_id":"l1","image":"img:1","already_held":false,"compensate_ok":true,"expect_held":[]}
{"op":"prepare_late_complete","lease_id":"l1","image":"img:1","expect_held":["l1"]}
EOF
"${TRACE_CHECK_BIN}" leases --mode current "${SMOKE_DIR}/late_complete_current.ndjson"
expect_trace_fail 1 "orphan plugin lease" \
  leases --mode current --check-no-orphan "${SMOKE_DIR}/late_complete_current.ndjson"

cat >"${SMOKE_DIR}/pt_true_not_timed_out.ndjson" <<'EOF'
{"op":"prepare_start","lease_id":"l1","image":"img:1"}
{"op":"prepare_timeout","lease_id":"l1","image":"img:1","already_held":true,"compensate_ok":true}
{"op":"prepare_late_complete","lease_id":"l1","image":"img:1"}
EOF
expect_trace_fail 1 "matching prepare is not timed out" \
  leases --mode current "${SMOKE_DIR}/pt_true_not_timed_out.ndjson"

printf '%s\n' \
  '{"op":"prepare_start","lease_id":"l1","image":"img:1"}' \
  '{"op":"prepare_ok","lease_id":"l1","image":"img:1","expected_held":["WRONG"]}' \
  >"${SMOKE_DIR}/unknown_key.ndjson"
expect_trace_fail 1 "unknown field expected_held" \
  leases --mode current "${SMOKE_DIR}/unknown_key.ndjson"

printf '%s\n' \
  '{"op":"prepare_start","lease_id":"l1","image":"img:1"}' \
  '{"op":"prepare_timeout","lease_id":"l1","image":"img:1","alreadyHeld":true,"compensateOk":false}' \
  >"${SMOKE_DIR}/pt_typo.ndjson"
expect_trace_fail 1 "unknown field" \
  leases --mode current "${SMOKE_DIR}/pt_typo.ndjson"

printf '%s\n' \
  '{"op":"prepare_start","lease_id":"l1","image":"img:1"}' \
  '{"op":"prepare_timeout","lease_id":"l1","image":"img:1"}' \
  >"${SMOKE_DIR}/pt_missing.ndjson"
expect_trace_fail 1 "already_held" \
  leases --mode current "${SMOKE_DIR}/pt_missing.ndjson"

printf '%s\n' \
  '{"op":"prepare_start","lease_id":"l1","image":"img:1"}' \
  '{"op":"prepare_timeout","lease_id":"l1","image":"img:1","already_held":null,"compensate_ok":true}' \
  >"${SMOKE_DIR}/pt_null.ndjson"
expect_trace_fail 1 "already_held: must not be null" \
  leases --mode current "${SMOKE_DIR}/pt_null.ndjson"

printf '%s\n' \
  '{"op":"prepare_start","lease_id":"l1","image":"img:1"}' \
  '{"op":"prepare_ok","lease_id":"l1","image":"img:1","expect_held":null}' \
  >"${SMOKE_DIR}/expect_null.ndjson"
expect_trace_fail 1 "expect_held: must not be null" \
  leases --mode current "${SMOKE_DIR}/expect_null.ndjson"

printf '%s\n' \
  '{"op":"prepare_start","lease_id":"l1","image":"img:1"}' \
  '{"op":"prepare_ok","lease_id":"l1","image":"img:1","expect_held":["l1","l1"]}' \
  >"${SMOKE_DIR}/expect_dup.ndjson"
expect_trace_fail 1 "duplicate entry l1" \
  leases --mode current "${SMOKE_DIR}/expect_dup.ndjson"

printf '%s\n' '{"op":"prepare_start","lease_id":"","image":"img:1"}' \
  >"${SMOKE_DIR}/empty_lid.ndjson"
expect_trace_fail 1 "lease_id: must not be empty" \
  leases --mode current "${SMOKE_DIR}/empty_lid.ndjson"

: >"${SMOKE_DIR}/empty.ndjson"
expect_trace_fail 1 "empty trace" leases --mode current "${SMOKE_DIR}/empty.ndjson"

printf '%s\n' \
  '{"op":"prepare_start","lease_id":"l1","image":"img:1"}' \
  '{"op":"prepare_ok","lease_id":"l1","image":"img:1"}' \
  '{"op":"write_spec","lease_id":"l1","image":"img:1"}' \
  '{"op":"remove_spec","lease_id":"l1"}' \
  >"${SMOKE_DIR}/remove_no_fail.ndjson"
expect_trace_fail 1 "no failed release was recorded" \
  leases --mode current "${SMOKE_DIR}/remove_no_fail.ndjson"

expect_trace_fail 2 "unknown flag" \
  leases --no-such-flag "${SMOKE_DIR}/empty.ndjson"

cat >"${SMOKE_DIR}/authz_ok.ndjson" <<'EOF'
{"user":"user:alice","relation":"can_delete","object":"actor:team-a/actor-1","tuples":[{"user":"user:alice","relation":"owner","object":"atespace:team-a"},{"user":"atespace:team-a","relation":"parent_atespace","object":"actor:team-a/actor-1"}]}
{"user":"user:alice","relation":"can_get","object":"actor:team-b/actor-1","tuples":[{"user":"user:alice","relation":"owner","object":"atespace:team-a"},{"user":"atespace:team-b","relation":"parent_atespace","object":"actor:team-b/actor-1"}]}
{"user":"node:n1","relation":"can_mint_worker_actor_credential","object":"actor:team-a/actor-1","tuples":[{"user":"worker:w1","relation":"scheduled_worker","object":"actor:team-a/actor-1"},{"user":"node:n1","relation":"host_node","object":"worker:w1"}]}
EOF
authz_out="$("${TRACE_CHECK_BIN}" authz "${SMOKE_DIR}/authz_ok.ndjson")"
authz_want=$'{"allowed":true}\n{"allowed":false}\n{"allowed":true}'
if [[ "${authz_out}" != "${authz_want}" ]]; then
  printf 'verify_formal: trace_check authz output mismatch: got %q, want %q\n' "${authz_out}" "${authz_want}" >&2
  exit 1
fi

expect_trace_fail 1 "empty query file" authz "${SMOKE_DIR}/empty.ndjson"

printf '%s\n' '{"user":"user:","relation":"can_get","object":"atespace:a","tuples":[]}' \
  >"${SMOKE_DIR}/authz_empty_user.ndjson"
expect_trace_fail 1 "expected non-empty type and id" authz "${SMOKE_DIR}/authz_empty_user.ndjson"

printf '%s\n' '{"user":"user:alice","relation":"can_get","object":"atespace:","tuples":[]}' \
  >"${SMOKE_DIR}/authz_empty_obj.ndjson"
expect_trace_fail 1 "expected non-empty type and id" authz "${SMOKE_DIR}/authz_empty_obj.ndjson"

printf '%s\n' '{"user":"user:alice","relation":"can_get","object":"atespace:a","tuples":[],"extra_bogus":123}' \
  >"${SMOKE_DIR}/authz_extra.ndjson"
expect_trace_fail 1 "unknown field extra_bogus" authz "${SMOKE_DIR}/authz_extra.ndjson"

printf '%s\n' '{"user":"user:alice","relation":"can_get","object":"atespace:a","tuples":[{"user":"user:alice","relation":"owner","object":"atespace:a","extra":1}]}' \
  >"${SMOKE_DIR}/authz_tuple_extra.ndjson"
expect_trace_fail 1 "unknown field extra" authz "${SMOKE_DIR}/authz_tuple_extra.ndjson"

echo "==> Running authz Lean conformance tests"
go test -race -count=1 ./cmd/ateapi/internal/authz -run '^TestRLLean'
