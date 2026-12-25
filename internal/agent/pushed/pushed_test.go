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

package pushed

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treebind/treebind/internal/agent/statefile"
)

const (
	branch = "treebind/apps/grafana"
	first  = "1111111111111111111111111111111111111111"
	second = "2222222222222222222222222222222222222222222222222222222222222222"
)

func want(t *testing.T, dir, branch string, commits Commits) {
	t.Helper()
	if got, err := Read(dir, branch); err != nil || got != commits {
		t.Errorf("Read = %+v, %v, want %+v", got, err, commits)
	}
}

func TestTheCommitsOfTheBranchAreKept(t *testing.T) {
	dir := t.TempDir()
	want(t, dir, branch, Commits{})
	want(t, filepath.Join(dir, "none"), branch, Commits{})

	for _, commits := range []Commits{{Last: first}, {Last: second, Before: first}, {}} {
		if err := Write(dir, branch, commits); err != nil {
			t.Fatal(err)
		}
		want(t, dir, branch, commits)
	}
}

func TestTheCommitsOfAnotherBranchSayNothing(t *testing.T) {
	dir := t.TempDir()
	if err := Write(dir, branch, Commits{Last: first}); err != nil {
		t.Fatal(err)
	}
	want(t, dir, branch+"-2", Commits{})
}

// A name of a branch can be as long as the name of a file, and the record still has to be read.
func TestABranchWithALongNameIsKept(t *testing.T) {
	dir, long := t.TempDir(), strings.Repeat("ü", 122)
	if err := Write(dir, long, Commits{Last: second, Before: second}); err != nil {
		t.Fatal(err)
	}
	want(t, dir, long, Commits{Last: second, Before: second})
}

func TestARecordThatCannotBeUnderstoodSaysNothing(t *testing.T) {
	ofThis := `"branch":"` + branch + `","last":"`
	for name, content := range map[string]string{
		"empty": "", "torn": `{"version":1,` + ofThis, "zeros": strings.Repeat("\x00", 90), "of another format": `{"version":2,` + ofThis + first + `"}`,
		"with what is no commit": `{"version":1,` + ofThis + `--output=x"}`, "with what was no commit": `{"version":1,` + ofThis + first + `","before":"main"}`,
		"with more after it": `{"version":1,` + ofThis + first + `"}{}`, "large": `{"version":1,` + ofThis + first + `"}` + strings.Repeat(" ", statefile.MaxSize),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, Name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			want(t, dir, branch, Commits{})
		})
	}
}

func TestWhatIsNoFileInThePlaceOfTheRecordIsAnErrorThatNamesIt(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, Name), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir, branch); err == nil || !strings.Contains(err.Error(), Name) {
		t.Errorf("Read = %v, want an error that names the file", err)
	}
	if err := Write(dir, branch, Commits{Last: first}); err == nil || !strings.Contains(err.Error(), Name) {
		t.Errorf("Write = %v, want an error that names the file", err)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 1 {
		t.Errorf("the directory holds %v, %v, want nothing left of the try", left, err)
	}
}
