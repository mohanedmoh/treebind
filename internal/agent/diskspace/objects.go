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

package diskspace

import (
	"io/fs"
	"os"
	"path"
	"regexp"
)

// maxEntries is the most directory entries that ObjectBytes reads. The repack keeps the objects to a few thousand entries
// (docs/adr/0043), so this is a bound for a Git directory that an application filled, and the sum is then a lower bound.
const maxEntries = 1 << 20

// looseDirectory is the name of a directory of loose objects: two hexadecimal digits.
var looseDirectory = regexp.MustCompile(`^[0-9a-f]{2}$`)

// ObjectBytes is the size of the objects of a Git directory: the regular files in the directories of the loose objects, which are
// named by two hexadecimal digits, and in objects/pack, and nothing else of it. It reads the directory as the repack does, and
// not with a command of Git, through an os.Root so that a link in the Git directory, which an application can write, is not
// followed out of it, and a link is no object. It reads at most maxEntries entries and says what it has counted when it comes to
// them.
func ObjectBytes(gitDir string) (int64, error) {
	root, err := os.OpenRoot(gitDir)
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), "objects")
	if err != nil {
		return 0, err
	}
	var total int64
	seen := len(entries)
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&fs.ModeSymlink != 0 || (entry.Name() != "pack" && !looseDirectory.MatchString(entry.Name())) {
			continue
		}
		files, err := fs.ReadDir(root.FS(), path.Join("objects", entry.Name()))
		if err != nil {
			continue
		}
		seen += len(files)
		for _, file := range files {
			if !file.Type().IsRegular() {
				continue
			}
			if info, err := file.Info(); err == nil {
				total += info.Size()
			}
		}
		if seen >= maxEntries {
			break
		}
	}
	return total, nil
}
