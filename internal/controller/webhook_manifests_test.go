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
	"slices"
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

// The webhook that puts the agent into the pods of an application comes with manifests that have to agree with the code and
// with each other: the label and the path that the configuration names are the ones of the webhook, the role names the one
// configuration that the operator is allowed to write, and the operator is told the names of the Service and of that
// configuration that its manifests made. The kustomize component is read as it is, and the chart is run through Helm.

const (
	webhookComponent     = "sidecar-webhook"
	webhookServiceName   = "treebind-webhook-service"
	webhookConfigName    = "treebind-sidecar"
	webhookRoleName      = "treebind-webhook-role"
	webhookEnvService    = "WEBHOOK_SERVICE"
	webhookEnvConfig     = "WEBHOOK_CONFIGURATION"
	webhookEnvEnabled    = "WEBHOOK_CERTIFICATES"
	webhookPortName      = "webhook"
	webhooksOfTheCluster = "admissionregistration.k8s.io"

	roleFile            = "role.yaml"
	kindService         = "Service"
	kindNetworkPolicy   = "NetworkPolicy"
	kindClusterRoleBind = "ClusterRoleBinding"
	valuesKeyEnabled    = "enabled"
	valuesKeyNetPolicy  = "networkPolicy"
	valuesKeyWebhook    = "webhook"
	valuesKeyRBAC       = "rbac"
)

func webhookComponentFile(t *testing.T, name string) []byte {
	t.Helper()
	path := filepath.Join("..", "..", dirConfig, "components", webhookComponent, name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// theWebhookObjects are what the chart makes for the webhook, and what the component makes.
type theWebhookObjects struct {
	configuration admissionregistrationv1.MutatingWebhookConfiguration
	service       corev1.Service
	role          rbacv1.ClusterRole
	binding       rbacv1.ClusterRoleBinding
	policy        networkingv1.NetworkPolicy
	deployment    appsv1.Deployment
}

func webhookObjectsOfTheComponent(t *testing.T) theWebhookObjects {
	t.Helper()
	var objects theWebhookObjects
	for file, target := range map[string]any{
		"webhook_configuration.yaml": &objects.configuration, "service.yaml": &objects.service,
		roleFile: &objects.role, "role_binding.yaml": &objects.binding,
	} {
		if err := yaml.Unmarshal(webhookComponentFile(t, file), target); err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
	}
	return objects
}

// webhookObjectsOfTheChart runs helm template with the values, and reads what it makes for the webhook.
func webhookObjectsOfTheChart(t *testing.T, values map[string]any) (objects theWebhookObjects, all []string) {
	t.Helper()
	output, said, err := helmTemplate(t, values)
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, said)
	}
	return webhookObjectsIn(t, output)
}

// webhookObjectsIn reads what the manifests that a tool wrote make for the webhook: the configuration, the Service, the
// role and its binding, the network policy that lets the API server in, and the Deployment of the operator. They are found
// by what their names end in, which a prefix or a release name does not change, and all is every kind and name that was there.
func webhookObjectsIn(t *testing.T, output string) (objects theWebhookObjects, all []string) {
	t.Helper()
	for _, document := range helmDocuments(output) {
		var object struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		}
		if err := yaml.Unmarshal([]byte(document), &object); err != nil {
			t.Fatalf("a document of the manifests does not parse: %v", err)
		}
		all = append(all, object.Kind+"/"+object.Metadata.Name)
		var target any
		switch {
		case object.Kind == "MutatingWebhookConfiguration":
			target = &objects.configuration
		case object.Kind == kindService && strings.HasSuffix(object.Metadata.Name, "webhook-service"):
			target = &objects.service
		case object.Kind == "ClusterRole" && strings.HasSuffix(object.Metadata.Name, "webhook-role"):
			target = &objects.role
		case object.Kind == kindClusterRoleBind && strings.Contains(object.Metadata.Name, "webhook"):
			target = &objects.binding
		case object.Kind == kindNetworkPolicy && strings.HasSuffix(object.Metadata.Name, "allow-webhook-traffic"):
			target = &objects.policy
		case object.Kind == kindDeployment:
			target = &objects.deployment
		default:
			continue
		}
		if err := yaml.Unmarshal([]byte(document), target); err != nil {
			t.Fatalf("parse the %s %s: %v", object.Kind, object.Metadata.Name, err)
		}
	}
	return objects, all
}

// The webhook of the operator is called for pods, by the label that follows the group of the API and on the path that the
// operator serves it on, and it never keeps a pod from starting.
func checkTheConfigurationCallsTheWebhookOfTheOperator(t *testing.T, got admissionregistrationv1.MutatingWebhookConfiguration) {
	t.Helper()
	if len(got.Webhooks) != 1 {
		t.Fatalf("the configuration has %d webhooks, want 1", len(got.Webhooks))
	}
	webhook := got.Webhooks[0]
	if webhook.ClientConfig.Service == nil || webhook.ClientConfig.URL != nil {
		t.Fatalf("the webhook is not called through the Service: %+v", webhook.ClientConfig)
	}
	// The manifests set no path, the way they set no caBundle: the operator writes a path that holds a key, which an apply
	// that left it out does not reset.
	if path := webhook.ClientConfig.Service.Path; path != nil {
		t.Errorf("the manifest sets the path %q, want none: the operator writes one that holds a key", *path)
	}
	if len(webhook.ClientConfig.CABundle) != 0 {
		t.Errorf("the manifest sets a caBundle, which every replica of the operator writes and an apply would reset")
	}
	if webhook.FailurePolicy == nil || *webhook.FailurePolicy != admissionregistrationv1.Ignore {
		t.Errorf("failurePolicy = %v, want Ignore: an application never waits for its sidecar", webhook.FailurePolicy)
	}
	if webhook.TimeoutSeconds == nil || *webhook.TimeoutSeconds > 10 {
		t.Errorf("timeoutSeconds = %v, want at most 10: a pod waits that long when the operator is down but reachable", webhook.TimeoutSeconds)
	}
	if webhook.SideEffects == nil || *webhook.SideEffects != admissionregistrationv1.SideEffectClassNone {
		t.Errorf("sideEffects = %v, want None", webhook.SideEffects)
	}
	if webhook.ObjectSelector == nil || len(webhook.ObjectSelector.MatchExpressions) != 1 ||
		webhook.ObjectSelector.MatchExpressions[0].Key != sidecarLabel() ||
		webhook.ObjectSelector.MatchExpressions[0].Operator != "Exists" {
		t.Errorf("objectSelector = %+v, want the pods that carry the label %s", webhook.ObjectSelector, sidecarLabel())
	}
	if len(webhook.Rules) != 1 || !slices.Equal(webhook.Rules[0].Resources, []string{"pods"}) ||
		!slices.Equal(webhook.Rules[0].APIGroups, []string{""}) ||
		!slices.Equal(webhook.Rules[0].Operations, []admissionregistrationv1.OperationType{admissionregistrationv1.Create}) ||
		webhook.Rules[0].Scope == nil || *webhook.Rules[0].Scope != admissionregistrationv1.NamespacedScope {
		t.Errorf("rules = %+v, want the creation of pods and nothing else", webhook.Rules)
	}
	if webhook.NamespaceSelector == nil || len(webhook.NamespaceSelector.MatchExpressions) != 1 ||
		webhook.NamespaceSelector.MatchExpressions[0].Operator != metav1.LabelSelectorOpNotIn ||
		!slices.Contains(webhook.NamespaceSelector.MatchExpressions[0].Values, "kube-system") {
		t.Errorf("namespaceSelector = %+v, want it to leave out kube-system", webhook.NamespaceSelector)
	}
}

// The operator may get and update the one configuration that its manifests make, and nothing else of its kind: a name that
// differs by a letter would give it the right to another configuration, or to none.
func checkTheRoleIsForTheOneConfiguration(t *testing.T, role rbacv1.ClusterRole, configuration string) {
	t.Helper()
	if len(role.Rules) != 1 {
		t.Fatalf("the role has %d rules, want 1", len(role.Rules))
	}
	rule := role.Rules[0]
	if !slices.Equal(rule.APIGroups, []string{webhooksOfTheCluster}) ||
		!slices.Equal(rule.Resources, []string{"mutatingwebhookconfigurations"}) ||
		!slices.Equal(rule.Verbs, []string{verbGet, verbUpdate}) {
		t.Errorf("the rule is %+v, want get and update of mutatingwebhookconfigurations", rule)
	}
	if !slices.Equal(rule.ResourceNames, []string{configuration}) {
		t.Errorf("resourceNames = %v, want only the configuration %s", rule.ResourceNames, configuration)
	}
}

func TestTheComponentOfTheWebhookCallsTheWebhookOfTheOperator(t *testing.T) {
	objects := webhookObjectsOfTheComponent(t)

	checkTheConfigurationCallsTheWebhookOfTheOperator(t, objects.configuration)
}

func TestTheRoleOfTheComponentIsForTheOneConfigurationOfTheComponent(t *testing.T) {
	objects := webhookObjectsOfTheComponent(t)

	checkTheRoleIsForTheOneConfiguration(t, objects.role, objects.configuration.Name)
	if objects.binding.RoleRef.Name != objects.role.Name {
		t.Errorf("the binding is for the role %s, want %s", objects.binding.RoleRef.Name, objects.role.Name)
	}
}

// The Service sends the call to the port that the operator serves, which the Deployment declares by its name, and the operator
// is told the names that the manifests gave: a name that it does not know is a certificate for a Service that is not there.
func TestTheComponentTellsTheOperatorTheNamesOfItsServiceAndItsConfiguration(t *testing.T) {
	objects := webhookObjectsOfTheComponent(t)
	var patch struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []corev1.Container `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal(webhookComponentFile(t, "manager_patch.yaml"), &patch); err != nil {
		t.Fatal(err)
	}
	env := container(t, "the patch of the component", patch.Spec.Template.Spec.Containers).Env

	for name, want := range map[string]string{
		webhookEnvEnabled: envTrue, webhookEnvService: objects.service.Name, webhookEnvConfig: objects.configuration.Name,
	} {
		if got, _ := envValue(env, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if got := objects.configuration.Webhooks[0].ClientConfig.Service.Name; got != objects.service.Name {
		t.Errorf("the configuration calls the Service %s, want %s", got, objects.service.Name)
	}
	if len(objects.service.Spec.Ports) != 1 || objects.service.Spec.Ports[0].TargetPort.String() != webhookPortName {
		t.Errorf("the Service sends calls to %+v, want the port %s of the pods", objects.service.Spec.Ports, webhookPortName)
	}
	declared := container(t, "config/manager/manager.yaml", configDeployment(t).Spec.Template.Spec.Containers).Ports
	if !slices.ContainsFunc(declared, func(p corev1.ContainerPort) bool { return p.Name == webhookPortName && p.ContainerPort == webhookPort }) {
		t.Errorf("config/manager declares the ports %+v, want %s: %d", declared, webhookPortName, webhookPort)
	}
}

// With the defaults the chart makes nothing for the webhook, and the operator is not told to serve one.
func TestTheChartMakesNothingForTheWebhookUntilItIsSwitchedOn(t *testing.T) {
	helmBinary(t)

	_, all := webhookObjectsOfTheChart(t, nil)

	for _, object := range all {
		if strings.Contains(object, "webhook") || strings.Contains(object, "sidecar") {
			t.Errorf("the chart made %s although webhook.enabled is not set", object)
		}
	}
	output, _, err := helmTemplate(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output, webhookEnvEnabled) || strings.Contains(output, "--webhook-port") {
		t.Errorf("the operator is told to serve a webhook although webhook.enabled is not set")
	}
}

func TestTheChartMakesAWebhookThatCallsTheOperatorAndAllowsOnlyTheOneConfiguration(t *testing.T) {
	helmBinary(t)
	objects, all := webhookObjectsOfTheChart(t, map[string]any{valuesKeyWebhook: map[string]any{valuesKeyEnabled: true}})

	if objects.configuration.Name == "" || objects.service.Name == "" || objects.role.Name == "" || objects.binding.Name == "" {
		t.Fatalf("the chart did not make the configuration, the Service, the role and the binding: %v", all)
	}
	checkTheConfigurationCallsTheWebhookOfTheOperator(t, objects.configuration)
	checkTheRoleIsForTheOneConfiguration(t, objects.role, objects.configuration.Name)
	if got := objects.configuration.Webhooks[0].ClientConfig.Service; got.Name != objects.service.Name || got.Namespace != releaseNamespace {
		t.Errorf("the configuration calls %s/%s, want the Service %s of the release", got.Namespace, got.Name, objects.service.Name)
	}
	if values := objects.configuration.Webhooks[0].NamespaceSelector.MatchExpressions[0].Values; !slices.Contains(values, releaseNamespace) {
		t.Errorf("the namespaces that are left out are %v, want the one of the operator, %s", values, releaseNamespace)
	}
	if objects.binding.RoleRef.Name != objects.role.Name {
		t.Errorf("the binding is for the role %s, want %s", objects.binding.RoleRef.Name, objects.role.Name)
	}
	if len(objects.service.Spec.Ports) != 1 || objects.service.Spec.Ports[0].TargetPort.String() != webhookPortName {
		t.Errorf("the Service sends calls to %+v, want the port %s of the pods", objects.service.Spec.Ports, webhookPortName)
	}
}

// What the configuration leaves out follows what the operator serves: a cluster-wide operator is called for every
// namespace but its own and kube-system, and an operator that serves a list of namespaces is called for those, so that two
// releases that serve different namespaces never see the pods of each other, and a namespace that the operator does not
// serve is never called for pods that its injector cannot read the Treebind of.
func TestTheChartLimitsTheWebhookToTheNamespacesThatTheOperatorServes(t *testing.T) {
	helmBinary(t)
	namespaced := func(namespaces ...any) map[string]any {
		rbac := map[string]any{keyNamespaced: true}
		if namespaces != nil {
			rbac["namespaces"] = namespaces
		}
		return map[string]any{valuesKeyWebhook: map[string]any{valuesKeyEnabled: true}, valuesKeyRBAC: rbac}
	}
	for name, test := range map[string]struct {
		values   map[string]any
		operator string
		want     []string
	}{
		"cluster-wide: all but its own and kube-system": {
			values:   map[string]any{valuesKeyWebhook: map[string]any{valuesKeyEnabled: true}},
			operator: "NotIn", want: []string{releaseNamespace, "kube-system"},
		},
		"a list: those namespaces": {values: namespaced(nsApps2, nsTools2), operator: "In", want: []string{nsApps2, nsTools2}},
		"a list with the namespace of the operator: the others": {
			values: namespaced(releaseNamespace, nsApps2), operator: "In", want: []string{nsApps2},
		},
	} {
		t.Run(name, func(t *testing.T) {
			objects, _ := webhookObjectsOfTheChart(t, test.values)
			if len(objects.configuration.Webhooks) != 1 || objects.configuration.Webhooks[0].NamespaceSelector == nil ||
				len(objects.configuration.Webhooks[0].NamespaceSelector.MatchExpressions) != 1 {
				t.Fatalf("the configuration is %+v, want one namespace selector", objects.configuration.Webhooks)
			}
			expression := objects.configuration.Webhooks[0].NamespaceSelector.MatchExpressions[0]
			if string(expression.Operator) != test.operator || expression.Key != "kubernetes.io/metadata.name" ||
				!slices.Equal(expression.Values, test.want) {
				t.Errorf("the namespace selector is %s %v, want %s %v", expression.Operator, expression.Values, test.operator, test.want)
			}
		})
	}
}

// An operator that serves only the namespace that it runs in has no namespace for the webhook to call for, since the
// webhook never calls for the namespace of the operator: the chart says so and does not install a webhook that would do nothing.
func TestTheChartRefusesTheWebhookOfAnOperatorThatServesNoOtherNamespace(t *testing.T) {
	helmBinary(t)
	for name, rbac := range map[string]map[string]any{
		"no list of namespaces":              {keyNamespaced: true},
		"a list of the namespace of its own": {keyNamespaced: true, "namespaces": []any{releaseNamespace}},
	} {
		t.Run(name, func(t *testing.T) {
			_, said, err := helmTemplate(t, map[string]any{valuesKeyWebhook: map[string]any{valuesKeyEnabled: true}, valuesKeyRBAC: rbac})
			if err == nil {
				t.Fatal("helm template accepted a webhook that no namespace can use")
			}
			if !strings.Contains(said, "webhook.enabled") || !strings.Contains(said, "rbac.namespaces") {
				t.Errorf("the message does not say what to change: %s", said)
			}
		})
	}
}

// The operator is told the names that Helm gave to the Service and to the configuration, and the port that it serves on.
func TestTheChartTellsTheOperatorTheNamesAndThePortOfItsWebhook(t *testing.T) {
	helmBinary(t)
	values := map[string]any{valuesKeyWebhook: map[string]any{valuesKeyEnabled: true, "port": 9555}}
	objects, _ := webhookObjectsOfTheChart(t, values)
	output, said, err := helmTemplate(t, values)
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, said)
	}
	var manager *corev1.Container
	for _, document := range helmDocuments(output) {
		var found appsv1.Deployment
		if err := yaml.Unmarshal([]byte(document), &found); err != nil || found.Kind != kindDeployment {
			continue
		}
		c := container(t, "the Deployment of the chart", found.Spec.Template.Spec.Containers)
		manager = &c
	}
	if manager == nil {
		t.Fatal("helm template made no Deployment")
	}

	for name, want := range map[string]string{
		webhookEnvEnabled: envTrue, webhookEnvService: objects.service.Name, webhookEnvConfig: objects.configuration.Name,
	} {
		if got, _ := envValue(manager.Env, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if !slices.Contains(manager.Args, "--webhook-port=9555") {
		t.Errorf("the arguments are %v, want --webhook-port=9555", manager.Args)
	}
	if !slices.ContainsFunc(manager.Ports, func(p corev1.ContainerPort) bool { return p.Name == webhookPortName && p.ContainerPort == 9555 }) {
		t.Errorf("the ports are %+v, want %s: 9555 for the Service to send calls to", manager.Ports, webhookPortName)
	}
}

// The API server is no pod, so the policy that lets it call the webhook names the port and, unless webhook.allowFrom narrows
// it, no source; the pods of the operator are what it is for.
func checkThePolicyOpensOnlyTheWebhookPort(t *testing.T, policy networkingv1.NetworkPolicy, from []networkingv1.NetworkPolicyPeer) {
	t.Helper()
	if len(policy.Spec.Ingress) != 1 || len(policy.Spec.Ingress[0].Ports) != 1 ||
		policy.Spec.Ingress[0].Ports[0].Port.IntValue() != webhookPort {
		t.Fatalf("the ingress rules are %+v, want the port %d", policy.Spec.Ingress, webhookPort)
	}
	if got, want := asJSON(policy.Spec.Ingress[0].From), asJSON(from); got != want {
		t.Errorf("the sources are %s, want %s", got, want)
	}
	if policy.Spec.PodSelector.MatchLabels[controlPlane] != "controller-manager" {
		t.Errorf("the policy selects %+v, want the pods of the operator", policy.Spec.PodSelector.MatchLabels)
	}
}

func TestTheNetworkPolicyOfTheChartForTheWebhookOpensOnlyItsPort(t *testing.T) {
	helmBinary(t)
	var from []map[string]any
	if err := yaml.Unmarshal([]byte("- namespaceSelector: {matchLabels: {"+namespaceNameLabel+": ingress-nginx}}"), &from); err != nil {
		t.Fatal(err)
	}
	peers := []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{namespaceNameLabel: "ingress-nginx"}}}}

	for name, test := range map[string]struct {
		webhook map[string]any
		from    []networkingv1.NetworkPolicyPeer
	}{
		"every source":       {map[string]any{valuesKeyEnabled: true}, nil},
		"the sources named":  {map[string]any{valuesKeyEnabled: true, valuesKeyAllowFrom: from}, peers},
		"a null source list": {map[string]any{valuesKeyEnabled: true, valuesKeyAllowFrom: nil}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			output, said, err := helmTemplate(t, map[string]any{
				valuesKeyWebhook: test.webhook, valuesKeyNetPolicy: map[string]any{valuesKeyEnabled: true},
			})
			if err != nil {
				t.Fatalf("helm template failed: %v\n%s", err, said)
			}
			var policy *networkingv1.NetworkPolicy
			for _, document := range helmDocuments(output) {
				var found networkingv1.NetworkPolicy
				if err := yaml.Unmarshal([]byte(document), &found); err == nil && found.Kind == kindNetworkPolicy &&
					strings.HasSuffix(found.Name, "allow-webhook-traffic") {
					policy = &found
				}
			}
			if policy == nil {
				t.Fatal("the chart made no network policy for the webhook")
			}
			checkThePolicyOpensOnlyTheWebhookPort(t, *policy, test.from)
		})
	}
}

func TestTheNetworkPolicyOfTheComponentForTheWebhookOpensOnlyItsPort(t *testing.T) {
	var policy networkingv1.NetworkPolicy
	if err := yaml.Unmarshal(webhookComponentFile(t, "network_policy.yaml"), &policy); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(webhookComponentFile(t, "kustomization.yaml")), "- network_policy.yaml") {
		t.Errorf("the component does not list the policy of the webhook, so it is never applied")
	}
	if strings.Contains(readRepoFile(t, dirConfig, "network-policy", "kustomization.yaml"), "webhook") {
		t.Errorf("config/network-policy lists a policy of the webhook, which then opens its port where the webhook is not served")
	}

	checkThePolicyOpensOnlyTheWebhookPort(t, policy, nil)
}

func TestTheChartMakesNoNetworkPolicyForTheWebhookWhenNoneIsAsked(t *testing.T) {
	helmBinary(t)
	for name, values := range map[string]map[string]any{
		"the webhook is off":         {valuesKeyNetPolicy: map[string]any{valuesKeyEnabled: true}},
		"network policies are off":   {valuesKeyWebhook: map[string]any{valuesKeyEnabled: true}},
		"the webhook is a null":      {valuesKeyWebhook: nil},
		"the webhook is switched on": {valuesKeyWebhook: map[string]any{valuesKeyEnabled: true}, valuesKeyNetPolicy: map[string]any{valuesKeyEnabled: true}},
	} {
		t.Run(name, func(t *testing.T) {
			output, said, err := helmTemplate(t, values)
			if err != nil {
				t.Fatalf("helm template failed: %v\n%s", err, said)
			}
			made := strings.Contains(output, "allow-webhook-traffic")
			if want := name == "the webhook is switched on"; made != want {
				t.Errorf("a policy for the webhook was made = %v, want %v", made, want)
			}
		})
	}
}
