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

// FORK-ONLY(substrate-rl): egress TCP idle waiting for graceful worker shutdown.

package egress

import (
	"context"
	"sync"
)

func (e *Proxy) connDone(active *activation) {
	e.mu.Lock()
	active.openConns--
	if active.openConns == 0 && active.idleCh != nil {
		close(active.idleCh)
		active.idleCh = nil
	}
	e.mu.Unlock()
}

func (e *Proxy) releaseDrainFunc(active *activation) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			e.mu.Lock()
			active.draining = false
			e.mu.Unlock()
		})
	}
}

// WaitIdle waits until actorUID has no dialing or established egress TCP
// connections, its egress activation is deactivated, or ctx expires.
//
// Once idle or timed out on a live activation, it marks the activation draining
// so new egress dials are rejected while a shutdown suspend is in flight. The
// caller should invoke release if the suspend fails and falls back to SIGTERM.
func (e *Proxy) WaitIdle(ctx context.Context, actorUID string) (int, func()) {
	noop := func() {}
	if e == nil {
		return 0, noop
	}
	for {
		e.mu.Lock()
		active := e.active[actorUID]
		if active == nil || active.ctx.Err() != nil {
			e.mu.Unlock()
			return 0, noop
		}
		if active.openConns == 0 {
			active.draining = true
			e.mu.Unlock()
			return 0, e.releaseDrainFunc(active)
		}
		ch := active.idleCh
		if ch == nil {
			ch = make(chan struct{})
			active.idleCh = ch
		}
		actCtx := active.ctx
		e.mu.Unlock()

		select {
		case <-ch:
		case <-actCtx.Done():
			return 0, noop
		case <-ctx.Done():
			e.mu.Lock()
			if active.ctx.Err() != nil {
				e.mu.Unlock()
				return 0, noop
			}
			remaining := active.openConns
			active.draining = true
			e.mu.Unlock()
			return remaining, e.releaseDrainFunc(active)
		}
	}
}
