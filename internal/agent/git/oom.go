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
	"path/filepath"
	"strconv"
	"strings"
)

// cgroup is the directory of the cgroup of the container (Options.Cgroup), /sys/fs/cgroup in a pod, or empty, and then
// nothing of it is read.
type cgroup string

// The files of a cgroup that the Runner reads, relative to its directory: those of cgroup v2, then those of cgroup v1.
var (
	// oomEventFiles are where the kernel counts the processes of the container that it killed for memory, in a line
	// "oom_kill <count>". memory.oom_control of cgroup v1 has the count from Linux 4.13.
	oomEventFiles = []string{"memory.events", "memory/memory.oom_control"}
	// memoryLimitFiles keep the memory limit of the container.
	memoryLimitFiles = []string{"memory.max", "memory/memory.limit_in_bytes"}
)

// read returns what the first of the files that can be read holds, and false when none can.
func (c cgroup) read(files []string) (string, bool) {
	if c == "" {
		return "", false
	}
	for _, name := range files {
		if data, err := os.ReadFile(filepath.Join(string(c), name)); err == nil {
			return string(data), true
		}
	}
	return "", false
}

// oomCounts are the counts of a cgroup that tell a kill for memory, and what ran out.
type oomCounts struct {
	// kills is how many processes of the container the kernel has killed for memory, whatever ran out of it: the container's
	// own limit, one above it, as that of the pod, or the node.
	kills uint64
	// overLimit is how many times the container's own limit left it no memory to go on with, the line "oom" of memory.events.
	// cgroup v1 has no such count, and it stays zero there. It rises only for the container's own limit, and in a pod whose
	// limit is the sum of those of its containers the pod's can run out first, which only the pod counts.
	overLimit uint64
}

// oomCounts returns the counts so far, and false when no file says how many processes were killed.
func (c cgroup) oomCounts() (oomCounts, bool) {
	data, ok := c.read(oomEventFiles)
	if !ok {
		return oomCounts{}, false
	}
	kills, ok := count(data, "oom_kill")
	overLimit, _ := count(data, "oom")
	return oomCounts{kills: kills, overLimit: overLimit}, ok
}

// count returns the number of the line "<name> <number>" of a file of a cgroup, and false when it has none.
func count(data, name string) (uint64, bool) {
	for line := range strings.Lines(data) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), name+" "); ok {
			n, err := strconv.ParseUint(value, 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}

// noLimit is where a memory limit of cgroup v1 that is not set begins: the kernel writes the largest number that it holds,
// rounded down to a page, which no node has.
const noLimit = 1 << 62

// memoryLimit returns the memory limit of the container in bytes, or zero when it has none or no file says. cgroup v2 writes
// "max" for none.
func (c cgroup) memoryLimit() int64 {
	data, ok := c.read(memoryLimitFiles)
	if !ok {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(data), 10, 64)
	if err != nil || n <= 0 || n >= noLimit {
		return 0
	}
	return n
}

// MemoryLimit is the memory limit of the container whose cgroup is mounted at the directory, in bytes, or zero when it has none
// or no file says.
func MemoryLimit(dir string) int64 { return cgroup(dir).memoryLimit() }

// memoryText says why a process was killed for memory, with the memory limit of the container in MiB, as Kubernetes writes
// 128Mi, when it is known. Only a kill that the container's own count says its limit left no memory for is blamed on the
// limit: the node, or a limit above the container's, kills a process of a container that is within its own too.
func memoryText(overLimit bool, limit int64) string {
	size := ""
	switch {
	case limit <= 0:
	case limit%(1<<20) == 0:
		size = fmt.Sprintf("%d MiB", limit>>20)
	default:
		size = fmt.Sprintf("%.1f MiB", float64(limit)/(1<<20))
	}
	switch {
	case overLimit && size != "":
		return "for using more than the memory limit of the container, " + size
	case overLimit:
		return "for using more than the memory limit of the container"
	case size != "":
		return "for memory (the memory limit of the container is " + size + ")"
	}
	return "for memory"
}

// KilledForMemory reports whether err is the Error of a command that failed after the kernel killed a process of the container
// for memory while it ran: Git, or a process that it started. Git words such an end in ways that do not say why: a fetch whose
// index-pack was killed says "fetch-pack: invalid index-pack output". The agent runs one Git command at a time (docs/adr/0024)
// and nothing else runs in the sync container, so a kill while the command ran is a kill of the command. It is only seen where
// the kernel kills the largest process of the container, Git, and the agent goes on: on cgroup v1, or where the kubelet has
// singleProcessOOMKill set. Without it the kubelet has the kernel kill every process of the container at once on cgroup v2,
// from Kubernetes 1.28, so the agent is killed with Git and the operator says SyncPodOOMKilled (docs/adr/0039). What ran
// out of memory is in Error.OverLimit, as far as the cgroup of the container can tell.
func KilledForMemory(err error) bool {
	e, ok := errors.AsType[*Error](err)
	return ok && e.OOMKilled
}
