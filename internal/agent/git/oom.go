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
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// The files of the cgroup of the container in which the kernel counts the processes of the container that it killed for memory,
// in a line "oom_kill <count>", and keeps its memory limit: those of cgroup v2, then those of cgroup v1, whose memory.oom_control
// has the count from Linux 4.13. In a container /sys/fs/cgroup is the cgroup of the container. Tests replace them.
var (
	oomEventFiles    = []string{"/sys/fs/cgroup/memory.events", "/sys/fs/cgroup/memory/memory.oom_control"}
	memoryLimitFiles = []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"}
)

// oomKills returns how many processes of the container the kernel has killed for memory so far, and false when no file says.
func oomKills() (uint64, bool) {
	for _, path := range oomEventFiles {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for line := range strings.Lines(string(data)) {
			if count, ok := strings.CutPrefix(strings.TrimSpace(line), "oom_kill "); ok {
				n, err := strconv.ParseUint(count, 10, 64)
				return n, err == nil
			}
		}
	}
	return 0, false
}

// noLimit is where a memory limit of cgroup v1 that is not set begins: the kernel writes the largest number that it holds,
// rounded down to a page, which no node has.
const noLimit = 1 << 62

// memoryLimit returns the memory limit of the container in bytes, or zero when it has none or no file says. cgroup v2 writes
// "max" for none.
func memoryLimit() int64 {
	for _, path := range memoryLimitFiles {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
		if err != nil || n <= 0 || n >= noLimit {
			return 0
		}
		return n
	}
	return 0
}

// memoryText is a memory limit for a message, in MiB as Kubernetes writes 128Mi, or the words for one that is not known.
func memoryText(limit int64) string {
	switch {
	case limit <= 0:
		return "for memory"
	case limit%(1<<20) == 0:
		return fmt.Sprintf("for using more than the memory limit of the container, %d MiB", limit>>20)
	}
	return fmt.Sprintf("for using more than the memory limit of the container, %.1f MiB", float64(limit)/(1<<20))
}

// KilledForMemory reports whether err is the Error of a command that failed after the kernel killed a process of the container
// for memory while it ran: Git, or a process that it started. Git words such an end in ways that do not say why: a fetch whose
// index-pack was killed says "fetch-pack: invalid index-pack output". The agent runs one Git command at a time (docs/adr/0024)
// and nothing else runs in the sync container, so a kill while the command ran is a kill of the command. It is only seen where
// the kernel kills the largest process of the container, Git, and the agent goes on: on cgroup v1, or where the kubelet has
// singleProcessOOMKill set. Without it the kubelet has the kernel kill every process of the container at once on cgroup v2,
// from Kubernetes 1.28, so the agent is killed with Git and the operator says SyncPodOOMKilled (docs/adr/0039).
func KilledForMemory(err error) bool {
	e, ok := errors.AsType[*Error](err)
	return ok && e.OOMKilled
}
