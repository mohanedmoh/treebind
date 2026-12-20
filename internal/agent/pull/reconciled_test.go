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
	"fmt"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/git"
)

// The commits of the checkout that a pull moves away from are kept under a ref of their own namespace: the refs of conflicts
// under refs/treebind/local/, which the Conflict check names, and the refs of pulls that only brought the two sides together
// under refs/treebind/reconciled/. Each namespace keeps its own number of refs, so that the pulls that bring two writers of
// different files together, one for each push that loses a race, never push the ref of the last conflict out (docs/adr/0089).

const (
	reconciledDir   = "refs/treebind/reconciled/"
	firstReconciled = reconciledDir + "00000001"
)

// wantReconciledRefs fails the test unless the refs that keep the commits of the checkout after a resolution that was no conflict
// are the ones given.
func (w *world) wantReconciledRefs(t *testing.T, want ...ref) {
	t.Helper()
	if got := w.refsUnder(t, reconciledDir); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("refs that keep the commits of the checkout after a resolution that was no conflict = %v, want %v", got, want)
	}
}

// conflictRound makes a conflict: the application and the repository both change a.json, and the repository wins.
func (w *world) conflictRound(t *testing.T, i int) (local string, got Result) {
	t.Helper()
	local = w.local(t, map[string]string{fileA: fmt.Sprintf("mine %d\n", i)})
	w.f.Publish(branchMain, map[string]string{fileA: fmt.Sprintf("theirs %d\n", i)})
	got, err := w.pull(t)
	if err != nil || got.Outcome != Resolved || got.Resolution == nil || !got.Resolution.Conflicted() {
		t.Fatalf("conflict %d: %+v, %v, want a resolution of a conflict", i, got, err)
	}
	return local, got
}

// reconcileRound makes two sides that each have a commit of other files, which a pull brings together with no conflict.
func (w *world) reconcileRound(t *testing.T, i int) (local string, got Result) {
	t.Helper()
	local = w.local(t, map[string]string{fmt.Sprintf("app-%d.json", i): mine})
	w.f.Publish(branchMain, map[string]string{fmt.Sprintf("remote-%d.json", i): mine})
	got, err := w.pull(t)
	if err != nil || got.Outcome != Resolved || got.Resolution == nil || got.Resolution.Conflicted() {
		t.Fatalf("reconciliation %d: %+v, %v, want two sides brought together with no conflict", i, got, err)
	}
	return local, got
}

func TestPullsThatBringTheSidesTogetherNeverRemoveTheRefOfTheLastConflict(t *testing.T) {
	w := newWorld(t, subPath, resolving(FollowRemote))
	conflicted, resolved := w.conflictRound(t, 0)
	if want := localDir + "00000001"; resolved.Resolution.Local != want {
		t.Fatalf("the conflict kept the commits of the checkout as %q, want %q", resolved.Resolution.Local, want)
	}

	// More pulls that bring the two together than the number of refs that are kept, as two writers of different files make.
	reconciled := make([]ref, 0, DefaultLocalRefs+1)
	for i := range DefaultLocalRefs + 1 {
		local, got := w.reconcileRound(t, i)
		name := fmt.Sprintf("%s%08d", reconciledDir, i+1)
		if got.Resolution.Local != name && i == 0 {
			t.Errorf("the first reconciliation kept the commits of the checkout as %q, want %q", got.Resolution.Local, name)
		}
		reconciled = append(reconciled, ref{name, local})
	}

	if err := w.check("rev-parse", "--verify", "--quiet", resolved.Resolution.Local); err != nil {
		t.Errorf("the ref %s that the Conflict check names is gone after %d pulls with no conflict", resolved.Resolution.Local, DefaultLocalRefs+1)
	}
	w.wantLocalRefs(t, ref{resolved.Resolution.Local, conflicted})
	w.wantReconciledRefs(t, reconciled[1:]...)
	if err := git.VerifyGitDir(w.l.GitDir, w.l.WorkTree); err != nil {
		t.Errorf("the check of the Git directory refuses what the refs of both kinds made: %v", err)
	}
}

func TestEachNamespaceKeepsItsOwnNumberOfRefs(t *testing.T) {
	w := newWorld(t, subPath, resolving(FollowRemote), func(o *Options) { o.LocalRefs = 2 })
	conflicts, reconciled := make([]ref, 0, 3), make([]ref, 0, 3)
	for i := range 3 {
		local, got := w.conflictRound(t, i)
		conflicts = append(conflicts, ref{got.Resolution.Local, local})
		local, got = w.reconcileRound(t, i)
		reconciled = append(reconciled, ref{got.Resolution.Local, local})
	}

	w.wantLocalRefs(t, conflicts[1:]...)
	w.wantReconciledRefs(t, reconciled[1:]...)
	if got := conflicts[2].name; got != localDir+"00000003" {
		t.Errorf("the third conflict kept the commits as %s, want the third ref of conflicts: a reconciliation takes no number of theirs", got)
	}
}

// With followLocal, two sides that hold the same files are brought together by a move to the tip, and the commits of the checkout
// are kept as for followRemote: under the namespace of the pulls with no conflict.
func TestFollowLocalKeepsTheCommitsOfTwoSidesWithTheSameFilesUnderTheReconciledRefs(t *testing.T) {
	w := newWorld(t, subPath, resolving(FollowLocal))
	local := w.local(t, map[string]string{fileB: bChanged})
	w.f.Publish(branchMain, map[string]string{fileB: bChanged})

	got, err := w.pull(t)

	if err != nil || got.Outcome != Resolved || got.Resolution == nil || got.Resolution.Commit != "" {
		t.Fatalf("result = %+v, %v, want the checkout moved to the tip with no commit", got, err)
	}
	if got.Resolution.Local != firstReconciled {
		t.Errorf("the commits of the checkout are kept as %q, want %q", got.Resolution.Local, firstReconciled)
	}
	w.wantLocalRefs(t)
	w.wantReconciledRefs(t, ref{firstReconciled, local})
}
