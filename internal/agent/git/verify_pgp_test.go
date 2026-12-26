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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treebind/treebind/internal/agent/pgptest"
)

// pgpCommit makes a commit of the tree of HEAD on top of it, which the signer signs.
func (r *signingRepo) pgpCommit(signer pgptest.Signer) string {
	r.t.Helper()
	tree := strings.TrimSpace(r.plain("rev-parse", "HEAD^{tree}"))
	return strings.TrimSpace(r.plain(append(signer.Settings(), subcommandCommitTree, "-S", "-p", "HEAD", "-m", "made", tree)...))
}

// pgpVerifying gives the Runner the armored public keys.
func (r *signingRepo) pgpVerifying(keys string, change ...func(*Options)) *Runner {
	return r.runner(append([]func(*Options){func(o *Options) {
		o.Verification = Verification{PublicKeys: keys}
	}}, change...)...)
}

// recording is a program that writes its arguments to a file and then runs the program of the name, and the file.
func (r *signingRepo) recording(name string) (program, record string) {
	r.t.Helper()
	real, err := exec.LookPath(name)
	if err != nil {
		r.t.Skipf("%s is not installed", name)
	}
	record = r.marker("ran-" + name)
	return r.script("recording-"+name, "echo \"$*\" >> '"+record+"'\nexec '"+real+"' \"$@\""), record
}

func ran(record string) bool {
	said, _ := os.ReadFile(record)
	return len(said) != 0
}

// withSignature is the commit whose signature is the block, and whose message is the one of the commit.
func (r *signingRepo) withSignature(commit, block string) string {
	r.t.Helper()
	return r.forged(commit, func(text string) string {
		head, message, _ := strings.Cut(text, "\n\n")
		head, _, _ = strings.Cut(head, "\ngpgsig ")
		return head + "\ngpgsig " + strings.ReplaceAll(strings.TrimSuffix(block, "\n"), "\n", "\n ") + "\n\n" + message
	})
}

// signatureBlockOf is the armor that signs the commit, as the header holds it.
func (r *signingRepo) signatureBlockOf(commit string) string {
	r.t.Helper()
	kind, block := signatureOf([]byte(r.plain("cat-file", "commit", commit)), SHA1)
	if kind != pgpSignature {
		r.t.Fatalf("the commit %s has no OpenPGP signature", commit)
	}
	return string(block)
}

func verify(t *testing.T, runner *Runner, commit string) Verdict {
	t.Helper()
	verdict, err := runner.VerifyCommit(context.Background(), commit)
	if err != nil {
		t.Fatalf("VerifyCommit: %v", err)
	}
	return verdict
}

func TestACommitSignedByAListedOpenPGPKeyIsVerifiedAndNamesThePrimaryKey(t *testing.T) {
	r := newSigningRepo(t)
	signer := pgptest.NewSigner(t)
	commit := r.pgpCommit(signer)

	verdict := verify(t, r.pgpVerifying(signer.PublicKeys), commit)

	want := Verdict{State: Verified, Format: FormatOpenPGP, Fingerprint: signer.Fingerprint}
	if verdict != want {
		t.Errorf("verdict = %+v, want %+v", verdict, want)
	}
}

func TestACommitSignedByASigningSubkeyIsVerifiedAndNamesThePrimaryKey(t *testing.T) {
	r := newSigningRepo(t)
	signer := pgptest.NewSigner(t)
	signer.AddSigningSubkey(t)
	commit := r.pgpCommit(signer)

	verdict := verify(t, r.pgpVerifying(signer.PublicKeys), commit)

	if verdict.State != Verified || verdict.Fingerprint != signer.Fingerprint {
		t.Errorf("verdict = %+v, want Verified with the primary key %s", verdict, signer.Fingerprint)
	}
}

func TestAnOpenPGPKeyThatIsNotListedIsNotListedAndNamesTheKey(t *testing.T) {
	r := newSigningRepo(t)
	listed, other := pgptest.NewSigner(t), pgptest.NewSigner(t)
	commit := r.pgpCommit(other)

	verdict := verify(t, r.pgpVerifying(listed.PublicKeys), commit)

	want := Verdict{State: NotListed, Format: FormatOpenPGP, Fingerprint: other.Fingerprint}
	if verdict != want {
		t.Errorf("verdict = %+v, want %+v", verdict, want)
	}
}

func TestACommitOfAnOpenPGPKeyThatHasExpiredOrIsRevokedIsNotVerified(t *testing.T) {
	r := newSigningRepo(t)
	expired, revoked := pgptest.NewExpiredSigner(t), pgptest.NewSigner(t)
	signedByExpired, signedByRevoked := r.pgpCommit(expired), r.pgpCommit(revoked)
	revoked.Revoke(t)

	// git verify-commit ends with status 0 for the key that has expired.
	for commit, want := range map[string]Verdict{
		signedByExpired: {State: KeyExpired, Format: FormatOpenPGP, Fingerprint: expired.Fingerprint},
		signedByRevoked: {State: KeyRevoked, Format: FormatOpenPGP, Fingerprint: revoked.Fingerprint},
	} {
		keys := expired.Trust(t, revoked)
		if verdict := verify(t, r.pgpVerifying(keys), commit); verdict != want {
			t.Errorf("verdict = %+v, want %+v", verdict, want)
		}
	}
}

// gpg reads the first copy of a key from a key ring of packets, and would apply what a person meant to take back: a key that is
// listed twice, once as it was and once with its revocation, and the certificate of a revocation that is a block of its own.
func TestARevocationThatGPGWouldNotReadIsARefusedFileAndNotACommitThatIsApplied(t *testing.T) {
	r := newSigningRepo(t)
	revoked := pgptest.NewSigner(t)
	commit := r.pgpCommit(revoked)
	before := revoked.Exported(t)
	certificate := revoked.RevocationCertificate(t)
	revoked.Revoke(t)
	after := revoked.Exported(t)
	dir := tempDir(t)
	for name, content := range map[string]string{
		"the key as it was and then with its revocation": before + after,
		"the key with its revocation and then as it was": after + before,
		"the key and its certificate as a block":         before + certificate,
		"the certificate and then the key":               certificate + before,
	} {
		file := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}

		verdict, err := r.pgpVerifying(file).VerifyCommit(context.Background(), commit)

		if !SignersUnusable(err) || verdict != (Verdict{}) {
			t.Errorf("%s: verdict = %+v, %v, want a file that cannot be used", name, verdict, err)
		}
	}
	// What the key says once it is exported again is what is used.
	if verdict := verify(t, r.pgpVerifying(revoked.PublicKeys), commit); verdict.State != KeyRevoked {
		t.Errorf("the key exported again: verdict = %+v, want KeyRevoked", verdict)
	}
}

// A key that gpg 2.4 cannot read, as one of version 6 that RFC 9580 tools make, makes it find none of the other keys, and the
// message of the refusal would say that a key that is in the file is not listed.
func TestAKeyThatGPGCannotReadIsRefusedAndDoesNotHideTheOtherKeys(t *testing.T) {
	r := newSigningRepo(t)
	signer := pgptest.NewSigner(t)
	commit := r.pgpCommit(signer)
	good, err := os.ReadFile(signer.PublicKeys)
	if err != nil {
		t.Fatal(err)
	}
	unreadable := armor(publicKeyBlock, keyPacket(tagPublicKey, 6, 9, 60))
	dir := tempDir(t)
	for name, content := range map[string]string{"before": unreadable + string(good), "after": string(good) + unreadable} {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}

		verdict, err := r.pgpVerifying(file).VerifyCommit(context.Background(), commit)

		if !SignersUnusable(err) || verdict != (Verdict{}) || !strings.Contains(err.Error(), "a key of version 6") {
			t.Errorf("%s: verdict = %+v, %v, want a file that cannot be used, for the key of version 6", name, verdict, err)
		}
	}
}

// A signature that is made with SHA-1 is refused: a collision of two commits is within reach of an attacker who can make both.
// gpg takes it unless it is told not to, with the setting that the home of the agent has.
func TestACommitSignedWithSHA1IsNotVerified(t *testing.T) {
	r := newSigningRepo(t)
	weak, strong := pgptest.NewSigner(t, "--digest-algo", "SHA1"), pgptest.NewSigner(t)
	keys := weak.Trust(t, strong)

	got := verify(t, r.pgpVerifying(keys), r.pgpCommit(weak))
	if got.State != DigestRefused || got.Format != FormatOpenPGP {
		t.Errorf("a commit signed with SHA-1: verdict = %+v, want DigestRefused", got)
	}
	if got := verify(t, r.pgpVerifying(keys), r.pgpCommit(strong)); got.State != Verified {
		t.Errorf("a commit signed with SHA-256: verdict = %+v, want Verified", got)
	}
}

// The setting that refuses SHA-1 for the data of a signature also refuses it for the signatures on a key, which would make a
// revocation that was made long ago with SHA-1 ignored, and a key that was made with SHA-1 unusable.
func TestARevocationMadeWithSHA1IsHonouredAndAKeyMadeWithSHA1StillSigns(t *testing.T) {
	r := newSigningRepo(t)

	revoked := pgptest.NewRSASigner(t)
	signedByRevoked := r.pgpCommit(revoked)
	revoked.RevokeWithDigest(t, "SHA1")
	if got := verify(t, r.pgpVerifying(revoked.PublicKeys), signedByRevoked); got.State != KeyRevoked {
		t.Errorf("a key revoked with a certificate of SHA-1: verdict = %+v, want KeyRevoked", got)
	}

	old := pgptest.NewRSASigner(t, "--cert-digest-algo", "SHA1", "--digest-algo", "SHA256")
	want := Verdict{State: Verified, Format: FormatOpenPGP, Fingerprint: old.Fingerprint}
	if got := verify(t, r.pgpVerifying(old.PublicKeys), r.pgpCommit(old)); got != want {
		t.Errorf("a key whose own signatures are SHA-1, signing with SHA-256: verdict = %+v, want %+v", got, want)
	}
}

// A key whose user IDs are gone is in the file and gpg does not use it, and says that the key that signed is missing: the
// refusal must say that the key is there and cannot be used, and not that it is not listed.
func TestAListedKeyThatGPGCannotUseIsSaidSoAndNotNotListed(t *testing.T) {
	r := newSigningRepo(t)
	signer := pgptest.NewSigner(t)
	commit := r.pgpCommit(signer)
	keys := filepath.Join(tempDir(t), "keys.asc")
	if err := os.WriteFile(keys, []byte(withoutUserIDs(t, signer.Exported(t))), 0o644); err != nil {
		t.Fatal(err)
	}

	got := verify(t, r.pgpVerifying(keys), commit)

	if got.State != KeyUnusable || got.Fingerprint != signer.Fingerprint {
		t.Errorf("verdict = %+v, want KeyUnusable with the key %s", got, signer.Fingerprint)
	}
}

// withoutUserIDs is the armored keys with their user IDs, and the signatures that certify them, left out.
func withoutUserIDs(t *testing.T, armored string) string {
	t.Helper()
	data, err := keyring([]byte(armored))
	if err != nil {
		t.Fatal(err)
	}
	var kept []byte
	for certifying := false; len(data) > 0; {
		tag, _, rest, ok := nextPacket(data)
		if !ok {
			t.Fatal("a packet of the key cannot be read")
		}
		switch {
		case tag == packetUserID:
			certifying = true
		case tag == packetSignature && certifying:
		default:
			certifying = false
			kept = append(kept, data[:len(data)-len(rest)]...)
		}
		data = rest
	}
	return armor(publicKeyBlock, kept)
}

// A header gpgsig-sha256 is the signature of a repository of SHA-256, which Git does not read in a repository of SHA-1: for Git
// the commit has no signature, and the agent says so and not that gpg said nothing.
func TestACommitWhoseOnlySignatureGitDoesNotReadIsUnsigned(t *testing.T) {
	r := newSigningRepo(t)
	signer := pgptest.NewSigner(t)
	commit := r.forged(r.pgpCommit(signer), func(text string) string {
		return strings.Replace(text, "\ngpgsig ", "\ngpgsig-sha256 ", 1)
	})

	got := verify(t, r.pgpVerifying(signer.PublicKeys), commit)

	if got.State != Unsigned {
		t.Errorf("verdict = %+v, want Unsigned", got)
	}
}

func TestAnExpiredKeyInTheFileDoesNotRefuseTheCommitOfAnotherKey(t *testing.T) {
	r := newSigningRepo(t)
	signer, expired := pgptest.NewSigner(t), pgptest.NewExpiredSigner(t)
	commit := r.pgpCommit(signer)

	verdict := verify(t, r.pgpVerifying(expired.Trust(t, signer)), commit)

	if verdict.State != Verified || verdict.Fingerprint != signer.Fingerprint {
		t.Errorf("verdict = %+v, want Verified", verdict)
	}
}

func TestAnOpenPGPSignedCommitThatWasChangedDoesNotMatchItsSignature(t *testing.T) {
	r := newSigningRepo(t)
	signer := pgptest.NewSigner(t)
	changed := r.forged(r.pgpCommit(signer), func(text string) string {
		return strings.Replace(text, "\n\nmade\n", "\n\nmade by someone else\n", 1)
	})

	verdict := verify(t, r.pgpVerifying(signer.PublicKeys), changed)

	if verdict.State != BadSignature {
		t.Errorf("verdict = %+v, want BadSignature", verdict)
	}
}

func TestWhatIsNotOneDetachedSignatureIsNotGivenToGPG(t *testing.T) {
	r := newSigningRepo(t)
	signer := pgptest.NewSigner(t)
	commit := r.pgpCommit(signer)
	program, record := r.recording("gpg")
	runner := r.pgpVerifying(signer.PublicKeys, func(o *Options) { o.Verification.GPG = program })

	blocks, _, err := readArmor([]byte(r.signatureBlockOf(commit)))
	if err != nil {
		t.Fatal(err)
	}
	message := signer.SignMessage(t, "the notes of another day\n")
	for name, block := range map[string]string{
		"a signed message as a signature": strings.ReplaceAll(message, "PGP MESSAGE", "PGP SIGNATURE"),
		"two signature packets":           armor(signatureBlock, append(append([]byte{}, blocks[0].data...), blocks[0].data...)),
		"a second block":                  r.signatureBlockOf(commit) + message,
	} {
		verdict := verify(t, runner, r.withSignature(commit, block))
		if verdict.State != BadSignature || ran(record) {
			t.Errorf("%s: verdict = %+v, gpg ran: %v, want BadSignature and no run", name, verdict, ran(record))
		}
	}
}

func TestASignatureThatCarriesItsOwnKeyDoesNotListIt(t *testing.T) {
	r := newSigningRepo(t)
	listed, other := pgptest.NewSigner(t), pgptest.NewSigner(t, "--include-key-block")
	commit := r.pgpCommit(other)

	verdict := verify(t, r.pgpVerifying(listed.PublicKeys), commit)

	if verdict.State != NotListed {
		t.Errorf("verdict = %+v, want NotListed", verdict)
	}
}

func TestACommitOfAFormatThatNoKeyIsListedForIsNotListedAndRunsNoProgram(t *testing.T) {
	r := newSigningRepo(t)
	signer := pgptest.NewSigner(t)
	gpg, ranGPG := r.recording("gpg")
	keygen, ranKeygen := r.recording("ssh-keygen")

	sshOnly := r.verifying(func(o *Options) { o.Verification.GPG, o.Verification.Program = gpg, keygen })
	want := Verdict{State: NotListed, Format: FormatOpenPGP, NoKeys: true}
	if verdict := verify(t, sshOnly, r.pgpCommit(signer)); verdict != want {
		t.Errorf("verdict = %+v, want %+v", verdict, want)
	}
	pgpOnly := r.pgpVerifying(signer.PublicKeys, func(o *Options) { o.Verification.GPG, o.Verification.Program = gpg, keygen })
	want = Verdict{State: NotListed, Format: FormatSSH, NoKeys: true}
	if verdict := verify(t, pgpOnly, r.signedBy(r.key)); verdict != want {
		t.Errorf("verdict = %+v, want %+v", verdict, want)
	}
	if ran(ranGPG) || ran(ranKeygen) {
		t.Errorf("a program was run for a format that no key is listed for: gpg %v, ssh-keygen %v", ran(ranGPG), ran(ranKeygen))
	}
}

func TestARunnerThatSignsKnowsTheKeyOfItsOwnCommitWithOnlyOpenPGPKeysListed(t *testing.T) {
	r := newSigningRepo(t)
	signer := pgptest.NewSigner(t)
	runner := r.pgpVerifying(signer.PublicKeys, func(o *Options) { o.Signing = Signing{KeyFile: r.key} })

	verdict := verify(t, runner, r.signedBy(r.key))

	want := Verdict{State: NotListed, Format: FormatSSH, NoKeys: true, Fingerprint: fingerprintOf(t, r.key)}
	if verdict != want {
		t.Errorf("verdict = %+v, want %+v", verdict, want)
	}
}

func TestAFileOfPublicKeysThatCannotBeUsedIsAnErrorAndGPGIsNotRun(t *testing.T) {
	r := newSigningRepo(t)
	signer := pgptest.NewSigner(t)
	commit := r.pgpCommit(signer)
	program, record := r.recording("gpg")
	dir := tempDir(t)
	empty, private := filepath.Join(dir, "nothing"), filepath.Join(dir, "private")
	for path, content := range map[string]string{empty: "", private: armor("PRIVATE KEY BLOCK", newPacket(5, []byte("key")))} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, file := range map[string]string{"missing": filepath.Join(dir, "missing"), "a file with nothing in it": empty, "a directory": dir, "private": private} {
		runner := r.pgpVerifying(file, func(o *Options) { o.Verification.GPG = program })

		verdict, err := runner.VerifyCommit(context.Background(), commit)

		if !SignersUnusable(err) || verdict != (Verdict{}) || ran(record) {
			t.Errorf("%s: verdict = %+v, %v, gpg ran: %v, want a file that cannot be used", name, verdict, err, ran(record))
		}
		if strings.Contains(err.Error(), dir) {
			t.Errorf("%s: the message names a path: %v", name, err)
		}
	}
}

func TestWithBothFilesABrokenOneDoesNotRefuseTheOtherFormat(t *testing.T) {
	r := newSigningRepo(t)
	signer := pgptest.NewSigner(t)
	missing := filepath.Join(tempDir(t), "missing")
	brokenKeys := r.runner(func(o *Options) { o.Verification = Verification{AllowedSigners: r.allowed, PublicKeys: missing} })
	brokenSigners := r.runner(func(o *Options) {
		o.Verification = Verification{AllowedSigners: missing, PublicKeys: signer.PublicKeys}
	})

	if verdict := verify(t, brokenKeys, r.signedBy(r.key)); verdict.State != Verified {
		t.Errorf("the SSH commit: verdict = %+v, want Verified", verdict)
	}
	if verdict := verify(t, brokenSigners, r.pgpCommit(signer)); verdict.State != Verified {
		t.Errorf("the OpenPGP commit: verdict = %+v, want Verified", verdict)
	}
}

func TestTheHomeOfGPGIsInTheTemporaryDirectoryTrustsOnlyItsKeysAndIsGoneAfter(t *testing.T) {
	r := newSigningRepo(t)
	signer := pgptest.NewSigner(t)
	commit := r.pgpCommit(signer)
	real, err := exec.LookPath("gpg")
	if err != nil {
		t.Skip("gpg is not installed")
	}
	record, conf := r.marker("home"), r.marker("conf")
	program := r.script("home-gpg", "echo \"$GNUPGHOME\" > '"+record+"'\ncat \"$GNUPGHOME/gpg.conf\" > '"+conf+"'\nexec '"+real+"' \"$@\"")
	dir := tempDir(t)
	runner := r.pgpVerifying(signer.PublicKeys, func(o *Options) { o.Verification.GPG, o.Verification.TempDir = program, dir })

	if verdict := verify(t, runner, commit); verdict.State != Verified {
		t.Fatalf("verdict = %+v, want Verified", verdict)
	}

	home, _ := os.ReadFile(record)
	path := strings.TrimSpace(string(home))
	if filepath.Dir(path) != dir {
		t.Errorf("the home of gpg is %q, want one in %q", path, dir)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("the temporary directory holds %v after the check, %v", left, err)
	}
	written, _ := os.ReadFile(conf)
	for _, line := range []string{"no-default-keyring", "trust-model always", "no-auto-key-import", "no-auto-key-retrieve",
		"no-auto-key-locate", "disable-dirmngr", "no-autostart"} {
		if !strings.Contains("\n"+string(written), "\n"+line+"\n") {
			t.Errorf("gpg.conf has no line %q:\n%s", line, written)
		}
	}
}

func TestATemporaryDirectoryThatCannotBeWrittenIsAnErrorAndNotAVerdict(t *testing.T) {
	r := newSigningRepo(t)
	signer := pgptest.NewSigner(t)
	commit := r.pgpCommit(signer)
	runner := r.pgpVerifying(signer.PublicKeys, func(o *Options) {
		o.Verification.TempDir = filepath.Join(tempDir(t), "missing")
	})

	verdict, err := runner.VerifyCommit(context.Background(), commit)

	if err == nil || verdict != (Verdict{}) || SignersUnusable(err) {
		t.Errorf("verdict = %+v, %v, want an error that is not about the keys", verdict, err)
	}
}

func TestATemporaryDirectoryThatIsNotWritableOrNotADirectoryIsAnErrorAndNotAVerdict(t *testing.T) {
	r := newSigningRepo(t)
	signer := pgptest.NewSigner(t)
	commit := r.pgpCommit(signer)
	closed, file := filepath.Join(tempDir(t), "closed"), filepath.Join(tempDir(t), "file")
	if err := os.Mkdir(closed, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(closed, "probe"), nil, 0o644); err == nil {
		t.Skip("a directory with no write permission is written to, as root does")
	}
	for name, dir := range map[string]string{"a directory that is not writable": closed, "a file": file} {
		runner := r.pgpVerifying(signer.PublicKeys, func(o *Options) { o.Verification.TempDir = dir })

		verdict, err := runner.VerifyCommit(context.Background(), commit)

		if err == nil || verdict != (Verdict{}) || SignersUnusable(err) {
			t.Errorf("%s: verdict = %+v, %v, want an error that is not about the keys", name, verdict, err)
		}
	}
}

func TestTheConfigOfARepositoryCannotChangeHowAnOpenPGPSignatureIsChecked(t *testing.T) {
	r := newSigningRepo(t)
	signer := pgptest.NewSigner(t)
	commit := r.pgpCommit(signer)
	trap := r.marker("trap")
	program := r.script("trap-gpg", "echo run > '"+trap+"'")
	r.config("gpg.openpgp.program", program)
	r.config("gpg.program", program)
	r.config("gpg.format", "ssh")
	r.config("gpg.minTrustLevel", "ultimate")

	verdict := verify(t, r.pgpVerifying(signer.PublicKeys), commit)

	if verdict.State != Verified || ran(trap) {
		t.Errorf("verdict = %+v, the program of the config ran: %v", verdict, ran(trap))
	}
}

// The status of gpg alone decides, whatever status verify-commit ends with: Git of the agent's image ends with 0 for a key
// that has expired, and the Git of another system does not.
func TestTheVerdictIsReadFromTheStatusOfGPGAndNotFromItsExitStatus(t *testing.T) {
	const (
		primary = "PRIMARY"
		good    = "[GNUPG:] NEWSIG a@example.com\n[GNUPG:] GOODSIG 89A4 A\n[GNUPG:] VALIDSIG SUB 2026-01-01 1 0 4 0 22 8 00 PRIMARY\n"
		expired = "[GNUPG:] NEWSIG\n[GNUPG:] EXPKEYSIG 89A4 A\n[GNUPG:] VALIDSIG SUB 2026-01-01 1 0 4 0 22 8 00 PRIMARY\n"
	)
	for name, test := range map[string]struct {
		status      string
		ended       bool
		state       VerifyState
		fingerprint string
		told        bool
	}{
		"good":                               {good, true, Verified, primary, true},
		"good, and Git says no":              {good, false, "", "", false},
		"expired key, status 0":              {expired, true, KeyExpired, primary, true},
		"expired signature":                  {strings.Replace(good, "GOODSIG", "EXPSIG", 1), true, SignatureExpired, primary, true},
		"revoked key, status 0":              {strings.Replace(good, "GOODSIG", "REVKEYSIG", 1), true, KeyRevoked, primary, true},
		"a bad signature":                    {"[GNUPG:] NEWSIG\n[GNUPG:] BADSIG 89A4 A\n", false, BadSignature, "", true},
		"a good and a bad":                   {good + "[GNUPG:] NEWSIG\n[GNUPG:] BADSIG 89A4 A\n", true, BadSignature, "", true},
		"two good signatures":                {good + good, true, BadSignature, "", true},
		"status 0 and nothing":               {"", true, BadSignature, "", true},
		"no VALIDSIG":                        {"[GNUPG:] NEWSIG\n[GNUPG:] GOODSIG 89A4 A\n", true, BadSignature, "", true},
		"a missing key":                      {"[GNUPG:] ERRSIG 8C25 1 10 00 1 9 FINGER\n", false, NotListed, "FINGER", true},
		"a missing key with no print":        {"[GNUPG:] ERRSIG 8C25 1 10 00 1 9 -\n", false, NotListed, "8C25", true},
		"an algorithm gpg lacks":             {"[GNUPG:] ERRSIG 8C25 99 10 00 1 4 -\n", false, BadSignature, "", true},
		"a good signature made with SHA-1":   {strings.Replace(good, "22 8 00", "22 2 00", 1), true, DigestRefused, primary, true},
		"a good signature made with SHA-512": {strings.Replace(good, "22 8 00", "22 10 00", 1), true, Verified, primary, true},
		"a good signature of a hash unknown": {strings.Replace(good, "22 8 00", "22 99 00", 1), true, DigestRefused, primary, true},
		"a VALIDSIG that has no hash field":  {"[GNUPG:] NEWSIG\n[GNUPG:] GOODSIG 89A4 A\n[GNUPG:] VALIDSIG SUB 2026-01-01 1\n", true, BadSignature, "", true},
		"a hash that is not accepted":        {"[GNUPG:] NEWSIG\n[GNUPG:] KEY_CONSIDERED PRIMARY 0\n[GNUPG:] ERRSIG 8C25 1 2 00 1 5 SIGNER\n", false, DigestRefused, "SIGNER", true},
		"a listed key that gpg cannot use": {
			"[GNUPG:] NEWSIG\n[GNUPG:] KEY_CONSIDERED PRIMARY 1\n[GNUPG:] KEY_CONSIDERED PRIMARY 1\n[GNUPG:] ERRSIG 8C25 1 10 00 1 9 SIGNER\n[GNUPG:] NO_PUBKEY 8C25\n",
			false, KeyUnusable, "PRIMARY", true,
		},
		"a key that gpg considered and found usable, and then the signer is missing": {
			"[GNUPG:] NEWSIG\n[GNUPG:] KEY_CONSIDERED PRIMARY 0\n[GNUPG:] ERRSIG 8C25 1 10 00 1 9 SIGNER\n", false, NotListed, "SIGNER", true,
		},
		"no signature data":          {"[GNUPG:] NODATA 3\n", false, BadSignature, "", true},
		"a line of the message only": {"error: [GNUPG:] GOODSIG\n", false, "", "", false},
		"nothing":                    {"", false, "", "", false},
	} {
		state, fingerprint, told := judge(test.status, test.ended)
		if state != test.state || fingerprint != test.fingerprint || told != test.told {
			t.Errorf("%s: judge = %q, %q, %v, want %q, %q, %v", name, state, fingerprint, told, test.state, test.fingerprint, test.told)
		}
	}
}
