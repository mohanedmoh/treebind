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
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
)

func TestCommitWaitsForTheRoomForTheSettledFiles(t *testing.T) {
	more := int64(-1)
	w := newWorld(t, "grafana", base, func(o *Options) {
		o.Free = func(string) (diskspace.Free, error) { return diskspace.Free{Bytes: diskspace.Reserve + more}, nil }
	})
	w.write("big.bin", strings.Repeat("x", 1<<20))
	before := w.git("rev-parse", "HEAD")

	// Less than the reserve, and then the reserve with less than the file.
	for _, room := range []int64{-1, 512 << 10} {
		more = room
		_, err := w.committer.Commit(context.Background(), w.changes())

		failure, ok := errors.AsType[*Error](err)
		if !ok || failure.Reason != ReasonInsufficientSpace || !strings.Contains(failure.Message, "nothing was committed") {
			t.Fatalf("with %d bytes more than the reserve: %v", room, err)
		}
		if w.git("rev-parse", "HEAD") != before || w.fenced.Load() != 0 {
			t.Error("something was written")
		}
		if _, err := os.Stat(w.path("big.bin")); err != nil {
			t.Errorf("the file of the application: %v", err)
		}
	}

	more = 2 << 20
	if got := w.commit(); got.Outcome != Committed || got.Files != 1 {
		t.Errorf("with room again: %+v", got)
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

// bigContent is 1 MiB that no other file of a test has, so that Git has an object for it only when a test commits it.
func bigContent(tag string) string { return strings.Repeat(tag+"|", (1<<20)/(len(tag)+1)) }

func worldWithRoom(t *testing.T, more *int64, files map[string]string) *world {
	t.Helper()
	return newWorld(t, "grafana", files, func(o *Options) {
		o.Free = func(string) (diskspace.Free, error) { return diskspace.Free{Bytes: diskspace.Reserve + *more}, nil }
	})
}

// Git has the content of a file that was renamed, or whose mode changed, and writes a tree and an index entry for it and no more.
func TestACommitOfContentThatGitHasAlreadyNeedsNoRoomForTheContent(t *testing.T) {
	more := int64(64 << 10)
	files := map[string]string{fileA: "a\n", "big.bin": bigContent("tracked")}
	w := worldWithRoom(t, &more, files)

	if err := os.Rename(w.path("big.bin"), w.path("renamed.bin")); err != nil {
		t.Fatal(err)
	}
	got := w.commit()
	if got.Outcome != Committed || got.Files != 2 {
		t.Fatalf("a rename of a file of 1 MiB with room for 64 KiB: %+v", got)
	}

	if err := os.Chmod(w.path("renamed.bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got = w.commit(); got.Outcome != Committed || got.Files != 1 {
		t.Errorf("a change of the mode of a file of 1 MiB with room for 64 KiB: %+v", got)
	}
}

func TestACommitOfAFileGitDoesNotHaveYetIsStillCountedByItsSize(t *testing.T) {
	more := int64(64 << 10)
	w := worldWithRoom(t, &more, base)
	w.write("copy.bin", bigContent("new"))

	_, err := w.committer.Commit(context.Background(), w.changes())

	if failure, ok := errors.AsType[*Error](err); !ok || failure.Reason != ReasonInsufficientSpace {
		t.Errorf("a new file of 1 MiB with room for 64 KiB: %v", err)
	}
}

// The files that settled are all given again by the scans, so those that do not fit are committed by a later one.
func TestOneFileThatDoesNotFitDoesNotHoldBackTheOnesThatDo(t *testing.T) {
	more := int64(512 << 10)
	w := worldWithRoom(t, &more, base)
	w.write("big.bin", bigContent("big"))
	w.write("small-one.txt", "one\n")
	w.write("small-two.txt", "two\n")

	got := w.commit()

	if got.Outcome != Committed || got.Files != 2 || !strings.Contains(got.Warning, "1 file was left for a later commit") {
		t.Fatalf("commit = %+v, want the two small files and a word of the large one", got)
	}
	if want := []string{"A small-one.txt", "A small-two.txt"}; !slices.Equal(w.committed(), want) {
		t.Errorf("committed %v, want %v", w.committed(), want)
	}
	if _, err := os.Stat(w.path("big.bin")); err != nil {
		t.Errorf("the large file of the application: %v", err)
	}
	if left := w.changes(); len(left) != 1 || left[0].Path != "big.bin" {
		t.Errorf("the scan finds %v, want the large file only", left)
	}

	more = 2 << 20
	if got = w.commit(); got.Outcome != Committed || got.Files != 1 || got.Warning != "" {
		t.Errorf("with room again: %+v", got)
	}
}

func TestACommitWithRoomForNoneOfItsFilesSaysSoAndWritesNothing(t *testing.T) {
	more := int64(-1)
	w := worldWithRoom(t, &more, base)
	w.write("one.txt", "one\n")
	before := w.git("rev-parse", "HEAD")

	_, err := w.committer.Commit(context.Background(), w.changes())

	if failure, ok := errors.AsType[*Error](err); !ok || failure.Reason != ReasonInsufficientSpace || w.git("rev-parse", "HEAD") != before {
		t.Errorf("a volume below its reserve: %v", err)
	}
}
