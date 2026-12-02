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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// A person who may create a Treebind, and may not change StatefulSets or Services, must not be able to make the
// operator change one that someone else made, by naming the Treebind after it (docs/rbac.md). The StatefulSet and the
// Service of a Treebind are named <name>-sync, so a Treebind can be named so that they collide with objects that are
// already there.
var _ = Describe("Objects of the name of the sync objects that the Treebind did not make", func() {
	const (
		name          = "foreign"
		namespace     = "default"
		foreignImage  = "example.com/other:1"
		foreignLabel  = "other-app"
		foreignPort   = 8080
		foreignTarget = "web"
	)
	ctx := context.Background()
	syncKey := types.NamespacedName{Name: name + "-sync", Namespace: namespace}
	foreignLabels := map[string]string{appLabelKey: foreignLabel}

	var reconciler *TreebindReconciler

	BeforeEach(func() {
		reconciler = &TreebindReconciler{
			Client:        k8sClient,
			Scheme:        k8sClient.Scheme(),
			AgentImage:    testImage,
			StatusIssuer:  testIssuer,
			StatusSubject: testSubject,
			StatusKeys:    newTestPublisher(),
		}
	})

	AfterEach(func() {
		meta := metav1.ObjectMeta{Name: syncKey.Name, Namespace: namespace}
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &treebindv1alpha1.Treebind{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		}))).To(Succeed())
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &appsv1.StatefulSet{ObjectMeta: meta}))).To(Succeed())
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &corev1.Service{ObjectMeta: meta}))).To(Succeed())
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: syncKey.Name + "-keys", Namespace: namespace},
		}))).To(Succeed())
	})

	// createTreebind makes the Treebind, with the labels of the foreign workload on its sync pod, which spec.agent.labels
	// allows, so that the template of the sync pod matches the selector of the foreign StatefulSet. It returns the error
	// of the reconcile that follows.
	createTreebind := func() error {
		GinkgoHelper()
		treebind := newTreebind(name)
		treebind.Spec.Agent = &treebindv1alpha1.AgentSpec{Labels: foreignLabels}
		Expect(k8sClient.Create(ctx, treebind)).To(Succeed())
		_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: namespace}})
		return err
	}

	It("leaves a StatefulSet that it did not make as it was, and does not make the Treebind its owner", func() {
		Expect(k8sClient.Create(ctx, &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: syncKey.Name, Namespace: namespace, Labels: foreignLabels},
			Spec: appsv1.StatefulSetSpec{
				Replicas: ptr.To[int32](3),
				Selector: &metav1.LabelSelector{MatchLabels: foreignLabels},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: foreignLabels},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "foreign", Image: foreignImage}}},
				},
			},
		})).To(Succeed())

		Expect(createTreebind()).To(MatchError(And(
			ContainSubstring("ensure StatefulSet default/"+syncKey.Name),
			ContainSubstring("is not the Treebind's"),
		)))

		got := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, syncKey, got)).To(Succeed())
		Expect(got.OwnerReferences).To(BeEmpty(), "the Treebind was made the owner, so deleting it deletes the StatefulSet")
		Expect(got.Spec.Replicas).To(Equal(ptr.To[int32](3)))
		Expect(got.Spec.Template.Spec.Containers).To(HaveLen(1))
		Expect(got.Spec.Template.Spec.Containers[0].Image).To(Equal(foreignImage))
	})

	It("leaves a Service that it did not make as it was, and does not make the Treebind its owner", func() {
		Expect(k8sClient.Create(ctx, &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: syncKey.Name, Namespace: namespace, Labels: foreignLabels},
			Spec: corev1.ServiceSpec{
				Selector: foreignLabels,
				Ports:    []corev1.ServicePort{{Name: foreignTarget, Port: foreignPort}},
			},
		})).To(Succeed())

		Expect(createTreebind()).To(MatchError(And(
			ContainSubstring("ensure Service default/"+syncKey.Name),
			ContainSubstring("is not the Treebind's"),
		)))

		got := &corev1.Service{}
		Expect(k8sClient.Get(ctx, syncKey, got)).To(Succeed())
		Expect(got.OwnerReferences).To(BeEmpty(), "the Treebind was made the owner, so deleting it deletes the Service")
		Expect(got.Spec.Selector).To(Equal(foreignLabels))
	})
})
