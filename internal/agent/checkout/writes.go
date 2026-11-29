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

// Writes is what bringing the files of the work tree to the commit to writes: what they grow by, in whole blocks, and how many
// are new. from is the commit that the files are of, or empty for all the files of to. A file that is replaced by one of its size
// or smaller counts as nothing, since Git removes it before it writes the new one.
//
// It only reads. A listing that fails, as one of a tree too large for the Runner does, counts as nothing, and the reserve is then
// all that the step asks for: the step itself says what is wrong with a commit that cannot be read.
func Writes(ctx context.Context, runner *git.Runner, l layout.Layout, from, to string) diskspace.Need {
	var need diskspace.Need
	var changed map[string]bool
	if from != "" {
		out, err := runner.Run(ctx, "diff-tree", "-r", "-z", "--no-renames", "--diff-filter=AMT", "--name-only", from, to)
		if err != nil {
			return need
		}
		changed = map[string]bool{}
		for _, name := range splitZ(string(out.Stdout)) {
			changed[name] = true
		}
		if len(changed) == 0 {
			return need
		}
	}
	out, err := runner.Run(ctx, "ls-tree", "-r", "-z", "-l", "--full-tree", to)
	if err != nil {
		return need
	}
	for _, entry := range splitZ(string(out.Stdout)) {
		// <mode> <type> <id> <size>, a tab and the path.
		about, name, found := strings.Cut(entry, "\t")
		fields := strings.Fields(about)
		if !found || len(fields) != 4 || (changed != nil && !changed[name]) {
			continue
		}
		size, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil {
			// A submodule has no size, and nothing is written for it.
			continue
		}
		grows := diskspace.Blocks(size)
		if info, err := os.Lstat(filepath.Join(l.WorkTree, filepath.FromSlash(name))); err == nil && !info.IsDir() {
			grows -= diskspace.Blocks(info.Size())
		} else {
			need.Files++
		}
		need.Bytes += max(grows, 0)
	}
	return need
}
