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
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/agent/diskspace"
	"github.com/treebind/treebind/internal/agent/scan"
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

// Else a file would wait for as long as files are written whose names come before its own.
func TestTheFilesThatACommitHadNoPlaceForAreBeforeNewerOnes(t *testing.T) {
	const files = 8
	w := budget(newWorld(t, "", base), files, 1<<30)
	want := make([]string, 0, files)
	for i := range 2 * files {
		name := fmt.Sprintf("old%02d", i)
		w.write(name, "x\n")
		if i >= files {
			want = append(want, "A "+name)
		}
	}
	w.commit()
	for i := range files {
		w.write(fmt.Sprintf("new%02d", i), "x\n")
	}

	got := w.commit()

	if got.Rest != files {
		t.Errorf("%d files wait, want the %d new ones", got.Rest, files)
	}
	w.wantCommitted(want...)
}

func TestTheChangesAreGivenInOrderUntilNoMoreAreWanted(t *testing.T) {
	w := newWorld(t, "", base)
	changes := []scan.Change{{Path: "gone", Kind: scan.Deleted}, {Path: "one", Seen: scan.Seen{Present: true}}, {Path: "two", Seen: scan.Seen{Present: true}}}

	var given []string
	for change := range w.committer.inOrder(changes) {
		if given = append(given, change.Path); len(given) == 2 {
			break
		}
	}

	if want := []string{"one", "two"}; !slices.Equal(given, want) {
		t.Errorf("given are %q, want %q", given, want)
	}
}

func TestTheFilesThatAreGoneAreTakenOutOfACopyOfTheListOfTheScan(t *testing.T) {
	w := newWorld(t, "", base)
	changes := make([]scan.Change, 0, 5)
	for i, name := range []string{"a", "b", "c", "d", "e"} {
		if i%2 == 0 {
			w.write(name, "x\n")
		}
		changes = append(changes, scan.Change{Path: name, Kind: scan.Added, Seen: scan.Seen{Present: true}})
	}
	was := slices.Clone(changes)

	given, gone, err := w.committer.pathsOf(changes)

	if want := []scan.Change{was[0], was[2], was[4]}; err != nil || gone != 2 || !slices.Equal(given, want) {
		t.Errorf("given are %v and %d are gone, %v, want %v and 2", given, gone, err, want)
	}
	if !slices.Equal(changes, was) {
		t.Errorf("the list of the scan is %v now, want it as it was, %v", changes, was)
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

// taking is how much memory the function takes for each of the files, of which it may give back a part.
func taking(files int, do func()) int {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	do()
	runtime.ReadMemStats(&after)
	return int(after.TotalAlloc-before.TotalAlloc) / files
}

// An application can change tens of thousands of files at once. A commit takes a part of them, and what the agent holds of the others
// is memory that the Git which stages that part does not get.
func TestTheFilesThatWaitForALaterCommitTakeLittleMemory(t *testing.T) {
	const files = 10_000
	w := budget(newWorld(t, "", base), 1, 1<<30)
	w.write(fileA, "edited\n")
	changes := w.changes()
	for i := range files {
		changes = append(changes, scan.Change{Path: fmt.Sprintf("z/%06d", i), Kind: scan.Modified, Seen: scan.Seen{Present: true, Mode: 0o600, Size: 1}})
	}

	took := taking(files, func() {
		given, _, err := w.committer.pathsOf(changes)
		if err != nil {
			t.Fatal(err)
		}
		looked, err := w.committer.look(context.Background(), given)
		if err != nil {
			t.Fatal(err)
		}
		if len(looked.rest) != files || len(looked.settled) != 1 {
			t.Fatalf("%d files wait and %d are taken, want %d and 1", len(looked.rest), len(looked.settled), files)
		}
	})

	if took > 80 {
		t.Errorf("the commit took %d bytes for each file that waits, want at most 80", took)
	}
}

func TestTheRoomForACommitIsAskedWithoutAListOfItsFiles(t *testing.T) {
	const files = 2_000
	w := newWorld(t, "", base)
	for i := range files {
		w.write(fmt.Sprintf("d/%04d", i), "x\n")
	}
	changes := w.changes()
	lstat, done := w.l.LstatWorkTree()
	defer done()
	looks := taking(files, func() {
		for _, change := range changes {
			if _, err := lstat(change.Path); err != nil {
				t.Fatal(err)
			}
		}
	})

	took := taking(files, func() {
		if err := w.committer.room(context.Background(), changes, diskspace.Room{Bytes: 1 << 40, Files: files}); err != nil {
			t.Fatal(err)
		}
	})

	if took > looks+16 {
		t.Errorf("the look for room took %d bytes for each file, and the looks at the files alone %d", took, looks)
	}
}

// The order in which a commit takes the files is by what the last one had no place for, and to know that the agent needs no list of it.
func TestTheFilesThatACommitHadNoPlaceForAreNotKept(t *testing.T) {
	const files = 10_000
	w := budget(newWorld(t, "", base), 1, 1<<30)
	w.write(fileA, "edited\n")
	held := func() uint64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	one := w.changes()
	before := held()

	func() {
		changes := one
		for i := range files {
			changes = append(changes, scan.Change{Path: fmt.Sprintf("a/directory/with/a/name/of/some/length/%06d", i), Kind: scan.Modified,
				Seen: scan.Seen{Present: true, Mode: 0o600, Size: 1}})
		}
		if _, err := w.committer.look(context.Background(), changes); err != nil {
			t.Fatal(err)
		}
	}()

	if kept := int(held()-before) / files; kept > 32 {
		t.Errorf("after a commit the agent keeps %d bytes of each file that it had no place for, want at most 32", kept)
	}
	runtime.KeepAlive(w)
}
