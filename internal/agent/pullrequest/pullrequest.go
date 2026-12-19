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

// Package pullrequest finds and opens the pull request of the branch that the agent pushes to, for a Treebind that makes pull
// requests (docs/adr/0082). The host is an interface of two calls, with one implementation, GitHub's. Step decides what each state
// of the pull request comes to, and says what to show of it; it makes no call of its own and keeps no file, so a restart of the
// agent finds the state again by asking, as it asks for the commits of the branch.
package pullrequest

import (
	"context"
	"errors"
)

// State is what a pull request is.
type State string

const (
	// Open is a pull request that is waiting to be merged or closed.
	Open State = "open"
	// Closed is one that was closed with no merge.
	Closed State = "closed"
	// Merged is one that was merged, whichever way: a merge, a squash or a rebase.
	Merged State = "merged"
)

// PullRequest is a pull request of the branch.
type PullRequest struct {
	Number int
	// URL is where a person reads it.
	URL   string
	State State
	// Head is the commit that its branch was at when it was last looked at: the one that the commits of the pull request end with.
	Head string
}

// SameChange says whether the commit head carries the same change as the commit closedHead did: the files that it adds, changes and
// removes, with the same content, as against the branch that it is made into. A pull request is of a change and not of a commit, and a
// resolution that follows the repository makes the commits again on the new tip of the branch, so that their names change and the change
// does not. It is the pusher that knows the commits, and the error is of a comparison that could not be made.
type SameChange func(ctx context.Context, closedHead, head string) (bool, error)

// Host is the API of the host of the repository, as far as the agent needs it.
type Host interface {
	// Find returns the pull requests from the branch of the repository itself into base, newest first, in any state: at most five.
	Find(ctx context.Context, branch, base string) ([]PullRequest, error)
	// Open makes a pull request of the branch into base, with the title and the body that it is given.
	Open(ctx context.Context, branch, base, title, body string) (PullRequest, error)
}

// The reasons that an Error has. They are the words of the reasons of the push, because the check says what failed in the same
// ones: a host that refused the credentials, one that refused the request, and one that did not answer.
const (
	// ReasonAuthenticationFailed means that the host refused the token, or the permission to see or make pull requests.
	ReasonAuthenticationFailed = "AuthenticationFailed"
	// ReasonPushRejected means that the host refused the request for what it says, as for a branch with no commits beyond the base.
	ReasonPushRejected = "PushRejected"
	// ReasonPushFailed means that the call did not work: no answer, a rate limit, a failure of the host or an answer that is not one.
	ReasonPushFailed = "PushFailed"
)

// The reasons that the check of the agent has for the state of the pull request, which are not those of an Error: the pull request
// is there, or it was closed by a person.
const (
	// ReasonPullRequestOpen means that the pull request of the branch is open, and waits for a person to merge it.
	ReasonPullRequestOpen = "PullRequestOpen"
	// ReasonPullRequestClosed means that a person closed it with no merge. The agent opens no other for the same change.
	ReasonPullRequestClosed = "PullRequestClosed"
)

// ErrExists is what an Error of Open wraps when the host says that a pull request of the branch is there already, which is another
// agent or a person having made it between the look and the call.
var ErrExists = errors.New("a pull request of the branch exists already")

// Error is a call that did not work. It holds nothing of the token.
type Error struct {
	// Reason is one of the Reason constants.
	Reason string
	// Message says what is wrong, for people. It may hold the words of the host.
	Message string
	// Err is the error underneath, which may be nil.
	Err error
}

func (e *Error) Error() string { return e.Message }

// Unwrap gives the cause, if there is one.
func (e *Error) Unwrap() error { return e.Err }
