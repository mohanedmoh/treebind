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
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/watch"
)

// The probe measures what the volume does, once at each start, after the checks of the volume passed. It never refuses a volume:
// a measurement that cannot tell, for another reason than that the volume does not do the thing, is Unknown, and one that takes
// too long ends as Unknown (docs/adr/0078). What the agent does with the result is the business of what comes after it (#102).

// Answer is the answer of a measurement that a volume does a thing or does not.
type Answer string

// The answers.
const (
	// Yes means the volume does it.
	Yes Answer = "yes"
	// No means the volume says it does not do it, or does something else in its place.
	No Answer = "no"
	// Unknown means the measurement could not tell: an error that is no refusal, or a time that ran out.
	Unknown Answer = "unknown"
)

// Case is what the volume does with the case of a name.
type Case string

// The ways a volume handles case.
const (
	// CaseFolds means two names that differ only in case are one file on this volume.
	CaseFolds Case = "folds"
	// CaseKeeps means they are two files.
	CaseKeeps Case = "keeps"
	// CaseUnknown means the measurement could not tell.
	CaseUnknown Case = "unknown"
)

// Coverage says whether the events of the kernel (inotify) tell the agent of the writes of every client of the volume.
type Coverage string

// The coverages. One pod cannot measure another client's writes, so this is told from the type of the mount.
const (
	// CoverageComplete means every writer of the volume is on this node, so the events are the writes of all of them.
	CoverageComplete Coverage = "complete"
	// CoverageThisNodeOnly means another client of the volume, on another node, makes no event here.
	CoverageThisNodeOnly Coverage = "thisNodeOnly"
	// CoverageUnknown means the type of the mount is not known, which is the weaker answer: nothing is promised of it.
	CoverageUnknown Coverage = "unknown"
)

// Probe is what the agent measured of its volume.
type Probe struct {
	// Symlinks says whether the volume makes a link and gives it back as a link.
	Symlinks Answer
	// ExecutableBit says whether a mode with an execute bit sticks on a file, and one without it clears it.
	ExecutableBit Answer
	// Case says whether the volume folds the case of names.
	Case Case
	// OwnEvents says whether the volume delivers an event for a write of this agent, which says that inotify works on it.
	OwnEvents Answer
	// OtherClientsEvents says whether the events cover the writes of the other clients of the volume.
	OtherClientsEvents Coverage
}

// localTypes are the file systems of a block device or of memory of this node, which the writers of one node share.
var localTypes = map[string]bool{
	"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true, "zfs": true, "f2fs": true, "jfs": true,
	"reiserfs": true, "bcachefs": true, "tmpfs": true, "ramfs": true, "overlay": true, "vfat": true, "exfat": true,
}

// networkTypes are the file systems that another node can write at the same time, and of which this node sees only
// its own writes as events.
var networkTypes = map[string]bool{
	"nfs": true, "nfs4": true, "ceph": true, "cifs": true, "smb3": true, "smbfs": true, "glusterfs": true, "lustre": true,
	"gpfs": true, "afs": true, "9p": true, "ocfs2": true, "gfs2": true, "beegfs": true, "fuse": true,
}

// coverageOf says what the events cover for a volume of this mount type, as the mount table gives it. A type that is not in
// either table, and an empty one, which the agent has when it could not read the mount table, is CoverageUnknown.
func coverageOf(fsType string) Coverage {
	switch {
	case localTypes[fsType]:
		return CoverageComplete
	case networkTypes[fsType], strings.HasPrefix(fsType, "fuse."):
		return CoverageThisNodeOnly
	}
	return CoverageUnknown
}

// measureTimeout is how long the measurements may take, which is a time of their own and not that of the checks: a volume that
// hangs on a measurement is not one that failed a check.
var measureTimeout = 10 * time.Second

// measure takes the measurements of a volume in a directory of the probe, which it removes, and returns the probe with what
// the type of the mount says of other clients' events. It never fails: what cannot be measured is unknown, which also holds
// when the directory cannot be made.
func measure(path, subPath, pod, fsType string) Probe {
	probe := unknownProbe(fsType)
	inProbeDir(path, subPath, pod, false, func(root *os.Root, dir string) Result {
		probe.Symlinks = measureSymlinks(root)
		probe.ExecutableBit = measureExecutableBit(root)
		probe.Case = measureCase(root)
		probe.OwnEvents = measureOwnEvents(root, dir)
		return Result{Check: CheckPOSIX, Outcome: Passed}
	})
	return probe
}

// measured runs measure for at most measureTimeout, and gives the probe that knows nothing when it takes longer. A call that
// hangs on a dead network file system cannot be cancelled, so it keeps its goroutine until it returns, as a check does that was
// given up on, and removes its directory then.
func measured(parent context.Context, path, subPath, pod, fsType string) *Probe {
	ctx, cancel := context.WithTimeout(parent, measureTimeout)
	defer cancel()
	done := make(chan Probe, 1)
	go func() { done <- measure(path, subPath, pod, fsType) }()
	select {
	case probe := <-done:
		return &probe
	case <-ctx.Done():
	}
	select {
	case probe := <-done:
		return &probe
	default:
	}
	probe := unknownProbe(fsType)
	return &probe
}

// unknownProbe is the probe of a volume that could not be measured: nothing is known, but what the type of the mount says.
func unknownProbe(fsType string) Probe {
	return Probe{Symlinks: Unknown, ExecutableBit: Unknown, Case: CaseUnknown, OwnEvents: Unknown, OtherClientsEvents: coverageOf(fsType)}
}

// The files that the measurements make in the directory of the probe, which the caller removes. The link is the exception: it
// is removed as soon as it has been looked at.
const (
	probeLink       = "link"
	probeLinkTarget = "link-target"
	probeMode       = "mode"
	probeCase       = "Probe-Case"
	probeCaseOther  = "probe-case"
	probeEvent      = "event"
)

// The operations that the measurements try, which a test replaces to act as a volume that lacks one.
var (
	symlinkIn = func(dir *os.Root, target, name string) error { return dir.Symlink(target, name) }
	chmodIn   = func(dir *os.Root, name string, mode fs.FileMode) error { return dir.Chmod(name, mode) }
	lookupIn  = func(dir *os.Root, name string) (fs.FileInfo, error) { return dir.Lstat(name) }
)

// refuses says whether the error is the volume saying that it does not do the thing: not supported, or not permitted. Any
// other error, an I/O error or one that the agent cannot place, says nothing of what the volume does.
func refuses(err error) bool {
	return doesNotDo(err) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES)
}

// answerOf is the answer that an error of an operation gives: No for a refusal, Unknown for any other error.
func answerOf(err error) Answer {
	if refuses(err) {
		return No
	}
	return Unknown
}

// measureSymlinks makes a link in the directory of the probe and reads it back. Yes needs a link that is one, with the target
// that it was given: a volume that makes a file in its place, as some network file systems do, has none.
func measureSymlinks(probe *os.Root) Answer {
	if err := symlinkIn(probe, probeLinkTarget, probeLink); err != nil {
		return answerOf(err)
	}
	// No link may stay in the state directory: the take-back of one refuses it (see removeProbeLinks for a run that is cut off).
	defer func() { _ = probe.Remove(probeLink) }()
	info, err := probe.Lstat(probeLink)
	if err != nil {
		return Unknown
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return No
	}
	target, err := probe.Readlink(probeLink)
	switch {
	case err != nil:
		return Unknown
	case target != probeLinkTarget:
		return No
	}
	return Yes
}

// measureExecutableBit makes a file, gives it the mode 0755 and then 0644, and looks at the execute bits after each. A volume
// that ignores a chmod, that gives every file the same mode or that cannot clear the bit does not have an executable bit that
// Git can trust.
func measureExecutableBit(probe *os.Root) Answer {
	if err := probe.WriteFile(probeMode, nil, 0o600); err != nil {
		return Unknown
	}
	for _, step := range []struct {
		mode      fs.FileMode
		wantExecs bool
	}{{0o755, true}, {0o644, false}} {
		if err := chmodIn(probe, probeMode, step.mode); err != nil {
			return answerOf(err)
		}
		info, err := probe.Stat(probeMode)
		if err != nil {
			return Unknown
		}
		if (info.Mode()&0o111 != 0) != step.wantExecs {
			return No
		}
	}
	return Yes
}

// measureCase makes a file and looks for it by its name in the other case. A directory that was made for the probe is empty,
// so a name that is found is the file just made.
func measureCase(probe *os.Root) Case {
	file, err := probe.OpenFile(probeCase, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return CaseUnknown
	}
	_ = file.Close()
	switch _, err := lookupIn(probe, probeCaseOther); {
	case err == nil:
		return CaseFolds
	case errors.Is(err, fs.ErrNotExist):
		return CaseKeeps
	}
	return CaseUnknown
}

// eventSource is what tells the probe that the kernel delivered an event: a watch.Watcher is one, and a test gives another.
type eventSource interface {
	Events() <-chan struct{}
	Stats() watch.Stats
	Close() error
}

// newEventSource watches the directory of the probe as the agent watches the synced directory.
var newEventSource = func(dir string) (eventSource, error) {
	watcher, err := watch.New(watch.Options{Root: dir})
	if err != nil {
		return nil, err
	}
	return watcher, nil
}

// eventWait is how long the probe waits for the event of a file that it made. A write of this node is told at once where
// inotify works, so a wait that is long is for a volume that does not deliver it.
var eventWait = 2 * time.Second

// measureOwnEvents watches the directory of the probe, makes a file in it and waits for the event. Yes says that inotify works
// on this volume for the writes of this node. No needs a watcher that was made and watches the directory, and an event that
// did not come in eventWait: the limit of the kernel on watches or on instances says nothing of the volume and is Unknown.
func measureOwnEvents(probe *os.Root, dir string) Answer {
	source, err := newEventSource(dir)
	if err != nil {
		return Unknown
	}
	defer func() { _ = source.Close() }()
	if source.Stats().Unwatched > 0 {
		return Unknown
	}
	file, err := probe.OpenFile(probeEvent, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return Unknown
	}
	_, writeErr := file.WriteString("event")
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return Unknown
	}
	timer := time.NewTimer(eventWait)
	defer timer.Stop()
	select {
	case _, open := <-source.Events():
		if open {
			return Yes
		}
		return Unknown
	case <-timer.C:
	}
	if source.Stats().Unwatched > 0 {
		return Unknown
	}
	return No
}
