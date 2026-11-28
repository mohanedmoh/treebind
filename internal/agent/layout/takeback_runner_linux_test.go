//go:build linux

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

package layout_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/gittest"
)

// The copies of the take-back hold what the files held when they were copied, also what a member of the group wrote through a
// handle that it opened while the directory was open, after the GitDir check had passed. That is not run: every Runner looks at
// the Git directory before every command (docs/adr/0019), and refuses it, and nothing that the config names runs.
func TestGitIsNotRunAgainstWhatAHandleWroteBeforeTheCopies(t *testing.T) {
	f := gittest.New(t)
	f.Publish("main", map[string]string{"app.conf": "x\n"})
	l := f.Layout("")
	if _, err := checkout.Open(context.Background(), f.CheckoutOptions(l, "main")); err != nil {
		t.Fatal(err)
	}

	walkForFSGroup(t, f.Claim)
	held, err := os.OpenFile(filepath.Join(l.GitDir, "config"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	if taken, err := l.TakeBack(context.Background()); err != nil || taken == nil {
		t.Fatalf("TakeBack() = %+v, %v, want the state directory closed", taken, err)
	}
	if err := git.VerifyGitDir(l.GitDir, l.WorkTree); err != nil {
		t.Fatalf("the content check after the first half = %v, want it passed", err)
	}

	ran := filepath.Join(t.TempDir(), "ran")
	script := filepath.Join(t.TempDir(), "planted")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+ran+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	planted := fmt.Sprintf("[core]\n\tsshCommand = %s\n\tfsmonitor = %s\n", script, script)
	if _, err := held.WriteString(planted); err != nil {
		t.Fatal(err)
	}
	if taken, err := l.FinishTakeBack(context.Background(), nil); err != nil || taken == nil {
		t.Fatalf("FinishTakeBack() = %+v, %v, want the files copied", taken, err)
	}

	runner, err := git.New(l.RunnerOptions(f.GitOptions()))
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"status", "--porcelain"}, {"ls-remote", f.URL}} {
		if _, err := runner.Run(context.Background(), args...); !errors.Is(err, git.ErrGitDirUntrusted) {
			t.Errorf("git %v after the copies = %v, want it refused for what the config holds", args, err)
		}
	}
	if _, err := checkout.Open(context.Background(), f.CheckoutOptions(l, "main")); err == nil {
		t.Error("checkout.Open() after the copies = nil, want it refused")
	}
	if _, err := os.Lstat(ran); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("what the planted config names ran: %v", err)
	}
}

// walkForFSGroup does to the claim what the kubelet does for a pod with an fsGroup.
func walkForFSGroup(t *testing.T, root string) {
	t.Helper()
	err := filepath.Walk(root, func(path string, info fs.FileInfo, err error) error {
		if err != nil || info.Mode()&fs.ModeSymlink != 0 {
			return err
		}
		mode := info.Mode() | 0o660
		if info.IsDir() {
			mode |= 0o110 | fs.ModeSetgid
		}
		return os.Chmod(path, mode)
	})
	if err != nil {
		t.Fatal(err)
	}
}
