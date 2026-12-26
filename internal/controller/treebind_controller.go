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
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/source"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
)

// TreebindReconciler reconciles a Treebind object
type TreebindReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// AgentImage is the image of the sync container.
	AgentImage string
	// AgentArbitraryUserID gives every sync pod the passwd file of the user that it runs
	// as, so that it runs under any user ID (docs/adr/0042).
	AgentArbitraryUserID bool
	// GitHubAppHosts are the hosts, besides github.com and the ones under ghe.com, that a Treebind may use a GitHub App with, as
	// githubapp.ParseHosts gives them: the setting AGENT_GITHUB_APP_HOSTS of the operator (docs/adr/0081). A reconciler without any
	// allows GitHub's own hosts only.
	GitHubAppHosts []string
	// AgentMaxUnavailable is the most sync pods that are replaced at a time for a change of the pod template that the
	// spec of a Treebind did not make, such as a new agent image (replacement.go, docs/adr/0060). A reconciler without it,
	// as a test makes, replaces every sync pod at once, as the operators before it did.
	AgentMaxUnavailable int
	// StatusIssuer is the issuer of the cluster's service account tokens, and
	// StatusSubject the operator's own service account, as the sub claim names it
	// (system:serviceaccount:<namespace>:<name>). The agent accepts only a token
	// that carries them (docs/adr/0011).
	StatusIssuer, StatusSubject string
	// StatusKeys puts the cluster's public signing keys where the agents read them.
	StatusKeys *StatusKeyPublisher
	// Metrics holds the metrics of the Treebinds, which the status poller shares. The reconcile records in it the
	// conditions that it owns, Ready and SpecSupported (metrics.go).
	Metrics *Metrics
	// APIReader reads the sync pod, the pods of the application and the claim from the API server and not from the
	// cache, so that the operator watches none of them (docs/rbac.md). The reconcile gets the sync pod while it is not
	// ready, to say whether the scheduler cannot place it, its node is not ready or its container was killed for
	// memory; and, for a Treebind whose sync pod has the affinity of appSelector, at every pass, ready or not, with a
	// list of the pods that the affinity selects, to see whether it has to follow the application (follow.go). It gets
	// the claim of every Treebind at every pass, for its access modes and status.volume (volume_ready.go), and, for the
	// driver in status.volume, the PersistentVolume of a claim that is bound or the StorageClass of one that is not,
	// which it remembers (volume_driver.go). SetupWithManager requires it, and a reconciler without one, as a test
	// makes, reads none of them.
	APIReader client.Reader
	// Recorder records an event on the Treebind when the operator deletes its sync pod so that it follows the application
	// to another node (follow.go), and when VolumeReady turns False or back to True (volume_ready.go). A reconciler
	// without one records none.
	Recorder events.EventRecorder

	// now is time.Now unless a test replaces it.
	now func() time.Time
	// gate is what the process remembers of the replacements for a change of the operator's own (replacement.go).
	gate replacementGate
	// drivers is what the process remembers of the drivers of volumes, for status.volume (volume_driver.go).
	drivers volumeDrivers
	// wakeups asks for passes of Treebinds that wait, when a pass of another one frees or leaves a place (replacement.go).
	// SetupWithManager makes it; a reconciler without it, as a test makes, wakes none this way.
	wakeups chan event.GenericEvent
}

// agentSettings is what the sync pods are given beside the spec of a Treebind.
func (r *TreebindReconciler) agentSettings() agentSettings {
	return agentSettings{
		Image: r.AgentImage, StatusIssuer: r.StatusIssuer, StatusSubject: r.StatusSubject,
		ArbitraryUserID: r.AgentArbitraryUserID,
	}
}

func (r *TreebindReconciler) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// What the operator may do is what its code does and no more (NFR-5): it reads Treebinds and writes their
// status, and it creates and updates the StatefulSet and the Service that a Treebind owns, which the garbage
// collector deletes with it. The finalizers verb is for the owner reference of what it creates, which sets
// blockOwnerDeletion. It gets the sync pod by its name, to say why the pod is not ready, or whether that of a suspended
// Treebind is gone, for which it also lists the pods with the label of the Treebind (suspend.go). For a Treebind whose sync pod
// has the affinity of appSelector it gets the sync pod, lists the pods that the affinity selects in the namespace, and
// deletes the sync pod when the application has moved to another node (follow.go); it watches no pod. It gets the claim
// of every Treebind by its name, for its access modes and status.volume (volume_ready.go). It gets a PersistentVolume
// or a StorageClass by its name, for the driver in status.volume, only with the optional role of
// config/components/volume-read, which no marker here names, so that the manager role does not grant it
// (volume_driver.go). The ConfigMap of the keys is in statuskeys.go. rbac_exact_test.go holds each list.
// +kubebuilder:rbac:groups=treebind.example.org,resources=treebinds,verbs=get;list;watch
// +kubebuilder:rbac:groups=treebind.example.org,resources=treebinds/status,verbs=update
// +kubebuilder:rbac:groups=treebind.example.org,resources=treebinds/finalizers,verbs=update
// +kubebuilder:rbac:groups=apps,resources=statefulsets,verbs=get;list;watch;create;update
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;delete
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get

// awaitingReportMessage is the message of the Synced and Conflict conditions
// until the sync agent's first report arrives.
const awaitingReportMessage = "No report from the sync agent has been received yet"

// Reconcile keeps the headless Service, the one-replica StatefulSet and the
// ConfigMap of keys that run the sync agent of a Treebind, and reports in the
// Ready condition whether the sync pod is ready and the volume is not known to be
// out of sync. It also reports in the SpecSupported condition which fields of the
// spec are accepted but not implemented yet. It adds the Synced, Conflict and
// AgentUnreachable conditions as Unknown the first time it sees a Treebind and
// never changes them afterwards: the status poller owns them. It takes HookFailed away from one that asks for no call any
// more (hook_failed.go). It writes the status only when a
// condition, status.volume or the observed generation changed, so the status update it makes does
// not trigger a reconcile that writes again.
//
// It writes VolumeReady from the claim, which it reads at every pass, and from Synced, and as Unknown during a pause. A
// Treebind whose claim it refuses, one that is not there, is of volumeMode Block, asks only for ReadOnlyMany or asks for ReadWriteOncePod, gets no sync
// objects, and Ready is False with VolumeNotReady; the sync objects that are there are kept, so that an upgrade does
// not stop a sync that runs (docs/adr/0057). It describes the claim in status.volume in the same write, and a read of
// the claim that fails leaves that as it was (docs/adr/0064). It names the driver of the volume there too, when it may
// read the PersistentVolume or the StorageClass (docs/adr/0065).
//
// A Treebind in sidecar mode gets none either: its agent is a container of the pods of the application, and the operator
// stops a sync pod that an earlier mode made. Ready says whether such pods are there and run the container
// (sidecar_pods.go), and the status poller reads the report of the one that holds the writer lock (sidecar_poll.go).
//
// A suspended Treebind has no sync pod, and the operator does nothing else with its sync objects: Ready is False with
// Suspending until nothing of Treebind can write to the claim and with Suspended from then on, whatever else is wrong with its
// spec or its claim (suspend.go). It is said to be free no longer before the pod is started again.
//
// A Treebind whose repository address has the scheme http gets no sync objects, because the agent refuses it at
// start: Ready is False with the reason UnsupportedRepositoryScheme, and no error is returned, since only a change of
// the spec puts it right.
//
// When it cannot create or update the sync objects it still writes the status,
// with Ready False and the reason ReconcileFailed, and then returns the error so
// that the request is retried. An error that a retry makes go away is the
// exception, because reporting it would only make Ready flap.
//
// A claim that cannot be read for now, of a Treebind whose StatefulSet is there, is not a failure
// of that kind: the StatefulSet keeps its affinity, Ready is computed as always and the error is returned after the
// status is written (ensureStatefulSet).
//
// It puts the cluster's public signing keys in a ConfigMap for the sync agent
// before it creates the StatefulSet, so that a new pod finds the file when the
// kubelet mounts the volume instead of waiting for it to appear. A failure to do
// that does not change Ready and does not stop the sync objects: the sync does not
// need the keys, only the operator's reading of the agent does, and Ready is about
// the sync. The failure is logged and the pass is asked for again after about
// statusKeysRetry. A pass that succeeds is asked for again after about
// statusKeysRefresh, because the keys can change with nothing in the cluster to
// say so, and after about syncPodRecheck while no sync pod is ready.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.25.0/pkg/reconcile
func (r *TreebindReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	treebind := &treebindv1alpha1.Treebind{}
	if err := r.Get(ctx, req.NamespacedName, treebind); err != nil {
		if apierrors.IsNotFound(err) {
			r.Metrics.forget(req.NamespacedName)
			r.gate.stopWaiting(req.NamespacedName)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("get Treebind %s: %w", req.NamespacedName, err)
	}

	// Foreground deletion keeps the Treebind while the garbage collector removes
	// the sync objects. Recreating them here would fight the collector.
	if !treebind.DeletionTimestamp.IsZero() {
		r.Metrics.forget(req.NamespacedName)
		r.gate.stopWaiting(req.NamespacedName)
		return ctrl.Result{}, nil
	}

	// The conditions as they were, for the event of a change of VolumeReady. Setting a condition changes the slice in place.
	before := slices.Clone(treebind.Status.Conditions)
	fields := unimplementedFields(&treebind.Spec)
	changed := meta.SetStatusCondition(&treebind.Status.Conditions, specSupportedCondition(fields, treebind.Generation))

	keysErr := r.StatusKeys.Ensure(ctx, r.Client, r.Scheme, treebind)
	if keysErr != nil && ctx.Err() == nil {
		if errors.Is(keysErr, errReadKeys) {
			// The key source has logged it, once for every Treebind.
			log.V(1).Info("Could not read the cluster's public signing keys", "error", keysErr.Error())
		} else {
			log.Error(keysErr, "Could not put the cluster's public signing keys where the sync agent reads them")
		}
	}
	// A spec that the operator makes no sync pod for, and says so in Ready (refusal).
	refused := r.refusal(treebind)
	// The claim is read for every Treebind: the operator makes no sync objects for one that it refuses, but keeps the
	// ones that are there (volume_ready.go).
	claim := r.readClaim(ctx, treebind)
	if err := r.takeBackSuspended(ctx, treebind); err != nil {
		return ctrl.Result{}, err
	}
	objects := r.applySyncObjects(ctx, treebind, claim, refused != nil)
	statefulSet, claimErr, ensureErr := objects.statefulSet, objects.claimErr, objects.ensureErr
	r.followTheLine(req.NamespacedName, objects)
	if ensureErr != nil && resolvesOnRetry(ctx, ensureErr) {
		return ctrl.Result{}, ensureErr
	}
	// A sync pod that the affinity put beside the application stays where it is when the application moves, and holds a
	// volume that one node mounts on its node (follow.go).
	var followAgain time.Duration
	if ensureErr == nil && followsTheApplication(treebind, statefulSet) {
		followAgain = r.followTheApplication(ctx, treebind, statefulSet)
	}

	changed = addAwaitingReportConditions(treebind) || changed
	synced := meta.FindStatusCondition(treebind.Status.Conditions, treebindv1alpha1.ConditionSynced)
	volume := volumeReadyOf(treebind, claim, objects.kept, synced)
	changed = meta.SetStatusCondition(&treebind.Status.Conditions, volume) || changed
	// The driver of the volume is read for status.volume alone, with the optional role (volume_driver.go).
	changed = setVolumeStatus(&treebind.Status, claim, r.readDriver(ctx, claim)) || changed
	changed = dropLocalChangesOfPull(treebind) || changed
	changed = dropHookFailed(treebind) || changed
	ready := r.readyOf(ctx, treebind, objects, refused, synced, volume)
	changed = meta.SetStatusCondition(&treebind.Status.Conditions, ready) || changed

	if treebind.Status.ObservedGeneration != treebind.Generation {
		treebind.Status.ObservedGeneration = treebind.Generation
		changed = true
	}
	if changed {
		// A conflict means the object changed after it was read. The error requeues
		// the request, and the next pass starts from the newer object.
		if err := r.Status().Update(ctx, treebind); err != nil {
			return ctrl.Result{}, errors.Join(ensureErr,
				fmt.Errorf("update status of Treebind %s: %w", req.NamespacedName, err))
		}
		log.Info("Reported status", "supported", len(fields) == 0, "unimplementedFields", fields,
			"ready", ready.Status, "reason", ready.Reason, "volumeReady", volume.Status, "volumeReason", volume.Reason)
		r.recordVolumeEvents(treebind, before)
	}
	r.Metrics.recordConditions(treebind, treebindv1alpha1.ConditionReady, treebindv1alpha1.ConditionSpecSupported,
		treebindv1alpha1.ConditionVolumeReady)

	if ensureErr != nil {
		return ctrl.Result{}, ensureErr
	}
	// The claim could not be read for now. The status says how the sync pod is, and the error asks for another pass.
	if claimErr != nil {
		return ctrl.Result{}, claimErr
	}
	after := jittered(statusKeysRefresh)
	if keysErr != nil {
		after = jittered(statusKeysRetry)
	}
	// Without a reader of the pod a pass sooner learns nothing new. The pods of the application come and go with nothing
	// that the operator watches, so a pass looks at them again often (sidecar_pods.go).
	if r.APIReader != nil && (slices.Contains(syncPodNotReadyReasons, ready.Reason) || sidecarMode(treebind)) {
		after = min(after, jittered(syncPodRecheck))
	}
	if followAgain > 0 {
		after = min(after, followAgain)
	}
	if replaceAgain := objects.replacement.recheck; replaceAgain > 0 {
		after = min(after, replaceAgain)
	}
	return ctrl.Result{RequeueAfter: after}, nil
}

// followTheLine keeps the line of the Treebinds whose change waits (replacement.go) after a pass of one of them. One whose
// pass failed keeps its place, since the pass did not say whether it still waits, and the wake-ups pass it over until a
// pass of it goes through; a place that it may have taken is given back, so the next ones are woken. One whose change
// waits still is woken again. One whose change did not wait in a pass that went through leaves the line, and when it did
// not take a place, as for a sync pod that was not ready and was written at once, the next ones are woken in its stead.
func (r *TreebindReconciler) followTheLine(treebind types.NamespacedName, objects syncObjects) {
	switch {
	case objects.ensureErr != nil:
		if r.gate.failed(treebind) {
			r.wakeNext()
		}
	case objects.replacement.waits:
		r.gate.passed(treebind)
	default:
		if r.gate.stopWaiting(treebind) && !objects.replacement.staggered {
			r.wakeNext()
		}
	}
}

// syncPodRecheck is about how soon a pass is asked for again while no sync pod is ready. A pod that has never been ready
// gives its StatefulSet nothing to change while its container is killed and started again, or while it waits for the
// scheduler, so no event starts a pass that reads the pod, and Ready would say why only after the refresh of the keys
// (#256, #266).
const syncPodRecheck = 30 * time.Second

// syncPodNotReadyReasons are the reasons of Ready while no sync pod is ready: the one of readyCondition, and the ones
// that whySyncPodNotReady gives once it has read the pod.
var syncPodNotReadyReasons = []string{
	treebindv1alpha1.ReasonSyncPodNotReady, treebindv1alpha1.ReasonSyncPodUnschedulable,
	treebindv1alpha1.ReasonSyncPodNodeNotReady, treebindv1alpha1.ReasonSyncPodOOMKilled,
	treebindv1alpha1.ReasonVolumeNotReady,
	// Nothing that the operator watches says when the last pod with the agent is gone (suspend.go).
	treebindv1alpha1.ReasonSuspending,
}

// syncObjects is what a pass did with the sync objects of a Treebind: the StatefulSet as the API server last reported it,
// and the errors of ensureSyncObjects, or of the look for the StatefulSet of a refused claim. kept says that the operator
// refuses the claim and keeps the sync objects that are there, and refused that it refuses the claim and made none.
type syncObjects struct {
	statefulSet         *appsv1.StatefulSet
	claimErr, ensureErr error
	kept, refused       bool
	// replacement is what the pass did about a change of the pod template that is the operator's own (replacement.go).
	replacement replacementOutcome
	// sidecar is what the pass found of the pods of the application, for a Treebind that runs its agent in them, and nil
	// for one that does not (sidecar_pods.go).
	sidecar *sidecarPods
	// inUse says what of Treebind can still write to the claim of a suspended one, and is empty when nothing can (suspend.go).
	inUse string
}

// applySyncObjects creates or updates the sync objects of the Treebind, unless skip says that it has none, or the claim is
// one that the operator refuses and no StatefulSet is there to keep (volume_ready.go).
func (r *TreebindReconciler) applySyncObjects(
	ctx context.Context, treebind *treebindv1alpha1.Treebind, claim claimVerdict, skip bool,
) syncObjects {
	var objects syncObjects
	if suspended(treebind) {
		objects.inUse, objects.ensureErr = r.pause(ctx, treebind)
		return objects
	}
	if sidecarMode(treebind) {
		// The sync pod is the application's own pod, which has the container. The operator makes none, and stops one
		// that an earlier mode made.
		if objects.ensureErr = r.stopSyncPod(ctx, treebind,
			"the Treebind runs its agent in the pods of the application"); objects.ensureErr != nil {
			return objects
		}
		found, err := r.readSidecarPods(ctx, treebind)
		objects.ensureErr = err
		objects.sidecar = &found
		return objects
	}
	if skip {
		return objects
	}
	if reason, _ := claim.refusal(); reason != "" {
		objects.kept, objects.ensureErr = r.keepsSyncObjects(ctx, treebind)
		objects.refused = !objects.kept && objects.ensureErr == nil
		if !objects.kept {
			return objects
		}
	}
	objects.statefulSet, objects.replacement, objects.claimErr, objects.ensureErr = r.ensureSyncObjects(ctx, treebind, claim)
	return objects
}

// readyOf is the Ready condition of a Treebind, from what the pass did with its sync objects, the refusal of its spec, which
// is nil for none, Synced and VolumeReady. That it is suspended comes before what is wrong with its spec or its claim: it
// says whether the claim is free, which is what the pause is for.
func (r *TreebindReconciler) readyOf(
	ctx context.Context, treebind *treebindv1alpha1.Treebind, objects syncObjects, refused, synced *metav1.Condition,
	volume metav1.Condition,
) metav1.Condition {
	switch {
	case suspended(treebind) && objects.ensureErr != nil:
		return reconcileFailedCondition(objects.ensureErr, treebind.Generation)
	case suspended(treebind):
		return suspendedReadyCondition(objects.inUse, treebind.Generation)
	case refused != nil:
		return *refused
	}
	return r.readyOfSyncObjects(ctx, treebind, objects, synced, volume)
}

// readyOfSyncObjects is the Ready condition of a Treebind that has sync objects, from what the pass did with them, Synced
// and VolumeReady. A sync pod that is not ready while VolumeReady is False is VolumeNotReady, which says why better than
// the pod does: the agent refused the volume, or the claim is one that the sync pod cannot use.
func (r *TreebindReconciler) readyOfSyncObjects(
	ctx context.Context, treebind *treebindv1alpha1.Treebind, objects syncObjects, synced *metav1.Condition,
	volume metav1.Condition,
) metav1.Condition {
	switch {
	case objects.ensureErr != nil:
		return reconcileFailedCondition(objects.ensureErr, treebind.Generation)
	case objects.refused:
		return refusedReadyCondition(volume, treebind.Generation)
	case objects.sidecar != nil:
		ready := sidecarReadyCondition(treebind, *objects.sidecar, synced)
		// A claim that the operator refuses, which no pod can use, and a volume that is not ready where there is no pod to
		// say so, are said before anything about the pods.
		if volume.Status == metav1.ConditionFalse &&
			(slices.Contains(sidecarNotReadyReasons, ready.Reason) || slices.Contains(refusedClaimReasons, volume.Reason)) {
			ready.Status = metav1.ConditionFalse
			return volumeNotReadyCondition(ready, volume)
		}
		return ready
	}
	ready := readyCondition(objects.statefulSet, synced, treebind.Spec.Sync.Direction, treebind.Generation)
	if objects.replacement.waits {
		// Only the template of a sync pod that is ready waits, so the message says what the pod is, and then why it is not
		// replaced yet. It names no count that changes while it waits, so that the status is written when the wait begins
		// and when it ends, and not in between.
		ready.Message += waitingMessage(r.AgentMaxUnavailable)
	}
	switch {
	case ready.Reason != treebindv1alpha1.ReasonSyncPodNotReady:
		return ready
	case volume.Status == metav1.ConditionFalse:
		return volumeNotReadyCondition(ready, volume)
	}
	why := r.whySyncPodNotReady(ctx, objects.statefulSet, ready)
	if why.Message == ready.Message {
		// Nothing is wrong with the pod itself. Its agent is ready after a first pull, and says in its report why there was none.
		why.Message += notSynced(synced, treebind.Generation, "and")
	}
	return why
}

// notSynced names the reason of a Synced that is False for the current spec, for the end of the message of Ready. That
// message is what kubectl get shows, so it is named whatever Ready is: a Git host that does not answer leaves Ready True.
func notSynced(synced *metav1.Condition, generation int64, word string) string {
	if synced == nil || synced.Status != metav1.ConditionFalse || synced.ObservedGeneration < generation {
		return ""
	}
	return fmt.Sprintf(", %s Synced is False: %s", word, synced.Reason)
}

// ensureSyncObjects creates or updates the Service and then the StatefulSet. It
// returns the StatefulSet as the API server last reported it, or the error of the
// step that failed. outcome and claimErr are the ones of ensureStatefulSet.
func (r *TreebindReconciler) ensureSyncObjects(
	ctx context.Context, treebind *treebindv1alpha1.Treebind, claim claimVerdict,
) (statefulSet *appsv1.StatefulSet, outcome replacementOutcome, claimErr, err error) {
	if err := r.ensureService(ctx, treebind); err != nil {
		return nil, outcome, nil, err
	}
	return r.ensureStatefulSet(ctx, treebind, claim)
}

// unimplementedFields returns the dotted JSON paths of the spec fields that are
// set but have no effect, sorted: the claims of spec.agent.resources, and for a
// Treebind in sidecar mode the fields that say something of a pod of the operator's
// own (sidecarIgnoredFields). A collection counts as set once it has an entry.
func unimplementedFields(spec *treebindv1alpha1.TreebindSpec) []string {
	var fields []string
	if spec.Placement.Mode == treebindv1alpha1.PlacementModeSidecar {
		fields = sidecarIgnoredFields(spec)
	}

	// The rest of spec.agent is applied to the sync pod (agent_overrides.go). The claims of the resources have no
	// counterpart in the pod.
	if agent := spec.Agent; agent != nil && agent.Resources != nil && len(agent.Resources.Claims) > 0 {
		fields = append(fields, "spec.agent.resources.claims")
	}

	slices.Sort(fields)
	return fields
}

// specSupportedCondition builds the SpecSupported condition for the given
// unimplemented fields. LastTransitionTime is left for meta.SetStatusCondition,
// which sets it only when the status flips.
func specSupportedCondition(fields []string, generation int64) metav1.Condition {
	if len(fields) == 0 {
		return metav1.Condition{
			Type:               treebindv1alpha1.ConditionSpecSupported,
			Status:             metav1.ConditionTrue,
			Reason:             treebindv1alpha1.ReasonSupported,
			Message:            "Every field set in the spec is implemented",
			ObservedGeneration: generation,
		}
	}
	return metav1.Condition{
		Type:               treebindv1alpha1.ConditionSpecSupported,
		Status:             metav1.ConditionFalse,
		Reason:             treebindv1alpha1.ReasonNotImplemented,
		Message:            "Accepted but ignored until implemented: " + strings.Join(fields, ", "),
		ObservedGeneration: generation,
	}
}

// addAwaitingReportConditions adds the conditions that the status poller owns, as
// Unknown, when they are absent, and reports whether it added one. A condition
// that is there is never touched, whatever its status, because the status poller
// wrote it. HookFailed is one of a Treebind that asks for a call after a pull only.
func addAwaitingReportConditions(treebind *treebindv1alpha1.Treebind) bool {
	added := false
	for _, conditionType := range polledConditions {
		if conditionType == treebindv1alpha1.ConditionHookFailed && postPullOf(treebind) == nil {
			continue
		}
		if meta.FindStatusCondition(treebind.Status.Conditions, conditionType) != nil {
			continue
		}
		meta.SetStatusCondition(&treebind.Status.Conditions, metav1.Condition{
			Type:               conditionType,
			Status:             metav1.ConditionUnknown,
			Reason:             treebindv1alpha1.ReasonAwaitingAgentReport,
			Message:            awaitingReportMessage,
			ObservedGeneration: treebind.Generation,
		})
		added = true
	}
	return added
}

// resolvesOnRetry reports whether a retry makes the error go away, so that
// reporting it would only turn Ready False for a moment. An update conflict and an
// object that already exists come from a cache that has not caught up with the
// write the previous pass made, and a cancelled context means the manager is
// stopping.
func resolvesOnRetry(ctx context.Context, err error) bool {
	return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err) || ctx.Err() != nil
}

// maxFailureText is the most bytes of an error that go into the Ready message.
// The API server can answer with a long list of field errors, and the message
// stays on the object.
const maxFailureText = 1024

// reconcileFailedCondition builds the Ready condition for a pass that could not
// create or update the sync objects. The error is the API server's answer about
// objects built from the spec, and the operator never reads a Secret, so it
// holds no credential.
func reconcileFailedCondition(err error, generation int64) metav1.Condition {
	text := err.Error()
	if len(text) > maxFailureText {
		text = strings.ToValidUTF8(text[:maxFailureText], "") + "..."
	}
	return metav1.Condition{
		Type:               treebindv1alpha1.ConditionReady,
		Status:             metav1.ConditionFalse,
		Reason:             treebindv1alpha1.ReasonReconcileFailed,
		Message:            "The last reconcile failed: " + text,
		ObservedGeneration: generation,
	}
}

// readyCondition builds the Ready condition from the StatefulSet status, the Synced condition, which is nil while it
// is absent, and the sync direction and the generation of the Treebind. A ready count is only trusted once the
// StatefulSet controller has observed the current generation, because before that it describes the previous template.
//
// A ready pod makes Ready False, with NotSynced, only when Synced says that a step of the sync failed, of the current
// spec, for a reason that waits for a person (docs/adr/0004, docs/adr/0015, docs/adr/0030):
//   - Unknown means no report yet, or none that says anything of this spec, and does not.
//   - A Synced of an older generation is the report of the spec before, which a spec change leaves in place until the
//     status poller writes a new one at its next poll, so it counts as Unknown and does not either.
//   - A reason that waits for the repository does not, whatever the direction makes of it (WaitsForRepository). Ready is
//     what kubectl wait and the health checks of a GitOps controller act on, and a Git host that is down would turn it
//     False for every Treebind that uses the host for as long as it is down, a reason that is not the data path.
//     Synced says it, with the reason, and the sync tries again by itself.
//
// Conflict is not an input: with followRemote the sync keeps running while a conflict waits for attention.
func readyCondition(
	statefulSet *appsv1.StatefulSet, synced *metav1.Condition, direction treebindv1alpha1.SyncDirection, generation int64,
) metav1.Condition {
	var ready int32
	if statefulSet.Status.ObservedGeneration >= statefulSet.Generation {
		ready = statefulSet.Status.ReadyReplicas
	}

	condition := metav1.Condition{
		Type:               treebindv1alpha1.ConditionReady,
		Status:             metav1.ConditionFalse,
		Reason:             treebindv1alpha1.ReasonSyncPodNotReady,
		Message:            fmt.Sprintf("%d of 1 sync pods ready", ready),
		ObservedGeneration: generation,
	}
	if ready < 1 {
		return condition
	}
	condition.Message += notSynced(synced, generation, "but")
	if syncFailureWaitsForPerson(synced, direction, generation) {
		condition.Reason = treebindv1alpha1.ReasonNotSynced
		return condition
	}
	condition.Status = metav1.ConditionTrue
	condition.Reason = treebindv1alpha1.ReasonSyncPodReady
	return condition
}

// syncFailureWaitsForPerson says whether Synced reports, of the Treebind's current generation, a failed step whose
// reason waits for a person, which is what makes a ready pod not ready.
func syncFailureWaitsForPerson(
	synced *metav1.Condition, direction treebindv1alpha1.SyncDirection, generation int64,
) bool {
	return synced != nil &&
		synced.Status == metav1.ConditionFalse &&
		synced.ObservedGeneration >= generation &&
		!WaitsForRepository(synced.Reason, direction)
}

// whySyncPodNotReady reads the one pod of the StatefulSet and returns the Ready condition of a sync pod that is not
// ready with what the pod says of the cause: the scheduler cannot place it (unschedulableCondition), its node is not
// ready (nodeNotReadyCondition), or its container was killed for memory (oomKilledCondition). A pod that is not there
// yet, or that cannot be read, leaves the condition as it is: the status says less, and the sync is not touched.
func (r *TreebindReconciler) whySyncPodNotReady(
	ctx context.Context, statefulSet *appsv1.StatefulSet, ready metav1.Condition,
) metav1.Condition {
	if r.APIReader == nil {
		return ready
	}
	pod := &corev1.Pod{}
	key := client.ObjectKey{Namespace: statefulSet.Namespace, Name: statefulSet.Name + "-0"}
	if err := r.APIReader.Get(ctx, key, pod); err != nil {
		if !apierrors.IsNotFound(err) && ctx.Err() == nil {
			logf.FromContext(ctx).Error(err, "Could not read the sync pod to say why it is not ready", "pod", key.Name)
		}
		return ready
	}
	if scheduling := unschedulable(pod); scheduling != nil {
		// Of the pod and not of the template: while appSelector is added or taken away, the pod that is Pending is of
		// the revision before.
		return unschedulableCondition(ready, pod.Name, scheduling.Message, hasRequiredPodAffinity(pod.Spec.Affinity))
	}
	if onNodeThatIsNotReady(pod) {
		return nodeNotReadyCondition(ready, pod.Name, pod.Spec.NodeName)
	}
	return oomKilledCondition(ready, pod, r.clock())
}

// podCondition returns the condition of the pod of the type, and nil when the pod has none.
func podCondition(pod *corev1.Pod, conditionType corev1.PodConditionType) *corev1.PodCondition {
	for i := range pod.Status.Conditions {
		if pod.Status.Conditions[i].Type == conditionType {
			return &pod.Status.Conditions[i]
		}
	}
	return nil
}

// unschedulable returns the PodScheduled condition of a pod that is Pending because the scheduler cannot place it, and
// nil for any other pod. Its message is the scheduler's, which names what no node has: for a claim whose volume only
// one node can mount, a volume node affinity conflict and the node that was cordoned or drained (#266).
func unschedulable(pod *corev1.Pod) *corev1.PodCondition {
	scheduled := podCondition(pod, corev1.PodScheduled)
	if pod.Status.Phase != corev1.PodPending || scheduled == nil || scheduled.Status != corev1.ConditionFalse ||
		scheduled.Reason != corev1.PodReasonUnschedulable {
		return nil
	}
	return scheduled
}

// unschedulableCondition returns the Ready condition of a sync pod that is Pending because the scheduler cannot place it,
// with the reason SyncPodUnschedulable and the scheduler's words, cut as the error of a failed reconcile is. While it
// is Pending the pod has no address, so the operator cannot read the agent, and nothing is synced. beside says that the
// pod has the affinity to the application, which the message names: the scheduler's words say that pod affinity rules
// did not match, and not that there is no pod of the application to run beside.
func unschedulableCondition(ready metav1.Condition, pod, scheduler string, beside bool) metav1.Condition {
	why := strings.TrimSpace(scheduler)
	if len(why) > maxFailureText {
		why = strings.ToValidUTF8(why[:maxFailureText], "") + "..."
	}
	if why == "" {
		why = "kubectl describe pod " + pod + " says why"
	}
	ready.Reason = treebindv1alpha1.ReasonSyncPodUnschedulable
	only := ""
	if beside {
		only = ", and it may only run on the node of a pod that spec.placement.appSelector selects"
	}
	ready.Message = fmt.Sprintf("%s: the sync pod %s is Pending, because the scheduler cannot place it%s: %s",
		ready.Message, pod, only, why)
	return ready
}

// reasonReadinessGatesNotReady is the reason that the kubelet gives the Ready condition of a pod whose containers are
// ready and one of whose readiness gates is not.
const reasonReadinessGatesNotReady = "ReadinessGatesNotReady"

// onNodeThatIsNotReady says whether the pod runs on a node that is not ready, as the pod shows it: its Ready condition
// is False while its ContainersReady condition is True. The kubelet writes both from the same container statuses, and
// writes Ready False with ContainersReady True only for a readiness gate, with a reason of its own. A pod with a
// readiness gate, which a service mesh or a webhook can add, is left out, because whoever owns the gate can hold Ready
// False for a cause of its own. The node lifecycle controller sets Ready to False on every pod of a node whose Ready
// condition is not True, and changes nothing else of the pod, so the last word of the kubelet, that the containers are
// ready, stays (#267). A pod that was not ready already when its node was lost does not show it.
func onNodeThatIsNotReady(pod *corev1.Pod) bool {
	ready, containersReady := podCondition(pod, corev1.PodReady), podCondition(pod, corev1.ContainersReady)
	return pod.Spec.NodeName != "" && len(pod.Spec.ReadinessGates) == 0 && pod.Status.Phase == corev1.PodRunning &&
		ready != nil && ready.Status == corev1.ConditionFalse && ready.Reason != reasonReadinessGatesNotReady &&
		containersReady != nil && containersReady.Status == corev1.ConditionTrue
}

// nodeNotReadyCondition returns the Ready condition of a sync pod whose node is not ready, with the reason
// SyncPodNodeNotReady, the names of the node and the pod, and what to do. A pod on a node that has stopped cannot end,
// so the StatefulSet does not replace it, and the operator's calls to it fail: AgentUnreachable says ConnectionFailed
// after a while, and the cause is no network policy. The taint node.kubernetes.io/out-of-service on a node that is shut
// down lets Kubernetes delete the pod, so that a new one is made.
func nodeNotReadyCondition(ready metav1.Condition, pod, node string) metav1.Condition {
	ready.Reason = treebindv1alpha1.ReasonSyncPodNodeNotReady
	ready.Message = fmt.Sprintf("%s: the node %s of the sync pod %s is not ready, and the pod is stuck there. "+
		"If the node is shut down, give it the taint %s with the effect NoExecute, so that Kubernetes deletes the pod "+
		"and makes a new one", ready.Message, node, pod, corev1.TaintNodeOutOfService)
	return ready
}

// reasonOOMKilled is the reason that the kubelet gives a container that the kernel killed for using more memory than
// its limit.
const reasonOOMKilled = "OOMKilled"

// recentKill is how long after it ended a kill for memory still names the cause for a container that runs again and is
// not ready. The kubelet keeps the last end of a container for the life of the pod, so a kill of hours ago would
// otherwise name the cause of every later wait. It is longer than the longest wait of the kubelet before a restart, 5
// minutes, and a run, so that a container that is killed again on every try is named also while it is up.
const recentKill = 10 * time.Minute

// oomKilledCondition returns the Ready condition of a sync pod that is not ready with the reason SyncPodOOMKilled and the
// memory limit of the sync container, when the container is not ready and was killed for memory (#256): it is ended by
// the kill now, it waits to start again after one, or it runs again after one that ended at most recentKill before now.
// Git needs the memory, on a large file, and every restart tries the same update and is killed again, which
// SyncPodNotReady alone does not say. The passwd init container is looked at the same way, and first. Any other pod
// leaves the condition as it is.
func oomKilledCondition(ready metav1.Condition, pod *corev1.Pod, now time.Time) metav1.Condition {
	// The passwd init container has the memory limit of the sync container (docs/adr/0042), and one of spec.agent that is
	// too low for it kills it before the sync container starts. Once it has written the file, a kill before is over.
	for _, status := range pod.Status.InitContainerStatuses {
		done := status.State.Terminated != nil && status.State.Terminated.ExitCode == 0
		if status.Name != passwdContainerName || done || !killedForMemoryLately(status, now) {
			continue
		}
		cause := "the passwd init container was killed for memory"
		for _, container := range pod.Spec.InitContainers {
			if limit, ok := container.Resources.Limits[corev1.ResourceMemory]; ok && container.Name == passwdContainerName {
				cause = "the passwd init container was killed for using more than its memory limit of " + limit.String()
			}
		}
		ready.Reason = treebindv1alpha1.ReasonSyncPodOOMKilled
		ready.Message = fmt.Sprintf("%s: %s (%s)", ready.Message, cause, reasonOOMKilled)
		return ready
	}
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name != agentContainerName || status.Ready {
			continue
		}
		if !killedForMemoryLately(status, now) {
			return ready
		}
		cause := "the sync container was killed for memory"
		for _, container := range pod.Spec.Containers {
			if limit, ok := container.Resources.Limits[corev1.ResourceMemory]; ok && container.Name == agentContainerName {
				cause = "the sync container was killed for using more than its memory limit of " + limit.String()
			}
		}
		ready.Reason = treebindv1alpha1.ReasonSyncPodOOMKilled
		ready.Message = fmt.Sprintf("%s: %s (%s)", ready.Message, cause, reasonOOMKilled)
		return ready
	}
	return ready
}

// killedForMemoryLately says whether a container is ended by a kill for memory, waits to start again after one, or runs
// again after one that ended at most recentKill before now.
func killedForMemoryLately(status corev1.ContainerStatus, now time.Time) bool {
	switch {
	case killedForMemory(status.State):
		return true
	case !killedForMemory(status.LastTerminationState):
		return false
	case status.State.Waiting != nil:
		return true
	default:
		return now.Sub(status.LastTerminationState.Terminated.FinishedAt.Time) <= recentKill
	}
}

// killedForMemory says whether a state of a container is its end by the kernel for memory.
func killedForMemory(state corev1.ContainerState) bool {
	return state.Terminated != nil && state.Terminated.Reason == reasonOOMKilled
}

// SetupWithManager sets up the controller with the Manager.
func (r *TreebindReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// An agent that is given no issuer or no subject exits at once and is started
	// again for ever, so the operator refuses to start instead. The pod template
	// refuses them too, for a reconciler that was not set up here.
	if err := r.agentSettings().validate(); err != nil {
		return err
	}
	if r.StatusKeys == nil || r.StatusKeys.Source == nil {
		return errors.New("a source of the cluster's public signing keys is required")
	}
	if r.Metrics == nil {
		return errors.New("the metrics of the Treebinds are required")
	}
	// Without it Ready would not say why the sync pod does not run, and no claim would be read.
	if r.APIReader == nil {
		return errors.New("a reader of the sync pods and the claims is required")
	}
	r.wakeups = make(chan event.GenericEvent, wakeupBuffer)
	return ctrl.NewControllerManagedBy(mgr).
		For(&treebindv1alpha1.Treebind{}).
		Owns(&appsv1.StatefulSet{}).
		// The end of a replacement for a change of the operator's own wakes the Treebinds whose change waits for it, and so
		// does a pass of a Treebind that leaves a place to the others (wakeNext).
		Watches(&appsv1.StatefulSet{}, r.wakeWaiting()).
		WatchesRawSource(source.Channel(r.wakeups, &handler.EnqueueRequestForObject{})).
		Owns(&corev1.Service{}).
		Named("treebind").
		Complete(r)
}
