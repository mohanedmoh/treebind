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

package gittest

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/git"
)

// Every command that the stand-in kills is counted, as the kernel counts every kill: the second is a kill for memory too.
func TestEveryCommandThatKilledForMemoryAtKillsIsCountedAsAKill(t *testing.T) {
	binary, cgroup := KilledForMemoryAt(t, "fetch", "", "fatal: fetch-pack: invalid index-pack output\n")
	work := TempDir(t)
	if err := os.Mkdir(filepath.Join(work, "files"), 0o755); err != nil {
		t.Fatal(err)
	}
	runner, err := git.New(git.Options{GitDir: filepath.Join(work, "git"), WorkTree: filepath.Join(work, "files"), Git: binary, Cgroup: cgroup})
	if err != nil {
		t.Fatal(err)
	}
	for try := 1; try <= 3; try++ {
		_, err := runner.Run(context.Background(), "fetch", "--", "ssh://localhost/remote.git")
		if !git.KilledForMemory(err) {
			t.Errorf("try %d: %v, want a kill for memory", try, err)
		}
	}
	events, err := os.ReadFile(filepath.Join(cgroup, "memory.events"))
	if err != nil || string(events) != "oom 3\noom_kill 3\n" {
		t.Errorf("the cgroup counts %q, %v, want three kills", events, err)
	}
}
