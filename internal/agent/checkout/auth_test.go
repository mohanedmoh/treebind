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
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/git"
)

// refusedLogin is the Error of a Git command that the host did not let in.
func refusedLogin() *git.Error {
	return &git.Error{Subcommand: "fetch", ExitCode: 128, Auth: true, Stderr: "fatal: Authentication failed for 'https://h/r.git/'"}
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

	unreachable := &git.Error{Subcommand: "fetch", ExitCode: 128, Stderr: "fatal: unable to access: Could not resolve host: h"}
	if got := fail(ReasonFetchFailed, "the branch main cannot be fetched: %v", unreachable); got.Reason != ReasonFetchFailed {
		t.Errorf("a host that cannot be reached gave %s, want FetchFailed", got.Reason)
	}
	if got := fail(ReasonCheckoutFailed, "the checkout cannot be made: %v", refusedLogin()); got.Reason != ReasonCheckoutFailed {
		t.Errorf("a failure that is not of a fetch gave %s, want it kept", got.Reason)
	}
}
