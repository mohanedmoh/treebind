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
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// workMountPoint is the directory the tests report on.
const workMountPoint = "/work"

// wantResult fails the test unless the result is for the check, with the outcome
// and the reason.
func wantResult(t *testing.T, got Result, check string, outcome Outcome, reason string) {
	t.Helper()
	if got.Check != check || got.Outcome != outcome || got.Reason != reason {
		t.Errorf("got %s %s %q (%s), want %s %s %q",
			got.Check, got.Outcome, got.Reason, got.Message, check, outcome, reason)
	}
	if got.Message == "" {
		t.Errorf("the %s result has no message", got.Check)
	}
}

// leftContent is what a file that a check left holds.
const leftContent = "treebind preflight\n"

// writeFiles writes the files, relative to the directory, with the content.
func writeFiles(t *testing.T, dir, content string, names ...string) {
	t.Helper()
	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// wantEntries fails the test unless the directory holds exactly the entries.
func wantEntries(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("the directory holds %q, want %q", names, want)
	}
}

func TestCheckWritable(t *testing.T) {
	t.Run("a writable directory passes and keeps nothing behind", func(t *testing.T) {
		dir := t.TempDir()

		result := checkWritable(dir, probePod)

		wantResult(t, result, CheckWritable, Passed, "")
		if want := fmt.Sprintf("uid %d", os.Geteuid()); !strings.Contains(result.Message, want) {
			t.Errorf("the message does not name the user (%s): %s", want, result.Message)
		}
		wantEntries(t, dir)
	})

	t.Run("removes the files that checks of the pod that were killed left", func(t *testing.T) {
		dir := t.TempDir()
		base := testFileBase(probePod)
		writeFiles(t, dir, leftContent, base+"_1", base+"_2984712503")

		wantResult(t, checkWritable(dir, probePod), CheckWritable, Passed, "")
		wantEntries(t, dir)
	})

	t.Run("removes nothing but the files of the pod's own check", func(t *testing.T) {
		dir := t.TempDir()
		base := testFileBase(probePod)
		kept := []string{
			// Another pod's, which may be checking now, also one whose name starts with this pod's.
			testFilePrefix + "other-sync-0_1",
			base + "-1_1",
			// Not a name that the check of the pod makes.
			base,
			testFilePrefix + "2984712503",
			strings.ToUpper(testFilePrefix) + probePod + "_1",
			"x" + base + "_1",
			probePod + "_1",
		}
		writeFiles(t, dir, "the application's", kept...)
		writeFiles(t, dir, "the application's", filepath.Join("data", base+"_1"))

		wantResult(t, checkWritable(dir, probePod), CheckWritable, Passed, "")
		wantEntries(t, dir, slices.Concat(kept, []string{"data"})...)
		wantEntries(t, filepath.Join(dir, "data"), base+"_1")
	})

	t.Run("leaves a link and a directory with the name of a file of the pod, and what the link points at", func(t *testing.T) {
		dir, elsewhere := t.TempDir(), t.TempDir()
		base := testFileBase(probePod)
		writeFiles(t, elsewhere, "kept", "target")
		writeFiles(t, dir, "kept", filepath.Join(base+"_dir", "inside"), "inside-target")
		for link, target := range map[string]string{
			base + "_out": filepath.Join(elsewhere, "target"),
			base + "_in":  "inside-target",
		} {
			if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
				t.Fatal(err)
			}
		}

		wantResult(t, checkWritable(dir, probePod), CheckWritable, Passed, "")
		wantEntries(t, dir, base+"_dir", base+"_in", base+"_out", "inside-target")
		wantEntries(t, filepath.Join(dir, base+"_dir"), "inside")
		for _, target := range []string{filepath.Join(elsewhere, "target"), filepath.Join(dir, "inside-target")} {
			if content, err := os.ReadFile(target); err != nil || string(content) != "kept" {
				t.Errorf("%s, which a link points at, was changed: %q, %v", target, content, err)
			}
		}
	})

	t.Run("a directory the user cannot write to is not writable, and the message says why", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root writes to a directory whatever its mode")
		}
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}

		result := checkWritable(dir, probePod)

		wantResult(t, result, CheckWritable, Failed, ReasonNotWritable)
		for _, want := range []string{
			fmt.Sprintf("uid %d", os.Geteuid()),
			fmt.Sprintf("gid %d", os.Getegid()),
			fmt.Sprintf("owned by %d:%d with mode 0555", os.Geteuid(), os.Getegid()),
			"create a file in",
			docsURL,
		} {
			if !strings.Contains(result.Message, want) {
				t.Errorf("the message does not contain %q: %s", want, result.Message)
			}
		}
	})

	t.Run("a directory that is missing fails with the system's error", func(t *testing.T) {
		result := checkWritable(filepath.Join(t.TempDir(), "missing"), probePod)

		wantResult(t, result, CheckWritable, Failed, ReasonWriteFailed)
		if !strings.Contains(result.Message, "no such file or directory") {
			t.Errorf("the message does not carry the error: %s", result.Message)
		}
	})
}

func TestWriteOutcome(t *testing.T) {
	full := &os.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}
	refused := &os.PathError{Op: "close", Path: "x", Err: syscall.EACCES}
	immutable := &os.PathError{Op: "remove", Path: "x", Err: syscall.EPERM}

	tests := []struct {
		name                          string
		writeErr, closeErr, removeErr error
		wantOutcome                   Outcome
		wantReason, wantAction        string
	}{
		{name: "no error", wantOutcome: Passed},
		{"a full volume fails the write", full, nil, nil, Failed, ReasonInsufficientSpace, "write to a file in"},
		{"a refusal that only shows when the file closes", nil, refused, nil, Failed, ReasonNotWritable, "close a file in"},
		{"a file that cannot be removed", nil, nil, immutable, Failed, ReasonWriteFailed, "remove a file from"},
		{"the first failing step decides", full, refused, immutable, Failed, ReasonInsufficientSpace, "write to a file in"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := writeOutcome(workMountPoint, test.writeErr, test.closeErr, test.removeErr)

			wantResult(t, result, CheckWritable, test.wantOutcome, test.wantReason)
			if !strings.Contains(result.Message, test.wantAction) {
				t.Errorf("the message %q does not name the step %q", result.Message, test.wantAction)
			}
		})
	}
}

func TestWriteFailure(t *testing.T) {
	const dir = workMountPoint
	pathError := func(errno syscall.Errno) error {
		return &os.PathError{Op: "open", Path: dir + "/.treebind-preflight-1", Err: errno}
	}

	tests := []struct {
		name       string
		err        error
		wantReason string
		wantInText string
	}{
		{"a read-only file system", pathError(syscall.EROFS), ReasonReadOnlyVolume, "read-only volume"},
		{"an access error", pathError(syscall.EACCES), ReasonNotWritable, "cannot create a file in /work"},
		{"an operation not permitted", pathError(syscall.EPERM), ReasonWriteFailed, "operation not permitted"},
		{"a full volume", pathError(syscall.ENOSPC), ReasonInsufficientSpace, "no space left on device"},
		{"a quota", pathError(syscall.EDQUOT), ReasonInsufficientSpace, "quota exceeded"},
		{"an input or output error", pathError(syscall.EIO), ReasonWriteFailed, "input/output error"},
		{"an error that is wrapped", fmt.Errorf("closing: %w", pathError(syscall.EROFS)), ReasonReadOnlyVolume, "read-only volume"},
		{"an error of another kind", errors.New("the disk is on fire"), ReasonWriteFailed, "the disk is on fire"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := writeFailure(CheckWritable, dir, "create a file in", test.err)

			wantResult(t, result, CheckWritable, Failed, test.wantReason)
			if !strings.Contains(result.Message, test.wantInText) {
				t.Errorf("the message %q does not contain %q", result.Message, test.wantInText)
			}
		})
	}
}
