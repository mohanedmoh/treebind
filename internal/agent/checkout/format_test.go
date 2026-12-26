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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treebind/treebind/internal/agent/git"
	"github.com/treebind/treebind/internal/agent/layout"
)

// remoteOf replaces the repository with an empty one of the format.
func (f *fixture) remoteOf(format git.Format) {
	f.t.Helper()
	if err := os.RemoveAll(f.bare); err != nil {
		f.t.Fatal(err)
	}
	f.plain(f.root, "init", "-q", "--bare", "--object-format="+string(format), "--initial-branch="+branchMain, f.bare)
}

// formatOf is the format of the checkout, as Git reads it.
func (f *fixture) formatOf(l layout.Layout) git.Format {
	f.t.Helper()
	return git.Format(f.inCheckout(l, "rev-parse", "--show-object-format"))
}

func TestOpenAsksAnEmptyRepositoryAgainForAFormatThatItDidNotSay(t *testing.T) {
	f := newFixture(t)
	f.remoteOf(git.SHA256)
	l := f.layout(subPath)
	// The repository is there for the two questions before, and gone for the one about the format.
	ssh, calls := f.ssh, filepath.Join(f.root, "calls")
	f.ssh = filepath.Join(f.root, "shaky", "ssh")
	if err := os.MkdirAll(filepath.Dir(f.ssh), 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho >> '" + calls + "'\n[ $(wc -l < '" + calls + "') -ne 3 ] || exit 255\nexec '" + ssh + "' \"$@\"\n"
	if err := os.WriteFile(f.ssh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := open(t, f, l, branchMain)

	if got := errorOf(t, err, ReasonFetchFailed); !strings.Contains(got.Message, "format") {
		t.Errorf("message = %q, want it to say what was asked", got.Message)
	}
	got, err := open(t, f, l, branchMain)
	if err != nil || got.Outcome != Cloned || f.formatOf(l) != git.SHA256 {
		t.Errorf("result = %+v, %v with the format %s, want Cloned with %s", got, err, f.formatOf(l), git.SHA256)
	}
}

// Git writes the config, which has the format, before HEAD. An agent that is killed between them leaves what no Git makes a
// repository of the other format of.
func TestOpenMakesAGitDirectoryThatWasMadeHalfwayInTheFormatOfTheRepository(t *testing.T) {
	for _, had := range []git.Format{git.SHA1, git.SHA256} {
		for _, format := range []git.Format{git.SHA1, git.SHA256} {
			t.Run(string(had)+" left, "+string(format)+" wanted", func(t *testing.T) {
				f := newFixture(t)
				f.remoteOf(had)
				l := f.layout(subPath)
				if _, err := open(t, f, l, branchMain); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(l.GitDir, "HEAD")); err != nil {
					t.Fatal(err)
				}
				f.remoteOf(format)

				got, err := open(t, f, l, branchMain)

				if err != nil || got.Outcome != Cloned || f.formatOf(l) != format {
					t.Errorf("result = %+v, %v, want Cloned with %s", got, err, format)
				}
			})
		}
	}
}
