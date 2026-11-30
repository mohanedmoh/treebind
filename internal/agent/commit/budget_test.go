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
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// One commit takes a bounded number of files and of bytes, so that it ends whatever has settled. The rest is as it was, and
// the next commit takes the next of it (docs/adr/0052).

func budget(w *world, files int, bytes int64) *world {
	w.committer.maxFiles, w.committer.maxBytes = files, bytes
	return w
}

func TestACommitTakesAsManyFilesAsItsBudgetAndTheNextTakesTheRestWithTheRemovalsLast(t *testing.T) {
	w := budget(newWorld(t, "", base), 2, 1<<30)
	for i := range 5 {
		w.write(fmt.Sprintf("n%d.txt", i), "x\n")
	}
	remove(w, fileA)
	commits := make([][]string, 0, 3)

	for rest := 6; rest > 0; {
		got := w.commit()
		if got.Outcome != Committed || got.Rest != rest-got.Files || len(got.Unsettled) != 0 {
			t.Fatalf("result = %+v with %d waiting, want some committed and the rest counted", got, rest)
		}
		rest = got.Rest
		commits = append(commits, w.committed())
	}

	want := [][]string{{"A n0.txt", "A n1.txt"}, {"A n2.txt", "A n3.txt"}, {"A n4.txt", "D " + fileA}}
	if !slices.EqualFunc(commits, want, slices.Equal[[]string]) {
		t.Errorf("the commits changed %q, want %q", commits, want)
	}
}

func TestACommitTakesAsManyBytesAsItsBudgetAndOneFileThatIsLargerAlone(t *testing.T) {
	w := budget(newWorld(t, "", base), 100, 10)
	w.write("1.txt", "123456\n")
	w.write("2.txt", "123456\n")
	w.write("3.txt", strings.Repeat("larger than the budget", 10))
	commits := make([][]string, 0, 3)

	for range 3 {
		w.commit()
		commits = append(commits, w.committed())
	}

	want := [][]string{{"A 1.txt"}, {"A 2.txt"}, {"A 3.txt"}}
	if !slices.EqualFunc(commits, want, slices.Equal[[]string]) {
		t.Errorf("the commits changed %q, want %q", commits, want)
	}
}

func TestARenamedFileIsInTheRepositoryAtEveryCommitOfABudget(t *testing.T) {
	w := budget(newWorld(t, "", base), 1, 1<<30)
	if err := os.Rename(w.path(fileA), w.path("z.txt")); err != nil {
		t.Fatal(err)
	}

	first := w.commit()

	// The new name first: a repository that is cut off between the two has both, and never neither.
	if first.Rest != 1 {
		t.Errorf("result = %+v, want one change left", first)
	}
	w.wantCommitted("A z.txt")
	w.commit()
	w.wantCommitted("D " + fileA)
}

func TestARemovalThatAFileOfTheCommitForcesIsInTheSameCommit(t *testing.T) {
	// A tree cannot hold a.txt and a.txt/b, so the removal cannot wait for a later commit.
	w := budget(newWorld(t, "", base), 1, 1<<30)
	remove(w, fileA)
	w.write(fileA+"/b", "b\n")
	w.write(fileA+"/c", "c\n")

	got := w.commit()

	if got.Outcome != Committed || len(got.Left) != 0 || got.Rest != 1 {
		t.Errorf("result = %+v, want the removal and the first file committed", got)
	}
	w.wantCommitted("A "+fileA+"/b", "D "+fileA)
	w.commit()
	w.wantCommitted("A " + fileA + "/c")
}

func TestAFileThatIsNotCommittedDoesNotUseTheBudget(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its mode says")
	}
	w := budget(newWorld(t, "", base), 1, 1<<30)
	w.write("1-locked.txt", "x\n")
	w.write("2.txt", "y\n")
	if err := os.Chmod(w.path("1-locked.txt"), 0); err != nil {
		t.Fatal(err)
	}

	got := w.commit()

	if got.Outcome != Committed || got.Rest != 0 || !slices.Equal(got.Unreadable, []string{"1-locked.txt"}) {
		t.Errorf("result = %+v, want the file after the one that cannot be read committed", got)
	}
	w.wantCommitted("A 2.txt")
}

func TestThereIsRoomForAllThatHasSettledOrNothingIsCommitted(t *testing.T) {
	// The room is asked for every change that is given, and not for the ones of the budget (docs/adr/0051).
	more, files := int64(1<<30), int64(1)
	w := budget(newWorld(t, "", base, withFiles(&more, &files)), 1, 1<<30)
	w.write("1.txt", "one\n")
	w.write("2.txt", "two\n")
	before := w.head()

	_, err := w.committer.Commit(t.Context(), w.changes())

	var failure *Error
	if !errors.As(err, &failure) || failure.Reason != ReasonInsufficientSpace || w.head() != before {
		t.Errorf("error = %v, want InsufficientSpace and no commit, though one of the two would fit", err)
	}
}

func TestTheTimeOfACommandGrowsWithTheBytesThatItReads(t *testing.T) {
	c := &Committer{readTimeout: 2 * time.Minute}
	for bytes, want := range map[int64]time.Duration{
		0: 2 * time.Minute, 1 << 20: 2 * time.Minute, 1 << 30: 2*time.Minute + 512*time.Second,
		64 << 30: 2*time.Minute + 32768*time.Second,
	} {
		if got := c.timeFor(bytes); got != want {
			t.Errorf("timeFor(%d) = %v, want %v", bytes, got, want)
		}
	}
}
