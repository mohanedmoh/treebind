/*
Copyright The Treebind Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package syncloop

import (
	"context"
	"testing"
	"time"
)

// errands is an errand of a test: it is due at the given seconds after the loop began, one after the other, and is not due any more
// when it has none left.
type errands struct {
	due []int
}

func (e *errands) at() time.Time {
	if len(e.due) == 0 {
		return time.Time{}
	}
	return epoch.Add(time.Duration(e.due[0]) * time.Second)
}

// withErrand gives the options an errand that is due at the seconds, and records its turns.
func (r *turns) withErrand(o *Options, due ...int) *errands {
	e := &errands{due: due}
	o.ErrandAt = e.at
	o.Errand = func(context.Context) {
		e.due = e.due[1:]
		r.record("errand")
	}
	return e
}

// both runs a test for the loop that has scans and for the one that has none.
func both(t *testing.T, run func(t *testing.T, scans bool)) {
	t.Helper()
	t.Run("with scans", func(t *testing.T) { run(t, true) })
	t.Run("without scans", func(t *testing.T) { run(t, false) })
}

// only is the options without the scans, or with scans that are so far apart that the first, at once, is the only one.
func (r *turns) only(scans bool) Options {
	o := r.options()
	o.ScanInterval = 1000 * time.Hour
	if !scans {
		o.Scan = nil
	}
	return o
}

// after is the turns that are wanted, behind the first scan of a loop that has scans.
func after(scans bool, want ...string) []string {
	if scans {
		return append([]string{"scan@0"}, want...)
	}
	return want
}

func TestAnErrandRunsWhenItIsDueAndAgainWhenItSaysSo(t *testing.T) {
	both(t, func(t *testing.T, scans bool) {
		r, ctx := newTurns(len(after(scans, "", "", "", "")))
		o := r.only(scans)
		o.Interval, o.Phase = time.Minute, 50*time.Second
		r.withErrand(&o, 10, 30, 90)

		if err := Run(ctx, o); err != nil {
			t.Fatal(err)
		}
		// The pull comes when it would without the errand, and a time that comes after it is waited for as well.
		wantTurns(t, r, after(scans, "errand@10", "errand@30", "pull@50", "errand@90")...)
	})
}

func TestAnErrandThatIsNotDueDoesNotRunAndDoesNotKeepTheLoopAwake(t *testing.T) {
	both(t, func(t *testing.T, scans bool) {
		r, ctx := newTurns(len(after(scans, "", "")))
		o := r.only(scans)
		o.Interval, o.Phase = time.Minute, 50*time.Second
		r.withErrand(&o)

		if err := Run(ctx, o); err != nil {
			t.Fatal(err)
		}
		wantTurns(t, r, after(scans, "pull@50", "pull@110")...)
		if n := len(r.clock.waits); n != len(after(scans, "", "")) {
			t.Errorf("waited %d times, %v, want one wait for each turn", n, r.clock.waits)
		}
	})
}

// A pull may leave an errand, which is why the time is asked again after every turn.
func TestAnErrandThatAPullLeavesIsDueWhenThePullSays(t *testing.T) {
	both(t, func(t *testing.T, scans bool) {
		r, ctx := newTurns(len(after(scans, "", "", "")))
		o := r.only(scans)
		o.Interval, o.Phase = time.Minute, 50*time.Second
		e := r.withErrand(&o)
		pull := o.Pull
		o.Pull = func(ctx context.Context) bool {
			if r.clock.elapsed() == 50 {
				e.due = []int{60}
			}
			return pull(ctx)
		}

		if err := Run(ctx, o); err != nil {
			t.Fatal(err)
		}
		wantTurns(t, r, after(scans, "pull@50", "errand@60", "pull@110")...)
	})
}

// A pull can bring what the errand is about, so that one errand does for both.
func TestAPullThatIsDueWithAnErrandIsTakenFirst(t *testing.T) {
	both(t, func(t *testing.T, scans bool) {
		r, ctx := newTurns(len(after(scans, "", "")))
		o := r.only(scans)
		o.Phase = 50 * time.Second
		r.withErrand(&o, 50)

		if err := Run(ctx, o); err != nil {
			t.Fatal(err)
		}
		wantTurns(t, r, after(scans, "pull@50", "errand@50")...)
	})
}

// Each kind of turn gets its turn when the ones before it took so long that all of them are overdue.
func TestAnErrandThatIsOverdueIsTakenInTheOrderOfTheTimes(t *testing.T) {
	r, ctx := newTurns(6)
	o := r.options()
	o.Interval, o.Phase, o.ScanInterval = time.Hour, 30*time.Second, 40*time.Second
	r.withErrand(&o, 5, 20)
	errand := o.Errand
	o.Errand = func(ctx context.Context) {
		errand(ctx)
		if r.clock.elapsed() == 5 {
			r.clock.now = r.clock.now.Add(45 * time.Second)
		}
	}

	if err := Run(ctx, o); err != nil {
		t.Fatal(err)
	}
	// The errand of 5 took until 50, when one that was due at 20, the pull of 30 and the scan of 40 are overdue.
	wantTurns(t, r, "scan@0", "errand@5", "errand@50", "pull@50", "scan@50", "scan@90")
}

func TestAnErrandThatIsDueAtTheStartIsTheFirstTurnAndAStopDuringItEndsTheLoop(t *testing.T) {
	both(t, func(t *testing.T, scans bool) {
		r, ctx := newTurns(1)
		o := r.only(scans)
		// What an agent before this one left is due at the start, before the first pull and the first scan.
		r.withErrand(&o, 0, 0)

		if err := Run(ctx, o); err != nil {
			t.Fatal(err)
		}
		wantTurns(t, r, "errand@0")
	})
}

func TestAnErrandNeedsATimeAndAClockThatSaysWhatTimeItIs(t *testing.T) {
	// The loop of options that are not refused ends at once.
	stopped, stop := context.WithCancel(context.Background())
	stop()
	pull := func(context.Context) bool { return false }
	errand := func(context.Context) {}
	at := func() time.Time { return time.Time{} }
	for name, o := range map[string]Options{
		"a clock without Now": {Interval: time.Hour, Pull: pull, Errand: errand, ErrandAt: at, Clock: onlyAfter{}},
		"no time":             {Interval: time.Hour, Pull: pull, Errand: errand},
	} {
		if err := Run(stopped, o); err == nil {
			t.Errorf("%s: Run = nil, want an error", name)
		}
	}
}
