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

package checkout_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/gittest"
)

// A checkout whose Git the kernel killed for memory after it asked the repository for its objects asks for them again at the
// next try, which Fetched says, so that the caller waits longer for it (ADR 0051). A first checkout that has no marker to
// resume is taken back then, so that what was fetched does not hold the claim while it waits.
func TestACheckoutThatFetchedAndWasKilledForMemoryIsMarkedAsFetchedForNothing(t *testing.T) {
	const branch, file = "main", "a.json"
	for name, c := range map[string]struct {
		killed         string
		born, adopted  bool
		fetched, taken bool
	}{
		"in the fetch of a first checkout":              {killed: "fetch", fetched: true, taken: true},
		"in the fetch of a checkout that is opened":     {killed: "fetch", born: true, fetched: true},
		"in the comparison of a directory it can adopt": {killed: "read-tree", adopted: true, fetched: true, taken: true},
		// The next try writes the files of the commit that is there, and fetches nothing.
		"in the writing of the files of a first checkout": {killed: "checkout"},
	} {
		t.Run(name, func(t *testing.T) {
			f := gittest.New(t)
			f.Publish(branch, map[string]string{file: "a\n"})
			l := f.Layout("files")
			if c.born {
				if _, err := checkout.Open(context.Background(), f.CheckoutOptions(l, branch)); err != nil {
					t.Fatal(err)
				}
				f.Publish(branch, map[string]string{file: "b\n"})
			}
			if c.adopted {
				gittest.Write(t, l, file, "a\n")
			}
			o := f.CheckoutOptions(l, branch)
			o.Git.Git, o.Git.Cgroup = gittest.KilledForMemoryAt(t, c.killed, "", "fatal: fetch-pack: invalid index-pack output\n")

			_, err := checkout.Open(context.Background(), o)

			var failure *checkout.Error
			if !errors.As(err, &failure) || !git.KilledForMemory(err) {
				t.Fatalf("error = %v, want one of a Git that was killed for memory", err)
			}
			if failure.Fetched != c.fetched {
				t.Errorf("fetched = %t, want %t: %s", failure.Fetched, c.fetched, failure.Message)
			}
			if c.born {
				return
			}
			entries, err := os.ReadDir(l.GitDir)
			if err != nil || (len(entries) == 0) != c.taken {
				t.Errorf("the Git directory holds %d entries, %v, want it taken back: %t", len(entries), err, c.taken)
			}
		})
	}
}

// A kill in the snapshot of the directory that comes after a fetch that finished keeps what was fetched where the next try finds
// it, as a checkout that is opened again does: that try fetches next to nothing, and is no fetch for nothing. A first checkout,
// whose next try starts from an empty Git directory (ADR 0017), fetches everything again, and is one.
func TestASnapshotThatWasKilledAfterTheFetchIsAFetchForNothingOnlyWhereTheNextTryFetchesAgain(t *testing.T) {
	const branch, dir = "main", "dashboards"
	for name, born := range map[string]bool{"a checkout that is opened": true, "a first checkout": false} {
		t.Run(name, func(t *testing.T) {
			f := gittest.New(t)
			f.Publish(branch, map[string]string{dir + "/a.json": "a\n"})
			l := f.Layout("files")
			o := f.CheckoutOptions(l, branch)
			o.Path = dir
			if born {
				if _, err := checkout.Open(context.Background(), o); err != nil {
					t.Fatal(err)
				}
				f.Publish(branch, map[string]string{dir + "/a.json": "b\n"})
			}
			o.Git.Git, o.Git.Cgroup = gittest.KilledForMemoryAt(t, "commit-tree", "", "")

			_, err := checkout.Open(context.Background(), o)

			var failure *checkout.Error
			if !errors.As(err, &failure) || !git.KilledForMemory(err) {
				t.Fatalf("error = %v, want one of a Git that was killed for memory", err)
			}
			if failure.Fetched == born {
				t.Errorf("fetched = %t, want %t: %s", failure.Fetched, !born, failure.Message)
			}
			if !born {
				return
			}
			// What was fetched is still there, so the next try asks the repository for nothing more.
			tip := strings.TrimSpace(f.Plain(f.Bare, "rev-parse", "refs/heads/"+branch))
			if _, err := f.PlainErr(l.WorkTree, []string{"GIT_DIR=" + l.GitDir}, "cat-file", "-e", tip+"^{commit}"); err != nil {
				t.Errorf("the fetched commit %s is gone: %v", tip, err)
			}
		})
	}
}
