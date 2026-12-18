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
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A volume whose executable bit cannot be trusted has the modes of its files ignored, so that a mode that the volume made
// up is never a change, and never committed.
func TestIgnoreFileModeHidesAChangeOfTheExecutableBit(t *testing.T) {
	root := t.TempDir()
	work, gitDir := filepath.Join(root, "work"), filepath.Join(root, "git")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	runner := func(ignore bool) *Runner {
		r, err := New(Options{GitDir: gitDir, WorkTree: work, IgnoreFileMode: ignore,
			Identity: Identity{Name: "Test", Email: "test@example.com"}})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	run := func(r *Runner, args ...string) string {
		out, err := r.Run(context.Background(), args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out.Stdout))
	}
	seeing := runner(false)
	run(seeing, "init", "--quiet", "--template=", "--initial-branch=main")
	script := filepath.Join(work, "run.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run(seeing, "add", "--", "run.sh")
	run(seeing, "commit", "--quiet", "-m", "one")
	if err := os.Chmod(script, 0o644); err != nil {
		t.Fatal(err)
	}

	if got := run(seeing, "status", "--porcelain"); got != "M run.sh" {
		t.Errorf("status with the modes = %q, want the change of the mode", got)
	}
	if got := run(runner(true), "status", "--porcelain"); got != "" {
		t.Errorf("status without the modes = %q, want none", got)
	}
}
