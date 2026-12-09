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

package checkout

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/layout"
)

// withRoom is a Probe of a volume that has the reserve and the bytes more, whichever it says when it is asked.
func withRoom(more *int64) diskspace.Probe {
	return func(string) (diskspace.Free, error) {
		return diskspace.Free{Bytes: diskspace.Reserve + *more, Uncompressed: true}, nil
	}
}

func TestTheFirstCheckoutWaitsForRoom(t *testing.T) {
	for name, short := range map[string]struct {
		room    int64
		message string
		nothing bool
	}{
		"for the fetch": {-1, "was not fetched", true},
		"for the files": {512 << 10, "were not written", false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.publish(branchMain, map[string]string{"big.bin": strings.Repeat("x", 1<<20)})
			l := f.layout(subPath)
			more := short.room
			o := f.options(l, branchMain)
			o.Free = withRoom(&more)

			_, err := Open(context.Background(), o)

			got := errorOf(t, err, ReasonInsufficientSpace)
			if !strings.Contains(got.Message, short.message) {
				t.Errorf("message = %q", got.Message)
			}
			// What was fetched for the files is taken back, and the message does not say that it was never written.
			if said := strings.Contains(got.Message, "Nothing was written"); said != short.nothing {
				t.Errorf("message = %q, says that nothing was written: %t", got.Message, said)
			}
			if !short.nothing && !strings.Contains(got.Message, "No file of the synced directory was written") {
				t.Errorf("message = %q", got.Message)
			}
			if exists(filepath.Join(l.WorkTree, "big.bin")) {
				t.Error("a file was written")
			}
			// Only a try that asked the repository for its objects makes the next one wait longer.
			if got.Fetched == short.nothing {
				t.Errorf("fetched = %t for a refusal %s", got.Fetched, name)
			}

			more = 2 << 20
			made, err := Open(context.Background(), o)
			if err != nil || made.Outcome != Cloned || !exists(filepath.Join(l.WorkTree, "big.bin")) {
				t.Fatalf("with room again: %+v, %v", made, err)
			}
		})
	}
}

func TestACheckoutWithNothingNewReopensWithoutTheRoom(t *testing.T) {
	for _, path := range []string{"", "dir"} {
		t.Run("path "+path, func(t *testing.T) {
			f := newFixture(t)
			f.publish(branchMain, map[string]string{"dir/a": "a\n"})
			o := f.options(f.layout(subPath), branchMain)
			o.Path = path
			if _, err := Open(context.Background(), o); err != nil {
				t.Fatal(err)
			}
			more := int64(-1)
			o.Free = withRoom(&more)

			// The commits of the checkout that are not pushed must not wait for room that no step of theirs needs.
			if made, err := Open(context.Background(), o); err != nil || made.Outcome != Reopened {
				t.Fatalf("nothing new: %+v, %v", made, err)
			}

			// Nor must a start with something new, on a claim without the room to fetch it: the pull that follows says so, and the
			// pushes and the repack go on. The checkout was not compared with the repository, which the result says.
			f.publish(branchMain, map[string]string{"dir/b": "b\n"})
			if made, err := Open(context.Background(), o); err != nil || made.Outcome != Reopened || !made.Uncompared {
				t.Fatalf("something new: %+v, %v", made, err)
			}
			more = 2 << 20
			if made, err := Open(context.Background(), o); err != nil || made.Uncompared {
				t.Errorf("with room again: %+v, %v", made, err)
			}
		})
	}
}

// fullForFetch is a git whose every fetch is refused as by a full volume.
func fullForFetch(t *testing.T, f *fixture) string {
	t.Helper()
	stand := filepath.Join(tempDir(t), "git")
	script := `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = fetch ]; then
    echo 'fatal: cannot create file: No space left on device' >&2
    exit 128
  fi
done
exec '` + f.git + `' "$@"
`
	if err := os.WriteFile(stand, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return stand
}

func TestAFetchThatAFullVolumeRefusesIsNotAFailureOfTheRepository(t *testing.T) {
	f := newFixture(t)
	f.publish(branchMain, map[string]string{"a": "a\n"})
	o := f.options(f.layout(subPath), branchMain)
	o.Git.Git = fullForFetch(t, f)

	_, err := Open(context.Background(), o)

	got := errorOf(t, err, ReasonInsufficientSpace)
	if !strings.Contains(got.Message, "No space left on device") || !errors.Is(err, syscall.ENOSPC) || !got.Fetched {
		t.Errorf("error = %v", err)
	}
	// What the fetch wrote before the volume refused it is taken back, as the next try fetches again.
	if left, err := os.ReadDir(o.Layout.GitDir); err != nil || len(left) != 0 {
		t.Errorf("the Git directory holds %d entries, %v", len(left), err)
	}
}

func TestACheckoutReopensWhenAFullVolumeRefusesItsFetch(t *testing.T) {
	f := newFixture(t)
	f.publish(branchMain, map[string]string{"a": "a\n"})
	o := f.options(f.layout(subPath), branchMain)
	if _, err := Open(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	f.publish(branchMain, map[string]string{"b": "b\n"})
	o.Git.Git = fullForFetch(t, f)

	made, err := Open(context.Background(), o)

	if err != nil || made.Outcome != Reopened || !made.Uncompared {
		t.Errorf("reopen = %+v, %v", made, err)
	}
}

// fullFor is a git whose every run of the subcommand is refused as by a full volume.
func fullFor(t *testing.T, f *fixture, subcommand string) string {
	t.Helper()
	stand := filepath.Join(tempDir(t), "git")
	script := `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = '` + subcommand + `' ]; then
    echo 'fatal: unable to write new index file: No space left on device' >&2
    exit 128
  fi
done
exec '` + f.git + `' "$@"
`
	if err := os.WriteFile(stand, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return stand
}

// A first checkout that fetched and finds no room for what comes after the fetch leaves nothing that the next try keeps, which then
// fetches again: it waits longer, as one that has no room for the files does, and gives the room of the fetch back at once. One
// that wrote its marker is resumed with what it fetched.
func TestAFirstCheckoutThatFetchedAndFindsNoRoomAfterItSaysSo(t *testing.T) {
	for name, tc := range map[string]struct {
		subcommand string
		adopt      bool
		fetched    bool
	}{
		"for the index of an adoption":  {"read-tree", true, true},
		"for the branch of an adoption": {"update-ref", true, true},
		"for the files, after the mark": {"checkout", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.publish(branchMain, tracked)
			l := f.layout(subPath)
			if tc.adopt {
				for name, content := range tracked {
					write(t, l, name, content)
				}
			}
			o := f.options(l, branchMain)
			o.Git.Git = fullFor(t, f, tc.subcommand)

			_, err := Open(context.Background(), o)

			got := errorOf(t, err, ReasonInsufficientSpace)
			if got.Fetched != tc.fetched {
				t.Errorf("fetched = %t, want %t: %v", got.Fetched, tc.fetched, err)
			}
			if objects, _ := os.ReadDir(filepath.Join(l.GitDir, "objects")); tc.fetched && len(objects) > 0 {
				t.Errorf("what was fetched is kept: %d entries", len(objects))
			}
			o.Git.Git = f.git
			if made, err := Open(context.Background(), o); err != nil || made.Commit == "" {
				t.Fatalf("with room again: %+v, %v", made, err)
			}
		})
	}
}

// A listing that fails counts nothing, and says so, so that the step can tell that only the reserve was asked for.
func TestWritesSaysWhatItCouldNotCount(t *testing.T) {
	f := newFixture(t)
	tip := f.publish(branchMain, map[string]string{"a": "a\n"})
	l := f.layout(subPath)
	if _, err := Open(context.Background(), f.options(l, branchMain)); err != nil {
		t.Fatal(err)
	}
	runner, err := git.New(RunnerOptions(l, f.options(l, branchMain).Git))
	if err != nil {
		t.Fatal(err)
	}

	need, uncounted := Writes(context.Background(), runner, l, tip, strings.Repeat("0", 40))

	if need != (diskspace.Need{}) || !strings.Contains(uncounted, "could not be counted") {
		t.Errorf("Writes = %+v, %q", need, uncounted)
	}
	if _, uncounted = Writes(context.Background(), runner, l, "", tip); uncounted != "" {
		t.Errorf("a listing that worked says %q", uncounted)
	}
}

// A file that is behind a link out of the claim is not a file of the claim, so removing it gives nothing back, whatever the
// directory that the link leads to holds.
func TestWhatAFileBehindALinkToADirectoryOutsideTheClaimWouldGiveBackIsNotCounted(t *testing.T) {
	l, err := layout.New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	away := t.TempDir()
	for dir, name := range map[string]string{l.WorkTree: "here.bin", away: "big.bin"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Repeat("x", 1<<16)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(away, filepath.Join(l.WorkTree, "out")); err != nil {
		t.Fatal(err)
	}

	lstat, done := l.LstatWorkTree()
	defer done()

	if bytes, inode, there := given(lstat, "here.bin"); bytes < 1<<16 || inode != 1 || !there {
		t.Errorf("a file of the claim gives back %d bytes and %d inode, there = %t", bytes, inode, there)
	}
	if bytes, inode, there := given(lstat, "out/big.bin"); bytes != 0 || inode != 0 || there {
		t.Errorf("a file behind a link out of the claim gives back %d bytes and %d inode, there = %t, want nothing", bytes, inode, there)
	}
}
