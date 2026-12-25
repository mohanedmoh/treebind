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

package paths

import (
	"errors"
	"reflect"
	"testing"
)

// Files of a tree whose names have letters of upper case, one of them beyond ASCII.
const (
	fileInDir  = "Dir/old.txt"
	fileAccent = "data/É.txt"
)

// The same directory and the same file in letters of lower case.
const (
	fileInLowerDir  = "dir/new.txt"
	fileLowerAccent = "data/é.txt"
)

// listing gives the names as a command that lists the files of a tree does.
func listing(names []string) func(each func(string) error) error {
	return func(each func(string) error) error {
		for _, name := range names {
			if err := each(name); err != nil {
				return err
			}
		}
		return nil
	}
}

// collisionsOf are the collisions of the names, which are given as a listing gives them.
func collisionsOf(t *testing.T, names []string, limit int) [][2]string {
	t.Helper()
	got, err := Collisions(listing(names), limit)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCollisionsAreTheNamesThatDifferOnlyInCase(t *testing.T) {
	for name, test := range map[string]struct {
		names []string
		want  [][2]string
	}{
		"two files":                   {[]string{"README", "Readme"}, [][2]string{{"README", "Readme"}}},
		"two directories":             {[]string{"Docs/a", "docs/b"}, [][2]string{{"Docs", "docs"}}},
		"a file and a directory":      {[]string{"a", "A/b"}, [][2]string{{"a", "A"}}},
		"a pair is said once":         {[]string{"Docs/a", "docs/a", "docs/b"}, [][2]string{{"Docs", "docs"}}},
		"deeper down":                 {[]string{"x/y/File", "x/y/file"}, [][2]string{{"x/y/File", "x/y/file"}}},
		"a letter beyond ASCII":       {[]string{fileAccent, fileLowerAccent}, [][2]string{{fileAccent, fileLowerAccent}}},
		"a letter of three cases":     {[]string{"k", "K"}, [][2]string{{"k", "K"}}},
		"other names":                 {[]string{pathAB, "a/c", "ab", "b/a"}, nil},
		"names that are not of UTF-8": {[]string{"x\xff", "x\xfe"}, nil},
		"not of UTF-8, another case":  {[]string{"x\xff", "X\xff"}, [][2]string{{"x\xff", "X\xff"}}},
		"no names":                    {nil, nil},
	} {
		if got := collisionsOf(t, test.names, 10); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: Collisions(%q) = %q, want %q", name, test.names, got, test.want)
		}
	}
}

func TestCollisionsStopAtTheLimit(t *testing.T) {
	got := collisionsOf(t, []string{"a", "A", "b", "B"}, 1)
	if want := [][2]string{{"a", "A"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Collisions = %q, want %q", got, want)
	}
}

func TestTheLettersOfASCIIAreToldFromTheOthersThatFold(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{{fileInDir, "DIR/OLD.txt", true}, {fileAccent, fileAccent, true}, {fileAccent, fileLowerAccent, false}, {"a", "b", false}} {
		if got := SameInASCII(tc.a, tc.b); got != tc.want {
			t.Errorf("SameInASCII(%q, %q) = %t, want %t", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestANameIsSpelledAsTheTreeSpellsTheLongestPartOfItThatItHas(t *testing.T) {
	for name, test := range map[string]struct {
		tree []string
		name string
		want Spelled
	}{
		"a directory in another case":     {[]string{fileInDir}, fileInLowerDir, Spelled{Name: "Dir/new.txt"}},
		"two directories in another case": {[]string{"Dir/Sub/old.txt", "Dir/x"}, "dir/sub/new.txt", Spelled{Name: "Dir/Sub/new.txt"}},
		"a new directory in one":          {[]string{"Dir/Sub/old.txt"}, "dir/new/a.txt", Spelled{Name: "Dir/new/a.txt"}},
		"a letter beyond ASCII":           {[]string{"\u00dcber/old.txt"}, "\u00fcber/new.txt", Spelled{Name: "\u00dcber/new.txt"}},
		"a file in another case":          {[]string{fileAccent}, fileLowerAccent, Spelled{Name: fileAccent, File: true}},
		"a file that was a directory":     {[]string{fileInDir}, "dir", Spelled{Name: "Dir"}},
		"a directory that was a file":     {[]string{"Dir"}, fileInLowerDir, Spelled{Name: "Dir/new.txt"}},
		"the same case":                   {[]string{fileInDir}, "Dir/New.txt", Spelled{Name: "Dir/New.txt"}},
		"a file of the tree":              {[]string{fileInDir}, fileInDir, Spelled{Name: fileInDir, File: true}},
		"nothing of it in the tree":       {[]string{fileInDir, "x"}, "dirs/new.txt", Spelled{Name: "dirs/new.txt"}},
		"a directory after a longer name": {[]string{"Dir-a/x", "Dir/y"}, "dir/z", Spelled{Name: "Dir/z"}},
		"a tree with no files":            {nil, fileInLowerDir, Spelled{Name: fileInLowerDir}},
	} {
		// The other names are there to show that each is given its own spelling, in the order that they are given in.
		got, err := SpelledIn(listing(test.tree), []string{"first", test.name, "last"})
		want := []Spelled{{Name: "first"}, test.want, {Name: "last"}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: SpelledIn(%q, %q) = %+v and %v, want %+v", name, test.tree, test.name, got, err, want)
		}
	}

	stop := errors.New("cannot be listed")
	if got, err := SpelledIn(func(func(string) error) error { return stop }, []string{"a"}); !errors.Is(err, stop) || got != nil {
		t.Errorf("SpelledIn = %+v and %v, want no names and the error of the listing", got, err)
	}
}
