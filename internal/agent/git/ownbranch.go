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
	"errors"
	"fmt"
	"strings"
	"time"
)

// The one push that may replace a branch (docs/adr/0082). FR-4 says the agent never forces, and every other command holds to it: the
// Runner refuses --force-with-lease, with a value or without, and a refspec with a plus. A Treebind in pull request mode pushes the
// commits of its checkout to a branch of its own, and a branch that is written again, as a resolution that follows the repository
// does or a squash merge makes necessary, cannot be pushed as a fast-forward. What the Runner lets through for it is narrow: the
// branch that the Runner was given as Options.OwnBranch and no other, over the commit that the agent put there last and none else,
// with both named by their full object names, in a command that the Runner builds itself.

const (
	// headsPrefix is where the branches of a repository are.
	headsPrefix = "refs/heads/"

	// optNoVerify keeps the hooks of the repository out of a push, and optLease is the option that only PushReplacing gives.
	optNoVerify = "--no-verify"
	optLease    = "--force-with-lease"
)

// CheckBranchName refuses a name that is not a branch of the shape that Git takes, or that would be read as more than one: a
// refspec is made of it, and the Runner holds the refspec to a branch as well.
func CheckBranchName(name string) error {
	switch {
	case name == "":
		return errors.New("the branch has no name")
	case strings.HasPrefix(name, "-") || strings.HasPrefix(name, "+") || strings.HasPrefix(name, "/"):
		return fmt.Errorf("the branch %q must not start with -, + or /", name)
	case strings.ContainsAny(name, " ~^:?*[\\") || strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return fmt.Errorf("the branch %q has a character that a branch name does not", name)
	case strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.Contains(name, "//"):
		return fmt.Errorf("the branch %q is not a name of a branch", name)
	case strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock"):
		return fmt.Errorf("the branch %q must not end with /, . or .lock", name)
	}
	return nil
}

// IsObjectName says whether a word is the full name of an object, in SHA-1 or SHA-256: lowercase hexadecimal digits, 40 or 64.
func IsObjectName(word string) bool {
	if len(word) != 40 && len(word) != 64 {
		return false
	}
	return strings.Trim(word, "0123456789abcdef") == ""
}

// PushReplacing pushes the commit sent to the branch that the Runner owns, and replaces the branch only if it is at the commit
// expected, which is what --force-with-lease with that value says: Git asks the repository where the branch is as it pushes, and
// refuses when it is anywhere else, so that a commit that a person pushed there in the meantime is not written over. A fast-forward
// does not need it, and is pushed with Run, as every push is. It has the timeout of RunTimeout, and the same results.
//
// It refuses, with ErrNotAllowed and without starting Git, when the Runner has no branch of its own, or when sent or expected is
// not a full object name.
func (r *Runner) PushReplacing(ctx context.Context, timeout time.Duration, url, sent, expected string) (Result, error) {
	refuse := func(option string) (Result, error) {
		return Result{}, &Error{Subcommand: subcommandPush, Option: option, Cause: ErrNotAllowed}
	}
	switch {
	case r.ownBranch == "":
		return refuse("--force-with-lease (the Runner has no branch of its own)")
	case !IsObjectName(sent) || !IsObjectName(expected):
		return refuse("--force-with-lease (not a full object name)")
	}
	ref := headsPrefix + r.ownBranch
	args := []string{subcommandPush, "--porcelain", optNoVerify, optLease + "=" + ref + ":" + expected, "--", url, sent + ":" + ref}
	// What the guard of every push says of the refspec holds here too: one branch, and the one that was given.
	if spec, refused := refusedRefspec(args[1:]); refused || spec != "" {
		return refuse("(refspec " + spec + ")")
	}
	return r.run(ctx, timeout, args)
}
