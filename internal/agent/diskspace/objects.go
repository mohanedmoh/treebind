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
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
)

// MaxObjectEntries is the most directory entries that ObjectBytes lists, in all of the directories together, and then stops, and
// says what it has counted: a lower bound. The repack keeps the objects to a few thousand entries (docs/adr/0043), so this is
// a bound for a Git directory that an application filled, and a listing that it can make cannot take the memory of the sync
// container, which is 128 MiB by default.
const MaxObjectEntries = 1 << 16

// readBatch is how many entries of a directory are read at a time, so that the bound is passed by at most this many.
const readBatch = 256

// looseDirectory is the name of a directory of loose objects: two hexadecimal digits.
var looseDirectory = regexp.MustCompile(`^[0-9a-f]{2}$`)

// ObjectBytes is the size of the objects of a Git directory: the regular files in the directories of the loose objects, which are
// named by two hexadecimal digits, and in objects/pack, and nothing else of it. It reads the directory as the repack does, and
// not with a command of Git, through an os.Root so that a link in the Git directory, which an application can write, is not
// followed out of it, and a link is no object. It lists at most MaxObjectEntries entries (see there).
func ObjectBytes(gitDir string) (int64, error) { return objectBytes(gitDir, MaxObjectEntries) }

// objectBytes is ObjectBytes with the bound that a test gives.
func objectBytes(gitDir string, bound int) (int64, error) {
	root, err := os.OpenRoot(gitDir)
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	budget := bound
	var directories []string
	if err := each(root, "objects", &budget, func(entry fs.DirEntry) {
		if entry.IsDir() && entry.Type()&fs.ModeSymlink == 0 && (entry.Name() == "pack" || looseDirectory.MatchString(entry.Name())) {
			directories = append(directories, entry.Name())
		}
	}); err != nil {
		return 0, err
	}
	var total int64
	for _, name := range directories {
		if budget <= 0 {
			break
		}
		dir := path.Join("objects", name)
		// A directory that cannot be read is no object, and the others are still counted.
		_ = each(root, dir, &budget, func(entry fs.DirEntry) {
			if !entry.Type().IsRegular() {
				return
			}
			// By the root and not by the name of the directory that was read: a link that took the place of the directory since
			// is not followed.
			if info, err := root.Lstat(path.Join(dir, entry.Name())); err == nil && info.Mode().IsRegular() {
				total += info.Size()
			}
		})
	}
	return total, nil
}

// each lists the entries of a directory of the root, readBatch at a time, and gives each to visit, until the budget of entries
// is spent: it is lowered by what is listed.
func each(root *os.Root, dir string, budget *int, visit func(fs.DirEntry)) error {
	file, err := root.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	for *budget > 0 {
		entries, err := file.ReadDir(readBatch)
		for _, entry := range entries {
			visit(entry)
		}
		*budget -= len(entries)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
	return nil
}
