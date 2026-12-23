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

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/agent/checkout"
	"github.com/treebind/treebind/internal/agent/commit"
	"github.com/treebind/treebind/internal/agent/gittest"
	"github.com/treebind/treebind/internal/agent/hook"
	"github.com/treebind/treebind/internal/agent/layout"
	"github.com/treebind/treebind/internal/agent/lock"
	"github.com/treebind/treebind/internal/agent/notify"
	"github.com/treebind/treebind/internal/agent/owed"
	"github.com/treebind/treebind/internal/agent/preflight"
	"github.com/treebind/treebind/internal/agent/pull"
	"github.com/treebind/treebind/internal/agent/scan"
	"github.com/treebind/treebind/internal/agent/status"
)

var errHookBoom = errors.New("boom")

// hookLog is what the hooks of a test were told, and in which order the hooks and the committer ran.
type hookLog struct {
	mu     sync.Mutex
	events []hook.Event
	order  []string
}

func (l *hookLog) add(event hook.Event, step string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
	l.order = append(l.order, step)
}

func (l *hookLog) told() []hook.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]hook.Event(nil), l.events...)
}

func (l *hookLog) steps() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.order...)
}

// withHook gives the agent a hook at a point, which says what it is told on the log and fails with errs, one error for each of its
// runs, and runs well when it has none left.
func withHook(point hook.Point, name string, log *hookLog, errs ...error) func(*Options) {
	return func(o *Options) {
		o.Hooks = &hook.Set{}
		var mu sync.Mutex
		if err := o.Hooks.Add(point, name, func(_ context.Context, event hook.Event) error {
			log.add(event, name)
			mu.Lock()
			defer mu.Unlock()
			if len(errs) == 0 {
				return nil
			}
			err := errs[0]
			errs = errs[1:]
			return err
		}); err != nil {
			panic(err)
		}
	}
}

// owingPuller is a puller that a test answers, and that keeps what the hooks are owed as the one of package pull does, from the results
// of the pulls: from the first commit that the hooks missed to the last. nothing makes the pulls change no file, owedErr is why what is
// owed cannot be told, and tellingErr and toldErr why it cannot be kept that it is about to be, and forgotten once it was.
type owingPuller struct {
	*fakePuller

	mu      sync.Mutex
	owed    *pull.Owed
	nothing bool
	owedErr error
	asked   int

	tellingErr, toldErr error
	// telling are the commits that the hooks were about to be run for.
	telling []string
}

func (p *owingPuller) Pull(ctx context.Context) (pull.Result, error) {
	result, err := p.fakePuller.Pull(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err == nil && !p.nothing && (result.Outcome == pull.Advanced || result.Outcome == pull.Resolved) {
		if p.owed == nil {
			p.owed = &pull.Owed{From: result.From}
		}
		p.owed.To, p.owed.Changed = result.To, append(p.owed.Changed, result.To[:4]+".json")
	}
	return result, err
}

func (p *owingPuller) Owed(context.Context) (pull.Owed, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked++
	if p.owedErr != nil || p.owed == nil {
		return pull.Owed{}, false, p.owedErr
	}
	run := *p.owed
	run.Commit = onTheHost(run.To)
	return run, true, nil
}

// onTheHost is the commit on the Git host that the commit of the checkout stands for, which is another one for a Treebind that syncs one
// directory of the repository.
func onTheHost(id string) string { return "aa" + id[2:] }

func (p *owingPuller) Waiting() bool { return p.stillOwed() }

func (p *owingPuller) Telling(tip string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.telling = append(p.telling, tip)
	return p.tellingErr
}

func (p *owingPuller) Told(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.toldErr == nil {
		p.owed = nil
	}
	return p.toldErr
}

func (p *owingPuller) changesNothing(nothing bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.nothing = nothing
}

func (p *owingPuller) stillOwed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.owed != nil
}

// hooked is an agent with a puller that a test answers, a hook of AfterPull, and a loop that takes a turn when the test says so.
type hooked struct {
	*running
	puller *owingPuller
	clock  *gatedWall
	// gate is the wait that the loop is in.
	gate wallGate
	log  *hookLog
	// ranAt is when each run of the hook was, after the start of the agent.
	ranAt []time.Duration
	dir   string
}

// startHooked starts the agent, whose pulls are the interval apart, and returns while it waits for its first turn. run is the hook.
func startHooked(t *testing.T, interval time.Duration, puller *owingPuller, run hook.Func) *hooked {
	t.Helper()
	puller.fakePuller = newFakePuller()
	h := &hooked{puller: puller, clock: newGatedWall(), log: &hookLog{}, dir: workTreeOfTheTests}
	h.running = start(t, func(o *Options) {
		withRepository(cloned)(o)
		o.Hooks = &hook.Set{}
		if err := o.Hooks.Add(hook.AfterPull, "import", func(ctx context.Context, event hook.Event) error {
			h.ranAt = append(h.ranAt, h.clock.Now().Sub(wallStart))
			h.log.add(event, "import")
			return run(ctx, event)
		}); err != nil {
			t.Error(err)
		}
		o.Config.SyncInterval = interval
		o.SyncClock, o.SyncRandom = h.clock, func() float64 { return 0.5 }
		o.NewPuller = func(asked pull.Options) (Puller, error) {
			if !asked.OweHooks {
				t.Error("the puller is made without OweHooks, and keeps nothing for the hooks")
			}
			return puller, nil
		}
	})
	h.gate = h.clock.wait(t)
	return h
}

// turn lets the loop take its next turn, and returns when it waits again, which is when the turn is in the report.
func (h *hooked) turn(t *testing.T) {
	t.Helper()
	h.gate.pass()
	h.gate = h.clock.wait(t)
}

// pull lets the loop take its turns until it has pulled, with the answer.
func (h *hooked) pull(t *testing.T, a answer) {
	t.Helper()
	h.puller.answers <- a
	h.gate = h.clock.passUntil(t, "a pull", h.gate, func() bool { return len(h.puller.began) > 0 })
	h.puller.awaitBegun(t)
}

func (h *hooked) event(from, to string, changed ...string) hook.Event {
	return hook.Event{Point: hook.AfterPull, Dir: h.dir, From: from, To: to, Commit: onTheHost(to), Changed: changed}
}

func (h *hooked) wantTold(t *testing.T, want ...hook.Event) {
	t.Helper()
	if got := h.log.told(); len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
		t.Errorf("the hook was told %+v, want %+v", got, want)
	}
}

// runsWell is a hook that never fails, fails one that always does, and failsUntil one that fails until the application is up.
func runsWell(context.Context, hook.Event) error { return nil }
func fails(context.Context, hook.Event) error    { return errHookBoom }

func failsUntil(up *atomic.Bool) hook.Func {
	return func(context.Context, hook.Event) error {
		if up.Load() {
			return nil
		}
		return errHookBoom
	}
}

// What an agent that was stopped left, and the files of a first checkout, are told at the start: the first pull can be an interval away.
func TestAnAfterPullHookIsToldAtTheStartWhatIsOwed(t *testing.T) {
	h := startHooked(t, time.Hour, &owingPuller{owed: &pull.Owed{To: testCommit, Changed: []string{fileOne}}}, runsWell)

	h.turn(t)

	if len(h.puller.began) != 0 {
		t.Error("a pull was first, want the hook")
	}
	h.wantTold(t, h.event("", testCommit, fileOne))
	if h.puller.stillOwed() {
		t.Error("the run is still owed after the hook ran well")
	}
	h.pull(t, upToDate(testCommit))
	h.wantTold(t, h.event("", testCommit, fileOne))
}

func TestAnAfterPullHookRunsAfterAPullThatMovedTheCheckoutAndOnlyThen(t *testing.T) {
	h := startHooked(t, time.Minute, &owingPuller{}, runsWell)

	h.pull(t, advanced(testCommit, otherCommit))
	h.wantTold(t, h.event(testCommit, otherCommit, "fedc.json"))
	h.pull(t, upToDate(otherCommit))
	h.pull(t, answer{result: pull.Result{Outcome: pull.Ahead, Branch: testBranch, From: otherCommit, To: otherCommit}})
	h.pull(t, failedPull(pull.ReasonPullFailed, "nothing answered"))
	h.wantTold(t, h.event(testCommit, otherCommit, "fedc.json"))
	h.pull(t, answer{result: pull.Result{Outcome: pull.Resolved, Branch: testBranch, From: otherCommit, To: testCommit}})
	h.pull(t, upToDate(testCommit))

	h.wantTold(t, h.event(testCommit, otherCommit, "fedc.json"), h.event(otherCommit, testCommit, "0123.json"))
}

// The branch got the checkout's own changes as another commit, as when a pull request is squashed.
func TestAnAfterPullHookIsNotToldOfAPullThatChangedNoFile(t *testing.T) {
	h := startHooked(t, time.Minute, &owingPuller{nothing: true}, runsWell)

	h.pull(t, advanced(testCommit, otherCommit))

	h.wantTold(t)
	if got, _ := pullCheck(t, h.running); got.Outcome != outcomePassed || strings.Contains(got.Message, "hook") {
		t.Errorf("pull = %+v, want it passed with nothing of a hook", got)
	}
}

// The application is down. It is asked again on a schedule of its own, which grows, and which a pull that finds nothing or that fails does
// not shorten.
func TestAnAfterPullHookThatFailsIsTriedAgainAfterAWaitThatGrows(t *testing.T) {
	h := startHooked(t, time.Minute, &owingPuller{}, fails)
	h.pull(t, advanced(testCommit, otherCommit))
	first := h.ranAt[0]
	for range 13 {
		h.pull(t, upToDate(otherCommit))
		h.pull(t, failedPull(pull.ReasonBlocked, "a file is in the way"))
	}

	waits, before := make([]time.Duration, 0, len(h.ranAt)), first
	for _, at := range h.ranAt[1:] {
		waits, before = append(waits, at-before), at
	}
	want := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second,
		5 * time.Minute, 5 * time.Minute, 5 * time.Minute}
	if !slices.Equal(waits[:min(len(waits), len(want))], want) {
		t.Errorf("the hook was tried again after %v, want %v", waits, want)
	}
}

// What a pull brings is told at once, and the wait goes on growing: an application that is down is not up because a file changed.
func TestAPullThatMovesOnRunsAHookThatWaitsAtOnceWithEverythingThatItMissed(t *testing.T) {
	h := startHooked(t, time.Minute, &owingPuller{}, fails)
	h.pull(t, advanced(testCommit, otherCommit))
	for len(h.ranAt) < 5 { // The next try is 160 s after the fifth.
		h.puller.answers <- upToDate(otherCommit)
		h.turn(t)
	}
	pulled := h.clock.Now().Sub(wallStart)

	for len(h.puller.answers) > 0 {
		<-h.puller.answers
	}
	for len(h.puller.began) > 0 {
		<-h.puller.began
	}
	h.pull(t, advanced(otherCommit, testCommit))

	if n := len(h.ranAt); n != 6 || h.ranAt[5]-pulled > time.Minute {
		t.Fatalf("the hook ran at %v, want a sixth run with the pull, within a minute of %v", h.ranAt, pulled)
	}
	if got, want := h.log.told()[5], h.event(testCommit, testCommit, "fedc.json", "0123.json"); !reflect.DeepEqual(got, want) {
		t.Errorf("the hook was told %+v, want %+v: from the first commit that it missed", got, want)
	}
	if wait := h.gate.d; wait > time.Minute {
		t.Errorf("the loop waits %v, want no longer than for the next pull", wait)
	}
	for len(h.ranAt) < 7 {
		h.pull(t, upToDate(testCommit))
	}
	if wait := h.ranAt[6] - h.ranAt[5]; wait != 5*time.Minute {
		t.Errorf("the seventh run came %v after the sixth, want 5m0s: the wait does not begin again", wait)
	}
}

// An application that came up and goes down again is one that just went down: the wait begins at its shortest.
func TestTheWaitOfAnAfterPullHookBeginsAgainAfterARunThatWentWell(t *testing.T) {
	var up atomic.Bool
	h := startHooked(t, time.Minute, &owingPuller{}, failsUntil(&up))
	h.pull(t, advanced(testCommit, otherCommit))
	for len(h.ranAt) < 4 {
		h.pull(t, upToDate(otherCommit))
	}
	up.Store(true)
	for h.puller.stillOwed() {
		h.pull(t, upToDate(otherCommit))
	}
	up.Store(false)
	failed := len(h.ranAt)
	h.pull(t, advanced(otherCommit, testCommit))
	for len(h.ranAt) < failed+2 {
		h.pull(t, upToDate(testCommit))
	}
	if wait := h.ranAt[failed+1] - h.ranAt[failed]; wait != 10*time.Second {
		t.Errorf("the second try came %v after the first, want 10s", wait)
	}
}

// hookReport is the report's field of the hooks, and fails the test when there is none.
func hookReport(t *testing.T, r *running) status.Hook {
	t.Helper()
	got := r.report(t).Hook
	if got == nil {
		t.Fatal("the report says nothing of the hooks")
	}
	if got.Name != status.CheckHook {
		t.Errorf("the check is named %q, want %q", got.Name, status.CheckHook)
	}
	return *got
}

// The failure is a field of the report while the run is owed, whatever the pulls say, and goes with the run that goes well, which does not
// wait for a pull. The Pull check says nothing of it, because the pull did what it is for.
func TestTheFailureOfAnAfterPullHookIsReportedUntilARunGoesWell(t *testing.T) {
	const said = `the hook "import" of AfterPull failed: boom; it is tried again until it goes well`
	var up atomic.Bool
	h := startHooked(t, time.Minute, &owingPuller{}, failsUntil(&up))
	if got := h.report(t).Hook; got != nil {
		t.Errorf("hook = %+v before the agent has looked whether a run is owed, want none", got)
	}
	h.turn(t)
	if got := hookReport(t, h.running); got.Outcome != outcomePassed || got.Reason != notify.ReasonSucceeded || !got.Since.IsZero() {
		t.Errorf("hook = %+v, want it passed when nothing is owed", got)
	}

	h.pull(t, advanced(testCommit, otherCommit))
	first := hookReport(t, h.running)
	if first.Outcome != outcomeFailed || first.Reason != notify.ReasonNotRun || first.Message != said || first.Since.IsZero() {
		t.Errorf("hook = %+v, want it failed, since when, and %q", first, said)
	}
	h.pull(t, upToDate(otherCommit))
	if got := hookReport(t, h.running); got.Message != said || !got.Since.Equal(first.Since) {
		t.Errorf("hook = %+v, want it as before, since %s", got, first.Since)
	}
	if got, _ := pullCheck(t, h.running); got.Outcome != outcomePassed || strings.Contains(got.Message, "hook") {
		t.Errorf("pull = %+v, want it passed and with nothing of the hook", got)
	}

	up.Store(true)
	h.gate = h.clock.passUntil(t, "a run that goes well", h.gate, func() bool { return !h.puller.stillOwed() })
	if got := hookReport(t, h.running); got.Outcome != outcomePassed || got.Reason != notify.ReasonSucceeded || !got.Since.IsZero() ||
		!strings.HasSuffix(got.Message, "up to the commit "+onTheHost(otherCommit)[:12]) {
		t.Errorf("hook = %+v, want it passed, with the commit", got)
	}
	if len(h.puller.began) != 0 {
		t.Error("the run that went well waited for a pull")
	}

	// A pull that changed no file has nothing to say, and leaves the commit that the hooks were last told of.
	h.puller.changesNothing(true)
	h.pull(t, advanced(otherCommit, testCommit))
	if got := hookReport(t, h.running); !strings.HasSuffix(got.Message, "up to the commit "+onTheHost(otherCommit)[:12]) {
		t.Errorf("hook = %+v after a pull that changed no file, want it as before", got)
	}
	h.puller.changesNothing(false)

	// A failure that comes back is a new one, and is in the log again. One that stays the same is there once.
	up.Store(false)
	h.pull(t, advanced(otherCommit, testCommit))
	if n := strings.Count(h.logs.String(), "a hook of the loop failed"); n != 2 {
		t.Errorf("the log says the failure %d times, want twice, once for each time that it began", n)
	}
}

// Who mends the line that the application complained of pushes, and reads the log again for the next one. The status and the message are the
// same then, and only the answer says what is wrong.
func TestTheLogSaysTheAnswerOfAnApplicationThatRefusesAgainForAnotherCause(t *testing.T) {
	var wrong atomic.Int32
	wrong.Store(7)
	h := startHooked(t, time.Minute, &owingPuller{}, func(context.Context, hook.Event) error {
		return &notify.Error{Reason: notify.ReasonRefused, Message: "answered with 500", Answer: fmt.Sprintf("line %d is wrong", wrong.Load())}
	})
	h.turn(t)
	h.pull(t, advanced(testCommit, otherCommit))
	h.pull(t, upToDate(otherCommit))

	wrong.Store(9)
	h.pull(t, advanced(otherCommit, testCommit))

	for _, answer := range []string{"line 7 is wrong", "line 9 is wrong"} {
		if n := strings.Count(h.logs.String(), answer); n != 1 {
			t.Errorf("the log says %q %d times, want once", answer, n)
		}
	}
}

// How a pull went does not say whether the checkout moved: what is owed does. It is asked when nothing is due, so that a run that waits
// for an application that is down is not made at each pull.
func TestARunThatAPullThatFailedLeftIsMadeAfterIt(t *testing.T) {
	h := startHooked(t, time.Minute, &owingPuller{}, runsWell)
	h.turn(t)
	h.puller.mu.Lock()
	h.puller.owed = &pull.Owed{From: testCommit, To: otherCommit}
	h.puller.mu.Unlock()

	h.pull(t, failedPull(pull.ReasonPullFailed, "Git was killed"))

	h.wantTold(t, h.event(testCommit, otherCommit))
}

// A run is kept as one that was tried before the hooks run, since a stop in the middle of it does not say how it went, and does not run when
// that cannot be kept.
func TestAnAfterPullHookRunsOnceItIsKeptThatItDoes(t *testing.T) {
	var puller *owingPuller
	tried := -1
	puller = &owingPuller{tellingErr: errors.New("no space left"), owed: &pull.Owed{To: testCommit}}
	h := startHooked(t, time.Minute, puller, func(context.Context, hook.Event) error {
		puller.mu.Lock()
		defer puller.mu.Unlock()
		tried = len(puller.telling)
		return nil
	})
	h.turn(t)
	h.wantTold(t)
	if !puller.stillOwed() {
		t.Error("a run that was not made is not owed any more")
	}

	puller.mu.Lock()
	puller.tellingErr = nil
	puller.mu.Unlock()
	h.gate = h.clock.passUntil(t, "a run", h.gate, func() bool { return !puller.stillOwed() })
	if tried != 2 || !slices.Equal(puller.telling, []string{testCommit, testCommit}) {
		t.Errorf("the hook ran after %d calls of Telling, for %v, want after the second", tried, puller.telling)
	}
}

// The hooks ran well, and the volume does not let the agent forget that they were to. They are not run again for it, but for the next
// change, and it is no failure of theirs.
func TestAnAfterPullHookThatRanWellIsNotRunAgainWhenItCannotBeForgotten(t *testing.T) {
	h := startHooked(t, 24*time.Hour, &owingPuller{toldErr: errors.New("a file that cannot be removed"), owed: &pull.Owed{To: testCommit}},
		func(_ context.Context, event hook.Event) error {
			if event.To == otherCommit {
				return errHookBoom
			}
			return nil
		})
	// Far from the first pull, so that every turn is one of the hooks.
	for range 6 {
		h.turn(t)
	}
	h.wantTold(t, h.event("", testCommit))
	if got := hookReport(t, h.running); got.Outcome != outcomePassed || !strings.HasSuffix(got.Message, onTheHost(testCommit)[:12]) {
		t.Errorf("hook = %+v, want it passed, with the commit", got)
	}
	if text := h.logs.String(); strings.Contains(text, "a hook of the loop failed") || strings.Count(text, "a file that cannot be removed") != 1 {
		t.Errorf("the log is %s, want no failure of a hook, and once what could not be done", text)
	}

	// It fails for the next commit, and the checkout comes back to the one that it ran well for.
	h.puller.mu.Lock()
	h.puller.owed = &pull.Owed{To: otherCommit}
	h.puller.mu.Unlock()
	h.turn(t)
	h.wantTold(t, h.event("", testCommit), h.event("", otherCommit))
	h.puller.mu.Lock()
	h.puller.owed, h.puller.toldErr = &pull.Owed{To: testCommit}, nil
	h.puller.mu.Unlock()
	h.turn(t)
	h.wantTold(t, h.event("", testCommit), h.event("", otherCommit), h.event("", testCommit))
	if h.puller.stillOwed() {
		t.Error("the run is still owed")
	}
}

// The report is read by the operator, which takes one of a bounded size.
func TestTheMessageOfAnAfterPullHookIsCut(t *testing.T) {
	h := startHooked(t, time.Minute, &owingPuller{owed: &pull.Owed{To: testCommit}}, func(context.Context, hook.Event) error {
		return errors.New(strings.Repeat("a", 2*maxMessage))
	})
	h.turn(t)
	if got := hookReport(t, h.running); got.Outcome != outcomeFailed || len(got.Message) != maxMessage+len("...") {
		t.Errorf("hook = %s with a message of %d bytes, want it failed with one of %d", got.Outcome, len(got.Message), maxMessage+len("..."))
	}
}

// A run that came to nothing, because what was owed was taken back, is no failure any more.
func TestAFailureOfAnAfterPullHookEndsWhenNothingIsOwed(t *testing.T) {
	h := startHooked(t, time.Minute, &owingPuller{owed: &pull.Owed{To: testCommit}}, fails)
	h.turn(t)
	if got := hookReport(t, h.running); got.Outcome != outcomeFailed {
		t.Errorf("hook = %+v, want it failed", got)
	}
	_ = h.puller.Told(t.Context())
	h.turn(t)
	if got := hookReport(t, h.running); got.Outcome != outcomePassed {
		t.Errorf("hook = %+v, want it passed", got)
	}
}

// The whole of the call: the settings of the agent, a real repository, and an application that is down at first. The application is asked
// once for the files of the first checkout, and until it answers well, and what it says is in the report and the log and not in the
// message. The volume takes names that differ only in case for one, and so do the patterns of the call, as those of spec.paths do.
func TestTheApplicationIsCalledAfterAPull(t *testing.T) {
	f := gittest.New(t)
	first := f.Publish(testBranch, map[string]string{jsonA: "a\n", jsonB: "b\n"})
	f.Layout(subDir)
	type called struct{ commit, body string }
	calls, status503 := make(chan called, 10), atomic.Bool{}
	application := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		calls <- called{r.Header.Get(notify.HeaderCommit), string(body)}
		if status503.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "starting\n")
		}
	}))
	defer application.Close()
	clock := newGatedWall()
	resolvConf := filepath.Join(gittest.TempDir(t), "resolv.conf")
	r := start(t, func(o *Options) {
		onTheClaim(f, clock)(o)
		probedAs(preflight.Probe{Case: preflight.CaseFolds, ExecutableBit: preflight.Yes, OtherClientsEvents: preflight.CoverageComplete})(o)
		if err := os.WriteFile(resolvConf, []byte("search "+o.Config.Namespace+".svc.cluster.example\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		o.Config.PostPull = &notify.Options{
			Namespace: o.Config.Namespace, Name: o.Config.Name, Service: "grafana", Port: 3000, Path: "/reload", Timeout: 10 * time.Second,
			ChangedPaths: true, Paths: []string{strings.ToUpper(jsonA)}, ResolvConf: resolvConf,
			Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, network, application.Listener.Addr().String())
			},
		}
	})
	want := func(tip, paths string) {
		t.Helper()
		expected := called{tip, fmt.Sprintf(`{"treebind":"apps/dashboards","commit":%q,"changedPaths":%s}`, tip, paths)}
		if n := len(calls); n != 1 {
			t.Fatalf("the application was called %d times, want once", n)
		}
		if got := <-calls; got != expected {
			t.Errorf("the application was called with %+v, want %+v", got, expected)
		}
	}
	gate := clock.wait(t)
	gate = clock.passUntil(t, "the call for the first checkout", gate, func() bool { return len(calls) > 0 })
	want(first, `["`+jsonA+`"]`)

	status503.Store(true)
	second := f.Publish(testBranch, map[string]string{jsonA: "a, the second\n"})
	gate = clock.passUntil(t, "a call that is refused", gate, func() bool { return len(calls) > 0 })
	want(second, `["`+jsonA+`"]`)
	got := hookReport(t, r)
	if got.Reason != notify.ReasonRefused || got.Answer != "starting" || !strings.Contains(got.Message, "503") || strings.Contains(got.Message, "starting") {
		t.Errorf("hook = %+v, want it refused with 503, and the answer apart from the message", got)
	}
	if !strings.Contains(r.logs.String(), "answer=starting") {
		t.Errorf("the log does not have what the application answered: %s", r.logs.String())
	}

	status503.Store(false)
	gate = clock.passUntil(t, "the next try", gate, func() bool { return len(calls) > 0 })
	want(second, `["`+jsonA+`"]`)
	if got := hookReport(t, r); got.Outcome != outcomePassed || got.Answer != "" {
		t.Errorf("hook = %+v, want it passed", got)
	}

	// A change of a file that is not one of the hook's is no call, and nothing is owed after it.
	third := f.Publish(testBranch, map[string]string{jsonB: "changed as well\n"})
	clock.passUntil(t, "a pull that is no call", gate, func() bool {
		return strings.HasSuffix(hookReport(t, r).Message, third[:12])
	})
	if n := len(calls); n != 0 {
		t.Errorf("the application was called %d times for a file that is not one of the hook's", n)
	}
	if got := hookReport(t, r); !strings.HasPrefix(got.Message, "nothing that a pull changed is waiting for the application") {
		t.Errorf("the report says %q, and the application was not told", got.Message)
	}
	for line, want := range map[string]int{"called the application after a pull": 2, "the application was not called after a pull": 1} {
		if got := strings.Count(r.logs.String(), line); got != want {
			t.Errorf("the log says %d times that %s, want %d", got, line, want)
		}
	}
}

// A call that takes too long is said to have timed out by the call itself, and not cut off by the time of all the hooks, which says nothing of
// the application.
func TestTheLongestCallEndsBeforeTheTimeOfTheHooks(t *testing.T) {
	if notify.MaxTimeout > hook.Timeout-5*time.Second {
		t.Errorf("a call may take %s, and all the hooks together %s", notify.MaxTimeout, hook.Timeout)
	}
}

// The guide says how long the agent waits before it calls again.
func TestTheReloadGuideSaysHowLongTheAgentWaits(t *testing.T) {
	page, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "reload-hook.md"))
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("the agent waits %d seconds, then twice as long\n  each time, up to %d minutes", int(hookRetry.Seconds()), int(hookRetryMax.Minutes()))
	if !strings.Contains(string(page), want) {
		t.Errorf("docs/reload-hook.md does not say %q", want)
	}
}

// Settings that the call refuses stop the agent, which says why, and are not a hook that never runs.
func TestAnAgentWithAHookThatCannotBeRightDoesNotStart(t *testing.T) {
	r := start(t, func(o *Options) { o.Config.PostPull = &notify.Options{Service: "a.b"} })
	if err := r.waitStopped(t); err == nil {
		t.Error("the agent stopped with no error")
	}
}

// An agent that is told to stop in the middle of a run leaves it to the next start, and it is no failure.
func TestAnAfterPullHookThatIsStoppedStaysOwedAndIsNoFailure(t *testing.T) {
	running := make(chan struct{})
	h := startHooked(t, time.Minute, &owingPuller{owed: &pull.Owed{To: testCommit}}, func(ctx context.Context, _ hook.Event) error {
		close(running)
		<-ctx.Done()
		return ctx.Err()
	})
	h.gate.pass()
	<-running

	h.cancel()
	if err := h.waitStopped(t); err != nil {
		t.Fatal(err)
	}

	if !h.puller.stillOwed() {
		t.Error("the run is not owed any more")
	}
	if strings.Contains(h.logs.String(), "a hook of the loop failed") {
		t.Errorf("the log says a failure: %s", h.logs.String())
	}
}

// What is owed cannot be told while an update that was cut off is not put right. It is looked at again, and the hook does not run.
func TestAnAfterPullHookDoesNotRunWhileWhatIsOwedCannotBeTold(t *testing.T) {
	h := startHooked(t, time.Minute, &owingPuller{owedErr: errors.New("the update was cut off")}, runsWell)
	h.pull(t, advanced(testCommit, otherCommit))
	h.wantTold(t)
	if got := hookReport(t, h.running); got.Reason != notify.ReasonNotRun || !strings.Contains(got.Message, "the update was cut off") {
		t.Errorf("hook = %+v, want it to say why the hooks were not told", got)
	}

	h.puller.mu.Lock()
	h.puller.owedErr = nil
	h.puller.mu.Unlock()
	h.gate = h.clock.passUntil(t, "a run", h.gate, func() bool { return !h.puller.stillOwed() })

	h.wantTold(t, h.event(testCommit, otherCommit, "fedc.json"))
}

// Only the holder of the writer lock speaks for the volume.
func TestAnAfterPullHookDoesNotRunWithoutTheWriterLock(t *testing.T) {
	_, lockDir := claimWithState(t)
	held, err := lock.Acquire(context.Background(), lock.Config{Dir: lockDir, Holder: testPod, TTL: lockTTL, Clock: newFakeClock()})
	if err != nil {
		t.Fatal(err)
	}
	ran := false
	hooks := &hook.Set{}
	if err := hooks.Add(hook.AfterPull, "import", func(context.Context, hook.Event) error { ran = true; return nil }); err != nil {
		t.Fatal(err)
	}
	a := memoryAgent()
	a.Hooks = hooks
	a.held.Store(held)
	if err := os.RemoveAll(lockDir); err != nil {
		t.Fatal(err)
	}
	puller := &owingPuller{owed: &pull.Owed{To: testCommit}}
	l := &pulls{a: a, p: &progress{}, puller: puller, options: pull.Options{Layout: layout.Layout{GitDir: gittest.TempDir(t)}}}

	l.tell(context.Background())

	if ran || !puller.stillOwed() {
		t.Errorf("the hook ran = %t, still owed = %t, want no run without the lock, and the run still owed", ran, puller.stillOwed())
	}
	if l.errandAt().IsZero() {
		t.Error("nothing is due, want the run to be tried again")
	}
}

// What a Git command that was stopped left would fail the commands that say what changed.
func TestTheStaleLockFilesAreRemovedBeforeTheHooksRun(t *testing.T) {
	stale := filepath.Join(gittest.TempDir(t), "HEAD.lock")
	if err := os.WriteFile(stale, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a := memoryAgent()
	a.Hooks = &hook.Set{}
	there := true
	if err := a.Hooks.Add(hook.AfterPull, "import", func(context.Context, hook.Event) error {
		_, err := os.Stat(stale)
		there = err == nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	puller := &owingPuller{owed: &pull.Owed{To: testCommit}}
	l := &pulls{a: a, p: &progress{}, puller: puller, options: pull.Options{Layout: layout.Layout{GitDir: filepath.Dir(stale)}}}

	l.tell(context.Background())

	if there || puller.stillOwed() {
		t.Errorf("the lock file is there = %t, still owed = %t, want a run without the lock file", there, puller.stillOwed())
	}
}

// telling is an agent on the claim of the fixture with a hook after a pull, and what the hook was told.
func telling(t *testing.T, f *gittest.Fixture, clock *gatedWall, run hook.Func, change ...func(*Options)) (*running, *hookLog) {
	t.Helper()
	log := &hookLog{}
	r := start(t, func(o *Options) {
		onTheClaim(f, clock)(o)
		o.Hooks = &hook.Set{}
		if err := o.Hooks.Add(hook.AfterPull, "import", func(ctx context.Context, event hook.Event) error {
			log.add(event, "import")
			return run(ctx, event)
		}); err != nil {
			t.Error(err)
		}
		for _, more := range change {
			more(o)
		}
	})
	return r, log
}

// A machine that lost its power leaves the record of what is owed empty. The agent opens the checkout, pulls, and tells the application that
// every file may have changed.
func TestAnAgentThatCannotReadWhatIsOwedPullsAndTellsOfEveryFile(t *testing.T) {
	f := gittest.New(t)
	tip := f.Publish(testBranch, map[string]string{jsonA: "a\n"})
	where := f.Layout(subDir)
	if _, err := checkout.Open(context.Background(), f.CheckoutOptions(where, testBranch)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(where.StateDir, owed.Name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	clock := newGatedWall()

	r, log := telling(t, f, clock, runsWell)

	gate := clock.passUntil(t, "a run of the hook", clock.wait(t), func() bool { return len(log.told()) > 0 })
	if got, want := log.told(), (hook.Event{Point: hook.AfterPull, Dir: where.WorkTree, To: tip, Commit: tip}); !reflect.DeepEqual(got, []hook.Event{want}) {
		t.Errorf("the hook was told %+v, want %+v", got, want)
	}
	clock.passUntil(t, "a pull", gate, func() bool { got, _ := pullCheck(t, r); return got.Outcome == outcomePassed })
}

// The application answers with an error because the change is bad, and has read it. Whoever made the change takes it back.
func TestAChangeThatIsTakenBackAfterTheApplicationRefusedItIsTold(t *testing.T) {
	const good = "good\n"
	f := gittest.New(t)
	f.Publish(testBranch, map[string]string{jsonA: good})
	where, clock := f.Layout(subDir), newGatedWall()
	var loaded atomic.Value
	_, log := telling(t, f, clock, func(context.Context, hook.Event) error {
		data, err := os.ReadFile(filepath.Join(where.WorkTree, jsonA))
		loaded.Store(string(data))
		if string(data) != good {
			return errHookBoom
		}
		return err
	})
	gate := clock.passUntil(t, "the first run", clock.wait(t), func() bool { return len(log.told()) >= 1 })
	f.Publish(testBranch, map[string]string{jsonA: "bad\n"})
	gate = clock.passUntil(t, "the run that fails", gate, func() bool { return loaded.Load() == "bad\n" })

	f.Publish(testBranch, map[string]string{jsonA: good})

	clock.passUntil(t, "the run that brings the files back", gate, func() bool { return loaded.Load() == good })
}

// Git was killed after it had moved the branch, so that the pull failed and the files are on the claim.
func TestAnUpdateThatFinishedInAPullThatFailedIsTold(t *testing.T) {
	f := gittest.New(t)
	f.Publish(testBranch, map[string]string{jsonA: "a\n"})
	where, clock := f.Layout(subDir), newGatedWall()
	dir := gittest.TempDir(t)
	once, program := filepath.Join(dir, "once"), filepath.Join(dir, "git")
	script := fmt.Sprintf(`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = merge ] && [ ! -e '%s' ]; then : > '%s'; '%s' "$@"; kill -9 $$; fi
done
exec '%s' "$@"
`, once, once, gittest.Binary(t), gittest.Binary(t))
	if err := os.WriteFile(program, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	_, log := telling(t, f, clock, runsWell, func(o *Options) {
		o.NewPuller = func(options pull.Options) (Puller, error) {
			options.Git = f.GitOptions()
			options.Git.Git = program
			return pull.New(options)
		}
	})
	gate := clock.passUntil(t, "the first run", clock.wait(t), func() bool { return len(log.told()) >= 1 })
	tip := f.Publish(testBranch, map[string]string{jsonA: "changed\n"})

	clock.passUntil(t, "a run for the update", gate, func() bool { return len(log.told()) >= 2 })

	if got := log.told()[1]; got.To != tip || !slices.Equal(got.Changed, []string{jsonA}) || !gittest.Exists(once) {
		t.Errorf("the hook was told %+v of %s, want the file that changed", got, where.WorkTree)
	}
}

// The first pull is due at once then, and the hooks are not due before it.
func TestTheHooksOfAStartAreDueAtOnceButForAnUpdateThatWasCutOff(t *testing.T) {
	f := gittest.New(t)
	now := time.Now()
	if got := firstTellAt(f.Layout(subDir), now); !got.Equal(now) {
		t.Errorf("the hooks are due at %v, want at %v", got, now)
	}
	where, _, _ := cutOffBeforeStart(t, f)
	if got := firstTellAt(where, now); !got.IsZero() {
		t.Errorf("the hooks are due at %v after an update that was cut off, want only after a pull", got)
	}
}

// The files of an update that was cut off are put right by the first pull, which is due at once. The hook waits for it, and that is no
// failure.
func TestAnAgentThatStartsAfterAnUpdateThatWasCutOffPullsBeforeItTells(t *testing.T) {
	f := gittest.New(t)
	where, before, tip := cutOffBeforeStart(t, f)
	if _, err := owed.Set(where.StateDir, before); err != nil {
		t.Fatal(err)
	}
	clock := newGatedWall()

	r, log := telling(t, f, clock, func(context.Context, hook.Event) error {
		if cut, err := pull.UpdateCutOff(where); err != nil || cut {
			t.Errorf("UpdateCutOff = %t, %v while the hook runs, want the files put right", cut, err)
		}
		return nil
	})

	clock.passUntil(t, "a run of the hook", clock.wait(t), func() bool { return len(log.told()) > 0 })
	if got := log.told()[0]; got.From != before || got.To != tip {
		t.Errorf("the hook was told %+v, want it from %s to %s", got, before, tip)
	}
	if text := r.logs.String(); strings.Contains(text, "a hook of the loop failed") {
		t.Errorf("the log says a failure of a hook that was not run: %s", text)
	}
}

// The checkout keeps the files of a first checkout for the hooks, of an agent that has some.
func TestTheCheckoutOwesTheHooksItsFilesWhenThereAreHooks(t *testing.T) {
	for name, has := range map[string]bool{"with a hook": true, "with none": false} {
		t.Run(name, func(t *testing.T) {
			asked := make(chan bool, 10)
			start(t, func(o *Options) {
				withRepository(func(ctx context.Context, options checkout.Options) (checkout.Result, error) {
					asked <- options.OweHooks
					return cloned(ctx, options)
				})(o)
				if has {
					withHook(hook.AfterPull, "import", &hookLog{})(o)
				}
			})
			if got := <-asked; got != has {
				t.Errorf("OweHooks = %t, want %t", got, has)
			}
		})
	}
}

// A real repository, a real claim and two agents, one after the other: the application is down while the first runs, and the second finds
// nothing new. It tells the application of the same files, before its first pull.
func TestAnAgentThatStartsAgainTellsTheHooksWhatTheOneBeforeItCouldNot(t *testing.T) {
	f := gittest.New(t)
	first := f.Publish(testBranch, map[string]string{jsonA: "a\n", jsonB: "b\n"})
	var second string
	told := func(run hook.Func, during func(clock *gatedWall, gate wallGate, log *hookLog) wallGate) []hook.Event {
		t.Helper()
		clock := newGatedWall()
		r, log := telling(t, f, clock, run)
		during(clock, clock.wait(t), log)
		r.cancel()
		if err := r.waitStopped(t); err != nil {
			t.Fatal(err)
		}
		return log.told()
	}
	dir := f.Layout(subDir).WorkTree
	runs := func(n int) func(*gatedWall, wallGate, *hookLog) wallGate {
		return func(clock *gatedWall, gate wallGate, log *hookLog) wallGate {
			return clock.passUntil(t, "the run of the hook", gate, func() bool { return len(log.told()) >= n })
		}
	}

	// The files of the first checkout are told, and those of the commit that follows are not.
	calls := 0
	got := told(func(context.Context, hook.Event) error {
		if calls++; calls == 1 {
			return nil
		}
		return errHookBoom
	}, func(clock *gatedWall, gate wallGate, log *hookLog) wallGate {
		gate = runs(1)(clock, gate, log)
		second = f.Publish(testBranch, map[string]string{jsonB: "changed\n"})
		return runs(2)(clock, gate, log)
	})
	want := []hook.Event{
		{Point: hook.AfterPull, Dir: dir, To: first, Commit: first, Changed: []string{jsonA, jsonB}},
		{Point: hook.AfterPull, Dir: dir, From: first, To: second, Commit: second, Changed: []string{jsonB}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the first agent told %+v, want %+v", got, want)
	}

	if got := told(runsWell, runs(1)); !reflect.DeepEqual(got, want[1:]) {
		t.Errorf("the second agent told %+v, want %+v", got, want[1:])
	}

	// And the third has nothing to tell.
	got = told(runsWell, func(clock *gatedWall, gate wallGate, _ *hookLog) wallGate {
		for range 3 {
			gate.pass()
			gate = clock.wait(t)
		}
		return gate
	})
	if len(got) != 0 {
		t.Errorf("the third agent told %+v, want nothing", got)
	}
}

func TestABeforeCommitHookRunsBeforeTheCommitterAndIsToldTheFilesThatSettled(t *testing.T) {
	log := &hookLog{}
	w := newWorld()
	w.committer.answer = func(_ int, changes []scan.Change) (commit.Result, error) {
		log.add(hook.Event{Point: "committer"}, "committer")
		return commit.Result{Outcome: commit.Committed, Commit: testCommit, Files: len(changes)}, nil
	}
	r := start(t, w.with(withHook(hook.BeforeCommit, "export", log)))

	w.settle(t, changed(fileOne, scan.Modified, 1))
	w.handedOn(t)

	if got := log.steps(); len(got) != 2 || got[0] != "export" || got[1] != "committer" {
		t.Fatalf("ran %v, want the hook and then the committer", got)
	}
	event := log.told()[0]
	if event.Point != hook.BeforeCommit || len(event.Paths) != 1 || event.Paths[0] != fileOne {
		t.Errorf("the hook was told %+v, want the file that settled", event)
	}
	l := <-w.commitOpt
	if event.Dir != l.Layout.WorkTree {
		t.Errorf("the hook was told the directory %q, want the work tree %q", event.Dir, l.Layout.WorkTree)
	}
	if got, _ := commitCheck(t, r); got.Outcome != outcomePassed {
		t.Errorf("commit = %+v, want it passed", got)
	}
}

func TestABeforeCommitHookThatFailsStopsTheCommitAndTheNextScanTriesAgain(t *testing.T) {
	log := &hookLog{}
	w := newWorld()
	r := start(t, w.with(withHook(hook.BeforeCommit, "export", log, errHookBoom)))

	w.settle(t, changed(fileOne, scan.Modified, 1))

	got, _ := commitCheck(t, r)
	if got.Outcome != outcomeFailed || got.Reason != commit.ReasonCommitFailed || !strings.Contains(got.Message, `the hook "export" of BeforeCommit failed: boom`) {
		t.Fatalf("commit = %+v, want it failed with CommitFailed and the failure of the hook", got)
	}
	if n := w.committer.calls.Load(); n != 0 {
		t.Errorf("the committer was called %d times, want none after a hook that failed", n)
	}

	w.next(t, found(changed(fileOne, scan.Modified, 1)))

	if got, _ := commitCheck(t, r); got.Outcome != outcomePassed || !strings.Contains(got.Message, "committed 1 file") {
		t.Errorf("commit = %+v, want the second try to have passed", got)
	}
	if n := w.committer.calls.Load(); n != 1 {
		t.Errorf("the committer was called %d times, want once, by the scan after the one that the hook stopped", n)
	}
}

// An agent that has no hook, which is every agent today, pulls and commits as it did.
func TestAnAgentWithNoHooksPullsAsBefore(t *testing.T) {
	f := newFakePuller()
	change, _ := withPuller(f, &loopClock{})
	r := start(t, change)
	f.awaitBegun(t)

	f.answer(t, advanced(testCommit, otherCommit))

	if got, _ := pullCheck(t, r); got.Outcome != outcomePassed || strings.Contains(got.Message, "hook") {
		t.Errorf("pull = %+v, want it passed with nothing of a hook", got)
	}
}

func TestAnAgentWithNoHooksCommitsAsBefore(t *testing.T) {
	w := newWorld()
	r := start(t, w.with())

	w.settle(t, changed(fileOne, scan.Modified, 1))

	if got, _ := commitCheck(t, r); got.Outcome != outcomePassed {
		t.Errorf("commit = %+v, want it passed", got)
	}
}
