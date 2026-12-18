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
	"io/fs"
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
	pulls   atomic.Value
	asked   atomic.Int32
	jwtIAT  atomic.Int64
	source  *Source
	dir     string
	keyFile string
	// slow is how long a call takes, on the clock of the source.
	slow time.Duration
	// clients is how often the source asked for a client to call the API with.
	clients atomic.Int32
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

// firstToken is the token that the stand-in gives first.
const firstToken = "made-token-1"

func newApp(t *testing.T, write bool) *theApp { return newAppFor(t, write, false) }

// newAppFor is newApp for a Treebind that does, or does not, make pull requests.
func newAppFor(t *testing.T, write, pullRequests bool) *theApp {
	t.Helper()
	a := &theApp{t: t, clock: &fakeClock{now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}, dir: t.TempDir()}
	a.status.Store(http.StatusCreated)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := a.mints.Add(1)
		a.clock.pass(a.slow)
		_, claims := verified(t, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), &appKey(t).PublicKey)
		a.jwtIAT.Store(int64(claims["iat"].(float64)))
		var sent struct {
			Permissions map[string]string `json:"permissions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&sent)
		a.repo.Store(sent.Permissions["contents"])
		a.pulls.Store(sent.Permissions["pull_requests"])
		a.asked.Store(int32(len(sent.Permissions)))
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
		Write: write, PullRequests: pullRequests, File: filepath.Join(a.dir, "token", "installation-token"), UserAgent: testAgent,
		APIBase: server.URL,
		NewHTTP: func() (*http.Client, error) { a.clients.Add(1); return server.Client(), nil },
		Now:     a.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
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

	if a.mints.Load() != 1 || a.token() != firstToken {
		t.Errorf("%d tokens were made and the file holds %q, want one, made-token-1", a.mints.Load(), a.token())
	}
	info, err := os.Stat(filepath.Join(a.dir, "token", "installation-token"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file has the mode %v, %v, want 0600", info.Mode(), err)
	}
	if entries, _ := os.ReadDir(filepath.Join(a.dir, "token")); len(entries) != 1 {
		t.Errorf("the directory has %d files, want only the token", len(entries))
	}
	if a.repo.Load() != permissionWrite {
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
	if renewed, err := a.source.Renew(context.Background()); renewed || err != nil || a.mints.Load() != 1 {
		t.Errorf("Renew a moment after a token = %t, %v with %d tokens, want no renewal and no call", renewed, err, a.mints.Load())
	}
	a.clock.pass(31 * time.Second)
	if renewed, err := a.source.Renew(context.Background()); !renewed || err != nil || a.mints.Load() != 2 || a.token() != "made-token-2" {
		t.Errorf("Renew after a minute = %t, %v with %d tokens and %q, want a second", renewed, err, a.mints.Load(), a.token())
	}
}

func TestAFailureToRenewKeepsTheTokenThatIsHeldWhileItLasts(t *testing.T) {
	a := newApp(t, true)
	if err := a.source.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.status.Store(http.StatusInternalServerError)

	a.clock.pass(55 * time.Minute)
	if err := a.source.Ensure(context.Background()); err != nil || a.token() != firstToken {
		t.Fatalf("with 5 minutes left and a host that fails: %v, file %q, want the held token to be used", err, a.token())
	}
	calls := a.mints.Load()
	a.clock.pass(10 * time.Second)
	_ = a.source.Ensure(context.Background())
	if a.mints.Load() != calls {
		t.Errorf("the host was asked again 10 seconds after it failed")
	}
	a.clock.pass(21 * time.Second)
	_ = a.source.Ensure(context.Background())
	if a.mints.Load() != calls+1 {
		t.Errorf("the host was asked %d more times 31 seconds after it failed, want one", a.mints.Load()-calls)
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
	good := Options{AppID: 1, InstallationID: 2, KeyFile: "/k", URL: githubRepository, File: "/t/token",
		NewHTTP: func() (*http.Client, error) { return http.DefaultClient, nil }}
	for name, change := range map[string]func(*Options){
		"no app":                        func(o *Options) { o.AppID = 0 },
		"no installation":               func(o *Options) { o.InstallationID = -1 },
		"no key file":                   func(o *Options) { o.KeyFile = "" },
		"a key file that is relative":   func(o *Options) { o.KeyFile = "k" },
		"a token file that is relative": func(o *Options) { o.File = "token" },
		"an address that is ssh":        func(o *Options) { o.URL = sshGitHubRepository },
		"an address with no repository": func(o *Options) { o.URL = "https://github.com/acme" },
		"no client for the API":         func(o *Options) { o.NewHTTP = nil },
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

// A token that has less than a minute left is not one to give a command: the host would refuse it before the command ends.
func TestATokenWithLessThanAMinuteLeftIsNotGivenWhenItCannotBeRenewed(t *testing.T) {
	a := newApp(t, true)
	if err := a.source.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.status.Store(http.StatusInternalServerError)
	a.clock.pass(59*time.Minute + 30*time.Second)

	if err := a.source.Ensure(context.Background()); err == nil {
		t.Error("a token with 30 seconds left was given")
	}
}

// The wait after a failure counts from the end of the call, and a call that takes its whole timeout does not use it up.
func TestTheWaitAfterAFailureCountsFromTheEndOfTheCall(t *testing.T) {
	a := newApp(t, true)
	if err := a.source.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.status.Store(http.StatusInternalServerError)
	a.slow = 30 * time.Second
	a.clock.pass(55 * time.Minute)
	if err := a.source.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := a.mints.Load()

	for range 3 {
		_ = a.source.Ensure(context.Background())
	}

	if a.mints.Load() != calls {
		t.Errorf("the host that did not answer was asked %d more times at once, want none", a.mints.Load()-calls)
	}
}

// When the host refuses the token that is held, the reason that the App is refused is what a person is told, and the host is not
// asked again at every command.
func TestARenewalThatGitHubRefusesSaysWhyAndDropsTheTokenThatWasRefused(t *testing.T) {
	a := newApp(t, true)
	if err := a.source.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.status.Store(http.StatusNotFound)
	a.clock.pass(2 * time.Minute)

	renewed, err := a.source.Renew(context.Background())

	var failure *Error
	if !renewed || !errors.As(err, &failure) || !failure.Auth || failure.Status != http.StatusNotFound {
		t.Fatalf("Renew = %t, %v, want a renewal that failed with the 404 of an installation that is gone", renewed, err)
	}
	calls := a.mints.Load()
	for range 3 {
		if again := a.source.Ensure(context.Background()); again == nil || again.Error() != err.Error() {
			t.Fatalf("Ensure after the refusal = %v, want the same reason", again)
		}
		if _, again := a.source.Renew(context.Background()); again == nil {
			t.Fatal("Renew after the refusal said nothing")
		}
	}
	if a.mints.Load() != calls {
		t.Errorf("the host was asked %d more times, want none within 30 seconds", a.mints.Load()-calls)
	}
	// And once the host works, the next command has a token again.
	a.status.Store(http.StatusCreated)
	a.clock.pass(31 * time.Second)
	if err := a.source.Ensure(context.Background()); err != nil || a.token() != "made-token-"+fmt.Sprint(a.mints.Load()) {
		t.Errorf("Ensure when the host works again = %v, file %q", err, a.token())
	}
}

// A directory that cannot hold the file is found before the host is asked for a token that would be thrown away, and it is not
// said to be the sync volume that refuses a write.
func TestATokenThatCannotBeWrittenIsNotAskedFor(t *testing.T) {
	a := newApp(t, true)
	if err := os.Remove(filepath.Join(a.dir, "token")); err != nil {
		t.Fatal(err)
	}

	err := a.source.Ensure(context.Background())

	var failure *Error
	if !errors.As(err, &failure) || failure.Step != "file" || a.mints.Load() != 0 {
		t.Errorf("error = %v, %d calls, want a failure of the file and no call to GitHub", err, a.mints.Load())
	}
	if errors.Is(err, fs.ErrNotExist) || failure.Err != nil {
		t.Errorf("the error wraps %v, which a caller would take for the volume of the sync", failure.Err)
	}
}

// No file is left when a token cannot be put in place.
func TestNoTemporaryFileIsLeftBehind(t *testing.T) {
	a := newApp(t, true)
	a.status.Store(http.StatusInternalServerError)
	_ = a.source.Ensure(context.Background())

	if entries, _ := os.ReadDir(filepath.Join(a.dir, "token")); len(entries) != 0 {
		t.Errorf("the directory holds %d files after a failure", len(entries))
	}
}

// The client is made again for each token, so that a bundle of authorities that was changed is the one that the call trusts, and a
// client that cannot be made is a failure of the call and not of the credentials of the App.
func TestTheClientIsMadeAgainForEachTokenAndItsFailureIsNotARefusalOfTheApp(t *testing.T) {
	a := newApp(t, true)
	if err := a.source.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.clock.pass(55 * time.Minute)
	if err := a.source.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a.clients.Load() != 2 || a.mints.Load() != 2 {
		t.Errorf("%d clients for %d tokens, want one for each", a.clients.Load(), a.mints.Load())
	}

	a.source.o.NewHTTP = func() (*http.Client, error) {
		return nil, errors.New("the file of the authorities holds no certificate")
	}
	a.clock.pass(59*time.Minute + 30*time.Second)
	err := a.source.Ensure(context.Background())

	var failure *Error
	if !errors.As(err, &failure) || failure.Auth || !strings.Contains(err.Error(), "no certificate") {
		t.Errorf("error = %v, want a failure of the call that says why, and not a refusal of the App", err)
	}
}

func TestATreebindThatMakesPullRequestsAsksForThemBesideContentsAndNoOtherTreebindDoes(t *testing.T) {
	pulls := newAppFor(t, true, true)
	if err := pulls.source.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if pulls.repo.Load() != permissionWrite || pulls.pulls.Load() != permissionWrite || pulls.asked.Load() != 2 {
		t.Errorf("asked contents %v and pull_requests %v of %v permissions, want write and write of two", pulls.repo.Load(), pulls.pulls.Load(), pulls.asked.Load())
	}
	for _, write := range []bool{true, false} {
		plain := newApp(t, write)
		if err := plain.source.Ensure(context.Background()); err != nil {
			t.Fatal(err)
		}
		if plain.pulls.Load() != "" || plain.asked.Load() != 1 {
			t.Errorf("write %t: asked pull_requests %q of %v permissions, want only contents", write, plain.pulls.Load(), plain.asked.Load())
		}
	}
}

func TestTokenGivesTheTokenThatIsInTheFileAndTheErrorThatThereIsNone(t *testing.T) {
	a := newApp(t, true)

	for range 2 {
		got, err := a.source.Token(context.Background())
		if err != nil || got != firstToken {
			t.Fatalf("Token = %q, %v, want made-token-1: one token is made and read twice", got, err)
		}
	}
	if a.mints.Load() != 1 {
		t.Errorf("%d tokens were made, want one", a.mints.Load())
	}

	broken := newApp(t, true)
	broken.status.Store(http.StatusUnauthorized)
	got, err := broken.source.Token(context.Background())
	if err == nil || got != "" {
		t.Errorf("Token = %q, %v, want the error of Ensure and no token", got, err)
	}
	if err != nil && strings.Contains(err.Error(), "made-token") {
		t.Errorf("the error holds a token: %v", err)
	}
}

func TestNewRefusesPullRequestsForATreebindThatOnlyReads(t *testing.T) {
	dir := t.TempDir()
	_, err := New(Options{
		AppID: appID, InstallationID: installationID, KeyFile: filepath.Join(dir, "k.pem"), URL: repositoryURL,
		PullRequests: true, File: filepath.Join(dir, "t"), UserAgent: testAgent, APIBase: "https://example.invalid",
		NewHTTP: func() (*http.Client, error) { return http.DefaultClient, nil },
	})
	if err == nil || !strings.Contains(err.Error(), "pull requests need the right to write") {
		t.Errorf("New = %v, want a refusal that says pull requests need the right to write", err)
	}
}
