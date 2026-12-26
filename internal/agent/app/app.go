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

// Package app runs the agent: it serves the status endpoint and the probes, it
// checks the volume until the checks pass, takes the writer lock of the volume,
// makes the checkout of the repository or opens the one that is there, and then
// pulls the commits that the repository gains, every interval, for as long as it runs. It says it is
// ready once a pull has ended well, and stays ready for as long as it runs (docs/adr/0030).
//
// A failed check does not end the agent. It stays up, says what failed in its
// report, and checks again, so the operator can read the failure and the failure
// goes away when the volume is put right (docs/adr/0009 and 0011). The checkout is
// the same: a repository that cannot be reached, or a directory that is not empty,
// is reported and tried again, and the agent carries on once it is put right
// (docs/adr/0017). The writer lock is taken before anything writes, and an agent that
// loses it stops with ErrLockLost (docs/adr/0023). A pull that fails is reported and
// the loop goes on (docs/adr/0024).
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/treebind/treebind/internal/agent/checkout"
	"github.com/treebind/treebind/internal/agent/commit"
	"github.com/treebind/treebind/internal/agent/config"
	"github.com/treebind/treebind/internal/agent/diskspace"
	"github.com/treebind/treebind/internal/agent/git"
	"github.com/treebind/treebind/internal/agent/githubapp"
	"github.com/treebind/treebind/internal/agent/heartbeat"
	"github.com/treebind/treebind/internal/agent/hook"
	"github.com/treebind/treebind/internal/agent/layout"
	"github.com/treebind/treebind/internal/agent/lock"
	"github.com/treebind/treebind/internal/agent/maintain"
	"github.com/treebind/treebind/internal/agent/pace"
	"github.com/treebind/treebind/internal/agent/preflight"
	"github.com/treebind/treebind/internal/agent/pull"
	"github.com/treebind/treebind/internal/agent/pullrequest"
	"github.com/treebind/treebind/internal/agent/push"
	"github.com/treebind/treebind/internal/agent/reach"
	"github.com/treebind/treebind/internal/agent/scan"
	"github.com/treebind/treebind/internal/agent/status"
	"github.com/treebind/treebind/internal/agent/syncloop"
	"github.com/treebind/treebind/internal/agent/watch"
)

const (
	// DefaultRetryMin and DefaultRetryMax bound the wait between two runs of the
	// volume checks while one fails. The wait starts at the first and doubles at
	// every retry up to the second.
	DefaultRetryMin = 5 * time.Second
	DefaultRetryMax = time.Minute

	// refusedLogEvery is how often at most a refused request is logged. Anyone who
	// can reach the port can cause refusals.
	refusedLogEvery = 30 * time.Second

	// DefaultShutdownGrace is how long the requests that are being answered get when
	// the agent is told to stop.
	DefaultShutdownGrace = 5 * time.Second

	// DefaultWorkGrace is how long the work of the agent gets once the requests are
	// done: a volume check that is running, and the merge of an update, which has
	// pull.DefaultDrain to finish and then git.StopGrace to stop (docs/adr/0028), with
	// two seconds for the writer lock to be given up after it. The lock is given up only
	// once the work has ended, so a shorter wait would cut the merge off, kill Git in the
	// middle of the files and leave the lock to run out. With DefaultShutdownGrace the
	// stop takes at most 22 seconds, inside the 30 that Kubernetes gives the pod.
	DefaultWorkGrace = pull.DefaultDrain + git.StopGrace + 2*time.Second

	// maxReasonLog bounds the reason of a refusal that is logged.
	maxReasonLog = 200

	// CheckCheckout is the name of the check that says whether the checkout of the
	// repository is made. It is in the report after the checks of the volume.
	CheckCheckout = "Checkout"

	// shortCommit is how much of a commit id a message shows.
	shortCommit = 12

	// maxMessage is the most bytes of a message of the checkout that the report holds.
	maxMessage = 4096
)

// Options is what Run needs. Only Config and Verifier are required.
type Options struct {
	Config config.Config
	// Verifier decides which callers may read the report.
	Verifier status.Verifier
	// Preflight runs the volume checks on the mount path, for the sub path of the
	// Treebind. It defaults to preflight.Volume, with the name of the sync pod.
	Preflight func(ctx context.Context, path, subPath string) []preflight.Result
	// AcquireLock takes the writer lock of the volume, and waits for it while another agent holds
	// it. It is called once the volume checks pass and before anything is written, and the lock
	// is kept until the agent stops. It defaults to none, so that no lock is taken: the agent
	// starts with lock.Acquire.
	AcquireLock func(ctx context.Context, cfg lock.Config) (*lock.Lock, error)
	// LockTTL is how long another agent has to see no heartbeat before it takes the lock over.
	// DefaultLockTTL when it is zero. LockClock is the system clock when nil.
	LockTTL   time.Duration
	LockClock lock.Clock
	// Checkout makes the checkout of the repository, or opens the one that is there. It
	// is run once the volume checks pass, and again with a growing wait while it fails.
	// It defaults to none, so that nothing is fetched: the agent starts with checkout.Open.
	Checkout func(ctx context.Context, options checkout.Options) (checkout.Result, error)
	// NewPuller makes what pulls into the checkout, once the checkout is made, and the pulls go on
	// every Config.SyncInterval, or every floor that the operator gives when that is longer, until the agent stops. It defaults to none, so that nothing is pulled:
	// the agent starts with pull.New. Both sync directions only pull for now.
	NewPuller func(options pull.Options) (Puller, error)
	// NewScanner makes what scans the synced directory for local changes, once the checkout is made, for a
	// Treebind that syncs in both directions. The scans go on beside the pulls, in the same loop, until the
	// agent stops. It defaults to none, so that nothing is scanned: the agent starts with scan.New.
	NewScanner func(options scan.Options) (Scanner, error)
	// NewWatcher makes what tells the agent that the directory may have changed, so that it scans sooner than
	// its interval. It defaults to none, and the scans are then on their interval alone: the agent starts
	// with watch.New.
	NewWatcher func(options watch.Options) (Watcher, error)
	// NewCommitter makes what commits the changes that have settled, once the checkout is made, for a Treebind
	// that syncs in both directions and has a scanner. It is called with the author and the template of the
	// spec, and with the fence of the writer lock, and its commit is made in the scan that finds the changes
	// settled, and again at each scan while they are still there (docs/adr/0031). It defaults to none, so that
	// nothing is committed: the agent starts with commit.New.
	NewCommitter func(options commit.Options) (Committer, error)
	// PullRequests, when it is set, is what makes and looks at the pull request of the branch that the agent pushes to, for a Treebind
	// that makes pull requests (docs/adr/0082). It is called after a push to that branch, and with nothing to do most of the time while
	// a pull request is open. Nil means none: the agent pushes to the branch that it follows and makes no pull request.
	PullRequests PullRequests

	// NewPusher makes what pushes the commits of the checkout to the branch that it follows, once the checkout is
	// made, for a Treebind that syncs in both directions and has a scanner. The push is made in the scan turn,
	// after the commit, never beside a pull (docs/adr/0033). It is called with the fence of the writer lock and
	// the Runner options of the agent, so that a push tells the liveness probe how long it may take as any Git
	// command does. It defaults to none, so that nothing is pushed: the agent starts with push.New.
	NewPusher func(options push.Options) (Pusher, error)
	// NewMaintainer makes what packs the objects of the Git directory, once the checkout is made. It is asked after each pull
	// that passed whether the objects are due to be packed, and packs them in the turn of that pull, behind the fence of the
	// writer lock (docs/adr/0043). It defaults to none, so that nothing is packed: the agent starts with maintain.New.
	NewMaintainer func(options maintain.Options) (Maintainer, error)
	// Hooks are the hooks of the loop, at the points that package hook names: after a pull that moved the checkout, and before
	// the commit of the files that settled (docs/adr/0086). It defaults to none, which is every agent that has no adapter.
	Hooks *hook.Set
	// NudgeFloor is the shortest time from the end of a pull to the next that a delivery of the webhook calls for, and
	// syncloop.DefaultNudgeFloor when it is zero (docs/adr/0087).
	NudgeFloor time.Duration
	// ScanInterval is the longest wait between two scans, and ScanGap the shortest time between the end of a
	// scan and the next that an event calls for. The defaults of package syncloop when they are zero.
	ScanInterval, ScanGap time.Duration
	// SyncClock and SyncRandom are where the loop gets its waits and its jitter, and are the system's
	// when nil. A clock for a loop with scans has Now as well (syncloop.WallClock).
	SyncClock  syncloop.Clock
	SyncRandom func() float64
	// Logger defaults to the default logger of log/slog.
	Logger *slog.Logger
	// Listener, when set, is served instead of listening on Config.StatusAddr.
	Listener net.Listener
	// RetryMin, RetryMax, ShutdownGrace and WorkGrace default to the constants above.
	RetryMin, RetryMax, ShutdownGrace, WorkGrace time.Duration
	// Now defaults to time.Now.
	Now func() time.Time
	// Cgroup is the directory of the cgroup of the container, from which the Runners read its memory limit and the processes
	// that the kernel killed for memory (git.Options.Cgroup). It defaults to none, so that nothing is read: the agent starts
	// with /sys/fs/cgroup.
	Cgroup string
	// Free says what the volume has free, which the wait after a checkout that fetched for nothing, for want of room, asks to end
	// early once there is room. diskspace.Of when nil.
	Free diskspace.Probe
	// GitDirBytes says the size of the objects of a Git directory, which the report says beside the room of the claim
	// (docs/adr/0074). diskspace.ObjectBytes when nil.
	GitDirBytes func(gitDir string) (int64, error)
	// Probe probes the Git host of the repository's address after a call to it failed for a cause that Git does not
	// explain, and says whether it can be reached and why not (docs/adr/0058). It defaults to none, so that no probe is
	// made and such a failure leaves the report saying nothing of the host: the agent starts with reach.Probe.
	Probe func(ctx context.Context, address string) reach.Result
	// HeartbeatClock is the time that the beats of the loop are measured on, and is time.Now when nil. A test
	// moves it by hand, to see the agent late without waiting for it to be.
	HeartbeatClock func() time.Time
}

// agent is the state of a running agent.
type agent struct {
	Options
	startedAt time.Time
	// checks is the latest results of the checks, as a report carries them.
	checks atomic.Pointer[checked]
	// synced is whether a pull has ended well, or a push has worked, whichever came first, which is what the
	// readiness probe answers. It is set once and never cleared: the agent does not turn not ready again while it
	// runs (docs/adr/0030, docs/adr/0033).
	synced atomic.Bool
	// beats is where the loop says how long it is until it is heard from again, which the liveness probe
	// answers from (docs/adr/0030), and stuck keeps a late loop from filling the log.
	beats  *heartbeat.Monitor
	stuck  *rateLimit
	refuse *rateLimit
	// holder names this start of the agent in the writer lock: the name of its pod, and a token
	// that differs between two starts of it.
	holder string
	// floor reads the floor under the pull interval that the operator gives, and is nil for an agent that is given none
	// (docs/adr/0091).
	floor *pace.File
	// held is the writer lock once it is taken, which the fence of a pull checks.
	held atomic.Pointer[lock.Lock]
	// nudge is where a delivery of the webhook that is right asks the pull loop for a pull, and is nil while there is no loop: before the
	// checkout is made, and while the agent waits for the writer lock.
	nudge atomic.Pointer[chan struct{}]
	// lost is where the keeper of the lock, or a pull that found it gone, says it was lost, and
	// background waits for the keeper to end.
	lost       chan error
	background sync.WaitGroup
	// done is closed when Run returns, so that a keeper of the lock that still waits for the work, which Run left
	// behind, ends its heartbeat too.
	done chan struct{}
	// idle is closed once what the agent writes with, the checkout and the pulls, has stopped. The
	// writer lock is given up after that and not before: a lock that is given up while Git is still
	// being stopped lets the next agent write beside it (NFR-1).
	idle chan struct{}
	// calls is what the calls to the Git host said since the loop last looked (lookAtHost), and loggedReach the outcome
	// and the reason that the log last said of the host. Only the loop uses loggedReach.
	calls       hostCalls
	loggedReach string
	// objectBytes is the last size of the objects of the Git directory that was read, and objectsAt when it was last tried. Only
	// the loop uses them (lookAtRoom).
	objectBytes int64
	objectsAt   time.Time
	// saidRoomAt is when the log last said the room of the claim, and saidRoomPercent the free share that it said (sayRoom).
	saidRoomAt      time.Time
	saidRoomPercent int64
	// tidying is set while a removal of old temporary object files runs, which a volume that does not
	// answer holds for as long as it does not, so that no second one begins beside it (clearOldTempObjects).
	tidying atomic.Bool
	// cushion keeps the pages that a step has beside it on a volume that needs them, and is nil on any other (onCushion).
	cushion func() (end func())
}

// checked is the results of one run of the volume checks and when it finished.
type checked struct {
	at     time.Time
	checks []status.Check
	// synced is the commit at which the checkout and the branch were last seen to agree, with when and by which step they
	// were first seen to, which is published with the checks so that a report never pairs a check with an agreement of
	// another moment.
	synced status.LastSynced
	// leftOut and reachability are of the same moment as the checks, and fsType is what the volume checks found.
	leftOut      []status.LeftOut
	reachability *status.Check
	fsType       string
	// probe is what the volume checks measured of the volume, or nil.
	probe *status.Probe
	// room is what the agent measured of the claim at the last pull, or nil.
	room *status.Volume
	// localChanges is how the scans find the changes on the volume, or nil where there are none.
	localChanges *status.LocalChanges
	// hook is how the last run of the hooks after a pull went, or nil.
	hook *status.Hook
}

// Run serves the status endpoint and checks the volume until ctx is done, and then
// stops cleanly: requests that are being answered finish and the checks stop.
// It returns an error when the endpoint cannot be served, and ErrLockLost when the writer lock was lost, also
// when the agent was told to stop as well: a lost lock is never reported as a clean stop (docs/adr/0023).
func Run(ctx context.Context, options Options) error {
	a := &agent{Options: options, lost: make(chan error, 1), idle: make(chan struct{}), done: make(chan struct{})}
	defer close(a.done)
	a.fillDefaults()
	a.startedAt = a.Now()
	a.refuse = &rateLimit{every: refusedLogEvery, now: a.Now}
	a.stuck = &rateLimit{every: stuckLogEvery, now: a.Now}
	a.beats = heartbeat.New(a.HeartbeatClock)
	if a.Config.PullFloorFile != "" {
		a.floor = pace.Open(a.Config.PullFloorFile, func(err error) {
			a.Logger.Warn("the floor under the pull interval cannot be read, so the last one that was read is kept", "error", err)
		})
	}

	if err := a.addPostPull(); err != nil {
		return err
	}

	listener := a.Listener
	if listener == nil {
		var err error
		if listener, err = net.Listen("tcp", a.Config.StatusAddr); err != nil {
			return fmt.Errorf("listen for the status endpoint: %w", err)
		}
	}

	handler := status.NewHandler(a.report, a.Verifier)
	handler.Rejected = a.logRefused
	if a.Config.WebhookProvider != "" {
		handler.Webhook = a.takeDelivery
	}
	server := status.Server(listener.Addr().String(), status.Routes(handler, a.synced.Load, a.alive))

	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	a.Logger.Info("serving the status endpoint", "address", listener.Addr().String(),
		"namespace", a.Config.Namespace, "name", a.Config.Name)

	var checking sync.WaitGroup
	checkCtx, stopChecking := context.WithCancel(ctx)
	defer stopChecking()
	checking.Go(func() {
		a.prepare(checkCtx)
		// What follows is nothing: the agent was told to stop, or it has nothing more to do and a restart would
		// only bring it back to the same place.
		a.beats.Finish()
	})

	serveErr, lostErr := a.waitToStop(ctx, served)

	// The endpoint stops taking requests first. The work of the agent then has
	// WorkGrace: the merge of an update finishes in it, and the lock is given up after
	// it. A volume check or a pull that does not return is left behind after it, so
	// that a hung mount cannot hold the agent past the time its pod gives it.
	stopChecking()
	serving, cancelServing := context.WithTimeout(context.Background(), a.ShutdownGrace)
	defer cancelServing()
	if err := server.Shutdown(serving); err != nil {
		a.Logger.Warn("the status endpoint did not stop cleanly", "error", err)
	}
	finished := make(chan struct{})
	go func() {
		checking.Wait()
		close(a.idle)
		a.background.Wait()
		close(finished)
	}()
	// A lock that is lost already ends the wait early: the work must not go on writing beside the agent that took the
	// lock, so it gets only the time of the requests, and the exit of the agent ends what is left of it, Git with it
	// (docs/adr/0023). A loss while the work is stopping ends the wait at once, for the same reason.
	grace := a.WorkGrace
	if lostErr != nil {
		grace = a.ShutdownGrace
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-finished:
	case err := <-a.lost:
		if lostErr == nil {
			a.logLost(err)
			lostErr = err
		}
	case <-timer.C:
		a.Logger.Warn("the work of the agent did not stop in time and was left behind: a volume check, the checkout, a "+
			"pull, a commit or a push, or the release of the writer lock", "waited", grace)
	}

	// The keeper gives the lock up once the work has stopped, and finds there that another agent holds it, which
	// it says before it ends. The wait above is for its end, so a loss is seen here unless the grace period ran
	// out and the keeper was left behind: then the exit code is the best that is known. A failure of the endpoint
	// is not asked: it is the fault of the pod, and it has the code and the message of its own.
	if lostErr == nil && serveErr == nil {
		lostErr = a.takeLost()
	}

	if lostErr != nil {
		return fmt.Errorf("%w: %w", ErrLockLost, lostErr)
	}
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return fmt.Errorf("serve the status endpoint: %w", serveErr)
	}
	return nil
}

// waitToStop waits for the first reason to stop: the agent was told to, the endpoint failed, or the writer lock
// was lost. A stop and a loss may be ready together, as they are when a frozen container wakes up with the SIGTERM
// of its kubelet and a lock that another agent took in the meantime, and a select picks either at random. The
// loss goes before the stop then: the lock was lost whatever else was asked, and an agent that lost it and ends
// as if it was only stopped looks like a clean stop to whoever reads its exit code (docs/adr/0023).
func (a *agent) waitToStop(ctx context.Context, served <-chan error) (serveErr, lostErr error) {
	select {
	case <-ctx.Done():
		lostErr = a.takeLost()
	case serveErr = <-served:
	case lostErr = <-a.lost:
		a.logLost(lostErr)
	}
	return serveErr, lostErr
}

// takeLost takes the loss of the writer lock that was said to Run and is not taken yet, without waiting, and logs
// it. It returns nil when none was said.
func (a *agent) takeLost() error {
	select {
	case err := <-a.lost:
		a.logLost(err)
		return err
	default:
		return nil
	}
}

// logLost says that the lock was lost, and why. A heartbeat that the volume refused for a TTL, as one with no file left does, is no
// sign of another agent, and is not said as one: the agent stops all the same, because another agent may take the lock over now.
func (a *agent) logLost(err error) {
	if errors.Is(err, lock.ErrNotRenewed) {
		a.Logger.Error("the heartbeat of the writer lock could not be written for a whole TTL, so this agent can no longer show "+
			"that it holds the lock, and stops", "error", err)
		return
	}
	a.Logger.Error("the writer lock was lost to another agent, and this one stops", "error", err)
}

func (a *agent) fillDefaults() {
	if a.Preflight == nil {
		// The probe of the volume works in a directory named after the pod, as the lock names its holder.
		pod := a.Config.PodName
		if pod == "" {
			pod = a.Config.Name
		}
		a.Preflight = func(ctx context.Context, path, subPath string) []preflight.Result {
			return preflight.Volume(ctx, path, subPath, pod)
		}
	}
	if a.Logger == nil {
		a.Logger = slog.Default()
	}
	if a.RetryMin <= 0 {
		a.RetryMin = DefaultRetryMin
	}
	if a.RetryMax < a.RetryMin {
		a.RetryMax = max(DefaultRetryMax, a.RetryMin)
	}
	if a.ShutdownGrace <= 0 {
		a.ShutdownGrace = DefaultShutdownGrace
	}
	if a.WorkGrace <= 0 {
		a.WorkGrace = DefaultWorkGrace
	}
	if a.Now == nil {
		a.Now = time.Now
	}
	a.fillLockDefaults()
}

// report is what the endpoint serves.
func (a *agent) report() status.Report {
	report := status.Report{
		Treebind:  status.Treebind{Namespace: a.Config.Namespace, Name: a.Config.Name},
		StartedAt: a.startedAt,
		Checks:    []status.Check{},
	}
	// Reported as the operator gave it: the agent does not read it, and the operator is the one that compares it.
	report.TemplateHash = a.Config.TemplateHash
	if latest := a.checks.Load(); latest != nil {
		report.CheckedAt, report.Checks, report.LastSynced = latest.at, latest.checks, latest.synced
		report.LeftOut, report.Reachability, report.FSType = latest.leftOut, latest.reachability, latest.fsType
		report.Volume, report.Probe, report.LocalChanges, report.Hook = latest.room, latest.probe, latest.localChanges, latest.hook
	}
	// Read now and not at the last publish, so that a floor that changes is in the report before the next pull, which a floor
	// can put a long way off.
	if a.floor != nil {
		seconds := int64(a.floor.Floor() / time.Second)
		report.PullFloorSeconds = &seconds
	}
	return report
}

// pullInterval is how long the agent waits between two pulls of the repository: the interval of the settings, or the floor
// that the operator gives when it is longer (docs/adr/0091).
func (a *agent) pullInterval() time.Duration {
	if a.floor == nil {
		return a.Config.SyncInterval
	}
	return max(a.Config.SyncInterval, a.floor.Floor())
}

// becomeReady turns the readiness on, once, and says why in the log. It is called after the report holds what made
// the agent ready, so that a caller that sees the probe say ready and reads the report finds it there.
func (a *agent) becomeReady(why string) {
	if a.synced.CompareAndSwap(false, true) {
		a.Logger.Info(why)
	}
}

// progress is what the report holds of the steps that the agent takes one after another: the
// volume checks, the writer lock if there is one to take, the checkout if there is one to make, and
// the pulls if there are any to run.
type progress struct {
	volume                  []preflight.Result
	lock, checkout, pulling *preflight.Result
	// changes is the scan for local changes, which only a Treebind that syncs in both directions has, commit is
	// what came of the last commit of the files that the scans found settled, and push of the last push.
	changes, commit, push *preflight.Result
	// pullRequest is what came of the pull request of the own branch, which only a Treebind that makes pull requests has.
	pullRequest *preflight.Result
	// conflict is what the last resolution of a conflict did, or that it could not be made, which only a Treebind that
	// syncs in both directions has.
	conflict *preflight.Result
	// synced is the step that first saw the checkout and the branch at the commit that they last agreed on, and is zero
	// until one has. agreed says which steps count.
	synced status.LastSynced
	// leftOut is the report's LeftOut, which the scans make. It is nil until one has looked, and is never changed in
	// place: a report that was published holds it.
	leftOut []status.LeftOut
	// reachability is the report's Reachability, which lookAtHost makes after a try that asked the Git host, and is nil
	// while nothing is known of the host. It is replaced and never changed in place.
	reachability *preflight.Result
	// room is the report's Volume, which lookAtRoom makes at each pull and each try of the checkout, and is nil while nothing is
	// measured. It is replaced and never changed in place.
	room *status.Volume
	// localChanges is the report's LocalChanges, which the scans make. It is nil until one is set up, and is replaced and
	// never changed in place.
	localChanges *status.LocalChanges
	// hook is the report's Hook, which the turn that runs the hooks after a pull makes. It is nil until there was one, and is
	// replaced and never changed in place.
	hook *status.Hook
}

// prepare checks the volume, and once it is in order takes the writer lock, which is held
// until the agent stops, makes the checkout, and then pulls until the agent stops.
func (a *agent) prepare(ctx context.Context) {
	volume, ok := a.checkVolume(ctx)
	if !ok {
		return
	}
	p := &progress{volume: volume}
	if a.pullsFollow() {
		p.pulling = notTried(CheckPull, "not tried, because the checkout is not made yet")
	}
	if a.scansFollow() {
		p.changes = notTried(CheckChanges, "not tried, because the checkout is not made yet")
	}
	if a.commitsFollow() {
		p.commit = notTried(CheckCommit, "not tried, because the checkout is not made yet")
	}
	if a.pushesFollow() {
		p.push = notTried(CheckPush, "not tried, because the checkout is not made yet")
	}
	if a.pullRequestsFollow() {
		p.pullRequest = notTried(CheckPullRequest, notPushedYet)
	}
	if a.pullsFollow() && a.Config.SyncDirection == config.DirectionBidirectional {
		p.conflict = notTried(CheckConflict, "not tried, because the checkout is not made yet")
	}
	if a.AcquireLock != nil {
		if !a.takeLock(ctx, p) {
			return
		}
		if a.Checkout != nil {
			// The checkout runs for as long as the repository takes, and its row says so until its result is there.
			p.checkout = notTried(CheckCheckout, "running: its result is here when it ends")
			a.publish(p)
		}
	}
	made, ok := a.openCheckout(ctx, p)
	if ok && a.pullsFollow() {
		a.pullLoop(ctx, p, made)
	}
}

// checkVolume runs the volume checks, and runs them again with a growing wait while
// one fails. Once none fails the volume is in order, the loop ends and it returns the
// results of that run and true. It returns false when the agent is told to stop first.
func (a *agent) checkVolume(ctx context.Context) ([]preflight.Result, bool) {
	wait := a.RetryMin
	var logged []string
	var tidied string
	for {
		a.working()
		// What a Git that was killed left in the object store can keep the volume full, so it goes before the checks.
		tidied = a.clearOldTempObjects(ctx, tidied)
		results := a.Preflight(ctx, a.Config.MountPath, a.Config.SubPath)
		if ctx.Err() != nil {
			return nil, false
		}
		failed := preflight.AnyFailed(results)
		if failed {
			// The promise of the wait comes before the report of the failure, so that whoever has read the failure
			// knows that the wait that follows it is promised.
			a.beat(wait)
		}
		a.publish(a.waitingForTheVolume(results, failed))
		logged = a.logChanges("volume check", results, logged)

		if !failed {
			a.logProbe(results)
			a.logChoice(results)
			return results, true
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-time.After(wait):
		}
		wait = min(wait*2, a.RetryMax)
	}
}

// waitingForTheVolume is the progress while the volume checks run: skipped checks that say why the
// steps that come after have not been tried, for the steps that there are. With the volume in order the
// next step starts at once, and what it says stays in the report until its result is there, which for the
// lock of another agent and for a large repository takes a while.
func (a *agent) waitingForTheVolume(volume []preflight.Result, failed bool) *progress {
	p := &progress{volume: volume}
	later := "running: its result is here when it ends"
	switch {
	case failed:
		later = "not tried, because a volume check failed"
		if a.AcquireLock != nil {
			p.lock = notTried(CheckLock, later)
		}
	case a.AcquireLock != nil:
		p.lock = notTried(CheckLock, "waiting: the lock is being asked for, and another agent may hold it")
		later = "not tried, because the lock is not held yet"
	}
	if a.Checkout != nil {
		p.checkout = notTried(CheckCheckout, later)
	}
	if a.pullsFollow() {
		p.pulling = notTried(CheckPull, "not tried, because the checkout is not made yet")
		if failed {
			p.pulling = notTried(CheckPull, later)
		}
	}
	if a.scansFollow() {
		p.changes = notTried(CheckChanges, "not tried, because the checkout is not made yet")
		if failed {
			p.changes = notTried(CheckChanges, later)
		}
	}
	if a.commitsFollow() {
		p.commit = notTried(CheckCommit, "not tried, because the checkout is not made yet")
		if failed {
			p.commit = notTried(CheckCommit, later)
		}
	}
	if a.pushesFollow() {
		p.push = notTried(CheckPush, "not tried, because the checkout is not made yet")
		if failed {
			p.push = notTried(CheckPush, later)
		}
	}
	if a.pullRequestsFollow() {
		p.pullRequest = notTried(CheckPullRequest, notPushedYet)
		if failed {
			p.pullRequest = notTried(CheckPullRequest, later)
		}
	}
	if a.pullsFollow() && a.Config.SyncDirection == config.DirectionBidirectional {
		p.conflict = notTried(CheckConflict, "not tried, because the checkout is not made yet")
		if failed {
			p.conflict = notTried(CheckConflict, later)
		}
	}
	return p
}

// pullsFollow says whether the checkout is followed by pulls: there is a checkout to make and
// something to pull with.
func (a *agent) pullsFollow() bool { return a.Checkout != nil && a.NewPuller != nil }

// notTried is the result of a check that has not been tried, with the reason that says so.
func notTried(check, message string) *preflight.Result {
	return &preflight.Result{Check: check, Outcome: preflight.Skipped, Reason: preflight.ReasonNotChecked, Message: message}
}

// publish stores the report's checks: the volume checks, then the lock, the checkout and the pulls, for
// the steps that there are, each that failed with since when it has failed with its reason.
func (a *agent) publish(p *progress) {
	results := append([]preflight.Result(nil), p.volume...)
	for _, step := range []*preflight.Result{p.lock, p.checkout, p.pulling, p.changes, p.commit, p.push, p.pullRequest, p.conflict} {
		if step != nil {
			results = append(results, *step)
		}
	}
	published := &checked{at: a.Now().UTC(), checks: status.ChecksFrom(results), synced: p.synced, leftOut: p.leftOut, room: p.room,
		localChanges: p.localChanges}
	if p.reachability != nil {
		published.reachability = &status.ChecksFrom([]preflight.Result{*p.reachability})[0]
	}
	published.fsType = fsTypeOf(p.volume)
	published.probe = status.ProbeFrom(probeOf(p.volume))
	// Every check goes through here, and only the loop publishes, so the report before is the one that the loop made last.
	before := a.checks.Load()
	if before == nil {
		before = &checked{}
	}
	for i := range published.checks {
		published.checks[i].Since = failingSince(published.checks[i], checkNamed(before.checks, published.checks[i].Name), published.at)
	}
	if published.reachability != nil {
		published.reachability.Since = failingSince(*published.reachability, before.reachability, published.at)
	}
	if p.hook != nil {
		said := *p.hook
		var last *status.Check
		if before.hook != nil {
			last = &before.hook.Check
		}
		said.Since = failingSince(said.Check, last, published.at)
		published.hook = &said
	}
	a.checks.Store(published)
}

// failingSince is the Since of a check that is published at the time at, with before the check of the same name that was
// published last, or nil (docs/adr/0090). A check that failed keeps the Since of the one before when that failed with the same
// reason, and otherwise its failure begins at at, when its result is first published: a step publishes each of its results as
// it comes, so the run of failures is that of the results of the step. A check that did not fail has none.
func failingSince(check status.Check, before *status.Check, at time.Time) time.Time {
	switch {
	case check.Outcome != string(preflight.Failed):
		return time.Time{}
	case before != nil && before.Outcome == check.Outcome && before.Reason == check.Reason && !before.Since.IsZero():
		return before.Since
	}
	return at
}

// checkNamed is the check of the name, or nil when there is none.
func checkNamed(checks []status.Check, name string) *status.Check {
	for i := range checks {
		if checks[i].Name == name {
			return &checks[i]
		}
	}
	return nil
}

// fsTypeOf is the type of the file system of the volume that the volume checks found, empty when they found none.
func fsTypeOf(volume []preflight.Result) string {
	for _, result := range volume {
		if result.FSType != "" {
			return result.FSType
		}
	}
	return ""
}

// probeOf is what the volume checks measured of the volume, nil when none did.
func probeOf(volume []preflight.Result) *preflight.Probe {
	for _, result := range volume {
		if result.Probe != nil {
			return result.Probe
		}
	}
	return nil
}

// logProbe says what the volume checks measured of the volume, in one line, and nothing when they measured none.
func (a *agent) logProbe(volume []preflight.Result) {
	if probe := probeOf(volume); probe != nil {
		a.Logger.Info("volume probe", "symlinks", probe.Symlinks, "executableBit", probe.ExecutableBit, "case", probe.Case,
			"ownEvents", probe.OwnEvents, "otherClientsEvents", probe.OtherClientsEvents)
	}
}

// checkedOut is what the checkout was asked for and what it made, which the pulls that follow need.
type checkedOut struct {
	options checkout.Options
	made    checkout.Result
}

// openCheckout makes the checkout of the repository, or opens the one that is there, and
// does it again with a growing wait while it fails: the repository may not be reachable
// yet, or the directory may be emptied. Once it succeeds the loop ends, and it returns what
// it made and true. It returns false when there is no checkout to make, or when the agent is
// told to stop first.
func (a *agent) openCheckout(ctx context.Context, p *progress) (checkedOut, bool) {
	if a.Checkout == nil {
		return checkedOut{}, false
	}
	options, err := a.checkoutOptions()
	chosen := choose(probeOf(p.volume))
	options.FoldsCase, options.CaseUnknown = chosen.foldsCase, chosen.caseUnknown
	options.Git.IgnoreFileMode, options.Git.IgnoreCase = chosen.ignoreFileMode, chosen.ignoreCase
	a.cushion = cushionFor(options.Layout.StateDir, a.Cgroup)
	options.Git.OneThread = a.cushion != nil
	if err == nil && options.Git.Signing.KeyFile != "" {
		a.logSigningKey(ctx, options.Git.Signing)
	}
	if err == nil && options.Git.Verification.Enabled() {
		// No file is named: it is a path in the pod, and what a person has to look at is the Treebind.
		a.Logger.Info("the commits that are pulled are verified against the signers of spec.repository.verification")
	}
	wait := a.RetryMin
	var logged []string
	for {
		a.working()
		var result preflight.Result
		var made checkout.Result
		var fetched *checkout.Error
		if err != nil {
			result = failedCheckout(err)
		} else {
			end := a.onCushion()
			result, made, fetched = a.runCheckout(ctx, options)
			end()
		}
		if ctx.Err() != nil {
			return checkedOut{}, false
		}
		// What the calls of the try said of the Git host goes into the report with the result of the try.
		a.lookAtHost(ctx, p)
		a.lookAtRoom(p, options.Layout.GitDir)
		if result.Outcome != preflight.Passed {
			a.beat(wait)
		}
		p.checkout = &result
		a.publish(p)
		logged = a.logChanges("checkout", []preflight.Result{result}, logged)

		if result.Outcome == preflight.Passed {
			return checkedOut{options: options, made: made}, true
		}
		if !a.waitCheckout(ctx, wait, options.Layout.StateDir, fetched) {
			return checkedOut{}, false
		}
		wait = nextCheckoutWait(wait, fetched != nil, a.RetryMax)
	}
}

// logSigningKey says which key the commits are signed with, as a Git host shows it, so that a person can tell it from the
// ones that are registered there. A key that cannot be used is said here too, and every step that has a commit to sign says
// it again until it can.
func (a *agent) logSigningKey(ctx context.Context, signing git.Signing) {
	publicKey, err := git.SigningPublicKey(ctx, signing.Program, signing.KeyFile)
	var fingerprint string
	if err == nil {
		fingerprint, err = git.Fingerprint(publicKey)
	}
	if err != nil {
		a.Logger.Warn("the commits cannot be signed with the key of spec.commit.signing", "error", err)
		return
	}
	a.Logger.Info("the commits are signed with the key of spec.commit.signing", "fingerprint", fingerprint)
}

// waitCheckout waits for the wait after a checkout that failed, and is false when the agent is told to stop first. The wait after
// one that fetched for nothing (checkout.Error.Fetched) grows to ten times that of the others. After one that did for want of
// room it looks at the volume at every RetryMin and ends early once the volume has what the checkout lacked, or, for a write
// that the volume refused, the reserve more than it had after it: a claim that a person makes larger goes on within seconds,
// and one that stays full is not asked for the objects again.
func (a *agent) waitCheckout(ctx context.Context, wait time.Duration, dir string, fetched *checkout.Error) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var looks <-chan time.Time
	enough := a.roomAgain(dir, fetched)
	if enough != nil {
		ticker := time.NewTicker(a.RetryMin)
		defer ticker.Stop()
		looks = ticker.C
	}
	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		case <-looks:
			if enough() {
				return true
			}
		}
	}
}

// roomAgain says whether the volume has the room that the checkout lacked, and is nil when there is nothing to look for: a checkout
// that did not fetch for want of room, as one that fetched and was killed for memory, or a volume that cannot be asked.
func (a *agent) roomAgain(dir string, fetched *checkout.Error) func() bool {
	if fetched == nil || fetched.Reason != checkout.ReasonInsufficientSpace {
		return nil
	}
	probe := a.Free
	if probe == nil {
		probe = diskspace.Of
	}
	need := diskspace.Need{}
	if short, ok := errors.AsType[*diskspace.Shortfall](fetched.Err); ok {
		need = short.Need
	} else {
		after, err := probe(dir)
		if err != nil {
			return nil
		}
		need.Bytes = after.Bytes + diskspace.Reserve
	}
	return func() bool {
		free, err := probe(dir)
		return err == nil && free.Bytes >= need.Bytes && (!free.CountsFiles || free.Files >= need.Files)
	}
}

// fetchedWaitFactor is how many times longer the wait may grow after a checkout that asked the Git host for objects and failed
// for want of room for them or for their files, or because Git was killed for memory, than after any other failure: one that is
// tried again every minute for ever asks the host for the same objects every minute (R-19, R-22, docs/adr/0051).
const fetchedWaitFactor = 10

// nextCheckoutWait is the wait after a checkout that failed, which doubles up to the limit. fetched says that the try fetched for
// nothing (checkout.Error.Fetched).
func nextCheckoutWait(wait time.Duration, fetched bool, limit time.Duration) time.Duration {
	if fetched {
		limit *= fetchedWaitFactor
	}
	return min(wait*2, limit)
}

// executable is the path of the agent's binary, which Git starts as its credential helper.
var executable = os.Executable

// The directory of the token of a GitHub App, and the API that it is asked of when it is not the host of the repository's, which
// only a test changes.
var (
	gitHubAppTokenDir = config.GitHubAppTokenDir
	gitHubAppAPIBase  string
)

// tokenOfTheRepository is how Git is given the token for an https:// repository, and what makes it when it is not a Secret that a
// person keeps: the file that the credential helper reads, which is the Secret of the token or the file that a GitHub App's token
// is put in, and the source that makes that token (docs/adr/0049, docs/adr/0080). It is none of them for a repository with no token.
func (a *agent) tokenOfTheRepository() (git.Token, git.TokenSource, error) {
	if a.Config.TokenFile == "" && a.Config.GitHubAppKeyFile == "" {
		return git.Token{}, nil, nil
	}
	// Git asks the agent's own binary for the token.
	helper, err := executable()
	if err != nil {
		return git.Token{}, nil, fmt.Errorf("the agent cannot find its own binary, which Git asks for the token: %w", err)
	}
	if a.Config.TokenFile != "" {
		return git.Token{File: a.Config.TokenFile, URL: a.Config.RepoURL, Username: a.Config.TokenUsername, Helper: helper}, nil, nil
	}
	if err := os.MkdirAll(gitHubAppTokenDir, 0o700); err != nil {
		return git.Token{}, nil, fmt.Errorf("the directory for the token of the GitHub App cannot be made: %w", err)
	}
	file := filepath.Join(gitHubAppTokenDir, "installation-token")
	source, err := githubapp.New(githubapp.Options{
		AppID: a.Config.GitHubAppID, InstallationID: a.Config.GitHubAppInstallationID, KeyFile: a.Config.GitHubAppKeyFile,
		URL: a.Config.RepoURL, Write: a.Config.SyncDirection == config.DirectionBidirectional, File: file,
		// A Treebind that makes pull requests asks for the right to make them as well (docs/adr/0082).
		PullRequests: a.Config.PullRequestBranch != "",
		UserAgent:    "treebind-agent", APIBase: gitHubAppAPIBase,
		// Made at each token, so that a changed bundle of authorities is used with no restart (docs/adr/0071).
		NewHTTP: a.gitHubAppClient,
	})
	if err != nil {
		return git.Token{}, nil, fmt.Errorf("the GitHub App cannot be set up: %w", err)
	}
	return git.Token{File: file, URL: a.Config.RepoURL, Helper: helper}, source, nil
}

// tokenGiver is a source of the token of a GitHub App that also gives the token that it holds, for calls that Git does not make, and
// makes another when the host refused it: the Source of package githubapp.
type tokenGiver interface {
	Token(ctx context.Context) (string, error)
	Renew(ctx context.Context) (bool, error)
}

// makePullRequests makes what makes and looks at the pull request of the branch of the agent's own, for a Treebind that makes pull
// requests: the calls of GitHub with the token of the App, and the step that decides what each state of the pull request comes to. The
// title and the body are fixed, with the namespace and the name of the Treebind, which are names and not text that a person wrote, so
// that nothing of a person goes out in the name of the App (docs/adr/0082). base is the branch that the checkout follows.
func (a *agent) makePullRequests(base string, source git.TokenSource) (PullRequests, error) {
	giver, ok := source.(tokenGiver)
	if !ok {
		return nil, errors.New("pull requests are made with the token of a GitHub App, and the repository has none")
	}
	github, err := pullrequest.NewGitHub(pullrequest.GitHub{
		URL: a.Config.RepoURL, UserAgent: "treebind-agent", Token: giver.Token, Renew: giver.Renew, NewHTTP: a.gitHubAppClient,
		APIBase: gitHubAppAPIBase,
	})
	if err != nil {
		return nil, err
	}
	treebind := a.Config.Namespace + "/" + a.Config.Name
	return &pullrequest.Step{
		Host: github, Branch: a.Config.PullRequestBranch, Base: base, Title: "Changes from the Treebind " + treebind,
		Body: "This pull request was opened by the sync agent of the Treebind " + treebind + ". It carries the changes that were made to the " +
			"synced directory, which the agent committed, and it is kept up to date as more are made. Merge it to bring them to the " +
			"branch " + base + ", or close it to leave them out: the agent opens no other for the same change.",
	}, nil
}

// gitHubAppClient is the client that calls the API of GitHub, with the proxy and the certificate authorities of the Treebind. It is
// made at each token, so that a changed bundle of authorities is used with no restart (docs/adr/0071, docs/adr/0072).
func (a *agent) gitHubAppClient() (*http.Client, error) {
	return githubapp.NewHTTPClient(a.Config.HTTPSProxy, a.Config.CABundleFile)
}

// checkoutOptions says what to check out and where from the settings of the pod. The
// credentials are the files that the operator mounted, and never their content.
func (a *agent) checkoutOptions() (checkout.Options, error) {
	where, err := layout.New(a.Config.MountPath, a.Config.SubPath)
	if err != nil {
		return checkout.Options{}, err
	}
	token, source, err := a.tokenOfTheRepository()
	if err != nil {
		return checkout.Options{}, err
	}
	// Only an agent that commits signs, as the operator only mounts a key for one (#299).
	var signing git.Signing
	if a.Config.CommitSigningKeyFile != "" && a.Config.SyncDirection == config.DirectionBidirectional {
		signing = git.Signing{KeyFile: a.Config.CommitSigningKeyFile, TempDir: config.SigningTempDir}
	}
	// Both directions verify what they pull: the operator mounts the file of the signers for either, and the first checkout and
	// every later pull look at it (docs/adr/0076).
	verification := git.Verification{AllowedSigners: a.Config.VerifyAllowedSignersFile, PublicKeys: a.Config.VerifyOpenPGPKeysFile}
	if verification.Enabled() {
		verification.TempDir = config.SigningTempDir
	}
	return checkout.Options{
		Layout:   where,
		OweHooks: a.Hooks.Has(hook.AfterPull),
		URL:      a.Config.RepoURL,
		Branch:   a.Config.RepoBranch,
		// The directory of the repository that is the synced directory, or none for the whole repository (docs/adr/0036).
		Path: a.Config.RepoPath,
		// The Runners of the checkout, the pulls and the scans are all made from these options, and each command
		// tells the loop how long it may take.
		Git: git.Options{
			SSH: git.SSH{
				IdentityFile:   a.Config.SSHKeyFile,
				KnownHostsFile: a.Config.KnownHostsFile,
			},
			Token: token,
			// The token of a GitHub App is made by the agent, before the commands that ask the host (docs/adr/0080).
			TokenSource: source,
			// Every commit that goes to the repository is signed with it, and a pull that resolves a conflict makes one.
			Signing: signing,
			// An update is applied only when a listed key signed its commit, for the first checkout and for every pull.
			Verification: verification,
			// The authorities of the Git host, when the Treebind names them, in place of those of the image.
			CABundle: a.Config.CABundleFile,
			// The proxy of the Git host, when the Treebind names one, which the Runners send https:// commands through.
			HTTPSProxy: a.Config.HTTPSProxy,
			Cgroup:     a.Cgroup,
			Running:    a.running,
			// Every Runner tells the agent how its calls to the repository ended (docs/adr/0058).
			Asked: a.calls.asked,
		},
	}, nil
}

// runCheckout runs the checkout once and turns what came of it into a result of the check, and
// returns what it made, and the failure when it failed after it had fetched for nothing (checkout.Error.Fetched).
func (a *agent) runCheckout(ctx context.Context, options checkout.Options) (preflight.Result, checkout.Result, *checkout.Error) {
	// A take-back of a state directory that a walk for an fsGroup opened closed it in the volume check, and copies its
	// files now, when the writer lock is held and no other agent writes there, and before any Git runs (docs/adr/0045).
	finished, err := options.Layout.FinishTakeBack(ctx, a.fence)
	if unsafe, ok := errors.AsType[*layout.UnsafeError](err); ok {
		return preflight.Result{
			Check: CheckCheckout, Outcome: preflight.Failed, Reason: checkout.ReasonGitDirUnsafe,
			Message: shortened(preflight.TakeBackRefusal(options.Layout, unsafe)),
		}, checkout.Result{}, nil
	}
	if err != nil {
		return failedCheckout(fmt.Errorf("the take-back of %s cannot copy its files: %w", options.Layout.StateDir, err)),
			checkout.Result{}, nil
	}
	// The copies of a take-back hold what the files held when they were copied, also what a handle that was opened while
	// the directory was open wrote after the volume check. Every Runner looks again before each command, and so does the
	// checkout; this says it before anything else is done, and at every try, with the reason of a refusal.
	if err := git.VerifyGitDir(options.Layout.GitDir, options.Layout.WorkTree); err != nil {
		if refusal, ok := checkout.Refusal(err); ok {
			return failedCheckout(refusal), checkout.Result{}, nil
		}
	}
	// A Git command that was stopped in the middle of a write leaves a lock file that fails every command after
	// it. The writer lock is held and no command runs, so what is there is stale (docs/adr/0028).
	cleared, err := clearLockFiles(ctx, options.Layout.GitDir, a.fence)
	if err != nil {
		failed := failedCheckout(err)
		if failed.Reason == checkout.ReasonInsufficientSpace {
			failed.Message = tidied(ctx, options.Layout.GitDir, a.fence, failed.Message)
		}
		return failed, checkout.Result{}, nil
	}
	// A Git that was killed in the middle of a fetch leaves the pack that it was writing, which takes room on the claim, and a
	// checkout that is opened again keeps one for each try that was killed. The writer lock is held and no command runs, so what
	// is there is stale, as a lock file is (docs/adr/0028).
	removed, unremoved := clearTempObjects(ctx, options.Layout.GitDir, a.fence)
	made, err := a.Checkout(ctx, options)
	if err != nil {
		failed := failedCheckout(err)
		if note := tempNote(removed, unremoved); note != "" {
			failed.Message = shortened(failed.Message + "; " + note)
		}
		// What the try left is removed after it, unless the removal before it failed, which would fail again the same way.
		if unremoved == nil {
			failed.Message = tidied(ctx, options.Layout.GitDir, a.fence, failed.Message)
		}
		if refused, ok := errors.AsType[*checkout.Error](err); ok && refused.Fetched {
			return failed, checkout.Result{}, refused
		}
		return failed, checkout.Result{}, nil
	}
	short := shownOf(made.Source, made.Commit)
	var message string
	switch made.Outcome {
	case checkout.Cloned:
		message = fmt.Sprintf("cloned the branch %s (%s) into %s", made.Branch, short, options.Layout.WorkTree)
	case checkout.Adopted:
		message = fmt.Sprintf("%s holds exactly the files of the branch %s (%s) and is the checkout now",
			options.Layout.WorkTree, made.Branch, short)
	default:
		message = fmt.Sprintf("reopened the checkout of the branch %s (%s) in %s", made.Branch, short, options.Layout.WorkTree)
	}
	// A check that passed says what was done, and a removal that failed is said in the log: an error is no part of a check that
	// passed.
	for _, note := range []string{clearedNote(cleared), tempNote(removed, nil)} {
		if note != "" {
			message += "; " + note
		}
	}
	if unremoved != nil && a.Logger != nil {
		a.Logger.Warn("the temporary object files that a Git command that was killed left were not all removed before the checkout",
			"error", unremoved)
	}
	if made.Warning != "" {
		message += "; " + made.Warning
	}
	if finished != nil {
		message += "; " + finished.String()
	}
	return preflight.Result{Check: CheckCheckout, Outcome: preflight.Passed, Message: message}, made, nil
}

// shortOf is how much of a commit a message shows, or says that there is none.
func shortOf(id string) string {
	if id == "" {
		return "no commit yet"
	}
	return id[:min(len(id), shortCommit)]
}

// shownOf is the commit that a check names: for a directory of the repository the commit of the repository, which a person can look
// up, and for the whole repository, or when the pull or the push did not say, the commit of the checkout (docs/adr/0036).
func shownOf(source, id string) string { return shortOf(fullOf(source, id)) }

// fullOf is the commit that shownOf shows, in full, which is the one that the report says the checkout and the branch last agreed
// on, so that the two never name different commits.
func fullOf(source, id string) string {
	if source != "" {
		return source
	}
	return id
}

// failedCheckout is the failed result for an error of the checkout: its own reason when
// the error has one, and the reason for a checkout that could not be made when it has not.
func failedCheckout(err error) preflight.Result {
	result := preflight.Result{
		Check: CheckCheckout, Outcome: preflight.Failed, Reason: checkout.ReasonCheckoutFailed, Message: shortened(err.Error()),
	}
	if refused, ok := errors.AsType[*checkout.Error](err); ok {
		result.Reason = refused.Reason
	} else if diskspace.Exhausted(err) {
		result.Reason = checkout.ReasonInsufficientSpace
	}
	return result
}

// shortened cuts a message to maxMessage bytes, at a character. What Git wrote is already
// short and has the credentials of any URL removed, and this keeps the report small whatever
// else a message holds.
func shortened(message string) string {
	if len(message) <= maxMessage {
		return message
	}
	return strings.ToValidUTF8(message[:maxMessage], "") + "..."
}

// logChanges logs the results that differ from the ones last logged, so that a
// check that keeps failing is logged once and not at every retry. It returns what
// was logged.
func (a *agent) logChanges(what string, results []preflight.Result, before []string) []string {
	now := make([]string, len(results))
	for i, result := range results {
		now[i] = result.Check + "|" + string(result.Outcome) + "|" + result.Reason + "|" + result.Message
		if i < len(before) && before[i] == now[i] {
			continue
		}
		level := slog.LevelInfo
		if result.Outcome != preflight.Passed {
			level = slog.LevelWarn
		}
		a.Logger.Log(context.Background(), level, what,
			"check", result.Check, "outcome", string(result.Outcome), "reason", result.Reason, "message", result.Message)
	}
	return now
}

// logRefused logs that a caller was refused, at most once in refusedLogEvery. The
// verifier words its reasons without text from the token. The reason is cut short
// and slog quotes it, so it could not do harm if one did.
func (a *agent) logRefused(reason error) {
	if suppressed, ok := a.refuse.allow(); ok {
		text := reason.Error()
		if len(text) > maxReasonLog {
			text = strings.ToValidUTF8(text[:maxReasonLog], "") + "..."
		}
		a.Logger.Warn("a status request was refused", "reason", text, "alsoRefusedSince", suppressed)
	}
}

// rateLimit lets one event through in every period and counts the ones it holds
// back.
type rateLimit struct {
	every time.Duration
	now   func() time.Time

	mu         sync.Mutex
	last       time.Time
	suppressed int
}

// allow reports whether the event may be logged, and how many were held back since
// the last one that was.
func (r *rateLimit) allow() (suppressed int, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if !r.last.IsZero() && now.Sub(r.last) < r.every {
		r.suppressed++
		return 0, false
	}
	suppressed, r.suppressed, r.last = r.suppressed, 0, now
	return suppressed, true
}
