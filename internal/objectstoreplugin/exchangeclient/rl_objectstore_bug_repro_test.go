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

// FORK-ONLY(substrate-rl): regression repro for idle HTTP connections left open
// by Source.Close.

package exchangeclient

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type rlTrackingConn struct {
	net.Conn
	closed atomic.Bool
}

func (c *rlTrackingConn) Close() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

// TestRLBugRepro_SourceCloseLeavesTransportPoolIdleConnsOpen checks that
// closing a Source also closes idle connections held by its shared
// transportPool.
func TestRLBugRepro_SourceCloseLeavesTransportPoolIdleConnsOpen(t *testing.T) {
	t.Setenv("STORAGE_EMULATOR_HOST", "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("GCE_METADATA_HOST", "127.0.0.1:1")

	synctest.Test(t, func(t *testing.T) {
		var (
			mu      sync.Mutex
			clients []*rlTrackingConn
			servers []net.Conn
		)
		defer func() {
			mu.Lock()
			cs := append([]*rlTrackingConn(nil), clients...)
			ss := append([]net.Conn(nil), servers...)
			mu.Unlock()
			for _, c := range cs {
				_ = c.Close()
			}
			for _, s := range ss {
				_ = s.Close()
			}
		}()

		base := &http.Transport{
			IdleConnTimeout: 0,
			DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
				cc, sc := net.Pipe()
				tc := &rlTrackingConn{Conn: cc}
				mu.Lock()
				clients = append(clients, tc)
				servers = append(servers, sc)
				mu.Unlock()
				go func() {
					br := bufio.NewReader(sc)
					for {
						req, err := http.ReadRequest(br)
						if err != nil {
							return
						}
						_, _ = io.Copy(io.Discard, req.Body)
						_ = req.Body.Close()
						const resp = "HTTP/1.1 200 OK\r\nContent-Type: application/octet-stream\r\nContent-Length: 2\r\n\r\nok"
						if _, err := io.WriteString(sc, resp); err != nil {
							return
						}
					}
				}()
				return tc, nil
			},
		}

		now := time.Now()
		src := newPoolSource(&fakeExchange{token: "tok-1", expiry: now.Add(time.Hour)}, base)
		src.now = func() time.Time { return now }

		client, err := src.Client(t.Context(), "jwt-1", false)
		if err != nil {
			t.Fatalf("Client: %v", err)
		}
		rc, err := client.GetObject(t.Context(), "bucket", "actor-1/manifest.json")
		if err != nil {
			t.Fatalf("GetObject: %v", err)
		}
		if _, err := io.ReadAll(rc); err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		if err := rc.Close(); err != nil {
			t.Fatalf("Close body: %v", err)
		}

		// Let the transport return the connection to its idle pool.
		synctest.Wait()

		mu.Lock()
		opened := append([]*rlTrackingConn(nil), clients...)
		mu.Unlock()
		if len(opened) == 0 {
			t.Fatal("expected at least one pooled connection to be dialed")
		}
		idleBefore := 0
		for _, c := range opened {
			if !c.closed.Load() {
				idleBefore++
			}
		}
		if idleBefore == 0 {
			t.Fatal("expected at least one pooled connection to remain idle before Source.Close")
		}

		if err := src.Close(); err != nil {
			t.Fatalf("Source.Close: %v", err)
		}
		synctest.Wait()

		unclosed := 0
		for _, c := range opened {
			if !c.closed.Load() {
				unclosed++
			}
		}
		if unclosed > 0 {
			t.Fatalf("Source.Close left %d of %d idle transportPool connection(s) open", unclosed, len(opened))
		}
	})
}
