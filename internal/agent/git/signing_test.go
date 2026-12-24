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
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	signerEmail = "signer@example.com"
	signature   = "-----BEGIN SSH SIGNATURE-----"
)

// sshKeygen is the program that makes and uses the keys of the tests, which skip without it.
func sshKeygen(t *testing.T) string {
	t.Helper()
	program, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen is not installed")
	}
	return program
}

// signingKey makes an ed25519 key with the passphrase at path, and returns the path.
func signingKey(t *testing.T, path, passphrase string) string {
	t.Helper()
	out, err := exec.Command(sshKeygen(t), "-q", "-t", "ed25519", "-N", passphrase, "-C", "a comment", "-f", path).CombinedOutput()
	if err != nil {
		t.Fatalf("ssh-keygen: %v: %s", err, out)
	}
	return path
}

// signingRepo is a repository with one commit, a key to sign with and the file of the signers that Git verifies it with.
type signingRepo struct {
	*repo
	key, allowed string
}

func newSigningRepo(t *testing.T) *signingRepo {
	t.Helper()
	r := newRepo(t, insideWork)
	dir := tempDir(t)
	key := signingKey(t, filepath.Join(dir, "key"), "")
	public, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	allowed := filepath.Join(dir, "allowed")
	if err := os.WriteFile(allowed, []byte(signerEmail+" "+strings.Join(strings.Fields(string(public))[:2], " ")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return &signingRepo{repo: r, key: key, allowed: allowed}
}

// signing gives the Runner the key, and an author, which a commit needs.
func (r *signingRepo) signing(change ...func(*Options)) *Runner {
	return r.runner(append([]func(*Options){func(o *Options) {
		o.Signing = Signing{KeyFile: r.key}
		o.Identity = Identity{Name: "Signer", Email: signerEmail}
	}}, change...)...)
}

// verified says that plain Git verifies the signature of the commit with the allowed signers. It names ssh-keygen, so that a
// program that the config of the repository names does not stand in for it.
func (r *signingRepo) verified(commit string) bool {
	_, err := r.plainErr(r.env(), "-c", "gpg.format=ssh", "-c", "gpg.ssh.program=ssh-keygen",
		"-c", "gpg.ssh.allowedSignersFile="+r.allowed, "verify-commit", commit)
	return err == nil
}

func (r *signingRepo) signed(commit string) bool {
	return strings.Contains(r.plain("cat-file", "commit", commit), signature)
}

// commitTreeOf makes, with the Runner, a commit of the tree of HEAD on top of it.
func (r *signingRepo) commitTreeOf(runner *Runner) (string, error) {
	tree := strings.TrimSpace(r.plain("rev-parse", "HEAD^{tree}"))
	result, err := r.run(runner, subcommandCommitTree, tree, "-p", "HEAD", "-m", "made")
	return strings.TrimSpace(string(result.Stdout)), err
}

func (r *signingRepo) head() string { return strings.TrimSpace(r.plain("rev-parse", "HEAD")) }

func (r *signingRepo) objects() string { return r.plain("count-objects", "-v") }

func TestACommitAndACommitTreeOfARunnerWithAKeyAreSignedAndVerify(t *testing.T) {
	r := newSigningRepo(t)
	r.write("new.txt", "new\n")
	runner := r.signing()
	if _, err := r.run(runner, stage("new.txt")...); err != nil {
		t.Fatal(err)
	}

	if _, err := r.run(runner, "commit", "--quiet", "--cleanup=verbatim", "--message=one"); err != nil {
		t.Fatal(err)
	}
	made, err := r.commitTreeOf(runner)
	if err != nil {
		t.Fatal(err)
	}

	for label, commit := range map[string]string{"the commit": r.head(), "the commit-tree": made} {
		if !r.signed(commit) || !r.verified(commit) {
			t.Errorf("%s %s is not signed with the key: signed %t", label, commit, r.signed(commit))
		}
	}
}

func TestARunnerWithNoKeySignsNothing(t *testing.T) {
	r := newSigningRepo(t)
	made, err := r.commitTreeOf(r.signing(func(o *Options) { o.Signing = Signing{} }))

	if err != nil || r.signed(made) {
		t.Errorf("commit-tree = %v, signed %t, want a commit with no signature", err, r.signed(made))
	}
}

// Only a commit and a commit-tree are signed: a merge makes a commit of its own, and it stays unsigned, and the signing
// program is run for no other command.
func TestNothingButACommitAndACommitTreeRunsTheSigningProgram(t *testing.T) {
	r := newSigningRepo(t)
	ran := r.marker("ran")
	program := r.script("recording-keygen", "echo \"$*\" >> '"+ran+"'\nexec '"+sshKeygen(t)+"' \"$@\"")
	runner := r.signing(func(o *Options) { o.Signing.Program = program })
	r.plain("branch", "other")
	r.write("a.txt", "mine\n")
	r.plain(cmdAdd, "a.txt")
	r.plain("-c", "user.name=T", "-c", "user.email=t@example.com", cmdCommit, "-q", "-m", "on main")
	r.plain("checkout", "-q", "other")
	r.write("b.txt", "theirs\n")
	r.plain(cmdAdd, "b.txt")
	r.plain("-c", "user.name=T", "-c", "user.email=t@example.com", cmdCommit, "-q", "-m", "on other")
	r.plain("checkout", "-q", "main")

	for _, command := range [][]string{{cmdRevParse, refHead}, {"status", flagPorcelain}, {cmdForEachRef}, {"merge", "--no-edit", "other"}} {
		if _, err := r.run(runner, command...); err != nil {
			t.Fatalf("%v: %v", command, err)
		}
	}

	if said, _ := os.ReadFile(ran); len(said) != 0 {
		t.Errorf("the signing program was run for a command that is not a commit: %s", said)
	}
	if r.signed(r.head()) {
		t.Error("the commit of the merge is signed, which only commit and commit-tree are")
	}
}

// What cannot be used as a key fails before the command runs: nothing is written, and the ref does not move.
func TestAKeyThatCannotBeUsedRunsNothingAndSaysSo(t *testing.T) {
	r := newSigningRepo(t)
	dir := tempDir(t)
	public, err := os.ReadFile(r.key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	private, err := os.ReadFile(r.key)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, content []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for name, key := range map[string]string{
		"encrypted":      signingKey(t, filepath.Join(dir, "encrypted"), "a passphrase"),
		"not a key":      write("junk", []byte("not a key\n")),
		"a public key":   write("public", public),
		"not there":      filepath.Join(dir, "missing"),
		"a cut off file": write("cut", private[:len(private)/2]),
		// ssh-keygen wants the line that ends a key to end with a newline, which a value put in a Secret can lose.
		"with no last newline": write("nonewline", []byte(strings.TrimRight(string(private), "\n"))),
	} {
		t.Run(name, func(t *testing.T) {
			runner := r.signing(func(o *Options) { o.Signing = Signing{KeyFile: key} })
			r.write("staged.txt", name+"\n")
			r.plain(cmdAdd, "staged.txt")
			before, objects := r.head(), r.objects()

			_, commitErr := r.run(runner, "commit", "--quiet", "--message=x")
			_, treeErr := r.commitTreeOf(runner)

			for label, err := range map[string]error{"commit": commitErr, "commit-tree": treeErr} {
				if !SigningKeyUnusable(err) || !errors.Is(err, ErrSigningKey) {
					t.Errorf("%s with a key that is %s: %v, want the key said to be unusable", label, name, err)
				}
			}
			if r.head() != before || r.objects() != objects {
				t.Errorf("something was written with a key that is %s", name)
			}
			if staged := r.plain("diff", "--cached", "--name-only"); !strings.Contains(staged, "staged.txt") {
				t.Errorf("the index lost what was staged: %q", staged)
			}
			r.plain("reset", "-q", "HEAD", "--", "staged.txt")
		})
	}
}

// A config of the repository names another program, key and format: the -c of the Runner beats it, and the check of the Git
// directory refuses the section before Git starts.
func TestTheConfigOfARepositoryCannotChangeWhatSignsAndWithWhat(t *testing.T) {
	r := newSigningRepo(t)
	trapped := r.marker("trapped")
	trap := r.script("trap", "echo trapped >> '"+trapped+"'")
	r.config("gpg.ssh.program", trap)
	r.config("gpg.program", trap)
	r.config("user.signingkey", filepath.Join(tempDir(t), "other"))
	r.config("gpg.format", "openpgp")
	r.config("commit.gpgsign", "false")

	made, err := r.commitTreeOf(r.signing())

	if err != nil || !r.verified(made) {
		t.Errorf("commit-tree = %v, verified %t: the config of the repository changed the signing", err, err == nil && r.verified(made))
	}
	if said, _ := os.ReadFile(trapped); len(said) != 0 {
		t.Errorf("the program of the repository config ran: %s", said)
	}
	_, err = r.commitTreeOf(r.signing(func(o *Options) { o.VerifyGitDir = true }))
	if _, ok := errors.AsType[*GitDirError](err); !ok {
		t.Errorf("with the check of the Git directory: %v, want it refused for the section [gpg]", err)
	}
}

func TestTheFileThatIsSignedIsWrittenToTheTemporaryDirectoryThatIsGiven(t *testing.T) {
	r := newSigningRepo(t)
	ran := r.marker("ran")
	program := r.script("recording-keygen", "echo \"$*\" >> '"+ran+"'\nexec '"+sshKeygen(t)+"' \"$@\"")
	temp := tempDir(t)

	if _, err := r.commitTreeOf(r.signing(func(o *Options) { o.Signing.Program, o.Signing.TempDir = program, temp })); err != nil {
		t.Fatal(err)
	}

	said, err := os.ReadFile(ran)
	if err != nil {
		t.Fatal(err)
	}
	var signed bool
	for line := range strings.SplitSeq(string(said), "\n") {
		if !strings.Contains(line, "-Y sign") {
			continue
		}
		signed = true
		fields := strings.Fields(line)
		if file := fields[len(fields)-1]; !strings.HasPrefix(file, temp+"/") {
			t.Errorf("the file to sign is %s, want one in %s", file, temp)
		}
	}
	if !signed {
		t.Fatalf("the signing program was not run to sign: %s", said)
	}
}

func TestThePublicKeyAndItsFingerprintAreTheOnesOfSSHKeygen(t *testing.T) {
	r := newSigningRepo(t)

	public, err := SigningPublicKey(context.Background(), "", r.key)
	if err != nil {
		t.Fatal(err)
	}
	print, err := Fingerprint(public)
	if err != nil {
		t.Fatal(err)
	}

	listed, err := exec.Command(sshKeygen(t), "-lf", r.key+".pub").Output()
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Fields(string(listed))[1]; print != want {
		t.Errorf("Fingerprint = %s, want %s", print, want)
	}
	if !strings.HasPrefix(public, "ssh-ed25519 ") {
		t.Errorf("the public key is %q", public)
	}
	if _, err := Fingerprint("not a key"); err == nil {
		t.Error("Fingerprint of what is no public key is no error")
	}
}

func TestNewRefusesASigningPathThatACommandLineCannotTake(t *testing.T) {
	r := newSigningRepo(t)
	for name, signing := range map[string]Signing{
		"a key with a space":     {KeyFile: "/etc/treebind/a key"},
		"a relative key":         {KeyFile: "key"},
		"a program with a space": {KeyFile: r.key, Program: "/usr/bin/ssh keygen"},
		"a temporary directory":  {KeyFile: r.key, TempDir: "tmp"},
	} {
		if _, err := New(Options{GitDir: r.gitDir, WorkTree: r.work, Git: r.git, Signing: signing, AllowGitDirInWorkTree: true}); err == nil {
			t.Errorf("New with %s was accepted", name)
		}
	}
}

// ssh-keygen refuses to run as a user that has no entry in /etc/passwd, which is the case of a sync pod that a platform gives a
// user ID, with the image's own file. The key is fine then, and the hint that blames it would send a person to the wrong place.
func TestAUserWithNoPasswdEntryIsToldApartFromAKeyThatCannotBeUsed(t *testing.T) {
	r := newSigningRepo(t)
	noUser := filepath.Join(tempDir(t), "ssh-keygen")
	script := "#!/bin/sh\necho 'No user exists for uid 1000650000' >&2\nexit 255\n"
	if err := os.WriteFile(noUser, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r.write("staged.txt", "x\n")
	r.plain(cmdAdd, "staged.txt")

	_, err := r.run(r.signing(func(o *Options) { o.Signing = Signing{KeyFile: r.key, Program: noUser} }), "commit", "--quiet", "--message=x")

	if !SigningKeyUnusable(err) || !SigningNeedsPasswdEntry(err) {
		t.Errorf("err = %v, want a key that cannot be used because the user has no entry in the passwd file", err)
	}

	_, err = r.run(r.signing(func(o *Options) { o.Signing = Signing{KeyFile: filepath.Join(tempDir(t), "missing")} }), "commit", "--quiet", "--message=x")

	if !SigningKeyUnusable(err) || SigningNeedsPasswdEntry(err) {
		t.Errorf("err = %v, want a key that cannot be used and that is not the passwd file", err)
	}
	if SigningNeedsPasswdEntry(nil) || SigningNeedsPasswdEntry(errors.New("No user exists for uid 1")) {
		t.Error("an error that is not a key that cannot be used is taken for a user with no entry")
	}
}
