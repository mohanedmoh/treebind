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
)

// A Treebind in pull request mode pushes the commits of its checkout to a branch of its own, and replaces that branch only over
// what it pushed there last (docs/adr/0082).

const (
	ownName = "treebind/team/dashboards"
	ownRef  = headsPrefix + ownName
)

// ownWorld is a world whose agent pushes to the branch ownName.
func ownWorld(t *testing.T) *world {
	t.Helper()
	return newWorld(t, base, func(o *Options) { o.OwnBranch = ownName })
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

// aPersonCommits puts a commit of a person on a ref of the repository, on top of what the ref is at, or of main when it has none,
// and returns it.
func (w *world) aPersonCommits(ref string) string {
	w.t.Helper()
	parent := w.hostRef(ref)
	if parent == "" {
		parent = w.hostRef(headsPrefix + branchMain)
	}
	tree := strings.TrimSpace(w.f.Plain(w.f.Bare, "rev-parse", parent+"^{tree}"))
	commit := strings.TrimSpace(w.f.Plain(w.f.Bare, "commit-tree", tree, "-p", parent, "-m", "a person"))
	w.f.Plain(w.f.Bare, "update-ref", ref, commit)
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
			person := w.aPersonCommits(ownRef)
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
	person := w.aPersonCommits(ownRef)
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
			person = w.aPersonCommits(ownRef)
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
