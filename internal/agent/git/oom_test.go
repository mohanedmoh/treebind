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
	oomControlV1   = "oom_kill_disable 0\nunder_oom 0\noom_kill 2\n"
	limit128Mi     = "134217728\n"
	// invalidIndexPack is all that a fetch whose index-pack the kernel killed for memory writes, on Git 2.56.1.
	invalidIndexPack = "fatal: fetch-pack: invalid index-pack output"
	wantKilled128Mi  = "after the kernel killed it, or a process that it started, for using more than the memory limit of the " +
		"container, 128 MiB: " + invalidIndexPack
)

// fakeCgroup points the Runner at files that stand in for those of the cgroup of the container, with what they hold, and
// returns the path of the count. A content that is empty leaves the file out.
func fakeCgroup(t *testing.T, events, limit string) (eventsPath string) {
	t.Helper()
	dir := tempDir(t)
	eventsPath, limitPath := filepath.Join(dir, "memory.events"), filepath.Join(dir, "memory.max")
	for path, content := range map[string]string{eventsPath: events, limitPath: limit} {
		if content == "" {
			continue
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	events0, limits0 := oomEventFiles, memoryLimitFiles
	oomEventFiles, memoryLimitFiles = []string{filepath.Join(dir, "missing"), eventsPath}, []string{limitPath}
	t.Cleanup(func() { oomEventFiles, memoryLimitFiles = events0, limits0 })
	return eventsPath
}

func TestTheKillsForMemoryAndTheLimitAreReadFromTheCgroup(t *testing.T) {
	for _, tc := range []struct {
		name, events, limit string
		kills               uint64
		counted             bool
		wantLimit           int64
	}{
		{name: "cgroup v2", events: eventsV2Killed, limit: limit128Mi, kills: 1, counted: true, wantLimit: 128 << 20},
		{name: "cgroup v2 without a limit", events: eventsV2, limit: "max\n", counted: true},
		{name: "cgroup v1", events: oomControlV1, limit: "268435456\n", kills: 2, counted: true, wantLimit: 256 << 20},
		{name: "cgroup v1 without a limit", events: oomControlV1, limit: "9223372036854771712\n", kills: 2, counted: true},
		{name: "a kernel of cgroup v1 before 4.13, without the count", events: "oom_kill_disable 0\nunder_oom 0\n", limit: limit128Mi,
			wantLimit: 128 << 20},
		{name: "no cgroup files, as outside a container", events: "", limit: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeCgroup(t, tc.events, tc.limit)
			if kills, counted := oomKills(); kills != tc.kills || counted != tc.counted {
				t.Errorf("oomKills() = %d, %v, want %d, %v", kills, counted, tc.kills, tc.counted)
			}
			if got := memoryLimit(); got != tc.wantLimit {
				t.Errorf("memoryLimit() = %d, want %d", got, tc.wantLimit)
			}
		})
	}
}

func TestACommandThatTheKernelKilledForMemorySaysSo(t *testing.T) {
	t.Run("a fetch whose index-pack was killed", func(t *testing.T) {
		events := fakeCgroup(t, eventsV2, limit128Mi)
		// The kernel counts the kill while the command runs, and Git says only that index-pack wrote nothing.
		r := fakeGit(t, tempDir(t), fmt.Sprintf("{ echo 'oom 1'; echo 'oom_kill 1'; } > '%s'\necho '%s' >&2\nexit 128",
			events, invalidIndexPack))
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
		events := fakeCgroup(t, eventsV2, "")
		r := fakeGit(t, tempDir(t), fmt.Sprintf("echo 'oom_kill 1' > '%s'\nexit 1", events))
		_, err := r.Run(context.Background(), cmdCheckout, "main")
		if !KilledForMemory(err) || !strings.HasSuffix(err.Error(), "a process that it started, for memory") {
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
			events := fakeCgroup(t, tc.events, limit128Mi)
			body := tc.body
			if strings.Contains(body, "%s") {
				body = fmt.Sprintf(body, events)
			}
			_, err := fakeGit(t, tempDir(t), body).RunTimeout(context.Background(), tc.timeout, cmdFetch, "--", exampleURL)
			if err == nil || KilledForMemory(err) || strings.Contains(err.Error(), "memory") {
				t.Errorf("got %v, want a failure that is not a kill for memory", err)
			}
		})
	}

	t.Run("a command that succeeds", func(t *testing.T) {
		events := fakeCgroup(t, eventsV2, limit128Mi)
		if _, err := fakeGit(t, tempDir(t), fmt.Sprintf("echo 'oom_kill 1' > '%s'", events)).Run(context.Background(), cmdStatus); err != nil {
			t.Errorf("got %v, want no error", err)
		}
	})
}
