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

	"github.com/mohanedmoh/treebind/internal/agent/git"
)

func TestAPullFromAHostWhoseKeyIsRefusedSaysWhy(t *testing.T) {
	mismatch := &git.Error{Subcommand: "ls-remote", ExitCode: 128,
		HostKey: &git.HostKey{Host: "h", Mismatch: true, Type: "ED25519", Fingerprint: "SHA256:abc"}}
	unknown := &git.Error{Subcommand: "fetch", ExitCode: 128, HostKey: &git.HostKey{Host: "h", Type: "RSA"}}
	p := &Puller{o: Options{Branch: "main"}}

	got := p.fail(ReasonFetchFailed, "the repository cannot be asked for the branch main: %v", mismatch)
	if got.Reason != ReasonHostKeyMismatch || !strings.Contains(got.Message, "SHA256:abc") || got.Unwrap() != error(mismatch) {
		t.Errorf("ls-remote = %+v, want HostKeyMismatch with the fingerprint", got)
	}
	if got := p.fetchFailed(unknown); got.Reason != ReasonHostKeyUnknown || !strings.Contains(got.Message, "RSA") {
		t.Errorf("fetch = %+v, want HostKeyUnknown with the type of the key", got)
	}
}
