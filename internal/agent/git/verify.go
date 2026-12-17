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
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// Verification says how the Runner verifies the signature of a commit (docs/adr/0076). With an AllowedSigners file, VerifyCommit
// can be called, and it is the only way to verify: verify-commit is not a subcommand that a caller may run, and every other
// command keeps the signing programs of fixedSettings, which run nothing.
type Verification struct {
	// AllowedSigners is a file in the format of gpg.ssh.allowedSignersFile, at an absolute path: a line for each signer, with the
	// principal, options such as valid-before, and the public key. Empty means that nothing is verified.
	AllowedSigners string
	// Program is ssh-keygen. It is looked up on PATH when it is empty.
	Program string
	// TempDir is the directory in which Git writes the signature that it checks (TMPDIR). The system's when it is empty. It has to
	// be a directory that the application cannot write.
	TempDir string
}

// VerifyState says what a commit is, as far as its signature goes.
type VerifyState string

const (
	// Verified means the commit is signed with an SSH key that the file of signers lists, and that is valid at the time of the
	// commit.
	Verified VerifyState = "Verified"
	// Unsigned means the commit has no signature.
	Unsigned VerifyState = "Unsigned"
	// NotListed means the signature is good and its key is not one that the file lists, or one that it lists only for a time
	// that does not hold for the commit. Git does not tell the two apart.
	NotListed VerifyState = "NotListed"
	// BadSignature means the signature does not match the commit.
	BadSignature VerifyState = "BadSignature"
	// OtherFormat means the commit has a signature that is not an SSH one, or more than one signature. None of them is run
	// through a program.
	OtherFormat VerifyState = "OtherFormat"
)

// Verdict is what VerifyCommit says of a commit.
type Verdict struct {
	State VerifyState
	// Fingerprint is the SHA-256 fingerprint of the key that signed, as a Git host shows it, when Git says it: for Verified and
	// NotListed. Empty otherwise.
	Fingerprint string
}

// ErrSigners is the cause of a verification that was not made because the file of allowed signers cannot be used: it is missing,
// cannot be read, or lists no key. Nothing is verified with it, and a commit is not taken for one that was not checked.
var ErrSigners = errors.New("the file of allowed signers cannot be used")

// SignersUnusable reports whether err says that the file of allowed signers cannot be used.
func SignersUnusable(err error) bool { return errors.Is(err, ErrSigners) }

// errNoUser is the cause of a verification that ssh-keygen refused, because the user has no entry in /etc/passwd.
var errNoUser = errors.New("the user has no entry in the passwd file")

// VerifyNeedsPasswdEntry reports whether err is a verification that ssh-keygen refused to make as a user that has no entry in
// /etc/passwd, as the user ID that a platform gives a pod has none in the image's own file. The signatures are not what is wrong
// then (docs/pod-security.md#any-user-id).
func VerifyNeedsPasswdEntry(err error) bool { return errors.Is(err, errNoUser) }

// subcommandVerifyCommit is the subcommand that verifies a signature. Only VerifyCommit runs it.
const subcommandVerifyCommit = "verify-commit"

// verifySettings are the settings that a Runner with a file of signers gives verify-commit, after fixedSettings, which they
// beat: the format of the signature, the program that checks it and the file of signers. A config of the repository cannot beat
// them, and the check of the Git directory refuses the sections that could.
func verifySettings(v Verification) []string {
	return []string{
		"-c", "gpg.format=ssh",
		"-c", "gpg.ssh.program=" + v.Program,
		"-c", "gpg.ssh.allowedSignersFile=" + v.AllowedSigners,
	}
}

// commitID is the id of a commit as a command line takes it: 40 digits for SHA-1 and 64 for SHA-256, so that nothing that is
// not an id, a name of a ref or an option, reaches Git.
var commitID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// keyOf finds the fingerprint of the key that signed in what verify-commit says.
var keyOf = regexp.MustCompile(`\bkey (SHA256:[A-Za-z0-9+/]+)`)

// Verifies reports whether the Runner has a file of allowed signers, so that VerifyCommit can be called.
func (r *Runner) Verifies() bool { return r.verification.AllowedSigners != "" }

// VerifyCommit says whether the commit is signed with a key that the file of allowed signers lists. It is an error, and not a
// Verdict, when it could not be told: the file cannot be used (SignersUnusable), the user has no entry in the passwd file
// (VerifyNeedsPasswdEntry), the id is not the id of a commit, or Git failed in another way. An error is never a commit that
// passed.
//
// The signature is read from the commit first, so that a signature that is not SSH is never given to a program, and then Git
// verifies the SSH one with ssh-keygen and the file, which is read at every call.
func (r *Runner) VerifyCommit(ctx context.Context, commit string) (Verdict, error) {
	if !r.Verifies() {
		return Verdict{}, errors.New("git: the Runner has no file of allowed signers to verify with")
	}
	if !commitID.MatchString(commit) {
		return Verdict{}, fmt.Errorf("git: %q is not the id of a commit", commit)
	}
	if err := checkSigners(r.verification.AllowedSigners); err != nil {
		return Verdict{}, err
	}
	out, err := r.run(ctx, 0, []string{subcommandCatFile, "commit", commit})
	if err != nil {
		return Verdict{}, err
	}
	switch signatureOf(out.Stdout) {
	case noSignature:
		return Verdict{State: Unsigned}, nil
	case otherSignature:
		return Verdict{State: OtherFormat}, nil
	}

	result, err := r.run(ctx, 0, []string{subcommandVerifyCommit, commit})
	fingerprint := ""
	if found := keyOf.FindStringSubmatch(result.Stderr); found != nil {
		fingerprint = found[1]
	}
	if err == nil {
		return Verdict{State: Verified, Fingerprint: fingerprint}, nil
	}
	failure, ok := errors.AsType[*Error](err)
	if !ok || failure.ExitCode == 0 {
		// Timed out, was stopped, or could not start: nothing was said of the signature.
		return Verdict{}, err
	}
	if strings.Contains(result.Stderr, "No user exists for uid") {
		return Verdict{}, fmt.Errorf("%w: %w", errNoUser, err)
	}
	if strings.Contains(result.Stderr, "No principal matched") {
		return Verdict{State: NotListed, Fingerprint: fingerprint}, nil
	}
	return Verdict{State: BadSignature}, nil
}

// checkSigners refuses a file that cannot be used to verify with, which fails closed: a file that is not there, or lists no
// key, would otherwise say of every commit that its key is not listed, and a person reads that as the key that is wrong. The
// message names no path.
func checkSigners(path string) error {
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: it does not exist", ErrSigners)
	case err != nil:
		return fmt.Errorf("%w: it cannot be read", ErrSigners)
	}
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			return nil
		}
	}
	return fmt.Errorf("%w: it lists no key", ErrSigners)
}

// What signatureOf finds in a commit.
type signatureKind int

const (
	noSignature signatureKind = iota
	sshSignature
	otherSignature
)

// sshSignatureStart begins an SSH signature in the header of a commit.
const sshSignatureStart = "-----BEGIN SSH SIGNATURE-----"

// signatureOf says what signature the headers of a commit hold. A commit with two signatures, or with one that is not SSH, is
// another format: Git takes one of them, and which is not for the agent to guess.
func signatureOf(commit []byte) signatureKind {
	found := noSignature
	for line := range strings.Lines(string(commit)) {
		line = strings.TrimRight(line, "\n")
		if line == "" {
			// The end of the headers: a line of the message that looks like a header is not one.
			break
		}
		name, value, _ := strings.Cut(line, " ")
		if name != "gpgsig" && name != "gpgsig-sha256" {
			continue
		}
		if found != noSignature || value != sshSignatureStart {
			return otherSignature
		}
		found = sshSignature
	}
	return found
}

// lookKeygen finds ssh-keygen, which signing and verifying both run, and refuses a path that a command line cannot take.
func lookKeygen(what string) (string, error) {
	program, err := exec.LookPath("ssh-keygen")
	if err != nil {
		return "", fmt.Errorf("git: %s needs ssh-keygen: %w", what, err)
	}
	if !safePath.MatchString(program) {
		return "", fmt.Errorf("git: ssh-keygen was found at %q, which has characters that a command line cannot take", program)
	}
	return program, nil
}

// findVerificationProgram looks up ssh-keygen for a Verification that has a file and names no program.
func findVerificationProgram(v *Verification) error {
	if v.AllowedSigners == "" || v.Program != "" {
		return nil
	}
	program, err := lookKeygen("verifying signatures")
	if err != nil {
		return err
	}
	v.Program = program
	return nil
}
