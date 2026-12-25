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
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/agent/checkout"
	"github.com/treebind/treebind/internal/agent/commit"
	"github.com/treebind/treebind/internal/agent/diskspace"
	"github.com/treebind/treebind/internal/agent/git"
	"github.com/treebind/treebind/internal/agent/gittest"
	"github.com/treebind/treebind/internal/agent/heartbeat"
	"github.com/treebind/treebind/internal/agent/layout"
	"github.com/treebind/treebind/internal/agent/preflight"
	"github.com/treebind/treebind/internal/agent/pull"
	"github.com/treebind/treebind/internal/agent/scan"
)

// packLeft is the temporary file of the pack that an index-pack that was killed in the middle of a fetch leaves.
const packLeft = "objects/pack/tmp_pack_Qw34Er"

// removedPack is what a check says of the removal of it.
const removedPack = "removed the temporary object files that a Git command that failed left: " + packLeft

// fetchCommand is the subcommand of the errors of fetches.
const fetchCommand = "fetch"

// killedFetch is the error of a Git command that the kernel killed for memory.
var killedFetch = &git.Error{Subcommand: fetchCommand, ExitCode: 128, OOMKilled: true, MemoryLimit: 128 << 20,
	Stderr: "fatal: fetch-pack: invalid index-pack output"}

// memoryAgent is an agent with no writer lock, which there is then nothing for the fence to check.
func memoryAgent() *agent {
	return &agent{beats: heartbeat.New(nil), Options: Options{Now: time.Now, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}}
}

// A fetch that was killed leaves up to a pack of garbage on the claim, and a checkout that is opened, or fetched again, keeps
// what the tries before left: what is there is removed once the writer lock is held, before Git runs.
func TestTheCheckoutRemovesWhatAKilledGitLeftBeforeItBegins(t *testing.T) {
	gitDir := t.TempDir()
	left := plantLock(t, gitDir, packLeft)
	a := memoryAgent()
	a.Checkout = func(context.Context, checkout.Options) (checkout.Result, error) {
		if gittest.Exists(left) {
			t.Error("the temporary file was still there when the checkout began")
		}
		return checkout.Result{Outcome: checkout.Reopened, Branch: testBranch}, nil
	}

	result, _, _ := a.runCheckout(context.Background(), checkout.Options{Layout: layout.Layout{GitDir: gitDir}})

	if result.Outcome != preflight.Passed || !strings.Contains(result.Message, removedPack) || gittest.Exists(left) {
		t.Errorf("checkout = %+v, want it passed, with the temporary file removed and said", result)
	}
}

// anyFailure has a Git command that the kernel killed, one that the agent stopped at its time limit, which leaves what it was
// writing as well, and one that failed by itself. The agent cannot tell from the failure whether Git left something.
var anyFailure = map[string]error{
	"killed for memory": killedFetch,
	"timed out":         &git.Error{Subcommand: fetchCommand, Cause: git.ErrTimeout},
	"another":           &git.Error{Subcommand: fetchCommand, ExitCode: 128, Stderr: "fatal: the remote end hung up unexpectedly"},
}

func TestACheckoutThatFailedRemovesWhatItsGitLeft(t *testing.T) {
	for name, cause := range anyFailure {
		t.Run(name, func(t *testing.T) {
			gitDir := t.TempDir()
			a := memoryAgent()
			var left string
			a.Checkout = func(context.Context, checkout.Options) (checkout.Result, error) {
				left = plantLock(t, gitDir, packLeft)
				return checkout.Result{}, &checkout.Error{Reason: checkout.ReasonFetchFailed, Message: "the branch main cannot be fetched", Err: cause}
			}

			result, _, _ := a.runCheckout(context.Background(), checkout.Options{Layout: layout.Layout{GitDir: gitDir}})

			if result.Reason != checkout.ReasonFetchFailed || !strings.Contains(result.Message, removedPack) || gittest.Exists(left) {
				t.Errorf("checkout = %+v, want FetchFailed, with the temporary file removed and said", result)
			}
		})
	}
}

func TestAPullThatFailedRemovesWhatItsGitLeft(t *testing.T) {
	for name, cause := range anyFailure {
		t.Run(name, func(t *testing.T) {
			gitDir := t.TempDir()
			left := plantLock(t, gitDir, packLeft)
			failed := &pull.Error{Reason: pull.ReasonFetchFailed, Message: "the branch main cannot be fetched", Err: cause}
			l := &pulls{a: memoryAgent(), p: &progress{pulling: notTried(CheckPull, "waiting")},
				options: pull.Options{Layout: layout.Layout{GitDir: gitDir}}, puller: answeringPuller{failed}}

			l.once(context.Background())

			if got := l.p.pulling; got.Reason != pull.ReasonFetchFailed || !strings.Contains(got.Message, removedPack) || gittest.Exists(left) {
				t.Errorf("pull = %+v, want FetchFailed, with the temporary file removed and said", got)
			}
		})
	}
}

func TestACommitThatFailedRemovesWhatItsGitLeft(t *testing.T) {
	for name, cause := range anyFailure {
		t.Run(name, func(t *testing.T) {
			gitDir := t.TempDir()
			left := plantLock(t, gitDir, tempLeft)
			failed := &commit.Error{Reason: commit.ReasonCommitFailed, Message: "the changes cannot be committed", Err: cause}
			s := &scans{a: memoryAgent(), p: &progress{}, committer: refusedCommitter{failed}, layout: layout.Layout{GitDir: gitDir}}

			s.commitSettled(context.Background(), []scan.Change{{Path: settledFile, Kind: scan.Added}}, nil)

			if got := s.p.commit; got.Reason != commit.ReasonCommitFailed || !strings.Contains(got.Message, tempLeft) || gittest.Exists(left) {
				t.Errorf("commit = %+v, want CommitFailed, with the temporary file removed and said", got)
			}
		})
	}
}

// A checkout that fetched for nothing because Git was killed for memory downloads the history again at each try, so its wait
// grows to ten times that of other failures, and no room that the claim gains ends it early.
func TestACheckoutThatFetchedAndWasKilledForMemoryWaitsLonger(t *testing.T) {
	a := memoryAgent()
	a.RetryMin = time.Millisecond
	a.Free = func(string) (diskspace.Free, error) { return diskspace.Free{Bytes: 1 << 40}, nil }
	a.Checkout = func(context.Context, checkout.Options) (checkout.Result, error) {
		return checkout.Result{}, &checkout.Error{Reason: checkout.ReasonFetchFailed, Message: "x", Err: killedFetch, Fetched: true}
	}
	gitDir := t.TempDir()

	_, _, fetched := a.runCheckout(context.Background(), checkout.Options{Layout: layout.Layout{GitDir: gitDir}})

	if fetched == nil {
		t.Fatal("the failure is not one that fetched for nothing")
	}
	if enough := a.roomAgain(gitDir, fetched); enough != nil {
		t.Error("a claim with room would end the wait of a checkout that was killed for memory")
	}
	wait := 5 * time.Second
	for range 12 {
		wait = nextCheckoutWait(wait, fetched != nil, time.Minute)
	}
	if wait != 10*time.Minute {
		t.Errorf("the wait grows to %v, want 10m", wait)
	}
}

// A removal of what a killed Git left that fails before the checkout is said once in a checkout that fails, however often
// the agent tries to remove the files, and not in one that passed, whose message says only what it did.
func TestARemovalThatFailedBeforeTheCheckoutIsSaidOnceAndNotInACheckoutThatPassed(t *testing.T) {
	const refused = "were not removed, because the writer lock was lost"
	for name, c := range map[string]struct {
		err  error
		want int
	}{
		"a checkout that was killed for memory": {err: &checkout.Error{Reason: checkout.ReasonFetchFailed, Message: "x", Err: killedFetch}, want: 1},
		"a checkout without the room":           {err: &checkout.Error{Reason: checkout.ReasonInsufficientSpace, Message: "x"}, want: 1},
		"a checkout that passed":                {want: 0},
	} {
		t.Run(name, func(t *testing.T) {
			a := agentThatLostTheLock(t)
			gitDir := t.TempDir()
			plantLock(t, gitDir, packLeft)
			a.Checkout = func(context.Context, checkout.Options) (checkout.Result, error) {
				return checkout.Result{Outcome: checkout.Reopened, Branch: testBranch}, c.err
			}

			result, _, _ := a.runCheckout(context.Background(), checkout.Options{Layout: layout.Layout{GitDir: gitDir}})

			if got := strings.Count(result.Message, refused); got != c.want {
				t.Errorf("the message says %d times that the files were not removed, want %d: %s", got, c.want, result.Message)
			}
		})
	}
}
