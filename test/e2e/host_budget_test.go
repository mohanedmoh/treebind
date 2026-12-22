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

	"github.com/mohanedmoh/treebind/test/utils"
)

const (
	hbNamespace = "treebind-budget-e2e"
	// hbBudget is so small that two Treebinds which pull every 5 seconds get a floor of 60 seconds each.
	hbBudget        = "2"
	hbDefaultBudget = "600"
	hbFloor         = "60s"
	hbWindow        = 3 * time.Minute
)

var hbNames = []string{"hb-a", "hb-b"}

func hbManifest(name string) string {
	return `apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: ` + name + `-data
  namespace: ` + hbNamespace + `
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 100Mi
---
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata:
  name: ` + name + `
  namespace: ` + hbNamespace + `
spec:
  repository:
    url: ` + remoteURL + `
    branch: main
    auth:
      sshKeySecretRef: {name: dev-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: dev-known-hosts, key: known_hosts}
  target:
    claimName: ` + name + `-data
  sync:
    direction: pull
    interval: 5s
`
}

func hbSetBudget(polls string) {
	By("giving the operator a budget of " + polls + " polls a minute for a Git host")
	_, err := utils.Run(exec.Command("kubectl", "-n", namespace, "set", "env",
		"deployment/treebind-controller-manager", "GIT_HOST_POLLS_PER_MINUTE="+polls))
	Expect(err).NotTo(HaveOccurred())
	_, err = utils.Run(exec.Command("kubectl", "-n", namespace, "rollout", "status",
		"deployment/treebind-controller-manager", "--timeout=180s"))
	Expect(err).NotTo(HaveOccurred())
	Eventually(func(g Gomega) {
		g.Expect(readyControllerPods(g)).To(HaveLen(controllerReplicas))
	}).Should(Succeed())
}

func hbGet(g Gomega, args ...string) string {
	output, err := utils.Run(exec.Command("kubectl", append([]string{"-n", hbNamespace}, args...)...))
	g.Expect(err).NotTo(HaveOccurred())
	return strings.TrimSpace(output)
}

// hbDelayed is the status and the message of PullsDelayed of the Treebind: what the agent reports that it holds, from the
// file of the floor in its pod, which the image of the agent has no command to read.
func hbDelayed(g Gomega, name string) string {
	return hbGet(g, "get", "treebind", name, "-o",
		`jsonpath={.status.conditions[?(@.type=="PullsDelayed")].status}|{.status.conditions[?(@.type=="PullsDelayed")].message}`)
}

// hbConnections counts the SSH logins that the remote took from the address of each sync pod since the time.
func hbConnections(since time.Time) map[string]int {
	output, err := utils.Run(exec.Command("kubectl", "logs", "-n", remoteNamespace, "deployment/"+remoteDeployment,
		"--since-time="+since.UTC().Format(time.RFC3339)))
	Expect(err).NotTo(HaveOccurred(), "Failed to read the log of the remote")
	counts := map[string]int{}
	for _, name := range hbNames {
		ip := hbGet(Default, "get", "pod", name+"-sync-0", "-o", "jsonpath={.status.podIP}")
		for _, line := range utils.GetNonEmptyLines(output) {
			if strings.Contains(line, "Accepted publickey") && strings.Contains(line, " from "+ip+" ") {
				counts[name]++
			}
		}
	}
	return counts
}

func hostBudget() {
	BeforeAll(func() {
		installAgentImage()
		startRemoteFor(hbNamespace)
		By("seeding the repository of the remote")
		target := syncTarget{repository: remoteRepository, branch: "main", clone: "/tmp/seed"}
		Expect(target.repo().Seed("hello.txt", "hello")).To(Succeed())
		for _, name := range hbNames {
			applyManifest(hbManifest(name))
		}
		for _, name := range hbNames {
			_, err := utils.Run(exec.Command("kubectl", "wait", "-n", hbNamespace, "--for=condition=Ready",
				"treebind/"+name, "--timeout=5m"))
			Expect(err).NotTo(HaveOccurred(), "The Treebind %s did not become ready", name)
		}
	})

	AfterAll(func() {
		hbSetBudget(hbDefaultBudget)
		for _, ns := range []string{hbNamespace, remoteNamespace} {
			_, _ = utils.Run(exec.Command("kubectl", "delete", "namespace", ns, "--ignore-not-found", "--timeout=3m"))
		}
	})

	It("should hold the sync pods of a Git host to the budget with no restart", func() {
		pods := func() string {
			return hbGet(Default, "get", "pods", "-o",
				`jsonpath={range .items[*]}{.metadata.name} {.metadata.uid} {.status.containerStatuses[0].restartCount}{"\n"}{end}`)
		}
		before := pods()

		By("counting the logins of the remote before there is a budget that slows them")
		start := time.Now()
		time.Sleep(time.Minute)
		free := hbConnections(start)
		_, _ = fmt.Fprintf(GinkgoWriter, "logins in a minute with the default budget: %v\n", free)
		for _, name := range hbNames {
			Expect(free[name]).To(BeNumerically(">=", 7), "%s polls every 5s", name)
		}

		hbSetBudget(hbBudget)

		By("waiting for the floor of each Treebind in its ConfigMap")
		for _, name := range hbNames {
			Eventually(func(g Gomega) {
				g.Expect(hbGet(g, "get", "configmap", name+"-sync-keys", "-o", "jsonpath={.data.pull-floor}")).To(Equal(hbFloor))
			}, 3*time.Minute).Should(Succeed())
		}
		written := time.Now()

		By("waiting for each agent to report the floor that it holds")
		for _, name := range hbNames {
			Eventually(func(g Gomega) {
				g.Expect(hbDelayed(g, name)).To(And(HavePrefix("True|"), ContainSubstring("every 1m0s and not every 5s")))
			}, 3*time.Minute).Should(Succeed())
		}
		_, _ = fmt.Fprintf(GinkgoWriter, "the agents held the floor %s after it was in the ConfigMaps\n", time.Since(written).Round(time.Second))

		By("counting the logins of the remote while the floor holds")
		time.Sleep(70 * time.Second) // the wait that was under way when the floor came
		start = time.Now()
		time.Sleep(hbWindow)
		held := hbConnections(start)
		_, _ = fmt.Fprintf(GinkgoWriter, "logins in %s with a floor of %s: %v\n", hbWindow, hbFloor, held)
		for _, name := range hbNames {
			Expect(held[name]).To(And(BeNumerically(">=", 2), BeNumerically("<=", 4)), "%s polls about every 60s", name)
		}
		output, err := utils.Run(exec.Command("kubectl", "logs", "-n", remoteNamespace, "deployment/"+remoteDeployment,
			"--since=4m", "--timestamps"))
		Expect(err).NotTo(HaveOccurred())
		for _, line := range utils.GetNonEmptyLines(output) {
			if strings.Contains(line, "Accepted publickey") {
				_, _ = fmt.Fprintln(GinkgoWriter, line)
			}
		}
		Expect(pods()).To(Equal(before), "no sync pod was replaced or restarted")

		By("taking the budget back")
		hbSetBudget(hbDefaultBudget)
		for _, name := range hbNames {
			Eventually(func(g Gomega) {
				g.Expect(hbDelayed(g, name)).To(HavePrefix("False|"))
			}, 3*time.Minute).Should(Succeed())
		}
		// The agent says that it holds no floor as soon as it has read the file, and its loop acts on it at its next wake.
		time.Sleep(70 * time.Second)
		start = time.Now()
		time.Sleep(time.Minute)
		again := hbConnections(start)
		_, _ = fmt.Fprintf(GinkgoWriter, "logins in a minute once the budget is back to %s: %v\n", hbDefaultBudget, again)
		for _, name := range hbNames {
			Expect(again[name]).To(BeNumerically(">=", 7), "%s polls every 5s again", name)
		}
		Expect(pods()).To(Equal(before), "no sync pod was replaced or restarted")
	})
}
