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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/gittest"
)

// The tests of this file hold what a pull does with what a writer of the repository can put in it, and with a link that
// the application puts in the synced directory: nothing is written outside the synced directory, no attribute of the
// repository changes the bytes of a file, and a submodule is not fetched (docs/threat-model.md).

// wantEmpty fails the test unless the directory is there and holds nothing.
func wantEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Errorf("%s holds %q, want nothing written there", dir, names)
	}
}

func TestPullWritesALinkOfTheRepositoryThatPointsOutOfTheClaimAsALinkAndNothingThroughIt(t *testing.T) {
	eachLayout(t, func(t *testing.T, sub string) {
		w := newWorld(t, sub)
		outside := gittest.TempDir(t)
		w.f.PublishLink(branchMain, "out", outside)
		if _, err := w.pull(t); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(w.l.WorkTree, "out")
		if target, err := os.Readlink(link); err != nil || target != outside {
			t.Fatalf("out is %q (%v), want a link to %s", target, err, outside)
		}

		// The next commits put a directory with a file where the link was.
		w.f.Publish(branchMain, map[string]string{"out": ""})
		tip := w.f.Publish(branchMain, map[string]string{"out/file": contentA})
		got, err := w.pull(t)

		if err != nil {
			t.Fatal(err)
		}
		if got.To != tip || w.head() != tip {
			t.Errorf("result = %+v, want the checkout at %s", got, tip)
		}
		if info, err := os.Lstat(link); err != nil || !info.IsDir() {
			t.Errorf("out is %v (%v), want a directory", info, err)
		}
		if gittest.Read(t, w.l, "out/file") != contentA {
			t.Error("the file of the directory is not the one of the repository")
		}
		wantEmpty(t, outside)
	})
}

func TestPullDoesNotWriteThroughALinkThatTheApplicationPutInPlaceOfADirectory(t *testing.T) {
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

		// What the pull does with the link of the application is the subject of another test: here only that nothing is
		// written where it points.
		_, _ = w.pull(t)

		wantEmpty(t, outside)
	})
}

// needTheAgentsGit skips a test on a Git that the agent refuses to start with, which lacks what the test is about: the
// attributes of an empty tree (GIT_ATTR_SOURCE) came with Git 2.40.
func needTheAgentsGit(t *testing.T, w *world) {
	t.Helper()
	runner, err := git.New(w.l.RunnerOptions(w.f.GitOptions()))
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.CheckVersion(context.Background()); err != nil {
		t.Skipf("the Git of this host is not one that the agent runs with: %v", err)
	}
}

func TestPullWritesTheBytesOfTheRepositoryWhateverItsAttributesSay(t *testing.T) {
	eachLayout(t, func(t *testing.T, sub string) {
		w := newWorld(t, sub)
		needTheAgentsGit(t, w)
		const text = "line one\nline two\n"
		w.f.PublishRaw(branchMain, map[string]string{
			".gitattributes": "* text eol=crlf ident\n*.txt working-tree-encoding=UTF-16\n",
			"a.txt":          text,
			"b.txt":          "$Id$\n",
		})

		if _, err := w.pull(t); err != nil {
			t.Fatal(err)
		}

		if got := gittest.Read(t, w.l, "a.txt"); got != text {
			t.Errorf("a.txt = %q, want the bytes of the blob, %q", got, text)
		}
		if got := gittest.Read(t, w.l, "b.txt"); got != "$Id$\n" {
			t.Errorf("b.txt = %q, want the bytes of the blob, with no ident expanded", got)
		}
	})
}

func TestPullOfASubmoduleFetchesNothingAndWritesAnEmptyDirectory(t *testing.T) {
	eachLayout(t, func(t *testing.T, sub string) {
		w := newWorld(t, sub)
		w.f.Publish(branchMain, map[string]string{
			".gitmodules": "[submodule \"inner\"]\n\tpath = inner\n\turl = " + w.f.URL + "\n\tupdate = !touch hooked\n",
		})
		scratch := filepath.Dir(w.f.Bare) + "/scratch"
		w.f.Plain(scratch, "update-index", "--add", "--cacheinfo", "160000,"+w.tip+",inner")
		w.f.Plain(scratch, "commit", "-q", "-m", "submodule")
		w.f.Plain(scratch, "push", "-q", "--force", w.f.Bare, "HEAD:refs/heads/"+branchMain)
		tip := strings.TrimSpace(w.f.Plain(scratch, "rev-parse", "HEAD"))
		before := w.f.Sessions()

		got, err := w.pull(t)

		if err != nil {
			t.Fatal(err)
		}
		if got.To != tip || w.head() != tip {
			t.Errorf("result = %+v, want the checkout at %s", got, tip)
		}
		// The question and the fetch of the branch, and no fetch of the submodule.
		if sessions := w.f.Sessions() - before; sessions != 2 {
			t.Errorf("the repository was reached %d times, want twice", sessions)
		}
		wantEmpty(t, filepath.Join(w.l.WorkTree, "inner"))
		if gittest.Exists(filepath.Join(w.l.WorkTree, "hooked")) || gittest.Exists(filepath.Join(w.l.Root, "hooked")) {
			t.Error("the update command of the submodule ran")
		}
	})
}
