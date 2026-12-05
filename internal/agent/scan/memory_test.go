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

package scan

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/gittest"
	"github.com/mohanedmoh/treebind/internal/agent/paths"
)

// A scan whose git status the kernel killed for memory says what to do, as the other steps do.
func TestAScanThatTheKernelKilledForMemorySaysWhatToDo(t *testing.T) {
	w := newWorld(t, "", map[string]string{fileA: "a\n"})
	filter, err := paths.NewFilter(nil, nil, w.l.NeverSynced(), paths.Options{})
	if err != nil {
		t.Fatal(err)
	}
	o := Options{Layout: w.l, Git: w.f.GitOptions(), Filter: filter}
	o.Git.Git, o.Git.Cgroup = gittest.KilledForMemoryAt(t, "status", "", "")
	scanner, err := New(o)
	if err != nil {
		t.Fatal(err)
	}

	_, err = scanner.Scan(context.Background())

	var failure *Error
	if !errors.As(err, &failure) || failure.Reason != ReasonScanFailed {
		t.Fatalf("error = %v, want a %s", err, ReasonScanFailed)
	}
	if !strings.HasSuffix(failure.Message, checkout.MemoryHint(failure.Err)) || !strings.Contains(failure.Message, "128 MiB") ||
		!strings.Contains(failure.Message, "spec.agent.resources.limits.memory") {
		t.Errorf("the message %q does not say what to do", failure.Message)
	}
}
