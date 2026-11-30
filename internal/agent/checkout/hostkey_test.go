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

package checkout_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/gittest"
)

func TestAFirstCheckoutFromAHostWhoseKeyIsRefusedSaysWhy(t *testing.T) {
	cases := map[string]struct {
		mismatch bool
		reason   string
		// says is what the message holds, and not what it does not.
		says, not []string
	}{
		"another key": {true, checkout.ReasonHostKeyMismatch, []string{
			"localhost", "ED25519", gittest.OfferedFingerprint, "none of the keys", "compare", "knownHostsConfigMapRef",
			"host-keys.md",
		}, nil},
		"no key for the host": {false, checkout.ReasonHostKeyUnknown, []string{
			"localhost", "ED25519", "lists no key", "knownHostsConfigMapRef", "host-keys.md",
		}, []string{"SHA256:"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := gittest.New(t)
			f.Publish("main", map[string]string{"a.json": "{}\n"})
			options := f.CheckoutOptions(f.Layout("dashboards"), "main")
			f.RefuseHostKey(c.mismatch)

			_, err := checkout.Open(context.Background(), options)

			var got *checkout.Error
			if !errors.As(err, &got) || got.Reason != c.reason {
				t.Fatalf("the checkout failed with %v, want %s", err, c.reason)
			}
			for _, want := range c.says {
				if !strings.Contains(got.Message, want) {
					t.Errorf("the message %q does not say %q", got.Message, want)
				}
			}
			for _, not := range c.not {
				if strings.Contains(got.Message, not) {
					t.Errorf("the message %q says %q", got.Message, not)
				}
			}

			f.AcceptHostKey()
			if made, err := checkout.Open(context.Background(), options); err != nil || made.Outcome != checkout.Cloned {
				t.Fatalf("once the key is accepted: %+v, %v, want the checkout", made, err)
			}

			// A sync pod that starts again asks the host before it opens the checkout that is there.
			f.RefuseHostKey(c.mismatch)
			if _, err := checkout.Open(context.Background(), options); !errors.As(err, &got) || got.Reason != c.reason {
				t.Errorf("a checkout that is there was opened with %v, want %s", err, c.reason)
			}
		})
	}
}
