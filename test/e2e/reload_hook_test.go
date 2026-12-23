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
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/treebind/treebind/test/utils"
)

// The call of the application after a pull (spec.hooks.postPull, docs/reload-hook.md), with the real operator, agent, DNS and Service. The
// pod of the application mounts the claim and serves HTTP: at each call it writes down what it was asked and what it reads in the
// directory at that time, as an application that reads its files again does, and answers with the status that a file of it says.
const (
	hkNamespace  = "treebind-hook-e2e"
	hkName       = "hk"
	hkClaim      = hkName + "-data"
	hkSubPath    = "files"
	hkAppMount   = "/data"
	hkAppPod     = hkName + "-app"
	hkService    = hkName + "-app"
	hkSecretName = hkName + "-reload"
	hkSecretKey  = "token"
	hkFile       = "app.conf"
	hkPath       = "/cgi-bin/reload"
	hkInterval   = "5s"
	// hkWords is what the application says when it cannot reload, which belongs in the log of the agent and not in the status.
	hkWords = "line 7 is wrong"
	// hkCallBound is how long a call that failed can be away, with the few failures that a spec causes: 10, 20 and 40 seconds.
	hkCallBound = dodRestartBound
)

var hk = syncTarget{
	namespace: hkNamespace, name: hkName, appPod: hkAppPod, appMount: hkAppMount,
	repository: remoteRepository, branch: dodBranch, clone: "/tmp/seed",
}

// hkServiceManifest is the Service of the application, which one of the specs takes away and makes again.
const hkServiceManifest = `apiVersion: v1
kind: Service
metadata:
  name: ` + hkService + `
  namespace: ` + hkNamespace + `
spec:
  selector: {app: ` + hkAppPod + `}
  ports:
  - {port: 80, targetPort: 8080}
`

// hkManifest is the claim, the Treebind, the application and its Service. The application is the web server of busybox, which runs the
// script for a call and gives it the headers in its environment. The Secret is made by the specs, with a value that they make.
const hkManifest = hkServiceManifest + `---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: ` + hkClaim + `
  namespace: ` + hkNamespace + `
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 100Mi
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: ` + hkAppPod + `
  namespace: ` + hkNamespace + `
data:
  reload: |
    #!/bin/sh
    status="$(cat /tmp/status 2>/dev/null || echo '200 OK')"
    [ "$HTTP_AUTHORIZATION" = "Bearer $(cat /secret/` + hkSecretKey + `)" ] || status='401 Unauthorized'
    {
      printf '%s|%s %s|%s|%s|%s|' "$status" "$REQUEST_METHOD" "$REQUEST_URI" "$HTTP_TREEBIND_COMMIT" "$HTTP_TREEBIND_NAME" \
        "$(cat ` + hkAppMount + `/` + hkFile + `)"
      head -c "${CONTENT_LENGTH:-0}"
      echo
    } >> /tmp/calls
    printf 'Status: %s\r\nContent-Type: text/plain\r\n\r\n` + hkWords + `\n' "$status"
---
apiVersion: v1
kind: Pod
metadata:
  name: ` + hkAppPod + `
  namespace: ` + hkNamespace + `
  labels: {app: ` + hkAppPod + `}
spec:
  containers:
  - name: app
    image: ` + dodAppImage + `
    command: ["httpd", "-f", "-p", "8080", "-h", "/www"]
    ports:
    - {containerPort: 8080}
    volumeMounts:
    - {name: data, mountPath: ` + hkAppMount + `, subPath: ` + hkSubPath + `}
    - {name: script, mountPath: /www/cgi-bin}
    - {name: secret, mountPath: /secret}
  volumes:
  - name: data
    persistentVolumeClaim:
      claimName: ` + hkClaim + `
  - name: script
    configMap: {name: ` + hkAppPod + `, defaultMode: 0755}
  - name: secret
    secret: {secretName: ` + hkSecretName + `}
---
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata:
  name: ` + hkName + `
  namespace: ` + hkNamespace + `
spec:
  repository:
    url: ` + remoteURL + `
    branch: ` + dodBranch + `
    auth:
      sshKeySecretRef: {name: dev-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: dev-known-hosts, key: known_hosts}
  target:
    claimName: ` + hkClaim + `
    subPath: ` + hkSubPath + `
  sync:
    direction: pull
    interval: ` + hkInterval + `
  hooks:
    postPull:
      service: {name: ` + hkService + `, port: 80}
      path: ` + hkPath + `
      auth:
        bearerTokenSecretRef: {name: ` + hkSecretName + `, key: ` + hkSecretKey + `}
      paths: ["*.conf"]
      payload: ChangedPaths
      timeout: 5s
`

// hkCall is what the application wrote down of one call.
type hkCall struct {
	// status is what it answered, and content what it read in its file at that time.
	status, asked, commit, name, content string
	payload                              struct {
		Treebind     string
		Commit       string
		ChangedPaths []string
	}
}

// hkCalls are the calls that the application got, in their order.
func hkCalls(g Gomega) []hkCall {
	output, err := utils.Run(exec.Command("kubectl", "-n", hkNamespace, "exec", hkAppPod, "--", "sh", "-c", "cat /tmp/calls 2>/dev/null || true"))
	g.Expect(err).NotTo(HaveOccurred(), "Failed to read the calls in the pod of the application")
	lines := utils.GetNonEmptyLines(output)
	calls := make([]hkCall, 0, len(lines))
	for _, line := range lines {
		fields := strings.SplitN(line, "|", 6)
		g.Expect(fields).To(HaveLen(6), "the application wrote %q", line)
		call := hkCall{status: fields[0], asked: fields[1], commit: fields[2], name: fields[3], content: fields[4]}
		g.Expect(json.Unmarshal([]byte(fields[5]), &call.payload)).To(Succeed(), "the payload is %q", fields[5])
		calls = append(calls, call)
	}
	return calls
}

// hkAnswers makes the application answer with the status from now on.
func hkAnswers(status string) {
	_, err := utils.Run(exec.Command("kubectl", "-n", hkNamespace, "exec", hkAppPod, "--", "sh", "-c", `echo "$0" > /tmp/status`, status))
	Expect(err).NotTo(HaveOccurred(), "Failed to change what the application answers")
}

// hkConditions are the conditions of the Treebind, by their type.
func hkConditions(g Gomega) map[string]metav1.Condition {
	output, err := utils.Run(exec.Command("kubectl", "get", "treebind", hkName, "-n", hkNamespace, "-o", "jsonpath={.status.conditions}"))
	g.Expect(err).NotTo(HaveOccurred(), "Failed to read the Treebind")
	var list []metav1.Condition
	g.Expect(json.Unmarshal([]byte(output), &list)).To(Succeed(), "the conditions are %q", output)
	conditions := map[string]metav1.Condition{}
	for _, condition := range list {
		conditions[condition.Type] = condition
	}
	return conditions
}

// hkSays waits until the condition HookFailed has the status and the reason, with a sync that is not touched by it.
func hkSays(status metav1.ConditionStatus, reason string) metav1.Condition {
	GinkgoHelper()
	var failed metav1.Condition
	Eventually(func(g Gomega) {
		conditions := hkConditions(g)
		failed = conditions["HookFailed"]
		g.Expect(failed.Status).To(Equal(status), "HookFailed is %+v", failed)
		g.Expect(failed.Reason).To(Equal(reason), "HookFailed is %+v", failed)
		g.Expect(conditions["Synced"].Status).To(Equal(metav1.ConditionTrue), "Synced is %+v", conditions["Synced"])
		g.Expect(conditions["Ready"].Status).To(Equal(metav1.ConditionTrue), "Ready is %+v", conditions["Ready"])
	}, dodReportBound+dodBound).Should(Succeed())
	return failed
}

func hkAgentLog() string {
	GinkgoHelper()
	output, err := utils.Run(exec.Command("kubectl", "logs", hk.syncPodName(), "-n", hkNamespace, "-c", "agent"))
	Expect(err).NotTo(HaveOccurred(), "Failed to read the log of the agent")
	return output
}

func reloadHook() {
	// token is the credential of the application, made for this run and never written down.
	var token string

	BeforeAll(func() {
		raw := make([]byte, 32)
		_, err := rand.Read(raw)
		Expect(err).NotTo(HaveOccurred())
		token = hex.EncodeToString(raw)

		installAgentImage()
		startRemoteFor(hkNamespace)

		By("seeding the repository of the remote")
		Expect(hk.repo().Seed(hkFile, "first")).To(Succeed(), "Failed to seed the repository")

		By("making the Secret, and applying the Treebind, the application and its Service")
		_, err = utils.Run(exec.Command("kubectl", "create", "secret", "generic", hkSecretName, "-n", hkNamespace,
			"--from-literal="+hkSecretKey+"="+token))
		Expect(err).NotTo(HaveOccurred(), "Failed to make the Secret of the hook")
		applyManifest(hkManifest)
		_, err = utils.Run(exec.Command("kubectl", "wait", "--for=condition=Ready", "pod/"+hkAppPod, "-n", hkNamespace, "--timeout=3m"))
		Expect(err).NotTo(HaveOccurred(), "The pod of the application did not become ready")
	})

	AfterAll(func() {
		By("removing the namespace of the Treebind and the remote")
		for _, ns := range []string{hkNamespace, remoteNamespace} {
			_, _ = utils.Run(exec.Command("kubectl", "delete", "namespace", ns, "--ignore-not-found", "--timeout=3m"))
		}
	})

	AfterEach(func() {
		if !CurrentSpecReport().Failed() {
			return
		}
		for _, args := range [][]string{
			{"get", "po,svc,endpointslices", "-n", hkNamespace, "-o", "wide"},
			{"describe", "treebind", hkName, "-n", hkNamespace},
			{"get", "events", "-n", hkNamespace, "--sort-by=.lastTimestamp"},
			{"logs", hk.syncPodName(), "-n", hkNamespace, "-c", "agent", "--tail=100"},
			{"exec", hk.syncPodName(), "-n", hkNamespace, "-c", "agent", "--", "cat", "/etc/resolv.conf"},
			{"exec", hkAppPod, "-n", hkNamespace, "--", "cat", "/tmp/calls"},
		} {
			output, err := utils.Run(exec.Command("kubectl", args...))
			_, _ = fmt.Fprintf(GinkgoWriter, "kubectl %s:\n%s\n(%v)\n", strings.Join(args, " "), output, err)
		}
	})

	It("should call the application after a pull that changed its files, which reads the new ones then", func() {
		By("seeing the last call for the files of the first checkout answered well")
		first := hk.remoteTip(Default)
		Eventually(func(g Gomega) {
			calls := hkCalls(g)
			g.Expect(calls).NotTo(BeEmpty())
			last := calls[len(calls)-1]
			g.Expect(last.status).To(Equal("200 OK"))
			g.Expect(last.commit).To(Equal(first))
			g.Expect(last.content).To(Equal("first"))
		}, hkCallBound).Should(Succeed())

		By("pushing another version, and seeing one call, made when the file was there")
		before := len(hkCalls(Default))
		hk.pushFromGit(hkFile, "second")
		second := hk.remoteTip(Default)
		Eventually(func(g Gomega) { g.Expect(len(hkCalls(g))).To(BeNumerically(">", before)) }, dodBound).Should(Succeed())
		call := hkCalls(Default)[before]
		Expect(call.status).To(Equal("200 OK"), "the application did not get the token of the Secret")
		Expect(call.asked).To(Equal("POST " + hkPath))
		Expect(call.commit).To(Equal(second))
		Expect(call.name).To(Equal(hkNamespace + "/" + hkName))
		Expect(call.content).To(Equal("second"), "the application was called before the pull was done")
		Expect(call.payload.Treebind).To(Equal(hkNamespace + "/" + hkName))
		Expect(call.payload.Commit).To(Equal(second))
		Expect(call.payload.ChangedPaths).To(Equal([]string{hkFile}))

		By("pushing a file that is not one of the hook's, which is no call")
		hk.pushFromGit("notes.txt", "for people")
		Eventually(func(g Gomega) { g.Expect(hk.appFile(g, "notes.txt")).To(Equal("for people")) }, dodBound).Should(Succeed())
		// The condition said HookSucceeded before the push too, so the log says when the agent has decided.
		Eventually(func(g Gomega) {
			g.Expect(hkAgentLog()).To(ContainSubstring("the application was not called after a pull"))
		}, dodBound).Should(Succeed())
		hkSays(metav1.ConditionFalse, "HookSucceeded")
		Expect(hkCalls(Default)).To(HaveLen(before+1), "the application was called for a file that is not one of the hook's")
	})

	It("should say in HookFailed that the application refused, and call again until it does not, also from a new sync pod", func() {
		By("pushing a version that the application cannot read")
		hkAnswers("500 Internal Server Error")
		hk.pushFromGit(hkFile, "third")
		failed := hkSays(metav1.ConditionTrue, "HookRefused")
		Expect(failed.Message).NotTo(ContainSubstring(hkWords), "the status has the words of the application")
		log := hkAgentLog()
		Expect(log).To(ContainSubstring(hkWords), "the log of the agent does not say what the application answered")
		Expect(log).NotTo(ContainSubstring(token), "the log of the agent has the credential")

		By("replacing the sync pod while the application has not been told")
		_, err := utils.Run(exec.Command("kubectl", "delete", "pod", hk.syncPodName(), "-n", hkNamespace))
		Expect(err).NotTo(HaveOccurred(), "Failed to delete the sync pod")
		refused := len(hkCalls(Default))

		By("letting the application read its files again, with no other push")
		hkAnswers("200 OK")
		Eventually(func(g Gomega) {
			calls := hkCalls(g)
			g.Expect(len(calls)).To(BeNumerically(">", refused))
			last := calls[len(calls)-1]
			g.Expect(last.status).To(Equal("200 OK"))
			g.Expect(last.content).To(Equal("third"))
			g.Expect(last.commit).To(Equal(hk.remoteTip(g)))
		}, hkCallBound).Should(Succeed())
		hkSays(metav1.ConditionFalse, "HookSucceeded")
	})

	It("should say that a Service that is not there cannot be reached, and call it when it is", func() {
		By("deleting the Service, and pushing")
		_, err := utils.Run(exec.Command("kubectl", "delete", "service", hkService, "-n", hkNamespace))
		Expect(err).NotTo(HaveOccurred(), "Failed to delete the Service")
		before := len(hkCalls(Default))
		hk.pushFromGit(hkFile, "fourth")
		hkSays(metav1.ConditionTrue, "HookUnreachable")
		Expect(hkAgentLog()).To(ContainSubstring(hkService+"."+hkNamespace+".svc does not resolve"),
			"the log of the agent does not say that the DNS of the cluster has no such Service")

		By("making the Service again")
		applyManifest(hkServiceManifest)
		Eventually(func(g Gomega) {
			calls := hkCalls(g)
			g.Expect(len(calls)).To(BeNumerically(">", before))
			g.Expect(calls[len(calls)-1].content).To(Equal("fourth"))
		}, hkCallBound).Should(Succeed())
		hkSays(metav1.ConditionFalse, "HookSucceeded")
	})
}
