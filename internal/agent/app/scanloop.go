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
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/treebind/treebind/internal/agent/breaker"
	"github.com/treebind/treebind/internal/agent/commit"
	"github.com/treebind/treebind/internal/agent/config"
	"github.com/treebind/treebind/internal/agent/diskspace"
	"github.com/treebind/treebind/internal/agent/git"
	"github.com/treebind/treebind/internal/agent/hook"
	"github.com/treebind/treebind/internal/agent/layout"
	"github.com/treebind/treebind/internal/agent/paths"
	"github.com/treebind/treebind/internal/agent/preflight"
	"github.com/treebind/treebind/internal/agent/pull"
	"github.com/treebind/treebind/internal/agent/pullrequest"
	"github.com/treebind/treebind/internal/agent/push"
	"github.com/treebind/treebind/internal/agent/scan"
	"github.com/treebind/treebind/internal/agent/secretscan"
	"github.com/treebind/treebind/internal/agent/settle"
	"github.com/treebind/treebind/internal/agent/status"
	"github.com/treebind/treebind/internal/agent/syncloop"
	"github.com/treebind/treebind/internal/agent/watch"
)

// CheckChanges is the name of the check that says what the last scan for local changes found. It is in the
// report after the pull, for a Treebind that syncs in both directions.
const CheckChanges = "Changes"

// CheckCommit is the name of the check that says what came of the last commit of the files that the scans found
// settled. It is in the report after the changes, for a Treebind that syncs in both directions and commits.
const CheckCommit = "Commit"

// CheckPush is the name of the check that says what came of the last push of the commits of the checkout. It is in
// the report after the commit, for a Treebind that syncs in both directions and pushes.
const CheckPush = "Push"

// CheckPullRequest is the name of the check that says what came of the pull request of the branch that the agent pushes to. It is in
// the report after the push, and only for a Treebind that makes pull requests (docs/adr/0082).
const CheckPullRequest = "PullRequest"

// notPushedYet is what the pull request check says until the first push to the own branch.
const notPushedYet = "not tried, because nothing is pushed to the branch of the agent's own yet"

const (
	// commitNotSettled is what the Commit check says before a file has settled.
	commitNotSettled = "not tried, because no file has settled yet"
	// commitWaitsForRepair is what the Commit check says while the commit step commits nothing because an update of the
	// checkout was cut off (docs/adr/0028). It lasts until a pull has put the update right, and the Pull check says how
	// that goes: a repair that fails is a failed pull, with its reason, and the wait after it.
	commitWaitsForRepair = "not tried, because an update of the checkout was cut off and a pull has not put it right yet: " +
		"the files that it had written are the agent's and not the application's, and nothing is committed until the pull " +
		"has put them back. The Pull check says how that goes"
)

// Pusher pushes the commits of the checkout to the branch that it follows. The Pusher of package push is one.
type Pusher interface {
	Push(ctx context.Context) (push.Result, error)
}

// PullRequests makes and looks at the pull request of the branch that the agent pushes to. The Step of package pullrequest is one.
type PullRequests interface {
	// AfterPush is for a push that left the own branch at the commit head, or found it there. same says whether two commits carry the
	// same change, or is nil when the pusher cannot say.
	AfterPush(ctx context.Context, head string, same pullrequest.SameChange) (pullrequest.Status, error)
	// Look looks at the pull request again when it is time to, and says whether it did.
	Look(ctx context.Context) (pullrequest.Status, bool, error)
}

// Committer commits the changes that have settled. The Committer of package commit is one.
type Committer interface {
	Commit(ctx context.Context, settled []scan.Change) (commit.Result, error)
}

// Scanner scans the synced directory for local changes once. The Scanner of package scan is one.
type Scanner interface {
	Scan(ctx context.Context) (scan.Result, error)
}

// Watcher tells the agent that the synced directory may have changed. The Watcher of package watch is one.
type Watcher interface {
	// Events delivers a signal when something may have changed, and is closed when the watcher is.
	Events() <-chan struct{}
	// Refresh watches the directories that have no watch.
	Refresh()
	// Stats says how much is watched.
	Stats() watch.Stats
	// Close stops the watcher.
	Close() error
}

// scansFollow says whether the pulls are followed by scans for local changes: the Treebind syncs in both
// directions, and there is something to scan with. A Treebind that only pulls never looks at what the
// application writes.
func (a *agent) scansFollow() bool {
	return a.pullsFollow() && a.NewScanner != nil && a.Config.SyncDirection == config.DirectionBidirectional
}

// commitsFollow says whether the scans are followed by commits: there are scans, and something to commit with.
func (a *agent) commitsFollow() bool { return a.scansFollow() && a.NewCommitter != nil }

// pullRequestsFollow says whether the pushes are followed by pull requests: there are pushes, and something to make them with.
func (a *agent) pullRequestsFollow() bool {
	return a.pushesFollow() && (a.PullRequests != nil || a.Config.PullRequestBranch != "")
}

// pushesFollow says whether the scans are followed by pushes: there are scans, and something to push with. The push
// does not depend on the commit step: commits that an earlier run left are pushed by this one.
func (a *agent) pushesFollow() bool { return a.scansFollow() && a.NewPusher != nil }

// draw is a number from 0 up to but not including 1, for the wait after a push that failed: the random source of the
// loop, or the process's own.
func (a *agent) draw() float64 {
	if a.SyncRandom != nil {
		return a.SyncRandom()
	}
	return rand.Float64()
}

// scans is the state of the scans of one run of the loop (docs/adr/0029).
type scans struct {
	a       *agent
	p       *progress
	scanner Scanner
	// pusher is what pushes the commits. It is nil when it could not be made, which the Push check says, and when
	// the agent has none. A push is tried when pushPending says that commits may wait: at the first scan, for
	// commits that an earlier run left, after a commit, and again after a try that did not work, no sooner than
	// pushDue. pushFailedAt is when the last try failed, and zero when the next may come at once, and pushDraw is the random
	// number of the wait after it. pushFailures counts the tries in a row that failed in a way that a longer wait is for.
	pusher      Pusher
	pushPending bool
	// pulls is what makes the pull request of the own branch, and is nil for an agent that makes none, or one that cannot (the check
	// says so).
	pulls        PullRequests
	pushFailedAt time.Time
	pushDraw     float64
	pushFailures int
	loggedPush   []string
	// pullRequestPending says that the pull request of the own branch is to be made or looked for, for the commit pullRequestHead: a
	// push left the own branch there, or found it there. It is tried again after pullRequestAfter when it did not work.
	pullRequestPending  bool
	pullRequestHead     string
	pullRequestAfter    time.Time
	pullRequestFailures int
	loggedPullRequest   []string
	// pullRequestIdle is true once a pull saw the volume and the followed branch agree, so that no commit waits in a pull request:
	// there is none to look at until a push makes or finds one.
	pullRequestIdle bool
	// committer is what commits the settled changes. It is nil when it could not be made, which the Commit
	// check says, and when the agent has none.
	committer Committer
	// last is what the Commit check says of files that waited or were left out, and is nil when it says none.
	last *lastCommit
	// out is what is left out of the commits, and scannedAt the time of the last scan that it was told of.
	out       *leftOut
	scannedAt time.Time
	// again is true when the last commit left files to settle again, and a scan is to come soon.
	again  bool
	layout layout.Layout
	// loggedCommit is the last result of the Commit check that was logged, so that a commit that fails in the same
	// way at every scan is one line of the log.
	loggedCommit []string
	// waiting is true while the Commit check says that the last commit was deferred for an update that was cut off.
	waiting bool
	// watcher is nil when there are no events: none was given, or it could not be made, and watchErr says why.
	watcher  Watcher
	watchErr error
	// noEvents is true when no watcher was made because the volume delivers no events, and coversAll when the events of the
	// volume cover every writer of it.
	noEvents, coversAll bool
	// soon is where a scan is asked for sooner than its wait, by a commit that a resolution made and that waits for a push.
	soon chan struct{}
	// backoff makes slow scans come less often; took are the lengths of the last scans, and wait is how long the next one waits.
	backoff bool
	took    []time.Duration
	wait    time.Duration
	tracker *settle.Tracker
	// interval is how often a scan is made at the latest, for the message, and how often the directories
	// are walked for the watches that they lack.
	interval time.Duration
	// refreshedAt is when they were last walked, and is zero before the first scan.
	refreshedAt time.Time
	logged      []string
}

// startScans makes what scans, and puts the first state of the Changes check in the report. It returns nil,
// after saying so in the check, when the scanner cannot be made: the pulls go on without it.
func (a *agent) startScans(p *progress, done checkedOut, gate breaker.Gate) *scans {
	p.changes = notTried(CheckChanges, "running: the result of the first scan is here when it ends")
	s := &scans{a: a, p: p, tracker: settle.New(a.Config.SettleTime), interval: a.ScanInterval, soon: make(chan struct{}, 1)}
	if s.interval <= 0 {
		s.interval = syncloop.DefaultScanInterval
	}
	probe := probeOf(p.volume)
	chosen := choose(probe)
	s.wait, s.backoff, s.noEvents = s.interval, chosen.slowScanBackoff, chosen.noWatcher
	s.coversAll = probe != nil && probe.OtherClientsEvents == preflight.CoverageComplete
	l := done.options.Layout
	filter, err := paths.NewFilter(a.Config.PathsInclude, a.Config.PathsExclude, l.NeverSynced(),
		paths.Options{FoldCase: chosen.foldPatterns})
	if err == nil {
		s.scanner, err = a.NewScanner(scan.Options{Layout: l, Git: done.options.Git, Filter: filter})
	}
	if err != nil {
		if a.commitsFollow() {
			p.commit = notTried(CheckCommit, "not tried, because the scan cannot be set up")
		}
		if a.pushesFollow() {
			p.push = notTried(CheckPush, "not tried, because the scan cannot be set up")
		}
		s.report(preflight.Result{
			Check: CheckChanges, Outcome: preflight.Failed, Reason: scan.ReasonScanFailed,
			Message: shortened(fmt.Sprintf("the scan cannot be set up: %v", err)),
		})
		return nil
	}
	s.layout = l
	s.out = newLeftOut(func(path string) bool { return filter.Reason(path) == paths.Synced })
	if a.commitsFollow() {
		p.commit = notTried(CheckCommit, commitNotSettled)
		secrets, err := a.secretScanner()
		var committer Committer
		if err == nil {
			committer, err = a.NewCommitter(commit.Options{
				Layout: l, Git: done.options.Git, Fence: a.fence,
				AuthorName: a.Config.CommitAuthorName, AuthorEmail: a.Config.CommitAuthorEmail,
				MessageTemplate: a.Config.CommitMessageTemplate, Gate: gate, Filter: filter, Now: a.Now,
				Secrets: secrets, SecretScanExclude: a.Config.SecretScanExclude, MaxFileBytes: a.maxFileBytes(),
			})
		}
		if err != nil {
			// A wrong author or template is a failed check, and the scans and the pulls go on: the files wait for a
			// pod that has the settings put right.
			s.reportCommit(preflight.Result{
				Check: CheckCommit, Outcome: preflight.Failed, Reason: commit.ReasonCommitFailed,
				Message: shortened(fmt.Sprintf("the commit cannot be set up: %v; the files that settle are not committed until "+
					"the settings are put right", err)),
			})
		} else {
			s.committer = committer
		}
	}
	if a.pushesFollow() {
		p.push = notTried(CheckPush, "not tried, because the first scan is running")
		pusher, err := a.NewPusher(push.Options{
			Layout: l, URL: done.options.URL, Branch: done.made.Branch, Git: done.options.Git, Fence: a.fence,
			// The commits of the checkout are sent as commits of the repository, by the author of the agent's commits.
			Path: done.options.Path, Author: a.commitIdentity(),
			// What the scan commits is what a push may send (docs/adr/0053).
			Filter: filter,
			// The commits go to a branch of the agent's own, for a Treebind that makes pull requests (docs/adr/0082).
			OwnBranch: a.Config.PullRequestBranch,
		})
		if err != nil {
			// A wrong setting is a failed check, and the scans, the commits and the pulls go on: the commits stay on
			// the volume for a pod that has the settings put right.
			s.reportPush(preflight.Result{
				Check: CheckPush, Outcome: preflight.Failed, Reason: push.ReasonPushFailed,
				Message: shortened(fmt.Sprintf("the push cannot be set up: %v; the commits stay on the volume until the settings are put right", err)),
			})
		} else {
			s.pusher, s.pushPending = pusher, true
			s.pulls = s.makePullRequests(done)
		}
	}
	if a.NewWatcher != nil && !s.noEvents {
		made, watchErr := a.NewWatcher(watch.Options{Root: l.WorkTree, Skip: filter.SkipsDir})
		if watchErr != nil {
			s.watchErr = watchErr
		} else {
			s.watcher = made
		}
	}
	s.tellLocalChanges()
	a.publish(p)
	return s
}

// wake is where the events of the file system come from, or nil.
func (s *scans) wake() <-chan struct{} {
	if s.watcher == nil {
		return nil
	}
	return s.watcher.Events()
}

// close stops the watcher.
func (s *scans) close() {
	if s.watcher != nil {
		_ = s.watcher.Close()
	}
}

// Where slow scans come less often, the next one waits scanBackoff times the length of the longest of the last
// scansRemembered, in the steps of scanSteps times the interval: 30 seconds, 1, 2 or 5 minutes.
const (
	scanBackoff     = 20
	scansRemembered = 5
)

var scanSteps = [...]time.Duration{1, 2, 4, 10}

// timed takes how long a scan took, sets how long to wait after it, and says it in the report.
func (s *scans) timed(took time.Duration) {
	if s.backoff {
		s.took = append(s.took, took)
		if len(s.took) > scansRemembered {
			s.took = s.took[1:]
		}
		want := scanBackoff * slices.Max(s.took)
		for _, times := range scanSteps {
			if s.wait = times * s.interval; s.wait >= want {
				break
			}
		}
	}
	s.tellLocalChanges()
}

// nextWait is how long the loop waits after a scan for the next one.
func (s *scans) nextWait() time.Duration { return s.wait }

// tellLocalChanges puts how the changes on the volume are found in what the report says next.
func (s *scans) tellLocalChanges() {
	events := status.EventsThisNodeOnly
	switch {
	case s.watcher == nil:
		events = status.EventsNone
	case s.coversAll:
		events = status.EventsAll
	}
	s.p.localChanges = &status.LocalChanges{ScanIntervalSeconds: int64(s.wait / time.Second), FileEvents: events}
}

// loopTime is the time of the clock of the loop, by which a scan is timed.
func (a *agent) loopTime() time.Time {
	if clock, ok := a.SyncClock.(syncloop.WallClock); ok {
		return clock.Now()
	}
	return time.Now()
}

// once makes one scan at the time now, puts what came of it in the report, and says how long until a change
// that it found settles, which is when the loop is to scan again if that is soonest. It reports nothing of a
// scan that was cut short by a stop.
func (s *scans) once(ctx context.Context, now time.Time) time.Duration {
	// The walk of the directories for the watches that they lack is code between Git commands.
	s.a.working()
	if s.watcher != nil && (s.refreshedAt.IsZero() || now.Sub(s.refreshedAt) >= s.interval) {
		// What a rename of a directory can do to a watch is put right once in a scan interval, which is as late
		// as a missed event is found. A scan that an event called for does not walk every directory: that
		// would be done as often as the files change.
		s.watcher.Refresh()
		s.refreshedAt = now
	}
	result, err := s.scanner.Scan(ctx)
	if ctx.Err() != nil {
		return 0
	}
	s.timed(s.a.loopTime().Sub(now))
	if err != nil {
		reason := scan.ReasonScanFailed
		if failure, ok := errors.AsType[*scan.Error](err); ok {
			reason = failure.Reason
		}
		// A failed check is where a person looks, and it says that there are no events as well.
		s.report(preflight.Result{Check: CheckChanges, Outcome: preflight.Failed, Reason: reason, Message: shortened(err.Error() + s.watchNote())})
		return 0
	}
	seen := s.tracker.Observe(now, result.Changes)
	s.out.scanned(result, now)
	s.scannedAt = now
	s.p.leftOut = s.out.report(now)
	s.report(preflight.Result{Check: CheckChanges, Outcome: preflight.Passed, Message: shortened(s.message(result, seen))})
	// What the last commit says of files that waited or were left out is said while they do, and not after.
	s.refreshCommit(result)
	// Only the commit of this scan can ask for the next one to be soon: what an earlier one left is waiting by now.
	s.again = false
	committed := false
	if len(seen.Settled) > 0 {
		committed = s.commitSettled(ctx, seen.Settled)
	} else {
		if len(result.Changes) == 0 {
			s.forgetFailedCommit()
		}
		s.endWait()
	}
	// The push is of what the turn committed, in the same turn, and never beside a pull (docs/adr/0024).
	s.pushStep(ctx, now, committed)
	s.pullRequestStep(ctx, now)
	next := seen.Next
	if due := s.pullRequestAfter.Sub(now); s.pullRequestPending && due > 0 && (next == 0 || due < next) {
		next = due
	}
	if due := s.pushDue().Sub(now); s.pushPending && due > 0 && (next == 0 || due < next) {
		// A push that was refused is tried at the scan after its wait, which a long wait of the scans would pass.
		next = due
	}
	if s.again && (next == 0 || next > scanSoon) {
		// The loop does not scan sooner than the gap after the end of a scan, whatever this says.
		return scanSoon
	}
	return next
}

// scanSoon is the time to the next scan that a commit asks for, for files that are to settle again or that it had no
// place for. It is any time that is not zero.
const scanSoon = time.Millisecond

// pushSoon says that a resolution made a commit that waits for a push, and that the wait of a push that was refused is
// over: the refusal was for a repository that had moved, which is what the resolution put right. It is called in the
// turn of the pull, and the push is of the next scan, which is never beside the pull.
func (s *scans) pushSoon() {
	if s.pusher == nil {
		return
	}
	s.pushPending, s.pushFailedAt, s.pushFailures = true, time.Time{}, 0
	// Not at the end of a wait that slow scans made long.
	select {
	case s.soon <- struct{}{}:
	default:
	}
}

// pushDue is the time from which a push may be tried: the zero time, which is at once, or a wait after the try that failed
// last. The wait is worked out from the floor as it is now (pullInterval), so that a floor that falls is not waited out.
func (s *scans) pushDue() time.Time {
	if s.pushFailedAt.IsZero() {
		return time.Time{}
	}
	return s.pushFailedAt.Add(syncloop.Next(s.a.pullInterval(), syncloop.DefaultMaxWait, s.pushFailures, s.pushDraw))
}

// pushStep pushes the commits of the checkout when some may wait and the wait after a failed try is over, and puts
// what came of it in the Push check. It reports nothing of a push that was cut short by a stop. A try that failed
// is tried again after the wait of a failed pull when the repository did not answer, and after the interval
// when it answered and refused, which a person puts right (docs/adr/0024). The first push that worked makes the
// agent ready.
func (s *scans) pushStep(ctx context.Context, now time.Time, committed bool) {
	if s.pusher == nil {
		return
	}
	if committed {
		s.pushPending = true
	}
	if !s.pushPending || now.Before(s.pushDue()) {
		return
	}
	result, err := s.pusher.Push(ctx)
	if ctx.Err() != nil {
		return
	}
	// What the calls of the push said of the Git host goes into the report with the result of the push.
	s.a.lookAtHost(ctx, s.p)
	checked, reason := pushResult(result, err)
	s.a.agreedByPush(s.p, result, err)
	s.reportPush(checked)
	if err != nil {
		if backsOffPush(reason) {
			s.pushFailures++
		} else {
			s.pushFailures = 0
		}
		s.pushFailedAt, s.pushDraw = now, s.a.draw()
		return
	}
	s.pushPending, s.pushFailures, s.pushFailedAt = false, 0, time.Time{}
	if result.OwnBranch && s.pulls != nil && (result.Outcome == push.Pushed || result.Outcome == push.NothingToPush) {
		// The commits are on the own branch, and the pull request of it is made or looked for next.
		s.pullRequestPending, s.pullRequestHead, s.pullRequestAfter, s.pullRequestFailures = true, result.To, time.Time{}, 0
		s.pullRequestIdle = false
	}
	// The report holds the push before the probe says that the agent is ready.
	if result.Outcome == push.Pushed {
		s.a.becomeReady("the first push worked, and the agent reports itself ready")
	}
}

// pullRequestStep makes the pull request of the own branch after a push to it, tries again after a wait when that did not work, and
// otherwise asks the step to look at an open one, which it does only now and then. It reports nothing when nothing was done.
func (s *scans) pullRequestStep(ctx context.Context, now time.Time) {
	pulls := s.pulls
	if pulls == nil {
		return
	}
	if s.pullRequestPending {
		if now.Before(s.pullRequestAfter) {
			return
		}
		got, err := pulls.AfterPush(ctx, s.pullRequestHead, s.sameChange())
		if ctx.Err() != nil {
			return
		}
		checked, reason := pullRequestResult(got, err)
		s.reportPullRequest(checked)
		if err != nil {
			if backsOffPush(reason) {
				s.pullRequestFailures++
			} else {
				s.pullRequestFailures = 0
			}
			s.pullRequestAfter = now.Add(syncloop.Next(s.a.Config.SyncInterval, syncloop.DefaultMaxWait, s.pullRequestFailures, s.a.draw()))
			return
		}
		s.pullRequestPending, s.pullRequestFailures, s.pullRequestAfter = false, 0, time.Time{}
		return
	}
	if s.pullRequestIdle {
		return
	}
	got, looked, err := pulls.Look(ctx)
	if ctx.Err() != nil || !looked {
		return
	}
	checked, _ := pullRequestResult(got, err)
	s.reportPullRequest(checked)
}

// makePullRequests is what the scans call the pull requests with: the one that the agent was given, or, for a Treebind that makes
// them, the one that the settings make once the checkout says which branch it follows. A Treebind that makes none has none, and one
// whose step cannot be made says so in the check, and its commits are pushed to the branch all the same.
func (s *scans) makePullRequests(done checkedOut) PullRequests {
	switch {
	case s.a.PullRequests != nil:
		return s.a.PullRequests
	case s.a.Config.PullRequestBranch == "":
		return nil
	}
	pulls, err := s.a.makePullRequests(done.made.Branch, done.options.Git.TokenSource)
	if err != nil {
		s.reportPullRequest(preflight.Result{
			Check: CheckPullRequest, Outcome: preflight.Failed, Reason: push.ReasonPushFailed,
			Message: shortened(fmt.Sprintf("the pull request cannot be set up: %v; the commits are pushed to the branch %s, and no pull "+
				"request is made until the settings are put right", err, s.a.Config.PullRequestBranch)),
		})
		return nil
	}
	return pulls
}

// nothingWaits is called in the turn of a pull that saw the volume and the followed branch agree, so that no commit of the volume waits to
// be merged: what the check says of a pull request is about a change that is not waiting any more, as of one that a person merged, or
// closed and then took the change out of the volume or out of the branch. Synced and Ready follow the check, so it says that nothing
// waits, instead of staying open or closed until a push or a restart. A check that is not yet tried, or that says the pull request was
// merged, is left as it is.
func (s *scans) nothingWaits() {
	if s.pulls == nil {
		return
	}
	said := s.p.pullRequest
	waited := said != nil && (said.Outcome == preflight.Failed || said.Reason == pullrequest.ReasonPullRequestOpen)
	s.pullRequestPending, s.pullRequestIdle = false, true
	if waited {
		s.reportPullRequest(preflight.Result{
			Check: CheckPullRequest, Outcome: preflight.Passed,
			Message: "no pull request waits: the volume and the followed branch agree",
		})
	}
}

// sameChange is the comparison of the pusher of whether two heads carry the same change, which is what makes a pull request that a
// person closed stay closed when the commits are made again with other names, or nil for a pusher that has none.
func (s *scans) sameChange() pullrequest.SameChange {
	if comparing, ok := s.pusher.(interface {
		SameChange(ctx context.Context, closedHead, head string) (bool, error)
	}); ok {
		return comparing.SameChange
	}
	return nil
}

// reportPullRequest puts the result of the pull request in the report and in the log, which has a line when what it says changes.
func (s *scans) reportPullRequest(result preflight.Result) {
	s.p.pullRequest = &result
	s.a.publish(s.p)
	s.loggedPullRequest = s.a.logChanges("pull request", []preflight.Result{result}, s.loggedPullRequest)
}

// pullRequestResult turns what the step found, or why it could not, into the result of the check, and says the reason of a failure.
// A pull request that is open passes, with the reason that says so; one that a person closed with no merge fails, because the commits
// wait for a person; one that was merged passes with nothing to say, which the pull of the next turn takes in.
func pullRequestResult(got pullrequest.Status, err error) (preflight.Result, string) {
	if err != nil {
		reason := pullrequest.ReasonPushFailed
		if failure, ok := errors.AsType[*pullrequest.Error](err); ok {
			reason = failure.Reason
		}
		return preflight.Result{Check: CheckPullRequest, Outcome: preflight.Failed, Reason: reason, Message: shortened(err.Error())}, reason
	}
	pr := got.PullRequest
	switch pr.State {
	case pullrequest.Closed:
		return preflight.Result{Check: CheckPullRequest, Outcome: preflight.Failed, Reason: pullrequest.ReasonPullRequestClosed, Message: shortened(fmt.Sprintf(
				"pull request #%d was closed with no merge: %s. The agent opens no other for the same change, and a change of a file opens one",
				pr.Number, pr.URL))},
			pullrequest.ReasonPullRequestClosed
	case pullrequest.Merged:
		return preflight.Result{Check: CheckPullRequest, Outcome: preflight.Passed, Message: shortened(fmt.Sprintf("pull request #%d was merged: %s", pr.Number, pr.URL))}, ""
	}
	message := fmt.Sprintf("pull request #%d is open: %s", pr.Number, pr.URL)
	if got.Opened {
		message = fmt.Sprintf("opened pull request #%d: %s", pr.Number, pr.URL)
	}
	return preflight.Result{Check: CheckPullRequest, Outcome: preflight.Passed, Reason: pullrequest.ReasonPullRequestOpen, Message: shortened(message)}, ""
}

// reportPush puts the result of a push in the report and in the log, which has a line when what it says changes and
// not at every try that fails in the same way.
func (s *scans) reportPush(result preflight.Result) {
	s.p.push = &result
	s.a.publish(s.p)
	s.loggedPush = s.a.logChanges("push", []preflight.Result{result}, s.loggedPush)
}

// pushResult turns what a push did, or why it could not, into the result of the check, and says the reason of a
// failure.
func pushResult(result push.Result, err error) (preflight.Result, string) {
	if err != nil {
		reason := push.ReasonPushFailed
		if failure, ok := errors.AsType[*push.Error](err); ok {
			reason = failure.Reason
		}
		return preflight.Result{Check: CheckPush, Outcome: preflight.Failed, Reason: reason, Message: shortened(err.Error())}, reason
	}
	checked := preflight.Result{Check: CheckPush, Outcome: preflight.Passed}
	switch {
	case result.Outcome == push.Pushed && result.Replaced:
		checked.Message = fmt.Sprintf("replaced the branch %s with %s: it was at %s, and is now at %s",
			result.Branch, plural(result.Commits, "commit", "commits"), shownOf(result.FromSource, result.From), shownOf(result.ToSource, result.To))
	case result.Outcome == push.Pushed && result.From == "":
		checked.Message = fmt.Sprintf("pushed %s to the new branch %s, which is now at %s",
			plural(result.Commits, "commit", "commits"), result.Branch, shownOf(result.ToSource, result.To))
	case result.Outcome == push.Pushed:
		checked.Message = fmt.Sprintf("pushed %s to the branch %s: %s..%s",
			plural(result.Commits, "commit", "commits"), result.Branch, shownOf(result.FromSource, result.From), shownOf(result.ToSource, result.To))
	default:
		checked.Message = "nothing to push: the repository has every commit of the checkout"
	}
	if result.Warning != "" {
		checked.Message += "; " + result.Warning
	}
	return checked, ""
}

// backsOffPush says whether a push that failed for the reason is followed by a longer wait. It is the case when the
// push did not get an answer, or the agent could not use its volume: asking again sooner is of no use, and asking a
// host that fails again and again is what R-19 is about. It is not the case when the repository answered and
// refused, or has moved: that is for a person, and the next try finds it at once when they have, and costs one
// push. A host that did not let the agent in waits as one that did not answer (docs/adr/0049), and so does a push that a full
// volume or a quota refused, which is the volume that could not be used: a push is never held back beforehand for room, so
// the only InsufficientSpace of a push is a write that was refused (docs/adr/0051). A host whose key ssh does not
// accept waits the same way (docs/adr/0056).
func backsOffPush(reason string) bool {
	switch reason {
	case push.ReasonPushFailed, push.ReasonAuthenticationFailed, push.ReasonHostKeyMismatch, push.ReasonHostKeyUnknown,
		push.ReasonCertificateNotTrusted, push.ReasonInsufficientSpace, push.ReasonSigningFailed:
		return true
	}
	return false
}

// forgetFailedCommit takes a commit that failed out of the report once the scans find no change at all: the files
// that could not be committed were put back or are gone, and the failure says nothing about what is there. A
// commit that passed stays, because it says what was committed last. A committer that could not be made stays
// failed too, because that is about the settings and not about the files.
func (s *scans) forgetFailedCommit() {
	if s.committer == nil || s.p.commit == nil || s.p.commit.Outcome != preflight.Failed {
		return
	}
	s.p.commit = notTried(CheckCommit, commitNotSettled)
	s.a.publish(s.p)
	// The same failure that comes back is a new line of the log.
	s.loggedCommit = nil
}

// endWait takes the wait for an update that was cut off out of the Commit check once its journal is gone, at a scan that
// commits nothing, so that the check does not say that the commits wait for a pull that has put the update right. A scan
// that finds files settled asks the committer, which says whether they still wait. It is one stat, and only while the
// check says that the commits wait.
func (s *scans) endWait() {
	if !s.waiting {
		return
	}
	if cut, err := pull.UpdateCutOff(s.layout); err != nil || cut {
		return
	}
	s.waiting = false
	s.p.commit = notTried(CheckCommit, commitNotSettled)
	s.a.publish(s.p)
	// An update that is cut off again is a new line of the log.
	s.loggedCommit = nil
}

// commitSettled commits the files that have settled, and puts what came of it in the Commit check. A commit
// that fails is tried again at the next scan, because the files are still there. It reports nothing of a commit
// that was cut short by a stop.
func (s *scans) commitSettled(ctx context.Context, settled []scan.Change) (committed bool) {
	if s.committer == nil {
		return false
	}
	// A Git command that was stopped in the middle of a write leaves a lock file that fails every command after
	// it. The writer lock is held and no command runs, so what is there is stale (docs/adr/0028).
	cleared, err := clearLockFiles(ctx, s.layout.GitDir, s.a.fence)
	var result commit.Result
	if err == nil {
		if err = s.beforeCommit(ctx, settled); err == nil {
			result, err = s.committer.Commit(ctx, settled)
		}
	} else if diskspace.Exhausted(err) {
		// A full volume that refused the check of the writer lock, or the removal, is a want of room as in the commit itself.
		err = &commit.Error{Reason: commit.ReasonInsufficientSpace, Message: err.Error(), Err: err}
	}
	if ctx.Err() != nil {
		return false
	}
	s.waiting = err == nil && result.Outcome == commit.Deferred
	// A file that was not what it had settled as waits for the whole of its quiet period once more.
	s.tracker.Restart(result.Unsettled...)
	checked := commitResult(result, err, cleared)
	if failure, ok := errors.AsType[*commit.Error](err); ok && (failure.Reason == commit.ReasonInsufficientSpace || git.KilledForMemory(err)) {
		// What a Git that was stopped left among the objects can be what keeps the volume full, and nothing else would remove it.
		checked.Message = tidied(ctx, s.layout.GitDir, s.a.fence, checked.Message)
	}
	if err == nil {
		s.out.committed(settled, result)
		s.p.leftOut = s.out.report(s.scannedAt)
	}
	s.reportCommit(checked)
	if err == nil && notedOf(result).any() {
		s.last = &lastCommit{result: result, cleared: cleared}
	}
	// A file that is to settle again is seen again at the next scan, and its quiet period begins there. The files that a
	// commit had no place for have settled, and are for the next, which is soon while commits are made.
	s.again = len(result.Unsettled) > 0 || result.Rest > 0 && err == nil && result.Outcome == commit.Committed
	return err == nil && result.Outcome == commit.Committed
}

// beforeCommit runs the hooks of BeforeCommit with the files that are about to be committed. A hook that fails stops the commit,
// which is a failed Commit check, with the reason that a failure that is not the commit's has (CommitFailed), and the files are
// handed over again at the next scan.
func (s *scans) beforeCommit(ctx context.Context, settled []scan.Change) error {
	if !s.a.Hooks.Has(hook.BeforeCommit) {
		return nil
	}
	changed := make([]string, len(settled))
	for i, change := range settled {
		changed[i] = change.Path
	}
	s.a.working()
	return s.a.Hooks.Run(ctx, hook.Event{Point: hook.BeforeCommit, Dir: s.layout.WorkTree, Paths: changed})
}

// lastCommit is what the Commit check says, while it names files that waited or were left out.
type lastCommit struct {
	result  commit.Result
	cleared []string
}

// refreshCommit takes from the Commit check the files that it names and that a scan does not find any more: a file that
// waited and is not a change now, and a database that is not in use now. What the check says of the commit itself stays.
func (s *scans) refreshCommit(found scan.Result) {
	if s.last == nil {
		return
	}
	waiting := make(map[string]bool, len(found.Changes))
	for _, change := range found.Changes {
		waiting[change.Path] = true
	}
	unsettled := slices.DeleteFunc(slices.Clone(s.last.result.Unsettled), func(p string) bool { return !waiting[p] })
	forDatabase := slices.DeleteFunc(slices.Clone(s.last.result.LeftForDatabase), func(p string) bool {
		return !slices.ContainsFunc(found.InUse, func(d scan.Database) bool {
			return p == d.Path || strings.HasPrefix(p, d.Path+"-")
		})
	})
	unreadable := slices.DeleteFunc(slices.Clone(s.last.result.Unreadable), func(p string) bool { return !waiting[p] })
	secrets := slices.DeleteFunc(slices.Clone(s.last.result.Secrets), func(secret commit.Secret) bool { return !waiting[secret.Path] })
	large := slices.DeleteFunc(slices.Clone(s.last.result.Large), func(file commit.LargeFile) bool { return !waiting[file.Path] })
	left := slices.DeleteFunc(slices.Clone(s.last.result.Left), func(p string) bool { return !waiting[p] })
	blocked := slices.DeleteFunc(slices.Clone(s.last.result.Blocked), func(b commit.Blocked) bool { return !waiting[b.Path] })
	still := noted{unsettled, forDatabase, unreadable, left, blocked, secrets, large}
	checked := commitResultNoting(s.last.result, nil, s.last.cleared, still)
	if s.p.commit != nil && *s.p.commit != checked {
		s.putCommit(checked)
	}
	if !still.any() {
		s.last = nil
	}
}

// reportCommit puts the result of a commit in the report and in the log, which has a line when what it says
// changes and not at every scan that fails in the same way.
func (s *scans) reportCommit(result preflight.Result) {
	s.last = nil
	s.putCommit(result)
}

func (s *scans) putCommit(result preflight.Result) {
	s.p.commit = &result
	s.a.publish(s.p)
	s.loggedCommit = s.a.logChanges("commit", []preflight.Result{result}, s.loggedCommit)
}

// commitResult turns what a commit did, or why it could not, into the result of the check, with the lock files
// that were removed before it.
func commitResult(result commit.Result, err error, cleared []string) preflight.Result {
	return commitResultNoting(result, err, cleared, notedOf(result))
}

// noted are the files of a commit that the Commit check names for as long as they are changes: those that wait to settle
// again, are left out for a database, may not be read, were not committed with the others, hold what looks like a secret, or are
// larger than the limit.
type noted struct {
	unsettled, forDatabase, unreadable, left []string
	blocked                                  []commit.Blocked
	secrets                                  []commit.Secret
	large                                    []commit.LargeFile
}

func notedOf(r commit.Result) noted {
	return noted{r.Unsettled, r.LeftForDatabase, r.Unreadable, r.Left, r.Blocked, r.Secrets, r.Large}
}

// any reports whether there is a file. The blocked ones are among the ones that are left.
func (n noted) any() bool {
	return len(n.unsettled)+len(n.forDatabase)+len(n.unreadable)+len(n.left)+len(n.secrets)+len(n.large) > 0
}

// commitResultNoting is commitResult that names the files that are given as noted, which are the files of the result, and
// fewer when some of them are not waiting or left out any more.
func commitResultNoting(result commit.Result, err error, cleared []string, n noted) preflight.Result {
	unsettled, forDatabase, unreadable := n.unsettled, n.forDatabase, n.unreadable
	checked := preflight.Result{Check: CheckCommit, Outcome: preflight.Passed}
	switch {
	case err != nil:
		reason := commit.ReasonCommitFailed
		if failure, ok := errors.AsType[*commit.Error](err); ok {
			reason = failure.Reason
		}
		checked = preflight.Result{Check: CheckCommit, Outcome: preflight.Failed, Reason: reason, Message: shortened(err.Error())}
	case result.Outcome == commit.Deferred:
		// Not a failure and no reason of its own: a commit that waits, as one does before a file settles. What is wrong,
		// when the wait does not end, is the pull's, and its check says it with its own reason.
		checked = *notTried(CheckCommit, commitWaitsForRepair)
	default:
		switch result.Outcome {
		case commit.Committed:
			checked.Message = fmt.Sprintf("committed %s as %s", plural(result.Files, "file", "files"), shortOf(result.Commit))
		default:
			checked.Message = "the files that had settled came to nothing to commit: they were changed back, or are gone"
			if notedOf(result).any() || result.Rest > 0 {
				checked.Message = "nothing was committed"
			}
		}
		if note := secretNote(n.secrets); note != "" {
			checked.Message += "; " + note
		}
		if note := largeNote(n.large, result.LargeLimit); note != "" {
			checked.Message += "; " + note
		}
		if note := notScannedNote(result.NotScanned); note != "" {
			checked.Message += "; " + note
		}
		if note := unsettledNote(unsettled); note != "" {
			checked.Message += "; " + note
		}
		if note := databaseNote(forDatabase); note != "" {
			checked.Message += "; " + note
		}
		if note := unreadableNote(unreadable); note != "" {
			checked.Message += "; " + note
		}
		if result.Warning != "" {
			checked.Message += "; " + result.Warning
		}
		if note := leftNote(notBlocked(n.left, n.blocked)); note != "" {
			checked.Message += "; " + note
		}
		if note := blockedNote(n.blocked); note != "" {
			checked.Message += "; " + note
		}
		if result.Rest == 1 {
			checked.Message += "; 1 more file that had settled is for the next commits"
		} else if result.Rest > 1 {
			checked.Message += fmt.Sprintf("; %d more files that had settled are for the next commits", result.Rest)
		}
		if result.Gone > 0 {
			if result.Gone == 1 {
				checked.Message += "; 1 file that had settled was gone before it could be committed"
			} else {
				checked.Message += fmt.Sprintf("; %d files that had settled were gone before they could be committed", result.Gone)
			}
		}
	}
	if note := clearedNote(cleared); note != "" {
		checked.Message += "; " + note
	}
	return checked
}

// secretNote says which of the files that had settled hold what looks like a secret and are left out, with the rules that
// found it, or nothing when none does. It never says what was found (docs/adr/0055).
func secretNote(secrets []commit.Secret) string {
	if len(secrets) == 0 {
		return ""
	}
	files := make([]string, len(secrets))
	for i, secret := range secrets {
		files[i] = fmt.Sprintf("%s (%s)", secret.Path, strings.Join(secret.Rules, ", "))
	}
	verb := "hold what looks like a secret and are not committed"
	if len(secrets) == 1 {
		verb = "holds what looks like a secret and is not committed"
	}
	return fmt.Sprintf("%s that had settled %s: %s", plural(len(secrets), "file", "files"), verb, firstOf(files))
}

// largeNote says which of the files that had settled are larger than the limit and are left out, with their sizes, or nothing
// when none is (docs/adr/0073).
func largeNote(large []commit.LargeFile, limit int64) string {
	if len(large) == 0 {
		return ""
	}
	files := make([]string, len(large))
	for i, file := range large {
		// Rounded up, so that a file one byte above the limit does not show as the limit.
		files[i] = fmt.Sprintf("%s (%.1f MiB)", file.Path, math.Ceil(float64(file.Size)*10/(1<<20))/10)
	}
	verb := "are larger than"
	rest := "and are not committed"
	if len(large) == 1 {
		verb, rest = "is larger than", "and is not committed"
	}
	return fmt.Sprintf("%s that had settled %s %s %s: %s", plural(len(large), "file", "files"), verb, commit.SizeText(limit), rest, firstOf(files))
}

// notScannedNote says which files of the commit were committed without a scan for secrets, for their size.
func notScannedNote(files []string) string {
	if len(files) == 0 {
		return ""
	}
	verb := "are committed without a scan for secrets, because they are"
	if len(files) == 1 {
		verb = "is committed without a scan for secrets, because it is"
	}
	return fmt.Sprintf("%s %s larger than %s: %s", plural(len(files), "file", "files"), verb, commit.SizeText(commit.MaxScanned), firstOf(files))
}

// unsettledNote says which of the files that had settled were not committed because they had changed since, or
// nothing when all were.
func unsettledNote(files []string) string {
	switch len(files) {
	case 0:
		return ""
	case 1:
		return "1 file that had settled changed before it could be committed and waits to settle again: " + files[0]
	}
	return fmt.Sprintf("%d files that had settled changed before they could be committed and wait to settle again: %s",
		len(files), firstOf(files))
}

// databaseNote says which of the files that had settled were left out because of a SQLite database that is in use, which
// is not a change of the files, or nothing when there are none.
func databaseNote(files []string) string {
	switch len(files) {
	case 0:
		return ""
	case 1:
		return "1 file that had settled was left out because of a SQLite database that is in use: " + files[0]
	}
	return fmt.Sprintf("%d files that had settled were left out because of a SQLite database that is in use: %s",
		len(files), firstOf(files))
}

// unreadableNote says which of the files that had settled the agent may not read, or nothing when it may read all.
func unreadableNote(files []string) string {
	if len(files) == 0 {
		return ""
	}
	verb := "cannot be read by the agent and are not committed"
	if len(files) == 1 {
		verb = "cannot be read by the agent and is not committed"
	}
	return fmt.Sprintf("%s that had settled %s: %s", plural(len(files), "file", "files"), verb, firstOf(files))
}

// blockedNote says what keeps a given file out of the commits, or nothing when nothing does. Such a file is not
// committed while the repository holds the other: its commit would remove it, and the push refuses that (docs/adr/0053).
func blockedNote(blocked []commit.Blocked) string {
	if len(blocked) == 0 {
		return ""
	}
	files := make([]string, len(blocked))
	for i, b := range blocked {
		files[i] = fmt.Sprintf("%s (%s)", b.Path, b.By)
	}
	return "not committed while the repository holds a file under the same name that the Treebind does not sync: " + firstOf(files)
}

// notBlocked are the files of left that blockedNote does not account for: neither a blocked file, nor one below its name,
// which no retry commits while the block lasts.
func notBlocked(left []string, blocked []commit.Blocked) []string {
	return slices.DeleteFunc(slices.Clone(left), func(p string) bool {
		return slices.ContainsFunc(blocked, func(b commit.Blocked) bool {
			return p == b.Path || strings.HasPrefix(p, b.Path+"/")
		})
	})
}

// leftNote says which of the files that had settled could not be staged without paths that were not given, or nothing
// when all could.
func leftNote(files []string) string {
	if len(files) == 0 {
		return ""
	}
	verb := "were not committed with the others and are tried again"
	if len(files) == 1 {
		verb = "was not committed with the others and is tried again"
	}
	return fmt.Sprintf("%s that had settled %s at the next scan: %s", plural(len(files), "file", "files"), verb, firstOf(files))
}

// firstOf names the first few of the paths of a list, and says how many more there are.
func firstOf(list []string) string {
	const most = 3
	if len(list) <= most {
		return strings.Join(list, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(list[:most], ", "), len(list)-most)
}

// report puts the result of a scan in the report and in the log, which has a line when what it says changes
// and not at every scan.
func (s *scans) report(result preflight.Result) {
	s.p.changes = &result
	s.a.publish(s.p)
	s.logged = s.a.logChanges("scan", []preflight.Result{result}, s.logged)
}

// message says what a scan found, without any time of a scan in it, so that a scan that finds the same again is not a new
// line of the log. The only time that it has is how long the scans wait, which watchNote says where there is no watcher, and
// which is one of four.
func (s *scans) message(result scan.Result, seen settle.Observation) string {
	var text string
	if len(result.Changes) == 0 {
		text = "no local changes"
	} else {
		text = fmt.Sprintf("%s changed on the volume: %d settled, %d waiting for their quiet period",
			plural(len(result.Changes), "file", "files"), len(seen.Settled), len(seen.Waiting))
	}
	if len(result.Left) > 0 {
		reasons := make([]string, 0, len(result.Left))
		for reason := range result.Left {
			reasons = append(reasons, string(reason))
		}
		slices.Sort(reasons)
		for i, reason := range reasons {
			reasons[i] = fmt.Sprintf("%s %d", reason, result.Left[paths.Reason(reason)])
		}
		text += "; left out: " + strings.Join(reasons, ", ")
	}
	// A database in use is named, because its data is not in the repository while it is.
	if len(result.InUse) > 0 {
		databases := make([]string, len(result.InUse))
		for i, database := range result.InUse {
			databases[i] = fmt.Sprintf("%s (%s is not empty)", database.Path, database.Beside)
		}
		text += "; the changes of a database that is in use are not committed: " + firstOf(databases)
	}
	return text + s.watchNote()
}

// watchNote says what the events cannot do, when there is something they cannot. The count of the
// directories that are watched is not in it, because it changes with every directory.
func (s *scans) watchNote() string {
	if s.watcher == nil {
		note := "; no events of the file system"
		if s.noEvents {
			note = "; the volume delivers no file events"
		}
		if s.watchErr != nil {
			note += fmt.Sprintf(" (%v)", s.watchErr)
		}
		return note + fmt.Sprintf(", so a scan every %s finds the changes", s.wait)
	}
	var note string
	stats := s.watcher.Stats()
	if stats.Unwatched > 0 {
		note += fmt.Sprintf("; %s cannot be watched (%s), and the scan finds the changes in them", plural(stats.Unwatched, "directory", "directories"), stats.Reason)
	}
	if stats.Lost > 0 {
		note += "; events were lost, and a scan followed"
	}
	return note
}

// plural is a count and a noun, in the plural when the count is not one.
func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// maxFileBytes is the size above which the committer leaves a file out, as the spec says: zero, which is no limit, when the
// limit is disabled or the settings give none.
func (a *agent) maxFileBytes() int64 {
	if a.Config.LargeFiles == config.LargeFilesDisabled {
		return 0
	}
	return int64(a.Config.MaxFileMiB) << 20
}

// secretScanner is what scans the commits for secrets, as the spec says: nil when it is disabled.
func (a *agent) secretScanner() (*secretscan.Scanner, error) {
	if a.Config.SecretScan == config.SecretScanDisabled {
		return nil, nil
	}
	return secretscan.New(secretscan.Options{})
}
