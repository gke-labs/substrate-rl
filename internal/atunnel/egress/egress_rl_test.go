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

// FORK-ONLY(substrate-rl): tests for egress TCP idle waiting during shutdown.

package egress

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func TestWaitIdleNilAndUnknown(t *testing.T) {
	var nilProxy *Proxy
	rem, release := nilProxy.WaitIdle(context.Background(), testActorUID)
	if rem != 0 {
		t.Fatalf("nil proxy remaining = %d, want 0", rem)
	}
	release()

	p, err := New(func(net.Conn) (string, error) { return "192.0.2.10:443", nil })
	if err != nil {
		t.Fatal(err)
	}
	rem, release = p.WaitIdle(context.Background(), "missing")
	if rem != 0 {
		t.Fatalf("unknown actor remaining = %d, want 0", rem)
	}
	release()
}

func TestWaitIdleWaitsForOpenConnAndBlocksUntilRelease(t *testing.T) {
	p, err := New(func(net.Conn) (string, error) { return "192.0.2.10:443", nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Deactivate(context.Background(), testActorUID) })

	dialStarted := make(chan struct{})
	firstPeer := make(chan net.Conn, 1)
	var dialCount atomic.Int32
	if err := p.Activate(testActorUID, tunnelDialerFunc(func(context.Context, string) (net.Conn, error) {
		n := dialCount.Add(1)
		a, b := net.Pipe()
		if n == 1 {
			firstPeer <- b
			close(dialStarted)
		} else {
			_ = b.Close()
		}
		return a, nil
	}), fakeActorCertificateSource{}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	serve, err := p.Bind(testActorUID)
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	go func() { _ = serve(context.Background(), lis) }()

	// Open one active connection.
	c1, err := net.Dial("tcp", lis.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	<-dialStarted

	type waitResult struct {
		rem     int
		release func()
	}
	waitDone := make(chan waitResult, 1)
	go func() {
		rem, release := p.WaitIdle(context.Background(), testActorUID)
		waitDone <- waitResult{rem: rem, release: release}
	}()

	select {
	case r := <-waitDone:
		t.Fatalf("WaitIdle returned early with remaining=%d while connection was open", r.rem)
	case <-time.After(30 * time.Millisecond):
	}

	// Closing both sides (net.Pipe has no CloseWrite) unblocks WaitIdle with remaining=0 and activates drain.
	_ = c1.Close()
	_ = (<-firstPeer).Close()
	res := <-waitDone
	if res.rem != 0 {
		t.Fatalf("WaitIdle remaining = %d, want 0", res.rem)
	}

	// A new connection while draining is closed immediately without dialing upstream.
	c2, err := net.Dial("tcp", lis.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	_ = c2.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 1)
	if _, err := c2.Read(buf); err == nil {
		t.Fatalf("expected connection while draining to be closed")
	}
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("dialCount while draining = %d, want 1", got)
	}

	// Releasing drain allows new dials again.
	res.release()
	c3, err := net.Dial("tcp", lis.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c3.Close()
	deadline := time.Now().Add(time.Second)
	for dialCount.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := dialCount.Load(); got < 2 {
		t.Fatalf("dialCount after release = %d, want >= 2", got)
	}
}

func TestWaitIdleTimeoutAndDeactivate(t *testing.T) {
	p, err := New(func(net.Conn) (string, error) { return "192.0.2.10:443", nil })
	if err != nil {
		t.Fatal(err)
	}
	dialBlocked := make(chan struct{})
	if err := p.Activate(testActorUID, tunnelDialerFunc(func(ctx context.Context, _ string) (net.Conn, error) {
		close(dialBlocked)
		<-ctx.Done()
		return nil, ctx.Err()
	}), fakeActorCertificateSource{}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	serve, err := p.Bind(testActorUID)
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	go func() { _ = serve(context.Background(), lis) }()

	c, err := net.Dial("tcp", lis.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	<-dialBlocked

	shortCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	rem, release := p.WaitIdle(shortCtx, testActorUID)
	if rem != 1 {
		t.Fatalf("timed-out WaitIdle remaining = %d, want 1", rem)
	}
	release()

	// Deactivate unblocks a subsequent WaitIdle with remaining=0.
	unblocked := make(chan int, 1)
	go func() {
		r, _ := p.WaitIdle(context.Background(), testActorUID)
		unblocked <- r
	}()
	time.Sleep(15 * time.Millisecond)
	if err := p.Deactivate(context.Background(), testActorUID); err != nil {
		t.Fatalf("Deactivate: %v", err)
	}
	select {
	case r := <-unblocked:
		if r != 0 {
			t.Fatalf("WaitIdle after Deactivate remaining = %d, want 0", r)
		}
	case <-time.After(time.Second):
		t.Fatal("WaitIdle did not unblock after Deactivate")
	}
}
