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

package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// verifying gives the Runner the file of signers that the repository's own key is listed in.
func (r *signingRepo) verifying(change ...func(*Options)) *Runner {
	return r.runner(append([]func(*Options){func(o *Options) {
		o.Verification = Verification{AllowedSigners: r.allowed}
	}}, change...)...)
}

// signedBy makes a commit of the tree of HEAD, signed with the key.
func (r *signingRepo) signedBy(key string) string {
	r.t.Helper()
	made, err := r.commitTreeOf(r.signing(func(o *Options) { o.Signing.KeyFile = key }))
	if err != nil {
		r.t.Fatal(err)
	}
	return made
}

// unsigned makes a commit of the tree of HEAD that nothing signs.
func (r *signingRepo) unsigned() string {
	r.t.Helper()
	made, err := r.commitTreeOf(r.runner(func(o *Options) { o.Identity = Identity{Name: "Signer", Email: signerEmail} }))
	if err != nil {
		r.t.Fatal(err)
	}
	return made
}

// forged writes a commit whose text is the one of the commit with change made to it, and returns its id.
func (r *signingRepo) forged(commit string, change func(text string) string) string {
	r.t.Helper()
	file := r.marker("forged")
	if err := os.WriteFile(file, []byte(change(r.plain("cat-file", "commit", commit))), 0o644); err != nil {
		r.t.Fatal(err)
	}
	return strings.TrimSpace(r.plain("hash-object", "-t", "commit", "-w", file))
}

// publicKey is the public key of the private key in the file, as ssh-keygen says it.
func publicKey(t *testing.T, key string) string {
	t.Helper()
	public, err := SigningPublicKey(context.Background(), "", key)
	if err != nil {
		t.Fatal(err)
	}
	return public
}

func fingerprintOf(t *testing.T, key string) string {
	t.Helper()
	print, err := Fingerprint(publicKey(t, key))
	if err != nil {
		t.Fatal(err)
	}
	return print
}

func TestACommitSignedByAListedKeyIsVerifiedAndSaysWhichKey(t *testing.T) {
	r := newSigningRepo(t)

	verdict, err := r.verifying().VerifyCommit(context.Background(), r.signedBy(r.key))

	if err != nil || verdict.State != Verified {
		t.Fatalf("verdict = %+v, %v, want Verified", verdict, err)
	}
	if want := fingerprintOf(t, r.key); verdict.Fingerprint != want {
		t.Errorf("fingerprint = %q, want %q", verdict.Fingerprint, want)
	}
}

func TestACommitWithNoSignatureIsUnsigned(t *testing.T) {
	r := newSigningRepo(t)

	verdict, err := r.verifying().VerifyCommit(context.Background(), r.unsigned())

	if err != nil || verdict.State != Unsigned {
		t.Errorf("verdict = %+v, %v, want Unsigned", verdict, err)
	}
}

func TestAGoodSignatureOfAKeyThatIsNotListedIsNotListedAndNamesTheKey(t *testing.T) {
	r := newSigningRepo(t)
	other := signingKey(t, filepath.Join(tempDir(t), "other"), "")

	verdict, err := r.verifying().VerifyCommit(context.Background(), r.signedBy(other))

	if err != nil || verdict.State != NotListed {
		t.Fatalf("verdict = %+v, %v, want NotListed", verdict, err)
	}
	if want := fingerprintOf(t, other); verdict.Fingerprint != want {
		t.Errorf("fingerprint = %q, want the one of the key that signed, %q", verdict.Fingerprint, want)
	}
}

func TestAListedKeyThatHasExpiredIsNotListed(t *testing.T) {
	r := newSigningRepo(t)
	expired := filepath.Join(tempDir(t), "expired")
	line := signerEmail + ` valid-before="20000101" ` + strings.Join(strings.Fields(publicKey(t, r.key))[:2], " ") + "\n"
	if err := os.WriteFile(expired, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}

	verdict, err := r.verifying(func(o *Options) { o.Verification.AllowedSigners = expired }).VerifyCommit(context.Background(), r.signedBy(r.key))

	if err != nil || verdict.State != NotListed {
		t.Errorf("verdict = %+v, %v, want NotListed for a key that was valid until 2000", verdict, err)
	}
}

func TestASignatureThatIsNeitherSSHNorOpenPGPIsAnotherFormatAndRunsNoProgram(t *testing.T) {
	r := newSigningRepo(t)
	ran := r.marker("ran")
	program := r.script("recording-keygen", "echo \"$*\" >> '"+ran+"'\nexec '"+sshKeygen(t)+"' \"$@\"")
	runner := r.verifying(func(o *Options) { o.Verification.Program = program })
	header := func(value string) func(string) string {
		return func(text string) string {
			head, message, _ := strings.Cut(text, "\n\n")
			return head + "\ngpgsig " + value + "\n\n" + message
		}
	}
	for name, commit := range map[string]string{
		"X.509":           r.forged(r.unsigned(), header("-----BEGIN SIGNED MESSAGE-----\n MIAGCSqGSIb3DQEH\n -----END SIGNED MESSAGE-----")),
		"two signatures":  r.forged(r.signedBy(r.key), header("-----BEGIN PGP SIGNATURE-----\n \n iQEzBAAB\n -----END PGP SIGNATURE-----")),
		"an unknown kind": r.forged(r.unsigned(), header("-----BEGIN SOMETHING-----")),
	} {
		verdict, err := runner.VerifyCommit(context.Background(), commit)

		if err != nil || verdict != (Verdict{State: OtherFormat}) {
			t.Errorf("%s: verdict = %+v, %v, want OtherFormat", name, verdict, err)
		}
	}
	if said, _ := os.ReadFile(ran); len(said) != 0 {
		t.Errorf("a program was run for a signature that is not an SSH one: %s", said)
	}
}

func TestACommitThatWasChangedAfterItWasSignedDoesNotMatchItsSignature(t *testing.T) {
	r := newSigningRepo(t)
	changed := r.forged(r.signedBy(r.key), func(text string) string { return strings.Replace(text, "\n\nmade\n", "\n\nmade by someone else\n", 1) })

	verdict, err := r.verifying().VerifyCommit(context.Background(), changed)

	if err != nil || verdict.State != BadSignature {
		t.Errorf("verdict = %+v, %v, want BadSignature", verdict, err)
	}
}

func TestAFileOfSignersThatCannotBeUsedIsAnErrorAndNothingIsRead(t *testing.T) {
	r := newSigningRepo(t)
	signed := r.signedBy(r.key)
	dir := tempDir(t)
	empty := filepath.Join(dir, "empty")
	comments := filepath.Join(dir, "comments")
	for path, content := range map[string]string{empty: "", comments: "# nobody\n\n   \n# still nobody\n"} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, file := range map[string]string{"missing": filepath.Join(dir, "missing"), "empty": empty, "only comments": comments, "a directory": dir} {
		ran := r.marker("ran-" + strings.ReplaceAll(name, " ", "-"))
		program := r.script("recording-"+strings.ReplaceAll(name, " ", "-"), "echo \"$*\" >> '"+ran+"'\nexec '"+sshKeygen(t)+"' \"$@\"")

		verdict, err := r.verifying(func(o *Options) {
			o.Verification = Verification{AllowedSigners: file, Program: program}
		}).VerifyCommit(context.Background(), signed)

		if !SignersUnusable(err) || verdict != (Verdict{}) {
			t.Errorf("%s: verdict = %+v, %v, want an error for a file that cannot be used", name, verdict, err)
		}
		if said, _ := os.ReadFile(ran); len(said) != 0 {
			t.Errorf("%s: the program was run: %s", name, said)
		}
	}
}

// A file that cannot be used is said so also for a commit that no key would have verified: a tip with no signature, or with one
// that is neither SSH nor OpenPGP, is refused for that, and the file that the Treebind names stays as broken as it was.
func TestAFileThatCannotBeUsedIsSaidSoAlsoForACommitWithNoSignatureOfItsFormat(t *testing.T) {
	r := newSigningRepo(t)
	missing := filepath.Join(tempDir(t), "missing")
	unsigned := r.unsigned()
	other := r.withSignature(unsigned, "-----BEGIN SIGNED MESSAGE-----\nMIIB\n-----END SIGNED MESSAGE-----\n")
	for name, verification := range map[string]Verification{
		"the file of allowed signers": {AllowedSigners: missing},
		"the file of public keys":     {PublicKeys: missing},
		"one of two":                  {AllowedSigners: r.allowed, PublicKeys: missing},
	} {
		for what, commit := range map[string]string{"an unsigned commit": unsigned, "a commit with another signature": other} {
			runner := r.verifying(func(o *Options) { o.Verification = verification })

			verdict, err := runner.VerifyCommit(context.Background(), commit)

			if !SignersUnusable(err) || verdict != (Verdict{}) {
				t.Errorf("%s, %s: verdict = %+v, %v, want an error for a file that cannot be used", name, what, verdict, err)
			}
		}
	}
}

func TestAnArgumentThatIsNotACommitIdIsRefusedBeforeGitRuns(t *testing.T) {
	r := newSigningRepo(t)
	runner := r.verifying()
	good := r.signedBy(r.key)

	for _, commit := range []string{"", refHead, "main", "--raw", good[:12], strings.ToUpper(good), good + "\n", good + " " + refHead, "-" + good[1:]} {
		if _, err := runner.VerifyCommit(context.Background(), commit); err == nil || SignersUnusable(err) {
			t.Errorf("VerifyCommit(%q) = %v, want it refused as not the id of a commit", commit, err)
		}
	}
}

func TestOnlyVerifyCommitRunsTheVerifyingProgramAndPlainGitIsNotAskedToVerify(t *testing.T) {
	r := newSigningRepo(t)
	ran := r.marker("ran")
	program := r.script("recording-keygen", "echo \"$*\" >> '"+ran+"'\nexec '"+sshKeygen(t)+"' \"$@\"")
	runner := r.verifying(func(o *Options) { o.Verification.Program = program })
	signed := r.signedBy(r.key)

	for _, command := range [][]string{{cmdRevParse, refHead}, {cmdCatFile, "commit", signed}, {"rev-list", "--max-count=1", signed}, {cmdForEachRef}} {
		if _, err := r.run(runner, command...); err != nil {
			t.Fatalf("%v: %v", command, err)
		}
	}
	if said, _ := os.ReadFile(ran); len(said) != 0 {
		t.Errorf("the verifying program was run for a command that does not verify: %s", said)
	}

	if _, err := runner.VerifyCommit(context.Background(), signed); err != nil {
		t.Fatal(err)
	}
	if said, _ := os.ReadFile(ran); !strings.Contains(string(said), "-Y") {
		t.Errorf("the verifying program was not run to verify: %q", said)
	}
}

func TestACallerCannotRunVerifyCommitItself(t *testing.T) {
	r := newSigningRepo(t)
	signed := r.signedBy(r.key)

	for name, runner := range map[string]*Runner{"with a file of signers": r.verifying(), "without": r.runner()} {
		if _, err := r.run(runner, "verify-commit", signed); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%s: err = %v, want verify-commit refused as not allowed: only VerifyCommit runs it", name, err)
		}
	}
	if !r.verifying().Verifies() || r.runner().Verifies() {
		t.Error("Verifies does not say whether the Runner has a file of signers")
	}
	if _, err := r.runner().VerifyCommit(context.Background(), signed); err == nil {
		t.Error("a Runner with no file of signers verified a commit")
	}
}

func TestTheConfigOfARepositoryCannotChangeWhoIsTrusted(t *testing.T) {
	r := newSigningRepo(t)
	other := signingKey(t, filepath.Join(tempDir(t), "other"), "")
	onlyOther := filepath.Join(tempDir(t), "only-other")
	line := "other@example.com " + strings.Join(strings.Fields(publicKey(t, other))[:2], " ") + "\n"
	if err := os.WriteFile(onlyOther, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	trapped := r.marker("trapped")
	trap := r.script("trap", "echo trapped >> '"+trapped+"'")
	// The config of the repository lists the key that signed, names a program that runs a trap and revokes nothing.
	r.config("gpg.ssh.allowedSignersFile", r.allowed)
	r.config("gpg.ssh.program", trap)
	r.config("gpg.program", trap)
	r.config("gpg.format", "openpgp")

	verdict, err := r.verifying(func(o *Options) { o.Verification.AllowedSigners = onlyOther }).VerifyCommit(context.Background(), r.signedBy(r.key))

	if err != nil || verdict.State != NotListed {
		t.Errorf("verdict = %+v, %v, want NotListed: the file of the Treebind decides, not the config of the repository", verdict, err)
	}
	if said, _ := os.ReadFile(trapped); len(said) != 0 {
		t.Errorf("the program of the repository config ran: %s", said)
	}
}

func TestTheSignatureThatIsCheckedIsWrittenToTheTemporaryDirectoryThatIsGiven(t *testing.T) {
	r := newSigningRepo(t)
	ran := r.marker("ran")
	program := r.script("recording-keygen", "echo \"$*\" >> '"+ran+"'\nexec '"+sshKeygen(t)+"' \"$@\"")
	temp := tempDir(t)

	_, err := r.verifying(func(o *Options) { o.Verification.Program, o.Verification.TempDir = program, temp }).
		VerifyCommit(context.Background(), r.signedBy(r.key))
	if err != nil {
		t.Fatal(err)
	}

	said, err := os.ReadFile(ran)
	if err != nil {
		t.Fatal(err)
	}
	var inTemp bool
	for line := range strings.SplitSeq(string(said), "\n") {
		for field := range strings.FieldsSeq(line) {
			if strings.HasPrefix(field, temp+"/") {
				inTemp = true
			}
		}
	}
	if !inTemp {
		t.Errorf("no file of %s was given to the verifying program: %s", temp, said)
	}
}

func TestNewRefusesAVerificationPathThatACommandLineCannotTake(t *testing.T) {
	r := newSigningRepo(t)
	for name, verification := range map[string]Verification{
		"a file with a space":    {AllowedSigners: "/etc/treebind/a file"},
		"a relative file":        {AllowedSigners: "allowed"},
		"a program with a space": {AllowedSigners: r.allowed, Program: "/usr/bin/ssh keygen"},
		"a temporary directory":  {AllowedSigners: r.allowed, TempDir: "tmp"},
	} {
		if _, err := New(Options{GitDir: r.gitDir, WorkTree: r.work, Git: r.git, Verification: verification, AllowGitDirInWorkTree: true}); err == nil {
			t.Errorf("New with %s was accepted", name)
		}
	}
}

func TestAUserWithNoPasswdEntryIsToldApartFromASignatureThatDoesNotVerify(t *testing.T) {
	r := newSigningRepo(t)
	noUser := filepath.Join(tempDir(t), "ssh-keygen")
	if err := os.WriteFile(noUser, []byte("#!/bin/sh\necho 'No user exists for uid 1000650000' >&2\nexit 255\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	verdict, err := r.verifying(func(o *Options) { o.Verification.Program = noUser }).VerifyCommit(context.Background(), r.signedBy(r.key))

	if !VerifyNeedsPasswdEntry(err) || verdict != (Verdict{}) {
		t.Errorf("verdict = %+v, %v, want an error that says the user has no entry in the passwd file", verdict, err)
	}
	if VerifyNeedsPasswdEntry(nil) || VerifyNeedsPasswdEntry(errors.New("No user exists for uid 1")) || VerifyNeedsPasswdEntry(ErrSigners) {
		t.Error("an error that is not a failed verification is taken for a user with no entry")
	}
}
