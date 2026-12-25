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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treebind/treebind/internal/agent/gittest"
)

// A file that the application removed is a local edit (docs/pull.md: the pull never writes over the application's
// edits). Git's fast-forward does not refuse an update that changes a file that is gone from the work tree: it writes the
// file again. So without a check of its own the pull brings the file back, and the removal is lost before it is committed.

func TestPullDoesNotBringBackAFileThatTheApplicationRemoved(t *testing.T) {
	eachLayout(t, func(t *testing.T, sub string) {
		w := newWorld(t, sub)
		if err := os.Remove(filepath.Join(w.l.WorkTree, fileA)); err != nil {
			t.Fatal(err)
		}
		w.f.Publish(branchMain, map[string]string{fileA: aChanged})

		_, err := w.pull(t)

		got := errorOf(t, err, ReasonBlocked)
		if !strings.Contains(got.Message, fileA) {
			t.Errorf("message = %q, want the file named", got.Message)
		}
		if gittest.Exists(filepath.Join(w.l.WorkTree, fileA)) {
			t.Error("the file that the application removed is back")
		}
		if w.head() != w.tip {
			t.Error("the checkout moved")
		}
	})
}

func TestPullDoesNotReplaceALinkThatTheApplicationPutInPlaceOfADirectory(t *testing.T) {
	eachLayout(t, func(t *testing.T, sub string) {
		w := newWorldOf(t, sub, map[string]string{fileInDir: contentA})
		outside := gittest.TempDir(t)
		dir := filepath.Join(w.l.WorkTree, "d")
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, dir); err != nil {
			t.Fatal(err)
		}
		w.f.Publish(branchMain, map[string]string{fileInDir: aChanged, fileB: contentB})

		_, err := w.pull(t)

		wantReason(t, err, ReasonBlocked)
		if target, err := os.Readlink(dir); err != nil || target != outside {
			t.Errorf("d is %q (%v), want the link of the application left as it is", target, err)
		}
		nothingWrittenIn(t, outside)
	})
}

// The check is for the files that the update changes, and not for every removal: the others do not stand in its way.

func TestPullGoesOnWhenTheUpdateChangesOnlyOtherFilesThanTheOnesThatWereRemoved(t *testing.T) {
	eachLayout(t, func(t *testing.T, sub string) {
		w := newWorld(t, sub)
		if err := os.Remove(filepath.Join(w.l.WorkTree, fileB)); err != nil {
			t.Fatal(err)
		}
		tip := w.f.Publish(branchMain, map[string]string{fileA: aChanged})

		got, err := w.pull(t)

		if err != nil || got.Outcome != Advanced || got.To != tip {
			t.Fatalf("result = %+v, %v, want Advanced to %s", got, err, tip)
		}
		if gittest.Exists(filepath.Join(w.l.WorkTree, fileB)) {
			t.Error("the file that the application removed is back")
		}
		if data, err := os.ReadFile(filepath.Join(w.l.WorkTree, fileA)); err != nil || string(data) != aChanged {
			t.Errorf("%s = %q (%v), want the content of the update", fileA, data, err)
		}
	})
}

func TestPullGoesOnWhenTheUpdateRemovesTheFileThatTheApplicationRemoved(t *testing.T) {
	eachLayout(t, func(t *testing.T, sub string) {
		w := newWorld(t, sub)
		if err := os.Remove(filepath.Join(w.l.WorkTree, fileB)); err != nil {
			t.Fatal(err)
		}
		tip := w.f.Publish(branchMain, map[string]string{fileB: "", fileA: aChanged})

		got, err := w.pull(t)

		if err != nil || got.Outcome != Advanced || got.To != tip {
			t.Fatalf("result = %+v, %v, want Advanced to %s", got, err, tip)
		}
		if gittest.Exists(filepath.Join(w.l.WorkTree, fileB)) {
			t.Error("a file that the update removes is there")
		}
	})
}

// Git writes its answer to a limit, and the names of the files may not fit it. The pull then cannot tell whether the update
// changes a file that was removed, and does not write what it cannot be sure of; it says why, and does not fail for good.
func TestPullBlocksWhenTheNamesDoNotFitTheOutputLimit(t *testing.T) {
	long := map[string]string{}
	changed := map[string]string{}
	names := make([]string, 0, 5)
	for i := range 5 {
		name := fmt.Sprintf("a-file-with-a-long-name-number-%d.json", i)
		names = append(names, name)
		long[name] = "x\n"
		changed[name] = "y\n"
	}
	for _, c := range []struct {
		name    string
		removed []string
		want    string
	}{
		{"the files of the update", names[:1], "the update changes so many files"},
		{"the files that were removed", names[:4], "so many files were removed"},
	} {
		// A synced directory below the claim only: with the whole claim, an earlier step of the pull lists the files of the update
		// too, to refuse a path into the state directory, and a limit of this size stops that one first.
		t.Run(c.name, func(t *testing.T) {
			w := newWorldOf(t, subPath, long, func(o *Options) { o.Git.MaxOutput = 100 })
			for _, name := range c.removed {
				if err := os.Remove(filepath.Join(w.l.WorkTree, name)); err != nil {
					t.Fatal(err)
				}
			}
			w.f.Publish(branchMain, changed)

			_, err := w.pull(t)

			got := errorOf(t, err, ReasonBlocked)
			if !strings.Contains(got.Message, c.want) || !strings.Contains(got.Message, "cannot list them") ||
				strings.Count(got.Message, moreMemory) != 1 {
				t.Errorf("message = %q, want that %q, that Treebind cannot list them, and once the setting that helps", got.Message, c.want)
			}
			if gittest.Exists(filepath.Join(w.l.WorkTree, c.removed[0])) {
				t.Error("a file that the application removed is back")
			}
			if w.head() != w.tip {
				t.Error("the checkout moved")
			}
		})
	}
}

// moreMemory is the setting that lets the agent take a longer list, which the message of a list that is too long names.
const moreMemory = "spec.agent.resources.limits.memory"

// nothingWrittenIn fails the test unless the directory is there and holds nothing.
func nothingWrittenIn(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("%s holds %d entries, want nothing written there", dir, len(entries))
	}
}
