//go:build linux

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

package layout

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/mohanedmoh/treebind/internal/agent/config"
)

// closedName is the file in the marker that says that the take-back closed the state directory and went through all of it, and
// that what is left is to copy the files, under the writer lock.
const closedName = "closed"

// walkedMode is the mode of a private directory of the agent, 0700, after a walk of the kubelet for an fsGroup: group read, write
// and search, and setgid (SetVolumeOwnership in pkg/volume/volume_linux.go of Kubernetes). A walk adds nothing for others and no
// sticky bit, so a directory with either is not one that a walk opened.
const walkedMode = unix.S_ISGID | 0o770

// groupBits are what the take-back removes from every file and directory: what chmod g-rwxs removes.
const groupBits = unix.S_ISGID | 0o070

// maxSharedFiles is how many files with more than one name a take-back keeps track of until it has seen all their names. A Git
// that is killed between linking an object to its name and removing its temporary name leaves one of them, so a few are expected
// and many are not.
const maxSharedFiles = 256

// takeBackMu lets one take-back run at a time in the agent.
var takeBackMu sync.Mutex

// Test hooks, replaced only by tests.
var (
	// takeBackStep is called after each step of a take-back. An error from it ends the take-back there, as a kill would.
	takeBackStep func(step string) error
	// ownerOfEntry returns the owner of an entry inside the state directory.
	ownerOfEntry = func(_ string, uid uint32) uint32 { return uid }
)

// TakeBack closes the state directory again when a walk of the kubelet for an fsGroup opened it to a group, and returns what it
// did, or nil when there was nothing to take back (docs/adr/0045). It does not copy the files: FinishTakeBack does that once the
// agent holds the writer lock, when no other agent writes in the state directory.
//
// It acts only on a state directory that is the agent's and that a walk opened: the state directory, the Git directory and the
// directory of the lock are real directories of the agent's user, each either private or with the mode that a walk gives a private
// one (02770), and at least one with that mode, or the marker of a take-back that has not ended is there. Anything else is left as
// it is, for Prepare to refuse as it always did, but with the marker there it is refused here: a take-back that began has to end
// before the state directory is used.
//
// It closes the state directory first, so that no member of the group can open anything in it by its path from then on, and makes
// the marker. Then it goes through everything in it, without following a link, and refuses, with an *UnsafeError, what a walk does
// not make: a link, a file that is not a regular file or a directory, one of another user or on another file system, and a file
// with another name, a hard link, outside the object store, or outside the state directory for one in the object store. It closes
// each directory before it looks into it, and each file. It goes through the state directory again only when it was opened again,
// or when it was cut off: once all of it is closed the marker says so.
//
// It checks the modes and the links and not what is in the files: the content check of the Git directory comes after it
// (docs/adr/0019). It stops at the next file when ctx ends. One take-back runs at a time.
func (l Layout) TakeBack(ctx context.Context) (*TakenBack, error) {
	return l.takeBack(ctx, nil, false)
}

// FinishTakeBack finishes a take-back that TakeBack began, and returns what it did, or nil when there is none to finish. It is
// for the agent that holds the writer lock, and fence checks that it still does before anything is written.
//
// It goes through the state directory as TakeBack does, closes again what is open and refuses what TakeBack refuses, and copies
// every file outside the object store into a new file with the same content, mode and times, which it exchanges with the old one:
// a handle that a member of the group opened for writing while the directory was open keeps writing to the old file, which is no
// longer in the state directory. The objects are not copied: they are what the repository is, and can be large. The copies are
// made in the marker, under short names, and the marker is removed at the end.
func (l Layout) FinishTakeBack(ctx context.Context, fence func(context.Context) error) (*TakenBack, error) {
	if fence == nil {
		fence = func(context.Context) error { return nil }
	}
	return l.takeBack(ctx, fence, true)
}

// takeBack is TakeBack, and FinishTakeBack when renew is set.
func (l Layout) takeBack(ctx context.Context, fence func(context.Context) error, renew bool) (*TakenBack, error) {
	takeBackMu.Lock()
	defer takeBackMu.Unlock()

	// Until it is clear that there is something to take back, a claim or a directory that cannot be looked at is left to
	// Prepare, which says what is wrong with it as it always did, unless a take-back began and has not ended.
	rootFd, err := unix.Open(l.Root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil
	}
	defer func() { _ = unix.Close(rootFd) }()
	markerRel := path.Join(config.StateDirName, TakeBackMarkerName)
	leave := func(problem string) (*TakenBack, error) {
		var marker unix.Stat_t
		if unix.Fstatat(rootFd, markerRel, &marker, unix.AT_SYMLINK_NOFOLLOW) != nil {
			return nil, nil
		}
		return nil, &UnsafeError{
			Path: filepath.Join(l.Root, filepath.FromSlash(markerRel)), Inside: true,
			Problem: "says that a take-back of the state directory began and has not ended, and it cannot go on: " + problem,
			Remedy: fmt.Sprintf("Make %s, %s and %s directories of the agent's user with mode 0700, or remove %s for the agent "+
				"to make it again, which loses the commits that were not pushed", l.StateDir, l.GitDir, l.LockDir, l.StateDir),
		}
	}

	var state unix.Stat_t
	if err := unix.Fstatat(rootFd, config.StateDirName, &state, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return leave(fmt.Sprintf("%s cannot be looked at: %v", l.StateDir, err))
	}
	me := uint32(effectiveUID())
	if !ownPrivateOrWalked(&state, me) {
		return leave(l.StateDir + " is not a directory of the agent's user that is private or that a walk opened")
	}
	stateFd, err := unix.Openat(rootFd, config.StateDirName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return leave(fmt.Sprintf("%s cannot be opened: %v", l.StateDir, err))
	}
	defer func() { _ = unix.Close(stateFd) }()
	var opened unix.Stat_t
	if err := unix.Fstat(stateFd, &opened); err != nil || opened.Dev != state.Dev || opened.Ino != state.Ino {
		return leave(l.StateDir + " changed while it was being looked at")
	}

	walked := permOf(&opened) == walkedMode
	for _, name := range []string{GitDirName, LockDirName} {
		var dir unix.Stat_t
		switch err := unix.Fstatat(stateFd, name, &dir, unix.AT_SYMLINK_NOFOLLOW); {
		case errors.Is(err, unix.ENOENT):
			continue
		case err != nil:
			return leave(fmt.Sprintf("%s cannot be looked at: %v", filepath.Join(l.StateDir, name), err))
		case !ownPrivateOrWalked(&dir, me):
			return leave(filepath.Join(l.StateDir, name) + " is not a directory of the agent's user that is private or that a walk opened")
		case permOf(&dir) == walkedMode:
			walked = true
		}
	}
	t := &takeBack{
		layout: l, me: me, dev: deviceOf(&opened), renew: renew, taken: TakenBack{Group: int(opened.Gid)},
		names: map[inode]*shared{}, markerFd: -1,
	}
	defer t.closeAll()
	marked, closed, err := t.lookAtMarker(stateFd)
	switch {
	case err != nil:
		return nil, err
	case !marked && !walked:
		return nil, nil
	case closed && !walked && !renew:
		// Closed before, by a take-back whose files are still to be copied: nothing could open it since but the agent's user.
		t.taken.Pending = true
		return &t.taken, nil
	}
	if renew {
		if err := fence(ctx); err != nil {
			return nil, err
		}
	}
	if err := t.run(ctx, stateFd, &opened); err != nil {
		return nil, err
	}
	return &t.taken, nil
}

// linksOf is how many names a file has. Stat_t.Nlink is 32 bits wide on arm and arm64.
func linksOf(st *unix.Stat_t) uint64 {
	return uint64(st.Nlink) //nolint:unconvert // it is not a conversion on amd64 only
}

// deviceOf is the device of a file. Stat_t.Dev is 32 bits wide on some architectures.
func deviceOf(st *unix.Stat_t) uint64 {
	return uint64(st.Dev) //nolint:unconvert // it is not a conversion on amd64 and arm64 only
}

// permOf is the mode of a file without its type.
func permOf(st *unix.Stat_t) uint32 {
	return st.Mode &^ unix.S_IFMT
}

// ownPrivateOrWalked reports whether the file is a directory of the user, private or with the mode that a walk gives a private
// one.
func ownPrivateOrWalked(st *unix.Stat_t, me uint32) bool {
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Uid != me {
		return false
	}
	perm := permOf(st)
	return perm == walkedMode || perm&^unix.S_ISGID == 0o700
}

// inode is a file, by its device and number.
type inode struct{ dev, ino uint64 }

// shared is a file with more than one name: how many it has, the ones found in the state directory, whether it is in the object
// store, and, in the object store, a handle to close it with once all its names are found.
type shared struct {
	links, ino uint64
	paths      []string
	inObjects  bool
	fd         int
}

// takeBack is one take-back.
type takeBack struct {
	layout   Layout
	me       uint32
	dev      uint64
	renew    bool
	taken    TakenBack
	names    map[inode]*shared
	markerFd int
	copies   int
}

// step calls the hook of the tests.
func step(name string) error {
	if takeBackStep == nil {
		return nil
	}
	return takeBackStep(name)
}

// lookAtMarker says whether the marker is there, and whether it says that the state directory was closed. What is there under
// its name has to be what a take-back makes: a directory of the agent's user, with nothing in it but the file that says it was
// closed and the copies of files.
func (t *takeBack) lookAtMarker(stateFd int) (marked, closed bool, err error) {
	rel := path.Join(config.StateDirName, TakeBackMarkerName)
	var st unix.Stat_t
	if err := unix.Fstatat(stateFd, TakeBackMarkerName, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return false, false, nil
		}
		return false, false, t.pathError("lstat", rel, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || ownerOfEntry(t.path(rel), st.Uid) != t.me || deviceOf(&st) != t.dev {
		return false, false, t.notTheMarker(rel)
	}
	var file unix.Stat_t
	switch err := unix.Fstatat(stateFd, path.Join(TakeBackMarkerName, closedName), &file, unix.AT_SYMLINK_NOFOLLOW); {
	case errors.Is(err, unix.ENOENT):
		return true, false, nil
	case err != nil:
		return false, false, t.pathError("lstat", path.Join(rel, closedName), err)
	}
	return true, file.Mode&unix.S_IFMT == unix.S_IFREG && file.Uid == t.me, nil
}

// notTheMarker is the refusal of something under the name of the marker, or in it, that a take-back does not make.
func (t *takeBack) notTheMarker(rel string) error {
	return &UnsafeError{
		Path: t.path(rel), Inside: true,
		Problem: "is not what a take-back of the state directory makes there, so a member of the group could have put it " +
			"there while the directory was open",
		Remedy: "Find out how it got there, then remove it. The take-back goes on when the agent checks again",
	}
}

// run closes the state directory, makes the marker, goes through the state directory, and says at the end that it was closed,
// or removes the marker once the files are copied.
func (t *takeBack) run(ctx context.Context, stateFd int, st *unix.Stat_t) error {
	if err := t.closeDir(stateFd, st, config.StateDirName); err != nil {
		return err
	}
	if err := step("closed"); err != nil {
		return err
	}
	if err := t.mark(stateFd); err != nil {
		return err
	}
	if err := step("marked"); err != nil {
		return err
	}
	if err := t.walk(ctx, stateFd, config.StateDirName); err != nil {
		return err
	}
	if err := step("walked"); err != nil {
		return err
	}
	if err := t.settleShared(); err != nil {
		return err
	}
	markerRel := path.Join(config.StateDirName, TakeBackMarkerName)
	if !t.renew {
		fd, err := unix.Openat(t.markerFd, closedName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if err != nil {
			return t.pathError("create", path.Join(markerRel, closedName), err)
		}
		_ = unix.Close(fd)
		t.taken.Pending = true
		return syncFd(t.markerFd, t.path(markerRel))
	}
	if err := unix.Unlinkat(t.markerFd, closedName, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return t.pathError("remove", path.Join(markerRel, closedName), err)
	}
	if err := unix.Unlinkat(stateFd, TakeBackMarkerName, unix.AT_REMOVEDIR); err != nil {
		return t.pathError("remove", markerRel, err)
	}
	return syncFd(stateFd, t.path(config.StateDirName))
}

// mark makes the marker, or closes the one that is there and removes what a take-back that was cut off left in it: copies, and
// the file that says the directory was closed, unless the files are to be copied now. The state directory is closed by now, so
// what is made in it is the agent's.
func (t *takeBack) mark(stateFd int) error {
	rel := path.Join(config.StateDirName, TakeBackMarkerName)
	if err := unix.Mkdirat(stateFd, TakeBackMarkerName, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
		return t.pathError("mkdir", rel, err)
	}
	var st unix.Stat_t
	if err := unix.Fstatat(stateFd, TakeBackMarkerName, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return t.pathError("lstat", rel, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || ownerOfEntry(t.path(rel), st.Uid) != t.me || deviceOf(&st) != t.dev {
		return t.notTheMarker(rel)
	}
	fd, err := unix.Openat(stateFd, TakeBackMarkerName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return t.pathError("open", rel, err)
	}
	t.markerFd = fd
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		return t.pathError("stat", rel, err)
	}
	if opened.Dev != st.Dev || opened.Ino != st.Ino {
		return t.unsafe(rel, "changed while it was being looked at")
	}
	if err := unix.Fchmod(fd, 0o700); err != nil {
		return t.pathError("chmod", rel, err)
	}
	names, err := readNames(fd)
	if err != nil {
		return t.pathError("readdirent", rel, err)
	}
	for _, name := range names {
		if name == closedName && t.renew {
			continue
		}
		var entry unix.Stat_t
		if err := unix.Fstatat(fd, name, &entry, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return t.pathError("lstat", path.Join(rel, name), err)
		}
		if entry.Mode&unix.S_IFMT != unix.S_IFREG || ownerOfEntry(t.path(path.Join(rel, name)), entry.Uid) != t.me ||
			entry.Nlink != 1 {
			return t.notTheMarker(path.Join(rel, name))
		}
		if err := unix.Unlinkat(fd, name, 0); err != nil {
			return t.pathError("remove", path.Join(rel, name), err)
		}
	}
	if err := syncFd(fd, t.path(rel)); err != nil {
		return err
	}
	return syncFd(stateFd, t.path(config.StateDirName))
}

// walk goes through the directory dirFd, which is rel relative to the claim and closed already: it closes and goes into each
// directory in it, and closes, and when the files are to be copied outside the object store renews, each file.
func (t *takeBack) walk(ctx context.Context, dirFd int, rel string) error {
	names, err := readNames(dirFd)
	if err != nil {
		return t.pathError("readdirent", rel, err)
	}
	objects := path.Join(config.StateDirName, GitDirName, "objects")
	inObjects := rel == objects || strings.HasPrefix(rel, objects+"/")
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		entry := path.Join(rel, name)
		if rel == config.StateDirName && name == TakeBackMarkerName {
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstatat(dirFd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return t.pathError("lstat", entry, err)
		}
		if err := t.check(entry, &st); err != nil {
			return err
		}
		if st.Mode&unix.S_IFMT == unix.S_IFDIR {
			if err := t.walkDir(ctx, dirFd, name, entry, &st); err != nil {
				return err
			}
			continue
		}
		if err := t.file(dirFd, name, entry, &st, inObjects); err != nil {
			return err
		}
	}
	return syncFd(dirFd, t.path(rel))
}

// check refuses what a walk does not make: a link, a file that is not a regular file or a directory, one of another user, and
// one on another file system.
func (t *takeBack) check(rel string, st *unix.Stat_t) error {
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFLNK:
		return t.unsafe(rel, "is a link, and the agent does not follow links in its own directories")
	case unix.S_IFDIR, unix.S_IFREG:
	default:
		return t.unsafe(rel, "is not a file or a directory, and the agent makes only those in its own directories")
	}
	if owner := ownerOfEntry(t.path(rel), st.Uid); owner != t.me {
		return t.unsafe(rel, fmt.Sprintf("belongs to another user (uid %d, and the agent is uid %d), which a walk does not do, "+
			"so it cannot be trusted", owner, t.me))
	}
	if deviceOf(st) != t.dev {
		return t.unsafe(rel, "is on another file system than the state directory, and the agent makes no mount in it")
	}
	return nil
}

// walkDir opens the directory without following a link, checks that it is the one that was looked at, closes it and goes into
// it.
func (t *takeBack) walkDir(ctx context.Context, parentFd int, name, rel string, st *unix.Stat_t) error {
	fd, err := unix.Openat(parentFd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return t.pathError("open", rel, err)
	}
	defer func() { _ = unix.Close(fd) }()
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		return t.pathError("stat", rel, err)
	}
	if opened.Dev != st.Dev || opened.Ino != st.Ino {
		return t.unsafe(rel, "changed while it was being looked at")
	}
	if err := t.closeDir(fd, &opened, rel); err != nil {
		return err
	}
	if err := step("directory " + rel); err != nil {
		return err
	}
	return t.walk(ctx, fd, rel)
}

// closeDir removes what the group may do with a directory, and setgid.
func (t *takeBack) closeDir(fd int, st *unix.Stat_t, rel string) error {
	if err := unix.Fchmod(fd, permOf(st)&^groupBits); err != nil {
		return t.pathError("chmod", rel, err)
	}
	t.taken.Directories++
	return nil
}

// file closes a regular file to the group, and renews it when the files are to be copied and it is outside the object store. A
// file with another name is neither closed nor renewed until all its names are known: it could be a file of the application that
// was linked in, whose mode is not the agent's to change.
func (t *takeBack) file(dirFd int, name, rel string, st *unix.Stat_t, inObjects bool) error {
	key := inode{dev: deviceOf(st), ino: st.Ino}
	if s, seen := t.names[key]; seen {
		s.paths = append(s.paths, rel)
		// A name outside the object store is not one that Git makes for an object.
		s.inObjects = s.inObjects && inObjects
		return nil
	}
	if linksOf(st) > 1 && !inObjects {
		return t.share(key, st, rel, false, -1)
	}

	// O_NONBLOCK, so that a file that is not what it was looked at as is not waited on, and O_NOFOLLOW, so that no link is.
	fd, err := unix.Openat(dirFd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return t.pathError("open", rel, err)
	}
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		_ = unix.Close(fd)
		return t.pathError("stat", rel, err)
	}
	if opened.Dev != st.Dev || opened.Ino != st.Ino {
		_ = unix.Close(fd)
		return t.unsafe(rel, "changed while it was being looked at")
	}
	if linksOf(&opened) > 1 {
		return t.share(key, &opened, rel, inObjects, fd)
	}
	defer func() { _ = unix.Close(fd) }()

	if err := t.closeFile(fd, rel); err != nil {
		return err
	}
	if inObjects || !t.renew {
		return step("closed " + rel)
	}
	return t.renewFile(dirFd, name, rel, fd, &opened)
}

// share keeps track of a file with more than one name, and of fd, its handle, which it closes.
func (t *takeBack) share(key inode, st *unix.Stat_t, rel string, inObjects bool, fd int) error {
	if len(t.names) >= maxSharedFiles {
		if fd >= 0 {
			_ = unix.Close(fd)
		}
		return t.unsafe(rel, fmt.Sprintf("is one of more than %d files of the state directory with more than one name, "+
			"which a Git that was killed does not leave", maxSharedFiles))
	}
	t.names[key] = &shared{links: linksOf(st), ino: key.ino, paths: []string{rel}, inObjects: inObjects, fd: fd}
	return nil
}

// settleShared refuses a file with more than one name outside the object store, and one in it that has a name outside the state
// directory, and closes the others, whose names are all in the object store: a Git that was killed between linking an object to
// its name and removing its temporary name leaves two.
func (t *takeBack) settleShared() error {
	files := make([]*shared, 0, len(t.names))
	for _, s := range t.names {
		files = append(files, s)
	}
	slices.SortFunc(files, func(a, b *shared) int { return strings.Compare(a.paths[0], b.paths[0]) })
	for _, s := range files {
		if !s.inObjects || uint64(len(s.paths)) != s.links {
			return t.hardLink(s)
		}
		if err := t.closeFile(s.fd, s.paths[0]); err != nil {
			return err
		}
	}
	return nil
}

// hardLink is the refusal of a file with more than one name, which names the others that are in the state directory, and says how
// to find the ones that are not.
func (t *takeBack) hardLink(s *shared) error {
	others := make([]string, 0, len(s.paths)-1)
	for _, rel := range s.paths[1:] {
		others = append(others, t.path(rel))
	}
	var where []string
	if len(others) > 0 {
		where = append(where, "also "+strings.Join(others, " and "))
	}
	if outside := s.links - uint64(len(s.paths)); outside > 0 {
		where = append(where, fmt.Sprintf("%d outside the state directory, which find %s -xdev -inum %d lists",
			outside, t.layout.Root, s.ino))
	}
	why := "neither Git nor the agent makes one outside the object store"
	if s.inObjects {
		why = "Git makes a second name for an object only inside the object store"
	}
	return &UnsafeError{
		Path: t.path(s.paths[0]), Inside: true,
		Problem: fmt.Sprintf("has another name (a hard link): %s. %s, so a member of the group made it while the directory "+
			"was open, and the file cannot be trusted", strings.Join(where, ", and "), capitalized(why)),
		Remedy: "Remove the name that was planted, and keep the one that Git or the agent made: the config, HEAD, a ref, " +
			"an object or a file of the agent keeps its name in the state directory, and a file of the application its name " +
			"outside. The take-back goes on when the agent checks again",
	}
}

// capitalized is the text with its first letter in upper case.
func capitalized(text string) string {
	if text == "" {
		return text
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

// closeFile removes what the group may do with a file, and setgid.
func (t *takeBack) closeFile(fd int, rel string) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return t.pathError("stat", rel, err)
	}
	if err := unix.Fchmod(fd, permOf(&st)&^groupBits); err != nil {
		return t.pathError("chmod", rel, err)
	}
	t.taken.Files++
	return nil
}

// renewFile copies the file into a new file in the marker, under a short name of its own, with its mode closed to the group and
// its times, and puts the new file in the place of the old one by exchanging the two, so that the place is never empty, and then
// removes the old one, which is in the marker by then. When the file that it took the place of is not the one it copied, another
// writer replaced it in between, and it puts that one back. A file system that cannot exchange gets a rename.
func (t *takeBack) renewFile(dirFd int, name, rel string, oldFd int, st *unix.Stat_t) error {
	t.copies++
	copyName := strconv.Itoa(t.copies)
	copyRel := path.Join(config.StateDirName, TakeBackMarkerName, copyName)
	mode := permOf(st) &^ groupBits
	newFd, err := unix.Openat(t.markerFd, copyName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode)
	if err != nil {
		return t.pathError("create", copyRel, err)
	}
	err = copyInto(newFd, oldFd)
	if err == nil {
		err = unix.Fchmod(newFd, mode)
	}
	if err == nil {
		err = unix.UtimesNanoAt(t.markerFd, copyName, []unix.Timespec{st.Atim, st.Mtim}, unix.AT_SYMLINK_NOFOLLOW)
	}
	if err == nil {
		err = unix.Fsync(newFd)
	}
	if closeErr := unix.Close(newFd); err == nil {
		err = closeErr
	}
	if err != nil {
		return t.pathError("write", copyRel, err)
	}
	if err := step("aside " + rel); err != nil {
		return err
	}

	switch err := unix.Renameat2(t.markerFd, copyName, dirFd, name, unix.RENAME_EXCHANGE); {
	case errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP):
		if err := unix.Renameat(t.markerFd, copyName, dirFd, name); err != nil {
			return t.pathError("rename", rel, err)
		}
	case err != nil:
		return t.pathError("rename", rel, err)
	default:
		var replaced unix.Stat_t
		if err := unix.Fstatat(t.markerFd, copyName, &replaced, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return t.pathError("lstat", copyRel, err)
		}
		if replaced.Dev != st.Dev || replaced.Ino != st.Ino {
			// Another writer put a new file in the place between the copy and the exchange: its file is newer than the copy.
			if err := unix.Renameat2(t.markerFd, copyName, dirFd, name, unix.RENAME_EXCHANGE); err != nil {
				return t.pathError("rename", rel, err)
			}
		}
		if err := step("renewed " + rel); err != nil {
			return err
		}
		if err := unix.Unlinkat(t.markerFd, copyName, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return t.pathError("remove", copyRel, err)
		}
	}
	t.taken.Renewed++
	return nil
}

// copyInto copies what the file from has, from its start, into the file to. It reads and writes through the descriptors, which
// the caller closes.
func copyInto(to, from int) error {
	buf := make([]byte, 64<<10)
	for offset := int64(0); ; {
		n, err := unix.Pread(from, buf, offset)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		for written := 0; written < n; {
			m, err := unix.Write(to, buf[written:n])
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if err != nil {
				return err
			}
			written += m
		}
		offset += int64(n)
	}
}

// closeAll closes the handles that the take-back kept.
func (t *takeBack) closeAll() {
	for _, s := range t.names {
		if s.fd >= 0 {
			_ = unix.Close(s.fd)
		}
	}
	if t.markerFd >= 0 {
		_ = unix.Close(t.markerFd)
	}
}

// readNames returns the names in a directory, without . and .., in order.
func readNames(dirFd int) ([]string, error) {
	var names []string
	buf := make([]byte, 64<<10)
	if _, err := unix.Seek(dirFd, 0, 0); err != nil {
		return nil, err
	}
	for {
		n, err := unix.Getdents(dirFd, buf)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if n <= 0 {
			slices.Sort(names)
			return names, nil
		}
		_, _, names = unix.ParseDirent(buf[:n], -1, names)
	}
}

// syncFd syncs a directory, so that what was changed in it is not undone by a crash of the storage.
func syncFd(fd int, name string) error {
	if err := unix.Fsync(fd); err != nil {
		return &fs.PathError{Op: "fsync", Path: name, Err: err}
	}
	return nil
}

// path is the path of an entry by its path relative to the claim.
func (t *takeBack) path(rel string) string {
	return filepath.Join(t.layout.Root, filepath.FromSlash(rel))
}

// unsafe is the refusal of an entry inside the state directory.
func (t *takeBack) unsafe(rel, problem string) error {
	return &UnsafeError{Path: t.path(rel), Problem: problem, Inside: true}
}

// pathError is a failure of the volume on an entry.
func (t *takeBack) pathError(op, rel string, err error) error {
	return &fs.PathError{Op: op, Path: t.path(rel), Err: err}
}
