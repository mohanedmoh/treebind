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
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// The sync pod follows the application to another node (FR-26, R-4, docs/adr/0047). The affinity of appSelector holds only
// when the scheduler places the sync pod (placement.go), so a sync pod that stays keeps a volume that one node mounts on
// its node, and an application pod on another node cannot mount it. The operator then deletes the sync pod, gently and
// by its UID, and the StatefulSet makes a new one, which the affinity puts beside the application. It never sets a node
// and never forces a delete.
//
// What decides is read from the API server at each pass, and nothing is kept between passes: an operator that restarts,
// or another replica that takes the lead, decides the same from the same pods. The waits compare the times on the pods,
// which the API server and the scheduler write, with the clock of the operator, so they are as right as those clocks
// agree.
//
// A pass that fails, or a spec that the operator refuses (an http address, user 0), does not get here, and a pass after
// a claim that cannot be read for now comes after the growing delay of a failed pass: the sync pod does not follow the
// application meanwhile (docs/adr/0047).

const (
	// ReasonSyncPodFollowsApplication is the reason of the event that the operator records on a Treebind when it deleted
	// its sync pod so that the replacement runs beside the application.
	ReasonSyncPodFollowsApplication = "SyncPodFollowsApplication"
	// followAction is the action of that event.
	followAction = "DeleteSyncPod"

	// followSettle is how long a pod of the application has been on its node, by its PodScheduled condition, before the
	// sync pod follows it there. A pod that was just placed may be one of several steps of a rollout.
	followSettle = 30 * time.Second
	// followMinLife is how long a sync pod has been there, by its creation, before it is deleted to follow the
	// application. It bounds how often the pod is replaced to once in that time, whatever the application does: each
	// replacement is a new pod with a new creation time.
	followMinLife = 2 * time.Minute
	// followRecheck is about how soon a pass is asked for again for a Treebind whose sync pod has the affinity. Nothing
	// watches the pods of the application, so no event starts a pass when it moves.
	followRecheck = 30 * time.Second
)

// followDecision is what decideFollow found.
type followDecision struct {
	// move says to delete the sync pod.
	move bool
	// nodes are the nodes, sorted, of the pods of the application that the sync pod would follow.
	nodes []string
	// after is how long until the sync pod may be one to move, when it is not yet: it is younger than followMinLife, or
	// the pods of the application elsewhere have not been there for followSettle. It is zero otherwise.
	after time.Duration
}

// syncPodMayFollow says whether the sync pod is one that a delete moves, and when it is too young, for how much longer:
// it has the affinity to the application, has a node, is neither ending nor ended, and its node is not known to be not
// ready. A delete does not end a pod on a node that does not answer, and forcing one is not the operator's to do (#121).
func syncPodMayFollow(pod *corev1.Pod, now time.Time) (bool, time.Duration) {
	if !hasRequiredPodAffinity(pod.Spec.Affinity) || pod.Spec.NodeName == "" || pod.DeletionTimestamp != nil ||
		finished(pod) || onNodeThatIsNotReady(pod) {
		return false, 0
	}
	if age := now.Sub(pod.CreationTimestamp.Time); age < followMinLife {
		return true, followMinLife - age
	}
	return true, 0
}

// decideFollow says whether deleting the sync pod moves it to the application, from the pods that the selector of the
// affinity selects. A pod on the node of the sync pod that has not finished, terminating or not, keeps it there: the
// replacement could be placed there again, and the volume stays on that node while the pod mounts it. It is so in a
// rolling update, which runs the old pod until the new one is ready. Otherwise the sync pod follows the pods that have
// been on another node for followSettle and are not terminating. A pod without a node is not followed: the scheduler
// has not placed it, for a cause that the sync pod is not, but for a claim of ReadWriteOncePod, and then a new sync pod
// would only take the claim again.
func decideFollow(syncPod *corev1.Pod, appPods []corev1.Pod, now time.Time) followDecision {
	may, tooYoung := syncPodMayFollow(syncPod, now)
	if !may {
		return followDecision{}
	}
	var nodes []string
	var settling time.Duration
	for i := range appPods {
		pod := &appPods[i]
		if pod.Labels[managedByLabel] == managedByOperator || finished(pod) || pod.Spec.NodeName == "" {
			continue
		}
		if pod.Spec.NodeName == syncPod.Spec.NodeName {
			return followDecision{}
		}
		if pod.DeletionTimestamp != nil {
			continue
		}
		if wait := followSettle - now.Sub(scheduledAt(pod)); wait > 0 {
			if settling == 0 || wait < settling {
				settling = wait
			}
			continue
		}
		if !slices.Contains(nodes, pod.Spec.NodeName) {
			nodes = append(nodes, pod.Spec.NodeName)
		}
	}
	slices.Sort(nodes)
	switch {
	case len(nodes) > 0 && tooYoung > 0:
		return followDecision{after: tooYoung}
	case len(nodes) > 0:
		return followDecision{move: true, nodes: nodes}
	case settling > 0:
		return followDecision{after: max(settling, tooYoung)}
	}
	return followDecision{}
}

// finished says whether a pod has ended for good. Its containers no longer run, the kubelet has unmounted its volumes,
// and the scheduler does not count it for affinity. An evicted pod is one.
func finished(pod *corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

// scheduledAt is when the scheduler placed the pod, by its PodScheduled condition, and its creation for a pod without
// one, as a pod that was given a node by whoever made it.
func scheduledAt(pod *corev1.Pod) time.Time {
	if scheduled := podCondition(pod, corev1.PodScheduled); scheduled != nil && scheduled.Status == corev1.ConditionTrue &&
		!scheduled.LastTransitionTime.IsZero() {
		return scheduled.LastTransitionTime.Time
	}
	return pod.CreationTimestamp.Time
}

// eventNoteLimit is the most bytes that events.k8s.io takes in the note of an event: a longer one is refused, and the
// event is lost.
const eventNoteLimit = 1024

// followNote is the note of the event of a sync pod on the node that was deleted to follow the application to the nodes.
// It names as many of the nodes as fit in eventNoteLimit, and how many more there are.
func followNote(pod, node string, nodes []string) string {
	note := ""
	for shown := len(nodes); shown >= 0; shown-- {
		where := strings.Join(nodes[:shown], ", ")
		switch more := len(nodes) - shown; {
		case more > 0 && shown > 0:
			where = fmt.Sprintf("%s and %d more", where, more)
		case more > 0:
			where = fmt.Sprintf("%d nodes", more)
		}
		note = fmt.Sprintf("Deleted the sync pod %s on the node %s, where no pod that spec.placement.appSelector selects "+
			"runs, so that its replacement runs beside the application on %s and the volume can move there",
			pod, node, where)
		if len(note) <= eventNoteLimit {
			return note
		}
	}
	return note
}

// followsTheApplication says whether the sync pod of the Treebind may have to follow its application: it has an
// appSelector, and the template of the StatefulSet has the affinity that it gives on a claim that one node mounts. For
// any other Treebind the operator reads no pod for it.
func followsTheApplication(treebind *treebindv1alpha1.Treebind, statefulSet *appsv1.StatefulSet) bool {
	return treebind.Spec.Placement.AppSelector != nil && statefulSet != nil &&
		hasRequiredPodAffinity(statefulSet.Spec.Template.Spec.Affinity)
}

// followTheApplication deletes the sync pod of a Treebind whose sync pod follows its application when decideFollow says
// to, and records an event on the Treebind. It returns how soon a pass should look again: about followRecheck, or
// sooner when the pod may be one to move before then. It gets the sync pod, and lists the pods of the application only
// when the sync pod is one that may move, both from the API server. A read or a delete that fails is logged and
// changes nothing: Ready is about the sync, which runs on, and the next pass tries again.
func (r *TreebindReconciler) followTheApplication(
	ctx context.Context, treebind *treebindv1alpha1.Treebind, statefulSet *appsv1.StatefulSet,
) time.Duration {
	recheck := jittered(followRecheck)
	if r.APIReader == nil {
		return recheck
	}
	log := logf.FromContext(ctx)
	pod := &corev1.Pod{}
	key := client.ObjectKey{Namespace: statefulSet.Namespace, Name: statefulSet.Name + "-0"}
	if err := r.APIReader.Get(ctx, key, pod); err != nil {
		if !apierrors.IsNotFound(err) && ctx.Err() == nil {
			log.Error(err, "Could not read the sync pod to see whether it has to follow the application", "pod", key.Name)
		}
		return recheck
	}
	// A pod of that name that the StatefulSet does not control is not the sync pod, whatever its labels and its affinity,
	// and is never deleted.
	if !metav1.IsControlledBy(pod, statefulSet) {
		return recheck
	}
	now := r.clock()
	may, tooYoung := syncPodMayFollow(pod, now)
	if !may {
		return recheck
	}
	if tooYoung > 0 {
		return min(recheck, tooYoung)
	}

	// The pods that the replacement will be placed beside are the ones that the template selects, which a pod of an older
	// revision may not: the StatefulSet replaces such a pod by itself.
	term := statefulSet.Spec.Template.Spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution[0]
	selector, err := metav1.LabelSelectorAsSelector(term.LabelSelector)
	if err != nil {
		log.Error(err, "Could not read the affinity of the sync pod", "statefulSet", statefulSet.Name)
		return recheck
	}
	appPods := &corev1.PodList{}
	if err := r.APIReader.List(ctx, appPods, client.InNamespace(pod.Namespace),
		client.MatchingLabelsSelector{Selector: selector},
		client.MatchingFieldsSelector{Selector: fields.AndSelectors(
			fields.OneTermNotEqualSelector("status.phase", string(corev1.PodSucceeded)),
			fields.OneTermNotEqualSelector("status.phase", string(corev1.PodFailed)),
		)},
	); err != nil {
		if ctx.Err() == nil {
			log.Error(err, "Could not list the pods of the application to see whether the sync pod has to follow them",
				"selector", selector.String())
		}
		return recheck
	}

	decision := decideFollow(pod, appPods.Items, now)
	if !decision.move {
		if decision.after > 0 {
			return min(recheck, decision.after)
		}
		return recheck
	}
	// The UID makes the delete one of this pod and of no newer one of the same name, which the StatefulSet may have made
	// since the read. The grace period is the pod's own: the agent is told to stop and finishes the update that it applies
	// (docs/adr/0028).
	uid := pod.UID
	if err := r.Delete(ctx, pod, client.Preconditions{UID: &uid}); err != nil {
		if !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) && ctx.Err() == nil {
			log.Error(err, "Could not delete the sync pod to follow the application", "pod", key.Name)
		}
		return recheck
	}
	note := followNote(pod.Name, pod.Spec.NodeName, decision.nodes)
	log.Info("Deleted the sync pod to follow the application", "pod", pod.Name, "node", pod.Spec.NodeName,
		"applicationNodes", decision.nodes)
	if r.Recorder != nil {
		r.Recorder.Eventf(treebind, pod, corev1.EventTypeNormal, ReasonSyncPodFollowsApplication, followAction, "%s", note)
	}
	return recheck
}
