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

package facts

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/test/conformance/report"
)

// The words of the status of a Treebind that the tests repeat.
const (
	statusTrue    = "True"
	statusUnknown = "Unknown"
	reasonInSync  = "InSync"
)

func TestInSyncIsSyncedAtTheTipOfTheRemoteAndReady(t *testing.T) {
	const tip = idTwo
	if !InSync(SyncState{Synced: statusTrue, Reason: reasonInSync, Commit: tip, Ready: statusTrue}, tip) {
		t.Error("InSync is false for a Treebind that is in sync at the tip and ready")
	}
	for name, state := range map[string]SyncState{
		"Synced Unknown":               {Synced: statusUnknown, Reason: "SyncPending", Commit: tip, Ready: statusTrue},
		"Synced False":                 {Synced: conditionFalse, Reason: "PushFailed", Commit: tip, Ready: conditionFalse},
		"in sync at an older commit":   {Synced: statusTrue, Reason: reasonInSync, Commit: idOne, Ready: statusTrue},
		"in sync and not ready":        {Synced: statusTrue, Reason: reasonInSync, Commit: tip, Ready: conditionFalse},
		"True with another reason":     {Synced: statusTrue, Reason: "Other", Commit: tip, Ready: statusTrue},
		"nothing read":                 {},
		"in sync at no commit, no tip": {Synced: statusTrue, Reason: reasonInSync, Ready: statusTrue},
	} {
		tipOf := tip
		if name == "in sync at no commit, no tip" {
			tipOf = ""
		}
		if InSync(state, tipOf) {
			t.Errorf("%s: InSync is true", name)
		}
	}
}

func TestParseSyncStateReadsTheFieldsOfSyncedPath(t *testing.T) {
	got := ParseSyncState("True|InSync|" + idTwo + "|True")
	want := SyncState{Synced: statusTrue, Reason: reasonInSync, Commit: idTwo, Ready: statusTrue}
	if got != want {
		t.Errorf("ParseSyncState = %+v, want %+v", got, want)
	}
	if got := ParseSyncState("Unknown|SyncPending"); got != (SyncState{Synced: statusUnknown, Reason: "SyncPending"}) {
		t.Errorf("ParseSyncState of a status with no commit = %+v", got)
	}
}

func TestLastFailedIsTheLastCheckOfTheGroupThatFailed(t *testing.T) {
	other := []report.Check{
		{Name: "volume/class-facts", Kind: report.Informational, Result: report.Fail},
		{Name: "done/git-push", Kind: report.Required, Result: report.Fail},
	}
	const one = "failure/one"
	failed := report.Check{Name: one, Kind: report.Required, Result: report.Fail}
	passed := report.Check{Name: "failure/two", Kind: report.Required, Result: report.Pass}
	skipped := report.Check{Name: "failure/three", Kind: report.Required, Result: report.Skipped, Reason: NotBackInSync(one)}
	again := report.Check{Name: "failure/four", Kind: report.Required, Result: report.Fail}
	for name, tc := range map[string]struct {
		checks []report.Check
		want   string
	}{
		// A check of another group that failed does not answer for the group: its first check fails on its own.
		"only other groups failed":                 {other, ""},
		"the check before failed":                  {append(slices.Clone(other), failed), one},
		"skipped after the one that failed":        {append(slices.Clone(other), failed, skipped), one},
		"a check passed after the one that failed": {append(slices.Clone(other), failed, passed), ""},
		"a check passed, and a later one failed":   {append(slices.Clone(other), failed, passed, again), "failure/four"},
		"none of the group ran":                    {nil, ""},
	} {
		if got := LastFailed(tc.checks, "failure"); got != tc.want {
			t.Errorf("%s: LastFailed = %q, want %q", name, got, tc.want)
		}
	}
}

// runBurst runs the script of a burst in a directory with the local shell, as the pod of the application does with busybox.
func runBurst(t *testing.T, root, stop string, most int) (output string, err error) {
	t.Helper()
	shell, lookErr := exec.LookPath("sh")
	if lookErr != nil {
		t.Skip("no sh to run the script with")
	}
	out, err := exec.Command(shell, "-c", BurstScript(root, "burst", stop, most, 10*time.Millisecond)).Output()
	return string(out), err
}

func TestBurstScriptWritesNumberedFilesAndSaysEachOnce(t *testing.T) {
	root := t.TempDir()
	output, err := runBurst(t, root, filepath.Join(root, "stop"), 4)
	if err != nil {
		t.Fatalf("the burst failed: %v", err)
	}
	if lines := strings.Fields(output); !reflect.DeepEqual(lines, []string{"0", "1", "2", "3"}) {
		t.Errorf("the burst printed %q, want the numbers of four files", lines)
	}
	for i := range 4 {
		data, err := os.ReadFile(filepath.Join(root, BurstFile("burst", i)))
		if err != nil || strings.TrimSpace(string(data)) != BurstContent("burst", i) {
			t.Errorf("file %d holds %q (%v), want %q", i, data, err, BurstContent("burst", i))
		}
	}
	entries, _ := os.ReadDir(filepath.Join(root, "burst"))
	if len(entries) != 4 {
		t.Errorf("the burst wrote %d files, want 4", len(entries))
	}
}

func TestBurstScriptWritesInADirectoryWhateverItsNameHolds(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh to run the script with")
	}
	root := t.TempDir()
	dir := `it's "a" $HOME ` + "`x`"
	script := BurstScript(root, dir, filepath.Join(root, "stop"), 2, 10*time.Millisecond)
	if out, err := exec.Command(shell, "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("the burst failed: %v: %s", err, out)
	}
	for i := range 2 {
		data, err := os.ReadFile(filepath.Join(root, BurstFile(dir, i)))
		if err != nil || strings.TrimSpace(string(data)) != BurstContent(dir, i) {
			t.Errorf("file %d holds %q (%v), want %q", i, data, err, BurstContent(dir, i))
		}
	}
}

func TestBurstScriptStopsAtTheStopFile(t *testing.T) {
	root := t.TempDir()
	stop := filepath.Join(root, "stop")
	if err := os.WriteFile(stop, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The script removes a stop file that an earlier burst left, so it writes until it is stopped again or reaches the most.
	output, err := runBurst(t, root, stop, 3)
	if err != nil || len(strings.Fields(output)) != 3 {
		t.Fatalf("a burst with an old stop file printed %q (%v), want three files", output, err)
	}
	shell, _ := exec.LookPath("sh")
	cmd := exec.Command(shell, "-c", BurstScript(root, "stopped", stop, 100000, 10*time.Millisecond))
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	first := make([]byte, 2)
	if _, err := pipe.Read(first); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stop, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the burst that was stopped ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the burst did not stop at the stop file")
	}
}

func TestBurstScriptEndsWithItsCodeWhenAWriteFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes in a directory that is not writable")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "burst"), 0o500); err != nil {
		t.Fatal(err)
	}
	output, err := runBurst(t, root, filepath.Join(root, "stop"), 4)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != BurstWriteFailed {
		t.Fatalf("a burst whose write fails ended with %v, want the code %d", err, BurstWriteFailed)
	}
	if strings.TrimSpace(output) != "" {
		t.Errorf("a burst whose first write failed printed %q", output)
	}
}

func TestTheCodeOfAFailedWriteIsNoneThatKubectlOrTheShellGive(t *testing.T) {
	// kubectl ends with 1 for its own errors and passes on the code of the command, sh ends with 2 for a misuse, 126 and 127 when it
	// cannot run a command, and 128 and more for a signal: none of them may be read as a write that the volume refused.
	if BurstWriteFailed <= 2 || BurstWriteFailed >= 126 {
		t.Errorf("BurstWriteFailed is %d, which kubectl or the shell give for a failure of their own", BurstWriteFailed)
	}
}
