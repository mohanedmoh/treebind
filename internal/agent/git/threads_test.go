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
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// threadsOf is the value of pack.threads that every command of a Runner with the options gets.
func threadsOf(t *testing.T, o Options) string {
	t.Helper()
	r, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	args := r.command(context.Background(), []string{cmdVersion}).Args
	for i, arg := range args {
		if value, ok := strings.CutPrefix(arg, "pack.threads="); ok && i > 0 && args[i-1] == "-c" {
			found = append(found, value)
		}
	}
	if len(found) != 1 {
		t.Fatalf("pack.threads is given %q, want it once", found)
	}
	return found[0]
}

// A container that was given more memory gets its threads back, so that a fetch of a large repository, which needs the
// memory, does not take longer than the 30 minutes that a fetch has.
func TestARunnerGivesGitTheThreadsThatTheContainerHasMemoryFor(t *testing.T) {
	for _, c := range []struct {
		limit string
		want  int
	}{
		{limit: limit128Mi, want: 1},
		// 1 GiB: one thread, and one more for each of the three whole steps of 256 MiB above 128 MiB.
		{limit: "1073741824\n", want: min(4, runtime.GOMAXPROCS(0))},
		{limit: noMemoryLimit, want: 1},
		{limit: "", want: 1},
	} {
		dir, _ := fakeCgroup(t, eventsV2, c.limit)
		got := threadsOf(t, Options{GitDir: stateGitDir, WorkTree: fakeWorkDir, Git: gitPath, Cgroup: dir})
		if got != strconv.Itoa(c.want) {
			t.Errorf("with the limit %q Git is given %s threads, want %d", c.limit, got, c.want)
		}
	}
	if got := threadsOf(t, Options{GitDir: stateGitDir, WorkTree: fakeWorkDir, Git: gitPath}); got != "1" {
		t.Errorf("without a cgroup Git is given %s threads, want 1", got)
	}
}

func TestTheThreadsOfGitGrowWithTheMemoryOfTheContainer(t *testing.T) {
	const mi = int64(1 << 20)
	for _, c := range []struct {
		limit      int64
		processors int
		want       int
	}{
		// A limit that is not known, or none.
		{limit: 0, processors: 8, want: 1},
		{limit: 64 * mi, processors: 8, want: 1},
		// The default limit of the sync container, and every limit below the first step above it.
		{limit: 128 * mi, processors: 8, want: 1},
		{limit: 384*mi - 1, processors: 8, want: 1},
		{limit: 384 * mi, processors: 8, want: 2},
		{limit: 512 * mi, processors: 8, want: 2},
		{limit: 640 * mi, processors: 8, want: 3},
		{limit: 1024 * mi, processors: 8, want: 4},
		// No more than the processors that the container may use, nor than Git takes by itself.
		{limit: 4096 * mi, processors: 8, want: 8},
		{limit: 4096 * mi, processors: 1, want: 1},
		{limit: 64 << 30, processors: 64, want: 20},
	} {
		if got := packThreads(c.limit, c.processors); got != c.want {
			t.Errorf("packThreads(%d MiB, %d processors) = %d, want %d", c.limit/mi, c.processors, got, c.want)
		}
	}
}
