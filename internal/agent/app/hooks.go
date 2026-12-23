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
	"fmt"
	"time"

	"github.com/treebind/treebind/internal/agent/hook"
	"github.com/treebind/treebind/internal/agent/layout"
	"github.com/treebind/treebind/internal/agent/notify"
	"github.com/treebind/treebind/internal/agent/preflight"
	"github.com/treebind/treebind/internal/agent/pull"
	"github.com/treebind/treebind/internal/agent/status"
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
	// Waiting says whether a run is owed that can be made now, and is asked after every pull.
	Waiting() bool
	// Owed is the run that is owed, if there is one.
	Owed(ctx context.Context) (pull.Owed, bool, error)
	// Telling is called before the hooks run for the commit, and Told once they ran well.
	Telling(commit string) error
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

// firstTellAt is when the hooks are due at the start of the loop. What the first checkout, or an agent before this one, left to be told is due
// now, but for the files of an update that was cut off: the first pull puts them right, and looks at what is owed then.
func firstTellAt(where layout.Layout, now time.Time) time.Time {
	if cut, _ := pull.UpdateCutOff(where); cut {
		return time.Time{}
	}
	return now
}

// errandAt is when the loop is to call tell, and the zero time when nothing is known to be owed.
func (l *pulls) errandAt() time.Time { return l.tellAt }

// waiting says whether a run is owed that nothing is due for: what an update left that was put right after its pull had failed, or an
// agent before this one that was stopped in the middle of an update. It is decided by what is kept and not by how the pull went, which
// would have to know every way in which a checkout can have moved.
func (l *pulls) waiting() bool {
	owing, ok := l.puller.(Owing)
	return ok && l.tellAt.IsZero() && owing.Waiting()
}

// postPullHook is the name of the hook that calls the application (docs/adr/0094).
const postPullHook = "postPull"

// addPostPull adds the call of the application to the hooks that follow a pull, for a Treebind that has one.
func (a *agent) addPostPull() error {
	if a.Config.PostPull == nil {
		return nil
	}
	caller, err := notify.New(*a.Config.PostPull)
	if err != nil {
		return err
	}
	if a.Hooks == nil {
		a.Hooks = &hook.Set{}
	}
	return a.Hooks.Add(hook.AfterPull, postPullHook, func(ctx context.Context, event hook.Event) error {
		answer, err := caller.Call(ctx, notify.Change{Commit: event.Commit, Paths: event.Changed, IgnoreCase: event.IgnoreCase})
		switch {
		case err != nil:
			return err
		case answer.Called:
			a.Logger.Info("called the application after a pull", "commit", event.Commit, "status", answer.Status)
		default:
			a.Logger.Info("the application was not called after a pull, because it changed none of the files of the hook", "commit", event.Commit)
		}
		return nil
	})
}

// tell runs the hooks of AfterPull when they are owed a run, and is called after a pull that moved the checkout or left a run that is
// owed, at the start, and as a turn of the loop when the wait after a run that failed is over. It is a turn, and not a goroutine, so that
// no hook runs while a pull writes files. How it went is a field of the report of its own, and in the log once for as long as a failure
// and what the application answers stay the same.
func (l *pulls) tell(ctx context.Context) {
	l.a.working()
	l.tellAt = time.Time{}
	told, failure := l.tellOwed(ctx)
	if ctx.Err() != nil {
		// The agent was told to stop, which says nothing of the hooks. What is owed is there at the next start.
		return
	}
	if failure == nil {
		l.tellFailures, l.toldFailure = 0, ""
		if told == nil && l.p.hook != nil && l.p.hook.Outcome == string(preflight.Passed) {
			return
		}
		// Not that the application was told, because a hook with patterns may have had no reason to call it.
		message := "nothing that a pull changed is waiting for the application"
		if told != nil && told.Commit != "" {
			message += ", up to the commit " + told.Commit[:min(len(told.Commit), 12)]
		}
		l.sayHook(status.Hook{Check: status.Check{Outcome: string(preflight.Passed), Reason: notify.ReasonSucceeded, Message: message}})
		return
	}
	l.tellFailures++
	l.tellAt = l.a.loopNow().Add(hookWait(l.tellFailures))
	said := status.Hook{Check: status.Check{Outcome: string(preflight.Failed), Reason: notify.ReasonNotRun, Message: failure.Error()}}
	if refused, ok := errors.AsType[*notify.Error](failure); ok {
		said.Reason, said.Message, said.Answer = refused.Reason, refused.Message, refused.Answer
	}
	if text := said.Reason + said.Message + said.Answer; text != l.toldFailure {
		l.toldFailure = text
		l.a.Logger.Warn("a hook of the loop failed", "point", string(hook.AfterPull), "reason", said.Reason, "error", failure.Error(),
			"answer", said.Answer)
	}
	said.Message = shortened(said.Message + "; it is tried again until it goes well")
	l.sayHook(said)
}

// sayHook puts how the hooks went in the report.
func (l *pulls) sayHook(said status.Hook) {
	said.Name = status.CheckHook
	l.p.hook = &said
	l.a.publish(l.p)
}

// tellOwed runs the hooks with what they are owed, forgets it when they ran well, and returns what they were told, or nil when nothing
// was owed.
func (l *pulls) tellOwed(ctx context.Context) (*pull.Owed, error) {
	if err := l.setUp(); err != nil {
		return nil, err
	}
	owing, ok := l.puller.(Owing)
	if !ok {
		return nil, nil
	}
	// As before a pull: what a Git command that was stopped left would fail the commands of this turn.
	cleared, err := clearLockFiles(ctx, l.options.Layout.GitDir, l.a.fence)
	if note := clearedNote(cleared); note != "" {
		l.a.Logger.Info("before the hooks", "message", note)
	}
	if err != nil {
		return nil, err
	}
	owed, isOwed, err := owing.Owed(ctx)
	if err != nil || !isOwed {
		return nil, err
	}
	// Only the holder of the writer lock speaks for the volume.
	if err := l.a.fence(ctx); err != nil {
		return nil, fmt.Errorf("the hooks of %s were not run, because the writer lock could not be checked: %w", hook.AfterPull, err)
	}
	if owed.To != l.told {
		l.told = ""
		if err := owing.Telling(owed.To); err != nil {
			return nil, err
		}
		event := hook.Event{
			Point: hook.AfterPull, Dir: l.options.Layout.WorkTree, From: owed.From, To: owed.To, Commit: owed.Commit, Changed: owed.Changed,
			IgnoreCase: l.options.Git.IgnoreCase,
		}
		if err := l.a.Hooks.Run(ctx, event); err != nil {
			return nil, err
		}
	}
	if err := owing.Told(ctx); err != nil && ctx.Err() == nil {
		// The hooks ran well, and are not run again for the same commit because the volume does not let the agent forget that they were
		// to. An agent that starts before it does runs them once more.
		if l.told == "" {
			l.a.Logger.Warn("the hooks ran well, and are run again when the agent starts", "point", string(hook.AfterPull), "error", err.Error())
		}
		l.told, l.tellAt = owed.To, l.a.loopNow().Add(hookRetryMax)
		return &owed, nil
	}
	l.told = ""
	return &owed, nil
}
