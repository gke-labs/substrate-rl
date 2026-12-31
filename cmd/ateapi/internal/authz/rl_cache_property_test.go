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

// FORK-ONLY(substrate-rl): property-based, differential, and leak tests for authz caching.

package authz

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"github.com/openfga/openfga/pkg/storage"
	"github.com/openfga/openfga/pkg/storage/cache/keys"
	"github.com/openfga/openfga/pkg/storage/storagewrappers"
	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/internal/apierror"
	"go.ate.dev/substrate/internal/principal"
	"go.ate.dev/substrate/internal/synctestrapid"
	"go.uber.org/goleak"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"pgregory.net/rapid"
)

func rlMakeCacheKey(name string) keys.Key {
	b := keys.GetBuilder()
	defer b.Close()
	b.EncodeString(name)
	return b.Key()
}

func rlSpecialString(rt *rapid.T, label string) string {
	alphabet := []string{"a", "b", ":", "/", "#", " ", "*", "%", "%3A", "%2F", "%25", "\x00", "\n", "_", "user:"}
	n := rapid.IntRange(0, 5).Draw(rt, label+"_len")
	var sb strings.Builder
	for range n {
		sb.WriteString(rapid.SampledFrom(alphabet).Draw(rt, label+"_tok"))
	}
	return sb.String()
}

func rlMutateEscape(rt *rapid.T, s, label string) string {
	pairs := [][2]string{
		{":", "%3A"}, {"/", "%2F"}, {"#", "%23"},
		{" ", "%20"}, {"*", "%2A"}, {"%", "%25"},
	}
	p := rapid.SampledFrom(pairs).Draw(rt, label+"_pair")
	if strings.Contains(s, p[0]) {
		return strings.Replace(s, p[0], p[1], 1)
	}
	if strings.Contains(s, p[1]) {
		return strings.Replace(s, p[1], p[0], 1)
	}
	return s + p[1]
}

func TestRLAuthzEncoding_Injective(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		a := rlSpecialString(rt, "a")
		var b string
		if rapid.Bool().Draw(rt, "nearB") {
			b = rlMutateEscape(rt, a, "b")
		} else {
			b = rlSpecialString(rt, "b")
		}
		if (a == b) != (formatUser(a) == formatUser(b)) {
			rt.Fatalf("formatUser collision: %q and %q -> %q and %q", a, b, formatUser(a), formatUser(b))
		}
		if (a == b) != (AtespaceObject(a) == AtespaceObject(b)) {
			rt.Fatalf("AtespaceObject collision: %q and %q", a, b)
		}

		// Exact round-trip decoding proves injectivity across all inputs.
		encUser, ok := strings.CutPrefix(formatUser(a), "user:")
		if !ok {
			rt.Fatalf("formatUser(%q) = %q, missing user: prefix", a, formatUser(a))
		}
		if dec, err := url.PathUnescape(encUser); err != nil || dec != a {
			rt.Fatalf("formatUser(%q) = %q decoded to (%q, %v)", a, formatUser(a), dec, err)
		}
		encNS, ok := strings.CutPrefix(AtespaceObject(a), "atespace:")
		if !ok || strings.Contains(encNS, "/") {
			rt.Fatalf("AtespaceObject(%q) = %q, invalid encoding", a, AtespaceObject(a))
		}
		if dec, err := url.PathUnescape(encNS); err != nil || dec != a {
			rt.Fatalf("AtespaceObject(%q) = %q decoded to (%q, %v)", a, AtespaceObject(a), dec, err)
		}

		ns1 := rlSpecialString(rt, "ns1")
		n1 := rlSpecialString(rt, "n1")
		var ns2, n2 string
		if rapid.Bool().Draw(rt, "resplit") {
			mid := rlSpecialString(rt, "mid")
			ns2, n2 = ns1, mid+"/"+n1
			ns1 = ns1 + "/" + mid
		} else {
			ns2 = rlSpecialString(rt, "ns2")
			n2 = rlSpecialString(rt, "n2")
		}
		if (ns1 == ns2 && n1 == n2) != (ActorObject(ns1, n1) == ActorObject(ns2, n2)) {
			rt.Fatalf("ActorObject collision: (%q,%q) and (%q,%q) -> %q", ns1, n1, ns2, n2, ActorObject(ns1, n1))
		}
		encActor, ok := strings.CutPrefix(ActorObject(ns1, n1), "actor:")
		if !ok {
			rt.Fatalf("ActorObject(%q,%q) missing actor: prefix", ns1, n1)
		}
		parts := strings.Split(encActor, "/")
		if len(parts) != 2 {
			rt.Fatalf("ActorObject(%q,%q) = %q, want exactly 2 slash-separated parts", ns1, n1, ActorObject(ns1, n1))
		}
		decNS, errNS := url.PathUnescape(parts[0])
		decN, errN := url.PathUnescape(parts[1])
		if errNS != nil || errN != nil || decNS != ns1 || decN != n1 {
			rt.Fatalf("ActorObject(%q,%q) decoded to (%q/%v, %q/%v)", ns1, n1, decNS, errNS, decN, errN)
		}

		// Contextual parent of an ActorObject must round-trip to AtespaceObject(ns1).
		tuples := contextualTuples(ActorObject(ns1, n1))
		if len(tuples) != 2 || tuples[0].GetUser() != AtespaceObject(ns1) {
			rt.Fatalf("contextualTuples(ActorObject(%q,%q)) = %v, want parent %q", ns1, n1, tuples, AtespaceObject(ns1))
		}
	})
}

func TestRLAuthzCache_CheckCacheEntriesAndStop(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	var reach struct {
		runs        int
		staleV1     int
		staleV2     int
		equalTS     int
		strippedTS  int
		freshHit    int
		hitV1       int
		hitV2       int
		otherType   int
		nilPtr      int
		negTTL      int
		zeroTTL     int
		expired     int
		exactExp    int
		concurrent  int
		invalidated int
	}

	synctestrapid.Check(t, func(bt *testing.T, rt *rapid.T) {
		reach.runs++
		limit := rapid.Int64Range(1, 16).Draw(rt, "limit")
		c, err := newCheckCache(limit, time.Second)
		if err != nil {
			rt.Fatalf("newCheckCache(%d) failed: %v", limit, err)
		}
		bt.Cleanup(func() {
			c.Stop()
			c.Stop() // idempotent
			synctest.Wait()
		})

		keyNames := []string{"k0", "k1", "k2", "k3", "k4", "k5"}
		type meta struct {
			val       any
			gen       uint64
			noExpiry  bool
			expiresAt time.Time
		}
		// Track the latest entry that may still be live per key. Eviction may
		// drop an entry early, so misses are allowed; stale hits are forbidden.
		allowed := make(map[string]meta)
		var lastInv *time.Time
		var curGen uint64

		steps := rapid.IntRange(1, 30).Draw(rt, "steps")
		for step := range steps {
			op := rapid.SampledFrom([]string{"set", "set", "get", "get", "delete", "invalidate", "sleep", "race"}).Draw(rt, "op")
			switch op {
			case "set":
				kn := rapid.SampledFrom(keyNames).Draw(rt, "key")
				k := rlMakeCacheKey(kn)
				now := time.Now()
				offset := rapid.SampledFrom([]time.Duration{
					-time.Second, -time.Nanosecond, 0, time.Nanosecond, time.Millisecond,
				}).Draw(rt, "tsOffset")
				ts := now.Add(offset)
				if lastInv != nil && rapid.IntRange(0, 2).Draw(rt, "anchorInv") == 0 {
					ts = lastInv.Add(offset)
				}
				if rapid.Bool().Draw(rt, "stripMono") {
					ts = ts.Round(0)
					reach.strippedTS++
				}
				ttl := rapid.SampledFrom([]time.Duration{
					-time.Millisecond, 0, time.Millisecond, 50 * time.Millisecond, 5 * time.Second,
				}).Draw(rt, "ttl")
				kind := rapid.IntRange(0, 5).Draw(rt, "kind")
				var val any
				isIter := false
				switch kind {
				case 0:
					val = &storage.TupleIteratorCacheEntry{LastModified: ts}
					isIter = true
				case 1:
					val = &storagewrappers.V2IteratorCacheEntry{LastModified: ts}
					isIter = true
				case 2:
					val = (*storage.TupleIteratorCacheEntry)(nil)
					reach.nilPtr++
				case 3:
					val = (*storagewrappers.V2IteratorCacheEntry)(nil)
					reach.nilPtr++
				case 4:
					val = fmt.Sprintf("opaque-%d", step)
					reach.otherType++
				case 5:
					val = step
					reach.otherType++
				}

				stale := isIter && lastInv != nil && !ts.After(*lastInv)
				if stale && ttl > 0 {
					if kind == 0 {
						reach.staleV1++
					} else {
						reach.staleV2++
					}
					if ts.Equal(*lastInv) {
						reach.equalTS++
					}
				}
				if ttl < 0 {
					reach.negTTL++
				} else if ttl == 0 {
					reach.zeroTTL++
				}

				prev, hadPrev := allowed[kn]
				c.Set(k, val, ttl)
				if stale {
					if got := c.Get(k); got == val {
						rt.Fatalf("Set(%q) stored stale iterator entry %#v (lastInv=%v)", kn, val, *lastInv)
					}
				} else if ttl < 0 {
					if !(hadPrev && prev.val == val) {
						if got := c.Get(k); got == val {
							rt.Fatalf("Set(%q) stored entry with negative ttl %v: %#v", kn, ttl, val)
						}
					}
				} else {
					// In theine-go, ttl == 0 means no expiration (cleared by Delete/Invalidate).
					allowed[kn] = meta{val: val, gen: curGen, noExpiry: ttl == 0, expiresAt: now.Add(ttl)}
					if isIter && ttl > 0 && !ts.Before(now) && limit >= int64(len(keyNames)) {
						if got := c.Get(k); got != val {
							rt.Fatalf("Set(%q) dropped fresh iterator entry %#v on non-full cache (limit=%d, got=%#v)", kn, val, limit, got)
						}
					}
				}

			case "get":
				kn := rapid.SampledFrom(keyNames).Draw(rt, "key")
				got := c.Get(rlMakeCacheKey(kn))
				if got == nil {
					continue
				}
				m, ok := allowed[kn]
				now := time.Now()
				if !ok || m.gen != curGen || (!m.noExpiry && !now.Before(m.expiresAt)) {
					rt.Fatalf("Get(%q) returned stale value %#v (ok=%v gen=%d/%d now=%v exp=%v)",
						kn, got, ok, m.gen, curGen, now, m.expiresAt)
				}
				if got != m.val {
					rt.Fatalf("Get(%q) = %#v, want %#v", kn, got, m.val)
				}
				if lastInv != nil {
					switch e := got.(type) {
					case *storage.TupleIteratorCacheEntry:
						if e != nil && !e.LastModified.After(*lastInv) {
							rt.Fatalf("Get(%q) returned V1 entry with LastModified %v <= invalidatedAt %v", kn, e.LastModified, *lastInv)
						}
					case *storagewrappers.V2IteratorCacheEntry:
						if e != nil && !e.LastModified.After(*lastInv) {
							rt.Fatalf("Get(%q) returned V2 entry with LastModified %v <= invalidatedAt %v", kn, e.LastModified, *lastInv)
						}
					}
				}
				switch e := got.(type) {
				case *storage.TupleIteratorCacheEntry:
					if e != nil {
						reach.hitV1++
					}
				case *storagewrappers.V2IteratorCacheEntry:
					if e != nil {
						reach.hitV2++
					}
				}
				reach.freshHit++

			case "delete":
				kn := rapid.SampledFrom(keyNames).Draw(rt, "key")
				c.Delete(rlMakeCacheKey(kn))
				delete(allowed, kn)
				if got := c.Get(rlMakeCacheKey(kn)); got != nil {
					rt.Fatalf("Get(%q) after Delete = %#v, want nil", kn, got)
				}

			case "invalidate":
				c.Invalidate()
				inv := time.Now()
				lastInv = &inv
				curGen++
				clear(allowed)
				reach.invalidated++

			case "sleep":
				d := rapid.SampledFrom([]time.Duration{0, time.Nanosecond, 10 * time.Millisecond, 100 * time.Millisecond, 6 * time.Second}).Draw(rt, "d")
				if rapid.IntRange(0, 2).Draw(rt, "sleepExact") == 1 {
					for _, kn := range slices.Sorted(maps.Keys(allowed)) {
						m := allowed[kn]
						if !m.noExpiry {
							if rem := time.Until(m.expiresAt); rem >= 0 {
								d = rem
								break
							}
						}
					}
				}
				time.Sleep(d)
				synctest.Wait()
				now := time.Now()
				for kn, m := range allowed {
					if !m.noExpiry && !now.Before(m.expiresAt) {
						reach.expired++
						if now.Equal(m.expiresAt) {
							reach.exactExp++
						}
						if got := c.Get(rlMakeCacheKey(kn)); got != nil {
							rt.Fatalf("Get(%q) returned expired entry %#v at %v (exp %v)", kn, got, now, m.expiresAt)
						}
						delete(allowed, kn)
					}
				}

			case "race":
				// Race pre-invalidation iterator flushes against Invalidate.
				pre := time.Now()
				time.Sleep(time.Nanosecond)
				kn := rapid.SampledFrom(keyNames).Draw(rt, "key")
				k := rlMakeCacheKey(kn)
				var wg sync.WaitGroup
				wg.Add(3)
				go func() {
					defer wg.Done()
					c.Set(k, &storage.TupleIteratorCacheEntry{LastModified: pre}, time.Minute)
				}()
				go func() {
					defer wg.Done()
					c.Set(k, &storagewrappers.V2IteratorCacheEntry{LastModified: pre.Round(0)}, time.Minute)
				}()
				go func() {
					defer wg.Done()
					c.Invalidate()
				}()
				wg.Wait()
				synctest.Wait()
				inv := time.Now()
				lastInv = &inv
				curGen++
				clear(allowed)
				if got := c.Get(k); got != nil {
					rt.Fatalf("Get(%q) after concurrent pre-commit Set and Invalidate = %#v, want nil", kn, got)
				}
				reach.concurrent++
			}
		}

		// Confirm fresh V1 and V2 entries are retained after Invalidate on a
		// non-full cache.
		if limit >= int64(len(keyNames)) {
			c.Invalidate()
			time.Sleep(time.Nanosecond)
			fresh := time.Now()
			v1 := &storage.TupleIteratorCacheEntry{LastModified: fresh}
			v2 := &storagewrappers.V2IteratorCacheEntry{LastModified: fresh}
			c.Set(rlMakeCacheKey("k0"), v1, time.Minute)
			c.Set(rlMakeCacheKey("k1"), v2, time.Minute)
			if got := c.Get(rlMakeCacheKey("k0")); got != v1 {
				rt.Fatalf("fresh post-Invalidate V1 entry rejected: got %#v", got)
			}
			if got := c.Get(rlMakeCacheKey("k1")); got != v2 {
				rt.Fatalf("fresh post-Invalidate V2 entry rejected: got %#v", got)
			}
		}

		c.Stop()
		synctest.Wait()
	})

	t.Logf("reach: %+v", reach)
}

func assertScopeLRUValid(rt *rapid.T, name string, c *scopeLRU, maxCap int) {
	rt.Helper()
	if len(c.entries) > maxCap {
		rt.Fatalf("%s len = %d, exceeds cap %d", name, len(c.entries), maxCap)
	}
	if len(c.entries) != c.order.Len() {
		rt.Fatalf("%s entries len %d != order len %d", name, len(c.entries), c.order.Len())
	}
	for elem := c.order.Front(); elem != nil; elem = elem.Next() {
		entry := elem.Value.(*scopeLRUEntry)
		if c.entries[entry.key] != elem {
			rt.Fatalf("%s order element for %+v does not match map", name, entry.key)
		}
	}
}

type rlWaiterCtxKey struct{}

type rlProbe struct {
	snap         bool
	isScopeProbe bool
	gen          uint64
	startedAt    time.Time
	release      chan rlProbeOutcome
	released     bool
	hasOutcome   bool
	outcome      rlProbeOutcome
	canceled     atomic.Bool
	cancelErr    atomic.Pointer[error]
}

type rlProbeOutcome struct {
	err     error
	doPanic bool
}

type rlWaiter struct {
	cancel        context.CancelFunc
	done          chan error
	exact         bool
	scopeProbe    *rlProbe
	directProbe   *rlProbe
	hasDirectSnap bool
	directSnap    bool
	canceled      bool
	reaped        bool
}

func TestRLAuthzCache_ScopeLRUAndSingleflight(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	var reach struct {
		runs           int
		coalesced      int
		canceledWaiter int
		allCanceled    int
		probePanic     int
		probeErr       int
		probeTimeout   int
		staleReleased  int
		postInvCheck   int
		ttlExpiry      int
		posEvict       int
		negEvict       int
		directFallback int
		kindIsolation  int
	}

	synctestrapid.Check(t, func(bt *testing.T, rt *rapid.T) {
		reach.runs++
		posCap := rapid.IntRange(1, 4).Draw(rt, "posCap")
		negCap := rapid.IntRange(1, 4).Draw(rt, "negCap")
		scopeTTL := time.Duration(rapid.IntRange(20, 200).Draw(rt, "ttlMs")) * time.Millisecond
		probeTimeout := time.Duration(rapid.IntRange(100, 500).Draw(rt, "timeoutMs")) * time.Millisecond

		cache := &checkCache{scopeTTL: scopeTTL}
		sysID := "spiffe://cluster.local/ns/ate-system/sa/egress"

		type policyKey struct {
			user string
			ns   string
			rel  string
		}
		var (
			mu               sync.Mutex
			scopeGrant       = make(map[policyKey]bool)
			directGrant      = make(map[string]bool) // user + "\x00" + object
			gateProbes       bool
			rawCalls         int
			probes           []*rlProbe
			activeScopeProbe = make(map[scopeFlightKey]*rlProbe)
			waiters          []*rlWaiter
			lastPeerMut      time.Time
			hasPeerMut       bool
			lastPeerUser     string
			lastPeerNS       string
			lastPeerRel      string
		)

		eval := func(user, relation, object string, grants []*openfgav1.TupleKey) bool {
			for _, g := range grants {
				if g.GetRelation() == RoleEgressGateway && relation == RelationCanGetEgressPolicy {
					return true
				}
			}
			objType, id, _ := strings.Cut(object, ":")
			switch objType {
			case "atespace":
				return scopeGrant[policyKey{user: user, ns: id, rel: relation}]
			case "actor":
				ns, _, _ := strings.Cut(id, "/")
				if scopeGrant[policyKey{user: user, ns: ns, rel: relation}] {
					return true
				}
				return directGrant[user+"\x00"+object]
			}
			return false
		}

		evalPrincipal := func(p principal.PrincipalInfo, relation, object string) bool {
			user := formatUser(p.ID)
			var grants []*openfgav1.TupleKey
			if p.Kind == principal.KindMTLS && p.ID == sysID {
				grants = append(grants, &openfgav1.TupleKey{User: user, Relation: RoleEgressGateway, Object: GlobalRootObject})
			}
			return eval(user, relation, object, grants)
		}

		a := &Authorizer{
			cache:             cache,
			scopeProbeTimeout: probeTimeout,
			systemPrincipals:  map[string][]string{formatUser(sysID): {RoleEgressGateway}},
			posScopeCache:     scopeLRU{cap: posCap, entries: make(map[scopeCheckKey]*list.Element)},
			negScopeCache:     scopeLRU{cap: negCap, entries: make(map[scopeCheckKey]*list.Element)},
			checkRawOverride: func(ctx context.Context, user, relation, object string, grants ...*openfgav1.TupleKey) (bool, error) {
				mu.Lock()
				rawCalls++
				snap := eval(user, relation, object, grants)
				gated := gateProbes
				isScope := strings.HasPrefix(object, "atespace:") || strings.HasSuffix(object, scopeProbeSuffix)
				w, _ := ctx.Value(rlWaiterCtxKey{}).(*rlWaiter)
				if !gated {
					if !isScope && w != nil {
						w.hasDirectSnap = true
						w.directSnap = snap
					}
					mu.Unlock()
					return snap, nil
				}
				pr := &rlProbe{
					snap:         snap,
					isScopeProbe: isScope,
					gen:          cache.generation.Load(),
					startedAt:    time.Now(),
					release:      make(chan rlProbeOutcome, 1),
				}
				if !isScope && w != nil {
					w.directProbe = pr
				}
				probes = append(probes, pr)
				mu.Unlock()

				select {
				case out := <-pr.release:
					if out.doPanic {
						panic("injected probe panic")
					}
					if out.err != nil {
						return false, out.err
					}
					return pr.snap, nil
				case <-ctx.Done():
					cerr := ctx.Err()
					pr.cancelErr.Store(&cerr)
					pr.canceled.Store(true)
					return false, cerr
				}
			},
		}

		releaseAll := func() {
			mu.Lock()
			gateProbes = false
			for _, pr := range probes {
				if !pr.released {
					pr.released = true
					pr.release <- rlProbeOutcome{}
				}
			}
			for _, w := range waiters {
				w.cancel()
			}
			mu.Unlock()
			synctest.Wait()
		}
		bt.Cleanup(releaseAll)

		users := []string{"alice", "bob", sysID}
		kinds := []string{principal.KindJWT, principal.KindMTLS}
		namespaces := []string{"ns0", "ns1", "ns2"}
		rels := []string{RelationCanResume, RelationCanGetEgressPolicy}
		posDistinct := make(map[scopeCheckKey]bool)
		negDistinct := make(map[scopeCheckKey]bool)

		reapWaiters := func() {
			for _, w := range waiters {
				if w.canceled || w.reaped {
					continue
				}
				var err error
				select {
				case err = <-w.done:
				default:
					continue
				}
				w.reaped = true
				mu.Lock()
				sp := w.scopeProbe
				dp := w.directProbe
				hasDS := w.hasDirectSnap
				ds := w.directSnap
				var spOut, dpOut rlProbeOutcome
				var spHasOut, dpHasOut, spSnap, dpSnap bool
				if sp != nil {
					spHasOut, spOut, spSnap = sp.hasOutcome, sp.outcome, sp.snap
				}
				if dp != nil {
					dpHasOut, dpOut, dpSnap = dp.hasOutcome, dp.outcome, dp.snap
				}
				mu.Unlock()

				checkDirect := func() {
					if dp != nil {
						if dpHasOut && dpOut.err != nil {
							if !errors.Is(err, dpOut.err) {
								rt.Fatalf("direct waiter err = %v, want %v", err, dpOut.err)
							}
							return
						}
						if (err == nil) != dpSnap || (err != nil && apierror.Code(err) != codes.PermissionDenied) {
							rt.Fatalf("direct waiter err = %v, wantAllow=%v", err, dpSnap)
						}
						return
					}
					if hasDS && ((err == nil) != ds || (err != nil && apierror.Code(err) != codes.PermissionDenied)) {
						rt.Fatalf("ungated direct waiter err = %v, wantAllow=%v", err, ds)
					}
				}

				if sp != nil {
					switch {
					case sp.canceled.Load():
						if err == nil || apierror.Code(err) != codes.Unavailable {
							rt.Fatalf("waiter on canceled/timed-out scope probe got %v (code=%v), want Unavailable", err, apierror.Code(err))
						}
					case spHasOut && spOut.doPanic:
						if err == nil || apierror.Code(err) != codes.Internal {
							rt.Fatalf("waiter on panicking scope probe got %v (code=%v), want Internal", err, apierror.Code(err))
						}
					case spHasOut && spOut.err != nil:
						if !errors.Is(err, spOut.err) {
							rt.Fatalf("waiter on failing scope probe got %v, want %v", err, spOut.err)
						}
					case spSnap:
						if err != nil {
							rt.Fatalf("waiter on allowed scope probe got %v, want nil", err)
						}
					case w.exact:
						if apierror.Code(err) != codes.PermissionDenied {
							rt.Fatalf("waiter on denied exact scope probe got %v, want PermissionDenied", err)
						}
					default:
						checkDirect()
					}
				} else {
					checkDirect()
				}
			}
		}

		checkLRU := func() {
			a.scopeMu.Lock()
			defer a.scopeMu.Unlock()
			assertScopeLRUValid(rt, "posScopeCache", &a.posScopeCache, posCap)
			assertScopeLRUValid(rt, "negScopeCache", &a.negScopeCache, negCap)
			for k := range a.posScopeCache.entries {
				if _, both := a.negScopeCache.entries[k]; both {
					rt.Fatalf("key %+v present in both posScopeCache and negScopeCache", k)
				}
			}
		}

		if rapid.Bool().Draw(rt, "seedDirect") {
			directGrant[formatUser("alice")+"\x00"+ActorObject("ns0", "a0")] = true
			directGrant[formatUser("bob")+"\x00"+ActorObject("ns1", "a0")] = true
		}

		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for range steps {
			op := rapid.SampledFrom([]string{
				"start_async", "start_async",
				"cancel_waiter",
				"release_probe", "release_probe",
				"mutate_invalidate",
				"peer_mutate",
				"sync_check", "sync_check",
				"sleep",
			}).Draw(rt, "op")

			switch op {
			case "start_async":
				p := principal.PrincipalInfo{
					ID:   rapid.SampledFrom(users).Draw(rt, "u"),
					Kind: rapid.SampledFrom(kinds).Draw(rt, "kind"),
				}
				ns := rapid.SampledFrom(namespaces).Draw(rt, "ns")
				rel := rapid.SampledFrom(rels).Draw(rt, "rel")
				obj := AtespaceObject(ns)
				if rapid.Bool().Draw(rt, "isActor") {
					obj = ActorObject(ns, rapid.SampledFrom([]string{"a0", "a1"}).Draw(rt, "actor"))
				}
				if p.ID == sysID && p.Kind == principal.KindJWT && rel == RelationCanGetEgressPolicy {
					reach.kindIsolation++
				}

				// Spawn 1 or 2 waiters on the same key to exercise coalescing.
				scopeObj, exact := scopeCanonicalObject(rel, obj)
				sKey := scopeCheckKey{kind: p.Kind, user: formatUser(p.ID), relation: rel, scopeObj: scopeObj}
				nWaiters := rapid.IntRange(1, 2).Draw(rt, "nWaiters")
				for range nWaiters {
					fKey := scopeFlightKey{key: sKey, generation: cache.generation.Load()}
					mu.Lock()
					gateProbes = true
					beforeProbes := len(probes)
					mu.Unlock()

					w := &rlWaiter{
						done:  make(chan error, 1),
						exact: exact,
					}
					wCtx, wCancel := context.WithCancel(context.WithValue(principal.InjectContext(bt.Context(), p), rlWaiterCtxKey{}, w))
					w.cancel = wCancel
					go func() { w.done <- a.Check(wCtx, rel, obj) }()
					synctest.Wait()

					mu.Lock()
					afterProbes := len(probes)
					var newProbe *rlProbe
					if afterProbes == beforeProbes+1 {
						newProbe = probes[beforeProbes]
						if newProbe.isScopeProbe {
							w.scopeProbe = newProbe
							activeScopeProbe[fKey] = newProbe
						}
					}
					waiters = append(waiters, w)
					mu.Unlock()

					select {
					case err := <-w.done:
						w.reaped = true
						if err != nil && apierror.Code(err) != codes.PermissionDenied {
							rt.Fatalf("cached async Check(%+v, %s, %s) err = %v", p, rel, obj, err)
						}
					default:
						if afterProbes == beforeProbes {
							mu.Lock()
							sp := activeScopeProbe[fKey]
							if sp != nil && !sp.released && !sp.canceled.Load() {
								w.scopeProbe = sp
							}
							mu.Unlock()
							if w.scopeProbe == nil {
								rt.Fatalf("waiter for %+v coalesced onto an unexpected flight", fKey)
							}
							reach.coalesced++
						}
					}
				}

			case "cancel_waiter":
				reapWaiters()
				var pending []*rlWaiter
				for _, w := range waiters {
					if !w.canceled && !w.reaped {
						pending = append(pending, w)
					}
				}
				if len(pending) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(pending)-1).Draw(rt, "wIdx")
				w := pending[idx]
				mu.Lock()
				sp := w.scopeProbe
				spWasOpen := sp != nil && !sp.released && !sp.canceled.Load()
				dp := w.directProbe
				dpWasOpen := dp != nil && !dp.released && !dp.canceled.Load()
				mu.Unlock()
				w.canceled = true
				w.cancel()
				synctest.Wait()
				select {
				case err := <-w.done:
					if !errors.Is(err, context.Canceled) {
						rt.Fatalf("canceled waiter returned %v, want Canceled", err)
					}
				default:
					rt.Fatal("canceled waiter remained blocked")
				}
				reach.canceledWaiter++
				if spWasOpen {
					remaining := 0
					for _, other := range waiters {
						if !other.canceled && !other.reaped && other.scopeProbe == sp {
							remaining++
						}
					}
					if remaining == 0 {
						cerr := sp.cancelErr.Load()
						if !sp.canceled.Load() || cerr == nil || !errors.Is(*cerr, context.Canceled) {
							rt.Fatalf("last waiter canceled, but scope probe was not canceled with context.Canceled (canceled=%v)", sp.canceled.Load())
						}
						reach.allCanceled++
					}
				}
				if dpWasOpen && !dp.canceled.Load() {
					rt.Fatal("canceled waiter did not cancel its direct probe")
				}

			case "release_probe":
				var open []*rlProbe
				mu.Lock()
				for _, pr := range probes {
					if !pr.released && !pr.canceled.Load() {
						open = append(open, pr)
					}
				}
				mu.Unlock()
				if len(open) == 0 {
					continue
				}
				pr := open[rapid.IntRange(0, len(open)-1).Draw(rt, "pIdx")]
				outcomeKind := rapid.IntRange(0, 5).Draw(rt, "outcome")
				var out rlProbeOutcome
				switch outcomeKind {
				case 0:
					if pr.isScopeProbe {
						out = rlProbeOutcome{doPanic: true}
						reach.probePanic++
					} else {
						out = rlProbeOutcome{err: errors.New("direct db blip")}
						reach.probeErr++
					}
				case 1:
					out = rlProbeOutcome{err: errors.New("db blip")}
					reach.probeErr++
				}
				mu.Lock()
				pr.released = true
				pr.hasOutcome = true
				pr.outcome = out
				mu.Unlock()
				if pr.gen < cache.generation.Load() {
					reach.staleReleased++
				}
				pr.release <- out
				synctest.Wait()
				reapWaiters()

			case "mutate_invalidate":
				u := formatUser(rapid.SampledFrom(users).Draw(rt, "u"))
				ns := rapid.SampledFrom(namespaces).Draw(rt, "ns")
				rel := rapid.SampledFrom(rels).Draw(rt, "rel")
				allow := rapid.IntRange(0, 2).Draw(rt, "allow") != 2
				isDirectMut := rapid.Bool().Draw(rt, "direct")
				mu.Lock()
				if isDirectMut {
					directGrant[u+"\x00"+ActorObject(ns, "a0")] = allow
				} else {
					scopeGrant[policyKey{user: u, ns: ns, rel: rel}] = allow
				}
				hasPeerMut = false
				mu.Unlock()
				cache.Invalidate()
				clear(posDistinct)
				clear(negDistinct)

			case "peer_mutate":
				// Simulate a write on another replica without local Invalidate.
				rawU := rapid.SampledFrom(users).Draw(rt, "u")
				ns := rapid.SampledFrom(namespaces).Draw(rt, "ns")
				rel := rapid.SampledFrom(rels).Draw(rt, "rel")
				peerAllow := rapid.Bool().Draw(rt, "allow")
				mu.Lock()
				scopeGrant[policyKey{user: formatUser(rawU), ns: ns, rel: rel}] = peerAllow
				hasPeerMut = true
				lastPeerMut = time.Now()
				lastPeerUser, lastPeerNS, lastPeerRel = rawU, ns, rel
				mu.Unlock()

			case "sync_check":
				p := principal.PrincipalInfo{
					ID:   rapid.SampledFrom(users).Draw(rt, "u"),
					Kind: rapid.SampledFrom(kinds).Draw(rt, "kind"),
				}
				ns := rapid.SampledFrom(namespaces).Draw(rt, "ns")
				rel := rapid.SampledFrom(rels).Draw(rt, "rel")
				if hasPeerMut && rapid.Bool().Draw(rt, "biasPeer") {
					p.ID, ns, rel = lastPeerUser, lastPeerNS, lastPeerRel
				}
				obj := ActorObject(ns, rapid.SampledFrom([]string{"a0", "a0", "a0", "a1"}).Draw(rt, "actor"))
				if rapid.IntRange(0, 3).Draw(rt, "exact") == 2 {
					obj = AtespaceObject(ns)
				}

				// Skip joining an already-gated flight of the current generation
				// so sync_check returns immediately; older-generation gated
				// flights stay parked to verify Invalidate never joins them.
				scopeObj, _ := scopeCanonicalObject(rel, obj)
				sKey := scopeCheckKey{kind: p.Kind, user: formatUser(p.ID), relation: rel, scopeObj: scopeObj}
				curGen := cache.generation.Load()
				a.flightMu.Lock()
				_, sameGenInFlight := a.flights[scopeFlightKey{key: sKey, generation: curGen}]
				a.flightMu.Unlock()
				if sameGenInFlight {
					continue
				}

				mu.Lock()
				gateProbes = false
				want := evalPrincipal(p, rel, obj)
				peerPending := hasPeerMut
				peerExpired := hasPeerMut && !time.Now().Before(lastPeerMut.Add(scopeTTL))
				isDirect := !scopeGrant[policyKey{user: formatUser(p.ID), ns: ns, rel: rel}] && directGrant[formatUser(p.ID)+"\x00"+obj]
				mu.Unlock()

				err := a.Check(principal.InjectContext(bt.Context(), p), rel, obj)
				got := err == nil
				if err != nil && apierror.Code(err) != codes.PermissionDenied {
					rt.Fatalf("sync Check(%+v, %s, %s) unexpected err: %v", p, rel, obj, err)
				}
				if isDirect && got {
					reach.directFallback++
				}
				if !peerPending || peerExpired {
					if got != want {
						rt.Fatalf("sync Check(%+v, %s, %s) = %v, want %v (peerExpired=%v)", p, rel, obj, got, want, peerExpired)
					}
					if peerExpired {
						reach.ttlExpiry++
					} else {
						reach.postInvCheck++
					}
				}

			case "sleep":
				d := rapid.SampledFrom([]time.Duration{
					scopeTTL / 2, scopeTTL, scopeTTL + time.Millisecond, probeTimeout + time.Millisecond,
				}).Draw(rt, "d")
				var openScope []*rlProbe
				mu.Lock()
				for _, pr := range probes {
					if pr.isScopeProbe && !pr.released && !pr.canceled.Load() {
						openScope = append(openScope, pr)
					}
				}
				mu.Unlock()
				time.Sleep(d)
				synctest.Wait()
				for _, pr := range openScope {
					if time.Since(pr.startedAt) > probeTimeout {
						cerr := pr.cancelErr.Load()
						if !pr.canceled.Load() || cerr == nil || !errors.Is(*cerr, context.DeadlineExceeded) {
							rt.Fatalf("scope probe stayed open %v past probeTimeout %v (canceled=%v)",
								time.Since(pr.startedAt), probeTimeout, pr.canceled.Load())
						}
						reach.probeTimeout++
					}
				}
				reapWaiters()
			}

			a.scopeMu.Lock()
			curGen := cache.generation.Load()
			for k, el := range a.posScopeCache.entries {
				if el.Value.(*scopeLRUEntry).generation == curGen {
					posDistinct[k] = true
				}
			}
			for k, el := range a.negScopeCache.entries {
				if el.Value.(*scopeLRUEntry).generation == curGen {
					negDistinct[k] = true
				}
			}
			a.scopeMu.Unlock()
			checkLRU()
		}

		if len(posDistinct) > posCap {
			reach.posEvict++
		}
		if len(negDistinct) > negCap {
			reach.negEvict++
		}

		// Release all parked probes (even with stale allow=true) and verify
		// every waiter, flight, and post-expiry/post-Invalidate check.
		mu.Lock()
		gateProbes = false
		for _, pr := range probes {
			if !pr.released {
				pr.released = true
				pr.hasOutcome = true
				pr.outcome = rlProbeOutcome{}
				pr.release <- rlProbeOutcome{}
			}
		}
		mu.Unlock()
		synctest.Wait()
		reapWaiters()
		for _, w := range waiters {
			if !w.canceled && !w.reaped {
				rt.Fatal("non-canceled waiter remained unfinished at quiescence")
			}
		}

		a.flightMu.Lock()
		left := len(a.flights)
		a.flightMu.Unlock()
		if left != 0 {
			rt.Fatalf("leaked %d scopeFlight entries at quiescence", left)
		}
		checkLRU()

		// Advance to exact peer-mutation expiry (if any) and verify no parked
		// old-gen or pre-mutation probe poisoned the scope cache.
		if hasPeerMut {
			if rem := time.Until(lastPeerMut.Add(scopeTTL)); rem > 0 {
				time.Sleep(rem)
				synctest.Wait()
			}
		}
		for _, u := range users {
			for _, k := range kinds {
				p := principal.PrincipalInfo{ID: u, Kind: k}
				for _, ns := range namespaces {
					for _, rel := range rels {
						for _, obj := range []string{AtespaceObject(ns), ActorObject(ns, "a0"), ActorObject(ns, "a1")} {
							want := evalPrincipal(p, rel, obj)
							err := a.Check(principal.InjectContext(bt.Context(), p), rel, obj)
							if (err == nil) != want {
								rt.Fatalf("final Check(%+v, %s, %s) err=%v, wantAllow=%v", p, rel, obj, err, want)
							}
						}
					}
				}
			}
		}

		// Verify cached scope TTL is anchored at probeStart and expires at
		// exact probeStart + scopeTTL (not probeEnd + scopeTTL or strictly after).
		initAllow := rapid.Bool().Draw(rt, "anchorInit")
		stall := time.Duration(0)
		if rapid.Bool().Draw(rt, "anchorStall") {
			stall = min(scopeTTL/2, probeTimeout/2)
		}
		anchorP := principal.PrincipalInfo{ID: "alice", Kind: principal.KindJWT}
		anchorNS := "ns-anchor"
		anchorObj := AtespaceObject(anchorNS)
		anchorKey := policyKey{user: formatUser("alice"), ns: anchorNS, rel: RelationCanResume}
		anchorCtx := principal.InjectContext(bt.Context(), anchorP)
		mu.Lock()
		scopeGrant[anchorKey] = initAllow
		gateProbes = true
		beforeIdx := len(probes)
		mu.Unlock()
		cache.Invalidate()
		anchorDone := make(chan error, 1)
		go func() { anchorDone <- a.Check(anchorCtx, RelationCanResume, anchorObj) }()
		synctest.Wait()
		mu.Lock()
		var anchorProbe *rlProbe
		if len(probes) == beforeIdx+1 {
			anchorProbe = probes[beforeIdx]
		}
		mu.Unlock()
		if anchorProbe == nil {
			rt.Fatal("expected gated anchor scope probe")
		}
		if stall > 0 {
			time.Sleep(stall)
			synctest.Wait()
		}
		mu.Lock()
		scopeGrant[anchorKey] = !initAllow
		anchorProbe.released = true
		anchorProbe.hasOutcome = true
		gateProbes = false
		mu.Unlock()
		anchorProbe.release <- rlProbeOutcome{}
		synctest.Wait()
		if err := <-anchorDone; (err == nil) != initAllow {
			rt.Fatalf("anchor probe err = %v, wantAllow=%v", err, initAllow)
		}
		// Step to exact probeStart + scopeTTL.
		time.Sleep(scopeTTL - stall)
		synctest.Wait()
		if err := a.Check(anchorCtx, RelationCanResume, anchorObj); (err == nil) != !initAllow {
			rt.Fatalf("Check at exact probeStart+scopeTTL (stall=%v, ttl=%v) err=%v, wantAllow=%v",
				stall, scopeTTL, err, !initAllow)
		}

		// Verify LRU recency (touching the oldest entry prevents its eviction).
		checkRecency := func(label string, capN int, allow bool) {
			if capN < 2 {
				return
			}
			cache.Invalidate()
			mu.Lock()
			gateProbes = false
			for i := range capN + 1 {
				ns := fmt.Sprintf("lru-%s-%d", label, i)
				scopeGrant[policyKey{user: formatUser("alice"), ns: ns, rel: RelationCanResume}] = allow
			}
			mu.Unlock()
			checkNS := func(i int) int {
				mu.Lock()
				before := rawCalls
				mu.Unlock()
				obj := AtespaceObject(fmt.Sprintf("lru-%s-%d", label, i))
				if err := a.Check(anchorCtx, RelationCanResume, obj); (err == nil) != allow {
					rt.Fatalf("LRU %s check %d err=%v, wantAllow=%v", label, i, err, allow)
				}
				mu.Lock()
				delta := rawCalls - before
				mu.Unlock()
				return delta
			}
			for i := range capN {
				if d := checkNS(i); d != 1 {
					rt.Fatalf("LRU %s cold insert %d rawCalls delta = %d, want 1", label, i, d)
				}
			}
			// Touch oldest (0); it must hit and move ahead of 1.
			if d := checkNS(0); d != 0 {
				rt.Fatalf("LRU %s touch oldest rawCalls delta = %d, want 0", label, d)
			}
			// Insert capN; must evict 1, keeping 0.
			if d := checkNS(capN); d != 1 {
				rt.Fatalf("LRU %s insert %d rawCalls delta = %d, want 1", label, capN, d)
			}
			if d := checkNS(0); d != 0 {
				rt.Fatalf("LRU %s evicted recently touched key 0 (rawCalls delta=%d, cap=%d)", label, d, capN)
			}
			if d := checkNS(1); d != 1 {
				rt.Fatalf("LRU %s kept least-recently-used key 1 (rawCalls delta=%d, cap=%d)", label, d, capN)
			}
		}
		checkRecency("pos", posCap, true)
		checkRecency("neg", negCap, false)
	})

	t.Logf("reach: %+v", reach)
}

func rlErrorSignature(err error) (bool, codes.Code, codes.Code) {
	if err == nil {
		return true, codes.OK, codes.OK
	}
	return false, apierror.Code(err), status.Code(err)
}

func TestRLAuthzCache_DifferentialPostgres(t *testing.T) {
	pool := startPostgres(t)
	ctx := t.Context()

	// Capture baseline goroutines after testcontainers and pgxpool start, and
	// register VerifyNone before server Close defers so servers close first.
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	cachedSrv, checkCache, err := NewOpenFGAServerWithCache(pool, time.Hour)
	if err != nil {
		t.Fatalf("NewOpenFGAServerWithCache failed: %v", err)
	}
	defer cachedSrv.Close()

	uncachedSrv, err := NewOpenFGAServer(pool)
	if err != nil {
		t.Fatalf("NewOpenFGAServer failed: %v", err)
	}
	defer uncachedSrv.Close()

	sys := testSystemPrincipals()
	bootstrap := []string{"boot-owner", "user:boot-prefixed"}

	cachedAuth, cachedPM, err := New(ctx, pool, cachedSrv, bootstrap, sys, WithCheckCache(checkCache))
	if err != nil {
		t.Fatalf("authz.New(cached) failed: %v", err)
	}
	// Second cached Authorizer with tiny LRU caps to force eviction on real checks.
	smallAuth, _, err := New(ctx, pool, cachedSrv, bootstrap, sys, WithCheckCache(checkCache))
	if err != nil {
		t.Fatalf("authz.New(small) failed: %v", err)
	}
	smallAuth.posScopeCache = scopeLRU{cap: 3, entries: make(map[scopeCheckKey]*list.Element)}
	smallAuth.negScopeCache = scopeLRU{cap: 3, entries: make(map[scopeCheckKey]*list.Element)}

	uncachedAuth, _, err := New(ctx, pool, uncachedSrv, bootstrap, sys)
	if err != nil {
		t.Fatalf("authz.New(uncached) failed: %v", err)
	}

	grantableUsers := []string{
		"alice", "bob", "a:b", "a%3Ab", "a/b", "a#b", "a b", "a*b", "user:alice",
	}
	checkUsers := append(slices.Clone(grantableUsers),
		"*", "", "a\x00b", "a\nb",
		"boot-owner", "boot-prefixed",
		sys.ControllerSPIFFEID,
		sys.EgressGatewaySPIFFEIDs[0],
		sys.IngressRouterSPIFFEIDs[0],
		sys.APIServerSidecarSPIFFEID,
	)
	kinds := []string{principal.KindMTLS, principal.KindJWT, ""}
	atespaces := []string{"ns-a", "ns-b", "a/b", "a%2Fb", "a:b", "a#b"}
	names := []string{"r1", "r2", "a/b", "a:b", "a#b", scopeProbeSuffix}
	directRels := []string{RelationCanResume, RelationCanSuspend, RelationCanRevert}

	type target struct {
		rel string
		obj string
	}
	drawTarget := func(rt *rapid.T) target {
		ns := rapid.SampledFrom(atespaces).Draw(rt, "ns")
		name := rapid.SampledFrom(names).Draw(rt, "name")
		switch rapid.IntRange(0, 8).Draw(rt, "objKind") {
		case 0:
			rel := rapid.SampledFrom([]string{
				RelationCanCreateAtespace, RelationCanListAtespaces, RelationCanCreateWorker,
				RelationCanListWorkers, RelationCanListActors, RelationCanGetAccessPolicy,
				RelationCanUpdateAccessPolicy, RelationCanCreateCSIDriver,
			}).Draw(rt, "rel")
			return target{rel: rel, obj: GlobalRootObject}
		case 1:
			rel := rapid.SampledFrom([]string{
				RelationCanGet, RelationCanDelete, RelationCanCreateActor, RelationCanListActors,
				RelationCanCreateTag, RelationCanGetAccessPolicy, RelationCanUpdateAccessPolicy,
			}).Draw(rt, "rel")
			return target{rel: rel, obj: AtespaceObject(ns)}
		case 2, 3:
			rel := rapid.SampledFrom([]string{
				RelationCanGet, RelationCanUpdate, RelationCanDelete,
				RelationCanResume, RelationCanSuspend, RelationCanRevert,
				RelationCanGetEgressPolicy, RelationCanCreateEgressPolicy,
				RelationCanMintActorJWT, RelationCanMintActorCertificate,
				"can_mint_worker_actor_credential", "host_node",
			}).Draw(rt, "rel")
			return target{rel: rel, obj: ActorObject(ns, name)}
		case 4:
			rel := rapid.SampledFrom([]string{RelationCanGet, RelationCanUseTemplate, RelationCanDelete}).Draw(rt, "rel")
			return target{rel: rel, obj: ActorTemplateObject(ns, name)}
		case 5:
			rel := rapid.SampledFrom([]string{RelationCanGet, RelationCanUpdate, RelationCanDelete, RelationCanUseTag}).Draw(rt, "rel")
			return target{rel: rel, obj: TagObject(ns, name)}
		case 6:
			rel := rapid.SampledFrom([]string{
				RelationCanGet, RelationCanUpdate, RelationCanDelete, RelationCanDrain, RelationCanListActorAssignments,
			}).Draw(rt, "rel")
			return target{rel: rel, obj: WorkerObject(name)}
		case 7:
			rel := rapid.SampledFrom([]string{RelationCanGet, RelationCanUpdate, RelationCanDelete}).Draw(rt, "rel")
			return target{rel: rel, obj: CSIDriverObject(name)}
		default:
			if rapid.Bool().Draw(rt, "evc") {
				rel := rapid.SampledFrom([]string{RelationCanGet, RelationCanDelete}).Draw(rt, "rel")
				return target{rel: rel, obj: ExternalVolumeClassObject(name)}
			}
			return target{rel: RelationCanGet, obj: ExternalVolumeObject(ns, name)}
		}
	}

	var reach struct {
		runs          int
		allowed       int
		denied        int
		unauth        int
		invalidUser   int
		directGrant   int
		midTxCheck    int
		rollback      int
		deleteRecreat int
		sysMTLSAllow  int
		sysJWTDeny    int
		mintChecked   int
		bypass        int
		canceled      int
	}

	toBindings := func(m map[string]map[string]bool) []*ateapi.Binding {
		var out []*ateapi.Binding
		for _, role := range slices.Sorted(maps.Keys(m)) {
			var members []string
			for _, u := range slices.Sorted(maps.Keys(m[role])) {
				if m[role][u] {
					members = append(members, "user:"+u)
				}
			}
			if len(members) > 0 {
				out = append(out, &ateapi.Binding{Role: role, Members: members})
			}
		}
		return out
	}

	assertAgree := func(rt *rapid.T, checkCtx context.Context, label, rel, obj string) error {
		rt.Helper()
		wantErr := uncachedAuth.Check(checkCtx, rel, obj)
		gotErr := cachedAuth.Check(checkCtx, rel, obj)
		smallErr := smallAuth.Check(checkCtx, rel, obj)
		wOK, wAPI, wGRPC := rlErrorSignature(wantErr)
		gOK, gAPI, gGRPC := rlErrorSignature(gotErr)
		sOK, sAPI, sGRPC := rlErrorSignature(smallErr)
		if wOK != gOK || wAPI != gAPI || wGRPC != gGRPC {
			rt.Fatalf("%s Check(%s, %s): cached=%v (%v/%v), uncached=%v (%v/%v)",
				label, rel, obj, gotErr, gAPI, gGRPC, wantErr, wAPI, wGRPC)
		}
		if wOK != sOK || wAPI != sAPI || wGRPC != sGRPC {
			rt.Fatalf("%s Check(%s, %s): smallCached=%v (%v/%v), uncached=%v (%v/%v)",
				label, rel, obj, smallErr, sAPI, sGRPC, wantErr, wAPI, wGRPC)
		}
		if strings.HasPrefix(obj, "actor:") && (rel == "host_node" || rel == "can_mint_worker_actor_credential") {
			func() {
				cachedAuth.scopeMu.Lock()
				defer cachedAuth.scopeMu.Unlock()
				for k := range cachedAuth.posScopeCache.entries {
					if k.relation == rel && strings.HasPrefix(k.scopeObj, "actor:") {
						rt.Fatalf("exempted relation %q entered posScopeCache: %+v", rel, k)
					}
				}
				for k := range cachedAuth.negScopeCache.entries {
					if k.relation == rel && strings.HasPrefix(k.scopeObj, "actor:") {
						rt.Fatalf("exempted relation %q entered negScopeCache: %+v", rel, k)
					}
				}
			}()
		}
		return wantErr
	}

	// runTx scopes defer tx.Rollback to a single operation so a panic or
	// rt.Fatalf (including rapid shrink unwinds) never leaks an open tx.
	// Callers must complete all rapid draws before calling runTx.
	runTx := func(rt *rapid.T, commit bool, fn func(tx pgx.Tx)) {
		rt.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			rt.Fatalf("Begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		fn(tx)
		if commit {
			if err := tx.Commit(ctx); err != nil {
				rt.Fatalf("Commit: %v", err)
			}
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		reach.runs++
		if _, err := pool.Exec(ctx, `DELETE FROM tuple; DELETE FROM changelog`); err != nil {
			rt.Fatalf("clearing tuples: %v", err)
		}
		cachedPM.InvalidateCache()

		globalPolicy := map[string]map[string]bool{}
		nsPolicies := map[string]map[string]map[string]bool{}

		steps := rapid.IntRange(1, 10).Draw(rt, "steps")
		for range steps {
			op := rapid.SampledFrom([]string{
				"global_policy", "ns_policy", "ns_policy",
				"direct_tuple", "delete_recreate",
				"check", "check", "check", "check",
			}).Draw(rt, "op")

			switch op {
			case "global_policy":
				role := rapid.SampledFrom([]string{RoleOwner, RoleViewer}).Draw(rt, "role")
				u := rapid.SampledFrom(grantableUsers).Draw(rt, "u")
				grant := rapid.Bool().Draw(rt, "grant")
				midTx := rapid.Bool().Draw(rt, "midTx")
				rollback := rapid.IntRange(0, 3).Draw(rt, "rb") == 0
				next := clonePolicy(globalPolicy)
				if next[role] == nil {
					next[role] = map[string]bool{}
				}
				next[role][u] = grant

				runTx(rt, !rollback, func(tx pgx.Tx) {
					if err := cachedPM.ReconcileGlobalBindings(ctx, tx, toBindings(next)); err != nil {
						rt.Fatalf("ReconcileGlobalBindings: %v", err)
					}
					if midTx {
						// Populate the cache with the pre-commit view before commit.
						pCtx := principal.InjectContext(ctx, principal.PrincipalInfo{ID: u, Kind: principal.KindJWT})
						_ = cachedAuth.Check(pCtx, RelationCanGet, AtespaceObject("ns-a"))
						reach.midTxCheck++
					}
				})
				if rollback {
					reach.rollback++
				} else {
					cachedPM.InvalidateCache()
					globalPolicy = next
				}
				pCtx := principal.InjectContext(ctx, principal.PrincipalInfo{ID: u, Kind: principal.KindJWT})
				_ = assertAgree(rt, pCtx, "after-global", RelationCanGet, AtespaceObject("ns-a"))

			case "ns_policy":
				ns := rapid.SampledFrom(atespaces).Draw(rt, "ns")
				role := rapid.SampledFrom([]string{RoleOwner, RoleEditor, RoleViewer}).Draw(rt, "role")
				u := rapid.SampledFrom(grantableUsers).Draw(rt, "u")
				grant := rapid.Bool().Draw(rt, "grant")
				midTx := rapid.Bool().Draw(rt, "midTx")
				rollback := rapid.IntRange(0, 3).Draw(rt, "rb") == 0
				next := clonePolicy(nsPolicies[ns])
				if next[role] == nil {
					next[role] = map[string]bool{}
				}
				next[role][u] = grant

				runTx(rt, !rollback, func(tx pgx.Tx) {
					if err := cachedPM.ReconcileAtespaceBindings(ctx, tx, ns, toBindings(next)); err != nil {
						rt.Fatalf("ReconcileAtespaceBindings: %v", err)
					}
					if midTx {
						pCtx := principal.InjectContext(ctx, principal.PrincipalInfo{ID: u, Kind: principal.KindJWT})
						_ = cachedAuth.Check(pCtx, RelationCanUpdate, ActorObject(ns, "r1"))
						reach.midTxCheck++
					}
				})
				if rollback {
					reach.rollback++
				} else {
					cachedPM.InvalidateCache()
					nsPolicies[ns] = next
				}
				pCtx := principal.InjectContext(ctx, principal.PrincipalInfo{ID: u, Kind: principal.KindJWT})
				_ = assertAgree(rt, pCtx, "after-ns", RelationCanUpdate, ActorObject(ns, "r1"))

			case "direct_tuple":
				ns := rapid.SampledFrom(atespaces).Draw(rt, "ns")
				// Never write a stored tuple on scopeProbeSuffix; DNS-1123 rejects underscores.
				name := rapid.SampledFrom(names[:len(names)-1]).Draw(rt, "name")
				u := rapid.SampledFrom(grantableUsers).Draw(rt, "u")
				rel := rapid.SampledFrom(directRels).Draw(rt, "rel")
				obj := ActorObject(ns, name)
				grant := rapid.Bool().Draw(rt, "grant")
				withSchedWorker := rapid.IntRange(0, 2).Draw(rt, "schedWorker") == 0

				req := &openfgav1.WriteRequest{StoreId: cachedPM.storeID, AuthorizationModelId: cachedPM.modelID}
				if grant {
					tks := []*openfgav1.TupleKey{{User: formatUser(u), Relation: rel, Object: obj}}
					if withSchedWorker {
						tks = append(tks,
							&openfgav1.TupleKey{User: "node:n1", Relation: "host_node", Object: "worker:w1"},
							&openfgav1.TupleKey{User: "worker:w1", Relation: "scheduled_worker", Object: obj},
						)
					}
					req.Writes = &openfgav1.WriteRequestWrites{
						TupleKeys:   tks,
						OnDuplicate: "ignore",
					}
				} else {
					req.Deletes = &openfgav1.WriteRequestDeletes{
						TupleKeys: []*openfgav1.TupleKeyWithoutCondition{{User: formatUser(u), Relation: rel, Object: obj}},
						OnMissing: "ignore",
					}
				}
				runTx(rt, true, func(tx pgx.Tx) {
					if _, err := cachedPM.fgaServer.Write(ContextWithTx(ctx, tx), req); err != nil {
						rt.Fatalf("Write direct tuple: %v", err)
					}
				})
				cachedPM.InvalidateCache()
				reach.directGrant++

				pCtx := principal.InjectContext(ctx, principal.PrincipalInfo{ID: u, Kind: principal.KindJWT})
				_ = assertAgree(rt, pCtx, "direct-target", rel, obj)
				_ = assertAgree(rt, pCtx, "direct-sibling", rel, ActorObject(ns, "sibling"))
				if withSchedWorker {
					_ = assertAgree(rt, pCtx, "exempt-mint", "can_mint_worker_actor_credential", obj)
					_ = assertAgree(rt, pCtx, "exempt-host", "host_node", obj)
				}

			case "delete_recreate":
				ns := rapid.SampledFrom(atespaces).Draw(rt, "ns")
				runTx(rt, true, func(tx pgx.Tx) {
					if err := cachedPM.DeleteAtespacePolicies(ctx, tx, ns); err != nil {
						rt.Fatalf("DeleteAtespacePolicies: %v", err)
					}
				})
				cachedPM.InvalidateCache()
				delete(nsPolicies, ns)

				// Optionally recreate the atespace policy for a new user under the same name.
				if rapid.Bool().Draw(rt, "recreate") {
					u := rapid.SampledFrom(grantableUsers).Draw(rt, "newU")
					next := map[string]map[string]bool{RoleViewer: {u: true}}
					runTx(rt, true, func(tx pgx.Tx) {
						if err := cachedPM.ReconcileAtespaceBindings(ctx, tx, ns, toBindings(next)); err != nil {
							rt.Fatalf("ReconcileAtespaceBindings recreate: %v", err)
						}
					})
					cachedPM.InvalidateCache()
					nsPolicies[ns] = next
				}
				reach.deleteRecreat++

			case "check":
				u := rapid.SampledFrom(checkUsers).Draw(rt, "u")
				kind := rapid.SampledFrom(kinds).Draw(rt, "kind")
				tgt := drawTarget(rt)
				checkCtx := ctx
				mode := rapid.IntRange(0, 15).Draw(rt, "ctxMode")
				switch mode {
				case 0:
					// Missing principal.
				case 1:
					checkCtx = WithBypass(ctx)
					reach.bypass++
				case 2:
					cCtx, cancel := context.WithCancel(principal.InjectContext(ctx, principal.PrincipalInfo{ID: u, Kind: kind}))
					cancel()
					checkCtx = cCtx
					reach.canceled++
				case 3, 4:
					// Exercise system-role mTLS grant vs JWT spoof on a matching relation.
					u = sys.EgressGatewaySPIFFEIDs[0]
					kind = rapid.SampledFrom([]string{principal.KindMTLS, principal.KindJWT}).Draw(rt, "sysKind")
					ns := rapid.SampledFrom(atespaces).Draw(rt, "sysNS")
					rel := rapid.SampledFrom([]string{RelationCanGetEgressPolicy, RelationCanMintActorJWT, RelationCanMintActorCertificate}).Draw(rt, "sysRel")
					tgt = target{rel: rel, obj: ActorObject(ns, "a0")}
					checkCtx = principal.InjectContext(ctx, principal.PrincipalInfo{ID: u, Kind: kind})
				case 5:
					u = rapid.SampledFrom([]string{"a\x00b", "a\nb"}).Draw(rt, "ctrlU")
					checkCtx = principal.InjectContext(ctx, principal.PrincipalInfo{ID: u, Kind: kind})
				default:
					checkCtx = principal.InjectContext(ctx, principal.PrincipalInfo{ID: u, Kind: kind})
				}
				if strings.HasPrefix(tgt.rel, "can_mint_") {
					reach.mintChecked++
				}
				gotErr := assertAgree(rt, checkCtx, fmt.Sprintf("u=%q kind=%q", u, kind), tgt.rel, tgt.obj)
				// Repeat once to hit the warm cache path as well.
				_ = assertAgree(rt, checkCtx, fmt.Sprintf("warm u=%q kind=%q", u, kind), tgt.rel, tgt.obj)
				if mode == 3 || mode == 4 {
					// Immediately check the opposite principal kind on the same
					// (u, rel, obj) so a missing kind in scopeCheckKey collides.
					otherKind := principal.KindJWT
					if kind == principal.KindJWT {
						otherKind = principal.KindMTLS
					}
					otherCtx := principal.InjectContext(ctx, principal.PrincipalInfo{ID: u, Kind: otherKind})
					_ = assertAgree(rt, otherCtx, fmt.Sprintf("pair u=%q kind=%q", u, otherKind), tgt.rel, tgt.obj)
				}

				isSys := u == sys.ControllerSPIFFEID || u == sys.EgressGatewaySPIFFEIDs[0] ||
					u == sys.IngressRouterSPIFFEIDs[0] || u == sys.APIServerSidecarSPIFFEID
				switch {
				case gotErr == nil:
					reach.allowed++
					if isSys && kind == principal.KindMTLS && mode >= 3 {
						reach.sysMTLSAllow++
					}
				case apierror.Code(gotErr) == codes.PermissionDenied:
					reach.denied++
					if isSys && kind == principal.KindJWT && mode >= 3 {
						reach.sysJWTDeny++
					}
				case apierror.Code(gotErr) == codes.Unauthenticated:
					reach.unauth++
				default:
					if strings.ContainsFunc(u, unicode.IsControl) && mode >= 3 {
						reach.invalidUser++
					}
				}
			}
		}
	})

	t.Logf("reach: %+v", reach)
}

func clonePolicy(in map[string]map[string]bool) map[string]map[string]bool {
	out := make(map[string]map[string]bool, len(in))
	for k, v := range in {
		out[k] = maps.Clone(v)
	}
	return out
}
