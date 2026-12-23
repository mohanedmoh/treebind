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
	"strconv"
	"sync"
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
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
	agentconfig "github.com/treebind/treebind/internal/agent/config"
	"github.com/treebind/treebind/internal/agent/status"
	"github.com/treebind/treebind/internal/statusclient"
)

const (
	// statusPollInterval is how often the agent of a Treebind is polled while the
	// polls work, and statusPollRetryInterval while they fail. Both are changed by up
	// to 20 % so that Treebinds created together do not come together.
	statusPollInterval      = 30 * time.Second
	statusPollRetryInterval = time.Minute

	// statusUnreachableAfter is how long the polls have to fail in a row before the
	// condition says so (docs/adr/0015).
	statusUnreachableAfter = 3 * time.Minute

	// statusPollWorkers is how many agents are polled at once. A poll that gets no
	// answer takes Timeout, and these bound what a cluster of black-holed agents costs.
	statusPollWorkers = 8

	// statusPollNotReconciledWait is how long to wait for the reconcile of the spec to
	// create the sync objects of a Treebind that it has not been through yet, and
	// statusPollConflictWait how long to wait after the status was changed by someone
	// else while the poller held it.
	statusPollNotReconciledWait = 5 * time.Second
	statusPollConflictWait      = time.Second
)

// polledConditions are the conditions that the status poller owns. HookFailed is one of a Treebind that asks for a call after
// a pull only.
var polledConditions = []string{
	treebindv1alpha1.ConditionSynced, treebindv1alpha1.ConditionConflict, treebindv1alpha1.ConditionFilesLeftOut,
	treebindv1alpha1.ConditionGitHostReachable, treebindv1alpha1.ConditionVolumeRoomLow,
	treebindv1alpha1.ConditionPullsDelayed, treebindv1alpha1.ConditionAgentUnreachable, treebindv1alpha1.ConditionHookFailed,
}

// AgentReader reads the report of the sync agent of a Treebind.
type AgentReader interface {
	Fetch(ctx context.Context, target statusclient.Target) (*status.Report, error)
}

// StatusPollerReconciler polls the sync agent of every Treebind and says in the
// AgentUnreachable condition whether it can read its report (docs/adr/0015), and in
// the Synced, Conflict, FilesLeftOut, GitHostReachable, VolumeRoomLow, PullsDelayed and HookFailed conditions, status.lastSyncedCommit and status.lastSyncTime
// what the report says of the sync (sync_conditions.go). In status.volume.fsType it writes the type of the file system
// of the volume that the report gives, into the status.volume of the reconcile of the spec (docs/adr/0066). It is a
// controller of its own, apart from the reconcile of the spec, so that an agent that does not answer
// cannot hold up the creation of anything, and it runs only on the leader like the
// other. It changes nothing but those. It writes them in one write, with the
// resourceVersion it read, so a copy that the reconcile of the spec has outdated
// since is a conflict, tried again a second later, and never an overwrite.
//
// It also puts the cluster's public keys where the agent reads them as part of each
// poll, which is cheap when nothing changed, and asks for them to be read again when
// an agent refuses its token, because that is what a rotation of the cluster's keys
// looks like before the new keys have reached the pod.
type StatusPollerReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// Agents reads the reports.
	Agents AgentReader
	// APIReader reads the pods of the application, past the cache, for a Treebind that runs its agent in them: the operator
	// may list pods and not watch them.
	APIReader client.Reader
	// StatusKeys puts the keys where the agents read them.
	StatusKeys *StatusKeyPublisher

	// Recorder records an event on the Treebind for each change of Synced, Conflict, FilesLeftOut, GitHostReachable, VolumeRoomLow, PullsDelayed and HookFailed
	// that is news, and
	// Metrics holds the metrics of what the poller writes (sync_events.go, metrics.go). Both are shared with nothing
	// but the reconcile of the spec, which records its own conditions in the same Metrics.
	Recorder events.EventRecorder
	Metrics  *Metrics

	// AgentImage, StatusIssuer, StatusSubject and AgentArbitraryUserID are the settings that the reconcile
	// of the spec gives the sync pods, and have to be the TreebindReconciler's. The
	// poller computes from them the hash of the pod template that the spec gives,
	// which a report of the current spec carries: with other settings no report would
	// carry it, and Synced would say AgentOutdated for as long as the operator runs.
	AgentImage                  string
	StatusIssuer, StatusSubject string
	AgentArbitraryUserID        bool

	// now is time.Now unless a test replaces it.
	now func() time.Time

	// failingSince is when the polls of each Treebind that is failing began to fail,
	// as AgentUnreachable counts them, and unreadSince when they began to get no
	// report, for any reason, after a report was read. They are in memory: a restart
	// of the operator or a new leader starts the counts again, which only delays True
	// and Unknown by a few minutes.
	mu           sync.Mutex
	failingSince map[types.NamespacedName]time.Time
	unreadSince  map[types.NamespacedName]time.Time
}

// agentSettings is what the sync pods are given beside the spec of a Treebind, as the
// reconcile of the spec gives it.
func (r *StatusPollerReconciler) agentSettings() agentSettings {
	return agentSettings{
		Image: r.AgentImage, StatusIssuer: r.StatusIssuer, StatusSubject: r.StatusSubject,
		ArbitraryUserID: r.AgentArbitraryUserID,
	}
}

func (r *StatusPollerReconciler) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// failingFor records a poll of the Treebind that got no report and returns how long
// the polls have failed in a row, as AgentUnreachable counts them, and how long they
// have got no report, for any reason. Each is 0 at the first poll that it counts, and
// a poll that it does not count ends it. counts says whether this poll is the agent
// failing to answer (countsAsFailing), and reported whether the status holds what an
// earlier report said: a Treebind that has never been read has nothing to go stale,
// so a slow first start of its sync pod is not counted as an outage.
func (r *StatusPollerReconciler) failingFor(
	key types.NamespacedName, counts, reported bool,
) (failing, unread time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock()
	count := func(times *map[types.NamespacedName]time.Time, counted bool) time.Duration {
		if !counted {
			delete(*times, key)
			return 0
		}
		return elapsedSince(times, key, now)
	}
	return count(&r.failingSince, counts), count(&r.unreadSince, reported)
}

// elapsedSince returns how long it is from the time that times holds for the key to
// now, and holds now for the key when it holds none.
func elapsedSince(times *map[types.NamespacedName]time.Time, key types.NamespacedName, now time.Time) time.Duration {
	since, held := (*times)[key]
	if !held {
		if *times == nil {
			*times = make(map[types.NamespacedName]time.Time)
		}
		(*times)[key] = now
		return 0
	}
	return now.Sub(since)
}

// recovered forgets that the polls of the Treebind were failing and got no report.
func (r *StatusPollerReconciler) recovered(key types.NamespacedName) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.failingSince, key)
	delete(r.unreadSince, key)
}

// The events of a change of Synced, Conflict, FilesLeftOut, GitHostReachable, VolumeRoomLow, PullsDelayed and HookFailed are recorded on the Treebind, in its namespace, through the
// events.k8s.io API (sync_events.go). rbac_exact_test.go holds the list.
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Reconcile polls the agent of one Treebind once, writes AgentUnreachable, what
// the report says of the sync and the type of the file system if they changed, records an event for each change of
// Synced, Conflict, FilesLeftOut, GitHostReachable, VolumeRoomLow, PullsDelayed and HookFailed, updates the metrics, and asks to be called again after the
// time of the next poll. The agent of a suspended Treebind is not asked, and every condition of the poller is Unknown with
// Suspended until the pause ends (suspend.go).
func (r *StatusPollerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	treebind := &treebindv1alpha1.Treebind{}
	if err := r.Get(ctx, req.NamespacedName, treebind); err != nil {
		if apierrors.IsNotFound(err) {
			r.recovered(req.NamespacedName)
			r.Metrics.forget(req.NamespacedName)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("get Treebind %s: %w", req.NamespacedName, err)
	}
	if !treebind.DeletionTimestamp.IsZero() {
		r.recovered(req.NamespacedName)
		r.Metrics.forget(req.NamespacedName)
		return ctrl.Result{}, nil
	}
	// The reconcile of the spec creates the Service and the StatefulSet. Until it has
	// been through, the name of the sync pod resolves to nothing, and saying so would
	// be saying nothing true.
	if treebind.Status.ObservedGeneration == 0 {
		return ctrl.Result{RequeueAfter: statusPollNotReconciledWait}, nil
	}
	// The conditions as they were, for the events of what this poll changes. Setting a
	// condition changes the slice in place.
	before := slices.Clone(treebind.Status.Conditions)
	key := client.ObjectKeyFromObject(treebind)
	if suspended(treebind) {
		// There is no agent to ask, or one that is stopping (suspend.go).
		r.recovered(key)
		unreachable, polled := suspendedStatus(treebind)
		if retry, err := r.write(ctx, treebind, before, unreachable, polled, false); retry > 0 || err != nil {
			return ctrl.Result{RequeueAfter: retry}, err
		}
		return ctrl.Result{RequeueAfter: jittered(statusPollInterval)}, nil
	}
	resumed := endPause(treebind, r.clock())
	// The hash tells a report of the current spec from one of the spec before. It fails
	// only when the template cannot be encoded as JSON, which no Treebind that the API
	// server accepted makes it, and the reconcile of the spec fails on the same.
	specHash, err := agentTemplateHash(treebind, r.agentSettings())
	if err != nil {
		log.Error(err, "Cannot compute the hash of the pod template that the spec gives")
		return ctrl.Result{RequeueAfter: jittered(statusPollRetryInterval)}, nil
	}

	// The reconcile of the spec logs a failure to put the keys in place. Here it only
	// matters when the agent refuses the token, and is looked at again then.
	if keysErr := r.StatusKeys.Ensure(ctx, r.Client, r.Scheme, treebind); keysErr != nil {
		log.V(1).Info("Could not put the keys where the sync agent reads them", "error", keysErr.Error())
	}
	report, pod, err := r.fetch(ctx, treebind)
	var outcome pollOutcome
	if err != nil {
		var failure *statusclient.Error
		switch {
		case ctx.Err() != nil:
			// The manager is stopping.
			return ctrl.Result{}, nil
		case !errors.As(err, &failure):
			// The name of the Treebind cannot name a sync pod, which the spec forbids, so
			// this does not happen, or the pods of the application could not be listed. It is not
			// a fact about the agent, so it is no condition.
			log.Error(err, "Cannot poll the sync agent")
			return ctrl.Result{RequeueAfter: jittered(statusPollRetryInterval)}, nil
		}
		outcome.failure = failure
		if failure.Kind == statusclient.KindTokenRefused {
			// The keys are what the agent checks the token against. Read them again now,
			// and put them in the ConfigMap if they changed.
			r.StatusKeys.Refresh()
			outcome.keysFailed = r.StatusKeys.Ensure(ctx, r.Client, r.Scheme, treebind) != nil
		}
	} else {
		log.V(1).Info("Read the sync agent's report", "checks", len(report.Checks), "pod", pod)
		specHash = r.expectedTemplateHash(ctx, treebind, report, specHash)
	}

	var failingFor, unreadFor time.Duration
	if outcome.failure != nil {
		failingFor, unreadFor = r.failingFor(key, countsAsFailing(outcome), everReported(treebind))
	} else {
		r.recovered(key)
	}

	previous := meta.FindStatusCondition(treebind.Status.Conditions, treebindv1alpha1.ConditionAgentUnreachable)
	condition := agentUnreachableCondition(treebind, outcome, previous, failingFor)
	// What the poll says of the sync depends on the AgentUnreachable it makes, and goes
	// into the same write, so that a conflict loses neither and no write shows one
	// without the other.
	polled := syncStatusOf(treebind, report, condition.Status, unreadFor, specHash)
	if retry, err := r.write(ctx, treebind, before, condition, polled, resumed); retry > 0 || err != nil {
		return ctrl.Result{RequeueAfter: retry}, err
	}

	if outcome.failure != nil {
		return ctrl.Result{RequeueAfter: jittered(statusPollRetryInterval)}, nil
	}
	return ctrl.Result{RequeueAfter: jittered(statusPollInterval)}, nil
}

// write writes AgentUnreachable and what the poll says of the sync into the status, in one write and only when they change
// it, or when changed says that the poll changed it already, and then records the events of the changes from the conditions
// before the poll, and the metrics. retry is how soon to poll again because someone else wrote the status meanwhile, and 0
// when the write went through.
func (r *StatusPollerReconciler) write(
	ctx context.Context, treebind *treebindv1alpha1.Treebind, before []metav1.Condition, unreachable metav1.Condition,
	polled syncStatus, changed bool,
) (retry time.Duration, err error) {
	changed = meta.SetStatusCondition(&treebind.Status.Conditions, unreachable) || changed
	changed = polled.apply(&treebind.Status) || changed
	if changed {
		if err := r.Status().Update(ctx, treebind); err != nil {
			if apierrors.IsConflict(err) {
				// The reconcile of the spec wrote the status meanwhile. The next poll starts
				// from what it wrote.
				return statusPollConflictWait, nil
			}
			return 0, fmt.Errorf("update status of Treebind %s: %w", client.ObjectKeyFromObject(treebind), err)
		}
		conditions := treebind.Status.Conditions
		logf.FromContext(ctx).Info("Reported what the poll of the sync agent found",
			"unreachable", unreachable.Status, "reason", unreachable.Reason,
			"synced", conditionSummary(conditions, treebindv1alpha1.ConditionSynced),
			"conflict", conditionSummary(conditions, treebindv1alpha1.ConditionConflict),
			"filesLeftOut", conditionSummary(conditions, treebindv1alpha1.ConditionFilesLeftOut),
			"gitHostReachable", conditionSummary(conditions, treebindv1alpha1.ConditionGitHostReachable),
			"volumeRoomLow", conditionSummary(conditions, treebindv1alpha1.ConditionVolumeRoomLow),
			"pullsDelayed", conditionSummary(conditions, treebindv1alpha1.ConditionPullsDelayed),
			"hookFailed", conditionSummary(conditions, treebindv1alpha1.ConditionHookFailed),
			"lastSyncedCommit", treebind.Status.LastSyncedCommit, "fsType", fsTypeOfVolume(treebind.Status.Volume))
	}
	r.report(treebind, before, polled.synced)
	r.Metrics.recordVolume(treebind, polled.volume, polled.said)
	r.Metrics.recordEffectiveInterval(treebind, polled.effectiveInterval, polled.said)
	return 0, nil
}

// report records an event for each change of Synced, Conflict, FilesLeftOut, GitHostReachable, VolumeRoomLow, PullsDelayed and HookFailed that is news, from the conditions before the poll to the ones of
// the status now, and counts it, and makes the metrics say what the status says. It is called once the status that
// the poll made is stored, or when the poll changed nothing, so that the change is one that the next poll reads back and
// does not make again. polled is the Synced condition that the poll made from the agent's report, nil when it made none.
func (r *StatusPollerReconciler) report(
	treebind *treebindv1alpha1.Treebind, before []metav1.Condition, polled *metav1.Condition,
) {
	for _, change := range syncEventsOf(before, treebind.Status.Conditions) {
		if r.Recorder != nil {
			// The note is text of its own and not a format.
			r.Recorder.Eventf(treebind, nil, change.eventType, change.reason, change.condition, "%s", change.note)
		}
		r.Metrics.recordOutcomeChange(treebind, change)
	}
	r.Metrics.recordConditions(treebind, treebindv1alpha1.ConditionSynced, treebindv1alpha1.ConditionConflict,
		treebindv1alpha1.ConditionFilesLeftOut, treebindv1alpha1.ConditionGitHostReachable,
		treebindv1alpha1.ConditionVolumeRoomLow, treebindv1alpha1.ConditionPullsDelayed, treebindv1alpha1.ConditionHookFailed,
		treebindv1alpha1.ConditionAgentUnreachable)
	r.Metrics.recordSync(treebind, polled, r.clock())
}

// expectedTemplateHash returns the hash of the pod template that the report has to be of to say something of the current
// spec: specHash, the one that the spec and the settings of the operator give, or the one of the template that the
// StatefulSet keeps while a change of the operator's own waits (replacement.go). That template is of the current spec when
// the reconcile of the spec says so, by the generation of the Treebind that it names, and its agent syncs that spec with
// the image and the settings that the operator had before. Without this every Treebind whose change waits would be
// Unknown with AgentOutdated until its turn, which can be long after the upgrade of an operator of many Treebinds. A
// StatefulSet that cannot be read leaves specHash: the report is then taken for one of another template, as before.
func (r *StatusPollerReconciler) expectedTemplateHash(
	ctx context.Context, treebind *treebindv1alpha1.Treebind, report *status.Report, specHash string,
) string {
	// A sidecar is changed by whoever makes the pod, and no StatefulSet holds a template that waits.
	if report.TemplateHash == "" || report.TemplateHash == specHash || sidecarMode(treebind) {
		return specHash
	}
	statefulSet := &appsv1.StatefulSet{}
	key := client.ObjectKey{Namespace: treebind.Namespace, Name: syncName(treebind)}
	if err := r.Get(ctx, key, statefulSet); err != nil {
		if !apierrors.IsNotFound(err) {
			logf.FromContext(ctx).V(1).Info("Could not read the StatefulSet to see whether its template waits",
				"error", err.Error())
		}
		return specHash
	}
	if !metav1.IsControlledBy(statefulSet, treebind) || !reportsOfTheSpec(treebind, statefulSet) {
		return specHash
	}
	if held := templateHashOf(statefulSet.Spec.Template); held == report.TemplateHash {
		return held
	}
	return specHash
}

// reportsOfTheSpec says whether the reports of the pod of the template that the StatefulSet has are of the current spec:
// templateGenerationAnnotation says that its template is of the spec, or, on a StatefulSet of a release before this one
// that the reconcile of the spec has not marked yet, as at the start of an upgrade, the status has observed the spec and
// the template is the one that this release makes of it with the settings that it shows (renderedWithItsSettings). The
// affinity is no part of what the agent reports, so it is not looked at.
func reportsOfTheSpec(treebind *treebindv1alpha1.Treebind, statefulSet *appsv1.StatefulSet) bool {
	if generation, found := statefulSet.Annotations[templateGenerationAnnotation]; found {
		return generation == strconv.FormatInt(treebind.Generation, 10)
	}
	return treebind.Status.ObservedGeneration == treebind.Generation &&
		renderedWithItsSettings(treebind, statefulSet.Spec.Template)
}

// templateHashOf is the value of the variable that gives the agent of the template the hash of its template, empty when
// it has none, as in a template of a release that did not give it.
func templateHashOf(template corev1.PodTemplateSpec) string {
	return agentEnv(template, agentconfig.EnvTemplateHash)
}

// countsAsFailing says whether a failed poll is the agent failing to answer, which
// is what is counted. A name that does not resolve, the lack of a token, and a token
// that was refused because the keys did not get to the pod are not.
func countsAsFailing(outcome pollOutcome) bool {
	switch outcome.failure.Kind {
	case statusclient.KindNotRunning, statusclient.KindTokenUnavailable:
		return false
	case statusclient.KindTokenRefused:
		return !outcome.keysFailed
	default:
		return true
	}
}

// everReported says whether the status of the Treebind holds what a poll made of the sync: Synced is there and no longer
// says AwaitingAgentReport, which the reconcile of the spec gives it until then.
func everReported(treebind *treebindv1alpha1.Treebind) bool {
	synced := meta.FindStatusCondition(treebind.Status.Conditions, treebindv1alpha1.ConditionSynced)
	return synced != nil && synced.Reason != treebindv1alpha1.ReasonAwaitingAgentReport
}

// conditionSummary is the status and the reason of a condition, for the log.
func conditionSummary(conditions []metav1.Condition, conditionType string) string {
	condition := meta.FindStatusCondition(conditions, conditionType)
	if condition == nil {
		return ""
	}
	return string(condition.Status) + " " + condition.Reason
}

// SetupWithManager sets up the controller with the Manager.
func (r *StatusPollerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Agents == nil {
		return errors.New("a reader of the sync agents' reports is required")
	}
	if r.StatusKeys == nil || r.StatusKeys.Source == nil {
		return errors.New("a source of the cluster's public signing keys is required")
	}
	// The reconcile of the spec refuses to start without them, so a poller without them
	// would compute the hash of a template that no sync pod runs.
	if err := r.agentSettings().validate(); err != nil {
		return err
	}
	// Without them a change of the sync outcome would be a condition only (NFR-6).
	if r.Recorder == nil {
		return errors.New("a recorder of the events of the sync outcome is required")
	}
	if r.Metrics == nil {
		return errors.New("the metrics of the Treebinds are required")
	}
	// Without it every Treebind that runs its agent in the pods of the application would say that no pod runs it.
	if r.APIReader == nil {
		return errors.New("a reader of the pods of the application, past the cache, is required")
	}
	return ctrl.NewControllerManagedBy(mgr).
		// The polls schedule themselves. A change of the status, which this controller
		// and the reconcile of the spec both make, must not start one.
		For(&treebindv1alpha1.Treebind{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Named("treebind-status").
		WithOptions(controller.Options{MaxConcurrentReconciles: statusPollWorkers}).
		Complete(r)
}
