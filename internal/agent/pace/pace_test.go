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

package pace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// floorFile is a floor file of a test, with what the reader of it warned of.
type floorFile struct {
	path   string
	file   *File
	warned []string
}

func newFloorFile(t *testing.T) *floorFile {
	t.Helper()
	f := &floorFile{path: filepath.Join(t.TempDir(), Key)}
	f.file = Open(f.path, func(err error) { f.warned = append(f.warned, err.Error()) })
	return f
}

func (f *floorFile) holds(t *testing.T, content string) {
	t.Helper()
	if err := os.WriteFile(f.path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *floorFile) want(t *testing.T, floor time.Duration, warnings int) {
	t.Helper()
	if got := f.file.Floor(); got != floor {
		t.Errorf("Floor = %v, want %v", got, floor)
	}
	if len(f.warned) != warnings {
		t.Errorf("warned %d times (%q), want %d", len(f.warned), f.warned, warnings)
	}
}

func TestAFileThatIsNotThereIsNoFloor(t *testing.T) {
	newFloorFile(t).want(t, 0, 0)
}

func TestNoPathIsNoFloor(t *testing.T) {
	warned := 0
	if got := Open("", func(error) { warned++ }).Floor(); got != 0 || warned != 0 {
		t.Errorf("Floor = %v and %d warnings, want 0 and 0", got, warned)
	}
}

func TestTheFileSaysTheFloor(t *testing.T) {
	cases := []struct {
		content string
		want    time.Duration
	}{
		{"100s", 100 * time.Second},
		{" 90s\n", 90 * time.Second},
		{"1m40s", 100 * time.Second},
		{"0s", 0},
		{"", 0},
		{"9000h", Max},
	}
	for _, c := range cases {
		f := newFloorFile(t)
		f.holds(t, c.content)
		if got := f.file.Floor(); got != c.want || len(f.warned) != 0 {
			t.Errorf("Floor of %q = %v with warnings %q, want %v and none", c.content, got, f.warned, c.want)
		}
	}
}

func TestAFileThatSaysNoFloorEndsTheOneBefore(t *testing.T) {
	f := newFloorFile(t)
	f.holds(t, "100s")
	f.want(t, 100*time.Second, 0)
	f.holds(t, "0s")
	f.want(t, 0, 0)
	f.holds(t, "100s")
	f.want(t, 100*time.Second, 0)
	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	f.want(t, 0, 0)
}

func TestContentThatIsNoFloorKeepsTheLastOneAndIsSaidOnce(t *testing.T) {
	for _, bad := range []string{"abc", "-5s", "100", "1000000000000000000000h"} {
		f := newFloorFile(t)
		f.holds(t, "100s")
		f.want(t, 100*time.Second, 0)
		f.holds(t, bad)
		f.want(t, 100*time.Second, 1)
		f.want(t, 100*time.Second, 1)
		f.holds(t, "30s")
		f.want(t, 30*time.Second, 1)
		f.holds(t, bad)
		f.want(t, 30*time.Second, 2)
	}
}

func TestAFileThatCannotBeReadKeepsTheLastFloorAndIsSaidOnce(t *testing.T) {
	f := newFloorFile(t)
	f.holds(t, "100s")
	f.want(t, 100*time.Second, 0)
	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	// A directory in the place of the file is not a file that is absent: it cannot be read.
	if err := os.Mkdir(f.path, 0o700); err != nil {
		t.Fatal(err)
	}
	f.want(t, 100*time.Second, 1)
	f.want(t, 100*time.Second, 1)
}

func TestAFileThatIsLongerThanAFloorIsNotReadWhole(t *testing.T) {
	f := newFloorFile(t)
	f.holds(t, "100s")
	f.want(t, 100*time.Second, 0)
	long := make([]byte, 1<<20)
	for i := range long {
		long[i] = '1'
	}
	f.holds(t, string(long))
	f.want(t, 100*time.Second, 1)
	// The start of a file that is too long says a floor, which is not taken: the file is not one that the operator wrote.
	f.holds(t, "30s"+strings.Repeat(" ", 100))
	f.want(t, 100*time.Second, 1)
}

func TestAReaderWithNothingToWarnWithStillReads(t *testing.T) {
	path := filepath.Join(t.TempDir(), Key)
	if err := os.WriteFile(path, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Open(path, nil).Floor(); got != 0 {
		t.Errorf("Floor = %v, want 0", got)
	}
}

func TestTheOperatorWritesAFloorInWholeSecondsRoundedUp(t *testing.T) {
	cases := []struct {
		floor time.Duration
		want  string
	}{
		{0, "0s"},
		{-time.Second, "0s"},
		{-time.Hour, "0s"},
		{time.Millisecond, "1s"},
		{100 * time.Second, "100s"},
		{93*time.Second + time.Millisecond, "94s"},
		{48 * time.Hour, "86400s"},
		{1<<63 - 1, "86400s"},
	}
	for _, c := range cases {
		if got := Format(c.floor); got != c.want {
			t.Errorf("Format(%v) = %q, want %q", c.floor, got, c.want)
		}
	}
}
