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

package githubapp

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

	"github.com/treebind/treebind/internal/agent/leak"
)

// Client asks the API of GitHub for the token of an installation.
type Client struct {
	// HTTP is the client that makes the call, with the proxy and the certificate authorities of the Treebind. It is copied, and the
	// copy follows no redirect and has a timeout when HTTP has none.
	HTTP *http.Client
	// Base is the address of the API, from APIBase.
	Base string
	// UserAgent is what GitHub is told the agent is, which it requires.
	UserAgent string
	// Now is the time against which the end of a token is judged, time.Now when it is nil.
	Now func() time.Time
	// Timeout is how long the call may take, whatever the timeout of HTTP is: callTimeout when it is zero. The loop of the agent
	// is promised that the call ends.
	Timeout time.Duration
	// PullRequests asks for the right to make pull requests beside the one to write the contents, for a Treebind that sends its
	// commits to a branch of its own (docs/adr/0082). It needs the right to write.
	PullRequests bool
}

// Grant is a token of an installation and when it ends.
type Grant struct {
	Token     string
	ExpiresAt time.Time
}

const (
	stepRequest = "request"
	stepFile    = "file"
	// permissionWrite is the right to write that a token is asked for.
	permissionWrite = "write"
	// callTimeout is how long a call may take.
	callTimeout = 30 * time.Second
	// maxAnswer is the most that is read of an answer, which holds a token and a few lines.
	maxAnswer = 1 << 20
)

// InstallationToken trades the JWT of the App for a token of the installation that is narrowed to the repository and to the
// permission contents, read or write, and to pull_requests: write when the Client is asked for it. The JWT and the token are in no
// error that it returns.
func (c Client) InstallationToken(ctx context.Context, jwt string, installation int64, repository string, write bool) (Grant, error) {
	if c.HTTP == nil {
		return Grant{}, &Error{Step: stepRequest, Message: "the agent has no client to call GitHub with"}
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = callTimeout
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	permission := "read"
	if write {
		permission = permissionWrite
	}
	permissions, asked := map[string]string{"contents": permission}, "contents: "+permission
	if c.PullRequests {
		permissions["pull_requests"], asked = permissionWrite, asked+" and pull_requests: write"
	}
	body, err := json.Marshal(map[string]any{"repositories": []string{repository}, "permissions": permissions})
	if err != nil {
		return Grant{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.Base+"/app/installations/"+strconv.FormatInt(installation, 10)+"/access_tokens", bytes.NewReader(body))
	if err != nil {
		return Grant{}, &Error{Step: stepRequest, Message: "the request to GitHub cannot be made", Err: err}
	}
	request.Header.Set("Authorization", "Bearer "+jwt)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", c.UserAgent)

	client := *c.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(request)
	if err != nil {
		return Grant{}, unreached(caller, err)
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer))
	if err != nil {
		return Grant{}, unreached(caller, err)
	}
	if response.StatusCode != http.StatusCreated {
		if leak.Holds(string(answer), []string{jwt}) {
			answer = []byte(`{"message":"` + leak.LeftOut + `"}`)
		}
		return Grant{}, refused(response, answer, installation, repository, asked)
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	return grantOf(answer, now())
}

// unreached is the error of a call that got no answer. A call that the caller stopped says so, with its cause, and one that took
// the time of the call is a host that does not answer.
func unreached(caller context.Context, err error) error {
	if caller.Err() != nil {
		return fmt.Errorf("the request to GitHub was stopped: %w", caller.Err())
	}
	// What the transport says holds the address that was asked and no header, but the error of an url is only what is under it.
	if wrapped, ok := errors.AsType[*url.Error](err); ok {
		err = wrapped.Err
	}
	return &Error{Step: stepRequest, Message: fmt.Sprintf("GitHub cannot be reached: %v", err), Err: err}
}

// refused is the error of an answer that is not a token, by its status: what is wrong with the credentials of the App is an
// authentication failure, and what is not theirs, a limit of the rate or a failure of GitHub, is not.
func refused(response *http.Response, answer []byte, installation int64, repository, asked string) error {
	var said struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(answer, &said)
	says := whatGitHubSays(said.Message)
	failure := func(auth bool, format string, args ...any) error {
		return &Error{Step: "answer", Status: response.StatusCode, Auth: auth, Message: fmt.Sprintf(format, args...) + says}
	}
	status := response.StatusCode
	limited := status == http.StatusTooManyRequests || status == http.StatusForbidden &&
		(response.Header.Get("X-RateLimit-Remaining") == "0" || response.Header.Get("Retry-After") != "" ||
			strings.Contains(strings.ToLower(said.Message), "rate limit"))
	switch {
	case limited:
		return failure(false, "GitHub limited the rate of the requests (%d), so the agent asks again later", status)
	case status == http.StatusUnauthorized:
		return failure(true, "GitHub did not accept the signed request of the App (401): check the appID, that the private key "+
			"is one of this App, and the clock of the node")
	case status == http.StatusNotFound:
		return failure(true, "GitHub does not know the installation %d (404): check installationID, and that the App is installed "+
			"on the account of the repository", installation)
	case status == http.StatusForbidden:
		return failure(true, "GitHub refused the request of the App (403), as for an installation that is suspended")
	case status == http.StatusUnprocessableEntity:
		return failure(true, "GitHub cannot give a token for the repository %q with %s (422): the repository is not one "+
			"of the installation, or the App has not been granted that permission on it", repository, asked)
	case status >= 300 && status < 400:
		return failure(false, "GitHub answered with a redirect (%d), which the agent does not follow", status)
	}
	return failure(false, "GitHub answered %d", status)
}

// grantOf reads the token and its end from the answer, and refuses an answer that has no token that a credential helper may
// give, or that is over already.
func grantOf(answer []byte, now time.Time) (Grant, error) {
	var said struct {
		Token     string `json:"token"`
		ExpiresAt string `json:"expires_at"`
	}
	bad := func(message string) error {
		return &Error{Step: "answer", Status: http.StatusCreated, Message: message}
	}
	if err := json.Unmarshal(answer, &said); err != nil {
		return Grant{}, bad("the answer of GitHub is not what it says it is")
	}
	if said.Token == "" {
		return Grant{}, bad("the answer of GitHub has no token")
	}
	// What the credential helper refuses: a space or a control character would end the answer that it gives to Git.
	for _, r := range said.Token {
		if r <= ' ' || r >= 0x7f {
			return Grant{}, bad("the token in the answer of GitHub has a character that a token never has")
		}
	}
	ends, err := time.Parse(time.RFC3339, said.ExpiresAt)
	if err != nil {
		return Grant{}, bad("the answer of GitHub does not say when the token expires")
	}
	if !ends.After(now) {
		return Grant{}, bad("the token in the answer of GitHub expires in the past")
	}
	return Grant{Token: said.Token, ExpiresAt: ends}, nil
}
