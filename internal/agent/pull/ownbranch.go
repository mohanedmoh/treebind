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

// ownWork says which of the changes are the agent's own, and whether any is. The changes are what the repository changed between the
// commit that the checkout and the followed branch share and the tip of the branch, and ours are what the checkout changed since.
func (p *Puller) ownWork(ctx context.Context, shared, tip string, ours, changes []touch) (own []bool, any bool, _ error) {
	const unlisted = "what the checkout pushed to the branch %s cannot be compared: %v"
	commits, err := p.pushedCommits(ctx)
	if err != nil || len(commits) == 0 {
		return nil, false, err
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
		merged, err := p.merged(ctx, from, commit, shared, tip, ours, changes)
		if err != nil {
			return nil, false, p.fail(ReasonPullFailed, unlisted, p.o.OwnBranch, err)
		}
		for _, i := range merged {
			own[i], any = true, true
		}
	}
	return own, any, nil
}

// merged are the numbers of the changes that a merge of the pushed commit brought, which was begun at from. The tip has the file as the
// commit has it, and every version that the followed branch had of it from there to the shared commit is one that the agent committed, in
// the same order. So it is after several merges in a row too. A version that is not among them is a person's, and so is one that comes
// back after a later one: the branch had the change then and lost it again, and who makes it once more is a person.
//
// A person can also set the versions that the application had, one after the other. So once the branch changed the file, a version is taken for the
// agent's only where the branch did not have it yet, and where the checkout has a newer one, which is what the rule is for.
//
// A merge brings what other commits did, and is not looked at: it differs from a branch that was begun before a file changed.
func (p *Puller) merged(ctx context.Context, from, commit, shared, tip string, ours, changes []touch) ([]int, error) {
	files := inOrder(changes)
	theirs := make([]bool, len(changes)) // a person's
	left := len(changes)
	if err := p.eachTouch(ctx, commit, tip, func(file touch, _ int) error {
		if n, ok := files.find(file.path); ok {
			theirs[n] = true
			left--
		}
		return nil
	}); err != nil || left == 0 {
		return nil, err
	}

	// had are the versions that are still to be found among the agent's, the newest first. The one of the tip is the commit's own.
	had := make([][]version, len(changes))
	if err := p.eachCommitted(ctx, from, shared, func(file touch) {
		if n, ok := files.find(file.path); ok && !theirs[n] {
			had[n] = append(had[n], file.after())
			if file.before() == changes[files.numbers[n]].after() {
				theirs[n] = true // the branch had it already, and lost it here
			}
		}
		if file.newMode != "" {
			// A file in the place of a directory of the path, or below the path, which is a directory then: the file had to go for it.
			files.around(file.path, func(n int) { theirs[n] = true })
		}
	}); err != nil {
		return nil, err
	}
	since := make([]bool, len(changes)) // the checkout changed it since the shared commit
	for _, change := range ours {
		if n, ok := files.find(change.path); ok {
			since[n] = true
		}
	}
	for n, i := range files.numbers {
		change := changes[i]
		// Where a merge put another version there, the shared commit does not have the newest of them.
		if len(had[n]) > 0 && (had[n][0] != change.before() || !since[n]) {
			theirs[n] = true
		}
		if theirs[n] {
			had[n] = nil
			continue
		}
		if len(had[n]) == 0 {
			had[n] = []version{change.before()}
		}
	}

	if err := p.eachCommitted(ctx, from, commit, func(file touch) {
		// What it was before one of them is what the one before that made of it.
		if n, ok := files.find(file.path); ok && len(had[n]) > 0 && had[n][0] == file.before() {
			had[n] = had[n][1:]
		}
	}); err != nil {
		return nil, err
	}
	var merged []int
	for n, i := range files.numbers {
		if len(had[n]) == 0 && !theirs[n] {
			merged = append(merged, i)
		}
	}
	return merged, nil
}

// version is a file as a commit has it, with an empty mode when it has none.
type version struct{ mode, id string }

func (t touch) before() version { return version{t.oldMode, t.oldID} }
func (t touch) after() version  { return version{t.newMode, t.newID} }

// eachCommitted gives each file that each commit after the one and up to the other changed, the newest commit first, and leaves out merges.
func (p *Puller) eachCommitted(ctx context.Context, after, upTo string, each func(file touch)) error {
	commits, err := p.git.Run(ctx, "rev-list", "--topo-order", "--no-merges", upTo, "^"+after, "--")
	if err != nil || len(commits.Stdout) == 0 {
		return err
	}
	return p.eachTouchOf(ctx, bytes.NewReader(commits.Stdout), func(file touch, _ int) error {
		each(file)
		return nil
	}, "--stdin", "--no-commit-id", "--root")
}

// ordered are the changes in the order of their paths, by their numbers.
type ordered struct {
	changes []touch
	numbers []int
}

func inOrder(changes []touch) ordered {
	o := ordered{changes: changes, numbers: make([]int, len(changes))}
	for i := range changes {
		o.numbers[i] = i
	}
	slices.SortFunc(o.numbers, func(a, b int) int { return strings.Compare(changes[a].path, changes[b].path) })
	return o
}

// find is the place of the path in that order, or the one where it would be.
func (o ordered) find(path string) (int, bool) {
	return slices.BinarySearchFunc(o.numbers, path, func(i int, path string) int { return strings.Compare(o.changes[i].path, path) })
}

// around gives the place of each of them that is a directory of the path, or that is below it.
func (o ordered) around(path string, each func(n int)) {
	for at := strings.LastIndexByte(path, '/'); at > 0; at = strings.LastIndexByte(path[:at], '/') {
		if n, ok := o.find(path[:at]); ok {
			each(n)
		}
	}
	below := path + "/"
	for n, _ := o.find(below); n < len(o.numbers) && strings.HasPrefix(o.changes[o.numbers[n]].path, below); n++ {
		each(n)
	}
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
	_, any, err := p.ownWork(ctx, head, tip, nil, changes)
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
