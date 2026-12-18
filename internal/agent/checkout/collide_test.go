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
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/layout"
)

const (
	upperName  = "README"
	mixedName  = "Readme"
	oneContent = "one\n"
)

// colliding is a branch with two files whose names differ only in case, which a volume that folds case holds as one.
var colliding = map[string]string{upperName: oneContent, mixedName: "another\n"}

// folding are the options for a volume that folds case. The tests run on one that does not, so that what is written is seen.
func folding(f *fixture, l layout.Layout) Options {
	o := f.options(l, branchMain)
	o.FoldsCase = true
	return o
}

// refusedForCase asserts the refusal, and that it names both of the pair, and returns its message.
func refusedForCase(t *testing.T, err error) string {
	t.Helper()
	got := errorOf(t, err, ReasonCaseCollision)
	for _, name := range []string{upperName, mixedName} {
		if !strings.Contains(got.Message, `"`+name+`"`) {
			t.Errorf("message = %q, want it to name %s", got.Message, name)
		}
	}
	return got.Message
}

func wantNotWritten(t *testing.T, l layout.Layout) {
	t.Helper()
	for _, name := range []string{upperName, mixedName} {
		if exists(filepath.Join(l.WorkTree, name)) {
			t.Errorf("%s was written", name)
		}
	}
}

func TestAFirstCheckoutOfNamesThatDifferOnlyInCaseIsRefusedWhereCaseFolds(t *testing.T) {
	for _, sub := range []string{subPath, ""} {
		t.Run("sub path "+sub, func(t *testing.T) {
			f := newFixture(t)
			f.publish(branchMain, colliding)
			l := f.layout(sub)

			_, err := Open(context.Background(), folding(f, l))

			refusedForCase(t, err)
			wantNotWritten(t, l)
			if exists(filepath.Join(l.GitDir, "config")) {
				t.Error("the Git directory was not cleared after the refusal")
			}
		})
	}
}

func TestAnAdoptionOfNamesThatDifferOnlyInCaseIsRefusedWhereCaseFolds(t *testing.T) {
	f := newFixture(t)
	f.publish(branchMain, colliding)
	l := f.layout(subPath)
	write(t, l, upperName, oneContent)

	_, err := Open(context.Background(), folding(f, l))

	refusedForCase(t, err)
	wantFiles(t, l, map[string]string{upperName: oneContent})
}

// A checkout that an earlier release made is refused at its next start, and nothing of it is removed: it may hold commits
// that were not pushed.
func TestACheckoutThatHoldsSuchNamesAlreadyIsRefusedAndKept(t *testing.T) {
	f := newFixture(t)
	f.publish(branchMain, colliding)
	l := f.layout(subPath)
	if _, err := open(t, f, l, branchMain); err != nil {
		t.Fatalf("the checkout of the earlier release: %v", err)
	}
	head := f.inCheckout(l, "rev-parse", "HEAD")

	_, err := Open(context.Background(), folding(f, l))

	if message := refusedForCase(t, err); !strings.Contains(message, l.GitDir) {
		t.Errorf("message = %q, want it to say how to start again", message)
	}
	wantFiles(t, l, colliding)
	if kept := f.inCheckout(l, "rev-parse", "HEAD"); kept != head {
		t.Errorf("HEAD = %s, want it kept at %s", kept, head)
	}
}

func TestAnUnfinishedCheckoutOfSuchNamesIsNotFinishedWhereCaseFolds(t *testing.T) {
	f := newFixture(t)
	f.publish(branchMain, colliding)
	l := f.layout(subPath)
	beforeCheckout = func() error { return errors.New("the pod was killed") }
	t.Cleanup(func() { beforeCheckout = nil })
	if _, err := open(t, f, l, branchMain); err == nil {
		t.Fatal("the checkout was not cut off")
	}
	beforeCheckout = nil

	_, err := Open(context.Background(), folding(f, l))

	refusedForCase(t, err)
	wantNotWritten(t, l)
}

// With a directory of the repository, the names of that directory are the ones that reach the volume.
func TestOnlyTheNamesOfTheSyncedDirectoryOfTheRepositoryCount(t *testing.T) {
	t.Run("a pair inside it", func(t *testing.T) {
		f := newFixture(t)
		f.publish(branchMain, map[string]string{"app/" + upperName: oneContent, "app/" + mixedName: "two\n"})
		o := folding(f, f.layout(subPath))
		o.Path = "app"

		_, err := Open(context.Background(), o)

		refusedForCase(t, err)
	})
	t.Run("a pair outside it", func(t *testing.T) {
		f := newFixture(t)
		f.publish(branchMain, map[string]string{upperName: oneContent, mixedName: "two\n", "app/notes.txt": "n\n"})
		l := f.layout(subPath)
		o := folding(f, l)
		o.Path = "app"

		if _, err := Open(context.Background(), o); err != nil {
			t.Fatalf("Open = %v, want the directory checked out", err)
		}
		if _, err := os.Stat(filepath.Join(l.WorkTree, "notes.txt")); err != nil {
			t.Error(err)
		}
	})
}

func TestAVolumeThatKeepsCaseChecksOutSuchNames(t *testing.T) {
	f := newFixture(t)
	f.publish(branchMain, colliding)
	l := f.layout(subPath)

	if _, err := open(t, f, l, branchMain); err != nil {
		t.Fatalf("Open = %v", err)
	}
	wantFiles(t, l, colliding)
}
