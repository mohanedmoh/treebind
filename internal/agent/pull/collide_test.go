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
	"path/filepath"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/gittest"
)

// upperA is a name that differs from fileA only in case.
const upperA = "A.json"

// foldingCase makes the Puller that of a volume that folds case. The tests run on one that does not, so that what is written is
// seen.
func foldingCase(o *Options) { o.FoldsCase = true }

func TestAPullThatBringsInNamesThatDifferOnlyInCaseIsRefusedWhereCaseFolds(t *testing.T) {
	eachLayout(t, func(t *testing.T, sub string) {
		w := newWorld(t, sub, foldingCase)
		w.f.Publish(branchMain, map[string]string{upperA: contentC})

		_, err := w.pull(t)

		got := errorOf(t, err, ReasonCaseCollision)
		if !strings.Contains(got.Message, `"`+upperA+`"`) || !strings.Contains(got.Message, `"`+fileA+`"`) {
			t.Errorf("message = %q, want both names", got.Message)
		}
		if w.head() != w.tip {
			t.Errorf("HEAD = %s, want the checkout where it was, at %s", w.head(), w.tip)
		}
		wantFiles(t, w, map[string]string{fileA: contentA, upperA: ""})
		if gittest.Exists(filepath.Join(w.l.StateDir, journalName)) {
			t.Error("a journal was written for an update that was refused")
		}
	})
}

func TestAResolutionThatWouldMakeSuchNamesIsRefusedWhereCaseFolds(t *testing.T) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		t.Run(string(policy), func(t *testing.T) {
			w := newWorld(t, subPath, resolving(policy), foldingCase)
			local := w.local(t, map[string]string{"new.txt": mine})
			w.f.Publish(branchMain, map[string]string{"New.txt": contentC})

			_, err := w.pull(t)

			wantReason(t, err, ReasonCaseCollision)
			if w.head() != local {
				t.Errorf("HEAD = %s, want the commit of the application kept, %s", w.head(), local)
			}
			wantFiles(t, w, map[string]string{"new.txt": mine, "New.txt": ""})
			// A refusal comes back at every pull, so nothing is written for it that would pile up or push out an older ref.
			if refs := w.f.InCheckout(w.l, "for-each-ref", localPrefix); refs != "" {
				t.Errorf("a ref of the commits of the checkout was made:\n%s", refs)
			}
		})
	}
}

func TestAVolumeThatKeepsCasePullsSuchNames(t *testing.T) {
	w := newWorld(t, subPath)
	w.f.Publish(branchMain, map[string]string{upperA: contentC})

	if got, err := w.pull(t); err != nil || got.Outcome != Advanced {
		t.Fatalf("result = %+v, %v, want Advanced", got, err)
	}
	wantFiles(t, w, map[string]string{fileA: contentA, upperA: contentC})
}

// A release without the check can have left an update half applied that brings such a pair in. Undoing it would remove the file
// that the volume holds for both names, and the next scan would commit that: the journal stays, and nothing is committed.
func TestACutOffUpdateThatBringsInSuchNamesIsNotUndoneWhereCaseFolds(t *testing.T) {
	w := newWorld(t, subPath, foldingCase)
	tip := w.f.Publish(branchMain, map[string]string{upperA: contentC})
	// The pull that is refused fetches the update.
	_, err := w.pull(t)
	wantReason(t, err, ReasonCaseCollision)
	gittest.Write(t, w.l, upperA, contentC)
	if err := w.puller.writeJournal(w.tip, tip); err != nil {
		t.Fatal(err)
	}

	_, err = w.pull(t)

	got := errorOf(t, err, ReasonCaseCollision)
	if !strings.Contains(got.Message, "empty "+w.l.GitDir) {
		t.Errorf("message = %q, want it to say how to start again", got.Message)
	}
	wantFiles(t, w, map[string]string{fileA: contentA, upperA: contentC})
	if !gittest.Exists(filepath.Join(w.l.StateDir, journalName)) {
		t.Error("the journal was removed, so the commits are no longer deferred")
	}
}

func TestARefusedPullOfAVolumeThatCouldNotBeMeasuredSaysToRestart(t *testing.T) {
	w := newWorld(t, subPath, foldingCase, func(o *Options) { o.CaseUnknown = true })
	w.f.Publish(branchMain, map[string]string{upperA: contentC})

	_, err := w.pull(t)

	if got := errorOf(t, err, ReasonCaseCollision); !strings.Contains(got.Message, "restart the sync pod") {
		t.Errorf("message = %q, want it to say to restart the pod", got.Message)
	}
}
