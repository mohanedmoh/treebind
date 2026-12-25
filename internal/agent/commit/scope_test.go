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
	"os"
	"slices"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/agent/paths"
	"github.com/treebind/treebind/internal/agent/push"
)

// A commit step and a push of one Treebind have one filter. What the commit step commits, the push has to take: its guard
// refuses a commit that changes a path that is not synced, a removal too, at every try (docs/adr/0053).

// pushes sends the commits of the checkout with the real pusher and its guard, with the filter of the committer.
func (w *world) pushes(filter *paths.Filter) {
	w.t.Helper()
	pusher, err := push.New(push.Options{
		Layout: w.l, URL: w.f.URL, Branch: branchMain, Git: w.f.GitOptions(), Timeout: time.Minute, Filter: filter,
	})
	if err != nil {
		w.t.Fatal(err)
	}
	if got, err := pusher.Push(context.Background()); err != nil || got.Outcome != push.Pushed {
		w.t.Fatalf("the push = %+v, %v, want what was committed sent", got, err)
	}
}

func TestAForcedRemovalOfAFileThatIsNotSyncedIsNotCommittedAndTheRestIs(t *testing.T) {
	for name, c := range map[string]struct {
		excluded string
		patterns []string
		replace  func(w *world)
	}{
		"excluded by the spec": {
			excluded: dirName + "/" + privateFile, patterns: []string{privateFile},
			replace: func(w *world) { w.write(dirName, "a file now\n") },
		},
		"a secret by its name, with no pattern": {
			excluded: dirName + "/" + envFile,
			replace:  func(w *world) { w.write(dirName, "a file now\n") },
		},
		"a link takes the name of the directory": {
			excluded: dirName + "/" + privateFile, patterns: []string{privateFile},
			replace: func(w *world) { link(w, "elsewhere", dirName) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			filter, err := paths.NewFilter(nil, c.patterns, "", paths.Options{})
			if err != nil {
				t.Fatal(err)
			}
			options := []func(*Options){}
			if c.patterns != nil {
				options = append(options, func(o *Options) { o.Filter = filter })
			}
			w := newWorld(t, "", map[string]string{dirFile: "c\n", c.excluded: "kept out\n", fileA: "a\n"}, options...).excluding(c.patterns...)
			if err := os.RemoveAll(w.path(dirName)); err != nil {
				t.Fatal(err)
			}
			c.replace(w)
			w.write(fileNew, "new\n")

			got := w.commitOnly(w.listed(dirName, dirFile, fileNew))

			if got.Outcome != Committed || got.Files != 1 {
				t.Errorf("result = %+v, want the other file committed", got)
			}
			if !slices.Equal(got.Blocked, []Blocked{{Path: dirName, By: c.excluded}}) {
				t.Errorf("blocked = %v, want %s by %s", got.Blocked, dirName, c.excluded)
			}
			if !slices.Contains(got.Left, dirName) || !slices.Contains(got.Left, dirFile) {
				t.Errorf("left = %q, want the file and the removal that went with it", got.Left)
			}
			w.wantCommitted("A " + fileNew)
			if staged := w.staged(); len(staged) != 0 {
				t.Errorf("the index holds %q beyond HEAD", staged)
			}
			w.pushes(filter)
		})
	}
}

func TestAFileThatGitPassesOverIsNamedBesideTheOnesThatAreTakenOutAgain(t *testing.T) {
	const refused = "below/.gitmodules"
	w := newWorld(t, "", map[string]string{dirName + "/" + envFile: "kept out\n", fileA: "a\n", "below/x.txt": "x\n"})
	w.removeAll(dirName)
	w.write(dirName, "a file now\n")
	link(w, fileA, refused)

	got := w.commitOnly(w.listed(refused, dirName))

	if got.Outcome != NothingToCommit || !slices.Equal(got.Left, []string{refused, dirName}) {
		t.Errorf("result = %+v, want nothing committed and both files left", got)
	}
}

func TestAForcedRemovalOfAFileThatIsSyncedIsCommittedAndPushed(t *testing.T) {
	// The removal is not given, as one that has not settled yet, and the filter keeps its path.
	w := newWorld(t, "", map[string]string{dirFile: "c\n", fileA: "a\n"})
	w.removeAll(dirName)
	w.write(dirName, "a file now\n")

	got := w.commitOnly(w.listed(dirName))

	if got.Outcome != Committed || got.Files != 2 || len(got.Blocked) != 0 {
		t.Errorf("result = %+v, want the file and the removal committed", got)
	}
	w.wantCommitted("A "+dirName, "D "+dirFile)
	w.pushes(nil)
}
