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
	"crypto/x509"
	"encoding/json"
	"errors"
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
)

// theApp is a stand-in for the API that gives a new token at each call, and a clock that a test moves.
type theApp struct {
	t       *testing.T
	mints   atomic.Int32
	status  atomic.Int32
	clock   *fakeClock
	repo    atomic.Value
	jwtIAT  atomic.Int64
	source  *Source
	dir     string
	keyFile string
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) pass(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newApp(t *testing.T, write bool) *theApp {
	t.Helper()
	a := &theApp{t: t, clock: &fakeClock{now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}, dir: t.TempDir()}
	a.status.Store(http.StatusCreated)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := a.mints.Add(1)
		_, claims := verified(t, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), &appKey(t).PublicKey)
		a.jwtIAT.Store(int64(claims["iat"].(float64)))
		var sent struct {
			Permissions map[string]string `json:"permissions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&sent)
		a.repo.Store(sent.Permissions["contents"])
		w.WriteHeader(int(a.status.Load()))
		if a.status.Load() == http.StatusCreated {
			_, _ = fmt.Fprintf(w, `{"token":"made-token-%d","expires_at":%q}`, n, a.clock.Now().Add(time.Hour).Format(time.RFC3339))
		}
	}))
	t.Cleanup(server.Close)
	a.keyFile = filepath.Join(a.dir, "private-key.pem")
	if err := os.WriteFile(a.keyFile, pemOf("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(appKey(t)), nil), 0o600); err != nil {
		t.Fatal(err)
	}
	source, err := New(Options{
		AppID: appID, InstallationID: installationID, KeyFile: a.keyFile, URL: repositoryURL,
		Write: write, File: filepath.Join(a.dir, "token", "installation-token"), HTTP: server.Client(), UserAgent: testAgent,
		Now: a.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The API is the stand-in's, and not the one that the address of the repository gives.
	source.client.Base = server.URL
	if err := os.MkdirAll(filepath.Join(a.dir, "token"), 0o700); err != nil {
		t.Fatal(err)
	}
	a.source = source
	return a
}

func (a *theApp) token() string {
	a.t.Helper()
	got, err := os.ReadFile(filepath.Join(a.dir, "token", "installation-token"))
	if err != nil {
		a.t.Fatal(err)
	}
	return string(got)
}

func TestEnsureMakesTheTokenOnceAndPutsItInAFileOnlyTheAgentReads(t *testing.T) {
	a := newApp(t, true)

	for range 3 {
		if err := a.source.Ensure(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	if a.mints.Load() != 1 || a.token() != "made-token-1" {
		t.Errorf("%d tokens were made and the file holds %q, want one, made-token-1", a.mints.Load(), a.token())
	}
	info, err := os.Stat(filepath.Join(a.dir, "token", "installation-token"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file has the mode %v, %v, want 0600", info.Mode(), err)
	}
	if entries, _ := os.ReadDir(filepath.Join(a.dir, "token")); len(entries) != 1 {
		t.Errorf("the directory has %d files, want only the token", len(entries))
	}
	if a.repo.Load() != "write" {
		t.Errorf("the token was asked for with contents: %v, want write", a.repo.Load())
	}
	if want := a.clock.Now().Add(-time.Minute).Unix(); a.jwtIAT.Load() != want {
		t.Errorf("the JWT was issued at %d, want %d, by the clock of the source", a.jwtIAT.Load(), want)
	}
}

func TestAPullOnlyTreebindAsksForTheRightToReadAndNoMore(t *testing.T) {
	a := newApp(t, false)
	if err := a.source.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a.repo.Load() != "read" {
		t.Errorf("the token was asked for with contents: %v, want read", a.repo.Load())
	}
}

func TestEnsureMakesAnotherTokenWhenTenMinutesAreLeft(t *testing.T) {
	a := newApp(t, true)
	if err := a.source.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}

	a.clock.pass(49 * time.Minute)
	if err := a.source.Ensure(context.Background()); err != nil || a.mints.Load() != 1 {
		t.Fatalf("with 11 minutes left: %v, %d tokens, want the one that is held", err, a.mints.Load())
	}
	a.clock.pass(2 * time.Minute)
	if err := a.source.Ensure(context.Background()); err != nil || a.mints.Load() != 2 || a.token() != "made-token-2" {
		t.Errorf("with 9 minutes left: %v, %d tokens, file %q, want a second", err, a.mints.Load(), a.token())
	}
}

func TestRenewMakesAnotherTokenButNotAtOnceAfterOne(t *testing.T) {
	a := newApp(t, true)
	if err := a.source.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}

	a.clock.pass(30 * time.Second)
	if err := a.source.Renew(context.Background()); !errors.Is(err, ErrNoRenewal) || a.mints.Load() != 1 {
		t.Errorf("Renew a moment after a token = %v with %d tokens, want ErrNoRenewal and no call", err, a.mints.Load())
	}
	a.clock.pass(31 * time.Second)
	if err := a.source.Renew(context.Background()); err != nil || a.mints.Load() != 2 || a.token() != "made-token-2" {
		t.Errorf("Renew after a minute = %v with %d tokens and %q, want a second", err, a.mints.Load(), a.token())
	}
}

func TestAFailureToRenewKeepsTheTokenThatIsHeldWhileItLasts(t *testing.T) {
	a := newApp(t, true)
	if err := a.source.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.status.Store(http.StatusInternalServerError)

	a.clock.pass(55 * time.Minute)
	if err := a.source.Ensure(context.Background()); err != nil || a.token() != "made-token-1" {
		t.Fatalf("with 5 minutes left and a host that fails: %v, file %q, want the held token to be used", err, a.token())
	}
	calls := a.mints.Load()
	a.clock.pass(10 * time.Second)
	_ = a.source.Ensure(context.Background())
	if a.mints.Load() != calls {
		t.Errorf("the host was asked again 10 seconds after it failed")
	}

	a.clock.pass(6 * time.Minute)
	err := a.source.Ensure(context.Background())
	var failure *Error
	if !errors.As(err, &failure) || failure.Auth || failure.Status != http.StatusInternalServerError {
		t.Errorf("with the token over and a host that fails: %v, want the failure of the host, not an authentication failure", err)
	}
}

func TestAFirstTokenThatGitHubRefusesLeavesNoFile(t *testing.T) {
	a := newApp(t, true)
	a.status.Store(http.StatusUnauthorized)

	err := a.source.Ensure(context.Background())

	var failure *Error
	if !errors.As(err, &failure) || !failure.Auth {
		t.Errorf("error = %v, want an authentication failure", err)
	}
	if _, statErr := os.Stat(filepath.Join(a.dir, "token", "installation-token")); statErr == nil {
		t.Error("a file was made")
	}
}

func TestAKeyThatCannotBeUsedIsAnAuthenticationFailureThatDoesNotShowTheKey(t *testing.T) {
	for name, content := range map[string][]byte{
		"missing":          nil,
		"not a key":        []byte("hello"),
		"a key of nothing": pemOf("RSA PRIVATE KEY", []byte("junk"), nil),
		"too large":        []byte(strings.Repeat("x", 100<<10)),
	} {
		a := newApp(t, true)
		if content == nil {
			_ = os.Remove(a.keyFile)
		} else if err := os.WriteFile(a.keyFile, content, 0o600); err != nil {
			t.Fatal(err)
		}

		err := a.source.Ensure(context.Background())

		var failure *Error
		if !errors.As(err, &failure) || !failure.Auth || failure.Step != "key" || a.mints.Load() != 0 {
			t.Errorf("%s: error = %v, %d calls, want an authentication failure of the key and no call", name, err, a.mints.Load())
		}
		if strings.Contains(err.Error(), "junk") || strings.Contains(err.Error(), strings.Repeat("x", 50)) {
			t.Errorf("%s: the error holds the key: %v", name, err)
		}
	}
}

func TestTwoCommandsAtOnceMakeOneToken(t *testing.T) {
	a := newApp(t, true)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if err := a.source.Ensure(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if a.mints.Load() != 1 {
		t.Errorf("%d tokens were made, want one", a.mints.Load())
	}
}

func TestNewRefusesWhatCannotWork(t *testing.T) {
	good := Options{AppID: 1, InstallationID: 2, KeyFile: "/k", URL: "https://github.com/acme/x.git", File: "/t/token", HTTP: http.DefaultClient}
	for name, change := range map[string]func(*Options){
		"no app":                        func(o *Options) { o.AppID = 0 },
		"no installation":               func(o *Options) { o.InstallationID = -1 },
		"no key file":                   func(o *Options) { o.KeyFile = "" },
		"a key file that is relative":   func(o *Options) { o.KeyFile = "k" },
		"a token file that is relative": func(o *Options) { o.File = "token" },
		"an address that is ssh":        func(o *Options) { o.URL = "ssh://git@github.com/acme/x.git" },
		"an address with no repository": func(o *Options) { o.URL = "https://github.com/acme" },
	} {
		o := good
		change(&o)
		if _, err := New(o); err == nil {
			t.Errorf("%s: New accepted it", name)
		}
	}
	if _, err := New(good); err != nil {
		t.Errorf("New(good) = %v", err)
	}
}
