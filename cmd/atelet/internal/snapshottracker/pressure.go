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

package snapshottracker

import (
	"cmp"
	"log/slog"
	"slices"
	"time"

	"go.ate.dev/substrate/internal/nodepath"
)

// DefaultSpacePressureInterval is how often atelet checks snapshot filesystem
// usage when space-pressure eviction is enabled via WithDetachHighWatermark.
const DefaultSpacePressureInterval = 5 * time.Second

type spaceUsageFunc func() (float64, error)

// WithDetachHighWatermark enables space-pressure snapshot eviction when the
// snapshot filesystem's used ratio (0 < ratio < 1, for example 0.75 or 0.80)
// reaches or exceeds ratio. Zero disables space-pressure eviction.
func WithDetachHighWatermark(ratio float64) Option {
	return func(t *Tracker) {
		t.detachHighWatermark = ratio
	}
}

// WithSpacePressureInterval sets how often the space-pressure monitor polls
// snapshot filesystem usage. Zero uses DefaultSpacePressureInterval.
func WithSpacePressureInterval(d time.Duration) Option {
	return func(t *Tracker) {
		t.spacePressureInterval = d
	}
}

func withSpaceUsageFunc(fn spaceUsageFunc) Option {
	return func(t *Tracker) {
		t.spaceUsage = fn
	}
}

func defaultSpaceUsage() (float64, error) {
	return fsUsedRatio(nodepath.SnapshotsDir)
}

func (t *Tracker) runSpacePressureMonitor() {
	interval := t.spacePressureInterval
	if interval <= 0 {
		interval = DefaultSpacePressureInterval
	}
	ticker := t.clock.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-t.ctx.Done():
			return
		case <-ticker.C():
			t.checkSpacePressure()
		}
	}
}

func (t *Tracker) checkSpacePressure() {
	if t.ctx.Err() != nil || t.store == nil || t.detachHighWatermark <= 0 {
		return
	}
	usageFn := t.spaceUsage
	if usageFn == nil {
		usageFn = defaultSpaceUsage
	}
	ratio, err := usageFn()
	if err != nil {
		slog.WarnContext(t.ctx, "Failed to read snapshot filesystem usage", slog.Any("err", err))
		return
	}
	if ratio < t.detachHighWatermark {
		return
	}
	expedited := t.expediteOldestDetaches(max(1, 4*t.workers[opDetach]))
	if expedited > 0 {
		slog.InfoContext(t.ctx, "Expedited parked snapshot detaches under filesystem space pressure",
			slog.Float64("used_ratio", ratio),
			slog.Float64("high_watermark", t.detachHighWatermark),
			slog.Int("expedited", expedited))
	}
}

type detachCandidate struct {
	uid string
	due time.Time
}

func (t *Tracker) expediteOldestDetaches(limit int) int {
	// Idle parked actors are dropped from t.actors by requeueLocked once saved
	// on disk, so scan savedActorUIDs() (as Start does) rather than t.actors.
	uids, err := savedActorUIDs()
	if err != nil {
		slog.WarnContext(t.ctx, "Failed to list actors for space-pressure snapshot eviction", slog.Any("err", err))
		return 0
	}

	now := t.clock.Now()
	candidates := make([]detachCandidate, 0, len(uids))
	for _, uid := range uids {
		if !t.locks.Lock(t.ctx, uid) {
			return 0
		}
		if a := t.findLocked(uid); a != nil && a.op == nil && a.hold == holdNone && a.detachScheduled() {
			if due, ok := t.detachDueLocked(a); ok && due.After(now) {
				candidates = append(candidates, detachCandidate{uid: uid, due: due})
			}
		}
		t.unlock(uid)
	}
	if len(candidates) == 0 {
		return 0
	}
	slices.SortFunc(candidates, func(a, b detachCandidate) int {
		if c := a.due.Compare(b.due); c != 0 {
			return c
		}
		return cmp.Compare(a.uid, b.uid)
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}

	expedited := 0
	for _, c := range candidates {
		if !t.locks.Lock(t.ctx, c.uid) {
			break
		}
		if a := t.findLocked(c.uid); a != nil && a.op == nil && a.hold == holdNone && a.detachScheduled() {
			if due, ok := t.detachDueLocked(a); ok && due.After(now) {
				a.DetachAt = now
				t.saveLocked(a)
				t.requeueLocked(a)
				expedited++
			}
		}
		t.unlock(c.uid)
	}
	return expedited
}
