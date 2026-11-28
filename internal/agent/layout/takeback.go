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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/mohanedmoh/treebind/internal/agent/config"
)

// TakeBackMarkerName is the file in the state directory that says that a take-back began and has not ended. A take-back that
// finds it goes through the whole state directory again, whatever the modes say (docs/adr/0045).
const TakeBackMarkerName = "taking-back"

// asideSuffix ends the name of the new file that a take-back writes beside a file before it puts it in the file's place. One that
// a take-back that was cut off left is removed by the next.
const asideSuffix = ".taking-back"

// walkedMode is the mode of a private directory of the agent, 0700, after a walk of the kubelet for an fsGroup: group read, write
// and search, and setgid (SetVolumeOwnership in pkg/volume/volume_linux.go of Kubernetes). A walk adds nothing for others and no
// sticky bit, so a directory with either is not one that a walk opened.
const walkedMode = unix.S_ISGID | 0o770

// groupBits are what the take-back removes from every file and directory: what chmod g-rwxs removes.
const groupBits = unix.S_ISGID | 0o070

// maxSharedObjects is how many files of the object store with more than one name a take-back keeps open until it has seen all
// their names. A Git that is killed between linking an object to its name and removing its temporary name leaves one of them,
// so a few are expected and many are not.
const maxSharedObjects = 256

// TakenBack says what a take-back did.
type TakenBack struct {
	// Group is the group that the state directory had, which is the fsGroup of the pod whose mount walked the claim.
	Group int
	// Directories and Files are how many were closed to the group, and Renewed how many of the files were copied into new files,
	// which a handle that was opened before cannot write to.
	Directories, Files, Renewed int
}

// String says what was done, for the message of the check.
func (t TakenBack) String() string {
	return fmt.Sprintf("the agent took back %s, which a walk for an fsGroup had opened to group %d: it closed %d directories "+
		"and %d files to the group again and copied %d of the files into new ones", config.StateDirName, t.Group,
		t.Directories, t.Files, t.Renewed)
}

// Test hooks, replaced only by tests.
var (
	// takeBackStep is called after each step of a take-back. An error from it ends the take-back there, as a kill would.
	takeBackStep func(step string) error
	// ownerOfEntry returns the owner of an entry inside the state directory.
	ownerOfEntry = func(_ string, uid uint32) uint32 { return uid }
)

// TakeBack closes the state directory again when a walk of the kubelet for an fsGroup opened it to a group, and returns what it
// did, or nil when there was nothing to take back (docs/adr/0045).
//
// It acts only on a state directory that is the agent's and that a walk opened: the state directory, the Git directory and the
// directory of the lock are real directories of the agent's user, each either private or with the mode that a walk gives a private
// one (02770), and at least one with that mode, or the marker of a take-back that was cut off is there. Anything else is left as it
// is, for Prepare to refuse as it always did.
//
// It closes the state directory first, so that no member of the group can open anything in it by its path from then on, and
// writes the marker. Then it goes through everything in it, without following a link, and refuses, with an *UnsafeError, what a
// walk does not make: a link, a file that is not a regular file or a directory, one of another user or on another file system, and
// a file with another name, a hard link, outside the object store, or outside the state directory for one in the object store.
// It closes each directory before it looks into it and each file to the group, and copies every file outside the object store
// into a new file with the same content, mode and times, which it puts in the place of the old one: a handle that a member of the
// group opened for writing while the directory was open keeps writing to the old file. The objects are not copied: they are
// what the repository is, and can be large. Once all is done it removes the marker.
//
// It checks the modes and the links and not what is in the files: the content check of the Git directory comes after it
// (docs/adr/0019). A take-back that was refused, or cut off, leaves the marker, and the next one goes through everything again.
func (l Layout) TakeBack() (*TakenBack, error) {
	rootFd, err := unix.Open(l.Root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: l.Root, Err: err}
	}
	defer func() { _ = unix.Close(rootFd) }()

	var state unix.Stat_t
	if err := unix.Fstatat(rootFd, config.StateDirName, &state, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, nil
		}
		return nil, &fs.PathError{Op: "lstat", Path: l.StateDir, Err: err}
	}
	me := uint32(effectiveUID())
	if !ownPrivateOrWalked(&state, me) {
		return nil, nil
	}
	stateFd, err := unix.Openat(rootFd, config.StateDirName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		// A link that was put in its place since it was looked at, or a directory that may not be read: Prepare says which.
		return nil, nil
	}
	defer func() { _ = unix.Close(stateFd) }()
	var opened unix.Stat_t
	if err := unix.Fstat(stateFd, &opened); err != nil || opened.Dev != state.Dev || opened.Ino != state.Ino {
		return nil, nil
	}

	walked := state.Mode&^unix.S_IFMT == walkedMode
	for _, name := range []string{GitDirName, LockDirName} {
		var dir unix.Stat_t
		switch err := unix.Fstatat(stateFd, name, &dir, unix.AT_SYMLINK_NOFOLLOW); {
		case errors.Is(err, unix.ENOENT):
			continue
		case err != nil:
			return nil, &fs.PathError{Op: "lstat", Path: filepath.Join(l.StateDir, name), Err: err}
		case !ownPrivateOrWalked(&dir, me):
			return nil, nil
		case dir.Mode&^unix.S_IFMT == walkedMode:
			walked = true
		}
	}
	var marker unix.Stat_t
	markerErr := unix.Fstatat(stateFd, TakeBackMarkerName, &marker, unix.AT_SYMLINK_NOFOLLOW)
	if !walked && markerErr != nil {
		return nil, nil
	}

	t := &takeBack{layout: l, me: me, dev: opened.Dev, taken: TakenBack{Group: int(opened.Gid)},
		names: map[inode]*shared{}}
	defer t.closeShared()
	if err := t.run(stateFd, &opened); err != nil {
		return nil, err
	}
	return &t.taken, nil
}

// ownPrivateOrWalked reports whether the file is a directory of the user, private or with the mode that a walk gives a private
// one.
func ownPrivateOrWalked(st *unix.Stat_t, me uint32) bool {
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Uid != me {
		return false
	}
	perm := st.Mode &^ unix.S_IFMT
	return perm == walkedMode || perm&^unix.S_ISGID == 0o700
}

// inode is a file, by its device and number.
type inode struct{ dev, ino uint64 }

// shared is a file of the object store that has more than one name: how many it has, how many were found in the state
// directory, one of them, and a handle to close it with once all are found.
type shared struct {
	links, found uint64
	path         string
	fd           int
}

// takeBack is one take-back.
type takeBack struct {
	layout Layout
	me     uint32
	dev    uint64
	taken  TakenBack
	names  map[inode]*shared
}

// step calls the hook of the tests.
func step(name string) error {
	if takeBackStep == nil {
		return nil
	}
	return takeBackStep(name)
}

// run closes the state directory, marks it, goes through it, and removes the mark.
func (t *takeBack) run(stateFd int, st *unix.Stat_t) error {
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
	if err := t.walk(stateFd, config.StateDirName); err != nil {
		return err
	}
	if err := step("walked"); err != nil {
		return err
	}
	for _, s := range t.names {
		if s.found != s.links {
			return t.unsafe(s.path, "has another name outside the state directory (a hard link), which a member of the group "+
				"could have made while the walk had opened the directory, so it cannot be trusted")
		}
		if err := t.closeFile(s.fd, s.path); err != nil {
			return err
		}
	}
	if err := unix.Unlinkat(stateFd, TakeBackMarkerName, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return t.pathError("remove", path.Join(config.StateDirName, TakeBackMarkerName), err)
	}
	return syncFd(stateFd, t.path(config.StateDirName))
}

// mark writes the marker, as a new file, so that a take-back that is cut off from here on is finished by the next. The
// directory is closed by now, so the file is the agent's.
func (t *takeBack) mark(stateFd int) error {
	rel := path.Join(config.StateDirName, TakeBackMarkerName)
	if err := unix.Unlinkat(stateFd, TakeBackMarkerName, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return t.pathError("remove", rel, err)
	}
	fd, err := unix.Openat(stateFd, TakeBackMarkerName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return t.pathError("create", rel, err)
	}
	err = unix.Fsync(fd)
	if closeErr := unix.Close(fd); err == nil {
		err = closeErr
	}
	if err != nil {
		return t.pathError("write", rel, err)
	}
	return syncFd(stateFd, t.path(config.StateDirName))
}

// walk goes through the directory dirFd, which is rel relative to the claim and closed already: it closes and goes into each
// directory in it, and closes, and outside the object store renews, each file.
func (t *takeBack) walk(dirFd int, rel string) error {
	names, err := readNames(dirFd)
	if err != nil {
		return t.pathError("readdirent", rel, err)
	}
	inObjects := rel == path.Join(config.StateDirName, GitDirName, "objects") ||
		strings.HasPrefix(rel, path.Join(config.StateDirName, GitDirName, "objects")+"/")
	for _, name := range names {
		entry := path.Join(rel, name)
		if rel == config.StateDirName && name == TakeBackMarkerName {
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstatat(dirFd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if errors.Is(err, unix.ENOENT) {
				// Removed by this take-back: what a cut-off one left aside.
				continue
			}
			return t.pathError("lstat", entry, err)
		}
		if err := t.check(entry, &st); err != nil {
			return err
		}
		if st.Mode&unix.S_IFMT == unix.S_IFDIR {
			if err := t.walkDir(dirFd, name, entry, &st); err != nil {
				return err
			}
			continue
		}
		if strings.HasSuffix(name, asideSuffix) && !inObjects {
			// The new file of a renewal that was cut off, or the old one that it replaced. The file itself is renewed again.
			if err := unix.Unlinkat(dirFd, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
				return t.pathError("remove", entry, err)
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
	if st.Dev != t.dev {
		return t.unsafe(rel, "is on another file system than the state directory, and the agent makes no mount in it")
	}
	return nil
}

// walkDir opens the directory without following a link, checks that it is the one that was looked at, closes it and goes into
// it.
func (t *takeBack) walkDir(parentFd int, name, rel string, st *unix.Stat_t) error {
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
	return t.walk(fd, rel)
}

// closeDir removes what the group may do with a directory, and setgid.
func (t *takeBack) closeDir(fd int, st *unix.Stat_t, rel string) error {
	if err := unix.Fchmod(fd, (st.Mode&^unix.S_IFMT)&^groupBits); err != nil {
		return t.pathError("chmod", rel, err)
	}
	t.taken.Directories++
	return nil
}

// file closes a regular file to the group, and renews it when it is outside the object store. One that has another name is
// refused outside the object store, where neither Git nor the agent makes one, and kept open in it until all its names are found.
func (t *takeBack) file(dirFd int, name, rel string, st *unix.Stat_t, inObjects bool) error {
	if st.Nlink > 1 && !inObjects {
		return t.unsafe(rel, "has another name (a hard link), which neither Git nor the agent makes outside the object store, "+
			"so it cannot be trusted")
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

	if inObjects && opened.Nlink > 1 {
		key := inode{dev: opened.Dev, ino: opened.Ino}
		s, seen := t.names[key]
		if !seen {
			if len(t.names) >= maxSharedObjects {
				_ = unix.Close(fd)
				return t.unsafe(rel, fmt.Sprintf("is one of more than %d files of the object store with more than one name, "+
					"which a Git that was killed does not leave", maxSharedObjects))
			}
			t.names[key] = &shared{links: opened.Nlink, found: 1, path: rel, fd: fd}
			return nil
		}
		s.found++
		_ = unix.Close(fd)
		return nil
	}
	defer func() { _ = unix.Close(fd) }()

	if inObjects {
		if err := t.closeFile(fd, rel); err != nil {
			return err
		}
		return step("closed " + rel)
	}
	return t.renew(dirFd, name, rel, fd, &opened)
}

// closeFile removes what the group may do with a file, and setgid.
func (t *takeBack) closeFile(fd int, rel string) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return t.pathError("stat", rel, err)
	}
	if err := unix.Fchmod(fd, (st.Mode&^unix.S_IFMT)&^groupBits); err != nil {
		return t.pathError("chmod", rel, err)
	}
	t.taken.Files++
	return nil
}

// renew copies the file into a new file beside it, with its mode closed to the group and its times, and puts the new file in its
// place by exchanging the two, so that the place is never empty. When the file that it took the place of is not the one it
// copied, another writer replaced it in between, and it puts that one back. A file system that cannot exchange gets a rename.
func (t *takeBack) renew(dirFd int, name, rel string, oldFd int, st *unix.Stat_t) error {
	aside := name + asideSuffix
	if err := unix.Unlinkat(dirFd, aside, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return t.pathError("remove", rel+asideSuffix, err)
	}
	mode := (st.Mode &^ unix.S_IFMT) &^ groupBits
	newFd, err := unix.Openat(dirFd, aside, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode)
	if err != nil {
		return t.pathError("create", rel+asideSuffix, err)
	}
	err = copyInto(newFd, oldFd)
	if err == nil {
		err = unix.Fchmod(newFd, mode)
	}
	if err == nil {
		err = unix.UtimesNanoAt(dirFd, aside, []unix.Timespec{st.Atim, st.Mtim}, unix.AT_SYMLINK_NOFOLLOW)
	}
	if err == nil {
		err = unix.Fsync(newFd)
	}
	if closeErr := unix.Close(newFd); err == nil {
		err = closeErr
	}
	if err != nil {
		return t.pathError("write", rel+asideSuffix, err)
	}
	if err := step("aside " + rel); err != nil {
		return err
	}

	switch err := unix.Renameat2(dirFd, aside, dirFd, name, unix.RENAME_EXCHANGE); {
	case errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP):
		if err := unix.Renameat(dirFd, aside, dirFd, name); err != nil {
			return t.pathError("rename", rel, err)
		}
	case err != nil:
		return t.pathError("rename", rel, err)
	default:
		var replaced unix.Stat_t
		if err := unix.Fstatat(dirFd, aside, &replaced, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return t.pathError("lstat", rel+asideSuffix, err)
		}
		if replaced.Dev != st.Dev || replaced.Ino != st.Ino {
			// Another writer put a new file in the place between the copy and the exchange: its file is newer than the copy.
			if err := unix.Renameat2(dirFd, aside, dirFd, name, unix.RENAME_EXCHANGE); err != nil {
				return t.pathError("rename", rel, err)
			}
		}
		if err := step("renewed " + rel); err != nil {
			return err
		}
		if err := unix.Unlinkat(dirFd, aside, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return t.pathError("remove", rel+asideSuffix, err)
		}
	}
	t.taken.Files++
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

// closeShared closes the handles of the files of the object store with more than one name.
func (t *takeBack) closeShared() {
	for _, s := range t.names {
		_ = unix.Close(s.fd)
	}
}

// readNames returns the names in a directory, without . and ..
func readNames(dirFd int) ([]string, error) {
	dup, err := unix.Dup(dirFd)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(dup), "")
	defer func() { _ = dir.Close() }()
	if _, err := unix.Seek(dup, 0, io.SeekStart); err != nil {
		return nil, err
	}
	return dir.Readdirnames(-1)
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
