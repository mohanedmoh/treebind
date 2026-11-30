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
	"maps"
	"os"
	"path/filepath"
	"slices"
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

const (
	// stageAttempts is how often at most the files are staged for one commit.
	stageAttempts = 3
	// removeBatch is how many paths one command is given to remove from the index.
	removeBatch = 100
)

// errUnreadable is a file that the agent may not read.
var errUnreadable = errors.New("the agent may not read the file")

// errChanged is a file that is not what the scan saw while it is read.
var errChanged = errors.New("the file changed while it was read")

// unread says what a failure to read the file of a change comes to. The file is looked at again, from the top: when it is
// not what the scan saw, a directory on the way having become a link among it, it changed and settles again. A file that
// the agent may not read is unreadable, and is left out alone. Anything else is the failure that it was.
func (c *Committer) unread(change scan.Change, err error) error {
	if now, lookErr := scan.Observe(c.o.Layout.WorkTree, change.Path); lookErr == nil && now != change.Seen {
		return errChanged
	}
	if errors.Is(err, fs.ErrPermission) {
		return errUnreadable
	}
	return err
}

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
// settled. Any other was written, removed or made since it was judged settled, and is unsettled. The reading takes no
// longer than readTimeout, which is promised to what watches the agent as a command of Git is, and stops with ctx.
func (c *Committer) look(ctx context.Context, changes []scan.Change) (held map[string]content, settled []scan.Change,
	unsettled, unreadable []string, err error) {
	bounded, cancel := context.WithTimeout(ctx, c.readTimeout)
	defer cancel()
	if running := c.o.Git.Running; running != nil {
		if done := running(c.readTimeout); done != nil {
			defer done()
		}
	}
	root, err := os.OpenRoot(c.o.Layout.WorkTree)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	defer func() { _ = root.Close() }()
	held = make(map[string]content, len(changes))
	observer := scan.NewObserver(c.o.Layout.WorkTree)
	for _, change := range changes {
		var now content
		if err = bounded.Err(); err == nil {
			if now, err = c.read(bounded, root, observer, change); err != nil && !errors.Is(err, errChanged) && bounded.Err() == nil {
				err = c.unread(change, err)
			}
		}
		switch {
		case errors.Is(err, errChanged):
			unsettled = append(unsettled, change.Path)
		case errors.Is(err, errUnreadable):
			unreadable = append(unreadable, change.Path)
		case ctx.Err() != nil:
			return nil, nil, nil, nil, ctx.Err()
		case bounded.Err() != nil:
			return nil, nil, nil, nil, fmt.Errorf("the files that had settled cannot be read within %s", c.readTimeout)
		case err != nil:
			return nil, nil, nil, nil, fmt.Errorf("%s: %w", change.Path, err)
		default:
			held[change.Path] = now
			settled = append(settled, change)
		}
	}
	return held, settled, unsettled, unreadable, nil
}

// add stages the settled files, and returns the paths of those that it staged, as literal pathspecs, and the ones that it dropped. A removal behind a directory that is a link now is taken out of the index by name,
// because git add refuses a path beyond a link. Git stages none of a list that has a path it cannot take, so after a
// failure the files that are not as they were any more are dropped, from held too, and the rest is tried again.
func (c *Committer) add(ctx context.Context, settled []scan.Change, held map[string]content) (given, dropped []string, err error) {
	behind, list, err := c.split(scan.NewObserver(c.o.Layout.WorkTree), settled, held)
	if err != nil {
		return nil, nil, err
	}
	for attempt := 1; ; attempt++ {
		if c.beforeAdd != nil {
			c.beforeAdd()
		}
		if err := c.forget(ctx, behind); err != nil {
			return nil, nil, err
		}
		if len(list) == 0 {
			return specsOf(settled), dropped, nil
		}
		failed := c.stage(ctx, list)
		if failed == nil {
			return specsOf(settled), dropped, nil
		}
		if attempt == stageAttempts || ctx.Err() != nil {
			return nil, nil, failed
		}
		var kept []scan.Change
		observer := scan.NewObserver(c.o.Layout.WorkTree)
		for _, change := range settled {
			now, err := observer.Observe(change.Path)
			if err != nil {
				return nil, nil, errors.Join(failed, err)
			}
			if held[change.Path].blob != "" && now != change.Seen || held[change.Path].blob == "" && holdsContent(now) {
				dropped = append(dropped, change.Path)
				delete(held, change.Path)
				continue
			}
			kept = append(kept, change)
		}
		before := len(behind)
		if behind, list, err = c.split(observer, kept, held); err != nil {
			return nil, nil, errors.Join(failed, err)
		}
		// With nothing that is different, the next try would fail as this one did.
		if len(kept) == len(settled) && len(behind) == before {
			return nil, nil, failed
		}
		settled = kept
	}
}

// specsOf is the literal pathspecs of the changes.
func specsOf(changes []scan.Change) []string {
	list := make([]string, len(changes))
	for i, change := range changes {
		list[i] = literal + change.Path
	}
	return list
}

// split tells the removals behind a link, as paths, from what git add takes, as literal pathspecs.
func (c *Committer) split(observer *scan.Observer, settled []scan.Change, held map[string]content) (behind, list []string, err error) {
	for _, change := range settled {
		beyond, err := observer.BeyondLink(change.Path)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", change.Path, err)
		}
		if beyond && held[change.Path].blob == "" {
			behind = append(behind, change.Path)
			continue
		}
		list = append(list, literal+change.Path)
	}
	return behind, list, nil
}

// forget takes the paths out of the index, whatever the work tree has at them.
func (c *Committer) forget(ctx context.Context, names []string) error {
	for batch := range slices.Chunk(names, removeBatch) {
		if _, err := c.git.Run(ctx, append([]string{"update-index", "--force-remove", "--"}, batch...)...); err != nil {
			return err
		}
	}
	return nil
}

// read returns what the file of a change holds, and errChanged when it is not what the scan saw: it is looked at before
// and after it is read.
func (c *Committer) read(ctx context.Context, root *os.Root, observer *scan.Observer, change scan.Change) (content, error) {
	before, err := observer.Observe(change.Path)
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
	got, err := blobOf(ctx, root, filepath.FromSlash(change.Path), change.Seen)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return content{}, errChanged
	}
	if err != nil {
		return content{}, err
	}
	// The directories on the way are not looked at again: a file behind a link that took the place of one of them is
	// another file, or is refused by the root that it is read through.
	after, err := observer.Observe(change.Path)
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
func blobOf(ctx context.Context, root *os.Root, name string, seen scan.Seen) (content, error) {
	if seen.Mode&fs.ModeSymlink != 0 {
		target, err := root.Readlink(name)
		if errors.Is(err, syscall.EINVAL) { // not a link any more
			return content{}, errChanged
		}
		if err != nil {
			return content{}, err
		}
		blob, err := blobName(ctx, strings.NewReader(target), int64(len(target)))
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
	blob, err := blobName(ctx, f, seen.Size)
	return content{blob: blob, kind: fileType}, err
}

// blobName is the name that Git gives the blob of size bytes that r holds. The agent's repositories use SHA-1, which
// here names content and protects nothing.
func blobName(ctx context.Context, r io.Reader, size int64) (string, error) {
	h := sha1.New()
	_, _ = fmt.Fprintf(h, "blob %d\x00", size)
	// One byte more than there should be is enough to tell a file that grew, and one that grows for ever.
	n, err := io.Copy(h, io.LimitReader(stoppable{ctx, r}, size+1))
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
// was written while it was staged, a database that came into use, and anything that the list did not name, which the
// literal path of a file that is a directory now takes in. It returns how many files are left to commit, the settled
// ones that were taken out because they changed, the ones taken out because of a database, and lost, the ones that were
// as they should be and went with them: taking a file out of the index takes out what could only be there beside it, as
// the removal of the files of a directory of its name. What Git lists is read as it comes, and not held.
func (c *Committer) check(ctx context.Context, against string, held map[string]content) (
	files int, unsettled, forDatabase, lost []string, err error) {
	root, err := os.OpenRoot(c.o.Layout.WorkTree)
	if err != nil {
		return 0, nil, nil, nil, err
	}
	defer func() { _ = root.Close() }()
	var stray []string
	strayed := map[string]bool{}
	// staying are the given paths that are staged as they should be.
	staying := map[string]bool{}
	// Each entry is ":<old mode> <new mode> <old blob> <new blob> <status>", a NUL, the path and a NUL.
	var entry []string
	err = c.git.Each(ctx, func(record string) error {
		if entry == nil {
			if entry = strings.Fields(record); len(entry) != 5 {
				return fmt.Errorf("the list of what is staged cannot be read at %q", record)
			}
			return nil
		}
		want, listed := held[record]
		mode, blob, status := entry[1], entry[3], entry[4]
		entry = nil
		files++
		switch {
		case !listed:
			if status == removed && forced(record, held, strayed) {
				return nil
			}
		case !want.staged(status, mode, blob):
			unsettled = append(unsettled, record)
			strayed[record] = true
		default:
			// A database can have come into use since the scan, which its own bytes need not show.
			use, err := databaseRule(root, record, want)
			if err != nil {
				return fmt.Errorf("%s: %w", record, err)
			}
			if use == paths.Synced {
				staying[record] = true
				return nil
			}
			forDatabase = append(forDatabase, record)
			strayed[record] = true
		}
		stray = append(stray, literal+record)
		return nil
	}, "diff-index", "--cached", "--raw", "-z", "--no-renames", against)
	if err != nil || len(stray) == 0 {
		return files, nil, nil, nil, err
	}
	if err := c.withList(ctx, stray, "reset", "--quiet"); err != nil {
		return 0, nil, nil, nil, err
	}
	// A path that was taken out can have taken others with it, so what is left is listed again, and what was staying and
	// is not there now is lost to this commit.
	files = 0
	err = c.git.Each(ctx, func(p string) error {
		files++
		delete(staying, p)
		return nil
	}, "diff-index", "--cached", "--name-only", "-z", "--no-renames", against)
	return files, unsettled, forDatabase, slices.Sorted(maps.Keys(staying)), err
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

// stoppable is a reader that gives up when its context is done.
type stoppable struct {
	ctx context.Context
	r   io.Reader
}

func (s stoppable) Read(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	return s.r.Read(p)
}
