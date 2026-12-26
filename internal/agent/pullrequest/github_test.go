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
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/agent/githubapp"
	"github.com/treebind/treebind/internal/agent/leak"
)

const (
	repositoryURL = "https://github.com/acme/dashboards.git"
	branch        = "treebind/team/dashboards"
	theToken      = "test-installation-token-0123456789"
	testAgent     = "treebind-agent/test"
	pullsPath     = "/repos/acme/dashboards/pulls"
	headCommit    = "0123456789abcdef0123456789abcdef01234567"
	// cannotBeReached is the sentence of a host that did not answer.
	cannotBeReached = "GitHub cannot be reached"
	// needsPermission is what a refusal tells to give the App.
	needsPermission = "Pull requests: write"
)

// stand is a stand-in for the API of GitHub that records the last request and answers as the test says.
type stand struct {
	status  int
	body    string
	headers map[string]string
	seen    *http.Request
	sent    map[string]any
	delay   time.Duration
	// answers, when there are any, are the statuses of the first requests, in order, and status is the one of the rest.
	answers []int
	// tokens are the Authorization headers of the requests that came, in order.
	tokens []string
}

func (s *stand) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.seen = r
	s.tokens = append(s.tokens, r.Header.Get("Authorization"))
	status := s.status
	if len(s.answers) > 0 {
		status, s.answers = s.answers[0], s.answers[1:]
	}
	s.sent = map[string]any{}
	_ = json.NewDecoder(r.Body).Decode(&s.sent)
	time.Sleep(s.delay)
	for name, value := range s.headers {
		w.Header().Set(name, value)
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(s.body))
}

// client is a GitHub client of the stand-in, with the token that the tests look for in every error.
func client(t *testing.T, s *stand, change ...func(*GitHub)) *GitHub {
	t.Helper()
	server := httptest.NewTLSServer(s)
	t.Cleanup(server.Close)
	g := GitHub{
		URL: repositoryURL, UserAgent: testAgent, APIBase: server.URL,
		Token:   func(context.Context) (string, error) { return theToken, nil },
		NewHTTP: func() (*http.Client, error) { return server.Client(), nil },
	}
	for _, c := range change {
		c(&g)
	}
	got, err := NewGitHub(g)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func item(number int, state, mergedAt string) string {
	merged := "null"
	if mergedAt != "" {
		merged = `"` + mergedAt + `"`
	}
	n := strconv.Itoa(number)
	return `{"number":` + n + `,"html_url":"https://github.com/acme/dashboards/pull/` + n +
		`","state":"` + state + `","merged_at":` + merged + `,"head":{"sha":"` + headCommit + `"}}`
}

func TestFindAsksForThePullRequestsOfTheBranchOfTheRepositoryAndReadsTheirStates(t *testing.T) {
	s := &stand{status: http.StatusOK, body: "[" + item(3, "open", "") + "," + item(2, "closed", "2026-12-18T10:00:00Z") + "," + item(1, "closed", "") + "]"}

	got, err := client(t, s).Find(context.Background(), branch, baseBranch)

	if err != nil {
		t.Fatal(err)
	}
	want := []PullRequest{
		{Number: 3, URL: "https://github.com/acme/dashboards/pull/3", State: Open, Head: headCommit},
		{Number: 2, URL: "https://github.com/acme/dashboards/pull/2", State: Merged, Head: headCommit},
		{Number: 1, URL: "https://github.com/acme/dashboards/pull/1", State: Closed, Head: headCommit},
	}
	if len(got) != len(want) {
		t.Fatalf("Find = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Find[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	if s.seen.Method != http.MethodGet || s.seen.URL.Path != pullsPath {
		t.Errorf("the request is %s %s", s.seen.Method, s.seen.URL.Path)
	}
	query := s.seen.URL.Query()
	for name, want := range map[string]string{
		"head": "acme:" + branch, "base": baseBranch, "state": "all", "sort": "created", "direction": "desc", "per_page": "5",
	} {
		if query.Get(name) != want {
			t.Errorf("query %s = %q, want %q", name, query.Get(name), want)
		}
	}
	for name, want := range map[string]string{
		"Authorization": "Bearer " + theToken, "Accept": "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28", "User-Agent": testAgent,
	} {
		if s.seen.Header.Get(name) != want {
			t.Errorf("header %s = %q, want %q", name, s.seen.Header.Get(name), want)
		}
	}
}

func TestOpenSendsTheFixedTextAndReadsTheNumberAndTheAddress(t *testing.T) {
	s := &stand{status: http.StatusCreated, body: item(7, "open", "")}

	got, err := client(t, s).Open(context.Background(), branch, "main", "Changes from the Treebind team/dashboards", "Opened by the agent.")

	if err != nil {
		t.Fatal(err)
	}
	if want := (PullRequest{Number: 7, URL: "https://github.com/acme/dashboards/pull/7", State: Open, Head: headCommit}); got != want {
		t.Errorf("Open = %+v, want %+v", got, want)
	}
	if s.seen.Method != http.MethodPost || s.seen.URL.Path != pullsPath {
		t.Errorf("the request is %s %s", s.seen.Method, s.seen.URL.Path)
	}
	for name, want := range map[string]string{"head": branch, "base": "main", "title": "Changes from the Treebind team/dashboards", "body": "Opened by the agent."} {
		if s.sent[name] != want {
			t.Errorf("sent %s = %v, want %q", name, s.sent[name], want)
		}
	}
	if len(s.sent) != 4 {
		t.Errorf("sent %v, want only the head, the base, the title and the body", s.sent)
	}
}

func TestEachStatusIsTheReasonThatTheCheckSays(t *testing.T) {
	for name, tt := range map[string]struct {
		open    bool
		status  int
		headers map[string]string
		body    string
		reason  string
		exists  bool
		says    string
	}{
		"401 on a look":                  {status: 401, body: `{"message":"Bad credentials"}`, reason: ReasonAuthenticationFailed, says: "did not accept the token"},
		"403 on a look":                  {status: 403, body: `{"message":"Resource not accessible by integration"}`, reason: ReasonAuthenticationFailed, says: needsPermission},
		"404 on a look":                  {status: 404, body: `{"message":"Not Found"}`, reason: ReasonAuthenticationFailed, says: needsPermission},
		"a rate limit with its headers":  {status: 403, headers: map[string]string{"X-RateLimit-Remaining": "0"}, body: `{"message":"API rate limit exceeded"}`, reason: ReasonPushFailed, says: "limited the rate"},
		"429":                            {status: 429, reason: ReasonPushFailed, says: "limited the rate"},
		"a failure of GitHub":            {status: 502, body: `{"message":"Server Error"}`, reason: ReasonPushFailed, says: "502"},
		"a redirect, which is not taken": {status: 301, headers: map[string]string{"Location": "https://elsewhere.invalid/"}, reason: ReasonPushFailed, says: "redirect"},
		"an answer that is no list":      {status: 200, body: `{"not":"a list"}`, reason: ReasonPushFailed, says: "not what"},
		"422 that it is there already": {open: true, status: 422, exists: true, reason: ReasonPushRejected,
			body: `{"message":"Validation Failed","errors":[{"message":"A pull request already exists for acme:treebind/team/dashboards."}]}`},
		"422 for no commits between": {open: true, status: 422, reason: ReasonPushRejected, says: "No commits between",
			body: `{"message":"Validation Failed","errors":[{"message":"No commits between main and treebind/team/dashboards"}]}`},
		"an opening that has no number": {open: true, status: 201, body: `{"state":"open"}`, reason: ReasonPushFailed, says: "not what"},
	} {
		t.Run(name, func(t *testing.T) {
			s := &stand{status: tt.status, headers: tt.headers, body: tt.body}
			var err error
			if tt.open {
				_, err = client(t, s).Open(context.Background(), branch, "main", "t", "b")
			} else {
				_, err = client(t, s).Find(context.Background(), branch, baseBranch)
			}

			failure, ok := errors.AsType[*Error](err)
			if !ok || failure.Reason != tt.reason {
				t.Fatalf("error = %v, want a %s", err, tt.reason)
			}
			if tt.exists != errors.Is(err, ErrExists) {
				t.Errorf("errors.Is(err, ErrExists) = %t, want %t", !tt.exists, tt.exists)
			}
			if tt.says != "" && !strings.Contains(failure.Message, tt.says) {
				t.Errorf("message = %q, want it to say %q", failure.Message, tt.says)
			}
			if strings.Contains(err.Error(), theToken) {
				t.Errorf("the error holds the token: %v", err)
			}
		})
	}
}

func TestAnAnswerThatHoldsTheTokenIsLeftOut(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusUnprocessableEntity, http.StatusInternalServerError} {
		s := &stand{status: status, body: `{"message":"no access with ` + theToken + `"}`}

		_, err := client(t, s).Open(t.Context(), branch, "main", "t", "b")

		if err == nil || strings.Contains(err.Error(), theToken) || !strings.Contains(err.Error(), leak.LeftOut) {
			t.Errorf("%d: error = %v, want what GitHub said left out", status, err)
		}
	}
}

func TestNoRedirectIsFollowedAndNoTokenGoesWithOne(t *testing.T) {
	var reached atomic.Int32
	elsewhere := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(elsewhere.Close)
	s := &stand{status: http.StatusFound, headers: map[string]string{"Location": elsewhere.URL}}

	_, err := client(t, s).Find(context.Background(), branch, baseBranch)

	if err == nil || reached.Load() != 0 {
		t.Errorf("Find = %v, and the other host was reached %d times, want a refusal and none", err, reached.Load())
	}
}

func TestATokenThatCannotBeMadeIsReportedAsItsKindAndNothingIsAsked(t *testing.T) {
	for name, tt := range map[string]struct {
		cause  error
		reason string
	}{
		"the credentials of the App are refused": {&githubapp.Error{Step: "answer", Status: 401, Auth: true, Message: "GitHub did not accept the signed request"}, ReasonAuthenticationFailed},
		cannotBeReached:                          {&githubapp.Error{Step: "request", Message: cannotBeReached}, ReasonPushFailed},
		"something else":                         {errors.New("the disk"), ReasonPushFailed},
	} {
		t.Run(name, func(t *testing.T) {
			s := &stand{status: http.StatusOK, body: "[]"}
			g := client(t, s, func(g *GitHub) { g.Token = func(context.Context) (string, error) { return "", tt.cause } })

			_, err := g.Find(context.Background(), branch, baseBranch)

			if failure, ok := errors.AsType[*Error](err); !ok || failure.Reason != tt.reason {
				t.Errorf("error = %v, want a %s", err, tt.reason)
			}
			if s.seen != nil {
				t.Error("GitHub was asked without a token")
			}
		})
	}
}

func TestACallThatTakesTooLongEnds(t *testing.T) {
	s := &stand{status: http.StatusOK, body: "[]", delay: 3 * time.Second}
	g := client(t, s, func(g *GitHub) { g.Timeout = 100 * time.Millisecond })

	started := time.Now()
	_, err := g.Find(context.Background(), branch, baseBranch)

	failure, ok := errors.AsType[*Error](err)
	if !ok || failure.Reason != ReasonPushFailed || time.Since(started) > 2*time.Second {
		t.Errorf("error = %v after %v, want a PushFailed that comes within the timeout", err, time.Since(started))
	}
}

func TestNewGitHubRefusesWhatCannotWork(t *testing.T) {
	token := func(context.Context) (string, error) { return theToken, nil }
	httpClient := func() (*http.Client, error) { return http.DefaultClient, nil }
	for name, g := range map[string]GitHub{
		"an address that is not https":  {URL: "http://github.com/acme/dashboards.git", Token: token, NewHTTP: httpClient},
		"an address with no repository": {URL: "https://github.com/acme", Token: token, NewHTTP: httpClient},
		"an address with another path":  {URL: "https://github.com/acme/dashboards/tree/main", Token: token, NewHTTP: httpClient},
		"no way to get a token":         {URL: repositoryURL, NewHTTP: httpClient},
		"no way to make a client":       {URL: repositoryURL, Token: token},
		"an API that is not https":      {URL: repositoryURL, Token: token, NewHTTP: httpClient, APIBase: "http://api.example.invalid"},
		"a negative timeout":            {URL: repositoryURL, Token: token, NewHTTP: httpClient, Timeout: -time.Second},
	} {
		if _, err := NewGitHub(g); err == nil {
			t.Errorf("NewGitHub took %s", name)
		}
	}
	good, err := NewGitHub(GitHub{URL: repositoryURL, Token: token, NewHTTP: httpClient})
	if err != nil || good == nil {
		t.Fatalf("NewGitHub(good) = %v", err)
	}
	if _, err := good.Find(context.Background(), "-x", baseBranch); err == nil {
		t.Error("Find took a branch that is no name of one")
	}
	if _, err := good.Open(context.Background(), "a b", "main", "t", "b"); err == nil {
		t.Error("Open took a branch that is no name of one")
	}
}

// The installation token lasts an hour and the agent makes another before it ends, so a 401 is a token that was revoked or a clock that
// is wrong, and not a permission that is lacking: the agent makes another token once and asks again, and says what the host said.
func TestARefusedTokenIsRenewedOnceAndTheCallIsMadeAgain(t *testing.T) {
	s := &stand{status: http.StatusOK, body: "[]", answers: []int{http.StatusUnauthorized}}
	token, renewed := "old-token", 0
	g := client(t, s, func(g *GitHub) {
		g.Token = func(context.Context) (string, error) { return token, nil }
		g.Renew = func(context.Context) (bool, error) { renewed++; token = "new-token"; return true, nil }
	})

	if _, err := g.Find(context.Background(), branch, baseBranch); err != nil {
		t.Fatalf("Find = %v, want the second call to have worked", err)
	}

	if renewed != 1 || len(s.tokens) != 2 || s.tokens[0] != "Bearer old-token" || s.tokens[1] != "Bearer new-token" {
		t.Errorf("renewed %d times, the host saw %q, want one renewal and the new token on the second call", renewed, s.tokens)
	}
}

func TestATokenThatIsRefusedAgainIsNotTheFaultOfThePermission(t *testing.T) {
	for name, tt := range map[string]struct {
		renew func(context.Context) (bool, error)
		calls int
	}{
		"after a renewal":                {func(context.Context) (bool, error) { return true, nil }, 2},
		"when it is too soon to renew":   {func(context.Context) (bool, error) { return false, nil }, 1},
		"when the renewal does not work": {func(context.Context) (bool, error) { return true, errors.New("the App is refused") }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			s := &stand{status: http.StatusUnauthorized, body: `{"message":"Bad credentials"}`}
			g := client(t, s, func(g *GitHub) { g.Renew = tt.renew })

			_, err := g.Find(context.Background(), branch, baseBranch)

			failure, ok := errors.AsType[*Error](err)
			if !ok || failure.Reason != ReasonAuthenticationFailed || !strings.Contains(failure.Message, "401") {
				t.Fatalf("error = %v, want an AuthenticationFailed that says 401", err)
			}
			if strings.Contains(failure.Message, needsPermission) {
				t.Errorf("message = %q, which tells to give a permission for a token that was refused", failure.Message)
			}
			if len(s.tokens) != tt.calls {
				t.Errorf("the host was asked %d times, want %d: a second call only after a token was made", len(s.tokens), tt.calls)
			}
		})
	}
}

func TestACallWithNoWayToRenewIsRefusedAtOnceByA401(t *testing.T) {
	s := &stand{status: http.StatusUnauthorized}

	_, err := client(t, s).Find(context.Background(), branch, baseBranch)

	if failure, ok := errors.AsType[*Error](err); !ok || failure.Reason != ReasonAuthenticationFailed || len(s.tokens) != 1 {
		t.Errorf("error = %v after %d calls, want one call and an AuthenticationFailed", err, len(s.tokens))
	}
}
