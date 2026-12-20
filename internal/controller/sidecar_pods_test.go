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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

var _ = Describe("A Treebind that runs its agent in the pods of the application", func() {
	const (
		name      = "sidecar-mode"
		namespace = "default"
	)
	ctx := context.Background()
	key := types.NamespacedName{Name: name, Namespace: namespace}
	syncKey := types.NamespacedName{Name: name + "-sync", Namespace: namespace}
	var reconciler *TreebindReconciler
	var claimName string
	claims := 0

	reconcileOnce := func() {
		GinkgoHelper()
		_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
	}
	ready := func() *metav1.Condition {
		GinkgoHelper()
		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		condition := meta.FindStatusCondition(got.Status.Conditions, treebindv1alpha1.ConditionReady)
		Expect(condition).NotTo(BeNil())
		return condition
	}
	setMode := func(mode treebindv1alpha1.PlacementMode) {
		GinkgoHelper()
		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		got.Spec.Placement.Mode = mode
		Expect(k8sClient.Update(ctx, got)).To(Succeed())
	}
	// makePod makes a pod of the namespace with the label of the Treebind, and with the sidecar when it is asked for. The
	// pod is Running with its address and the sidecar running when running is true: envtest has no kubelet to say so.
	makePod := func(podName string, labelled, sidecar, running bool) {
		GinkgoHelper()
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: namespace},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "workload", Image: "example.com/workload:v1"}},
			},
		}
		if labelled {
			pod.Labels = map[string]string{sidecarLabel(): name}
		}
		if sidecar {
			always := corev1.ContainerRestartPolicyAlways
			pod.Spec.InitContainers = []corev1.Container{{Name: sidecarContainerName, Image: testImage, RestartPolicy: &always}}
		}
		Expect(k8sClient.Create(ctx, pod)).To(Succeed())
		if !running {
			return
		}
		pod.Status.Phase = corev1.PodRunning
		pod.Status.PodIP = testPodIP
		pod.Status.InitContainerStatuses = []corev1.ContainerStatus{{
			Name: sidecarContainerName, Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		}}
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
	}

	// makeClaim makes the claim of the Treebind. Without it VolumeReady is False, and says so in Ready.
	makeClaim := func(modes ...corev1.PersistentVolumeAccessMode) {
		GinkgoHelper()
		Expect(k8sClient.Create(ctx, &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: claimName, Namespace: namespace},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: modes,
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
				},
			},
		})).To(Succeed())
	}

	BeforeEach(func() {
		claims++
		claimName = fmt.Sprintf("sidecar-data-%d", claims)
		metrics, err := NewMetrics(prometheus.NewRegistry())
		Expect(err).NotTo(HaveOccurred())
		reconciler = &TreebindReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient, AgentImage: testImage,
			StatusIssuer: testIssuer, StatusSubject: testSubject, StatusKeys: newTestPublisher(), Metrics: metrics,
		}
		treebind := newTreebind(name)
		treebind.Spec.Target.ClaimName = claimName
		treebind.Spec.Placement.Mode = treebindv1alpha1.PlacementModeSidecar
		Expect(k8sClient.Create(ctx, treebind)).To(Succeed())
	})

	AfterEach(func() {
		pods := &corev1.PodList{}
		Expect(k8sClient.List(ctx, pods, client.InNamespace(namespace))).To(Succeed())
		for i := range pods.Items {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &pods.Items[i], client.GracePeriodSeconds(0)))).To(Succeed())
		}
		sync := metav1.ObjectMeta{Name: syncKey.Name, Namespace: namespace}
		for _, object := range []client.Object{
			&treebindv1alpha1.Treebind{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}},
			&appsv1.StatefulSet{ObjectMeta: sync}, &corev1.Service{ObjectMeta: sync},
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: syncKey.Name + "-keys", Namespace: namespace}},
			&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: claimName, Namespace: namespace}},
		} {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, object))).To(Succeed())
		}
	})

	It("makes no sync pod, and says that no pod has the label", func() {
		makeClaim(corev1.ReadWriteOnce)
		reconcileOnce()

		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, syncKey, &appsv1.StatefulSet{}))).To(BeTrue(), "no StatefulSet")
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, syncKey, &corev1.Service{}))).To(BeTrue(), "no Service")
		Expect(ready().Status).To(Equal(metav1.ConditionFalse))
		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonNoAgentPod))
		Expect(ready().Message).To(ContainSubstring(sidecarLabel() + "=" + name))
		supported := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key, supported)).To(Succeed())
		Expect(meta.FindStatusCondition(supported.Status.Conditions, treebindv1alpha1.ConditionSpecSupported).Status).
			To(Equal(metav1.ConditionTrue), "the mode is implemented")
	})

	It("names the pods that have the label and no sidecar, and no others", func() {
		makeClaim(corev1.ReadWriteOnce)
		makePod("app-b", true, false, true)
		makePod("app-a", true, false, true)
		makePod("other-app", false, false, true)
		reconcileOnce()

		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonPodsWithoutSidecar))
		Expect(ready().Message).To(ContainSubstring("2 pods"))
		Expect(ready().Message).To(ContainSubstring("app-a, app-b"))
		Expect(ready().Message).NotTo(ContainSubstring("other-app"))
	})

	It("is ready when the pods that have the label run the sidecar and the agent has synced, and counts the ones that run it", func() {
		makeClaim(corev1.ReadWriteOnce)
		makePod("app-a", true, true, true)
		makePod("app-b", true, true, false)
		reconcileOnce()

		By("waiting for the first sync, as the sync pod does")
		Expect(ready().Status).To(Equal(metav1.ConditionFalse))
		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonSyncPodNotReady))
		Expect(ready().Message).To(Equal("1 of 2 pods run the sync container, and none has synced yet"))

		By("being ready once the poller says that the sync passed")
		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		meta.SetStatusCondition(&got.Status.Conditions, metav1.Condition{
			Type: treebindv1alpha1.ConditionSynced, Status: metav1.ConditionTrue, Reason: treebindv1alpha1.ReasonSyncPending,
			ObservedGeneration: got.Generation,
		})
		Expect(k8sClient.Status().Update(ctx, got)).To(Succeed())
		reconcileOnce()
		Expect(ready().Status).To(Equal(metav1.ConditionTrue))
		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonSyncPodReady))
		Expect(ready().Message).To(Equal("1 of 2 pods run the sync container"))
	})

	It("looks at the pods again soon, since nothing tells it when they change", func() {
		makeClaim(corev1.ReadWriteOnce)
		makePod("app-a", true, true, true)

		result, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})

		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(result.RequeueAfter).To(BeNumerically("<=", syncPodRecheck+syncPodRecheck/4))
	})

	It("is not ready with a claim that it refuses, however well the container runs", func() {
		makeClaim(corev1.ReadOnlyMany)
		makePod("app-a", true, true, true)
		reconcileOnce()

		Expect(ready().Status).To(Equal(metav1.ConditionFalse))
		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonVolumeNotReady))
		Expect(ready().Message).To(ContainSubstring(treebindv1alpha1.ReasonReadOnlyClaim))
	})

	It("is not ready while no sidecar runs yet", func() {
		makeClaim(corev1.ReadWriteOnce)
		makePod("app-a", true, true, false)
		reconcileOnce()

		Expect(ready().Status).To(Equal(metav1.ConditionFalse))
		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonSyncPodNotReady))
	})

	It("does not count a pod of a Job that is done", func() {
		makeClaim(corev1.ReadWriteOnce)
		makePod("done", true, false, true)
		pod := &corev1.Pod{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "done", Namespace: namespace}, pod)).To(Succeed())
		pod.Status.Phase = corev1.PodSucceeded
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
		reconcileOnce()

		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonNoAgentPod))
	})

	It("takes a claim of ReadWriteOncePod, which the pod of the application is the one to use", func() {
		makeClaim(corev1.ReadWriteOncePod)
		reconcileOnce()

		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		volume := meta.FindStatusCondition(got.Status.Conditions, treebindv1alpha1.ConditionVolumeReady)
		Expect(volume).NotTo(BeNil())
		Expect(volume.Reason).NotTo(Equal(treebindv1alpha1.ReasonReadWriteOncePodClaim))
		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonNoAgentPod))

		By("keeping the refusal for the sync pod, which would take the claim from the application")
		setMode(treebindv1alpha1.PlacementModeStandalone)
		reconcileOnce()
		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonVolumeNotReady))
	})

	It("stops the sync pod that an earlier mode made, and makes it again when the mode goes back", func() {
		makeClaim(corev1.ReadWriteOnce)
		setMode(treebindv1alpha1.PlacementModeStandalone)
		reconcileOnce()
		statefulSet := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, syncKey, statefulSet)).To(Succeed())
		Expect(*statefulSet.Spec.Replicas).To(Equal(int32(1)))

		setMode(treebindv1alpha1.PlacementModeSidecar)
		reconcileOnce()
		Expect(k8sClient.Get(ctx, syncKey, statefulSet)).To(Succeed())
		Expect(*statefulSet.Spec.Replicas).To(BeZero(), "a sync pod that stays holds the claim and the lock")

		setMode(treebindv1alpha1.PlacementModeStandalone)
		reconcileOnce()
		Expect(k8sClient.Get(ctx, syncKey, statefulSet)).To(Succeed())
		Expect(*statefulSet.Spec.Replicas).To(Equal(int32(1)))
	})

	It("leaves alone a StatefulSet of the name that the Treebind does not control", func() {
		makeClaim(corev1.ReadWriteOnce)
		replicas := int32(2)
		foreign := &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: syncKey.Name, Namespace: namespace},
			Spec: appsv1.StatefulSetSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{appLabelKey: "other-owner"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{appLabelKey: "other-owner"}},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "example.com/c:v1"}}},
				},
			},
		}
		Expect(k8sClient.Create(ctx, foreign)).To(Succeed())
		reconcileOnce()

		got := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, syncKey, got)).To(Succeed())
		Expect(*got.Spec.Replicas).To(Equal(int32(2)))
	})
})
