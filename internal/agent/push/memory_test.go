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

package push

import (
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/gittest"
)

// A push whose pack-objects the kernel killed sends part of a pack, and the repository answers that it could not unpack it,
// which Git writes as a rejection of the host. It is a push that failed for memory. The words are those of Git 2.34.1 when
// its pack-objects is killed with SIGKILL as it sends the pack.
func TestAPushThatTheKernelKilledForMemoryIsNotARefusalOfTheHost(t *testing.T) {
	binary, cgroup := gittest.KilledForMemoryAt(t, "push",
		"To ssh://localhost/remote.git\n!\tHEAD:refs/heads/main\t[remote rejected] (unpacker error)\n",
		"error: pack-objects died of signal 9\nremote: fatal: early EOF\nerror: remote unpack failed: unpack-objects abnormal exit\n")
	w := newWorld(t, base, func(o *Options) { o.Git.Git, o.Git.Cgroup = binary, cgroup })
	w.commit(fileA, "a, changed\n")

	_, err := w.push()

	failure := w.wantFailure(err, ReasonPushFailed)
	for _, want := range []string{"died of signal 9", "128 MiB", "spec.agent.resources.limits.memory"} {
		if !strings.Contains(failure.Message, want) {
			t.Errorf("the message %q does not say %q", failure.Message, want)
		}
	}
}
