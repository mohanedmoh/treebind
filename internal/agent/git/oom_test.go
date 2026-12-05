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

package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What the kernel writes in the files of a cgroup, as read in a container of the agent image under docker on Linux 5.15.
const (
	eventsV2       = "low 0\nhigh 0\nmax 12\noom 0\noom_kill 0\n"
	eventsV2Killed = "low 0\nhigh 0\nmax 40\noom 1\noom_kill 1\n"
	// eventsV2KilledFromAbove are those after a kill when something above the container ran out of memory, as the node or the
	// pod: the kill is counted, and no running out of the container's own limit.
	eventsV2KilledFromAbove = "low 0\nhigh 0\nmax 40\noom 0\noom_kill 1\n"
	oomControlV1            = "oom_kill_disable 0\nunder_oom 0\noom_kill 2\n"
	limit128Mi              = "134217728\n"
	noMemoryLimit           = "max\n"
	// invalidIndexPack is all that a fetch whose index-pack the kernel killed for memory writes, on Git 2.56.1.
	invalidIndexPack = "fatal: fetch-pack: invalid index-pack output"
	wantKilled128Mi  = "after the kernel killed a process that it started for using more than the memory limit of the " +
		"container, 128 MiB: " + invalidIndexPack
)

// fakeCgroup makes a directory that stands in for the one of the cgroup of a container of cgroup v2, with what its files of
// the events and of the limit hold, and returns it and the path of the events. A content that is empty leaves the file out.
func fakeCgroup(t *testing.T, events, limit string) (dir, eventsPath string) {
	t.Helper()
	dir = tempDir(t)
	eventsPath = filepath.Join(dir, "memory.events")
	cgroupFile(t, eventsPath, events)
	cgroupFile(t, filepath.Join(dir, "memory.max"), limit)
	return dir, eventsPath
}

// cgroupFile writes a file of a fake cgroup, and nothing when the content is empty.
func cgroupFile(t *testing.T, path, content string) {
	t.Helper()
	if content == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// inCgroup is a change of the options of a Runner that gives it the cgroup.
func inCgroup(dir string) func(*Options) { return func(o *Options) { o.Cgroup = dir } }

func TestTheKillsForMemoryAndTheLimitAreReadFromTheCgroup(t *testing.T) {
	const (
		v2Events, v2Limit = "memory.events", "memory.max"
		v1Events, v1Limit = "memory/memory.oom_control", "memory/memory.limit_in_bytes"
	)
	for _, tc := range []struct {
		name      string
		files     map[string]string
		kills     uint64
		counted   bool
		wantLimit int64
	}{
		{name: "cgroup v2", files: map[string]string{v2Events: eventsV2Killed, v2Limit: limit128Mi}, kills: 1, counted: true,
			wantLimit: 128 << 20},
		{name: "cgroup v2 without a limit", files: map[string]string{v2Events: eventsV2, v2Limit: noMemoryLimit}, counted: true},
		{name: "cgroup v1", files: map[string]string{v1Events: oomControlV1, v1Limit: "268435456\n"}, kills: 2, counted: true,
			wantLimit: 256 << 20},
		{name: "cgroup v1 without a limit", files: map[string]string{v1Events: oomControlV1, v1Limit: "9223372036854771712\n"},
			kills: 2, counted: true},
		{name: "a kernel of cgroup v1 before 4.13, without the count",
			files: map[string]string{v1Events: "oom_kill_disable 0\nunder_oom 0\n", v1Limit: limit128Mi}, wantLimit: 128 << 20},
		{name: "no cgroup files, as outside a container"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := tempDir(t)
			for name, content := range tc.files {
				cgroupFile(t, filepath.Join(dir, name), content)
			}
			if counts, counted := cgroup(dir).oomCounts(); counts.kills != tc.kills || counted != tc.counted {
				t.Errorf("oomCounts() = %+v, %v, want %d kills, %v", counts, counted, tc.kills, tc.counted)
			}
			if got := cgroup(dir).memoryLimit(); got != tc.wantLimit {
				t.Errorf("memoryLimit() = %d, want %d", got, tc.wantLimit)
			}
		})
	}

	t.Run("a Runner that is given no cgroup reads none", func(t *testing.T) {
		if counts, counted := cgroup("").oomCounts(); counts != (oomCounts{}) || counted {
			t.Errorf("oomCounts() = %+v, %v, want nothing counted", counts, counted)
		}
		if got := cgroup("").memoryLimit(); got != 0 {
			t.Errorf("memoryLimit() = %d, want none", got)
		}
		r, err := New(Options{GitDir: stateGitDir, WorkTree: fakeWorkDir, Git: gitPath})
		if err != nil || r.cgroup != "" {
			t.Errorf("a Runner without the option has the cgroup %q, %v, want none", r.cgroup, err)
		}
	})
}

// Only the count "oom" of the container's own cgroup says that the container ran out of its own limit. A kill by a limit
// above it, as that of the pod, or by the node, counts only the kill, and the message does not claim more than that. Tried
// on Linux 5.15: in a cgroup below one with the same limit, beside another, the one above ran out first, and the one below
// counted the kill and no "oom".
func TestAKillThatTheContainersOwnLimitDoesNotExplainIsNotBlamedOnIt(t *testing.T) {
	for _, tc := range []struct {
		name, events, limit, want string
	}{
		{name: "a kill from above", events: eventsV2KilledFromAbove, limit: limit128Mi,
			want: "after the kernel killed a process that it started for memory (the memory limit of the container is 128 MiB)"},
		{name: "a kill from above of a container without a limit", events: eventsV2KilledFromAbove, limit: noMemoryLimit,
			want: "after the kernel killed a process that it started for memory"},
		{name: "a running out of the container's limit", events: eventsV2Killed, limit: limit128Mi,
			want: "after the kernel killed a process that it started for using more than the memory limit of the container, 128 MiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, events := fakeCgroup(t, eventsV2, tc.limit)
			body := fmt.Sprintf("printf '%s' > '%s'\nexit 128", strings.ReplaceAll(tc.events, "\n", "\\n"), events)
			_, err := fakeGit(t, tempDir(t), body, inCgroup(dir)).Run(context.Background(), cmdFetch, "--", exampleURL)
			if !KilledForMemory(err) || err.Error() != "git fetch failed with exit status 128 "+tc.want {
				t.Errorf("the error says\n%v\nwant it to end with\n%s", err, tc.want)
			}
		})
	}

	t.Run("cgroup v1 counts no running out of the limit that tells", func(t *testing.T) {
		dir := tempDir(t)
		events := filepath.Join(dir, "memory", "memory.oom_control")
		cgroupFile(t, events, "oom_kill_disable 0\nunder_oom 0\noom_kill 0\n")
		cgroupFile(t, filepath.Join(dir, "memory", "memory.limit_in_bytes"), limit128Mi)
		_, err := fakeGit(t, tempDir(t), fmt.Sprintf("echo 'oom_kill 1' > '%s'\nexit 1", events), inCgroup(dir)).
			Run(context.Background(), cmdFetch, "--", exampleURL)
		if !KilledForMemory(err) || strings.Contains(err.Error(), "using more than") ||
			!strings.HasSuffix(err.Error(), "for memory (the memory limit of the container is 128 MiB)") {
			t.Errorf("got %v, want a kill for memory that blames no limit", err)
		}
	})
}

func TestACommandThatTheKernelKilledForMemorySaysSo(t *testing.T) {
	t.Run("a fetch whose index-pack was killed", func(t *testing.T) {
		dir, events := fakeCgroup(t, eventsV2, limit128Mi)
		// The kernel counts the kill while the command runs, and Git says only that index-pack wrote nothing.
		r := fakeGit(t, tempDir(t), fmt.Sprintf("{ echo 'oom 1'; echo 'oom_kill 1'; } > '%s'\necho '%s' >&2\nexit 128",
			events, invalidIndexPack), inCgroup(dir))
		_, err := r.Run(context.Background(), cmdFetch, "--", exampleURL)
		if !KilledForMemory(err) {
			t.Fatalf("got %v, want a kill for memory", err)
		}
		if e, _ := errors.AsType[*Error](err); e.MemoryLimit != 128<<20 || e.ExitCode != 128 {
			t.Errorf("the error has the limit %d and the exit status %d, want 128 MiB and 128", e.MemoryLimit, e.ExitCode)
		}
		if want := "git fetch failed with exit status 128 " + wantKilled128Mi; err.Error() != want {
			t.Errorf("the error says\n%s\nwant\n%s", err, want)
		}
	})

	t.Run("a limit that is not known", func(t *testing.T) {
		dir, events := fakeCgroup(t, eventsV2, "")
		r := fakeGit(t, tempDir(t), fmt.Sprintf("echo 'oom_kill 1' > '%s'\nexit 1", events), inCgroup(dir))
		_, err := r.Run(context.Background(), cmdCheckout, "main")
		if !KilledForMemory(err) || !strings.HasSuffix(err.Error(), "a process that it started for memory") {
			t.Errorf("got %v, want a kill for memory without a limit", err)
		}
	})

	for _, tc := range []struct {
		name, events, body string
		timeout            time.Duration
	}{
		{name: "a command that fails by itself", events: eventsV2, body: "echo 'fatal: not a git repository' >&2\nexit 128"},
		{name: "a command that fails where nothing counts the kills", body: "exit 128"},
		// The Runner kills a command at its timeout, which is not a kill for memory whatever else happened meanwhile.
		{name: "a command that the Runner stopped", events: eventsV2, body: "echo 'oom_kill 1' > '%s'\nwhile :; do :; done",
			timeout: 200 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, events := fakeCgroup(t, tc.events, limit128Mi)
			body := tc.body
			if strings.Contains(body, "%s") {
				body = fmt.Sprintf(body, events)
			}
			_, err := fakeGit(t, tempDir(t), body, inCgroup(dir)).RunTimeout(context.Background(), tc.timeout, cmdFetch, "--", exampleURL)
			if err == nil || KilledForMemory(err) || strings.Contains(err.Error(), "memory") {
				t.Errorf("got %v, want a failure that is not a kill for memory", err)
			}
		})
	}

	t.Run("a command that succeeds", func(t *testing.T) {
		dir, events := fakeCgroup(t, eventsV2, limit128Mi)
		runner := fakeGit(t, tempDir(t), fmt.Sprintf("echo 'oom_kill 1' > '%s'", events), inCgroup(dir))
		if _, err := runner.Run(context.Background(), cmdStatus); err != nil {
			t.Errorf("got %v, want no error", err)
		}
	})
}

// A Git that a signal ended has no exit status, and the message says which signal it was and not "exit status -1".
func TestAGitThatASignalEndedSaysWhichOne(t *testing.T) {
	_, err := fakeGit(t, tempDir(t), "kill -9 $$").Run(context.Background(), cmdFetch, "--", exampleURL)
	if err == nil || err.Error() != "git fetch was killed (signal 9)" {
		t.Errorf("got %v, want the signal named", err)
	}

	dir, events := fakeCgroup(t, eventsV2, limit128Mi)
	r := fakeGit(t, tempDir(t), fmt.Sprintf("{ echo 'oom 1'; echo 'oom_kill 1'; } > '%s'\nkill -9 $$", events), inCgroup(dir))
	_, err = r.Run(context.Background(), cmdFetch, "--", exampleURL)
	want := "git fetch was killed (signal 9) by the kernel for using more than the memory limit of the container, 128 MiB"
	if !KilledForMemory(err) || err.Error() != want {
		t.Errorf("the error says\n%v\nwant\n%s", err, want)
	}
}

// A command that the kernel killed for memory says nothing of the host by itself: the kill may come while Git still waits for a
// host that does not answer, as when the node runs short of memory. Only what came back before the kill, as the refs that
// ls-remote listed, says that the host answered, as for a command that failed for any other cause.
func TestAKillForMemorySaysOfTheHostOnlyWhatCameBackBeforeIt(t *testing.T) {
	for _, tc := range []struct {
		name, command, end string
		want               HostAnswer
	}{
		{name: "a fetch whose index-pack was killed", command: cmdFetch,
			end: "echo '" + invalidIndexPack + "' >&2\nexit 128", want: HostSaidNothing},
		{name: "a fetch that was killed", command: cmdFetch, end: "kill -9 $$", want: HostSaidNothing},
		{name: "a listing of refs that was killed after the host listed them", command: cmdLsRemote,
			end: "echo '0123456789012345678901234567890123456789\tHEAD'\nkill -9 $$", want: HostAnswered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, events := fakeCgroup(t, eventsV2, limit128Mi)
			r := fakeGit(t, tempDir(t), fmt.Sprintf("{ echo 'oom 1'; echo 'oom_kill 1'; } > '%s'\n%s", events, tc.end), inCgroup(dir))
			_, err := r.Run(context.Background(), tc.command, "--", exampleURL)
			if got := AnswerOf(err); !KilledForMemory(err) || got != tc.want {
				t.Errorf("AnswerOf(%v) = %v, want %v", err, got, tc.want)
			}
		})
	}
}
