//go:build linux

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
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/layout"
)

// The volume check closes a state directory that a walk for an fsGroup opened, and the agent copies its files once it holds the
// writer lock, before the checkout runs Git (docs/adr/0045). The checkout says that it did.
func TestFinishesTheTakeBackBeforeTheCheckout(t *testing.T) {
	claim := t.TempDir()
	where, err := layout.New(claim, "dashboards")
	if err != nil {
		t.Fatal(err)
	}
	if err := where.Prepare(); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(where.GitDir, "config")
	if err := os.WriteFile(config, []byte("[core]\n\tbare = false\n"), 0o664); err != nil {
		t.Fatal(err)
	}
	walkForFSGroup(t, claim)
	if taken, err := where.TakeBack(context.Background()); err != nil || taken == nil || !taken.Pending {
		t.Fatalf("TakeBack() = %+v, %v, want the state directory closed", taken, err)
	}
	before, err := os.Lstat(config)
	if err != nil {
		t.Fatal(err)
	}

	marker := filepath.Join(where.StateDir, layout.TakeBackMarkerName)
	markerAtCheckout := make(chan error, 4)
	r := start(t, func(o *Options) {
		withRepository(func(ctx context.Context, opts checkout.Options) (checkout.Result, error) {
			_, err := os.Lstat(marker)
			markerAtCheckout <- err
			return cloned(ctx, opts)
		})(o)
		o.Config.MountPath = claim
	})

	eventually(t, "the checkout in the report", func() bool {
		got, found := checkoutCheck(t, r)
		return found && got.Outcome == outcomePassed
	})
	got, _ := checkoutCheck(t, r)
	if !strings.Contains(got.Message, "finished taking back") {
		t.Errorf("checkout = %+v, want it to say that the take-back was finished", got)
	}
	if err := <-markerAtCheckout; !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the marker of the take-back at the checkout: %v, want it gone before the checkout runs", err)
	}
	after, err := os.Lstat(config)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Error("the config is the file it was before the take-back was finished, want a copy")
	}
}

// What the copies hold is checked at once, before the checkout is tried: a config that a member of the group changed through a
// handle that it opened while the directory was open, after the volume check, is refused with GitDirUnsafe.
func TestRefusesTheCheckoutWhenTheCopiesOfTheTakeBackHoldWhatTheAgentDidNotPutThere(t *testing.T) {
	claim := t.TempDir()
	where, err := layout.New(claim, "dashboards")
	if err != nil {
		t.Fatal(err)
	}
	if err := where.Prepare(); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(where.GitDir, "config")
	if err := os.WriteFile(config, []byte("[core]\n\tbare = false\n"), 0o664); err != nil {
		t.Fatal(err)
	}
	walkForFSGroup(t, claim)
	if taken, err := where.TakeBack(context.Background()); err != nil || taken == nil {
		t.Fatalf("TakeBack() = %+v, %v, want the state directory closed", taken, err)
	}
	if err := os.WriteFile(config, []byte("[core]\n\tbare = false\n\tsshCommand = /tmp/planted\n"), 0o664); err != nil {
		t.Fatal(err)
	}

	var tried atomic.Bool
	r := start(t, func(o *Options) {
		withRepository(func(ctx context.Context, opts checkout.Options) (checkout.Result, error) {
			tried.Store(true)
			return cloned(ctx, opts)
		})(o)
		o.Config.MountPath = claim
	})

	eventually(t, "the checkout refused in the report", func() bool {
		got, found := checkoutCheck(t, r)
		return found && got.Outcome == outcomeFailed
	})
	// It stays refused at every try.
	time.Sleep(20 * time.Millisecond)
	got, _ := checkoutCheck(t, r)
	if got.Outcome != outcomeFailed || got.Reason != checkout.ReasonGitDirUnsafe || !strings.Contains(got.Message, "sshcommand") {
		t.Errorf("checkout = %+v, want it refused with GitDirUnsafe for the setting", got)
	}
	if tried.Load() {
		t.Error("the checkout was tried against a Git directory that the copies showed to hold a planted setting")
	}
}

// walkForFSGroup does to the claim what the kubelet does for a pod with an fsGroup.
func walkForFSGroup(t *testing.T, root string) {
	t.Helper()
	err := filepath.Walk(root, func(path string, info fs.FileInfo, err error) error {
		if err != nil || info.Mode()&fs.ModeSymlink != 0 {
			return err
		}
		mode := info.Mode() | 0o660
		if info.IsDir() {
			mode |= 0o110 | fs.ModeSetgid
		}
		return os.Chmod(path, mode)
	})
	if err != nil {
		t.Fatal(err)
	}
}
