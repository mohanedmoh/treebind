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

	"github.com/treebind/treebind/internal/agent/layout"
	"github.com/treebind/treebind/internal/agent/owed"
)

// openOwing opens the checkout of an agent that has hooks to tell of the files.
func openOwing(f *fixture, l layout.Layout) (Result, error) {
	o := f.options(l, branchMain)
	o.OweHooks = true
	return Open(context.Background(), o)
}

func wantOwedEverything(t *testing.T, l layout.Layout) {
	t.Helper()
	from, isOwed, err := owed.Read(l.GitDir)
	if err != nil || !isOwed || from != "4b825dc642cb6eb9a060e54bf8d69288fbee4904" {
		t.Errorf("owed from %q, %t, %v, want a run that is owed from the empty tree: the hooks were told of none of the files", from, isOwed, err)
	}
}

func wantNothingOwed(t *testing.T, l layout.Layout) {
	t.Helper()
	if from, isOwed, err := owed.Read(l.GitDir); err != nil || isOwed {
		t.Errorf("owed from %q, %t, %v, want nothing owed", from, isOwed, err)
	}
}

func TestAFirstCheckoutOwesTheHooksItsFilesAndOneThatIsOpenedAgainOwesNothing(t *testing.T) {
	for name, adopt := range map[string]bool{"cloned": false, "adopted": true} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.publish(branchMain, tracked)
			l := f.layout(subPath)
			if adopt {
				for file, content := range tracked {
					write(t, l, file, content)
				}
			}

			got, err := openOwing(f, l)

			if err != nil || (got.Outcome == Adopted) != adopt || got.Warning != "" {
				t.Fatalf("result = %+v, %v, want the checkout with no warning", got, err)
			}
			wantOwedEverything(t, l)

			// The hooks were told, and the pod started again.
			f.inCheckout(l, "update-ref", "-d", owed.Ref)
			if got, err := openOwing(f, l); err != nil || got.Outcome != Reopened {
				t.Fatalf("result = %+v, %v, want Reopened", got, err)
			}
			wantNothingOwed(t, l)
		})
	}
}

func TestAnAgentWithNoHooksOwesNothingForAFirstCheckout(t *testing.T) {
	f := newFixture(t)
	f.publish(branchMain, tracked)
	l := f.layout(subPath)

	if _, err := open(t, f, l, branchMain); err != nil {
		t.Fatal(err)
	}

	wantNothingOwed(t, l)
}

// A repository with no commit has no files to tell of. The pull that brings the first ones owes the run.
func TestAFirstCheckoutOfARepositoryWithNoCommitOwesNothing(t *testing.T) {
	f := newFixture(t)
	l := f.layout(subPath)

	if _, err := openOwing(f, l); err != nil {
		t.Fatal(err)
	}

	wantNothingOwed(t, l)
}

func TestAFirstCheckoutThatWasStoppedIsFinishedAndStillOwesTheHooks(t *testing.T) {
	t.Run("while the files were written", func(t *testing.T) {
		f := newFixture(t)
		f.publish(branchMain, tracked)
		l := f.layout(subPath)
		beforeCheckout = func() error { return errors.New("the pod was killed") }
		t.Cleanup(func() { beforeCheckout = nil })
		if _, err := openOwing(f, l); err == nil {
			t.Fatal("the simulated crash did not stop the checkout")
		}
		beforeCheckout = nil
		wantOwedEverything(t, l)

		if got, err := openOwing(f, l); err != nil || got.Outcome != Cloned {
			t.Fatalf("result = %+v, %v, want Cloned", got, err)
		}

		wantOwedEverything(t, l)
	})
	// An adoption has no marker, so the ref is what is there of it, and it is not somebody else's.
	t.Run("before the branch of an adopted directory was made", func(t *testing.T) {
		f := newFixture(t)
		f.publish(branchMain, tracked)
		l := f.layout(subPath)
		for file, content := range tracked {
			write(t, l, file, content)
		}
		if _, err := openOwing(f, l); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(l.GitDir, "refs", "heads", branchMain)); err != nil {
			t.Fatal(err)
		}

		if got, err := openOwing(f, l); err != nil || got.Outcome != Adopted {
			t.Fatalf("result = %+v, %v, want Adopted", got, err)
		}

		wantOwedEverything(t, l)
	})
}

// What the hooks are owed never holds a checkout back: what cannot be kept is said.
func TestAFirstCheckoutThatCannotKeepWhatIsOwedIsMadeAndSaysSo(t *testing.T) {
	f := newFixture(t)
	f.publish(branchMain, tracked)
	l := f.layout(subPath)
	beforeCheckout = func() error { return errors.New("the pod was killed") }
	t.Cleanup(func() { beforeCheckout = nil })
	if _, err := openOwing(f, l); err == nil {
		t.Fatal("the simulated crash did not stop the checkout")
	}
	beforeCheckout = nil
	ref := filepath.Join(l.GitDir, filepath.FromSlash(owed.Ref))
	if err := os.Remove(ref); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ref, "kept"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := openOwing(f, l)

	if err != nil || got.Outcome != Cloned {
		t.Fatalf("result = %+v, %v, want Cloned", got, err)
	}
	wantFiles(t, l, tracked)
	for _, want := range []string{"the hooks are not told of the files of this checkout", owed.Ref} {
		if !strings.Contains(got.Warning, want) {
			t.Errorf("warning = %q, want it to say %q", got.Warning, want)
		}
	}
}
