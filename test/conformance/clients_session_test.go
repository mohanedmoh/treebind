//go:build conformance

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

package conformance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// The sessions of the clients are tried here without a cluster, with a kubectl that runs the script of `kubectl exec -i <pod> -- sh
// -c <script>` in a shell of the machine: go test -tags=conformance -run TestSession ./test/conformance/. A run of the suite, which
// has a class, skips them.
func fakeKubectl(t *testing.T) {
	t.Helper()
	if os.Getenv("STORAGE_CLASS") != "" {
		t.Skip("a run of the suite against a cluster")
	}
	dir := t.TempDir()
	// The last argument is the script.
	script := "#!/bin/sh\nfor last; do :; done\nexec sh -c \"$last\"\n"
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil { // #nosec G306 -- a program of the test
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestSessionSaysLinesTakesLinesAndEnds(t *testing.T) {
	fakeKubectl(t)
	ctx := context.Background()
	s, err := startSession(ctx, "pod", "echo ready; read -r word; echo \"got $word\"; echo done")
	if err != nil {
		t.Fatal(err)
	}
	defer s.stop()
	if line, _, err := s.await(ctx, readyLine, 10*time.Second, readyLine); err != nil || line != readyLine {
		t.Fatalf("await = %q, %v", line, err)
	}
	if err := s.send(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	if line, _, err := s.await(ctx, "the word", 10*time.Second, "got"); err != nil || line != "got go" {
		t.Fatalf("await = %q, %v", line, err)
	}
	lines, err := s.finish(ctx, "the end", 10*time.Second)
	if err != nil || !slices.Equal(lines, []string{readyLine, "got go", "done"}) {
		t.Errorf("finish = %q, %v", lines, err)
	}
}

func TestSessionThatEndedWithTheCheckSaysSoWhenItIsSentALine(t *testing.T) {
	fakeKubectl(t)
	ctx, cancel := context.WithCancel(context.Background())
	s, err := startSession(ctx, "pod", "echo ready; read -r word")
	if err != nil {
		t.Fatal(err)
	}
	defer s.stop()
	if _, _, err := s.await(ctx, readyLine, 10*time.Second, readyLine); err != nil {
		t.Fatal(err)
	}
	cancel()
	<-s.ended
	// The end of the check is told by its context, as the time of the check or an interrupt, and not as a problem of the run.
	if err := s.send(ctx, "go"); !errors.Is(err, context.Canceled) {
		t.Errorf("send after the end of the check = %v, want the end of its context", err)
	}
}

func TestSessionFailsTheCheckWhenTheScriptEndsBeforeItSaysTheLine(t *testing.T) {
	fakeKubectl(t)
	ctx := context.Background()
	s, err := startSession(ctx, "pod", "echo something else")
	if err != nil {
		t.Fatal(err)
	}
	defer s.stop()
	_, _, err = s.await(ctx, "the line", 10*time.Second, readyLine)
	if _, ok := errors.AsType[*checkFailure](err); !ok {
		t.Errorf("await = %v, want a failure of the check", err)
	}
}

// The end of the context kills kubectl, so the script ends at the same moment: what the session says is the end of the context,
// which the suite tells as an interrupt or as the check out of time, and never a failure of the class.
func TestSessionTellsTheEndOfTheContextAndNotTheEndOfTheScriptThatItCaused(t *testing.T) {
	fakeKubectl(t)
	for round := range 40 {
		ctx, cancel := context.WithCancel(context.Background())
		s, err := startSession(ctx, "pod", "echo ready; exec sleep 30")
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.await(ctx, readyLine, 10*time.Second, readyLine); err != nil {
			t.Fatal(err)
		}
		cancel()
		<-s.ended
		if _, _, err := s.await(ctx, "a line that does not come", 10*time.Second, "never"); !errors.Is(err, context.Canceled) {
			t.Fatalf("round %d: await = %v, want the end of the context", round, err)
		}
		if _, err := s.finish(ctx, "the end", 10*time.Second); !errors.Is(err, context.Canceled) {
			t.Fatalf("round %d: finish = %v, want the end of the context", round, err)
		}
		s.stop()
	}
}
