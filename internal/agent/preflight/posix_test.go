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
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

const (
	probePod = "grafana-sync-0"
	opOpen   = "open"
)

// preparedClaim returns a claim whose state directory the Git directory check has made, as it is when the POSIX check
// runs.
func preparedClaim(t *testing.T) string {
	t.Helper()
	dir := tempDir(t)
	if result := checkGitDir(dir, "grafana"); result.Outcome != Passed {
		t.Fatalf("the Git directory check did not pass: %+v", result)
	}
	return dir
}

// stateEntries lists what is in the state directory of the claim.
func stateEntries(t *testing.T, claim string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(claim, ".treebind"))
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// wantNoProbeLeft fails the test when the state directory holds anything but what the Git directory check made.
func wantNoProbeLeft(t *testing.T, claim string) {
	t.Helper()
	if names := stateEntries(t, claim); !slices.Equal(names, []string{"git", "lock"}) {
		t.Errorf("the state directory holds %v after the probe, want only git and lock", names)
	}
}

// replaceProbe sets one of the operations that the probe uses for the test.
func replaceProbe[T any](t *testing.T, operation *T, with T) {
	t.Helper()
	kept := *operation
	*operation = with
	t.Cleanup(func() { *operation = kept })
}

func TestCheckPOSIX(t *testing.T) {
	t.Run("passes on a local file system, says what a probe cannot tell, and leaves nothing", func(t *testing.T) {
		claim := preparedClaim(t)

		result := checkPOSIX(claim, "grafana", probePod)

		wantResult(t, result, CheckPOSIX, Passed, "")
		for _, want := range []string{"exclusive create", "a rename replaces", "cannot prove"} {
			if !strings.Contains(result.Message, want) {
				t.Errorf("the message %q does not contain %q", result.Message, want)
			}
		}
		wantNoProbeLeft(t, claim)
	})

	t.Run("removes what a run that was killed left, and passes", func(t *testing.T) {
		claim := preparedClaim(t)
		left := filepath.Join(claim, ".treebind", probeDirPrefix+probePod)
		if err := os.MkdirAll(filepath.Join(left, "deeper"), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{probeExclusive, probeTarget, probeSource, "deeper/x"} {
			if err := os.WriteFile(filepath.Join(left, name), []byte("left"), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		numbered := filepath.Join(claim, ".treebind", probeDirPrefix+probePod+"_7")
		if err := os.Mkdir(numbered, 0o700); err != nil {
			t.Fatal(err)
		}

		wantResult(t, checkPOSIX(claim, "grafana", probePod), CheckPOSIX, Passed, "")
		wantNoProbeLeft(t, claim)
	})

	t.Run("leaves the probe of another sync pod of the claim alone", func(t *testing.T) {
		claim := preparedClaim(t)
		other := filepath.Join(claim, ".treebind", probeDirPrefix+"other-sync-0")
		if err := os.Mkdir(other, 0o700); err != nil {
			t.Fatal(err)
		}

		wantResult(t, checkPOSIX(claim, "grafana", probePod), CheckPOSIX, Passed, "")
		if _, err := os.Stat(other); err != nil {
			t.Errorf("the probe of another pod is gone: %v", err)
		}
	})

	t.Run("never touches the files of the application", func(t *testing.T) {
		claim := preparedClaim(t)
		synced := filepath.Join(claim, "grafana")
		if err := os.Mkdir(synced, 0o700); err != nil {
			t.Fatal(err)
		}
		mine := make([]string, 0, 8)
		for _, dir := range []string{claim, synced} {
			for _, name := range []string{probeExclusive, probeTarget, probeSource, probeDirPrefix + probePod} {
				mine = append(mine, filepath.Join(dir, name))
				if err := os.WriteFile(filepath.Join(dir, name), []byte("the application's"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}

		wantResult(t, checkPOSIX(claim, "grafana", probePod), CheckPOSIX, Passed, "")
		for _, path := range mine {
			if content, err := os.ReadFile(path); err != nil || string(content) != "the application's" {
				t.Errorf("%s was changed: %q, %v", path, content, err)
			}
		}
	})

	t.Run("removes a link where its directory goes, and not what the link points at", func(t *testing.T) {
		claim := preparedClaim(t)
		elsewhere := t.TempDir()
		kept := filepath.Join(elsewhere, "kept")
		if err := os.WriteFile(kept, []byte("kept"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, filepath.Join(claim, ".treebind", probeDirPrefix+probePod)); err != nil {
			t.Fatal(err)
		}

		wantResult(t, checkPOSIX(claim, "grafana", probePod), CheckPOSIX, Passed, "")
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("the file that the link pointed at is gone: %v", err)
		}
		wantNoProbeLeft(t, claim)
	})

	t.Run("refuses a volume where a second exclusive create of a name succeeds", func(t *testing.T) {
		claim := preparedClaim(t)
		replaceProbe(t, &createExclusive, func(dir *os.Root, name string) (*os.File, error) {
			return dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		})

		result := checkPOSIX(claim, "grafana", probePod)

		wantResult(t, result, CheckPOSIX, Failed, ReasonNoExclusiveCreate)
		if !strings.Contains(result.Message, "second") || !strings.Contains(result.Message, "storage-support.md") {
			t.Errorf("the message does not say what was found and where to read more: %s", result.Message)
		}
		wantNoProbeLeft(t, claim)
	})

	t.Run("refuses a volume that does not create a file exclusively at all", func(t *testing.T) {
		claim := preparedClaim(t)
		calls := 0
		replaceProbe(t, &createExclusive, func(dir *os.Root, name string) (*os.File, error) {
			calls++
			if calls == 2 {
				return nil, &os.PathError{Op: opOpen, Path: name, Err: syscall.EOPNOTSUPP}
			}
			return dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		})

		wantResult(t, checkPOSIX(claim, "grafana", probePod), CheckPOSIX, Failed, ReasonNoExclusiveCreate)
		wantNoProbeLeft(t, claim)
	})

	t.Run("refuses a volume that does not create a file exclusively at the first create either", func(t *testing.T) {
		claim := preparedClaim(t)
		replaceProbe(t, &createExclusive, func(_ *os.Root, name string) (*os.File, error) {
			return nil, &os.PathError{Op: opOpen, Path: name, Err: syscall.EOPNOTSUPP}
		})

		wantResult(t, checkPOSIX(claim, "grafana", probePod), CheckPOSIX, Failed, ReasonNoExclusiveCreate)
		wantNoProbeLeft(t, claim)
	})

	t.Run("a probe that was given up on does not disturb the next one", func(t *testing.T) {
		claim := preparedClaim(t)
		firstIn, releaseFirst := make(chan struct{}), make(chan struct{})
		secondIn, releaseSecond := make(chan struct{}), make(chan struct{})
		var creates, renames atomic.Int32
		replaceProbe(t, &createExclusive, func(dir *os.Root, name string) (*os.File, error) {
			if creates.Add(1) == 1 {
				// The first probe hangs on a slow volume, and is given up on.
				close(firstIn)
				<-releaseFirst
			}
			return dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		})
		replaceProbe(t, &renameIn, func(dir *os.Root, from, to string) error {
			if renames.Add(1) == 1 {
				close(secondIn)
				<-releaseSecond
			}
			return dir.Rename(from, to)
		})

		first := make(chan Result, 1)
		go func() { first <- checkPOSIX(claim, "grafana", probePod) }()
		<-firstIn
		second := make(chan Result, 1)
		go func() { second <- checkPOSIX(claim, "grafana", probePod) }()
		<-secondIn
		// The first probe wakes while the second is at work, and ends.
		close(releaseFirst)
		<-first
		close(releaseSecond)

		wantResult(t, <-second, CheckPOSIX, Passed, "")
		wantNoProbeLeft(t, claim)
	})

	t.Run("refuses a volume where a rename over a file leaves it as it was", func(t *testing.T) {
		claim := preparedClaim(t)
		replaceProbe(t, &renameIn, func(*os.Root, string, string) error { return nil })

		result := checkPOSIX(claim, "grafana", probePod)

		wantResult(t, result, CheckPOSIX, Failed, ReasonNoAtomicRename)
		if !strings.Contains(result.Message, "storage-support.md") {
			t.Errorf("the message does not say where to read more: %s", result.Message)
		}
		wantNoProbeLeft(t, claim)
	})

	t.Run("refuses a volume where a renamed file is still under its old name", func(t *testing.T) {
		claim := preparedClaim(t)
		replaceProbe(t, &renameIn, func(dir *os.Root, from, to string) error {
			content, err := dir.ReadFile(from)
			if err != nil {
				return err
			}
			return dir.WriteFile(to, content, 0o600)
		})

		wantResult(t, checkPOSIX(claim, "grafana", probePod), CheckPOSIX, Failed, ReasonNoAtomicRename)
		wantNoProbeLeft(t, claim)
	})

	for _, refusal := range []syscall.Errno{syscall.EEXIST, syscall.EOPNOTSUPP, syscall.ENOSYS} {
		t.Run("refuses a volume whose rename over a file fails with "+refusal.Error(), func(t *testing.T) {
			claim := preparedClaim(t)
			replaceProbe(t, &renameIn, func(_ *os.Root, from, to string) error {
				return &os.LinkError{Op: "rename", Old: from, New: to, Err: refusal}
			})

			wantResult(t, checkPOSIX(claim, "grafana", probePod), CheckPOSIX, Failed, ReasonNoAtomicRename)
			wantNoProbeLeft(t, claim)
		})
	}

	t.Run("says what any other failure of the volume is, as the writable check does", func(t *testing.T) {
		claim := preparedClaim(t)
		replaceProbe(t, &renameIn, func(_ *os.Root, from, to string) error {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EIO}
		})

		wantResult(t, checkPOSIX(claim, "grafana", probePod), CheckPOSIX, Failed, ReasonWriteFailed)
		wantNoProbeLeft(t, claim)
	})

	t.Run("a full volume is InsufficientSpace", func(t *testing.T) {
		claim := preparedClaim(t)
		replaceProbe(t, &createExclusive, func(*os.Root, string) (*os.File, error) {
			return nil, &os.PathError{Op: opOpen, Path: probeExclusive, Err: syscall.ENOSPC}
		})

		wantResult(t, checkPOSIX(claim, "grafana", probePod), CheckPOSIX, Failed, ReasonInsufficientSpace)
		wantNoProbeLeft(t, claim)
	})

	t.Run("a pod without a name probes in a directory of its own name", func(t *testing.T) {
		for _, name := range []string{"", ".", "..", "a/b"} {
			if got := probeDirName(name); got != probeDirPrefix+"agent" {
				t.Errorf("probeDirName(%q) = %q, want %q", name, got, probeDirPrefix+"agent")
			}
		}
		if got := probeDirName(probePod); got != probeDirPrefix+probePod {
			t.Errorf("probeDirName(%q) = %q", probePod, got)
		}
	})

	t.Run("a state directory that is not there cannot be probed, and the check is skipped", func(t *testing.T) {
		result := checkPOSIX(tempDir(t), "grafana", probePod)

		wantResult(t, result, CheckPOSIX, Skipped, ReasonNotChecked)
	})
}

// TestProbeErrorsAreTheVolumes holds the errors that the probe takes as the volume refusing the operation to the ones
// that the kernel and FUSE give for it.
func TestProbeErrorsAreTheVolumes(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EOPNOTSUPP, syscall.ENOSYS} {
		if !doesNotDo(&fs.PathError{Op: opOpen, Path: "x", Err: errno}) {
			t.Errorf("%v is not taken as the volume not doing the operation", errno)
		}
	}
	for _, err := range []error{syscall.EIO, syscall.EACCES, errors.New("other")} {
		if doesNotDo(err) {
			t.Errorf("%v is taken as the volume not doing the operation", err)
		}
	}
}
