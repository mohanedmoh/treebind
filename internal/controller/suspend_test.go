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
	"net/http"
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
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
	"github.com/treebind/treebind/internal/statusclient"
	"github.com/treebind/treebind/internal/webhookreceiver"
)

// The pause of a Treebind with spec.suspend (suspend.go, docs/adr/0096).

// suspendedName is the name of the Treebind, and of its claim, in the tests of the pause.
const suspendedName = "wiki"

// recordedSuspended is the event of the poller for the start of a pause, as capturedEvents sums it up.
const recordedSuspended = "Normal Suspended Synced"

var _ = Describe("A suspended Treebind", func() {
	ctx := context.Background()
	var (
		namespace  string
		spaces     int
		clock      time.Time
		recorder   *capturedEvents
		reconciler *TreebindReconciler
	)

	// operator is the reconcile of the spec of a new process with the image, which replaces one sync pod at a time.
	operator := func(image string) *TreebindReconciler {
		GinkgoHelper()
		metrics, err := NewMetrics(prometheus.NewRegistry())
		Expect(err).NotTo(HaveOccurred())
		return &TreebindReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient, AgentImage: image, AgentMaxUnavailable: 1,
			StatusIssuer: testIssuer, StatusSubject: testSubject, StatusKeys: newTestPublisher(), Metrics: metrics,
			Recorder: recorder, now: func() time.Time { return clock },
		}
	}

	BeforeEach(func() {
		spaces++
		namespace = fmt.Sprintf("suspend-%d", spaces)
		Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}})).To(Succeed())
		clock = time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
		recorder = &capturedEvents{}
		reconciler = operator(testImage)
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

	key := func(name string) types.NamespacedName { return types.NamespacedName{Namespace: namespace, Name: name} }
	makeClaim := func(name string) {
		GinkgoHelper()
		Expect(k8sClient.Create(ctx, &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
				},
			},
		})).To(Succeed())
	}
	// create makes a Treebind on a claim of its own name.
	create := func(name string, change func(*treebindv1alpha1.Treebind)) {
		GinkgoHelper()
		treebind := newTreebind(name)
		treebind.Namespace = namespace
		treebind.Spec.Target.ClaimName = name
		if change != nil {
			change(treebind)
		}
		Expect(k8sClient.Create(ctx, treebind)).To(Succeed())
	}
	get := func(name string) *treebindv1alpha1.Treebind {
		GinkgoHelper()
		treebind := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key(name), treebind)).To(Succeed())
		return treebind
	}
	suspend := func(name string, suspended bool) {
		GinkgoHelper()
		treebind := get(name)
		treebind.Spec.Suspend = suspended
		Expect(k8sClient.Update(ctx, treebind)).To(Succeed())
	}
	statefulSet := func(name string) *appsv1.StatefulSet {
		GinkgoHelper()
		got := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, key(name+"-sync"), got)).To(Succeed())
		return got
	}
	pass := func(name string) reconcile.Result {
		GinkgoHelper()
		result, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key(name)})
		Expect(err).NotTo(HaveOccurred())
		return result
	}
	// pods plays the StatefulSet controller, which has seen the StatefulSet as it is now and counts so many pods, all of
	// them ready or not. It counts a pod that is stopping until the pod is gone.
	pods := func(name string, count int32, ready bool) {
		GinkgoHelper()
		got := statefulSet(name)
		revision := fmt.Sprintf("%s-%d", got.Name, got.Generation)
		got.Status = appsv1.StatefulSetStatus{ObservedGeneration: got.Generation, Replicas: count, UpdateRevision: revision}
		if ready {
			got.Status.ReadyReplicas, got.Status.UpdatedReplicas, got.Status.CurrentReplicas = count, count, count
			got.Status.CurrentRevision = revision
		}
		Expect(k8sClient.Status().Update(ctx, got)).To(Succeed())
	}
	conditionOf := func(name, conditionType string) metav1.Condition {
		GinkgoHelper()
		condition := meta.FindStatusCondition(get(name).Status.Conditions, conditionType)
		Expect(condition).NotTo(BeNil(), conditionType)
		return *condition
	}
	expectReady := func(name string, status metav1.ConditionStatus, reason string) {
		GinkgoHelper()
		ready := conditionOf(name, treebindv1alpha1.ConditionReady)
		Expect(string(ready.Status)+" "+ready.Reason).To(Equal(string(status)+" "+reason), ready.Message)
		Expect(ready.ObservedGeneration).To(Equal(get(name).Generation))
	}
	// running makes a Treebind whose sync pod is ready.
	running := func(name string) {
		GinkgoHelper()
		makeClaim(name)
		create(name, nil)
		pass(name)
		pods(name, 1, true)
		pass(name)
		expectReady(name, metav1.ConditionTrue, treebindv1alpha1.ReasonSyncPodReady)
	}

	It("stops the sync pod, says when it is gone, and starts it again with the template that it had", func() {
		running(suspendedName)
		before := statefulSet(suspendedName).Spec.Template

		suspend(suspendedName, true)
		pass(suspendedName)
		Expect(*statefulSet(suspendedName).Spec.Replicas).To(BeZero())
		Expect(statefulSet(suspendedName).Spec.Template).To(Equal(before))
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspending)

		By("the StatefulSet controller has seen it, and the pod is still stopping")
		pods(suspendedName, 1, false)
		pass(suspendedName)
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspending)
		Expect(conditionOf(suspendedName, treebindv1alpha1.ConditionReady).Message).To(ContainSubstring(suspendedName + "-sync-0"))

		By("the pod is gone")
		pods(suspendedName, 0, false)
		pass(suspendedName)
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspended)

		By("the end of the pause")
		suspend(suspendedName, false)
		pass(suspendedName)
		Expect(*statefulSet(suspendedName).Spec.Replicas).To(Equal(int32(1)))
		Expect(statefulSet(suspendedName).Spec.Template).To(Equal(before))
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSyncPodNotReady)
		pods(suspendedName, 1, true)
		pass(suspendedName)
		expectReady(suspendedName, metav1.ConditionTrue, treebindv1alpha1.ReasonSyncPodReady)
	})

	It("does not say that the pod is gone from a count that is of before the pause", func() {
		running(suspendedName)
		got := statefulSet(suspendedName)
		got.Status = appsv1.StatefulSetStatus{ObservedGeneration: got.Generation}
		Expect(k8sClient.Status().Update(ctx, got)).To(Succeed())

		suspend(suspendedName, true)
		pass(suspendedName)
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspending)
	})

	It("makes no sync pod for one that is created suspended", func() {
		makeClaim(suspendedName)
		create(suspendedName, func(treebind *treebindv1alpha1.Treebind) { treebind.Spec.Suspend = true })
		pass(suspendedName)
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspended)
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key(suspendedName+"-sync"), &appsv1.StatefulSet{}))).To(BeTrue())

		suspend(suspendedName, false)
		pass(suspendedName)
		Expect(*statefulSet(suspendedName).Spec.Replicas).To(Equal(int32(1)))
	})

	// expectVolumeUnknown expects that nothing is said of the volume, and that no event calls a person for it.
	expectVolumeUnknown := func(name string) {
		GinkgoHelper()
		volume := conditionOf(name, treebindv1alpha1.ConditionVolumeReady)
		Expect(string(volume.Status) + " " + volume.Reason).To(Equal("Unknown Suspended"))
		for _, event := range recorder.taken() {
			Expect(event.eventType).NotTo(Equal(corev1.EventTypeWarning), "%s: %s", event.reason, event.note)
		}
	}

	It("is suspended also while its claim is not there, and says that the claim is missing when the pause ends", func() {
		create(suspendedName, func(treebind *treebindv1alpha1.Treebind) { treebind.Spec.Suspend = true })
		pass(suspendedName)
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspended)
		expectVolumeUnknown(suspendedName)

		suspend(suspendedName, false)
		pass(suspendedName)
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonVolumeNotReady)
		Expect(conditionOf(suspendedName, treebindv1alpha1.ConditionVolumeReady).Reason).
			To(Equal(treebindv1alpha1.ReasonClaimNotFound))

		makeClaim(suspendedName)
		pass(suspendedName)
		Expect(*statefulSet(suspendedName).Spec.Replicas).To(Equal(int32(1)))
	})

	It("stays suspended, and calls nobody, when its claim is taken away to make another of the name", func() {
		running(suspendedName)
		suspend(suspendedName, true)
		pass(suspendedName)
		pods(suspendedName, 0, false)
		claim := &corev1.PersistentVolumeClaim{}
		Expect(k8sClient.Get(ctx, key(suspendedName), claim)).To(Succeed())
		claim.Finalizers = nil
		Expect(k8sClient.Update(ctx, claim)).To(Succeed())
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, claim))).To(Succeed())

		pass(suspendedName)
		Expect(*statefulSet(suspendedName).Spec.Replicas).To(BeZero())
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspended)
		expectVolumeUnknown(suspendedName)
	})

	// refuse gives the Treebind a repository that the operator makes no sync pod for: the reconciler of the test allows a
	// GitHub App with no host but GitHub's own.
	refuse := func(treebind *treebindv1alpha1.Treebind) {
		treebind.Spec.Repository.URL = "https://github.example.com/acme/app.git"
		treebind.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{GitHubApp: &treebindv1alpha1.GitHubAppSpec{
			AppID: 1, InstallationID: 2, PrivateKeySecretRef: treebindv1alpha1.KeySelector{Name: "github-app", Key: "key"},
		}}
	}
	edit := func(name string, change func(*treebindv1alpha1.Treebind)) {
		GinkgoHelper()
		treebind := get(name)
		change(treebind)
		Expect(k8sClient.Update(ctx, treebind)).To(Succeed())
	}
	// paused makes a Treebind that ran and is suspended, with its pod gone.
	paused := func(name string) {
		GinkgoHelper()
		running(name)
		suspend(name, true)
		pass(name)
		pods(name, 0, false)
		pass(name)
		expectReady(name, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspended)
	}
	// through is the client of the API server with the calls that the functions take over.
	through := func(calls interceptor.Funcs) client.WithWatch {
		GinkgoHelper()
		direct, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		return interceptor.NewClient(direct, calls)
	}
	// makePod makes a pod that nothing runs, since envtest has no kubelet, and that is there until it is let go.
	makePod := func(name string, change func(*corev1.Pod)) *corev1.Pod {
		GinkgoHelper()
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: suspendedName, Image: testImage}}},
		}
		if change != nil {
			change(pod)
		}
		Expect(k8sClient.Create(ctx, pod)).To(Succeed())
		DeferCleanup(func() {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, pod, client.GracePeriodSeconds(0)))).To(Succeed())
		})
		return pod
	}

	It("does not say that the claim is free while a pod of the application still has the agent of the mode before", func() {
		makeClaim(suspendedName)
		create(suspendedName, func(treebind *treebindv1alpha1.Treebind) {
			treebind.Spec.Placement.Mode = treebindv1alpha1.PlacementModeSidecar
		})
		labels := map[string]string{sidecarLabel(): suspendedName}
		agent := []corev1.Container{{
			Name: sidecarContainerName, Image: testImage, RestartPolicy: new(corev1.ContainerRestartPolicyAlways),
		}}
		pod := makePod("app-1", func(pod *corev1.Pod) {
			pod.Labels = labels
			pod.Finalizers = []string{"treebind.example.org/test"}
			pod.Spec.InitContainers = agent
		})
		makePod("app-2", func(pod *corev1.Pod) { pod.Labels = labels })
		ended := makePod("app-3", func(pod *corev1.Pod) { pod.Labels, pod.Spec.InitContainers = labels, agent })
		ended.Status.Phase = corev1.PodFailed
		Expect(k8sClient.Status().Update(ctx, ended)).To(Succeed())
		pass(suspendedName)

		edit(suspendedName, func(treebind *treebindv1alpha1.Treebind) {
			treebind.Spec.Placement.Mode = treebindv1alpha1.PlacementModeStandalone
			treebind.Spec.Suspend = true
		})
		result := pass(suspendedName)
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspending)
		message := conditionOf(suspendedName, treebindv1alpha1.ConditionReady).Message
		Expect(message).To(ContainSubstring("app-1"))
		Expect(message).NotTo(ContainSubstring("app-2"), "a pod without the agent does not use the claim for Treebind")
		Expect(message).NotTo(ContainSubstring("app-3"), "a pod that has ended does not write")
		Expect(result.RequeueAfter).To(BeNumerically("<=", 2*syncPodRecheck), "nothing says when the pod is gone")

		By("the pod is told to stop, and is not gone")
		Expect(k8sClient.Delete(ctx, pod, client.GracePeriodSeconds(0))).To(Succeed())
		pass(suspendedName)
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspending)

		By("the pod is gone")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pod), pod)).To(Succeed())
		pod.Finalizers = nil
		Expect(k8sClient.Update(ctx, pod)).To(Succeed())
		pass(suspendedName)
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspended)
	})

	It("does not say that the claim is free while the sync pod is there and its StatefulSet counts none", func() {
		running(suspendedName)
		pod := makePod(suspendedName+"-sync-0", nil)
		suspend(suspendedName, true)
		pass(suspendedName)
		pods(suspendedName, 0, false)
		result := pass(suspendedName)
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspending)
		Expect(result.RequeueAfter).To(BeNumerically("<=", 2*syncPodRecheck))

		Expect(k8sClient.Delete(ctx, pod, client.GracePeriodSeconds(0))).To(Succeed())
		pass(suspendedName)
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspended)
	})

	It("does not say that the claim is free from an old read of the StatefulSet", func() {
		paused(suspendedName)
		old := statefulSet(suspendedName)
		suspend(suspendedName, false)
		pass(suspendedName)
		// The StatefulSet controller has seen that there is to be a pod again, and has not made it yet.
		pods(suspendedName, 0, false)
		pass(suspendedName)

		// The cache has the StatefulSet as it was in the pause before, with no replica and no pod.
		edit(suspendedName, func(treebind *treebindv1alpha1.Treebind) { treebind.Spec.Suspend = true })
		reconciler.Client = through(interceptor.Funcs{Get: func(
			ctx context.Context, c client.WithWatch, key client.ObjectKey, object client.Object, options ...client.GetOption,
		) error {
			if got, ok := object.(*appsv1.StatefulSet); ok {
				old.DeepCopyInto(got)
				return nil
			}
			return c.Get(ctx, key, object, options...)
		}})
		pass(suspendedName)
		Expect(*statefulSet(suspendedName).Spec.Replicas).To(Equal(int32(1)), "the case is one of an old read")
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspending)

		By("the cache has caught up")
		reconciler.Client = k8sClient
		pass(suspendedName)
		pods(suspendedName, 0, false)
		pass(suspendedName)
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspended)
	})

	It("does not say that the claim is free when it cannot find out", func() {
		running(suspendedName)
		suspend(suspendedName, true)
		pass(suspendedName)
		pods(suspendedName, 0, false)
		reconciler.APIReader = through(interceptor.Funcs{List: func(
			ctx context.Context, c client.WithWatch, list client.ObjectList, options ...client.ListOption,
		) error {
			if _, ok := list.(*corev1.PodList); ok {
				return errors.New("the API server is overloaded")
			}
			return c.List(ctx, list, options...)
		}})
		_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key(suspendedName)})
		Expect(err).To(MatchError(ContainSubstring("the API server is overloaded")))
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonReconcileFailed)
	})

	It("does not say that the claim is free for a StatefulSet that it does not control and cannot stop", func() {
		running(suspendedName)
		orphan := statefulSet(suspendedName)
		orphan.OwnerReferences = nil
		Expect(k8sClient.Update(ctx, orphan)).To(Succeed())
		for _, change := range []func(*treebindv1alpha1.Treebind){
			func(treebind *treebindv1alpha1.Treebind) { treebind.Spec.Suspend = true }, refuse,
		} {
			edit(suspendedName, change)
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key(suspendedName)})
			Expect(err).To(MatchError(errNotTheTreebinds))
			expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonReconcileFailed)
			Expect(*statefulSet(suspendedName).Spec.Replicas).To(Equal(int32(1)))
		}
	})

	It("stops the sync pod also when the API server refuses its template, or its Service is not the Treebind's", func() {
		running("template")
		edit("template", func(treebind *treebindv1alpha1.Treebind) {
			treebind.Spec.Agent = &treebindv1alpha1.AgentSpec{PriorityClassName: "Not_A_Name"}
		})
		running("service")
		service := &corev1.Service{}
		Expect(k8sClient.Get(ctx, key("service-sync"), service)).To(Succeed())
		service.OwnerReferences = nil
		Expect(k8sClient.Update(ctx, service)).To(Succeed())

		for _, name := range []string{"template", "service"} {
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key(name)})
			Expect(err).To(HaveOccurred(), "the case is one that the operator cannot bring up to date")
			suspend(name, true)
			pass(name)
			Expect(*statefulSet(name).Spec.Replicas).To(BeZero())
			pods(name, 0, false)
			pass(name)
			expectReady(name, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspended)
		}
	})

	It("takes back that the claim is free before it starts the sync pod again", func() {
		paused(suspendedName)
		suspend(suspendedName, false)
		// Somebody suspends it again while the pass writes the status, so the write is refused.
		again := true
		reconciler.Client = through(interceptor.Funcs{SubResourceUpdate: func(
			ctx context.Context, c client.Client, resource string, object client.Object, options ...client.SubResourceUpdateOption,
		) error {
			if again {
				again = false
				suspend(suspendedName, true)
			}
			return c.SubResource(resource).Update(ctx, object, options...)
		}})
		_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key(suspendedName)})
		Expect(apierrors.IsConflict(err)).To(BeTrue(), "got: %v", err)
		Expect(conditionOf(suspendedName, treebindv1alpha1.ConditionReady).Reason).To(Equal(treebindv1alpha1.ReasonSuspended))
		Expect(*statefulSet(suspendedName).Spec.Replicas).To(BeZero(), "the status says that the claim is free, and the sync pod starts")
	})

	It("stops the sync pod also when the operator refuses the rest of the spec, and says that after the pause", func() {
		running(suspendedName)
		treebind := get(suspendedName)
		refuse(treebind)
		treebind.Spec.Suspend = true
		Expect(k8sClient.Update(ctx, treebind)).To(Succeed())

		pass(suspendedName)
		Expect(*statefulSet(suspendedName).Spec.Replicas).To(BeZero())
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspending)
		pods(suspendedName, 0, false)
		pass(suspendedName)
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspended)

		suspend(suspendedName, false)
		pass(suspendedName)
		ready := conditionOf(suspendedName, treebindv1alpha1.ConditionReady)
		Expect(ready.Reason).NotTo(BeElementOf(treebindv1alpha1.ReasonSuspended, treebindv1alpha1.ReasonSuspending))
		Expect(*statefulSet(suspendedName).Spec.Replicas).To(BeZero(), "a spec that is refused starts no pod")
	})

	It("is left alone by an upgrade of the operator, takes no place of the ones that are replaced, and resumes with the new template", func() {
		paused(suspendedName)
		running("other")
		before := statefulSet(suspendedName)

		reconciler = operator(upgradedImage)
		pass(suspendedName)
		Expect(statefulSet(suspendedName).ResourceVersion).To(Equal(before.ResourceVersion))
		expectReady(suspendedName, metav1.ConditionFalse, treebindv1alpha1.ReasonSuspended)
		pass("other")
		Expect(statefulSet("other").Spec.Template.Spec.Containers[0].Image).To(Equal(upgradedImage), "its place was taken")
		Expect(statefulSet("other").Annotations).To(HaveKey(replacingUntilAnnotation))

		By("the pause ends while the one place is taken, which a Treebind without a pod does not wait for")
		suspend(suspendedName, false)
		pass(suspendedName)
		resumed := statefulSet(suspendedName)
		Expect(resumed.Generation).To(Equal(before.Generation+1), "the replica and the template are not one write")
		Expect(*resumed.Spec.Replicas).To(Equal(int32(1)))
		Expect(resumed.Spec.Template.Spec.Containers[0].Image).To(Equal(upgradedImage))
	})

	It("gives back the place that it had among the sync pods that are replaced, and is not called late", func() {
		running("paused")
		running("other")
		reconciler = operator(upgradedImage)
		pass("paused")
		Expect(statefulSet("paused").Annotations).To(HaveKey(replacingUntilAnnotation))
		pods("paused", 1, false)
		pass("other")
		Expect(statefulSet("other").Spec.Template.Spec.Containers[0].Image).To(Equal(testImage), "the one place is taken")

		suspend("paused", true)
		pass("paused")
		Expect(statefulSet("paused").Annotations).NotTo(HaveKey(replacingUntilAnnotation))
		pass("other")
		Expect(statefulSet("other").Spec.Template.Spec.Containers[0].Image).To(Equal(upgradedImage))

		By("much later")
		clock = clock.Add(time.Hour)
		pods("paused", 0, false)
		pass("paused")
		for _, event := range recorder.taken() {
			Expect(event.reason).NotTo(Equal(ReasonSyncPodReplacementLate))
		}
	})

	It("is refused with the agent in the pods of the application, which the operator cannot take out", func() {
		treebind := newTreebind(suspendedName)
		treebind.Namespace = namespace
		treebind.Spec.Placement.Mode = treebindv1alpha1.PlacementModeSidecar
		treebind.Spec.Suspend = true
		err := k8sClient.Create(ctx, treebind)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
		Expect(err).To(MatchError(ContainSubstring("suspend must not be true with placement.mode sidecar")))

		treebind = newTreebind(suspendedName)
		treebind.Namespace = namespace
		treebind.Spec.Placement.Mode = treebindv1alpha1.PlacementModeSidecar
		Expect(k8sClient.Create(ctx, treebind)).To(Succeed())
		treebind.Spec.Suspend = true
		Expect(apierrors.IsInvalid(k8sClient.Update(ctx, treebind))).To(BeTrue())
	})
})

var _ = Describe("The status poller of a suspended Treebind", func() {
	ctx := context.Background()
	var (
		clock    *fakeClock
		agents   *fakeAgents
		recorder *capturedEvents
		registry *prometheus.Registry
		poller   *StatusPollerReconciler
		name     types.NamespacedName
		counter  int
	)

	// The conditions that the poller makes, but for HookFailed, which only a Treebind with the hook has.
	polled := []string{
		treebindv1alpha1.ConditionSynced, treebindv1alpha1.ConditionConflict, treebindv1alpha1.ConditionFilesLeftOut,
		treebindv1alpha1.ConditionGitHostReachable, treebindv1alpha1.ConditionVolumeRoomLow,
		treebindv1alpha1.ConditionPullsDelayed, treebindv1alpha1.ConditionAgentUnreachable,
	}

	BeforeEach(func() {
		counter++
		clock, agents, recorder, registry = newFakeClock(), &fakeAgents{}, &capturedEvents{}, prometheus.NewRegistry()
		metrics, err := NewMetrics(registry)
		Expect(err).NotTo(HaveOccurred())
		poller = &StatusPollerReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), Agents: agents, StatusKeys: newTestPublisher(), now: clock.Now,
			AgentImage: testImage, StatusIssuer: testIssuer, StatusSubject: testSubject, Recorder: recorder, Metrics: metrics,
		}
		treebind := newTreebind(fmt.Sprintf("poll-suspended-%d", counter))
		Expect(k8sClient.Create(ctx, treebind)).To(Succeed())
		name = client.ObjectKeyFromObject(treebind)
		treebind.Status.ObservedGeneration = treebind.Generation
		Expect(k8sClient.Status().Update(ctx, treebind)).To(Succeed())
		DeferCleanup(func() {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, treebind))).To(Succeed())
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: treebind.Name + "-sync-keys", Namespace: treebind.Namespace},
			}))).To(Succeed())
		})
	})

	get := func() *treebindv1alpha1.Treebind {
		GinkgoHelper()
		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, name, got)).To(Succeed())
		return got
	}
	poll := func() reconcile.Result {
		GinkgoHelper()
		result, err := poller.Reconcile(ctx, reconcile.Request{NamespacedName: name})
		Expect(err).NotTo(HaveOccurred())
		return result
	}
	suspend := func(suspended bool) {
		GinkgoHelper()
		treebind := get()
		treebind.Spec.Suspend = suspended
		Expect(k8sClient.Update(ctx, treebind)).To(Succeed())
	}
	expectAll := func(status metav1.ConditionStatus, reason string, but ...string) {
		GinkgoHelper()
		treebind := get()
		for _, conditionType := range polled {
			condition := meta.FindStatusCondition(treebind.Status.Conditions, conditionType)
			Expect(condition).NotTo(BeNil(), conditionType)
			want := reason
			if len(but) == 2 && but[0] == conditionType {
				want = but[1]
			}
			Expect(string(condition.Status)+" "+condition.Reason).To(Equal(string(status)+" "+want), conditionType)
			Expect(condition.ObservedGeneration).To(Equal(treebind.Generation), conditionType)
		}
	}
	lastSeen := func() map[string]float64 {
		GinkgoHelper()
		return gatheredSeries(registry, metricInSyncSeen)
	}

	It("does not ask the agent, says Suspended, keeps the last agreement, and begins again after the pause", func() {
		agents.answer(currentReport(get(), commitOne))
		poll()
		Expect(lastSeen()).To(HaveLen(1))
		asked, agreed := len(agents.asked()), get().Status

		suspend(true)
		result := poll()
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(agents.asked()).To(HaveLen(asked), "the agent was asked")
		expectAll(metav1.ConditionUnknown, treebindv1alpha1.ReasonSuspended)
		Expect(get().Status.LastSyncedCommit).To(Equal(agreed.LastSyncedCommit))
		Expect(get().Status.LastSyncTime).To(Equal(agreed.LastSyncTime))
		Expect(lastSeen()).To(BeEmpty(), "the alert on the last time in sync would fire during the pause")
		Expect(recorder.summaries()).To(Equal([]string{recordedInSync, recordedSuspended}))

		By("a pause of days writes nothing more")
		version := get().ResourceVersion
		clock.Advance(72 * time.Hour)
		poll()
		Expect(get().ResourceVersion).To(Equal(version))
		Expect(lastSeen()).To(BeEmpty())

		By("the end of the pause, with a sync pod that does not run yet")
		suspend(false)
		agents.set(errPodNotRunning)
		poll()
		expectAll(metav1.ConditionUnknown, treebindv1alpha1.ReasonAwaitingAgentReport,
			treebindv1alpha1.ConditionAgentUnreachable, treebindv1alpha1.ReasonAgentNotRunning)
		for _, seen := range lastSeen() {
			Expect(seen).To(Equal(seconds(clock.Now())), "the time without a sync counts from the end of the pause")
		}
		Expect(lastSeen()).To(HaveLen(1))

		By("a start that takes longer than an outage may is still a start")
		clock.Advance(2 * statusUnreachableAfter)
		poll()
		expectAll(metav1.ConditionUnknown, treebindv1alpha1.ReasonAwaitingAgentReport,
			treebindv1alpha1.ConditionAgentUnreachable, treebindv1alpha1.ReasonAgentNotRunning)

		By("the first report")
		agents.set(nil)
		agents.answer(currentReport(get(), ""))
		poll()
		agents.answer(currentReport(get(), commitOne))
		poll()
		Expect(recorder.summaries()).To(Equal([]string{
			recordedInSync, recordedSuspended, "Normal SyncPending Synced", recordedInSync,
		}))
	})

	It("records an event for a report that comes with the first poll after the pause", func() {
		agents.answer(currentReport(get(), commitOne))
		poll()
		suspend(true)
		poll()
		suspend(false)
		agents.answer(currentReport(get(), commitOne))
		poll()
		Expect(recorder.summaries()).To(Equal([]string{recordedInSync, recordedSuspended, recordedInSync}))
	})

	It("counts the time without a sync from the end of the pause also in an operator that did not see the pause", func() {
		agents.answer(currentReport(get(), commitOne))
		poll()
		suspend(true)
		poll()
		clock.Advance(72 * time.Hour)
		suspend(false)
		agents.set(errPodNotRunning)
		poll()
		resumed := clock.Now()

		registry = prometheus.NewRegistry()
		metrics, err := NewMetrics(registry)
		Expect(err).NotTo(HaveOccurred())
		poller.Metrics = metrics
		clock.Advance(time.Minute)
		poll()
		Expect(lastSeen()).To(HaveLen(1))
		for _, seen := range lastSeen() {
			Expect(seen).To(Equal(seconds(resumed)))
		}
	})

	It("forgets a failure of before the pause", func() {
		agents.answer(currentReport(get(), commitOne))
		poll()
		agents.set(errNoConnection)
		poll()
		clock.Advance(statusUnreachableAfter)
		poll()
		Expect(meta.IsStatusConditionTrue(get().Status.Conditions, treebindv1alpha1.ConditionAgentUnreachable)).To(BeTrue())

		suspend(true)
		poll()
		expectAll(metav1.ConditionUnknown, treebindv1alpha1.ReasonSuspended)
		clock.Advance(time.Hour)
		suspend(false)
		poll()
		expectAll(metav1.ConditionUnknown, treebindv1alpha1.ReasonAwaitingAgentReport,
			treebindv1alpha1.ConditionAgentUnreachable, treebindv1alpha1.ReasonPollFailing)
	})

	It("says Suspended in HookFailed for one that has the hook, also when it is added during the pause", func() {
		suspend(true)
		poll()
		treebind := get()
		treebind.Spec.Hooks = &treebindv1alpha1.HooksSpec{PostPull: &treebindv1alpha1.PostPullHookSpec{
			Service: treebindv1alpha1.HookServiceSpec{Name: suspendedName, Port: 8080}, Path: "/reload",
		}}
		Expect(k8sClient.Update(ctx, treebind)).To(Succeed())
		poll()
		hook := meta.FindStatusCondition(get().Status.Conditions, treebindv1alpha1.ConditionHookFailed)
		Expect(hook).NotTo(BeNil())
		Expect(hook.Reason).To(Equal(treebindv1alpha1.ReasonSuspended))
	})
})

func TestATreebindWithItsAgentInThePodsOfTheApplicationIsNeverSuspended(t *testing.T) {
	treebind := syncPodTreebind()
	treebind.Spec.Suspend = true
	if !suspended(treebind) {
		t.Error("a Treebind with spec.suspend is not suspended")
	}
	// The schema refuses this one. Were there one, its agent would run on.
	treebind.Spec.Placement.Mode = treebindv1alpha1.PlacementModeSidecar
	if suspended(treebind) {
		t.Error("a Treebind is said to be suspended whose agent the operator cannot stop")
	}
}

func TestASuspendedTreebindAsksForNothingOfTheBudgetOfItsHost(t *testing.T) {
	treebinds := pollers("a", paceURL, 30*time.Second, 300)
	paused := pollers("b", paceURL, time.Second, 100)
	for i := range paused {
		paused[i].Spec.Suspend = true
	}
	if got := floorsOf(append(treebinds, paused...), HostBudget{PollsPerMinute: 600}); len(got) != 0 {
		t.Errorf("floorsOf = %v, want none: the ones that are not suspended are within the budget", got)
	}
}

func TestADeliveryForASuspendedTreebindIsDroppedAsOneThatStartsNothing(t *testing.T) {
	agents := &deliveringAgents{answers: map[string]func(context.Context) (*statusclient.DeliveryAnswer, error){"": answerWith(http.StatusAccepted, "")}}
	treebind := syncPodTreebind()
	treebind.Spec.Suspend = true

	answer := forwarderOf(agents).Forward(t.Context(), treebind, aDeliveryOfTheTest())

	if answer != (webhookreceiver.Answer{Status: http.StatusNoContent}) {
		t.Errorf("answer = %+v, want 204: a Git host counts an error as a failure of the webhook", answer)
	}
	if targets := agents.targets(); len(targets) != 0 {
		t.Errorf("the agent was called: %+v", targets)
	}
}
