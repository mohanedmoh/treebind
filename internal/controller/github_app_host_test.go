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

	"github.com/prometheus/client_golang/prometheus"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// enterpriseHost is a host of a GitHub Enterprise Server, and the others are the address of a repository of GitHub and of a proxy.
const (
	enterpriseHost   = "ghe.example.org"
	githubRepository = "https://github.com/example/dashboards.git"
	proxyAddress     = "http://proxy.example:3128"
)

// bothOfTheNetwork is the proxy and the certificate authorities that a Treebind names.
func bothOfTheNetwork() *treebindv1alpha1.NetworkSpec {
	return &treebindv1alpha1.NetworkSpec{HTTPSProxy: proxyAddress, CABundleConfigMapRef: corporateCA()}
}

func corporateCA() *treebindv1alpha1.KeySelector {
	return &treebindv1alpha1.KeySelector{Name: "corporate-ca", Key: "ca.crt"}
}

// The JWT of a GitHub App is not narrowed to a repository, so the operator makes no sync pod for an App on a host that the
// installation does not allow (docs/adr/0081).
var _ = Describe("A Treebind that authenticates as a GitHub App", func() {
	const (
		namespace  = "default"
		enterprise = "https://" + enterpriseHost + "/acme/dashboards.git"
	)
	ctx := context.Background()
	var name string
	var counter int

	key := func() types.NamespacedName { return types.NamespacedName{Name: name, Namespace: namespace} }
	syncKey := func() types.NamespacedName { return types.NamespacedName{Name: name + "-sync", Namespace: namespace} }

	reconcilerFor := func(hosts ...string) *TreebindReconciler {
		GinkgoHelper()
		metrics, err := NewMetrics(prometheus.NewRegistry())
		Expect(err).NotTo(HaveOccurred())
		return &TreebindReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), AgentImage: testImage, StatusIssuer: testIssuer,
			StatusSubject: testSubject, StatusKeys: newTestPublisher(), Metrics: metrics, GitHubAppHosts: hosts,
		}
	}
	reconcileOnce := func(r *TreebindReconciler) {
		GinkgoHelper()
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key()})
		Expect(err).NotTo(HaveOccurred())
	}
	get := func() *treebindv1alpha1.Treebind {
		GinkgoHelper()
		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key(), got)).To(Succeed())
		return got
	}
	ready := func() *metav1.Condition {
		GinkgoHelper()
		found := meta.FindStatusCondition(get().Status.Conditions, treebindv1alpha1.ConditionReady)
		Expect(found).NotTo(BeNil())
		return found
	}
	setURL := func(address string) {
		GinkgoHelper()
		resource := get()
		resource.Spec.Repository.URL = address
		Expect(k8sClient.Update(ctx, resource)).To(Succeed())
	}
	statefulSet := func() (*appsv1.StatefulSet, bool) {
		GinkgoHelper()
		got := &appsv1.StatefulSet{}
		err := k8sClient.Get(ctx, syncKey(), got)
		Expect(client.IgnoreNotFound(err)).To(Succeed())
		return got, err == nil
	}
	make := func(address string, auth *treebindv1alpha1.AuthSpec) {
		GinkgoHelper()
		counter++
		name = fmt.Sprintf("app-host-%d", counter)
		treebind := newTreebind(name)
		treebind.Spec.Repository.URL = address
		treebind.Spec.Repository.Auth = auth
		Expect(k8sClient.Create(ctx, treebind)).To(Succeed())
	}

	AfterEach(func() {
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &treebindv1alpha1.Treebind{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		}))).To(Succeed())
		// envtest has no garbage collector to remove what the Treebind owns.
		sync := metav1.ObjectMeta{Name: name + "-sync", Namespace: namespace}
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &appsv1.StatefulSet{ObjectMeta: sync}))).To(Succeed())
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &corev1.Service{ObjectMeta: sync}))).To(Succeed())
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-sync-keys", Namespace: namespace},
		}))).To(Succeed())
	})

	app := func() *treebindv1alpha1.AuthSpec { return &treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp()} }

	It("gets a sync pod on github.com with nothing set", func() {
		make(githubRepository, app())

		reconcileOnce(reconcilerFor())

		_, found := statefulSet()
		Expect(found).To(BeTrue())
		Expect(ready().Reason).NotTo(Equal(treebindv1alpha1.ReasonGitHubAppHostNotAllowed))
	})

	It("gets no sync pod on a host that is not allowed, and Ready says what to set", func() {
		make(enterprise, app())

		reconcileOnce(reconcilerFor())

		_, found := statefulSet()
		Expect(found).To(BeFalse(), "a pod for it would send the JWT of the App to a host that the installation does not name")
		got := ready()
		Expect(got.Status).To(Equal(metav1.ConditionFalse))
		Expect(got.Reason).To(Equal(treebindv1alpha1.ReasonGitHubAppHostNotAllowed))
		Expect(got.Message).To(And(ContainSubstring("agent.githubAppHosts"), ContainSubstring("AGENT_GITHUB_APP_HOSTS"),
			ContainSubstring("github.com"), ContainSubstring("ghe.com"), ContainSubstring("No sync pod")))
		Expect(got.Message).NotTo(ContainSubstring(enterpriseHost), "the message holds no address")
		Expect(got.ObservedGeneration).To(Equal(get().Generation))
	})

	It("gets one on a host that the installation names, and on any host when it says so", func() {
		for _, hosts := range [][]string{{enterpriseHost}, {"other.example.org", enterpriseHost}, {"*"}} {
			make(enterprise, app())

			reconcileOnce(reconcilerFor(hosts...))

			_, found := statefulSet()
			Expect(found).To(BeTrue(), fmt.Sprint(hosts))
			Expect(ready().Reason).NotTo(Equal(treebindv1alpha1.ReasonGitHubAppHostNotAllowed), fmt.Sprint(hosts))
			Expect(k8sClient.Delete(ctx, get())).To(Succeed())
		}
	})

	// A proxy that a Treebind names, with the authorities that it names, can present a certificate for the API of GitHub and read the
	// JWT, so the two together are for an installation that trusts whoever may create a Treebind (docs/adr/0081). Either alone cannot:
	// a proxy only carries what TLS to the real host protects, and authorities only judge the certificate of the host that is called.
	DescribeTable("makes no sync pod when the proxy and the authorities of the Treebind are both its own, unless every host is allowed",
		func(address string, network *treebindv1alpha1.NetworkSpec, hosts []string, wantPod bool) {
			make(address, app())
			resource := get()
			resource.Spec.Agent = &treebindv1alpha1.AgentSpec{Network: network}
			Expect(k8sClient.Update(ctx, resource)).To(Succeed())

			reconcileOnce(reconcilerFor(hosts...))

			_, found := statefulSet()
			Expect(found).To(Equal(wantPod))
			if wantPod {
				Expect(ready().Reason).NotTo(Equal(treebindv1alpha1.ReasonGitHubAppNetworkNotAllowed))
				return
			}
			got := ready()
			Expect(got.Status).To(Equal(metav1.ConditionFalse))
			Expect(got.Reason).To(Equal(treebindv1alpha1.ReasonGitHubAppNetworkNotAllowed))
			Expect(got.Message).To(And(ContainSubstring("httpsProxy"), ContainSubstring("caBundleConfigMapRef"),
				ContainSubstring("agent.githubAppHosts"), ContainSubstring("*"), ContainSubstring("No sync pod")))
			Expect(got.Message).NotTo(ContainSubstring("proxy.example"), "the message holds no address")
		},
		Entry("both, on github.com", githubRepository, bothOfTheNetwork(), nil, false),
		Entry("both, on a host that the installation names", enterprise, bothOfTheNetwork(), []string{enterpriseHost}, false),
		Entry("both, where every host is allowed", enterprise, bothOfTheNetwork(), []string{"*"}, true),
		Entry("the proxy alone", githubRepository, &treebindv1alpha1.NetworkSpec{HTTPSProxy: proxyAddress}, nil, true),
		Entry("the authorities alone", githubRepository, &treebindv1alpha1.NetworkSpec{CABundleConfigMapRef: corporateCA()}, nil, true),
		Entry("neither", githubRepository, &treebindv1alpha1.NetworkSpec{}, nil, true),
	)

	It("is not asked about a Treebind that uses no App, whatever its host", func() {
		make(enterprise, &treebindv1alpha1.AuthSpec{TokenSecretRef: tokenRef()})

		reconcileOnce(reconcilerFor())

		_, found := statefulSet()
		Expect(found).To(BeTrue())
	})

	It("writes nothing when it is looked at again", func() {
		make(enterprise, app())
		reconciler := reconcilerFor()
		reconcileOnce(reconciler)
		first := get()

		reconcileOnce(reconciler)

		Expect(get().ResourceVersion).To(Equal(first.ResourceVersion))
	})

	It("leaves the sync pod that a Treebind had as it was when its address moves to a host that is not allowed", func() {
		make(githubRepository, app())
		reconciler := reconcilerFor()
		reconcileOnce(reconciler)
		before, found := statefulSet()
		Expect(found).To(BeTrue())

		setURL(enterprise)
		reconcileOnce(reconciler)

		after, _ := statefulSet()
		Expect(after.ResourceVersion).To(Equal(before.ResourceVersion), "the pod is not changed to send the JWT to the new host")
		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonGitHubAppHostNotAllowed))
	})

	It("gets its sync pod once the installation allows the host", func() {
		make(enterprise, app())
		reconcileOnce(reconcilerFor())
		Expect(ready().Reason).To(Equal(treebindv1alpha1.ReasonGitHubAppHostNotAllowed))

		reconcileOnce(reconcilerFor(enterpriseHost))

		_, found := statefulSet()
		Expect(found).To(BeTrue())
		Expect(ready().Reason).NotTo(Equal(treebindv1alpha1.ReasonGitHubAppHostNotAllowed))
	})
})
