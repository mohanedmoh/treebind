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

// CheckCollisions refuses a commit that has names that differ only in case, for a volume that folds case: Git would write one
// of such files over the other, and the agent would take the result for an edit of the application and commit it
// (docs/adr/0079). It lists every file of the commit, and a commit whose files cannot be listed is not let through. It is for
// the first checkout and for a commit that a pull is about to bring in, and nil when there is no such pair.
func CheckCollisions(ctx context.Context, runner *git.Runner, commit string) *Error {
	out, err := runner.Run(ctx, "ls-tree", "-r", "-z", "--name-only", "--full-tree", commit)
	if err != nil {
		return fail(ReasonCheckoutFailed, "the files of the branch cannot be listed, to look for names that differ only in case, "+
			"which this volume cannot hold: %v", err)
	}
	pairs := paths.Collisions(splitZ(string(out.Stdout)), maxCollisions)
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

// checkCollisions is CheckCollisions for a commit of the first checkout, and nil on a volume that keeps case.
func (c *checkout) checkCollisions(ctx context.Context, commit string) *Error {
	if !c.FoldsCase {
		return nil
	}
	return CheckCollisions(ctx, c.git, commit)
}

// checkHeld is checkCollisions for a checkout that is there already, which a release before this check, or a volume that was
// moved, can have made. It holds one of each pair, so what a person does is another thing: nothing of it is removed here.
func (c *checkout) checkHeld(ctx context.Context) *Error {
	refused := c.checkCollisions(ctx, "HEAD")
	if refused == nil || refused.Reason != ReasonCaseCollision {
		return refused
	}
	refused.Message += fmt.Sprintf(". The checkout was made before and holds one file of each pair: after the change in the "+
		"repository, empty %s and the synced directory for Treebind to check out again. Commits that were not pushed are lost "+
		"with it", c.Layout.GitDir)
	return refused
}
