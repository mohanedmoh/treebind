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
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// ErrPublicKeys is ErrSigners for the file of OpenPGP public keys.
var ErrPublicKeys = errors.New("the file of OpenPGP public keys cannot be used")

// pgpSignatureStart begins an OpenPGP signature in the header of a commit.
const pgpSignatureStart = "-----BEGIN PGP SIGNATURE-----"

// errNoVerdict is the cause of a check that ended without gpg saying anything of the signature.
var errNoVerdict = errors.New("gpg ended without saying whether the signature is good")

// verifyOpenPGP judges an OpenPGP signature with gpg and a key ring of the listed keys, which the file is read for at every
// call. gpg is given a home that is made for this call alone, and only a block that is one detached signature (docs/adr/0077).
func (r *Runner) verifyOpenPGP(ctx context.Context, commit string, block []byte) (Verdict, error) {
	verdict := Verdict{Format: FormatOpenPGP}
	if r.verification.PublicKeys == "" {
		verdict.State, verdict.NoKeys = NotListed, true
		return verdict, nil
	}
	keys, err := publicKeys(r.verification.PublicKeys)
	if err != nil {
		return Verdict{}, err
	}
	if detachedSignature(block) != nil {
		verdict.State = BadSignature
		return verdict, nil
	}
	home, err := gpgHome(r.verification.TempDir, keys)
	if err != nil {
		return Verdict{}, err
	}
	defer func() { _ = os.RemoveAll(home) }()

	call := *r
	call.check = openPGPSettings(r.verification.GPG)
	call.env = append(slices.Clone(r.env), "GNUPGHOME="+home)
	result, err := call.run(ctx, 0, []string{subcommandVerifyCommit, "--raw", commit})
	if err != nil {
		if failure, ok := errors.AsType[*Error](err); !ok || failure.ExitCode == 0 {
			// Timed out, was stopped, or could not start: nothing was said of the signature.
			return Verdict{}, err
		}
	}
	state, fingerprint, told := judge(result.Stderr, err == nil)
	if !told {
		return Verdict{}, fmt.Errorf("%w: %w", errNoVerdict, err)
	}
	verdict.State, verdict.Fingerprint = state, fingerprint
	return verdict, nil
}

// openPGPSettings are the settings that verify-commit gets for an OpenPGP signature, after fixedSettings, which they beat. The
// trust that Git asks of a key is the lowest: a key is trusted because it is in the key ring, which holds the listed ones only.
func openPGPSettings(program string) []string {
	return []string{
		"-c", "gpg.format=openpgp",
		"-c", "gpg.openpgp.program=" + program,
		"-c", "gpg.minTrustLevel=undefined",
	}
}

// publicKeys reads the file of armored public keys and returns them as a key ring. It fails closed, as checkSigners does, and
// the message names no path.
func publicKeys(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("%w: it does not exist", ErrPublicKeys)
	case err != nil:
		return nil, fmt.Errorf("%w: it cannot be read", ErrPublicKeys)
	}
	keys, err := keyring(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPublicKeys, err)
	}
	return keys, nil
}

// The files of a home of gpg.
const (
	gpgKeyring = "keyring.gpg"
	gpgConfig  = "gpg.conf"
)

// gpgConf is the configuration of a home of gpg. Only the keys of the key ring are known, and each of them is trusted: there
// is no web of trust and no trust database, no key is taken from the signature or looked for anywhere, and gpg starts no
// other program. It writes nothing into the home.
func gpgConf(ring string) string {
	return strings.Join([]string{
		"no-default-keyring",
		"keyring " + ring,
		"trust-model always",
		"no-auto-key-import",
		"no-auto-key-retrieve",
		"no-auto-key-locate",
		"disable-dirmngr",
		"no-autostart",
		"no-random-seed-file",
		"batch",
		"no-tty",
	}, "\n") + "\n"
}

// gpgHome makes a home for one run of gpg in the temporary directory, which the caller removes. An error names no path.
func gpgHome(tempDir string, keys []byte) (string, error) {
	home, err := os.MkdirTemp(tempDir, "gpg-")
	if err != nil {
		return "", fmt.Errorf("git: the home of gpg cannot be made: %w", withoutPath(err))
	}
	ring := filepath.Join(home, gpgKeyring)
	for path, content := range map[string][]byte{ring: keys, filepath.Join(home, gpgConfig): []byte(gpgConf(ring))} {
		if err := os.WriteFile(path, content, 0o400); err != nil {
			_ = os.RemoveAll(home)
			return "", fmt.Errorf("git: the home of gpg cannot be written: %w", withoutPath(err))
		}
	}
	return home, nil
}

// withoutPath is the cause of the error of an operation on a file, without the name of the file.
func withoutPath(err error) error {
	if failed, ok := errors.AsType[*fs.PathError](err); ok {
		return failed.Err
	}
	return err
}

// The lines of the status of gpg that the verdict is read from (doc/DETAILS of GnuPG).
const (
	statusPrefix     = "[GNUPG:] "
	statusNewSig     = "NEWSIG"
	statusGoodSig    = "GOODSIG"
	statusValidSig   = "VALIDSIG"
	statusBadSig     = "BADSIG"
	statusErrSig     = "ERRSIG"
	statusExpSig     = "EXPSIG"
	statusExpKeySig  = "EXPKEYSIG"
	statusRevKeySig  = "REVKEYSIG"
	statusNoData     = "NODATA"
	statusUnexpected = "UNEXPECTED"
	statusConsidered = "KEY_CONSIDERED"
)

// The codes that ERRSIG ends with that the verdict tells apart: the digest algorithm is not accepted, and the key is missing,
// which gpg also says of a key that it has and cannot use; and the flag of KEY_CONSIDERED that says that the key is unusable.
const (
	errsigDigest     = "5"
	errsigNoKey      = "9"
	considerUnusable = 1
)

// VALIDSIG <fingerprint> <date> <timestamp> <expiry> <version> <reserved> <pubkey-algo> <hash-algo> <class> <primary key>.
const (
	validSigFields = 10
	validSigDigest = 7
)

// acceptedDigests are the hashes of a signature that is taken, by their number (RFC 9580, 9.5): SHA-2 and SHA-3. A signature of
// SHA-1 is refused here and not by the setting weak-digest of gpg, which holds for every signature that gpg checks and also for
// those on the key: a revocation that was made with SHA-1 would be ignored, and a key that was made with SHA-1 unusable.
var acceptedDigests = map[string]bool{"8": true, "9": true, "10": true, "11": true, "12": true, "14": true}

// judge reads the verdict of gpg from the status that verify-commit --raw writes to the standard error, with whether the
// command ended with status 0, and says whether it was told. The status of the command alone does not say it: it is 0 for a
// signature of a key that has expired.
func judge(status string, ended bool) (state VerifyState, fingerprint string, told bool) {
	seen := map[string]int{}
	said := map[string][]string{}
	// A key that gpg looked at and cannot use, as one with no user ID, is said by KEY_CONSIDERED <fingerprint> <flags> with the
	// flag 1, and gpg then says that the key is missing.
	unusable := ""
	for line := range strings.Lines(status) {
		rest, found := strings.CutPrefix(line, statusPrefix)
		fields := strings.Fields(rest)
		if !found || len(fields) == 0 {
			continue
		}
		seen[fields[0]]++
		said[fields[0]] = fields[1:]
		if fields[0] == statusConsidered && len(fields) == 3 {
			if flags, err := strconv.Atoi(fields[2]); err == nil && flags&considerUnusable != 0 {
				unusable = fields[1]
			}
		}
	}
	// The last field of VALIDSIG is the fingerprint of the primary key, also when a subkey signed.
	primary := ""
	if fields := said[statusValidSig]; len(fields) > 0 {
		primary = fields[len(fields)-1]
	}
	switch {
	case seen[statusRevKeySig] > 0:
		return KeyRevoked, primary, true
	case seen[statusExpKeySig] > 0:
		return KeyExpired, primary, true
	case seen[statusExpSig] > 0:
		return SignatureExpired, primary, true
	case seen[statusBadSig] > 0:
		return BadSignature, "", true
	case seen[statusErrSig] > 0:
		// ERRSIG <keyid> <pkalgo> <hashalgo> <class> <time> <rc> <fingerprint>, where 9 says that the key is not there and 5 that
		// the hash is not accepted.
		fields := said[statusErrSig]
		if len(fields) < 7 {
			return BadSignature, "", true
		}
		key := fields[6]
		if key == "-" {
			key = fields[0]
		}
		switch {
		case fields[5] == errsigNoKey && unusable != "":
			return KeyUnusable, unusable, true
		case fields[5] == errsigNoKey:
			return NotListed, key, true
		case fields[5] == errsigDigest:
			return DigestRefused, key, true
		}
		return BadSignature, "", true
	case ended:
		if seen[statusNewSig] != 1 || seen[statusGoodSig] != 1 || seen[statusValidSig] != 1 || len(said[statusValidSig]) < validSigFields {
			return BadSignature, "", true
		}
		if !acceptedDigests[said[statusValidSig][validSigDigest]] {
			return DigestRefused, primary, true
		}
		return Verified, primary, true
	case seen[statusNoData] > 0 || seen[statusUnexpected] > 0:
		return BadSignature, "", true
	}
	return "", "", false
}
