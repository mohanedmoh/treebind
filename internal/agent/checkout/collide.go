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
	"fmt"
	"strings"

	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/paths"
)

// maxCollisions is how many pairs of names a refusal names.
const maxCollisions = 3

// UnmeasuredCaseHint ends a refusal for a volume that is only taken to fold case, because it could not be measured.
const UnmeasuredCaseHint = ". The agent could not tell whether this volume folds case: if it does not, restart the sync pod, " +
	"which measures it again"

// StartAgainHint ends a refusal for files that are in the synced directory already, which a change in the repository does not
// take away: what a person does, and what is lost by it. gitDir is the Git directory of the checkout.
func StartAgainHint(gitDir string) string {
	return fmt.Sprintf(". Files of the branch are in the synced directory already, so the change in the repository is not enough: "+
		"after it, empty %s and the synced directory for Treebind to check out again. That removes every file there, also those "+
		"that Treebind does not commit, and the commits that were not pushed, so copy out first what you need", gitDir)
}

// CheckCollisions refuses a commit that has names that differ only in case, for a volume that folds case: Git would write one
// of such files over the other, and the agent would take the result for an edit of the application and commit it
// (docs/adr/0079). It lists every file of the commit, and a commit whose files cannot be listed is not let through. It is for
// the first checkout and for a commit that a pull is about to bring in, and nil when there is no such pair.
func CheckCollisions(ctx context.Context, runner *git.Runner, commit string) *Error {
	// The names are read as they come: a tree can have more of them than the Runner holds of an output.
	pairs, err := paths.Collisions(func(each func(string) error) error {
		return runner.Each(ctx, each, "ls-tree", "-r", "-z", "--name-only", "--full-tree", commit)
	}, maxCollisions)
	if err != nil {
		return fail(ReasonCheckoutFailed, "the files of the branch cannot be listed, to look for names that differ only in case, "+
			"which this volume cannot hold: %v", err)
	}
	if len(pairs) == 0 {
		return nil
	}
	named := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		named = append(named, fmt.Sprintf("%q and %q", pair[0], pair[1]))
	}
	return fail(ReasonCaseCollision, "the volume does not tell apart names that differ only in case, and the branch has %s. "+
		"One would be written over the other, so Treebind does not write them. Rename or remove one of each pair in the repository",
		strings.Join(named, ", "))
}

// checkCollisions is CheckCollisions for a commit that the checkout is about to write, and nil on a volume that keeps case.
func (c *checkout) checkCollisions(ctx context.Context, commit string) *Error {
	if !c.FoldsCase {
		return nil
	}
	refused := CheckCollisions(ctx, c.git, commit)
	if refused != nil && refused.Reason == ReasonCaseCollision && c.CaseUnknown {
		refused.Message += UnmeasuredCaseHint
	}
	return refused
}

// checkHeld is checkCollisions for a commit whose files are in the synced directory already: a checkout that a release before
// this check made, or that was not finished, or a volume that was moved. Nothing of it is removed here.
func (c *checkout) checkHeld(ctx context.Context, commit string) *Error {
	refused := c.checkCollisions(ctx, commit)
	if refused != nil && refused.Reason == ReasonCaseCollision && !c.CaseUnknown {
		refused.Message += StartAgainHint(c.Layout.GitDir)
	}
	return refused
}
