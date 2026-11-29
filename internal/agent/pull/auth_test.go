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

package pull

import (
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/git"
)

func TestAPullThatTheHostDidNotLetInIsAnAuthenticationFailure(t *testing.T) {
	refused := &git.Error{Subcommand: "ls-remote", ExitCode: 128, Auth: true, Stderr: "git@h: Permission denied (publickey)."}
	p := &Puller{o: Options{Branch: "main"}}
	got := p.fail(ReasonFetchFailed, "the repository cannot be asked for the branch main: %v", refused)
	if got.Reason != ReasonAuthenticationFailed || !strings.HasSuffix(got.Message, checkout.AuthenticationHint) {
		t.Errorf("fail = %+v, want AuthenticationFailed with the hint", got)
	}
	if got := p.fetchFailed(&git.Error{Subcommand: "fetch", ExitCode: 128, Stderr: "fatal: no route"}); got.Reason != ReasonFetchFailed {
		t.Errorf("a host that cannot be reached gave %s, want FetchFailed", got.Reason)
	}
}
