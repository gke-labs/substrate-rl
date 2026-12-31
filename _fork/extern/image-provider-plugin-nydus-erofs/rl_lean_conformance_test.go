// Copyright 2026 Google LLC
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

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

const (
	leanImageCacheGoldenPath = "testdata/rl_imagecache_model.golden.json"
	leanOracleTimeout        = 60 * time.Second
)

var authHashHex32Re = regexp.MustCompile(`^[0-9a-f]{32}$`)

func decodeStrictJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if tok, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err != nil {
			return fmt.Errorf("trailing JSON data: %w", err)
		}
		return fmt.Errorf("unexpected trailing JSON token %v", tok)
	}
	return nil
}

func checkAuthHash(hdr, got string) error {
	if hdr == "" {
		if got != "anon" {
			return fmt.Errorf("hashAuthHeader(\"\") = %q, want \"anon\"", got)
		}
		return nil
	}
	if !authHashHex32Re.MatchString(got) {
		return fmt.Errorf("hashAuthHeader(%q) = %q, want 32 lowercase hex chars", hdr, got)
	}
	sum := sha256.Sum256([]byte(hdr))
	want := hex.EncodeToString(sum[:16])
	if got != want {
		return fmt.Errorf("hashAuthHeader(%q) = %q, want %q", hdr, got, want)
	}
	return nil
}

type leanScope struct {
	Host   string `json:"host"`
	Repo   string `json:"repo"`
	Digest string `json:"digest"`
}

type leanScopeKeyCase struct {
	A     leanScope `json:"a"`
	B     leanScope `json:"b"`
	Equal bool      `json:"equal"`
}

type leanAuthTagCase struct {
	A     string `json:"a"`
	B     string `json:"b"`
	Equal bool   `json:"equal"`
	AAnon bool   `json:"a_anon"`
	BAnon bool   `json:"b_anon"`
}

type leanGoogleRegistryCase struct {
	Host  string `json:"host"`
	Valid bool   `json:"valid"`
}

type leanHostCase struct {
	Host       string `json:"host"`
	Valid      bool   `json:"valid"`
	Normalized string `json:"normalized"`
}

type leanRepoCase struct {
	Repo  string `json:"repo"`
	Valid bool   `json:"valid"`
}

type leanTagCase struct {
	Tag   string `json:"tag"`
	Valid bool   `json:"valid"`
}

type leanImageRefCase struct {
	Ref       string `json:"ref"`
	Valid     bool   `json:"valid"`
	Host      string `json:"host"`
	Repo      string `json:"repo"`
	Reference string `json:"reference"`
	DigestHex string `json:"digest_hex"`
}

type leanByteRangeCase struct {
	Range  string `json:"range"`
	MaxLen uint64 `json:"max_len"`
	Valid  bool   `json:"valid"`
	Start  uint64 `json:"start"`
	End    uint64 `json:"end"`
}

type leanImageCacheGolden struct {
	SchemaVersion       int                      `json:"schema_version"`
	ScopeKeyCases       []leanScopeKeyCase       `json:"scope_key_cases"`
	AuthTagCases        []leanAuthTagCase        `json:"auth_tag_cases"`
	GoogleRegistryCases []leanGoogleRegistryCase `json:"google_registry_cases"`
	HostCases           []leanHostCase           `json:"host_cases"`
	RepoCases           []leanRepoCase           `json:"repo_cases"`
	TagCases            []leanTagCase            `json:"tag_cases"`
	ImageRefCases       []leanImageRefCase       `json:"image_ref_cases"`
	ByteRangeCases      []leanByteRangeCase      `json:"byte_range_cases"`
}

func loadLeanImageCacheGolden(t *testing.T) leanImageCacheGolden {
	t.Helper()
	raw, err := os.ReadFile(leanImageCacheGoldenPath)
	if err != nil {
		t.Fatalf("reading %s: %v", leanImageCacheGoldenPath, err)
	}
	var g leanImageCacheGolden
	if err := decodeStrictJSON(raw, &g); err != nil {
		t.Fatalf("decoding %s: %v", leanImageCacheGoldenPath, err)
	}
	if g.SchemaVersion != 1 {
		t.Fatalf("%s schema_version = %d, want 1", leanImageCacheGoldenPath, g.SchemaVersion)
	}
	if len(g.ScopeKeyCases) == 0 || len(g.AuthTagCases) == 0 ||
		len(g.GoogleRegistryCases) == 0 || len(g.HostCases) == 0 ||
		len(g.RepoCases) == 0 || len(g.TagCases) == 0 ||
		len(g.ImageRefCases) == 0 || len(g.ByteRangeCases) == 0 {
		t.Fatalf("%s contains an empty case section", leanImageCacheGoldenPath)
	}
	return g
}

// TestRLLeanImageCacheGolden checks imageScopeKey, hashAuthHeader,
// isGoogleRegistry, parseStrictUpstreamHost, isValidRepoPath, parseImageRef,
// and parseByteRange against the Lean ImageCacheModel golden table.
func TestRLLeanImageCacheGolden(t *testing.T) {
	g := loadLeanImageCacheGolden(t)

	t.Run("scope_keys", func(t *testing.T) {
		for _, tc := range g.ScopeKeyCases {
			ka := imageScopeKey(tc.A.Host, tc.A.Repo, tc.A.Digest)
			kb := imageScopeKey(tc.B.Host, tc.B.Repo, tc.B.Digest)
			if !isHex64(ka) || !isHex64(kb) {
				t.Errorf("imageScopeKey returned non-hex64: %q, %q", ka, kb)
			}
			if got := ka == kb; got != tc.Equal {
				t.Errorf("imageScopeKey(%+v) == imageScopeKey(%+v): got %v, want %v", tc.A, tc.B, got, tc.Equal)
			}
		}
	})

	t.Run("auth_tags", func(t *testing.T) {
		for _, tc := range g.AuthTagCases {
			ha := hashAuthHeader(tc.A)
			hb := hashAuthHeader(tc.B)
			if err := checkAuthHash(tc.A, ha); err != nil {
				t.Error(err)
			}
			if err := checkAuthHash(tc.B, hb); err != nil {
				t.Error(err)
			}
			if got := ha == hb; got != tc.Equal {
				t.Errorf("hashAuthHeader(%q) == hashAuthHeader(%q): got %v, want %v", tc.A, tc.B, got, tc.Equal)
			}
			if got := ha == "anon"; got != tc.AAnon {
				t.Errorf("hashAuthHeader(%q) anon = %v, want %v", tc.A, got, tc.AAnon)
			}
			if got := hb == "anon"; got != tc.BAnon {
				t.Errorf("hashAuthHeader(%q) anon = %v, want %v", tc.B, got, tc.BAnon)
			}
		}
	})

	t.Run("google_registry", func(t *testing.T) {
		for _, tc := range g.GoogleRegistryCases {
			if got := isGoogleRegistry(tc.Host); got != tc.Valid {
				t.Errorf("isGoogleRegistry(%q) = %v, want %v", tc.Host, got, tc.Valid)
			}
		}
	})

	t.Run("hosts", func(t *testing.T) {
		for _, tc := range g.HostCases {
			got, err := parseStrictUpstreamHost(tc.Host)
			if (err == nil) != tc.Valid {
				t.Errorf("parseStrictUpstreamHost(%q) = (%q, %v), want valid=%v", tc.Host, got, err, tc.Valid)
				continue
			}
			if tc.Valid && got != tc.Normalized {
				t.Errorf("parseStrictUpstreamHost(%q) = %q, want %q", tc.Host, got, tc.Normalized)
			}
		}
	})

	t.Run("repos", func(t *testing.T) {
		for _, tc := range g.RepoCases {
			if got := isValidRepoPath(tc.Repo); got != tc.Valid {
				t.Errorf("isValidRepoPath(%q) = %v, want %v", tc.Repo, got, tc.Valid)
			}
		}
	})

	t.Run("tags", func(t *testing.T) {
		for _, tc := range g.TagCases {
			ref := "gcr.io/app:" + tc.Tag
			host, repo, gotRef, dig, err := parseImageRef(ref)
			if (err == nil) != tc.Valid {
				t.Errorf("parseImageRef(%q) err=%v, want valid=%v", ref, err, tc.Valid)
				continue
			}
			if tc.Valid && (host != "gcr.io" || repo != "app" || gotRef != tc.Tag || dig != "") {
				t.Errorf("parseImageRef(%q) = (%q, %q, %q, %q), want (gcr.io, app, %q, \"\")",
					ref, host, repo, gotRef, dig, tc.Tag)
			}
		}
	})

	t.Run("image_refs", func(t *testing.T) {
		for _, tc := range g.ImageRefCases {
			host, repo, gotRef, dig, err := parseImageRef(tc.Ref)
			if (err == nil) != tc.Valid {
				t.Errorf("parseImageRef(%q) err=%v, want valid=%v", tc.Ref, err, tc.Valid)
				continue
			}
			if tc.Valid && (host != tc.Host || repo != tc.Repo || gotRef != tc.Reference || dig != tc.DigestHex) {
				t.Errorf("parseImageRef(%q) = (%q, %q, %q, %q), want (%q, %q, %q, %q)",
					tc.Ref, host, repo, gotRef, dig, tc.Host, tc.Repo, tc.Reference, tc.DigestHex)
			}
		}
	})

	t.Run("byte_ranges", func(t *testing.T) {
		for _, tc := range g.ByteRangeCases {
			start, end, canon, err := parseByteRange(tc.Range, tc.MaxLen)
			if (err == nil) != tc.Valid {
				t.Errorf("parseByteRange(%q, %d) = (%d, %d, %v), want valid=%v",
					tc.Range, tc.MaxLen, start, end, err, tc.Valid)
				continue
			}
			if tc.Valid {
				if start != tc.Start || end != tc.End {
					t.Errorf("parseByteRange(%q, %d) = (%d, %d), want (%d, %d)",
						tc.Range, tc.MaxLen, start, end, tc.Start, tc.End)
				}
				if wantCanon := fmt.Sprintf("bytes=%d-%d", start, end); canon != wantCanon {
					t.Errorf("parseByteRange(%q, %d) canonical = %q, want %q",
						tc.Range, tc.MaxLen, canon, wantCanon)
				}
			}
		}
	})
}

func runLeanImageCacheOracle(t *testing.T, bin string, queries []map[string]any) []json.RawMessage {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for i, q := range queries {
		if err := enc.Encode(q); err != nil {
			t.Fatalf("encoding query %d: %v", i, err)
		}
	}
	qPath := filepath.Join(t.TempDir(), "queries.ndjson")
	if err := os.WriteFile(qPath, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("writing %s: %v", qPath, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), leanOracleTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "imagecache", qPath)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("trace_check imagecache failed: %v\nstderr: %s", err, stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	if len(lines) != len(queries) {
		t.Fatalf("trace_check returned %d lines, want %d\nstdout: %s", len(lines), len(queries), stdout.String())
	}
	out := make([]json.RawMessage, len(lines))
	for i, l := range lines {
		out[i] = json.RawMessage(l)
	}
	return out
}

func genOCIRepo(rt *rapid.T, label string) string {
	nSegs := rapid.IntRange(1, 4).Draw(rt, label+"_nsegs")
	segs := make([]string, nSegs)
	for i := range segs {
		segs[i] = rapid.StringMatching(`[a-z0-9]{1,6}(([._]|__|-{1,3})[a-z0-9]{1,6}){0,2}`).Draw(rt, label+"_seg")
	}
	return strings.Join(segs, "/")
}

func genOCITag(rt *rapid.T, label string) string {
	return rapid.StringMatching(`[A-Za-z0-9_][A-Za-z0-9._-]{0,20}`).Draw(rt, label)
}

func genLowerHost(rt *rapid.T, label string) string {
	base := rapid.OneOf(
		rapid.Just("gcr.io"),
		rapid.Just("us.gcr.io"),
		rapid.Just("us-central1-docker.pkg.dev"),
		rapid.Just("registry.example.com"),
		rapid.Just("127.0.0.1"),
		rapid.StringMatching(`[a-z0-9]([a-z0-9-]{0,8}[a-z0-9])?\.[a-z]{2,4}`),
	).Draw(rt, label+"_base")
	if rapid.Bool().Draw(rt, label+"_has_port") {
		port := rapid.IntRange(1, 65535).Draw(rt, label+"_port")
		return base + ":" + strconv.Itoa(port)
	}
	return base
}

// TestRLLeanImageCacheOracleProperty generates scope-key, auth-tag, host,
// registry, OCI repo/tag/reference, and byte-range queries, checks Go-side
// invariants for each generated case, and compares every query against
// trace_check when ATE_LEAN_TRACE_CHECK_BIN is set.
func TestRLLeanImageCacheOracleProperty(t *testing.T) {
	type pending struct {
		query map[string]any
		check func(t *testing.T, raw json.RawMessage)
	}
	var batch []pending
	var iters int
	var nScopeEq, nAuthAnon, nGoogleTrue, nGoogleFalse int
	var nHostValid, nHostInvalid, nRepoValid, nRepoInvalid, nTagValid, nTagInvalid int
	var nRefValid, nRefInvalid, nRangeValid int

	rapid.Check(t, func(rt *rapid.T) {
		iters++
		h1 := genLowerHost(rt, "h1")
		h2 := rapid.OneOf(rapid.Just(h1), rapid.Custom(func(rt *rapid.T) string {
			return genLowerHost(rt, "h2_alt")
		})).Draw(rt, "h2")
		r1 := genOCIRepo(rt, "r1")
		r2 := rapid.OneOf(rapid.Just(r1), rapid.Custom(func(rt *rapid.T) string {
			return genOCIRepo(rt, "r2_alt")
		})).Draw(rt, "r2")
		d1 := rapid.StringMatching(`[0-9a-f]{64}`).Draw(rt, "d1")
		d2 := rapid.OneOf(rapid.Just(d1), rapid.StringMatching(`[0-9a-f]{64}`)).Draw(rt, "d2")

		s1 := leanScope{Host: h1, Repo: r1, Digest: d1}
		s2 := leanScope{Host: h2, Repo: r2, Digest: d2}
		goScopeEq := imageScopeKey(h1, r1, d1) == imageScopeKey(h2, r2, d2)
		if goScopeEq != (s1 == s2) {
			rt.Fatalf("imageScopeKey equality mismatch for %+v vs %+v: got %v", s1, s2, goScopeEq)
		}
		if goScopeEq {
			nScopeEq++
		}
		batch = append(batch, pending{
			query: map[string]any{"op": "scope_key_eq", "a": s1, "b": s2},
			check: func(t *testing.T, raw json.RawMessage) {
				var resp struct {
					Equal        bool `json:"equal"`
					EscapedEqual bool `json:"escaped_equal"`
				}
				if err := decodeStrictJSON(raw, &resp); err != nil {
					t.Fatalf("decode scope_key_eq: %v", err)
				}
				if resp.Equal != goScopeEq || resp.EscapedEqual != goScopeEq {
					t.Errorf("scope_key_eq(%+v, %+v): go=%v lean=%+v", s1, s2, goScopeEq, resp)
				}
			},
		})

		authGen := rapid.OneOf(
			rapid.Just(""),
			rapid.Just("anon"),
			rapid.Just(" "),
			rapid.StringMatching(`(Bearer|Basic) [A-Za-z0-9._+/=-]{1,24}`),
		)
		a1 := authGen.Draw(rt, "a1")
		a2 := rapid.OneOf(rapid.Just(a1), authGen).Draw(rt, "a2")
		ha1, ha2 := hashAuthHeader(a1), hashAuthHeader(a2)
		if err := checkAuthHash(a1, ha1); err != nil {
			rt.Fatal(err)
		}
		if err := checkAuthHash(a2, ha2); err != nil {
			rt.Fatal(err)
		}
		if (ha1 == ha2) != (a1 == a2) || (ha1 == "anon") != (a1 == "") || (ha2 == "anon") != (a2 == "") {
			rt.Fatalf("hashAuthHeader mismatch for (%q, %q) -> (%q, %q)", a1, a2, ha1, ha2)
		}
		if a1 == "" {
			nAuthAnon++
		}
		batch = append(batch, pending{
			query: map[string]any{"op": "auth_tag_eq", "a": a1, "b": a2},
			check: func(t *testing.T, raw json.RawMessage) {
				var resp struct {
					Equal bool `json:"equal"`
					AAnon bool `json:"a_anon"`
					BAnon bool `json:"b_anon"`
				}
				if err := decodeStrictJSON(raw, &resp); err != nil {
					t.Fatalf("decode auth_tag_eq: %v", err)
				}
				if resp.Equal != (ha1 == ha2) || resp.AAnon != (ha1 == "anon") || resp.BAnon != (ha2 == "anon") {
					t.Errorf("auth_tag_eq(%q, %q): go=(%v,%v,%v) lean=%+v",
						a1, a2, ha1 == ha2, ha1 == "anon", ha2 == "anon", resp)
				}
			},
		})

		var cand string
		var wantGoogle bool
		if rapid.IntRange(0, 7).Draw(rt, "google_kind") == 7 {
			cand = rapid.SampledFrom([]string{"", ":443", "bad host", "a\nb"}).Draw(rt, "google_bad")
			wantGoogle = false
		} else {
			pfx := rapid.SampledFrom([]string{"", "us.", "US.", "us-central1-docker.", "eu.", "not", ".", "user@", "https://"}).Draw(rt, "pfx")
			base := rapid.SampledFrom([]string{"gcr.io", "GCR.IO", "pkg.dev", "PKG.DEV", "gcr.io.example.com", "pkg.dev.example.com"}).Draw(rt, "base")
			sfx := rapid.SampledFrom([]string{"", ":1", ":443", ":8443", ":65535", ":0", ":65536", ":abc", ".", "/v2", "?a=1", "#x"}).Draw(rt, "sfx")
			cand = pfx + base + sfx
			subOK := pfx == "us." || pfx == "US." || pfx == "us-central1-docker." || pfx == "eu."
			sfxOK := sfx == "" || sfx == ":1" || sfx == ":443" || sfx == ":8443" || sfx == ":65535"
			isGCR := (base == "gcr.io" || base == "GCR.IO") && (pfx == "" || subOK)
			isPkg := (base == "pkg.dev" || base == "PKG.DEV") && subOK
			wantGoogle = sfxOK && (isGCR || isPkg)
		}
		goGoogle := isGoogleRegistry(cand)
		if goGoogle != wantGoogle {
			rt.Fatalf("isGoogleRegistry(%q) = %v, want %v", cand, goGoogle, wantGoogle)
		}
		if goGoogle {
			nGoogleTrue++
		} else {
			nGoogleFalse++
		}
		batch = append(batch, pending{
			query: map[string]any{"op": "is_google_registry", "host": cand},
			check: func(t *testing.T, raw json.RawMessage) {
				var resp struct {
					Valid bool `json:"valid"`
				}
				if err := decodeStrictJSON(raw, &resp); err != nil {
					t.Fatalf("decode is_google_registry: %v", err)
				}
				if resp.Valid != goGoogle {
					t.Errorf("is_google_registry(%q): go=%v lean=%v", cand, goGoogle, resp.Valid)
				}
			},
		})

		wantHostOK := rapid.Bool().Draw(rt, "host_valid")
		hostCand := h1
		if !wantHostOK {
			hostCand = rapid.SampledFrom([]string{
				"",
				":443",
				"bad host",
				"a\nb",
				"a\rb",
				"a|b",
				"a\\b",
				"user@" + h1,
				"https://" + h1,
				h1 + "/v2",
				h1 + "?x=1",
				h1 + "#x",
				"gcr.io:0",
				"gcr.io:65536",
				"gcr.io:abc",
			}).Draw(rt, "bad_host")
		}
		goHost, goHostErr := parseStrictUpstreamHost(hostCand)
		goHostOK := goHostErr == nil
		if goHostOK != wantHostOK || (goHostOK && goHost != hostCand) {
			rt.Fatalf("parseStrictUpstreamHost(%q) = (%q, %v), want valid=%v", hostCand, goHost, goHostErr, wantHostOK)
		}
		if goHostOK {
			nHostValid++
		} else {
			nHostInvalid++
		}
		batch = append(batch, pending{
			query: map[string]any{"op": "parse_host", "host": hostCand},
			check: func(t *testing.T, raw json.RawMessage) {
				var resp struct {
					Valid      bool   `json:"valid"`
					Normalized string `json:"normalized"`
				}
				if err := decodeStrictJSON(raw, &resp); err != nil {
					t.Fatalf("decode parse_host: %v", err)
				}
				if resp.Valid != goHostOK || (goHostOK && resp.Normalized != goHost) {
					t.Errorf("parse_host(%q): go=(%v,%q) lean=%+v", hostCand, goHostOK, goHost, resp)
				}
			},
		})

		wantRepoOK := rapid.Bool().Draw(rt, "repo_valid")
		repoCand := r1
		if !wantRepoOK {
			if rapid.Bool().Draw(rt, "bad_repo_ctrl") {
				repoCand = rapid.SampledFrom([]string{"a\rb", "a\nb", "a\tb", "a b", "a?b", "a#b", "a@b", "a\\b"}).Draw(rt, "bad_repo_char")
			} else {
				repoCand = rapid.SampledFrom([]string{"", ".", "..", r1 + "/./x", r1 + "/../x", r1 + "//x", "/" + r1, r1 + "/"}).Draw(rt, "bad_repo_seg")
			}
		}
		goRepo := isValidRepoPath(repoCand)
		if goRepo != wantRepoOK {
			rt.Fatalf("isValidRepoPath(%q) = %v, want %v", repoCand, goRepo, wantRepoOK)
		}
		if goRepo {
			nRepoValid++
		} else {
			nRepoInvalid++
		}
		batch = append(batch, pending{
			query: map[string]any{"op": "is_valid_repo", "repo": repoCand},
			check: func(t *testing.T, raw json.RawMessage) {
				var resp struct {
					Valid bool `json:"valid"`
				}
				if err := decodeStrictJSON(raw, &resp); err != nil {
					t.Fatalf("decode is_valid_repo: %v", err)
				}
				if resp.Valid != goRepo {
					t.Errorf("is_valid_repo(%q): go=%v lean=%v", repoCand, goRepo, resp.Valid)
				}
			},
		})

		tag := genOCITag(rt, "tag")
		wantTagOK := rapid.Bool().Draw(rt, "tag_valid")
		tagCand := tag
		if !wantTagOK {
			if rapid.Bool().Draw(rt, "bad_tag_ws") {
				tagCand = rapid.SampledFrom([]string{"", "a\rb", "a\nb", "a\tb", "a b"}).Draw(rt, "bad_tag_ws_val")
			} else {
				tagCand = rapid.SampledFrom([]string{"a/b", "a?b", "a#b", "a@b", "a\\b"}).Draw(rt, "bad_tag_sym_val")
			}
		}
		tH, tR, tRef, tDig, tErr := parseImageRef("gcr.io/app:" + tagCand)
		goTagOK := tErr == nil
		if goTagOK != wantTagOK || (goTagOK && (tH != "gcr.io" || tR != "app" || tRef != tagCand || tDig != "")) {
			rt.Fatalf("parseImageRef tag %q = (%q, %q, %q, %q, %v), want valid=%v", tagCand, tH, tR, tRef, tDig, tErr, wantTagOK)
		}
		if goTagOK {
			nTagValid++
		} else {
			nTagInvalid++
		}
		batch = append(batch, pending{
			query: map[string]any{"op": "is_valid_tag", "tag": tagCand},
			check: func(t *testing.T, raw json.RawMessage) {
				var resp struct {
					Valid bool `json:"valid"`
				}
				if err := decodeStrictJSON(raw, &resp); err != nil {
					t.Fatalf("decode is_valid_tag: %v", err)
				}
				if resp.Valid != goTagOK {
					t.Errorf("is_valid_tag(%q): go=%v lean=%v", tagCand, goTagOK, resp.Valid)
				}
			},
		})

		wantRefOK := rapid.Bool().Draw(rt, "ref_valid")
		var ref, wantH, wantR, wantRef, wantDig string
		if wantRefOK {
			wantH, wantR = h1, r1
			switch rapid.IntRange(0, 3).Draw(rt, "ref_kind") {
			case 0:
				ref = h1 + "/" + r1
				wantRef = "latest"
			case 1:
				ref = h1 + "/" + r1 + ":" + tag
				wantRef = tag
			case 2:
				ref = h1 + "/" + r1 + "@sha256:" + d1
				wantRef = "sha256:" + d1
				wantDig = d1
			default:
				ref = h1 + "/" + r1 + ":" + tag + "@sha256:" + d1
				wantRef = "sha256:" + d1
				wantDig = d1
			}
		} else {
			switch rapid.IntRange(0, 2).Draw(rt, "bad_ref_kind") {
			case 0:
				ref = rapid.SampledFrom([]string{
					h1 + "/" + r1 + "/../x@sha256:" + d1,
					h1 + "/" + r1 + "/./x@sha256:" + d1,
					h1 + "/@sha256:" + d1,
					h1 + "/" + r1 + "/../x:v1",
					h1 + "/" + r1 + "//x:v1",
				}).Draw(rt, "bad_ref_repo")
			case 1:
				ref = rapid.SampledFrom([]string{
					h1 + "/" + r1 + "@sha256:" + d1[:63],
					h1 + "/" + r1 + "@sha256:" + d1 + "a",
					h1 + "/" + r1 + "@sha256:" + d1[:63] + "g",
					h1 + "/" + r1 + "@sha256:bad",
					h1 + "/" + r1 + "@sha512:" + d1,
				}).Draw(rt, "bad_ref_digest")
			default:
				ref = rapid.SampledFrom([]string{
					"",
					"noslash",
					":443/" + r1 + ":v1",
					h1 + "/",
					h1 + "/" + r1 + ":",
					h1 + "/" + r1 + ":a\rb",
					h1 + "/" + r1 + ":a/b",
					"user@" + h1 + "/" + r1 + ":v1",
				}).Draw(rt, "bad_ref_struct")
			}
		}
		goH, goR, goRef, goDig, goErr := parseImageRef(ref)
		goRefOK := goErr == nil
		if goRefOK != wantRefOK ||
			(goRefOK && (goH != wantH || goR != wantR || goRef != wantRef || goDig != wantDig)) {
			rt.Fatalf("parseImageRef(%q) = (%q, %q, %q, %q, %v), want valid=%v (%q, %q, %q, %q)",
				ref, goH, goR, goRef, goDig, goErr, wantRefOK, wantH, wantR, wantRef, wantDig)
		}
		if goRefOK {
			nRefValid++
		} else {
			nRefInvalid++
		}
		batch = append(batch, pending{
			query: map[string]any{"op": "parse_image_ref", "ref": ref},
			check: func(t *testing.T, raw json.RawMessage) {
				var resp struct {
					Valid     bool   `json:"valid"`
					Host      string `json:"host"`
					Repo      string `json:"repo"`
					Reference string `json:"reference"`
					DigestHex string `json:"digest_hex"`
				}
				if err := decodeStrictJSON(raw, &resp); err != nil {
					t.Fatalf("decode parse_image_ref: %v", err)
				}
				if resp.Valid != goRefOK ||
					(goRefOK && (resp.Host != goH || resp.Repo != goR || resp.Reference != goRef || resp.DigestHex != goDig)) {
					t.Errorf("parse_image_ref(%q): go=(%v,%q,%q,%q,%q) lean=%+v",
						ref, goRefOK, goH, goR, goRef, goDig, resp)
				}
			},
		})

		start := rapid.Uint64Range(0, 1000).Draw(rt, "rng_start")
		maxLen := rapid.Uint64Range(0, 500).Draw(rt, "rng_max")
		var end uint64
		switch rapid.IntRange(0, 5).Draw(rt, "rng_kind") {
		case 0:
			end = rapid.Uint64Range(0, 1000).Draw(rt, "rng_end")
		case 1:
			if maxLen > 0 {
				end = start + maxLen - 1
			} else {
				end = start
			}
		case 2:
			end = start + maxLen
		case 3:
			start = 0
			end = math.MaxUint64
			maxLen = rapid.SampledFrom([]uint64{1, 100, math.MaxUint64}).Draw(rt, "rng_max_full")
		case 4:
			start = math.MaxUint64 - rapid.Uint64Range(0, 2).Draw(rt, "rng_hi_off")
			end = math.MaxUint64
			maxLen = rapid.Uint64Range(0, 3).Draw(rt, "rng_hi_max")
		default:
			end = start + rapid.Uint64Range(0, maxLen).Draw(rt, "rng_span")
		}
		rng := "bytes=" + strconv.FormatUint(start, 10) + "-" + strconv.FormatUint(end, 10)
		isBadRng := false
		if rapid.IntRange(0, 5).Draw(rt, "rng_bad") == 5 {
			isBadRng = true
			rng = rapid.SampledFrom([]string{"", "bytes=0-", "bytes=-1", "bytes=0-1,2-3", "items=0-1", "bytes=a-b"}).Draw(rt, "rng_bad_val")
		}
		wantRngOK := !isBadRng && start <= end && maxLen > 0 && end-start < maxLen
		goS, goE, goCanon, goRngErr := parseByteRange(rng, maxLen)
		goRngOK := goRngErr == nil
		if goRngOK != wantRngOK {
			rt.Fatalf("parseByteRange(%q, %d) = (%d, %d, %q, %v), want valid=%v",
				rng, maxLen, goS, goE, goCanon, goRngErr, wantRngOK)
		}
		if goRngOK {
			wantCanon := fmt.Sprintf("bytes=%d-%d", goS, goE)
			if goS != start || goE != end || goCanon != wantCanon {
				rt.Fatalf("parseByteRange(%q, %d) = (%d, %d, %q), want (%d, %d, %q)",
					rng, maxLen, goS, goE, goCanon, start, end, wantCanon)
			}
			nRangeValid++
		}
		batch = append(batch, pending{
			query: map[string]any{"op": "parse_byte_range", "range": rng, "max_len": maxLen},
			check: func(t *testing.T, raw json.RawMessage) {
				var resp struct {
					Valid bool   `json:"valid"`
					Start uint64 `json:"start"`
					End   uint64 `json:"end"`
				}
				if err := decodeStrictJSON(raw, &resp); err != nil {
					t.Fatalf("decode parse_byte_range: %v", err)
				}
				if resp.Valid != goRngOK || (goRngOK && (resp.Start != goS || resp.End != goE)) {
					t.Errorf("parse_byte_range(%q, %d): go=(%v,%d,%d) lean=%+v",
						rng, maxLen, goRngOK, goS, goE, resp)
				}
			},
		})
	})

	t.Logf("reach: iters=%d queries=%d scopeEq=%d authAnon=%d google=%d/%d host=%d/%d repo=%d/%d tag=%d/%d ref=%d/%d rangeValid=%d",
		iters, len(batch), nScopeEq, nAuthAnon,
		nGoogleTrue, nGoogleFalse, nHostValid, nHostInvalid,
		nRepoValid, nRepoInvalid, nTagValid, nTagInvalid,
		nRefValid, nRefInvalid, nRangeValid)

	if iters > 0 && len(batch) == 0 {
		t.Fatalf("rapid ran %d checks but produced 0 oracle queries", iters)
	}

	bin := os.Getenv("ATE_LEAN_TRACE_CHECK_BIN")
	if bin == "" {
		// Log instead of t.Skip or t.Fatal: Go-side checks already ran and
		// must pass in workflows without Lean installed. verify_formal.sh sets
		// ATE_LEAN_TRACE_CHECK_BIN and fails closed when it is missing.
		t.Log("ATE_LEAN_TRACE_CHECK_BIN unset; skipping live trace_check oracle comparison")
		return
	}
	info, err := os.Stat(bin)
	if err != nil {
		t.Fatalf("ATE_LEAN_TRACE_CHECK_BIN=%q cannot be stat'd: %v", bin, err)
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		t.Fatalf("ATE_LEAN_TRACE_CHECK_BIN=%q is not an executable file (mode %v)", bin, info.Mode())
	}
	if iters == 0 {
		t.Logf("rapid ran 0 checks; skipping empty oracle batch")
		return
	}
	queries := make([]map[string]any, len(batch))
	for i, p := range batch {
		queries[i] = p.query
	}
	resps := runLeanImageCacheOracle(t, bin, queries)
	for i, p := range batch {
		p.check(t, resps[i])
	}
}
