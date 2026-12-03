//go:build conformance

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

package conformance

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/app"
	"github.com/mohanedmoh/treebind/test/conformance/facts"
	"github.com/mohanedmoh/treebind/test/utils"
)

// The checks of failure and the writer lock (group 3), the ones that need no access to a node: test/e2e has those that kill or
// freeze the agent from its node. A sync pod is deleted, the StatefulSet rolled and a second agent started on the claim, while the
// application writes, and what is judged is what everyone who may read the cluster sees: the files on the remote and their history,
// the sync pods, the log of each agent and the status of each Treebind, and the slots of the writer lock (docs/adr/0012) through a
// pod that mounts the claim read-only.
//
// The checks run on the claim and the remote of the definition of done. Its last check deleted the Treebind, and has to be its last,
// so each check of this group begins by making the Treebind again with the same spec (treebindBack), which a Treebind that is made
// again on a claim that holds its checkout takes up.
const (
	// standbyName is the second Treebind, on the claim and the subPath of the first, and standbySyncPod its sync pod.
	standbyName    = treebindName + "-standby"
	standbySyncPod = standbyName + "-sync-0"
	// statefulSetName is the StatefulSet of the sync pod of the Treebind, and agentContainer the container of the agent in a sync
	// pod (internal/controller).
	statefulSetName = treebindName + "-sync"
	agentContainer  = "agent"

	// peekPodName is the pod that lists the slots of the writer lock. The agents keep the lock beside the synced directory, in
	// .treebind at the root of the claim, which the pod of the application does not mount, in a directory that is the agent's own:
	// the pod mounts the whole claim read-only and runs as root, the user of busybox. It is not privileged.
	peekPodName = "conformance-peek"
	peekMount   = "/vol"
	peekLockDir = peekMount + "/.treebind/lock"

	// The directories of the claim that the checks write in, one each, so that no file of one check can stand for another's.
	deleteDir  = "failure-delete"
	rolloutDir = "failure-rollout"
	standbyDir = "failure-standby"

	// burstEvery is the time between two files of a burst, and burstAfter how many files a burst writes after the agent of the new
	// sync pod took the lock, before it is stopped: what the application writes then is written while no agent had it before.
	burstEvery = 200 * time.Millisecond
	burstAfter = 3

	// lockBeat is how often the holder of the writer lock makes a slot and a contender looks, a third of the TTL of the lock
	// (internal/agent/lock). No setting changes either.
	lockBeat = app.DefaultLockTTL / 3
	// standbyWatch is how long the second agent is watched once it has passed its checks of the volume: the TTL, after which it would
	// take a lock over whose holder it saw give no sign, and two looks more. It is the time of the lock and not a wait for the
	// class, so TIMEOUT_SCALE does not change it.
	standbyWatch = app.DefaultLockTTL + 2*lockBeat
	// lookEvery is the time between two looks at who writes, while a check watches a rollout.
	lookEvery = time.Second

	// The waits of the group. A pod that a check makes starts within startsWithin. A wait for the sync is as long as the ones of the
	// definition of done, and a new agent has the TTL of the lock, for a holder that was killed before it gave the lock up, and the
	// start of its pod. checks.Definitions gives each check the sum of its waits and a minute more.
	backInSyncWithin  = 3 * time.Minute
	startsWithin      = 2 * time.Minute
	firstCommitWithin = 2 * time.Minute
	lockAgainWithin   = 2 * time.Minute
	burstMoreWithin   = time.Minute
	settleWithin      = 3 * time.Minute
	goneWithin        = 2 * time.Minute
	standbySaysWithin = time.Minute
)

// The statuses of a condition that the checks of the group read.
const (
	conditionTrue  = "True"
	conditionFalse = "False"
)

// cannotGoOn ends a check that cannot begin where it has to, because an earlier check failed and left the Treebind so: the check is
// skipped and says why, and the run goes on.
type cannotGoOn struct{ reason string }

func (c *cannotGoOn) Error() string { return c.reason }

// syncPodDeletedInABurst deletes the sync pod at once while the application writes a burst of files and the agent commits it.
func syncPodDeletedInABurst(ctx context.Context) error {
	before, err := treebindBack(ctx)
	if err != nil {
		return err
	}
	base, err := run.repository(ctx).Tip()
	if err != nil {
		return fmt.Errorf("read the tip of the remote: %w", err)
	}
	_, err = burstAround(ctx, before, base, deleteDir, "the sync pod was deleted at once", func(ctx context.Context) error {
		// kubectl makes a grace period of 0 one of a second unless the deletion is forced. Forced, the pod leaves the API at once and
		// the StatefulSet makes the next one, while the kubelet may still be stopping the agent of the one before.
		_, err := kubectl(ctx, "-n", run.namespace, "delete", "pod", syncPodName, "--grace-period=0", "--force", "--wait=false")
		return err
	})
	return err
}

// rolloutInABurst rolls the StatefulSet of the Treebind while the application writes a burst of files, and looks every second, from
// before the rollout until the sync has settled, at who writes.
func rolloutInABurst(ctx context.Context) (err error) {
	before, err := treebindBack(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if cleanErr := removeExtrasAfter(); cleanErr != nil && err == nil {
			err = cleanErr
		}
	}()
	if err := startPeek(ctx); err != nil {
		return err
	}
	// The looks begin after the tip is read that the history is judged from, so that every tip they see is in it.
	base, err := run.repository(ctx).Tip()
	if err != nil {
		return fmt.Errorf("read the tip of the remote: %w", err)
	}
	// One listing before the rollout has to show the agent that holds the lock: the next holder removes its slots, and the looks that
	// follow could miss them.
	var slots []facts.Slot
	if err := readUntilItAnswers(ctx, "the writer lock to be listed", func(ctx context.Context) (err error) {
		slots, err = readSlots(ctx)
		return err
	}); err != nil {
		return err
	}
	looks := startLooking(ctx, slots)
	defer looks.stop()
	result, err := burstAround(ctx, before, base, rolloutDir, "the StatefulSet was rolled", func(ctx context.Context) error {
		_, err := kubectl(ctx, "-n", run.namespace, "rollout", "restart", "statefulset/"+statefulSetName)
		return err
	})
	looks.stop()
	if err != nil {
		return err
	}
	return looks.oneWriter(result, before)
}

// secondAgentWaits starts a second Treebind on the claim and the subPath of the first, watches its agent wait for the writer lock
// while the application writes and the first commits, and deletes it, after which the first goes on.
func secondAgentWaits(ctx context.Context) (err error) {
	first, err := treebindBack(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if cleanErr := removeExtrasAfter(); cleanErr != nil && err == nil {
			err = cleanErr
		}
	}()
	if err := startPeek(ctx); err != nil {
		return err
	}
	base, err := run.repository(ctx).Tip()
	if err != nil {
		return fmt.Errorf("read the tip of the remote: %w", err)
	}

	step("making a second Treebind on the claim and the subPath of the first")
	manifest, err := standbyManifest()
	if err != nil {
		return err
	}
	if _, err := kubectlStdin(ctx, manifest, "apply", "-f", "-"); err != nil {
		return fmt.Errorf("make the second Treebind: %w", err)
	}
	err = waitFor(ctx, "the agent of the second Treebind to pass its checks of the volume", startsWithin,
		func(ctx context.Context) (bool, string, error) {
			logs, err := kubectl(ctx, "-n", run.namespace, "logs", standbySyncPod, "-c", agentContainer)
			if err != nil {
				return false, err.Error(), nil
			}
			return facts.VolumeChecked(logs), "its log does not say that the probe of the volume passed", nil
		})
	if err != nil {
		return explain(err, func(ctx context.Context) string { return lastEvent(ctx, "Pod", standbySyncPod) })
	}
	waiting := time.Now()

	want := map[string]string{standbyDir + "/while-the-second-waits.txt": "written while a second agent waited for the lock"}
	if err := writeFiles(ctx, want); err != nil {
		return err
	}
	step(fmt.Sprintf("watching the second agent wait for the writer lock for %s", standbyWatch))
	var lock facts.LockSeen
	problems, err := watchStandby(ctx, &lock, first, waiting.Add(standbyWatch))
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return fail("while the second agent was watched for %s: %s", standbyWatch, strings.Join(problems, "; "))
	}
	if err := standbySays(ctx); err != nil {
		return err
	}
	tip, at, err := settled(ctx, standbyDir, want)
	if err != nil {
		return err
	}
	if _, err := cameOnce(ctx, base, tip, want, at); err != nil {
		return err
	}

	step("deleting the second Treebind, and writing a file once it is gone")
	if err := removeStandby(ctx); err != nil {
		return err
	}
	after := map[string]string{standbyDir + "/after-the-second.txt": "written after the second Treebind was deleted"}
	if err := writeFiles(ctx, after); err != nil {
		return err
	}
	maps.Copy(want, after)
	if tip, at, err = settled(ctx, standbyDir, want); err != nil {
		return err
	}
	if _, err := cameOnce(ctx, base, tip, want, at); err != nil {
		return err
	}
	return firstHeldOn(ctx, &lock, first)
}

// treebindBack makes the Treebind of the run again, as the definition of done had it, after it has removed what an earlier check of
// the group may have left, and waits until its sync pod is ready, its agent says that it holds the writer lock, and the Treebind says
// that the volume and the repository agree at the tip of the remote: nothing waits to be synced when the check begins. A Treebind
// that does not come back is a failure of the check, or, after an earlier check of the group failed, the reason that this one cannot
// go on.
func treebindBack(ctx context.Context) (agentNow, error) {
	step("making the Treebind of the run again on the claim, and waiting for its agent to hold the writer lock")
	if err := removeExtras(ctx); err != nil {
		return agentNow{}, err
	}
	if _, err := kubectlStdin(ctx, treebindManifest(), "apply", "-f", "-"); err != nil {
		return agentNow{}, fmt.Errorf("make the Treebind again: %w", err)
	}
	var agent agentNow
	err := waitFor(ctx, "the sync pod of the Treebind to be ready with its agent holding the writer lock, and the Treebind in sync",
		backInSyncWithin, func(ctx context.Context) (bool, string, error) {
			now, seen := lookAtAgent(ctx, syncPodName)
			agent = now
			if !now.ready || !now.holds {
				return false, seen, nil
			}
			tip, state, err := syncNow(ctx)
			if err != nil {
				return false, err.Error(), nil
			}
			return facts.InSync(state, tip), seen + "; " + describeSync(state, tip), nil
		})
	if _, ok := errors.AsType[*checkFailure](err); ok {
		if earlier := lastFailed(); earlier != "" {
			return agentNow{}, &cannotGoOn{reason: facts.NotBackInSync(earlier)}
		}
		return agentNow{}, explain(err, syncAgentSays)
	}
	return agent, err
}

// lastFailed is the last check of the group that failed, or nothing: a check of another group answers for nothing of this one.
func lastFailed() string { return facts.LastFailed(run.recorder.Checks(), failureGroup) }

// failureGroup is the group of the names of the checks of failure and the writer lock (checks.Definitions).
const failureGroup = "failure"

// syncNow reads the tip of the remote and what the Treebind says of the sync.
func syncNow(ctx context.Context) (string, facts.SyncState, error) {
	tip, err := run.repository(ctx).Tip()
	if err != nil {
		return "", facts.SyncState{}, err
	}
	output, err := get(ctx, run.namespace, "treebind/"+treebindName, facts.SyncStatePath)
	if err != nil {
		return "", facts.SyncState{}, err
	}
	return tip, facts.ParseSyncState(output), nil
}

// describeSync says in words what the Treebind says of the sync, against the tip of the remote.
func describeSync(state facts.SyncState, tip string) string {
	return fmt.Sprintf("Synced is %s with the reason %s at %s, the tip is %s, and Ready is %s", orNone(state.Synced), orNone(state.Reason),
		orNone(shortID(state.Commit)), shortID(tip), orNone(state.Ready))
}

// agentNow is a sync pod and its agent as one look sees them: the pod, whether its agent runs, is ready and how often it was started
// again, and the holder and the epoch of the writer lock that the agent says it took.
type agentNow struct {
	uid, restarts  string
	running, ready bool
	holder         string
	epoch          uint64
	holds          bool
}

// agentPodPath is the jsonpath that lookAtAgent reads a sync pod with.
const agentPodPath = `{.metadata.uid}{"|"}{.status.containerStatuses[?(@.name=="agent")].ready}{"|"}` +
	`{.status.containerStatuses[?(@.name=="agent")].restartCount}{"|"}` +
	`{.status.containerStatuses[?(@.name=="agent")].state.running.startedAt}`

// readAgent reads a sync pod and the log of its agent once, and returns them. A pod that is not there has no uid, and one whose agent
// does not run has no log. The error is that of a look that the cluster did not answer.
func readAgent(ctx context.Context, pod string) (now agentNow, logs string, err error) {
	output, err := kubectl(ctx, "-n", run.namespace, "get", "pod", pod, "--ignore-not-found", "-o", "jsonpath="+agentPodPath)
	if err != nil {
		return agentNow{}, "", err
	}
	fields := strings.Split(strings.TrimSpace(output), "|")
	if len(fields) != 4 || fields[0] == "" {
		return agentNow{}, "", nil
	}
	now = agentNow{uid: fields[0], ready: fields[1] == "true", restarts: fields[2], running: fields[3] != ""}
	if !now.running {
		return now, "", nil
	}
	if logs, err = kubectl(ctx, "-n", run.namespace, "logs", pod, "-c", agentContainer); err != nil {
		return now, "", err
	}
	now.holder, now.epoch, now.holds = facts.LockTaken(logs)
	return now, logs, nil
}

// lookAtAgent reads a sync pod and the log of its agent once, and says what it saw.
func lookAtAgent(ctx context.Context, pod string) (agentNow, string) {
	now, _, err := readAgent(ctx, pod)
	switch {
	case err != nil:
		return now, err.Error()
	case now.uid == "":
		return now, "there is no pod " + pod
	case !now.running:
		return now, "the agent of the pod " + pod + " does not run yet"
	case !now.holds:
		return now, "the agent of the pod " + pod + " has not said that it holds the writer lock"
	}
	ready := "not ready"
	if now.ready {
		ready = "ready"
	}
	return now, fmt.Sprintf("the agent of the pod %s holds the writer lock as %s from the epoch %d, and is %s", pod, now.holder,
		now.epoch, ready)
}

// newAgent waits for a sync pod that is not the one before, whose agent says that it holds the writer lock, and fails when it took
// the lock at an epoch that is not above the one of the agent before it: the epochs of the lock only rise.
func newAgent(ctx context.Context, before agentNow) (agentNow, error) {
	var agent agentNow
	err := waitFor(ctx, "a new sync pod whose agent holds the writer lock", lockAgainWithin, func(ctx context.Context) (bool, string, error) {
		now, seen := lookAtAgent(ctx, syncPodName)
		agent = now
		if now.uid == before.uid {
			return false, "the sync pod is still the one from before", nil
		}
		return now.holds, seen, nil
	})
	if err != nil {
		return agent, explain(err, syncAgentSays)
	}
	if agent.epoch <= before.epoch {
		return agent, fail("the agent of the new sync pod took the writer lock at the epoch %d, which is not above the epoch %d of the "+
			"agent before it: the slots of the lock went back", agent.epoch, before.epoch)
	}
	return agent, nil
}

// removeExtras removes what a check of the group makes beside the Treebind of the run: the second Treebind and its sync pod, and the
// pod that lists the lock. Each check does it first and last, so that one that failed half way leaves nothing to the next.
func removeExtras(ctx context.Context) error {
	if err := removeStandby(ctx); err != nil {
		return err
	}
	if _, err := kubectl(ctx, "-n", run.namespace, "delete", "pod", peekPodName, "--ignore-not-found", "--wait=true",
		"--timeout=2m"); err != nil {
		return fmt.Errorf("remove the pod that lists the lock: %w", err)
	}
	return nil
}

// removeExtrasAfter is removeExtras at the end of a check, with a time of its own: the check may have ended because its time did.
func removeExtrasAfter() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	return removeExtras(ctx)
}

// removeStandby deletes the second Treebind and waits for its sync pod, which the garbage collector removes after it, to be gone.
// What the cluster does with an object of the suite is not the class's doing, so a wait that ends is the suite's failure.
func removeStandby(ctx context.Context) error {
	if _, err := kubectl(ctx, "-n", run.namespace, "delete", "treebind", standbyName, "--ignore-not-found", "--wait=true",
		"--timeout=2m"); err != nil {
		return fmt.Errorf("delete the second Treebind: %w", err)
	}
	err := waitFor(ctx, "the sync pod of the second Treebind to be removed", goneWithin, func(ctx context.Context) (bool, string, error) {
		output, err := kubectl(ctx, "-n", run.namespace, "get", "pod", standbySyncPod, "--ignore-not-found", "-o", "name")
		if err != nil {
			return false, err.Error(), nil
		}
		return strings.TrimSpace(output) == "", "the pod " + standbySyncPod + " is still there", nil
	})
	if failure, ok := errors.AsType[*checkFailure](err); ok {
		return errors.New(failure.reason)
	}
	return err
}

// standbyManifest is the Treebind of the run under the name of the second one: the same claim, subPath, placement and remote.
func standbyManifest() (string, error) {
	manifest := treebindManifest()
	from := "\n  name: " + treebindName + "\n"
	if !strings.Contains(manifest, from) {
		return "", errors.New("the manifest of the Treebind has no name to give the second one")
	}
	return strings.Replace(manifest, from, "\n  name: "+standbyName+"\n", 1), nil
}

// peekManifest is the pod that lists the slots of the writer lock. A claim that one node mounts at a time is mounted on the node of
// the pod of the application, so the pod goes where that one runs, by its label and without the name of a node.
func peekManifest() string {
	return fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata:
  name: %[1]s
  namespace: %[2]s
spec:
  terminationGracePeriodSeconds: 1
  affinity:
    podAffinity:
      requiredDuringSchedulingIgnoredDuringExecution:
      - labelSelector:
          matchLabels: {app.kubernetes.io/name: %[3]s}
        topologyKey: kubernetes.io/hostname
  containers:
  - name: peek
    image: %[4]s
    command: ["sh", "-c", "while true; do sleep 3600; done"]
    volumeMounts:
    - {name: data, mountPath: %[5]s, readOnly: true}
  volumes:
  - name: data
    persistentVolumeClaim:
      claimName: %[6]s
      readOnly: true
`, peekPodName, run.namespace, appLabel, appImage, peekMount, claimName)
}

// startPeek makes the pod that lists the slots of the writer lock, waits for it to run, and lists them once. A pod that cannot list
// them is the suite's failure, and says why: a server that maps root to another user does not let it.
func startPeek(ctx context.Context) error {
	step("starting a pod that lists the slots of the writer lock, on the node of the pod of the application")
	if _, err := kubectlStdin(ctx, peekManifest(), "apply", "-f", "-"); err != nil {
		return fmt.Errorf("make the pod that lists the lock: %w", err)
	}
	err := waitFor(ctx, "the pod that lists the lock to run", startsWithin, func(ctx context.Context) (bool, string, error) {
		output, err := get(ctx, run.namespace, "pod/"+peekPodName, `{.status.phase}{"|"}{.status.containerStatuses[0].ready}`)
		if err != nil {
			return false, err.Error(), nil
		}
		return output == "Running|true", "the pod is " + output, nil
	})
	if failure, ok := errors.AsType[*checkFailure](err); ok {
		return fmt.Errorf("%s; %s", failure.reason, lastEvent(ctx, "Pod", peekPodName))
	} else if err != nil {
		return err
	}
	if _, err := readSlots(ctx); err != nil {
		return fmt.Errorf("the pod that mounts the claim as root cannot list the writer lock (%v): a server that maps root to another "+
			"user, as an NFS export with root_squash does, keeps the suite from looking at the lock", err)
	}
	return nil
}

// readSlots lists the slots of the writer lock through the pod that mounts the claim.
func readSlots(ctx context.Context) ([]facts.Slot, error) {
	output, err := kubectl(ctx, "-n", run.namespace, "exec", peekPodName, "--", "sh", "-c", facts.SlotsScript(peekLockDir))
	if err != nil {
		return nil, err
	}
	return facts.ParseSlots(output)
}

// burst is the application writing files one after the other in a directory of its own until it is stopped, from a kubectl exec in
// its pod that prints the number of each file once it is written.
type burst struct {
	dir, stopFile string
	done          chan struct{}

	mu      sync.Mutex
	written int
	err     error
}

// startBurst starts a burst in the directory of the claim. A burst that nothing stops ends by itself once the waits that come before
// its stop have all run out.
func startBurst(ctx context.Context, dir string) (*burst, error) {
	most := int(scaled(firstCommitWithin+lockAgainWithin+burstMoreWithin) / burstEvery)
	b := &burst{dir: dir, stopFile: "/tmp/conformance-stop-" + dir, done: make(chan struct{})}
	script := facts.BurstScript(appMount, dir, b.stopFile, most, burstEvery)
	cmd := exec.CommandContext(ctx, "kubectl", "-n", run.namespace, "exec", appPodName, "--", "sh", "-c", script)
	cmd.WaitDelay = 5 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start the burst in the pod of the application: %w", err)
	}
	go func() {
		defer close(b.done)
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			if _, err := strconv.Atoi(strings.TrimSpace(lines.Text())); err == nil {
				b.mu.Lock()
				b.written++
				b.mu.Unlock()
			}
		}
		// The output is read to its end before the wait, as the pipe asks. kubectl ends with the code of the command in the pod, and a
		// write that the volume refused is the class's doing.
		if err := cmd.Wait(); err != nil {
			failure := fmt.Errorf("the burst in the pod of the application failed: %s", oneLine(stderr.String(), err))
			if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == facts.BurstWriteFailed {
				failure = fail("the application could not write a file of the burst on the volume: %s", oneLine(stderr.String(), err))
			}
			// kubectl is killed when the context of the check ends: the burst then ended with the check, which says how it ended (an
			// interrupt, or its time), and did not fail.
			if ctx.Err() != nil {
				failure = fmt.Errorf("the burst ended with the check: %w", ctx.Err())
			}
			b.mu.Lock()
			b.err = failure
			b.mu.Unlock()
		}
	}()
	return b, nil
}

// count is how many files the burst has written.
func (b *burst) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.written
}

// ended says whether the burst has ended, and how.
func (b *burst) ended() (bool, error) {
	select {
	case <-b.done:
		b.mu.Lock()
		defer b.mu.Unlock()
		return true, b.err
	default:
		return false, nil
	}
}

// files are the files that the burst wrote, by their paths in the repository, with what it wrote in each. The script ends at a write
// that fails, so the files it said it wrote are the first ones.
func (b *burst) files() map[string]string {
	files := map[string]string{}
	for i := range b.count() {
		files[facts.BurstFile(b.dir, i)] = facts.BurstContent(b.dir, i)
	}
	return files
}

// endedEarly is the error of a burst that ended before the check stopped it: a write that the application could not make, which
// fails the check, or what ended it, which is the suite's failure.
func (b *burst) endedEarly(err error, before string) error {
	if failure, ok := errors.AsType[*checkFailure](err); ok {
		return failure
	}
	if err == nil {
		return fmt.Errorf("the burst wrote the most files that it may, %d, %s", b.count(), before)
	}
	return fmt.Errorf("the burst ended after %d files, %s: %w", b.count(), before, err)
}

// more waits for the burst to have written the files.
func (b *burst) more(ctx context.Context, files int) error {
	return waitFor(ctx, fmt.Sprintf("the burst to write %d files", files), burstMoreWithin, func(context.Context) (bool, string, error) {
		if b.count() >= files {
			return true, "", nil
		}
		if ended, err := b.ended(); ended {
			return false, "", b.endedEarly(err, fmt.Sprintf("before it wrote %d", files))
		}
		return false, fmt.Sprintf("the burst has written %d files", b.count()), nil
	})
}

// stop stops the burst and waits for it to end, with a time of its own, as it is called when a check ends however it ended. It can
// be called again.
func (b *burst) stop() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, touchErr := kubectl(ctx, "-n", run.namespace, "exec", appPodName, "--", "touch", b.stopFile)
	select {
	case <-b.done:
	case <-ctx.Done():
		return fmt.Errorf("the burst in the pod of the application did not stop (%v)", touchErr)
	}
	_, err := b.ended()
	return err
}

// burstResult is what burstAround saw: the tip of the remote before the burst, which it was given, and after it, the commits between
// them, and the agent of the new sync pod.
type burstResult struct {
	base, tip string
	commits   []facts.Commit
	agent     agentNow
}

// burstAround has the application write a burst of files, and once the agent has begun to commit them, disrupts the sync while the
// burst goes on. It waits for a new sync pod whose agent takes the writer lock again at a higher epoch, lets the burst write a few
// files more and stops it, waits for every file to be on the remote and the Treebind to be in sync, and fails when the history of the
// remote, from base on, does not add each file once and whole. what says in words what disrupt did.
func burstAround(ctx context.Context, before agentNow, base, dir, what string, disrupt func(context.Context) error) (
	result burstResult, err error) {
	result.base = base
	step("writing a burst of files in " + dir + " in the pod of the application, a file every " + burstEvery.String())
	b, err := startBurst(ctx, dir)
	if err != nil {
		return result, err
	}
	defer func() {
		if stopErr := b.stop(); stopErr != nil && err == nil {
			err = stopErr
		}
	}()
	committed, err := burstOnRemote(ctx, b)
	if err != nil {
		return result, err
	}
	atDisrupt := b.count()
	step(fmt.Sprintf("%s, with %d files of the burst written and %d of them on the remote", what, atDisrupt, committed))
	if err := disrupt(ctx); err != nil {
		return result, err
	}
	if result.agent, err = newAgent(ctx, before); err != nil {
		return result, err
	}
	atLock := b.count()
	if err := b.more(ctx, atLock+burstAfter); err != nil {
		return result, err
	}
	if err := b.stop(); err != nil {
		return result, err
	}
	written := b.count()
	progress("the burst wrote %d files: %d before %s, %d of them on the remote then, and %d after the agent of the new sync pod "+
		"took the writer lock at the epoch %d", written, atDisrupt, what, committed, written-atLock, result.agent.epoch)
	want := b.files()
	var at map[string]string
	if result.tip, at, err = settled(ctx, dir, want); err != nil {
		return result, err
	}
	result.commits, err = cameOnce(ctx, result.base, result.tip, want, at)
	return result, err
}

// burstOnRemote waits for a file of the burst to be on the remote, which says that the agent is committing the burst, and returns
// how many are.
func burstOnRemote(ctx context.Context, b *burst) (int, error) {
	committed := 0
	err := waitFor(ctx, "a file of the burst to be on the remote", firstCommitWithin, func(ctx context.Context) (bool, string, error) {
		if ended, err := b.ended(); ended {
			return false, "", b.endedEarly(err, "before one was on the remote")
		}
		output, err := run.repository(ctx).Remote.Shell("git -C " + remoteRepository + " ls-tree -r --name-only refs/heads/" + branch +
			" -- " + utils.ShellQuote(b.dir))
		if err != nil {
			return false, err.Error(), nil
		}
		committed = len(utils.GetNonEmptyLines(output))
		return committed > 0, fmt.Sprintf("%d files of the burst are written and none is on the remote", b.count()), nil
	})
	return committed, explain(err, syncAgentSays)
}

// settled waits for every file that the application wrote in the directory to be on the remote with what it wrote, and for the
// Treebind to say that the volume and the repository agree at the tip of the remote, and returns the tip and the files of the
// directory at it.
func settled(ctx context.Context, dir string, want map[string]string) (tip string, at map[string]string, err error) {
	step("waiting for every file to be on the remote and the Treebind to say that it is in sync at the tip")
	err = waitFor(ctx, "every file that the application wrote to be on the remote and the Treebind to be in sync at its tip",
		settleWithin, func(ctx context.Context) (bool, string, error) {
			now, err := run.repository(ctx).Tip()
			if err != nil {
				return false, err.Error(), nil
			}
			contents, err := contentsAt(ctx, now, dir)
			if err != nil {
				return false, err.Error(), nil
			}
			tip, at = now, contents
			there := 0
			for path, content := range want {
				if contents[path] == content {
					there++
				}
			}
			if there < len(want) {
				return false, fmt.Sprintf("%d of the %d files are on the remote with what was written", there, len(want)), nil
			}
			output, err := get(ctx, run.namespace, "treebind/"+treebindName, facts.SyncStatePath)
			if err != nil {
				return false, err.Error(), nil
			}
			state := facts.ParseSyncState(output)
			return facts.InSync(state, now), "every file is on the remote; " + describeSync(state, now), nil
		})
	return tip, at, explain(err, syncAgentSays)
}

// contentsAt reads the files of a directory of the repository at a commit.
func contentsAt(ctx context.Context, rev, dir string) (map[string]string, error) {
	// git grep matches every line of every file, and ends with 1 when it matches none.
	output, err := run.repository(ctx).Remote.Shell("git -C " + remoteRepository + " grep --no-color -I -e '' " + rev + " -- " +
		utils.ShellQuote(dir) + "; [ $? -le 1 ]")
	if err != nil {
		return nil, fmt.Errorf("read the files of the remote: %w", err)
	}
	return facts.ParseContents(output, rev)
}

// cameOnce reads the history of the remote from the base to the tip, and fails the check when a file that the application wrote did
// not come to it once and whole.
func cameOnce(ctx context.Context, base, tip string, want, at map[string]string) ([]facts.Commit, error) {
	output, err := run.repository(ctx).Remote.Shell("git -C " + remoteRepository + " log --no-renames --name-status --format=" +
		utils.ShellQuote(facts.HistoryFormat) + " " + base + ".." + tip)
	if err != nil {
		return nil, fmt.Errorf("read the history of the remote: %w", err)
	}
	commits, err := facts.ParseHistory(output)
	if err != nil {
		return nil, fmt.Errorf("read the history of the remote: %w", err)
	}
	if problems := facts.CommittedOnce(base, commits, want, at); len(problems) > 0 {
		return nil, fail("the %d files that the application wrote did not come to the remote once and whole: %s", len(want),
			strings.Join(problems, "; "))
	}
	return commits, nil
}

// writeFiles writes files in the pod of the application, as it does, each in a directory of the claim that it makes when it is not
// there.
func writeFiles(ctx context.Context, files map[string]string) error {
	for path, content := range files {
		target := appPath(path)
		directory := target[:strings.LastIndex(target, "/")]
		if _, err := kubectl(ctx, "-n", run.namespace, "exec", appPodName, "--", "sh", "-c", "mkdir -p "+utils.ShellQuote(directory)+
			" && echo "+utils.ShellQuote(content)+" > "+utils.ShellQuote(target)); err != nil {
			return fmt.Errorf("write %s in the pod of the application: %w", path, err)
		}
	}
	return nil
}

// looks are the looks at who writes, every second while a check watches: the sync pods, the slots of the writer lock, and the tip of
// the remote.
type looks struct {
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once

	mu        sync.Mutex
	taken     int
	pods      [][]facts.Pod
	lock      facts.LockSeen
	lockReads int
	tips      []string
	lastErr   string
}

// startLooking begins to look, until stop, with the slots of a listing of the lock that was taken before.
func startLooking(ctx context.Context, slots []facts.Slot) *looks {
	ctx, cancel := context.WithCancel(ctx)
	l := &looks{cancel: cancel, done: make(chan struct{})}
	l.lock.Add(slots)
	go func() {
		defer close(l.done)
		every := time.NewTicker(lookEvery)
		defer every.Stop()
		for {
			l.look(ctx)
			select {
			case <-ctx.Done():
				return
			case <-every.C:
			}
		}
	}()
	return l
}

// look takes one look. A part of it that fails is left out of what was seen, and the last failure is kept to say why, if no look
// saw anything.
func (l *looks) look(ctx context.Context) {
	output, podsErr := kubectl(ctx, "-n", run.namespace, "get", "pods", "-l", syncSelector(treebindName), "-o", "jsonpath="+facts.PodsFormat)
	var pods []facts.Pod
	if podsErr == nil {
		pods, podsErr = facts.ParsePods(output)
	}
	slots, slotsErr := readSlots(ctx)
	tip, tipErr := run.repository(ctx).Tip()
	if ctx.Err() != nil {
		// A look that the end of the watch cut short says nothing.
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.taken++
	if podsErr == nil {
		l.pods = append(l.pods, pods)
	}
	if slotsErr == nil {
		l.lock.Add(slots)
		l.lockReads++
	}
	if tipErr == nil {
		l.tips = append(l.tips, tip)
	}
	for _, err := range []error{podsErr, slotsErr, tipErr} {
		if err != nil {
			l.lastErr = err.Error()
		}
	}
}

// stop ends the looks and waits for the one that runs. It can be called again.
func (l *looks) stop() {
	l.once.Do(func() {
		l.cancel()
		<-l.done
	})
}

// oneWriter judges the looks of a rollout: never two sync pods ready, never a slot of the lock that an agent made after another took
// it over, never a tip of the remote that does not descend from the one before, and a slot of the agent before the rollout, which
// the listing before it shows. Looks that did not see the slots of the agent after it did not look, which is the suite's failure.
func (l *looks) oneWriter(result burstResult, before agentNow) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.pods) == 0 || l.lockReads == 0 || len(l.tips) == 0 {
		return fmt.Errorf("the suite could not look at who writes: of %d looks, %d listed the pods, %d the lock and %d read the tip; "+
			"the last failure: %s", l.taken, len(l.pods), l.lockReads, len(l.tips), l.lastErr)
	}
	holders := l.lock.Holders()
	// The agent of the new sync pod holds the lock until the end, so looks that list the lock see its slots: when they did not, they
	// did not look, which is the suite's failure.
	if !slices.Contains(holders, result.agent.holder) {
		return fmt.Errorf("the looks did not list the writer lock after the agent of the new sync pod took it as %s; they saw %s; "+
			"the last failure: %s", result.agent.holder, strings.Join(holders, ", "), l.lastErr)
	}
	problems := facts.ReadyTogether(l.pods)
	problems = append(problems, l.lock.TwoHolders()...)
	if !slices.Contains(holders, before.holder) {
		problems = append(problems, fmt.Sprintf("the agent that said it held the lock before the rollout, %s, had no slot of it",
			before.holder))
	}
	problems = append(problems, facts.Forward(result.base, result.commits, l.tips)...)
	if len(problems) > 0 {
		return fail("%d looks, a second apart, did not see one writer at a time: %s", l.taken, strings.Join(problems, "; "))
	}
	progress("%d looks, a second apart, saw one writer at a time: the holders %s, in turn", l.taken, strings.Join(holders, ", "))
	return nil
}

// syncSelector selects the sync pods of a Treebind (internal/controller).
func syncSelector(name string) string {
	return "app.kubernetes.io/component=sync-agent,app.kubernetes.io/instance=" + name
}

// watchStandby looks, until the time, at the second agent and at the lock: the second agent takes no slot, says in its log nothing
// that only the holder of the lock does, and its Treebind is not ready. It returns what it found wrong, at the first look that found
// it.
func watchStandby(ctx context.Context, lock *facts.LockSeen, first agentNow, until time.Time) ([]string, error) {
	reads, logReads, lastErr := 0, 0, ""
	for time.Now().Before(until) {
		if slots, err := readSlots(ctx); err == nil {
			lock.Add(slots)
			reads++
		} else {
			lastErr = err.Error()
		}
		for _, holder := range lock.HoldersFrom(first.epoch) {
			if holder != first.holder {
				return []string{fmt.Sprintf("the writer lock has a slot of %s, %s, after the first agent took it as %s at the epoch %d",
					holder, whose(holder), first.holder, first.epoch)}, nil
			}
		}
		if logs, err := kubectl(ctx, "-n", run.namespace, "logs", standbySyncPod, "-c", agentContainer); err == nil {
			logReads++
			if steps := facts.StepsTaken(logs); len(steps) > 0 {
				return []string{"the agent of the second Treebind did more than wait: " + steps[0]}, nil
			}
		} else {
			lastErr = err.Error()
		}
		if ready, err := get(ctx, run.namespace, "treebind/"+standbyName, `{.status.conditions[?(@.type=="Ready")].status}`); err == nil &&
			ready == conditionTrue {
			return []string{"the second Treebind is ready, which its agent is only once it has synced"}, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * lookEvery):
		}
	}
	if reads == 0 || logReads == 0 {
		return nil, fmt.Errorf("the suite could not watch the second agent: %d listings of the lock and %d reads of its log answered; "+
			"the last failure: %s", reads, logReads, lastErr)
	}
	// The watch ends with a read of the agent that the cluster answers, its log and how often it was started again: an agent that was
	// started again has a log of its start only, and a waiting agent stops only when it fails or its lock was lost.
	var standby agentNow
	var logs string
	if err := readUntilItAnswers(ctx, "the second agent to be read", func(ctx context.Context) (err error) {
		standby, logs, err = readAgent(ctx, standbySyncPod)
		return err
	}); err != nil {
		return nil, err
	}
	if steps := facts.StepsTaken(logs); len(steps) > 0 {
		return []string{"the agent of the second Treebind did more than wait: " + steps[0]}, nil
	}
	if standby.uid == "" || !standby.running || standby.restarts != "0" {
		return []string{fmt.Sprintf("the agent of the second Treebind did not wait for the whole watch: its pod is %s, its agent runs: "+
			"%t, and it was started again %s times", orNone(standby.uid), standby.running, orNone(standby.restarts))}, nil
	}
	problems := lock.TwoHolders()
	if !slices.Contains(lock.HoldersFrom(first.epoch), first.holder) {
		problems = append(problems, fmt.Sprintf("no slot of the first agent, %s, was seen", first.holder))
	}
	return problems, nil
}

// whose names the agent of a holder of the writer lock that is not the first agent.
func whose(holder string) string {
	switch {
	case facts.HolderOf(holder, standbySyncPod):
		return "the agent of the second Treebind"
	case facts.HolderOf(holder, syncPodName):
		return "an agent of the first Treebind that started after it"
	default:
		return "an agent of neither Treebind"
	}
}

// standbyPath reads what the second Treebind says of its agent: Ready, Synced with its reason and message, and AgentUnreachable.
const standbyPath = `{.status.conditions[?(@.type=="Ready")].status}{"|"}{.status.conditions[?(@.type=="Synced")].status}{"|"}` +
	`{.status.conditions[?(@.type=="AgentUnreachable")].status}{"|"}{.status.conditions[?(@.type=="Synced")].reason}{"|"}` +
	`{.status.conditions[?(@.type=="Synced")].message}`

// standbySays waits for the status of the second Treebind to say that its agent waits: the operator read its report
// (AgentUnreachable False), which says that no step has failed and the lock, the checkout or the first pull is still to come
// (Synced Unknown with SyncPending), and it is not ready.
func standbySays(ctx context.Context) error {
	var message string
	err := waitFor(ctx, "the second Treebind to say in its status that its agent waits", standbySaysWithin,
		func(ctx context.Context) (bool, string, error) {
			output, err := get(ctx, run.namespace, "treebind/"+standbyName, standbyPath)
			if err != nil {
				return false, err.Error(), nil
			}
			fields := strings.SplitN(output, "|", 5)
			for len(fields) < 5 {
				fields = append(fields, "")
			}
			ready, synced, unreachable, reason := fields[0], fields[1], fields[2], fields[3]
			message = fields[4]
			seen := fmt.Sprintf("Ready is %s, Synced is %s with the reason %s, and AgentUnreachable is %s", orNone(ready),
				orNone(synced), orNone(reason), orNone(unreachable))
			return ready == conditionFalse && synced == "Unknown" && reason == "SyncPending" && unreachable == conditionFalse, seen, nil
		})
	if err == nil {
		progress("the second Treebind says: Synced Unknown, SyncPending: %s", message)
	}
	return err
}

// firstHeldOn checks that the first agent held the writer lock through the check: its pod is the one it was, its agent was not
// started again, the log says the same holder and epoch, and no slot of the lock was made by another.
func firstHeldOn(ctx context.Context, lock *facts.LockSeen, first agentNow) error {
	var now agentNow
	if err := readUntilItAnswers(ctx, "the first agent to be read", func(ctx context.Context) (err error) {
		now, _, err = readAgent(ctx, syncPodName)
		return err
	}); err != nil {
		return err
	}
	if now.uid != first.uid || now.restarts != first.restarts || now.holder != first.holder || now.epoch != first.epoch {
		return fail("the first agent did not hold the writer lock through the check: its pod is %s and was %s, its agent was "+
			"started again %s times and was %s times, and it says it holds the lock as %s from the epoch %d, and said %s from %d",
			orNone(now.uid), first.uid, orNone(now.restarts), first.restarts, orNone(now.holder), now.epoch, first.holder, first.epoch)
	}
	var slots []facts.Slot
	if err := readUntilItAnswers(ctx, "the writer lock to be listed", func(ctx context.Context) (err error) {
		slots, err = readSlots(ctx)
		return err
	}); err != nil {
		return err
	}
	lock.Add(slots)
	problems := lock.TwoHolders()
	if holders := lock.HoldersFrom(first.epoch); !slices.Equal(holders, []string{first.holder}) {
		problems = append(problems, fmt.Sprintf("the slots of the writer lock are of %s, and only %s held it", strings.Join(holders, ", "),
			first.holder))
	}
	if len(problems) > 0 {
		return fail("%s", strings.Join(problems, "; "))
	}
	return nil
}

// readUntilItAnswers reads until the cluster answers, for up to answerWithin, as kubectlUntilItAnswers does: a read that fails once
// is the cluster being slow, and not an answer about the class. A cluster that does not answer is the suite's failure, so the error
// is not a failure of the check.
func readUntilItAnswers(ctx context.Context, what string, read func(context.Context) error) error {
	err := waitFor(ctx, what, answerWithin, func(ctx context.Context) (bool, string, error) {
		if err := read(ctx); err != nil {
			return false, err.Error(), nil
		}
		return true, "", nil
	})
	if failure, ok := errors.AsType[*checkFailure](err); ok {
		return errors.New(failure.reason)
	}
	return err
}

// shortID is the beginning of a commit id, as a person reads it.
func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
