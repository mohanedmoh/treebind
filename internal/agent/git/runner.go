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

// Package git is the only way the agent starts the git binary.
//
// The volume that Git works on is shared with an application that can write
// there, and a Git command runs programs and reads files on the strength of
// what the repository, the user and the system configure: hooks, filters, a
// credential helper, an ssh command, a file:// or ext:: URL. The Runner takes all
// of that out of the hands of any file an application could write. Every command
// gets the same configuration on its command line (-c), an environment built from
// nothing, a fixed Git dir and work tree, a timeout, and a bounded output, and
// only the subcommands the agent needs can be asked for (docs/adr/0013).
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/treebind/treebind/internal/agent/reach"
)

const (
	// DefaultTimeout is how long a command may run when the caller does not say.
	// A fetch of a large repository needs a longer one, given per call.
	DefaultTimeout = 2 * time.Minute

	// DefaultMaxOutput is how much a command may write to its standard output, in a container of up to 128 MiB. One with more
	// memory takes the same part of it (maxOutputPart).
	DefaultMaxOutput = 16 << 20

	// maxOutputPart is the part of the memory limit of the container that the output of a command may take.
	maxOutputPart = 8

	// stderrLimit is how much of the end of the standard error is kept. The
	// reason a command failed is its last lines.
	stderrLimit = 64 << 10

	// termGrace is how long a command that is told to stop has to end before it is killed (docs/adr/0028).
	termGrace = 3 * time.Second

	// killGrace is how long Wait waits for the output of a command to close, once the group has been
	// killed, and after the command itself has ended. A process that left the group, which an ssh with
	// a control master can, holds the pipe open, and would otherwise hold the call.
	killGrace = 2 * time.Second

	// StopGrace is the longest that a command which is told to stop takes to end: termGrace before it is killed,
	// then killGrace for its output. What waits for a command that is stopping waits this long after the stop.
	StopGrace = termGrace + killGrace

	// defaultPath is where the programs that Git starts itself are looked for.
	defaultPath = "/usr/local/bin:/usr/bin:/bin"
)

// Options configure a Runner.
type Options struct {
	// GitDir is the repository's Git directory, and WorkTree is the directory
	// that holds its files. Both are absolute and clean, and are passed to
	// every command. Where the Git directory lives is decided in docs/adr/0016: beside
	// the synced directory, so that an application that mounts only the sub path cannot
	// reach it. Outside what the application can write is safer, because nothing it
	// writes can then be read as configuration.
	GitDir, WorkTree string

	// Git is the git binary. The first git on PATH is used when it is empty.
	Git string

	// AllowGitDirInWorkTree lets the Git directory be inside the work tree. It is
	// refused otherwise: a directory that the application can write is a
	// directory whose config, hooks and attributes it can plant, and the settings
	// of the Runner cannot neutralise all of that (docs/adr/0013). Whoever sets
	// it has decided that: docs/adr/0016 does so only for a Treebind without a
	// sub path.
	AllowGitDirInWorkTree bool

	// VerifyGitDir makes the Runner look at the Git directory before every command and refuse,
	// with an error that is ErrGitDirUntrusted, when it holds something that the agent did not
	// put there (docs/adr/0019). The agent turns it on for the checkout it syncs, whose Git
	// directory is made by the agent with an empty template.
	VerifyGitDir bool

	// IgnoreFileMode makes every command take the executable bit of the files of the work tree for unknown
	// (core.filemode=false), for a volume on which it cannot be trusted (docs/adr/0079).
	IgnoreFileMode bool

	// IgnoreCase makes every command take two names that differ only in case for one (core.ignorecase=true), for a volume
	// that is known to fold case (docs/adr/0079).
	IgnoreCase bool

	// OneThread makes Git look at the files of the work tree with one thread, in place of up to 20 (core.preloadIndex=false), for a
	// volume on which many looks at once make the kernel kill for memory (docs/adr/0106).
	OneThread bool

	// RefreshIndex lets a command that only reads, status above all, write the index back when it found files that only have another
	// date than the index says (GIT_OPTIONAL_LOCKS). The caller holds the writer lock.
	RefreshIndex bool

	// TokenSource, when it is set, makes the token that the credential helper gives, before the commands that ask the
	// repository, and again once after one that the host refused (docs/adr/0080).
	TokenSource TokenSource

	// OwnBranch is the one branch that PushReplacing may replace, for a Treebind that pushes to a branch of its own (docs/adr/0082).
	// Empty means none, and nothing is replaced. It is not the branch that the checkout follows, which is never forced.
	OwnBranch string

	// SSH says how Git connects to an ssh:// repository.
	SSH SSH

	// Token, when its File is set, is the token with which Git authenticates to the https:// repository of its URL
	// (docs/adr/0049). The Runner gives Git a credential helper that reads the file at every question, and never reads
	// the token itself.
	Token Token

	// Signing, when its KeyFile is set, signs every commit and commit-tree with it (docs/adr/0075).
	Signing Signing

	// Verification, when it has a file of signers or of public keys, lets VerifyCommit say whether the signature of a commit is
	// one of a listed key (docs/adr/0076 and 0077).
	Verification Verification

	// Cgroup is the directory of the cgroup of the container, /sys/fs/cgroup in a pod. The Runner reads from it the memory
	// limit of the container and the count of the processes that the kernel killed for memory, by which it tells a command
	// that was killed for memory from one that failed by itself (KilledForMemory). With none, it reads nothing of it.
	Cgroup string

	// CABundle is a file of certificate authorities for https hosts, in place of
	// the system's. Empty means the system's bundle, which is looked for in the
	// usual places and handed to Git by name, because that is the only way to
	// keep the bundle that a repository config names out of use.
	CABundle string

	// HTTPSProxy is the proxy that every command that asks an https:// host goes through, as http://host:port (see
	// reach.ProxyTarget), or empty for none: nothing else sends a command through a proxy, whatever the environment of the
	// agent or the config of the repository names (docs/adr/0072).
	HTTPSProxy string

	// Timeout is how long a command may run. DefaultTimeout when it is zero.
	Timeout time.Duration

	// MaxOutput is how many bytes a command may write to its standard output.
	// DefaultMaxOutput when it is zero.
	MaxOutput int64

	// Running, when it is set, is called when a command is about to run, with the longest it may take, and
	// the function it returns is called when the command has ended, in whatever way: it finished, it failed,
	// it was stopped at its timeout or it was cancelled. It is for what watches the agent for a loop that is
	// stuck (docs/adr/0030): a command takes as long as its timeout says, and is not stuck before that. It
	// is called before the Git directory is looked at, because a volume that does not answer holds that
	// look too. A command that is not run, because its subcommand is not allowed, is not told. The function
	// that it returns can be nil. What watches the agent holds one promise at a time, so it relies on the
	// commands of the agent running one at a time (docs/adr/0024), as they do.
	Running func(timeout time.Duration) (done func())

	// Asked, when it is set, is called after each command that asks the repository, ls-remote, fetch or push, has
	// run, with the error that the command returns, nil when it succeeded. It is how the agent learns whether the Git
	// host answered (AnswerOf, docs/adr/0058). It is not called for a command that was not run: one that is not
	// allowed, or one that the look at the Git directory refused. It is called in the goroutine of the command.
	Asked func(err error)

	// Identity is who the commits that the Runner makes are by, as author and as committer. The environment
	// of a Runner is built from nothing, so Git has no other place to take a name from, and one that is
	// not given here is the one of the repository config, if it has any. Both parts are given, or neither.
	// The caller checks that Git keeps them as they are written (commitmsg.ValidateAuthor): the Runner
	// only checks that an environment variable can carry them.
	Identity Identity
}

// Identity is a name and an email, as Git records them.
type Identity struct {
	Name, Email string
}

// SSH holds what Git needs to connect to an ssh:// repository.
type SSH struct {
	// Program is the ssh binary. The first ssh on PATH is used when it is empty.
	Program string
	// IdentityFile is the private key. It is the only identity offered.
	IdentityFile string
	// KnownHostsFile lists the host keys that are trusted. It is the only list
	// consulted. With none, no host is trusted and every connection fails.
	KnownHostsFile string
}

// Result is what a command wrote.
type Result struct {
	// Stdout is the standard output, as it was written. It is data, and it is
	// not filtered: a command that prints a URL prints it as it is.
	Stdout []byte
	// Stderr is the end of the standard error, with the credentials of any URL
	// removed. It is for people: Git words it for them, and the wording changes
	// between releases.
	Stderr string
}

// Runner runs Git commands on one repository. It is safe for concurrent use,
// although Git's own locks make two commands that write the same repository
// wait for or fail on one another.
type Runner struct {
	git          string
	gitDir       string
	ignoreMode   bool
	refreshIndex bool
	source       TokenSource
	ignoreCase   bool
	oneThread    bool
	ownBranch    string
	workTree     string
	verify       bool
	path         string
	ssh          SSH
	token        Token
	origin       string
	caBundle     string
	proxy        string
	signing      Signing
	verification Verification
	cgroup       cgroup
	timeout      time.Duration
	maxOutput    int64
	identity     Identity
	running      func(timeout time.Duration) func()
	asked        func(err error)

	// settings and env are computed once, because they never change.
	settings []string
	env      []string
	// check is what verify-commit gets after the settings. VerifyCommit sets it on a copy of the Runner for one call.
	check []string
}

// safePath is what a path that ends up in a command line of ssh may hold. The
// paths come from mounts and are known when the agent is built, so a character
// that a shell or ssh would read as something else is a mistake in the setup,
// and not something to quote around.
var safePath = regexp.MustCompile(`^/[A-Za-z0-9._/+@-]*$`)

// systemCABundles are the places where the usual systems keep their certificate
// authorities.
var systemCABundles = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ssl/ca-bundle.pem",
	"/etc/ssl/cert.pem",
}

// systemCABundle returns the first of them that exists, or "".
func systemCABundle() string {
	for _, path := range systemCABundles {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path
		}
	}
	return ""
}

// checkRest checks the settings of New that are not paths of a list, and fills in what it has to look up.
func checkRest(o *Options) error {
	if o.Cgroup != "" {
		if err := checkDir("Cgroup", o.Cgroup); err != nil {
			return err
		}
	}
	if err := checkProxy(o.HTTPSProxy); err != nil {
		return err
	}
	if err := findSigningProgram(&o.Signing); err != nil {
		return err
	}
	return findVerificationProgram(&o.Verification)
}

// findSigningProgram looks up ssh-keygen for a Signing that has a key and names no program.
func findSigningProgram(s *Signing) error {
	if s.KeyFile == "" || s.Program != "" {
		return nil
	}
	program, err := lookKeygen("a signing key")
	if err != nil {
		return err
	}
	s.Program = program
	return nil
}

// checkProxy refuses an address that is not one that a proxy has (see reach.ProxyTarget): it is put in a command line
// of Git, and nothing but the address of a proxy may reach it.
func checkProxy(address string) error {
	if address == "" {
		return nil
	}
	if _, _, err := reach.ProxyTarget(address); err != nil {
		return fmt.Errorf("git: HTTPSProxy %q is not usable: %w", address, err)
	}
	return nil
}

// resolve returns the path with the symbolic links in it followed as far as it
// exists. The Git directory does not exist before the first init.
func resolve(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(resolve(parent), filepath.Base(path))
}

// New checks the options and returns a Runner. It looks at the file system for the
// links in the two directories and for the system's certificate authorities, and
// changes nothing: the Git directory does not exist before the first init.
func New(o Options) (*Runner, error) {
	for _, p := range []struct{ name, value string }{
		{"GitDir", o.GitDir},
		{"WorkTree", o.WorkTree},
	} {
		if err := checkDir(p.name, p.value); err != nil {
			return nil, err
		}
	}
	// Compared as the links lead, so that a link that points into the work tree is
	// not a way around.
	if rel, err := filepath.Rel(resolve(o.WorkTree), resolve(o.GitDir)); err == nil && !o.AllowGitDirInWorkTree &&
		rel != ".." && !strings.HasPrefix(rel, "../") {
		return nil, fmt.Errorf("git: GitDir %q is inside WorkTree %q, where an application can write it; "+
			"keep it outside, or set AllowGitDirInWorkTree", o.GitDir, o.WorkTree)
	}
	for _, p := range []struct{ name, value string }{
		{"SSH.Program", o.SSH.Program},
		{"SSH.IdentityFile", o.SSH.IdentityFile},
		{"SSH.KnownHostsFile", o.SSH.KnownHostsFile},
		{"CABundle", o.CABundle},
		{"Token.File", o.Token.File},
		{"Token.Helper", o.Token.Helper},
		{"Signing.KeyFile", o.Signing.KeyFile},
		{"Signing.Program", o.Signing.Program},
		{"Signing.TempDir", o.Signing.TempDir},
		{"Verification.AllowedSigners", o.Verification.AllowedSigners},
		{"Verification.Program", o.Verification.Program},
		{"Verification.PublicKeys", o.Verification.PublicKeys},
		{"Verification.GPG", o.Verification.GPG},
		{"Verification.TempDir", o.Verification.TempDir},
	} {
		if p.value != "" && !safePath.MatchString(p.value) {
			return nil, fmt.Errorf("git: %s %q must be an absolute path of letters, digits and . _ / + @ -", p.name, p.value)
		}
	}
	if err := checkRest(&o); err != nil {
		return nil, err
	}
	var origin string
	if o.Token != (Token{}) {
		var err error
		if origin, err = o.Token.check(); err != nil {
			return nil, err
		}
	}
	if o.Timeout < 0 || o.MaxOutput < 0 {
		return nil, errors.New("git: Timeout and MaxOutput must not be negative")
	}
	if o.OwnBranch != "" {
		if err := CheckBranchName(o.OwnBranch); err != nil {
			return nil, fmt.Errorf("git: OwnBranch: %w", err)
		}
	}
	if (o.Identity.Name == "") != (o.Identity.Email == "") {
		return nil, errors.New("git: Identity needs a Name and an Email, or neither")
	}
	if strings.ContainsRune(o.Identity.Name, 0) || strings.ContainsRune(o.Identity.Email, 0) {
		return nil, errors.New("git: Identity must not contain a NUL byte, which an environment variable cannot carry")
	}

	r := &Runner{
		git:          o.Git,
		gitDir:       o.GitDir,
		workTree:     o.WorkTree,
		verify:       o.VerifyGitDir,
		ignoreMode:   o.IgnoreFileMode,
		refreshIndex: o.RefreshIndex,
		source:       o.TokenSource,
		ignoreCase:   o.IgnoreCase,
		oneThread:    o.OneThread,
		ownBranch:    o.OwnBranch,
		path:         defaultPath,
		ssh:          o.SSH,
		token:        o.Token,
		origin:       origin,
		caBundle:     o.CABundle,
		proxy:        o.HTTPSProxy,
		signing:      o.Signing,
		verification: o.Verification,
		cgroup:       cgroup(o.Cgroup),
		timeout:      o.Timeout,
		maxOutput:    o.MaxOutput,
		identity:     o.Identity,
		running:      o.Running,
		asked:        o.Asked,
	}
	if r.git == "" {
		git, err := exec.LookPath("git")
		if err != nil {
			return nil, fmt.Errorf("git: the git binary was not found: %w", err)
		}
		r.git = git
	}
	if r.ssh.Program == "" {
		// Not finding ssh is not an error here: a repository on https needs
		// none, and a Git that cannot run it says so when it is asked.
		r.ssh.Program = "ssh"
		if ssh, err := exec.LookPath("ssh"); err == nil {
			if !safePath.MatchString(ssh) {
				return nil, fmt.Errorf("git: ssh was found at %q, which has characters that a command line of ssh "+
					"cannot take; set SSH.Program to a path of letters, digits and . _ / + @ -", ssh)
			}
			r.ssh.Program = ssh
		}
	}
	if r.caBundle == "" {
		r.caBundle = systemCABundle()
	}
	if r.timeout == 0 {
		r.timeout = DefaultTimeout
	}
	if r.maxOutput == 0 {
		r.maxOutput = max(DefaultMaxOutput, r.cgroup.memoryLimit()/maxOutputPart)
	}
	r.settings = r.configArgs()
	r.env = r.environment()
	return r, nil
}

// checkDir requires an absolute, clean path that no Git setting can read as more
// than one directory. A "*" would turn safe.directory into a pattern.
func checkDir(name, path string) error {
	switch {
	case path == "":
		return fmt.Errorf("git: %s is required", name)
	case !filepath.IsAbs(path) || filepath.Clean(path) != path:
		return fmt.Errorf("git: %s %q must be an absolute, clean path", name, path)
	case strings.ContainsAny(path, "*\x00\n"):
		return fmt.Errorf("git: %s %q must not contain '*', a newline or a NUL", name, path)
	}
	return nil
}

// allowed are the subcommands the agent may run. Git runs a built-in command
// before it looks for an alias, so an alias in a repository config cannot take
// the place of any name here, and a name that is not here is refused before an
// alias could answer to it. Left out on purpose: diff, log and show, which run
// external diff programs and text converters; submodule and clone, which fetch
// submodules; add, which takes patterns and holds a lot of memory for many files
// (docs/adr/0104); gc and maintenance, which detach from the call and pack the refs; and every
// command that starts an editor, a mergetool or another program the agent does not use. repack
// is in, for the maintenance of the Git directory (docs/adr/0043): it runs in the call, and it
// packs objects and never refs.
var allowed = map[string]bool{
	subcommandCatFile: true, "checkout": true, "checkout-index": true, subcommandCommit: true,
	subcommandCommitTree: true, "diff-index": true, "diff-tree": true, subcommandFetch: true, "for-each-ref": true,
	"hash-object": true, "init": true, "ls-files": true, subcommandLsRemote: true, "ls-tree": true,
	"merge": true, "merge-base": true, subcommandPush: true, "read-tree": true, "reset": true,
	subcommandRepack: true, "rev-list": true, "rev-parse": true, "show-ref": true, "status": true, "symbolic-ref": true,
	"update-index": true, "update-ref": true, "version": true, "write-tree": true,
}

// Run runs a git subcommand, the first argument, with the rest of them, in the
// work tree, with the Runner's timeout. Put "--" before a URL or a path that comes
// from outside the agent, so that one that starts with a dash is not an option, and
// give a text as --message=<text> and not as a separate argument for the same
// reason.
func (r *Runner) Run(ctx context.Context, args ...string) (Result, error) {
	return r.RunTimeout(ctx, 0, args...)
}

// RunTimeout is Run with a timeout of its own, in place of the Runner's. It is for
// a command that is known to take long, like the first fetch of a large
// repository. Zero means the Runner's. The command is stopped when the context
// ends, whichever comes first.
func (r *Runner) RunTimeout(ctx context.Context, timeout time.Duration, args ...string) (Result, error) {
	if err := vet(args); err != nil {
		return Result{}, err
	}
	return r.run(ctx, timeout, args)
}

// RunInput is RunTimeout for a command that reads its standard input, which every other one gets empty: a list of names that is
// too long for its arguments.
func (r *Runner) RunInput(ctx context.Context, timeout time.Duration, input io.Reader, args ...string) (Result, error) {
	if err := vet(args); err != nil {
		return Result{}, err
	}
	return r.runInto(ctx, timeout, args, input, &boundedBuffer{max: r.maxOutput})
}

// List runs a git subcommand whose output is names that a NUL ends, as -z writes them, with the Runner's timeout, and returns
// them. Only the names are held, where the caller of Run holds its output, a copy of it as text and the names, and they are
// bounded as the output of Run is.
func (r *Runner) List(ctx context.Context, args ...string) ([]string, error) {
	var names []string
	var size int64
	err := r.Each(ctx, func(name string) error {
		if size += int64(len(name)) + 1; size > r.maxOutput {
			return &Error{Subcommand: args[0], Cause: ErrOutputLimit, MaxOutput: r.maxOutput}
		}
		names = append(names, name)
		return nil
	}, args...)
	if err != nil {
		return nil, err
	}
	return names, nil
}

// MaxOutput is how much of the output of a command the Runner holds, for a caller of Each that holds what it is given.
func (r *Runner) MaxOutput() int64 { return r.maxOutput }

// maxRecord is the longest record that Each takes: a path is at most a few thousand bytes, and what Git writes with
// one a few hundred.
const maxRecord = 64 << 10

// Each runs a git subcommand whose output is records that a NUL ends, as -z writes them, with the Runner's timeout,
// and calls each with every record as it comes. The output is not held, so a command that lists every file takes no
// memory for its list, and it has no limit as a whole; a record that is longer than maxRecord stops the command. An
// error of each stops the command too, and is returned. What each was given before an error is not the whole list.
func (r *Runner) Each(ctx context.Context, each func(record string) error, args ...string) error {
	return r.eachOf(ctx, nil, each, args...)
}

// eachOf is Each for a command that reads what it is asked about on its standard input.
func (r *Runner) eachOf(ctx context.Context, input io.Reader, each func(record string) error, args ...string) error {
	if err := vet(args); err != nil {
		return err
	}
	out := &boundedBuffer{max: maxRecord, each: each}
	if _, err := r.runInto(ctx, 0, args, input, out); err != nil {
		if out.err != nil {
			return out.err
		}
		return err
	}
	if out.err == nil && out.buf.Len() > 0 {
		return &Error{Subcommand: args[0], Cause: errors.New("its output ends in the middle of a record")}
	}
	return out.err
}

// EachPair is Each for a command that writes two records for each file, as diff-tree and diff-index do with --raw -z: what
// changed, and then the path. It calls each with the two of every file as they come.
func (r *Runner) EachPair(ctx context.Context, each func(change, path string) error, args ...string) error {
	return r.EachPairOf(ctx, nil, each, args...)
}

// EachPairOf is EachPair for a command that reads what it is asked about on its standard input, as diff-tree does with --stdin.
func (r *Runner) EachPairOf(ctx context.Context, input io.Reader, each func(change, path string) error, args ...string) error {
	var change string
	half := false
	err := r.eachOf(ctx, input, func(record string) error {
		if half = !half; half {
			change = record
			return nil
		}
		return each(change, record)
	}, args...)
	if err == nil && half {
		return &Error{Subcommand: args[0], Cause: errors.New("its output ends in the middle of a file")}
	}
	return err
}

// Stream runs a git subcommand and writes its standard output to out as it comes, with a timeout of its own, in place of
// the Runner's, as RunTimeout has. The output is not held, so it has no limit as a whole: the caller bounds what it reads,
// as by the size of a blob that it looked up. An error of out stops the command, and is returned.
func (r *Runner) Stream(ctx context.Context, timeout time.Duration, out io.Writer, args ...string) error {
	if err := vet(args); err != nil {
		return err
	}
	buffer := &boundedBuffer{to: out}
	if _, err := r.runInto(ctx, timeout, args, nil, buffer); err != nil {
		if buffer.err != nil {
			return buffer.err
		}
		return err
	}
	return buffer.err
}

// vet refuses what the agent may not run.
func vet(args []string) error {
	if len(args) == 0 || !allowed[args[0]] {
		name := ""
		if len(args) > 0 {
			name = args[0]
		}
		return &Error{Subcommand: name, Cause: ErrNotAllowed}
	}
	if option := refusedOption(args[0], args[1:]); option != "" {
		return &Error{Subcommand: args[0], Option: option, Cause: ErrNotAllowed}
	}
	if args[0] == subcommandRepack && !repacksWithoutServerInfo(args[1:]) {
		return &Error{Subcommand: args[0], Option: "(without -n)", Cause: ErrNotAllowed}
	}
	if args[0] == subcommandPush {
		if spec, refused := refusedRefspec(args[1:]); refused {
			if spec == "" {
				spec = "(empty)"
			}
			return &Error{Subcommand: args[0], Refspec: spec, Cause: ErrNotAllowed}
		}
	}
	return nil
}

// refusedOptions are, for a subcommand, the options that make it sign, verify or
// run a program that the settings of the Runner cannot switch off, because the
// caller asked for it. --trailer runs the command that trailer.<token>.command
// names. Git takes any unambiguous start of a long option for it, so
// "--gpg" is "--gpg-sign". A short option can be one of a cluster, as in -qS.
// The long options that more than one subcommand refuses.
const (
	optGPGSign  = "gpg-sign"
	optTextconv = "textconv"
	optExec     = "exec"
)

// subcommandCatFile is the subcommand that reads an object, which VerifyCommit reads the signature of a commit with.
const subcommandCatFile = "cat-file"

// subcommandPush is the subcommand that the guard of a push is for.
const subcommandPush = "push"

// subcommandRepack is the subcommand that has to be given -n.
const subcommandRepack = "repack"

// repacksWithoutServerInfo reports whether the options of a repack have -n, alone, before any "--". Without it a repack runs
// update-server-info, which writes info/refs and objects/info/packs, and the check of the Git directory refuses an info that is
// not empty (docs/adr/0019), so that the agent would refuse its own Git directory after its own repack. The setting
// repack.updateServerInfo does not do it on every Git: tried on 2.34.1, which writes info/refs with it set to false.
func repacksWithoutServerInfo(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == "-n" {
			return true
		}
	}
	return false
}

// noRefspec is what the error of a refused push says of a push that names no refspec.
const noRefspec = "(none)"

// What a push is never given (FR-4: never force). Each of these forces, deletes, writes more than the branch or
// changes something that is not the repository: the Git config (--set-upstream), the hooks of the host
// (--push-option), another repository (--repo) or the submodules. The one exception is PushReplacing, which builds its own
// command for the branch that the Runner owns (docs/adr/0082).
var pushLong = []string{
	"signed", "receive-pack", optExec,
	"force", "force-with-lease", "force-if-includes", "mirror", "delete", "all", "branches", "tags", "prune",
	"follow-tags", "set-upstream", "push-option", "repo", "recurse-submodules",
}

// pushShort are the short options of push that are refused: -f, -d, -u and -o.
const pushShort = "fduo"

var refusedOptions = map[string]struct {
	short bool
	// shorts are the short options that are refused, besides -S for a command that has short set.
	shorts string
	long   []string
}{
	"commit":           {short: true, long: []string{optGPGSign, "trailer"}},
	"commit-tree":      {short: true, long: []string{optGPGSign}},
	"merge":            {short: true, long: []string{optGPGSign, "verify-signatures"}},
	subcommandPush:     {shorts: pushShort, long: pushLong},
	subcommandFetch:    {long: []string{"upload-pack", optExec}},
	subcommandLsRemote: {long: []string{"upload-pack", optExec}},
	"diff-index":       {long: []string{"ext-diff", optTextconv, "output"}},
	"diff-tree":        {long: []string{"ext-diff", optTextconv, "output"}},
	"cat-file":         {long: []string{optTextconv, "filters"}},
}

// shortWithValue are the short options of those commands that take a value, which
// can follow in the same word, as in -mText. What follows is the value, not more
// options.
const shortWithValue = "mFCctusXp"

// refusedOption returns the first argument that the subcommand may not be given,
// or "". Nothing after "--" is an option. The Runner does not vet the other
// options: the arguments are the agent's own, and one that comes from outside has to
// be put after "--" or given as --name=value.
func refusedOption(subcommand string, args []string) string {
	refused := refusedOptions[subcommand]
	for _, arg := range args {
		if arg == "--" {
			return ""
		}
		if name, ok := strings.CutPrefix(arg, "--"); ok {
			name, _, _ = strings.Cut(name, "=")
			for _, long := range refused.long {
				if name != "" && strings.HasPrefix(long, name) {
					return arg
				}
			}
		} else if refused.short && signsShort(arg) {
			return arg
		} else if refused.shorts != "" && refusesShort(arg, refused.shorts) {
			return arg
		}
	}
	return ""
}

// refusesShort reports whether a word of short options has one of the letters in it, as in -qf.
func refusesShort(arg, letters string) bool {
	if !strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "--") {
		return false
	}
	return strings.ContainsAny(arg[1:], letters)
}

// refusedRefspec returns the first refspec of a push that is not a branch: one that forces (+), deletes (an
// empty source), matches many refs (*), or has a destination that is not under refs/heads/, or that has a colon, which no ref
// name has: Git splits a refspec at its last colon, so a second one hides a destination that is not a branch. A push with no refspec
// is refused too, as "(none)": it leaves what is pushed to Git, by a setting that the Runner does not pin. The
// arguments are the ones after "push": the repository is the first word that is not an option, and what comes
// after it is the refspecs. Nothing after "--" is an option.
func refusedRefspec(args []string) (string, bool) {
	var words []string
	options := true
	for _, arg := range args {
		switch {
		case options && arg == "--":
			options = false
		case options && strings.HasPrefix(arg, "-") && arg != "-":
			// An option. The ones that take a value are refused already, or are not given.
		default:
			words = append(words, arg)
		}
	}
	if len(words) < 2 {
		return noRefspec, true
	}
	for _, spec := range words[1:] {
		source, destination, hasDestination := strings.Cut(spec, ":")
		if !hasDestination {
			destination = source
		}
		if source == "" || strings.HasPrefix(spec, "+") || strings.Contains(spec, "*") || strings.Contains(destination, ":") ||
			!strings.HasPrefix(destination, "refs/heads/") || len(destination) == len("refs/heads/") {
			return spec, true
		}
	}
	return "", false
}

// signsShort reports whether a word of short options has -S in it. The word ends at
// an option that takes a value, because the rest of it is that value.
func signsShort(arg string) bool {
	if !strings.HasPrefix(arg, "-") {
		return false
	}
	for _, c := range arg[1:] {
		if c == 'S' {
			return true
		}
		if strings.ContainsRune(shortWithValue, c) {
			return false
		}
	}
	return false
}

// MinGitMajor and MinGitMinor are the oldest Git release whose options the Runner
// relies on: GIT_ATTR_SOURCE came with 2.41 (its source has the variable from the
// tag v2.41.0 and not at v2.40.1). An older Git ignores what it does not know, so
// the protections would be missing without a failure. The image of the agent
// carries a newer one, and CheckVersion asks the Git that is run.
const (
	MinGitMajor = 2
	MinGitMinor = 41
)

var gitVersion = regexp.MustCompile(`^git version (\d+)\.(\d+)`)

// CheckVersion returns an error when the Git that the Runner starts is older than
// MinGitMajor.MinGitMinor. The agent calls it once at start.
func (r *Runner) CheckVersion(ctx context.Context) error {
	result, err := r.Run(ctx, "version")
	if err != nil {
		return err
	}
	out := strings.TrimSpace(string(result.Stdout))
	m := gitVersion.FindStringSubmatch(out)
	if m == nil {
		return fmt.Errorf("git: cannot read a version from %s", quote(out))
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	if major < MinGitMajor || (major == MinGitMajor && minor < MinGitMinor) {
		return fmt.Errorf("git: %q is older than %d.%d, which the protections of the Runner need", out, MinGitMajor, MinGitMinor)
	}
	return nil
}

// run starts git and waits for it. It does not look at the subcommand, so a test
// can use the ones the agent does not.
func (r *Runner) run(ctx context.Context, timeout time.Duration, args []string) (Result, error) {
	if r.source == nil || len(args) == 0 || !asksRepository[args[0]] {
		return r.runInto(ctx, timeout, args, nil, &boundedBuffer{max: r.maxOutput})
	}
	return r.runWithToken(ctx, timeout, args)
}

// runWithToken runs a command that asks the repository, with the token that the source makes: the source is asked before it, and
// a command that the host refuses is run once more after a renewal, which the source refuses when it made a token a moment ago.
// The error of a command that the host refused says that the token was the source's.
func (r *Runner) runWithToken(ctx context.Context, timeout time.Duration, args []string) (Result, error) {
	sub := args[0]
	if err := r.askSource(ctx, r.source.Ensure); err != nil {
		return Result{}, &Error{Subcommand: sub, Cause: &tokenFailure{err: err}, Auth: authFailed(err), FromSource: true}
	}
	result, err := r.runInto(ctx, timeout, args, nil, &boundedBuffer{max: r.maxOutput})
	if !AuthenticationFailed(err) {
		return result, err
	}
	var renewed bool
	renewErr := r.askSource(ctx, func(ctx context.Context) (err error) {
		renewed, err = r.source.Renew(ctx)
		return err
	})
	switch {
	case renewErr != nil && authFailed(renewErr):
		// The host refuses the App itself, which says more than that it refused the token that was held.
		return result, &Error{Subcommand: sub, Cause: &tokenFailure{err: renewErr, renewal: true}, Auth: true, FromSource: true}
	case renewErr == nil && renewed:
		result, err = r.runInto(ctx, timeout, args, nil, &boundedBuffer{max: r.maxOutput})
	}
	return result, fromSource(err)
}

// fromSource marks the error of a command that the host refused as one of a token that a source made.
func fromSource(err error) error {
	if failure, ok := errors.AsType[*Error](err); ok && failure.Auth {
		failure.FromSource = true
	}
	return err
}

// askSource calls the source with the loop promised that it takes a while.
func (r *Runner) askSource(ctx context.Context, ask func(context.Context) error) error {
	if r.running != nil {
		if done := r.running(tokenWait); done != nil {
			defer done()
		}
	}
	return ask(ctx)
}

// runInto is run with what the command reads, which is nothing when it is nil, and the buffer that takes the standard output.
func (r *Runner) runInto(ctx context.Context, timeout time.Duration, args []string, stdin io.Reader, stdout *boundedBuffer) (Result, error) {
	if timeout <= 0 {
		timeout = r.timeout
	}
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	if r.running != nil {
		if done := r.running(timeout); done != nil {
			defer done()
		}
	}
	// While this runs, no lock file in the Git directory is known to be stale (RemoveStaleLocks).
	defer begin(r.gitDir)()
	format, err := r.Format()
	if err != nil && r.verify {
		return Result{}, &Error{Subcommand: sub, Cause: err}
	}

	ctx, cancelTimeout := context.WithTimeoutCause(ctx, timeout, ErrTimeout)
	defer cancelTimeout()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	// A commit that would be signed is not made when the key cannot be used, and nothing is written.
	if r.signing.KeyFile != "" && signs(sub) {
		if _, err := SigningPublicKey(ctx, r.signing.Program, r.signing.KeyFile); err != nil {
			return Result{}, &Error{Subcommand: sub, Cause: fmt.Errorf("%w: %w", ErrSigningKey, err)}
		}
	}

	stdout.overflow = func() { cancel(ErrOutputLimit) }
	stdout.stop = func() { cancel(nil) }
	stderr := &tailBuffer{max: stderrLimit}

	cmd := r.command(ctx, args)
	if format == SHA256 {
		cmd.Env = append(slices.Clip(cmd.Env), attributesFrom(format)) // the last one counts
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	// Without one Stdin is nil, which is the null device: nothing can be asked.
	cmd.Stdin = stdin

	// The kills for memory in the container so far, so that a command that one ended is told from one that failed by itself.
	before, counted := r.cgroup.oomCounts()
	err = cmd.Run()
	result := Result{Stderr: r.withoutToken(Redact(stderr.String()))}
	if stdout.each == nil {
		result.Stdout = stdout.buf.Bytes()
	}
	if sub == subcommandPush {
		// The reason that the host gave for each ref. What any other command writes there is Git's own.
		result.Stdout = []byte(r.withoutToken(string(result.Stdout)))
	}
	failure := classify(ctx, sub, timeout, stdout, result.Stderr, err)
	// A command that ended by itself and was not let in for the key of the host, which only a command that asks a
	// repository over ssh can be.
	if e, ok := errors.AsType[*Error](failure); ok && e.ExitCode != 0 {
		e.HostKey = refusedHostKey(sshHostName(args), result.Stderr)
		e.Replied = asksRepository[sub] && len(result.Stdout) > 0
		if after, ok := r.cgroup.oomCounts(); counted && ok && after.kills > before.kills {
			e.OOMKilled, e.OverLimit, e.MemoryLimit = true, after.overLimit > before.overLimit, r.cgroup.memoryLimit()
		}
	}
	if r.asked != nil && asksRepository[sub] {
		r.asked(failure)
	}
	return result, failure
}

// command builds the command without starting it. The process gets a group of its
// own, so that a timeout can stop it and what it started, an ssh for one, and
// not only the process that Git started first.
//
// A command that is stopped is told to end first, with SIGTERM to the whole group, and is killed,
// the group with it, when it is still there after termGrace. Git removes the lock files that it holds
// when it is told to end, and cannot when it is killed (docs/adr/0028), so a stop that kills at once
// leaves a lock that fails every command after it. The kill after the grace is sent whether or not
// the leader has ended: what Git started and did not end for SIGTERM, an ssh for one, is killed too.
// The system does not give the number of a group away while a process is in it, and in the process
// namespace of the sync pod a number is not reused within seconds.
func (r *Runner) command(ctx context.Context, args []string) *exec.Cmd {
	line := slices.Concat(r.settings, args)
	if r.signing.KeyFile != "" && len(args) > 0 && signs(args[0]) {
		// -S is the Runner's to give: a caller cannot ask for it (refusedOptions), and a merge makes no commit of its own.
		line = slices.Concat(r.settings, signingSettings(r.signing), []string{args[0], "-S"}, args[1:])
	}
	if len(args) > 0 && args[0] == subcommandVerifyCommit {
		line = slices.Concat(r.settings, r.check, args)
	}
	cmd := exec.CommandContext(ctx, r.git, line...)
	cmd.Dir = r.workTree
	cmd.Env = r.env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		pid := cmd.Process.Pid
		// A negative pid is the whole group.
		err := syscall.Kill(-pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		if err != nil {
			return err
		}
		time.AfterFunc(termGrace, func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
		return nil
	}
	// Wait gives up on the output of the command, and kills the first process of it, only when the
	// group has had its chance to end and to be killed.
	cmd.WaitDelay = StopGrace
	return cmd
}

// classify turns what happened into an Error, or into nil when the command
// succeeded within its limits. A command that wrote too much has failed even if it
// ended with status 0 before it could be stopped. Why the context ended decides
// next, because a killed command exits with a status that says nothing about why.
func classify(ctx context.Context, sub string, timeout time.Duration, stdout *boundedBuffer, stderr string, err error) error {
	// Git ended with status 0 but something that it started holds the output open.
	// The command itself succeeded.
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	if err == nil && !stdout.over {
		return nil
	}
	e := &Error{Subcommand: sub, Stderr: errorStderr(stderr), Timeout: timeout, MaxOutput: stdout.max}
	switch cause := context.Cause(ctx); {
	case stdout.over:
		e.Cause = ErrOutputLimit
	case errors.Is(cause, ErrTimeout):
		e.Cause = ErrTimeout
	case ctx.Err() != nil:
		e.Cause = fmt.Errorf("%w: %w", ErrCanceled, cause)
	default:
		e.Cause = err
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			e.ExitCode = exit.ExitCode()
			// Git runs in another process, so a full volume reaches the agent only as the words of its message.
			e.Errno = volumeErrno(stderr)
			e.Auth = authenticationFailed(sub, stderr)
			e.Certificate = certificateRefused(stderr)
			e.CertificateFile = e.Certificate && certificateFileRefused(stderr)
		}
	}
	return e
}

// errorStderr is the part of the standard error that goes into an error message:
// the last lines, on one line.
func errorStderr(stderr string) string {
	const limit = 2048
	if len(stderr) > limit {
		stderr = stderr[len(stderr)-limit:]
	}
	return strings.Join(strings.Fields(strings.ToValidUTF8(stderr, "")), " ")
}

// boundedBuffer keeps what is written to it, up to max bytes. Past that it keeps
// nothing, says so, and calls overflow once, which stops the command. It never
// fails a write: a pipe that nobody reads would block the command, and a
// command stopped for its output must not be able to wait for the reader.
type boundedBuffer struct {
	max      int64
	buf      bytes.Buffer
	over     bool
	overflow func()
	// each, when it is set, is given every record that a NUL ends, and max is the longest record and not the whole.
	// err is what it returned, after which it is given no more and stop is called.
	each func(string) error
	err  error
	stop func()
	// to, when it is set, is given all that is written, and there is no max. err is what it returned, after which it is given
	// no more and stop is called.
	to io.Writer
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.over || b.err != nil {
		return len(p), nil
	}
	if b.to != nil {
		if _, b.err = b.to.Write(p); b.err != nil {
			b.stop()
		}
		return len(p), nil
	}
	if b.each != nil {
		written := len(p)
		for {
			end := bytes.IndexByte(p, 0)
			if end < 0 || int64(b.buf.Len()+end) > b.max {
				break
			}
			b.buf.Write(p[:end])
			p = p[end+1:]
			if b.err = b.each(b.buf.String()); b.err != nil {
				b.stop()
				return written, nil
			}
			b.buf.Reset()
		}
		if int64(b.buf.Len()+len(p)) > b.max {
			b.over = true
			b.overflow()
			return written, nil
		}
		b.buf.Write(p)
		return written, nil
	}
	if int64(b.buf.Len()+len(p)) > b.max {
		b.over = true
		b.overflow()
		return len(p), nil
	}
	return b.buf.Write(p)
}

// tailBuffer keeps the last max bytes that are written to it.
type tailBuffer struct {
	max       int
	buf       []byte
	truncated bool
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = slices.Clone(t.buf[len(t.buf)-t.max:])
		t.truncated = true
	}
	return len(p), nil
}

// String returns what was kept. When the beginning was dropped the first line is
// cut off, whole: the cut can fall inside a URL, and the part of a URL that is
// left could be the credential without the scheme that redact looks for.
func (t *tailBuffer) String() string {
	s := string(t.buf)
	if t.truncated {
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			s = s[i+1:]
		} else {
			s = ""
		}
	}
	return s
}

// urlCredentials matches the userinfo of a URL, what stands between the scheme
// and the "@": a user name, a token or user:password. It reaches the last "@" of
// the word, because a password may hold a "/", a "?" or an "@" that Git prints as
// it is, and it would rather take a little too much of a URL than leave a part of
// a password. The user of an ssh URL is removed with the rest, because there is no
// telling which is which.
var urlCredentials = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^\s'"]*@`)

// urlQuery matches the query of a URL. A host can take a token there.
var urlQuery = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://[^\s?#]*)\?[^\s#'"]*`)

// redact removes what looks like a credential in a URL: its userinfo and its
// query. Git prints the URLs it fails on, and a person could have put a token in
// one.
func Redact(s string) string {
	s = urlCredentials.ReplaceAllString(s, "${1}<redacted>@")
	return urlQuery.ReplaceAllString(s, "${1}?<redacted>")
}
