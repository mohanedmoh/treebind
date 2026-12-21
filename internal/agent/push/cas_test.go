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
	"testing"
)

// A push is a compare-and-swap of the branch of the repository (#106, docs/adr/0012): Git is told by the host where the branch
// is, sends that commit with the new one, and the host moves the branch only while it is still at the commit that Git was told.
// A writer that was taken over after its last check of the lock, and wakes in the middle of a push, does not write over what the
// agent that took over pushed since, because the agent never forces. The other writer's push here is a real push, which the
// agent's checkout has not fetched.
func TestAPushDoesNotWriteOverACommitThatAnotherWriterPushedAfterTheAgentLooked(t *testing.T) {
	for _, tc := range []struct {
		name string
		// push pushes, with the other writer's push made at the moment of the case by other, which returns its commit.
		push func(w *world, mine string, other func() string) (theirs string, err error)
		// reason is what the agent says. The host that finds the branch moved when it writes the ref says so in the words of plain Git,
		// `incorrect old value provided` from Git 2.51 and `failed to update ref` before, with the lock that was at another commit than
		// the push expected, and it is the repository having moved as the first case is.
		reason string
	}{{
		// After the guard asked the repository where its branch is (docs/adr/0053) and before Git asks it again: the commit that the
		// host names is one that the checkout lacks, so Git does not send the push.
		name: "after the agent asked where the branch is",
		push: func(w *world, _ string, other func() string) (string, error) {
			var theirs string
			w.fence = func(context.Context) error {
				// The second check of the lock is the one immediately before the push.
				if w.fenced.Load() == 2 {
					theirs = other()
				}
				return nil
			}
			_, err := w.push()
			return theirs, err
		},
		reason: ReasonNonFastForward,
	}, {
		// While the host takes the push, after it told Git where the branch was: the host moves the branch only from that commit, and
		// it is not there any more.
		name: "while the repository takes the push",
		push: func(w *world, mine string, other func() string) (string, error) {
			held := w.f.HoldPush(mine)
			done := make(chan error, 1)
			go func() {
				_, err := w.pusher.Push(context.Background())
				done <- err
			}()
			held.WaitHeld()
			theirs := other()
			held.Release()
			return theirs, <-done
		},
		reason: ReasonNonFastForward,
	}} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t, base)
			known := w.tracking()
			mine := w.commit(fileB, "mine\n")
			other := func() string {
				return w.f.Publish(branchMain, map[string]string{"theirs.json": "pushed by another writer\n"})
			}

			theirs, err := tc.push(w, mine, other)

			var failure *Error
			if !errors.As(err, &failure) || failure.Reason != tc.reason {
				t.Fatalf("error = %v, want a %s: the push of a branch that moved under it is not taken", err, tc.reason)
			}
			if theirs == "" || w.remoteTip() != theirs {
				t.Errorf("the repository is at %s, want the other writer's commit %q: a push never writes over it", w.remoteTip(), theirs)
			}
			if w.tracking() != known {
				t.Errorf("the tracking ref is %s, want %s: the push was not taken", w.tracking(), known)
			}
			if w.head() != mine {
				t.Errorf("the checkout is at %s, want its own commit %s, which waits for the next pull", w.head(), mine)
			}
		})
	}
}
