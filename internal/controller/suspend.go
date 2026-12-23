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
	"fmt"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
)

// A Treebind with spec.suspend has no sync pod, so that nothing of Treebind uses its claim, and keeps everything else
// (#480, docs/adr/0096). A pause does one thing, and does it before anything that can fail: it scales the StatefulSet to no
// replica. The rest of the sync objects is left as it is until the pause ends, and is brought up to date with the write that
// puts the replica back. Ready says whether the claim is free, which whoever sets the field waits for and then writes to the
// volume, so Suspended is only said of what the API server has now, and never of what the cache had. The status poller does
// not ask the agent, and says that nothing is known of the sync. At the end of the pause both begin again as for a Treebind
// that is new, but for the last agreement and status.volume, which stay.

// suspended says whether the sync of the Treebind is paused. The schema refuses the pause of a Treebind that runs its agent
// in the pods of the application, whose container the operator cannot take out. Were there one, its agent would run on, and
// nothing may say that it does not.
func suspended(treebind *treebindv1alpha1.Treebind) bool {
	return treebind.Spec.Suspend && !sidecarMode(treebind)
}

// pause stops the sync pod of a suspended Treebind, and says what of Treebind can still write to its claim: nothing, which is
// an empty string, or what a person reads in Ready. An error means that the pod may run and that nobody knows.
//
// It asks the API server itself, in this order. The StatefulSet controller makes no pod once it has seen that there is to be
// none, and it counts a pod that is stopping, but from a cache of its own, so the pod is asked for after it. Then come the pods
// of the application that got the agent as a container, when the Treebind was in sidecar mode before: they keep it until they
// are made again, whatever the mode is now. A pod on a node that does not answer is there until a person says that the node is
// down, because nobody knows whether it still writes.
func (r *TreebindReconciler) pause(ctx context.Context, treebind *treebindv1alpha1.Treebind) (inUse string, err error) {
	if err := r.stopSyncPod(ctx, treebind, "the Treebind is suspended"); err != nil {
		return "", err
	}
	key := client.ObjectKey{Namespace: treebind.Namespace, Name: syncName(treebind)}
	pod := client.ObjectKey{Namespace: key.Namespace, Name: key.Name + "-0"}
	notGone := fmt.Sprintf("the sync pod %s is not gone yet, and can still write to the claim", pod.Name)

	statefulSet := &appsv1.StatefulSet{}
	switch err := r.APIReader.Get(ctx, key, statefulSet); {
	case apierrors.IsNotFound(err):
	case err != nil:
		return "", fmt.Errorf("get StatefulSet %s: %w", key, err)
	case !metav1.IsControlledBy(statefulSet, treebind):
		return "", fmt.Errorf("stop the sync pod of StatefulSet %s: %w", key, errNotTheTreebinds)
	case mayHaveAPod(statefulSet):
		return notGone, nil
	}
	switch err := r.APIReader.Get(ctx, pod, &corev1.Pod{}); {
	case err == nil:
		return notGone, nil
	case !apierrors.IsNotFound(err):
		return "", fmt.Errorf("get Pod %s: %w", pod, err)
	}
	pods, err := listSidecarPods(ctx, r.APIReader, treebind)
	if err != nil {
		return "", err
	}
	if names := podsWithTheAgent(pods); len(names) > 0 {
		return fmt.Sprintf("%s of the application got the sync container before the mode was changed, and can still write to "+
			"the claim until made again: restart %s", podCount(len(names)), namedPods(names)), nil
	}
	return "", nil
}

// mayHaveAPod says whether the StatefulSet has a pod, or its controller may still make one: it is to have one, or the
// controller has not seen yet that it is not, or counts one.
func mayHaveAPod(statefulSet *appsv1.StatefulSet) bool {
	return statefulSet.Spec.Replicas == nil || *statefulSet.Spec.Replicas > 0 ||
		statefulSet.Status.ObservedGeneration < statefulSet.Generation || statefulSet.Status.Replicas > 0
}

// podsWithTheAgent are the names of the pods that have the container of the agent and have not ended, in their order. One that
// was told to stop has not: classifySidecarPods, which asks what syncs, leaves it out, and it writes until it is gone.
func podsWithTheAgent(pods []corev1.Pod) []string {
	var names []string
	for i := range pods {
		if hasSidecar(&pods[i]) && !finished(&pods[i]) {
			names = append(names, pods[i].Name)
		}
	}
	slices.Sort(names)
	return names
}

// suspendedReadyCondition is the Ready condition of a suspended Treebind: False with Suspending while something of Treebind
// can write to the claim (pause), and with Suspended once nothing can.
func suspendedReadyCondition(inUse string, generation int64) metav1.Condition {
	condition := metav1.Condition{
		Type:               treebindv1alpha1.ConditionReady,
		Status:             metav1.ConditionFalse,
		Reason:             treebindv1alpha1.ReasonSuspended,
		Message:            "spec.suspend is set: no sync pod runs, and nothing of this Treebind uses the claim",
		ObservedGeneration: generation,
	}
	if inUse != "" {
		condition.Reason = treebindv1alpha1.ReasonSuspending
		condition.Message = "spec.suspend is set: " + inUse
	}
	return condition
}

// takeBackSuspended writes that the pause is over in the status of a Treebind whose Ready still says Suspended, before the pass
// starts the sync pod. Otherwise a status whose write fails later, as on a second pause right after the first, would say
// that the claim is free while the pod starts. A write that fails here ends the pass, and no pod is started.
func (r *TreebindReconciler) takeBackSuspended(ctx context.Context, treebind *treebindv1alpha1.Treebind) error {
	ready := meta.FindStatusCondition(treebind.Status.Conditions, treebindv1alpha1.ConditionReady)
	if suspended(treebind) || ready == nil || ready.Reason != treebindv1alpha1.ReasonSuspended {
		return nil
	}
	ready.Reason = treebindv1alpha1.ReasonSyncPodNotReady
	ready.Message = "The pause has ended, and the sync pod is started"
	ready.ObservedGeneration = treebind.Generation
	if err := r.Status().Update(ctx, treebind); err != nil {
		return fmt.Errorf("write the end of the pause to the status of Treebind %s/%s: %w", treebind.Namespace, treebind.Name, err)
	}
	return nil
}

// suspendedMessage is the message of the conditions that are made from the report of the agent, during a pause.
const suspendedMessage = "spec.suspend is set, so the operator does not ask the sync agent, and nothing is known of the sync"

// suspendedStatus is what the status poller says of a suspended Treebind: AgentUnreachable and everything that a report says
// of the sync are Unknown with Suspended.
func suspendedStatus(treebind *treebindv1alpha1.Treebind) (unreachable metav1.Condition, polled syncStatus) {
	polled = unknownSyncStatus(treebind, treebindv1alpha1.ReasonSuspended, suspendedMessage)
	unreachable = *polled.synced
	unreachable.Type = treebindv1alpha1.ConditionAgentUnreachable
	return unreachable, polled
}

// endPause makes the conditions that the status poller gave a Treebind during a pause what those of a new one are, that no
// report has been received yet, and says whether there was one. So a sync pod that starts slowly after a pause is not taken
// for an agent that does not answer any more. Each is Unknown since now and not since the pause began, because that time is
// the one that the alert on a Treebind that does not sync counts from while the operator has read no report (recordSync).
func endPause(treebind *treebindv1alpha1.Treebind, now time.Time) bool {
	ended := false
	for i := range treebind.Status.Conditions {
		condition := &treebind.Status.Conditions[i]
		if condition.Reason != treebindv1alpha1.ReasonSuspended || !slices.Contains(polledConditions, condition.Type) {
			continue
		}
		*condition = metav1.Condition{
			Type: condition.Type, Status: metav1.ConditionUnknown, Reason: treebindv1alpha1.ReasonAwaitingAgentReport,
			Message: awaitingReportMessage, ObservedGeneration: treebind.Generation,
			LastTransitionTime: metav1.NewTime(now.Truncate(time.Second)),
		}
		ended = true
	}
	return ended
}

// endsAPause says whether the change of a condition is the one that endPause makes. It is no news of the sync: the first
// report after the pause is.
func endsAPause(was, now *metav1.Condition) bool {
	return was != nil && was.Reason == treebindv1alpha1.ReasonSuspended && now.Reason == treebindv1alpha1.ReasonAwaitingAgentReport
}

// suspendedVolumeCondition is the VolumeReady condition of a suspended Treebind, whatever its claim is. The claim may be taken
// away and made again during the pause, as for a move to another storage class, and that is no fault to call a person for.
func suspendedVolumeCondition(generation int64) metav1.Condition {
	return metav1.Condition{
		Type:               treebindv1alpha1.ConditionVolumeReady,
		Status:             metav1.ConditionUnknown,
		Reason:             treebindv1alpha1.ReasonSuspended,
		Message:            "spec.suspend is set, so nothing is said of the claim before the pause ends",
		ObservedGeneration: generation,
	}
}
