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

package push

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treebind/treebind/internal/agent/pushed"
)

// A Treebind in pull request mode pushes the commits of its checkout to a branch of its own, and replaces that branch only over
// what it pushed there last (docs/adr/0082).

const (
	ownName = "treebind/team/dashboards"
	ownRef  = headsPrefix + ownName

	// followedWithADirectory is a followed branch that has a branch below it, which the own branch must not be.
	followedWithADirectory = "feature/x"
)

// ownWorld is a world whose agent pushes to the branch ownName.
func ownWorld(t *testing.T, change ...func(*Options)) *world {
	t.Helper()
	return newWorld(t, base, append(change, func(o *Options) { o.OwnBranch = ownName })...)
}

// hostRef is where a ref of the repository is, or empty.
func (w *world) hostRef(ref string) string {
	w.t.Helper()
	out, err := w.f.PlainErr(w.f.Bare, nil, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// record is what the checkout holds of where it last pushed its own branch.
func (w *world) record() string {
	w.t.Helper()
	out, err := w.f.PlainErr(w.l.WorkTree, []string{"GIT_DIR=" + w.l.GitDir, "GIT_WORK_TREE=" + w.l.WorkTree},
		"rev-parse", "--verify", "--quiet", remotePrefix+ownName)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// aPersonCommits puts a commit of a person on the own branch of the repository, on top of what it is at, or of main when it has
// none, and returns it.
func (w *world) aPersonCommits() string {
	w.t.Helper()
	parent := w.hostRef(ownRef)
	if parent == "" {
		parent = w.hostRef(headsPrefix + branchMain)
	}
	tree := strings.TrimSpace(w.f.Plain(w.f.Bare, "rev-parse", parent+"^{tree}"))
	commit := strings.TrimSpace(w.f.Plain(w.f.Bare, "commit-tree", tree, "-p", parent, "-m", "a person"))
	w.f.Plain(w.f.Bare, "update-ref", ownRef, commit)
	return commit
}

// rewrite makes the commits of the checkout again on the tip of the repository, as a resolution that follows the repository does,
// so that the new head does not descend from the old one, and returns it.
func (w *world) rewrite() string {
	w.t.Helper()
	w.f.InCheckout(w.l, "reset", "-q", "--hard", remotePrefix+branchMain)
	return w.commit(fileA, "written again\n")
}

// wantMainUntouched checks that the branch that the checkout follows is where it was, in the repository and in the checkout.
func (w *world) wantMainUntouched(tip string) {
	w.t.Helper()
	if w.remoteTip() != tip {
		w.t.Errorf("the branch %s of the repository moved to %s, want %s: it is not what this agent pushes to", branchMain, w.remoteTip(), tip)
	}
	if w.tracking() != tip {
		w.t.Errorf("the tracking ref of %s is %s, want %s: a push to the own branch says nothing of it", branchMain, w.tracking(), tip)
	}
}

func TestTheFirstPushGoesToANewOwnBranchAndNotToTheFollowedOne(t *testing.T) {
	w := ownWorld(t)
	main := w.remoteTip()
	head := w.commit(fileB, "b\n")

	got := w.mustPush()

	if got.Outcome != Pushed || !got.OwnBranch || got.Replaced || got.Branch != ownName || got.From != "" || got.To != head || got.Commits != 1 {
		t.Errorf("result = %+v, want one commit pushed to the new own branch %s, not replacing", got, ownName)
	}
	if w.hostRef(ownRef) != head {
		t.Errorf("the own branch of the repository is at %q, want %s", w.hostRef(ownRef), head)
	}
	if w.record() != head {
		t.Errorf("the checkout records %q for its own branch, want %s", w.record(), head)
	}
	w.wantMainUntouched(main)
}

func TestACommitAfterThatIsAFastForwardOfTheOwnBranch(t *testing.T) {
	w := ownWorld(t)
	main := w.remoteTip()
	first := w.commit(fileB, "b\n")
	w.mustPush()
	second := w.commit(fileB, "b again\n")

	got := w.mustPush()

	if got.Outcome != Pushed || got.Replaced || got.From != first || got.To != second || got.Commits != 1 {
		t.Errorf("result = %+v, want one commit sent as a fast-forward from %s", got, first)
	}
	if w.hostRef(ownRef) != second || w.record() != second {
		t.Errorf("the own branch is at %q and recorded at %q, want %s", w.hostRef(ownRef), w.record(), second)
	}
	w.wantMainUntouched(main)
}

func TestACheckoutThatWasMadeAgainReplacesTheOwnBranchWhereItIsAtTheRecord(t *testing.T) {
	w := ownWorld(t)
	main := w.remoteTip()
	first := w.commit(fileB, "b\n")
	w.mustPush()
	again := w.rewrite()

	got := w.mustPush()

	if got.Outcome != Pushed || !got.Replaced || got.From != first || got.To != again {
		t.Errorf("result = %+v, want the branch replaced, from %s to %s", got, first, again)
	}
	if w.hostRef(ownRef) != again || w.record() != again {
		t.Errorf("the own branch is at %q and recorded at %q, want %s", w.hostRef(ownRef), w.record(), again)
	}
	w.wantMainUntouched(main)
}

func TestAPersonsCommitOnTheOwnBranchIsNeverWrittenOver(t *testing.T) {
	for name, change := range map[string]func(w *world){
		"when the branch has to be replaced": func(w *world) { w.rewrite() },
		"when only a commit is added":        func(w *world) { w.commit(fileB, "more\n") },
	} {
		t.Run(name, func(t *testing.T) {
			w := ownWorld(t)
			first := w.commit(fileB, "b\n")
			w.mustPush()
			person := w.aPersonCommits()
			change(w)

			_, err := w.push()

			failure := w.wantFailure(err, ReasonPushRejected)
			if !strings.Contains(failure.Message, ownName) || !strings.Contains(failure.Message, person) {
				t.Errorf("message = %q, want the branch and the commit that it is at named", failure.Message)
			}
			if w.hostRef(ownRef) != person {
				t.Errorf("the own branch is at %q, want the commit of the person, %s", w.hostRef(ownRef), person)
			}
			if w.record() != first {
				t.Errorf("the record is %q, want %s: nothing was pushed", w.record(), first)
			}
		})
	}
}

func TestABranchThatWasThereBeforeIsNotTaken(t *testing.T) {
	w := ownWorld(t)
	person := w.aPersonCommits()
	w.commit(fileB, "b\n")

	_, err := w.push()

	_ = w.wantFailure(err, ReasonPushRejected)
	if w.hostRef(ownRef) != person {
		t.Errorf("the own branch is at %q, want the commit of the person, %s", w.hostRef(ownRef), person)
	}
	if w.record() != "" {
		t.Errorf("the checkout records %q for a branch that it did not push", w.record())
	}
}

func TestAnOwnBranchThatIsBehindIsAFastForwardEvenWithNoRecord(t *testing.T) {
	w := ownWorld(t)
	w.commit(fileB, "b\n")
	w.mustPush()
	w.f.InCheckout(w.l, "update-ref", "-d", remotePrefix+ownName)
	second := w.commit(fileB, "b again\n")

	got := w.mustPush()

	if got.Outcome != Pushed || got.Replaced || got.To != second || w.hostRef(ownRef) != second {
		t.Errorf("result = %+v, own branch at %q, want a fast-forward to %s with no lease", got, w.hostRef(ownRef), second)
	}
	if w.record() != second {
		t.Errorf("the record is %q, want it made again as %s", w.record(), second)
	}
}

func TestNothingIsSentWhenTheOwnBranchIsAlreadyAtTheHead(t *testing.T) {
	w := ownWorld(t)
	head := w.commit(fileB, "b\n")
	w.mustPush()
	marker := filepath.Join(t.TempDir(), "pushed")
	w.installHook("#!/bin/sh\necho pushed >> '" + marker + "'\n")

	got := w.mustPush()

	if got.Outcome != NothingToPush || got.To != head {
		t.Errorf("result = %+v, want nothing to push", got)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a push was made for a branch that is at the head already")
	}
}

func TestAnOwnBranchPushStillRefusesACommitOutsideTheScope(t *testing.T) {
	w := ownWorld(t)
	main := w.remoteTip()
	planted := w.plant(workflow, onPush)
	w.commit(fileB, "mine\n")

	_, err := w.push()

	w.refused(err, planted, workflow)
	if w.hostRef(ownRef) != "" {
		t.Error("the planted commit reached the own branch")
	}
	w.wantMainUntouched(main)
}

func TestTheWriterLockIsCheckedBeforeTheOwnBranchPushAndBeforeTheRecordMoves(t *testing.T) {
	w := ownWorld(t)
	head := w.commit(fileB, "b\n")
	w.fence = func(context.Context) error {
		if w.fenced.Load() > 2 {
			return errors.New("the writer lock is another agent's")
		}
		return nil
	}

	got := w.mustPush()

	if got.Outcome != Pushed || w.hostRef(ownRef) != head {
		t.Fatalf("result = %+v, own branch at %q, want the push made: the repository took it", got, w.hostRef(ownRef))
	}
	if w.record() != "" {
		t.Errorf("the record is %q, want none: a write that is made without the lock is not made", w.record())
	}
	if !strings.Contains(got.Warning, "writer lock") {
		t.Errorf("warning = %q, want it to say that the writer lock could not be checked", got.Warning)
	}
	if n := w.fenced.Load(); n != 3 {
		t.Errorf("the writer lock was checked %d times, want before the check of what is sent, before the push and before the record", n)
	}
}

func TestAPushWithoutTheWriterLockIsNotMadeToTheOwnBranch(t *testing.T) {
	w := ownWorld(t)
	w.commit(fileB, "b\n")
	w.fence = func(context.Context) error { return errors.New("the writer lock is another agent's") }
	sessions := w.f.Sessions()

	_, err := w.push()

	_ = w.wantFailure(err, ReasonPushFailed)
	if w.hostRef(ownRef) != "" || w.f.Sessions() != sessions {
		t.Error("the repository was asked, or pushed to, without the lock")
	}
}

func TestAnOwnBranchThatMovedAfterTheLookIsNotReplacedAndSaysSo(t *testing.T) {
	w := ownWorld(t)
	w.commit(fileB, "b\n")
	w.mustPush()
	w.rewrite()
	var person string
	// The branch is looked at, found where the agent left it, and a person pushes before the agent does.
	w.fence = func(context.Context) error {
		if w.fenced.Load() == 5 {
			person = w.aPersonCommits()
		}
		return nil
	}

	_, err := w.push()

	failure := w.wantFailure(err, ReasonPushRejected)
	if !strings.Contains(failure.Message, "moved") {
		t.Errorf("message = %q, want it to say that the branch moved", failure.Message)
	}
	if person == "" || w.hostRef(ownRef) != person {
		t.Errorf("the own branch is at %q, want the commit of the person, %q", w.hostRef(ownRef), person)
	}
}

func TestNewRefusesAnOwnBranchThatCannotWork(t *testing.T) {
	w := newWorld(t, base)
	good := Options{Layout: w.l, URL: w.f.URL, Branch: branchMain, Git: w.f.GitOptions()}
	for name, own := range map[string]string{
		"the followed branch": branchMain,
		"a flag":              "-f",
		"two dots":            "a..b",
		"a lock":              "a.lock",
	} {
		o := good
		o.OwnBranch = own
		if _, err := New(o); err == nil {
			t.Errorf("New took %s as the own branch", name)
		}
	}
	o := good
	o.OwnBranch, o.Path = ownName, "dashboards"
	if _, err := New(o); err == nil {
		t.Error("New took an own branch for a directory of the repository")
	}
	o.Path = ""
	if _, err := New(o); err != nil {
		t.Errorf("New refused a good own branch: %v", err)
	}
}

// The tracking ref says where the checkout last saw the repository, and anyone who planted a commit could move it too (docs/adr/0045).
// What is checked is from where the repository says the followed branch is, as for a push to that branch (docs/adr/0053): a commit
// that reaches the own branch runs the workflows of the repository there, with its secrets, as one on the followed branch does.
func TestTheGuardOfAnOwnBranchPushCannotBeSkippedByAForgedTrackingRef(t *testing.T) {
	for name, forge := range map[string]func(w *world, planted string){
		"moved to the planted commit": func(w *world, planted string) {
			w.f.InCheckout(w.l, "update-ref", remotePrefix+branchMain, planted)
		},
		"removed": func(w *world, planted string) {
			w.f.InCheckout(w.l, "update-ref", "-d", remotePrefix+branchMain)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := ownWorld(t)
			planted := w.plant(workflow, onPush)
			forge(w, planted)
			w.commit(fileB, "mine\n")

			_, err := w.push()

			w.refused(err, planted, workflow)
			if w.hostRef(ownRef) != "" {
				t.Error("the planted commit reached the own branch")
			}
		})
	}
}

// A push that the repository took, whose note could not be made, leaves the record behind the branch. The next look finds the
// branch at the head, and puts the record right: left as it was, the next branch that has to be replaced is refused for good.
func TestARecordThatWasLeftBehindIsPutRightWhenTheBranchIsFoundAtTheHead(t *testing.T) {
	w := ownWorld(t)
	first := w.commit(fileB, "b\n")
	w.mustPush()
	second := w.commit(fileB, "b again\n")
	w.fenced.Store(0)
	w.fence = func(context.Context) error {
		if w.fenced.Load() > 2 {
			return errors.New("the writer lock is another agent's")
		}
		return nil
	}
	got := w.mustPush()
	if w.hostRef(ownRef) != second || w.record() != first || got.Warning == "" {
		t.Fatalf("the test needs a push that worked and a record left behind: host %q, record %q, result %+v", w.hostRef(ownRef), w.record(), got)
	}
	w.fence = func(context.Context) error { return nil }

	got = w.mustPush()

	if got.Outcome != NothingToPush || w.record() != second {
		t.Errorf("result = %+v, record = %q, want nothing to push and the record put right, at %s", got, w.record(), second)
	}
	again := w.rewrite()
	if got := w.mustPush(); !got.Replaced || w.hostRef(ownRef) != again {
		t.Errorf("result = %+v, own branch at %q, want the branch replaced by %s", got, w.hostRef(ownRef), again)
	}
}

// kept is what the checkout keeps of its pushes to its own branch.
func (w *world) kept() pushed.Commits {
	w.t.Helper()
	commits, err := pushed.Read(w.l.StateDir, ownName)
	if err != nil {
		w.t.Fatal(err)
	}
	return commits
}

func (w *world) wantKept(when, last, before string) {
	w.t.Helper()
	if got, want := w.kept(), (pushed.Commits{Last: last, Before: before}); got != want {
		w.t.Errorf("%s the checkout keeps %+v, want %+v", when, got, want)
	}
}

// A person can merge the pull request while a push is on its way, after the agent looked at the followed branch. What they merged is
// then what the branch was at before that push, which the pull has to know as the agent's own (docs/adr/0107).
func TestTheCheckoutKeepsWhatItPushedLastAndWhatTheOwnBranchWasAtBefore(t *testing.T) {
	w := ownWorld(t)
	first := w.commit(fileB, "b\n")
	w.mustPush()
	w.wantKept("after the first push", first, "")

	second := w.commit(fileB, "b again\n")
	w.mustPush()
	w.wantKept("after a fast-forward", second, first)

	w.mustPush()
	w.wantKept("after a look that found nothing to push", second, first)

	third := w.rewrite()
	w.mustPush()
	w.wantKept("after the branch was replaced", third, second)

	// A person who merges can have the branch deleted with it.
	w.f.Plain(w.f.Bare, "update-ref", "-d", ownRef)
	fourth := w.commit(fileB, "after it was deleted\n")
	w.mustPush()
	w.wantKept("after a push that made the branch again", fourth, third)
}

// The repository can take a push whose answer never comes, so what is pushed is kept before it is.
func TestAPushIsKeptBeforeItIsMadeAndWhateverComesOfIt(t *testing.T) {
	w := ownWorld(t)
	first := w.commit(fileB, "b\n")
	w.mustPush()
	second := w.commit(fileB, "b again\n")
	seen := filepath.Join(t.TempDir(), "seen")
	w.installHook("#!/bin/sh\ncp '" + filepath.Join(w.l.StateDir, pushed.Name) + "' '" + seen + "'\nexit 1\n")

	_, err := w.push()

	_ = w.wantFailure(err, ReasonPushRejected)
	if at, err := os.ReadFile(seen); err != nil || !strings.Contains(string(at), second) {
		t.Errorf("while the push was made the checkout kept %q, %v, want %s", at, err, second)
	}
	w.wantKept("after a push that did not work", second, first)
	if w.record() != first {
		t.Errorf("the tracking ref is at %q, want %s, which is what the repository is known to have", w.record(), first)
	}
}

// The agent can end after the repository took a push and before the checkout has noted it. When the checkout is then made again, the
// branch is at a commit that only the record of what was about to be pushed knows, and it is the agent's own all the same.
func TestAPushThatTheAgentDidNotSeeTheEndOfIsItsOwnToReplace(t *testing.T) {
	w := ownWorld(t)
	first := w.commit(fileB, "b\n")
	w.mustPush()
	second := w.commit(fileB, "b again\n")
	w.mustPush()
	w.f.InCheckout(w.l, "update-ref", remotePrefix+ownName, first)
	w.rewrite()
	w.installHook("#!/bin/sh\nexit 1\n")

	_, err := w.push()

	_ = w.wantFailure(err, ReasonPushRejected)
	if w.hostRef(ownRef) != second || w.record() != second {
		t.Fatalf("own branch at %q, record at %q, want both at %s, where the repository was found", w.hostRef(ownRef), w.record(), second)
	}
	// The push that did not work was about to push another commit, and what the repository was found at is still known.
	w.installHook("#!/bin/sh\nexit 0\n")
	head := w.commit(fileB, "after it\n")

	got := w.mustPush()

	if !got.Replaced || w.hostRef(ownRef) != head || w.record() != head {
		t.Errorf("result = %+v, own branch at %q, record at %q, want the branch replaced by %s", got, w.hostRef(ownRef), w.record(), head)
	}
	person := w.aPersonCommits()
	w.rewrite()
	if _, err := w.push(); err == nil || w.hostRef(ownRef) != person {
		t.Errorf("err = %v, own branch at %q, want the commit %s of a person left there", err, w.hostRef(ownRef), person)
	}
}

// The push after one whose answer was lost can be a fast-forward, and need not arrive either.
func TestAPushThatTheAgentDidNotSeeTheEndOfIsItsOwnAfterAnotherThatDidNotArrive(t *testing.T) {
	w := ownWorld(t)
	first := w.commit(fileB, "b\n")
	w.mustPush()
	second := w.commit(fileB, "b again\n")
	w.mustPush()
	w.f.InCheckout(w.l, "update-ref", remotePrefix+ownName, first)
	w.commit(fileB, "and again\n")
	w.installHook("#!/bin/sh\nexit 1\n")
	if _, err := w.push(); err == nil || w.hostRef(ownRef) != second {
		t.Fatalf("err = %v, own branch at %q, want a push that does not arrive", err, w.hostRef(ownRef))
	}
	w.installHook("#!/bin/sh\nexit 0\n")
	head := w.rewrite()

	if got := w.mustPush(); !got.Replaced || w.hostRef(ownRef) != head {
		t.Errorf("result = %+v, own branch at %q, want the branch replaced by %s", got, w.hostRef(ownRef), head)
	}
}

// What a deleted branch was at is what the repository is known to have taken, and not what a push that failed was about to send.
func TestTheBranchWasAtTheLastPushThatWorkedWhenAPersonDeletedIt(t *testing.T) {
	w := ownWorld(t)
	first := w.commit(fileB, "b\n")
	w.mustPush()
	w.commit(fileB, "b again\n")
	w.installHook("#!/bin/sh\nexit 1\n")
	if _, err := w.push(); err == nil {
		t.Fatal("the test needs a push that does not arrive")
	}
	w.installHook("#!/bin/sh\nexit 0\n")
	w.f.Plain(w.f.Bare, "update-ref", "-d", ownRef)
	third := w.commit(fileB, "and again\n")

	w.mustPush()

	w.wantKept("after a push that made the branch again", third, first)
}

// The same when the agent did not see the end of its first push, so that the checkout has no record of the branch.
func TestTheBranchWasAtThePushThatTheAgentDidNotSeeTheEndOfWhenAPersonDeletedIt(t *testing.T) {
	w := ownWorld(t)
	first := w.commit(fileB, "b\n")
	w.mustPush()
	w.f.InCheckout(w.l, "update-ref", "-d", remotePrefix+ownName)
	w.f.Plain(w.f.Bare, "update-ref", "-d", ownRef)
	second := w.commit(fileB, "b again\n")

	w.mustPush()

	w.wantKept("after a push that made the branch again", second, first)
}

// The commit that a person sets the branch back to is one that the checkout knows, and not what the agent pushed last.
func TestAnOwnBranchThatAPersonSetBackIsNotWrittenOver(t *testing.T) {
	w := ownWorld(t)
	first := w.commit(fileB, "b\n")
	w.mustPush()
	second := w.commit(fileB, "b again\n")
	w.mustPush()
	w.f.Plain(w.f.Bare, "update-ref", ownRef, first)
	w.rewrite()

	_, err := w.push()

	_ = w.wantFailure(err, ReasonPushRejected)
	if w.hostRef(ownRef) != first || w.record() != second {
		t.Errorf("own branch at %q, record at %q, want %s and %s, as they were", w.hostRef(ownRef), w.record(), first, second)
	}
}

// A branch that is at the head when the checkout kept another commit as the last was at that one before.
func TestABranchThatIsFoundAtTheHeadWasAtWhatWasKeptBefore(t *testing.T) {
	w := ownWorld(t)
	first := w.commit(fileB, "b\n")
	w.mustPush()
	head := w.commit(fileB, "b again\n")
	w.mustPush()
	if err := pushed.Write(w.l.StateDir, ownName, pushed.Commits{Last: first}); err != nil {
		t.Fatal(err)
	}

	w.mustPush()

	w.wantKept("after the look", head, first)
}

func TestACheckoutThatKeepsNothingKeepsTheHeadWhenItFindsTheOwnBranchThere(t *testing.T) {
	w := ownWorld(t)
	head := w.commit(fileB, "b\n")
	w.mustPush()
	if err := os.Remove(filepath.Join(w.l.StateDir, pushed.Name)); err != nil {
		t.Fatal(err)
	}
	fenced := 0
	w.fence = func(context.Context) error {
		if fenced++; fenced > 1 {
			return errors.New("the writer lock is another agent's")
		}
		return nil
	}

	got := w.mustPush()

	w.wantKept("without the writer lock", "", "")
	if got.Outcome != NothingToPush || !strings.Contains(got.Warning, "writer lock") {
		t.Errorf("result = %+v, want nothing to push and a warning about the writer lock", got)
	}

	w.fence = func(context.Context) error { return nil }
	if got := w.mustPush(); got.Outcome != NothingToPush || got.Warning != "" {
		t.Errorf("result = %+v, want nothing to push", got)
	}
	w.wantKept("after the look", head, "")
}

func TestAPushThatCannotBeKeptIsMadeAndSaysSo(t *testing.T) {
	w := ownWorld(t)
	if err := os.Mkdir(filepath.Join(w.l.StateDir, pushed.Name), 0o755); err != nil {
		t.Fatal(err)
	}
	head := w.commit(fileB, "b\n")

	got := w.mustPush()

	if got.Outcome != Pushed || w.hostRef(ownRef) != head || w.record() != head {
		t.Errorf("result = %+v, own branch at %q, record at %q, want the push made and recorded", got, w.hostRef(ownRef), w.record())
	}
	if !strings.Contains(got.Warning, pushed.Name) || !strings.Contains(got.Warning, ownName) {
		t.Errorf("warning = %q, want it to name the file %s and the branch %s", got.Warning, pushed.Name, ownName)
	}
}

// A person who pushes to the own branch between the look and a push that adds commits is the repository having moved in a way that
// the next pull does not put right, so it is a refusal of the push and not a NonFastForward, which says that it will.
func TestAPersonWhoPushesToTheOwnBranchBeforeAPlainPushIsAPushRejected(t *testing.T) {
	for name, prepare := range map[string]func(w *world){
		"a new branch":              func(w *world) { w.commit(fileB, "b\n") },
		"commits added to a branch": func(w *world) { w.commit(fileB, "b\n"); w.mustPush(); w.commit(fileB, "more\n") },
	} {
		t.Run(name, func(t *testing.T) {
			w := ownWorld(t)
			prepare(w)
			var person string
			next := w.fenced.Load() + 2
			w.fence = func(context.Context) error {
				if w.fenced.Load() == next {
					person = w.aPersonCommits()
				}
				return nil
			}

			_, err := w.push()

			failure := w.wantFailure(err, ReasonPushRejected)
			if !strings.Contains(failure.Message, "moved") {
				t.Errorf("message = %q, want it to say that the branch moved", failure.Message)
			}
			if person == "" || w.hostRef(ownRef) != person {
				t.Errorf("the own branch is at %q, want the commit of the person, %q", w.hostRef(ownRef), person)
			}
		})
	}
}

// The race for the ref that the host finds on its own branch is the same: a person pushed there after the look, and the next pull does
// not put that right, so the push of an own branch keeps the reason PushRejected and its own words.
func TestAnOwnBranchPushThatLosesTheRefLockRaceOnTheHostIsAPushRejectedAndNotANonFastForward(t *testing.T) {
	w := newWorld(t, base, func(o *Options) {
		o.OwnBranch = ownName
		o.Git.Git = losesTheRefLockRace(t, ownRef)
	})
	main := w.remoteTip()
	w.commit(fileB, "b\n")

	_, err := w.push()

	failure := w.wantFailure(err, ReasonPushRejected)
	for _, want := range []string{ownName, "moved", "a person pushed there"} {
		if !strings.Contains(failure.Message, want) {
			t.Errorf("message = %q, want it to hold %q", failure.Message, want)
		}
	}
	if w.hostRef(ownRef) != "" || w.record() != "" {
		t.Errorf("the own branch of the repository is at %q and the checkout records %q, want neither: nothing was pushed", w.hostRef(ownRef), w.record())
	}
	w.wantMainUntouched(main)
}

func TestNewRefusesAnOwnBranchThatClashesWithTheFollowedOne(t *testing.T) {
	w := newWorld(t, base)
	for name, names := range map[string][2]string{
		"another case, which a volume that folds case takes for the same ref": {followedWithADirectory, "Feature/X"},
		"a directory of the followed branch":                                  {"main", "main/pr"},
		"a branch below the own one":                                          {followedWithADirectory, "feature"},
	} {
		o := Options{Layout: w.l, URL: w.f.URL, Branch: names[0], OwnBranch: names[1], Git: w.f.GitOptions()}
		if _, err := New(o); err == nil {
			t.Errorf("New took the own branch %q beside the followed %q: %s", names[1], names[0], name)
		}
	}
}
