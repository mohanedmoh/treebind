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
	"slices"
	"strings"

	"github.com/mohanedmoh/treebind/internal/agent/git"
)

// SameChange says whether the commit head carries the same change over the branch that the checkout follows as the commit closedHead
// carried over the branch as it was then: the same files added, changed and removed, with the same content (docs/adr/0082).
//
// A pull request is of a change and not of a commit. When the followed branch moves, a resolution that follows the repository makes the
// commits of the volume again on its new tip, or one that follows the volume merges the tip in, and the head has another name while the
// change is what it was: a pull request that a person closed with no merge is still closed for it, and the agent does not put the
// change that was refused before the reviewers again at every move of the branch.
//
// The change of closedHead is its difference from the commit that it has in common with the last known tip of the followed branch, and
// the change of head is its difference from that tip. The files of the two are listed with the mode and the object that each has, so
// that a path that holds the same content is the same whatever the commits that made it. It is false, and no error, when the checkout has
// no such tip or lacks a commit: it cannot be told that the change is the same, and then it is taken for another, which opens a pull
// request that a person can close again. An error is a comparison that failed, which says nothing of the change.
func (p *Pusher) SameChange(ctx context.Context, closedHead, head string) (bool, error) {
	if !git.IsObjectName(closedHead) || !git.IsObjectName(head) {
		return false, nil
	}
	known, has, err := p.try(ctx, "rev-parse", "--verify", "--quiet", remotePrefix+p.o.Branch+"^{commit}")
	if err != nil {
		return false, p.fail(err, "the last known tip of the branch %s cannot be read: %v", p.o.Branch, err)
	}
	if !has {
		return false, nil
	}
	for _, commit := range []string{closedHead, head} {
		_, local, err := p.try(ctx, "rev-parse", "--verify", "--quiet", commit+"^{commit}")
		if err != nil {
			return false, p.fail(err, "the commit %s cannot be read: %v", commit, err)
		}
		if !local {
			return false, nil
		}
	}
	base, shared, err := p.try(ctx, "merge-base", closedHead, known)
	if err != nil {
		return false, p.fail(err, "the commit that %s has in common with the branch %s cannot be found: %v", closedHead, p.o.Branch, err)
	}
	if !shared {
		return false, nil
	}
	was, err := p.changes(ctx, base, closedHead)
	if err != nil {
		return false, err
	}
	now, err := p.changes(ctx, known, head)
	if err != nil {
		return false, err
	}
	return slices.Equal(was, now), nil
}

// changes lists what differs between two commits, one entry for each path, as its status, the mode and the object that it has in the
// second, and its name, in order. A rename is a removal and an addition, so that the same listing is made from commits that Git
// would pair differently.
func (p *Pusher) changes(ctx context.Context, from, to string) ([]string, error) {
	out, err := p.git.Run(ctx, "diff-tree", "-r", "--no-renames", "--no-commit-id", "--ignore-submodules=none", "--raw", "-z", from, to, "--")
	if err != nil {
		return nil, p.fail(err, "the files that differ between %s and %s cannot be listed: %v", from, to, err)
	}
	fields := strings.Split(strings.TrimRight(string(out.Stdout), "\x00"), "\x00")
	var listed []string
	for i := 0; i+1 < len(fields); i += 2 {
		// :<mode before> <mode after> <object before> <object after> <status>
		columns := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(columns) != 5 {
			return nil, &Error{Reason: ReasonPushFailed, Message: fmt.Sprintf("Git listed the files that differ between %s and %s in a form that the agent does not read", from, to)}
		}
		listed = append(listed, columns[4]+" "+columns[1]+" "+columns[3]+" "+fields[i+1])
	}
	slices.Sort(listed)
	return listed, nil
}
