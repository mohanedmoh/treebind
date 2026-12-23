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
	"context"
	"errors"

	"github.com/treebind/treebind/internal/agent/git"
	"github.com/treebind/treebind/internal/agent/owed"
)

// Owed is what the hooks of AfterPull have not been told yet (docs/adr/0093): the commits that the checkout moved between since they
// were last up to date, and the files that changed since the application read them.
type Owed struct {
	// From is the commit that the checkout was at, and is empty when it had none, or when nothing says which it was.
	From string
	// To is the commit that the checkout is at.
	To string
	// Changed are the files that differ between the two, relative to the synced directory, as Git writes them. It is nil when every file
	// may have changed since the application read it: there are too many to list, nothing says where the run begins, or the hooks were
	// run for another commit since then, and one failed, so that the application may have read the files of that one.
	Changed []string
}

// Waiting says whether the hooks are owed a run that can be made now, which it cannot while an update that was cut off is not put right.
// It is asked after every pull of an agent that has hooks, and reads one small file when a run is owed and nothing when none is.
func (p *Puller) Waiting() bool {
	if cut, err := UpdateCutOff(p.o.Layout); err != nil || cut {
		return false
	}
	_, isOwed, err := owed.Read(p.o.Layout.StateDir)
	// What cannot be read is for Owed to say.
	return isOwed || err != nil
}

// Owed says whether the hooks are owed a run, and of what. It compares the files and not the commits, so that a branch that got the
// checkout's own changes as another commit owes nothing, and so does an update that was put back. A run that comes to nothing is
// forgotten here, unless the hooks were run for another commit since it is owed. It is an error while an update that was cut off is not
// put right, since its files may be half written.
func (p *Puller) Owed(ctx context.Context) (Owed, bool, error) {
	run, isOwed, err := owed.Read(p.o.Layout.StateDir)
	if err != nil {
		return Owed{}, false, p.fail(ReasonPullFailed, "what the hooks are owed cannot be read: %v", err)
	}
	if !isOwed {
		return Owed{}, false, nil
	}
	if cut, err := UpdateCutOff(p.o.Layout); err != nil || cut {
		return Owed{}, false, p.fail(ReasonPullFailed, "the hooks are not told of an update that was cut off, until a pull puts it right")
	}
	head, err := p.head(ctx)
	if err != nil {
		return Owed{}, false, err
	}
	if head == "" {
		return Owed{}, false, p.Told(ctx)
	}
	all := Owed{From: run.From, To: head}
	if run.Every || (run.Tried != "" && run.Tried != head) {
		return all, true, nil
	}
	differ := []string{"diff-tree", "-r", "-z", "--no-renames", "--name-only", run.From, head}
	if run.From == "" {
		differ = []string{"ls-tree", "-r", "-z", "--name-only", head}
	}
	changed, err := p.names(ctx, differ...)
	switch {
	case errors.Is(err, git.ErrOutputLimit):
		return all, true, nil
	case err != nil:
		// A commit that is gone is no reason to tell the hooks nothing for ever.
		if known, looked := p.try(ctx, "rev-parse", "--verify", "--quiet", run.From+"^{commit}"); run.From == "" || looked != nil || known != "" {
			return Owed{}, false, p.fail(ReasonPullFailed, "the files that the hooks are to be told of cannot be listed: %v", err)
		}
		return Owed{To: head}, true, nil
	case len(changed) == 0:
		return Owed{}, false, p.Told(ctx)
	}
	all.Changed = changed
	return all, true, nil
}

// Telling keeps that the hooks are about to be run for the commit, so that a run that fails is not taken for one that was not made. The
// caller has checked the writer lock.
func (p *Puller) Telling(commit string) error {
	if err := owed.Try(p.o.Layout.StateDir, commit); err != nil {
		return p.fail(ReasonPullFailed, "the hooks were not run, because that they are cannot be kept: %v", err)
	}
	return nil
}

// Told forgets the run that the hooks were owed, once they ran well.
func (p *Puller) Told(ctx context.Context) error {
	if p.o.Fence != nil {
		if err := p.o.Fence(ctx); err != nil {
			return p.fail(ReasonRefused, "the run that the hooks were owed was not forgotten: %v", err)
		}
	}
	if err := owed.Clear(p.o.Layout.StateDir); err != nil {
		return p.fail(ReasonPullFailed, "the run that the hooks were owed was not forgotten: %v", err)
	}
	return nil
}

// owe leaves the hooks a run that is owed from the commit, before the checkout leaves it, and says whether it is owed only from now on.
// One that cannot be kept does not hold the update back, and is said in the warning.
func (p *Puller) owe(from string) (began bool, warning string) {
	if !p.o.OweHooks {
		return false, ""
	}
	began, err := owed.Set(p.o.Layout.StateDir, from)
	if err != nil {
		return false, "the hooks are not told of this update: " + err.Error()
	}
	return began, ""
}
