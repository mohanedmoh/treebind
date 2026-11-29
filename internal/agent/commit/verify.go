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

// An application can write a file while the agent commits it, and Git would then stage half of it (R-10). So the agent
// holds what Git staged against what the file held when it was judged settled (docs/adr/0052).
//
// That is a comparison of the names of blobs, which the agent can work out itself: the Runner turns off the conversion
// of line endings and reads no attributes (docs/adr/0013), and the agent keeps info/ of the Git directory empty
// (docs/adr/0019), so no filter, encoding or line ending changes a file on its way in. The blob is the bytes of the
// file, or the target of a link, and its name is the SHA-1 of them.

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mohanedmoh/treebind/internal/agent/paths"
	"github.com/mohanedmoh/treebind/internal/agent/scan"
)

const (
	// The first digits of the mode that Git records say what an entry is.
	fileType = "100"
	linkType = "120"
)

// errChanged is a file that is not what the scan saw while it is read.
var errChanged = errors.New("the file changed while it was read")

// content is what a path held when it was judged settled. It is empty for a path that held no file and no link: one
// that was removed, or that is a directory now, of which only the removal can be committed.
type content struct {
	// blob is the name of the blob that Git makes of the content.
	blob string
	// kind is fileType or linkType.
	kind string
}

// staged reports whether an entry of the index, with its status against HEAD, is the content.
func (c content) staged(status, mode, blob string) bool {
	if status == removed {
		return c.blob == ""
	}
	return c.blob == blob && strings.HasPrefix(mode, c.kind)
}

func holdsContent(s scan.Seen) bool {
	return s.Present && (s.Mode.IsRegular() || s.Mode&fs.ModeSymlink != 0)
}

// look reads what the changes hold now. A change whose file is still what the scan saw is in held, by its path, and in
// list as a literal pathspec to stage. Any other was written, removed or made since it was judged settled, and is
// unsettled.
func (c *Committer) look(changes []scan.Change) (held map[string]content, list, unsettled []string, err error) {
	root, err := os.OpenRoot(c.o.Layout.WorkTree)
	if err != nil {
		return nil, nil, nil, err
	}
	defer func() { _ = root.Close() }()
	held = make(map[string]content, len(changes))
	for _, change := range changes {
		now, err := c.read(root, change)
		switch {
		case errors.Is(err, errChanged):
			unsettled = append(unsettled, change.Path)
		case err != nil:
			return nil, nil, nil, fmt.Errorf("%s: %w", change.Path, err)
		default:
			held[change.Path] = now
			list = append(list, literal+change.Path)
		}
	}
	return held, list, unsettled, nil
}

// read returns what the file of a change holds, and errChanged when it is not what the scan saw: it is looked at before
// and after it is read.
func (c *Committer) read(root *os.Root, change scan.Change) (content, error) {
	before, err := scan.Observe(c.o.Layout.WorkTree, change.Path)
	if err != nil {
		return content{}, err
	}
	if !holdsContent(change.Seen) {
		if holdsContent(before) {
			return content{}, errChanged
		}
		return content{}, nil
	}
	if before.Present && before.Mode.IsDir() {
		// A directory has taken the place of the file: the file is removed, which is committed, and what is in the
		// directory is not given.
		return content{}, nil
	}
	if before != change.Seen {
		return content{}, errChanged
	}
	got, err := blobOf(root, filepath.FromSlash(change.Path), change.Seen)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return content{}, errChanged
	}
	if err != nil {
		return content{}, err
	}
	after, err := scan.Observe(c.o.Layout.WorkTree, change.Path)
	if err != nil {
		return content{}, err
	}
	if after != change.Seen {
		return content{}, errChanged
	}
	return got, nil
}

// blobOf is the blob that Git makes of a file or a link. The file is read as a stream, so that a large one is not held
// in memory.
func blobOf(root *os.Root, name string, seen scan.Seen) (content, error) {
	if seen.Mode&fs.ModeSymlink != 0 {
		target, err := root.Readlink(name)
		if errors.Is(err, syscall.EINVAL) { // not a link any more
			return content{}, errChanged
		}
		if err != nil {
			return content{}, err
		}
		blob, err := blobName(strings.NewReader(target), int64(len(target)))
		return content{blob: blob, kind: linkType}, err
	}
	// Without O_NONBLOCK, the open of a pipe that took the place of the file would wait for a writer.
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return content{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return content{}, err
	}
	if !info.Mode().IsRegular() {
		return content{}, errChanged
	}
	blob, err := blobName(f, seen.Size)
	return content{blob: blob, kind: fileType}, err
}

// blobName is the name that Git gives the blob of size bytes that r holds. The agent's repositories use SHA-1, which
// here names content and protects nothing.
func blobName(r io.Reader, size int64) (string, error) {
	h := sha1.New()
	_, _ = fmt.Fprintf(h, "blob %d\x00", size)
	// One byte more than there should be is enough to tell a file that grew, and one that grows for ever.
	n, err := io.Copy(h, io.LimitReader(r, size+1))
	if err != nil {
		return "", err
	}
	if n != size {
		return "", errChanged
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// databaseRule says whether a staged file is left out because of a SQLite database, which a link and a removal never
// are.
func databaseRule(root *os.Root, p string, held content) (paths.Reason, error) {
	if held.kind != fileType {
		return paths.Synced, nil
	}
	reason, _, err := scan.LookDatabase(root, p)
	return reason, err
}

// check holds what is staged against what was judged settled, and takes out of the index what is not that: a file that
// was written while it was staged, a database that came into use, and anything that the list did not name, which the literal path of a file that is a
// directory now takes in. It returns how many files are left to commit, and the settled ones that were taken out.
func (c *Committer) check(ctx context.Context, against string, held map[string]content) (files int, unsettled []string, err error) {
	out, err := c.git.Run(ctx, "diff-index", "--cached", "--raw", "-z", "--no-renames", against)
	if err != nil {
		return 0, nil, err
	}
	// Each entry is ":<old mode> <new mode> <old blob> <new blob> <status>", a NUL, the path and a NUL.
	fields := strings.Split(string(out.Stdout), "\x00")
	root, err := os.OpenRoot(c.o.Layout.WorkTree)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = root.Close() }()
	var stray []string
	strayed := map[string]bool{}
	for i := 0; i+1 < len(fields); i += 2 {
		entry, p := strings.Fields(fields[i]), fields[i+1]
		if len(entry) != 5 {
			return 0, nil, fmt.Errorf("the list of what is staged cannot be read at %q", p)
		}
		files++
		want, listed := held[p]
		if listed && want.staged(entry[4], entry[1], entry[3]) {
			// A database can have come into use since the scan, which its own bytes need not show.
			use, err := databaseRule(root, p, want)
			if err != nil {
				return 0, nil, fmt.Errorf("%s: %w", p, err)
			}
			if use == paths.Synced {
				continue
			}
		}
		if !listed && entry[4] == removed && forced(p, held, strayed) {
			continue
		}
		stray = append(stray, literal+p)
		if listed {
			unsettled = append(unsettled, p)
			strayed[p] = true
		}
	}
	if len(stray) == 0 {
		return files, nil, nil
	}
	if err := c.withList(ctx, stray, "reset", "--quiet"); err != nil {
		return 0, nil, err
	}
	// A path that was taken out can have taken others with it, as a file does the files of a directory of its name, so
	// what is left is counted again.
	names, err := c.git.Run(ctx, "diff-index", "--cached", "--name-only", "-z", "--no-renames", against)
	if err != nil {
		return 0, nil, err
	}
	if left, want := strings.Count(string(names.Stdout), "\x00"), files-len(stray); left != want {
		return 0, nil, fmt.Errorf("the index holds %d files and not the %d that are to be committed, after the paths that were not "+
			"given were taken out of it", left, want)
	}
	return files - len(stray), unsettled, nil
}

// forced reports whether the removal of a path is forced by a file that is committed: a tree cannot hold the file dir and
// the file dir/x, so the removal of the one below is a part of the commit of the other, and it discloses no content.
func forced(p string, held map[string]content, strayed map[string]bool) bool {
	for i, c := range []byte(p) {
		if dir := p[:i]; c == '/' && held[dir].blob != "" && !strayed[dir] {
			return true
		}
	}
	return false
}
