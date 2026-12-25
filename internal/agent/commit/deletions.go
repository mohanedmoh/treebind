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

package commit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/treebind/treebind/internal/agent/paths"
	"github.com/treebind/treebind/internal/agent/pull"
	"github.com/treebind/treebind/internal/agent/scan"
)

const (
	// maxNamed is how many of the files a refusal names.
	maxNamed = 3
	// gitlink begins the entry of a submodule in a tree, which is no file that is synced.
	gitlink = "160000 "
)

// errEnough ends the list of the files of the branch where the rest of it changes nothing.
var errEnough = errors.New("enough files")

// checkDeletions refuses the changes when they empty the directory (docs/adr/0108): when they would leave the branch with less than a
// tenth of its files that are synced, or with less than half of them and more than MaxDeletions fewer than it has. It only reads.
//
// It is about all the changes that have settled, and not about the ones that one commit has a place for. What counts is how many
// files are left: a directory that was renamed, or files that were written again under other names, are as many as before. A new
// file that is left out of the commit takes the place of none, and a removal that has not settled yet is one all the same, because a
// directory that is being emptied is seen in steps.
func (c *Committer) checkDeletions(ctx context.Context, changes, waiting []scan.Change, leftOut map[string]bool) error {
	var gone []string
	removed, added := 0, 0
	for _, change := range changes {
		switch {
		case change.Kind == scan.Deleted:
			if removed++; len(gone) < maxNamed {
				gone = append(gone, change.Path)
			}
		case change.Kind == scan.Added && !leftOut[change.Path]:
			added++
		}
	}
	if removed == 0 {
		return nil
	}
	for _, change := range waiting {
		if change.Kind == scan.Deleted {
			removed++
		}
	}
	fewer := removed - added
	if fewer <= 0 {
		return nil
	}
	// From so many files on what is left is enough: a tenth of them, or half. What is left of a change that is divided into several
	// commits is not held for the half: the whole was looked at before the first of them, which had the new files.
	enough := (10*fewer + 8) / 9
	if fewer > c.o.MaxDeletions && !slices.ContainsFunc(changes, c.waited) {
		enough = 2 * fewer
	}
	had := 0
	err := c.git.Each(ctx, func(entry string) error {
		meta, path, _ := strings.Cut(entry, "\t")
		if strings.HasPrefix(meta, gitlink) || c.o.Filter.Reason(path) != paths.Synced {
			return nil
		}
		if c.counted != nil {
			c.counted(path)
		}
		if had++; had == enough {
			return errEnough
		}
		return nil
	}, "ls-tree", "-r", "-z", "HEAD")
	if errors.Is(err, errEnough) {
		return nil
	}
	if err != nil {
		return c.fail(err, "nothing was committed, because the files of the branch cannot be counted: %v", err)
	}
	named, left := strings.Join(gone, ", "), had-fewer
	switch {
	case left <= 0:
		return tooMany("the synced directory is empty: a commit would remove all %d file(s) from the branch, for example %s. Nothing was "+
			"committed. If this is meant, remove them in the repository too, and the next pull goes on. If it is not, put the files back",
			had, named)
	case 10*left < had:
		return tooMany("the synced directory went from %d files to %d, less than a tenth: a commit would remove the others from the branch, "+
			"for example %s. Nothing was committed. If this is meant, remove them in the repository too, and the next pull goes on. If it is "+
			"not, put the files back", had, left, named)
	}
	return tooMany("the synced directory went from %d files to %d, less than half, and that is more than the %d files that Treebind "+
		"removes at once, for example %s. Nothing was committed. If this is meant, set spec.sync.maxDeletions to %d or more, or remove the "+
		"files in the repository too. If it is not, put the files back", had, left, c.o.MaxDeletions, named, fewer)
}

func tooMany(format string, args ...any) *Error {
	return &Error{Reason: pull.ReasonTooManyDeletions, Message: fmt.Sprintf(format, args...)}
}
