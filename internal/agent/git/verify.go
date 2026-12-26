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

// Verification says how the Runner verifies the signature of a commit (docs/adr/0076 and 0077). With a file of signers or of
// public keys, VerifyCommit can be called, and it is the only way to verify: verify-commit is not a subcommand that a caller
// may run, and every other command keeps the signing programs of fixedSettings, which run nothing. A signature is checked
// against the file of its own format.
type Verification struct {
	// AllowedSigners is a file in the format of gpg.ssh.allowedSignersFile, at an absolute path: a line for each signer, with the
	// principal, options such as valid-before, and the public key. It is for SSH signatures.
	AllowedSigners string
	// Program is ssh-keygen. It is looked up on PATH when it is empty.
	Program string
	// PublicKeys is a file of armored OpenPGP public keys, at an absolute path. It is for OpenPGP signatures.
	PublicKeys string
	// GPG is gpg. It is looked up on PATH when it is empty.
	GPG string
	// TempDir is the directory in which Git writes the signature that it checks (TMPDIR), and in which the home of gpg is made.
	// The system's when it is empty. It has to be a directory that the application cannot write.
	TempDir string
}

// Enabled reports whether there is anything to verify with.
func (v Verification) Enabled() bool { return v.AllowedSigners != "" || v.PublicKeys != "" }

// VerifyState says what a commit is, as far as its signature goes.
type VerifyState string

const (
	// Verified means the commit is signed with a key that is listed: an SSH key that is valid at the time of the commit, or an
	// OpenPGP key that has not expired and is not revoked.
	Verified VerifyState = "Verified"
	// Unsigned means the commit has no signature.
	Unsigned VerifyState = "Unsigned"
	// NotListed means the key of the signature is not listed, or, for SSH, listed only for a time that does not hold for the
	// commit: Git does not tell the two apart. With Verdict.NoKeys no key of the format of the signature is listed at all.
	NotListed VerifyState = "NotListed"
	// KeyExpired means the listed OpenPGP key that signed has expired, whenever it signed.
	KeyExpired VerifyState = "KeyExpired"
	// KeyRevoked means the listed OpenPGP key that signed is revoked.
	KeyRevoked VerifyState = "KeyRevoked"
	// SignatureExpired means the OpenPGP signature itself has expired.
	SignatureExpired VerifyState = "SignatureExpired"
	// KeyUnusable means the OpenPGP key that signed is in the file of public keys, and gpg cannot use it: it has no user ID, or
	// no key that is allowed to sign.
	KeyUnusable VerifyState = "KeyUnusable"
	// DigestRefused means the OpenPGP signature is made with a hash that is not accepted, such as SHA-1.
	DigestRefused VerifyState = "DigestRefused"
	// BadSignature means the signature does not match the commit, or cannot be read as a signature of it.
	BadSignature VerifyState = "BadSignature"
	// OtherFormat means the commit has a signature that is neither SSH nor OpenPGP, or more than one signature. None of them is
	// run through a program.
	OtherFormat VerifyState = "OtherFormat"
)

// SignatureFormat is the format of a signature that can be verified.
type SignatureFormat string

// The formats.
const (
	FormatSSH     SignatureFormat = "SSH"
	FormatOpenPGP SignatureFormat = "OpenPGP"
)

// Verdict is what VerifyCommit says of a commit.
type Verdict struct {
	State VerifyState
	// Format is the format of the signature. Empty for Unsigned and OtherFormat.
	Format SignatureFormat
	// NoKeys says that no key of the Format is listed, so that nothing was checked against a list.
	NoKeys bool
	// Fingerprint is the fingerprint of the key that signed, when it is known: for SSH the SHA-256 one, as a Git host shows it,
	// and for OpenPGP the one of the primary key, or of the signing key when the key is not listed. Empty otherwise.
	Fingerprint string
}

// ErrSigners is the cause of a verification that was not made because the file of allowed signers cannot be used: it is missing,
// cannot be read, or lists no key. Nothing is verified with it, and a commit is not taken for one that was not checked.
var ErrSigners = errors.New("the file of allowed signers cannot be used")

// SignersUnusable reports whether err says that the file of allowed signers, or the one of public keys, cannot be used.
func SignersUnusable(err error) bool {
	return errors.Is(err, ErrSigners) || errors.Is(err, ErrPublicKeys)
}

// errNoUser is the cause of a verification that ssh-keygen refused, because the user has no entry in /etc/passwd.
var errNoUser = errors.New("the user has no entry in the passwd file")

// VerifyNeedsPasswdEntry reports whether err is a verification that ssh-keygen refused to make as a user that has no entry in
// /etc/passwd, as the user ID that a platform gives a pod has none in the image's own file. The signatures are not what is wrong
// then (docs/pod-security.md#any-user-id).
func VerifyNeedsPasswdEntry(err error) bool { return errors.Is(err, errNoUser) }

// subcommandVerifyCommit is the subcommand that verifies a signature. Only VerifyCommit runs it.
const subcommandVerifyCommit = "verify-commit"

// sshVerifySettings are the settings that verify-commit gets for an SSH signature, after fixedSettings, which they beat: the
// format of the signature, the program that checks it and the file of signers. A config of the repository cannot beat them,
// and the check of the Git directory refuses the sections that could.
func sshVerifySettings(program, signers string) []string {
	return []string{
		"-c", "gpg.format=ssh",
		"-c", "gpg.ssh.program=" + program,
		"-c", "gpg.ssh.allowedSignersFile=" + signers,
	}
}

// commitID is the id of a commit as a command line takes it: 40 digits for SHA-1 and 64 for SHA-256, so that nothing that is
// not an id, a name of a ref or an option, reaches Git.
var commitID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// keyOf finds the fingerprint of the key that signed in what verify-commit says.
var keyOf = regexp.MustCompile(`\bkey (SHA256:[A-Za-z0-9+/]+)`)

// Verifies reports whether the Runner has keys to verify with, so that VerifyCommit can be called.
func (r *Runner) Verifies() bool { return r.verification.Enabled() }

// VerifyCommit says whether the commit is signed with a listed key. It is an error, and not a Verdict, when it could not be
// told: a file of keys cannot be used (SignersUnusable), the user has no entry in the passwd file (VerifyNeedsPasswdEntry),
// the id is not the id of a commit, or Git or gpg failed in another way. An error is never a commit that passed.
//
// The signature is read from the commit first, so that only the program of its format is ever given it, with the file of that
// format, which is read at every call.
func (r *Runner) VerifyCommit(ctx context.Context, commit string) (Verdict, error) {
	if !r.Verifies() {
		return Verdict{}, errors.New("git: the Runner has no keys to verify with")
	}
	if !commitID.MatchString(commit) {
		return Verdict{}, fmt.Errorf("git: %q is not the id of a commit", commit)
	}
	out, err := r.run(ctx, 0, []string{subcommandCatFile, "commit", commit})
	if err != nil {
		return Verdict{}, err
	}
	switch kind, block := signatureOf(out.Stdout, FormatOf(commit)); kind {
	case sshSignature:
		return r.verifySSH(ctx, commit)
	case pgpSignature:
		return r.verifyOpenPGP(ctx, commit, block)
	case noSignature:
		return r.refusedForItsSignature(Unsigned)
	}
	return r.refusedForItsSignature(OtherFormat)
}

// refusedForItsSignature is the verdict of a commit that no key could have verified, with no program run for it. A file that
// the Treebind names and that cannot be used is said so first, as it is for a commit that a program checks: whoever reads
// that a tip has no signature then does not sign one to find that the file of the keys is gone.
func (r *Runner) refusedForItsSignature(state VerifyState) (Verdict, error) {
	if r.verification.AllowedSigners != "" {
		if err := checkSigners(r.verification.AllowedSigners); err != nil {
			return Verdict{}, err
		}
	}
	if r.verification.PublicKeys != "" {
		if _, err := publicKeys(r.verification.PublicKeys); err != nil {
			return Verdict{}, err
		}
	}
	return Verdict{State: state}, nil
}

// verifySSH judges an SSH signature with ssh-keygen and the file of allowed signers. With no such file no signer is listed,
// and a Runner that signs still asks which key signed, so that it knows a commit of its own.
func (r *Runner) verifySSH(ctx context.Context, commit string) (Verdict, error) {
	verdict := Verdict{Format: FormatSSH}
	program, signers := r.verification.Program, r.verification.AllowedSigners
	if signers == "" {
		verdict.State, verdict.NoKeys = NotListed, true
		if r.signing.KeyFile == "" {
			return verdict, nil
		}
		program, signers = r.signing.Program, nullDevice
	} else if err := checkSigners(signers); err != nil {
		return Verdict{}, err
	}

	call := *r
	call.check = sshVerifySettings(program, signers)
	result, err := call.run(ctx, 0, []string{subcommandVerifyCommit, commit})
	if found := keyOf.FindStringSubmatch(result.Stderr); found != nil {
		verdict.Fingerprint = found[1]
	}
	if err == nil {
		if !verdict.NoKeys {
			verdict.State = Verified
		}
		return verdict, nil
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
		verdict.State = NotListed
		return verdict, nil
	}
	return Verdict{State: BadSignature, Format: FormatSSH}, nil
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
	pgpSignature
	otherSignature
)

// sshSignatureStart begins an SSH signature in the header of a commit.
const sshSignatureStart = "-----BEGIN SSH SIGNATURE-----"

// signatureOf says what signature the headers of a commit hold, and returns its block of text. A commit with two signatures,
// or with one that is neither SSH nor OpenPGP, is another format: Git takes one of them, and which is not for the agent to
// guess. A repository of SHA-1 has its signatures in the header gpgsig, and one of SHA-256 in gpgsig-sha256. Git does not read the header of
// the other: a commit that has only that one, with an SSH or an OpenPGP signature, is unsigned for Git and for the agent. One with
// a signature of another kind there is another format, which is refused as well.
func signatureOf(commit []byte, format Format) (signatureKind, []byte) {
	const header, headerSHA256 = "gpgsig", "gpgsig-sha256"
	read := header
	if format == SHA256 {
		read = headerSHA256
	}
	found, inSignature, isRead := noSignature, false, false
	var block []byte
	for line := range strings.Lines(string(commit)) {
		line = strings.TrimRight(line, "\n")
		if line == "" {
			// The end of the headers: a line of the message that looks like a header is not one.
			break
		}
		if rest, more := strings.CutPrefix(line, " "); more {
			// A line that goes on with the header above it.
			if inSignature {
				block = append(append(block, rest...), '\n')
			}
			continue
		}
		name, value, _ := strings.Cut(line, " ")
		if inSignature = name == header || name == headerSHA256; !inSignature {
			continue
		}
		isRead = isRead || name == read
		switch {
		case found != noSignature:
			return otherSignature, nil
		case value == sshSignatureStart:
			found = sshSignature
		case value == pgpSignatureStart:
			found = pgpSignature
		default:
			return otherSignature, nil
		}
		block = append([]byte(value), '\n')
	}
	if !isRead {
		return noSignature, nil
	}
	return found, block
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

// findVerificationProgram looks up ssh-keygen and gpg for a Verification that has a file for them and names no program.
func findVerificationProgram(v *Verification) error {
	if v.AllowedSigners != "" && v.Program == "" {
		program, err := lookKeygen("verifying signatures")
		if err != nil {
			return err
		}
		v.Program = program
	}
	if v.PublicKeys != "" && v.GPG == "" {
		program, err := exec.LookPath("gpg")
		if err != nil {
			return fmt.Errorf("git: verifying OpenPGP signatures needs gpg: %w", err)
		}
		if !safePath.MatchString(program) {
			return fmt.Errorf("git: gpg was found at %q, which has characters that a command line cannot take", program)
		}
		v.GPG = program
	}
	return nil
}
