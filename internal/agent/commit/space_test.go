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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/agent/diskspace"
	"github.com/treebind/treebind/internal/agent/scan"
)

// withFiles is a volume that has the reserve and the bytes more, and room for the files more, whichever it says when it is asked.
func withFiles(more, files *int64) func(*Options) {
	return func(o *Options) {
		o.Free = func(string) (diskspace.Free, error) {
			return diskspace.Free{Bytes: diskspace.Reserve + *more, Files: diskspace.ReserveFiles + *files, CountsFiles: true, Uncompressed: true}, nil
		}
	}
}

func TestCommitWaitsForTheRoomForTheSettledFiles(t *testing.T) {
	more, files := int64(-1), int64(1<<20)
	w := newWorld(t, "grafana", base, withFiles(&more, &files))
	w.write("big.bin", strings.Repeat("x", 1<<20))
	before := w.git("rev-parse", "HEAD")

	// Less than the reserve, and then the reserve with no room for one more file.
	for _, room := range [][2]int64{{-1, 1 << 20}, {1 << 30, 0}} {
		more, files = room[0], room[1]
		_, err := w.committer.Commit(context.Background(), w.changes())

		failure, ok := errors.AsType[*Error](err)
		if !ok || failure.Reason != ReasonInsufficientSpace || !strings.Contains(failure.Message, "nothing was committed") {
			t.Fatalf("with %d bytes and %d files more than the reserve: %v", room[0], room[1], err)
		}
		if w.git("rev-parse", "HEAD") != before || w.fenced.Load() != 0 {
			t.Error("something was written")
		}
		if _, err := os.Stat(w.path("big.bin")); err != nil {
			t.Errorf("the file of the application: %v", err)
		}
	}

	files = 1
	if got := w.commit(); got.Outcome != Committed || got.Files != 1 {
		t.Errorf("with room again: %+v", got)
	}
}

// Git compresses what it keeps, so the size of a file says nothing of the room that its commit needs, and is not asked for.
func TestACommitOfAFileLargerThanWhatIsFreeIsTried(t *testing.T) {
	more, files := int64(64<<10), int64(1<<20)
	w := newWorld(t, "grafana", base, withFiles(&more, &files))
	w.write("big.log", strings.Repeat("a line of a log that compresses well\n", (1<<20)/37))

	if got := w.commit(); got.Outcome != Committed || got.Files != 1 {
		t.Errorf("a file of 1 MiB that compresses well, with room for 64 KiB: %+v", got)
	}
}

// bigContent is 1 MiB that no other file of a test has, so that Git has an object for it only when a test commits it.
func bigContent(tag string) string { return strings.Repeat(tag+"|", (1<<20)/(len(tag)+1)) }

// Git has the content of a file that was renamed, copied, or whose mode changed, and keeps no new file for it, however small.
func TestACommitOfContentThatGitHasAlreadyNeedsNoRoomForTheContent(t *testing.T) {
	more, files := int64(1<<30), int64(0)
	tree := map[string]string{fileA: "a\n", "big.bin": bigContent("tracked")}
	for i := range 40 {
		tree["small/"+strconv.Itoa(i)] = strconv.Itoa(i) + "\n"
	}
	w := newWorld(t, "grafana", tree, withFiles(&more, &files))

	if err := os.Rename(w.path("big.bin"), w.path("renamed.bin")); err != nil {
		t.Fatal(err)
	}
	if got := w.commit(); got.Outcome != Committed || got.Files != 2 {
		t.Fatalf("a rename of a file with room for no new file: %+v", got)
	}
	if err := os.Chmod(w.path("renamed.bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := w.commit(); got.Outcome != Committed || got.Files != 1 {
		t.Errorf("a change of the mode of a file with room for no new file: %+v", got)
	}
	if err := os.Rename(w.path("small"), w.path("moved")); err != nil {
		t.Fatal(err)
	}
	if got := w.commit(); got.Outcome != Committed || got.Files != 80 {
		t.Errorf("a rename of a directory of small files with room for no new file: %+v", got)
	}
	w.write("copy.txt", "a\n")
	if got := w.commit(); got.Outcome != Committed || got.Files != 1 {
		t.Errorf("a copy of a small file with room for no new file: %+v", got)
	}
}

func TestACommitOfContentGitDoesNotHaveYetIsCountedOnce(t *testing.T) {
	more, files := int64(1<<30), int64(1)
	w := newWorld(t, "grafana", base, withFiles(&more, &files))
	// Two files with the same content are one for Git.
	w.write("one.bin", bigContent("new"))
	w.write("two.bin", bigContent("new"))
	if got := w.commit(); got.Outcome != Committed || got.Files != 2 {
		t.Fatalf("two files of one new content with room for one: %+v", got)
	}

	w.write("three.bin", bigContent("three"))
	w.write("four.bin", bigContent("four"))
	_, err := w.committer.Commit(context.Background(), w.changes())

	if failure, ok := errors.AsType[*Error](err); !ok || failure.Reason != ReasonInsufficientSpace || !strings.Contains(failure.Message, "257") {
		t.Errorf("two new contents with room for one: %v", err)
	}
}

func TestACommitThatAFullVolumeRefusesSaysNoRoom(t *testing.T) {
	c := &Committer{}
	for errno, reason := range map[syscall.Errno]string{syscall.ENOSPC: ReasonInsufficientSpace, syscall.EROFS: ReasonCommitFailed} {
		if got := c.fail(&os.PathError{Op: "write", Path: "x", Err: errno}, "cannot"); got.Reason != reason {
			t.Errorf("%v: reason %s, want %s", errno, got.Reason, reason)
		}
	}
}

// A commit is made of all the changes or of none: a part of them can hold the removal of a rename without the new file, and a
// path that stages what was left out below it.
func TestACommitThatDoesNotFitAsAWholeCommitsNothing(t *testing.T) {
	for name, change := range map[string]func(*world){
		"one file too many": func(w *world) {
			w.write("big.bin", bigContent("big"))
			w.write("small.txt", "one\n")
		},
		"a file that was replaced by ones with new content under other names": func(w *world) {
			w.remove(fileA)
			w.write("renamed.bin", bigContent("renamed"))
			w.write("other.bin", bigContent("other"))
		},
		"a file that a directory replaced": func(w *world) {
			w.remove(fileA)
			w.write(fileA+"/big.bin", bigContent("below"))
			w.write(fileA+"/small.txt", "one\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			more, files := int64(1<<30), int64(1)
			w := newWorld(t, "grafana", base, withFiles(&more, &files))
			change(w)
			before := w.head()

			_, err := w.committer.Commit(context.Background(), w.changes())

			failure, ok := errors.AsType[*Error](err)
			if !ok || failure.Reason != ReasonInsufficientSpace || !strings.Contains(failure.Message, "nothing was committed") {
				t.Fatalf("commit: %v, want InsufficientSpace", err)
			}
			if w.head() != before || w.staged() != nil || w.fenced.Load() != 0 {
				t.Errorf("something was written: head moved %t, staged %v", w.head() != before, w.staged())
			}

			files = 2
			if got := w.commit(); got.Outcome != Committed || len(w.changes()) != 0 {
				t.Errorf("with room again: %+v, left %v", got, w.changes())
			}
		})
	}
}

// A commit that is refused is asked for again at every scan, which must not read a large file each time.
func TestACommitThatIsRefusedAgainDoesNotReadTheSameFileAgain(t *testing.T) {
	log := filepath.Join(t.TempDir(), "hashed")
	more, files := int64(1<<30), int64(0)
	w := newWorld(t, "grafana", base, withFiles(&more, &files), func(o *Options) {
		stand := filepath.Join(t.TempDir(), "git")
		script := "#!/bin/sh\nfor arg in \"$@\"; do [ \"$arg\" = hash-object ] && echo x >> '" + log + "'; done\nexec '" +
			o.Git.Git + "' \"$@\"\n"
		if err := os.WriteFile(stand, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		o.Git.Git = stand
	})
	w.write("big.bin", bigContent("big"))
	hashed := func() int {
		out, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(out), "x")
	}
	refused := func() {
		t.Helper()
		_, err := w.committer.Commit(context.Background(), w.changes())
		if failure, ok := errors.AsType[*Error](err); !ok || failure.Reason != ReasonInsufficientSpace {
			t.Fatalf("commit: %v, want InsufficientSpace", err)
		}
	}

	refused()
	refused()
	if got := hashed(); got != 1 {
		t.Errorf("the file was read %d times, want once", got)
	}
	// Another content is another file to look at.
	w.write("big.bin", bigContent("other"))
	refused()
	if got := hashed(); got != 2 {
		t.Errorf("after a change the file was read %d times in all, want twice", got)
	}
}

func TestACommitWithRoomForNoneOfItsFilesSaysSoAndWritesNothing(t *testing.T) {
	more, files := int64(-1), int64(1<<20)
	w := newWorld(t, "grafana", base, withFiles(&more, &files))
	w.write("one.txt", "one\n")
	before := w.git("rev-parse", "HEAD")

	_, err := w.committer.Commit(context.Background(), w.changes())

	if failure, ok := errors.AsType[*Error](err); !ok || failure.Reason != ReasonInsufficientSpace || w.git("rev-parse", "HEAD") != before {
		t.Errorf("a volume below its reserve: %v", err)
	}
}

func (w *world) remove(name string) {
	w.t.Helper()
	if err := os.Remove(w.path(name)); err != nil {
		w.t.Fatal(err)
	}
}

// refusingAdd is a git that is refused as by a full volume when it stages files, while the file refuse is there, and that counts
// in the file added how often it is to stage some.
func refusingAdd(t *testing.T, real, refuse, added string) string {
	t.Helper()
	stand := filepath.Join(t.TempDir(), "git")
	script := `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = --stdin ]; then
    echo x >> '` + added + `'
    if [ -e '` + refuse + `' ]; then
      echo 'error: unable to write loose object file: No space left on device' >&2
      exit 128
    fi
  fi
done
exec '` + real + `' "$@"
`
	if err := os.WriteFile(stand, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return stand
}

// A commit that the volume refused while it wrote fills the volume at each try, also for the application. The same changes are
// not tried again until the volume has the reserve more free than before the try, or a wait that grows has passed; other changes
// are tried at once.
func TestACommitThatAFullVolumeRefusedIsNotTriedAgainAtEachScan(t *testing.T) {
	dir := t.TempDir()
	refuse, added := filepath.Join(dir, "refuse"), filepath.Join(dir, "added")
	if err := os.WriteFile(refuse, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	more := int64(1 << 30)
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	w := newWorld(t, "grafana", base, func(o *Options) {
		o.Free = func(string) (diskspace.Free, error) {
			return diskspace.Free{Bytes: diskspace.Reserve + more, Uncompressed: true}, nil
		}
		o.Now = func() time.Time { return now }
		o.Git.Git = refusingAdd(t, o.Git.Git, refuse, added)
	})
	adds := func() int {
		out, _ := os.ReadFile(added)
		return strings.Count(string(out), "x")
	}
	try := func(want int) {
		t.Helper()
		_, err := w.committer.Commit(context.Background(), w.changes())
		if failure, ok := errors.AsType[*Error](err); !ok || failure.Reason != ReasonInsufficientSpace {
			t.Fatalf("commit: %v, want InsufficientSpace", err)
		}
		if got := adds(); got != want {
			t.Fatalf("Git was asked to add %d times, want %d", got, want)
		}
	}
	w.write("big.bin", bigContent("big"))

	try(1)
	// The next scans, a little later, do not try the same again, and say why.
	now = now.Add(30 * time.Second)
	try(1)
	if _, err := w.committer.Commit(context.Background(), w.changes()); !strings.Contains(err.Error(), "tried again") {
		t.Errorf("message = %q", err)
	}
	// Room that grows by the reserve is tried at once.
	more += diskspace.Reserve
	try(2)
	// Then the wait has grown, and only its end tries again.
	now = now.Add(90 * time.Second)
	try(2)
	now = now.Add(time.Minute)
	try(3)
	// Changes that are not the ones that were refused are tried at once.
	w.write("small.txt", "small\n")
	try(4)

	if err := os.Remove(refuse); err != nil {
		t.Fatal(err)
	}
	w.write("small.txt", "smaller\n")
	if got := w.commit(); got.Outcome != Committed {
		t.Errorf("with room: %+v", got)
	}
}

// Git keeps where a link leads and not what is there, which is a short content that the reserve is for.
func TestACommitOfALinkNeedsNoRoomForWhatItLeadsTo(t *testing.T) {
	more, files := int64(1<<30), int64(0)
	w := newWorld(t, "grafana", base, withFiles(&more, &files))
	link(w, filepath.Join(outside(t, "big.bin"), "big.bin"), "to-a-new-content")

	if got := w.commit(); got.Outcome != Committed || got.Files != 1 {
		t.Errorf("a link with room for no new file: %+v", got)
	}
}

// A file that is behind a link out of the claim is not a file of the claim, whatever the directory that the link leads to holds.
func TestAFileBehindALinkToADirectoryOutsideTheClaimIsNotCountedForTheRoom(t *testing.T) {
	w := newWorld(t, "", base)
	link(w, outside(t, "big.bin"), "out")
	w.write("here.bin", bigContent("here"))
	// A volume with the reserve and no room for one file more.
	tight := diskspace.Room{Bytes: 1 << 30}

	err := w.committer.room(context.Background(), []scan.Change{{Path: "here.bin", Kind: scan.Added}}, tight)
	if failure, ok := errors.AsType[*Error](err); !ok || failure.Reason != ReasonInsufficientSpace {
		t.Fatalf("a new file of the claim with no room for it: %v, want it refused", err)
	}
	err = w.committer.room(context.Background(), []scan.Change{{Path: "out/big.bin", Kind: scan.Added}}, tight)

	if err != nil {
		t.Errorf("a file that is behind a link out of the claim was counted: %v", err)
	}
}

// One file that cannot be read fails a look at many: the others are looked at one by one, and still count.
func TestAFileThatCannotBeReadDoesNotTurnTheCountOfTheOthersOff(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file that nobody may read")
	}
	more, files := int64(1<<30), int64(1)
	w := newWorld(t, "grafana", base, withFiles(&more, &files))
	w.write("three.bin", bigContent("three"))
	w.write("four.bin", bigContent("four"))
	w.write("locked.bin", bigContent("locked"))
	if err := os.Chmod(w.path("locked.bin"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(w.path("locked.bin"), 0o644) })

	_, err := w.committer.Commit(context.Background(), w.changes())

	if failure, ok := errors.AsType[*Error](err); !ok || failure.Reason != ReasonInsufficientSpace {
		t.Errorf("two new contents with room for one, beside a file that cannot be read: %v", err)
	}
}
