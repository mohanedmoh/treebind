package controller

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

// These tests hold what a user gets for the receiver of the webhook of the Git host, from the chart and from the component
// of kustomize: nothing until it is switched on, and then the port that the operator serves it on, the Service that an
// ingress or a gateway sends the delivery to, and the policy that lets it in. The chart tests run when HELM_BIN names a Helm,
// the kustomize tests when KUSTOMIZE_BIN names a kustomize.

const (
	receiverComponent   = "webhook-receiver"
	receiverPolicyComp  = "webhook-receiver-network-policy"
	receiverEnv         = "WEBHOOK_RECEIVER_BIND_ADDRESS"
	receiverPortName    = "receiver"
	receiverDefaultPort = 8082
	receiverServiceTail = "receiver-service"
	receiverPolicyTail  = "allow-receiver-traffic"
	valuesKeyReceiver   = "receiver"
	valuesKeyPort       = "port"
	valuesKeyAllowFrom  = "allowFrom"
	dirNetworkPolicy    = "network-policy"
	namespaceNameLabel  = "kubernetes.io/metadata.name"
)

func receiverComponentFile(t *testing.T, component, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", dirConfig, "components", component, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// theReceiverObjects are what a tool made for the receiver: its Service, its policy, and the container of the operator.
type theReceiverObjects struct {
	service    corev1.Service
	policy     networkingv1.NetworkPolicy
	deployment appsv1.Deployment
}

// receiverObjectsIn reads what the manifests that a tool wrote make for the receiver. They are found by what their names end
// in, which a prefix or a release name does not change, and all is every kind and name that was there.
func receiverObjectsIn(t *testing.T, output string) (objects theReceiverObjects, all []string) {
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
		case object.Kind == kindService && strings.HasSuffix(object.Metadata.Name, receiverServiceTail):
			target = &objects.service
		case object.Kind == kindNetworkPolicy && strings.HasSuffix(object.Metadata.Name, receiverPolicyTail):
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

func receiverObjectsOfTheChart(t *testing.T, values map[string]any) (objects theReceiverObjects, all []string, output string) {
	t.Helper()
	output, said, err := helmTemplate(t, values)
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, said)
	}
	objects, all = receiverObjectsIn(t, output)
	return objects, all, output
}

// checkTheServiceSendsToTheReceiver holds the Service to be what an ingress or a gateway sends a delivery to: plain HTTP on
// port 80, to the port of the pods that the operator serves the receiver on, and to every replica of the operator, which all serve it.
func checkTheServiceSendsToTheReceiver(t *testing.T, service corev1.Service) {
	t.Helper()
	if service.Name == "" {
		t.Fatal("no Service for the receiver was made")
	}
	if len(service.Spec.Ports) != 1 || service.Spec.Ports[0].Port != 80 || service.Spec.Ports[0].TargetPort.String() != receiverPortName {
		t.Errorf("the Service has the ports %+v, want port 80 to the port %s of the pods", service.Spec.Ports, receiverPortName)
	}
	if service.Spec.Type != "" && service.Spec.Type != corev1.ServiceTypeClusterIP {
		t.Errorf("the Service is of type %s, want ClusterIP: the receiver is reached through an ingress or a gateway", service.Spec.Type)
	}
	if service.Spec.Selector[controlPlane] != operatorPodValue {
		t.Errorf("the Service selects %+v, want the pods of the operator", service.Spec.Selector)
	}
}

// checkThePolicyOpensOnlyTheReceiverPort holds the policy to open the one port of the receiver, to the sources that it names.
func checkThePolicyOpensOnlyTheReceiverPort(t *testing.T, policy networkingv1.NetworkPolicy, port int, from []networkingv1.NetworkPolicyPeer) {
	t.Helper()
	if policy.Name == "" {
		t.Fatal("no network policy for the receiver was made")
	}
	if len(policy.Spec.Ingress) != 1 || len(policy.Spec.Ingress[0].Ports) != 1 || policy.Spec.Ingress[0].Ports[0].Port.IntValue() != port {
		t.Fatalf("the ingress rules are %+v, want the port %d", policy.Spec.Ingress, port)
	}
	if got, want := asJSON(policy.Spec.Ingress[0].From), asJSON(from); got != want {
		t.Errorf("the sources are %s, want %s", got, want)
	}
	if policy.Spec.PodSelector.MatchLabels[controlPlane] != operatorPodValue {
		t.Errorf("the policy selects %+v, want the pods of the operator", policy.Spec.PodSelector.MatchLabels)
	}
	if !slices.Equal(policy.Spec.PolicyTypes, []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}) {
		t.Errorf("the policy types are %v, want Ingress only", policy.Spec.PolicyTypes)
	}
}

// With the defaults the chart makes nothing for the receiver, and the operator is not told to serve one.
func TestTheChartMakesNothingForTheReceiverUntilItIsSwitchedOn(t *testing.T) {
	helmBinary(t)
	for name, values := range map[string]map[string]any{
		"no values":                        nil,
		"the receiver is a null":           {valuesKeyReceiver: nil},
		"the receiver is switched off":     {valuesKeyReceiver: map[string]any{valuesKeyEnabled: false}},
		"the receiver is off, policies on": {valuesKeyNetPolicy: map[string]any{valuesKeyEnabled: true}},
	} {
		t.Run(name, func(t *testing.T) {
			objects, all, output := receiverObjectsOfTheChart(t, values)
			for _, object := range all {
				if strings.Contains(object, "receiver") {
					t.Errorf("the chart made %s although receiver.enabled is not set", object)
				}
			}
			if _, ok := envValue(container(t, "the Deployment of the chart", objects.deployment.Spec.Template.Spec.Containers).Env, receiverEnv); ok ||
				strings.Contains(output, receiverEnv) {
				t.Errorf("the operator is told to serve a receiver although receiver.enabled is not set")
			}
		})
	}
}

func TestTheChartMakesAServiceForTheReceiverAndTellsTheOperatorToServeIt(t *testing.T) {
	helmBinary(t)
	for name, test := range map[string]struct {
		values map[string]any
		port   int
	}{
		"the default port":  {map[string]any{valuesKeyReceiver: map[string]any{valuesKeyEnabled: true}}, receiverDefaultPort},
		"a port of its own": {map[string]any{valuesKeyReceiver: map[string]any{valuesKeyEnabled: true, valuesKeyPort: 8555}}, 8555},
		"a null port":       {map[string]any{valuesKeyReceiver: map[string]any{valuesKeyEnabled: true, valuesKeyPort: nil}}, receiverDefaultPort},
	} {
		t.Run(name, func(t *testing.T) {
			objects, _, _ := receiverObjectsOfTheChart(t, test.values)
			manager := container(t, "the Deployment of the chart", objects.deployment.Spec.Template.Spec.Containers)

			checkTheServiceSendsToTheReceiver(t, objects.service)
			if got, _ := envValue(manager.Env, receiverEnv); got != fmt.Sprintf(":%d", test.port) {
				t.Errorf("%s = %q, want :%d", receiverEnv, got, test.port)
			}
			if !slices.ContainsFunc(manager.Ports, func(p corev1.ContainerPort) bool {
				return p.Name == receiverPortName && int(p.ContainerPort) == test.port
			}) {
				t.Errorf("the ports are %+v, want %s: %d for the Service to send to", manager.Ports, receiverPortName, test.port)
			}
		})
	}
}

// The policy opens the port of the receiver to every source unless the values name the sources, and only where the chart
// makes network policies and serves the receiver.
func TestTheNetworkPolicyOfTheChartForTheReceiverOpensOnlyItsPort(t *testing.T) {
	helmBinary(t)
	var from []map[string]any
	if err := yaml.Unmarshal([]byte("- namespaceSelector: {matchLabels: {"+namespaceNameLabel+": ingress-nginx}}"), &from); err != nil {
		t.Fatal(err)
	}
	peers := []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{namespaceNameLabel: "ingress-nginx"}}}}

	for name, test := range map[string]struct {
		receiver map[string]any
		port     int
		from     []networkingv1.NetworkPolicyPeer
	}{
		"every source":       {map[string]any{valuesKeyEnabled: true}, receiverDefaultPort, nil},
		"a port of its own":  {map[string]any{valuesKeyEnabled: true, valuesKeyPort: 8555}, 8555, nil},
		"the sources named":  {map[string]any{valuesKeyEnabled: true, valuesKeyAllowFrom: from}, receiverDefaultPort, peers},
		"a null source list": {map[string]any{valuesKeyEnabled: true, valuesKeyAllowFrom: nil}, receiverDefaultPort, nil},
	} {
		t.Run(name, func(t *testing.T) {
			objects, _, _ := receiverObjectsOfTheChart(t, map[string]any{
				valuesKeyReceiver: test.receiver, valuesKeyNetPolicy: map[string]any{valuesKeyEnabled: true},
			})
			checkThePolicyOpensOnlyTheReceiverPort(t, objects.policy, test.port, test.from)
		})
	}
}

func TestTheChartMakesNoNetworkPolicyForTheReceiverWhenNoneIsAsked(t *testing.T) {
	helmBinary(t)
	for name, values := range map[string]map[string]any{
		"the receiver is off":      {valuesKeyNetPolicy: map[string]any{valuesKeyEnabled: true}},
		"network policies are off": {valuesKeyReceiver: map[string]any{valuesKeyEnabled: true}},
	} {
		t.Run(name, func(t *testing.T) {
			output, said, err := helmTemplate(t, values)
			if err != nil {
				t.Fatalf("helm template failed: %v\n%s", err, said)
			}
			if strings.Contains(output, receiverPolicyTail) {
				t.Errorf("a policy for the receiver was made")
			}
		})
	}
}

// The receiver and the webhook of the sidecar each make their own policy, and the one of the webhook does not open the port of
// the receiver, which it would for every source.
func TestTheNetworkPolicyOfTheWebhookDoesNotOpenThePortOfTheReceiver(t *testing.T) {
	helmBinary(t)
	output, said, err := helmTemplate(t, map[string]any{
		valuesKeyReceiver: map[string]any{valuesKeyEnabled: true, valuesKeyAllowFrom: []map[string]any{{"podSelector": map[string]any{}}}},
		valuesKeyWebhook:  map[string]any{valuesKeyEnabled: true}, valuesKeyNetPolicy: map[string]any{valuesKeyEnabled: true},
	})
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, said)
	}
	objects, _ := webhookObjectsIn(t, output)
	checkThePolicyOpensOnlyTheWebhookPort(t, objects.policy, nil)
}

// The component of kustomize makes the same: nothing in config/default, and with the component the Service, the policy and the
// setting of the operator, which takes its namespace from the Deployment of the operator.
func TestTheComponentOfTheReceiverIsWhatTheChartMakes(t *testing.T) {
	var service corev1.Service
	if err := yaml.Unmarshal(receiverComponentFile(t, receiverComponent, "service.yaml"), &service); err != nil {
		t.Fatal(err)
	}
	var policy networkingv1.NetworkPolicy
	if err := yaml.Unmarshal(receiverComponentFile(t, receiverPolicyComp, "network_policy.yaml"), &policy); err != nil {
		t.Fatal(err)
	}
	var patch struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []corev1.Container `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal(receiverComponentFile(t, receiverComponent, "manager_patch.yaml"), &patch); err != nil {
		t.Fatal(err)
	}
	kustomization := string(receiverComponentFile(t, receiverComponent, "kustomization.yaml"))
	for _, listed := range []string{"- service.yaml", "path: manager_patch.yaml"} {
		if !strings.Contains(kustomization, listed) {
			t.Errorf("the component of the receiver does not list %q, so it is never applied", listed)
		}
	}
	if strings.Contains(kustomization, "\n- network_policy.yaml") {
		t.Errorf("the component of the receiver lists a network policy: a policy that selects the pods of the operator cuts off the metrics " +
			"where none was, so it is a component of its own")
	}
	if !strings.Contains(string(receiverComponentFile(t, receiverPolicyComp, "kustomization.yaml")), "\n- network_policy.yaml") {
		t.Errorf("the component of the policy does not list it, so it is never applied")
	}

	checkTheServiceSendsToTheReceiver(t, service)
	checkThePolicyOpensOnlyTheReceiverPort(t, policy, receiverDefaultPort, nil)
	env := container(t, "the patch of the component", patch.Spec.Template.Spec.Containers).Env
	if got, _ := envValue(env, receiverEnv); got != ":8082" {
		t.Errorf("%s = %q, want :8082", receiverEnv, got)
	}
	declared := container(t, "config/manager/manager.yaml", configDeployment(t).Spec.Template.Spec.Containers).Ports
	if !slices.ContainsFunc(declared, func(p corev1.ContainerPort) bool {
		return p.Name == receiverPortName && p.ContainerPort == receiverDefaultPort
	}) {
		t.Errorf("config/manager declares the ports %+v, want %s: %d", declared, receiverPortName, receiverDefaultPort)
	}
	if strings.Contains(readRepoFile(t, dirConfig, dirNetworkPolicy, "kustomization.yaml"), "receiver") {
		t.Errorf("config/network-policy lists a policy of the receiver, which then opens its port where the receiver is not served")
	}
}

// checkTheBuildMakesTheReceiver reads what a build made, and holds the Service, the Deployment and, when it was asked for, the
// policy to the namespace of the operator.
func checkTheBuildMakesTheReceiver(t *testing.T, output, namespace string, withPolicy bool) {
	t.Helper()
	objects, all := receiverObjectsIn(t, output)
	if objects.service.Name == "" || objects.deployment.Name == "" || (objects.policy.Name != "") != withPolicy {
		t.Fatalf("the build made %v, want the Service and the Deployment, and a policy for the receiver = %v", all, withPolicy)
	}
	if objects.deployment.Namespace != namespace || objects.service.Namespace != namespace {
		t.Errorf("the Deployment is in %s and the Service in %s, want %s", objects.deployment.Namespace, objects.service.Namespace, namespace)
	}
	checkTheServiceSendsToTheReceiver(t, objects.service)
	if withPolicy {
		if objects.policy.Namespace != namespace {
			t.Errorf("the policy is in %s, want %s", objects.policy.Namespace, namespace)
		}
		checkThePolicyOpensOnlyTheReceiverPort(t, objects.policy, receiverDefaultPort, nil)
	}
	manager := container(t, "the Deployment of the operator", objects.deployment.Spec.Template.Spec.Containers)
	if got, _ := envValue(manager.Env, receiverEnv); got != ":8082" {
		t.Errorf("%s = %q, want :8082", receiverEnv, got)
	}
	if !slices.ContainsFunc(manager.Ports, func(p corev1.ContainerPort) bool { return p.Name == receiverPortName }) {
		t.Errorf("the ports are %+v, want one named %s", manager.Ports, receiverPortName)
	}
}

// kustomizeOverlayWithComponents builds config/default, with the namespace that the test gives it, and the components of config/components.
func kustomizeOverlayWithComponents(t *testing.T, namespace string, components ...string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.CopyFS(filepath.Join(root, dirConfig), os.DirFS(filepath.Join("..", "..", dirConfig))); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, dirConfig, configDefault, "kustomization.yaml")
	data, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(data), "namespace: treebind-system\n", "namespace: "+namespace+"\n", 1)
	if changed == string(data) {
		t.Fatal("config/default has no namespace of treebind-system to change")
	}
	if err := os.WriteFile(base, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(root, "overlay")
	if err := os.Mkdir(overlay, 0o700); err != nil {
		t.Fatal(err)
	}
	kustomization := "resources:\n- ../config/default\ncomponents:\n"
	for _, component := range components {
		kustomization += "- ../config/components/" + component + "\n"
	}
	if err := os.WriteFile(filepath.Join(overlay, "kustomization.yaml"), []byte(kustomization), 0o600); err != nil {
		t.Fatal(err)
	}
	return kustomizeBuildAt(t, overlay)
}

func TestRealKustomizeOverlayOfTheReceiverFollowsTheNamespaceOfConfigDefault(t *testing.T) {
	const namespace = "tb-ops"

	checkTheBuildMakesTheReceiver(t, kustomizeOverlayWithComponents(t, namespace, receiverComponent, receiverPolicyComp), namespace, true)
}

// The receiver alone makes no policy: one that selects the pods of the operator would cut off the metrics of an overlay that has none.
func TestRealKustomizeReceiverAloneMakesNoNetworkPolicy(t *testing.T) {
	const namespace = "tb-ops"
	output := kustomizeOverlayWithComponents(t, namespace, receiverComponent)

	checkTheBuildMakesTheReceiver(t, output, namespace, false)
	for _, document := range helmDocuments(output) {
		if strings.Contains(document, "kind: "+kindNetworkPolicy) {
			t.Errorf("the overlay of the receiver alone made a network policy:\n%s", document)
		}
	}
}

func TestRealKustomizeMakesNothingForTheReceiverWithoutTheComponent(t *testing.T) {
	for _, directory := range []string{configDefault, dirNetworkPolicy} {
		t.Run(directory, func(t *testing.T) {
			output := kustomizeBuild(t, dirConfig, directory)
			_, all := receiverObjectsIn(t, output)
			for _, made := range all {
				if strings.Contains(strings.ToLower(made), "receiver") {
					t.Errorf("config/%s made %s, which belongs to the component of the receiver", directory, made)
				}
			}
			if strings.Contains(output, receiverEnv) {
				t.Errorf("config/%s tells the operator to serve a receiver", directory)
			}
		})
	}
}
