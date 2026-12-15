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

func TestAPushToAHostWhoseCertificateIsRefusedSaysWhy(t *testing.T) {
	refused := &git.Error{ExitCode: 128, Certificate: true}

	got := (&Pusher{}).fail(refused, "the branch %s was not pushed", branchMain)

	if got.Reason != ReasonCertificateNotTrusted || !strings.HasSuffix(got.Message, checkout.CertificateHint) ||
		got.Unwrap() != error(refused) {
		t.Errorf("fail = %+v, want CertificateNotTrusted with the hint", got)
	}
}

func TestAPushWithAFileOfAuthoritiesThatGitCannotUseNamesTheFile(t *testing.T) {
	refused := &git.Error{ExitCode: 128, Certificate: true, CertificateFile: true}

	got := (&Pusher{}).fail(refused, "the branch %s was not pushed", branchMain)

	if got.Reason != ReasonCertificateNotTrusted || !strings.HasSuffix(got.Message, checkout.CAFileHint) ||
		strings.Contains(got.Message, checkout.CertificateHint) {
		t.Errorf("fail = %+v, want CertificateNotTrusted with the hint about the file", got)
	}
}
