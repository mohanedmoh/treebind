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

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
)

// The VolumeReady condition says whether the volume can hold a checkout safely (docs/adr/0057). The reconcile of the spec
// owns it and writes it in the same write as Ready, from two things: the claim, which it reads at every pass, and Synced,
// which the status poller writes from the agent's report. The checks of the volume are steps of the sync like the others
// (docs/adr/0037), so a check that failed is Synced False with its reason, and a write of Synced asks for a pass of the
// reconcile, as for Ready.

// keepSyncObjectsOfRefusedClaim says whether the operator keeps, and goes on updating, the sync objects that are there
// when it refuses the claim of a Treebind, as for a Treebind that synced before this release refused its claim. It is the
// default that docs/adr/0057 chose so that an upgrade does not stop a sync that runs: VolumeReady is False and says so,
// and an event warns. Without it the operator would leave them as they are, and make none once they are gone.
const keepSyncObjectsOfRefusedClaim = true

// claimVerdict is what one read of the claim of a Treebind found.
type claimVerdict struct {
	// name is spec.target.claimName.
	name string
	// read says that the claim was asked for. A reconciler without a reader, as a test makes, asks for none.
	read bool
	// found says that the claim is there, modes are the access modes that it asks for, and block says that it asks for
	// volumeMode Block.
	found bool
	modes []corev1.PersistentVolumeAccessMode
	block bool
	// storageClassName is the storage class that the claim names, nil when it names none, and capacity the size of the
	// volume that it is bound to, nil while it is not Bound. They are for status.volume.
	storageClassName *string
	capacity         *resource.Quantity
	// phase is the phase of the claim, and volumeName the PersistentVolume that it names. They are for the read of the
	// driver of the volume (volume_driver.go).
	phase      corev1.PersistentVolumeClaimPhase
	volumeName string
	// err is the failure of the read, but for a claim that is not there.
	err error
	// sidecar says that the Treebind runs its agent in the pods of the application, which share a claim of
	// ReadWriteOncePod by being the one pod that uses it.
	sidecar bool
}

// readClaim reads the claim of the Treebind, for its access modes, its volume mode and status.volume. The claim is read
// from the API server and not from the cache, so that the operator needs only get on claims and no watch of every claim
// (docs/rbac.md). The access modes and the volume mode of a claim cannot be changed, so a pass later than the change
// only matters for a claim that was made after its Treebind, or deleted and made again: Ready is not True then, and
// such a pass is asked for again after about syncPodRecheck. The size of the volume changes when the claim is bound or
// resized, and status.volume shows it at the next pass.
func (r *TreebindReconciler) readClaim(ctx context.Context, treebind *treebindv1alpha1.Treebind) claimVerdict {
	verdict := claimVerdict{name: treebind.Spec.Target.ClaimName, sidecar: sidecarMode(treebind)}
	if r.APIReader == nil {
		return verdict
	}
	verdict.read = true
	key := client.ObjectKey{Namespace: treebind.Namespace, Name: verdict.name}
	claim := &corev1.PersistentVolumeClaim{}
	if err := r.APIReader.Get(ctx, key, claim); err != nil {
		if !apierrors.IsNotFound(err) {
			verdict.err = fmt.Errorf("get PersistentVolumeClaim %s: %w", key, err)
		}
		return verdict
	}
	verdict.found, verdict.modes = true, claim.Spec.AccessModes
	verdict.phase, verdict.volumeName = claim.Status.Phase, claim.Spec.VolumeName
	verdict.block = claim.Spec.VolumeMode != nil && *claim.Spec.VolumeMode == corev1.PersistentVolumeBlock
	if claim.Spec.StorageClassName != nil {
		verdict.storageClassName = new(*claim.Spec.StorageClassName)
	}
	// A claim whose volume is lost keeps the size that it had, which is not the size of a volume any more.
	if capacity, known := claim.Status.Capacity[corev1.ResourceStorage]; known && claim.Status.Phase == corev1.ClaimBound {
		capacity = capacity.DeepCopy()
		verdict.capacity = &capacity
	}
	return verdict
}

// volumeStatus returns status.volume as the read of the claim found it, and whether the read says anything of it: a
// claim that was not read, as without a reader, or that could not be read leaves status.volume as it was, so that a
// failure of a moment does not take away what was found. A claim that is not there has none. Kubernetes takes a claim
// that lists an access mode twice, and status.volume lists each once.
func (c claimVerdict) volumeStatus() (volume *treebindv1alpha1.VolumeStatus, known bool) {
	switch {
	case !c.read || c.err != nil:
		return nil, false
	case !c.found:
		return nil, true
	}
	var modes []corev1.PersistentVolumeAccessMode
	for _, mode := range c.modes {
		if !slices.Contains(modes, mode) {
			modes = append(modes, mode)
		}
	}
	return &treebindv1alpha1.VolumeStatus{
		AccessModes: modes, StorageClassName: c.storageClassName, Capacity: c.capacity,
	}, true
}

// setVolumeStatus sets status.volume from the read of the claim and of the driver of its volume, and says whether it
// changed. A read of the driver that says nothing keeps the driver that status.volume had. fsType, scanInterval and
// fileEvents are kept, since the status poller writes them from the report of the sync agent (docs/adr/0066, 0079), but not
// for a claim that is Pending or of volumeMode Block: no sync pod has a file system of such a claim mounted, so the type is of a claim that it replaced. A
// size is compared by its value and not by how it is written, so that a pass that finds the claim as it was writes
// nothing.
func setVolumeStatus(status *treebindv1alpha1.TreebindStatus, claim claimVerdict, driver driverVerdict) bool {
	volume, known := claim.volumeStatus()
	if !known {
		return false
	}
	if volume != nil {
		volume.Driver = driver.name
		if status.Volume != nil {
			if claim.phase != corev1.ClaimPending && !claim.block {
				volume.FSType = status.Volume.FSType
				volume.ScanInterval, volume.FileEvents = status.Volume.ScanInterval, status.Volume.FileEvents
			}
			if !driver.known {
				volume.Driver = status.Volume.Driver
			}
		}
	}
	if equality.Semantic.DeepEqual(volume, status.Volume) {
		return false
	}
	status.Volume = volume
	return true
}

// refusal returns the reason and the message of VolumeReady False for a claim that the operator refuses, and an empty
// reason for one that it does not refuse, or that it could not read or did not ask for: a claim that is not there, one
// of volumeMode Block, which the kubelet does not mount as a directory, one that asks only for ReadOnlyMany, which the
// agent cannot write to, and one that asks for ReadWriteOncePod, which the sync pod and the application cannot both use.
// Kubernetes takes ReadWriteOncePod with no other access mode. The volume mode comes before the access modes: whatever
// they are, no sync pod can use such a claim.
func (c claimVerdict) refusal() (reason, message string) {
	switch {
	case !c.read || c.err != nil:
		return "", ""
	case !c.found:
		return treebindv1alpha1.ReasonClaimNotFound, fmt.Sprintf("The claim %s is not there. The operator makes the "+
			"sync pod once it is, and looks again about every %d seconds", c.name, int(syncPodRecheck.Seconds()))
	case c.block:
		return treebindv1alpha1.ReasonBlockVolume, fmt.Sprintf("The claim %s asks for volumeMode Block, a raw device "+
			"with no file system, and the sync agent works on the files of a directory. Use a claim of volumeMode "+
			"Filesystem, the default", c.name)
	case slices.Contains(c.modes, corev1.ReadWriteOncePod) && !c.sidecar:
		return treebindv1alpha1.ReasonReadWriteOncePodClaim, fmt.Sprintf("The claim %s asks for the access mode "+
			"ReadWriteOncePod, which lets only one pod use it, so the sync pod and the application cannot both. Use a "+
			"claim that asks for ReadWriteOnce or ReadWriteMany, or run the sync container in the pod of the "+
			"application with spec.placement.mode sidecar", c.name)
	case len(c.modes) > 0 && !slices.Contains(c.modes, corev1.ReadWriteOnce) &&
		!slices.Contains(c.modes, corev1.ReadWriteMany) && !slices.Contains(c.modes, corev1.ReadWriteOncePod):
		return treebindv1alpha1.ReasonReadOnlyClaim, fmt.Sprintf("The claim %s asks only for the access mode "+
			"ReadOnlyMany, and the sync agent writes to the volume. Use a claim that asks for ReadWriteOnce or "+
			"ReadWriteMany", c.name)
	}
	return "", ""
}

// volumeReasons are the reasons of a step of the sync that VolumeReady takes as False: those of the checks of the
// volume, which package preflight gives, whichever step failed with one. A test holds them to that package.
var volumeReasons = map[string]bool{
	treebindv1alpha1.ReasonMountPathInvalid:  true,
	treebindv1alpha1.ReasonNotMounted:        true,
	treebindv1alpha1.ReasonObjectStoreVolume: true,
	treebindv1alpha1.ReasonNotWritable:       true,
	treebindv1alpha1.ReasonReadOnlyVolume:    true,
	treebindv1alpha1.ReasonWriteFailed:       true,
	treebindv1alpha1.ReasonInsufficientSpace: true,
	treebindv1alpha1.ReasonGitDirUnsafe:      true,
	treebindv1alpha1.ReasonNoExclusiveCreate: true,
	treebindv1alpha1.ReasonNoAtomicRename:    true,
	treebindv1alpha1.ReasonTimedOut:          true,
}

// The messages of VolumeReady that do not depend on the claim or a reason.
const (
	volumeCheckedMessage = "The claim lets the sync pod write to it, the sync agent's checks of the volume passed, and " +
		"no step of the sync has failed for a cause of the volume since it started"
	volumeFailedPhrase   = "A step of the sync failed for a cause of the volume"
	volumePendingMessage = "The sync agent has not got past its checks of the volume since it started, or it has and " +
		"no later step has passed or failed yet"
	volumeSyncFailedMessage = "A step of the sync failed with a reason that this release of the operator does not " +
		"define, so it cannot tell whether the volume is the cause. The log of the sync pod says more"
	volumeAwaitingMessage = "No report of the sync agent on the volume under this spec has been received yet"
	// keptBlockSentence takes the place of keptSentence for a claim of volumeMode Block, on which no sync pod ever started.
	keptBlockSentence = "The sync objects that are there are kept, and their sync pod cannot start on such a claim: " +
		"delete the StatefulSet of the Treebind, or the Treebind, once the claim is replaced"
	keptSentence = "The sync objects that are there are kept and updated, so that an upgrade does not stop a " +
		"sync that runs; once they are gone, none is made"
)

// volumeReadyOf is the VolumeReady condition of the Treebind: volumeReadyCondition, or, while it is suspended, that nothing is
// said of the volume.
func volumeReadyOf(treebind *treebindv1alpha1.Treebind, claim claimVerdict, kept bool, synced *metav1.Condition) metav1.Condition {
	if suspended(treebind) {
		return suspendedVolumeCondition(treebind.Generation)
	}
	return volumeReadyCondition(claim, kept, synced, treebind.Generation)
}

// volumeReadyCondition is the VolumeReady condition of a Treebind of the generation, from the claim, whether its sync
// objects are kept although the claim is refused, and Synced, which is nil while it is absent. The claim comes first:
// a claim that is refused is False whatever Synced says, and one that could not be read is Unknown. Then Synced, of the
// current generation: False with a reason of the volume is False with it, False with another reason that this release
// defines and True are True, because the agent has gone past its checks of the volume to a later step, and Unknown, or
// False with SyncFailed, is Unknown. A Synced of an older generation says nothing of this spec. Every message is made of
// fixed sentences and the name of the claim, which the spec gives, and holds nothing that the agent wrote.
func volumeReadyCondition(
	claim claimVerdict, kept bool, synced *metav1.Condition, generation int64,
) metav1.Condition {
	condition := metav1.Condition{Type: treebindv1alpha1.ConditionVolumeReady, ObservedGeneration: generation}
	set := func(status metav1.ConditionStatus, reason, message string) metav1.Condition {
		condition.Status, condition.Reason, condition.Message = status, reason, message
		return condition
	}
	if reason, message := claim.refusal(); reason != "" {
		switch {
		case kept && reason == treebindv1alpha1.ReasonBlockVolume:
			message += ". " + keptBlockSentence
		case kept:
			message += ". " + keptSentence
		}
		return set(metav1.ConditionFalse, reason, message)
	}
	if claim.err != nil {
		return set(metav1.ConditionUnknown, treebindv1alpha1.ReasonClaimUnreadable, fmt.Sprintf("The operator could not "+
			"read the claim %s to look at its access modes and its volume mode, and tries again. Its log says why",
			claim.name))
	}
	if synced == nil || synced.ObservedGeneration < generation {
		return set(metav1.ConditionUnknown, treebindv1alpha1.ReasonAwaitingAgentReport, volumeAwaitingMessage)
	}
	switch synced.Status {
	case metav1.ConditionTrue:
		return set(metav1.ConditionTrue, treebindv1alpha1.ReasonVolumeChecked, volumeCheckedMessage)
	case metav1.ConditionFalse:
		switch {
		case volumeReasons[synced.Reason]:
			return set(metav1.ConditionFalse, synced.Reason, volumeFailedPhrase+": "+failedStepReasons[synced.Reason]+
				". "+readMoreSentence)
		case synced.Reason == treebindv1alpha1.ReasonSyncFailed:
			return set(metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncFailed, volumeSyncFailedMessage)
		}
		return set(metav1.ConditionTrue, treebindv1alpha1.ReasonVolumeChecked, volumeCheckedMessage)
	}
	if synced.Reason == treebindv1alpha1.ReasonSyncPending {
		return set(metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncPending, volumePendingMessage)
	}
	// AwaitingAgentReport, AgentUnreachable and AgentOutdated, whose messages are the operator's own fixed sentences.
	return set(metav1.ConditionUnknown, synced.Reason, synced.Message)
}

// volumeNotReadyCondition is the Ready condition of a sync pod that is not ready while VolumeReady is False, which says
// why better than the pod: the agent refused the volume, or the claim is one that the sync pod cannot use.
func volumeNotReadyCondition(ready, volume metav1.Condition) metav1.Condition {
	ready.Reason = treebindv1alpha1.ReasonVolumeNotReady
	ready.Message = fmt.Sprintf("%s, and VolumeReady is False: %s", ready.Message, volume.Reason)
	return ready
}

// refusedReadyCondition is the Ready condition of a Treebind that has no sync pod, because the operator refuses its
// claim.
func refusedReadyCondition(volume metav1.Condition, generation int64) metav1.Condition {
	return metav1.Condition{
		Type:               treebindv1alpha1.ConditionReady,
		Status:             metav1.ConditionFalse,
		Reason:             treebindv1alpha1.ReasonVolumeNotReady,
		Message:            "No sync pod is made while VolumeReady is False: " + volume.Reason,
		ObservedGeneration: generation,
	}
}

// keepsSyncObjects says whether the sync objects of a Treebind whose claim the operator refuses are kept: the StatefulSet
// is there, by the cache, and keepSyncObjectsOfRefusedClaim holds.
func (r *TreebindReconciler) keepsSyncObjects(ctx context.Context, treebind *treebindv1alpha1.Treebind) (bool, error) {
	if !keepSyncObjectsOfRefusedClaim {
		return false, nil
	}
	key := client.ObjectKey{Namespace: treebind.Namespace, Name: syncName(treebind)}
	if err := r.Get(ctx, key, &appsv1.StatefulSet{}); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("get StatefulSet %s: %w", key, err)
	}
	return true, nil
}

// volumeEventsOf returns the event of the change of VolumeReady from the conditions before a pass to the ones after it,
// or none: a Warning when it turns False or to another reason while False, and a Normal event when it turns True, as Synced
// does after every start of the sync pod (docs/adr/0038). That it is Unknown is no news: every start makes it so, and that
// it is True where it was not there is no news either.
func volumeEventsOf(before, after []metav1.Condition) []syncEvent {
	now := meta.FindStatusCondition(after, treebindv1alpha1.ConditionVolumeReady)
	if now == nil || now.Status == metav1.ConditionUnknown {
		return nil
	}
	was := meta.FindStatusCondition(before, treebindv1alpha1.ConditionVolumeReady)
	if was != nil && was.Status == now.Status && was.Reason == now.Reason {
		return nil
	}
	// No condition before is a Treebind that this operator has not looked at yet, as after the upgrade of the operator:
	// that its volume is fine is no news. That it is not is.
	if was == nil && now.Status == metav1.ConditionTrue {
		return nil
	}
	return []syncEvent{{
		eventType: eventTypeOf(*now),
		condition: treebindv1alpha1.ConditionVolumeReady,
		status:    now.Status,
		reason:    now.Reason,
		note:      treebindv1alpha1.ConditionVolumeReady + " is " + string(now.Status) + ": " + now.Message,
	}}
}

// recordVolumeEvents records the event of the change of VolumeReady that a pass wrote, from the conditions before it, and
// counts it as the status poller counts the changes of the conditions that it writes (docs/adr/0038). It is called once
// the status is stored, so that a write that lost a conflict records none, and the pass that writes the change does.
func (r *TreebindReconciler) recordVolumeEvents(treebind *treebindv1alpha1.Treebind, before []metav1.Condition) {
	for _, change := range volumeEventsOf(before, treebind.Status.Conditions) {
		if r.Recorder != nil {
			// The note is text of its own and not a format.
			r.Recorder.Eventf(treebind, nil, change.eventType, change.reason, change.condition, "%s", change.note)
		}
		r.Metrics.recordOutcomeChange(treebind, change)
	}
}
