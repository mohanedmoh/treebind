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

package preflight

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/layout"
)

// gitDirDocsURL is where a user finds how the agent keeps its Git directory and what
// the application has to mount.
const gitDirDocsURL = "https://github.com/mohanedmoh/treebind/blob/main/docs/git-directory.md"

// checkGitDir takes back a state directory that a walk of the kubelet for an fsGroup opened
// (docs/adr/0045), and then checks the directories where the agent keeps its Git directory,
// as checkGitDirAfter does.
func checkGitDir(path, subPath string) Result {
	taken, refused := takeBack(context.Background(), path, subPath)
	if refused != nil {
		return *refused
	}
	return checkGitDirAfter(path, subPath, taken)
}

// takeBackState is the take-back of the state directory, which a test replaces.
var takeBackState = func(ctx context.Context, where layout.Layout) (*layout.TakenBack, error) {
	return where.TakeBack(ctx)
}

// takeBack closes a state directory that a walk of the kubelet for an fsGroup opened to a group,
// and returns what it did, or the failed result of the check when it refused or failed. The
// files are copied later, under the writer lock. A layout that cannot be worked out is left to
// checkGitDirAfter to say.
func takeBack(ctx context.Context, path, subPath string) (*layout.TakenBack, *Result) {
	where, err := layout.New(path, subPath)
	if err != nil {
		return nil, nil
	}
	taken, err := takeBackState(ctx, where)
	var unsafe *layout.UnsafeError
	switch {
	case err == nil:
		return taken, nil
	case errors.As(err, &unsafe):
		return nil, &Result{Check: CheckGitDir, Outcome: Failed, Reason: ReasonGitDirUnsafe, Message: TakeBackRefusal(where, unsafe)}
	case ctx.Err() != nil:
		result := skipped(CheckGitDir, "the check was interrupted")
		return nil, &result
	}
	result := writeFailure(CheckGitDir, failedIn(where, err), "take back the state directory in", err)
	return nil, &result
}

// TakeBackRefusal is the message of what a take-back of the state directory refused: what it
// found, and what puts it right.
func TakeBackRefusal(where layout.Layout, unsafe *layout.UnsafeError) string {
	return fmt.Sprintf("the agent is taking back %s, which a walk for an fsGroup opened to a group, and found %s. "+
		"Git is not run against it. %s; see %s", where.StateDir, unsafe, remedy(where, unsafe), gitDirDocsURL)
}

// checkGitDirAfter makes the directories where the agent keeps its Git directory and checks
// that they are the agent's own and private (docs/adr/0016), and then that the Git
// directory holds nothing the agent did not put there (docs/adr/0019). A directory that is
// a link, belongs to another user or is open to group or others is refused, and so is a
// config key, a hook or another file that the agent does not make, because the Git
// directory is where a hook or a config key would run code with the agent's credentials.
// A claim that cannot be written to fails like the writable check says it does. taken is
// what the take-back before it did, which the message begins with, whatever the outcome.
func checkGitDirAfter(path, subPath string, taken *layout.TakenBack) Result {
	where, err := layout.New(path, subPath)
	if err != nil {
		// The settings were checked when the agent started, so this is not expected. The
		// check protects, so it refuses and does not skip.
		return Result{
			Check:   CheckGitDir,
			Outcome: Failed,
			Reason:  ReasonGitDirUnsafe,
			Message: fmt.Sprintf("the layout of the claim cannot be worked out: %v", err),
		}
	}

	var unsafe *layout.UnsafeError
	var result Result
	switch err := where.Prepare(); {
	case err == nil:
		result = checkContent(where)
	case errors.As(err, &unsafe):
		result = Result{
			Check:   CheckGitDir,
			Outcome: Failed,
			Reason:  ReasonGitDirUnsafe,
			Message: fmt.Sprintf("%s. Git is not run against it. %s; see %s", unsafe, remedy(where, unsafe), gitDirDocsURL),
		}
	default:
		result = writeFailure(CheckGitDir, failedIn(where, err), "make the Git directory in", err)
	}
	if taken != nil {
		result.Message = taken.String() + "; " + result.Message
	}
	return result
}

// checkContent looks at what is in the Git directory, which Prepare found to be the agent's
// own and private, and refuses what the agent did not put there: a config key, a hook, a
// file in info, alternates or an entry it does not make. An empty Git directory, which is
// what Prepare makes on the first start, holds nothing to refuse.
func checkContent(where layout.Layout) Result {
	err := git.VerifyGitDir(where.GitDir, where.WorkTree)
	if untrusted, ok := errors.AsType[*git.GitDirError](err); ok {
		return Result{
			Check:   CheckGitDir,
			Outcome: Failed,
			Reason:  ReasonGitDirUnsafe,
			Message: fmt.Sprintf("%s. Git is not run against it. Remove the file or the setting that it names, or empty %s "+
				"for the agent to make it again, which loses the commits that were not pushed; see %s",
				untrusted, where.GitDir, gitDirDocsURL),
		}
	}
	if err != nil {
		// What the agent cannot look at, it cannot tell is its own, so Git is not run against it
		// either.
		return Result{
			Check:   CheckGitDir,
			Outcome: Failed,
			Reason:  ReasonGitDirUnsafe,
			Message: fmt.Sprintf("the agent cannot look at what is in %s: %v. Git is not run against what it cannot look at. "+
				"Make it readable by the agent, which owns it, or empty it for the agent to make it again; see %s",
				where.GitDir, err, gitDirDocsURL),
		}
	}
	return Result{
		Check:   CheckGitDir,
		Outcome: Passed,
		Message: passedMessage(where),
	}
}

// remedy says what puts an unsafe directory right. The agent owns the state directory and
// the Git directory, so they have to be its own and private. The application owns the way
// to the synced directory, so only a link or a file there is in the way. What a take-back
// found inside the state directory was put there by someone else while it was open, and
// what puts it right depends on the directory it is in.
func remedy(where layout.Layout, unsafe *layout.UnsafeError) string {
	switch {
	case unsafe.Remedy != "":
		return unsafe.Remedy
	case unsafe.OnTheWay:
		return "Replace it with a real directory"
	case !unsafe.Inside:
		return fmt.Sprintf("Remove it, or make it a directory of %s with mode 0700", identity())
	}
	const goesOn = ". The take-back goes on when the agent checks again"
	switch {
	case within(unsafe.Path, where.GitDir):
		return fmt.Sprintf("Find out how it got there, then remove it, or empty %s for the agent to make it again, which "+
			"loses the commits that were not pushed", where.GitDir) + goesOn
	case within(unsafe.Path, where.LockDir):
		return "Find out how it got there, then remove it while no sync pod of the claim runs: it is not a slot of the " +
			"writer lock that an agent made" + goesOn
	}
	return "Find out how it got there, then remove it" + goesOn
}

// within reports whether the path is dir or in it.
func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}

// failedIn is the directory a failure to make or look at something happened in. It is
// the one the error names, which is the claim itself when the claim cannot be written
// to, and not always the state directory.
func failedIn(l layout.Layout, err error) string {
	pathErr, ok := errors.AsType[*fs.PathError](err)
	if !ok || !filepath.IsAbs(pathErr.Path) || pathErr.Path == l.Root {
		return l.Root
	}
	return filepath.Dir(pathErr.Path)
}

// passedMessage says where the Git directory is, and, when it is in the synced
// directory, that the application can see the directory it is in.
func passedMessage(l layout.Layout) string {
	message := fmt.Sprintf("the Git directory %s is private to the agent (%s)", l.GitDir, identity())
	if l.GitDirInWorkTree {
		message += ". It is inside the synced directory, so the application can see where it is. " +
			"Give the Treebind a subPath and mount only that in the application; see " + gitDirDocsURL
	}
	return message
}
