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
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/agent/leak"
)

const (
	apiGitHub      = "https://api.github.com"
	repositoryURL  = "https://github.com/acme/dashboards.git"
	testAgent      = "treebind-agent/test"
	appID          = 123456
	installationID = 7890123
	theToken       = "test-installation-token-0123456789"
	rateWord       = "rate"
)

// github is a stand-in for the API that asks what GitHub asks, and gives the answer that the test says.
type github struct {
	t       *testing.T
	status  int
	body    string
	headers map[string]string
	seen    *http.Request
	sent    map[string]any
	jwt     string
	// echo says the header of the request back in the answer.
	echo bool
}

func (g *github) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.seen, g.jwt = r, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	g.sent = map[string]any{}
	_ = json.NewDecoder(r.Body).Decode(&g.sent)
	for name, value := range g.headers {
		w.Header().Set(name, value)
	}
	w.WriteHeader(g.status)
	if g.echo {
		g.body = `{"message":"you sent ` + r.Header.Get("Authorization") + `"}`
	}
	_, _ = w.Write([]byte(g.body))
}

// ask asks the stand-in for a token, as the Source does, with the JWT of the App.
func ask(t *testing.T, g *github, write bool) (Grant, error) {
	t.Helper()
	server := httptest.NewTLSServer(g)
	t.Cleanup(server.Close)
	key := appKey(t)
	jwt, err := Sign(key, appID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	client := Client{HTTP: server.Client(), Base: server.URL, UserAgent: testAgent}
	grant, err := client.InstallationToken(context.Background(), jwt, installationID, dashboards, write)
	if err != nil && (strings.Contains(err.Error(), jwt) || strings.Contains(err.Error(), theToken)) {
		t.Errorf("the error holds the JWT or the token: %v", err)
	}
	return grant, err
}

func TestInstallationTokenAsksWhatGitHubAsksFor(t *testing.T) {
	for write, permission := range map[bool]string{false: "read", true: permissionWrite} {
		g := &github{t: t, status: http.StatusCreated, body: `{"token":"` + theToken + `","expires_at":"` +
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`}

		grant, err := ask(t, g, write)

		if err != nil || grant.Token != theToken || time.Until(grant.ExpiresAt) < 50*time.Minute {
			t.Fatalf("write %t: InstallationToken = %+v, %v, want the token for an hour", write, grant, err)
		}
		if g.seen.Method != http.MethodPost || g.seen.URL.Path != "/app/installations/7890123/access_tokens" {
			t.Errorf("the request is %s %s", g.seen.Method, g.seen.URL.Path)
		}
		for name, want := range map[string]string{
			"Accept": "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28", "User-Agent": testAgent,
			"Content-Type": "application/json",
		} {
			if got := g.seen.Header.Get(name); got != want {
				t.Errorf("header %s = %q, want %q", name, got, want)
			}
		}
		// The JWT is the one of the App, as GitHub verifies it, and the token is narrowed to one repository and one permission.
		_, claims := verified(t, g.jwt, &appKey(t).PublicKey)
		if claims["iss"] != "123456" {
			t.Errorf("iss = %v", claims["iss"])
		}
		if repositories, _ := g.sent["repositories"].([]any); len(repositories) != 1 || repositories[0] != dashboards {
			t.Errorf("repositories = %v, want [dashboards]", g.sent["repositories"])
		}
		if permissions, _ := g.sent["permissions"].(map[string]any); len(permissions) != 1 || permissions["contents"] != permission {
			t.Errorf("permissions = %v, want contents: %s and nothing else", g.sent["permissions"], permission)
		}
	}
}

func TestInstallationTokenSaysWhyGitHubDidNotGiveOne(t *testing.T) {
	ends := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	for name, test := range map[string]struct {
		status  int
		body    string
		headers map[string]string
		auth    bool
		want    []string
	}{
		"the JWT is refused":                  {401, `{"message":"A JSON web token could not be decoded"}`, nil, true, []string{"401", "appID", "private key", "clock", "could not be decoded"}},
		"the installation is not there":       {404, `{"message":"Not Found"}`, nil, true, []string{"404", "installationID", "7890123", "installed"}},
		"the installation is suspended":       {403, `{"message":"This installation has been suspended"}`, nil, true, []string{"403", "suspended"}},
		"a limit of the rate, by the header":  {403, `{"message":"Forbidden"}`, map[string]string{"X-RateLimit-Remaining": "0"}, false, []string{rateWord}},
		"a limit of the rate, by its words":   {403, `{"message":"API rate limit exceeded"}`, nil, false, []string{rateWord}},
		"a limit of the rate, by Retry-After": {403, `{"message":"Forbidden"}`, map[string]string{"Retry-After": "30"}, false, []string{rateWord}},
		"too many requests":                   {429, `{}`, nil, false, []string{rateWord}},
		"the repository or the permission":    {422, `{"message":"There is at least one repository that does not exist or is not accessible to the parent installation"}`, nil, true, []string{"422", `"dashboards"`, "contents", "not accessible"}},
		"a failure of GitHub":                 {500, `<html>oops</html>`, nil, false, []string{"500"}},
		"a gateway that fails":                {502, ``, nil, false, []string{"502"}},
		"an answer with no token":             {201, `{"expires_at":"` + ends + `"}`, nil, false, []string{"no token"}},
		"a token with a space in it":          {201, `{"token":"ghs abc","expires_at":"` + ends + `"}`, nil, false, []string{"token"}},
		"a token that is over":                {201, `{"token":"` + theToken + `","expires_at":"2020-01-01T00:00:00Z"}`, nil, false, []string{"expires"}},
		"an end that is no time":              {201, `{"token":"` + theToken + `","expires_at":"soon"}`, nil, false, []string{"expires"}},
		"an answer that is no JSON":           {201, `not json`, nil, false, []string{"answer"}},
		"a redirect":                          {302, ``, map[string]string{"Location": "https://elsewhere.example/"}, false, []string{"302", "redirect"}},
		"a message with control characters":   {401, "{\"message\":\"bad\\u001b[2J\\nline\"}", nil, true, []string{"bad[2Jline"}},
	} {
		g := &github{t: t, status: test.status, body: test.body, headers: test.headers}

		grant, err := ask(t, g, false)

		var failure *Error
		if !errors.As(err, &failure) {
			t.Errorf("%s: error = %v (%+v), want an *Error", name, err, grant)
			continue
		}
		if failure.Auth != test.auth || failure.AuthFailed() != test.auth {
			t.Errorf("%s: Auth = %t, want %t: %v", name, failure.Auth, test.auth, err)
		}
		for _, want := range test.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %q does not say %q", name, err, want)
			}
		}
		if strings.ContainsAny(err.Error(), "\n\x1b") {
			t.Errorf("%s: the sentence has a control character: %q", name, err)
		}
	}
}

func TestAnAnswerThatHoldsTheSignedRequestOfTheAppIsLeftOut(t *testing.T) {
	_, err := ask(t, &github{t: t, status: http.StatusUnauthorized, echo: true}, true)

	if err == nil || !strings.Contains(err.Error(), leak.LeftOut) {
		t.Errorf("error = %v, want what GitHub said left out", err)
	}
}

func TestInstallationTokenSaysAHostThatCannotBeReachedIsNotARefusal(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	client := Client{HTTP: server.Client(), Base: server.URL}
	server.Close()

	_, err := client.InstallationToken(context.Background(), "x.y.z", installationID, dashboards, false)

	var failure *Error
	if !errors.As(err, &failure) || failure.Auth || !strings.Contains(err.Error(), "cannot be reached") {
		t.Errorf("error = %v, want an error that is not an authentication failure and says the host cannot be reached", err)
	}
}

func TestInstallationTokenStopsWhenItIsToldTo(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { time.Sleep(time.Second) }))
	t.Cleanup(server.Close)
	client := Client{HTTP: server.Client(), Base: server.URL}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := client.InstallationToken(ctx, "x.y.z", installationID, dashboards, false)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want it to wrap the deadline", err)
	}
}

// The call has a time of its own, whatever the client that it is given allows, because the loop is promised that it ends.
func TestInstallationTokenEndsWithinItsOwnTimeWhateverTheClientAllows(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { time.Sleep(2 * time.Second) }))
	t.Cleanup(server.Close)
	hc := server.Client()
	hc.Timeout = time.Hour
	client := Client{HTTP: hc, Base: server.URL, Timeout: 100 * time.Millisecond}

	began := time.Now()
	_, err := client.InstallationToken(context.Background(), "x.y.z", installationID, dashboards, false)

	var failure *Error
	if !errors.As(err, &failure) || failure.Auth || time.Since(began) > time.Second {
		t.Errorf("error = %v after %v, want a failure that is not the host's refusal, within the time of the call", err, time.Since(began))
	}
}

func TestInstallationTokenWithNoClientIsAnErrorAndNoPanic(t *testing.T) {
	if _, err := (Client{Base: apiGitHub}).InstallationToken(context.Background(), "x.y.z", 1, "x", false); err == nil {
		t.Error("no error")
	}
}

func TestInstallationTokenAsksForPullRequestsOnlyWhenTheModeNeedsThem(t *testing.T) {
	g := &github{t: t, status: http.StatusCreated, body: `{"token":"` + theToken + `","expires_at":"` +
		time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`}
	server := httptest.NewTLSServer(g)
	t.Cleanup(server.Close)
	jwt, err := Sign(appKey(t), appID, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	client := Client{HTTP: server.Client(), Base: server.URL, UserAgent: testAgent, PullRequests: true}
	if _, err := client.InstallationToken(context.Background(), jwt, installationID, dashboards, true); err != nil {
		t.Fatal(err)
	}

	permissions, _ := g.sent["permissions"].(map[string]any)
	if len(permissions) != 2 || permissions["contents"] != permissionWrite || permissions["pull_requests"] != permissionWrite {
		t.Errorf("permissions = %v, want contents: write and pull_requests: write and nothing else", g.sent["permissions"])
	}
}

func TestTheRefusalOfAPermissionNamesEveryPermissionThatWasAsked(t *testing.T) {
	g := &github{t: t, status: http.StatusUnprocessableEntity, body: `{"message":"Validation Failed"}`}
	server := httptest.NewTLSServer(g)
	t.Cleanup(server.Close)
	jwt, err := Sign(appKey(t), appID, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	for pullRequests, want := range map[bool][]string{
		true:  {"contents: write", "pull_requests: write"},
		false: {"contents: write"},
	} {
		client := Client{HTTP: server.Client(), Base: server.URL, UserAgent: testAgent, PullRequests: pullRequests}
		_, err := client.InstallationToken(context.Background(), jwt, installationID, dashboards, true)
		if err == nil {
			t.Fatal("a refused request gave a token")
		}
		for _, text := range want {
			if !strings.Contains(err.Error(), text) {
				t.Errorf("pull requests %t: the error %q does not name %q", pullRequests, err, text)
			}
		}
		if !pullRequests && strings.Contains(err.Error(), "pull_requests") {
			t.Errorf("the error names a permission that was not asked: %v", err)
		}
	}
}
