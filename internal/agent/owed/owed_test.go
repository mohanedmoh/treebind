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

package owed

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treebind/treebind/internal/agent/statefile"
)

const (
	first  = "1111111111111111111111111111111111111111"
	second = "2222222222222222222222222222222222222222222222222222222222222222"
	third  = "3333333333333333333333333333333333333333"
)

func want(t *testing.T, dir string, run Run, isOwed bool) {
	t.Helper()
	if got, owed, err := Read(dir); err != nil || got != run || owed != isOwed {
		t.Errorf("Read = %+v, %t, %v, want %+v, %t", got, owed, err, run, isOwed)
	}
}

func set(t *testing.T, dir, from string, began bool) {
	t.Helper()
	if got, err := Set(dir, from); err != nil || got != began {
		t.Fatalf("Set = %t, %v, want %t", got, err, began)
	}
}

func try(t *testing.T, dir, commit string) {
	t.Helper()
	if err := Try(dir, commit); err != nil {
		t.Fatal(err)
	}
}

func clearRun(t *testing.T, dir string) {
	t.Helper()
	if err := Clear(dir); err != nil {
		t.Fatal(err)
	}
	want(t, dir, Run{}, false)
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("the directory holds %v, %v, want nothing of a run that is forgotten", left, err)
	}
}

// The first commit that the hooks missed is where the run begins, however many pulls follow.
func TestARunIsOwedFromTheFirstCommitThatTheHooksMissed(t *testing.T) {
	for _, from := range []string{first, second, ""} {
		dir := t.TempDir()
		want(t, dir, Run{}, false)

		set(t, dir, from, true)
		set(t, dir, third, false)

		want(t, dir, Run{From: from}, true)
		clearRun(t, dir)
		clearRun(t, dir)
	}
}

// A hook that failed may have made the application read the files. Once the checkout moves on after that, the files since the start of the
// run are not all that it has to read again, also when the checkout comes back to a commit that was tried.
func TestARunThatWasTriedForAnotherCommitIsAboutEveryFile(t *testing.T) {
	dir := t.TempDir()
	set(t, dir, first, true)

	try(t, dir, second)
	try(t, dir, second)
	want(t, dir, Run{From: first, Tried: second}, true)

	set(t, dir, second, false)
	want(t, dir, Run{From: first, Tried: second}, true)

	try(t, dir, third)
	want(t, dir, Run{From: first, Every: true, Tried: third}, true)
	try(t, dir, second)
	if run, _, _ := Read(dir); !run.Every {
		t.Errorf("Read = %+v after the checkout came back, want it about every file", run)
	}
	clearRun(t, dir)
}

func TestARunThatIsNotOwedIsNotTried(t *testing.T) {
	dir := t.TempDir()
	try(t, dir, first)
	want(t, dir, Run{}, false)
}

// A machine that lost its power, a person or another release: a run was owed, and nothing says of what.
func TestAFileThatCannotBeUnderstoodIsARunAboutEveryFile(t *testing.T) {
	for name, content := range map[string]string{
		"empty": "", "torn": `{"version":1,"fr`, "zeros": strings.Repeat("\x00", 90), "of another format": `{"version":2,"from":""}`,
		"with a field that is not known": `{"version":1,"from":"","paths":[]}`, "with more after it": `{"version":1,"from":""}{}`,
		"from what is no commit": `{"version":1,"from":"main"}`, "tried for what is no commit": `{"version":1,"from":"","tried":"--output=x"}`,
		"large": `{"version":1,"from":""}` + strings.Repeat(" ", statefile.MaxSize),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, Name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			want(t, dir, Run{Every: true}, true)

			set(t, dir, first, false)
			try(t, dir, first)

			want(t, dir, Run{Every: true}, true)
			clearRun(t, dir)
		})
	}
}

// What is there and is no file is not the agent's. Nothing is read through it, and nothing is removed.
func TestWhatIsNoFileInThePlaceOfTheRecordIsAnError(t *testing.T) {
	for name, put := range map[string]func(place, outside string) error{
		"a directory": func(place, _ string) error { return os.Mkdir(place, 0o755) },
		"a link":      func(place, outside string) error { return os.Symlink(outside, place) },
	} {
		t.Run(name, func(t *testing.T) {
			dir, outside := t.TempDir(), filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(outside, []byte(`{"version":1,"from":""}`), 0o600); err != nil {
				t.Fatal(err)
			}
			place := filepath.Join(dir, Name)
			if err := put(place, outside); err != nil {
				t.Fatal(err)
			}

			if _, _, err := Read(dir); err == nil {
				t.Error("Read = nil, want an error")
			}
			if _, err := Set(dir, first); err == nil || !strings.Contains(err.Error(), Name) {
				t.Errorf("Set = %v, want an error that names the file", err)
			}
			if err := Try(dir, first); err == nil {
				t.Error("Try = nil, want an error")
			}
			if err := Clear(dir); err == nil {
				t.Error("Clear = nil, want an error")
			}
			if _, err := os.Lstat(place); err != nil {
				t.Errorf("what was in the place of the file is gone: %v", err)
			}
		})
	}
}

// A first checkout is told of whole. What an earlier checkout on the claim was owed began at a commit of its own, and only the commit that
// the hooks were run for still counts, since the application may have read files that are in neither.
func TestARunFromNothingTakesThePlaceOfOneFromACommit(t *testing.T) {
	for name, run := range map[string]Run{
		"from a commit":            {From: first},
		"tried":                    {From: first, Tried: second},
		"about every file already": {From: first, Every: true, Tried: second},
		"from nothing already":     {Tried: second},
	} {
		dir := t.TempDir()
		if err := write(dir, run); err != nil {
			t.Fatal(err)
		}
		if err := SetAll(dir); err != nil {
			t.Fatalf("%s: SetAll = %v", name, err)
		}
		want(t, dir, Run{Every: run.Every, Tried: run.Tried}, true)
	}
	dir := t.TempDir()
	if err := SetAll(dir); err != nil {
		t.Fatal(err)
	}
	want(t, dir, Run{}, true)
}

// A run that cannot be kept is an error, and leaves nothing half written that the next start would read.
func TestARunThatCannotBeWrittenIsAnError(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, Name+".new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if began, err := Set(dir, first); err == nil || began {
		t.Errorf("Set = %t, %v, want an error", began, err)
	}
	want(t, dir, Run{}, false)

	gone := filepath.Join(dir, "none")
	if _, err := Set(gone, first); err == nil {
		t.Error("Set = nil in a directory that is not there, want an error")
	}
	want(t, gone, Run{}, false)
	if err := Clear(gone); err != nil {
		t.Errorf("Clear = %v in a directory that is not there, want nothing to forget", err)
	}
}
