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

package checkout

import (
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/git"
)

// fetchCommand is the subcommand of the errors of the tests.
const fetchCommand = "fetch"

// killedFetch is the Error of a first fetch whose index-pack the kernel killed for memory, as Git 2.56.1 words it.
func killedFetch() *git.Error {
	return &git.Error{Subcommand: fetchCommand, ExitCode: 128, OOMKilled: true, MemoryLimit: 128 << 20,
		Stderr: "fatal: fetch-pack: invalid index-pack output"}
}

func TestAStepThatTheKernelKilledForMemorySaysWhatToDo(t *testing.T) {
	for _, reason := range []string{ReasonFetchFailed, ReasonCheckoutFailed} {
		got := fail(reason, "the branch main cannot be fetched: %v", killedFetch())
		if got.Reason != reason || got.Err == nil || !strings.HasSuffix(got.Message, MemoryHint) {
			t.Errorf("fail(%s) = %+v, want the reason kept and the hint", reason, got)
		}
		for _, want := range []string{"128 MiB", "invalid index-pack output", "spec.agent.resources.limits.memory",
			"docs/checkout.md#memory-and-room-for-a-large-repository"} {
			if !strings.Contains(got.Message, want) {
				t.Errorf("the message %q does not say %q", got.Message, want)
			}
		}
	}

	failed := &git.Error{Subcommand: fetchCommand, ExitCode: 128, Stderr: "fatal: fetch-pack: invalid index-pack output"}
	if got := fail(ReasonFetchFailed, "the branch main cannot be fetched: %v", failed); strings.Contains(got.Message, "memory") {
		t.Errorf("a fetch that was not killed says %q", got.Message)
	}
}
