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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/treebind/treebind/internal/agent/git"
	"github.com/treebind/treebind/internal/agent/githubapp"
	"github.com/treebind/treebind/internal/agent/leak"
)

const (
	// callTimeout is how long a call may take, whatever the timeout of the client is.
	callTimeout = 30 * time.Second
	// maxAnswer is the most that is read of an answer: a list of five pull requests is a few kilobytes of what GitHub says of each.
	maxAnswer = 1 << 20
	// perPage is how many pull requests Find asks for: the newest says what is, and the others are a margin.
	perPage = 5
	// maxSaid is the most that is kept of what the host says in a message.
	maxSaid = 200
)

// GitHub is the API of GitHub, or of a GitHub Enterprise Server, for the repository of an address.
type GitHub struct {
	// URL is the address of the repository, which gives the API to call and the owner and the name of the repository.
	URL string
	// UserAgent is what GitHub is told the agent is, which it requires.
	UserAgent string
	// Token gives the installation token of the App, which is the one that the credential helper of Git gives: it is the call that
	// makes it when it has to, and it holds nothing of it in an error.
	Token func(ctx context.Context) (string, error)
	// NewHTTP makes the client that calls the API, with the proxy and the certificate authorities of the Treebind. It is asked for
	// at each call, so that a bundle of authorities that was changed is used with no restart.
	NewHTTP func() (*http.Client, error)
	// APIBase is the address of the API when it is not the one that the host of the repository gives, which only the tests set. It
	// is https://.
	APIBase string
	// Timeout is how long a call may take: callTimeout when it is zero.
	Timeout time.Duration
	// Renew, when it is set, makes another token after the host refused the one that was used, and says whether it did and why not. It
	// is the one of the token source of the agent, which makes none when one was made a moment ago. With none, a refused token is the
	// answer.
	Renew func(ctx context.Context) (bool, error)

	base, owner, name string
}

// NewGitHub checks the settings and makes the client. It refuses an address that is not https://host/owner/name.
func NewGitHub(g GitHub) (*GitHub, error) {
	switch {
	case g.Token == nil:
		return nil, errors.New("pullrequest: there is no way to get a token")
	case g.NewHTTP == nil:
		return nil, errors.New("pullrequest: there is no way to make a client to call the API with")
	case g.Timeout < 0:
		return nil, errors.New("pullrequest: the timeout must not be negative")
	}
	base, err := githubapp.APIBase(g.URL)
	if err != nil {
		return nil, fmt.Errorf("pullrequest: %w", err)
	}
	if g.APIBase != "" {
		if !strings.HasPrefix(g.APIBase, "https://") {
			return nil, errors.New("pullrequest: the API must be at an https:// address")
		}
		base = strings.TrimRight(g.APIBase, "/")
	}
	owner, name, err := githubapp.Repository(g.URL)
	if err != nil {
		return nil, fmt.Errorf("pullrequest: %w", err)
	}
	g.base, g.owner, g.name = base, owner, name
	return &g, nil
}

// reply is a pull request as GitHub words it.
type reply struct {
	Number   int     `json:"number"`
	URL      string  `json:"html_url"`
	State    string  `json:"state"`
	MergedAt *string `json:"merged_at"`
	Head     struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

func (r reply) pullRequest() (PullRequest, bool) {
	if r.Number <= 0 || r.URL == "" {
		return PullRequest{}, false
	}
	state := Closed
	switch {
	case r.MergedAt != nil && *r.MergedAt != "":
		state = Merged
	case r.State == "open":
		state = Open
	}
	return PullRequest{Number: r.Number, URL: r.URL, State: state, Head: r.Head.SHA}, true
}

// Find returns the pull requests of the branch into base, newest first, in any state. A pull request that a person made from the
// branch into another branch is not the agent's.
func (g *GitHub) Find(ctx context.Context, branch, base string) ([]PullRequest, error) {
	for _, name := range []string{branch, base} {
		if err := git.CheckBranchName(name); err != nil {
			return nil, fmt.Errorf("pullrequest: %w", err)
		}
	}
	query := url.Values{
		"head": {g.owner + ":" + branch}, "base": {base}, "state": {"all"}, "sort": {"created"}, "direction": {"desc"},
		"per_page": {strconv.Itoa(perPage)},
	}
	status, header, answer, err := g.call(ctx, http.MethodGet, "/pulls?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, refused(status, header, answer, "look for the pull requests of the branch", false)
	}
	var replies []reply
	if err := json.Unmarshal(answer, &replies); err != nil {
		return nil, &Error{Reason: ReasonPushFailed, Message: "the answer of GitHub is not what the agent asks for: a list of pull requests"}
	}
	found := make([]PullRequest, 0, len(replies))
	for _, r := range replies {
		pr, ok := r.pullRequest()
		if !ok {
			return nil, &Error{Reason: ReasonPushFailed, Message: "the answer of GitHub is not what the agent asks for: a pull request with no number or address"}
		}
		found = append(found, pr)
	}
	return found[:min(len(found), perPage)], nil
}

// Open makes the pull request of the branch into base.
func (g *GitHub) Open(ctx context.Context, branch, base, title, body string) (PullRequest, error) {
	for _, name := range []string{branch, base} {
		if err := git.CheckBranchName(name); err != nil {
			return PullRequest{}, fmt.Errorf("pullrequest: %w", err)
		}
	}
	sent, err := json.Marshal(map[string]string{"title": title, "head": branch, "base": base, "body": body})
	if err != nil {
		return PullRequest{}, err
	}
	status, header, answer, err := g.call(ctx, http.MethodPost, "/pulls", sent)
	if err != nil {
		return PullRequest{}, err
	}
	if status != http.StatusCreated {
		return PullRequest{}, refused(status, header, answer, "make the pull request of the branch", true)
	}
	var r reply
	pr, ok := PullRequest{}, false
	if json.Unmarshal(answer, &r) == nil {
		pr, ok = r.pullRequest()
	}
	if !ok {
		return PullRequest{}, &Error{Reason: ReasonPushFailed, Message: "the answer of GitHub is not what the agent asks for: a pull request with a number and an address"}
	}
	return pr, nil
}

// call makes one call to the pulls of the repository, and returns the status, the headers and the answer. A 401 is a token that the
// host does not take, which is no fault of the permission: the agent makes another once, when it has a way to, and calls again.
func (g *GitHub) call(ctx context.Context, method, path string, body []byte) (int, http.Header, []byte, error) {
	status, header, answer, err := g.callOnce(ctx, method, path, body)
	if err != nil || status != http.StatusUnauthorized || g.Renew == nil {
		return status, header, answer, err
	}
	renewed, renewErr := g.Renew(ctx)
	if renewErr != nil || !renewed {
		return status, header, answer, nil
	}
	return g.callOnce(ctx, method, path, body)
}

// callOnce makes one call to the pulls of the repository, with the token. It follows no redirect.
func (g *GitHub) callOnce(ctx context.Context, method, path string, body []byte) (int, http.Header, []byte, error) {
	timeout := g.Timeout
	if timeout <= 0 {
		timeout = callTimeout
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	token, err := g.Token(ctx)
	if err != nil {
		reason := ReasonPushFailed
		if failed, ok := errors.AsType[interface {
			error
			AuthFailed() bool
		}](err); ok && failed.AuthFailed() {
			reason = ReasonAuthenticationFailed
		}
		return 0, nil, nil, &Error{Reason: reason, Message: "the token for GitHub cannot be made: " + err.Error(), Err: err}
	}
	client, err := g.NewHTTP()
	if err != nil {
		return 0, nil, nil, &Error{Reason: ReasonPushFailed, Message: fmt.Sprintf("the call to GitHub cannot be made: %v", err), Err: err}
	}
	defer client.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, method, g.base+"/repos/"+g.owner+"/"+g.name+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, &Error{Reason: ReasonPushFailed, Message: "the request to GitHub cannot be made", Err: err}
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	request.Header.Set("User-Agent", g.UserAgent)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := c.Do(request)
	if err != nil {
		return 0, nil, nil, unreached(caller, err)
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer))
	if err != nil {
		return 0, nil, nil, unreached(caller, err)
	}
	if response.StatusCode >= 300 && leak.Holds(string(answer), []string{token}) {
		answer = []byte(`{"message":"` + leak.LeftOut + `"}`)
	}
	return response.StatusCode, response.Header, answer, nil
}

// unreached is the error of a call that got no answer. What the transport says holds the address that was asked, and the error of
// an url is only what is under it.
func unreached(caller context.Context, err error) error {
	if caller.Err() != nil {
		return &Error{Reason: ReasonPushFailed, Message: fmt.Sprintf("the request to GitHub was stopped: %v", caller.Err()), Err: caller.Err()}
	}
	if wrapped, ok := errors.AsType[*url.Error](err); ok {
		err = wrapped.Err
	}
	return &Error{Reason: ReasonPushFailed, Message: fmt.Sprintf("GitHub cannot be reached: %v", err), Err: err}
}

// refused is the error of an answer that is not the one asked for, by its status. What is wrong with the credentials or the
// permission of the App is an authentication failure, and what is not theirs, a limit of the rate or a failure of GitHub, is not.
// A 422 of the opening is the host refusing the request for what it says, and one that says that the pull request is there already
// is ErrExists.
func refused(status int, header http.Header, answer []byte, doing string, opening bool) error {
	var said struct {
		Message string `json:"message"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(answer, &said)
	words := make([]string, 0, 1+len(said.Errors))
	words = append(words, said.Message)
	for _, e := range said.Errors {
		words = append(words, e.Message)
	}
	says := safe(strings.Join(words, "; "))
	if says != "" {
		says = ": " + says
	}
	limited := status == http.StatusTooManyRequests || status == http.StatusForbidden &&
		(header.Get("X-RateLimit-Remaining") == "0" || header.Get("Retry-After") != "" || strings.Contains(strings.ToLower(said.Message), "rate limit"))
	switch {
	case limited:
		return &Error{Reason: ReasonPushFailed, Message: fmt.Sprintf("GitHub limited the rate of the requests (%d), so the agent asks again later", status)}
	case status == http.StatusUnauthorized:
		return &Error{Reason: ReasonAuthenticationFailed, Message: fmt.Sprintf("GitHub did not accept the token of the App (401) when the agent "+
			"tried to %s: it may have been revoked, or the clock of the node may be wrong, and the agent makes another%s", doing, says)}
	case status == http.StatusForbidden || status == http.StatusNotFound:
		return &Error{Reason: ReasonAuthenticationFailed, Message: fmt.Sprintf("GitHub did not let the agent %s (%d): give the App the "+
			"permission Pull requests: write on the repository, and check that it is installed on it%s", doing, status, says)}
	case opening && status == http.StatusUnprocessableEntity:
		if strings.Contains(strings.ToLower(strings.Join(words, " ")), "already exists") {
			return &Error{Reason: ReasonPushRejected, Message: "a pull request of the branch exists already" + says, Err: ErrExists}
		}
		return &Error{Reason: ReasonPushRejected, Message: "GitHub refused to " + doing + says}
	case status >= 300 && status < 400:
		return &Error{Reason: ReasonPushFailed, Message: fmt.Sprintf("GitHub answered with a redirect (%d), which the agent does not follow", status)}
	}
	return &Error{Reason: ReasonPushFailed, Message: fmt.Sprintf("GitHub answered %d when the agent tried to %s%s", status, doing, says)}
}

// safe is what the host said, made safe to put in a sentence: printable ASCII only, and at most maxSaid characters.
func safe(message string) string {
	var b strings.Builder
	for _, r := range message {
		if r >= 0x20 && r < 0x7f && b.Len() < maxSaid {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}
