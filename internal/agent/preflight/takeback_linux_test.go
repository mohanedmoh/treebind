//go:build linux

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
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/layout"
)

// problemLink is what the take-back says of a link.
const problemLink = "is a link"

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

			// Until the files are copied under the writer lock, the next check says that they are still to be copied.
			again := checkGitDir(dir, subPath)
			wantResult(t, again, CheckGitDir, Passed, "")
			if !strings.Contains(again.Message, "once it holds the writer lock") {
				t.Errorf("the message of the check after = %q, want the copies still to be made", again.Message)
			}
			if _, err := where.FinishTakeBack(context.Background(), nil); err != nil {
				t.Fatal(err)
			}
			// Once they are, the check says nothing of a take-back.
			if after := checkGitDir(dir, subPath); after.Message != passedMessage(where) {
				t.Errorf("the message of the check after the take-back = %q, want %q", after.Message, passedMessage(where))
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
	for _, want := range []string{filepath.Join(where.GitDir, "refs/heads/planted"), problemLink, "fsGroup", docsPage} {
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

// The take-back is waited for, whatever the timeout of the checks: one that went on after the check gave up on it would change
// the state directory while the agent goes on. The GitDir check that follows has a timeout of its own.
func TestVolumeWaitsForTheTakeBack(t *testing.T) {
	dir := tempDir(t)
	checkTimeout = 50 * time.Millisecond
	t.Cleanup(func() { checkTimeout = Timeout })
	ended := false
	takeBackState = func(ctx context.Context, where layout.Layout) (*layout.TakenBack, error) {
		time.Sleep(4 * checkTimeout)
		ended = true
		// The short timeout is for the wait that this test is about. The GitDir check that follows does real work on the
		// file system, which a busy runner can take longer than that for, so it gets the timeout it has in the agent.
		checkTimeout = Timeout
		return where.TakeBack(ctx)
	}
	t.Cleanup(func() {
		takeBackState = func(ctx context.Context, where layout.Layout) (*layout.TakenBack, error) { return where.TakeBack(ctx) }
	})

	results := volume(context.Background(), dir, "", probePod, mountTable(t, rootMountLine, mountLine(dir, "rw", fsExt4)))

	if !ended {
		t.Fatal("volume() returned before the take-back ended")
	}
	wantResult(t, results[2], CheckGitDir, Passed, "")
}

// A take-back that is told to stop says that the check was interrupted.
func TestCheckGitDirSaysWhenTheTakeBackWasInterrupted(t *testing.T) {
	dir := tempDir(t)
	takeBackState = func(context.Context, layout.Layout) (*layout.TakenBack, error) { return nil, context.Canceled }
	t.Cleanup(func() {
		takeBackState = func(ctx context.Context, where layout.Layout) (*layout.TakenBack, error) { return where.TakeBack(ctx) }
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, refused := takeBack(ctx, dir, "")

	if refused == nil || refused.Outcome != Skipped || !errors.Is(ctx.Err(), context.Canceled) {
		t.Errorf("takeBack() when told to stop = %+v, want the check skipped", refused)
	}
}

// What puts right an entry that the take-back refused depends on the directory that it is in: emptying the Git directory does
// nothing for one in the state directory or in the directory of the lock.
func TestTheRemedyOfARefusalOfTheTakeBackFitsWhereTheEntryIs(t *testing.T) {
	where := layoutOf(t, tempDir(t), "")
	for _, tc := range []struct {
		path, want, not string
	}{
		{filepath.Join(where.GitDir, "refs/heads/planted"), "empty " + where.GitDir, ""},
		{filepath.Join(where.LockDir, "7"), "no sync pod", "empty "},
		{filepath.Join(where.StateDir, "updating"), "remove it", "empty "},
	} {
		got := remedy(where, &layout.UnsafeError{Path: tc.path, Problem: problemLink, Inside: true})
		if !strings.Contains(got, tc.want) || (tc.not != "" && strings.Contains(got, tc.not)) {
			t.Errorf("remedy() for %s = %q, want %q in it and not %q", tc.path, got, tc.want, tc.not)
		}
	}
	if got := remedy(where, &layout.UnsafeError{Path: where.GitDir, Inside: true, Remedy: "Do this"}); got != "Do this" {
		t.Errorf("remedy() of an error with its own = %q, want it", got)
	}
}
