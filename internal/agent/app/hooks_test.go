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
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/commit"
	"github.com/mohanedmoh/treebind/internal/agent/hook"
	"github.com/mohanedmoh/treebind/internal/agent/pull"
	"github.com/mohanedmoh/treebind/internal/agent/scan"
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

// reopened is a checkout that was made before, so that the hooks owe nothing for it.
func reopened(context.Context, checkout.Options) (checkout.Result, error) {
	return checkout.Result{Outcome: checkout.Reopened, Branch: testBranch, Commit: testCommit}, nil
}

// The files that a checkout cloned or adopted are files that the hooks were never told of, and they are told after the first pull, whatever
// it finds. A checkout that was made before has been told of them.
func TestAnAfterPullHookIsToldOfTheFilesOfTheFirstCheckoutAfterTheFirstPull(t *testing.T) {
	for _, tc := range []struct {
		name string
		made func(context.Context, checkout.Options) (checkout.Result, error)
		want []hook.Event
	}{
		{"cloned", cloned, []hook.Event{{Point: hook.AfterPull, To: testCommit}}},
		{"adopted", func(context.Context, checkout.Options) (checkout.Result, error) {
			return checkout.Result{Outcome: checkout.Adopted, Branch: testBranch, Commit: testCommit}, nil
		}, []hook.Event{{Point: hook.AfterPull, To: testCommit}}},
		{"reopened", reopened, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := &hookLog{}
			f := newFakePuller()
			change, options := withPuller(f, &loopClock{})
			start(t, func(o *Options) { change(o); o.Checkout = tc.made; withHook(hook.AfterPull, "import", log)(o) })
			f.awaitBegun(t)
			pulled := <-options

			f.answer(t, upToDate(testCommit))
			f.answer(t, upToDate(testCommit))

			var want []hook.Event
			for _, event := range tc.want {
				event.Dir = pulled.Layout.WorkTree
				want = append(want, event)
			}
			if got := log.told(); !reflect.DeepEqual(got, want) {
				t.Errorf("the hook was told %+v, want %+v: once, after the first pull, for a checkout that was made now", got, want)
			}
		})
	}
}

func TestAnAfterPullHookRunsAfterAPullThatMovedTheCheckoutAndOnlyThen(t *testing.T) {
	log := &hookLog{}
	f := newFakePuller()
	change, options := withPuller(f, &loopClock{})
	start(t, func(o *Options) { change(o); o.Checkout = reopened; withHook(hook.AfterPull, "import", log)(o) })
	f.awaitBegun(t)
	pulled := <-options

	f.answer(t, advanced(testCommit, otherCommit))
	f.answer(t, upToDate(otherCommit))
	f.answer(t, answer{result: pull.Result{Outcome: pull.Ahead, Branch: testBranch, From: otherCommit, To: otherCommit}})
	f.answer(t, failedPull(pull.ReasonPullFailed, "nothing answered"))
	f.answer(t, answer{result: pull.Result{Outcome: pull.Resolved, Branch: testBranch, From: otherCommit, To: testCommit}})
	f.answer(t, upToDate(testCommit))

	want := []hook.Event{
		{Point: hook.AfterPull, Dir: pulled.Layout.WorkTree, From: testCommit, To: otherCommit},
		{Point: hook.AfterPull, Dir: pulled.Layout.WorkTree, From: otherCommit, To: testCommit},
	}
	if got := log.told(); !reflect.DeepEqual(got, want) {
		t.Errorf("the hook was told %+v, want %+v: after the pull that advanced, and the one that resolved, and no other", got, want)
	}
}

// A hook that fails at every pull is said once in the log, as long as it fails the same way, and the Pull check says it each time.
func TestAnAfterPullHookThatKeepsFailingTheSameWayIsSaidOnceInTheLog(t *testing.T) {
	log := &hookLog{}
	f := newFakePuller()
	change, _ := withPuller(f, &loopClock{})
	r := start(t, func(o *Options) {
		change(o)
		o.Checkout = reopened
		withHook(hook.AfterPull, "import", log, errHookBoom, errHookBoom, errHookBoom)(o)
	})
	f.awaitBegun(t)

	f.answer(t, advanced(testCommit, otherCommit))
	f.answer(t, upToDate(otherCommit))
	f.answer(t, upToDate(otherCommit))
	got, _ := pullCheck(t, r)

	if !strings.Contains(got.Message, "boom") {
		t.Errorf("pull = %+v, want the failure in the Pull check at each pull", got)
	}
	if n := strings.Count(r.logs.String(), "a hook of the loop failed"); n != 1 {
		t.Errorf("the log says the failure %d times, want once", n)
	}
}

// A failure that comes back after the hook has run well is a new failure, and is said again.
func TestAnAfterPullHookThatFailsAgainAfterRunningWellIsSaidAgain(t *testing.T) {
	log := &hookLog{}
	f := newFakePuller()
	change, _ := withPuller(f, &loopClock{})
	r := start(t, func(o *Options) {
		change(o)
		o.Checkout = reopened
		withHook(hook.AfterPull, "import", log, errHookBoom, nil, errHookBoom)(o)
	})
	f.awaitBegun(t)

	f.answer(t, advanced(testCommit, otherCommit))
	f.answer(t, upToDate(otherCommit))
	f.answer(t, advanced(otherCommit, testCommit))
	pullCheck(t, r)

	if n := strings.Count(r.logs.String(), "a hook of the loop failed"); n != 2 {
		t.Errorf("the log says the failure %d times, want twice, once for each time that it began", n)
	}
}

// The commits that a hook missed are the whole range that it is told when the next pull moves on, and not only the commits of that pull.
func TestAnAfterPullHookThatFailedIsToldTheWholeRangeWhenTheNextPullMovesOn(t *testing.T) {
	const thirdCommit = "89abcdef0123456789abcdef0123456789abcdef"
	log := &hookLog{}
	f := newFakePuller()
	change, _ := withPuller(f, &loopClock{})
	r := start(t, func(o *Options) {
		change(o)
		o.Checkout = reopened
		withHook(hook.AfterPull, "import", log, errHookBoom)(o)
	})
	f.awaitBegun(t)

	f.answer(t, advanced(testCommit, otherCommit))
	pullCheck(t, r)
	f.answer(t, advanced(otherCommit, thirdCommit))
	pullCheck(t, r)

	told := log.told()
	if len(told) != 2 || told[1].From != testCommit || told[1].To != thirdCommit {
		t.Errorf("the hook was told %+v, want the second run to cover the commits from the one that it missed to the last", told)
	}
}

// A pull that failed has moved nothing, so the hooks that are owed wait for a pull that went well.
func TestAnAfterPullHookThatIsOwedDoesNotRunAfterAPullThatFailed(t *testing.T) {
	log := &hookLog{}
	f := newFakePuller()
	change, _ := withPuller(f, &loopClock{})
	r := start(t, func(o *Options) {
		change(o)
		o.Checkout = reopened
		withHook(hook.AfterPull, "import", log, errHookBoom)(o)
	})
	f.awaitBegun(t)

	f.answer(t, advanced(testCommit, otherCommit))
	pullCheck(t, r)
	f.answer(t, failedPull(pull.ReasonFetchFailed, "the repository cannot be asked for the branch main: connection refused"))
	pullCheck(t, r)

	if n := len(log.told()); n != 1 {
		t.Fatalf("the hook ran %d times, want no run after a pull that failed", n)
	}

	f.answer(t, upToDate(otherCommit))
	pullCheck(t, r)

	if n := len(log.told()); n != 2 {
		t.Errorf("the hook ran %d times, want it run again by the pull that went well", n)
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
