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
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	agentconfig "github.com/mohanedmoh/treebind/internal/agent/config"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// The image of the agent after an upgrade of the operator, in the tests of the replacements for a change of the operator's
// own (replacement.go).
const upgradedImage = "example.com/treebind-agent:v2"

// The namespace of the StatefulSets of the tests of the gate alone, and the hashes of a template before and after a change,
// which stand for the revisions of the StatefulSet as well.
const (
	gateNamespace = "gate"
	oldTemplate   = "template-before"
	newTemplate   = "template-after"
)

var _ = Describe("Replacing the sync pods for a change of the operator's own", func() {
	ctx := context.Background()
	var (
		namespace string
		spaces    int
		clock     time.Time
		recorder  *capturedEvents
		metrics   *Metrics
	)

	BeforeEach(func() {
		spaces++
		namespace = fmt.Sprintf("replace-%d", spaces)
		Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}})).To(Succeed())
		clock = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
		recorder = &capturedEvents{}
		var err error
		metrics, err = NewMetrics(prometheus.NewRegistry())
		Expect(err).NotTo(HaveOccurred())
	})

	AfterEach(func() {
		// envtest has no garbage collector, and the count of the replacements reads the StatefulSets of every namespace.
		for _, list := range []client.ObjectList{
			&treebindv1alpha1.TreebindList{}, &appsv1.StatefulSetList{}, &corev1.ServiceList{}, &corev1.ConfigMapList{},
		} {
			Expect(k8sClient.List(ctx, list, client.InNamespace(namespace))).To(Succeed())
			Expect(meta.EachListItem(list, func(object runtime.Object) error {
				return client.IgnoreNotFound(k8sClient.Delete(ctx, object.(client.Object)))
			})).To(Succeed())
		}
	})

	// operator is the reconcile of the spec of an operator with the image and the limit. Each call is a new process,
	// which remembers nothing of the one before.
	operator := func(image string, limit int) *TreebindReconciler {
		return &TreebindReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), AgentImage: image, AgentMaxUnavailable: limit,
			StatusIssuer: testIssuer, StatusSubject: testSubject, StatusKeys: newTestPublisher(), Metrics: metrics,
			Recorder: recorder, now: func() time.Time { return clock },
		}
	}
	key := func(name string) types.NamespacedName { return types.NamespacedName{Namespace: namespace, Name: name} }
	syncKey := func(name string) types.NamespacedName { return key(name + "-sync") }
	names := func(n int) []string {
		all := make([]string, 0, n)
		for i := range n {
			all = append(all, fmt.Sprintf("tb-%d", i))
		}
		return all
	}
	create := func(name string) {
		GinkgoHelper()
		treebind := newTreebind(name)
		treebind.Namespace = namespace
		Expect(k8sClient.Create(ctx, treebind)).To(Succeed())
	}
	get := func(name string) *treebindv1alpha1.Treebind {
		GinkgoHelper()
		treebind := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key(name), treebind)).To(Succeed())
		return treebind
	}
	statefulSet := func(name string) *appsv1.StatefulSet {
		GinkgoHelper()
		got := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, syncKey(name), got)).To(Succeed())
		return got
	}
	pass := func(reconciler *TreebindReconciler, name string) reconcile.Result {
		GinkgoHelper()
		result, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key(name)})
		Expect(err).NotTo(HaveOccurred())
		return result
	}
	passAll := func(reconciler *TreebindReconciler, all []string) {
		GinkgoHelper()
		for _, name := range all {
			pass(reconciler, name)
		}
	}
	// pod plays the StatefulSet controller and the kubelet for the template that the StatefulSet has now: it has seen it,
	// and its pod is ready or not. The revision of the template is the current one once its pod is ready, and the one
	// before stays current until then.
	pod := func(name string, ready bool) {
		GinkgoHelper()
		got := statefulSet(name)
		revision := fmt.Sprintf("%s-%d", got.Name, got.Generation)
		got.Status.ObservedGeneration = got.Generation
		got.Status.Replicas = 1
		got.Status.UpdateRevision = revision
		got.Status.ReadyReplicas = 0
		if ready {
			got.Status.ReadyReplicas, got.Status.UpdatedReplicas, got.Status.CurrentReplicas = 1, 1, 1
			got.Status.CurrentRevision = revision
		}
		Expect(k8sClient.Status().Update(ctx, got)).To(Succeed())
	}
	imageOf := func(name string) string {
		GinkgoHelper()
		return statefulSet(name).Spec.Template.Spec.Containers[0].Image
	}
	// replacing are the Treebinds whose sync pod is being replaced for the change of the operator's own: their template has
	// the new image and its pod is not ready yet.
	replacing := func(all []string) []string {
		GinkgoHelper()
		var got []string
		for _, name := range all {
			if imageOf(name) == upgradedImage && !replacementDone(statefulSet(name)) {
				got = append(got, name)
			}
		}
		return got
	}
	upgraded := func(all []string) []string {
		GinkgoHelper()
		var got []string
		for _, name := range all {
			if imageOf(name) == upgradedImage {
				got = append(got, name)
			}
		}
		return got
	}
	ready := func(name string) metav1.Condition {
		GinkgoHelper()
		condition := meta.FindStatusCondition(get(name).Status.Conditions, treebindv1alpha1.ConditionReady)
		Expect(condition).NotTo(BeNil())
		return *condition
	}
	eventsOf := func(reason string) []types.NamespacedName {
		var got []types.NamespacedName
		for _, event := range recorder.taken() {
			if event.reason == reason {
				got = append(got, event.regarding)
			}
		}
		return got
	}
	// running makes the Treebinds and their sync pods with the operator before the upgrade, all of them ready.
	running := func(all []string) {
		GinkgoHelper()
		before := operator(testImage, 0)
		for _, name := range all {
			create(name)
		}
		passAll(before, all)
		for _, name := range all {
			Expect(imageOf(name)).To(Equal(testImage))
			pod(name, true)
		}
		passAll(before, all)
	}

	It("replaces at most the limit at a time, the next ones when those are ready, and goes on from the cluster after a restart", func() {
		const limit = 2
		all := names(6)
		running(all)

		By("the upgrade: a new agent image")
		upgrade := operator(upgradedImage, limit)
		passAll(upgrade, all)
		started := replacing(all)
		Expect(started).To(HaveLen(limit))
		Expect(eventsOf(ReasonSyncPodReplacementStarted)).To(ConsistOf(key(started[0]), key(started[1])))
		for _, name := range all {
			Expect(statefulSet(name).Annotations).To(HaveKeyWithValue(templateGenerationAnnotation,
				strconv.FormatInt(get(name).Generation, 10)), "the template of %s is of the spec as it is", name)
			if slices.Contains(started, name) {
				Expect(statefulSet(name).Annotations).To(HaveKey(replacingUntilAnnotation))
				continue
			}
			Expect(imageOf(name)).To(Equal(testImage), "%s was replaced beyond the limit", name)
			waits := ready(name)
			Expect(waits.Status).To(Equal(metav1.ConditionTrue), "the sync pod that waits still runs")
			Expect(waits.Message).To(ContainSubstring("waits to replace it"))
			Expect(waits.Message).To(ContainSubstring("at most 2 sync pods are replaced at a time"))
		}

		By("passes while the two are replaced replace no more")
		for _, name := range started {
			pod(name, false)
		}
		passAll(upgrade, all)
		Expect(replacing(all)).To(ConsistOf(started))

		By("an operator that restarts, or another replica that takes the lead, counts what the cluster says")
		upgrade = operator(upgradedImage, limit)
		passAll(upgrade, all)
		Expect(replacing(all)).To(ConsistOf(started))
		Expect(upgraded(all)).To(HaveLen(limit))

		By("one is ready: the first that waits is woken, and takes its place")
		pod(started[0], true)
		woken := upgrade.gate.firstWaiting(limit)
		Expect(woken).To(HaveLen(limit))
		for _, request := range woken {
			Expect(request.Namespace).To(Equal(namespace))
			pass(upgrade, request.Name)
		}
		Expect(replacing(all)).To(HaveLen(limit))
		Expect(upgraded(all)).To(HaveLen(limit + 1))

		By("its own pass takes the time of the replacement that is over away, and says nothing of it")
		pass(upgrade, started[0])
		Expect(statefulSet(started[0]).Annotations).NotTo(HaveKey(replacingUntilAnnotation))
		Expect(eventsOf(ReasonSyncPodReplacementLate)).To(BeEmpty())

		By("and so on, never more than the limit at a time, until every sync pod has the new image")
		for range all {
			for _, name := range replacing(all) {
				pod(name, true)
			}
			passAll(upgrade, all)
			Expect(len(replacing(all))).To(BeNumerically("<=", limit))
		}
		Expect(upgraded(all)).To(ConsistOf(all))
		for _, name := range replacing(all) {
			pod(name, true)
		}
		passAll(upgrade, all)
		for _, name := range all {
			Expect(statefulSet(name).Annotations).NotTo(HaveKey(replacingUntilAnnotation))
			Expect(ready(name).Message).NotTo(ContainSubstring("waits"))
		}
		Expect(eventsOf(ReasonSyncPodReplacementStarted)).To(HaveLen(len(all)))
	})

	// withInterval gives the Treebind another sync interval with the operator before the upgrade, and its pod of the new
	// template is ready.
	withInterval := func(name, interval string) {
		GinkgoHelper()
		duration, err := time.ParseDuration(interval)
		Expect(err).NotTo(HaveOccurred())
		edited := get(name)
		edited.Spec.Sync.Interval = &metav1.Duration{Duration: duration}
		Expect(k8sClient.Update(ctx, edited)).To(Succeed())
		pass(operator(testImage, 0), name)
		pod(name, true)
		pass(operator(testImage, 0), name)
	}

	It("bounds how long a replacement counts whatever the sync interval, and never past the largest one", func() {
		all := names(3)
		running(all)
		withInterval(all[0], "8760h")
		withInterval(all[1], "2562047h47m")
		upgrade := operator(upgradedImage, 1)

		By("a Treebind that pulls once a year holds its place for the bound, and not for a year")
		pass(upgrade, all[0])
		Expect(imageOf(all[0])).To(Equal(upgradedImage))
		until, err := time.Parse(time.RFC3339, statefulSet(all[0]).Annotations[replacingUntilAnnotation])
		Expect(err).NotTo(HaveOccurred())
		Expect(until.Sub(clock)).To(BeNumerically("<=", replacementWait+longestIntervalWaitedFor))

		By("one whose interval is near the largest duration takes its turn, and its time is not in the past")
		clock = until
		pass(upgrade, all[1])
		Expect(imageOf(all[1])).To(Equal(upgradedImage))
		pod(all[1], false)
		pass(upgrade, all[2])
		Expect(imageOf(all[2])).To(Equal(testImage), "a replacement whose time overflowed into the past did not count")
	})

	It("counts no StatefulSet that a Treebind does not control, whatever its labels and annotations say", func() {
		const intruderName = "intruder"
		all := names(1)
		running(all)
		labels := map[string]string{appLabelKey: intruderName}
		none := int32(0)
		intruder := &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{
				Name: intruderName, Namespace: namespace,
				Labels:      map[string]string{managedByLabel: managedByOperator},
				Annotations: map[string]string{replacingUntilAnnotation: "2999-01-01T00:00:00Z"},
			},
			Spec: appsv1.StatefulSetSpec{
				Replicas: &none,
				Selector: &metav1.LabelSelector{MatchLabels: labels},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: labels},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: intruderName, Image: testImage}}},
				},
			},
		}
		Expect(k8sClient.Create(ctx, intruder)).To(Succeed())

		upgrade := operator(upgradedImage, 1)
		pass(upgrade, all[0])
		Expect(imageOf(all[0])).To(Equal(upgradedImage), "a StatefulSet that no Treebind controls took the place")
	})

	It("does not hold the others back for ever behind a sync pod that does not become ready", func() {
		all := names(3)
		running(all)
		upgrade := operator(upgradedImage, 1)
		passAll(upgrade, all)
		stuck := replacing(all)
		Expect(stuck).To(HaveLen(1))
		pod(stuck[0], false)
		var waiting string
		for _, name := range all {
			if name != stuck[0] {
				waiting = name
			}
		}

		By("a Treebind that waits is looked at again when the replacement stops counting")
		result := pass(upgrade, waiting)
		bound := replacementBound(get(stuck[0]))
		Expect(result.RequeueAfter).To(BeNumerically("<=", replacementRecheck*6/5))
		Expect(imageOf(waiting)).To(Equal(testImage))

		By("past its time it no longer counts")
		clock = clock.Add(bound + time.Second)
		pass(upgrade, waiting)
		Expect(imageOf(waiting)).To(Equal(upgradedImage))

		By("and the pass of its own Treebind takes the time away, and warns with the time that the StatefulSet had")
		until := statefulSet(stuck[0]).Annotations[replacingUntilAnnotation]
		Expect(until).NotTo(BeEmpty())
		pass(upgrade, stuck[0])
		Expect(statefulSet(stuck[0]).Annotations).NotTo(HaveKey(replacingUntilAnnotation))
		Expect(eventsOf(ReasonSyncPodReplacementLate)).To(ConsistOf(key(stuck[0])))
		late := recorder.taken()[len(recorder.taken())-1]
		Expect(late.eventType).To(Equal(corev1.EventTypeWarning))
		Expect(late.note).To(ContainSubstring(stuck[0] + "-sync-0"))
		// The time of the annotation, and not one made from the interval that the spec has now, which can be another.
		Expect(late.note).To(ContainSubstring(until))
	})

	It("applies a change of the spec at once, to a Treebind whose change of the operator's own waits", func() {
		all := names(2)
		running(all)
		upgrade := operator(upgradedImage, 1)
		passAll(upgrade, all)
		first := replacing(all)
		Expect(first).To(HaveLen(1))
		other := all[0]
		if other == first[0] {
			other = all[1]
		}
		Expect(ready(other).Message).To(ContainSubstring("waits"))

		changed := get(other)
		changed.Spec.Sync.Interval = &metav1.Duration{Duration: time.Minute}
		Expect(k8sClient.Update(ctx, changed)).To(Succeed())
		pass(upgrade, other)

		Expect(imageOf(other)).To(Equal(upgradedImage), "the change of the spec waited")
		Expect(statefulSet(other).Annotations).NotTo(HaveKey(replacingUntilAnnotation), "a change of the spec counted")
		Expect(statefulSet(other).Annotations).To(HaveKeyWithValue(templateGenerationAnnotation,
			strconv.FormatInt(get(other).Generation, 10)))
		Expect(eventsOf(ReasonSyncPodReplacementStarted)).To(ConsistOf(key(first[0])))
		Expect(ready(other).Message).NotTo(ContainSubstring("waits"))
	})

	It("replaces a sync pod that is not ready at once and does not count it, and makes a new Treebind's at once", func() {
		all := names(2)
		running(all)
		pod(all[1], false)
		upgrade := operator(upgradedImage, 1)

		pass(upgrade, all[1])
		Expect(imageOf(all[1])).To(Equal(upgradedImage))
		Expect(statefulSet(all[1]).Annotations).NotTo(HaveKey(replacingUntilAnnotation))
		pass(upgrade, all[0])
		Expect(imageOf(all[0])).To(Equal(upgradedImage), "a sync pod that was not ready took the place")
		Expect(statefulSet(all[0]).Annotations).To(HaveKey(replacingUntilAnnotation))

		By("a Treebind made while the place is taken")
		create("tb-new")
		pass(upgrade, "tb-new")
		Expect(imageOf("tb-new")).To(Equal(upgradedImage))
		Expect(statefulSet("tb-new").Annotations).NotTo(HaveKey(replacingUntilAnnotation))
	})

	// failingWrites makes the reconciler's writes of StatefulSets fail as an API server that answers 500 does, an error that
	// the reconcile reports in Ready and does not take for one that a retry cures.
	failingWrites := func(reconciler *TreebindReconciler) {
		GinkgoHelper()
		watching, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		reconciler.Client = interceptor.NewClient(watching, interceptor.Funcs{
			Update: func(ctx context.Context, c client.WithWatch, object client.Object, opts ...client.UpdateOption) error {
				if _, ok := object.(*appsv1.StatefulSet); ok {
					return apierrors.NewInternalError(errors.New("the API server failed"))
				}
				return c.Update(ctx, object, opts...)
			},
		})
	}
	envOf := func(name, variable string) string {
		GinkgoHelper()
		for _, env := range statefulSet(name).Spec.Template.Spec.Containers[0].Env {
			if env.Name == variable {
				return env.Value
			}
		}
		return ""
	}

	It("applies a change of the spec at once also when its first write failed and its generation was observed", func() {
		all := names(2)
		running(all)
		upgrade := operator(upgradedImage, 1)
		changed, other := all[0], all[1]
		pass(upgrade, other)
		Expect(replacing(all)).To(ConsistOf(other), "the other Treebind did not take the place")

		edited := get(changed)
		edited.Spec.Sync.Interval = &metav1.Duration{Duration: time.Minute}
		Expect(k8sClient.Update(ctx, edited)).To(Succeed())
		failingWrites(upgrade)
		_, err := upgrade.Reconcile(ctx, reconcile.Request{NamespacedName: key(changed)})
		Expect(err).To(HaveOccurred())
		upgrade.Client = k8sClient
		Expect(get(changed).Status.ObservedGeneration).To(Equal(get(changed).Generation),
			"the reconcile no longer writes the generation of a pass that failed, and this spec does not test what it says")

		pass(upgrade, changed)
		Expect(envOf(changed, agentconfig.EnvSyncInterval)).To(Equal("1m0s"), "the change of the spec waits for its turn")
		Expect(imageOf(changed)).To(Equal(upgradedImage))
		Expect(ready(changed).Message).NotTo(ContainSubstring("waits"))
	})

	It("replaces every sync pod at once for a new issuer or subject of the operator's token, which a pod that waits refuses", func() {
		all := names(2)
		running(all)
		renamed := operator(testImage, 1)
		renamed.StatusSubject = "system:serviceaccount:treebind-system:treebind-renamed"
		passAll(renamed, all)
		for _, name := range all {
			Expect(envOf(name, agentconfig.EnvStatusSubject)).To(Equal(renamed.StatusSubject),
				"the sync pod of %s waits, and refuses the token of the operator until its turn", name)
			Expect(ready(name).Message).NotTo(ContainSubstring("waits"))
		}
		Expect(eventsOf(ReasonSyncPodReplacementStarted)).To(BeEmpty())

		By("and for a new issuer")
		reissued := operator(testImage, 1)
		reissued.StatusSubject = renamed.StatusSubject
		reissued.StatusIssuer = "https://issuer.example.com"
		passAll(reissued, all)
		for _, name := range all {
			Expect(envOf(name, agentconfig.EnvStatusIssuer)).To(Equal(reissued.StatusIssuer))
		}
	})

	// legacy takes from the StatefulSet of the Treebind what this release adds, as a StatefulSet of a release before it has.
	legacy := func(name string) {
		GinkgoHelper()
		got := statefulSet(name)
		delete(got.Annotations, templateGenerationAnnotation)
		Expect(k8sClient.Update(ctx, got)).To(Succeed())
	}
	// pollOf is the Synced condition after a poll of the agent of the Treebind that reports the template its StatefulSet has.
	pollOf := func(name string) *metav1.Condition {
		GinkgoHelper()
		agents := &fakeAgents{}
		poller := &StatusPollerReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), Agents: agents, StatusKeys: newTestPublisher(),
			AgentImage: upgradedImage, StatusIssuer: testIssuer, StatusSubject: testSubject,
			Recorder: recorder, Metrics: metrics,
		}
		report := syncReport(get(name).Spec.Sync.Direction, strings.Repeat("a", 40))
		report.Treebind = status.Treebind{Namespace: namespace, Name: name}
		report.TemplateHash = templateHashOf(statefulSet(name).Spec.Template)
		agents.answer(report)
		_, err := poller.Reconcile(ctx, reconcile.Request{NamespacedName: key(name)})
		Expect(err).NotTo(HaveOccurred())
		return meta.FindStatusCondition(get(name).Status.Conditions, treebindv1alpha1.ConditionSynced)
	}

	It("takes the template of an older release for one of the spec only when it is, and says so only then", func() {
		all := names(3)
		running(all)
		failed, busy, unchanged := all[0], all[1], all[2]
		for _, name := range all {
			legacy(name)
		}
		By("a change of the spec whose write failed under the release before, which wrote its generation all the same")
		edited := get(failed)
		edited.Spec.Sync.Interval = &metav1.Duration{Duration: time.Minute}
		Expect(k8sClient.Update(ctx, edited)).To(Succeed())
		observed := get(failed)
		observed.Status.ObservedGeneration = observed.Generation
		Expect(k8sClient.Status().Update(ctx, observed)).To(Succeed())

		upgrade := operator(upgradedImage, 1)
		pass(upgrade, busy)
		Expect(replacing(all)).To(ConsistOf(busy))
		pass(upgrade, failed)
		pass(upgrade, unchanged)

		By("the template that is of the spec before is not said to be of this one, so its reports are of another")
		Expect(statefulSet(failed).Annotations).NotTo(HaveKeyWithValue(templateGenerationAnnotation,
			strconv.FormatInt(get(failed).Generation, 10)))
		Expect(pollOf(failed)).To(HaveField("Reason", treebindv1alpha1.ReasonAgentOutdated))

		By("the one that is of the spec waits, and its reports count")
		Expect(imageOf(unchanged)).To(Equal(testImage))
		Expect(statefulSet(unchanged).Annotations).To(HaveKeyWithValue(templateGenerationAnnotation,
			strconv.FormatInt(get(unchanged).Generation, 10)))
		Expect(pollOf(unchanged)).To(HaveField("Reason", treebindv1alpha1.ReasonInSync))
	})

	It("does not take a change of the placement for the operator's own when the claim could not be read in its pass", func() {
		claim := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: testClaimName, Namespace: namespace},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
				},
			},
		}
		Expect(k8sClient.Create(ctx, claim)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, claim))).To(Succeed()) })
		all := names(2)
		running(all)
		placed, busy := all[0], all[1]
		upgrade := operator(upgradedImage, 1)
		upgrade.APIReader = k8sClient
		pass(upgrade, busy)
		Expect(replacing(all)).To(ConsistOf(busy))

		By("a change of the placement, in a pass that cannot read the claim")
		edited := get(placed)
		edited.Spec.Placement.AppSelector = appSelector()
		Expect(k8sClient.Update(ctx, edited)).To(Succeed())
		watching, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		upgrade.APIReader = interceptor.NewClient(watching, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, object client.Object,
				opts ...client.GetOption) error {
				if _, ok := object.(*corev1.PersistentVolumeClaim); ok {
					return apierrors.NewTimeoutError("the API server did not answer", 1)
				}
				return c.Get(ctx, key, object, opts...)
			},
		})
		_, err = upgrade.Reconcile(ctx, reconcile.Request{NamespacedName: key(placed)})
		Expect(err).To(HaveOccurred())
		Expect(statefulSet(placed).Spec.Template.Spec.Affinity).To(BeNil(), "the pass that could not read the claim set it")
		// The claim can stay unreadable for longer than the new pod takes to be ready.
		pod(placed, true)

		By("the next pass reads the claim, and applies the placement at once")
		upgrade.APIReader = k8sClient
		pass(upgrade, placed)
		Expect(statefulSet(placed).Spec.Template.Spec.Affinity).NotTo(BeNil(), "the change of the placement waits for its turn")
		Expect(ready(placed).Message).NotTo(ContainSubstring("waits"))
		Expect(eventsOf(ReasonSyncPodReplacementStarted)).To(ConsistOf(key(busy)))
	})

	It("writes at once a change of the placement that an older release did not write, whatever its status says", func() {
		claim := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: testClaimName, Namespace: namespace},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
				},
			},
		}
		Expect(k8sClient.Create(ctx, claim)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, claim))).To(Succeed()) })
		all := names(3)
		running(all)
		observed, unobserved, busy := all[0], all[1], all[2]
		for _, name := range all {
			legacy(name)
		}
		for _, name := range []string{observed, unobserved} {
			edited := get(name)
			edited.Spec.Placement.AppSelector = appSelector()
			Expect(k8sClient.Update(ctx, edited)).To(Succeed())
		}
		// The release before failed to write the one, and wrote its generation all the same.
		marked := get(observed)
		marked.Status.ObservedGeneration = marked.Generation
		Expect(k8sClient.Status().Update(ctx, marked)).To(Succeed())

		upgrade := operator(upgradedImage, 1)
		upgrade.APIReader = k8sClient
		pass(upgrade, busy)
		Expect(replacing(all)).To(ConsistOf(busy))
		pass(upgrade, observed)
		pass(upgrade, unobserved)

		for _, name := range []string{observed, unobserved} {
			Expect(statefulSet(name).Spec.Template.Spec.Affinity).NotTo(BeNil(), "the placement of %s waits for its turn", name)
			Expect(ready(name).Message).NotTo(ContainSubstring("waits"))
		}
		Expect(eventsOf(ReasonSyncPodReplacementStarted)).To(ConsistOf(key(busy)))
	})

	It("takes the reports of a template of an older release of the spec before the reconcile has marked it", func() {
		all := names(1)
		running(all)
		legacy(all[0])
		// The poller of the new operator comes before the reconcile of the spec has been through this Treebind.
		Expect(pollOf(all[0])).To(HaveField("Reason", treebindv1alpha1.ReasonInSync))
	})

	It("keeps counting a replacement under way when a change of the spec writes the template again", func() {
		all := names(2)
		running(all)
		upgrade := operator(upgradedImage, 1)
		replaced, other := all[0], all[1]
		pass(upgrade, replaced)
		Expect(replacing(all)).To(ConsistOf(replaced))
		pod(replaced, false)
		until := statefulSet(replaced).Annotations[replacingUntilAnnotation]

		By("a change of the spec of the Treebind whose sync pod is being replaced")
		edited := get(replaced)
		edited.Spec.Sync.Interval = &metav1.Duration{Duration: time.Minute}
		Expect(k8sClient.Update(ctx, edited)).To(Succeed())
		pass(upgrade, replaced)
		Expect(envOf(replaced, agentconfig.EnvSyncInterval)).To(Equal("1m0s"))
		Expect(statefulSet(replaced).Annotations).To(HaveKeyWithValue(replacingUntilAnnotation, until),
			"the new template still carries the change of the operator, and its pod is not ready")

		pass(upgrade, other)
		Expect(imageOf(other)).To(Equal(testImage), "the place of a replacement that is not over was given away")

		By("the pod of the new template is ready: the replacement is over, and the next one goes")
		pod(replaced, true)
		pass(upgrade, replaced)
		Expect(statefulSet(replaced).Annotations).NotTo(HaveKey(replacingUntilAnnotation))
		Expect(eventsOf(ReasonSyncPodReplacementLate)).To(BeEmpty())
		pass(upgrade, other)
		Expect(imageOf(other)).To(Equal(upgradedImage))
	})

	It("leaves the marks of the spec as they should be once the operator's own change is taken back", func() {
		all := names(2)
		running(all)
		upgrade := operator(upgradedImage, 1)
		passAll(upgrade, all)
		replaced := replacing(all)
		Expect(replaced).To(HaveLen(1))
		waiting := all[0]
		if replaced[0] == waiting {
			waiting = all[1]
		}
		pod(replaced[0], false)
		Expect(ready(waiting).Message).To(ContainSubstring("waits"))
		until := statefulSet(replaced[0]).Annotations[replacingUntilAnnotation]

		By("the operator is rolled back before the turn of the Treebind that waits came")
		rolledBack := operator(testImage, 1)
		passAll(rolledBack, all)
		generationOf := func(name string) string { return strconv.FormatInt(get(name).Generation, 10) }

		By("the one that waited keeps its template, which is of its spec, and waits no more")
		Expect(imageOf(waiting)).To(Equal(testImage))
		Expect(statefulSet(waiting).Annotations).To(HaveKeyWithValue(templateGenerationAnnotation, generationOf(waiting)))
		Expect(statefulSet(waiting).Annotations).NotTo(HaveKey(replacingUntilAnnotation))
		Expect(ready(waiting).Message).NotTo(ContainSubstring("waits"))
		Expect(rolledBack.gate.firstWaiting(5)).To(BeEmpty())

		By("the one that was being replaced gets the image before at once, and counts until its pod is ready")
		Expect(imageOf(replaced[0])).To(Equal(testImage))
		Expect(statefulSet(replaced[0]).Annotations).To(HaveKeyWithValue(templateGenerationAnnotation,
			generationOf(replaced[0])))
		Expect(statefulSet(replaced[0]).Annotations).To(HaveKeyWithValue(replacingUntilAnnotation, until))
		pod(replaced[0], true)
		pass(rolledBack, replaced[0])
		Expect(statefulSet(replaced[0]).Annotations).NotTo(HaveKey(replacingUntilAnnotation))
		Expect(eventsOf(ReasonSyncPodReplacementLate)).To(BeEmpty())
	})

	It("keeps the place in line of a Treebind whose pass failed while its change waits", func() {
		all := names(2)
		running(all)
		upgrade := operator(upgradedImage, 1)
		passAll(upgrade, all)
		Expect(replacing(all)).To(HaveLen(1))
		waiting := all[0]
		if replacing(all)[0] == waiting {
			waiting = all[1]
		}
		Expect(upgrade.gate.firstWaiting(5)).To(ConsistOf(reconcile.Request{NamespacedName: key(waiting)}))

		By("a pass that has to write the StatefulSet, and whose write fails")
		scaled := statefulSet(waiting)
		two := int32(2)
		scaled.Spec.Replicas = &two
		Expect(k8sClient.Update(ctx, scaled)).To(Succeed())
		// Its sync pod is ready still, by a status of the StatefulSet controller of the new generation.
		pod(waiting, true)
		failingWrites(upgrade)
		_, err := upgrade.Reconcile(ctx, reconcile.Request{NamespacedName: key(waiting)})
		Expect(err).To(HaveOccurred())
		upgrade.Client = k8sClient

		Expect(upgrade.gate.waiting).To(ConsistOf(key(waiting)), "the Treebind lost its place in line for a write that failed")
		Expect(upgrade.gate.firstWaiting(5)).To(BeEmpty(), "a Treebind whose pass failed is woken")

		By("a pass that goes through, and still waits, makes it one to wake again")
		pass(upgrade, waiting)
		Expect(upgrade.gate.firstWaiting(5)).To(ConsistOf(reconcile.Request{NamespacedName: key(waiting)}))
	})

	// inLine makes three Treebinds and upgrades the operator with a limit of 1: the first is being replaced, and the other two
	// wait in the order of their names.
	inLine := func() (*TreebindReconciler, []string) {
		GinkgoHelper()
		all := names(3)
		running(all)
		upgrade := operator(upgradedImage, 1)
		passAll(upgrade, all)
		Expect(replacing(all)).To(ConsistOf(all[0]))
		Expect(upgrade.gate.firstWaiting(5)).To(Equal([]reconcile.Request{
			{NamespacedName: key(all[1])}, {NamespacedName: key(all[2])},
		}))
		return upgrade, all
	}

	It("wakes the next Treebind that waits when the first one's passes fail", func() {
		upgrade, all := inLine()
		busy, failing, next := all[0], all[1], all[2]
		scaled := statefulSet(failing)
		two := int32(2)
		scaled.Spec.Replicas = &two
		Expect(k8sClient.Update(ctx, scaled)).To(Succeed())
		failingWrites(upgrade)
		_, err := upgrade.Reconcile(ctx, reconcile.Request{NamespacedName: key(failing)})
		Expect(err).To(HaveOccurred())
		upgrade.Client = k8sClient

		before := statefulSet(busy)
		pod(busy, true)
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
		defer queue.ShutDown()
		upgrade.wakeWaiting().Update(ctx, event.UpdateEvent{ObjectOld: before, ObjectNew: statefulSet(busy)}, queue)
		Expect(queue.Len()).To(Equal(1))
		woken, _ := queue.Get()
		Expect(woken.NamespacedName).To(Equal(key(next)), "the wake-up went to the Treebind whose passes fail")
	})

	It("wakes the next Treebind that waits when a woken one does not take the place", func() {
		upgrade, all := inLine()
		upgrade.wakeups = make(chan event.GenericEvent, 10)
		busy, woken, next := all[0], all[1], all[2]
		pod(busy, true)
		// The sync pod of the Treebind that is woken is not ready by then, so its template is written at once.
		pod(woken, false)
		pass(upgrade, woken)
		Expect(imageOf(woken)).To(Equal(upgradedImage))
		Expect(statefulSet(woken).Annotations).NotTo(HaveKey(replacingUntilAnnotation))

		var asked []string
		for len(upgrade.wakeups) > 0 {
			asked = append(asked, (<-upgrade.wakeups).Object.GetName())
		}
		Expect(asked).To(ContainElement(next), "the place that the woken Treebind did not take went to nobody")
	})

	It("replaces every sync pod at once without a limit, as the operators before did", func() {
		all := names(3)
		running(all)
		passAll(operator(upgradedImage, 0), all)
		Expect(upgraded(all)).To(ConsistOf(all))
		for _, name := range all {
			Expect(statefulSet(name).Annotations).NotTo(HaveKey(replacingUntilAnnotation))
		}
	})

	It("takes the reports of the template that waits for reports of the spec, and of no other spec", func() {
		all := names(2)
		running(all)
		upgrade := operator(upgradedImage, 1)
		passAll(upgrade, all)
		waiting := all[0]
		if len(replacing(all)) == 1 && replacing(all)[0] == waiting {
			waiting = all[1]
		}
		Expect(imageOf(waiting)).To(Equal(testImage), "%s does not wait", waiting)
		agents := &fakeAgents{}
		poller := &StatusPollerReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), Agents: agents, StatusKeys: newTestPublisher(),
			AgentImage: upgradedImage, StatusIssuer: testIssuer, StatusSubject: testSubject,
			Recorder: recorder, Metrics: metrics,
		}
		treebind := get(waiting)
		report := syncReport(treebind.Spec.Sync.Direction, strings.Repeat("a", 40))
		report.Treebind = status.Treebind{Namespace: namespace, Name: waiting}
		report.TemplateHash = templateHashOf(statefulSet(waiting).Spec.Template)
		agents.answer(report)
		poll := func() *metav1.Condition {
			GinkgoHelper()
			_, err := poller.Reconcile(ctx, reconcile.Request{NamespacedName: key(waiting)})
			Expect(err).NotTo(HaveOccurred())
			return meta.FindStatusCondition(get(waiting).Status.Conditions, treebindv1alpha1.ConditionSynced)
		}

		Expect(poll()).To(HaveField("Reason", treebindv1alpha1.ReasonInSync))

		By("a change of the spec makes the report one of the spec before")
		changed := get(waiting)
		changed.Spec.Sync.Interval = &metav1.Duration{Duration: time.Minute}
		Expect(k8sClient.Update(ctx, changed)).To(Succeed())
		Expect(poll()).To(HaveField("Reason", treebindv1alpha1.ReasonAgentOutdated))
	})
})

// A replacement counts while it has a time that is not past and its pod of the new template is not ready, and its end is
// planned once it is done or late.
func TestAReplacementCountsUntilItIsDoneOrLate(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	until := now.Add(time.Minute)
	statefulSet := func(annotation string, done bool) *appsv1.StatefulSet {
		s := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Generation: 3, OwnerReferences: ofATreebind("a")}}
		if annotation != "" {
			s.Annotations = map[string]string{replacingUntilAnnotation: annotation}
		}
		s.Status = appsv1.StatefulSetStatus{ObservedGeneration: 3, UpdateRevision: newTemplate, CurrentRevision: oldTemplate}
		if done {
			s.Status.CurrentRevision, s.Status.ReadyReplicas = newTemplate, 1
		}
		return s
	}
	stamp := until.Format(time.RFC3339)
	for name, test := range map[string]struct {
		statefulSet              *appsv1.StatefulSet
		at                       time.Time
		counts, finished, isLate bool
	}{
		"underway":                   {statefulSet(stamp, false), now, true, false, false},
		"done":                       {statefulSet(stamp, true), now, false, true, false},
		"past its time":              {statefulSet(stamp, false), until, false, true, true},
		"no time":                    {statefulSet("", false), now, false, false, false},
		"a time that cannot be read": {statefulSet("soon", false), now, false, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			if _, counts := replacementCounts(test.statefulSet, test.at); counts != test.counts {
				t.Errorf("counts = %v, want %v", counts, test.counts)
			}
			plan := finishedReplacement(test.statefulSet, test.at)
			if plan.finished != test.finished || plan.late != test.isLate {
				t.Errorf("finished, late = %v, %v, want %v, %v", plan.finished, plan.late, test.finished, test.isLate)
			}
		})
	}

	// A time later than the operator ever sets, as one that someone else wrote, does not count.
	if _, counts := replacementCounts(statefulSet("2999-01-01T00:00:00Z", false), now); counts {
		t.Error("a replacement counts until 2999")
	}
	if _, counts := replacementCounts(statefulSet(now.Add(replacementWait+longestIntervalWaitedFor).Format(time.RFC3339),
		false), now); !counts {
		t.Error("a replacement of the longest time that the operator sets does not count")
	}

	// A status that the StatefulSet controller wrote before it saw the template is of the template before.
	behind := statefulSet(stamp, true)
	behind.Generation = 4
	if replacementDone(behind) {
		t.Error("a replacement is done by a status of the generation before")
	}
}

// ofATreebind is the controller reference that every StatefulSet of the operator has, to the Treebind of the name.
func ofATreebind(name string) []metav1.OwnerReference {
	controller := true
	return []metav1.OwnerReference{{
		APIVersion: treebindv1alpha1.GroupVersion.String(), Kind: treebindKind, Name: name, UID: types.UID(name),
		Controller: &controller,
	}}
}

// gateStatefulSets are the keys of the StatefulSets of two Treebinds, a and b, in the tests of the gate alone.
func gateStatefulSets() (first, second types.NamespacedName) {
	return types.NamespacedName{Namespace: gateNamespace, Name: "a-sync"},
		types.NamespacedName{Namespace: gateNamespace, Name: "b-sync"}
}

// A replacement counts for at most replacementWait and longestIntervalWaitedFor, whatever the interval, and its time is never
// in the past, also for an interval near the largest duration.
func TestTheBoundOfAReplacementDoesNotFollowALongInterval(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	for _, interval := range []time.Duration{time.Second, 30 * time.Second, time.Hour, 8760 * time.Hour, 1<<63 - 1} {
		treebind := newTreebind(testTreebindName)
		treebind.Spec.Sync.Interval = &metav1.Duration{Duration: interval}
		bound := replacementBound(treebind)
		if until := now.Add(bound); !until.After(now) || bound > replacementWait+longestIntervalWaitedFor {
			t.Errorf("an interval of %s gives a bound of %s, until %s", interval, bound, until)
		}
	}
}

// staleReader lists the StatefulSets that it is given, as a cache that has not caught up does.
type staleReader struct {
	client.Reader
	items []appsv1.StatefulSet
	// treebinds are the UIDs of the Treebinds that it has. Without them it has every Treebind, with its name for its UID.
	treebinds map[types.NamespacedName]types.UID
}

func (s *staleReader) Get(_ context.Context, key client.ObjectKey, object client.Object, _ ...client.GetOption) error {
	treebind, ok := object.(*treebindv1alpha1.Treebind)
	if !ok {
		return apierrors.NewNotFound(schema.GroupResource{}, key.Name)
	}
	uid, found := types.UID(key.Name), true
	if s.treebinds != nil {
		uid, found = s.treebinds[key]
	}
	if !found {
		return apierrors.NewNotFound(schema.GroupResource{Group: treebindv1alpha1.GroupVersion.Group, Resource: "treebinds"}, key.Name)
	}
	treebind.Namespace, treebind.Name, treebind.UID = key.Namespace, key.Name, uid
	return nil
}

func (s *staleReader) List(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
	list.(*appsv1.StatefulSetList).Items = slices.Clone(s.items)
	return nil
}

// A replacement that this process wrote counts from the write on, before the cache shows it, and the cache decides once it
// shows the template that was written. Without that, the pass after a write could take the same place.
func TestAReplacementCountsBeforeTheCacheShowsIt(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	until := now.Add(time.Minute)
	first, second := gateStatefulSets()
	old := func(name types.NamespacedName) appsv1.StatefulSet {
		return appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{
			Namespace: name.Namespace, Name: name.Name, OwnerReferences: ofATreebind(strings.TrimSuffix(name.Name, "-sync")),
			Annotations: map[string]string{templateHashAnnotation: oldTemplate},
		}}
	}
	reader := &staleReader{items: []appsv1.StatefulSet{old(first), old(second)}}
	var gate replacementGate
	ctx := context.Background()

	plan, err := gate.reserve(ctx, reader, types.NamespacedName{Name: "a"}, first, newTemplate, 1, now, until)
	if err != nil || !plan.write || !plan.staggered {
		t.Fatalf("the first change was not written: %+v, %v", plan, err)
	}
	plan, err = gate.reserve(ctx, reader, types.NamespacedName{Name: "b"}, second, newTemplate, 1, now, until)
	if err != nil || plan.write || !plan.wait {
		t.Fatalf("the second change took the place that the first one has in a cache that is behind: %+v, %v", plan, err)
	}

	// The cache shows the write, and the replacement is done: the place is free.
	caughtUp := old(first)
	caughtUp.Annotations = map[string]string{templateHashAnnotation: newTemplate, replacingUntilAnnotation: until.Format(time.RFC3339)}
	caughtUp.Status = appsv1.StatefulSetStatus{UpdateRevision: "r", CurrentRevision: "r", ReadyReplicas: 1}
	reader.items[0] = caughtUp
	plan, err = gate.reserve(ctx, reader, types.NamespacedName{Name: "b"}, second, newTemplate, 1, now, until)
	if err != nil || !plan.write {
		t.Fatalf("the second change still waits once the first replacement is done: %+v, %v", plan, err)
	}
	if _, kept := gate.started[first]; kept {
		t.Error("the gate keeps a replacement that the cache shows")
	}
	// It leaves the line with the pass that wrote it, and not before, so that a write that fails keeps its place.
	if requests := gate.firstWaiting(5); len(requests) != 1 {
		t.Errorf("a Treebind whose write is planned left the line before its pass went through: %v", requests)
	}

	// A write that failed gives the place back.
	gate.release(second)
	plan, err = gate.reserve(ctx, reader, types.NamespacedName{Name: "c"}, types.NamespacedName{Namespace: gateNamespace, Name: "c-sync"},
		newTemplate, 1, now, until)
	if err != nil || !plan.write {
		t.Fatalf("a place that a failed write released is still taken: %+v, %v", plan, err)
	}
}

// A pass of a Treebind can come before the cache shows the write of the pass before it, write the same template on the
// copy that the cache has, and fail on the conflict. Its failure gives back only what it took: the place that the write
// before holds stays taken until the cache shows it. Otherwise another sync pod would be replaced beside it, above the
// limit.
func TestAFailedWriteGivesBackOnlyThePlaceThatItTook(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	until := now.Add(time.Minute)
	first, second := gateStatefulSets()
	stale := func(name types.NamespacedName) appsv1.StatefulSet {
		return appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{
			Namespace: name.Namespace, Name: name.Name, OwnerReferences: ofATreebind(strings.TrimSuffix(name.Name, "-sync")),
			Annotations: map[string]string{templateHashAnnotation: oldTemplate},
		}}
	}
	reader := &staleReader{items: []appsv1.StatefulSet{stale(first), stale(second)}}
	var gate replacementGate
	ctx := context.Background()
	a, b := types.NamespacedName{Namespace: gateNamespace, Name: "a"}, types.NamespacedName{Namespace: gateNamespace, Name: "b"}

	// The first pass of a writes the new template, and the cache does not show it yet.
	if plan, err := gate.reserve(ctx, reader, a, first, newTemplate, 1, now, until); err != nil || !plan.staggered {
		t.Fatalf("the first write of a was not planned: %+v, %v", plan, err)
	}
	// The next pass of a plans the same write on the copy of the cache, and fails on the conflict.
	later := now.Add(10 * time.Second)
	if plan, err := gate.reserve(ctx, reader, a, first, newTemplate, 1, later, later.Add(time.Minute)); err != nil ||
		!plan.staggered {
		t.Fatalf("the second write of a was not planned: %+v, %v", plan, err)
	}
	gate.release(first)

	plan, err := gate.reserve(ctx, reader, b, second, newTemplate, 1, later, later.Add(time.Minute))
	if err != nil || plan.write || !plan.wait {
		t.Fatalf("b was replaced beside a, whose first write the cache does not show yet: %+v, %v", plan, err)
	}
}

// A write at once over a replacement that this process started keeps it, with the template that it wrote: once the cache
// shows that template, the StatefulSet decides, and a replacement that is done there frees its place. One that kept the
// hash of the first write would count until its time, whatever the pod does.
func TestAWriteAtOnceKeepsAReplacementWithTheTemplateThatItWrote(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	until := now.Add(time.Minute)
	first, second := gateStatefulSets()
	a, b := types.NamespacedName{Namespace: gateNamespace, Name: "a"}, types.NamespacedName{Namespace: gateNamespace, Name: "b"}
	const specChanged = "template-after-the-spec-changed"
	at := func(name types.NamespacedName, hash string, done bool) appsv1.StatefulSet {
		s := appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{
			Namespace: name.Namespace, Name: name.Name, OwnerReferences: ofATreebind(strings.TrimSuffix(name.Name, "-sync")),
			Annotations: map[string]string{templateHashAnnotation: hash},
		}}
		if hash != oldTemplate {
			s.Annotations[replacingUntilAnnotation] = until.Format(time.RFC3339)
		}
		if done {
			s.Status = appsv1.StatefulSetStatus{UpdateRevision: hash, CurrentRevision: hash, ReadyReplicas: 1}
		}
		return s
	}
	reader := &staleReader{items: []appsv1.StatefulSet{at(first, oldTemplate, false), at(second, oldTemplate, false)}}
	var gate replacementGate
	ctx := context.Background()

	if plan, err := gate.reserve(ctx, reader, a, first, newTemplate, 1, now, until); err != nil || !plan.staggered {
		t.Fatalf("the write of a was not planned: %+v, %v", plan, err)
	}
	gate.written(first)
	gate.rewritten(first, specChanged, true)

	reader.items[0] = at(first, specChanged, true)
	plan, err := gate.reserve(ctx, reader, b, second, newTemplate, 1, now, until)
	if err != nil || !plan.write {
		t.Fatalf("b waits for a replacement that the StatefulSet says is done: %+v, %v", plan, err)
	}
}

// The Treebinds that wait are woken when a change of a StatefulSet ends a replacement that counted: its pod of the new
// template is ready, its time is taken away, or it is deleted with its Treebind. Every other change wakes none.
func TestTheEndOfAReplacementWakesTheTreebindsThatWait(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	stamp := now.Add(time.Minute).Format(time.RFC3339)
	statefulSet := func(annotated, done bool) *appsv1.StatefulSet {
		first, _ := gateStatefulSets()
		s := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{
			Namespace: first.Namespace, Name: first.Name, Generation: 2, OwnerReferences: ofATreebind("a"),
		}}
		if annotated {
			s.Annotations = map[string]string{replacingUntilAnnotation: stamp}
		}
		s.Status = appsv1.StatefulSetStatus{ObservedGeneration: 2, UpdateRevision: newTemplate, CurrentRevision: oldTemplate}
		if done {
			s.Status.CurrentRevision, s.Status.ReadyReplicas = newTemplate, 1
		}
		return s
	}
	underway := statefulSet(true, false)
	foreign := statefulSet(true, false)
	foreign.OwnerReferences = nil
	late := statefulSet(true, false)
	late.Annotations[replacingUntilAnnotation] = now.Add(-time.Second).Format(time.RFC3339)
	reconciler := &TreebindReconciler{AgentMaxUnavailable: 1, now: func() time.Time { return now }}
	waiting := types.NamespacedName{Namespace: gateNamespace, Name: "b"}
	reconciler.gate.waiting = []types.NamespacedName{waiting}
	reconciler.gate.inLine = map[types.NamespacedName]bool{waiting: true}

	for name, test := range map[string]struct {
		before, after *appsv1.StatefulSet
		wakes         bool
	}{
		"its pod of the new template is ready":   {underway, statefulSet(true, true), true},
		"its time is taken away":                 {underway, statefulSet(false, false), true},
		"it is deleted":                          {underway, nil, true},
		"its status changes and it still counts": {underway, statefulSet(true, false), false},
		"one that did not count":                 {statefulSet(false, false), statefulSet(false, true), false},
		"one that was done already":              {statefulSet(true, true), statefulSet(false, true), false},
		"one that no Treebind controls":          {foreign, nil, false},
		"its time, past, is taken away":          {late, statefulSet(false, false), true},
	} {
		t.Run(name, func(t *testing.T) {
			queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
			defer queue.ShutDown()
			funcs := reconciler.wakeWaiting()
			if test.after == nil {
				funcs.Delete(context.Background(), event.DeleteEvent{Object: test.before}, queue)
			} else {
				funcs.Update(context.Background(), event.UpdateEvent{ObjectOld: test.before, ObjectNew: test.after}, queue)
			}
			if woke := queue.Len() == 1; woke != test.wakes {
				t.Errorf("woke the Treebind that waits: %v, want %v", woke, test.wakes)
			}
		})
	}
}

// A Treebind whose turn came and whose write failed keeps its place in line, ahead of the ones that began to wait after it:
// the pass that fails is retried, and takes the place again.
func TestATreebindWhoseWriteFailedKeepsItsPlaceInLine(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	until := now.Add(time.Minute)
	busy := appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: gateNamespace, Name: "busy-sync",
		OwnerReferences: ofATreebind("busy"), Annotations: map[string]string{
			replacingUntilAnnotation: until.Format(time.RFC3339), templateHashAnnotation: newTemplate,
		}}}
	reader := &staleReader{items: []appsv1.StatefulSet{busy}}
	var gate replacementGate
	ctx := context.Background()
	first, second := gateStatefulSets()
	a, b := types.NamespacedName{Namespace: gateNamespace, Name: "a"}, types.NamespacedName{Namespace: gateNamespace, Name: "b"}
	for _, treebind := range []struct{ key, statefulSet types.NamespacedName }{{a, first}, {b, second}} {
		if plan, err := gate.reserve(ctx, reader, treebind.key, treebind.statefulSet, newTemplate, 1, now, until); err != nil || !plan.wait {
			t.Fatalf("%s did not wait: %+v, %v", treebind.key.Name, plan, err)
		}
	}

	// The replacement is done, a takes the place, and its write fails.
	reader.items[0].Status = appsv1.StatefulSetStatus{UpdateRevision: newTemplate, CurrentRevision: newTemplate, ReadyReplicas: 1}
	if plan, err := gate.reserve(ctx, reader, a, first, newTemplate, 1, now, until); err != nil || !plan.write {
		t.Fatalf("a did not take the place: %+v, %v", plan, err)
	}
	gate.release(first)

	if got := gate.firstWaiting(1); len(got) != 1 || got[0].NamespacedName != a {
		t.Errorf("first in line after the failed write of a: %v, want a", got)
	}
}

// A Treebind that waits is woken when a replacement ends, and is otherwise looked at again only after replacementRecheck: if
// every Treebind that waits looked again when the first replacement that holds it back reaches its time, they would all
// come at once, each with a read of its claim. The pass of the Treebind whose replacement is late takes its time away at
// that moment, which wakes the first of them (replacementEnded).
func TestATreebindThatWaitsIsLookedAtAgainOnlyAfterTheRecheck(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	// About as often as every Treebind is looked at again for the keys of the cluster, so that a wait costs no more.
	if after := recheckAfter(replacementPlan{wait: true}, time.Time{}, now); after < 4*time.Minute {
		t.Errorf("a Treebind that waits is looked at again after %s", after)
	}
	if after := recheckAfter(replacementPlan{}, now.Add(time.Minute), now); after > time.Minute+time.Second {
		t.Errorf("a Treebind whose own replacement counts until a minute from now is looked at again after %s", after)
	}
}

// Treebinds are woken in the order in which they began to wait, as many as the limit.
func TestTheTreebindsThatWaitAreWokenInTheOrderInWhichTheyBeganToWait(t *testing.T) {
	var gate replacementGate
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	underway := appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: gateNamespace, Name: "busy-sync",
		OwnerReferences: ofATreebind("busy"), Annotations: map[string]string{
			replacingUntilAnnotation: now.Add(time.Minute).Format(time.RFC3339),
		}}}
	reader := &staleReader{items: []appsv1.StatefulSet{underway}}
	for _, name := range []string{"c", "a", "b", "a"} {
		if _, err := gate.reserve(context.Background(), reader, types.NamespacedName{Namespace: gateNamespace, Name: name},
			types.NamespacedName{Namespace: gateNamespace, Name: name + "-sync"}, newTemplate, 1, now, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	got := make([]string, 0, 2)
	for _, request := range gate.firstWaiting(2) {
		got = append(got, request.Name)
	}
	if !slices.Equal(got, []string{"c", "a"}) {
		t.Errorf("woken %v, want [c a]", got)
	}
	gate.stopWaiting(types.NamespacedName{Namespace: gateNamespace, Name: "c"})
	if requests := gate.firstWaiting(5); len(requests) != 2 {
		t.Errorf("%d wait after one stopped, want 2", len(requests))
	}
}

// The pages say what the operator does: the names of the setting, the annotations, the events and the time a replacement
// counts for, so that a change of one of them changes the pages too.
func TestThePagesNameTheSettingTheAnnotationsAndTheEventsOfTheReplacements(t *testing.T) {
	statusPage, events := pageOf(t, "agent-status.md"), pageOf(t, metricsPage)
	minutes := strconv.Itoa(int(replacementWait/time.Minute)) + " minutes and its sync interval"
	for _, want := range []string{
		"`agent.maxUnavailable`", "`--agent-max-unavailable`", "`AGENT_MAX_UNAVAILABLE`", "replaces at most 1 sync pod at a time",
		"`" + replacingUntilAnnotation + "`", "`" + templateGenerationAnnotation + "`",
		"`" + ReasonSyncPodReplacementStarted + "`", "`" + ReasonSyncPodReplacementLate + "`", minutes,
	} {
		if !strings.Contains(statusPage, want) {
			t.Errorf("docs/agent-status.md does not say %s", want)
		}
	}
	for _, row := range []string{
		"| `Normal` | `" + ReasonSyncPodReplacementStarted + "` | `" + replaceAction + "` |",
		"| `Warning` | `" + ReasonSyncPodReplacementLate + "` | `" + replaceAction + "` |",
	} {
		if !strings.Contains(events, row) {
			t.Errorf("docs/%s has no row that starts %s", metricsPage, row)
		}
	}
	if !strings.Contains(events, minutes) {
		t.Errorf("docs/%s does not say %s", metricsPage, minutes)
	}
}

// A replacement counts only on the StatefulSet <name>-sync of the Treebind that controls it, and only while that Treebind is
// there with the UID that the controller reference names: someone who may write StatefulSets can make one that names a
// Treebind as its controller, but not one that the Treebind of that name and UID has.
func TestAReplacementCountsOnlyOnTheStatefulSetOfItsTreebind(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	until := now.Add(time.Minute).Format(time.RFC3339)
	first, second := gateStatefulSets()
	counting := func(name types.NamespacedName, owner string) appsv1.StatefulSet {
		return appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{
			Namespace: name.Namespace, Name: name.Name, OwnerReferences: ofATreebind(owner),
			Annotations: map[string]string{replacingUntilAnnotation: until, templateHashAnnotation: newTemplate},
		}}
	}
	b := types.NamespacedName{Namespace: gateNamespace, Name: "b"}
	for name, test := range map[string]struct {
		statefulSet appsv1.StatefulSet
		treebinds   map[types.NamespacedName]types.UID
		counts      bool
	}{
		"of its Treebind":                 {counting(first, "a"), nil, true},
		"named for another Treebind":      {counting(first, "c"), nil, false},
		"of a Treebind that is not there": {counting(first, "a"), map[types.NamespacedName]types.UID{}, false},
		"of another Treebind of the name": {counting(first, "a"), map[types.NamespacedName]types.UID{
			{Namespace: gateNamespace, Name: "a"}: "another",
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			reader := &staleReader{items: []appsv1.StatefulSet{test.statefulSet}, treebinds: test.treebinds}
			var gate replacementGate
			plan, err := gate.reserve(context.Background(), reader, b, second, newTemplate, 1, now, now.Add(time.Hour))
			if err != nil || plan.wait != test.counts {
				t.Errorf("b waits: %v (%v), want %v", plan.wait, err, test.counts)
			}
		})
	}
}

// The events say one sync pod for one and sync pods for more, as the message of Ready does, and the warning says that at
// most longestIntervalWaitedFor of the interval counts, as the time that it names was set so.
func TestTheEventsOfAReplacementSayWhatTheOperatorDoes(t *testing.T) {
	treebind := newTreebind(testTreebindName)
	treebind.Spec.Sync.Interval = &metav1.Duration{Duration: time.Hour}
	until := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	for limit, want := range map[int]string{1: "at most 1 sync pod replaced at a time", 3: "at most 3 sync pods replaced at a time"} {
		recorder := &capturedEvents{}
		reconciler := &TreebindReconciler{AgentMaxUnavailable: limit, Recorder: recorder}
		reconciler.recordReplacement(treebind, replacementPlan{write: true, staggered: true})
		if events := recorder.taken(); len(events) != 1 || !strings.Contains(events[0].note, want) {
			t.Errorf("with a limit of %d the event is %+v, want a note that says %q", limit, events, want)
		}
	}
	recorder := &capturedEvents{}
	(&TreebindReconciler{AgentMaxUnavailable: 1, Recorder: recorder}).recordReplacement(treebind,
		replacementPlan{finished: true, late: true, until: until})
	want := "5 minutes and the sync interval, at most 10 minutes of it,"
	if events := recorder.taken(); len(events) != 1 || !strings.Contains(events[0].note, want) {
		t.Errorf("the warning is %+v, want a note that says %q", events, want)
	}
}
