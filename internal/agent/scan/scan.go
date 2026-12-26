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

// Package scan finds what the application changed in the synced directory since the commit the
// checkout is at, and keeps the files that the agent may sync (FR-3, docs/adr/0022).
//
// A scan is one git status through the Runner, whose list goes through the filter of package paths.
// It only reads: the Runner turns off the optional locks of Git (GIT_OPTIONAL_LOCKS=0), so that a
// scan does not refresh the index and write it back. Only while the agent holds the writer lock it may:
// files that only got another date would be read again at every scan otherwise.
//
// A scan is the whole truth about the directory and the events of the file system are not: an event can
// be missed, on a network file system for another client's writes, and a scan never is. What a scan sees
// of each file is kept with it, so that the next scan can tell a file that was written again from one that
// was not.
package scan

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/treebind/treebind/internal/agent/checkout"
	"github.com/treebind/treebind/internal/agent/git"
	"github.com/treebind/treebind/internal/agent/layout"
	"github.com/treebind/treebind/internal/agent/paths"
)

// ReasonScanFailed is the reason of a scan that could not be done. A Git directory that holds more than
// the agent put there is the reason of the checkout for that, as it is for a pull.
const ReasonScanFailed = "ScanFailed"

// Kind says what a change is, against the commit the checkout is at.
type Kind string

const (
	// Added is a file that the commit does not have and the directory does.
	Added Kind = "Added"
	// Modified is a file that both have, with other content or another mode.
	Modified Kind = "Modified"
	// Deleted is a file that the commit has and the directory does not.
	Deleted Kind = "Deleted"
	// TypeChanged is a file that both have as another kind of file: a regular file and a link.
	TypeChanged Kind = "TypeChanged"
)

// Seen is what a scan saw of a file when it looked at it. Two scans that see the same thing saw a file
// that was not written between them. The change time and the inode are in it besides the size and the
// modification time, because a program can set the modification time back, as rsync -t does, and
// cannot set the change time.
//
// Only the same volume's own times are compared with one another, between scans. A time that a file
// server reports is never compared with the agent's clock.
type Seen struct {
	// Present is false for a file that is not there.
	Present bool
	// Mode is the type and the permission bits. A link is seen as a link and is not followed.
	Mode fs.FileMode
	// Size is the length in bytes.
	Size int64
	// ModTime and ChangeTime are the modification and the change times, in nanoseconds.
	ModTime, ChangeTime int64
	// Inode is the number of the file, which a file that is replaced by another does not keep.
	Inode uint64
}

// Change is a file of the directory that differs from the commit the checkout is at, and that the filter
// keeps.
type Change struct {
	// Path is relative to the synced directory, with slashes, as Git writes it.
	Path string
	Kind Kind
	// Seen is what the scan saw of the file after Git listed it.
	Seen Seen
}

// Result is what a scan found.
type Result struct {
	// Changes are the files that the filter keeps, sorted by path.
	Changes []Change
	// Left counts the changes that the filter leaves out, by the rule that does. It is nil when there
	// are none. They are not synced and are not changes of the Treebind, and the count is for the log.
	Left map[paths.Reason]int
	// InUse are the databases whose changes are not committed because they are in use, sorted by path. They are the
	// ones of which a file is listed, the database or one beside it.
	InUse []Database
}

// Database is a SQLite database that is in use.
type Database struct {
	// Path is the database file, and Beside the file that says it is in use. Both are relative to the synced
	// directory, with slashes.
	Path, Beside string
}

// Error is a scan that could not be done.
type Error struct {
	// Reason is a stable reason in the sense of docs/adr/0004.
	Reason string
	// Message says what is wrong and what to do about it, for people.
	Message string
	// Err is the error underneath, which may be nil.
	Err error
}

func (e *Error) Error() string { return e.Message }

// Unwrap returns the error underneath.
func (e *Error) Unwrap() error { return e.Err }

// Options say where to scan and which files count.
type Options struct {
	// Layout is where the checkout is.
	Layout layout.Layout
	// Git are the settings of the Runner. The directories and the look at the Git directory are taken
	// from Layout.
	Git git.Options
	// Filter says which files are synced. It is required.
	Filter *paths.Filter
	// Fence says whether the agent still holds the writer lock. With one, a scan may have Git write the index back, so that files that
	// only got another date are not read again at every scan. Without one a scan only reads.
	Fence func(ctx context.Context) error
}

// After scansThatWrite in a row that wrote the index back, none does for refreshPause. Git writes it only when it found something to write,
// and a file with a date in the future is that at every scan.
const (
	scansThatWrite = 5
	refreshPause   = 10 * time.Minute
)

// Scanner scans one checkout, one scan at a time.
type Scanner struct {
	o    Options
	git  *git.Runner
	args []string
	// refreshing is git for a scan that may write the index back, wrote is how many in a row did, and none does before pause.
	refreshing *git.Runner
	wrote      int
	pause      time.Time
	now        func() time.Time
	// lstat looks at a file. It is os.Lstat, and a test gives another to fail.
	lstat func(name string) (fs.FileInfo, error)
}

// New returns a Scanner. It refuses what cannot work: no filter.
func New(o Options) (*Scanner, error) {
	if o.Filter == nil {
		return nil, errors.New("scan: there is no filter to say which files are synced")
	}
	runner, err := git.New(checkout.RunnerOptions(o.Layout, o.Git))
	if err != nil {
		return nil, fmt.Errorf("scan: Git cannot be set up: %w", err)
	}
	writing := checkout.RunnerOptions(o.Layout, o.Git)
	writing.RefreshIndex = true
	refreshing, err := git.New(writing)
	if err != nil {
		return nil, fmt.Errorf("scan: Git cannot be set up: %w", err)
	}
	return &Scanner{o: o, git: runner, refreshing: refreshing, now: time.Now, args: arguments(o.Layout), lstat: os.Lstat}, nil
}

// status lists the changes, and may have Git write the index back.
func (s *Scanner) status(ctx context.Context, each func(record string) error) error {
	if s.o.Fence == nil || s.now().Before(s.pause) || s.o.Fence(ctx) != nil {
		return s.git.Each(ctx, each, s.args...)
	}
	index := filepath.Join(s.o.Layout.GitDir, "index")
	before, _ := os.Stat(index)
	listed := false
	err := s.refreshing.Each(ctx, func(record string) error {
		listed = true
		return each(record)
	}, s.args...)
	if ended := (*git.Error)(nil); errors.As(err, &ended) && ended.ExitCode > 0 && !listed {
		// Git ends so, and before it lists anything, when it cannot write the index, as on a volume that is full.
		s.wrote, s.pause = 0, s.now().Add(refreshPause)
		return s.git.Each(ctx, each, s.args...)
	}
	after, _ := os.Stat(index)
	// Git puts a new file in the place of the index.
	wrote := before != nil && after != nil && !os.SameFile(before, after)
	if !wrote {
		s.wrote = 0
	} else if s.wrote++; s.wrote == scansThatWrite {
		s.wrote, s.pause = 0, s.now().Add(refreshPause)
	}
	return err
}

// statusArgs ask for every file that differs from the commit, one by one: --untracked-files=all lists the
// files of a directory that is new and not the directory, and --no-renames lists a file that moved as one
// removed and one added, which is what a commit of the files by name stages.
var statusArgs = []string{"status", "--porcelain=v2", "-z", "--untracked-files=all", "--no-renames"}

// arguments returns the arguments of git for a scan of the layout. When the state directory is in the
// work tree, which it is when the whole claim is synced, Git would list every file of the Git directory
// as an untracked file at every scan, thousands of lines that the filter then leaves out, so the
// directory is excluded from the walk. So is a file of the writable check of the volume at the top,
// which the filter leaves out too: one that an agent of the claim left when it was killed would
// otherwise be counted as left out at every scan. The glob does not match a '/', so a file of that
// name deeper in the directory is listed.
func arguments(l layout.Layout) []string {
	args := slices.Clone(statusArgs)
	if state := l.NeverSynced(); state != "" {
		args = append(args, "--", ":(exclude,top,literal)"+state, ":(exclude,top,glob)"+paths.PreflightFilePrefix+"*")
	}
	return args
}

// modeAbsent is the mode that status gives for a file that is not there.
const modeAbsent = "000000"

// entry is a change as Git lists it.
type entry struct {
	path string
	kind Kind
}

// list returns the changes that Git lists and the filter keeps, and counts in the result the ones that it leaves out. It holds
// no more than that of what Git writes, which for a file that changed is three hashes and modes beside its path. The names
// that it holds are bounded, as the output of a command is.
func (s *Scanner) list(ctx context.Context, observer *Observer, result *Result) ([]entry, error) {
	var listed []entry
	// unmerged counts the paths that a merge left, and shown are the first of them.
	var unmerged int
	var shown []string
	var size int64
	err := s.status(ctx, func(record string) error {
		path, kind, ok, merged := parseEntry(record)
		if merged {
			if unmerged++; unmerged <= maxNamed {
				shown = append(shown, path)
			}
			return nil
		}
		if !ok {
			return nil
		}
		if reason := s.o.Filter.Reason(path); reason != paths.Synced {
			result.leave(reason)
			return nil
		}
		if size += int64(len(path)) + 1; size > s.git.MaxOutput() {
			return git.ErrOutputLimit
		}
		// The record is not kept for the path in it.
		listed = append(listed, entry{path: strings.Clone(path), kind: kind})
		return nil
	})
	if err != nil {
		return nil, s.fail("the changes of the directory cannot be listed: %v", err)
	}
	if unmerged > 0 {
		return nil, s.fail("%d paths are unmerged, which a merge that was not finished leaves: %s. The agent does not "+
			"guess which side is meant; finish or abort the merge in the Git directory of the checkout", unmerged, named(shown, unmerged))
	}
	if s.o.Git.IgnoreCase {
		return s.asInIndex(ctx, listed, observer, result)
	}
	return listed, nil
}

// asInIndex gives the added files the names that the index has for the directories that they are in, for a volume that folds
// case. An application can call dir what the branch has as Dir, which is one directory there, and Git lists a file that is new in
// it as dir/new.txt: by that name it would be in a second directory of the branch, which this volume cannot hold beside the first
// (docs/adr/0079). A file that the index has under another name than Git lists it by is not new: Git folds the letters of ASCII
// only, and the volume folds others too. The filter is asked again about a name that is given here. A file that is a second one on
// the volume is left out: a branch with both names could not be checked out there.
func (s *Scanner) asInIndex(ctx context.Context, listed []entry, observer *Observer, result *Result) ([]entry, error) {
	var added []string
	for _, change := range listed {
		if change.kind == Added {
			added = append(added, change.path)
		}
	}
	if len(added) == 0 {
		return listed, nil
	}
	spelled, err := paths.SpelledIn(func(each func(string) error) error { return s.git.Each(ctx, each, "ls-files", "-z") }, added)
	if err != nil {
		return nil, s.fail("the files of the branch cannot be listed, to find the directories of the new files: %v", err)
	}
	kept := listed[:0]
	for _, change := range listed {
		if change.kind == Added {
			as := spelled[0]
			spelled = spelled[1:]
			if as.Name != change.path {
				one, err := observer.oneFile(change.path, as.Name)
				if err != nil {
					return nil, s.fail("%s cannot be looked at: %v", change.path, err)
				}
				if one && as.File {
					continue
				}
				reason := paths.CaseCollision
				if one {
					reason = s.o.Filter.Reason(as.Name)
				}
				if reason != paths.Synced {
					result.leave(reason)
					continue
				}
				change.path = as.Name
			}
		}
		kept = append(kept, change)
	}
	return kept, nil
}

// Scan lists the changes of the directory. A scan that could not be done is an *Error.
func (s *Scanner) Scan(ctx context.Context) (Result, error) {
	var result Result
	observer := NewObserver(s.o.Layout.WorkTree)
	observer.lstat = s.lstat
	listed, err := s.list(ctx, observer, &result)
	if err != nil {
		return Result{}, err
	}
	root, err := os.OpenRoot(s.o.Layout.WorkTree)
	if err != nil {
		return Result{}, s.fail("the directory cannot be opened: %v", err)
	}
	defer func() { _ = root.Close() }()
	inUse := map[string]string{}
	result.Changes = make([]Change, 0, len(listed))
	for _, change := range listed {
		path, kind := change.path, change.kind
		seen, err := observer.Observe(path)
		if err != nil {
			return Result{}, s.fail("%s cannot be looked at: %v", path, err)
		}
		// A file or a link that is a directory now, and is still listed, is a repository of its own, which Git would stage
		// as a submodule. It is left out as one that is untracked is.
		if kind == TypeChanged && seen.Mode.IsDir() {
			result.leave(paths.NestedRepository)
			continue
		}
		// A removal is a change whatever the file was: nothing of it is read.
		if kind != Deleted && seen.Mode.IsRegular() && seen.Present {
			reason, database, err := LookDatabase(root, path)
			if err != nil {
				return Result{}, s.fail("%s cannot be looked at: %v", path, err)
			}
			if database.Beside != "" {
				inUse[database.Path] = database.Beside
			}
			if reason != paths.Synced {
				result.leave(reason)
				continue
			}
		}
		result.Changes = append(result.Changes, Change{Path: path, Kind: kind, Seen: seen})
	}
	slices.SortFunc(result.Changes, func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	for _, database := range slices.Sorted(maps.Keys(inUse)) {
		result.InUse = append(result.InUse, Database{Path: database, Beside: inUse[database]})
	}
	return result, nil
}

// Has reports whether the path is one of the changes, which are in the order of their paths.
func (r Result) Has(path string) bool {
	_, found := slices.BinarySearchFunc(r.Changes, path, func(change Change, path string) int { return strings.Compare(change.Path, path) })
	return found
}

// leave counts a change that is left out.
func (r *Result) leave(reason paths.Reason) {
	if r.Left == nil {
		r.Left = map[paths.Reason]int{}
	}
	r.Left[reason]++
}

// parseEntry reads one entry of git status --porcelain=v2 -z. ok is false for an entry that is not a change
// of a file: a header, an ignored file, or a file that is in neither the commit nor the directory, which is
// what is left of one that was staged and then removed. merged is true for an unmerged path.
func parseEntry(entry string) (path string, kind Kind, ok, merged bool) {
	switch {
	case strings.HasPrefix(entry, "? "):
		return entry[2:], Added, true, false
	case strings.HasPrefix(entry, "u "):
		// u <XY> <sub> <m1> <m2> <m3> <mW> <h1> <h2> <h3> <path>
		if fields := strings.SplitN(entry, " ", 11); len(fields) == 11 {
			return fields[10], "", false, true
		}
	case strings.HasPrefix(entry, "1 "):
		// 1 <XY> <sub> <mH> <mI> <mW> <hH> <hI> <path>. The path is the rest, and can hold spaces.
		if fields := strings.SplitN(entry, " ", 9); len(fields) == 9 {
			kind, ok = kindOf(fields[3], fields[5])
			return fields[8], kind, ok, false
		}
	}
	return "", "", false, false
}

// kindOf says what a change is from the mode of the file in the commit and in the directory.
func kindOf(inCommit, inDirectory string) (Kind, bool) {
	switch {
	case inCommit == modeAbsent && inDirectory == modeAbsent:
		return "", false
	case inCommit == modeAbsent:
		return Added, true
	case inDirectory == modeAbsent:
		return Deleted, true
	case inCommit[:3] != inDirectory[:3]:
		// The first three digits of the octal mode are the type: 100 a file, 120 a link, 160 a repository.
		return TypeChanged, true
	}
	return Modified, true
}

// Observer looks at files of a work tree as a scan does, so that what is seen later can be compared with what a scan saw.
// It looks at each directory on the way to the files once, so a look at many files of one directory is not a look at the
// directory for each. It is for one scan or one commit: what it remembers of a directory is not looked at again.
type Observer struct {
	workTree string
	// lstat looks at a file. It is os.Lstat, and a test gives another.
	lstat func(name string) (fs.FileInfo, error)
	// dirs says, for a directory that was looked at, what it is: ok is a directory, link is a link, and gone is not there.
	dirs map[string]dirState
}

type dirState int

const (
	dirOK dirState = iota
	dirLink
	dirGone
)

// NewObserver returns an Observer of a work tree.
func NewObserver(workTree string) *Observer {
	return &Observer{workTree: workTree, lstat: os.Lstat, dirs: map[string]dirState{}}
}

// Observe looks at a file as Git listed it, without following a link, the file or a directory on the way to it. A file
// that is not there, or whose directory is not or is a link now, is seen absent. The path is one that a scan lists.
func (o *Observer) Observe(path string) (Seen, error) {
	beyond, err := o.BeyondLink(path)
	if err != nil || beyond {
		return Seen{}, err
	}
	info, err := o.lstat(filepath.Join(o.workTree, filepath.FromSlash(path)))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return Seen{}, nil
	}
	if err != nil {
		return Seen{}, err
	}
	seen := Seen{Present: true, Mode: info.Mode(), Size: info.Size(), ModTime: info.ModTime().UnixNano()}
	seen.ChangeTime, seen.Inode = identityOf(info)
	return seen, nil
}

// oneFile reports whether a file that Git lists and a name that differs from its own only in case are of one file here. The volume was
// measured with letters of ASCII, which it folds. Which others it folds only the volume can say. A file that is gone is no second one.
func (o *Observer) oneFile(listed, other string) (bool, error) {
	if paths.SameInASCII(listed, other) {
		return true, nil
	}
	seen, err := o.Observe(listed)
	if err != nil || !seen.Present {
		return true, err
	}
	same, err := o.Observe(other)
	return same.Present && same.Inode == seen.Inode, err
}

// BeyondLink reports whether a directory on the way to the path is a link. Git takes nothing behind a link for a file
// of the work tree, and the agent does not follow it, wherever it leads.
func (o *Observer) BeyondLink(path string) (bool, error) {
	for i, c := range []byte(path) {
		if c != '/' {
			continue
		}
		switch state, err := o.dir(path[:i]); {
		case err != nil:
			return false, err
		case state == dirGone:
			return false, nil
		case state == dirLink:
			return true, nil
		}
	}
	return false, nil
}

// dir says what a directory on the way is, and looks at it the first time only.
func (o *Observer) dir(name string) (dirState, error) {
	if state, ok := o.dirs[name]; ok {
		return state, nil
	}
	info, err := o.lstat(filepath.Join(o.workTree, filepath.FromSlash(name)))
	state := dirOK
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		state = dirGone
	case err != nil:
		return dirOK, err
	case info.Mode()&fs.ModeSymlink != 0:
		state = dirLink
	}
	o.dirs[name] = state
	return state, nil
}

// Observe looks at one file of a work tree. A caller that looks at many makes an Observer.
func Observe(workTree, path string) (Seen, error) { return NewObserver(workTree).Observe(path) }

// BeyondLink is Observer.BeyondLink for one path.
func BeyondLink(workTree, path string) (bool, error) { return NewObserver(workTree).BeyondLink(path) }

// maxNamed is how many paths a message names.
const maxNamed = 3

// named lists the paths that are shown of count, for a message.
func named(shown []string, count int) string {
	text := strings.Join(shown, ", ")
	if count > len(shown) {
		text += fmt.Sprintf(" and %d more", count-len(shown))
	}
	return text
}

// fail returns an *Error. The last of the arguments that is an error is the one underneath. A refusal to
// run Git against a Git directory that holds more than the agent put there is the error of the checkout for
// that, because what to do about it is the same.
func (s *Scanner) fail(format string, args ...any) *Error {
	e := &Error{Reason: ReasonScanFailed, Message: fmt.Sprintf(format, args...)}
	for _, arg := range args {
		if err, ok := arg.(error); ok {
			e.Err = err
		}
	}
	if refusal, ok := checkout.Refusal(e.Err); ok {
		return &Error{Reason: refusal.Reason, Message: refusal.Message, Err: refusal.Err}
	}
	if errors.Is(e.Err, git.ErrOutputLimit) {
		e.Message = "the directory has so many changes that Treebind cannot list them at once" + checkout.ListHint
	}
	// What to do about a Git that was killed for memory, which says nothing for any other error.
	e.Message += checkout.MemoryHint(e.Err)
	return e
}
