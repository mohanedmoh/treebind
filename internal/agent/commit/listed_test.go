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
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/treebind/treebind/internal/agent/checkout"
	"github.com/treebind/treebind/internal/agent/gittest"
	"github.com/treebind/treebind/internal/agent/paths"
	"github.com/treebind/treebind/internal/agent/scan"
)

// A literal path of Git takes in more than the file of its name when a file and a directory take each other's place.
// Only what the commit step was given is committed.

const (
	// envFile is left out by its name, whatever the spec says, and privateFile by a pattern of spec.paths.
	envFile     = ".env"
	privateFile = "private.txt"
	dirName     = "dir"
	dirFile     = dirName + "/c.txt"
)

// excluding gives the world a scanner with a pattern of spec.paths that leaves files out.
func (w *world) excluding(patterns ...string) *world {
	w.t.Helper()
	filter, err := paths.NewFilter(nil, patterns, w.l.NeverSynced(), paths.Options{})
	if err != nil {
		w.t.Fatal(err)
	}
	w.scanner, err = scan.New(scan.Options{Layout: w.l, Git: w.f.GitOptions(), Filter: filter})
	if err != nil {
		w.t.Fatal(err)
	}
	return w
}

// listed are the changes that a scan finds now of the paths.
func (w *world) listed(want ...string) []scan.Change {
	w.t.Helper()
	var got []scan.Change
	for _, c := range w.changes() {
		if slices.Contains(want, c.Path) {
			got = append(got, c)
		}
	}
	if len(got) != len(want) {
		w.t.Fatalf("the scan lists %+v of %q", got, want)
	}
	return got
}

func (w *world) commitOnly(given []scan.Change) Result {
	w.t.Helper()
	got, err := w.committer.Commit(context.Background(), given)
	if err != nil {
		w.t.Fatalf("the commit failed: %v", err)
	}
	return got
}

func (w *world) removeAll(name string) {
	w.t.Helper()
	if err := os.RemoveAll(w.path(name)); err != nil {
		w.t.Fatal(err)
	}
}

// below makes files that the commit step is not given in the directory of the name.
func (w *world) below(name string) {
	w.t.Helper()
	w.write(name+"/"+envFile, "not for the repository\n")
	w.write(name+"/"+privateFile, "excluded by the spec\n")
	w.write(name+"/later.txt", "not settled\n")
}

// excluded are the names of files that no commit may hold: left out by the name of a secret, by a pattern of the spec,
// or not yet settled.
var excluded = []string{envFile, privateFile, "later.txt"}

// wantNoExcluded fails the test when a file that is left out is in the commit at HEAD, except the paths that are allowed,
// and returns the files of the commit.
func (w *world) wantNoExcluded(allowed ...string) []string {
	w.t.Helper()
	var names []string
	if out := w.git("ls-tree", "-r", "--name-only", "HEAD"); out != "" {
		names = strings.Split(out, "\n")
	}
	for _, name := range names {
		if slices.Contains(excluded, path.Base(name)) && !slices.Contains(allowed, name) {
			w.t.Errorf("the commit at HEAD holds %q, which is left out", name)
		}
	}
	return names
}

// wantNothingRead fails the test when Git has the content of a file that is left out. git add of the name that a directory
// has taken reads all that is in the directory, which can take far longer than a commit is given.
func (w *world) wantNothingRead(name string) {
	w.t.Helper()
	objects := w.git("cat-file", "--batch-all-objects", "--batch-check=%(objectname)")
	for _, file := range excluded {
		if strings.Contains(objects, w.git("hash-object", name+"/"+file)) {
			w.t.Errorf("Git has the content of %s/%s, which the commit was not given", name, file)
		}
	}
}

func TestAFileThatBecameADirectoryTakesNothingOfItIntoTheCommit(t *testing.T) {
	for _, name := range []string{fileA, "glob[1]*?.txt"} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "", map[string]string{name: "a\n", fileB: "b\n"}).excluding(privateFile)
			w.removeAll(name)
			w.below(name)

			got := w.commitOnly(w.listed(name))

			if got.Outcome != Committed || got.Files != 1 || len(got.Left) != 0 {
				t.Errorf("result = %+v, want the removal committed, and nothing left", got)
			}
			w.wantCommitted("D " + name)
			w.wantNothingRead(name)
			if names := w.wantNoExcluded(); !slices.Equal(names, []string{fileB}) {
				t.Errorf("the commit at HEAD holds %q, want %s alone", names, fileB)
			}
			if staged := w.staged(); len(staged) != 0 {
				t.Errorf("the index holds %q beyond HEAD", staged)
			}
		})
	}
}

func TestAFileThatBecomesADirectoryAfterTheScanTakesNothingOfItIntoTheCommit(t *testing.T) {
	for name, c := range map[string]struct {
		prepare func(w *world) string
		want    []string
		outcome Outcome
	}{
		"a new file": {
			prepare: func(w *world) string { w.write(fileNew, "new\n"); return fileNew },
			outcome: NothingToCommit,
		},
		"a file that was written": {
			prepare: func(w *world) string { w.write(fileA, "changed\n"); return fileA },
			want:    []string{"D " + fileA},
			outcome: Committed,
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "", base).excluding(privateFile)
			file := c.prepare(w)
			given := w.listed(file)
			w.removeAll(file)
			w.below(file)
			before := w.head()

			got := w.commitOnly(given)
			w.wantNothingRead(file)

			if got.Outcome != c.outcome || got.Files != len(c.want) || len(got.Left) != 0 {
				t.Errorf("result = %+v, want %s with %d files, and nothing left", got, c.outcome, len(c.want))
			}
			if c.outcome == NothingToCommit && w.head() != before {
				t.Error("a commit was made")
			}
			if c.outcome == Committed {
				w.wantCommitted(c.want...)
			}
			w.wantNoExcluded()
			if staged := w.staged(); len(staged) != 0 {
				t.Errorf("the index holds %q beyond HEAD", staged)
			}
		})
	}
}

func TestAFileThatTakesTheNameOfADirectoryIsCommittedWithTheRemovalOfTheFilesThatAreLeftOut(t *testing.T) {
	// A tree cannot hold a file dir and the file dir/private.txt, so the removal of the file that the agent does not
	// sync is a part of the commit of the file. It discloses nothing.
	w := newWorld(t, "", map[string]string{dirFile: "c\n", dirName + "/" + privateFile: "p\n", fileA: "a\n"}).excluding(privateFile)
	w.removeAll(dirName)
	w.write(dirName, "a file now\n")

	got := w.commitOnly(w.listed(dirName, dirFile))

	if got.Outcome != Committed || got.Files != 3 || len(got.Left) != 0 {
		t.Errorf("result = %+v, want three files committed and none left", got)
	}
	w.wantCommitted("A "+dirName, "D "+dirFile, "D "+dirName+"/"+privateFile)
	if names := w.wantNoExcluded(); !slices.Equal(names, []string{fileA, dirName}) {
		t.Errorf("the commit at HEAD holds %q, want the two files", names)
	}
	if left := w.changes(); len(left) != 0 {
		t.Errorf("a scan after the commit finds %+v", left)
	}

	// The application makes the directory again, with files that are left out in it and one that is not.
	w.removeAll(dirName)
	w.below(dirName)
	got = w.commitOnly(w.listed(dirName))
	if got.Outcome != Committed || got.Files != 1 || len(got.Left) != 0 {
		t.Errorf("result = %+v, want the removal of the file committed", got)
	}
	w.wantCommitted("D " + dirName)
	w.wantNoExcluded()

	got = w.commit()
	if got.Outcome != Committed || got.Files != 1 {
		t.Errorf("result = %+v, want the file that is not left out committed", got)
	}
	w.wantCommitted("A " + dirName + "/later.txt")
	if names := w.wantNoExcluded(dirName + "/later.txt"); !slices.Equal(names, []string{fileA, dirName + "/later.txt"}) {
		t.Errorf("the commit at HEAD holds %q", names)
	}
	if left := w.changes(); len(left) != 0 {
		t.Errorf("a scan after the commit finds %+v", left)
	}
}

func TestADeletionThatNothingForcesIsNotCommitted(t *testing.T) {
	// dir/private.txt is gone from the volume, and a path under the file dir/c.txt, which is given, is not a reason.
	w := newWorld(t, "", map[string]string{dirFile: "c\n", dirName + "/" + privateFile: "p\n"}).excluding(privateFile)
	w.removeAll(dirName + "/" + privateFile)
	w.write(dirFile, "changed\n")

	got := w.commitOnly(w.listed(dirFile))

	if got.Outcome != Committed || got.Files != 1 {
		t.Errorf("result = %+v, want the one file committed", got)
	}
	w.wantCommitted("M " + dirFile)
	if names := w.git("ls-tree", "-r", "--name-only", "HEAD"); names != dirFile+"\n"+dirName+"/"+privateFile {
		t.Errorf("the commit at HEAD holds %q, want the file that is left out still there", names)
	}
}

func TestWhatKeepOnlyTakesOutIsAdditionsAndDeletionsThatNothingForces(t *testing.T) {
	staged := []stagedPath{
		{"A", "dir"}, {"D", "dir/c.txt"}, {"D", "dir/sub/private.txt"}, {"A", "dir/.env"}, {"D", "other/x"},
		{"M", "file"}, {"D", "file/deep"}, {"D", "directory/y"}, {"A", "given-dir/.env"},
	}
	given := map[string]bool{"dir": true, "dir/c.txt": true, "file": true, "given-dir": true}

	got := strays(staged, given)

	want := []string{"dir/.env", "other/x", "directory/y", "given-dir/.env"}
	if !slices.Equal(got, want) {
		t.Errorf("strays = %q, want %q: a deletion is kept only below a file that is given", got, want)
	}
}

func TestAGivenPathThatIsNoLongerStagedIsSaidToBeLeft(t *testing.T) {
	before := []stagedPath{{"A", "a"}, {"D", "b"}, {"A", "c"}}
	after := []stagedPath{{"D", "b"}}

	got := left(before, after, map[string]bool{"a": true, "b": true})

	if !slices.Equal(got, []string{"a"}) {
		t.Errorf("left = %q, want a: it was staged and is not now, and c was not given", got)
	}
}

func TestADirectoryThatBecameALinkIsCommittedWithTheRemovalOfTheFilesThatAreLeftOut(t *testing.T) {
	// A tree cannot hold the link dir and the file dir/private.txt either.
	w := newWorld(t, "", map[string]string{dirName + "/" + privateFile: "p\n", fileA: "a\n"}).excluding(privateFile)
	w.removeAll(dirName)
	if err := os.Symlink(".", w.path(dirName)); err != nil {
		t.Fatal(err)
	}

	got := w.commitOnly(w.listed(dirName))

	if got.Outcome != Committed || got.Files != 2 || len(got.Left) != 0 {
		t.Errorf("result = %+v, want the link and the removal committed", got)
	}
	w.wantCommitted("A "+dirName, "D "+dirName+"/"+privateFile)
	if names := w.wantNoExcluded(); !slices.Equal(names, []string{fileA, dirName}) {
		t.Errorf("the commit at HEAD holds %q", names)
	}
}

func TestTheFirstCommitTakesOnlyWhatIsGiven(t *testing.T) {
	w := newWorld(t, "", nil)
	w.write(fileNew, "new\n")
	w.write(fileA, "a\n")
	given := w.listed(fileNew, fileA)
	w.removeAll(fileA)
	w.below(fileA)

	got := w.commitOnly(given)

	if got.Outcome != Committed || got.Files != 1 || len(got.Left) != 0 {
		t.Errorf("result = %+v, want the one file committed, and nothing left", got)
	}
	w.wantCommitted("A " + fileNew)
	if names := w.wantNoExcluded(); !slices.Equal(names, []string{fileNew}) {
		t.Errorf("the commit at HEAD holds %q, want %s alone", names, fileNew)
	}
}

func TestACheckoutOfADirectoryOfTheRepositoryTakesOnlyWhatIsGiven(t *testing.T) {
	const directory = "grafana/dashboards"
	f := gittest.New(t)
	f.Publish(branchMain, map[string]string{directory + "/" + fileA: "a\n", directory + "/" + fileB: "b\n"})
	l := f.Layout("")
	options := f.CheckoutOptions(l, branchMain)
	options.Path = directory
	if made, err := checkout.Open(context.Background(), options); err != nil || made.Outcome != checkout.Cloned {
		t.Fatalf("the checkout was not made: %+v, %v", made, err)
	}
	committer, err := New(Options{Layout: l, Git: f.GitOptions()})
	if err != nil {
		t.Fatal(err)
	}
	w := (&world{t: t, f: f, l: l, committer: committer}).excluding(privateFile)
	w.removeAll(fileA)
	w.below(fileA)

	got := w.commitOnly(w.listed(fileA))

	if got.Outcome != Committed || got.Files != 1 || len(got.Left) != 0 {
		t.Errorf("result = %+v, want the removal committed, and nothing left", got)
	}
	w.wantCommitted("D " + fileA)
	if names := w.wantNoExcluded(); !slices.Equal(names, []string{fileB}) {
		t.Errorf("the commit at HEAD holds %q, want %s", names, fileB)
	}
}
