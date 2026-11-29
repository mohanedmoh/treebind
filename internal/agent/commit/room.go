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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
	"github.com/mohanedmoh/treebind/internal/agent/scan"
)

// batch is the most bytes of paths or ids that one Git command is given, well under what a system lets a command line hold.
const batch = 64 << 10

// room refuses a commit that the volume has no room for (docs/adr/0051). A commit is of all its changes or of none: a part of them
// can hold the removal of a rename without the new file, and leave the repository with neither. The scans give the changes again,
// so the commit is made once there is room. The refusal is an *Error with the reason InsufficientSpace.
//
// It counts on the side of too little: a commit that it lets through and that does not fit is refused by the volume, which the
// commit says, and one that it refused would never be tried. So the bytes of a commit are not asked for, beside the reserve: Git
// compresses what it keeps, by as much as it finds only when it reads the file, and a file that compresses well would be refused
// on a volume that holds it. Its files are, since Git keeps each content as a file of its own until the repack: one for each
// regular file whose content Git does not have. That is looked up only when the changes do not fit as they are, so that a commit
// on a volume with room asks Git nothing more, and then for every file, in a few commands: the content of a file that was renamed,
// copied, or whose mode changed is not written again, however small.
func (c *Committer) room(ctx context.Context, changes []scan.Change) error {
	room, ok := diskspace.RoomOf(c.o.Free, c.o.Layout.GitDir)
	if !ok {
		return nil
	}
	var files []scan.Change
	for _, change := range changes {
		// A deletion, a directory and a link are counted as nothing: a link is a short content, which a file is kept for all the same,
		// and the reserve is for it.
		if info, err := os.Lstat(filepath.Join(c.o.Layout.WorkTree, filepath.FromSlash(change.Path))); err == nil && info.Mode().IsRegular() {
			files = append(files, change)
		}
	}
	need := diskspace.Need{Files: int64(len(files))}
	if !room.Fits(need) && room.Fits(diskspace.Need{}) {
		need.Files = c.unknown(ctx, files)
	}
	if room.Fits(need) {
		return nil
	}
	shortfall := room.Shortfall(need)
	return &Error{Reason: ReasonInsufficientSpace, Err: shortfall,
		Message: "nothing was committed: " + shortfall.Error() + diskspace.NothingWritten + diskspace.Remedy}
}

// unknown is how many contents of the files Git does not have an object for: one file each for a commit to write, and one for two
// files with the same content. The id of a content is the one that it is staged with, by the attributes of its path. It is
// remembered for the file as the scan saw it, so that a commit that is refused at every scan does not read the same large file at
// each, and only whether Git has it is asked again, which reads no file: what a commit that the volume cut off wrote is had.
//
// A file whose id cannot be had, because it is gone or cannot be read, counts as nothing, and so does every file of a look that
// fails: the commit says what is wrong with it.
func (c *Committer) unknown(ctx context.Context, files []scan.Change) int64 {
	remembered := make(map[scan.Seen]string, len(files))
	missing := map[string]bool{}
	var ask []scan.Change
	for _, file := range files {
		if id, asked := c.ids[file.Seen]; asked && file.Seen.Present {
			remembered[file.Seen], missing[id] = id, true
		} else {
			ask = append(ask, file)
		}
	}
	for _, group := range batches(ask, func(f scan.Change) string { return f.Path }) {
		args := []string{"hash-object", "--"}
		for _, file := range group {
			args = append(args, file.Path)
		}
		out, err := c.git.Run(ctx, args...)
		ids := strings.Fields(string(out.Stdout))
		if err != nil || len(ids) != len(group) {
			continue
		}
		for i, file := range group {
			if missing[ids[i]] = true; file.Seen.Present {
				remembered[file.Seen] = ids[i]
			}
		}
	}
	// Only the files that are asked about now are remembered, so that what is remembered does not grow with every file that ever was.
	c.ids = remembered
	for _, group := range batches(slices.Sorted(maps.Keys(missing)), func(id string) string { return id }) {
		// rev-list names each of the objects that Git has, and leaves out the others.
		out, err := c.git.Run(ctx, append([]string{"rev-list", "--objects", "--no-walk", "--ignore-missing"}, group...)...)
		if err != nil {
			for _, id := range group {
				delete(missing, id)
			}
			continue
		}
		for line := range strings.Lines(string(out.Stdout)) {
			if id, _, _ := strings.Cut(strings.TrimSpace(line), " "); id != "" {
				delete(missing, id)
			}
		}
	}
	return int64(len(missing))
}

// batches splits the items so that the words that name them in one command stay under batch bytes.
func batches[T any](items []T, word func(T) string) [][]T {
	var groups [][]T
	start, size := 0, 0
	for i, item := range items {
		if n := len(word(item)) + 1; i > start && size+n > batch {
			groups, start, size = append(groups, items[start:i]), i, 0
		}
		size += len(word(item)) + 1
	}
	if start < len(items) {
		groups = append(groups, items[start:])
	}
	return groups
}
