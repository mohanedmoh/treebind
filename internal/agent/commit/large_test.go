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
	"os"
	"slices"
	"strings"
	"testing"
)

const (
	// limit is the size above which a test leaves a file out: 1 KiB, so that the files of the tests stay small.
	limit   = 1 << 10
	bigFile = "big.bin"
	atLimit = "exact.bin"
)

// limited is the change of the options that leaves out a file larger than n bytes.
func limited(n int64) func(*Options) { return func(o *Options) { o.MaxFileBytes = n } }

// ofSize is the content of a file of n bytes.
func ofSize(n int) string { return strings.Repeat("x", n) }

func TestAFileLargerThanTheLimitIsLeftOutAndTheOthersAreCommitted(t *testing.T) {
	w := newWorld(t, "", base, limited(limit))
	w.write(bigFile, ofSize(limit+1))
	w.write(atLimit, ofSize(limit))
	w.write(fileB, "small\n")

	got := w.commit()

	if got.Outcome != Committed || got.Files != 2 {
		t.Fatalf("the commit = %+v, want the file of exactly the limit and the small one", got)
	}
	w.wantCommitted("A "+atLimit, "M "+fileB)
	if want := []LargeFile{{Path: bigFile, Size: limit + 1}}; !slices.Equal(got.Large, want) || got.LargeLimit != limit {
		t.Errorf("Large = %+v with the limit %d, want %+v with %d", got.Large, got.LargeLimit, want, limit)
	}
	want := "treebind: sync 2 file(s)\n\nTreebind-Left-Out: \"big.bin\" (larger than 1 KiB)"
	if message := w.message(); message != want {
		t.Errorf("the message is\n%s\nwant\n%s", message, want)
	}
	if staged := w.staged(); len(staged) != 0 {
		t.Errorf("%q is left staged", staged)
	}
	if content, err := os.ReadFile(w.path(bigFile)); err != nil || len(content) != limit+1 {
		t.Errorf("the file that was left out is not as the application wrote it: %v", err)
	}
}

// The check is of the size that the scan saw, and the file is not read: one that the agent may not read is left out for
// its size and not for that.
func TestAFileLargerThanTheLimitIsNotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its mode")
	}
	w := newWorld(t, "", base, limited(limit))
	w.write(bigFile, ofSize(limit+1))
	if err := os.Chmod(w.path(bigFile), 0); err != nil {
		t.Fatal(err)
	}
	found := w.changes()

	got, err := w.committer.Commit(t.Context(), found)

	if err != nil {
		t.Fatal(err)
	}
	if len(got.Large) != 1 || len(got.Unreadable) != 0 {
		t.Errorf("the commit = %+v, want the file large and not unreadable: it was not read", got)
	}
}

func TestATrackedFileThatGrewPastTheLimitKeepsItsLastVersion(t *testing.T) {
	w := newWorld(t, "", base, limited(limit))
	w.write(fileA, ofSize(limit+1))

	got := w.commit()

	if got.Outcome != NothingToCommit || len(got.Large) != 1 || got.Large[0].Path != fileA {
		t.Fatalf("the commit = %+v, want nothing committed and %s left out", got, fileA)
	}
	if now := w.content(fileA); now != "a\n" {
		t.Errorf("HEAD holds %q of %s, want the version that it had", now, fileA)
	}
}

func TestTheRemovalOfAFileThatIsLargeIsCommitted(t *testing.T) {
	w := newWorld(t, "", map[string]string{fileA: ofSize(2 * limit), fileB: "b\n"}, limited(limit))
	w.remove(fileA)

	got := w.commit()

	if got.Outcome != Committed || len(got.Large) != 0 {
		t.Fatalf("the commit = %+v, want the removal committed: a removal holds no content", got)
	}
	w.wantCommitted("D " + fileA)
}

// What is committed is what the scan saw: a file that was small then and is large now is not what it was judged settled
// as, and the next scan sees it large.
func TestAFileThatGrowsAfterTheScanIsNotCommittedAndIsLeftOutByTheNextScan(t *testing.T) {
	w := newWorld(t, "", base, limited(limit))
	w.write(fileNew, ofSize(100))
	seen := w.changes()
	w.write(fileNew, ofSize(limit+500))

	got := w.commitSeen(seen, nil)

	if got.Outcome != NothingToCommit || len(got.Large) != 0 {
		t.Fatalf("the commit = %+v, want nothing committed and no word of size yet", got)
	}
	w.wantUnsettled(got, fileNew)
	w.wantNothingStaged()
	if again := w.commit(); again.Outcome != NothingToCommit || len(again.Large) != 1 {
		t.Errorf("the next commit = %+v, want the file left out for its size", again)
	}
}

func TestNoLimitCommitsAFileOfAnySize(t *testing.T) {
	w := newWorld(t, "", base, limited(0))
	w.write(bigFile, ofSize(10*limit))

	got := w.commit()

	if got.Outcome != Committed || len(got.Large) != 0 {
		t.Fatalf("the commit = %+v, want the file committed", got)
	}
	w.wantCommitted("A " + bigFile)
}

func TestAFileLargerThanTheLimitThatIsTheOnlyChangeMakesNoCommit(t *testing.T) {
	w := newWorld(t, "", base, limited(limit))
	before := w.head()
	w.write(bigFile, ofSize(limit+1))

	got := w.commit()

	if got.Outcome != NothingToCommit || w.head() != before || len(got.Large) != 1 {
		t.Errorf("the commit = %+v and HEAD moved from %s to %s, want nothing committed", got, before, w.head())
	}
}

func TestAFileThatShrinksBelowTheLimitIsCommittedByTheNextCommit(t *testing.T) {
	w := newWorld(t, "", base, limited(limit))
	w.write(bigFile, ofSize(limit+1))
	if got := w.commit(); len(got.Large) != 1 {
		t.Fatalf("the first commit = %+v, want the file left out", got)
	}
	w.write(bigFile, ofSize(limit))

	got := w.commit()

	if got.Outcome != Committed || len(got.Large) != 0 {
		t.Fatalf("the second commit = %+v, want the file committed", got)
	}
	w.wantCommitted("A " + bigFile)
}

// A file that is large is not scanned for secrets: it is not read at all, so the finding that it would have is not made, and
// it is counted once, for its size.
func TestAFileThatIsLargeAndHoldsASecretIsCountedForItsSizeOnly(t *testing.T) {
	w := newWorld(t, "", base, limited(limit), scanning(t))
	token := fakeToken(20)
	w.write(bigFile, ofSize(limit)+token+"\n")

	got := w.commit()

	if got.Outcome != NothingToCommit || len(got.Large) != 1 || len(got.Secrets) != 0 {
		t.Errorf("the commit = %+v, want the file left out for its size and no secret named", got)
	}
}

func TestLargeFilesAreInOrderAndTheMessageNamesEach(t *testing.T) {
	w := newWorld(t, "", base, limited(limit))
	w.write("z.bin", ofSize(limit+1))
	w.write("m.bin", ofSize(limit+2))
	w.write(fileB, "small\n")

	got := w.commit()

	if got.Outcome != Committed || len(got.Large) != 2 || got.Large[0].Path != "m.bin" || got.Large[1].Path != "z.bin" {
		t.Fatalf("the commit = %+v, want m.bin and z.bin left out, in that order", got)
	}
	want := "treebind: sync 1 file(s)\n\nTreebind-Left-Out: \"m.bin\" (larger than 1 KiB)\nTreebind-Left-Out: \"z.bin\" (larger than 1 KiB)"
	if message := w.message(); message != want {
		t.Errorf("the message is\n%s\nwant\n%s", message, want)
	}
}

// The room for a commit is asked before the files are looked at, and a file that is left out for its size is no file to write:
// it is not counted, and not read for its content id when the count is looked up.
func TestTheRoomForACommitDoesNotCountAFileThatIsLeftOutForItsSize(t *testing.T) {
	more, files := int64(1<<30), int64(1)
	w := newWorld(t, "", base, limited(limit), withFiles(&more, &files))
	w.write(bigFile, ofSize(limit+1))
	w.write(fileNew, "small\n")

	got := w.commit()

	if got.Outcome != Committed || got.Files != 1 || len(got.Large) != 1 {
		t.Errorf("the commit = %+v, want the small file committed in room for one file, and the large one left out", got)
	}

	// The content of the next file is one that Git has, which is asked when there is no room for it as a new one.
	files = 0
	w.write("copy.txt", "small\n")
	if got := w.commit(); got.Outcome != Committed || got.Files != 1 || len(got.Large) != 1 {
		t.Errorf("the commit = %+v, want the copy committed with room for no new file, and the large one left out", got)
	}
}

// A file that the scan saw small and that is written large between the read and the staging is not committed: Git stages the
// large content, and the commit holds it against the small content that was read.
func TestAFileThatGrowsPastTheLimitBetweenTheReadAndTheStagingIsNotCommitted(t *testing.T) {
	w := newWorld(t, "", base, limited(limit))
	w.write(fileNew, ofSize(100))
	w.write(fileB, "small change\n")
	seen := w.changes()

	got := w.commitSeen(seen, func() { w.write(fileNew, ofSize(limit+500)) })

	if slices.Contains(w.committed(), "A "+fileNew) {
		t.Fatalf("the file that grew is in the commit: %v", w.committed())
	}
	w.wantUnsettled(got, fileNew)
	w.wantNothingStaged()
}

// A link to a large file is a link, committed with the name of its target and not its content: the size that counts is the
// link's.
func TestALinkToALargeFileIsCommittedAsALink(t *testing.T) {
	w := newWorld(t, "", base, limited(limit))
	w.write(bigFile, ofSize(limit+1))
	if err := os.Symlink(bigFile, w.path("link")); err != nil {
		t.Fatal(err)
	}

	got := w.commit()

	if len(got.Large) != 1 || got.Large[0].Path != bigFile {
		t.Fatalf("Large = %+v, want only %s", got.Large, bigFile)
	}
	w.wantCommitted("A link")
}

// The limit as the agent gives it, in whole MiB: exactly 1 MiB is committed, and one byte more is left out.
func TestTheLimitOfAMiBIsExactlyAMiB(t *testing.T) {
	w := newWorld(t, "", base, limited(1<<20))
	w.write(atLimit, ofSize(1<<20))
	w.write("over.bin", ofSize(1<<20+1))

	got := w.commit()

	if want := []LargeFile{{Path: "over.bin", Size: 1<<20 + 1}}; !slices.Equal(got.Large, want) {
		t.Fatalf("Large = %+v, want %+v", got.Large, want)
	}
	w.wantCommitted("A " + atLimit)
}

// What a rename or a rotation of a file above the limit comes to, which the documentation says: the removal of the old name
// is committed and the new name is left out, so the repository holds the file under neither. The volume still has it.
func TestARenameOfATrackedFileAboveTheLimitCommitsTheRemovalAndLeavesTheNewNameOut(t *testing.T) {
	w := newWorld(t, "", map[string]string{"old.bin": ofSize(4 * limit), fileB: "b\n"}, limited(limit))
	if err := os.Rename(w.path("old.bin"), w.path("new.bin")); err != nil {
		t.Fatal(err)
	}

	got := w.commit()

	if got.Outcome != Committed || len(got.Large) != 1 || got.Large[0].Path != "new.bin" {
		t.Fatalf("the commit = %+v, want the removal committed and new.bin left out", got)
	}
	w.wantCommitted("D old.bin")
	if _, err := os.Stat(w.path("new.bin")); err != nil {
		t.Errorf("the file is not on the volume: %v", err)
	}
}
