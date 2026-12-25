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

// Package checkout makes the checkout of the repository on the claim, or opens the one
// that is there (docs/adr/0017).
//
// It never writes over data it did not put there. A directory that is empty, or that
// matches the branch exactly, becomes the checkout; any other directory is refused and
// left as it is. A Git directory that is already there is opened only when it belongs to
// the repository and branch that the Treebind names.
//
// Everything goes through the Runner of internal/agent/git, so the protections of
// docs/adr/0013 apply to every command. Git is not run against a Git directory that holds
// something the agent did not put there: Open looks at it first, and the Runner looks again
// before every command (docs/adr/0019).
package checkout

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/treebind/treebind/internal/agent/config"
	"github.com/treebind/treebind/internal/agent/diskspace"
	"github.com/treebind/treebind/internal/agent/git"
	"github.com/treebind/treebind/internal/agent/layout"
	"github.com/treebind/treebind/internal/agent/owed"
	"github.com/treebind/treebind/internal/agent/pushed"
	"github.com/treebind/treebind/internal/agent/statefile"
	"github.com/treebind/treebind/internal/agent/subtree"
)

// DefaultFetchTimeout is how long the first fetch and the checkout may take. A large
// repository over a slow link needs far longer than the Runner's own timeout.
const DefaultFetchTimeout = 30 * time.Minute

// gitDirDocsURL is where a user finds how the agent keeps its Git directory, and how to put
// right one that the agent refuses.
const gitDirDocsURL = "https://github.com/treebind/treebind/blob/main/docs/git-directory.md"

// memoryDocsURL is where a user finds how much memory and room a large repository needs, and how a kill for memory looks.
const memoryDocsURL = "https://github.com/treebind/treebind/blob/main/docs/checkout.md#memory-and-room-for-a-large-repository"

// MemoryHint is what the message of a step adds to the error of a Git command when the kernel killed Git, or a process that
// it started, for memory while it ran (git.KilledForMemory), and is empty for any other error. Every try needs the memory
// again, from the start for a first checkout, whose fetch keeps no progress of a try that was cut off. What to do depends on
// what ran out (git.Error.OverLimit): the container's own limit, or, where that cannot be told, the node or a limit above the
// container's as well. The pull and the push take it from here.
func MemoryHint(err error) string {
	failure, ok := errors.AsType[*git.Error](err)
	if !ok || !failure.OOMKilled {
		return ""
	}
	if failure.OverLimit {
		return "; a large repository or a large file can need more memory than the sync container has, and every try needs it " +
			"again: give the container more with spec.agent.resources.limits.memory, as " + memoryDocsURL + " says"
	}
	return "; a large repository or a large file can need more memory than the sync container has, or the node ran short of " +
		"memory, and every try needs it again: give the container more with spec.agent.resources.limits.memory, and set " +
		"spec.agent.resources.requests.memory to what it needs, so that it runs on a node that has it, as " + memoryDocsURL + " says"
}

// ListHint is what the message of a step adds when a list of files is longer than the agent takes (git.ErrOutputLimit), which
// grows with the memory limit of the container (git.DefaultMaxOutput).
const ListHint = "; the agent takes a longer list in a container with more memory: give it more with " +
	"spec.agent.resources.limits.memory, as " + memoryDocsURL + " says"

// SigningHint is what the message of a step adds to the error of a commit whose signing key cannot be used
// (git.SigningKeyUnusable). The commit step, the pull and the push take it from here.
const SigningHint = "; the commit cannot be signed: put an SSH private key with no passphrase in the Secret that " +
	"spec.commit.signing.sshKeySecretRef names; the next try reads a changed Secret, with no restart"

// SigningPasswdHint is what the message of a step adds instead of SigningHint when the key is not what is wrong:
// ssh-keygen refuses to run as a user ID that has no entry in /etc/passwd (git.SigningNeedsPasswdEntry), and the image
// has one for 65532 only.
const SigningPasswdHint = "; the commit cannot be signed: ssh-keygen refuses a user ID that has no entry in /etc/passwd, " +
	"and the image has one only for 65532: tell the operator to give the sync pods a passwd file, as " +
	"https://github.com/treebind/treebind/blob/main/docs/pod-security.md#any-user-id says"

// SigningHintOf returns what the message of a SigningFailed for err adds to the words of Git.
func SigningHintOf(err error) string {
	if git.SigningNeedsPasswdEntry(err) {
		return SigningPasswdHint
	}
	return SigningHint
}

// VerificationHint is what the message of a VerificationFailed ends with: what to do, which is the same for a commit that is
// not signed and for a file of keys that cannot be used (docs/adr/0076 and 0077).
const VerificationHint = ". Nothing was written to the directory. Push a commit that a listed key signed, or list the key in a " +
	"ConfigMap that spec.repository.verification names; the next try reads the files again, with no restart"

// VerificationPasswdHint is what the message says when the user of the pod has no entry in /etc/passwd, which ssh-keygen needs to
// check a signature as it does to make one (git.VerifyNeedsPasswdEntry). The signature is not what is wrong.
const VerificationPasswdHint = ". Nothing was written to the directory. ssh-keygen refuses a user ID that has no entry in " +
	"/etc/passwd, and the image has one only for 65532: tell the operator to give the sync pods a passwd file, as " +
	"https://github.com/treebind/treebind/blob/main/docs/pod-security.md#any-user-id says"

// CheckSigned returns nil when the runner verifies nothing, or when the commit is signed by a key that its files of keys list.
// Otherwise it is an *Error with ReasonVerificationFailed whose message says which of the verdicts it is (refusal), or that a
// file of keys cannot be used. A failure to ask is a ReasonCheckoutFailed, and is never taken for a commit that passed. The
// first checkout and the pull both call it before they write a file (docs/adr/0076 and 0077).
func CheckSigned(ctx context.Context, runner *git.Runner, commit string) *Error {
	return CheckSignedOrBy(ctx, runner, commit, "")
}

// CheckSignedOrBy is CheckSigned for a commit that the agent may have signed itself: one whose good signature is of the SSH key with
// the fingerprint own, which the file of signers does not have to list. The push of a directory of the repository stands on the tip that
// the checkout holds, which is the agent's own last commit after a push, and its signature vouches for everything below it. An empty
// own is no key.
func CheckSignedOrBy(ctx context.Context, runner *git.Runner, commit, own string) *Error {
	if !runner.Verifies() {
		return nil
	}
	short := commit[:min(len(commit), 12)]
	verdict, err := runner.VerifyCommit(ctx, commit)
	switch {
	case git.VerifyNeedsPasswdEntry(err):
		failure := fail(ReasonVerificationFailed, "the signature of the commit %s was not checked%s", short, VerificationPasswdHint)
		failure.Err = err
		return failure
	case git.SignersUnusable(err):
		failure := fail(ReasonVerificationFailed, "the commit %s was not verified, because %v%s", short, err, VerificationHint)
		failure.Err = err
		return failure
	case err != nil:
		return fail(ReasonCheckoutFailed, "the signature of the commit %s cannot be checked: %v", short, err)
	}
	// The agent signs with SSH, so its own key is an SSH fingerprint, whatever format a fingerprint of another key has.
	ownCommit := verdict.State == git.NotListed && verdict.Format == git.FormatSSH && own != "" && verdict.Fingerprint == own
	if verdict.State == git.Verified || ownCommit {
		return nil
	}
	return refusal(short, verdict)
}

// refusal is the error of a commit whose signature is not one that the agent applies, which says what is wrong with it.
func refusal(short string, verdict git.Verdict) *Error {
	key := ""
	if verdict.Fingerprint != "" {
		key = " with the key " + verdict.Fingerprint
	}
	signed := "the commit " + short + " is signed" + key
	why := "the commit " + short + " has more than one signature, or one that is neither SSH nor OpenPGP"
	switch verdict.State {
	case git.Unsigned:
		why = "the commit " + short + " has no signature, and spec.repository.verification asks for one of a key that the Treebind lists"
	case git.NotListed:
		switch {
		case verdict.NoKeys && verdict.Format == git.FormatOpenPGP:
			why = "the commit " + short + " is signed with OpenPGP, and spec.repository.verification names no OpenPGP keys (openPGPKeysConfigMapRef)"
		case verdict.NoKeys:
			why = "the commit " + short + " is signed with SSH, and spec.repository.verification names no allowed signers (allowedSignersConfigMapRef)"
		case verdict.Format == git.FormatOpenPGP:
			why = signed + ", which the file of OpenPGP public keys does not list"
		default:
			why = signed + ", which the file of allowed signers does not list, or lists for a time that the commit is not in"
		}
	case git.KeyExpired:
		why = signed + ", which has expired"
	case git.KeyRevoked:
		why = signed + ", which is revoked"
	case git.KeyUnusable:
		why = signed + ", which the file of OpenPGP public keys lists but gpg cannot use: it has no user ID, or no key that may sign"
	case git.DigestRefused:
		why = signed + ", but with a hash that is not accepted, such as SHA-1"
	case git.SignatureExpired:
		why = "the signature of the commit " + short + " has expired"
	case git.BadSignature:
		why = "the signature of the commit " + short + " does not match the commit"
		if verdict.Format == git.FormatOpenPGP {
			why += ", or is a signature of a text, as gpg makes with textmode in gpg.conf, which the agent does not accept"
		}
	}
	return fail(ReasonVerificationFailed, "%s%s", why, VerificationHint)
}

// Outcome says what Open did.
type Outcome string

// The outcomes of a checkout that is usable. They are reasons in the sense of
// docs/adr/0004: users and tooling will match on them.
const (
	// Cloned means the branch was fetched into an empty directory and checked out.
	Cloned Outcome = "Cloned"
	// Adopted means the directory was not empty and matched the branch exactly, so it
	// became the checkout without a file being written.
	Adopted Outcome = "Adopted"
	// Reopened means a checkout from an earlier start was there and belongs to the
	// repository and branch.
	Reopened Outcome = "Reopened"
)

// The reasons of an Error. Each distinct cause has its own, and they are API like the
// outcomes.
const (
	// ReasonDirectoryNotEmpty means the directory holds files that are not the branch's,
	// and the agent does not write over data it did not put there. Nothing was touched.
	ReasonDirectoryNotEmpty = "DirectoryNotEmpty"
	// ReasonRepositoryMismatch means the Git directory that is there is of another
	// repository, or follows another branch than the one the Treebind names.
	ReasonRepositoryMismatch = "RepositoryMismatch"
	// ReasonBranchNotFound means the repository has no such branch, or no default branch
	// to follow.
	ReasonBranchNotFound = "BranchNotFound"
	// ReasonSigningFailed means that a commit was to be signed (spec.commit.signing) and the key cannot be used, so
	// that nothing was committed: nothing is ever committed unsigned in its place. The commit step, a pull that resolves a
	// conflict and a push of a directory of the repository all say it, and a later try reads the key again.
	ReasonSigningFailed = "SigningFailed"
	// ReasonVerificationFailed means that spec.repository.verification is set and the commit that would become the tip of the
	// directory is not signed by a key that the Treebind lists, or a file of keys cannot be used, so that nothing was written:
	// with the field set, nothing is applied that was not verified. The first checkout and the pull both say it, and a later
	// try reads the file and asks the repository again.
	ReasonVerificationFailed = "VerificationFailed"
	// ReasonReservedPath means the branch has a file at the path where the agent keeps its
	// own state, and a checkout would write it there.
	ReasonReservedPath = "ReservedPath"
	// ReasonFetchFailed means a command that asks the repository failed: the host cannot
	// be reached, its host key is not trusted for another cause than a change or a missing
	// line, as for one that known_hosts marks as revoked, or the repository does not exist. A
	// host that refused the credentials is ReasonAuthenticationFailed, and a host key that
	// known_hosts does not list is ReasonHostKeyMismatch or ReasonHostKeyUnknown.
	ReasonFetchFailed = "FetchFailed"
	// ReasonAuthenticationFailed means the Git host did not let the agent in: it refused the token or the key, as for
	// one that is wrong, expired or revoked, or a push with one that has no write access, or it asked for a credential
	// that the agent does not have for it (docs/adr/0049). A 403 of a fetch is ReasonFetchFailed. It is the reason of the pull and the push for the same cause, and it
	// clears at the first command that the host lets in, as after the Secret was rotated.
	ReasonAuthenticationFailed = "AuthenticationFailed"
	// ReasonCertificateNotTrusted means that Git did not talk to the https:// host because its certificate does not
	// verify or does not name it, or because the file of the certificate authorities could not be used.
	ReasonCertificateNotTrusted = "CertificateNotTrusted"
	// ReasonHostKeyMismatch means ssh did not accept the key that the Git host offered: known_hosts lists keys for the
	// host and it is none of them, as after the host changed its key, or when something else answers in its place
	// (docs/adr/0056). It is the reason of the pull and the push for the same cause.
	ReasonHostKeyMismatch = "HostKeyMismatch"
	// ReasonHostKeyUnknown means known_hosts lists no key at all for the Git host, under the name that ssh looks up.
	ReasonHostKeyUnknown = "HostKeyUnknown"
	// ReasonCheckoutFailed means the agent could not make the checkout on the volume.
	ReasonCheckoutFailed = "CheckoutFailed"
	// ReasonInsufficientSpace means the volume has too little room: the step was not run, or the volume refused a write for
	// it (docs/adr/0051). It is the reason of the pull, the commit and the push for the same cause.
	ReasonInsufficientSpace = diskspace.ReasonInsufficientSpace
	// ReasonGitDirUnsafe means the Git directory holds something that the agent did not put
	// there, such as a config key, a hook, a file in info or the alternates of the object
	// store, which could make Git run a program or read from another place (docs/adr/0019), or
	// that the agent cannot look at it to tell.
	// Git is not run against it from the step that found it on, whichever step that was, and
	// the Git directory is left as it is. It is the reason of the preflight check GitDir for
	// the same cause.
	ReasonGitDirUnsafe = "GitDirUnsafe"
)

// Error is a checkout that was refused or that failed. The message is for people and holds
// no credential: what Git wrote has the credentials of any URL removed (docs/adr/0013).
type Error struct {
	// Reason is one of the reasons above.
	Reason string
	// Message says what is wrong and what to do about it.
	Message string
	// Err is the error underneath, if any.
	Err error
	// Fetched is set on the failure of a try that asked the repository for objects, which the next try asks for again, when the
	// room on the volume was lacking (ReasonInsufficientSpace) or Git was killed for memory (git.KilledForMemory), so that the
	// caller waits longer for it (docs/adr/0051).
	Fetched bool
}

// Error returns the message.
func (e *Error) Error() string { return e.Message }

// Unwrap returns the error underneath.
func (e *Error) Unwrap() error { return e.Err }

// Options say what to check out and where.
type Options struct {
	// Layout is where the agent's files are. Its work tree is where the files go, and its
	// Git directory is where the history goes.
	Layout layout.Layout
	// URL is the address of the repository. It is given to every command that needs it and
	// is not stored in the config, so a change of it is picked up, and it never sits next to
	// a credential (NFR-3). A fetch still names it in the reflog line it writes, which holds
	// no credential, because the CRD does not admit one in a URL.
	URL string
	// Branch is the branch to follow, or empty for the default branch of the repository.
	Branch string
	// Path is the directory of the repository that is the synced directory (spec.repository.path), or empty for the whole
	// repository. The files of the checkout are then the ones of that directory at the root, and its branch is a branch of
	// snapshots of it (docs/adr/0036).
	Path string
	// FoldsCase says that the volume holds one file for two names that differ only in case, so a commit that has such a
	// pair is refused (docs/adr/0079).
	FoldsCase bool
	// CaseUnknown says that FoldsCase is set because the volume could not be measured, and may not fold.
	CaseUnknown bool
	// Git are the settings of the Runner: the git binary, ssh and the CA bundle. GitDir,
	// WorkTree and AllowGitDirInWorkTree are taken from Layout, and VerifyGitDir is always
	// set.
	Git git.Options
	// FetchTimeout is how long the first fetch and the checkout may take.
	// DefaultFetchTimeout when it is zero.
	FetchTimeout time.Duration
	// Free says what the volume has free, which is asked before a fetch and before the files are written. diskspace.Of when
	// nil.
	Free diskspace.Probe
	// OweHooks says that the agent has hooks that are told of the files that a pull brings, and so of the ones of a first checkout,
	// which leaves a run owed from nothing (docs/adr/0093).
	OweHooks bool
}

// ReasonCaseCollision means a commit has two names that differ only in case, and the volume holds one of such a pair.
const ReasonCaseCollision = "CaseCollision"

// Result is what Open made.
type Result struct {
	// Outcome says what Open did.
	Outcome Outcome
	// Branch is the branch that the checkout follows.
	Branch string
	// Commit is the commit the checkout is at, or empty when the branch has none yet: the
	// repository has no commits, and the first sync makes the first one.
	Commit string
	// Source is, for a directory of the repository, the commit of the repository that Commit is the snapshot of, which is the one a
	// person can look up. It is empty for the whole repository, and when the checkout is at a commit of its own.
	Source string
	// Uncompared is set when a checkout was reopened and the branch was not fetched for want of room (docs/adr/0051), so that it was
	// not compared with the repository: the first pull that fetches does that (pull.Options.Uncompared).
	Uncompared bool
	// Warning says what the checkout could not do that does not fail it, such as counting the room of the files that it wrote. It
	// is empty when there is nothing to say.
	Warning string
}

// Test hook, replaced only by tests.
//
// beforeCheckout is called after the marker is written and before the first file is, which
// is where a crash would leave the directory half written.
var beforeCheckout func() error

// Open makes the checkout, or opens the one that is there, and returns what it did. A
// refusal or a failure is an *Error. Nothing is changed in the work tree unless the
// directory is empty, or has the files of an unfinished first checkout of the agent's own.
func Open(ctx context.Context, o Options) (Result, error) {
	if o.URL == "" {
		return Result{}, errors.New("checkout: the URL of the repository is not set")
	}
	if err := config.CheckBranch(o.Branch); err != nil {
		return Result{}, fmt.Errorf("checkout: the branch %q %w", o.Branch, err)
	}
	if err := config.CheckRepoPath(o.Path); err != nil {
		return Result{}, fmt.Errorf("checkout: the path %q %w", o.Path, err)
	}
	if o.FetchTimeout == 0 {
		o.FetchTimeout = DefaultFetchTimeout
	}
	// The Runner looks before every command as well. Looking here first, before anything is
	// made, means that a refusal changes nothing, not even the synced directory, and that a Git
	// directory that cannot be read is said before the repository is asked anything. What
	// cannot be looked at is not run Git against, which is a refusal too.
	if err := git.VerifyGitDir(o.Layout.GitDir, o.Layout.WorkTree); err != nil {
		if _, refused := errors.AsType[*git.GitDirError](err); !refused {
			return Result{}, &Error{
				Reason: ReasonGitDirUnsafe, Err: err,
				Message: fmt.Sprintf("the agent cannot look at what is in %s: %v. Git is not run against what it cannot look at. "+
					"Make it readable by the agent, which owns it, or empty it for the agent to make it again; see %s",
					o.Layout.GitDir, err, gitDirDocsURL),
			}
		}
		return Result{}, fail(ReasonCheckoutFailed, "the Git directory cannot be looked at: %v", err)
	}
	if err := o.Layout.MakeWorkTree(); err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "the synced directory cannot be made: %v", err)
	}

	runner, err := git.New(o.runnerOptions())
	if err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "Git cannot be set up: %v", err)
	}

	c := &checkout{Options: o, git: runner}
	return c.open(ctx)
}

// runnerOptions are the settings of the Runner for the checkout: the directories of the
// layout, and a look at the Git directory before every command, so that Git is not run
// against one that holds something the agent did not put there (docs/adr/0019).
func (o Options) runnerOptions() git.Options { return RunnerOptions(o.Layout, o.Git) }

// RunnerOptions are the settings of the Runner for the checkout that a layout describes: the
// directories of the layout, and a look at the Git directory before every command, so that Git
// is not run against one that holds something the agent did not put there (docs/adr/0019).
// What else the agent runs against the checkout, the pull for one, takes them from here.
func RunnerOptions(l layout.Layout, g git.Options) git.Options { return l.RunnerOptions(g) }

// checkout is one call of Open.
type checkout struct {
	Options
	git *git.Runner
	// branch is the branch that is followed, once it is known.
	branch string
	// projector makes the snapshots of the directory, and is nil for the whole repository.
	projector *subtree.Projector
	// warning is what the result says that the checkout could not do (Result.Warning).
	warning string
}

func (c *checkout) open(ctx context.Context) (Result, error) {
	// A checkout is of the directory it was made for, or of the whole repository, and is not changed to the other (FR-18). It is
	// judged first, before the repository is asked or a file is read: nothing goes over the network for a checkout that is refused,
	// and a host that is down is not what the Treebind is told. A Git directory that has no commit is a first checkout that did not
	// finish, which is judged afresh whatever it was made for, with the rules that protect a volume that holds data (ADR 0017): a
	// start that was stopped before the marker was written must not be refused for it.
	if c.hasRepository() {
		if refusal, err := c.judgePath(ctx); err != nil || refusal != nil {
			if err != nil {
				return Result{}, err
			}
			return Result{}, refusal
		}
	}
	remote, err := c.askRemote(ctx)
	if err != nil {
		return Result{}, err
	}
	c.branch = remote.branch
	if c.Path != "" {
		c.projector, err = subtree.New(subtree.Options{Layout: c.Layout, Git: c.Git, Path: c.Path, Branch: c.branch})
		if err != nil {
			return Result{}, fail(ReasonCheckoutFailed, "Git cannot be set up: %v", err)
		}
	}
	if c.hasRepository() {
		return c.existing(ctx, remote)
	}
	return c.first(ctx, remote)
}

// existing handles a Git directory that holds a repository.
func (c *checkout) existing(ctx context.Context, remote remoteState) (Result, error) {
	// Empty when HEAD is not on a branch: the command answers with exit status 1.
	head, _, err := c.try(ctx, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "the Git directory %s cannot be read: %v", c.Layout.GitDir, err)
	}
	_, born, err := c.try(ctx, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "the checkout in %s cannot be read: %v", c.Layout.GitDir, err)
	}
	if born {
		if head != headsPrefix+c.branch {
			return Result{}, c.otherBranch(head)
		}
		return c.reopen(ctx, remote)
	}

	// HEAD has no commit: a first checkout that did not finish, or one that was refused.
	// The marker says whether the files in the directory are the agent's own.
	if head == headsPrefix+c.branch {
		if sha, ok := c.readMarker(); ok {
			return c.resume(ctx, sha, remote)
		}
	}
	// Only what the agent made is cleared, and a repository that has not a commit may still
	// be somebody's: it may hold a stash, notes or hooks.
	foreign, err := c.foreign(ctx)
	if err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "the checkout in %s cannot be read: %v", c.Layout.GitDir, err)
	}
	if foreign != "" {
		return Result{}, fail(ReasonRepositoryMismatch,
			"the Git directory %s holds %s, which Treebind did not make, and has no commit on the branch %s. It is left as "+
				"it is; empty it to start again", c.Layout.GitDir, foreign, c.branch)
	}
	if err := c.clearGitDir(); err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "the unfinished checkout in %s cannot be cleared: %v", c.Layout.GitDir, err)
	}
	return c.first(ctx, remote)
}

// otherBranch is the refusal of a checkout that follows another branch than the Treebind
// does, or none. Treebind does not switch it: it may hold changes.
func (c *checkout) otherBranch(head string) *Error {
	if head == "" {
		return fail(ReasonRepositoryMismatch,
			"the checkout in %s follows no branch, and the Treebind follows the branch %s. Treebind does not switch a "+
				"checkout that may hold changes. Empty %s to start again; commits that were not pushed are lost with it",
			c.Layout.GitDir, c.branch, c.Layout.GitDir)
	}
	followed := describeHead(head)
	return fail(ReasonRepositoryMismatch,
		"the checkout in %s follows the branch %s, and the Treebind follows the branch %s. Treebind does not switch a "+
			"checkout that may hold changes. Set repository.branch to %s to keep following it, or empty %s to start again "+
			"on %s; commits that were not pushed are lost with it",
		c.Layout.GitDir, followed, c.branch, followed, c.Layout.GitDir, c.branch)
}

// agentMade are the entries that the agent's own init, fetch and checkout leave at the top
// of a Git directory. A directory that has others was made by somebody else: a default
// template adds hooks, info and a description.
var agentMade = map[string]bool{
	"HEAD": true, "config": true, "objects": true, "refs": true, "logs": true, "index": true, "index.lock": true,
}

// foreign returns the name of something in the Git directory that the agent did not make, or
// an empty string when it all looks like its own: only the entries it makes, and no ref but
// the ones it fetches.
func (c *checkout) foreign(ctx context.Context) (string, error) {
	entries, err := os.ReadDir(c.Layout.GitDir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if !agentMade[entry.Name()] {
			return entry.Name(), nil
		}
	}
	out, err := c.git.Run(ctx, "for-each-ref", "--format=%(refname)")
	if err != nil {
		return "", err
	}
	for ref := range strings.Lines(string(out.Stdout)) {
		if ref = strings.TrimSpace(ref); !strings.HasPrefix(ref, remotePrefix) && !subtree.IsOwnRef(ref) {
			return ref, nil
		}
	}
	return "", nil
}

// first makes the checkout where there is none: the Git directory is empty.
func (c *checkout) first(ctx context.Context, remote remoteState) (Result, error) {
	empty, err := c.workTreeEmpty()
	if err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "the synced directory %s cannot be read: %v", c.Layout.WorkTree, err)
	}
	if err := c.makeGitDir(ctx, remote); err != nil {
		return Result{}, err
	}
	if c.Path != "" {
		// Before the first file of the checkout, as the marker of the first checkout is, so that a checkout with a commit has it.
		if err := c.writePathMarker(); err != nil {
			return Result{}, fail(ReasonCheckoutFailed, "the state directory %s cannot be written to: %v", c.Layout.StateDir, err)
		}
	} else {
		// A checkout of the whole repository has no marker. One that is left from a checkout of a directory, which a person who
		// started again by emptying the Git directory did not empty beside it, is not what this one is made for.
		c.removePathMarker()
	}
	// Neither is what the checkout before this one pushed to a branch of its own the work of this one (docs/adr/0107).
	if err := statefile.Remove(c.Layout.StateDir, pushed.Name); err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "what an earlier checkout pushed cannot be forgotten in the state directory %s: %v",
			c.Layout.StateDir, err)
	}

	outcome := Cloned
	if !empty {
		outcome = Adopted
	}
	if remote.tip == "" {
		// The repository has no commits, so nothing can be overwritten, and the first sync
		// commits whatever is in the directory.
		return c.result(ctx, outcome)
	}

	tip, err := c.fetch(ctx, remote.tip, false)
	if err != nil {
		// A directory that the branch does not have is a refusal that leaves nothing, as a directory that holds data is: the history
		// that was fetched for it is not kept for a mistake in a name.
		if refusal, ok := errors.AsType[*Error](err); ok && refusal.Reason == ReasonPathNotFound {
			return Result{}, c.refuse(refusal)
		}
		// So is a fetch that a full volume cut off, or one whose Git, or the snapshot of the directory after it, was killed for
		// memory, whose objects and packs the next try, which has no marker to resume, fetches again: their room is given back now,
		// and not after the longer wait.
		if short, ok := errors.AsType[*Error](err); ok && (short.Fetched || git.KilledForMemory(short.Err)) {
			short.Fetched = true
			return Result{}, c.refuse(short)
		}
		return Result{}, err
	}
	if err := c.checkReserved(ctx, tip); err != nil {
		return Result{}, c.refuse(err)
	}
	// Nothing is written of a commit that the volume cannot hold as it is.
	if err := c.checkCollisions(ctx, tip); err != nil {
		// The next try fetches the whole branch again, so it waits longer each time.
		err.Fetched = err.Reason == ReasonCaseCollision
		return Result{}, c.refuse(err)
	}
	// Before the room for the files is asked and before the first file or the marker is written.
	if err := c.checkSigned(ctx, tip); err != nil {
		return Result{}, c.refuse(err)
	}
	var result Result
	if empty {
		// Taken back as a refusal is, before a file or the marker is written: the directory is still not the agent's, and what
		// was fetched gives its room back.
		if err := c.roomForFiles(ctx, tip); err != nil {
			err.Fetched = true
			return Result{}, c.refuse(err)
		}
		result, err = c.populate(ctx, tip)
	} else {
		result, err = c.adopt(ctx, tip)
	}
	if short, ok := errors.AsType[*Error](err); ok && (short.Reason == ReasonInsufficientSpace || git.KilledForMemory(short.Err)) {
		if _, marked := c.readMarker(); !marked {
			// A first checkout with no marker is made again from the start, with the fetch, by the next try: the room of what was
			// fetched is given back now, and the next try waits as long as one that had no room for the files.
			short.Fetched = true
			return Result{}, c.refuse(short)
		}
	}
	return result, err
}

// populate writes the files of the commit into the directory and makes the branch. The
// marker is written first and removed last, and the branch is made by the checkout
// itself, after the files, so a branch with a commit means a checkout that finished.
func (c *checkout) populate(ctx context.Context, tip string) (Result, error) {
	if err := c.writeMarker(tip); err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "the state directory %s cannot be written to: %v", c.Layout.StateDir, err)
	}
	c.owe()
	if beforeCheckout != nil {
		if err := beforeCheckout(); err != nil {
			return Result{}, fail(ReasonCheckoutFailed, "%v", err)
		}
	}
	// --force: the files in the directory are the agent's own, from an unfinished attempt,
	// or there are none. -b and not -B: the branch has no commit here, and a branch that has
	// one is not to be moved.
	if _, err := c.git.RunTimeout(ctx, c.FetchTimeout, "checkout", "--quiet", "--force", "-b", c.branch, tip); err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "the files cannot be written to %s: %v", c.Layout.WorkTree, err)
	}
	c.removeMarker()
	return c.result(ctx, Cloned)
}

// adopt makes a directory that is not empty the checkout, if it matches the branch
// exactly: with the index set to the commit, no file is modified, missing or extra. An
// empty directory is not a file, holds no data and is left as it is. The files are not
// written to, and are compared as they are, with no filter and no conversion
// (docs/adr/0013).
func (c *checkout) adopt(ctx context.Context, tip string) (Result, error) {
	if _, err := c.git.RunTimeout(ctx, c.FetchTimeout, "read-tree", tip); err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "the files in %s cannot be compared: %v", c.Layout.WorkTree, err)
	}
	// --modified reports the files that are deleted too.
	args := []string{"ls-files", "-z", "--modified", "--others"}
	if c.Layout.GitDirInWorkTree {
		// The state directory is the agent's, not part of what is compared.
		args = append(args, "--exclude=/"+config.StateDirName)
	}
	out, err := c.git.RunTimeout(ctx, c.FetchTimeout, args...)
	if err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "the files in %s cannot be compared: %v", c.Layout.WorkTree, err)
	}
	if differing := splitZ(string(out.Stdout)); len(differing) > 0 {
		return Result{}, c.refuse(fail(ReasonDirectoryNotEmpty,
			"%s is not empty and does not match the branch %s: %s. Treebind does not write over data it did not put there. "+
				"Empty the directory, or make it hold exactly the files of the branch",
			c.Layout.WorkTree, c.branch, describeFiles(differing)))
	}
	c.owe()
	if _, err := c.git.Run(ctx, "update-ref", headsPrefix+c.branch, tip); err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "the branch %s cannot be made: %v", c.branch, err)
	}
	return c.result(ctx, Adopted)
}

// owe leaves the hooks of the agent, when it has any, a run that is owed from nothing, because they were told of none of the files
// of a first checkout. It is before the branch is made, so that a checkout with a commit has it. One that cannot be kept does not
// hold the checkout back, and is said in the warning.
func (c *checkout) owe() {
	if !c.OweHooks {
		return
	}
	if err := owed.SetAll(c.Layout.StateDir); err != nil {
		c.warning = strings.Trim(c.warning+"; the hooks are not told of the files of this checkout: "+err.Error(), "; ")
	}
}

// reopen opens a checkout from an earlier start, after checking that it shares history
// with the branch of the repository that the Treebind names. That tells a Git directory
// of the same repository, whatever address it is reached at, from one of another, which
// a sync that follows the remote could otherwise overwrite local work with.
func (c *checkout) reopen(ctx context.Context, remote remoteState) (Result, error) {
	c.removeMarker()
	if err := c.checkHeld(ctx, "HEAD"); err != nil {
		return Result{}, err
	}
	if remote.tip == "" {
		// The repository has no commits: there is nothing to compare with.
		return c.result(ctx, Reopened)
	}
	if _, err := c.fetch(ctx, remote.tip, true); err != nil {
		// A start is not stopped for want of room: the commits that wait would never be pushed, nor the objects packed. The pull
		// that follows asks for the room again and says so (docs/adr/0051).
		if short, ok := errors.AsType[*Error](err); !ok || short.Reason != ReasonInsufficientSpace {
			return Result{}, err
		}
		result, err := c.result(ctx, Reopened)
		result.Uncompared = true
		return result, err
	}
	_, related, err := c.try(ctx, "merge-base", headsPrefix+c.branch, remotePrefix+c.branch)
	if err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "the checkout in %s cannot be compared with the repository: %v", c.Layout.GitDir, err)
	}
	if !related {
		return Result{}, c.mismatch()
	}
	return c.result(ctx, Reopened)
}

// mismatch is the refusal of a checkout whose history the branch of the repository does not share.
func (c *checkout) mismatch() *Error {
	return fail(ReasonRepositoryMismatch,
		"the checkout in %s has no history in common with the branch %s of the repository. It is of another repository, "+
			"and Treebind does not sync it with this one. Empty %s to start again, or set the URL back",
		c.Layout.GitDir, c.branch, c.Layout.GitDir)
}

// resume finishes a first checkout that stopped half way, which the marker says the agent
// started in a directory that was empty.
func (c *checkout) resume(ctx context.Context, sha string, remote remoteState) (Result, error) {
	_, present, err := c.try(ctx, "rev-parse", "--verify", "--quiet", sha+"^{commit}")
	if err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "the checkout in %s cannot be read: %v", c.Layout.GitDir, err)
	}
	if !present {
		// The commit the marker names is gone, for example because the objects were lost. The
		// files are still the agent's own, so check out what the branch is at now.
		if remote.tip == "" {
			return Result{}, fail(ReasonCheckoutFailed,
				"the unfinished checkout in %s names a commit that is gone, and the repository has none to put in its place",
				c.Layout.GitDir)
		}
		tip, err := c.fetch(ctx, remote.tip, false)
		if err != nil {
			return Result{}, err
		}
		if err := c.checkReserved(ctx, tip); err != nil {
			return Result{}, c.refuse(err)
		}
		sha = tip
	}
	// Asked again: the file of signers is read at every start, and one that no longer lists the key of the commit stops the checkout
	// before it writes more. Nothing is taken back: files of the unfinished checkout may be there, and the marker and the Git
	// directory are what tell the next start that they are the agent's, so that it finishes the checkout once the key is listed again.
	if err := c.checkSigned(ctx, sha); err != nil {
		return Result{}, err
	}
	if err := c.checkHeld(ctx, sha); err != nil {
		return Result{}, err
	}
	if err := c.roomForFiles(ctx, sha); err != nil {
		return Result{}, err
	}
	// A crash leaves the lock of the index. Only one agent writes here (NFR-1).
	if err := os.Remove(filepath.Join(c.Layout.GitDir, "index.lock")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Result{}, fail(ReasonCheckoutFailed, "the lock of the unfinished checkout cannot be removed: %v", err)
	}
	return c.populate(ctx, sha)
}

// checkSigned verifies the commit of the repository that a checkout at commit brings in: the commit itself for the whole
// repository, and for a directory the tip of the repository that its snapshot is of, which is the one that a person signed.
func (c *checkout) checkSigned(ctx context.Context, commit string) *Error {
	if !c.git.Verifies() {
		return nil
	}
	if c.projector != nil {
		real, found, err := c.try(ctx, "rev-parse", "--verify", "--quiet", subtree.RealRef(c.branch)+"^{commit}")
		if err != nil || !found {
			return fail(ReasonCheckoutFailed, "the checkout in %s cannot be read: %v", c.Layout.GitDir, err)
		}
		commit = real
	}
	return CheckSigned(ctx, c.git, commit)
}

// makeGitDir makes the Git directory, which names its objects as the repository does: Git brings no commit from one format to the other.
// The id of the tip says the format, and a repository that has none is asked once a Git directory is there to ask from. One that does
// not answer is asked again by the next try: the format is there for good, so it is not guessed.
func (c *checkout) makeGitDir(ctx context.Context, remote remoteState) error {
	format := git.FormatOf(remote.tip)
	if err := c.initGitDir(ctx, format); err != nil {
		return err
	}
	if remote.tip != "" {
		return nil
	}
	said, err := c.git.FormatOfEmpty(ctx, c.URL)
	if err != nil {
		return fail(ReasonFetchFailed, "the repository, which has no commit, cannot be asked for its object format: %v", err)
	}
	if said == format {
		return nil
	}
	return c.initGitDir(ctx, said)
}

// initGitDir makes the Git directory with a format. Git writes the config, which has the format, before anything else, and makes no
// repository over the config of another one. So a config with another format, which this start or one that was killed left where there
// is no commit, is removed first.
func (c *checkout) initGitDir(ctx context.Context, format git.Format) error {
	var err error
	if had, unread := c.git.Format(); unread == nil && had != format {
		if err = os.Remove(filepath.Join(c.Layout.GitDir, "config")); errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	}
	if err == nil {
		_, err = c.git.Run(ctx, "init", "--quiet", "--template=", "--object-format="+string(format), "--initial-branch="+c.branch)
	}
	if err != nil {
		return fail(ReasonCheckoutFailed, "the repository cannot be made in %s: %v", c.Layout.GitDir, err)
	}
	return nil
}

// refuse takes back what a checkout that was refused made, so that the next start looks at
// the directory afresh and the refusal does not hold a full history. It returns the
// refusal, with a word about it if taking it back failed. A Git directory that holds
// something the agent did not put there is left as it is: what is in it is not the agent's
// to remove, and the user is to see what the refusal names.
func (c *checkout) refuse(refusal *Error) *Error {
	if refusal.Reason == ReasonGitDirUnsafe {
		return refusal
	}
	err := c.clearGitDir()
	if err == nil {
		return refusal
	}
	refused := *refusal
	refused.Message += fmt.Sprintf(" (what was fetched for it also cannot be removed from %s: %v)", c.Layout.GitDir, err)
	refused.Err = err
	return &refused
}

// result describes the checkout as it is.
func (c *checkout) result(ctx context.Context, outcome Outcome) (Result, error) {
	commit, _, err := c.try(ctx, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return Result{}, fail(ReasonCheckoutFailed, "the checkout in %s cannot be read: %v", c.Layout.GitDir, err)
	}
	result := Result{Outcome: outcome, Branch: c.branch, Commit: commit, Warning: c.warning}
	if c.projector != nil && commit != "" {
		// The commit that a person looks up is the tip that the snapshot at the tip of the branch is the directory of, which is the one
		// that the repository's tip ref holds, and not the one the snapshot was made at: a change outside the directory moves the tip
		// and leaves the snapshot as it is. A checkout at a commit of its own is at no commit of the repository.
		snapshot, _, err := c.try(ctx, "rev-parse", "--verify", "--quiet", remotePrefix+c.branch+"^{commit}")
		if err != nil {
			return Result{}, fail(ReasonCheckoutFailed, "the checkout in %s cannot be read: %v", c.Layout.GitDir, err)
		}
		if commit == snapshot {
			if result.Source, _, err = c.try(ctx, "rev-parse", "--verify", "--quiet", subtree.RealRef(c.branch)+"^{commit}"); err != nil {
				return Result{}, fail(ReasonCheckoutFailed, "the checkout in %s cannot be read: %v", c.Layout.GitDir, err)
			}
		}
	}
	return result, nil
}

// fail returns an *Error. The last of the arguments that is an error is the one underneath.
// One that is a refusal to run Git against the Git directory makes the *Error that refusal,
// with ReasonGitDirUnsafe, whichever step it stopped: what to do about it is the same.
func fail(reason, format string, args ...any) *Error {
	e := &Error{Reason: reason, Message: fmt.Sprintf(format, args...)}
	for _, arg := range args {
		if err, ok := arg.(error); ok {
			e.Err = err
		}
	}
	if refusal, ok := Refusal(e.Err); ok {
		return refusal
	}
	// What Git wrote after the kill says nothing of why, and a fetch that it ended is no host that cannot be reached.
	if hint := MemoryHint(e.Err); hint != "" {
		e.Message += hint
		return e
	}
	// A write that a full volume refused is neither a host that cannot be reached nor a checkout that is wrong.
	if (reason == ReasonFetchFailed || reason == ReasonCheckoutFailed) && diskspace.Exhausted(e.Err) {
		e.Reason = ReasonInsufficientSpace
		return e
	}
	if reason == ReasonFetchFailed {
		if why, hint, refused := RefusedHostKey(e.Err); refused {
			return &Error{Reason: why, Message: e.Message + hint, Err: e.Err}
		}
		if git.CertificateNotTrusted(e.Err) {
			return &Error{Reason: ReasonCertificateNotTrusted, Message: e.Message + CertificateHintOf(e.Err), Err: e.Err}
		}
		return Unauthenticated(e)
	}
	return e
}

// hostKeyAdvice is what both messages of a host key that ssh refused end with: where the keys are, and that nothing has
// to be restarted.
const hostKeyAdvice = " the ConfigMap that spec.repository.auth.knownHostsConfigMapRef names; the next try after the " +
	"kubelet has updated the file reads it, with no restart (docs/host-keys.md)"

// RefusedHostKey returns, for the error of a Git command whose connection ssh ended because of the host key
// (git.HostKeyRefused), the reason of the step and what its message adds to the words of Git: the host, the type of
// the key that was offered and its fingerprint when ssh says it, and what to do. All of it is public, and of a fixed
// shape. The pull and the push take both from here.
func RefusedHostKey(err error) (reason, hint string, refused bool) {
	key, refused := git.HostKeyRefused(err)
	if !refused {
		return "", "", false
	}
	offered := "a key"
	if key.Type != "" {
		offered += " of type " + key.Type
	}
	if !key.Mismatch {
		return ReasonHostKeyUnknown, "; known_hosts lists no key for " + key.Host + ", and the host offered " + offered +
			", whose fingerprint ssh does not say for a host that it has no key for. Compare the keys of the host with the " +
			"fingerprints that it publishes, and add them, under that name, to" + hostKeyAdvice, true
	}
	if key.Fingerprint != "" {
		offered += " with the fingerprint " + key.Fingerprint
	}
	return ReasonHostKeyMismatch, "; the host key of " + key.Host + " is not accepted: the host offered " + offered +
		", which is none of the keys that known_hosts lists for it. The host may have changed its key, or something else " +
		"may be answering in its place: compare the fingerprint with the ones that the host publishes before you change" +
		hostKeyAdvice, true
}

// CertificateHint is what the message of a CertificateNotTrusted adds to the words of Git, which say what about the
// certificate, or about the file of the authorities, Git refused.
const CertificateHint = "; the certificate that the Git host offered is not trusted or does not name the host: name " +
	"the authority that signed it in spec.agent.network.caBundleConfigMapRef, and check that the certificate has not " +
	"expired and names the host of spec.repository.url; the next try reads a changed ConfigMap, with no restart"

// CAFileHint is what the message of a CertificateNotTrusted adds when the cause is the file of the authorities, which
// is missing or holds no certificate in a form that Git reads, and not the certificate of the host.
const CAFileHint = "; the file of spec.agent.network.caBundleConfigMapRef holds no certificate that Git can read: put the " +
	"certificate of the authority, in PEM form, in the key that the field names; the next try reads a changed ConfigMap, " +
	"with no restart"

// CertificateHintOf returns what the message of a CertificateNotTrusted for err adds to the words of Git.
func CertificateHintOf(err error) string {
	if git.CertificateFileUnusable(err) {
		return CAFileHint
	}
	return CertificateHint
}

// AuthenticationHint is what the message of an AuthenticationFailed adds to the words of Git. It covers the three causes
// that the words of Git tell apart only by the host they name: a credential that the host refused, a repository that
// asks for one and a Treebind that gives none, and a host that a redirect led to, which gets no credential.
const AuthenticationHint = "; the Git host did not let the agent in: when spec.repository.auth names a Secret, put a " +
	"token or a key in it that the host accepts, and the next try reads it without a restart; when it names none, the " +
	"repository needs one; when the host in the words of Git is not the one of spec.repository.url, the host redirected " +
	"there, which gets no credential, and spec.repository.url is what to correct"

// GitHubAppHint is what the message of an AuthenticationFailed adds to the words of the source of tokens when the Treebind
// authenticates as a GitHub App, and its token could not be made, or the host refused it and no other could be made.
const GitHubAppHint = "; GitHub does not let the App in: check spec.repository.auth.githubApp, the appID, the installationID and " +
	"the private key in its Secret, that the App is installed on the account of the repository, and that the installation has " +
	"been given the permission Contents on it; the next try asks again, without a restart"

// AuthenticationHintOf is the hint that the message of an AuthenticationFailed adds for the error err: the one of a GitHub App when
// the token that the host refused was made by the source of the Runner, or could not be made, and AuthenticationHint otherwise.
func AuthenticationHintOf(err error) string {
	if failure, ok := errors.AsType[*git.Error](err); ok && failure.FromSource {
		return GitHubAppHint
	}
	return AuthenticationHint
}

// Unauthenticated returns the error with ReasonAuthenticationFailed when the Git command underneath it was not let
// in by the host (git.AuthenticationFailed), and as it is otherwise. The pull and the push turn their failures that
// did not reach the repository into the same reason with it.
func Unauthenticated(e *Error) *Error {
	if !git.AuthenticationFailed(e.Err) {
		return e
	}
	return &Error{Reason: ReasonAuthenticationFailed, Message: e.Message + AuthenticationHintOf(e.Err), Err: e.Err}
}

// Refusal returns the *Error, with ReasonGitDirUnsafe, for an error that is a refusal to run
// Git against the Git directory (git.ErrGitDirUntrusted), and false for any other. The message
// says which command was not run when a Runner refused, which file or setting is the cause, and
// how to put it right. Whatever else runs Git against the checkout turns its errors into the
// same reason with this, because what to do about it is the same.
func Refusal(err error) (*Error, bool) {
	untrusted, ok := errors.AsType[*git.GitDirError](err)
	if !ok {
		return nil, false
	}
	// What a Runner refused says which command it did not run, and what the directory check
	// found says that none was.
	what := untrusted.Error() + ". Git was not run against it"
	if refused, ok := errors.AsType[*git.Error](err); ok {
		what = refused.Error()
	}
	return &Error{
		Reason: ReasonGitDirUnsafe,
		Err:    err,
		Message: fmt.Sprintf("%s. Remove the file or the setting that it names, or empty "+
			"%s at the root of the claim for the agent to make it again, which loses the commits that were not pushed; see %s",
			what, filepath.Join(config.StateDirName, layout.GitDirName), gitDirDocsURL),
	}, true
}

// describeHead says what a checkout follows, for a message.
func describeHead(head string) string {
	if head == "" {
		return "no branch"
	}
	return strings.TrimPrefix(head, headsPrefix)
}

// maxNamed is how many files a message names.
const maxNamed = 3

// describeFiles says how many files differ and names a few.
func describeFiles(files []string) string {
	named := files
	if len(named) > maxNamed {
		named = named[:maxNamed]
	}
	return fmt.Sprintf("%d file(s) differ, for example %s", len(files), strings.Join(named, ", "))
}

// splitZ splits the output of a command that ends each name with a NUL.
func splitZ(s string) []string {
	var names []string
	for name := range strings.SplitSeq(s, "\x00") {
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}
