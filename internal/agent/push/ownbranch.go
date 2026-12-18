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
	"context"
	"fmt"

	"github.com/mohanedmoh/treebind/internal/agent/git"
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
//     agent pushed there last, which the tracking ref of the branch records. The push is made with a lease on that commit, so that
//     one that a person made in the meantime is not written over either.
//   - Anything else is a commit that the agent did not push, which it does not write over: it says so, and a person decides.
//
// What is sent is checked against the scope as for the followed branch, from the last known tip of that branch, and the followed
// branch and its tracking ref are not touched.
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
	if err := p.checkRange(ctx, base, local); err != nil {
		return Result{}, err
	}
	tip, onHost, err := p.remoteTipOf(ctx, own)
	if err != nil {
		return Result{}, err
	}

	from, commits, replace := "", waiting, false
	if onHost {
		if tip == local {
			return Result{Outcome: NothingToPush, Branch: own, OwnBranch: true, From: tip, To: tip}, nil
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
			recorded, hasRecord, err := p.try(ctx, "rev-parse", "--verify", "--quiet", remotePrefix+own+"^{commit}")
			if err != nil {
				return Result{}, p.fail(err, "the last commit pushed to the branch %s cannot be read: %v", own, err)
			}
			if !hasRecord || recorded != tip {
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
	var out git.Result
	if replace {
		out, err = p.git.PushReplacing(ctx, p.o.Timeout, p.o.URL, local, tip)
	} else {
		out, err = p.git.RunTimeout(ctx, p.o.Timeout, "push", "--porcelain", "--no-verify", "--", p.o.URL, local+":"+ref)
	}
	status, failure := p.judge(out, err, own, replace)
	if failure != nil {
		return Result{}, failure
	}

	result := Result{Outcome: Pushed, Branch: own, OwnBranch: true, Replaced: replace, From: from, To: local, Commits: commits}
	if status.flag == '=' {
		// The repository had the commits already, from another way, and the checkout did not know.
		result.Outcome, result.Commits, result.From, result.Replaced = NothingToPush, 0, local, false
	}
	if err := p.moveRef(ctx, remotePrefix+own, local); err != nil {
		result.Warning = fmt.Sprintf("the repository took the push, but the checkout's note of what it pushed to the branch %s (%s) could "+
			"not be moved, so a later push that has to replace the branch is refused until a person deletes it: %v", own, remotePrefix+own, err)
	}
	return result, nil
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
