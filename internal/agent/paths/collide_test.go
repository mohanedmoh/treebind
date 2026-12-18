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
	"reflect"
	"testing"
)

// collisionsOf are the collisions of the names, which are given as a listing gives them.
func collisionsOf(t *testing.T, names []string, limit int) [][2]string {
	t.Helper()
	got, err := Collisions(func(each func(string) error) error {
		for _, name := range names {
			if err := each(name); err != nil {
				return err
			}
		}
		return nil
	}, limit)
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
		"a letter beyond ASCII":       {[]string{"data/É.txt", "data/é.txt"}, [][2]string{{"data/É.txt", "data/é.txt"}}},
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
