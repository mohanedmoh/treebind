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

// Package pgptest makes the OpenPGP keys that the tests sign commits with. It is apart from gittest, which the tests of the git
// package cannot import.
package pgptest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Signer is an OpenPGP key that a test signs commits with, in a home of gpg of its own, and the armored file of its public
// key.
type Signer struct {
	Home, Fingerprint, PublicKeys string

	gpg, program string
	options      []string
}

// NewSigner makes a key, and skips the test where gpg is not installed. The options are added to every run of gpg for the
// key, those that sign commits included.
func NewSigner(t *testing.T, options ...string) Signer {
	return newSigner(t, "never", "ed25519", options...)
}

// NewRSASigner is NewSigner with an RSA key, whose signatures on the key itself can be made with SHA-1 (--cert-digest-algo):
// those of an ed25519 key cannot.
func NewRSASigner(t *testing.T, options ...string) Signer {
	return newSigner(t, "never", "rsa2048", options...)
}

// NewExpiredSigner makes a key that was valid for the year 2020 and that signs as it did then.
func NewExpiredSigner(t *testing.T) Signer {
	return newSigner(t, "1y", "ed25519", "--faked-system-time", "20200101T000000!")
}

func newSigner(t *testing.T, expire, algorithm string, options ...string) Signer {
	t.Helper()
	gpg, err := exec.LookPath("gpg")
	if err != nil {
		t.Skip("gpg is not installed")
	}
	// The socket of the agent of gpg is in the home, and the name of a socket is short.
	home, err := os.MkdirTemp("", "pgp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = exec.Command("gpgconf", "--homedir", home, "--kill", "all").Run()
		_ = os.RemoveAll(home)
	})
	s := Signer{Home: home, PublicKeys: filepath.Join(home, "public.asc"), gpg: gpg, options: options,
		program: filepath.Join(home, "sign.sh")}

	script := "#!/bin/sh\nGNUPGHOME='" + home + "' exec '" + gpg + "' " + strings.Join(options, " ") + " \"$@\"\n"
	if err := os.WriteFile(s.program, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	s.run(t, "--quick-gen-key", "a test <signer@example.com>", algorithm, "sign", expire)
	for line := range strings.Lines(s.run(t, "--with-colons", "--list-keys")) {
		if fields := strings.Split(line, ":"); fields[0] == "fpr" {
			s.Fingerprint = fields[9]
			break
		}
	}
	s.export(t)
	return s
}

// run runs gpg in the home of the signer, with no passphrase to ask for, and returns what it wrote to the standard output.
func (s Signer) run(t *testing.T, args ...string) string {
	t.Helper()
	return s.runWithInput(t, "", args...)
}

// runWithInput is run with what gpg reads from its standard input.
func (s Signer) runWithInput(t *testing.T, input string, args ...string) string {
	t.Helper()
	line := append([]string{"--homedir", s.Home, "--batch", "--quiet", "--pinentry-mode", "loopback", "--passphrase", ""}, s.options...)
	cmd := exec.Command(s.gpg, append(line, args...)...)
	cmd.Stdin = strings.NewReader(input)
	var out, said strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &said
	if err := cmd.Run(); err != nil {
		t.Fatalf("gpg %v: %v: %s", args, err, said.String())
	}
	return out.String()
}

// export writes the armored public key, with its subkeys and revocations, to the file of public keys.
func (s Signer) export(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(s.PublicKeys, []byte(s.run(t, "--armor", "--export", s.Fingerprint)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// SignMessage is the armor of a signed message that holds the text, as gpg --sign writes it: not a detached signature.
func (s Signer) SignMessage(t *testing.T, text string) string {
	t.Helper()
	file := filepath.Join(s.Home, "message")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return s.run(t, "--armor", "--local-user", s.Fingerprint, "--output", "-", "--sign", file)
}

// Settings are the settings that make git sign a commit with the key.
func (s Signer) Settings() []string {
	return []string{"-c", "gpg.format=openpgp", "-c", "gpg.program=" + s.program, "-c", "user.signingkey=" + s.Fingerprint}
}

// AddSigningSubkey gives the key a subkey, which signs from then on.
func (s Signer) AddSigningSubkey(t *testing.T) {
	t.Helper()
	s.run(t, "--quick-add-key", s.Fingerprint, "ed25519", "sign", "never")
	s.export(t)
}

// RevocationCertificate is the certificate that revokes the key, which gpg wrote when it made it, as armor that holds one
// signature packet and not the key. It is imported into the key to revoke it, and is no public key of its own.
func (s Signer) RevocationCertificate(t *testing.T) string {
	t.Helper()
	certificate, err := os.ReadFile(filepath.Join(s.Home, "openpgp-revocs.d", s.Fingerprint+".rev"))
	if err != nil {
		t.Fatal(err)
	}
	// The certificate has a colon before its armor, so that it is not imported by mistake.
	return strings.Replace(string(certificate), ":-----BEGIN", "-----BEGIN", 1)
}

// Revoke imports the certificate that revokes the key and exports the key with it.
func (s Signer) Revoke(t *testing.T) {
	t.Helper()
	file := filepath.Join(s.Home, "revoke.asc")
	if err := os.WriteFile(file, []byte(s.RevocationCertificate(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	s.run(t, "--import", file)
	s.export(t)
}

// RevokeWithDigest imports a certificate that revokes the key and that is made with the digest, as an old one is that was made
// with SHA-1 and kept, and exports the key with it.
func (s Signer) RevokeWithDigest(t *testing.T, digest string) {
	t.Helper()
	file := filepath.Join(s.Home, "revoke-"+digest+".asc")
	// The questions of gpg: make the certificate, the reason (none), a description that ends with an empty line, sure.
	s.runWithInput(t, "y\n0\nold\n\ny\n", "--no-batch", "--no-tty", "--yes", "--command-fd", "0", "--cert-digest-algo", digest, "--armor", "--output", file,
		"--gen-revoke", s.Fingerprint)
	s.run(t, "--import", file)
	s.export(t)
}

// Exported is the armored public key as it is now, with what has been imported into it. It is a copy: a later Revoke does not
// change it.
func (s Signer) Exported(t *testing.T) string {
	t.Helper()
	key, err := os.ReadFile(s.PublicKeys)
	if err != nil {
		t.Fatal(err)
	}
	return string(key)
}

// Trust writes, to a new file, the public keys of this signer and of the others, as a person puts them into one ConfigMap key.
func (s Signer) Trust(t *testing.T, others ...Signer) string {
	t.Helper()
	var keys []byte
	for _, signer := range append([]Signer{s}, others...) {
		key, err := os.ReadFile(signer.PublicKeys)
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key...)
	}
	file := filepath.Join(t.TempDir(), "keys.asc")
	if err := os.WriteFile(file, keys, 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}
