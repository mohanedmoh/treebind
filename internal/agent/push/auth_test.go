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

package push

import (
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/git"
)

// pushSubcommand is the subcommand of the errors of a push.
const pushSubcommand = "push"

func TestAPushThatTheHostDidNotLetInIsAnAuthenticationFailure(t *testing.T) {
	refused := &git.Error{Subcommand: pushSubcommand, ExitCode: 128, Auth: true,
		Stderr: "fatal: unable to access 'https://h/r.git/': The requested URL returned error: 403"}
	var p *Pusher
	got := p.fail(refused, "the branch %s cannot be pushed: %v", "main", refused)
	if got.Reason != ReasonAuthenticationFailed || !strings.HasSuffix(got.Message, checkout.AuthenticationHint) {
		t.Errorf("fail = %+v, want AuthenticationFailed with the hint", got)
	}
	unreachable := &git.Error{Subcommand: pushSubcommand, ExitCode: 128, Stderr: "fatal: no route"}
	if got := p.fail(unreachable, "the branch %s cannot be pushed: %v", "main", unreachable); got.Reason != ReasonPushFailed {
		t.Errorf("a host that cannot be reached gave %s, want PushFailed", got.Reason)
	}
}

func TestAPushThatTheHostRefusedTheTokenOfAGitHubAppForSaysWhatToPutRightOfTheApp(t *testing.T) {
	refused := &git.Error{Subcommand: pushSubcommand, ExitCode: 128, Auth: true, FromSource: true, Stderr: "fatal: Authentication failed for 'https://h/r.git/'"}
	var p *Pusher

	got := p.fail(refused, "the branch %s cannot be pushed: %v", "main", refused)

	if got.Reason != ReasonAuthenticationFailed || !strings.HasSuffix(got.Message, checkout.GitHubAppHint) {
		t.Errorf("fail = %+v, want AuthenticationFailed with the hint of the App", got)
	}
}
