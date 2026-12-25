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
// file, or the target of a link, and its name is the SHA-1 of them, or the SHA-256 in a repository that uses that.

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"io/fs"
	"iter"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/treebind/treebind/internal/agent/paths"
	"github.com/treebind/treebind/internal/agent/scan"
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

	// commitMaxFiles and commitMaxBytes are the budget of one commit. A first sync, or a directory that was restored,
	// is several commits, each of which ends in a bounded time, and not one that never does.
	commitMaxFiles = 10000
	commitMaxBytes = 1 << 30
	// slowestRead is the bytes a second at which files are reckoned to be read at the least, for the time that a read
	// or the staging of them is given beside the timeout of a command.
	slowestRead = 2 << 20
)

// errUnreadable is a file that the agent may not read.
var errUnreadable = errors.New("the agent may not read the file")

// errChanged is a file that is not what the scan saw while it is read.
var errChanged = errors.New("the file changed while it was read")

func (c *Committer) timeFor(bytes int64) time.Duration {
	return c.readTimeout + time.Duration(bytes/slowestRead)*time.Second
}

// inOrder gives the changes in the order in which a commit takes them: the ones with content before the removals, so that
// a renamed file is in the repository under its new name before the old one is gone, and of each the ones that the last
// commit had no place for first, so that none waits for ever behind newer ones.
func (c *Committer) inOrder(changes []scan.Change) iter.Seq[scan.Change] {
	ranks := make([]uint8, len(changes))
	for i, change := range changes {
		if !holdsContent(change.Seen) {
			ranks[i] = 2
		}
		if !c.waited(change) {
			ranks[i]++
		}
	}
	return func(yield func(scan.Change) bool) {
		for rank := range uint8(4) {
			for i, change := range changes {
				if ranks[i] == rank && !yield(change) {
					return
				}
			}
		}
	}
}

// waited says whether the last commit had no place for the change.
func (c *Committer) waited(change scan.Change) bool {
	_, found := slices.BinarySearch(c.later, maphash.String(c.seed, change.Path))
	return found
}

// taken is what a commit has taken so far of the changes that it was given.
type taken struct {
	files int
	bytes int64
	// paths are the files and links, and dirs the directories on the way to them.
	paths, dirs map[string]bool
}

// full reports whether a file of the size has no place any more. A commit takes one file, however large.
func (t *taken) full(c *Committer, size int64) bool {
	return t.files >= c.maxFiles || t.files > 0 && t.bytes+size > c.maxBytes
}

// forces reports whether a file that is taken forces the removal of the path: they cannot be in one tree.
func (t *taken) forces(name string) bool {
	_, under := above(name, t.paths)
	return under || t.dirs[name]
}

func (t *taken) take(change scan.Change) {
	t.files++
	if !holdsContent(change.Seen) {
		return
	}
	t.bytes += change.Seen.Size
	t.paths[change.Path] = true
	for dir := path.Dir(change.Path); dir != "."; dir = path.Dir(dir) {
		t.dirs[dir] = true
	}
}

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

// look reads what the changes hold now, as many as one commit takes. A change whose file is still what the scan saw is
// in held, by its path, and in settled. Any other was written, removed or made since it was judged settled, and is
// unsettled, or may not be read. rest are the paths that have no place in this commit: they are as they were, and the
// next commit takes of them. A removal waits until every file has a place, but one that a file of the commit forces.
// Each file is read in a time that grows with its size, which is promised to what watches the agent as a command of
// Git is, and the reading stops with ctx.
func (c *Committer) look(ctx context.Context, changes []scan.Change) (looked, error) {
	root, err := os.OpenRoot(c.o.Layout.WorkTree)
	if err != nil {
		return looked{}, err
	}
	defer func() { _ = root.Close() }()
	if c.format, err = c.git.Format(); err != nil {
		return looked{}, err
	}
	l := looked{held: make(map[string]content, min(len(changes), c.maxFiles)), rest: make([]string, 0, max(len(changes)-c.maxFiles, 0))}
	observer := scan.NewObserver(c.o.Layout.WorkTree)
	got := taken{paths: map[string]bool{}, dirs: map[string]bool{}}
	filesWait := false
	secrets := map[string]leftSecret{}
	// What makes a secret new is the version at HEAD, which a pull or a resolution can change while the file on the volume
	// stays as it is, so what was left out is looked at again once HEAD is another commit. HEAD is asked for only when a file
	// was left out or is now: a commit of files that hold no secret runs no command of Git before the writer lock is checked.
	var head string
	headKnown := false
	headNow := func() (string, error) {
		var err error
		if !headKnown {
			head, err = c.head(ctx)
			headKnown = err == nil
		}
		return head, err
	}
	if len(c.leftForSecrets) > 0 {
		now, err := headNow()
		if err != nil {
			return looked{}, err
		}
		if now != c.leftHead {
			clear(c.leftForSecrets)
		}
	}
	for change := range c.inOrder(changes) {
		// A file that is larger than the limit is not read and does not take a place: what is committed is what the scan saw, and
		// a file that grew since is not what it was judged settled as, which the read finds.
		if c.tooLarge(change) {
			l.large = append(l.large, LargeFile{Path: change.Path, Size: change.Seen.Size})
			continue
		}
		switch {
		case holdsContent(change.Seen):
			if got.full(c, change.Seen.Size) {
				filesWait = true
				l.rest = append(l.rest, change.Path)
				continue
			}
		case (filesWait || got.full(c, 0)) && !got.forces(change.Path):
			l.rest = append(l.rest, change.Path)
			continue
		}
		// A file that was left out for a secret and that the scan sees as it was holds it still.
		if was, ok := c.leftForSecrets[change.Path]; ok && was.seen == change.Seen && holdsContent(change.Seen) {
			secrets[change.Path] = was
			continue
		}
		scanning, tooLarge := c.scanOf(change)
		var sink io.Writer
		if scanning != nil {
			sink = scanning
		}
		now, err := c.readWithin(ctx, root, observer, change, sink)
		switch {
		case errors.Is(err, errChanged):
			l.unsettled = append(l.unsettled, change.Path)
		case errors.Is(err, errUnreadable):
			l.unreadable = append(l.unreadable, change.Path)
		case err != nil:
			return looked{}, err
		default:
			// What a removal is scanned for is nothing: a rule that finds a file by its name does not find its removal.
			if scanning != nil && now.blob != "" {
				if fresh := c.fresh(ctx, change.Path, scanning.Close()); !fresh.Empty() {
					secrets[change.Path] = leftSecret{seen: change.Seen, rules: fresh.Rules()}
					continue
				}
			}
			if tooLarge && now.blob != "" {
				l.notScanned = append(l.notScanned, change.Path)
			}
			l.held[change.Path] = now
			l.settled = append(l.settled, change)
			got.take(change)
		}
	}
	c.later = make([]uint64, len(l.rest))
	for i, p := range l.rest {
		c.later[i] = maphash.String(c.seed, p)
	}
	slices.Sort(c.later)
	if len(secrets) > 0 {
		now, err := headNow()
		if err != nil {
			return looked{}, err
		}
		c.leftHead = now
	}
	c.leftForSecrets = secrets
	for _, p := range slices.Sorted(maps.Keys(secrets)) {
		l.secrets = append(l.secrets, Secret{Path: p, Rules: secrets[p].rules})
	}
	slices.Sort(l.notScanned)
	slices.SortFunc(l.large, func(a, b LargeFile) int { return strings.Compare(a.Path, b.Path) })
	return l, nil
}

// tooLarge says whether the file of the change is larger than the limit, by the size that the scan saw. A removal and a
// file of exactly the limit are not.
func (c *Committer) tooLarge(change scan.Change) bool {
	return c.o.MaxFileBytes > 0 && holdsContent(change.Seen) && change.Seen.Size > c.o.MaxFileBytes
}

// looked is what look found of the changes.
type looked struct {
	// held is what the settled changes hold, by their paths.
	held    map[string]content
	settled []scan.Change
	// unsettled, unreadable and rest are the paths of the changes that are not committed: they changed, may not be read, or
	// have no place in this commit.
	unsettled, unreadable, rest []string
	// secrets are left out for what they hold, and notScanned are among the settled ones and were not scanned for their size.
	secrets    []Secret
	notScanned []string
	// large are the changes that are left out for their size.
	large []LargeFile
}

// leftOut are the files that are left out of this commit and of the next ones, as long as they are as they are.
func (l looked) leftOut() map[string]bool {
	out := make(map[string]bool, len(l.unsettled)+len(l.unreadable)+len(l.secrets)+len(l.large))
	for _, p := range slices.Concat(l.unsettled, l.unreadable) {
		out[p] = true
	}
	for _, secret := range l.secrets {
		out[secret.Path] = true
	}
	for _, file := range l.large {
		out[file.Path] = true
	}
	return out
}

// readWithin is read in the time that a file of the size is given.
func (c *Committer) readWithin(ctx context.Context, root *os.Root, observer *scan.Observer, change scan.Change,
	sink io.Writer) (content, error) {
	var size int64
	if holdsContent(change.Seen) {
		size = change.Seen.Size
	}
	bound := c.timeFor(size)
	if sink != nil {
		bound += scanTimeFor(size)
	}
	bounded, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	if running := c.o.Git.Running; running != nil && holdsContent(change.Seen) {
		if done := running(bound); done != nil {
			defer done()
		}
	}
	var now content
	err := bounded.Err()
	if err == nil {
		now, err = c.read(bounded, root, observer, change, sink)
	}
	switch {
	case err == nil || errors.Is(err, errChanged):
		return now, err
	case ctx.Err() != nil:
		return content{}, ctx.Err()
	case bounded.Err() != nil:
		return content{}, fmt.Errorf("%s cannot be read within %s", change.Path, bound)
	}
	if err = c.unread(change, err); errors.Is(err, errChanged) || errors.Is(err, errUnreadable) {
		return content{}, err
	}
	return content{}, fmt.Errorf("%s: %w", change.Path, err)
}

// add stages the settled files, and returns the changes that it staged and the paths of the ones that it dropped. A removal
// behind a directory that is a link now, or of a name that a directory has taken, is taken out of the index whatever the work
// tree has, because git update-index refuses a path beyond a link and a directory. Git stages none of a list that has a path it
// cannot take, so after a failure the files that are not as they were any more are dropped, from held too, and the rest is tried
// again.
func (c *Committer) add(ctx context.Context, settled []scan.Change, held map[string]content) (
	given []scan.Change, dropped []string, err error) {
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
			return settled, dropped, nil
		}
		failed := c.stage(ctx, c.timeFor(bytesOf(settled)), list)
		if failed == nil {
			return settled, dropped, nil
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

// bytesOf is the size of the files of the changes.
func bytesOf(changes []scan.Change) int64 {
	var bytes int64
	for _, change := range changes {
		if holdsContent(change.Seen) {
			bytes += change.Seen.Size
		}
	}
	return bytes
}

// split tells the removals that Git does not take from the work tree, behind a link or of a name that something has now which Git
// does not hold, as a directory or a pipe, from what it takes.
func (c *Committer) split(observer *scan.Observer, settled []scan.Change, held map[string]content) (behind, list []string, err error) {
	for _, change := range settled {
		beyond, err := observer.BeyondLink(change.Path)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", change.Path, err)
		}
		if held[change.Path].blob == "" {
			now, err := observer.Observe(change.Path)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", change.Path, err)
			}
			if beyond || now.Present && !holdsContent(now) {
				behind = append(behind, change.Path)
				continue
			}
		}
		list = append(list, change.Path)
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
// and after it is read. What is read is written to sink too, when it is not nil.
func (c *Committer) read(ctx context.Context, root *os.Root, observer *scan.Observer, change scan.Change, sink io.Writer) (content, error) {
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
	got, err := c.blobOf(ctx, root, filepath.FromSlash(change.Path), change.Seen, sink)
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
// in memory, and what is read is written to sink too when it is not nil: what is scanned is what the blob is of.
func (c *Committer) blobOf(ctx context.Context, root *os.Root, name string, seen scan.Seen, sink io.Writer) (content, error) {
	if seen.Mode&fs.ModeSymlink != 0 {
		target, err := root.Readlink(name)
		if errors.Is(err, syscall.EINVAL) { // not a link any more
			return content{}, errChanged
		}
		if err != nil {
			return content{}, err
		}
		blob, err := c.blobName(ctx, strings.NewReader(target), int64(len(target)), sink)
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
	blob, err := c.blobName(ctx, f, seen.Size, sink)
	return content{blob: blob, kind: fileType}, err
}

// blobName is the name that Git gives the blob of size bytes that r holds.
func (c *Committer) blobName(ctx context.Context, r io.Reader, size int64, sink io.Writer) (string, error) {
	h := c.format.New()
	_, _ = fmt.Fprintf(h, "blob %d\x00", size)
	var to io.Writer = h
	if sink != nil {
		to = io.MultiWriter(h, sink)
	}
	// One byte more than there should be is enough to tell a file that grew, and one that grows for ever.
	n, err := io.Copy(to, io.LimitReader(stoppable{ctx, r}, size+1))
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
// was written while it was staged, a database that came into use, and anything that was not given, as the removals of the
// files of a directory whose place a file took that is taken out. It returns how many files are left to commit and the last
// of them, the settled ones that were taken out because they changed, the ones taken out because of a database, and lost,
// the ones that were as they should be and went with them: taking a file out of the index takes out what could only be
// there beside it, as the removal of the files of a directory of its name. What Git lists is read as it comes, and not held.
func (c *Committer) check(ctx context.Context, against string, held map[string]content) (
	files int, last string, unsettled, forDatabase, lost []string, err error) {
	root, err := os.OpenRoot(c.o.Layout.WorkTree)
	if err != nil {
		return 0, "", nil, nil, nil, err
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
		files, last = files+1, record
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
		return files, last, nil, nil, nil, err
	}
	if err := c.withList(ctx, stray, "reset", "--quiet"); err != nil {
		return 0, "", nil, nil, nil, err
	}
	// A path that was taken out can have taken others with it, so what is left is listed again, and what was staying and
	// is not there now is lost to this commit.
	files = 0
	err = c.git.Each(ctx, func(p string) error {
		files, last = files+1, p
		delete(staying, p)
		return nil
	}, "diff-index", "--cached", "--name-only", "-z", "--no-renames", against)
	return files, last, unsettled, forDatabase, slices.Sorted(maps.Keys(staying)), err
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
