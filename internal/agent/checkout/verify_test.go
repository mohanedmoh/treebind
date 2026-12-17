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
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/pgptest"
)

// signer is an SSH key that a test signs commits with, and a file of signers that lists it.
type signer struct{ key, allowed string }

// newSigner makes a key and the file that lists it, and skips the test where ssh-keygen is not installed.
func newSigner(t *testing.T) signer {
	t.Helper()
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen is not installed")
	}
	dir := tempDir(t)
	key := filepath.Join(dir, "signing")
	if out, err := exec.Command(keygen, "-q", "-t", "ed25519", "-N", "", "-C", "a test", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v: %s", err, out)
	}
	public, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	allowed := filepath.Join(dir, "allowed")
	if err := os.WriteFile(allowed, []byte("signer@example.com "+strings.Join(strings.Fields(string(public))[:2], " ")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return signer{key: key, allowed: allowed}
}

// fingerprint is the SHA-256 fingerprint of the public key, as a Git host shows it.
func (s signer) fingerprint(t *testing.T) string {
	t.Helper()
	public, err := git.SigningPublicKey(t.Context(), "", s.key)
	if err != nil {
		t.Fatal(err)
	}
	print, err := git.Fingerprint(public)
	if err != nil {
		t.Fatal(err)
	}
	return print
}

// publishSigned is publish with a commit that the key signs.
func (f *fixture) publishSigned(files map[string]string, key string) string {
	f.t.Helper()
	for name, content := range files {
		path := filepath.Join(f.scrat, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	f.plain(f.scrat, "add", "-A")
	f.plain(f.scrat, "-c", "gpg.format=ssh", "-c", "user.signingkey="+key, "commit", "-q", "--allow-empty", "-S", "-m", "change")
	f.plain(f.scrat, "push", "-q", "--force", f.bare, "HEAD:refs/heads/"+branchMain)
	return strings.TrimSpace(f.plain(f.scrat, "rev-parse", "HEAD"))
}

// verifying returns the options with the file of signers.
func verifying(o Options, allowed string) Options {
	o.Git.Verification = git.Verification{AllowedSigners: allowed}
	return o
}

func TestOpenWritesNoFileForATipThatIsNotSignedAndNamesTheCommit(t *testing.T) {
	s := newSigner(t)
	f := newFixture(t)
	tip := f.publish(branchMain, tracked)
	l := f.layout("")

	_, err := Open(t.Context(), verifying(f.options(l, branchMain), s.allowed))

	failure := errorOf(t, err, ReasonVerificationFailed)
	if !strings.Contains(failure.Message, tip[:12]) || !strings.Contains(failure.Message, "no signature") {
		t.Errorf("message = %q, want the short commit and that it has no signature", failure.Message)
	}
	wantFiles(t, l, map[string]string{})
	if exists(filepath.Join(l.WorkTree, fileA)) || exists(filepath.Join(l.GitDir, "HEAD")) {
		t.Error("a file or a Git directory was written for a tip that was not verified")
	}
}

func TestOpenChecksOutATipThatAListedKeySigned(t *testing.T) {
	s := newSigner(t)
	f := newFixture(t)
	tip := f.publishSigned(tracked, s.key)
	l := f.layout("")

	got, err := Open(t.Context(), verifying(f.options(l, branchMain), s.allowed))

	if err != nil || got.Outcome != Cloned || got.Commit != tip {
		t.Fatalf("result = %+v, %v, want Cloned at %s", got, err, tip)
	}
	wantFiles(t, l, tracked)
}

func TestOpenRefusesATipThatIsSignedByAKeyThatIsNotListedAndSaysWhichKey(t *testing.T) {
	listed, other := newSigner(t), newSigner(t)
	f := newFixture(t)
	f.publishSigned(tracked, other.key)
	l := f.layout("")

	_, err := Open(t.Context(), verifying(f.options(l, branchMain), listed.allowed))

	failure := errorOf(t, err, ReasonVerificationFailed)
	if !strings.Contains(failure.Message, other.fingerprint(t)) {
		t.Errorf("message = %q, want the fingerprint of the key that signed", failure.Message)
	}
	wantFiles(t, l, map[string]string{})
}

func TestOpenDoesNotAdoptADirectoryThatMatchesATipThatIsNotSigned(t *testing.T) {
	s := newSigner(t)
	f := newFixture(t)
	f.publish(branchMain, tracked)
	l := f.layout("")
	write(t, l, fileA, contentA)
	write(t, l, fileB, contentB)

	_, err := Open(t.Context(), verifying(f.options(l, branchMain), s.allowed))

	wantReason(t, err, ReasonVerificationFailed)
	wantFiles(t, l, tracked)
	if exists(filepath.Join(l.GitDir, "refs", "heads", branchMain)) {
		t.Error("the branch was made for a tip that was not verified")
	}
}

func TestAnUnfinishedCheckoutDoesNotGoOnWhenItsKeyIsNoLongerListed(t *testing.T) {
	listed, other := newSigner(t), newSigner(t)
	f := newFixture(t)
	f.publishSigned(tracked, listed.key)
	l := f.layout("")
	beforeCheckout = func() error { return errors.New("the pod was killed") }
	t.Cleanup(func() { beforeCheckout = nil })
	if _, err := Open(t.Context(), verifying(f.options(l, branchMain), listed.allowed)); err == nil {
		t.Fatal("the checkout that was to stop did not")
	}
	beforeCheckout = nil

	// The file of signers now lists another key only, and the pod starts again.
	_, err := Open(t.Context(), verifying(f.options(l, branchMain), other.allowed))

	wantReason(t, err, ReasonVerificationFailed)
	wantFiles(t, l, map[string]string{})
}

// A refusal of an unfinished checkout leaves what the marker says is the agent's: its own half-written files are in the directory,
// and the next start finishes the checkout once the key is listed again. Taking the marker and the Git directory back would leave
// a directory that holds files that the agent did not put there, as far as the next start can tell.
func TestAnUnfinishedCheckoutThatIsRefusedKeepsItsMarkerAndFinishesWhenTheKeyIsListedAgain(t *testing.T) {
	listed, other := newSigner(t), newSigner(t)
	f := newFixture(t)
	tip := f.publishSigned(tracked, listed.key)
	l := f.layout("")
	beforeCheckout = func() error { return errors.New("the pod was killed") }
	t.Cleanup(func() { beforeCheckout = nil })
	if _, err := Open(t.Context(), verifying(f.options(l, branchMain), listed.allowed)); err == nil {
		t.Fatal("the checkout that was to stop did not")
	}
	beforeCheckout = nil
	// The checkout had begun to write a file, and what is there is not all of it.
	write(t, l, fileA, "half of a fi")

	_, err := Open(t.Context(), verifying(f.options(l, branchMain), other.allowed))

	wantReason(t, err, ReasonVerificationFailed)
	if !exists(filepath.Join(l.StateDir, markerName)) {
		t.Fatal("the marker of the unfinished checkout was taken back, so the files of the agent are strangers to the next start")
	}
	got, err := Open(t.Context(), verifying(f.options(l, branchMain), listed.allowed))
	if err != nil {
		t.Fatalf("the checkout does not finish once the key is listed again: %v", err)
	}
	if got.Outcome != Cloned || got.Commit != tip {
		t.Errorf("result = %+v, want Cloned at %s", got, tip)
	}
	wantFiles(t, l, tracked)
}

func TestOpenOfARepositoryWithNoCommitVerifiesNothing(t *testing.T) {
	s := newSigner(t)
	f := newFixture(t)
	l := f.layout("")

	got, err := Open(t.Context(), verifying(f.options(l, branchMain), s.allowed))

	if err != nil || got.Commit != "" {
		t.Errorf("result = %+v, %v, want a checkout with no commit", got, err)
	}
}

func TestOpenSaysThatTheFileOfSignersCannotBeUsedAndWritesNothing(t *testing.T) {
	s := newSigner(t)
	f := newFixture(t)
	f.publishSigned(tracked, s.key)
	l := f.layout("")

	_, err := Open(t.Context(), verifying(f.options(l, branchMain), filepath.Join(tempDir(t), "missing")))

	failure := errorOf(t, err, ReasonVerificationFailed)
	if !strings.Contains(failure.Message, "spec.repository.verification") || !errors.Is(failure, git.ErrSigners) {
		t.Errorf("message = %q, err = %v, want the file of signers named and the cause kept", failure.Message, failure.Err)
	}
	wantFiles(t, l, map[string]string{})
}

func TestAUserWithNoPasswdEntryIsToldToGiveThePodAPasswdFileAndNotThatASignatureIsWrong(t *testing.T) {
	s := newSigner(t)
	f := newFixture(t)
	f.publishSigned(tracked, s.key)
	l := f.layout("")
	noUser := filepath.Join(tempDir(t), "ssh-keygen")
	if err := os.WriteFile(noUser, []byte("#!/bin/sh\necho 'No user exists for uid 1000650000' >&2\nexit 255\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	o := verifying(f.options(l, branchMain), s.allowed)
	o.Git.Verification.Program = noUser

	_, err := Open(t.Context(), o)

	failure := errorOf(t, err, ReasonVerificationFailed)
	if !strings.Contains(failure.Message, "passwd") || strings.Contains(failure.Message, "no signature") {
		t.Errorf("message = %q, want the passwd file and not a word about the signature", failure.Message)
	}
}

func TestForADirectoryOfTheRepositoryItIsTheSignatureOfTheTipOfTheRepositoryThatCounts(t *testing.T) {
	s := newSigner(t)
	for name, test := range map[string]struct {
		change  func(f *fixture)
		wantErr bool
	}{
		"the tip is signed": {change: func(f *fixture) {
			f.publishSigned(repositoryWithDirectories, s.key)
		}},
		// The directory is the same in the tip and in the commit before it, so that the snapshot of the directory is the same, and
		// the tip that changes a file outside it is not signed.
		"the tip changes only what is outside the directory and is not signed": {wantErr: true, change: func(f *fixture) {
			f.publishSigned(repositoryWithDirectories, s.key)
			f.publish(branchMain, map[string]string{fileOutside: "changed outside\n"})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			test.change(f)
			l := f.layout("")
			o := verifying(f.pathOptions(l, repoPath), s.allowed)

			got, err := Open(t.Context(), o)

			if test.wantErr {
				wantReason(t, err, ReasonVerificationFailed)
				wantFiles(t, l, map[string]string{})
				return
			}
			if err != nil || got.Outcome != Cloned {
				t.Fatalf("result = %+v, %v, want Cloned", got, err)
			}
			wantFiles(t, l, directoryFiles)
		})
	}
}

// publishPGPSigned is publish with a commit that the OpenPGP key of the signer signs.
func (f *fixture) publishPGPSigned(files map[string]string, signer pgptest.Signer) string {
	f.t.Helper()
	for name, content := range files {
		path := filepath.Join(f.scrat, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	f.plain(f.scrat, "add", "-A")
	f.plain(f.scrat, append(signer.Settings(), "commit", "-q", "--allow-empty", "-S", "-m", "change")...)
	f.plain(f.scrat, "push", "-q", "--force", f.bare, "HEAD:refs/heads/"+branchMain)
	return strings.TrimSpace(f.plain(f.scrat, "rev-parse", "HEAD"))
}

func TestACheckoutAppliesATipThatAListedOpenPGPKeySignedAndRefusesAnother(t *testing.T) {
	listed, other := pgptest.NewSigner(t), pgptest.NewSigner(t)
	for name, test := range map[string]struct {
		signer pgptest.Signer
		says   string
	}{
		"the listed key": {listed, ""},
		"another key":    {other, "is signed with the key " + other.Fingerprint + ", which the file of OpenPGP public keys does not list"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			tip := f.publishPGPSigned(map[string]string{fileA: contentA, fileB: contentB}, test.signer)
			l := f.layout("")
			o := f.options(l, branchMain)
			o.Git.Verification = git.Verification{PublicKeys: listed.PublicKeys}

			got, err := Open(t.Context(), o)

			if test.says != "" {
				failure := errorOf(t, err, ReasonVerificationFailed)
				if !strings.Contains(failure.Message, test.says) {
					t.Errorf("message = %q, want %q", failure.Message, test.says)
				}
				wantFiles(t, l, map[string]string{})
				return
			}
			if err != nil || got.Outcome != Cloned || got.Commit != tip {
				t.Fatalf("result = %+v, %v, want Cloned at %s", got, err, tip)
			}
			wantFiles(t, l, tracked)
		})
	}
}

// The key that the agent signs with is an SSH key, and it is known by its SHA-256 fingerprint: an OpenPGP key that is not listed
// is not the agent's, whatever its fingerprint says.
func TestACommitOfAnOpenPGPKeyThatIsNotListedIsNotTheAgentsOwnWhateverItsFingerprint(t *testing.T) {
	listed, stranger := pgptest.NewSigner(t), pgptest.NewSigner(t)
	f := newFixture(t)
	tip := f.publishPGPSigned(map[string]string{fileA: contentA}, stranger)
	runner, err := git.New(git.Options{GitDir: f.bare, WorkTree: t.TempDir(), Git: f.git, Timeout: time.Minute,
		Verification: git.Verification{PublicKeys: listed.PublicKeys}})
	if err != nil {
		t.Fatal(err)
	}

	refused := CheckSignedOrBy(t.Context(), runner, tip, stranger.Fingerprint)

	if refused == nil || refused.Reason != ReasonVerificationFailed {
		t.Errorf("CheckSignedOrBy = %v, want VerificationFailed for a commit of a key that is not listed", refused)
	}
}

func TestTheRefusalOfACommitSaysWhatIsWrongWithItsSignature(t *testing.T) {
	const (
		sshKey = "SHA256:abc"
		pgpKey = "968479A1AFF927E37D1A566BB5690EEEBB952194"
	)
	for name, test := range map[string]struct {
		verdict git.Verdict
		says    string
	}{
		"unsigned": {git.Verdict{State: git.Unsigned},
			"has no signature, and spec.repository.verification asks for one of a key that the Treebind lists"},
		"no OpenPGP keys listed": {git.Verdict{State: git.NotListed, Format: git.FormatOpenPGP, NoKeys: true},
			"is signed with OpenPGP, and spec.repository.verification names no OpenPGP keys (openPGPKeysConfigMapRef)"},
		"no SSH signers listed": {git.Verdict{State: git.NotListed, Format: git.FormatSSH, NoKeys: true},
			"is signed with SSH, and spec.repository.verification names no allowed signers (allowedSignersConfigMapRef)"},
		"an OpenPGP key that is not listed": {git.Verdict{State: git.NotListed, Format: git.FormatOpenPGP, Fingerprint: pgpKey},
			"is signed with the key " + pgpKey + ", which the file of OpenPGP public keys does not list"},
		"an SSH key that is not listed": {git.Verdict{State: git.NotListed, Format: git.FormatSSH, Fingerprint: sshKey},
			"is signed with the key " + sshKey + ", which the file of allowed signers does not list, or lists for a time that the commit is not in"},
		"an expired key": {git.Verdict{State: git.KeyExpired, Format: git.FormatOpenPGP, Fingerprint: pgpKey},
			"is signed with the key " + pgpKey + ", which has expired"},
		"a revoked key": {git.Verdict{State: git.KeyRevoked, Format: git.FormatOpenPGP, Fingerprint: pgpKey},
			"is signed with the key " + pgpKey + ", which is revoked"},
		"a key that gpg cannot use": {git.Verdict{State: git.KeyUnusable, Format: git.FormatOpenPGP, Fingerprint: pgpKey},
			"is signed with the key " + pgpKey + ", which the file of OpenPGP public keys lists but gpg cannot use: it has no user ID, or no key that may sign"},
		"a hash that is not accepted": {git.Verdict{State: git.DigestRefused, Format: git.FormatOpenPGP, Fingerprint: pgpKey},
			"is signed with the key " + pgpKey + ", but with a hash that is not accepted, such as SHA-1"},
		"an expired signature": {git.Verdict{State: git.SignatureExpired, Format: git.FormatOpenPGP},
			"the signature of the commit 0123456789ab has expired"},
		"a bad signature": {git.Verdict{State: git.BadSignature, Format: git.FormatSSH},
			"the signature of the commit 0123456789ab does not match the commit"},
		"a bad OpenPGP signature, which may be one of a text": {git.Verdict{State: git.BadSignature, Format: git.FormatOpenPGP},
			"does not match the commit, or is a signature of a text, as gpg makes with textmode in gpg.conf, which the agent does not accept"},
		"another format": {git.Verdict{State: git.OtherFormat},
			"has more than one signature, or one that is neither SSH nor OpenPGP"},
	} {
		got := refusal("0123456789ab", test.verdict)

		if got.Reason != ReasonVerificationFailed || !strings.Contains(got.Message, test.says) ||
			!strings.Contains(got.Message, "0123456789ab") || !strings.HasSuffix(got.Message, VerificationHint) {
			t.Errorf("%s: %s %q, want VerificationFailed that says %q and ends with the hint", name, got.Reason, got.Message, test.says)
		}
	}
}
