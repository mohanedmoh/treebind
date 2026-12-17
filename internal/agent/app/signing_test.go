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

package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/config"
	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/gittest"
	"github.com/mohanedmoh/treebind/internal/agent/pull"
	"github.com/mohanedmoh/treebind/internal/agent/push"
)

func TestAKeyThatCannotBeUsedIsTriedAgainLater(t *testing.T) {
	if !backsOff(pull.ReasonSigningFailed) || !backsOffPush(push.ReasonSigningFailed) {
		t.Error("a pull or a push that cannot sign is tried again at every interval, want it to wait longer each time")
	}
}

func TestTheRunnersSignOnlyForATreebindThatCommitsAndNamesAKey(t *testing.T) {
	const key = "/etc/treebind/signing/id_ed25519"
	for name, c := range map[string]struct {
		key, direction string
		want           git.Signing
	}{
		"a key, both directions": {key, config.DirectionBidirectional, git.Signing{KeyFile: key, TempDir: config.SigningTempDir}},
		"a key, pull only":       {key, config.DirectionPull, git.Signing{}},
		"no key":                 {"", config.DirectionBidirectional, git.Signing{}},
	} {
		t.Run(name, func(t *testing.T) {
			a := &agent{}
			withRepository(cloned)(&a.Options)
			a.Config.MountPath = claimOfTheTests
			a.Config.CommitSigningKeyFile, a.Config.SyncDirection = c.key, c.direction

			options, err := a.checkoutOptions()

			if err != nil {
				t.Fatal(err)
			}
			if options.Git.Signing != c.want {
				t.Errorf("the Runners are given %+v, want %+v", options.Git.Signing, c.want)
			}
		})
	}
}

// signingWith starts an agent with the key, whose checkout fails, so that nothing follows it.
func signingWith(t *testing.T, key string) *running {
	t.Helper()
	return start(t, func(o *Options) {
		withRepository(func(context.Context, checkout.Options) (checkout.Result, error) {
			return checkout.Result{}, errors.New("not now")
		})(o)
		o.Config.SyncDirection = config.DirectionBidirectional
		o.Config.CommitSigningKeyFile = key
	})
}

func TestTheAgentSaysWhichKeyItSignsWith(t *testing.T) {
	signer := gittest.NewSigner(t)
	publicKey, err := git.SigningPublicKey(context.Background(), "", signer.Key)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint, err := git.Fingerprint(publicKey)
	if err != nil {
		t.Fatal(err)
	}

	r := signingWith(t, signer.Key)

	eventually(t, "the fingerprint in the log", func() bool { return strings.Contains(r.logs.String(), fingerprint) })
}

func TestTheAgentSaysThatItCannotSignWithTheKey(t *testing.T) {
	r := signingWith(t, filepath.Join(gittest.TempDir(t), "missing"))

	eventually(t, "the warning in the log", func() bool {
		return strings.Contains(r.logs.String(), "the commits cannot be signed with the key of spec.commit.signing")
	})
}
