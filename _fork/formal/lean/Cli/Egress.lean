-- Copyright 2026 The Agent Substrate Authors
--
-- Licensed under the Apache License, Version 2.0 (the "License");
-- you may not use this file except in compliance with the License.
-- You may obtain a copy of the License at
--
--     http://www.apache.org/licenses/LICENSE-2.0
--
-- Unless required by applicable law or agreed to in writing, software
-- distributed under the License is distributed on an "AS IS" BASIS,
-- WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
-- See the License for the specific language governing permissions and
-- limitations under the License.

import Lean.Data.Json
import SubstrateFormal.Egress.EgressModel

/-!
# Egress golden table and NDJSON oracle CLI helpers

FORK-ONLY(substrate-rl): provides `Cli.Egress.renderTable` for generating
`cmd/dataplane/envoy/dynamic-modules/egress-policy/testdata/rl_egress_model.golden.json`
and `Cli.Egress.runOracle` for `trace_check egress <queries.ndjson>`.
-/

open Lean (Json)
open SubstrateFormal.Egress

namespace Cli.Egress

/-! ## JSON encoding helpers -/

private def sniRuleJson (r : SniRule) : Json :=
  Json.mkObj [("pattern", .str r.pattern), ("mode", .str r.mode)]

private def sniRulesJson (rs : List SniRule) : Json :=
  Json.arr (rs.map sniRuleJson).toArray

private def portSpecJson : PortSpec → Json
  | .unset => Json.mkObj [("kind", .str "unset")]
  | .empty => Json.mkObj [("kind", .str "empty")]
  | .all => Json.mkObj [("kind", .str "all")]
  | .numbers ns =>
      Json.mkObj
        [ ("kind", .str "numbers")
        , ("numbers", Json.arr (ns.map Lean.toJson).toArray) ]

private def policyRuleJson (r : PolicyRule) : Json :=
  Json.mkObj
    [ ("protocol", .str r.proto.name)
    , ("hostnames", Json.arr (r.hostnames.map Json.str).toArray)
    , ("ports", portSpecJson r.ports) ]

private def renderArray (items : List Json) : String :=
  match items with
  | [] => "[]"
  | _ => "[\n" ++ String.intercalate ",\n" (items.map fun j => "    " ++ j.compress) ++ "\n  ]"

/-! ## Golden conformance table -/

private def constantsJson : Json :=
  Json.mkObj
    [ ("metadata_namespace", .str metadataNamespace)
    , ("policy_json_key", .str policyJsonKey)
    , ("sni_rules_key", .str sniRulesKey)
    , ("sni_rule_pattern_key", .str sniRulePatternKey)
    , ("sni_rule_mode_key", .str sniRuleModeKey)
    , ("hash_filter_state_key", .str hashFilterStateKey)
    , ("hash_not_shared_filter_state_key", .str hashNotSharedFilterStateKey)
    , ("filter_chain_filter_state_key", .str filterChainFilterStateKey)
    , ("mode_mitm", .str sniModeMitm)
    , ("mode_passthrough", .str sniModePassthrough)
    , ("verdict_mitm", .str Verdict.mitm.name)
    , ("verdict_passthrough", .str Verdict.passthrough.name)
    , ("verdict_cleartext", .str Verdict.cleartext.name)
    , ("verdict_denied", .str Verdict.denied.name)
    , ("default_http_port", Lean.toJson defaultHttpPort)
    , ("default_https_port", Lean.toJson defaultHttpsPort) ]

private def samplePatterns : List String :=
  [ "*"
  , "*.example.com"
  , "*.a.b.com"
  , "*.b.com"
  , "*.com"
  , "example.com"
  , "api.example.com"
  , "k.example.com"
  , "az.example.com"
  , "x.a.b.com"
  , "localhost"
  , "1.example.com"
  , "a-b.example.com"
  , "xn--bcher-kva.example"
  , ""
  , "*."
  , "**"
  , "*.*.example.com"
  , "**.example.com"
  , "*example.com"
  , "api.*.example.com"
  , "API.EXAMPLE.COM"
  , "example.com."
  , "192.0.2.1"
  , "01.2.3.4"
  , "example.123"
  , "example.0"
  , "example.9"
  , "2001:db8::1"
  , "foo..example.com"
  , "-a.example.com"
  , "a-.example.com"
  , "https://example.com"
  , "b\u00fccher.example" ]

private def sampleHostnames : List String :=
  [ ""
  , "."
  , "example.com"
  , "api.example.com"
  , "k.example.com"
  , "www.api.example.com"
  , "a.b.example.com"
  , ".example.com"
  , "xexample.com"
  , "evil-example.com"
  , "api.example.co"
  , "api.example.com.evil"
  , "API.example.com"
  , "api.example.com."
  , "a.b.com"
  , "x.a.b.com"
  , "y.x.a.b.com"
  , "b.com"
  , "com"
  , "localhost"
  , "1.example.com"
  , "a-b.example.com"
  , "xn--bcher-kva.example"
  , "\u212a.example.com"
  , "192.0.2.1"
  , "2001:db8::1"
  , "a." ]

private def patternParseCasesJson : List Json :=
  samplePatterns.map fun pat =>
    Json.mkObj
      [ ("pattern", .str pat)
      , ("valid", .bool (parseHostnamePattern pat).isSome)
      , ("rank", .str (patternRank pat).name) ]

private def patternMatchCasesJson : List Json :=
  samplePatterns.flatMap fun pat =>
    let valid := (parseHostnamePattern pat).isSome
    sampleHostnames.map fun host =>
      Json.mkObj
        [ ("pattern", .str pat)
        , ("valid_pattern", .bool valid)
        , ("hostname", .str host)
        , ("matches", .bool (patternMatches pat host)) ]

private def normalizeInputs : List String :=
  [ "example.com"
  , "example.com."
  , "API.Example.COM"
  , "API.Example.COM."
  , "AZ.Example.COM."
  , "z.example.com"
  , "localhost"
  , "LOCALHOST."
  , "1.example.com"
  , "a-b.example.com"
  , "xn--bcher-kva.example."
  , "a"
  , "0"
  , "1"
  , "9"
  , ""
  , "."
  , ".."
  , "example.com.."
  , ".example.com"
  , "foo..example.com"
  , "-a.example.com"
  , "a-.example.com"
  , "192.0.2.1"
  , "192.0.2.1."
  , "01.2.3.4."
  , "example.123"
  , "example.0"
  , "example.9"
  , "example.09"
  , "2001:db8::1"
  , "_dmarc.example.com."
  , "b\u00fccher.example."
  , "\u212a.example.com"
  , "*.example.com"
  , "exa mple.com"
  , "example.com/path"
  , "example.com:443" ]

private def normalizeCasesJson : List Json :=
  normalizeInputs.map fun raw =>
    let (ok, norm) := match normalizeHostname raw with
      | some h => (true, h)
      | none => (false, "")
    Json.mkObj
      [ ("raw", .str raw)
      , ("ok", .bool ok)
      , ("normalized", .str norm) ]

private def transportInputs : List (Option String) :=
  [ none
  , some "raw_buffer"
  , some "tls"
  , some "TLS"
  , some "quic"
  , some ""
  , some "http"
  , some "tls " ]

private def transportCasesJson : List Json :=
  transportInputs.map fun tr =>
    let verdict := match transportVerdict tr with
      | none => "tls_inspect"
      | some v => v.name
    let base := [("verdict", Json.str verdict)]
    let fields := match tr with
      | none => ("has_transport", Json.bool false) :: ("transport", Json.str "") :: base
      | some t => ("has_transport", Json.bool true) :: ("transport", Json.str t) :: base
    Json.mkObj fields

private structure TlsCase where
  name : String
  policy : Option (List SniRule)
  sni : Option String

private def tlsCases : List TlsCase :=
  let exactAndWild : List SniRule :=
    [ ⟨"api.example.com", "mitm"⟩
    , ⟨"pinned.example.com", "passthrough"⟩
    , ⟨"*.example.com", "mitm"⟩
    , ⟨"*.example.org", "passthrough"⟩ ]
  let nested : List SniRule :=
    [ ⟨"x.a.b.com", "mitm"⟩
    , ⟨"*.a.b.com", "passthrough"⟩
    , ⟨"*.b.com", "mitm"⟩
    , ⟨"*", "passthrough"⟩ ]
  let unknownFirst : List SniRule :=
    [ ⟨"*.example.com", "not-a-mode"⟩
    , ⟨"api.example.com", "mitm"⟩
    , ⟨"*", "passthrough"⟩ ]
  let knownThenUnknown : List SniRule :=
    [ ⟨"api.example.com", "mitm"⟩
    , ⟨"pinned.example.com", "passthrough"⟩
    , ⟨"*.example.com", "MITM"⟩
    , ⟨"*.example.org", ""⟩
    , ⟨"*", "passthrough"⟩ ]
  let anyMitm : List SniRule := [⟨"*", "mitm"⟩]
  let anyPt : List SniRule := [⟨"*", "passthrough"⟩]
  let kelvin : List SniRule := [⟨"k.example.com", "passthrough"⟩]
  let az : List SniRule := [⟨"az.example.com", "mitm"⟩]
  let zoneWild : List SniRule := [⟨"*.zone.example", "mitm"⟩]
  [ ⟨"missing_policy_valid_sni", none, some "api.example.com"⟩
  , ⟨"missing_policy_missing_sni", none, none⟩
  , ⟨"missing_sni_any_mitm", some anyMitm, none⟩
  , ⟨"missing_sni_any_passthrough", some anyPt, none⟩
  , ⟨"empty_sni_any_passthrough", some anyPt, some ""⟩
  , ⟨"dot_sni_any_passthrough", some anyPt, some "."⟩
  , ⟨"empty_rules", some [], some "api.example.com"⟩
  , ⟨"exact_mitm", some exactAndWild, some "api.example.com"⟩
  , ⟨"exact_mitm_upper_trailing_dot", some exactAndWild, some "API.Example.COM."⟩
  , ⟨"exact_passthrough", some exactAndWild, some "pinned.example.com"⟩
  , ⟨"exact_passthrough_upper_dot", some exactAndWild, some "PINNED.EXAMPLE.COM."⟩
  , ⟨"wildcard_mitm", some exactAndWild, some "www.example.com"⟩
  , ⟨"wildcard_passthrough", some exactAndWild, some "WWW.Example.ORG."⟩
  , ⟨"wildcard_rejects_apex", some exactAndWild, some "example.org"⟩
  , ⟨"wildcard_rejects_multi_label", some exactAndWild, some "a.b.example.org"⟩
  , ⟨"wildcard_rejects_empty_label", some exactAndWild, some ".example.org"⟩
  , ⟨"wildcard_rejects_no_dot", some exactAndWild, some "xexample.org"⟩
  , ⟨"wildcard_rejects_hyphen_suffix", some exactAndWild, some "evil-example.org"⟩
  , ⟨"wildcard_rejects_trailing_extra", some exactAndWild, some "www.example.org.evil"⟩
  , ⟨"exact_rejects_double_dot", some exactAndWild, some "api.example.com.."⟩
  , ⟨"exact_rejects_ip", some exactAndWild, some "192.0.2.1"⟩
  , ⟨"unmatched_denied", some exactAndWild, some "other.test"⟩
  , ⟨"nested_exact_wins", some nested, some "x.a.b.com"⟩
  , ⟨"nested_deeper_wildcard", some nested, some "y.a.b.com"⟩
  , ⟨"nested_shallower_wildcard", some nested, some "a.b.com"⟩
  , ⟨"nested_three_labels_falls_to_star", some nested, some "z.y.a.b.com"⟩
  , ⟨"nested_apex_falls_to_star", some nested, some "b.com"⟩
  , ⟨"unknown_mode_first_denies", some unknownFirst, some "api.example.com"⟩
  , ⟨"unknown_mode_first_other_host", some unknownFirst, some "other.test"⟩
  , ⟨"known_before_unknown_mitm", some knownThenUnknown, some "api.example.com"⟩
  , ⟨"known_before_unknown_passthrough", some knownThenUnknown, some "pinned.example.com"⟩
  , ⟨"uppercase_mode_denies", some knownThenUnknown, some "www.example.com"⟩
  , ⟨"empty_mode_denies", some knownThenUnknown, some "www.example.org"⟩
  , ⟨"any_mitm_localhost", some anyMitm, some "localhost"⟩
  , ⟨"any_passthrough_punycode", some anyPt, some "XN--BCHER-KVA.EXAMPLE."⟩
  , ⟨"kelvin_does_not_match_k", some kelvin, some "\u212a.example.com"⟩
  , ⟨"ascii_K_matches_k", some kelvin, some "K.example.com"⟩
  , ⟨"exact_mitm_upper_az_dot", some az, some "AZ.EXAMPLE.COM."⟩
  , ⟨"exact_rejects_upper_az_double_dot", some az, some "AZ.EXAMPLE.COM.."⟩
  , ⟨"wildcard_mitm_upper_z_suffix", some zoneWild, some "AZ.ZONE.EXAMPLE."⟩
  , ⟨"duplicate_first_mitm_wins", some [⟨"a.test", "mitm"⟩, ⟨"a.test", "passthrough"⟩], some "a.test"⟩
  , ⟨"duplicate_first_passthrough_wins", some [⟨"a.test", "passthrough"⟩, ⟨"a.test", "mitm"⟩], some "a.test"⟩ ]

private def tlsCasesJson : List Json :=
  tlsCases.map fun tc =>
    let (hasPol, rules) := match tc.policy with
      | none => (false, [])
      | some rs => (true, rs)
    let (hasSni, sni) := match tc.sni with
      | none => (false, "")
      | some s => (true, s)
    Json.mkObj
      [ ("name", .str tc.name)
      , ("has_policy", .bool hasPol)
      , ("rules", sniRulesJson rules)
      , ("has_sni", .bool hasSni)
      , ("sni", .str sni)
      , ("verdict", .str (tlsVerdict tc.policy tc.sni).name) ]

private structure PolicyCase where
  name : String
  port : Nat
  rules : List PolicyRule
  probes : List String

private def policyCases : List PolicyCase :=
  let mixed : List PolicyRule :=
    [ ⟨.tlsPassthrough, ["*"], .numbers [443]⟩
    , ⟨.https, ["*.example.com"], .all⟩
    , ⟨.tlsPassthrough, ["api.example.com"], .all⟩
    , ⟨.https, ["api.example.com"], .unset⟩
    , ⟨.tlsPassthrough, ["x.example.com"], .all⟩
    , ⟨.https, ["*.b.com"], .numbers [443]⟩
    , ⟨.tlsPassthrough, ["*.a.b.com"], .numbers [443]⟩
    , ⟨.http, ["plain.example.com"], .numbers [443]⟩ ]
  [ ⟨"empty_policy", 443, [], ["api.example.com"]⟩
  , ⟨"http_only_default_port", 80, [⟨.http, ["api.example.com"], .unset⟩], ["api.example.com"]⟩
  , ⟨"https_default_port_443", 443, [⟨.https, ["api.example.com", "*.example.org"], .unset⟩],
      ["api.example.com", "API.EXAMPLE.COM.", "www.example.org", "example.org", "a.b.example.org"]⟩
  , ⟨"https_default_port_other", 8443, [⟨.https, ["api.example.com"], .unset⟩], ["api.example.com"]⟩
  , ⟨"https_empty_ports_dropped", 443, [⟨.https, ["api.example.com"], .empty⟩], ["api.example.com"]⟩
  , ⟨"passthrough_unset_ports_dropped", 443, [⟨.tlsPassthrough, ["*"], .unset⟩], ["api.example.com"]⟩
  , ⟨"passthrough_unset_ports_dropped_port_0", 0, [⟨.tlsPassthrough, ["*"], .unset⟩], ["api.example.com"]⟩
  , ⟨"port_boundary_min_1", 1, [⟨.https, ["min.example.com"], .numbers [1]⟩], ["min.example.com"]⟩
  , ⟨"port_boundary_max_65535", 65535, [⟨.tlsPassthrough, ["max.example.com"], .numbers [65535]⟩], ["max.example.com"]⟩
  , ⟨"passthrough_named_port", 8443, [⟨.tlsPassthrough, ["tls.example.com", "*"], .numbers [8443, 9443]⟩],
      ["tls.example.com", "other.example.com"]⟩
  , ⟨"passthrough_all_ports", 12345, [⟨.tlsPassthrough, ["tls.example.com"], .all⟩],
      ["tls.example.com", "other.example.com"]⟩
  , ⟨"mixed_precedence_443", 443, mixed,
      ["api.example.com", "x.example.com", "www.example.com", "a.b.com", "x.a.b.com", "other.net"]⟩
  , ⟨"mixed_precedence_443_reversed", 443, mixed.reverse,
      ["api.example.com", "x.example.com", "www.example.com", "a.b.com", "x.a.b.com", "other.net"]⟩
  , ⟨"mixed_precedence_8443", 8443, mixed,
      ["api.example.com", "x.example.com", "www.example.com", "a.b.com", "x.a.b.com", "other.net"]⟩
  , ⟨"name_outranks_port", 443,
      [ ⟨.https, ["*"], .unset⟩
      , ⟨.tlsPassthrough, ["a.example.com"], .all⟩
      , ⟨.https, ["*.example.com"], .unset⟩
      , ⟨.https, ["b.example.com"], .unset⟩
      , ⟨.tlsPassthrough, ["*.example.org"], .numbers [443]⟩
      , ⟨.https, ["*.example.net"], .all⟩ ],
      ["a.example.com", "b.example.com", "c.example.com", "c.example.org", "c.example.net", "z.test"]⟩
  , ⟨"split_patterns_of_one_rule", 443,
      [ ⟨.https, ["*", "api.example.com"], .unset⟩
      , ⟨.tlsPassthrough, ["*.example.com"], .numbers [443]⟩ ],
      ["api.example.com", "admin.example.com", "other.test"]⟩
  , ⟨"stable_order_within_rank", 443,
      [ ⟨.https, ["b.example.com", "a.example.com"], .unset⟩
      , ⟨.tlsPassthrough, ["c.example.com"], .numbers [443]⟩ ],
      ["a.example.com", "b.example.com", "c.example.com"]⟩
  , ⟨"star_named_beats_star_all", 443,
      [ ⟨.tlsPassthrough, ["*"], .all⟩
      , ⟨.https, ["*"], .numbers [443]⟩ ],
      ["api.example.com"]⟩
  , ⟨"wildcard_named_beats_wildcard_all", 443,
      [ ⟨.tlsPassthrough, ["*.example.com"], .all⟩
      , ⟨.https, ["*.example.com"], .numbers [443]⟩ ],
      ["api.example.com", "example.com"]⟩
  , ⟨"invalid_entries_dropped", 443,
      [ ⟨.https, ["good.example.com", "BAD.example.com", "*.*.example.com", ""], .numbers [0, -1, 443, 65536]⟩
      , ⟨.tlsPassthrough, ["only-bad-port.example.com"], .numbers [0, 70000]⟩ ],
      ["good.example.com", "bad.example.com", "only-bad-port.example.com"]⟩
  , ⟨"invalid_port_wrap_443", 443,
      [ ⟨.https, ["wrap.example.com"], .numbers [65979]⟩
      , ⟨.tlsPassthrough, ["neg.example.com"], .numbers [-65093]⟩ ],
      ["wrap.example.com", "neg.example.com"]⟩
  , ⟨"invalid_port_wrap_4464", 4464,
      [ ⟨.tlsPassthrough, ["wrap70k.example.com"], .numbers [70000]⟩ ],
      ["wrap70k.example.com"]⟩
  , ⟨"invalid_port_wrap_0", 0,
      [ ⟨.https, ["zero.example.com"], .numbers [0, 65536]⟩ ],
      ["zero.example.com"]⟩
  , ⟨"invalid_port_wrap_65535", 65535,
      [ ⟨.https, ["neg1.example.com"], .numbers [-1]⟩ ],
      ["neg1.example.com"]⟩
  , ⟨"port_zero_matches_only_all", 0,
      [ ⟨.https, ["named.example.com"], .numbers [443]⟩
      , ⟨.tlsPassthrough, ["all.example.com"], .all⟩ ],
      ["named.example.com", "all.example.com"]⟩
  , ⟨"admission_tie_same_port", 443,
      [ ⟨.https, ["api.example.com"], .numbers [443]⟩
      , ⟨.tlsPassthrough, ["api.example.com"], .numbers [443]⟩ ],
      ["api.example.com"]⟩
  , ⟨"admission_tie_both_all", 443,
      [ ⟨.https, ["*.example.com"], .all⟩
      , ⟨.tlsPassthrough, ["*.example.com"], .all⟩ ],
      ["api.example.com"]⟩ ]

private def policyCasesJson : List Json :=
  policyCases.map fun pc =>
    let cp := compilePolicy pc.rules
    let sr := sniRules cp pc.port
    let probes := pc.probes.map fun sni =>
      Json.mkObj
        [ ("sni", .str sni)
        , ("verdict", .str (tlsVerdict (some sr) (some sni)).name) ]
    Json.mkObj
      [ ("name", .str pc.name)
      , ("port", Lean.toJson pc.port)
      , ("rules", Json.arr (pc.rules.map policyRuleJson).toArray)
      , ("no_admission_tie", .bool (noAdmissionTie cp))
      , ("sni_rules", sniRulesJson sr)
      , ("probes", Json.arr probes.toArray) ]

private def storeActionJson : StoreAction Nat → Json
  | .openStream sid key rules =>
      Json.mkObj
        [ ("action", .str "open")
        , ("sid", Lean.toJson sid)
        , ("key", Lean.toJson key.toNat)
        , ("rules", sniRulesJson rules) ]
  | .completeStream sid =>
      Json.mkObj [("action", .str "complete"), ("sid", Lean.toJson sid)]
  | .dropStream sid =>
      Json.mkObj [("action", .str "drop"), ("sid", Lean.toJson sid)]

private def storeTraceSteps (s : StoreState Nat) : List (StoreAction Nat) → List Json
  | [] => []
  | a :: as =>
      let (s1, out) := stepStore s a
      let row := Json.mkObj
        [ ("step", storeActionJson a)
        , ("outcome", .str out.name)
        , ("entry_count", Lean.toJson s1.entries.length)
        , ("gauge", Lean.toJson s1.gauge)
        , ("stream_count", Lean.toJson s1.streams.length) ]
      row :: storeTraceSteps s1 as

private def storeCasesJson : List Json :=
  let p1 : List SniRule := [⟨"api.example.com", "mitm"⟩]
  let p2 : List SniRule := [⟨"other.example.com", "passthrough"⟩]
  let p3 : List SniRule := [⟨"*.example.org", "mitm"⟩]
  let cases : List (String × List (StoreAction Nat)) :=
    [ ("single_open_complete_drop",
        [.openStream 1 10 p1, .completeStream 1, .dropStream 1])
    , ("shared_deferred_drop",
        [ .openStream 1 20 p1, .openStream 2 20 p1
        , .completeStream 1, .completeStream 2
        , .dropStream 1, .dropStream 2 ])
    , ("collision_preserves_existing_then_reuses_after_drain",
        [ .openStream 1 30 p1, .openStream 2 30 p2
        , .completeStream 2, .completeStream 1
        , .openStream 3 30 p2, .completeStream 3
        , .dropStream 1, .dropStream 2, .dropStream 3 ])
    , ("interleaved_distinct_keys",
        [ .openStream 1 40 p1, .openStream 2 41 p3, .openStream 3 40 p1
        , .completeStream 2, .completeStream 1, .completeStream 1
        , .completeStream 3, .dropStream 1, .dropStream 2, .dropStream 3 ])
    , ("complete_unknown_noop",
        [.completeStream 99, .dropStream 99]) ]
  cases.map fun (name, acts) =>
    Json.mkObj
      [ ("name", .str name)
      , ("trace", Json.arr (storeTraceSteps (initStore Nat) acts).toArray) ]

/-- Renders the deterministic JSON golden conformance table. -/
def renderTable : String :=
  String.intercalate "\n"
    [ "{"
    , "  \"schema_version\": 1,"
    , "  \"constants\": " ++ constantsJson.compress ++ ","
    , "  \"pattern_parse_cases\": " ++ renderArray patternParseCasesJson ++ ","
    , "  \"pattern_match_cases\": " ++ renderArray patternMatchCasesJson ++ ","
    , "  \"normalize_cases\": " ++ renderArray normalizeCasesJson ++ ","
    , "  \"transport_cases\": " ++ renderArray transportCasesJson ++ ","
    , "  \"tls_verdict_cases\": " ++ renderArray tlsCasesJson ++ ","
    , "  \"policy_cases\": " ++ renderArray policyCasesJson ++ ","
    , "  \"store_cases\": " ++ renderArray storeCasesJson
    , "}"
    , "" ]

/-! ## Fail-closed NDJSON oracle -/

private def checkAllowedKeys (j : Json) (allowed : List String) : Except String Unit := do
  let obj ← j.getObj?
  for (k, _) in obj.toList do
    if !allowed.contains k then
      throw s!"unknown field {k}"

private def getRequired (j : Json) (field : String) : Except String Json := do
  let v ← j.getObjVal? field
  match v with
  | .null => throw s!"{field}: must not be null"
  | _ => return v

private def getStr (j : Json) (field : String) : Except String String := do
  let v ← getRequired j field
  v.getStr?.mapError (fun msg => s!"{field}: {msg}")

private def getStrOpt (j : Json) (field : String) : Except String (Option String) := do
  let _ ← j.getObj?
  match j.getObjVal? field with
  | .error _ => return none
  | .ok .null => throw s!"{field}: must not be null"
  | .ok v =>
      let s ← v.getStr?.mapError (fun msg => s!"{field}: {msg}")
      return some s

private def getArr (j : Json) (field : String) : Except String (Array Json) := do
  let v ← getRequired j field
  v.getArr?.mapError (fun msg => s!"{field}: {msg}")

private def getArrOpt (j : Json) (field : String) : Except String (Option (Array Json)) := do
  let _ ← j.getObj?
  match j.getObjVal? field with
  | .error _ => return none
  | .ok .null => throw s!"{field}: must not be null"
  | .ok v =>
      let a ← v.getArr?.mapError (fun msg => s!"{field}: {msg}")
      return some a

private def parseExactInt (field : String) (v : Json) : Except String Int := do
  match v with
  | .null => throw s!"{field}: must not be null"
  | .num n =>
      if n.exponent != 0 then
        throw s!"{field}: must be an exact integer"
      return n.mantissa
  | _ => throw s!"{field}: expected integer"

private def getIntBounded (j : Json) (field : String) (lo hi : Int) : Except String Int := do
  let v ← getRequired j field
  let n ← parseExactInt field v
  if n < lo || n > hi then
    throw s!"{field}: out of range [{lo}, {hi}]"
  return n

private def getNatBounded (j : Json) (field : String) (hi : Nat) : Except String Nat := do
  let n ← getIntBounded j field 0 (hi : Int)
  return n.toNat

private def maxUInt64 : Nat := 18446744073709551615
private def minInt32 : Int := -2147483648
private def maxInt32 : Int := 2147483647

private def parseSniRule (j : Json) : Except String SniRule := do
  checkAllowedKeys j ["pattern", "mode"]
  let pat ← getStr j "pattern"
  let mode ← getStr j "mode"
  return ⟨pat, mode⟩

private def parseSniRules (arr : Array Json) : Except String (List SniRule) := do
  let mut out : List SniRule := []
  for item in arr do
    out := (← parseSniRule item) :: out
  return out.reverse

private def parseProtocol (s : String) : Except String Protocol :=
  match s with
  | "http" => .ok .http
  | "https" => .ok .https
  | "tls_passthrough" => .ok .tlsPassthrough
  | _ => .error s!"unknown protocol {s}"

private def parsePortSpec (j : Json) : Except String PortSpec := do
  let kind ← getStr j "kind"
  match kind with
  | "unset" =>
      checkAllowedKeys j ["kind"]
      return .unset
  | "empty" =>
      checkAllowedKeys j ["kind"]
      return .empty
  | "all" =>
      checkAllowedKeys j ["kind"]
      return .all
  | "numbers" =>
      checkAllowedKeys j ["kind", "numbers"]
      let arr ← getArr j "numbers"
      let mut out : List Int := []
      for item in arr do
        let n ← parseExactInt "numbers" item
        if n < minInt32 || n > maxInt32 then
          throw s!"numbers: out of range [{minInt32}, {maxInt32}]"
        out := n :: out
      return .numbers out.reverse
  | _ => throw s!"unknown ports kind {kind}"

private def parsePolicyRule (j : Json) : Except String PolicyRule := do
  checkAllowedKeys j ["protocol", "hostnames", "ports"]
  let proto ← parseProtocol (← getStr j "protocol")
  let hArr ← getArr j "hostnames"
  let mut hosts : List String := []
  for item in hArr do
    match item with
    | .null => throw "hostnames: must not be null"
    | _ =>
        let s ← item.getStr?.mapError (fun msg => s!"hostnames: {msg}")
        hosts := s :: hosts
  let ports ← parsePortSpec (← getRequired j "ports")
  return ⟨proto, hosts.reverse, ports⟩

private def parsePolicyRules (arr : Array Json) : Except String (List PolicyRule) := do
  let mut out : List PolicyRule := []
  for item in arr do
    out := (← parsePolicyRule item) :: out
  return out.reverse

private def parseStoreAction (j : Json) : Except String (StoreAction Nat) := do
  let action ← getStr j "action"
  match action with
  | "open" =>
      checkAllowedKeys j ["action", "sid", "key", "rules"]
      let sid ← getNatBounded j "sid" maxUInt64
      let key ← getNatBounded j "key" maxUInt64
      let rules ← parseSniRules (← getArr j "rules")
      return .openStream sid (UInt64.ofNat key) rules
  | "complete" =>
      checkAllowedKeys j ["action", "sid"]
      let sid ← getNatBounded j "sid" maxUInt64
      return .completeStream sid
  | "drop" =>
      checkAllowedKeys j ["action", "sid"]
      let sid ← getNatBounded j "sid" maxUInt64
      return .dropStream sid
  | _ => throw s!"unknown store action {action}"

private def evalLine (j : Json) : Except String Json := do
  let op ← getStr j "op"
  match op with
  | "pattern_match" =>
      checkAllowedKeys j ["op", "pattern", "hostname"]
      let pat ← getStr j "pattern"
      let host ← getStr j "hostname"
      return Json.mkObj
        [ ("matches", .bool (patternMatches pat host))
        , ("rank", .str (patternRank pat).name)
        , ("valid_pattern", .bool (parseHostnamePattern pat).isSome) ]
  | "normalize_hostname" =>
      checkAllowedKeys j ["op", "raw"]
      let raw ← getStr j "raw"
      let (ok, norm) := match normalizeHostname raw with
        | some h => (true, h)
        | none => (false, "")
      return Json.mkObj [("normalized", .str norm), ("ok", .bool ok)]
  | "transport_verdict" =>
      checkAllowedKeys j ["op", "transport"]
      let tr ← getStrOpt j "transport"
      let v := match transportVerdict tr with
        | none => "tls_inspect"
        | some vd => vd.name
      return Json.mkObj [("verdict", .str v)]
  | "tls_verdict" =>
      checkAllowedKeys j ["op", "rules", "sni"]
      let pol ← match ← getArrOpt j "rules" with
        | none => pure none
        | some arr => pure (some (← parseSniRules arr))
      let sni ← getStrOpt j "sni"
      return Json.mkObj [("verdict", .str (tlsVerdict pol sni).name)]
  | "sni_rules" =>
      checkAllowedKeys j ["op", "port", "rules"]
      let port ← getNatBounded j "port" maxPort
      let rules ← parsePolicyRules (← getArr j "rules")
      let cp := compilePolicy rules
      return Json.mkObj
        [ ("no_admission_tie", .bool (noAdmissionTie cp))
        , ("sni_rules", sniRulesJson (sniRules cp port)) ]
  | "eval_policy" =>
      checkAllowedKeys j ["op", "port", "rules", "transport", "sni"]
      let port ← getNatBounded j "port" maxPort
      let rules ← parsePolicyRules (← getArr j "rules")
      let tr ← getStrOpt j "transport"
      let sni ← getStrOpt j "sni"
      let cp := compilePolicy rules
      let sr := sniRules cp port
      return Json.mkObj
        [ ("no_admission_tie", .bool (noAdmissionTie cp))
        , ("sni_rules", sniRulesJson sr)
        , ("verdict", .str (connectionVerdict tr (some sr) sni).name) ]
  | "store_trace" =>
      checkAllowedKeys j ["op", "steps"]
      let arr ← getArr j "steps"
      if arr.isEmpty then
        throw "steps: must not be empty"
      let mut acts : List (StoreAction Nat) := []
      for item in arr do
        acts := (← parseStoreAction item) :: acts
      let (st, outs) := runStore (initStore Nat) acts.reverse
      return Json.mkObj
        [ ("entry_count", Lean.toJson st.entries.length)
        , ("gauge", Lean.toJson st.gauge)
        , ("outcomes", Json.arr (outs.map fun o => Json.str o.name).toArray)
        , ("stream_count", Lean.toJson st.streams.length) ]
  | _ => throw s!"unknown op {op}"

private def isBlankLine (s : String) : Bool :=
  s.toList.all Char.isWhitespace

/-- Runs the `trace_check egress <queries.ndjson>` oracle. -/
def runOracle (args : List String) : IO UInt32 := do
  let path ← match args with
    | [p] =>
        if p.isEmpty then
          IO.eprintln "usage: trace_check egress <queries.ndjson>"
          return 2
        if p.startsWith "-" then
          IO.eprintln s!"trace_check egress: unknown flag {p}"
          return 2
        pure p
    | _ =>
        IO.eprintln "usage: trace_check egress <queries.ndjson>"
        return 2
  let lines ← try
      IO.FS.lines path
    catch e =>
      IO.eprintln s!"trace_check egress: reading {path}: {e}"
      return 1
  let mut lineNo : Nat := 0
  let mut queries : Nat := 0
  let mut outputs : Array String := #[]
  for raw in lines do
    lineNo := lineNo + 1
    if isBlankLine raw then
      continue
    queries := queries + 1
    match Json.parse raw >>= evalLine with
    | .error msg =>
        IO.eprintln s!"{path}:{lineNo}: {msg}"
        return 1
    | .ok out =>
        outputs := outputs.push out.compress
  if queries == 0 then
    IO.eprintln s!"{path}: empty query file"
    return 1
  for line in outputs do
    IO.println line
  return 0

end Cli.Egress
