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
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/layout"
)

// Writes is what bringing the files of the work tree to the commit to writes, at most: the bytes and the files that it adds, less
// the ones that it removes. from is the commit that the files are of, or empty for all the files of to. Git removes the files that an
// update removes or replaces before it writes the new ones, so a file that is renamed, replaced by one of its size or smaller, or
// whose mode changed needs no room, and a directory that is renamed no files either.
//
// It counts on the side of too little (docs/adr/0051): a file by its size, which it takes at least on a file system that does not
// compress, and a file that is removed by the blocks that it takes, at least the whole blocks of its size. A step that it lets through and that does not fit
// is refused by the volume, which the step says, and a step that it refused would never be tried. It only reads. A listing that
// fails, as one of a tree too large for the Runner does, counts as nothing, and the reserve is then all that the step asks for: the
// step itself says what is wrong with a commit that cannot be read.
func Writes(ctx context.Context, runner *git.Runner, l layout.Layout, from, to string) diskspace.Need {
	var added map[string]bool
	var bytes, files int64
	if from != "" {
		out, err := runner.Run(ctx, "diff-tree", "-r", "-z", "--no-renames", "--name-status", from, to)
		if err != nil {
			return diskspace.Need{}
		}
		added = map[string]bool{}
		fields := splitZ(string(out.Stdout))
		for i := 0; i+1 < len(fields); i += 2 {
			status, name := fields[i], fields[i+1]
			if status != "D" {
				added[name] = true
				continue
			}
			if taken, there := onDisk(l, name); there {
				bytes, files = bytes-taken, files-1
			}
		}
		if len(added) == 0 {
			return diskspace.Need{}
		}
	}
	out, err := runner.Run(ctx, "ls-tree", "-r", "-z", "-l", "--full-tree", to)
	if err != nil {
		return diskspace.Need{}
	}
	for _, entry := range splitZ(string(out.Stdout)) {
		// <mode> <type> <id> <size>, a tab and the path.
		about, name, found := strings.Cut(entry, "\t")
		fields := strings.Fields(about)
		if !found || len(fields) != 4 || (added != nil && !added[name]) {
			continue
		}
		size, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil {
			// A submodule has no size, and nothing is written for it.
			continue
		}
		// A link that is short is kept in its inode, and a longer one is counted as nothing too, which is the side of too little.
		if fields[0] != modeLink {
			bytes += size
		}
		if taken, there := onDisk(l, name); there {
			bytes -= taken
		} else {
			files++
		}
	}
	return diskspace.Need{Bytes: max(bytes, 0), Files: max(files, 0)}
}

// modeLink is the mode of a symbolic link in a tree.
const modeLink = "120000"

// onDisk is the room that what the work tree has at the path gives back when it is removed, and false when it has nothing there
// that is not a directory: a directory that a file replaces is removed with the files below it, which the update removes too.
func onDisk(l layout.Layout, name string) (int64, bool) {
	info, err := os.Lstat(filepath.Join(l.WorkTree, filepath.FromSlash(name)))
	if err != nil || info.IsDir() {
		return 0, false
	}
	return diskspace.Taken(info), true
}
