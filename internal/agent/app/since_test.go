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
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/preflight"
	"github.com/mohanedmoh/treebind/internal/agent/pull"
	"github.com/mohanedmoh/treebind/internal/agent/push"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// A failed check says since when it has failed with its reason (docs/adr/0090): the time of the first failed result of the run,
// kept by the publishes that come after it while the check fails with the same reason, a new time when the reason changes, and
// none once the check passes or is skipped. Each check has its own, the Reachability of the report too.
func TestAFailedCheckSaysSinceWhenItBeganToFailWithItsReason(t *testing.T) {
	clock := &pinnedClock{now: at(1)}
	a := &agent{Options: Options{Now: clock.Now}}
	p := &progress{}
	failed := func(check, reason string) *preflight.Result {
		return &preflight.Result{Check: check, Outcome: preflight.Failed, Reason: reason, Message: "it failed"}
	}
	passed := func(check string) *preflight.Result {
		return &preflight.Result{Check: check, Outcome: preflight.Passed, Message: "it passed"}
	}
	expect := func(when, name string, want time.Time) {
		t.Helper()
		report := a.report()
		checks := report.Checks
		if report.Reachability != nil {
			checks = append(checks, *report.Reachability)
		}
		for _, check := range checks {
			if check.Name != name {
				continue
			}
			if !check.Since.Equal(want) || !check.Since.IsZero() && check.Since.Location() != time.UTC {
				t.Errorf("%s: %s has since %s, want %s in UTC", when, name, check.Since, want.UTC())
			}
			return
		}
		t.Errorf("%s: the report has no check %s", when, name)
	}
	none := time.Time{}

	p.pulling, p.push = passed(CheckPull), failed(CheckPush, push.ReasonNonFastForward)
	a.publish(p)
	expect("after the first push that failed", CheckPush, at(1))
	expect("after a pull that passed", CheckPull, none)

	// The same result published again, as with a note of the pull, and the next try that fails with the same reason keep it.
	clock.set(at(2))
	a.publish(p)
	clock.set(at(3))
	p.push = failed(CheckPush, push.ReasonNonFastForward)
	a.publish(p)
	expect("after the next push that failed with the same reason", CheckPush, at(1))

	// The pull fails too, and has its own.
	clock.set(at(4))
	p.pulling = failed(CheckPull, pull.ReasonFetchFailed)
	p.reachability = failed(status.CheckReachability, "ConnectionRefused")
	a.publish(p)
	expect("after the first pull that failed", CheckPull, at(4))
	expect("after the first pull that failed", status.CheckReachability, at(4))
	expect("after the first pull that failed", CheckPush, at(1))

	// Another reason is another run.
	clock.set(at(5))
	p.push = failed(CheckPush, push.ReasonPushFailed)
	a.publish(p)
	expect("after a push that failed with another reason", CheckPush, at(5))
	expect("after a push that failed with another reason", CheckPull, at(4))
	expect("after a push that failed with another reason", status.CheckReachability, at(4))

	// A pass ends the run, and the failure after it starts a new one, with the reason of the run before as well.
	clock.set(at(6))
	p.push = passed(CheckPush)
	a.publish(p)
	expect("after a push that passed", CheckPush, none)
	clock.set(at(7))
	p.push = failed(CheckPush, push.ReasonPushFailed)
	a.publish(p)
	expect("after a push that failed after one that passed", CheckPush, at(7))

	// So does a step that is skipped, as the steps after a volume check that fails are.
	clock.set(at(8))
	p.pulling = notTried(CheckPull, "not tried, because a volume check failed")
	p.reachability = nil
	a.publish(p)
	expect("after a pull that was skipped", CheckPull, none)
	clock.set(at(9))
	p.pulling = failed(CheckPull, pull.ReasonFetchFailed)
	p.reachability = failed(status.CheckReachability, "ConnectionRefused")
	a.publish(p)
	expect("after a pull that failed after one that was skipped", CheckPull, at(9))
	expect("after the host was not known for a while", status.CheckReachability, at(9))
	expect("after a pull that failed after one that was skipped", CheckPush, at(7))
}

// The Push check of the report says since the first push of a run that failed with its reason, as the loop pushes, and the
// operator reads it from the report as it is served.
func TestThePushCheckSaysSinceTheFirstPushThatFailedWithItsReason(t *testing.T) {
	w := newPushWorld()
	clock := &pinnedClock{now: at(0)}
	w.pusher.answer = func(n int) (push.Result, error) {
		switch n {
		case 1, 2:
			return push.Result{}, pushFailure(push.ReasonNonFastForward, "the branch main of the repository has commits that the checkout does not")
		case 3:
			return push.Result{}, pushFailure(push.ReasonPushFailed, "no route to host")
		}
		return pushed(1), nil
	}
	r := start(t, w.with(func(o *Options) {
		o.Config.SyncInterval = 3 * time.Second
		o.Now = clock.Now
	}))
	w.scanner.awaitBegun(t)

	// The scans are 3 seconds apart, and the clock of the report is set to a second of its own before each.
	var pushedAt []time.Time
	var since []time.Time
	for i := 1; i <= 60 && w.pusher.calls.Load() < 4; i++ {
		clock.set(at(i))
		before := w.pusher.calls.Load()
		w.next(t, scanAnswer{})
		if w.pusher.calls.Load() == before {
			continue
		}
		got, _ := pushCheck(t, r)
		pushedAt, since = append(pushedAt, at(i)), append(since, got.Since)
	}
	if len(pushedAt) != 4 {
		t.Fatalf("the pusher was called %d times, want 4", len(pushedAt))
	}
	for i, want := range []time.Time{pushedAt[0], pushedAt[0], pushedAt[2], {}} {
		if !since[i].Equal(want) {
			t.Errorf("after push %d the Push check has since %s, want %s", i+1, since[i], want.UTC())
		}
	}
}
