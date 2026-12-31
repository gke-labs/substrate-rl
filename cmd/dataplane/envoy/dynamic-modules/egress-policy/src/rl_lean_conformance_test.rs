// Copyright 2026 The Agent Substrate Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// FORK-ONLY(substrate-rl): conformance tests comparing the egress-policy
// dynamic module against the Lean 4 golden table produced from
// _fork/formal/lean/SubstrateFormal/Egress/EgressModel.lean.

use std::cell::RefCell;
use std::collections::{BTreeMap, HashMap};
use std::rc::Rc;

use envoy_proxy_dynamic_modules_rust_sdk::{
  EnvoyBuffer, EnvoyCounterId, EnvoyGaugeId, HttpFilter, ListenerFilterConfig, MockEnvoyHttpFilter,
  MockEnvoyListenerFilter, MockEnvoyListenerFilterConfig,
  abi::{
    envoy_dynamic_module_type_metadata_source,
    envoy_dynamic_module_type_on_http_filter_request_headers_status,
    envoy_dynamic_module_type_on_listener_filter_status,
  },
};
use serde::{Deserialize, Serialize};

use crate::egress_policy::{
  ATE_POLICY_EGRESS_NAMESPACE, ATE_POLICY_JSON_KEY, EgressPolicy, SniRule,
};
use crate::egress_policy_store::{EgressPolicyStore, GlobalEgressPolicyStore};
use crate::listener_filter::{
  ATE_EGRESS_FILTER_CHAIN, ATE_EGRESS_FILTER_CHAIN_CLEARTEXT, ATE_EGRESS_FILTER_CHAIN_DENIED,
  ATE_EGRESS_FILTER_CHAIN_MITM, ATE_EGRESS_FILTER_CHAIN_PASSTHROUGH, ATE_POLICY_EGRESS_HASH,
  SNI_MODE_MITM, SNI_MODE_PASSTHROUGH, new_listener_filter_config_fn, pattern_matches, tls_verdict,
  transport_verdict,
};
use crate::policy_store_filter::{ATE_POLICY_EGRESS_HASH_NOT_SHARED, EgressPolicyStoreFilter};

const GOLDEN_JSON: &str = include_str!("../testdata/rl_egress_model.golden.json");
const TEST_KEY_BASE: u64 = 0x524c_4547_5245_5353;

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct GoldenTable {
  schema_version: u32,
  constants: Constants,
  pattern_parse_cases: Vec<PatternParseCase>,
  pattern_match_cases: Vec<PatternMatchCase>,
  normalize_cases: Vec<NormalizeCase>,
  transport_cases: Vec<TransportCase>,
  tls_verdict_cases: Vec<TlsVerdictCase>,
  policy_cases: Vec<PolicyCase>,
  store_cases: Vec<StoreCase>,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Constants {
  metadata_namespace: String,
  policy_json_key: String,
  sni_rules_key: String,
  sni_rule_pattern_key: String,
  sni_rule_mode_key: String,
  hash_filter_state_key: String,
  hash_not_shared_filter_state_key: String,
  filter_chain_filter_state_key: String,
  mode_mitm: String,
  mode_passthrough: String,
  verdict_mitm: String,
  verdict_passthrough: String,
  verdict_cleartext: String,
  verdict_denied: String,
  default_http_port: u16,
  default_https_port: u16,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct PatternParseCase {
  pattern: String,
  valid: bool,
  rank: String,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct PatternMatchCase {
  pattern: String,
  valid_pattern: bool,
  hostname: String,
  matches: bool,
}

#[allow(dead_code)]
#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct NormalizeCase {
  raw: String,
  ok: bool,
  normalized: String,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct TransportCase {
  has_transport: bool,
  transport: String,
  verdict: String,
}

#[derive(Clone, Debug, Deserialize, Serialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
struct GoldenSniRule {
  pattern: String,
  mode: String,
}

#[derive(Serialize)]
struct WirePolicy<'a> {
  rules: &'a [GoldenSniRule],
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct TlsVerdictCase {
  name: String,
  has_policy: bool,
  rules: Vec<GoldenSniRule>,
  has_sni: bool,
  sni: String,
  verdict: String,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct PortSpec {
  kind: String,
  #[serde(default)]
  numbers: Option<Vec<i32>>,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct PolicyRule {
  protocol: String,
  hostnames: Vec<String>,
  ports: PortSpec,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Probe {
  sni: String,
  verdict: String,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct PolicyCase {
  name: String,
  port: u16,
  rules: Vec<PolicyRule>,
  no_admission_tie: bool,
  sni_rules: Vec<GoldenSniRule>,
  probes: Vec<Probe>,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct StoreAction {
  action: String,
  sid: u64,
  #[serde(default)]
  key: Option<u64>,
  #[serde(default)]
  rules: Option<Vec<GoldenSniRule>>,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct StoreStep {
  step: StoreAction,
  outcome: String,
  entry_count: usize,
  gauge: usize,
  stream_count: usize,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct StoreCase {
  name: String,
  trace: Vec<StoreStep>,
}

struct StoreKeyGuard(u64);

impl Drop for StoreKeyGuard {
  fn drop(&mut self) {
    GlobalEgressPolicyStore::get_local_store().remove(self.0);
  }
}

struct IsolatedStoreGuard(HashMap<u64, Rc<EgressPolicy>>);

impl IsolatedStoreGuard {
  fn enter() -> Self {
    let prev = std::mem::take(&mut GlobalEgressPolicyStore::get_local_store().policies);
    Self(prev)
  }
}

impl Drop for IsolatedStoreGuard {
  fn drop(&mut self) {
    GlobalEgressPolicyStore::get_local_store().policies = std::mem::take(&mut self.0);
  }
}

fn load_golden() -> GoldenTable {
  let table: GoldenTable = serde_json::from_str(GOLDEN_JSON).expect("parse golden JSON");
  assert_eq!(table.schema_version, 1);
  assert!(!table.pattern_parse_cases.is_empty());
  assert!(!table.pattern_match_cases.is_empty());
  assert!(!table.normalize_cases.is_empty());
  assert!(!table.transport_cases.is_empty());
  assert!(!table.tls_verdict_cases.is_empty());
  assert!(!table.policy_cases.is_empty());
  assert!(!table.store_cases.is_empty());
  table
}

fn to_sni_rules(rules: &[GoldenSniRule]) -> Vec<SniRule> {
  rules
    .iter()
    .map(|r| SniRule {
      pattern: r.pattern.clone(),
      mode: r.mode.clone(),
    })
    .collect()
}

fn new_listener_config() -> Box<dyn ListenerFilterConfig<MockEnvoyListenerFilter>> {
  let mut mock_config = MockEnvoyListenerFilterConfig::new();
  new_listener_filter_config_fn::<MockEnvoyListenerFilterConfig, MockEnvoyListenerFilter>(
    &mut mock_config,
    "envoy_substrate_egress_policy",
    b"",
  )
  .expect("listener filter config")
}

fn expect_policy_metadata(mock: &mut MockEnvoyHttpFilter, payload: Vec<u8>) {
  mock
    .expect_get_metadata_string()
    .withf(|source, namespace, key| {
      *source == envoy_dynamic_module_type_metadata_source::Dynamic
        && namespace == ATE_POLICY_EGRESS_NAMESPACE
        && key == ATE_POLICY_JSON_KEY
    })
    .returning(move |_, _, _| Some(EnvoyBuffer::new(&payload)))
    .once();
  mock
    .expect_set_dynamic_metadata_string()
    .withf(|namespace, key, value| {
      namespace == ATE_POLICY_EGRESS_NAMESPACE && key == ATE_POLICY_JSON_KEY && value.is_empty()
    })
    .return_const(())
    .once();
}

fn run_on_accept_tls(
  config: &dyn ListenerFilterConfig<MockEnvoyListenerFilter>,
  sni: Option<Vec<u8>>,
  hash_state: Option<Vec<u8>>,
  want: &str,
) {
  let want_bytes = want.as_bytes().to_vec();
  let mut mock = MockEnvoyListenerFilter::new();
  mock
    .expect_get_detected_transport_protocol()
    .returning(|| Some(EnvoyBuffer::new(b"tls")));
  mock
    .expect_get_requested_server_name()
    .returning(move || sni.as_deref().map(EnvoyBuffer::new));
  mock
    .expect_get_filter_state_bytes()
    .withf(|key| key == ATE_POLICY_EGRESS_HASH)
    .returning(move |_| hash_state.as_deref().map(EnvoyBuffer::new));
  mock
    .expect_set_filter_state_bytes()
    .withf(move |key, value| key == ATE_EGRESS_FILTER_CHAIN && value == want_bytes.as_slice())
    .once()
    .returning(|_, _| true);

  let mut filter = config.new_listener_filter(&mut mock);
  assert_eq!(
    filter.on_accept(&mut mock),
    envoy_dynamic_module_type_on_listener_filter_status::Continue
  );
}

#[test]
fn test_rl_lean_constants_and_wire_shape() {
  let table = load_golden();
  let c = &table.constants;
  assert_eq!(c.metadata_namespace, ATE_POLICY_EGRESS_NAMESPACE);
  assert_eq!(c.policy_json_key, ATE_POLICY_JSON_KEY);
  assert_eq!(c.sni_rules_key, "rules");
  assert_eq!(c.sni_rule_pattern_key, "pattern");
  assert_eq!(c.sni_rule_mode_key, "mode");
  assert_eq!(c.hash_filter_state_key.as_bytes(), ATE_POLICY_EGRESS_HASH);
  assert_eq!(
    c.hash_not_shared_filter_state_key.as_bytes(),
    ATE_POLICY_EGRESS_HASH_NOT_SHARED
  );
  assert_eq!(
    c.filter_chain_filter_state_key.as_bytes(),
    ATE_EGRESS_FILTER_CHAIN
  );
  assert_eq!(c.mode_mitm, SNI_MODE_MITM);
  assert_eq!(c.mode_passthrough, SNI_MODE_PASSTHROUGH);
  assert_eq!(c.verdict_mitm, ATE_EGRESS_FILTER_CHAIN_MITM);
  assert_eq!(c.verdict_passthrough, ATE_EGRESS_FILTER_CHAIN_PASSTHROUGH);
  assert_eq!(c.verdict_cleartext, ATE_EGRESS_FILTER_CHAIN_CLEARTEXT);
  assert_eq!(c.verdict_denied, ATE_EGRESS_FILTER_CHAIN_DENIED);
  assert_eq!(c.default_http_port, 80);
  assert_eq!(c.default_https_port, 443);

  // Confirm EgressPolicy deserializes using the exact golden JSON field names.
  let mut entry = BTreeMap::new();
  entry.insert(c.sni_rule_pattern_key.as_str(), "api.example.com");
  entry.insert(c.sni_rule_mode_key.as_str(), c.mode_mitm.as_str());
  let mut doc = BTreeMap::new();
  doc.insert(c.sni_rules_key.as_str(), vec![entry]);
  let bytes = serde_json::to_vec(&doc).expect("serialize wire policy");
  let parsed: EgressPolicy = serde_json::from_slice(&bytes).expect("deserialize wire policy");
  assert_eq!(
    parsed.rules,
    vec![SniRule {
      pattern: "api.example.com".to_string(),
      mode: SNI_MODE_MITM.to_string(),
    }]
  );
}

#[test]
fn test_rl_lean_pattern_match() {
  let table = load_golden();
  let mut parse_valid = HashMap::new();
  for tc in &table.pattern_parse_cases {
    assert!(
      matches!(tc.rank.as_str(), "exact" | "wildcard" | "any"),
      "unexpected rank {:?} for {:?}",
      tc.rank,
      tc.pattern
    );
    parse_valid.insert(tc.pattern.as_str(), tc.valid);
  }

  for tc in &table.pattern_match_cases {
    assert_eq!(
      parse_valid.get(tc.pattern.as_str()).copied(),
      Some(tc.valid_pattern),
      "pattern_parse/pattern_match mismatch for {:?}",
      tc.pattern
    );
    assert_eq!(
      pattern_matches(&tc.pattern, &tc.hostname),
      tc.matches,
      "pattern_matches({:?}, {:?})",
      tc.pattern,
      tc.hostname
    );
  }
}

#[test]
fn test_rl_lean_transport_and_tls_verdicts() {
  let table = load_golden();
  let config = new_listener_config();

  for tc in &table.transport_cases {
    let input = tc.has_transport.then_some(tc.transport.as_str());
    let got = transport_verdict(input).unwrap_or("tls_inspect");
    assert_eq!(got, tc.verdict, "transport_verdict({input:?})");

    if tc.verdict != "tls_inspect" {
      let tr_bytes = input.map(|s| s.as_bytes().to_vec());
      let want_bytes = tc.verdict.as_bytes().to_vec();
      let mut mock = MockEnvoyListenerFilter::new();
      mock
        .expect_get_detected_transport_protocol()
        .returning(move || tr_bytes.as_deref().map(EnvoyBuffer::new));
      mock
        .expect_set_filter_state_bytes()
        .withf(move |key, value| key == ATE_EGRESS_FILTER_CHAIN && value == want_bytes.as_slice())
        .once()
        .returning(|_, _| true);
      let mut filter = config.new_listener_filter(&mut mock);
      assert_eq!(
        filter.on_accept(&mut mock),
        envoy_dynamic_module_type_on_listener_filter_status::Continue
      );
    }
  }

  for (idx, tc) in table.tls_verdict_cases.iter().enumerate() {
    let key = TEST_KEY_BASE + idx as u64;
    let policy = tc.has_policy.then(|| {
      Rc::new(EgressPolicy {
        rules: to_sni_rules(&tc.rules),
        hash: key,
      })
    });
    let sni = tc.has_sni.then_some(tc.sni.as_str());
    assert_eq!(
      tls_verdict(policy.as_deref(), sni),
      tc.verdict,
      "tls_verdict case {}",
      tc.name
    );

    let _guard = StoreKeyGuard(key);
    let hash_state = policy.as_ref().map(|p| {
      GlobalEgressPolicyStore::get_local_store().store(key, p);
      key.to_string().into_bytes()
    });
    run_on_accept_tls(
      config.as_ref(),
      sni.map(|s| s.as_bytes().to_vec()),
      hash_state,
      &tc.verdict,
    );
  }

  // Missing, malformed, non-UTF-8, and unknown hashes must deny even when the
  // thread-local store holds a permissive policy.
  let _isolated = IsolatedStoreGuard::enter();
  let key = TEST_KEY_BASE + 0x1000;
  let stored = Rc::new(EgressPolicy {
    rules: vec![SniRule {
      pattern: "*".to_string(),
      mode: SNI_MODE_PASSTHROUGH.to_string(),
    }],
    hash: key,
  });
  GlobalEgressPolicyStore::get_local_store().store(key, &stored);
  let sni = Some(b"api.example.com".to_vec());
  run_on_accept_tls(
    config.as_ref(),
    sni.clone(),
    Some(key.to_string().into_bytes()),
    ATE_EGRESS_FILTER_CHAIN_PASSTHROUGH,
  );
  let bad_hashes = [
    None,
    Some(Vec::new()),
    Some(b"-".to_vec()),
    Some(b"not-a-number".to_vec()),
    Some(b"18446744073709551616".to_vec()),
    Some(b"\xff\xfe".to_vec()),
    Some((key + 1).to_string().into_bytes()),
  ];
  for bad in bad_hashes {
    run_on_accept_tls(
      config.as_ref(),
      sni.clone(),
      bad,
      ATE_EGRESS_FILTER_CHAIN_DENIED,
    );
  }
}

#[test]
fn test_rl_lean_policy_cases_metadata_and_probes() {
  let table = load_golden();
  for pc in &table.policy_cases {
    for r in &pc.rules {
      assert!(
        matches!(r.protocol.as_str(), "http" | "https" | "tls_passthrough"),
        "case {} port {} protocol {:?}",
        pc.name,
        pc.port,
        r.protocol
      );
      match r.ports.kind.as_str() {
        "unset" | "empty" | "all" => assert!(r.ports.numbers.is_none()),
        "numbers" => assert!(r.ports.numbers.is_some()),
        other => panic!("case {} unexpected ports kind {other:?}", pc.name),
      }
      assert!(!r.hostnames.is_empty(), "case {} empty hostnames", pc.name);
    }
    let _ = pc.no_admission_tie;

    let payload = serde_json::to_vec(&WirePolicy {
      rules: &pc.sni_rules,
    })
    .expect("serialize policy_json");
    let mut mock = MockEnvoyHttpFilter::default();
    expect_policy_metadata(&mut mock, payload);
    let parsed = EgressPolicy::new_from_metadata(&mut mock)
      .unwrap_or_else(|| panic!("case {} failed to parse policy_json", pc.name));
    assert_eq!(
      parsed.rules,
      to_sni_rules(&pc.sni_rules),
      "case {} rules",
      pc.name
    );

    for probe in &pc.probes {
      assert_eq!(
        tls_verdict(Some(&parsed), Some(&probe.sni)),
        probe.verdict,
        "case {} probe {:?}",
        pc.name,
        probe.sni
      );
    }
  }
}

fn release_binding(
  store: &mut EgressPolicyStore,
  streams: &mut HashMap<u64, (u64, Rc<EgressPolicy>, Vec<SniRule>)>,
  gauge: &mut usize,
  sid: u64,
) -> &'static str {
  let Some((key, held, _)) = streams.remove(&sid) else {
    return "noop";
  };
  drop(held);
  if store.remove_if_unused(key) {
    *gauge = gauge.checked_sub(1).expect("gauge underflow");
    "released_removed"
  } else {
    "released_kept"
  }
}

#[test]
fn test_rl_lean_store_cases() {
  let table = load_golden();
  for sc in &table.store_cases {
    let mut store = EgressPolicyStore::new();
    let mut streams: HashMap<u64, (u64, Rc<EgressPolicy>, Vec<SniRule>)> = HashMap::new();
    let mut gauge = 0usize;

    for (idx, row) in sc.trace.iter().enumerate() {
      let outcome = match row.step.action.as_str() {
        "open" => {
          assert!(
            !streams.contains_key(&row.step.sid),
            "case {} step {idx}: duplicate open for sid {}",
            sc.name,
            row.step.sid
          );
          let key = row.step.key.expect("open step key");
          let raw_rules = row.step.rules.as_deref().expect("open step rules");
          let rules = to_sni_rules(raw_rules);
          let candidate = Rc::new(EgressPolicy {
            rules: to_sni_rules(raw_rules),
            hash: key,
          });
          if let Some(existing) = store.lookup(key) {
            if existing != candidate {
              "collision"
            } else {
              streams.insert(row.step.sid, (key, existing, rules));
              "shared"
            }
          } else {
            store.store(key, &candidate);
            gauge += 1;
            streams.insert(row.step.sid, (key, candidate, rules));
            "inserted"
          }
        }
        "complete" => release_binding(&mut store, &mut streams, &mut gauge, row.step.sid),
        "drop" => {
          assert!(
            !streams.contains_key(&row.step.sid),
            "case {} step {idx}: unexpected active sid {}",
            sc.name,
            row.step.sid
          );
          "noop"
        }
        other => panic!("case {} step {idx}: unknown action {other:?}", sc.name),
      };

      assert_eq!(outcome, row.outcome, "case {} step {idx} outcome", sc.name);
      assert_eq!(
        store.policies.len(),
        row.entry_count,
        "case {} step {idx} entry_count",
        sc.name
      );
      assert_eq!(gauge, row.gauge, "case {} step {idx} gauge", sc.name);
      assert_eq!(
        streams.len(),
        row.stream_count,
        "case {} step {idx} stream_count",
        sc.name
      );

      for (key, entry) in &store.policies {
        let holders = streams.values().filter(|(k, _, _)| k == key).count();
        assert_eq!(
          Rc::strong_count(entry),
          1 + holders,
          "case {} step {idx} key {key} strong_count",
          sc.name
        );
        assert!(Rc::strong_count(entry) >= 2);
      }
      for (sid, (key, held, want_rules)) in &streams {
        let got = store
          .lookup(*key)
          .unwrap_or_else(|| panic!("case {} step {idx} missing key for sid {sid}", sc.name));
        assert!(Rc::ptr_eq(&got, held));
        assert_eq!(&got.rules, want_rules);
      }
    }
  }
}

fn new_store_filter() -> EgressPolicyStoreFilter {
  EgressPolicyStoreFilter {
    policy: RefCell::new(None),
    store_size: EnvoyGaugeId(11),
    parse_errors: EnvoyCounterId(12),
    policy_shared: EnvoyCounterId(13),
  }
}

fn hash_of_payload(payload: &[u8]) -> u64 {
  let mut mock = MockEnvoyHttpFilter::default();
  expect_policy_metadata(&mut mock, payload.to_vec());
  EgressPolicy::new_from_metadata(&mut mock)
    .expect("parse policy payload")
    .hash
}

fn expect_open_insert(mock: &mut MockEnvoyHttpFilter, payload: Vec<u8>, hash: u64) {
  let hash_bytes = hash.to_string().into_bytes();
  expect_policy_metadata(mock, payload);
  mock
    .expect_increase_gauge()
    .withf(|id, v| *id == EnvoyGaugeId(11) && *v == 1)
    .returning(|_, _| Ok(()))
    .once();
  mock
    .expect_set_filter_state_bytes()
    .withf(move |k, v| k == ATE_POLICY_EGRESS_HASH_NOT_SHARED && v == hash_bytes.as_slice())
    .returning(|_, _| true)
    .once();
}

fn expect_open_shared(mock: &mut MockEnvoyHttpFilter, payload: Vec<u8>, hash: u64) {
  let hash_bytes = hash.to_string().into_bytes();
  expect_policy_metadata(mock, payload);
  mock
    .expect_increment_counter()
    .withf(|id, v| *id == EnvoyCounterId(13) && *v == 1)
    .returning(|_, _| Ok(()))
    .once();
  mock
    .expect_set_filter_state_bytes()
    .withf(move |k, v| k == ATE_POLICY_EGRESS_HASH_NOT_SHARED && v == hash_bytes.as_slice())
    .returning(|_, _| true)
    .once();
}

fn store_case_outcomes<'a>(table: &'a GoldenTable, name: &str) -> Vec<&'a str> {
  table
    .store_cases
    .iter()
    .find(|c| c.name == name)
    .unwrap_or_else(|| panic!("missing store case {name}"))
    .trace
    .iter()
    .map(|s| s.outcome.as_str())
    .collect()
}

#[test]
fn test_rl_lean_store_filter_share_collision_and_drain() {
  let table = load_golden();
  assert_eq!(
    store_case_outcomes(&table, "shared_deferred_drop"),
    vec![
      "inserted",
      "shared",
      "released_kept",
      "released_removed",
      "noop",
      "noop",
    ]
  );

  let payload = serde_json::to_vec(&WirePolicy {
    rules: &[GoldenSniRule {
      pattern: "rl-lean-shared.example.test".to_string(),
      mode: SNI_MODE_MITM.to_string(),
    }],
  })
  .expect("serialize shared policy");
  let hash = hash_of_payload(&payload);
  let _guard = StoreKeyGuard(hash);

  let f1 = new_store_filter();
  let f2 = new_store_filter();
  let mut mock = MockEnvoyHttpFilter::default();

  // Open stream 1: inserted.
  expect_open_insert(&mut mock, payload.clone(), hash);
  assert_eq!(
    f1.on_request_headers(&mut mock, false),
    envoy_dynamic_module_type_on_http_filter_request_headers_status::Continue
  );
  assert_eq!(f1.policy.borrow().as_ref().expect("f1 policy").hash, hash);

  // Open stream 2 with the same policy: shared.
  expect_open_shared(&mut mock, payload.clone(), hash);
  assert_eq!(
    f2.on_request_headers(&mut mock, false),
    envoy_dynamic_module_type_on_http_filter_request_headers_status::Continue
  );

  // Complete stream 1 (kept), then stream 2 (removed), before dropping either.
  f1.on_stream_complete(&mut mock);
  assert!(
    GlobalEgressPolicyStore::get_local_store()
      .lookup(hash)
      .is_some()
  );
  mock
    .expect_decrease_gauge()
    .withf(|id, v| *id == EnvoyGaugeId(11) && *v == 1)
    .returning(|_, _| Ok(()))
    .once();
  f2.on_stream_complete(&mut mock);
  assert!(
    GlobalEgressPolicyStore::get_local_store()
      .lookup(hash)
      .is_none()
  );
  drop(f1);
  drop(f2);

  // Collision case: a distinct policy already stored under `hash` rejects the
  // incoming stream with 400 and preserves the stored policy.
  let existing = Rc::new(EgressPolicy {
    rules: vec![SniRule {
      pattern: "rl-lean-existing.example.test".to_string(),
      mode: SNI_MODE_PASSTHROUGH.to_string(),
    }],
    hash,
  });
  GlobalEgressPolicyStore::get_local_store().store(hash, &existing);
  let f3 = new_store_filter();
  expect_policy_metadata(&mut mock, payload);
  mock
    .expect_send_response()
    .withf(|code, headers, body, details| {
      *code == 400
        && headers.is_empty()
        && body == &Some(&b"hash collision"[..])
        && details == &Some("hash_collision")
    })
    .return_const(())
    .once();
  assert_eq!(
    f3.on_request_headers(&mut mock, false),
    envoy_dynamic_module_type_on_http_filter_request_headers_status::StopIteration
  );
  assert!(f3.policy.borrow().is_none());
  let still = GlobalEgressPolicyStore::get_local_store()
    .lookup(hash)
    .expect("existing policy preserved");
  assert!(Rc::ptr_eq(&still, &existing));
  drop(still);
  f3.on_stream_complete(&mut mock);
  drop(f3);
  drop(existing);
  assert!(GlobalEgressPolicyStore::get_local_store().remove_if_unused(hash));
}

#[test]
fn test_rl_lean_store_filter_interleaved_distinct_keys() {
  let table = load_golden();
  assert_eq!(
    store_case_outcomes(&table, "interleaved_distinct_keys"),
    vec![
      "inserted",
      "inserted",
      "shared",
      "released_removed",
      "released_kept",
      "noop",
      "released_removed",
      "noop",
      "noop",
      "noop",
    ]
  );

  let p1 = serde_json::to_vec(&WirePolicy {
    rules: &[GoldenSniRule {
      pattern: "rl-lean-interleaved-a.example.test".to_string(),
      mode: SNI_MODE_MITM.to_string(),
    }],
  })
  .expect("serialize policy 1");
  let p2 = serde_json::to_vec(&WirePolicy {
    rules: &[GoldenSniRule {
      pattern: "*.rl-lean-interleaved-b.example.test".to_string(),
      mode: SNI_MODE_MITM.to_string(),
    }],
  })
  .expect("serialize policy 2");

  let h1 = hash_of_payload(&p1);
  let h2 = hash_of_payload(&p2);
  let _g1 = StoreKeyGuard(h1);
  let _g2 = StoreKeyGuard(h2);

  let f1 = new_store_filter();
  let f2 = new_store_filter();
  let f3 = new_store_filter();
  let mut mock = MockEnvoyHttpFilter::default();

  // Open stream 1 (p1: inserted), stream 2 (p2: inserted), stream 3 (p1: shared).
  expect_open_insert(&mut mock, p1.clone(), h1);
  assert_eq!(
    f1.on_request_headers(&mut mock, false),
    envoy_dynamic_module_type_on_http_filter_request_headers_status::Continue
  );
  expect_open_insert(&mut mock, p2, h2);
  assert_eq!(
    f2.on_request_headers(&mut mock, false),
    envoy_dynamic_module_type_on_http_filter_request_headers_status::Continue
  );
  assert_ne!(h1, h2, "distinct policies must receive distinct hashes");
  expect_open_shared(&mut mock, p1, h1);
  assert_eq!(
    f3.on_request_headers(&mut mock, false),
    envoy_dynamic_module_type_on_http_filter_request_headers_status::Continue
  );
  assert!(Rc::ptr_eq(
    f1.policy.borrow().as_ref().expect("f1 policy"),
    f3.policy.borrow().as_ref().expect("f3 policy"),
  ));

  // Complete stream 2: p2 removed, p1 still present.
  mock
    .expect_decrease_gauge()
    .withf(|id, v| *id == EnvoyGaugeId(11) && *v == 1)
    .returning(|_, _| Ok(()))
    .once();
  f2.on_stream_complete(&mut mock);
  assert!(
    GlobalEgressPolicyStore::get_local_store()
      .lookup(h2)
      .is_none()
  );
  assert!(
    GlobalEgressPolicyStore::get_local_store()
      .lookup(h1)
      .is_some()
  );

  // Complete stream 1 twice: first keeps p1, second is a no-op (no gauge decrement).
  f1.on_stream_complete(&mut mock);
  f1.on_stream_complete(&mut mock);
  assert!(
    GlobalEgressPolicyStore::get_local_store()
      .lookup(h1)
      .is_some()
  );

  // Complete stream 3: p1 removed.
  mock
    .expect_decrease_gauge()
    .withf(|id, v| *id == EnvoyGaugeId(11) && *v == 1)
    .returning(|_, _| Ok(()))
    .once();
  f3.on_stream_complete(&mut mock);
  assert!(
    GlobalEgressPolicyStore::get_local_store()
      .lookup(h1)
      .is_none()
  );

  drop(f1);
  drop(f2);
  drop(f3);

  // Completing an unopened filter is also a no-op.
  let idle = new_store_filter();
  idle.on_stream_complete(&mut mock);
  drop(idle);
}
