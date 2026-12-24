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

package commit

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/treebind/treebind/internal/agent/gittest"
)

func TestACommitThatTheKernelKilledForMemorySaysWhatToDo(t *testing.T) {
	binary, cgroup := gittest.KilledForMemoryAt(t, "update-index", "", "")
	w := newWorld(t, "", base, func(o *Options) { o.Git.Git, o.Git.Cgroup = binary, cgroup })
	w.write(fileNew, "new\n")

	_, err := w.committer.Commit(context.Background(), w.changes())

	var failure *Error
	if !errors.As(err, &failure) || failure.Reason != ReasonCommitFailed {
		t.Fatalf("error = %v, want a %s", err, ReasonCommitFailed)
	}
	for _, want := range []string{"128 MiB", "spec.agent.resources.limits.memory"} {
		if !strings.Contains(failure.Message, want) {
			t.Errorf("the message %q does not say %q", failure.Message, want)
		}
	}
}
