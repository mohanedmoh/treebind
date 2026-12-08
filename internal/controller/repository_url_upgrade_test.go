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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/yaml"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// treebindCRD reads the CRD of this build.
func treebindCRD() *unstructured.Unstructured {
	GinkgoHelper()
	data, err := os.ReadFile(filepath.Join("..", "..", "config", "crd", "bases", "treebind.example.org_treebinds.yaml"))
	Expect(err).NotTo(HaveOccurred())
	crd := &unstructured.Unstructured{}
	Expect(yaml.Unmarshal(data, &crd.Object)).To(Succeed())
	return crd
}

// withoutURLRules returns the CRD as it was before the rules of repository.url whose messages start with the texts: the rule
// on the form of the address (docs/adr/0067) and the one that refuses http:// (docs/adr/0069).
func withoutURLRules(crd *unstructured.Unstructured, messages ...string) *unstructured.Unstructured {
	GinkgoHelper()
	earlier := crd.DeepCopy()
	versions, _, err := unstructured.NestedSlice(earlier.Object, "spec", "versions")
	Expect(err).NotTo(HaveOccurred())
	Expect(versions).To(HaveLen(1))
	version, ok := versions[0].(map[string]any)
	Expect(ok).To(BeTrue())
	// The path of the rules of spec.repository.url in the schema of the version.
	fields := []string{"spec", "repository", "url"}
	path := make([]string, 0, 3+2*len(fields))
	path = append(path, "schema", "openAPIV3Schema")
	for _, field := range fields {
		path = append(path, "properties", field)
	}
	path = append(path, "x-kubernetes-validations")
	rules, _, err := unstructured.NestedSlice(version, path...)
	Expect(err).NotTo(HaveOccurred())
	before := len(rules)
	rules = slices.DeleteFunc(rules, func(rule any) bool {
		fields, ok := rule.(map[string]any)
		if !ok {
			return false
		}
		message, _ := fields["message"].(string)
		return slices.ContainsFunc(messages, func(start string) bool { return strings.HasPrefix(message, start) })
	})
	Expect(rules).To(HaveLen(before-len(messages)), "the CRD has each rule once")
	Expect(unstructured.SetNestedSlice(version, rules, path...)).To(Succeed())
	Expect(unstructured.SetNestedSlice(earlier.Object, versions, "spec", "versions")).To(Succeed())
	return earlier
}

// The rule on the form of repository.url refuses addresses that an earlier CRD took, so Treebinds with them can be stored.
// The API server does not apply a rule to a value that an update leaves as it was (CRD validation ratcheting, stable since
// Kubernetes 1.33), which docs/adr/0067 rests on. This takes a test environment of its own, because it changes the CRD.
var _ = Describe("A Treebind stored before the API refused the form of its address", func() {
	It("can still be written to while the address stays", func(ctx SpecContext) {
		environment := &envtest.Environment{BinaryAssetsDirectory: getFirstFoundEnvTestBinaryDir()}
		config, err := environment.Start()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(environment.Stop()).To(Succeed()) })
		cluster, err := client.New(config, client.Options{Scheme: scheme.Scheme})
		Expect(err).NotTo(HaveOccurred())

		current := treebindCRD()
		installed := withoutURLRules(current, repositoryURLForm, plainHTTPRefused)
		Expect(cluster.Create(ctx, installed)).To(Succeed())

		// http:// and HTTP:// are refused in Ready and get no sync pod, and https:/// gets one, with no host to give a token to.
		addresses := []string{
			"HTTPS://sometoken@git.example.com/repo.git", upperSSHRepositoryURL, "ssh:///x.git", "ssh:/h/x.git",
			"HTTP://git.internal/x.git", "https:///git.example.com/x.git", httpRepositoryURL,
		}
		stored := make([]*treebindv1alpha1.Treebind, 0, len(addresses))
		for i, address := range addresses {
			treebind := newTreebind(fmt.Sprintf("stored-%d", i))
			treebind.Spec.Repository.URL = address
			treebind.Spec.Repository.Auth = newSSHAuth()
			// The new CRD takes a moment to be served.
			Eventually(func() error { return cluster.Create(ctx, treebind.DeepCopy()) }).
				WithTimeout(30 * time.Second).Should(Succeed())
			stored = append(stored, treebind)
		}

		// The upgrade.
		Expect(cluster.Get(ctx, client.ObjectKeyFromObject(installed), installed)).To(Succeed())
		current.SetResourceVersion(installed.GetResourceVersion())
		Expect(cluster.Update(ctx, current)).To(Succeed())
		Eventually(func() error {
			treebind := newTreebind("after-the-upgrade")
			treebind.Spec.Repository.URL = "HTTPS://git.example.com/repo.git"
			return cluster.Create(ctx, treebind, client.DryRunAll)
		}).WithTimeout(30 * time.Second).Should(MatchError(ContainSubstring(repositoryURLForm)))

		metrics, err := NewMetrics(prometheus.NewRegistry())
		Expect(err).NotTo(HaveOccurred())
		reconciler := &TreebindReconciler{
			Client:        cluster,
			Scheme:        scheme.Scheme,
			AgentImage:    testImage,
			StatusIssuer:  testIssuer,
			StatusSubject: testSubject,
			StatusKeys:    newTestPublisher(),
			Metrics:       metrics,
		}
		for _, treebind := range stored {
			key := client.ObjectKeyFromObject(treebind)
			address := treebind.Spec.Repository.URL
			got := &treebindv1alpha1.Treebind{}

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})
			Expect(err).NotTo(HaveOccurred(), address)
			Expect(cluster.Get(ctx, key, got)).To(Succeed())
			Expect(meta.FindStatusCondition(got.Status.Conditions, treebindv1alpha1.ConditionReady)).NotTo(BeNil(),
				"the operator writes the status of %s", address)
			if usesPlainHTTP(address) {
				ready := meta.FindStatusCondition(got.Status.Conditions, treebindv1alpha1.ConditionReady)
				Expect(ready.Reason).To(Equal(treebindv1alpha1.ReasonUnsupportedRepositoryScheme), address)
				syncKey := client.ObjectKey{Namespace: key.Namespace, Name: key.Name + "-sync"}
				Expect(apierrors.IsNotFound(cluster.Get(ctx, syncKey, &appsv1.StatefulSet{}))).To(BeTrue(),
					"a sync pod was made for %s", address)
			}

			got.Spec.Repository.Branch = branchRelease
			got.Spec.Sync.ConflictPolicy = treebindv1alpha1.ConflictPolicyFollowRemote
			Expect(cluster.Update(ctx, got)).To(Succeed(), "a change of other fields of %s", address)

			got.Spec.Repository.URL = "HTTPS://git.example.com/another.git"
			err = cluster.Update(ctx, got)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "another address of the wrong form for %s: %v", address, err)
			Expect(err).To(MatchError(ContainSubstring(repositoryURLForm)))

			got.Spec.Repository.URL = sshRepositoryURL
			Expect(cluster.Update(ctx, got)).To(Succeed(), "a good address for %s", address)

			got.Spec.Repository.URL = address
			Expect(cluster.Update(ctx, got)).To(MatchError(Or(
				ContainSubstring(repositoryURLForm), ContainSubstring(plainHTTPRefused))),
				"the old address is a new one once it was changed")
		}
	}, SpecTimeout(2*time.Minute))
})
