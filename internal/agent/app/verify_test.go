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
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/config"
	"github.com/mohanedmoh/treebind/internal/agent/git"
)

func TestTheRunnersVerifyForATreebindThatNamesTheFileOfTheSigners(t *testing.T) {
	const file = "/etc/treebind/verify/allowed_signers"
	for name, c := range map[string]struct {
		file, direction string
		want            git.Verification
	}{
		"a file, pull only": {file, config.DirectionPull, git.Verification{AllowedSigners: file, TempDir: config.SigningTempDir}},
		"a file, both directions": {
			file, config.DirectionBidirectional, git.Verification{AllowedSigners: file, TempDir: config.SigningTempDir},
		},
		"no file, pull only":       {"", config.DirectionPull, git.Verification{}},
		"no file, both directions": {"", config.DirectionBidirectional, git.Verification{}},
	} {
		t.Run(name, func(t *testing.T) {
			a := &agent{}
			withRepository(cloned)(&a.Options)
			a.Config.MountPath = claimOfTheTests
			a.Config.VerifyAllowedSignersFile, a.Config.SyncDirection = c.file, c.direction

			options, err := a.checkoutOptions()

			if err != nil {
				t.Fatal(err)
			}
			if options.Git.Verification != c.want {
				t.Errorf("the Runners are given %+v, want %+v", options.Git.Verification, c.want)
			}
		})
	}
}

func TestTheAgentSaysThatItVerifiesWhatItPullsAndNamesNoFile(t *testing.T) {
	const file = "/etc/treebind/verify/allowed_signers"
	r := start(t, func(o *Options) {
		withRepository(func(context.Context, checkout.Options) (checkout.Result, error) {
			return checkout.Result{}, errors.New("not now")
		})(o)
		o.Config.VerifyAllowedSignersFile = file
	})

	eventually(t, "the line in the log", func() bool {
		return strings.Contains(r.logs.String(), "the commits that are pulled are verified against the signers of spec.repository.verification")
	})
	if strings.Contains(r.logs.String(), file) {
		t.Errorf("the log names the file %q, which is a path in the pod and no use to a person:\n%s", file, r.logs.String())
	}
}

func TestTheAgentSaysNothingOfVerificationWithoutTheFile(t *testing.T) {
	r := start(t, func(o *Options) {
		withRepository(func(context.Context, checkout.Options) (checkout.Result, error) {
			return checkout.Result{}, errors.New("not now")
		})(o)
	})

	eventually(t, "the checkout to be tried", func() bool { return strings.Contains(r.logs.String(), "not now") })
	if strings.Contains(r.logs.String(), "spec.repository.verification") {
		t.Errorf("the log speaks of verification without a file:\n%s", r.logs.String())
	}
}

func TestTheRunnersVerifyWithTheOpenPGPKeysInBothDirections(t *testing.T) {
	const (
		signers = "/etc/treebind/verify/allowed_signers"
		keys    = "/etc/treebind/verify-keys/keys.asc"
	)
	for name, c := range map[string]struct {
		signers, direction string
	}{
		"keys alone, pull only":       {"", config.DirectionPull},
		"keys alone, both directions": {"", config.DirectionBidirectional},
		"keys and signers":            {signers, config.DirectionPull},
	} {
		t.Run(name, func(t *testing.T) {
			a := &agent{}
			withRepository(cloned)(&a.Options)
			a.Config.MountPath = claimOfTheTests
			a.Config.VerifyOpenPGPKeysFile, a.Config.VerifyAllowedSignersFile, a.Config.SyncDirection = keys, c.signers, c.direction

			options, err := a.checkoutOptions()

			if err != nil {
				t.Fatal(err)
			}
			want := git.Verification{AllowedSigners: c.signers, PublicKeys: keys, TempDir: config.SigningTempDir}
			if options.Git.Verification != want {
				t.Errorf("Verification = %+v, want %+v", options.Git.Verification, want)
			}
		})
	}
}

func TestTheAgentSaysThatItVerifiesWithOpenPGPKeysAlone(t *testing.T) {
	r := start(t, func(o *Options) {
		withRepository(func(context.Context, checkout.Options) (checkout.Result, error) {
			return checkout.Result{}, errors.New("not now")
		})(o)
		o.Config.VerifyOpenPGPKeysFile = "/etc/treebind/verify-keys/keys.asc"
	})

	eventually(t, "the line in the log", func() bool {
		return strings.Contains(r.logs.String(), "the commits that are pulled are verified against the signers of spec.repository.verification")
	})
}
