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

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/gittest"
)

func signedWith(key string) func(*Options) {
	return func(o *Options) { o.Git.Signing = git.Signing{KeyFile: key} }
}

func (w *world) verified(signer gittest.Signer, commit string) bool {
	return w.f.Verified(w.l.WorkTree, []string{"GIT_DIR=" + w.l.GitDir, "GIT_WORK_TREE=" + w.l.WorkTree}, signer, commit)
}

// aConflict is a checkout with a commit of the application, and a repository that changed one of the same files. The other
// file is the checkout's alone, so that followRemote has something to commit too.
func aConflict(t *testing.T, change ...func(*Options)) (*world, string) {
	t.Helper()
	w := newWorld(t, subPath, change...)
	local := w.local(t, map[string]string{"a.json": "mine\n", "mine.json": "mine\n"})
	w.f.Publish(branchMain, map[string]string{"a.json": "theirs\n"})
	return w, local
}

func TestTheCommitOfAResolutionIsSignedWithTheKey(t *testing.T) {
	signer := gittest.NewSigner(t)
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		t.Run(string(policy), func(t *testing.T) {
			w, local := aConflict(t, resolving(policy), signedWith(signer.Key))

			if _, err := w.pull(t); err != nil {
				t.Fatal(err)
			}

			if head := w.head(); head == local || !w.verified(signer, head) {
				t.Errorf("HEAD = %s (was %s), verified %t: want the signed commit of the resolution", head, local, w.verified(signer, head))
			}
		})
	}
}

func TestAResolutionWithAKeyThatCannotBeUsedIsSigningFailedAndTheCheckoutStays(t *testing.T) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		t.Run(string(policy), func(t *testing.T) {
			w, local := aConflict(t, resolving(policy), signedWith(filepath.Join(gittest.TempDir(t), "missing")))

			_, err := w.pull(t)

			got := errorOf(t, err, ReasonSigningFailed)
			if !strings.HasSuffix(got.Message, checkout.SigningHint) {
				t.Errorf("message = %q, want the hint", got.Message)
			}
			if w.head() != local {
				t.Errorf("HEAD moved from %s to %s with a key that cannot be used", local, w.head())
			}
		})
	}
}

// A key that stays broken is tried again for as long as it is, while the application commits: the refs that keep the commits
// of the checkout stay within their limit.
func TestTriesWithAKeyThatCannotBeUsedDoNotPileUpRecoveryRefs(t *testing.T) {
	w, _ := aConflict(t, resolving(FollowRemote), signedWith(filepath.Join(gittest.TempDir(t), "missing")),
		func(o *Options) { o.LocalRefs = 1 })
	_, err := w.pull(t)
	_ = errorOf(t, err, ReasonSigningFailed)

	latest := w.local(t, map[string]string{"mine.json": "again\n"})
	_, err = w.pull(t)
	_ = errorOf(t, err, ReasonSigningFailed)

	w.wantLocalRefs(t, ref{localDir + "00000002", latest})
}
