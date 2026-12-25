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

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/treebind/treebind/internal/agent/diskspace"
	"github.com/treebind/treebind/internal/agent/scan"
)

// batch is the most bytes of paths or ids that one Git command is given, well under what a system lets a command line hold.
const batch = 64 << 10

// room refuses a commit that the volume has no room for (docs/adr/0051). A commit is of all its changes or of none: a part of them
// can hold the removal of a rename without the new file, and leave the repository with neither. The scans give the changes again,
// so the commit is made once there is room. The refusal is an *Error with the reason InsufficientSpace. room is what the volume
// has, which a volume that cannot be asked has not, and is then not refused.
//
// It counts on the side of too little: a commit that it lets through and that does not fit is refused by the volume, which the
// commit says, and one that it refused would never be tried. So the bytes of a commit are not asked for, beside the reserve: Git
// compresses what it keeps, by as much as it finds only when it reads the file, and a file that compresses well would be refused
// on a volume that holds it. Its files are, since Git keeps each content as a file of its own until the repack: one for each
// regular file whose content Git does not have. That is looked up only when the changes do not fit as they are, so that a commit
// on a volume with room asks Git nothing more, and then for every file, in a few commands: the content of a file that was renamed,
// copied, or whose mode changed is not written again, however small.
func (c *Committer) room(ctx context.Context, changes []scan.Change, room diskspace.Room) error {
	lstat, done := c.o.Layout.LstatWorkTree()
	defer done()
	none := func(change scan.Change) bool {
		// A file that is left out for its size is written nowhere, and is not read for its content id either.
		if c.tooLarge(change) {
			return true
		}
		// A deletion, a directory and a link are counted as nothing: a link is a short content, which a file is kept for all the same,
		// and the reserve is for it. So is a path that cannot be looked at, as one behind a link out of the directory.
		info, err := lstat(change.Path)
		return err != nil || !info.Mode().IsRegular()
	}
	var need diskspace.Need
	for _, change := range changes {
		if !none(change) {
			need.Files++
		}
	}
	if !room.Fits(need) && room.Fits(diskspace.Need{}) {
		need.Files = c.unknown(ctx, slices.DeleteFunc(slices.Clone(changes), none))
	}
	if room.Fits(need) {
		return nil
	}
	shortfall := room.Shortfall(need)
	return &Error{Reason: ReasonInsufficientSpace, Err: shortfall,
		Message: "nothing was committed: " + shortfall.Error() + diskspace.NothingWritten + diskspace.Remedy}
}

// unknown is how many contents of the files Git does not have an object for: one file each for a commit to write, and one for two
// files with the same content. The id of a content is the one that it is staged with, by the attributes of its path. It is
// remembered for the file as the scan saw it, so that a commit that is refused at every scan does not read the same large file at
// each, and only whether Git has it is asked again, which reads no file: what a commit that the volume cut off wrote is had.
//
// A file whose id cannot be had, because it is gone or cannot be read, counts as nothing, and so does every file of a look for
// what Git has that fails: the commit says what is wrong with it.
func (c *Committer) unknown(ctx context.Context, files []scan.Change) int64 {
	remembered := make(map[scan.Seen]string, len(files))
	missing := map[string]bool{}
	var ask []scan.Change
	for _, file := range files {
		if id, asked := c.ids[file.Seen]; asked && file.Seen.Present {
			remembered[file.Seen], missing[id] = id, true
		} else {
			ask = append(ask, file)
		}
	}
	for _, group := range batches(ask, func(f scan.Change) string { return f.Path }) {
		ids := c.hash(ctx, group)
		if ids == nil {
			// One file that is gone or cannot be read fails the whole command: each is asked alone then, so that it alone counts as
			// nothing.
			ids = make([]string, len(group))
			for i, file := range group {
				if one := c.hash(ctx, []scan.Change{file}); one != nil {
					ids[i] = one[0]
				}
			}
		}
		for i, file := range group {
			if ids[i] == "" {
				continue
			}
			if missing[ids[i]] = true; file.Seen.Present {
				remembered[file.Seen] = ids[i]
			}
		}
	}
	// Only the files that are asked about now are remembered, so that what is remembered does not grow with every file that ever was.
	c.ids = remembered
	for _, group := range batches(slices.Sorted(maps.Keys(missing)), func(id string) string { return id }) {
		// rev-list names each of the objects that Git has, and leaves out the others.
		out, err := c.git.Run(ctx, append([]string{"rev-list", "--objects", "--no-walk", "--ignore-missing"}, group...)...)
		if err != nil {
			for _, id := range group {
				delete(missing, id)
			}
			continue
		}
		for line := range strings.Lines(string(out.Stdout)) {
			if id, _, _ := strings.Cut(strings.TrimSpace(line), " "); id != "" {
				delete(missing, id)
			}
		}
	}
	return int64(len(missing))
}

// hash is the ids that the files are staged with, one for each, or nil when Git cannot give them all.
func (c *Committer) hash(ctx context.Context, files []scan.Change) []string {
	args := make([]string, 0, 2+len(files))
	args = append(args, "hash-object", "--")
	for _, file := range files {
		args = append(args, file.Path)
	}
	out, err := c.git.Run(ctx, args...)
	ids := strings.Fields(string(out.Stdout))
	if err != nil || len(ids) != len(files) {
		return nil
	}
	return ids
}

// batches splits the items so that the words that name them in one command stay under batch bytes.
func batches[T any](items []T, word func(T) string) [][]T {
	var groups [][]T
	start, size := 0, 0
	for i, item := range items {
		if n := len(word(item)) + 1; i > start && size+n > batch {
			groups, start, size = append(groups, items[start:i]), i, 0
		}
		size += len(word(item)) + 1
	}
	if start < len(items) {
		groups = append(groups, items[start:])
	}
	return groups
}

const (
	// firstHold and lastHold are the first and the longest wait after a commit that a full volume refused, before the same changes
	// are tried again on a volume that has not gained the reserve. The wait doubles at each try that is refused again.
	firstHold = time.Minute
	lastHold  = 10 * time.Minute
)

// refusedTry is a commit that a full volume refused while it was written.
type refusedTry struct {
	// changes are the ones that were tried, as the scan saw them: paths, sizes and times.
	changes []scan.Change
	// free is what the volume had free before the try, and is not known when measured is false.
	free     int64
	measured bool
	// until is when the same changes are tried again on a volume that has not gained the reserve, and wait how long that was.
	until time.Time
	wait  time.Duration
	// failure is what the try failed with.
	failure *Error
}

// held refuses, with InsufficientSpace, the changes of a commit that a full volume refused while it was written, as long as they
// are the same and the volume has not gained the reserve beside what it had before that try, until a wait that grows has passed
// (docs/adr/0051). Such a try fills the volume for as long as it runs, also for the application, and with no bytes counted
// beforehand it would be made again at every scan. The wait is the second guard, for room that statfs does not show, as a quota
// that was raised. Other changes, as the ones of a file that was moved out of the directory, are tried at once.
func (c *Committer) held(changes []scan.Change, room diskspace.Room, measured bool) error {
	last := c.refused
	if last == nil {
		return nil
	}
	if !slices.Equal(last.changes, changes) {
		c.refused = nil
		return nil
	}
	gained := measured && last.measured && room.Free.Bytes >= last.free+diskspace.Reserve
	if gained || !c.now().Before(last.until) {
		return nil
	}
	again := "in " + last.until.Sub(c.now()).Round(time.Second).String()
	if last.measured {
		again = fmt.Sprintf("once the volume has %.1f MiB free, or %s", float64(last.free+diskspace.Reserve)/(1<<20), again)
	}
	return &Error{Reason: ReasonInsufficientSpace, Err: last.failure.Err,
		Message: last.failure.Message + "; a full volume refused the last try of these changes, which are tried again " + again}
}

// remember keeps a commit that a full volume refused while it was written, with what the volume had before the try, for held. A
// try of the same changes that is refused again waits twice as long.
func (c *Committer) remember(changes []scan.Change, room diskspace.Room, measured bool, failure *Error) {
	if failure.Reason != ReasonInsufficientSpace {
		c.refused = nil
		return
	}
	wait := firstHold
	if last := c.refused; last != nil && slices.Equal(last.changes, changes) {
		wait = min(2*last.wait, lastHold)
	}
	c.refused = &refusedTry{changes: slices.Clone(changes), free: room.Free.Bytes, measured: measured, until: c.now().Add(wait),
		wait: wait, failure: failure}
}

// now is the time of the clock of the options.
func (c *Committer) now() time.Time {
	if c.o.Now == nil {
		return time.Now()
	}
	return c.o.Now()
}
