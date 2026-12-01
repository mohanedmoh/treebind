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
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// docs/network-policies.md has manifests that a person applies in a namespace with a default-deny policy. A selector that no pod
// carries, or a port that nothing listens on, lets nothing through and says nothing, so what is held here is what a wrong one would
// get wrong with no error: the manifests are NetworkPolicies that the API server would take, and the labels and the port in them are
// the ones that the operator and the chart really set. That the policies let the traffic through is tried on a cluster that enforces
// them, which is not done here.

const (
	networkPoliciesPage = "network-policies.md"
	operatorPodLabel    = "control-plane"
	operatorPodValue    = "controller-manager"
	componentLabel      = "app.kubernetes.io/component"
	instanceLabel       = "app.kubernetes.io/instance"
)

// policiesOnPage are the manifests of NetworkPolicy of the page, each in a fenced yaml block that starts at the left margin and
// begins with the API version. The blocks that are indented, or are a rule of a policy or another kind, are not read.
func policiesOnPage(t *testing.T) map[string]networkingv1.NetworkPolicy {
	t.Helper()
	blocks := regexp.MustCompile("(?ms)^```yaml\n(apiVersion: networking\\.k8s\\.io/v1\n.*?)^```$").FindAllStringSubmatch(pageOf(t, networkPoliciesPage), -1)
	policies := map[string]networkingv1.NetworkPolicy{}
	for _, block := range blocks {
		var policy networkingv1.NetworkPolicy
		if err := yaml.UnmarshalStrict([]byte(block[1]), &policy); err != nil {
			t.Fatalf("a manifest of docs/%s is not a NetworkPolicy: %v\n%s", networkPoliciesPage, err, block[1])
		}
		if policy.Kind != "NetworkPolicy" || policy.Name == "" || policy.Namespace == "" {
			t.Errorf("a manifest of docs/%s has kind %q, name %q and namespace %q", networkPoliciesPage, policy.Kind, policy.Name, policy.Namespace)
		}
		if _, dup := policies[policy.Name]; dup {
			t.Errorf("docs/%s has two policies called %s", networkPoliciesPage, policy.Name)
		}
		policies[policy.Name] = policy
	}
	return policies
}

// selects checks that every label of the selector is one that the operator puts on the sync pod of a Treebind, and returns whether the
// selector tells a sync pod from the operator's pod, by the component.
func selectsSyncPods(t *testing.T, name string, selector metav1.LabelSelector) bool {
	t.Helper()
	set := podLabels(&treebindv1alpha1.Treebind{ObjectMeta: metav1.ObjectMeta{Name: "any"}})
	if len(selector.MatchExpressions) != 0 {
		t.Errorf("%s: matchExpressions are not read by this test", name)
	}
	for key, value := range selector.MatchLabels {
		if set[key] != value && key != instanceLabel {
			t.Errorf("%s: the selector wants %s=%s, which the operator does not put on a sync pod", name, key, value)
		}
	}
	return selector.MatchLabels[componentLabel] == set[componentLabel]
}

func TestNetworkPolicyExamplesMatchWhatTheOperatorSets(t *testing.T) {
	policies := policiesOnPage(t)
	for _, name := range []string{"sync-agent-egress", "sync-agent-allow-operator", "operator-egress"} {
		if _, found := policies[name]; !found {
			t.Fatalf("docs/%s has no policy called %s", networkPoliciesPage, name)
		}
	}
	operatorPodsAreLabelled(t)
	syncAgentEgressIsDNSAndTheGitHost(t, policies["sync-agent-egress"])
	syncAgentIngressIsTheStatusPortFromTheOperator(t, policies["sync-agent-allow-operator"])
	operatorEgressReachesTheSyncPods(t, policies["operator-egress"])
}

// operatorPodsAreLabelled checks that the operator's pods carry the label that the policies select them by, in the chart and in the
// kustomize deployment.
func operatorPodsAreLabelled(t *testing.T) {
	t.Helper()
	for _, file := range []string{
		filepath.Join("..", "..", "charts", dirTreebind, "templates", "manager", "manager.yaml"),
		filepath.Join("..", "..", "config", "manager", "manager.yaml"),
	} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		// The policies select pods, so the label has to be on the pod template: the part of the file from its template to its
		// containers, and not the labels of the Deployment or its selector.
		text := string(data)
		_, afterTemplate, found := strings.Cut(text, "\n  template:")
		podTemplate, _, _ := strings.Cut(afterTemplate, "containers:")
		if !found || !strings.Contains(podTemplate, operatorPodLabel+": "+operatorPodValue) {
			t.Errorf("%s does not label the pods of the operator's template %s: %s", file, operatorPodLabel, operatorPodValue)
		}
	}
}

// selectsClusterDNS says whether a rule goes to the pods that answer DNS, by the label that CoreDNS keeps, in kube-system.
func selectsClusterDNS(to []networkingv1.NetworkPolicyPeer) bool {
	return len(to) == 1 && to[0].PodSelector != nil && to[0].NamespaceSelector != nil &&
		to[0].PodSelector.MatchLabels["k8s-app"] == "kube-dns" &&
		to[0].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] == "kube-system"
}

// syncAgentEgressIsDNSAndTheGitHost checks the policy for the sync pod's egress: DNS first, then the Git host.
func syncAgentEgressIsDNSAndTheGitHost(t *testing.T, egress networkingv1.NetworkPolicy) {
	t.Helper()
	if !selectsSyncPods(t, egress.Name, egress.Spec.PodSelector) {
		t.Errorf("%s does not select the sync pods by their component", egress.Name)
	}
	if len(egress.Spec.PolicyTypes) != 1 || egress.Spec.PolicyTypes[0] != networkingv1.PolicyTypeEgress {
		t.Errorf("%s: policyTypes is %v, want Egress", egress.Name, egress.Spec.PolicyTypes)
	}
	if len(egress.Spec.Egress) != 2 {
		t.Fatalf("%s has %d rules, want one for DNS and one for the Git host", egress.Name, len(egress.Spec.Egress))
	}
	wantPorts := func(rule networkingv1.NetworkPolicyEgressRule, want ...string) {
		t.Helper()
		var got []string
		for _, port := range rule.Ports {
			if port.Port == nil || port.Protocol == nil {
				t.Errorf("a port of %s has no number or no protocol", egress.Name)
				continue
			}
			got = append(got, string(*port.Protocol)+"/"+port.Port.String())
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s: ports %v, want %v", egress.Name, got, want)
		}
	}
	if !selectsClusterDNS(egress.Spec.Egress[0].To) {
		t.Errorf("%s: the first rule is %+v, want the pods with k8s-app=kube-dns in kube-system", egress.Name, egress.Spec.Egress[0].To)
	}
	wantPorts(egress.Spec.Egress[0], "UDP/53", "TCP/53")
	wantPorts(egress.Spec.Egress[1], "TCP/22", "TCP/443")
}

// syncAgentIngressIsTheStatusPortFromTheOperator checks the operator's call: ingress to the status port of the sync pods, from the
// operator's pods in the operator's namespace.
func syncAgentIngressIsTheStatusPortFromTheOperator(t *testing.T, ingress networkingv1.NetworkPolicy) {
	t.Helper()
	if !selectsSyncPods(t, ingress.Name, ingress.Spec.PodSelector) {
		t.Errorf("%s does not select the sync pods by their component", ingress.Name)
	}
	if len(ingress.Spec.PolicyTypes) != 1 || ingress.Spec.PolicyTypes[0] != networkingv1.PolicyTypeIngress {
		t.Errorf("%s: policyTypes is %v, want Ingress", ingress.Name, ingress.Spec.PolicyTypes)
	}
	if len(ingress.Spec.Ingress) != 1 || len(ingress.Spec.Ingress[0].From) != 1 || len(ingress.Spec.Ingress[0].Ports) != 1 {
		t.Fatalf("%s: want one rule with one source and one port: %+v", ingress.Name, ingress.Spec.Ingress)
	}
	rule := ingress.Spec.Ingress[0]
	if port := rule.Ports[0]; port.Port == nil || port.Port.IntValue() != statusPort || port.Protocol == nil || *port.Protocol != "TCP" {
		t.Errorf("%s allows %+v, want TCP/%d, the port of the status endpoint", ingress.Name, rule.Ports[0], statusPort)
	}
	from := rule.From[0]
	if from.PodSelector == nil || from.PodSelector.MatchLabels[operatorPodLabel] != operatorPodValue ||
		from.NamespaceSelector == nil || from.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "treebind-system" {
		t.Errorf("%s: the source is %+v, want the operator's pods in treebind-system", ingress.Name, from)
	}
}

// operatorEgressReachesTheSyncPods checks what the operator needs when its own namespace denies egress: the sync pods on the status
// port.
func operatorEgressReachesTheSyncPods(t *testing.T, operator networkingv1.NetworkPolicy) {
	t.Helper()
	if operator.Spec.PodSelector.MatchLabels[operatorPodLabel] != operatorPodValue {
		t.Errorf("%s does not select the operator's pods", operator.Name)
	}
	found := false
	for _, rule := range operator.Spec.Egress {
		for _, to := range rule.To {
			if to.PodSelector == nil || to.PodSelector.MatchLabels[componentLabel] == "" {
				continue
			}
			found = true
			if !selectsSyncPods(t, operator.Name, *to.PodSelector) || len(rule.Ports) != 1 || rule.Ports[0].Port == nil ||
				rule.Ports[0].Port.IntValue() != statusPort {
				t.Errorf("%s: the rule for the sync pods is %+v, want the status port %d", operator.Name, rule, statusPort)
			}
		}
	}
	if !found {
		t.Errorf("%s has no rule for the sync pods", operator.Name)
	}
	dns := false
	for _, rule := range operator.Spec.Egress {
		dns = dns || selectsClusterDNS(rule.To)
	}
	if !dns {
		t.Errorf("%s has no rule for cluster DNS", operator.Name)
	}
}
