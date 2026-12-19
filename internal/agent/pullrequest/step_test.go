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
	"strconv"
	"testing"
	"time"
)

const (
	baseBranch = "main"
	headOne    = "1111111111111111111111111111111111111111"
	headTwo    = "2222222222222222222222222222222222222222"
	// existsAlready is what a host says when the pull request of the branch was made between the look and the opening.
	existsAlready = "a pull request of the branch exists already"
)

// fakeHost is a host whose answers the test sets, and that counts what it was asked.
type fakeHost struct {
	// finds are the answers of the successive Finds, the last one is the answer of every Find after them.
	finds   [][]PullRequest
	findErr error
	openErr error
	made    PullRequest
	nFinds  int
	nOpens  int
	// foundFor is the branch and the base that the last Find was asked for.
	foundFor [2]string
	openedAs struct{ branch, base, title, body string }
}

func (h *fakeHost) Find(_ context.Context, branch, base string) ([]PullRequest, error) {
	h.nFinds++
	h.foundFor = [2]string{branch, base}
	if h.findErr != nil {
		return nil, h.findErr
	}
	if len(h.finds) == 0 {
		return nil, nil
	}
	return h.finds[min(h.nFinds, len(h.finds))-1], nil
}

func (h *fakeHost) Open(_ context.Context, branch, base, title, body string) (PullRequest, error) {
	h.nOpens++
	h.openedAs.branch, h.openedAs.base, h.openedAs.title, h.openedAs.body = branch, base, title, body
	if h.openErr != nil {
		return PullRequest{}, h.openErr
	}
	return h.made, nil
}

// clock is a time that the test moves.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func newStep(h *fakeHost) (*Step, *clock) {
	c := &clock{now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
	return &Step{Host: h, Branch: branch, Base: baseBranch, Title: "the title", Body: "the body", Now: c.Now}, c
}

func request(number int, state State, head string) PullRequest {
	return PullRequest{Number: number, URL: "https://github.com/acme/dashboards/pull/" + strconv.Itoa(number), State: state, Head: head}
}

func TestAPullRequestIsOpenedWhereThereIsNoneWithTheFixedText(t *testing.T) {
	h := &fakeHost{made: request(1, Open, headOne)}
	step, _ := newStep(h)

	got, err := step.AfterPush(context.Background(), headOne, nil)

	if err != nil || !got.Opened || got.PullRequest != h.made {
		t.Fatalf("AfterPush = %+v, %v, want the pull request that was opened", got, err)
	}
	if h.openedAs.branch != branch || h.openedAs.base != baseBranch || h.openedAs.title != "the title" || h.openedAs.body != "the body" {
		t.Errorf("opened as %+v, want the branch, the base and the fixed text", h.openedAs)
	}
}

func TestAnOpenPullRequestIsLeftAloneWhateverItsHead(t *testing.T) {
	// A push updates the pull request that is open, and GitHub may say the old head for a moment.
	h := &fakeHost{finds: [][]PullRequest{{request(3, Open, headOne)}}}
	step, _ := newStep(h)

	got, err := step.AfterPush(context.Background(), headTwo, nil)

	if err != nil || got.Opened || got.PullRequest.Number != 3 || h.nOpens != 0 {
		t.Errorf("AfterPush = %+v, %v, opens %d, want the open pull request and none made", got, err, h.nOpens)
	}
}

func TestAPullRequestClosedForTheHeadIsNotOpenedAgain(t *testing.T) {
	h := &fakeHost{finds: [][]PullRequest{{request(3, Closed, headOne), request(2, Merged, headOne)}}}
	step, _ := newStep(h)

	got, err := step.AfterPush(context.Background(), headOne, nil)

	if err != nil || got.Opened || got.PullRequest.State != Closed || got.PullRequest.Number != 3 || h.nOpens != 0 {
		t.Errorf("AfterPush = %+v, %v, opens %d, want the closed pull request and none made", got, err, h.nOpens)
	}
}

func TestAPullRequestClosedForAnOlderHeadOrMergedMakesANewOne(t *testing.T) {
	for name, found := range map[string][]PullRequest{
		"closed for an older head": {request(3, Closed, headOne)},
		"merged":                   {request(3, Merged, headTwo)},
	} {
		t.Run(name, func(t *testing.T) {
			h := &fakeHost{finds: [][]PullRequest{found}, made: request(4, Open, headTwo)}
			step, _ := newStep(h)

			got, err := step.AfterPush(context.Background(), headTwo, nil)

			if err != nil || !got.Opened || got.PullRequest.Number != 4 || h.nOpens != 1 {
				t.Errorf("AfterPush = %+v, %v, opens %d, want a new pull request", got, err, h.nOpens)
			}
		})
	}
}

func TestAnOpeningThatFindsItThereAlreadyTakesTheOpenOne(t *testing.T) {
	h := &fakeHost{
		finds:   [][]PullRequest{nil, {request(5, Open, headOne)}},
		openErr: &Error{Reason: ReasonPushRejected, Message: existsAlready, Err: ErrExists},
	}
	step, _ := newStep(h)

	got, err := step.AfterPush(context.Background(), headOne, nil)

	if err != nil || got.Opened || got.PullRequest.Number != 5 || h.nFinds != 2 {
		t.Errorf("AfterPush = %+v, %v, finds %d, want the open pull request of the other, after a second look", got, err, h.nFinds)
	}

	// When the second look finds none, the refusal is the answer.
	h = &fakeHost{openErr: &Error{Reason: ReasonPushRejected, Message: existsAlready, Err: ErrExists}}
	step, _ = newStep(h)
	if _, err := step.AfterPush(context.Background(), headOne, nil); !errors.Is(err, ErrExists) {
		t.Errorf("AfterPush = %v, want the refusal that says it exists", err)
	}
}

func TestLookOnlyLooksWhileOpenAndAfterEveryTenMinutes(t *testing.T) {
	h := &fakeHost{finds: [][]PullRequest{{request(3, Open, headOne)}}}
	step, c := newStep(h)

	if _, looked, _ := step.Look(context.Background()); looked || h.nFinds != 0 {
		t.Fatal("Look looked before there was a pull request")
	}
	if _, err := step.AfterPush(context.Background(), headOne, nil); err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(9*time.Minute + 59*time.Second)
	if _, looked, _ := step.Look(context.Background()); looked || h.nFinds != 1 {
		t.Errorf("Look looked %d times after the push, want none before ten minutes", h.nFinds-1)
	}
	c.now = c.now.Add(time.Second)
	if got, looked, err := step.Look(context.Background()); !looked || err != nil || got.PullRequest.State != Open || h.nFinds != 2 {
		t.Errorf("Look = %+v, %t, %v, finds %d, want one look at ten minutes", got, looked, err, h.nFinds)
	}
	if _, looked, _ := step.Look(context.Background()); looked || h.nFinds != 2 {
		t.Error("Look looked twice in the same ten minutes")
	}
}

func TestLookSaysThatAPullRequestWasMergedOrClosedAndThenLooksNoMoreOnlyAtAMerge(t *testing.T) {
	for name, tt := range map[string]struct {
		after State
		more  bool
	}{
		// A merged pull request cannot be reopened, and a closed one can: a person who reopens it is noticed.
		"merged": {Merged, false},
		"closed": {Closed, true},
	} {
		t.Run(name, func(t *testing.T) {
			h := &fakeHost{finds: [][]PullRequest{{request(3, Open, headOne)}, {request(3, tt.after, headOne)}}}
			step, c := newStep(h)
			if _, err := step.AfterPush(context.Background(), headOne, nil); err != nil {
				t.Fatal(err)
			}
			c.now = c.now.Add(11 * time.Minute)

			got, looked, err := step.Look(context.Background())

			if !looked || err != nil || got.PullRequest.State != tt.after || got.Opened {
				t.Fatalf("Look = %+v, %t, %v, want the pull request as %s", got, looked, err, tt.after)
			}
			c.now = c.now.Add(time.Hour)
			if _, looked, _ := step.Look(context.Background()); looked != tt.more {
				t.Errorf("Look looked again = %t at a pull request that is %s, want %t", looked, tt.after, tt.more)
			}
		})
	}
}

func TestAFailureOfTheHostIsReturnedAndNothingIsRemembered(t *testing.T) {
	failure := &Error{Reason: ReasonPushFailed, Message: cannotBeReached}
	h := &fakeHost{findErr: failure}
	step, c := newStep(h)

	if _, err := step.AfterPush(context.Background(), headOne, nil); !errors.Is(err, failure) {
		t.Errorf("AfterPush = %v, want what the host said", err)
	}
	c.now = c.now.Add(time.Hour)
	if _, looked, _ := step.Look(context.Background()); looked {
		t.Error("Look looked at a pull request that was never found")
	}
	if h.nOpens != 0 {
		t.Error("a pull request was opened after a look that failed")
	}
}

func TestAFailedLookIsNotRepeatedBeforeTheNextTenMinutes(t *testing.T) {
	h := &fakeHost{finds: [][]PullRequest{{request(3, Open, headOne)}}}
	step, c := newStep(h)
	if _, err := step.AfterPush(context.Background(), headOne, nil); err != nil {
		t.Fatal(err)
	}
	h.findErr = &Error{Reason: ReasonPushFailed, Message: cannotBeReached}
	c.now = c.now.Add(11 * time.Minute)

	if _, looked, err := step.Look(context.Background()); !looked || err == nil {
		t.Fatalf("Look = %t, %v, want a look that failed", looked, err)
	}
	c.now = c.now.Add(time.Minute)
	if _, looked, _ := step.Look(context.Background()); looked {
		t.Error("a look that failed was tried again a minute later")
	}
}

// A resolution that follows the repository writes the commits of the volume again on the new tip, so the head of a pull request that a
// person closed is no longer the head of the checkout, while the changes are the same. Opening another would put the changes that were
// rejected before the reviewers at every move of the followed branch, so a closed pull request stands for any head that carries the
// same change (the decision of the review of #437).
func TestAPullRequestClosedForTheSameChangeOnAnotherHeadIsNotOpenedAgain(t *testing.T) {
	h := &fakeHost{finds: [][]PullRequest{{request(3, Closed, headOne)}}}
	step, _ := newStep(h)
	var asked [2]string
	same := func(_ context.Context, closedHead, head string) (bool, error) {
		asked = [2]string{closedHead, head}
		return true, nil
	}

	got, err := step.AfterPush(context.Background(), headTwo, same)

	if err != nil || got.Opened || got.PullRequest.State != Closed || got.PullRequest.Number != 3 || h.nOpens != 0 {
		t.Errorf("AfterPush = %+v, %v, opens %d, want the closed pull request and none made", got, err, h.nOpens)
	}
	if asked != [2]string{headOne, headTwo} {
		t.Errorf("the comparison was asked about %v, want the head of the closed pull request and the new head", asked)
	}
}

func TestAPullRequestClosedForAnotherChangeMakesANewOneAndAComparisonThatFailsIsAnError(t *testing.T) {
	found := [][]PullRequest{{request(3, Closed, headOne)}}

	different := &fakeHost{finds: found, made: request(4, Open, headTwo)}
	step, _ := newStep(different)
	got, err := step.AfterPush(context.Background(), headTwo, func(context.Context, string, string) (bool, error) { return false, nil })
	if err != nil || !got.Opened || different.nOpens != 1 {
		t.Errorf("AfterPush = %+v, %v, opens %d, want a new pull request for another change", got, err, different.nOpens)
	}

	broken := &fakeHost{finds: found}
	step, _ = newStep(broken)
	failure := errors.New("the commits cannot be compared")
	if _, err := step.AfterPush(context.Background(), headTwo, func(context.Context, string, string) (bool, error) { return false, failure }); !errors.Is(err, failure) || broken.nOpens != 0 {
		t.Errorf("AfterPush = %v, opens %d, want the error of the comparison and nothing opened: it cannot be told whether the change is new", err, broken.nOpens)
	}
}

// The comparison is for a pull request that is closed for another head, and for no other: an open one, a merged one and one closed
// for this head need none.
func TestTheComparisonIsAskedOnlyForAClosedPullRequestOfAnotherHead(t *testing.T) {
	for name, found := range map[string][]PullRequest{
		"open":                   {request(3, Open, headOne)},
		"one that was merged":    {request(3, Merged, headOne)},
		"closed for this head":   {request(3, Closed, headTwo)},
		"none at all":            nil,
		"merged and then closed": {request(4, Closed, headTwo), request(3, Merged, headOne)},
	} {
		t.Run(name, func(t *testing.T) {
			h := &fakeHost{finds: [][]PullRequest{found}, made: request(5, Open, headTwo)}
			step, _ := newStep(h)
			asked := 0

			_, _ = step.AfterPush(context.Background(), headTwo, func(context.Context, string, string) (bool, error) { asked++; return false, nil })

			if asked != 0 {
				t.Errorf("the comparison was asked %d times", asked)
			}
		})
	}
}

// A person who reopens the pull request that they closed is noticed, as one who closes or merges it is: a closed one is looked at as an
// open one is, and a merged one, which cannot be reopened, is not.
func TestLookNoticesAPullRequestThatAPersonReopened(t *testing.T) {
	h := &fakeHost{finds: [][]PullRequest{{request(3, Closed, headOne)}, {request(3, Open, headOne)}}}
	step, c := newStep(h)
	if got, err := step.AfterPush(context.Background(), headOne, nil); err != nil || got.PullRequest.State != Closed {
		t.Fatalf("AfterPush = %+v, %v, want the pull request as closed", got, err)
	}
	c.now = c.now.Add(9 * time.Minute)
	if _, looked, _ := step.Look(context.Background()); looked {
		t.Fatal("Look looked before ten minutes")
	}
	c.now = c.now.Add(2 * time.Minute)

	got, looked, err := step.Look(context.Background())

	if !looked || err != nil || got.PullRequest.State != Open {
		t.Errorf("Look = %+v, %t, %v, want the pull request as open again", got, looked, err)
	}
}

// Asking for the branch alone would take a pull request that a person made from it into another branch for the agent's own, and
// one into the followed branch is the only one that is.
func TestTheLookIsForThePullRequestsIntoTheFollowedBranch(t *testing.T) {
	h := &fakeHost{made: request(1, Open, headOne)}
	step, _ := newStep(h)

	if _, err := step.AfterPush(context.Background(), headOne, nil); err != nil {
		t.Fatal(err)
	}

	if h.foundFor != [2]string{branch, baseBranch} {
		t.Errorf("Find was asked for %v, want the own branch and the followed one", h.foundFor)
	}
}

// An opening that is refused as there already, whose second look finds a pull request that is not open, is the refusal of the
// opening, and nothing is taken for the pull request that was meant.
func TestAnOpeningThatSaysItIsThereAndFindsNoOpenOneIsAnError(t *testing.T) {
	h := &fakeHost{
		finds:   [][]PullRequest{nil, {request(5, Closed, headTwo)}},
		openErr: &Error{Reason: ReasonPushRejected, Message: existsAlready, Err: ErrExists},
	}
	step, _ := newStep(h)

	got, err := step.AfterPush(context.Background(), headOne, nil)

	if !errors.Is(err, ErrExists) || got.PullRequest.Number != 0 {
		t.Errorf("AfterPush = %+v, %v, want the refusal and no pull request", got, err)
	}
}
