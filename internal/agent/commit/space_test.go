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

// A commit is made of all the changes or of none: a part of them can hold the removal of a rename without the new file, and a
// path that stages what was left out below it.
func TestACommitThatDoesNotFitAsAWholeCommitsNothing(t *testing.T) {
	for name, change := range map[string]func(*world){
		"one file is too large": func(w *world) {
			w.write("big.bin", bigContent("big"))
			w.write("small.txt", "one\n")
		},
		"a file that was replaced by one with new content under another name": func(w *world) {
			w.remove(fileA)
			w.write("renamed.bin", bigContent("renamed"))
		},
		"a file that a directory replaced": func(w *world) {
			w.remove(fileA)
			w.write(fileA+"/big.bin", bigContent("below"))
			w.write(fileA+"/small.txt", "one\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			more := int64(512 << 10)
			w := worldWithRoom(t, &more, base)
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

			more = 4 << 20
			if got := w.commit(); got.Outcome != Committed || len(w.changes()) != 0 {
				t.Errorf("with room again: %+v, left %v", got, w.changes())
			}
		})
	}
}

// A commit that is refused is asked for again at every scan, which must not read a large file each time.
func TestACommitThatIsRefusedAgainDoesNotReadTheSameFileAgain(t *testing.T) {
	log := filepath.Join(t.TempDir(), "hashed")
	more := int64(512 << 10)
	w := newWorld(t, "grafana", base, func(o *Options) {
		o.Free = func(string) (diskspace.Free, error) { return diskspace.Free{Bytes: diskspace.Reserve + more}, nil }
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
	more := int64(-1)
	w := worldWithRoom(t, &more, base)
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
