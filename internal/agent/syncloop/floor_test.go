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
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// floored runs a loop with a floor on a tickClock until it has pulled count times, and returns when it pulled, in
// seconds since it began, and the longest wait that it asked for. floor says the floor at a time, and fails says which
// pulls fail, by their number from one; both can be nil.
func floored(t *testing.T, o Options, count int, floor func(elapsed int) time.Duration, fails ...int) ([]int, time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	clock := newTickClock()
	var pulls []int
	if o.Interval == 0 {
		o.Interval = interval
	}
	if o.Phase == 0 {
		o.Phase = 10 * time.Second
	}
	if o.Random == nil {
		o.Random = func() float64 { return 0.5 }
	}
	o.Clock = clock
	o.Floor = func() time.Duration { return floor(clock.elapsed()) }
	o.Pull = func(context.Context) bool {
		pulls = append(pulls, clock.elapsed())
		if len(pulls) == count {
			cancel()
		}
		return slices.Contains(fails, len(pulls))
	}
	if err := Run(ctx, o); err != nil {
		t.Fatal(err)
	}
	var longest time.Duration
	for _, wait := range clock.waits {
		longest = max(longest, wait)
	}
	return pulls, longest
}

func always(floor time.Duration) func(int) time.Duration {
	return func(int) time.Duration { return floor }
}

func wantAt(t *testing.T, got []int, want ...int) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("the pulls were at %v, want them at %v", got, want)
	}
}

func TestAFloorLengthensTheWaitAndKeepsItsJitter(t *testing.T) {
	pulls, _ := floored(t, Options{}, 3, always(100*time.Second))
	wantAt(t, pulls, 10, 110, 210)

	pulls, _ = floored(t, Options{Random: func() float64 { return 0 }}, 3, always(100*time.Second))
	wantAt(t, pulls, 10, 90, 170)
}

func TestAFloorBelowTheIntervalChangesNothing(t *testing.T) {
	for _, floor := range []time.Duration{5 * time.Second, 0, -time.Hour} {
		pulls, _ := floored(t, Options{}, 3, always(floor))
		wantAt(t, pulls, 10, 40, 70)
	}
}

func TestTheFirstPullIsNotFloored(t *testing.T) {
	pulls, _ := floored(t, Options{}, 1, always(time.Hour))
	wantAt(t, pulls, 10)
}

func TestNoWaitIsLongerThanTheRecheckAndAWaitInPartsIsOneWait(t *testing.T) {
	pulls, longest := floored(t, Options{Interval: 5 * time.Minute}, 3, always(0))
	wantAt(t, pulls, 10, 310, 610)
	if longest != DefaultRecheck {
		t.Errorf("the longest wait was %v, want %v", longest, DefaultRecheck)
	}

	pulls, longest = floored(t, Options{Interval: 5 * time.Minute, Recheck: 7 * time.Second}, 2, always(0))
	wantAt(t, pulls, 10, 310)
	if longest != 7*time.Second {
		t.Errorf("the longest wait was %v, want the recheck of 7s", longest)
	}
}

func TestAFloorThatFallsIsSeenWithinTheRecheck(t *testing.T) {
	pulls, _ := floored(t, Options{}, 3, func(elapsed int) time.Duration {
		if elapsed < 600 {
			return time.Hour
		}
		return 0
	})
	wantAt(t, pulls, 10, 610, 640)
}

func TestAFloorThatRisesPutsOffAPullThatIsNotYetDue(t *testing.T) {
	pulls, _ := floored(t, Options{}, 2, func(elapsed int) time.Duration {
		if elapsed > 20 {
			return 300 * time.Second
		}
		return 0
	})
	wantAt(t, pulls, 10, 310)
}

func TestTheBackoffGrowsFromTheFloor(t *testing.T) {
	// The first pull fails: the wait after it is drawn between the floor and twice the floor, and the random source says half.
	pulls, _ := floored(t, Options{}, 3, always(100*time.Second), 1)
	wantAt(t, pulls, 10, 160, 260)
}

func TestAFloorHoldsBesideScans(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	clock := newTickClock()
	var pulls []int
	err := Run(ctx, Options{
		Interval: interval, Phase: 10 * time.Second, Clock: clock, Random: func() float64 { return 0.5 },
		Floor: func() time.Duration { return 100 * time.Second },
		Pull: func(context.Context) bool {
			pulls = append(pulls, clock.elapsed())
			if len(pulls) == 3 {
				cancel()
			}
			return false
		},
		Scan: func(context.Context, time.Time) time.Duration { return 0 },
	})
	if err != nil {
		t.Fatal(err)
	}
	wantAt(t, pulls, 10, 110, 210)
}

func TestAFloorNeedsAClockThatSaysWhatTimeItIs(t *testing.T) {
	err := Run(t.Context(), Options{
		Interval: interval, Clock: &recordingClock{}, Floor: func() time.Duration { return 0 },
		Pull: func(context.Context) bool { return false },
	})
	if err == nil {
		t.Error("Run took a floor with a clock that cannot say what time it is")
	}
}

// A nudge brings a pull forward, and not closer to the one before than the floor of the operator.
func TestANudgeDoesNotBringAPullCloserThanTheFloor(t *testing.T) {
	for _, scans := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			o := Options{Interval: time.Hour, Floor: func() time.Duration { return 100 * time.Second }}
			if scans {
				o.Scan = func(context.Context, time.Time) time.Duration { return 0 }
			}
			n := startNudged(t, o)
			time.Sleep(20 * time.Second)

			n.signal()
			time.Sleep(5 * time.Minute)
			synctest.Wait()

			wantPulls(t, n.pulled(), 0, 100*time.Second)
			n.ended()
		})
	}
}

// With a floor that has passed, a nudge pulls at once, as without one.
func TestANudgeAfterTheFloorPullsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := startNudged(t, Options{Interval: time.Hour, Floor: func() time.Duration { return 100 * time.Second }})
		time.Sleep(10 * time.Minute)

		n.signal()
		synctest.Wait()

		wantPulls(t, n.pulled(), 0, 10*time.Minute)
		n.ended()
	})
}
