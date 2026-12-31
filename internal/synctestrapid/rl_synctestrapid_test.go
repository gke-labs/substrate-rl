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

// FORK-ONLY(substrate-rl): tests for synctestrapid helper.

package synctestrapid

import (
	"flag"
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"go.uber.org/goleak"
	"pgregory.net/rapid"
)

type recordingTB struct {
	name   string
	failed bool
	logs   []string
}

func (r *recordingTB) Helper() {}
func (r *recordingTB) Name() string {
	return r.name
}
func (r *recordingTB) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}
func (r *recordingTB) Skipf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}
func (r *recordingTB) Fatalf(format string, args ...any) {
	r.failed = true
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}
func (r *recordingTB) FailNow() {
	r.failed = true
}
func (r *recordingTB) Fail() {
	r.failed = true
}
func (r *recordingTB) Failed() bool {
	return r.failed
}
func (r *recordingTB) Cleanup(func()) {}
func (r *recordingTB) TempDir() string {
	return ""
}
func (r *recordingTB) Errorf(format string, args ...any) {
	r.failed = true
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}
func (r *recordingTB) Log(args ...any) {
	r.logs = append(r.logs, fmt.Sprint(args...))
}
func (r *recordingTB) Error(args ...any) {
	r.failed = true
	r.logs = append(r.logs, fmt.Sprint(args...))
}
func (r *recordingTB) Fatal(args ...any) {
	r.failed = true
	r.logs = append(r.logs, fmt.Sprint(args...))
}
func (r *recordingTB) Skip(args ...any) {
	r.logs = append(r.logs, fmt.Sprint(args...))
}
func (r *recordingTB) SkipNow() {}
func (r *recordingTB) Skipped() bool {
	return false
}

func TestCheckFreshBubbleAndNoLeak(t *testing.T) {
	defer goleak.VerifyNone(t)
	epoch := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	Check(t, func(bt *testing.T, rt *rapid.T) {
		if got := time.Now().UTC(); !got.Equal(epoch) {
			rt.Fatalf("bubble start = %v, want %v", got, epoch)
		}
		d := time.Duration(rapid.IntRange(0, 60).Draw(rt, "secs")) * time.Second
		time.Sleep(d)
		synctest.Wait()
		if got := time.Now().UTC(); !got.Equal(epoch.Add(d)) {
			rt.Fatalf("after sleep = %v, want %v", got, epoch.Add(d))
		}
	})
}

func configuredRapidChecks() int {
	f := flag.Lookup("rapid.checks")
	if f == nil {
		return 100
	}
	n, err := strconv.Atoi(f.Value.String())
	if err != nil {
		return 100
	}
	if testing.Short() && n > 5 {
		n /= 5
	}
	return n
}

func TestCheckShrinksAndDrainsCleanup(t *testing.T) {
	defer goleak.VerifyNone(t)
	// rapid writes failure replay files under ./testdata/rapid.
	t.Chdir(t.TempDir())
	tb := &recordingTB{name: "shrink"}
	// Under tiny -rapid.checks (such as 1), rapid's small-integer bias can
	// sample only values below 10; start at 10 so a single check still fails.
	minN := 0
	if configuredRapidChecks() < 20 {
		minN = 10
	}
	var last int
	check(t, tb, func(bt *testing.T, rt *rapid.T) {
		stop := make(chan struct{})
		bt.Cleanup(func() { close(stop) })
		go func() { <-stop }()
		synctest.Wait()
		n := rapid.IntRange(minN, 1000).Draw(rt, "n")
		if n >= 10 {
			last = n
			rt.Fatalf("n=%d >= 10", n)
		}
	})
	joined := strings.Join(tb.logs, "\n")
	if !tb.failed {
		t.Fatalf("expected property failure, logs: %s", joined)
	}
	if last != 10 {
		t.Fatalf("shrunk n = %d, want 10 (logs: %s)", last, joined)
	}
	if strings.Contains(joined, "panic inside synctest bubble:") {
		t.Fatalf("rt.Fatalf was logged as an unexpected panic: %s", joined)
	}
}

func TestCheckPanicClassificationAndFrames(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Chdir(t.TempDir())

	t.Run("distinct_frames", func(t *testing.T) {
		tb := &recordingTB{name: "frames"}
		var checked bool
		rapid.Check(tb, func(rt *rapid.T) {
			if checked {
				return
			}
			checked = true
			cases := []struct {
				name      string
				trigger   func()
				wantKind  panicKind
				wantFrame string
			}{
				{
					name:      "skip",
					trigger:   func() { rt.Skip("skip probe") },
					wantKind:  panicInvalidData,
					wantFrame: "repanicInvalidData",
				},
				{
					name:      "fatal",
					trigger:   func() { rt.FailNow() },
					wantKind:  panicStopTest,
					wantFrame: "repanicStopTest",
				},
				{
					name:      "unexpected",
					trigger:   func() { panic("boom") },
					wantKind:  panicUnexpected,
					wantFrame: "repanicUnexpected",
				},
			}
			for _, tc := range cases {
				var (
					got   any
					stack string
				)
				func() {
					defer func() {
						if r := recover(); r != nil {
							got = r
							stack = string(debug.Stack())
						}
					}()
					runBubble(t, rt, func(*testing.T) {
						tc.trigger()
					})
				}()
				if got == nil {
					t.Errorf("%s: expected re-panic, got nil", tc.name)
					continue
				}
				if kind := classifyPanic(got); kind != tc.wantKind {
					t.Errorf("%s: classifyPanic(%T) = %v, want %v", tc.name, got, kind, tc.wantKind)
				}
				if !strings.Contains(stack, tc.wantFrame) {
					t.Errorf("%s: stack missing %s:\n%s", tc.name, tc.wantFrame, stack)
				}
			}
		})
	})

	t.Run("top_level_skip", func(t *testing.T) {
		tb := &recordingTB{name: "skip"}
		check(t, tb, func(_ *testing.T, rt *rapid.T) {
			if rapid.Bool().Draw(rt, "skip") {
				rt.Skip("filtered")
			}
		})
		joined := strings.Join(tb.logs, "\n")
		if tb.failed {
			t.Fatalf("unexpected failure on top-level rt.Skip: %s", joined)
		}
		if strings.Contains(joined, "panic inside synctest bubble:") {
			t.Fatalf("rt.Skip was logged as an unexpected panic: %s", joined)
		}
	})

	t.Run("unexpected_panic_logs_stack", func(t *testing.T) {
		tb := &recordingTB{name: "boom"}
		check(t, tb, func(bt *testing.T, _ *rapid.T) {
			stop := make(chan struct{})
			bt.Cleanup(func() { close(stop) })
			go func() { <-stop }()
			synctest.Wait()
			panic("boom")
		})
		joined := strings.Join(tb.logs, "\n")
		if !tb.failed {
			t.Fatalf("expected failure on panic, logs: %s", joined)
		}
		if !strings.Contains(joined, "panic inside synctest bubble: boom") {
			t.Fatalf("missing logged stack for unexpected panic: %s", joined)
		}
	})

	t.Run("shrink_stays_on_fatal_not_panic", func(t *testing.T) {
		if configuredRapidChecks() < 20 {
			return
		}
		tb := &recordingTB{name: "separate"}
		var firstKind, lastKind string
		var lastN int
		check(t, tb, func(_ *testing.T, rt *rapid.T) {
			n := rapid.IntRange(0, 1000).Draw(rt, "n")
			if n == 0 {
				if firstKind == "" {
					firstKind = "panic"
				}
				lastKind = "panic"
				lastN = n
				panic("zero-boom")
			}
			if n >= 10 {
				if firstKind == "" {
					firstKind = "fatal"
				}
				lastKind = "fatal"
				lastN = n
				rt.Fatalf("n=%d >= 10", n)
			}
		})
		joined := strings.Join(tb.logs, "\n")
		if !tb.failed {
			t.Fatalf("expected failure, logs: %s", joined)
		}
		// Whichever failure fired first, shrinking must stay on that kind and
		// stop at its own minimal witness (0 for panic, 10 for fatal).
		if lastKind != firstKind || (lastKind == "panic" && lastN != 0) || (lastKind == "fatal" && lastN != 10) {
			t.Fatalf("unexpected shrunk result first=%s last=%s n=%d (logs: %s)", firstKind, lastKind, lastN, joined)
		}
	})
}

type counterMachine struct {
	n int
}

func (m *counterMachine) Inc(*rapid.T) {
	m.n++
	time.Sleep(time.Millisecond)
	synctest.Wait()
}

func (m *counterMachine) Dec(rt *rapid.T) {
	if m.n == 0 {
		rt.Skip("already zero")
	}
	m.n--
}

func (m *counterMachine) Check(rt *rapid.T) {
	if m.n < 0 {
		rt.Fatalf("negative counter: %d", m.n)
	}
}

func TestRepeatWithSkip(t *testing.T) {
	defer goleak.VerifyNone(t)
	Repeat(t, func(*testing.T, *rapid.T) rapid.StateMachine {
		return &counterMachine{}
	})
}
