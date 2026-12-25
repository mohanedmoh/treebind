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

package pull

import (
	"bytes"
	"context"
	"slices"
	"strings"

	"github.com/treebind/treebind/internal/agent/pushed"
)

// A Treebind that makes pull requests pushes to a branch of its own, and a person merges that into the followed branch. What the merge
// brings back is the agent's own work, and is no change of the repository that could win over what the application did since
// (docs/adr/0107).

// pushedCommits are the commits that a person can have merged: the ones that the agent gave to its own branch last, as it kept them before
// the push, and the one that the tracking ref of the branch has, which is all that a checkout of an earlier release knows. One that the
// checkout does not hold any more is left out.
func (p *Puller) pushedCommits(ctx context.Context) ([]string, error) {
	const unread = "what the checkout pushed to the branch %s cannot be read: %v"
	kept, err := pushed.Read(p.o.Layout.StateDir, p.o.OwnBranch)
	if err != nil {
		return nil, p.fail(ReasonPullFailed, unread, p.o.OwnBranch, err)
	}
	var found []string
	for _, name := range []string{kept.Last, kept.Before, remotePrefix + p.o.OwnBranch} {
		if name == "" {
			continue
		}
		commit, err := p.try(ctx, "rev-parse", "--verify", "--quiet", name+"^{commit}")
		if err != nil {
			return nil, p.fail(ReasonPullFailed, unread, p.o.OwnBranch, err)
		}
		if commit != "" && !slices.Contains(found, commit) {
			found = append(found, commit)
		}
	}
	return found, nil
}

// ownWork says which of the changes are the agent's own, and whether any is. The changes are what the repository changed since the commit
// that the checkout and the followed branch share.
//
// A change is the agent's own when one of the commits that it pushed makes it: of the same file, from the same content and mode to the same.
// One that a person changed as well is theirs. And it is not when the followed branch has touched the file since the pushed commit was
// begun: it has had the change then and lost it again, and who makes it once more is a person.
func (p *Puller) ownWork(ctx context.Context, shared string, changes []touch) (own []bool, any bool, _ error) {
	const unlisted = "what the checkout pushed to the branch %s cannot be compared: %v"
	commits, err := p.pushedCommits(ctx)
	if err != nil || len(commits) == 0 {
		return nil, false, err
	}
	at := make(map[string]int, len(changes))
	for i, change := range changes {
		at[change.path] = i
	}
	own = make([]bool, len(changes))
	for _, commit := range commits {
		from, err := p.try(ctx, "merge-base", commit, shared)
		if err != nil {
			return nil, false, p.fail(ReasonPullFailed, unlisted, p.o.OwnBranch, err)
		}
		if from == "" || from == commit {
			continue
		}
		var same []int
		if err := p.eachTouch(ctx, from, commit, func(change touch, _ int) error {
			if i, ok := at[change.path]; ok && !own[i] && changes[i] == change {
				same = append(same, i)
			}
			return nil
		}); err != nil {
			return nil, false, p.fail(ReasonPullFailed, unlisted, p.o.OwnBranch, err)
		}
		if same, err = p.untouched(ctx, from, shared, changes, same); err != nil {
			return nil, false, p.fail(ReasonPullFailed, unlisted, p.o.OwnBranch, err)
		}
		for _, i := range same {
			own[i], any = true, true
		}
	}
	return own, any, nil
}

// untouched are the changes, of those that the numbers name, whose files no commit of the followed branch touched between the two. A file
// in the place of a directory of the path, and one below the path, which is a directory then, touch it as well: the file had to go for
// them. A merge brings what other commits did, and is not looked at: it differs from a branch that was begun before a file changed.
func (p *Puller) untouched(ctx context.Context, from, to string, changes []touch, numbers []int) ([]int, error) {
	if from == to || len(numbers) == 0 {
		return numbers, nil
	}
	commits, err := p.git.Run(ctx, "rev-list", "--no-merges", to, "^"+from, "--")
	if err != nil || len(commits.Stdout) == 0 {
		return numbers, err
	}
	slices.SortFunc(numbers, func(a, b int) int { return strings.Compare(changes[a].path, changes[b].path) })
	touched := make([]bool, len(numbers))
	find := func(path string) (int, bool) {
		return slices.BinarySearchFunc(numbers, path, func(i int, path string) int { return strings.Compare(changes[i].path, path) })
	}
	err = p.git.EachOf(ctx, bytes.NewReader(commits.Stdout), func(path string) error {
		for at := path; at != ""; at = at[:max(strings.LastIndexByte(at, '/'), 0)] {
			if n, ok := find(at); ok {
				touched[n] = true
			}
		}
		below := path + "/"
		for n, _ := find(below); n < len(numbers) && strings.HasPrefix(changes[numbers[n]].path, below); n++ {
			touched[n] = true
		}
		return nil
	}, "diff-tree", "--stdin", "--no-commit-id", "--root", "-r", "--no-renames", "--name-only", "-z")
	if err != nil {
		return nil, err
	}
	n := -1
	return slices.DeleteFunc(numbers, func(int) bool { n++; return touched[n] }), nil
}

// sincePushed takes the agent's own work out of what the repository changed, and compares the files of it from what was pushed: a file has
// a change of the checkout's when the checkout has it otherwise, and none when it has it so. It uses the two lists for its answers.
func sincePushed(ours, theirs []touch, own []bool) (since, rest []touch) {
	at := make(map[string]int)
	for i, change := range theirs {
		if own[i] {
			at[change.path] = i
		}
	}
	since, rest = ours[:0], theirs[:0]
	for _, change := range ours {
		if i, ok := at[change.path]; ok {
			delete(at, change.path)
			if theirs[i].newMode == change.newMode && theirs[i].newID == change.newID {
				continue
			}
		}
		since = append(since, change)
	}
	for i, change := range theirs {
		if !own[i] {
			rest = append(rest, change)
		} else if _, ok := at[change.path]; ok {
			// The checkout has it as it was before the push. Git lists no change of it since the shared commit.
			since = append(since, touch{path: change.path, oldMode: change.newMode, oldID: change.newID, newMode: change.oldMode, newID: change.oldID})
		}
	}
	return since, rest
}

// bringsOwnBack says whether an update of a checkout that has no commit of its own brings work of the agent that the checkout does not
// have. The application took it back, and the followed branch moved before that was pushed, so that no commit says it any more.
func (p *Puller) bringsOwnBack(ctx context.Context, head, tip string) (bool, error) {
	if p.o.OwnBranch == "" || p.o.Policy == "" {
		return false, nil
	}
	changes, err := p.rawDiff(ctx, head, tip)
	if err != nil {
		return false, p.fail(ReasonPullFailed, "what the repository changed cannot be listed: %v", err)
	}
	_, any, err := p.ownWork(ctx, head, changes)
	return any, err
}

// forgetPushedBefore forgets what the own branch was at before the last push, once a pull has looked at the followed branch after it: a
// merge that crossed the push is in what the pull saw, and one that comes later is of the last push. The last push has to be one whose
// answer the agent knows, which the tracking ref of the branch says. Kept for longer, the commit would make the agent's own of a change that a person
// makes later. What cannot be written now is written by the next pull.
func (p *Puller) forgetPushedBefore(ctx context.Context) {
	if p.o.OwnBranch == "" {
		return
	}
	kept, err := pushed.Read(p.o.Layout.StateDir, p.o.OwnBranch)
	if err != nil || kept.Before == "" {
		return
	}
	at, err := p.try(ctx, "rev-parse", "--verify", "--quiet", remotePrefix+p.o.OwnBranch+"^{commit}")
	if err != nil || at != kept.Last || p.o.Fence != nil && p.o.Fence(ctx) != nil {
		return
	}
	_ = pushed.Write(p.o.Layout.StateDir, p.o.OwnBranch, pushed.Commits{Last: kept.Last})
}
