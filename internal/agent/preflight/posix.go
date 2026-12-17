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
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/mohanedmoh/treebind/internal/agent/config"
	"github.com/mohanedmoh/treebind/internal/agent/layout"
)

// The probe of the POSIX check works in a directory of its own in the state directory, which the Git directory check
// found to be the agent's own and private, and which is never synced: nothing of it can reach the application or a
// commit. The directory is named after the sync pod, so that the agents of one claim do not meet, and the next start of
// the same pod removes what a run that was killed left. A pod of a StatefulSet has one name, and two pods of one name do
// not run at once.
const (
	probeDirPrefix = "probe-"
	probeExclusive = "exclusive"
	probeTarget    = "target"
	probeSource    = "source"
)

// The operations that the probe tries, which a test replaces to act as a volume that lacks one.
var (
	createExclusive = func(dir *os.Root, name string) (*os.File, error) {
		return dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	}
	renameIn = func(dir *os.Root, from, to string) error { return dir.Rename(from, to) }
)

// probeDirName is the name of the directory of the probe of the pod, in the state directory.
func probeDirName(pod string) string {
	return probeDirPrefix + podInName(pod)
}

// podInName is the name of the pod as the checks put it in the names of their own files. A name that is not one name of a
// directory, which no pod has, is replaced.
func podInName(pod string) string {
	if pod == "" || pod == "." || pod == ".." || strings.ContainsAny(pod, "/\x00") {
		return "agent"
	}
	return pod
}

// probeRuns numbers the runs of the probe in this process, so that a run has a directory of its own. A run that is given up
// on when the volume is slow goes on in the background, and a fixed name would be the directory of the run that follows it.
var probeRuns atomic.Uint64

// removeProbeLeftovers removes the directories that earlier runs of the probe of the pod left in the state directory: the
// one of a run that was killed, and the ones that runs which were given up on have not got to. Those of other pods stay.
func removeProbeLeftovers(state *os.Root, base string) error {
	names, err := namesIn(state)
	if err != nil {
		return err
	}
	// A pod name has no underscore, so what follows the name of a pod and an underscore is the number of a run.
	for _, name := range names {
		if name == base || strings.HasPrefix(name, base+"_") {
			if err := state.RemoveAll(name); err != nil {
				return err
			}
		}
	}
	return nil
}

// namesIn returns the names of what is in the directory.
func namesIn(root *os.Root) ([]string, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	return dir.Readdirnames(-1)
}

// removeProbeLinks removes the link that a measurement of symlinks left in a directory of the probe, of any pod, when its run
// was cut off before it removed it. The take-back of a state directory that a walk for an fsGroup opened refuses every link,
// and runs before the next probe could remove the directory. Nothing is followed, and only a link of that name in such a
// directory goes. What cannot be looked at or removed is left for the checks to judge.
func removeProbeLinks(path, subPath string) {
	where, err := layout.New(path, subPath)
	if err != nil {
		return
	}
	claim, err := os.OpenRoot(where.Root)
	if err != nil {
		return
	}
	defer func() { _ = claim.Close() }()
	// A state directory that is a link is not the agent's, and is left to the GitDir check.
	if info, err := claim.Lstat(config.StateDirName); err != nil || !info.IsDir() {
		return
	}
	state, err := claim.OpenRoot(config.StateDirName)
	if err != nil {
		return
	}
	defer func() { _ = state.Close() }()
	names, err := namesIn(state)
	if err != nil {
		return
	}
	for _, name := range names {
		if info, err := state.Lstat(name); err != nil || !info.IsDir() || !strings.HasPrefix(name, probeDirPrefix) {
			continue
		}
		link := name + "/" + probeLink
		if info, err := state.Lstat(link); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			_ = state.Remove(link)
		}
	}
}

// checkPOSIX probes that the volume does what Git and the writer lock count on (docs/adr/0057): a second exclusive create
// of a name fails, and a rename over a file replaces it. A probe cannot prove that a rename is atomic, which is why the
// mount check refuses the object stores that it knows by their mount. It removes the directory of an earlier probe of
// the pod first, and its own at the end, whatever the outcome. pod is the name of the sync pod.
func checkPOSIX(path, subPath, pod string) Result {
	return inProbeDir(path, subPath, pod, true, probeIn)
}

// inProbeDir makes a directory for one run of a probe in the state directory, calls use with it and the path of it, and removes
// it, whatever the outcome. Its result is that of use, and the problem when the directory cannot be made or removed: skipped when
// the claim cannot be opened, failed when the volume does not let a directory be made. The directory is named for the pod and the
// run, so that the next start of the pod removes what a run that was killed left; removeLeftovers makes this run do it first,
// which only the first probe of a start does, and the ones after it in the same start leave the others alone.
func inProbeDir(path, subPath, pod string, removeLeftovers bool, use func(probe *os.Root, dir string) Result) Result {
	where, err := layout.New(path, subPath)
	if err != nil {
		return skipped(CheckPOSIX, fmt.Sprintf("the layout of the claim cannot be worked out (%v), so the volume was not probed",
			err))
	}
	claim, err := os.OpenRoot(where.Root)
	if err != nil {
		return skipped(CheckPOSIX, fmt.Sprintf("%s cannot be opened (%v), so the volume was not probed", where.Root, err))
	}
	defer func() { _ = claim.Close() }()
	state, err := claim.OpenRoot(config.StateDirName)
	if err != nil {
		return skipped(CheckPOSIX, fmt.Sprintf("the state directory %s cannot be opened (%v), so the volume was not probed",
			where.StateDir, err))
	}
	defer func() { _ = state.Close() }()

	base := probeDirName(pod)
	if removeLeftovers {
		if err := removeProbeLeftovers(state, base); err != nil {
			return writeFailure(CheckPOSIX, where.StateDir, "remove what an earlier probe left in", err)
		}
	}
	name := fmt.Sprintf("%s_%d", base, probeRuns.Add(1))
	if err := state.Mkdir(name, 0o700); err != nil {
		return writeFailure(CheckPOSIX, where.StateDir, "make a directory in", err)
	}
	probe, err := state.OpenRoot(name)
	if err != nil {
		_ = state.RemoveAll(name)
		return writeFailure(CheckPOSIX, where.StateDir, "open a directory in", err)
	}
	result := use(probe, filepath.Join(where.StateDir, name))
	_ = probe.Close()
	if err := state.RemoveAll(name); err != nil && result.Outcome == Passed {
		return writeFailure(CheckPOSIX, where.StateDir, "remove a directory from", err)
	}
	return result
}

// probeIn tries the operations in the empty directory probe, which is dir.
func probeIn(probe *os.Root, dir string) Result {
	file, err := createExclusive(probe, probeExclusive)
	switch {
	case err == nil:
	case doesNotDo(err):
		return posixRefusal(ReasonNoExclusiveCreate, fmt.Sprintf("%s does not create a file exclusively: %v", dir, err))
	default:
		return writeFailure(CheckPOSIX, dir, "create a file in", err)
	}
	if err := file.Close(); err != nil {
		return writeFailure(CheckPOSIX, dir, "close a file in", err)
	}
	switch again, err := createExclusive(probe, probeExclusive); {
	case err == nil:
		_ = again.Close()
		return posixRefusal(ReasonNoExclusiveCreate, fmt.Sprintf("a second exclusive create of the same name in %s "+
			"succeeded, so two writers could each take a lock that only one may hold", dir))
	case doesNotDo(err):
		return posixRefusal(ReasonNoExclusiveCreate, fmt.Sprintf("%s does not create a file exclusively: %v", dir, err))
	case !errors.Is(err, fs.ErrExist):
		return writeFailure(CheckPOSIX, dir, "create a file exclusively in", err)
	}

	for _, file := range []struct{ name, content string }{{probeTarget, "before"}, {probeSource, "after"}} {
		if err := probe.WriteFile(file.name, []byte(file.content), 0o600); err != nil {
			return writeFailure(CheckPOSIX, dir, "write a file in", err)
		}
	}
	if err := renameIn(probe, probeSource, probeTarget); err != nil {
		if doesNotDo(err) || errors.Is(err, fs.ErrExist) {
			return posixRefusal(ReasonNoAtomicRename, fmt.Sprintf("%s does not rename a file over another: %v", dir, err))
		}
		return writeFailure(CheckPOSIX, dir, "rename a file in", err)
	}
	content, err := probe.ReadFile(probeTarget)
	if err != nil {
		return writeFailure(CheckPOSIX, dir, "read a file in", err)
	}
	if string(content) != "after" {
		return posixRefusal(ReasonNoAtomicRename, fmt.Sprintf("a rename over a file in %s left the file as it was", dir))
	}
	switch _, err := probe.Lstat(probeSource); {
	case err == nil:
		return posixRefusal(ReasonNoAtomicRename, fmt.Sprintf("a file that was renamed over another in %s is still there "+
			"under its old name", dir))
	case !errors.Is(err, fs.ErrNotExist):
		return writeFailure(CheckPOSIX, dir, "look at a file in", err)
	}
	return Result{
		Check:   CheckPOSIX,
		Outcome: Passed,
		Message: fmt.Sprintf("%s refuses a second exclusive create of a name, and a rename replaces a file. A probe cannot "+
			"prove that a rename is atomic", dir),
	}
}

// posixRefusal is the result of a probe that found the volume lacking, with what it found.
func posixRefusal(reason, found string) Result {
	return Result{
		Check:   CheckPOSIX,
		Outcome: Failed,
		Reason:  reason,
		Message: fmt.Sprintf("%s. Git and the writer lock need a volume that creates a file exclusively and replaces a "+
			"file by an atomic rename, so the agent writes nothing more to it. Use a claim of block storage or of a "+
			"network file system that does; see %s", found, storageDocsURL),
	}
}

// doesNotDo says whether an error is the volume saying that it does not do the operation at all, as a FUSE file system
// does for an operation that it does not implement.
func doesNotDo(err error) bool {
	return errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.ENOSYS)
}
