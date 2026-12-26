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
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
)

// sidecarNotReadyReasons are the reasons of Ready for a Treebind that runs its agent in the pods of the application when it
// has no agent that runs: the ones that a volume that is not ready explains better (volumeNotReadyCondition).
var sidecarNotReadyReasons = []string{treebindv1alpha1.ReasonNoAgentPod, treebindv1alpha1.ReasonSyncPodNotReady}

// refusedClaimReasons are the reasons of VolumeReady for a claim that the operator refuses, whatever pods use it
// (volume_ready.go): a claim of ReadWriteOncePod is not one for a sidecar.
var refusedClaimReasons = []string{
	treebindv1alpha1.ReasonClaimNotFound, treebindv1alpha1.ReasonBlockVolume, treebindv1alpha1.ReasonReadOnlyClaim,
}

// namedPodsInAMessage is how many pods a message names before it says how many more there are.
const namedPodsInAMessage = 3

// sidecarPods is what a read of the pods that carry the label of a Treebind found. The pods that are Succeeded or Failed, as
// those of a Job that is done, and the ones that are being deleted, are none of them: their agent syncs nothing.
type sidecarPods struct {
	// without are the names of the pods that have no sidecar, and with those that have, sorted. running are the
	// pods that have it and whose sidecar is running, each with its address, which is how the operator calls them.
	without, with []string
	running       []corev1.Pod
}

// hasSidecar says whether the pod has the container of the sidecar.
func hasSidecar(pod *corev1.Pod) bool {
	return slices.ContainsFunc(pod.Spec.InitContainers, func(c corev1.Container) bool { return c.Name == sidecarContainerName })
}

// sidecarRuns says whether the sidecar of the pod is running and the pod has an address to call it on. A pod on the network of
// its node has the address of the node, where anything may listen, and is not called.
func sidecarRuns(pod *corev1.Pod) bool {
	if pod.Status.PodIP == "" || pod.Spec.HostNetwork {
		return false
	}
	for _, status := range pod.Status.InitContainerStatuses {
		if status.Name == sidecarContainerName {
			return status.State.Running != nil
		}
	}
	return false
}

// classifySidecarPods sorts the pods of a read by what the operator makes of each. The result is in the order of the names,
// so that the pod that is named, and the pod whose report is taken when none holds the lock, do not change from one read to
// the next.
func classifySidecarPods(pods []corev1.Pod) sidecarPods {
	sorted := slices.SortedFunc(slices.Values(pods), func(a, b corev1.Pod) int { return strings.Compare(a.Name, b.Name) })
	var found sidecarPods
	for i := range sorted {
		pod := &sorted[i]
		if pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if !hasSidecar(pod) {
			found.without = append(found.without, pod.Name)
			continue
		}
		found.with = append(found.with, pod.Name)
		if sidecarRuns(pod) {
			found.running = append(found.running, *pod)
		}
	}
	return found
}

// readSidecarPods reads the pods of the Treebind's namespace that carry its label, past the cache: the operator may list
// pods and not watch them (docs/rbac.md). A name that cannot be the value of a label labels no pod. Without a reader, as in a
// test that makes none, it finds none.
func (r *TreebindReconciler) readSidecarPods(ctx context.Context, treebind *treebindv1alpha1.Treebind) (sidecarPods, error) {
	pods, err := listSidecarPods(ctx, r.APIReader, treebind)
	if err != nil {
		return sidecarPods{}, err
	}
	return classifySidecarPods(pods), nil
}

// listSidecarPods lists the pods of the Treebind's namespace that carry its label.
func listSidecarPods(ctx context.Context, reader client.Reader, treebind *treebindv1alpha1.Treebind) ([]corev1.Pod, error) {
	if reader == nil || len(validation.IsValidLabelValue(treebind.Name)) > 0 {
		return nil, nil
	}
	var list corev1.PodList
	if err := reader.List(ctx, &list, client.InNamespace(treebind.Namespace),
		client.MatchingLabels{sidecarLabel(): treebind.Name}); err != nil {
		return nil, fmt.Errorf("list the pods that have the label %s=%s: %w", sidecarLabel(), treebind.Name, err)
	}
	return list.Items, nil
}

// sidecarReadyCondition is the Ready condition of a Treebind that runs its agent in the pods of the application, from what a
// read of them found, and Synced and the direction as for the sync pod (readyCondition). A pod without the sidecar makes it
// False even when another pod has one: the pod that has none is a pod that the sync does not cover, and cannot take over when
// the active one is gone.
//
// The sync pod is ready once its agent has made its first pull, which is what kubectl wait for Ready acts on, and a sidecar
// has no readiness of its own (R-45), so the operator reads it from the status: Ready waits for a Synced that is True for
// this generation, or for a commit that was synced. It stays as it is after that, as the readiness of the sync pod does,
// unless a step fails for a reason that waits for a person.
func sidecarReadyCondition(
	treebind *treebindv1alpha1.Treebind, found sidecarPods, synced *metav1.Condition,
) metav1.Condition {
	condition := metav1.Condition{
		Type: treebindv1alpha1.ConditionReady, Status: metav1.ConditionFalse, ObservedGeneration: treebind.Generation,
	}
	running := fmt.Sprintf("%d of %d pods run the sync container", len(found.running), len(found.with))
	why := notSynced(synced, treebind.Generation, "but")
	switch {
	case len(found.without) > 0:
		condition.Reason = treebindv1alpha1.ReasonPodsWithoutSidecar
		condition.Message = fmt.Sprintf("%s with the label %s=%s without a sync container, which a pod gets "+
			"only when it is made: restart %s", podCount(len(found.without)), sidecarLabel(), treebind.Name,
			namedPods(found.without))
	case len(found.with) == 0:
		condition.Reason = treebindv1alpha1.ReasonNoAgentPod
		condition.Message = fmt.Sprintf("No pod of the namespace that has the label %s=%s is running. The sync agent runs "+
			"as a container of such a pod", sidecarLabel(), treebind.Name)
	case len(found.running) == 0:
		condition.Reason = treebindv1alpha1.ReasonSyncPodNotReady
		condition.Message = running
	case syncFailureWaitsForPerson(synced, treebind.Spec.Sync.Direction, treebind.Generation):
		condition.Reason = treebindv1alpha1.ReasonNotSynced
		condition.Message = running + why
	case !hasSynced(treebind, synced):
		condition.Reason = treebindv1alpha1.ReasonSyncPodNotReady
		condition.Message = running + cmp.Or(why, ", and none has synced yet")
	default:
		condition.Status = metav1.ConditionTrue
		condition.Reason = treebindv1alpha1.ReasonSyncPodReady
		condition.Message = running + why
	}
	return condition
}

// hasSynced says whether the agent of the Treebind has synced once: Synced is True for the generation of the spec, or a commit
// was synced, which the status keeps whatever Synced says later.
func hasSynced(treebind *treebindv1alpha1.Treebind, synced *metav1.Condition) bool {
	if treebind.Status.LastSyncedCommit != "" {
		return true
	}
	return synced != nil && synced.Status == metav1.ConditionTrue && synced.ObservedGeneration >= treebind.Generation
}

// podCount is a count of pods in words, in the plural unless the count is one.
func podCount(count int) string {
	if count == 1 {
		return "1 pod"
	}
	return fmt.Sprintf("%d pods", count)
}

// namedPods names the first few of the pods, and says how many more there are.
func namedPods(names []string) string {
	if len(names) <= namedPodsInAMessage {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:namedPodsInAMessage], ", "), len(names)-namedPodsInAMessage)
}

// stopSyncPod scales the StatefulSet of the Treebind to no pod, when it has one, and says why in the log: a Treebind that was
// changed to sidecar mode, or that was in it while the mode did nothing and the operator made a sync pod for it, or one that is
// suspended (suspend.go). A sync pod that stays holds the writer lock of the claim, and for a claim of ReadWriteOncePod the
// claim itself, so that the pods of the application could not start. The StatefulSet and its Service stay, with no pod, and the
// end of either puts the replica back (ensureStatefulSet). It touches only a StatefulSet that the Treebind controls.
//
// A replacement for a change of the operator's own that the StatefulSet had under way is over with its pod, so its time is taken
// away, which gives its place back to the others before that time is past (replacement.go).
func (r *TreebindReconciler) stopSyncPod(ctx context.Context, treebind *treebindv1alpha1.Treebind, why string) error {
	key := client.ObjectKey{Namespace: treebind.Namespace, Name: syncName(treebind)}
	statefulSet := &appsv1.StatefulSet{}
	if err := r.Get(ctx, key, statefulSet); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("get StatefulSet %s: %w", key, err)
	}
	if !metav1.IsControlledBy(statefulSet, treebind) || (statefulSet.Spec.Replicas != nil && *statefulSet.Spec.Replicas == 0) {
		return nil
	}
	statefulSet.Spec.Replicas = new(int32(0))
	delete(statefulSet.Annotations, replacingUntilAnnotation)
	if err := r.Update(ctx, statefulSet); err != nil {
		return fmt.Errorf("scale StatefulSet %s to no pod: %w", key, err)
	}
	logf.FromContext(ctx).Info("Stopped the sync pod: "+why, "statefulSet", key.Name)
	return nil
}
