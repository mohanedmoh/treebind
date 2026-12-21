//go:build e2e
// +build e2e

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

package e2e

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"

	"github.com/mohanedmoh/treebind/test/utils"
)

// The specs of #121 take the node of the sync pod that holds the writer lock away while the application and a person with Git
// write on both sides, and check what the lock promises (docs/adr/0012): no two agents write at once, and the next one takes over
// with a higher epoch. A drain stops the agent with SIGTERM, and the agent gives the lock up, so the new sync pod takes it at
// once. A node that is lost does not stop the agent: the specs pause the container of the node with docker pause, which freezes
// its kubelet and every process of its pods where they are, as a partition or a virtual machine that is suspended leaves them, and
// which the cluster sees as it sees a node that lost its power or a spot instance that was taken back. They then do what
// docs/agent-status.md tells a person to do: see the node NotReady and the Treebind name it, and give the node the taint
// node.kubernetes.io/out-of-service, so that Kubernetes deletes the pod and the StatefulSet makes a new one on the other worker.
// That one waits a TTL of the lock for the heartbeat of the frozen agent, and takes over. The node is unpaused once the new agent
// syncs, and the frozen agent wakes up in a pod that is gone, with changes to sync on both sides: it has to find the lock lost and
// write nothing, which is the case that the lock is for (R-7).
//
// A pause, and not a stop of the container, because a node that is stopped and started again comes back without the processes of
// its pods, so that no agent wakes up, and the new sync pod sees the same in both cases: a heartbeat that stops.
//
// The claim is of the class nodesClass, which every node mounts, and the Treebind has no appSelector, so that the application and
// the remote run on the second worker while the sync pod runs on the first, and the application writes while the node of the sync
// pod is gone. spec.agent.nodeSelector names a label of the workers, which the specs put on the second one before they take the
// first away, so that the new sync pod has one place to go and the old one is not replaced by a change of the template.
const (
	// nodesSyncNodeLabel is the label of the workers that the sync pod of these specs may run on.
	nodesSyncNodeLabel = "e2e.treebind.example.org/sync"
	// lockWatch is the pod that prints the slots of the writer lock (lockWatchScript), on the second worker.
	lockWatch = "lock-watch"

	// outOfServiceTaint is what docs/agent-status.md and the message of SyncPodNodeNotReady ask a person to give a node that is
	// down: Kubernetes deletes the pods of a node that is not ready and has it, which a node that is only unreachable does not do
	// for a pod of a StatefulSet, and the StatefulSet makes the pod again.
	outOfServiceTaint = corev1.TaintNodeOutOfService + "=nodeshutdown:NoExecute"

	// holderDrainBound is how long kubectl drain has for the node of the sync pod: the agent ends the step in progress and gives the
	// lock up when it is told to stop, within the grace period of 30 seconds of its pod, and the replica of the operator on the
	// node may be evicted only once the other one is ready. On kind the drain took 7 seconds, of which the agent took under 2 to
	// stop. A PodDisruptionBudget that allowed no eviction would hold it until the bound.
	holderDrainBound = 2 * time.Minute
	// nodeLostBound is how long the node lifecycle controller has, after the kubelet of a node stops, to say that the node is not
	// ready: it waits for the grace period of a node, 50 seconds since Kubernetes 1.32, and looks every 5 seconds. It is also the
	// bound for a node that is unpaused to be ready again.
	nodeLostBound = 2 * time.Minute
	// nodeTakeoverBound is how long a new sync pod has, from the taint, to take the lock: the pod garbage collector deletes the
	// pod that the taint evicted at its next look, every 20 seconds, the new pod starts, and its agent sees the last slot of the
	// frozen one for a TTL from its first look and takes the lock at the look after, within 10 more seconds. On kind it took the
	// lock 39 seconds after the taint.
	nodeTakeoverBound = 3 * time.Minute

	// writeEvery is how long the writer of the specs waits between two rounds of a file in the pod of the application and a commit
	// from Git: longer than the settle time and about the interval of the sync, so that the agent commits, pushes and pulls between
	// them as well as while they are made.
	writeEvery = 4 * time.Second
)

// wroteLine is a line of the log of the agent that says that it wrote: a commit, a push, a pull that moved the checkout, a
// conflict that it resolved, or two sides that it brought together with no conflict (internal/agent/app). A pull that fails, as
// one that the fence stops does, writes nothing.
var wroteLine = regexp.MustCompile(`check=(Commit outcome=Passed .*committed|Push outcome=Passed .*pushed|` +
	`Pull outcome=Passed .*(advanced the checkout|resolved a conflict|brought the checkout and the repository together)|` +
	`Conflict outcome=Passed)`)

// holderNodeGoes is the Context of the specs of #121, which severalNodes calls with the workers that its BeforeAll chooses.
func holderNodeGoes(workers *nodesWorkers) {
	target := nodesTarget("lock")
	// written are the files that the specs write on either side, which both sides have to hold after each.
	written := []string{nodesSeedFile}
	BeforeAll(func() {
		seedNodesRepository(target)
		recordPushes(target)

		By("letting the sync pod run on the first worker only")
		allowSyncOn(workers.first)

		By("applying the claim of ReadWriteMany, the Treebind, and the pod of the application and the pod that watches the lock " +
			"on the second worker")
		applyManifest(holderNodesManifest(target, *workers))
	})
	AfterAll(func() { tearDownHolderNodes(target, *workers) })
	AfterEach(func() { diagnoseHolderNodes(target, *workers) })

	It("should let a drain of the node of the sync pod finish, and a new sync pod take the lock that the old one gave up, "+
		"with nothing lost", func() {
		written = append(written, drainTheHolder(target, *workers, written)...)
	})

	It("should give the lock of a sync pod whose node is lost to a new one after a TTL, and keep the old agent from writing when "+
		"it wakes up", func() {
		loseTheHolder(target, *workers, written)
	})
}

// drainTheHolder drains the first worker, where the sync pod runs and holds the writer lock, while files are written on both sides,
// and checks that no PodDisruptionBudget holds the drain, that the agent stops on request and gives the lock up, that a new sync pod
// on the second worker takes it at once with a higher epoch, so that one agent held it at a time, and that every file is on both
// sides, added once, and the Treebind is Synced again. It returns the files that it wrote.
func drainTheHolder(t syncTarget, w nodesWorkers, written []string) []string {
	before, _, epochBefore := holderReadyOn(t, w.first, "")
	Eventually(func(g Gomega) { t.expectSyncedAtTip(g, time.Time{}) }, dodReportBound).Should(Succeed())

	// The operator makes no PodDisruptionBudget, and one for a single replica could only let it go or hold every drain.
	By("checking that no PodDisruptionBudget can hold the eviction of the sync pod")
	budgets, err := utils.Run(exec.Command("kubectl", "get", "poddisruptionbudgets", "-n", t.namespace, "-o", "name"))
	Expect(err).NotTo(HaveOccurred(), "Failed to list the PodDisruptionBudgets")
	Expect(utils.GetNonEmptyLines(budgets)).To(BeEmpty(), "a PodDisruptionBudget in the namespace of the Treebind can hold a drain")

	// The pod of the agent that is drained is gone after the drain, and its log with it (followAgentLog).
	oldLog := followAgentLog(t)
	By("letting the sync pod run on the second worker as well")
	allowSyncOn(w.second)

	By("writing on both sides all along, and draining the first worker, which has to be done within " + holderDrainBound.String())
	writer := startWriting(t, "drain")
	drained := time.Now()
	_, err = utils.Run(exec.Command("kubectl", "drain", w.first, "--ignore-daemonsets", "--delete-emptydir-data",
		"--timeout="+holderDrainBound.String()))
	Expect(err).NotTo(HaveOccurred(), "the drain of the node of the sync pod was not done within %s", holderDrainBound)
	drainTook := time.Since(drained)

	By("checking in its log that the agent stopped on request, and did not lose the lock")
	logs := oldLog.logOfEndedContainer(Default)
	stopped, ok := timeOfLine(logs, "the agent stopped on request")
	Expect(ok).To(BeTrue(), "the agent did not say that it stopped on request:\n%s", logs)
	Expect(logs).NotTo(ContainSubstring("lost to another agent"), "the drained agent lost the lock")

	By("waiting for the new sync pod on the second worker to be ready, with the lock taken at once and a higher epoch")
	after, took, epochAfter := holderReadyOn(t, w.second, before.uid)
	ready := time.Now()
	Expect(epochAfter).To(BeNumerically(">", epochBefore), "the new agent took the lock with an epoch that is not higher")
	Expect(took).To(BeTemporally(">", stopped), "the new agent took the lock before the old one had stopped")
	// A released lock is taken at the first look. One whose holder went without a release is waited for a TTL from that look,
	// which comes after the container started, whose time is in whole seconds.
	Expect(took.Sub(after.started)).To(BeNumerically("<", failureLockTTL),
		"the new agent took the lock %s after its container started, as if the old one had not given it up", took.Sub(after.started))
	Expect(scheduledBy(t, after.uid)).To(Equal(scheduledByTheScheduler(t, w.second)))

	By("writing on both sides a little longer, and seeing every file on both sides, each added once, and Synced at the tip")
	writer.waitForRounds(2)
	files, lastRound := writer.stop()
	all := append(append([]string{}, written...), files...)
	expectBothSidesHold(t, all...)
	Eventually(func(g Gomega) { t.expectSyncedAtTip(g, lastRound) }, dodReportBound).Should(Succeed())
	synced := time.Now()
	t.expectAddedOnce(all)

	By("checking in the slots of the lock that the old agent gave it up, and the new one took it at the next slot")
	expectHandedOver(Default, watchedSlots(Default, t), epochBefore, epochAfter, true)
	_, _ = fmt.Fprintf(GinkgoWriter, "the drain took %s; the old agent stopped %s after it began, and the new one took the lock %s "+
		"after that, from epoch %d to %d, which is how long the sync was down; the new sync pod was ready %s, and the Treebind Synced "+
		"%s, after the drain began; %d files were written on both sides\n", drainTook.Round(time.Second),
		stopped.Sub(drained).Round(time.Millisecond), took.Sub(stopped).Round(time.Millisecond), epochBefore, epochAfter,
		ready.Sub(drained).Round(time.Second), synced.Sub(drained).Round(time.Second), len(files))

	By("letting the first worker take pods again")
	_, err = utils.Run(exec.Command("kubectl", "uncordon", w.first))
	Expect(err).NotTo(HaveOccurred(), "Failed to uncordon the first worker")
	return files
}

// loseTheHolder puts the sync pod back on the first worker and pauses that worker while its agent holds the writer lock, writes on
// both sides from then on, and does what a person does when a node is lost. It checks that the Treebind names the node, that a new
// sync pod on the second worker takes the lock only a TTL after the last heartbeat of the frozen agent, with a higher epoch, and
// syncs while the node is down, and that the frozen agent, once the node is unpaused, finds the lock lost and writes nothing: it
// makes no slot, its log says no commit, push or update, and the remote takes no push from its address. Every file is then on both
// sides, added once, and the Treebind is Synced again.
func loseTheHolder(t syncTarget, w nodesWorkers, written []string) {
	By("putting the sync pod back on the first worker: the label of the sync pod on it alone, and the pod deleted")
	denySyncOn(w.second)
	moved := t.syncPod(Default).uid
	_, err := utils.Run(exec.Command("kubectl", "delete", "pod", t.syncPodName(), "-n", t.namespace, "--timeout=2m"))
	Expect(err).NotTo(HaveOccurred(), "Failed to delete the sync pod")
	before, _, epochBefore := holderReadyOn(t, w.first, moved)

	// The writes stop before the pause, and the spec waits for the agent to have nothing to do, so that it is frozen between two
	// steps: a holder that is frozen in the middle of a step finishes it when it wakes up, which ADR 0012 gives as the limit of the
	// lock, and which the compare-and-swap of the push, the commit and the fast-forward is for (#106). The spec checks that a
	// holder that wakes up begins no step that writes.
	By("writing a file on each side, and waiting for both sides to hold them and for Synced at the tip")
	wrote := time.Now()
	files := []string{"before-loss-app.txt", "before-loss-git.txt"}
	t.appWrite(files[0], "written before the node was lost")
	Expect(t.pushFromGitOnTip(files[1], "pushed before the node was lost")).To(Succeed(), "Failed to push from Git")
	written = append(append([]string{}, written...), files...)
	expectBothSidesHold(t, written...)
	Eventually(func(g Gomega) { t.expectSyncedAtTip(g, wrote) }, dodReportBound).Should(Succeed())

	address := t.syncPodIP()
	// The stream of its log is open while the node is paused, and goes on when it is unpaused, until the container ends.
	oldLog := followAgentLog(t)
	By("letting the sync pod run on the second worker as well")
	allowSyncOn(w.second)

	By("pausing the container of the first worker, which freezes its kubelet and the agent that holds the lock where they are")
	pauseNode(w.first)
	// Taken once the pause has been made, so that what the agent did before is before it.
	frozen := time.Now()
	pushesBefore := t.pushesFrom(Default, address)
	writer := startWriting(t, "lost")

	By("waiting for the first worker to be NotReady, and for the Treebind to say that the node of its sync pod is not ready")
	Eventually(func(g Gomega) {
		g.Expect(nodeReady(g, w.first)).To(Equal(string(corev1.ConditionUnknown)), "the first worker is still ready")
	}, nodeLostBound).Should(Succeed())
	notReady := time.Now()
	Eventually(func(g Gomega) {
		status, reason, message := t.readyCondition(g)
		g.Expect(status).To(Equal("False"))
		g.Expect(reason).To(Equal("SyncPodNodeNotReady"))
		g.Expect(message).To(ContainSubstring("the node " + w.first + " of the sync pod " + t.syncPodName() + " is not ready"))
		g.Expect(message).To(ContainSubstring("give it the taint " + corev1.TaintNodeOutOfService + " with the effect NoExecute"))
	}, dodReportBound).Should(Succeed())
	named := time.Now()
	Expect(t.syncPod(Default).uid).To(Equal(before.uid), "the sync pod was replaced while its node was only not ready")

	By("giving the first worker, which is down, the taint " + outOfServiceTaint + ", as the Treebind says to")
	_, err = utils.Run(exec.Command("kubectl", "taint", "node", w.first, outOfServiceTaint))
	Expect(err).NotTo(HaveOccurred(), "Failed to taint the first worker")
	tainted := time.Now()

	By("waiting for a new sync pod on the second worker to take the lock with a higher epoch, a TTL after its start")
	var after syncPodState
	var took time.Time
	var epochAfter uint64
	Eventually(func(g Gomega) {
		after = t.syncPod(g)
		g.Expect(after.uid).NotTo(BeEmpty(), "there is no sync pod")
		g.Expect(after.uid).NotTo(Equal(before.uid), "the sync pod of the lost node is still there")
		g.Expect(after.node).To(Equal(w.second), "the new sync pod is not on the second worker")
		g.Expect(after.started).NotTo(BeZero(), "the agent of the new sync pod has not started")
		// Its log is read only once it runs on the second worker: a pod on the paused node would not answer.
		took, epochAfter = lockTaken(g, t)
	}, nodeTakeoverBound).Should(Succeed())
	Expect(epochAfter).To(BeNumerically(">", epochBefore), "the new agent took the lock with an epoch that is not higher")
	// The frozen agent did not give the lock up, so the new one waits a TTL from its first look, after its container started.
	Expect(took.Sub(after.started)).To(BeNumerically(">=", failureLockTTL),
		"the new agent took the lock %s after its container started, under the TTL", took.Sub(after.started))

	By("seeing the new sync pod ready, and the files written so far on both sides, with the first worker still down")
	Eventually(func(g Gomega) { g.Expect(t.syncPod(g).ready).To(BeTrue(), "the new sync pod is not ready") }, dodRestartBound).
		Should(Succeed())
	ready := time.Now()
	expectOnBothSides(t, append(append([]string{}, written...), writer.written()...)...)
	syncing := time.Now()
	Expect(nodeReady(Default, w.first)).To(Equal(string(corev1.ConditionUnknown)), "the first worker came back by itself")

	By("unpausing the first worker while the writes go on, so that the frozen agent wakes up with changes to sync")
	unpaused := time.Now()
	Expect(unpauseNode(w.first)).To(Succeed(), "Failed to unpause the first worker")

	By("waiting for the woken agent to end, and for no container of its pod to run on the first worker")
	woken := oldLog.logOfEndedContainer(Default)
	Eventually(func(g Gomega) {
		g.Expect(runningContainersOf(g, w.first, before.uid)).To(BeEmpty(), "a container of the old sync pod runs")
	}, nodeLostBound).Should(Succeed())
	gone := time.Now()

	By("checking in its log that the woken agent found the lock lost, and wrote nothing after it woke up")
	var awake []string
	for line := range strings.SplitSeq(woken, "\n") {
		// Nothing of a frozen agent runs until it wakes up, so what it logged after the freeze it logged awake.
		if at, ok := logTime(line); ok && at.After(frozen) {
			awake = append(awake, line)
		}
	}
	_, _ = fmt.Fprintf(GinkgoWriter, "what the old agent logged after it woke up:\n%s\n", strings.Join(awake, "\n"))
	Expect(awake).NotTo(BeEmpty(), "the log of the old agent has nothing after it woke up:\n%s", woken)
	Expect(awake).NotTo(ContainElement(MatchRegexp(wroteLine.String())), "the old agent wrote after it woke up")
	// The kubelet that wakes up with it stops the container of a pod that is gone, and an agent that is told to stop finds the loss
	// when it gives the lock up; the keeper finds it at its first look otherwise. Either way it says it.
	Expect(strings.Join(awake, "\n")).To(ContainSubstring("the writer lock was lost to another agent, and this one stops"),
		"the old agent did not say that it lost the lock")

	By("checking in the slots of the lock that the old agent made none after the new one took over")
	last := expectHandedOver(Default, watchedSlots(Default, t), epochBefore, epochAfter, false)
	Expect(last.Time).To(BeTemporally("<", frozen), "the old agent made its last slot after the node was paused")
	// The new agent saw that slot for the first time after it was made, and waits a TTL of its own clock from then.
	Expect(took.Sub(last.Time)).To(BeNumerically(">=", failureLockTTL),
		"the new agent took the lock %s after the last slot of the old one, under the TTL", took.Sub(last.Time))

	By("checking that the remote took no push from the address of the old sync pod after the pause, and pushes from the new one")
	// The old agent pushed the file that the application wrote before the pause, so the hook knows its address.
	Expect(pushesBefore).To(BeNumerically(">", 0), "the remote took no push from %s, the old sync pod, before the pause", address)
	Expect(t.pushesFrom(Default, address)).To(Equal(pushesBefore), "the remote took a push from %s, the old sync pod", address)
	Expect(t.pushesFrom(Default, t.syncPodIP())).To(BeNumerically(">", 0), "the remote took no push from the new sync pod")

	By("taking the taint away once the first worker is ready again")
	Eventually(func(g Gomega) {
		g.Expect(nodeReady(g, w.first)).To(Equal(string(corev1.ConditionTrue)), "the first worker is not ready")
	}, nodeLostBound).Should(Succeed())
	_, err = utils.Run(exec.Command("kubectl", "taint", "node", w.first, corev1.TaintNodeOutOfService+"-"))
	Expect(err).NotTo(HaveOccurred(), "Failed to take the taint off the first worker")

	By("stopping the writes, and seeing every file on both sides, each added once, and the Treebind Synced at the tip")
	lost, lastRound := writer.stop()
	all := append(append([]string{}, written...), lost...)
	expectBothSidesHold(t, all...)
	Eventually(func(g Gomega) { t.expectSyncedAtTip(g, lastRound) }, dodReportBound).Should(Succeed())
	synced := time.Now()
	t.expectAddedOnce(all)
	expectNoStepFiles(t, lockWatch)
	now := t.syncPod(Default)
	Expect(now.uid).To(Equal(after.uid), "the new sync pod was replaced")
	Expect(now.restarts).To(BeZero(), "the new agent was started again")

	_, _ = fmt.Fprintf(GinkgoWriter, "after the pause: NotReady at %s, the Treebind named the node at %s, the taint at %s; the new "+
		"agent took the lock at %s, which is how long the sync was down, from epoch %d to %d, %s after the last slot of the old "+
		"one; ready at %s, the files of both sides synced at %s; unpaused at %s, the old pod gone at %s; Synced at %s; %d files "+
		"were written on both sides from the pause on\n", notReady.Sub(frozen).Round(time.Second),
		named.Sub(frozen).Round(time.Second), tainted.Sub(frozen).Round(time.Second), took.Sub(frozen).Round(time.Second),
		epochBefore, epochAfter, took.Sub(last.Time).Round(time.Second), ready.Sub(frozen).Round(time.Second),
		syncing.Sub(frozen).Round(time.Second), unpaused.Sub(frozen).Round(time.Second), gone.Sub(frozen).Round(time.Second),
		synced.Sub(frozen).Round(time.Second), len(lost))
}

// holderReadyOn waits for a sync pod that is not the one with the uid given to be ready, with its agent holding the writer lock,
// checks that it runs on a node, and returns it with when its agent took the lock and the epoch.
func holderReadyOn(t syncTarget, node, notUID string) (syncPodState, time.Time, uint64) {
	By("waiting for the sync pod on " + node + " to be ready and to hold the writer lock")
	var pod syncPodState
	var took time.Time
	var epoch uint64
	Eventually(func(g Gomega) {
		pod = t.syncPod(g)
		g.Expect(pod.uid).NotTo(BeEmpty(), "there is no sync pod")
		g.Expect(pod.uid).NotTo(Equal(notUID), "the sync pod is the one before")
		g.Expect(pod.terminating).To(BeFalse())
		g.Expect(pod.ready).To(BeTrue(), "the sync pod is not ready")
		took, epoch = lockTaken(g, t)
	}, dodRestartBound).Should(Succeed())
	Expect(pod.node).To(Equal(node), "the sync pod is not on %s", node)
	return pod, took, epoch
}

// bothSidesWriter writes on both sides while a spec takes a node away, as an application and a person with Git go on while the
// sync pod moves: a file in the pod of the application and a commit with another file from Git, and again every writeEvery. A write
// that fails ends the writes, and stop fails the spec with it, because nothing that runs beside the spec may.
type bothSidesWriter struct {
	quit, done chan struct{}
	once       sync.Once

	// mu guards what the writes left: the files written, when the last round began, and the error that ended them.
	mu    sync.Mutex
	files []string
	last  time.Time
	err   error
}

// startWriting starts the writes, of files whose names begin with the prefix. They are stopped when the spec ends, if it did not
// stop them.
func startWriting(t syncTarget, prefix string) *bothSidesWriter {
	w := &bothSidesWriter{quit: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		for round := 1; ; round++ {
			began := time.Now()
			app, git := fmt.Sprintf("%s-app-%03d.txt", prefix, round), fmt.Sprintf("%s-git-%03d.txt", prefix, round)
			err := utils.WriteInPod(context.Background(), t.namespace, t.appPod, t.appMount+"/"+app, "written in round "+app)
			if err == nil {
				w.wrote(began, app)
				err = t.pushFromGitOnTip(git, "pushed in round "+git)
			}
			if err != nil {
				w.mu.Lock()
				w.err = err
				w.mu.Unlock()
				return
			}
			w.wrote(began, git)
			select {
			case <-w.quit:
				return
			case <-time.After(writeEvery):
			}
		}
	}()
	DeferCleanup(w.halt)
	return w
}

func (w *bothSidesWriter) wrote(began time.Time, name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.files, w.last = append(w.files, name), began
}

// written lists the files written so far.
func (w *bothSidesWriter) written() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.files)
}

// waitForRounds waits for the writes to make so many more rounds, of two files each.
func (w *bothSidesWriter) waitForRounds(rounds int) {
	from := len(w.written())
	Eventually(func(g Gomega) {
		w.mu.Lock()
		failed := w.err
		w.mu.Unlock()
		if failed != nil {
			StopTrying("a write on one of the sides failed").Wrap(failed).Now()
		}
		g.Expect(len(w.written())).To(BeNumerically(">=", from+2*rounds), "the writes did not go on")
	}).Should(Succeed())
}

// halt ends the writes after the one in progress, and waits for it.
func (w *bothSidesWriter) halt() {
	w.once.Do(func() { close(w.quit) })
	<-w.done
}

// stop ends the writes, checks that none failed, and returns the files that were written and when the last round began.
func (w *bothSidesWriter) stop() ([]string, time.Time) {
	w.halt()
	w.mu.Lock()
	defer w.mu.Unlock()
	Expect(w.err).NotTo(HaveOccurred(), "a write on one of the sides failed")
	return slices.Clone(w.files), w.last
}

// pushFromGitOnTip makes a commit with a file in the clone that the seeding made, on the tip that the repository has, and pushes
// it. The agent pushes as well, and a push that it got ahead of is made again on the new tip, so that the clone does not fall behind
// and the history stays a line, which a pull of the clone would merge.
func (t syncTarget) pushFromGitOnTip(name, content string) error {
	_, err := remoteShell("cd " + t.clone + " && for try in 1 2 3 4 5; do git fetch -q " + t.repository + " " + t.branch +
		" && git reset -q --hard FETCH_HEAD && echo " + shellQuote(content) + " > " + shellQuote(name) + " && git add -A && " +
		"git commit -q -m " + shellQuote("from git: "+name) + " && git push -q " + t.repository + " HEAD:" + t.branch +
		" && exit 0; sleep 1; done; exit 1")
	return err
}

// recordPushes puts a hook in the repository of the target on the remote that writes a line for each update of a branch that a
// push makes, with the address of the client first, which sshd gives in SSH_CONNECTION and which for an agent is the address of its
// pod. A push from the clone in the pod of the remote has none, and is written as local.
func recordPushes(t syncTarget) {
	By("recording on the remote the address that each push comes from")
	hook := t.repository + "/hooks/post-receive"
	_, err := remoteShell("cat > " + hook + " <<'HOOK'\n#!/bin/sh\nfrom=\"${SSH_CONNECTION%% *}\"\n" +
		"while read -r old new ref; do echo \"${from:-local} $old $new $ref\" >> " + t.repository + "/pushes; done\nHOOK\n" +
		"chmod +x " + hook)
	Expect(err).NotTo(HaveOccurred(), "Failed to put the hook in the repository")
}

// pushesFrom counts the updates of a branch that the remote took from an address, as the hook of recordPushes wrote them down.
func (t syncTarget) pushesFrom(g Gomega, address string) int {
	output, err := remoteShell("if [ -f " + t.repository + "/pushes ]; then cat " + t.repository + "/pushes; fi")
	g.Expect(err).NotTo(HaveOccurred(), "Failed to read the pushes that the remote took")
	pushes := 0
	for _, line := range utils.GetNonEmptyLines(output) {
		if from, _, _ := strings.Cut(line, " "); from == address {
			pushes++
		}
	}
	return pushes
}

// syncPodIP is the address of the sync pod.
func (t syncTarget) syncPodIP() string {
	output, err := utils.Run(exec.Command("kubectl", "get", "pod", t.syncPodName(), "-n", t.namespace, "-o",
		"jsonpath={.status.podIP}"))
	Expect(err).NotTo(HaveOccurred(), "Failed to read the address of the sync pod")
	address := strings.TrimSpace(output)
	Expect(address).NotTo(BeEmpty(), "the sync pod has no address")
	return address
}

// expectOnBothSides waits for each of the files to be in the pod of the application and on the branch of the remote, with the same
// content, whatever else either side holds.
func expectOnBothSides(app syncTarget, files ...string) {
	Eventually(func(g Gomega) {
		inApp, onRemote := checksumsByPath(app.appChecksums(g)), checksumsByPath(app.remoteChecksums(g))
		for _, name := range files {
			g.Expect(inApp).To(HaveKey(name), "%s is not in the pod of the application", name)
			g.Expect(onRemote).To(HaveKeyWithValue(name, inApp[name]), "%s is not on the remote, or differs from the one in the pod", name)
		}
	}, dodRestartBound).Should(Succeed())
}

// checksumsByPath turns the lines of appChecksums and remoteChecksums into the checksum of each path.
func checksumsByPath(lines []string) map[string]string {
	sums := make(map[string]string, len(lines))
	for _, line := range lines {
		// sha256sum prints the checksum, two spaces and the path, which find began with ./.
		sum, path, _ := strings.Cut(line, "  ")
		sums[strings.TrimPrefix(path, "./")] = sum
	}
	return sums
}

// expectAddedOnce checks that the history of the remote is a line, and that each of the files is added by one commit in it, which a
// second writer, or a change that came to the remote twice, would break, and that the repository of the remote is whole.
func (t syncTarget) expectAddedOnce(files []string) {
	By("checking that the history of the remote is a line, with each file added once")
	merges, err := remoteShell("git -C " + t.repository + " rev-list --merges --count " + t.branch)
	Expect(err).NotTo(HaveOccurred(), "Failed to read the history of the repository")
	Expect(merges).To(Equal("0"), "the history of the remote has a merge")
	output, err := remoteShell("git -C " + t.repository + " log --full-history --diff-filter=A --name-only --format= " + t.branch)
	Expect(err).NotTo(HaveOccurred(), "Failed to read the history of the repository")
	added := map[string]int{}
	for _, name := range utils.GetNonEmptyLines(output) {
		added[name]++
	}
	for _, name := range files {
		Expect(added).To(HaveKeyWithValue(name, 1), "the history of the remote adds %s more than once, or never", name)
	}
	t.expectRemoteFsck()
}

// watchedSlots reads, from the log of the pod lockWatch, every slot of the writer lock that it saw since it started, with its
// record, by the number of the slot.
func watchedSlots(g Gomega, t syncTarget) map[uint64]lockSlot {
	output, err := utils.Run(exec.Command("kubectl", "logs", lockWatch, "-n", t.namespace))
	g.Expect(err).NotTo(HaveOccurred(), "Failed to read the log of the pod that watches the lock")
	slots := map[uint64]lockSlot{}
	for _, line := range utils.GetNonEmptyLines(output) {
		slot := parseSlot(g, line)
		slots[slot.number] = slot
	}
	return slots
}

// expectHandedOver checks, in the slots that lockWatch saw, that the writer lock went from the holder of the epoch from to the
// holder of the epoch to at one slot, and never back. Every slot seen from the epoch from up to the one below the epoch to is of the
// first holder, and every slot seen from the epoch to on is of the second, so that no slot of either is among the other's. The slot
// just below the epoch to is the last of the first holder, and says whether it gave the lock up, as released expects. A first holder
// that made a slot after the takeover, a heartbeat, the check before a write or a release, would have one above it, which the second
// holder does not remove: it removes only the slots below its own, and it would find itself lost at its next check. It returns that
// last slot.
//
// The last slot of a first holder that was lost has to be seen: the second holder waits a TTL for it (failureLockTTL, 30 seconds),
// and the watch looks every second. The last slot of one that gave the lock up need not be: an agent that already waits for the lock
// takes it as soon as the release is written, and the slots below its first are removed in its first step, so the release may live
// for less than a look of the watch (#422). Then there is nothing to say about it, and the rest of the handover is checked as it is.
// One that was seen has to say released, and a holder that did not give the lock up cannot go unseen, so a holder that was lost does
// not pass for one that released.
func expectHandedOver(g Gomega, slots map[uint64]lockSlot, from, to uint64, released bool) lockSlot {
	_, _ = fmt.Fprintf(GinkgoWriter, "the slots of the lock that the watch saw: %+v\n", slots)
	first, second := slots[from], slots[to]
	g.Expect(first.Holder).NotTo(BeEmpty(), "the watch did not see the slot %d, where the tenure of the first holder began", from)
	g.Expect(second.Holder).NotTo(BeEmpty(), "the watch did not see the slot %d, where the tenure of the second holder began", to)
	g.Expect(second.Holder).NotTo(Equal(first.Holder), "the lock did not go to another holder")
	last, seen := slots[to-1]
	if !released || seen {
		g.Expect(seen).To(BeTrue(), "the watch did not see the slot %d, just below the epoch %d", to-1, to)
		g.Expect(last.Released).To(Equal(released), "the last slot of the first holder says released: %t", last.Released)
	}
	for number, slot := range slots {
		switch {
		case number >= to:
			g.Expect(slot.Holder).To(Equal(second.Holder), "the slot %d, after the takeover, is of %q", number, slot.Holder)
			g.Expect(slot.Epoch).To(Equal(to), "the slot %d, after the takeover, has the epoch %d", number, slot.Epoch)
		case number >= from:
			g.Expect(slot.Holder).To(Equal(first.Holder), "the slot %d, before the takeover, is of %q", number, slot.Holder)
			g.Expect(slot.Epoch).To(Equal(from), "the slot %d, before the takeover, has the epoch %d", number, slot.Epoch)
		}
	}
	return last
}

// timeOfLine is the time of the first line of a log of the agent that has a text.
func timeOfLine(logs, text string) (time.Time, bool) {
	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, text) {
			return logTime(line)
		}
	}
	return time.Time{}, false
}

// allowSyncOn puts the label nodesSyncNodeLabel on a worker, so that the sync pod may run there, and denySyncOn takes it off,
// which leaves a sync pod that runs there where it is.
func allowSyncOn(node string) {
	_, err := utils.Run(exec.Command("kubectl", "label", "node", node, nodesSyncNodeLabel+"=true", "--overwrite"))
	Expect(err).NotTo(HaveOccurred(), "Failed to label the node %s", node)
}

func denySyncOn(node string) {
	_, err := utils.Run(exec.Command("kubectl", "label", "node", node, nodesSyncNodeLabel+"-"))
	Expect(err).NotTo(HaveOccurred(), "Failed to take the label off the node %s", node)
}

// pauseNode freezes the container of a node of kind, which has the name of the node, with docker pause: its kubelet, its container
// runtime and every process of its pods stop where they are, and the node says nothing more to the cluster. unpauseNode lets them
// go on from there, and fails when the container is not paused.
func pauseNode(node string) {
	_, err := utils.Run(exec.Command("docker", "pause", node))
	Expect(err).NotTo(HaveOccurred(), "Failed to pause the node %s", node)
}

func unpauseNode(node string) error {
	_, err := utils.Run(exec.Command("docker", "unpause", node))
	return err
}

// nodeReady is the status of the condition Ready of a node: True, False, or Unknown once its kubelet has not been heard from for
// the grace period of a node.
func nodeReady(g Gomega, node string) string {
	output, err := utils.Run(exec.Command("kubectl", "get", "node", node, "-o",
		`jsonpath={.status.conditions[?(@.type=="Ready")].status}`))
	g.Expect(err).NotTo(HaveOccurred(), "Failed to read the node %s", node)
	return strings.TrimSpace(output)
}

// runningContainersOf lists the containers of the pod with the uid that run on a node of kind, as the container runtime of the node
// says: the API server forgets a pod that was deleted by force, and its processes run as long as its kubelet does not stop them.
func runningContainersOf(g Gomega, node, uid string) []string {
	output, err := utils.Run(exec.Command("docker", "exec", node, "crictl", "ps", "--quiet", "--label", "io.kubernetes.pod.uid="+uid))
	g.Expect(err).NotTo(HaveOccurred(), "Failed to list the containers on the node %s", node)
	return utils.GetNonEmptyLines(output)
}

// holderNodesManifest is the claim of ReadWriteMany and its Treebind, whose sync pod spec.agent puts on a worker with the label
// nodesSyncNodeLabel, the pod of the application on the second worker, and the pod lockWatch there too.
func holderNodesManifest(t syncTarget, w nodesWorkers) string {
	return nodesClaimAndTreebind(t, "ReadWriteMany", "  agent:", "    nodeSelector: {"+nodesSyncNodeLabel+`: "true"}`) +
		nodesAppPodManifest(t, w.second) + `---
apiVersion: v1
kind: Pod
metadata:
  name: ` + lockWatch + `
  namespace: ` + t.namespace + `
spec:
  nodeSelector: {kubernetes.io/hostname: ` + w.second + `}
  terminationGracePeriodSeconds: 1
  containers:
  - name: watch
    image: ` + dodAppImage + `
    command: ["sh", "-c", ` + strconv.Quote(lockWatchScript) + `]
    volumeMounts:
    - {name: data, mountPath: ` + peekMount + `, readOnly: true}
  volumes:
  - name: data
    persistentVolumeClaim:
      claimName: ` + t.name + `-data
`
}

// lockWatchScript prints each slot of the writer lock once, with its number and its record, the first time that it finds the record
// written, and looks every second. A holder removes the slots below the one that it makes, but for the first of its tenure, at its
// heartbeat every 10 seconds and at the check before each write, so a slot of a check in a run of writes can be gone within
// milliseconds and the watch does not see every slot. The first slot of a tenure stays for the whole tenure, and the last stays until
// the next holder makes its first, which is a TTL after a holder that was lost and as soon as the next holder looks after a release,
// which may be before the next look of the watch: expectHandedOver needs the first slots and the last one of a holder that was lost,
// and takes the last one of a holder that gave the lock up only when it is there. It runs as root, which reads the directory of the agent's state, on the whole claim, which it mounts
// read-only.
const lockWatchScript = `seen=" "
while :; do
  for f in ` + peekLockDir + `/slot-*; do
    r="$(cat "$f" 2>/dev/null)" || continue
    n="${f##*/slot-}"
    case "$seen" in *" $n "*) continue ;; esac
    [ -n "$r" ] || continue
    seen="$seen$n "
    echo "$n $r"
  done
  sleep 1
done`

// tearDownHolderNodes brings the first worker back if a spec left it paused or tainted, and removes what the specs made: the pod
// that watches the lock, what tearDownNodes removes, and the label of the sync pod on the workers.
func tearDownHolderNodes(t syncTarget, w nodesWorkers) {
	By("unpausing and untainting the first worker if a spec left it so, and removing what the specs made")
	_ = unpauseNode(w.first)
	_, _ = utils.Run(exec.Command("kubectl", "taint", "node", w.first, corev1.TaintNodeOutOfService+"-"))
	_, _ = utils.Run(exec.Command("kubectl", "delete", "-n", t.namespace, "pod/"+lockWatch, "--ignore-not-found",
		"--grace-period=0", "--force"))
	tearDownNodes(t)
	for _, node := range []string{w.first, w.second} {
		_, _ = utils.Run(exec.Command("kubectl", "label", "node", node, nodesSyncNodeLabel+"-"))
	}
}

// diagnoseHolderNodes unpauses the first worker when a spec failed, because kubectl logs and exec of a pod there wait for it, and
// writes what diagnoseNodes writes and the slots of the lock that the watch saw.
func diagnoseHolderNodes(t syncTarget, w nodesWorkers) {
	if !CurrentSpecReport().Failed() {
		return
	}
	err := unpauseNode(w.first)
	_, _ = fmt.Fprintf(GinkgoWriter, "unpausing the first worker: %v\n", err)
	diagnoseNodes(t)
	output, err := utils.Run(exec.Command("kubectl", "logs", lockWatch, "-n", t.namespace))
	_, _ = fmt.Fprintf(GinkgoWriter, "the slots of the lock that the watch saw:\n%s\n(%v)\n", output, err)
	output, err = remoteShell("if [ -f " + t.repository + "/pushes ]; then cat " + t.repository + "/pushes; fi")
	_, _ = fmt.Fprintf(GinkgoWriter, "the pushes that the remote took:\n%s\n(%v)\n", output, err)
}
