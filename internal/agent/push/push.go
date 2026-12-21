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

// Package push sends the commits that the checkout has and the repository lacks to the branch that the checkout
// follows (docs/adr/0033). It pushes as a fast-forward and never forces: the Runner refuses a force, a delete
// and every refspec that is not a branch, before Git starts, and a push that the repository refuses is
// reported, with the words of the host, and not worked around.
//
// What it asks Git is small, and each step is there for something that was tried against it:
//
//   - What is waiting is counted from the commits that the checkout has and the last fetched tip does not
//     (refs/remotes/origin/<branch>), and nothing is sent when there are none, or when the checkout has no commit.
//   - A push is not sent when the checkout and the last fetched tip have gone different ways: the host would
//     refuse it, and a host that is asked for a push that cannot work is a load for nothing (R-19).
//   - `git push --porcelain` writes one line for the branch, which Git words itself: a flag, and in brackets
//     what happened. Only that is read. `[rejected] (fetch first)` and `(non-fast-forward)` are the repository
//     having moved, and so is `[remote rejected] (cannot lock ref '...': is at <sha> but expected <sha>)`, which is the
//     same race found by the host one step later. A plain Git host writes `(incorrect old value provided)` for it from Git 2.51,
//     and `(failed to update ref)` before, with the same words on standard error. Any other rejection is the host's decision,
//     whose words are kept as they are.
//   - A push to a URL does not move refs/remotes/origin/<branch>, as one to a named remote does, so the agent
//     moves it after a push that worked, and the count of what is waiting stays true.
//
// The writer lock is checked immediately before the push (docs/adr/0023), and nothing is sent without it.
package push

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/layout"
	"github.com/mohanedmoh/treebind/internal/agent/paths"
	"github.com/mohanedmoh/treebind/internal/agent/subtree"
)

const (
	// ReasonNonFastForward means that the repository has commits on the branch that the checkout lacks, so that
	// the push is not a fast-forward. It is not forced. A person, or the conflict policy (#38), puts it right.
	ReasonNonFastForward = "NonFastForward"
	// ReasonPushRejected means that the repository refused the push: a protected branch, a hook, a rule, a file
	// that is too large, a secret that it found. The message has its words. A person puts it right.
	ReasonPushRejected = "PushRejected"
	// ReasonPushFailed means that the push could not be made: the repository did not answer, the volume
	// refused, or the writer lock could not be checked (a host that refused the credentials is
	// ReasonAuthenticationFailed, and one whose key known_hosts does not list ReasonHostKeyMismatch or
	// ReasonHostKeyUnknown). The agent tries again with a growing wait.
	ReasonPushFailed = "PushFailed"
	// ReasonAuthenticationFailed means that the Git host refused the token or the key, or one without the access to
	// write, or asked for a credential that the agent does not have for it. It is the reason of the checkout and the
	// pull for the same cause (docs/adr/0049). The agent tries again with a growing wait.
	ReasonAuthenticationFailed = checkout.ReasonAuthenticationFailed
	// ReasonCertificateNotTrusted means that Git refused the certificate of the https:// host, as for
	// checkout.ReasonCertificateNotTrusted.
	ReasonCertificateNotTrusted = checkout.ReasonCertificateNotTrusted
	// ReasonHostKeyMismatch and ReasonHostKeyUnknown mean that ssh did not accept the key of the Git host, as for
	// the checkout (docs/adr/0056). Nothing was sent.
	ReasonHostKeyMismatch = checkout.ReasonHostKeyMismatch
	ReasonHostKeyUnknown  = checkout.ReasonHostKeyUnknown
	// ReasonPushOutOfScope means that the agent did not send the push, because a commit that it would send changes a path
	// that the Treebind does not sync, or the commits could not all be checked (docs/adr/0053). A person looks at the
	// commits that wait and takes them off the branch. The agent tries again after the interval.
	ReasonPushOutOfScope = "PushOutOfScope"
	// ReasonInsufficientSpace means that a full volume refused a write of the push. A push is not refused beforehand for want
	// of room: it writes next to nothing, and it takes the commits of the volume to the repository (docs/adr/0051).
	ReasonInsufficientSpace = diskspace.ReasonInsufficientSpace
	// ReasonSigningFailed is the reason of a push of a directory of the repository that made no commit for the branch,
	// because the signing key cannot be used.
	ReasonSigningFailed = checkout.ReasonSigningFailed
	// ReasonVerificationFailed is checkout.ReasonVerificationFailed: nothing was pushed, because the commit that the agent's own would stand on
	// is not one that a listed key signed (docs/adr/0076).
	ReasonVerificationFailed = checkout.ReasonVerificationFailed

	// DefaultTimeout is how long a push may take. It is the one of a fetch: a repository over a slow link takes
	// far longer than the Runner's own timeout.
	DefaultTimeout = checkout.DefaultFetchTimeout

	// maxHostText is the most bytes of what the host said that a message keeps.
	maxHostText = 2048

	headsPrefix  = "refs/heads/"
	remotePrefix = "refs/remotes/origin/"

	// updateTimeout is how long moving the tracking ref after a push that worked may take, when the agent was told
	// to stop in the middle of the push: a short time is all it needs.
	updateTimeout = 5 * time.Second
)

// Outcome says what a call of Push came to.
type Outcome string

const (
	// Pushed means commits were sent and the repository took them.
	Pushed Outcome = "Pushed"
	// NothingToPush means the repository has every commit that the checkout has, or the checkout has none.
	NothingToPush Outcome = "NothingToPush"
)

// Result is what a push did.
type Result struct {
	Outcome Outcome
	Branch  string
	// From is the tip that the repository was last known to be at, and is empty when it had no branch. To is the
	// tip that it is at now.
	From, To string
	// Commits is how many commits were sent.
	Commits int
	// OwnBranch is true when the push went to the own branch, which Branch then names. The followed branch is not at the head of
	// the checkout for it, so it is no agreement with the repository (docs/adr/0082).
	OwnBranch bool
	// Replaced is true when the own branch was replaced by a push that is not a fast-forward, over the commit that the agent had
	// pushed there.
	Replaced bool
	// FromSource and ToSource are, for a directory of the repository, the commits of the repository that the push moved the
	// branch between, which are the ones a person can look up: From and To are the checkout's own commits. Both are empty for the
	// whole repository.
	FromSource, ToSource string
	// Warning says what did not work after a push that did: the tracking ref could not be moved.
	Warning string
}

// Error is a push that could not be made.
type Error struct {
	// Reason is a stable reason in the sense of docs/adr/0004.
	Reason string
	// Message says what is wrong, for people. It may hold the words of the host.
	Message string
	// Err is the error underneath, which may be nil.
	Err error
}

func (e *Error) Error() string { return e.Message }

// Unwrap returns the error underneath.
func (e *Error) Unwrap() error { return e.Err }

// Options say where to push from, and to.
type Options struct {
	// Layout is where the checkout is.
	Layout layout.Layout
	// URL is the repository, and Branch the branch of it that the checkout follows, which is the branch that is
	// pushed.
	URL, Branch string
	// OwnBranch, when it is set, is the branch of the repository that the commits are pushed to in place of Branch, for a Treebind
	// that makes pull requests (docs/adr/0082). It is not Branch, and it is a branch of the agent's own: the agent replaces it, over
	// the commit that it pushed there last, and never writes over anything else. The followed branch is not pushed to.
	OwnBranch string
	// Git are the settings of the Runner. The directories and the look at the Git directory are taken from Layout.
	Git git.Options
	// Timeout is how long a push may take. DefaultTimeout when it is zero.
	Timeout time.Duration
	// Path is the directory of the repository that is the synced directory (spec.repository.path), or empty for the whole
	// repository. The commits of the checkout are then commits of the snapshots of the directory, and each is sent as a commit of
	// the repository that changes the directory and nothing else (docs/adr/0036).
	Path string
	// Author is the author and the committer of those commits, which is the one of the commits of the agent. It is needed only
	// when there is a path.
	Author git.Identity
	// Fence is called immediately before the push, and nothing is sent when it returns an error. It is the check
	// that the agent still holds the writer lock (docs/adr/0023). With none, nothing is checked.
	Fence func(ctx context.Context) error
	// Filter says which files of the synced directory the Treebind syncs, as the scan is given it. A commit that would be
	// sent and changes a file that it leaves out is not sent (docs/adr/0053). With none, it is the filter of a Treebind
	// with no patterns, whose rules hold whatever the spec says.
	Filter *paths.Filter
}

// Pusher pushes one checkout. It is not safe for concurrent use: the agent pushes one at a time, in the same loop
// as its pulls and its scans.
type Pusher struct {
	o   Options
	git *git.Runner
	// projector makes the commits of the repository of the commits of the checkout, and is nil for the whole repository.
	projector *subtree.Projector
	// scope says which paths of the repository a commit that is sent may change.
	scope scope
	// batch is how many commits are listed at a time to be checked: checkBatch, but for a test.
	batch int
}

// New checks the options and makes a Pusher.
func New(o Options) (*Pusher, error) {
	switch {
	case o.URL == "":
		return nil, errors.New("push: the repository has no address")
	case o.Timeout < 0:
		return nil, errors.New("push: the timeout must not be negative")
	}
	if err := git.CheckBranchName(o.Branch); err != nil {
		return nil, fmt.Errorf("push: %w", err)
	}
	if o.OwnBranch != "" {
		switch err := git.CheckBranchName(o.OwnBranch); {
		case err != nil:
			return nil, fmt.Errorf("push: the own branch: %w", err)
		case branchesClash(o.OwnBranch, o.Branch):
			return nil, fmt.Errorf("push: the own branch %q clashes with the branch %q that the checkout follows (the same name, in another case, "+
				"or one in the directory of the other), which the agent never forces", o.OwnBranch, o.Branch)
		case o.Path != "":
			return nil, errors.New("push: an own branch is not made for a directory of the repository (spec.repository.path)")
		}
	}
	if o.Timeout == 0 {
		o.Timeout = DefaultTimeout
	}
	gitOptions := o.Git
	gitOptions.OwnBranch = o.OwnBranch
	runner, err := git.New(checkout.RunnerOptions(o.Layout, gitOptions))
	if err != nil {
		return nil, fmt.Errorf("push: %w", err)
	}
	p := &Pusher{o: o, git: runner}
	if p.scope, err = newScope(o.Filter, o.Layout.NeverSynced(), o.Path); err != nil {
		return nil, fmt.Errorf("push: %w", err)
	}
	if o.Path != "" {
		// The projector refuses a path that the CRD refuses.
		if p.projector, err = subtree.New(subtree.Options{Layout: o.Layout, Git: o.Git, Path: o.Path, Branch: o.Branch, Author: o.Author}); err != nil {
			return nil, fmt.Errorf("push: %w", err)
		}
	}
	return p, nil
}

// branchesClash says whether two branch names are one ref, or cannot both exist: the same name in another case, which a volume that
// folds case takes for one file (docs/adr/0079), or one that is the directory of the other, as main and main/pr.
func branchesClash(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// Push sends the commits that the repository lacks. It makes at most one push, and none when there is nothing to
// send. A push that could not be made is an *Error.
func (p *Pusher) Push(ctx context.Context) (Result, error) {
	branch := p.o.Branch
	local, born, err := p.try(ctx, "rev-parse", "--verify", "--quiet", headsPrefix+branch+"^{commit}")
	if err != nil {
		return Result{}, p.fail(err, "the branch %s of the checkout cannot be read: %v", branch, err)
	}
	if !born {
		return Result{Outcome: NothingToPush, Branch: branch}, nil
	}
	known, has, err := p.try(ctx, "rev-parse", "--verify", "--quiet", remotePrefix+branch+"^{commit}")
	if err != nil {
		return Result{}, p.fail(err, "the last known tip of the branch %s cannot be read: %v", branch, err)
	}
	waiting, err := p.waiting(ctx, known, has, local)
	if err != nil {
		return Result{}, p.fail(err, "the commits that wait to be pushed cannot be counted: %v", err)
	}
	if waiting == 0 {
		return Result{Outcome: NothingToPush, Branch: branch, From: known, To: known}, nil
	}
	if has {
		ancestor, err := p.isAncestor(ctx, known, local)
		if err != nil {
			return Result{}, p.fail(err, "the branch %s of the checkout cannot be compared with the repository's: %v", branch, err)
		}
		if !ancestor {
			return Result{}, &Error{Reason: ReasonNonFastForward, Message: fmt.Sprintf("the checkout and the branch %s of the repository have gone "+
				"different ways: the checkout has commits that the repository lacks, and the repository has commits that the checkout lacks, "+
				"so the push would not be a fast-forward, and it is not sent. The agent does not force it", branch)}
		}
	}
	if p.o.OwnBranch != "" {
		return p.pushOwn(ctx, local, known, has, waiting)
	}
	// What is sent is the head of the checkout, or for a directory of the repository the commit of the repository that the head is
	// made again as, by its name, so that what is sent is what the guard checked whatever moves the ref in the meantime.
	sent, refspec, commits := local, local+":"+headsPrefix+branch, waiting
	base, fromSource := known, ""
	if p.projector != nil {
		translation, err := p.projector.Translate(ctx, local)
		if err != nil {
			return Result{}, p.translateFailed(err)
		}
		if translation.Commits == 0 {
			return Result{Outcome: NothingToPush, Branch: branch, From: known, To: known}, nil
		}
		sent, commits = translation.Tip, translation.Commits
		refspec = sent + ":" + headsPrefix + branch
		if fromSource, _, err = p.try(ctx, "rev-parse", "--verify", "--quiet", subtree.RealRef(branch)+"^{commit}"); err != nil {
			return Result{}, p.fail(err, "the last known tip of the repository's branch %s cannot be read: %v", branch, err)
		}
		base = fromSource
		if err := p.checkBuiltOn(ctx, fromSource); err != nil {
			return Result{}, err
		}
	}
	// An agent that does not hold the writer lock does not ask the repository either; the lock is checked again before the push.
	if err := p.checkFence(ctx); err != nil {
		return Result{}, err
	}
	if err := p.guard(ctx, base, sent); err != nil {
		return Result{}, err
	}
	if p.o.Fence != nil {
		if err := p.o.Fence(ctx); err != nil {
			return Result{}, p.fail(err, "nothing was pushed, because the writer lock could not be checked: %v", err)
		}
	}

	out, err := p.git.RunTimeout(ctx, p.o.Timeout, "push", "--porcelain", "--no-verify", "--", p.o.URL, refspec)
	status, failure := p.judge(out, err, branch, false)
	if failure != nil {
		return Result{}, failure
	}

	result := Result{Outcome: Pushed, Branch: branch, From: known, To: local, Commits: commits}
	if p.projector != nil {
		result.FromSource, result.ToSource = fromSource, sent
	}
	if status.flag == '=' {
		// The repository had the commits already, from another way, and the checkout did not know.
		result.Outcome, result.Commits, result.From = NothingToPush, 0, local
	}
	if err := p.noteTheTip(ctx, local, sent); err != nil {
		result.Warning = fmt.Sprintf("the repository took the push, but the checkout's note of where the repository is (the tracking ref %s) "+
			"could not be moved, so the commits are counted as waiting until the next pull moves it: %v", remotePrefix+branch, err)
		if p.projector != nil {
			result.Warning = fmt.Sprintf("the repository took the push, but the checkout could not be put at the snapshot of what it took, "+
				"so the commits are counted as waiting until the next pull puts it right: %v", err)
		}
	}
	return result, nil
}

// checkBuiltOn is for a Treebind of a directory of the repository that verifies what it pulls and signs what it pushes. The commit
// that it makes of the directory stands on the tip of the repository that the checkout holds, which a pull holds without applying
// it when the tip changed nothing of the directory, and a signature vouches for everything below the commit. A tip that no listed
// key signed is therefore not stood on: another Treebind that lists the key of this one would apply what a writer with no listed key
// put there. The tip is the one that a listed key signed, or the agent's own last commit, which its own key signed and the file of
// signers need not list (docs/adr/0076). A Treebind that does not sign makes commits that say nothing for what is below them.
func (p *Pusher) checkBuiltOn(ctx context.Context, tip string) *Error {
	signing := p.o.Git.Signing
	if !p.git.Verifies() || signing.KeyFile == "" {
		return nil
	}
	publicKey, err := git.SigningPublicKey(ctx, signing.Program, signing.KeyFile)
	var own string
	if err == nil {
		own, err = git.Fingerprint(publicKey)
	}
	if err != nil {
		return p.fail(err, "the key that the agent signs with cannot be read: %v", err)
	}
	refused := checkout.CheckSignedOrBy(ctx, p.git, tip, own)
	switch {
	case refused == nil:
		return nil
	case refused.Reason == ReasonVerificationFailed:
		return &Error{Reason: ReasonVerificationFailed, Err: refused.Err, Message: "nothing was pushed, because the agent signs what it " +
			"pushes, and what its commit would stand on is not what a listed key signed: " + refused.Message}
	}
	return p.fail(refused.Err, "nothing was pushed, because the signature of the commit that it would stand on cannot be checked: %v", refused.Err)
}

// translateFailed is the error of a push whose commits could not be made again as commits of the repository. A repository that
// changed the directory since the checkout was last put at it is one that the checkout is behind, which a pull puts right.
func (p *Pusher) translateFailed(err error) *Error {
	if errors.Is(err, subtree.ErrBehind) {
		return &Error{Reason: ReasonNonFastForward, Err: err, Message: fmt.Sprintf("the branch %s of the repository has changes in the "+
			"directory that the checkout does not have yet, so the push is not sent: the next pull brings them in", p.o.Branch)}
	}
	if refusal, ok := errors.AsType[*subtree.Error](err); ok {
		return &Error{Reason: refusal.Reason, Message: refusal.Message, Err: refusal}
	}
	return p.fail(err, "the commits of the checkout cannot be made again as commits of the repository: %v", err)
}

// try runs a command that says no with exit status 1, as rev-parse --verify --quiet does, and returns what it
// wrote, and whether it said yes.
func (p *Pusher) try(ctx context.Context, args ...string) (string, bool, error) {
	out, err := p.git.Run(ctx, args...)
	if err != nil {
		if gitErr, ok := errors.AsType[*git.Error](err); ok && gitErr.ExitCode == 1 {
			return "", false, nil
		}
		return "", false, err
	}
	return strings.TrimSpace(string(out.Stdout)), true, nil
}

// waiting counts the commits of the branch that the last fetched tip does not have, or all of them when there is
// no such tip.
func (p *Pusher) waiting(ctx context.Context, known string, has bool, local string) (int, error) {
	args := []string{"rev-list", "--count", local}
	if has {
		args = []string{"rev-list", "--count", known + ".." + local}
	}
	out, err := p.git.Run(ctx, args...)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out.Stdout)))
	if err != nil {
		return 0, fmt.Errorf("git counted %q", strings.TrimSpace(string(out.Stdout)))
	}
	return n, nil
}

// isAncestor says whether the commit is one that the branch has, which is what makes a push of the branch a
// fast-forward.
func (p *Pusher) isAncestor(ctx context.Context, commit, branch string) (bool, error) {
	_, found, err := p.try(ctx, "merge-base", "--is-ancestor", commit, branch)
	return found, err
}

// judge says what came of a push: the status of the branch in the output of Git, and an *Error when the push did not work. A push
// that replaced the branch has a forced update for its flag, which no other push may have: the Runner refuses a force for them, and
// one that is reported is not counted as a push that worked.
func (p *Pusher) judge(out git.Result, err error, branch string, replaced bool) (refStatus, *Error) {
	status := parsePorcelain(string(out.Stdout), headsPrefix+branch)
	worked := pushedFlag(status.flag) || replaced && status.flag == '+'
	switch {
	// A push whose pack-objects the kernel killed for memory sends a part of a pack, and the repository answers that it cannot
	// unpack it, which reads as its refusal and is none.
	case status.found && status.flag == '!' && !git.KilledForMemory(err):
		reason, message := rejection(status, out.Stderr, branch)
		return status, &Error{Reason: reason, Message: message, Err: err}
	case err != nil:
		return status, p.fail(err, "the branch %s cannot be pushed: %v", branch, err)
	case status.found && status.flag == '+' && !replaced:
		// Nothing in the agent asks for this: the Runner refuses a force. It is not counted as a push that worked.
		return status, &Error{Reason: ReasonPushFailed, Message: fmt.Sprintf("the branch %s of the repository was updated by force, "+
			"which the agent never asks for, so the push is not counted as one that worked", branch)}
	case !status.found || !worked:
		return status, &Error{Reason: ReasonPushFailed, Message: fmt.Sprintf("Git pushed the branch %s and said nothing that the agent can read about it", branch)}
	}
	return status, nil
}

// noteTheTip records that the repository is at the commit that was sent: for the whole repository the tracking ref is moved to the
// head, which is what was sent, and for a directory the checkout is put at the snapshot of the commit of the repository that was
// sent (docs/adr/0036).
func (p *Pusher) noteTheTip(ctx context.Context, head, sent string) error {
	if p.projector != nil {
		return p.settle(ctx, head, sent)
	}
	return p.moveTrackingRef(ctx, head)
}

// moveTrackingRef records that the repository is at the commit, as a push to a named remote does. It is a write, so
// it checks the writer lock again, and does nothing without it. It is not given up by a stop that came in the middle
// of the push that it follows.
func (p *Pusher) moveTrackingRef(ctx context.Context, commit string) error {
	return p.moveRef(ctx, remotePrefix+p.o.Branch, commit)
}

// moveRef is moveTrackingRef for any ref.
func (p *Pusher) moveRef(ctx context.Context, ref, commit string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), updateTimeout)
	defer cancel()
	if p.o.Fence != nil {
		if err := p.o.Fence(ctx); err != nil {
			return fmt.Errorf("the writer lock could not be checked: %w", err)
		}
	}
	_, err := p.git.Run(ctx, "update-ref", ref, commit)
	return err
}

// settle puts the checkout at the snapshot of the commit that was sent. Like moveTrackingRef it is not given up by a stop, and it
// checks the writer lock before it writes.
func (p *Pusher) settle(ctx context.Context, head, sent string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), updateTimeout)
	defer cancel()
	return p.projector.Settle(ctx, head, sent, p.o.Fence)
}

// pushedFlag says whether the flag of a ref in the output of `git push --porcelain` is one of a push that worked: a
// new branch, a fast-forward, or a branch that the repository had already. An update by force is not, because
// the agent never asks for one.
func pushedFlag(flag byte) bool { return strings.ContainsRune("* =", rune(flag)) }

// fail is the error of a push that did not get to the host. A Git directory that holds more than the agent put
// there has the reason of the checkout and the pull.
func (p *Pusher) fail(err error, format string, args ...any) *Error {
	if refusal, ok := checkout.Refusal(err); ok {
		return &Error{Reason: refusal.Reason, Message: refusal.Message, Err: refusal.Err}
	}
	if hint := checkout.MemoryHint(err); hint != "" {
		return &Error{Reason: ReasonPushFailed, Message: fmt.Sprintf(format, args...) + hint, Err: err}
	}
	if git.SigningKeyUnusable(err) {
		return &Error{Reason: ReasonSigningFailed, Message: fmt.Sprintf(format, args...) + checkout.SigningHintOf(err), Err: err}
	}
	if reason, hint, refused := checkout.RefusedHostKey(err); refused {
		return &Error{Reason: reason, Message: fmt.Sprintf(format, args...) + hint, Err: err}
	}
	if git.AuthenticationFailed(err) {
		return &Error{Reason: ReasonAuthenticationFailed, Message: fmt.Sprintf(format, args...) + checkout.AuthenticationHintOf(err), Err: err}
	}
	if git.CertificateNotTrusted(err) {
		return &Error{Reason: ReasonCertificateNotTrusted, Message: fmt.Sprintf(format, args...) + checkout.CertificateHintOf(err), Err: err}
	}
	reason := ReasonPushFailed
	if diskspace.Exhausted(err) {
		reason = ReasonInsufficientSpace
	}
	return &Error{Reason: reason, Message: fmt.Sprintf(format, args...), Err: err}
}

// refStatus is what `git push --porcelain` said of one ref.
type refStatus struct {
	found bool
	// flag is the first column: '*' a new branch, ' ' a fast-forward, '+' a forced update, '-' a deletion,
	// '=' up to date and '!' rejected.
	flag byte
	// summary is the third column, and reason what is in parentheses at the end of it.
	summary, reason string
}

// parsePorcelain finds the line of a ref in the standard output of `git push --porcelain`: a flag, a tab, the
// refspec, a tab and a summary. A line that has not that shape is not read.
func parsePorcelain(stdout, ref string) refStatus {
	for line := range strings.SplitSeq(stdout, "\n") {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 || len(fields[0]) != 1 {
			continue
		}
		if _, to, ok := strings.Cut(fields[1], ":"); !ok || to != ref {
			continue
		}
		status := refStatus{found: true, flag: fields[0][0], summary: strings.TrimSpace(fields[2])}
		if strings.HasSuffix(status.summary, ")") {
			if open := strings.LastIndex(status.summary, "("); open >= 0 {
				status.reason = status.summary[open+1 : len(status.summary)-1]
			}
		}
		return status
	}
	return refStatus{}
}

// rejection says why a ref was rejected. Only what Git words itself decides the reason: the repository having
// moved is one, and every other rejection is the decision of the host, whose words are kept. The ref update of a host that finds the
// branch at another commit than the push expected is the repository having moved too, which the host words as the reason of a
// `[remote rejected]` line or, for plain Git before 2.51, on standard error, and no hook or rule of the host is in it.
func rejection(status refStatus, stderr, branch string) (reason, message string) {
	if strings.HasPrefix(status.summary, "[rejected]") && (status.reason == "fetch first" || status.reason == "non-fast-forward") {
		return ReasonNonFastForward, fmt.Sprintf("the branch %s of the repository has commits that the checkout does not have, so the push is "+
			"not a fast-forward. The agent does not force it", branch)
	}
	if lostRefLockRace(status, stderr) {
		return ReasonNonFastForward, fmt.Sprintf("the branch %s of the repository moved while the push was made, so it has commits that the "+
			"checkout does not have, and the push is not a fast-forward. The agent does not force it", branch)
	}
	if strings.HasPrefix(status.summary, "[rejected]") && status.reason == "stale info" {
		return ReasonPushRejected, fmt.Sprintf("the branch %s of the repository moved after the agent looked at it, so the agent did not "+
			"replace it: a person pushed to it, or the agent's note of what it pushed there is not true any more", branch)
	}
	message = fmt.Sprintf("the repository refused the push of the branch %s", branch)
	if status.reason != "" {
		message += " (" + status.reason + ")"
	} else if status.summary != "" {
		message += " " + status.summary
	}
	if said := hostText(stderr); said != "" {
		message += ". It said: " + said
	}
	return ReasonPushRejected, message
}

// lostRefLockRace says whether the host refused the update of the ref because the branch was at another commit than the one that the
// push expected, which a host words in one of three ways. Some put the text in the reason of the line of the branch:
// `[remote rejected] (cannot lock ref 'refs/heads/<branch>': is at <sha> but expected <sha>)`. Git 2.51 and later write the reason
// `incorrect old value provided`, which Git gives to that and to nothing else, so the reason is enough; the text is on standard
// error too, where a host whose refs are in a reftable can say it in its own language. Git before 2.51 writes the reason
// `failed to update ref` there, which it gives to any ref that it could not update, and the same text on a line of standard error,
// with or without a prefix, which is what is read. A lock that cannot be made for another cause, such as a lock file that exists or a
// branch that exists where the push expected none, says other words and is not the branch moving, and neither is a rejection with any
// other reason, whatever else the host wrote.
func lostRefLockRace(status refStatus, stderr string) bool {
	if !strings.HasPrefix(status.summary, "[remote rejected]") {
		return false
	}
	switch {
	case strings.HasPrefix(status.reason, "cannot lock ref '"):
		return saysRefMoved(status.reason)
	case status.reason == "incorrect old value provided":
		return true
	case status.reason == "failed to update ref":
		for line := range strings.SplitSeq(stderr, "\n") {
			if saysRefMoved(line) {
				return true
			}
		}
	}
	return false
}

// saysRefMoved says whether the text has the words of a ref that is at another commit than the one that was expected:
// `cannot lock ref '<ref>': is at <sha> but expected <sha>`.
func saysRefMoved(text string) bool {
	return strings.Contains(text, "cannot lock ref '") && strings.Contains(text, " is at ") && strings.Contains(text, " but expected ")
}

// hostText is what the host said, which Git writes to standard error behind "remote:": the lines in order, in
// one line, with the spaces collapsed, the credentials of any URL removed and at most maxHostText bytes. What
// Git itself writes there, such as the hints, is left out.
func hostText(stderr string) string {
	var said []string
	for line := range strings.SplitSeq(stderr, "\n") {
		text, ok := strings.CutPrefix(line, "remote:")
		if !ok {
			continue
		}
		if text = strings.Join(strings.Fields(text), " "); text != "" {
			said = append(said, text)
		}
	}
	text := git.Redact(strings.Join(said, " "))
	if len(text) > maxHostText {
		text = strings.ToValidUTF8(text[:maxHostText], "")
	}
	return text
}
