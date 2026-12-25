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

// Package pull brings the commits that the repository has gained into the checkout (docs/adr/0020).
//
// A pull asks the repository for the tip of the branch first, and fetches only when it is not the
// commit that the checkout already knows, which is the cheap check that keeps many Treebinds from
// hammering one Git host (R-19). It then applies the commits as a fast-forward, with Git's own
// refusal to write over a file that has a local edit or an untracked file in the way, which is
// what FR-2 asks for: nothing the application has changed and not yet committed is overwritten.
// Commits on both sides are resolved by the conflict policy of the Treebind when it has one, and are not touched
// when it has none (docs/adr/0034).
//
// Before it applies an update the pull looks at what the update would remove from the directory, and
// does not apply one that removes more than a cap, or every file of the branch, so that a branch that
// was emptied by mistake is not an emptied directory (FR-18, docs/adr/0026). When it does apply one it
// has first kept the commit the checkout was at under a ref of its own, after the lock was checked
// and before the first write.
//
// Everything goes through the Runner of internal/agent/git, so the protections of docs/adr/0013
// and the look at the Git directory of docs/adr/0019 apply to every command.
package pull

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/treebind/treebind/internal/agent/breaker"
	"github.com/treebind/treebind/internal/agent/checkout"
	"github.com/treebind/treebind/internal/agent/config"
	"github.com/treebind/treebind/internal/agent/diskspace"
	"github.com/treebind/treebind/internal/agent/git"
	"github.com/treebind/treebind/internal/agent/layout"
	"github.com/treebind/treebind/internal/agent/owed"
	"github.com/treebind/treebind/internal/agent/subtree"
)

const (
	// DefaultFetchTimeout is how long a fetch may take. It is the one of the first checkout: a
	// repository that grew a lot since the last pull needs more than the Runner's own timeout.
	DefaultFetchTimeout = checkout.DefaultFetchTimeout

	// DefaultMaxDeletions is the most files that an update removes from the directory (docs/adr/0026).
	DefaultMaxDeletions = 100

	// DefaultRecoveryRefs is how many recovery refs are kept (docs/adr/0026).
	DefaultRecoveryRefs = 20

	// DefaultDrain is how long an update that is writing the files has to finish once the agent is told to stop
	// (docs/adr/0028). The sync pod has 30 seconds to stop in, and the lock is given up after the pull has.
	DefaultDrain = 10 * time.Second
)

// Outcome says what a pull that worked did. The outcomes and the reasons below are API in the
// sense of docs/adr/0004: users and tooling will match on them.
type Outcome string

const (
	// UpToDate means the checkout is at the tip of the branch of the repository.
	UpToDate Outcome = "UpToDate"
	// Ahead means the checkout has commits that the repository does not have yet, and the
	// repository has nothing the checkout lacks. There is nothing to pull.
	Ahead Outcome = "Ahead"
	// Advanced means the checkout was fast-forwarded to a newer tip.
	Advanced Outcome = "Advanced"
	// Resolved means the checkout and the repository had each gained commits, and the conflict policy of the
	// Treebind decided which of them wins. Result.Resolution says how (docs/adr/0034).
	Resolved Outcome = "Resolved"
)

// The reasons of an Error. Each distinct cause has its own.
const (
	// ReasonBlocked means the update changes a file that has a local edit, or that an untracked
	// file is in the way of. Nothing was written, and the next pull tries again.
	ReasonBlocked = "Blocked"
	// ReasonDiverged means the checkout and the repository each have commits that the other
	// lacks, so the update is not a fast-forward, and the Puller has no conflict policy to say what wins, as
	// for a Treebind that only pulls. Nothing was written.
	ReasonDiverged = "Diverged"
	// ReasonBranchGone means the repository has no such branch any more.
	ReasonBranchGone = "BranchGone"
	// ReasonFetchFailed means a command that asks the repository failed: the host cannot be
	// reached, its host key is not trusted, as for one that known_hosts marks as revoked, or the
	// repository does not exist. A host that refused the credentials is
	// ReasonAuthenticationFailed, and a host key that known_hosts does not list is
	// ReasonHostKeyMismatch or ReasonHostKeyUnknown. A fetch that the volume
	// could not take is ReasonInsufficientSpace, or ReasonPullFailed when it is read-only.
	ReasonFetchFailed = "FetchFailed"
	// ReasonAuthenticationFailed means the Git host refused the token or the key, or asked for a credential that the
	// agent does not have for it. It is the reason of the checkout for the same cause (docs/adr/0049).
	ReasonAuthenticationFailed = checkout.ReasonAuthenticationFailed
	// ReasonCertificateNotTrusted means that Git refused the certificate of the https:// host, as for
	// checkout.ReasonCertificateNotTrusted.
	ReasonCertificateNotTrusted = checkout.ReasonCertificateNotTrusted
	// ReasonHostKeyMismatch and ReasonHostKeyUnknown mean that ssh did not accept the key of the Git host, as for
	// the checkout (docs/adr/0056).
	ReasonHostKeyMismatch = checkout.ReasonHostKeyMismatch
	ReasonHostKeyUnknown  = checkout.ReasonHostKeyUnknown
	// ReasonReservedPath means the update brings a file named like the state directory into a
	// work tree that holds it. It is the reason of the checkout for the same cause.
	ReasonReservedPath = checkout.ReasonReservedPath
	// ReasonGitDirUnsafe means the Git directory holds something the agent did not put there.
	// It is the reason of the checkout and of the preflight check for the same cause.
	ReasonGitDirUnsafe = checkout.ReasonGitDirUnsafe
	// ReasonCaseCollision means the update would bring in two names that differ only in case, on a volume that holds one
	// file for both. It is the reason of the checkout for the same.
	ReasonCaseCollision = checkout.ReasonCaseCollision
	// ReasonTooManyDeletions means the update would remove more files from the directory than a
	// pull removes at once, or every file of the branch. Nothing was written. A person who means it
	// removes the files, and the next pull goes on (docs/adr/0026).
	ReasonTooManyDeletions = "TooManyDeletions"
	// ReasonRefused means the fence of the caller stopped the update. The error of the caller is
	// underneath: a lost lock is lock.ErrLost.
	ReasonRefused = "Refused"
	// ReasonTooManyCommits means that a resolution would make a commit and the agent has made as many in the last hour as
	// it may, so that the conflict was not resolved and nothing was written (docs/adr/0035). It is the reason of the commit
	// step for the same cause.
	ReasonTooManyCommits = breaker.ReasonTooManyCommits
	// ReasonPathNotFound means the branch of the repository has something at repository.path that is not a directory. It is the
	// reason of the checkout for the same cause (docs/adr/0036).
	ReasonPathNotFound = subtree.ReasonPathNotFound
	// ReasonPathMismatch means the checkout was made for another directory than the one the Treebind names. It is the reason of
	// the checkout for the same cause.
	ReasonPathMismatch = subtree.ReasonPathMismatch
	// ReasonPullFailed means the agent could not pull for another reason: Git failed on the
	// volume, or the checkout is not what a pull expects.
	ReasonPullFailed = "PullFailed"
	// ReasonInsufficientSpace means the volume has too little room: nothing was fetched or applied, or the volume refused a
	// write for it. It is the reason of the checkout for the same cause (docs/adr/0051).
	ReasonInsufficientSpace = diskspace.ReasonInsufficientSpace

	// ReasonSigningFailed is the reason of a resolution that was not committed because the signing key cannot be used.
	ReasonSigningFailed = checkout.ReasonSigningFailed
	// ReasonVerificationFailed means the update was not applied, because the commit that it would make the tip of the directory is
	// not signed by a key that spec.repository.verification lists, or the file of signers cannot be used. Nothing was written. It
	// is the reason of the first checkout for the same cause (docs/adr/0076).
	ReasonVerificationFailed = checkout.ReasonVerificationFailed
)

// Error is a pull that could not be done. The message is for people and holds no credential:
// what Git wrote has the credentials of any URL removed (docs/adr/0013).
type Error struct {
	// Reason is one of the reasons above.
	Reason string
	// Message says what is wrong and what to do about it.
	Message string
	// Err is the error underneath, if any.
	Err error
	// Repaired says what the pull put right before it failed, such as an update that was cut off, in words for the
	// check. It is empty when there was nothing to put right.
	Repaired string
	// Cut is set when the failure is of an update that was begun and failed in the middle of its files, so that its journal
	// is in the state directory and some of its files may be written. It is what the agent puts right at once (Puller.Recover).
	// A failure that is not of an update, such as a repository that cannot be reached or a repair that failed, does not have it.
	Cut bool
	// Conflict is set when the checkout and the repository each had commits that the other lacked, and the policy to
	// resolve that could not be applied (docs/adr/0034). The reason is then the one of the update that failed, which is
	// the same for an update that is no conflict, and this is what tells the two apart without reading the message.
	Conflict bool
	// unchecked says that the writer lock could not be checked, so that nothing more is written.
	unchecked bool
}

// Error returns the message.
func (e *Error) Error() string { return e.Message }

// Unwrap returns the error underneath.
func (e *Error) Unwrap() error { return e.Err }

// Options say what to pull and where into.
type Options struct {
	// Layout is where the checkout is.
	Layout layout.Layout
	// URL is the address of the repository, given to every command that needs it and never stored.
	URL string
	// Branch is the branch the checkout follows: Result.Branch of the checkout.
	Branch string
	// Path is the directory of the repository that is the synced directory (spec.repository.path), or empty for the whole
	// repository. What the pull compares and applies is then the snapshots of that directory (docs/adr/0036), and the commits
	// that its Result names are the snapshots', with the commits of the repository that they are of beside them.
	Path string
	// FoldsCase says that the volume holds one file for two names that differ only in case, so an update that would
	// bring such a pair in is refused (docs/adr/0079).
	FoldsCase bool
	// CaseUnknown is checkout.Options.CaseUnknown.
	CaseUnknown bool
	// Git are the settings of the Runner: the git binary, ssh and the CA bundle. The directories
	// and the look at the Git directory are taken from Layout.
	Git git.Options
	// FetchTimeout is how long a fetch may take. DefaultFetchTimeout when it is zero.
	FetchTimeout time.Duration

	// Fence is called immediately before an update is applied, and the update is not applied when
	// it returns an error. It is where the writer lock is checked (docs/adr/0012). It is not called
	// when there is nothing to apply.
	Fence func(ctx context.Context) error

	// MaxDeletions is the most files that an update may remove from the directory. An update that
	// removes more is refused with ReasonTooManyDeletions. DefaultMaxDeletions when it is zero.
	MaxDeletions int
	// RecoveryRefs is how many of the refs that keep the commit the checkout was at before an update
	// are kept. DefaultRecoveryRefs when it is zero.
	RecoveryRefs int

	// Policy is the conflict policy: which side wins when the checkout and the repository each have commits that the other
	// lacks. It is empty for a Treebind that only pulls, which has no commits of its own to put on the repository's, and
	// for which such a divergence is a failure, ReasonDiverged (docs/adr/0034).
	Policy Policy
	// OwnBranch is the branch of the repository that the agent pushes to in place of Branch, for a Treebind whose commits a person
	// merges with a pull request, or empty. What the agent pushed there last is its own work when a merge brings it back
	// (docs/adr/0107).
	OwnBranch string
	// LocalRefs is how many of the refs that keep the commits of the checkout after a resolution that moved it to the tip are
	// kept, in each of the namespaces of conflicts and of resolutions that were none. DefaultLocalRefs when it is zero.
	LocalRefs int

	// Gate is the breaker that bounds the commits of an hour (docs/adr/0035). A resolution that makes a commit asks it
	// before anything is written, and tells it when the checkout is at the commit. With none, nothing is bounded.
	Gate breaker.Gate

	// Drain is how long the merge that applies an update has to finish once the pull is told to stop. A
	// merge that is stopped while it writes the files leaves them half written, with the index and the
	// branch at the commit it came from, and the next update is refused for them (docs/adr/0028).
	// DefaultDrain when it is zero.
	Drain time.Duration

	// Free says what the volume has free, which is asked before a fetch, an update and a resolution. diskspace.Of when nil.
	Free diskspace.Probe

	// OweHooks says that the agent has hooks that are told of the files that a pull changed, so that an update leaves a run owed
	// until they have been (Puller.Owed, docs/adr/0093).
	OweHooks bool

	// Uncompared says that the checkout was opened without having been compared with the repository, because the branch was not
	// fetched for want of room (checkout.Result.Uncompared). A tip that shares no history with the checkout is then refused, as the
	// checkout refuses it (docs/adr/0017), until one that does has been seen.
	Uncompared bool
}

// Result is what a pull that worked did.
type Result struct {
	// Outcome says what the pull did.
	Outcome Outcome
	// Branch is the branch the checkout follows.
	Branch string
	// From and To are the commits the checkout moved between when it was advanced, and From is
	// empty when the checkout had no commit. Otherwise both are the commit it is at.
	From, To string
	// FromSource and ToSource are, for a directory of the repository, the commits of the repository that From and To are the
	// snapshots of, which are the ones that a person can look up. ToSource is the tip of the branch that the pull saw, and
	// FromSource is empty when the checkout was not moved, or From is not a snapshot. Both are empty for the whole repository.
	FromSource, ToSource string
	// Recovery is the ref that keeps the commit the checkout was at before it was advanced, and is
	// empty when it was not advanced or had no commit.
	Recovery string
	// Warning says what the pull could not do that does not fail it: an old recovery ref or the journal of
	// the update that it could not remove. It is empty when there is nothing to say.
	Warning string
	// Resolution says how the conflict was resolved, and is nil unless the outcome is Resolved.
	Resolution *Resolution
	// Repaired says what the pull put right before it began, such as an update that was cut off or an index that
	// could not be read (docs/adr/0028), in words for the check. It is empty when there was nothing to put right.
	Repaired string
}

// Puller pulls into one checkout. It is not safe for concurrent use: one pull runs at a time.
type Puller struct {
	// o is what New was given. It is not exported, because the Runner is made from it once and a
	// change of it afterwards would not reach the Runner.
	o   Options
	git *git.Runner
	// projector makes the snapshots of the directory, and is nil for the whole repository.
	projector *subtree.Projector
	// uncompared is Options.Uncompared until a tip that shares history with the checkout has been seen.
	uncompared bool
}

const (
	headsPrefix  = "refs/heads/"
	remotePrefix = "refs/remotes/origin/"
	// maxNamed is how many files a message names.
	maxNamed = 3
)

// New returns a Puller. It refuses what cannot work: no address, no branch, or a branch that the
// CRD would refuse.
func New(o Options) (*Puller, error) {
	if o.URL == "" {
		return nil, errors.New("pull: the URL of the repository is not set")
	}
	if o.Branch == "" {
		return nil, errors.New("pull: the branch is not set")
	}
	if err := config.CheckBranch(o.Branch); err != nil {
		return nil, fmt.Errorf("pull: the branch %q %w", o.Branch, err)
	}
	if o.MaxDeletions < 0 || o.RecoveryRefs < 0 || o.LocalRefs < 0 || o.Drain < 0 {
		return nil, errors.New("pull: MaxDeletions, RecoveryRefs, LocalRefs and Drain must not be negative")
	}
	if o.Policy != "" {
		if err := config.CheckConflictPolicy(string(o.Policy)); err != nil {
			return nil, fmt.Errorf("pull: the conflict policy %q %w", o.Policy, err)
		}
	}
	if o.FetchTimeout == 0 {
		o.FetchTimeout = DefaultFetchTimeout
	}
	if o.MaxDeletions == 0 {
		o.MaxDeletions = DefaultMaxDeletions
	}
	if o.RecoveryRefs == 0 {
		o.RecoveryRefs = DefaultRecoveryRefs
	}
	if o.LocalRefs == 0 {
		o.LocalRefs = DefaultLocalRefs
	}
	if o.Drain == 0 {
		o.Drain = DefaultDrain
	}
	runner, err := git.New(checkout.RunnerOptions(o.Layout, o.Git))
	if err != nil {
		return nil, fmt.Errorf("pull: Git cannot be set up: %w", err)
	}
	p := &Puller{o: o, git: runner, uncompared: o.Uncompared}
	if o.Path != "" {
		// The projector refuses a path that the CRD refuses.
		if p.projector, err = subtree.New(subtree.Options{Layout: o.Layout, Git: o.Git, Path: o.Path, Branch: o.Branch}); err != nil {
			return nil, fmt.Errorf("pull: Git cannot be set up: %w", err)
		}
	}
	return p, nil
}

// Pull asks the repository for the tip of the branch, fetches it if it is new, and fast-forwards
// the checkout to it if it can. A pull that could not be done is an *Error.
func (p *Puller) Pull(ctx context.Context) (Result, error) {
	// A Git directory that holds something the agent did not put there is not run Git against.
	// The Runner looks before every command as well; this says it before the repository is asked.
	if err := git.VerifyGitDir(p.o.Layout.GitDir, p.o.Layout.WorkTree); err != nil {
		return Result{}, p.fail(ReasonPullFailed, "the Git directory cannot be looked at: %v", err)
	}
	head, err := p.head(ctx)
	if err != nil {
		return Result{}, err
	}
	// What a pull that was cut off left is put right before this one begins, and said with whatever it comes to.
	repaired, failure := p.repair(ctx, head)
	if failure != nil {
		failure.Repaired = repaired
		return Result{}, failure
	}
	result, err := p.update(ctx, head)
	result.Repaired = repaired
	if failure, ok := errors.AsType[*Error](err); ok {
		failure.Repaired = repaired
	}
	return result, err
}

// Recover puts right what an update that failed in the middle of its files left, as the repair at the start of a pull does,
// and applies nothing. The agent calls it after a pull that failed, so that its commits do not wait for the next pull, which
// comes after the longer wait of a pull that failed (docs/adr/0028). It says what it did, in words for the Pull check, and says
// nothing when there was nothing to put right. As the repair, it writes only after the fence has checked the writer lock.
func (p *Puller) Recover(ctx context.Context) (string, error) {
	if err := git.VerifyGitDir(p.o.Layout.GitDir, p.o.Layout.WorkTree); err != nil {
		return "", p.fail(ReasonPullFailed, "the Git directory cannot be looked at: %v", err)
	}
	head, err := p.head(ctx)
	if err != nil {
		return "", err
	}
	note, failure := p.repair(ctx, head)
	if failure != nil {
		return note, failure
	}
	return note, nil
}

// update asks the repository for the tip of the branch and applies what is new, for a checkout that is at head.
func (p *Puller) update(ctx context.Context, head string) (Result, error) {
	remote, err := p.remoteTip(ctx)
	if err != nil {
		return Result{}, err
	}
	known, err := p.try(ctx, "rev-parse", "--verify", "--quiet", p.knownRef()+"^{commit}")
	if err != nil {
		return Result{}, p.fail(ReasonPullFailed, "the checkout in %s cannot be read: %v", p.o.Layout.GitDir, err)
	}
	tip, source, err := p.tip(ctx, remote, known)
	if err != nil {
		return Result{}, err
	}
	if err := p.sameRepository(ctx, head, tip); err != nil {
		return Result{}, err
	}
	// What is verified is what is applied: the tip that the fetch brought, and for a directory the tip of the repository that the
	// snapshot is of, and never what the question for the tip said, which the branch may have left since.
	applied := tip
	if source != "" {
		applied = source
	}
	result, err := p.advance(ctx, head, tip, applied)
	if err == nil {
		p.forgetPushedBefore(ctx)
	}
	result.ToSource = source
	if err == nil && source != "" && head != "" && head != tip && (result.Outcome == Advanced || result.Outcome == Resolved) {
		// Only a pull that moved the checkout says where it came from, so that a pull that has nothing to do asks Git nothing more.
		result.FromSource, _, _ = p.projector.Source(ctx, head)
	}
	return result, err
}

// sameRepository refuses, for a checkout that has not been compared with the repository, a tip that shares no history with it,
// with the reason of the checkout: a conflict policy would apply the files of another repository over the application's.
func (p *Puller) sameRepository(ctx context.Context, head, tip string) error {
	if !p.uncompared || head == "" {
		return nil
	}
	base, err := p.try(ctx, "merge-base", head, tip)
	if err != nil {
		return p.fail(ReasonPullFailed, "the checkout in %s cannot be compared with the repository: %v", p.o.Layout.GitDir, err)
	}
	if base == "" {
		return p.mismatch()
	}
	p.uncompared = false
	return nil
}

// mismatch is the refusal of a checkout whose history the branch of the repository does not share.
func (p *Puller) mismatch() *Error {
	return &Error{Reason: checkout.ReasonRepositoryMismatch, Message: fmt.Sprintf("the checkout in %s has no history in common "+
		"with the branch %s of the repository. It is of another repository, and Treebind does not sync it with this one. Empty %s "+
		"to start again, or set the URL back", p.o.Layout.GitDir, p.o.Branch, p.o.Layout.GitDir)}
}

// knownRef is the ref that holds the tip of the repository as the checkout last saw it: for a directory, the ref of the
// repository's own tip and not the one of the snapshots.
func (p *Puller) knownRef() string {
	if p.projector != nil {
		return subtree.RealRef(p.o.Branch)
	}
	return remotePrefix + p.o.Branch
}

// tip returns the commit that the checkout is to be compared with, and for a directory the tip of the repository that it is the
// snapshot of. It fetches only when the repository's tip is not the one that the checkout holds, which is the cheap question
// that keeps many Treebinds from hammering one Git host (R-19).
func (p *Puller) tip(ctx context.Context, remote, known string) (tip, source string, err error) {
	if p.projector == nil {
		if remote == known {
			return known, "", nil
		}
		tip, err = p.fetch(ctx)
		return tip, "", err
	}
	if remote == known {
		tip, err = p.try(ctx, "rev-parse", "--verify", "--quiet", remotePrefix+p.o.Branch+"^{commit}")
		if err != nil {
			return "", "", p.fail(ReasonPullFailed, "the checkout in %s cannot be read: %v", p.o.Layout.GitDir, err)
		}
		return tip, known, nil
	}
	return p.fetchDirectory(ctx)
}

// advance compares the checkout, which is at head, with the tip, and applies what is new. applied is the commit of the repository
// that an update would bring in, which the signature is of when the Treebind verifies one.
func (p *Puller) advance(ctx context.Context, head, tip, applied string) (Result, error) {
	if head == tip {
		return Result{Outcome: UpToDate, Branch: p.o.Branch, From: head, To: tip}, nil
	}
	if head != "" {
		ours, theirs, err := p.sides(ctx, head, tip)
		if err != nil {
			return Result{}, err
		}
		switch {
		case ours > 0 && theirs == 0:
			return Result{Outcome: Ahead, Branch: p.o.Branch, From: head, To: head}, nil
		case ours > 0 && p.o.Policy != "":
			// Before the resolution, and outside it: an update that is not verified is no conflict, and nothing of it is merged.
			if err := p.checkSigned(ctx, applied); err != nil {
				return Result{}, err
			}
			return p.resolve(ctx, head, tip, ours, theirs)
		case ours > 0:
			return Result{}, p.fail(ReasonDiverged, "the checkout and the branch %s of the repository have gone different ways: "+
				"the checkout has %d commit(s) that the repository does not, and the repository has %d that the checkout does not. "+
				"Nothing was written, because this Treebind has no conflict policy to say what wins", p.o.Branch, ours, theirs)
		}
		back, err := p.bringsOwnBack(ctx, head, tip)
		if err != nil {
			return Result{}, err
		}
		if back {
			if err := p.checkSigned(ctx, applied); err != nil {
				return Result{}, err
			}
			return p.resolve(ctx, head, tip, ours, theirs)
		}
	}
	if err := p.checkSigned(ctx, applied); err != nil {
		return Result{}, err
	}
	return p.fastForward(ctx, head, tip)
}

// checkSigned verifies the commit of the repository that the update would bring in, when the Treebind verifies, and is called
// only for an update that would be applied: one that is up to date, or ahead, or that has diverged with no policy to resolve it,
// writes nothing and asks nothing of the file of signers. It is checked before the lock, the journal and the first write.
func (p *Puller) checkSigned(ctx context.Context, applied string) error {
	refused := checkout.CheckSigned(ctx, p.git, applied)
	switch {
	case refused == nil:
		return nil
	case refused.Reason == ReasonVerificationFailed:
		return &Error{Reason: refused.Reason, Message: refused.Message, Err: refused.Err}
	}
	// A failure to ask, which is not a refusal of the commit and is not a pass either.
	return p.fail(ReasonPullFailed, "the signature of the update cannot be checked: %v", refused.Err)
}

// head returns the commit the checkout is at, or an empty string when its branch has none yet, and
// refuses a checkout that is not on the branch.
func (p *Puller) head(ctx context.Context) (string, error) {
	// Empty when HEAD is not on a branch: the command answers with exit status 1.
	branch, err := p.try(ctx, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return "", p.fail(ReasonPullFailed, "the checkout in %s cannot be read: %v", p.o.Layout.GitDir, err)
	}
	if branch != headsPrefix+p.o.Branch {
		return "", p.fail(ReasonPullFailed, "the checkout in %s follows %s and not the branch %s, and a pull does not switch it",
			p.o.Layout.GitDir, describe(branch), p.o.Branch)
	}
	head, err := p.try(ctx, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return "", p.fail(ReasonPullFailed, "the checkout in %s cannot be read: %v", p.o.Layout.GitDir, err)
	}
	return head, nil
}

// remoteTip asks the repository for the commit its branch is at.
func (p *Puller) remoteTip(ctx context.Context) (string, error) {
	out, err := p.git.Run(ctx, "ls-remote", "--", p.o.URL, headsPrefix+p.o.Branch)
	if err != nil {
		return "", p.fail(ReasonFetchFailed, "the repository cannot be asked for the branch %s: %v", p.o.Branch, err)
	}
	for line := range strings.Lines(string(out.Stdout)) {
		if commit, name, ok := strings.Cut(strings.TrimRight(line, "\r\n"), "\t"); ok && name == headsPrefix+p.o.Branch {
			return commit, nil
		}
	}
	return "", p.fail(ReasonBranchGone, "the repository has no branch %s any more. Set repository.branch to a branch it has, "+
		"or put the branch back", p.o.Branch)
}

// fetch fetches the branch into refs/remotes/origin, as the checkout does, and returns the commit
// it is at. The URL is on the command line, and the tags and FETCH_HEAD, which names it, are left out.
func (p *Puller) fetch(ctx context.Context) (string, error) {
	if err := p.roomToFetch(); err != nil {
		return "", err
	}
	refspec := "+" + headsPrefix + p.o.Branch + ":" + remotePrefix + p.o.Branch
	if _, err := p.git.RunTimeout(ctx, p.o.FetchTimeout, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head",
		"--", p.o.URL, refspec); err != nil {
		return "", p.fetchFailed(err)
	}
	out, err := p.git.Run(ctx, "rev-parse", "--verify", remotePrefix+p.o.Branch+"^{commit}")
	if err != nil {
		return "", p.fail(ReasonFetchFailed, "the branch %s was fetched but cannot be read: %v", p.o.Branch, err)
	}
	return strings.TrimSpace(string(out.Stdout)), nil
}

// fetchDirectory fetches the branch into the ref that a fetch brings the tip to, and makes the snapshot of the directory at it, which
// is the one that the checkout is compared with, and then holds the tip. It returns the snapshot and the tip it is of.
func (p *Puller) fetchDirectory(ctx context.Context) (snapshot, source string, err error) {
	if err := p.roomToFetch(); err != nil {
		return "", "", err
	}
	refspec := "+" + headsPrefix + p.o.Branch + ":" + subtree.FetchRef(p.o.Branch)
	if _, err := p.git.RunTimeout(ctx, p.o.FetchTimeout, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head",
		"--", p.o.URL, refspec); err != nil {
		return "", "", p.fetchFailed(err)
	}
	if p.uncompared {
		// Before the snapshot is made, which would be held in place of the checkout's own: one of another repository has no history
		// in common with the checkout either, and a URL that is set back would be refused again.
		shares, err := p.projector.Shares(ctx)
		if err != nil {
			return "", "", p.fail(ReasonPullFailed, "the checkout in %s cannot be compared with the repository: %v", p.o.Layout.GitDir, err)
		}
		if !shares {
			return "", "", p.mismatch()
		}
	}
	projection, err := p.projector.Project(ctx)
	if err != nil {
		if refusal, ok := errors.AsType[*subtree.Error](err); ok {
			return "", "", &Error{Reason: refusal.Reason, Message: refusal.Message, Err: refusal}
		}
		return "", "", p.fail(ReasonPullFailed, "the files of the directory of the branch %s cannot be made: %v", p.o.Branch, err)
	}
	return projection.Snapshot, projection.Real, nil
}

// roomToFetch refuses a fetch on a volume that has less than the reserve: what a fetch brings is not known before it.
func (p *Puller) roomToFetch() error {
	return p.room(p.o.Layout.GitDir, diskspace.Need{}, "the branch "+p.o.Branch+" was not fetched", diskspace.NothingWritten)
}

// room refuses a step for which the volume of dir has too little room, with what the step writes beside the reserve.
// state says what the step left as it was, in a sentence that begins with a full stop.
func (p *Puller) room(dir string, writes diskspace.Need, what, state string) error {
	err := diskspace.Check(p.o.Free, dir, writes)
	if err == nil {
		return nil
	}
	return &Error{Reason: ReasonInsufficientSpace, Message: what + ": " + err.Error() + state + diskspace.Remedy, Err: err}
}

// unchanged says of a step that comes after a fetch that the checkout is as it was: the objects of the fetch are written.
const unchanged = ". The checkout was not changed"

// fetchFailed is the error of a fetch that failed. A fetch that the volume did not take, because it is full or over its quota, is
// InsufficientSpace, and one that a read-only volume refused PullFailed, as any other write that the volume refuses: the
// repository answered, and the volume waits for a person. FetchFailed is for a repository that could not be asked, which the agent waits for by itself.
func (p *Puller) fetchFailed(err error) *Error {
	if git.VolumeRefused(err) {
		return p.fail(ReasonPullFailed, "the branch %s cannot be fetched, because the volume cannot be written: %v", p.o.Branch, err)
	}
	return p.fail(ReasonFetchFailed, "the branch %s cannot be fetched: %v", p.o.Branch, err)
}

// fastForward applies the commits up to tip to the checkout, which is at from, or has no commit
// when from is empty.
func (p *Puller) fastForward(ctx context.Context, from, to string) (Result, error) {
	return p.apply(ctx, from, to, move{keep: true})
}

// checkCollisions refuses, for a volume that folds case, an update to a commit that has names that differ only in case, as
// the first checkout does (docs/adr/0079). It only reads.
func (p *Puller) checkCollisions(ctx context.Context, to string) *Error {
	if !p.o.FoldsCase {
		return nil
	}
	refused := checkout.CheckCollisions(ctx, p.git, to)
	switch {
	case refused == nil:
		return nil
	case refused.Reason != ReasonCaseCollision:
		return p.fail(ReasonPullFailed, "the files of the update cannot be listed: %v", refused.Err)
	case p.o.CaseUnknown:
		return &Error{Reason: refused.Reason, Message: refused.Message + checkout.UnmeasuredCaseHint, Err: refused.Err}
	}
	return &Error{Reason: refused.Reason, Message: refused.Message + unchanged, Err: refused.Err}
}

// move says how the checkout is brought to a commit.
type move struct {
	// switching brings the checkout to a commit that is not a descendant of the one it is at, which a merge does not,
	// with the checkout that a switch of branches is, and that Git refuses for the same files.
	switching bool
	// keep makes the ref that keeps the commit the checkout was at, as an update does. A resolution of commits of the checkout does
	// not: they are kept by its own ref, or are in the history of what it makes.
	keep bool
}

// apply brings the checkout, which is at from, or has no commit when from is empty, to the commit, with every check
// that an update has: the state directory, the cap on deletions, the lock, the journal and Git's refusal to write
// over a local edit.
func (p *Puller) apply(ctx context.Context, from, to string, how move) (Result, error) {
	if refused := checkout.CheckReserved(ctx, p.git, p.o.Layout, p.o.Branch, to); refused != nil {
		if refused.Reason == ReasonReservedPath {
			return Result{}, &Error{Reason: refused.Reason, Message: refused.Message, Err: refused.Err}
		}
		// A failure to list the files of the update. The reason of the checkout for it is not one of
		// a pull's, and a refusal of the Git directory keeps its own through fail.
		return Result{}, p.fail(ReasonPullFailed, "the files of the update cannot be listed: %v", refused.Err)
	}
	if err := p.checkCollisions(ctx, to); err != nil {
		return Result{}, err
	}
	if err := p.checkDeletions(ctx, from, to); err != nil {
		return Result{}, err
	}
	if err := p.checkRemoved(ctx, from, to); err != nil {
		return Result{}, err
	}
	// An update that does not fit is not begun, so that the files are not left half written (R-30).
	writes, uncounted := checkout.Writes(ctx, p.git, p.o.Layout, from, to)
	if err := p.room(p.o.Layout.WorkTree, writes, "the update was not applied", unchanged); err != nil {
		return Result{}, err
	}
	// Immediately before the first write, so that the lock is checked as late as it can be, and before
	// the ref that keeps the commit the checkout is at, which is a write too.
	if p.o.Fence != nil {
		if err := p.o.Fence(ctx); err != nil {
			return Result{}, p.fail(ReasonRefused, "the update was not applied: %v", err)
		}
	}
	var recovery string
	var refs []recoveryRef
	if from != "" && how.keep {
		var err error
		if recovery, refs, err = p.keepRecovery(ctx, from); err != nil {
			return Result{}, err
		}
	}

	// An update does not begin once the agent was told to stop, and one that has begun is not cut off by
	// the stop, but given Drain to finish (docs/adr/0028): a merge that is stopped while it writes the
	// files leaves them half written.
	if err := ctx.Err(); err != nil {
		return Result{}, p.fail(ReasonPullFailed, "the update was not applied, because the agent was told to stop: %v", err)
	}
	owes, notKept := p.owe(from)
	// The journal says that the files of the update may be half written from here on, so that a start that finds
	// it knows to put them back (docs/adr/0028). An update that cannot be recorded is not applied.
	if err := p.writeJournal(from, to); err != nil {
		return Result{}, p.fail(ReasonPullFailed, "the update was not applied, because its journal cannot be written in %s: %v",
			p.o.Layout.StateDir, err)
	}
	applying, applied := drained(ctx, p.o.Drain)
	defer applied()

	// --ff-only: Git applies the update, or writes nothing. It refuses when a file the update
	// changes has a local edit, and when an untracked file is in the way, and leaves every other
	// local edit as it is. --no-overwrite-ignore: Git writes over an untracked file that a .gitignore
	// hides, unless it is told not to, and a file that the application keeps out of the repository,
	// a .env or a local config, is the application's all the same.
	args := []string{"merge", "--quiet", "--ff-only", "--no-overwrite-ignore", to}
	if how.switching {
		// A checkout of the branch at the commit, which writes the files the way a merge does, and is told the same:
		// without --no-overwrite-ignore it writes over an ignored file that the application keeps, as reset does.
		args = []string{"checkout", "--quiet", "--no-overwrite-ignore", "-B", p.o.Branch, to}
	}
	if _, err := p.git.RunTimeout(applying, p.o.FetchTimeout, args...); err != nil {
		failure := p.mergeFailed(ctx, from, to, err)
		if failure.Reason == ReasonBlocked {
			// Git refused before it wrote a file. Any other failure may have left some written, and the journal stays
			// for the repair to put them back, which the agent runs at once (Puller.Recover) and the next pull begins with.
			_ = p.removeJournal()
			if owes {
				// Nothing changed, and an update that is refused at every interval is not to leave a run from an older commit. One that
				// stays is of no harm: it is forgotten when the hooks are next to be told and no file differs.
				_ = owed.Clear(p.o.Layout.StateDir)
			}
		} else {
			failure.Cut = true
		}
		return Result{}, failure
	}
	var warnings []string
	for _, warning := range []string{uncounted, notKept} {
		if warning != "" {
			warnings = append(warnings, warning)
		}
	}
	if err := p.removeJournal(); err != nil {
		warnings = append(warnings, fmt.Sprintf("the journal of the update cannot be removed from %s: %v", p.o.Layout.StateDir, err))
	}
	if warning := p.tidyRecovery(ctx, refs); warning != "" {
		warnings = append(warnings, warning)
	}
	return Result{Outcome: Advanced, Branch: p.o.Branch, From: from, To: to, Recovery: recovery, Warning: strings.Join(warnings, "; ")}, nil
}

// drained returns the context of a command that a stop of ctx does not cut off, and the function that
// says that the command is over. The command goes on after ctx is done, and is stopped drain after that,
// when it has not ended.
func drained(ctx context.Context, drain time.Duration) (context.Context, func()) {
	running, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	over := make(chan struct{})
	go func() {
		select {
		case <-over:
			return
		case <-ctx.Done():
		}
		timer := time.NewTimer(drain)
		defer timer.Stop()
		select {
		case <-over:
		case <-timer.C:
			cancel(context.Cause(ctx))
		}
	}()
	return running, func() {
		close(over)
		cancel(nil)
	}
}

// mergeFailed turns the failure of the fast-forward into its reason, and names the files that are
// in the way when Git refused for them.
func (p *Puller) mergeFailed(ctx context.Context, from, to string, err error) *Error {
	if gitErr, ok := errors.AsType[*git.Error](err); ok && strings.Contains(gitErr.Stderr, "would be overwritten") {
		blocked := p.inTheWay(ctx, from, to)
		what := "a file that the update changes has a local edit or an untracked file is in its way"
		if len(blocked) > 0 {
			what = fmt.Sprintf("%d file(s) that the update changes have a local edit or an untracked file in the way, for example %s",
				len(blocked), strings.Join(blocked[:min(len(blocked), maxNamed)], ", "))
		}
		return p.fail(ReasonBlocked, "the checkout was not updated, because %s. Treebind does not write over them; "+
			"revert or remove them, or let them be committed, and the next pull goes on", what)
	}
	return p.fail(ReasonPullFailed, "the checkout in %s cannot be updated: %v", p.o.Layout.WorkTree, err)
}

// checkRemoved refuses an update that changes a file that is gone from the work tree. A removal is a local edit as much as a
// change is, and Git's fast-forward and checkout write such a file again: the file would come back, and its removal would be
// lost before it is committed. A file below a link that took the place of its directory is gone too, and Git would remove
// the link of the application to write it.
func (p *Puller) checkRemoved(ctx context.Context, from, to string) error {
	if from == "" {
		return nil
	}
	removed, err := p.git.List(ctx, "ls-files", "-z", "--deleted")
	if errors.Is(err, git.ErrOutputLimit) {
		return p.failUnlisted("so many files were removed from the directory")
	}
	if err != nil {
		return p.fail(ReasonPullFailed, "the files that were removed from %s cannot be listed: %v", p.o.Layout.WorkTree, err)
	}
	if len(removed) == 0 {
		return nil
	}
	// The files that the update adds or changes: one that it deletes is gone on both sides.
	changed, err := p.git.List(ctx, "diff-tree", "-r", "-z", "--no-renames", "--diff-filter=d", "--name-only", from, to)
	if errors.Is(err, git.ErrOutputLimit) {
		return p.failUnlisted("the update changes so many files")
	}
	if err != nil {
		return p.fail(ReasonPullFailed, "the files of the update cannot be listed: %v", err)
	}
	gone := make(map[string]bool, len(removed))
	for _, name := range removed {
		gone[name] = true
	}
	var blocked []string
	for _, name := range changed {
		if gone[name] {
			blocked = append(blocked, name)
		}
	}
	if len(blocked) == 0 {
		return nil
	}
	return p.fail(ReasonBlocked, "the checkout was not updated, because %d file(s) that the update changes were removed from the "+
		"directory, for example %s. Treebind does not write over them; let the removal be committed, or put the files back, and "+
		"the next pull goes on", len(blocked), strings.Join(blocked[:min(len(blocked), maxNamed)], ", "))
}

// failUnlisted is the refusal of an update when the names of the files do not fit the output limit of Git, so that Treebind
// cannot tell whether the update changes a file that the application removed. The cause is said, and the update is tried again
// at the next interval, as for a file that is named.
func (p *Puller) failUnlisted(cause string) *Error {
	return p.fail(ReasonBlocked, "the checkout was not updated, because %s that Treebind cannot list them, and so cannot tell whether "+
		"the update changes one that was removed. Treebind does not write over a file that was removed; let the removals be "+
		"committed, or put the files back, and the next pull goes on"+checkout.ListHint, cause)
}

// inTheWay lists the files that the update changes and that have a local edit or are untracked, for
// the message. It is not what decides: Git decided. It returns nothing when it cannot tell.
func (p *Puller) inTheWay(ctx context.Context, from, to string) []string {
	var changed []string
	var err error
	if from == "" {
		changed, err = p.git.List(ctx, "ls-tree", "-r", "-z", "--name-only", to)
	} else {
		changed, err = p.git.List(ctx, "diff-tree", "-r", "-z", "--no-renames", "--name-only", from, to)
	}
	if err != nil {
		return nil
	}
	local, err := p.git.List(ctx, "ls-files", "-z", "--modified", "--others")
	if err != nil {
		return nil
	}
	edited := make(map[string]bool, len(local))
	for _, name := range local {
		edited[name] = true
	}
	var blocked []string
	for _, name := range changed {
		if edited[name] {
			blocked = append(blocked, name)
		}
	}
	return blocked
}

// sides counts the commits that the checkout has and the commit it is compared with does not, and
// the other way round. A failure to count is an error and not a count: two commits that could not be
// compared are not commits that went different ways, and what is done about those is not to be done
// on a guess.
func (p *Puller) sides(ctx context.Context, head, tip string) (ours, theirs int, err error) {
	out, err := p.git.Run(ctx, "rev-list", "--left-right", "--count", head+"..."+tip)
	if err != nil {
		return 0, 0, p.fail(ReasonPullFailed, "the commits %s and %s cannot be compared: %v", short(head), short(tip), err)
	}
	if _, err := fmt.Sscanf(strings.TrimSpace(string(out.Stdout)), "%d\t%d", &ours, &theirs); err != nil {
		return 0, 0, p.fail(ReasonPullFailed, "the commits %s and %s cannot be compared: Git counted %q", short(head), short(tip),
			strings.TrimSpace(string(out.Stdout)))
	}
	return ours, theirs, nil
}

// short is how much of a commit a message shows.
func short(commit string) string { return commit[:min(len(commit), 12)] }

// try runs a command whose exit status 1 is an answer of nothing and not a failure, such as
// rev-parse --verify --quiet, and returns what it wrote, which is empty for that answer.
func (p *Puller) try(ctx context.Context, args ...string) (string, error) {
	out, err := p.git.Run(ctx, args...)
	if err == nil {
		return strings.TrimSpace(string(out.Stdout)), nil
	}
	if gitErr, ok := errors.AsType[*git.Error](err); ok && gitErr.ExitCode == 1 {
		return "", nil
	}
	return "", err
}

// fail returns an *Error. The last of the arguments that is an error is the one underneath. One
// that is a refusal to run Git against the Git directory is the error of the checkout for that.
func (p *Puller) fail(reason, format string, args ...any) *Error {
	// ReasonRefused is the reason of the writer lock that could not be checked, whatever it is turned into below.
	e := &Error{Reason: reason, Message: fmt.Sprintf(format, args...), unchecked: reason == ReasonRefused}
	for _, arg := range args {
		if err, ok := arg.(error); ok {
			e.Err = err
		}
	}
	if refusal, ok := checkout.Refusal(e.Err); ok {
		return &Error{Reason: refusal.Reason, Message: refusal.Message, Err: refusal.Err}
	}
	// What Git wrote after the kill says nothing of why, and a fetch that it ended is no host that cannot be reached.
	if hint := checkout.MemoryHint(e.Err); hint != "" {
		e.Message += hint
		return e
	}
	if errors.Is(e.Err, git.ErrOutputLimit) {
		e.Message += checkout.ListHint
		return e
	}
	if git.SigningKeyUnusable(e.Err) {
		e.Reason, e.Message = ReasonSigningFailed, e.Message+checkout.SigningHintOf(e.Err)
		return e
	}
	if (reason == ReasonPullFailed || reason == ReasonFetchFailed || reason == ReasonRefused) && diskspace.Exhausted(e.Err) {
		e.Reason = ReasonInsufficientSpace
	}
	if reason == ReasonFetchFailed {
		if why, hint, refused := checkout.RefusedHostKey(e.Err); refused {
			e.Reason, e.Message = why, e.Message+hint
		} else if git.AuthenticationFailed(e.Err) {
			e.Reason, e.Message = ReasonAuthenticationFailed, e.Message+checkout.AuthenticationHintOf(e.Err)
		} else if git.CertificateNotTrusted(e.Err) {
			e.Reason, e.Message = ReasonCertificateNotTrusted, e.Message+checkout.CertificateHintOf(e.Err)
		}
	}
	return e
}

// describe says what a checkout follows, for a message.
func describe(branch string) string {
	if branch == "" {
		return "no branch"
	}
	return "the branch " + strings.TrimPrefix(branch, headsPrefix)
}
