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
	"os"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/gittest"
	"github.com/mohanedmoh/treebind/internal/agent/pgptest"
)

const (
	signedTip     = "signed"
	unsignedTip   = "unsigned"
	theirsContent = "theirs\n"
	fileReadme    = "README.md"
	fileMine      = "mine.json"
)

// verifyingWith gives the Puller the file of signers.
func verifyingWith(allowed string) func(*Options) {
	return func(o *Options) { o.Git.Verification = git.Verification{AllowedSigners: allowed} }
}

// notApplied says that the checkout is where it was: no file, no commit and no ref was written for the update.
func (w *world) notApplied(t *testing.T, before string) {
	t.Helper()
	if w.head() != before {
		t.Errorf("HEAD moved from %s to %s", before, w.head())
	}
	if gittest.Read(t, w.l, fileA) != contentA {
		t.Error("a file of the update was written")
	}
	if dirty := w.dirty(t); dirty != "" {
		t.Errorf("the checkout is not clean: %s", dirty)
	}
	for ref := range strings.Lines(w.f.InCheckout(w.l, "for-each-ref", "--format=%(refname)")) {
		if ref = strings.TrimSpace(ref); !strings.HasPrefix(ref, headsPrefix) && !strings.HasPrefix(ref, "refs/remotes/") {
			t.Errorf("a ref was made for an update that was not applied: %s", ref)
		}
	}
}

func TestAnUpdateWhoseTipIsNotSignedIsNotAppliedAndSaysVerificationFailed(t *testing.T) {
	eachLayout(t, func(t *testing.T, sub string) {
		signer := gittest.NewSigner(t)
		w := newWorld(t, sub, verifyingWith(signer.Allowed))
		tip := w.f.Publish(branchMain, map[string]string{fileA: aChanged})

		_, err := w.pull(t)

		got := errorOf(t, err, ReasonVerificationFailed)
		if got.Conflict || !strings.Contains(got.Message, tip[:12]) || !strings.Contains(got.Message, "no signature") {
			t.Errorf("failure = %+v, want a refusal that names the commit and is not a Conflict", got)
		}
		w.notApplied(t, w.tip)
	})
}

func TestAnUpdateWhoseTipAListedKeySignedIsApplied(t *testing.T) {
	eachLayout(t, func(t *testing.T, sub string) {
		signer := gittest.NewSigner(t)
		w := newWorld(t, sub, verifyingWith(signer.Allowed))
		tip := w.f.PublishSigned(branchMain, map[string]string{fileA: aChanged}, signer.Key)

		got, err := w.pull(t)

		if err != nil || got.Outcome != Advanced || got.To != tip {
			t.Fatalf("Pull = %+v, %v, want Advanced to %s", got, err, tip)
		}
		if gittest.Read(t, w.l, fileA) != aChanged {
			t.Error("the update was not written")
		}
	})
}

// The tip that is refused is kept, so that the next try is one question, and a key that is listed meanwhile is enough.
func TestARefusedTipIsAppliedByTheNextPullOnceTheFileListsItsKeyAndFetchesNothing(t *testing.T) {
	listed, other := gittest.NewSigner(t), gittest.NewSigner(t)
	w := newWorld(t, subPath, verifyingWith(listed.Allowed))
	tip := w.f.PublishSigned(branchMain, map[string]string{fileA: aChanged}, other.Key)
	_, err := w.pull(t)
	_ = errorOf(t, err, ReasonVerificationFailed)

	listed.List(t, other)
	before := w.f.Sessions()
	got, err := w.pull(t)

	if err != nil || got.Outcome != Advanced || got.To != tip {
		t.Fatalf("Pull = %+v, %v, want Advanced to %s once the key is listed", got, err, tip)
	}
	if sessions := w.f.Sessions() - before; sessions != 1 {
		t.Errorf("the pull asked the repository %d times, want 1: the tip was kept, so the question is enough", sessions)
	}
}

func TestATipOfAKeyThatIsNotListedIsRefusedWithItsFingerprint(t *testing.T) {
	listed, other := gittest.NewSigner(t), gittest.NewSigner(t)
	w := newWorld(t, subPath, verifyingWith(listed.Allowed))
	w.f.PublishSigned(branchMain, map[string]string{fileA: aChanged}, other.Key)

	_, err := w.pull(t)

	got := errorOf(t, err, ReasonVerificationFailed)
	public, perr := git.SigningPublicKey(t.Context(), "", other.Key)
	if perr != nil {
		t.Fatal(perr)
	}
	if print, _ := git.Fingerprint(public); !strings.Contains(got.Message, print) {
		t.Errorf("message = %q, want the fingerprint %s", got.Message, print)
	}
	w.notApplied(t, w.tip)
}

// Neither policy resolves anything with a tip that is not verified, and the refusal is of the update and not of a conflict.
func TestNoPolicyResolvesAConflictWithATipThatIsNotSigned(t *testing.T) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		t.Run(string(policy), func(t *testing.T) {
			signer := gittest.NewSigner(t)
			w := newWorld(t, subPath, resolving(policy), verifyingWith(signer.Allowed))
			local := w.local(t, map[string]string{fileA: mine, fileMine: mine})
			w.f.Publish(branchMain, map[string]string{fileA: theirsContent})

			_, err := w.pull(t)

			got := errorOf(t, err, ReasonVerificationFailed)
			if got.Conflict || strings.Contains(got.Message, "conflict") {
				t.Errorf("failure = %+v, want the refusal of an update and not of a conflict", got)
			}
			if w.head() != local {
				t.Errorf("HEAD moved from %s to %s", local, w.head())
			}
			w.wantLocalRefs(t)
		})
	}
}

func TestAConflictWithATipThatAListedKeySignedIsResolvedByThePolicy(t *testing.T) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		t.Run(string(policy), func(t *testing.T) {
			signer := gittest.NewSigner(t)
			w := newWorld(t, subPath, resolving(policy), verifyingWith(signer.Allowed))
			w.local(t, map[string]string{fileA: mine, fileMine: mine})
			w.f.PublishSigned(branchMain, map[string]string{fileA: theirsContent}, signer.Key)

			got, err := w.pull(t)

			if err != nil || got.Outcome != Resolved {
				t.Errorf("Pull = %+v, %v, want Resolved", got, err)
			}
		})
	}
}

func TestATreebindThatOnlyPullsAndDivergedSaysDivergedAndDoesNotLookAtSignatures(t *testing.T) {
	signer := gittest.NewSigner(t)
	w := newWorld(t, subPath, verifyingWith(signer.Allowed))
	w.local(t, map[string]string{fileMine: mine})
	w.f.Publish(branchMain, map[string]string{fileA: aChanged})

	_, err := w.pull(t)

	wantReason(t, err, ReasonDiverged)
}

// Nothing is applied by a pull that is up to date or ahead, so it asks nothing of the file of signers: a key that leaves the
// file does not fail a Treebind that has nothing to apply.
func TestAPullThatHasNothingToApplyVerifiesNothingWhateverTheFileOfSignersHolds(t *testing.T) {
	signer := gittest.NewSigner(t)
	w := newWorld(t, subPath, verifyingWith(signer.Allowed))
	if err := os.WriteFile(signer.Allowed, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := w.pull(t)
	if err != nil || got.Outcome != UpToDate {
		t.Fatalf("Pull = %+v, %v, want UpToDate with a file of signers that lists no key", got, err)
	}

	w.local(t, map[string]string{fileMine: mine})
	got, err = w.pull(t)
	if err != nil || got.Outcome != Ahead {
		t.Errorf("Pull = %+v, %v, want Ahead with a file of signers that lists no key", got, err)
	}
}

func TestAFileOfSignersThatIsGoneAfterTheStartIsVerificationFailedAndNotAnApply(t *testing.T) {
	signer := gittest.NewSigner(t)
	w := newWorld(t, subPath, verifyingWith(signer.Allowed))
	w.f.PublishSigned(branchMain, map[string]string{fileA: aChanged}, signer.Key)
	if err := os.Remove(signer.Allowed); err != nil {
		t.Fatal(err)
	}

	_, err := w.pull(t)

	got := errorOf(t, err, ReasonVerificationFailed)
	if !git.SignersUnusable(got) {
		t.Errorf("err = %v, want the cause kept: the file of signers cannot be used", got.Err)
	}
	w.notApplied(t, w.tip)
}

// What is verified is what is applied. The branch moves between the question that asks for its tip and the fetch, and the commit
// that the fetch brings is the one that is looked at, whatever the question said.
func TestTheCommitThatIsVerifiedIsTheOneThatTheFetchBroughtAndNotTheOneThatWasAskedFor(t *testing.T) {
	for name, test := range map[string]struct {
		first, second string // signedTip or unsignedTip
		applied       bool
	}{
		"a signed tip, then an unsigned one": {first: signedTip, second: unsignedTip},
		"an unsigned tip, then a signed one": {first: unsignedTip, second: signedTip, applied: true},
	} {
		t.Run(name, func(t *testing.T) {
			signer := gittest.NewSigner(t)
			var w *world
			asked := 0
			publish := func(kind string, files map[string]string) string {
				if kind == signedTip {
					return w.f.PublishSigned(branchMain, files, signer.Key)
				}
				return w.f.Publish(branchMain, files)
			}
			w = newWorld(t, subPath, verifyingWith(signer.Allowed), func(o *Options) {
				// The first question that the Puller asks the repository is the one for the tip of the branch.
				o.Git.Asked = func(error) {
					if asked++; asked == 1 {
						publish(test.second, map[string]string{fileA: "second\n"})
					}
				}
			})
			publish(test.first, map[string]string{fileA: "first\n"})

			got, err := w.pull(t)

			if test.applied {
				if err != nil || got.Outcome != Advanced || gittest.Read(t, w.l, fileA) != "second\n" {
					t.Errorf("Pull = %+v, %v, want the signed tip that the fetch brought applied", got, err)
				}
				return
			}
			_ = errorOf(t, err, ReasonVerificationFailed)
			w.notApplied(t, w.tip)
		})
	}
}

// With a directory of the repository, the snapshot of it is made by the agent and signed by no one: it is the tip of the
// repository that a person signed.
func TestForADirectoryItIsTheSignatureOfTheTipOfTheRepositoryThatCounts(t *testing.T) {
	signer := gittest.NewSigner(t)
	for name, test := range map[string]struct {
		publish func(w *directoryWorld)
		want    string // the reason of the refusal, or empty when it is applied
	}{
		signedTip: {publish: func(w *directoryWorld) {
			w.f.PublishSigned(branchMain, map[string]string{dirPath + "/" + fileA: aChanged}, signer.Key)
		}},
		unsignedTip: {want: ReasonVerificationFailed, publish: func(w *directoryWorld) {
			w.f.Publish(branchMain, map[string]string{dirPath + "/" + fileA: aChanged})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newDirectoryWorld(t, subPath)
			w.puller = puller(t, w.f, w.l, func(o *Options) { o.Path = dirPath }, verifyingWith(signer.Allowed))
			before := w.head()
			test.publish(w)

			got, err := w.pull(t)

			if test.want != "" {
				wantReason(t, err, test.want)
				if w.head() != before || gittest.Read(t, w.l, fileA) != contentA {
					t.Error("the directory was changed for an update that was not verified")
				}
				return
			}
			if err != nil || got.Outcome != Advanced {
				t.Errorf("Pull = %+v, %v, want Advanced", got, err)
			}
		})
	}
}

// A change outside the directory leaves the snapshot as it is: nothing is applied, so nothing is verified.
func TestAnUnsignedChangeOutsideTheDirectoryAppliesNothingAndIsNotRefused(t *testing.T) {
	signer := gittest.NewSigner(t)
	w := newDirectoryWorld(t, subPath)
	w.puller = puller(t, w.f, w.l, func(o *Options) { o.Path = dirPath }, verifyingWith(signer.Allowed))
	w.f.Publish(branchMain, map[string]string{fileReadme: "changed outside\n"})

	got, err := w.pull(t)

	if err != nil || got.Outcome != UpToDate {
		t.Errorf("Pull = %+v, %v, want UpToDate: the update has nothing for the directory", got, err)
	}
}

func TestAPullAppliesATipThatAListedOpenPGPKeySignedAndRefusesOneOfAnExpiredKey(t *testing.T) {
	listed, expired := pgptest.NewSigner(t), pgptest.NewExpiredSigner(t)
	keys := listed.Trust(t, expired)
	w := newWorld(t, subPath, func(o *Options) { o.Git.Verification = git.Verification{PublicKeys: keys} })
	tip := w.f.PublishPGPSigned(branchMain, map[string]string{fileA: aChanged}, listed)

	got, err := w.pull(t)

	if err != nil || got.Outcome != Advanced || got.To != tip {
		t.Fatalf("Pull = %+v, %v, want Advanced to %s", got, err, tip)
	}
	w.f.PublishPGPSigned(branchMain, map[string]string{fileA: theirsContent}, expired)

	_, err = w.pull(t)

	failure := errorOf(t, err, ReasonVerificationFailed)
	if !strings.Contains(failure.Message, expired.Fingerprint+", which has expired") {
		t.Errorf("message = %q, want that the key has expired", failure.Message)
	}
	if w.head() != tip || gittest.Read(t, w.l, fileA) != aChanged {
		t.Error("the update of the expired key was applied")
	}
}
