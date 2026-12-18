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
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	flagQuiet   = "--quiet"
	branchRef   = "refs/heads/main"
	tokenHost   = "https://example.test/acme/x.git"
	authRefusal = "echo \"fatal: Authentication failed for 'https://example.test/acme/x.git/'\" >&2; exit 128"
	keyFailure  = "the private key of the App is no key that can be used"
)

// source is a TokenSource that a test scripts: what Ensure and Renew do, and when they were asked.
type source struct {
	mu     sync.Mutex
	ensure func() error
	renew  func() (bool, error)
	log    []string
}

func (s *source) Ensure(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, "ensure")
	if s.ensure != nil {
		return s.ensure()
	}
	return nil
}

func (s *source) Renew(context.Context) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, "renew")
	if s.renew != nil {
		return s.renew()
	}
	return true, nil
}

// refusing is an error of a source that the host refuses, and unreachable one that it does not.
type refusing struct{ auth bool }

func (e refusing) Error() string    { return keyFailure }
func (e refusing) AuthFailed() bool { return e.auth }

// tokenRunner is a Runner whose Git runs the script, with the source.
func tokenRunner(t *testing.T, s TokenSource, body string) *Runner {
	t.Helper()
	return fakeGit(t, t.TempDir(), body, func(o *Options) { o.TokenSource = s })
}

// failingFirst is the script of a Git that is refused the first `times` times, and works after.
func failingFirst(dir string, times int) string {
	var b strings.Builder
	for i := 1; i <= times; i++ {
		marker := filepath.Join(dir, "refused"+string(rune('0'+i)))
		b.WriteString("if [ ! -f " + marker + " ]; then : > " + marker + "; " + authRefusal + "; fi\n")
	}
	return b.String() + "echo ok\n"
}

func TestTheTokenIsMadeBeforeTheCommandsThatAskTheHostAndOnlyThose(t *testing.T) {
	for _, test := range []struct {
		args  []string
		wants bool
	}{
		{[]string{subcommandLsRemote, "--", tokenHost}, true},
		{[]string{"fetch", flagQuiet, "--", tokenHost, branchRef}, true},
		{[]string{"push", "--", tokenHost, "HEAD:refs/heads/main"}, true},
		{[]string{"status", "--porcelain"}, false},
		{[]string{"rev-parse", "HEAD"}, false},
	} {
		s := &source{}
		r := tokenRunner(t, s, "echo ok")

		if _, err := r.Run(context.Background(), test.args...); err != nil {
			t.Fatalf("%v: %v", test.args, err)
		}

		if got := len(s.log) > 0; got != test.wants {
			t.Errorf("%s: the source was asked: %t, want %t", test.args[0], got, test.wants)
		}
	}
}

func TestACommandIsNotRunWhenTheTokenCannotBeMade(t *testing.T) {
	for name, test := range map[string]struct {
		cause refusing
		auth  bool
	}{
		"the host refuses the App":   {refusing{auth: true}, true},
		"the host cannot be reached": {refusing{auth: false}, false},
	} {
		dir := t.TempDir()
		ran := filepath.Join(dir, "ran")
		s := &source{ensure: func() error { return test.cause }}
		r := tokenRunner(t, s, ": > "+ran+"; echo ok")

		_, err := r.Run(context.Background(), "fetch", flagQuiet, "--", tokenHost, branchRef)

		var failure *Error
		if !errors.As(err, &failure) || !errors.Is(err, ErrNoToken) {
			t.Errorf("%s: error = %v, want an *Error with ErrNoToken", name, err)
			continue
		}
		if AuthenticationFailed(err) != test.auth {
			t.Errorf("%s: AuthenticationFailed = %t, want %t", name, AuthenticationFailed(err), test.auth)
		}
		if !strings.Contains(err.Error(), keyFailure) || !strings.Contains(err.Error(), "git fetch was not run") {
			t.Errorf("%s: error text = %q, want it to say the command was not run, and why", name, err)
		}
		if _, statErr := os.Stat(ran); statErr == nil {
			t.Errorf("%s: Git was run", name)
		}
	}
}

func TestAHostThatRefusesTheTokenIsAskedOnceMoreWithAnotherToken(t *testing.T) {
	dir := t.TempDir()
	s := &source{}
	r := tokenRunner(t, s, failingFirst(dir, 1))

	got, err := r.Run(context.Background(), "fetch", flagQuiet, "--", tokenHost, branchRef)

	if err != nil || strings.TrimSpace(string(got.Stdout)) != "ok" {
		t.Fatalf("Run = %q, %v, want the second try to work", got.Stdout, err)
	}
	if want := []string{"ensure", "renew"}; strings.Join(s.log, " ") != strings.Join(want, " ") {
		t.Errorf("the source was asked %v, want %v", s.log, want)
	}
}

func TestAHostThatRefusesTheNewTokenAsWellIsNotAskedAgain(t *testing.T) {
	dir := t.TempDir()
	s := &source{}
	r := tokenRunner(t, s, failingFirst(dir, 5))

	_, err := r.Run(context.Background(), "fetch", flagQuiet, "--", tokenHost, branchRef)

	if !AuthenticationFailed(err) {
		t.Errorf("error = %v, want the authentication failure of Git", err)
	}
	if want := "ensure renew"; strings.Join(s.log, " ") != want {
		t.Errorf("the source was asked %v, want %q: one renewal and no more", s.log, want)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "refused3")); statErr == nil {
		t.Error("Git was run a third time")
	}
}

func TestACommandIsNotRunAgainWhenNoNewTokenCanBeMade(t *testing.T) {
	dir := t.TempDir()
	s := &source{renew: func() (bool, error) { return false, nil }}
	r := tokenRunner(t, s, failingFirst(dir, 5))

	_, err := r.Run(context.Background(), subcommandLsRemote, "--", tokenHost)

	if !AuthenticationFailed(err) || !strings.Contains(err.Error(), "Authentication failed") {
		t.Errorf("error = %v, want what Git said", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "refused2")); statErr == nil {
		t.Error("Git was run a second time")
	}
}

func TestAFailureThatIsNotOfTheTokenIsNotRunAgain(t *testing.T) {
	dir := t.TempDir()
	s := &source{}
	r := tokenRunner(t, s, ": > "+filepath.Join(dir, "ran")+"; echo 'fatal: unable to access: Could not resolve host' >&2; exit 128")

	_, err := r.Run(context.Background(), "fetch", flagQuiet, "--", tokenHost, branchRef)

	if err == nil || AuthenticationFailed(err) || strings.Join(s.log, " ") != "ensure" {
		t.Errorf("error = %v, source %v, want a plain failure and no renewal", err, s.log)
	}
}

func TestTheWaitForATokenIsPromisedToTheLoop(t *testing.T) {
	var promised []time.Duration
	r := fakeGit(t, t.TempDir(), "echo ok", func(o *Options) {
		o.TokenSource = &source{}
		o.Running = func(d time.Duration) func() {
			promised = append(promised, d)
			return func() {}
		}
	})

	if _, err := r.Run(context.Background(), subcommandLsRemote, "--", tokenHost); err != nil {
		t.Fatal(err)
	}

	// One for the call for a token, and one for the command: a call that takes half a minute is not a loop that is stuck.
	if len(promised) != 2 || promised[0] < 30*time.Second {
		t.Errorf("the loop was promised %v, want a wait for the token and then one for the command", promised)
	}
}

// A renewal that the host refuses says why, which is more than the host did when it refused the token that was held.
func TestARenewalThatTheHostRefusesIsWhatAPersonIsToldAndAnotherFailureIsNot(t *testing.T) {
	for name, test := range map[string]struct {
		renewal   refusing
		wantAuth  bool
		wantWords string
	}{
		"the App is refused":       {refusing{auth: true}, true, keyFailure},
		"the host cannot be asked": {refusing{auth: false}, true, "Authentication failed"},
	} {
		dir := t.TempDir()
		s := &source{renew: func() (bool, error) { return true, test.renewal }}
		r := tokenRunner(t, s, failingFirst(dir, 5))

		_, err := r.Run(context.Background(), "fetch", flagQuiet, "--", tokenHost, branchRef)

		if AuthenticationFailed(err) != test.wantAuth || !strings.Contains(err.Error(), test.wantWords) {
			t.Errorf("%s: error = %v (auth %t), want it to say %q", name, err, AuthenticationFailed(err), test.wantWords)
		}
		if _, statErr := os.Stat(filepath.Join(dir, "refused2")); statErr == nil {
			t.Errorf("%s: Git was run again", name)
		}
	}
}

// An error of a command that the host refused with a token that the source made says so, whether the source could make another one
// or not, so that what is said of it is about the App and not about a Secret. One of a Runner with no source does not.
func TestAnAuthenticationFailureSaysWhetherTheTokenWasMadeByASource(t *testing.T) {
	for name, test := range map[string]struct {
		source *source
		want   bool
	}{
		"a token that the source made, and no other can be made": {&source{renew: func() (bool, error) { return false, nil }}, true},
		"a token that the source made, and another was refused":  {&source{}, true},
		"a source that cannot make the first token":              {&source{ensure: func() error { return refusing{auth: true} }}, true},
		"no source": {nil, false},
	} {
		dir := t.TempDir()
		var runner *Runner
		if test.source != nil {
			runner = tokenRunner(t, test.source, failingFirst(dir, 5))
		} else {
			runner = fakeGit(t, dir, failingFirst(dir, 5))
		}

		_, err := runner.Run(context.Background(), "fetch", flagQuiet, "--", tokenHost, branchRef)

		var failure *Error
		if !errors.As(err, &failure) || !failure.Auth || failure.FromSource != test.want {
			t.Errorf("%s: error = %v (FromSource %t), want an authentication failure with FromSource %t", name, err, failure != nil && failure.FromSource, test.want)
		}
	}
}
