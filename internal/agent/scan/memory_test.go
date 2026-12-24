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
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/agent/checkout"
	"github.com/treebind/treebind/internal/agent/gittest"
	"github.com/treebind/treebind/internal/agent/paths"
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

// The kernel ends the container of an agent that holds too much, and with it the Git that it runs. What Git writes of a file
// that changed is longer than its name, so that a scan of many files that held it would hold a multiple of what it needs.
func TestAScanHoldsTheNamesOfTheFilesAndNotWhatGitWritesOfThem(t *testing.T) {
	const files = 50_000
	w := newWorld(t, "", map[string]string{fileA: "a\n"})
	filter, err := paths.NewFilter(nil, nil, w.l.NeverSynced(), paths.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var listed bytes.Buffer
	for i := range files {
		fmt.Fprintf(&listed, "1 .M N... 100644 100644 100644 %040d %040d dir/%020d\x00", i, i, i)
	}
	dir := t.TempDir()
	list, stand := filepath.Join(dir, "list"), filepath.Join(dir, "git")
	if err := os.WriteFile(list, listed.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stand, []byte("#!/bin/sh\nexec cat '"+list+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	written := uint64(listed.Len())
	listed = bytes.Buffer{}
	o := Options{Layout: w.l, Git: w.f.GitOptions(), Filter: filter}
	o.Git.Git = stand
	scanner, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	// With a collector that runs all the time the heap is what is held.
	defer debug.SetGCPercent(debug.SetGCPercent(1))
	runtime.GC()
	heap := func() uint64 {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before, most := heap(), uint64(0)
	done, sampled := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(sampled)
		for {
			most = max(most, heap())
			select {
			case <-done:
				return
			case <-time.After(100 * time.Microsecond):
			}
		}
	}()

	got, err := scanner.Scan(context.Background())
	close(done)
	<-sampled

	if err != nil || len(got.Changes) != files {
		t.Fatalf("the scan found %d files and %v, want %d", len(got.Changes), err, files)
	}
	if held := most - before; held > written*2 {
		t.Errorf("the scan held %d bytes at most, of the %d that Git wrote, want less than twice of them", held, written)
	}
}
