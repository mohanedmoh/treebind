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

func TestVolume(t *testing.T) {
	t.Run("all four checks run on a mounted, writable volume", func(t *testing.T) {
		dir := tempDir(t)

		results := volume(context.Background(), dir, "grafana", probePod, mountTable(t, rootMountLine, mountLine(dir, "rw", fsExt4)))

		if len(results) != 4 {
			t.Fatalf("got %d results, want 4: %+v", len(results), results)
		}
		wantResult(t, results[0], CheckMount, Passed, "")
		wantResult(t, results[1], CheckWritable, Passed, "")
		wantResult(t, results[2], CheckGitDir, Passed, "")
		wantResult(t, results[3], CheckPOSIX, Passed, "")
		wantNoProbeLeft(t, dir)
	})

	t.Run("the writable check removes what a check of the same pod that was killed left at the root of the claim", func(t *testing.T) {
		dir := tempDir(t)
		left := filepath.Join(dir, testFileBase(probePod)+"_1")
		if err := os.WriteFile(left, []byte(leftContent), 0o600); err != nil {
			t.Fatal(err)
		}

		results := volume(context.Background(), dir, "", probePod, mountTable(t, rootMountLine, mountLine(dir, "rw", fsExt4)))

		wantResult(t, results[1], CheckWritable, Passed, "")
		if _, err := os.Lstat(left); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the file that a killed check left is still there: %v", err)
		}
	})

	t.Run("an object store refuses the volume before anything is written to it", func(t *testing.T) {
		dir := tempDir(t)

		results := volume(context.Background(), dir, "grafana", probePod,
			mountTable(t, rootMountLine, fuseMountLine(dir, "fuse.s3fs", "s3fs")))

		wantResult(t, results[0], CheckMount, Failed, ReasonObjectStoreVolume)
		for _, skipped := range results[1:] {
			wantResult(t, skipped, skipped.Check, Skipped, ReasonNotChecked)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Errorf("the volume holds %v (%v) after the checks refused it", entries, err)
		}
	})

	t.Run("the sub path reaches the Git directory check", func(t *testing.T) {
		withDir, wholeDir := tempDir(t), tempDir(t)
		table := mountTable(t, rootMountLine, mountLine(withDir, "rw", fsExt4), mountLine(wholeDir, "rw", fsExt4))

		withSubPath := volume(context.Background(), withDir, "grafana", probePod, table)
		wholeClaim := volume(context.Background(), wholeDir, "", probePod, table)

		wantResult(t, withSubPath[2], CheckGitDir, Passed, "")
		wantResult(t, wholeClaim[2], CheckGitDir, Passed, "")
		if strings.Contains(withSubPath[2].Message, "application can see") {
			t.Errorf("a Git directory beside the synced directory is described as visible: %s", withSubPath[2].Message)
		}
		if !strings.Contains(wholeClaim[2].Message, "application can see") {
			t.Errorf("a Git directory inside the synced directory is not described as visible: %s", wholeClaim[2].Message)
		}
	})

	t.Run("a failed mount check skips the three after it and says which failure", func(t *testing.T) {
		results := volume(context.Background(), tempDir(t), "grafana", probePod, mountTable(t, rootMountLine))

		if len(results) != 4 {
			t.Fatalf("got %d results, want 4: %+v", len(results), results)
		}
		wantResult(t, results[0], CheckMount, Failed, ReasonNotMounted)
		wantResult(t, results[1], CheckWritable, Skipped, ReasonNotChecked)
		wantResult(t, results[2], CheckGitDir, Skipped, ReasonNotChecked)
		wantResult(t, results[3], CheckPOSIX, Skipped, ReasonNotChecked)
		for _, skipped := range results[1:] {
			if !strings.Contains(skipped.Message, "the mount check failed ("+ReasonNotMounted+")") {
				t.Errorf("the skipped %s check does not name the failure that caused it: %s", skipped.Check, skipped.Message)
			}
		}
	})

	t.Run("a Git directory check that was interrupted leaves the probe untried: its directory is not known to be the agent's own", func(t *testing.T) {
		parent, cancel := context.WithCancel(context.Background())
		defer cancel()
		kept := takeBackState
		takeBackState = func(ctx context.Context, where layout.Layout) (*layout.TakenBack, error) {
			cancel()
			return kept(context.Background(), where)
		}
		t.Cleanup(func() { takeBackState = kept })
		dir := tempDir(t)
		// A check that is given up on goes on in the background, and has to be done before the directory is removed.
		t.Cleanup(func() { waitUntilQuiet(t, dir) })

		results := volume(parent, dir, "grafana", probePod, mountTable(t, rootMountLine, mountLine(dir, "rw", fsExt4)))

		wantResult(t, results[2], CheckGitDir, Skipped, ReasonNotChecked)
		wantResult(t, results[3], CheckPOSIX, Skipped, ReasonNotChecked)
		if !strings.Contains(results[3].Message, "not tried, because the gitdir check") {
			t.Errorf("the probe is not said to wait for the Git directory check: %s", results[3].Message)
		}
	})

	t.Run("a mount check that cannot tell still lets the others run", func(t *testing.T) {
		results := volume(context.Background(), tempDir(t), "grafana", probePod, noMountTable(t))

		wantResult(t, results[0], CheckMount, Skipped, ReasonNotChecked)
		wantResult(t, results[1], CheckWritable, Passed, "")
		wantResult(t, results[2], CheckGitDir, Passed, "")
		wantResult(t, results[3], CheckPOSIX, Passed, "")
	})

	t.Run("a mounted volume that cannot be written to fails the writable check and skips the Git directory", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root writes to a directory whatever its mode")
		}
		dir := tempDir(t)
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}

		results := volume(context.Background(), dir, "grafana", probePod, mountTable(t, rootMountLine, mountLine(dir, "rw", fsExt4)))

		wantResult(t, results[0], CheckMount, Passed, "")
		wantResult(t, results[1], CheckWritable, Failed, ReasonNotWritable)
		wantResult(t, results[2], CheckGitDir, Skipped, ReasonNotChecked)
		wantResult(t, results[3], CheckPOSIX, Skipped, ReasonNotChecked)
		if !strings.Contains(results[2].Message, "the writable check failed ("+ReasonNotWritable+")") {
			t.Errorf("the skipped check does not name the failure that caused it: %s", results[2].Message)
		}
	})

	t.Run("a link where the state directory should be fails the Git directory check and skips the probe", func(t *testing.T) {
		dir := tempDir(t)
		elsewhere := t.TempDir()
		if err := os.Symlink(elsewhere, dir+"/.treebind"); err != nil {
			t.Fatal(err)
		}

		results := volume(context.Background(), dir, "grafana", probePod, mountTable(t, rootMountLine, mountLine(dir, "rw", fsExt4)))

		wantResult(t, results[0], CheckMount, Passed, "")
		wantResult(t, results[1], CheckWritable, Passed, "")
		wantResult(t, results[2], CheckGitDir, Failed, ReasonGitDirUnsafe)
		wantResult(t, results[3], CheckPOSIX, Skipped, ReasonNotChecked)
		if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
			t.Errorf("the directory that the link points at holds %v (%v)", entries, err)
		}
	})
}

func TestRun(t *testing.T) {
	t.Run("returns what the check returns", func(t *testing.T) {
		want := Result{Check: "X", Outcome: Passed, Message: "fine"}

		got := run(context.Background(), "X", func() Result { return want })

		if got != want {
			t.Errorf("run returned %+v, want %+v", got, want)
		}
	})

	t.Run("gives up on a volume that does not answer in time", func(t *testing.T) {
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()

		started := time.Now()
		got := run(ctx, "X", func() Result {
			<-release
			return Result{Check: "X", Outcome: Passed, Message: "too late"}
		})

		wantResult(t, got, "X", Failed, ReasonTimedOut)
		if elapsed := time.Since(started); elapsed > 5*time.Second {
			t.Errorf("run waited %s for a check that hangs", elapsed)
		}
	})

	t.Run("keeps the result of a check that finished as the time ran out", func(t *testing.T) {
		want := Result{Check: "X", Outcome: Passed, Message: "just in time"}
		done := make(chan Result, 1)
		done <- want
		ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
		defer cancel()
		<-ctx.Done()

		// Both the result and the end of the context are ready. Whichever select
		// would pick, the finished check keeps its result.
		for range 100 {
			if got := await(ctx, "X", done); got != want {
				t.Fatalf("await returned %+v, want %+v", got, want)
			}
			done <- want
		}
	})

	t.Run("skips a check that is interrupted, which is not a failure of the volume", func(t *testing.T) {
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		got := run(ctx, "X", func() Result {
			<-release
			return Result{Check: "X", Outcome: Passed, Message: "too late"}
		})

		wantResult(t, got, "X", Skipped, ReasonNotChecked)
	})

	// A check that is started on a context that has ended would race with the end of it: one that finishes before the select of
	// await keeps its result, so the same call said Passed or Skipped by chance (#434), and it goes on in the background when
	// nobody waits for it. A check that is not started has no result to keep.
	for name, ended := range map[string]struct {
		context func() (context.Context, context.CancelFunc)
		outcome Outcome
		reason  string
	}{
		"cancelled": {func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		}, Skipped, ReasonNotChecked},
		"past its deadline": {func() (context.Context, context.CancelFunc) {
			return context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		}, Failed, ReasonTimedOut},
	} {
		t.Run("does not start a check on a context that is "+name, func(t *testing.T) {
			ctx, cancel := ended.context()
			defer cancel()
			started := make(chan struct{}, 1)

			got := run(ctx, "X", func() Result {
				started <- struct{}{}
				return Result{Check: "X", Outcome: Passed, Message: "ran"}
			})

			wantResult(t, got, "X", ended.outcome, ended.reason)
			// A check that was started would signal within microseconds, and one that was not never does.
			select {
			case <-started:
				t.Error("the check was started although its context had ended")
			case <-time.After(100 * time.Millisecond):
			}
		})
	}
}

func TestAnyFailed(t *testing.T) {
	tests := []struct {
		name    string
		results []Result
		want    bool
	}{
		{"no results", nil, false},
		{"all passed", []Result{{Outcome: Passed}, {Outcome: Passed}}, false},
		{"one skipped", []Result{{Outcome: Passed}, {Outcome: Skipped}}, false},
		{"one failed", []Result{{Outcome: Passed}, {Outcome: Failed}}, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := AnyFailed(test.results); got != test.want {
				t.Errorf("AnyFailed = %v, want %v", got, test.want)
			}
		})
	}
}

// waitUntilQuiet returns once nothing under dir has been made or removed for a short while, which is when the check that
// was given up on has ended.
func waitUntilQuiet(t *testing.T, dir string) {
	t.Helper()
	count := func() int {
		n := 0
		_ = filepath.WalkDir(dir, func(string, fs.DirEntry, error) error { n++; return nil })
		return n
	}
	last, still := count(), 0
	for deadline := time.Now().Add(10 * time.Second); still < 5 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if now := count(); now != last {
			last, still = now, 0
		} else {
			still++
		}
	}
}
