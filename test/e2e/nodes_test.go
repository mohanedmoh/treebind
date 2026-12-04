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
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/mohanedmoh/treebind/test/utils"
)

// The specs of #110 check, with a real scheduler on two workers, where the sync pod runs (FR-25, R-4): beside the application on a
// claim that one node mounts, through the required pod affinity that spec.placement.appSelector gives it (docs/adr/0046), and
// anywhere on a claim that many nodes mount. They then move the application to the other worker, by a drain of its node and by a
// rollout, and check that the sync pod comes after it, through the drain or through the operator, which deletes it when the
// application has moved (docs/adr/0047), and that the sync goes on with nothing lost on either side.
//
// A volume of kind's class standard is a directory on the disk of one node, with that node in its affinity, so a pod that uses it
// can never run on another node, and the application could not move. Every node of hack/nodes/kind.yaml mounts one directory of the
// machine at nodesSharedPath, and the specs add the class nodesClass, whose volumes kind's provisioner makes there: such a volume has
// no node affinity and holds the same files on every node, as on a network file system. Nothing is attached to a node for it, so
// Kubernetes lets pods on two nodes mount it whatever the access modes of the claim: the specs check where the scheduler and the
// operator put the pods, and not that a second node is refused the volume, nor how a volume that one node mounts at a time is
// detached and attached.
const (
	nodesNamespace = "treebind-nodes-e2e"
	nodesSeedFile  = "hello.txt"

	// nodesClass is the class whose volumes are in the directory of the machine that every node of hack/nodes/kind.yaml mounts at
	// nodesSharedPath. kind's provisioner, local-path, keeps the configuration of its class standard, and makes the volumes of this
	// class in that directory (sharedFileSystemPath), with the mode 0777 and without a node affinity, and removes them when their
	// claim is deleted, with a pod of its own.
	nodesClass         = "shared"
	nodesSharedPath    = "/var/local-path-shared"
	localPathNamespace = "local-path-storage"
	localPathConfigMap = "local-path-config"

	// nodesAppNodeLabel is the label of the workers that the application of a spec may run on. The specs move the application by
	// putting the label on a worker and taking it off another, which, unlike a change of the node selector of its Deployment, does
	// not replace its pod: the pod is replaced when a spec says so, by a drain or by a rollout.
	nodesAppNodeLabel = "e2e.treebind.example.org/application"
	// nodesAppLabel is the label of the pods of the application, which spec.placement.appSelector selects.
	nodesAppLabel = "app.kubernetes.io/name"

	// nodesDrainTimeout is how long kubectl drain has to evict the pods of a node and see them gone. The operator has a
	// PodDisruptionBudget that lets one of its two replicas go at a time, so a node with both waits for the first to be ready on
	// another node before the second is evicted.
	nodesDrainTimeout = 5 * time.Minute
	// nodesFollowBound is how long the operator has, from the moment the application is placed on another node, to delete the sync
	// pod so that it follows: the pod of the application has to have been there for 30 seconds and the sync pod to have run for 2
	// minutes, which the one of the spec may not have yet, and the operator looks about every 30 seconds (docs/adr/0047).
	nodesFollowBound = 5 * time.Minute
)

// nodesWorkers are the two workers that the specs use. The application starts on first, and second is the worker of the remote:
// the remote keeps its repositories in an emptyDir and makes its host keys when it starts (failures_remote_test.go), so a drain of
// its node would take them away, and the node that a spec drains is first.
type nodesWorkers struct{ first, second string }

// nodesTarget is what a spec of several nodes syncs, named after the claim that it is on, in the namespace that these specs share.
// For a Treebind whose application is a Deployment, appPod is the name of the Deployment and the value of nodesAppLabel of its
// pods, and withAppPod gives the target the pod that runs.
func nodesTarget(name string) syncTarget {
	return syncTarget{
		namespace: nodesNamespace, name: name, appPod: name + "-app", appMount: "/data",
		repository: "/srv/" + name + ".git", branch: "main", clone: "/tmp/seed-" + name,
	}
}

// withAppPod is the target with another pod of the application, as one that a Deployment made in the place of the one before.
func (t syncTarget) withAppPod(pod string) syncTarget {
	t.appPod = pod
	return t
}

// severalNodes is the Context of the specs that need several nodes. It is called from the Describe of the manager with the label
// nodes, so that make test-e2e-nodes runs it alone and the other targets leave it out.
func severalNodes() {
	var workers nodesWorkers

	BeforeAll(func() {
		// The definition of done gives the operator the agent image when it runs in the same run, and a run of the label nodes alone
		// does not run it.
		if agentImage == "" {
			installAgentImage()
		}

		By("waiting for two workers that are ready and take pods")
		Eventually(func(g Gomega) {
			g.Expect(len(readyWorkers(g))).To(BeNumerically(">=", 2),
				"the specs need two workers: run them with make test-e2e-nodes, which makes the cluster of hack/nodes/kind.yaml")
		}, 3*time.Minute).Should(Succeed())

		setUpSharedClass()
		startRemoteFor(nodesNamespace)

		By("choosing the worker of the remote as the second, and another as the first, where the application starts")
		remoteNode, err := utils.Run(exec.Command("kubectl", "get", "pods", "-n", remoteNamespace,
			"-l", "app.kubernetes.io/component="+remoteDeployment, "-o", "jsonpath={.items[0].spec.nodeName}"))
		Expect(err).NotTo(HaveOccurred(), "Failed to read the node of the remote")
		workers.second = strings.TrimSpace(remoteNode)
		for _, node := range readyWorkers(Default) {
			if node != workers.second {
				workers.first = node
				break
			}
		}
		Expect(workers.second).NotTo(BeEmpty(), "the remote has no node")
		Expect(workers.first).NotTo(BeEmpty(), "no worker but the one of the remote is ready")
		_, _ = fmt.Fprintf(GinkgoWriter, "the first worker is %s, and the second, with the remote, is %s\n", workers.first,
			workers.second)

		expectSharedClass(workers)
	})

	AfterAll(func() {
		By("putting the workers back as they were, and removing the namespace of the specs and the remote")
		for _, node := range []string{workers.first, workers.second} {
			if node == "" {
				continue
			}
			_, _ = utils.Run(exec.Command("kubectl", "uncordon", node))
			_, _ = utils.Run(exec.Command("kubectl", "label", "node", node, nodesAppNodeLabel+"-"))
		}
		for _, ns := range []string{nodesNamespace, remoteNamespace} {
			_, _ = utils.Run(exec.Command("kubectl", "delete", "namespace", ns, "--ignore-not-found", "--timeout=3m"))
		}

		// The provisioner removes the directory of a volume, with a pod of its own, once its claim is gone. A cluster that is deleted
		// before that leaves the directory in the one of the machine, with files of root that the user who ran the specs cannot remove.
		By("waiting for the provisioner to remove the volumes of the class " + nodesClass)
		Eventually(func(g Gomega) {
			g.Expect(sharedVolumes(g)).To(BeEmpty(), "volumes of the class %s are left", nodesClass)
		}, 2*time.Minute).Should(Succeed())
	})

	Context("on a claim that many nodes mount, without appSelector", func() {
		target := nodesTarget("many")
		BeforeAll(func() {
			seedNodesRepository(target)

			By("applying the claim of ReadWriteMany, the Treebind and the pod of the application")
			applyManifest(manyNodesManifest(target, workers))
		})
		AfterAll(func() { tearDownNodes(target) })
		AfterEach(func() { diagnoseNodes(target) })

		It("should give the sync pod no affinity, so that it runs on another node than the application, and sync", func() {
			syncFromAnotherNode(target, workers)
		})
	})

	Context("on a claim that one node mounts, with appSelector", func() {
		target := nodesTarget("one")
		// written are the files that the specs below write on either side, which both sides have to hold after each.
		written := []string{nodesSeedFile}
		BeforeAll(func() {
			seedNodesRepository(target)

			// The application comes after the Treebind, so that the first spec sees the sync pod wait for it.
			By("applying the claim of ReadWriteOnce and the Treebind, without the application")
			applyManifest(oneNodeManifest(target))
		})
		AfterAll(func() { tearDownNodes(target) })
		AfterEach(func() { diagnoseNodes(target) })

		It("should keep the sync pod Pending until the application has a node, and then have the scheduler put it there", func() {
			written = append(written, placeBesideTheApplication(target, workers)...)
		})

		It("should bring the application and the sync pod to the other node when their node is drained, and sync", func() {
			written = append(written, drainTheirNode(target, workers, written)...)
		})

		It("should replace the sync pod beside the application when the application moves to another node", func() {
			followTheApplication(target, workers, written)
		})
	})

	// It comes last, because it pauses the first worker, so that no other spec runs on a node that came back from a pause.
	Context("on a claim that many nodes mount, when the node of the sync pod that holds the writer lock goes away", func() {
		holderNodeGoes(&workers)
	})
}

// syncFromAnotherNode checks that the sync pod of a Treebind without appSelector, on a claim of ReadWriteMany, has no affinity and
// no node from the operator, and runs on the second worker, which spec.agent.nodeSelector names, while the application runs on the
// first, and that it syncs the claim in both directions from there.
func syncFromAnotherNode(t syncTarget, w nodesWorkers) {
	By("waiting for the sync pod to be ready")
	var sync syncPodState
	Eventually(func(g Gomega) {
		sync = t.syncPod(g)
		g.Expect(sync.ready).To(BeTrue(), "the sync pod is not ready")
	}, dodRestartBound).Should(Succeed())

	By("checking that the sync pod runs on the second worker and the application on the first")
	Expect(sync.node).To(Equal(w.second), "the sync pod is not on the node that spec.agent.nodeSelector names")
	appNode, err := utils.Run(exec.Command("kubectl", "get", "pod", t.appPod, "-n", t.namespace, "-o", "jsonpath={.spec.nodeName}"))
	Expect(err).NotTo(HaveOccurred(), "Failed to read the pod of the application")
	Expect(strings.TrimSpace(appNode)).To(Equal(w.first), "the application is not on the first worker")

	By("checking that the operator gave the sync pod no affinity and no node, and the node selector of spec.agent")
	spec := syncTemplate(t)
	Expect(spec.Affinity).To(BeNil(), "the sync pod of a claim that many nodes mount has an affinity")
	Expect(spec.NodeName).To(BeEmpty(), "the operator set the node of the sync pod")
	Expect(spec.NodeSelector).To(HaveKeyWithValue(corev1.LabelHostname, w.second))
	Expect(scheduledBy(t, sync.uid)).To(Equal(scheduledByTheScheduler(t, w.second)))

	By("seeing the seeded file in the pod of the application")
	Eventually(func(g Gomega) {
		g.Expect(t.appFile(g, nodesSeedFile)).To(Equal("hello"))
	}, dodBound).Should(Succeed())

	By("writing a file in the pod of the application and pushing a commit from Git, and seeing each on the other side")
	wrote := time.Now()
	t.appWrite("many-app.txt", "written on the first worker")
	t.pushFromGit("many-git.txt", "pushed from git")
	expectBothSidesHold(t, nodesSeedFile, "many-app.txt", "many-git.txt")
	Eventually(func(g Gomega) {
		t.expectSyncedAtTip(g, wrote)
	}, dodReportBound).Should(Succeed())
}

// placeBesideTheApplication checks that the sync pod of a Treebind with appSelector, on a claim of ReadWriteOnce, waits without a node
// while no pod of the application has one, with Ready saying so, and that it has a required pod affinity to the pods of the
// application and no node from the operator. It then starts the application on the first worker, and checks that the scheduler puts
// the sync pod there and that it syncs in both directions. It returns the files that it wrote.
func placeBesideTheApplication(t syncTarget, w nodesWorkers) []string {
	By("seeing the sync pod wait without a node, and Ready say why, while the application has no pod")
	Eventually(func(g Gomega) {
		output, err := utils.Run(exec.Command("kubectl", "get", "pod", t.syncPodName(), "-n", t.namespace, "-o",
			`jsonpath={.status.phase}|{.spec.nodeName}|{.status.conditions[?(@.type=="PodScheduled")].reason}|`+
				`{.status.conditions[?(@.type=="PodScheduled")].message}`))
		g.Expect(err).NotTo(HaveOccurred(), "Failed to read the sync pod")
		// The message of the scheduler is last, so that a bar in it would not split it.
		fields := strings.SplitN(strings.TrimSpace(output), "|", 4)
		g.Expect(fields).To(HaveLen(4), "kubectl answered %q", output)
		g.Expect(fields[0]).To(Equal("Pending"))
		g.Expect(fields[1]).To(BeEmpty(), "the sync pod has a node")
		g.Expect(fields[2]).To(Equal(corev1.PodReasonUnschedulable))
		g.Expect(fields[3]).To(ContainSubstring("pod affinity"), "the scheduler does not say that the affinity holds the pod")

		status, reason, message := t.readyCondition(g)
		g.Expect(status).To(Equal("False"))
		g.Expect(reason).To(Equal("SyncPodUnschedulable"))
		g.Expect(message).To(ContainSubstring("it may only run on the node of a pod that spec.placement.appSelector selects"))
	}, dodRestartBound).Should(Succeed())

	By("checking that the operator gave the sync pod a required pod affinity to the application, and no node")
	spec := syncTemplate(t)
	Expect(spec.NodeName).To(BeEmpty(), "the operator set the node of the sync pod")
	Expect(spec.Affinity).To(Equal(&corev1.Affinity{PodAffinity: &corev1.PodAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
			LabelSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{nodesAppLabel: t.appPod},
				// A sync pod is never the application, whatever its labels (docs/storage-support.md#choosing-the-selector).
				MatchExpressions: []metav1.LabelSelectorRequirement{{
					Key: "app.kubernetes.io/managed-by", Operator: metav1.LabelSelectorOpNotIn, Values: []string{"treebind-operator"},
				}},
			},
			TopologyKey: corev1.LabelHostname,
		}},
	}}))

	By("starting the application on the first worker")
	allowApplicationOn(w.first)
	applyManifest(oneNodeAppManifest(t))
	var appPod, appNode string
	Eventually(func(g Gomega) {
		appPod, appNode = runningApp(g, t)
	}, dodRestartBound).Should(Succeed())
	Expect(appNode).To(Equal(w.first), "the application is not on the only worker with the label %s", nodesAppNodeLabel)

	By("seeing the scheduler put the sync pod on the node of the application, and the sync pod be ready")
	var sync syncPodState
	Eventually(func(g Gomega) {
		sync = t.syncPod(g)
		g.Expect(sync.ready).To(BeTrue(), "the sync pod is not ready")
	}, dodRestartBound).Should(Succeed())
	Expect(sync.node).To(Equal(w.first), "the sync pod is not beside the application")
	Expect(scheduledBy(t, sync.uid)).To(Equal(scheduledByTheScheduler(t, w.first)))

	By("writing a file in the pod of the application and pushing a commit from Git, and seeing each on the other side")
	app := t.withAppPod(appPod)
	wrote := time.Now()
	app.appWrite("beside-app.txt", "written beside the sync pod")
	t.pushFromGit("beside-git.txt", "pushed from git")
	files := []string{"beside-app.txt", "beside-git.txt"}
	expectBothSidesHold(app, append([]string{nodesSeedFile}, files...)...)
	Eventually(func(g Gomega) {
		t.expectSyncedAtTip(g, wrote)
	}, dodReportBound).Should(Succeed())
	return files
}

// drainTheirNode drains the first worker, where the application and its sync pod run, right after a file was written in the pod of
// the application and a commit was pushed from Git, and checks that both come back on the second worker, that each change arrives on
// the other side with nothing lost of what was written before, and that the Treebind is Synced again. It returns the files that it
// wrote.
func drainTheirNode(t syncTarget, w nodesWorkers, written []string) []string {
	var appPod string
	Eventually(func(g Gomega) {
		var node string
		appPod, node = runningApp(g, t)
		g.Expect(node).To(Equal(w.first))
	}).Should(Succeed())
	before := t.syncPod(Default)
	Expect(before.node).To(Equal(w.first), "the sync pod is not on the first worker")
	remotePod := remotePodUID()

	By("letting the application run on the second worker as well")
	allowApplicationOn(w.second)

	By("writing a file in the pod of the application and pushing a commit from Git, and draining their node at once")
	files := []string{"before-drain-app.txt", "before-drain-git.txt"}
	t.withAppPod(appPod).appWrite(files[0], "written just before the drain")
	t.pushFromGit(files[1], "pushed just before the drain")
	drained := time.Now()
	_, err := utils.Run(exec.Command("kubectl", "drain", w.first, "--ignore-daemonsets", "--delete-emptydir-data",
		"--timeout="+nodesDrainTimeout.String()))
	Expect(err).NotTo(HaveOccurred(), "Failed to drain the first worker")
	_, _ = fmt.Fprintf(GinkgoWriter, "the drain took %s\n", since(drained))

	By("seeing the application and the sync pod come back on the second worker")
	var app syncTarget
	Eventually(func(g Gomega) {
		pod, node := runningApp(g, t)
		g.Expect(node).To(Equal(w.second), "the application is not on the second worker")
		app = t.withAppPod(pod)
	}, dodRestartBound).Should(Succeed())
	var after syncPodState
	Eventually(func(g Gomega) {
		after = t.syncPod(g)
		g.Expect(after.uid).NotTo(Equal(before.uid), "the sync pod is the one that was on the drained node")
		g.Expect(after.terminating).To(BeFalse())
		g.Expect(after.ready).To(BeTrue(), "the sync pod is not ready")
	}, dodRestartBound).Should(Succeed())
	Expect(after.node).To(Equal(w.second), "the sync pod is not beside the application")
	Expect(scheduledBy(t, after.uid)).To(Equal(scheduledByTheScheduler(t, w.second)))
	_, _ = fmt.Fprintf(GinkgoWriter, "both pods were ready on the second worker %s after the drain began\n", since(drained))

	By("seeing every file on both sides, and the Treebind Synced at the tip of the remote")
	expectBothSidesHold(app, append(append([]string{}, written...), files...)...)
	Eventually(func(g Gomega) {
		t.expectSyncedAtTip(g, drained)
	}, dodReportBound).Should(Succeed())
	Expect(remotePodUID()).To(Equal(remotePod), "the pod of the remote was replaced, and with it its repositories")

	By("letting the first worker take pods again")
	_, err = utils.Run(exec.Command("kubectl", "uncordon", w.first))
	Expect(err).NotTo(HaveOccurred(), "Failed to uncordon the first worker")
	return files
}

// followTheApplication moves the application from the second worker back to the first, by taking the label of the application off
// the second and rolling the Deployment out, right after a file was written in its pod and a commit was pushed from Git. The second
// worker takes pods all along. It checks that the operator deletes the sync pod and says so in the event SyncPodFollowsApplication,
// that the scheduler puts its replacement beside the application, and that each change arrives on the other side with nothing lost
// of what was written before, and the Treebind is Synced again.
func followTheApplication(t syncTarget, w nodesWorkers, written []string) {
	var appPod string
	Eventually(func(g Gomega) {
		var node string
		appPod, node = runningApp(g, t)
		g.Expect(node).To(Equal(w.second))
	}).Should(Succeed())
	before := t.syncPod(Default)
	Expect(before.node).To(Equal(w.second), "the sync pod is not on the second worker")

	By("letting the application run on the first worker only, which leaves its pod where it is")
	denyApplicationOn(w.second)

	By("writing a file in the pod of the application and pushing a commit from Git, and rolling the application out at once")
	files := []string{"before-move-app.txt", "before-move-git.txt"}
	t.withAppPod(appPod).appWrite(files[0], "written just before the move")
	t.pushFromGit(files[1], "pushed just before the move")
	moved := time.Now()
	_, err := utils.Run(exec.Command("kubectl", "rollout", "restart", "deployment/"+t.appPod, "-n", t.namespace))
	Expect(err).NotTo(HaveOccurred(), "Failed to roll the application out")

	By("seeing the application run on the first worker")
	var app syncTarget
	Eventually(func(g Gomega) {
		pod, node := runningApp(g, t)
		g.Expect(node).To(Equal(w.first), "the application is not on the first worker")
		app = t.withAppPod(pod)
	}, dodRestartBound).Should(Succeed())

	By("seeing the operator delete the sync pod, which the application left, and say so in an event on the Treebind")
	Eventually(func(g Gomega) {
		g.Expect(t.treebindEvents(g, "SyncPodFollowsApplication")).To(ContainElement(And(
			HavePrefix("Deleted the sync pod "+t.syncPodName()+" on the node "+w.second+","),
			HaveSuffix("beside the application on "+w.first+" and the volume can move there"),
		)))
	}, nodesFollowBound).Should(Succeed())
	_, _ = fmt.Fprintf(GinkgoWriter, "the operator deleted the sync pod %s after the rollout began\n", since(moved))

	By("seeing the scheduler put the new sync pod beside the application, on the first worker")
	var after syncPodState
	Eventually(func(g Gomega) {
		after = t.syncPod(g)
		g.Expect(after.uid).NotTo(Equal(before.uid), "the sync pod is the one that the application left")
		g.Expect(after.terminating).To(BeFalse())
		g.Expect(after.ready).To(BeTrue(), "the sync pod is not ready")
	}, dodRestartBound).Should(Succeed())
	Expect(after.node).To(Equal(w.first), "the sync pod is not beside the application")
	Expect(scheduledBy(t, after.uid)).To(Equal(scheduledByTheScheduler(t, w.first)))
	unschedulable, err := utils.Run(exec.Command("kubectl", "get", "node", w.second, "-o", "jsonpath={.spec.unschedulable}"))
	Expect(err).NotTo(HaveOccurred(), "Failed to read the second worker")
	Expect(strings.TrimSpace(unschedulable)).To(BeEmpty(), "the second worker did not take pods, so it was not the affinity that chose")

	By("seeing every file on both sides, and the Treebind Synced at the tip of the remote")
	expectBothSidesHold(app, append(append([]string{}, written...), files...)...)
	Eventually(func(g Gomega) {
		t.expectSyncedAtTip(g, moved)
	}, dodReportBound).Should(Succeed())

	By("checking that the operator never set the node of the sync pod")
	Expect(syncTemplate(t).NodeName).To(BeEmpty(), "the operator set the node of the sync pod")
}

// readyWorkers lists the nodes without the role of the control plane that are ready and take pods.
func readyWorkers(g Gomega) []string {
	output, err := utils.Run(exec.Command("kubectl", "get", "nodes", "--selector", "!node-role.kubernetes.io/control-plane",
		"-o", `go-template={{range .items}}{{$node := .metadata.name}}{{if not .spec.unschedulable}}`+
			`{{range .status.conditions}}{{if and (eq .type "Ready") (eq .status "True")}}{{$node}}{{"\n"}}{{end}}{{end}}`+
			`{{end}}{{end}}`))
	g.Expect(err).NotTo(HaveOccurred(), "Failed to read the nodes")
	return utils.GetNonEmptyLines(output)
}

// setUpSharedClass makes kind's provisioner make the volumes of the class nodesClass in nodesSharedPath, and makes the class. It adds
// the class to the configuration of the provisioner and keeps the rest, so that the class standard stays as kind made it. The
// provisioner reads its configuration when it starts, and the specs do not wait for it to see the change by itself, so it is started
// again.
func setUpSharedClass() {
	By("making the class " + nodesClass + ", whose volumes are in the directory that every node mounts")
	output, err := utils.Run(exec.Command("kubectl", "get", "configmap", localPathConfigMap, "-n", localPathNamespace,
		"-o", `jsonpath={.data.config\.json}`))
	Expect(err).NotTo(HaveOccurred(), "Failed to read the configuration of the provisioner of kind")
	config := map[string]any{}
	Expect(json.Unmarshal([]byte(output), &config)).To(Succeed(), "the configuration of the provisioner is not JSON: %s", output)
	config["storageClassConfigs"] = map[string]any{nodesClass: map[string]string{"sharedFileSystemPath": nodesSharedPath}}
	changed, err := json.Marshal(config)
	Expect(err).NotTo(HaveOccurred())
	patch, err := json.Marshal(map[string]any{"data": map[string]string{"config.json": string(changed)}})
	Expect(err).NotTo(HaveOccurred())
	_, err = utils.Run(exec.Command("kubectl", "patch", "configmap", localPathConfigMap, "-n", localPathNamespace,
		"--type=merge", "-p", string(patch)))
	Expect(err).NotTo(HaveOccurred(), "Failed to change the configuration of the provisioner")
	applyManifest(`apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: ` + nodesClass + `
provisioner: rancher.io/local-path
volumeBindingMode: WaitForFirstConsumer
reclaimPolicy: Delete
`)
	for _, args := range [][]string{
		{"rollout", "restart", "deployment/local-path-provisioner"},
		{"rollout", "status", "deployment/local-path-provisioner", "--timeout=180s"},
	} {
		_, err = utils.Run(exec.Command("kubectl", append(args, "-n", localPathNamespace)...))
		Expect(err).NotTo(HaveOccurred(), "Failed to start the provisioner again")
	}
}

// expectSharedClass checks that a volume of the class nodesClass holds the same files on the two workers: a pod on the first writes
// a file, and a pod on the second reads it, through one claim of ReadWriteOnce. A cluster whose nodes do not mount the directory of
// hack/nodes/kind.yaml gives each node a directory of its own, and the specs that move the application would see its files go.
func expectSharedClass(w nodesWorkers) {
	By("checking that a volume of the class " + nodesClass + " holds the same files on both workers")
	pod := func(name, node, command string) string {
		return `---
apiVersion: v1
kind: Pod
metadata:
  name: ` + name + `
  namespace: ` + nodesNamespace + `
spec:
  nodeSelector: {kubernetes.io/hostname: ` + node + `}
  terminationGracePeriodSeconds: 1
  containers:
  - name: probe
    image: ` + dodAppImage + `
    command: ["sh", "-c", ` + strconv.Quote(command) + `]
    volumeMounts:
    - {name: data, mountPath: /data}
  volumes:
  - name: data
    persistentVolumeClaim:
      claimName: shared-probe
`
	}
	applyManifest(`apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: shared-probe
  namespace: ` + nodesNamespace + `
spec:
  accessModes: [ReadWriteOnce]
  storageClassName: ` + nodesClass + `
  resources:
    requests:
      storage: 10Mi
` + pod("shared-probe-first", w.first, "echo "+w.first+" > /data/probe && sleep 3600") +
		pod("shared-probe-second", w.second, "sleep 3600"))
	Eventually(func(g Gomega) {
		content, err := utils.ReadInPod(context.Background(), nodesNamespace, "shared-probe-second", "/data/probe")
		g.Expect(err).NotTo(HaveOccurred(), "the file that the pod on the first worker wrote is not in the pod on the second")
		g.Expect(content).To(Equal(w.first))
	}, dodRestartBound).Should(Succeed(), "the nodes do not share the directory of the class: is the cluster the one of "+
		"hack/nodes/kind.yaml?")
	_, err := utils.Run(exec.Command("kubectl", "delete", "-n", nodesNamespace, "pod/shared-probe-first", "pod/shared-probe-second",
		"--grace-period=0", "--force"))
	Expect(err).NotTo(HaveOccurred(), "Failed to remove the pods that probed the class")
	_, err = utils.Run(exec.Command("kubectl", "delete", "-n", nodesNamespace, "pvc/shared-probe", "--timeout=2m"))
	Expect(err).NotTo(HaveOccurred(), "Failed to remove the claim that probed the class")
}

// sharedVolumes lists the volumes of the class nodesClass.
func sharedVolumes(g Gomega) []string {
	output, err := utils.Run(exec.Command("kubectl", "get", "persistentvolumes",
		"-o", `go-template={{range .items}}{{if eq .spec.storageClassName "`+nodesClass+`"}}{{.metadata.name}}{{"\n"}}{{end}}{{end}}`))
	g.Expect(err).NotTo(HaveOccurred(), "Failed to read the volumes")
	return utils.GetNonEmptyLines(output)
}

// seedNodesRepository makes a bare repository of the target's own on the remote, and seeds it from the clone that the pushes from
// Git use.
func seedNodesRepository(t syncTarget) {
	By("seeding a repository of its own on the remote")
	_, err := remoteShell("git init -q --bare --initial-branch=" + t.branch + " " + t.repository)
	Expect(err).NotTo(HaveOccurred(), "Failed to make the repository")
	Expect(t.repo().Seed(nodesSeedFile, "hello")).To(Succeed(), "Failed to seed the repository")
}

// nodesClaimAndTreebind is the claim of the class nodesClass with an access mode, and the Treebind of the target that syncs it in
// both directions, as the definition of done does, with the fields of spec that are given, each a line of two spaces' indent.
func nodesClaimAndTreebind(t syncTarget, accessMode string, spec ...string) string {
	return `apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: ` + t.name + `-data
  namespace: ` + t.namespace + `
spec:
  accessModes: [` + accessMode + `]
  storageClassName: ` + nodesClass + `
  resources:
    requests:
      storage: 100Mi
---
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata:
  name: ` + t.name + `
  namespace: ` + t.namespace + `
spec:
  repository:
    url: ` + remoteSSH + t.repository + `
    branch: ` + t.branch + `
    auth:
      sshKeySecretRef: {name: dev-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: dev-known-hosts, key: known_hosts}
  target:
    claimName: ` + t.name + `-data
    subPath: ` + dodSubPath + `
  sync:
    direction: bidirectional
    interval: ` + dodInterval + `
    settleTime: ` + dodSettleTime + `
` + strings.Join(spec, "\n") + `
`
}

// manyNodesManifest is the claim of ReadWriteMany and its Treebind without appSelector, whose sync pod spec.agent puts on the second
// worker, and the pod of the application on the first.
func manyNodesManifest(t syncTarget, w nodesWorkers) string {
	return nodesClaimAndTreebind(t, "ReadWriteMany", "  agent:", "    nodeSelector: {kubernetes.io/hostname: "+w.second+"}") +
		nodesAppPodManifest(t, w.first)
}

// nodesAppPodManifest is the pod of the application of the target on a node, which mounts its claim with the subPath of the
// Treebind.
func nodesAppPodManifest(t syncTarget, node string) string {
	return `---
apiVersion: v1
kind: Pod
metadata:
  name: ` + t.appPod + `
  namespace: ` + t.namespace + `
spec:
  nodeSelector: {kubernetes.io/hostname: ` + node + `}
  terminationGracePeriodSeconds: 1
  containers:
  - name: app
    image: ` + dodAppImage + `
    command: ["sleep", "3600"]
    volumeMounts:
    - {name: data, mountPath: ` + t.appMount + `, subPath: ` + dodSubPath + `}
  volumes:
  - name: data
    persistentVolumeClaim:
      claimName: ` + t.name + `-data
`
}

// oneNodeManifest is the claim of ReadWriteOnce and its Treebind, whose appSelector selects the pods of the application.
func oneNodeManifest(t syncTarget) string {
	return nodesClaimAndTreebind(t, "ReadWriteOnce", "  placement:", "    appSelector:",
		"      matchLabels: {"+nodesAppLabel+": "+t.appPod+"}")
}

// oneNodeAppManifest is the Deployment of the application of the claim of ReadWriteOnce: one pod, which the appSelector of the Treebind
// selects, on a worker with the label nodesAppNodeLabel. It is replaced with Recreate, as docs/storage-support.md asks of an
// application with such a claim, so that the old pod is gone before the new one is made. sleep, the first process of its container,
// does not end when it is asked to, and the grace period is short so that a move does not wait for it.
func oneNodeAppManifest(t syncTarget) string {
	return `apiVersion: apps/v1
kind: Deployment
metadata:
  name: ` + t.appPod + `
  namespace: ` + t.namespace + `
spec:
  replicas: 1
  strategy:
    type: Recreate
  selector:
    matchLabels: {` + nodesAppLabel + `: ` + t.appPod + `}
  template:
    metadata:
      labels: {` + nodesAppLabel + `: ` + t.appPod + `}
    spec:
      nodeSelector: {` + nodesAppNodeLabel + `: "true"}
      terminationGracePeriodSeconds: 1
      containers:
      - name: app
        image: ` + dodAppImage + `
        command: ["sleep", "3600"]
        volumeMounts:
        - {name: data, mountPath: ` + t.appMount + `, subPath: ` + dodSubPath + `}
      volumes:
      - name: data
        persistentVolumeClaim:
          claimName: ` + t.name + `-data
`
}

// applyManifest applies a manifest.
func applyManifest(manifest string) {
	cmd := exec.Command("kubectl", "apply", "-f", "-")
	cmd.Stdin = strings.NewReader(manifest)
	_, err := utils.Run(cmd)
	Expect(err).NotTo(HaveOccurred(), "Failed to apply the manifest")
}

// allowApplicationOn puts the label nodesAppNodeLabel on a worker, so that the application may run there, and denyApplicationOn
// takes it off, which leaves a pod that runs there where it is.
func allowApplicationOn(node string) {
	_, err := utils.Run(exec.Command("kubectl", "label", "node", node, nodesAppNodeLabel+"=true", "--overwrite"))
	Expect(err).NotTo(HaveOccurred(), "Failed to label the node %s", node)
}

func denyApplicationOn(node string) {
	_, err := utils.Run(exec.Command("kubectl", "label", "node", node, nodesAppNodeLabel+"-"))
	Expect(err).NotTo(HaveOccurred(), "Failed to take the label off the node %s", node)
}

// runningApp reads the pods of the application of the Deployment of the target once, and returns the one that is not being deleted
// and its node. It fails while there is not exactly one, or while that one is not ready.
func runningApp(g Gomega, t syncTarget) (pod, node string) {
	output, err := utils.Run(exec.Command("kubectl", "get", "pods", "-n", t.namespace, "-l", nodesAppLabel+"="+t.appPod,
		"-o", `go-template={{range .items}}{{if not .metadata.deletionTimestamp}}{{.metadata.name}}|{{.spec.nodeName}}|`+
			`{{range .status.conditions}}{{if eq .type "Ready"}}{{.status}}{{end}}{{end}}{{"\n"}}{{end}}{{end}}`))
	g.Expect(err).NotTo(HaveOccurred(), "Failed to read the pods of the application")
	pods := utils.GetNonEmptyLines(output)
	g.Expect(pods).To(HaveLen(1), "the application has not one pod that is not being deleted")
	fields := strings.Split(pods[0], "|")
	g.Expect(fields).To(HaveLen(3), "kubectl answered %q", output)
	g.Expect(fields[2]).To(Equal("True"), "the pod %s of the application is not ready", fields[0])
	return fields[0], fields[1]
}

// syncTemplate is the pod template of the StatefulSet of the Treebind, which is what the operator makes of the sync pod: the
// StatefulSet makes the pod from it, and the scheduler gives the pod its node.
func syncTemplate(t syncTarget) corev1.PodSpec {
	output, err := utils.Run(exec.Command("kubectl", "get", "statefulset", t.name+"-sync", "-n", t.namespace, "-o", "json"))
	Expect(err).NotTo(HaveOccurred(), "Failed to read the StatefulSet of the Treebind")
	var statefulSet appsv1.StatefulSet
	Expect(json.Unmarshal([]byte(output), &statefulSet)).To(Succeed())
	return statefulSet.Spec.Template.Spec
}

// scheduledBy is who said that the pod with the uid was given a node, and what, from the event Scheduled of the pod.
func scheduledBy(t syncTarget, uid string) string {
	var said string
	Eventually(func(g Gomega) {
		output, err := utils.Run(exec.Command("kubectl", "get", "events", "-n", t.namespace,
			"--field-selector", "involvedObject.uid="+uid+",reason=Scheduled",
			"-o", `go-template={{range .items}}{{.reportingComponent}}|{{.message}}{{"\n"}}{{end}}`))
		g.Expect(err).NotTo(HaveOccurred(), "Failed to read the events of the pod")
		events := utils.GetNonEmptyLines(output)
		g.Expect(events).To(HaveLen(1), "the pod has not one event Scheduled")
		said = events[0]
	}).Should(Succeed())
	return said
}

// scheduledByTheScheduler is what scheduledBy reads of the sync pod of the target when the scheduler gave it the node: a pod whose
// node is set by whoever makes it is not scheduled, and has no such event.
func scheduledByTheScheduler(t syncTarget, node string) string {
	return "default-scheduler|Successfully assigned " + t.namespace + "/" + t.syncPodName() + " to " + node
}

// readyCondition is the status, the reason and the message of the condition Ready of the Treebind.
func (t syncTarget) readyCondition(g Gomega) (status, reason, message string) {
	output, err := utils.Run(exec.Command("kubectl", "get", "treebind", t.name, "-n", t.namespace, "-o",
		`jsonpath={.status.conditions[?(@.type=="Ready")].status}|{.status.conditions[?(@.type=="Ready")].reason}|`+
			`{.status.conditions[?(@.type=="Ready")].message}`))
	g.Expect(err).NotTo(HaveOccurred(), "Failed to read the Treebind")
	// The message is last, so that a bar in the words of the scheduler that it quotes would not split it.
	values := strings.SplitN(strings.TrimSpace(output), "|", 3)
	g.Expect(values).To(HaveLen(3), "kubectl answered %q", output)
	return values[0], values[1], values[2]
}

// treebindEvents lists the messages of the events of a reason on the Treebind.
func (t syncTarget) treebindEvents(g Gomega, reason string) []string {
	output, err := utils.Run(exec.Command("kubectl", "get", "events", "-n", t.namespace,
		"--field-selector", "involvedObject.kind=Treebind,involvedObject.name="+t.name+",reason="+reason,
		"-o", `go-template={{range .items}}{{.message}}{{"\n"}}{{end}}`))
	g.Expect(err).NotTo(HaveOccurred(), "Failed to read the events of the Treebind")
	return utils.GetNonEmptyLines(output)
}

// remotePodUID is the uid of the pod of the remote, whose repositories go with it.
func remotePodUID() string {
	output, err := utils.Run(exec.Command("kubectl", "get", "pods", "-n", remoteNamespace,
		"-l", "app.kubernetes.io/component="+remoteDeployment, "-o", "jsonpath={.items[*].metadata.uid}"))
	Expect(err).NotTo(HaveOccurred(), "Failed to read the pod of the remote")
	return strings.TrimSpace(output)
}

// expectBothSidesHold waits for the pod of the application and the branch of the remote to hold the same files with the same
// contents, and for those to be the files given: a change on either side arrived on the other, and nothing was lost on either.
func expectBothSidesHold(app syncTarget, files ...string) {
	Eventually(func(g Gomega) {
		inApp, onRemote := app.appChecksums(g), app.remoteChecksums(g)
		g.Expect(inApp).To(Equal(onRemote), "the two sides differ: %v", differences(inApp, onRemote))
		names := make([]string, 0, len(inApp))
		for _, line := range inApp {
			// sha256sum prints the checksum, two spaces and the path, which find began with ./.
			_, path, _ := strings.Cut(line, "  ")
			names = append(names, strings.TrimPrefix(path, "./"))
		}
		g.Expect(names).To(ConsistOf(files), "the files are not the ones that were written")
	}, dodBound).Should(Succeed())
}

// tearDownNodes removes what a spec of several nodes made, so that one that failed leaves nothing to the next: the Treebind, whose
// sync pod goes with it, the application, the claim, the repository and the clone.
func tearDownNodes(t syncTarget) {
	By("removing the Treebind, the application, the claim and the repository")
	_, _ = utils.Run(exec.Command("kubectl", "delete", "-n", t.namespace, "treebind/"+t.name, "deployment/"+t.appPod,
		"pod/"+t.appPod, "--ignore-not-found", "--grace-period=0", "--force"))
	_, _ = utils.Run(exec.Command("kubectl", "delete", "-n", t.namespace, "pvc/"+t.name+"-data", "--ignore-not-found",
		"--timeout=3m"))
	_, _ = remoteShell("rm -rf " + t.repository + " " + t.clone)
}

// diagnoseNodes writes to the log of the spec, when it failed, what a failure spec writes, and where the pods and the nodes are.
func diagnoseNodes(t syncTarget) {
	if !CurrentSpecReport().Failed() {
		return
	}
	diagnoseFailure(t)
	for _, args := range [][]string{
		{"get", "pods", "-n", t.namespace, "-o", "wide"},
		{"get", "nodes", "-L", nodesAppNodeLabel},
		{"get", "pods", "-A", "-o", "wide", "--field-selector", "status.phase!=Running"},
	} {
		output, err := utils.Run(exec.Command("kubectl", args...))
		_, _ = fmt.Fprintf(GinkgoWriter, "kubectl %s:\n%s\n(%v)\n", strings.Join(args, " "), output, err)
	}
}
