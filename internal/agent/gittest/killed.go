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
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// KilledAfter is a stand-in for git, for the Git option of a Runner, that runs what it is asked, and after the nth command that
// has the subcommand among its arguments has run is the end of what Git can do: every command from then on fails without running,
// so that nothing the agent would do to clean up after itself hides what is left. It is what an agent that is killed between two
// writes leaves. It uses what a shell has built in and Git, because the tests run in the image of the agent too, which has no
// cat, rm or mktemp.
func KilledAfter(t *testing.T, subcommand string, n int) string {
	t.Helper()
	dir := TempDir(t)
	binary := filepath.Join(dir, "git")
	script := fmt.Sprintf(`#!/bin/sh
D='%s'
if [ -e "$D/dead" ]; then echo 'the agent was killed' >&2; exit 137; fi
hit=
for arg in "$@"; do
  if [ "$arg" = '%s' ]; then hit=yes; fi
done
'%s' "$@"
rc=$?
if [ -n "$hit" ]; then
  : > "$D/hit.$$"
  count=0
  for f in "$D"/hit.*; do [ -e "$f" ] && count=$((count+1)); done
  if [ "$count" -ge %d ]; then : > "$D/dead"; fi
fi
exit $rc
`, dir, subcommand, Binary(t), n)
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return binary
}

// KilledForMemoryAt is a stand-in for git, for the Git option of a Runner, and the directory of a fake cgroup of a container
// with a memory limit of 128 MiB, for its Cgroup option. It runs what it is asked, but not the command that has the
// subcommand among its arguments: for each such one it counts one more running out of the limit and one more kill for memory
// in the cgroup, as of a process that the command started, writes stdout and stderr to its standard output and standard
// error, and fails with the status 1. Neither text holds a single quote. It uses what a shell has built in and Git, because
// the tests run in the image of the agent too.
func KilledForMemoryAt(t *testing.T, subcommand, stdout, stderr string) (binary, cgroup string) {
	t.Helper()
	cgroup = TempDir(t)
	events := filepath.Join(cgroup, "memory.events")
	for path, content := range map[string]string{events: "oom 0\noom_kill 0\n", filepath.Join(cgroup, "memory.max"): "134217728\n"} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	binary = filepath.Join(TempDir(t), "git")
	script := fmt.Sprintf(`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = '%[1]s' ]; then
    oom=0 kills=0
    while read -r key value; do
      if [ "$key" = oom ]; then oom=$value; fi
      if [ "$key" = oom_kill ]; then kills=$value; fi
    done < '%[2]s'
    { echo "oom $((oom + 1))"; echo "oom_kill $((kills + 1))"; } > '%[2]s'
    printf '%%s' '%[3]s'
    printf '%%s' '%[4]s' >&2
    exit 1
  fi
done
exec '%[5]s' "$@"
`, subcommand, events, stdout, stderr, Binary(t))
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return binary, cgroup
}
