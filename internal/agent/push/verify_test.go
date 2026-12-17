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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/gittest"
	"github.com/mohanedmoh/treebind/internal/agent/pgptest"
	"github.com/mohanedmoh/treebind/internal/agent/pull"
)

func verifyingWith(allowed string) func(*Options) {
	return func(o *Options) { o.Git.Verification = git.Verification{AllowedSigners: allowed} }
}

// verifyingPuller is the Puller of the directory as the agent makes it for a Treebind that names signers.
func (d *directory) verifyingPuller(allowed string) {
	d.t.Helper()
	d.pullerThatVerifies(git.Verification{AllowedSigners: allowed})
}

// pullerThatVerifies is the Puller of the directory as the agent makes it for a Treebind that names keys.
func (d *directory) pullerThatVerifies(verification git.Verification) {
	d.t.Helper()
	options := d.f.GitOptions()
	options.Identity = botAuthor
	options.Verification = verification
	puller, err := pull.New(pull.Options{Layout: d.l, URL: d.f.URL, Branch: branchMain, Path: dirPath, Git: options, Policy: pull.FollowRemote})
	if err != nil {
		d.t.Fatal(err)
	}
	d.puller = puller
}

// A change of the repository outside the directory is no update, so the pull applies nothing and verifies nothing, and the checkout
// holds the tip all the same. The commit that a push makes of the directory stands on that tip and its signature vouches for what is
// below it, so a Treebind that verifies and signs does not push on a tip that no listed key signed: another Treebind that lists its
// key would apply what a writer with no listed key put there.
func TestAnAgentThatSignsDoesNotStandOnACommitOfTheRepositoryThatNoListedKeySigned(t *testing.T) {
	agent, human := gittest.NewSigner(t), gittest.NewSigner(t)
	d := newDirectory(t, pull.FollowRemote, signedWith(agent.Key), verifyingWith(human.Allowed))
	d.verifyingPuller(human.Allowed)
	planted := d.f.Publish(branchMain, map[string]string{fileOutside: "planted by a writer with no listed key\n"})
	if _, err := d.pull(); err != nil {
		t.Fatalf("a change outside the directory is no update, and the pull said: %v", err)
	}
	d.commit(fileA, "changed by the application\n")

	_, err := d.push()

	failure := d.wantFailure(err, ReasonVerificationFailed)
	if !strings.Contains(failure.Message, "nothing was pushed") || !strings.Contains(failure.Message, planted[:12]) {
		t.Errorf("message = %q, want it to say that nothing was pushed and name the commit", failure.Message)
	}
	if tip := d.remoteTip(); tip != planted {
		t.Errorf("the repository is at %s, want the planted %s: the agent pushed on top of it", tip, planted)
	}
}

// A key that is not listed is no more trusted for signing than a writer who does not sign: the agent stands on a commit of
// whatever key it is told, outside the directory, only when the key is listed or its own.
func TestAnAgentThatSignsDoesNotStandOnACommitThatAKeyThatIsNotListedSigned(t *testing.T) {
	agent, human, stranger := gittest.NewSigner(t), gittest.NewSigner(t), gittest.NewSigner(t)
	d := newDirectory(t, pull.FollowRemote, signedWith(agent.Key), verifyingWith(human.Allowed))
	d.verifyingPuller(human.Allowed)
	planted := d.f.PublishSigned(branchMain, map[string]string{fileOutside: "planted by a key that is not listed\n"}, stranger.Key)
	if _, err := d.pull(); err != nil {
		t.Fatalf("a change outside the directory is no update, and the pull said: %v", err)
	}
	d.commit(fileA, "changed by the application\n")

	_, err := d.push()

	_ = d.wantFailure(err, ReasonVerificationFailed)
	if tip := d.remoteTip(); tip != planted {
		t.Errorf("the repository is at %s, want the planted %s: the agent pushed on top of it", tip, planted)
	}
}

// The signature of the agent is a header of its commit, which anyone who can write to the repository can copy onto a commit of their
// own. It signs the commit that it was made for, and not the copy: the agent does not take the copy for a commit of its own.
func TestAnAgentThatSignsDoesNotStandOnACommitThatCarriesACopyOfItsOwnSignature(t *testing.T) {
	agent, human := gittest.NewSigner(t), gittest.NewSigner(t)
	d := newDirectory(t, pull.FollowRemote, signedWith(agent.Key), verifyingWith(human.Allowed))
	d.verifyingPuller(human.Allowed)
	d.f.PublishSigned(branchMain, map[string]string{fileOutside: "signed by a listed key\n"}, human.Key)
	if _, err := d.pull(); err != nil {
		t.Fatal(err)
	}
	d.commit(fileA, "one\n")
	d.mustPush()
	own := d.remoteTip()
	// A commit on top of it with the signature of the agent in its header, and a message that the agent did not sign.
	text := d.f.Plain(d.f.Bare, "cat-file", "commit", own)
	head, _, _ := strings.Cut(text, "\n\n")
	var lines []string
	for line := range strings.SplitSeq(head, "\n") {
		if strings.HasPrefix(line, "parent ") {
			line = "parent " + own
		}
		lines = append(lines, line)
	}
	file := filepath.Join(t.TempDir(), "forged")
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n\nplanted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	planted := strings.TrimSpace(d.f.Plain(d.f.Bare, "hash-object", "-t", "commit", "-w", file))
	d.f.Plain(d.f.Bare, "update-ref", "refs/heads/"+branchMain, planted)
	if _, err := d.pull(); err != nil {
		t.Fatalf("a change outside the directory is no update, and the pull said: %v", err)
	}
	d.commit(fileA, "two\n")

	_, err := d.push()

	_ = d.wantFailure(err, ReasonVerificationFailed)
	if tip := d.remoteTip(); tip != planted {
		t.Errorf("the repository is at %s, want the planted %s: the agent pushed on top of it", tip, planted)
	}
}

// The tip that a push stands on is one that a listed key signed, or one that the agent signed itself: the commits that it pushed
// before are the tip of the repository that the checkout holds, and its key is not one that the file has to list.
func TestAnAgentThatSignsStandsOnWhatAListedKeySignedAndOnItsOwnCommits(t *testing.T) {
	agent, human := gittest.NewSigner(t), gittest.NewSigner(t)
	d := newDirectory(t, pull.FollowRemote, signedWith(agent.Key), verifyingWith(human.Allowed))
	d.verifyingPuller(human.Allowed)
	listed := d.f.PublishSigned(branchMain, map[string]string{fileOutside: "signed by a listed key\n"}, human.Key)
	if _, err := d.pull(); err != nil {
		t.Fatal(err)
	}
	d.commit(fileA, "one\n")

	d.mustPush()

	first := d.remoteTip()
	if parent := strings.TrimSpace(d.f.Plain(d.f.Bare, "rev-parse", first+"^")); parent != listed {
		t.Errorf("the push stands on %s, want the commit of the listed key %s", parent, listed)
	}
	d.commit(fileA, "two\n")

	d.mustPush()

	if tip := d.remoteTip(); tip == first || !d.f.Verified(d.f.Bare, nil, agent, tip) {
		t.Errorf("the second push is at %s after %s, want a new commit that the agent signed", tip, first)
	}
}

// The agent signs with SSH. With only OpenPGP keys listed, its own commits are still the ones that it stands on.
func TestAnAgentThatSignsAndListsOnlyOpenPGPKeysStandsOnItsOwnCommitAndNotOnAStrangers(t *testing.T) {
	agent, human := gittest.NewSigner(t), pgptest.NewSigner(t)
	keys := git.Verification{PublicKeys: human.PublicKeys}
	d := newDirectory(t, pull.FollowRemote, signedWith(agent.Key), func(o *Options) { o.Git.Verification = keys })
	d.pullerThatVerifies(keys)
	d.f.PublishPGPSigned(branchMain, map[string]string{fileOutside: "signed by a listed OpenPGP key\n"}, human)
	if _, err := d.pull(); err != nil {
		t.Fatal(err)
	}
	d.commit(fileA, "one\n")

	d.mustPush()
	d.commit(fileA, "two\n")
	d.mustPush()

	if !d.f.Verified(d.f.Bare, nil, agent, d.remoteTip()) {
		t.Error("the second push was not signed by the agent")
	}
	// A writer with no listed key changes what is outside the directory, on top of the commits of the agent.
	d.f.Follow(branchMain)
	planted := d.f.Publish(branchMain, map[string]string{fileOutside: "planted\n"})
	if _, err := d.pull(); err != nil {
		t.Fatal(err)
	}
	d.commit(fileA, "three\n")

	_, err := d.push()

	_ = d.wantFailure(err, ReasonVerificationFailed)
	if tip := d.remoteTip(); tip != planted {
		t.Errorf("the repository is at %s, want the planted %s", tip, planted)
	}
}
