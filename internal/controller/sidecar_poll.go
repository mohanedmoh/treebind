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
	"cmp"
	"context"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/preflight"
	"github.com/mohanedmoh/treebind/internal/agent/status"
	"github.com/mohanedmoh/treebind/internal/statusclient"
)

const (
	// sidecarPollWindow is how many pods of a Treebind a poll asks at once, and sidecarPollBudget the most that a poll of one
	// Treebind takes, whatever the pods do. A pod that has the label and a container of the name of the sidecar is asked
	// whatever it runs, and one that never answers costs Timeout, so that without the two a person who may create pods of
	// the namespace could hold the poll of its Treebind, and a worker of the poller with it, for as long as they like (docs/threat-model.md,
	// W-7). The budget is three calls that do not answer, and so is as long as the window takes for 48 pods that do not.
	sidecarPollWindow = 16
	sidecarPollBudget = 3 * statusclient.Timeout
)

// fetch reads the report that is the report of the Treebind: the one of the agent of its sync pod, or, for a Treebind that
// runs its agent in the pods of the application, the one of the pod that holds the writer lock. pod names the pod of a
// sidecar that answered, for the log, and is empty for a sync pod.
func (r *StatusPollerReconciler) fetch(
	ctx context.Context, treebind *treebindv1alpha1.Treebind,
) (report *status.Report, pod string, err error) {
	target := statusclient.Target{Namespace: treebind.Namespace, Name: treebind.Name, Audience: statusAudience(treebind)}
	if !sidecarMode(treebind) {
		report, err = r.Agents.Fetch(ctx, target)
		return report, "", err
	}
	pods, err := listSidecarPods(ctx, r.APIReader, treebind)
	if err != nil {
		// Not a failure of an agent, and not a fact about the spec either: the poll is asked for again.
		return nil, "", err
	}
	return fetchSidecars(ctx, r.Agents, target, classifySidecarPods(pods).running)
}

// fetchSidecars asks the sidecars of the running pods for their reports, and returns the report of the one that holds the
// writer lock, since the others wait for it and have done nothing of the sync that the Treebind says. It asks sidecarPollWindow
// pods at once, in the order of the names of the pods, and takes the first holder that answers. When none holds it, as in the
// moments after the holder was lost, the report is the first one by name: it says what the waiting agents say, which is why they
// wait. A pod that does not answer does not hide the holder, but when the holder is not among the ones that answered, the poll
// fails with the failure of the first pod by name that did not, as the poll of a sync pod does: that pod may be the holder. With
// no pod running it fails with KindNotRunning, which AgentUnreachable does not count as the agent failing.
//
// The poll is over within sidecarPollBudget. A pod that was not asked by then, or did not answer, is a pod that did not answer,
// so that pods that never answer, which a person who may create pods can make as many of as they like, cost the poll its budget
// and no more, and the window keeps the pods that answer from waiting behind them one by one.
func fetchSidecars(
	ctx context.Context, agents AgentReader, base statusclient.Target, running []corev1.Pod,
) (report *status.Report, pod string, err error) {
	if len(running) == 0 {
		return nil, "", &statusclient.Error{Kind: statusclient.KindNotRunning, Message: "no pod runs the sync container"}
	}
	asking, cancel := context.WithTimeout(ctx, sidecarPollBudget)
	defer cancel() // ends the calls that are still running once the poll has what it came for.

	// A call that ends sends its answer here and ends, so that a call that does not give up when it is told to, as the one of a
	// client that was not given the context would not, is not waited for and does not block.
	type call struct {
		index  int
		report *status.Report
		err    error
	}
	calls := make(chan call, len(running))
	var next, calling int
	ask := func() {
		for ; asking.Err() == nil && calling < sidecarPollWindow && next < len(running); next++ {
			calling++
			target := base
			target.PodIP, target.Port = running[next].Status.PodIP, sidecarStatusPort
			go func(index int) {
				got, err := fetchRecovering(asking, agents, target)
				calls <- call{index: index, report: got, err: err}
			}(next)
		}
	}

	answered := make([]sidecarAnswer, len(running))
	// take puts what a call ended with among the answers, and says whether it is the report of the holder.
	take := func(ended call) bool {
		calling--
		if ended.err != nil && asking.Err() != nil {
			// The call ended because the poll did: it says nothing of the pod.
			return false
		}
		answered[ended.index] = sidecarAnswer{answered: true, report: ended.report, err: ended.err}
		return ended.err == nil && holdsTheLock(ended.report)
	}
	// over ends a poll that has no more time, or no more pods to ask. The answers that are in the channel by then count, and the
	// holder among them is taken, since which of the two a poll that ends at the very moment of an answer sees first is chance.
	over := func() (*status.Report, string, error) {
		for ctx.Err() == nil && calling > 0 {
			select {
			case ended := <-calls:
				if take(ended) {
					return ended.report, running[ended.index].Name, nil
				}
			default:
				return endOfPoll(ctx, running, answered)
			}
		}
		return endOfPoll(ctx, running, answered)
	}
	for ask(); calling > 0; ask() {
		select {
		case ended := <-calls:
			if take(ended) {
				return ended.report, running[ended.index].Name, nil
			}
		case <-asking.Done():
			return over()
		}
	}
	return over()
}

// fetchRecovering is Fetch that says that it panicked, and does not panic. The call runs in a goroutine of its own, where a panic
// is not the one that the reconciler recovers, and it parses what a pod sends, which whoever may create a pod of the namespace
// writes.
func fetchRecovering(ctx context.Context, agents AgentReader, target statusclient.Target) (report *status.Report, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			report, err = nil, fmt.Errorf("the call to a sync container panicked: %v", recovered)
		}
	}()
	return agents.Fetch(ctx, target)
}

// sidecarAnswer is what the call to one pod ended with, once it has ended.
type sidecarAnswer struct {
	answered bool
	report   *status.Report
	err      error
}

// endOfPoll says what a poll that asked every pod it could, or ran out of time, found, by the order of the names of the pods and
// not of the answers: the report of the first that answered when none holds the lock, or the failure of the first that did not.
// A pod that was not asked, or did not answer in time, is one that did not answer in time. A poll that was cancelled says so.
func endOfPoll(ctx context.Context, running []corev1.Pod, answers []sidecarAnswer) (*status.Report, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	var firstFailure error
	var first *status.Report
	var firstPod string
	for i, got := range answers {
		switch {
		case !got.answered:
			firstFailure = cmp.Or(firstFailure, error(&statusclient.Error{
				Kind: statusclient.KindConnectionFailed, Message: "a sync container did not answer in time"}))
		case got.err != nil:
			firstFailure = cmp.Or(firstFailure, got.err)
		case first == nil:
			first, firstPod = got.report, running[i].Name
		}
	}
	// The pod that did not answer may be the one that holds the lock, and the reports of the ones that wait say nothing of its
	// sync: taken for the Treebind's, they would hide that it cannot be read.
	if firstFailure != nil {
		return nil, "", firstFailure
	}
	return first, firstPod, nil
}

// holdsTheLock says whether the report is of an agent that holds the writer lock of the volume.
func holdsTheLock(report *status.Report) bool {
	return slices.ContainsFunc(report.Checks, func(check status.Check) bool {
		return check.Name == checkLock && check.Outcome == string(preflight.Passed)
	})
}

// sidecarNotRunningMessage is the message of AgentUnreachable for a Treebind whose agent runs in the pods of the application,
// when no pod runs it.
func sidecarNotRunningMessage(treebind *treebindv1alpha1.Treebind) string {
	return fmt.Sprintf("No pod that has the label %s=%s runs the sync container yet; Ready says more", sidecarLabel(), treebind.Name)
}
