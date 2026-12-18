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
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/githubapp"
)

const (
	cmdInit        = "init"
	pemCertificate = "CERTIFICATE"
)

// appClock is the clock of a source that a test moves.
type appClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *appClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *appClock) pass(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// appToken is the token that the stand-in of the API gives the n-th time, which the server of the repository is told to ask for.
func appToken(n int32) string { return fmt.Sprintf("tbapp-token-%d-7b3e5a1c", n) }

// The real Git, a server that asks for a token, and a stand-in for the API that makes one: the source puts each token where the
// credential helper reads it, Git is let in with it, and when the server stops taking the token that is held, one more is made and
// the command is run again. When the App itself is refused, what is said is why, and no token is in anything that is said.
func TestARunnerWithTheTokenOfAGitHubAppIsLetInAndRenewsATokenThatTheHostRefuses(t *testing.T) {
	f := newTokenFixture(t)
	bare := filepath.Join(f.served, "acme", "dashboards.git")
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{cmdInit, "-q", "--bare", bare}, {"--git-dir", bare, configFile, "http.receivepack", "true"}} {
		if out, err := f.repo.plainErr(nil, args...); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	f.repo.plain(cmdPush, "-q", bare, "HEAD:refs/heads/main")
	repoURL := f.server.origin() + "/acme/dashboards.git"

	// The stand-in of the API.
	var mints atomic.Int32
	var status atomic.Int32
	status.Store(http.StatusCreated)
	clock := &appClock{now: time.Now()}
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := mints.Add(1)
		w.WriteHeader(int(status.Load()))
		if status.Load() == http.StatusCreated {
			_, _ = fmt.Fprintf(w, `{"token":%q,"expires_at":%q}`, appToken(n), clock.Now().Add(time.Hour).Format(time.RFC3339))
		} else {
			_, _ = fmt.Fprint(w, `{"message":"This installation has been suspended"}`)
		}
	}))
	t.Cleanup(api.Close)
	apiCA := filepath.Join(t.TempDir(), "api-ca.pem")
	if err := os.WriteFile(apiCA, pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: api.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}

	// The key of the App and the file that the token goes to.
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	dir := tempDir(t)
	keyFile := filepath.Join(dir, "private-key.pem")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0o600); err != nil {
		t.Fatal(err)
	}
	tokenDir := filepath.Join(dir, "token")
	if err := os.Mkdir(tokenDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(tokenDir, "installation-token")
	source, err := githubapp.New(githubapp.Options{
		AppID: 123456, InstallationID: 7890123, KeyFile: keyFile, URL: repoURL, File: tokenFile, UserAgent: "treebind-agent/test",
		APIBase: api.URL, Now: clock.Now,
		NewHTTP: func() (*http.Client, error) { return githubapp.NewHTTPClient("", apiCA) },
	})
	if err != nil {
		t.Fatal(err)
	}
	runner := f.runner(func(o *Options) {
		o.TokenSource = source
		o.Token = Token{File: tokenFile, URL: repoURL, Helper: f.helper}
	})
	ls := func() error { return f.run(runner, subcommandLsRemote, "--", repoURL) }

	// A token is made before the first command that asks the host, and the helper gives it to Git.
	f.server.want(appToken(1))
	if err := ls(); err != nil || mints.Load() != 1 || !f.server.gotToken(appToken(1)) {
		t.Fatalf("first command: %v, %d tokens, the server saw the token: %t", err, mints.Load(), f.server.gotToken(appToken(1)))
	}
	if err := ls(); err != nil || mints.Load() != 1 {
		t.Errorf("a second command a moment later: %v, %d tokens, want the same token", err, mints.Load())
	}

	// The host stops taking the token that is held, as when it is revoked: one more is made, and the command is run again.
	f.server.want(appToken(2))
	clock.pass(2 * time.Minute)
	if err := ls(); err != nil || mints.Load() != 2 || !f.server.gotToken(appToken(2)) {
		t.Fatalf("after the token was refused: %v, %d tokens, the server saw the new token: %t", err, mints.Load(), f.server.gotToken(appToken(2)))
	}

	// The host refuses the App as well: a person is told why.
	f.server.want(appToken(3))
	status.Store(http.StatusForbidden)
	clock.pass(2 * time.Minute)
	err = ls()
	if !AuthenticationFailed(err) || err == nil || !strings.Contains(err.Error(), "suspended") || !strings.Contains(err.Error(), "403") {
		t.Errorf("when the App is refused: %v, want an authentication failure that says that the installation is suspended", err)
	}
	for n := int32(1); n <= 3; n++ {
		f.wantNoToken(appToken(n), runner)
	}
	if text := fmt.Sprint(err); strings.Contains(text, "tbapp-token") {
		t.Errorf("the error holds a token: %q", text)
	}
}
