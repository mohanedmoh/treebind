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
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/agent/scan"
)

// commitSeen commits what a scan saw, and calls between, when it is set, after the committer has looked at the files and
// before it stages them.
func (w *world) commitSeen(listed []scan.Change, between func()) Result {
	w.t.Helper()
	w.committer.beforeAdd = between
	defer func() { w.committer.beforeAdd = nil }()
	got, err := w.committer.Commit(context.Background(), listed)
	if err != nil {
		w.t.Fatalf("the commit failed: %v", err)
	}
	return got
}

// content is what the commit at HEAD holds of a file.
func (w *world) content(name string) string {
	w.t.Helper()
	out, err := w.f.PlainErr(w.l.WorkTree, []string{"GIT_DIR=" + w.l.GitDir, "GIT_WORK_TREE=" + w.l.WorkTree},
		"cat-file", "blob", "HEAD:"+name)
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

// rewriteKeepingTimes writes other content of the same size over a file and puts its modification time back, as
// rsync -t does.
func (w *world) rewriteKeepingTimes(name, content string) {
	w.t.Helper()
	before, err := os.Stat(w.path(name))
	if err != nil {
		w.t.Fatal(err)
	}
	if int(before.Size()) != len(content) {
		w.t.Fatalf("the new content of %s has %d bytes, want the %d that it has", name, len(content), before.Size())
	}
	w.write(name, content)
	if err := os.Chtimes(w.path(name), time.Time{}, before.ModTime()); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) wantUnsettled(got Result, want ...string) {
	w.t.Helper()
	if !slices.Equal(got.Unsettled, want) {
		w.t.Errorf("unsettled = %q, want %q", got.Unsettled, want)
	}
}

func (w *world) wantNothingStaged() {
	w.t.Helper()
	if staged := w.staged(); len(staged) != 0 {
		w.t.Errorf("the index holds %q beyond HEAD", staged)
	}
}

func TestAFileThatIsWrittenBetweenTheLookAndTheAddIsNotCommittedAndTheRestIs(t *testing.T) {
	w := newWorld(t, "", base)
	w.write(fileA, "settled\n")
	w.write(fileNew, "done\n")

	got := w.commitSeen(w.changes(), func() { w.write(fileA, "half of what the appli") })

	if got.Outcome != Committed || got.Files != 1 {
		t.Errorf("result = %+v, want the one file that did not change committed", got)
	}
	w.wantUnsettled(got, fileA)
	w.wantCommitted("A " + fileNew)
	if c := w.content(fileA); c != base[fileA] {
		t.Errorf("the commit holds %q of %s, want what it held before", c, fileA)
	}
	if message := w.git("log", "-1", "--format=%B"); message != "treebind: sync "+fileNew {
		t.Errorf("message = %q, want the one file that is in the commit", message)
	}
	w.wantNothingStaged()

	// What the application finished writing is committed by a later turn.
	w.write(fileA, "the whole of it\n")
	if next := w.commit(); next.Outcome != Committed || len(next.Unsettled) != 0 {
		t.Errorf("the next commit = %+v, want the file committed", next)
	}
	if c := w.content(fileA); c != "the whole of it\n" {
		t.Errorf("the commit holds %q", c)
	}
}

func TestAMessageNamesTheFileThatIsLeftWhenTheOneAfterItIsTakenOut(t *testing.T) {
	w := newWorld(t, "", base)
	w.write(fileA, "done\n")
	w.write(fileNew, "settled\n")

	got := w.commitSeen(w.changes(), func() { w.write(fileNew, "half of what the appli") })

	w.wantUnsettled(got, fileNew)
	w.wantCommitted("M " + fileA)
	if message := w.git("log", "-1", "--format=%B"); message != "treebind: sync "+fileA {
		t.Errorf("message = %q, want the one file that is in the commit", message)
	}
}

func TestOtherContentOfTheSameSizeAndModificationTimeIsNotCommitted(t *testing.T) {
	t.Run("written between the look and the add", func(t *testing.T) {
		w := newWorld(t, "", base)
		w.write(fileA, "settled\n")
		listed := w.changes()
		before := w.head()

		got := w.commitSeen(listed, func() { w.rewriteKeepingTimes(fileA, "SETTLED\n") })

		if got.Outcome != NothingToCommit || got.Files != 0 || got.Commit != "" {
			t.Errorf("result = %+v, want nothing committed", got)
		}
		w.wantUnsettled(got, fileA)
		if w.head() != before {
			t.Error("a commit was made")
		}
		w.wantNothingStaged()
	})

	t.Run("written between the scan and the commit", func(t *testing.T) {
		w := newWorld(t, "", base)
		w.write(fileA, "settled\n")
		listed := w.changes()
		before := w.head()
		// The change time of the file is what tells, so let the clock of the volume move on.
		time.Sleep(20 * time.Millisecond)
		w.rewriteKeepingTimes(fileA, "SETTLED\n")

		got := w.commitSeen(listed, nil)

		if got.Outcome != NothingToCommit {
			t.Errorf("result = %+v, want nothing committed", got)
		}
		w.wantUnsettled(got, fileA)
		if w.head() != before {
			t.Error("a commit was made")
		}
	})
}

func TestAFileThatIsRemovedMadeAgainOrRetargetedBetweenTheLookAndTheAddIsNotCommitted(t *testing.T) {
	for name, c := range map[string]struct {
		prepare, between func(w *world)
	}{
		"removed, the first half of a save": {
			prepare: func(w *world) { w.write(fileA, "changed\n") },
			between: func(w *world) { remove(w, fileA) },
		},
		"a deleted file that is back": {
			prepare: func(w *world) { remove(w, fileA) },
			between: func(w *world) { w.write(fileA, "half") },
		},
		"a link that points elsewhere": {
			prepare: func(w *world) { remove(w, fileA); link(w, fileB, fileA) },
			between: func(w *world) { remove(w, fileA); link(w, fileC, fileA) },
		},
		"a file that became a link": {
			prepare: func(w *world) { w.write(fileA, "changed\n") },
			between: func(w *world) { remove(w, fileA); link(w, fileB, fileA) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "", base)
			c.prepare(w)
			before := w.head()

			got := w.commitSeen(w.changes(), func() { c.between(w) })

			if got.Outcome != NothingToCommit {
				t.Errorf("result = %+v, want nothing committed", got)
			}
			w.wantUnsettled(got, fileA)
			if w.head() != before {
				t.Error("a commit was made")
			}
			w.wantNothingStaged()
		})
	}
}

func remove(w *world, name string) {
	w.t.Helper()
	if err := os.Remove(w.path(name)); err != nil {
		w.t.Fatal(err)
	}
}

func link(w *world, target, name string) {
	w.t.Helper()
	if err := os.Symlink(target, w.path(name)); err != nil {
		w.t.Fatal(err)
	}
}

func TestTheFirstCommitOfARepositoryLeavesOutAFileThatIsWritten(t *testing.T) {
	w := newWorld(t, "", nil)
	w.write(fileA, "settled\n")
	w.write(fileNew, "done\n")

	got := w.commitSeen(w.changes(), func() { w.write(fileA, "and more is writt") })

	if got.Outcome != Committed || got.Files != 1 {
		t.Errorf("result = %+v, want one file in the first commit", got)
	}
	w.wantUnsettled(got, fileA)
	w.wantCommitted("A " + fileNew)
}

func TestDeletionsRenamesLinksAndLineEndingsAreCommittedAsTheyAre(t *testing.T) {
	const windows = "one\r\ntwo\r\n\r\n"
	w := newWorld(t, "", base)
	if err := os.Rename(w.path(fileA), w.path("renamed.txt")); err != nil {
		t.Fatal(err)
	}
	remove(w, fileB)
	w.write(fileNew, windows)
	w.write("empty.txt", "")
	w.write("large.bin", strings.Repeat("large file\n", 2<<20)) // above the threshold at which Git streams a blob
	link(w, "renamed.txt", "link")

	got := w.commitSeen(w.changes(), nil)

	if got.Outcome != Committed || got.Files != 7 || len(got.Unsettled) != 0 {
		t.Errorf("result = %+v, want seven files and none left to settle", got)
	}
	w.wantCommitted("D "+fileA, "D "+fileB, "A renamed.txt", "A "+fileNew, "A empty.txt", "A large.bin", "A link")
	if c := w.content(fileNew); c != windows {
		t.Errorf("the commit holds %q, want the bytes of the file", c)
	}
	if left := w.changes(); len(left) != 0 {
		t.Errorf("a scan after the commit finds %+v", left)
	}
}

func TestADatabaseThatComesIntoUseBetweenTheLookAndTheAddIsNotCommitted(t *testing.T) {
	database := "SQLite format 3\x00" + strings.Repeat("\x01", 84)
	for name, beside := range map[string]string{"a write-ahead log": "app.db-wal", "a journal": "app.db-journal"} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "", base)
			w.write("app.db", database)
			w.write(fileNew, "done\n")

			// The database file is as it was: only what is beside it says that the application has begun to write.
			got := w.commitSeen(w.changes(), func() { w.write(beside, "begun") })

			if got.Outcome != Committed || got.Files != 1 {
				t.Errorf("result = %+v, want only the other file committed", got)
			}
			w.wantUnsettled(got)
			if !slices.Equal(got.LeftForDatabase, []string{"app.db"}) {
				t.Errorf("left for a database = %q, want app.db", got.LeftForDatabase)
			}
			w.wantCommitted("A " + fileNew)
			w.wantNothingStaged()
		})
	}
}

func TestADatabaseThatIsNotInUseIsCommitted(t *testing.T) {
	w := newWorld(t, "", base)
	w.write("app.db", "SQLite format 3\x00"+strings.Repeat("\x01", 84))
	w.write("app.db-journal", "")

	got := w.commitSeen(w.changes(), nil)

	if got.Outcome != Committed || got.Files != 1 || len(got.Unsettled) != 0 {
		t.Errorf("result = %+v, want the database committed and its journal left out", got)
	}
	w.wantCommitted("A app.db")
}

func TestANewFileThatIsGoneBeforeItIsStagedIsNotInTheCommitAndTheRestIs(t *testing.T) {
	w := newWorld(t, "", base)
	w.write(fileNew, "short lived\n")
	w.write(fileA, "changed\n")
	listed := w.changes()
	calls := 0

	got := w.commitSeen(listed, func() {
		calls++
		remove(w, fileNew)
	})

	if got.Outcome != Committed || got.Files != 1 || calls != 1 {
		t.Errorf("result = %+v after %d tries, want the other file committed by the first", got, calls)
	}
	w.wantUnsettled(got)
	w.wantCommitted("M " + fileA)
	w.wantNothingStaged()
}

// A directory that takes the name of a file is what Git does not stage as one, so each of them makes a try fail.
func TestTheFilesAreNotStagedForEverWhileTheyKeepTurningIntoDirectories(t *testing.T) {
	w := newWorld(t, "", base)
	names := []string{"n1", "n2", "n3", "n4", "n5"}
	for _, name := range names {
		w.write(name, "x\n")
	}
	calls := 0
	w.committer.beforeAdd = func() {
		remove(w, names[calls])
		w.write(names[calls]+"/x", "x\n")
		calls++
	}
	before := w.head()

	_, err := w.committer.Commit(context.Background(), w.changes())

	var failure *Error
	if !errors.As(err, &failure) || failure.Reason != ReasonCommitFailed {
		t.Fatalf("error = %v, want a CommitFailed", err)
	}
	if calls != stageAttempts || w.head() != before {
		t.Errorf("the files were staged %d times, want %d and no commit", calls, stageAttempts)
	}
	w.wantNothingStaged()
}

// outside makes a directory beside the claim with a file of the name, as a link of an application can point to.
func outside(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("not of the volume\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestADirectoryThatBecameALinkIsCommittedAsItsFilesRemovedAndTheLink(t *testing.T) {
	for name, target := range map[string]func(w *world) string{
		"to a directory outside the volume": func(w *world) string { return outside(w.t, "c.txt") },
		"to a directory of the volume":      func(w *world) string { w.write("other/c.txt", "c, other\n"); return "other" },
		"to nothing":                        func(*world) string { return "missing" },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "", base)
			to := target(w)
			w.removeAll(dirName)
			link(w, to, dirName)

			got := w.commit()

			if got.Outcome != Committed || len(got.Unsettled) != 0 {
				t.Errorf("result = %+v, want it committed", got)
			}
			for _, want := range []string{"A " + dirName, "D " + dirFile} {
				if !slices.Contains(w.committed(), want) {
					t.Errorf("the commit changed %q, want %q in it", w.committed(), want)
				}
			}
			if c := w.content(dirName); c != to {
				t.Errorf("the link is committed as %q, want its target and nothing behind it", c)
			}
			if left := w.changes(); len(left) != 0 {
				t.Errorf("a scan after the commit finds %+v", left)
			}
		})
	}
}

func TestADirectoryThatBecomesALinkBetweenTheLookAndTheAddDoesNotFailTheCommit(t *testing.T) {
	w := newWorld(t, "", base)
	w.write(dirFile, "changed\n")
	w.write(fileNew, "new\n")
	to := outside(t, "c.txt")
	calls := 0

	got := w.commitSeen(w.changes(), func() {
		if calls++; calls == 1 {
			w.removeAll(dirName)
			link(w, to, dirName)
		}
	})

	if got.Outcome != Committed || got.Files != 1 {
		t.Errorf("result = %+v, want the other file committed", got)
	}
	w.wantUnsettled(got, dirFile)
	w.wantCommitted("A " + fileNew)
}

func TestAStopIsHeardWhileTheFilesAreRead(t *testing.T) {
	w := newWorld(t, "", base)
	w.write(fileNew, "new\n")
	listed := w.changes()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := w.committer.Commit(ctx, listed)

	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want the stop", err)
	}
	if n := w.fenced.Load(); n != 0 {
		t.Errorf("the writer lock was checked %d times, want the commit given up while the files are read", n)
	}
}

func TestTheTimeToReadTheFilesIsBounded(t *testing.T) {
	w := newWorld(t, "", base)
	w.write(fileNew, "new\n")
	w.committer.readTimeout = time.Nanosecond

	_, err := w.committer.Commit(context.Background(), w.changes())

	var failure *Error
	if !errors.As(err, &failure) || failure.Reason != ReasonCommitFailed || !strings.Contains(failure.Message, "cannot be read within 1ns") {
		t.Errorf("error = %v, want a CommitFailed that says how long the reading may take", err)
	}
	if n := w.fenced.Load(); n != 0 {
		t.Errorf("the writer lock was checked %d times after the files could not be read", n)
	}
}

func TestTheReadingOfTheFilesIsPromisedToWhatWatchesTheAgent(t *testing.T) {
	var begun, ended atomic.Int32
	w := newWorld(t, "", base, func(o *Options) {
		o.Git.Running = func(time.Duration) func() {
			begun.Add(1)
			return func() { ended.Add(1) }
		}
	})
	var atTheFence [2]int32
	w.fence = func(context.Context) error {
		atTheFence = [2]int32{begun.Load(), ended.Load()}
		return nil
	}
	w.write(fileNew, "new\n")

	w.commit()

	// No command of Git has run when the lock is checked: what was promised and kept is the reading.
	if atTheFence != [2]int32{1, 1} {
		t.Errorf("at the check of the lock %v promises were made and kept, want 1 and 1", atTheFence)
	}
}

func TestTheStagingHasTheTimeThatAllOfItsBytesTake(t *testing.T) {
	var promised []time.Duration
	w := newWorld(t, "", base, func(o *Options) {
		o.Git.Timeout = 10 * time.Second
		o.Git.Running = func(bound time.Duration) func() { promised = append(promised, bound); return nil }
	})
	w.write("four.bin", strings.Repeat("x", 4<<20))
	w.write("two.bin", strings.Repeat("x", 2<<20))

	w.commit()

	// Each file is read by itself in the time of its own bytes, at 2 MiB a second, and Git then reads both.
	if !slices.Contains(promised, 12*time.Second) || !slices.Contains(promised, 11*time.Second) || !slices.Contains(promised, 13*time.Second) {
		t.Errorf("the times are %v, want 12 and 11 seconds for the files, and 13 for the staging of both", promised)
	}
}

func TestWhatIsHeldAgainstTheContentOfTheFilesIsReadAsItComesAndNotAsAWhole(t *testing.T) {
	// A limit on the output of a command that is above the names of the files, which keepOnly holds, and far below the names
	// and the ids of their content, which are what the check reads.
	w := newWorld(t, "", base, func(o *Options) { o.Git.MaxOutput = 4 << 10 })
	for i := range 100 {
		w.write(fmt.Sprintf("many/%03d.txt", i), "x\n")
	}

	got := w.commit()

	if got.Outcome != Committed || got.Files != 100 {
		t.Errorf("result = %+v, want 100 files committed", got)
	}
}

func TestARepositoryThatTookTheNameOfAFileAfterTheScanIsNotCommitted(t *testing.T) {
	w := newWorld(t, "", base)
	w.write(fileA, "changed\n")
	before := w.head()

	got := w.commitSeen(w.changes(), func() {
		w.removeAll(fileA)
		w.write(fileA+"/x", "x\n")
		w.f.Plain(w.path(fileA), "init", "-q")
		w.f.Plain(w.path(fileA), "add", "-A")
		w.f.Plain(w.path(fileA), "commit", "-q", "-m", "nested")
	})

	if got.Outcome != NothingToCommit || w.head() != before {
		t.Errorf("result = %+v, want nothing committed", got)
	}
}

func TestAFileThatTheAgentCannotReadIsLeftOutAndTheRestIsCommitted(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its mode says")
	}
	// The file is unreadable when the scan finds it, as one that another user wrote for itself alone, or its directory is
	// closed to the agent after that.
	for name, lock := range map[string]string{"the file": "dir/locked.txt", "its directory": dirName} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "", base)
			w.write("dir/locked.txt", "not for the agent\n")
			w.write(fileNew, "new\n")
			closeIt := func() {
				if err := os.Chmod(w.path(lock), 0); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { _ = os.Chmod(w.path(lock), 0o755) })
			if lock != dirName {
				closeIt()
			}
			listed := w.changes()
			if lock == dirName {
				closeIt()
			}

			got := w.commitSeen(listed, nil)

			if got.Outcome != Committed || got.Files != 1 || len(got.Unsettled) != 0 {
				t.Errorf("result = %+v, want the other file committed", got)
			}
			if !slices.Equal(got.Unreadable, []string{"dir/locked.txt"}) {
				t.Errorf("unreadable = %q, want dir/locked.txt", got.Unreadable)
			}
			w.wantCommitted("A " + fileNew)
			w.wantNothingStaged()
		})
	}
}

// Git passes over a file whose name it refuses without failing, as over a link called .gitmodules, which the scan cannot tell from
// the name alone. It is named, and does not hold up the others.
func TestAFileThatGitTakesNoFileOfTheNameOfIsNamedAndTheRestIsCommitted(t *testing.T) {
	const refused = "sub/.gitmodules"
	for _, others := range []int{0, 1} {
		w := newWorld(t, "", base)
		w.write("sub/x.txt", "x\n")
		w.commit()
		if err := os.Symlink(fileA, w.path(refused)); err != nil {
			t.Fatal(err)
		}
		outcome := NothingToCommit
		if others > 0 {
			w.write(fileNew, "new\n")
			outcome = Committed
		}

		got := w.commit()

		if got.Outcome != outcome || got.Files != others || !slices.Equal(got.Left, []string{refused}) {
			t.Errorf("with %d other files the result = %+v, want %s and %s left", others, got, outcome, refused)
		}
		w.wantNothingStaged()
	}
}

// A file of the branch that becomes a link of such a name stays as it was in the branch, which is no commit and is said.
func TestAFileThatBecameALinkThatGitRefusesIsNamed(t *testing.T) {
	const refused = "sub/.gitmodules"
	w := newWorld(t, "", map[string]string{fileA: "a\n", refused: "a file\n"})
	if err := os.Remove(w.path(refused)); err != nil {
		t.Fatal(err)
	}
	link(w, "../"+fileA, refused)
	w.write(fileNew, "new\n")

	got := w.commit()

	if got.Outcome != Committed || got.Files != 1 || !slices.Equal(got.Left, []string{refused}) {
		t.Errorf("result = %+v, want the other file committed and %s left", got, refused)
	}
	w.wantCommitted("A " + fileNew)
	w.wantNothingStaged()
}

// Git holds no pipe and no socket, and fails for all the files when it is given the name of one. The file of the branch is not there
// any more.
func TestAPipeInThePlaceOfAFileOfTheBranchIsTheRemovalOfTheFile(t *testing.T) {
	w := newWorld(t, "", base)
	if err := os.Remove(w.path(fileA)); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(w.path(fileA), 0o644); err != nil {
		t.Skipf("no named pipe here: %v", err)
	}
	w.write(fileNew, "new\n")

	if got := w.commit(); got.Outcome != Committed || got.Files != 2 || len(got.Left) != 0 {
		t.Errorf("result = %+v, want the new file and the removal committed", got)
	}
	w.wantCommitted("A "+fileNew, "D "+fileA)
	w.wantNothingStaged()
}

func TestAReadThatFailsIsJudgedByWhatIsThereNow(t *testing.T) {
	w := newWorld(t, "", base)
	w.write(dirFile, "changed\n")
	change := w.changes()[0]
	escapes := &fs.PathError{Op: "openat", Path: dirFile, Err: errors.New("path escapes from parent")}

	if got := w.committer.unread(change, syscall.EIO); !errors.Is(got, syscall.EIO) {
		t.Errorf("a volume that fails is %v, want the failure", got)
	}
	if got := w.committer.unread(change, &fs.PathError{Op: "openat", Path: dirFile, Err: syscall.EACCES}); !errors.Is(got, errUnreadable) {
		t.Errorf("a file that may not be read is %v, want unreadable", got)
	}
	// The directory became a link that leads out of the volume while the file was read.
	w.removeAll(dirName)
	link(w, outside(t, "c.txt"), dirName)
	if got := w.committer.unread(change, escapes); !errors.Is(got, errChanged) {
		t.Errorf("a path that leads out of the volume now is %v, want changed", got)
	}
}

func TestAFileThatTookTheNameOfADirectoryAndIsWrittenAgainDoesNotFailTheCommit(t *testing.T) {
	// Taking the file out of the index takes the removal of the directory's file out with it.
	w := newWorld(t, "", base)
	w.removeAll(dirName)
	w.write(dirName, "a file now\n")
	w.write(fileNew, "new\n")

	got := w.commitSeen(w.changes(), func() { w.write(dirName, "and written again\n") })

	if got.Outcome != Committed || got.Files != 1 {
		t.Errorf("result = %+v, want the other file committed", got)
	}
	w.wantUnsettled(got, dirName)
	if !slices.Equal(got.Left, []string{dirFile}) {
		t.Errorf("left = %q, want the removal that could not be committed without the file", got.Left)
	}
	w.wantCommitted("A " + fileNew)
	w.wantNothingStaged()
	// Both are committed once the file is done.
	if next := w.commit(); next.Outcome != Committed || next.Files != 2 {
		t.Errorf("the next commit = %+v, want the file and the removal", next)
	}
	w.wantCommitted("A "+dirName, "D "+dirFile)
}

// TestAPipeThatTookThePlaceOfAFileDoesNotHoldTheCommit holds that the application cannot stop the commits by putting a named
// pipe where a file was seen: the commit looks at the file again before it reads it and takes a pipe for a change that has
// not settled, and it opens a file without waiting for a writer.
func TestAPipeThatTookThePlaceOfAFileDoesNotHoldTheCommit(t *testing.T) {
	w := newWorld(t, "", base)
	w.write(fileA, "a, changed\n")
	listed := w.changes()
	if err := os.Remove(w.path(fileA)); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(w.path(fileA), 0o644); err != nil {
		t.Skipf("no named pipe here: %v", err)
	}

	type outcome struct {
		result Result
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		got, err := w.committer.Commit(context.Background(), listed)
		done <- outcome{got, err}
	}()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("the commit failed: %v", got.err)
		}
		if got.result.Outcome == Committed {
			t.Errorf("the commit = %+v, want the pipe left until it settles", got.result)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the commit waits on the pipe")
	}
}
