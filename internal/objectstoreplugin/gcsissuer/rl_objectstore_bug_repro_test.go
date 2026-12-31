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

//go:build bug_repro

// FORK-ONLY(substrate-rl): regression repro for int64 duration overflow when
// computing STS token expiry from expires_in.

package gcsissuer

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

type rlStaticRoundTripper struct {
	body string
}

func (rt rlStaticRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(rt.body)),
	}, nil
}

// TestRLBugRepro_PostSTSExpiresInOverflowReturnsPastExpiry checks that an STS
// expires_in larger than math.MaxInt64/int64(time.Second) is either rejected
// with an error or capped at the source token's expiry instead of wrapping
// negative into the past.
func TestRLBugRepro_PostSTSExpiresInOverflowReturnsPastExpiry(t *testing.T) {
	now := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	src := &oauth2.Token{AccessToken: "src-tok", Expiry: now.Add(time.Hour)}
	rt := &rlStaticRoundTripper{body: `{"access_token":"downscoped-tok","expires_in":60}`}

	iss, err := New(
		t.Context(),
		"",
		WithTokenSource(oauth2.StaticTokenSource(src)),
		WithHTTPClient(&http.Client{Transport: rt}),
		WithClock(func() time.Time { return now }),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, _, err := iss.postSTS(t.Context(), src, accessTokenType, ""); err != nil {
		t.Fatalf("baseline postSTS(expires_in=60): %v", err)
	}

	overflowSec := math.MaxInt64/int64(time.Second) + 1
	rt.body = fmt.Sprintf(`{"access_token":"downscoped-tok","expires_in":%d}`, overflowSec)
	_, expiry, err := iss.postSTS(t.Context(), src, accessTokenType, "")
	if err != nil {
		// Rejecting an overflowing expires_in also satisfies the contract.
		t.Logf("postSTS rejected overflowing expires_in=%d: %v", overflowSec, err)
		return
	}
	if !expiry.Equal(src.Expiry) {
		t.Fatalf("postSTS(expires_in=%d) expiry = %s, want %s (capped at source expiry)", overflowSec, expiry.UTC().Format(time.RFC3339), src.Expiry.UTC().Format(time.RFC3339))
	}
}
