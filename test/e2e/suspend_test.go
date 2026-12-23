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
	"fmt"
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/treebind/treebind/test/utils"
)

// The pause of a Treebind (spec.suspend, docs/suspend.md) with the real operator, agent and StatefulSet controller, which envtest does
// not have: that the claim is only said to be free when the sync pod is gone, that nothing is synced during the pause and everything
// is after it, and what the guide says of files that are put back meanwhile.
const (
	susNamespace = "treebind-suspend-e2e"
	susName      = "paused"
	susClaim     = susName + "-data"
	susSubPath   = "files"
	susAppPod    = susName + "-app"
	// susClaimMount is where the pod of the application mounts the whole claim as well, to copy it and put it back as a restore does.
	susClaimMount = "/claim"
	susInterval   = "5s"
	// susHold is a finalizer that keeps the sync pod from being gone, as a node that does not answer does.
	susHold = "treebind.example.org/e2e-hold"
	// susQuiet is how long nothing may be synced for the sync to count as paused: a few intervals.
	susQuiet = 20 * time.Second
)

var sus = syncTarget{
	namespace: susNamespace, name: susName, appPod: susAppPod, appMount: "/data",
	repository: remoteRepository, branch: dodBranch, clone: "/tmp/seed",
}

// susManifest is the claim, the Treebind and the application, which is there during the pause too, as one that has to be repaired is.
var susManifest = `apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: ` + susClaim + `
  namespace: ` + susNamespace + `
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 100Mi
---
apiVersion: v1
kind: Pod
metadata:
  name: ` + susAppPod + `
  namespace: ` + susNamespace + `
spec:
  containers:
  - name: app
    image: ` + dodAppImage + `
    command: ["sleep", "3600"]
    volumeMounts:
    - {name: data, mountPath: ` + sus.appMount + `, subPath: ` + susSubPath + `}
    - {name: data, mountPath: ` + susClaimMount + `}
  volumes:
  - name: data
    persistentVolumeClaim:
      claimName: ` + susClaim + `
---
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata:
  name: ` + susName + `
  namespace: ` + susNamespace + `
spec:
  repository:
    url: ` + remoteURL + `
    branch: ` + dodBranch + `
    auth:
      sshKeySecretRef: {name: dev-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: dev-known-hosts, key: known_hosts}
  target:
    claimName: ` + susClaim + `
    subPath: ` + susSubPath + `
  sync:
    direction: bidirectional
    interval: ` + susInterval + `
    settleTime: ` + dodSettleTime + `
`

// susSet sets spec.suspend with the command of the guide.
func susSet(suspend bool) {
	GinkgoHelper()
	_, err := utils.Run(exec.Command("kubectl", "patch", "treebind", susName, "-n", susNamespace, "--type", "merge",
		"-p", fmt.Sprintf(`{"spec":{"suspend":%t}}`, suspend)))
	Expect(err).NotTo(HaveOccurred(), "Failed to set spec.suspend")
}

// susPause suspends the Treebind and waits until its claim is free, with the commands of the guide.
func susPause() {
	GinkgoHelper()
	susSet(true)
	_, err := utils.Run(exec.Command("kubectl", "wait", "treebind/"+susName, "-n", susNamespace, "--timeout=3m",
		`--for=jsonpath={.status.conditions[?(@.type=="Ready")].reason}=Suspended`))
	Expect(err).NotTo(HaveOccurred(), "The Treebind did not say that it is suspended")
	Expect(sus.syncPod(Default).uid).To(BeEmpty(), "the Treebind says that nothing uses its claim, and the sync pod is there")
	// So that a Synced that is True after the pause is from a report of the sync pod that it started.
	Eventually(func(g Gomega) { g.Expect(sus.conditions(g)["Synced"].Reason).To(Equal("Suspended")) }, dodReportBound).Should(Succeed())
}

// susResume ends the pause and waits until the sync is back, and both sides agree at the tip of the branch. An edit of the volume may
// still have to settle then, so what becomes of one is waited for.
func susResume() {
	GinkgoHelper()
	susSet(false)
	Eventually(func(g Gomega) { sus.expectSyncedAtTip(g, time.Time{}) }, dodRestartBound+dodReportBound).Should(Succeed())
}

// susShell runs a script in the pod of the application, as root, which reaches the state directory of the agent too.
func susShell(script string) {
	GinkgoHelper()
	_, err := utils.Run(exec.Command("kubectl", "-n", susNamespace, "exec", susAppPod, "--", "sh", "-ec", script))
	Expect(err).NotTo(HaveOccurred(), "Failed to run a script in the pod of the application")
}

func suspend() {
	BeforeAll(func() {
		installAgentImage()
		startRemoteFor(susNamespace)

		By("seeding the repository of the remote, and applying the claim, the application and the Treebind")
		Expect(sus.repo().Seed("both.txt", "before")).To(Succeed(), "Failed to seed the repository")
		applyManifest(susManifest)
		Eventually(func(g Gomega) { sus.expectSyncedAtTip(g, time.Time{}) }, dodRestartBound+dodReportBound).Should(Succeed())
	})

	AfterAll(func() {
		By("removing the namespace of the Treebind and the remote")
		for _, ns := range []string{susNamespace, remoteNamespace} {
			_, _ = utils.Run(exec.Command("kubectl", "delete", "namespace", ns, "--ignore-not-found", "--timeout=3m"))
		}
	})

	AfterEach(func() {
		if !CurrentSpecReport().Failed() {
			return
		}
		for _, args := range [][]string{
			{"get", "po,sts", "-n", susNamespace, "-o", "wide"},
			{"describe", "treebind", susName, "-n", susNamespace},
			{"get", "events", "-n", susNamespace, "--sort-by=.lastTimestamp"},
			{"logs", sus.syncPodName(), "-n", susNamespace, "-c", "agent", "--tail=100"},
			{"exec", susAppPod, "-n", susNamespace, "--", "ls", "-laR", sus.appMount},
		} {
			output, err := utils.Run(exec.Command("kubectl", args...))
			_, _ = fmt.Fprintf(GinkgoWriter, "kubectl %s:\n%s\n(%v)\n", strings.Join(args, " "), output, err)
		}
	})

	It("should say that the claim is free only when the sync pod is gone", func() {
		hold := func(finalizers string) {
			_, err := utils.Run(exec.Command("kubectl", "patch", "pod", sus.syncPodName(), "-n", susNamespace, "--type", "merge",
				"-p", `{"metadata":{"finalizers":`+finalizers+`}}`))
			Expect(err).NotTo(HaveOccurred(), "Failed to set the finalizers of the sync pod")
		}
		By("suspending the Treebind while something keeps its sync pod")
		hold(`["` + susHold + `"]`)
		held := true
		// A pod with a finalizer keeps the namespace from going, so it is taken away when the spec fails as well.
		DeferCleanup(func() {
			if held {
				hold("null")
			}
		})
		before := sus.syncPod(Default).uid
		susSet(true)
		Eventually(func(g Gomega) {
			g.Expect(sus.syncPod(g).terminating).To(BeTrue(), "the sync pod is not told to stop")
			g.Expect(sus.conditions(g)["Ready"].Reason).To(Equal("Suspending"))
		}, dodBound).Should(Succeed())
		Consistently(func(g Gomega) {
			g.Expect(sus.syncPod(g).uid).To(Equal(before))
			g.Expect(sus.conditions(g)["Ready"].Reason).To(Equal("Suspending"), "the claim is said to be free while the sync pod is there")
		}, susQuiet).Should(Succeed())

		By("letting the sync pod go")
		hold("null")
		held = false
		susPause()
		conditions := sus.conditions(Default)
		Expect(conditions["Ready"].Status).To(Equal(metav1.ConditionFalse))
		for _, conditionType := range []string{"Synced", "Conflict", "AgentUnreachable", "VolumeReady"} {
			Expect(conditions[conditionType].Status).To(Equal(metav1.ConditionUnknown), "%s is %+v", conditionType, conditions[conditionType])
			Expect(conditions[conditionType].Reason).To(Equal("Suspended"), "%s is %+v", conditionType, conditions[conditionType])
		}
	})

	It("should sync nothing during the pause, and what both sides changed after it", func() {
		By("changing files on each side, and one on both, during the pause")
		susPause()
		sus.appWrite("app.txt", "from the application")
		sus.appWrite("both.txt", "from the application")
		sus.pushFromGit("git.txt", "from Git")
		sus.pushFromGit("both.txt", "from Git")
		tip := sus.remoteTip(Default)
		Consistently(func(g Gomega) {
			g.Expect(sus.syncPod(g).uid).To(BeEmpty(), "a sync pod runs during the pause")
			g.Expect(sus.remoteTip(g)).To(Equal(tip), "the branch has a commit of the pause")
			g.Expect(sus.appFile(g, "both.txt")).To(Equal("from the application"))
		}, susQuiet).Should(Succeed())

		By("ending the pause: each side has the other's file, and the file of both is the winner's by the policy")
		susResume()
		Eventually(func(g Gomega) {
			g.Expect(sus.remoteFiles(g)).To(ContainElement("app.txt"))
			g.Expect(sus.appFile(g, "git.txt")).To(Equal("from Git"))
			g.Expect(sus.appFile(g, "both.txt")).To(Equal("from Git"))
		}, dodBound).Should(Succeed())
		Expect(sus.remoteFile("app.txt")).To(Equal("from the application"))
		Expect(sus.remoteFile("both.txt")).To(Equal("from Git"))
	})

	// The guide tells two restores apart, by whether the state directory of the agent is put back with the files.
	Context("putting files back during the pause", func() {
		const file, other, backup = "restored.txt", "other.txt", "/tmp/backup"

		BeforeAll(func() {
			By("copying the claim during a pause")
			sus.pushFromGit(file, "old")
			sus.pushFromGit(other, "other")
			Eventually(func(g Gomega) { g.Expect(sus.appFile(g, other)).To(Equal("other")) }, dodBound).Should(Succeed())
			susPause()
			susShell("cp -a " + susClaimMount + " " + backup)
			susResume()

			By("changing a file after the copy")
			sus.pushFromGit(file, "new")
			Eventually(func(g Gomega) { g.Expect(sus.appFile(g, file)).To(Equal("new")) }, dodBound).Should(Succeed())
		})

		It("should bring the files of the copy up to the branch when the state directory is put back with them", func() {
			susPause()
			susShell("cd " + susClaimMount + " && rm -rf " + susSubPath + "/* .treebind && cp -a " + backup + "/. .")
			Expect(sus.appFile(Default, file)).To(Equal("old"))
			susResume()
			Eventually(func(g Gomega) {
				g.Expect(sus.appFile(g, file)).To(Equal("new"), "the file that was put back is older than the branch")
			}, dodBound).Should(Succeed())
			Expect(sus.remoteFile(file)).To(Equal("new"))
		})

		It("should commit the files as they are when only they are put back, and the removal of one that is not there", func() {
			susPause()
			susShell("cd " + susClaimMount + "/" + susSubPath + " && rm -rf ./* && cp -a " + backup + "/" + susSubPath + "/. . && rm " + other)
			susResume()
			// The removals of a commit come last, so the file that was put back is there when the other is gone.
			Eventually(func(g Gomega) {
				g.Expect(sus.remoteFiles(g)).NotTo(ContainElement(other), "the branch has a file that was not put back")
			}, dodBound).Should(Succeed())
			Expect(sus.remoteFile(file)).To(Equal("old"), "the branch does not have the file that was put back")
			Expect(sus.appFile(Default, file)).To(Equal("old"))
		})

		// A move to another storage class is this, because spec.target.claimName cannot be changed.
		It("should fill a claim that was made again, empty, under the same name", func() {
			susPause()
			By("deleting the application and the claim, which nothing uses now")
			for _, what := range []string{"pod/" + susAppPod, "pvc/" + susClaim} {
				_, err := utils.Run(exec.Command("kubectl", "delete", what, "-n", susNamespace, "--grace-period=1", "--timeout=2m"))
				Expect(err).NotTo(HaveOccurred(), "Failed to delete %s", what)
			}
			Expect(sus.conditions(Default)["VolumeReady"].Reason).To(Equal("Suspended"), "the missing claim is a fault during the pause")

			By("making both again, with the manifest that they were made with, which does not name the pause")
			applyManifest(susManifest)
			_, err := utils.Run(exec.Command("kubectl", "wait", "--for=condition=Ready", "pod/"+susAppPod, "-n", susNamespace, "--timeout=3m"))
			Expect(err).NotTo(HaveOccurred(), "The pod of the application did not become ready")
			Expect(sus.conditions(Default)["Ready"].Reason).To(Equal("Suspended"), "the pause ended by itself")
			susShell("test -z \"$(ls -A " + sus.appMount + ")\"")

			susResume()
			Expect(sus.appFile(Default, file)).To(Equal("old"))
			Expect(sus.appFile(Default, "app.txt")).To(Equal("from the application"))
		})
	})
}
