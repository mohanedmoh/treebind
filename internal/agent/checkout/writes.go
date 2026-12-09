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
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/layout"
)

// Writes is what bringing the files of the work tree to the commit to writes, at most: the most room that the files need at any
// moment, and the files that are new, less the ones that are removed. from is the commit that the files are of, or empty for all the
// files of to. Git first removes the files that an update removes, and then writes the others one after the other, in the order of
// their paths, each in place of the one it replaces. So a removal gives its room to all of them, and a file that shrinks only to
// the ones after it: a rename needs no room, while a file that grows before one that shrinks needs what it grows by.
//
// It counts on the side of too little (docs/adr/0051): a file by its size, which it takes at least on a file system that does not
// compress, and a file that is removed by the blocks that it takes, at least the whole blocks of its size, but for one that has
// another name, which keeps them. A step that it lets through and that does not fit is refused by the volume, which the step says,
// and a step that it refused would never be tried. It only reads. A listing that fails, as one too large for the Runner does,
// counts as nothing, and the reserve is then all that the step asks for: what could not be counted is the second value, in words
// for the step to say, and is empty when all was.
func Writes(ctx context.Context, runner *git.Runner, l layout.Layout, from, to string) (diskspace.Need, string) {
	var freed, files int64
	var paths []string
	lstat, done := l.LstatWorkTree()
	defer done()
	if from != "" {
		out, err := runner.Run(ctx, "diff-tree", "-r", "-z", "--no-renames", "--name-status", from, to)
		if err != nil {
			return diskspace.Need{}, uncounted(err)
		}
		fields := splitZ(string(out.Stdout))
		for i := 0; i+1 < len(fields); i += 2 {
			status, name := fields[i], fields[i+1]
			if status != "D" {
				paths = append(paths, name)
				continue
			}
			if bytes, inode, there := given(lstat, name); there {
				freed, files = freed+bytes, files-inode
			}
		}
		if len(paths) == 0 {
			return diskspace.Need{}, ""
		}
	}
	entries, err := listTree(ctx, runner, to, paths)
	if err != nil {
		return diskspace.Need{}, uncounted(err)
	}
	slices.SortFunc(entries, func(a, b treeEntry) int { return strings.Compare(a.path, b.path) })
	now, most := -freed, int64(0)
	for _, entry := range entries {
		grows := entry.size
		if entry.mode == modeLink {
			// A link that is short is kept in its inode, and a longer one is counted as nothing too, which is the side of too little.
			grows = 0
		}
		bytes, inode, there := given(lstat, entry.path)
		if !there {
			inode = 0
		}
		now, files = now+grows-bytes, files+1-inode
		most = max(most, now)
	}
	return diskspace.Need{Bytes: most, Files: max(files, 0)}, ""
}

// uncounted says that the room of the files was not counted, for the message of the step.
func uncounted(err error) string {
	return "the room of the files could not be counted, and only the reserve was asked for: " + err.Error()
}

// treeEntry is a file of a tree, with its size.
type treeEntry struct {
	mode, path string
	size       int64
}

// listTree lists the files of the tree with their sizes: all of them, or the ones at the paths, which are asked for in batches so
// that a command line stays well under what a system lets it hold. A submodule has no size, and nothing is written for it.
func listTree(ctx context.Context, runner *git.Runner, tree string, paths []string) ([]treeEntry, error) {
	var entries []treeEntry
	for _, batch := range batches(paths) {
		args := append([]string{"ls-tree", "-r", "-z", "-l", "--full-tree", tree}, batch...)
		out, err := runner.Run(ctx, args...)
		if err != nil {
			return nil, err
		}
		for _, line := range splitZ(string(out.Stdout)) {
			// <mode> <type> <id> <size>, a tab and the path.
			about, name, found := strings.Cut(line, "\t")
			fields := strings.Fields(about)
			if !found || len(fields) != 4 {
				continue
			}
			if size, err := strconv.ParseInt(fields[3], 10, 64); err == nil {
				entries = append(entries, treeEntry{mode: fields[0], path: name, size: size})
			}
		}
	}
	return entries, nil
}

// maxBatch is the most bytes of paths that one command is given.
const maxBatch = 64 << 10

// batches splits the paths for commands that each name a part of them after "--", and is one batch with no path for none.
func batches(paths []string) [][]string {
	if len(paths) == 0 {
		return [][]string{nil}
	}
	var all [][]string
	batch, size := []string{"--"}, 0
	for _, name := range paths {
		if size+len(name)+11 > maxBatch && len(batch) > 1 {
			all, batch, size = append(all, batch), []string{"--"}, 0
		}
		// Literal, so that a path that begins with a colon is not read as the magic of a pathspec.
		batch, size = append(batch, ":(literal)"+name), size+len(name)+11
	}
	return append(all, batch)
}

// modeLink is the mode of a symbolic link in a tree.
const modeLink = "120000"

// given is the room and the inode that what the work tree has at the path gives back when Git removes it, and false when it has
// nothing there that is not a directory: a directory that a file replaces is removed with the files below it, which the update
// removes too. A file that has another name gives nothing back.
func given(lstat func(name string) (fs.FileInfo, error), name string) (bytes, inode int64, there bool) {
	// A path that cannot be looked at, as one behind a link out of the directory, has nothing there that gives anything back.
	info, err := lstat(name)
	if err != nil || info.IsDir() {
		return 0, 0, false
	}
	if bytes, sole := diskspace.Freed(info); sole {
		return bytes, 1, true
	}
	return 0, 0, true
}
