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

package checkout

import (
	"context"
	"errors"
	"strings"

	"github.com/mohanedmoh/treebind/internal/agent/config"
	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/layout"
	"github.com/mohanedmoh/treebind/internal/agent/subtree"
)

const (
	// refHead is the name of HEAD in the listing of ls-remote, and symrefPrefix starts the line
	// that says which ref it names.
	refHead      = "HEAD"
	symrefPrefix = "ref: "
	headsPrefix  = "refs/heads/"
	remotePrefix = "refs/remotes/origin/"
	// fallbackBranch is the branch of a repository that has no commits and names no
	// default branch.
	fallbackBranch = "main"
)

// remoteState is what the repository says about the branch.
type remoteState struct {
	// branch is the branch to follow: the one the Treebind names, or the default branch.
	branch string
	// tip is the commit the branch is at, or empty when it has no commit on the repository.
	tip string
}

// askRemote asks the repository for its default branch and for the tip of the branch.
// A branch that is not there is an error when the repository has commits, and not when it
// has none, because a repository that was just made is a good place to start.
func (c *checkout) askRemote(ctx context.Context) (remoteState, error) {
	patterns := []string{refHead}
	if c.Branch != "" {
		patterns = append(patterns, headsPrefix+c.Branch)
	}
	args := append([]string{"ls-remote", "--symref", "--", c.URL}, patterns...)
	out, err := c.git.Run(ctx, args...)
	if err != nil {
		return remoteState{}, fail(ReasonFetchFailed, "the repository cannot be asked for its branches: %v", err)
	}
	listing := parseListing(string(out.Stdout))

	branch := c.Branch
	if branch == "" {
		branch = listing.defaultBranch
	}
	if branch == "" {
		branch = fallbackBranch
	}
	// A branch that the Treebind names was checked when the checkout began. The default
	// branch is the repository's choice, and may be a name the agent does not take.
	if c.Branch == "" {
		if err := config.CheckBranch(branch); err != nil {
			return remoteState{}, fail(ReasonBranchNotFound, "the default branch %q of the repository cannot be followed: %v", branch, err)
		}
	}
	tip := listing.heads[branch]
	if tip == "" && c.Branch == "" && listing.defaultBranch != "" {
		// The default branch was found through HEAD, which is its tip.
		tip = listing.head
	}
	if tip != "" {
		return remoteState{branch: branch, tip: tip}, nil
	}

	// The branch has no commit. That is fine for a repository that has none at all, which is
	// a good place to start. It is not for one that has branches: the one that was named is
	// not among them, or HEAD names one that is not there.
	has, err := c.remoteHasBranches(ctx)
	if err != nil {
		return remoteState{}, err
	}
	if has && c.Branch != "" {
		return remoteState{}, fail(ReasonBranchNotFound,
			"the repository has no branch %s. Set repository.branch to a branch it has", c.Branch)
	}
	if has {
		return remoteState{}, fail(ReasonBranchNotFound,
			"the repository has no default branch to follow. Set repository.branch to the branch to sync")
	}
	return remoteState{branch: branch}, nil
}

// remoteHasBranches reports whether the repository has a branch, any branch.
func (c *checkout) remoteHasBranches(ctx context.Context) (bool, error) {
	out, err := c.git.Run(ctx, "ls-remote", "--heads", "--", c.URL)
	if err != nil {
		return false, fail(ReasonFetchFailed, "the repository cannot be asked for its branches: %v", err)
	}
	return len(strings.TrimSpace(string(out.Stdout))) > 0, nil
}

// fetch fetches the branch and returns the commit that the checkout is to be at: the tip, which it keeps in refs/remotes/origin,
// or, for a directory of the repository, the snapshot of the directory at the tip, which the tip is kept beside in a ref of its
// own. The URL is on the command line and not in the config; the tags and the FETCH_HEAD file, which names the URL, are left out.
// remoteTip is what the repository says that the branch is at. A fetch of the one that the checkout holds already brings nothing
// and needs no room, so that a start on a volume with little room opens a checkout whose commits wait to be pushed. compare
// refuses, for a directory, a tip that has no history in common with the one that the checkout holds, before its snapshot is made:
// a snapshot of another repository would be held in place of the checkout's own, and a URL that is set back would not reopen it.
func (c *checkout) fetch(ctx context.Context, remoteTip string, compare bool) (string, error) {
	into, holds := remotePrefix+c.branch, remotePrefix+c.branch
	if c.projector != nil {
		into, holds = subtree.FetchRef(c.branch), subtree.RealRef(c.branch)
	}
	held, _, err := c.try(ctx, "rev-parse", "--verify", "--quiet", holds+"^{commit}")
	if err != nil {
		return "", fail(ReasonCheckoutFailed, "the checkout in %s cannot be read: %v", c.Layout.GitDir, err)
	}
	if held != remoteTip {
		if err := c.room(c.Layout.GitDir, diskspace.Need{}, "the branch "+c.branch+" was not fetched", diskspace.NothingWritten); err != nil {
			return "", err
		}
	}
	refspec := "+" + headsPrefix + c.branch + ":" + into
	if _, err := c.git.RunTimeout(ctx, c.FetchTimeout, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head",
		"--", c.URL, refspec); err != nil {
		return "", fetched(fail(ReasonFetchFailed, "the branch %s cannot be fetched: %v", c.branch, err))
	}
	if c.projector != nil {
		if compare {
			shares, err := c.projector.Shares(ctx)
			if err != nil {
				return "", fail(ReasonCheckoutFailed, "the checkout in %s cannot be compared with the repository: %v", c.Layout.GitDir, err)
			}
			if !shares {
				return "", c.mismatch()
			}
		}
		projection, err := c.projector.Project(ctx)
		if err != nil {
			// What was fetched is kept: a kill for memory here is no fetch for nothing, as a full volume is.
			return "", afterFetch(projected(err, c.branch))
		}
		return projection.Snapshot, nil
	}
	out, err := c.git.Run(ctx, "rev-parse", "--verify", into+"^{commit}")
	if err != nil {
		return "", fail(ReasonFetchFailed, "the branch %s was fetched but cannot be read: %v", c.branch, err)
	}
	return strings.TrimSpace(string(out.Stdout)), nil
}

// fetched marks the failure of a fetch that a full volume refused, or whose Git the kernel killed for memory: what was asked
// of the repository is asked again.
func fetched(e *Error) *Error {
	e.Fetched = e.Reason == ReasonInsufficientSpace || git.KilledForMemory(e.Err)
	return e
}

// afterFetch marks the failure of what comes right after a fetch that finished when a full volume refused it, whose room the
// objects that were fetched hold. One whose Git was killed for memory keeps them for the next try, which fetches next to
// nothing; a first checkout, whose next try fetches them again, marks it itself.
func afterFetch(e *Error) *Error {
	e.Fetched = e.Reason == ReasonInsufficientSpace
	return e
}

// room refuses a step for which the volume of dir has too little room, with what the step writes beside the reserve.
// state says what the step left as it was, in a sentence that begins with a full stop.
func (c *checkout) room(dir string, writes diskspace.Need, what, state string) *Error {
	err := diskspace.Check(c.Free, dir, writes)
	if err == nil {
		return nil
	}
	return &Error{Reason: ReasonInsufficientSpace, Message: what + ": " + err.Error() + state + diskspace.Remedy, Err: err}
}

// roomForFiles is room for the files of the commit that the first checkout writes.
func (c *checkout) roomForFiles(ctx context.Context, tip string) *Error {
	// What was fetched for them is taken back by a first checkout, and is there for a resumed one, so only the files are spoken for.
	writes, uncounted := Writes(ctx, c.git, c.Layout, "", tip)
	c.warning = uncounted
	return c.room(c.Layout.WorkTree, writes, "the files of the branch "+c.branch+" were not written",
		". No file of the synced directory was written")
}

// checkReserved refuses a commit that has a file at the root with the name of the agent's
// state directory, however it is spelled, when the state directory is inside the work
// tree. A checkout would write it there, and a Git directory with a config of the
// repository's choosing is the one thing the Runner cannot neutralise (docs/adr/0013). With
// a sub path the state directory is beside the work tree and the paths of the commit
// cannot reach it.
func (c *checkout) checkReserved(ctx context.Context, tip string) *Error {
	return CheckReserved(ctx, c.git, c.Layout, c.branch, tip)
}

// CheckReserved is checkReserved for a commit that something other than the first checkout is
// about to bring in: the pull checks the commit it is going to fast-forward to the same way, so
// that no commit writes into the state directory later either.
func CheckReserved(ctx context.Context, runner *git.Runner, l layout.Layout, branch, tip string) *Error {
	if !l.GitDirInWorkTree {
		return nil
	}
	out, err := runner.Run(ctx, "ls-tree", "-z", "--name-only", tip)
	if err != nil {
		return fail(ReasonCheckoutFailed, "the files of the branch cannot be listed: %v", err)
	}
	for _, name := range splitZ(string(out.Stdout)) {
		if strings.EqualFold(name, config.StateDirName) {
			return fail(ReasonReservedPath,
				"the branch %s has a file named %s at its root, where Treebind keeps its own state when the whole claim is synced. "+
					"Use a subPath, or rename the file", branch, name)
		}
	}
	return nil
}

// try runs a command whose exit status 1 is an answer and not a failure, such as
// rev-parse --verify --quiet, and returns what it wrote and whether the answer was yes.
func (c *checkout) try(ctx context.Context, args ...string) (string, bool, error) {
	out, err := c.git.Run(ctx, args...)
	if err == nil {
		return strings.TrimSpace(string(out.Stdout)), true, nil
	}
	if gitErr, ok := errors.AsType[*git.Error](err); ok && gitErr.ExitCode == 1 {
		return "", false, nil
	}
	return "", false, err
}

// listing is what ls-remote printed.
type listing struct {
	// head is the commit of HEAD, and defaultBranch the branch it names.
	head, defaultBranch string
	// heads is the commit of each branch that was asked for.
	heads map[string]string
}

// parseListing reads the output of ls-remote --symref.
func parseListing(out string) listing {
	l := listing{heads: map[string]string{}}
	for line := range strings.Lines(out) {
		line = strings.TrimRight(line, "\r\n")
		value, name, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		switch {
		case name == refHead && strings.HasPrefix(value, symrefPrefix):
			// HEAD names a ref. Only a branch is a default branch to follow.
			if target := strings.TrimPrefix(value, symrefPrefix); strings.HasPrefix(target, headsPrefix) {
				l.defaultBranch = strings.TrimPrefix(target, headsPrefix)
			}
		case name == refHead:
			l.head = value
		case strings.HasPrefix(name, headsPrefix):
			l.heads[strings.TrimPrefix(name, headsPrefix)] = value
		}
	}
	return l
}
