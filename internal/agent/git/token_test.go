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
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/agent/leak"
)

// TestMain lets the test binary be the credential helper, as the agent's binary is in the sync pod: Git starts the
// Helper of a Token with CredentialCommand and the operation.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == CredentialCommand {
		os.Exit(ServeCredential(os.Args[2:], os.Stdin, os.Stdout, os.Stderr, os.Getenv))
	}
	os.Exit(m.Run())
}

// The hosts of the servers of these tests. Linux routes all of 127/8 to the loopback, so the second is another host
// on the same machine, and the certificate of the test names both.
const (
	hostA = "127.0.0.1"
	hostB = "127.0.0.2"
)

// testCA is a certificate authority of a test, and the certificate of its servers.
type testCA struct {
	bundle string
	cert   tls.Certificate
}

// newTestCA makes a certificate authority and a server certificate for localhost, hostA and hostB, and writes the
// authority to a bundle in dir.
func newTestCA(t *testing.T, dir string) testCA {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "treebind test authority"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "localhost"},
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP(hostA), net.ParseIP(hostB)},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(dir, "ca-"+strings.ReplaceAll(t.Name(), "/", "-")+".pem")
	if err := os.WriteFile(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o644); err != nil {
		t.Fatal(err)
	}
	return testCA{bundle: bundle, cert: tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}
}

// login is what one request carried.
type login struct {
	path, user, password string
	basic                bool
}

// gitServer serves the bare repositories under a directory with git http-backend, over TLS, and asks for a token
// with basic authentication when it has one. It records the credentials of every request.
type gitServer struct {
	*httptest.Server
	host string

	token atomic.Pointer[string]

	// mu holds what a test sets while the server runs, and what the server records: the server answers in the goroutines
	// of its HTTP server, and a test that sets a field after it started would race with them.
	mu sync.Mutex
	// redirect, when it is set, says where a request goes instead, and afterAuth whether it is sent there only once
	// the request has passed the check of the token.
	redirect  func(*http.Request) string
	afterAuth bool
	// forbid, when it is set and returns a text, answers 403 with it once the request has passed the check of the token.
	forbid func(*http.Request) string
	logins []login
}

// newGitServer starts a server on the host, which serves root.
func newGitServer(t *testing.T, host string, ca testCA, root string) *gitServer {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Skipf("cannot listen on %s: %v", host, err)
	}
	execPath, err := exec.Command(gitBinary(t), "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", envGlobalNull, envSystemNull,
			"PATH=" + os.Getenv("PATH")},
	}
	s := &gitServer{host: host}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		user, password, basic := req.BasicAuth()
		s.mu.Lock()
		s.logins = append(s.logins, login{path: req.URL.Path, user: user, password: password, basic: basic})
		redirect, afterAuth, forbid := s.redirect, s.afterAuth, s.forbid
		s.mu.Unlock()
		if redirect != nil && !afterAuth {
			if to := redirect(req); to != "" {
				http.Redirect(w, req, to, http.StatusFound)
				return
			}
		}
		if want := s.token.Load(); want != nil && (!basic || password != *want) {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if forbid != nil {
			if text := forbid(req); text != "" {
				http.Error(w, text, http.StatusForbidden)
				return
			}
		}
		if redirect != nil && afterAuth {
			if to := redirect(req); to != "" {
				http.Redirect(w, req, to, http.StatusFound)
				return
			}
		}
		backend.ServeHTTP(w, req)
	}))
	_ = s.Listener.Close()
	s.Listener = listener
	s.TLS = &tls.Config{Certificates: []tls.Certificate{ca.cert}, MinVersion: tls.VersionTLS12}
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

// want makes the server ask for the token, or for nothing when it is empty.
func (s *gitServer) want(token string) {
	if token == "" {
		s.token.Store(nil)
		return
	}
	s.token.Store(&token)
}

// redirectWith makes the server send a request where redirect says instead, before the check of the token, or with
// afterAuth once the request has passed it.
func (s *gitServer) redirectWith(redirect func(*http.Request) string, afterAuth bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.redirect, s.afterAuth = redirect, afterAuth
}

// forbidWith makes the server answer 403 with the text that forbid returns, once the request has passed the check of
// the token.
func (s *gitServer) forbidWith(forbid func(*http.Request) string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forbid = forbid
}

// origin is https://host:port of the server.
func (s *gitServer) origin() string {
	return "https://" + s.Listener.Addr().String()
}

// seen returns the credentials of the requests so far.
func (s *gitServer) seen() []login {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]login(nil), s.logins...)
}

// gotToken reports whether a request carried the token, whatever the user name.
func (s *gitServer) gotToken(token string) bool {
	for _, l := range s.seen() {
		if strings.Contains(l.password, token) || strings.Contains(l.user, token) {
			return true
		}
	}
	return false
}

// tokenFixture is a repository that the Runner fetches over https with a token, a server for it, and the token file as
// the kubelet lays out a Secret that is mounted as a directory: the file is a link through ..data to a directory of
// the current version, and an update swaps ..data.
type tokenFixture struct {
	t      *testing.T
	repo   *repo
	ca     testCA
	served string
	server *gitServer
	secret string
	file   string
	helper string
	output []string
	round  int
}

// newTokenFixture serves a copy of the repository's history at /r.git on hostA, behind tokenRight.
func newTokenFixture(t *testing.T) *tokenFixture {
	token := tokenRight
	t.Helper()
	helper, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if !safePath.MatchString(helper) {
		t.Skipf("the test binary is at %q, which a Runner does not take as a Helper", helper)
	}
	f := &tokenFixture{t: t, repo: newRepo(t, outsideWork), served: tempDir(t), secret: tempDir(t), helper: helper}
	f.ca = newTestCA(t, f.served)
	bare := filepath.Join(f.served, "r.git")
	for _, args := range [][]string{{"init", "-q", "--bare", bare}, {"--git-dir", bare, configFile, "http.receivepack", "true"}} {
		if out, err := exec.Command(f.repo.git, args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	f.repo.plain(cmdPush, "-q", bare, "HEAD:refs/heads/main")
	f.server = newGitServer(t, hostA, f.ca, f.served)
	f.server.want(token)
	f.file = filepath.Join(f.secret, "token")
	f.rotate(token)
	return f
}

// rotate puts a new version of the Secret in place, as the kubelet does: a new directory, and an atomic rename of
// ..data to point at it.
func (f *tokenFixture) rotate(token string) {
	f.t.Helper()
	f.round++
	version := fmt.Sprintf("..version_%d", f.round)
	if err := os.Mkdir(filepath.Join(f.secret, version), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.secret, version, "token"), []byte(token+"\n"), 0o444); err != nil {
		f.t.Fatal(err)
	}
	staged := filepath.Join(f.secret, "..data_tmp")
	if err := os.Symlink(version, staged); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(staged, filepath.Join(f.secret, "..data")); err != nil {
		f.t.Fatal(err)
	}
	if _, err := os.Lstat(f.file); errors.Is(err, fs.ErrNotExist) {
		if err := os.Symlink(filepath.Join("..data", "token"), f.file); err != nil {
			f.t.Fatal(err)
		}
	}
}

// url is the address of the repository on the server.
func (f *tokenFixture) url() string { return f.server.origin() + "/r.git" }

// runner is a Runner with the token of the fixture for its URL, which trusts the authority of the test.
func (f *tokenFixture) runner(change ...func(*Options)) *Runner {
	f.t.Helper()
	return f.repo.runner(append([]func(*Options){func(o *Options) {
		o.CABundle = f.ca.bundle
		o.Token = Token{File: f.file, URL: f.url(), Helper: f.helper}
	}}, change...)...)
}

// run runs a command and keeps everything that it gave back, for wantNoToken.
func (f *tokenFixture) run(runner *Runner, args ...string) error {
	f.t.Helper()
	result, err := runner.Run(context.Background(), args...)
	f.output = append(f.output, string(result.Stdout), result.Stderr)
	if err != nil {
		f.output = append(f.output, err.Error(), fmt.Sprintf("%+v", err))
	}
	return err
}

// wantNoToken fails the test if the token is in anything that a command gave back, in the arguments or the
// environment of the Runner, or in a file under the root of the repository: the Git directory, the work tree, and
// the home and scripts of the test.
func (f *tokenFixture) wantNoToken(token string, runners ...*Runner) {
	f.t.Helper()
	for _, text := range f.output {
		if strings.Contains(text, token) {
			f.t.Errorf("what Git gave back holds the token: %q", text)
		}
	}
	for _, runner := range runners {
		for _, value := range append(append([]string(nil), runner.settings...), runner.env...) {
			if strings.Contains(value, token) {
				f.t.Errorf("an argument or a variable of every command holds the token: %q", value)
			}
		}
	}
	err := filepath.WalkDir(f.repo.root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte(token)) {
			f.t.Errorf("%s holds the token", path)
		}
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

// The tokens of the tests. Each is long enough not to be in anything by chance.
const (
	testHelper    = "/bin/agent"
	testTokenFile = "/t/token"
	testTokenURL  = "https://git.example.com/r.git"

	tokenRight   = "tbtoken-right-5c1f0a9e7d"
	tokenWrong   = "tbtoken-wrong-8e2b6d4c1a"
	tokenRotated = "tbtoken-rotated-3a7f9c2e5b"
)

func TestATokenFetchesAndPushesOverHTTPSAndIsInNothingThatGitWrites(t *testing.T) {
	f := newTokenFixture(t)
	runner := f.runner()

	if err := f.run(runner, cmdLsRemote, "--", f.url()); err != nil {
		t.Fatal(err)
	}
	if err := f.run(runner, cmdFetch, "--quiet", "--no-tags", "--no-write-fetch-head", "--", f.url(),
		"+refs/heads/main:refs/remotes/origin/main"); err != nil {
		t.Fatal(err)
	}
	f.repo.write("b.txt", "b\n")
	f.repo.plain(cmdAdd, "b.txt")
	f.repo.plain(cmdCommit, "-q", "-m", "second")
	if err := f.run(runner, cmdPush, "--porcelain", "--no-verify", "--", f.url(), "HEAD:refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(f.repo.plain("--git-dir", filepath.Join(f.served, "r.git"), cmdRevParse, "main")),
		strings.TrimSpace(f.repo.plain(cmdRevParse, refHead)); got != want {
		t.Errorf("the repository is at %s after the push, want %s", got, want)
	}

	users := map[string]bool{}
	for _, l := range f.server.seen() {
		if l.basic {
			users[l.user] = true
			if l.password != tokenRight {
				t.Errorf("a request carried the password %q, want the token", l.password)
			}
		}
	}
	if len(users) != 1 || !users[TokenUsername] {
		t.Errorf("the requests carried the users %v, want %s only", users, TokenUsername)
	}
	f.wantNoToken(tokenRight, runner)
}

func TestATokenIsGivenWithTheUserNameThatItNeeds(t *testing.T) {
	const user = "gitlab+deploy-token-7"
	f := newTokenFixture(t)
	runner := f.runner(func(o *Options) { o.Token.Username = user })

	if err := f.run(runner, cmdLsRemote, "--", f.url()); err != nil {
		t.Fatal(err)
	}

	asked := 0
	for _, l := range f.server.seen() {
		if !l.basic {
			continue
		}
		asked++
		if l.user != user || l.password != tokenRight {
			t.Errorf("a request carried the user %q with the token right: %t, want %q and the token", l.user, l.password == tokenRight, user)
		}
	}
	if asked == 0 {
		t.Error("no request carried a credential")
	}
}

func TestTheRunnerDoesNotReadTheTokenFile(t *testing.T) {
	// A Runner is made, and its commands are built, without the file: only the helper that Git starts opens it.
	runner, err := New(Options{GitDir: stateGitDir, WorkTree: fakeWorkDir, Git: gitPath,
		Token: Token{File: "/nonexistent/token", URL: testTokenURL, Helper: testHelper}})
	if err != nil {
		t.Fatal(err)
	}
	cmd := runner.command(context.Background(), []string{cmdLsRemote})
	helpers := 0
	for i, arg := range cmd.Args {
		if i > 0 && cmd.Args[i-1] == "-c" && strings.HasPrefix(arg, "credential.helper=") {
			helpers++
			if helpers == 2 && arg != "credential.helper="+testHelper+" "+CredentialCommand {
				t.Errorf("the helper is %q", arg)
			}
		}
	}
	if helpers != 2 {
		t.Errorf("credential.helper is set %d times, want the empty one that drops every helper of a config and then the agent", helpers)
	}
	for _, want := range []string{envTokenFile + "=/nonexistent/token", envTokenOrigin + "=https://git.example.com"} {
		found := false
		for _, value := range cmd.Env {
			found = found || value == want
		}
		if !found {
			t.Errorf("the environment has no %s", want)
		}
	}
}

func TestAWrongTokenIsAnAuthenticationFailureThatDoesNotShowTheToken(t *testing.T) {
	f := newTokenFixture(t)
	f.rotate(tokenWrong)
	runner := f.runner()

	err := f.run(runner, cmdLsRemote, "--", f.url())
	wantGitFailure(t, err, "Authentication failed")
	if !AuthenticationFailed(err) {
		t.Errorf("AuthenticationFailed is false for %v", err)
	}
	if !f.server.gotToken(tokenWrong) {
		t.Fatal("the server never got the wrong token, so the test proves nothing about what Git prints of it")
	}
	f.wantNoToken(tokenWrong, runner)
}

func TestARotatedTokenIsUsedByTheNextCommandWithoutANewRunner(t *testing.T) {
	f := newTokenFixture(t)
	runner := f.runner()
	if err := f.run(runner, cmdLsRemote, "--", f.url()); err != nil {
		t.Fatal(err)
	}

	// The host revokes the token: the same Runner fails, as an authentication failure.
	f.server.want(tokenRotated)
	err := f.run(runner, cmdLsRemote, "--", f.url())
	if !AuthenticationFailed(err) {
		t.Fatalf("after the token was revoked, got %v, want an authentication failure", err)
	}

	// The Secret gets the new token: the same Runner passes, and clears the failure.
	f.rotate(tokenRotated)
	if err := f.run(runner, cmdLsRemote, "--", f.url()); err != nil {
		t.Fatalf("the rotated token was not used: %v", err)
	}
	f.wantNoToken(tokenRight, runner)
	f.wantNoToken(tokenRotated, runner)
}

func TestTheTokenIsOnlyGivenToTheHostOfTheRepository(t *testing.T) {
	cases := []struct {
		name string
		// otherHost is where the redirect goes, and public says whether the repository there needs no token.
		otherHost string
		afterAuth bool
		public    bool
	}{
		{"a redirect to another host before the token was asked for", hostB, false, false},
		{"a redirect to another host after the token was taken", hostB, true, false},
		{"a redirect to another host that serves the repository without a token", hostB, true, true},
		{"a redirect to another port of the same host", hostA, true, false},
		{"a redirect to another port of the same host that serves the repository without a token", hostA, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newTokenFixture(t)
			other := newGitServer(t, c.otherHost, f.ca, f.served)
			if !c.public {
				other.want(tokenRight)
			}
			f.server.redirectWith(func(req *http.Request) string { return other.origin() + req.URL.RequestURI() }, c.afterAuth)
			runner := f.runner()

			err := f.run(runner, cmdLsRemote, "--", f.url())
			if len(other.seen()) == 0 {
				t.Fatal("Git did not follow the redirect, so the test proves nothing")
			}
			if other.gotToken(tokenRight) {
				t.Errorf("the host that the redirect led to got the token")
			}
			for _, l := range other.seen() {
				if l.basic {
					t.Errorf("the host that the redirect led to got a login: %q", l.user)
				}
			}
			if !c.public {
				if !AuthenticationFailed(err) {
					t.Errorf("got %v, want an authentication failure for the other host", err)
				}
				// Before the token was taken, Git asks the helper for the other host, which says whom the token is for.
				// After, Git has the token of the first host and does not ask again: it says that host failed.
				if err != nil && !c.afterAuth && !strings.Contains(err.Error(), "is only for "+f.server.origin()) {
					t.Errorf("the error does not say whom the token is for: %v", err)
				}
			}
			f.wantNoToken(tokenRight, runner)
		})
	}
}

func TestARedirectOnTheSameHostKeepsTheToken(t *testing.T) {
	// A host that moved a repository, as GitHub and GitLab do for one that was renamed, redirects on the same origin.
	f := newTokenFixture(t)
	f.server.redirectWith(func(req *http.Request) string {
		if rest, ok := strings.CutPrefix(req.URL.Path, "/old.git"); ok {
			return "/r.git" + rest + "?" + req.URL.RawQuery
		}
		return ""
	}, false)
	runner := f.runner()
	if err := f.run(runner, cmdLsRemote, "--", f.server.origin()+"/old.git"); err != nil {
		t.Fatalf("a redirect on the same origin failed: %v", err)
	}
	redirected := false
	for _, l := range f.server.seen() {
		redirected = redirected || (strings.HasPrefix(l.path, "/r.git/") && l.password == tokenRight)
	}
	if !redirected {
		t.Error("the token was not used at the address that the redirect led to")
	}
	f.wantNoToken(tokenRight, runner)
}

func TestACertificateThatIsNotTrustedGetsNoRequest(t *testing.T) {
	f := newTokenFixture(t)
	// The variable of Git that turns the check off, in the agent's own environment, does not reach Git.
	t.Setenv("GIT_SSL_NO_VERIFY", "1")
	f.repo.config("http.sslVerify", "false")
	other := newTestCA(t, f.served)
	runner := f.runner(func(o *Options) { o.CABundle = other.bundle })

	err := f.run(runner, cmdLsRemote, "--", f.url())
	wantGitFailure(t, err, "")
	if AuthenticationFailed(err) {
		t.Errorf("a certificate that is not trusted is an authentication failure: %v", err)
	}
	if !CertificateNotTrusted(err) || CertificateFileUnusable(err) {
		t.Errorf("CertificateNotTrusted(%v) = %v, CertificateFileUnusable = %v, want true and false",
			err, CertificateNotTrusted(err), CertificateFileUnusable(err))
	}
	// The connection was made: there is nothing for a probe of the host to find.
	if got := AnswerOf(err); got != HostAnswered {
		t.Errorf("AnswerOf = %v, want HostAnswered", got)
	}
	if n := len(f.server.seen()); n != 0 {
		t.Errorf("the server got %d requests through a certificate that is not trusted", n)
	}
}

func TestAFileOfAuthoritiesThatIsNotThereIsToldFromACertificateThatIsNotTrusted(t *testing.T) {
	f := newTokenFixture(t)
	missing := filepath.Join(t.TempDir(), "ca.pem")
	runner := f.runner(func(o *Options) { o.CABundle = missing })

	err := f.run(runner, cmdLsRemote, "--", f.url())

	wantGitFailure(t, err, "")
	if !CertificateNotTrusted(err) || !CertificateFileUnusable(err) {
		t.Errorf("CertificateNotTrusted = %v, CertificateFileUnusable = %v for a file that is not there: %v",
			CertificateNotTrusted(err), CertificateFileUnusable(err), err)
	}
	if n := len(f.server.seen()); n != 0 {
		t.Errorf("the server got %d requests without authorities to check its certificate with", n)
	}
}

func TestWhatTheRepositoryConfigNamesNeverSeesTheToken(t *testing.T) {
	f := newTokenFixture(t)
	// Helpers and an askpass that write what they are given, and a hook of a push. The Git directory is not looked
	// at, to show the settings of the Runner; with VerifyGitDir, which the agent sets, Git would not even start.
	got := f.repo.marker("given")
	helper := f.repo.script("helper", fmt.Sprintf(`while read -r line; do echo "$line" >> '%s'; done
echo "username=planted" >> '%s'`, got, got))
	askpass := f.repo.script("askpass", fmt.Sprintf(`echo "$*" >> '%s'`, got))
	f.repo.config("credential.helper", helper)
	f.repo.config("credential."+f.server.origin()+".helper", helper)
	f.repo.config("core.askPass", askpass)
	f.repo.config("credential.useHttpPath", "true")
	hook := f.repo.hook("pre-push")
	runner := f.runner()

	if err := f.run(runner, cmdLsRemote, "--", f.url()); err != nil {
		t.Fatal(err)
	}
	f.repo.write("c.txt", "c\n")
	f.repo.plain(cmdAdd, "c.txt")
	f.repo.plain(cmdCommit, "-q", "-m", "third")
	if err := f.run(runner, cmdPush, "--porcelain", "--", f.url(), "HEAD:refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	wantNotRan(t, got, "a helper or an askpass of the repository config")
	wantNotRan(t, hook, "the pre-push hook")
	f.wantNoToken(tokenRight, runner)

	verified := f.runner(func(o *Options) { o.VerifyGitDir = true })
	err := f.run(verified, cmdLsRemote, "--", f.url())
	if !errors.Is(err, ErrGitDirUntrusted) {
		t.Errorf("with VerifyGitDir the config of planted helpers gave %v, want ErrGitDirUntrusted", err)
	}
}

func TestARepositoryThatAsksForACredentialWithoutATokenIsAnAuthenticationFailure(t *testing.T) {
	f := newTokenFixture(t)
	runner := f.repo.runner(func(o *Options) { o.CABundle = f.ca.bundle })

	err := f.run(runner, cmdLsRemote, "--", f.url())
	wantGitFailure(t, err, msgNoPrompt)
	if !AuthenticationFailed(err) {
		t.Errorf("AuthenticationFailed is false for %v", err)
	}
}

func TestARepositoryThatIsNotThereIsNoAuthenticationFailure(t *testing.T) {
	f := newTokenFixture(t)
	runner := f.runner()
	err := f.run(runner, cmdLsRemote, "--", f.server.origin()+"/missing.git")
	wantGitFailure(t, err, "")
	if AuthenticationFailed(err) {
		t.Errorf("a repository that is not there is an authentication failure: %v", err)
	}
	if err := f.run(runner, cmdLsRemote, "--", "https://"+hostA+":1/r.git"); err == nil || AuthenticationFailed(err) {
		t.Errorf("a host that cannot be reached gave %v, want a failure that is not of authentication", err)
	}
}

func TestAKeyThatTheHostRefusesIsAnAuthenticationFailureAndARotatedKeyIsUsedAtOnce(t *testing.T) {
	r := newRepo(t, outsideWork)
	url, _ := r.remote()
	key := filepath.Join(r.root, "key")
	execPath, err := exec.Command(r.git, "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	// An ssh that lets in only the key file that holds "accepted", and says what OpenSSH says otherwise. It reads
	// the file that -i names at every connection, as ssh does.
	program := filepath.Join(r.root, "fake", sshName)
	r.scriptAt(program, fmt.Sprintf(`key=
cmd=
prev=
for a in "$@"; do
  if [ "$prev" = "-i" ]; then key=$a; fi
  prev=$a
  cmd=$a
done
read -r content < "$key"
if [ "$content" != accepted ]; then
  echo "git@localhost: Permission denied (publickey)." >&2
  exit 255
fi
PATH='%s':"$PATH"
exec sh -c "$cmd"`, strings.TrimSpace(string(execPath))))
	if err := os.WriteFile(key, []byte("refused\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := r.runner(func(o *Options) { o.SSH = SSH{Program: program, IdentityFile: key} })

	_, err = r.run(runner, cmdLsRemote, "--", url)
	wantGitFailure(t, err, "Permission denied (publickey)")
	if !AuthenticationFailed(err) {
		t.Errorf("AuthenticationFailed is false for %v", err)
	}

	if err := os.WriteFile(key, []byte("accepted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.run(runner, cmdLsRemote, "--", url); err != nil {
		t.Errorf("the rotated key was not used: %v", err)
	}
}

func TestTheWordsOfAnAuthenticationFailure(t *testing.T) {
	const (
		status403 = "fatal: unable to access 'https://h/r.git/': The requested URL returned error: 403\n"
		readOnly  = "ERROR: The key you are authenticating with has been marked as read only.\r\n" +
			"fatal: Could not read from remote repository.\n"
	)
	// Each case is the subcommand that failed, and what it wrote.
	cases := []struct {
		sub, stderr string
		want        bool
	}{
		{cmdFetch, "fatal: Authentication failed for 'https://github.com/o/r.git/'\n", true},
		{cmdLsRemote, "fatal: could not read Username for 'https://github.com': terminal prompts disabled\n", true},
		{cmdFetch, "fatal: could not read Password for 'https://x-access-token@h': terminal prompts disabled\n", true},
		{cmdFetch, "error: RPC failed; HTTP 401 curl 22 The requested URL returned error: 401\n", true},
		{cmdLsRemote, "git@github.com: Permission denied (publickey).\r\nfatal: Could not read from remote repository.\n", true},
		{cmdFetch, "Received disconnect from 1.2.3.4 port 22:2: Too many authentication failures\n", true},
		// A 403 of a push is a credential without the access to write. A 403 of a fetch can as well be a rate limit, an
		// abuse block, an allow list of addresses or a firewall, which a new token does not put right.
		{cmdPush, status403, true},
		{cmdFetch, status403, false},
		{cmdLsRemote, status403, false},
		// GitHub's words for a deploy key without write access, which ssh passes on without "remote:".
		{cmdPush, readOnly, true},
		{cmdFetch, readOnly, false},
		{cmdPush, "remote: ERROR: The key you are authenticating with has been marked as read only.\n", false},
		{cmdFetch, "remote: fatal: Authentication failed for 'https://elsewhere/'\nfatal: the remote end hung up\n", false},
		{cmdLsRemote, "Host key verification failed.\r\nfatal: Could not read from remote repository.\n", false},
		{cmdFetch, "fatal: unable to access 'https://h/r.git/': Could not resolve host: h\n", false},
		{cmdFetch, "remote: Repository not found.\nfatal: repository 'https://github.com/o/r.git/' not found\n", false},
		{cmdCheckout, "error: unable to create file a.txt: Permission denied\n", false},
		{cmdPush, "fatal: unable to access 'https://h/r.git/': The requested URL returned error: 500\n", false},
		{cmdFetch, "ssh: connect to host h port 22: Connection refused\r\nfatal: Could not read from remote repository.", false},
	}
	for _, c := range cases {
		if got := authenticationFailed(c.sub, c.stderr); got != c.want {
			t.Errorf("authenticationFailed(%s, %q) = %v, want %v", c.sub, c.stderr, got, c.want)
		}
	}
	if AuthenticationFailed(errors.New("fatal: Authentication failed for 'x'")) {
		t.Error("an error that is not a Git command's is an authentication failure")
	}
}

// What a host, or a proxy before it, says is in the log, the status and the events, and some say back what they were sent.
func TestACredentialThatTheHostSaysBackIsLeftOutOfWhatGitGivesBack(t *testing.T) {
	basic := base64.StdEncoding.EncodeToString([]byte(TokenUsername + ":" + tokenRight))
	for name, said := range map[string]string{
		"the token": "no access with " + tokenRight, "the header": "you sent Authorization: Basic " + basic, "half of the token": "a bad token " + tokenRight[:12],
	} {
		t.Run(name, func(t *testing.T) {
			f := newTokenFixture(t)
			runner := f.runner()
			f.server.forbidWith(func(*http.Request) string { return "this is about dashboards\n" + said })

			err := f.run(runner, cmdLsRemote, "--", f.url())

			wantGitFailure(t, err, "403")
			text := err.Error()
			if strings.Contains(text, said[len(said)-10:]) || !strings.Contains(text, leak.LeftOut) || !strings.Contains(text, "about dashboards") {
				t.Errorf("error = %q, want what the host said without the line that has the credential", text)
			}
			f.wantNoToken(tokenRight, runner)
			f.wantNoToken(basic, runner)
		})
	}
}

func TestARefThatIsRefusedWithTheTokenKeepsItsStatus(t *testing.T) {
	dir := tempDir(t)
	file := filepath.Join(dir, "token")
	if err := os.WriteFile(file, []byte(tokenRight+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	line := "!\tHEAD:refs/heads/main\t[remote rejected] ("
	runner := fakeGit(t, dir, "printf '"+strings.ReplaceAll(line, "\t", `\t`)+"no "+tokenRight+`)\n'; printf 'fatal: remote error: `+tokenRight+`\n' >&2; exit 1`,
		func(o *Options) { o.Token = Token{File: file, URL: testTokenURL, Helper: testHelper} })

	got, err := runner.Run(context.Background(), cmdPush, "--porcelain", "--", testTokenURL, "HEAD:refs/heads/main")

	if want := "!\tHEAD:refs/heads/main\t[remote rejected] " + leak.LeftOut + "\n"; err == nil || string(got.Stdout) != want {
		t.Errorf("Git gave back %q, %v, want %q", got.Stdout, err, want)
	}
	if want := "fatal: remote error: " + leak.LeftOut; strings.TrimSpace(got.Stderr) != want {
		t.Errorf("Git said %q, want %q", got.Stderr, want)
	}
}

// The tokens of a host can begin with its name, so that the address has characters in a row with them.
func TestWhatGitSaysOfTheAddressIsKeptWhenTheTokenBeginsAsTheHost(t *testing.T) {
	dir := tempDir(t)
	file := filepath.Join(dir, "token")
	if err := os.WriteFile(file, []byte(tokenRight+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const url = "https://tbtoken-registry.example.com:8443/r.git"
	for _, said := range []string{
		"fatal: Authentication failed for '" + url + "/'",
		"fatal: unable to access '" + url + "/': Could not resolve host: tbtoken-registry.example.com",
	} {
		runner := fakeGit(t, dir, `echo "`+said+`" >&2; exit 128`, func(o *Options) { o.Token = Token{File: file, URL: url, Helper: testHelper} })

		got, err := runner.Run(context.Background(), cmdLsRemote, "--", url)

		if err == nil || strings.TrimSpace(got.Stderr) != said {
			t.Errorf("Git said %q, %v, want %q", got.Stderr, err, said)
		}
	}
}

func TestA403IsAnAuthenticationFailureOnlyForAPush(t *testing.T) {
	f := newTokenFixture(t)
	runner := f.runner()
	// The host takes the token and forbids the rest: every request of a fetch, and the push only.
	forbidden := func(push bool) func(*http.Request) string {
		return func(req *http.Request) string {
			if !push || req.URL.Query().Get("service") == "git-receive-pack" || strings.HasSuffix(req.URL.Path, "/git-receive-pack") {
				return "forbidden"
			}
			return ""
		}
	}
	f.server.forbidWith(forbidden(false))
	err := f.run(runner, cmdLsRemote, "--", f.url())
	wantGitFailure(t, err, "403")
	if AuthenticationFailed(err) {
		t.Errorf("a 403 of a fetch, which a rate limit or an allow list also gives, is an authentication failure: %v", err)
	}

	f.server.forbidWith(forbidden(true))
	f.repo.write("d.txt", "d\n")
	f.repo.plain(cmdAdd, "d.txt")
	f.repo.plain(cmdCommit, "-q", "-m", "fourth")
	err = f.run(runner, cmdPush, "--porcelain", "--", f.url(), "HEAD:refs/heads/main")
	wantGitFailure(t, err, "403")
	if !AuthenticationFailed(err) {
		t.Errorf("a 403 of a push, a token without the access to write, is not an authentication failure: %v", err)
	}
	f.wantNoToken(tokenRight, runner)
}

func TestADeployKeyThatIsReadOnlyIsAnAuthenticationFailureOfThePush(t *testing.T) {
	r := newRepo(t, outsideWork)
	url, _ := r.remote()
	execPath, err := exec.Command(r.git, "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	// An ssh that serves a fetch and refuses a push as GitHub does for a deploy key without write access: on the
	// standard error of ssh, not through Git's sideband, so that Git does not start the line with "remote:".
	program := filepath.Join(r.root, "fake", sshName)
	r.scriptAt(program, fmt.Sprintf(`cmd=
for a in "$@"; do cmd=$a; done
case "$cmd" in
git-receive-pack*)
  echo "ERROR: The key you are authenticating with has been marked as read only." >&2
  exit 1;;
esac
PATH='%s':"$PATH"
exec sh -c "$cmd"`, strings.TrimSpace(string(execPath))))
	runner := r.runner(func(o *Options) { o.SSH = SSH{Program: program} })

	if _, err := r.run(runner, cmdLsRemote, "--", url); err != nil {
		t.Fatal(err)
	}
	r.write("e.txt", "e\n")
	r.plain(cmdAdd, "e.txt")
	r.plain(cmdCommit, "-q", "-m", "fifth")
	_, err = r.run(runner, cmdPush, "--porcelain", "--", url, "HEAD:refs/heads/main")
	wantGitFailure(t, err, "marked as read only")
	if !AuthenticationFailed(err) {
		t.Errorf("a read-only deploy key is not an authentication failure of the push: %v", err)
	}
}

// credential asks the helper as Git does, and returns what it wrote to its output and to its error.
func credential(t *testing.T, env map[string]string, operation, question string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = ServeCredential([]string{operation}, strings.NewReader(question), &out, &errOut,
		func(name string) string { return env[name] })
	return out.String(), errOut.String(), code
}

func TestTheHelperAnswersOnlyForTheOriginOfTheRepository(t *testing.T) {
	dir := tempDir(t)
	file := filepath.Join(dir, "token")
	if err := os.WriteFile(file, []byte("  "+tokenRight+"\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	origin, err := tokenOrigin("https://Git.Example.com/group/r.git")
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{envTokenFile: file, envTokenOrigin: origin}
	answer := "username=" + TokenUsername + "\npassword=" + tokenRight + "\n"

	for question, want := range map[string]string{
		"protocol=https\nhost=git.example.com\n\n":                                      answer,
		"protocol=https\nhost=GIT.example.COM:443\npath=group/r.git\n":                  answer,
		"capability[]=authtype\nprotocol=https\nhost=git.example.com\nusername=other\n": answer,
		"protocol=https\nhost=git.example.com:8443\n":                                   "",
		"protocol=http\nhost=git.example.com\n":                                         "",
		"protocol=https\nhost=git.example.com.evil.test\n":                              "",
		"protocol=https\nhost=evil.test\n":                                              "",
		"protocol=https\nhost=user@git.example.com\n":                                   "",
		"protocol=https\nhost=git.example.com/x\n":                                      "",
		"protocol=https\n":       "",
		"host=git.example.com\n": "",
	} {
		stdout, stderr, code := credential(t, env, "get", question)
		if stdout != want || code != 0 {
			t.Errorf("for %q the helper wrote %q with %d, want %q", question, stdout, code, want)
		}
		if strings.Contains(stderr, tokenRight) {
			t.Errorf("for %q the helper wrote the token to its error", question)
		}
		if want == "" && !strings.Contains(stderr, "only for https://git.example.com") {
			t.Errorf("for %q the helper says %q, want whom the token is for", question, stderr)
		}
	}
	for _, operation := range []string{"store", "erase"} {
		if stdout, _, code := credential(t, env, operation, "protocol=https\nhost=git.example.com\nusername=u\npassword=p\n"); stdout != "" || code != 0 {
			t.Errorf("%s wrote %q with %d, want nothing", operation, stdout, code)
		}
	}
	if _, _, code := credential(t, env, "get extra", ""); code != 0 {
		t.Logf("an operation of two words exits %d", code)
	}
}

func TestTheHelperRefusesATokenFileItCannotUseWithoutShowingIt(t *testing.T) {
	dir := tempDir(t)
	question := "protocol=https\nhost=h.example\n"
	for name, content := range map[string]string{
		"empty":               "\n",
		"a space inside":      "tb part1 part2",
		"a newline inside":    "tbpart1\npassword=tbpart2",
		"a control character": "tbpart1\x01tbpart2",
		"larger than a token": strings.Repeat("t", maxTokenBytes+1),
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
			if err := os.WriteFile(file, []byte(content), 0o444); err != nil {
				t.Fatal(err)
			}
			stdout, stderr, _ := credential(t, map[string]string{envTokenFile: file, envTokenOrigin: "https://h.example"}, "get", question)
			if stdout != "" {
				t.Errorf("the helper answered %q", stdout)
			}
			if !strings.Contains(stderr, "the token file "+file) {
				t.Errorf("the helper says %q, want the file named", stderr)
			}
			for _, part := range []string{"part1", "part2", "ttttt"} {
				if strings.Contains(stderr, part) {
					t.Errorf("the helper says %q, which shows the content of the file", stderr)
				}
			}
		})
	}
	stdout, stderr, _ := credential(t, map[string]string{envTokenFile: filepath.Join(dir, "missing"), envTokenOrigin: "https://h.example"}, "get", question)
	if stdout != "" || !strings.Contains(stderr, "cannot be opened: no such file or directory") {
		t.Errorf("a missing file gave %q and %q", stdout, stderr)
	}
	if stdout, stderr, _ := credential(t, map[string]string{}, "get", question); stdout != "" || stderr == "" {
		t.Errorf("a helper without a token gave %q and %q", stdout, stderr)
	}
}

func TestATokenNeedsAnHTTPSAddressAndPathsThatTheRunnerTakes(t *testing.T) {
	base := Options{GitDir: stateGitDir, WorkTree: fakeWorkDir, Git: gitPath}
	for name, token := range map[string]Token{
		"an ssh address":        {File: testTokenFile, URL: "ssh://git.example.com/r.git", Helper: testHelper},
		"an http address":       {File: testTokenFile, URL: "http://git.example.com/r.git", Helper: testHelper},
		"a user in the address": {File: testTokenFile, URL: "https://u@git.example.com/r.git", Helper: testHelper},
		"no host":               {File: testTokenFile, URL: "https:///r.git", Helper: testHelper},
		"no file":               {URL: testTokenURL, Helper: testHelper},
		"no helper":             {File: testTokenFile, URL: testTokenURL},
		"a helper for a shell":  {File: testTokenFile, URL: testTokenURL, Helper: testHelper + ";id"},
		"a relative file":       {File: "token", URL: testTokenURL, Helper: testHelper},
		"a user of two lines":   {File: testTokenFile, URL: testTokenURL, Helper: testHelper, Username: "a\npassword=b"},
	} {
		o := base
		o.Token = token
		if _, err := New(o); err == nil {
			t.Errorf("%s: New accepted %+v", name, token)
		}
	}
	for raw, want := range map[string]string{
		testTokenURL:                        "https://git.example.com",
		"https://Git.Example.COM:443/r.git": "https://git.example.com",
		"https://git.example.com:8443/r":    "https://git.example.com:8443",
		"https://[::1]:8443/r.git":          "https://[::1]:8443",
		"https://[::1]/r.git":               "https://[::1]",
	} {
		if got, err := tokenOrigin(raw); err != nil || got != want {
			t.Errorf("tokenOrigin(%q) = %q, %v, want %q", raw, got, err, want)
		}
	}
}
