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
	"path/filepath"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/gittest"
	"github.com/mohanedmoh/treebind/internal/agent/pull"
)

func signedWith(key string) func(*Options) {
	return func(o *Options) { o.Git.Signing = git.Signing{KeyFile: key} }
}

// A push of a directory of the repository makes commits of its own, on the branch, of the commits of the checkout: those are
// the ones that go to the repository, and they are signed.
func TestTheCommitThatCarriesADirectoryToTheRepositoryIsSigned(t *testing.T) {
	signer := gittest.NewSigner(t)
	d := newDirectory(t, pull.FollowRemote, signedWith(signer.Key))
	d.commit("a.json", "changed\n")

	d.mustPush()

	if tip := d.remoteTip(); !d.f.Verified(d.f.Bare, nil, signer, tip) {
		t.Errorf("the tip %s of the repository is not signed with the key", tip)
	}
}

func TestADirectoryWithAKeyThatCannotBeUsedPushesNothing(t *testing.T) {
	d := newDirectory(t, pull.FollowRemote, signedWith(filepath.Join(gittest.TempDir(t), "missing")))
	d.commit("a.json", "changed\n")
	before := d.remoteTip()

	_, err := d.pusher.Push(context.Background())

	got := d.wantFailure(err, ReasonSigningFailed)
	if !strings.HasSuffix(got.Message, checkout.SigningHint) {
		t.Errorf("message = %q, want the hint", got.Message)
	}
	if d.remoteTip() != before {
		t.Error("something was pushed with a key that cannot be used")
	}
}

// A snapshot is the commit of the checkout of a directory, which is never pushed: it is not signed, so that a key that cannot
// be used does not stop a checkout or a pull.
func TestASnapshotOfADirectoryIsNotSigned(t *testing.T) {
	d := newDirectory(t, pull.FollowRemote)
	options := d.f.GitOptions()
	options.Identity = botAuthor
	options.Signing = git.Signing{KeyFile: filepath.Join(gittest.TempDir(t), "missing")}
	puller, err := pull.New(pull.Options{Layout: d.l, URL: d.f.URL, Branch: branchMain, Path: dirPath, Git: options})
	if err != nil {
		t.Fatal(err)
	}
	d.f.Publish(branchMain, map[string]string{dirPath + "/b.json": "new in the repository\n"})

	if _, err := puller.Pull(context.Background()); err != nil {
		t.Fatalf("a pull that only makes a snapshot failed for the signing key: %v", err)
	}

	if commit := d.f.InCheckout(d.l, "cat-file", "commit", "HEAD"); strings.Contains(commit, "SSH SIGNATURE") {
		t.Errorf("the snapshot is signed:\n%s", commit)
	}
}
