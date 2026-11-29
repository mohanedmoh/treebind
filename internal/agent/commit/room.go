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
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
	"github.com/mohanedmoh/treebind/internal/agent/scan"
)

// knownAbove is the size from which a file is looked for among the objects of Git. A smaller one is counted by its size: the
// reserve is more than it, and a Git command for each of thousands of small files would cost more than it saves.
const knownAbove = 64 << 10

// fit keeps the changes that the volume has the room for, and says how many it leaves for a later commit (docs/adr/0051). The scans
// give the files again until they are committed, so a file that does not fit now is committed by a later commit, and does not hold
// back the others.
//
// A change counts by the size of its file in blocks and as one new file, and a deletion counts nothing. What Git has an object for,
// as the content of a file that was renamed or whose mode changed, is not written again, so it counts nothing: that is looked for
// only when the changes do not fit as they are, the largest first, and only for a file that is large enough to be worth it. The
// changes that are kept are the cheapest, so that the most files go into the commit. It is an *Error with the reason
// InsufficientSpace when there is room for no change that can be committed, or less than the reserve.
func (c *Committer) fit(ctx context.Context, changes []scan.Change) (kept []scan.Change, left int, err error) {
	room, ok := diskspace.RoomOf(c.o.Free, c.o.Layout.GitDir)
	if !ok {
		return changes, 0, nil
	}
	costs := make([]diskspace.Need, len(changes))
	var total diskspace.Need
	for i, change := range changes {
		costs[i] = c.cost(change)
		total.Bytes, total.Files = total.Bytes+costs[i].Bytes, total.Files+costs[i].Files
	}
	if room.Fits(total) {
		return changes, 0, nil
	}

	// The files that count the most are looked at first, and the look stops as soon as what is left fits.
	order := make([]int, len(changes))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(costs[b].Bytes, costs[a].Bytes) })
	for _, i := range order {
		if room.Fits(total) || costs[i].Bytes < diskspace.Blocks(knownAbove) {
			break
		}
		if c.known(ctx, changes[i].Path) {
			total.Bytes, total.Files = total.Bytes-costs[i].Bytes, total.Files-costs[i].Files
			costs[i] = diskspace.Need{}
		}
	}
	if room.Fits(total) {
		return changes, 0, nil
	}

	// The cheapest first, as long as they fit.
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(costs[a].Bytes, costs[b].Bytes) })
	var used diskspace.Need
	keep := make([]bool, len(changes))
	for _, i := range order {
		next := diskspace.Need{Bytes: used.Bytes + costs[i].Bytes, Files: used.Files + costs[i].Files}
		if room.Fits(next) {
			used, keep[i] = next, true
		}
	}
	for i, change := range changes {
		if keep[i] {
			kept = append(kept, change)
		}
	}
	if list, _, err := c.pathsOf(kept); err != nil || len(list) == 0 {
		// There is room for nothing that a commit is made of: a volume below its reserve, or files that were added and are gone.
		shortfall := room.Shortfall(total)
		return nil, 0, &Error{Reason: ReasonInsufficientSpace, Err: shortfall,
			Message: "nothing was committed: " + shortfall.Error() + diskspace.NothingWritten + diskspace.Remedy}
	}
	return kept, len(changes) - len(kept), nil
}

// cost is what the commit of a change writes at most: its file in blocks, which compression does not make more but for a file that
// does not compress, which the reserve is for, and one more file. A file that is gone, a directory and a deletion write nothing.
func (c *Committer) cost(change scan.Change) diskspace.Need {
	info, err := os.Lstat(filepath.Join(c.o.Layout.WorkTree, filepath.FromSlash(change.Path)))
	if err != nil || info.IsDir() {
		return diskspace.Need{}
	}
	return diskspace.Need{Bytes: diskspace.Blocks(info.Size()), Files: 1}
}

// known says whether Git has an object for the content of the file as it is, which a commit does not write again. It asks for the id
// of the content with no filter, which is what is staged unless a setting converts it: then the id is not the one that is staged,
// the file is not known, and it is counted by its size, which is the safe side. A file that cannot be read, and one that is not a
// regular file, is not known either.
func (c *Committer) known(ctx context.Context, path string) bool {
	if info, err := os.Lstat(filepath.Join(c.o.Layout.WorkTree, filepath.FromSlash(path))); err != nil || !info.Mode().IsRegular() {
		return false
	}
	out, err := c.git.Run(ctx, "hash-object", "--no-filters", "--", path)
	if err != nil {
		return false
	}
	// cat-file -e says no with an exit status of 1, which is an error of the Runner like any other here.
	_, err = c.git.Run(ctx, "cat-file", "-e", strings.TrimSpace(string(out.Stdout)))
	return err == nil
}

// leftNote says how many changes were left for a later commit, for the end of the message of the commit.
func leftNote(left int) string {
	if left == 1 {
		return "1 file was left for a later commit, because the volume has no room for it yet"
	}
	return fmt.Sprintf("%d files were left for a later commit, because the volume has no room for them yet", left)
}
