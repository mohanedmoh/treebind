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

// Package syncloop decides when the agent pulls (docs/adr/0024). It is a schedule and a loop and
// knows nothing about Git: what a pull is, and whether it failed, are given to it.
//
// A pull comes every interval, give or take 20%, so that the agents of many Treebinds that started
// together drift apart and do not ask one Git host at the same moment (R-19). The first pull waits a
// phase that comes from a hash of the namespace and the name of the Treebind, so that they do not
// start together either. After a pull that failed the wait grows: it is drawn at random between the
// interval and a ceiling that doubles with each failure in a row, up to ten minutes, and goes back to
// the interval at the first pull that did not fail.
//
// The loop runs one pull at a time and waits for it. That is the whole of the cap on what one agent
// asks of a Git host: it never has two operations that ask the repository running at once, and a
// push that comes later is made in the same loop and not beside it.
//
// A loop that is given a scan for local changes (#34, docs/adr/0029) has a second kind of turn, in the
// same loop and so never beside a pull. The first scan is at once, and the next is a scan interval
// after the end of the one before, or sooner: when the scan says that a file settles before that, at
// the time it does, and when an event of the file system calls for one, after a short gap that keeps
// a program that writes a great deal from being scanned all the time. A pull and a scan that are due
// together are taken pull first. Scans are local, so they have no jitter and no backoff.
//
// A loop that is given a Nudge pulls early when the signal comes, which is how a webhook of the Git host is heard (docs/adr/0087).
// The pull is the same pull, made sooner than its time: it is not made sooner than a floor after the end of the pull before, and it is
// not made sooner at all while the pulls are failing, so that a Git host that is failing is asked as the backoff says and not as
// often as it is told that something changed (R-19). Signals that come together are one pull.
//
// A loop that is given a Floor waits no less than it between two pulls, give or take the jitter: it is how the operator holds the
// agents of many Treebinds to a budget of one Git host (docs/adr/0091). The floor is read again while the loop waits, at least
// every Recheck, so that a floor that falls is not waited out.
//
// A loop that is given an Errand has one more kind of turn, whose time the caller says: it is for what a pull left to be done, as
// telling the application of it, that is tried again on a schedule of its own (docs/adr/0093). It is in the loop, and so never beside
// a pull that writes files.
package syncloop

import (
	"context"
	"errors"
	"hash/fnv"
	"math/rand/v2"
	"time"
)

const (
	// JitterFraction is how far the interval is moved either way: a wait is between 80% and 120% of it.
	JitterFraction = 0.2

	// DefaultMaxWait is the longest wait after a failed pull.
	DefaultMaxWait = 10 * time.Minute

	// DefaultScanInterval is the longest wait between two scans for local changes, which is how long a
	// change that the events of the file system did not tell takes to be found. A scan is one call of
	// Git that lists what differs, and the time it takes grows with the number of files.
	DefaultScanInterval = 30 * time.Second

	// DefaultScanGap is the shortest time from the end of a scan to the next one that an event calls for.
	DefaultScanGap = time.Second

	// DefaultNudgeFloor is the shortest time from the end of a pull to the next one that a nudge calls for.
	DefaultNudgeFloor = 10 * time.Second

	// DefaultRecheck is the longest single wait of a loop that has a Floor: a floor that falls is seen within it.
	DefaultRecheck = time.Minute
)

// Clock is where the loop gets its waits. A test gives its own, so that no test waits.
type Clock interface {
	// After returns a channel that delivers once d has passed.
	After(d time.Duration) <-chan time.Time
}

// WallClock is a Clock that also says what time it is. A loop that has scans needs one, to tell how long
// is left of a wait that an event cut short.
type WallClock interface {
	Clock
	// Now is the time on the clock.
	Now() time.Time
}

type systemClock struct{}

func (systemClock) After(d time.Duration) <-chan time.Time { return time.After(d) }
func (systemClock) Now() time.Time                         { return time.Now() }

// Options say how often to pull and what a pull is.
type Options struct {
	// Interval is how often to pull while pulls do not fail. It has to be positive.
	Interval time.Duration
	// Phase is how long to wait before the first pull: Phase of the namespace and the name.
	Phase time.Duration
	// MaxWait is the longest wait after a failed pull. DefaultMaxWait when it is zero.
	MaxWait time.Duration
	// Clock is the system clock when nil.
	Clock Clock
	// Random returns a number from 0 up to but not including 1, for the jitter. It is the random
	// source of the process when nil. The jitter is for spreading the load, and is not secret.
	Random func() float64
	// Pull runs one pull, and says whether it failed in a way that a longer wait is for: the
	// repository did not answer, or the volume did not let it write. A pull that found something
	// that a person has to put right, and that the repository answered, did not fail in this sense.
	// It is called again when its context is not done, whatever it returned.
	Pull func(ctx context.Context) (failed bool)

	// Scan, when it is set, is a turn of the loop beside the pull: it looks for local changes, at the time
	// now, which is the time on the clock when the scan began, and says how long until a change that it
	// found settles, or zero when none is waiting. That is when the next scan is due, if it is sooner
	// than a scan interval. A loop with a Scan needs a Clock that is a WallClock.
	Scan func(ctx context.Context, now time.Time) (next time.Duration)
	// ScanInterval is the longest wait between two scans. DefaultScanInterval when it is zero.
	ScanInterval time.Duration
	// ScanWait, when it is set and says more than zero, is the wait from the end of a scan to the next in place of
	// ScanInterval: it is asked after each scan.
	ScanWait func() time.Duration
	// Soon, when it is set, delivers a signal when something that is no event of the file system, as a commit that a pull made
	// and that waits for a push, calls for a scan sooner than the wait. It is treated as Wake is, and a signal that comes while a
	// turn runs is seen before the next wait.
	Soon <-chan struct{}
	// ScanGap is the shortest time from the end of a scan to the next one that an event calls for.
	// DefaultScanGap when it is zero.
	ScanGap time.Duration
	// Wake delivers a signal when something may have changed, which calls for a scan sooner than the
	// interval. It can be nil, and the loop does without it when it is closed.
	Wake <-chan struct{}

	// Nudge, when it is set, delivers a signal that the repository changed, which calls for a pull sooner than the wait: at once, or
	// when NudgeFloor has passed since the end of the last pull. It does nothing after a pull that failed, whose wait is the
	// backoff, and it can only make a pull sooner. A loop with a Nudge needs a Clock that is a WallClock. A closed channel ends the
	// nudges and not the pulls.
	Nudge <-chan struct{}
	// NudgeFloor is the shortest time from the end of a pull to the next that a nudge calls for. DefaultNudgeFloor when it is zero.
	NudgeFloor time.Duration

	// Floor, when it is set and says more than the Interval, is the wait between two pulls in its place: the wait after a pull
	// that did not fail is Floor moved by the jitter, and the wait after failures grows from it, once a pull has not failed.
	// Until then the failures are tried again from the Interval, so that a start that cannot reach the repository yet does not
	// wait out a long floor. A nudge does not bring a pull closer to the one before than the floor. It does not move the first
	// pull, which comes at the Phase. It is called again at each wake of the loop, so it has to be cheap. A loop with a Floor
	// needs a Clock that is a WallClock.
	Floor func() time.Duration
	// Recheck is the longest single wait while there is a Floor. DefaultRecheck when it is zero.
	Recheck time.Duration

	// Errand, when it is set, is a turn of the loop for something that a pull left to be done and that is tried again sooner than the
	// next pull, and ErrandAt is when it is due, or the zero time when there is nothing to do. ErrandAt is called at each wake of the
	// loop, so it has to be cheap, and after each turn, so that a pull or an errand can set the next. It is a time on the Clock, which
	// has to be a WallClock.
	Errand   func(ctx context.Context)
	ErrandAt func() time.Time

	// Beat is called before each wait with how long the wait is, so that whatever watches the loop knows
	// how long it is until the loop is heard from again (docs/adr/0030). It is called again, with a new
	// length, when an event ends a wait sooner and the loop waits for the rest. It can be nil. The turns
	// themselves, a pull and a scan, say how long they take in the calls that they make.
	Beat func(wait time.Duration)
}

// Run pulls until ctx is done, which is when it returns nil. It returns an error only for options that
// cannot work, and then it has not pulled.
func Run(ctx context.Context, o Options) error {
	if o.Interval <= 0 {
		return errors.New("syncloop: the interval must be positive")
	}
	if o.Pull == nil {
		return errors.New("syncloop: there is no pull to run")
	}
	if o.MaxWait <= 0 {
		o.MaxWait = DefaultMaxWait
	}
	if o.Clock == nil {
		o.Clock = systemClock{}
	}
	if o.Random == nil {
		o.Random = rand.Float64
	}
	if o.Beat == nil {
		o.Beat = func(time.Duration) {}
	}
	if o.NudgeFloor <= 0 {
		o.NudgeFloor = DefaultNudgeFloor
	}
	if o.Recheck <= 0 {
		o.Recheck = DefaultRecheck
	}
	if o.Errand != nil && o.ErrandAt == nil {
		return errors.New("syncloop: there is no time for the errand")
	}
	if o.Scan != nil {
		return runWithScans(ctx, o)
	}
	if o.Nudge != nil || o.Floor != nil || o.Errand != nil {
		return runTimed(ctx, o)
	}

	wait := o.Phase
	failures := 0
	for {
		o.Beat(wait)
		select {
		case <-ctx.Done():
			return nil
		case <-o.Clock.After(wait):
		}
		// A wait that has passed and a stop that has come are both ready at times, and the stop wins.
		if ctx.Err() != nil {
			return nil
		}
		failed := o.Pull(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if failed {
			failures++
		} else {
			failures = 0
		}
		wait = Next(o.Interval, o.MaxWait, failures, o.Random())
	}
}

// runTimed is Run for a loop that has no scans and has a Nudge, a Floor or an Errand: each wait is until a time that may change while
// the loop waits, because a signal brings it forward or the floor moves it, or is until the errand.
func runTimed(ctx context.Context, o Options) error {
	clock, ok := o.Clock.(WallClock)
	if !ok {
		return errors.New("syncloop: a loop with a nudge, a floor or an errand needs a clock that has Now")
	}
	pulls := &schedule{o: &o, start: clock.Now()}
	nudge := o.Nudge
	for {
		now := clock.Now()
		wait := o.capped(max(earliest(pulls.due(), o.errandAt()).Sub(now), 0))
		o.Beat(wait)
		select {
		case <-ctx.Done():
			return nil
		case <-clock.After(wait):
		case _, open := <-nudge:
			if !open {
				nudge = nil
				continue
			}
			pulls.nudge(now)
			continue
		}
		// A wait that has passed and a stop that has come are both ready at times, and the stop wins.
		if ctx.Err() != nil {
			return nil
		}
		// No turn is due when the wait was a part of the wait for the pull, or the floor rose while it passed.
		switch turnAt(clock.Now(), pulls.due(), o.errandAt(), time.Time{}) {
		case pullTurn:
			failed := o.Pull(ctx)
			if ctx.Err() != nil {
				return nil
			}
			pulls.ran(clock.Now(), failed)
		case errandTurn:
			o.Errand(ctx)
			if ctx.Err() != nil {
				return nil
			}
		}
	}
}

// turn is a kind of turn of the loop.
type turn int

const (
	noTurn turn = iota
	pullTurn
	errandTurn
	scanTurn
)

// turnAt is the turn that is to be taken at now: of the ones that are due the one that was due first, so that none waits for ever
// behind another, and of the ones that are due together the pull, which may bring what the others are about, then the errand, then the
// scan. The zero time is a turn that is not due.
func turnAt(now, pullAt, errandAt, scanAt time.Time) turn {
	taken, takenAt := noTurn, time.Time{}
	for _, candidate := range []struct {
		turn turn
		at   time.Time
	}{{pullTurn, pullAt}, {errandTurn, errandAt}, {scanTurn, scanAt}} {
		if candidate.at.IsZero() || candidate.at.After(now) {
			continue
		}
		if taken == noTurn || candidate.at.Before(takenAt) {
			taken, takenAt = candidate.turn, candidate.at
		}
	}
	return taken
}

// errandAt is when the errand is due, and the zero time when there is none.
func (o *Options) errandAt() time.Time {
	if o.Errand == nil {
		return time.Time{}
	}
	return o.ErrandAt()
}

// earliest is the earlier of the time at and those of the others that are not zero.
func earliest(at time.Time, others ...time.Time) time.Time {
	for _, other := range others {
		if !other.IsZero() && other.Before(at) {
			at = other
		}
	}
	return at
}

// capped is a wait that is no longer than the loop may go without reading the floor again.
func (o *Options) capped(wait time.Duration) time.Duration {
	if o.Floor == nil {
		return wait
	}
	return min(wait, o.Recheck)
}

// schedule says when the next pull of a loop that is timed is due.
type schedule struct {
	o *Options
	// start is when the loop began: the first pull is due a phase after it.
	start time.Time
	// lastEnd is when the last pull ended, and zero before the first. failures is how many failed in a row, and draw is the
	// random number of the wait after the last one.
	lastEnd  time.Time
	failures int
	draw     float64
	// answered says that a pull has not failed since the loop began, so that the floor holds for the failures that follow.
	answered bool
	// nudged is when the first nudge since the last pull came that asks for a pull, and zero when none did.
	nudged time.Time
}

// due is when the next pull is, from what the floor says now: a wait after the end of the last pull, or, after a nudge, the
// sooner time that it calls for, which is when it came, or, when the last pull ended less than the floor of a nudge or the
// floor of the operator ago, the end of the longer of the two.
func (s *schedule) due() time.Time {
	var floor time.Duration
	if s.o.Floor != nil {
		floor = s.o.Floor()
	}
	at := s.start.Add(s.o.Phase)
	if !s.lastEnd.IsZero() {
		// Every pull so far has failed when none has been answered, and the floor does not hold back the retries of a start.
		between := s.o.Interval
		if s.answered {
			between = max(between, floor)
		}
		at = s.lastEnd.Add(Next(between, s.o.MaxWait, s.failures, s.draw))
	}
	if s.nudged.IsZero() {
		return at
	}
	early := s.nudged
	if !s.lastEnd.IsZero() {
		if ends := s.lastEnd.Add(max(s.o.NudgeFloor, floor)); ends.After(early) {
			early = ends
		}
	}
	if early.Before(at) {
		return early
	}
	return at
}

// nudge takes a signal that came at now. After a pull that failed it does nothing: the wait is the backoff.
func (s *schedule) nudge(now time.Time) {
	if s.failures == 0 && s.nudged.IsZero() {
		s.nudged = now
	}
}

// ran takes the end of a pull: the wait after it is drawn now, and a nudge that came before it is answered by it.
func (s *schedule) ran(end time.Time, failed bool) {
	if failed {
		s.failures++
	} else {
		s.failures, s.answered = 0, true
	}
	s.lastEnd, s.draw, s.nudged = end, s.o.Random(), time.Time{}
}

// Next returns how long to wait before the next pull, after the number of pulls that failed in a row,
// which is zero after one that did not. random is a number from 0 up to but not including 1.
func Next(interval, maxWait time.Duration, failures int, random float64) time.Duration {
	if failures <= 0 {
		return Jitter(interval, random)
	}
	return Backoff(interval, maxWait, failures, random)
}

// Jitter moves the interval by up to JitterFraction either way: by the most downwards when random is 0,
// and almost by the most upwards when it is just below 1.
func Jitter(interval time.Duration, random float64) time.Duration {
	return time.Duration(float64(interval) * (1 + JitterFraction*(2*random-1)))
}

// Backoff is the wait after the given number of failed pulls in a row, which is one or more. It is
// drawn over the whole length between the interval and a ceiling that is the interval doubled once
// for each failure, up to maxWait. A failing pull is not asked again sooner than the interval, and
// agents that fail together are not asked again together. An interval that is longer than maxWait has
// no room to grow, and is the wait, moved by the jitter as every other is: a failure does not make it
// shorter.
func Backoff(interval, maxWait time.Duration, failures int, random float64) time.Duration {
	ceiling := interval
	for range failures {
		if ceiling >= maxWait {
			break
		}
		ceiling *= 2
	}
	ceiling = max(interval, min(ceiling, maxWait))
	if ceiling == interval {
		return Jitter(interval, random)
	}
	return interval + time.Duration(random*float64(ceiling-interval))
}

// Phase is how long the first pull of a Treebind waits: a point in the interval that comes from a
// hash of its namespace and name, the same at every start of its agent, and different for different
// Treebinds, so that agents that start together do not pull together.
func Phase(namespace, name string, interval time.Duration) time.Duration {
	if interval <= 0 {
		return 0
	}
	h := fnv.New64a()
	// The separator is not allowed in a namespace or in a name, so that two pairs do not make one string.
	_, _ = h.Write([]byte(namespace + "/" + name))
	return time.Duration(h.Sum64() % uint64(interval))
}

// runWithScans is Run for a loop that has scans. Each kind of turn has the time it is due, and the loop
// waits for the earliest of them, or for an event, which may make the scan due sooner.
func runWithScans(ctx context.Context, o Options) error {
	clock, ok := o.Clock.(WallClock)
	if !ok {
		return errors.New("syncloop: a loop with scans needs a clock that has Now")
	}
	if o.ScanInterval <= 0 {
		o.ScanInterval = DefaultScanInterval
	}
	if o.ScanGap <= 0 {
		o.ScanGap = DefaultScanGap
	}

	now := clock.Now()
	pulls := &schedule{o: &o, start: now}
	scanAt := now
	var lastScanEnd time.Time
	wake, soon, nudge := o.Wake, o.Soon, o.Nudge
	// soonest makes the scan due at the gap after the last one, or at once when that is past, if that is sooner than it was due.
	soonest := func(now time.Time) {
		at := now
		if gapEnds := lastScanEnd.Add(o.ScanGap); gapEnds.After(at) {
			at = gapEnds
		}
		if at.Before(scanAt) {
			scanAt = at
		}
	}
	for {
		now = clock.Now()
		// A signal that a turn gave is seen before the wait that follows it is made.
		for pending := soon != nil; pending; {
			select {
			case _, open := <-soon:
				if !open {
					soon, pending = nil, false
					continue
				}
				soonest(now)
			default:
				pending = false
			}
		}
		wait := o.capped(max(earliest(pulls.due(), o.errandAt(), scanAt).Sub(now), 0))
		o.Beat(wait)
		select {
		case <-ctx.Done():
			return nil
		case <-clock.After(wait):
		case _, open := <-wake:
			if !open {
				wake = nil
				continue
			}
			// Something may have changed: scan once the gap since the last scan has passed, if that is
			// sooner than the scan was due. The events that come meanwhile are one scan.
			soonest(now)
			continue
		case _, open := <-soon:
			if !open {
				soon = nil
				continue
			}
			soonest(now)
			continue
		case _, open := <-nudge:
			if !open {
				nudge = nil
				continue
			}
			pulls.nudge(now)
			continue
		}
		// A wait that has passed and a stop that has come are both ready at times, and the stop wins.
		if ctx.Err() != nil {
			return nil
		}

		now = clock.Now()
		switch turnAt(now, pulls.due(), o.errandAt(), scanAt) {
		case pullTurn:
			failed := o.Pull(ctx)
			if ctx.Err() != nil {
				return nil
			}
			pulls.ran(clock.Now(), failed)
		case errandTurn:
			o.Errand(ctx)
			if ctx.Err() != nil {
				return nil
			}
		case scanTurn:
			started := now
			next := o.Scan(ctx, started)
			if ctx.Err() != nil {
				return nil
			}
			lastScanEnd = clock.Now()
			scanAt = scanDueAfter(o, started, lastScanEnd, next)
		}
	}
}

// scanDueAfter is when the scan that follows one is due: the scan began at started and ended at ended, and asked to be
// followed at next after it began, which is zero when nothing waits to settle.
func scanDueAfter(o Options, started, ended time.Time, next time.Duration) time.Time {
	every := o.ScanInterval
	if o.ScanWait != nil {
		if asked := o.ScanWait(); asked > 0 {
			every = asked
		}
	}
	due := ended.Add(every)
	if settles := started.Add(next); next > 0 && settles.Before(due) {
		// The file settles when the scan began plus next. A scan of a large tree can end after that, and
		// scans that follow one another with nothing between them are all that the tree would do, so
		// the next is not sooner than the gap after the end of this one.
		due = settles
		if floor := ended.Add(o.ScanGap); due.Before(floor) {
			due = floor
		}
	}
	return due
}
