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

package push

import (
	"context"
	"fmt"
	"testing"

	"github.com/treebind/treebind/internal/agent/pullrequest"
)

// The agent finds the comparison of the pusher by the shape of its method, so a change of the method would turn it off with no error:
// this does not compile when it changes.
var _ pullrequest.SameChange = (*Pusher)(nil).SameChange

// A pull request that a person closed is closed for a change and not for a commit, and the commits are made again with other names when
// the followed branch moves and a resolution puts the changes of the volume on its new tip. SameChange says whether two heads carry the
// same change over the followed branch (#62, docs/adr/0082).

const (
	upstreamFile = "upstream.json"
	ownFile      = "own.json"
	mineContent  = "mine\n"
)

// moveFollowed publishes a commit to the followed branch of the repository, and takes it as the tip that the checkout last knew, as a
// pull does.
func (w *world) moveFollowed() {
	w.t.Helper()
	w.f.Publish(branchMain, map[string]string{upstreamFile: "moved\n"})
	w.f.InCheckout(w.l, "fetch", "-q", w.f.Bare, "+refs/heads/"+branchMain+":"+remotePrefix+branchMain)
}

// again makes the commits of the checkout again on the tip that the checkout knows, as a resolution that follows the repository does,
// with the files that it is given, and returns the new head.
func (w *world) again(files map[string]string) string {
	w.t.Helper()
	w.f.InCheckout(w.l, "reset", "-q", "--hard", remotePrefix+branchMain)
	for name, content := range files {
		w.commit(name, content)
	}
	return w.head()
}

func (w *world) same(closedHead, head string) (bool, error) {
	w.t.Helper()
	return w.pusher.SameChange(context.Background(), closedHead, head)
}

func TestTheSameChangeOnAHeadThatWasMadeAgainIsTheSameChange(t *testing.T) {
	w := ownWorld(t)
	closed := w.commit(ownFile, mineContent)
	w.mustPush()
	w.moveFollowed()
	rewritten := w.again(map[string]string{ownFile: mineContent})
	if rewritten == closed {
		t.Fatal("the test needs a head with another name")
	}

	got, err := w.same(closed, rewritten)

	if err != nil || !got {
		t.Errorf("SameChange = %t, %v, want the same change: the file is the same, on a tip that moved", got, err)
	}
}

func TestTheSameChangeInAMergeThatFollowsTheVolumeIsTheSameChange(t *testing.T) {
	w := ownWorld(t)
	closed := w.commit(ownFile, mineContent)
	w.mustPush()
	w.moveFollowed()
	w.f.InCheckout(w.l, "merge", "-q", "--no-edit", remotePrefix+branchMain)
	merged := w.head()

	got, err := w.same(closed, merged)

	if err != nil || !got {
		t.Errorf("SameChange = %t, %v, want the same change: a merge of the new tip carries the file as it was", got, err)
	}
}

func TestAnotherChangeIsNotTheSameChange(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"another content":       {ownFile: "changed my mind\n"},
		"one more file":         {ownFile: mineContent, "more.json": "x\n"},
		"one file less":         {"unrelated.json": "x\n"},
		"the same file renamed": {"renamed.json": mineContent},
	} {
		t.Run(name, func(t *testing.T) {
			w := ownWorld(t)
			closed := w.commit(ownFile, mineContent)
			w.mustPush()
			w.moveFollowed()
			other := w.again(files)

			got, err := w.same(closed, other)

			if err != nil || got {
				t.Errorf("SameChange = %t, %v, want another change", got, err)
			}
		})
	}
}

func TestTheSameContentWithAnotherModeIsNotTheSameChange(t *testing.T) {
	w := ownWorld(t)
	closed := w.commit(ownFile, mineContent)
	w.mustPush()
	w.moveFollowed()
	w.again(map[string]string{ownFile: mineContent})
	w.f.InCheckout(w.l, "update-index", "--chmod=+x", ownFile)
	w.f.InCheckout(w.l, "commit", "-q", "--amend", "--no-edit")

	got, err := w.same(closed, w.head())

	if err != nil || got {
		t.Errorf("SameChange = %t, %v, want another change: the file is executable now", got, err)
	}
}

// The change of a pull request can have more files than the agent holds of the output of a command.
func TestTheSameChangeIsToldForMoreFilesThanTheOutputOfACommandHolds(t *testing.T) {
	files := map[string]string{}
	for i := range 20 {
		files[fmt.Sprintf("file-%02d.json", i)] = mineContent
	}
	w := ownWorld(t, func(o *Options) { o.Git.MaxOutput = 1000 })
	closed := w.again(files)
	w.moveFollowed()
	rewritten := w.again(files)
	if got, err := w.same(closed, rewritten); err != nil || !got {
		t.Errorf("SameChange = %t, %v, want the same change", got, err)
	}
	files["file-19.json"] = "changed my mind\n"
	if got, err := w.same(closed, w.again(files)); err != nil || got {
		t.Errorf("SameChange = %t, %v, want another change: the last file has other content", got, err)
	}
}

// The pull request added a file, and one for the same content would now change the file that the followed branch has.
func TestAChangeOfAFileThatTheFollowedBranchMadeIsNotTheSameChange(t *testing.T) {
	w := ownWorld(t)
	closed := w.commit(ownFile, mineContent)
	w.mustPush()
	w.f.Publish(branchMain, map[string]string{ownFile: "of the followed branch\n"})
	w.f.InCheckout(w.l, "fetch", "-q", w.f.Bare, "+refs/heads/"+branchMain+":"+remotePrefix+branchMain)

	got, err := w.same(closed, w.again(map[string]string{ownFile: mineContent}))

	if err != nil || got {
		t.Errorf("SameChange = %t, %v, want another change: it replaces the content of the followed branch", got, err)
	}
}

// A change that the followed branch took in the meantime is no longer one that the pull request would carry.
func TestAChangeThatTheFollowedBranchTookIsNotTheSameChange(t *testing.T) {
	w := ownWorld(t)
	closed := w.commit(ownFile, mineContent)
	w.mustPush()
	w.f.Publish(branchMain, map[string]string{ownFile: mineContent})
	w.f.InCheckout(w.l, "fetch", "-q", w.f.Bare, "+refs/heads/"+branchMain+":"+remotePrefix+branchMain)
	// The volume has the file that the followed branch has now, so the commits that wait are the new file alone.
	rewritten := w.again(map[string]string{"new.json": "n\n"})

	got, err := w.same(closed, rewritten)

	if err != nil || got {
		t.Errorf("SameChange = %t, %v, want another change: the first file is on the followed branch already, and a file is new", got, err)
	}
}

func TestTheSameChangeCannotBeToldWithoutTheCommitsOrTheTipThatTheCheckoutKnows(t *testing.T) {
	const absent = "0123456789abcdef0123456789abcdef01234567"
	w := ownWorld(t)
	closed := w.commit(ownFile, mineContent)
	w.mustPush()
	w.moveFollowed()
	head := w.again(map[string]string{ownFile: mineContent})

	if got, err := w.same(absent, head); err != nil || got {
		t.Errorf("SameChange of a commit that the checkout does not have = %t, %v, want false and no error: it is another change", got, err)
	}
	if got, err := w.same(closed, absent); err != nil || got {
		t.Errorf("SameChange to a commit that the checkout does not have = %t, %v, want false and no error", got, err)
	}
	w.f.InCheckout(w.l, "update-ref", "-d", remotePrefix+branchMain)
	if got, err := w.same(closed, head); err != nil || got {
		t.Errorf("SameChange with no tip that the checkout knows = %t, %v, want false and no error", got, err)
	}
}

func TestTheSameChangeIsRefusedForAWordThatIsNoCommitName(t *testing.T) {
	w := ownWorld(t)
	head := w.commit(ownFile, mineContent)
	for _, word := range []string{"", "HEAD", "--output=x", "main", head + "^"} {
		if got, err := w.same(word, head); err != nil || got {
			t.Errorf("SameChange(%q, head) = %t, %v, want false and no error, and no Git run for it", word, got, err)
		}
		if got, err := w.same(head, word); err != nil || got {
			t.Errorf("SameChange(head, %q) = %t, %v, want false and no error", word, got, err)
		}
	}
}
