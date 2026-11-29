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

package push

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/paths"
)

// The guard of the scope (docs/adr/0053). Before a push, every commit that it would send is checked against what the Treebind
// syncs: the filter that the scan is given, and for a directory of the repository that directory. A commit that changes a path
// outside it is one that the agent did not make from the application's files, and is not sent. What is sent is what the
// repository's branch lacks, which the repository itself says, and not the tracking ref, which is a file of the state directory.

const (
	// maxCheckedCommits is the most commits that one push may send. Each is checked with a command of its own, and a push of
	// more is refused rather than sent unchecked. It is the most that spec.commit.maxPerHour admits in an hour.
	maxCheckedCommits = 10000

	// maxNamedPaths is how many of the paths outside the scope of one commit a message names, and maxPathText how many bytes
	// of each.
	maxNamedPaths = 3
	maxPathText   = 200

	// modeGitlink is the mode of a submodule in a tree.
	modeGitlink = "160000"

	revList = "rev-list"

	// recoveryHint says what a person does about a push out of the scope.
	recoveryHint = ". The agent never commits such a path, so the commit is one that it did not make from the application's " +
		"files: one made before spec.paths or spec.repository.path changed, or one that its state directory on the claim " +
		"was given while it was open to a group (docs/adr/0045). Nothing is sent until the commits that wait are taken off " +
		"the branch: see docs/recovering-from-a-conflict-or-a-rejected-push.md. The agent tries again after the interval"
)

// scope is the paths of the repository that a commit that is sent may change.
type scope struct {
	filter *paths.Filter
	// dir is spec.repository.path with a slash after it, or "" for the whole repository.
	dir string
}

// newScope is the scope of the filter, or of the filter of a Treebind with no patterns when there is none, in the directory.
func newScope(filter *paths.Filter, stateDir, dir string) (scope, error) {
	if filter == nil {
		var err error
		if filter, err = paths.NewFilter(nil, nil, stateDir, paths.Options{}); err != nil {
			return scope{}, err
		}
	}
	if dir != "" {
		dir += "/"
	}
	return scope{filter: filter, dir: dir}, nil
}

// outside says why a path of the repository that a commit changes is outside the scope, or "" when it is not. A gitlink is a
// submodule by another name, which the agent never stages (docs/adr/0022).
func (s scope) outside(path string, gitlink bool) string {
	rel := path
	if s.dir != "" {
		var ok bool
		if rel, ok = strings.CutPrefix(path, s.dir); !ok || rel == "" {
			return "it is outside spec.repository.path"
		}
	}
	if gitlink {
		return string(paths.NestedRepository)
	}
	if reason := s.filter.Reason(rel); reason != paths.Synced {
		return string(reason)
	}
	return ""
}

// guard returns an *Error when a commit that the push of sent would send changes a path outside the scope, or when that cannot
// be told. base is the tip of the repository that the checkout last knew, or "". The commits from it are checked first, which
// asks the repository nothing, so that a push that is refused for what the checkout has costs the host nothing at each try.
// Then the repository is asked where its branch is, and the commits from there are checked, unless it is at base.
func (p *Pusher) guard(ctx context.Context, base, sent string) error {
	if base != "" {
		if err := p.checkRange(ctx, base, sent); err != nil {
			return err
		}
	}
	tip, found, err := p.remoteTip(ctx)
	if err != nil {
		return err
	}
	if !found {
		// The push makes the branch, and sends every commit of sent.
		return p.checkRange(ctx, "", sent)
	}
	if tip == base {
		return nil
	}
	_, known, err := p.try(ctx, "rev-parse", "--verify", "--quiet", tip+"^{commit}")
	if err != nil {
		return p.fail(err, "the commit %s that the branch %s of the repository is at cannot be read: %v", tip, p.o.Branch, err)
	}
	ancestor := false
	if known {
		if ancestor, err = p.isAncestor(ctx, tip, sent); err != nil {
			return p.fail(err, "the branch %s of the checkout cannot be compared with the repository's: %v", p.o.Branch, err)
		}
	}
	if !ancestor {
		return &Error{Reason: ReasonNonFastForward, Message: fmt.Sprintf("the branch %s of the repository is at %s, which the "+
			"checkout does not have under what it would push, so the push is not a fast-forward and what it would send cannot "+
			"be checked: it is not sent, and the next pull brings the commits. The agent does not force it", p.o.Branch, tip)}
	}
	return p.checkRange(ctx, tip, sent)
}

// remoteTip asks the repository for the commit that its branch is at, and says whether it has the branch.
func (p *Pusher) remoteTip(ctx context.Context) (string, bool, error) {
	ref := headsPrefix + p.o.Branch
	out, err := p.git.Run(ctx, "ls-remote", "--", p.o.URL, ref)
	if err != nil {
		return "", false, p.fail(err, "the branch %s cannot be pushed, because the repository cannot be asked where its branch is, "+
			"which the check of what a push sends needs: %v", p.o.Branch, err)
	}
	for line := range strings.Lines(string(out.Stdout)) {
		commit, name, ok := strings.Cut(strings.TrimRight(line, "\r\n"), "\t")
		if !ok || name != ref {
			continue
		}
		if !objectName(commit) {
			return "", false, &Error{Reason: ReasonPushFailed, Message: fmt.Sprintf("nothing was pushed, because the repository "+
				"said that the branch %s is at %q, which is not the name of a commit", p.o.Branch, commit)}
		}
		return commit, true, nil
	}
	return "", false, nil
}

// objectName says whether a word is the full name of an object, in SHA-1 or SHA-256.
func objectName(word string) bool {
	if len(word) != 40 && len(word) != 64 {
		return false
	}
	return strings.Trim(word, "0123456789abcdef") == ""
}

// checkRange checks every commit that tip has and base has not, all of them when base is empty, and then what the two ends
// differ in. It returns an *Error for the first commit that changes a path outside the scope.
func (p *Pusher) checkRange(ctx context.Context, base, tip string) error {
	limit := p.maxCommits
	if limit <= 0 {
		limit = maxCheckedCommits
	}
	// The oldest first, so that a message names the commit where the branch first left the scope.
	args := []string{revList, "--reverse", "--max-count=" + strconv.Itoa(limit+1), tip}
	if base != "" {
		args = append(args, "^"+base)
	}
	out, err := p.git.Run(ctx, append(args, "--")...)
	if err != nil {
		return p.fail(err, "nothing was pushed, because the commits that it would send cannot be listed: %v", err)
	}
	commits := strings.Fields(string(out.Stdout))
	if len(commits) > limit {
		return &Error{Reason: ReasonPushOutOfScope, Message: fmt.Sprintf("nothing was pushed, because it would send more than %d "+
			"commits to the branch %s, which is more than the agent checks before a push", limit, p.o.Branch) + recoveryHint}
	}
	for _, commit := range commits {
		// A commit's changes from each of its parents at once: a path of a merge that is as one of its parents has it is not
		// a change of the merge, and the commits of that parent are checked on their own, or are the repository's.
		if err := p.checkDiff(ctx, "the commit "+commit, "diff-tree", "--no-commit-id", "-r", "-c", "--root",
			"--no-renames", "--ignore-submodules=none", "--raw", "-z", commit, "--"); err != nil {
			return err
		}
	}
	if base == "" || len(commits) == 0 {
		return nil
	}
	// A merge can take a path back as an older commit of the repository has it. What the branch has at the end is checked too.
	return p.checkDiff(ctx, "the push from "+base+" to "+tip, "diff-tree", "-r", "--no-renames", "--ignore-submodules=none",
		"--raw", "-z", base, tip, "--")
}

// checkDiff runs a diff-tree in the raw format with -z, and returns an *Error that names what it is of when a path it lists
// is outside the scope.
func (p *Pusher) checkDiff(ctx context.Context, what string, args ...string) error {
	out, err := p.git.Run(ctx, args...)
	if errors.Is(err, git.ErrOutputLimit) {
		return &Error{Reason: ReasonPushOutOfScope, Err: err, Message: fmt.Sprintf("nothing was pushed, because %s changes more "+
			"paths than the agent can list to check them", what) + recoveryHint}
	}
	if err != nil {
		return p.fail(err, "nothing was pushed, because what %s changes cannot be listed: %v", what, err)
	}
	var named []string
	count := 0
	for change, err := range rawChanges(out.Stdout) {
		if err != nil {
			return &Error{Reason: ReasonPushFailed, Err: err, Message: fmt.Sprintf("nothing was pushed, because what %s "+
				"changes cannot be read: %v", what, err)}
		}
		why := p.scope.outside(change.path, change.gitlink)
		if why == "" {
			continue
		}
		count++
		if len(named) < maxNamedPaths {
			named = append(named, shownPath(change.path)+" ("+why+")")
		}
	}
	if count == 0 {
		return nil
	}
	message := fmt.Sprintf("nothing was pushed, because %s, which the push to the branch %s would send, changes %s", what,
		p.o.Branch, strings.Join(named, ", "))
	if count > len(named) {
		message += fmt.Sprintf(" and %d more", count-len(named))
	}
	return &Error{Reason: ReasonPushOutOfScope, Message: message + ", which the Treebind does not sync" + recoveryHint}
}

// shownPath is a path as a message shows it: quoted, and cut at maxPathText bytes.
func shownPath(path string) string {
	if len(path) > maxPathText {
		path = strings.ToValidUTF8(path[:maxPathText], "") + "..."
	}
	return strconv.Quote(path)
}

// rawChange is one path of the raw output of diff-tree.
type rawChange struct {
	path string
	// gitlink says that the path is a submodule on one side or more.
	gitlink bool
}

// rawChanges reads the raw output of diff-tree with -z and without renames: a header that starts with one colon for each
// parent, the modes, the object names and the status, then the path, each ended by a NUL.
func rawChanges(out []byte) func(yield func(rawChange, error) bool) {
	return func(yield func(rawChange, error) bool) {
		fields := strings.Split(string(out), "\x00")
		for i := 0; i < len(fields); i++ {
			header := fields[i]
			if header == "" && i == len(fields)-1 {
				return
			}
			parents := len(header) - len(strings.TrimLeft(header, ":"))
			words := strings.Fields(header[parents:])
			if parents == 0 || len(words) != 2*(parents+1)+1 || i+1 >= len(fields) {
				yield(rawChange{}, fmt.Errorf("diff-tree wrote %q where a change was expected", shownPath(header)))
				return
			}
			i++
			change := rawChange{path: fields[i]}
			for _, mode := range words[:parents+1] {
				change.gitlink = change.gitlink || mode == modeGitlink
			}
			if !yield(change, nil) {
				return
			}
		}
	}
}
