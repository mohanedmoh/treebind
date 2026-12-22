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
	"encoding/base64"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/mohanedmoh/treebind/test/utils"
)

// The placement mode sidecar: the agent runs in the pods of the application, which the webhook of the operator puts it into. These
// specs run the real thing in the cluster: the operator makes the certificate of its webhook itself, in memory, and puts its
// authority into the configuration; the API server calls the webhook of a pod that carries the label; two pods share the claim
// and one of them writes it. They apply the component config/components/sidecar-webhook over what make deploy applied, as a user
// adds the component to an overlay.
const (
	sidecarOverlay = "test/e2e/testdata/sidecar-webhook"

	// The names that the component gives, with the prefix of config/default.
	webhookConfiguration = "treebind-sidecar"
	webhookRole          = "clusterrole/treebind-webhook-role"
	webhookRoleBinding   = "clusterrolebinding/treebind-webhook-rolebinding"
	webhookPolicy        = "networkpolicy/treebind-allow-webhook-traffic"
	operatorAccount      = "system:serviceaccount:" + namespace + ":treebind-controller-manager"

	scNamespace = "treebind-sc-e2e"
	scName      = "sc"
	scClaim     = scName + "-data"
	scSubPath   = "files"
	scAppMount  = "/data"
	scSeedFile  = "hello.txt"
	scBranch    = "main"
	// sidecarLabelKey is the label that a pod carries to ask for the agent, with the name of the Treebind as its value.
	sidecarLabelKey = "treebind.example.org/treebind"
	// sidecarContainer is the name of the agent in the pod of the application.
	sidecarContainer = "treebind-agent"
)

var (
	scPodA = scName + "-app-a"
	scPodB = scName + "-app-b"
	scPodC = scName + "-app-c"
	// noKeyCurlPod carries no label and no Kubernetes credential; it only reaches the webhook's Service off its keyed path.
	noKeyCurlPod = scName + "-no-key-curl"
)

// sc is what the specs below sync, which they write to from the pod that they name.
var sc = syncTarget{
	namespace: scNamespace, name: scName, appPod: scPodA, appMount: scAppMount,
	repository: remoteRepository, branch: scBranch, clone: "/tmp/seed",
}

// scManifest is the claim and the Treebind. A pod of the application is made by scPod, and has the label of the Treebind.
const scManifest = `apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: ` + scClaim + `
  namespace: ` + scNamespace + `
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 100Mi
---
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata:
  name: ` + scName + `
  namespace: ` + scNamespace + `
spec:
  repository:
    url: ` + remoteURL + `
    branch: ` + scBranch + `
    auth:
      sshKeySecretRef: {name: dev-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: dev-known-hosts, key: known_hosts}
  target:
    claimName: ` + scClaim + `
    subPath: ` + scSubPath + `
  sync:
    direction: bidirectional
    interval: ` + dodInterval + `
    settleTime: ` + dodSettleTime + `
  placement:
    mode: sidecar
`

// scPod is a pod of the application, which asks for the agent with the label and mounts the claim as an application does.
func scPod(name string) string {
	return `apiVersion: v1
kind: Pod
metadata:
  name: ` + name + `
  namespace: ` + scNamespace + `
  labels:
    ` + sidecarLabelKey + `: ` + scName + `
  # Without it kubectl prints which container it chose to stderr, and that is in what the specs read from the pod.
  annotations:
    kubectl.kubernetes.io/default-container: app
spec:
  containers:
  - name: app
    image: ` + dodAppImage + `
    # sleep as the first process ignores SIGTERM, and the pod would wait out its grace period before it is gone. The
    # application ends at once, and the agent, which a native sidecar stops after it, has what is left of the period.
    command: ["sh", "-c", "trap 'exit 0' TERM; sleep 3600 & wait"]
    volumeMounts:
    - {name: data, mountPath: ` + scAppMount + `, subPath: ` + scSubPath + `}
  volumes:
  - name: data
    persistentVolumeClaim:
      claimName: ` + scClaim + `
`
}

// scPodReady waits for the pod of the application to be ready.
func scPodReady(pod string) {
	GinkgoHelper()
	_, err := utils.Run(exec.Command("kubectl", "wait", "--for=condition=Ready", "pod/"+pod, "-n", scNamespace, "--timeout=3m"))
	Expect(err).NotTo(HaveOccurred(), "The pod %s did not become ready", pod)
}

// scInitContainers are the names of the init containers of the pod, which the agent is one of when the webhook put it there.
func scInitContainers(pod string) []string {
	GinkgoHelper()
	output, err := utils.Run(exec.Command("kubectl", "get", "pod", pod, "-n", scNamespace,
		"-o", "jsonpath={.spec.initContainers[*].name}"))
	Expect(err).NotTo(HaveOccurred(), "Failed to read the pod %s", pod)
	return strings.Fields(output)
}

// scReady is the status and the reason of the Ready condition of the Treebind.
func scReady(g Gomega) (status, reason string) {
	output, err := utils.Run(exec.Command("kubectl", "get", "treebind", scName, "-n", scNamespace, "-o",
		`jsonpath={.status.conditions[?(@.type=="Ready")].status}|{.status.conditions[?(@.type=="Ready")].reason}`))
	g.Expect(err).NotTo(HaveOccurred(), "Failed to read the Treebind")
	status, reason, _ = strings.Cut(strings.TrimSpace(output), "|")
	return status, reason
}

// deleteScPod deletes the pod of the application and waits until it is gone.
func deleteScPod(pod string) {
	GinkgoHelper()
	_, err := utils.Run(exec.Command("kubectl", "delete", "pod", pod, "-n", scNamespace, "--wait=true", "--timeout=2m"))
	Expect(err).NotTo(HaveOccurred(), "Failed to delete the pod %s", pod)
}

// authoritiesInTheConfiguration counts the certificates of the authorities that the operator put into the caBundle of the webhook.
func authoritiesInTheConfiguration(g Gomega) int {
	output, err := utils.Run(exec.Command("kubectl", "get", "mutatingwebhookconfiguration", webhookConfiguration,
		"-o", "jsonpath={.webhooks[0].clientConfig.caBundle}"))
	g.Expect(err).NotTo(HaveOccurred(), "Failed to read the configuration of the webhook")
	bundle, err := base64.StdEncoding.DecodeString(strings.TrimSpace(output))
	g.Expect(err).NotTo(HaveOccurred(), "the caBundle is not base64: %q", output)
	return strings.Count(string(bundle), "BEGIN CERTIFICATE")
}

// canI asks the API server whether the account of the operator may do it: "yes" when kubectl exits with 0, and "no" when it
// exits with 1, which is how it says no. Anything else is a failure to ask.
func canI(args ...string) string {
	GinkgoHelper()
	_, err := utils.Run(exec.Command("kubectl", append([]string{"auth", "can-i", "-q", "--as", operatorAccount}, args...)...))
	if err == nil {
		return "yes"
	}
	var exit *exec.ExitError
	Expect(errors.As(err, &exit) && exit.ExitCode() == 1).To(BeTrue(), "kubectl auth can-i %v failed: %v", args, err)
	return "no"
}

func sidecarWebhook() {
	BeforeAll(func() {
		By("adding the component of the webhook to the operator, which makes it roll")
		_, err := utils.Run(exec.Command("kubectl", "apply", "-k", sidecarOverlay))
		Expect(err).NotTo(HaveOccurred(), "Failed to add the component of the webhook")
		_, err = utils.Run(exec.Command("kubectl", "-n", namespace, "rollout", "status",
			"deployment/treebind-controller-manager", "--timeout=180s"))
		Expect(err).NotTo(HaveOccurred(), "The operator did not roll out with the webhook")

		// The component put the image of config/manager back, so the agent image comes after it.
		installAgentImage()
		startRemoteFor(scNamespace)

		By("seeding the repository of the remote")
		Expect(sc.repo().Seed(scSeedFile, "hello")).To(Succeed(), "Failed to seed the repository")
	})

	AfterAll(func() {
		By("removing the namespace of the Treebind, the remote and what the component made for the whole cluster")
		for _, ns := range []string{scNamespace, remoteNamespace} {
			_, _ = utils.Run(exec.Command("kubectl", "delete", "namespace", ns, "--ignore-not-found", "--timeout=3m"))
		}

		// The specs after these in a run that has no label filter start operator pods, which cannot become ready with the
		// component's settings once its configuration is gone, and they find the agent image on the operator as these found it.
		By("taking the component off the operator again")
		_, err := utils.Run(exec.Command("kubectl", "apply", "-k", "config/default"))
		Expect(err).NotTo(HaveOccurred(), "Failed to take the component off the operator")
		useAgentImage(agentImage)
		_, _ = utils.Run(exec.Command("kubectl", "delete", "mutatingwebhookconfiguration/"+webhookConfiguration,
			webhookRole, webhookRoleBinding, "--ignore-not-found"))
		// A policy that selects the pods of the operator cuts off every port that it does not name, in a cluster that enforces
		// them. Applying config/default does not remove it, so it would cut off the receiver of the specs that come next.
		_, _ = utils.Run(exec.Command("kubectl", "delete", webhookPolicy, "-n", namespace, "--ignore-not-found"))
	})

	AfterEach(func() {
		if !CurrentSpecReport().Failed() {
			return
		}
		for _, args := range [][]string{
			{"get", "mutatingwebhookconfiguration", webhookConfiguration, "-o", "yaml"},
			{"get", "po", "-n", scNamespace},
			{"describe", "treebind", scName, "-n", scNamespace},
			{"get", "events", "-n", scNamespace, "--sort-by=.lastTimestamp"},
			{"logs", "-n", namespace, "-l", controllerPodSelector, "--prefix", "--tail=200"},
		} {
			output, err := utils.Run(exec.Command("kubectl", args...))
			_, _ = fmt.Fprintf(GinkgoWriter, "kubectl %s:\n%s\n(%v)\n", strings.Join(args, " "), output, err)
		}
		for _, pod := range []string{scPodA, scPodB, scPodC} {
			output, err := utils.Run(exec.Command("kubectl", "logs", pod, "-n", scNamespace, "-c", sidecarContainer, "--tail=100"))
			_, _ = fmt.Fprintf(GinkgoWriter, "the agent in %s:\n%s\n(%v)\n", pod, output, err)
		}
		output, err := utils.Run(exec.Command("kubectl", "logs", noKeyCurlPod, "-n", scNamespace))
		_, _ = fmt.Fprintf(GinkgoWriter, "%s:\n%s\n(%v)\n", noKeyCurlPod, output, err)
	})

	It("should have every replica of the operator trusted, and give the operator the one configuration and no Secret", func() {
		By("waiting for the authority of each replica to be in the configuration")
		Eventually(func(g Gomega) {
			g.Expect(authoritiesInTheConfiguration(g)).To(BeNumerically(">=", controllerReplicas))
		}, dodRestartBound).Should(Succeed())

		By("asking the API server what the operator may do")
		Expect(canI("update", "mutatingwebhookconfigurations.admissionregistration.k8s.io/"+webhookConfiguration)).To(Equal("yes"))
		Expect(canI("update", "mutatingwebhookconfigurations.admissionregistration.k8s.io/another")).To(Equal("no"))
		Expect(canI("delete", "mutatingwebhookconfigurations.admissionregistration.k8s.io/"+webhookConfiguration)).To(Equal("no"))
		Expect(canI("get", "secrets", "--all-namespaces")).To(Equal("no"))
	})

	It("should put the agent into the pods that ask for it, which sync the one claim together", func() {
		By("applying the claim, the Treebind and two pods of the application")
		applyManifest(scManifest)
		// The webhook reads the Treebind of the pod from the cache of the operator, and a pod that is admitted before the cache has
		// it is let through without the agent.
		Eventually(func(g Gomega) {
			status, _ := scReady(g)
			g.Expect(status).NotTo(BeEmpty(), "the operator has not written the status of the Treebind yet")
		}, dodRestartBound).Should(Succeed())
		applyManifest(scPod(scPodA))
		applyManifest(scPod(scPodB))
		scPodReady(scPodA)
		scPodReady(scPodB)

		By("finding the agent in both pods, as a container that restarts on its own")
		for _, pod := range []string{scPodA, scPodB} {
			Expect(scInitContainers(pod)).To(ContainElement(sidecarContainer), "the webhook did not put the agent into %s", pod)
		}

		By("waiting for the Treebind to be ready, and for the files of the repository to be in the pods")
		Eventually(func(g Gomega) {
			status, reason := scReady(g)
			g.Expect(status).To(Equal("True"), "Ready is %q, %q", status, reason)
		}, dodRestartBound).Should(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(sc.appFile(g, scSeedFile)).To(Equal("hello"))
		}, dodBound).Should(Succeed())

		By("committing what the application writes, whichever pod holds the lock of the writer")
		sc.appWrite("from-the-app.txt", "written by the application")
		Eventually(func(g Gomega) {
			g.Expect(sc.remoteFiles(g)).To(ContainElement("from-the-app.txt"))
		}, dodBound).Should(Succeed())

		By("pulling what is pushed from Git")
		sc.pushFromGit("from-git.txt", "pushed from Git")
		Eventually(func(g Gomega) {
			g.Expect(sc.appFile(g, "from-git.txt")).To(Equal("pushed from Git"))
		}, dodBound).Should(Succeed())
	})

	// One of the pods holds the lock of the writer, and the other waits for it. Each pod is deleted in turn, so one of the two
	// deletions is the one of the holder, whichever it was, and the pod that stays has to go on syncing, which it does only as
	// the holder: the commit of what is written in it shows that one pod has the lock.
	It("should go on syncing when each pod in turn is deleted and made again", func() {
		for _, step := range []struct{ gone, stays, file string }{
			{scPodA, scPodB, "after-a.txt"}, {scPodB, scPodA, "after-b.txt"},
		} {
			By("deleting " + step.gone + " and making it again, with the agent")
			deleteScPod(step.gone)
			applyManifest(scPod(step.gone))
			scPodReady(step.gone)
			Expect(scInitContainers(step.gone)).To(ContainElement(sidecarContainer))

			By("writing in " + step.stays + ", and seeing the commit")
			writer := sc
			writer.appPod = step.stays
			writer.appWrite(step.file, "written in "+step.stays)
			Eventually(func(g Gomega) {
				g.Expect(sc.remoteFiles(g)).To(ContainElement(step.file))
			}, dodRestartBound).Should(Succeed())
		}
		Eventually(func(g Gomega) {
			status, reason := scReady(g)
			g.Expect(status).To(Equal("True"), "Ready is %q, %q", status, reason)
		}, dodRestartBound).Should(Succeed())
	})

	// The application never waits for its sidecar (R-45): with the operator gone nothing answers the API server, and failurePolicy
	// Ignore lets the pod in as it was written.
	It("should start a pod without the agent when the webhook cannot be called, and say so", func() {
		By("stopping the operator")
		_, err := utils.Run(exec.Command("kubectl", "-n", namespace, "scale", "deployment/treebind-controller-manager", "--replicas=0"))
		Expect(err).NotTo(HaveOccurred())
		// A pod that is terminating may still answer, so the specs go on when none is left.
		Eventually(func(g Gomega) {
			output, err := utils.Run(exec.Command("kubectl", "get", "pods", "-l", controllerPodSelector, "-n", namespace, "-o", "name"))
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(utils.GetNonEmptyLines(output)).To(BeEmpty())
		}, dodRestartBound).Should(Succeed())

		By("making a pod that asks for the agent")
		applyManifest(scPod(scPodC))
		scPodReady(scPodC)
		Expect(scInitContainers(scPodC)).NotTo(ContainElement(sidecarContainer),
			"the pod has the agent although nothing could have called the webhook")

		By("starting the operator again, and reading what it says of the pod")
		_, err = utils.Run(exec.Command("kubectl", "-n", namespace, "scale", "deployment/treebind-controller-manager",
			fmt.Sprintf("--replicas=%d", controllerReplicas)))
		Expect(err).NotTo(HaveOccurred())
		Eventually(func(g Gomega) {
			g.Expect(readyControllerPods(g)).To(HaveLen(controllerReplicas))
		}, dodRestartBound).Should(Succeed())
		Eventually(func(g Gomega) {
			status, reason := scReady(g)
			g.Expect(status).To(Equal("False"))
			g.Expect(reason).To(Equal("PodsWithoutSidecar"))
		}, dodRestartBound).Should(Succeed())

		By("making the pod again, which the webhook answers now")
		deleteScPod(scPodC)
		applyManifest(scPod(scPodC))
		scPodReady(scPodC)
		Expect(scInitContainers(scPodC)).To(ContainElement(sidecarContainer))
		Eventually(func(g Gomega) {
			status, reason := scReady(g)
			g.Expect(status).To(Equal("True"), "Ready is %q, %q", status, reason)
		}, 2*time.Minute+dodRestartBound).Should(Succeed())
	})

	It("should answer 404 to a pod with no Kubernetes credential that reaches it off the keyed path", func() {
		By("reading the live path of the configuration")
		livePath, err := utils.Run(exec.Command("kubectl", "get", "mutatingwebhookconfiguration", webhookConfiguration,
			"-o", "jsonpath={.webhooks[0].clientConfig.service.path}"))
		Expect(err).NotTo(HaveOccurred(), "Failed to read the live path of the configuration")
		Expect(livePath).To(MatchRegexp(`^/mutate-pods/[0-9a-f]{64}$`), "the operator has not written a keyed path yet")

		By("making a pod with no Kubernetes credential that asks the webhook's Service for the bare path and a wrong key")
		script := fmt.Sprintf(`set -e
for p in /mutate-pods /mutate-pods/%s; do
  code=$(curl -sS -k --max-time 10 -o /dev/null -w "%%{http_code}" https://treebind-webhook-service.%s.svc.cluster.local$p)
  echo "$p -> $code"
  [ "$code" = "404" ] || exit 1
done`, strings.Repeat("0", 64), namespace)
		_, err = utils.Run(exec.Command("kubectl", "run", noKeyCurlPod, "--restart=Never", "-n", scNamespace,
			"--image=curlimages/curl:latest", "--overrides", fmt.Sprintf(`{
				"spec": {
					"automountServiceAccountToken": false,
					"containers": [{"name": "curl", "image": "curlimages/curl:latest", "command": ["/bin/sh", "-c", %q]}]
				}
			}`, script)))
		Expect(err).NotTo(HaveOccurred(), "Failed to make the curl pod")
		defer func() {
			_, _ = utils.Run(exec.Command("kubectl", "delete", "pod", noKeyCurlPod, "-n", scNamespace, "--ignore-not-found"))
		}()

		By("waiting for it to finish, and reading what it found")
		Eventually(func(g Gomega) {
			phase, err := utils.Run(exec.Command("kubectl", "get", "pod", noKeyCurlPod, "-n", scNamespace, "-o", "jsonpath={.status.phase}"))
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(phase).To(Equal("Succeeded"), "the pod did not get 404 from both the bare path and the wrong key")
		}, time.Minute).Should(Succeed())
	})
}
