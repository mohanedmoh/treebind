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
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/treebind/treebind/internal/agent/paths"
	"github.com/treebind/treebind/internal/agent/pull"
	"github.com/treebind/treebind/internal/agent/scan"
)

// An application, or whatever cleans up for it, can empty the directory by mistake, and the branch would be emptied after it. A
// commit that takes away every file, or most of them and many, is held until a person says that it is meant (docs/adr/0108).

// many are n files, named by the format.
func many(format string, n int) map[string]string {
	files := make(map[string]string, n)
	for i := range n {
		files[fmt.Sprintf(format, i)] = fmt.Sprintf("%d\n", i)
	}
	return files
}

func atMost(files int) func(*Options) { return func(o *Options) { o.MaxDeletions = files } }

// wantHeld is a commit that is refused for what it removes, with all of the words in its message, and that wrote nothing.
func (w *world) wantHeld(words ...string) {
	w.t.Helper()
	w.wantRefused(w.changes(), nil, words...)
}

// wantRefused is wantHeld for the changes that a scan listed, of which some have not settled.
func (w *world) wantRefused(changes, waiting []scan.Change, words ...string) {
	w.t.Helper()
	before := w.head()
	got, err := w.committer.Commit(context.Background(), changes, waiting...)
	failure, ok := errors.AsType[*Error](err)
	if !ok || failure.Reason != pull.ReasonTooManyDeletions {
		w.t.Fatalf("result = %+v, %v, want the commit refused with %s", got, err, pull.ReasonTooManyDeletions)
	}
	for _, word := range words {
		if !strings.Contains(failure.Message, word) {
			w.t.Errorf("the message has no %q: %s", word, failure.Message)
		}
	}
	if w.head() != before {
		w.t.Error("a commit was made")
	}
	w.wantNothingStaged()
}

// lock takes the right to read the file from the agent, for the time of the test.
func (w *world) lock(file string) {
	w.t.Helper()
	if err := os.Chmod(w.path(file), 0); err != nil {
		w.t.Fatal(err)
	}
}

func TestADirectoryThatWasEmptiedDoesNotEmptyTheBranch(t *testing.T) {
	for name, files := range map[string]map[string]string{"one file": {fileA: "a\n"}, "a few": base, "many": many("%03d.txt", 30)} {
		t.Run(name, func(t *testing.T) {
			// No number lets it through, as none does for an update of the directory that would leave it with no file.
			w := newWorld(t, "", files, atMost(1000))
			for file := range files {
				w.remove(file)
			}

			w.wantHeld(fmt.Sprintf("all %d", len(files)), "Nothing was committed", "remove them in the repository")

			if w.fenced.Load() != 0 {
				t.Error("the writer lock was asked for, which is for a write")
			}
		})
	}
}

func TestADirectoryThatWasEmptiedIsCommittedAgainOnceItsFilesAreBack(t *testing.T) {
	w := newWorld(t, "", base)
	for file := range base {
		w.remove(file)
	}
	w.wantHeld()
	w.write(fileA, base[fileA])
	w.write(fileC, "newer\n")

	if got := w.commit(); got.Outcome != Committed {
		t.Fatalf("result = %+v, want a commit", got)
	}
	w.wantCommitted("D "+fileB, "M "+fileC)
}

func TestAnEmptiedDirectoryIsHeldWithTheFilesThatAreNotSyncedLeftInTheBranch(t *testing.T) {
	w := newWorld(t, "", map[string]string{fileA: "a\n", fileB: "b\n", privateFile: "not synced\n"}, func(o *Options) {
		filter, err := paths.NewFilter(nil, []string{privateFile}, o.Layout.NeverSynced(), paths.Options{})
		if err != nil {
			t.Fatal(err)
		}
		o.Filter = filter
	}).excluding(privateFile)
	w.remove(fileA)
	w.remove(fileB)

	w.wantHeld("all 2")
}

func TestAnEmptiedDirectoryIsHeldWithASubmoduleLeftInTheBranch(t *testing.T) {
	w := newWorld(t, "", map[string]string{fileA: "a\n"})
	w.git("update-index", "--add", "--cacheinfo", "160000,"+w.head()+",module")
	w.git("-c", "user.name=x", "-c", "user.email=x@example.org", "commit", "-q", "-m", "a submodule")
	w.remove(fileA)

	w.wantHeld("all 1")
}

func TestACommitThatLeavesLessThanHalfOfTheFilesAndRemovesManyIsHeld(t *testing.T) {
	const most = 10
	for name, c := range map[string]struct {
		had, gone, added int
		held             bool
	}{
		"most of the files, and more than the number": {had: 30, gone: 25, held: true},
		"one less than half stays":                    {had: 30, gone: 16, held: true},
		"half of them stay":                           {had: 30, gone: 15},
		"as many as the number":                       {had: 15, gone: 10},
		"one more than the number":                    {had: 15, gone: 11, held: true},
		"more than the number, and most of them stay": {had: 60, gone: 25},
		"they have new names":                         {had: 30, gone: 30, added: 30},
		"half of them have new names":                 {had: 30, gone: 30, added: 15},
		"fewer than half have new names":              {had: 30, gone: 30, added: 14, held: true},
		"more files than there were":                  {had: 30, gone: 25, added: 40},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "", many("old/%03d.txt", c.had), atMost(most))
			for i := range c.gone {
				w.remove(fmt.Sprintf("old/%03d.txt", i))
			}
			for file, content := range many("new/%03d.txt", c.added) {
				w.write(file, content)
			}
			if c.held {
				w.wantHeld(fmt.Sprintf("from %d files to %d", c.had, c.had-c.gone+c.added), "old/000.txt",
					fmt.Sprintf("spec.sync.maxDeletions to %d or more", c.gone-c.added))
				return
			}
			if got := w.commit(); got.Outcome != Committed || got.Files != c.gone+c.added {
				t.Errorf("result = %+v, want a commit of %d files", got, c.gone+c.added)
			}
		})
	}
}

func TestACommitRemovesUpToAHundredFilesWhenNoNumberIsGiven(t *testing.T) {
	w := newWorld(t, "", many("%03d.txt", 150))
	for i := range 101 {
		w.remove(fmt.Sprintf("%03d.txt", i))
	}
	w.wantHeld("from 150 files to 49")
	w.write("000.txt", "back\n")

	if got := w.commit(); got.Outcome != Committed || got.Files != 101 {
		t.Errorf("result = %+v, want the commit of 100 removed files and an edit", got)
	}
}

// A directory is hardly ever emptied to the last file: "rm -rf *" leaves the files whose names begin with a dot, an application that starts
// in an empty directory writes its defaults, and a pull brings a new file. No number lets that through either.
func TestADirectoryThatIsAlmostEmptyIsHeldAsAnEmptyOne(t *testing.T) {
	for _, c := range []struct {
		had, gone, added int
		held             bool
	}{
		{had: 60, gone: 59, held: true},
		{had: 60, gone: 55, held: true},
		{had: 60, gone: 54},
		{had: 60, gone: 60, added: 5, held: true},
		{had: 60, gone: 60, added: 6},
		{had: 11, gone: 10, held: true},
		{had: 10, gone: 9},
		{had: 2, gone: 1},
	} {
		t.Run(fmt.Sprintf("%d of %d gone and %d new", c.gone, c.had, c.added), func(t *testing.T) {
			w := newWorld(t, "", many("old/%03d.txt", c.had), atMost(1000))
			for i := range c.gone {
				w.remove(fmt.Sprintf("old/%03d.txt", i))
			}
			for file, content := range many("new/%03d.txt", c.added) {
				w.write(file, content)
			}
			if c.held {
				w.wantHeld(fmt.Sprintf("from %d files to %d", c.had, c.had-c.gone+c.added), "less than a tenth", "old/000.txt",
					"Nothing was committed", "remove them in the repository")
				return
			}
			if got := w.commit(); got.Outcome != Committed || got.Files != c.gone+c.added {
				t.Errorf("result = %+v, want a commit of %d files", got, c.gone+c.added)
			}
		})
	}
}

// A file that is not committed takes the place of none.
func TestAFileThatIsLeftOutIsNoReplacementForOneThatIsGone(t *testing.T) {
	const limit, unread = 100, "as it cannot be read"
	leaveOut := func(o *Options) { o.MaxFileBytes = limit; scanning(t)(o) }
	for why, c := range map[string]struct {
		content        string
		before, listed func(w *world, file string)
	}{
		"for its size":     {content: strings.Repeat("x", limit+1)},
		"for a secret":     {content: "token = " + fakeToken(1) + "\n"},
		"while it changes": {content: "new\n", listed: func(w *world, file string) { w.write(file, "newer, and longer\n") }},
		unread:             {content: "new\n", before: (*world).lock},
	} {
		t.Run(why, func(t *testing.T) {
			if why == unread && os.Geteuid() == 0 {
				t.Skip("root reads a file whatever its mode says")
			}
			w := newWorld(t, "", many("%03d.txt", 3), leaveOut)
			for i := range 3 {
				w.remove(fmt.Sprintf("%03d.txt", i))
				w.write(fmt.Sprintf("new-%d.txt", i), c.content)
				if c.before != nil {
					c.before(w, fmt.Sprintf("new-%d.txt", i))
				}
			}
			changes := w.changes()
			for i := range 3 {
				if c.listed != nil {
					c.listed(w, fmt.Sprintf("new-%d.txt", i))
				}
			}

			w.wantRefused(changes, nil, "all 3")

			w.write("small.txt", "a new file that is committed\n")
			if got := w.commit(); got.Outcome != Committed {
				t.Errorf("result = %+v, want a commit once a file is left in the branch", got)
			}
		})
	}
}

// The removals that have not settled count for that too.
func TestAFileThatIsLeftOutReplacesNoneOfThoseThatAreStillBeingRemoved(t *testing.T) {
	const limit = 100
	w := newWorld(t, "", many("%03d.txt", 60), func(o *Options) { o.MaxFileBytes = limit })
	for i := range 60 {
		w.remove(fmt.Sprintf("%03d.txt", i))
	}
	for i := range 30 {
		w.write(fmt.Sprintf("large-%02d.bin", i), strings.Repeat("x", limit+1))
	}
	listed := w.changes()
	waits := func(change scan.Change) bool { return change.Kind == scan.Deleted && change.Path >= "025.txt" }

	w.wantRefused(slices.DeleteFunc(slices.Clone(listed), waits), slices.DeleteFunc(listed, func(c scan.Change) bool { return !waits(c) }), "all 60")
}

// The files of a directory that is being emptied do not all settle in the same scan.
func TestTheRemovalsThatHaveNotSettledCountAsWell(t *testing.T) {
	w := newWorld(t, "", many("%03d.txt", 60))
	for i := range 60 {
		w.remove(fmt.Sprintf("%03d.txt", i))
	}
	listed := w.changes()

	_, err := w.committer.Commit(context.Background(), listed[:25], listed[25:]...)

	if failure, ok := errors.AsType[*Error](err); !ok || failure.Reason != pull.ReasonTooManyDeletions || !strings.Contains(failure.Message, "all 60") {
		t.Errorf("err = %v, want the commit refused with %s for all 60 files", err, pull.ReasonTooManyDeletions)
	}
	// What was edited and has not settled is not gone.
	for i := range 55 {
		w.write(fmt.Sprintf("%03d.txt", i), "edited\n")
	}
	listed = w.changes()
	if got, err := w.committer.Commit(context.Background(), listed[55:], listed[:55]...); err != nil || got.Outcome != Committed || got.Files != 5 {
		t.Errorf("result = %+v, %v, want the five removals committed while the edits settle", got, err)
	}
	// A commit that removes nothing is not the one to hold.
	for i := range 55 {
		w.remove(fmt.Sprintf("%03d.txt", i))
	}
	w.write("new.txt", "new\n")
	listed = w.changes()
	i := slices.IndexFunc(listed, func(change scan.Change) bool { return change.Path == "new.txt" })
	got, err := w.committer.Commit(context.Background(), listed[i:i+1], slices.Concat(listed[:i], listed[i+1:])...)
	if err != nil || got.Outcome != Committed || got.Files != 1 {
		t.Errorf("result = %+v, %v, want the new file committed while the removals settle", got, err)
	}
}

// What a commit has no place for is committed by the next ones, and a change that was let through is not held when a part of it is in the
// branch already: the new files are, and the old ones still are.
func TestALargeReplacementIsCommittedInAllOfItsParts(t *testing.T) {
	w := newWorld(t, "", many("old/%03d.txt", 30), atMost(10))
	w.committer.maxFiles = 10
	for i := range 30 {
		w.remove(fmt.Sprintf("old/%03d.txt", i))
	}
	for file, content := range many("new/%03d.txt", 16) {
		w.write(file, content)
	}

	for part := 1; part <= 5; part++ {
		if got := w.commit(); got.Outcome != Committed {
			t.Fatalf("part %d: result = %+v, want a commit", part, got)
		}
	}

	if left := len(w.changes()); left != 0 {
		t.Errorf("%d changes are left after the last part, want none", left)
	}
	for i := range 11 {
		w.remove(fmt.Sprintf("new/%03d.txt", i))
	}
	w.wantHeld("from 16 files to 5")
}

// A commit takes a part of a large change, and what is looked at is the whole of it.
func TestAnEmptiedDirectoryIsHeldBeforeTheFirstPartOfItIsCommitted(t *testing.T) {
	w := newWorld(t, "", many("%03d.txt", 30))
	w.committer.maxFiles = 5
	for i := range 30 {
		w.remove(fmt.Sprintf("%03d.txt", i))
	}

	w.wantHeld("all 30")
}

func TestFilesThatWereAddedAndAreGoneAreNotCountedAsNewOnes(t *testing.T) {
	w := newWorld(t, "", many("%03d.txt", 30), atMost(10))
	for i := range 30 {
		w.remove(fmt.Sprintf("%03d.txt", i))
	}
	for file := range many("new/%03d.txt", 20) {
		w.write(file, "x\n")
	}
	listed := w.changes()
	w.removeAll("new")

	_, err := w.committer.Commit(context.Background(), listed)

	if failure, ok := errors.AsType[*Error](err); !ok || failure.Reason != pull.ReasonTooManyDeletions {
		t.Errorf("err = %v, want the commit refused with %s", err, pull.ReasonTooManyDeletions)
	}
}

// The files of a large branch are not listed for nothing: an application that removes a few has them counted no further than is needed.
func TestTheFilesOfTheBranchAreCountedOnlyAsFarAsTheAnswerNeeds(t *testing.T) {
	for name, c := range map[string]struct{ gone, added, most, want int }{
		"none was removed":                      {added: 2, most: 10},
		"as many are new":                       {gone: 3, added: 3, most: 10},
		"one more than are gone":                {gone: 4, added: 1, most: 10, want: 4},
		"twice as many, for more than the most": {gone: 20, most: 10, want: 40},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "", many("%03d.txt", 60), atMost(c.most))
			counted := 0
			w.committer.counted = func(string) { counted++ }
			for i := range c.gone {
				w.remove(fmt.Sprintf("%03d.txt", i))
			}
			for file := range many("new/%03d.txt", c.added) {
				w.write(file, "new\n")
			}

			if got := w.commit(); got.Outcome != Committed || counted != c.want {
				t.Errorf("result = %+v after %d files were counted, want a commit after %d", got, counted, c.want)
			}
		})
	}
}

func TestACommitIsNotMadeWhenTheFilesOfTheBranchCannotBeCounted(t *testing.T) {
	w := newWorld(t, "", base)
	w.remove(fileA)
	listed := w.changes()
	ctx, stop := context.WithCancel(context.Background())
	stop()

	err := w.committer.checkDeletions(ctx, listed, nil, nil)

	if failure, ok := errors.AsType[*Error](err); !ok || failure.Reason != ReasonCommitFailed {
		t.Errorf("err = %v, want a commit that failed", err)
	}
}
