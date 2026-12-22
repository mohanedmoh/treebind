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
	"slices"
	"strings"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/breaker"
	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/commitmsg"
	"github.com/mohanedmoh/treebind/internal/agent/config"
	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
	"github.com/mohanedmoh/treebind/internal/agent/git"
	"github.com/mohanedmoh/treebind/internal/agent/hook"
	"github.com/mohanedmoh/treebind/internal/agent/layout"
	"github.com/mohanedmoh/treebind/internal/agent/maintain"
	"github.com/mohanedmoh/treebind/internal/agent/preflight"
	"github.com/mohanedmoh/treebind/internal/agent/pull"
	"github.com/mohanedmoh/treebind/internal/agent/syncloop"
)

// CheckPull is the name of the check that says how the last pull went. It is in the report after the
// checkout.
const CheckPull = "Pull"

// CheckConflict is the name of the check that says what the last resolution of a conflict between the checkout and the
// repository did (docs/adr/0034). It is in the report after the push, for a Treebind that syncs in both directions, and
// is skipped until a conflict is found. It is failed, with the reason of the update, from a pull that found a conflict
// and could not resolve it until the next pull that passes without one, which puts back what it said before. A pull that
// brought the two together with no file that both changed in different ways and none that could not be carried is no
// conflict, and only its Pull check says so (docs/adr/0089). It never changes what the agent says about being ready. The operator derives the Conflict condition of
// the Treebind from it.
const CheckConflict = "Conflict"

// conflictNotResolved is what the Conflict check says until a conflict is resolved: it says nothing of whether one
// exists.
const conflictNotResolved = "no conflict has been resolved since the agent started"

// firstPullDue is when the first pull of a start comes, and what the Pull check says of it until then: after the phase, or at
// once when the journal of an update that a kill cut off is in the state directory. That update is put right by the first
// thing a pull does, before it asks the repository anything, and the commit step commits nothing until then (docs/adr/0028), so
// the commits of the application wait for no more than that pull. A journal at a start is what a kill leaves, which is rare, and
// the pull that comes at once is one question to the Git host outside the spread that the phase is for (R-19). A state directory
// that cannot be looked at is not a journal: the phase stays, and the commit step says that it cannot look (commit.Commit).
func firstPullDue(l layout.Layout, phase time.Duration) (time.Duration, string) {
	if cut, err := pull.UpdateCutOff(l); err == nil && cut {
		return 0, "waiting: the first pull is due at once, because an update of the checkout was cut off, and it puts the update right"
	}
	return phase, fmt.Sprintf("waiting: the first pull is due in %s", phase.Round(time.Second))
}

// Puller pulls into the checkout once. The Puller of package pull is one.
type Puller interface {
	Pull(ctx context.Context) (pull.Result, error)
}

// Repairer is a Puller that can put right what a pull that failed left, without pulling. The Puller of package pull is one,
// and a puller that is not one is not asked to.
type Repairer interface {
	Recover(ctx context.Context) (string, error)
}

var _ Repairer = (*pull.Puller)(nil)

// Maintainer packs the objects of the Git directory. The Maintainer of package maintain is one.
type Maintainer interface {
	// Due says, from a cheap look, whether there is enough to pack.
	Due() (bool, error)
	// Maintain packs what there is to pack.
	Maintain(ctx context.Context) (maintain.Result, error)
}

var _ Maintainer = (*maintain.Maintainer)(nil)

// maintenanceRetry is how long the agent waits after a maintenance that could not be made, for a failure, a volume without the
// room or one that was cut off, before it looks again: a pull comes every interval, and a repack that cannot be made now would
// be tried at each.
const maintenanceRetry = time.Hour

// pullLoop pulls into the checkout every interval until the agent stops, and says in the report how
// each pull went (docs/adr/0024). A pull that fails does not end it: the agent stays up, says why, and
// asks again, after a wait that grows while the repository or the volume keeps failing. The first pull
// that passes makes the agent ready, and nothing that follows makes it not ready (docs/adr/0030).
func (a *agent) pullLoop(ctx context.Context, p *progress, done checkedOut) {
	interval := a.Config.SyncInterval
	phase := syncloop.Phase(a.Config.Namespace, a.Config.Name, interval)
	var gate breaker.Gate
	options := pull.Options{
		Layout: done.options.Layout, URL: done.options.URL, Branch: done.made.Branch, Git: done.options.Git,
		Path: done.options.Path,
		// What was chosen for the volume, as for the checkout; the Runner's part of it is in Git.
		FoldsCase: done.options.FoldsCase, CaseUnknown: done.options.CaseUnknown,
		// A start that had no room to fetch leaves it to the first pull that fetches to compare the checkout with the repository.
		Uncompared: done.made.Uncompared,
		// The lock is checked immediately before an update is written. The cap on deletions is the
		// Treebind's when it says, and the pull's own when it does not, and the recovery ref is the pull's
		// own (docs/adr/0026, docs/adr/0027).
		Fence: a.fence, MaxDeletions: a.Config.MaxDeletions,
	}
	if a.Config.SyncDirection == config.DirectionBidirectional {
		// A Treebind that commits has commits of its own to resolve a conflict with, and one that only pulls has none and
		// keeps saying Diverged (docs/adr/0034). The commit of a resolution has the author of the agent's other commits.
		options.Policy = pull.Policy(a.Config.ConflictPolicy)
		if options.Policy == "" {
			// Settings that were not read from the environment, which has the default of the CRD in it.
			options.Policy = pull.Policy(config.DefaultConflictPolicy)
		}
		options.Git.Identity = a.commitIdentity()
		// The commits of the resolutions and the commits of the commit step are counted against one limit, in one file
		// (docs/adr/0035).
		gate = a.newBreaker(done.options.Layout)
		options.Gate = gate
	}
	l := &pulls{a: a, p: p, options: options}
	if a.Hooks.Has(hook.AfterPull) && (done.made.Outcome == checkout.Cloned || done.made.Outcome == checkout.Adopted) {
		// The files of a checkout that was made now are files that the hooks have not been told of.
		l.missed = &hook.Event{Point: hook.AfterPull, Dir: options.Layout.WorkTree, To: done.made.Commit}
	}
	if a.Config.SyncDirection == config.DirectionBidirectional {
		p.conflict = notTried(CheckConflict, conflictNotResolved)
	}

	var nudge chan struct{}
	if a.Config.WebhookProvider != "" {
		// A push of the Git host is a pull that comes early. The channel is there before the report says that the first pull is
		// waited for, so that a delivery that comes after is taken: it holds one nudge, which the loop sees when it runs.
		nudge = make(chan struct{}, 1)
		a.nudge.Store(&nudge)
		defer a.nudge.Store(nil)
	}

	phase, due := firstPullDue(options.Layout, phase)
	p.pulling = notTried(CheckPull, due)
	a.publish(p)
	loop := syncloop.Options{Interval: interval, Phase: phase, Clock: a.SyncClock, Random: a.SyncRandom, Pull: l.once, Beat: a.beat}
	if a.scansFollow() {
		// The scans are turns of the same loop, and never run beside a pull (docs/adr/0029).
		if s := a.startScans(p, done, gate); s != nil {
			defer s.close()
			loop.Scan, loop.ScanInterval, loop.ScanGap, loop.Wake = s.once, a.ScanInterval, a.ScanGap, s.wake()
			loop.ScanWait, loop.Soon = s.nextWait, s.soon
			// What a resolution made is pushed at the next scan, and not after the interval of a push that was refused.
			l.resolved = s.pushSoon
			l.agreedAt = s.nothingWaits
		}
	}
	if nudge != nil {
		loop.Nudge, loop.NudgeFloor = nudge, a.NudgeFloor
	}
	if a.floor != nil {
		loop.Floor = a.floor.Floor
	}
	err := syncloop.Run(ctx, loop)
	if err != nil {
		// Only an interval that is not positive, which the settings of the agent do not allow.
		result := preflight.Result{
			Check: CheckPull, Outcome: preflight.Failed, Reason: pull.ReasonPullFailed, Message: shortened(err.Error()),
		}
		p.pulling = &result
		a.publish(p)
		a.logChanges("pull", []preflight.Result{result}, nil)
	}
}

// pulls is the state of the pulls of one run of the loop.
type pulls struct {
	a       *agent
	p       *progress
	options pull.Options
	// puller is made at the first pull, and again at the next when it could not be made.
	puller                 Puller
	logged, loggedConflict []string
	// resolution is what the Conflict check said of the last conflict that was resolved, and is nil until there is one.
	resolution *preflight.Result
	// resolved is called when a pull brought the checkout and the branch together by making a commit, for a conflict or not, and
	// is nil when there are no scans, so that nothing is pushed.
	resolved func()
	// agreedAt, when it is set, is called after a pull that saw the checkout and the branch agree.
	agreedAt func()
	// missed is what the hooks of AfterPull are owed: the first checkout, when it cloned or adopted the files, and what they were
	// told when one of them failed, until they have run well. It is nil when none is owed, and is not kept across a restart. The
	// hooks run again after the next pull that goes well, whatever it finds.
	missed *hook.Event
	// missedSaid is what the log said of the last failure of the hooks, so that a hook that fails at every pull is not said again.
	missedSaid string
	// maintainer packs the objects of the Git directory, and is made at the first pull that passed, and again after an hour
	// when it could not be made. No maintenance is looked for before maintainAfter.
	maintainer    Maintainer
	maintainAfter time.Time
	// maintenanceNote is what the last maintenance said when it could not be made, and is empty when there is none.
	maintenanceNote string
}

// once runs one pull and puts what came of it in the report. It says whether the pull failed in the
// sense of syncloop: whether the wait before the next one should grow.
func (l *pulls) once(ctx context.Context) bool {
	// What a pull does between its Git commands, and before its first, is code with a promise of its own.
	l.a.working()
	if l.p.pulling.Outcome == preflight.Skipped {
		// No result yet, and a first pull can take as long as the repository does.
		l.p.pulling = notTried(CheckPull, "running: the result of the first pull is here when it ends")
		l.a.publish(l.p)
	}
	if l.puller == nil {
		made, err := l.a.NewPuller(l.options)
		if err != nil {
			return l.report(ctx, pull.Result{}, fmt.Errorf("the pull cannot be set up: %w", err))
		}
		l.puller = made
	}
	// A Git command that was stopped in the middle of a write leaves a lock file that fails every command after
	// it. The writer lock is held and no command runs, so what is there is stale (docs/adr/0028).
	cleared, err := clearLockFiles(ctx, l.options.Layout.GitDir, l.a.fence)
	if err != nil {
		failure := clearFailed(err)
		if failure.Reason == pull.ReasonInsufficientSpace {
			failure.Message = tidied(ctx, l.options.Layout.GitDir, l.a.fence, failure.Message)
		}
		return l.report(ctx, pull.Result{}, failure, clearedNote(cleared))
	}
	result, err := l.puller.Pull(ctx)
	// What the calls of the pull said of the Git host goes into the report with the result of the pull.
	l.a.lookAtHost(ctx, l.p)
	// What the claim has free goes into the report with it (docs/adr/0074).
	l.a.lookAtRoom(l.p, l.options.Layout.GitDir)
	var tidied string
	if err != nil && (git.VolumeRefused(err) || noRoomFor(err) || git.KilledForMemory(err)) && ctx.Err() == nil {
		// What the command that the volume refused had written keeps the volume full, and so does what a Git
		// that was stopped left, which a pull that was not run for want of room would never come to. A fetch that
		// was killed for memory leaves the pack that it was writing, one at each try. No command runs now.
		tidied = tempNote(clearTempObjects(ctx, l.options.Layout.GitDir, l.a.fence))
	}
	failed := l.report(ctx, result, err, clearedNote(cleared), tidied, l.recovered(ctx, err))
	if ctx.Err() == nil {
		l.addNote(l.afterPull(ctx, result, err))
	}
	note := l.maintenanceNote
	if err == nil || notRunForRoom(err) {
		note = l.maintain(ctx)
	}
	if ctx.Err() == nil {
		l.addNote(note)
	}
	return failed
}

// afterPull runs the hooks of AfterPull after a pull that moved the checkout, and after the first pull that goes well when they are
// owed a run, with the commits that were missed: the first checkout, or a run in which a hook failed. It returns the note for the
// Pull check that says what failed, or an empty one when the hooks ran well or there are none. A pull that failed runs none, and
// one that found nothing to move runs none that is not owed.
func (l *pulls) afterPull(ctx context.Context, result pull.Result, err error) string {
	if err != nil || !l.a.Hooks.Has(hook.AfterPull) {
		return ""
	}
	event := hook.Event{Point: hook.AfterPull, Dir: l.options.Layout.WorkTree, From: result.From, To: result.To}
	moved := result.Outcome == pull.Advanced || result.Outcome == pull.Resolved
	switch {
	case l.missed != nil && moved:
		event.From = l.missed.From
	case l.missed != nil:
		event = *l.missed
	case !moved:
		return ""
	}
	l.a.working()
	if failure := l.a.Hooks.Run(ctx, event); failure != nil {
		if ctx.Err() != nil {
			return ""
		}
		l.missed = &event
		if said := failure.Error(); said != l.missedSaid {
			l.missedSaid = said
			l.a.Logger.Warn("a hook of the loop failed", "point", string(event.Point), "error", said)
		}
		return failure.Error() + "; the hooks run again after the next pull"
	}
	l.missed, l.missedSaid = nil, ""
	return ""
}

// addNote puts a note at the end of the message of the Pull check, which the report already holds, and publishes it. The log has
// the note on a line of its own, so the log line of the pull stays what the pull said.
func (l *pulls) addNote(note string) {
	if note == "" || l.p.pulling == nil {
		return
	}
	checked := *l.p.pulling
	checked.Message = shortened(checked.Message + "; " + note)
	l.p.pulling = &checked
	l.a.publish(l.p)
}

// maintain packs the objects of the Git directory when they are due, after a pull that passed or was not run for want of room, and
// in its turn, so that no pull, scan, commit or push runs beside it (docs/adr/0043), says what it did in the log, and returns the
// note for the end of the message of the Pull check. A pull that failed otherwise is not followed by it: what failed is put right
// first. It is not tried before
// maintainAfter. What a maintenance that could not be made said is the note of every pull until one packs, or finds nothing
// to pack, because the next is an hour later and the pulls of that hour would hide it.
func (l *pulls) maintain(ctx context.Context) string {
	if l.a.NewMaintainer == nil || ctx.Err() != nil || l.a.Now().Before(l.maintainAfter) {
		return l.maintenanceNote
	}
	l.a.working()
	if l.maintainer == nil {
		made, err := l.a.NewMaintainer(maintain.Options{Layout: l.options.Layout, Git: l.options.Git, Fence: l.a.fence})
		if err != nil {
			l.maintainAfter = l.a.Now().Add(maintenanceRetry)
			l.a.Logger.Warn("the maintenance of the Git directory cannot be set up", "error", err)
			return l.maintenanceNote
		}
		l.maintainer = made
	}
	due, err := l.maintainer.Due()
	if err != nil {
		l.maintainAfter = l.a.Now().Add(maintenanceRetry)
		l.a.Logger.Warn("the Git directory cannot be looked at for its maintenance", "error", err)
		return l.maintenanceNote
	}
	if !due {
		l.maintenanceNote = ""
		return ""
	}
	result, err := l.maintainer.Maintain(ctx)
	if ctx.Err() != nil {
		return ""
	}
	note := result.String()
	if err != nil {
		note = joined(note, err.Error())
	}
	l.maintenanceNote = ""
	switch {
	case err != nil || result.Outcome == maintain.NoRoom || result.Outcome == maintain.Held:
		l.maintainAfter, l.maintenanceNote = l.a.Now().Add(maintenanceRetry), note
		l.a.Logger.Warn("maintenance of the Git directory", "message", note)
	case result.Outcome == maintain.NotDue:
		// The look at objects/17 guessed more loose objects than there are. The count of all of them reads every directory of
		// loose objects, which is not made at every pull.
		l.maintainAfter = l.a.Now().Add(maintenanceRetry)
	case result.Remaining:
		// What is left at the limit is left by the next repack too, until the volume has more room.
		l.maintainAfter, l.maintenanceNote = l.a.Now().Add(maintenanceRetry), note
		l.a.Logger.Warn("maintenance of the Git directory", "message", note)
	default:
		l.a.Logger.Info("maintenance of the Git directory", "message", note)
	}
	return note
}

// recovered puts right the update that a pull that failed began and did not end, and says what it did, for the end of the
// message of the pull. The commit step commits nothing while the journal of the update is there (docs/adr/0028), and the next
// pull comes after the longer wait of a pull that failed, so that waiting for it would hold back the application's files for
// as long as that (#246). It is for a failure of an update that was begun (pull.Error.Cut) and for none other: a pull that
// failed before it began one, or whose own repair failed, would fail the same way again. It is not tried when the agent has
// been told to stop: the next start puts the update right. A Git that the failed pull stopped may have left a lock file, which
// is removed first, and a volume that refused has had its temporary files removed.
func (l *pulls) recovered(ctx context.Context, failed error) string {
	if failed == nil || ctx.Err() != nil {
		return ""
	}
	repairer, ok := l.puller.(Repairer)
	if !ok {
		return ""
	}
	if failure, ok := errors.AsType[*pull.Error](failed); !ok || !failure.Cut {
		return ""
	}
	if cut, err := pull.UpdateCutOff(l.options.Layout); err != nil || !cut {
		return ""
	}
	cleared, err := clearLockFiles(ctx, l.options.Layout.GitDir, l.a.fence)
	if err != nil {
		return joined(clearedNote(cleared), "the update that was cut off was not put right: "+err.Error())
	}
	note, err := repairer.Recover(ctx)
	if err != nil {
		return joined(clearedNote(cleared), note, err.Error())
	}
	return joined(clearedNote(cleared), note)
}

// joined puts the notes that are not empty one after the other, for the end of a message.
func joined(notes ...string) string {
	return strings.Join(slices.DeleteFunc(notes, func(note string) bool { return note == "" }), "; ")
}

// report publishes and logs the result of a pull, unless the agent was told to stop in the middle of it:
// a pull that was cut short says nothing about the repository. The notes, which are left out when empty,
// say what was removed before and after the pull: lock files, and temporary object files.
func (l *pulls) report(ctx context.Context, result pull.Result, err error, notes ...string) bool {
	if ctx.Err() != nil {
		return false
	}
	checked, failed := pullResult(result, err)
	l.a.agreedByPull(l.p, result, err)
	// The volume and the followed branch agree, so that no commit of the volume waits to be merged by anyone (docs/adr/0083).
	if l.agreedAt != nil && pullAgreed(result, err) != "" {
		l.agreedAt()
	}
	for _, note := range notes {
		if note != "" {
			checked.Message += "; " + note
		}
	}
	l.p.pulling = &checked
	if err == nil && result.Outcome == pull.Resolved && result.Resolution != nil {
		if result.Resolution.Conflicted() {
			conflict := conflictResult(result)
			l.p.conflict, l.resolution = &conflict, &conflict
		} else {
			// The two sides were only brought together, which the Pull check says, and no file was lost to the policy: it is a pull
			// that found no conflict (docs/adr/0089).
			l.unresolved(nil)
		}
		// A commit waits for a push, and a resolution that made none leaves the wait of a push that failed as it was: asking
		// the Git host again at once for nothing new is what the wait is there against (R-19).
		if l.resolved != nil && result.Resolution.Commit != "" {
			l.resolved()
		}
	} else {
		l.unresolved(err)
	}
	l.a.publish(l.p)
	l.logged = l.a.logChanges("pull", []preflight.Result{checked}, l.logged)
	if l.p.conflict != nil && l.p.conflict.Reason == pull.ReasonConflictResolved {
		l.loggedConflict = l.a.logChanges("conflict", []preflight.Result{*l.p.conflict}, l.loggedConflict)
	}
	// The report says that the pull passed before the probe says that the agent is ready.
	if checked.Outcome == preflight.Passed {
		l.a.becomeReady("the first pull passed, and the agent reports itself ready")
	}
	return failed
}

// unresolved puts what a pull that resolved no conflict says in the Conflict check. A pull that found a conflict and
// could not resolve it makes the check failed, with the reason of the update, until a pull passes with none, which puts
// back what the check said before the failure: the last resolution, or not tried. A pull that brought the two sides together
// with no conflict passes with none (docs/adr/0089). A pull that failed for another cause
// says nothing of a conflict and leaves the check as it was. A Treebind that only pulls has no check. The failure is in
// the log once, as the failure of the Pull check, which has the same message.
func (l *pulls) unresolved(err error) {
	if l.p.conflict == nil {
		return
	}
	if failure, ok := errors.AsType[*pull.Error](err); ok && failure.Conflict {
		l.p.conflict = &preflight.Result{
			Check: CheckConflict, Outcome: preflight.Failed, Reason: failure.Reason, Message: shortened(failure.Message),
		}
		return
	}
	if err == nil && l.p.conflict.Outcome == preflight.Failed {
		l.p.conflict = l.resolution
		if l.p.conflict == nil {
			l.p.conflict = notTried(CheckConflict, conflictNotResolved)
		}
	}
}

// pullResult turns what a pull did, or why it could not, into the result of the check, and says whether
// the wait before the next pull should grow.
func pullResult(result pull.Result, err error) (preflight.Result, bool) {
	if err != nil {
		reason, message := pull.ReasonPullFailed, err.Error()
		if failure, ok := errors.AsType[*pull.Error](err); ok {
			reason = failure.Reason
			if failure.Repaired != "" {
				message += "; " + failure.Repaired
			}
		}
		// A write that a full volume refused would be tried again with all that it fetches, and fill the volume again. A step
		// that was not run for want of room costs a look at the volume, and keeps the interval (docs/adr/0051).
		return preflight.Result{
			Check: CheckPull, Outcome: preflight.Failed, Reason: reason, Message: shortened(message),
		}, backsOff(reason) || (reason == pull.ReasonInsufficientSpace && diskspace.Exhausted(err))
	}
	var message string
	switch result.Outcome {
	case pull.Advanced:
		message = fmt.Sprintf("advanced the checkout on the branch %s from %s to %s", result.Branch, shownOf(result.FromSource, result.From), shownOf(result.ToSource, result.To))
		if result.Recovery != "" {
			message += "; the commit it was at is kept as " + result.Recovery
		}
		if result.Warning != "" {
			message += "; " + result.Warning
		}
	case pull.Resolved:
		if result.Resolution != nil && !result.Resolution.Conflicted() {
			message = broughtTogether(result)
		} else {
			message = fmt.Sprintf("resolved a conflict on the branch %s by %s: the checkout moved from %s to %s; the Conflict check says how",
				result.Branch, policyOf(result), shownOf(result.FromSource, result.From), shownOf(result.ToSource, result.To))
		}
		if result.Warning != "" {
			message += "; " + result.Warning
		}
	case pull.Ahead:
		message = fmt.Sprintf("the checkout is ahead of the branch %s (%s): it has commits that the repository does not have yet, "+
			"and there is nothing to pull", result.Branch, shownOf(result.ToSource, result.To))
	default:
		message = fmt.Sprintf("the checkout is at the tip of the branch %s (%s)", result.Branch, shownOf(result.ToSource, result.To))
	}
	if result.Repaired != "" {
		message += "; " + result.Repaired
	}
	return preflight.Result{Check: CheckPull, Outcome: preflight.Passed, Message: message}, false
}

// backsOff says whether a pull that failed for the reason is followed by a longer wait (docs/adr/0024). It
// is the case when the repository did not answer, or the agent could not use its volume: asking again
// sooner is of no use, and asking a host that fails again and again is what R-19 is about. It is not the
// case when the repository answered and what is wrong is a file, a commit, a branch, the Git directory or an
// update that removes too many files, which a person puts right: the next pull should find it at once when
// they have, and costs one question. Refused is only the fence now, a lock that could not be checked, which is
// a volume that does not answer (docs/adr/0026). A directory that is not one, and a checkout that is for another,
// are refused after the fetch and before the repository's tip is held, so that the next pull fetches again, and
// the wait grows for them (docs/adr/0036). A host that refused the credentials is asked again with the same wait as
// one that did not answer, so that a token that is wrong is not tried at every interval, and the first try after the
// Secret was rotated clears it (docs/adr/0049). So is a host whose key ssh does not accept, and the first try after
// known_hosts was put right clears it (docs/adr/0056). An update whose commit no listed key signed is not one of them: the host
// answered, and what is wrong is a commit or the file of signers, which a person puts right, so the next pull reads the file again
// and costs one question (docs/adr/0076).
func backsOff(reason string) bool {
	switch reason {
	case pull.ReasonFetchFailed, pull.ReasonAuthenticationFailed, pull.ReasonHostKeyMismatch, pull.ReasonHostKeyUnknown,
		pull.ReasonCertificateNotTrusted, pull.ReasonPullFailed, pull.ReasonRefused, pull.ReasonPathNotFound, pull.ReasonPathMismatch,
		pull.ReasonSigningFailed:
		return true
	}
	return false
}

// notRunForRoom says whether a pull was not run, because the volume had too little room for it before it wrote anything. A claim
// that loose objects fill is one that no fetch is run on, and the repack that makes room for it would never come after a pull that
// passed, so it is tried after this one, and asks for room of its own (docs/adr/0043, docs/adr/0051). A write that the volume
// refused is not it: the command failed, and what it left is removed first.
func notRunForRoom(err error) bool {
	_, ok := errors.AsType[*diskspace.Shortfall](err)
	return ok
}

// noRoomFor says whether a pull failed because the volume has too little room.
func noRoomFor(err error) bool {
	failure, ok := errors.AsType[*pull.Error](err)
	return ok && failure.Reason == pull.ReasonInsufficientSpace
}

// policyOf is the policy that a resolution applied.
func policyOf(result pull.Result) pull.Policy {
	if result.Resolution == nil {
		return ""
	}
	return result.Resolution.Policy
}

// broughtTogether is the message of the Pull check for a pull that brought together a checkout and a branch that each had commits
// that the other lacked, with no file that both changed in different ways and none that could not be put on the winner's
// version. That is no conflict, and the Conflict check is left as it was (docs/adr/0089), so this message says what the Conflict
// check says of a resolution: the policy, how many commits each side had, the commit that was made, or that none was, and where
// the commits of the checkout are kept.
func broughtTogether(result pull.Result) string {
	res := result.Resolution
	var b strings.Builder
	fmt.Fprintf(&b, "brought the checkout and the repository together by %s, with no conflict: the checkout had %s and the branch %s of the "+
		"repository had %s that the checkout did not, and no file was changed on both sides in different ways; the checkout moved from %s to %s",
		res.Policy, plural(res.LocalCommits, "commit", "commits"), result.Branch, plural(res.RemoteCommits, "commit", "commits"),
		shownOf(result.FromSource, result.From), shownOf(result.ToSource, result.To))
	switch {
	case res.Commit == "" && res.Policy == pull.FollowLocal:
		b.WriteString("; both hold the same files, so no commit was made")
	case res.Commit == "":
		b.WriteString("; the branch had every change of the checkout, so no commit was made")
	case res.Policy == pull.FollowLocal:
		fmt.Fprintf(&b, "; the two were joined in a merge commit, with the %d file(s) that only the repository changed", res.Carried)
	default:
		fmt.Fprintf(&b, "; %d file(s) that only the application changed were put on the tip of the branch in a commit", res.Carried)
	}
	if res.Local != "" {
		fmt.Fprintf(&b, "; the commits of the checkout are kept as %s", res.Local)
	}
	return b.String()
}

// conflictResult is the result of the Conflict check for a pull that resolved a conflict: which policy, how many commits
// each side had, how many files had the winner's version and how many were kept from the other side, the commit that
// was made, and where the commits of the checkout are kept.
func conflictResult(result pull.Result) preflight.Result {
	res := result.Resolution
	// The side that lost is the application with followRemote and the repository with followLocal, and the files that could
	// not be put on the winner's tree are in its commits.
	winner, loser, kept, lostIn := "repository's", "application", "the commit", "the checkout"
	if res.Policy == pull.FollowLocal {
		winner, loser, kept, lostIn = "volume's", "repository", "the merge commit", "the repository"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "resolved a conflict by %s: the checkout had %s and the branch %s of the repository had %s that the checkout did not; ",
		res.Policy, plural(res.LocalCommits, "commit", "commits"), result.Branch, plural(res.RemoteCommits, "commit", "commits"))
	fmt.Fprintf(&b, "for %d file(s) that both changed the %s version was taken, and %d file(s) that only the %s changed were kept",
		res.Overridden, winner, res.Carried, loser)
	if res.Commit != "" {
		fmt.Fprintf(&b, " in %s %s", kept, shortOf(res.Commit))
	} else {
		b.WriteString(", and the checkout was moved to the tip of the branch, so no commit was made")
	}
	if res.Local != "" {
		fmt.Fprintf(&b, "; the commits of the checkout are kept as %s", res.Local)
	}
	if len(res.Dropped) > 0 {
		fmt.Fprintf(&b, "; %d file(s) could not be put on the winner's version and are only in the commits of %s: %s",
			len(res.Dropped), lostIn, pull.NameSome(res.Dropped))
	}
	return preflight.Result{Check: CheckConflict, Outcome: preflight.Passed, Reason: pull.ReasonConflictResolved, Message: shortened(b.String())}
}

// newBreaker makes the breaker that bounds the commits of the agent in an hour, which counts in the state directory of the
// layout with the limit of the settings, behind the writer-lock fence, and by the clock of the loop when it says what time it
// is, which is the system's in the agent. It is never nil: when it cannot be made, which the settings that the agent starts with
// do not allow, it is a gate that fails every commit and every resolution with the cause, and not one that bounds nothing.
func (a *agent) newBreaker(l layout.Layout) breaker.Gate {
	now := time.Now
	if wall, ok := a.SyncClock.(syncloop.WallClock); ok {
		now = wall.Now
	}
	made, err := breaker.New(breaker.Options{Dir: l.StateDir, Limit: a.Config.CommitMaxPerHour, Now: now, Fence: a.fence})
	if err != nil {
		a.Logger.Error("the agent makes no commit, because the breaker that bounds them cannot be made", "error", err)
		return breaker.Refusing(fmt.Errorf("the commits of the last hour cannot be bounded, because the breaker cannot be made: %w", err))
	}
	return made
}

// commitIdentity is the author of the commits that the agent makes: the one of spec.commit, or the default when there
// is none. It is the zero identity when what is set is not one that Git keeps as it is written, which the Commit check
// says, and a resolution is refused for it.
func (a *agent) commitIdentity() git.Identity {
	name, email := a.Config.CommitAuthorName, a.Config.CommitAuthorEmail
	if name == "" && email == "" {
		name, email = commitmsg.DefaultAuthorName, commitmsg.DefaultAuthorEmail
	}
	if name == "" || email == "" || commitmsg.ValidateAuthor(name, email) != nil {
		return git.Identity{}
	}
	return git.Identity{Name: name, Email: email}
}
