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

package pull

import (
	"context"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/gittest"
)

// The git merge --ff-only of the fast-forward of a pull moves the branch as a compare-and-swap (#106, docs/adr/0012): Git reads
// the commit that the branch is at, writes the files of the update, and moves the branch only while it is still at that commit. A
// writer of the same checkout that moved the branch in between, such as one that was taken over after its last check of the lock
// and woke in the middle of a pull, is not written over. The merge is held in the middle of the files, and the other writer's
// commit is made then.
//
// The work tree is not guarded by the compare-and-swap: the merge has written files of the update before it finds that the
// branch moved. The failure is one of an update that was cut off, whose journal stays (docs/adr/0028), and what guards the files
// is the lock that is checked before the update and the shortness of the step.
func TestAFastForwardDoesNotWriteOverACommitThatAnotherWriterMadeWhileItWasApplied(t *testing.T) {
	w := newWorld(t, subPath)
	held := w.f.HoldMerge(fileB)
	from := w.head()
	to := w.f.Publish(branchMain, map[string]string{fileA: aChanged, fileB: bChanged})
	p := puller(t, w.f, w.l, func(o *Options) { o.Git.Git = held.Binary })
	done := make(chan error, 1)
	go func() {
		_, err := p.Pull(context.Background())
		done <- err
	}()
	held.WaitHeld()
	theirs := w.f.InCheckout(w.l, "commit-tree", from+"^{tree}", "-p", from, "-m", "another writer")
	w.f.InCheckout(w.l, "update-ref", "refs/heads/"+branchMain, theirs, from)
	held.Release()

	err := <-done

	failure := errorOf(t, err, ReasonPullFailed)
	if w.head() != theirs {
		t.Fatalf("the branch is at %s, want the other writer's commit %s and not the update's %s: a fast-forward never writes over it",
			w.head(), theirs, to)
	}
	if !failure.Cut || !journalPresent(w) || gittest.Read(t, w.l, fileA) != aChanged {
		t.Errorf("cut = %v, journal present %v, %s = %q, want the update cut off with its journal kept, and %q written: the merge "+
			"wrote files of the update before it found the branch moved", failure.Cut, journalPresent(w), fileA,
			gittest.Read(t, w.l, fileA), aChanged)
	}
}
