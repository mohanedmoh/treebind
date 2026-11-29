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
	"bytes"
	"crypto/sha256"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/mohanedmoh/treebind/test/utils"
)

// A full volume is made on a tmpfs and never on a claim that kind makes. local-path makes a directory on the filesystem of the node,
// which on kind is the disk of the machine that runs the suite, and does not hold a claim to its size: filling the claim fills that
// disk. So the volume of these specs is a tmpfs of 16 MiB that hack/inject.sh mounts in the mount namespace of the node, a static
// PersistentVolume of type local on its directory, with a storage class name that no provisioner serves, and a claim that names that
// volume. hack/inject.sh refuses to write anywhere that is not the mount point of such a tmpfs, and never writes more than it holds. The
// filler is written by the privileged pod, at the root of the claim, outside the subPath of the Treebind and outside .treebind, so that
// the agent does not sync it. A tmpfs is memory, and its pages count against the memory of whoever wrote them, which is one more reason
// for it to be small and for the privileged pod, and not the agent, whose limit is 128 MiB, to write the filler.
//
// The agent asks for room before it writes (docs/adr/0051): a volume with less than its reserve of 4 MiB free is a condition at once,
// with the reason InsufficientSpace, nothing is fetched or written, and a volume that is full to the last block does not restart it,
// since a slot of the writer lock counts without its record.
const (
	// fullVolumeMiB is the size of the tmpfs, and fullStorageClass the class that the volume and its claim name, which no provisioner
	// serves and no StorageClass object defines: a claim that names a volume is bound to it without one.
	fullVolumeMiB    = 16
	fullStorageClass = "treebind-tmpfs"

	// fullBigFile is the file that is pushed from Git, of fullBigMiB mebibytes of one repeated letter: a few kilobytes to fetch, because
	// it compresses, and as many mebibytes to write as it is long. It is not zeros, which compress as well: Git writes a block of zeros
	// into a checkout as a hole, so that the update of a file of zeros passes and takes one page of the volume, and what fills the volume
	// is the scan after it, which reads the holes through a mapping that makes a page of each, until git status ends with SIGBUS.
	fullBigFile = "big.bin"
	fullBigMiB  = 4
	// fullRoom is what is left of the volume while the update waits: less than the reserve of the agent. fullSlotRoom is what is left in
	// the second spec: two blocks of the tmpfs.
	fullRoom     = 1 << 20
	fullSlotRoom = 2 * 4096

	// fullSaidBound is how long the agent and the operator have to say that the volume has no room: the next pull comes after the
	// interval, and the operator reads the report every 30 seconds, a fifth more or less. fullHeldFor is how long the volume is then
	// kept full to the last block, longer than the TTL of the writer lock, after which an agent that could not renew it would stop.
	fullSaidBound = failureKillBound
	fullHeldFor   = 90 * time.Second
	// fullFreedBound is how long the agent has, from the moment the volume has room again, to bring the file whole: its next pull.
	fullFreedBound = 3 * time.Minute
)

// fullVolume is the Context of the full volume, which failureInjection calls.
func fullVolume() {
	// The update that the full volume cuts off leaves the half of the file, which the scans take for a change of the application from
	// the first second after it, and the journal of the update, and the pull is what undoes the update. Before #232 was fixed, the
	// volume being full was all that stopped the agent that ran from committing that half, and the agent that starts again scanned
	// before its first pull, which comes after a phase that is drawn from the name of the Treebind (syncloop.Phase): a name whose phase
	// was longer than the settle time would have had the half file committed, so this Context had a name with a short one. The agent
	// now commits nothing while the journal is there, and its first pull after such a start does not wait for the phase
	// (docs/adr/0028), and the phase of this name is longer than the settle time, so that the spec holds by that order.
	target := failureTarget("full-claim")
	var node string
	BeforeAll(func() {
		expectPullAfterSettle(target)
		node = setUpFullVolume(target)
	})
	// The filler is freed whether the spec passed or not, once a spec that failed has said how the volume was, and then the claim, the
	// volume and the tmpfs go, before the privileged pod that mounted it does (the AfterAll of failureInjection).
	AfterEach(func() { afterFullVolume(target, node) })
	AfterAll(func() { tearDownFullVolume(target, node) })

	It("should write nothing of an update that does not fit, keep running while the volume is full, and bring the file whole "+
		"when it is freed", func() {
		fillAndFree(target, node)
	})

	It("should say InsufficientSpace and not fetch without room, and need no restart when there is room again", func() {
		fillBeforeObjects(target, node)
	})
}

// fillAndFree fills the volume until less than the reserve of the agent is free, pushes a big file from Git, which is not fetched,
// fills the rest, and checks what the Treebind says and that the agent runs on while the volume is full. Then it frees the volume and
// checks that the file in the pod of the application is whole, that a file written after it is on the remote, that the Treebind is
// synced at the tip and that the repository of the remote is whole.
func fillAndFree(t syncTarget, node string) {
	before := syncedAtSeed(t)

	By("checking that the volume of the claim is a tmpfs, as the pod of the application sees it")
	filesystem, err := utils.Run(exec.Command("kubectl", "-n", t.namespace, "exec", t.appPod, "--", "stat", "-f", "-c", "%T", t.appMount))
	Expect(err).NotTo(HaveOccurred(), "Failed to read the filesystem of the claim")
	Expect(strings.TrimSpace(filesystem)).To(Equal("tmpfs"), "the claim of this spec is not on a tmpfs, and is not filled")

	By("filling the volume until less is left than the agent keeps free")
	output, err := utils.FillTmpfs(node, t.name, fullRoom)
	Expect(err).NotTo(HaveOccurred(), "Failed to fill the volume")
	_, _ = fmt.Fprintf(GinkgoWriter, "%s\n", output)
	Expect(t.sync(Default).synced).To(Equal("True"), "the Treebind stopped being synced although it had nothing to write")

	By("pushing a big file from Git")
	begun := time.Now()
	t.pushBigFromGit()
	pushed := time.Now()

	By("seeing the pull say that there is no room, before it fetches")
	var trace fullTrace
	var refused string
	Eventually(func(g Gomega) {
		trace.look(g, t, node, begun)
		refused = pullFailureSince(g, t, pushed)
	}).WithPolling(2 * time.Second).Should(Succeed())
	Expect(refused).To(ContainSubstring("reason=InsufficientSpace"))
	Expect(refused).To(ContainSubstring("was not fetched"))
	_, _ = fmt.Fprintf(GinkgoWriter, "%s after the push: %s\n", since(pushed), refused)

	By("filling the rest of the volume")
	output, err = utils.FillTmpfs(node, t.name, 0)
	Expect(err).NotTo(HaveOccurred(), "Failed to fill the rest of the volume")
	_, _ = fmt.Fprintf(GinkgoWriter, "%s\n", output)

	By("seeing Synced say InsufficientSpace and Ready False")
	Eventually(func(g Gomega) {
		trace.look(g, t, node, begun)
		ready, synced, reason, message, _ := t.syncedWithMessage(g)
		g.Expect(ready).To(Equal("False"))
		g.Expect(synced).To(Equal("False"))
		g.Expect(reason).To(Equal("InsufficientSpace"))
		g.Expect(message).To(ContainSubstring("the volume has too little room"))
	}, fullSaidBound).WithPolling(2 * time.Second).Should(Succeed())

	By("seeing the agent keep the writer lock and run on while the volume is full to the last block")
	Consistently(func(g Gomega) {
		trace.look(g, t, node, begun)
		g.Expect(t.syncPod(g).restarts).To(Equal(before.restarts), "the agent was restarted")
	}, fullHeldFor).WithPolling(5 * time.Second).Should(Succeed())
	Expect(t.agentLog(Default)).NotTo(ContainSubstring("the heartbeat of the writer lock could not be written"))
	Expect(t.appChecksums(Default)).To(HaveLen(1), "something of the update was written")

	By("freeing the volume")
	freed := time.Now()
	output, err = utils.FreeTmpfs(node, t.name)
	Expect(err).NotTo(HaveOccurred(), "Failed to free the volume")
	_, _ = fmt.Fprintf(GinkgoWriter, "%s\n", output)

	// Whole is the checksum of the file that was pushed, and not the remote's, which would agree with a half file that the agent had
	// committed in its place.
	By("seeing the file in the pod of the application whole, by its checksum")
	whole := fmt.Sprintf("%x  ./%s", sha256.Sum256(bytes.Repeat([]byte("x"), fullBigMiB<<20)), fullBigFile)
	Eventually(func(g Gomega) {
		trace.look(g, t, node, begun)
		g.Expect(t.appChecksums(g)).To(ContainElement(whole), "the big file in the pod of the application is not whole")
		g.Expect(t.appChecksums(g)).To(HaveLen(2), "the files of the pod of the application are not the seeded one and the big one")
	}, fullFreedBound).WithPolling(2 * time.Second).Should(Succeed())
	_, _ = fmt.Fprintf(GinkgoWriter, "%s after the volume was freed: the file is whole\n", since(freed))

	By("writing a file in the pod of the application and seeing it on the remote")
	t.appWrite("after-free.txt", "written after the volume was freed")
	Eventually(func(g Gomega) {
		g.Expect(t.remoteFiles(g)).To(ContainElement("after-free.txt"))
	}, dodBound).Should(Succeed())

	By("seeing Synced say that the volume and the repository agree at the tip of the remote")
	Eventually(func(g Gomega) {
		trace.look(g, t, node, begun)
		t.expectSyncedAtTip(g, freed)
	}, dodReportBound).WithPolling(2 * time.Second).Should(Succeed())
	_, _ = fmt.Fprintf(GinkgoWriter, "%s after the volume was freed: Synced is True at the tip\n", since(freed))
	Expect(t.remoteChecksums(Default)).To(ContainElement(whole), "the big file on the remote is not whole")
	Expect(t.remoteCommitsAdding(fullBigFile)).To(HaveLen(1), "the history of the remote adds %s more than once, or never", fullBigFile)
	_, _ = fmt.Fprintf(GinkgoWriter, "the log of the agent after the volume was freed:\n%s\n", t.agentLog(Default))
	t.expectRemoteFsck()
	t.expectRestarts(before, 0)
}

// fillBeforeObjects leaves the volume room for two blocks and pushes a commit from Git. The agent does not fetch it, and says
// InsufficientSpace and not FetchFailed, which is for a host that cannot be reached. Synced says the failure only between two reads of
// the report by the operator, which is not waited for: the volume is freed as soon as the log says it, and the agent fetches the commit
// and is not restarted.
func fillBeforeObjects(t syncTarget, node string) {
	By("waiting for Synced to say that the volume and the repository agree at the tip")
	Eventually(func(g Gomega) {
		t.expectSyncedAtTip(g, time.Time{})
		g.Expect(t.syncPod(g).ready).To(BeTrue())
	}, fullFreedBound).WithPolling(2 * time.Second).Should(Succeed())
	before := t.syncPod(Default)

	By("filling the volume until it has room for two blocks")
	output, err := utils.FillTmpfs(node, t.name, fullSlotRoom)
	Expect(err).NotTo(HaveOccurred(), "Failed to fill the volume")
	_, _ = fmt.Fprintf(GinkgoWriter, "%s\n", output)

	By("pushing a commit from Git")
	begun := time.Now()
	t.pushFromGit("objects.txt", "pushed while the volume had room for two blocks")

	By("seeing the agent not fetch for want of room, which it says as InsufficientSpace")
	var failed string
	Eventually(func(g Gomega) {
		failed = pullFailureSince(g, t, begun)
	}).WithPolling(time.Second).Should(Succeed())
	_, _ = fmt.Fprintf(GinkgoWriter, "%s after the push: %s\n", since(begun), failed)
	Expect(failed).To(ContainSubstring("reason=InsufficientSpace"))
	Expect(failed).To(ContainSubstring("was not fetched"))

	By("freeing the volume at once")
	freed := time.Now()
	output, err = utils.FreeTmpfs(node, t.name)
	Expect(err).NotTo(HaveOccurred(), "Failed to free the volume")
	_, _ = fmt.Fprintf(GinkgoWriter, "%s\n", output)

	By("seeing the commit in the pod of the application, and Synced say that the two agree at the tip")
	var trace fullTrace
	Eventually(func(g Gomega) {
		trace.look(g, t, node, begun)
		g.Expect(t.appFile(g, "objects.txt")).To(Equal("pushed while the volume had room for two blocks"))
	}, dodBound).WithPolling(2 * time.Second).Should(Succeed())
	Eventually(func(g Gomega) {
		trace.look(g, t, node, begun)
		t.expectSyncedAtTip(g, freed)
	}, dodReportBound).WithPolling(2 * time.Second).Should(Succeed())
	_, _ = fmt.Fprintf(GinkgoWriter, "%s after the volume was freed: Synced is True at the tip\n", since(freed))
	t.expectRemoteFsck()
	t.expectRestarts(before, 0)
}

// setUpFullVolume mounts the tmpfs on the node, makes the volume on it and the claim for it, seeds the repository and applies the
// Treebind and the pod of the application, and returns the node. The claim has the name that failureManifest gives it, so that the
// Treebind names it as the other failure specs do.
func setUpFullVolume(t syncTarget) string {
	By("mounting a tmpfs of " + strconv.Itoa(fullVolumeMiB) + " MiB on the node")
	output, err := utils.Run(exec.Command("kubectl", "get", "nodes", "-o", "jsonpath={.items[0].metadata.name}"))
	Expect(err).NotTo(HaveOccurred(), "Failed to read the node")
	node := strings.TrimSpace(output)
	output, err = utils.MountTmpfs(node, t.name, fullVolumeMiB)
	Expect(err).NotTo(HaveOccurred(), "Failed to mount a tmpfs on the node: the specs of the full volume need a node where the "+
		"privileged pod of hack/inject.sh can mount one")
	_, _ = fmt.Fprintf(GinkgoWriter, "%s\n", output)

	By("making the volume on it and the claim that is bound to it")
	cmd := exec.Command("kubectl", "apply", "-f", "-")
	cmd.Stdin = strings.NewReader(fullClaimManifest(t, node))
	_, err = utils.Run(cmd)
	Expect(err).NotTo(HaveOccurred(), "Failed to apply the volume and the claim")
	Eventually(func(g Gomega) {
		phase, err := utils.Run(exec.Command("kubectl", "get", "pvc", t.name+"-data", "-n", t.namespace, "-o", "jsonpath={.status.phase}"))
		g.Expect(err).NotTo(HaveOccurred(), "Failed to read the claim")
		g.Expect(phase).To(Equal("Bound"))
	}).Should(Succeed())

	By("seeding a repository of its own on the remote")
	_, err = remoteShell("git init -q --bare --initial-branch=" + t.branch + " " + t.repository + " && git init -q --initial-branch=" +
		t.branch + " " + t.clone + " && cd " + t.clone + " && git config user.name dev && git config user.email dev@example.com && " +
		"echo hello > " + failureSeedFile + " && git add -A && git commit -q -m first && git push -q " + t.repository + " " + t.branch)
	Expect(err).NotTo(HaveOccurred(), "Failed to seed the repository")

	By("applying its Treebind and the pod of its application")
	manifest := failureManifest(t)
	// failureManifest begins with a claim of the default class, which would be made next to the one that is bound to the tmpfs.
	Expect(manifest).To(HavePrefix("apiVersion: v1\nkind: PersistentVolumeClaim\n"))
	_, rest, found := strings.Cut(manifest, "\n---\n")
	Expect(found).To(BeTrue(), "the manifest of a failure spec has more than its claim")
	cmd = exec.Command("kubectl", "apply", "-f", "-")
	cmd.Stdin = strings.NewReader(rest)
	_, err = utils.Run(cmd)
	Expect(err).NotTo(HaveOccurred(), "Failed to apply the manifest")
	return node
}

// fullClaimManifest is the PersistentVolume on the tmpfs and the claim that names it. The volume is of type local, with the node that the
// tmpfs is on, so that the pods that use it run there, and it is kept when its claim goes, so that nothing deletes the directory.
func fullClaimManifest(t syncTarget, node string) string {
	return `apiVersion: v1
kind: PersistentVolume
metadata:
  name: ` + t.name + `
spec:
  capacity:
    storage: ` + strconv.Itoa(fullVolumeMiB) + `Mi
  accessModes: [ReadWriteOnce]
  persistentVolumeReclaimPolicy: Retain
  storageClassName: ` + fullStorageClass + `
  volumeMode: Filesystem
  local:
    path: ` + utils.TmpfsDir(t.name) + `
  nodeAffinity:
    required:
      nodeSelectorTerms:
      - matchExpressions:
        - {key: kubernetes.io/hostname, operator: In, values: [` + node + `]}
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: ` + t.name + `-data
  namespace: ` + t.namespace + `
spec:
  accessModes: [ReadWriteOnce]
  storageClassName: ` + fullStorageClass + `
  volumeName: ` + t.name + `
  resources:
    requests:
      storage: ` + strconv.Itoa(fullVolumeMiB) + `Mi
`
}

// afterFullVolume frees the filler, whether the spec passed or not, after writing what tells why a spec that failed did.
func afterFullVolume(t syncTarget, node string) {
	if CurrentSpecReport().Failed() {
		output, err := utils.TmpfsStatus(node, t.name)
		_, _ = fmt.Fprintf(GinkgoWriter, "the volume: %s (%v)\n", output, err)
		diagnoseFailure(t)
		for _, args := range [][]string{
			{"describe", "pv", t.name},
			{"describe", "pvc", t.name + "-data", "-n", t.namespace},
		} {
			output, err := utils.Run(exec.Command("kubectl", args...))
			_, _ = fmt.Fprintf(GinkgoWriter, "kubectl %s:\n%s\n(%v)\n", strings.Join(args, " "), output, err)
		}
	}
	output, err := utils.FreeTmpfs(node, t.name)
	_, _ = fmt.Fprintf(GinkgoWriter, "freeing the volume: %s (%v)\n", output, err)
}

// tearDownFullVolume removes what the Context made, in the order that lets each go: the Treebind, the pod of the application and the
// claim, then the volume, then the tmpfs, which is unmounted when nothing uses it any more.
func tearDownFullVolume(t syncTarget, node string) {
	tearDownFailure(t)
	By("removing the volume and unmounting the tmpfs")
	_, _ = utils.Run(exec.Command("kubectl", "delete", "pv/"+t.name, "--ignore-not-found", "--timeout=3m"))
	if node == "" {
		return
	}
	output, err := utils.UnmountTmpfs(node, t.name)
	_, _ = fmt.Fprintf(GinkgoWriter, "%s\n", output)
	Expect(err).NotTo(HaveOccurred(), "Failed to unmount the tmpfs of the volume")
}

// pushBigFromGit makes a commit with the big file in the clone that the seeding made, after taking what the repository has, and
// pushes it.
func (t syncTarget) pushBigFromGit() {
	_, err := remoteShell("cd " + t.clone + " && git pull -q " + t.repository + " " + t.branch + " && head -c " +
		strconv.Itoa(fullBigMiB<<20) + " /dev/zero | tr '\\0' x > " + fullBigFile + " && git add -A && " +
		"git commit -q -m 'from git: a big file' && git push -q " + t.repository + " " + t.branch)
	Expect(err).NotTo(HaveOccurred(), "Failed to push the big file from Git")
}

// pullFailedSinceLine is a line of the log of the agent in which a pull says that it failed.
var pullFailedSinceLine = regexp.MustCompile(`(?m)^time=\S+ level=\S+ msg=pull check=Pull outcome=Failed .*$`)

// pullFailureSince returns the line of the log of the agent in which a pull failed after the time, or fails.
func pullFailureSince(g Gomega, t syncTarget, from time.Time) string {
	line := pullFailedSinceLine.FindString(t.agentLogSince(g, from))
	g.Expect(line).NotTo(BeEmpty(), "no pull has failed since the push")
	return line
}

// fullTrace writes to the log of the spec what the Treebind, the pod and the volume say each time one of them changes, with the time
// since the first look, so that what the agent does on a full volume, and how long each step takes, is in the log of a run.
type fullTrace struct{ last string }

func (f *fullTrace) look(g Gomega, t syncTarget, node string, begun time.Time) {
	ready, synced, reason, _, _ := t.syncedWithMessage(g)
	state := t.syncPod(g)
	status, _ := utils.TmpfsStatus(node, t.name)
	available := "?"
	if match := regexp.MustCompile(`available=(\d+)`).FindStringSubmatch(status); match != nil {
		available = match[1]
	}
	file, _ := utils.Run(exec.Command("kubectl", "-n", t.namespace, "exec", t.appPod, "--", "sh", "-c",
		"stat -c %s "+t.appMount+"/"+fullBigFile+" 2>/dev/null || echo none"))
	reading := fmt.Sprintf("Ready=%s Synced=%s/%s restarts=%d podReady=%t available=%s %s=%s", ready, synced, reason, state.restarts,
		state.ready, available, fullBigFile, strings.TrimSpace(file))
	if reading != f.last {
		f.last = reading
		_, _ = fmt.Fprintf(GinkgoWriter, "%s: %s\n", since(begun), reading)
	}
}
