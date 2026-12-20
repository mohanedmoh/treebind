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

package pull

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/gittest"
)

// committer is the author of the commits of a resolution in these tests.
var committer = git.Identity{Name: "bot", Email: "bot@example.org"}

// bigFile is a file that compresses to next to nothing and takes 1 MiB in the directory.
const bigFile = "big.bin"

// volume is a volume that has what the test says free, for the Free of the options.
type volume struct{ free diskspace.Free }

func (v *volume) probe(string) (diskspace.Free, error) { return v.free, nil }

// room gives the volume the reserve and the bytes more.
func (v *volume) room(more int64) {
	v.free = diskspace.Free{Bytes: diskspace.Reserve + more, Files: 1 << 20, CountsFiles: true, Uncompressed: true}
}

// full leaves the volume less than the reserve.
func (v *volume) full() { v.free = diskspace.Free{Bytes: diskspace.Reserve - 1} }

func (w *world) has(commit string) bool {
	_, err := w.f.PlainErr(w.l.WorkTree, []string{"GIT_DIR=" + w.l.GitDir}, "cat-file", "-e", commit)
	return err == nil
}

func (w *world) use(t *testing.T, v *volume, change ...func(*Options)) {
	t.Helper()
	w.puller = puller(t, w.f, w.l, append(change, func(o *Options) { o.Free = v.probe })...)
}

func exists(w *world, name string) bool {
	_, err := os.Lstat(filepath.Join(w.l.WorkTree, filepath.FromSlash(name)))
	return err == nil
}

func TestPullDoesNotFetchWithoutTheRoomAndGoesOnOnceThereIs(t *testing.T) {
	for _, c := range []struct{ name, path string }{{"the whole repository", ""}, {"a directory of the repository", dirPath}} {
		t.Run(c.name, func(t *testing.T) {
			var w *world
			if c.path == "" {
				w = newWorld(t, subPath)
			} else {
				w = newDirectoryWorld(t, subPath).world
			}
			v := &volume{}
			v.full()
			w.use(t, v, func(o *Options) { o.Path = c.path })
			tip := w.f.Publish(branchMain, map[string]string{fileC: contentC, dirPath + "/" + fileC: contentC})
			before := w.head()

			_, err := w.pull(t)

			got := errorOf(t, err, ReasonInsufficientSpace)
			if !strings.Contains(got.Message, "was not fetched") || !strings.Contains(got.Message, "MiB free") ||
				!strings.Contains(got.Message, "Nothing was written") {
				t.Errorf("message = %q", got.Message)
			}
			if w.has(tip) || w.head() != before {
				t.Error("something was fetched or applied")
			}
			// A refusal is not a write that the volume refused: the next pull asks again at its interval.
			if git.VolumeRefused(err) {
				t.Errorf("%v reads as a write that failed", err)
			}

			v.room(1 << 20)
			if result, err := w.pull(t); err != nil || result.Outcome != Advanced {
				t.Fatalf("with room again: %+v, %v", result, err)
			}
		})
	}
}

func TestPullWithNothingNewNeedsNoRoom(t *testing.T) {
	w := newWorld(t, subPath)
	v := &volume{}
	v.full()
	w.use(t, v)

	if result, err := w.pull(t); err != nil || result.Outcome != UpToDate {
		t.Errorf("a pull that writes nothing: %+v, %v", result, err)
	}
}

// The half-written checkout of R-30: the objects of a file that compresses well fit, and the file does not.
func TestPullDoesNotBeginAnUpdateWhoseFilesDoNotFit(t *testing.T) {
	w := newWorld(t, subPath)
	v := &volume{}
	v.room(512 << 10)
	w.use(t, v)
	tip := w.f.Publish(branchMain, map[string]string{bigFile: strings.Repeat("x", 1<<20)})
	before := w.head()
	fenced := false
	w.puller.o.Fence = func(context.Context) error { fenced = true; return nil }

	_, err := w.pull(t)

	got := errorOf(t, err, ReasonInsufficientSpace)
	// The fetch had its room and wrote its objects, so a message that says that nothing was written would be wrong.
	if !strings.Contains(got.Message, "was not applied") || got.Cut || strings.Contains(got.Message, "Nothing was written") ||
		!strings.Contains(got.Message, "The checkout was not changed") {
		t.Errorf("error = %q, cut %t", got.Message, got.Cut)
	}
	if !w.has(tip) {
		t.Error("the fetch, which had the room, did not happen")
	}
	if cut, err := UpdateCutOff(w.l); cut || err != nil {
		t.Errorf("an update is recorded as begun: %t, %v", cut, err)
	}
	if w.head() != before || exists(w, bigFile) || fenced {
		t.Error("something of the update was written")
	}

	v.room(2 << 20)
	if result, err := w.pull(t); err != nil || result.Outcome != Advanced || !exists(w, bigFile) {
		t.Fatalf("with room again: %+v, %v", result, err)
	}
}

func TestPullCountsWhatAReplacedFileGrowsByAndNotItsSize(t *testing.T) {
	w := newWorld(t, subPath)
	w.f.Publish(branchMain, map[string]string{bigFile: strings.Repeat("x", 1<<20)})
	if _, err := w.pull(t); err != nil {
		t.Fatal(err)
	}
	v := &volume{}
	v.room(64 << 10)
	w.use(t, v)
	w.f.Publish(branchMain, map[string]string{bigFile: strings.Repeat("y", 1<<20)})

	if result, err := w.pull(t); err != nil || result.Outcome != Advanced {
		t.Errorf("an update that replaces a file by one of its size: %+v, %v", result, err)
	}
}

// Git writes the files of an update one after the other, in the order of their paths, each in place of the one it replaces. A file
// that grows needs its room before a file that shrinks after it gives any back.
func TestPullCountsTheFilesInTheOrderThatGitWritesThem(t *testing.T) {
	for name, tc := range map[string]struct {
		grows, shrinks string
		applied        bool
	}{
		"a file that grows before one that shrinks": {"a/big", "z/other", false},
		"a file that shrinks before one that grows": {"z/big", "a/other", true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, subPath)
			w.f.Publish(branchMain, map[string]string{tc.grows: strings.Repeat("x", 1<<20), tc.shrinks: strings.Repeat("y", 3<<20)})
			if _, err := w.pull(t); err != nil {
				t.Fatal(err)
			}
			v := &volume{}
			v.room(1 << 20)
			w.use(t, v)
			w.f.Publish(branchMain, map[string]string{tc.grows: strings.Repeat("x", 3<<20), tc.shrinks: strings.Repeat("y", 1<<20)})

			result, err := w.pull(t)

			if applied := err == nil && result.Outcome == Advanced; applied != tc.applied {
				t.Errorf("pull = %+v, %v; want it applied: %t", result, err, tc.applied)
			}
		})
	}
}

// A file that has another name keeps its blocks when the update removes this one.
func TestPullDoesNotCreditAFileThatHasAnotherName(t *testing.T) {
	w := newWorld(t, subPath)
	w.f.Publish(branchMain, map[string]string{bigFile: strings.Repeat("x", 2<<20)})
	if _, err := w.pull(t); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(w.l.WorkTree, bigFile), filepath.Join(w.l.StateDir, "other-name")); err != nil {
		t.Fatal(err)
	}
	v := &volume{}
	v.room(1 << 20)
	w.use(t, v)
	w.f.Publish(branchMain, map[string]string{bigFile: "", "moved/" + bigFile: strings.Repeat("x", 2<<20)})

	_, err := w.pull(t)

	_ = errorOf(t, err, ReasonInsufficientSpace)
}

// Git removes the files that an update removes before it writes the ones that it adds, so a rename needs next to no room.
func TestPullCountsWhatAnUpdateRemovesAgainstWhatItAdds(t *testing.T) {
	for name, tc := range map[string]struct {
		before, after map[string]string
		free          diskspace.Free
	}{
		"a large file that is renamed": {
			map[string]string{bigFile: strings.Repeat("x", 2<<20)},
			map[string]string{bigFile: "", "moved/" + bigFile: strings.Repeat("x", 2<<20)},
			diskspace.Free{Bytes: diskspace.Reserve + 1<<20, Files: 1 << 20, CountsFiles: true, Uncompressed: true},
		},
		"a directory of small files that is renamed": {
			manyFiles("old", "x"),
			union(manyFiles("old", ""), manyFiles("new", "x")),
			diskspace.Free{Bytes: 1 << 30, Files: diskspace.ReserveFiles + 1, CountsFiles: true, Uncompressed: true},
		},
		// A file system that may compress can take more than its free bytes, which the volume is not asked for.
		"a file larger than what is free on a file system that may compress": {
			map[string]string{fileA: contentA},
			map[string]string{bigFile: strings.Repeat("x", 2<<20)},
			diskspace.Free{Bytes: diskspace.Reserve + 1<<20, Files: 1 << 20, CountsFiles: true},
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, subPath)
			w.f.Publish(branchMain, tc.before)
			if _, err := w.pull(t); err != nil {
				t.Fatal(err)
			}
			w.use(t, &volume{free: tc.free})
			w.f.Publish(branchMain, tc.after)

			if result, err := w.pull(t); err != nil || result.Outcome != Advanced {
				t.Errorf("pull = %+v, %v", result, err)
			}
		})
	}
}

// manyFiles is 40 files in the directory, each with the content, which is empty for a file that is removed.
func manyFiles(dir, content string) map[string]string {
	files := map[string]string{}
	for i := range 40 {
		files[dir+"/"+strconv.Itoa(i)] = content
	}
	return files
}

func union(sets ...map[string]string) map[string]string {
	all := map[string]string{}
	for _, set := range sets {
		maps.Copy(all, set)
	}
	return all
}

func TestPullCountsTheFilesThatAnUpdateAdds(t *testing.T) {
	w := newWorld(t, subPath)
	v := &volume{free: diskspace.Free{Bytes: 1 << 30, Files: diskspace.ReserveFiles + 1, CountsFiles: true}}
	w.use(t, v)
	w.f.Publish(branchMain, map[string]string{"one": "1\n", "two": "2\n"})

	_, err := w.pull(t)

	if got := errorOf(t, err, ReasonInsufficientSpace); !strings.Contains(got.Message, "more files") || exists(w, "one") {
		t.Errorf("message = %q", got.Message)
	}
}

func TestPullDoesNotResolveAConflictWithoutTheRoom(t *testing.T) {
	w := newWorld(t, subPath)
	v := &volume{}
	v.room(1 << 20)
	policy := func(o *Options) {
		o.Policy, o.Git.Identity = FollowRemote, committer
	}
	w.use(t, v, policy)
	w.local(t, map[string]string{fileA: mine})
	w.f.Publish(branchMain, map[string]string{fileB: bChanged})
	head := w.head()
	// The fetch happens with room, and what is left then is less than the reserve.
	w.puller.o.Free = func(string) (diskspace.Free, error) {
		free := v.free
		v.full()
		return free, nil
	}

	_, err := w.pull(t)

	got := errorOf(t, err, ReasonInsufficientSpace)
	if !got.Conflict || w.head() != head {
		t.Errorf("conflict %t, head moved %t", got.Conflict, w.head() != head)
	}
	if refs := w.f.InCheckout(w.l, "for-each-ref", "refs/treebind"); refs != "" {
		t.Errorf("refs were made: %s", refs)
	}
}

func TestPullSaysAWriteThatAFullVolumeRefusesAsNoRoomAndAReadOnlyOneNot(t *testing.T) {
	w := newWorld(t, subPath)
	for errno, reason := range map[syscall.Errno]string{
		syscall.ENOSPC: ReasonInsufficientSpace, syscall.EDQUOT: ReasonInsufficientSpace, syscall.EROFS: ReasonPullFailed,
		syscall.EIO: ReasonPullFailed,
	} {
		err := w.puller.fail(ReasonPullFailed, "cannot write: %v", &os.PathError{Op: "write", Path: "x", Err: errno})
		if err.Reason != reason || !errors.Is(err, errno) {
			t.Errorf("%v: reason %s, want %s", errno, err.Reason, reason)
		}
	}
}

// followLocal keeps the volume's version of a file that both sides changed, so the large version that the repository has of it
// is not written, and the room that the resolution needs is not that of head..tip.
func TestAResolutionIsNotRefusedForTheFilesThatTheVolumeWins(t *testing.T) {
	w := newWorld(t, subPath)
	v := &volume{}
	v.room(64 << 10)
	w.use(t, v, func(o *Options) {
		o.Policy, o.Git.Identity = FollowLocal, committer
	})
	w.local(t, map[string]string{fileA: mine})
	w.f.Publish(branchMain, map[string]string{fileA: strings.Repeat("x", 1<<20)})

	result, err := w.pull(t)

	if err != nil || result.Outcome != Resolved {
		t.Fatalf("pull = %+v, %v, want the conflict resolved: the volume's version of %s is not rewritten", result, err, fileA)
	}
	if got := gittest.Read(t, w.l, fileA); got != mine {
		t.Errorf("%s = %d bytes, want the volume's", fileA, len(got))
	}
}

// What the repository wins is written, and what that needs is known once the resolution has its target: it is asked for before the
// commit and the ref of the resolution are written, which a resolution that is refused at every interval would add to each time.
func TestAResolutionThatWritesTheRepositorysFilesWaitsForTheRoomOfTheFiles(t *testing.T) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		t.Run(string(policy), func(t *testing.T) {
			w := newWorld(t, subPath)
			v := &volume{}
			v.room(512 << 10)
			w.use(t, v, func(o *Options) {
				o.Policy, o.Git.Identity = policy, committer
			})
			w.local(t, map[string]string{fileB: mine})
			w.f.Publish(branchMain, map[string]string{bigFile: strings.Repeat("x", 1<<20)})
			head := w.head()

			_, err := w.pull(t)

			got := errorOf(t, err, ReasonInsufficientSpace)
			if !got.Conflict || !strings.Contains(got.Message, "The checkout was not changed") || w.head() != head || exists(w, bigFile) {
				t.Errorf("error = %q, conflict %t, head moved %t", got.Message, got.Conflict, w.head() != head)
			}
			if refs := w.f.InCheckout(w.l, "for-each-ref", "refs/treebind"); refs != "" {
				t.Errorf("refs were made: %s", refs)
			}
			all := w.f.InCheckout(w.l, "cat-file", "--batch-all-objects", "--batch-check=%(objecttype)")
			reachable := w.f.InCheckout(w.l, "rev-list", "--all", "--count")
			if commits := strings.Count(all, "commit"); strconv.Itoa(commits) != reachable {
				t.Errorf("%d commits were written, and %s are in a ref", commits, reachable)
			}

			v.room(2 << 20)
			if result, err := w.pull(t); err != nil || result.Outcome != Resolved || !exists(w, bigFile) {
				t.Fatalf("with room again: %+v, %v", result, err)
			}
		})
	}
}

// A start on a claim without the room does not fetch, so it cannot tell a Git directory of another repository (docs/adr/0017).
// The pull that fetches does, before anything is applied or resolved.
func TestAPullAfterAStartThatDidNotFetchRefusesAnotherRepository(t *testing.T) {
	w := newWorld(t, subPath)
	w.local(t, map[string]string{fileA: mine})
	other := gittest.New(t)
	other.Publish(branchMain, map[string]string{"unrelated": "x\n"})
	v := &volume{}
	v.room(1 << 20)
	w.use(t, v, func(o *Options) {
		o.URL, o.Uncompared = other.URL, true
		o.Policy, o.Git.Identity = FollowRemote, committer
	})
	head := w.head()

	// The second pull has nothing to fetch, and refuses all the same.
	for range 2 {
		_, err := w.pull(t)
		_ = errorOf(t, err, checkout.ReasonRepositoryMismatch)
		if w.head() != head || exists(w, "unrelated") || gittest.Read(t, w.l, fileA) != mine {
			t.Fatal("something of the other repository was applied")
		}
	}
}

// The checkout of a directory keeps its snapshot through the refusal, so that the URL that is set back goes on with it, as the
// message says.
func TestADirectoryPullRefusedForAnotherRepositoryGoesOnWithTheURLSetBack(t *testing.T) {
	w := newDirectoryWorld(t, subPath)
	other := gittest.New(t)
	other.Publish(branchMain, map[string]string{dirPath + "/" + fileA: mine})
	head := w.head()
	w.puller = puller(t, w.f, w.l, func(o *Options) { o.Path, o.URL, o.Uncompared = dirPath, other.URL, true })

	_, err := w.pull(t)

	if got := errorOf(t, err, checkout.ReasonRepositoryMismatch); !strings.Contains(got.Message, "set the URL back") {
		t.Errorf("message = %q", got.Message)
	}
	w.f.Publish(branchMain, map[string]string{dirPath + "/" + fileC: contentC})
	w.puller = puller(t, w.f, w.l, func(o *Options) { o.Path, o.Uncompared = dirPath, true })
	if result, err := w.pull(t); err != nil || result.Outcome != Advanced || result.From != head || !exists(w.world, fileC) {
		t.Fatalf("with the URL set back: %+v, %v", result, err)
	}
}

func TestAPullAfterAStartThatDidNotFetchGoesOnWithTheSameRepository(t *testing.T) {
	w := newWorld(t, subPath)
	v := &volume{}
	v.room(1 << 20)
	w.use(t, v, func(o *Options) { o.Uncompared = true })
	w.f.Publish(branchMain, map[string]string{fileC: contentC})

	if result, err := w.pull(t); err != nil || result.Outcome != Advanced {
		t.Errorf("pull = %+v, %v", result, err)
	}
}

func TestAWriterLockThatAFullVolumeDoesNotLetBeCheckedSaysNoRoom(t *testing.T) {
	full := &os.PathError{Op: "open", Path: "slot", Err: syscall.EDQUOT}
	t.Run("an update", func(t *testing.T) {
		w := newWorld(t, subPath, func(o *Options) { o.Fence = func(context.Context) error { return full } })
		w.f.Publish(branchMain, map[string]string{fileC: contentC})

		_, err := w.pull(t)

		if got := errorOf(t, err, ReasonInsufficientSpace); !errors.Is(got, syscall.EDQUOT) {
			t.Errorf("error = %v", got)
		}
	})
	// The second check of a resolution is the one before its update, and nothing is written after a check that failed, the
	// removal of an old ref included.
	t.Run("the update of a resolution", func(t *testing.T) {
		checks := 0
		w := newWorld(t, subPath)
		w.use(t, &volume{free: diskspace.Free{Bytes: 1 << 30}}, func(o *Options) {
			o.Policy, o.Git.Identity, o.LocalRefs = FollowRemote, committer, 1
			o.Fence = func(context.Context) error {
				if checks++; checks == 2 {
					return full
				}
				return nil
			}
		})
		// Other files on each side, which is no conflict: its refs are under refs/treebind/reconciled (docs/adr/0089).
		w.f.InCheckout(w.l, "update-ref", firstReconciled, w.head())
		w.local(t, map[string]string{fileA: mine})
		w.f.Publish(branchMain, map[string]string{fileB: bChanged})

		_, err := w.pull(t)

		_ = errorOf(t, err, ReasonInsufficientSpace)
		if refs := w.f.InCheckout(w.l, "for-each-ref", "--format=%(refname)", reconciledDir); strings.Count(refs, "refs/") != 2 {
			t.Errorf("refs = %q, want the old one left as it was", refs)
		}
	})
}
