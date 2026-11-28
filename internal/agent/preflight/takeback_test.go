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
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// walk does to the claim what the kubelet does for a pod with an fsGroup: every file but a link gets group read and write, and
// a directory group search and setgid as well (internal/agent/layout/fsgroup_test.go has the whole of it).
func walk(t *testing.T, root string) {
	t.Helper()
	err := filepath.Walk(root, func(path string, info fs.FileInfo, err error) error {
		if err != nil || info.Mode()&fs.ModeSymlink != 0 {
			return err
		}
		mode := info.Mode() | 0o660
		if info.IsDir() {
			mode |= 0o110 | fs.ModeSetgid
		}
		return os.Chmod(path, mode)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// After a walk for an fsGroup, the check takes the state directory back, says so, and runs the content check of the Git
// directory as always.
func TestCheckGitDirTakesBackAStateDirectoryThatAWalkOpened(t *testing.T) {
	for _, subPath := range []string{subGrafana, ""} {
		t.Run("sub path "+subPath, func(t *testing.T) {
			dir := tempDir(t)
			where := layoutOf(t, dir, subPath)
			fillGitDir(t, where)
			walk(t, dir)

			result := checkGitDir(dir, subPath)

			wantResult(t, result, CheckGitDir, Passed, "")
			for _, want := range []string{"took back", "fsGroup", passedMessage(where)} {
				if !strings.Contains(result.Message, want) {
					t.Errorf("the message does not say %q: %s", want, result.Message)
				}
			}
			for _, private := range []string{where.StateDir, where.GitDir, where.LockDir} {
				if info, err := os.Lstat(private); err != nil || info.Mode()&(0o077|fs.ModeSetgid) != 0 {
					t.Errorf("%s is not private after the check: %v, %v", private, info, err)
				}
			}

			// The next check finds it private, and says nothing of a take-back.
			again := checkGitDir(dir, subPath)
			wantResult(t, again, CheckGitDir, Passed, "")
			if again.Message != passedMessage(where) {
				t.Errorf("the message of the check after = %q, want %q", again.Message, passedMessage(where))
			}
		})
	}
}

// What a member of the group could put into the Git directory while it was open is refused by the content check after the
// take-back, and the message says both.
func TestCheckGitDirRefusesAfterTheTakeBackWhatTheContentCheckRefuses(t *testing.T) {
	dir := tempDir(t)
	where := layoutOf(t, dir, "")
	fillGitDir(t, where)
	walk(t, dir)
	writeIn(t, where, "hooks/post-checkout", "#!/bin/sh\n", 0o664)

	result := checkGitDir(dir, "")

	wantResult(t, result, CheckGitDir, Failed, ReasonGitDirUnsafe)
	for _, want := range []string{"took back", "post-checkout"} {
		if !strings.Contains(result.Message, want) {
			t.Errorf("the message does not say %q: %s", want, result.Message)
		}
	}
	if info, err := os.Lstat(where.StateDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the state directory is not closed after the refusal: %v, %v", info, err)
	}
}

// What the take-back refuses fails the check with GitDirUnsafe, names the file and says what to do.
func TestCheckGitDirRefusesWhatTheTakeBackRefuses(t *testing.T) {
	dir := tempDir(t)
	where := layoutOf(t, dir, "")
	fillGitDir(t, where)
	walk(t, dir)
	if err := os.Symlink("/etc/treebind/ssh/ssh-privatekey", filepath.Join(where.GitDir, "refs/heads/planted")); err != nil {
		t.Fatal(err)
	}

	result := checkGitDir(dir, "")

	wantResult(t, result, CheckGitDir, Failed, ReasonGitDirUnsafe)
	for _, want := range []string{filepath.Join(where.GitDir, "refs/heads/planted"), "is a link", "fsGroup", docsPage} {
		if !strings.Contains(result.Message, want) {
			t.Errorf("the message does not say %q: %s", want, result.Message)
		}
	}
	// It goes on refusing until it is put right.
	wantResult(t, checkGitDir(dir, ""), CheckGitDir, Failed, ReasonGitDirUnsafe)
	if err := os.Remove(filepath.Join(where.GitDir, "refs/heads/planted")); err != nil {
		t.Fatal(err)
	}
	if result := checkGitDir(dir, ""); result.Outcome != Passed || !strings.Contains(result.Message, "took back") {
		t.Errorf("the check after the link was removed = %+v, want it passed and the take-back named", result)
	}
}
