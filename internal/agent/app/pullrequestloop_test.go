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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/pull"
	"github.com/mohanedmoh/treebind/internal/agent/pullrequest"
	"github.com/mohanedmoh/treebind/internal/agent/push"
	"github.com/mohanedmoh/treebind/internal/agent/scan"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

const (
	ownBranchName = "treebind/team/dashboards"
	pullRequestAt = "https://github.com/acme/dashboards/pull/12"
)

// fakePullRequests answers as the test says, and counts what it was asked.
type fakePullRequests struct {
	afterCalls, lookCalls atomic.Int32
	heads                 chan string
	// comparison is what the last call was given to tell whether a change is the same, and compare, when it is set, the two heads that
	// the call asks it about, with the answer in compared.
	comparison  pullrequest.SameChange
	compare     *[2]string
	compared    bool
	comparedErr error
	// after and look answer the nth call of each.
	after func(n int) (pullrequest.Status, error)
	look  func(n int) (pullrequest.Status, bool, error)
}

func newFakePullRequests() *fakePullRequests { return &fakePullRequests{heads: make(chan string, 20)} }

func (f *fakePullRequests) AfterPush(ctx context.Context, head string, same pullrequest.SameChange) (pullrequest.Status, error) {
	n := int(f.afterCalls.Add(1))
	f.heads <- head
	f.comparison = same
	if f.compare != nil && same != nil {
		f.compared, f.comparedErr = same(ctx, f.compare[0], f.compare[1])
	}
	if f.after != nil {
		return f.after(n)
	}
	return opened(12), nil
}

func (f *fakePullRequests) Look(context.Context) (pullrequest.Status, bool, error) {
	n := int(f.lookCalls.Add(1))
	if f.look != nil {
		return f.look(n)
	}
	return pullrequest.Status{}, false, nil
}

func opened(number int) pullrequest.Status {
	return pullrequest.Status{Opened: true, PullRequest: pullrequest.PullRequest{Number: number, URL: pullRequestAt, State: pullrequest.Open, Head: tipAfter}}
}

func ownPush(outcome push.Outcome) push.Result {
	return push.Result{Outcome: outcome, Branch: ownBranchName, OwnBranch: true, From: tipBefore, To: tipAfter, Commits: 1}
}

func pullRequestCheck(t *testing.T, r *running) (status.Check, bool) {
	t.Helper()
	for _, c := range r.report(t).Checks {
		if c.Name == CheckPullRequest {
			return c, true
		}
	}
	return status.Check{}, false
}

// aheadPuller pulls a checkout that has commits that the followed branch lacks, as it has while a pull request waits, until it is told
// that the two agree, as they do once a person merged it or the change is gone.
type aheadPuller struct{ agreed atomic.Bool }

func (p *aheadPuller) Pull(context.Context) (pull.Result, error) {
	outcome := pull.Ahead
	if p.agreed.Load() {
		outcome = pull.UpToDate
	}
	return pull.Result{Outcome: outcome, Branch: testBranch, From: testCommit, To: testCommit}, nil
}

// withPullRequests gives the agent what makes the pull request of the own branch, a pusher that pushes to it and pulls of a checkout
// that waits for it.
func (w *pushWorld) withPullRequests(f *fakePullRequests, outcome push.Outcome) func(*Options) {
	w.pusher.answer = func(int) (push.Result, error) { return ownPush(outcome), nil }
	return w.with(func(o *Options) {
		o.PullRequests = f
		o.NewPuller = func(pull.Options) (Puller, error) { return w.puller, nil }
	})
}

func TestAPushToTheOwnBranchOpensThePullRequestAndTheReportSaysSo(t *testing.T) {
	w := newPushWorld()
	f := newFakePullRequests()
	r := start(t, w.withPullRequests(f, push.Pushed))

	w.settle(t, changed(fileOne, scan.Modified, 1))

	if head := <-f.heads; head != tipAfter {
		t.Errorf("the pull request was asked for the commit %s, want %s, which the push ended with", head, tipAfter)
	}
	got, ok := pullRequestCheck(t, r)
	if !ok || got.Outcome != outcomePassed || got.Reason != pullrequest.ReasonPullRequestOpen || got.Message != "opened pull request #12: "+pullRequestAt {
		t.Errorf("pull request check = %+v, want it passed as PullRequestOpen, with the number and the address", got)
	}
	if names := checkNames(t, r); !strings.HasSuffix(names, ",Push,PullRequest,Conflict") {
		t.Errorf("checks = %s, want the pull request after the push and before the conflict", names)
	}
}

func TestNothingToPushOnTheOwnBranchLooksForThePullRequestOnce(t *testing.T) {
	w := newPushWorld()
	f := newFakePullRequests()
	r := start(t, w.withPullRequests(f, push.NothingToPush))
	w.scanner.awaitBegun(t)

	for range 4 {
		w.next(t, scanAnswer{})
	}

	if n := f.afterCalls.Load(); n != 1 {
		t.Errorf("the pull request was asked for %d times, want once: after the first scan, which found the branch at the head", n)
	}
	if got, _ := pullRequestCheck(t, r); got.Outcome != outcomePassed {
		t.Errorf("pull request check = %+v, want it passed", got)
	}
}

func TestAPushToTheFollowedBranchNeverCallsThePullRequestStep(t *testing.T) {
	w := newPushWorld()
	f := newFakePullRequests()
	r := start(t, w.with(func(o *Options) { o.PullRequests = f }))

	w.settle(t, changed(fileOne, scan.Modified, 1))

	if n := f.afterCalls.Load(); n != 0 {
		t.Errorf("the pull request was asked for %d times for a push to the followed branch", n)
	}
	if got, ok := pullRequestCheck(t, r); !ok || got.Outcome != outcomeSkipped {
		t.Errorf("pull request check = %+v, %t, want it not tried", got, ok)
	}
}

func TestAFailedCallIsInTheReportAndIsTriedAgainAfterTheWait(t *testing.T) {
	w := newPushWorld()
	f := newFakePullRequests()
	f.after = func(n int) (pullrequest.Status, error) {
		if n == 1 {
			return pullrequest.Status{}, &pullrequest.Error{Reason: pullrequest.ReasonAuthenticationFailed, Message: "GitHub did not let the agent make the pull request (403)"}
		}
		return opened(12), nil
	}
	r := start(t, w.withPullRequests(f, push.Pushed))
	w.scanner.awaitBegun(t)

	w.next(t, scanAnswer{})
	got, _ := pullRequestCheck(t, r)
	if got.Outcome != outcomeFailed || got.Reason != pullrequest.ReasonAuthenticationFailed || !strings.Contains(got.Message, "403") {
		t.Fatalf("pull request check = %+v, want it failed with AuthenticationFailed, and why", got)
	}
	for range 9 { // 27s: the wait of a failed call is as long as that of a failed push
		w.next(t, scanAnswer{})
	}
	if n := f.afterCalls.Load(); n != 1 {
		t.Fatalf("the pull request was asked for %d times within the wait, want 1", n)
	}
	for range 8 {
		w.next(t, scanAnswer{})
	}

	if n := f.afterCalls.Load(); n != 2 {
		t.Errorf("the pull request was asked for %d times after the wait, want 2", n)
	}
	if got, _ := pullRequestCheck(t, r); got.Outcome != outcomePassed {
		t.Errorf("pull request check = %+v, want the second try to have passed", got)
	}
	if n := w.pusher.calls.Load(); n != 1 {
		t.Errorf("the pusher was called %d times, want once: a pull request that failed is no reason to push again", n)
	}
}

func TestAClosedPullRequestIsReportedWithItsReasonAndOtherFailuresWithTheirs(t *testing.T) {
	for name, tt := range map[string]struct {
		status  pullrequest.Status
		err     error
		outcome string
		reason  string
		message string
	}{
		"closed with no merge": {
			status:  pullrequest.Status{PullRequest: pullrequest.PullRequest{Number: 12, URL: pullRequestAt, State: pullrequest.Closed}},
			outcome: outcomeFailed, reason: pullrequest.ReasonPullRequestClosed,
			message: "pull request #12 was closed with no merge: " + pullRequestAt + ". The agent opens no other for the same change, and a change of a file opens one",
		},
		"merged": {
			status:  pullrequest.Status{PullRequest: pullrequest.PullRequest{Number: 12, URL: pullRequestAt, State: pullrequest.Merged}},
			outcome: outcomePassed, message: "pull request #12 was merged: " + pullRequestAt,
		},
		"rejected by the host": {
			err:     &pullrequest.Error{Reason: pullrequest.ReasonPushRejected, Message: "GitHub refused to make the pull request of the branch: No commits between main and the branch"},
			outcome: outcomeFailed, reason: pullrequest.ReasonPushRejected, message: "No commits between",
		},
		"an error of no kind": {
			err:     errors.New("the disk"),
			outcome: outcomeFailed, reason: push.ReasonPushFailed, message: "the disk",
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newPushWorld()
			f := newFakePullRequests()
			f.after = func(int) (pullrequest.Status, error) { return tt.status, tt.err }
			r := start(t, w.withPullRequests(f, push.Pushed))

			w.settle(t, changed(fileOne, scan.Modified, 1))

			got, _ := pullRequestCheck(t, r)
			if got.Outcome != tt.outcome || got.Reason != tt.reason || !strings.Contains(got.Message, tt.message) {
				t.Errorf("pull request check = %+v, want %s, %q, %q", got, tt.outcome, tt.reason, tt.message)
			}
		})
	}
}

func TestLookIsCalledInTheLoopAndAMergeShowsInTheCheck(t *testing.T) {
	w := newPushWorld()
	f := newFakePullRequests()
	f.look = func(n int) (pullrequest.Status, bool, error) {
		if n < 3 {
			return pullrequest.Status{}, false, nil
		}
		return pullrequest.Status{PullRequest: pullrequest.PullRequest{Number: 12, URL: pullRequestAt, State: pullrequest.Merged}}, true, nil
	}
	r := start(t, w.withPullRequests(f, push.NothingToPush))
	w.scanner.awaitBegun(t)

	for range 4 {
		w.next(t, scanAnswer{})
	}

	if n := f.lookCalls.Load(); n < 3 {
		t.Errorf("the step was asked to look %d times, want it at every scan, which decides whether to", n)
	}
	got, _ := pullRequestCheck(t, r)
	if got.Outcome != outcomePassed || got.Message != "pull request #12 was merged: "+pullRequestAt {
		t.Errorf("pull request check = %+v, want it to say that the pull request was merged", got)
	}
}

func TestWithNoPullRequestsTheReportHasNoPullRequestCheck(t *testing.T) {
	w := newPushWorld()
	r := start(t, w.with())

	w.settle(t, changed(fileOne, scan.Modified, 1))

	if _, ok := pullRequestCheck(t, r); ok {
		t.Error("the report has a pull request check for an agent that makes no pull requests")
	}
	if names := checkNames(t, r); strings.Contains(names, "PullRequest") {
		t.Errorf("checks = %s", names)
	}
}

// comparingPusher is a pusher that can tell whether two heads carry the same change, as the Pusher of package push can.
type comparingPusher struct {
	*fakePusher
	asked  chan [2]string
	answer bool
}

func (c *comparingPusher) SameChange(_ context.Context, closedHead, head string) (bool, error) {
	c.asked <- [2]string{closedHead, head}
	return c.answer, nil
}

// A pull request is of a change and not of a commit, and it is the pusher that knows the commits: the agent gives the step the
// comparison of the pusher, and a pusher that has none gives it none (docs/adr/0082).
func TestThePullRequestStepIsGivenTheComparisonOfThePusherThatHasOne(t *testing.T) {
	w := newPushWorld()
	pusher := &comparingPusher{fakePusher: w.pusher, asked: make(chan [2]string, 5), answer: true}
	f := newFakePullRequests()
	f.compare = &[2]string{tipBefore, tipAfter}
	w.pusher.answer = func(int) (push.Result, error) { return ownPush(push.Pushed), nil }
	start(t, w.world.with(func(o *Options) {
		o.Config.SyncInterval = 30 * time.Second
		o.NewPusher = func(push.Options) (Pusher, error) { return pusher, nil }
		o.PullRequests = f
	}))

	w.settle(t, changed(fileOne, scan.Modified, 1))

	if f.comparison == nil {
		t.Fatal("the pull request step was given no comparison, and the pusher has one")
	}
	if got := <-pusher.asked; got != [2]string{tipBefore, tipAfter} {
		t.Errorf("the pusher was asked about %v, want what the step asked", got)
	}
	if !f.compared || f.comparedErr != nil {
		t.Errorf("the step was told %t, %v, want what the pusher said: the same change", f.compared, f.comparedErr)
	}
}

func TestAPusherWithNoComparisonGivesThePullRequestStepNone(t *testing.T) {
	w := newPushWorld()
	f := newFakePullRequests()
	start(t, w.withPullRequests(f, push.Pushed))

	w.settle(t, changed(fileOne, scan.Modified, 1))

	<-f.heads
	if f.comparison != nil {
		t.Error("the pull request step was given a comparison that the pusher cannot make")
	}
}

// A pull that sees the volume and the followed branch agree says that nothing waits: a pull request that a person merged, or closed and
// then took its change out of the volume or out of the branch, is no more, and what the check said of it would otherwise stay until a
// push or a restart, with Synced and Ready saying so.
func TestAPullThatSeesTheTwoAgreeSaysThatNoPullRequestWaits(t *testing.T) {
	for name, state := range map[string]pullrequest.State{"a pull request that waits": pullrequest.Open, "one that was closed": pullrequest.Closed} {
		t.Run(name, func(t *testing.T) {
			w := newPushWorld()
			f := newFakePullRequests()
			f.after = func(int) (pullrequest.Status, error) {
				return pullrequest.Status{PullRequest: pullrequest.PullRequest{Number: 12, URL: pullRequestAt, State: state}}, nil
			}
			r := start(t, w.withPullRequests(f, push.Pushed))
			w.settle(t, changed(fileOne, scan.Modified, 1))
			if got, _ := pullRequestCheck(t, r); got.Reason == "" {
				t.Fatalf("pull request check = %+v, want it to say that the pull request is there", got)
			}

			w.puller.agreed.Store(true)
			nothingWaits := func() bool {
				got, _ := pullRequestCheck(t, r)
				return got.Outcome == outcomePassed && got.Reason == "" && strings.HasPrefix(got.Message, "no pull request waits")
			}
			for i := 0; i < 40 && !nothingWaits(); i++ {
				w.next(t, scanAnswer{})
			}
			if !nothingWaits() {
				got, _ := pullRequestCheck(t, r)
				t.Fatalf("pull request check = %+v, want it to say that no pull request waits, after a pull that saw the two agree", got)
			}

			// Nothing waits, so the pull request is not looked at again, until a push makes a new one.
			looks := f.lookCalls.Load()
			for range 5 {
				w.next(t, scanAnswer{})
			}
			if got := f.lookCalls.Load(); got != looks {
				t.Errorf("the pull request was looked at %d times after nothing waits", got-looks)
			}
			w.puller.agreed.Store(false)
			f.after = func(int) (pullrequest.Status, error) { return opened(13), nil }
			w.settleNext(t, changed(fileOne, scan.Modified, 2))
			if got, _ := pullRequestCheck(t, r); got.Reason != pullrequest.ReasonPullRequestOpen {
				t.Errorf("pull request check = %+v, want the pull request of the new change", got)
			}
			// The push makes a pull request that waits, which is looked at again.
			looks = f.lookCalls.Load()
			for range 3 {
				w.next(t, scanAnswer{})
			}
			if f.lookCalls.Load() == looks {
				t.Error("the pull request of the new change is not looked at")
			}
		})
	}
}
