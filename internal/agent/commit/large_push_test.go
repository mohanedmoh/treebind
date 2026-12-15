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
	"path/filepath"
	"strings"
	"testing"
)

// refuseLarge is the pre-receive hook of the Git host of these tests: it refuses a push that holds a file above 1 KiB, the limit of
// the tests, as a host does above its own.
const refuseLarge = `#!/bin/sh
zero=0000000000000000000000000000000000000000
while read old new ref; do
  [ "$new" = "$zero" ] && continue
  if [ "$old" = "$zero" ]; then range="$new"; else range="$new ^$old"; fi
  git rev-list --objects $range | git cat-file --batch-check='%(objecttype) %(objectsize) %(rest)' | while read type size rest; do
    if [ "$type" = blob ] && [ "$size" -gt 1024 ]; then echo "remote: file $rest is larger than 1 KiB" >&2; exit 1; fi
  done || exit 1
done
`

// refusesLarge puts the hook in the repository that the world pushes to.
func (w *world) refusesLarge() {
	w.t.Helper()
	hook := filepath.Join(w.f.Bare, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte(refuseLarge), 0o755); err != nil {
		w.t.Fatal(err)
	}
}

// pushesPlain pushes what the checkout has to the branch of the repository, with plain Git, and returns what Git said.
func (w *world) pushesPlain() (string, error) {
	w.t.Helper()
	return w.f.PlainErr(w.l.WorkTree, []string{"GIT_DIR=" + w.l.GitDir, "GIT_WORK_TREE=" + w.l.WorkTree},
		"push", w.f.Bare, "HEAD:refs/heads/main")
}

// tip is the commit that the repository has on its branch.
func (w *world) tip() string {
	w.t.Helper()
	return strings.TrimSpace(w.f.Plain(w.f.Bare, "rev-parse", "refs/heads/main"))
}

// TestWithoutTheLimitAHostThatRefusesALargeFileSticksTheSync is the problem of #49: the commit holds the file, the host
// refuses the push, and a later commit that removes the file does not help.
func TestWithoutTheLimitAHostThatRefusesALargeFileSticksTheSync(t *testing.T) {
	w := newWorld(t, "", base, limited(0))
	w.refusesLarge()
	w.write(bigFile, ofSize(limit+1))
	w.write(fileB, "small\n")
	if got := w.commit(); got.Outcome != Committed || got.Files != 2 {
		t.Fatalf("the commit = %+v, want both files", got)
	}
	if out, err := w.pushesPlain(); err == nil {
		t.Fatalf("the host took the push of a large file, so this test proves nothing: %s", out)
	}

	w.remove(bigFile)
	if got := w.commit(); got.Outcome != Committed {
		t.Fatalf("the commit that removes the file = %+v", got)
	}

	if out, err := w.pushesPlain(); err == nil {
		t.Errorf("the host took the push once the file was removed by a later commit, want it to refuse the commit that holds it: %s", out)
	}
}

// With the limit the large file is never in a commit, and what the host takes is pushed.
func TestWithTheLimitAHostThatRefusesALargeFileGetsTheOtherFiles(t *testing.T) {
	w := newWorld(t, "", base, limited(limit))
	w.refusesLarge()
	w.write(bigFile, ofSize(limit+1))
	w.write(fileB, "small\n")

	got := w.commit()

	if got.Outcome != Committed || got.Files != 1 || len(got.Large) != 1 {
		t.Fatalf("the commit = %+v, want the small file committed and the large one left out", got)
	}
	if out, err := w.pushesPlain(); err != nil {
		t.Fatalf("the host refused the push of the commit that leaves the large file out: %v: %s", err, out)
	}
	if w.tip() != w.head() {
		t.Errorf("the repository is at %s, want %s", w.tip(), w.head())
	}
	if files := w.f.Plain(w.f.Bare, "ls-tree", "-r", "--name-only", "refs/heads/main"); strings.Contains(files, bigFile) {
		t.Errorf("the repository holds the large file:\n%s", files)
	}
}
