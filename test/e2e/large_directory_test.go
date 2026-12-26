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

	"github.com/treebind/treebind/test/utils"
)

// A directory of many files within a small memory limit (docs/checkout.md, "Many files at once", and docs/adr/0106). The volumes of
// kind are on the disk of the node, which is ext4 on the machines that run this. There the kernel killed the sync container for
// what it held of the files, in the checkout and at the scans, although nothing changed. It is half the files and half the memory of
// the default limit: the kernel kills the same way, and it takes less time.
const (
	ldNamespace = "treebind-large-e2e"
	ldName      = "large"
	ldFiles     = 50_000
	ldMemory    = "64Mi"
	// ldBusy is how many seconds the application changes something in the directory, so that the agent looks at all of it again and
	// again. Quiet scans with a pause between them are not enough for the kernel to kill.
	ldBusy = 60
	// ldCheckoutBound is how long the first checkout may take, which took 25 seconds on a disk that nothing else used.
	ldCheckoutBound = 6 * time.Minute
)

var ld = syncTarget{
	namespace: ldNamespace, name: ldName, appPod: ldName + "-app", appMount: "/data",
	repository: remoteRepository, branch: dodBranch, clone: "/tmp/seed",
}

var ldManifest = `apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: ` + ldName + `-data
  namespace: ` + ldNamespace + `
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 1Gi
---
apiVersion: v1
kind: Pod
metadata:
  name: ` + ld.appPod + `
  namespace: ` + ldNamespace + `
spec:
  containers:
  - name: app
    image: ` + dodAppImage + `
    command: ["sleep", "3600"]
    volumeMounts:
    - {name: data, mountPath: ` + ld.appMount + `}
  volumes:
  - name: data
    persistentVolumeClaim:
      claimName: ` + ldName + `-data
---
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata:
  name: ` + ldName + `
  namespace: ` + ldNamespace + `
spec:
  repository:
    url: ` + remoteURL + `
    branch: ` + dodBranch + `
    auth:
      sshKeySecretRef: {name: dev-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: dev-known-hosts, key: known_hosts}
  target:
    claimName: ` + ldName + `-data
  sync:
    direction: bidirectional
    interval: 5s
    settleTime: ` + dodSettleTime + `
  agent:
    resources:
      requests: {memory: ` + ldMemory + `}
      limits: {memory: ` + ldMemory + `}
`

// ldSeed makes the commit with the files in the repository of the remote, 1,000 of them in a directory.
func ldSeed() {
	GinkgoHelper()
	Expect(ld.repo().Seed("first.txt", "first")).To(Succeed(), "Failed to seed the repository")
	_, err := remoteShell(fmt.Sprintf(`awk 'BEGIN {
  print "commit refs/heads/%[1]s\ncommitter dev <dev@example.com> 1700000000 +0000\ndata 4\nmany\nfrom refs/heads/%[1]s^0"
  for (i = 0; i < %[2]d; i++) printf "M 100644 inline d%%03d/%%05d\ndata 5\n%%05d\n", i / 1000, i, i
}' | git -C %[3]s fast-import --quiet`, ld.branch, ldFiles, ld.repository))
	Expect(err).NotTo(HaveOccurred(), "Failed to make the commit with the files")
	Expect(ld.remoteFiles(Default)).To(HaveLen(ldFiles + 1))
}

func largeDirectory() {
	BeforeAll(func() {
		installAgentImage()
		startRemoteFor(ldNamespace)
		By("seeding the repository of the remote, and applying the claim, the application and the Treebind")
		ldSeed()
		applyManifest(ldManifest)
	})

	AfterAll(func() {
		By("removing the namespace of the Treebind and the remote")
		for _, ns := range []string{ldNamespace, remoteNamespace} {
			_, _ = utils.Run(exec.Command("kubectl", "delete", "namespace", ns, "--ignore-not-found", "--timeout=3m"))
		}
	})

	AfterEach(func() {
		if !CurrentSpecReport().Failed() {
			return
		}
		for _, args := range [][]string{
			{"get", "po,sts", "-n", ldNamespace, "-o", "wide"},
			{"describe", "pod", ld.syncPodName(), "-n", ldNamespace},
			{"describe", "treebind", ldName, "-n", ldNamespace},
			{"logs", ld.syncPodName(), "-n", ldNamespace, "-c", "agent", "--tail=100"},
			{"logs", ld.syncPodName(), "-n", ldNamespace, "-c", "agent", "--tail=100", "--previous"},
		} {
			output, err := utils.Run(exec.Command("kubectl", args...))
			_, _ = fmt.Fprintf(GinkgoWriter, "kubectl %s:\n%s\n(%v)\n", strings.Join(args, " "), output, err)
		}
	})

	It("should be kept in step without a restart of the sync container", func() {
		By("waiting for the first checkout")
		Eventually(func(g Gomega) { ld.expectSyncedAtTip(g, time.Time{}) }, ldCheckoutBound, 2*time.Second).Should(Succeed())

		volume, err := utils.Run(exec.Command("kubectl", "get", "treebind", ldName, "-n", ldNamespace, "-o", "jsonpath={.status.volume.fsType}"))
		Expect(err).NotTo(HaveOccurred())
		if volume != "ext4" {
			Skip("the volumes of this cluster are of " + volume + ", which never had the problem")
		}
		before := ld.syncPod(Default)
		Expect(before.uid).NotTo(BeEmpty())
		Expect(before.restarts).To(BeZero(), "the sync container was started again in the checkout")

		By("making and removing a directory in the application, again and again")
		_, err = utils.Run(exec.Command("kubectl", "exec", ld.appPod, "-n", ldNamespace, "--", "sh", "-c", fmt.Sprintf(
			`end=$(($(date +%%s) + %d)); while [ $(date +%%s) -lt $end ]; do mkdir %[2]s/d000/x && rmdir %[2]s/d000/x; sleep 0.05; done`,
			ldBusy, ld.appMount)))
		Expect(err).NotTo(HaveOccurred())

		By("writing a file in the application")
		ld.appWrite("edit.txt", "from the application")
		Eventually(func(g Gomega) {
			content, err := ld.repo().Show("edit.txt")
			g.Expect(err).NotTo(HaveOccurred(), "The file is not in the repository yet")
			g.Expect(content).To(Equal("from the application"))
		}, dodBound).Should(Succeed())

		// The kubelet has the kernel kill the whole container. Where it does not, only Git is killed, and the agent says so.
		after := ld.syncPod(Default)
		Expect(after.uid).To(Equal(before.uid), "the sync pod was replaced")
		Expect(after.restarts).To(BeZero(), "the sync container was started again")
		Expect(ld.agentLog(Default)).NotTo(MatchRegexp("by the kernel|the kernel killed"))
	})
}
