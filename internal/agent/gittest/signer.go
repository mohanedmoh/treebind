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

package gittest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Signer is an SSH key that a test signs commits with, and the file of signers that Git verifies them with.
type Signer struct{ Key, Allowed string }

// NewSigner makes a key, and skips the test where ssh-keygen is not installed.
func NewSigner(t *testing.T) Signer {
	t.Helper()
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen is not installed")
	}
	dir := TempDir(t)
	key := filepath.Join(dir, "signing")
	if out, err := exec.Command(keygen, "-q", "-t", "ed25519", "-N", "", "-C", "a test", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v: %s", err, out)
	}
	public, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	allowed := filepath.Join(dir, "allowed")
	line := "signer@example.com " + strings.Join(strings.Fields(string(public))[:2], " ") + "\n"
	if err := os.WriteFile(allowed, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	return Signer{Key: key, Allowed: allowed}
}

// Verified says that plain Git verifies the signature of the commit of the repository in dir, with the environment added to.
func (f *Fixture) Verified(dir string, env []string, signer Signer, commit string) bool {
	f.T.Helper()
	_, err := f.PlainErr(dir, env, "-c", "gpg.format=ssh", "-c", "gpg.ssh.program=ssh-keygen",
		"-c", "gpg.ssh.allowedSignersFile="+signer.Allowed, "verify-commit", commit)
	return err == nil
}

// List adds the key of another Signer to the file of signers, as a person adds a line to the ConfigMap of the Treebind.
func (s Signer) List(t *testing.T, other Signer) {
	t.Helper()
	line, err := os.ReadFile(other.Allowed)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(s.Allowed, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(line); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}
