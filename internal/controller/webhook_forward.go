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
	"strconv"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
	"github.com/treebind/treebind/internal/agent/status"
	"github.com/treebind/treebind/internal/statusclient"
	"github.com/treebind/treebind/internal/webhookreceiver"
)

const (
	// webhookBudget is the most that a delivery takes to be given to the agents of a Treebind, whatever the pods do. A Git host waits
	// 10 seconds for the answer to a delivery, so the answer is there before it gives up, and the same time bounds what a person who
	// may create pods of the namespace can make a delivery cost, as sidecarPollBudget does for a poll (docs/threat-model.md, W-7).
	webhookBudget = statusclient.Timeout

	// webhookRetryAfter is what the Git host is told to wait, in seconds, when there is no agent that takes the delivery now, and the
	// agent did not say.
	webhookRetryAfter = "30"
	// webhookMaxRetryAfter is the longest wait of an agent that is told to the Git host: what it says that is longer is not believed.
	webhookMaxRetryAfter = 3600
)

// AgentDeliverer gives a delivery of the webhook of a Git host to the agent of a Treebind. The Client of package statusclient is one.
type AgentDeliverer interface {
	Deliver(ctx context.Context, target statusclient.Target, delivery status.Delivery) (*statusclient.DeliveryAnswer, error)
}

var _ AgentDeliverer = (*statusclient.Client)(nil)

// WebhookForwarder gives the deliveries that the receiver took to the agents (docs/adr/0088). It is the receiver's Forwarder.
type WebhookForwarder struct {
	// Agents makes the calls.
	Agents AgentDeliverer
	// APIReader reads the pods of the application, past the cache, for a Treebind that runs its agent in them, as the poll does.
	APIReader client.Reader
}

var _ webhookreceiver.Forwarder = (*WebhookForwarder)(nil)

// Forward gives the delivery to the agent of the Treebind: the one of its sync pod, or, for a Treebind that runs its agent in the pods
// of the application, the ones of every pod that runs it, since the one that holds the writer lock is the one that takes the
// delivery and the others wait. The answer is what the Git host is told: what the agent said, as far as the Git host is the one to
// hear it, and a 502 or a 503 for what it is not.
//
// A suspended Treebind has no agent that takes it, and its first pull after the pause gets what the delivery told of, so the
// delivery is dropped with a 204, as one of an event that starts nothing. An error would be worse: a Git host switches a
// webhook off, or calls it failing, after errors that repeat. The signature is not checked, because only the agent has the
// secret (docs/adr/0096).
//
// The delivery is over within webhookBudget. A pod that was not asked by then, or did not answer, is one that did not.
func (f *WebhookForwarder) Forward(ctx context.Context, treebind *treebindv1alpha1.Treebind, delivery status.Delivery) webhookreceiver.Answer {
	if suspended(treebind) {
		return webhookreceiver.Answer{Status: http.StatusNoContent}
	}
	ctx, cancel := context.WithTimeout(ctx, webhookBudget)
	defer cancel()
	target := statusclient.Target{Namespace: treebind.Namespace, Name: treebind.Name, Audience: statusAudience(treebind)}
	if !sidecarMode(treebind) {
		return f.deliver(ctx, target, delivery)
	}
	pods, err := listSidecarPods(ctx, f.APIReader, treebind)
	if err != nil {
		logf.FromContext(ctx).Info("the pods of the Treebind could not be listed for a delivery of its webhook",
			"namespace", treebind.Namespace, "name", treebind.Name, "error", err.Error())
		return webhookreceiver.Answer{Status: http.StatusBadGateway}
	}
	running := classifySidecarPods(pods).running
	if len(running) == 0 {
		return webhookreceiver.Answer{Status: http.StatusServiceUnavailable, RetryAfter: webhookRetryAfter}
	}
	return f.deliverToSidecars(ctx, target, running, delivery)
}

// deliverToSidecars asks sidecarPollWindow pods at once, in the order of the names, until one takes the delivery, which ends the
// calls that are still out, or the pods are asked, or the time is over. The answer is the best of the answers that came, by the
// order of answerRank.
func (f *WebhookForwarder) deliverToSidecars(
	ctx context.Context, base statusclient.Target, running []corev1.Pod, delivery status.Delivery,
) webhookreceiver.Answer {
	asking, cancel := context.WithCancel(ctx)
	defer cancel()

	type call struct {
		index  int
		answer webhookreceiver.Answer
	}
	calls := make(chan call, len(running))
	var next, calling int
	ask := func() {
		for ; asking.Err() == nil && calling < sidecarPollWindow && next < len(running); next++ {
			calling++
			target := base
			target.PodIP, target.Port = running[next].Status.PodIP, sidecarStatusPort
			go func(index int) { calls <- call{index: index, answer: f.deliver(asking, target, delivery)} }(next)
		}
	}

	answers := make([]*webhookreceiver.Answer, len(running))
	take := func(ended call) bool {
		calling--
		if asking.Err() != nil && ended.answer.Status == http.StatusBadGateway {
			// The call ended because the delivery did: it says nothing of the pod.
			return false
		}
		answers[ended.index] = &ended.answer
		return ended.answer.Status == http.StatusAccepted
	}
	for ask(); calling > 0; ask() {
		select {
		case ended := <-calls:
			if take(ended) {
				return ended.answer
			}
		case <-asking.Done():
			// What has come by now counts: which of an answer and the end of the time a delivery sees first is chance.
			for calling > 0 {
				select {
				case ended := <-calls:
					if take(ended) {
						return ended.answer
					}
					continue
				default:
				}
				break
			}
			return bestAnswer(answers)
		}
	}
	return bestAnswer(answers)
}

// bestAnswer is the answer of the best rank, the first of the pods by name among those of the same rank. It is a 502 when no pod
// answered.
func bestAnswer(answers []*webhookreceiver.Answer) webhookreceiver.Answer {
	best := webhookreceiver.Answer{Status: http.StatusBadGateway}
	rank := answerRank(best.Status)
	for _, answer := range answers {
		if answer != nil && answerRank(answer.Status) < rank {
			best, rank = *answer, answerRank(answer.Status)
		}
	}
	return best
}

// answerRank orders what the agents of the pods of one Treebind say: the delivery that a pod took, then a ping, then an event that
// starts nothing, then a signature that is not right, which every pod says alike since they hold one secret, and then what is no
// pod's taking it: a body that is too large, a pod that waits for the lock, and a call that failed.
func answerRank(code int) int {
	switch code {
	case http.StatusAccepted:
		return 0
	case http.StatusOK:
		return 1
	case http.StatusNoContent:
		return 2
	case http.StatusUnauthorized:
		return 3
	case http.StatusRequestEntityTooLarge:
		return 4
	case http.StatusServiceUnavailable:
		return 5
	}
	return 6
}

// deliver gives the delivery to one agent and says what the Git host is told of it. It does not panic: the call runs in a goroutine of
// its own for a sidecar, where a panic is not the one that anything recovers, and it parses what a pod sends, which whoever may make a
// pod of the namespace writes.
func (f *WebhookForwarder) deliver(ctx context.Context, target statusclient.Target, delivery status.Delivery) (answer webhookreceiver.Answer) {
	defer func() {
		if recovered := recover(); recovered != nil {
			logf.FromContext(ctx).Info("the call to the agent for a delivery of a webhook panicked",
				"namespace", target.Namespace, "name", target.Name, "panic", fmt.Sprint(recovered))
			answer = webhookreceiver.Answer{Status: http.StatusBadGateway}
		}
	}()
	got, err := f.Agents.Deliver(ctx, target, delivery)
	if err != nil {
		return failedDelivery(ctx, target, err)
	}
	switch got.Status {
	case http.StatusAccepted, http.StatusOK, http.StatusNoContent, http.StatusUnauthorized, http.StatusRequestEntityTooLarge:
		return webhookreceiver.Answer{Status: got.Status}
	case http.StatusServiceUnavailable:
		return webhookreceiver.Answer{Status: got.Status, RetryAfter: retryAfterOf(got.RetryAfter)}
	}
	// An agent that takes no webhook, one that cannot read its secret, a redirect: what the Git host cannot do anything about and the
	// operator's log can say.
	logf.FromContext(ctx).Info("the agent answered a delivery of a webhook with a status that is not told to the Git host",
		"namespace", target.Namespace, "name", target.Name, "status", got.Status)
	return webhookreceiver.Answer{Status: http.StatusBadGateway}
}

// failedDelivery is what the Git host is told of a call that got no answer: that the pod is not there yet, which comes back, or that
// the operator could not give the delivery, which is nothing of what it sent.
func failedDelivery(ctx context.Context, target statusclient.Target, err error) webhookreceiver.Answer {
	if failure, ok := errors.AsType[*statusclient.Error](err); ok && failure.Kind == statusclient.KindNotRunning {
		return webhookreceiver.Answer{Status: http.StatusServiceUnavailable, RetryAfter: webhookRetryAfter}
	}
	if ctx.Err() == nil {
		// A delivery that ended with its time says nothing of the pod: only a call that failed by itself is logged.
		logf.FromContext(ctx).Info("a delivery of a webhook could not be given to the agent",
			"namespace", target.Namespace, "name", target.Name, "error", err.Error())
	}
	return webhookreceiver.Answer{Status: http.StatusBadGateway}
}

// retryAfterOf is the wait that an agent said, in whole seconds, when it is a reasonable one, and webhookRetryAfter when it is not.
func retryAfterOf(said string) string {
	if seconds, err := strconv.Atoi(said); err == nil && seconds >= 1 && seconds <= webhookMaxRetryAfter {
		return strconv.Itoa(seconds)
	}
	return webhookRetryAfter
}
