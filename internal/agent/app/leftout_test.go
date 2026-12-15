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
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/commit"
	"github.com/mohanedmoh/treebind/internal/agent/scan"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

const aDatabase = "wal.db"

// inUse is a scan that finds a database whose changes are not committed because it is in use.
func inUse() scanAnswer {
	return scanAnswer{result: scan.Result{InUse: []scan.Database{{Path: aDatabase, Beside: aDatabase + "-wal"}}}}
}

func wantLeftOut(t *testing.T, r *running, when string, want ...status.LeftOut) {
	t.Helper()
	got := r.report(t).LeftOut
	if got == nil {
		t.Fatalf("%s: the report does not say what is left out, want %v", when, want)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: left out = %v, want %v", when, got, want)
	}
}

func TestTheReportSaysWhatIsLeftOutOnlyOnceAScanHasLooked(t *testing.T) {
	w := newWorld()
	r := start(t, w.with())
	w.scanner.awaitBegun(t)

	if got := r.report(t).LeftOut; got != nil {
		t.Errorf("left out = %v before the first scan ended, want the report not to say", got)
	}

	w.next(t, found())
	wantLeftOut(t, r, "after a scan that found nothing")
}

func TestADatabaseInUseCountsOnceItHasBeenLeftOutForFiveMinutes(t *testing.T) {
	w := newWorld()
	r := start(t, w.with())
	begun := w.scanner.awaitBegun(t)
	first := begun
	counted := status.LeftOut{Reason: status.LeftOutDatabaseInUse, Count: 1}

	for {
		at := begun
		begun = w.next(t, inUse())
		if at-first >= 5*time.Minute {
			wantLeftOut(t, r, "five minutes after it was first seen", counted)
			break
		}
		wantLeftOut(t, r, "before five minutes")
		if t.Failed() {
			t.FailNow()
		}
	}

	w.next(t, found())
	wantLeftOut(t, r, "once it is not in use")

	w.next(t, inUse())
	wantLeftOut(t, r, "in use again, its five minutes begin again")
}

func TestAFileThatACommitCannotTakeCountsAtOnceAndUntilItIsNoChange(t *testing.T) {
	for name, c := range map[string]struct {
		result commit.Result
		reason string
	}{
		"it cannot be read": {
			result: commit.Result{Outcome: commit.NothingToCommit, Unreadable: []string{fileOne}},
			reason: status.LeftOutUnreadable,
		},
		"it holds a secret": {
			result: commit.Result{Outcome: commit.NothingToCommit, Secrets: []commit.Secret{{Path: fileOne, Rules: []string{"github-pat"}}}},
			reason: status.LeftOutSecret,
		},
		"it is blocked": {
			result: commit.Result{Outcome: commit.NothingToCommit, Blocked: []commit.Blocked{{Path: fileOne, By: fileTwo}}},
			reason: status.LeftOutBlocked,
		},
		"it is larger than the limit": {
			result: commit.Result{Outcome: commit.NothingToCommit, Large: []commit.LargeFile{{Path: fileOne, Size: 3 << 20}}},
			reason: status.LeftOutLarge,
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			w.committer.answer = func(int, []scan.Change) (commit.Result, error) { return c.result, nil }
			r := start(t, w.with())

			w.settle(t, changed(fileOne, scan.Modified, 1))
			wantLeftOut(t, r, "after the commit", status.LeftOut{Reason: c.reason, Count: 1})

			w.next(t, found())
			wantLeftOut(t, r, "once the scan does not list it")
		})
	}
}

func TestABlockedFileCountsUntilACommitThatLooksAtItTakesIt(t *testing.T) {
	blockedFile := status.LeftOut{Reason: status.LeftOutBlocked, Count: 1}
	committed := commit.Result{Outcome: commit.Committed, Commit: testCommit, Files: 1}
	for name, c := range map[string]struct {
		next commit.Result
		err  error
		// others is true when the next commit is of another file alone, while the blocked one waits.
		others bool
		want   []status.LeftOut
	}{
		"it takes it":          {next: committed},
		"it failed":            {err: errors.New("no"), want: []status.LeftOut{blockedFile}},
		"it was put off":       {next: commit.Result{Outcome: commit.Deferred}, want: []status.LeftOut{blockedFile}},
		"it had its fill":      {next: commit.Result{Outcome: commit.Committed, Commit: testCommit, Rest: 1}, want: []status.LeftOut{blockedFile}},
		"it is of other files": {next: committed, others: true, want: []status.LeftOut{blockedFile}},
		"it changed under it": {next: commit.Result{Outcome: commit.NothingToCommit, Unsettled: []string{fileOne}},
			want: []status.LeftOut{blockedFile}},
		"a database came into use": {next: commit.Result{Outcome: commit.NothingToCommit, LeftForDatabase: []string{fileOne}},
			want: []status.LeftOut{blockedFile}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			w.committer.answer = func(n int, _ []scan.Change) (commit.Result, error) {
				if n == 1 {
					return commit.Result{Outcome: commit.NothingToCommit, Left: []string{fileOne},
						Blocked: []commit.Blocked{{Path: fileOne, By: fileOne + "/private.txt"}}}, nil
				}
				return c.next, c.err
			}
			r := start(t, w.with())
			w.settle(t, changed(fileOne, scan.Added, 1))
			w.handedOn(t)
			wantLeftOut(t, r, "after the commit that was blocked", blockedFile)

			for scans := 0; w.committer.calls.Load() < 2; scans++ {
				if scans == 20 {
					t.Fatal("there was no second commit")
				}
				if c.others {
					// The blocked file is written at every scan, so that it does not settle while the other file does.
					w.next(t, found(changed(fileOne, scan.Added, 10+int64(scans)), changed(fileTwo, scan.Added, 2)))
				} else {
					w.next(t, found(changed(fileOne, scan.Added, 1)))
				}
			}
			given := w.handedOn(t)
			if got := len(given) == 1 && given[0].Path == fileOne; got == c.others {
				t.Fatalf("the second commit was given %v, which is not what the case is about", given)
			}
			wantLeftOut(t, r, "after the second commit", c.want...)
		})
	}
}

// A scan names a database in use when it lists a file beside it, which a pattern of spec.paths need not leave out.
func TestADatabaseThatTheSpecLeavesOutIsNeverCounted(t *testing.T) {
	w := newWorld()
	r := start(t, w.with(func(o *Options) { o.Config.PathsExclude = []string{"*.db"} }))
	begun := w.scanner.awaitBegun(t)
	first := begun
	for {
		at := begun
		begun = w.next(t, inUse())
		wantLeftOut(t, r, "an excluded database")
		if t.Failed() || at-first > 6*time.Minute {
			break
		}
	}
}

// TestASecretIsTheFirstReasonOfTheReport holds that a file left out for a secret comes first, as the one that a person has
// to act on first, and that a commit that takes the file ends its count.
func TestASecretIsTheFirstReasonOfTheReport(t *testing.T) {
	w := newWorld()
	secret := commit.Result{Outcome: commit.NothingToCommit, Unreadable: []string{fileTwo}, Secrets: []commit.Secret{{Path: fileOne, Rules: []string{"x"}}}}
	w.committer.answer = func(call int, _ []scan.Change) (commit.Result, error) {
		if call == 1 {
			return secret, nil
		}
		return commit.Result{Outcome: commit.Committed, Commit: testCommit, Files: 1, Unreadable: []string{fileTwo}}, nil
	}
	r := start(t, w.with())

	w.settle(t, changed(fileOne, scan.Modified, 1), changed(fileTwo, scan.Modified, 1))
	wantLeftOut(t, r, "after the commit", status.LeftOut{Reason: status.LeftOutSecret, Count: 1}, status.LeftOut{Reason: status.LeftOutUnreadable, Count: 1})

	w.next(t, found(changed(fileOne, scan.Modified, 1), changed(fileTwo, scan.Modified, 1)))
	wantLeftOut(t, r, "after a commit that took the file", status.LeftOut{Reason: status.LeftOutUnreadable, Count: 1})
}

// TestAFileThatIsTooLargeIsTheSecondReasonOfTheReport holds that a file left out for its size comes after a secret and before
// a file that may not be read, and that a commit that no longer lists it ends its count.
func TestAFileThatIsTooLargeIsTheSecondReasonOfTheReport(t *testing.T) {
	w := newWorld()
	first := commit.Result{Outcome: commit.NothingToCommit, Unreadable: []string{fileTwo},
		Large: []commit.LargeFile{{Path: fileOne, Size: 3 << 20}}, Secrets: []commit.Secret{{Path: "key.pem", Rules: []string{"x"}}}}
	w.committer.answer = func(call int, _ []scan.Change) (commit.Result, error) {
		if call == 1 {
			return first, nil
		}
		return commit.Result{Outcome: commit.Committed, Commit: testCommit, Files: 1, Unreadable: []string{fileTwo}}, nil
	}
	r := start(t, w.with())

	w.settle(t, changed(fileOne, scan.Modified, 1), changed(fileTwo, scan.Modified, 1), changed("key.pem", scan.Added, 1))
	wantLeftOut(t, r, "after the commit", status.LeftOut{Reason: status.LeftOutSecret, Count: 1},
		status.LeftOut{Reason: status.LeftOutLarge, Count: 1}, status.LeftOut{Reason: status.LeftOutUnreadable, Count: 1})

	w.next(t, found(changed(fileOne, scan.Modified, 1), changed(fileTwo, scan.Modified, 1)))
	wantLeftOut(t, r, "after a commit that does not list the file any more", status.LeftOut{Reason: status.LeftOutUnreadable, Count: 1})
}
