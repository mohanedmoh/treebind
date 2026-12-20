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
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// nudged runs a loop on the clock of the test, which is the system clock in a bubble of synctest, with a pull that says when it ran, and
// returns what the test needs to nudge it and to stop it.
type nudged struct {
	nudge chan struct{}
	stop  context.CancelFunc
	done  chan struct{}
	start time.Time

	mu    sync.Mutex
	pulls []time.Duration
	fail  func(n int) bool
	took  time.Duration
}

func startNudged(t *testing.T, o Options, settings ...func(*nudged)) *nudged {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	n := &nudged{nudge: make(chan struct{}, 1), stop: stop, done: make(chan struct{}), start: time.Now()}
	for _, set := range settings {
		set(n)
	}
	o.Nudge = n.nudge
	o.Random = func() float64 { return 0.5 }
	o.Pull = func(context.Context) bool {
		n.mu.Lock()
		n.pulls = append(n.pulls, time.Since(n.start))
		count, fail, took := len(n.pulls), n.fail, n.took
		n.mu.Unlock()
		time.Sleep(took)
		return fail != nil && fail(count)
	}
	go func() {
		defer close(n.done)
		if err := Run(ctx, o); err != nil {
			t.Errorf("Run = %v", err)
		}
	}()
	return n
}

// failing says which pulls fail, by their number from one, and taking how long each pull takes. They are settings that startNudged
// makes before it starts the loop: the goroutines of a bubble of synctest run beside the test until they all wait, so that the loop with
// a phase of nothing is already pulling when the test goes on, and a setting made after is made too late.
func failing(fail func(count int) bool) func(*nudged) {
	return func(n *nudged) { n.fail = fail }
}

func taking(d time.Duration) func(*nudged) {
	return func(n *nudged) { n.took = d }
}

func (n *nudged) signal() {
	select {
	case n.nudge <- struct{}{}:
	default:
	}
}

func (n *nudged) ended() {
	n.stop()
	<-n.done
}

func (n *nudged) pulled() []time.Duration {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.pulls)
}

func wantPulls(t *testing.T, got []time.Duration, want ...time.Duration) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("the pulls were at %v, want them at %v", got, want)
	}
}

// With a Nudge, the loop that has no scans pulls at the signal, and not at the end of the wait that the phase gave.
func TestANudgeCallsForAPullBeforeTheFirstWaitEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := startNudged(t, Options{Interval: time.Hour, Phase: 30 * time.Minute})
		time.Sleep(time.Minute)

		n.signal()
		synctest.Wait()

		wantPulls(t, n.pulled(), time.Minute)
		n.ended()
	})
}

// A pull that a nudge made is a pull like the others: the interval counts from its end, and a second nudge follows the floor and
// does not make two pulls close together.
func TestANudgeIsNotFollowedByAnotherPullSoonerThanTheFloor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := startNudged(t, Options{Interval: time.Hour, Phase: time.Hour, NudgeFloor: 10 * time.Second})
		time.Sleep(time.Minute)
		n.signal()
		synctest.Wait()
		time.Sleep(3 * time.Second)

		n.signal()
		synctest.Wait()
		wantPulls(t, n.pulled(), time.Minute)

		time.Sleep(10 * time.Second)
		synctest.Wait()

		wantPulls(t, n.pulled(), time.Minute, time.Minute+10*time.Second)
		n.ended()
	})
}

// The floor counts from the end of a pull, so that a pull that takes long is not followed at once.
func TestTheFloorOfANudgeCountsFromTheEndOfThePullBefore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := startNudged(t, Options{Interval: time.Hour, Phase: time.Hour, NudgeFloor: 10 * time.Second}, taking(8*time.Second))
		n.signal()
		synctest.Wait()
		time.Sleep(5 * time.Second)

		n.signal()
		synctest.Wait()
		time.Sleep(5 * time.Second)

		wantPulls(t, n.pulled(), 0)

		time.Sleep(8 * time.Second)
		synctest.Wait()

		wantPulls(t, n.pulled(), 0, 18*time.Second)
		n.ended()
	})
}

// Signals that come while the loop waits are one pull, and one that comes while a pull runs is seen after it, for a push that came
// after the pull had asked the host.
func TestNudgesThatComeTogetherAreOnePull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := startNudged(t, Options{Interval: time.Hour, Phase: time.Hour, NudgeFloor: 10 * time.Second})
		for range 5 {
			n.signal()
		}
		synctest.Wait()

		wantPulls(t, n.pulled(), 0)
		n.ended()
	})
}

func TestANudgeDuringAPullIsAPullAfterItsFloor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := startNudged(t, Options{Interval: time.Hour, Phase: time.Hour, NudgeFloor: 10 * time.Second}, taking(4*time.Second))
		n.signal()
		synctest.Wait()
		time.Sleep(time.Second)
		n.signal()
		time.Sleep(time.Minute)
		synctest.Wait()

		wantPulls(t, n.pulled(), 0, 14*time.Second)
		n.ended()
	})
}

// A host that is failing is asked again as the backoff says, and a nudge is no reason to ask sooner (R-19).
func TestANudgeDoesNotShortenTheWaitAfterAFailedPull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := startNudged(t, Options{Interval: time.Minute, Phase: 0, NudgeFloor: time.Second, MaxWait: time.Hour},
			failing(func(count int) bool { return count == 1 }))
		synctest.Wait()
		time.Sleep(time.Second)

		n.signal()
		synctest.Wait()

		wantPulls(t, n.pulled(), 0)
		// The wait after the failure is drawn between the interval and its double: 90 seconds with the random of the test.
		time.Sleep(88 * time.Second)
		synctest.Wait()
		wantPulls(t, n.pulled(), 0)
		time.Sleep(2 * time.Second)
		synctest.Wait()

		wantPulls(t, n.pulled(), 0, 90*time.Second)
		n.ended()
	})
}

// A pull that is due sooner than the floor is not made later because a nudge came.
func TestANudgeDoesNotPutOffAPullThatIsDueSooner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := startNudged(t, Options{Interval: 5 * time.Second, Phase: 0, NudgeFloor: time.Minute})
		synctest.Wait()
		time.Sleep(time.Second)

		n.signal()
		synctest.Wait()
		time.Sleep(10 * time.Second)
		synctest.Wait()

		pulls := n.pulled()
		if len(pulls) < 2 || pulls[1] != 5*time.Second {
			t.Errorf("the pulls were at %v, want the second at the end of the interval, 5s", pulls)
		}
		n.ended()
	})
}

func TestAClosedNudgeChannelEndsTheNudgesAndNotThePulls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := startNudged(t, Options{Interval: time.Minute, Phase: 0})
		close(n.nudge)
		synctest.Wait()
		time.Sleep(2 * time.Minute)
		synctest.Wait()

		if len(n.pulled()) < 2 {
			t.Errorf("the pulls were at %v, want the loop to go on at its interval", n.pulled())
		}
		n.ended()
	})
}

func TestAClosedNudgeChannelEndsTheNudgesAndNotThePullsInTheLoopThatHasScans(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := startNudged(t, Options{Interval: time.Minute, Phase: 0,
			Scan: func(context.Context, time.Time) time.Duration { return 0 }, ScanInterval: time.Hour})
		close(n.nudge)
		synctest.Wait()
		time.Sleep(2 * time.Minute)
		synctest.Wait()

		if len(n.pulled()) < 2 {
			t.Errorf("the pulls were at %v, want the loop to go on at its interval", n.pulled())
		}
		n.ended()
	})
}

// A loop that is given no floor has the default one, and not none.
func TestANudgeFollowsTheDefaultFloorWhenNoneIsSet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := startNudged(t, Options{Interval: time.Hour, Phase: 0})
		synctest.Wait()
		time.Sleep(3 * time.Second)

		n.signal()
		synctest.Wait()
		wantPulls(t, n.pulled(), 0)

		time.Sleep(DefaultNudgeFloor)
		synctest.Wait()

		wantPulls(t, n.pulled(), 0, DefaultNudgeFloor)
		n.ended()
	})
}

// The loop that has scans takes a nudge the same way.
func TestANudgeCallsForAPullInTheLoopThatHasScans(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var scans atomic.Int32
		n := startNudged(t, Options{Interval: time.Hour, Phase: time.Hour, NudgeFloor: 10 * time.Second,
			Scan: func(context.Context, time.Time) time.Duration { scans.Add(1); return 0 }, ScanInterval: time.Minute})
		time.Sleep(5 * time.Second)

		n.signal()
		synctest.Wait()

		wantPulls(t, n.pulled(), 5*time.Second)
		if scans.Load() == 0 {
			t.Error("the loop did not scan")
		}
		time.Sleep(2 * time.Second)
		n.signal()
		synctest.Wait()
		wantPulls(t, n.pulled(), 5*time.Second)
		time.Sleep(10 * time.Second)
		synctest.Wait()

		wantPulls(t, n.pulled(), 5*time.Second, 15*time.Second)
		n.ended()
	})
}

func TestANudgeDoesNotShortenTheWaitAfterAFailedPullInTheLoopThatHasScans(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := startNudged(t, Options{Interval: time.Minute, Phase: 0, NudgeFloor: time.Second, MaxWait: time.Hour,
			Scan: func(context.Context, time.Time) time.Duration { return 0 }, ScanInterval: time.Hour},
			failing(func(count int) bool { return count == 1 }))
		synctest.Wait()
		time.Sleep(time.Second)

		n.signal()
		synctest.Wait()

		wantPulls(t, n.pulled(), 0)
		time.Sleep(2 * time.Minute)
		synctest.Wait()

		pulls := n.pulled()
		if len(pulls) < 2 || pulls[1] != 90*time.Second {
			t.Errorf("the pulls were at %v, want the second after the backoff, 90s", pulls)
		}
		n.ended()
	})
}

func TestANudgeNeedsAClockThatSaysWhatTimeItIs(t *testing.T) {
	err := Run(t.Context(), Options{Interval: time.Minute, Pull: func(context.Context) bool { return false },
		Nudge: make(chan struct{}), Clock: onlyAfter{}})
	if err == nil {
		t.Error("Run = nil, want a refusal: the floor of a nudge needs the time")
	}
}

type onlyAfter struct{}

func (onlyAfter) After(d time.Duration) <-chan time.Time { return time.After(d) }
