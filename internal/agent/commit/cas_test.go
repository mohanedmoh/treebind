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

package commit

import (
	"context"
	"errors"
	"testing"
)

// The git commit of the commit step moves the branch as a compare-and-swap (#106, docs/adr/0012): Git reads the commit that the
// branch is at, makes the new commit on it, and moves the branch only while it is still there. A writer of the same checkout that
// moved the branch in between, such as one that was taken over after its last check of the lock and woke in the middle of a
// commit, is not written over. The commit is held where Git has read the branch and not yet moved it, and the other writer's
// commit is made then.
func TestACommitDoesNotWriteOverACommitThatAnotherWriterMadeWhileItWasMade(t *testing.T) {
	w := newWorld(t, "", base)
	before := w.head()
	w.write(fileNew, "new\n")
	changes := w.changes()
	held := w.f.HoldCommit()
	options := w.f.GitOptions()
	options.Git = held.Binary
	committer, err := New(Options{Layout: w.l, Git: options, AuthorName: botName, AuthorEmail: botEmail})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := committer.Commit(context.Background(), changes)
		done <- err
	}()
	held.WaitHeld()
	theirs := w.git("commit-tree", before+"^{tree}", "-p", before, "-m", "another writer")
	w.git("update-ref", "refs/heads/"+branchMain, theirs, before)
	held.Release()

	err = <-done

	var failure *Error
	if !errors.As(err, &failure) || failure.Reason != ReasonCommitFailed {
		t.Fatalf("error = %v, want a CommitFailed: the branch moved under the commit", err)
	}
	if w.head() != theirs {
		t.Fatalf("the branch is at %s, want the other writer's commit %s: a commit never writes over it", w.head(), theirs)
	}
	// What the agent was to commit is still a change, and the next commit puts it on the other writer's commit.
	if got := w.commit(); got.Outcome != Committed || w.git("rev-parse", "HEAD^") != theirs {
		t.Fatalf("the next commit = %+v on %s, want the change committed on %s", got, w.git("rev-parse", "HEAD^"), theirs)
	}
	w.wantCommitted("A " + fileNew)
}
