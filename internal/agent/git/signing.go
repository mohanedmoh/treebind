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
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Signing says how the commits of a Runner are signed (docs/adr/0075). With a KeyFile, commit and commit-tree are signed with
// it, with an SSH signature, and every other command keeps the signing programs of fixedSettings, which run nothing.
type Signing struct {
	// KeyFile is an SSH private key with no passphrase, at an absolute path. Empty means that nothing is signed.
	KeyFile string
	// Program is ssh-keygen. It is looked up on PATH when it is empty.
	Program string
	// TempDir is the directory in which Git writes the file that is signed (TMPDIR). The system's when it is empty. It has to
	// be a directory that the application cannot write: whoever can change that file gets a signature over what they choose.
	TempDir string
}

// ErrSigningKey is the cause of a command that was not run because the key that it was to sign with cannot be used: it is
// not there, is not a private key, or needs a passphrase. Use errors.Is, or SigningKeyUnusable.
var ErrSigningKey = errors.New("the signing key cannot be used")

// SigningKeyUnusable reports whether err is the Error of a command that was not run because its signing key cannot be used.
func SigningKeyUnusable(err error) bool { return errors.Is(err, ErrSigningKey) }

// SigningNeedsPasswdEntry reports whether err is the Error of a command that was not run because ssh-keygen refused to run as
// a user that has no entry in /etc/passwd, as the user ID that a platform gives a pod has none in the image's own file. The key
// is not what is wrong then, and what to do is another (docs/pod-security.md#any-user-id).
func SigningNeedsPasswdEntry(err error) bool {
	return SigningKeyUnusable(err) && strings.Contains(err.Error(), "No user exists for uid")
}

// The subcommands that make a commit, which are the ones that a Runner with a key signs.
const (
	subcommandCommit     = "commit"
	subcommandCommitTree = "commit-tree"
)

// signs says whether the subcommand makes a commit.
func signs(subcommand string) bool {
	return subcommand == subcommandCommit || subcommand == subcommandCommitTree
}

// signingSettings are the settings that a Runner with a key gives the commands that make a commit, after fixedSettings, which
// they beat: the format of the signature, the program that makes it and the key. A config of the repository cannot beat them,
// and the check of the Git directory refuses the sections that could.
func signingSettings(s Signing) []string {
	return []string{
		"-c", "gpg.format=ssh",
		"-c", "gpg.ssh.program=" + s.Program,
		"-c", "user.signingkey=" + s.KeyFile,
	}
}

// SigningPublicKey is the public key of the private key in the file, as ssh-keygen says it: the type and the key, with no
// comment. It is an error when the file is not an SSH private key with no passphrase, which is how a key that cannot be used
// is found before a commit is made: Git words a missing, a broken and an encrypted key differently, and none of them well.
// Program is ssh-keygen, looked up on PATH when empty.
func SigningPublicKey(ctx context.Context, program, keyFile string) (string, error) {
	if program == "" {
		found, err := exec.LookPath("ssh-keygen")
		if err != nil {
			return "", fmt.Errorf("ssh-keygen is not installed: %w", err)
		}
		program = found
	}
	// -P "" gives the empty passphrase, so that a key that has one fails at once and nothing is asked.
	cmd := exec.CommandContext(ctx, program, "-y", "-P", "", "-f", keyFile)
	cmd.Env = []string{"PATH=" + defaultPath, "LC_ALL=C", "HOME=/nonexistent"}
	stderr := &tailBuffer{max: stderrLimit}
	cmd.Stderr = stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(Redact(stderr.String())))
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 {
		return "", errors.New("ssh-keygen said no public key")
	}
	return fields[0] + " " + fields[1], nil
}

// Fingerprint is the SHA-256 fingerprint of a public key in the form of ssh-keygen -l, "SHA256:...", which is what a Git host
// shows beside a signing key.
func Fingerprint(publicKey string) (string, error) {
	fields := strings.Fields(publicKey)
	if len(fields) < 2 {
		return "", errors.New("git: it is not a public key")
	}
	blob, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil || len(blob) == 0 {
		return "", errors.New("git: it is not a public key")
	}
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), nil
}
