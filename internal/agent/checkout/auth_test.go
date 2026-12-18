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

package checkout

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/git"
)

// refusedLogin is the Error of a Git command that the host did not let in.
func refusedLogin() *git.Error {
	return &git.Error{Subcommand: fetchCommand, ExitCode: 128, Auth: true, Stderr: "fatal: Authentication failed for 'https://h/r.git/'"}
}

func TestAFetchThatTheHostDidNotLetInIsAnAuthenticationFailure(t *testing.T) {
	got := fail(ReasonFetchFailed, "the branch main cannot be fetched: %v", refusedLogin())
	if got.Reason != ReasonAuthenticationFailed || !strings.Contains(got.Message, "Authentication failed for") ||
		!strings.HasSuffix(got.Message, AuthenticationHint) || got.Err == nil {
		t.Errorf("fail = %+v, want AuthenticationFailed with the words of Git and the hint", got)
	}

	// The hint covers a Treebind with a Secret, one without any, and a host that a redirect led to.
	for _, want := range []string{"spec.repository.auth", "names none", "spec.repository.url", "without a restart"} {
		if !strings.Contains(got.Message, want) {
			t.Errorf("the message %q does not say %q", got.Message, want)
		}
	}

	unreachable := &git.Error{Subcommand: fetchCommand, ExitCode: 128, Stderr: "fatal: unable to access: Could not resolve host: h"}
	if got := fail(ReasonFetchFailed, "the branch main cannot be fetched: %v", unreachable); got.Reason != ReasonFetchFailed {
		t.Errorf("a host that cannot be reached gave %s, want FetchFailed", got.Reason)
	}
	if got := fail(ReasonCheckoutFailed, "the checkout cannot be made: %v", refusedLogin()); got.Reason != ReasonCheckoutFailed {
		t.Errorf("a failure that is not of a fetch gave %s, want it kept", got.Reason)
	}
}

// A GitHub App that is refused, or whose token cannot be made, is told what to put right of the App, which the Secret of a token or a
// key is not.
func TestAnAuthenticationFailureOfAGitHubAppSaysWhatToPutRightOfTheApp(t *testing.T) {
	for name, cause := range map[string]error{
		"the token could not be made":                          fmt.Errorf("%w: GitHub says no", git.ErrNoToken),
		"the token was refused, and no other could be made":    fmt.Errorf("%w: GitHub says no", git.ErrNoRenewedToken),
		"the token was refused, and a new one was not allowed": errors.New("fatal: Authentication failed"),
	} {
		failure := &git.Error{Subcommand: fetchCommand, Auth: true, FromSource: true, Cause: cause}

		got := fail(ReasonFetchFailed, "the branch main cannot be fetched: %v", failure)

		if got.Reason != ReasonAuthenticationFailed || !strings.HasSuffix(got.Message, GitHubAppHint) {
			t.Errorf("%s: fail = %+v, want AuthenticationFailed with the hint of the App", name, got)
		}
		for _, want := range []string{"spec.repository.auth.githubApp", "appID", "installationID", "private key", "Contents", "without a restart"} {
			if !strings.Contains(got.Message, want) {
				t.Errorf("%s: the message %q does not say %q", name, got.Message, want)
			}
		}
		if strings.Contains(got.Message, "names a Secret") {
			t.Errorf("%s: the message is the one of a token or a key: %q", name, got.Message)
		}
	}
}
