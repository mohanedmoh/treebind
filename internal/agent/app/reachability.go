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
	"log/slog"
	"sync"

	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/preflight"
	"github.com/mohanedmoh/treebind/internal/agent/reach"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// The report says whether the Git host answers (docs/adr/0058). The Runner tells the agent how each call to the host
// ended (git.Options.Asked), and after each try of the checkout, of a pull and of a push the agent looks at what the
// calls of the try said: an answer makes the host reachable, and a failure that Git does not explain is followed by
// one probe of the host, before the result of the try is published, so that the report never shows the failure of a
// try beside what the host was before it. A try that asked the host nothing, or whose calls said nothing of it, leaves
// what the report says. The probe runs in the loop, never beside a call, and at most once in a try that failed, which
// waits longer than the probe takes before it is tried again.

const (
	// answeredMessage is what the check says when the last call to the host got an answer.
	answeredMessage = "the Git host answered the last call to it"
	// probedPrefix begins what the check says when the last call failed and the host was probed.
	probedPrefix = "the last call to the Git host failed, and "
	// reachableSuffix ends what the check says when the probe opened a connection after a call that failed.
	reachableSuffix = ": the host can be reached, so the call failed for another cause, which the step's check says"
)

// hostCalls is what the calls to the Git host have said since the agent last looked: whether one said anything of the
// host, and what the last of those said. The Runner tells it in the goroutine of the call, which is the loop's.
type hostCalls struct {
	mu   sync.Mutex
	said bool
	last git.HostAnswer
}

// asked is the hook of the Runner (git.Options.Asked).
func (h *hostCalls) asked(err error) {
	answer := git.AnswerOf(err)
	if answer == git.HostSaidNothing {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.said, h.last = true, answer
}

// take returns what the last call that said anything of the host said, and false when none did, and forgets it.
func (h *hostCalls) take() (git.HostAnswer, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	answer, said := h.last, h.said
	h.said = false
	return answer, said
}

// lookAtHost puts in the progress what the calls to the Git host of the try that just ended say of the host, and
// probes the host when the last of them failed for a cause that Git does not explain. It does nothing when the agent
// was told to stop: the result of the try is not published either. It does not publish: the caller publishes the
// result of the try with it.
func (a *agent) lookAtHost(ctx context.Context, p *progress) {
	answer, said := a.calls.take()
	if !said || ctx.Err() != nil {
		return
	}
	if answer == git.HostAnswered {
		a.putReachability(p, &preflight.Result{
			Check: status.CheckReachability, Outcome: preflight.Passed, Reason: reach.ReasonReachable, Message: answeredMessage,
		})
		return
	}
	if a.Probe == nil {
		// Nothing tells why, and what the check said before the call is no longer known to hold.
		a.putReachability(p, nil)
		return
	}
	// A probe is not a Git command, and the loop says how long it may take as it does for one.
	a.beat(reach.Timeout)
	found := a.Probe(ctx, a.Config.RepoURL)
	a.working()
	if ctx.Err() != nil {
		return
	}
	switch found.Reason {
	case "":
		a.Logger.Warn("the probe of the Git host could not tell whether it can be reached", "message", found.Message)
		a.putReachability(p, nil)
	case reach.ReasonReachable:
		a.putReachability(p, &preflight.Result{
			Check: status.CheckReachability, Outcome: preflight.Passed, Reason: found.Reason,
			Message: shortened(probedPrefix + found.Message + reachableSuffix),
		})
	default:
		a.putReachability(p, &preflight.Result{
			Check: status.CheckReachability, Outcome: preflight.Failed, Reason: found.Reason,
			Message: shortened(probedPrefix + found.Message),
		})
	}
}

// putReachability puts the result in the progress, and in the log when its outcome or its reason changed: the message of
// a probe names the addresses that it tried, which a name whose addresses take turns changes at every probe. nil is a
// check that the report does not have.
func (a *agent) putReachability(p *progress, result *preflight.Result) {
	p.reachability = result
	if result == nil {
		// A result that comes back after it was not known is a new line of the log.
		a.loggedReach = ""
		return
	}
	said := string(result.Outcome) + "|" + result.Reason
	if said == a.loggedReach {
		return
	}
	a.loggedReach = said
	level := slog.LevelInfo
	if result.Outcome != preflight.Passed {
		level = slog.LevelWarn
	}
	a.Logger.Log(context.Background(), level, "reachability",
		"check", result.Check, "outcome", string(result.Outcome), "reason", result.Reason, "message", result.Message)
}
