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
	"container/list"
	"sync"
	"time"
)

type ttlCacheEntry struct {
	key string
	exp time.Time
}

// ttlSetCache is a concurrency-safe, O(1) bounded TTL set backed by a map and
// doubly-linked list. Because callers use a fixed TTL per cache instance and
// the clock is read under the write lock, the list stays ordered from newest
// (front) to oldest (back), allowing O(1) amortized expiry and LRU eviction.
type ttlSetCache struct {
	mu         sync.RWMutex
	maxEntries int
	entries    map[string]*list.Element
	order      *list.List
	now        func() time.Time
}

func newTTLSetCache(maxEntries int) *ttlSetCache {
	return newTTLSetCacheWithClock(maxEntries, time.Now)
}

func newTTLSetCacheWithClock(maxEntries int, now func() time.Time) *ttlSetCache {
	if now == nil {
		now = time.Now
	}
	return &ttlSetCache{
		maxEntries: maxEntries,
		entries:    make(map[string]*list.Element),
		order:      list.New(),
		now:        now,
	}
}

func (c *ttlSetCache) nowTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *ttlSetCache) Has(key string) bool {
	if c == nil {
		return false
	}
	c.mu.RLock()
	el, ok := c.entries[key]
	var exp time.Time
	if ok {
		exp = el.Value.(*ttlCacheEntry).exp
	}
	now := c.nowTime()
	c.mu.RUnlock()
	return ok && now.Before(exp)
}

func (c *ttlSetCache) Add(key string, ttl time.Duration) {
	if c == nil || ttl <= 0 || c.maxEntries <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.nowTime()
	exp := now.Add(ttl)
	if el, ok := c.entries[key]; ok {
		el.Value.(*ttlCacheEntry).exp = exp
		c.order.MoveToFront(el)
		return
	}
	// Evict expired entries from the oldest tail in O(1) amortized.
	for back := c.order.Back(); back != nil; {
		prev := back.Prev()
		ent := back.Value.(*ttlCacheEntry)
		if now.Before(ent.exp) {
			break
		}
		delete(c.entries, ent.key)
		c.order.Remove(back)
		back = prev
	}
	// Hard-cap active entries at maxEntries via LRU eviction.
	for len(c.entries) >= c.maxEntries {
		back := c.order.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*ttlCacheEntry)
		delete(c.entries, ent.key)
		c.order.Remove(back)
	}
	el := c.order.PushFront(&ttlCacheEntry{key: key, exp: exp})
	c.entries[key] = el
}

func (c *ttlSetCache) Delete(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if el, ok := c.entries[key]; ok {
		delete(c.entries, key)
		c.order.Remove(el)
	}
	c.mu.Unlock()
}

func (c *ttlSetCache) Len() (int, int) {
	if c == nil {
		return 0, 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.entries), c.order.Len()
}
