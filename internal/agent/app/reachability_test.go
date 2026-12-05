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
	"net/http"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/heartbeat"
	"github.com/mohanedmoh/treebind/internal/agent/pull"
	"github.com/mohanedmoh/treebind/internal/agent/push"
	"github.com/mohanedmoh/treebind/internal/agent/reach"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// What the calls to the Git host of a test end with, as the Runner returns them.
var (
	// unexplained is a call that failed for a cause that the words of Git do not tell apart.
	unexplained = &git.Error{Subcommand: lsRemote, ExitCode: 128,
		Stderr: "ssh: connect to host example.com port 22: Connection timed out"}
	// refusedToken is a call that the host did not let in.
	refusedToken = &git.Error{Subcommand: lsRemote, ExitCode: 128, Auth: true, Stderr: "Permission denied (publickey)."}
	// fullVolume is a call that the volume refused a write of.
	fullVolume = &git.Error{Subcommand: fetchCommand, ExitCode: 128, Errno: syscall.ENOSPC, Stderr: "No space left on device"}
	// stopped is a call whose caller gave up.
	stopped = &git.Error{Subcommand: fetchCommand, Cause: git.ErrCanceled}
)

// lsRemote is the subcommand that the calls of the tests are of.
const lsRemote = "ls-remote"

const fetchFailedMessage = "the repository cannot be asked for the branch main: Connection timed out"

// hostTry is what a pull of a test does: the calls to the Git host that it makes, through the hook of the Runner, and
// what it comes to.
type hostTry struct {
	calls  []error
	answer answer
}

// askingPuller is a puller that a test answers one pull at a time, as fakePuller, and whose pulls make the calls that
// the test gives them.
type askingPuller struct {
	asked func(error)
	began chan struct{}
	tries chan hostTry
}

func newAskingPuller() *askingPuller {
	return &askingPuller{began: make(chan struct{}, 100), tries: make(chan hostTry, 100)}
}

func (p *askingPuller) Pull(ctx context.Context) (pull.Result, error) {
	p.began <- struct{}{}
	select {
	case try := <-p.tries:
		for _, err := range try.calls {
			p.asked(err)
		}
		return try.answer.result, try.answer.err
	case <-ctx.Done():
		return pull.Result{}, ctx.Err()
	}
}

// try gives the pull that has begun what it does, and waits for the loop to come to the next pull, which is when what
// it did is in the report.
func (p *askingPuller) try(t *testing.T, a answer, calls ...error) {
	t.Helper()
	p.tries <- hostTry{calls: calls, answer: a}
	p.awaitBegun(t)
}

func (p *askingPuller) awaitBegun(t *testing.T) {
	t.Helper()
	select {
	case <-p.began:
	case <-time.After(10 * time.Second):
		t.Fatal("no pull began")
	}
}

// fakeProbe is the probe of a test: it says what the test set, and counts the probes and the addresses.
type fakeProbe struct {
	mu        sync.Mutex
	addresses []string
	result    reach.Result
	// hold, when it is set, holds each probe until it is closed, and begun says that one began.
	hold, begun chan struct{}
}

func (f *fakeProbe) probe(ctx context.Context, address string) reach.Result {
	f.mu.Lock()
	f.addresses = append(f.addresses, address)
	result, hold, begun := f.result, f.hold, f.begun
	f.mu.Unlock()
	if begun != nil {
		begun <- struct{}{}
	}
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return reach.Result{Message: "the probe was stopped"}
		}
	}
	return result
}

func (f *fakeProbe) asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.addresses...)
}

// awaitSignal waits for a signal on the channel, and fails the test when none comes in 10 seconds.
func awaitSignal(t *testing.T, signals <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-signals:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// timedOut is what the probe of a test finds when the connection gets no answer.
var timedOut = reach.Result{Reason: reach.ReasonConnectionTimedOut,
	Message: "a TCP connection to port 22 of example.com (192.0.2.7) could not be opened within 5s: i/o timeout"}

// withAskingPuller gives the agent the puller, after a checkout that works, and the probe, when it is not nil.
func withAskingPuller(p *askingPuller, probe *fakeProbe) func(*Options) {
	return func(o *Options) {
		withRepository(cloned)(o)
		o.Config.SyncInterval = testInterval
		o.SyncClock = &loopClock{}
		o.SyncRandom = func() float64 { return 0.5 }
		o.NewPuller = func(options pull.Options) (Puller, error) {
			p.asked = options.Git.Asked
			return p, nil
		}
		if probe != nil {
			o.Probe = probe.probe
		}
	}
}

// reachability is the report's Reachability, or nil.
func reachability(t *testing.T, r *running) *status.Check {
	t.Helper()
	return r.report(t).Reachability
}

func wantReachability(t *testing.T, got *status.Check, outcome, reason, message string) {
	t.Helper()
	if got == nil || got.Name != status.CheckReachability || got.Outcome != outcome || got.Reason != reason ||
		!strings.Contains(got.Message, message) {
		t.Errorf("reachability = %+v, want %s %s with %q", got, outcome, reason, message)
	}
}

func TestTheReportSaysNothingOfTheGitHostUntilACallHasSaidSomethingOfIt(t *testing.T) {
	p, probe := newAskingPuller(), &fakeProbe{result: timedOut}
	r := start(t, withAskingPuller(p, probe))
	p.awaitBegun(t)
	if got := reachability(t, r); got != nil {
		t.Errorf("reachability = %+v before any call, want none", got)
	}

	// A pull that asked the host nothing, and one whose call was stopped or refused by the volume.
	p.try(t, failedPull(pull.ReasonPullFailed, "the checkout cannot be read"))
	p.try(t, failedPull(pull.ReasonInsufficientSpace, "no room"), fullVolume)
	p.try(t, failedPull(pull.ReasonFetchFailed, "stopped"), stopped)

	if got := reachability(t, r); got != nil {
		t.Errorf("reachability = %+v, want none: no call said anything of the host", got)
	}
	if asked := probe.asked(); len(asked) != 0 {
		t.Errorf("the host was probed %d times, want never", len(asked))
	}
}

func TestACallThatGotAnAnswerMakesTheGitHostReachableWithoutAProbe(t *testing.T) {
	p, probe := newAskingPuller(), &fakeProbe{result: timedOut}
	r := start(t, withAskingPuller(p, probe))
	p.awaitBegun(t)

	p.try(t, upToDate(testCommit), nil)
	wantReachability(t, reachability(t, r), outcomePassed, reach.ReasonReachable, answeredMessage)

	// A host that refused the credential answered as well, and so did one whose key ssh refused.
	p.try(t, failedPull(pull.ReasonAuthenticationFailed, "not let in"), refusedToken)
	wantReachability(t, reachability(t, r), outcomePassed, reach.ReasonReachable, answeredMessage)
	hostKey := &git.Error{Subcommand: lsRemote, ExitCode: 128, HostKey: &git.HostKey{Host: "example.com"}}
	p.try(t, failedPull(pull.ReasonHostKeyUnknown, "no key"), hostKey)
	wantReachability(t, reachability(t, r), outcomePassed, reach.ReasonReachable, answeredMessage)
	// A call that failed after the repository answered it, as a push does that the rules of the repository refused.
	afterAnswer := &git.Error{Subcommand: lsRemote, ExitCode: 1, Replied: true, Stderr: "remote: refused"}
	p.try(t, failedPull(pull.ReasonFetchFailed, "refused"), afterAnswer)
	wantReachability(t, reachability(t, r), outcomePassed, reach.ReasonReachable, answeredMessage)

	if asked := probe.asked(); len(asked) != 0 {
		t.Errorf("the host was probed %d times, want never: every call got an answer", len(asked))
	}
}

func TestACallThatFailedUnexplainedIsFollowedByOneProbeAndALaterAnswerClearsWhatItFound(t *testing.T) {
	p, probe := newAskingPuller(), &fakeProbe{result: timedOut}
	r := start(t, withAskingPuller(p, probe))
	p.awaitBegun(t)
	p.try(t, upToDate(testCommit), nil)

	// The fetch after a tip that was read fails: the last call decides.
	p.try(t, failedPull(pull.ReasonFetchFailed, fetchFailedMessage), nil, unexplained)

	report := r.report(t)
	wantReachability(t, report.Reachability, outcomeFailed, reach.ReasonConnectionTimedOut,
		probedPrefix+"a TCP connection to port 22 of example.com (192.0.2.7)")
	if got, _ := pullCheck(t, r); got.Reason != pull.ReasonFetchFailed {
		t.Errorf("pull = %+v, want it to keep FetchFailed: the probe changes no step", got)
	}
	if asked := probe.asked(); len(asked) != 1 || asked[0] != testURL {
		t.Errorf("the probes were of %q, want one, of the address of the repository", asked)
	}

	// A second try that fails the same way probes once more, and the log says it once.
	p.try(t, failedPull(pull.ReasonFetchFailed, fetchFailedMessage), unexplained)
	if asked := probe.asked(); len(asked) != 2 {
		t.Errorf("the host was probed %d times after two tries that failed, want once for each", len(asked))
	}
	if n := r.logs.count("check=Reachability outcome=Failed"); n != 1 {
		t.Errorf("the cause was logged %d times, want once:\n%s", n, r.logs.String())
	}

	// The network is back: the next call that gets an answer clears it, with no probe.
	p.try(t, upToDate(testCommit), nil)
	wantReachability(t, reachability(t, r), outcomePassed, reach.ReasonReachable, answeredMessage)
	if asked := probe.asked(); len(asked) != 2 {
		t.Errorf("the host was probed %d times, want no probe after a pull that worked", len(asked))
	}
}

func TestTheLogSaysACauseOnceWhenOnlyTheAddressesThatTheProbeTriedChange(t *testing.T) {
	p, probe := newAskingPuller(), &fakeProbe{result: timedOut}
	r := start(t, withAskingPuller(p, probe))
	p.awaitBegun(t)
	p.try(t, failedPull(pull.ReasonFetchFailed, fetchFailedMessage), unexplained)

	// A name with addresses that take turns gives another message at the next probe, and the same cause.
	probe.mu.Lock()
	probe.result.Message = "a TCP connection to port 22 of example.com (192.0.2.8) could not be opened within 5s: i/o timeout"
	probe.mu.Unlock()
	p.try(t, failedPull(pull.ReasonFetchFailed, fetchFailedMessage), unexplained)

	if n := r.logs.count("check=Reachability outcome=Failed"); n != 1 {
		t.Errorf("the cause was logged %d times, want once while it stays:\n%s", n, r.logs.String())
	}
	// The report has the message of the last probe.
	wantReachability(t, reachability(t, r), outcomeFailed, reach.ReasonConnectionTimedOut, "192.0.2.8")

	// Another cause is a line of its own, and so is the same cause again after the host answered.
	p.try(t, upToDate(testCommit), nil)
	p.try(t, failedPull(pull.ReasonFetchFailed, fetchFailedMessage), unexplained)
	if n := r.logs.count("check=Reachability outcome=Failed"); n != 2 {
		t.Errorf("the cause was logged %d times, want twice: once more after the host answered in between", n)
	}
}

func TestTheLogSaysACauseAgainWhenItComesBackAfterAProbeThatCouldNotTell(t *testing.T) {
	p, probe := newAskingPuller(), &fakeProbe{result: timedOut}
	r := start(t, withAskingPuller(p, probe))
	p.awaitBegun(t)
	p.try(t, failedPull(pull.ReasonFetchFailed, fetchFailedMessage), unexplained)

	probe.mu.Lock()
	probe.result = reach.Result{Message: "connect: too many open files"}
	probe.mu.Unlock()
	p.try(t, failedPull(pull.ReasonFetchFailed, fetchFailedMessage), unexplained)
	probe.mu.Lock()
	probe.result = timedOut
	probe.mu.Unlock()
	p.try(t, failedPull(pull.ReasonFetchFailed, fetchFailedMessage), unexplained)

	if n := r.logs.count("check=Reachability outcome=Failed"); n != 2 {
		t.Errorf("the cause was logged %d times, want twice: it was not known in between:\n%s", n, r.logs.String())
	}
}

func TestAPullThatAskedTheHostNothingLeavesWhatTheReportSaysOfIt(t *testing.T) {
	p, probe := newAskingPuller(), &fakeProbe{result: timedOut}
	r := start(t, withAskingPuller(p, probe))
	p.awaitBegun(t)
	p.try(t, failedPull(pull.ReasonFetchFailed, fetchFailedMessage), unexplained)

	p.try(t, failedPull(pull.ReasonPullFailed, "the checkout cannot be read"))

	wantReachability(t, reachability(t, r), outcomeFailed, reach.ReasonConnectionTimedOut, "192.0.2.7")
	if asked := probe.asked(); len(asked) != 1 {
		t.Errorf("the host was probed %d times, want once: the second pull asked it nothing", len(asked))
	}
}

func TestAProbeThatOpensAConnectionMakesTheHostReachableAndThePullKeepsItsReason(t *testing.T) {
	p, probe := newAskingPuller(), &fakeProbe{result: reach.Result{Reason: reach.ReasonReachable,
		Message: "a TCP connection to port 22 of example.com (192.0.2.7) was opened"}}
	r := start(t, withAskingPuller(p, probe))
	p.awaitBegun(t)

	p.try(t, failedPull(pull.ReasonFetchFailed, "repository not found"), unexplained)

	wantReachability(t, reachability(t, r), outcomePassed, reach.ReasonReachable, reachableSuffix)
	if got, _ := pullCheck(t, r); got.Reason != pull.ReasonFetchFailed {
		t.Errorf("pull = %+v, want FetchFailed", got)
	}
}

func TestAProbeThatCannotTellAndNoProbeAtAllTakeWhatTheReportSaidOfTheHostAway(t *testing.T) {
	p, probe := newAskingPuller(), &fakeProbe{}
	r := start(t, withAskingPuller(p, probe))
	p.awaitBegun(t)
	p.try(t, upToDate(testCommit), nil)

	p.try(t, failedPull(pull.ReasonFetchFailed, fetchFailedMessage), unexplained)

	if got := reachability(t, r); got != nil {
		t.Errorf("reachability = %+v, want none: what it said before the call that failed is not known to hold", got)
	}
	if !strings.Contains(r.logs.String(), "could not tell") {
		t.Errorf("the log does not say that the probe could not tell:\n%s", r.logs.String())
	}

	p = newAskingPuller()
	r = start(t, withAskingPuller(p, nil))
	p.awaitBegun(t)
	p.try(t, upToDate(testCommit), nil)
	p.try(t, failedPull(pull.ReasonFetchFailed, fetchFailedMessage), unexplained)
	if got := reachability(t, r); got != nil {
		t.Errorf("reachability = %+v with no probe, want none", got)
	}
}

func TestTheFailureOfAPullAndWhatTheProbeFoundArePublishedTogether(t *testing.T) {
	p := newAskingPuller()
	probe := &fakeProbe{result: timedOut, hold: make(chan struct{}), begun: make(chan struct{}, 1)}
	r := start(t, withAskingPuller(p, probe))
	p.awaitBegun(t)
	p.try(t, upToDate(testCommit), nil)

	p.tries <- hostTry{calls: []error{unexplained}, answer: failedPull(pull.ReasonFetchFailed, fetchFailedMessage)}
	awaitSignal(t, probe.begun, "the probe to begin")

	// While the probe runs, the report says what it said before the pull: the host answered and the pull passed.
	report := r.report(t)
	wantReachability(t, report.Reachability, outcomePassed, reach.ReasonReachable, answeredMessage)
	if got, _ := pullCheck(t, r); got.Outcome != outcomePassed {
		t.Errorf("pull = %+v while the probe runs, want the pull before it, which passed", got)
	}

	close(probe.hold)
	p.awaitBegun(t)
	wantReachability(t, reachability(t, r), outcomeFailed, reach.ReasonConnectionTimedOut, "192.0.2.7")
	if got, _ := pullCheck(t, r); got.Reason != pull.ReasonFetchFailed {
		t.Errorf("pull = %+v, want FetchFailed", got)
	}
}

func TestIsAliveWhileTheProbeRunsForAsLongAsAProbeMayTakeAndNotLonger(t *testing.T) {
	clock := newFakeClock()
	p := newAskingPuller()
	probe := &fakeProbe{result: timedOut, hold: make(chan struct{}), begun: make(chan struct{}, 1)}
	r := start(t, func(o *Options) {
		withAskingPuller(p, probe)(o)
		o.HeartbeatClock = clock.Now
	})
	p.awaitBegun(t)
	p.tries <- hostTry{calls: []error{unexplained}, answer: failedPull(pull.ReasonFetchFailed, fetchFailedMessage)}
	awaitSignal(t, probe.begun, "the probe to begin")

	wantAliveUntil(t, r, clock, reach.Timeout, "a probe that does not return")

	close(probe.hold)
	p.awaitBegun(t)
	if code := r.healthz(t); code != http.StatusOK {
		t.Errorf("healthz is %d after the probe ended, want 200", code)
	}
	if reach.Timeout >= heartbeat.Work {
		t.Errorf("a probe may take %v, which is no shorter than the code between two commands", reach.Timeout)
	}
}

func TestTheTryOfACheckoutIsLookedAtAsAPullIs(t *testing.T) {
	probe := &fakeProbe{result: timedOut}
	tries := make(chan struct{}, 100)
	r := start(t, func(o *Options) {
		withRepository(func(_ context.Context, options checkout.Options) (checkout.Result, error) {
			options.Git.Asked(unexplained)
			tries <- struct{}{}
			return checkout.Result{}, &checkout.Error{Reason: checkout.ReasonFetchFailed, Message: fetchFailedMessage, Err: unexplained}
		})(o)
		o.Probe = probe.probe
	})
	awaitSignal(t, tries, "the first try of the checkout")
	awaitSignal(t, tries, "the second try of the checkout")

	report := r.report(t)
	wantReachability(t, report.Reachability, outcomeFailed, reach.ReasonConnectionTimedOut, "192.0.2.7")
	if got, _ := checkoutCheck(t, r); got.Reason != checkout.ReasonFetchFailed {
		t.Errorf("checkout = %+v, want FetchFailed", got)
	}
}

func TestTheTryOfAPushIsLookedAtAsAPullIs(t *testing.T) {
	w := newPushWorld()
	probe := &fakeProbe{result: reach.Result{Reason: reach.ReasonConnectionRefused,
		Message: "a TCP connection to port 22 of example.com (192.0.2.7) could not be opened within 5s: connection refused"}}
	var asked func(error)
	w.pusher.answer = func(int) (push.Result, error) {
		asked(unexplained)
		return push.Result{}, pushFailure(push.ReasonPushFailed, "the branch main cannot be pushed: Connection refused")
	}
	r := start(t, w.with(func(o *Options) {
		o.NewPusher = func(options push.Options) (Pusher, error) {
			asked = options.Git.Asked
			return w.pusher, nil
		}
		o.Probe = probe.probe
	}))
	w.firstScan(t)

	wantReachability(t, reachability(t, r), outcomeFailed, reach.ReasonConnectionRefused, "connection refused")
	if got, _ := pushCheck(t, r); got.Reason != push.ReasonPushFailed {
		t.Errorf("push = %+v, want PushFailed", got)
	}
}

func TestALookAtTheHostAfterAStopChangesNothingAndProbesNothing(t *testing.T) {
	probe := &fakeProbe{result: timedOut}
	a := &agent{Options: Options{Probe: probe.probe}}
	a.fillDefaults()
	a.beats = heartbeat.New(nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := &progress{}

	a.calls.asked(nil)
	a.lookAtHost(ctx, p)
	a.calls.asked(unexplained)
	a.lookAtHost(ctx, p)

	if p.reachability != nil || len(probe.asked()) != 0 {
		t.Errorf("after a stop: reachability %+v and %d probes, want neither", p.reachability, len(probe.asked()))
	}
}

func TestEveryRunnerOfTheAgentTellsItOfItsCalls(t *testing.T) {
	a := &agent{}
	withRepository(cloned)(&a.Options)
	a.Config.MountPath = "/work"
	a.Cgroup = "/sys/fs/cgroup/agent"
	options, err := a.checkoutOptions()
	if err != nil {
		t.Fatal(err)
	}
	if options.Git.Cgroup != a.Cgroup {
		t.Errorf("the Runners are given the cgroup %q, want %q", options.Git.Cgroup, a.Cgroup)
	}
	if options.Git.Asked == nil {
		t.Fatal("the options of the Runners have no hook for the calls to the repository")
	}
	options.Git.Asked(errors.New("not of a command"))
	if _, said := a.calls.take(); said {
		t.Error("an error that is not of a command was taken as something the host said")
	}
	options.Git.Asked(nil)
	if answer, said := a.calls.take(); !said || answer != git.HostAnswered {
		t.Errorf("take = %v, %v after a call that worked, want HostAnswered", answer, said)
	}
	if _, said := a.calls.take(); said {
		t.Error("take said something twice for one call")
	}
}
