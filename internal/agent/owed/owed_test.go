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
package owed_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treebind/treebind/internal/agent/checkout"
	"github.com/treebind/treebind/internal/agent/git"
	"github.com/treebind/treebind/internal/agent/gittest"
	"github.com/treebind/treebind/internal/agent/layout"
	"github.com/treebind/treebind/internal/agent/owed"
)

const (
	branchMain = "main"
	fileA      = "a.json"
	emptyTree  = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
)

// opened is a checkout at a first commit, with a Runner for it.
func opened(t *testing.T) (*gittest.Fixture, layout.Layout, *git.Runner, string) {
	t.Helper()
	f := gittest.New(t)
	tip := f.Publish(branchMain, map[string]string{fileA: "a\n"})
	l := f.Layout("dashboards")
	if _, err := checkout.Open(context.Background(), f.CheckoutOptions(l, branchMain)); err != nil {
		t.Fatal(err)
	}
	runner, err := git.New(checkout.RunnerOptions(l, f.GitOptions()))
	if err != nil {
		t.Fatal(err)
	}
	return f, l, runner, tip
}

func refFile(l layout.Layout) string { return filepath.Join(l.GitDir, filepath.FromSlash(owed.Ref)) }

func wantOwed(t *testing.T, l layout.Layout, from string, isOwed bool) {
	t.Helper()
	gotFrom, got, err := owed.Read(l.GitDir)
	if err != nil || gotFrom != from || got != isOwed {
		t.Errorf("Read = %q, %t, %v, want %q, %t", gotFrom, got, err, from, isOwed)
	}
}

func set(t *testing.T, l layout.Layout, runner *git.Runner, from string) bool {
	t.Helper()
	made, err := owed.Set(context.Background(), runner, l.GitDir, from)
	if err != nil {
		t.Fatal(err)
	}
	return made
}

func TestARunThatIsOwedIsKeptFromTheCommitThatItWasSetAt(t *testing.T) {
	f, l, runner, tip := opened(t)
	wantOwed(t, l, "", false)

	if !set(t, l, runner, tip) {
		t.Error("Set says that the run was owed before, want that it is owed from now on")
	}

	wantOwed(t, l, tip, true)
	if got := f.InCheckout(l, "rev-parse", owed.Ref); got != tip {
		t.Errorf("the ref is at %s, want %s: a file that is no ref does not keep the commit from being removed", got, tip)
	}
}

// The first commit that the hooks missed is where the range begins, however many pulls follow.
func TestARunThatIsOwedAlreadyKeepsItsStart(t *testing.T) {
	f, l, runner, tip := opened(t)
	set(t, l, runner, tip)
	second := f.Publish(branchMain, map[string]string{fileA: "b\n"})
	f.InCheckout(l, "fetch", "--quiet", f.Bare, branchMain)

	if set(t, l, runner, second) {
		t.Error("Set says that the run is owed from now on, want that it was owed before")
	}

	wantOwed(t, l, tip, true)
}

// A checkout that had no commit is owed everything. The tree is an object of the repository, so that a repack that reads every ref
// does not depend on Git knowing it by itself.
func TestARunFromNoCommitIsFromTheEmptyTree(t *testing.T) {
	_, l, runner, _ := opened(t)

	set(t, l, runner, "")

	wantOwed(t, l, emptyTree, true)
	if _, err := os.Stat(filepath.Join(l.GitDir, "objects", emptyTree[:2], emptyTree[2:])); err != nil {
		t.Errorf("the empty tree is no object of the repository: %v", err)
	}
}

func TestClearForgetsTheRunAndIsNoFailureWhenNoneIsOwed(t *testing.T) {
	_, l, runner, tip := opened(t)
	set(t, l, runner, tip)

	for range 2 {
		if err := owed.Clear(context.Background(), runner, l.GitDir); err != nil {
			t.Fatal(err)
		}
		wantOwed(t, l, "", false)
	}
}

// A machine that lost its power can leave the file of a ref empty, and Git then neither moves nor deletes the ref. The run was owed, and
// nothing says from where, so everything is.
func TestARefThatCannotBeReadIsARunThatIsOwedFromNowhere(t *testing.T) {
	for name, content := range map[string]string{"empty": "", "torn": emptyTree[:12], "a name": "ref: refs/heads/main\n"} {
		t.Run(name, func(t *testing.T) {
			_, l, runner, tip := opened(t)
			set(t, l, runner, tip)
			if err := os.WriteFile(refFile(l), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			wantOwed(t, l, "", true)

			if set(t, l, runner, tip) {
				t.Error("Set says that the run is owed from now on, want that it was owed before: the caller takes back what it began")
			}
			wantOwed(t, l, emptyTree, true)

			if err := os.WriteFile(refFile(l), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := owed.Clear(context.Background(), runner, l.GitDir); err != nil {
				t.Fatal(err)
			}
			wantOwed(t, l, "", false)
		})
	}
}

// A directory in the place of the ref is not the agent's, and nothing is removed for it.
func TestWhatIsNoFileInThePlaceOfTheRefIsAnError(t *testing.T) {
	_, l, runner, tip := opened(t)
	kept := filepath.Join(refFile(l), "kept")
	if err := os.MkdirAll(kept, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, _, err := owed.Read(l.GitDir); err == nil {
		t.Error("Read = nil, want an error")
	}
	if _, err := owed.Set(context.Background(), runner, l.GitDir, tip); err == nil {
		t.Error("Set = nil, want an error")
	}
	if err := owed.Clear(context.Background(), runner, l.GitDir); err == nil {
		t.Error("Clear = nil, want an error")
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("what was in the place of the ref is gone: %v", err)
	}
}

func TestAGitThatDoesNotWriteTheRefIsAnError(t *testing.T) {
	f, l, _, tip := opened(t)
	o := f.GitOptions()
	o.Git, o.Cgroup = gittest.KilledForMemoryAt(t, "update-ref", "", "")
	runner, err := git.New(checkout.RunnerOptions(l, o))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := owed.Set(context.Background(), runner, l.GitDir, tip); err == nil || !strings.Contains(err.Error(), owed.Ref) {
		t.Errorf("Set = %v, want an error that names the ref", err)
	}
	wantOwed(t, l, "", false)
}
