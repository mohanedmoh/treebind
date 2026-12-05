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
	"strconv"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	agentconfig "github.com/mohanedmoh/treebind/internal/agent/config"
)

// The sync pods are replaced a few at a time for a change of the operator's own (#87, R-31, docs/adr/0060). A change of the
// pod template that the spec of a Treebind did not make, such as the new agent image of an upgrade or a setting of the
// operator, would otherwise replace every sync pod at once: every sync stops together, every node pulls the new image
// together, every agent asks its Git host at once when it starts, and an agent image that does not work breaks every
// Treebind before anyone can look. So such a change replaces at most AgentMaxUnavailable sync pods at a time, and the next
// ones once those are ready, or once one has not become ready within replacementWait and its sync interval. A change of
// the spec of a Treebind is still applied to it at once: the person who made it waits for it, and it is one pod.
//
// What counts is in the cluster, on the StatefulSets, so that an operator that restarts, or another replica that takes the
// lead, goes on from where the one before stopped: replacingUntilAnnotation marks a replacement that counts, and
// templateGenerationAnnotation says which spec the template is of, so that a change of the spec is told apart from one of
// the operator. The memory of the process (replacementGate) only covers what its cache has not seen yet, and which
// Treebinds to wake when a replacement is over.

const (
	// replacingUntilAnnotation is on a StatefulSet whose pod template the operator wrote for a change of its own, and says
	// until when the replacement of its pod counts against the limit, in RFC 3339. The reconcile of its Treebind takes it
	// away once the replacement is done, or once the time is past.
	replacingUntilAnnotation = "treebind.example.org/replacing-until"
	// templateGenerationAnnotation names the generation of the Treebind whose spec the template of the StatefulSet is of. Every
	// pass that goes through writes it: with the template, and also when the template that the spec gives is the one that is
	// there, or when the template waits for a change of the operator's own, whose spec is the one it names. A write that
	// failed leaves the generation before, so that the next pass still sees a change of the spec, which the generation that
	// the status has observed would not say: the reconcile writes it also after a pass that failed. The status poller takes
	// a report of the template for one of the spec while the generation is the Treebind's (status_poller.go).
	templateGenerationAnnotation = "treebind.example.org/template-generation"

	// replacementWait is how long a replacement for a change of the operator's own counts against the limit, beyond the
	// sync interval of its Treebind, when the new pod does not become ready. A new pod is ready after its first pull, which
	// comes up to one interval after the agent has started (docs/agent-status.md#the-probes), and the start, the pull of
	// the image and the writer lock take a minute or two at most. After that the next sync pods are replaced without
	// waiting for it, so that one Treebind whose repository does not answer does not hold back the others for ever.
	replacementWait = 5 * time.Minute
	// longestIntervalWaitedFor is the most of the sync interval of a Treebind that its replacement counts for beyond
	// replacementWait. The CRD does not bound the interval, and the first pull, which makes the new pod ready, comes up to
	// one interval after it starts: one Treebind that pulls once a day would hold back every other one for a day, and one
	// near the largest duration would make the time overflow into the past and not count at all. 10 minutes is more than
	// the intervals that a Treebind that syncs is given; the pod of one that pulls less often is ready later, and the
	// warning that it is late says so then.
	longestIntervalWaitedFor = 10 * time.Minute
	// treebindKind is the kind of the controller of a StatefulSet that the operator makes.
	treebindKind = "Treebind"
	// clockSkew is how far the clocks of two replicas of the operator may be apart, which a time that the leader before
	// wrote may be ahead of the clock of the one now.
	clockSkew = time.Minute
	// replacementRecheck is about how often a Treebind whose change waits is looked at again when it is not woken. The end
	// of a replacement wakes the first ones that wait (wakeWaiting): its pod is ready, or the pass of its own Treebind
	// takes its time away when it is past (recheckAfter), so this only covers a wake that was lost, as one of a pass that
	// failed. It is about as long as the time after which every Treebind is looked at again for the keys of the cluster,
	// so that the Treebinds that wait cost no more passes, each with a read of its claim, than the ones that do not.
	replacementRecheck = 5 * time.Minute

	// ReasonSyncPodReplacementStarted is the reason of the event that the operator records on a Treebind when it replaces
	// its sync pod for a change of its own, and ReasonSyncPodReplacementLate the one when that pod was not ready in time.
	ReasonSyncPodReplacementStarted = "SyncPodReplacementStarted"
	ReasonSyncPodReplacementLate    = "SyncPodReplacementLate"
	// replaceAction is the action of both events.
	replaceAction = "ReplaceSyncPod"
)

// replacementPlan is what a pass does with the pod template of a StatefulSet that is there (decideReplacement).
type replacementPlan struct {
	// write says to write the template that the spec and the settings give. staggered says that the write is one of a
	// change of the operator's own, which counts against the limit until until. For a replacement that is finished, until
	// is the time that the StatefulSet had for it. keep says that a write that is not staggered keeps the replacement that
	// the StatefulSet has under way: the template that it writes carries the change of the operator still, and its pod is
	// not ready yet.
	write, staggered, keep bool
	until                  time.Time
	// wait says that the template that the spec and the settings give waits: as many sync pods as the limit allows are
	// being replaced for such a change.
	wait bool
	// finished says that the replacement that counted for the StatefulSet is over, and late that its pod was not ready
	// within its time.
	finished, late bool
	// unmarked says that the template that the StatefulSet has after the pass is not known to be of the current spec, so
	// that templateGenerationAnnotation is left as it is (applyReplacement): a template of a release before this one that
	// waits and is taken for one of the spec only by the generation that the status has observed, which that release
	// wrote also after a write that failed, and a template of a pass that could not read the claim and kept the affinity
	// that the StatefulSet had, whose change of the placement is not written yet (ensureStatefulSet).
	unmarked bool
}

// startedReplacement is a replacement that this process wrote: the hash of the template that it wrote, and until when it
// counts.
type startedReplacement struct {
	hash  string
	until time.Time
}

// replacementGate is the memory of the process about the replacements for a change of the operator's own. It is kept only
// for what the cluster cannot say yet: started holds the replacements that the cache may not show yet, by the key of the
// StatefulSet, until it shows the template that was written, and waiting the Treebinds whose change waits, in the order in
// which they began to wait, to wake them when a replacement is over. A new process starts with none: every Treebind is
// reconciled when the operator starts, and its cache has every StatefulSet as the API server has it then.
type replacementGate struct {
	mu      sync.Mutex
	started map[types.NamespacedName]startedReplacement
	// inLine holds the keys of waiting, so that a pass of a Treebind that does not wait, as every pass of every Treebind
	// that does not, finds that out without going through the line.
	inLine map[types.NamespacedName]bool
	// failing holds the Treebinds in line whose last pass failed, as on a spec.agent that the API server refuses. They keep
	// their place, and the wake-ups pass them over until a pass of theirs goes through, so that one of them at the head of
	// the line does not take every wake-up.
	failing map[types.NamespacedName]bool
	// replaced holds, for a reservation whose write has not ended yet, the replacement of the same StatefulSet that it took
	// the place of, nil for none. A pass can come before the cache shows the write of the pass before it, and a write of
	// such a pass fails on the conflict: release then puts back what the write before holds, and not nothing.
	replaced map[types.NamespacedName]*startedReplacement
	waiting  []types.NamespacedName
}

// decideReplacement says what a pass does with the template of the StatefulSet of the Treebind, which is there and differs
// from the template that the spec and the settings give, desired, whose hash is wanted. It writes it at once when the
// operator has no limit, when the template is not of the current spec (templateOfTheSpec), when the sync pod is not ready,
// because replacing it then takes no sync away, and when its agent would refuse the operator's token
// (checksTheOperatorsToken). Otherwise the change is the operator's own, and it is written when fewer than the limit of
// other sync pods are being replaced for one, and waits otherwise.
func (r *TreebindReconciler) decideReplacement(
	ctx context.Context, treebind *treebindv1alpha1.Treebind, statefulSet *appsv1.StatefulSet, desired corev1.PodTemplateSpec,
	wanted string,
) (replacementPlan, error) {
	now := r.clock()
	ofTheSpec, proven := templateOfTheSpec(treebind, statefulSet, desired)
	if r.AgentMaxUnavailable <= 0 || !ofTheSpec || !syncPodReady(statefulSet) ||
		!checksTheOperatorsToken(statefulSet.Spec.Template, desired) {
		return atOnce(statefulSet, now), nil
	}
	until := now.Add(replacementBound(treebind))
	plan, err := r.gate.reserve(ctx, r.Client, client.ObjectKeyFromObject(treebind), client.ObjectKeyFromObject(statefulSet),
		wanted, r.AgentMaxUnavailable, now, until)
	plan.unmarked = plan.wait && !proven
	return plan, err
}

// templateOfTheSpec says whether the template of the StatefulSet is of the current spec of the Treebind, and whether that is
// known or only taken. templateGenerationAnnotation says it. A StatefulSet that a release before this one made has none.
// Its template is not of the spec when its affinity is not the one that the spec gives (desired): what the spec says of
// the placement was not written, and the hash that the agent is given leaves the affinity out. It is known to be of the
// spec when the status has observed the spec and the template is the one that this release makes of it with the settings
// that it shows (renderedWithItsSettings), as for a release whose templates are the ones of this one. Otherwise it is
// taken for one of the spec that the status has observed, which is what that release wrote after a pass that went
// through, and also after one that failed: a change of the spec whose write failed just before the upgrade then waits for
// its turn among the others, and is not said to be of the current spec while it waits.
func templateOfTheSpec(
	treebind *treebindv1alpha1.Treebind, statefulSet *appsv1.StatefulSet, desired corev1.PodTemplateSpec,
) (ofTheSpec, known bool) {
	if generation, found := statefulSet.Annotations[templateGenerationAnnotation]; found {
		return generation == strconv.FormatInt(treebind.Generation, 10), true
	}
	if !equality.Semantic.DeepEqual(statefulSet.Spec.Template.Spec.Affinity, desired.Spec.Affinity) {
		return false, true
	}
	observed := treebind.Status.ObservedGeneration == treebind.Generation
	if observed && renderedWithItsSettings(treebind, statefulSet.Spec.Template) {
		return true, true
	}
	return observed, false
}

// renderedWithItsSettings says whether the template is the one that this release makes of the spec of the Treebind with
// the settings that the template shows: the image of the agent, the issuer and the subject of the operator's token, and
// the passwd file for any user ID or not. The hash that the agent is given is of the template without the affinity, so the
// affinity, which depends on the claim, does not count.
func renderedWithItsSettings(treebind *treebindv1alpha1.Treebind, template corev1.PodTemplateSpec) bool {
	given := agentEnv(template, agentconfig.EnvTemplateHash)
	if given == "" {
		return false
	}
	settings := agentSettings{
		Image:         agentImage(template),
		StatusIssuer:  agentEnv(template, agentconfig.EnvStatusIssuer),
		StatusSubject: agentEnv(template, agentconfig.EnvStatusSubject),
	}
	for _, arbitraryUserID := range []bool{false, true} {
		settings.ArbitraryUserID = arbitraryUserID
		if hash, err := agentTemplateHash(treebind, settings); err == nil && hash == given {
			return true
		}
	}
	return false
}

// agentImage is the image of the sync container of the template, empty when it has none.
func agentImage(template corev1.PodTemplateSpec) string {
	for _, container := range template.Spec.Containers {
		if container.Name == agentContainerName {
			return container.Image
		}
	}
	return ""
}

// checksTheOperatorsToken says whether the agent of the template that the StatefulSet has checks the operator's token as
// the one of the template that the settings give does: with the same issuer and the same subject (docs/adr/0011). A new
// service account of the operator, as when the chart gives it another name, or a new issuer of the cluster's tokens, makes
// every agent that waits for its turn refuse the operator's token, and every Treebind that waits AgentUnreachable for as
// long as it waits. The sync goes on without the operator, but nobody sees it, so such a change is written at once.
func checksTheOperatorsToken(live, desired corev1.PodTemplateSpec) bool {
	for _, name := range []string{agentconfig.EnvStatusIssuer, agentconfig.EnvStatusSubject} {
		if agentEnv(live, name) != agentEnv(desired, name) {
			return false
		}
	}
	return true
}

// agentEnv is the value of the variable of the sync container of the template, empty when it has none.
func agentEnv(template corev1.PodTemplateSpec, name string) string {
	for _, container := range template.Spec.Containers {
		if container.Name != agentContainerName {
			continue
		}
		for _, variable := range container.Env {
			if variable.Name == name {
				return variable.Value
			}
		}
	}
	return ""
}

// replacementBound is how long a replacement of the sync pod of the Treebind counts at most: replacementWait, and its sync
// interval up to longestIntervalWaitedFor. Both are small, so the sum does not overflow.
func replacementBound(treebind *treebindv1alpha1.Treebind) time.Duration {
	return replacementWait + min(syncInterval(treebind), longestIntervalWaitedFor)
}

// syncInterval is the interval of the sync of the Treebind, or the default of the CRD.
func syncInterval(treebind *treebindv1alpha1.Treebind) time.Duration {
	if interval := treebind.Spec.Sync.Interval; interval != nil && interval.Duration > 0 {
		return interval.Duration
	}
	return agentconfig.DefaultSyncInterval
}

// syncPodReady says whether the StatefulSet has a ready pod, by a status that the StatefulSet controller wrote for its
// current generation.
func syncPodReady(statefulSet *appsv1.StatefulSet) bool {
	return statefulSet.Status.ObservedGeneration >= statefulSet.Generation && statefulSet.Status.ReadyReplicas >= 1
}

// replacementDone says whether the StatefulSet has replaced its pod by one of its template that is ready. The StatefulSet
// controller makes the revision of the template the current one only once every pod of it is ready, and the revision is
// only of this template once the controller has observed its generation.
func replacementDone(statefulSet *appsv1.StatefulSet) bool {
	status := statefulSet.Status
	return status.ObservedGeneration >= statefulSet.Generation && status.UpdateRevision != "" &&
		status.CurrentRevision == status.UpdateRevision && status.ReadyReplicas >= 1
}

// replacingUntil is the time of replacingUntilAnnotation of the StatefulSet, and whether it has one that can be read. One
// that cannot be read was not written by the operator, and does not count.
func replacingUntil(statefulSet *appsv1.StatefulSet) (time.Time, bool) {
	value, found := statefulSet.Annotations[replacingUntilAnnotation]
	if !found {
		return time.Time{}, false
	}
	until, err := time.Parse(time.RFC3339, value)
	return until, err == nil
}

// replacementCounts says whether the replacement of the StatefulSet counts against the limit at now: it has the time of
// one that the operator can have set (setByTheOperator), the time is not past, and the replacement is not done.
func replacementCounts(statefulSet *appsv1.StatefulSet, now time.Time) (time.Time, bool) {
	until, found := replacingUntil(statefulSet)
	if !found || !setByTheOperator(until, now) || !now.Before(until) || replacementDone(statefulSet) {
		return time.Time{}, false
	}
	return until, true
}

// setByTheOperator says whether a time of a replacement is one that the operator can have set by now: no later than the
// longest bound from now, and the skew of the clocks of its replicas. A later one was written by someone else, who may write
// StatefulSets in the namespace, and would otherwise hold a place for as long as they like.
func setByTheOperator(until, now time.Time) bool {
	return !until.After(now.Add(replacementWait + longestIntervalWaitedFor + clockSkew))
}

// controlledByATreebind says whether a Treebind is the controller of the StatefulSet and the StatefulSet is its <name>-sync,
// as every StatefulSet that the operator makes. Only those count, and only those wake the Treebinds that wait: the label of
// the operator and the annotations are on any StatefulSet that someone who may write one in a watched namespace makes.
func controlledByATreebind(statefulSet *appsv1.StatefulSet) bool {
	return treebindOf(statefulSet) != nil
}

// treebindOf is the controller reference of the StatefulSet when it is a Treebind whose <name>-sync the StatefulSet is, and
// nil otherwise.
func treebindOf(statefulSet *appsv1.StatefulSet) *metav1.OwnerReference {
	owner := metav1.GetControllerOf(statefulSet)
	if owner == nil || owner.Kind != treebindKind || owner.Name+"-sync" != statefulSet.Name {
		return nil
	}
	if version, err := schema.ParseGroupVersion(owner.APIVersion); err != nil ||
		version.Group != treebindv1alpha1.GroupVersion.Group {
		return nil
	}
	return owner
}

// ofItsTreebind says whether the Treebind that the controller reference of the StatefulSet names is there with the UID that
// it names, by the reader, which is the cache of the operator. A reference can be written to any StatefulSet; the UID of
// a Treebind that is there cannot. A read that fails for another cause than a Treebind that is not there counts as one that
// is, so that the limit holds while the cache does not answer.
func ofItsTreebind(ctx context.Context, reader client.Reader, statefulSet *appsv1.StatefulSet) bool {
	owner := treebindOf(statefulSet)
	if owner == nil {
		return false
	}
	treebind := &treebindv1alpha1.Treebind{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: statefulSet.Namespace, Name: owner.Name}, treebind); err != nil {
		return !apierrors.IsNotFound(err)
	}
	return treebind.UID == owner.UID
}

// reserve counts the sync pods but the one of the StatefulSet own that are being replaced for a change of the operator's
// own, and plans the write of the template whose hash is wanted when they are fewer than limit, or the wait otherwise. A
// write is counted from here on, before the cache shows it, so that the next pass does not take the same place, and
// release takes it back when the write fails. The count and the reservation are one step, so that two passes at once
// cannot both take the last place.
func (g *replacementGate) reserve(
	ctx context.Context, reader client.Reader, treebind, own types.NamespacedName, wanted string, limit int,
	now, until time.Time,
) (replacementPlan, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	underway, err := g.underway(ctx, reader, own, now)
	if err != nil {
		return replacementPlan{}, err
	}
	if underway >= limit {
		if !g.inLine[treebind] {
			if g.inLine == nil {
				g.inLine = make(map[types.NamespacedName]bool)
			}
			g.inLine[treebind] = true
			g.waiting = append(g.waiting, treebind)
		}
		return replacementPlan{wait: true}, nil
	}
	if g.started == nil {
		g.started = make(map[types.NamespacedName]startedReplacement)
		g.replaced = make(map[types.NamespacedName]*startedReplacement)
	}
	g.replaced[own] = nil
	if before, held := g.started[own]; held {
		g.replaced[own] = &before
	}
	g.started[own] = startedReplacement{hash: wanted, until: until}
	// The Treebind stays in line until its pass went through (TreebindReconciler.Reconcile): when its write fails, the
	// pass is tried again and takes the place again before those that began to wait after it.
	return replacementPlan{write: true, staggered: true, until: until}, nil
}

// underway counts the replacements for a change of the operator's own that count at now, but the one of the StatefulSet
// own. It reads the StatefulSets of the operator from the cache, without
// copying them, and takes a replacement that this process started for one that counts until the cache shows the template
// that it wrote. The caller holds the lock.
func (g *replacementGate) underway(
	ctx context.Context, reader client.Reader, own types.NamespacedName, now time.Time,
) (int, error) {
	statefulSets := &appsv1.StatefulSetList{}
	if err := reader.List(ctx, statefulSets, client.MatchingLabels{managedByLabel: managedByOperator},
		client.UnsafeDisableDeepCopy); err != nil {
		return 0, fmt.Errorf("list the StatefulSets of the sync pods: %w", err)
	}
	count := 0
	seen := make(map[types.NamespacedName]bool, len(g.started))
	for i := range statefulSets.Items {
		statefulSet := &statefulSets.Items[i]
		key := client.ObjectKeyFromObject(statefulSet)
		seen[key] = true
		if key == own || !controlledByATreebind(statefulSet) {
			continue
		}
		if started, ok := g.started[key]; ok {
			if statefulSet.Annotations[templateHashAnnotation] != started.hash {
				// The cache has not caught up with the write.
				if now.Before(started.until) {
					count++
				}
				continue
			}
			delete(g.started, key)
		}
		if _, ok := replacementCounts(statefulSet, now); ok && ofItsTreebind(ctx, reader, statefulSet) {
			count++
		}
	}
	// A StatefulSet that the cache does not have any more was deleted, and its replacement is over.
	for key := range g.started {
		if !seen[key] {
			delete(g.started, key)
		}
	}
	return count, nil
}

// rewritten says that a write that is not staggered went through, with the template whose hash is written: a replacement
// that this process started and that the write keeps now waits for the cache to show that template, and one that the
// write does not keep is forgotten.
func (g *replacementGate) rewritten(statefulSet types.NamespacedName, written string, keep bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.replaced, statefulSet)
	started, held := g.started[statefulSet]
	switch {
	case !held:
	case keep:
		started.hash = written
		g.started[statefulSet] = started
	default:
		delete(g.started, statefulSet)
	}
}

// release gives back what the reservation of the StatefulSet took when its write failed: the replacement that the
// reservation took the place of, or none.
func (g *replacementGate) release(statefulSet types.NamespacedName) {
	g.mu.Lock()
	defer g.mu.Unlock()
	before, reserved := g.replaced[statefulSet]
	delete(g.replaced, statefulSet)
	if reserved && before != nil {
		g.started[statefulSet] = *before
		return
	}
	delete(g.started, statefulSet)
}

// written says that the write of the reservation of the StatefulSet went through, so that a later failure does not give
// back what it took the place of.
func (g *replacementGate) written(statefulSet types.NamespacedName) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.replaced, statefulSet)
}

// stopWaiting takes the Treebind out of the ones that wait, when its change no longer does, and says whether it was in
// line.
func (g *replacementGate) stopWaiting(treebind types.NamespacedName) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.inLine[treebind] {
		return false
	}
	delete(g.inLine, treebind)
	delete(g.failing, treebind)
	g.waiting = slices.DeleteFunc(g.waiting, func(key types.NamespacedName) bool { return key == treebind })
	return true
}

// failed says that a pass of the Treebind failed, so that the wake-ups pass it over while it is in line, and says whether
// it is.
func (g *replacementGate) failed(treebind types.NamespacedName) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.inLine[treebind] {
		return false
	}
	if g.failing == nil {
		g.failing = make(map[types.NamespacedName]bool)
	}
	g.failing[treebind] = true
	return true
}

// passed says that a pass of the Treebind went through and its change waits still, so that the wake-ups come to it again.
func (g *replacementGate) passed(treebind types.NamespacedName) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.failing, treebind)
}

// firstWaiting returns the requests of the first n Treebinds whose change waits, in the order in which they began to wait,
// but the ones whose last pass failed.
func (g *replacementGate) firstWaiting(n int) []reconcile.Request {
	g.mu.Lock()
	defer g.mu.Unlock()
	requests := make([]reconcile.Request, 0, min(n, len(g.waiting)))
	for _, key := range g.waiting {
		if len(requests) == n {
			break
		}
		if !g.failing[key] {
			requests = append(requests, reconcile.Request{NamespacedName: key})
		}
	}
	return requests
}

// wakeupBuffer is how many wake-ups the channel of the reconciler holds. A wake-up that does not fit is left out: the
// Treebind is woken by the next one, or looks again after replacementRecheck.
const wakeupBuffer = 256

// wakeNext asks for a pass of the first Treebinds whose change waits, as many as the limit, through the channel of the
// reconciler, without waiting for room in it.
func (r *TreebindReconciler) wakeNext() {
	if r.wakeups == nil || r.AgentMaxUnavailable <= 0 {
		return
	}
	for _, request := range r.gate.firstWaiting(r.AgentMaxUnavailable) {
		treebind := &treebindv1alpha1.Treebind{ObjectMeta: metav1.ObjectMeta{Namespace: request.Namespace, Name: request.Name}}
		select {
		case r.wakeups <- event.GenericEvent{Object: treebind}:
		default:
		}
	}
}

// wakeWaiting asks for a pass of the first Treebinds whose change waits, as many as the limit, when a change of a
// StatefulSet, from before to after, ends a replacement for a change of the operator's own (replacementEnded). Every other
// change of a StatefulSet wakes none, and the reconcile of its own Treebind is asked for as always.
func (r *TreebindReconciler) wakeWaiting() handler.Funcs {
	wake := func(before, after client.Object, queue workqueue.TypedRateLimitingInterface[reconcile.Request]) {
		if r.AgentMaxUnavailable <= 0 {
			return
		}
		was, _ := before.(*appsv1.StatefulSet)
		is, _ := after.(*appsv1.StatefulSet)
		if !replacementEnded(was, is, r.clock()) {
			return
		}
		for _, request := range r.gate.firstWaiting(r.AgentMaxUnavailable) {
			queue.Add(request)
		}
	}
	return handler.Funcs{
		UpdateFunc: func(_ context.Context, e event.UpdateEvent, queue workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			wake(e.ObjectOld, e.ObjectNew, queue)
		},
		DeleteFunc: func(_ context.Context, e event.DeleteEvent, queue workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			wake(e.Object, nil, queue)
		},
	}
}

// replacementEnded says whether a change of a StatefulSet, from before to after, nil when it was deleted, ends a replacement
// for a change of the operator's own: before, a Treebind controlled it and it had a time that the operator can have set
// and a pod that was not ready yet, and after, its pod of the new template is ready, its time was taken away or it was
// deleted with its Treebind. The pass of its Treebind takes the time away also when it is past (recheckAfter), so a
// replacement that is late wakes the Treebinds that wait too, and they need not look at its time themselves.
func replacementEnded(before, after *appsv1.StatefulSet, now time.Time) bool {
	if before == nil || !controlledByATreebind(before) || replacementDone(before) {
		return false
	}
	if until, found := replacingUntil(before); !found || !setByTheOperator(until, now) {
		return false
	}
	if after == nil {
		return true
	}
	if _, timed := after.Annotations[replacingUntilAnnotation]; !timed {
		return true
	}
	return replacementDone(after)
}

// applyReplacement writes into the StatefulSet what the plan says, with the template and the annotations of desired, and
// names the generation of the spec that the template is of: the one of the Treebind, whose spec gives the template that is
// written or that is there already, and whose spec is the one of a template that waits for a change of the operator's own
// (decideReplacement). Only a replacement for a change of the operator's own has a time, which a write that keeps it leaves.
func applyReplacement(statefulSet, desired *appsv1.StatefulSet, plan replacementPlan, generation int64) {
	switch {
	case plan.write:
		statefulSet.Spec.Template = desired.Spec.Template
		statefulSet.Annotations = mergeMap(statefulSet.Annotations, desired.Annotations)
		switch {
		case plan.staggered:
			statefulSet.Annotations[replacingUntilAnnotation] = plan.until.UTC().Format(time.RFC3339)
		case !plan.keep:
			delete(statefulSet.Annotations, replacingUntilAnnotation)
		}
	case plan.finished:
		delete(statefulSet.Annotations, replacingUntilAnnotation)
	}
	if plan.unmarked {
		return
	}
	statefulSet.Annotations = mergeMap(statefulSet.Annotations,
		map[string]string{templateGenerationAnnotation: strconv.FormatInt(generation, 10)})
}

// atOnce is the plan of a write of the template at once, not for a change of the operator's own, over the StatefulSet as it
// is: a replacement for such a change that it has under way goes on counting, because the template that is written carries
// that change still and its pod is not ready, and one that is over is finished as finishedReplacement says.
func atOnce(statefulSet *appsv1.StatefulSet, now time.Time) replacementPlan {
	if _, counts := replacementCounts(statefulSet, now); counts {
		return replacementPlan{write: true, keep: true}
	}
	plan := finishedReplacement(statefulSet, now)
	plan.write = true
	return plan
}

// finishedReplacement plans the end of the replacement of a StatefulSet whose template is the one that the spec and the
// settings give: when it counted and is done, or its time is past, the time is taken away, and late says that its pod
// was not ready in time.
func finishedReplacement(statefulSet *appsv1.StatefulSet, now time.Time) replacementPlan {
	until, found := replacingUntil(statefulSet)
	// A time that the operator cannot have set is taken away like one that cannot be read, and is not a late replacement.
	found = found && setByTheOperator(until, now)
	if _, present := statefulSet.Annotations[replacingUntilAnnotation]; !present {
		return replacementPlan{}
	}
	done := replacementDone(statefulSet)
	if found && !done && now.Before(until) {
		return replacementPlan{}
	}
	return replacementPlan{finished: true, late: found && !done, until: until}
}

// recordReplacement records on the Treebind the event of what a pass that wrote the StatefulSet did with a replacement for
// a change of the operator's own: that it began, with how long the next ones wait for it at most, or that its pod was not
// ready by the time that the StatefulSet had for it. That time was set when the replacement began, from the sync interval
// of then, so the warning names it and not a bound made from the interval of now.
func (r *TreebindReconciler) recordReplacement(treebind *treebindv1alpha1.Treebind, plan replacementPlan) {
	if r.Recorder == nil {
		return
	}
	switch {
	case plan.staggered:
		r.Recorder.Eventf(treebind, nil, corev1.EventTypeNormal, ReasonSyncPodReplacementStarted, replaceAction,
			"Replacing the sync pod for a change of the operator's own, such as a new agent image, with at most %s "+
				"replaced at a time for such a change. The next ones wait until this one is ready, or for %s",
			syncPods(r.AgentMaxUnavailable), replacementBound(treebind))
	case plan.late:
		r.Recorder.Eventf(treebind, nil, corev1.EventTypeWarning, ReasonSyncPodReplacementLate, replaceAction,
			"The sync pod that replaced the one before for a change of the operator's own was not ready by %s, %d minutes "+
				"and the sync interval, at most %d minutes of it, after it was made, so the next sync pods are replaced "+
				"without waiting for it. Ready and kubectl describe pod %s-0 say why",
			plan.until.UTC().Format(time.RFC3339), int(replacementWait/time.Minute),
			int(longestIntervalWaitedFor/time.Minute), syncName(treebind))
	}
}

// waitingMessage is what the message of Ready says of a Treebind whose change waits.
func waitingMessage(limit int) string {
	verb := " are"
	if limit == 1 {
		verb = " is"
	}
	return "; a change of the operator's own, such as a new agent image, waits to replace it, because at most " +
		syncPods(limit) + verb + " replaced at a time for such a change"
}

// syncPods is a number of sync pods in words: 1 sync pod, 2 sync pods.
func syncPods(n int) string {
	if n == 1 {
		return "1 sync pod"
	}
	return strconv.Itoa(n) + " sync pods"
}

// recheckAfter is how soon a pass should look again at a Treebind for its replacement: at the time of its own replacement,
// so that the pass takes it away when it is past and wakes the ones that wait, and about replacementRecheck for a change
// that waits. Zero says that nothing asks for a pass.
func recheckAfter(plan replacementPlan, own time.Time, now time.Time) time.Duration {
	var after time.Duration
	at := func(when time.Time) {
		if when.IsZero() {
			return
		}
		// A second past the time, so that the pass finds it past.
		wait := max(when.Sub(now)+time.Second, time.Second)
		if after == 0 || wait < after {
			after = wait
		}
	}
	if plan.wait {
		after = jittered(replacementRecheck)
	}
	at(own)
	return after
}
