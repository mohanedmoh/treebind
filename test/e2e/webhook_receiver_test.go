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
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/mohanedmoh/treebind/test/utils"
)

// The webhook of the Git host: the receiver of the operator takes a delivery, the agent of the Treebind checks its signature with
// the Secret that is mounted in its pod, and a signed push makes the pull come at once. These specs run the real thing in the cluster:
// the operator serves the receiver (the component config/components/webhook-receiver, which they apply over what make deploy applied,
// as a user adds it to an overlay), and a pod of the cluster posts the deliveries to its Service, as an ingress would. The Treebind
// polls every 24 hours, so that a file of Git is in the directory in the time of a spec only because a delivery asked for the pull.
const (
	receiverOverlay = "test/e2e/testdata/webhook-receiver"

	// receiverService is what the component makes, with the prefix of config/default.
	receiverService = "treebind-receiver-service"
	// receiverAddress is where the Service is reached from a pod, on port 80, as an ingress reaches it.
	receiverAddress = "http://" + receiverService + "." + namespace + ".svc.cluster.local"

	whNamespace  = "treebind-wh-e2e"
	whName       = "wh"
	whClaim      = whName + "-data"
	whSubPath    = "files"
	whAppMount   = "/data"
	whAppPod     = whName + "-app"
	whCurlPod    = whName + "-curl"
	whBranch     = "main"
	whSecretName = whName + "-webhook"
	whSecretKey  = "secret"
	whSeedFile   = "hello.txt"
	// whInterval is longer than the specs. The first pull of the Treebind is at a point of the interval that comes from its name, which is
	// 3 hours here, and the next an interval after the one before it. The sync pod is not ready until that first pull.
	whInterval = "24h"

	// whPushLogged is what the agent says in its log for each push that asked for a pull.
	whPushLogged = "a push of the Git host asked for a pull"
	// whPath is the path of the delivery for the Treebind, which the guide gives as /v1/webhooks/<namespace>/<name>.
	whPath = "/v1/webhooks/" + whNamespace + "/" + whName
)

// wh is what the specs below sync, which they write to from the pod of the application.
var wh = syncTarget{
	namespace: whNamespace, name: whName, appPod: whAppPod, appMount: whAppMount,
	repository: remoteRepository, branch: whBranch, clone: "/tmp/seed",
}

// whManifest is the claim, the Treebind that takes the webhook of GitHub, the pod of the application and the pod that posts the
// deliveries. The Secret of the webhook is made by the specs, with a value that they make.
const whManifest = `apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: ` + whClaim + `
  namespace: ` + whNamespace + `
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 100Mi
---
apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata:
  name: ` + whName + `
  namespace: ` + whNamespace + `
spec:
  repository:
    url: ` + remoteURL + `
    branch: ` + whBranch + `
    auth:
      sshKeySecretRef: {name: dev-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: dev-known-hosts, key: known_hosts}
    webhook:
      provider: GitHub
      secretRef: {name: ` + whSecretName + `, key: ` + whSecretKey + `}
  target:
    claimName: ` + whClaim + `
    subPath: ` + whSubPath + `
  sync:
    direction: pull
    interval: ` + whInterval + `
---
apiVersion: v1
kind: Pod
metadata:
  name: ` + whAppPod + `
  namespace: ` + whNamespace + `
spec:
  containers:
  - name: app
    image: ` + dodAppImage + `
    command: ["sleep", "3600"]
    volumeMounts:
    - {name: data, mountPath: ` + whAppMount + `, subPath: ` + whSubPath + `}
  volumes:
  - name: data
    persistentVolumeClaim:
      claimName: ` + whClaim + `
---
apiVersion: v1
kind: Pod
metadata:
  name: ` + whCurlPod + `
  namespace: ` + whNamespace + `
spec:
  containers:
  - name: curl
    image: curlimages/curl:latest
    command: ["sleep", "3600"]
`

// whSignature is the header that GitHub signs a body with: sha256= and the HMAC-SHA256 of the body.
func whSignature(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// whRequest is what a pod of the cluster posts to the receiver. An empty signature or event is a header that is not sent.
type whRequest struct {
	method, path, event, signature, body string
}

// whResponse is what the receiver answered.
type whResponse struct {
	status int
	header http.Header
}

// whTry sends the request from the pod that posts, with curl, and reads the status line and the headers of the answer. It waits as
// long as a Treebind that has had its share (429) is told to, up to a minute, as a Git host that sends a delivery again does. It
// returns the error of a call that did not get an answer, for a caller that tries again, such as one in an Eventually.
func whTry(request whRequest) (whResponse, error) {
	var response whResponse
	for range 6 {
		args := []string{"-n", whNamespace, "exec", whCurlPod, "-c", "curl", "--", "curl", "-sS", "--max-time", "30", "-o", "/dev/null", "-D", "-",
			"-X", request.method}
		if request.event != "" {
			args = append(args, "-H", "X-GitHub-Event: "+request.event)
		}
		if request.signature != "" {
			args = append(args, "-H", "X-Hub-Signature-256: "+request.signature)
		}
		if request.method == http.MethodPost {
			args = append(args, "--data-binary", request.body)
		}
		args = append(args, receiverAddress+request.path)

		output, err := utils.Run(exec.Command("kubectl", args...))
		if err != nil {
			return response, fmt.Errorf("failed to post to the receiver: %w", err)
		}
		parsed, err := http.ReadResponse(bufio.NewReader(strings.NewReader(output)), nil)
		if err != nil {
			return response, fmt.Errorf("the receiver did not answer with a status line and headers: %q: %w", output, err)
		}
		response = whResponse{status: parsed.StatusCode, header: parsed.Header}
		if response.status != http.StatusTooManyRequests {
			return response, nil
		}
		wait, err := strconv.Atoi(response.header.Get("Retry-After"))
		if err != nil {
			return response, fmt.Errorf("a 429 without a Retry-After in seconds: %v", response.header)
		}
		time.Sleep(time.Duration(min(wait, 15)) * time.Second)
	}
	return response, nil
}

// whSend is whTry for a spec that fails when the call does.
func whSend(request whRequest) whResponse {
	GinkgoHelper()
	response, err := whTry(request)
	Expect(err).NotTo(HaveOccurred())
	return response
}

// whPush is a delivery of a push, signed with the secret, to the path of the Treebind.
func whPush(secret, body string) whRequest {
	return whRequest{method: http.MethodPost, path: whPath, event: "push", signature: whSignature(secret, body), body: body}
}

// whPushesAsked is how many pushes the agent says in its log that asked for a pull.
func whPushesAsked(g Gomega) int {
	output, err := utils.Run(exec.Command("kubectl", "logs", wh.syncPodName(), "-n", whNamespace, "-c", whAgentContainer))
	g.Expect(err).NotTo(HaveOccurred(), "Failed to read the log of the agent")
	return strings.Count(output, whPushLogged)
}

// whFileIsNotThere says that the file is not in the directory of the application.
func whFileIsNotThere(g Gomega, name string) {
	_, err := utils.ReadInPod(context.Background(), whNamespace, whAppPod, whAppMount+"/"+name)
	g.Expect(err).To(HaveOccurred(), "the file %s is in the directory of the application", name)
}

// whAgentContainer is the name of the agent in the sync pod.
const whAgentContainer = "agent"

func webhookReceiver() {
	// secret is the secret that the Treebind's Secret holds and the Git host signs with, made for this run and never written down.
	var secret string

	BeforeAll(func() {
		raw := make([]byte, 32)
		_, err := rand.Read(raw)
		Expect(err).NotTo(HaveOccurred())
		secret = hex.EncodeToString(raw)

		By("adding the component of the receiver to the operator, which makes it roll")
		_, err = utils.Run(exec.Command("kubectl", "apply", "-k", receiverOverlay))
		Expect(err).NotTo(HaveOccurred(), "Failed to add the component of the receiver")
		_, err = utils.Run(exec.Command("kubectl", "-n", namespace, "rollout", "status",
			"deployment/treebind-controller-manager", "--timeout=180s"))
		Expect(err).NotTo(HaveOccurred(), "The operator did not roll out with the receiver")

		// The component put the image of config/manager back, so the agent image comes after it.
		installAgentImage()
		startRemoteFor(whNamespace)

		By("seeding the repository of the remote")
		Expect(wh.repo().Seed(whSeedFile, "hello")).To(Succeed(), "Failed to seed the repository")

		By("making the Secret of the webhook, and applying the Treebind, the application and the pod that posts")
		_, err = utils.Run(exec.Command("kubectl", "create", "secret", "generic", whSecretName, "-n", whNamespace,
			"--from-literal="+whSecretKey+"="+secret))
		Expect(err).NotTo(HaveOccurred(), "Failed to make the Secret of the webhook")
		applyManifest(whManifest)
		_, err = utils.Run(exec.Command("kubectl", "wait", "--for=condition=Ready", "pod/"+whCurlPod, "-n", whNamespace, "--timeout=3m"))
		Expect(err).NotTo(HaveOccurred(), "The pod that posts did not become ready")
	})

	AfterAll(func() {
		By("removing the namespace of the Treebind, the remote and what the component made")
		for _, ns := range []string{whNamespace, remoteNamespace} {
			_, _ = utils.Run(exec.Command("kubectl", "delete", "namespace", ns, "--ignore-not-found", "--timeout=3m"))
		}

		// The specs after these in a run that has no label filter find the operator as they left it, with the agent image.
		By("taking the component off the operator again")
		_, err := utils.Run(exec.Command("kubectl", "apply", "-k", "config/default"))
		Expect(err).NotTo(HaveOccurred(), "Failed to take the component off the operator")
		useAgentImage(agentImage)
		_, _ = utils.Run(exec.Command("kubectl", "delete", "service/"+receiverService, "-n", namespace, "--ignore-not-found"))
	})

	AfterEach(func() {
		if !CurrentSpecReport().Failed() {
			return
		}
		for _, args := range [][]string{
			{"get", "po,svc,endpoints", "-n", namespace},
			{"get", "po", "-n", whNamespace},
			{"describe", "treebind", whName, "-n", whNamespace},
			{"get", "events", "-n", whNamespace, "--sort-by=.lastTimestamp"},
			{"logs", "-n", namespace, "-l", controllerPodSelector, "--prefix", "--tail=200"},
			{"logs", wh.syncPodName(), "-n", whNamespace, "-c", whAgentContainer, "--tail=100"},
		} {
			output, err := utils.Run(exec.Command("kubectl", args...))
			_, _ = fmt.Fprintf(GinkgoWriter, "kubectl %s:\n%s\n(%v)\n", strings.Join(args, " "), output, err)
		}
	})

	It("should pull at once when a signed push is delivered, long before the interval", func() {
		// The sync pod is not ready until its first pull, which comes at a point of the interval (3 hours here) after the checkout, and
		// the delivery below brings it at once, so what the spec waits for is the checkout, which puts the files in the directory.
		By("waiting for the checkout, which puts the files of the repository in the directory of the application")
		Eventually(func(g Gomega) {
			g.Expect(wh.appFile(g, whSeedFile)).To(Equal("hello"))
		}, dodRestartBound).Should(Succeed())

		By("delivering the ping that a Git host sends when the webhook is made: signed, it is 200 and starts nothing")
		ping := whRequest{method: http.MethodPost, path: whPath, event: "ping", signature: whSignature(secret, "{}"), body: "{}"}
		Expect(whSend(ping).status).To(Equal(http.StatusOK))

		By("pushing a file to the repository, and delivering the push that says so")
		wh.pushFromGit("from-git.txt", "pushed from Git")
		// The agent answers 503 until its pull loop runs, which it does when the checkout is made: the host sends the delivery again.
		Eventually(func(g Gomega) {
			response, err := whTry(whPush(secret, `{"ref":"refs/heads/`+whBranch+`"}`))
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(response.status).To(Equal(http.StatusAccepted))
		}, dodRestartBound, 12*time.Second).Should(Succeed())

		By("finding the file in the directory, which no poll could have brought")
		Eventually(func(g Gomega) {
			g.Expect(wh.appFile(g, "from-git.txt")).To(Equal("pushed from Git"))
		}, dodBound).Should(Succeed())
		Eventually(whPushesAsked).Should(Equal(1), "the agent says in its log that one push asked for a pull")
	})

	It("should refuse a delivery that is not signed with the secret, and not pull for it", func() {
		By("pushing a file to the repository")
		wh.pushFromGit("from-forgery.txt", "pushed from Git, and not asked for")
		body := `{"ref":"refs/heads/` + whBranch + `"}`
		asked := 0
		Eventually(func(g Gomega) { asked = whPushesAsked(g) }).Should(Succeed())

		By("delivering a push that is signed with another secret, one whose body is not the one that was signed, and one with no signature")
		Expect(whSend(whPush("not-the-secret", body)).status).To(Equal(http.StatusUnauthorized))
		tampered := whPush(secret, body)
		tampered.body = `{"ref":"refs/heads/another"}`
		Expect(whSend(tampered).status).To(Equal(http.StatusUnauthorized))
		unsigned := whPush(secret, body)
		unsigned.signature = ""
		Expect(whSend(unsigned).status).To(Equal(http.StatusUnauthorized))

		By("seeing that the file does not come, and that the agent was asked for nothing")
		Consistently(func(g Gomega) {
			whFileIsNotThere(g, "from-forgery.txt")
			g.Expect(whPushesAsked(g)).To(Equal(asked))
		}, 20*time.Second, 2*time.Second).Should(Succeed())

		By("delivering the push that is signed, which brings the file")
		Expect(whSend(whPush(secret, body)).status).To(Equal(http.StatusAccepted))
		Eventually(func(g Gomega) {
			g.Expect(wh.appFile(g, "from-forgery.txt")).To(Equal("pushed from Git, and not asked for"))
		}, dodBound).Should(Succeed())
	})

	It("should answer a path of no Treebind, a method that is not POST and an event that is not a push as the guide says", func() {
		By("a Treebind that does not exist, in a namespace that does")
		missing := whPush(secret, "{}")
		missing.path = "/v1/webhooks/" + whNamespace + "/nothing-of-that-name"
		Expect(whSend(missing).status).To(Equal(http.StatusNotFound))

		By("a namespace that does not exist")
		missing.path = "/v1/webhooks/no-such-namespace/" + whName
		Expect(whSend(missing).status).To(Equal(http.StatusNotFound))

		By("a method that is not POST")
		get := whRequest{method: http.MethodGet, path: whPath}
		response := whSend(get)
		Expect(response.status).To(Equal(http.StatusMethodNotAllowed))
		Expect(response.header.Get("Allow")).To(Equal(http.MethodPost))

		By("an event that is not a push, with a signature")
		issues := whRequest{method: http.MethodPost, path: whPath, event: "issues", signature: whSignature(secret, "{}"), body: "{}"}
		Expect(whSend(issues).status).To(Equal(http.StatusNoContent))
	})

	It("should limit a flood to what the replicas allow", func() {
		By("posting 30 forged deliveries at once from the pod")
		script := `for i in $(seq 1 30); do curl -s --max-time 30 -o /dev/null -w "%{http_code}\n" -X POST ` +
			`-H "X-GitHub-Event: push" -H "X-Hub-Signature-256: sha256=00" --data-binary "{}" "$0"; done`
		output, err := utils.Run(exec.Command("kubectl", "-n", whNamespace, "exec", whCurlPod, "-c", "curl", "--",
			"sh", "-c", script, receiverAddress+whPath))
		Expect(err).NotTo(HaveOccurred(), "Failed to post the flood")

		answers := map[string]int{}
		for code := range strings.FieldsSeq(output) {
			answers[code]++
		}
		_, _ = fmt.Fprintf(GinkgoWriter, "the answers to the flood: %v\n", answers)
		Expect(answers["401"]+answers["429"]).To(Equal(30), "a post got another answer than the agent's refusal and the limit: %v", answers)
		Expect(answers["429"]).To(BeNumerically(">", 0), "no delivery was limited: %v", answers)
		Expect(answers["401"]).To(BeNumerically(">", 0), "no forged delivery reached an agent, which is the one that refuses it: %v", answers)
		Expect(answers).NotTo(HaveKey("202"), "a forged delivery was taken: %v", answers)
		// Each replica gives a Treebind a burst of 3 and a delivery more in 10 seconds, and the post takes a few seconds: no more than 4
		// from each of the replicas can have got through.
		Expect(answers["401"]).To(BeNumerically("<=", controllerReplicas*4), "more got through than the replicas allow: %v", answers)
	})
}
