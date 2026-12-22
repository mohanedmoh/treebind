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

// Package owed keeps, across a restart, that the hooks of AfterPull have not been told yet of what a pull or the first checkout
// brought (docs/adr/0093). It is one ref in the agent's own Git directory: it is there while a run is owed, and is at what the
// checkout held when the hooks were last up to date. A ref, and not a file in the state directory, because Git then keeps the
// commit, and what the run is about is the difference between it and the checkout at the time of the run.
package owed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"

	"github.com/treebind/treebind/internal/agent/git"
)

// Ref is the ref that is there while a run is owed. It is a loose ref, as every ref of the agent is: the agent packs none, and
// git.VerifyGitDir refuses a file of packed refs.
const Ref = "refs/treebind/hook-from"

// objectID is what the file of a ref holds, SHA-1 or SHA-256.
var objectID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// maxRef is more than the file of a ref holds.
const maxRef = 256

// Read says whether a run is owed, and the commit, or the empty tree, that it is owed from. from is empty when the file of the ref
// is there and does not hold the id of an object: a run was owed, and nothing says from where. It reads the file and does not ask
// Git, which says of such a file only that there is no ref.
func Read(gitDir string) (from string, isOwed bool, err error) {
	root, err := os.OpenRoot(gitDir)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(Ref)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !info.Mode().IsRegular() {
		return "", false, fmt.Errorf("%s in %s is not a file", Ref, gitDir)
	}
	file, err := root.Open(Ref)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxRef))
	if err != nil {
		return "", false, err
	}
	if id := strings.TrimSpace(string(data)); objectID.MatchString(id) {
		return id, true, nil
	}
	return "", true, nil
}

// Set makes a run owed from the commit, or from nothing when from is empty, which is a checkout that has no commit, and says whether
// it is owed only from now on. A run that is owed already keeps its start: the hooks missed what came after it, and not only what comes
// now. A ref that cannot be read is made again, from nothing, and was owed already. The caller holds the writer lock.
func Set(ctx context.Context, runner *git.Runner, gitDir, from string) (began bool, err error) {
	before, wasOwed, err := Read(gitDir)
	if err != nil {
		return false, fmt.Errorf("the ref %s cannot be looked at: %w", Ref, err)
	}
	if wasOwed && before != "" {
		return false, nil
	}
	if wasOwed {
		if err := remove(gitDir); err != nil {
			return false, err
		}
		from = ""
	}
	if from == "" {
		// Written, and not only named: Git knows the empty tree by itself, and a command that reads the objects of every ref is not
		// to depend on that.
		out, err := runner.Run(ctx, "hash-object", "-w", "-t", "tree", "/dev/null")
		if err != nil {
			return false, fmt.Errorf("the empty tree for the ref %s cannot be written: %w", Ref, err)
		}
		from = strings.TrimSpace(string(out.Stdout))
	}
	if _, err := runner.Run(ctx, "update-ref", Ref, from, ""); err != nil {
		return false, fmt.Errorf("the ref %s cannot be written: %w", Ref, err)
	}
	return !wasOwed, nil
}

// Clear forgets the run, once the hooks have been told or there is nothing to tell them. The caller holds the writer lock.
func Clear(ctx context.Context, runner *git.Runner, gitDir string) error {
	from, isOwed, err := Read(gitDir)
	switch {
	case err != nil:
		return fmt.Errorf("the ref %s cannot be looked at: %w", Ref, err)
	case !isOwed:
		return nil
	case from == "":
		return remove(gitDir)
	}
	if _, err := runner.Run(ctx, "update-ref", "-d", Ref, from); err != nil {
		return fmt.Errorf("the ref %s cannot be removed: %w", Ref, err)
	}
	return nil
}

// remove removes the file of a ref that cannot be read. Git does not: it neither deletes nor moves a ref whose file is empty, which
// is what a machine that lost its power can leave.
func remove(gitDir string) error {
	root, err := os.OpenRoot(gitDir)
	if err == nil {
		defer func() { _ = root.Close() }()
		err = root.Remove(Ref)
	}
	if err != nil {
		return fmt.Errorf("the ref %s cannot be read, and its file cannot be removed: %w", Ref, err)
	}
	return nil
}
