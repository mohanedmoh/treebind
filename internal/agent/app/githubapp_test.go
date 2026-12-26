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

package app

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/agent/config"
)

const (
	appRepository = "https://github.com/acme/dashboards.git"
	appTestToken  = "tbapp-token-for-the-app-test"
	appWrite      = "write"
)

// anApp is an agent whose settings are those of a GitHub App, with a stand-in of the API that it calls, and what the stand-in was
// asked for.
type anApp struct {
	a        *agent
	tokenDir string
	asked    chan map[string]any
	// pulls are the calls that the stand-in got to the pull requests of the repository, in order.
	pulls chan pullCall
}

// pullCall is a call to the pull requests of the repository, as the stand-in of the API saw it.
type pullCall struct {
	method, path, query, authorization string
	body                               map[string]any
}

func newAnApp(t *testing.T, direction string) *anApp {
	t.Helper()
	asked := make(chan map[string]any, 4)
	pulls := make(chan pullCall, 16)
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if strings.HasPrefix(r.URL.Path, "/repos/") {
			pulls <- pullCall{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), body}
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusCreated)
				_, _ = fmt.Fprint(w, `{"number":12,"html_url":"https://github.com/acme/dashboards/pull/12","state":"open","merged_at":null,"head":{"sha":"1111111111111111111111111111111111111111"}}`)
				return
			}
			_, _ = fmt.Fprint(w, "[]")
			return
		}
		asked <- body
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":%q,"expires_at":%q}`, appTestToken, time.Now().Add(time.Hour).Format(time.RFC3339))
	}))
	t.Cleanup(api.Close)
	dir := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "private-key.pem")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0o600); err != nil {
		t.Fatal(err)
	}
	authorities := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(authorities, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	tokenDir := filepath.Join(dir, "token")
	t.Cleanup(func(dirBefore, baseBefore string) func() {
		return func() { gitHubAppTokenDir, gitHubAppAPIBase = dirBefore, baseBefore }
	}(gitHubAppTokenDir, gitHubAppAPIBase))
	gitHubAppTokenDir, gitHubAppAPIBase = tokenDir, api.URL

	a := &agent{}
	withRepository(cloned)(&a.Options)
	a.Config.MountPath = claimOfTheTests
	a.Config.RepoURL = appRepository
	a.Config.SyncDirection = direction
	a.Config.GitHubAppID, a.Config.GitHubAppInstallationID, a.Config.GitHubAppKeyFile = 123456, 7890123, keyFile
	a.Config.CABundleFile = authorities
	return &anApp{a: a, tokenDir: tokenDir, asked: asked, pulls: pulls}
}

// The settings of a GitHub App make the Runners of the agent ask a source for the token, which goes in a private file that the
// credential helper reads, and the token is asked for with the right to read for a Treebind that only pulls and to write for one that
// syncs in both directions.
func TestEveryRunnerOfTheAgentGetsTheTokenOfTheGitHubAppItWasGiven(t *testing.T) {
	for direction, permission := range map[string]string{config.DirectionPull: "read", config.DirectionBidirectional: appWrite} {
		t.Run(direction, func(t *testing.T) {
			app := newAnApp(t, direction)

			options, err := app.a.checkoutOptions()

			if err != nil {
				t.Fatal(err)
			}
			git := options.Git
			wantFile := filepath.Join(app.tokenDir, "installation-token")
			if git.TokenSource == nil || git.Token.File != wantFile || git.Token.URL != appRepository || git.Token.Helper == "" {
				t.Fatalf("the Runners are given the source %v and the token %+v, want a source, the file %s and the address", git.TokenSource, git.Token, wantFile)
			}
			if info, err := os.Stat(app.tokenDir); err != nil || info.Mode().Perm() != 0o700 {
				t.Errorf("the directory of the token is %v, %v, want 0700", info, err)
			}
			// The first command that asks the host makes the token, with the right that the direction needs, and puts it in the file.
			if err := git.TokenSource.Ensure(context.Background()); err != nil {
				t.Fatal(err)
			}
			body := <-app.asked
			if permissions, _ := body["permissions"].(map[string]any); permissions["contents"] != permission || len(permissions) != 1 {
				t.Errorf("the token was asked for with %v, want contents: %s and nothing else", body["permissions"], permission)
			}
			if repositories, _ := body["repositories"].([]any); len(repositories) != 1 || repositories[0] != "dashboards" {
				t.Errorf("the token was asked for for %v, want the repository of the address", body["repositories"])
			}
			if got, err := os.ReadFile(wantFile); err != nil || string(got) != appTestToken {
				t.Errorf("the token file holds %q, %v", got, err)
			}
		})
	}
}

func TestAnAgentWithATokenOrNoAuthHasNoSourceOfTokens(t *testing.T) {
	for name, change := range map[string]func(*agent){
		"a token file": func(a *agent) {
			a.Config.GitHubAppID, a.Config.GitHubAppInstallationID, a.Config.GitHubAppKeyFile = 0, 0, ""
			a.Config.TokenFile = "/etc/treebind/token/token"
		},
		"no auth": func(a *agent) {
			a.Config.GitHubAppID, a.Config.GitHubAppInstallationID, a.Config.GitHubAppKeyFile = 0, 0, ""
		},
	} {
		app := newAnApp(t, config.DirectionPull)
		change(app.a)

		options, err := app.a.checkoutOptions()

		if err != nil || options.Git.TokenSource != nil {
			t.Errorf("%s: source %v, error %v, want none", name, options.Git.TokenSource, err)
		}
		if _, statErr := os.Stat(app.tokenDir); statErr == nil {
			t.Errorf("%s: the directory of the token was made", name)
		}
	}
}

func TestTheUserNameOfTheTokenReachesGit(t *testing.T) {
	app := newAnApp(t, config.DirectionPull)
	app.a.Config.GitHubAppID, app.a.Config.GitHubAppInstallationID, app.a.Config.GitHubAppKeyFile = 0, 0, ""
	app.a.Config.TokenFile, app.a.Config.TokenUsername = "/etc/treebind/token/token", "x-token-auth"

	options, err := app.a.checkoutOptions()

	if err != nil || options.Git.Token.Username != "x-token-auth" {
		t.Errorf("Git is given the token with the user name %q (%v), want the one of the Treebind", options.Git.Token.Username, err)
	}
}

// The call to the API goes through the proxy that the Treebind names, and trusts the authorities that it names and no others, and is
// made again for each token, so that a ConfigMap that was changed is used.
func TestTheCallToTheAPIOfGitHubUsesTheProxyAndTheAuthoritiesOfTheTreebind(t *testing.T) {
	app := newAnApp(t, config.DirectionPull)
	app.a.Config.HTTPSProxy = "http://proxy.example:3128"

	client, err := app.a.gitHubAppClient()

	if err != nil {
		t.Fatal(err)
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport.Proxy == nil {
		t.Fatalf("the client has the transport %T with no proxy", client.Transport)
	}
	request, _ := http.NewRequest(http.MethodGet, "https://api.github.com/app", nil)
	if got, err := transport.Proxy(request); err != nil || got == nil || got.Host != "proxy.example:3128" {
		t.Errorf("the call goes through %v, %v, want the proxy of the Treebind", got, err)
	}
	if transport.TLSClientConfig == nil || transport.TLSClientConfig.RootCAs == nil {
		t.Error("the call does not trust the authorities of the Treebind")
	}

	// A bundle that holds no certificate is a failure of the call, said at each token, and not of the App.
	if err := os.WriteFile(app.a.Config.CABundleFile, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.a.gitHubAppClient(); err == nil {
		t.Error("a bundle with no certificate was taken, so a change of the ConfigMap is not read again")
	}
}
