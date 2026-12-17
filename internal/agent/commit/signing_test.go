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

package commit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/gittest"
)

// signedWith gives the committer the key.
func signedWith(key string) func(*Options) {
	return func(o *Options) { o.Git.Signing = git.Signing{KeyFile: key} }
}

func (w *world) verified(signer gittest.Signer, commit string) bool {
	return w.f.Verified(w.l.WorkTree, []string{"GIT_DIR=" + w.l.GitDir, "GIT_WORK_TREE=" + w.l.WorkTree}, signer, commit)
}

func TestTheCommitOfTheFilesThatSettledIsSignedWithTheKey(t *testing.T) {
	signer := gittest.NewSigner(t)
	w := newWorld(t, "", base, signedWith(signer.Key))
	w.write(fileNew, "new\n")

	got := w.commit()

	if got.Outcome != Committed || !w.verified(signer, w.head()) {
		t.Errorf("the commit = %+v, verified %t: want a signed commit", got, w.verified(signer, w.head()))
	}
}

func TestAKeyThatCannotBeUsedIsSigningFailedAndNothingIsCommitted(t *testing.T) {
	w := newWorld(t, "", base, signedWith(filepath.Join(gittest.TempDir(t), "missing")))
	before := w.head()
	w.write(fileNew, "new\n")

	_, err := w.committer.Commit(context.Background(), w.changes())

	var failure *Error
	if !errors.As(err, &failure) || failure.Reason != ReasonSigningFailed || !strings.HasSuffix(failure.Message, checkout.SigningHint) {
		t.Fatalf("err = %v, want SigningFailed with the hint", err)
	}
	if w.head() != before {
		t.Error("something was committed with a key that cannot be used")
	}
	w.wantNothingStaged()
}

func TestAUserWithNoPasswdEntryIsToldWhatToDoAboutIt(t *testing.T) {
	signer := gittest.NewSigner(t)
	noUser := filepath.Join(gittest.TempDir(t), "ssh-keygen")
	script := "#!/bin/sh\necho 'No user exists for uid 1000650000' >&2\nexit 255\n"
	if err := os.WriteFile(noUser, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, "", base, func(o *Options) { o.Git.Signing = git.Signing{KeyFile: signer.Key, Program: noUser} })
	w.write(fileNew, "new\n")

	_, err := w.committer.Commit(context.Background(), w.changes())

	var failure *Error
	if !errors.As(err, &failure) || failure.Reason != ReasonSigningFailed || !strings.HasSuffix(failure.Message, checkout.SigningPasswdHint) {
		t.Fatalf("err = %v, want SigningFailed with the hint about the passwd file", err)
	}
	if strings.Contains(failure.Message, checkout.SigningHint) {
		t.Errorf("the message %q blames the key, which is fine", failure.Message)
	}
}
