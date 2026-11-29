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
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/commit"
	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
	"github.com/mohanedmoh/treebind/internal/agent/gittest"
	"github.com/mohanedmoh/treebind/internal/agent/heartbeat"
	"github.com/mohanedmoh/treebind/internal/agent/layout"
	"github.com/mohanedmoh/treebind/internal/agent/preflight"
	"github.com/mohanedmoh/treebind/internal/agent/pull"
	"github.com/mohanedmoh/treebind/internal/agent/scan"
)

func TestOnlyAWriteThatAFullVolumeRefusedMakesTheNextWaitGrow(t *testing.T) {
	refused := &pull.Error{Reason: pull.ReasonInsufficientSpace, Message: "x", Err: fmt.Errorf("git fetch failed: %w", syscall.ENOSPC)}
	// A fetch that is run again fetches again and fills the volume again, and the Git host is asked for it each time.
	if _, backs := pullResult(pull.Result{}, refused); !backs {
		t.Error("a write that the volume refused is tried again at the interval")
	}
	// A step that was not run costs one look at the volume, and goes on as soon as there is room.
	notRun := &pull.Error{Reason: pull.ReasonInsufficientSpace, Message: "x", Err: &diskspace.Shortfall{}}
	if _, backs := pullResult(pull.Result{}, notRun); backs {
		t.Error("a step that was not run makes the wait grow")
	}
}

// shortVolume is a volume that has less than the reserve free while short is set.
type shortVolume struct{ short atomic.Bool }

func (v *shortVolume) free(string) (diskspace.Free, error) {
	if v.short.Load() {
		return diskspace.Free{Bytes: diskspace.Reserve - 1}, nil
	}
	return diskspace.Free{Bytes: 1 << 30}, nil
}

func TestAnAgentOnAVolumeWithoutRoomSaysSoKeepsRunningAndGoesOnOnceThereIs(t *testing.T) {
	f := gittest.New(t)
	f.Publish(testBranch, map[string]string{jsonA: "a\n"})
	where := f.Layout(subDir)
	clock := newGatedClock()
	volume := &shortVolume{}
	probe := volume.free
	r := start(t, func(o *Options) {
		o.Config.MountPath, o.Config.SubPath = f.Claim, subDir
		o.Config.RepoURL, o.Config.RepoBranch = f.URL, testBranch
		o.Config.SyncInterval = testInterval
		o.SyncClock, o.SyncRandom = clock, func() float64 { return 0.5 }
		o.Checkout = func(ctx context.Context, options checkout.Options) (checkout.Result, error) {
			options.Git, options.FetchTimeout, options.Free = f.GitOptions(), time.Minute, probe
			return checkout.Open(ctx, options)
		}
		o.NewPuller = func(options pull.Options) (Puller, error) {
			options.Git, options.Free = f.GitOptions(), probe
			return pull.New(options)
		}
	})
	clock.wait(t).pass()
	waiting := clock.wait(t)

	volume.short.Store(true)
	f.Publish(testBranch, map[string]string{jsonB: "b\n"})
	// A file that a Git which was stopped left, which takes room.
	left := plantLock(t, where.GitDir, tempLeft)
	waiting.pass()
	waiting = clock.wait(t)

	got, _ := pullCheck(t, r)
	if got.Outcome != outcomeFailed || got.Reason != pull.ReasonInsufficientSpace || !strings.Contains(got.Message, "was not fetched") {
		t.Fatalf("pull = %+v, want InsufficientSpace", got)
	}
	if gittest.Exists(left) || !strings.Contains(got.Message, tempLeft) {
		t.Errorf("the temporary object file is there, and keeps the volume full: %s", got.Message)
	}
	if waiting.d != testInterval {
		t.Errorf("the wait is %v, want the interval", waiting.d)
	}
	if gittest.Exists(filepath.Join(where.WorkTree, jsonB)) {
		t.Error("the update was written")
	}

	volume.short.Store(false)
	waiting.pass()
	clock.wait(t)
	if got, _ = pullCheck(t, r); got.Outcome != outcomePassed || gittest.Read(t, where, jsonB) != "b\n" {
		t.Errorf("with room again: %+v", got)
	}
}

// A start with a checkout on a claim without the room comes to its pulls, whose pushes and repack go on, and the first pull
// that fetches refuses a repository that the checkout shares no history with, as the start would have (docs/adr/0017).
func TestAnAgentThatStartsAgainWithoutTheRoomComesToItsPulls(t *testing.T) {
	f := gittest.New(t)
	f.Publish(testBranch, map[string]string{jsonA: "a\n"})
	where := f.Layout(subDir)
	if _, err := checkout.Open(context.Background(), f.CheckoutOptions(where, testBranch)); err != nil {
		t.Fatal(err)
	}
	other := gittest.New(t)
	other.Publish(testBranch, map[string]string{jsonB: "b\n"})
	clock := newGatedClock()
	volume := &shortVolume{}
	volume.short.Store(true)
	probe := volume.free
	r := start(t, func(o *Options) {
		o.Config.MountPath, o.Config.SubPath = f.Claim, subDir
		o.Config.RepoURL, o.Config.RepoBranch = other.URL, testBranch
		o.Config.SyncInterval = testInterval
		o.SyncClock, o.SyncRandom = clock, func() float64 { return 0.5 }
		o.Checkout = func(ctx context.Context, options checkout.Options) (checkout.Result, error) {
			options.Git, options.FetchTimeout, options.Free = f.GitOptions(), time.Minute, probe
			return checkout.Open(ctx, options)
		}
		o.NewPuller = func(options pull.Options) (Puller, error) {
			options.Git, options.Free = f.GitOptions(), probe
			return pull.New(options)
		}
	})
	clock.wait(t).pass()
	waiting := clock.wait(t)
	if got, _ := pullCheck(t, r); got.Reason != pull.ReasonInsufficientSpace {
		t.Fatalf("pull = %+v, want InsufficientSpace", got)
	}

	volume.short.Store(false)
	waiting.pass()
	clock.wait(t)
	if got, _ := pullCheck(t, r); got.Reason != checkout.ReasonRepositoryMismatch || gittest.Exists(filepath.Join(where.WorkTree, jsonB)) {
		t.Errorf("pull = %+v, want the other repository refused", got)
	}
}

func TestACheckoutThatWaitsForRoomRemovesWhatAStoppedGitLeft(t *testing.T) {
	// With no writer lock there is nothing for the fence to check.
	a := &agent{}
	gitDir := t.TempDir()
	left := plantLock(t, gitDir, tempLeft)
	a.Checkout = func(context.Context, checkout.Options) (checkout.Result, error) {
		return checkout.Result{}, &checkout.Error{Reason: checkout.ReasonInsufficientSpace, Message: "not fetched", Err: errors.New("short")}
	}
	options := checkout.Options{}
	options.Layout.GitDir = gitDir

	result, _, _ := a.runCheckout(context.Background(), options)

	if result.Reason != checkout.ReasonInsufficientSpace || !strings.Contains(result.Message, tempLeft) || gittest.Exists(left) {
		t.Errorf("checkout = %+v", result)
	}
}

// As the copies of a take-back are (docs/adr/0045), which are written before the checkout and are not an error of it.
func TestAWriteBeforeTheCheckoutThatAFullVolumeRefusedSaysNoRoom(t *testing.T) {
	got := failedCheckout(fmt.Errorf("the take-back cannot copy its files: %w", &fs.PathError{Op: "copy", Path: "x", Err: syscall.ENOSPC}))
	if got.Reason != checkout.ReasonInsufficientSpace {
		t.Errorf("reason = %s, want InsufficientSpace", got.Reason)
	}
}

// A first checkout that lacks the room for its files fetches the branch at each try and takes it back, so it is not tried again every
// minute for ever as a repository that cannot be reached is: the wait grows to ten times as long (docs/adr/0051). A try that asked
// the repository for no object waits as any other does.
func TestOnlyACheckoutThatFetchedForNothingWaitsLongerThanOneThatFailsForAnotherReason(t *testing.T) {
	const retryMax = time.Minute
	for fetched, limit := range map[bool]time.Duration{true: 10 * retryMax, false: retryMax} {
		a := &agent{}
		a.Checkout = func(context.Context, checkout.Options) (checkout.Result, error) {
			return checkout.Result{}, &checkout.Error{Reason: checkout.ReasonInsufficientSpace, Message: "x", Fetched: fetched}
		}
		options := checkout.Options{}
		options.Layout.GitDir = t.TempDir()
		_, _, said := a.runCheckout(context.Background(), options)

		wait := 5 * time.Second
		for range 12 {
			wait = nextCheckoutWait(wait, said != nil, retryMax)
		}
		if wait != limit {
			t.Errorf("fetched %t: the wait grows to %v, want %v", fetched, wait, limit)
		}
	}
	// A wait that grew for a fetch is not kept after a failure of another kind.
	if got := nextCheckoutWait(8*time.Minute, false, retryMax); got != retryMax {
		t.Errorf("wait = %v, want %v", got, retryMax)
	}
}

type refusedCommitter struct{ err error }

func (c refusedCommitter) Commit(context.Context, []scan.Change) (commit.Result, error) {
	return commit.Result{}, c.err
}

// settledFile is the file that the commits of these tests are asked for.
const settledFile = "settled.txt"

// What a Git that was stopped left among the objects keeps the volume full, and a commit that is not made for want of room is
// where nothing else would ever come to remove it: a push does not write, and a pull may find nothing new.
func TestACommitThatWasRefusedForRoomRemovesWhatAStoppedGitLeft(t *testing.T) {
	gitDir := t.TempDir()
	left := plantLock(t, gitDir, tempLeft)
	a := &agent{Options: Options{Now: time.Now, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	refused := &commit.Error{Reason: commit.ReasonInsufficientSpace, Message: "nothing was committed: the volume has 1.0 MiB free",
		Err: errors.New("short")}
	s := &scans{a: a, p: &progress{}, committer: refusedCommitter{refused}, layout: layout.Layout{GitDir: gitDir}}

	committed := s.commitSettled(context.Background(), []scan.Change{{Path: settledFile, Kind: scan.Added}})

	got := s.p.commit
	if committed || got.Outcome != preflight.Failed || got.Reason != commit.ReasonInsufficientSpace ||
		!strings.Contains(got.Message, "removed the temporary object file that a Git command that failed left: "+tempLeft) {
		t.Errorf("commit = %+v, committed %t", got, committed)
	}
	if gittest.Exists(left) {
		t.Error("the temporary object file is there, and keeps the volume full")
	}

	// Another failure does not look: Git left nothing that a commit that failed for another cause is the matter of.
	left = plantLock(t, gitDir, tempLeft)
	s.committer = refusedCommitter{&commit.Error{Reason: commit.ReasonCommitFailed, Message: "git commit failed", Err: errors.New("x")}}
	s.commitSettled(context.Background(), []scan.Change{{Path: settledFile, Kind: scan.Added}})
	if !gittest.Exists(left) || strings.Contains(s.p.commit.Message, "temporary") {
		t.Errorf("commit = %+v, want nothing removed for a commit that failed for another cause", s.p.commit)
	}
}

// A full volume can refuse the check of the writer lock before the lock files that a stopped Git left are removed, or their
// removal, as a file system that writes its metadata anew for a removal does. That is a want of room as any other, and what
// the stopped Git left among the objects is removed.
func TestALockFileThatAFullVolumeDoesNotLetBeRemovedSaysNoRoomAndRemovesWhatAStoppedGitLeft(t *testing.T) {
	full := fmt.Errorf("%w, so the lock files that a Git command that was stopped left (index.lock) were not removed: %w", errFence,
		&fs.PathError{Op: "open", Path: "slot", Err: syscall.ENOSPC})
	clearLockFiles = func(context.Context, string, func(context.Context) error) ([]string, error) { return nil, full }
	t.Cleanup(func() { clearLockFiles = clearLocks })
	quiet := func() *agent {
		return &agent{beats: heartbeat.New(nil), Options: Options{Now: time.Now, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	}
	for name, try := range map[string]func(t *testing.T, gitDir string) *preflight.Result{
		"before a commit": func(t *testing.T, gitDir string) *preflight.Result {
			s := &scans{a: quiet(), p: &progress{}, committer: refusedCommitter{errors.New("committed")}, layout: layout.Layout{GitDir: gitDir}}
			s.commitSettled(context.Background(), []scan.Change{{Path: settledFile, Kind: scan.Added}})
			return s.p.commit
		},
		"before a pull": func(t *testing.T, gitDir string) *preflight.Result {
			puller := &neverPuller{}
			l := &pulls{a: quiet(), p: &progress{pulling: notTried(CheckPull, "waiting")}, options: pull.Options{Layout: layout.Layout{GitDir: gitDir}},
				puller: puller}
			l.once(context.Background())
			if puller.called {
				t.Error("the pull was made")
			}
			return l.p.pulling
		},
		"before the checkout": func(t *testing.T, gitDir string) *preflight.Result {
			a := quiet()
			a.Checkout = func(context.Context, checkout.Options) (checkout.Result, error) {
				t.Error("the checkout was made")
				return checkout.Result{}, nil
			}
			result, _, _ := a.runCheckout(context.Background(), checkout.Options{Layout: layout.Layout{GitDir: gitDir}})
			return &result
		},
	} {
		t.Run(name, func(t *testing.T) {
			gitDir := t.TempDir()
			left := plantLock(t, gitDir, tempLeft)

			got := try(t, gitDir)

			if got.Outcome != preflight.Failed || got.Reason != diskspace.ReasonInsufficientSpace ||
				!strings.Contains(got.Message, "removed the temporary object file that a Git command that failed left: "+tempLeft) {
				t.Errorf("result = %+v", got)
			}
			if gittest.Exists(left) {
				t.Error("the temporary object file is there, and keeps the volume full")
			}
		})
	}
}

// The wait after a checkout that fetched for nothing grows to ten minutes, for a claim that stays full, and ends as soon as the
// claim has what the checkout lacked.
func TestTheLongWaitOfACheckoutEndsOnceTheClaimHasRoom(t *testing.T) {
	var free atomic.Int64
	free.Store(1 << 20)
	a := &agent{Options: Options{RetryMin: 5 * time.Millisecond, Free: func(string) (diskspace.Free, error) {
		return diskspace.Free{Bytes: free.Load()}, nil
	}}}
	for name, refused := range map[string]*checkout.Error{
		"the files did not fit":        {Reason: checkout.ReasonInsufficientSpace, Fetched: true, Err: &diskspace.Shortfall{Need: diskspace.Need{Bytes: 64 << 20}}},
		"the volume refused the fetch": {Reason: checkout.ReasonInsufficientSpace, Fetched: true, Err: syscall.ENOSPC},
	} {
		t.Run(name, func(t *testing.T) {
			free.Store(1 << 20)
			ended := make(chan bool, 1)
			go func() { ended <- a.waitCheckout(context.Background(), time.Hour, t.TempDir(), refused) }()

			// Room that is not what was lacked does not end it.
			time.Sleep(50 * time.Millisecond)
			free.Store(2 << 20)
			select {
			case <-ended:
				t.Fatal("the wait ended with too little room")
			case <-time.After(50 * time.Millisecond):
			}
			free.Store(64 << 20)
			select {
			case ok := <-ended:
				if !ok {
					t.Error("the wait says that the agent was told to stop")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the wait did not end once the claim had room")
			}
		})
	}
	// Another failure waits as it did.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if a.waitCheckout(ctx, time.Hour, t.TempDir(), nil) {
		t.Error("a wait after another failure ended before its time")
	}
}
