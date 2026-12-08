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
	"reflect"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/prometheus/client_golang/prometheus"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	agentconfig "github.com/mohanedmoh/treebind/internal/agent/config"
)

// The sync pod of a claim that one node mounts at a time has to run on the node of the application (FR-25, R-4):
// required pod affinity to the pods that spec.placement.appSelector selects, and never a nodeName (docs/adr/0046).

const (
	appLabelKey   = "app"
	appLabelValue = "grafana"
	otherAppValue = "loki"
)

func appSelector() *metav1.LabelSelector {
	return &metav1.LabelSelector{MatchLabels: map[string]string{appLabelKey: appLabelValue}}
}

func treebindBesideItsApplication() *treebindv1alpha1.Treebind {
	treebind := newTreebind(testTreebindName)
	treebind.Spec.Placement.AppSelector = appSelector()
	return treebind
}

func modes(list ...corev1.PersistentVolumeAccessMode) []corev1.PersistentVolumeAccessMode {
	return list
}

// accessModeCases says for each set of access modes a claim can have whether the sync pod has to run beside the
// application.
var accessModeCases = []struct {
	name   string
	modes  []corev1.PersistentVolumeAccessMode
	beside bool
}{
	{"ReadWriteOnce", modes(corev1.ReadWriteOnce), true},
	{"ReadWriteOncePod", modes(corev1.ReadWriteOncePod), true},
	{"ReadWriteOnce and ReadOnlyMany", modes(corev1.ReadWriteOnce, corev1.ReadOnlyMany), true},
	{"ReadWriteMany", modes(corev1.ReadWriteMany), false},
	{"ReadWriteOnce and ReadWriteMany", modes(corev1.ReadWriteOnce, corev1.ReadWriteMany), false},
	{"ReadOnlyMany", modes(corev1.ReadOnlyMany), false},
	{"a claim that is not there", nil, true},
}

// besideTheApplication is the affinity that the sync pod of treebindBesideItsApplication has: the pods that the
// selector selects, less the sync pods, which would otherwise let one satisfy its own affinity.
func besideTheApplication() *corev1.Affinity {
	return &corev1.Affinity{PodAffinity: &corev1.PodAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
			LabelSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{appLabelKey: appLabelValue},
				MatchExpressions: []metav1.LabelSelectorRequirement{{
					Key: "app.kubernetes.io/managed-by", Operator: metav1.LabelSelectorOpNotIn, Values: []string{"treebind-operator"},
				}},
			},
			TopologyKey: "kubernetes.io/hostname",
		}},
	}}
}

func statefulSetFor(
	t *testing.T, treebind *treebindv1alpha1.Treebind, claimModes ...corev1.PersistentVolumeAccessMode,
) *appsv1.StatefulSet {
	t.Helper()
	statefulSet, err := desiredStatefulSet(treebind,
		agentSettings{Image: testImage, StatusIssuer: testIssuer, StatusSubject: testSubject}, claimModes...)
	if err != nil {
		t.Fatalf("desiredStatefulSet() error = %v", err)
	}
	return statefulSet
}

func TestTheSyncPodRunsBesideTheApplicationUnlessManyNodesCanMountTheClaim(t *testing.T) {
	for _, tt := range accessModeCases {
		t.Run(tt.name, func(t *testing.T) {
			treebind := treebindBesideItsApplication()

			pod := statefulSetFor(t, treebind, tt.modes...).Spec.Template.Spec

			var want *corev1.Affinity
			if tt.beside {
				want = besideTheApplication()
			}
			if !reflect.DeepEqual(pod.Affinity, want) {
				t.Errorf("affinity = %+v, want %+v", pod.Affinity, want)
			}
			if pod.NodeName != "" || len(pod.NodeSelector) != 0 {
				t.Errorf("nodeName = %q and nodeSelector = %v, want neither: the node is the scheduler's choice",
					pod.NodeName, pod.NodeSelector)
			}
			if !reflect.DeepEqual(treebind.Spec.Placement.AppSelector, appSelector()) {
				t.Errorf("the selector of the spec was changed to %+v", treebind.Spec.Placement.AppSelector)
			}
		})
	}
}

func TestWithoutAnAppSelectorTheTemplateDoesNotFollowTheClaim(t *testing.T) {
	treebind := newTreebind(testTreebindName)
	without := statefulSetFor(t, treebind)

	for _, tt := range accessModeCases {
		got := statefulSetFor(t, treebind, tt.modes...)
		if got.Spec.Template.Spec.Affinity != nil || !reflect.DeepEqual(got.Spec.Template, without.Spec.Template) {
			t.Errorf("%s: the template of a Treebind without appSelector changed: affinity = %+v",
				tt.name, got.Spec.Template.Spec.Affinity)
		}
	}
}

// Kubernetes lets the first pod of a group satisfy its own required affinity: when no pod in the cluster matches a term
// and the incoming pod does, it is placed anywhere. A selector that matches the sync pod, by the operator's labels or
// by those of spec.agent, would so place it with no application at all.
func TestTheAffinityNeverMatchesASyncPod(t *testing.T) {
	for name, tt := range map[string]struct {
		selector    metav1.LabelSelector
		agentLabels map[string]string
	}{
		"a label that the operator gives every sync pod": {
			selector: metav1.LabelSelector{MatchLabels: podLabels(newTreebind(testTreebindName))},
		},
		"a label that spec.agent gives the sync pod too": {
			selector:    *appSelector(),
			agentLabels: map[string]string{appLabelKey: appLabelValue},
		},
		"an expression that pods without the label match": {
			selector: metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
				{Key: "tier", Operator: metav1.LabelSelectorOpDoesNotExist},
			}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			treebind := newTreebind(testTreebindName)
			treebind.Spec.Placement.AppSelector = &tt.selector
			if tt.agentLabels != nil {
				treebind.Spec.Agent = &treebindv1alpha1.AgentSpec{Labels: tt.agentLabels}
			}

			template := statefulSetFor(t, treebind, corev1.ReadWriteOnce).Spec.Template

			term := template.Spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution[0]
			selector, err := metav1.LabelSelectorAsSelector(term.LabelSelector)
			if err != nil {
				t.Fatal(err)
			}
			if selector.Matches(labels.Set(template.Labels)) {
				t.Errorf("the affinity %s matches the labels %v of the sync pod itself", selector, template.Labels)
			}
		})
	}
}

// The status poller takes a report for one of the current spec by the hash that the agent was given, and does not read
// the claim. So the hash does not cover the affinity, which is where the pod runs and nothing that the agent does, and
// the annotation of the StatefulSet, which decides whether the template is written, does.
func TestTheAffinityChangesTheTemplateAndNotTheHashThatThePollerExpects(t *testing.T) {
	poller := &StatusPollerReconciler{AgentImage: testImage, StatusIssuer: testIssuer, StatusSubject: testSubject}
	treebind := treebindBesideItsApplication()
	expected, err := agentTemplateHash(treebind, poller.agentSettings())
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range accessModeCases {
		if got := templateHashVariable(t, statefulSetFor(t, treebind, tt.modes...)); got != expected {
			t.Errorf("%s: the agent is given %s, and the poller expects %s", tt.name, got, expected)
		}
	}
	beside := statefulSetFor(t, treebind, corev1.ReadWriteOnce).Annotations[templateHashAnnotation]
	anywhere := statefulSetFor(t, treebind, corev1.ReadWriteMany).Annotations[templateHashAnnotation]
	other := treebindBesideItsApplication()
	other.Spec.Placement.AppSelector.MatchLabels[appLabelKey] = otherAppValue
	otherSelector := statefulSetFor(t, other, corev1.ReadWriteOnce).Annotations[templateHashAnnotation]
	if beside == anywhere || beside == otherSelector {
		t.Errorf("annotations: beside %s, anywhere %s, another selector %s: a change of the affinity has to rewrite "+
			"the template", beside, anywhere, otherSelector)
	}
}

// A sync pod with the affinity waits for a pod of the application, which the scheduler's words alone ("didn't match pod
// affinity rules") do not say. It is the Pending pod that says it: while appSelector is added or taken away, that pod is
// of another revision than the template of the StatefulSet.
func TestReadySaysThatAPendingSyncPodWaitsForTheApplication(t *testing.T) {
	const words = "0/3 nodes are available: 3 node(s) didn't match pod affinity rules."
	const pending = messageNoPodReady + ": the sync pod " + podOfSync + " is Pending, because the scheduler cannot place it"
	with := statefulSetFor(t, treebindBesideItsApplication(), corev1.ReadWriteOnce)
	without := statefulSetFor(t, newTreebind(testTreebindName))

	for name, tt := range map[string]struct {
		podOf, template *appsv1.StatefulSet
		want            string
	}{
		"the pod has the affinity, and so does the template": {with, with,
			pending + ", and it may only run on the node of a pod that spec.placement.appSelector selects: " + words},
		"the pod has the affinity, which the template has no more": {with, without,
			pending + ", and it may only run on the node of a pod that spec.placement.appSelector selects: " + words},
		"the pod is of before the affinity that the template has": {without, with, pending + ": " + words},
	} {
		t.Run(name, func(t *testing.T) {
			pod := pendingSyncPod(corev1.ConditionFalse, corev1.PodReasonUnschedulable, words)
			pod.Spec.Affinity = tt.podOf.Spec.Template.Spec.Affinity
			reconciler := &TreebindReconciler{APIReader: &podReader{pod: pod}}
			notReady := metav1.Condition{
				Type: treebindv1alpha1.ConditionReady, Status: metav1.ConditionFalse,
				Reason: treebindv1alpha1.ReasonSyncPodNotReady, Message: messageNoPodReady,
			}

			got := reconciler.whySyncPodNotReady(context.Background(), tt.template, notReady)

			assertReady(t, got, metav1.ConditionFalse, treebindv1alpha1.ReasonSyncPodUnschedulable, tt.want)
		})
	}
}

// A selector that Kubernetes does not take is refused whatever the claim, also when the sync pod gets no affinity and the
// API server so never sees the selector.
func TestASelectorThatKubernetesDoesNotTakeMakesNoStatefulSet(t *testing.T) {
	for name, selector := range badSelectors() {
		for _, tt := range accessModeCases {
			treebind := newTreebind(testTreebindName)
			treebind.Spec.Placement.AppSelector = selector

			_, err := desiredStatefulSet(treebind,
				agentSettings{Image: testImage, StatusIssuer: testIssuer, StatusSubject: testSubject}, tt.modes...)

			if err == nil || !strings.Contains(err.Error(), "spec.placement.appSelector") {
				t.Errorf("%s, claim %s: error = %v, want one that names spec.placement.appSelector", name, tt.name, err)
			}
		}
	}
}

func badSelectors() map[string]*metav1.LabelSelector {
	expression := func(operator metav1.LabelSelectorOperator, values ...string) *metav1.LabelSelector {
		return &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
			{Key: appLabelKey, Operator: operator, Values: values},
		}}
	}
	return map[string]*metav1.LabelSelector{
		"an unknown operator":   expression("Matches", appLabelValue),
		"In with no value":      expression(metav1.LabelSelectorOpIn),
		"Exists with a value":   expression(metav1.LabelSelectorOpExists, appLabelValue),
		"a value with a space":  {MatchLabels: map[string]string{appLabelKey: "two words"}},
		"a key that is not one": {MatchLabels: map[string]string{"not a key": appLabelValue}},
	}
}

// claimReader reads from the API server, counts the claims it is asked for, and fails them with err when it is set.
type claimReader struct {
	client.Reader
	claims int
	err    error
}

func (r *claimReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, claim := obj.(*corev1.PersistentVolumeClaim); claim {
		r.claims++
		if r.err != nil {
			return r.err
		}
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

var _ = Describe("The placement of the sync pod", func() {
	const name, namespace = "placed", "default"

	var (
		reader     *claimReader
		recorder   *events.FakeRecorder
		reconciler *TreebindReconciler
		claimName  string
		claimCount int
	)
	ctx := context.Background()
	key := types.NamespacedName{Name: name, Namespace: namespace}
	syncKey := types.NamespacedName{Name: name + "-sync", Namespace: namespace}

	// createClaimOf makes the claim with the access modes, and the volume mode and the storage class when they are not
	// empty.
	createClaimOf := func(
		volumeMode corev1.PersistentVolumeMode, storageClass string, accessModes ...corev1.PersistentVolumeAccessMode,
	) {
		GinkgoHelper()
		claim := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: claimName, Namespace: namespace},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: accessModes,
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
				},
			},
		}
		if volumeMode != "" {
			claim.Spec.VolumeMode = &volumeMode
		}
		if storageClass != "" {
			claim.Spec.StorageClassName = &storageClass
		}
		Expect(k8sClient.Create(ctx, claim)).To(Succeed())
	}
	createClaim := func(accessModes ...corev1.PersistentVolumeAccessMode) {
		GinkgoHelper()
		createClaimOf("", "", accessModes...)
	}
	// deleteClaim takes the claim away. envtest runs no controller that would lift the finalizer of a claim in use.
	deleteClaim := func() {
		GinkgoHelper()
		claim := &corev1.PersistentVolumeClaim{}
		claimKey := types.NamespacedName{Name: claimName, Namespace: namespace}
		if err := k8sClient.Get(ctx, claimKey, claim); apierrors.IsNotFound(err) {
			return
		}
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, claim))).To(Succeed())
		if err := k8sClient.Get(ctx, claimKey, claim); err == nil {
			claim.Finalizers = nil
			Expect(client.IgnoreNotFound(k8sClient.Update(ctx, claim))).To(Succeed())
		}
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, claimKey, claim))).To(BeTrue())
	}
	createTreebind := func(selector *metav1.LabelSelector) {
		GinkgoHelper()
		treebind := newTreebind(name)
		treebind.Spec.Target.ClaimName = claimName
		treebind.Spec.Placement.AppSelector = selector
		Expect(k8sClient.Create(ctx, treebind)).To(Succeed())
	}
	reconcileOnce := func() reconcile.Result {
		GinkgoHelper()
		result, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		return result
	}
	statefulSet := func() *appsv1.StatefulSet {
		GinkgoHelper()
		got := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, syncKey, got)).To(Succeed())
		return got
	}
	affinity := func() *corev1.Affinity {
		GinkgoHelper()
		pod := statefulSet().Spec.Template.Spec
		Expect(pod.NodeName).To(BeEmpty())
		return pod.Affinity
	}
	condition := func(conditionType string) *metav1.Condition {
		GinkgoHelper()
		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		return meta.FindStatusCondition(got.Status.Conditions, conditionType)
	}
	ready := func() *metav1.Condition {
		GinkgoHelper()
		return condition(treebindv1alpha1.ConditionReady)
	}
	volumeReady := func() *metav1.Condition {
		GinkgoHelper()
		return condition(treebindv1alpha1.ConditionVolumeReady)
	}
	// makeReady gives the StatefulSet a ready pod, so that Ready is True.
	makeReady := func() {
		GinkgoHelper()
		got := statefulSet()
		got.Status.Replicas, got.Status.ReadyReplicas, got.Status.ObservedGeneration = 1, 1, got.Generation
		Expect(k8sClient.Status().Update(ctx, got)).To(Succeed())
	}
	// recorded drains the events that the reconciler recorded.
	recorded := func() []string {
		var got []string
		for {
			select {
			case event := <-recorder.Events:
				got = append(got, event)
			default:
				return got
			}
		}
	}
	// noSyncObjects says that the operator made neither the StatefulSet nor the Service.
	noSyncObjects := func() {
		GinkgoHelper()
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, syncKey, &appsv1.StatefulSet{}))).To(BeTrue(), "a StatefulSet was made")
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, syncKey, &corev1.Service{}))).To(BeTrue(), "a Service was made")
	}
	// volumeStatus is status.volume of the Treebind.
	volumeStatus := func() *treebindv1alpha1.VolumeStatus {
		GinkgoHelper()
		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		return got.Status.Volume
	}
	// bindClaim writes the status of a claim that is bound to a volume of the size, as the controller of the volumes does.
	bindClaim := func(size string) {
		GinkgoHelper()
		claim := &corev1.PersistentVolumeClaim{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: claimName, Namespace: namespace}, claim)).To(Succeed())
		claim.Status.Phase = corev1.ClaimBound
		claim.Status.AccessModes = claim.Spec.AccessModes
		claim.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)}
		Expect(k8sClient.Status().Update(ctx, claim)).To(Succeed())
	}
	// reportSynced writes Synced as the status poller does, for the generation of the Treebind.
	reportSynced := func(status metav1.ConditionStatus, reason string) {
		GinkgoHelper()
		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		meta.SetStatusCondition(&got.Status.Conditions, metav1.Condition{
			Type: treebindv1alpha1.ConditionSynced, Status: status, Reason: reason, Message: "as the poller writes it",
			ObservedGeneration: got.Generation,
		})
		Expect(k8sClient.Status().Update(ctx, got)).To(Succeed())
	}

	BeforeEach(func() {
		claimCount++
		claimName = fmt.Sprintf("placement-data-%d", claimCount)
		metrics, err := NewMetrics(prometheus.NewRegistry())
		Expect(err).NotTo(HaveOccurred())
		reader = &claimReader{Reader: k8sClient}
		recorder = events.NewFakeRecorder(10)
		reconciler = &TreebindReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: reader, AgentImage: testImage,
			StatusIssuer: testIssuer, StatusSubject: testSubject, StatusKeys: newTestPublisher(), Metrics: metrics,
			Recorder: recorder,
		}
	})

	AfterEach(func() {
		sync := metav1.ObjectMeta{Name: syncKey.Name, Namespace: syncKey.Namespace}
		for _, object := range []client.Object{
			&treebindv1alpha1.Treebind{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}},
			&appsv1.StatefulSet{ObjectMeta: sync},
			&corev1.Service{ObjectMeta: sync},
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name + "-sync-keys", Namespace: namespace}},
		} {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, object))).To(Succeed())
		}
		deleteClaim()
	})

	DescribeTable("follows the access modes of the claim",
		func(accessMode corev1.PersistentVolumeAccessMode, beside bool, more ...corev1.PersistentVolumeAccessMode) {
			createClaim(append([]corev1.PersistentVolumeAccessMode{accessMode}, more...)...)
			createTreebind(appSelector())

			reconcileOnce()

			if beside {
				Expect(affinity()).To(Equal(besideTheApplication()))
			} else {
				Expect(affinity()).To(BeNil())
			}
		},
		Entry("ReadWriteOnce", corev1.ReadWriteOnce, true),
		Entry("ReadWriteOnce and ReadOnlyMany", corev1.ReadOnlyMany, true, corev1.ReadWriteOnce),
		Entry("ReadWriteMany", corev1.ReadWriteMany, false),
	)

	DescribeTable("refuses a claim that the sync pod cannot use, makes no sync object and says why",
		func(accessMode corev1.PersistentVolumeAccessMode, selector *metav1.LabelSelector, reason, says string) {
			createClaim(accessMode)
			createTreebind(selector)

			result := reconcileOnce()

			noSyncObjects()
			Expect(volumeReady().Status).To(Equal(metav1.ConditionFalse))
			Expect(volumeReady().Reason).To(Equal(reason))
			Expect(volumeReady().Message).To(And(ContainSubstring(claimName), ContainSubstring(says)))
			Expect(ready().Status).To(Equal(metav1.ConditionFalse))
			Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonVolumeNotReady))
			Expect(ready().Message).To(Equal("No sync pod is made while VolumeReady is False: " + reason))
			Expect(result.RequeueAfter).To(BeNumerically("<=", syncPodRecheck*6/5),
				"nothing watches the claim, so the pass has to be asked for again soon")
			Expect(recorded()).To(ConsistOf(HavePrefix("Warning " + reason + " VolumeReady is False: The claim")))

			reconcileOnce()
			noSyncObjects()
			Expect(recorded()).To(BeEmpty(), "a pass that finds what the last one found records no event")
		},
		Entry("ReadOnlyMany alone", corev1.ReadOnlyMany, nil, treebindv1alpha1.ReasonReadOnlyClaim,
			string(corev1.ReadOnlyMany)),
		Entry("ReadOnlyMany alone, with appSelector", corev1.ReadOnlyMany, appSelector(),
			treebindv1alpha1.ReasonReadOnlyClaim, string(corev1.ReadOnlyMany)),
		Entry("ReadWriteOncePod alone", corev1.ReadWriteOncePod, nil, treebindv1alpha1.ReasonReadWriteOncePodClaim,
			"sidecar, is not implemented yet"),
		Entry("ReadWriteOncePod, with appSelector", corev1.ReadWriteOncePod, appSelector(),
			treebindv1alpha1.ReasonReadWriteOncePodClaim, "sidecar, is not implemented yet"),
	)

	// The kubelet does not start a pod that mounts a claim of volumeMode Block through volumeMounts, as the sync pod would.
	DescribeTable("refuses a claim of volumeMode Block, makes no sync object, and still describes the claim",
		func(accessMode corev1.PersistentVolumeAccessMode, selector *metav1.LabelSelector) {
			createClaimOf(corev1.PersistentVolumeBlock, "", accessMode)
			createTreebind(selector)

			result := reconcileOnce()

			noSyncObjects()
			Expect(volumeReady().Status).To(Equal(metav1.ConditionFalse))
			Expect(volumeReady().Reason).To(Equal(treebindv1alpha1.ReasonBlockVolume))
			Expect(volumeReady().Message).To(And(ContainSubstring(claimName), ContainSubstring(asksForBlock),
				ContainSubstring("volumeMode Filesystem")))
			Expect(ready().Status).To(Equal(metav1.ConditionFalse))
			Expect(ready().Message).To(Equal("No sync pod is made while VolumeReady is False: BlockVolume"))
			Expect(result.RequeueAfter).To(BeNumerically("<=", syncPodRecheck*6/5),
				"nothing watches the claim, so the pass has to be asked for again soon")
			Expect(recorded()).To(ConsistOf(HavePrefix("Warning BlockVolume VolumeReady is False: The claim")))
			Expect(volumeStatus()).To(Equal(&treebindv1alpha1.VolumeStatus{
				AccessModes: []corev1.PersistentVolumeAccessMode{accessMode},
			}), "a claim that is refused is described too")

			reconcileOnce()
			noSyncObjects()
			Expect(recorded()).To(BeEmpty(), "a pass that finds what the last one found records no event")
		},
		Entry("ReadWriteOnce", corev1.ReadWriteOnce, nil),
		Entry("ReadWriteOnce, with appSelector", corev1.ReadWriteOnce, appSelector()),
		Entry("ReadWriteMany", corev1.ReadWriteMany, nil),
	)

	It("keeps the sync objects that are there when the claim turns out to be of volumeMode Block", func() {
		createClaim(corev1.ReadWriteOnce)
		createTreebind(nil)
		reconcileOnce()
		Expect(recorded()).To(BeEmpty())
		deleteClaim()
		createClaimOf(corev1.PersistentVolumeBlock, "", corev1.ReadWriteOnce)

		reconcileOnce()

		statefulSet()
		Expect(volumeReady().Status).To(Equal(metav1.ConditionFalse))
		Expect(volumeReady().Reason).To(Equal(treebindv1alpha1.ReasonBlockVolume))
		Expect(volumeReady().Message).NotTo(ContainSubstring("does not stop a sync that runs"),
			"no sync ran on such a claim")
		Expect(volumeReady().Message).To(ContainSubstring("their sync pod cannot start on such a claim"))
		Expect(recorded()).To(ConsistOf(HavePrefix("Warning BlockVolume VolumeReady is False: The claim")))
	})

	It("makes no sync pod while the claim is not there, and follows the claim once it is", func() {
		createTreebind(appSelector())

		result := reconcileOnce()

		noSyncObjects()
		Expect(volumeReady().Reason).To(Equal(treebindv1alpha1.ReasonClaimNotFound))
		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonVolumeNotReady))
		Expect(result.RequeueAfter).To(BeNumerically("<=", syncPodRecheck*6/5),
			"nothing watches the claim, so the pass has to be asked for again soon")

		createClaim(corev1.ReadWriteMany)
		reconcileOnce()

		Expect(affinity()).To(BeNil())
		Expect(volumeReady().Status).To(Equal(metav1.ConditionUnknown))
		Expect(volumeReady().Reason).To(Equal(treebindv1alpha1.ReasonAwaitingAgentReport))
		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonSyncPodNotReady))

		deleteClaim()
		createClaim(corev1.ReadWriteOnce)
		reconcileOnce()

		Expect(affinity()).To(Equal(besideTheApplication()))
	})

	It("describes the claim in status.volume, keeps it while the claim cannot be read, and drops it once it is gone", func() {
		createClaimOf("", "fast", corev1.ReadWriteOnce, corev1.ReadOnlyMany)
		createTreebind(nil)

		reconcileOnce()

		Expect(volumeStatus()).To(Equal(&treebindv1alpha1.VolumeStatus{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce, corev1.ReadOnlyMany},
			StorageClassName: new("fast"),
		}), "a claim that is not bound has no capacity")

		bindClaim("2Gi")
		reconcileOnce()

		described := volumeStatus()
		Expect(described.AccessModes).To(Equal(
			[]corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce, corev1.ReadOnlyMany}))
		Expect(described.StorageClassName).To(Equal(new("fast")))
		Expect(described.Capacity).NotTo(BeNil())
		Expect(described.Capacity.String()).To(Equal("2Gi"))

		// The status poller writes fsType from the report of the agent, as here, and the passes keep it.
		treebind := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key, treebind)).To(Succeed())
		treebind.Status.Volume.FSType = "ext4"
		Expect(k8sClient.Status().Update(ctx, treebind)).To(Succeed())
		described = volumeStatus()
		written := treebind.ResourceVersion
		reconcileOnce()
		Expect(k8sClient.Get(ctx, key, treebind)).To(Succeed())
		Expect(treebind.ResourceVersion).To(Equal(written), "a pass that finds the same claim writes nothing")

		reader.err = apierrors.NewTooManyRequests("slow down", 1)
		_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})

		Expect(err).To(HaveOccurred())
		Expect(volumeReady().Reason).To(Equal(treebindv1alpha1.ReasonClaimUnreadable), "the pass wrote the status")
		Expect(volumeStatus()).To(Equal(described), "a read that failed took away what was found")

		reader.err = nil
		claim := &corev1.PersistentVolumeClaim{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: claimName, Namespace: namespace}, claim)).To(Succeed())
		claim.Status.Phase = corev1.ClaimLost
		Expect(k8sClient.Status().Update(ctx, claim)).To(Succeed())
		reconcileOnce()
		Expect(volumeStatus().Capacity).To(BeNil(), "a claim whose volume is lost keeps its old size, which is not shown")

		deleteClaim()
		reconcileOnce()

		Expect(volumeReady().Reason).To(Equal(treebindv1alpha1.ReasonClaimNotFound))
		Expect(volumeStatus()).To(BeNil(), "a claim that is gone is still described")
	})

	// The test environment runs no controller of the volumes, so the test binds the claim to the volume by hand, as that
	// controller does.
	It("names the driver in status.volume: the provisioner of the class, and the CSI driver once the claim is bound", func() {
		className, volumeName := fmt.Sprintf("placement-class-%d", claimCount), fmt.Sprintf("placement-pv-%d", claimCount)
		class := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: className}, Provisioner: provisioner}
		Expect(k8sClient.Create(ctx, class)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, class))).To(Succeed()) })
		createClaimOf("", className, corev1.ReadWriteOnce)
		createTreebind(nil)

		reconcileOnce()

		Expect(volumeStatus().Driver).To(Equal(provisioner), "a claim that is not bound names its provisioner")

		volume := &corev1.PersistentVolume{
			ObjectMeta: metav1.ObjectMeta{Name: volumeName},
			Spec: corev1.PersistentVolumeSpec{
				Capacity:         corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
				AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				StorageClassName: className,
				PersistentVolumeSource: corev1.PersistentVolumeSource{
					CSI: &corev1.CSIPersistentVolumeSource{Driver: csiDriver, VolumeHandle: volumeHandle},
				},
			},
		}
		Expect(k8sClient.Create(ctx, volume)).To(Succeed())
		DeferCleanup(func() {
			// Nothing lifts the finalizer that the API server gives a volume.
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, volume))).To(Succeed())
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(volume), volume); err == nil {
				volume.Finalizers = nil
				Expect(client.IgnoreNotFound(k8sClient.Update(ctx, volume))).To(Succeed())
			}
		})
		claim := &corev1.PersistentVolumeClaim{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: claimName, Namespace: namespace}, claim)).To(Succeed())
		claim.Spec.VolumeName = volumeName
		Expect(k8sClient.Update(ctx, claim)).To(Succeed())
		bindClaim("1Gi")

		reconcileOnce()

		described := volumeStatus()
		Expect(described.Driver).To(Equal(csiDriver), "a bound claim names the CSI driver of its volume")
		Expect(described.Capacity).NotTo(BeNil())
		Expect(described.Capacity.String()).To(Equal("1Gi"))
		treebind := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key, treebind)).To(Succeed())
		written := treebind.ResourceVersion
		reconcileOnce()
		Expect(k8sClient.Get(ctx, key, treebind)).To(Succeed())
		Expect(treebind.ResourceVersion).To(Equal(written), "a pass that finds the same volume writes nothing")
	})

	// An upgrade must not stop a sync that runs: a Treebind that synced before this release refused its claim keeps its
	// sync objects, which are kept up to date, and VolumeReady and an event say what is wrong.
	It("keeps the sync objects that are there when the claim is refused, updates them, and warns", func() {
		createClaim(corev1.ReadWriteOnce)
		createTreebind(appSelector())
		reconcileOnce()
		makeReady()
		reconcileOnce()
		Expect(recorded()).To(BeEmpty())
		deleteClaim()
		createClaim(corev1.ReadWriteOncePod)
		treebind := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key, treebind)).To(Succeed())
		treebind.Spec.Sync.Interval = &metav1.Duration{Duration: 45 * time.Second}
		Expect(k8sClient.Update(ctx, treebind)).To(Succeed())

		reconcileOnce()

		Expect(agentEnvironmentOf(statefulSet().Spec.Template.Spec.Containers[0])).To(
			HaveKeyWithValue(agentconfig.EnvSyncInterval, "45s"), "the template is not updated")
		Expect(volumeReady().Status).To(Equal(metav1.ConditionFalse))
		Expect(volumeReady().Reason).To(Equal(treebindv1alpha1.ReasonReadWriteOncePodClaim))
		Expect(volumeReady().Message).To(ContainSubstring("kept and updated, so that an upgrade does not stop"))
		Expect(recorded()).To(ConsistOf(HavePrefix("Warning ReadWriteOncePodClaim VolumeReady is False: The claim")))

		makeReady()
		reconcileOnce()
		Expect(ready().Status).To(Equal(metav1.ConditionTrue), "a sync that runs is not made not ready by the upgrade")
	})

	It("says in VolumeReady what the agent found of the volume, and in Ready while no sync pod is ready", func() {
		createClaim(corev1.ReadWriteOnce)
		createTreebind(nil)
		reconcileOnce()
		Expect(volumeReady().Reason).To(Equal(treebindv1alpha1.ReasonAwaitingAgentReport))

		reportSynced(metav1.ConditionFalse, treebindv1alpha1.ReasonNoAtomicRename)
		reconcileOnce()

		Expect(volumeReady().Status).To(Equal(metav1.ConditionFalse))
		Expect(volumeReady().Reason).To(Equal(treebindv1alpha1.ReasonNoAtomicRename))
		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonVolumeNotReady))
		Expect(ready().Message).To(Equal("0 of 1 sync pods ready, and VolumeReady is False: NoAtomicRename"))
		Expect(recorded()).To(ConsistOf(HavePrefix("Warning NoAtomicRename VolumeReady is False: ")))

		reportSynced(metav1.ConditionTrue, treebindv1alpha1.ReasonInSync)
		makeReady()
		reconcileOnce()

		Expect(volumeReady().Status).To(Equal(metav1.ConditionTrue))
		Expect(volumeReady().Reason).To(Equal(treebindv1alpha1.ReasonVolumeChecked))
		Expect(ready().Status).To(Equal(metav1.ConditionTrue))
		Expect(recorded()).To(ConsistOf(HavePrefix("Normal VolumeChecked VolumeReady is True: ")))
	})

	It("reads the claim of a Treebind without appSelector too, and rewrites the template when one is added", func() {
		createClaim(corev1.ReadWriteOnce)
		createTreebind(nil)

		reconcileOnce()

		Expect(reader.claims).To(Equal(1))
		Expect(affinity()).To(BeNil())

		treebind := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key, treebind)).To(Succeed())
		treebind.Spec.Placement.AppSelector = appSelector()
		Expect(k8sClient.Update(ctx, treebind)).To(Succeed())
		reconcileOnce()

		Expect(affinity()).To(Equal(besideTheApplication()))

		written := statefulSet().ResourceVersion
		reconcileOnce()
		Expect(statefulSet().ResourceVersion).To(Equal(written), "a pass with nothing to do writes nothing")
	})

	// changeWhileTheClaimCannotBeRead scales the sync pod away and changes a setting of the agent, which the next pass
	// has to put right whether it can read the claim or not, and returns the error of that pass.
	changeWhileTheClaimCannotBeRead := func(readError error) error {
		GinkgoHelper()
		scaled := statefulSet()
		none := int32(0)
		scaled.Spec.Replicas = &none
		Expect(k8sClient.Update(ctx, scaled)).To(Succeed())
		treebind := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key, treebind)).To(Succeed())
		treebind.Spec.Sync.Interval = &metav1.Duration{Duration: 45 * time.Second}
		Expect(k8sClient.Update(ctx, treebind)).To(Succeed())

		reader.err = readError
		_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})

		got := statefulSet()
		Expect(got.Spec.Replicas).To(HaveValue(BeEquivalentTo(1)), "the replica is not restored")
		Expect(agentEnvironmentOf(got.Spec.Template.Spec.Containers[0])).To(
			HaveKeyWithValue(agentconfig.EnvSyncInterval, "45s"), "the template is not updated")
		Expect(got.Spec.Template.Spec.Affinity).To(Equal(besideTheApplication()), "the affinity is not kept")
		return err
	}

	DescribeTable("keeps the affinity and Ready, and tries again, when the claim cannot be read for now",
		func(readError error) {
			createClaim(corev1.ReadWriteOnce)
			createTreebind(appSelector())
			reconcileOnce()
			makeReady()
			reconcileOnce()
			Expect(ready().Status).To(Equal(metav1.ConditionTrue))
			written := statefulSet().ResourceVersion

			reader.err = readError
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})

			Expect(err).To(MatchError(readError), "the error asks for another pass")
			Expect(ready().Status).To(Equal(metav1.ConditionTrue))
			Expect(statefulSet().ResourceVersion).To(Equal(written), "a pass with nothing to change writes nothing")

			Expect(changeWhileTheClaimCannotBeRead(readError)).To(MatchError(readError))
			Expect(ready().Reason).NotTo(Equal(treebindv1alpha1.ReasonReconcileFailed))
		},
		Entry("too many requests", apierrors.NewTooManyRequests("slow down", 1)),
		Entry("an internal error", apierrors.NewInternalError(errors.New("etcd leader changed"))),
		Entry("a timeout of the server", apierrors.NewTimeoutError("timed out", 1)),
		Entry("a timeout of the call", context.DeadlineExceeded),
	)

	// No retry cures a right that is missing, so Ready says it, and the sync pod is still looked after.
	It("says in Ready that the operator may not read the claim, and still looks after the sync pod", func() {
		createClaim(corev1.ReadWriteOnce)
		createTreebind(appSelector())
		reconcileOnce()
		forbidden := apierrors.NewForbidden(corev1.Resource("persistentvolumeclaims"), claimName, errors.New("no rule"))

		err := changeWhileTheClaimCannotBeRead(forbidden)

		Expect(apierrors.IsForbidden(err)).To(BeTrue(), "got %v", err)
		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonReconcileFailed))
		Expect(ready().Message).To(And(
			ContainSubstring("PersistentVolumeClaim "+namespace+"/"+claimName), ContainSubstring("forbidden")))
	})

	It("makes no sync pod while the claim has never been read", func() {
		createClaim(corev1.ReadWriteMany)
		createTreebind(appSelector())
		reader.err = apierrors.NewTooManyRequests("slow down", 1)

		_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})

		Expect(apierrors.IsTooManyRequests(err)).To(BeTrue(), "got %v", err)
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, syncKey, &appsv1.StatefulSet{}))).To(BeTrue())
		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonReconcileFailed))
		Expect(volumeReady().Status).To(Equal(metav1.ConditionUnknown))
		Expect(volumeReady().Reason).To(Equal(treebindv1alpha1.ReasonClaimUnreadable))
	})

	DescribeTable("says in Ready that a selector is one that Kubernetes does not take, whatever the claim",
		func(accessMode corev1.PersistentVolumeAccessMode) {
			createClaim(accessMode)
			createTreebind(badSelectors()["an unknown operator"])

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})

			Expect(err).To(HaveOccurred())
			Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonReconcileFailed))
			Expect(ready().Message).To(And(ContainSubstring("spec.placement.appSelector"), ContainSubstring("Matches")))
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, syncKey, &appsv1.StatefulSet{}))).To(BeTrue())
		},
		Entry("ReadWriteOnce", corev1.ReadWriteOnce),
		Entry("ReadWriteMany", corev1.ReadWriteMany),
	)
})
