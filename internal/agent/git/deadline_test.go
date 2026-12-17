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
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// Every call to Git has a deadline (FR-20, #77): the agent starts git only through the Runner (docs/adr/0013), and the
// Runner gives each command the timeout of the call, or its own when the call gives none, and its own is
// DefaultTimeout when the options give none. A call that does not answer ends at its deadline, and a probe of the Git
// host follows it (docs/adr/0058).

func TestEveryWayOfTheRunnerToRunACommandGivesItADeadline(t *testing.T) {
	log := &runningLog{}
	r := fakeGit(t, tempDir(t), "exit 0", func(o *Options) { o.Timeout = 0; o.Running = log.running })
	ctx := context.Background()

	if _, err := r.Run(ctx, cmdStatus); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunTimeout(ctx, 0, cmdStatus); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunTimeout(ctx, -1, cmdStatus); err != nil {
		t.Fatal(err)
	}
	if err := r.Each(ctx, func(string) error { return nil }, cmdStatus); err != nil {
		t.Fatal(err)
	}
	if err := r.Stream(ctx, 0, io.Discard, cmdStatus); err != nil {
		t.Fatal(err)
	}

	start := "start " + DefaultTimeout.String()
	log.want(t, start, "end", start, "end", start, "end", start, "end", start, "end")
}

// processStarts are the functions that start a program.
var processStarts = map[string]bool{
	"exec.Command": true, "exec.CommandContext": true, "os.StartProcess": true,
	"syscall.ForkExec": true, "syscall.StartProcess": true, "syscall.Exec": true,
}

func TestNothingOfTheAgentButTheRunnerStartsAProgram(t *testing.T) {
	fileSet := token.NewFileSet()
	roots := []string{filepath.Join(".."), filepath.Join("..", "..", "..", "cmd", "agent")}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			// The Runner itself, and the packages that tests use to make repositories with plain Git and keys with gpg, which
			// the agent does not build in.
			if entry.IsDir() && (path == filepath.Join("..", "git") || path == filepath.Join("..", "gittest") ||
				path == filepath.Join("..", "pgptest")) {
				return filepath.SkipDir
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fileSet, path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if pkg, ok := selector.X.(*ast.Ident); ok && processStarts[pkg.Name+"."+selector.Sel.Name] {
					t.Errorf("%s starts a program with %s.%s: Git runs only through the Runner, which gives it a deadline",
						fileSet.Position(call.Pos()), pkg.Name, selector.Sel.Name)
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatalf("reading %s: %v", root, err)
		}
	}
}
