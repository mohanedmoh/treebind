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
	"fmt"
	"time"

	"github.com/treebind/treebind/internal/agent/hook"
	"github.com/treebind/treebind/internal/agent/pull"
	"github.com/treebind/treebind/internal/agent/syncloop"
)

const (
	// hookRetry is the wait before the hooks of AfterPull are run again after a run that failed, and hookRetryMax what it grows to:
	// it doubles with each failure in a row. An application that is starting is told soon, and one that is down for a day is asked
	// every five minutes, each of which can hold the loop for as long as the hooks may run (hook.Timeout).
	hookRetry    = 10 * time.Second
	hookRetryMax = 5 * time.Minute
)

// Owing is a Puller that keeps, across a restart, what the hooks of AfterPull have not been told yet (docs/adr/0093). The Puller of
// package pull is one, and the hooks of an agent whose puller is not one are not run.
type Owing interface {
	Owed(ctx context.Context) (pull.Owed, bool, error)
	Told(ctx context.Context) error
}

var _ Owing = (*pull.Puller)(nil)

// loopNow is the time on the clock of the loop, which the times of its turns are on.
func (a *agent) loopNow() time.Time {
	if wall, ok := a.SyncClock.(syncloop.WallClock); ok {
		return wall.Now()
	}
	return time.Now()
}

// hookWait is how long the hooks wait after the number of failures in a row, which is one or more.
func hookWait(failures int) time.Duration {
	wait := hookRetry
	for range failures - 1 {
		if wait *= 2; wait >= hookRetryMax {
			return hookRetryMax
		}
	}
	return wait
}

// errandAt is when the loop is to call tell, and the zero time when nothing is known to be owed.
func (l *pulls) errandAt() time.Time { return l.tellAt }

// tell runs the hooks of AfterPull when they are owed a run, and is called after a pull that moved the checkout, at the start, and as a
// turn of the loop when the wait after a run that failed is over. It is a turn, and not a goroutine, so that no hook runs while a
// pull writes files. A failure is in the message of the Pull check until a run goes well, and in the log once for as long as it
// stays the same.
func (l *pulls) tell(ctx context.Context) {
	l.a.working()
	l.tellAt = time.Time{}
	failure := l.tellOwed(ctx)
	if ctx.Err() != nil {
		// The agent was told to stop, which says nothing of the hooks. What is owed is there at the next start.
		return
	}
	note := ""
	if failure != nil {
		l.tellFailures++
		l.tellAt = l.a.loopNow().Add(hookWait(l.tellFailures))
		note = failure.Error() + "; the hooks run again until they have run well"
		if note != l.hookNote {
			l.a.Logger.Warn("a hook of the loop failed", "point", string(hook.AfterPull), "error", failure.Error())
		}
	} else {
		l.tellFailures = 0
	}
	l.hookNote = note
	l.addNotes()
}

// tellOwed runs the hooks with what they are owed, and forgets it when they ran well.
func (l *pulls) tellOwed(ctx context.Context) error {
	if err := l.setUp(); err != nil {
		return err
	}
	owing, ok := l.puller.(Owing)
	if !ok {
		return nil
	}
	// As before a pull: what a Git command that was stopped left would fail the commands of this turn.
	cleared, err := clearLockFiles(ctx, l.options.Layout.GitDir, l.a.fence)
	if note := clearedNote(cleared); note != "" {
		l.a.Logger.Info("before the hooks", "message", note)
	}
	if err != nil {
		return err
	}
	owed, isOwed, err := owing.Owed(ctx)
	if err != nil || !isOwed {
		return err
	}
	// Only the holder of the writer lock speaks for the volume.
	if err := l.a.fence(ctx); err != nil {
		return fmt.Errorf("the hooks of %s were not run, because the writer lock could not be checked: %w", hook.AfterPull, err)
	}
	event := hook.Event{Point: hook.AfterPull, Dir: l.options.Layout.WorkTree, From: owed.From, To: owed.To, Changed: owed.Changed}
	if err := l.a.Hooks.Run(ctx, event); err != nil {
		return err
	}
	return owing.Told(ctx)
}
