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

package push

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/treebind/treebind/internal/agent/git"
	"github.com/treebind/treebind/internal/agent/pushed"
)

// pushOwn is Push for a Treebind that sends the commits of its checkout to a branch of its own, so that a person merges them with a
// pull request (docs/adr/0082). It is called with what Push has read and checked already: the head of the checkout, the last known
// tip of the followed branch and whether there is one, and how many commits wait. The checkout is based on that tip, so the commits
// that wait are the agent's own, and they are what the pull request carries.
//
// The own branch is the agent's, and it is written in the ways that cannot lose what a person put there:
//
//   - The repository has no such branch: it is made, with a push that fails if it exists by then.
//   - The branch is at the head already: nothing is sent.
//   - The branch is at a commit that the head has below it: the commits are added, as a fast-forward, whether or not the checkout
//     remembers having pushed there, so a checkout that was made again carries on where the branch is.
//   - The branch is at a commit that the head does not have below it, which happens when a resolution that follows the repository
//     wrote the commits again or a squash merge left the branch behind: it is replaced, and only if it is at the commit that the
//     agent pushed there last, which the tracking ref of the branch records, and the checkout kept before the push (see package
//     pushed). The push is made with a lease on that commit, so that one that a person made in the meantime is not written over either.
//   - Anything else is a commit that the agent did not push, which it does not write over: it says so, and a person decides.
//
// What is sent is checked against the scope as for a push to the followed branch (p.guard, docs/adr/0053): from the last known tip of
// that branch and from where the repository says it is, because the tracking ref is a file that whoever planted a commit could move,
// and a commit that reaches any branch runs the workflows of the repository. The followed branch and its tracking ref are not touched.
func (p *Pusher) pushOwn(ctx context.Context, local, known string, has bool, waiting int) (Result, error) {
	own := p.o.OwnBranch
	ref := headsPrefix + own
	// An agent that does not hold the writer lock does not ask the repository either; the lock is checked again before the push.
	if err := p.checkFence(ctx); err != nil {
		return Result{}, err
	}
	base := ""
	if has {
		base = known
	}
	if err := p.guard(ctx, base, local); err != nil {
		return Result{}, err
	}
	tip, onHost, err := p.remoteTipOf(ctx, own)
	if err != nil {
		return Result{}, err
	}

	recorded, _, err := p.try(ctx, "rev-parse", "--verify", "--quiet", remotePrefix+own+"^{commit}")
	if err != nil {
		return Result{}, p.fail(err, "the last commit pushed to the branch %s cannot be read: %v", own, err)
	}
	kept, _ := pushed.Read(p.o.Layout.StateDir, own)
	if onHost && tip != recorded && tip == kept.Last {
		// The agent ended after the repository took its last push and before it recorded that, or never got the answer. It is recorded
		// before this push, which can fail as well and keeps another commit as the last.
		if p.noteOwnTip(ctx, tip) == "" {
			recorded = tip
		}
	}

	from, commits, replace := "", waiting, false
	if onHost {
		if tip == local {
			result := Result{Outcome: NothingToPush, Branch: own, OwnBranch: true, From: tip, To: tip}
			// A push that the repository took, whose note could not be made, left the record behind the branch, and a branch that has to
			// be replaced later would be refused for it. The branch is at the head, which is a commit that the agent made, so it is its own.
			if recorded != local {
				result.Warning = p.noteOwnTip(ctx, local)
			}
			if kept.Last != local {
				unkept := ""
				if err := p.checkFence(ctx); err != nil {
					unkept = err.Error()
				} else {
					unkept = p.keepPushed(pushed.Commits{Last: local, Before: kept.Last})
				}
				result.Warning = joined(result.Warning, unkept)
			}
			return result, nil
		}
		behind, err := p.isBehind(ctx, tip, local)
		if err != nil {
			return Result{}, err
		}
		from = tip
		if behind {
			if commits, err = p.waiting(ctx, tip, true, local); err != nil {
				return Result{}, p.fail(err, "the commits that wait to be pushed cannot be counted: %v", err)
			}
		} else {
			if recorded != tip {
				return Result{}, &Error{Reason: ReasonPushRejected, Message: fmt.Sprintf("the branch %s of the repository is at %s, which the agent "+
					"did not push there, and does not have under what it would push, so it is not written over. The agent replaces its own "+
					"branch only over the commit that it pushed last. A person looks at the commit, and deletes the branch if it is not wanted", own, tip)}
			}
			replace = true
		}
	}

	if p.o.Fence != nil {
		if err := p.o.Fence(ctx); err != nil {
			return Result{}, p.fail(err, "nothing was pushed, because the writer lock could not be checked: %v", err)
		}
	}
	// What is about to be pushed is kept before it is, because the answer to a push that the repository took can be lost.
	before := tip
	if !onHost {
		// As after a person deleted the branch with the merge. What it was at then is what the repository is known to have taken last.
		before = cmp.Or(recorded, kept.Last)
	}
	unkept := p.keepPushed(pushed.Commits{Last: local, Before: before})
	var out git.Result
	if replace {
		out, err = p.git.PushReplacing(ctx, p.o.Timeout, p.o.URL, local, tip)
	} else {
		out, err = p.git.RunTimeout(ctx, p.o.Timeout, "push", "--porcelain", "--no-verify", "--", p.o.URL, local+":"+ref)
	}
	status, failure := p.judge(out, err, own, replace)
	if failure != nil {
		if failure.Reason == ReasonNonFastForward {
			// The repository moved between the look and the push. For the followed branch the next pull puts that right, and for this one
			// it does not: it is a commit of a person on the own branch, which the next look refuses to write over.
			failure = &Error{Reason: ReasonPushRejected, Err: failure.Err, Message: fmt.Sprintf("the branch %s of the repository moved after the "+
				"agent looked at it, so the agent did not push to it: a person pushed there. The agent does not write over it", own)}
		}
		return Result{}, failure
	}

	result := Result{Outcome: Pushed, Branch: own, OwnBranch: true, Replaced: replace, From: from, To: local, Commits: commits}
	if status.flag == '=' {
		// The repository had the commits already, from another way, and the checkout did not know.
		result.Outcome, result.Commits, result.From, result.Replaced = NothingToPush, 0, local, false
	}
	result.Warning = joined(p.noteOwnTip(ctx, local), unkept)
	return result, nil
}

// keepPushed keeps the commits that the own branch is at (see package pushed), right after the writer lock was checked, and returns what
// to say when it could not. The push is made all the same: the commits are for a merge that comes before the next push, and for an agent
// that ends before the push is recorded.
func (p *Pusher) keepPushed(commits pushed.Commits) string {
	if err := pushed.Write(p.o.Layout.StateDir, p.o.OwnBranch, commits); err != nil {
		return fmt.Sprintf("what is pushed to the branch %s could not be kept, so when a person merges it now, its version of a file can "+
			"take the place of a newer one on the volume: %v", p.o.OwnBranch, err)
	}
	return ""
}

// joined is the two warnings as one, of which each may be empty.
func joined(a, b string) string { return strings.Trim(a+"; "+b, "; ") }

// noteOwnTip records that the own branch is at the commit, which is what the agent pushed there last, and returns what to say when
// it could not: a write that is made without the writer lock is not made. Without the note a branch that has to be replaced later is
// refused until a person deletes it, or until the next look finds the branch at the head and puts the note right.
func (p *Pusher) noteOwnTip(ctx context.Context, commit string) string {
	if err := p.moveRef(ctx, remotePrefix+p.o.OwnBranch, commit); err != nil {
		return fmt.Sprintf("the repository took the push, but the checkout's note of what it pushed to the branch %s (%s) could "+
			"not be moved, so a later push that has to replace the branch is refused until the note is put right: %v",
			p.o.OwnBranch, remotePrefix+p.o.OwnBranch, err)
	}
	return ""
}

// isBehind says whether the commit that a branch of the repository is at is one that the head has below it: that the checkout has
// the object, and the head is built on it, which is what makes a push of the head a fast-forward of the branch.
func (p *Pusher) isBehind(ctx context.Context, tip, head string) (bool, error) {
	_, known, err := p.try(ctx, "rev-parse", "--verify", "--quiet", tip+"^{commit}")
	if err != nil {
		return false, p.fail(err, "the commit %s that the branch %s of the repository is at cannot be read: %v", tip, p.o.OwnBranch, err)
	}
	if !known {
		return false, nil
	}
	behind, err := p.isAncestor(ctx, tip, head)
	if err != nil {
		return false, p.fail(err, "the branch %s of the checkout cannot be compared with the repository's: %v", p.o.OwnBranch, err)
	}
	return behind, nil
}
