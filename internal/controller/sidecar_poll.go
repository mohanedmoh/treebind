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
// writer lock, since the others wait for it and have done nothing of the sync that the Treebind says. It asks in the order
// of the names of the pods and stops at the holder. When none holds it, as in the moments after the holder was lost, the
// report is the first one that was read: it says what the waiting agents say, which is why they wait. A pod that does not
// answer does not hide the holder, but when the holder is not among the ones that answered, the poll fails with the failure of
// the first pod that did not, as the poll of a sync pod does: that pod may be the holder. With no pod running it fails with
// KindNotRunning, which AgentUnreachable does not count as the agent failing.
func fetchSidecars(
	ctx context.Context, agents AgentReader, base statusclient.Target, running []corev1.Pod,
) (report *status.Report, pod string, err error) {
	if len(running) == 0 {
		return nil, "", &statusclient.Error{Kind: statusclient.KindNotRunning, Message: "no pod runs the sync container"}
	}
	var first *status.Report
	var firstPod string
	var firstErr error
	for i := range running {
		target := base
		target.PodIP, target.Port = running[i].Status.PodIP, sidecarStatusPort
		got, err := agents.Fetch(ctx, target)
		switch {
		case ctx.Err() != nil:
			return nil, "", ctx.Err()
		case err != nil:
			firstErr = cmp.Or(firstErr, err)
			continue
		case holdsTheLock(got):
			return got, running[i].Name, nil
		case first == nil:
			first, firstPod = got, running[i].Name
		}
	}
	// The pod that did not answer may be the one that holds the lock, and the reports of the ones that wait say nothing of its
	// sync: taken for the Treebind's, they would hide that it cannot be read.
	if firstErr != nil {
		return nil, "", firstErr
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
