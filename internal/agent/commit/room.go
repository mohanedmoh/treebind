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

// room refuses a commit that the volume has no room for (docs/adr/0051). A commit is of all its changes or of none: a part of them
// can hold the removal of a rename without the new file, and leave the repository with neither. The scans give the changes again,
// so the commit is made once there is room.
//
// A change counts by the size of its file in blocks and as one new file, and a deletion counts nothing. What Git has an object for,
// as the content of a file that was renamed or whose mode changed, is not written again, so it counts nothing: that is looked for
// only when the changes do not fit as they are, the largest first, and only for a file that is large enough to be worth it. The
// refusal is an *Error with the reason InsufficientSpace.
func (c *Committer) room(ctx context.Context, changes []scan.Change) error {
	room, ok := diskspace.RoomOf(c.o.Free, c.o.Layout.GitDir)
	if !ok {
		return nil
	}
	costs := make([]diskspace.Need, len(changes))
	order := make([]int, len(changes))
	var total diskspace.Need
	for i, change := range changes {
		costs[i], order[i] = c.cost(change), i
		total.Bytes, total.Files = total.Bytes+costs[i].Bytes, total.Files+costs[i].Files
	}
	// The files that count the most are looked at first, and the look stops as soon as what is left fits.
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(costs[b].Bytes, costs[a].Bytes) })
	for _, i := range order {
		if room.Fits(total) || costs[i].Bytes < diskspace.Blocks(knownAbove) {
			break
		}
		if c.known(ctx, changes[i]) {
			total.Bytes, total.Files = total.Bytes-costs[i].Bytes, total.Files-costs[i].Files
		}
	}
	if room.Fits(total) {
		return nil
	}
	shortfall := room.Shortfall(total)
	return &Error{Reason: ReasonInsufficientSpace, Err: shortfall,
		Message: "nothing was committed: " + shortfall.Error() + diskspace.NothingWritten + diskspace.Remedy}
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
//
// The answer is remembered for the file as the scan saw it, so that a commit that is refused at every scan does not read a large
// file at each.
func (c *Committer) known(ctx context.Context, change scan.Change) bool {
	if answer, asked := c.answers[change.Seen]; asked && change.Seen.Present {
		return answer
	}
	if info, err := os.Lstat(filepath.Join(c.o.Layout.WorkTree, filepath.FromSlash(change.Path))); err != nil || !info.Mode().IsRegular() {
		return false
	}
	out, err := c.git.Run(ctx, "hash-object", "--no-filters", "--", change.Path)
	if err != nil {
		return false
	}
	// cat-file -e says no with an exit status of 1, which is an error of the Runner like any other here.
	_, err = c.git.Run(ctx, "cat-file", "-e", strings.TrimSpace(string(out.Stdout)))
	if c.answers == nil {
		c.answers = map[scan.Seen]bool{}
	}
	c.answers[change.Seen] = err == nil
	return err == nil
}
