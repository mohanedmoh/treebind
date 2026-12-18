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

package pullrequest

import (
	"context"
	"errors"
	"time"
)

// DefaultEvery is how often an open pull request is looked at, to learn that a person closed or merged it.
const DefaultEvery = 10 * time.Minute

// Step is the pull request of the branch that the agent pushes to. After a push it finds the pull request of the branch and opens
// one when the commits that wait are not in one, and while one is open it looks at it now and then. What is decided is decided by
// what the host says, and by the commit that the push ended with, and not by anything that the Step keeps: a restart of the agent
// asks again, and comes to the same. It is not safe for concurrent use, and the loop of the agent calls it from one goroutine.
type Step struct {
	Host Host
	// Branch is the branch of the agent's own, and Base the branch that it follows, which the pull request is into.
	Branch, Base string
	// Title and Body are the text of the pull request, which is fixed: nothing that a person wrote goes into it (docs/adr/0082).
	Title, Body string
	// Now is the clock, time.Now when it is nil, and Every how often an open pull request is looked at, DefaultEvery when it is zero.
	Now   func() time.Time
	Every time.Duration

	// last is what the last look found, and looked when it was, and known says that there is one.
	last   PullRequest
	looked time.Time
	known  bool
}

// Status is what a call of the Step found.
type Status struct {
	PullRequest PullRequest
	// Opened is true when this call made the pull request.
	Opened bool
}

func (s *Step) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Step) every() time.Duration {
	if s.Every > 0 {
		return s.Every
	}
	return DefaultEvery
}

// AfterPush is for a push to the branch that left it at the commit head, or found it there. It finds the pull requests of the
// branch, and says what the newest one is:
//   - open: the push has updated it, whatever commit the host says it is at yet;
//   - closed with no merge, when it was closed for this commit: it is, and no other is opened for the same commits, which a person
//     decided against; a change of a file makes a new commit and so a new pull request;
//   - anything else, none, merged, or closed for another commit: the commits that wait are not in one, so one is opened.
//
// A host that says that the pull request is there already, because another agent or a person made it between the look and the
// call, is looked at again and its open pull request is taken. An error leaves what the Step knows as it was.
func (s *Step) AfterPush(ctx context.Context, head string) (Status, error) {
	found, err := s.Host.Find(ctx, s.Branch)
	if err != nil {
		return Status{}, err
	}
	var status Status
	switch {
	case len(found) > 0 && found[0].State == Open, len(found) > 0 && found[0].State == Closed && found[0].Head == head:
		status = Status{PullRequest: found[0]}
	default:
		opened, err := s.Host.Open(ctx, s.Branch, s.Base, s.Title, s.Body)
		if errors.Is(err, ErrExists) {
			if again, findErr := s.Host.Find(ctx, s.Branch); findErr == nil && len(again) > 0 && again[0].State == Open {
				s.remember(again[0])
				return Status{PullRequest: again[0]}, nil
			}
		}
		if err != nil {
			return Status{}, err
		}
		status = Status{PullRequest: opened, Opened: true}
	}
	s.remember(status.PullRequest)
	return status, nil
}

// Look is for the loop of the agent, which calls it often. It looks at the pull request again only while the last one that it found
// is open and Every has passed since it looked, and says whether it did. A look that failed is not made again before Every has
// passed either.
func (s *Step) Look(ctx context.Context) (Status, bool, error) {
	if !s.known || s.last.State != Open || s.now().Sub(s.looked) < s.every() {
		return Status{}, false, nil
	}
	s.looked = s.now()
	found, err := s.Host.Find(ctx, s.Branch)
	if err != nil {
		return Status{}, true, err
	}
	if len(found) == 0 {
		return Status{}, true, &Error{Reason: ReasonPushFailed, Message: "the pull request of the branch is not found any more"}
	}
	s.remember(found[0])
	return Status{PullRequest: found[0]}, true, nil
}

// remember keeps what was found, and when.
func (s *Step) remember(pr PullRequest) {
	s.last, s.looked, s.known = pr, s.now(), true
}
