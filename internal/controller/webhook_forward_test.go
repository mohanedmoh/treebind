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

package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/status"
	"github.com/mohanedmoh/treebind/internal/statusclient"
	"github.com/mohanedmoh/treebind/internal/webhookreceiver"
)

// deliveringAgents plays the agents that a delivery is given to: each is known by its address, which is empty for a sync pod, and
// answers as the test says. A function in answers is what an agent does, and may wait for its context.
type deliveringAgents struct {
	mu         sync.Mutex
	answers    map[string]func(ctx context.Context) (*statusclient.DeliveryAnswer, error)
	asked      []statusclient.Target
	deliveries []status.Delivery
	running    int
	mostRun    int
}

func answerWith(code int, retryAfter string) func(context.Context) (*statusclient.DeliveryAnswer, error) {
	return func(context.Context) (*statusclient.DeliveryAnswer, error) {
		return &statusclient.DeliveryAnswer{Status: code, RetryAfter: retryAfter}, nil
	}
}

func failWith(err error) func(context.Context) (*statusclient.DeliveryAnswer, error) {
	return func(context.Context) (*statusclient.DeliveryAnswer, error) { return nil, err }
}

func (a *deliveringAgents) Deliver(ctx context.Context, target statusclient.Target, delivery status.Delivery) (*statusclient.DeliveryAnswer, error) {
	a.mu.Lock()
	a.asked = append(a.asked, target)
	a.deliveries = append(a.deliveries, delivery)
	a.running++
	a.mostRun = max(a.mostRun, a.running)
	answer := a.answers[target.PodIP]
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.running--
		a.mu.Unlock()
	}()
	if answer == nil {
		return nil, errors.New("no agent at " + target.PodIP)
	}
	return answer(ctx)
}

func (a *deliveringAgents) mostRunning() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mostRun
}

func (a *deliveringAgents) targets() []statusclient.Target {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]statusclient.Target(nil), a.asked...)
}

func aDeliveryOfTheTest() status.Delivery {
	return status.Delivery{Header: http.Header{"X-Hub-Signature-256": {"sha256=ab"}, "X-Github-Event": {"push"}}, Body: []byte(`{"ref":"x"}`)}
}

// runningSidecarPod is a pod of the application, with the label of the Treebind and its sidecar running at the address.
func runningSidecarPod(name, ip string) *corev1.Pod {
	always := corev1.ContainerRestartPolicyAlways
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: sidecarTreebind().Namespace, Labels: map[string]string{sidecarLabel(): testTreebindName}},
		Spec:       corev1.PodSpec{InitContainers: []corev1.Container{{Name: sidecarContainerName, RestartPolicy: &always}}},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning, PodIP: ip,
			InitContainerStatuses: []corev1.ContainerStatus{{Name: sidecarContainerName, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}},
		},
	}
}

func forwarderOf(agents AgentDeliverer, objects ...client.Object) *WebhookForwarder {
	return &WebhookForwarder{Agents: agents, APIReader: fake.NewClientBuilder().WithScheme(testScheme).WithObjects(objects...).Build()}
}

func syncPodTreebind() *treebindv1alpha1.Treebind { return newTreebind(testTreebindName) }

func TestADeliveryIsGivenToTheAgentOfTheSyncPodWithTheAudienceOfTheTreebind(t *testing.T) {
	agents := &deliveringAgents{answers: map[string]func(context.Context) (*statusclient.DeliveryAnswer, error){"": answerWith(http.StatusAccepted, "")}}
	treebind := syncPodTreebind()

	answer := forwarderOf(agents).Forward(t.Context(), treebind, aDeliveryOfTheTest())

	if answer != (webhookreceiver.Answer{Status: http.StatusAccepted}) {
		t.Errorf("answer = %+v, want 202", answer)
	}
	targets := agents.targets()
	if len(targets) != 1 || targets[0].PodIP != "" || targets[0].Namespace != treebind.Namespace || targets[0].Name != treebind.Name ||
		targets[0].Audience != statusAudience(treebind) {
		t.Errorf("targets = %+v, want the sync pod of the Treebind, called with the audience of it", targets)
	}
	if got := agents.deliveries[0]; string(got.Body) != `{"ref":"x"}` || got.Header.Get("X-Hub-Signature-256") != "sha256=ab" {
		t.Errorf("the agent was given %+v, want the delivery as it came", got)
	}
}

// What the Git host is told of what the agent answered, and of a call that got no answer.
func TestWhatTheAgentAnsweredIsWhatTheGitHostIsTold(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(context.Context) (*statusclient.DeliveryAnswer, error)
		want   webhookreceiver.Answer
	}{
		{"a push", answerWith(http.StatusAccepted, ""), webhookreceiver.Answer{Status: 202}},
		{"a ping", answerWith(http.StatusOK, ""), webhookreceiver.Answer{Status: 200}},
		{"an event that starts nothing", answerWith(http.StatusNoContent, ""), webhookreceiver.Answer{Status: 204}},
		{"a signature that is not right", answerWith(http.StatusUnauthorized, ""), webhookreceiver.Answer{Status: 401}},
		{"a body that is too large", answerWith(http.StatusRequestEntityTooLarge, ""), webhookreceiver.Answer{Status: 413}},
		{"an agent that does not sync", answerWith(http.StatusServiceUnavailable, "30"), webhookreceiver.Answer{Status: 503, RetryAfter: "30"}},
		{"an agent that is busy", answerWith(http.StatusServiceUnavailable, "1"), webhookreceiver.Answer{Status: 503, RetryAfter: "1"}},
		{"a wait that is not a number", answerWith(http.StatusServiceUnavailable, "soon"), webhookreceiver.Answer{Status: 503, RetryAfter: "30"}},
		{"a wait of no time", answerWith(http.StatusServiceUnavailable, "0"), webhookreceiver.Answer{Status: 503, RetryAfter: "30"}},
		{"a wait of a day", answerWith(http.StatusServiceUnavailable, "86400"), webhookreceiver.Answer{Status: 503, RetryAfter: "30"}},
		{"no wait said", answerWith(http.StatusServiceUnavailable, ""), webhookreceiver.Answer{Status: 503, RetryAfter: "30"}},
		{"an agent that takes no webhook", answerWith(http.StatusNotFound, ""), webhookreceiver.Answer{Status: 502}},
		{"a secret that cannot be read", answerWith(http.StatusInternalServerError, ""), webhookreceiver.Answer{Status: 502}},
		{"a redirect", answerWith(http.StatusTemporaryRedirect, ""), webhookreceiver.Answer{Status: 502}},
		{"a pod that is not there yet", failWith(&statusclient.Error{Kind: statusclient.KindNotRunning, Message: "m"}), webhookreceiver.Answer{Status: 503, RetryAfter: "30"}},
		{"a token that the agent refused", failWith(&statusclient.Error{Kind: statusclient.KindTokenRefused, Message: "m"}), webhookreceiver.Answer{Status: 502}},
		{"a connection that failed", failWith(&statusclient.Error{Kind: statusclient.KindConnectionFailed, Message: "m"}), webhookreceiver.Answer{Status: 502}},
		{"the token cannot be had", failWith(&statusclient.Error{Kind: statusclient.KindTokenUnavailable, Message: "m"}), webhookreceiver.Answer{Status: 502}},
		{"a name that cannot name a pod", failWith(errors.New("not a DNS label")), webhookreceiver.Answer{Status: 502}},
		{"a caller that gave up", failWith(context.Canceled), webhookreceiver.Answer{Status: 502}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agents := &deliveringAgents{answers: map[string]func(context.Context) (*statusclient.DeliveryAnswer, error){"": tc.answer}}

			got := forwarderOf(agents).Forward(t.Context(), syncPodTreebind(), aDeliveryOfTheTest())

			if got != tc.want {
				t.Errorf("answer = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestADeliveryIsGivenToEachSidecarThatRunsAtItsPodOnThePortOfTheSidecar(t *testing.T) {
	agents := &deliveringAgents{answers: map[string]func(context.Context) (*statusclient.DeliveryAnswer, error){
		testFirstPodIP: answerWith(http.StatusServiceUnavailable, "30"), testSecondPodIP: answerWith(http.StatusServiceUnavailable, "30"),
	}}
	other := runningSidecarPod("app-other", "10.0.0.9")
	other.Labels[sidecarLabel()] = "another-treebind"
	notRunning := runningSidecarPod("app-c", "10.0.0.3")
	notRunning.Status.InitContainerStatuses[0].State = corev1.ContainerState{}
	forwarder := forwarderOf(agents, runningSidecarPod("app-a", testFirstPodIP), runningSidecarPod("app-b", testSecondPodIP), other, notRunning)

	forwarder.Forward(t.Context(), sidecarTreebind(), aDeliveryOfTheTest())

	got := map[string]int{}
	for _, target := range agents.targets() {
		got[target.PodIP] = target.Port
		if target.Audience != statusAudience(sidecarTreebind()) {
			t.Errorf("target %+v has the wrong audience", target)
		}
	}
	if len(got) != 2 || got[testFirstPodIP] != sidecarStatusPort || got[testSecondPodIP] != sidecarStatusPort {
		t.Errorf("the pods that were called: %v, want the two that run the sidecar of this Treebind, at the port %d", got, sidecarStatusPort)
	}
}

// The agent of the pod that holds the lock takes it, and the others, which wait for it, say that they do not sync: the Git host is told
// what the best of them said.
func TestTheSidecarThatTookTheDeliveryIsWhatTheGitHostIsTold(t *testing.T) {
	standby := answerWith(http.StatusServiceUnavailable, "30")
	for _, tc := range []struct {
		name string
		by   [3]func(context.Context) (*statusclient.DeliveryAnswer, error)
		want webhookreceiver.Answer
	}{
		{"the holder is the last", [3]func(context.Context) (*statusclient.DeliveryAnswer, error){standby, standby, answerWith(202, "")}, webhookreceiver.Answer{Status: 202}},
		{"the holder is the first", [3]func(context.Context) (*statusclient.DeliveryAnswer, error){answerWith(202, ""), standby, standby}, webhookreceiver.Answer{Status: 202}},
		{"a ping", [3]func(context.Context) (*statusclient.DeliveryAnswer, error){standby, answerWith(200, ""), answerWith(200, "")}, webhookreceiver.Answer{Status: 200}},
		{"an event that starts nothing", [3]func(context.Context) (*statusclient.DeliveryAnswer, error){answerWith(204, ""), answerWith(204, ""), answerWith(204, "")}, webhookreceiver.Answer{Status: 204}},
		{"a signature that is not right", [3]func(context.Context) (*statusclient.DeliveryAnswer, error){answerWith(401, ""), answerWith(401, ""), answerWith(401, "")}, webhookreceiver.Answer{Status: 401}},
		{"a signature that is not right, and one that waits", [3]func(context.Context) (*statusclient.DeliveryAnswer, error){standby, answerWith(401, ""), standby}, webhookreceiver.Answer{Status: 401}},
		{"all wait", [3]func(context.Context) (*statusclient.DeliveryAnswer, error){standby, standby, standby}, webhookreceiver.Answer{Status: 503, RetryAfter: "30"}},
		{"one waits, and the others could not be called", [3]func(context.Context) (*statusclient.DeliveryAnswer, error){failWith(errors.New("x")), standby, failWith(errors.New("x"))}, webhookreceiver.Answer{Status: 503, RetryAfter: "30"}},
		{"none could be called", [3]func(context.Context) (*statusclient.DeliveryAnswer, error){failWith(errors.New("x")), failWith(errors.New("x")), failWith(errors.New("x"))}, webhookreceiver.Answer{Status: 502}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agents := &deliveringAgents{answers: map[string]func(context.Context) (*statusclient.DeliveryAnswer, error){
				testFirstPodIP: tc.by[0], testSecondPodIP: tc.by[1], "10.0.0.3": tc.by[2],
			}}
			forwarder := forwarderOf(agents, runningSidecarPod("app-a", testFirstPodIP), runningSidecarPod("app-b", testSecondPodIP), runningSidecarPod("app-c", "10.0.0.3"))

			got := forwarder.Forward(t.Context(), sidecarTreebind(), aDeliveryOfTheTest())

			if got != tc.want {
				t.Errorf("answer = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestWithNoSidecarRunningTheGitHostIsToldToComeBack(t *testing.T) {
	notRunning := runningSidecarPod("app-a", testFirstPodIP)
	notRunning.Status.PodIP = ""
	for name, forwarder := range map[string]*WebhookForwarder{
		"no pod":        forwarderOf(&deliveringAgents{}),
		"a pod, not up": forwarderOf(&deliveringAgents{}, notRunning),
	} {
		got := forwarder.Forward(t.Context(), sidecarTreebind(), aDeliveryOfTheTest())

		if got != (webhookreceiver.Answer{Status: http.StatusServiceUnavailable, RetryAfter: "30"}) {
			t.Errorf("%s: answer = %+v, want 503 with 30", name, got)
		}
	}
}

func TestAPodsListThatFailsIsAFailureOfTheOperatorAndNotACall(t *testing.T) {
	agents := &deliveringAgents{}
	forwarder := &WebhookForwarder{Agents: agents, APIReader: failingPods{}}

	got := forwarder.Forward(t.Context(), sidecarTreebind(), aDeliveryOfTheTest())

	if got.Status != http.StatusBadGateway || len(agents.targets()) != 0 {
		t.Errorf("answer = %+v after %d calls, want 502 and none", got, len(agents.targets()))
	}
}

// failingPods is an API server that cannot list.
type failingPods struct{ client.Reader }

func (failingPods) List(context.Context, client.ObjectList, ...client.ListOption) error {
	return errors.New("the API server is down")
}

// Once an agent took the delivery the calls that are still out are ended: the others wait for the lock, and have nothing to add.
func TestTheCallsThatAreStillOutAreEndedWhenAnAgentTookTheDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ended := make(chan struct{})
		agents := &deliveringAgents{answers: map[string]func(context.Context) (*statusclient.DeliveryAnswer, error){
			testFirstPodIP: func(ctx context.Context) (*statusclient.DeliveryAnswer, error) {
				<-ctx.Done()
				close(ended)
				return nil, ctx.Err()
			},
			testSecondPodIP: answerWith(http.StatusAccepted, ""),
		}}
		forwarder := forwarderOf(agents, runningSidecarPod("app-a", testFirstPodIP), runningSidecarPod("app-b", testSecondPodIP))

		start := time.Now()
		got := forwarder.Forward(t.Context(), sidecarTreebind(), aDeliveryOfTheTest())

		if got.Status != http.StatusAccepted {
			t.Errorf("answer = %+v, want 202", got)
		}
		if took := time.Since(start); took != 0 {
			t.Errorf("the delivery took %v, want no wait for the pod that does not answer: the 202 ends it", took)
		}
		select {
		case <-ended:
		case <-time.After(time.Second):
			t.Error("the call to the other pod was not ended")
		}
	})
}

// Pods that never answer, which whoever may make pods of the namespace can make as many of as they like, cost the delivery its budget.
func TestPodsThatNeverAnswerKeepTheDeliveryNoLongerThanItsBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		never := func(ctx context.Context) (*statusclient.DeliveryAnswer, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		answers := map[string]func(context.Context) (*statusclient.DeliveryAnswer, error){}
		objects := make([]client.Object, 0, 40)
		for i := range 40 {
			ip := fmt.Sprintf("10.0.1.%d", i+1)
			answers[ip] = never
			objects = append(objects, runningSidecarPod(fmt.Sprintf("app-%02d", i), ip))
		}
		agents := &deliveringAgents{answers: answers}

		start := time.Now()
		got := forwarderOf(agents, objects...).Forward(t.Context(), sidecarTreebind(), aDeliveryOfTheTest())

		if took := time.Since(start); took != webhookBudget {
			t.Errorf("the delivery took %v, want the budget, %v", took, webhookBudget)
		}
		if got.Status != http.StatusBadGateway {
			t.Errorf("answer = %+v, want 502: nothing answered", got)
		}
		if most := agents.mostRunning(); most > sidecarPollWindow {
			t.Errorf("%d calls ran at once, want at most the window of %d", most, sidecarPollWindow)
		}
		if n := len(agents.targets()); n != sidecarPollWindow {
			t.Errorf("%d pods were called, want the window of %d: the others were not asked in the time there was", n, sidecarPollWindow)
		}
	})
}

// The call to an agent runs in a goroutine of its own, and parses what a pod sends, which whoever may make a pod writes.
func TestAPodThatMakesTheCallPanicIsAFailureOfThePodAndNotOfTheOperator(t *testing.T) {
	panics := func(context.Context) (*statusclient.DeliveryAnswer, error) { panic("an answer that nobody expected") }
	t.Run("a sync pod", func(t *testing.T) {
		agents := &deliveringAgents{answers: map[string]func(context.Context) (*statusclient.DeliveryAnswer, error){"": panics}}

		if got := forwarderOf(agents).Forward(t.Context(), syncPodTreebind(), aDeliveryOfTheTest()); got.Status != http.StatusBadGateway {
			t.Errorf("answer = %+v, want 502", got)
		}
	})
	t.Run("a sidecar, and the holder next to it", func(t *testing.T) {
		agents := &deliveringAgents{answers: map[string]func(context.Context) (*statusclient.DeliveryAnswer, error){
			testFirstPodIP: panics, testSecondPodIP: answerWith(http.StatusAccepted, ""),
		}}
		forwarder := forwarderOf(agents, runningSidecarPod("app-a", testFirstPodIP), runningSidecarPod("app-b", testSecondPodIP))

		if got := forwarder.Forward(t.Context(), sidecarTreebind(), aDeliveryOfTheTest()); got.Status != http.StatusAccepted {
			t.Errorf("answer = %+v, want 202: the pod that panicked hides nobody", got)
		}
	})
}

func TestAForwardingThatIsCancelledSaysItFailed(t *testing.T) {
	agents := &deliveringAgents{answers: map[string]func(context.Context) (*statusclient.DeliveryAnswer, error){
		"": func(ctx context.Context) (*statusclient.DeliveryAnswer, error) { <-ctx.Done(); return nil, ctx.Err() },
	}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	got := forwarderOf(agents).Forward(ctx, syncPodTreebind(), aDeliveryOfTheTest())

	if got.Status != http.StatusBadGateway || strings.Contains(fmt.Sprint(got), "canceled") {
		t.Errorf("answer = %+v, want 502 with nothing of the cause", got)
	}
}

// A delivery whose caller has gone is not given to the pods of a sidecar Treebind: nobody is waiting for what they would say.
func TestADeliveryWhoseCallerHasGoneIsGivenToNoSidecar(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents := &deliveringAgents{answers: map[string]func(context.Context) (*statusclient.DeliveryAnswer, error){
			testFirstPodIP: answerWith(http.StatusAccepted, ""), testSecondPodIP: answerWith(http.StatusAccepted, ""),
		}}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		forwarder := forwarderOf(agents, runningSidecarPod("app-a", testFirstPodIP), runningSidecarPod("app-b", testSecondPodIP))

		got := forwarder.Forward(ctx, sidecarTreebind(), aDeliveryOfTheTest())
		synctest.Wait()

		if got.Status != http.StatusBadGateway || len(agents.targets()) != 0 {
			t.Errorf("answer = %+v after %d calls, want 502 and no pod called", got, len(agents.targets()))
		}
	})
}

// Of what the pods said, the Git host is told the first of these: that a pod took the delivery, then a ping, a delivery that starts nothing,
// a signature that is not right, a body that is too large, a pod that waits, and last that nothing could be had.
func TestTheBestAnswerOfTheSidecarsIsTheOneThatDidTheMost(t *testing.T) {
	order := []int{
		http.StatusAccepted, http.StatusOK, http.StatusNoContent, http.StatusUnauthorized,
		http.StatusRequestEntityTooLarge, http.StatusServiceUnavailable, http.StatusBadGateway,
	}
	for i, better := range order {
		for _, worse := range order[i+1:] {
			for _, answers := range [][]*webhookreceiver.Answer{
				{{Status: better}, {Status: worse}}, {{Status: worse}, nil, {Status: better}},
			} {
				if got := bestAnswer(answers); got.Status != better {
					t.Errorf("%d and %d: the best is %d, want %d", better, worse, got.Status, better)
				}
			}
		}
	}
	if got := bestAnswer(nil); got.Status != http.StatusBadGateway {
		t.Errorf("with no answer the best is %d, want 502", got.Status)
	}
}

// A delivery waits for the pods as long as a poll of the status does, and no longer: the Git host gives up on a call that takes too long.
func TestTheBudgetOfADeliveryIsTheOneOfACallForTheStatus(t *testing.T) {
	if webhookBudget != statusclient.Timeout {
		t.Errorf("the budget is %v and the timeout of a status call %v, want the same", webhookBudget, statusclient.Timeout)
	}
	if statusclient.Timeout != 5*time.Second {
		t.Errorf("the timeout of a status call is %v, want 5s, which ADR 0088 gives", statusclient.Timeout)
	}
}
