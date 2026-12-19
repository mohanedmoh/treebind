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
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/watch"
)

const (
	fsOverlay         = "overlay"
	fsNFS4            = "nfs4"
	ioErrorIsNoAnswer = "an I/O error is no answer"
)

func TestOtherClientsEventsFollowTheMountType(t *testing.T) {
	for want, types := range map[Coverage][]string{
		CoverageComplete: {"ext4", "xfs", "btrfs", "zfs", "f2fs", "tmpfs", fsOverlay},
		CoverageThisNodeOnly: {
			"nfs", fsNFS4, "ceph", "cifs", "smb3", "glusterfs", "lustre", "gpfs", "9p", "ocfs2", "gfs2", "fuse", "fuse.sshfs",
		},
		CoverageUnknown: {"", "somefs", "fuseblk"},
	} {
		for _, fsType := range types {
			if got := coverageOf(fsType); got != want {
				t.Errorf("coverageOf(%q) = %q, want %q", fsType, got, want)
			}
		}
	}
}

func TestUnknownProbeKeepsWhatTheMountTypeSays(t *testing.T) {
	got := unknownProbe(fsNFS4)

	want := Probe{
		Symlinks: Unknown, ExecutableBit: Unknown, Case: CaseUnknown, OwnEvents: Unknown, OtherClientsEvents: CoverageThisNodeOnly,
	}
	if got != want {
		t.Errorf("unknownProbe(nfs4) = %+v, want %+v", got, want)
	}
}

// openProbe is an empty directory of a real file system, opened as the directory of a probe is.
func openProbe(t *testing.T) *os.Root {
	t.Helper()
	root, _ := openProbeAt(t)
	return root
}

// openProbeAt is openProbe with the absolute path of the directory too.
func openProbeAt(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root, dir
}

func TestMeasureSymlinks(t *testing.T) {
	for name, test := range map[string]struct {
		symlink func(dir *os.Root, target, name string) error
		want    Answer
	}{
		"a volume that makes links": {nil, Yes},
		"a volume that does not permit a link": {
			func(*os.Root, string, string) error { return syscall.EPERM }, No,
		},
		"a volume that does not support a link": {
			func(*os.Root, string, string) error { return syscall.EOPNOTSUPP }, No,
		},
		ioErrorIsNoAnswer: {
			func(*os.Root, string, string) error { return syscall.EIO }, Unknown,
		},
		"a volume that makes a file in the place of a link": {
			func(dir *os.Root, target, name string) error { return dir.WriteFile(name, []byte(target), 0o600) }, No,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if test.symlink != nil {
				replaceProbe(t, &symlinkIn, test.symlink)
			}
			if got := measureSymlinks(openProbe(t)); got != test.want {
				t.Errorf("measureSymlinks = %q, want %q", got, test.want)
			}
		})
	}
}

// The link goes as soon as it has been looked at, so that a run that is cut off later leaves none: the take-back of a state
// directory refuses a link.
func TestMeasureSymlinksLeavesNoLink(t *testing.T) {
	probe := openProbe(t)
	if got := measureSymlinks(probe); got != Yes {
		t.Fatalf("measureSymlinks = %q, want %q", got, Yes)
	}
	if _, err := probe.Lstat(probeLink); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat(%s) = %v, want the link to be gone", probeLink, err)
	}
}

func TestMeasureExecutableBit(t *testing.T) {
	setAlways := func(dir *os.Root, name string, _ fs.FileMode) error { return dir.Chmod(name, 0o755) }
	for name, test := range map[string]struct {
		chmod func(dir *os.Root, name string, mode fs.FileMode) error
		want  Answer
	}{
		"a volume that keeps the bit": {nil, Yes},
		"a volume that ignores a chmod": {
			func(*os.Root, string, fs.FileMode) error { return nil }, No,
		},
		"a volume that does not permit a chmod": {
			func(*os.Root, string, fs.FileMode) error { return syscall.EPERM }, No,
		},
		"a volume whose bit cannot be cleared": {setAlways, No},
		ioErrorIsNoAnswer: {
			func(*os.Root, string, fs.FileMode) error { return syscall.EIO }, Unknown,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if test.chmod != nil {
				replaceProbe(t, &chmodIn, test.chmod)
			}
			if got := measureExecutableBit(openProbe(t)); got != test.want {
				t.Errorf("measureExecutableBit = %q, want %q", got, test.want)
			}
		})
	}
}

func TestMeasureCase(t *testing.T) {
	for name, test := range map[string]struct {
		lookup func(dir *os.Root, name string) (fs.FileInfo, error)
		want   Case
	}{
		"a volume that keeps case": {nil, CaseKeeps},
		"a volume that finds the name in the other case": {
			func(dir *os.Root, _ string) (fs.FileInfo, error) { return dir.Lstat("Probe-Case") }, CaseFolds,
		},
		ioErrorIsNoAnswer: {
			func(*os.Root, string) (fs.FileInfo, error) { return nil, syscall.EIO }, CaseUnknown,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if test.lookup != nil {
				replaceProbe(t, &lookupIn, test.lookup)
			}
			if got := measureCase(openProbe(t)); got != test.want {
				t.Errorf("measureCase = %q, want %q", got, test.want)
			}
		})
	}
}

// fakeEvents is a source of events that a test controls.
type fakeEvents struct {
	events chan struct{}
	stats  watch.Stats
	closed atomic.Bool
}

func (f *fakeEvents) Events() <-chan struct{} { return f.events }
func (f *fakeEvents) Stats() watch.Stats      { return f.stats }
func (f *fakeEvents) Close() error            { f.closed.Store(true); return nil }

func TestMeasureOwnEvents(t *testing.T) {
	signalled := &fakeEvents{events: make(chan struct{}, 1)}
	signalled.events <- struct{}{}
	for name, test := range map[string]struct {
		source *fakeEvents
		err    error
		want   Answer
	}{
		"a source that signals":                     {signalled, nil, Yes},
		"a source that never does":                  {&fakeEvents{events: make(chan struct{})}, nil, No},
		"a directory that could not be watched":     {&fakeEvents{events: make(chan struct{}), stats: watch.Stats{Unwatched: 1}}, nil, Unknown},
		"a watcher that cannot be made":             {nil, errors.New("too many instances"), Unknown},
		"a source that is closed before it signals": {closedEvents(), nil, Unknown},
	} {
		t.Run(name, func(t *testing.T) {
			replaceProbe(t, &eventWait, 50*time.Millisecond)
			replaceProbe(t, &newEventSource, func(string) (eventSource, error) {
				if test.err != nil {
					return nil, test.err
				}
				return test.source, nil
			})
			probe, dir := openProbeAt(t)

			if got := measureOwnEvents(probe, dir); got != test.want {
				t.Errorf("measureOwnEvents = %q, want %q", got, test.want)
			}
			if test.source != nil && !test.source.closed.Load() {
				t.Error("the source of events was not closed")
			}
		})
	}
}

// closedEvents is a source whose channel is already closed, as one of a watcher that was closed is.
func closedEvents() *fakeEvents {
	f := &fakeEvents{events: make(chan struct{})}
	close(f.events)
	return f
}

func TestMeasureOwnEventsOnARealDirectory(t *testing.T) {
	probe, dir := openProbeAt(t)

	if got := measureOwnEvents(probe, dir); got != Yes {
		t.Errorf("measureOwnEvents on a directory of this machine = %q, want yes", got)
	}
}

// A volume that is in order gets its measurements after the POSIX check, in the result of that check, and nothing is left.
func TestVolumeMeasuresAfterThePOSIXCheck(t *testing.T) {
	dir := tempDir(t)

	results := volume(context.Background(), dir, "grafana", probePod, mountTable(t, rootMountLine, mountLine(dir, "rw", fsExt4)))

	wantResult(t, results[3], CheckPOSIX, Passed, "")
	want := Probe{Symlinks: Yes, ExecutableBit: Yes, Case: CaseKeeps, OwnEvents: Yes, OtherClientsEvents: CoverageComplete}
	if got := results[3].Probe; got == nil || *got != want {
		t.Errorf("the POSIX result holds the probe %+v, want %+v", got, want)
	}
	for _, earlier := range results[:3] {
		if earlier.Probe != nil {
			t.Errorf("the %s check holds a probe: %+v", earlier.Check, earlier.Probe)
		}
	}
	wantNoProbeLeft(t, dir)
}

// A measurement that hangs, as one on a network file system whose server is gone does, ends at its time and does not make the
// check of the volume fail: the probe never refuses a volume.
func TestAMeasurementThatHangsDoesNotFailTheVolume(t *testing.T) {
	dir := tempDir(t)
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	replaceProbe(t, &measureTimeout, 100*time.Millisecond)
	replaceProbe(t, &symlinkIn, func(*os.Root, string, string) error {
		entered <- struct{}{}
		<-release
		return syscall.EIO
	})
	t.Cleanup(func() {
		// The measurement that was given up on read symlinkIn before it got here. The state directory, which the loop below
		// looks at, tells the test nothing that the race detector can see, so this is what orders that read before the
		// operation is put back.
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
		}
		close(release)
		// The measurement that was given up on goes on, and removes its directory when it ends.
		deadline := time.Now().Add(5 * time.Second)
		for len(stateEntries(t, dir)) != 2 && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
	})

	started := time.Now()
	results := volume(context.Background(), dir, "grafana", probePod, mountTable(t, rootMountLine, mountLine(dir, "rw", fsNFS4)))

	if took := time.Since(started); took > 3*time.Second {
		t.Errorf("the checks took %v, the measurement that hangs held them", took)
	}
	wantResult(t, results[3], CheckPOSIX, Passed, "")
	want := unknownProbe(fsNFS4)
	if got := results[3].Probe; got == nil || *got != want {
		t.Errorf("the probe is %+v, want %+v", got, want)
	}
}

// A volume that failed the POSIX check was not measured.
func TestNothingIsMeasuredWhenPOSIXFailed(t *testing.T) {
	dir := tempDir(t)
	replaceProbe(t, &createExclusive, func(dir *os.Root, name string) (*os.File, error) {
		return dir.OpenFile(name, os.O_WRONLY|os.O_CREATE, 0o600)
	})

	results := volume(context.Background(), dir, "grafana", probePod, mountTable(t, rootMountLine, mountLine(dir, "rw", fsExt4)))

	wantResult(t, results[3], CheckPOSIX, Failed, ReasonNoExclusiveCreate)
	if results[3].Probe != nil {
		t.Errorf("a volume that failed the POSIX check was measured: %+v", results[3].Probe)
	}
}

// The measurements work in a directory that is named as the one of the POSIX check is, so that the next start of the pod removes
// what a run that was killed left of it.
func TestTheMeasurementsWorkInADirectoryThatTheNextStartRemoves(t *testing.T) {
	dir := tempDir(t)
	var worked string
	replaceProbe(t, &lookupIn, func(probe *os.Root, name string) (fs.FileInfo, error) {
		worked = probe.Name()
		return probe.Lstat(name)
	})

	volume(context.Background(), dir, "grafana", probePod, mountTable(t, rootMountLine, mountLine(dir, "rw", fsExt4)))

	if base := filepath.Base(worked); !strings.HasPrefix(base, probeDirName(probePod)+"_") {
		t.Errorf("the measurements worked in %q, want a directory named %s_<run>", worked, probeDirName(probePod))
	}
}
