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

// Package preflight checks, once at start, that the volume the agent writes to
// can hold a checkout: that it is a mounted volume and not an object store that it
// knows by its mount, that the agent's own user can write to it, that the
// directories where the agent keeps its Git directory are its own and private
// (docs/adr/0016), that the Git directory holds nothing the agent did not put there
// (docs/adr/0019), and that the volume creates a file exclusively and replaces one by
// a rename, as far as a probe can tell (docs/adr/0057).
//
// A check never refuses a setup that works. One that cannot tell, because the
// mount table is unreadable or a check it depends on failed, is skipped, and that
// is not a failure.
//
// The reasons of the results are the ones the status poller will use as the
// reasons of conditions, so they stay stable (docs/adr/0009).
package preflight

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
)

// Timeout is how long the checks may take altogether. A volume that does not
// answer in that time, a network file system that is down for one, fails the
// check with TimedOut instead of leaving the agent hanging. Volume applies it.
const Timeout = 30 * time.Second

// Outcome says how a check ended.
type Outcome string

const (
	// Passed means the check ran and found nothing wrong.
	Passed Outcome = "Passed"
	// Failed means the check ran and found a problem. Reason and Message say
	// which.
	Failed Outcome = "Failed"
	// Skipped means the check could not tell, because it could not run or one it
	// depends on failed. It is not a failure.
	Skipped Outcome = "Skipped"
)

// The names of the checks, in the order they run.
const (
	CheckMount    = "Mount"
	CheckWritable = "Writable"
	CheckGitDir   = "GitDir"
	CheckPOSIX    = "POSIX"
)

// The reasons of a result that did not pass. Each distinct cause has its own, and
// a reason is never reused for another cause.
const (
	// ReasonMountPathInvalid means the path does not exist, cannot be read or is
	// not a directory.
	ReasonMountPathInvalid = "MountPathInvalid"
	// ReasonNotMounted means the path is on the container's own filesystem, not on
	// a mounted volume.
	ReasonNotMounted = "NotMounted"
	// ReasonObjectStoreVolume means the volume is an object store mounted through
	// FUSE, which does not rename a file atomically, by the type or the source that
	// the mount table gives it (docs/adr/0057).
	ReasonObjectStoreVolume = "ObjectStoreVolume"
	// ReasonNotWritable means the agent's user lacks the permission to create a
	// file in the directory.
	ReasonNotWritable = "NotWritable"
	// ReasonReadOnlyVolume means the volume refuses writes.
	ReasonReadOnlyVolume = "ReadOnlyVolume"
	// ReasonWriteFailed means writing the test file failed for another reason,
	// such as an I/O error.
	ReasonWriteFailed = "WriteFailed"
	// ReasonInsufficientSpace means the volume is full or over its quota. It is the reason of the steps of the sync for the
	// same cause (docs/adr/0051).
	ReasonInsufficientSpace = diskspace.ReasonInsufficientSpace
	// ReasonGitDirUnsafe means the state directory, the Git directory or a directory on
	// the way to the synced directory is a link, is not a directory, belongs to another
	// user or is open to group or others, or that the Git directory holds something the
	// agent did not put there, such as a config key or a hook (docs/adr/0019), or that the
	// agent cannot look at it to tell. Git is not run against it.
	ReasonGitDirUnsafe = "GitDirUnsafe"
	// ReasonNoExclusiveCreate means a second exclusive create of the same name did not
	// fail, or the volume does not create a file exclusively at all (docs/adr/0057).
	ReasonNoExclusiveCreate = "NoExclusiveCreate"
	// ReasonNoAtomicRename means a rename over a file did not replace it, or the volume
	// does not rename a file over another at all (docs/adr/0057).
	ReasonNoAtomicRename = "NoAtomicRename"
	// ReasonTimedOut means the volume did not answer in time.
	ReasonTimedOut = "TimedOut"
	// ReasonNotChecked means the check was skipped. The message says why.
	ReasonNotChecked = "NotChecked"
)

// Result is the outcome of one check.
type Result struct {
	// Check is the name of the check.
	Check string
	// Outcome says whether the check passed, failed or was skipped.
	Outcome Outcome
	// Reason is empty when the check passed. Otherwise it is one of the reasons
	// above.
	Reason string
	// Message tells a reader what was found and what to do about it. It holds no
	// credential and names no storage server.
	Message string
	// FSType is the type of the file system of the mount that holds the path, as
	// the mount table shows it, such as ext4. Only the mount check sets it, once
	// it has found the path on a mount that is not the container's own.
	FSType string
	// Probe is what the agent measured of the volume once the POSIX check passed (docs/adr/0078). Only that check sets it, and
	// it is nil when the check did not pass or was skipped.
	Probe *Probe
}

// AnyFailed reports whether one of the results failed. A skipped check is not a
// failure.
func AnyFailed(results []Result) bool {
	for _, result := range results {
		if result.Outcome == Failed {
			return true
		}
	}
	return false
}

// Volume runs the checks on the directory where the agent writes, in order, and
// returns one result for each. subPath is the directory of the claim that is synced,
// or empty for the whole claim, and pod is the name of the sync pod, which names the
// file of the writable check and the directory of the probe of the POSIX check, so
// that the next start of the pod finds what a run that was killed left of them. A
// check is skipped when one before it failed, because a directory that is not usable
// cannot be tested, and the result says which failure caused it. The checks share
// Timeout, whatever the context allows, but for the take-back of a state directory that
// a walk for an fsGroup opened, which comes before the GitDir check, is waited for and
// has a Timeout of its own after it (docs/adr/0045).
func Volume(ctx context.Context, path, subPath, pod string) []Result {
	return volume(ctx, path, subPath, pod, procMountInfo)
}

// checkTimeout is Timeout, and shorter in tests.
var checkTimeout = Timeout

// volume is Volume with the mount table passed in, so that a test can give it one.
func volume(parent context.Context, path, subPath, pod, mountInfo string) []Result {
	ctx, cancel := context.WithTimeout(parent, checkTimeout)
	defer cancel()

	mount := run(ctx, CheckMount, func() Result { return checkMount(path, mountInfo) })
	if mount.Outcome == Failed {
		return []Result{mount, notTried(CheckWritable, mount), notTried(CheckGitDir, mount), notTried(CheckPOSIX, mount)}
	}
	writable := run(ctx, CheckWritable, func() Result { return checkWritable(path, pod) })
	if writable.Outcome == Failed {
		return []Result{mount, writable, notTried(CheckGitDir, writable), notTried(CheckPOSIX, writable)}
	}
	// The take-back runs here and not in a check that is given up on at the timeout: one that went on after it would
	// change the state directory while the agent goes on, or while the next take-back runs. It is waited for, and stops at
	// the next file when the agent is told to stop.
	// A link that a measurement left when it was cut off would make the take-back refuse the state directory.
	removeProbeLinks(path, subPath)
	taken, refused := takeBack(parent, path, subPath)
	if refused != nil {
		return []Result{mount, writable, *refused, notTried(CheckPOSIX, *refused)}
	}
	ctx, cancel = context.WithTimeout(parent, checkTimeout)
	defer cancel()
	gitDir := run(ctx, CheckGitDir, func() Result { return checkGitDirAfter(path, subPath, taken) })
	if gitDir.Outcome != Passed {
		return []Result{mount, writable, gitDir, notTried(CheckPOSIX, gitDir)}
	}
	// The probe works in the state directory, which the GitDir check has just found to be the agent's own, and before
	// the writer lock, which counts on what it probes, and the checkout. It has a time of its own, as the GitDir check has
	// after the take-back: a slow volume that answers is not a volume that does not.
	ctx, cancel = context.WithTimeout(parent, checkTimeout)
	defer cancel()
	posix := run(ctx, CheckPOSIX, func() Result { return checkPOSIX(path, subPath, pod) })
	if posix.Outcome == Passed {
		// The measurements have a time of their own: whatever they find, or fail to, is no failure of the volume.
		posix.Probe = measured(parent, path, subPath, pod, mount.FSType)
	}
	return []Result{mount, writable, gitDir, posix}
}

// notTried is the result of a check that was not run because the one it depends on
// failed.
func notTried(check string, failed Result) Result {
	return skipped(check, fmt.Sprintf("not tried, because the %s check failed (%s)",
		strings.ToLower(failed.Check), failed.Reason))
}

// skipped is the result of a check that could not tell.
func skipped(check, message string) Result {
	return Result{Check: check, Outcome: Skipped, Reason: ReasonNotChecked, Message: message}
}

// run executes a check and gives up on it when the context ends. A call that
// hangs on a dead network file system cannot be cancelled, so it keeps its
// goroutine until the call returns or the process exits, and nothing waits for it.
// A check is not started on a context that has ended already: it would race with the end
// of the context, so that the same call said what the check found or that it was
// interrupted by chance, and it would go on in the background with nobody to wait for it.
func run(ctx context.Context, check string, fn func() Result) Result {
	if ctx.Err() != nil {
		return ended(ctx, check)
	}
	done := make(chan Result, 1)
	go func() { done <- fn() }()
	return await(ctx, check, done)
}

// await returns the result of a check, or the outcome of the context ending
// first. A check that finished at the moment the context ended keeps its result.
func await(ctx context.Context, check string, done <-chan Result) Result {
	select {
	case result := <-done:
		return result
	case <-ctx.Done():
	}

	select {
	case result := <-done:
		return result
	default:
	}
	return ended(ctx, check)
}

// ended is the result of a check that did not finish before its context did: a failure of the volume when the time ran out,
// and no more than a skipped check when the agent was told to stop.
func ended(ctx context.Context, check string) Result {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return Result{
			Check:   check,
			Outcome: Failed,
			Reason:  ReasonTimedOut,
			Message: "the volume did not answer in time. A network file system whose server is down or " +
				"unreachable from the node looks like this; check that the storage is reachable",
		}
	}
	return skipped(check, "the check was interrupted")
}
