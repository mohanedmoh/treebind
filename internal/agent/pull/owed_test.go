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
	"fmt"
	"maps"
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
func (w *world) wantOwed(t *testing.T, from, to string, files ...string) {
	t.Helper()
	got, isOwed, err := w.puller.Owed(context.Background())
	if err != nil || !isOwed {
		t.Fatalf("Owed = %+v, %t, %v, want a run that is owed", got, isOwed, err)
	}
	slices.Sort(got.Changed)
	if got.From != from || got.To != to || !slices.Equal(got.Changed, files) {
		t.Errorf("owed %+v, want it from %q to %q with the files %v", got, from, to, files)
	}
}

// wantNothingOwed fails the test if a run is owed, or if the record of one is left when none is.
func (w *world) wantNothingOwed(t *testing.T) {
	t.Helper()
	if got, isOwed, err := w.puller.Owed(context.Background()); err != nil || isOwed {
		t.Errorf("Owed = %+v, %t, %v, want nothing owed", got, isOwed, err)
	}
	w.wantNoRecord(t)
}

func (w *world) wantNoRecord(t *testing.T) {
	t.Helper()
	if run, isOwed, err := owed.Read(w.l.StateDir); err != nil || isOwed || w.puller.Waiting() {
		t.Errorf("the record says %+v, %t, %v, and Waiting = %t, want none", run, isOwed, err, w.puller.Waiting())
	}
}

// tell is a run of the hooks that fails: the agent keeps that it was made, and the run stays owed.
func (w *world) tell(t *testing.T) Owed {
	t.Helper()
	got, isOwed, err := w.puller.Owed(context.Background())
	if err != nil || !isOwed {
		t.Fatalf("Owed = %+v, %t, %v, want a run that is owed", got, isOwed, err)
	}
	if err := w.puller.Telling(got.To); err != nil {
		t.Fatal(err)
	}
	return got
}

func (w *world) pulled(t *testing.T) {
	t.Helper()
	if _, err := w.pull(t); err != nil {
		t.Fatal(err)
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
	const inside = "panels/cpu.json"
	files := maps.Clone(versionOne)
	files[inside] = contentA
	tip := f.Publish(branchMain, files)
	if _, err := w.pull(t); err != nil {
		t.Fatal(err)
	}

	w.wantOwed(t, "", tip, fileA, fileB, inside)
}

// Git wrote nothing, so there is nothing to tell, and a pull that is refused at every interval leaves nothing behind.
func TestAPullThatGitRefusedOwesNothingNewAndKeepsWhatWasOwed(t *testing.T) {
	w := newWorld(t, subPath, owing)
	gittest.Write(t, w.l, fileA, edited)
	w.f.Publish(branchMain, map[string]string{fileA: aChanged})
	_, err := w.pull(t)
	wantReason(t, err, ReasonBlocked)
	w.wantNoRecord(t)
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

// The merge was killed, and may have written some of its files. Nothing is told of them until the update is put right. Then the checkout is
// where it was, and the application may have started meanwhile and read what was there.
func TestAnUpdateThatWasCutOffIsToldOnceItIsPutRight(t *testing.T) {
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
	if w.puller.Waiting() {
		t.Error("a run is waiting, want none that can be made while the files may be half written")
	}
	if _, err := w.puller.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}

	if got, isOwed, err := w.puller.Owed(context.Background()); err != nil || !isOwed || got.From != w.tip || got.To != w.tip || got.Changed != nil {
		t.Errorf("owed %+v, %t, %v, want a run about every file at %s", got, isOwed, err, w.tip)
	}
}

// The files of an update that was cut off are on the claim for as long as no agent runs, and an application that starts in that time reads
// them. When they are taken back before the next pull, nothing differs from the start of the run, and it still has them.
func TestAChangeThatWasCutOffAndIsTakenBackIsOwed(t *testing.T) {
	for name, stop := range map[string]func(t *testing.T) func(*Options){
		"before it had finished": func(t *testing.T) func(*Options) {
			return func(o *Options) { o.Git.Git, o.Git.Cgroup = gittest.KilledForMemoryAt(t, "merge", "", "") }
		},
		"after it had finished": func(t *testing.T) func(*Options) {
			return func(o *Options) { o.Git.Git = killedAfter(t, "merge") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, subPath, owing)
			w.f.Publish(branchMain, map[string]string{fileA: aChanged})
			whole := w.puller
			w.puller = puller(t, w.f, w.l, owing, stop(t))
			if _, err := w.pull(t); err == nil {
				t.Fatal("the merge was not killed")
			}
			w.puller = whole
			back := w.f.Publish(branchMain, map[string]string{fileA: contentA})

			w.pulled(t)

			if got, isOwed, err := w.puller.Owed(context.Background()); err != nil || !isOwed || got.To != back || got.Changed != nil {
				t.Errorf("owed %+v, %t, %v, want a run about every file at %s", got, isOwed, err, back)
			}
		})
	}
}

// What cannot be told apart is told as everything: the application reads its files once too often, and not once too few.
func TestARunWhoseStartCannotBeReadIsOfEveryFile(t *testing.T) {
	for name, content := range map[string]string{"an empty file": "", "a commit that is gone": `{"version":1,"from":"` + notThere + `"}`} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, subPath, owing)
			if err := os.WriteFile(filepath.Join(w.l.StateDir, owed.Name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			// It holds back no pull, which fetches and packs with the file there.
			tip := w.f.Publish(branchMain, map[string]string{fileA: aChanged})
			if got, err := w.pull(t); err != nil || got.Outcome != Advanced || got.Warning != "" {
				t.Fatalf("result = %+v, %v, want Advanced with no warning", got, err)
			}

			got, isOwed, err := w.puller.Owed(context.Background())

			if err != nil || !isOwed || got.From != "" || got.To != tip || got.Changed != nil {
				t.Errorf("Owed = %+v, %t, %v, want a run to %s with no start and no list", got, isOwed, err, tip)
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
	w.f.Publish(branchMain, map[string]string{fileOutside: edited})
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

// The application is told the commit that its files are of as the Git host knows it: not a commit of its own files that is not sent, nor the
// snapshot of a directory, which no other checkout has.
func TestARunNamesTheCommitOfTheGitHost(t *testing.T) {
	commitOf := func(t *testing.T, w *world) string {
		t.Helper()
		got, isOwed, err := w.puller.Owed(context.Background())
		if err != nil || !isOwed {
			t.Fatalf("Owed = %+v, %t, %v, want a run that is owed", got, isOwed, err)
		}
		return got.Commit
	}
	t.Run("the tip that was pulled", func(t *testing.T) {
		w := newWorld(t, subPath, owing)
		tip := w.f.Publish(branchMain, map[string]string{fileA: aChanged})
		w.pulled(t)
		if got := commitOf(t, w); got != tip {
			t.Errorf("commit = %s, want %s", got, tip)
		}
	})
	t.Run("under a commit of the application", func(t *testing.T) {
		w := newWorld(t, subPath, resolving(FollowRemote), owing)
		tip := w.f.Publish(branchMain, map[string]string{fileA: aChanged})
		w.pulled(t)
		w.local(t, map[string]string{fileB: mine})
		if got := commitOf(t, w); got != tip {
			t.Errorf("commit = %s, want %s and not the one that is not sent", got, tip)
		}
	})
	t.Run("in the resolution of a conflict", func(t *testing.T) {
		w := newWorld(t, subPath, resolving(FollowLocal), owing)
		w.local(t, map[string]string{fileA: mine})
		tip := w.f.Publish(branchMain, map[string]string{fileA: aChanged, fileC: contentC})
		w.pulled(t)
		if got := commitOf(t, w); got != tip {
			t.Errorf("commit = %s, want %s", got, tip)
		}
	})
	t.Run("and not one that was fetched and is not applied", func(t *testing.T) {
		w := newWorld(t, subPath, owing)
		tip := w.f.Publish(branchMain, map[string]string{fileA: aChanged})
		w.pulled(t)
		gittest.Write(t, w.l, fileB, mine)
		later := w.f.Publish(branchMain, map[string]string{fileB: "of the host\n"})
		if _, err := w.pull(t); err == nil {
			t.Fatal("the pull wrote over an edit of the application")
		}
		if got := commitOf(t, w); got != tip {
			t.Errorf("commit = %s, want %s, which the files are of, and not %s", got, tip, later)
		}
	})
	t.Run("of a directory", func(t *testing.T) {
		w := newDirectoryWorld(t, subPath)
		w.puller = puller(t, w.f, w.l, owing, func(o *Options) { o.Path = dirPath })
		tip := w.f.Publish(branchMain, map[string]string{dirPath + "/" + fileA: aChanged})
		w.pulled(t)
		if got := commitOf(t, w.world); got != tip {
			t.Errorf("commit = %s, want %s, which has the directory", got, tip)
		}
	})
}

func TestAnAgentWithNoHooksKeepsNoRecord(t *testing.T) {
	w := newWorld(t, subPath)
	w.f.Publish(branchMain, map[string]string{fileA: aChanged})

	if _, err := w.pull(t); err != nil {
		t.Fatal(err)
	}

	w.wantNothingOwed(t)
}

// A record that cannot be written is the loss of a call to the application, and an update that is not applied is the loss of the sync.
func TestAPullThatCannotKeepWhatIsOwedIsAppliedAndSaysSo(t *testing.T) {
	w := newWorld(t, subPath, owing)
	if err := os.Mkdir(filepath.Join(w.l.StateDir, owed.Name), 0o755); err != nil {
		t.Fatal(err)
	}
	tip := w.f.Publish(branchMain, map[string]string{fileA: aChanged})

	got, err := w.pull(t)

	if err != nil || got.Outcome != Advanced || w.head() != tip {
		t.Fatalf("result = %+v, %v, want Advanced", got, err)
	}
	for _, want := range []string{"the hooks are not told of this update", owed.Name} {
		if !strings.Contains(got.Warning, want) {
			t.Errorf("warning = %q, want it to say %q", got.Warning, want)
		}
	}
}

// The application read the files of a commit when the run for it failed, as one that answers with an error because the files are bad.
// What brings the files back to where they were is what it has to be told of.
func TestAChangeThatIsTakenBackAfterARunThatFailedIsStillOwed(t *testing.T) {
	bad := map[string]string{fileA: aChanged, fileB: bChanged}
	good := map[string]string{fileA: contentA, fileB: contentB}
	for name, back := range map[string]func(t *testing.T, w *world){
		"by a pull":    func(t *testing.T, w *world) { w.f.Publish(branchMain, good); w.pulled(t) },
		"on the claim": func(t *testing.T, w *world) { w.local(t, good) },
		"in part":      func(t *testing.T, w *world) { w.f.Publish(branchMain, map[string]string{fileA: contentA}); w.pulled(t) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, subPath, resolving(FollowRemote), owing)
			w.f.Publish(branchMain, bad)
			w.pulled(t)
			if got := w.tell(t); len(got.Changed) != 2 {
				t.Fatalf("the hooks were told of %v, want both files", got.Changed)
			}
			// The next try of the same run has the same list.
			if got := w.tell(t); len(got.Changed) != 2 {
				t.Fatalf("the hooks were told of %v at the second try, want both files", got.Changed)
			}

			back(t, w)

			for _, when := range []string{"at first", "at the next try", "after a restart"} {
				if when == "after a restart" {
					w.puller = puller(t, w.f, w.l, resolving(FollowRemote), owing)
				}
				if !w.puller.Waiting() {
					t.Errorf("%s: no run is waiting", when)
				}
				if got := w.tell(t); got.From != w.tip || got.To != w.head() || got.Changed != nil {
					t.Errorf("%s: owed %+v, want it to %s, and about every file", when, got, w.head())
				}
			}
			w.told(t)
			w.wantNothingOwed(t)
		})
	}
}

// A change that is taken back before the hooks were run for it is none.
func TestAChangeThatIsTakenBackBeforeARunIsNotOwed(t *testing.T) {
	w := newWorld(t, subPath, owing)
	w.f.Publish(branchMain, map[string]string{fileA: aChanged})
	w.pulled(t)
	w.f.Publish(branchMain, map[string]string{fileA: contentA})
	w.pulled(t)

	w.wantNothingOwed(t)
}

// Git moved the branch and was killed before it said so. The pull failed, and the update had finished.
func TestAnUpdateThatFinishedInAPullThatFailedIsOwed(t *testing.T) {
	w := newWorld(t, subPath, owing)
	tip := w.f.Publish(branchMain, map[string]string{fileA: aChanged})
	whole := w.puller
	w.puller = puller(t, w.f, w.l, owing, func(o *Options) { o.Git.Git = killedAfter(t, "merge") })
	if _, err := w.pull(t); err == nil {
		t.Fatal("the merge was not killed")
	}
	w.puller = whole
	if _, err := w.puller.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}

	if !w.puller.Waiting() {
		t.Error("no run is waiting, want the one of the update that had finished")
	}
	w.wantOwed(t, w.tip, tip, fileA)
}

// killedAfter is a Git that ends as one that was killed, once a command of the name has done its work.
func killedAfter(t *testing.T, command string) string {
	t.Helper()
	name := filepath.Join(gittest.TempDir(t), "git")
	script := fmt.Sprintf("#!/bin/sh\nfor arg in \"$@\"; do\n  if [ \"$arg\" = %s ]; then '%s' \"$@\"; kill -9 $$; fi\ndone\nexec '%s' \"$@\"\n",
		command, gittest.Binary(t), gittest.Binary(t))
	if err := os.WriteFile(name, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return name
}

// Only the holder of the writer lock writes on the volume.
func TestAnUpdateWithoutTheWriterLockOwesNothing(t *testing.T) {
	w := newWorld(t, subPath, owing, func(o *Options) { o.Fence = func(context.Context) error { return errors.New("the lock is lost") } })
	w.f.Publish(branchMain, map[string]string{fileA: aChanged})

	_, err := w.pull(t)

	wantReason(t, err, ReasonRefused)
	w.wantNoRecord(t)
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
