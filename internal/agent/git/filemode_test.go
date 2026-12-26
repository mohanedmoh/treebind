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

// A volume that folds case gives a file back under the name that it was made with, whatever the repository calls it: with the
// case ignored, such a name is no new file, and nothing of a pair is committed. The config, which init writes for the volume
// that the Git directory is on, may not say so.
func TestIgnoreCaseKeepsAnotherSpellingOfATrackedNameFromBeingANewFile(t *testing.T) {
	root := t.TempDir()
	work, gitDir := filepath.Join(root, "work"), filepath.Join(root, "git")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	runner := func(ignore bool) *Runner {
		r, err := New(Options{GitDir: gitDir, WorkTree: work, IgnoreCase: ignore,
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
	plain := runner(false)
	run(plain, "init", "--quiet", "--template=", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(work, "README"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(plain, stage("README")...)
	run(plain, "commit", "--quiet", "-m", "one")
	// On a disk that keeps case the other spelling is a file of its own, which stands for the one that the volume gives back.
	if err := os.WriteFile(filepath.Join(work, "readme"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := run(plain, "status", "--porcelain", "--untracked-files=all"); got != "?? readme" {
		t.Errorf("status with the case = %q, want the new name", got)
	}
	if got := run(runner(true), "status", "--porcelain", "--untracked-files=all"); got != "" {
		t.Errorf("status without the case = %q, want none", got)
	}
}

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
	run(seeing, stage("run.sh")...)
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

func TestGitLooksAtTheFilesWithOneThreadOnlyWhenItIsTold(t *testing.T) {
	for _, one := range []bool{true, false} {
		r := fakeGit(t, tempDir(t), `echo "$@"`, func(o *Options) { o.OneThread = one })
		out, err := r.Run(context.Background(), cmdStatus)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(out.Stdout), "-c core.preloadIndex=false "); got != one {
			t.Errorf("OneThread = %t: the setting is there: %t\n%s", one, got, out.Stdout)
		}
	}
}
