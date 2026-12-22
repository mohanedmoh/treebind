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

package pull

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/treebind/treebind/internal/agent/checkout"
	"github.com/treebind/treebind/internal/agent/gittest"
	"github.com/treebind/treebind/internal/agent/owed"
)

// notThere is the id of an object that no repository of the tests has.
const notThere = "1111111111111111111111111111111111111111"

// owing is the option of an agent that has hooks.
func owing(o *Options) { o.OweHooks = true }

// wantOwed fails the test unless a run is owed, from and to the commits and of exactly the files.
func (w *world) wantOwed(t *testing.T, from, to string, files ...string) Owed {
	t.Helper()
	got, isOwed, err := w.puller.Owed(context.Background())
	if err != nil || !isOwed {
		t.Fatalf("Owed = %+v, %t, %v, want a run that is owed", got, isOwed, err)
	}
	slices.Sort(got.Changed)
	if got.From != from || got.To != to || !slices.Equal(got.Changed, files) {
		t.Errorf("owed %+v, want it from %q to %q with the files %v", got, from, to, files)
	}
	return got
}

// wantNothingOwed fails the test if a run is owed, or if the ref of one is left when none is.
func (w *world) wantNothingOwed(t *testing.T) {
	t.Helper()
	if got, isOwed, err := w.puller.Owed(context.Background()); err != nil || isOwed {
		t.Errorf("Owed = %+v, %t, %v, want nothing owed", got, isOwed, err)
	}
	if from, isOwed, err := owed.Read(w.l.GitDir); err != nil || isOwed {
		t.Errorf("the ref is at %q, %t, %v, want none when nothing is owed", from, isOwed, err)
	}
}

func (w *world) told(t *testing.T) {
	t.Helper()
	if err := w.puller.Told(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAPullOwesTheHooksTheFilesThatItChangedAddedAndRemoved(t *testing.T) {
	eachLayout(t, func(t *testing.T, sub string) {
		w := newWorldOf(t, sub, map[string]string{fileA: contentA, fileB: contentB, fileC: contentC}, owing)
		w.wantNothingOwed(t)
		// An empty content removes the file.
		tip := w.f.Publish(branchMain, map[string]string{fileA: aChanged, fileB: "", fileInDir: contentC})
		if got, err := w.pull(t); err != nil || got.Outcome != Advanced || got.Warning != "" {
			t.Fatalf("result = %+v, %v, want Advanced with no warning", got, err)
		}

		w.wantOwed(t, w.tip, tip, fileA, fileB, fileInDir)

		w.told(t)
		w.wantNothingOwed(t)
		if _, err := w.pull(t); err != nil {
			t.Fatal(err)
		}
		w.wantNothingOwed(t)
	})
}

// The hooks missed the first of the two, so what they are told begins there.
func TestTwoPullsThatTheHooksWereNotToldOfAreOneRun(t *testing.T) {
	w := newWorld(t, subPath, owing)
	w.f.Publish(branchMain, map[string]string{fileA: aChanged})
	if _, err := w.pull(t); err != nil {
		t.Fatal(err)
	}
	tip := w.f.Publish(branchMain, map[string]string{fileB: bChanged})
	if _, err := w.pull(t); err != nil {
		t.Fatal(err)
	}

	w.wantOwed(t, w.tip, tip, fileA, fileB)
}

// A Puller that was made after the pull is the one of an agent that started again.
func TestAnAgentThatStartedAgainOwesWhatTheOneBeforeItOwed(t *testing.T) {
	w := newWorld(t, subPath, owing)
	tip := w.f.Publish(branchMain, map[string]string{fileA: aChanged})
	if _, err := w.pull(t); err != nil {
		t.Fatal(err)
	}

	w.puller = puller(t, w.f, w.l, owing)

	w.wantOwed(t, w.tip, tip, fileA)
}

// A pull request of the agent's own that was squashed: the branch has another commit with the files that the claim has.
func TestAPullThatChangesNoFileOwesNothing(t *testing.T) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		t.Run(string(policy), func(t *testing.T) {
			w := newWorld(t, subPath, resolving(policy), owing)
			w.local(t, map[string]string{fileA: aChanged})
			w.f.Publish(branchMain, map[string]string{fileA: aChanged})

			if _, err := w.pull(t); err != nil {
				t.Fatal(err)
			}

			w.wantNothingOwed(t)
		})
	}
}

func TestACommitOfTheApplicationsOwnFilesOwesNothing(t *testing.T) {
	w := newWorld(t, subPath, resolving(FollowRemote), owing)
	w.local(t, map[string]string{fileA: mine})

	if got, err := w.pull(t); err != nil || got.Outcome != Ahead {
		t.Fatalf("result = %+v, %v, want Ahead", got, err)
	}

	w.wantNothingOwed(t)
}

// Both sides changed a file and each changed one that the other did not. The application is told of what changed on its claim, and
// not of what stayed as it wrote it.
func TestAConflictOwesOnlyTheFilesThatChangedOnTheClaim(t *testing.T) {
	for policy, want := range map[Policy][]string{FollowRemote: {fileA, fileC}, FollowLocal: {fileC}} {
		t.Run(string(policy), func(t *testing.T) {
			w := newWorld(t, subPath, resolving(policy), owing)
			local := w.local(t, map[string]string{fileA: mine, fileB: bChanged})
			w.f.Publish(branchMain, map[string]string{fileA: aChanged, fileC: contentC})

			got, err := w.pull(t)
			if err != nil || got.Outcome != Resolved {
				t.Fatalf("result = %+v, %v, want Resolved", got, err)
			}

			w.wantOwed(t, local, w.head(), want...)
		})
	}
}

func TestThePullThatBringsTheFirstCommitOwesEveryFile(t *testing.T) {
	f := gittest.New(t)
	w := &world{f: f, l: f.Layout(subPath)}
	if made, err := checkout.Open(context.Background(), f.CheckoutOptions(w.l, branchMain)); err != nil || made.Commit != "" {
		t.Fatalf("checkout = %+v, %v, want one with no commit", made, err)
	}
	w.puller = puller(t, f, w.l, owing)
	tip := f.Publish(branchMain, versionOne)
	if _, err := w.pull(t); err != nil {
		t.Fatal(err)
	}

	w.wantOwed(t, "", tip, fileA, fileB)
}

// Git wrote nothing, so there is nothing to tell, and a pull that is refused at every interval leaves nothing behind.
func TestAPullThatGitRefusedOwesNothingNewAndKeepsWhatWasOwed(t *testing.T) {
	w := newWorld(t, subPath, owing)
	gittest.Write(t, w.l, fileA, edited)
	w.f.Publish(branchMain, map[string]string{fileA: aChanged})
	_, err := w.pull(t)
	wantReason(t, err, ReasonBlocked)
	if from, isOwed, err := owed.Read(w.l.GitDir); err != nil || isOwed {
		t.Errorf("the ref is at %q, %t, %v, want none after a pull that wrote nothing", from, isOwed, err)
	}
	gittest.Write(t, w.l, fileA, contentA)
	second, err := w.pull(t)
	if err != nil {
		t.Fatal(err)
	}

	gittest.Write(t, w.l, fileB, edited)
	w.f.Publish(branchMain, map[string]string{fileB: bChanged})
	_, err = w.pull(t)
	wantReason(t, err, ReasonBlocked)

	w.wantOwed(t, w.tip, second.To, fileA)
}

// The merge was killed, and may have written some of its files. Nothing is told of them until the update is put right, and then
// the checkout is where it was.
func TestAnUpdateThatWasCutOffOwesNothingOnceItIsPutRight(t *testing.T) {
	w := newWorld(t, subPath, owing)
	w.f.Publish(branchMain, map[string]string{fileA: aChanged})
	whole := w.puller
	w.puller = puller(t, w.f, w.l, owing, func(o *Options) {
		o.Git.Git, o.Git.Cgroup = gittest.KilledForMemoryAt(t, "merge", "", "")
	})
	if _, err := w.pull(t); err == nil {
		t.Fatal("the merge was not killed")
	}
	w.puller = whole

	if got, isOwed, err := w.puller.Owed(context.Background()); err == nil {
		t.Errorf("Owed = %+v, %t, nil, want an error while the files may be half written", got, isOwed)
	}
	if _, err := w.puller.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}

	w.wantNothingOwed(t)
}

// What cannot be told apart is told as everything: the application reads its files once too often, and not once too few.
func TestARunWhoseStartCannotBeReadIsOfEveryFile(t *testing.T) {
	for name, content := range map[string]string{"an empty file": "", "an object that is gone": notThere + "\n"} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, subPath, owing)
			ref := filepath.Join(w.l.GitDir, filepath.FromSlash(owed.Ref))
			if err := os.MkdirAll(filepath.Dir(ref), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(ref, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}

			got, isOwed, err := w.puller.Owed(context.Background())

			if err != nil || !isOwed || got.From != "" || got.To != w.tip || got.Changed != nil {
				t.Errorf("Owed = %+v, %t, %v, want a run to %s with no start and no list", got, isOwed, err, w.tip)
			}
			w.told(t)
			w.wantNothingOwed(t)
		})
	}
}

// Too many names for one answer of Git are not told as a few: the application takes it that every file may have changed.
func TestARunOfMoreFilesThanCanBeListedHasNoList(t *testing.T) {
	w := newWorld(t, subPath, owing)
	tip := w.f.Publish(branchMain, map[string]string{strings.Repeat("long", 50) + ".json": contentC})
	if _, err := w.pull(t); err != nil {
		t.Fatal(err)
	}
	w.puller = puller(t, w.f, w.l, owing, func(o *Options) { o.Git.MaxOutput = 100 })

	got, isOwed, err := w.puller.Owed(context.Background())

	if err != nil || !isOwed || got.From != w.tip || got.To != tip || got.Changed != nil {
		t.Errorf("Owed = %+v, %t, %v, want a run from %s to %s with no list", got, isOwed, err, w.tip, tip)
	}
}

// The names are the ones of the synced directory, which is what the application reads.
func TestAPullOfADirectoryOwesTheNamesInTheSyncedDirectory(t *testing.T) {
	w := newDirectoryWorld(t, subPath)
	w.puller = puller(t, w.f, w.l, owing, func(o *Options) { o.Path = dirPath })
	before := w.head()
	w.f.Publish(branchMain, map[string]string{fileOutside: "changed\n"})
	if _, err := w.pull(t); err != nil {
		t.Fatal(err)
	}
	w.wantNothingOwed(t)
	w.f.Publish(branchMain, map[string]string{dirPath + "/" + fileA: aChanged, fileOutside: "again\n"})
	if _, err := w.pull(t); err != nil {
		t.Fatal(err)
	}

	w.wantOwed(t, before, w.head(), fileA)
}

func TestAnAgentWithNoHooksKeepsNoRef(t *testing.T) {
	w := newWorld(t, subPath)
	w.f.Publish(branchMain, map[string]string{fileA: aChanged})

	if _, err := w.pull(t); err != nil {
		t.Fatal(err)
	}

	w.wantNothingOwed(t)
}

// A ref that cannot be written is the loss of a call to the application, and an update that is not applied is the loss of the sync.
func TestAPullThatCannotKeepWhatIsOwedIsAppliedAndSaysSo(t *testing.T) {
	w := newWorld(t, subPath, owing)
	if err := os.MkdirAll(filepath.Join(w.l.GitDir, filepath.FromSlash(owed.Ref), "kept"), 0o755); err != nil {
		t.Fatal(err)
	}
	tip := w.f.Publish(branchMain, map[string]string{fileA: aChanged})

	got, err := w.pull(t)

	if err != nil || got.Outcome != Advanced || w.head() != tip {
		t.Fatalf("result = %+v, %v, want Advanced", got, err)
	}
	for _, want := range []string{"the hooks are not told of this update", owed.Ref} {
		if !strings.Contains(got.Warning, want) {
			t.Errorf("warning = %q, want it to say %q", got.Warning, want)
		}
	}
}

func TestNothingIsForgottenWithoutTheWriterLock(t *testing.T) {
	lost := errors.New("the lock is lost")
	var fence error
	w := newWorld(t, subPath, owing, func(o *Options) { o.Fence = func(context.Context) error { return fence } })
	tip := w.f.Publish(branchMain, map[string]string{fileA: aChanged})
	if _, err := w.pull(t); err != nil {
		t.Fatal(err)
	}
	fence = lost

	if err := w.puller.Told(context.Background()); !errors.Is(err, lost) {
		t.Errorf("Told = %v, want the refusal of the lock", err)
	}

	w.wantOwed(t, w.tip, tip, fileA)
}
