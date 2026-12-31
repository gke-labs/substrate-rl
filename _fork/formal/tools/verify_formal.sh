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

# FORK-ONLY(substrate-rl): verifies Lean 4 hygiene, generated OpenFGA AST
# freshness, source-to-model drift, AxiomAudit, golden conformance table
# freshness, trace_check CLI checks, atelet lease traces, and Go Lean
# conformance and oracle tests. The Rust egress-policy conformance test
# (rl_lean_conformance_test.rs) runs separately via
# hack/test-dynamic-modules.sh in pr-workflow.yaml.

set -o errexit -o nounset -o pipefail

ROOT="$(git rev-parse --show-toplevel)"
cd "${ROOT}"

if ! command -v lake >/dev/null 2>&1 && [[ -n "${HOME:-}" && -x "${HOME}/.elan/bin/lake" ]]; then
  export PATH="${HOME}/.elan/bin:${PATH}"
fi

if ! command -v lake >/dev/null 2>&1; then
  echo "verify_formal: lake not found on PATH" >&2
  exit 1
fi

LEAN_DIR="${ROOT}/_fork/formal/lean"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT

echo "==> Checking Lean hygiene"
python3 -B "${ROOT}/_fork/formal/tools/check_lean_hygiene.py" "${LEAN_DIR}"

echo "==> Running formal tool unit tests"
python3 -B -m unittest \
  "${ROOT}/_fork/formal/tools/model_drift_test.py" \
  "${ROOT}/_fork/formal/tools/gen_fga_lean_test.py"

echo "==> Checking generated OpenFGA Lean AST freshness"
python3 -B "${ROOT}/_fork/formal/tools/gen_fga_lean.py" --check

echo "==> Checking modeled-code drift"
python3 -B "${ROOT}/_fork/formal/tools/model_drift.py"

echo "==> Building SubstrateFormal, Cli, AxiomAudit, model_tables, and trace_check"
(
  cd "${LEAN_DIR}"
  lake build SubstrateFormal Cli AxiomAudit model_tables trace_check
)

MODEL_TABLES_BIN="${LEAN_DIR}/.lake/build/bin/model_tables"
if [[ ! -x "${MODEL_TABLES_BIN}" ]]; then
  echo "verify_formal: compiled model_tables binary missing at ${MODEL_TABLES_BIN}" >&2
  exit 1
fi

echo "==> Checking golden conformance table freshness"
"${MODEL_TABLES_BIN}" "${TMP_DIR}/authz_default.golden.json"
if ! diff -u "${ROOT}/cmd/ateapi/internal/authz/testdata/rl_authz_model.golden.json" "${TMP_DIR}/authz_default.golden.json"; then
  echo "verify_formal: default model_tables output differs from rl_authz_model.golden.json" >&2
  exit 1
fi

GOLDEN_SPECS=(
  "authz:cmd/ateapi/internal/authz/testdata/rl_authz_model.golden.json"
  "authz-ext:cmd/ateapi/internal/authz/testdata/rl_authz_ext.golden.json"
  "egress:cmd/dataplane/envoy/dynamic-modules/egress-policy/testdata/rl_egress_model.golden.json"
  "imagecache:_fork/extern/image-provider-plugin-nydus-erofs/testdata/rl_imagecache_model.golden.json"
  "jail:cmd/ateworker-firecracker/testdata/rl_jail_model.golden.json"
  "objectstore:internal/objectstoreplugin/gcsboundary/testdata/rl_objectstore_model.golden.json"
  "privilege:internal/ocispec/testdata/rl_privilege_model.golden.json"
  "workerservice:cmd/ateapi/internal/workerservice/testdata/rl_workerservice_model.golden.json"
)
for spec in "${GOLDEN_SPECS[@]}"; do
  tbl="${spec%%:*}"
  rel="${spec#*:}"
  gen="${TMP_DIR}/${tbl}.golden.json"
  "${MODEL_TABLES_BIN}" "${tbl}" "${gen}"
  if ! diff -u "${ROOT}/${rel}" "${gen}"; then
    echo "verify_formal: ${rel} is stale; regenerate with:" >&2
    echo "  (cd _fork/formal/lean && lake exe model_tables ${tbl} ../../../${rel})" >&2
    exit 1
  fi
done

expect_model_tables_fail() {
  local want_substr="$1"
  shift
  local out_file="${TMP_DIR}/mt.stdout"
  local err_file="${TMP_DIR}/mt.stderr"
  local rc out err
  if (cd "${TMP_DIR}" && "${MODEL_TABLES_BIN}" "$@") >"${out_file}" 2>"${err_file}"; then
    rc=0
  else
    rc=$?
  fi
  out="$(cat "${out_file}")"
  err="$(cat "${err_file}")"
  if [[ "${rc}" -ne 2 || -s "${out_file}" || "${err}" != *"${want_substr}"* ]]; then
    echo "verify_formal: model_tables $* exited ${rc}, want 2; stdout: ${out}; stderr: ${err}" >&2
    exit 1
  fi
}
expect_model_tables_fail "unknown table unknown-table" unknown-table "${TMP_DIR}/unused.json"
expect_model_tables_fail "missing output path for table jail" jail
if [[ -e "${TMP_DIR}/jail" ]]; then
  echo "verify_formal: model_tables jail unexpectedly created ${TMP_DIR}/jail" >&2
  exit 1
fi
expect_model_tables_fail "usage: model_tables" ""
expect_model_tables_fail "usage: model_tables" jail ""

TRACE_CHECK_BIN="${LEAN_DIR}/.lake/build/bin/trace_check"
if [[ ! -x "${TRACE_CHECK_BIN}" ]]; then
  echo "verify_formal: compiled trace_check binary missing at ${TRACE_CHECK_BIN}" >&2
  exit 1
fi

expect_trace_fail() {
  local want_rc="$1"
  local want_substr="$2"
  shift 2
  local out_file="${TMP_DIR}/trace.stdout"
  local err_file="${TMP_DIR}/trace.stderr"
  local rc out err
  if "${TRACE_CHECK_BIN}" "$@" >"${out_file}" 2>"${err_file}"; then
    rc=0
  else
    rc=$?
  fi
  out="$(cat "${out_file}")"
  err="$(cat "${err_file}")"
  if [[ "${rc}" -ne "${want_rc}" ]]; then
    echo "verify_formal: trace_check $* exited ${rc}, want ${want_rc}; stdout: ${out}; stderr: ${err}" >&2
    exit 1
  fi
  if [[ -s "${out_file}" ]]; then
    printf 'verify_formal: trace_check %s wrote unexpected stdout on failure: %q\n' "$*" "${out}" >&2
    exit 1
  fi
  if [[ "${err}" != *"${want_substr}"* ]]; then
    printf 'verify_formal: trace_check %s stderr missing %q; stderr: %s\n' "$*" "${want_substr}" "${err}" >&2
    exit 1
  fi
}

run_go_test() {
  local log="${TMP_DIR}/go_test.log"
  if ! "$@" 2>&1 | tee "${log}"; then
    return 1
  fi
  if grep -qF '[no tests to run]' "${log}"; then
    echo "verify_formal: command matched no tests: $*" >&2
    return 1
  fi
}

TRACE_DIR="${TMP_DIR}/traces"
mkdir -p "${TRACE_DIR}"

echo "==> Running atelet lease trace tests against trace_check"
run_go_test env \
  ATE_LEASE_TRACE_DIR="${TRACE_DIR}" \
  ATE_LEASE_TRACE_CHECK_BIN="${TRACE_CHECK_BIN}" \
  go test -race -count=1 ./cmd/atelet -run '^TestRLLeaseTrace' -rapid.nofailfile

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
expect_trace_fail 2 "empty <trace.ndjson> path" leases ""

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
printf '%s\n' \
  '{"user":"user:alice","relation":"can_get","object":"atespace:a","tuples":[]}' \
  '{"user":"user:alice","relation":"can_get","object":"atespace:a","tuples":[],"extra_bogus":1}' \
  >"${SMOKE_DIR}/authz_partial.ndjson"
expect_trace_fail 1 "unknown field extra_bogus" authz "${SMOKE_DIR}/authz_partial.ndjson"
expect_trace_fail 2 "usage: trace_check authz" authz --bad
expect_trace_fail 2 "usage: trace_check authz" authz ""

# authz-ext
cat >"${SMOKE_DIR}/authz_ext_ok.ndjson" <<'EOF'
{"op":"encode","encoder":"global_root"}
{"op":"encode","encoder":"format_user","a":"*"}
{"op":"encode","encoder":"actor","a":"team-a/mid","b":"leaf"}
{"op":"scope_key","kind":"mtls","user_id":"alice","relation":"can_get","object":"actor:team-a/actor-1"}
{"op":"authz","user":"user:eg","relation":"can_mint_actor_jwt","object":"actor:team-a/actor-1","tuples":[{"user":"atespace:team-a","relation":"parent_atespace","object":"actor:team-a/actor-1"},{"user":"global:root","relation":"parent_global","object":"atespace:team-a"}],"auth_kind":"mtls","system_principals":[{"id":"eg","role":"egress_gateway"}]}
{"op":"authz","user":"user:eg","relation":"can_mint_actor_jwt","object":"actor:team-a/actor-1","tuples":[{"user":"atespace:team-a","relation":"parent_atespace","object":"actor:team-a/actor-1"},{"user":"global:root","relation":"parent_global","object":"atespace:team-a"}],"auth_kind":"jwt","system_principals":[{"id":"eg","role":"egress_gateway"}]}
EOF
az_ext_out="$("${TRACE_CHECK_BIN}" authz-ext "${SMOKE_DIR}/authz_ext_ok.ndjson")"
az_ext_want=$'{"encoded":"global:root","round_trip":true}\n{"encoded":"user:%2A","round_trip":true}\n{"encoded":"actor:team-a%2Fmid/leaf","round_trip":true}\n{"cached":true,"exact":false,"key_kind":"mtls","key_relation":"can_get","key_scope_obj":"actor:team-a/__ate_scope_probe__","key_user":"user:alice"}\n{"allowed":true,"fga_allowed":true}\n{"allowed":false,"fga_allowed":false}'
if [[ "${az_ext_out}" != "${az_ext_want}" ]]; then
  printf 'verify_formal: trace_check authz-ext output mismatch: got %q, want %q\n' "${az_ext_out}" "${az_ext_want}" >&2
  exit 1
fi
expect_trace_fail 1 "empty query file" authz-ext "${SMOKE_DIR}/empty.ndjson"
printf '%s\n' '{"op":"encode","encoder":"format_user","a":"x","extra":1}' >"${SMOKE_DIR}/az_ext_extra.ndjson"
expect_trace_fail 1 "unknown field extra" authz-ext "${SMOKE_DIR}/az_ext_extra.ndjson"
printf '%s\n' '{"op":"encode","encoder":"format_user","a":null}' >"${SMOKE_DIR}/az_ext_null.ndjson"
expect_trace_fail 1 "a: must not be null" authz-ext "${SMOKE_DIR}/az_ext_null.ndjson"
printf '%s\n' '{"op":"encode","encoder":"nope","a":"x"}' >"${SMOKE_DIR}/az_ext_enc.ndjson"
expect_trace_fail 1 "unknown encoder nope" authz-ext "${SMOKE_DIR}/az_ext_enc.ndjson"
printf '%s\n' \
  '{"op":"encode","encoder":"global_root"}' \
  '{"op":"encode","encoder":"nope","a":"x"}' \
  >"${SMOKE_DIR}/az_ext_partial.ndjson"
expect_trace_fail 1 "unknown encoder nope" authz-ext "${SMOKE_DIR}/az_ext_partial.ndjson"
expect_trace_fail 2 "usage:" authz-ext
expect_trace_fail 2 "invalid path argument" authz-ext --bad-flag
expect_trace_fail 2 "invalid path argument" authz-ext ""

# workerservice
cat >"${SMOKE_DIR}/ws_ok.ndjson" <<'EOF'
{"op":"auth","expected_spiffe_id":"spiffe://cluster.local/ns/ate-system/sa/atelet","caller":{"transport":"tls_no_cert","bearer_jwt":"spiffe://cluster.local/ns/ate-system/sa/atelet"}}
{"op":"hosting","actor":{"uid":"uid-1","state":"ACTOR_STATE_SUSPENDED","assigned_node":"node-1"}}
{"op":"detach","state":"ACTOR_STATE_SUSPENDED","assigned_node":"node-1","node":"node-1","up_to":1,"snapshots":[{"gen":1,"uuid":"s1","uri":"gs://b/s1","locality":"node-1","completed":true}]}
EOF
ws_out="$("${TRACE_CHECK_BIN}" workerservice "${SMOKE_DIR}/ws_ok.ndjson")"
ws_want=$'{"code":"Unauthenticated","node_name":"","pod_name":""}\n{"hosting_node":"node-1"}\n{"assigned_node":"","code":"OK","snapshots":[{"completed":true,"gen":1,"locality":"","uri":"gs://b/s1","uuid":"s1"}]}'
if [[ "${ws_out}" != "${ws_want}" ]]; then
  printf 'verify_formal: trace_check workerservice output mismatch: got %q, want %q\n' "${ws_out}" "${ws_want}" >&2
  exit 1
fi
expect_trace_fail 1 "empty query file" workerservice "${SMOKE_DIR}/empty.ndjson"
printf '%s\n' '{"op":"hosting","actor":{"uid":"uid-1","state":"ACTOR_STATE_SUSPENDED","assigned_node":"node-1"},"extra":1}' >"${SMOKE_DIR}/ws_extra.ndjson"
expect_trace_fail 1 "unknown field extra" workerservice "${SMOKE_DIR}/ws_extra.ndjson"
printf '%s\n' '{"op":"hosting","actor":null}' >"${SMOKE_DIR}/ws_null.ndjson"
expect_trace_fail 1 "actor: must not be null" workerservice "${SMOKE_DIR}/ws_null.ndjson"
printf '%s\n' '{"op":"detach","state":"ACTOR_STATE_SUSPENDED","assigned_node":"node-1","node":"node-1","up_to":1.0,"snapshots":[]}' >"${SMOKE_DIR}/ws_float.ndjson"
expect_trace_fail 1 "non-integer number" workerservice "${SMOKE_DIR}/ws_float.ndjson"
printf '%s\n' '{"op":"no_such_op"}' >"${SMOKE_DIR}/ws_op.ndjson"
expect_trace_fail 1 "unknown op no_such_op" workerservice "${SMOKE_DIR}/ws_op.ndjson"
expect_trace_fail 2 "usage: trace_check workerservice" workerservice
expect_trace_fail 2 "unknown flag --bad" workerservice --bad

# objectstore
printf '%s\n' '{"op":"boundary","grants":[{"scheme":"gs","bucket":"b","path":"p","access":"rw"}]}' >"${SMOKE_DIR}/os_ok.ndjson"
os_out="$("${TRACE_CHECK_BIN}" objectstore "${SMOKE_DIR}/os_ok.ndjson")"
os_want='{"ok":true,"rules":[{"condition":"resource.name.startsWith('\''projects/_/buckets/b/objects/p/'\'')","object_prefix":"projects/_/buckets/b/objects/p/","permissions":["inRole:roles/storage.objectAdmin"],"resource":"//storage.googleapis.com/projects/_/buckets/b"}]}'
if [[ "${os_out}" != "${os_want}" ]]; then
  printf 'verify_formal: trace_check objectstore output mismatch: got %q, want %q\n' "${os_out}" "${os_want}" >&2
  exit 1
fi
expect_trace_fail 1 "empty query file" objectstore "${SMOKE_DIR}/empty.ndjson"
printf '   \n\t\n' >"${SMOKE_DIR}/os_ws.ndjson"
expect_trace_fail 1 "empty query file" objectstore "${SMOKE_DIR}/os_ws.ndjson"
printf '%s\n' '{"op":"cel","literal":"a","resource_name":"a","extra":1}' >"${SMOKE_DIR}/os_extra.ndjson"
expect_trace_fail 1 "unknown field extra" objectstore "${SMOKE_DIR}/os_extra.ndjson"
printf '%s\n' '{"op":"cel","literal":null,"resource_name":"a"}' >"${SMOKE_DIR}/os_null.ndjson"
expect_trace_fail 1 "literal: must not be null" objectstore "${SMOKE_DIR}/os_null.ndjson"
printf '%s\n' '{"op":"bogus"}' >"${SMOKE_DIR}/os_op.ndjson"
expect_trace_fail 1 "unknown op bogus" objectstore "${SMOKE_DIR}/os_op.ndjson"
printf '%s\n' \
  '{"op":"boundary","grants":[{"scheme":"gs","bucket":"b","path":"p","access":"rw"}]}' \
  '{"op":"bogus"}' \
  >"${SMOKE_DIR}/os_partial.ndjson"
expect_trace_fail 1 "unknown op bogus" objectstore "${SMOKE_DIR}/os_partial.ndjson"
expect_trace_fail 2 "usage: trace_check objectstore" objectstore
expect_trace_fail 2 "usage: trace_check objectstore" objectstore --unknown
expect_trace_fail 2 "usage: trace_check objectstore" objectstore ""

# imagecache
cat >"${SMOKE_DIR}/imagecache_ok.ndjson" <<'EOF'
{"op":"is_google_registry","host":"us-central1-docker.pkg.dev:443"}
{"op":"is_google_registry","host":"pkg.dev"}
{"op":"parse_byte_range","range":"bytes=0-9","max_len":10}
{"op":"eval_redirect","allow_http":false,"allowed_hosts":["gcr.io","cdn.example"],"max_hops":5,"src":{"scheme":"https","host":"gcr.io","port":443},"dst":{"scheme":"https","host":"cdn.example","port":443},"dst_ip":"public","hop_count":1,"server_address":"gcr.io","headers":[{"kind":"authorization","value":"Bearer s"},{"kind":"range","value":"bytes=0-3"}]}
EOF
ic_out="$("${TRACE_CHECK_BIN}" imagecache "${SMOKE_DIR}/imagecache_ok.ndjson")"
ic_want=$'{"valid":true}\n{"valid":false}\n{"end":9,"start":0,"valid":true}\n{"decision":"allow","forwarded":[{"kind":"range","value":"bytes=0-3"}]}'
if [[ "${ic_out}" != "${ic_want}" ]]; then
  printf 'verify_formal: trace_check imagecache output mismatch: got %q, want %q\n' "${ic_out}" "${ic_want}" >&2
  exit 1
fi
expect_trace_fail 1 "empty query file" imagecache "${SMOKE_DIR}/empty.ndjson"
printf '%s\n' '{"op":"is_google_registry","host":"gcr.io","extra":1}' >"${SMOKE_DIR}/ic_extra.ndjson"
expect_trace_fail 1 "unknown field extra" imagecache "${SMOKE_DIR}/ic_extra.ndjson"
printf '%s\n' '{"op":"is_google_registry","host":null}' >"${SMOKE_DIR}/ic_null.ndjson"
expect_trace_fail 1 "host: must not be null" imagecache "${SMOKE_DIR}/ic_null.ndjson"
printf '%s\n' '{"op":"parse_byte_range","range":"bytes=0-0","max_len":1.0}' >"${SMOKE_DIR}/ic_float.ndjson"
expect_trace_fail 1 "fractional or scaled number" imagecache "${SMOKE_DIR}/ic_float.ndjson"
printf '%s\n' '{"op":"parse_byte_range","range":"bytes=0-0","max_len":-1}' >"${SMOKE_DIR}/ic_neg.ndjson"
expect_trace_fail 1 "negative number" imagecache "${SMOKE_DIR}/ic_neg.ndjson"
printf '%s\n' '{"op":"bogus"}' >"${SMOKE_DIR}/ic_op.ndjson"
expect_trace_fail 1 "unknown op bogus" imagecache "${SMOKE_DIR}/ic_op.ndjson"
printf '%s\n' \
  '{"op":"is_google_registry","host":"pkg.dev"}' \
  '{"op":"bogus"}' \
  >"${SMOKE_DIR}/ic_partial.ndjson"
expect_trace_fail 1 "unknown op bogus" imagecache "${SMOKE_DIR}/ic_partial.ndjson"
expect_trace_fail 2 "usage: trace_check imagecache" imagecache
expect_trace_fail 2 "unknown flag" imagecache --bogus
expect_trace_fail 2 "usage: trace_check imagecache" imagecache ""

# privilege
cat >"${SMOKE_DIR}/priv_ok.ndjson" <<'EOF'
{"op":"parse_gates","values":["ALL"],"client_opted_out":true,"query":"PrivilegedContainers"}
{"op":"resolve_caps","capabilities":{"add":["CHOWN"],"drop":["ALL"]}}
EOF
priv_out="$("${TRACE_CHECK_BIN}" privilege "${SMOKE_DIR}/priv_ok.ndjson")"
priv_want=$'{"enabled":["ActorGPUs","ActorIPv6","EgressClientCertificates","EphemeralStorageLimit","ExternalVolumes","GoldenEgressPolicy","ImageProviderPlugin","IngressCache","PerTemplateSnapshotLocation","PrivilegedContainers","UnmaskedProcMount"],"ok":true,"query_enabled":true,"query_enabled_for":false}\n{"resolved":["CAP_CHOWN"],"valid":true,"valid_add":true,"valid_drop":true}'
if [[ "${priv_out}" != "${priv_want}" ]]; then
  printf 'verify_formal: trace_check privilege output mismatch: got %q, want %q\n' "${priv_out}" "${priv_want}" >&2
  exit 1
fi
expect_trace_fail 1 "empty query file" privilege "${SMOKE_DIR}/empty.ndjson"
printf '%s\n' '{"op":"parse_gates","values":[],"client_opted_out":false,"query":"ActorGPUs","extra":1}' >"${SMOKE_DIR}/priv_extra.ndjson"
expect_trace_fail 1 "unknown field extra" privilege "${SMOKE_DIR}/priv_extra.ndjson"
printf '%s\n' '{"op":"parse_gates","values":null,"client_opted_out":false,"query":"ActorGPUs"}' >"${SMOKE_DIR}/priv_null.ndjson"
expect_trace_fail 1 "values: must not be null" privilege "${SMOKE_DIR}/priv_null.ndjson"
printf '%s\n' '{"op":"gpu_policy","gates":{"privileged_containers":false,"unmasked_proc_mount":false,"actor_gpus":true},"driver_root":"/drv","sandbox_class":"gvisor","gpu_limit":1.5,"device_count":1,"configured_actors":4,"command":"run"}' >"${SMOKE_DIR}/priv_float.ndjson"
expect_trace_fail 1 "expected integer, got fractional number" privilege "${SMOKE_DIR}/priv_float.ndjson"
printf '%s\n' '{"op":"nope"}' >"${SMOKE_DIR}/priv_op.ndjson"
expect_trace_fail 1 "unknown op nope" privilege "${SMOKE_DIR}/priv_op.ndjson"
expect_trace_fail 2 "usage: trace_check privilege" privilege
expect_trace_fail 2 "unknown flag --bogus" privilege --bogus

# egress
cat >"${SMOKE_DIR}/egress_ok.ndjson" <<'EOF'
{"op":"pattern_match","pattern":"*.example.com","hostname":"api.example.com"}
{"op":"normalize_hostname","raw":"API.Example.COM."}
{"op":"normalize_hostname","raw":""}
{"op":"tls_verdict","rules":[{"pattern":"api.example.com","mode":"mitm"}],"sni":"api.example.com"}
EOF
eg_out="$("${TRACE_CHECK_BIN}" egress "${SMOKE_DIR}/egress_ok.ndjson")"
eg_want=$'{"matches":true,"rank":"wildcard","valid_pattern":true}\n{"normalized":"api.example.com","ok":true}\n{"normalized":"","ok":false}\n{"verdict":"mitm"}'
if [[ "${eg_out}" != "${eg_want}" ]]; then
  printf 'verify_formal: trace_check egress output mismatch: got %q, want %q\n' "${eg_out}" "${eg_want}" >&2
  exit 1
fi
expect_trace_fail 1 "empty query file" egress "${SMOKE_DIR}/empty.ndjson"
printf '%s\n' '{"op":"normalize_hostname","raw":"example.com","extra":1}' >"${SMOKE_DIR}/eg_extra.ndjson"
expect_trace_fail 1 "unknown field extra" egress "${SMOKE_DIR}/eg_extra.ndjson"
printf '%s\n' '{"op":"normalize_hostname","raw":null}' >"${SMOKE_DIR}/eg_null.ndjson"
expect_trace_fail 1 "raw: must not be null" egress "${SMOKE_DIR}/eg_null.ndjson"
printf '%s\n' '{"op":"sni_rules","port":1.0,"rules":[]}' >"${SMOKE_DIR}/eg_float.ndjson"
expect_trace_fail 1 "port: must be an exact integer" egress "${SMOKE_DIR}/eg_float.ndjson"
printf '%s\n' '{"op":"sni_rules","port":65536,"rules":[]}' >"${SMOKE_DIR}/eg_port.ndjson"
expect_trace_fail 1 "port: out of range" egress "${SMOKE_DIR}/eg_port.ndjson"
printf '%s\n' '{"op":"nope"}' >"${SMOKE_DIR}/eg_op.ndjson"
expect_trace_fail 1 "unknown op nope" egress "${SMOKE_DIR}/eg_op.ndjson"
expect_trace_fail 2 "usage: trace_check egress" egress
expect_trace_fail 2 "unknown flag --bad-flag" egress --bad-flag
expect_trace_fail 2 "usage: trace_check egress" egress ""

# jail
cat >"${SMOKE_DIR}/jail_ok.ndjson" <<'EOF'
{"op":"alloc_reset","range":"jail_uid"}
{"op":"alloc","range":"jail_uid","action":"claim","actor":"a","id":1073741825}
{"op":"spec_disjoint","rw":["/run/vc/vm/a","/var/lib/ate/actors/a/upper"],"ro":["/var/lib/ate/erofs/a.erofs"],"snapshot_stage":"/var/lib/ate/snapshots/a/fc-snapshot-stage","private":["/run/vc/vm/b","/var/lib/ate/actors/b","/var/lib/ate/erofs/b.erofs"]}
{"op":"dedupe_paths","input":["/a/b","","/a","/ab"],"expect":["/a","/ab"]}
EOF
jail_out="$("${TRACE_CHECK_BIN}" jail "${SMOKE_DIR}/jail_ok.ndjson")"
jail_want="ok: ${SMOKE_DIR}/jail_ok.ndjson (4 records)"
if [[ "${jail_out}" != "${jail_want}" ]]; then
  printf 'verify_formal: trace_check jail output mismatch: got %q, want %q\n' "${jail_out}" "${jail_want}" >&2
  exit 1
fi
expect_trace_fail 1 "empty trace" jail "${SMOKE_DIR}/empty.ndjson"
expect_trace_fail 2 "usage:" jail
expect_trace_fail 2 "unknown flag" jail --no-such-flag
expect_trace_fail 2 "usage:" jail ""
expect_trace_fail 1 "reading" jail "${SMOKE_DIR}/jail_missing.ndjson"
printf '%s\n' '{not-json' >"${SMOKE_DIR}/jail_bad.ndjson"
expect_trace_fail 1 "invalid JSON" jail "${SMOKE_DIR}/jail_bad.ndjson"
printf '%s\n' '{"op":"alloc_reset","extra":1}' >"${SMOKE_DIR}/jail_extra.ndjson"
expect_trace_fail 1 "unknown field extra" jail "${SMOKE_DIR}/jail_extra.ndjson"
printf '%s\n' '{"op":"alloc_reset","range":null}' >"${SMOKE_DIR}/jail_null.ndjson"
expect_trace_fail 1 "must not be null" jail "${SMOKE_DIR}/jail_null.ndjson"
printf '%s\n' '{"op":"bogus"}' >"${SMOKE_DIR}/jail_unk_op.ndjson"
expect_trace_fail 1 "unknown value bogus" jail "${SMOKE_DIR}/jail_unk_op.ndjson"
printf '%s\n' '{"op":"alloc","action":"claim","actor":"a","id":-1}' >"${SMOKE_DIR}/jail_neg.ndjson"
expect_trace_fail 1 "non-negative integer" jail "${SMOKE_DIR}/jail_neg.ndjson"
printf '%s\n' '{"op":"alloc","action":"claim","actor":"a","id":1.5}' >"${SMOKE_DIR}/jail_flt.ndjson"
expect_trace_fail 1 "non-negative integer" jail "${SMOKE_DIR}/jail_flt.ndjson"
printf '%s\n' '{"op":"dac_stat","access":"ro","actor_uid":1073741825,"inode":{"kind":"reg","uid":0,"gid":0,"mode":4096,"nlink":1}}' >"${SMOKE_DIR}/jail_mode.ndjson"
expect_trace_fail 1 "exceeds 0o7777" jail "${SMOKE_DIR}/jail_mode.ndjson"
printf '%s\n' '{"op":"spec_disjoint","rw":["/"],"ro":[],"private":[]}' >"${SMOKE_DIR}/jail_root.ndjson"
expect_trace_fail 1 "got false, want true" jail "${SMOKE_DIR}/jail_root.ndjson"
printf '%s\n' '{"op":"spec_disjoint","rw":["/run/vc/vm/a"],"ro":[],"snapshot_stage":"/var/lib/ate/snapshots/b/stage","private":["/var/lib/ate/snapshots/b"]}' >"${SMOKE_DIR}/jail_stage.ndjson"
expect_trace_fail 1 "got false, want true" jail "${SMOKE_DIR}/jail_stage.ndjson"
printf '%s\n' '{"op":"dac_stat","access":"ro","actor_uid":1073741825,"inode":{"kind":"reg","uid":4294967296,"gid":0,"mode":416,"nlink":1}}' >"${SMOKE_DIR}/jail_uid_overflow.ndjson"
expect_trace_fail 1 "out of range" jail "${SMOKE_DIR}/jail_uid_overflow.ndjson"

expect_trace_fail 2 "usage: trace_check" unknown-subcmd

echo "==> Running Go Lean conformance and oracle tests"
run_go_test env ATE_LEAN_TRACE_CHECK_BIN="${TRACE_CHECK_BIN}" \
  go test -race -count=1 ./cmd/ateapi/internal/authz -run '^TestRLLean' -rapid.nofailfile
run_go_test env ATE_LEAN_TRACE_CHECK_BIN="${TRACE_CHECK_BIN}" \
  go test -race -count=1 ./cmd/ateapi/internal/workerservice -run '^TestRLLean' -rapid.nofailfile
run_go_test env ATE_LEAN_TRACE_CHECK_BIN="${TRACE_CHECK_BIN}" \
  go test -race -count=1 ./internal/objectstoreplugin/gcsboundary -run '^TestRLLean' -rapid.nofailfile
run_go_test env ATE_LEAN_TRACE_CHECK_BIN="${TRACE_CHECK_BIN}" \
  go test -race -count=1 ./internal/ocispec -run '^TestRLLeanPrivilege' -rapid.nofailfile
run_go_test env ATE_LEAN_TRACE_CHECK_BIN="${TRACE_CHECK_BIN}" \
  go test -race -count=1 ./cmd/ateapi/internal/scheduling -run '^TestRLLeanGPUOptIn' -rapid.nofailfile
run_go_test env ATE_LEAN_TRACE_CHECK_BIN="${TRACE_CHECK_BIN}" \
  go test -race -count=1 ./cmd/ateapi/internal/apivalidation -run '^TestRLLeanPrivilege' -rapid.nofailfile
run_go_test env ATE_LEAN_TRACE_CHECK_BIN="${TRACE_CHECK_BIN}" \
  go test -race -count=1 ./cmd/atenet/internal/router/egress -run '^TestRLLeanEgress' -rapid.nofailfile
run_go_test env ATE_LEAN_TRACE_CHECK_BIN="${TRACE_CHECK_BIN}" \
  go test -race -count=1 ./cmd/ateworker-firecracker -run '^TestRL(Lean)?Jail' -rapid.nofailfile
run_go_test \
  go test -race -count=1 ./internal/localstorage -run '^TestRLJail' -rapid.nofailfile

echo "==> Running nydus-erofs Lean conformance and oracle tests"
(
  cd "${ROOT}/_fork/extern/image-provider-plugin-nydus-erofs"
  run_go_test env ATE_LEAN_TRACE_CHECK_BIN="${TRACE_CHECK_BIN}" \
    go test -race -count=1 -run '^TestRLLean' . -rapid.nofailfile
)
