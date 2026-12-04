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

package preflight

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"

	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
	"github.com/mohanedmoh/treebind/internal/agent/paths"
)

const (
	// testFilePrefix starts the name of the hidden file the writable check
	// creates. Nothing else uses the prefix: the scan leaves a file with it out when
	// the whole claim is synced, and the next check of the pod removes the one that a
	// check that was killed left.
	testFilePrefix = paths.PreflightFilePrefix

	// docsURL is where a user finds what a volume has to allow.
	docsURL = "https://github.com/mohanedmoh/treebind/blob/main/docs/pod-security.md"
)

// testFileBase is the start of the name of a file of the writable check of the pod, which an underscore and a random number
// follow. A pod name has no underscore, so the base of one pod and its underscore never start the name of another pod's file.
func testFileBase(pod string) string {
	return testFilePrefix + podInName(pod)
}

// checkWritable creates, writes to and removes a hidden file in the directory as
// the agent's own user, the way the agent will write the checkout. It removes first
// what an earlier check of the pod left, as the probe does with its directory. The
// file has the name of the pod and a random number, so agents that start together
// do not meet on one file, and none removes the file of another while it checks.
func checkWritable(dir, pod string) Result {
	base := testFileBase(pod)
	removeTestFileLeftovers(dir, base)
	file, err := os.CreateTemp(dir, base+"_*")
	if err != nil {
		return writeFailure(CheckWritable, dir, "create a file in", err)
	}
	name := file.Name()
	_, writeErr := file.WriteString("treebind preflight\n")
	// A network file system can report a refused write only when the file closes.
	closeErr := file.Close()
	removeErr := os.Remove(name)
	return writeOutcome(dir, writeErr, closeErr, removeErr)
}

// leftoverBatch is how many names of the directory are read at a time while leftovers are looked for, so that a claim with
// many files at its root is not read into memory at once.
const leftoverBatch = 1024

// removeTestFileLeftovers removes the files that earlier checks of the pod left in the directory, the root of the claim, when
// the agent was killed between the create and the remove. When the whole claim is synced, the root is the synced directory,
// and with a sub path such a file would stay beside it for good. Those of other pods stay: one of them may be checking now.
//
// The directory holds the application's files, so only what the check itself makes is removed: an entry whose name starts
// with exactly the base of the pod and an underscore, and that is a regular file. The names are those of the entries of the
// directory and the removal goes through a root of it, so nothing outside the directory is reached. A link of such a name
// stays, and so does what it points at, and so does a directory. Lstat and Remove do not follow a link, so an entry that is
// replaced between the two is at most a link or an empty directory that goes, never what a link points at.
//
// The removal fails nothing: a leftover that cannot be removed, or a directory that cannot be listed, does not stop the agent
// from writing, which is what the check is about, and the scan leaves such a file out.
func removeTestFileLeftovers(dir, base string) {
	claim, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer func() { _ = claim.Close() }()
	listing, err := claim.Open(".")
	if err != nil {
		return
	}
	defer func() { _ = listing.Close() }()
	// The names are gathered first and removed after the directory was read, as a removal while it is read can make a
	// network file system skip or repeat entries.
	var left []string
	for {
		names, err := listing.Readdirnames(leftoverBatch)
		for _, name := range names {
			if strings.HasPrefix(name, base+"_") {
				left = append(left, name)
			}
		}
		if err != nil {
			break
		}
	}
	for _, name := range left {
		if info, err := claim.Lstat(name); err == nil && info.Mode().IsRegular() {
			_ = claim.Remove(name)
		}
	}
}

// writeOutcome turns the errors of the steps after the file was created into a
// result. The first step that failed decides it.
func writeOutcome(dir string, writeErr, closeErr, removeErr error) Result {
	for _, step := range []struct {
		action string
		err    error
	}{
		{"write to a file in", writeErr},
		{"close a file in", closeErr},
		{"remove a file from", removeErr},
	} {
		if step.err != nil {
			return writeFailure(CheckWritable, dir, step.action, step.err)
		}
	}
	return Result{
		Check:   CheckWritable,
		Outcome: Passed,
		Message: fmt.Sprintf("%s can be written to as %s", dir, identity()),
	}
}

// writeFailure turns the error of a write step into a result with the reason that
// tells a permission problem from a read-only volume and from any other failure.
// Only EACCES is a permission problem that the owner and mode of the directory
// explain. EPERM, which an immutable or append-only directory returns, is not
// cured by changing them, so it is reported as it is.
func writeFailure(check, dir, action string, err error) Result {
	switch {
	case errors.Is(err, syscall.EROFS):
		return Result{
			Check:   check,
			Outcome: Failed,
			Reason:  ReasonReadOnlyVolume,
			Message: dir + " is on a read-only volume: the claim may be mounted read-only, or the storage refuses " +
				"writes. Treebind needs a volume it can write to",
		}
	case errors.Is(err, syscall.EACCES):
		return Result{
			Check:   check,
			Outcome: Failed,
			Reason:  ReasonNotWritable,
			Message: fmt.Sprintf("this process (%s) cannot %s %s, which is %s. Make the directory writable for that "+
				"user or for a group it is in; see %s", identity(), action, dir, ownerOf(dir), docsURL),
		}
	case diskspace.Exhausted(err):
		return Result{
			Check:   check,
			Outcome: Failed,
			Reason:  ReasonInsufficientSpace,
			Message: fmt.Sprintf("could not %s %s, because the volume has no room: %v. Make the claim larger or free room on "+
				"it", action, dir, err),
		}
	default:
		return Result{
			Check:   check,
			Outcome: Failed,
			Reason:  ReasonWriteFailed,
			Message: fmt.Sprintf("could not %s %s: %v", action, dir, err),
		}
	}
}

// identity names the user and groups the agent runs as, the ones a permission
// check on the volume sees.
func identity() string {
	groups, err := os.Getgroups()
	if err != nil {
		return fmt.Sprintf("uid %d, gid %d", os.Geteuid(), os.Getegid())
	}
	return fmt.Sprintf("uid %d, gid %d, groups %v", os.Geteuid(), os.Getegid(), groups)
}

// ownerOf describes who owns the directory and what its mode allows.
func ownerOf(dir string) string {
	info, err := os.Stat(dir)
	if err != nil {
		return "of unknown ownership"
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Sprintf("set to mode %04o", info.Mode().Perm())
	}
	return fmt.Sprintf("owned by %d:%d with mode %04o", stat.Uid, stat.Gid, info.Mode().Perm())
}
