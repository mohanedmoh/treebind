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
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/gittest"
)

func TestAPushToAHostWhoseKeyIsRefusedSaysWhyAndSendsNothing(t *testing.T) {
	// The key can be refused at the question of where the branch is, and at the push itself, when the host answers
	// with another key than a moment before.
	for name, from := range map[string]int32{"at the first question": 1, "at the push": 2} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, map[string]string{fileA: "one\n"})
			before := w.remoteTip()
			w.commit(fileB, "two\n")
			w.fence = func(context.Context) error {
				if w.fenced.Load() == from {
					w.f.RefuseHostKey(true)
				}
				return nil
			}

			_, err := w.push()

			var got *Error
			if !errors.As(err, &got) || got.Reason != ReasonHostKeyMismatch ||
				!strings.Contains(got.Message, gittest.OfferedFingerprint) {
				t.Fatalf("the push failed with %v, want HostKeyMismatch with the fingerprint", err)
			}
			if w.remoteTip() != before {
				t.Errorf("the repository moved from %s to %s", before, w.remoteTip())
			}

			w.fence = func(context.Context) error { return nil }
			w.f.AcceptHostKey()
			if pushed := w.mustPush(); pushed.Outcome != Pushed {
				t.Errorf("once the key is accepted: %+v, want the push", pushed)
			}
		})
	}
}
